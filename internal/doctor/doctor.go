// Package doctor 從遊戲的紀錄看出模組包為什麼開不起來，和可以自動做什麼。
//
// 很多模組包沒有標清楚哪些模組只能裝在玩家電腦，照單全裝伺服器就會當。
// 作者自己列的伺服器版也常常比較舊，所以不猜，直接看當掉的紀錄是誰造成的。
package doctor

import (
	"cmp"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Mod 是一個模組檔。IDs 包含它裡面包的其他模組。
type Mod struct {
	File string   `json:"file"` // mods/…
	Name string   `json:"name"`
	IDs  []string `json:"ids,omitempty"`
	Slug string   `json:"slug,omitempty"` // 在 CurseForge 上的名字，沒寫就用 id 猜
	// 為什麼拿掉：都沒有就是只能裝在玩家電腦
	Short  bool `json:"short,omitempty"`  // 少了它需要的模組
	Broken bool `json:"broken,omitempty"` // 自己出錯，原因不明

	deps []string // 一定要有的其他模組
}

// Memory 是記憶體不夠時的說明。開好的伺服器不能改記憶體，所以是另外開一台。
const Memory = "記憶體不夠。開一台記憶體給多一點的，或換小一點的模組包"

type Finding struct {
	Dead bool  // 紀錄說遊戲已經當掉；程式不一定會自己結束
	Drop []Mod // 拿掉就好的：只能裝在玩家電腦，或是少了別的模組、怎樣都載不起來的
	// 紀錄點名了，但看不出為什麼壞；沒有別的模組靠它。拿掉可能少東西，只能當最後一招
	Broken []Mod
	Gone   []string // 補過了還是沒有的模組 id
	Need   []string // 伺服器也要，但安裝程式以為用不到而沒裝的模組 id
	Why    string   // 給使用者看的原因；空的是看不出來
	Lines  []string // 紀錄裡最關鍵的幾行
}

var (
	bootRe = regexp.MustCompile(`(?m)^.{0,12}\[init\] Running as uid=`)
	doneRe = regexp.MustCompile(`: Done \([\d.,]+ ?s\)! For help`)
	ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]|§.")
	deadRe = regexp.MustCompile(`java\.lang\.OutOfMemoryError|Failed to start the minecraft server|can't proceed with server load|Minecraft has crashed!|---- Minecraft Crash Report ----|Incompatible mods found!|Could not execute entrypoint stage|Exception in thread "main"|[Cc]rash report (?:has been )?saved to`)

	eventRe = regexp.MustCompile(`^\[[^\]]{1,40}\] ?\[[^\]]*?/?(INFO|WARN|ERROR|FATAL|DEBUG|TRACE)\]|^\[[^\]]{1,80}/(INFO|WARN|ERROR|FATAL|DEBUG|TRACE)\]`)
	errRe   = regexp.MustCompile(`(?:^|\s)((?:[a-z][\w$]*\.)+[A-Z][\w$]*(?:Exception|Error|Throwable|Failure))\b`)
	frameRe = regexp.MustCompile(`^\s+at (?:[\w.@\-]+/)*((?:[\w$\-]+\.)+)[\w$<>\-]+\(`)

	// 只有玩家電腦才有的東西：畫面、鍵盤滑鼠、視窗
	clientRe  = regexp.MustCompile(`net[./]minecraft[./]client[./]|com[./]mojang[./]blaze3d|org[./]lwjgl|invalid dist DEDICATED_SERVER|in environment type SERVER|HeadlessException|java\.awt\.|javax\.swing\.`)
	noClassRe = regexp.MustCompile(`(?:NoClassDefFoundError|ClassNotFoundException):? \S*[./]client[./]`)

	lostRe   = regexp.MustCompile(`(?:Cannot load class|Attempted to load class) (\S+) (?:in environment type SERVER|for invalid dist)`)
	absentRe = regexp.MustCompile(`(?:NoClassDefFoundError|ClassNotFoundException): ([\w$./]+)`)
	jarRe    = regexp.MustCompile(`\[([^\[\]:/]+?\.jar)(?:%23\d+!?/?)?:`)
	supRe    = regexp.MustCompile(`^(\s+)Suppressed: `)
	mixinRe  = regexp.MustCompile(`([\w.\-]+\.json):[\w.$/]+(?: from mod ([a-z][\w\-]{1,63}))?`)

	fileRe    = regexp.MustCompile(`^\s*Mod [Ff]ile: (?:<?No mod|/data/|\./)?(\S.*?\.jar)`)
	failRe    = regexp.MustCompile(`([^\t:]{1,80}?) \(([a-z][\w\-]{1,63})\) (?:has failed to load correctly|encountered an error)`)
	byRe      = regexp.MustCompile(`provided by '([a-z][\w\-]{1,63})'`)
	taskRe    = regexp.MustCompile(`: Mod '([a-z][\w\-]{1,63})' encountered an error`)
	createRe  = regexp.MustCompile(`Failed to create mod instance\. ModID: ([a-z][\w\-]{1,63})`)
	packRe    = regexp.MustCompile(`Failed to parse \S+ from pack (?:file/|mod:|mod/)?(.+?)\s*$`)
	installRe = regexp.MustCompile(`^\s*- Install ([a-z][\w\-]{1,63}), `)
	fabricRe  = regexp.MustCompile(`^\s*- Mod '.*?' \(([a-z][\w\-]{1,63})\) .* requires .* (?:of|mod) (?:'.*?' \()?([a-z][\w\-]{1,63})\)?, which is missing!`)
	moduleRe  = regexp.MustCompile(`FindException: Module (\S+) not found, required by (\S+)`)
	forgeRe   = regexp.MustCompile(`^\s*Mod ID: '([^']+)', Requested by: '([^']+)'.*Actual version: '\[MISSING\]'`)
)

