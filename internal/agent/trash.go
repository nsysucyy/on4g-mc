package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/spec"
)

// 刪掉的伺服器：硬碟在 trash/<編號>.img，設定在旁邊的 .json，世界備份留在原位。

func (a *Agent) binFile(id string) string { return filepath.Join(a.cfg.Root, "trash", id+".json") }

// bin 把設定存進垃圾桶，要在鎖內呼叫。跟「現在是開是關」有關的都歸零，還原後是關機的樣子。
func (a *Agent) bin(r *record) error {
	x := *r
	x.Drop, x.Bin, x.Halted, x.Slept, x.Waking, x.Quiet = false, false, true, false, false, false
	x.Tries, x.Heals, x.Back = 0, 0, 0
	b, err := json.Marshal(x)
	if err != nil {
		return err
	}
	p := a.binFile(r.Server.ID)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// Trash 是可以還原的伺服器，各自留到什麼時候。
func (a *Agent) Trash() map[string]int64 {
	out := map[string]int64{}
	for id, until := range a.k.Trashed() {
		if _, err := os.Stat(a.binFile(id)); err == nil {
			out[id] = until.Unix()
		}
	}
	return out
}

// Undelete 從垃圾桶拿回來，可以換名字。不會自己開機。
func (a *Agent) Undelete(ctx context.Context, id, name string) error {
	a.mu.Lock()
	r, err := a.unbin(id, name)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	a.disk.Lock()
	err = a.k.Untrash(id)
	a.disk.Unlock()
	if err == nil {
		_, err = a.k.Mount(id)
	}
	if err == nil {
		a.mu.Lock()
		r.Drop, r.Bin = false, false
		r.rev++
		if err = errors.Join(a.save(), a.writeRoutes()); err == nil {
			delete(a.busy, id)
			a.mu.Unlock()
			os.Remove(a.binFile(id))
			return nil
		}
		r.Drop, r.Bin = true, true
		a.mu.Unlock()
	}
	if e := a.clear(context.WithoutCancel(ctx), id); e != nil { // 放回垃圾桶
		log.Printf("%s 還原失敗後清理不完全：%v", id, e)
	}
	return err
}

// unbin 先記下來才動手，中途被砍掉的話下次啟動會放回垃圾桶。要在鎖內呼叫。
func (a *Agent) unbin(id, name string) (*record, error) {
	if a.recs[id] != nil {
		return nil, agentclient.ErrBusy
	}
	b, err := os.ReadFile(a.binFile(id))
	if _, ok := a.k.Trashed()[id]; !ok || os.IsNotExist(err) {
		return nil, agentclient.ErrNotFound
	}
	r := &record{}
	if err == nil {
		err = json.Unmarshal(b, r)
	}
	if err != nil {
		return nil, err
	}
	r.Server.Name = name
	if err := r.Server.Validate(); err != nil {
		return nil, err
	}
	for _, x := range a.recs {
		if x.Server.Name == r.Server.Name {
			return nil, spec.Say("這個名字有人用了")
		}
	}
	if r.IP, err = a.freeIP(); err != nil {
		return nil, err
	}
	r.Drop, r.Bin = true, true
	a.recs[id] = r
	if err := a.save(); err != nil {
		delete(a.recs, id)
		return nil, err
	}
	a.busy[id] = "restoring"
	return r, nil
}

// purge 清掉滿 7 天的，設定和備份跟著硬碟一起走。
func (a *Agent) purge(now time.Time) {
	ids, err := a.k.Purge(now)
	if err != nil || len(ids) > 0 {
		log.Printf("清垃圾桶：%v %v", ids, err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	left := a.k.Trashed()
	l, _ := filepath.Glob(a.binFile("*"))
	for _, p := range l {
		id := strings.TrimSuffix(filepath.Base(p), ".json")
		if _, ok := left[id]; ok || a.recs[id] != nil {
			continue
		}
		if err := errors.Join(os.RemoveAll(a.backupDir(id)), os.Remove(p)); err != nil {
			log.Print(err)
		}
	}
}
