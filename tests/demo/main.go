// demo：不用 Docker 的試玩站，給畫面測試和截圖用。
// 登入：on4g_sso cookie 的值就是帳號，boss 是管理員。伺服器 3 秒「裝好」。
package main

import (
	"context"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/doctor"
	"on4g-mc/internal/spec"
	"on4g-mc/internal/sso"
	"on4g-mc/internal/store"
	"on4g-mc/internal/web"
)

type box struct {
	sv      spec.Server
	started time.Time
	state   string
	lines   []string
	packed  time.Time
	slept   bool
	empty   time.Time // 從什麼時候開始沒人
	clock   int
	files   map[string]int64
	backups spec.Backups
	since   time.Time // 備份或還原從什麼時候開始
	was     string    // 還原前的狀態
	release spec.Release
	gone    time.Time // 什麼時候刪的
	tasks   []spec.TaskState
}

type fake struct {
	db  *store.Store
	mu  sync.Mutex
	m   map[string]*box
	bin map[string]*box // 刪掉的
}

const pool = 12288

func (f *fake) with(id string, g func(*box) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.m[id]
	if b == nil {
		return agentclient.ErrNotFound
	}
	return g(b)
}

func (f *fake) Create(_ context.Context, sv spec.Server) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := &box{sv: sv, state: "stopped"}
	b.backups.List, b.tasks = []spec.Backup{}, []spec.TaskState{}
	for _, t := range sv.FirstTasks() {
		b.tasks = append(b.tasks, spec.TaskState{Task: t, Next: t.Next(time.Now()).Unix()})
	}
	f.m[sv.ID] = b
	switch sv.Kind { // 裝好的是舊的那一版
	case spec.Modrinth:
		b.release.File = "BAPv0100"
	case spec.CurseForge:
		b.release.File = "10433859"
	}
	if strings.HasPrefix(sv.Name, "create") {
		n := time.Now()
		for i := range 4 {
			at := time.Date(n.Year(), n.Month(), n.Day()-i, 4, 20, 0, 0, time.Local)
			b.backups.List = append(b.backups.List, spec.Backup{At: at.Unix(), Kind: "auto", Size: 82_000_000 - int64(i)*3_000_000})
		}
	}
	if strings.HasPrefix(sv.Name, "create") { // 假的歷史，看圖用
		for i := range 20 * 24 * 12 {
			at := time.Now().Add(-time.Duration(i+1) * 5 * time.Minute)
			h := at.In(store.Taipei).Hour()
			up := h >= 9 && (at.YearDay()%6 != 0 || h > 18)
			n := 0
			if up && h > 14 {
				n = (at.YearDay()*7+h*5)%6 + h/20
			}
			st := spec.Status{State: "stopped"}
			if up {
				st = spec.Status{State: "running", Online: n, Check: "ok", CheckMS: 9 + i%7, CheckedAt: at.Unix(), StartedAt: at.Unix(),
					NetRx: 2e5 + int64(n)*3e5, NetTx: 5e5 + int64(n)*5e6}
				if at.YearDay()%5 == 0 && h == 13 || at.YearDay()%11 == 0 && i%9 == 0 {
					st.Check, st.CheckMS = "fail", 0
				}
			}
			f.db.AddSample(sv.ID, at, st)
		}
	}
	return nil
}

func (f *fake) used() (n int) {
	for _, b := range f.m {
		if b.state != "stopped" {
			n += b.sv.MemMB
		}
	}
	return
}

