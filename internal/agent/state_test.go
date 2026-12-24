package agent

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"on4g-mc/internal/dock"
)

func TestClassify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	up := func(ago time.Duration, health string) dock.Info {
		return dock.Info{Exists: true, Running: true, Health: health, StartedAt: now.Add(-ago).Unix()}
	}
	dead := func(code int) dock.Info {
		return dock.Info{Exists: true, ExitCode: code, StartedAt: now.Add(-time.Minute).Unix()}
	}
	oom := dead(137)
	oom.OOM = true
	cases := []struct {
		name      string
		info      dock.Info
		installed bool
		lines     string
		state     string
		reason    string // 要包含的字
	}{
		{"還沒開過", dock.Info{Exists: true}, false, "", "stopped", ""},
		{"容器不見", dock.Info{}, true, "", "stopped", ""},
		{"安裝 29 分鐘", up(29*time.Minute, "unhealthy"), false, "", "installing", ""},
		{"安裝 31 分鐘", up(31*time.Minute, "unhealthy"), false, "", "error", "30 分鐘"},
		{"裝過，啟動中", up(5*time.Minute, "unhealthy"), true, "", "starting", ""},
		{"裝過，一直沒回應", up(31*time.Minute, "unhealthy"), true, "", "error", "沒有回應"},
		{"開好了", up(time.Hour, "healthy"), true, "", "running", ""},
		{"第一次就開好", up(time.Minute, "healthy"), false, "", "running", ""},
		{"記憶體爆掉", oom, true, "", "error", "記憶體不夠"},
		{"Java 記憶體爆掉", dead(1), true, "java.lang.OutOfMemoryError: Java heap space", "error", "記憶體不夠"},
		{"正常關機", dead(0), true, "", "stopped", ""},
		{"Java 版本", dead(1), true, "java.lang.UnsupportedClassVersionError: x", "error", "Java 版本不合"},
		// 以下訊息是 2026-12-22 實際跑映像檔得到的
		{"模組包不存在", dead(1), false, "ERROR : Invalid parameter provided for 'install-modrinth-modpack' command: Unable to locate requested project given no-such", "error", "找不到這個模組包"},
		{"模組包沒這版", dead(1), false, "No files are available for the project 'Fabulously Optimized' for loader null and Minecraft version 1.17.0", "error", "沒有這個遊戲版本"},
		{"Forge 沒這版", dead(1), false, "Minecraft version 1.20.99 not available from Forge", "error", "沒有這個遊戲版本"},
		{"Fabric 沒這版", dead(1), false, "ERROR : 'install-fabric-loader' command failed. Version is 1.82.2: HTTP request of https://meta.fabricmc.net/v2/versions/loader/1.20.99 failed with 400 Bad Request", "error", "沒有這個遊戲版本"},
		{"玩家不存在", dead(2), false, "Could not resolve user from Playerdb: zz_nobody", "error", "找不到 Minecraft ID"},
		{"認不出來", dead(1), true, "boom", "error", "看下面最後幾行"},
	}
	for _, c := range cases {
		state, reason := Classify(c.info, c.installed, []string{"前一行", c.lines}, now)
		if state != c.state || !strings.Contains(reason, c.reason) || (state == "error") != (reason != "") {
			t.Errorf("%s: 得到 %s %q", c.name, state, reason)
		}
	}
}

// CurseForge 裝不起來有好幾種原因，要各講各的。真正的原因在一大串 Java 位置的最上面。
func TestCurseForgeReasons(t *testing.T) {
	b, err := os.ReadFile("testdata/curseforge-unknown.log")
	must(t, err)
	failed := dock.Info{Exists: true, StartedAt: 1, ExitCode: 1}
	last := lastLines(bytes.NewReader(b))
	if _, why := Classify(failed, false, last, time.Now()); !strings.Contains(why, "網址") || strings.Contains(why, "下載") {
		t.Errorf("%s\n%s", why, strings.Join(last, "\n"))
	}
	if n := strings.Count(strings.Join(last, "\n"), "Unknown mod"); n != 1 || slices.ContainsFunc(last, func(l string) bool { return strings.HasPrefix(l, "at ") }) {
		t.Errorf("只留最後一次、不留程式位置：\n%s", strings.Join(last, "\n"))
	}
	for line, want := range map[string]string{
		"No matching files found for mod 'x' (5) using fileMatcher 'null': []":                                                                "沒有這個遊戲版本",
		"The modpack authors have indicated this file is not allowed for project distribution. Please download the client zip":                "這個模組包的作者不開放",
		"The authors of the mod 'Cool' have disallowed project distribution. Manually download the file 'cool.jar' from":                      "有模組的作者不開放",
		"ERROR : Invalid parameter provided for 'install-modrinth-modpack' command: Version AAAAAAAA does not exist, requested for project x": "下架",
		"ERROR : Invalid parameter provided for 'install-vanilla' command: Minecraft version '1.20.99' is not valid":                          "沒有這個遊戲版本",
		"Requested file ID 7243862 for project 829758 not found":                                                                              "下架",
	} {
		if _, why := Classify(failed, false, []string{line, "[init] [ERROR] Failed to auto-install CurseForge modpack"}, time.Now()); !strings.Contains(why, want) {
			t.Errorf("%s → %s", line, why)
		}
	}
}

func TestLastLines(t *testing.T) {
	var b strings.Builder
	for i := range 30 {
		fmt.Fprintf(&b, "\x1b[1;31m第 %d 行\x1b[0;39m\r\n", i)
	}
	got := lastLines(strings.NewReader(b.String() + "\n"))
	if len(got) != 20 || got[0] != "第 10 行" || got[19] != "第 29 行" {
		t.Errorf("%q", got)
	}
	long := lastLines(strings.NewReader(strings.Repeat("長", 5000)))
	if len(long) != 1 || len([]rune(long[0])) > 500 {
		t.Error("太長的行要截短")
	}
	if !slices.Equal(lastLines(strings.NewReader("")), []string{}) {
		t.Error("空的")
	}
}
