package agent

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"on4g-mc/internal/spec"
)

// planned 是一個排程，和重開前提醒到哪裡了。
type planned struct {
	spec.TaskState
	Warned int `json:"warned,omitempty"` // 這次重開提醒過「幾分鐘內」了
}

const (
	lateSay     = 10 * time.Minute // 過了這麼久還沒說成就算了
	lateRestart = 30 * time.Minute // 重開可能要等備份做完
)

func fresh(l []spec.Task, now time.Time) (out []planned) {
	for _, t := range l {
		out = append(out, planned{TaskState: spec.TaskState{Task: t, Next: t.Next(now).Unix()}})
	}
	return
}

// SetTasks 換掉整份排程。沒動到的留著上次的結果。
func (a *Agent) SetTasks(id string, l []spec.Task) error {
	if err := spec.ValidateTasks(l); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	old, now := r.Tasks, []planned{}
	for _, t := range l {
		if i := slices.IndexFunc(old, func(p planned) bool { return p.Task == t }); i >= 0 {
			now = append(now, old[i])
		} else {
			now = append(now, fresh([]spec.Task{t}, a.now())...)
		}
	}
	r.Tasks = now
	if err := a.save(); err != nil {
		r.Tasks = old
		return err
	}
	return nil
}

func (r *record) tasks() []spec.TaskState {
	out := []spec.TaskState{}
	for _, p := range r.Tasks {
		out = append(out, p.TaskState)
	}
	return out
}

// plan 做時間到了的排程。每 5 秒跑一次；沒開的跳過，不會為了排程開機或叫醒。
func (a *Agent) plan(ctx context.Context, id string, st spec.Status) {
	a.mu.Lock()
	r, now := a.recs[id], a.now()
	if r == nil || r.Drop || len(r.Tasks) == 0 {
		a.mu.Unlock()
		return
	}
	// r.Tasks 有別人在鎖外面讀，所以一律換一份新的，不改原本的
	next, lines, due, changed := slices.Clone(r.Tasks), []string{}, []spec.TaskState{}, false
	done := func(p *planned, result string) {
		p.Last, p.Result, p.Next, p.Warned, changed = now.Unix(), result, p.Task.Next(now).Unix(), 0, true
	}
	restart, warn := false, 0
	hung := st.State == "error" && st.StartedAt > 0 && r.Installed // 開著但沒有回應
	for i := range next {
		p := &next[i]
		left := time.Unix(p.Next, 0).Sub(now)
		late := lateSay
		if p.Do == "restart" {
			late = lateRestart
		}
		switch {
		case left > 0:
			if p.Do == "restart" && st.State == "running" {
				for _, m := range []int{1, 5} {
					if left <= time.Duration(m)*time.Minute && (p.Warned == 0 || p.Warned > m) {
						p.Warned, changed = m, true
						warn = int((left + time.Minute - 1) / time.Minute)
						break
					}
				}
			}
		case -left > late:
			done(p, "fail")
		case hung && p.Do != "restart":
			done(p, "fail")
		case !hung && (st.State == "stopped" || st.State == "error"):
			done(p, "off")
		case !hung && st.State != "running" || a.busy[id] != "": // 還在開機或關機，等一下
		case p.Do == "restart":
			restart = true
		default:
			due = append(due, p.TaskState)
		}
	}
	if warn > 0 {
		lines = append(lines, fmt.Sprintf("say 伺服器 %d 分鐘後會重開，世界會先存好", warn))
	}
	if changed {
		r.Tasks = next
		if err := a.save(); err != nil {
			log.Print(err)
		}
	}
	a.mu.Unlock()

	for _, line := range lines {
		if _, err := a.d.Command(ctx, id, line); err != nil {
			log.Printf("%s 重開前的提醒沒說成：%v", id, err)
		}
	}
	finish := func(which func(planned) bool) { // 要在鎖內呼叫
		next := slices.Clone(r.Tasks)
		for i := range next {
			if which(next[i]) {
				p := &next[i]
				p.Last, p.Result, p.Next, p.Warned = now.Unix(), "ok", p.Task.Next(now).Unix(), 0
			}
		}
		r.Tasks = next
		if err := a.save(); err != nil {
			log.Print(err)
		}
	}
	for _, t := range due {
		line := t.Text
		if t.Do == "say" {
			line = "say " + line
		}
		if _, err := a.d.Command(ctx, id, line); err != nil {
			log.Printf("%s 排程沒做成，等一下再試：%v", id, err)
			continue
		}
		a.mu.Lock()
		if a.recs[id] == r {
			finish(func(p planned) bool { return p.Task == t.Task && p.Next == t.Next })
		}
		a.mu.Unlock()
	}
	if !restart {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recs[id] != r || r.Drop || a.busy[id] != "" || a.job != nil && a.job.id == id {
		return
	}
	ready := func(p planned) bool { return p.Do == "restart" && p.Next <= now.Unix() }
	if !slices.ContainsFunc(r.Tasks, ready) { // 剛剛被拿掉了
		return
	}
	finish(ready) // 先記做過了，不然主機程式剛好停掉的話，回來會再重開一次
	log.Printf("%s 照排程重開", id)
	a.close(r, true, false)
}
