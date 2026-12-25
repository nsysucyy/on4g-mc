package agent

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

// plan 開好一台、把時鐘定在台灣時間 12/25（五）某個時候。回傳撥時鐘的函式，撥完會跑一輪。
func (w *world) plan(t *testing.T, tasks ...spec.Task) (id string, at func(string)) {
	t.Helper()
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, spec.Taipei)
	w.a.now = func() time.Time { return now }
	s := sv("a", "amy", 2048)
	must(t, w.a.Create(ctx, s))
	must(t, w.a.Start(ctx, s.ID))
	w.ready(t, s.ID, 5)
	must(t, w.a.SetTasks(s.ID, tasks))
	return s.ID, func(hms string) {
		t.Helper()
		x, err := time.ParseInLocation("2006-01-02 15:04:05", hms, spec.Taipei)
		must(t, err)
		now = x
		w.a.Sample(ctx)
		w.a.Drain()
	}
}

func (w *world) tasks(t *testing.T, id string) []spec.TaskState {
	t.Helper()
	l, err := w.a.List(ctx)
	must(t, err)
	return l[id].Tasks
}

const daily = 127

func stamp(day, h, m int) int64 { return time.Date(2026, 12, day, h, m, 0, 0, spec.Taipei).Unix() }

func TestTaskSay(t *testing.T) {
	w := setup(t)
	id, at := w.plan(t, spec.Task{At: 300, Days: daily, Do: "say", Text: "早安 大家"}, spec.Task{At: 301, Days: daily, Do: "command", Text: "/time set day"})
	if l := w.tasks(t, id); len(l) != 2 || l[0].Next != stamp(25, 5, 0) || l[0].Last != 0 {
		t.Errorf("%+v", l)
	}
	at("2026-12-25 04:59:58")
	if w.said("say 早安 大家") != 0 {
		t.Error("太早")
	}
	at("2026-12-25 05:00:03")
	at("2026-12-25 05:00:08")
	if n := w.said("say 早安 大家"); n != 1 {
		t.Error("一次就好：", n)
	}
	at("2026-12-25 05:01:00")
	if w.said("/time set day") != 1 {
		t.Error(w.d.lines)
	}
	if l := w.tasks(t, id); l[0].Next != stamp(26, 5, 0) || l[0].Last != stamp(25, 5, 0)+3 || l[0].Result != "ok" {
		t.Errorf("%+v", l)
	}
	w.d.noRcon = true
	at("2026-12-26 05:00:01")
	w.d.noRcon = false
	at("2026-12-26 05:00:06")
	if n := w.said("say 早安 大家"); n != 2 {
		t.Error("太忙沒說成，等一下再說：", n)
	}
	w.d.noRcon = true
	at("2026-12-27 05:00:01")
	at("2026-12-27 05:11:00")
	w.d.noRcon = false
	at("2026-12-27 05:12:00")
	if l := w.tasks(t, id); w.said("say 早安 大家") != 2 || l[0].Result != "fail" || l[0].Next != stamp(28, 5, 0) {
		t.Errorf("過很久了就算了 %+v", l)
	}
}

func TestTaskRestart(t *testing.T) {
	w := setup(t)
	id, at := w.plan(t, spec.Task{At: 300, Days: daily, Do: "restart"}, spec.Task{At: 300, Days: 1 << 5, Do: "restart"}, spec.Task{At: 300, Days: daily, Do: "say", Text: "再見"})
	warned := func() (l []string) {
		defer w.d.lock()()
		for _, x := range w.d.lines {
			if strings.Contains(x, "分鐘後") {
				l = append(l, x)
			}
		}
		return
	}
	at("2026-12-25 04:54:00")
	if len(warned()) != 0 {
		t.Error("太早")
	}
	at("2026-12-25 04:55:02")
	at("2026-12-25 04:55:07")
	at("2026-12-25 04:59:03")
	at("2026-12-25 04:59:08")
	if l := warned(); len(l) != 2 || l[0] != "say 伺服器 5 分鐘後會重開，世界會先存好" || l[1] != "say 伺服器 1 分鐘後會重開，世界會先存好" {
		t.Errorf("5 分鐘和 1 分鐘前各說一次，兩個排程同時也一樣：%q", l)
	}
	at("2026-12-25 05:00:02")
	if w.said("say 再見") != 1 {
		t.Error("同時的廣播要在重開前說")
	}
	i, _ := w.d.Inspect(ctx, id)
	if !i.Running || i.Health == "healthy" {
		t.Errorf("要重開：%+v", i)
	}
	w.ready(t, id, 9)
	at("2026-12-25 05:03:00")
	at("2026-12-25 05:03:05")
	if i, _ := w.d.Inspect(ctx, id); i.StartedAt != 9 {
		t.Error("兩個同時的只重開一次")
	}
	if l := w.tasks(t, id); l[0].Result != "ok" || l[0].Next != stamp(26, 5, 0) || l[1].Next != time.Date(2027, 1, 1, 5, 0, 0, 0, spec.Taipei).Unix() {
		t.Errorf("%+v", l)
	}
}

