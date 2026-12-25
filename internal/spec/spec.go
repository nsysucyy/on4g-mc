// Package spec 是 mcweb 與 mcagent 共用的型別和驗證規則。
// mcagent 不信任 mcweb，收到的東西會用同一套規則再驗一次。
package spec

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// UserError 是可以直接給使用者看的錯誤；其他錯誤一律只寫進紀錄。
type UserError string

func (e UserError) Error() string { return string(e) }

func Say(format string, args ...any) error { return UserError(fmt.Sprintf(format, args...)) }

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// Clean 拿掉終端機的顏色碼和多餘的換行。
func Clean(line string) string { return strings.TrimRight(ansi.ReplaceAllString(line, ""), " \r\n") }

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
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Owner   string            `json:"owner"`
	Kind    Kind              `json:"kind"`
	Version string            `json:"version"`        // 遊戲版本，例 1.20.1
	Pack    string            `json:"pack"`           // modrinth：代號或網址；curseforge：網址；其他留空
	File    string            `json:"file,omitempty"` // 模組包鎖定在哪一版（Modrinth 的版本 id、CurseForge 的檔案編號）；空的是還沒裝好過；只有 mcagent 在用
	MemMB   int               `json:"mem_mb"`
	DiskGB  int               `json:"disk_gb"`
	CPU     float64           `json:"cpu"`
	Players []string          `json:"players"`           // 進白名單；第一個同時是 OP
	Public  bool              `json:"public"`            // 有不用登入的狀態頁；只有網頁在用
	Mute    bool              `json:"mute,omitempty"`    // 出錯時不要寄信；只有網頁在用
	Open    bool              `json:"open"`              // 不用白名單，知道網址的人都能進
	Removed []string          `json:"removed,omitempty"` // 從模組包拿掉的檔案，安裝程式不要補回來；只有 mcagent 在用
	Skip    map[string]string `json:"skip,omitempty"`    // 同上，檔案在 CurseForge 上的名字；它的安裝程式不看檔名
	Need    []string          `json:"need,omitempty"`    // 安裝程式漏裝、伺服器也需要的模組 id；只有 mcagent 在用
	Seed    string            `json:"seed,omitempty"`    // 開服時填的地圖種子，已經換成數字；只有 mcagent 在用
	Play    Play              `json:"play,omitzero"`     // 主人在網頁上改過的遊戲設定；只有 mcagent 在用
	Fetch   []Fetch           `json:"fetch,omitempty"`   // CurseForge 不給自動下載，要從 Modrinth 補的檔案；只有 mcagent 在用
}

// Fetch 是一個要從 Modrinth 補的檔案。用雜湊找，保證跟模組包要的是同一個。
type Fetch struct {
	SHA1 string `json:"sha1"`
	Name string `json:"name"` // 檔名
	Mod  string `json:"mod"`  // 給人看的名字
}

type Status struct {
	ID         string      `json:"id"`
	State      string      `json:"state"`
	Reason     string      `json:"reason"`
	LastLines  []string    `json:"last_lines"`
	MemUsedMB  int         `json:"mem_used_mb"`
	CPUPercent float64     `json:"cpu_percent"`
	StartedAt  int64       `json:"started_at"`
	Online     int         `json:"online"`
	MaxPlayers int         `json:"max_players"` // 0 是還沒問到
	NetRx      int64       `json:"net_rx"`      // 這次開機以來收進的位元組
	NetTx      int64       `json:"net_tx"`
	Check      string      `json:"check"` // 上次每 5 分鐘的連線測試：ok、fail；空的是沒有測
	CheckMS    int         `json:"check_ms"`
	CheckedAt  int64       `json:"checked_at"`
	Asleep     bool        `json:"asleep"`   // 太久沒人玩，自動關機的
	SleepAt    int64       `json:"sleep_at"` // 一直沒人的話，什麼時候休眠；0 是不會
	ReadyAt    int64       `json:"ready_at"` // 正在開機，估計什麼時候好
	Clock      int         `json:"clock"`    // 遊戲裡的時間（0–23999，0 是早上六點），在 ClockAt 問到的
	ClockAt    int64       `json:"clock_at"` // 0 是不知道
	ClockRuns  bool        `json:"clock_runs"`
	Bundle     *Bundle     `json:"bundle"` // 打包下載；沒打包過是 null
	Backups    Backups     `json:"backups"`
	Tasks      []TaskState `json:"tasks"` // 排程
	Release    Release     `json:"release"`
	Dropped    []string    `json:"dropped"` // 自動拿掉的模組，在伺服器上開不起來
	Short      []string    `json:"short"`   // 自動拿掉的模組，少了它需要的別的模組
	Broken     []string    `json:"broken"`  // 自動拿掉的模組，自己出錯
	Added      []string    `json:"added"`   // 自動補回來的
	Fetched    []string    `json:"fetched"` // CurseForge 不給自動下載，改從 Modrinth 補的
}

// File 是資料夾裡的一個東西。
type File struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
	At   int64  `json:"at"`
}