func (f *fake) Start(_ context.Context, id string) error {
	return f.with(id, func(b *box) error {
		if b.state != "stopped" {
			return nil
		}
		if f.used()+b.sv.MemMB > pool {
			return agentclient.ErrFull
		}
		b.started, b.state = time.Now(), "installing"
		if b.slept {
			b.state, b.slept = "starting", false
		}
		b.lines = append(b.lines, "[init] Resolving type given "+strings.ToUpper(string(b.sv.Kind)),
			"\x1b[32m[19:52:01] [main/INFO]: Loading Minecraft "+b.sv.Version+"\x1b[0m",
			`<img src=x onerror="document.title='XSS'"> 這行要原樣顯示`)
		return nil
	})
}
func (f *fake) Stop(_ context.Context, id string) error {
	return f.with(id, func(b *box) error { b.state = "stopped"; return nil })
}
func (f *fake) Restart(ctx context.Context, id string) error {
	f.Stop(ctx, id)
	return f.Start(ctx, id)
}
func (f *fake) Delete(_ context.Context, id string) error {
	return f.with(id, func(b *box) error {
		delete(f.m, id)
		b.state, b.slept, b.gone = "stopped", false, time.Now()
		f.bin[id] = b
		return nil
	})
}
func (f *fake) Trash(context.Context) (map[string]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int64{}
	for id, b := range f.bin {
		out[id] = b.gone.Add(7 * 24 * time.Hour).Unix()
	}
	return out, nil
}
func (f *fake) Undelete(_ context.Context, id, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bin[id]
	if b == nil {
		return agentclient.ErrNotFound
	}
	delete(f.bin, id)
	b.sv.Name = name
	f.m[id] = b
	return nil
}

func (f *fake) List(context.Context) (map[string]spec.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]spec.Status{}
	for id, b := range f.m {
		if b.state == "installing" && time.Since(b.started) > 3*time.Second || b.state == "starting" && time.Since(b.started) > 8*time.Second {
			b.state = "running"
			b.lines = append(b.lines, `[19:52:31] [Server thread/INFO]: Done (24.117s)! For help, type "help"`)
			if strings.HasPrefix(b.sv.Name, "bad") || b.release.File == "BAPv0999" || strings.HasPrefix(b.sv.Name, "oom") && b.sv.MemMB < 4096 {
				b.state = "error"
			}
		}
		if b.backups.Job != "" { // 示範用：假裝做 3 秒
			n := time.Since(b.since)
			b.backups.Percent = int(n.Seconds() * 33)
			if n > 3*time.Second {
				kind := "manual"
				if b.backups.Job == "restore" {
					kind = "before"
				}
				b.backups.List = append([]spec.Backup{{At: b.since.Unix(), Kind: kind, Size: 84_000_000}}, b.backups.List...)
				b.state, b.backups.Job, b.backups.Percent = b.was, "", 0
			}
		}
		if b.state == "updating" && time.Since(b.since) > 3*time.Second {
			if b.state = b.was; b.was != "stopped" {
				b.state, b.started = "starting", time.Now()
			}
		}
		st := spec.Status{ID: id, State: b.state, Backups: b.backups, Tasks: b.tasks, Release: b.release, Asleep: b.slept && b.state == "stopped", LastLines: []string{}}
		switch b.state {
		case "running":
			st.MemUsedMB, st.CPUPercent, st.StartedAt = b.sv.MemMB*68/100, 38+float64(time.Now().Unix()%7), b.started.Unix()
			st.Online, st.MaxPlayers = 2, 20
			st.Clock, st.ClockAt, st.ClockRuns = (b.clock+18500)%24000, b.started.Unix(), true
			if !b.empty.IsZero() {
				st.Online, st.SleepAt = 0, b.empty.Add(20*time.Minute).Unix()
			}
			st.NetRx, st.NetTx = 3_100_000, 48_000_000
			st.Check, st.CheckMS, st.CheckedAt = "ok", 12, time.Now().Unix()
		case "starting":
			st.StartedAt, st.ReadyAt = b.started.Unix(), b.started.Unix()+8
		case "installing":
			st.MemUsedMB, st.CPUPercent, st.StartedAt = 420, 96, b.started.Unix()
		case "error":
			st.Reason = "沒有這個遊戲版本可以裝，換一個版本試試"
			if strings.HasPrefix(b.sv.Name, "oom") {
				st.Reason = doctor.Memory
				break
			}
			st.LastLines = []string{"[init] Resolving type given FORGE", "ERROR : Minecraft version 1.20.99 not available from Forge", "[init] [ERROR] Failed to install Forge"}
		}
		if n := time.Since(b.packed); n < 3*time.Second {
			st.Bundle = &spec.Bundle{State: "packing", Percent: int(n.Seconds() * 33)}
		} else if !b.packed.IsZero() {
			st.Bundle = &spec.Bundle{State: "ready", Size: 1_240_000_000, At: b.packed.Unix(), Until: b.packed.Add(24 * time.Hour).Unix()}
		}
		st.Dropped, st.Short, st.Broken, st.Added, st.Fetched = []string{}, []string{}, []string{}, []string{}, []string{}
		if strings.HasPrefix(b.sv.Name, "fix") && b.state != "stopped" {
			st.Dropped, st.Short, st.Broken, st.Added, st.Fetched = []string{"CIT Resewn", "FirstPersonModel Mod"}, []string{"NetherPortalFix"}, []string{"Particle Effects"}, []string{"athena"}, []string{"Better Combat"}
		}
		out[id] = st
	}
	return out, nil
}

