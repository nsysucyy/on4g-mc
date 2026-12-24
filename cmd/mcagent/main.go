// mcagent：唯一能操作 Docker 的程式（等於 root）。只在 unix socket 上聽，不碰網路。
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"on4g-mc/internal/agent"
	"on4g-mc/internal/disk"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/mcping"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return errors.New(name + "：" + strings.TrimSpace(string(out)) + "（" + err.Error() + "）")
	}
	return nil
}

func main() {
	log.SetFlags(0) // 時間由 journald 記
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 服務設定擋住網路的話，問人數、連線測試、休眠都會默默不動，不如直接不啟動
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		log.Fatal("不能開網路連線，檢查服務檔的 RestrictAddressFamilies：", err)
	}
	syscall.Close(fd)

	root := env("MC_ROOT", "/var/lib/on4g-mc/agent")
	pool, _ := strconv.Atoi(os.Getenv("MC_POOL_MB"))
	reserve, err := strconv.Atoi(env("MC_RESERVE_GB", "20"))
	if err != nil {
		log.Fatal("MC_RESERVE_GB 要是數字")
	}
	idle, err := strconv.Atoi(env("MC_IDLE_MINUTES", "20"))
	if err != nil {
		log.Fatal("MC_IDLE_MINUTES 要是數字")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		log.Fatal(err)
	}
	cfg := agent.Config{Root: root, PoolMB: pool, Ping: mcping.Ping, Waker: env("MC_WAKER", "127.0.0.1:25571"), Idle: time.Duration(idle) * time.Minute, Router: env("MC_ROUTER", "127.0.0.1:25570"), Routes: env("MC_ROUTES", "/var/lib/on4g-mc/routes/routes.json")}
	// 不等它做完：兩個服務一起重啟時，mc-router 要等 mcagent 停好才會開，等它就會互等到逾時（5 分鐘）
	if reload := strings.Fields(env("MC_RELOAD", "systemctl reload --no-block on4g-mc-router")); reload[0] != "none" {
		cfg.Reload = func() error { return run(reload[0], reload[1:]...) }
	}
	a, err := agent.New(ctx, cfg, dock.New(env("MC_DOCKER", "/var/run/docker.sock")), disk.New(root, reserve, run))
	if err != nil {
		log.Fatal(err)
	}
	ln, err := agent.Listen(env("MC_SOCK", "/run/on4g-mc/agent.sock"))
	if err != nil {
		log.Fatal(err)
	}
	go a.Run(ctx)
	// BaseContext：要結束時，開著的主控台會自己斷；建立、開關機不受影響，會先做完
	srv := &http.Server{Handler: agent.Handler(a), BaseContext: func(net.Listener) context.Context { return ctx }}
	closed := make(chan bool)
	go func() { // 遊戲容器繼續跑，不受影響
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		srv.Shutdown(c)
		a.Drain()
		close(closed)
	}()
	log.Printf("mcagent 就緒，遊戲可用記憶體 %d MB", pool)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-closed
}