// 剛加的排程不到 5 分鐘：照實際剩下的時間說。
func TestTaskWarnLate(t *testing.T) {
	w := setup(t)
	_, at := w.plan(t, spec.Task{At: 243, Days: daily, Do: "restart"})
	at("2026-12-25 04:00:10")
	if w.said("say 伺服器 3 分鐘後會重開，世界會先存好") != 1 {
		t.Error(w.d.lines)
	}
}

func TestTaskSkips(t *testing.T) {
	w := setup(t)
	id, at := w.plan(t, spec.Task{At: 300, Days: daily, Do: "restart"}, spec.Task{At: 300, Days: daily, Do: "say", Text: "嗨"})
	must(t, w.a.Stop(ctx, id))
	w.a.Drain()
	at("2026-12-25 04:56:00")
	at("2026-12-25 05:00:02")
	if i, _ := w.d.Inspect(ctx, id); i.Running || len(w.d.lines) != 0 {
		t.Error("自己關的不能因為排程又開起來", i, w.d.lines)
	}
	if l := w.tasks(t, id); l[0].Result != "off" || l[1].Result != "off" || l[0].Next != stamp(26, 5, 0) {
		t.Errorf("%+v", l)
	}
	// 主機停很久才回來：錯過的不補做
	must(t, w.a.Start(ctx, id))
	w.ready(t, id, 20)
	at("2026-12-26 09:00:00")
	if i, _ := w.d.Inspect(ctx, id); i.StartedAt != 20 || w.said("say 嗨") != 0 {
		t.Error("過了四小時才重開會嚇到人")
	}
	if l := w.tasks(t, id); l[0].Result != "fail" || l[0].Next != stamp(27, 5, 0) {
		t.Errorf("%+v", l)
	}
}

// 剛好在備份或還在開機：等一下再重開。
func TestTaskWaits(t *testing.T) {
	w := setup(t)
	id, at := w.plan(t, spec.Task{At: 300, Days: daily, Do: "restart"})
	w.a.mu.Lock()
	w.a.job = &job{id: id, cancel: func() {}}
	w.a.mu.Unlock()
	at("2026-12-25 05:00:02")
	if i, _ := w.d.Inspect(ctx, id); i.StartedAt != 5 {
		t.Error("備份到一半不能重開")
	}
	w.a.mu.Lock()
	w.a.job = nil
	w.a.mu.Unlock()
	begun := time.Now().Unix()
	w.d.set(id, dock.Info{Exists: true, Running: true, Health: "starting", StartedAt: begun, MemMB: 2048})
	at("2026-12-25 05:12:00")
	if i, _ := w.d.Inspect(ctx, id); i.StartedAt != begun {
		t.Error("還在開機不能又重開")
	}
	w.ready(t, id, 6)
	at("2026-12-25 05:15:00")
	if i, _ := w.d.Inspect(ctx, id); i.StartedAt == 6 {
		t.Error("好了就重開")
	}
}