func (f *fake) Host(context.Context) (spec.Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return spec.Host{PoolMB: pool, UsedMB: f.used(), DiskFreeGB: 212}, nil
}

func (f *fake) Logs(ctx context.Context, id string, _ int) (io.ReadCloser, error) {
	if err := f.with(id, func(*box) error { return nil }); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for sent := 0; ctx.Err() == nil; time.Sleep(200 * time.Millisecond) {
			var next []string
			stopped := true
			f.with(id, func(b *box) error { next, stopped = b.lines[sent:], b.state == "stopped"; return nil })
			for _, l := range next {
				if _, err := io.WriteString(pw, l+"\n"); err != nil {
					return
				}
			}
			sent += len(next)
			if stopped {
				return
			}
		}
	}()
	return pr, nil
}

func (f *fake) Command(_ context.Context, id, line string) (string, error) {
	return "There are 0 of a max of 20 players online:", f.with(id, func(b *box) error {
		b.lines = append(b.lines, "[19:53:02] [Server thread/INFO]: 執行 "+line)
		if line == "沒人" {
			b.empty = time.Now().Add(-8 * time.Minute)
		}
		if n, ok := strings.CutPrefix(line, "時間 "); ok {
			b.clock, _ = strconv.Atoi(n)
		}
		if line == "休眠" { // 示範用：假裝 20 分鐘沒人
			b.state, b.slept, b.empty = "stopped", true, time.Time{}
		}
		return nil
	})
}

func (f *fake) Files(_ context.Context, id, path string) (l []spec.File, err error) {
	err = f.with(id, func(b *box) error {
		if path == "" {
			l = []spec.File{{Name: "config", Dir: true}, {Name: "mods", Dir: true}, {Name: "world", Dir: true}, {Name: "server.properties", Size: 1204, At: 1766400000}}
			return nil
		}
		l = []spec.File{}
		for _, n := range slices.Sorted(maps.Keys(b.files)) {
			if d, name := pathpkg.Split(n); d == path+"/" {
				l = append(l, spec.File{Name: name, Size: b.files[n], At: time.Now().Unix()})
			}
		}
		return nil
	})
	return
}

func (f *fake) PutFile(_ context.Context, id, path string, in io.Reader) error {
	n, err := io.Copy(io.Discard, in)
	if err != nil {
		return err
	}
	return f.with(id, func(b *box) error {
		if b.files == nil {
			b.files = map[string]int64{}
		}
		b.files[path] = n
		return nil
	})
}

func (f *fake) RemoveFile(_ context.Context, id, path string) error {
	return f.with(id, func(b *box) error { delete(b.files, path); return nil })
}

func (f *fake) Bundle(_ context.Context, id string) error {
	return f.with(id, func(b *box) error { b.packed = time.Now(); return nil })
}

func (f *fake) job(id, name string) error {
	return f.with(id, func(b *box) error {
		b.backups.Job, b.since, b.was = name, time.Now(), b.state
		if name == "restore" {
			b.state = "restoring"
		}
		return nil
	})
}
func (f *fake) Backup(_ context.Context, id string) error { return f.job(id, "backup") }
func (f *fake) Restore(_ context.Context, id string, _ int64) error {
	return f.job(id, "restore")
}

