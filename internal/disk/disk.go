// Package disk 給每台伺服器一個固定大小的硬碟映像檔，寫滿了只影響自己。
package disk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"on4g-mc/internal/spec"
)

const (
	owner = "9500:9500" // 同 dock.UID
	keep  = 7 * 24 * time.Hour
)

var (
	errID   = errors.New("伺服器編號不正確")
	errFull = spec.Say("主機硬碟空間不夠了，請聯絡管理員")
)

type Disk struct {
	mounting sync.Mutex // 看有沒有掛和動手掛要一氣呵成
	root     string
	reserve  int
	run      func(name string, args ...string) error
}

func New(root string, reserveGB int, run func(name string, args ...string) error) *Disk {
	return &Disk{root: root, reserve: reserveGB, run: run}
}

func (d *Disk) img(id string) string { return filepath.Join(d.root, "img", id+".img") }
func (d *Disk) dir(id string) string { return filepath.Join(d.root, "data", id) }

func (d *Disk) Create(id string, gb int) (dataDir string, err error) {
	if !spec.ValidID(id) {
		return "", errID
	}
	if d.FreeGB() < gb+d.reserve {
		return "", errFull
	}
	for _, p := range []string{filepath.Join(d.root, "img"), filepath.Join(d.root, "data")} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return "", err
		}
	}
	img := d.img(id)
	f, err := os.OpenFile(img, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.Remove(img)
			os.Remove(d.dir(id))
		}
	}()
	err = f.Truncate(int64(gb) << 30)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	if err = d.run("mkfs.ext4", "-q", "-m", "0", img); err != nil {
		return "", fmt.Errorf("建立硬碟失敗：%w", err)
	}
	dir, err := d.mount(id)
	if err != nil {
		return "", err
	}
	os.Remove(filepath.Join(dir, "lost+found"))
	if err = d.run("chown", owner, dir); err != nil {
		d.run("umount", dir)
		return "", err
	}
	return dir, nil
}

// Mount 確定映像檔有掛上，已經掛著就直接回傳。
func (d *Disk) Mount(id string) (string, error) {
	if !spec.ValidID(id) {
		return "", errID
	}
	d.mounting.Lock()
	defer d.mounting.Unlock()
	if mounted(d.dir(id)) {
		return d.dir(id), nil
	}
	return d.mount(id)
}

func (d *Disk) mount(id string) (string, error) {
	dir := d.dir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := d.run("mount", "-o", "loop,nodev,nosuid,discard", d.img(id), dir); err != nil {
		return "", fmt.Errorf("掛載硬碟失敗：%w", err)
	}
	return dir, nil
}

func mounted(dir string) bool {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	return strings.Contains(string(b), " "+dir+" ")
}

// Trash 卸載後移到垃圾桶，Purge 過 7 天才真的刪。可以重複做：上次做到一半就接著做。
func (d *Disk) Trash(id string) error {
	if !spec.ValidID(id) {
		return errID
	}
	if mounted(d.dir(id)) {
		if err := d.run("umount", d.dir(id)); err != nil {
			return err
		}
	}
	os.Remove(d.dir(id))
	if _, err := os.Stat(d.img(id)); os.IsNotExist(err) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(d.trashed(id)), 0o700); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(d.img(id), now, now); err != nil { // 用檔案時間記錄丟掉的時間
		return err
	}
	return os.Rename(d.img(id), d.trashed(id))
}

func (d *Disk) trashed(id string) string { return filepath.Join(d.root, "trash", id+".img") }

// Untrash 從垃圾桶拿回來。還沒寫到的部分要重新算進主機空間，放不下就不拿。
func (d *Disk) Untrash(id string) error {
	if !spec.ValidID(id) {
		return errID
	}
	var st syscall.Stat_t
	if err := syscall.Stat(d.trashed(id), &st); err != nil {
		return err
	}
	if d.FreeGB() < int(max(st.Size-st.Blocks*512, 0)>>30)+d.reserve {
		return errFull
	}
	return os.Rename(d.trashed(id), d.img(id))
}

// Trashed 是垃圾桶裡的硬碟，各自留到什麼時候。
func (d *Disk) Trashed() map[string]time.Time {
	paths, _ := filepath.Glob(d.trashed("*"))
	out := map[string]time.Time{}
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			out[strings.TrimSuffix(filepath.Base(p), ".img")] = st.ModTime().Add(keep)
		}
	}
	return out
}

func (d *Disk) Purge(now time.Time) ([]string, error) {
	paths, _ := filepath.Glob(d.trashed("*"))
	var gone []string
	var errs []error
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || now.Sub(st.ModTime()) <= keep {
			continue
		}
		if err := os.Remove(p); err != nil {
			errs = append(errs, err)
			continue
		}
		gone = append(gone, strings.TrimSuffix(filepath.Base(p), ".img"))
	}
	return gone, errors.Join(errs...)
}

// FreeGB 是還能分出去的空間：主機剩餘，再扣掉已經答應給各台但還沒寫到的部分。
func (d *Disk) FreeGB() int {
	var fs syscall.Statfs_t
	if syscall.Statfs(d.root, &fs) != nil {
		return 0
	}
	free := int64(fs.Bavail) * fs.Bsize
	paths, _ := filepath.Glob(filepath.Join(d.root, "img", "*.img"))
	for _, p := range paths {
		var st syscall.Stat_t
		if syscall.Stat(p, &st) == nil {
			free -= max(st.Size-st.Blocks*512, 0)
		}
	}
	return int(max(free, 0) >> 30)
}