// 語言檔是空的：玩家電腦會跳過，伺服器一讀就當
var langRe = regexp.MustCompile(`Cannot invoke "com\.google\.gson\.JsonObject\.entrySet\(\)"`)

// 這些是遊戲、載入器和 Java 自己的，不是哪個模組的錯。
var core = []string{"java.", "javax.", "jdk.", "sun.", "com.sun.", "net.minecraft.", "com.mojang.", "cpw.mods.", "net.minecraftforge.", "net.neoforged.",
	"net.fabricmc.loader.", "net.fabricmc.installer.", "org.quiltmc.loader.", "org.spongepowered.", "com.llamalad7.mixinextras.", "it.unimi.", "io.netty.", "com.google.", "org.apache."}

// boot 取出最後一次開機的紀錄。開好以後才當的不歸這裡管，回傳 false。
func boot(log string) (string, bool) {
	if l := bootRe.FindAllStringIndex(log, -1); len(l) > 0 {
		log = log[l[len(l)-1][0]:]
	}
	log = ansiRe.ReplaceAllString(log, "")
	return log, !doneRe.MatchString(log)
}

// Dead：紀錄說這次開機已經當掉了。
func Dead(log string) bool {
	log, ok := boot(log)
	return ok && deadRe.MatchString(log)
}

// witness 記得哪些程式是「玩家電腦才有」而載入失敗的；同一個名字後面再出錯就不會再講原因。
type witness map[string]bool

func (w witness) client(l []string) bool {
	return slices.ContainsFunc(l, func(s string) bool {
		return !frameRe.MatchString(s) && (clientRe.MatchString(s) || noClassRe.MatchString(s) || w[strings.ReplaceAll(first(absentRe, s), "/", ".")])
	})
}

type dep struct{ need, by string }

