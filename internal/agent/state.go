package agent

import (
	"bufio"
	"io"
	"regexp"
	"strings"
	"time"

	"on4g-mc/internal/dock"
	"on4g-mc/internal/doctor"
	"on4g-mc/internal/spec"
)

const (
	patience = 30 * time.Minute // 大型模組包第一次安裝會很久
	maxLines = 20
	maxRunes = 500
	unknown  = "啟動失敗，看下面最後幾行"
)

const withdrawn = "作者把這個模組包的這一版下架了，重開時裝不起來。有新版的話按更新就能開，沒有的話請通知管理員"

var hints = []struct{ find, reason string }{
	{"UnsupportedClassVersionError", "Java 版本不合，檢查遊戲版本有沒有選對"},
	{"OutOfMemoryError", doctor.Memory},
	{"Unable to locate requested project", "找不到這個模組包，檢查網址有沒有貼對"},
	{"No files are available for the project", "這個模組包沒有這個遊戲版本，到模組包頁面看它支援哪些版本"},
	{"not available from ", "沒有這個遊戲版本可以裝，換一個版本試試"},
	{"Minecraft version '", "沒有這個遊戲版本可以裝，換一個版本試試"},
	{"'install-fabric-loader' command failed", "沒有這個遊戲版本可以裝，換一個版本試試"},
	{"Could not resolve user from Playerdb", "找不到 Minecraft ID，檢查白名單有沒有打錯"},
	{"does not exist, requested for project", withdrawn},
	{"Requested file ID ", withdrawn},
	{"Unknown mod '", "找不到這個模組包，檢查網址有沒有貼對"},
	{"No matching files found for mod", "這個模組包沒有這個遊戲版本，到模組包頁面看它支援哪些版本"},
	{"not allowed for project distribution", "這個模組包的作者不開放自動下載，伺服器裝不了。看看 Modrinth 上有沒有同一個包，或換一個"},
	{"have disallowed project distribution", "這個模組包裡有模組的作者不開放自動下載，伺服器裝不齊。看看 Modrinth 上有沒有同一個包，或換一個"},
	{"Failed to auto-install CurseForge modpack", "CurseForge 模組包裝不起來，看下面最後幾行"},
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
		return "error", doctor.Memory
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
	return "error", unknown
}

var frame = regexp.MustCompile(`^at \S+\(.*\)|^\.\.\. \d+ (?:more|common frames omitted)$`)

// lastLines 是最後一次開機的最後幾行。Java 的程式位置動輒上百行，會把真正的原因擠掉，不要。
func lastLines(r io.Reader) []string {
	out := []string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		l := strings.TrimSpace(spec.Clean(sc.Text()))
		if l == "" || frame.MatchString(l) {
			continue
		}
		if strings.Contains(l, "[init] Running as uid=") {
			out = out[:0]
		}
		if r := []rune(l); len(r) > maxRunes {
			l = string(r[:maxRunes-1]) + "…"
		}
		out = append(out, l)
	}
	return out[max(0, len(out)-maxLines):]
}
