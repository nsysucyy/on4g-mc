// Package spec 是 mcweb 與 mcagent 共用的型別和驗證規則。
// mcagent 不信任 mcweb，收到的東西會用同一套規則再驗一次。
package spec

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Kind string

const (
	Vanilla    Kind = "vanilla"
	Forge      Kind = "forge"
	NeoForge   Kind = "neoforge"
	Fabric     Kind = "fabric"
	Modrinth   Kind = "modrinth"
	CurseForge Kind = "curseforge"
)

type Server struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Owner   string   `json:"owner"`
	Kind    Kind     `json:"kind"`
	Version string   `json:"version"` // 遊戲版本，例 1.20.1
	Pack    string   `json:"pack"`    // modrinth：代號或網址；curseforge：網址；其他留空
	MemMB   int      `json:"mem_mb"`
	DiskGB  int      `json:"disk_gb"`
	CPU     float64  `json:"cpu"`
	Players []string `json:"players"` // 進白名單；第一個同時是 OP
}

type Status struct {
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Reason     string   `json:"reason"`
	LastLines  []string `json:"last_lines"`
	MemUsedMB  int      `json:"mem_used_mb"`
	CPUPercent float64  `json:"cpu_percent"`
	StartedAt  int64    `json:"started_at"`
}

type Host struct {
	PoolMB     int `json:"pool_mb"`
	UsedMB     int `json:"used_mb"`
	DiskFreeGB int `json:"disk_free_gb"`
}

var (
	idRe       = regexp.MustCompile(`^[0-9a-f]{12}$`)
	nameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,18}[a-z0-9]$`)
	playerRe   = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)
	versionRe  = regexp.MustCompile(`^(1|2[6-9]|[3-9][0-9])\.([0-9]{1,2})(?:\.([0-9]{1,2}))?$`)
	slugRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{1,63}$`)
	modrinthRe = regexp.MustCompile(`^/modpack/[A-Za-z0-9_-]{1,64}(/version/[A-Za-z0-9._+-]{1,64})?/?$`)
	curseRe    = regexp.MustCompile(`^/minecraft/modpacks/[A-Za-z0-9_-]{1,100}(/files/[0-9]{1,10})?/?$`)
	reserved   = strings.Fields("www mc api admin mail sso status test play root")
)

func ValidID(id string) bool { return idRe.MatchString(id) }

// JavaTag 依遊戲版本挑映像檔的 Java 版本（對照 Mojang 官方版本清單的 javaVersion；
// 1.17 官方是 16，映像檔的 16 已停止維護，用 17）。
func JavaTag(version string) (string, error) {
	m := versionRe.FindStringSubmatch(version)
	if m == nil {
		return "", errors.New("遊戲版本要寫成像 1.20.1 這樣")
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	switch {
	case major >= 26:
		return "java25", nil
	case minor < 17:
		return "java8", nil
	case minor < 20 || minor == 20 && patch <= 4:
		return "java17", nil
	}
	return "java21", nil
}

// Validate 的錯誤文字會直接給使用者看。
func (s Server) Validate() error {
	if !ValidID(s.ID) {
		return errors.New("伺服器編號不正確")
	}
	if s.Owner == "" {
		return errors.New("缺少擁有者")
	}
	if !nameRe.MatchString(s.Name) {
		return errors.New("名字要 3 到 20 個字，只能用小寫英文、數字和 -，頭尾不能是 -")
	}
	if slices.Contains(reserved, s.Name) {
		return errors.New("這個名字是保留的，換一個吧")
	}
	java, err := JavaTag(s.Version)
	if err != nil {
		return err
	}
	if err := s.validatePack(java); err != nil {
		return err
	}
	minMem := 2048
	if s.Kind == Vanilla {
		minMem = 1024
	}
	if s.MemMB < minMem {
		return fmt.Errorf("記憶體至少要 %d GB", minMem/1024)
	}
	if s.DiskGB < 5 {
		return errors.New("硬碟至少要 5 GB")
	}
	if !(s.CPU >= 0.5) {
		return errors.New("CPU 至少要 0.5 核")
	}
	if len(s.Players) < 1 || len(s.Players) > 20 {
		return errors.New("請填 1 到 20 個 Minecraft ID")
	}
	for _, p := range s.Players {
		if !playerRe.MatchString(p) {
			return errors.New("Minecraft ID 是 3 到 16 個英文、數字或底線")
		}
	}
	return nil
}

func (s Server) validatePack(java string) error {
	switch s.Kind {
	case Vanilla, Forge, NeoForge, Fabric:
		if s.Pack != "" {
			return errors.New("這個類型不用填模組包")
		}
	case Modrinth:
		if !slugRe.MatchString(s.Pack) && !packURL(s.Pack, "modrinth.com", modrinthRe) {
			return errors.New("請貼 Modrinth 模組包的網址，像 https://modrinth.com/modpack/…")
		}
	case CurseForge:
		if !packURL(s.Pack, "www.curseforge.com", curseRe) {
			return errors.New("請貼 CurseForge 模組包的網址，像 https://www.curseforge.com/minecraft/modpacks/…")
		}
		if java == "java8" {
			return errors.New("CurseForge 模組包目前只支援遊戲版本 1.17 以上")
		}
	default:
		return errors.New("不認得的伺服器類型")
	}
	return nil
}

func packURL(raw, host string, path *regexp.Regexp) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == host && u.User == nil &&
		u.RawQuery == "" && u.Fragment == "" && path.MatchString(u.EscapedPath())
}

// Env 是交給映像檔的環境變數。只由已驗證的欄位組成。
func (s Server) Env() []string {
	env := []string{
		"EULA=TRUE",
		"VERSION=" + s.Version,
		fmt.Sprintf("MEMORY=%dM", s.MemMB*75/100), // 留四分之一給 Java 本身
		"ONLINE_MODE=TRUE",
		"ENABLE_WHITELIST=TRUE",
		"ENFORCE_WHITELIST=TRUE",
		"WHITELIST=" + strings.Join(s.Players, ","),
		"OPS=" + s.Players[0],
		"MOTD=" + s.Name,
		"TZ=Asia/Taipei",
	}
	switch s.Kind {
	case Modrinth:
		return append(env, "TYPE=MODRINTH", "MODRINTH_MODPACK="+s.Pack)
	case CurseForge:
		return append(env, "TYPE=AUTO_CURSEFORGE", "CF_PAGE_URL="+s.Pack)
	}
	return append(env, "TYPE="+strings.ToUpper(string(s.Kind)))
}
