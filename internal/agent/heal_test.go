package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

const (
	bootLine = "[init] Running as uid=9500 gid=9500 with /data as 'x'\n"
	badMod   = bootLine + `[main/ERROR]: x
	Mod File: /data/mods/hud-1.jar
	Failure message: Cool HUD (coolhud) has failed to load correctly
		java.lang.NoClassDefFoundError: net/minecraft/client/Minecraft
[main/ERROR] [minecraft/Main]: Failed to start the minecraft server
`
	noLib = bootLine + `	 - Install athena, version 3.1.1 or later.
	 - Mod 'Chipped' (chipped) 3.0.7 requires version 3.1.1 or later of athena, which is missing!
[main/ERROR]: Incompatible mods found!
`
	broken = bootLine + `[main/ERROR]: x
	Mod File: /data/mods/hud-1.jar
	Failure message: Cool HUD (coolhud) has failed to load correctly
		java.lang.IllegalStateException: 設定檔壞了
[main/ERROR] [minecraft/Main]: Failed to start the minecraft server
`
)

// packed 開一台模組包伺服器，mods 裡有兩個模組，時間由測試控制。
func packed(t *testing.T) (w *world, s spec.Server, now *time.Time) {
	t.Helper()
	w = setup(t)
	w.k.data = t.TempDir()
	os.MkdirAll(filepath.Join(w.k.data, "mods"), 0o755)
	for _, n := range []string{"mods/hud-1.jar", "mods/keep.jar", ".modrinth-modpack-manifest.json"} {
		must(t, os.WriteFile(filepath.Join(w.k.data, n), []byte("x"), 0o644))
	}
	s = sv("a", "amy", 4096)
	s.Kind, s.Pack = spec.Modrinth, "https://modrinth.com/modpack/x"
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	at := time.Now()
	w.a.now = func() time.Time { return at }
	return w, s, &at
}

func (w *world) has(n string) bool { _, err := os.Stat(filepath.Join(w.k.data, n)); return err == nil }

// exit 讓它自己結束；每次的開始時間都不一樣，跟真的一樣。
func (w *world) exit(id string, code int) {
	w.exits++
	w.d.set(id, dock.Info{Exists: true, ExitCode: code, StartedAt: time.Now().Add(time.Duration(w.exits-90) * time.Second).Unix(), FinishedAt: time.Now().Unix()})
}

func (w *world) last() spec.Server { return w.d.made[len(w.d.made)-1] }

// 當掉了但程式沒結束：等紀錄不動了再處理，拿掉那個模組後自己開回來。
func TestHealHung(t *testing.T) {
	w, s, now := packed(t)
	w.d.log = badMod
	w.a.Sample(ctx)
	*now = now.Add(5 * time.Second)
	w.a.Sample(ctx)
	if w.d.starts != 1 || !w.has("mods/hud-1.jar") {
		t.Fatal("太早動手，可能還在印紀錄")
	}
	*now = now.Add(6 * time.Second)
	w.a.Sample(ctx)
	if w.d.starts != 2 || w.has("mods/hud-1.jar") || !w.has("mods/keep.jar") {
		t.Fatalf("開了 %d 次", w.d.starts)
	}
	if !slices.Equal(w.last().Removed, []string{"mods/hud-1.jar"}) {
		t.Errorf("沒交代安裝程式不要補回來：%+v", w.last())
	}
	w.d.log = bootLine
	if st := w.wait(t, s.ID, "installing"); !slices.Equal(st.Dropped, []string{"hud-1.jar"}) || st.Reason != "" {
		t.Errorf("%+v", st)
	}
	w.open(t) // 重開程式後還記得
	if st := w.wait(t, s.ID, "installing"); len(st.Dropped) != 1 {
		t.Errorf("%+v", st)
	}
}

// 有新的紀錄就表示還活著，重新計時。
func TestHealStillTalking(t *testing.T) {
	w, _, now := packed(t)
	for i := range 6 {
		w.d.log = badMod + strings.Repeat("[main/INFO]: 還在跑\n", i)
		w.a.Sample(ctx)
		*now = now.Add(9 * time.Second)
	}
	if w.d.starts != 1 || w.d.kills != 0 {
		t.Fatal("還在跑就被關掉了")
	}
}

