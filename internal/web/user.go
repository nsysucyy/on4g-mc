package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/routes"
	"on4g-mc/internal/spec"
	"on4g-mc/internal/store"
)

func (s *Web) me(w http.ResponseWriter, r *http.Request) {
	m, _, err := s.who(r)
	var used store.Quota
	if err == nil && m.Username != "" {
		used, err = s.db.Used(m.Username)
	}
	limit := store.Quota{}
	if err == nil {
		limit, err = s.db.Allowed(m.User)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	out := map[string]any{"username": m.Username, "name": m.Name, "admin": m.Admin, "status": m.Status,
		"reason": m.Reason, "quota": limit, "used": used, "login_url": s.loginURL()}
	s.json(w, 200, out)
}

func (s *Web) apply(w http.ResponseWriter, r *http.Request, m me) {
	var in struct {
		Want   string
		People int
		Ask    store.Quota
	}
	err := decode(w, r, &in)
	in.Want = strings.TrimSpace(in.Want)
	switch {
	case err != nil:
	case in.Want == "" || utf8.RuneCountInString(in.Want) > 500:
		err = spec.Say("請用 500 字以內說明想玩什麼")
	case in.People < 1 || in.People > 50:
		err = spec.Say("人數請填 1 到 50")
	default:
		err = s.db.Apply(m.Username, in.Want, in.People, in.Ask)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "apply", m.Username, in.Ask.String())
	s.mailApplied(m.Username, in.Want, in.People, in.Ask)
	s.json(w, 200, map[string]bool{"ok": true})
}

// view 是畫面要的一台伺服器。
type view struct {
	spec.Server
	Address    string           `json:"address"`
	State      string           `json:"state"`
	Reason     string           `json:"reason"`
	LastLines  []string         `json:"last_lines"`
	MemUsedMB  int              `json:"mem_used_mb"`
	CPUPercent float64          `json:"cpu_percent"`
	StartedAt  int64            `json:"started_at"`
	SleepAt    int64            `json:"sleep_at"`
	ReadyAt    int64            `json:"ready_at"`
	Clock      int              `json:"clock"`
	ClockAt    int64            `json:"clock_at"`
	ClockRuns  bool             `json:"clock_runs"`
	Bundle     *spec.Bundle     `json:"bundle"`
	Backups    spec.Backups     `json:"backups"`
	Tasks      []spec.TaskState `json:"tasks"`
	Release    spec.Release     `json:"release"`
	Dropped    []string         `json:"dropped"`
	Short      []string         `json:"short"`
	Broken     []string         `json:"broken"`
	Added      []string         `json:"added"`
	Fetched    []string         `json:"fetched"`
}

// views 把名單和主機上的實際狀態合起來。連不到主機時名單照樣給，狀態是 unknown。
func (s *Web) views(ctx context.Context, list []spec.Server) (out []view, notice string) {
	st, err := s.api.List(ctx)
	if err != nil {
		message(err)
		notice = agentclient.ErrDown.Error()
	}
	out = []view{}
	suspended := map[string]bool{}
	if us, e := s.db.Users("suspended"); e == nil {
		for _, u := range us {
			suspended[u.Username] = true
		}
	}
	for _, sv := range list {
		v := view{Server: sv, Address: sv.Name + routes.Domain, State: "unknown", LastLines: []string{}}
		if x, ok := st[sv.ID]; ok {
			v.State, v.Reason, v.LastLines = shown(x), x.Reason, x.LastLines
			v.MemUsedMB, v.CPUPercent, v.StartedAt, v.Bundle, v.Backups, v.Tasks = x.MemUsedMB, x.CPUPercent, x.StartedAt, x.Bundle, x.Backups, x.Tasks
			v.Dropped, v.Short, v.Broken, v.Added, v.Fetched = x.Dropped, x.Short, x.Broken, x.Added, x.Fetched
			v.Release = x.Release
			v.SleepAt, v.ReadyAt, v.Clock, v.ClockAt, v.ClockRuns = x.SleepAt, x.ReadyAt, x.Clock, x.ClockAt, x.ClockRuns
		} else if err == nil {
			v.State, v.Reason = "error", "主機上找不到這台，請通知管理員"
		}
		if suspended[sv.Owner] {
			v.State, v.Reason = "suspended", ""
		}
		out = append(out, v)
	}
	return
}

func (s *Web) list(w http.ResponseWriter, r *http.Request, m me) {
	l, err := s.db.Servers(m.Username)
	if err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Wait)
	defer cancel()
	v, notice := s.views(ctx, l)
	bin, err := s.trash(ctx, m.Username)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := map[string]any{"servers": v, "notice": notice, "free_mb": 0, "trash": bin}
	if h, err := s.api.Host(ctx); err == nil {
		out["free_mb"] = max(h.PoolMB-h.UsedMB, 0)
		if m.Admin { // 管理員沒有額度，開服頁改用主機大小當上限
			out["pool_mb"], out["disk_free_gb"], out["max_cpu"] = h.PoolMB, h.DiskFreeGB, maxCPU
		}
	}
	s.json(w, 200, out)
}

