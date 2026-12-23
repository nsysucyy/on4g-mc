// Package bundle 把一台伺服器的檔案壓成一個 zip，也能把世界解回去。
// 檔案是使用者的程式寫的，什麼都可能放：只收一般檔案和資料夾，而且絕不離開那個資料夾。
package bundle

import (
	"archive/zip"
	"compress/flate"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"on4g-mc/internal/spec"
)

const maxDepth = 64

var maxFiles = 200_000 // zip 的目錄要放在記憶體裡

// skip 是容器自己的遠端控制設定，離開這台主機就沒有用，裡面有密碼。
var skip = map[string]bool{".rcon-cli.env": true, ".rcon-cli.yaml": true, "lost+found": true}

// 這些已經壓過了，再壓只是浪費時間。
var packed = map[string]bool{".mca": true, ".mcr": true, ".mcc": true, ".jar": true, ".zip": true, ".gz": true, ".png": true, ".ogg": true, ".jpg": true, ".mrpack": true, ".7z": true, ".xz": true, ".zst": true}

// walk 走過每個檔案。only 有給的話，最上層只看這幾個資料夾。
func walk(root *os.Root, dir string, only []string, depth int, left *int, f func(name string, e fs.DirEntry) error) error {
	if depth > maxDepth {
		return spec.Say("資料夾太多層，沒辦法打包")
	}
	d, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		l, err := d.ReadDir(512)
		for _, e := range l {
			if *left--; *left < 0 {
				return spec.Say("檔案太多，沒辦法打包")
			}
			name := path.Join(dir, e.Name())
			if !e.IsDir() && !e.Type().IsRegular() || depth == 0 && (skip[e.Name()] || len(only) > 0 && !slices.Contains(only, e.Name())) {
				continue
			}
			if err := f(name, e); err != nil {
				return err
			}
			if e.IsDir() {
				if err := walk(root, name, only, depth+1, left, f); err != nil && !gone(err) {
					return err
				}
			}
		}
		if err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// gone 是走到一半檔案被刪掉或換掉，跳過就好。
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR)
}

// Size 先算總共多大。
func Size(dir string, only ...string) (n int64, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	left := maxFiles
	err = walk(root, ".", only, 0, &left, func(_ string, e fs.DirEntry) error {
		if st, err := e.Info(); err == nil && !e.IsDir() {
			n += st.Size()
		}
		return nil
	})
	return n, err
}

// Write 把 dir 的內容放進 zip 的 prefix 資料夾，only 有給的話最上層只放這幾個，extra 是另外加的文字檔。
func Write(ctx context.Context, w io.Writer, dir, prefix string, only []string, extra map[string]string, progress func(done int64)) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	z := zip.NewWriter(w)
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestSpeed) })
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		f, err := z.Create(path.Join(prefix, name))
		if err == nil {
			_, err = io.WriteString(f, extra[name])
		}
		if err != nil {
			return err
		}
	}
	var done int64
	left := maxFiles
	err = walk(root, ".", only, 0, &left, func(name string, e fs.DirEntry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.IsDir() {
			_, err := z.Create(path.Join(prefix, name) + "/")
			return err
		}
		if _, ok := extra[name]; ok {
			return nil
		}
		// O_NONBLOCK：剛好被換成管道檔時才不會卡住
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if gone(err) {
			return nil
		} else if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			return err
		}
		h, err := zip.FileInfoHeader(st)
		if err != nil {
			return err
		}
		h.Name, h.Method = path.Join(prefix, name), zip.Deflate
		if packed[strings.ToLower(path.Ext(name))] {
			h.Method = zip.Store
		}
		out, err := z.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, reader(func(b []byte) (int, error) {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			n, err := f.Read(b)
			done += int64(n)
			progress(done)
			return n, err
		}))
		return err
	})
	if err != nil {
		return err
	}
	return z.Close()
}

type reader func([]byte) (int, error)

func (r reader) Read(b []byte) (int, error) { return r(b) }
