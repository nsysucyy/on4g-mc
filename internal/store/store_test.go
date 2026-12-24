package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"on4g-mc/internal/spec"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "mc.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func approved(t *testing.T, s *Store, u string, q Quota) {
	t.Helper()
	must(t, s.SetAuto(Auto{Quota: small}))
	_, err := s.Touch(u, u, u+"@example.org")
	must(t, err)
	must(t, apply(s, u, "想玩", 3))
	must(t, s.Decide("boss", u, "approve", "", q))
}

var small = Quota{MemMB: 4096, DiskGB: 10, CPU: 2}

func apply(s *Store, u, want string, people int) error {
	return s.Apply(u, want, people, small)
}

func server(i int, owner, name string, mem int) spec.Server {
	return spec.Server{ID: fmt.Sprintf("%012x", i), Name: name, Owner: owner, Kind: "forge", Version: "1.20.1",
		MemMB: mem, DiskGB: 5, CPU: 0.5, Players: []string{"Amy_1", "Bob"}}
}

var wide = Quota{MemMB: 6144, DiskGB: 15, CPU: 2}

func TestApplyFlow(t *testing.T) {
	s := open(t)
	must(t, s.SetAuto(Auto{Quota: small}))
	u, err := s.Touch("amy", "Amy", "amy@example.org")
	must(t, err)
	if u.Status != "none" {
		t.Fatalf("新使用者應該是 none：%+v", u)
	}
	must(t, apply(s, "amy", "Create", 4))
	if err := apply(s, "amy", "x", 1); !errors.Is(err, ErrState) {
		t.Errorf("待審時再申請：%v", err)
	}
	if err := s.Decide("boss", "amy", "deny", " ", Quota{}); err == nil {
		t.Error("退回沒寫原因應該不行")
	}
	must(t, s.Decide("boss", "amy", "deny", "人太多", Quota{}))
	u, _ = s.Touch("amy", "Amy 新名字", "amy@example.org")
	if u.Status != "denied" || u.Reason != "人太多" || u.Name != "Amy 新名字" {
		t.Errorf("%+v", u)
	}
	must(t, apply(s, "amy", "Create", 2))
	must(t, s.Decide("boss", "amy", "approve", "", wide))
	u, _ = s.User("amy")
	if u.Status != "approved" || u.Quota != wide || u.Reason != "" || u.DecidedBy != "boss" || u.People != 2 || u.DecidedAt == 0 {
		t.Errorf("%+v", u)
	}
	must(t, s.Decide("boss", "amy", "suspend", "違規", Quota{}))
	if u, _ = s.User("amy"); u.Status != "suspended" || u.Quota != wide {
		t.Errorf("停權要保留額度：%+v", u)
	}
	if err := apply(s, "amy", "x", 1); !errors.Is(err, ErrState) {
		t.Errorf("停權不能重新申請繞過：%v", err)
	}
	must(t, s.Decide("boss", "amy", "resume", "", Quota{}))
	if u, _ = s.User("amy"); u.Status != "approved" || u.Quota != wide {
		t.Errorf("%+v", u)
	}
	if err := s.Decide("boss", "nobody", "approve", "", wide); !errors.Is(err, ErrNotFound) {
		t.Errorf("不存在的人：%v", err)
	}
	if err := s.Decide("boss", "amy", "approve", "", wide); !errors.Is(err, ErrState) {
		t.Errorf("已核准不能再核准：%v", err)
	}
}

func TestUsersFilter(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	s.Touch("bob", "", "")
	must(t, apply(s, "bob", "x", 1))
	p, err := s.Users("pending")
	must(t, err)
	all, _ := s.Users("")
	if len(p) != 1 || p[0].Username != "bob" || len(all) != 2 {
		t.Errorf("%v %v", p, all)
	}
}

