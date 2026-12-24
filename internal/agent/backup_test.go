package agent

import (
	"archive/zip"
	"context"
	"errors"
	"io"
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

// played 是裝好、開過、現在關著的一台，世界內容是 text。
func played(t *testing.T, text string) (w *world, id string, level func(set ...string) string) {
	t.Helper()
	w = setup(t)
	w.cfg.Retry = time.Millisecond
	w.open(t)
	w.k.data = t.TempDir()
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
	must(t, os.WriteFile(filepath.Join(w.k.data, "server.properties"), []byte("a=b"), 0o644))
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Start(ctx, a.ID))
	w.up(a.ID)
	w.wait(t, a.ID, "running")
	must(t, w.a.Stop(ctx, a.ID))
	w.wait(t, a.ID, "stopped")
	return w, a.ID, level
}

func (w *world) up(id string) {
	w.d.set(id, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: time.Now().Unix()})
}

// saved 等備份或還原做完。
func (w *world) saved(t *testing.T, id string) spec.Backups {
	t.Helper()
	w.a.bg.Wait()
	l, err := w.a.List(ctx)
	must(t, err)
	if l[id].Backups.Job != "" {
		t.Fatal("還沒做完")
	}
	return l[id].Backups
}

func kinds(b spec.Backups) (out []string) {
	for _, x := range b.List {
		out = append(out, x.Kind)
	}
	return
}

func TestBackup(t *testing.T) {
	w, id, level := played(t, "第一天")
	w.d.lines = nil
	must(t, w.a.Backup(ctx, id))
	b := w.saved(t, id)
	if len(b.List) != 1 || b.List[0].Kind != "manual" || b.List[0].Size == 0 || b.Error != "" || len(w.d.lines) != 0 {
		t.Fatalf("%+v %q", b, w.d.lines)
	}
	f, _, err := w.a.OpenBackup(id, b.List[0].At)
	must(t, err)
	st, _ := f.Stat()
	z, err := zip.NewReader(f, st.Size())
	must(t, err)
	names := []string{}
	for _, x := range z.File {
		names = append(names, x.Name)
	}
	f.Close()
	if !slices.Equal(names, []string{"world/", "world/level.dat"}) {
		t.Error("只要世界：", names)
	}

	// 開著的：先停止寫入，做完恢復
	must(t, w.a.Start(ctx, id))
	w.up(id)
	must(t, w.a.Backup(ctx, id))
	b = w.saved(t, id)
	if want := []string{"save-off", "save-all flush", "save-on"}; len(b.List) != 2 || !slices.Equal(w.d.lines, want) {
		t.Errorf("%+v %q", b, w.d.lines)
	}
	if b.List[0].At <= b.List[1].At {
		t.Error("新的在前面")
	}

	// 手動的只留最近 3 份
	for range 3 {
		must(t, w.a.Backup(ctx, id))
		b = w.saved(t, id)
	}
	if len(b.List) != 3 {
		t.Error(len(b.List))
	}

	// 失敗要說原因，不能留下半份，也不能蓋掉舊的
	os.RemoveAll(filepath.Join(w.k.data, "world"))
	must(t, w.a.Backup(ctx, id))
	if b = w.saved(t, id); !strings.Contains(b.Error, "世界") || len(b.List) != 3 {
		t.Errorf("%+v", b)
	}
	level("回來了")
	w.k.free = 1
	must(t, w.a.Backup(ctx, id))
	if b = w.saved(t, id); !strings.Contains(b.Error, "空間") {
		t.Errorf("%+v", b)
	}
	w.k.free = 0
	if l, _ := filepath.Glob(filepath.Join(w.cfg.Root, "backup", id, "*")); len(l) != 3 {
		t.Error(l)
	}
	must(t, w.a.Backup(ctx, id))
	if b = w.saved(t, id); b.Error != "" {
		t.Error("成功就不用再顯示上次的錯誤")
	}

	// 別台不能拿；刪除伺服器後先留著，還原時還用得到（7 天後清掉看 TestTrashPurge）
	if _, _, err := w.a.OpenBackup(id, 5); err == nil {
		t.Error("沒有這一份")
	}
	if _, _, err := w.a.OpenBackup(strings.Repeat("b", 12), b.List[0].At); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
	must(t, w.a.Delete(ctx, id))
	if _, err := os.Stat(filepath.Join(w.cfg.Root, "backup", id)); err != nil {
		t.Error("備份不見了：", err)
	}
}

