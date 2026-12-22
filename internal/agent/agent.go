// Package agent 是唯一能操作 Docker 的部分：伺服器的建立、開關、狀態和記憶體總額。
// 每個動作都會自己重新驗證，不相信網頁那一端。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/routes"
	"on4g-mc/internal/spec"
)

type Docker interface {
	EnsureNetwork(context.Context) error
	Create(ctx context.Context, sv spec.Server, ip, dataDir string) error
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (dock.Info, error)
	Logs(ctx context.Context, id string, tail int, follow bool) (io.ReadCloser, error)
	Command(ctx context.Context, id, line string) (string, error)
	Stats(ctx context.Context, id string) (memMB int, cpu float64, err error)
}

type Disks interface {
	Create(id string, gb int) (string, error)
	Mount(id string) (string, error)
	Trash(id string) error
	Purge(now time.Time) ([]string, error)
	FreeGB() int
}

type Config struct {
	Root   string       // 放 servers.json
	Routes string       // mc-router 的分流檔
	PoolMB int          // 所有開著的伺服器加起來最多用多少記憶體
	Reload func() error // 通知 mc-router 重讀
}

type record struct {
	Server    spec.Server `json:"server"`
	IP        string      `json:"ip"`
	Installed bool        `json:"installed"` // 至少成功開起來過一次
	Halted    bool        `json:"halted"`    // 是使用者自己關的
}

type usage struct {
	mem int
	cpu float64
}

type Agent struct {
	cfg  Config
	d    Docker
	k    Disks
	boot time.Time

	mu   sync.Mutex // 保護以下全部；算記憶體總額和開機要在同一把鎖內
	recs map[string]*record
	busy map[string]bool // 正在背景關機或重開；重開中的也佔著記憶體
	hold map[string]bool // busy 之中，關完還要再開的
	use  map[string]usage
}

func New(ctx context.Context, cfg Config, d Docker, k Disks) (*Agent, error) {
	if cfg.PoolMB <= 0 {
		return nil, errors.New("沒有設定 MC_POOL_MB（遊戲可用的記憶體總額）")
	}
	a := &Agent{cfg: cfg, d: d, k: k, boot: bootTime(), recs: map[string]*record{},
		busy: map[string]bool{}, hold: map[string]bool{}, use: map[string]usage{}}
	b, err := os.ReadFile(a.file())
	if err == nil {
		err = json.Unmarshal(b, &a.recs)
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("讀不到伺服器清單：%w", err)
	}
	if err := d.EnsureNetwork(ctx); err != nil {
		return nil, fmt.Errorf("建立網段失敗：%w", err)
	}
	for id := range a.recs {
		if _, err := k.Mount(id); err != nil {
			log.Printf("%s 掛載失敗：%v", id, err) // 其他台照常
		}
	}
	return a, a.writeRoutes()
}

func bootTime() time.Time {
	b, _ := os.ReadFile("/proc/stat")
	for l := range strings.Lines(string(b)) {
		if s, ok := strings.CutPrefix(l, "btime "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
			return time.Unix(n, 0)
		}
	}
	return time.Time{}
}

func (a *Agent) file() string { return filepath.Join(a.cfg.Root, "servers.json") }

func (a *Agent) save() error {
	b, err := json.MarshalIndent(a.recs, "", " ")
	if err != nil {
		return err
	}
	tmp := a.file() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.file())
}

func (a *Agent) writeRoutes() error {
	m := map[string]string{}
	for _, r := range a.recs {
		m[r.Server.Name] = r.IP + ":25565"
	}
	if err := routes.Write(a.cfg.Routes, m); err != nil {
		return err
	}
	if a.cfg.Reload == nil {
		return nil
	}
	if err := a.cfg.Reload(); err != nil {
		log.Printf("通知 mc-router 失敗：%v", err) // 它下次啟動會自己讀到
	}
	return nil
}

