package dock

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"on4g-mc/internal/spec"
)

func server() spec.Server {
	return spec.Server{ID: "0123456789ab", Name: "create-amy", Owner: "amy", Kind: "forge", Version: "1.20.1",
		MemMB: 6144, DiskGB: 15, CPU: 1.5, Players: []string{"Amy_1"}}
}

// 從 JSON 走一遍，斷言的是真正會送給 Docker 的內容。
func get(t *testing.T, m map[string]any, path string) any {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	json.Unmarshal(raw, &v)
	for _, k := range strings.Split(path, "/") {
		mm, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s：走不到 %s", path, k)
		}
		v = mm[k]
	}
	return v
}

func TestContainerJSON(t *testing.T) {
	m := ContainerJSON(server(), "10.231.0.10", "/srv/data/0123456789ab")
	for path, want := range map[string]string{
		"Image":                     `"itzg/minecraft-server:2026.12.1-java17"`,
		"User":                      `"9500:9500"`,
		"Labels/on4g-mc.id":         `"0123456789ab"`,
		"StopTimeout":               `90`,
		"HostConfig/Memory":         `6442450944`,
		"HostConfig/MemorySwap":     `6442450944`,
		"HostConfig/NanoCpus":       `1500000000`,
		"HostConfig/CpuShares":      `256`,
		"HostConfig/PidsLimit":      `2048`,
		"HostConfig/CapDrop":        `["ALL"]`,
		"HostConfig/SecurityOpt":    `["no-new-privileges"]`,
		"HostConfig/NetworkMode":    `"mcnet"`,
		"HostConfig/Dns":            `["1.1.1.1","8.8.8.8"]`,
		"HostConfig/Binds":          `["/srv/data/0123456789ab:/data"]`,
		"HostConfig/RestartPolicy":  `{"Name":"no"}`,
		"HostConfig/ReadonlyRootfs": `true`,
		"HostConfig/Tmpfs":          `{"/tmp":"rw,exec,nosuid,nodev,size=1g,mode=1777"}`,
		"HostConfig/LogConfig":      `{"Config":{"max-file":"3","max-size":"10m"},"Type":"json-file"}`,
		"NetworkingConfig/EndpointsConfig/mcnet/IPAMConfig/IPv4Address": `"10.231.0.10"`,
	} {
		got, _ := json.Marshal(get(t, m, path))
		if string(got) != want {
			t.Errorf("%s = %s，應該是 %s", path, got, want)
		}
	}
	raw, _ := json.Marshal(m)
	for _, bad := range []string{"Privileged", "PortBindings", "docker.sock", "CapAdd", "Devices"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Errorf("不該出現 %s", bad)
		}
	}
}

// 有要補的檔案才先跑補檔的腳本，其他的照映像檔原本的方式開。
func TestFetchEntrypoint(t *testing.T) {
	sv := server()
	if m := ContainerJSON(sv, "x", "y"); m["Entrypoint"] != nil {
		t.Error(m["Entrypoint"])
	}
	sv.Kind, sv.Fetch = spec.CurseForge, []spec.Fetch{{SHA1: "aa", Name: "a.jar"}}
	e, _ := ContainerJSON(sv, "x", "y")["Entrypoint"].([]string)
	if len(e) != 5 || e[0] != "bash" || e[4] != "/image/scripts/start" {
		t.Error(e)
	}
}

func TestCommandArgs(t *testing.T) {
	got, err := commandArgs("say hi; rm -rf /")
	if err != nil || !slices.Equal(got, []string{"rcon-cli", "--", "say hi; rm -rf /"}) {
		t.Errorf("%q %v", got, err)
	}
	if got, _ := commandArgs("/list"); got[2] != "list" {
		t.Errorf("開頭的 / 要拿掉：%q", got)
	}
	for _, bad := range []string{"", "  ", "a\nb", "a\rb", "a\x00b", strings.Repeat("長", 1001)} {
		if _, err := commandArgs(bad); err == nil {
			t.Errorf("%.10q 應該被拒絕", bad)
		}
	}
	if _, err := commandArgs(strings.Repeat("長", 1000)); err != nil {
		t.Error(err)
	}
}