// 每個人有一份免申請額度，加起來沒超過就能一直開；超過才要申請。
func TestFreeQuota(t *testing.T) {
	s := open(t)
	free := Quota{MemMB: 6144, DiskGB: 40, CPU: 4}
	set := func(on bool) { t.Helper(); must(t, s.SetAuto(Auto{On: on, Quota: free})) }
	no := func(when string, sv spec.Server, want error) {
		t.Helper()
		if err := s.CreateServer(sv); !errors.Is(err, want) {
			t.Errorf("%s：%v", when, err)
		}
	}
	allow := func(want Quota) {
		t.Helper()
		u, err := s.User("amy")
		must(t, err)
		if q, err := s.Allowed(u); err != nil || q != want {
			t.Errorf("%s 的額度 %v %v", u.Status, q, err)
		}
	}
	if a, err := s.Auto(); err != nil || !a.On || a.Quota != (Quota{MemMB: 6144, DiskGB: 10, CPU: 2}) {
		t.Error("還沒設過的時候：", a, err)
	}
	set(true)
	no("沒登入過", server(1, "amy", "one", 1024), ErrSuspended)
	s.Touch("amy", "", "")
	for i := range 4 { // 不數台數，只看加起來
		must(t, s.CreateServer(server(i+1, "amy", fmt.Sprint("srv-", i), 1536)))
	}
	no("加起來超過", server(5, "amy", "five", 1), ErrQuota)

	if err := s.Apply("amy", "x", 1, free); err == nil {
		t.Error("本來就有的大小不用申請")
	}
	more := Quota{MemMB: 8192, DiskGB: 40, CPU: 2}
	must(t, s.Apply("amy", "x", 1, more)) // 有一項比較大就可以申請
	allow(free)                           // 審核中照樣能用原本的
	must(t, s.Decide("b", "amy", "deny", "先不要", Quota{}))
	allow(free)
	must(t, s.Apply("amy", "x", 1, more))
	must(t, s.Decide("b", "amy", "approve", "", more))
	allow(Quota{MemMB: 8192, DiskGB: 40, CPU: 4}) // 每一項取大的
	must(t, s.CreateServer(server(5, "amy", "five", 2048)))
	no("核准的也用完", server(6, "amy", "six", 1), ErrQuota)

	must(t, s.Apply("amy", "x", 1, Quota{MemMB: 12288, DiskGB: 40, CPU: 2})) // 核准過還可以再申請
	allow(Quota{MemMB: 8192, DiskGB: 40, CPU: 4})
	must(t, s.Decide("b", "amy", "deny", "太大", Quota{}))
	allow(Quota{MemMB: 8192, DiskGB: 40, CPU: 4})

	must(t, s.Decide("b", "amy", "suspend", "x", Quota{}))
	allow(Quota{})
	no("停權", server(7, "amy", "seven", 1), ErrSuspended)
	must(t, s.Decide("b", "amy", "resume", "", Quota{}))
	if u, _ := s.User("amy"); u.Status != "approved" {
		t.Error("恢復後要記得核准過：", u.Status)
	}

	s.Touch("bob", "", "")
	must(t, s.Decide("b", "bob", "suspend", "x", Quota{})) // 沒申請過的人也能停權
	must(t, s.Decide("b", "bob", "resume", "", Quota{}))
	if u, _ := s.User("bob"); u.Status != "none" {
		t.Error(u.Status)
	}
	must(t, s.Decide("b", "bob", "quota", "", more)) // 也能直接給額度
	if u, _ := s.User("bob"); u.Status != "approved" || u.Quota != more {
		t.Errorf("%+v", u)
	}

	set(false)
	allow(more)
	s.Touch("eve", "", "")
	no("沒有免申請額度", server(8, "eve", "eight", 1024), ErrQuota)
	must(t, s.Apply("eve", "x", 1, Quota{MemMB: 2048, DiskGB: 5, CPU: 1}))
}

func TestQuota(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	must(t, s.CreateServer(server(1, "amy", "one", 4096)))
	if err := s.CreateServer(server(2, "amy", "two", 2049)); !errors.Is(err, ErrQuota) {
		t.Errorf("超過記憶體：%v", err)
	}
	big := server(2, "amy", "two", 2048)
	big.DiskGB = 11
	if err := s.CreateServer(big); !errors.Is(err, ErrQuota) {
		t.Errorf("超過硬碟：%v", err)
	}
	big = server(2, "amy", "two", 2048)
	big.CPU = 1.6
	if err := s.CreateServer(big); !errors.Is(err, ErrQuota) {
		t.Errorf("超過 CPU：%v", err)
	}
	must(t, s.CreateServer(server(2, "amy", "two", 2048)))
	if err := s.CreateServer(server(3, "amy", "three", 1)); !errors.Is(err, ErrQuota) {
		t.Errorf("全部用完：%v", err)
	}
	used, _ := s.Used("amy")
	if used != (Quota{MemMB: 6144, DiskGB: 10, CPU: 1}) {
		t.Errorf("%+v", used)
	}
}

