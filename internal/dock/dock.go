// Package dock 是只做這個平台需要的事的 Docker 客戶端，直接走 unix socket。
package dock

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"on4g-mc/internal/spec"
)

const (
	UID     = 9500 // 容器裡跑遊戲的身分；主機上沒有人用這個號碼
	Network = "mcnet"
	Bridge  = "br-mc"
	Subnet  = "10.231.0.0/24"
	Gateway = "10.231.0.1"
	label   = "on4g-mc.id"
	base    = "http://docker/v1.44"

	Image = "itzg/minecraft-server:2026.12.1-" // 後面接 Java 版本
)

type Info struct {
	Exists, Running, OOM  bool
	Health                string
	ExitCode, Restarts    int
	StartedAt, FinishedAt int64
	MemMB                 int // 建容器時給的上限
}

type Client struct {
	http        *http.Client
	quick, slow time.Duration // Docker 卡住時最多等多久：查詢用 quick，會動到容器的用 slow
}

func New(sock string) *Client {
	return &Client{quick: 10 * time.Second, slow: 2 * time.Minute, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}}
}

type apiError struct {
	Code int
	Msg  string
}

func (e *apiError) Error() string { return fmt.Sprintf("docker %d: %s", e.Code, e.Msg) }

func is(err error, code int) bool {
	var e *apiError
	return errors.As(err, &e) && e.Code == code
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var m struct{ Message string }
		if json.Unmarshal(raw, &m) != nil || m.Message == "" {
			m.Message = string(raw)
		}
		return nil, &apiError{resp.StatusCode, m.Message}
	}
	return resp, nil
}

func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

func (c *Client) within(ctx context.Context, d time.Duration, method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return c.call(ctx, method, path, body, out)
}

func name(id string) string { return "mc-" + id }

func (c *Client) EnsureNetwork(ctx context.Context) error {
	err := c.within(ctx, c.slow, "GET", "/networks/"+Network, nil, nil)
	if !is(err, 404) {
		return err
	}
	return c.within(ctx, c.slow, "POST", "/networks/create", map[string]any{
		"Name": Network, "Driver": "bridge", "EnableIPv6": false,
		"IPAM": map[string]any{"Config": []any{map[string]any{"Subnet": Subnet, "Gateway": Gateway}}},
		"Options": map[string]string{
			"com.docker.network.bridge.name":       Bridge,
			"com.docker.network.bridge.enable_icc": "false",
		},
	}, nil)
}

// ContainerJSON 是送給 Docker 的完整設定。限制和隔離都在這裡，改之前先看設計文件「隔離」。
func ContainerJSON(sv spec.Server, ip, dataDir string) map[string]any {
	java, _ := spec.JavaTag(sv.Version)
	mem := int64(sv.MemMB) << 20
	m := map[string]any{
		"Image":       Image + java,
		"User":        fmt.Sprintf("%d:%d", UID, UID),
		"Env":         sv.Env(),
		"Labels":      map[string]string{label: sv.ID},
		"StopTimeout": 90,
		"HostConfig": map[string]any{
			"Binds":       []string{dataDir + ":/data"},
			"NetworkMode": Network,
			"Dns":         []string{"1.1.1.1", "8.8.8.8"}, // 內網 DNS 會被防火牆擋
			// 只有 /data（固定大小）和 /tmp（算進自己的記憶體）能寫，不然模組可以寫滿整台主機的硬碟。
			// exec：有些模組會把原生函式庫解到 /tmp 執行
			"ReadonlyRootfs": true,
			"Tmpfs":          map[string]string{"/tmp": "rw,exec,nosuid,nodev,size=1g,mode=1777"},
			"Memory":         mem,
			"MemorySwap":     mem,
			"NanoCpus":       int64(sv.CPU * 1e9),
			"CpuShares":      256,
			"PidsLimit":      2048,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges"},
			"RestartPolicy":  map[string]string{"Name": "no"}, // 由 mcagent 重試：Docker 自己重開時，硬碟可能還沒掛上
			"LogConfig":      map[string]any{"Type": "json-file", "Config": map[string]string{"max-size": "10m", "max-file": "3"}},
		},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{
			Network: map[string]any{"IPAMConfig": map[string]string{"IPv4Address": ip}},
		}},
	}
	if sv.Kind == spec.CurseForge && len(sv.Fetch) > 0 { // 先補檔案，再照原本的方式開
		m["Entrypoint"] = []string{"bash", "-c", fetchScript, "fetch", "/image/scripts/start"}
	}
	return m
}

