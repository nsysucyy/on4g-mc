package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"on4g-mc/internal/spec"
)

// setTasks 換掉整份排程。排程只記在主機上，現在的在伺服器狀態的 tasks。
func (s *Web) setTasks(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in struct{ Tasks []spec.Task }
	err := decode(w, r, &in)
	if err == nil && in.Tasks == nil {
		err = spec.Say("格式不正確")
	}
	if err == nil {
		err = spec.ValidateTasks(in.Tasks)
	}
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Wait)
		defer cancel()
		err = s.api.SetTasks(ctx, sv.ID, in.Tasks)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	l := []string{}
	for _, t := range in.Tasks {
		l = append(l, fmt.Sprintf("%02d:%02d %s", t.At/60, t.At%60, strings.TrimSpace(map[string]string{"restart": "重開", "say": "廣播", "command": "指令"}[t.Do]+" "+t.Text)))
	}
	if len(l) == 0 {
		l = append(l, "全部拿掉")
	}
	s.audit(m.Username, "tasks", sv.Name, strings.Join(l, "、"))
	s.json(w, 200, map[string]bool{"ok": true})
}
