// Package sso 向 onlte SSO 查「這個 cookie 是誰」。
package sso

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"
)

const ttl = 30 * time.Second

type Who struct {
	Username, Name, Email string // Username 空白＝沒登入
	Admin                 bool
}

type entry struct {
	who Who
	at  time.Time
}

type Client struct {
	url  string
	http *http.Client
	now  func() time.Time

	mu    sync.Mutex
	cache map[string]entry
}

func New(url string) *Client {
	return &Client{url: url, http: &http.Client{Timeout: 5 * time.Second}, now: time.Now, cache: map[string]entry{}}
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{1,512}$`)

func (c *Client) Lookup(ctx context.Context, token string) Who {
	if !tokenRe.MatchString(token) {
		return Who{}
	}
	c.mu.Lock()
	e, ok := c.cache[token]
	c.mu.Unlock()
	if ok && c.now().Sub(e.at) < ttl {
		return e.who
	}
	who, err := c.ask(ctx, token)
	if err != nil {
		return Who{} // 查不到就當沒登入，也不記進快取
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) > 500 {
		clear(c.cache)
	}
	c.cache[token] = entry{who, c.now()}
	return who
}

func (c *Client) ask(ctx context.Context, token string) (Who, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.url, nil)
	if err != nil {
		return Who{}, err
	}
	req.Header.Set("Cookie", "on4g_sso="+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return Who{}, err
	}
	defer resp.Body.Close()
	var j struct {
		Authenticated               bool
		Username, Name, Email, Role string
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&j); err != nil {
		return Who{}, err
	}
	if !j.Authenticated || j.Username == "" {
		return Who{}, nil
	}
	return Who{j.Username, j.Name, j.Email, j.Role == "admin"}, nil
}
