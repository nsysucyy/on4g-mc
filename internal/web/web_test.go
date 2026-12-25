package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/spec"
	"on4g-mc/internal/sso"
	"on4g-mc/internal/store"
)

const origin = "https://mc.onlte.com"

type fakeAPI struct {
	play  spec.Play // 最後建的那台開服時選的
	seed  string
	mu    sync.Mutex
	st    map[string]spec.Status
	calls []string
	fail  map[string]error // 動作 → 錯誤；"*" 是全部
	logs  func() io.ReadCloser
	bin   map[string]int64 // 垃圾桶：編號 → 留到什麼時候
	hang  bool             // 接了連線但不回應
}

func (f *fakeAPI) do(ctx context.Context, act, id string) error {
	if f.hang {
		<-ctx.Done()
		return errors.Join(agentclient.ErrDown, ctx.Err())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(act+" "+id))
	return errors.Join(f.fail[act], f.fail["*"])
}
func (f *fakeAPI) set(id, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.st[id] = spec.Status{ID: id, State: state, LastLines: []string{}}
}
func (f *fakeAPI) seen() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.calls) }

func (f *fakeAPI) Create(ctx context.Context, sv spec.Server) error {
	err := f.do(ctx, "create", sv.ID)
	if err == nil {
		f.set(sv.ID, "stopped")
		f.mu.Lock()
		f.play, f.seed = sv.Play, sv.Seed
		f.mu.Unlock()
	}
	return err
}
func (f *fakeAPI) Start(ctx context.Context, id string) error {
	err := f.do(ctx, "start", id)
	if err == nil {
		f.set(id, "installing")
	}
	return err
}
func (f *fakeAPI) Stop(ctx context.Context, id string) error    { return f.do(ctx, "stop", id) }
func (f *fakeAPI) Restart(ctx context.Context, id string) error { return f.do(ctx, "restart", id) }
func (f *fakeAPI) Delete(ctx context.Context, id string) error  { return f.do(ctx, "delete", id) }
func (f *fakeAPI) Trash(ctx context.Context) (map[string]int64, error) {
	return f.bin, f.do(ctx, "trash", "")
}
func (f *fakeAPI) Undelete(ctx context.Context, id, name string) error {
	err := f.do(ctx, "undelete "+name, id)
	if err == nil {
		f.set(id, "stopped")
	}
	return err
}
func (f *fakeAPI) List(ctx context.Context) (map[string]spec.Status, error) {
	if err := f.do(ctx, "list", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[string]spec.Status{}
	for k, v := range f.st {
		m[k] = v
	}
	return m, nil
}
func (f *fakeAPI) Host(ctx context.Context) (spec.Host, error) {
	return spec.Host{PoolMB: 12288, UsedMB: 4096, DiskFreeGB: 90}, f.do(ctx, "host", "")
}
func (f *fakeAPI) Files(ctx context.Context, id, path string) ([]spec.File, error) {
	return []spec.File{{Name: "a.jar", Size: 3}}, f.do(ctx, "files "+path, id)
}
func (f *fakeAPI) PutFile(ctx context.Context, id, path string, in io.Reader) error {
	b, err := io.ReadAll(in)
	return errors.Join(err, f.do(ctx, "put "+path+" "+string(b), id))
}
func (f *fakeAPI) RemoveFile(ctx context.Context, id, path string) error {
	return f.do(ctx, "unfile "+path, id)
}
func (f *fakeAPI) Bundle(ctx context.Context, id string) error { return f.do(ctx, "bundle", id) }
func (f *fakeAPI) Backup(ctx context.Context, id string) error { return f.do(ctx, "backup", id) }
func (f *fakeAPI) Restore(ctx context.Context, id string, at int64) error {
	return f.do(ctx, fmt.Sprint("restore ", at), id)
}
func (f *fakeAPI) Download(ctx context.Context, id string, at int64, method string, h http.Header) (*http.Response, error) {
	if err := f.do(ctx, fmt.Sprint("download ", at), id); err != nil {
		return nil, err
	}
	r := httptest.NewRequest(method, "/", nil)
	r.Header = h
	w := httptest.NewRecorder()
	w.Header().Set("X-Agent", "內部")
	http.ServeContent(w, r, "x.zip", time.Unix(1000, 0), strings.NewReader("0123456789"))
	return w.Result(), nil
}
func (f *fakeAPI) Logs(ctx context.Context, id string, _ int) (io.ReadCloser, error) {
	if err := f.do(ctx, "logs", id); err != nil {
		return nil, err
	}
	return f.logs(), nil
}
func (f *fakeAPI) Command(ctx context.Context, id, line string) (string, error) {
	return "好 " + line, f.do(ctx, "command", id)
}

func (f *fakeAPI) SetAccess(ctx context.Context, id string, _ spec.Access) (bool, error) {
	return true, f.do(ctx, "access", id)
}

func (f *fakeAPI) Update(ctx context.Context, id, file string) error {
	return f.do(ctx, "update "+file, id)
}
func (f *fakeAPI) Rollback(ctx context.Context, id string) error { return f.do(ctx, "rollback", id) }

func (f *fakeAPI) Resize(ctx context.Context, id string, to spec.Size) (bool, error) {
	return f.st[id].State == "running", f.do(ctx, fmt.Sprintf("resize %d %g", to.MemMB, to.CPU), id)
}

func (f *fakeAPI) Play(ctx context.Context, id string) (spec.PlayNow, error) {
	on := true
	f.mu.Lock()
	p, seed := f.play, f.seed
	f.mu.Unlock()
	return spec.PlayNow{Play: spec.Play{Difficulty: "easy", Mode: "survival", PVP: &on, Max: 20}.With(p), Seed: seed}, f.do(ctx, "play", id)
}

func (f *fakeAPI) SetPlay(ctx context.Context, id string, to spec.Play) (bool, bool, error) {
	b, _ := json.Marshal(to)
	return to.Max == 0, to.Max != 0, f.do(ctx, "setplay "+string(b), id)
}

func (f *fakeAPI) SetTasks(ctx context.Context, id string, l []spec.Task) error {
	b, _ := json.Marshal(l)
	return f.do(ctx, "tasks "+string(b), id)
}

type fakeSSO map[string]sso.Who

func (f fakeSSO) Lookup(_ context.Context, tok string) sso.Who { return f[tok] }

type site struct {
	t      *testing.T
	h      *Web
	api    *fakeAPI
	db     *store.Store
	outbox string
	done   chan struct{}
}

func setup(t *testing.T) *site {
	db, err := store.Open(filepath.Join(t.TempDir(), "x.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.SetAuto(store.Auto{Quota: DefaultQuota}); err != nil { // 沒特別說的測試都要先申請
		t.Fatal(err)
	}
	s := &site{t: t, db: db, outbox: t.TempDir(), done: make(chan struct{}), api: &fakeAPI{st: map[string]spec.Status{}, fail: map[string]error{}}}
	s.h = New(Config{Origin: origin, Allow: []string{"192.168.8.1"}, Outbox: s.outbox, Recheck: 20 * time.Millisecond, Wait: 50 * time.Millisecond, Done: s.done},
		db, s.api, fakeSSO{
			"amy":  {Username: "amy", Name: "Amy", Email: "amy@onlte.com"},
			"bob":  {Username: "bob", Name: "Bob", Email: "bob@onlte.com\nBcc: x@evil.example"},
			"boss": {Username: "boss", Name: "站長", Email: "boss@onlte.com", Admin: true},
		})
	return s
}

func (s *site) req(who, method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "192.168.8.1:5555"
	if method != "GET" {
		r.Header.Set("Origin", origin)
	}
	if who != "" {
		r.AddCookie(&http.Cookie{Name: "on4g_sso", Value: who})
	}
	return r
}

func (s *site) send(r *http.Request) (int, map[string]any) {
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	m := map[string]any{}
	json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func (s *site) call(who, method, path, body string) (int, map[string]any) {
	return s.send(s.req(who, method, path, body))
}

func (s *site) ok(who, method, path, body string) map[string]any {
	s.t.Helper()
	c, m := s.call(who, method, path, body)
	if c >= 300 {
		s.t.Fatalf("%s %s: %d %v", method, path, c, m)
	}
	return m
}

// 申請時要的資源，接在 JSON 後半
const ask = `"ask":{"mem_mb":4096,"disk_gb":10,"cpu":2}}`
const quota = `{"quota":{"mem_mb":8192,"disk_gb":30,"cpu":4}}`

func (s *site) approve(who string) {
	s.t.Helper()
	s.ok(who, "POST", "/api/apply", `{"want":"Create","people":3,`+ask)
	s.ok("boss", "POST", "/api/admin/users/"+who+"/approve", quota)
}

func body(name string) string {
	return `{"name":"` + name + `","kind":"vanilla","version":"1.20.1","pack":"","mem_mb":4096,"disk_gb":10,"cpu":2,"players":["Amy_1"],"eula":true}`
}

func (s *site) create(who, name string) string {
	s.t.Helper()
	return s.ok(who, "POST", "/api/servers", body(name))["id"].(string)
}

func TestMe(t *testing.T) {
	s := setup(t)
	if m := s.ok("", "GET", "/api/me", ""); m["username"] != "" || m["login_url"] != "https://sso.onlte.com/?redirect=https%3A%2F%2Fmc.onlte.com%2F" {
		t.Errorf("%v", m)
	}
	if m := s.ok("amy", "GET", "/api/me", ""); m["username"] != "amy" || m["status"] != "none" || m["admin"] != false {
		t.Errorf("%v", m)
	}
	m := s.ok("boss", "GET", "/api/me", "")
	if m["admin"] != true || m["status"] == "pending" {
		t.Errorf("管理員不用申請：%v", m)
	}
}

func TestApply(t *testing.T) {
	s := setup(t)
	for _, bad := range []string{`{"want":" ","people":3}`, `{"want":"x","people":0}`, `{"want":"x","people":51}`,
		`{"want":"` + strings.Repeat("字", 501) + `","people":1,` + ask, `{"want":"x","people":1}`, `{"want":"x","people":1,"ask":{"mem_mb":4096,"disk_gb":99999,"cpu":2}}`, `{"want":"x","people":0,` + ask, `x`} {
		if c, _ := s.call("amy", "POST", "/api/apply", bad); c != 400 {
			t.Errorf("%.40s: %d", bad, c)
		}
	}
	if c, _ := s.call("", "POST", "/api/apply", `{"want":"x","people":1,`+ask); c != 401 {
		t.Error(c)
	}
	s.ok("amy", "POST", "/api/apply", `{"want":"`+strings.Repeat("字", 500)+`","people":50,`+ask)
	if c, m := s.call("amy", "POST", "/api/apply", `{"want":"x","people":1,`+ask); c != 409 {
		t.Error(c, m)
	}
	if c, m := s.call("boss", "POST", "/api/admin/users/amy/deny", `{"reason":""}`); c != 400 || !strings.Contains(m["error"].(string), "原因") {
		t.Error(c, m)
	}
	s.ok("boss", "POST", "/api/admin/users/amy/deny", `{"reason":"太多人"}`)
	if m := s.ok("amy", "GET", "/api/me", ""); m["status"] != "denied" || m["reason"] != "太多人" {
		t.Error(m)
	}
}

func TestCreate(t *testing.T) {
	s := setup(t)
	if c, _ := s.call("amy", "POST", "/api/servers", body("one")); c != 409 {
		t.Error("沒核准：", c)
	}
	s.approve("amy")
	id := s.create("amy", "one")
	if !spec.ValidID(id) || !slices.Contains(s.api.seen(), "start "+id) {
		t.Error("建好要自動開機：", id, s.api.seen())
	}
	m := s.ok("amy", "GET", "/api/servers/"+id, "")
	if m["address"] != "one.mc.onlte.com" || m["state"] != "installing" || m["owner"] != "amy" {
		t.Errorf("%v", m)
	}
	if c, _ := s.call("amy", "POST", "/api/servers", body("one")); c != 409 {
		t.Error("同名：", c)
	}
	if c, m := s.call("amy", "POST", "/api/servers", body("X")); c != 400 || !strings.Contains(m["error"].(string), "名字") {
		t.Error(c, m)
	}
	if c, _ := s.call("amy", "POST", "/api/servers", strings.Replace(body("two"), "{", `{"owner":"bob","id":"ffffffffffff",`, 1)); c != 400 {
		t.Error("不能自己指定擁有者或編號：", c)
	}
	if f := s.ok("amy", "GET", "/api/servers", "")["free_mb"]; f != 8192.0 {
		t.Error("新增頁要知道主機還剩多少：", f)
	}
	if u := s.ok("amy", "GET", "/api/me", "")["used"].(map[string]any); u["mem_mb"] != 4096.0 {
		t.Error(u)
	}
}

func TestCreatePlay(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	with := func(name, play string) string { return strings.Replace(body(name), "{", `{"play":`+play+`,`, 1) }
	id := s.ok("amy", "POST", "/api/servers", with("one", `{"difficulty":"hard","mode":"creative"}`))["id"].(string)
	if m := s.ok("amy", "GET", "/api/servers/"+id+"/play", ""); m["difficulty"] != "hard" || m["mode"] != "creative" || m["max"] != 20.0 {
		t.Error("開服時選的要送到主機：", m)
	}
	for _, in := range []string{`{"difficulty":"insane"}`, `{"mode":"spectator"}`, `{"difficulty":"hard\nop x"}`, `{"seed":"1"}`} {
		if c, _ := s.call("amy", "POST", "/api/servers", with("two", in)); c != 400 {
			t.Error(in, c)
		}
	}
	if n := len(s.ok("amy", "GET", "/api/servers", "")["servers"].([]any)); n != 1 {
		t.Error("不合的不能留下東西：", n)
	}
}

func TestCreateSeed(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	with := func(name, seed string) string { return strings.Replace(body(name), "{", `{"seed":`+seed+`,`, 1) }
	id := s.ok("amy", "POST", "/api/servers", with("one", `" Glacier "`))["id"].(string)
	if m := s.ok("amy", "GET", "/api/servers/"+id+"/play", ""); m["seed"] != "1772835215" {
		t.Error("要換成數字再送到主機：", m)
	}
	if c, m := s.call("amy", "POST", "/api/servers", with("two", `"`+strings.Repeat("字", 101)+`"`)); c != 400 || !strings.Contains(m["error"].(string), "種子") {
		t.Error(c, m)
	}
	if c, _ := s.call("amy", "POST", "/api/servers/"+id+"/play", `{"seed":"1"}`); c != 400 {
		t.Error("開好以後不能改：", c)
	}
}

func TestCreateWhenFull(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.api.fail["start"] = agentclient.ErrFull
	c, m := s.call("amy", "POST", "/api/servers", body("one"))
	if c != 201 || !strings.Contains(m["notice"].(string), "主機滿了") {
		t.Error("建好但先不開，要提醒：", c, m)
	}
}

func TestCreateRollback(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.api.fail["create"] = errors.New("docker 10.231.0.1 壞了")
	c, m := s.call("amy", "POST", "/api/servers", body("one"))
	if c != 500 || strings.Contains(m["error"].(string), "10.231") {
		t.Error("內部錯誤不能外露：", c, m)
	}
	if l, _ := s.db.Servers(""); len(l) != 0 {
		t.Error(l)
	}
	delete(s.api.fail, "create")
	s.create("amy", "one")
}

func TestEULA(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	for _, v := range []string{`"eula":false`, `"eula":null`} {
		if c, m := s.call("amy", "POST", "/api/servers", strings.Replace(body("one"), `"eula":true`, v, 1)); c != 400 || !strings.Contains(m["error"].(string), "EULA") {
			t.Error(c, m)
		}
	}
}

var perServer = []struct{ method, path, body string }{
	{"GET", "", ""}, {"POST", "/start", ""}, {"POST", "/stop", ""}, {"POST", "/restart", ""},
	{"POST", "/delete", `{"name":"one"}`}, {"GET", "/console", ""}, {"POST", "/command", `{"line":"list"}`},
}

func TestOwnership(t *testing.T) {
	s := setup(t)
	s.api.logs = func() io.ReadCloser { return io.NopCloser(strings.NewReader("")) }
	s.approve("amy")
	s.approve("bob")
	id := s.create("amy", "one")
	n := len(s.api.seen())
	for _, p := range perServer {
		if c, _ := s.call("bob", p.method, "/api/servers/"+id+p.path, p.body); c != 404 {
			t.Errorf("別人 %s：%d", p.path, c)
		}
		if c, _ := s.call("", p.method, "/api/servers/"+id+p.path, p.body); c != 401 {
			t.Errorf("沒登入 %s：%d", p.path, c)
		}
	}
	if len(s.api.seen()) != n {
		t.Error("被擋的請求不該碰到主機：", s.api.seen()[n:])
	}
	if l := s.ok("bob", "GET", "/api/servers", "")["servers"].([]any); len(l) != 0 {
		t.Error(l)
	}
	for _, p := range perServer {
		if p.path == "/delete" {
			continue
		}
		if c, m := s.call("boss", p.method, "/api/servers/"+id+p.path, p.body); c != 200 {
			t.Errorf("管理員 %s：%d %v", p.path, c, m)
		}
		if c, m := s.call("amy", p.method, "/api/servers/"+id+p.path, p.body); c != 200 {
			t.Errorf("本人 %s：%d %v", p.path, c, m)
		}
	}
}

func TestDelete(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	if c, _ := s.call("amy", "POST", "/api/servers/"+id+"/delete", `{"name":"two"}`); c != 400 {
		t.Error("名字要打對：", c)
	}
	s.api.fail["delete"] = agentclient.ErrBusy
	if c, _ := s.call("amy", "POST", "/api/servers/"+id+"/delete", `{"name":"one"}`); c != 409 {
		t.Error(c)
	}
	if _, err := s.db.Server(id); err != nil {
		t.Error("主機沒刪成，名單就要留著")
	}
	s.api.fail["delete"] = agentclient.ErrNotFound // 主機上早就沒了
	s.ok("amy", "POST", "/api/servers/"+id+"/delete", `{"name":"one"}`)
	if c, _ := s.call("amy", "GET", "/api/servers/"+id, ""); c != 404 {
		t.Error(c)
	}
}

func (s *site) trash(who string) (out []string) {
	s.t.Helper()
	for _, x := range s.ok(who, "GET", "/api/servers", "")["trash"].([]any) {
		m := x.(map[string]any)
		out = append(out, fmt.Sprint(m["name"], " ", m["until"]))
	}
	return
}

func TestUndelete(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id, gone := s.create("amy", "one"), s.create("amy", "old")
	for x, name := range map[string]string{id: "one", gone: "old"} {
		s.ok("amy", "POST", "/api/servers/"+x+"/delete", `{"name":"`+name+`"}`)
	}
	s.api.st = map[string]spec.Status{}
	s.api.bin = map[string]int64{id: 7000, "ffffffffffff": 1} // old 已經滿 7 天清掉了
	if l := s.trash("amy"); !slices.Equal(l, []string{"one 7000"}) {
		t.Error(l)
	}
	if l := s.trash("bob"); len(l) != 0 {
		t.Error("看到別人的：", l)
	}
	if l := s.ok("boss", "GET", "/api/admin/overview", "")["trash"].([]any); len(l) != 1 || l[0].(map[string]any)["owner"] != "amy" {
		t.Error(l)
	}
	path := "/api/trash/" + id + "/undelete"
	for who, want := range map[string]int{"bob": 404, "": 401} {
		if c, _ := s.call(who, "POST", path, `{"name":"one"}`); c != want {
			t.Errorf("%q：%d", who, c)
		}
	}
	if c, _ := s.call("amy", "POST", path, `{"name":"../x"}`); c != 400 {
		t.Error(c)
	}
	if c, m := s.call("amy", "POST", "/api/trash/"+gone+"/undelete", `{"name":"old"}`); c != 404 || !strings.Contains(m["error"].(string), "清掉") {
		t.Error(c, m)
	}
	s.create("bob", "one")
	if c, m := s.call("amy", "POST", path, `{"name":"one"}`); c != 409 {
		t.Error("名字被拿走了：", c, m)
	}
	if m := s.ok("amy", "POST", path, `{"name":"one-b"}`); m["id"] != id {
		t.Error(m)
	}
	if !slices.Contains(s.api.seen(), "undelete one-b "+id) {
		t.Error(s.api.seen())
	}
	if m := s.ok("amy", "GET", "/api/servers/"+id, ""); m["name"] != "one-b" || m["state"] != "stopped" {
		t.Error(m)
	}
	if l := s.trash("amy"); len(l) != 0 {
		t.Error("還原好了就不在垃圾桶：", l)
	}
	if c, _ := s.call("amy", "POST", path, `{"name":"one-b"}`); c != 404 {
		t.Error("還原兩次：", c)
	}
}

// 主機沒還原成功，名單和額度要退回去，之後還能再試。
func TestUndeleteFails(t *testing.T) {
	for _, down := range []bool{false, true} {
		s := setup(t)
		s.approve("amy")
		id := s.create("amy", "one")
		s.ok("amy", "POST", "/api/servers/"+id+"/delete", `{"name":"one"}`)
		s.api.bin = map[string]int64{id: 7000}
		s.api.fail["undelete one"], s.api.fail["delete"] = spec.Say("主機硬碟空間不夠了"), agentclient.ErrNotFound
		want := 400
		if down { // 回應沒收到：主機可能已經還原了，也可能沒有
			s.api.fail["undelete one"], s.api.fail["delete"], want = agentclient.ErrDown, agentclient.ErrDown, 503
		}
		if c, m := s.call("amy", "POST", "/api/trash/"+id+"/undelete", `{"name":"one"}`); c != want {
			t.Error(c, m)
		}
		s.api.fail = map[string]error{}
		s.h.Enforce(context.Background())
		if l, _ := s.db.Servers(""); len(l) != 0 {
			t.Error("要退回垃圾桶：", l)
		}
		if l := s.trash("amy"); len(l) != 1 {
			t.Error(l)
		}
		s.ok("amy", "POST", "/api/trash/"+id+"/undelete", `{"name":"one"}`)
	}
}

// 問不到垃圾桶時，伺服器清單照樣要看得到。
func TestTrashDown(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.create("amy", "one")
	s.api.fail["trash"] = agentclient.ErrDown
	if m := s.ok("amy", "GET", "/api/servers", ""); len(m["servers"].([]any)) != 1 || len(m["trash"].([]any)) != 0 {
		t.Error(m)
	}
}

func TestAdminOnly(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	paths := []struct{ m, p string }{{"GET", "/api/admin/overview"}}
	for _, a := range []string{"approve", "deny", "suspend", "resume", "quota"} {
		paths = append(paths, struct{ m, p string }{"POST", "/api/admin/users/amy/" + a})
	}
	for _, p := range paths {
		if c, _ := s.call("amy", p.m, p.p, "{}"); c != 403 {
			t.Errorf("%s 一般使用者 %d", p.p, c)
		}
		if c, _ := s.call("", p.m, p.p, "{}"); c != 401 {
			t.Errorf("%s 沒登入 %d", p.p, c)
		}
	}
	id := s.create("amy", "one")
	m := s.ok("boss", "GET", "/api/admin/overview", "")
	if len(m["servers"].([]any)) != 1 || len(m["users"].([]any)) != 2 || m["host"].(map[string]any)["pool_mb"] != 12288.0 {
		t.Errorf("%v", m)
	}
	if id == "" || len(m["audit"].([]any)) == 0 {
		t.Error(m["audit"])
	}
	if c, _ := s.call("boss", "POST", "/api/admin/users/amy/promote", "{}"); c != 404 && c != 400 {
		t.Error(c)
	}
	if c, _ := s.call("boss", "POST", "/api/admin/users/nobody/suspend", `{"reason":"x"}`); c != 404 {
		t.Error(c)
	}
}

func TestOrigin(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	paths := []string{"/api/apply", "/api/servers", "/api/admin/users/amy/suspend"}
	for _, p := range perServer {
		if p.method == "POST" {
			paths = append(paths, "/api/servers/"+id+p.path)
		}
	}
	for _, p := range paths {
		for _, o := range []string{"", "null", "https://evil.example", "https://mc.onlte.com.evil.example", "http://mc.onlte.com", "https://chat.onlte.com"} {
			r := s.req("boss", "POST", p, `{"reason":"x"}`)
			r.Header.Del("Origin")
			if o != "" {
				r.Header.Set("Origin", o)
			}
			if c, _ := s.send(r); c != 403 {
				t.Errorf("%s Origin=%q: %d", p, o, c)
			}
		}
	}
}

func TestOnlyRouter(t *testing.T) {
	s := setup(t)
	for _, p := range []string{"/", "/api/me", "/healthz"} {
		r := s.req("boss", "GET", p, "")
		r.RemoteAddr = "10.231.0.10:4000" // 遊戲容器
		r.Header.Set("X-Forwarded-For", "192.168.8.1")
		if c, _ := s.send(r); c != 403 {
			t.Errorf("%s: %d", p, c)
		}
		if c, _ := s.call("", "GET", p, ""); c != 200 {
			t.Errorf("%s: %d", p, c)
		}
	}
}

func TestHeaders(t *testing.T) {
	s := setup(t)
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, s.req("", "GET", "/", ""))
	h := w.Header()
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
		!strings.Contains(csp, "connect-src 'self' https://api.modrinth.com https://api.cfwidget.com;") { // 查模組包的版本，從瀏覽器直接問
		t.Error(csp)
	}
	tag := h.Get("Etag")
	r := s.req("", "GET", "/", "")
	r.Header.Set("If-None-Match", tag)
	if c, _ := s.send(r); tag == "" || c != 304 {
		t.Error("沒改版就不要重新下載：", tag, c)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Error(h)
	}
}

func TestAgentDown(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	s.api.fail["*"] = agentclient.ErrDown
	m := s.ok("amy", "GET", "/api/servers", "")
	l := m["servers"].([]any)
	if m["notice"] != "暫時連不到主機" || len(l) != 1 || l[0].(map[string]any)["state"] != "unknown" {
		t.Errorf("%v", m)
	}
	if c, _ := s.call("amy", "POST", "/api/servers/"+id+"/start", ""); c != 503 {
		t.Error(c)
	}
	if m := s.ok("boss", "GET", "/api/admin/overview", ""); m["notice"] != "暫時連不到主機" {
		t.Error(m["notice"])
	}
}

func TestSuspend(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	a, b := s.create("amy", "one"), s.create("amy", "two")
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"違規"}`)
	for _, id := range []string{a, b} {
		if !slices.Contains(s.api.seen(), "stop "+id) {
			t.Error("沒關：", id)
		}
		for _, act := range []string{"start", "restart", "stop", "command", "delete"} {
			if c, _ := s.call("amy", "POST", "/api/servers/"+id+"/"+act, `{}`); c != 403 {
				t.Errorf("停權後 %s：%d", act, c)
			}
		}
	}
	if m := s.ok("amy", "GET", "/api/servers/"+a, ""); m["state"] != "suspended" {
		t.Error(m)
	}
	// 停權當下剛好在重開的（或開著但沒回應的），之後會補關
	n := len(s.api.seen())
	s.api.set(a, "error")
	s.api.set(b, "stopped")
	s.h.Enforce(context.Background())
	if got := s.api.seen()[n:]; !slices.Contains(got, "stop "+a) || slices.Contains(got, "stop "+b) {
		t.Error(got)
	}
	s.ok("boss", "POST", "/api/admin/users/amy/resume", `{}`)
	s.ok("amy", "POST", "/api/servers/"+a+"/start", "")
}

func (s *site) stream(who, id string) (*bufio.Reader, func()) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "192.168.8.1:1"
		s.h.ServeHTTP(w, r)
	}))
	r, _ := http.NewRequest("GET", srv.URL+"/api/servers/"+id+"/console", nil)
	r.AddCookie(&http.Cookie{Name: "on4g_sso", Value: who})
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		s.t.Fatal(ct)
	}
	return bufio.NewReader(resp.Body), func() { resp.Body.Close(); srv.Close() }
}

func TestConsole(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	s.api.logs = func() io.ReadCloser {
		return io.NopCloser(strings.NewReader("\x1b[31m紅字\x1b[0m\r\n<img src=x>\n"))
	}
	r, done := s.stream("amy", id)
	defer done()
	got, _ := io.ReadAll(r)
	if want := "data: \"紅字\"\n\ndata: \"\\u003cimg src=x\\u003e\"\n\nevent: end\ndata: 1\n\n"; string(got) != want {
		t.Errorf("%q", got)
	}
}

func TestConsoleCut(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	pr, pw := io.Pipe()
	s.api.logs = func() io.ReadCloser { return pr }
	r, done := s.stream("amy", id)
	defer done()
	go io.WriteString(pw, "hi\n")
	if l, _ := r.ReadString('\n'); l != "data: \"hi\"\n" {
		t.Fatalf("%q", l)
	}
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"x"}`)
	end := make(chan string)
	go func() { b, _ := io.ReadAll(r); end <- string(b) }()
	select {
	case rest := <-end:
		if strings.Contains(rest, "event: end") {
			t.Error("被切斷不該說成伺服器關機")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("停權後主控台沒斷")
	}
	if _, err := pw.Write([]byte("x")); err == nil {
		t.Error("跟主機的連線也要關")
	}
}

func TestCommand(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	if m := s.ok("amy", "POST", "/api/servers/"+id+"/command", `{"line":"list"}`); m["output"] != "好 list" {
		t.Error(m)
	}
}

func TestAudit(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	for _, act := range []string{"start", "stop", "restart"} {
		s.ok("amy", "POST", "/api/servers/"+id+"/"+act, "")
	}
	s.ok("amy", "POST", "/api/servers/"+id+"/command", `{"line":"op Bob"}`)
	s.ok("boss", "POST", "/api/servers/"+id+"/delete", `{"name":"one"}`)
	l, _ := s.db.AuditList(100)
	var got []string
	for _, a := range slices.Backward(l) {
		got = append(got, a.Actor+" "+a.Action+" "+a.Target)
	}
	want := []string{"amy apply amy", "boss approve amy", "amy create one", "amy start one", "amy stop one",
		"amy restart one", "amy command one", "boss delete one"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if l[1].Detail != "op Bob" {
		t.Error(l[1])
	}
}

func TestMail(t *testing.T) {
	s := setup(t)
	mails := func() (out []Mail) {
		fs, _ := filepath.Glob(s.outbox + "/*.json")
		for _, f := range fs {
			var m Mail
			b, _ := os.ReadFile(f)
			json.Unmarshal(b, &m)
			out = append(out, m)
			os.Remove(f)
		}
		return
	}
	one := func(when, to, has string) {
		t.Helper()
		l := mails()
		if len(l) != 1 || l[0].To != to || !strings.Contains(l[0].Subject+l[0].Body, has) {
			t.Errorf("%s：%+v", when, l)
		}
	}
	s.ok("amy", "POST", "/api/apply", `{"want":"想玩 Create","people":3,`+ask)
	one("申請", "admin@onlte.com", "想玩 Create")
	s.ok("boss", "POST", "/api/admin/users/amy/deny", `{"reason":"人太多"}`)
	one("退回", "amy@onlte.com", "人太多")
	s.ok("amy", "POST", "/api/apply", `{"want":"x","people":3,`+ask)
	mails()
	s.ok("boss", "POST", "/api/admin/users/amy/approve", quota)
	one("核准", "amy@onlte.com", origin)
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"違規"}`)
	one("停權", "amy@onlte.com", "違規")
	s.approve("bob")
	for _, m := range mails() {
		if m.To != "admin@onlte.com" {
			t.Errorf("信箱有換行就不能寄：%q", m.To)
		}
	}
}

// agent 卡住（接了但不回應）跟連不到要一樣處理，網頁不能跟著卡。
func TestAgentHangs(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	s.api.hang = true
	done := make(chan bool)
	go func() {
		defer close(done)
		for who, path := range map[string]string{"amy": "/api/servers", "boss": "/api/admin/overview"} {
			if c, m := s.call(who, "GET", path, ""); c != 200 || m["notice"] != "暫時連不到主機" {
				t.Errorf("%s：%d %v", path, c, m)
			}
		}
		if c, _ := s.call("amy", "POST", "/api/servers/"+id+"/start", ""); c != 503 {
			t.Error(c)
		}
		s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"x"}`)
		s.h.Enforce(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("網頁跟著卡住了")
	}
}

