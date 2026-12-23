package web

import (
	"encoding/json"
	"fmt"
	"log"
	"on4g-mc/internal/store"
	"os"
	"path/filepath"
	"regexp"
	"time"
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

func (s *Web) mailApplied(user, want string, people int, ask store.Quota, auto bool) {
	subject, todo := "Minecraft 開服申請：", "到這裡審核："
	if auto {
		subject, todo = "Minecraft 開服已自動核准：", "在你設的範圍內，已經直接通過，不用處理。要調整或停權到這裡："
	}
	s.send(Mail{adminMail, subject + user,
		fmt.Sprintf("%s 想開伺服器\n\n想玩：%s\n人數：%d\n資源：%s\n\n%s%s/#/admin\n", user, want, people, ask, todo, s.cfg.Origin)})
}

func (s *Web) mailDecided(user, action, reason string) {
	u, err := s.db.User(user)
	if err != nil {
		return
	}
	switch action {
	case "approve":
		s.send(Mail{u.Email, "可以開 Minecraft 伺服器了", "你的申請通過了，到這裡開伺服器：\n" + s.cfg.Origin + "\n"})
	case "deny":
		s.send(Mail{u.Email, "Minecraft 開服申請沒有通過", "原因：" + reason + "\n\n可以修改後重新申請：\n" + s.cfg.Origin + "\n"})
	case "suspend":
		s.send(Mail{u.Email, "你的 Minecraft 伺服器已停權", "原因：" + reason + "\n\n伺服器已經關機，資料還留著。有疑問請寫信到 " + adminMail + "。\n"})
	}
}
