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
	ErrQuota     = errors.New("你的伺服器加起來會超過額度，可以申請更多")
	ErrNameTaken = errors.New("這個名字有人用了")
	ErrSuspended = errors.New("帳號停權中，不能操作")
	ErrNotFound  = errors.New("找不到")
	ErrState     = errors.New("目前的狀態不能這樣做")
)

type Quota struct { // 全部伺服器加起來
	MemMB  int     `json:"mem_mb"`
	DiskGB int     `json:"disk_gb"`
	CPU    float64 `json:"cpu"`
}

type User struct {
	Username  string `json:"username"`
	Name      string `json:"name"`
	Email     string `json:"-"`
	Status    string `json:"status"` // none（只用免申請額度）pending approved denied suspended
	Reason    string `json:"reason"`
	Want      string `json:"want"`
	Ask       Quota  `json:"ask"` // 申請時想要的資源
	People    int    `json:"people"`
	Quota     Quota  `json:"quota"` // 管理員核准的；實際能用多少看 Allowed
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
	"servers ADD COLUMN mute INTEGER NOT NULL DEFAULT 0",
	"servers ADD COLUMN broke INTEGER NOT NULL DEFAULT 0", // 這次出錯從什麼時候開始，0 是沒出錯
	"servers ADD COLUMN told INTEGER NOT NULL DEFAULT 0",  // 上次寄出錯通知的時間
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
		new(int), &u.Quota.MemMB, &u.Quota.DiskGB, &u.Quota.CPU,
		new(int), &u.Ask.MemMB, &u.Ask.DiskGB, &u.Ask.CPU, &u.AppliedAt, &u.DecidedAt, &u.DecidedBy)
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

func readAuto(q querier) (Auto, error) {
	a := Auto{On: true, Quota: Quota{MemMB: 6144, DiskGB: 10, CPU: 2}} // 還沒設過：剛好夠一台中型模組包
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
	if q.MemMB < 1024 || q.DiskGB < 5 || !(q.CPU >= 0.5) {
		return spec.Say("至少要 1 GB 記憶體、5 GB 硬碟、0.5 核")
	}
	if q.MemMB > 1<<20 || q.DiskGB > 10000 || q.CPU > 256 {
		return spec.Say("數字太大了")
	}
	return nil
}

func (q Quota) within(max Quota) bool {
	return q.MemMB <= max.MemMB && q.DiskGB <= max.DiskGB && q.CPU <= max.CPU
}

func (q Quota) String() string {
	return fmt.Sprintf("記憶體 %.4g GB、硬碟 %d GB、%g 核", float64(q.MemMB)/1024, q.DiskGB, q.CPU)
}

// allowed 是這個人全部伺服器加起來最多能用多少：核准的額度和免申請額度，每一項取大的。
func allowed(u User, free Auto) Quota {
	q := u.Quota
	if free.On {
		q = Quota{max(q.MemMB, free.Quota.MemMB), max(q.DiskGB, free.Quota.DiskGB), max(q.CPU, free.Quota.CPU)}
	}
	if u.Status == "suspended" {
		return Quota{}
	}
	return q
}

func (s *Store) Allowed(u User) (Quota, error) {
	a, err := s.Auto()
	return allowed(u, a), err
}

// Apply 申請更多額度。審核中和沒通過都照樣用原本的。
func (s *Store) Apply(username, want string, people int, ask Quota) error {
	if err := ask.check(); err != nil {
		return err
	}
	u, err := s.User(username)
	if err != nil {
		return err
	}
	now, err := s.Allowed(u)
	if err != nil {
		return err
	}
	if u.Status != "pending" && u.Status != "suspended" && ask.within(now) {
		return spec.Say("這個大小不用申請，直接開就可以")
	}
	return changed(s.db.Exec(`UPDATE users SET status='pending', reason='', want=?, people=?, applied_at=?,
		a_mem=?, a_disk=?, a_cpu=? WHERE username=? AND status IN ('none','denied','approved')`,
		want, people, time.Now().Unix(), ask.MemMB, ask.DiskGB, ask.CPU, username))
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
	now := time.Now().Unix()
	switch action {
	case "approve", "quota":
		if err := q.check(); err != nil {
			return err
		}
		from := "status='pending'"
		if action == "quota" {
			from = "status IN ('none','denied','approved')"
		}
		return changed(s.db.Exec(`UPDATE users SET status='approved', reason='', q_mem=?, q_disk=?, q_cpu=?,
			decided_at=?, decided_by=? WHERE username=? AND `+from,
			q.MemMB, q.DiskGB, q.CPU, now, admin, username))
	case "deny", "suspend":
		if reason == "" {
			return spec.Say("請寫原因，對方會看到")
		}
		to, from := "denied", "status='pending'"
		if action == "suspend" {
			to, from = "suspended", "status<>'suspended'"
		}
		return changed(s.db.Exec(`UPDATE users SET status=?, reason=?, decided_at=?, decided_by=?
			WHERE username=? AND `+from, to, reason, now, admin, username))
	case "resume":
		return changed(s.db.Exec(`UPDATE users SET status=CASE WHEN q_mem>0 THEN 'approved' ELSE 'none' END, reason='',
			decided_at=?, decided_by=? WHERE username=? AND status='suspended'`, now, admin, username))
	}
	return spec.Say("不認得的操作")
}

const eps = 1e-9 // 0.1 這類小數加起來會有誤差

type querier interface {
	QueryRow(string, ...any) *sql.Row
}

