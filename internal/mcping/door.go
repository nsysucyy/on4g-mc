package mcping

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"strings"
	"time"

	"on4g-mc/internal/spec"
)

const (
	maxDoor   = 64   // 同時最多接幾個人
	maxPacket = 4096 // 清單和登入的第一個封包都很小
)

// Door 替休眠中的伺服器應門：清單上看得到說明，按加入就回一句話請他等一下再來。
// 誰都連得進來，收到什麼都不能相信。
type Door struct {
	Look func(ctx context.Context, host string) string         // 清單上顯示的字
	Join func(ctx context.Context, host, player string) string // 有人按加入，回要給他看的話
	Wait time.Duration                                         // 一個人最多佔多久，預設 10 秒
}

func (d Door) Serve(ctx context.Context, l net.Listener) error {
	if d.Wait == 0 {
		d.Wait = 10 * time.Second
	}
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	seats := make(chan bool, maxDoor)
	for {
		c, err := l.Accept()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Printf("應門失敗：%v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case seats <- true:
		case <-ctx.Done():
			c.Close()
			return nil
		}
		go func() {
			defer func() { c.Close(); <-seats }()
			c.SetDeadline(time.Now().Add(d.Wait))
			ctx, cancel := context.WithTimeout(ctx, d.Wait)
			defer cancel()
			d.answer(ctx, c)
		}()
	}
}

func (d Door) answer(ctx context.Context, c net.Conn) {
	r := bufio.NewReader(c)
	p := readPacket(r, 0)
	proto, ok := number(p)
	host, ok2 := word(p, 1024)
	if !ok || !ok2 || p.Len() != 3 { // 剩下埠和「要做什麼」
		return
	}
	p.Seek(2, io.SeekCurrent)
	next, _ := p.ReadByte()
	host, _, _ = strings.Cut(host, "\x00") // 模組端會在後面加記號
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	switch next {
	case 1:
		if readPacket(r, 0) == nil {
			return
		}
		send(c, 0, quote(map[string]any{
			"version": map[string]any{"name": "onlte", "protocol": proto}, // 說跟他同一版，清單才不會顯示版本不合
			"players": map[string]int{"online": 0, "max": 20}, "description": say(d.Look(ctx, host))}))
		if p := readPacket(r, 1); p != nil && p.Len() == 8 {
			b, _ := io.ReadAll(p)
			send(c, 1, b)
		}
	case 2, 3:
		p := readPacket(r, 0)
		player, ok := word(p, 16)
		if !ok || !spec.ValidPlayer(player) {
			return
		}
		send(c, 0, quote(say(d.Join(ctx, host, player))))
	default:
		return
	}
	if t, ok := c.(*net.TCPConn); ok { // 等他自己掛斷，不然那句話可能來不及送到
		t.CloseWrite()
		c.SetDeadline(time.Now().Add(2 * time.Second))
		io.Copy(io.Discard, io.LimitReader(r, maxPacket))
	}
}

func say(s string) map[string]string { return map[string]string{"text": s} }

func quote(v any) []byte {
	b, _ := json.Marshal(v)
	return append(varint(len(b)), b...)
}

func send(c net.Conn, id int, body []byte) {
	b := append(varint(id), body...)
	c.Write(append(varint(len(b)), b...))
}

// readPacket 讀一個封包，編號不對或太長就回 nil。
func readPacket(r *bufio.Reader, id int) *bytes.Reader {
	n, err := readVarint(r)
	if err != nil || n <= 0 || n > maxPacket {
		return nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil
	}
	p := bytes.NewReader(b)
	if got, err := readVarint(p); err != nil || got != id {
		return nil
	}
	return p
}

func number(p *bytes.Reader) (int, bool) {
	if p == nil {
		return 0, false
	}
	n, err := readVarint(p)
	return n, err == nil
}

func word(p *bytes.Reader, most int) (string, bool) {
	n, ok := number(p)
	if !ok || n < 0 || n > most || n > p.Len() {
		return "", false
	}
	b := make([]byte, n)
	io.ReadFull(p, b)
	return string(b), true
}