func TestSetTasks(t *testing.T) {
	w := setup(t)
	a, b := spec.Task{At: 300, Days: daily, Do: "say", Text: "一"}, spec.Task{At: 600, Days: daily, Do: "say", Text: "二"}
	id, at := w.plan(t, a)
	at("2026-12-25 05:00:01")
	must(t, w.a.SetTasks(id, []spec.Task{b, a}))
	w.open(t) // 重開主機程式也要記得
	l := w.tasks(t, id)
	if len(l) != 2 || l[0].Task != b || l[1].Task != a || l[1].Result != "ok" || l[1].Last == 0 || l[0].Last != 0 {
		t.Errorf("沒動到的要留著上次的結果：%+v", l)
	}
	if err := w.a.SetTasks(id, []spec.Task{{Do: "x"}}); err == nil || len(w.tasks(t, id)) != 2 {
		t.Error("亂填的不能收", err)
	}
	if err := w.a.SetTasks("ffffffffffff", nil); !errors.Is(err, agentclient.ErrNotFound) {
		t.Error(err)
	}
	must(t, w.a.SetTasks(id, nil))
	if len(w.tasks(t, id)) != 0 {
		t.Error("要能全部拿掉")
	}
}

func TestTasksHTTP(t *testing.T) {
	w := setup(t)
	s := sv("a", "amy", 2048)
	must(t, w.a.Create(ctx, s))
	sock := filepath.Join(t.TempDir(), "a.sock")
	ln, err := Listen(sock)
	must(t, err)
	go http.Serve(ln, Handler(w.a))
	var c agentclient.API = agentclient.New(sock)
	must(t, c.SetTasks(ctx, s.ID, []spec.Task{{At: 5, Days: 3, Do: "say", Text: "嗨"}}))
	l, err := c.List(ctx)
	if err != nil || len(l[s.ID].Tasks) != 1 || l[s.ID].Tasks[0].Text != "嗨" || l[s.ID].Tasks[0].Next == 0 {
		t.Errorf("%+v %v", l, err)
	}
	if err := c.SetTasks(ctx, s.ID, []spec.Task{{Do: "say"}}); err == nil {
		t.Error("要擋")
	}
}

// 開著但沒有回應：廣播說不了，重開正好救回來。
func TestTaskHung(t *testing.T) {
	w := setup(t)
	id, at := w.plan(t, spec.Task{At: 300, Days: daily, Do: "restart"}, spec.Task{At: 300, Days: daily, Do: "say", Text: "嗨"})
	w.d.set(id, dock.Info{Exists: true, Running: true, Health: "unhealthy", StartedAt: 5, MemMB: 2048})
	at("2026-12-25 04:58:00")
	at("2026-12-25 05:00:02")
	i, _ := w.d.Inspect(ctx, id)
	l := w.tasks(t, id)
	if i.StartedAt == 5 || l[0].Result != "ok" || l[1].Result != "fail" || len(w.d.lines) != 0 {
		t.Errorf("%+v %+v %q", i, l, w.d.lines)
	}
}

// 模組伺服器開久了會變慢，新開的先加好每天清晨重開；原版不用。
func TestDefaultTask(t *testing.T) {
	w := setup(t)
	w.a.now = func() time.Time { return time.Date(2026, 12, 25, 6, 0, 0, 0, spec.Taipei) }
	for id, kind := range map[string]spec.Kind{"a": spec.Vanilla, "b": spec.Modrinth} {
		s := sv(id, "amy-"+id, 2048)
		s.Kind, s.Pack = kind, ""
		if kind == spec.Modrinth {
			s.Pack = "https://modrinth.com/modpack/x"
		}
		must(t, w.a.Create(ctx, s))
		l := w.tasks(t, s.ID)
		if kind == spec.Vanilla {
			if len(l) != 0 {
				t.Errorf("原版不用：%+v", l)
			}
			continue
		}
		if len(l) != 1 || l[0].Task != (spec.Task{At: 300, Days: 127, Do: "restart"}) || l[0].Next != stamp(26, 5, 0) {
			t.Fatalf("%+v", l)
		}
		must(t, w.a.SetTasks(s.ID, nil))
		w.open(t)
		if len(w.tasks(t, s.ID)) != 0 {
			t.Error("拿掉了就不能自己跑回來")
		}
	}
}