// 建立途中 agent 斷線：沒確定清掉之前名單要留著，之後自動補清。
func TestCreateAgentDies(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.api.fail["create"], s.api.fail["delete"] = agentclient.ErrDown, agentclient.ErrDown
	if c, _ := s.call("amy", "POST", "/api/servers", body("one")); c != 503 {
		t.Error(c)
	}
	if l, _ := s.db.Servers(""); len(l) != 1 {
		t.Fatal("主機上可能還有，不能當作沒有這台")
	}
	s.h.Enforce(context.Background())
	if l, _ := s.db.Servers(""); len(l) != 1 {
		t.Fatal("還是連不到，繼續留著")
	}
	s.api.fail = map[string]error{}
	s.h.Enforce(context.Background())
	if l, _ := s.db.Servers(""); len(l) != 0 {
		t.Error("連上後要補清")
	}
	s.create("amy", "one")
}

// 網站重啟時，開著的主控台要馬上放手，不能拖住重啟。
func TestConsoleShutdown(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	pr, pw := io.Pipe()
	defer pw.Close()
	s.api.logs = func() io.ReadCloser { return pr }
	r, stop := s.stream("amy", id)
	defer stop()
	close(s.done)
	end := make(chan bool)
	go func() { io.ReadAll(r); close(end) }()
	select {
	case <-end:
	case <-time.After(2 * time.Second):
		t.Fatal("沒斷")
	}
}