// Bundle 是打包下載的進度。
type Bundle struct {
	State   string `json:"state"` // packing、ready、error
	Percent int    `json:"percent"`
	Size    int64  `json:"size"`
	At      int64  `json:"at"`
	Until   int64  `json:"until"` // 留到什麼時候
	Error   string `json:"error"`
}

// Release 是模組包裝的是哪一版。版本不會自己變，主人按了更新才換。
type Release struct {
	File  string `json:"file"`   // 空的是還不知道
	Was   string `json:"was"`    // 上次更新前的那一版，還可以換回去；空的是沒有
	WasAt int64  `json:"was_at"` // 更新前存的世界，是哪一份備份；0 是那時候還沒有世界
	Error string `json:"error"`  // 上次更新或換回失敗的原因
}

// Backups 是世界的備份。
type Backups struct {
	Job     string   `json:"job"` // 正在做的：backup、restore；空的是沒有
	Percent int      `json:"percent"`
	Error   string   `json:"error"` // 上次備份或還原失敗的原因
	List    []Backup `json:"list"`  // 新的在前面
}

type Backup struct {
	At   int64  `json:"at"`
	Kind string `json:"kind"` // auto、manual、before（還原前自動存的）、update（更新模組包前自動存的）
	Size int64  `json:"size"`
}

// Access 是誰可以進來。
type Access struct {
	Open    bool     `json:"open"`
	Players []string `json:"players"`
}

// Size 是開好以後還能改的大小。
type Size struct {
	MemMB int     `json:"mem_mb"`
	CPU   float64 `json:"cpu"`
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
	fileRe     = map[Kind]*regexp.Regexp{Modrinth: regexp.MustCompile(`^[A-Za-z0-9]{8}$`), CurseForge: regexp.MustCompile(`^[1-9][0-9]{0,9}$`)}
	reserved   = strings.Fields("www mc api admin mail sso status test play root")
)

func ValidID(id string) bool { return idRe.MatchString(id) }

func ValidPlayer(name string) bool { return playerRe.MatchString(name) }

// JavaTag 依遊戲版本挑映像檔的 Java 版本（對照 Mojang 官方版本清單的 javaVersion；
// 1.17 官方是 16，映像檔的 16 已停止維護，用 17）。
func JavaTag(version string) (string, error) {
	m := versionRe.FindStringSubmatch(version)
	if m == nil {
		return "", Say("遊戲版本要寫成像 1.20.1 這樣")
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
		return Say("伺服器編號不正確")
	}
	if s.Owner == "" {
		return Say("缺少擁有者")
	}
	if !nameRe.MatchString(s.Name) {
		return Say("名字要 3 到 20 個字，只能用小寫英文、數字和 -，頭尾不能是 -")
	}
	if slices.Contains(reserved, s.Name) {
		return Say("這個名字是保留的，換一個吧")
	}
	java, err := JavaTag(s.Version)
	if err != nil {
		return err
	}
	if err := s.validatePack(java); err != nil {
		return err
	}
	if s.File != "" && (fileRe[s.Kind] == nil || !fileRe[s.Kind].MatchString(s.File)) {
		return Say("模組包的版本不正確")
	}
	minMem := 2048
	if s.Kind == Vanilla {
		minMem = 1024
	}
	if s.MemMB < minMem {
		return Say("記憶體至少要 %d GB", minMem/1024)
	}
	if s.DiskGB < 5 {
		return Say("硬碟至少要 5 GB")
	}
	if !(s.CPU >= 0.5) {
		return Say("CPU 至少要 0.5 核")
	}
	if len(s.Players) < 1 && !s.Open || len(s.Players) > 20 {
		return Say("請填 1 到 20 個 Minecraft ID")
	}
	for _, p := range s.Players {
		if !playerRe.MatchString(p) {
			return Say("Minecraft ID 是 3 到 16 個英文、數字或底線")
		}
	}
	if s.Seed != "" && !seedRe.MatchString(s.Seed) {
		return Say("地圖種子不正確")
	}
	return s.Play.Validate()
}

func (s Server) validatePack(java string) error {
	switch s.Kind {
	case Vanilla, Forge, NeoForge, Fabric:
		if s.Pack != "" {
			return Say("這個類型不用填模組包")
		}
	case Modrinth:
		if !slugRe.MatchString(s.Pack) && !packURL(s.Pack, "modrinth.com", modrinthRe) {
			return Say("請貼 Modrinth 模組包的網址，像 https://modrinth.com/modpack/…")
		}
	case CurseForge:
		if !packURL(s.Pack, "www.curseforge.com", curseRe) {
			return Say("請貼 CurseForge 模組包的網址，像 https://www.curseforge.com/minecraft/modpacks/…")
		}
		if java == "java8" {
			return Say("CurseForge 模組包目前只支援遊戲版本 1.17 以上")
		}
	default:
		return Say("不認得的伺服器類型")
	}
	return nil
}

func packURL(raw, host string, path *regexp.Regexp) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == host && u.User == nil &&
		u.RawQuery == "" && u.Fragment == "" && path.MatchString(u.EscapedPath())
}

