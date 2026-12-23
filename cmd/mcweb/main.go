// mcweb：mc.onlte.com 的網頁。用一般帳號跑，沒有 Docker 權限，要動伺服器都得請 mcagent。
package main

import (
	"context"
	"errors"
	"log"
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
		Recheck: time.Minute,
	}, db, agentclient.New(env("MC_SOCK", "/run/on4g-mc/agent.sock")),
		sso.New(env("SSO_ME_URL", "http://192.168.8.1:8088/api/internal/sso-me")))

	go func() {
		for t := time.NewTicker(30 * time.Second); ; {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.Enforce(ctx)
			}
		}
	}()
	srv := &http.Server{Addr: env("MC_BIND", "192.168.8.200:8013"), Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	log.Print("mcweb 就緒 ", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Print(err)
		db.Close()
		os.Exit(1)
	}
}
