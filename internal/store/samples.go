package store

import (
	"database/sql"
	"errors"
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
	Rx      int64 `json:"rx"`    // 伺服器收進的位元組（玩家傳來的、下載的模組）
	Tx      int64 `json:"tx"`    // 傳出去的
	Tests   int   `json:"tests"` // 每 5 分鐘一次的連線測試
	Fails   int   `json:"fails"`
}

type History struct {
	Hours []Hour `json:"hours"`  // 最近 24 小時，舊的在前
	Days  []Day  `json:"days"`   // 最近 30 天，舊的在前
	AvgMS int    `json:"avg_ms"` // 最近 24 小時測試的平均反應時間
}

// AddSample 記下現在的狀態。st 裡的流量是這次開機以來的累計，這裡換成「比上次多了多少」。
func (s *Store) AddSample(id string, at time.Time, st spec.Status) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var rx, out int64
	if st.NetRx+st.NetTx > 0 && st.StartedAt > 0 {
		var started, oldRx, oldTx int64
		err := tx.QueryRow(`SELECT started,rx,tx FROM counters WHERE server=?`, id).Scan(&started, &oldRx, &oldTx)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if started != st.StartedAt {
			oldRx, oldTx = 0, 0
		}
		rx, out = max(0, st.NetRx-oldRx), max(0, st.NetTx-oldTx)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO counters VALUES(?,?,?,?)`, id, st.StartedAt, st.NetRx, st.NetTx); err != nil {
			return err
		}
	}
	n := at.Unix() / slot
	var ok any
	if st.Check != "" && st.CheckedAt/slot == n { // 只記在測試的那一格，讀到幾次都算一次
		ok = st.Check == "ok"
	}
	if _, err := tx.Exec(`INSERT INTO samples(server,slot,up,online,rx,tx,ok,ms) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(server,slot) DO UPDATE SET up=max(up,excluded.up), online=max(online,excluded.online),
		rx=rx+excluded.rx, tx=tx+excluded.tx, ok=coalesce(excluded.ok,ok), ms=max(ms,excluded.ms)`,
		id, n, st.State == "running", st.Online, rx, out, ok, st.CheckMS); err != nil {
		return err
	}
	return tx.Commit()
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
	rows, err := s.db.Query(`SELECT slot,up,online,rx,tx,ok,ms FROM samples WHERE server=? AND slot>=? AND slot<=?`, id, first/slot, now.Unix()/slot)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	sum, count := 0, 0
	for rows.Next() {
		var n int64
		var up bool
		var online, ms int
		var rx, tx int64
		var ok sql.NullBool
		if err := rows.Scan(&n, &up, &online, &rx, &tx, &ok, &ms); err != nil {
			return h, err
		}
		at := n * slot
		if at >= hour {
			x := &h.Hours[(at-hour)/3600]
			x.Known, x.Up, x.Online = true, x.Up || up, max(x.Online, online)
		}
		d := &h.Days[(at-first)/86400]
		d.Known, d.Online = true, max(d.Online, online)
		d.Rx, d.Tx = d.Rx+rx, d.Tx+tx
		if ok.Valid {
			d.Tests++
			if !ok.Bool {
				d.Fails++
			} else if at > now.Unix()-86400 {
				sum, count = sum+ms, count+1
			}
		}
		if up {
			d.Minutes += slot / 60
		}
	}
	if count > 0 {
		h.AvgMS = sum / count
	}
	return h, rows.Err()
}

func (s *Store) ByName(name string) (spec.Server, error) {
	return scanServer(s.db.QueryRow(`SELECT `+serverCols+` FROM servers WHERE name=? AND deleted_at IS NULL`, name))
}

func (s *Store) SetPublic(id string, on bool) error {
	return changed(s.db.Exec(`UPDATE servers SET public=? WHERE id=? AND deleted_at IS NULL`, on, id))
}
