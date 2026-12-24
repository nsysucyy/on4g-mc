package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"on4g-mc/internal/bundle"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

const (
	bundleKeep = 24 * time.Hour
	bundleFree = 5 // 打包後主機至少還要剩幾 GB
)

// job 是正在打包、備份或還原的那一台；一次只做一台，才不會拖慢其他人的遊戲。
type job struct {
	id, kind    string // kind：bundle、backup、restore
	cancel      context.CancelFunc
	done        chan struct{}
	size, bytes atomic.Int64
}

func (j *job) percent() int {
	if n := j.size.Load(); n > 0 {
		return int(min(99, j.bytes.Load()*100/n))
	}
	return 0
}

// begin 在背景做 f，做完在鎖內呼叫 end。呼叫前要先拿 a.mu。
func (a *Agent) begin(id, kind string, f func(ctx context.Context, j *job) error, end func(err error)) error {
	if a.job != nil {
		return spec.Say("主機正在備份或打包，幾分鐘後再試")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	j := &job{id: id, kind: kind, cancel: cancel, done: make(chan struct{})}
	a.job = j
	a.bg.Go(func() {
		defer close(j.done)
		defer cancel()
		err := f(ctx, j)
		if err != nil {
			log.Printf("%s %s 失敗：%v", id, kind, err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.job = nil
		end(err)
	})
	return nil
}

// said 是可以給使用者看的原因；不能給的就用 other。
func said(err error, other string) string {
	var ue spec.UserError
	if errors.As(err, &ue) {
		return ue.Error()
	}
	return other
}

func (a *Agent) zip(id string) string { return filepath.Join(a.cfg.Root, "bundle", id+".zip") }

// Bundle 開始打包就回來，進度看 Status.Bundle。
func (a *Agent) Bundle(_ context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.get(id)
	if err != nil {
		return err
	}
	if a.job != nil && a.job.id == id && a.job.kind == "bundle" {
		return nil
	}
	rev, sv := r.rev, r.Server
	err = a.begin(id, "bundle", func(ctx context.Context, j *job) error {
		os.Remove(a.zip(id))
		return a.archive(ctx, j, r, rev, a.zip(id), bundleFree, func(dir string) (string, []string, map[string]string, error) {
			return sv.Name, nil, map[string]string{"怎麼開.txt": howto(sv)}, nil
		})
	}, func(err error) {
		if err != nil {
			a.failed[id] = said(err, "打包失敗，請再試一次")
		}
	})
	if err == nil {
		delete(a.failed, id)
	}
	return err
}

// archive 把這台的檔案壓成 out，壓完主機至少要剩 spare GB。what 決定放進哪個資料夾、只收哪些、另外加什麼。
func (a *Agent) archive(ctx context.Context, j *job, r *record, rev int, out string, spare int, what func(dir string) (prefix string, only []string, extra map[string]string, err error)) (err error) {
	i, err := a.d.Inspect(ctx, j.id)
	if err != nil {
		return err
	}
	if i.Running { // 遊戲開著：先叫它停止寫入並存檔，做完一定要恢復
		if err := a.quiet(r, true); err != nil {
			return err
		}
		defer a.wake(j.id, r)
		for _, line := range []string{"save-off", "save-all flush"} {
			if _, err := a.d.Command(ctx, j.id, line); err != nil {
				return errors.Join(spec.Say("這台現在收不到指令。剛開機的話等一下再試，不然先關機就可以做了"), err)
			}
		}
	}
	dir, err := a.k.Mount(j.id)
	if err != nil {
		return err
	}
	prefix, only, extra, err := what(dir)
	if err != nil {
		return err
	}
	size, err := bundle.Size(dir, only...)
	if err != nil {
		return err
	}
	if a.k.FreeGB() < int(size>>30)+1+spare {
		return spec.Say("主機硬碟空間不夠，請聯絡管理員")
	}
	j.size.Store(size)
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return err
	}
	tmp := out + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// 檔案邊打包邊長大也不能超過先前算的空間
	err = bundle.Write(ctx, &capped{f, size + 1<<30}, dir, prefix, only, extra, j.bytes.Store)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recs[j.id] != r || r.rev != rev {
		return spec.Say("做到一半伺服器開關機了，內容可能不完整，請再試一次")
	}
	return os.Rename(tmp, out)
}

type capped struct {
	f    *os.File
	left int64
}

func (c *capped) Write(b []byte) (int, error) {
	if c.left -= int64(len(b)); c.left < 0 {
		return 0, spec.Say("打包時檔案一直變大，請先關機再打包")
	}
	return c.f.Write(b)
}

// quiet 記下「遊戲現在停止寫入」，主機程式當掉後下次啟動才知道要恢復。
func (a *Agent) quiet(r *record, on bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r.Quiet = on
	return a.save()
}

// wake 恢復寫入。遊戲已經關掉也沒關係，重開後本來就會寫入。
func (a *Agent) wake(id string, r *record) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := range 5 {
		if i > 0 {
			time.Sleep(a.cfg.Retry)
		}
		if _, err := a.d.Command(ctx, id, "save-on"); err == nil {
			break
		} else if in, e := a.d.Inspect(ctx, id); e == nil && !in.Running {
			break
		} else if i == 4 {
			log.Printf("%s 沒辦法恢復寫入，要重開這台：%v", id, err)
		}
	}
	if err := a.quiet(r, false); err != nil {
		log.Print(err)
	}
}

// bundleOf 是頁面要顯示的打包狀態。呼叫前要先拿 a.mu。
func (a *Agent) bundleOf(id string) *spec.Bundle {
	if j := a.job; j != nil && j.id == id && j.kind == "bundle" {
		return &spec.Bundle{State: "packing", Percent: j.percent()}
	}
	if msg := a.failed[id]; msg != "" {
		return &spec.Bundle{State: "error", Error: msg}
	}
	if st, err := os.Stat(a.zip(id)); err == nil {
		return &spec.Bundle{State: "ready", Size: st.Size(), At: st.ModTime().Unix(), Until: st.ModTime().Add(bundleKeep).Unix()}
	}
	return nil
}

// OpenBundle 開啟打包好的檔案。
func (a *Agent) OpenBundle(id string) (*os.File, time.Time, error) {
	if err := a.has(id); err != nil {
		return nil, time.Time{}, err
	}
	f, err := os.Open(a.zip(id))
	if err != nil {
		return nil, time.Time{}, spec.Say("還沒有打包好的檔案，先按「打包」")
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, time.Time{}, err
	}
	return f, st.ModTime(), nil
}

// dropFiles 停下這台的打包或備份，並刪掉打包好的檔案。
// 可以還原的，把設定放進垃圾桶、備份留著；沒建成的就不留了。
func (a *Agent) dropFiles(id string) error {
	a.mu.Lock()
	j := a.job
	a.mu.Unlock()
	if j != nil && j.id == id {
		j.cancel()
		<-j.done
	}
	os.Remove(a.zip(id))
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failed, id)
	if r := a.recs[id]; r != nil && r.Bin {
		return a.bin(r)
	}
	return os.RemoveAll(a.backupDir(id))
}

