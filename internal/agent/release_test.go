package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/bundle"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

const mrManifest = ".modrinth-modpack-manifest.json"

// install 假裝安裝程式裝好了這一版。
func (w *world) install(t *testing.T, version string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(w.k.data, mrManifest), []byte(`{"@type":"x","files":["mods/a.jar"],"projectSlug":"x","versionId":"`+version+`"}`), 0o644))
}

func (w *world) status(t *testing.T, id string) spec.Status {
	t.Helper()
	l, err := w.a.List(ctx)
	must(t, err)
	return l[id]
}

// modded 是裝好 1 版、正在玩的模組包伺服器，世界內容是 text。
func modded(t *testing.T, text string) (w *world, id string, level func(set ...string) string) {
	t.Helper()
	w, s, _ := packed(t)
	level = func(set ...string) string {
		p := filepath.Join(w.k.data, "world/level.dat")
		if len(set) > 0 {
			os.MkdirAll(filepath.Dir(p), 0o755)
			must(t, os.WriteFile(p, []byte(set[0]), 0o644))
		}
		b, _ := os.ReadFile(p)
		return string(b)
	}
	level(text)
	w.install(t, "version1")
	w.up(s.ID)
	w.wait(t, s.ID, "running")
	return w, s.ID, level
}

// 第一次裝了哪一版，以後開機就都是那一版，不會自己升級。
func TestPinsInstalledVersion(t *testing.T) {
	w, id, _ := modded(t, "一")
	if w.last().File != "" {
		t.Error("第一次還不知道會裝到哪一版")
	}
	if r := w.status(t, id).Release; r.File != "version1" || r.Was != "" {
		t.Errorf("開好就要知道是哪一版：%+v", r)
	}
	must(t, w.a.Restart(ctx, id))
	w.a.bg.Wait()
	if w.last().File != "version1" {
		t.Errorf("重開後要指定同一版：%+v", w.last())
	}
	w.open(t)
	if r := w.status(t, id).Release; r.File != "version1" {
		t.Errorf("主機程式重開後還要記得：%+v", r)
	}
}

// 這個功能上線前就裝好、現在關著的：下次開機前就要鎖住，不然那一次就升級了。
func TestPinsOldServers(t *testing.T) {
	w, id, _ := modded(t, "一")
	must(t, w.a.Stop(ctx, id))
	w.wait(t, id, "stopped")
	w.a.mu.Lock()
	w.a.recs[id].Server.File = ""
	must(t, w.a.save())
	w.a.mu.Unlock()
	w.open(t)
	must(t, w.a.Start(ctx, id))
	if w.last().File != "version1" {
		t.Errorf("%+v", w.last())
	}
}

// 紀錄在伺服器自己的資料夾裡，模組改得到：壞的、指到外面的都不能信，也不能讓伺服器開不起來。
func TestPinIgnoresGarbage(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.json")
	must(t, os.WriteFile(outside, []byte(`{"versionId":"version9"}`), 0o644))
	for name, set := range map[string]func(p string) error{
		"不是 JSON": func(p string) error { return os.WriteFile(p, []byte("x"), 0o644) },
		"亂寫的版本":   func(p string) error { return os.WriteFile(p, []byte(`{"versionId":"../../etc"}`), 0o644) },
		"指到外面":    func(p string) error { return os.Symlink(outside, p) },
		"是資料夾":    func(p string) error { return os.Mkdir(p, 0o755) },
		"沒有":      func(string) error { return nil },
	} {
		w, id, _ := modded(t, "一")
		must(t, w.a.Stop(ctx, id))
		w.wait(t, id, "stopped")
		w.a.mu.Lock()
		w.a.recs[id].Server.File = ""
		w.a.mu.Unlock()
		p := filepath.Join(w.k.data, mrManifest)
		os.Remove(p)
		must(t, set(p))
		must(t, w.a.Start(ctx, id))
		if w.last().File != "" {
			t.Errorf("%s：%+v", name, w.last())
		}
	}
}

func TestPinCurseForge(t *testing.T) {
	w := setup(t)
	w.k.data = t.TempDir()
	s := sv("a", "amy", 4096)
	s.Kind, s.Pack = spec.CurseForge, "https://www.curseforge.com/minecraft/modpacks/x"
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	must(t, os.WriteFile(filepath.Join(w.k.data, ".curseforge-manifest.json"), []byte(`{"slug":"x","modId":5,"fileId":7243862}`), 0o644))
	w.up(s.ID)
	w.wait(t, s.ID, "running")
	if r := w.status(t, s.ID).Release; r.File != "7243862" {
		t.Errorf("%+v", r)
	}
}