func TestConcurrentCreate(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", Quota{MemMB: 3000, DiskGB: 500, CPU: 50})
	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		wg.Go(func() { errs[i] = s.CreateServer(server(i+1, "amy", fmt.Sprintf("srv-%d", i), 2048)) })
	}
	wg.Wait()
	ok := 0
	for _, e := range errs {
		if e == nil {
			ok++
		} else if !errors.Is(e, ErrQuota) {
			t.Error(e)
		}
	}
	if ok != 1 {
		t.Errorf("成功 %d 台，應該剛好 1 台", ok)
	}
}

func TestUndelete(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	approved(t, s, "bob", wide)
	one, two := server(1, "amy", "one", 4096), server(2, "amy", "two", 4096)
	must(t, s.CreateServer(one))
	if l, err := s.Trash(""); err != nil || len(l) != 0 {
		t.Error("沒刪的不在垃圾桶：", l, err)
	}
	if err := s.Undelete(one.ID, "one", true); !errors.Is(err, ErrNotFound) {
		t.Error("沒刪的不能還原：", err)
	}
	must(t, s.DeleteServer(one.ID))
	if sv, err := s.Deleted(one.ID); err != nil || sv.Owner != "amy" || sv.Name != "one" {
		t.Error(sv, err)
	}
	if l, _ := s.Trash("bob"); len(l) != 0 {
		t.Error("看到別人的：", l)
	}
	if l, _ := s.Trash("amy"); len(l) != 1 || l[0].ID != one.ID {
		t.Error(l)
	}
	must(t, s.CreateServer(two))
	if err := s.Undelete(one.ID, "one", true); !errors.Is(err, ErrQuota) {
		t.Error("還原也要看額度：", err)
	}
	must(t, s.DeleteServer(two.ID))
	must(t, s.CreateServer(server(3, "bob", "one", 1024)))
	if err := s.Undelete(one.ID, "one", true); !errors.Is(err, ErrNameTaken) {
		t.Error("名字被拿走了：", err)
	}
	must(t, s.Undelete(one.ID, "one-b", true))
	if sv, err := s.Server(one.ID); err != nil || sv.Name != "one-b" || sv.MemMB != 4096 || !slices.Equal(sv.Players, one.Players) {
		t.Error(sv, err)
	}
	if err := s.Undelete(two.ID, "two", true); !errors.Is(err, ErrQuota) {
		t.Error(err)
	}
	must(t, s.Undelete(two.ID, "two", false)) // 管理員不看額度
	must(t, s.DeleteServer(two.ID))
	must(t, s.Decide("boss", "amy", "suspend", "吵", Quota{}))
	if err := s.Undelete(two.ID, "two", true); !errors.Is(err, ErrSuspended) {
		t.Error(err)
	}
}

func TestNameReuse(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	approved(t, s, "bob", wide)
	must(t, s.CreateServer(server(1, "amy", "same", 2048)))
	if err := s.CreateServer(server(2, "bob", "same", 2048)); !errors.Is(err, ErrNameTaken) {
		t.Errorf("%v", err)
	}
	must(t, s.DeleteServer(server(1, "", "", 0).ID))
	if _, err := s.Server(server(1, "", "", 0).ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("刪掉的不該查得到：%v", err)
	}
	must(t, s.CreateServer(server(2, "bob", "same", 2048)))
}

