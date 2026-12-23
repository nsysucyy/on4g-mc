package doctor

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// jar 做一個假的模組檔。
func jar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n, s := range files {
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(s))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func folder(t *testing.T, files map[string][]byte) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for n, b := range files {
		p := filepath.Join(dir, n)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func forge(id, name string) map[string]string {
	return map[string]string{"META-INF/mods.toml": "modLoader=\"javafml\"\n[[mods]] #x\nmodId = \"" + id + "\" #mandatory\ndisplayName='" + name + "'\n[[dependencies." + id + "]]\nmodId=\"forge\"\n"}
}

func fabric(id, name string) map[string]string {
	return map[string]string{"fabric.mod.json": `{"schemaVersion":1,"id":"` + id + `","name":"` + name + `","depends":{"fabricloader":"*"}}`}
}

func log(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func files(l []Mod) (out []string) {
	for _, m := range l {
		out = append(out, m.File)
	}
	return
}

// testdata 都是 2026-12-23 實際開熱門模組包留下的紀錄。
func TestReal(t *testing.T) {
	window := map[string]string{"toni/missingmodschecker/MissingModsWindow.class": "x"}
	cases := []struct {
		log  string
		mods map[string][]byte
		dead bool
		drop []string
		need []string
	}{
		{"forge-hang.log", map[string][]byte{"mods/citresewn-1.20.1-5.jar": jar(t, forge("citresewn", "CIT Resewn"))}, true, []string{"mods/citresewn-1.20.1-5.jar"}, nil},
		{"forge-dist.log", map[string][]byte{"mods/firstperson-forge-2.2.4-mc1.20.1.jar": jar(t, forge("firstpersonmod", "FirstPersonModel Mod"))}, true, []string{"mods/firstperson-forge-2.2.4-mc1.20.1.jar"}, nil},
		{"fabric-window.log", map[string][]byte{"mods/missingmodschecker.jar": jar(t, window), "mods/a.jar": jar(t, fabric("a", "A"))}, false, []string{"mods/missingmodschecker.jar"}, nil},
		{"forge-window.log", map[string][]byte{"mods/check.jar": jar(t, window)}, false, []string{"mods/check.jar"}, nil},
		{"neoforge-module.log", map[string][]byte{"mods/veil.jar": jar(t, forge("veil", "Veil")), "mods/replay.jar": jar(t, map[string]string{"META-INF/jars/lwjgl-tinyexr-3.3.1.jar": "x"})}, true, []string{"mods/replay.jar"}, nil},
		{"fabric-mixin.log", map[string][]byte{"mods/Palladium.jar": jar(t, fabric("palladium", "Palladium")), "mods/nice.jar": jar(t, fabric("nicerportals", "Nicer Portals")), "mods/comforts.jar": jar(t, fabric("comforts", "Comforts"))}, true, []string{"mods/Palladium.jar"}, nil},
		{"fabric-missing.log", map[string][]byte{"mods/cobblefurnies.jar": jar(t, fabric("cobblefurnies", "CobbleFurnies"))}, true, nil, []string{"athena", "fusion"}},
	}
	for _, c := range cases {
		got := Look(log(t, c.log), folder(t, c.mods), nil, nil)
		if got.Dead != c.dead || !slices.Equal(files(got.Drop), c.drop) || !slices.Equal(got.Need, c.need) {
			t.Errorf("%s：得到 %+v", c.log, got)
		}
		if got.Why == "" || len(got.Lines) == 0 {
			t.Errorf("%s：沒有講原因 %+v", c.log, got)
		}
	}
}

func TestName(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/citresewn-1.20.1-5.jar": jar(t, forge("citresewn", "CIT Resewn"))})
	got := Look(log(t, "forge-hang.log"), r, nil, nil)
	if len(got.Drop) != 1 || got.Drop[0].Name != "CIT Resewn" || !slices.Equal(got.Drop[0].IDs, []string{"citresewn"}) {
		t.Fatalf("%+v", got.Drop)
	}
}

// 檔案已經不在（剛刪掉）就沒有東西可以拿掉，但還是要講是誰。
func TestGoneFile(t *testing.T) {
	got := Look(log(t, "forge-hang.log"), folder(t, nil), nil, nil)
	if len(got.Drop) != 0 || !strings.Contains(got.Why, "CIT Resewn") {
		t.Fatalf("%+v", got)
	}
}

// 這次開機前面的紀錄不算；開好以後的當機也不歸這裡管。
func TestOnlyThisBoot(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/citresewn-1.20.1-5.jar": jar(t, forge("citresewn", "CIT Resewn"))})
	old := log(t, "forge-hang.log")
	if got := Look(old+"[init] Running as uid=9500 gid=9500 with /data as 'x'\n[init] Resolving type\n", r, nil, nil); got.Dead || got.Why != "" || len(got.Drop) > 0 {
		t.Errorf("上次的當機又算了一次：%+v", got)
	}
	if got := Look("[Server thread/INFO] [minecraft/DedicatedServer]: Done (59.983s)! For help, type \"help\"\n"+old[strings.LastIndex(old, "Preparing crash"):], r, nil, nil); got.Dead || len(got.Drop) > 0 {
		t.Errorf("開好以後的當機：%+v", got)
	}
}

const missing = `[main/ERROR] [ne.mi.fm.lo.ModSorter/LOADING]: Missing or unsupported mandatory dependencies:
	Mod ID: 'embeddium', Requested by: 'oculus', Expected range: '[0.3,)', Actual version: '[MISSING]'
	Mod ID: 'geckolib', Requested by: 'zoo', Expected range: '[4,)', Actual version: '4.9'
[main/ERROR] [minecraft/Main]: Failed to start the minecraft server
`

func TestMissing(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/oculus-1.jar": jar(t, forge("oculus", "Oculus")), "mods/zoo.jar": jar(t, forge("zoo", "Zoo"))})
	if got := Look(missing, r, nil, nil); !slices.Equal(got.Need, []string{"embeddium"}) || len(got.Drop) > 0 {
		t.Errorf("第一次先試著補回來：%+v", got)
	}
	// 補過了還是沒有，或是剛剛才因為裝不起來拿掉：靠它的也不能裝
	for i, got := range []Finding{Look(missing, r, []string{"embeddium"}, nil), Look(missing, r, nil, []string{"embeddium"})} {
		if !slices.Equal(files(got.Drop), []string{"mods/oculus-1.jar"}) || len(got.Need) > 0 {
			t.Errorf("%d：%+v", i, got)
		}
	}
}

// Fabric：進入點寫了是哪個模組；它包在別的模組裡面就是外面那個檔案。
func TestEntrypoint(t *testing.T) {
	l := `[12:00:00] [main/ERROR]: Failed to start the minecraft server
java.lang.RuntimeException: Could not execute entrypoint stage 'main' due to errors, provided by 'inner-hud' at 'x.Hud'!
	at net.fabricmc.loader.impl.FabricLoaderImpl.invokeEntrypoints(FabricLoaderImpl.java:403) ~[fabric-loader.jar:?]
Caused by: java.lang.RuntimeException: Cannot load class net.minecraft.class_437 in environment type SERVER
	at x.Hud.<clinit>(Hud.java:1) ~[hud.jar:?]
`
	outer := fabric("outer", "Outer")
	outer["META-INF/jars/inner.jar"] = string(jar(t, fabric("inner-hud", "Inner")))
	r := folder(t, map[string][]byte{"mods/outer.jar": jar(t, outer), "mods/other.jar": jar(t, fabric("other", "Other"))})
	if got := Look(l, r, nil, nil); !slices.Equal(files(got.Drop), []string{"mods/outer.jar"}) {
		t.Errorf("%+v", got)
	}
	// 不是因為少了玩家端的東西：不能亂拿，只講是誰
	other := strings.Replace(l, "Cannot load class net.minecraft.class_437 in environment type SERVER", "config broken", 1)
	if got := Look(other, r, nil, nil); len(got.Drop) > 0 || !strings.Contains(got.Why, "Outer") {
		t.Errorf("%+v", got)
	}
}

// 舊的 mixin 不寫是哪個模組，只寫設定檔的名字。
func TestOldMixin(t *testing.T) {
	l := `[12:00:00] [main/ERROR] [mixin/]: Mixin apply failed cool.mixins.json:GuiMixin -> net.minecraft.world.World
org.spongepowered.asm.mixin.transformer.throwables.MixinTransformerError: An unexpected critical error was encountered
Caused by: java.lang.NoClassDefFoundError: net/minecraft/client/gui/Gui
[12:00:01] [main/ERROR] [minecraft/Main]: Failed to start the minecraft server
`
	r := folder(t, map[string][]byte{"mods/a.jar": jar(t, forge("a", "A")), "mods/cool.jar": jar(t, map[string]string{"cool.mixins.json": "{}"})})
	if got := Look(l, r, nil, nil); !slices.Equal(files(got.Drop), []string{"mods/cool.jar"}) {
		t.Errorf("%+v", got)
	}
}

// 警告很常見，不能因為警告就拿掉模組。
func TestWarnings(t *testing.T) {
	l := `[main/WARN] [mixin/]: Error loading class: net/minecraft/client/MouseHandler (java.lang.RuntimeException: Attempted to load class net/minecraft/client/MouseHandler for invalid dist DEDICATED_SERVER)
[main/WARN] [x/]: oops
java.lang.NoClassDefFoundError: net/minecraft/client/Minecraft
	at a.b.C.d(C.java:1) ~[a.jar:?]
`
	r := folder(t, map[string][]byte{"mods/a.jar": jar(t, map[string]string{"a/b/C.class": "x"})})
	if got := Look(l, r, nil, nil); got.Dead || len(got.Drop) > 0 || got.Why != "" {
		t.Fatalf("%+v", got)
	}
}

// 使用者放的檔案不可信：捷徑、壞掉的壓縮檔、超大的描述檔都不能讓它出事。
func TestHostile(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/bad.jar": []byte("不是壓縮檔"), "mods/citresewn-1.20.1-5.jar": jar(t, map[string]string{"META-INF/mods.toml": strings.Repeat("x", 3<<20)})})
	if err := os.Symlink("/etc/passwd", filepath.Join(r.Name(), "mods/link.jar")); err != nil {
		t.Fatal(err)
	}
	if got := Look(log(t, "forge-hang.log"), r, nil, nil); !slices.Equal(files(got.Drop), []string{"mods/citresewn-1.20.1-5.jar"}) {
		t.Errorf("%+v", got)
	}
	l := "[main/ERROR]: x\nMod File: /data/mods/../../etc/x.jar\nFailure message: X (x) has failed to load correctly\njava.lang.NoClassDefFoundError: net/minecraft/client/A\n"
	if got := Look(l, r, nil, nil); len(got.Drop) > 0 {
		t.Errorf("跑到外面去了：%+v", got)
	}
}