func (c *Client) Create(ctx context.Context, sv spec.Server, ip, dataDir string) error {
	body := ContainerJSON(sv, ip, dataDir)
	path := "/containers/create?name=" + name(sv.ID)
	err := c.within(ctx, c.slow, "POST", path, body, nil)
	if !is(err, 404) {
		return err
	}
	if err := c.Pull(ctx, body["Image"].(string)); err != nil {
		return err
	}
	return c.within(ctx, c.slow, "POST", path, body, nil)
}

// Pull 下載映像檔。Docker 就算失敗也回 200，錯誤寫在內容裡。
func (c *Client) Pull(ctx context.Context, ref string) error {
	resp, err := c.do(ctx, "POST", "/images/create?fromImage="+url.QueryEscape(ref), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for dec := json.NewDecoder(resp.Body); ; {
		var m struct{ Error string }
		if err := dec.Decode(&m); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if m.Error != "" {
			return errors.New("下載映像檔失敗：" + m.Error)
		}
	}
}

func (c *Client) Start(ctx context.Context, id string) error {
	return c.within(ctx, c.slow, "POST", "/containers/"+name(id)+"/start", nil, nil)
}

// Stop 讓遊戲存檔後關機，最多等 90 秒。
func (c *Client) Stop(ctx context.Context, id string) error {
	return c.within(ctx, c.slow, "POST", "/containers/"+name(id)+"/stop?t=90", nil, nil)
}

// Kill 馬上關掉，不等存檔；只用在已經當掉的。
func (c *Client) Kill(ctx context.Context, id string) error {
	err := c.within(ctx, c.quick, "POST", "/containers/"+name(id)+"/kill", nil, nil)
	if is(err, 409) { // 剛好自己結束了
		return nil
	}
	return err
}

func (c *Client) Remove(ctx context.Context, id string) error {
	err := c.within(ctx, c.slow, "DELETE", "/containers/"+name(id)+"?force=true&v=true", nil, nil)
	if is(err, 404) {
		return nil
	}
	return err
}

func (c *Client) Inspect(ctx context.Context, id string) (Info, error) {
	var r struct {
		RestartCount int
		HostConfig   struct{ Memory int64 }
		State        struct {
			Running, OOMKilled    bool
			ExitCode              int
			StartedAt, FinishedAt time.Time
			Health                *struct{ Status string }
		}
	}
	err := c.within(ctx, c.quick, "GET", "/containers/"+name(id)+"/json", nil, &r)
	if is(err, 404) {
		return Info{}, nil
	}
	if err != nil {
		return Info{}, err
	}
	i := Info{Exists: true, Running: r.State.Running, OOM: r.State.OOMKilled, ExitCode: r.State.ExitCode,
		Restarts: r.RestartCount, MemMB: int(r.HostConfig.Memory >> 20), StartedAt: unix(r.State.StartedAt), FinishedAt: unix(r.State.FinishedAt)}
	if r.State.Health != nil {
		i.Health = r.State.Health.Status
	}
	return i, nil
}

func unix(t time.Time) int64 { return max(t.Unix(), 0) } // 沒開過時 Docker 給西元 1 年

func (c *Client) Logs(ctx context.Context, id string, tail int, follow bool) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(c.quick, cancel) // 只限制接上的時間，接上後可以一直開著
	resp, err := c.do(ctx, "GET", fmt.Sprintf("/containers/%s/logs?stdout=true&stderr=true&tail=%d&follow=%s",
		name(id), tail, strconv.FormatBool(follow)), nil)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	return &demux{r: resp.Body, close: func() error { cancel(); return resp.Body.Close() }}, nil
}

// demux 拆掉 Docker 在每段輸出前加的 8 個位元組標頭。
type demux struct {
	r     io.Reader
	close func() error
	left  uint32
}

