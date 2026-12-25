package agent

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

var ctx = context.Background()

// fakeDock 記住每個容器的狀態，行為跟 Docker 一樣（沒建立就不能開）。
type fakeDock struct {
	clock      func(line string) string // 回答遊戲時間
	lines      []string                 // 下過的指令
	made       []spec.Server
	listed     string // 遊戲裡現在的名單
	noRcon     bool
	mu         sync.Mutex
	c          map[string]dock.Info
	ips        map[string]string
	failCreate bool
	stopGate   chan struct{} // 有設的話，關機要等它
	calls      int
	log        string
	starts     int
	kills      int
	hang       bool                  // Inspect 不回應
	onCreate   func(id string) error // 建容器的當下
}

func newDock() *fakeDock { return &fakeDock{c: map[string]dock.Info{}, ips: map[string]string{}} }

func (f *fakeDock) lock() func() { f.mu.Lock(); f.calls++; return f.mu.Unlock }

func (f *fakeDock) EnsureNetwork(context.Context) error { return nil }
func (f *fakeDock) Create(_ context.Context, sv spec.Server, ip, _ string) error {
	if f.onCreate != nil {
		if err := f.onCreate(sv.ID); err != nil {
			return err
		}
	}
	defer f.lock()()
	if f.failCreate {
		return errors.New("docker 壞了")
	}
	f.c[sv.ID], f.ips[sv.ID] = dock.Info{Exists: true, MemMB: sv.MemMB}, ip
	f.made = append(f.made, sv)
	return nil
}
func (f *fakeDock) Start(_ context.Context, id string) error {
	defer f.lock()()
	if !f.c[id].Exists {
		return errors.New("沒有這個容器")
	}
	f.starts++
	f.c[id] = dock.Info{Exists: true, Running: true, Health: "starting", StartedAt: time.Now().Unix(), MemMB: f.c[id].MemMB}
	return nil
}
func (f *fakeDock) Stop(_ context.Context, id string) error {
	if f.stopGate != nil {
		<-f.stopGate
	}
	defer f.lock()()
	i := f.c[id]
	i.Running, i.Health, i.ExitCode = false, "", 137 // 逾時被砍掉也算正常關機
	f.c[id] = i
	return nil
}
func (f *fakeDock) Kill(_ context.Context, id string) error {
	defer f.lock()()
	i := f.c[id]
	i.Running, i.Health, i.ExitCode, i.FinishedAt = false, "", 137, time.Now().Unix()
	f.c[id] = i
	f.kills++
	return nil
}
func (f *fakeDock) Remove(_ context.Context, id string) error {
	defer f.lock()()
	delete(f.c, id)
	return nil
}
func (f *fakeDock) Inspect(ctx context.Context, id string) (dock.Info, error) {
	f.mu.Lock()
	hang := f.hang
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return dock.Info{}, ctx.Err()
	}
	defer f.lock()()
	return f.c[id], nil
}
func (f *fakeDock) Logs(context.Context, string, int, bool) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.log)), nil
}
func (f *fakeDock) Command(_ context.Context, _, line string) (string, error) {
	defer f.lock()()
	if f.noRcon {
		return "", errors.New("還沒開好")
	}
	f.lines = append(f.lines, line)
	if line == "whitelist list" {
		return f.listed, nil
	}
	if strings.HasPrefix(line, "time query") && f.clock != nil {
		return f.clock(line), nil
	}
	return "收到 " + line, nil
}
func (f *fakeDock) Stats(context.Context, string) (dock.Usage, error) {
	return dock.Usage{MemMB: 512, CPU: 12.5, Rx: 7000, Tx: 9000}, nil
}

func (f *fakeDock) set(id string, i dock.Info) { defer f.lock()(); f.c[id] = i }

type fakeDisk struct {
	mu            sync.Mutex
	live, trashed []string
	mounts        int
	data          string // Mount 給的資料夾
	free          int
	onTrash       func()
	purge         []string // 下次清垃圾桶時，這幾台滿 7 天了
	noMount       bool
}

func (f *fakeDisk) Create(id string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live = append(f.live, id)
	return "/data/" + id, nil
}
func (f *fakeDisk) Mount(id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noMount {
		return "", errors.New("掛不起來")
	}
	f.mounts++
	if f.data != "" {
		return f.data, nil
	}
	return "/data/" + id, nil
}
func (f *fakeDisk) Trash(id string) error {
	if f.onTrash != nil {
		f.onTrash()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live = slices.DeleteFunc(f.live, func(x string) bool { return x == id })
	f.trashed = append(f.trashed, id)
	return nil
}
func (f *fakeDisk) Untrash(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.trashed, id) {
		return errors.New("垃圾桶裡沒有")
	}
	f.trashed = slices.DeleteFunc(f.trashed, func(x string) bool { return x == id })
	f.live = append(f.live, id)
	return nil
}
func (f *fakeDisk) Trashed() map[string]time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[string]time.Time{}
	for _, id := range f.trashed {
		m[id] = time.Unix(7000, 0)
	}
	return m
}
func (f *fakeDisk) Purge(time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gone := f.purge
	f.trashed = slices.DeleteFunc(f.trashed, func(x string) bool { return slices.Contains(gone, x) })
	f.purge = nil
	return gone, nil
}
func (f *fakeDisk) FreeGB() int { return cmp.Or(f.free, 100) }

type world struct {
	a      *Agent
	d      *fakeDock
	k      *fakeDisk
	cfg    Config
	reload int
	exits  int
}

func setup(t *testing.T) *world {
	w := &world{d: newDock(), k: &fakeDisk{}, cfg: Config{Root: t.TempDir(), PoolMB: 6144}}
	w.cfg.Routes = filepath.Join(w.cfg.Root, "routes.json")
	w.cfg.Reload = func() error { w.reload++; return nil }
	w.open(t)
	return w
}

func (w *world) open(t *testing.T) {
	t.Helper()
	var err error
	if w.a, err = New(ctx, w.cfg, w.d, w.k); err != nil {
		t.Fatal(err)
	}
	w.a.boot = time.Time{} // 測試機可能剛開機，不能拿它的開機時間來比
}

func (w *world) routes() string { b, _ := os.ReadFile(w.cfg.Routes); return string(b) }