func (f *fake) Update(_ context.Context, id, file string) error {
	return f.with(id, func(b *box) error {
		b.backups.List = append([]spec.Backup{{At: time.Now().Unix(), Kind: "update", Size: 84_000_000}}, b.backups.List...)
		b.release = spec.Release{File: file, Was: b.release.File, WasAt: time.Now().Unix()}
		b.was, b.state, b.since = b.state, "updating", time.Now()
		return nil
	})
}
func (f *fake) Rollback(_ context.Context, id string) error {
	return f.with(id, func(b *box) error {
		b.release = spec.Release{File: b.release.Was}
		b.was, b.state, b.since = b.state, "updating", time.Now()
		return nil
	})
}

func (f *fake) Download(_ context.Context, id string, _ int64, method string, h http.Header) (*http.Response, error) {
	r := httptest.NewRequest(method, "/", nil)
	r.Header = h
	w := httptest.NewRecorder()
	http.ServeContent(w, r, "x.zip", time.Now(), strings.NewReader("假的壓縮檔"))
	return w.Result(), nil
}

func (f *fake) SetAccess(_ context.Context, id string, ac spec.Access) (live bool, err error) {
	err = f.with(id, func(b *box) error {
		b.sv.Open, b.sv.Players, live = ac.Open, ac.Players, b.state == "running"
		return nil
	})
	return
}

func (f *fake) Play(_ context.Context, id string) (now spec.PlayNow, err error) {
	on := true
	err = f.with(id, func(b *box) error {
		now = spec.PlayNow{Play: spec.Play{Difficulty: "easy", Mode: "survival", PVP: &on, Max: 20}.With(b.sv.Play), Seed: b.sv.Seed, PVPLive: spec.PVPRule(b.sv.Version)}
		return nil
	})
	return
}

func (f *fake) SetPlay(ctx context.Context, id string, to spec.Play) (live, again bool, err error) {
	err = f.with(id, func(b *box) error {
		on := b.state != "stopped" && b.state != "error"
		again = on && (to.Max != 0 || to.PVP != nil && !spec.PVPRule(b.sv.Version))
		live = b.state == "running" && !again
		b.sv.Play = b.sv.Play.With(to)
		return nil
	})
	if again {
		err = f.Restart(ctx, id)
	}
	return
}

// SetTasks：新的假裝昨天做過了，才看得到上次的結果。
func (f *fake) SetTasks(_ context.Context, id string, l []spec.Task) error {
	return f.with(id, func(b *box) error {
		out := []spec.TaskState{}
		for _, t := range l {
			st := spec.TaskState{Task: t, Next: t.Next(time.Now()).Unix()}
			for _, x := range b.tasks {
				if x.Task == t {
					st = x
					st.Last, st.Result = time.Now().Add(-20*time.Hour).Unix(), map[string]string{"restart": "ok", "say": "off", "command": "fail"}[t.Do]
				}
			}
			out = append(out, st)
		}
		b.tasks = out
		return nil
	})
}

func (f *fake) Resize(ctx context.Context, id string, to spec.Size) (on bool, err error) {
	err = f.with(id, func(b *box) error {
		on = b.state != "stopped" && b.state != "error"
		b.sv.MemMB, b.sv.CPU = to.MemMB, to.CPU
		if b.state == "error" {
			b.state = "stopped"
		}
		return nil
	})
	if err == nil && on {
		err = f.Restart(ctx, id)
	}
	return
}

type cookie struct{}

func (cookie) Lookup(_ context.Context, tok string) sso.Who {
	return sso.Who{Username: tok, Name: tok, Email: tok + "@onlte.com", Admin: tok == "boss"}
}

func main() {
	dir, err := os.MkdirTemp("", "mcdemo")
	if err != nil {
		log.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "x.sqlite"))
	if err != nil {
		log.Fatal(err)
	}
	addr := "127.0.0.1:18013"
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}
	h := web.New(web.Config{Origin: "http://" + addr, Allow: []string{"127.0.0.1"},
		Outbox: dir, Recheck: 2 * time.Second, Wait: 10 * time.Second}, db, &fake{db: db, m: map[string]*box{}, bin: map[string]*box{}}, cookie{})
	go func() {
		for ; ; time.Sleep(time.Second) {
			h.Sample(context.Background(), time.Now())
		}
	}()
	log.Fatal(http.ListenAndServe(addr, h))
}
