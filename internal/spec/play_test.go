package spec

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func yes(b bool) *bool { return &b }

func TestPlayValidate(t *testing.T) {
	for _, p := range []Play{{}, {Difficulty: "peaceful"}, {Difficulty: "hard", Mode: "adventure", PVP: yes(false), Max: 1}, {Max: 100}} {
		if err := p.Validate(); err != nil {
			t.Error(p, err)
		}
	}
	for _, p := range []Play{{Difficulty: "3"}, {Difficulty: "hard\nop x"}, {Mode: "spectator"}, {Mode: "Creative"}, {Max: -1}, {Max: 101}} {
		if p.Validate() == nil {
			t.Error("不能收：", p)
		}
	}
	s := Server{ID: "0123456789ab", Name: "abc", Owner: "a", Kind: Vanilla, Version: "1.20.1", MemMB: 2048, DiskGB: 5, CPU: 1, Open: true}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Play.Mode = "x"; s.Validate() == nil {
		t.Error("整台一起驗的時候也要看")
	}
}

func TestPlayWith(t *testing.T) {
	a := Play{Difficulty: "hard", PVP: yes(true), Max: 9}
	b := a.With(Play{Mode: "creative", PVP: yes(false)})
	if b.Difficulty != "hard" || b.Mode != "creative" || *b.PVP || b.Max != 9 || !*a.PVP {
		t.Error("只換有給的：", b)
	}
}

// 1.21.9 起，互打不看 server.properties（實際開伺服器試的）。
func TestPVPRule(t *testing.T) {
	for v, want := range map[string]bool{"1.12.2": false, "1.20.1": false, "1.21": false, "1.21.8": false, "1.21.9": true, "1.21.11": true, "26.1": true, "26.4.1": true} {
		if PVPRule(v) != want {
			t.Error(v)
		}
	}
}

func TestPlayEnv(t *testing.T) {
	s := Server{Name: "abc", Kind: Vanilla, Version: "1.20.1", MemMB: 2048, Open: true}
	for _, e := range s.Env() {
		for _, k := range []string{"DIFFICULTY=", "MODE=", "FORCE_GAMEMODE=", "PVP=", "MAX_PLAYERS="} {
			if strings.HasPrefix(e, k) {
				t.Error("沒改過的要照模組包原本的：", e)
			}
		}
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), "play\"") {
		t.Error("沒改過就不用記：", string(b))
	}
	s.Play = Play{Difficulty: "hard"}
	if e := s.Env(); !slices.Contains(e, "DIFFICULTY=hard") || slices.ContainsFunc(e, func(x string) bool { return strings.HasPrefix(x, "FORCE_GAMEMODE") }) {
		t.Error("只改難度，不能順便把大家的模式也改掉：", e)
	}
	s.Play = Play{Mode: "creative", PVP: yes(false), Max: 7}
	for _, want := range []string{"MODE=creative", "FORCE_GAMEMODE=true", "PVP=FALSE", "MAX_PLAYERS=7"} {
		if !slices.Contains(s.Env(), want) {
			t.Error("少了", want, s.Env())
		}
	}
}