func sv(id, name string, mem int) spec.Server {
	return spec.Server{ID: strings.Repeat(id, 12), Name: name, Owner: "amy", Kind: "forge", Version: "1.20.1",
		MemMB: mem, DiskGB: 5, CPU: 1, Players: []string{"Amy_1"}}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// 等背景的關機做完
func (w *world) wait(t *testing.T, id, state string) spec.Status {
	t.Helper()
	for range 200 {
		l, err := w.a.List(ctx)
		must(t, err)
		if l[id].State == state {
			return l[id]
		}
		time.Sleep(5 * time.Millisecond)
	}
	l, _ := w.a.List(ctx)
	t.Fatalf("一直沒變成 %s：%+v", state, l[id])
	return spec.Status{}
}

func TestLifecycle(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	w.wait(t, s.ID, "stopped")
	if want := `{"mappings":{"amy.mc.onlte.com":"10.231.0.10:25565"}}`; w.routes() != want || w.reload == 0 {
		t.Errorf("%s reload=%d", w.routes(), w.reload)
	}
	must(t, w.a.Start(ctx, s.ID))
	w.wait(t, s.ID, "installing")
	must(t, w.a.Start(ctx, s.ID)) // 已經開著再按一次沒關係
	w.d.set(s.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5})
	if st := w.wait(t, s.ID, "running"); st.StartedAt != 5 {
		t.Errorf("%+v", st)
	}
	must(t, w.a.Stop(ctx, s.ID))
	w.wait(t, s.ID, "stopped") // 結束碼 137，但是是自己關的
	must(t, w.a.Start(ctx, s.ID))
	w.wait(t, s.ID, "starting") // 裝過一次就不再叫安裝中
}

func TestStopping(t *testing.T) {
	w := setup(t)
	w.d.stopGate = make(chan struct{})
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	must(t, w.a.Stop(ctx, s.ID)) // 不等關機做完
	w.wait(t, s.ID, "stopping")
	for name, err := range map[string]error{"開": w.a.Start(ctx, s.ID), "刪": w.a.Delete(ctx, s.ID), "重開": w.a.Restart(ctx, s.ID)} {
		if !errors.Is(err, agentclient.ErrBusy) {
			t.Errorf("關機中%s：%v", name, err)
		}
	}
	close(w.d.stopGate)
	w.wait(t, s.ID, "stopped")
}

func TestRestart(t *testing.T) {
	w := setup(t)
	a, b := sv("a", "one", 4096), sv("b", "two", 4096)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, a.ID))
	w.d.stopGate = make(chan struct{})
	must(t, w.a.Restart(ctx, a.ID))
	if err := w.a.Start(ctx, b.ID); !errors.Is(err, agentclient.ErrFull) {
		t.Errorf("重開途中位子要留著：%v", err)
	}
	close(w.d.stopGate)
	w.wait(t, a.ID, "installing")
}

func TestPoolConcurrentStart(t *testing.T) {
	w := setup(t)
	a, b := sv("a", "one", 4096), sv("b", "two", 4096)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, id := range []string{a.ID, b.ID} {
		wg.Go(func() { errs[i] = w.a.Start(ctx, id) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), agentclient.ErrFull) {
		t.Errorf("%v", errs)
	}
}

func TestPoolCountsOnlyRunning(t *testing.T) {
	w := setup(t)
	a, b := sv("a", "one", 4096), sv("b", "two", 4096)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, a.ID))
	if h, _ := w.a.Host(ctx); h != (spec.Host{PoolMB: 6144, UsedMB: 4096, DiskFreeGB: 100}) {
		t.Errorf("%+v", h)
	}
	must(t, w.a.Stop(ctx, a.ID))
	w.wait(t, a.ID, "stopped")
	must(t, w.a.Start(ctx, b.ID))
	if err := w.a.Create(ctx, sv("c", "big", 6145)); err == nil {
		t.Error("比總額還大的永遠開不了，建立時就要擋")
	}
}

func TestDeleteKeepsData(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	must(t, w.a.Delete(ctx, s.ID))
	if len(w.d.c) != 0 || w.routes() != `{"mappings":{}}` || !slices.Equal(w.k.trashed, []string{s.ID}) {
		t.Errorf("%v %s %v", w.d.c, w.routes(), w.k.trashed)
	}
	if err := w.a.Start(ctx, s.ID); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
	must(t, w.a.Create(ctx, sv("b", "amy", 2048))) // 名字和 IP 都能再用
	if w.d.ips[strings.Repeat("b", 12)] != "10.231.0.10" {
		t.Error(w.d.ips)
	}
}

func TestCreateRollback(t *testing.T) {
	w := setup(t)
	w.d.failCreate = true
	s := sv("a", "amy", 4096)
	if w.a.Create(ctx, s) == nil {
		t.Fatal("應該失敗")
	}
	if len(w.k.live) != 0 || strings.Contains(w.routes(), "amy") {
		t.Errorf("%v %s", w.k.live, w.routes())
	}
	w.d.failCreate = false
	must(t, w.a.Create(ctx, s))
	if w.d.ips[s.ID] != "10.231.0.10" {
		t.Error("IP 沒還回來", w.d.ips)
	}
	if err := w.a.Create(ctx, sv("b", "amy", 2048)); err == nil {
		t.Error("同名要擋")
	}
	if err := w.a.Create(ctx, s); err == nil {
		t.Error("同編號要擋")
	}
}

func TestRecover(t *testing.T) {
	w := setup(t)
	a, b := sv("a", "one", 2048), sv("b", "two", 2048)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, a.ID))
	w.d.set(a.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 1})
	w.wait(t, a.ID, "running")
	before := w.routes()
	os.Remove(w.cfg.Routes)
	w.d.set(b.ID, dock.Info{}) // 容器被人清掉了，資料還在
	w.k.mounts = 0
	w.open(t)
	if w.routes() != before || w.k.mounts != 2 {
		t.Errorf("%s 掛載 %d 次", w.routes(), w.k.mounts)
	}
	w.wait(t, a.ID, "running")
	w.wait(t, b.ID, "stopped")
	must(t, w.a.Start(ctx, b.ID)) // 會自動重建容器
	w.wait(t, b.ID, "installing")
	w.d.set(a.ID, dock.Info{Exists: true, Running: true, Health: "starting", StartedAt: time.Now().Unix()})
	w.wait(t, a.ID, "starting") // 記得裝過了
}

// NUC 突然斷電：容器的結束碼不是 0，但不是伺服器的錯。
func TestHostRebooted(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.a.boot = time.Now().Add(time.Hour)
	w.d.set(s.ID, dock.Info{Exists: true, ExitCode: 255, StartedAt: time.Now().Unix()})
	w.wait(t, s.ID, "stopped")
	w.a.Sample(ctx)
	if w.d.starts != 1 {
		t.Error("主機重開後不能自己開起來")
	}
}

