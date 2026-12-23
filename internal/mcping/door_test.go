package mcping

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func door(t *testing.T, d Door) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan bool)
	go func() { d.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	return l.Addr().String()
}

func pkt(id int, body ...byte) []byte {
	b := append(varint(id), body...)
	return append(varint(len(b)), b...)
}
func text(s string) []byte { return append(varint(len(s)), s...) }
func hand(proto int, host string, next byte) []byte {
	return pkt(0, append(append(varint(proto), text(host)...), 0x63, 0xdd, next)...)
}

// 收一個封包：編號和內容
func reply(t *testing.T, c net.Conn) (int, []byte) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReader(c)
	n, err := readVarint(r)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		t.Fatal(err)
	}
	br := bytes.NewReader(b)
	id, _ := readVarint(br)
	rest, _ := io.ReadAll(br)
	return id, rest
}

func str(t *testing.T, b []byte) string {
	t.Helper()
	r := bytes.NewReader(b)
	n, err := readVarint(r)
	if err != nil || n != r.Len() {
		t.Fatalf("長度不對 %d %d %v", n, r.Len(), err)
	}
	s, _ := io.ReadAll(r)
	return string(s)
}

func TestDoor(t *testing.T) {
	joined := make(chan string, 4)
	addr := door(t, Door{
		Look: func(_ context.Context, host string) string { return "看到 " + host },
		Join: func(_ context.Context, host, player string) string {
			joined <- host + " " + player
			return `叫醒 "了"`
		},
	})
	dial := func(b ...[]byte) net.Conn {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.Write(bytes.Join(b, nil))
		return c
	}

	// 多人清單：看得到說明，也回得了延遲測試；只是看清單不能叫醒
	c := dial(hand(763, "One.mc.onlte.com.", 1), pkt(0))
	id, b := reply(t, c)
	var v struct {
		Version     struct{ Protocol int }
		Players     struct{ Online, Max int }
		Description struct{ Text string }
	}
	if err := json.Unmarshal([]byte(str(t, b)), &v); err != nil || id != 0 || v.Version.Protocol != 763 || v.Description.Text != "看到 one.mc.onlte.com" {
		t.Errorf("%d %s %v", id, b, err)
	}
	c.Write(pkt(1, 1, 2, 3, 4, 5, 6, 7, 8))
	if id, b := reply(t, c); id != 1 || !bytes.Equal(b, []byte{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Errorf("延遲測試 %d %v", id, b)
	}
	if len(joined) != 0 {
		t.Error("看清單不能叫醒")
	}

	// 按加入：模組端會在網址後面加記號；名字後面還有別的欄位
	c = dial(hand(763, "one.mc.onlte.com\x00FML3\x00", 2), pkt(0, append(text("Steve_1"), 9, 9, 9)...))
	id, b = reply(t, c)
	var m struct{ Text string }
	if err := json.Unmarshal([]byte(str(t, b)), &m); err != nil || id != 0 || m.Text != `叫醒 "了"` {
		t.Errorf("%d %s %v", id, b, err)
	}
	if got := <-joined; got != "one.mc.onlte.com Steve_1" {
		t.Error(got)
	}
	if _, err := io.ReadAll(c); err != nil {
		t.Error("要好好關掉，玩家才看得到訊息：", err)
	}

	// 亂來的一律斷線，不能叫醒
	for name, b := range map[string][]byte{
		"太長":      append(varint(1<<20), 1, 2, 3),
		"負的長度":    varint(-1),
		"很舊的查詢":   {0xfe, 1},
		"不是握手":    pkt(7, 1, 2),
		"字串比封包長":  pkt(0, append(varint(763), 0x7f, 'a')...),
		"奇怪的名字":   append(hand(763, "one", 2), pkt(0, text("a b\nc")...)...),
		"名字太長":    append(hand(763, "one", 2), pkt(0, text(strings.Repeat("a", 40))...)...),
		"沒有這種下一步": append(hand(763, "one", 9), pkt(0, text("Steve_1")...)...),
	} {
		c := dial(b)
		c.(*net.TCPConn).CloseWrite()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if got, _ := io.ReadAll(c); len(got) != 0 {
			t.Errorf("%s：回了 %q", name, got)
		}
	}
	if len(joined) != 0 {
		t.Error("亂來的把它叫醒了：", <-joined)
	}
}

// 有人佔著不說話，也不能把門口塞住。
func TestDoorIdle(t *testing.T) {
	addr := door(t, Door{Look: func(context.Context, string) string { return "好" }, Join: func(context.Context, string, string) string { return "" }, Wait: 100 * time.Millisecond})
	for range maxDoor + 20 {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	time.Sleep(300 * time.Millisecond)
	if _, _, err := Ping(t.Context(), addr, "one"); err != nil {
		t.Error(err)
	}
}