// 額度是管理員給別人的；管理員自己開幾台都行，只受主機大小限制。
func TestAdminHasNoQuota(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	for _, n := range []string{"one", "two", "three"} {
		s.create("boss", n)
	}
	s.create("amy", "amy-one")
	s.create("amy", "amy-two")
	if c, _ := s.call("amy", "POST", "/api/servers", body("amy-three")); c != 409 {
		t.Error("一般使用者還是照額度：", c)
	}
	if c, m := s.call("boss", "POST", "/api/servers", strings.Replace(body("huge"), `"cpu":2`, `"cpu":99`, 1)); c != 400 {
		t.Error("一台最多 8 核：", c, m)
	}
	m := s.ok("boss", "GET", "/api/servers", "")
	if m["pool_mb"] == nil || m["disk_free_gb"] == nil {
		t.Error("管理員的開服頁要知道主機多大：", m)
	}
	if m := s.ok("amy", "GET", "/api/servers", ""); m["pool_mb"] != nil {
		t.Error("一般使用者不用知道")
	}
}

// 只收模組包連結和原版。
func TestOnlyPackOrVanilla(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	for _, k := range []string{"forge", "neoforge", "fabric"} {
		if c, m := s.call("amy", "POST", "/api/servers", strings.Replace(body("one"), "vanilla", k, 1)); c != 400 || !strings.Contains(m["error"].(string), "連結") {
			t.Error(k, c, m)
		}
	}
	s.create("amy", "one")
}