// 失敗後自動再試兩次，之後才算出錯。試的途中記憶體位子要留著。
func TestRetries(t *testing.T) {
	w := setup(t)
	s, b := sv("a", "amy", 4096), sv("b", "bob", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, s.ID))
	die := func() { w.d.set(s.ID, dock.Info{Exists: true, ExitCode: 1, StartedAt: time.Now().Unix()}) }
	for n := 2; n <= 3; n++ {
		die()
		w.wait(t, s.ID, "installing")
		if err := w.a.Start(ctx, b.ID); !errors.Is(err, agentclient.ErrFull) {
			t.Error("位子要留著：", err)
		}
		w.a.Sample(ctx)
		if w.d.starts != n {
			t.Fatalf("應該開第 %d 次，實際 %d", n, w.d.starts)
		}
	}
	die()
	w.a.Sample(ctx)
	w.wait(t, s.ID, "error")
	w.open(t) // agent 重啟也不能重算次數
	w.a.Sample(ctx)
	w.wait(t, s.ID, "error")
	if w.d.starts != 3 {
		t.Error("只能再試兩次：", w.d.starts)
	}
	must(t, w.a.Start(ctx, s.ID)) // 使用者自己再按就重新算
	die()
	w.a.Sample(ctx)
	if w.d.starts != 5 {
		t.Error(w.d.starts)
	}
}

// Docker 卡住時，不能連主控台和別的查詢都一起卡住。
func TestHungInspectDoesNotBlock(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	w.d.mu.Lock()
	w.d.hang = true
	w.d.mu.Unlock()
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	go w.a.List(c)
	go w.a.Host(c)
	time.Sleep(50 * time.Millisecond)
	done := make(chan bool)
	go func() { w.a.Logs(ctx, s.ID, 1); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("被卡住了")
	}
}

// 建立要好幾秒（甚至要下載），這段時間清單照樣要看得到，顯示安裝中。
func TestCreateDoesNotBlockList(t *testing.T) {
	w := setup(t)
	gate, in := make(chan struct{}), make(chan struct{})
	w.d.onCreate = func(string) error { close(in); <-gate; return nil }
	s := sv("a", "amy", 4096)
	done := make(chan error)
	go func() { done <- w.a.Create(ctx, s) }()
	<-in
	w.wait(t, s.ID, "installing")
	if err := w.a.Create(ctx, sv("b", "amy", 2048)); err == nil {
		t.Error("同名要擋")
	}
	if err := w.a.Delete(ctx, s.ID); !errors.Is(err, agentclient.ErrBusy) {
		t.Error(err)
	}
	if strings.Contains(w.routes(), "amy") {
		t.Error("還沒建好不要給網址")
	}
	close(gate)
	must(t, <-done)
	w.wait(t, s.ID, "stopped")
}

// 建立或刪除途中 agent 被砍掉，下次啟動要自己收乾淨。
func TestInterrupted(t *testing.T) {
	for _, when := range []string{"建立", "刪除"} {
		w := setup(t)
		s := sv("a", "amy", 4096)
		var then []byte
		snap := func() { then, _ = os.ReadFile(filepath.Join(w.cfg.Root, "servers.json")) }
		if when == "建立" {
			w.d.onCreate = func(string) error { snap(); return nil }
		}
		must(t, w.a.Create(ctx, s))
		if when == "刪除" {
			w.k.onTrash = snap
			must(t, w.a.Delete(ctx, s.ID))
			w.k.onTrash = nil
		}
		os.WriteFile(filepath.Join(w.cfg.Root, "servers.json"), then, 0o600) // 回到那個瞬間
		w.d.set(s.ID, dock.Info{Exists: true})
		w.k.trashed = nil
		w.open(t)
		if l, _ := w.a.List(ctx); len(l) != 0 || !slices.Equal(w.k.trashed, []string{s.ID}) || w.d.c[s.ID].Exists {
			t.Errorf("%s到一半沒收乾淨：%v %v %v", when, l, w.k.trashed, w.d.c)
		}
		w.d.onCreate = nil
		must(t, w.a.Create(ctx, sv("b", "amy", 2048))) // 名字放出來了
	}
}

// 部署時等背景的關機和重開做完。
func TestDrain(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.d.stopGate = make(chan struct{})
	must(t, w.a.Restart(ctx, s.ID))
	done := make(chan bool)
	go func() { w.a.Drain(); close(done) }()
	select {
	case <-done:
		t.Fatal("沒有等")
	case <-time.After(50 * time.Millisecond):
	}
	close(w.d.stopGate)
	<-done
	if w.d.starts != 2 {
		t.Error("重開要做完")
	}
}

func TestErrorHasLastLines(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.d.log = "x\nMinecraft version 1.20.99 not available from Forge\n"
	w.a.recs[s.ID].Tries = 2
	w.d.set(s.ID, dock.Info{Exists: true, ExitCode: 1, StartedAt: time.Now().Unix()})
	if st := w.wait(t, s.ID, "error"); len(st.LastLines) != 2 || !strings.Contains(st.Reason, "沒有這個遊戲版本") {
		t.Errorf("%+v", st)
	}
}

func TestStats(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.a.Sample(ctx)
	if st := w.wait(t, s.ID, "installing"); st.MemUsedMB != 512 || st.CPUPercent != 12.5 || st.NetRx != 7000 || st.NetTx != 9000 {
		t.Errorf("%+v", st)
	}
	must(t, w.a.Stop(ctx, s.ID))
	if st := w.wait(t, s.ID, "stopped"); st.MemUsedMB != 0 {
		t.Errorf("關機後用量要歸零 %+v", st)
	}
}

func TestPoolRequired(t *testing.T) {
	if _, err := New(ctx, Config{Root: t.TempDir()}, newDock(), &fakeDisk{}); err == nil {
		t.Error("沒設總額要拒絕啟動")
	}
}

// 走真的 HTTP：agent 不相信送來的東西。
func TestRevalidates(t *testing.T) {
	w := setup(t)
	h := Handler(w.a)
	w.d.calls = 0
	good, _ := json.Marshal(sv("a", "amy", 4096))
	for name, body := range map[string]string{
		"壞名字":     strings.Replace(string(good), `"amy"`, `"../x"`, 1),
		"壞版本":     strings.Replace(string(good), "1.20.1", "1.20.1;rm", 1),
		"壞編號":     strings.Replace(string(good), "aaaaaaaaaaaa", "../../etc", 1),
		"多的欄位":    strings.Replace(string(good), "{", `{"image":"evil",`, 1),
		"不是 JSON": "x",
		"後面還有東西":  string(good) + "{}",
	} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("POST", "/v1/servers", strings.NewReader(body)))
		if r.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	for _, p := range []string{"/v1/servers/AAAAAAAAAAAA/start", "/v1/servers/abc/stop", "/v1/servers/..%2f..%2fx/start"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("POST", p, nil))
		if r.Code != 400 && r.Code != 404 {
			t.Errorf("%s: %d", p, r.Code)
		}
	}
	if w.d.calls != 0 {
		t.Errorf("Docker 被呼叫了 %d 次", w.d.calls)
	}
}

