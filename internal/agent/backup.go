package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"on4g-mc/internal/bundle"
	"on4g-mc/internal/dock"
	"on4g-mc/internal/spec"
)

// 每種備份留最近幾份。
var backupKeep = map[string]int{"auto": 7, "manual": 3, "before": 2, "update": 1}

const autoFree = 40 // 自動備份要留給主機的空間（GB），比手動的多，才不會半夜自己把硬碟塞滿

var errNoWorld = spec.Say("還沒有世界可以備份")

// nextBackup 是下一個凌晨 4:20，那時候最少人玩。
func nextBackup(now time.Time) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), 4, 20, 0, 0, time.Local)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

func (a *Agent) backupDir(id string) string { return filepath.Join(a.cfg.Root, "backup", id) }

func (a *Agent) backupFile(id string, b spec.Backup) string {
	return filepath.Join(a.backupDir(id), fmt.Sprintf("%d-%s.zip", b.At, b.Kind))
}

// backupList 列出這台的備份，新的在前面。
func (a *Agent) backupList(id string) []spec.Backup {
	out := []spec.Backup{}
	l, _ := os.ReadDir(a.backupDir(id))
	for _, e := range l {
		var b spec.Backup
		name, ok := strings.CutSuffix(e.Name(), ".zip")
		if _, err := fmt.Sscanf(name, "%d-%s", &b.At, &b.Kind); !ok || err != nil {
			continue
		}
		if st, err := e.Info(); err == nil {
			b.Size = st.Size()
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(x, y spec.Backup) int { return cmp.Compare(y.At, x.At) })
	return out
}

func (a *Agent) findBackup(id string, at int64) (spec.Backup, error) {
	for _, b := range a.backupList(id) {
		if b.At == at {
			return b, nil
		}
	}
	return spec.Backup{}, spec.Say("找不到這份備份，可能已經被新的換掉了")
}

// backupsOf 是頁面要顯示的備份狀態。呼叫前要先拿 a.mu。
func (a *Agent) backupsOf(id string, r *record) spec.Backups {
	b := spec.Backups{Error: r.BackupError, List: a.backupList(id)}
	if j := a.job; j != nil && j.id == id && (j.kind == "backup" || j.kind == "restore") {
		b.Job, b.Percent, b.Error = j.kind, j.percent(), ""
	}
	return b
}

// Backup 馬上備份世界；開始就回來，進度看 Status.Backups。
func (a *Agent) Backup(_ context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	if !r.Installed {
		return errNoWorld
	}
	return a.backup(id, r, "manual")
}

func (a *Agent) backup(id string, r *record, kind string) error {
	rev := r.rev
	return a.begin(id, "backup", func(ctx context.Context, j *job) error {
		_, err := a.world(ctx, j, r, rev, kind)
		return err
	}, func(err error) {
		if err == nil {
			i, e := a.d.Inspect(context.Background(), id)
			r.Dirty, r.BackupError = e != nil || i.Running, "" // 還開著的話，之後還會再變
			a.prune(id)
		} else {
			r.Dirty, r.BackupError = true, said(err, "備份失敗，請再試一次")
		}
		if kind == "auto" {
			r.NextBackup = nextBackup(a.now()).Unix()
			if err != nil {
				r.NextBackup = a.now().Add(time.Hour).Unix()
			}
		}
		if err := a.save(); err != nil {
			log.Print(err)
		}
	})
}

// world 把世界壓成一份備份，再整份讀一遍確定沒壞。
func (a *Agent) world(ctx context.Context, j *job, r *record, rev int, kind string) (b spec.Backup, err error) {
	b = spec.Backup{At: a.now().Unix(), Kind: kind}
	if l := a.backupList(j.id); len(l) > 0 {
		b.At = max(b.At, l[0].At+1) // 時間就是編號，不能重複
	}
	out, spare := a.backupFile(j.id, b), bundleFree
	if kind == "auto" {
		spare = autoFree
	}
	err = a.archive(ctx, j, r, rev, out, spare, func(dir string) (string, []string, map[string]string, error) {
		l, err := bundle.Worlds(dir)
		if err == nil && len(l) == 0 {
			err = errNoWorld
		}
		return "", l, nil, err
	})
	if err == nil {
		if _, err = bundle.Check(ctx, out); err != nil {
			os.Remove(out)
		}
	}
	return b, err
}

// prune 刪掉太舊的。
func (a *Agent) prune(id string) {
	n := map[string]int{}
	for _, b := range a.backupList(id) {
		if n[b.Kind]++; n[b.Kind] > backupKeep[b.Kind] {
			if err := os.Remove(a.backupFile(id, b)); err != nil {
				log.Print(err)
			}
		}
	}
}

// backups 看有沒有哪一台該自動備份了，一次做一台。
func (a *Agent) backups() {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	for id, r := range a.recs {
		if a.job != nil {
			return
		}
		if r.Drop || a.busy[id] != "" || r.NextBackup > now.Unix() {
			continue
		}
		if !r.Installed || !r.Dirty && r.NextBackup != 0 { // 沒有新東西，等下一次
			r.NextBackup = nextBackup(now).Unix()
			continue
		}
		if err := a.backup(id, r, "auto"); err != nil {
			log.Print(err)
		}
	}
}

// OpenBackup 開啟一份備份。
func (a *Agent) OpenBackup(id string, at int64) (*os.File, time.Time, error) {
	if err := a.has(id); err != nil {
		return nil, time.Time{}, err
	}
	b, err := a.findBackup(id, at)
	if err != nil {
		return nil, time.Time{}, err
	}
	f, err := os.Open(a.backupFile(id, b))
	return f, time.Unix(at, 0), err
}

// Restore 把世界換成那個時間的備份；開始就回來。現在的世界會先另存一份。
func (a *Agent) Restore(ctx context.Context, id string, at int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	b, err := a.findBackup(id, at)
	if err != nil {
		return err
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil {
		return err
	}
	rev := r.rev
	return a.swap(id, r, "restore", "restoring", i.Running, func(ctx context.Context, j *job) error {
		return a.restore(ctx, j, r, rev, b, i.Running)
	}, func(err error) {
		r.Dirty, r.BackupError = true, ""
		if err != nil {
			r.BackupError = said(err, "還原失敗，請通知管理員")
		}
	})
}

// swap 在背景關機、換掉東西（f），做完在鎖內呼叫 end；again 是做完要開起來。中間不能開關機，頁面顯示 state。
func (a *Agent) swap(id string, r *record, kind, state string, again bool, f func(ctx context.Context, j *job) error, end func(err error)) error {
	err := a.begin(id, kind, f, func(err error) {
		delete(a.busy, id)
		delete(a.hold, id)
		r.rev++
		end(err)
		if r.Restoring != 0 {
			r.Halted = true // 世界只有一半，不要自動重開
		} else if again {
			r.Tries = 0
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if err := a.start(ctx, r); err != nil {
				log.Printf("%s %s 後開不起來：%v", id, kind, err)
			}
		}
		if err := a.save(); err != nil {
			log.Print(err)
		}
	})
	if err == nil {
		a.busy[id], a.hold[id] = state, again
	}
	return err
}

func (a *Agent) restore(ctx context.Context, j *job, r *record, rev int, b spec.Backup, running bool) error {
	src := a.backupFile(j.id, b)
	size, err := bundle.Check(ctx, src)
	if err != nil {
		return errors.Join(spec.Say("這份備份壞掉了，沒有動到你的世界"), err)
	}
	if running {
		if err := a.d.Stop(ctx, j.id); err != nil {
			return err
		}
	}
	var old spec.Backup
	err = errNoWorld
	if r.Restoring == 0 { // 上次還原到一半的話，現在的世界是壞的，不用存
		old, err = a.world(ctx, j, r, rev, "before")
	}
	if err != nil && !errors.Is(err, errNoWorld) {
		return errors.Join(spec.Say("還原前要先存一份現在的世界，但是沒有成功，所以沒有還原"), err)
	}
	saved := err == nil
	dir, err := a.k.Mount(j.id)
	if err != nil {
		return err
	}
	if err := a.restoring(r, b.At); err != nil {
		return err
	}
	// 從這裡開始就算主機程式要結束，也要先做完
	ctx = context.WithoutCancel(ctx)
	j.bytes.Store(0)
	j.size.Store(size)
	if err = a.unzip(ctx, src, dir, uid(), j.bytes.Store); err != nil {
		if !saved {
			return err
		}
		if e := a.unzip(ctx, a.backupFile(j.id, old), dir, uid(), func(int64) {}); e != nil {
			return errors.Join(err, e)
		}
		why := said(explain(err), "")
		if why != "" {
			why = "（" + why + "）"
		}
		err = errors.Join(spec.Say("還原沒有成功%s，世界已經換回原本的樣子", why), err)
	}
	a.mu.Lock()
	a.prune(j.id)
	a.mu.Unlock()
	return errors.Join(err, a.restoring(r, 0))
}

func uid() int {
	if os.Geteuid() == 0 {
		return dock.UID
	}
	return -1
}

// restoring 記下「世界正在換」，主機程式當掉後下次啟動才知道要接著做完。
func (a *Agent) restoring(r *record, at int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r.Restoring = at
	return a.save()
}

// finishRestore 在啟動時把上次做到一半的還原做完。
func (a *Agent) finishRestore(ctx context.Context, id string, r *record) {
	b, err := a.findBackup(id, r.Restoring)
	if err == nil {
		var dir string
		if dir, err = a.k.Mount(id); err == nil {
			err = a.unzip(ctx, a.backupFile(id, b), dir, uid(), func(int64) {})
		}
	}
	if err != nil {
		log.Printf("%s 上次還原到一半，這次也沒做完：%v", id, err)
		r.Halted, r.BackupError = true, "還原到一半中斷了，請再還原一次"
	} else {
		r.Restoring, r.Halted, r.Dirty, r.BackupError = 0, true, true, ""
		a.prune(id)
	}
	if err := a.save(); err != nil {
		log.Print(err)
	}
}
