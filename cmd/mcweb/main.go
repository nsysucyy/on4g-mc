// mcweb：mc.onlte.com 的網頁。用一般帳號跑，沒有 Docker 權限，要動伺服器都得請 mcagent。
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/sso"
	"on4g-mc/internal/store"
	"on4g-mc/internal/web"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	log.SetFlags(0) // 時間由 journald 記
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(env("MC_DB", "/var/lib/on4g-mc/web/mc.sqlite"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	h := web.New(web.Config{
		Origin:  env("MC_ORIGIN", "https://mc.onlte.com"),
		Allow:   strings.Split(env("MC_ALLOW", "192.168.8.1,192.168.8.200,127.0.0.1"), ","),
		Outbox:  env("MC_OUTBOX", "/var/lib/on4g-mc/outbox"),
		Recheck: 25 * time.Second, // 加上身分快取 30 秒，登出後一分鐘內會斷
		Wait:    10 * time.Second,
		Done:    ctx.Done(),
	}, db, agentclient.New(env("MC_SOCK", "/run/on4g-mc/agent.sock")),
		sso.New(env("SSO_ME_URL", "http://192.168.8.1:8088/api/internal/sso-me")))

	go func() {
		for ctx.Err() == nil && !h.Sample(ctx, time.Now()) { // 剛開機時主機程式可能還沒好
			time.Sleep(time.Second)
		}
		for t := time.NewTicker(30 * time.Second); ; {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.Enforce(ctx)
				h.Sample(ctx, time.Now())
			}
		}
	}()
	srv := &http.Server{Addr: env("MC_BIND", "192.168.8.200:8013"), Handler: h, ReadHeaderTimeout: 10 * time.Second}
	closed := make(chan bool)
	go func() { // 做到一半的事（例如建立伺服器）先做完再結束
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		srv.Shutdown(c)
		close(closed)
	}()
	door, err := net.Listen("tcp", env("MC_DOOR", "127.0.0.1:25571")) // 休眠的伺服器，分流器會把人送來這裡
	if err != nil {
		log.Fatal("門口開不起來：", err)
	}
	go h.Door().Serve(ctx, door)
	log.Print("mcweb 就緒 ", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Print(err)
		db.Close()
		os.Exit(1)
	}
	<-closed
}