// Cloudflare 會叫瀏覽器把 js、css 留 4 小時，所以網址要帶版本，改版才會馬上換新。
func TestAssetsHaveVersion(t *testing.T) {
	s := setup(t)
	get := func(path string) (string, http.Header) {
		w := httptest.NewRecorder()
		s.h.ServeHTTP(w, s.req("", "GET", path, ""))
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
		return w.Body.String(), w.Header()
	}
	html, h := get("/")
	v := "?v=" + strings.Trim(h.Get("Etag"), `"`)
	if h.Get("Cache-Control") != "no-cache" || !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Error(h)
	}
	ref := regexp.MustCompile(`(?:src="|href="|url\(|from ')(?:\./)?([a-z]+\.(?:js|css|svg|woff2))([^"')]*)`)
	js, h1 := get("/app.js" + v)
	css, h2 := get("/style.css" + v)
	if !strings.HasPrefix(h1.Get("Content-Type"), "text/javascript") || !strings.HasPrefix(h2.Get("Content-Type"), "text/css") {
		t.Error(h1, h2)
	}
	n := 0
	for _, m := range ref.FindAllStringSubmatch(html+js+css, -1) {
		n++
		if m[2] != v {
			t.Errorf("%s 沒有帶版本", m[0])
		}
		get("/" + m[1] + m[2])
	}
	if n != 8 {
		t.Errorf("應該有 8 個引用，找到 %d", n)
	}
}

