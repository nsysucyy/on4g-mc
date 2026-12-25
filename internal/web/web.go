// Package web 是 mc.onlte.com 的網頁和 API。這裡沒有任何特權，要動伺服器都得請 mcagent。
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/spec"
	"on4g-mc/internal/sso"
	"on4g-mc/internal/store"
)

//go:embed static
var static embed.FS

type Config struct {
	Origin  string          // https://mc.onlte.com
	Allow   []string        // 只收這些位址來的連線（路由器）
	Outbox  string          // 要寄的信放這裡，由另一支程式寄
	Recheck time.Duration   // 主控台開著時，多久重查一次身分（查到的結果最多已經放了 30 秒）
	Wait    time.Duration   // 查狀態最多等 mcagent 多久；開關機等三倍
	Done    <-chan struct{} // 關閉時代表網站要結束了，開著的主控台要放手
}

type SSO interface {
	Lookup(ctx context.Context, token string) sso.Who
}

type Web struct {
	cfg Config
	db  *store.Store
	api agentclient.API
	sso SSO
	mux *http.ServeMux

	mu     sync.Mutex
	undo   map[string]bool        // 建立失敗、還沒確定主機上清掉的伺服器
	last   map[string]spec.Status // 上次量到的狀態，給公開頁用
	lastAt time.Time
	tried  time.Time // 上次去問的時間，沒問到也算

	asking sync.Mutex // 一次只問一個
}

// DefaultQuota 是核准時預填的額度。
var DefaultQuota = store.Quota{MemMB: 8192, DiskGB: 10, CPU: 2}

const maxCPU = 8 // 管理員不看額度，但一台最多用這麼多核，不然會拖慢整台主機

func New(cfg Config, db *store.Store, api agentclient.API, who SSO) *Web {
	s := &Web{cfg: cfg, db: db, api: api, sso: who, mux: http.NewServeMux(), undo: map[string]bool{}}
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	tag := etag(files)
	serve, pages := http.FileServerFS(files), versioned(files, strings.Trim(tag, `"`))
	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Etag", tag)
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if b, ok := pages[name]; ok {
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
			return
		}
		serve.ServeHTTP(w, r)
	})
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	s.mux.HandleFunc("GET /api/me", s.me)
	s.mux.HandleFunc("POST /api/apply", s.user(s.apply))
	s.mux.HandleFunc("GET /api/servers", s.user(s.list))
	s.mux.HandleFunc("POST /api/servers", s.user(s.create))
	s.mux.HandleFunc("GET /api/servers/{id}", s.server(false, s.show))
	for _, act := range []string{"start", "stop", "restart"} {
		s.mux.HandleFunc("POST /api/servers/{id}/"+act, s.server(true, s.power(act)))
	}
	s.mux.HandleFunc("POST /api/servers/{id}/delete", s.server(true, s.remove))
	s.mux.HandleFunc("POST /api/trash/{id}/undelete", s.user(s.undelete))
	s.mux.HandleFunc("POST /api/servers/{id}/command", s.server(true, s.command))
	s.mux.HandleFunc("POST /api/servers/{id}/access", s.server(true, s.access))
	s.mux.HandleFunc("POST /api/servers/{id}/size", s.server(true, s.resize))
	s.mux.HandleFunc("GET /api/servers/{id}/play", s.server(false, s.play))
	s.mux.HandleFunc("POST /api/servers/{id}/play", s.server(true, s.setPlay))
	s.mux.HandleFunc("POST /api/servers/{id}/tasks", s.server(true, s.setTasks))
	s.mux.HandleFunc("GET /api/status/{name}", s.status)
	s.mux.HandleFunc("POST /api/servers/{id}/public", s.server(true, s.setPublic))
	s.mux.HandleFunc("POST /api/servers/{id}/alert", s.server(true, s.setAlert))
	s.mux.HandleFunc("POST /api/servers/{id}/bundle", s.server(true, s.bundle))
	s.mux.HandleFunc("GET /api/servers/{id}/bundle", s.server(false, s.download))
	s.mux.HandleFunc("POST /api/servers/{id}/backup", s.server(true, s.backup))
	s.mux.HandleFunc("GET /api/servers/{id}/backup/{at}", s.server(false, s.download))
	s.mux.HandleFunc("POST /api/servers/{id}/restore", s.server(true, s.restore))
	s.mux.HandleFunc("POST /api/servers/{id}/update", s.server(true, s.update))
	s.mux.HandleFunc("POST /api/servers/{id}/rollback", s.server(true, s.rollback))
	s.mux.HandleFunc("GET /api/servers/{id}/console", s.server(true, s.console))
	// 資料夾只有管理員能動，伺服器主人自己也不行
	s.mux.HandleFunc("GET /api/admin/files/{id}", s.admin(s.files))
	s.mux.HandleFunc("POST /api/admin/files/{id}", s.admin(s.putFile))
	s.mux.HandleFunc("POST /api/admin/files/{id}/delete", s.admin(s.removeFile))
	s.mux.HandleFunc("GET /api/admin/overview", s.admin(s.overview))
	s.mux.HandleFunc("POST /api/admin/auto", s.admin(s.setAuto))
	s.mux.HandleFunc("POST /api/admin/users/{user}/{action}", s.admin(s.decide))
	return s
}

