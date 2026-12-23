package sso

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLookup(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if c, err := r.Cookie("on4g_sso"); err == nil && c.Value == "good" {
			w.Write([]byte(`{"authenticated":true,"username":"amy","name":"Amy","email":"a@onlte.com","role":"admin","can_edit_all":true}`))
			return
		}
		w.WriteHeader(401)
		w.Write([]byte(`{"authenticated":false}`))
	}))
	c := New(srv.URL)
	now := time.Now()
	c.now = func() time.Time { return now }
	ctx := context.Background()
	w := c.Lookup(ctx, "good")
	if w != (Who{"amy", "Amy", "a@onlte.com", true}) {
		t.Errorf("%+v", w)
	}
	c.Lookup(ctx, "good")
	if hits != 1 {
		t.Errorf("30 秒內要用快取，問了 %d 次", hits)
	}
	now = now.Add(31 * time.Second)
	c.Lookup(ctx, "good")
	if hits != 2 {
		t.Error("過 30 秒要重問")
	}
	if c.Lookup(ctx, "bad").Username != "" || c.Lookup(ctx, "").Username != "" {
		t.Error("沒登入")
	}
	if c.Lookup(ctx, "good; admin=1").Username != "" {
		t.Error("奇怪的 cookie 值不能轉送")
	}
	srv.Close()
	now = now.Add(time.Minute)
	if c.Lookup(ctx, "good").Username != "" {
		t.Error("SSO 連不到就當作沒登入")
	}
}