// 管理員可以設：申請的資源在範圍內就直接通過。
func TestFree(t *testing.T) {
	s := setup(t)
	const auto = `{"on":true,"quota":{"mem_mb":6144,"disk_gb":20,"cpu":4}}`
	if c, _ := s.call("amy", "POST", "/api/admin/auto", auto); c != 403 {
		t.Error("只有管理員能設：", c)
	}
	if c, _ := s.call("boss", "POST", "/api/admin/auto", `{"on":true,"quota":{"mem_mb":0}}`); c != 400 {
		t.Error("要有合理的範圍：", c)
	}
	mem := func() float64 {
		t.Helper()
		return s.ok("amy", "GET", "/api/me", "")["quota"].(map[string]any)["mem_mb"].(float64)
	}
	if mem() != 0 {
		t.Error("關著就沒有免申請額度")
	}
	s.ok("boss", "POST", "/api/admin/auto", auto)
	if a := s.ok("boss", "GET", "/api/admin/overview", "")["auto"].(map[string]any); a["on"] != true || a["quota"].(map[string]any)["mem_mb"] != 6144.0 {
		t.Error("設定要記住：", a)
	}
	if mem() != 6144 {
		t.Error(mem())
	}
	id := s.create("amy", "one") // 沒申請也能開，也能操作
	s.ok("amy", "POST", "/api/servers/"+id+"/stop", "")
	if c, m := s.call("amy", "POST", "/api/servers", body("two")); c != 409 || !strings.Contains(m["error"].(string), "申請") {
		t.Error("超過要說可以申請：", c, m)
	}
	if c, _ := s.call("amy", "POST", "/api/apply", `{"want":"x","people":3,`+ask); c != 400 {
		t.Error("本來就有的不用申請：", c)
	}
	s.ok("amy", "POST", "/api/apply", `{"want":"x","people":3,`+strings.Replace(ask, "4096", "8192", 1))
	s.ok("amy", "POST", "/api/servers/"+id+"/start", "")
	s.ok("boss", "POST", "/api/admin/users/amy/approve", quota)
	s.create("amy", "two")
	s.ok("bob", "GET", "/api/me", "")
	s.ok("boss", "POST", "/api/admin/users/bob/suspend", `{"reason":"x"}`)
	if c, m := s.call("bob", "POST", "/api/servers", body("bobs")); c != 403 || !strings.Contains(m["error"].(string), "停權") {
		t.Error(c, m)
	}
}

func TestAccess(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	open := strings.Replace(body("one"), `"players":["Amy_1"]`, `"open":true,"players":[]`, 1)
	id := s.ok("amy", "POST", "/api/servers", open)["id"].(string)
	if m := s.ok("amy", "GET", "/api/servers/"+id, ""); m["open"] != true {
		t.Error(m)
	}
	path := "/api/servers/" + id + "/access"
	if c, _ := s.call("bob", "POST", path, `{"open":true,"players":[]}`); c != 404 {
		t.Error("別人不能改：", c)
	}
	if c, _ := s.call("amy", "POST", path, `{"open":false,"players":[]}`); c != 400 {
		t.Error("要名單就要有人：", c)
	}
	s.ok("amy", "POST", path, `{"open":false,"players":["Cat"]}`)
	if m := s.ok("amy", "GET", "/api/servers/"+id, ""); m["open"] != false || m["players"].([]any)[0] != "Cat" {
		t.Error(m)
	}
	s.api.fail["access"] = agentclient.ErrDown
	if c, _ := s.call("amy", "POST", path, `{"open":true,"players":[]}`); c != 503 {
		t.Error(c)
	}
	if m := s.ok("amy", "GET", "/api/servers/"+id, ""); m["open"] != false {
		t.Error("主機沒改成，名單也不能改")
	}
}

// 模組包的版本：看得到裝的是哪一版，主人可以更新和換回；別人不行。
func TestRelease(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id := s.create("amy", "one")
	path := "/api/servers/" + id
	s.api.mu.Lock()
	x := s.api.st[id]
	x.State, x.Release = "running", spec.Release{File: "version2", Was: "version1", WasAt: 5, Error: "更新失敗"}
	s.api.st[id] = x
	s.api.mu.Unlock()
	r, _ := s.ok("amy", "GET", path, "")["release"].(map[string]any)
	if r["file"] != "version2" || r["was"] != "version1" || r["was_at"] != 5.0 || r["error"] != "更新失敗" {
		t.Error(r)
	}
	s.ok("amy", "POST", path+"/update", `{"file":"version3"}`)
	s.ok("amy", "POST", path+"/rollback", "")
	for _, act := range []string{"/update", "/rollback"} {
		if c, _ := s.call("bob", "POST", path+act, `{"file":"version3"}`); c != 404 {
			t.Error("別人不能動：", act, c)
		}
	}
	s.api.fail["update version4"] = spec.Say("模組包的版本不正確")
	if c, m := s.call("amy", "POST", path+"/update", `{"file":"version4"}`); c != 400 || !strings.Contains(fmt.Sprint(m), "不正確") {
		t.Error(c, m)
	}
	if c, _ := s.call("amy", "POST", path+"/update", `x`); c != 400 {
		t.Error(c)
	}
	log := fmt.Sprint(s.ok("boss", "GET", "/api/admin/overview", "")["audit"])
	if !strings.Contains(log, "update") || !strings.Contains(log, "version3") || !strings.Contains(log, "rollback") || strings.Contains(log, "version4") {
		t.Error("成功的要留紀錄：", log)
	}
	// 公開的狀態頁：朋友要知道裝哪一版，但是不能有錯誤原因
	s.ok("amy", "POST", path+"/public", `{"public":true}`)
	pub := s.ok("", "GET", "/api/status/one", "")
	if pub["file"] != "version2" || strings.Contains(fmt.Sprint(pub), "失敗") || strings.Contains(fmt.Sprint(pub), "version1") {
		t.Error(pub)
	}
}