// 客戶端和伺服端走一遍真的 unix socket，錯誤種類要傳得過去。
func TestClientOverSocket(t *testing.T) {
	w := setup(t)
	sock := filepath.Join(t.TempDir(), "a.sock")
	ln, err := Listen(sock)
	must(t, err)
	go http.Serve(ln, Handler(w.a))
	var c agentclient.API = agentclient.New(sock)
	a, b := sv("a", "one", 4096), sv("b", "two", 4096)
	must(t, c.Create(ctx, a))
	must(t, c.Create(ctx, b))
	must(t, c.Start(ctx, a.ID))
	if err := c.Start(ctx, b.ID); !errors.Is(err, agentclient.ErrFull) {
		t.Error(err)
	}
	if err := c.Stop(ctx, "ffffffffffff"); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
	if err := c.Create(ctx, sv("c", "one", 2048)); err == nil || !strings.Contains(err.Error(), "名字") {
		t.Error("要看得到原因：", err)
	}
	if l, err := c.List(ctx); err != nil || len(l) != 2 || l[a.ID].State != "installing" {
		t.Error(l, err)
	}
	if h, err := c.Host(ctx); err != nil || h.UsedMB != 4096 {
		t.Error(h, err)
	}
	if out, err := c.Command(ctx, a.ID, "say hi"); err != nil || out != "收到 say hi" {
		t.Error(out, err)
	}
	w.d.log = "哈囉\n"
	r, err := c.Logs(ctx, a.ID, 200)
	must(t, err)
	if got, _ := io.ReadAll(r); string(got) != "哈囉\n" {
		t.Errorf("%q", got)
	}
	must(t, c.Restart(ctx, a.ID))
	w.wait(t, a.ID, "installing")
	must(t, c.Delete(ctx, a.ID))
	ln.Close()
	if _, err := agentclient.New(sock).List(ctx); !errors.Is(err, agentclient.ErrDown) {
		t.Error("連不到時要說得出來：", err)
	}
}

func TestInternalErrorsHidden(t *testing.T) {
	w := setup(t)
	w.d.failCreate = true
	b, _ := json.Marshal(sv("a", "amy", 4096))
	r := httptest.NewRecorder()
	Handler(w.a).ServeHTTP(r, httptest.NewRequest("POST", "/v1/servers", strings.NewReader(string(b))))
	if strings.Contains(r.Body.String(), "docker") || !strings.Contains(r.Body.String(), "主機處理失敗") {
		t.Errorf("內部錯誤不能外露：%s", r.Body)
	}
}

// 改誰可以進來：開著的馬上生效，重開後也照新的。
func TestAccess(t *testing.T) {
	w := setup(t)
	a := sv("a", "one", 2048)
	a.Players = []string{"Amy_1", "Bob"}
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Start(ctx, a.ID))
	live, err := w.a.SetAccess(ctx, a.ID, spec.Access{Players: []string{"Amy_1", "Cat"}})
	must(t, err)
	if want := []string{"whitelist list", "whitelist add Cat", "whitelist remove Bob", "deop Bob", "kick Bob", "whitelist on"}; !live || !slices.Equal(w.d.lines, want) {
		t.Errorf("%v %q", live, w.d.lines)
	}
	w.d.lines = nil
	live, err = w.a.SetAccess(ctx, a.ID, spec.Access{Open: true, Players: []string{"Dan"}})
	must(t, err)
	if want := []string{"op Dan", "whitelist off"}; !live || !slices.Equal(w.d.lines, want) {
		t.Errorf("%v %q", live, w.d.lines)
	}
	w.open(t) // mcagent 重開後也要記得
	must(t, w.a.Restart(ctx, a.ID))
	w.a.Drain()
	if last := w.d.made[len(w.d.made)-1]; len(w.d.made) != 2 || !last.Open || last.Players[0] != "Dan" {
		t.Errorf("重開要用新設定重建容器：%+v", w.d.made)
	}
	if i, _ := w.d.Inspect(ctx, a.ID); !i.Running {
		t.Error("重開後要是開著的")
	}
	must(t, w.a.Restart(ctx, a.ID))
	w.a.Drain()
	if len(w.d.made) != 2 {
		t.Error("沒改設定就不用重建")
	}
	if len(w.k.trashed) != 0 {
		t.Error("世界不能動")
	}
	// 改回要名單：以前留在遊戲裡的人也要拿掉（1.12 和新版的寫法不同）
	for _, l := range []string{"There are 3 (out of 0 seen) whitelisted players:Amy_1, jeb_ and Notch", "There are 3 whitelisted player(s): jeb_, Amy_1, Notch"} {
		must(t, func() error { _, err := w.a.SetAccess(ctx, a.ID, spec.Access{Open: true}); return err }())
		w.d.lines, w.d.listed = nil, l
		_, err = w.a.SetAccess(ctx, a.ID, spec.Access{Players: []string{"jeb_"}})
		must(t, err)
		for _, want := range []string{"whitelist remove Amy_1", "whitelist remove Notch"} {
			if !slices.Contains(w.d.lines, want) {
				t.Errorf("少了 %s：%q", want, w.d.lines)
			}
		}
		if slices.Contains(w.d.lines, "whitelist remove jeb_") {
			t.Error("還在名單上的不能拿掉")
		}
	}
}

func TestAccessNotRunning(t *testing.T) {
	w := setup(t)
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	if _, err := w.a.SetAccess(ctx, a.ID, spec.Access{}); err == nil {
		t.Error("要名單就不能沒有人")
	}
	if _, err := w.a.SetAccess(ctx, a.ID, spec.Access{Open: true, Players: []string{"x\nstop"}}); err == nil {
		t.Error("名字不對不能下指令")
	}
	if live, err := w.a.SetAccess(ctx, a.ID, spec.Access{Open: true}); live || err != nil || len(w.d.lines) != 0 {
		t.Error("關著：下次開機生效", live, err, w.d.lines)
	}
	must(t, w.a.Start(ctx, a.ID))
	w.d.noRcon = true // 還在安裝
	if live, err := w.a.SetAccess(ctx, a.ID, spec.Access{Players: []string{"Bob"}}); live || err != nil {
		t.Error("安裝中：重開後生效", live, err)
	}
	if _, err := w.a.SetAccess(ctx, "ffffffffffff", spec.Access{Open: true}); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

// 改記憶體和 CPU：沒開的下次開機生效，開著的直接重開。
func TestResize(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 4096)
	must(t, w.a.Create(ctx, s))
	if again, err := w.a.Resize(ctx, s.ID, spec.Size{MemMB: 5120, CPU: 2}); again || err != nil {
		t.Fatal("沒開的不要自己開起來：", again, err)
	}
	w.open(t) // 重開主機程式也要記得
	must(t, w.a.Start(ctx, s.ID))
	if m := w.d.made[len(w.d.made)-1]; len(w.d.made) != 2 || m.MemMB != 5120 || m.CPU != 2 || m.Name != "amy" {
		t.Errorf("要用新的大小重建容器：%+v", w.d.made)
	}
	w.d.set(s.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5, MemMB: 5120})
	w.wait(t, s.ID, "running")
	if again, err := w.a.Resize(ctx, s.ID, spec.Size{MemMB: 5120, CPU: 2}); again || err != nil || len(w.d.made) != 2 {
		t.Error("一樣大就不要害人斷線：", again, err)
	}
	if again, err := w.a.Resize(ctx, s.ID, spec.Size{MemMB: 6144, CPU: 2}); !again || err != nil {
		t.Error("開著的要重開：", again, err)
	}
	w.wait(t, s.ID, "starting")
	if m := w.d.made[len(w.d.made)-1]; m.MemMB != 6144 {
		t.Errorf("%+v", m)
	}
}

