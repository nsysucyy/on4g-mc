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
	if err := Write(context.Background(), &b, dir, "one", nil, map[string]string{"怎麼開.txt": "說明"}, func(n int64) { last = n }); err != nil {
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
	if err := Write(ctx, io.Discard, dir, "one", nil, nil, func(int64) {}); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

// 只收世界、還原回去要一模一樣；世界以外的東西不碰。
func TestWorlds(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	put(t, out, "level.dat", "別的地方")
	put(t, dir, "server.properties", "a=b")
	put(t, dir, "world/level.dat", "世界")
	put(t, dir, "world/region/r.0.0.mca", strings.Repeat("x", 50_000))
	put(t, dir, "world/DIM-1/a\\b.txt", "怪名字")
	put(t, dir, "mods/a.jar", "模組")
	put(t, dir, "backup/world/level.dat", "太深了，不算")
	put(t, dir, "level.dat", "不是資料夾")
	os.MkdirAll(filepath.Join(dir, "world/empty"), 0o755)
	os.Symlink(out, filepath.Join(dir, "a-link"))
	os.MkdirAll(filepath.Join(dir, "fake/level.dat"), 0o755)

	tops, err := Worlds(dir)
	if err != nil || !slices.Equal(tops, []string{"world"}) {
		t.Fatal(tops, err)
	}
	if n, err := Size(dir, tops...); err != nil || n != int64(50_000+len("世界")+len("怪名字")) {
		t.Fatal(n, err)
	}
	src := filepath.Join(t.TempDir(), "w.zip")
	f, _ := os.Create(src)
	if err := Write(context.Background(), f, dir, "", tops, nil, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if n, err := Check(context.Background(), src); err != nil || n != int64(50_000+len("世界")+len("怪名字")) {
		t.Fatal(n, err)
	}

	// 還原：現在的世界整個換掉，其他檔案不動
	put(t, dir, "world/new.txt", "後來才有的")
	put(t, dir, "world/level.dat", "壞掉的世界")
	put(t, dir, "other/level.dat", "後來多出來的世界")
	var last int64
	if err := Restore(context.Background(), src, dir, -1, func(n int64) { last = n }); err != nil {
		t.Fatal(err)
	}
	get := func(name string) string { b, _ := os.ReadFile(filepath.Join(dir, name)); return string(b) }
	if get("world/level.dat") != "世界" || len(get("world/region/r.0.0.mca")) != 50_000 || get("world/DIM-1/a\\b.txt") != "怪名字" {
		t.Error("內容不對")
	}
	if get("world/new.txt") != "" || get("other/level.dat") != "" {
		t.Error("舊世界沒有清乾淨")
	}
	if get("mods/a.jar") != "模組" || get("server.properties") != "a=b" || get("level.dat") != "不是資料夾" {
		t.Error("動到世界以外的東西")
	}
	if st, err := os.Stat(filepath.Join(dir, "world/empty")); err != nil || !st.IsDir() || last < 50_000 {
		t.Error("少了空資料夾，或進度沒動 ", last)
	}

	// 使用者的程式把世界換成捷徑，也不能寫到外面
	os.RemoveAll(filepath.Join(dir, "world"))
	os.Symlink(out, filepath.Join(dir, "world"))
	if err := Restore(context.Background(), src, dir, -1, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "level.dat")); string(b) != "別的地方" || get("world/level.dat") != "世界" {
		t.Error("寫到外面去了")
	}

	// 壞掉的備份要先發現，不能動到世界
	b, _ := os.ReadFile(src)
	i := bytes.Index(b, []byte("xxxxxxxx"))
	b[i+100] = 'y'
	os.WriteFile(src, b, 0o600)
	if _, err := Check(context.Background(), src); err == nil {
		t.Error("沒發現備份壞掉")
	}
}

// 路徑跑到外面的壓縮檔不解。
func TestRestoreStaysInside(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "in/world/level.dat", "原本")
	src := filepath.Join(dir, "bad.zip")
	f, _ := os.Create(src)
	z := zip.NewWriter(f)
	w, _ := z.Create("../out.txt")
	w.Write([]byte("x"))
	z.Close()
	f.Close()
	if Restore(context.Background(), src, filepath.Join(dir, "in"), -1, func(int64) {}) == nil {
		t.Error("應該要拒絕")
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); err == nil {
		t.Error("寫到外面去了")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "in/world/level.dat")); string(b) != "原本" {
		t.Error("不能解的時候世界要還在")
	}
}