// Look 看最後一次開機的紀錄。tried 是已經試著補裝過的模組 id，lost 是已經拿掉的。
func Look(log string, dir *os.Root, tried, lost []string) (f Finding) {
	log, ok := boot(log)
	if !ok {
		return f
	}
	f.Dead = deadRe.MatchString(log)
	lines := strings.Split(strings.ReplaceAll(log, "\r", ""), "\n")
	if i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "java.lang.OutOfMemoryError") }); i >= 0 {
		f.Why = Memory
		f.note(lines[i])
		return f
	}
	mods, seen := shelf{dir: dir}, witness{}
	for _, l := range lines {
		if c := first(lostRe, l); c != "" {
			seen[strings.ReplaceAll(c, "/", ".")] = true
		}
	}

	var blamed []string // 說不上來能不能拿掉的
	var broken []Mod
	drop := func(m Mod, short bool, line string) {
		m.Short = short
		if !slices.ContainsFunc(f.Drop, func(x Mod) bool { return x.File == m.File }) {
			f.Drop = append(f.Drop, m)
			f.note(line)
		}
	}
	// blame：log 直接寫了是誰。看得出是少了玩家端的東西才拿掉。
	blame := func(m Mod, ok bool, name, line string, around []string) {
		name = cmp.Or(name, m.Name)
		main := chains(around)[0]
		if ok && m.File != "" && seen.client(main) {
			drop(m, false, line)
		} else if _, no := mods.absent(main); no && ok && m.File != "" {
			drop(m, true, line)
		} else if name != "" && !slices.Contains(blamed, name) {
			blamed = append(blamed, name)
			f.note(line)
			if ok && m.File != "" {
				broken = append(broken, m)
			}
		}
	}

	var deps []dep
	var install []string
	for i, l := range lines {
		if m := fileRe.FindStringSubmatch(l); m != nil {
			block := section(lines[i+1:], fileRe)
			name := ""
			for _, b := range block {
				if x := failRe.FindStringSubmatch(b); x != nil {
					name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(x[1]), "Failure message:"))
				}
			}
			if name != "" {
				x, ok := mods.file(m[1])
				blame(x, ok, name, name+"："+problem(block), block)
			}
		} else if m := cmp.Or(first(byRe, l), first(createRe, l), first(taskRe, l)); m != "" {
			ev := event(lines, i)
			if y, why, ok := mods.mixin(ev); ok { // 點名的只是第一個碰到的，真正壞的是改遊戲改到一半的那個
				blame(y, ok, y.Name, why, ev)
				continue
			}
			x, ok := mods.id(m)
			blame(x, ok, cmp.Or(x.Name, m), strings.TrimSpace(l), ev)
			for _, c := range chains(ev)[1:] { // 同時出錯的別的模組，一次處理完
				client := seen.client(c)
				if line, no := mods.absent(c); no || client {
					if x, ok := mods.owner(c); ok {
						drop(x, !client, line)
					}
				}
			}
		} else if m := moduleRe.FindStringSubmatch(l); m != nil { // 模組裡夾帶的函式庫，少了玩家端才有的部分
			x, ok := mods.id(m[2])
			if !ok {
				x, ok = mods.inner(strings.ReplaceAll(strings.TrimPrefix(m[2], "org."), ".", "-"))
			}
			blame(x, ok, cmp.Or(x.Name, m[2]), l, []string{strings.ReplaceAll(l, "org.lwjgl ", "org.lwjgl.")})
		} else if p := first(packRe, l); p != "" { // 資料包：放在哪裡看模組包，同一個檔可能有好幾份
			if slices.Contains(blamed, p) {
				continue
			}
			all := mods.find(p)
			if x, ok := mods.id(p); ok && len(all) == 0 {
				blame(x, ok, x.Name, l, nil)
				continue
			}
			broken, blamed = append(broken, all...), append(blamed, p)
			f.note(l)
		} else if m := installRe.FindStringSubmatch(l); m != nil {
			install = append(install, m[1])
		} else if m := fabricRe.FindStringSubmatch(l); m != nil {
			deps = append(deps, dep{m[2], m[1]})
			f.note(l)
		} else if m := forgeRe.FindStringSubmatch(l); m != nil {
			deps = append(deps, dep{m[1], m[2]})
			f.note(l)
		}
	}

	short := []string{}
	for _, d := range deps {
		switch {
		case len(install) > 0 && !slices.Contains(install, d.need): // 載入器自己算過，補那幾個就夠
		case slices.Contains(tried, d.need) || slices.Contains(lost, d.need):
			if slices.Contains(tried, d.need) && !slices.Contains(f.Gone, d.need) {
				f.Gone = append(f.Gone, d.need)
			}
			if m, ok := mods.id(d.by); ok {
				drop(m, slices.Contains(tried, d.need), d.by+" 需要 "+d.need)
			} else {
				short = append(short, "「"+d.by+"」需要「"+d.need+"」，但模組包沒有附")
			}
		case !slices.Contains(f.Need, d.need):
			f.Need = append(f.Need, d.need)
		}
	}

	if len(f.Drop)+len(blamed)+len(deps) == 0 { // 沒有寫是誰，從當掉的位置找
		if m, short, line, ok := mods.crashed(lines, seen); ok {
			drop(m, short, line)
		} else if i := slices.IndexFunc(lines, langRe.MatchString); i >= 0 {
			for _, m := range mods.mute() {
				drop(m, false, m.Name+" 的語言檔是空的")
			}
		} else if m, line, ok := mods.fatal(lines); ok {
			broken, blamed = append(broken, m), append(blamed, m.Name)
			f.note(line)
		}
	}
	if len(f.Drop)+len(f.Need)+len(short) == 0 && len(broken) > 0 && !mods.needed(broken[0]) { // 後面的常常只是被牽連，一次一個
		for _, m := range broken {
			if m.Name == broken[0].Name {
				m.Broken = true
				f.Broken = append(f.Broken, m)
			}
		}
	}
	switch {
	case len(f.Drop) > 0:
		f.Why = "這些模組在伺服器上開不起來：" + names(f.Drop)
	case len(short) > 0:
		f.Why = short[0]
	case len(f.Need) > 0:
		f.Why = "模組包少裝了伺服器也需要的模組：" + strings.Join(f.Need, "、")
	case len(blamed) > 0 && strings.HasSuffix(blamed[0], ".zip"):
		f.Why = "資料包「" + blamed[0] + "」開不起來"
	case len(blamed) > 0:
		f.Why = "模組「" + blamed[0] + "」開不起來"
	}
	return f
}