func (s *Web) show(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Wait)
	defer cancel()
	v, notice := s.views(ctx, []spec.Server{sv})
	limit, err := s.limit(ctx, m, sv)
	if err != nil && !errors.Is(err, store.ErrSuspended) {
		s.fail(w, err)
		return
	}
	s.json(w, 200, struct {
		view
		Notice string    `json:"notice"`
		Limit  spec.Size `json:"limit"` // 最大能改到多大
	}{v[0], notice, limit})
}

// limit：管理員沒有額度，看主機多大。
func (s *Web) limit(ctx context.Context, m me, sv spec.Server) (spec.Size, error) {
	if !m.Admin {
		return s.db.Room(sv)
	}
	h, _ := s.api.Host(ctx) // 連不到主機就先不給加
	return spec.Size{MemMB: max(sv.MemMB, h.PoolMB), CPU: max(sv.CPU, maxCPU)}, nil
}

// resize 改記憶體和 CPU。先在名單上佔好額度再改主機，主機沒改成就改回來。
func (s *Web) resize(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var to, old spec.Size
	err := decode(w, r, &to)
	if err == nil {
		next := sv
		next.MemMB, next.CPU = to.MemMB, to.CPU
		err = next.Validate()
	}
	if err == nil && m.Admin && to.CPU > maxCPU {
		err = spec.Say("一台最多 %d 核", maxCPU)
	}
	if err == nil {
		old, err = s.db.Resize(sv.ID, to, !m.Admin)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*s.cfg.Wait)
	defer cancel()
	restarted, err := s.api.Resize(ctx, sv.ID, to)
	if err != nil {
		if _, e := s.db.Resize(sv.ID, old, false); e != nil {
			log.Printf("%s 的大小沒改回來：%v", sv.Name, e)
		}
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "resize", sv.Name, fmt.Sprintf("記憶體 %.4g → %.4g GB、CPU %g → %g 核",
		float64(old.MemMB)/1024, float64(to.MemMB)/1024, old.CPU, to.CPU))
	s.json(w, 200, map[string]bool{"restarted": restarted})
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Web) create(w http.ResponseWriter, r *http.Request, m me) {
	var in struct {
		Name    string    `json:"name"`
		Kind    spec.Kind `json:"kind"`
		Version string    `json:"version"`
		Pack    string    `json:"pack"`
		MemMB   int       `json:"mem_mb"`
		DiskGB  int       `json:"disk_gb"`
		CPU     float64   `json:"cpu"`
		Players []string  `json:"players"`
		Open    bool      `json:"open"`
		Public  bool      `json:"public"`
		Play    spec.Play `json:"play"` // 沒選的是空的，照模組包或遊戲原本的
		Seed    string    `json:"seed"`
		EULA    bool      `json:"eula"`
	}
	if err := decode(w, r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if !in.EULA {
		s.say(w, 400, "要先同意 Minecraft EULA")
		return
	}
	sv := spec.Server{ID: newID(), Name: in.Name, Owner: m.Username, Kind: in.Kind, Version: in.Version, Pack: in.Pack,
		MemMB: in.MemMB, DiskGB: in.DiskGB, CPU: in.CPU, Players: in.Players, Open: in.Open, Public: in.Public, Play: in.Play}
	var err error
	if sv.Seed, err = spec.Seed(in.Seed); err == nil {
		err = sv.Validate()
	}
	switch {
	case err != nil:
	case sv.Kind != spec.Vanilla && sv.Pack == "":
		err = spec.Say("請貼模組包連結，或選原版")
	case m.Admin && sv.CPU > maxCPU:
		err = spec.Say("一台最多 %d 核", maxCPU)
	case m.Admin:
		err = s.db.CreateServerAny(sv)
	default:
		err = s.db.CreateServer(sv)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	// 使用者關掉網頁也要做完，不然主機和名單會對不起來
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 16*time.Minute)
	defer cancel()
	if err := s.api.Create(ctx, sv); err != nil {
		s.drop(sv.ID)
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "create", sv.Name, "")
	notice := ""
	if err := s.api.Start(ctx, sv.ID); err != nil {
		_, msg := message(err)
		notice = "已經建好，但還沒開機：" + msg
	}
	s.json(w, http.StatusCreated, map[string]string{"id": sv.ID, "notice": notice})
}

// drop 收掉沒建成的伺服器。要主機確定沒有這台了，才從名單拿掉；不然先記著，Enforce 會再試。
func (s *Web) drop(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*s.cfg.Wait)
	defer cancel()
	err := s.api.Delete(ctx, id)
	if err == nil || errors.Is(err, agentclient.ErrNotFound) {
		err = s.db.DeleteServer(id)
	}
	if errors.Is(err, store.ErrNotFound) {
		err = nil // 使用者自己先刪掉了
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.undo, id)
	if err != nil {
		log.Printf("%s 沒建成，也還沒清掉，稍後再試：%v", id, err)
		s.undo[id] = true
	}
}

