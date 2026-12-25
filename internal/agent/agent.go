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
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/bundle"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/doctor"
	"on4g-mc/internal/routes"
	"on4g-mc/internal/spec"
)

type Docker interface {
	EnsureNetwork(context.Context) error
	Create(ctx context.Context, sv spec.Server, ip, dataDir string) error
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Kill(ctx context.Context, id string) error
	Remove(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (dock.Info, error)
	Logs(ctx context.Context, id string, tail int, follow bool) (io.ReadCloser, error)
	Command(ctx context.Context, id, line string) (string, error)
	Stats(ctx context.Context, id string) (dock.Usage, error)
}

type Disks interface {
	Create(id string, gb int) (string, error)
	Mount(id string) (string, error)
	Trash(id string) error
	Untrash(id string) error
	Trashed() map[string]time.Time // 垃圾桶裡的，各自留到什麼時候
	Purge(now time.Time) ([]string, error)
	FreeGB() int
}

type Config struct {
	Root   string                                                                    // 放 servers.json
	Routes string                                                                    // mc-router 的分流檔
	PoolMB int                                                                       // 所有開著的伺服器加起來最多用多少記憶體
	Reload func() error                                                              // 通知 mc-router 重讀
	Ping   func(ctx context.Context, addr, host string) (online, max int, err error) // 像遊戲的多人清單一樣問；沒設就不問
	Router string                                                                    // 玩家連進來的分流器，每 5 分鐘從這裡測一次；空的就不測
	Retry  time.Duration                                                             // 測試失敗後，隔多久再試一次
	Waker  string                                                                    // 休眠的伺服器，網址改指到這裡（mcweb 的門口）；空的就不改
	Idle   time.Duration                                                             // 這麼久沒人在線就自動關機；0 是不關
}

type record struct {
	Server    spec.Server `json:"server"`
	IP        string      `json:"ip"`
	Installed bool        `json:"installed"`     // 至少成功開起來過一次
	Halted    bool        `json:"halted"`        // 是使用者自己關的
	Slept     bool        `json:"slept"`         // 太久沒人玩，自動關機的
	Waking    bool        `json:"waking"`        // 從休眠叫醒，還沒開好
	Boot      int         `json:"boot"`          // 上次開機花幾秒，給頁面倒數用
	Drop      bool        `json:"drop"`          // 建立或刪除做到一半；下次啟動時清掉
	Bin       bool        `json:"bin,omitempty"` // 是刪掉的（不是沒建成），可以從垃圾桶還原
	Tries     int         `json:"tries"`         // 失敗後自動重試了幾次
	Stale     bool        `json:"stale"`         // 設定改過，下次開機要重建容器
	Quiet     bool        `json:"quiet"`         // 打包中，遊戲暫停寫入硬碟
	Answered  bool        `json:"answered"`      // 回答過「幾個人在玩」

	Dirty       bool   `json:"dirty"`        // 上次備份以後開過，世界可能變了
	NextBackup  int64  `json:"next_backup"`  // 下次自動備份的時間；0 是還沒備份過，馬上備份
	BackupError string `json:"backup_error"` // 上次備份或還原失敗的原因
	Restoring   int64  `json:"restoring"`    // 正在換成這個時間的備份；世界只有一半，不能開

	Tasks []planned `json:"tasks,omitempty"` // 排程

	Was       *before `json:"was,omitempty"`        // 上次更新模組包之前的樣子
	PackError string  `json:"pack_error,omitempty"` // 上次更新或換回失敗的原因

	Dropped []doctor.Mod `json:"dropped,omitempty"` // 自動拿掉的模組
	Gone    []string     `json:"gone,omitempty"`    // 試著補裝過，模組包裡根本沒有的
	Heals   int          `json:"heals"`             // 這次自動處理了幾輪
	Back    int          `json:"back"`              // 拿掉的又出現，連續幾輪了
	Why     string       `json:"why,omitempty"`     // 看紀錄得到的失敗原因；再開一次就清掉
	Lines   []string     `json:"lines,omitempty"`

	rev int // 每次開關機加一，查狀態時用來發現「查到一半變了」
}

type usage struct {
	dock.Usage
	online, max int
	asked       time.Time // 上次問幾個人在玩
	empty       time.Time // 從什麼時候開始沒人在線；有人在就是零
	check       string    // 上次連線測試的結果
	boot        int64     // 看到它正在開機，這是開始的時間
	clock       int       // 遊戲裡的時間
	clockAt     int64     // 什麼時候問到的；0 是不知道
	clockRuns   bool
	clockTry    time.Time // 上次對時
	clockMiss   int       // 連續幾次沒問到
	clockEmpty  bool      // 上次對時的時候有沒有人在玩
	ms          int
	checked     int64
	ruled       int64  // 這次開機（開始時間）說過互打的規則了
	up          int64  // 這次開機（開始時間）有開好過
	looked      int64  // 這次開機（開始時間）的失敗原因看過了
	dead        string // 說自己當掉時的紀錄，和從什麼時候起沒再變
	deadAt      time.Time
}

type Agent struct {
	cfg  Config
	d    Docker
	k    Disks
	boot time.Time
	now  func() time.Time

	disk sync.Mutex     // 建硬碟一次一個，剩餘空間才算得準
	bg   sync.WaitGroup // 背景的關機和重開

	mu     sync.Mutex // 保護以下全部；算記憶體總額和開機要在同一把鎖內
	recs   map[string]*record
	busy   map[string]string // 正在建立、關機、重開或刪除的，值是要顯示的狀態
	hold   map[string]bool   // busy 之中，關完還要再開的
	use    map[string]usage
	job    *job              // 正在打包、備份或還原的
	failed map[string]string // 上次打包失敗的原因

	unzip func(ctx context.Context, src, dir string, uid int, progress func(int64)) error // bundle.Restore，測試時會換掉
}

func New(ctx context.Context, cfg Config, d Docker, k Disks) (*Agent, error) {
	if cfg.PoolMB <= 0 {
		return nil, errors.New("沒有設定 MC_POOL_MB（遊戲可用的記憶體總額）")
	}
	if cfg.Retry == 0 {
		cfg.Retry = 5 * time.Second
	}
	a := &Agent{cfg: cfg, d: d, k: k, boot: bootTime(), now: time.Now, recs: map[string]*record{},
		busy: map[string]string{}, hold: map[string]bool{}, use: map[string]usage{}, failed: map[string]string{}, unzip: bundle.Restore}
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
	for id, r := range a.recs {
		if r.Drop {
			if err := a.clear(ctx, id); err != nil {
				log.Printf("%s 上次沒做完，這次也沒清乾淨：%v", id, err)
			}
			continue
		}
		if _, err := k.Mount(id); err != nil {
			log.Printf("%s 掛載失敗：%v", id, err) // 其他台照常
		} else if r.Restoring != 0 {
			a.finishRestore(ctx, id, r)
		}
	}
	a.resume()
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
		if r.Drop {
			continue
		}
		m[r.Server.Name] = r.IP + ":25565"
		if a.cfg.Waker != "" && (r.Slept || r.Waking) {
			m[r.Server.Name] = a.cfg.Waker
		}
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
	return "", spec.Say("伺服器數量到上限了")
}

// Create 先記下來才動手，中途被砍掉的話下次啟動會清掉。慢的部分不佔鎖。
func (a *Agent) Create(ctx context.Context, sv spec.Server) error {
	if err := sv.Validate(); err != nil {
		return err
	}
	if sv.MemMB > a.cfg.PoolMB {
		return a.tooBig()
	}
	r, err := a.reserve(sv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute) // 對方斷線也要做完
	defer cancel()
	if err = a.build(ctx, r); err == nil {
		a.mu.Lock()
		r.Drop = false
		r.rev++
		if err = errors.Join(a.save(), a.writeRoutes()); err == nil {
			delete(a.busy, sv.ID)
			a.mu.Unlock()
			return nil
		}
		r.Drop = true
		a.mu.Unlock()
	}
	if e := a.clear(context.WithoutCancel(ctx), sv.ID); e != nil {
		log.Printf("%s 建立失敗後清理不完全：%v", sv.ID, e)
	}
	return err
}

func (a *Agent) reserve(sv spec.Server) (*record, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, r := range a.recs {
		if id == sv.ID || r.Server.Name == sv.Name {
			return nil, spec.Say("這個名字有人用了")
		}
	}
	ip, err := a.freeIP()
	if err != nil {
		return nil, err
	}
	r := &record{Server: sv, IP: ip, Drop: true, NextBackup: nextBackup(a.now()).Unix()}
	r.Tasks = fresh(sv.FirstTasks(), a.now())
	a.recs[sv.ID] = r
	if err := a.save(); err != nil {
		delete(a.recs, sv.ID)
		return nil, err
	}
	a.busy[sv.ID] = "installing"
	return r, nil
}

func (a *Agent) build(ctx context.Context, r *record) error {
	a.disk.Lock()
	dir, err := a.k.Create(r.Server.ID, r.Server.DiskGB)
	a.disk.Unlock()
	if err != nil {
		return err
	}
	return a.d.Create(ctx, r.Server, r.IP, dir)
}

// clear 收掉容器、硬碟和紀錄。沒收乾淨就留著紀錄，之後可以再刪一次。
func (a *Agent) clear(ctx context.Context, id string) error {
	err := errors.Join(a.dropFiles(id), a.d.Remove(ctx, id))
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

func (a *Agent) get(id string) (*record, error) {
	r := a.recs[id]
	if r == nil {
		return nil, agentclient.ErrNotFound
	}
	if a.busy[id] != "" {
		return nil, agentclient.ErrBusy
	}
	return r, nil
}

const dropped = "建立或刪除只做到一半，請再按一次刪除"

// usable 是可以開關機的伺服器。
func (a *Agent) usable(id string) (*record, error) {
	r, err := a.get(id)
	if err == nil && r.Drop {
		return nil, spec.Say(dropped)
	}
	return r, err
}

type slot struct {
	r    record
	hold bool
}

// slots 要在鎖內呼叫。except 是正要開的那台。
func (a *Agent) slots(except string) (out []slot) {
	for id, r := range a.recs {
		if id != except {
			out = append(out, slot{*r, a.hold[id]})
		}
	}
	return
}

func (a *Agent) usedMB(ctx context.Context, l []slot) (int, error) {
	sum := 0
	for _, s := range l {
		i, err := a.d.Inspect(ctx, s.r.Server.ID)
		if err != nil {
			return 0, err
		}
		switch {
		case i.Running: // 剛改小、還沒關完的，記憶體還沒還
			sum += max(i.MemMB, s.r.Server.MemMB)
		case s.hold || a.again(&s.r, i):
			sum += s.r.Server.MemMB
		}
	}
	return sum, nil
}

func (a *Agent) Start(ctx context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	r.Tries, r.Heals, r.Back = 0, 0, 0
	return a.start(context.WithoutCancel(ctx), r)
}

func (a *Agent) start(ctx context.Context, r *record) error {
	id := r.Server.ID
	i, err := a.d.Inspect(ctx, id)
	if err != nil || i.Running {
		return err
	}
	if r.Restoring != 0 {
		return spec.Say("世界還原到一半，先到「備份」再還原一次")
	}
	used, err := a.usedMB(ctx, a.slots(id))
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
	if r.Server.File == "" { // 這個功能上線前就裝好的，也從這次開始鎖住
		if root, err := os.OpenRoot(dir); err == nil {
			r.pin(root)
			root.Close()
		}
	}
	if i.Exists && r.Stale { // 設定寫在容器裡，只能重建；世界在硬碟上，不受影響
		if err := a.d.Remove(ctx, id); err != nil {
			return err
		}
		i.Exists = false
	}
	if !i.Exists {
		if err := a.d.Create(ctx, r.Server, r.IP, dir); err != nil {
			return err
		}
	}
	sweep(dir, r.Server.Removed)
	r.Stale, r.Why, r.Lines = false, "", nil
	if err := a.d.Start(ctx, id); err != nil {
		return err
	}
	r.Waking = r.Waking || r.Slept
	r.Halted, r.Slept, r.Dirty = false, false, true
	r.rev++
	return a.save()
}

// rebooted：這台最後一次開是在主機上次重開之前，所以是斷電或重開機，不是伺服器的錯。
func (a *Agent) rebooted(i dock.Info) bool { return time.Unix(i.StartedAt, 0).Before(a.boot) }

func tries(r *record, i dock.Info) int {
	if r.Installed && i.FinishedAt-i.StartedAt > 600 {
		return 0 // 好好跑了一陣子才當掉，重新算
	}
	return r.Tries
}

// again：剛剛失敗，還要自動再試（最多兩次）。
func (a *Agent) again(r *record, i dock.Info) bool {
	return i.Exists && !i.Running && i.StartedAt > 0 && i.ExitCode != 0 &&
		!r.Halted && !r.Drop && !a.rebooted(i) && tries(r, i) < 2
}

func (a *Agent) retry(ctx context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil || !a.again(r, i) {
		return err
	}
	r.Tries = tries(r, i) + 1
	return a.start(ctx, r)
}

func (a *Agent) Stop(ctx context.Context, id string) error    { return a.halt(id, false, false) }
func (a *Agent) Restart(ctx context.Context, id string) error { return a.halt(id, true, false) }

// halt 在背景關機（最多要等 90 秒存檔），again 表示關完再開，slept 表示是太久沒人玩。
func (a *Agent) halt(id string, again, slept bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err == nil {
		a.close(r, again, slept)
	}
	return err
}

// close 要在鎖內呼叫。
func (a *Agent) close(r *record, again, slept bool) {
	id := r.Server.ID
	a.busy[id], a.hold[id] = "stopping", again
	a.bg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := a.d.Stop(ctx, id)
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.busy, id)
		delete(a.hold, id)
		r.rev++
		if err == nil {
			door := r.Slept || r.Waking
			r.Halted, r.Slept, r.Waking = true, slept, false
			if err = a.save(); err == nil && door != slept {
				err = a.writeRoutes()
			}
		}
		if err == nil && again {
			r.Tries, r.Heals, r.Back = 0, 0, 0
			err = a.start(ctx, r)
		}
		if err != nil {
			log.Printf("%s 關機或重開失敗：%v", id, err)
		}
	})
}

