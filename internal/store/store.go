// Package store 存使用者、伺服器、額度和操作紀錄（sqlite）。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"on4g-mc/internal/spec"
)

var (
	ErrQuota       = errors.New("超過你的額度")
	ErrNameTaken   = errors.New("這個名字有人用了")
	ErrNotApproved = errors.New("你的帳號還不能開伺服器")
	ErrNotFound    = errors.New("找不到")
	ErrState       = errors.New("目前的狀態不能這樣做")
)

type Quota struct {
	Servers int     `json:"servers"`
	MemMB   int     `json:"mem_mb"`
	DiskGB  int     `json:"disk_gb"`
	CPU     float64 `json:"cpu"`
}

type User struct {
	Username  string `json:"username"`
	Name      string `json:"name"`
	Email     string `json:"-"`
	Status    string `json:"status"` // none pending approved denied suspended
	Reason    string `json:"reason"`
	Want      string `json:"want"`
	Ask       Quota  `json:"ask"` // 申請時想要的資源
	People    int    `json:"people"`
	Quota     Quota  `json:"quota"`
	AppliedAt int64  `json:"applied_at"`
	DecidedAt int64  `json:"decided_at"`
	DecidedBy string `json:"decided_by"`
}

type AuditRow struct {
	At     int64  `json:"at"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS users(
  username TEXT PRIMARY KEY, name TEXT NOT NULL, email TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'none', reason TEXT NOT NULL DEFAULT '',
  want TEXT NOT NULL DEFAULT '', people INTEGER NOT NULL DEFAULT 0,
  q_servers INTEGER NOT NULL DEFAULT 0, q_mem INTEGER NOT NULL DEFAULT 0,
  q_disk INTEGER NOT NULL DEFAULT 0, q_cpu REAL NOT NULL DEFAULT 0,
  applied_at INTEGER NOT NULL DEFAULT 0, decided_at INTEGER NOT NULL DEFAULT 0, decided_by TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS servers(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, owner TEXT NOT NULL REFERENCES users(username),
  kind TEXT NOT NULL, version TEXT NOT NULL, pack TEXT NOT NULL,
  mem INTEGER NOT NULL, disk INTEGER NOT NULL, cpu REAL NOT NULL, players TEXT NOT NULL,
  created_at INTEGER NOT NULL, deleted_at INTEGER);
CREATE UNIQUE INDEX IF NOT EXISTS servers_name ON servers(name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS servers_owner ON servers(owner) WHERE deleted_at IS NULL;
CREATE TABLE IF NOT EXISTS audit(
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, actor TEXT NOT NULL,
  action TEXT NOT NULL, target TEXT NOT NULL, detail TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS samples(
  server TEXT NOT NULL, slot INTEGER NOT NULL, up INTEGER NOT NULL, online INTEGER NOT NULL,
  PRIMARY KEY(server,slot)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS counters(server TEXT PRIMARY KEY, started INTEGER NOT NULL, rx INTEGER NOT NULL, tx INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS samples_slot ON samples(slot);
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);`

// added 是上線後才加的欄位，舊的資料庫打開時補上。
var added = []string{
	"users ADD COLUMN a_servers INTEGER NOT NULL DEFAULT 0",
	"users ADD COLUMN a_mem INTEGER NOT NULL DEFAULT 0",
	"users ADD COLUMN a_disk INTEGER NOT NULL DEFAULT 0",
	"users ADD COLUMN a_cpu REAL NOT NULL DEFAULT 0",
	"servers ADD COLUMN open INTEGER NOT NULL DEFAULT 0",
	"servers ADD COLUMN public INTEGER NOT NULL DEFAULT 0",
	"samples ADD COLUMN rx INTEGER NOT NULL DEFAULT 0",
	"samples ADD COLUMN tx INTEGER NOT NULL DEFAULT 0",
	"samples ADD COLUMN ok INTEGER", // 沒有測是 NULL
	"samples ADD COLUMN ms INTEGER NOT NULL DEFAULT 0",
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+
		"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // 檢查額度和寫入要在同一個交易裡排隊
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	for _, c := range added {
		if _, err := db.Exec("ALTER TABLE " + c); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, err
		}
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

const userCols = `username,name,email,status,reason,want,people,q_servers,q_mem,q_disk,q_cpu,a_servers,a_mem,a_disk,a_cpu,applied_at,decided_at,decided_by`

func scanUser(r interface{ Scan(...any) error }) (u User, err error) {
	err = r.Scan(&u.Username, &u.Name, &u.Email, &u.Status, &u.Reason, &u.Want, &u.People,
		&u.Quota.Servers, &u.Quota.MemMB, &u.Quota.DiskGB, &u.Quota.CPU,
		&u.Ask.Servers, &u.Ask.MemMB, &u.Ask.DiskGB, &u.Ask.CPU, &u.AppliedAt, &u.DecidedAt, &u.DecidedBy)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// Touch 在每次登入時更新名字與信箱，沒見過的人先記下來。
func (s *Store) Touch(username, name, email string) (User, error) {
	if _, err := s.db.Exec(`INSERT INTO users(username,name,email) VALUES(?,?,?)
		ON CONFLICT(username) DO UPDATE SET name=excluded.name, email=excluded.email`, username, name, email); err != nil {
		return User{}, err
	}
	return s.User(username)
}

func (s *Store) User(username string) (User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username=?`, username))
}

func (s *Store) Users(status string) ([]User, error) {
	rows, err := s.db.Query(`SELECT `+userCols+` FROM users WHERE ?1='' OR status=?1
		ORDER BY applied_at, username`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Auto 是自動核准：第一次申請，而且要的資源每一項都不超過 Quota，就直接通過。
type Auto struct {
	On    bool  `json:"on"`
	Quota Quota `json:"quota"`
}

func (s *Store) Auto() (Auto, error) { return readAuto(s.db) }

func readAuto(q interface {
	QueryRow(string, ...any) *sql.Row
}) (Auto, error) {
	a := Auto{Quota: Quota{Servers: 1, MemMB: 6144, DiskGB: 10, CPU: 2}} // 還沒設過：關著，先填中型模組包夠用的大小
	var v string
	err := q.QueryRow(`SELECT value FROM settings WHERE key='auto'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(v), &a)
	}
	return a, err
}

func (s *Store) SetAuto(a Auto) error {
	if err := a.Quota.check(); err != nil {
		return err
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings(key,value) VALUES('auto',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(b))
	return err
}

func (q Quota) check() error {
	if q.Servers < 1 || q.MemMB < 1024 || q.DiskGB < 5 || !(q.CPU >= 0.5) {
		return spec.Say("至少要 1 台、1 GB 記憶體、5 GB 硬碟、0.5 核")
	}
	if q.Servers > 50 || q.MemMB > 1<<20 || q.DiskGB > 10000 || q.CPU > 256 {
		return spec.Say("數字太大了")
	}
	return nil
}

func (q Quota) within(max Quota) bool {
	return q.Servers <= max.Servers && q.MemMB <= max.MemMB && q.DiskGB <= max.DiskGB && q.CPU <= max.CPU
}

func (q Quota) String() string {
	return fmt.Sprintf("%d 台、記憶體 %.4g GB、硬碟 %d GB、%g 核", q.Servers, float64(q.MemMB)/1024, q.DiskGB, q.CPU)
}

// Apply 送出申請。auto 是直接通過了；被退回過的人一律要人來審。
func (s *Store) Apply(username, want string, people int, ask Quota) (auto bool, err error) {
	if err := ask.check(); err != nil {
		return false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	u, err := scanUser(tx.QueryRow(`SELECT `+userCols+` FROM users WHERE username=?`, username))
	if err != nil {
		return false, err
	}
	if u.Status != "none" && u.Status != "denied" {
		return false, ErrState
	}
	limit, err := readAuto(tx)
	if err != nil {
		return false, err
	}
	now := time.Now().Unix()
	if _, err := tx.Exec(`UPDATE users SET status='pending', reason='', want=?, people=?, applied_at=?,
		a_servers=?, a_mem=?, a_disk=?, a_cpu=? WHERE username=?`,
		want, people, now, ask.Servers, ask.MemMB, ask.DiskGB, ask.CPU, username); err != nil {
		return false, err
	}
	auto = limit.On && u.Status == "none" && ask.within(limit.Quota)
	if auto {
		if _, err := tx.Exec(`UPDATE users SET status='approved', q_servers=a_servers, q_mem=a_mem, q_disk=a_disk, q_cpu=a_cpu,
			decided_at=?, decided_by='自動核准' WHERE username=?`, now, username); err != nil {
			return false, err
		}
	}
	return auto, tx.Commit()
}

func changed(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrState)
	}
	return nil
}

// Decide 是管理員的決定：approve deny suspend resume quota。
func (s *Store) Decide(admin, username, action, reason string, q Quota) error {
	reason = strings.TrimSpace(reason)
	if _, err := s.User(username); err != nil {
		return err
	}
	set := func(from, to string) error {
		return changed(s.db.Exec(`UPDATE users SET status=?, reason=?, decided_at=?, decided_by=?
			WHERE username=? AND status=?`, to, reason, time.Now().Unix(), admin, username, from))
	}
	switch action {
	case "approve", "quota":
		if err := q.check(); err != nil {
			return err
		}
		from, to := "pending", "approved"
		if action == "quota" {
			from = "approved"
		}
		return changed(s.db.Exec(`UPDATE users SET status=?, reason='', q_servers=?, q_mem=?, q_disk=?, q_cpu=?,
			decided_at=?, decided_by=? WHERE username=? AND status=?`,
			to, q.Servers, q.MemMB, q.DiskGB, q.CPU, time.Now().Unix(), admin, username, from))
	case "deny", "suspend":
		if reason == "" {
			return spec.Say("請寫原因，對方會看到")
		}
		if action == "deny" {
			return set("pending", "denied")
		}
		return set("approved", "suspended")
	case "resume":
		return set("suspended", "approved")
	}
	return spec.Say("不認得的操作")
}

const usedSQL = `SELECT COUNT(*), COALESCE(SUM(mem),0), COALESCE(SUM(disk),0), COALESCE(SUM(cpu),0)
	FROM servers WHERE owner=? AND deleted_at IS NULL`

func (s *Store) Used(username string) (q Quota, err error) {
	err = s.db.QueryRow(usedSQL, username).Scan(&q.Servers, &q.MemMB, &q.DiskGB, &q.CPU)
	return
}

// CreateServer 檢查額度後記下來。管理員用 CreateServerAny，不看額度。
func (s *Store) CreateServer(sv spec.Server) error    { return s.create(sv, true) }
func (s *Store) CreateServerAny(sv spec.Server) error { return s.create(sv, false) }

func (s *Store) create(sv spec.Server, limited bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := scanUser(tx.QueryRow(`SELECT `+userCols+` FROM users WHERE username=?`, sv.Owner))
	if errors.Is(err, ErrNotFound) || err == nil && u.Status != "approved" {
		return ErrNotApproved
	}
	if err != nil {
		return err
	}
	var used Quota
	if err := tx.QueryRow(usedSQL, sv.Owner).Scan(&used.Servers, &used.MemMB, &used.DiskGB, &used.CPU); err != nil {
		return err
	}
	const eps = 1e-9 // 0.1 這類小數加起來會有誤差
	if limited && (used.Servers+1 > u.Quota.Servers || used.MemMB+sv.MemMB > u.Quota.MemMB ||
		used.DiskGB+sv.DiskGB > u.Quota.DiskGB || used.CPU+sv.CPU > u.Quota.CPU+eps) {
		return ErrQuota
	}
	var taken int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM servers WHERE name=? AND deleted_at IS NULL`, sv.Name).Scan(&taken); err != nil {
		return err
	}
	if taken > 0 {
		return ErrNameTaken
	}
	players, err := json.Marshal(sv.Players)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO servers(id,name,owner,kind,version,pack,mem,disk,cpu,players,open,public,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, sv.ID, sv.Name, sv.Owner, string(sv.Kind), sv.Version, sv.Pack,
		sv.MemMB, sv.DiskGB, sv.CPU, string(players), sv.Open, sv.Public, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

const serverCols = `id,name,owner,kind,version,pack,mem,disk,cpu,players,open,public`

func scanServer(r interface{ Scan(...any) error }) (sv spec.Server, err error) {
	var players string
	err = r.Scan(&sv.ID, &sv.Name, &sv.Owner, &sv.Kind, &sv.Version, &sv.Pack, &sv.MemMB, &sv.DiskGB, &sv.CPU, &players, &sv.Open, &sv.Public)
	if errors.Is(err, sql.ErrNoRows) {
		return sv, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(players), &sv.Players)
	}
	if sv.Players == nil {
		sv.Players = []string{} // 畫面要的是空清單，不是 null
	}
	return
}

func (s *Store) Server(id string) (spec.Server, error) {
	return scanServer(s.db.QueryRow(`SELECT `+serverCols+` FROM servers WHERE id=? AND deleted_at IS NULL`, id))
}

// Servers 列出某人的伺服器；owner 空白就是全部。
func (s *Store) Servers(owner string) ([]spec.Server, error) {
	rows, err := s.db.Query(`SELECT `+serverCols+` FROM servers
		WHERE deleted_at IS NULL AND (?1='' OR owner=?1) ORDER BY created_at, name`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []spec.Server{}
	for rows.Next() {
		sv, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

func (s *Store) SetAccess(id string, ac spec.Access) error {
	players, err := json.Marshal(ac.Players)
	if err != nil {
		return err
	}
	r, err := s.db.Exec(`UPDATE servers SET open=?, players=? WHERE id=? AND deleted_at IS NULL`, ac.Open, string(players), id)
	if err = changed(r, err); errors.Is(err, ErrState) {
		return ErrNotFound
	}
	return err
}

func (s *Store) DeleteServer(id string) error {
	r, err := s.db.Exec(`UPDATE servers SET deleted_at=? WHERE id=? AND deleted_at IS NULL`, time.Now().Unix(), id)
	if errors.Is(changed(r, err), ErrState) {
		return ErrNotFound
	}
	return err
}

func (s *Store) Audit(actor, action, target, detail string) error {
	_, err := s.db.Exec(`INSERT INTO audit(at,actor,action,target,detail) VALUES(?,?,?,?,?)`,
		time.Now().Unix(), actor, action, target, detail)
	return err
}

func (s *Store) AuditList(limit int) ([]AuditRow, error) {
	rows, err := s.db.Query(`SELECT at,actor,action,target,detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditRow{}
	for rows.Next() {
		var a AuditRow
		if err := rows.Scan(&a.At, &a.Actor, &a.Action, &a.Target, &a.Detail); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
