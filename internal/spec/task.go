package spec

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Taipei：排程一律用台灣時間，跟主機設成什麼時區無關。台灣沒有日光節約時間。
var Taipei = time.FixedZone("CST", 8*3600)

// Task 是一個排程：哪幾天、幾點、做什麼。
type Task struct {
	At   int    `json:"at"`   // 一天裡的第幾分鐘，300 是早上五點
	Days int    `json:"days"` // 哪幾天，一天一個位元，1 是星期日、2 是星期一……127 是每天
	Do   string `json:"do"`   // restart 重開、say 廣播、command 下指令
	Text string `json:"text,omitempty"`
}

// TaskState 是排程和它上次的結果。
type TaskState struct {
	Task
	Next   int64  `json:"next"`
	Last   int64  `json:"last"`   // 0 是還沒輪到過
	Result string `json:"result"` // ok；off：那時候沒開，跳過；fail：沒做成
}

const maxTasks = 10

// FirstTasks 是新開的伺服器先加好的排程。模組伺服器開久了會變慢，每天清晨 5 點重開；
// 自動備份在 4:20，通常已經做完。
func (s Server) FirstTasks() []Task {
	if s.Kind == Vanilla {
		return nil
	}
	return []Task{{At: 5 * 60, Days: 127, Do: "restart"}}
}

func ValidateTasks(l []Task) error {
	if len(l) > maxTasks {
		return Say("一台最多 %d 個排程", maxTasks)
	}
	for i, t := range l {
		if t.At < 0 || t.At >= 24*60 {
			return Say("時間不正確")
		}
		if t.Days < 1 || t.Days > 127 {
			return Say("至少選一天")
		}
		switch t.Do {
		case "restart":
			if t.Text != "" {
				return Say("格式不正確")
			}
		case "say", "command":
			if strings.Trim(t.Text, " /") == "" {
				if t.Do == "say" {
					return Say("請寫要廣播的話")
				}
				return Say("請寫要下的指令")
			}
			if utf8.RuneCountInString(t.Text) > 200 {
				return Say("最多 200 個字")
			}
			if strings.ContainsFunc(t.Text, unicode.IsControl) {
				return Say("只能有一行")
			}
		default:
			return Say("沒有這種排程")
		}
		if slices.Contains(l[:i], t) {
			return Say("已經有一個一樣的排程了")
		}
	}
	return nil
}

// Next 是 now 之後最近的一次。
func (t Task) Next(now time.Time) time.Time {
	d := now.In(Taipei)
	for i := range 8 {
		x := time.Date(d.Year(), d.Month(), d.Day()+i, t.At/60, t.At%60, 0, 0, Taipei)
		if x.After(now) && t.Days>>x.Weekday()&1 == 1 {
			return x
		}
	}
	return now.AddDate(0, 0, 7) // 哪一天都沒選，驗過的不會走到這裡
}
