package agent

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

func yes(b bool) *bool { return &b }

func (w *world) said(f string) (n int) {
	defer w.d.lock()()
	for _, l := range w.d.lines {
		if l == f {
			n++
		}
	}
	return
}

func (w *world) ready(t *testing.T, id string, at int64) {
	t.Helper()
	w.d.set(id, dock.Info{Exists: true, Running: true, Health: "healthy", StartedAt: at, MemMB: 2048})
	w.wait(t, id, "running")
}

func TestPlayRead(t *testing.T) {
	w := setup(t)
	w.k.data = t.TempDir()
	s := sv("a", "amy", 2048)
	s.Seed = "-12"
	must(t, w.a.Create(ctx, s))
	if p, err := w.a.Play(s.ID); err != nil || p.Seed != "-12" {
		t.Error("開服時填的種子要看得到：", p, err)
	}
	read := func() spec.Play {
		t.Helper()
		p, err := w.a.Play(s.ID)
		must(t, err)
		return p.Play
	}
	same := func(p spec.Play, d, m string, pvp bool, n int) {
		t.Helper()
		if p.Difficulty != d || p.Mode != m || p.PVP == nil || *p.PVP != pvp || p.Max != n {
			t.Errorf("%+v %v", p, p.PVP)
		}
	}
	same(read(), "easy", "survival", true, 20) // 還沒裝好：遊戲的預設
	f := filepath.Join(w.k.data, "server.properties")
	must(t, os.WriteFile(f, []byte("#x\r\ndifficulty = 3\ngamemode=1\npvp=false\r\nmax-players=66\nhardcore=true\n"), 0o644))
	same(read(), "hard", "creative", false, 66) // 舊版寫數字
	if p, _ := w.a.Play(s.ID); !p.Hardcore {
		t.Error("極限模式要說")
	}
	must(t, os.WriteFile(f, []byte("difficulty=<b>\ngamemode=\npvp=maybe\nmax-players=-5\n"), 0o644))
	same(read(), "easy", "survival", true, 20) // 亂寫的不要拿去畫面
	_, _, err := w.a.SetPlay(ctx, s.ID, spec.Play{Mode: "adventure"})
	must(t, err)
	same(read(), "easy", "adventure", true, 20) // 改過的為準，還沒重開也一樣
	// 使用者的資料夾裡什麼都可能有：捷徑、卡住的管道
	must(t, os.Remove(f))
	out := filepath.Join(t.TempDir(), "secret")
	must(t, os.WriteFile(out, []byte("max-players=33\n"), 0o644))
	must(t, os.Symlink(out, f))
	same(read(), "easy", "adventure", true, 20)
	must(t, os.Remove(f))
	must(t, syscall.Mkfifo(f, 0o644))
	same(read(), "easy", "adventure", true, 20)
	if _, err := w.a.Play("ffffffffffff"); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

func TestSetPlay(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 2048) // 1.20.1
	must(t, w.a.Create(ctx, s))
	set := func(p spec.Play) (bool, bool) {
		t.Helper()
		live, again, err := w.a.SetPlay(ctx, s.ID, p)
		must(t, err)
		return live, again
	}
	if live, again := set(spec.Play{Difficulty: "hard"}); live || again {
		t.Error("沒開的不要自己開起來")
	}
	w.open(t) // 重開主機程式也要記得
	must(t, w.a.Start(ctx, s.ID))
	if m := w.d.made[len(w.d.made)-1]; m.Play.Difficulty != "hard" {
		t.Errorf("要用新的設定重建容器：%+v", m)
	}
	w.ready(t, s.ID, 5)
	made := len(w.d.made)
	if live, again := set(spec.Play{Difficulty: "easy", Mode: "creative"}); !live || again {
		t.Error("難度和模式不用重開", live, again)
	}
	for _, l := range []string{"difficulty easy", "defaultgamemode creative", "gamemode creative @a"} {
		if w.said(l) != 1 {
			t.Error("沒下指令：", l, w.d.lines)
		}
	}
	if live, again := set(spec.Play{Difficulty: "easy"}); !live || again || w.said("difficulty easy") != 1 {
		t.Error("沒變就什麼都不用做", live, again, w.d.lines)
	}
	if len(w.d.made) != made {
		t.Error("不該重建")
	}
	if live, again := set(spec.Play{Max: 8, Difficulty: "normal"}); live || !again || w.said("difficulty normal") != 0 {
		t.Error("人數上限要重開，重開就全部生效了", live, again)
	}
	w.wait(t, s.ID, "starting")
	if m := w.d.made[len(w.d.made)-1].Play; m.Max != 8 || m.Difficulty != "normal" || m.Mode != "creative" {
		t.Errorf("%+v", m)
	}
	w.ready(t, s.ID, 6)
	if _, again := set(spec.Play{PVP: yes(false)}); !again {
		t.Error("舊版的互打寫在設定檔，要重開")
	}
	w.wait(t, s.ID, "starting")
	if w.said("gamerule pvp false") != 0 {
		t.Error("舊版沒有這個規則")
	}
	before := w.a.recs[s.ID].Server.Play
	if _, _, err := w.a.SetPlay(ctx, s.ID, spec.Play{Mode: "creative\nop x"}); err == nil || w.a.recs[s.ID].Server.Play != before {
		t.Error("亂填的不能收：", err)
	}
	if _, _, err := w.a.SetPlay(ctx, "ffffffffffff", spec.Play{}); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
}

