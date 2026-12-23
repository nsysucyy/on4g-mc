package bundle

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Worlds 找出最上層的世界資料夾：裡面有 level.dat 的就是。
func Worlds(dir string) (out []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return worlds(root)
}

func worlds(root *os.Root) (out []string, err error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	l, err := d.ReadDir(-1)
	for _, e := range l {
		if !e.IsDir() {
			continue
		}
		if st, err := root.Lstat(path.Join(e.Name(), "level.dat")); err == nil && st.Mode().IsRegular() {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out, err
}

// Check 把整個壓縮檔讀一遍，確定每個檔案都沒壞；size 是解開後的大小。
func Check(ctx context.Context, src string) (size int64, err error) {
	z, err := zip.OpenReader(src)
	if err != nil {
		return 0, err
	}
	defer z.Close()
	for _, f := range z.File {
		if err := unpack(ctx, f, io.Discard, func(n int) { size += int64(n) }); err != nil {
			return 0, err
		}
	}
	return size, nil
}

func unpack(ctx context.Context, f *zip.File, w io.Writer, progress func(n int)) error {
	r, err := f.Open()
	if err != nil {
		return fmt.Errorf("%s：%w", f.Name, err)
	}
	defer r.Close()
	_, err = io.Copy(w, reader(func(b []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := r.Read(b) // 讀到最後會核對 CRC
		progress(n)
		return n, err
	}))
	if err != nil {
		return fmt.Errorf("%s：%w", f.Name, err)
	}
	return nil
}

// Restore 把 dir 裡現在的世界刪掉，換成 src 裡的。其他檔案不動。做到一半斷掉的話，從頭再做一次就好。
// 檔案的主人設成 uid，-1 是不改。
func Restore(ctx context.Context, src, dir string, uid int, progress func(done int64)) error {
	z, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer z.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	old, err := worlds(root)
	if err != nil {
		return err
	}
	for _, f := range z.File { // 先全部看過一遍，沒問題才動手
		name := strings.TrimSuffix(f.Name, "/")
		if !filepath.IsLocal(name) || path.Clean(name) != name || name == "." {
			return errors.New("壓縮檔裡的路徑不對：" + f.Name)
		}
		top, _, _ := strings.Cut(name, "/")
		if !slices.Contains(old, top) {
			old = append(old, top)
		}
	}
	for _, name := range old {
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	}
	var done int64
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if strings.HasSuffix(f.Name, "/") { // Write 一定先寫資料夾、再寫裡面的東西
			err = root.Mkdir(name, 0o755)
		} else {
			err = save(ctx, root, name, f, func(n int) { done += int64(n); progress(done) })
		}
		if err == nil && uid >= 0 {
			err = root.Chown(name, uid, uid)
		}
		if err != nil {
			return err
		}
	}
	syscall.Sync() // 接下來會把「還原中」的記號拿掉，內容要先真的寫進硬碟
	return nil
}

func save(ctx context.Context, root *os.Root, name string, f *zip.File, progress func(n int)) error {
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	err = unpack(ctx, f, out, progress)
	if e := out.Close(); err == nil {
		err = e
	}
	return err
}
