package spec

import (
	"slices"
	"strconv"
)

// Play 是遊戲設定。空的（nil、0）就是沒改過，照模組包或遊戲原本的。
type Play struct {
	Difficulty string `json:"difficulty,omitempty"`
	Mode       string `json:"mode,omitempty"`
	PVP        *bool  `json:"pvp,omitempty"`
	Max        int    `json:"max,omitempty"` // 最多幾個人同時在線
}

// PlayNow 是現在的遊戲設定，每一項都有值。
type PlayNow struct {
	Play
	Seed     string `json:"seed,omitempty"` // 開服時填的地圖種子，不能改
	Hardcore bool   `json:"hardcore"`       // 極限模式，難度固定在困難
	PVPLive  bool   `json:"pvp_live"`       // 這個遊戲版本改互打不用重開
}

var (
	Difficulties = []string{"peaceful", "easy", "normal", "hard"} // 順序跟舊版寫的數字一樣
	Modes        = []string{"survival", "creative", "adventure"}
)

func (p Play) Validate() error {
	if p.Difficulty != "" && !slices.Contains(Difficulties, p.Difficulty) {
		return Say("沒有這個難度")
	}
	if p.Mode != "" && !slices.Contains(Modes, p.Mode) {
		return Say("沒有這個遊戲模式")
	}
	if p.Max < 0 || p.Max > 100 {
		return Say("人數上限要在 1 到 100 人之間")
	}
	return nil
}

// With 換掉 to 有給的，其他不動。
func (p Play) With(to Play) Play {
	if to.Difficulty != "" {
		p.Difficulty = to.Difficulty
	}
	if to.Mode != "" {
		p.Mode = to.Mode
	}
	if to.PVP != nil {
		p.PVP = to.PVP
	}
	if to.Max != 0 {
		p.Max = to.Max
	}
	return p
}

// PVPRule：1.21.9 起互打變成世界裡的規則，設定檔寫什麼都沒有用（2026-12-25 實際開伺服器試的）。
func PVPRule(version string) bool {
	m := versionRe.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	return major >= 26 || minor > 21 || minor == 21 && patch >= 9
}

func (p Play) env() (l []string) {
	if p.Difficulty != "" {
		l = append(l, "DIFFICULTY="+p.Difficulty)
	}
	if p.Mode != "" { // 遊戲會記得每個人的模式，不強制的話只有第一次進來的人會是新的模式
		l = append(l, "MODE="+p.Mode, "FORCE_GAMEMODE=true")
	}
	if p.PVP != nil {
		l = append(l, "PVP="+map[bool]string{true: "TRUE", false: "FALSE"}[*p.PVP])
	}
	if p.Max != 0 {
		l = append(l, "MAX_PLAYERS="+strconv.Itoa(p.Max))
	}
	return
}
