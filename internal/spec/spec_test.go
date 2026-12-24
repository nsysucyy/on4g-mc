package spec

import (
	"slices"
	"strings"
	"testing"
)

func good() Server {
	return Server{ID: "0123456789ab", Name: "create-amy", Owner: "amy", Kind: "forge", Version: "1.20.1",
		MemMB: 6144, DiskGB: 15, CPU: 2, Players: []string{"Amy_1"}}
}

func TestGoodServerPasses(t *testing.T) {
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestJavaTag(t *testing.T) {
	for v, want := range map[string]string{"1.7.10": "java8", "1.12.2": "java8", "1.16.5": "java8",
		"1.17.1": "java17", "1.20.1": "java17", "1.20.4": "java17", "1.20.5": "java21", "1.21.1": "java21", "26.1": "java25"} {
		if got, err := JavaTag(v); err != nil || got != want {
			t.Errorf("%s: got %q %v, want %s", v, got, err, want)
		}
	}
	for _, v := range []string{"", "latest", "1.20.1;rm", "../1", "1.20.1\n", "2.0", "1"} {
		if got, err := JavaTag(v); err == nil {
			t.Errorf("%q 應該被拒絕，卻得到 %s", v, got)
		}
	}
}

func TestValidateName(t *testing.T) {
	for n, ok := range map[string]bool{"amy": true, "create-amy": true, "a1b": true, strings.Repeat("a", 20): true,
		"ab": false, "-amy": false, "amy-": false, "Amy": false, "admin": false, "root": false, "a_b": false, "": false,
		"amy\n": false, "amy.x": false, strings.Repeat("a", 21): false} {
		s := good()
		s.Name = n
		if err := s.Validate(); (err == nil) != ok {
			t.Errorf("%q: %v, 預期可用=%v", n, err, ok)
		}
	}
}

func TestValidateID(t *testing.T) {
	for _, id := range []string{"", "../../etc", "0123456789AB", "0123456789abc", "0123456789a\n"} {
		s := good()
		s.ID = id
		if s.Validate() == nil {
			t.Errorf("%q 應該被拒絕", id)
		}
	}
}

func TestValidatePack(t *testing.T) {
	cases := []struct {
		kind      Kind
		pack, ver string
		ok        bool
	}{
		{"modrinth", "fabulously-optimized", "1.20.1", true},
		{"modrinth", "https://modrinth.com/modpack/x", "1.20.1", true},
		{"modrinth", "", "1.20.1", false},
		{"modrinth", "https://evil.example/modpack/x", "1.20.1", false},
		{"modrinth", "http://modrinth.com/modpack/x", "1.20.1", false},
		{"modrinth", "https://modrinth.com.evil.example/modpack/x", "1.20.1", false},
		{"modrinth", "a\nb", "1.20.1", false},
		{"modrinth", "../data/x.mrpack", "1.20.1", false},
		{"curseforge", "https://www.curseforge.com/minecraft/modpacks/all-the-mods-9", "1.20.1", true},
		{"curseforge", "https://www.curseforge.com/minecraft/modpacks/all-the-mods-9/files/123456", "1.20.1", true},
		{"curseforge", "all-the-mods-9", "1.20.1", false},
		{"curseforge", "https://user@www.curseforge.com/minecraft/modpacks/x", "1.20.1", false},
		{"curseforge", "https://www.curseforge.com/minecraft/modpacks/x", "1.16.5", false},
		{"forge", "extra", "1.20.1", false},
		{"paper", "", "1.20.1", false},
	}
	for _, c := range cases {
		s := good()
		s.Kind, s.Pack, s.Version = c.kind, c.pack, c.ver
		if err := s.Validate(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	s := good()
	s.Kind, s.Pack, s.Version = "curseforge", "https://www.curseforge.com/minecraft/modpacks/x", "1.16.5"
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "1.17") {
		t.Errorf("要說明 CurseForge 支援的版本，得到 %v", err)
	}
}

func TestValidateLimits(t *testing.T) {
	for name, f := range map[string]func(*Server){
		"原版 1023 MB": func(s *Server) { s.Kind, s.MemMB = "vanilla", 1023 },
		"forge 2047": func(s *Server) { s.MemMB = 2047 },
		"硬碟 4 GB":    func(s *Server) { s.DiskGB = 4 },
		"0.4 核":      func(s *Server) { s.CPU = 0.4 },
		"沒有玩家":       func(s *Server) { s.Players = nil },
		"21 個玩家":     func(s *Server) { s.Players = slices.Repeat([]string{"Amy"}, 21) },
		"玩家名有逗號":     func(s *Server) { s.Players = []string{"a,b,c"} },
		"玩家名太短":      func(s *Server) { s.Players = []string{"ab"} },
		"沒有擁有者":      func(s *Server) { s.Owner = "" },
	} {
		s := good()
		f(&s)
		if s.Validate() == nil {
			t.Errorf("%s 應該被拒絕", name)
		}
	}
	s := good()
	s.Kind, s.MemMB, s.DiskGB, s.CPU = "vanilla", 1024, 5, 0.5
	if err := s.Validate(); err != nil {
		t.Errorf("剛好在下限應該可以：%v", err)
	}
	s.Open, s.Players = true, nil
	if err := s.Validate(); err != nil {
		t.Errorf("不用名單時可以不填人：%v", err)
	}
	s.Players = []string{"a,b"}
	if s.Validate() == nil {
		t.Error("不用名單時，填的名字還是要對")
	}
}

func TestEnv(t *testing.T) {
	has := func(env []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !slices.Contains(env, w) {
				t.Errorf("少了 %s：%v", w, env)
			}
		}
	}
	s := good()
	has(s.Env(), "EULA=TRUE", "TYPE=FORGE", "VERSION=1.20.1", "MEMORY=4608M", "ONLINE_MODE=TRUE",
		"ENABLE_WHITELIST=TRUE", "ENFORCE_WHITELIST=TRUE", "WHITELIST=Amy_1", "OPS=Amy_1")
	s.Players = []string{"Amy_1", "Bob"}
	has(s.Env(), "WHITELIST=Amy_1,Bob", "OPS=Amy_1")
	s.Open = true
	has(s.Env(), "ENABLE_WHITELIST=FALSE", "ENFORCE_WHITELIST=FALSE", "OPS=Amy_1", "ONLINE_MODE=TRUE")
	s.Players = nil
	if e := strings.Join(s.Env(), " "); strings.Contains(e, " WHITELIST=") || strings.Contains(e, "OPS=") {
		t.Error("沒有人就不要給名單：", e)
	}
	s.Open, s.Players = false, []string{"Amy_1"}
	s.Kind, s.Pack = "modrinth", "fabulously-optimized"
	has(s.Env(), "TYPE=MODRINTH", "MODRINTH_MODPACK=fabulously-optimized")
	s.Kind, s.Pack = "curseforge", "https://www.curseforge.com/minecraft/modpacks/x"
	has(s.Env(), "TYPE=AUTO_CURSEFORGE", "CF_PAGE_URL=https://www.curseforge.com/minecraft/modpacks/x")
	// 自動處理過的：漏裝的要補、拿掉的不要補回來；作者只發測試版的也要裝得起來
	s.Need, s.Removed = []string{"fabric_api", "athena"}, []string{"mods/a.jar", "mods/b.jar"}
	s.Skip = map[string]string{"mods/b.jar": "b-mod", "mods/a.jar": "a-mod"}
	has(s.Env(), "CF_FORCE_INCLUDE_MODS=fabric-api\nathena", "CF_IGNORE_MISSING_FILES=mods/a.jar\nmods/b.jar",
		"CF_EXCLUDE_MODS=a-mod\nb-mod", "CF_OVERRIDES_EXCLUSIONS=mods/a.jar\nmods/b.jar")
	if e := strings.Join(s.Env(), " "); strings.Contains(e, "CF_DOWNLOADS_REPO") {
		t.Error("沒有要補的檔案就不用給")
	}
	s.Fetch = []Fetch{{SHA1: "aa", Name: "a b.jar"}, {SHA1: "bb", Name: "c.jar"}}
	has(s.Env(), "FETCH=aa a b.jar\nbb c.jar", "CF_DOWNLOADS_REPO=/data/.fetched")
	s.Kind = "modrinth"
	has(s.Env(), "MODRINTH_MODPACK_VERSION_TYPE=alpha+", "MODRINTH_IGNORE_MISSING_FILES=mods/a.jar\nmods/b.jar",
		`MODRINTH_FORCE_INCLUDE_FILES=/(?i)(^|\/)fabric[-_ .]?api/`+"\n"+`/(?i)(^|\/)athena/`,
		`MODRINTH_EXCLUDE_FILES=/(^|\/)mods/a\.jar$/`+"\n"+`/(^|\/)mods/b\.jar$/`, "MODRINTH_OVERRIDES_EXCLUSIONS=mods/a.jar\nmods/b.jar")
	s.Removed = []string{"mods/[x]a,b#c*+1.jar"} // 檔名裡的符號不能變成分隔或萬用字元
	has(s.Env(), `MODRINTH_EXCLUDE_FILES=/(^|\/)mods/\[x\]a.b.c\*\+1\.jar$/`, "MODRINTH_OVERRIDES_EXCLUSIONS=mods/[x]a?b?c?+1.jar")
}

// 鎖定版本：安裝程式只看網址裡的那一個，所以版本要換進網址；使用者貼的網址本來就有寫也一樣。
func TestPinned(t *testing.T) {
	const mr, cf = "https://modrinth.com/modpack/fom", "https://www.curseforge.com/minecraft/modpacks/dawn-craft"
	for _, x := range []struct {
		kind             Kind
		pack, file, want string
	}{
		{Modrinth, mr, "", mr},
		{Modrinth, mr, "HBewlUZs", mr + "/version/HBewlUZs"},
		{Modrinth, mr + "/", "HBewlUZs", mr + "/version/HBewlUZs"},
		{Modrinth, mr + "/version/2.57", "HBewlUZs", mr + "/version/HBewlUZs"},
		{Modrinth, mr + "/version/2.57", "", mr + "/version/2.57"},
		{Modrinth, "fom", "HBewlUZs", mr + "/version/HBewlUZs"},
		{Modrinth, "fom", "", "fom"},
		{CurseForge, cf, "", cf},
		{CurseForge, cf, "7243862", cf + "/files/7243862"},
		{CurseForge, cf + "/files/12", "7243862", cf + "/files/7243862"},
		{Vanilla, "", "", ""},
	} {
		s := good()
		s.Kind, s.Pack, s.File, s.Version = x.kind, x.pack, x.file, "1.20.1"
		if err := s.Validate(); err != nil {
			t.Errorf("%+v：%v", x, err)
		}
		if got := s.Pinned(); got != x.want {
			t.Errorf("%+v 變成 %s", x, got)
		}
		env := strings.Join(s.Env(), "\n") + "\n"
		if x.pack != "" && !strings.Contains(env, "MODRINTH_MODPACK="+x.want+"\n") && !strings.Contains(env, "CF_PAGE_URL="+x.want+"\n") {
			t.Errorf("%+v 沒交給安裝程式", x)
		}
	}
	for _, x := range []struct {
		kind Kind
		pack string
		file string
	}{
		{Modrinth, mr, "7243862"}, {Modrinth, mr, "HBewlUZs\n"}, {Modrinth, mr, "../../ab"}, {Modrinth, mr, "2.57"},
		{CurseForge, cf, "HBewlUZs"}, {CurseForge, cf, "0"}, {CurseForge, cf, "12345678901"}, {Vanilla, "", "HBewlUZs"},
	} {
		s := good()
		s.Kind, s.Pack, s.File = x.kind, x.pack, x.file
		if s.Validate() == nil {
			t.Errorf("%+v 不該過", x)
		}
	}
}
