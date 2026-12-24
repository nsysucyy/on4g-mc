package agent

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/doctor"
)

func (w *world) edit(id string, f func(*record)) {
	w.a.mu.Lock()
	defer w.a.mu.Unlock()
	f(w.a.recs[id])
}

// 刪掉再還原：設定、鎖住的版本、自動處理過的模組和世界備份都要跟原本一樣。
func TestUndelete(t *testing.T) {
	w, id, _ := played(t, "一")
	must(t, w.a.Backup(ctx, id))
	saved := w.saved(t, id).List
	if len(saved) != 1 {
		t.Fatal(saved)
	}
	w.edit(id, func(r *record) {
		r.Server.Kind, r.Server.Pack = "modrinth", "https://modrinth.com/modpack/x"
		r.Server.File, r.Server.Removed = "BAPv0100", []string{"bad.jar"}
		r.Dropped, r.Boot, r.Slept, r.Halted = []doctor.Mod{{Name: "Bad"}}, 42, true, true
	})
	must(t, w.a.Delete(ctx, id))
	if got := w.a.Trash(); len(got) != 1 || got[id] != 7000 {
		t.Fatal(got)
	}
	must(t, w.a.Create(ctx, sv("b", "one", 2048))) // 名字和 IP 都被拿走了
	if err := w.a.Undelete(ctx, id, "one"); err == nil {
		t.Error("名字有人用了")
	}
	if len(w.a.Trash()) != 1 {
		t.Error("沒還原成功，要還在垃圾桶")
	}
	must(t, w.a.Undelete(ctx, id, "two"))
	st := w.wait(t, id, "stopped") // 不會自己開機
	if st.Asleep || !slices.Equal(st.Dropped, []string{"Bad"}) || st.Release.File != "BAPv0100" || !slices.Equal(st.Backups.List, saved) {
		t.Errorf("%+v", st)
	}
	if len(w.a.Trash()) != 0 || !strings.Contains(w.routes(), `"two.mc.onlte.com":"10.231.0.11:25565"`) {
		t.Error(w.a.Trash(), w.routes())
	}
	if w.d.c[id].Exists {
		t.Error("還沒按開機，不該有容器")
	}
	w.open(t) // 重開 mcagent 之後也還在
	must(t, w.a.Start(ctx, id))
	if w.d.ips[id] != "10.231.0.11" {
		t.Error(w.d.ips)
	}
	w.edit(id, func(r *record) {
		if r.Server.Name != "two" || !slices.Equal(r.Server.Removed, []string{"bad.jar"}) || r.Boot != 42 || r.Bin || r.Drop {
			t.Errorf("%+v", r)
		}
	})
	must(t, w.a.Delete(ctx, id)) // 再刪一次、再還原一次
	must(t, w.a.Undelete(ctx, id, "two"))
}

// 沒建成的不算被刪掉的，不能出現在垃圾桶。
func TestTrashOnlyDeleted(t *testing.T) {
	w := setup(t)
	w.d.onCreate = func(string) error { return errors.New("壞了") }
	if w.a.Create(ctx, sv("a", "one", 2048)) == nil {
		t.Fatal("應該失敗")
	}
	if len(w.k.trashed) != 1 || len(w.a.Trash()) != 0 {
		t.Error(w.k.trashed, w.a.Trash())
	}
	if err := w.a.Undelete(ctx, strings.Repeat("a", 12), "one"); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

// 還原到一半失敗或斷電，都要回到垃圾桶，之後還能再試。
func TestUndeleteInterrupted(t *testing.T) {
	w := setup(t)
	s := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Delete(ctx, s.ID))
	w.k.noMount = true
	if w.a.Undelete(ctx, s.ID, "one") == nil {
		t.Error("掛不起來應該失敗")
	}
	if l, _ := w.a.List(ctx); len(l) != 0 || len(w.a.Trash()) != 1 {
		t.Fatal(l, w.a.Trash())
	}
	w.k.noMount = false
	must(t, w.a.Undelete(ctx, s.ID, "one"))

	must(t, w.a.Delete(ctx, s.ID))
	w.a.mu.Lock()
	r, err := w.a.unbin(s.ID, "one") // 做到這裡斷電
	w.a.mu.Unlock()
	if err != nil || !r.Drop {
		t.Fatal(r, err)
	}
	must(t, w.k.Untrash(s.ID))
	w.open(t)
	if l, _ := w.a.List(ctx); len(l) != 0 || len(w.a.Trash()) != 1 {
		t.Fatal(l, w.a.Trash())
	}
	must(t, w.a.Undelete(ctx, s.ID, "one"))
}

// 滿 7 天：設定和備份跟著硬碟一起清掉，沒刪的不受影響。
func TestTrashPurge(t *testing.T) {
	w, id, _ := played(t, "一")
	must(t, w.a.Backup(ctx, id))
	w.saved(t, id)
	keep := sv("b", "two", 2048)
	must(t, w.a.Create(ctx, keep))
	must(t, os.MkdirAll(w.a.backupDir(keep.ID), 0o700))
	must(t, w.a.Delete(ctx, id))
	w.a.purge(time.Now())
	if len(w.a.Trash()) != 1 {
		t.Fatal("還沒滿 7 天")
	}
	w.k.purge = []string{id}
	w.a.purge(time.Now())
	if len(w.a.Trash()) != 0 {
		t.Error(w.a.Trash())
	}
	for _, p := range []string{w.a.binFile(id), w.a.backupDir(id)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s 沒清掉：%v", filepath.Base(p), err)
		}
	}
	if _, err := os.Stat(w.a.backupDir(keep.ID)); err != nil {
		t.Error("沒刪的備份不能動：", err)
	}
	if err := w.a.Undelete(ctx, id, "one"); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

func TestTrashHTTP(t *testing.T) {
	w := setup(t)
	s := sv("a", "one", 2048)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Delete(ctx, s.ID))
	call := func(method, path, body string) (int, string) {
		r := httptest.NewRecorder()
		Handler(w.a).ServeHTTP(r, httptest.NewRequest(method, "/v1"+path, strings.NewReader(body)))
		return r.Code, strings.TrimSpace(r.Body.String())
	}
	if c, b := call("GET", "/trash", ""); c != http.StatusOK || b != `{"`+s.ID+`":7000}` {
		t.Error(c, b)
	}
	if c, b := call("POST", "/trash/"+s.ID+"/undelete", `{"name":"../x"}`); c != 400 {
		t.Error(c, b)
	}
	if c, b := call("POST", "/trash/"+s.ID+"/undelete", `{"name":"one"}`); c != http.StatusOK {
		t.Error(c, b)
	}
	if c, b := call("GET", "/trash", ""); b != "{}" {
		t.Error(c, b)
	}
}