// etag 是全部靜態檔的雜湊：改版就變，沒改版瀏覽器不用重新下載。
func etag(files fs.FS) string {
	h := sha256.New()
	fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(files, p)
			h.Write(b)
		}
		return nil
	})
	return fmt.Sprintf(`"%x"`, h.Sum(nil)[:8])
}

var assetRef = regexp.MustCompile(`((?:src="|href="|url\(|from ')(?:\./)?[a-z]+\.(?:js|css|svg|woff2))(["')])`)

// versioned 把 html、css、js 裡引用的檔案都加上 ?v=版本。
// Cloudflare 會叫瀏覽器把這些檔案留 4 小時，網址變了才會馬上換新。
func versioned(files fs.FS, tag string) map[string][]byte {
	out := map[string][]byte{}
	for _, name := range []string{"index.html", "style.css", "app.js"} {
		b, err := fs.ReadFile(files, name)
		if err != nil {
			panic(err)
		}
		out[name] = assetRef.ReplaceAll(b, []byte("${1}?v="+tag+"${2}"))
	}
	return out
}

func (s *Web) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' https://api.modrinth.com https://api.cfwidget.com; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-cache")
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !slices.Contains(s.cfg.Allow, host) { // 看連線位址，標頭可以造假
		s.say(w, http.StatusForbidden, "不允許的來源")
		return
	}
	if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("Origin") != s.cfg.Origin {
		s.say(w, http.StatusForbidden, "請從 "+s.cfg.Origin+" 操作")
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Web) json(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Web) say(w http.ResponseWriter, code int, msg string) {
	s.json(w, code, map[string]string{"error": msg})
}

// message 決定錯誤要用什麼狀態碼、給使用者看什麼。不認得的只寫進紀錄。
func message(err error) (int, string) {
	for _, k := range []struct {
		err  error
		code int
	}{
		{store.ErrQuota, 409}, {store.ErrNameTaken, 409}, {store.ErrState, 409},
		{store.ErrSuspended, 403}, {store.ErrNotFound, 404},
		{agentclient.ErrFull, 409}, {agentclient.ErrBusy, 409},
		{agentclient.ErrNotFound, 404}, {agentclient.ErrDown, 503},
	} {
		if errors.Is(err, k.err) {
			return k.code, k.err.Error()
		}
	}
	var ue spec.UserError
	if errors.As(err, &ue) {
		return 400, ue.Error()
	}
	log.Print(err)
	return 500, "出了點問題，請稍後再試"
}

func (s *Web) fail(w http.ResponseWriter, err error) {
	code, msg := message(err)
	s.say(w, code, msg)
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return spec.Say("格式不正確")
	}
	return nil
}

func (s *Web) audit(actor, action, target, detail string) {
	if err := s.db.Audit(actor, action, target, detail); err != nil {
		log.Printf("寫操作紀錄失敗：%v", err)
	}
}

// ---- 身分

type me struct {
	store.User
	Admin bool
}

// who 查出目前的使用者；沒登入時 ok 是 false。
func (s *Web) who(r *http.Request) (m me, ok bool, err error) {
	c, err := r.Cookie("on4g_sso")
	if err != nil {
		return me{}, false, nil
	}
	w := s.sso.Lookup(r.Context(), c.Value)
	if w.Username == "" {
		return me{}, false, nil
	}
	u, err := s.db.Touch(w.Username, w.Name, w.Email)
	return me{u, w.Admin}, err == nil, err
}

type userHandler func(w http.ResponseWriter, r *http.Request, m me)
type serverHandler func(w http.ResponseWriter, r *http.Request, m me, sv spec.Server)

func (s *Web) user(f userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m, ok, err := s.who(r)
		if err != nil {
			s.fail(w, err)
		} else if !ok {
			s.say(w, http.StatusUnauthorized, "請先登入")
		} else {
			f(w, r, m)
		}
	}
}

func (s *Web) admin(f userHandler) http.HandlerFunc {
	return s.user(func(w http.ResponseWriter, r *http.Request, m me) {
		if !m.Admin {
			s.say(w, http.StatusForbidden, "只有管理員可以看")
			return
		}
		f(w, r, m)
	})
}

// may 查出這台伺服器，並確認這個人能看；act 表示要操作它。
// 別人的伺服器一律說找不到，不讓人猜有哪些。
func (s *Web) may(m me, id string, act bool) (spec.Server, error) {
	if !spec.ValidID(id) {
		return spec.Server{}, store.ErrNotFound
	}
	sv, err := s.db.Server(id)
	if err != nil {
		return sv, err
	}
	if m.Admin {
		return sv, nil
	}
	if sv.Owner != m.Username {
		return sv, store.ErrNotFound
	}
	if act && m.Status == "suspended" {
		return sv, store.ErrSuspended
	}
	return sv, nil
}

func (s *Web) server(act bool, f serverHandler) http.HandlerFunc {
	return s.user(func(w http.ResponseWriter, r *http.Request, m me) {
		sv, err := s.may(m, r.PathValue("id"), act)
		if err != nil {
			s.fail(w, err)
			return
		}
		f(w, r, m, sv)
	})
}

func (s *Web) loginURL() string {
	return "https://sso.onlte.com/?redirect=" + url.QueryEscape(s.cfg.Origin+"/")
}
