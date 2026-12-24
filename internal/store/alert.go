package store

import (
	"database/sql"
	"errors"
	"time"
)

const (
	settle = 60   // 出錯滿一分鐘才算，中間會自己重試、自己拿掉壞掉的模組
	quiet  = 3600 // 一直好好壞壞的，一小時最多講一次
)

// Broken 記下這台現在的狀態，回傳要不要告訴主人出錯了。
// 同一次出錯只講一次：開起來過才算下一次，主人按重開又失敗不再講。
func (s *Store) Broken(id, state string, now time.Time) (tell bool, err error) {
	var broke, told int64
	var mute bool
	err = s.db.QueryRow(`SELECT broke,told,mute FROM servers WHERE id=? AND deleted_at IS NULL`, id).Scan(&broke, &told, &mute)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	was, before, t := broke, told, now.Unix()
	switch {
	case state == "error":
		if broke == 0 {
			broke = t
		}
		if told >= broke {
			break
		}
		if mute { // 當作講過了，打開通知時才不會補寄
			told = t
		} else if t-broke >= settle && t-told >= quiet {
			told, tell = t, true
		}
	case state == "running", told < broke: // 好了；或是還沒講就自己重試了
		broke = 0
	}
	if broke != was || told != before {
		_, err = s.db.Exec(`UPDATE servers SET broke=?, told=? WHERE id=?`, broke, told, id)
	}
	return tell && err == nil, err
}

func (s *Store) SetMute(id string, on bool) error {
	return changed(s.db.Exec(`UPDATE servers SET mute=? WHERE id=? AND deleted_at IS NULL`, on, id))
}
