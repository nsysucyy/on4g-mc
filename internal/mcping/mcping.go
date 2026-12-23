// Package mcping 像遊戲的多人清單一樣，問伺服器現在幾個人在玩。
// 對面是使用者裝的模組，回什麼都不能相信。
package mcping

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

const maxReply = 1 << 20

var errReply = errors.New("看不懂伺服器的回應")

// Ping 連到 addr，但跟對方說自己要找的是 host（分流器靠它決定送去哪一台）。
func Ping(ctx context.Context, addr, host string) (online, max int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := new(net.Dialer).DialContext(ctx, "tcp", addr)
	if err != nil {
		return 0, 0, err
	}
	defer c.Close()
	end, _ := ctx.Deadline()
	c.SetDeadline(end)
	// 握手（版本 -1、位址、埠、要狀態）加上詢問
	hello := append(varint(0), varint(-1)...)
	hello = append(hello, varint(len(host))...)
	hello = append(hello, host...)
	hello = append(hello, 0x63, 0xdd, 1)
	if _, err := c.Write(append(append(varint(len(hello)), hello...), 1, 0)); err != nil {
		return 0, 0, err
	}
	r := bufio.NewReader(io.LimitReader(c, maxReply))
	if n, err := readVarint(r); err != nil || n <= 0 || n > maxReply {
		return 0, 0, errReply
	}
	if id, err := readVarint(r); err != nil || id != 0 {
		return 0, 0, errReply
	}
	n, err := readVarint(r)
	if err != nil || n <= 0 || n > maxReply {
		return 0, 0, errReply
	}
	var v struct {
		Players *struct{ Online, Max int }
	}
	if err := json.NewDecoder(io.LimitReader(r, int64(n))).Decode(&v); err != nil {
		return 0, 0, errReply
	}
	p := v.Players
	if p == nil || p.Online < 0 || p.Online > 100000 || p.Max < 1 || p.Max > 1<<31-1 {
		return 0, 0, errReply
	}
	return p.Online, p.Max, nil
}

func varint(n int) (b []byte) {
	for u := uint32(int32(n)); ; u >>= 7 {
		if u < 128 {
			return append(b, byte(u))
		}
		b = append(b, byte(u)|128)
	}
}

func readVarint(r io.ByteReader) (int, error) {
	var u uint32
	for i := range 5 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		u |= uint32(b&127) << (7 * i)
		if b < 128 {
			return int(int32(u)), nil
		}
	}
	return 0, errReply
}
