package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"on4g-mc/internal/agentclient"
	"on4g-mc/internal/mcping"
	"on4g-mc/internal/routes"
	"on4g-mc/internal/spec"
)

// Door 替休眠的伺服器應門：清單上看得到「休眠中」，有人按加入就把它叫醒。
// 這裡誰都連得進來，說的話不能透露名單、擁有者和錯誤原因。
func (s *Web) Door() mcping.Door {
	return mcping.Door{
		Look: func(ctx context.Context, host string) string {
			_, v, ok := s.knock(ctx, host)
			if ok && v.State == "asleep" {
				return "休眠中，按加入就會叫醒它"
			}
			return wait(v, ok, "")
		},
		Join: func(ctx context.Context, host, player string) string {
			sv, v, ok := s.knock(ctx, host)
			if !ok || v.State != "asleep" {
				return wait(v, ok, "，再按一次加入")
			}
			if !sv.Open && !slices.ContainsFunc(sv.Players, func(p string) bool { return strings.EqualFold(p, player) }) {
				return "這台在休眠，而且你不在名單上。請主人把你的 Minecraft ID 加進去"
			}
			if err := s.api.Start(context.WithoutCancel(ctx), sv.ID); err != nil {
				switch {
				case errors.Is(err, agentclient.ErrFull):
					return "主機現在滿了，等別台休眠後再試"
				case errors.Is(err, agentclient.ErrBusy):
					return "正在處理，等一下再按一次加入"
				}
				log.Printf("%s 叫不醒：%v", sv.Name, err)
				return "暫時叫不醒，等一下再試"
			}
			s.audit("玩家", "wake", sv.Name, player)
			log.Printf("%s 被叫醒", sv.Name)
			s.refresh(ctx, 0)
			_, v, _ = s.knock(ctx, host)
			left := "一下"
			if n := seconds(v.ReadyAt); n > 0 {
				left = fmt.Sprintf(" %d 秒", n)
			}
			return "叫醒了！大約等" + left + "，再按一次加入"
		},
	}
}

// knock 找出網址是哪一台、現在怎麼了。停權的人的伺服器當作關機。
func (s *Web) knock(ctx context.Context, host string) (sv spec.Server, v spec.Status, ok bool) {
	name, ok := strings.CutSuffix(host, routes.Domain)
	if !ok {
		return sv, v, false
	}
	sv, err := s.db.ByName(name)
	if err != nil {
		return sv, v, false
	}
	v = s.current(ctx, sv)
	if v.State == "running" || v.State == "stopping" { // 開著的不會連到這裡，剛休眠或剛開好才會：馬上再問一次
		s.refresh(ctx, 0)
		v = s.current(ctx, sv)
	}
	return sv, v, true
}

func wait(v spec.Status, ok bool, then string) string {
	if !ok {
		return "找不到這台伺服器，檢查網址有沒有打錯"
	}
	switch v.State {
	case "running":
		return "已經開好了" + then
	case "starting", "installing":
		if n := seconds(v.ReadyAt); n > 0 {
			return fmt.Sprintf("正在開機，大約等 %d 秒%s", n, then)
		}
		return "快好了，等一下" + then
	case "restoring":
		return "正在還原世界，幾分鐘後" + then
	case "updating":
		return "正在換模組包的版本，問主人要裝哪一版，幾分鐘後" + then
	case "stopping":
		return "正在關機，等一下" + then
	case "stopped":
		return "主人把伺服器關了"
	case "error":
		return "沒有開成功，請主人看一下"
	}
	return "暫時不知道怎麼了，等一下再試"
}

// seconds 是還有幾秒，往上湊成 5 的倍數；過了就是 0。
func seconds(at int64) int64 { return max(0, (at-time.Now().Unix()+4)/5*5) }

// current 是給外面看的狀態：最多舊 3 秒；問不到主機時沿用最近量到的，太舊就說不知道。
func (s *Web) current(ctx context.Context, sv spec.Server) spec.Status {
	s.refresh(ctx, 3*time.Second)
	s.mu.Lock()
	v, at := s.last[sv.ID], s.lastAt
	s.mu.Unlock()
	if time.Since(at) > fresh || v.State == "" {
		v = spec.Status{State: "unknown"}
	}
	if u, err := s.db.User(sv.Owner); err != nil || u.Status == "suspended" {
		v = spec.Status{State: "stopped"}
	}
	v.State = shown(v)
	return v
}

// refresh 在上次量到的比 old 還舊時才去問主機。一次只問一個，外面的人一直重整也不會塞住。
func (s *Web) refresh(ctx context.Context, old time.Duration) {
	s.asking.Lock()
	defer s.asking.Unlock()
	s.mu.Lock()
	ok := old > 0 && time.Since(s.tried) < old
	s.mu.Unlock()
	if ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Wait)
	defer cancel()
	st, err := s.api.List(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tried = time.Now()
	if err == nil {
		s.last, s.lastAt = st, s.tried
	}
}