// Pinned 是指到鎖定那一版的網址。安裝程式以網址裡的版本為準，所以版本要寫進去，使用者貼的網址本來有寫也要換掉。
func (s Server) Pinned() string {
	if s.File == "" {
		return s.Pack
	}
	p := s.Pack
	if !strings.Contains(p, "/") {
		p = "https://modrinth.com/modpack/" + p
	}
	part := "/version/"
	if s.Kind == CurseForge {
		part = "/files/"
	}
	p, _, _ = strings.Cut(p, part)
	return strings.TrimSuffix(p, "/") + part + s.File
}

var word = regexp.MustCompile(`[a-z0-9]+`)

// needFiles 把模組 id 變成比對檔名的規則：fabric_api 可能叫 fabric-api-0.92.jar。
func (s Server) needFiles() (out []string) {
	for _, id := range s.Need {
		if w := word.FindAllString(strings.ToLower(id), -1); len(w) > 0 {
			out = append(out, "/(?i)(^|\\/)"+strings.Join(w, "[-_ .]?")+"/")
		}
	}
	return
}

func each(l []string, f func(string) string) (out []string) {
	for _, x := range l {
		out = append(out, f(x))
	}
	return
}

// 光說「缺了不用補」不夠：有的模組包每次開機都會重裝，還要說「不要裝」。
// exactly 是只比對這個檔案的規則；逗號、# 和換行對安裝程式有特別意思，換成任意一個字。
func exactly(p string) string {
	return `/(^|\/)` + strings.NewReplacer(",", ".", "#", ".", "\n", ".").Replace(regexp.QuoteMeta(p)) + "$/"
}

func glob(p string) string {
	return strings.NewReplacer(",", "?", "#", "?", "*", "?", "\n", "?").Replace(p)
}

// needSlugs 猜 CurseForge 上的名字；猜錯了安裝程式只會提醒，不會失敗。
func (s Server) needSlugs() (out []string) {
	for _, id := range s.Need {
		if w := word.FindAllString(strings.ToLower(id), -1); len(w) > 0 {
			out = append(out, strings.Join(w, "-"))
		}
	}
	return
}

// Env 是交給映像檔的環境變數。只由已驗證的欄位組成。
func (s Server) Env() []string {
	env := []string{
		"EULA=TRUE",
		"VERSION=" + s.Version,
		fmt.Sprintf("MEMORY=%dM", s.MemMB*75/100), // 留四分之一給 Java 本身
		"ONLINE_MODE=TRUE",
		"MOTD=" + s.Name,
		"TZ=Asia/Taipei",
	}
	if s.Open {
		env = append(env, "ENABLE_WHITELIST=FALSE", "ENFORCE_WHITELIST=FALSE")
	} else { // 名單以網頁上的為準，不然拿掉的人重開後又會回來
		env = append(env, "ENABLE_WHITELIST=TRUE", "ENFORCE_WHITELIST=TRUE", "EXISTING_WHITELIST_FILE=SYNCHRONIZE",
			"WHITELIST="+strings.Join(s.Players, ","))
	}
	if len(s.Players) > 0 {
		env = append(env, "OPS="+s.Players[0])
	}
	if s.Seed != "" {
		env = append(env, "SEED="+s.Seed)
	}
	env = append(env, s.Play.env()...)
	switch s.Kind {
	case Modrinth: // IGNORE_MISSING：不然刪掉的模組重開後又會被裝回來
		// alpha+：有正式版就用正式版，作者只發測試版的也裝得起來
		return append(env, "TYPE=MODRINTH", "MODRINTH_MODPACK="+s.Pinned(), "MODRINTH_MODPACK_VERSION_TYPE=alpha+",
			"MODRINTH_IGNORE_MISSING_FILES="+strings.Join(s.Removed, "\n"), "MODRINTH_EXCLUDE_FILES="+strings.Join(each(s.Removed, exactly), "\n"), "MODRINTH_OVERRIDES_EXCLUSIONS="+strings.Join(each(s.Removed, glob), "\n"),
			"MODRINTH_FORCE_INCLUDE_FILES="+strings.Join(s.needFiles(), "\n"))
	case CurseForge:
		if len(s.Fetch) > 0 { // dock/fetch.sh 會去補，放在安裝程式會找的地方
			l := []string{}
			for _, x := range s.Fetch {
				l = append(l, x.SHA1+" "+x.Name)
			}
			env = append(env, "FETCH="+strings.Join(l, "\n"), "CF_DOWNLOADS_REPO=/data/.fetched")
		}
		return append(env, "TYPE=AUTO_CURSEFORGE", "CF_PAGE_URL="+s.Pinned(), "CF_IGNORE_MISSING_FILES="+strings.Join(s.Removed, "\n"),
			"CF_EXCLUDE_MODS="+strings.Join(slices.Sorted(maps.Values(s.Skip)), "\n"), "CF_OVERRIDES_EXCLUSIONS="+strings.Join(each(s.Removed, glob), "\n"),
			"CF_FORCE_INCLUDE_MODS="+strings.Join(s.needSlugs(), "\n"))
	}
	return append(env, "TYPE="+strings.ToUpper(string(s.Kind)))
}
