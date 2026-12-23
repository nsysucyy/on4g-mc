package agent

import (
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"on4g-mc/internal/dock"
	"on4g-mc/internal/doctor"
	"on4g-mc/internal/spec"
)

const (
	maxUpload = 100 << 20 // Cloudflare 一次最多就是 100 MB
	maxList   = 2000
)

// folder 打開這台的資料夾。之後的動作都經過 os.Root，使用者放的捷徑也帶不出去。
func (a *Agent) folder(id, p string) (*os.Root, string, error) {
	if err := a.has(id); err != nil {
		return nil, "", err
	}
	p = path.Clean("/" + p)[1:]
	if p == "" {
		p = "."
	}
	if !filepath.IsLocal(p) || strings.ContainsRune(p, 0) || strings.HasPrefix(p, ".rcon-cli") {
		return nil, "", spec.Say("不能動這個檔案")
	}
	dir, err := a.k.Mount(id)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(dir)
	return root, p, err
}

func explain(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return spec.Say("找不到，可能已經被刪掉或搬走")
	case errors.Is(err, syscall.ENOSPC):
		return spec.Say("這台的硬碟滿了")
	case errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR), errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENAMETOOLONG):
		return spec.Say("不能動這個檔案")
	}
	return err
}

func (a *Agent) Files(id, p string) (out []spec.File, err error) {
	root, p, err := a.folder(id, p)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, explain(err)
	}
	defer d.Close()
	l, err := d.ReadDir(maxList)
	if err != nil && err != io.EOF {
		return nil, explain(err)
	}
	out = []spec.File{}
	for _, e := range l {
		st, err := e.Info()
		if err != nil || !e.IsDir() && !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".rcon-cli") {
			continue
		}
		f := spec.File{Name: e.Name(), Dir: e.IsDir(), At: st.ModTime().Unix()}
		if !f.Dir {
			f.Size = st.Size()
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(x, y spec.File) int {
		if x.Dir != y.Dir {
			if x.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	return out, nil
}

// PutFile 收一個檔案。寫完才換上去，傳到一半斷線不會留下壞掉的模組。
func (a *Agent) PutFile(id, p string, in io.Reader) error {
	root, p, err := a.folder(id, p)
	if err != nil {
		return err
	}
	defer root.Close()
	if st, err := root.Lstat(p); err == nil && !st.Mode().IsRegular() {
		return spec.Say("那裡已經有同名的資料夾")
	}
	tmp := path.Join(path.Dir(p), ".upload-"+rand.Text()[:12])
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return explain(err)
	}
	defer root.Remove(tmp)
	n, err := io.Copy(f, io.LimitReader(in, maxUpload+1))
	if err == nil && n > maxUpload {
		err = spec.Say("一個檔案最多 100 MB")
	}
	if err == nil && os.Geteuid() == 0 {
		err = f.Chown(dock.UID, dock.UID)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return explain(err)
	}
	if err := root.Rename(tmp, p); err != nil {
		return explain(err)
	}
	return a.removed(id, p, "", false)
}

// removed 記下模組包裡被刪掉的檔案，下次開機安裝程式才不會補回來。
func (a *Agent) removed(id, p, slug string, gone bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.get(id)
	if err != nil || r.Server.Kind != spec.Modrinth && r.Server.Kind != spec.CurseForge || slices.Contains(r.Server.Removed, p) == gone {
		return err
	}
	if gone {
		r.Server.Removed = append(slices.Clone(r.Server.Removed), p)
		r.skip(p, slug)
	} else {
		r.Server.Removed = slices.DeleteFunc(slices.Clone(r.Server.Removed), func(x string) bool { return x == p })
		r.Dropped = slices.DeleteFunc(slices.Clone(r.Dropped), func(m doctor.Mod) bool { return m.File == p })
		r.skip(p, "")
	}
	r.Stale = true
	return a.save()
}

// skip 記下這個檔案在 CurseForge 上的名字，空的是忘掉。每次都換新的 map，舊的可能正在被別人讀。
func (r *record) skip(p, slug string) {
	m := maps.Clone(r.Server.Skip)
	if m == nil {
		m = map[string]string{}
	}
	if delete(m, p); slug != "" {
		m[p] = slug
	}
	r.Server.Skip = m
}

// RemoveFile 刪一個檔案；資料夾要是空的。
func (a *Agent) RemoveFile(id, p string) error {
	root, p, err := a.folder(id, p)
	if err != nil {
		return err
	}
	defer root.Close()
	if p == "." {
		return spec.Say("不能動這個檔案")
	}
	mod, _ := doctor.Read(root, p)
	if err := root.Remove(p); errors.Is(err, syscall.ENOTEMPTY) {
		return spec.Say("資料夾裡還有東西，先刪裡面的")
	} else if err != nil {
		return explain(err)
	}
	return a.removed(id, p, mod.Slug, true)
}
