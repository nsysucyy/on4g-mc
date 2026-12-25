// Package agentclient 是 mcweb 用來跟 mcagent 說話的介面（unix socket 上的 HTTP）。
package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"on4g-mc/internal/spec"
)

type API interface {
	Create(ctx context.Context, sv spec.Server) error
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error    // 開始關機就回來，不等關完
	Restart(ctx context.Context, id string) error // 同上
	Delete(ctx context.Context, id string) error
	Trash(ctx context.Context) (map[string]int64, error) // 刪掉還能還原的，各自留到什麼時候
	Undelete(ctx context.Context, id, name string) error // 從垃圾桶拿回來，可以換名字；不會自己開機
	List(ctx context.Context) (map[string]spec.Status, error)
	Host(ctx context.Context) (spec.Host, error)
	Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error) // 會一直跟著新的輸出
	Command(ctx context.Context, id, line string) (string, error)
	Files(ctx context.Context, id, path string) ([]spec.File, error)
	PutFile(ctx context.Context, id, path string, in io.Reader) error
	RemoveFile(ctx context.Context, id, path string) error
	Bundle(ctx context.Context, id string) error // 開始打包就回來，進度看 Status.Bundle
	Backup(ctx context.Context, id string) error // 備份世界；同上，進度看 Status.Backups
	Restore(ctx context.Context, id string, at int64) error
	Update(ctx context.Context, id, file string) error // 模組包換成這一版；換之前會先存一份世界
	Rollback(ctx context.Context, id string) error     // 換回更新前的那一版和那時候的世界
	// Download 拿打包好的檔案，at 有給的話是那個時間的世界備份。h 是要一起帶過去的標頭（Range 等）。用完要關 Body。
	Download(ctx context.Context, id string, at int64, method string, h http.Header) (*http.Response, error)
	SetAccess(ctx context.Context, id string, ac spec.Access) (live bool, err error) // live：已經生效，不用重開
	Resize(ctx context.Context, id string, to spec.Size) (restarted bool, err error) // 開著的會自己重開
	SetTasks(ctx context.Context, id string, l []spec.Task) error                    // 換掉整份排程；現在的在 Status.Tasks
	Play(ctx context.Context, id string) (spec.PlayNow, error)
	SetPlay(ctx context.Context, id string, to spec.Play) (live, restarted bool, err error) // 改遊戲設定，只動有給的
}

var (
	ErrFull     = errors.New("目前主機滿了，等別人關機後再試")
	ErrBusy     = errors.New("上一個動作還沒做完，請稍等")
	ErrNotFound = errors.New("找不到這台伺服器")
	ErrDown     = errors.New("暫時連不到主機")
)

// Codes 是錯誤在線路上的代號。
var Codes = map[string]error{"full": ErrFull, "busy": ErrBusy, "notfound": ErrNotFound}

type Client struct{ http *http.Client }

func New(sock string) *Client {
	return &Client{&http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}}
}

func (c *Client) do(ctx context.Context, method, path string, in any) (*http.Response, error) {
	return c.send(ctx, method, path, in, nil)
}