// 補裝模組要刪掉安裝紀錄重裝一次；刪之前先記住版本，不然會裝到別版。
func TestHealKeepsPin(t *testing.T) {
	w, s, _ := packed(t)
	w.install(t, "version1")
	w.d.log = noLib
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	if x := w.last(); w.has(mrManifest) || len(x.Need) == 0 || x.File != "version1" {
		t.Errorf("%+v", x)
	}
}

// 更新：先關機、存一份世界、換版本，再開回來。不滿意可以整個換回去。
func TestUpdate(t *testing.T) {
	w, id, level := modded(t, "舊版的世界")
	w.d.stopGate = make(chan struct{})
	must(t, w.a.Update(ctx, id, "version2"))
	if st := w.status(t, id); st.State != "updating" {
		t.Errorf("%+v", st)
	}
	if h, _ := w.a.Host(ctx); h.UsedMB != 4096 {
		t.Error("等一下要開回來，記憶體要留著：", h.UsedMB)
	}
	for _, err := range []error{w.a.Start(ctx, id), w.a.Delete(ctx, id), w.a.Update(ctx, id, "version3")} {
		if !errors.Is(err, agentclient.ErrBusy) {
			t.Error(err)
		}
	}
	close(w.d.stopGate)
	b := w.saved(t, id)
	r := w.status(t, id).Release
	if x := w.last(); x.File != "version2" || !w.d.c[id].Running {
		t.Fatalf("%+v %+v", x, w.d.c[id])
	}
	if !slices.Equal(kinds(b), []string{"update"}) || r.File != "version2" || r.Was != "version1" || r.WasAt != b.List[0].At || r.Error != "" {
		t.Fatalf("%+v %+v", b, r)
	}
	w.open(t) // 重開程式後還換得回去
	w.a.cfg.Retry = time.Millisecond
	w.up(id)
	w.install(t, "version2")
	w.wait(t, id, "running")

	level("新版弄壞的世界")
	must(t, w.a.Rollback(ctx, id))
	b = w.saved(t, id)
	r = w.status(t, id).Release
	if x := w.last(); x.File != "version1" || level() != "舊版的世界" || !w.d.c[id].Running {
		t.Fatalf("%+v %s", x, level())
	}
	if !slices.Equal(kinds(b), []string{"before", "update"}) || r.File != "version1" || r.Was != "" || r.Error != "" {
		t.Errorf("%+v %+v", b, r)
	}
	if err := w.a.Rollback(ctx, id); err == nil {
		t.Error("沒有上一版可以換了")
	}
}

// 本來關著或休眠的不用開；開不起來的更新完要自己試。
func TestUpdateStopped(t *testing.T) {
	w, id, _ := modded(t, "一")
	must(t, w.a.halt(id, false, true))
	w.wait(t, id, "stopped")
	starts := w.d.starts
	must(t, w.a.Update(ctx, id, "version2"))
	w.saved(t, id)
	if st := w.status(t, id); w.d.starts != starts || !st.Asleep || st.Release.File != "version2" {
		t.Errorf("%+v", st)
	}
	must(t, w.a.Start(ctx, id))
	if w.last().File != "version2" {
		t.Errorf("%+v", w.last())
	}
	w.a.mu.Lock()
	w.a.recs[id].Why, w.a.recs[id].Tries = "壞了", 2
	w.a.mu.Unlock()
	w.exit(id, 1)
	must(t, w.a.Update(ctx, id, "version3"))
	w.saved(t, id)
	if st := w.status(t, id); w.d.starts != starts+2 || w.last().File != "version3" || st.Reason != "" {
		t.Errorf("%d %+v", w.d.starts-starts, st)
	}
	if b := w.status(t, id).Backups; len(b.List) != 1 {
		t.Errorf("更新前的只留最近一份：%+v", b.List)
	}
}