// Resize 改記憶體和 CPU。大小寫在容器裡，要重建才算數：開著的直接重開，沒開的下次開機生效。
func (a *Agent) Resize(ctx context.Context, id string, to spec.Size) (restarted bool, err error) {
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return false, err
	}
	old, stale := r.Server, r.Stale
	next := old
	next.MemMB, next.CPU = to.MemMB, to.CPU
	if err := next.Validate(); err != nil {
		return false, err
	}
	if next.MemMB > a.cfg.PoolMB {
		return false, a.tooBig()
	}
	if to == (spec.Size{MemMB: old.MemMB, CPU: old.CPU}) {
		return false, nil
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil {
		return false, err
	}
	if i.Running { // 先看重開後放不放得下，不然關了就開不回來
		used, err := a.usedMB(ctx, a.slots(id))
		if err != nil {
			return false, err
		}
		if free := a.cfg.PoolMB - used; next.MemMB > free {
			return false, spec.Say("主機目前最多只能給這台 %.4g GB，等別人關機後再加", float64(free/512)/2)
		}
	}
	r.Server, r.Stale = next, true
	if err := a.save(); err != nil {
		r.Server, r.Stale = old, stale
		return false, err
	}
	if i.Running {
		a.close(r, true, false)
	}
	return i.Running, nil
}

