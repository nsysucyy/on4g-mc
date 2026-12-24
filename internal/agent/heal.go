package agent

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"on4g-mc/internal/doctor"
	"on4g-mc/internal/spec"
)

const (
	maxHeals  = 25               // 一次開機最多自動處理幾輪
	maxBack   = 3                // 拿掉的又被裝回來，最多再拿幾次
	maxBroken = 5                // 原因不明、只因為紀錄點名就拿掉的，最多幾個
	maxShort  = 12               // 少了別的模組而拿掉的，最多幾個；再多就是缺了重要的東西
	hangFor   = 10 * time.Second // 說自己當掉之後，紀錄這麼久沒動靜就不等了
	recent    = 10 * time.Minute // 剛當掉的才處理；很久以前就停著的不要自己開起來
)

// 安裝程式靠這些檔案判斷「已經裝好了」；刪掉才會照新的設定重裝一次。
var manifests = []string{".modrinth-modpack-manifest.json", ".curseforge-manifest.json"}

// read 讀最後幾行紀錄。
func (a *Agent) read(ctx context.Context, id string, lines int) string {
	r, err := a.d.Logs(ctx, id, lines, false)
	if err != nil {
		return ""
	}
	defer r.Close()
	b, _ := io.ReadAll(io.LimitReader(r, 4<<20))
	return string(b)
}

// hung：還在開機，紀錄說已經當掉，而且沒有動靜了。模組開的執行緒常讓 Java 停不下來。
func (a *Agent) hung(ctx context.Context, id string) bool {
	text := a.read(ctx, id, 1500)
	dead := doctor.Dead(text)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recs[id] == nil {
		return false
	}
	u := a.use[id]
	if !dead || u.dead != text {
		u.dead, u.deadAt = "", a.now()
		if dead {
			u.dead = text
		}
		a.use[id] = u
		return false
	}
	return a.now().Sub(u.deadAt) >= hangFor
}