// 世界沒存成就不能更新；要照原本的版本開回來，並說原因。
func TestUpdateFails(t *testing.T) {
	w, id, _ := modded(t, "一")
	w.k.free = 1
	must(t, w.a.Update(ctx, id, "version2"))
	w.saved(t, id)
	r := w.status(t, id).Release
	if r.File != "version1" || r.Was != "" || !strings.Contains(r.Error, "沒有更新") || !w.d.c[id].Running {
		t.Errorf("%+v", r)
	}
	w.k.free = 0
	must(t, w.a.Update(ctx, id, "version2"))
	w.saved(t, id)
	if r = w.status(t, id).Release; r.File != "version2" || r.Error != "" {
		t.Errorf("成功就不用再顯示上次的錯誤：%+v", r)
	}

	// 換回去的時候世界解不開：世界和版本都要留在新的這邊
	w.a.unzip = func(ctx context.Context, src, dir string, uid int, f func(int64)) error {
		if strings.Contains(src, "update") {
			return errors.New("寫不進去 /secret/path")
		}
		return bundle.Restore(ctx, src, dir, uid, f)
	}
	must(t, w.a.Rollback(ctx, id))
	w.saved(t, id)
	if r = w.status(t, id).Release; r.File != "version2" || r.Was != "version1" || !strings.Contains(r.Error, "原本") || strings.Contains(r.Error, "secret") || !w.d.c[id].Running {
		t.Errorf("%+v", r)
	}
}

func TestUpdateRefuses(t *testing.T) {
	w, id, _ := modded(t, "一")
	starts := w.d.starts
	must(t, w.a.Update(ctx, id, "version1")) // 已經是這一版
	w.a.bg.Wait()
	for _, x := range []string{"", "1.2.0", "../../etc"} {
		if w.a.Update(ctx, id, x) == nil {
			t.Errorf("%q 不該過", x)
		}
	}
	if err := w.a.Update(ctx, strings.Repeat("b", 12), "version2"); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
	if w.a.Rollback(ctx, id) == nil {
		t.Error("沒更新過")
	}
	b := sv("b", "bob", 1024)
	b.Kind = spec.Vanilla
	must(t, w.a.Create(ctx, b))
	if w.a.Update(ctx, b.ID, "version2") == nil {
		t.Error("原版沒有模組包")
	}
	if w.d.starts != starts || w.status(t, id).Release.File != "version1" {
		t.Error("都不該動到伺服器")
	}
}

func modJar(t *testing.T, id string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("fabric.mod.json")
	must(t, err)
	f.Write([]byte(`{"id":"` + id + `","name":"Cool HUD","version":"1"}`))
	must(t, z.Close())
	return b.Bytes()
}

// 以前就拿掉過的模組，世界裡沒有它的東西；新版換了檔名又出現的話，可以再拿掉。沒拿掉過的照舊不動。
func TestUpdateDropsKnown(t *testing.T) {
	for _, known := range []bool{true, false} {
		w, s, _ := packed(t)
		if known {
			w.d.log = strings.ReplaceAll(broken, "hud-1.jar", "hud-0.jar")
			must(t, os.WriteFile(filepath.Join(w.k.data, "mods/hud-0.jar"), modJar(t, "coolhud"), 0o644))
			w.exit(s.ID, 1)
			w.a.Sample(ctx)
		}
		must(t, os.WriteFile(filepath.Join(w.k.data, "mods/hud-1.jar"), modJar(t, "coolhud"), 0o644))
		w.d.log = bootLine
		w.d.set(s.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5})
		w.a.Sample(ctx)
		w.d.log = broken
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
		if w.has("mods/hud-1.jar") == known {
			t.Errorf("以前拿掉過=%v：檔案還在=%v", known, !known)
		}
	}
}

func TestUpdateHTTP(t *testing.T) {
	w, id, _ := modded(t, "一")
	sock := filepath.Join(t.TempDir(), "a.sock")
	ln, err := Listen(sock)
	must(t, err)
	srv := &http.Server{Handler: Handler(w.a)}
	go srv.Serve(ln)
	defer srv.Close()
	var c agentclient.API = agentclient.New(sock)
	must(t, c.Update(ctx, id, "version2"))
	w.saved(t, id)
	l, err := c.List(ctx)
	must(t, err)
	if r := l[id].Release; r.File != "version2" || r.Was != "version1" {
		t.Errorf("%+v", r)
	}
	must(t, c.Rollback(ctx, id))
	w.saved(t, id)
	if r := w.status(t, id).Release; r.File != "version1" {
		t.Errorf("%+v", r)
	}
	if err := c.Update(ctx, id, "x"); err == nil {
		t.Error("亂寫的版本")
	}
}