func TestBackupNeedsAWorld(t *testing.T) {
	w := setup(t)
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	if err := w.a.Backup(ctx, a.ID); err == nil || !strings.Contains(err.Error(), "世界") {
		t.Error(err)
	}
	if err := w.a.Backup(ctx, strings.Repeat("b", 12)); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

// 每天 04:20 自動備份有玩過的；沒開過的不用再備份一次。
func TestDailyBackup(t *testing.T) {
	w, id, _ := played(t, "一")
	day := time.Date(2026, 12, 24, 4, 19, 0, 0, time.Local)
	now := day
	w.a.now = func() time.Time { return now }
	w.a.mu.Lock()
	w.a.recs[id].NextBackup = nextBackup(day.Add(-time.Hour)).Unix()
	w.a.mu.Unlock()
	run := func(t0 time.Time) spec.Backups {
		t.Helper()
		now = t0
		w.a.backups()
		return w.saved(t, id)
	}
	if b := run(day); len(b.List) != 0 {
		t.Error("時間還沒到")
	}
	b := run(day.Add(time.Minute))
	if !slices.Equal(kinds(b), []string{"auto"}) || w.a.recs[id].NextBackup != day.Add(24*time.Hour+time.Minute).Unix() {
		t.Fatalf("%+v", b)
	}
	if b = run(day.Add(time.Hour)); len(b.List) != 1 {
		t.Error("一天一次")
	}
	if b = run(day.Add(25 * time.Hour)); len(b.List) != 1 {
		t.Error("這天沒開過，不用再備份")
	}

	// 開過就要；主機程式重開也要記得。最多留 7 份
	must(t, w.a.Start(ctx, id))
	w.up(id)
	old := w.a.now
	w.open(t)
	w.a.now = old
	for i := range 8 {
		b = run(day.Add(time.Duration(i+2)*24*time.Hour + time.Minute))
	}
	if len(b.List) != 7 || b.List[0].At != day.Add(9*24*time.Hour+time.Minute).Unix() {
		t.Errorf("%d %+v", len(b.List), b.List)
	}

	// 關機後還有最後一次要備份，之後就不用
	must(t, w.a.Stop(ctx, id))
	w.a.bg.Wait()
	run(day.Add(10*24*time.Hour + time.Minute))
	last := run(day.Add(11*24*time.Hour + time.Minute)).List[0].At
	if last != day.Add(10*24*time.Hour+time.Minute).Unix() {
		t.Error(time.Unix(last, 0))
	}
	must(t, w.a.Start(ctx, id))
	w.up(id)

	// 失敗的話一小時後再試
	w.k.free = 30 // 手動夠用，自動的要留更多
	b = run(day.Add(12*24*time.Hour + time.Minute))
	if b.Error == "" || b.List[0].At != last {
		t.Errorf("%+v", b)
	}
	w.k.free = 0
	if b = run(day.Add(12*24*time.Hour + 50*time.Minute)); b.List[0].At != last {
		t.Error("還沒過一小時")
	}
	if b = run(day.Add(12*24*time.Hour + 62*time.Minute)); b.List[0].At == last || b.Error != "" {
		t.Errorf("%+v", b)
	}
	if w.a.recs[id].NextBackup != day.Add(13*24*time.Hour+time.Minute).Unix() {
		t.Error("補做完，下次還是照原本的時間")
	}
}

func TestRestore(t *testing.T) {
	w, id, level := played(t, "好好的")
	must(t, w.a.Backup(ctx, id))
	good := w.saved(t, id).List[0].At
	level("被炸掉了")
	must(t, os.WriteFile(filepath.Join(w.k.data, "world/creeper"), []byte("x"), 0o644))
	starts := w.d.starts
	must(t, w.a.Restore(ctx, id, good))
	b := w.saved(t, id)
	if level() != "好好的" || b.Error != "" || !slices.Equal(kinds(b), []string{"before", "manual"}) {
		t.Fatalf("%s %+v", level(), b)
	}
	if _, err := os.Stat(filepath.Join(w.k.data, "world/creeper")); err == nil {
		t.Error("後來多出來的檔案要不見")
	}
	if w.d.starts != starts {
		t.Error("本來關著就不用開")
	}

	// 後悔了，還原前的那份也能還原
	must(t, w.a.Restore(ctx, id, b.List[0].At))
	if w.saved(t, id); level() != "被炸掉了" {
		t.Error(level())
	}

	// 開著的：先關機，做完自己開回來；中間不能開關機
	must(t, w.a.Start(ctx, id))
	w.up(id)
	w.d.stopGate = make(chan struct{})
	w.a.unzip = func(ctx context.Context, src, dir string, uid int, f func(int64)) error {
		w.d.set(id, dock.Info{Exists: true, StartedAt: 5}) // 真的遊戲關機時代碼是 0
		if h, _ := w.a.Host(ctx); h.UsedMB != 2048 {
			t.Error("等一下要開回來，記憶體要留著：", h.UsedMB)
		}
		return bundle.Restore(ctx, src, dir, uid, f)
	}
	must(t, w.a.Restore(ctx, id, good))
	l, _ := w.a.List(ctx)
	if l[id].State != "restoring" || l[id].Backups.Job != "restore" {
		t.Errorf("%+v", l[id])
	}
	if err := w.a.Start(ctx, id); !errors.Is(err, agentclient.ErrBusy) {
		t.Error(err)
	}
	if err := w.a.Delete(ctx, id); !errors.Is(err, agentclient.ErrBusy) {
		t.Error(err)
	}
	close(w.d.stopGate)
	w.saved(t, id)
	if i := w.d.c[id]; level() != "好好的" || !i.Running {
		t.Errorf("%s %+v", level(), i)
	}

	// 沒有這份備份，或備份檔壞了：世界和遊戲都不能動
	w.d.stopGate = nil
	if err := w.a.Restore(ctx, id, 5); err == nil {
		t.Error("沒有這一份")
	}
	level("新的進度")
	w.a.mu.Lock()
	w.a.recs[id].Dirty = false
	w.a.mu.Unlock()
	p := w.a.backupFile(id, spec.Backup{At: good, Kind: "manual"})
	raw, _ := os.ReadFile(p)
	must(t, os.WriteFile(p, raw[:len(raw)/2], 0o600))
	starts = w.d.starts
	must(t, w.a.Restore(ctx, id, good))
	if b = w.saved(t, id); level() != "新的進度" || b.Error == "" || w.d.starts != starts || !w.d.c[id].Running || !w.a.recs[id].Dirty {
		t.Errorf("%s %+v", level(), b)
	}
}

// 還原到一半主機程式當掉：下次啟動要接著做完，不能留下半個世界。
func TestRestoreInterrupted(t *testing.T) {
	w, id, level := played(t, "好好的")
	must(t, w.a.Backup(ctx, id))
	good := w.saved(t, id).List[0].At
	level("只解到一半")
	w.a.mu.Lock()
	w.a.recs[id].Restoring = good
	must(t, w.a.save())
	w.a.mu.Unlock()
	w.open(t)
	if b := w.saved(t, id); level() != "好好的" || b.Error != "" || w.a.recs[id].Restoring != 0 {
		t.Errorf("%s %+v", level(), b)
	}
}

// 解到一半失敗（例如硬碟滿了）：換回原本的世界。
func TestRestoreFallsBack(t *testing.T) {
	w, id, level := played(t, "好好的")
	must(t, w.a.Backup(ctx, id))
	good := w.saved(t, id).List[0].At
	level("現在的")
	w.a.unzip = func(ctx context.Context, src, dir string, uid int, f func(int64)) error {
		if strings.Contains(src, "manual") {
			os.RemoveAll(filepath.Join(w.k.data, "world"))
			return errors.New("寫不進去 /secret/path")
		}
		return bundle.Restore(ctx, src, dir, uid, f)
	}
	must(t, w.a.Restore(ctx, id, good))
	if b := w.saved(t, id); level() != "現在的" || !strings.Contains(b.Error, "原本") || strings.Contains(b.Error, "secret") {
		t.Errorf("%s %+v", level(), b)
	}
}

func TestBackupHTTP(t *testing.T) {
	w, id, level := played(t, "好好的")
	sock := filepath.Join(t.TempDir(), "a.sock")
	ln, err := Listen(sock)
	must(t, err)
	srv := &http.Server{Handler: Handler(w.a)}
	go srv.Serve(ln)
	defer srv.Close()
	var c agentclient.API = agentclient.New(sock)
	must(t, c.Backup(ctx, id))
	b := w.saved(t, id)
	resp, err := c.Download(ctx, id, b.List[0].At, "GET", nil)
	must(t, err)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if int64(len(raw)) != b.List[0].Size {
		t.Error(len(raw))
	}
	level("壞了")
	must(t, c.Restore(ctx, id, b.List[0].At))
	if w.saved(t, id); level() != "好好的" {
		t.Error(level())
	}
}

// 兩份都解不開：不能讓半個世界開起來，要能再還原一次，而且不能把壞的世界存成備份。
func TestRestoreFailsTwice(t *testing.T) {
	w, id, level := played(t, "好好的")
	must(t, w.a.Backup(ctx, id))
	good := w.saved(t, id).List[0].At
	must(t, w.a.Start(ctx, id))
	w.up(id)
	w.a.unzip = func(context.Context, string, string, int, func(int64)) error {
		level("半個世界")
		return errors.New("寫不進去")
	}
	must(t, w.a.Restore(ctx, id, good))
	if b := w.saved(t, id); b.Error == "" || w.d.c[id].Running {
		t.Errorf("%+v", b)
	}
	if err := w.a.Start(ctx, id); err == nil || !strings.Contains(err.Error(), "還原") {
		t.Error(err)
	}
	w.a.unzip = bundle.Restore
	must(t, w.a.Restore(ctx, id, good))
	if b := w.saved(t, id); level() != "好好的" || b.Error != "" || len(b.List) != 2 {
		t.Errorf("%s %+v", level(), b)
	}
	must(t, w.a.Start(ctx, id))
}

// 這個功能上線前就在的伺服器：馬上補第一份；失敗了也要繼續試。
func TestFirstBackup(t *testing.T) {
	w, id, _ := played(t, "一")
	now := time.Now()
	w.a.now = func() time.Time { return now }
	w.a.mu.Lock()
	w.a.recs[id].NextBackup, w.a.recs[id].Dirty = 0, false
	w.a.mu.Unlock()
	w.k.free = 30
	w.a.backups()
	if b := w.saved(t, id); b.Error == "" {
		t.Error("空間不夠要說")
	}
	w.k.free = 0
	now = now.Add(61 * time.Minute)
	w.a.backups()
	if b := w.saved(t, id); len(b.List) != 1 || b.Error != "" {
		t.Errorf("%+v", b)
	}
}
