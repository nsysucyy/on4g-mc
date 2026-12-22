package agent

import (
	"bufio"
	"io"
	"regexp"
	"strings"
	"time"

	"on4g-mc/internal/dock"
)

const (
	patience = 30 * time.Minute // 大型模組包第一次安裝會很久
	maxLines = 20
	maxRunes = 500
)

var hints = []struct{ find, reason string }{
	{"UnsupportedClassVersionError", "Java 版本不合，檢查遊戲版本有沒有選對"},
	{"OutOfMemoryError", "記憶體不夠，調高上限或減少模組"},
	{"Unable to locate requested project", "找不到這個模組包，檢查網址有沒有貼對"},
	{"No files are available for the project", "這個模組包沒有這個遊戲版本，到模組包頁面看它支援哪些版本"},
	{"not available from ", "沒有這個遊戲版本可以裝，換一個版本試試"},
	{"'install-fabric-loader' command failed", "沒有這個遊戲版本可以裝，換一個版本試試"},
	{"Could not resolve user from Playerdb", "找不到 Minecraft ID，檢查白名單有沒有打錯"},
	{"Failed to auto-install CurseForge modpack", "CurseForge 模組包裝不起來：網址或版本不對，或有模組不開放自動下載"},
}

// Classify 把 Docker 的狀態翻成使用者看得懂的狀態。只有 error 會附原因。
func Classify(i dock.Info, installedOnce bool, last []string, now time.Time) (state, reason string) {
	if i.Running {
		old := now.Sub(time.Unix(i.StartedAt, 0)) > patience
		switch {
		case i.Health == "healthy":
			return "running", ""
		case installedOnce && old:
			return "error", "伺服器沒有回應，試試重開"
		case installedOnce:
			return "starting", ""
		case old:
			return "error", "安裝超過 30 分鐘還沒好，看下面最後幾行"
		}
		return "installing", ""
	}
	if i.OOM {
		return "error", "記憶體不夠，調高上限或減少模組"
	}
	if !i.Exists || i.StartedAt == 0 || i.ExitCode == 0 {
		return "stopped", ""
	}
	text := strings.Join(last, "\n")
	for _, h := range hints {
		if strings.Contains(text, h.find) {
			return "error", h.reason
		}
	}
	return "error", "啟動失敗，看下面最後幾行"
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func lastLines(r io.Reader) []string {
	out := []string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		l := strings.TrimSpace(ansi.ReplaceAllString(sc.Text(), ""))
		if l == "" {
			continue
		}
		if r := []rune(l); len(r) > maxRunes {
			l = string(r[:maxRunes-1]) + "…"
		}
		out = append(out, l)
	}
	return out[max(0, len(out)-maxLines):]
}
