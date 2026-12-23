package doctor

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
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
	maxFind  = 50000
)

// shelf 是 mods 資料夾。要用到才打開看，看過就記住。檔案是使用者的，壞掉的跳過。
type shelf struct {
	dir  *os.Root
	list []Mod
	read bool
	seen map[string]bool // has 查過的
}

// Read 讀一個模組檔的名字和 id。
func Read(dir *os.Root, p string) (Mod, bool) { return (&shelf{dir: dir}).file(p) }

// load 填上名字、id 和 CurseForge 上的名字。
func (s *shelf) load(m *Mod) {
	s.open(m.File, func(z *zip.Reader) {
		m.Name, m.IDs = describe(z, 0)
		m.deps = requires(z)
		for _, f := range z.File {
			switch f.Name {
			case "META-INF/mods.toml", "META-INF/neoforge.mods.toml", "fabric.mod.json", "quilt.mod.json", "mcmod.info":
				m.Slug = cmp.Or(m.Slug, first(pageRe, strings.ReplaceAll(string(content(f, maxMeta)), `\/`, "/")))
			}
		}
	})
	if m.Slug == "" && len(m.IDs) > 0 {
		m.Slug = strings.ReplaceAll(m.IDs[0], "_", "-")
	}
	m.Name = cmp.Or(m.Name, path.Base(m.File))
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
			s.load(&m)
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
	s.load(&m)
	return m, true
}

// find 找 mods 以外叫這個名字的檔案。遊戲的程式和世界的地形檔很多，不看。
func (s *shelf) find(name string) (out []Mod) {
	n := 0
	fs.WalkDir(s.dir.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if n++; n > maxFind {
			return fs.SkipAll
		}
		switch {
		case err != nil:
			return nil
		case e.IsDir() && (strings.Count(p, "/") > 6 || slices.Contains([]string{"mods", "libraries", "logs", "region", "entities", "poi"}, e.Name())):
			return fs.SkipDir
		case e.Type().IsRegular() && e.Name() == name:
			out = append(out, Mod{File: p, Name: name})
		}
		return nil
	})
	return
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

// has：有沒有哪個模組（或包在它裡面的）有這個檔案。
func (s *shelf) has(name string) bool {
	if v, ok := s.seen[name]; ok {
		return v
	}
	var in func(z *zip.Reader, depth int) bool
	in = func(z *zip.Reader, depth int) bool {
		return slices.ContainsFunc(z.File, func(f *zip.File) bool {
			if f.Name == name {
				return true
			}
			if depth > 2 || !strings.HasPrefix(f.Name, "META-INF/") || !strings.HasSuffix(f.Name, ".jar") {
				return false
			}
			b := content(f, maxInner)
			x, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
			return err == nil && in(x, depth+1)
		})
	}
	found := false
	for _, p := range s.names() {
		if found = found || s.scan(p, func(z *zip.Reader) bool { return in(z, 0) }); found {
			break
		}
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[name] = found
	return found
}

func (s *shelf) scan(p string, fn func(*zip.Reader) bool) (ok bool) {
	s.open(p, func(z *zip.Reader) { ok = fn(z) })
	return
}

// mute 是語言檔空白的模組。
func (s *shelf) mute() (out []Mod) {
	for _, p := range s.names() {
		if s.scan(p, func(z *zip.Reader) bool {
			return slices.ContainsFunc(z.File, func(f *zip.File) bool {
				return strings.HasPrefix(f.Name, "assets/") && strings.HasSuffix(f.Name, "/lang/en_us.json") && f.UncompressedSize64 < 64 && len(bytes.TrimSpace(content(f, 64))) == 0
			})
		}) {
			if m, ok := s.file(p); ok {
				out = append(out, m)
			}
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
	pageRe   = regexp.MustCompile(`curseforge\.com/minecraft/mc-mods/([a-z0-9][a-z0-9\-]{1,99})`)
	tomlID   = regexp.MustCompile(`^\s*modId\s*=\s*["']([a-z][\w\-]{1,63})["']`)
	tomlOpt  = regexp.MustCompile(`^\s*(?:mandatory\s*=\s*false|type\s*=\s*["'](?:optional|incompatible|discouraged)["'])`)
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

// requires 是一定要有的其他模組。看不懂的寧可當作需要。
func requires(z *zip.Reader) (out []string) {
	for _, f := range z.File {
		switch f.Name {
		case "META-INF/mods.toml", "META-INF/neoforge.mods.toml":
			id, must := "", true
			add := func() {
				if id != "" && must {
					out = append(out, id)
				}
				id, must = "", true
			}
			in := false
			for l := range strings.Lines(string(content(f, maxMeta))) {
				if t := strings.TrimSpace(l); strings.HasPrefix(t, "[") {
					add()
					in = strings.HasPrefix(t, "[[dependencies")
				} else if in {
					id = cmp.Or(id, first(tomlID, strings.TrimRight(l, "\r\n")))
					must = must && !tomlOpt.MatchString(l)
				}
			}
			add()
		case "fabric.mod.json":
			var v struct {
				Depends map[string]any `json:"depends"`
			}
			json.Unmarshal(content(f, maxMeta), &v)
			out = append(out, slices.Sorted(maps.Keys(v.Depends))...)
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