func (a *Agent) purgeBundles(now time.Time) {
	l, _ := filepath.Glob(filepath.Join(a.cfg.Root, "bundle", "*.zip"))
	for _, p := range l {
		if st, err := os.Stat(p); err == nil && now.Sub(st.ModTime()) > bundleKeep {
			os.Remove(p)
		}
	}
}

// resume 收拾上次打包到一半留下的東西。
func (a *Agent) resume() {
	l, _ := filepath.Glob(filepath.Join(a.cfg.Root, "bundle", "*.tmp"))
	m, _ := filepath.Glob(filepath.Join(a.cfg.Root, "backup", "*", "*.tmp"))
	for _, p := range append(l, m...) {
		os.Remove(p)
	}
	for id, r := range a.recs {
		if r.Quiet {
			a.bg.Go(func() { a.wake(id, r) })
		}
	}
}

func howto(sv spec.Server) string {
	env := []string{}
	for _, e := range sv.Env() {
		k, _, _ := strings.Cut(e, "=")
		switch k {
		case "EULA", "TYPE", "VERSION", "MODRINTH_MODPACK", "CF_PAGE_URL":
			env = append(env, "-e "+k+"='"+strings.ReplaceAll(strings.SplitN(e, "=", 2)[1], "'", "")+"'")
		}
	}
	java, _ := spec.JavaTag(sv.Version) // 建立時驗證過
	s := fmt.Sprintf(`%s（Minecraft %s）的完整備份：世界、模組、設定都在這個資料夾裡。

只想要世界
  把 world 資料夾複製到你電腦的 .minecraft/saves 裡，就能單人玩。
  有裝模組的話，要裝一樣的模組。

在別台電腦開同一台伺服器（要先裝 Docker）
  在這個資料夾裡執行：

  docker run -it -p 25565:25565 -e MEMORY=%dM %s -v "$PWD":/data %s

  名單在 whitelist.json，管理者在 ops.json。
`, sv.Name, sv.Version, sv.MemMB*75/100, strings.Join(env, " "), dock.Image+java)
	if sv.Kind == spec.CurseForge {
		s += "  CurseForge 的模組包還要加上你自己的金鑰：-e CF_API_KEY='…'（到 console.curseforge.com 申請）\n"
	}
	return strings.ReplaceAll(s, "\n", "\r\n") // Windows 的記事本才會換行
}
