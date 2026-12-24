package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"on4g-mc/internal/spec"
)

const (
	sumA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sumB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// refused 是安裝程式缺檔案時印的（格式照 mc-image-helper 1.82.2 的原始碼）。
func refused(ids ...int) string {
	s, rows := bootLine, ""
	for _, id := range ids {
		page := fmt.Sprintf("https://www.curseforge.com/minecraft/mc-mods/mod-%d", id)
		s += fmt.Sprintf("[mc-image-helper] 12:00:00.000 WARN  : The authors of the mod 'Mod %d' have disallowed project distribution. Manually download the file 'mod-%d.jar' from %s and supply via downloads repo or separately.\n", id, id, page)
		rows += fmt.Sprintf("Mod %d  mod-%d  mod-%d.jar  %s/download/%d\n", id, id, id, page, id)
	}
	return s + "\nSome mod authors disallow automated downloads.\nThe following need to be manually downloaded into the repo or excluded:\n\nMod  Version Name  Filename  Download page\n=====\n" +
		rows + "[init] [ERROR] Failed to auto-install CurseForge modpack\n"
}

// cursed 開一台 CurseForge 模組包，安裝程式的快取裡有兩個檔案的資料。
func cursed(t *testing.T) (*world, spec.Server) {
	t.Helper()
	w := setup(t)
	w.k.data = t.TempDir()
	w.cache(t, "1.json", `{"id":11,"modId":1,"fileName":"mod 11+[x].jar","hashes":[{"value":"0cc175b9c0f1b6a831c399e269772661","algo":2},{"value":"`+strings.ToUpper(sumA)+`","algo":1}]}`)
	w.cache(t, "2.json", `{"id":22,"modId":2,"fileName":"mod-22.jar","hashes":[{"value":"`+sumB+`","algo":1}]}`)
	s := sv("a", "amy", 4096)
	s.Kind, s.Pack = spec.CurseForge, "https://www.curseforge.com/minecraft/modpacks/x"
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	return w, s
}

func (w *world) cache(t *testing.T, name, body string) {
	t.Helper()
	dir := filepath.Join(w.k.data, ".cache/curseforge/getModFileInfo")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644))
}

func TestFetch(t *testing.T) {
	w, s := cursed(t)
	w.d.log = refused(11, 22)
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	want := []spec.Fetch{{SHA1: sumA, Name: "mod 11+[x].jar", Mod: "Mod 11"}, {SHA1: sumB, Name: "mod-22.jar", Mod: "Mod 22"}}
	if w.d.starts != 2 || !slices.Equal(w.last().Fetch, want) {
		t.Fatalf("開了 %d 次，%+v", w.d.starts, w.last().Fetch)
	}
	if st, _ := w.a.List(ctx); st[s.ID].State == "error" || len(st[s.ID].Fetched) != 0 {
		t.Errorf("還在裝，不能說補好了：%+v", st[s.ID])
	}

	// 補了一個，另一個 Modrinth 沒有：停下來說是哪一個，不要一直重試
	w.d.log = refused(22)
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	w.a.Sample(ctx)
	st, _ := w.a.List(ctx)
	if x := st[s.ID]; w.d.starts != 2 || x.State != "error" || !strings.Contains(x.Reason, "Mod 22") || strings.Contains(x.Reason, "Mod 11") || !strings.Contains(x.Reason, "Modrinth") {
		t.Errorf("開了 %d 次，%+v", w.d.starts, x)
	}
	w.open(t) // 重開程式後還記得
	must(t, w.a.Start(ctx, s.ID))
	w.d.log = bootLine
	w.up(s.ID)
	w.a.Sample(ctx)
	if st, _ := w.a.List(ctx); !slices.Equal(st[s.ID].Fetched, []string{"Mod 11", "Mod 22"}) {
		t.Errorf("%+v", st[s.ID])
	}
}

// 連不上 Modrinth 不等於 Modrinth 沒有：照一般的失敗再試，還是不行就叫人等一下。
func TestFetchOffline(t *testing.T) {
	w, s := cursed(t)
	w.d.log = refused(22)
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	w.d.log = "[fetch] 連不上 Modrinth\n" + refused(22)
	for range 4 {
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
	}
	st, _ := w.a.List(ctx)
	if x := st[s.ID]; w.d.starts != 3 || x.State != "error" || !strings.Contains(x.Reason, "連不上") {
		t.Errorf("開了 %d 次，%+v", w.d.starts, x)
	}
}

// 快取是伺服器自己寫得到的地方，不能照單全收。
func TestFetchBadCache(t *testing.T) {
	for _, body := range []string{
		`x`, `{"id":33}`, `{"id":33,"fileName":"../../x.jar","hashes":[{"value":"` + sumA + `","algo":1}]}`,
		`{"id":33,"fileName":"a\nb.jar","hashes":[{"value":"` + sumA + `","algo":1}]}`,
		`{"id":33,"fileName":"a.sh","hashes":[{"value":"` + sumA + `","algo":1}]}`,
		`{"id":33,"fileName":"a.jar","hashes":[{"value":"` + sumA + `","algo":2}]}`,
		`{"id":33,"fileName":"a.jar","hashes":[{"value":"$(id)","algo":1}]}`,
	} {
		w, s := cursed(t)
		w.cache(t, "3.json", body)
		w.d.log = refused(33)
		w.exit(s.ID, 1)
		w.a.Sample(ctx)
		w.a.Sample(ctx)
		st, _ := w.a.List(ctx)
		if w.d.starts != 1 || st[s.ID].State != "error" || !strings.Contains(st[s.ID].Reason, "Mod 33") {
			t.Errorf("%s：開了 %d 次，%+v", body, w.d.starts, st[s.ID])
		}
	}
	w, s := cursed(t) // 指到外面的捷徑、不是檔案的東西
	dir := filepath.Join(w.k.data, ".cache/curseforge/getModFileInfo")
	out := filepath.Join(t.TempDir(), "x.json")
	must(t, os.WriteFile(out, []byte(`{"id":33,"fileName":"a.jar","hashes":[{"value":"`+sumA+`","algo":1}]}`), 0o644))
	must(t, os.Symlink(out, filepath.Join(dir, "3.json")))
	must(t, os.Mkdir(filepath.Join(dir, "4.json"), 0o755))
	w.d.log = refused(33)
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	if w.d.starts != 1 {
		t.Error("跟著捷徑讀到外面去了")
	}
}

// 換版本以後缺的檔案不一樣，重新算；換回去要換回原來的。
func TestFetchUpdate(t *testing.T) {
	w, s := cursed(t)
	w.d.log = refused(11)
	w.exit(s.ID, 1)
	w.a.Sample(ctx)
	w.d.log = bootLine
	must(t, os.WriteFile(filepath.Join(w.k.data, manifests[1]), []byte(`{"fileId":100}`), 0o644))
	w.up(s.ID)
	w.a.Sample(ctx)
	w.wait(t, s.ID, "running")
	must(t, w.a.Update(ctx, s.ID, "200"))
	w.a.bg.Wait()
	if x := w.last(); x.File != "200" || len(x.Fetch) != 0 {
		t.Fatalf("%+v", x)
	}
	must(t, w.a.Rollback(ctx, s.ID))
	w.a.bg.Wait()
	if x := w.last(); x.File != "100" || len(x.Fetch) != 1 {
		t.Errorf("%+v", x)
	}
}
