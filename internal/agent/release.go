package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"syscall"

	"on4g-mc/internal/doctor"
	"on4g-mc/internal/spec"
)

// before 是更新模組包之前的樣子，換回去要用。
type before struct {
	Server  spec.Server  `json:"server"` // 只用到版本和自動處理過的模組，大小和名單不換回去
	Dropped []doctor.Mod `json:"dropped,omitempty"`
	Gone    []string     `json:"gone,omitempty"`
	World   int64        `json:"world"` // 更新前存的那份世界；0 是那時候還沒有世界
}

func (r *record) release() spec.Release {
	x := spec.Release{File: r.Server.File, Error: r.PackError}
	if r.Was != nil {
		x.Was, x.WasAt = r.Was.Server.File, r.Was.World
	}
	return x
}

// pin 照安裝程式留下的紀錄，記住裝的是哪一版，以後開機都裝同一版。
// 沒有指定的話，安裝程式每次開機都會換成作者最新的，玩家電腦沒跟著換就進不去。
// 那個資料夾伺服器自己改得到，讀到的東西要驗過才用。
func (r *record) pin(root *os.Root) bool {
	name := map[spec.Kind]string{spec.Modrinth: manifests[0], spec.CurseForge: manifests[1]}[r.Server.Kind]
	if name == "" || r.Server.File != "" {
		return false
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	var m struct {
		VersionID string `json:"versionId"`
		FileID    int64  `json:"fileId"`
	}
	if json.NewDecoder(io.LimitReader(f, 16<<20)).Decode(&m) != nil {
		return false
	}
	next := r.Server
	if next.File = m.VersionID; next.Kind == spec.CurseForge {
		next.File = strconv.FormatInt(m.FileID, 10)
	}
	if next.File == "" || next.Validate() != nil {
		return false
	}
	r.Server, r.Stale = next, true // 版本寫在容器裡，下次開機要重建
	return true
}

func (a *Agent) pinned(id string, r *record) bool {
	dir, err := a.k.Mount(id)
	if err != nil {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	return r.pin(root)
}

// Update 把模組包換成 file 這一版；開始就回來。換之前先存一份世界，不滿意可以用 Rollback 整個換回去。
// 開著的會重開，開不起來的會再試一次；本來就關著的，下次開機才會裝。
func (a *Agent) Update(ctx context.Context, id, file string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	next := r.Server
	next.File = file
	if err := next.Validate(); err != nil {
		return err
	}
	switch {
	case file == "":
		return spec.Say("沒有說要換成哪一版")
	case r.Server.File == "":
		return spec.Say("模組包還沒裝好，裝好以後才能更新")
	case r.Restoring != 0:
		return spec.Say("世界還原到一半，先到「備份」再還原一次")
	case file == r.Server.File:
		return nil
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil {
		return err
	}
	rev, was := r.rev, &before{Server: r.Server, Dropped: r.Dropped, Gone: r.Gone}
	return a.swap(id, r, "update", "updating", i.Running || !r.Halted, func(ctx context.Context, j *job) error {
		if i.Running {
			if err := a.d.Stop(ctx, id); err != nil {
				return errors.Join(spec.Say("伺服器關不掉，所以沒有更新"), err)
			}
		}
		b, err := a.world(ctx, j, r, rev, "update")
		if err == nil {
			was.World = b.At
		} else if !errors.Is(err, errNoWorld) {
			return errors.Join(spec.Say("更新前要先存一份世界，但是沒有成功，所以沒有更新"), err)
		}
		return nil
	}, func(err error) {
		if r.PackError = ""; err != nil {
			r.PackError = said(err, "更新失敗，請再試一次")
			return
		}
		r.Was, r.Server.File, r.Gone, r.Server.Fetch = was, file, nil, nil // 新版可能補上了以前沒附的
		r.reinstall()
		a.prune(id)
	})
}

// Rollback 換回更新前的那一版，世界也換回那時候的；現在的世界會先另存一份。
func (a *Agent) Rollback(ctx context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.usable(id)
	if err != nil {
		return err
	}
	was := r.Was
	if was == nil {
		return spec.Say("沒有更新過，不用換回去")
	}
	var b spec.Backup
	if was.World != 0 {
		if b, err = a.findBackup(id, was.World); err != nil {
			return err
		}
	}
	i, err := a.d.Inspect(ctx, id)
	if err != nil {
		return err
	}
	rev := r.rev
	return a.swap(id, r, "rollback", "updating", i.Running || !r.Halted, func(ctx context.Context, j *job) error {
		if was.World != 0 {
			return a.restore(ctx, j, r, rev, b, i.Running)
		} else if i.Running {
			return a.d.Stop(ctx, id)
		}
		return nil
	}, func(err error) {
		if r.PackError = ""; err != nil {
			r.PackError = said(err, "換回上一版失敗，請再試一次")
			return
		}
		x := was.Server
		r.Server.File, r.Server.Removed, r.Server.Skip, r.Server.Need, r.Server.Fetch = x.File, x.Removed, x.Skip, x.Need, x.Fetch
		r.Was, r.Dropped, r.Gone, r.Dirty = nil, was.Dropped, was.Gone, true
		r.reinstall()
	})
}

// reinstall：版本換了，下次開機要重裝；以前的失敗都不算數。
func (r *record) reinstall() {
	r.Stale, r.Boot = true, 0
	r.Why, r.Lines, r.Tries, r.Heals, r.Back = "", nil, 0, 0, 0
}