func TestResize(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	must(t, s.CreateServer(server(1, "amy", "one", 2048)))
	must(t, s.CreateServer(server(2, "amy", "two", 2048)))
	id := server(1, "", "", 0).ID
	old, err := s.Resize(id, spec.Size{MemMB: 4096, CPU: 1.5}, true)
	if err != nil || old != (spec.Size{MemMB: 2048, CPU: 0.5}) {
		t.Fatal("剛好用完額度可以：", old, err)
	}
	if sv, _ := s.Server(id); sv.MemMB != 4096 || sv.CPU != 1.5 || sv.DiskGB != 5 {
		t.Errorf("%+v", sv)
	}
	for _, to := range []spec.Size{{MemMB: 4097, CPU: 1.5}, {MemMB: 4096, CPU: 1.6}} {
		if _, err := s.Resize(id, to, true); !errors.Is(err, ErrQuota) {
			t.Error(to, err)
		}
	}
	if _, err := s.Resize(id, spec.Size{MemMB: 9000, CPU: 4}, false); err != nil {
		t.Error("管理員不看額度：", err)
	}
	// 額度被調低以後還是能改小，只是不能再變大
	if _, err := s.Resize(id, spec.Size{MemMB: 8192, CPU: 4}, true); err != nil {
		t.Error("變小一定可以：", err)
	}
	if _, err := s.Resize(id, spec.Size{MemMB: 2048, CPU: 5}, true); !errors.Is(err, ErrQuota) {
		t.Error(err)
	}
	if _, err := s.Resize("ffffffffffff", spec.Size{MemMB: 2048, CPU: 1}, true); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestLowerQuotaKeepsServers(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	want := server(1, "amy", "one", 4096)
	must(t, s.CreateServer(want))
	must(t, s.Decide("b", "amy", "quota", "", Quota{MemMB: 2048, DiskGB: 15, CPU: 2}))
	list, err := s.Servers("amy")
	must(t, err)
	if len(list) != 1 || fmt.Sprint(list[0]) != fmt.Sprint(want) {
		t.Errorf("%+v", list)
	}
	if err := s.CreateServer(server(2, "amy", "two", 2048)); !errors.Is(err, ErrQuota) {
		t.Errorf("%v", err)
	}
	if all, _ := s.Servers(""); len(all) != 1 {
		t.Errorf("%v", all)
	}
	if none, _ := s.Servers("bob"); len(none) != 0 {
		t.Errorf("%v", none)
	}
}

func TestBadQuota(t *testing.T) {
	s := open(t)
	must(t, s.SetAuto(Auto{Quota: small}))
	s.Touch("amy", "", "")
	must(t, apply(s, "amy", "x", 1))
	if err := s.Decide("b", "amy", "approve", "", Quota{MemMB: 1, DiskGB: 1, CPU: 1}); err == nil {
		t.Error("負的額度應該不行")
	}
}

func TestAuditNewestFirst(t *testing.T) {
	s := open(t)
	must(t, s.Audit("amy", "start", "one", ""))
	must(t, s.Audit("boss", "approve", "amy", "1 台"))
	l, err := s.AuditList(1)
	must(t, err)
	if len(l) != 1 || l[0].Actor != "boss" || l[0].Detail != "1 台" || l[0].At == 0 {
		t.Errorf("%+v", l)
	}
}

// 舊的資料庫沒有新欄位，打開時要補上、資料要在。
func TestOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.sqlite")
	db, err := sql.Open("sqlite", path)
	must(t, err)
	_, err = db.Exec(schema + `;
		INSERT INTO users(username,name,email,status,q_servers,q_mem,q_disk,q_cpu) VALUES('amy','Amy','a@x','approved',1,6144,15,2);
		INSERT INTO servers VALUES('00000000000a','one','amy','vanilla','1.21.1','',2048,5,1,'["Amy_1"]',1,NULL);`)
	must(t, err)
	must(t, db.Close())
	for range 2 {
		s, err := Open(path)
		must(t, err)
		sv, err := s.Server("00000000000a")
		must(t, err)
		if sv.Open || len(sv.Players) != 1 {
			t.Errorf("舊的伺服器還是要名單：%+v", sv)
		}
		must(t, s.Close())
	}
}