func (a *Agent) tooBig() error {
	return spec.Say("主機最多只能給遊戲 %.1f GB 記憶體", float64(a.cfg.PoolMB)/1024)
}

// Drain 等背景的關機和重開做完，結束程式前呼叫。
func (a *Agent) Drain() {
	a.mu.Lock()
	if a.job != nil {
		a.job.cancel()
	}
	a.mu.Unlock()
	a.bg.Wait()
}

// Delete 等遊戲關好才刪；硬碟、設定和備份進垃圾桶，7 天內可以還原。
func (a *Agent) Delete(ctx context.Context, id string) error {
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	r, err := a.get(id)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	a.busy[id] = "stopping"
	a.mu.Unlock()

	i, err := a.d.Inspect(ctx, id)
	if err == nil && i.Running {
		err = a.d.Stop(ctx, id)
	}
	a.mu.Lock()
	if err == nil {
		r.Bin, r.Drop = r.Bin || !r.Drop, true // 從這裡開始不能回頭
		err = a.save()
	}
	if err != nil {
		delete(a.busy, id)
		a.mu.Unlock()
		return err
	}
	a.mu.Unlock()
	return a.clear(ctx, id)
}

// status 查一台的狀態。問 Docker 時不佔鎖；問到一半狀態變了就重問。
func (a *Agent) status(ctx context.Context, id string) (st spec.Status, retry, ok bool, err error) {
	for {
		a.mu.Lock()
		p := a.recs[id]
		if p == nil {
			a.mu.Unlock()
			return st, false, false, nil
		}
		r, busy, use, b, bs := *p, a.busy[id], a.use[id], a.bundleOf(id), a.backupsOf(id, p)
		a.mu.Unlock()

		i, err := a.d.Inspect(ctx, id)
		if err != nil {
			return st, false, false, err
		}
		st = spec.Status{ID: id, Bundle: b, Backups: bs, Tasks: r.tasks(), Release: r.release(), Dropped: []string{}, Short: []string{}, Broken: []string{}, Added: []string{}, Fetched: []string{}, LastLines: []string{}, Check: use.check, CheckMS: use.ms, CheckedAt: use.checked}
		for _, x := range r.Server.Need {
			if !slices.Contains(r.Gone, x) {
				st.Added = append(st.Added, x)
			}
		}
		for _, m := range r.Dropped {
			switch {
			case m.Short:
				st.Short = also(st.Short, m.Name)
			case m.Broken:
				st.Broken = also(st.Broken, m.Name)
			default:
				st.Dropped = also(st.Dropped, m.Name)
			}
		}
		if i.Running {
			st.StartedAt, st.MemUsedMB, st.CPUPercent = i.StartedAt, use.MemMB, use.CPU
			st.NetRx, st.NetTx = use.Rx, use.Tx
			st.Online, st.MaxPlayers = use.online, use.max
			st.Clock, st.ClockAt, st.ClockRuns = use.clock, use.clockAt, use.clockRuns
		}
		if u := use; i.Running && (i.Health == "healthy" || u.up == i.StartedAt) { // 開好了才能說補齊了
			for _, x := range r.Server.Fetch {
				st.Fetched = also(st.Fetched, x.Mod)
			}
		}
		retry = false
		switch {
		case busy != "":
			st.State = busy
		case r.Drop:
			st.State, st.Reason = "error", dropped
		case !i.Running && (r.Halted || a.rebooted(i)):
			st.State = "stopped"
		case !i.Running && r.Why != "":
			st.State, st.Reason, st.LastLines = "error", r.Why, r.Lines
		case a.again(&r, i):
			retry, st.State = true, "installing"
			if r.Installed {
				st.State = "starting"
			}
		default:
			if st.State, st.Reason = Classify(i, r.Installed, nil, time.Now()); st.State == "error" {
				st.LastLines = a.tail(ctx, id)
				st.State, st.Reason = Classify(i, r.Installed, st.LastLines, time.Now())
			}
		}

		a.mu.Lock()
		same := a.recs[id] == p && p.rev == r.rev && a.busy[id] == busy
		st.Asleep = st.State == "stopped" && p.Slept
		if st.State == "running" && a.cfg.Idle > 0 && !use.empty.IsZero() {
			st.SleepAt = use.empty.Add(a.cfg.Idle).Unix()
		}
		if st.State == "starting" && st.StartedAt > 0 {
			st.ReadyAt = st.StartedAt + int64(p.bootTime())
		}
		if u := a.use[id]; same && st.State == "running" && u.up != st.StartedAt {
			u.up = st.StartedAt
			a.use[id] = u
			if p.Server.File == "" && a.pinned(id, p) { // 裝好了，從現在起就是這一版
				st.Release = p.release()
				err = a.save()
			}
		}
		if same && st.State == "running" && !p.Installed {
			p.Installed = true
			err = errors.Join(err, a.save())
		}
		a.mu.Unlock()
		if same {
			return st, retry, true, err
		}
	}
}