// 出錯時寄信給主人：真的停住了才寄，同一次只寄一封。
func TestAlert(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	path := "/api/servers/" + id
	for _, f := range s.mails() {
		os.Remove(f)
	}
	start := time.Now()
	sent := 0
	at := func(min float64, state string, want int, why string) {
		t.Helper()
		s.api.mu.Lock()
		x := s.api.st[id]
		x.State, x.Reason, x.LastLines = state, "", nil
		if state == "error" {
			x.Reason, x.LastLines = "啟動失敗，看下面最後幾行", []string{"Amy_1 left the game"}
		}
		s.api.st[id] = x
		s.api.mu.Unlock()
		s.h.Sample(context.Background(), start.Add(time.Duration(min*float64(time.Minute))))
		sent += want
		if n := len(s.mails()); n != sent {
			t.Fatalf("%s：%g 分時 %s，有 %d 封，應該 %d 封", why, min, state, n, sent)
		}
	}
	at(0, "installing", 0, "正在裝")
	at(1, "error", 0, "剛出錯，可能馬上就好")
	at(1.5, "starting", 0, "自己重試")
	at(2, "error", 0, "重新算起")
	at(2.5, "error", 0, "還不到一分鐘")
	at(3, "error", 1, "真的停住了")
	b, err := os.ReadFile(s.mails()[0])
	if err != nil {
		t.Fatal(err)
	}
	var m Mail
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m.To != "amy@onlte.com" || !strings.Contains(m.Subject, "one") || !strings.Contains(m.Body, "啟動失敗") || !strings.Contains(m.Body, origin+"/#/s/"+id) || !strings.Contains(m.Body, "設定") {
		t.Error(m)
	}
	if strings.Contains(m.Body, "看下面") || strings.Contains(m.Body, "Amy_1") || strings.Contains(m.Body, "換回上一版") {
		t.Error("信裡沒有下面那幾行，也沒有更新過：", m.Body)
	}
	at(10, "error", 0, "同一次只寄一封")
	at(11, "installing", 0, "主人按重開")
	at(13, "error", 0, "主人知道了，正在試")
	at(100, "error", 0, "過很久也一樣")
	at(101, "stopped", 0, "關機")
	at(102, "running", 0, "修好了")
	at(103, "error", 0, "又出錯")
	at(105, "error", 1, "新的一次")
	at(106, "running", 0, "好了")
	at(107, "error", 0, "")
	at(110, "error", 0, "一小時內不寄第二封")
	at(165.5, "error", 1, "過了一小時還沒好")

	// 可以關掉；關著的時候出錯，打開後不會補寄
	at(300, "running", 0, "")
	s.ok("amy", "POST", path+"/alert", `{"on":false}`)
	if s.ok("amy", "GET", path, "")["mute"] != true {
		t.Error("畫面要知道關掉了")
	}
	at(301, "error", 0, "")
	at(303, "error", 0, "關掉了")
	s.ok("amy", "POST", path+"/alert", `{"on":true}`)
	at(304, "error", 0, "主人就在頁面上")
	if c, _ := s.call("bob", "POST", path+"/alert", `{"on":true}`); c != 404 {
		t.Error("別人不能改：", c)
	}
	if c, _ := s.call("amy", "POST", path+"/alert", `x`); c != 400 {
		t.Error(c)
	}

	// 剛更新過的，說可以換回來
	at(500, "running", 0, "")
	s.api.mu.Lock()
	x := s.api.st[id]
	x.Release = spec.Release{File: "version2", Was: "version1"}
	s.api.st[id] = x
	s.api.mu.Unlock()
	at(501, "error", 0, "")
	at(503, "error", 1, "")
	l := s.mails()
	if b, _ := os.ReadFile(l[len(l)-1]); !strings.Contains(string(b), "換回上一版") {
		t.Error(string(b))
	}

	// 停權的自己知道原因
	at(700, "running", 0, "")
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"測試"}`)
	sent++ // 停權本來就有一封
	at(701, "error", 0, "")
	at(703, "error", 0, "停權中不寄")
}

func (s *site) mails() []string {
	l, _ := filepath.Glob(s.outbox + "/*.json")
	slices.SortFunc(l, func(a, b string) int { return strings.Compare(filepath.Base(a), filepath.Base(b)) })
	return l
}

func TestResize(t *testing.T) {
	s := setup(t)
	s.approve("amy") // 8 GB、4 核
	s.approve("bob")
	id := s.create("amy", "one") // 4 GB、2 核
	s.create("amy", "two")
	get := func(who string) map[string]any { return s.ok(who, "GET", "/api/servers/"+id, "") }
	path := "/api/servers/" + id + "/size"
	if m := get("amy")["limit"].(map[string]any); m["mem_mb"] != 4096.0 || m["cpu"] != 2.0 {
		t.Error("兩台把額度用完了，這台不能再大：", m)
	}
	if c, m := s.call("amy", "POST", path, `{"mem_mb":4608,"cpu":2}`); c != 409 {
		t.Error("超過額度：", c, m)
	}
	s.ok("amy", "POST", path, `{"mem_mb":2048,"cpu":1}`)
	if m := get("amy"); m["mem_mb"] != 2048.0 || m["cpu"] != 1.0 || m["limit"].(map[string]any)["mem_mb"] != 4096.0 {
		t.Error("改小以後要能再改回去：", m)
	}
	s.api.set(id, "running")
	if m := s.ok("amy", "POST", path, `{"mem_mb":4096,"cpu":2}`); m["restarted"] != true {
		t.Error("開著的會重開，畫面要知道：", m)
	}
	if c, _ := s.call("bob", "POST", path, `{"mem_mb":2048,"cpu":1}`); c != 404 {
		t.Error("別人不能改：", c)
	}
	for _, in := range []string{`{"mem_mb":512,"cpu":1}`, `{"mem_mb":4096}`, `{"cpu":1}`, `x`} {
		if c, _ := s.call("amy", "POST", path, in); c != 400 {
			t.Error(in, c)
		}
	}
	s.api.fail["resize 2048 1"] = agentclient.ErrFull
	if c, _ := s.call("amy", "POST", path, `{"mem_mb":2048,"cpu":1}`); c != 409 {
		t.Error(c)
	}
	if m := get("amy"); m["mem_mb"] != 4096.0 || m["cpu"] != 2.0 {
		t.Error("主機沒改成，名單要改回來：", m)
	}
	// 管理員不看額度，只看主機
	if m := get("boss")["limit"].(map[string]any); m["mem_mb"] != 12288.0 || m["cpu"] != 8.0 {
		t.Error(m)
	}
	s.ok("boss", "POST", path, `{"mem_mb":10240,"cpu":6}`)
	if c, _ := s.call("boss", "POST", path, `{"mem_mb":10240,"cpu":9}`); c != 400 {
		t.Error("一台最多 8 核：", c)
	}
	if m := get("amy")["limit"].(map[string]any); m["mem_mb"] != 10240.0 || m["cpu"] != 6.0 {
		t.Error("管理員給過額度外的，滑桿至少要放得下現在的大小：", m)
	}
	log := fmt.Sprint(s.ok("boss", "GET", "/api/admin/overview", "")["audit"])
	if !strings.Contains(log, "resize") || !strings.Contains(log, "4 → 10 GB") {
		t.Error("要留紀錄：", log)
	}
}

func TestTasks(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id := s.create("amy", "one")
	path := "/api/servers/" + id + "/tasks"
	s.ok("amy", "POST", path, `{"tasks":[{"at":300,"days":127,"do":"restart"},{"at":720,"days":65,"do":"say","text":"吃飯"}]}`)
	s.api.mu.Lock()
	calls := fmt.Sprint(s.api.calls)
	s.api.mu.Unlock()
	if !strings.Contains(calls, `tasks [{"at":300,"days":127,"do":"restart"},{"at":720,"days":65,"do":"say","text":"吃飯"}]`) {
		t.Error(calls)
	}
	for _, in := range []string{`{}`, `x`, `{"tasks":[{"at":300,"days":127,"do":"stop"}]}`, `{"tasks":[{"at":300,"days":0,"do":"restart"}]}`, `{"tasks":[{"at":1,"days":1,"do":"say","text":"a\nop x"}]}`} {
		if c, _ := s.call("amy", "POST", path, in); c != 400 {
			t.Error(in, c)
		}
	}
	if c, _ := s.call("bob", "POST", path, `{"tasks":[]}`); c != 404 {
		t.Error("別人的不能改：", c)
	}
	s.ok("boss", "POST", path, `{"tasks":[]}`)
	st := s.api.st[id]
	st.Tasks = []spec.TaskState{{Task: spec.Task{At: 5, Days: 1, Do: "command", Text: "秘密指令"}}}
	s.api.st[id] = st
	if m := s.ok("amy", "GET", "/api/servers/"+id, ""); !strings.Contains(fmt.Sprint(m["tasks"]), "秘密指令") {
		t.Error("自己要看得到", m["tasks"])
	}
	s.ok("amy", "POST", "/api/servers/"+id+"/public", `{"public":true}`)
	if c, m := s.call("", "GET", "/api/status/one", ""); c != 200 || strings.Contains(fmt.Sprint(m), "秘密指令") {
		t.Error("公開狀態頁不能有排程", c, m)
	}
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"x"}`)
	if c, _ := s.call("amy", "POST", path, `{"tasks":[]}`); c != 403 {
		t.Error("停權的不能改：", c)
	}
	log := fmt.Sprint(s.ok("boss", "GET", "/api/admin/overview", "")["audit"])
	if !strings.Contains(log, "05:00 重開、12:00 廣播 吃飯") || !strings.Contains(log, "全部拿掉") {
		t.Error(log)
	}
}