func TestAccess(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	sv := server(1, "amy", "one", 2048)
	sv.Open, sv.Players = true, nil
	must(t, s.CreateServer(sv))
	if got, _ := s.Server(sv.ID); !got.Open || len(got.Players) != 0 {
		t.Errorf("%+v", got)
	}
	must(t, s.SetAccess(sv.ID, spec.Access{Players: []string{"Bob"}}))
	if got, _ := s.Server(sv.ID); got.Open || !slices.Equal(got.Players, []string{"Bob"}) {
		t.Errorf("%+v", got)
	}
	if err := s.SetAccess("ffffffffffff", spec.Access{}); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestSamples(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	sv := server(1, "amy", "one", 2048)
	must(t, s.CreateServer(sv))
	now := time.Date(2026, 12, 23, 15, 32, 0, 0, Taipei)
	put := func(ago time.Duration, up bool, online int) {
		t.Helper()
		st := spec.Status{State: "stopped"}
		if up {
			st = spec.Status{State: "running", Online: online}
		}
		must(t, s.AddSample(sv.ID, now.Add(-ago), st))
	}
	put(0, true, 1)
	put(time.Minute, true, 4) // 同一個 5 分鐘內取最多的
	put(time.Hour, true, 2)
	put(2*time.Hour, false, 0)
	put(24*time.Hour, true, 9) // 不在 24 小時內，但算在昨天
	put(40*24*time.Hour, true, 7)
	h, err := s.History(sv.ID, now)
	must(t, err)
	if len(h.Hours) != 24 || len(h.Days) != 30 {
		t.Fatal(len(h.Hours), len(h.Days))
	}
	if a, b, c, d := h.Hours[23], h.Hours[22], h.Hours[21], h.Hours[20]; !a.Up || a.Online != 4 || !b.Up || b.Online != 2 || c.Up || !c.Known || d.Known {
		t.Errorf("%+v %+v %+v %+v", a, b, c, d)
	}
	if h.Hours[23].At != time.Date(2026, 12, 23, 15, 0, 0, 0, Taipei).Unix() {
		t.Error(h.Hours[23])
	}
	// 今天三個時段裡有兩個時段是開的，每段 5 分鐘
	if a, b := h.Days[29], h.Days[28]; a.Minutes != 10 || b.Minutes != 5 || b.At != time.Date(2026, 12, 22, 0, 0, 0, 0, Taipei).Unix() {
		t.Errorf("%+v %+v", a, b)
	}
	if !h.Days[28].Known || h.Days[27].Known {
		t.Error("沒量到的日子不能說成沒有開")
	}
	must(t, s.PruneSamples(now))
	var n int
	must(t, s.db.QueryRow(`SELECT COUNT(*) FROM samples`).Scan(&n))
	if n != 4 {
		t.Error("超過 31 天的要清掉：", n)
	}
}

func TestPublic(t *testing.T) {
	s := open(t)
	approved(t, s, "amy", wide)
	sv := server(1, "amy", "one", 2048)
	sv.Public = true
	must(t, s.CreateServer(sv))
	if got, err := s.ByName("one"); err != nil || !got.Public {
		t.Error(got, err)
	}
	must(t, s.SetPublic(sv.ID, false))
	if got, _ := s.ByName("one"); got.Public {
		t.Error("要關得掉")
	}
	must(t, s.DeleteServer(sv.ID))
	if _, err := s.ByName("one"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestTraffic(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 23, 15, 32, 0, 0, Taipei)
	put := func(ago time.Duration, started, rx, tx int64) {
		t.Helper()
		must(t, s.AddSample("x", now.Add(-ago), spec.Status{State: "running", StartedAt: started, NetRx: rx, NetTx: tx}))
	}
	put(25*time.Hour, 100, 500, 50) // 昨天
	put(time.Hour, 100, 700, 90)    // 今天多了 200、40
	put(50*time.Minute, 100, 0, 0)  // 主機程式剛重開、還沒量到
	put(40*time.Minute, 100, 700, 95)
	put(30*time.Minute, 200, 10, 5) // 伺服器重開，計數從頭來
	must(t, s.AddSample("x", now.Add(-20*time.Minute), spec.Status{State: "stopped"}))
	put(0, 300, 1, 1)
	h, err := s.History("x", now)
	must(t, err)
	if a, b := h.Days[29], h.Days[28]; a.Rx != 211 || a.Tx != 51 || b.Rx != 500 || b.Tx != 50 {
		t.Errorf("%+v %+v", a, b)
	}
}

func TestChecks(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 23, 15, 32, 0, 0, Taipei)
	put := func(ago, late time.Duration, check string, ms int) {
		t.Helper()
		at := now.Add(-ago)
		must(t, s.AddSample("x", at, spec.Status{State: "running", Check: check, CheckMS: ms, CheckedAt: at.Add(-late).Unix()}))
	}
	put(25*time.Hour, 0, "fail", 0)
	put(24*time.Hour+5*time.Minute, 0, "ok", 90)
	put(time.Hour, 0, "ok", 10)
	put(time.Hour-30*time.Second, 30*time.Second, "ok", 10) // 同一次測試讀到兩遍
	put(30*time.Minute, 0, "fail", 0)
	put(20*time.Minute, 10*time.Minute, "fail", 0) // 上一輪的舊結果，不能再算一次
	put(0, 0, "ok", 30)
	h, err := s.History("x", now)
	must(t, err)
	if a, b := h.Days[29], h.Days[28]; a.Tests != 3 || a.Fails != 1 || b.Tests != 2 || b.Fails != 1 {
		t.Errorf("%+v %+v", a, b)
	}
	if h.AvgMS != 20 {
		t.Error("最近 24 小時平均：", h.AvgMS)
	}
}