func (d *demux) Read(p []byte) (int, error) {
	for d.left == 0 {
		var h [8]byte
		if _, err := io.ReadFull(d.r, h[:]); err != nil {
			return 0, err
		}
		d.left = binary.BigEndian.Uint32(h[4:])
	}
	if uint32(len(p)) > d.left {
		p = p[:d.left]
	}
	n, err := d.r.Read(p)
	d.left -= uint32(n)
	return n, err
}

func (d *demux) Close() error { return d.close() }

// commandArgs 把整行當成一個參數交給 rcon-cli，不經過 shell。
func commandArgs(line string) ([]string, error) {
	line = strings.TrimPrefix(strings.TrimSpace(line), "/")
	if line == "" {
		return nil, spec.Say("請輸入指令")
	}
	if utf8.RuneCountInString(line) > 1000 {
		return nil, spec.Say("指令太長了")
	}
	if strings.ContainsFunc(line, unicode.IsControl) {
		return nil, spec.Say("指令只能有一行")
	}
	return []string{"rcon-cli", "--", line}, nil
}

func (c *Client) Command(ctx context.Context, id, line string) (string, error) {
	args, err := commandArgs(line)
	if err != nil {
		return "", err
	}
	for i := 1; ; i++ {
		out, code, err := c.exec(ctx, id, args)
		if err != nil || code == 0 {
			return out, err
		}
		// 舊版遊戲偶爾在登入指令通道時就斷線（1.12.2 約 20 次有 1 次）。這時指令還沒送出去，再試不會做兩次。
		if i == 3 || !strings.Contains(out, "Failed to connect to RCON server") {
			return "", spec.Say("伺服器還沒準備好收指令")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (c *Client) exec(ctx context.Context, id string, args []string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var e struct{ Id string }
	if err := c.call(ctx, "POST", "/containers/"+name(id)+"/exec",
		map[string]any{"Cmd": args, "AttachStdout": true, "AttachStderr": true}, &e); err != nil {
		return "", 0, err
	}
	resp, err := c.do(ctx, "POST", "/exec/"+e.Id+"/start", map[string]any{"Detach": false, "Tty": false})
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(&demux{r: resp.Body}, 64<<10))
	if err != nil {
		return "", 0, err
	}
	var st struct{ ExitCode int }
	if err := c.call(ctx, "GET", "/exec/"+e.Id+"/json", nil, &st); err != nil {
		return "", 0, err
	}
	return string(out), st.ExitCode, nil
}

type stats struct {
	Memory struct {
		Usage uint64
		Stats map[string]uint64
	} `json:"memory_stats"`
	CPU cpuStats `json:"cpu_stats"`
	Pre cpuStats `json:"precpu_stats"`

	Networks map[string]struct {
		Rx int64 `json:"rx_bytes"`
		Tx int64 `json:"tx_bytes"`
	} `json:"networks"`
}

type cpuStats struct {
	Usage struct {
		Total uint64 `json:"total_usage"`
	} `json:"cpu_usage"`
	System uint64 `json:"system_cpu_usage"`
	Online int    `json:"online_cpus"`
}

// Usage 是一台現在用了多少。Rx、Tx 是這次開機以來收進和送出的位元組。
type Usage struct {
	MemMB  int
	CPU    float64
	Rx, Tx int64
}

func (s stats) usage() (u Usage) {
	cache := s.Memory.Stats["inactive_file"] // cgroup v2；v1 叫 total_inactive_file
	if v, ok := s.Memory.Stats["total_inactive_file"]; ok {
		cache = v
	}
	if s.Memory.Usage > cache {
		u.MemMB = int((s.Memory.Usage - cache) >> 20)
	}
	used, all := float64(s.CPU.Usage.Total)-float64(s.Pre.Usage.Total), float64(s.CPU.System)-float64(s.Pre.System)
	if used > 0 && all > 0 {
		u.CPU = used / all * float64(s.CPU.Online) * 100
	}
	for _, n := range s.Networks {
		u.Rx, u.Tx = u.Rx+n.Rx, u.Tx+n.Tx
	}
	return
}

// Stats 的 CPU 是「一顆核心＝100%」。Docker 要取兩次樣，大約花一秒。
func (c *Client) Stats(ctx context.Context, id string) (Usage, error) {
	var s stats
	err := c.within(ctx, c.quick, "GET", "/containers/"+name(id)+"/stats?stream=false", nil, &s)
	return s.usage(), err
}