// 已經開好過的世界：少了函式庫就拿掉內容模組的話，世界裡那些方塊會消失。停下來講，不要自己動。
func TestHealKeepsWorld(t *testing.T) {
	const noClass = bootLine + `[main/ERROR]: Failed to start the minecraft server
java.lang.NoClassDefFoundError: big/library/Api
	at cool.blocks.Blocks.start(Blocks.java:5) ~[hud-1.jar:?]
`
	for _, played := range []bool{false, true} {
		w, s, _ := packed(t)
		if played {
			w.d.set(s.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5})
			w.a.Sample(ctx)
		}
		w.d.log = noClass
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
		if w.has("mods/hud-1.jar") != played {
			t.Errorf("開好過=%v：檔案還在=%v", played, !played)
		}
		if st, _ := w.a.List(ctx); played && (st[s.ID].State != "error" || !strings.Contains(st[s.ID].Reason, "hud-1.jar") || !strings.Contains(st[s.ID].Reason, "世界")) {
			t.Errorf("%+v", st[s.ID])
		}
		// 只能裝在玩家電腦的，本來就沒在世界裡，開好過也照拿
		w.d.log = badMod
		must(t, w.a.Start(ctx, s.ID))
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
		if w.has("mods/hud-1.jar") {
			t.Errorf("開好過=%v：玩家專用的沒拿掉", played)
		}
	}
}

// 最後一招：第一次安裝就壞掉、沒有別的模組靠它的，拿掉再試。已經開好過的不動；拿太多還是不行就停。
func TestHealBroken(t *testing.T) {
	w, s, _ := packed(t)
	w.d.log = broken
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	if st := w.wait(t, s.ID, "installing"); w.d.starts != 2 || w.has("mods/hud-1.jar") || !slices.Equal(st.Broken, []string{"hud-1.jar"}) || len(st.Dropped) != 0 {
		t.Errorf("開了 %d 次 %+v", w.d.starts, st)
	}
	w, s, _ = packed(t)
	for n := range 9 {
		f := fmt.Sprintf("mods/m%d.jar", n)
		must(t, os.WriteFile(filepath.Join(w.k.data, f), []byte("x"), 0o644))
		w.d.log = strings.ReplaceAll(broken, "mods/hud-1.jar", f)
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
	}
	if st := w.wait(t, s.ID, "error"); len(st.Broken) != maxBroken || !w.has("mods/m8.jar") || !strings.Contains(st.Reason, "還是") {
		t.Errorf("%+v", st)
	}
}

// 壞掉的資料包也拿掉，兩份只算一個；又被裝回來的，開機前再清一次。
func TestHealDatapack(t *testing.T) {
	w, s, _ := packed(t)
	two := []string{"config/paxi/datapacks/bad.zip", "defaultconfigs/paxi/datapacks/bad.zip"}
	put := func() {
		for _, f := range two {
			must(t, os.MkdirAll(filepath.Join(w.k.data, filepath.Dir(f)), 0o755))
			must(t, os.WriteFile(filepath.Join(w.k.data, f), []byte("x"), 0o644))
		}
	}
	put()
	w.d.log = bootLine + "[main/ERROR]: Registry loading errors:\n>> Errors in element a:b:\njava.lang.IllegalStateException: Failed to parse a:worldgen/b.json from pack bad.zip\n" +
		"[main/WARN] [minecraft/Main]: Failed to load datapacks, can't proceed with server load. You can either fix your datapacks or reset to vanilla with --safeMode\n"
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	if st := w.wait(t, s.ID, "installing"); w.d.starts != 2 || w.has(two[0]) || w.has(two[1]) || !slices.Equal(st.Broken, []string{"bad.zip"}) {
		t.Errorf("開了 %d 次 %+v", w.d.starts, st)
	}
	put()
	must(t, w.a.Restart(ctx, s.ID))
	w.a.Drain()
	if w.has(two[0]) || w.has(two[1]) {
		t.Error("又被裝回來的沒清掉")
	}
}

