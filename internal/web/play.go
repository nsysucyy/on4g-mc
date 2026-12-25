package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"on4g-mc/internal/spec"
)

func (s *Web) play(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.Wait)
	defer cancel()
	now, err := s.api.Play(ctx, sv.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.json(w, 200, now)
}

var (
	difficultyName = map[string]string{"peaceful": "和平", "easy": "簡單", "normal": "普通", "hard": "困難"}
	modeName       = map[string]string{"survival": "生存", "creative": "創造", "adventure": "冒險"}
)

// setPlay 改遊戲設定。設定只記在主機上，名單不用改。
func (s *Web) setPlay(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var to spec.Play
	err := decode(w, r, &to)
	if err == nil {
		err = to.Validate()
	}
	if err == nil && to == (spec.Play{}) {
		err = spec.Say("沒有要改的設定")
	}
	live, restarted := false, false
	if err == nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*s.cfg.Wait)
		defer cancel()
		live, restarted, err = s.api.SetPlay(ctx, sv.ID, to)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	var l []string
	if to.Difficulty != "" {
		l = append(l, "難度"+difficultyName[to.Difficulty])
	}
	if to.Mode != "" {
		l = append(l, modeName[to.Mode]+"模式")
	}
	if to.PVP != nil {
		l = append(l, map[bool]string{true: "可以互打", false: "不能互打"}[*to.PVP])
	}
	if to.Max != 0 {
		l = append(l, fmt.Sprintf("最多 %d 人", to.Max))
	}
	s.audit(m.Username, "play", sv.Name, strings.Join(l, "、"))
	s.json(w, 200, map[string]bool{"live": live, "restarted": restarted})
}
