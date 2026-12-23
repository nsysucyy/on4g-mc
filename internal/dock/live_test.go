//go:build live

package dock

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// 真的開一台原版伺服器。要有 Docker 和 root。
func TestLiveVanilla(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	c := New("/var/run/docker.sock")
	if err := c.EnsureNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureNetwork(ctx); err != nil {
		t.Fatal("第二次要沒事：", err)
	}
	sv := server()
	sv.Kind, sv.MemMB = "vanilla", 2048
	dir := t.TempDir()
	os.Chown(dir, UID, UID)
	c.Remove(ctx, sv.ID)
	if err := c.Create(ctx, sv, "10.231.0.10", dir); err != nil {
		t.Fatal(err)
	}
	defer c.Remove(context.Background(), sv.ID)
	if i, err := c.Inspect(ctx, sv.ID); err != nil || !i.Exists || i.Running {
		t.Fatalf("%+v %v", i, err)
	}
	if err := c.Start(ctx, sv.ID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(2 * time.Second) {
		i, err := c.Inspect(ctx, sv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if i.Health == "healthy" {
			break
		}
		if !i.Running || time.Now().After(deadline) {
			r, _ := c.Logs(ctx, sv.ID, 40, false)
			b, _ := io.ReadAll(r)
			t.Fatalf("沒有開起來 %+v\n%s", i, b)
		}
	}
	if out, err := c.Command(ctx, sv.ID, "list"); err != nil || !strings.Contains(out, "players online") {
		t.Errorf("%q %v", out, err)
	}
	if out, err := c.exec(ctx, sv.ID, []string{"id", "-u"}); err != nil || strings.TrimSpace(out) != "9500" {
		t.Errorf("執行身分 %q %v", out, err)
	}
	if u, err := c.Stats(ctx, sv.ID); err != nil || u.MemMB < 200 || u.Rx == 0 {
		t.Errorf("%+v %v", u, err)
	}
	if out, err := c.exec(ctx, sv.ID, []string{"sh", "-c", "touch /var/tmp/x || touch /home/minecraft/x || touch /etc/x"}); err == nil {
		t.Errorf("/data 和 /tmp 以外不能寫：%q", out)
	}
	if err := c.Stop(ctx, sv.ID); err != nil {
		t.Fatal(err)
	}
	if i, _ := c.Inspect(ctx, sv.ID); i.Running || i.ExitCode != 0 || i.OOM {
		t.Errorf("正常關機後 %+v", i)
	}
	if err := c.Remove(ctx, sv.ID); err != nil {
		t.Fatal(err)
	}
	if i, err := c.Inspect(ctx, sv.ID); err != nil || i.Exists {
		t.Errorf("%+v %v", i, err)
	}
}
