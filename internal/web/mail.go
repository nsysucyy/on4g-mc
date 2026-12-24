package web

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"on4g-mc/internal/spec"
	"on4g-mc/internal/store"
)

type Mail struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

const adminMail = "admin@onlte.com"

var mailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}$`)

// send 只是把信寫進資料夾，由另一支有寄信密碼的程式寄。
func (s *Web) send(m Mail) {
	if !mailRe.MatchString(m.To) {
		return // 沒信箱或格式怪，結果在網頁上也看得到
	}
	b, err := json.Marshal(m)
	if err != nil {
		log.Print(err)
		return
	}
	path := filepath.Join(s.cfg.Outbox, fmt.Sprintf("%d-%s", time.Now().UnixNano(), newID()))
	if err = os.WriteFile(path+".tmp", b, 0o640); err == nil {
		err = os.Rename(path+".tmp", path+".json")
	}
	if err != nil {
		log.Printf("寫信失敗：%v", err)
	}
}

func (s *Web) mailApplied(user, want string, people int, ask store.Quota) {
	s.send(Mail{adminMail, "Minecraft 開服申請更多額度：" + user,
		fmt.Sprintf("%s 想要更多額度\n\n想玩：%s\n人數：%d\n全部加起來想要：%s\n\n到這裡審核：%s/#/admin\n", user, want, people, ask, s.cfg.Origin)})
}

func (s *Web) mailDecided(user, action, reason string) {
	u, err := s.db.User(user)
	if err != nil {
		return
	}
	switch action {
	case "approve":
		s.send(Mail{u.Email, "Minecraft 開服額度調高了", "你的申請通過了，到這裡開伺服器：\n" + s.cfg.Origin + "\n"})
	case "deny":
		s.send(Mail{u.Email, "Minecraft 開服申請沒有通過", "原因：" + reason + "\n\n可以修改後重新申請：\n" + s.cfg.Origin + "\n"})
	case "suspend":
		s.send(Mail{u.Email, "你的 Minecraft 伺服器已停權", "原因：" + reason + "\n\n伺服器已經關機，資料還留著。有疑問請寫信到 " + adminMail + "。\n"})
	}
}

// mailBroken 告訴主人伺服器出錯了。紀錄裡有玩家名字和位址，不放進信裡，請他到頁面看。
func (s *Web) mailBroken(id string, v spec.Status) {
	sv, err := s.db.Server(id)
	if err != nil {
		return
	}
	u, err := s.db.User(sv.Owner)
	if err != nil || u.Status == "suspended" {
		return
	}
	body := fmt.Sprintf("你的 Minecraft 伺服器「%s」出錯了，現在進不去。\n\n原因：%s\n", sv.Name, strings.ReplaceAll(v.Reason, "看下面最後幾行", "伺服器頁有最後幾行紀錄"))
	if v.Release.Was != "" {
		body += "\n之前更新過模組包。如果是更新後才這樣，可以按「換回上一版」。\n"
	}
	body += fmt.Sprintf("\n到這裡看怎麼處理、重新開機：\n%s/#/s/%s\n\n同一次出錯只寄這一封。不想再收到，可以在那一頁的「設定」關掉。\n", s.cfg.Origin, id)
	s.send(Mail{u.Email, "Minecraft 伺服器「" + sv.Name + "」出錯了", body})
}