func TestResizeRefused(t *testing.T) {
	w := setup(t)
	a, b := sv("a", "one", 2048), sv("b", "two", 3072)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, a.ID))
	must(t, w.a.Start(ctx, b.ID))
	for name, to := range map[string]spec.Size{"比主機還大": {MemMB: 6145, CPU: 1}, "太小": {MemMB: 1024, CPU: 1}, "沒有 CPU": {MemMB: 2048},
		"別台開著，放不下": {MemMB: 3584, CPU: 1}} {
		if again, err := w.a.Resize(ctx, a.ID, to); again || err == nil {
			t.Error(name, again, err)
		}
	}
	if len(w.d.made) != 2 || w.a.recs[a.ID].Server.MemMB != 2048 || w.a.recs[a.ID].Stale {
		t.Error("沒改成就要維持原樣，也不能把人踢掉")
	}
	if _, err := w.a.Resize(ctx, "ffffffffffff", spec.Size{MemMB: 2048, CPU: 1}); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
	w.d.stopGate = make(chan struct{})
	must(t, w.a.Stop(ctx, b.ID))
	if _, err := w.a.Resize(ctx, b.ID, spec.Size{MemMB: 2048, CPU: 1}); !errors.Is(err, agentclient.ErrBusy) {
		t.Error("關到一半不能改：", err)
	}
	close(w.d.stopGate)
	w.wait(t, b.ID, "stopped")
	if again, err := w.a.Resize(ctx, b.ID, spec.Size{MemMB: 6144, CPU: 1}); again || err != nil {
		t.Error("沒開的可以先改大，開機時才看有沒有位子：", err)
	}
	if err := w.a.Start(ctx, b.ID); !errors.Is(err, agentclient.ErrFull) {
		t.Error(err)
	}
}

// 改小的那台還沒關完，記憶體還沒還，別台不能先拿去用。
func TestResizeHoldsMemory(t *testing.T) {
	w := setup(t)
	a, b := sv("a", "one", 5120), sv("b", "two", 4096)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, a.ID))
	w.d.stopGate = make(chan struct{})
	if again, err := w.a.Resize(ctx, a.ID, spec.Size{MemMB: 2048, CPU: 1}); !again || err != nil {
		t.Fatal(again, err)
	}
	if err := w.a.Start(ctx, b.ID); !errors.Is(err, agentclient.ErrFull) {
		t.Error(err)
	}
	close(w.d.stopGate)
	w.wait(t, a.ID, "installing")
	must(t, w.a.Start(ctx, b.ID))
}

func TestPlayers(t *testing.T) {
	w := setup(t)
	asked := []string{}
	var mu sync.Mutex
	w.cfg.Ping = func(_ context.Context, addr, _ string) (int, int, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, addr)
		return 3, 20, nil
	}
	w.open(t)
	a, b := sv("a", "one", 2048), sv("b", "two", 2048)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Create(ctx, b))
	must(t, w.a.Start(ctx, a.ID))
	w.d.set(a.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: time.Now().Unix()})
	w.a.Sample(ctx)
	w.a.Sample(ctx)
	if len(asked) != 1 || asked[0] != w.d.ips[a.ID]+":25565" {
		t.Error("只問開好的，而且不要每 5 秒都問：", asked)
	}
	l, err := w.a.List(ctx)
	must(t, err)
	if l[a.ID].Online != 3 || l[a.ID].MaxPlayers != 20 || l[b.ID].MaxPlayers != 0 {
		t.Errorf("%+v", l)
	}
	must(t, w.a.Stop(ctx, a.ID))
	if st := w.wait(t, a.ID, "stopped"); st.Online != 0 || st.MaxPlayers != 0 {
		t.Errorf("關機後沒有人 %+v", st)
	}
}

// 每 5 分鐘照玩家的路徑（經過分流器、用網址）連一次。
func TestCheck(t *testing.T) {
	w := setup(t)
	var mu sync.Mutex
	broken, tries := 0, 0 // broken 是接下來幾次經過分流器會失敗
	w.cfg.Router, w.cfg.Retry = "router:1", time.Millisecond
	w.cfg.Ping = func(_ context.Context, addr, host string) (int, int, error) {
		mu.Lock()
		defer mu.Unlock()
		if addr == "router:1" {
			tries++
			if host != "one.mc.onlte.com" {
				t.Error("要用玩家的網址：", host)
			}
			if broken > 0 {
				broken--
				return 0, 0, errors.New("連不上")
			}
		}
		return 0, 20, nil
	}
	w.open(t)
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	must(t, w.a.Start(ctx, a.ID))
	now := time.Unix(1_800_000_000, 0)
	w.a.now = func() time.Time { return now }
	get := func() spec.Status {
		t.Helper()
		w.a.Sample(ctx)
		l, err := w.a.List(ctx)
		must(t, err)
		return l[a.ID]
	}
	if st := get(); st.Check != "" {
		t.Error("還在安裝不用測：", st.Check)
	}
	w.d.set(a.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5})
	if st := get(); st.Check != "ok" || st.CheckedAt != now.Unix() || st.CheckMS < 1 {
		t.Errorf("%+v", st)
	}
	now = now.Add(2 * time.Minute)
	get()
	if tries != 1 {
		t.Error("同一個 5 分鐘只測一次：", tries)
	}
	now, broken = now.Add(5*time.Minute), 1
	if st := get(); st.Check != "ok" || tries != 3 {
		t.Error("失敗一次要再試：", st.Check, tries)
	}
	now, broken = now.Add(5*time.Minute), 2
	if st := get(); st.Check != "fail" || st.CheckedAt != now.Unix() {
		t.Errorf("連兩次失敗才算 %+v", st)
	}
	now = now.Add(5 * time.Minute)
	w.d.set(a.ID, dock.Info{Exists: true, Running: false, ExitCode: 1, StartedAt: time.Now().Unix(), FinishedAt: time.Now().Unix()})
	tries = 0
	if st := get(); st.State == "running" || st.Check != "fail" || tries != 0 {
		t.Errorf("當掉就是連不上，不用真的連 %+v", st)
	}
	must(t, w.a.Stop(ctx, a.ID))
	w.wait(t, a.ID, "stopped")
	now = now.Add(5 * time.Minute)
	if st := get(); st.Check != "" {
		t.Error("主人關機不算連不上：", st.Check)
	}
}