func TestPlay(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id := s.create("amy", "one")
	path := "/api/servers/" + id + "/play"
	if m := s.ok("amy", "GET", path, ""); m["difficulty"] != "easy" || m["mode"] != "survival" || m["pvp"] != true || m["max"] != 20.0 || m["pvp_live"] != false {
		t.Error(m)
	}
	if m := s.ok("amy", "POST", path, `{"difficulty":"hard","pvp":false}`); m["live"] != true || m["restarted"] != false {
		t.Error(m)
	}
	if m := s.ok("boss", "POST", path, `{"mode":"creative","max":8}`); m["restarted"] != true {
		t.Error("管理員也能改；要重開的畫面要知道", m)
	}
	s.api.mu.Lock()
	calls := fmt.Sprint(s.api.calls)
	s.api.mu.Unlock()
	if !strings.Contains(calls, `{"difficulty":"hard","pvp":false}`) || !strings.Contains(calls, `{"mode":"creative","max":8}`) {
		t.Error("只送有改的：", calls)
	}
	for _, in := range []string{`{}`, `x`, `{"mode":"spectator"}`, `{"max":101}`, `{"max":-1}`, `{"difficulty":"hard\\nop x"}`, `{"seed":"1"}`} {
		if c, _ := s.call("amy", "POST", path, in); c != 400 {
			t.Error(in, c)
		}
	}
	for _, way := range []string{"GET", "POST"} {
		if c, _ := s.call("bob", way, path, `{"max":8}`); c != 404 {
			t.Error("別人的看不到也不能改：", way, c)
		}
	}
	s.api.fail[`setplay {"max":9}`] = agentclient.ErrBusy
	if c, _ := s.call("amy", "POST", path, `{"max":9}`); c != 409 {
		t.Error(c)
	}
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"x"}`)
	if c, _ := s.call("amy", "POST", path, `{"mode":"adventure"}`); c != 403 {
		t.Error("停權的不能改：", c)
	}
	log := fmt.Sprint(s.ok("boss", "GET", "/api/admin/overview", "")["audit"])
	if !strings.Contains(log, "難度困難、不能互打") || !strings.Contains(log, "創造模式、最多 8 人") || strings.Contains(log, "最多 9 人") {
		t.Error("改成功的才留紀錄：", log)
	}
}

// 每台伺服器的公開狀態頁：不用登入，擁有者可以關。
func TestStatusPage(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id := s.ok("amy", "POST", "/api/servers", strings.Replace(body("one"), "{", `{"public":true,`, 1))["id"].(string)
	s.create("amy", "hidden")
	s.api.mu.Lock()
	s.api.st[id] = spec.Status{ID: id, State: "running", StartedAt: 1000, Online: 3, MaxPlayers: 20, NetRx: 1000, NetTx: 2000, Check: "ok", CheckMS: 12, CheckedAt: time.Now().Unix(), Reason: "祕密原因", LastLines: []string{"祕密紀錄"}}
	s.api.mu.Unlock()
	s.h.Sample(context.Background(), time.Now())
	calls := len(s.api.seen())
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, s.req("", "GET", "/api/status/one", ""))
	out := w.Body.String()
	var m map[string]any
	json.Unmarshal(w.Body.Bytes(), &m)
	if w.Code != 200 || m["state"] != "running" || m["online"] != 3.0 || m["max"] != 20.0 || m["address"] != "one.mc.onlte.com" || len(m["hours"].([]any)) != 24 || len(m["days"].([]any)) != 30 {
		t.Fatal(w.Code, out)
	}
	if d := m["days"].([]any)[29].(map[string]any); d["rx"] != 1000.0 || d["tx"] != 2000.0 || d["tests"] != 1.0 || m["check"] != "ok" || m["check_ms"] != 12.0 {
		t.Error("流量和連線測試：", out)
	}
	for _, x := range []string{"祕密", "Amy_1", `"amy"`, id, "owner", "players\""} {
		if strings.Contains(out, x) {
			t.Errorf("公開頁不能有 %s：%s", x, out)
		}
	}
	if len(s.api.seen()) != calls {
		t.Error("誰都能開的頁面，不能每次都去問主機")
	}
	c1, m1 := s.call("", "GET", "/api/status/hidden", "")
	c2, m2 := s.call("", "GET", "/api/status/nothere", "")
	if c1 != 404 || c2 != 404 || m1["error"] != m2["error"] {
		t.Error("沒公開的要跟不存在一樣：", c1, m1, c2, m2)
	}
	path := "/api/servers/" + id + "/public"
	if c, _ := s.call("bob", "POST", path, `{"public":false}`); c != 404 {
		t.Error("別人不能改：", c)
	}
	s.ok("amy", "POST", path, `{"public":false}`)
	if c, _ := s.call("", "GET", "/api/status/one", ""); c != 404 {
		t.Error("關掉就看不到：", c)
	}
	s.ok("amy", "POST", path, `{"public":true}`)
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"x"}`)
	if m := s.ok("", "GET", "/api/status/one", ""); m["state"] != "stopped" {
		t.Error("停權不用讓外人知道：", m["state"])
	}
	s.ok("boss", "POST", "/api/admin/users/amy/resume", `{}`)
	s.h.Sample(context.Background(), time.Now().Add(-time.Hour))
	if m := s.ok("", "GET", "/api/status/one", ""); m["state"] != "unknown" {
		t.Error("太久沒更新就說不知道：", m["state"])
	}
}

func TestBundle(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id := s.create("amy", "one")
	path := "/api/servers/" + id + "/bundle"
	s.ok("amy", "POST", path, `{}`)
	if !slices.Contains(s.api.seen(), "bundle "+id) {
		t.Error(s.api.seen())
	}
	r := s.req("amy", "GET", path, "")
	r.Header.Set("Range", "bytes=2-4")
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	h := w.Header()
	if w.Code != 206 || w.Body.String() != "234" || h.Get("Content-Range") != "bytes 2-4/10" || h.Get("Content-Type") != "application/zip" {
		t.Error("要能接著下載：", w.Code, w.Body, h)
	}
	if !strings.HasPrefix(h.Get("Content-Disposition"), `attachment; filename="one-`) || h.Get("Cache-Control") != "private, no-store" || h.Get("X-Agent") != "" {
		t.Error(h)
	}
	for _, m := range []string{"GET", "POST"} {
		if c, _ := s.call("bob", m, path, `{}`); c != 404 {
			t.Error("別人不能拿：", m, c)
		}
		if c, _ := s.call("", m, path, `{}`); c != 401 {
			t.Error("要登入：", m, c)
		}
	}
	s.api.mu.Lock()
	s.api.st[id] = spec.Status{ID: id, State: "running", Bundle: &spec.Bundle{State: "ready", Size: 10, At: 5}}
	s.api.mu.Unlock()
	if b, _ := s.ok("amy", "GET", "/api/servers/"+id, "")["bundle"].(map[string]any); b["state"] != "ready" || b["size"] != 10.0 {
		t.Error(b)
	}
}

func TestBackups(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	s.approve("bob")
	id := s.create("amy", "one")
	path := "/api/servers/" + id
	s.ok("amy", "POST", path+"/backup", `{}`)
	s.ok("amy", "POST", path+"/restore", `{"at":1766433600}`)
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, s.req("amy", "GET", path+"/backup/1766433600", ""))
	if w.Code != 200 || w.Body.String() != "0123456789" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), `attachment; filename="one-world-`) {
		t.Error(w.Code, w.Header())
	}
	for _, want := range []string{"backup " + id, "restore 1766433600 " + id, "download 1766433600 " + id} {
		if !slices.Contains(s.api.seen(), want) {
			t.Error("少了 ", want, s.api.seen())
		}
	}
	for _, c := range [][3]string{{"POST", "/backup", `{}`}, {"POST", "/restore", `{"at":5}`}, {"GET", "/backup/5", ""}} {
		if code, _ := s.call("bob", c[0], path+c[1], c[2]); code != 404 {
			t.Error("別人不能動：", c, code)
		}
		if code, _ := s.call("", c[0], path+c[1], c[2]); code != 401 {
			t.Error("要登入：", c, code)
		}
	}
	for _, p := range []string{"/backup/0", "/backup/-1", "/backup/x"} { // 0 是整台打包，不能從這裡拿
		if code, _ := s.call("amy", "GET", path+p, ""); code != 404 {
			t.Error(p, code)
		}
	}
	s.api.mu.Lock()
	s.api.st[id] = spec.Status{ID: id, State: "restoring", Backups: spec.Backups{Job: "restore", Percent: 40, List: []spec.Backup{{At: 5, Kind: "auto", Size: 9}}}}
	s.api.mu.Unlock()
	b, _ := s.ok("amy", "GET", path, "")["backups"].(map[string]any)
	if l, _ := b["list"].([]any); b["job"] != "restore" || b["percent"] != 40.0 || len(l) != 1 {
		t.Error(b)
	}
	did := map[string]int{}
	l, err := s.db.AuditList(100)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range l {
		did[x.Action]++
	}
	if did["backup"] != 1 || did["restore"] != 1 || did["download"] != 1 {
		t.Error("每件事記一筆 ", did)
	}
	// 朋友只看得到正在還原，看不到有哪些備份
	s.h.Sample(context.Background(), time.Now().Add(time.Hour))
	s.ok("amy", "POST", path+"/public", `{"public":true}`)
	if v := s.ok("", "GET", "/api/status/one", ""); v["state"] != "restoring" || v["backups"] != nil {
		t.Error(v)
	}
	if got := wait(spec.Status{State: "restoring"}, true, "再加入"); got != "正在還原世界，幾分鐘後再加入" {
		t.Error(got)
	}
}

