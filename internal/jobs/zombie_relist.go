package jobs

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	heatmapPolishWindowStartMin = 8*60 + 30  // 510 (08:30 CST)
	heatmapPolishWindowEndMin   = 22*60 + 30 // 1350 (22:30 CST, exclusive -> max 1349)
)

// ComputeHeatmapPolishMinuteCST maps (todayCST, accID, itemID) deterministically to a
// daytime CST minute strictly in [510, 1349], assigning 80% weight to recommendedHours
// and 20% to full-day off-peak discovery across [08:30, 22:30) CST.
func ComputeHeatmapPolishMinuteCST(todayCST string, accID int64, itemID string, recommendedHours []int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(fmt.Sprintf("%s|%d|%s", todayCST, accID, itemID)))
	hashVal := h.Sum32()

	if len(recommendedHours) > 0 && (hashVal%10) < 8 {
		nHours := uint32(len(recommendedHours))
		q := hashVal / 10
		targetHour := recommendedHours[int(q%nHours)]
		if targetHour < 8 {
			targetHour = 8
		} else if targetHour > 22 {
			targetHour = 22
		}
		slotStart := targetHour * 60
		if slotStart < heatmapPolishWindowStartMin {
			slotStart = heatmapPolishWindowStartMin
		}
		slotEnd := targetHour*60 + 59
		if slotEnd >= heatmapPolishWindowEndMin {
			slotEnd = heatmapPolishWindowEndMin - 1
		}
		span := slotEnd - slotStart + 1
		if span < 1 {
			span = 1
		}
		offset := int((q / nHours) % uint32(span))
		return slotStart + offset
	}

	return heatmapPolishWindowStartMin + int(hashVal%uint32(heatmapPolishWindowEndMin-heatmapPolishWindowStartMin))
}

func (s *Scheduler) runAutoZombieRelist(ctx context.Context) *xianyu.AutoZombieRelistReport {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return &xianyu.AutoZombieRelistReport{SkippedReason: "store_nil"}
	}

	defaultAuto := false
	staticRoot := ""
	if s.Cfg != nil {
		defaultAuto = s.Cfg.AutomationEnabled
		staticRoot = s.Cfg.DataDir
	}

	var notifyFn func(ctx context.Context, event, title, markdown string)
	if s.NotifySvc != nil {
		notifyFn = func(nCtx context.Context, event, title, markdown string) {
			c, cancel := context.WithTimeout(context.WithoutCancel(nCtx), 15*time.Second)
			defer cancel()
			s.NotifySvc.Send(c, event, title, markdown, false)
		}
	}

	rep, err := xianyu.RunAutoZombieRelistTick(ctx, s.Store, xianyu.AutoZombieRelistOptions{
		DefaultAutomationEnabled: defaultAuto,
		RiskGuard:                s.RiskGuard,
		NotifyFn:                 notifyFn,
		AIConfig:                 s.loadAutolistAIConfig(ctx),
		StaticRoot:               staticRoot,
	})
	if err != nil {
		slog.Warn("scheduler auto zombie relist tick failed", "error", err)
		return rep
	}
	if rep != nil && (rep.Relisted > 0 || rep.Archived > 0) {
		slog.Info("scheduler auto zombie relist tick completed",
			"scanned", rep.Scanned,
			"relisted", rep.Relisted,
			"archived", rep.Archived,
		)
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType: "zombie_relist",
			Status:   "success",
			Message:  fmt.Sprintf("扫描 %d 件，重发 %d 件，归档 %d 件", rep.Scanned, rep.Relisted, rep.Archived),
		})
	}
	return rep
}
