package jobs

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/autopilot"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func (s *Scheduler) loadAutolistAIConfig(ctx context.Context) xianyu.AIConfig {
	var fallback xianyu.AIConfig
	if s.Cfg != nil {
		fallback = xianyu.AIConfig{
			BaseURL:  strings.TrimSpace(s.Cfg.AIBaseURL),
			APIKey:   strings.TrimSpace(s.Cfg.AIAPIKey),
			Model:    strings.TrimSpace(s.Cfg.AIModel),
			ProxyURL: strings.TrimSpace(s.Cfg.AIProxyURL),
		}
	}
	if s.Store == nil {
		return fallback
	}
	return xianyu.LoadAICSConfig(ctx, s.Store, fallback).ToAIConfig()
}

// autolistTick runs the Phase A auto-list flywheel:
//   - Strictly gated by automation_enabled=true AND autolist_enabled=true (independent of growth_autopilot_enabled).
//   - Runs opportunity discovery at most once per CST day while enabled.
//   - Runs RunAutolistTick to enforce caps, CST window, per-account 1h+ jitter spacing, compliance,
//     title/image dedup, category probation, automatic blacklisting, and risk pause.
func (s *Scheduler) autolistTick(ctx context.Context) {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return
	}
	if !s.autolistRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.autolistRunning.Store(false)

	defaultAuto := false
	staticRoot := ""
	if s.Cfg != nil {
		defaultAuto = s.Cfg.AutomationEnabled
		staticRoot = s.Cfg.DataDir
	}

	autoEnabled, aErr := s.Store.IsAutomationEnabled(ctx, defaultAuto)
	if aErr != nil {
		slog.Warn("scheduler autolistTick read automation_enabled failed (fail-closed)", "error", aErr)
		return
	}
	if !autoEnabled {
		return
	}
	autolistEnabled, alErr := s.Store.IsAutolistEnabled(ctx, false)
	if alErr != nil {
		slog.Warn("scheduler autolistTick read autolist_enabled failed (fail-closed)", "error", alErr)
		return
	}
	if !autolistEnabled {
		return
	}

	aiCfg := s.loadAutolistAIConfig(ctx)

	// Daily CST opportunity scan (runs only when autolist is explicitly enabled).
	todayCST := db.NowUTC().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
	s.mu.Lock()
	shouldScan := s.lastDiscoveryDate != todayCST
	s.mu.Unlock()
	if shouldScan {
		discCtx, discCancel := context.WithTimeout(ctx, 2*time.Minute)
		discRep, dErr := autopilot.DiscoverOpportunities(discCtx, s.Store, autopilot.DiscoveryOptions{
			RiskGuard:  s.RiskGuard,
			NotifySvc:  s.NotifySvc,
			AIConfig:   aiCfg,
			StaticRoot: staticRoot,
		})
		discCancel()
		if dErr != nil {
			slog.Warn("scheduler daily opportunity discovery failed", "error", dErr)
		} else {
			s.mu.Lock()
			s.lastDiscoveryDate = todayCST
			s.mu.Unlock()
			slog.Info("scheduler daily opportunity discovery completed",
				"scanned", discRep.Scanned,
				"candidates", discRep.Candidates,
				"rejected", discRep.Rejected,
				"blacklisted", discRep.Blacklisted,
				"promoted", discRep.Promoted,
				"rules_created", discRep.RulesCreated,
				"presets_created", discRep.PresetsCreated,
			)
		}
	}

	// Delayed exact-title search shadow-ban probe (45m..24h window, max 1 item/tick, RGV587-guarded).
	probeCtx, probeCancel := context.WithTimeout(ctx, 45*time.Second)
	probeRep, pErr := autopilot.RunDelayedSearchProbe(probeCtx, s.Store, autopilot.DelayedProbeOptions{
		RiskGuard: s.RiskGuard,
		NotifySvc: s.NotifySvc,
	})
	probeCancel()
	if pErr != nil {
		slog.Warn("scheduler delayed search probe failed", "error", pErr)
	} else if probeRep != nil && (probeRep.Probed > 0 || probeRep.BlacklistedCategory || probeRep.BlacklistedSKU) {
		slog.Info("scheduler delayed search probe completed",
			"item_id", probeRep.ItemID,
			"visible", probeRep.Visible,
			"blocked", probeRep.Blocked,
			"blacklisted_category", probeRep.BlacklistedCategory,
			"blacklisted_sku", probeRep.BlacklistedSKU,
		)
	}

	rep, err := autopilot.RunAutolistTick(ctx, s.Store, autopilot.AutolistTickOptions{
		DefaultAutomationEnabled: defaultAuto,
		RiskGuard:                s.RiskGuard,
		NotifySvc:                s.NotifySvc,
		AIConfig:                 aiCfg,
		StaticRoot:               staticRoot,
	})
	if err != nil {
		slog.Warn("scheduler autolist tick failed", "error", err)
		return
	}
	if rep != nil && (rep.Published > 0 || rep.Blacklisted > 0 || rep.Paused) {
		slog.Info("scheduler autolist tick completed",
			"published", rep.Published,
			"probation", rep.Probation,
			"rejected", rep.Rejected,
			"blacklisted", rep.Blacklisted,
			"paused", rep.Paused,
			"skipped_reason", rep.SkippedReason,
		)
	}
}