func also(l []string, x string) []string {
	if slices.Contains(l, x) {
		return l
	}
	return append(l, x)
}

// bootTime 估計開機要幾秒：上次量到的，沒量過就抓個大概。
func (r *record) bootTime() int {
	switch {
	case r.Boot > 0:
		return r.Boot
	case r.Server.Pack != "":
		return 180
	}
	return 60
}

func (a *Agent) statuses(ctx context.Context) (map[string]spec.Status, []string, error) {
	a.mu.Lock()
	ids := slices.Collect(maps.Keys(a.recs))
	a.mu.Unlock()
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		out   = map[string]spec.Status{}
		again []string
		errs  []error
	)
	for _, id := range ids {
		wg.Go(func() {
			st, retry, ok, err := a.status(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			} else if ok {
				out[id] = st
			}
			if retry {
				again = append(again, id)
			}
		})
	}
	wg.Wait()
	return out, again, errors.Join(errs...)
}

func (a *Agent) List(ctx context.Context) (map[string]spec.Status, error) {
	l, _, err := a.statuses(ctx)
	if err != nil {
		return nil, err
	}
	return l, nil
}

func (a *Agent) tail(ctx context.Context, id string) []string {
	r, err := a.d.Logs(ctx, id, 400, false)
	if err != nil {
		return []string{}
	}
	defer r.Close()
	return lastLines(r)
}

