package web

import (
	"net/http"

	"on4g-mc/internal/spec"
)

const maxUpload = 100 << 20

// 資料夾只有管理員能動：能放模組就能在容器裡跑任何程式，所以伺服器主人自己也不行。

func (s *Web) files(w http.ResponseWriter, r *http.Request, m me) {
	sv, err := s.may(m, r.PathValue("id"), true)
	if err == nil {
		var l []spec.File
		if l, err = s.api.Files(r.Context(), sv.ID, r.URL.Query().Get("path")); err == nil {
			s.json(w, 200, map[string]any{"files": l})
			return
		}
	}
	s.fail(w, err)
}

func (s *Web) putFile(w http.ResponseWriter, r *http.Request, m me) {
	path := r.URL.Query().Get("path")
	sv, err := s.may(m, r.PathValue("id"), true)
	switch {
	case err != nil:
	case r.ContentLength > maxUpload:
		err = spec.Say("一個檔案最多 100 MB")
	default:
		err = s.api.PutFile(r.Context(), sv.ID, path, http.MaxBytesReader(w, r.Body, maxUpload))
	}
	s.changed(w, m, "upload", sv.Name, path, err)
}

func (s *Web) removeFile(w http.ResponseWriter, r *http.Request, m me) {
	var in struct{ Path string }
	err := decode(w, r, &in)
	var sv spec.Server
	if err == nil {
		sv, err = s.may(m, r.PathValue("id"), true)
	}
	if err == nil {
		err = s.api.RemoveFile(r.Context(), sv.ID, in.Path)
	}
	s.changed(w, m, "unfile", sv.Name, in.Path, err)
}

func (s *Web) changed(w http.ResponseWriter, m me, act, name, path string, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, act, name, path)
	s.json(w, 200, map[string]bool{"ok": true})
}
