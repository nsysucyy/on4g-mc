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
		// 少了 FTB Library、Balm：靠它們的兩個都不可能載入；FTB Quests 不相干
		{"fabric-nolib.log", map[string][]byte{"mods/certain.jar": jar(t, fabric("certain_questing_additions", "Certain Questing Additions")), "mods/netherportalfix-fabric-1.20-13.0.2.jar": jar(t, fabric("netherportalfix", "NetherPortalFix")), "mods/quests.jar": jar(t, fabric("ftbquests", "FTB Quests"))}, true, []string{"mods/certain.jar", "mods/netherportalfix-fabric-1.20-13.0.2.jar"}, nil},
		{"fabric-lang.log", map[string][]byte{"mods/freeze.jar": jar(t, map[string]string{"assets/example_mod/lang/en_us.json": ""}), "mods/fine.jar": jar(t, map[string]string{"assets/fine/lang/en_us.json": "{}"})}, true, []string{"mods/freeze.jar"}, nil},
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

// 少的東西其實有裝（可能包在別的模組裡），那就是別的毛病，不能拿掉。
func TestLibraryPresent(t *testing.T) {
	lib := jar(t, map[string]string{"dev/ftb/mods/ftblibrary/config/ui/EditConfigScreen.class": "x", "net/blay09/mods/balm/api/Balm.class": "x"})
	for name, m := range map[string][]byte{"直接裝": lib, "包在裡面": jar(t, map[string]string{"META-INF/jars/lib.jar": string(lib)})} {
		got := Look(log(t, "fabric-nolib.log"), folder(t, map[string][]byte{"mods/certain.jar": jar(t, fabric("certain_questing_additions", "Certain Questing Additions")), "mods/lib.jar": m}), nil, nil)
		if len(got.Drop) != 0 || !strings.Contains(got.Why, "Certain Questing Additions") {
			t.Errorf("%s：%+v", name, got)
		}
	}
}

// 沒寫是哪個模組，但當掉的原因是少了沒裝的東西。沒讓遊戲當掉的錯誤不算。
func TestFatalMissing(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/shop-1.jar": jar(t, map[string]string{"cool/shop/Shop.class": "x"}), "mods/jei-2.jar": jar(t, map[string]string{"cool/jei/Plugin.class": "x"})})
	l := `[12:00:00] [main/ERROR] [jei/]: 外掛載入失敗，跳過
java.lang.NoClassDefFoundError: some/other/Thing
	at cool.jei.Plugin.load(Plugin.java:1) ~[jei-2.jar%23700!/:?] {}
[12:00:01] [main/ERROR] [minecraft/Main]: Failed to start the minecraft server
java.lang.NoClassDefFoundError: big/library/Api
	at cool.shop.Shop.start(Shop.java:5) ~[shop-1.jar%23683!/:?] {re:mixin}
	at net.minecraft.server.Main.main(Main.java:1) ~[server.jar%2355!/:?] {}
`
	if got := Look(l, r, nil, nil); !slices.Equal(files(got.Drop), []string{"mods/shop-1.jar"}) || !got.Drop[0].Short {
		t.Errorf("%+v", got)
	}
}

// 記憶體爆掉會讓很多模組跟著出錯，不能怪它們；而且程式常常卡著不結束。
func TestMemory(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/hud.jar": jar(t, forge("hud", "HUD"))})
	l := `[12:00:00] [Worker-Main-3/ERROR] [minecraft/Util]: Caught exception in thread Worker-Main-3
java.lang.OutOfMemoryError: Java heap space
	at cool.hud.Hud.load(Hud.java:1) ~[hud.jar%23700!/:?] {}
[12:00:01] [modloading-worker-0/ERROR] [x/]: Failed to create mod instance. ModID: hud, class cool.hud.Hud
java.lang.NoClassDefFoundError: net/minecraft/client/Minecraft
`
	if got := Look(l, r, nil, nil); !got.Dead || !Dead(l) || len(got.Drop) != 0 || !strings.Contains(got.Why, "記憶體不夠") || len(got.Lines) == 0 {
		t.Errorf("%+v", got)
	}
}

