package disk

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const id = "0123456789ab"

type rec struct {
	calls []string
	fail  string
}

func (r *rec) run(name string, args ...string) error {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if name == r.fail {
		return errors.New("壞了")
	}
	return nil
}

func setup(t *testing.T, reserve int) (*Disk, *rec, string) {
	root := t.TempDir()
	r := &rec{}
	return New(root, reserve, r.run), r, root
}

func files(t *testing.T, root string) (out []string) {
	filepath.Walk(root, func(p string, i os.FileInfo, err error) error {
		if err == nil && !i.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	return
}

func TestCreate(t *testing.T) {
	d, r, root := setup(t, 0)
	dir, err := d.Create(id, 5)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(root, "img", id+".img"))
	if err != nil || st.Size() != 5<<30 {
		t.Errorf("%v %v", st, err)
	}
	if dir != filepath.Join(root, "data", id) {
		t.Error(dir)
	}
	i := slices.IndexFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "mount ") })
	if i < 0 || !strings.Contains(r.calls[i], "loop,nodev,nosuid") {
		t.Errorf("%v", r.calls)
	}
	if !slices.Contains(r.calls, "chown 9500:9500 "+dir) {
		t.Errorf("%v", r.calls)
	}
	if _, err := d.Create(id, 5); err == nil {
		t.Error("同一個編號不能蓋掉舊的")
	}
}

func TestCreateNeedsSpace(t *testing.T) {
	d, r, root := setup(t, 1<<30) // 要求保留天文數字
	if _, err := d.Create(id, 5); err == nil {
		t.Fatal("空間不夠應該拒絕")
	}
	if len(files(t, root)) != 0 || len(r.calls) != 0 {
		t.Errorf("%v %v", files(t, root), r.calls)
	}
}

func TestCreateCleansUp(t *testing.T) {
	for _, fail := range []string{"mkfs.ext4", "mount", "chown"} {
		d, r, root := setup(t, 0)
		r.fail = fail
		if _, err := d.Create(id, 5); err == nil {
			t.Errorf("%s 失敗應該回報", fail)
		}
		if f := files(t, root); len(f) != 0 {
			t.Errorf("%s 失敗後留下 %v", fail, f)
		}
		if fail == "chown" && !strings.HasPrefix(r.calls[len(r.calls)-1], "umount ") {
			t.Errorf("已掛載的要卸載：%v", r.calls)
		}
	}
}

func TestBadID(t *testing.T) {
	d, r, _ := setup(t, 0)
	for _, bad := range []string{"", "../x", "0123456789AB", "0123456789ab/.."} {
		_, e1 := d.Create(bad, 5)
		_, e2 := d.Mount(bad)
		if e1 == nil || e2 == nil || d.Trash(bad) == nil || d.Untrash(bad) == nil {
			t.Errorf("%q 應該被拒絕", bad)
		}
	}
	if len(r.calls) != 0 {
		t.Error(r.calls)
	}
}

func TestTrashAndPurge(t *testing.T) {
	d, _, root := setup(t, 0)
	old, young := id, "ffffffffffff"
	now := time.Now()
	for _, x := range []string{old, young} {
		if _, err := d.Create(x, 5); err != nil {
			t.Fatal(err)
		}
		img := filepath.Join(root, "img", x+".img")
		os.Chtimes(img, now.Add(-999*time.Hour), now.Add(-999*time.Hour)) // 久沒寫入的檔案
		if err := d.Trash(x); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := d.Purge(now); err != nil || len(got) != 0 {
		t.Errorf("剛丟的不能刪：%v %v", got, err)
	}
	at := func(x string, ago time.Duration) {
		os.Chtimes(filepath.Join(root, "trash", x+".img"), now.Add(-ago), now.Add(-ago))
	}
	at(old, 7*24*time.Hour+time.Minute)
	at(young, 6*24*time.Hour+23*time.Hour)
	if got, err := d.Purge(now); err != nil || !slices.Equal(got, []string{old}) {
		t.Errorf("%v %v", got, err)
	}
	if f := files(t, root); !slices.Equal(f, []string{"trash/" + young + ".img"}) {
		t.Error(f)
	}
}

// 從垃圾桶拿回來：同一個檔案回到原位，之後不會被當成垃圾清掉。
func TestUntrash(t *testing.T) {
	d, _, root := setup(t, 0)
	if _, err := d.Create(id, 5); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(filepath.Join(root, "img", id+".img"))
	if err := d.Trash(id); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(d.Trashed()[id]); left < 7*24*time.Hour-time.Minute || left > 7*24*time.Hour {
		t.Errorf("還會留 %v", left)
	}
	if err := d.Untrash(id); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(root, "img", id+".img"))
	if err != nil || !os.SameFile(before, after) || len(d.Trashed()) != 0 {
		t.Errorf("%v %v", err, d.Trashed())
	}
	if gone, err := d.Purge(time.Now().Add(999 * time.Hour)); err != nil || len(gone) != 0 {
		t.Error(gone, err)
	}
	if d.Untrash(id) == nil {
		t.Error("垃圾桶裡沒有的，要說沒有")
	}
}

// 丟掉以後空間可能已經分給別人了，拿回來一樣要放得下。
func TestUntrashNeedsSpace(t *testing.T) {
	d, _, root := setup(t, 0)
	if _, err := d.Create(id, 5); err != nil {
		t.Fatal(err)
	}
	d.Trash(id)
	d.reserve = 1 << 30
	if err := d.Untrash(id); err == nil || !strings.Contains(err.Error(), "空間不夠") {
		t.Error(err)
	}
	if f := files(t, root); !slices.Equal(f, []string{"trash/" + id + ".img"}) {
		t.Error(f)
	}
}

// 映像檔是稀疏檔，還沒寫滿的部分也要先算進去，不然大家一起寫會把主機寫滿。
func TestFreeCountsPromised(t *testing.T) {
	d, _, _ := setup(t, 0)
	before := d.FreeGB()
	if _, err := d.Create(id, 5); err != nil {
		t.Fatal(err)
	}
	if got := before - d.FreeGB(); got < 4 || got > 6 {
		t.Errorf("建 5 GB 後剩餘空間少了 %d GB", got)
	}
}

// 刪到一半斷電：映像檔已經進垃圾桶了，再刪一次要成功，不然額度永遠卡住。
func TestTrashTwice(t *testing.T) {
	d, _, _ := setup(t, 0)
	if _, err := d.Create(id, 5); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.Trash(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Trash("ffffffffffff"); err != nil {
		t.Error("從來沒建成的也算刪好：", err)
	}
}

// 主機剛重開時，好幾件事會同時要用同一顆硬碟，只能掛一次；疊兩層的話刪除時卸不乾淨。
func TestMountOnce(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("要 root 才能掛載")
	}
	var n atomic.Int32
	d := New(t.TempDir(), 0, func(name string, args ...string) error {
		n.Add(1)
		time.Sleep(10 * time.Millisecond)
		return exec.Command("mount", "-t", "tmpfs", "tmpfs", args[len(args)-1]).Run()
	})
	t.Cleanup(func() {
		for mounted(d.dir(id)) && exec.Command("umount", d.dir(id)).Run() == nil {
		}
	})
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := d.Mount(id); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Error("掛了幾次：", n.Load())
	}
}
