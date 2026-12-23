package doctor

import (
	"archive/zip"
	"bytes"
	"cmp"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

const (
	maxMeta  = 1 << 20  // 模組的描述檔最多讀這麼多
	maxInner = 24 << 20 // 包在裡面的模組，太大的不看
	maxJars  = 2000
)

// shelf 是 mods 資料夾。要用到才打開看，看過就記住。檔案是使用者的，壞掉的跳過。
type shelf struct {
	dir  *os.Root
	list []Mod
	read bool
}

func (s *shelf) names() (out []string) {
	add := func(p string, e os.DirEntry) {
		if e.Type().IsRegular() && strings.HasSuffix(p, ".jar") {
			out = append(out, p)
		}
	}
	for _, e := range s.dirs("mods") {
		p := path.Join("mods", e.Name())
		if add(p, e); e.IsDir() { // 1.12 會多一層版本資料夾
			for _, x := range s.dirs(p) {
				add(path.Join(p, x.Name()), x)
			}
		}
	}
	slices.Sort(out)
	return out[:min(len(out), maxJars)]
}

func (s *shelf) dirs(p string) []os.DirEntry {
	f, err := s.dir.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	l, _ := f.ReadDir(maxJars)
	return l
}

// open 打開一個模組檔給 fn 看。
func (s *shelf) open(p string, fn func(*zip.Reader)) {
	f, err := s.dir.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	if z, err := zip.NewReader(f, st.Size()); err == nil {
		fn(z)
	}
}

func (s *shelf) all() []Mod {
	if !s.read {
		s.read = true
		for _, p := range s.names() {
			m := Mod{File: p}
			s.open(p, func(z *zip.Reader) { m.Name, m.IDs = describe(z, 0) })
			m.Name = cmp.Or(m.Name, path.Base(p))
			s.list = append(s.list, m)
		}
	}
	return s.list
}

func (s *shelf) file(p string) (Mod, bool) {
	p, ok := local(p)
	if !ok {
		return Mod{}, false
	}
	if st, err := s.dir.Lstat(p); err != nil || !st.Mode().IsRegular() {
		return Mod{}, false
	}
	m := Mod{File: p}
	s.open(p, func(z *zip.Reader) { m.Name, m.IDs = describe(z, 0) })
	m.Name = cmp.Or(m.Name, path.Base(p))
	return m, true
}

// id 找模組；自己就是的優先，再來才是包在別人裡面的。
func (s *shelf) id(id string) (Mod, bool) {
	at := -1
	for i, m := range s.all() {
		switch slices.Index(m.IDs, id) {
		case -1:
		case 0:
			return m, true
		default:
			if at < 0 {
				at = i
			}
		}
	}
	if at < 0 {
		return Mod{}, false
	}
	return s.list[at], true
}

// inner 找哪個模組裡面夾帶了這個函式庫。
func (s *shelf) inner(lib string) (m Mod, ok bool) {
	for _, p := range s.names() {
		s.open(p, func(z *zip.Reader) {
			ok = ok || slices.ContainsFunc(z.File, func(f *zip.File) bool {
				return strings.HasPrefix(f.Name, "META-INF/") && strings.HasPrefix(path.Base(f.Name), lib) && strings.HasSuffix(f.Name, ".jar")
			})
		})
		if ok {
			return s.file(p)
		}
	}
	return
}

// class 找程式在哪個模組裡，前面的優先。
func (s *shelf) class(want []string) (Mod, bool) {
	best, file := len(want), ""
	for _, p := range s.names() {
		if best == 0 {
			break
		}
		s.open(p, func(z *zip.Reader) {
			for _, f := range z.File {
				if i := slices.Index(want[:best], f.Name); i >= 0 {
					best, file = i, p
				}
			}
		})
	}
	if file == "" {
		return Mod{}, false
	}
	return s.file(file)
}

var (
	tomlID   = regexp.MustCompile(`^\s*modId\s*=\s*["']([a-z][\w\-]{1,63})["']`)
	tomlName = regexp.MustCompile(`^\s*displayName\s*=\s*["'](.{1,80}?)["']\s*(?:#.*)?$`)
	jsonID   = regexp.MustCompile(`"id"\s*:\s*"([a-z][\w\-]{1,63})"`)
	jsonName = regexp.MustCompile(`"name"\s*:\s*"([^"\\]{1,80})"`)
	oldID    = regexp.MustCompile(`"modid"\s*:\s*"([\w\-]{2,64})"`)
)

// describe 讀出模組的名字和 id，自己的排第一個，後面是包在裡面的。
func describe(z *zip.Reader, depth int) (name string, ids []string) {
	var inner []*zip.File
	for _, f := range z.File {
		switch n := f.Name; {
		case n == "META-INF/mods.toml", n == "META-INF/neoforge.mods.toml":
			in := false
			for l := range strings.Lines(string(content(f, maxMeta))) {
				l = strings.TrimRight(l, "\r\n")
				if t := strings.TrimSpace(l); strings.HasPrefix(t, "[") {
					in = strings.HasPrefix(t, "[[mods]]")
				} else if in {
					if id := first(tomlID, l); id != "" {
						ids = append(ids, id)
					}
					name = cmp.Or(name, first(tomlName, l))
				}
			}
		case n == "fabric.mod.json", n == "quilt.mod.json":
			b := string(content(f, maxMeta))
			if id := first(jsonID, b); id != "" {
				ids = append(ids, id)
			}
			name = cmp.Or(name, first(jsonName, b))
		case n == "mcmod.info":
			b := string(content(f, maxMeta))
			if id := first(oldID, b); id != "" {
				ids = append(ids, id)
			}
			name = cmp.Or(name, first(jsonName, b))
		case (strings.HasPrefix(n, "META-INF/jarjar/") || strings.HasPrefix(n, "META-INF/jars/")) && strings.HasSuffix(n, ".jar"):
			inner = append(inner, f)
		}
	}
	if depth < 2 {
		for _, f := range inner {
			b := content(f, maxInner)
			if x, err := zip.NewReader(bytes.NewReader(b), int64(len(b))); err == nil {
				_, l := describe(x, depth+1)
				ids = append(ids, l...)
			}
		}
	}
	return
}

// content 最多讀 limit；超過的當作沒有。
func content(f *zip.File, limit int64) []byte {
	if f.UncompressedSize64 > uint64(limit) {
		return nil
	}
	r, err := f.Open()
	if err != nil {
		return nil
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil
	}
	return b
}
