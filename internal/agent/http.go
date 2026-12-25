package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/spec"
)

// Listen 開 socket，只有 root 和 onmc 群組連得到。
func Listen(path string) (net.Listener, error) {
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		return nil, err
	}
	if g, err := user.LookupGroup("onmc"); err == nil {
		gid, _ := strconv.Atoi(g.Gid)
		if err := os.Chown(path, 0, gid); err != nil {
			return nil, err
		}
	}
	return ln, nil
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		code, msg := "", "主機處理失敗，請通知管理員"
		for k, e := range agentclient.Codes {
			if errors.Is(err, e) {
				code, msg = k, e.Error()
			}
		}
		var ue spec.UserError
		if code == "" && errors.As(err, &ue) {
			msg = ue.Error()
		} else if code == "" {
			log.Print(err) // 內容可能有內部位址或路徑，只留在紀錄裡
		}
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": msg, "code": code}
	}
	json.NewEncoder(w).Encode(v)
}

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return spec.Say("格式不正確")
	}
	if _, err := d.Token(); err != io.EOF {
		return spec.Say("格式不正確")
	}
	return nil
}

func Handler(a *Agent) http.Handler {
	m := http.NewServeMux()
	ok := map[string]bool{"ok": true}
	m.HandleFunc("GET /v1/servers", func(w http.ResponseWriter, r *http.Request) {
		l, err := a.List(r.Context())
		reply(w, l, err)
	})
	m.HandleFunc("GET /v1/host", func(w http.ResponseWriter, r *http.Request) {
		h, err := a.Host(r.Context())
		reply(w, h, err)
	})
	m.HandleFunc("GET /v1/trash", func(w http.ResponseWriter, r *http.Request) { reply(w, a.Trash(), nil) })
	m.HandleFunc("POST /v1/servers", func(w http.ResponseWriter, r *http.Request) {
		var sv spec.Server
		err := decode(r, &sv)
		if err == nil {
			err = a.Create(r.Context(), sv)
		}
		reply(w, ok, err)
	})
	each := func(pattern string, f func(w http.ResponseWriter, r *http.Request, id string)) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if !spec.ValidID(id) {
				reply(w, nil, agentclient.ErrNotFound)
				return
			}
			f(w, r, id)
		})
	}
	each("POST /v1/servers/{id}/start", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Start(r.Context(), id))
	})
	each("POST /v1/servers/{id}/stop", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Stop(r.Context(), id))
	})
	each("POST /v1/servers/{id}/restart", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Restart(r.Context(), id))
	})
	each("DELETE /v1/servers/{id}", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Delete(r.Context(), id))
	})
	each("POST /v1/trash/{id}/undelete", func(w http.ResponseWriter, r *http.Request, id string) {
		var in struct{ Name string }
		err := decode(r, &in)
		if err == nil {
			err = a.Undelete(r.Context(), id, in.Name)
		}
		reply(w, ok, err)
	})
	each("POST /v1/servers/{id}/command", func(w http.ResponseWriter, r *http.Request, id string) {
		var in struct{ Line string }
		err := decode(r, &in)
		out := ""
		if err == nil {
			out, err = a.Command(r.Context(), id, in.Line)
		}
		reply(w, map[string]string{"output": out}, err)
	})
	each("POST /v1/servers/{id}/access", func(w http.ResponseWriter, r *http.Request, id string) {
		var ac spec.Access
		err := decode(r, &ac)
		live := false
		if err == nil {
			live, err = a.SetAccess(r.Context(), id, ac)
		}
		reply(w, map[string]bool{"live": live}, err)
	})
	each("POST /v1/servers/{id}/tasks", func(w http.ResponseWriter, r *http.Request, id string) {
		var in struct{ Tasks []spec.Task }
		err := decode(r, &in)
		if err == nil {
			err = a.SetTasks(id, in.Tasks)
		}
		reply(w, ok, err)
	})
	each("GET /v1/servers/{id}/play", func(w http.ResponseWriter, r *http.Request, id string) {
		now, err := a.Play(id)
		reply(w, now, err)
	})
	each("POST /v1/servers/{id}/play", func(w http.ResponseWriter, r *http.Request, id string) {
		var to spec.Play
		err := decode(r, &to)
		live, restarted := false, false
		if err == nil {
			live, restarted, err = a.SetPlay(r.Context(), id, to)
		}
		reply(w, map[string]bool{"live": live, "restarted": restarted}, err)
	})
	each("POST /v1/servers/{id}/size", func(w http.ResponseWriter, r *http.Request, id string) {
		var to spec.Size
		err := decode(r, &to)
		restarted := false
		if err == nil {
			restarted, err = a.Resize(r.Context(), id, to)
		}
		reply(w, map[string]bool{"restarted": restarted}, err)
	})
	each("POST /v1/servers/{id}/update", func(w http.ResponseWriter, r *http.Request, id string) {
		var in struct{ File string }
		err := decode(r, &in)
		if err == nil {
			err = a.Update(r.Context(), id, in.File)
		}
		reply(w, ok, err)
	})
	each("POST /v1/servers/{id}/rollback", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Rollback(r.Context(), id))
	})
	each("POST /v1/servers/{id}/bundle", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Bundle(r.Context(), id))
	})
	send := func(w http.ResponseWriter, r *http.Request, f *os.File, at time.Time, err error) {
		if err != nil {
			reply(w, nil, err)
			return
		}
		defer f.Close()
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, at.UnixNano()))
		http.ServeContent(w, r, "server.zip", at, &file{f, r.Context()})
	}
	each("GET /v1/servers/{id}/bundle", func(w http.ResponseWriter, r *http.Request, id string) {
		f, at, err := a.OpenBundle(id)
		send(w, r, f, at, err)
	})
	each("POST /v1/servers/{id}/backup", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.Backup(r.Context(), id))
	})
	each("GET /v1/servers/{id}/backup/{at}", func(w http.ResponseWriter, r *http.Request, id string) {
		n, _ := strconv.ParseInt(r.PathValue("at"), 10, 64)
		f, at, err := a.OpenBackup(id, n)
		send(w, r, f, at, err)
	})
	each("POST /v1/servers/{id}/restore", func(w http.ResponseWriter, r *http.Request, id string) {
		var in struct{ At int64 }
		err := decode(r, &in)
		if err == nil {
			err = a.Restore(r.Context(), id, in.At)
		}
		reply(w, ok, err)
	})
	each("GET /v1/servers/{id}/files", func(w http.ResponseWriter, r *http.Request, id string) {
		l, err := a.Files(id, r.FormValue("path"))
		reply(w, l, err)
	})
	each("PUT /v1/servers/{id}/files", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.PutFile(id, r.URL.Query().Get("path"), r.Body))
	})
	each("DELETE /v1/servers/{id}/files", func(w http.ResponseWriter, r *http.Request, id string) {
		reply(w, ok, a.RemoveFile(id, r.URL.Query().Get("path")))
	})
	each("GET /v1/servers/{id}/logs", func(w http.ResponseWriter, r *http.Request, id string) {
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		body, err := a.Logs(r.Context(), id, tail)
		if err != nil {
			reply(w, nil, err)
			return
		}
		defer body.Close()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rc := http.NewResponseController(w)
		rc.Flush() // 還沒有輸出時，也讓對方知道接上了
		buf := make([]byte, 32<<10)
		for {
			n, err := body.Read(buf)
			if n > 0 {
				if _, e := w.Write(buf[:n]); e != nil {
					return
				}
				rc.Flush()
			}
			if err != nil {
				return
			}
		}
	})
	return m
}

// file 在程式要結束時就停，不會等人家慢慢下載完；對方可以接著下載。
type file struct {
	*os.File
	ctx context.Context
}

func (f *file) Read(b []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	return f.File.Read(b)
}