func (w *world) bundle(t *testing.T, id string) *spec.Bundle {
	t.Helper()
	for range 400 {
		l, err := w.a.List(ctx)
		must(t, err)
		if b := l[id].Bundle; b == nil || b.State != "packing" {
			return b
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("一直在打包")
	return nil
}

func TestBundle(t *testing.T) {
	w := setup(t)
	data := t.TempDir()
	w.k.data = data
	must(t, os.WriteFile(filepath.Join(data, "level.dat"), []byte("世界"), 0o644))
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	w.d.lines = nil

	// 關著的：直接打包，不用下指令
	must(t, w.a.Bundle(ctx, a.ID))
	b := w.bundle(t, a.ID)
	if b == nil || b.State != "ready" || b.Size == 0 || b.At == 0 || len(w.d.lines) != 0 {
		t.Fatalf("%+v %q", b, w.d.lines)
	}
	f, _, err := w.a.OpenBundle(a.ID)
	must(t, err)
	st, _ := f.Stat()
	z, err := zip.NewReader(f, st.Size())
	must(t, err)
	names := []string{}
	for _, x := range z.File {
		names = append(names, x.Name)
	}
	f.Close()
	if !slices.Contains(names, "one/level.dat") || !slices.Contains(names, "one/怎麼開.txt") {
		t.Error(names)
	}

	// 開著的：先停止寫入、存檔，打包完再恢復
	must(t, w.a.Start(ctx, a.ID))
	w.d.set(a.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: time.Now().Unix()})
	must(t, w.a.Bundle(ctx, a.ID))
	if b := w.bundle(t, a.ID); b.State != "ready" {
		t.Fatalf("%+v", b)
	}
	if want := []string{"save-off", "save-all flush", "save-on"}; !slices.Equal(w.d.lines, want) {
		t.Errorf("%q", w.d.lines)
	}

	// 打包失敗也一定要恢復寫入
	w.d.lines, w.k.data = nil, filepath.Join(data, "沒有")
	must(t, w.a.Bundle(ctx, a.ID))
	if b := w.bundle(t, a.ID); b.State != "error" || b.Error == "" || strings.Contains(b.Error, data) {
		t.Errorf("%+v", b)
	}
	if !slices.Contains(w.d.lines, "save-on") {
		t.Errorf("沒有恢復寫入 %q", w.d.lines)
	}
	w.k.data = data

	// 空間不夠
	w.k.free = 1
	must(t, w.a.Bundle(ctx, a.ID))
	if b := w.bundle(t, a.ID); b.State != "error" || !strings.Contains(b.Error, "空間") {
		t.Errorf("%+v", b)
	}
	w.k.free = 0

	// 主機程式在打包時當掉：下次啟動要恢復寫入
	w.a.mu.Lock()
	w.a.recs[a.ID].Quiet = true
	must(t, w.a.save())
	w.a.mu.Unlock()
	w.d.lines = nil
	w.open(t)
	w.a.Drain()
	if !slices.Equal(w.d.lines, []string{"save-on"}) || w.a.recs[a.ID].Quiet {
		t.Errorf("%q", w.d.lines)
	}

	// 放一天就清掉；刪除伺服器時一起清
	must(t, w.a.Bundle(ctx, a.ID))
	w.bundle(t, a.ID)
	w.a.purgeBundles(time.Now().Add(23 * time.Hour))
	if b := w.bundle(t, a.ID); b == nil {
		t.Error("還沒過期")
	}
	w.a.purgeBundles(time.Now().Add(25 * time.Hour))
	if b := w.bundle(t, a.ID); b != nil {
		t.Errorf("過期了 %+v", b)
	}
	must(t, w.a.Bundle(ctx, a.ID))
	must(t, w.a.Delete(ctx, a.ID))
	if l, _ := filepath.Glob(filepath.Join(w.cfg.Root, "bundle", "*")); len(l) != 0 {
		t.Error("刪除後還留著 ", l)
	}
	if _, _, err := w.a.OpenBundle(a.ID); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

func TestFiles(t *testing.T) {
	w := setup(t)
	data, out := t.TempDir(), t.TempDir()
	w.k.data = data
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	b := sv("c", "pack", 2048)
	b.Kind, b.Pack = "modrinth", "adrenaserver"
	must(t, os.MkdirAll(filepath.Join(data, "mods"), 0o755))
	must(t, os.WriteFile(filepath.Join(data, ".rcon-cli.env"), []byte("密碼"), 0o600))
	must(t, os.WriteFile(filepath.Join(out, "secret"), []byte("主機的檔案"), 0o600))
	must(t, os.Symlink(out, filepath.Join(data, "跳出去")))
	must(t, os.Symlink(filepath.Join(out, "secret"), filepath.Join(data, "mods", "link.jar")))

	must(t, w.a.PutFile(a.ID, "mods/a.jar", strings.NewReader("模組")))
	must(t, w.a.PutFile(a.ID, "mods/a.jar", strings.NewReader("新的"))) // 同名就換掉
	l, err := w.a.Files(a.ID, "mods")
	must(t, err)
	if len(l) != 1 || l[0].Name != "a.jar" || l[0].Size != 6 || l[0].Dir {
		t.Errorf("%+v", l)
	}
	l, _ = w.a.Files(a.ID, "")
	if len(l) != 1 || l[0].Name != "mods" || !l[0].Dir {
		t.Errorf("密碼檔和捷徑不列出來：%+v", l)
	}

	var ue spec.UserError
	for _, p := range []string{"跳出去/x", ".rcon-cli.env", "mods", "", "沒有/x.jar", "a\x00b"} {
		if err := w.a.PutFile(a.ID, p, strings.NewReader("x")); err == nil {
			t.Errorf("不該寫得進 %q", p)
		}
		if err := w.a.RemoveFile(a.ID, p); err == nil {
			t.Errorf("不該刪得掉 %q", p)
		} else if strings.Contains(err.Error(), data) && errors.As(err, &ue) {
			t.Error("訊息有主機路徑：", err)
		}
	}
	if err := w.a.PutFile(a.ID, "mods/link.jar", strings.NewReader("x")); err == nil {
		t.Error("不能寫到捷徑上")
	}
	if _, err := w.a.Files(a.ID, "跳出去"); err == nil {
		t.Error("不能看主機的資料夾")
	}
	// 往上走也只會停在自己的資料夾
	must(t, w.a.PutFile(a.ID, "../../up.txt", strings.NewReader("x")))
	if _, err := os.Stat(filepath.Join(data, "up.txt")); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "secret")); string(b) != "主機的檔案" {
		t.Error("動到主機的檔案了")
	}

	// 傳到一半斷掉：舊的要還在，不留垃圾
	if err := w.a.PutFile(a.ID, "mods/a.jar", io.MultiReader(strings.NewReader("壞"), iotest.ErrReader(io.ErrUnexpectedEOF))); err == nil {
		t.Error("斷線要說失敗")
	}
	if err := w.a.PutFile(a.ID, "mods/big.jar", io.LimitReader(zeros{}, maxUpload+1)); err == nil || !strings.Contains(err.Error(), "100 MB") {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "mods", "a.jar")); string(b) != "新的" {
		t.Errorf("%q", b)
	}
	must(t, w.a.RemoveFile(a.ID, "mods/a.jar"))
	if l, _ := w.a.Files(a.ID, "mods"); len(l) != 0 {
		t.Errorf("%+v", l)
	}
	if e, _ := os.ReadDir(filepath.Join(data, "mods")); len(e) != 1 { // 只剩捷徑
		t.Error(e)
	}
	// 模組包裡的刪掉後，重開不能又被裝回來；自己再放一個同名的就照自己的
	ignored := func() string {
		t.Helper()
		for _, e := range w.a.recs[b.ID].Server.Env() {
			if v, ok := strings.CutPrefix(e, "MODRINTH_IGNORE_MISSING_FILES="); ok {
				return v
			}
		}
		return ""
	}
	must(t, w.a.Create(ctx, b))
	for _, n := range []string{"x.jar", "y.jar"} {
		must(t, os.WriteFile(filepath.Join(data, "mods", n), nil, 0o644))
		must(t, w.a.RemoveFile(b.ID, "/mods/"+n))
	}
	w.open(t) // 主機程式重開也要記得
	if got := ignored(); got != "mods/x.jar\nmods/y.jar" || !w.a.recs[b.ID].Stale {
		t.Errorf("%q %v", got, w.a.recs[b.ID].Stale)
	}
	must(t, w.a.PutFile(b.ID, "mods/x.jar", strings.NewReader("x")))
	if got := ignored(); got != "mods/y.jar" {
		t.Errorf("%q", got)
	}
	if w.a.recs[a.ID].Stale {
		t.Error("不是模組包的不用重建容器")
	}
	if err := w.a.PutFile("bbbbbbbbbbbb", "x", strings.NewReader("")); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// 沒人在線一段時間就自動關機，把記憶體讓出來。
