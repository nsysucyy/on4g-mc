package agent

import (
	"bufio"
	"context"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"on4g-mc/internal/spec"
)

// Play 是這台現在的遊戲設定：主人改過的為準，沒改過的看伺服器自己的設定檔（模組包常會自己帶一份）。
func (a *Agent) Play(id string) (now spec.PlayNow, err error) {
	root, _, err := a.folder(id, "")
	if err != nil {
		return now, err
	}
	defer root.Close()
	now = properties(root)
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.get(id)
	if err != nil {
		return now, err
	}
	now.Play, now.PVPLive, now.Seed = now.Play.With(r.Server.Play), spec.PVPRule(r.Server.Version), r.Server.Seed
	return now, nil
}

// properties 讀設定檔。檔案是使用者的，看不懂的一律當成遊戲的預設。
func properties(root *os.Root) spec.PlayNow {
	pvp := true
	now := spec.PlayNow{Play: spec.Play{Difficulty: "easy", Mode: "survival", PVP: &pvp, Max: 20}}
	f, err := root.OpenFile("server.properties", os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return now
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return now
	}
	word := func(l []string, v, old string) string { // 1.13 以前寫數字
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < len(l) {
			return l[n]
		}
		if slices.Contains(l, v) {
			return v
		}
		return old
	}
	for s := bufio.NewScanner(io.LimitReader(f, 64<<10)); s.Scan(); {
		k, v, _ := strings.Cut(s.Text(), "=")
		switch v = strings.TrimSpace(v); strings.TrimSpace(k) {
		case "difficulty":
			now.Difficulty = word(spec.Difficulties, v, now.Difficulty)
		case "gamemode":
			now.Mode = word(spec.Modes, v, now.Mode)
		case "pvp":
			pvp = v != "false"
		case "max-players":
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
				now.Max = n
			}
		case "hardcore":
			now.Hardcore = v == "true"
		}
	}
	return now
}

// SetPlay 改遊戲設定，只動有給的。live：已經生效；restarted：有的要重開才算數，已經在重開了；都不是就下次開機生效。
func (a *Agent) SetPlay(ctx context.Context, id string, to spec.Play) (live, restarted bool, err error) {
	ctx = context.WithoutCancel(ctx)
	lines, running, restarted, err := a.keepPlay(ctx, id, to)
	if err != nil || !running || restarted {
		return false, restarted, err
	}
	for _, line := range lines {
		if _, err := a.d.Command(ctx, id, line); err != nil {
			log.Printf("%s 還不能下指令，重開後才會生效：%v", id, err)
			return false, false, nil
		}
	}
	return true, false, nil
}

func (a *Agent) keepPlay(ctx context.Context, id string, to spec.Play) (lines []string, running, restarted bool, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return
	}
	if err = to.Validate(); err != nil {
		return
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil {
		return
	}
	old, stale := r.Server, r.Stale
	was, rule, again := old.Play, spec.PVPRule(old.Version), to.Max != 0 && to.Max != old.Play.Max
	if to.Difficulty != "" && to.Difficulty != was.Difficulty {
		lines = append(lines, "difficulty "+to.Difficulty)
	}
	if to.Mode != "" && to.Mode != was.Mode {
		lines = append(lines, "defaultgamemode "+to.Mode, "gamemode "+to.Mode+" @a")
	}
	if to.PVP != nil && (was.PVP == nil || *was.PVP != *to.PVP) {
		if again = again || !rule; rule {
			lines = append(lines, pvpLine(*to.PVP))
			defer func() { // 這次要是沒說成，rules 會再說一次
				u := a.use[id]
				u.ruled = 0
				a.use[id] = u
			}()
		}
	}
	if len(lines) == 0 && !again {
		return nil, i.Running, false, nil
	}
	r.Server.Play, r.Stale = was.With(to), true
	if err = a.save(); err != nil {
		r.Server, r.Stale = old, stale
		return
	}
	if again = again && i.Running; again {
		a.close(r, true, false)
	}
	return lines, i.Running, again, nil
}

func pvpLine(on bool) string { return "gamerule pvp " + strconv.FormatBool(on) }

// rules 每次開好以後說一次互打的規則。規則存在世界裡，還原舊世界會跟著變回去；設定檔對新版沒有用。
func (a *Agent) rules(ctx context.Context, id string, st spec.Status) {
	a.mu.Lock()
	r := a.recs[id]
	if r == nil || st.State != "running" || r.Server.Play.PVP == nil || !spec.PVPRule(r.Server.Version) || a.use[id].ruled == st.StartedAt {
		a.mu.Unlock()
		return
	}
	on := *r.Server.Play.PVP
	a.mu.Unlock()
	if _, err := a.d.Command(ctx, id, pvpLine(on)); err != nil {
		return // 剛開好還很忙，下一輪再說
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recs[id] == r && r.Server.Play.PVP != nil && *r.Server.Play.PVP == on {
		u := a.use[id]
		u.ruled = st.StartedAt
		a.use[id] = u
	}
}