func (s *Web) power(act string) serverHandler {
	do := map[string]func(context.Context, string) error{
		"start": s.api.Start, "stop": s.api.Stop, "restart": s.api.Restart}[act]
	return func(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*s.cfg.Wait)
		defer cancel()
		if err := do(ctx, sv.ID); err != nil {
			s.fail(w, err)
			return
		}
		s.audit(m.Username, act, sv.Name, "")
		s.json(w, 200, map[string]bool{"ok": true})
	}
}

// access 改誰可以進來。先改主機，成功了才改名單。
func (s *Web) access(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in spec.Access
	err := decode(w, r, &in)
	if err == nil {
		sv.Open, sv.Players = in.Open, in.Players
		err = sv.Validate()
	}
	live := false
	if err == nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*s.cfg.Wait)
		defer cancel()
		live, err = s.api.SetAccess(ctx, sv.ID, in)
	}
	if err == nil {
		err = s.db.SetAccess(sv.ID, in)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	detail := "知道網址的人都可以進"
	if !in.Open {
		detail = "只有名單上的 " + strconv.Itoa(len(in.Players)) + " 人可以進"
	}
	s.audit(m.Username, "access", sv.Name, detail)
	s.json(w, 200, map[string]bool{"live": live})
}

func (s *Web) remove(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in struct{ Name string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if in.Name != sv.Name {
		s.say(w, 400, "名字不對，沒有刪除")
		return
	}
	err := s.api.Delete(context.WithoutCancel(r.Context()), sv.ID)
	if err == nil || errors.Is(err, agentclient.ErrNotFound) { // 主機上早就沒有也算刪好
		err = s.db.DeleteServer(sv.ID)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "delete", sv.Name, "")
	s.json(w, 200, map[string]bool{"ok": true})
}