// 補不到的不能說已經補了，也不要每看一次就多記一次。
func TestHealGone(t *testing.T) {
	w, s, _ := packed(t)
	w.d.log = noLib
	for range 4 {
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
		w.a.Start(ctx, s.ID)
	}
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	if st := w.wait(t, s.ID, "error"); len(st.Added) != 0 || !slices.Equal(w.a.recs[s.ID].Gone, []string{"athena"}) {
		t.Errorf("%+v %v", st, w.a.recs[s.ID].Gone)
	}
}

// 少了重要的模組，靠它的倒一大片：不要硬拆，停下來講。
func TestHealShortTooMany(t *testing.T) {
	w, s, _ := packed(t)
	for n := range maxShort + 1 {
		f := fmt.Sprintf("m%d.jar", n)
		must(t, os.WriteFile(filepath.Join(w.k.data, "mods", f), []byte("x"), 0o644))
		w.d.log = bootLine + "[main/ERROR]: Failed to start the minecraft server\njava.lang.NoClassDefFoundError: big/library/Api\n\tat cool.blocks.Blocks.start(Blocks.java:5) ~[" + f + ":?]\n"
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
	}
	st := w.wait(t, s.ID, "error")
	if last := fmt.Sprintf("mods/m%d.jar", maxShort); len(st.Short) != maxShort || !w.has(last) || !strings.Contains(st.Reason, "少了重要的模組") || strings.Contains(st.Reason, "（）") {
		t.Errorf("%+v", st)
	}
}

// 拿掉後又被裝回來：試幾次就停，不要一直重開。
func TestHealComesBack(t *testing.T) {
	w, s, _ := packed(t)
	w.d.log = badMod
	for range 12 {
		must(t, os.WriteFile(filepath.Join(w.k.data, "mods/hud-1.jar"), []byte("x"), 0o644))
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
	}
	if st := w.wait(t, s.ID, "error"); w.d.starts > 6 || !strings.Contains(st.Reason, "又被裝回來") || len(st.Dropped) != 1 {
		t.Errorf("開了 %d 次 %+v", w.d.starts, st)
	}
}

// 管理員把拿掉的傳回來，就照管理員的。
func TestHealAdminPutsBack(t *testing.T) {
	w, s, _ := packed(t)
	w.d.log = badMod
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	must(t, w.a.PutFile(s.ID, "mods/hud-1.jar", strings.NewReader("新的")))
	w.d.log = bootLine
	if st := w.wait(t, s.ID, "installing"); len(st.Dropped) != 0 {
		t.Errorf("%+v", st)
	}
	must(t, w.a.Restart(ctx, s.ID))
	w.a.Drain()
	if !w.has("mods/hud-1.jar") || len(w.last().Removed)+len(w.last().Skip) != 0 {
		t.Errorf("%+v", w.last())
	}
}

// 自己結束的馬上處理。Forge 當掉有時候也說是正常結束（0）。
func TestHealExited(t *testing.T) {
	for _, code := range []int{0, 1} {
		w, s, _ := packed(t)
		w.d.log = badMod
		w.exit(s.ID, code)
		w.a.Sample(ctx)
		if w.d.starts != 2 || w.has("mods/hud-1.jar") {
			t.Errorf("結束碼 %d：開了 %d 次", code, w.d.starts)
		}
	}
}

func TestHealMissing(t *testing.T) {
	w, s, _ := packed(t)
	w.d.log = noLib
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	if w.d.starts != 2 || !slices.Equal(w.last().Need, []string{"athena"}) || w.has(".modrinth-modpack-manifest.json") {
		t.Fatalf("要請安裝程式重裝：%+v", w.last())
	}
	if st := w.wait(t, s.ID, "installing"); !slices.Equal(st.Added, []string{"athena"}) {
		t.Errorf("%+v", st)
	}
	// 補了還是沒有：不會一直重裝，也不照老方法重試
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	w.a.Sample(ctx)
	if st := w.wait(t, s.ID, "error"); w.d.starts != 2 || !strings.Contains(st.Reason, "athena") || len(st.LastLines) == 0 {
		t.Errorf("開了 %d 次 %+v", w.d.starts, st)
	}
}