func (a *Agent) freeIP() (string, error) {
	used := map[string]bool{}
	for _, r := range a.recs {
		used[r.IP] = true
	}
	for n := 10; n <= 250; n++ {
		if ip := fmt.Sprintf("10.231.0.%d", n); !used[ip] {
			return ip, nil
		}
	}
	return "", errors.New("伺服器數量到上限了")
}

func (a *Agent) Create(ctx context.Context, sv spec.Server) (err error) {
	if err := sv.Validate(); err != nil {
		return err
	}
	if sv.MemMB > a.cfg.PoolMB {
		return fmt.Errorf("主機最多只能給遊戲 %.1f GB 記憶體", float64(a.cfg.PoolMB)/1024)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, r := range a.recs {
		if id == sv.ID || r.Server.Name == sv.Name {
			return errors.New("這個名字有人用了")
		}
	}
	ip, err := a.freeIP()
	if err != nil {
		return err
	}
	dir, err := a.k.Create(sv.ID, sv.DiskGB)
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		undo := context.WithoutCancel(ctx) // 就算對方斷線也要清乾淨
		delete(a.recs, sv.ID)
		if e := errors.Join(a.d.Remove(undo, sv.ID), a.k.Trash(sv.ID), a.save(), a.writeRoutes()); e != nil {
			log.Printf("%s 建立失敗後清理不完全：%v", sv.ID, e)
		}
	}()
	if err := a.d.Create(ctx, sv, ip, dir); err != nil {
		return err
	}
	a.recs[sv.ID] = &record{Server: sv, IP: ip}
	return errors.Join(a.save(), a.writeRoutes())
}

func (a *Agent) get(id string) (*record, error) {
	r := a.recs[id]
	if r == nil {
		return nil, agentclient.ErrNotFound
	}
	if a.busy[id] {
		return nil, agentclient.ErrBusy
	}
	return r, nil
}

// usedMB 要在鎖內呼叫。except 是正要開的那台。
func (a *Agent) usedMB(ctx context.Context, except string) (int, error) {
	sum := 0
	for id, r := range a.recs {
		if id == except {
			continue
		}
		i, err := a.d.Inspect(ctx, id)
		if err != nil {
			return 0, err
		}
		if i.Running || a.hold[id] {
			sum += r.Server.MemMB
		}
	}
	return sum, nil
}

func (a *Agent) Start(ctx context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.get(id)
	if err != nil {
		return err
	}
	return a.start(ctx, r)
}

func (a *Agent) start(ctx context.Context, r *record) error {
	id := r.Server.ID
	i, err := a.d.Inspect(ctx, id)
	if err != nil || i.Running {
		return err
	}
	used, err := a.usedMB(ctx, id)
	if err != nil {
		return err
	}
	if used+r.Server.MemMB > a.cfg.PoolMB {
		return agentclient.ErrFull
	}
	dir, err := a.k.Mount(id)
	if err != nil {
		return err
	}
	if !i.Exists {
		if err := a.d.Create(ctx, r.Server, r.IP, dir); err != nil {
			return err
		}
	}
	if err := a.d.Start(ctx, id); err != nil {
		return err
	}
	r.Halted = false
	return a.save()
}

func (a *Agent) Stop(ctx context.Context, id string) error    { return a.halt(id, false) }
func (a *Agent) Restart(ctx context.Context, id string) error { return a.halt(id, true) }

// halt 在背景關機（最多要等 90 秒存檔），again 表示關完再開。
func (a *Agent) halt(id string, again bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.get(id)
	if err != nil {
		return err
	}
	a.busy[id], a.hold[id] = true, again
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := a.d.Stop(ctx, id)
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.busy, id)
		delete(a.hold, id)
		if err == nil {
			r.Halted = true
			err = a.save()
		}
		if err == nil && again {
			err = a.start(ctx, r)
		}
		if err != nil {
			log.Printf("%s 關機或重開失敗：%v", id, err)
		}
	}()
	return nil
}

