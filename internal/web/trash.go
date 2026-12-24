package web

import (
	"context"
	"net/http"
	"time"

	"on4g-mc/internal/spec"
	"on4g-mc/internal/store"
)

// lost 是畫面要的一台刪掉的伺服器。
type lost struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Owner string    `json:"owner"`
	Kind  spec.Kind `json:"kind"`
	MemMB int       `json:"mem_mb"`
	Until int64     `json:"until"` // 留到什麼時候
}

// trash 是某人刪掉、檔案還在的伺服器；owner 空白就是全部。問不到主機就當作沒有，不影響其他內容。
func (s *Web) trash(ctx context.Context, owner string) ([]lost, error) {
	l, err := s.db.Trash(owner)
	if err != nil || len(l) == 0 {
		return []lost{}, err
	}
	out := []lost{}
	bin, err := s.api.Trash(ctx)
	if err != nil {
		message(err)
		return out, nil
	}
	for _, sv := range l {
		if t := bin[sv.ID]; t != 0 {
			out = append(out, lost{ID: sv.ID, Name: sv.Name, Owner: sv.Owner, Kind: sv.Kind, MemMB: sv.MemMB, Until: t})
		}
	}
	return out, nil
}

// undelete 還原刪掉的伺服器。先在名單上佔好名字和額度再動主機，主機沒還原成就退回去。
func (s *Web) undelete(w http.ResponseWriter, r *http.Request, m me) {
	var in struct{ Name string }
	if err := decode(w, r, &in); err != nil {
		s.fail(w, err)
		return
	}
	sv, err := s.db.Deleted(r.PathValue("id"))
	if err == nil && !m.Admin && sv.Owner != m.Username {
		err = store.ErrNotFound // 別人的一律說找不到
	}
	old := sv.Name
	if err == nil {
		sv.Name = in.Name
		err = sv.Validate()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	if err == nil {
		var bin map[string]int64
		if bin, err = s.api.Trash(ctx); err == nil && bin[sv.ID] == 0 {
			s.say(w, http.StatusNotFound, "已經超過 7 天，檔案清掉了")
			return
		}
	}
	if err == nil {
		err = s.db.Undelete(sv.ID, sv.Name, !m.Admin)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.api.Undelete(ctx, sv.ID, sv.Name); err != nil {
		s.drop(sv.ID)
		s.fail(w, err)
		return
	}
	detail := ""
	if sv.Name != old {
		detail = "原本叫 " + old
	}
	s.audit(m.Username, "undelete", sv.Name, detail)
	s.json(w, 200, map[string]string{"id": sv.ID})
}
