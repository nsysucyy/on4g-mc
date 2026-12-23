package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"on4g-mc/internal/spec"
)

// noise 是平台自己下指令（對時、換名單）時遊戲印的，不是玩家的事。
var rcon = regexp.MustCompile(`^\[[^\]]*\] \[RCON (Listener|Client)[^\]]*\]:? (\[[^\]]*\]: )?(Thread RCON Client \S+ (started|shutting down)|Rcon connection from: \S+)\s*$`)

func noise(l string) bool { return rcon.MatchString(l) }

// console 用 SSE 送出伺服器的輸出：每行一個 JSON 字串；伺服器關機時送 end。
func (s *Web) console(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	body, err := s.api.Logs(ctx, sv.ID, 200)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer body.Close()

	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if noise(sc.Text()) {
				continue
			}
			select {
			case lines <- spec.Clean(sc.Text()):
			case <-ctx.Done():
				return
			}
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	rc.Flush()
	alive, recheck := time.NewTicker(25*time.Second), time.NewTicker(s.cfg.Recheck)
	defer alive.Stop()
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.cfg.Done:
			return
		case l, ok := <-lines:
			if !ok {
				fmt.Fprint(w, "event: end\ndata: 1\n\n")
				rc.Flush()
				return
			}
			b, _ := json.Marshal(l)
			fmt.Fprintf(w, "data: %s\n\n", b)
		case <-alive.C:
			fmt.Fprint(w, ": 還在\n\n")
		case <-recheck.C: // 登出、停權或伺服器被刪，就斷線
			now, ok, err := s.who(r)
			if err != nil || !ok || now.Username != m.Username {
				return
			}
			if _, err := s.may(now, sv.ID, true); err != nil {
				return
			}
			continue
		}
		if rc.Flush() != nil {
			return
		}
	}
}

func (s *Web) command(w http.ResponseWriter, r *http.Request, m me, sv spec.Server) {
	var in struct{ Line string }
	err := decode(w, r, &in)
	out := ""
	if err == nil {
		out, err = s.api.Command(r.Context(), sv.ID, in.Line)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(m.Username, "command", sv.Name, in.Line)
	s.json(w, 200, map[string]string{"output": spec.Clean(out)})
}
