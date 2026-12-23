package web

import (
	"context"
	"log"
	"net/http"
	"time"

	"on4g-mc/internal/routes"
	"on4g-mc/internal/spec"
)

const fresh = 3 * time.Minute // 超過這麼久沒量到，就說不知道

// Sample 記下每台現在有沒有開、幾個人在玩。公開頁只看這裡記的，不會每次都去問主機。
func (s *Web) Sample(ctx context.Context, now time.Time) bool {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Wait)
	defer cancel()
	st, err := s.api.List(ctx)
	if err != nil {
		return false // 連不到主機時不記，才不會看起來像關機
	}
	s.mu.Lock()
	s.last, s.lastAt = st, now
	s.mu.Unlock()
	for id, v := range st {
		if err := s.db.AddSample(id, now, v); err != nil {
			log.Print(err)
			return true
		}
	}
	if err := s.db.PruneSamples(now); err != nil {
		log.Print(err)
	}
	return true
}

// shown 是給人看的狀態：自動關機的叫休眠，跟主人自己關的分開。
func shown(v spec.Status) string {
	if v.Asleep && v.State == "stopped" {
		return "asleep"
	}
	return v.State
}

// status 是公開的：不能有擁有者、名單、紀錄、編號和用量。
func (s *Web) status(w http.ResponseWriter, r *http.Request) {
	sv, err := s.db.ByName(r.PathValue("name"))
	if err != nil || !sv.Public {
		s.say(w, http.StatusNotFound, "找不到這個狀態頁，可能是網址打錯或主人沒有公開")
		return
	}
	now := time.Now()
	h, err := s.db.History(sv.ID, now)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.mu.Lock()
	v, at := s.last[sv.ID], s.lastAt
	s.mu.Unlock()
	if now.Sub(at) > fresh || v.State == "" {
		v = spec.Status{State: "unknown"}
	}
	if u, err := s.db.User(sv.Owner); err != nil || u.Status == "suspended" {
		v = spec.Status{State: "stopped"}
	}
	s.json(w, 200, map[string]any{"name": sv.Name, "address": sv.Name + routes.Domain, "kind": sv.Kind, "pack": sv.Pack,
		"version": sv.Version, "open": sv.Open, "state": shown(v), "started_at": v.StartedAt,
		"online": v.Online, "max": v.MaxPlayers, "check": v.Check, "check_ms": v.CheckMS, "checked_at": v.CheckedAt, "avg_ms": h.AvgMS, "hours": h.Hours, "days": h.Days})
}

func (s *Web) setPublic(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in struct{ Public bool }
	err := decode(w, r, &in)
	if err == nil {
		err = s.db.SetPublic(sv.ID, in.Public)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	detail := "關閉"
	if in.Public {
		detail = "公開"
	}
	s.audit(m.Username, "public", sv.Name, detail)
	s.json(w, 200, map[string]bool{"ok": true})
}