func TestSleep(t *testing.T) {
	w := setup(t)
	var online atomic.Int32
	var broken atomic.Bool
	w.cfg.Idle = 20 * time.Minute
	w.cfg.Ping = func(context.Context, string, string) (int, int, error) {
		if broken.Load() {
			return 0, 0, errors.New("沒回答")
		}
		return int(online.Load()), 20, nil
	}
	w.open(t)
	a := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, a))
	now := time.Unix(1_800_000_000, 0)
	w.a.now = func() time.Time { return now }
	after := func(d time.Duration, want string, asleep bool, why string) {
		t.Helper()
		now = now.Add(d)
		w.a.mu.Lock()
		u := w.a.use[a.ID]
		u.asked = time.Time{} // 不等 30 秒
		w.a.use[a.ID] = u
		w.a.mu.Unlock()
		w.a.Sample(ctx)
		w.a.bg.Wait()
		l, err := w.a.List(ctx)
		must(t, err)
		if st := l[a.ID]; st.State != want || st.Asleep != asleep {
			t.Errorf("%s：%s %v", why, st.State, st.Asleep)
		}
	}
	up := func() {
		t.Helper()
		must(t, w.a.Start(ctx, a.ID))
		w.d.set(a.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5})
	}
	up()
	online.Store(1)
	after(0, "running", false, "剛開好")
	after(time.Hour, "running", false, "有人在玩")
	online.Store(0)
	after(time.Minute, "running", false, "剛走光")
	after(19*time.Minute, "running", false, "還沒到")
	online.Store(1)
	after(30*time.Second, "running", false, "有人回來，重新算")
	online.Store(0)
	after(time.Minute, "running", false, "又走光")
	broken.Store(true)
	after(30*time.Minute, "running", false, "問不到人數時不能關")
	broken.Store(false)
	w.a.mu.Lock()
	w.a.job = &job{id: a.ID, cancel: func() {}}
	w.a.mu.Unlock()
	after(time.Minute, "running", false, "打包中不能關")
	w.a.mu.Lock()
	w.a.job = nil
	w.a.mu.Unlock()
	after(time.Minute, "stopped", true, "沒人夠久就休眠")
	w.open(t)
	w.a.now = func() time.Time { return now }
	after(time.Minute, "stopped", true, "主機程式重開也要記得是休眠")

	up()
	after(time.Hour, "running", false, "剛開機要從頭算")
	must(t, w.a.Stop(ctx, a.ID))
	after(0, "stopped", false, "主人自己關的不算休眠")
	up()
	w.a.cfg.Idle = 0
	after(0, "running", false, "")
	after(10*time.Hour, "running", false, "設成 0 就不休眠")
}

// awake 開好一台、量一次，回傳推進時間並重新量的函式。
func (w *world) awake(t *testing.T, a spec.Server) (get func(time.Duration) spec.Status, up func()) {
	t.Helper()
	w.open(t)
	must(t, w.a.Create(ctx, a))
	now := time.Now()
	get = func(d time.Duration) spec.Status {
		t.Helper()
		now = now.Add(d)
		w.a.now = func() time.Time { return now }
		w.a.mu.Lock()
		u := w.a.use[a.ID]
		u.asked = time.Time{} // 不等 30 秒
		w.a.use[a.ID] = u
		w.a.mu.Unlock()
		w.a.Sample(ctx)
		w.a.bg.Wait()
		l, err := w.a.List(ctx)
		must(t, err)
		return l[a.ID]
	}
	up = func() {
		t.Helper()
		w.d.mu.Lock()
		i := w.d.c[a.ID]
		i.Health = "healthy"
		w.d.c[a.ID] = i
		w.d.mu.Unlock()
	}
	return
}