// Delete 等遊戲關好才刪；硬碟進垃圾桶，7 天後才真的刪。
func (a *Agent) Delete(ctx context.Context, id string) error {
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	if _, err := a.get(id); err != nil {
		a.mu.Unlock()
		return err
	}
	a.busy[id] = true
	a.mu.Unlock()

	i, err := a.d.Inspect(ctx, id)
	if err == nil && i.Running {
		err = a.d.Stop(ctx, id)
	}
	if err == nil {
		err = a.d.Remove(ctx, id)
	}
	if err == nil {
		err = a.k.Trash(id)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.busy, id)
	if err != nil {
		return err
	}
	delete(a.recs, id)
	delete(a.use, id)
	return errors.Join(a.save(), a.writeRoutes())
}

func (a *Agent) List(ctx context.Context) (map[string]spec.Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]spec.Status{}
	learned := false
	for id, r := range a.recs {
		i, err := a.d.Inspect(ctx, id)
		if err != nil {
			return nil, err
		}
		st := spec.Status{ID: id, LastLines: []string{}}
		if i.Running {
			st.StartedAt, st.MemUsedMB, st.CPUPercent = i.StartedAt, a.use[id].mem, a.use[id].cpu
		}
		rebooted := time.Unix(i.StartedAt, 0).Before(a.boot) // 主機重開或斷電，不是伺服器的錯
		switch {
		case a.busy[id]:
			st.State = "stopping"
		case !i.Running && (r.Halted || rebooted):
			st.State = "stopped"
		default:
			if st.State, st.Reason = Classify(i, r.Installed, nil, time.Now()); st.State == "error" {
				st.LastLines = a.tail(ctx, id)
				st.State, st.Reason = Classify(i, r.Installed, st.LastLines, time.Now())
			}
		}
		if st.State == "running" && !r.Installed {
			r.Installed, learned = true, true
		}
		out[id] = st
	}
	if learned {
		return out, a.save()
	}
	return out, nil
}

func (a *Agent) tail(ctx context.Context, id string) []string {
	r, err := a.d.Logs(ctx, id, 60, false)
	if err != nil {
		return []string{}
	}
	defer r.Close()
	return lastLines(r)
}

func (a *Agent) Host(ctx context.Context) (spec.Host, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	used, err := a.usedMB(ctx, "")
	return spec.Host{PoolMB: a.cfg.PoolMB, UsedMB: used, DiskFreeGB: a.k.FreeGB()}, err
}

func (a *Agent) has(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recs[id] == nil {
		return agentclient.ErrNotFound
	}
	return nil
}

func (a *Agent) Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error) {
	if err := a.has(id); err != nil {
		return nil, err
	}
	return a.d.Logs(ctx, id, min(max(tail, 0), 1000), true)
}

func (a *Agent) Command(ctx context.Context, id, line string) (string, error) {
	if err := a.has(id); err != nil {
		return "", err
	}
	return a.d.Command(ctx, id, line)
}

// Sample 量一次每台的用量，並順便記住哪些已經裝好了。
func (a *Agent) Sample(ctx context.Context) {
	l, err := a.List(ctx)
	if err != nil {
		log.Printf("查狀態失敗：%v", err)
		return
	}
	var wg sync.WaitGroup
	for id, st := range l {
		if st.StartedAt == 0 {
			continue
		}
		wg.Go(func() {
			mem, cpu, err := a.d.Stats(ctx, id)
			if err != nil {
				return
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.recs[id] != nil {
				a.use[id] = usage{mem, cpu}
			}
		})
	}
	wg.Wait()
}

// Run 在背景量用量、清垃圾桶，直到 ctx 結束。
func (a *Agent) Run(ctx context.Context) {
	sample, purge := time.NewTicker(5*time.Second), time.NewTicker(time.Hour)
	defer sample.Stop()
	defer purge.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sample.C:
			a.Sample(ctx)
		case <-purge.C:
			if ids, err := a.k.Purge(time.Now()); err != nil || len(ids) > 0 {
				log.Printf("清垃圾桶：%v %v", ids, err)
			}
		}
	}
}