// 點名了是誰，但看不出是玩家電腦專用的：只當最後一招的候選。有別的模組靠它的不行，拿掉會倒一片。
func TestBroken(t *testing.T) {
	pe := forge("particle_effects", "Particle Effects")
	alone := map[string][]byte{"mods/pe.jar": jar(t, pe), "mods/other.jar": jar(t, forge("other", "Other"))}
	got := Look(log(t, "forge-deferred.log"), folder(t, alone), nil, nil)
	if !got.Dead || len(got.Drop) != 0 || !slices.Equal(files(got.Broken), []string{"mods/pe.jar"}) || !strings.Contains(got.Why, "Particle Effects") {
		t.Errorf("%+v", got)
	}
	toml := func(more string) map[string]string {
		m := forge("addon", "Addon")
		m["META-INF/mods.toml"] += "[[dependencies.addon]]\nmodId = \"particle_effects\" #x\n" + more
		return m
	}
	for name, c := range map[string]struct {
		mod  map[string]string
		need bool
	}{
		"forge 必要":    {toml("mandatory = true\n"), true},
		"forge 選配":    {toml("mandatory = false\n"), false},
		"neoforge 必要": {toml("type = \"required\"\n"), true},
		"neoforge 選配": {toml("type = \"optional\"\n"), false},
		"fabric 必要":   {map[string]string{"fabric.mod.json": `{"id":"addon","depends":{"particle_effects":">=1"},"recommends":{"x":"*"}}`}, true},
		"fabric 選配":   {map[string]string{"fabric.mod.json": `{"id":"addon","recommends":{"particle_effects":"*"}}`}, false},
	} {
		got := Look(log(t, "forge-deferred.log"), folder(t, map[string][]byte{"mods/pe.jar": jar(t, pe), "mods/addon.jar": jar(t, c.mod)}), nil, nil)
		if (len(got.Broken) == 0) != c.need || got.Why == "" {
			t.Errorf("%s：%+v", name, got)
		}
	}
}

// 沒有寫是誰，就看讓遊戲當掉的那一筆錯誤是從哪個模組的程式出來的。
func TestBrokenByFrame(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/shop-1.jar": jar(t, forge("shop", "Shop")), "mods/jei-2.jar": jar(t, forge("jei", "JEI"))})
	l := `[12:00:00] [main/ERROR] [jei/]: 外掛載入失敗，跳過
java.lang.NullPointerException: x
	at cool.jei.Plugin.load(Plugin.java:1) ~[jei-2.jar%23700!/:?] {}
[12:00:01] [main/ERROR] [minecraft/Main]: Failed to start the minecraft server
java.lang.IllegalStateException: 壞了
	at net.minecraft.core.Registry.get(Registry.java:5) ~[server.jar%2355!/:?] {re:mixin}
	at cool.shop.Shop.start(Shop.java:5) ~[shop-1.jar%23683!/:?] {re:mixin}
`
	if got := Look(l, r, nil, nil); !slices.Equal(files(got.Broken), []string{"mods/shop-1.jar"}) || len(got.Drop) != 0 || !strings.Contains(got.Why, "Shop") {
		t.Errorf("%+v", got)
	}
}

