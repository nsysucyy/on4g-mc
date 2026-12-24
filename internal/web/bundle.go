package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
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

// backup 馬上備份世界。
func (s *Web) backup(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	if err := s.api.Backup(r.Context(), sv.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "backup", sv.Name, "")
	s.json(w, 200, map[string]bool{"ok": true})
}

// restore 把世界換成系統自己存的備份。不收使用者的檔案：資料夾只有管理員能動。
func (s *Web) restore(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in struct{ At int64 }
	err := decode(w, r, &in)
	if err == nil {
		err = s.api.Restore(r.Context(), sv.ID, in.At)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "restore", sv.Name, "換成 "+backupName(in.At))
	s.json(w, 200, map[string]bool{"ok": true})
}

// update 把模組包換成主人選的那一版。有沒有新版是瀏覽器去問的，主機不連那些網站。
func (s *Web) update(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in struct{ File string }
	err := decode(w, r, &in)
	if err == nil {
		err = s.api.Update(r.Context(), sv.ID, in.File)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "update", sv.Name, "換成 "+in.File)
	s.json(w, 200, map[string]bool{"ok": true})
}

func (s *Web) rollback(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	if err := s.api.Rollback(r.Context(), sv.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "rollback", sv.Name, "")
	s.json(w, 200, map[string]bool{"ok": true})
}

func backupName(at int64) string {
	return time.Unix(at, 0).In(store.Taipei).Format("1/2 15:04 的備份")
}

// download 把打包好的檔案或世界的備份轉給使用者，斷線可以接著下載。
func (s *Web) download(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	name, at, what := sv.Name, int64(0), ""
	if v := r.PathValue("at"); v != "" {
		if at, _ = strconv.ParseInt(v, 10, 64); at <= 0 {
			s.say(w, http.StatusNotFound, "找不到這份備份")
			return
		}
		name, what = name+"-world", backupName(at)
	}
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
	resp, err := s.api.Download(ctx, sv.ID, at, r.Method, ask)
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
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.zip"`, name, day.In(store.Taipei).Format("20060102")))
	h.Set("Cache-Control", "private, no-store")
	if r.Method == "GET" && ask.Get("Range") == "" {
		s.audit(m.Username, "download", sv.Name, what)
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
