package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

const maxFetch = 200 // 一個模組包最多補幾個檔案

// 安裝程式把問過 CurseForge 的檔案資料（有 SHA1）留在這裡
const fileCache = ".cache/curseforge/getModFileInfo"

var (
	refusedRe = regexp.MustCompile(`The authors of the mod '(.*)' have disallowed project distribution\. .* from (https://www\.curseforge\.com/\S+) and supply`)
	lackRe    = regexp.MustCompile(`\s(https://www\.curseforge\.com/\S+)/download/([1-9][0-9]{0,9})$`)
	jarRe     = regexp.MustCompile(`^[^./\\\x00-\x1f\x7f][^/\\\x00-\x1f\x7f]{0,199}\.(jar|zip)$`)
	sha1Re    = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

type lack struct {
	id  int64
	mod string
}

// lacks 從紀錄看出安裝程式缺哪些檔案：作者不開放給 CurseForge 以外的程式下載。
func lacks(text string) (out []lack) {
	if i := strings.LastIndex(text, "[init] Running as uid="); i >= 0 {
		text = text[i:] // 只看最後一次開機
	}
	names := map[string]string{}
	for l := range strings.Lines(text) {
		l = spec.Clean(l)
		if m := refusedRe.FindStringSubmatch(l); m != nil {
			names[m[2]] = m[1]
		} else if m := lackRe.FindStringSubmatch(l); m != nil && len(out) < maxFetch {
			id, _ := strconv.ParseInt(m[2], 10, 64)
			mod := names[m[1]]
			if mod == "" {
				mod = m[1][strings.LastIndex(m[1], "/")+1:]
			}
			if x := (lack{id, mod}); !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
	}
	return
}

// known 查這些檔案的雜湊。那個資料夾伺服器自己改得到，讀到的東西要驗過才用。
func known(root *os.Root, l []lack) (out []spec.Fetch) {
	dir, err := root.OpenFile(fileCache, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer dir.Close()
	names, err := dir.Readdirnames(5000)
	if err != nil {
		return nil
	}
	found := map[int64]spec.Fetch{}
	for _, n := range names {
		var x struct {
			ID     int64
			Name   string `json:"fileName"`
			Hashes []struct {
				Value string
				Algo  int
			}
		}
		if !readJSON(root, fileCache+"/"+n, &x) || !jarRe.MatchString(x.Name) {
			continue
		}
		for _, h := range x.Hashes {
			if v := strings.ToLower(h.Value); h.Algo == 1 && sha1Re.MatchString(v) {
				found[x.ID] = spec.Fetch{SHA1: v, Name: x.Name}
			}
		}
	}
	for _, m := range l {
		if x, ok := found[m.id]; ok {
			x.Mod = m.mod
			out = append(out, x)
		}
	}
	return
}

func readJSON(root *os.Root, name string, v any) bool {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	return json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(v) == nil
}

// fetch 處理 CurseForge 作者不開放自動下載的檔案：記下雜湊再開一次，容器裡的腳本會到 Modrinth 找同一個。
// 找過還是缺的就停下來，說是哪幾個。回傳 true 表示處理了，不用再重試。要在鎖內呼叫。
func (a *Agent) fetch(ctx context.Context, r *record, i dock.Info, l []lack, files []spec.Fetch, text string) bool {
	id := r.Server.ID
	names := []string{}
	for _, m := range l {
		names = also(names, m.mod)
	}
	some := "「" + strings.Join(names[:min(len(names), 5)], "」「") + "」"
	if len(names) > 5 {
		some += fmt.Sprintf("等 %d 個模組", len(names))
	}
	fresh := slices.DeleteFunc(files, func(x spec.Fetch) bool {
		return slices.ContainsFunc(r.Server.Fetch, func(y spec.Fetch) bool { return x.SHA1 == y.SHA1 })
	})
	if len(fresh) > 0 && r.Heals < maxHeals && len(r.Server.Fetch)+len(fresh) <= maxFetch {
		if err := a.d.Remove(ctx, id); err != nil { // 清單寫在容器裡，要重建
			log.Printf("%s 補檔案失敗：%v", id, err)
			return false
		}
		r.Server.Fetch = append(slices.Clone(r.Server.Fetch), fresh...)
		r.Heals, r.Tries = r.Heals+1, 0
		log.Printf("%s 有 %d 個檔案 CurseForge 不給下載，到 Modrinth 找", id, len(fresh))
		err := a.start(ctx, r)
		if err == nil {
			return true
		}
		log.Printf("%s 補檔案時開不起來：%v", id, err)
		r.Why, r.Lines = some+"要從 Modrinth 補，但是沒開成。"+said(err, "請再按一次開機"), lastLines(strings.NewReader(text))
		if err := a.save(); err != nil {
			log.Print(err)
		}
		return true
	}
	offline := strings.Contains(text, "[fetch] 連不上") || strings.Contains(text, "[fetch] 下載失敗")
	if offline && tries(r, i) < 1 { // 再試一次；第三次失敗就不會再來看了
		return false
	}
	r.Why = some + "的作者不開放自動下載，Modrinth 上也沒有同一個檔案，所以裝不齊。請管理員放進去，或換一個模組包"
	if offline {
		r.Why = some + "要從 Modrinth 補，但現在連不上。等幾分鐘再按開機"
	}
	r.Lines, r.Tries = lastLines(strings.NewReader(text)), 2
	r.rev++
	if err := a.save(); err != nil {
		log.Print(err)
	}
	return true
}