// heal 處理開不起來的模組包：拿掉不能裝在伺服器的、補回漏裝的，然後再開一次。
// 回傳 true 表示這次不用再照老方法重試（已經重開了，或知道再試也沒用）。
func (a *Agent) heal(ctx context.Context, id string) bool {
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	r, err := a.usable(id)
	if err != nil || r.Halted || r.Restoring != 0 {
		a.mu.Unlock()
		return false
	}
	kind, rev, need, lost := r.Server.Kind, r.rev, slices.Clone(r.Server.Need), []string{}
	for _, m := range r.Dropped {
		lost = append(lost, m.IDs...)
	}
	u := a.use[id]
	a.mu.Unlock()

	i, err := a.d.Inspect(ctx, id)
	if err != nil || !i.Exists || i.StartedAt == 0 || i.Health == "healthy" || i.OOM || u.up == i.StartedAt || u.looked == i.StartedAt || a.rebooted(i) ||
		!i.Running && a.now().Sub(time.Unix(i.FinishedAt, 0)) > recent {
		return false
	}
	dir, err := a.k.Mount(id)
	if err != nil {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	text := a.read(ctx, id, 5000)
	missing, files := []lack(nil), []spec.Fetch(nil)
	if kind == spec.CurseForge && !i.Running && i.ExitCode != 0 {
		if missing = lacks(text); len(missing) > 0 {
			files = known(root, missing)
		}
	}
	f := doctor.Look(text, root, need, lost)
	if f.Dead && f.Why == "" && !i.Running && i.ExitCode == 0 { // 當掉卻說是正常結束
		f.Why, f.Lines = unknown, lastLines(strings.NewReader(text))
	}
	if i.Running && !f.Dead {
		return false
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if u := a.use[id]; !i.Running { // 停著的看一次就好
		u.looked = i.StartedAt
		a.use[id] = u
	}
	if r2, err := a.usable(id); err != nil || r2 != r || r.rev != rev {
		return false // 剛好有人按了關機或重開
	}
	if len(missing) > 0 {
		return a.fetch(ctx, r, i, missing, files, text)
	}
	// 以前就拿掉過的（新版模組包換了檔名又裝回來），世界裡沒有它的東西，可以再拿
	fresh := func(m doctor.Mod) bool {
		return r.Installed && !slices.ContainsFunc(r.Dropped, func(x doctor.Mod) bool { return len(x.IDs) > 0 && len(m.IDs) > 0 && x.IDs[0] == m.IDs[0] })
	}
	if i := slices.IndexFunc(f.Drop, func(m doctor.Mod) bool { return m.Short && fresh(m) }); i >= 0 {
		// 開好過的世界可能已經有它的東西，拿掉會不見；讓人決定
		f.Why = "「" + f.Drop[i].Name + "」少了它需要的模組。拿掉它，世界裡屬於它的東西會消失，所以沒有自動處理"
		f.Drop = slices.DeleteFunc(f.Drop, func(m doctor.Mod) bool { return m.Short && fresh(m) })
	}
	gone := slices.Clone(r.Gone)
	for _, x := range f.Gone {
		if !slices.Contains(gone, x) {
			gone = append(gone, x)
		}
	}
	r.Gone = gone
	short, bad := 0, []string{} // 同一個檔放兩份的只算一個
	for _, m := range r.Dropped {
		if m.Short {
			short++
		} else if m.Broken && !slices.Contains(bad, m.Name) {
			bad = append(bad, m.Name)
		}
	}
	for _, m := range f.Drop {
		if m.Short && !slices.Contains(r.Server.Removed, m.File) {
			short++
		}
	}
	if short > maxShort {
		names := ""
		if len(gone) > 0 {
			names = "（" + strings.Join(gone, "、") + "）"
		}
		f.Why, f.Drop = fmt.Sprintf("這個模組包少了重要的模組%s，靠它的 %d 個模組都開不起來", names, short), nil
	}
	if len(f.Broken) > 0 && !fresh(f.Broken[0]) { // 最後一招：世界還沒玩過，少一個總比整台開不起來好
		if len(bad) < maxBroken {
			f.Drop = append(f.Drop, f.Broken...)
		} else {
			f.Why = fmt.Sprintf("拿掉 %d 個出錯的模組後還是開不起來，這次是「%s」", len(bad), f.Broken[0].Name)
		}
	}
	pack := r.Server.Kind == spec.Modrinth || r.Server.Kind == spec.CurseForge
	back := leftover(root, r.Server.Removed)
	news := len(f.Need) > 0 || slices.ContainsFunc(f.Drop, func(m doctor.Mod) bool { return !slices.Contains(r.Server.Removed, m.File) })
	if pack && !news && len(back) > 0 && r.Back >= maxBack {
		f.Why = "「" + path.Base(back[0]) + "」在伺服器上開不起來，拿掉後又被裝回來"
	} else if pack && r.Heals < maxHeals && (news || len(back) > 0) {
		if err := a.d.Remove(ctx, id); err != nil { // 先收掉再動檔案，不然安裝程式可能正好放回去
			log.Printf("%s 自動處理失敗：%v", id, err)
			return false
		}
		for _, m := range f.Drop {
			if !slices.Contains(r.Server.Removed, m.File) {
				r.Server.Removed = append(r.Server.Removed, m.File)
				r.Dropped = append(r.Dropped, m)
				r.skip(m.File, m.Slug)
			}
		}
		if len(f.Need) > 0 {
			r.pin(root) // 紀錄刪掉以後就不知道是哪一版了
			r.Server.Need = append(r.Server.Need, f.Need...)
			for _, m := range manifests {
				root.Remove(m)
			}
		}
		if r.Back++; news {
			r.Back = 0
		}
		r.Heals, r.Tries = r.Heals+1, 0
		log.Printf("%s 第 %d 次自動處理：%s", id, r.Heals, f.Why)
		if err := a.start(ctx, r); err != nil {
			log.Printf("%s 自動處理後開不起來：%v", id, err)
			r.Why, r.Lines = f.Why, f.Lines
			if err := a.save(); err != nil {
				log.Print(err)
			}
		}
		return true
	}
	if i.Running {
		if err := a.d.Kill(ctx, id); err != nil {
			log.Printf("%s 當掉了但是關不掉：%v", id, err)
			return false
		}
	}
	if f.Why == "" {
		return false
	}
	r.Why, r.Lines, r.Tries = f.Why, f.Lines, 2
	r.rev++
	if err := a.save(); err != nil {
		log.Print(err)
	}
	return true
}

// leftover 是說好要拿掉、卻還在的檔案。只管模組和資料包：設定檔遊戲自己會再產生，不能每次都刪。
func leftover(root *os.Root, removed []string) (out []string) {
	for _, p := range removed {
		if strings.HasPrefix(p, "mods/") && strings.HasSuffix(p, ".jar") || strings.HasSuffix(p, ".zip") {
			if st, err := root.Lstat(p); err == nil && !st.IsDir() {
				out = append(out, p)
			}
		}
	}
	return
}

// sweep 在開機前把拿掉的清乾淨；安裝到一半刪的，會被安裝程式放回來。
func sweep(dir string, removed []string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	for _, p := range leftover(root, removed) {
		if err := root.Remove(p); err != nil {
			log.Print(err)
		}
	}
}
