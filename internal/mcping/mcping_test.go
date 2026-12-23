package mcping

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// server 接一個連線，讀完握手和詢問，回傳 reply 的內容。
func server(t *testing.T, reply []byte) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		for range 2 {
			n, _ := readVarint(r)
			io.CopyN(io.Discard, r, int64(n))
		}
		c.Write(reply)
		time.Sleep(50 * time.Millisecond)
	}()
	return ln.Addr().String()
}

func frame(js string) []byte {
	body := append(varint(0), append(varint(len(js)), js...)...)
	return append(varint(len(body)), body...)
}

func TestPing(t *testing.T) {
	big := `{"players":{"online":3,"max":20},"favicon":"` + strings.Repeat("x", 20000) + `"}`
	on, max, err := Ping(context.Background(), server(t, frame(big)), "a.mc.onlte.com")
	if err != nil || on != 3 || max != 20 {
		t.Fatal(on, max, err)
	}
}

// 模組伺服器可以回任何東西，都不能讓主機端出事。
func TestHostileReplies(t *testing.T) {
	for name, b := range map[string][]byte{
		"空的":   {},
		"太大":   append(varint(1<<30), 0),
		"字串太長": append(varint(8), append(varint(0), varint(1<<30)...)...),
		"負的":   {0xff, 0xff, 0xff, 0xff, 0x0f},
		"沒完沒了": {0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"不是":   frame("hello"),
		"負人數":  frame(`{"players":{"online":-5,"max":20}}`),
		"太多人":  frame(`{"players":{"online":99999999999,"max":20}}`),
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if on, max, err := Ping(ctx, server(t, b), "x"); err == nil {
			t.Errorf("%s：%d %d", name, on, max)
		}
		cancel()
	}
}

func TestSilentServer(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if _, _, err := Ping(ctx, ln.Addr().String(), "x"); err == nil || time.Since(t0) > time.Second {
		t.Error("不回應時要準時放棄", err, time.Since(t0))
	}
}