func frame(kind byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = kind
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

func TestDemux(t *testing.T) {
	in := slices.Concat(frame(1, "第一行\n"), frame(2, "錯誤行\n"), frame(1, ""), frame(1, strings.Repeat("x", 9000)))
	got, err := io.ReadAll(&demux{r: bytes.NewReader(in)})
	if err != nil || string(got) != "第一行\n錯誤行\n"+strings.Repeat("x", 9000) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

func TestUsage(t *testing.T) {
	var st stats
	json.Unmarshal([]byte(`{"memory_stats":{"usage":3221225472,"stats":{"inactive_file":1073741824}},
		"cpu_stats":{"cpu_usage":{"total_usage":3000},"system_cpu_usage":20000,"online_cpus":4},
		"precpu_stats":{"cpu_usage":{"total_usage":1000},"system_cpu_usage":10000},
		"networks":{"eth0":{"rx_bytes":10,"tx_bytes":3},"eth1":{"rx_bytes":20,"tx_bytes":4}}}`), &st)
	if u := st.usage(); u != (Usage{MemMB: 2048, CPU: 80, Rx: 30, Tx: 7}) {
		t.Errorf("%+v", u)
	}
	if u := (stats{}).usage(); u != (Usage{}) {
		t.Errorf("沒資料時要是 0：%+v", u)
	}
}

// 記憶體上限從容器本身讀，改過大小、還沒重開的才算得準。
func TestInspect(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"State":{"Running":true,"StartedAt":"2026-12-23T00:00:00Z","Health":{"Status":"healthy"}},"HostConfig":{"Memory":6442450944}}`)
	}))
	i, err := New(sock).Inspect(context.Background(), server().ID)
	if err != nil || i != (Info{Exists: true, Running: true, Health: "healthy", StartedAt: 1797984000, MemMB: 6144}) {
		t.Errorf("%+v %v", i, err)
	}
}

// Docker 卡住不回應時，每個動作都要在期限內放棄，不能一直等。
func TestHungDocker(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c := New(sock)
	c.quick, c.slow = 50*time.Millisecond, 50*time.Millisecond
	ctx := context.Background()
	for name, f := range map[string]func() error{
		"Inspect": func() error { _, err := c.Inspect(ctx, server().ID); return err },
		"Start":   func() error { return c.Start(ctx, server().ID) },
		"Stop":    func() error { return c.Stop(ctx, server().ID) },
		"Remove":  func() error { return c.Remove(ctx, server().ID) },
		"Create":  func() error { return c.Create(ctx, server(), "10.231.0.10", "/x") },
		"Stats":   func() error { _, err := c.Stats(ctx, server().ID); return err },
		"Logs":    func() error { _, err := c.Logs(ctx, server().ID, 1, true); return err },
	} {
		done := make(chan error, 1)
		go func() { done <- f() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s 應該失敗", name)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s 一直等", name)
		}
	}
}

// 舊版遊戲偶爾在登入指令通道時就斷線，這時指令還沒送出去，可以再試；其他的失敗不能重做。
func TestCommandRetry(t *testing.T) {
	const reset = "2026/12/23 15:37:46 Failed to connect to RCON serverread tcp 127.0.0.1:51208->127.0.0.1:25575: read: connection reset by peer"
	for _, c := range []struct {
		name  string
		fails int
		msg   string
		tries int
		ok    bool
	}{
		{"一次就好", 0, "", 1, true},
		{"斷一次", 1, reset, 2, true},
		{"一直斷", 99, reset, 3, false},
		{"送出去之後才失敗", 99, "Failed to execute command", 1, false},
	} {
		sock, tries := filepath.Join(t.TempDir(), "d.sock"), 0
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/containers/mc-a/exec"):
				tries++
				io.WriteString(w, `{"Id":"e"}`)
			case strings.HasSuffix(r.URL.Path, "/exec/e/start"):
				out := "好了"
				if tries <= c.fails {
					out = c.msg
				}
				w.Write(append(binary.BigEndian.AppendUint32([]byte{1, 0, 0, 0}, uint32(len(out))), out...))
			case tries <= c.fails:
				io.WriteString(w, `{"ExitCode":1}`)
			default:
				io.WriteString(w, `{"ExitCode":0}`)
			}
		})}
		go srv.Serve(l)
		out, err := New(sock).Command(t.Context(), "a", "list")
		srv.Close()
		if tries != c.tries || (err == nil) != c.ok || c.ok && out != "好了" {
			t.Errorf("%s：試了 %d 次 %q %v", c.name, tries, out, err)
		}
	}
}