func names(l []Mod) string {
	out := []string{}
	for _, m := range l {
		out = append(out, m.Name)
	}
	return strings.Join(out, "、")
}

func (f *Finding) note(l string) {
	if l = strings.TrimSpace(l); l != "" && len(f.Lines) < 12 && !slices.Contains(f.Lines, l) {
		f.Lines = append(f.Lines, l)
	}
}

func first(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// problem 是這一段裡的錯誤那一行。
func problem(l []string) string {
	for _, s := range l {
		if errRe.MatchString(s) {
			return strings.TrimSpace(s)
		}
	}
	return "載入失敗"
}

// section 是到下一個同類標題或下一筆紀錄為止。
func section(l []string, stop *regexp.Regexp) []string {
	l = l[:min(len(l), 300)]
	if i := slices.IndexFunc(l, func(s string) bool { return stop.MatchString(s) || eventRe.MatchString(s) }); i >= 0 {
		l = l[:i]
	}
	return l
}

// event 是包含第 i 行的那一筆紀錄（從時間開頭，到下一個時間為止）。
func event(l []string, i int) []string {
	for i > 0 && !eventRe.MatchString(l[i]) {
		i--
	}
	return append([]string{l[i]}, section(l[i+1:], eventRe)...)
}

// chains 把一筆錯誤拆成主要的（第一個）和同時發生的其他幾個，每個都有自己的原因。
func chains(ev []string) [][]string {
	out, cur, deep := [][]string{nil}, 0, 0
	for _, l := range ev {
		if m := supRe.FindStringSubmatch(l); m != nil {
			out, cur, deep = append(out, nil), len(out), len(m[1])
		} else if cur > 0 && len(l)-len(strings.TrimLeft(l, "\t ")) < deep {
			cur = 0
		}
		out[cur] = append(out[cur], l)
	}
	return out
}

// absent：出錯是因為少了哪個程式，而且所有模組裡都沒有它，也就是那個模組根本沒裝。
func (s *shelf) absent(l []string) (line string, ok bool) {
	for i := len(l) - 1; i >= 0; i-- {
		c := strings.ReplaceAll(first(absentRe, l[i]), "/", ".")
		if !strings.Contains(c, ".") || frameRe.MatchString(l[i]) || own(c) {
			continue
		}
		return strings.TrimSpace(l[i]), !s.has(strings.ReplaceAll(c, ".", "/") + ".class")
	}
	return "", false
}

func own(class string) bool {
	return slices.ContainsFunc(core, func(p string) bool { return strings.HasPrefix(class, p) })
}

// owner 是出錯的地方屬於哪個模組：從最底層的原因往外找第一個在 mods 裡的。
func (s *shelf) owner(l []string) (Mod, bool) {
	at := 0
	for i, x := range l {
		if absentRe.MatchString(x) && !frameRe.MatchString(x) {
			at = i
		}
	}
	for _, part := range [][]string{l[at:], l} {
		var classes []string
		for _, x := range part {
			c := first(frameRe, x)
			if c == "" || own(c) {
				continue
			}
			if m, ok := s.file(first(jarRe, x)); ok {
				return m, true
			}
			classes = append(classes, strings.ReplaceAll(strings.TrimSuffix(c, "."), ".", "/")+".class")
		}
		if m, ok := s.class(classes); ok {
			return m, true
		}
	}
	return Mod{}, false
}

// mixin 找是哪個模組改遊戲改到一半出錯；最後面的才是最底層的原因。
func (s *shelf) mixin(ev []string) (m Mod, line string, ok bool) {
	for i := len(ev) - 1; i >= 0 && !ok; i-- {
		if frameRe.MatchString(ev[i]) {
			continue
		}
		if x := mixinRe.FindStringSubmatch(ev[i]); x != nil {
			line = strings.TrimSpace(ev[i])
			if m, ok = s.id(x[2]); !ok {
				m, ok = s.class([]string{x[1]})
			}
		}
	}
	return
}

// crashed 從最後面往前找因為少了玩家端的東西而出錯的地方，回傳那是哪個模組的程式。
// 少了別的模組（short）的，要是讓遊戲當掉的那一筆才算：很多模組會試著找選配的東西，找不到就算了。
func (s *shelf) crashed(l []string, seen witness) (m Mod, short bool, line string, ok bool) {
	for i := len(l) - 1; i >= 0; i-- {
		if !errRe.MatchString(l[i]) || frameRe.MatchString(l[i]) {
			continue
		}
		ev := event(l, i)
		if h := eventRe.FindStringSubmatch(ev[0]); h != nil && cmp.Or(h[1], h[2]) != "ERROR" && cmp.Or(h[1], h[2]) != "FATAL" {
			continue
		}
		if !seen.client(ev) {
			if !slices.ContainsFunc(ev, deadRe.MatchString) {
				continue
			}
			if line, ok := s.absent(ev); ok {
				if m, ok := s.owner(ev); ok {
					return m, true, line, true
				}
			}
			continue
		}
		if x, why, ok := s.mixin(ev); ok {
			return x, false, why, true
		}
		var classes []string
		for _, f := range ev {
			if c := first(frameRe, f); c != "" && !own(c) {
				c = strings.ReplaceAll(strings.TrimSuffix(c, "."), ".", "/") + ".class"
				if !slices.Contains(classes, c) {
					classes = append(classes, c)
				}
			}
		}
		if x, ok := s.class(classes); ok {
			return x, false, strings.TrimSpace(l[i]), true
		}
	}
	return Mod{}, false, "", false
}

// fatal 是讓遊戲當掉的那一筆錯誤，從哪個模組的程式出來的。
func (s *shelf) fatal(l []string) (Mod, string, bool) {
	for i := len(l) - 1; i >= 0; i-- {
		if !errRe.MatchString(l[i]) || frameRe.MatchString(l[i]) {
			continue
		}
		if ev := event(l, i); slices.ContainsFunc(ev, deadRe.MatchString) {
			at := 0 // 最底層的原因
			for j, x := range ev {
				if strings.HasPrefix(x, "Caused by: ") {
					at = j
				}
			}
			for _, part := range [][]string{ev[at:], ev} {
				if m, ok := s.owner(part); ok {
					return m, strings.TrimSpace(ev[max(at, 1)%len(ev)]), true
				}
			}
			return Mod{}, "", false
		}
	}
	return Mod{}, "", false
}

// needed：有沒有別的模組一定要有它。
func (s *shelf) needed(m Mod) bool {
	return len(m.IDs) > 0 && slices.ContainsFunc(s.all(), func(x Mod) bool { return x.File != m.File && slices.Contains(x.deps, m.IDs[0]) })
}

// local 把紀錄裡的路徑變成 mods 裡的檔案；不在 mods 裡的不算。
func local(p string) (string, bool) {
	p = path.Clean(strings.TrimPrefix(p, "/data/"))
	if !strings.Contains(p, "/") {
		p = "mods/" + p
	}
	return p, strings.HasPrefix(p, "mods/") && strings.HasSuffix(p, ".jar")
}