// quota 查一個人的額度和已經用掉的。
func quota(q querier, owner string) (limit, used Quota, err error) {
	u, err := scanUser(q.QueryRow(`SELECT `+userCols+` FROM users WHERE username=?`, owner))
	if errors.Is(err, ErrNotFound) || err == nil && u.Status == "suspended" {
		return limit, used, ErrSuspended
	}
	if err != nil {
		return
	}
	free, err := readAuto(q)
	if err == nil {
		err = q.QueryRow(usedSQL, owner).Scan(&used.MemMB, &used.DiskGB, &used.CPU)
	}
	return allowed(u, free), used, err
}

const usedSQL = `SELECT COALESCE(SUM(mem),0), COALESCE(SUM(disk),0), COALESCE(SUM(cpu),0)
	FROM servers WHERE owner=? AND deleted_at IS NULL`

func (s *Store) Used(username string) (q Quota, err error) {
	err = s.db.QueryRow(usedSQL, username).Scan(&q.MemMB, &q.DiskGB, &q.CPU)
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
	limit, used, err := quota(tx, sv.Owner)
	if err != nil {
		return err
	}
	if limited && !fits(limit, used, sv) {
		return ErrQuota
	}
	if err := free(tx, sv.Name); err != nil {
		return err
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

const serverCols = `id,name,owner,kind,version,pack,mem,disk,cpu,players,open,public,mute`

func scanServer(r interface{ Scan(...any) error }) (sv spec.Server, err error) {
	var players string
	err = r.Scan(&sv.ID, &sv.Name, &sv.Owner, &sv.Kind, &sv.Version, &sv.Pack, &sv.MemMB, &sv.DiskGB, &sv.CPU, &players, &sv.Open, &sv.Public, &sv.Mute)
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
	return s.servers(`deleted_at IS NULL AND (?1='' OR owner=?1) ORDER BY created_at, name`, owner)
}

func (s *Store) servers(where, owner string) ([]spec.Server, error) {
	rows, err := s.db.Query(`SELECT `+serverCols+` FROM servers WHERE `+where, owner)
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

// Resize 改一台的大小，回傳原本多大。limited 的話，變大的部分不能超過擁有者的額度；變小一定可以。
func (s *Store) Resize(id string, to spec.Size, limited bool) (old spec.Size, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return old, err
	}
	defer tx.Rollback()
	sv, err := scanServer(tx.QueryRow(`SELECT `+serverCols+` FROM servers WHERE id=? AND deleted_at IS NULL`, id))
	if err != nil {
		return old, err
	}
	old = spec.Size{MemMB: sv.MemMB, CPU: sv.CPU}
	if limited {
		most, err := room(tx, sv)
		if err != nil {
			return old, err
		}
		if to.MemMB > most.MemMB || to.CPU > most.CPU+eps {
			return old, ErrQuota
		}
	}
	if _, err := tx.Exec(`UPDATE servers SET mem=?, cpu=? WHERE id=?`, to.MemMB, to.CPU, id); err != nil {
		return old, err
	}
	return old, tx.Commit()
}

// Room 是這台最大能改到多大，不會比現在小。
func (s *Store) Room(sv spec.Server) (spec.Size, error) { return room(s.db, sv) }

func room(q querier, sv spec.Server) (most spec.Size, err error) {
	limit, used, err := quota(q, sv.Owner)
	return spec.Size{MemMB: max(sv.MemMB, limit.MemMB-used.MemMB+sv.MemMB), CPU: max(sv.CPU, limit.CPU-used.CPU+sv.CPU)}, err
}

// fits：加上這台會不會超過額度。
func fits(limit, used Quota, sv spec.Server) bool {
	return used.MemMB+sv.MemMB <= limit.MemMB && used.DiskGB+sv.DiskGB <= limit.DiskGB && used.CPU+sv.CPU <= limit.CPU+eps
}

func free(q querier, name string) error {
	var taken int
	err := q.QueryRow(`SELECT COUNT(*) FROM servers WHERE name=? AND deleted_at IS NULL`, name).Scan(&taken)
	if err == nil && taken > 0 {
		return ErrNameTaken
	}
	return err
}

// Trash 列出某人刪掉的伺服器，最近刪的在前；owner 空白就是全部。檔案還在不在要問主機。
func (s *Store) Trash(owner string) ([]spec.Server, error) {
	return s.servers(`deleted_at IS NOT NULL AND (?1='' OR owner=?1) ORDER BY deleted_at DESC, name`, owner)
}

func (s *Store) Deleted(id string) (spec.Server, error) {
	return scanServer(s.db.QueryRow(`SELECT `+serverCols+` FROM servers WHERE id=? AND deleted_at IS NOT NULL`, id))
}

// Undelete 把刪掉的放回名單，可以換名字。跟開新的一樣要有額度；limited 是 false 就不看（管理員）。
func (s *Store) Undelete(id, name string, limited bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sv, err := scanServer(tx.QueryRow(`SELECT `+serverCols+` FROM servers WHERE id=? AND deleted_at IS NOT NULL`, id))
	if err != nil {
		return err
	}
	limit, used, err := quota(tx, sv.Owner)
	if err != nil {
		return err
	}
	if limited && !fits(limit, used, sv) {
		return ErrQuota
	}
	if err := free(tx, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE servers SET deleted_at=NULL, name=?, broke=0 WHERE id=?`, name, id); err != nil {
		return err
	}
	return tx.Commit()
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