// 還在安裝、還收不到指令：先記著，下次開機生效。
func TestSetPlayNotReady(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 2048)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.d.noRcon = true
	live, again, err := w.a.SetPlay(ctx, s.ID, spec.Play{Difficulty: "hard"})
	if live || again || err != nil || !w.a.recs[s.ID].Stale {
		t.Error(live, again, err)
	}
}

// 1.21.9 起互打是世界裡的規則：不用重開，但每次開好都要再說一次（還原舊世界會把規則也換回去）。
func TestPVPRule(t *testing.T) {
	w := setup(t)
	w.k.data = t.TempDir()
	s := sv("a", "amy", 2048)
	s.Version = "1.21.11"
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.ready(t, s.ID, 5)
	w.a.Sample(ctx)
	if w.said("gamerule pvp true")+w.said("gamerule pvp false") != 0 {
		t.Error("沒改過的不要動")
	}
	if live, again, err := w.a.SetPlay(ctx, s.ID, spec.Play{PVP: yes(false)}); !live || again || err != nil {
		t.Error("新版不用重開：", live, again, err)
	}
	if w.said("gamerule pvp false") != 1 {
		t.Error(w.d.lines)
	}
	w.a.Sample(ctx)
	said := w.said("gamerule pvp false")
	w.a.Sample(ctx)
	w.a.Sample(ctx)
	if n := w.said("gamerule pvp false"); n != said {
		t.Error("這次開機說過了就好：", n)
	}
	w.d.noRcon = true
	if live, _, err := w.a.SetPlay(ctx, s.ID, spec.Play{PVP: yes(true)}); live || err != nil {
		t.Error(live, err)
	}
	w.d.noRcon = false
	w.a.Sample(ctx)
	if w.said("gamerule pvp true") != 1 {
		t.Error("改的時候沒說成，等一下要補說")
	}
	_, _, err := w.a.SetPlay(ctx, s.ID, spec.Play{PVP: yes(false)})
	must(t, err)
	w.a.Sample(ctx)
	said = w.said("gamerule pvp false")
	w.ready(t, s.ID, 9) // 重開過
	w.d.noRcon = true
	w.a.Sample(ctx)
	w.d.noRcon = false
	w.a.Sample(ctx)
	w.a.Sample(ctx)
	if n := w.said("gamerule pvp false"); n != said+1 {
		t.Error("每次開好都要說，沒說成的下一輪再說：", n)
	}
	if p, err := w.a.Play(s.ID); err != nil || *p.PVP || !p.PVPLive {
		t.Error("畫面要知道這版不用重開", p, err)
	}
}

func TestPlayHTTP(t *testing.T) {
	w := setup(t)
	w.k.data = t.TempDir()
	s := sv("a", "amy", 2048)
	must(t, w.a.Create(ctx, s))
	sock := filepath.Join(t.TempDir(), "a.sock")
	ln, err := Listen(sock)
	must(t, err)
	go http.Serve(ln, Handler(w.a))
	var c agentclient.API = agentclient.New(sock)
	live, again, err := c.SetPlay(ctx, s.ID, spec.Play{Mode: "creative", PVP: yes(false)})
	if live || again || err != nil {
		t.Error(live, again, err)
	}
	p, err := c.Play(ctx, s.ID)
	if err != nil || p.Mode != "creative" || *p.PVP || p.Max != 20 || p.PVPLive {
		t.Errorf("%+v %v", p, err)
	}
	if _, _, err := c.SetPlay(ctx, s.ID, spec.Play{Max: 999}); err == nil || !strings.Contains(err.Error(), "人") {
		t.Error("原因要傳得回來：", err)
	}
}
