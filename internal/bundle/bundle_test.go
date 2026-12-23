package bundle

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func put(t *testing.T, dir, name, text string) {
	t.Helper()
	p := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, b []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		m[f.Name] = string(b)
	}
	return m
}

func TestWrite(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	put(t, out, "secret", "主機的祕密")
	put(t, dir, "server.properties", "motd=hi")
	put(t, dir, "world/region/r.0.0.mca", strings.Repeat("x", 100_000))
	put(t, dir, "世界/筆記.txt", "中文檔名")
	put(t, dir, ".rcon-cli.env", "password=abc")
	os.Mkdir(filepath.Join(dir, "mods"), 0o755)
	// 裡面的程式可以亂放檔案，都不能讓我們讀到外面或卡住
	os.Symlink(filepath.Join(out, "secret"), filepath.Join(dir, "a-link"))
	os.Symlink(out, filepath.Join(dir, "a-dir"))
	os.Symlink("../../../../etc/passwd", filepath.Join(dir, "world/up"))
	syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644)
	os.WriteFile(filepath.Join(dir, "locked"), []byte("x"), 0)

	size, err := Size(dir)
	if err != nil || size < 100_000 || size > 101_000 {
		t.Fatal(size, err)
	}
	var b bytes.Buffer
	var last int64
	if err := Write(context.Background(), &b, dir, "one", map[string]string{"怎麼開.txt": "說明"}, func(n int64) { last = n }); err != nil {
		t.Fatal(err)
	}
	m := read(t, b.Bytes())
	if m["one/server.properties"] != "motd=hi" || len(m["one/world/region/r.0.0.mca"]) != 100_000 || m["one/世界/筆記.txt"] != "中文檔名" || m["one/怎麼開.txt"] != "說明" {
		t.Error("內容不對")
	}
	if _, ok := m["one/mods/"]; !ok {
		t.Error("空資料夾也要在")
	}
	for name, text := range m {
		if strings.Contains(text, "祕密") || strings.Contains(text, "root:") || slices.Contains([]string{"one/a-link", "one/a-dir/", "one/pipe", "one/.rcon-cli.env", "one/world/up"}, name) {
			t.Error("不該有 ", name)
		}
	}
	if last != size {
		t.Error("進度最後要到底：", last, size)
	}
}

func TestLimits(t *testing.T) {
	dir := t.TempDir()
	for i := range 30 {
		put(t, dir, strings.Repeat("a", i+1), "")
	}
	defer func(n int) { maxFiles = n }(maxFiles)
	maxFiles = 20
	if _, err := Size(dir); err == nil {
		t.Error("檔案太多要說清楚，不能把主機的記憶體吃光")
	}
	deep := t.TempDir()
	put(t, deep, strings.Repeat("d/", 200)+"f", "")
	if _, err := Size(deep); err == nil {
		t.Error("太深也不行")
	}
}

func TestCancel(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "f", "x")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Write(ctx, io.Discard, dir, "one", nil, func(int64) {}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