// 資料夾只有管理員能動，自己開的也不行。
func TestFiles(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	p := "/api/admin/files/" + id
	n := len(s.api.seen())
	for who, want := range map[string]int{"amy": 403, "bob": 403, "": 401} {
		for _, r := range [][3]string{{"GET", p + "?path=mods", ""}, {"POST", p + "?path=mods/a.jar", "abc"}, {"POST", p + "/delete", `{"path":"mods/a.jar"}`}} {
			if c, _ := s.call(who, r[0], r[1], r[2]); c != want {
				t.Errorf("%s %s %s：%d", who, r[0], r[1], c)
			}
		}
	}
	if got := s.api.seen()[n:]; len(got) != 0 {
		t.Error("不該碰到主機：", got)
	}
	if l := s.ok("boss", "GET", p+"?path=mods", "")["files"].([]any); len(l) != 1 {
		t.Error(l)
	}
	s.ok("boss", "POST", p+"?path=mods/a%20b.jar", "abc")
	s.ok("boss", "POST", p+"/delete", `{"path":"mods/a.jar"}`)
	if got, want := s.api.seen()[n:], []string{"files mods " + id, "put mods/a b.jar abc " + id, "unfile mods/a.jar " + id}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	l, _ := s.db.AuditList(2)
	if l[0].Action != "unfile" || l[1].Action != "upload" || l[1].Detail != "mods/a b.jar" {
		t.Errorf("%+v", l)
	}
	if c, _ := s.call("boss", "GET", "/api/admin/files/ffffffffffff", ""); c != 404 {
		t.Error(c)
	}
}

// 太久沒人玩自動關機的，跟主人自己關的要分得出來。
func TestAsleep(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	s.db.SetPublic(id, true)
	s.api.mu.Lock()
	s.api.st[id] = spec.Status{ID: id, State: "stopped", Asleep: true}
	s.api.mu.Unlock()
	s.h.Sample(context.Background(), time.Now())
	if m := s.ok("amy", "GET", "/api/servers/"+id, ""); m["state"] != "asleep" {
		t.Error(m["state"])
	}
	if m := s.ok("", "GET", "/api/status/one", ""); m["state"] != "asleep" {
		t.Error(m["state"])
	}
}

// 朋友在遊戲裡按加入，休眠的伺服器就會醒；看清單不會。
func TestDoor(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	set := func(v spec.Status) {
		v.ID = id
		s.api.mu.Lock()
		s.api.st[id] = v
		s.api.mu.Unlock()
		s.h.mu.Lock()
		s.h.tried = time.Time{}
		s.h.mu.Unlock()
	}
	started := func() (n int) {
		for _, c := range s.api.seen() {
			if c == "start "+id {
				n++
			}
		}
		return
	}
	d, now := s.h.Door(), time.Now().Unix()
	base := started() // 建立時會自己開一次
	look := func() string { return d.Look(t.Context(), "one.mc.onlte.com") }
	join := func(who string) string { return d.Join(t.Context(), "one.mc.onlte.com", who) }
	want := func(got string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(got, p) {
				t.Errorf("%q 少了 %q", got, p)
			}
		}
	}
	nap := spec.Status{State: "stopped", Asleep: true}

	set(nap)
	want(look(), "休眠中", "按加入")
	want(join("Stranger"), "名單")
	if started() != base {
		t.Fatal("名單外的人叫不醒")
	}
	s.api.fail = map[string]error{"start": agentclient.ErrFull}
	want(join("Amy_1"), "滿了")
	s.api.fail = nil
	if got := join("amy_1"); started() != base+2 || !strings.Contains(got, "叫醒") { // 名字不分大小寫
		t.Fatal(got, s.api.seen())
	}
	if l, _ := s.db.AuditList(1); l[0].Action != "wake" || l[0].Target != "one" || l[0].Detail != "amy_1" {
		t.Errorf("%+v", l[0])
	}

	set(spec.Status{State: "starting", StartedAt: now - 20, ReadyAt: now + 33})
	want(look(), "正在開機", "35 秒")
	want(join("Amy_1"), "35 秒", "再按一次加入")
	set(spec.Status{State: "starting", StartedAt: now - 80, ReadyAt: now - 20})
	want(look(), "快好了")
	set(spec.Status{State: "running"})
	want(join("Amy_1"), "再按一次加入")
	set(spec.Status{State: "error", Reason: "祕密原因"})
	if got := join("Amy_1"); strings.Contains(got, "祕密") || !strings.Contains(got, "主人") {
		t.Error(got)
	}
	// 剛量完就休眠：連得到門口就代表不是開著的，要再問一次，不能拿 3 秒前的話回人家
	for _, was := range []string{"running", "stopping"} {
		set(spec.Status{State: was})
		s.h.current(t.Context(), spec.Server{ID: id, Owner: "amy"})
		s.api.mu.Lock()
		s.api.st[id] = nap
		s.api.mu.Unlock()
		want(look(), "休眠中")
	}
	set(spec.Status{State: "stopped"}) // 主人自己關的
	want(join("Amy_1"), "主人")
	if started() != base+2 {
		t.Error("只有休眠的能叫醒")
	}

	// 停權的人的伺服器叫不醒；沒有的名字不能透露什麼
	set(nap)
	s.ok("boss", "POST", "/api/admin/users/amy/suspend", `{"reason":"測試"}`)
	join("Amy_1")
	if started() != base+2 {
		t.Error("停權的不能叫醒")
	}
	for _, h := range []string{"two.mc.onlte.com", "one", "one.evil.example", ""} {
		want(d.Join(t.Context(), h, "Amy_1"), "找不到")
	}

	// 知道網址就能進的，誰都能叫醒
	s.ok("boss", "POST", "/api/admin/users/amy/resume", `{}`)
	s.db.SetAccess(id, spec.Access{Open: true})
	set(nap)
	want(join("Stranger"), "叫醒")
	if started() != base+3 {
		t.Error(s.api.seen())
	}
}

// 倒數和天色要的時間，主人頁和公開頁都有；公開頁不用等 30 秒才更新，但一直重整也不會一直問主機。
func TestCountdownFields(t *testing.T) {
	s := setup(t)
	s.approve("amy")
	id := s.create("amy", "one")
	s.db.SetPublic(id, true)
	s.api.mu.Lock()
	s.api.st[id] = spec.Status{ID: id, State: "running", SleepAt: 111, ReadyAt: 222, Clock: 6000, ClockAt: 333, ClockRuns: true}
	s.api.mu.Unlock()
	n := len(s.api.seen())
	for range 5 {
		s.ok("", "GET", "/api/status/one", "")
	}
	if got := len(s.api.seen()) - n; got != 1 {
		t.Errorf("問了主機 %d 次", got)
	}
	for _, p := range []struct{ who, path string }{{"amy", "/api/servers/" + id}, {"", "/api/status/one"}} {
		m := s.ok(p.who, "GET", p.path, "")
		if m["sleep_at"] != 111.0 || m["ready_at"] != 222.0 || m["clock"] != 6000.0 || m["clock_at"] != 333.0 || m["clock_runs"] != true {
			t.Errorf("%s %v", p.path, m)
		}
	}
}

// 平台自己對時、問人數的紀錄不用給使用者看。
func TestConsoleHidesOurOwnLines(t *testing.T) {
	for l, hide := range map[string]bool{
		"[15:36:26] [RCON Listener #1/INFO]: Thread RCON Client /0:0:0:0:0:0:0:1 started":          true,
		"[15:36:26] [RCON Client /127.0.0.1 #5/INFO]: Thread RCON Client /127.0.0.1 shutting down": true,
		"[15:37:19] [RCON Listener #1/INFO]: Rcon connection from: /127.0.0.1":                     true,
		"[15:37:19] [Server thread/INFO]: <Steve_1> Thread RCON Client /0 started":                 false,
		"[15:37:19] [Server thread/INFO]: Steve_1 joined the game":                                 false,
		"[15:37:19] [RCON Listener #1/INFO]: RCON running on 0.0.0.0:25575":                        false,
	} {
		if noise(l) != hide {
			t.Errorf("%q %v", l, noise(l))
		}
	}
}
