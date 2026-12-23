package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"on4g-mc/internal/spec"
	"on4g-mc/internal/store"
)

func (s *Web) bundle(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	if err := s.api.Bundle(r.Context(), sv.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "bundle", sv.Name, "")
	s.json(w, 200, map[string]bool{"ok": true})
}

// download 把打包好的檔案轉給使用者，斷線可以接著下載。
func (s *Web) download(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() { // 程式要結束時不等人慢慢下載完
		select {
		case <-s.cfg.Done:
			cancel()
		case <-ctx.Done():
		}
	}()
	ask := http.Header{}
	for _, k := range []string{"Range", "If-Range"} {
		if v := r.Header.Get(k); v != "" {
			ask.Set(k, v)
		}
	}
	resp, err := s.api.Download(ctx, sv.ID, r.Method, ask)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer resp.Body.Close()
	h := w.Header()
	for _, k := range []string{"Accept-Ranges", "Content-Length", "Content-Range", "Etag", "Last-Modified"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	day := time.Now()
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		day = t
	}
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.zip"`, sv.Name, day.In(store.Taipei).Format("20060102")))
	h.Set("Cache-Control", "private, no-store")
	if r.Method == "GET" && ask.Get("Range") == "" {
		s.audit(m.Username, "download", sv.Name, "")
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
