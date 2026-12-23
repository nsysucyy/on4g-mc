package routes

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "routes.json")
	if err := Write(p, map[string]string{"amy": "10.231.0.10:25565"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != `{"mappings":{"amy.mc.onlte.com":"10.231.0.10:25565"}}` {
		t.Errorf("%s", b)
	}
	if err := Write(p, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ = os.ReadFile(p); string(b) != `{"mappings":{}}` {
		t.Errorf("清空後 %s", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o644 {
		t.Errorf("mc-router 是別的帳號，要讀得到：%v", st.Mode())
	}
	if l, _ := os.ReadDir(dir); len(l) != 1 {
		t.Errorf("留下暫存檔 %v", l)
	}
}
