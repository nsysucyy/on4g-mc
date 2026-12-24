//go:build live

package disk

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// 真的掛一顆 5 GB 的硬碟寫滿。要 root。
func TestLiveFull(t *testing.T) {
	root := t.TempDir()
	d := New(root, 1, func(n string, a ...string) error { return exec.Command(n, a...).Run() })
	dir, err := d.Create(id, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Command("umount", dir).Run()
	if again, err := d.Mount(id); err != nil || again != dir {
		t.Fatal(again, err)
	}
	f, err := os.Create(filepath.Join(dir, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Fallocate(int(f.Fd()), 0, 0, 4<<30); err != nil {
		t.Fatal("4 GB 應該放得下：", err)
	}
	if err := syscall.Fallocate(int(f.Fd()), 0, 4<<30, 2<<30); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("超過 5 GB 應該寫不下：%v", err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(root, "host"), []byte("ok"), 0o600); err != nil {
		t.Error("主機受影響：", err)
	}
	if err := d.Trash(id); err != nil {
		t.Fatal(err)
	}
	if mounted(dir) {
		t.Error("還掛著")
	}
	if err := d.Untrash(id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Mount(id); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "big")); err != nil || st.Size() < 4<<30 {
		t.Error("拿回來要跟丟掉前一樣：", st, err)
	}
}
