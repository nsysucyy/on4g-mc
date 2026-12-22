package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/spec"
	"on4g-mc/internal/store"
)

func (s *Web) overview(w http.ResponseWriter, r *http.Request, m me) {
	list, e1 := s.db.Servers("")
	users, e2 := s.db.Users("")
	audit, e3 := s.db.AuditList(100)
	if err := errors.Join(e1, e2, e3); err != nil {
		s.fail(w, err)
		return
	}
	v, notice := s.views(r.Context(), list)
	host, err := s.api.Host(r.Context())
	if err != nil && notice == "" {
		message(err)
		notice = agentclient.ErrDown.Error()
	}
	s.json(w, 200, map[string]any{"host": host, "servers": v, "users": users, "audit": audit,
		"notice": notice, "default_quota": DefaultQuota})
}

func (s *Web) decide(w http.ResponseWriter, r *http.Request, m me) {
	user, action := r.PathValue("user"), r.PathValue("action")
	var in struct {
		Reason string
		Quota  store.Quota
	}
	err := decode(w, r, &in)
	if err == nil {
		err = s.db.Decide(m.Username, user, action, in.Reason, in.Quota)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	detail := in.Reason
	if action == "approve" || action == "quota" {
		q := in.Quota
		detail = fmt.Sprintf("%d 台、記憶體 %.4g GB、硬碟 %d GB、%g 核", q.Servers, float64(q.MemMB)/1024, q.DiskGB, q.CPU)
	}
	s.audit(m.Username, action, user, detail)
	if action == "suspend" {
		s.stopAll(context.WithoutCancel(r.Context()), user, nil)
	}
	s.mailDecided(user, action, in.Reason)
	s.json(w, 200, map[string]bool{"ok": true})
}

// stopAll 關掉某人的伺服器；st 有給的話，跳過已經關的。
func (s *Web) stopAll(ctx context.Context, user string, st map[string]spec.Status) {
	list, err := s.db.Servers(user)
	if err != nil {
		log.Print(err)
		return
	}
	for _, sv := range list {
		if x := st[sv.ID].State; st != nil && (x == "" || x == "stopped" || x == "stopping") {
			continue
		}
		if err := s.api.Stop(ctx, sv.ID); err != nil {
			log.Printf("停權時關 %s 沒成功，30 秒後再試：%v", sv.Name, err)
		}
	}
}

// Enforce 把停權者還開著的伺服器關掉（停權當下剛好在重開、或主機連不到的會漏掉）。
func (s *Web) Enforce(ctx context.Context) {
	users, err := s.db.Users("suspended")
	if err != nil || len(users) == 0 {
		return
	}
	st, err := s.api.List(ctx)
	if err != nil {
		return
	}
	for _, u := range users {
		s.stopAll(ctx, u.Username, st)
	}
}