// 開好過的世界，不確定能不能拿掉的不拿，馬上講是誰，記憶體還給別人；使用者可以再按一次開機。
func TestHealGiveUp(t *testing.T) {
	w, s, now := packed(t)
	w.d.set(s.ID, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: 5})
	w.a.Sample(ctx)
	must(t, w.a.Restart(ctx, s.ID))
	w.a.Drain()
	w.d.log = broken
	w.a.Sample(ctx)
	*now = now.Add(11 * time.Second)
	w.a.Sample(ctx)
	st := w.wait(t, s.ID, "error")
	if !strings.Contains(st.Reason, "Cool HUD") || !strings.Contains(strings.Join(st.LastLines, "\n"), "設定檔壞了") {
		t.Errorf("%+v", st)
	}
	if h, err := w.a.Host(ctx); err != nil || h.UsedMB != 0 || w.d.kills != 1 || !w.has("mods/hud-1.jar") {
		t.Errorf("%+v %v", h, err)
	}
	must(t, w.a.Start(ctx, s.ID))
	if st := w.wait(t, s.ID, "starting"); st.Reason != "" {
		t.Errorf("%+v", st)
	}
}

// 當掉卻說是正常結束，又看不出是誰：不能只顯示已關機。
func TestHealUnknownExitZero(t *testing.T) {
	w, s, _ := packed(t)
	w.d.log = bootLine + "[main/ERROR] [minecraft/Main]: Failed to start the minecraft server\njava.lang.IllegalStateException: 怪事\n"
	w.exit(s.ID, 0)
	w.a.Sample(ctx)
	if st := w.wait(t, s.ID, "error"); st.Reason == "" || !strings.Contains(strings.Join(st.LastLines, "\n"), "怪事") {
		t.Errorf("%+v", st)
	}
	// 沒當掉的正常結束（例如主控台打 stop）還是已關機
	w, s, _ = packed(t)
	w.d.log = bootLine
	w.exit(s.ID, 0)
	w.a.Sample(ctx)
	w.wait(t, s.ID, "stopped")
}

func TestHealLeavesAlone(t *testing.T) {
	cases := map[string]func(w *world, id string){
		"開好過，玩到一半當掉": func(w *world, id string) {
			i := dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: time.Now().Add(-time.Minute).Unix()}
			w.d.set(id, i)
			w.d.log = ""
			w.a.Sample(ctx)
			w.d.log = badMod
			w.exit(id, 1)
			i.Running, i.Health, i.ExitCode, i.FinishedAt = false, "", 1, time.Now().Unix()
			w.d.set(id, i)
		},
		"很久以前就停著": func(w *world, id string) {
			w.d.set(id, dock.Info{Exists: true, StartedAt: time.Now().Add(-2 * time.Hour).Unix(), FinishedAt: time.Now().Add(-time.Hour).Unix()})
		},
		"自己關的": func(w *world, id string) { must(t, w.a.Stop(ctx, id)); w.a.Drain() },
	}
	for name, f := range cases {
		w, s, _ := packed(t)
		w.a.boot = time.Time{} // 測試機可能剛開機
		w.d.log = badMod
		f(w, s.ID)
		w.a.Sample(ctx)
		if !w.has("mods/hud-1.jar") {
			t.Errorf("%s：不該動模組", name)
		}
	}
}

// 刪的時候安裝程式正在跑，會把檔案放回來：下次開機前再清一次。設定檔不清，遊戲自己會再產生。
func TestSweep(t *testing.T) {
	w, s, _ := packed(t)
	must(t, os.MkdirAll(filepath.Join(w.k.data, "config"), 0o755))
	back := func() {
		must(t, os.WriteFile(filepath.Join(w.k.data, "mods/hud-1.jar"), []byte("x"), 0o644))
		must(t, os.WriteFile(filepath.Join(w.k.data, "config/a.jar"), []byte("x"), 0o644))
	}
	back()
	must(t, w.a.RemoveFile(s.ID, "mods/hud-1.jar"))
	must(t, w.a.RemoveFile(s.ID, "config/a.jar"))
	back()
	must(t, w.a.Restart(ctx, s.ID))
	w.a.Drain()
	if w.has("mods/hud-1.jar") || !w.has("config/a.jar") {
		t.Error("沒清乾淨，或清過頭了")
	}
}