func (c *Client) send(ctx context.Context, method, path string, in any, h http.Header) (*http.Response, error) {
	var body io.Reader
	if r, ok := in.(io.Reader); ok {
		body = r
	} else if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://agent/v1"+path, body)
	if err != nil {
		return nil, err
	}
	if h != nil {
		req.Header = h
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.Join(ErrDown, err)
	}
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		defer resp.Body.Close()
		var e struct{ Error, Code string }
		if json.NewDecoder(resp.Body).Decode(&e) != nil || e.Error == "" {
			return nil, ErrDown
		}
		if known := Codes[e.Code]; known != nil {
			return nil, known
		}
		return nil, spec.UserError(e.Error)
	}
	return resp, nil
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	resp, err := c.do(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func one(id, act string) string { return "/servers/" + url.PathEscape(id) + act }

func (c *Client) Create(ctx context.Context, sv spec.Server) error {
	return c.call(ctx, "POST", "/servers", sv, nil)
}
func (c *Client) Start(ctx context.Context, id string) error {
	return c.call(ctx, "POST", one(id, "/start"), nil, nil)
}
func (c *Client) Stop(ctx context.Context, id string) error {
	return c.call(ctx, "POST", one(id, "/stop"), nil, nil)
}
func (c *Client) Restart(ctx context.Context, id string) error {
	return c.call(ctx, "POST", one(id, "/restart"), nil, nil)
}
func (c *Client) Delete(ctx context.Context, id string) error {
	return c.call(ctx, "DELETE", one(id, ""), nil, nil)
}
func (c *Client) Trash(ctx context.Context) (m map[string]int64, err error) {
	err = c.call(ctx, "GET", "/trash", nil, &m)
	return
}
func (c *Client) Undelete(ctx context.Context, id, name string) error {
	return c.call(ctx, "POST", "/trash/"+url.PathEscape(id)+"/undelete", map[string]string{"name": name}, nil)
}
func (c *Client) List(ctx context.Context) (m map[string]spec.Status, err error) {
	err = c.call(ctx, "GET", "/servers", nil, &m)
	return
}
func (c *Client) Host(ctx context.Context) (h spec.Host, err error) {
	err = c.call(ctx, "GET", "/host", nil, &h)
	return
}
func (c *Client) Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error) {
	resp, err := c.do(ctx, "GET", one(id, "/logs?tail="+strconv.Itoa(tail)), nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
func (c *Client) Command(ctx context.Context, id, line string) (string, error) {
	var out struct{ Output string }
	err := c.call(ctx, "POST", one(id, "/command"), map[string]string{"line": line}, &out)
	return out.Output, err
}
func (c *Client) SetAccess(ctx context.Context, id string, ac spec.Access) (bool, error) {
	var out struct{ Live bool }
	err := c.call(ctx, "POST", one(id, "/access"), ac, &out)
	return out.Live, err
}

func (c *Client) Resize(ctx context.Context, id string, to spec.Size) (bool, error) {
	var out struct{ Restarted bool }
	err := c.call(ctx, "POST", one(id, "/size"), to, &out)
	return out.Restarted, err
}

func (c *Client) SetTasks(ctx context.Context, id string, l []spec.Task) error {
	return c.call(ctx, "POST", one(id, "/tasks"), map[string][]spec.Task{"tasks": l}, nil)
}

func (c *Client) Play(ctx context.Context, id string) (now spec.PlayNow, err error) {
	err = c.call(ctx, "GET", one(id, "/play"), nil, &now)
	return
}

func (c *Client) SetPlay(ctx context.Context, id string, to spec.Play) (live, restarted bool, err error) {
	var out struct{ Live, Restarted bool }
	err = c.call(ctx, "POST", one(id, "/play"), to, &out)
	return out.Live, out.Restarted, err
}

func (c *Client) Update(ctx context.Context, id, file string) error {
	return c.call(ctx, "POST", one(id, "/update"), map[string]string{"file": file}, nil)
}

func (c *Client) Rollback(ctx context.Context, id string) error {
	return c.call(ctx, "POST", one(id, "/rollback"), nil, nil)
}

func (c *Client) Bundle(ctx context.Context, id string) error {
	return c.call(ctx, "POST", one(id, "/bundle"), nil, nil)
}

func (c *Client) Backup(ctx context.Context, id string) error {
	return c.call(ctx, "POST", one(id, "/backup"), nil, nil)
}

func (c *Client) Restore(ctx context.Context, id string, at int64) error {
	return c.call(ctx, "POST", one(id, "/restore"), map[string]int64{"at": at}, nil)
}

func (c *Client) Download(ctx context.Context, id string, at int64, method string, h http.Header) (*http.Response, error) {
	if at != 0 {
		return c.send(ctx, method, one(id, "/backup/"+strconv.FormatInt(at, 10)), nil, h)
	}
	return c.send(ctx, method, one(id, "/bundle"), nil, h)
}

func files(id, path string) string { return one(id, "/files?path="+url.QueryEscape(path)) }

func (c *Client) Files(ctx context.Context, id, path string) (out []spec.File, err error) {
	err = c.call(ctx, "GET", files(id, path), nil, &out)
	return
}

func (c *Client) PutFile(ctx context.Context, id, path string, in io.Reader) error {
	return c.call(ctx, "PUT", files(id, path), in, nil)
}

func (c *Client) RemoveFile(ctx context.Context, id, path string) error {
	return c.call(ctx, "DELETE", files(id, path), nil, nil)
}
