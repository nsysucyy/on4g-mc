package dock

import (
	"crypto/sha1"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 真的跑一次補檔的腳本，curl 換成假的。
func TestFetchScript(t *testing.T) {
	for _, x := range []string{"bash", "jq", "sha1sum"} {
		if _, err := exec.LookPath(x); err != nil {
			t.Skip("沒有 ", x)
		}
	}
	good := fmt.Sprintf("%x", sha1.Sum([]byte("good")))
	other := fmt.Sprintf("%x", sha1.Sum([]byte("other")))
	run := func(t *testing.T, dir, want, reply string) string {
		t.Helper()
		bin := t.TempDir()
		// 假的 curl：查詢時回 reply，下載時寫出 good
		os.WriteFile(filepath.Join(bin, "curl"), []byte(`#!/bin/bash
echo "$*" >> calls
for a; do [ "$p" = -o ] && o=$a; [ "$p" = -d ] && echo "$a" >> body; p=$a; done
[ -n "$REPLY_JSON" ] || exit 7
if [ -n "$o" ]; then printf good > "$o"; else printf %s "$REPLY_JSON"; fi
`), 0o755)
		c := exec.Command("bash", "-c", fetchScript, "fetch", "echo", "開機")
		c.Dir = dir
		c.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FETCH=" + want, "REPLY_JSON=" + reply}
		out, err := c.CombinedOutput()
		if err != nil || !strings.HasSuffix(string(out), "開機\n") {
			t.Fatalf("不管補不補得到，都要接著開機：%v %s", err, out)
		}
		return string(out)
	}
	file := func(sum, url string) string {
		return fmt.Sprintf(`{"%s":{"files":[{"url":"https://cdn.modrinth.com/x/other.jar","hashes":{"sha1":"%s"}},{"url":"%s","hashes":{"sha1":"%s"}}]}}`, sum, other, url, sum)
	}
	const name = "a b+[1] $(touch x);'.jar"
	d := t.TempDir()
	out := run(t, d, good+" "+name, file(good, "https://cdn.modrinth.com/x/good.jar"))
	if b, _ := os.ReadFile(filepath.Join(d, ".fetched", name)); string(b) != "good" || !strings.Contains(out, "補上") {
		t.Fatalf("%q %s", b, out)
	}
	calls := func() string { b, _ := os.ReadFile(filepath.Join(d, "calls")); return string(b) }
	if body, _ := os.ReadFile(filepath.Join(d, "body")); !strings.Contains(string(body), good) || !strings.Contains(string(body), `"sha1"`) {
		t.Errorf("%s", body)
	}
	if !strings.Contains(calls(), "good.jar") || strings.Contains(calls(), "other.jar") {
		t.Error("要挑雜湊相同的那個檔：", calls())
	}
	before := calls()
	run(t, d, good+" "+name, "") // 已經有了，不用再問
	if calls() != before {
		t.Error("重複下載")
	}
	for _, x := range []struct{ why, sum, reply, says string }{
		{"Modrinth 沒有", good, "{}", "沒有"},
		{"連不上", good, "", "連不上"},
		{"內容不對", other, file(other, "https://cdn.modrinth.com/x/y.jar"), "下載失敗"},
		{"不是 Modrinth 的網址", good, file(good, "https://evil.example/y.jar"), "沒有"},
		{"回的不是 JSON", good, "<html>", "連不上"},
	} {
		d := t.TempDir()
		out := run(t, d, x.sum+" a.jar", x.reply)
		if l, _ := filepath.Glob(d + "/.fetched/*"); len(l) != 0 || !strings.Contains(out, x.says) {
			t.Errorf("%s：%v %s", x.why, l, out)
		}
	}
}