// 壞的是資料包不是模組：同一個檔可能放兩份，都要拿。遊戲說不能繼續以後程式不會自己結束。
func TestDatapack(t *testing.T) {
	const zip = "BE_default_endgen_fix_1.20.x.zip"
	r := folder(t, map[string][]byte{"config/paxi/datapacks/" + zip: {1}, "defaultconfigs/paxi/datapacks/" + zip: {1}, "datapacks/good.zip": {1}, "mods/x.jar": jar(t, forge("x", "X"))})
	got := Look(log(t, "forge-datapack.log"), r, nil, nil)
	if !got.Dead || len(got.Drop) != 0 || !slices.Equal(files(got.Broken), []string{"config/paxi/datapacks/" + zip, "defaultconfigs/paxi/datapacks/" + zip}) || !strings.Contains(got.Why, zip) {
		t.Errorf("%+v", got)
	}
	// 資料是某個模組自己帶的
	r = folder(t, map[string][]byte{"mods/x.jar": jar(t, forge("coolworld", "Cool World"))})
	l := strings.ReplaceAll(log(t, "forge-datapack.log"), "from pack "+zip, "from pack mod:coolworld")
	if got := Look(l, r, nil, nil); !slices.Equal(files(got.Broken), []string{"mods/x.jar"}) || !strings.Contains(got.Why, "Cool World") {
		t.Errorf("%+v", got)
	}
	// 找不到檔案也要講是誰
	if got := Look(log(t, "forge-datapack.log"), r, nil, nil); len(got.Broken) != 0 || !strings.Contains(got.Why, zip) {
		t.Errorf("%+v", got)
	}
}

// 試過補裝還是沒有的，不能說已經補了。
func TestGone(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/cobblefurnies.jar": jar(t, fabric("cobblefurnies", "CobbleFurnies"))})
	if got := Look(log(t, "fabric-missing.log"), r, []string{"athena", "fusion"}, nil); !slices.Contains(got.Gone, "athena") {
		t.Errorf("%+v", got)
	}
}

// 為什麼拿掉，要跟玩家講的話不一樣：少了別的模組的，玩家電腦可能也要拿掉。
func TestShort(t *testing.T) {
	r := folder(t, map[string][]byte{"mods/certain.jar": jar(t, fabric("certain_questing_additions", "Certain"))})
	if got := Look(log(t, "fabric-nolib.log"), r, nil, nil); len(got.Drop) != 1 || !got.Drop[0].Short {
		t.Errorf("%+v", got.Drop)
	}
	r = folder(t, map[string][]byte{"mods/cobblefurnies.jar": jar(t, fabric("cobblefurnies", "CobbleFurnies"))})
	if got := Look(log(t, "fabric-missing.log"), r, []string{"athena", "fusion"}, nil); len(got.Drop) != 1 || !got.Drop[0].Short {
		t.Errorf("%+v", got.Drop)
	}
	r = folder(t, map[string][]byte{"mods/citresewn-1.20.1-5.jar": jar(t, forge("citresewn", "CIT Resewn"))})
	if got := Look(log(t, "forge-hang.log"), r, nil, nil); len(got.Drop) != 1 || got.Drop[0].Short {
		t.Errorf("%+v", got.Drop)
	}
}

// CurseForge 的安裝程式只認網站上的名字：從模組自己寫的網址看，沒寫就猜 id。
func TestSlug(t *testing.T) {
	a := forge("citresewn", "CIT")
	a["META-INF/mods.toml"] += "displayURL=\"https://www.curseforge.com/minecraft/mc-mods/cit-resewn-forge\"\n"
	b := fabric("fabric_thing", "B")
	b["fabric.mod.json"] = strings.Replace(b["fabric.mod.json"], "{", `{"contact":{"homepage":"https:\/\/www.curseforge.com\/minecraft\/mc-mods\/b-mod"},`, 1)
	r := folder(t, map[string][]byte{"mods/a.jar": jar(t, a), "mods/b.jar": jar(t, b), "mods/c.jar": jar(t, forge("cool_hud", "C")), "mods/d.jar": []byte("壞檔")})
	for p, want := range map[string]string{"mods/a.jar": "cit-resewn-forge", "mods/b.jar": "b-mod", "mods/c.jar": "cool-hud", "mods/d.jar": "", "mods/none.jar": ""} {
		if m, _ := Read(r, p); m.Slug != want {
			t.Errorf("%s：%+v", p, m)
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
