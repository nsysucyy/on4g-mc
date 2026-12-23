package store

import (
	"time"

	"on4g-mc/internal/spec"
)

// Taipei 用固定時差，主機上沒有時區資料也對。
var Taipei = time.FixedZone("CST", 8*3600)

const (
	slot     = 5 * 60 // 每 5 分鐘一格
	keepDays = 31
)

// Hour 是一小時內的情況。Known 是那一小時有量到。
type Hour struct {
	At     int64 `json:"at"`
	Known  bool  `json:"known"`
	Up     bool  `json:"up"`
	Online int   `json:"online"` // 最多幾個人同時在玩
}

type Day struct {
	At      int64 `json:"at"`
	Known   bool  `json:"known"`
	Minutes int   `json:"minutes"` // 開了多久
	Online  int   `json:"online"`
}

type History struct {
	Hours []Hour `json:"hours"` // 最近 24 小時，舊的在前
	Days  []Day  `json:"days"`  // 最近 30 天，舊的在前
}

func (s *Store) AddSample(id string, at time.Time, up bool, online int) error {
	_, err := s.db.Exec(`INSERT INTO samples(server,slot,up,online) VALUES(?,?,?,?)
		ON CONFLICT(server,slot) DO UPDATE SET up=max(up,excluded.up), online=max(online,excluded.online)`,
		id, at.Unix()/slot, up, online)
	return err
}

func (s *Store) PruneSamples(now time.Time) error {
	_, err := s.db.Exec(`DELETE FROM samples WHERE slot<?`, now.AddDate(0, 0, -keepDays).Unix()/slot)
	return err
}

func (s *Store) History(id string, now time.Time) (h History, err error) {
	now = now.In(Taipei)
	hour := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, Taipei).Unix() - 23*3600
	first := time.Date(now.Year(), now.Month(), now.Day()-29, 0, 0, 0, 0, Taipei).Unix()
	for i := range int64(24) {
		h.Hours = append(h.Hours, Hour{At: hour + i*3600})
	}
	for i := range int64(30) {
		h.Days = append(h.Days, Day{At: first + i*86400})
	}
	rows, err := s.db.Query(`SELECT slot,up,online FROM samples WHERE server=? AND slot>=? AND slot<=?`, id, first/slot, now.Unix()/slot)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var n int64
		var up bool
		var online int
		if err := rows.Scan(&n, &up, &online); err != nil {
			return h, err
		}
		at := n * slot
		if at >= hour {
			x := &h.Hours[(at-hour)/3600]
			x.Known, x.Up, x.Online = true, x.Up || up, max(x.Online, online)
		}
		d := &h.Days[(at-first)/86400]
		d.Known, d.Online = true, max(d.Online, online)
		if up {
			d.Minutes += slot / 60
		}
	}
	return h, rows.Err()
}

func (s *Store) ByName(name string) (spec.Server, error) {
	return scanServer(s.db.QueryRow(`SELECT `+serverCols+` FROM servers WHERE name=? AND deleted_at IS NULL`, name))
}

func (s *Store) SetPublic(id string, on bool) error {
	return changed(s.db.Exec(`UPDATE servers SET public=? WHERE id=? AND deleted_at IS NULL`, on, id))
}