// 休眠時網址指到「門口」，有人按加入就能叫醒；開好才換回遊戲。
func TestWake(t *testing.T) {
	w := setup(t)
	w.cfg.Idle, w.cfg.Waker = 20*time.Minute, "127.0.0.1:25571"
	w.cfg.Ping = func(context.Context, string, string) (int, int, error) { return 0, 20, nil }
	a := sv("a", "one", 2048)
	get, up := w.awake(t, a)
	at := func(want, why string) {
		t.Helper()
		if !strings.Contains(w.routes(), `"one.mc.onlte.com":"`+want+`"`) {
			t.Errorf("%s：%s", why, w.routes())
		}
	}
	const game, door = "10.231.0.10:25565", "127.0.0.1:25571"
	must(t, w.a.Start(ctx, a.ID))
	at(game, "第一次開，還沒休眠過")
	up()
	get(0)
	if st := get(21 * time.Minute); !st.Asleep {
		t.Fatalf("%+v", st)
	}
	at(door, "休眠")
	w.open(t)
	at(door, "主機程式重開也要記得")
	must(t, w.a.Start(ctx, a.ID))
	if st := get(0); st.State != "starting" || st.Asleep {
		t.Errorf("%+v", st)
	}
	at(door, "還在開機，門口要請他等")
	w.open(t)
	at(door, "開機途中主機程式重開")
	up()
	if st := get(0); st.State != "running" {
		t.Errorf("%+v", st)
	}
	at(game, "開好了")
	get(21 * time.Minute)
	get(21 * time.Minute)
	at(door, "又休眠")
	must(t, w.a.Stop(ctx, a.ID))
	w.a.bg.Wait()
	if st := get(0); st.State != "stopped" || st.Asleep {
		t.Errorf("主人按關機就是真的關機 %+v", st)
	}
	at(game, "主人關機後不能被叫醒")
}

// 頁面倒數用的時間：什麼時候會休眠、什麼時候會開好。
func TestCountdown(t *testing.T) {
	w := setup(t)
	online := 1
	w.cfg.Idle = 20 * time.Minute
	w.cfg.Ping = func(context.Context, string, string) (int, int, error) { return online, 20, nil }
	a := sv("a", "one", 2048)
	get, up := w.awake(t, a)
	must(t, w.a.Start(ctx, a.ID))
	if st := get(0); st.State != "installing" || st.ReadyAt != 0 {
		t.Errorf("第一次安裝沒辦法估 %+v", st)
	}
	up()
	if st := get(0); st.SleepAt != 0 {
		t.Errorf("有人在玩不倒數 %+v", st)
	}
	online = 0
	st := get(time.Minute)
	if d := st.SleepAt - w.a.now().Unix(); d != 1200 {
		t.Errorf("剛走光，還有 20 分鐘：%d", d)
	}
	if again := get(5 * time.Minute); again.SleepAt != st.SleepAt {
		t.Error("時間不能跳動")
	}
	get(20 * time.Minute)
	must(t, w.a.Start(ctx, a.ID))
	st = get(0)
	if st.ReadyAt-st.StartedAt != 60 || st.SleepAt != 0 {
		t.Errorf("還沒量過，先用預設 %+v", st)
	}
	up()
	w.a.now = func() time.Time { return time.Unix(st.StartedAt+37, 0) }
	w.a.Sample(ctx)
	must(t, w.a.Stop(ctx, a.ID))
	w.a.bg.Wait()
	w.open(t)
	must(t, w.a.Start(ctx, a.ID))
	if st := get(0); st.ReadyAt-st.StartedAt != 37 {
		t.Errorf("要用上次花的時間：%d", st.ReadyAt-st.StartedAt)
	}
}

// 頁面的天色跟著遊戲：問得到就給時間，也要知道時間有沒有在走。
func TestClock(t *testing.T) {
	for name, c := range map[string]struct {
		say  func(n int, line string) string
		want int
		runs bool
		ok   bool
	}{
		"一般":  {func(n int, _ string) string { return fmt.Sprintf("The time is %d", 24000+500+n*100) }, 700, true, true},
		"很舊":  {func(n int, _ string) string { return fmt.Sprintf("Time is %d", 500+n*100) }, 700, true, true},
		"停住了": {func(int, string) string { return "The time is 18000" }, 18000, false, true},
		"最新版": {func(n int, line string) string {
			if line != "time query day" {
				return "Can't find element 'minecraft:daytime' of type 'minecraft:timeline'...ry daytime<--[HERE]"
			}
			return fmt.Sprintf("Timeline minecraft:day is at %d tick(s)", 90+n)
		}, 94, true, true},
		"看不懂":  {func(int, string) string { return "Unknown command 1.21" }, 0, false, false},
		"亂回很大": {func(int, string) string { return "The time is 99999999999999999999999" }, 0, false, false},
	} {
		w := setup(t)
		w.cfg.Retry = time.Millisecond
		w.cfg.Ping = func(context.Context, string, string) (int, int, error) { return 0, 20, nil }
		n := 0
		w.d.clock = func(line string) string { n++; return c.say(n, line) }
		a := sv("a", "one", 2048)
		get, up := w.awake(t, a)
		must(t, w.a.Start(ctx, a.ID))
		up()
		st := get(0)
		if st.Clock != c.want || st.ClockRuns != c.runs || (st.ClockAt != 0) != c.ok || c.ok && st.ClockAt != w.a.now().Unix() {
			t.Errorf("%s：%d %v %d", name, st.Clock, st.ClockRuns, st.ClockAt)
		}
		for range 3 { // 沒問到會多試幾次，之後就照平常的間隔
			if !c.ok {
				get(30 * time.Second)
			}
		}
		before := n
		if get(30 * time.Second); n != before {
			t.Errorf("%s：不用一直問，會洗版主控台", name)
		}
		if get(5 * time.Minute); n == before {
			t.Errorf("%s：每 5 分鐘要對時一次", name)
		}
	}
}

// 剛開好時很忙，偶爾會沒回答：不要等 5 分鐘才再問。
func TestClockRetry(t *testing.T) {
	w := setup(t)
	w.cfg.Retry = time.Millisecond
	w.cfg.Ping = func(context.Context, string, string) (int, int, error) { return 0, 20, nil }
	n := 0
	w.d.clock = func(string) string {
		if n++; n == 2 || n == 3 { // 第一次問到，隔一下再問就沒回答
			return ""
		}
		return fmt.Sprintf("The time is %d", 100*n)
	}
	a := sv("a", "one", 2048)
	get, up := w.awake(t, a)
	must(t, w.a.Start(ctx, a.ID))
	up()
	if st := get(0); st.ClockAt != 0 || st.ClockRuns {
		t.Errorf("還不知道 %+v", st)
	}
	if st := get(30 * time.Second); st.ClockAt == 0 {
		t.Error("下一輪就要問到")
	}
}