func (a *Agent) Host(ctx context.Context) (spec.Host, error) {
	a.mu.Lock()
	l := a.slots("")
	a.mu.Unlock()
	used, err := a.usedMB(ctx, l)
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

// SetAccess 改誰可以進來。開著的直接下指令，馬上生效；沒開或還在安裝的，下次開機生效。
func (a *Agent) SetAccess(ctx context.Context, id string, ac spec.Access) (live bool, err error) {
	ctx = context.WithoutCancel(ctx)
	old, err := a.keepAccess(id, ac)
	if err != nil {
		return false, err
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil || !i.Running {
		return false, err
	}
	inside := slices.Clone(old.Players) // 目前可能在遊戲名單裡的人
	lines := accessLines(old, ac)
	if !ac.Open {
		out, err := a.d.Command(ctx, id, "whitelist list")
		if err != nil {
			log.Printf("%s 還不能下指令，重開後才會生效：%v", id, err)
			return false, nil
		}
		for _, p := range listed(out) {
			if !slices.Contains(inside, p) {
				inside = append(inside, p)
			}
		}
		for _, p := range inside {
			if !slices.Contains(ac.Players, p) {
				lines = append(lines, "whitelist remove "+p, "deop "+p, "kick "+p)
			}
		}
		lines = append(lines, "whitelist on")
	}
	for _, line := range lines {
		if _, err := a.d.Command(ctx, id, line); err != nil {
			log.Printf("%s 還不能下指令，重開後才會生效：%v", id, err)
			return false, nil
		}
	}
	return true, nil
}

func (a *Agent) keepAccess(id string, ac spec.Access) (old spec.Access, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return old, err
	}
	sv, stale := r.Server, r.Stale
	old = spec.Access{Open: sv.Open, Players: sv.Players}
	next := sv
	next.Open, next.Players = ac.Open, ac.Players
	if err := next.Validate(); err != nil {
		return old, err
	}
	r.Server, r.Stale = next, true
	if err := a.save(); err != nil {
		r.Server, r.Stale = sv, stale
		return old, err
	}
	return old, nil
}

func accessLines(old, now spec.Access) (l []string) {
	if len(now.Players) > 0 && (len(old.Players) == 0 || old.Players[0] != now.Players[0]) {
		l = append(l, "op "+now.Players[0])
	}
	if now.Open {
		return append(l, "whitelist off")
	}
	for _, p := range now.Players {
		if old.Open || !slices.Contains(old.Players, p) {
			l = append(l, "whitelist add "+p)
		}
	}
	return l
}

// listed 從「whitelist list」的回應取出名字；每個版本的寫法不同，模組也可能亂回。
func listed(out string) (names []string) {
	_, out, _ = strings.Cut(out, ":")
	for _, p := range strings.Split(strings.ReplaceAll(out, " and ", ","), ",") {
		if p = strings.TrimSpace(p); spec.ValidPlayer(p) && len(names) < 200 {
			names = append(names, p)
		}
	}
	return
}

// Sample 量一次每台的用量，順便記住哪些已經裝好了、把剛失敗的再試一次。
func (a *Agent) Sample(ctx context.Context) {
	l, again, err := a.statuses(ctx)
	if err != nil {
		log.Printf("查狀態失敗：%v", err)
		return
	}
	for id, st := range l { // 還在跑卻早就當掉的，和自己結束的（有些當掉也說是正常結束）
		booting := st.StartedAt > 0 && (st.State == "installing" || st.State == "starting")
		if booting && !a.hung(ctx, id) || !booting && (st.StartedAt > 0 || st.State != "stopped" && !slices.Contains(again, id)) {
			continue
		}
		if a.heal(ctx, id) {
			again = slices.DeleteFunc(again, func(x string) bool { return x == id })
		}
	}
	for _, id := range again {
		if err := a.retry(context.WithoutCancel(ctx), id); err != nil {
			log.Printf("%s 自動重試失敗：%v", id, err)
		}
	}
	var wg sync.WaitGroup
	for id, st := range l {
		wg.Go(func() { a.ask(ctx, id, st) })
		wg.Go(func() { a.rules(ctx, id, st) })
		wg.Go(func() { a.plan(ctx, id, st) })
		if st.StartedAt == 0 {
			continue
		}
		wg.Go(func() {
			got, err := a.d.Stats(ctx, id)
			if err != nil {
				return
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.recs[id] != nil {
				u := a.use[id]
				u.Usage = got
				a.use[id] = u
			}
		})
	}
	wg.Wait()
}

// ask 每 30 秒直接問遊戲幾個人在玩；每 5 分鐘再照玩家的路徑（經過分流器、用網址）連一次。
func (a *Agent) ask(ctx context.Context, id string, st spec.Status) {
	running, now := st.State == "running", a.now()
	a.mu.Lock()
	r, u := a.recs[id], a.use[id]
	if r != nil && running && r.Waking { // 叫醒的開好了，網址換回遊戲
		r.Waking = false
		if err := errors.Join(a.save(), a.writeRoutes()); err != nil {
			log.Print(err)
			r.Waking = true // 5 秒後再換一次，不然朋友會一直卡在門口
		}
	}
	if r != nil && st.State == "starting" {
		u.boot = st.StartedAt
	} else if r != nil && running && u.boot != 0 {
		if u.boot == st.StartedAt {
			r.Boot = max(1, int(now.Unix()-u.boot))
			if err := a.save(); err != nil {
				log.Print(err)
			}
		}
		u.boot = 0
	}
	if r != nil {
		a.use[id] = u
	}
	if r == nil || a.cfg.Ping == nil {
		a.mu.Unlock()
		return
	}
	// 開得好好的卻當掉：不管是停在錯誤，還是正在自動重開，都算連不上
	down := r.Installed && (st.State == "error" || st.State == "starting" && r.Tries > 0)
	over := a.cfg.Idle > 0 && !u.empty.IsZero() && now.Sub(u.empty) >= a.cfg.Idle // 倒數完了，馬上再確認一次
	due := running && (over || time.Since(u.asked) > 28*time.Second)
	if due {
		u.asked = time.Now()
	}
	if !running {
		u.asked, u.empty, u.online, u.max = time.Time{}, time.Time{}, 0, 0
		u.clockTry, u.clockAt, u.clockMiss = time.Time{}, 0, 0
		if !down {
			u.check, u.checked = "", 0 // 沒開的時候不測，也不算連不上
		}
	}
	a.use[id] = u
	ip, host, test := r.IP, r.Server.Name+routes.Domain, now.Unix()/300 != u.checked/300
	a.mu.Unlock()

	set := func(f func(r *record, u *usage)) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.recs[id] == r {
			u := a.use[id]
			f(r, &u)
			a.use[id] = u
		}
	}
	if due {
		online, most, err := a.cfg.Ping(ctx, ip+":25565", "localhost")
		sleep, clock := false, false
		set(func(r *record, u *usage) {
			u.online, u.max = online, most
			if err == nil && !r.Answered {
				r.Answered = true
				if err := a.save(); err != nil {
					log.Print(err)
				}
			}
			switch { // 問不到的時候不動，等下次問到再決定
			case err != nil:
			case online > 0:
				u.empty = time.Time{}
			case u.empty.IsZero():
				u.empty = now
			default:
				sleep = a.cfg.Idle > 0 && now.Sub(u.empty) >= a.cfg.Idle && (a.job == nil || a.job.id != id)
			}
			// 每次對時遊戲都會在主控台印幾行，所以 5 分鐘才對一次；新版沒人在線一分鐘後時間會停，那時多對一次
			paused := u.empty.Add(90 * time.Second)
			clock = err == nil && !sleep && (now.Sub(u.clockTry) >= 5*time.Minute || u.clockEmpty != (online == 0) ||
				online == 0 && u.clockTry.Before(paused) && !now.Before(paused))
			if clock {
				u.clockTry, u.clockEmpty = now, online == 0
			}
		})
		if clock {
			at, runs, ok := a.clock(ctx, id)
			set(func(_ *record, u *usage) {
				if u.clock, u.clockRuns, u.clockAt = at, runs, 0; ok {
					u.clockAt, u.clockMiss = a.now().Unix(), 0
				} else if u.clockMiss++; u.clockMiss <= 3 { // 剛開好很忙時會沒回答，下一輪再問；真的問不到的就別一直問
					u.clockTry = time.Time{}
				}
			})
		}
		if sleep {
			log.Printf("%s 太久沒人在線，自動關機", id)
			if err := a.halt(id, false, true); err != nil {
				log.Print(err)
			}
			return
		}
	}
	if a.cfg.Router == "" || !test || !running && !down {
		return
	}
	ok, ms := false, 0
	for i := 0; running && !ok && i < 2 && ctx.Err() == nil; i++ {
		if i > 0 {
			time.Sleep(a.cfg.Retry)
		}
		t0 := time.Now()
		_, _, err := a.cfg.Ping(ctx, a.cfg.Router, host)
		ok, ms = err == nil, max(1, int(time.Since(t0).Milliseconds()))
	}
	set(func(r *record, u *usage) {
		switch {
		case ok:
			u.check, u.ms, u.checked = "ok", ms, now.Unix()
		case r.Answered: // 從來沒回答過的（很舊的版本不會回）就不算
			u.check, u.ms, u.checked = "fail", 0, now.Unix()
		}
	})
}

// 舊版：「The time is 6000」；26 版起：「Timeline minecraft:day is at 6000 tick(s)」
var clockOld, clockNew = regexp.MustCompile(`(?i)\btime is (\d{1,12})\b`), regexp.MustCompile(`\bis at (\d{1,12}) tick`)

// clock 問遊戲裡現在幾點。問兩次，才知道時間有沒有在走。
func (a *Agent) clock(ctx context.Context, id string) (at int, runs, ok bool) {
	ask := func() (int, bool) {
		for _, q := range []struct {
			line string
			find *regexp.Regexp
		}{{"time query daytime", clockOld}, {"time query day", clockNew}} {
			out, err := a.d.Command(ctx, id, q.line)
			if err != nil {
				return 0, false
			}
			if m := q.find.FindStringSubmatch(out); m != nil {
				n, _ := strconv.ParseInt(m[1], 10, 64)
				return int(n % 24000), true
			}
		}
		return 0, false
	}
	first, ok := ask()
	if !ok {
		return 0, false, false
	}
	time.Sleep(a.cfg.Retry)
	at, ok = ask()
	return at, ok && at != first, ok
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
			a.backups()
		case <-purge.C:
			a.purgeBundles(time.Now())
			a.purge(time.Now())
		}
	}
}
