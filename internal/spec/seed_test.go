package spec

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSeed(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "   ": "",
		"-4172144997902289642": "-4172144997902289642", " 123 ": "123", "+5": "5", "007": "7",
		"Glacier":             "1772835215", // 出了名的冰川地圖，網路上查得到這兩個是同一張
		"polygenelubricants":  "-2147483648",
		"9223372036854775808": "-1773151197", // 超過範圍的數字，遊戲當成文字
		"小王子":                 "23588212",
		"😀":                   "1772899",
		"a\nop x":             "-1505288894",
	} {
		if got, err := Seed(in); got != want || err != nil {
			t.Errorf("%q：%s，應該是 %s %v", in, got, want, err)
		}
	}
	if _, err := Seed(strings.Repeat("字", 101)); err == nil {
		t.Error("太長")
	}
}

func TestSeedServer(t *testing.T) {
	s := Server{ID: "0123456789ab", Name: "abc", Owner: "a", Kind: Vanilla, Version: "1.20.1", MemMB: 2048, DiskGB: 5, CPU: 1, Open: true}
	if slices.ContainsFunc(s.Env(), func(e string) bool { return strings.HasPrefix(e, "SEED=") }) {
		t.Error("沒填就照模組包的，或隨機")
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), "seed") {
		t.Error("沒填就不用記：", string(b))
	}
	s.Seed = "-12"
	if err := s.Validate(); err != nil || !slices.Contains(s.Env(), "SEED=-12") {
		t.Error(err, s.Env())
	}
	for _, x := range []string{"abc", "1\n2", "--1", "1 ", "99999999999999999999"} {
		if s.Seed = x; s.Validate() == nil {
			t.Error("主機只收數字：", x)
		}
	}
}
