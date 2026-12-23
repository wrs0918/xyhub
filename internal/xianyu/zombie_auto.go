package xianyu

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
)

var (
	zombieAutoCSTZone  = time.FixedZone("CST", 8*3600)
	autoZombieRelistMu sync.Mutex
)

// AutoZombieRelistOptions configures one automated zombie-item relist / archive tick.
type AutoZombieRelistOptions struct {
	DefaultAutomationEnabled bool
	NowFn                    func() time.Time
	RiskGuard                *RiskGuard
	NotifyFn                 func(ctx context.Context, event, title, markdown string)
	AIConfig                 AIConfig
	ImageOCRConfig           *compliance.ImageOCRConfig
	StaticRoot               string
	DailyCap                 int // default 2
	MaxPerTick               int // default 1
	ZeroExposureDays         int // default 7
	MaxRelistRounds          int // default 2
	MTOPOpts                 *MTOPOptions
	PublishFn                func(ctx context.Context, cookie string, input PublishInput, opts *MTOPOptions) *PublishResult
	UnshelveFn               func(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult
}

// AutoZombieRelistReport summarizes the outcome of RunAutoZombieRelistTick.
type AutoZombieRelistReport struct {
	SkippedReason string   `json:"skipped_reason,omitempty"`
	Scanned       int      `json:"scanned"`
	Relisted      int      `json:"relisted"`
	Archived      int      `json:"archived"`
	RelistedIDs   []string `json:"relisted_ids,omitempty"`
	ArchivedIDs   []string `json:"archived_ids,omitempty"`
}

// RunAutoZombieRelistTick scans online items with ~7 days of zero exposure,
// automatically relists them (refreshing copy & images and incrementing relist_round)
// when relist_round < MaxRelistRounds, and auto-archives them once relist_round >= MaxRelistRounds.
func RunAutoZombieRelistTick(ctx context.Context, store *db.Store, opts AutoZombieRelistOptions) (*AutoZombieRelistReport, error) {
	if store == nil || store.DB == nil {
		return &AutoZombieRelistReport{SkippedReason: "store_nil"}, fmt.Errorf("database store is nil")
	}
	autoZombieRelistMu.Lock()
	defer autoZombieRelistMu.Unlock()

	_ = db.EnsurePhase2Migrations(ctx, store.DB)
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)

	autoEnabled, aErr := store.IsAutomationEnabled(ctx, opts.DefaultAutomationEnabled)
	if aErr != nil {
		slog.Warn("zombie_auto read automation_enabled failed (fail-closed)", "error", aErr)
		return &AutoZombieRelistReport{SkippedReason: "automation_read_error"}, aErr
	}
	if !autoEnabled {
		return &AutoZombieRelistReport{SkippedReason: "automation_disabled"}, nil
	}

	rawEnable, foundEnable, sErr := store.GetSetting(ctx, "auto_zombie_relist_enabled", "")
	if sErr != nil {
		slog.Warn("zombie_auto read auto_zombie_relist_enabled failed (fail-closed)", "error", sErr)
		return &AutoZombieRelistReport{SkippedReason: "setting_read_error"}, sErr
	}
	if foundEnable {
		switch strings.ToLower(strings.TrimSpace(rawEnable)) {
		case "0", "false", "no", "off":
			return &AutoZombieRelistReport{SkippedReason: "auto_zombie_relist_disabled"}, nil
		}
	}

	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = db.NowUTC
	}
	nowUTC := nowFn().UTC()
	nowCST := nowUTC.In(zombieAutoCSTZone)
	curMin := nowCST.Hour()*60 + nowCST.Minute()
	if curMin < 8*60+30 || curMin > 22*60+30 {
		return &AutoZombieRelistReport{SkippedReason: "outside_active_window"}, nil
	}

	dailyCap := opts.DailyCap
	if dailyCap <= 0 {
		dailyCap = 2
	}
	maxPerTick := opts.MaxPerTick
	if maxPerTick <= 0 {
		maxPerTick = 1
	}
	zeroDays := opts.ZeroExposureDays
	if zeroDays <= 0 {
		zeroDays = 7
	}
	maxRounds := opts.MaxRelistRounds
	if maxRounds <= 0 {
		maxRounds = 2
	}

	pubFn := opts.PublishFn
	if pubFn == nil {
		pubFn = PublishItem
	}
	unshFn := opts.UnshelveFn
	if unshFn == nil {
		unshFn = UnshelveItem
	}

	dayStartUTC := db.FormatUTCTime(time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 0, 0, 0, 0, zombieAutoCSTZone).UTC())
	var relistedToday int
	if qErr := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM platform_items
		WHERE relist_round > 0 AND created_at >= ?
	`, dayStartUTC).Scan(&relistedToday); qErr != nil {
		slog.Warn("zombie_auto count today relists failed (fail-closed)", "error", qErr)
		return &AutoZombieRelistReport{SkippedReason: "daily_count_error"}, qErr
	}

	cutoffAgeUTC := db.FormatUTCTime(nowUTC.Add(-time.Duration(zeroDays) * 24 * time.Hour))
	coreEditCutoffUTC := db.FormatUTCTime(nowUTC.AddDate(0, 0, -7))
	metricStartDateCST := nowCST.AddDate(0, 0, -(zeroDays - 1)).Format("2006-01-02")
	minMetricDates := zeroDays - 1
	if minMetricDates < 1 {
		minMetricDates = 1
	}

	type zombieCandidate struct {
		accountID   int64
		itemID      string
		title       string
		relistRound int
		rawCookie   string
	}

	rows, qErr := store.Reader().QueryContext(ctx, `
		SELECT pi.account_id, pi.item_id, COALESCE(pi.title, ''), COALESCE(pi.relist_round, 0),
		       COALESCE(a.cookie, '')
		FROM platform_items pi
		JOIN accounts a ON a.id = pi.account_id
		WHERE LOWER(pi.status) = 'online'
		  AND a.enabled = 1
		  AND TRIM(a.cookie) != ''
		  AND COALESCE(a.keepalive_status, '') NOT IN ('risk_blocked', 'expired')
		  AND COALESCE(pi.oos_protected, 0) = 0
		  AND TRIM(COALESCE(pi.relisted_item_id, '')) = ''
		  AND pi.created_at <= ?
		  AND (pi.last_core_edit_at IS NULL OR TRIM(pi.last_core_edit_at) = '' OR pi.last_core_edit_at <= ?)
		  AND NOT EXISTS (
		      SELECT 1 FROM growth_experiments ge
		      WHERE ge.channel = 'xianyu'
		        AND ge.target_ref = (pi.account_id || ':' || pi.item_id)
		        AND ge.status IN ('proposed', 'running')
		  )
		  AND NOT EXISTS (
		      SELECT 1 FROM listings l
		      WHERE l.account_id = pi.account_id
		        AND l.source_item_id = pi.item_id
		        AND LOWER(l.status) IN ('scheduled', 'publishing')
		  )
		  AND (
		      (
		          COALESCE(pi.exposure_count, 0) = 0
		          AND COALESCE(pi.view_count, 0) = 0
		          AND COALESCE(pi.want_count, 0) = 0
		          AND NOT EXISTS (
		              SELECT 1 FROM item_daily_metrics idm0
		              WHERE idm0.account_id = pi.account_id
		                AND idm0.item_id = pi.item_id
		                AND idm0.metric_date >= ?
		                AND (idm0.delta_exposure > 0 OR idm0.delta_view > 0 OR idm0.delta_want > 0 OR idm0.order_count > 0)
		          )
		      )
		      OR EXISTS (
		          SELECT 1 FROM item_daily_metrics idm
		          WHERE idm.account_id = pi.account_id
		            AND idm.item_id = pi.item_id
		            AND idm.metric_date >= ?
		          GROUP BY idm.account_id, idm.item_id
		          HAVING COUNT(DISTINCT idm.metric_date) >= ?
		             AND COALESCE(SUM(idm.delta_exposure), 0) = 0
		             AND COALESCE(SUM(idm.delta_view), 0) = 0
		             AND COALESCE(SUM(idm.delta_want), 0) = 0
		             AND COALESCE(SUM(idm.order_count), 0) = 0
		      )
		  )
		ORDER BY pi.relist_round DESC, pi.created_at ASC, pi.id ASC
		LIMIT 30
	`, cutoffAgeUTC, coreEditCutoffUTC, metricStartDateCST, metricStartDateCST, minMetricDates)
	if qErr != nil {
		return nil, fmt.Errorf("zombie_auto scan candidates: %w", qErr)
	}

	var candidates []zombieCandidate
	for rows.Next() {
		var c zombieCandidate
		if scanErr := rows.Scan(&c.accountID, &c.itemID, &c.title, &c.relistRound, &c.rawCookie); scanErr != nil {
			continue
		}
		candidates = append(candidates, c)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("zombie_auto iterate candidates: %w", rErr)
	}
	_ = rows.Close()

	rep := &AutoZombieRelistReport{}
	for _, cand := range candidates {
		if ctx.Err() != nil || (rep.Relisted+rep.Archived) >= maxPerTick {
			break
		}

		decryptedCookie, decErr := store.OpenCookie(cand.rawCookie)
		if decErr != nil || strings.TrimSpace(decryptedCookie) == "" {
			slog.Warn("zombie_auto decrypt account cookie failed", "account_id", cand.accountID, "item_id", cand.itemID, "error", decErr)
			continue
		}

		if opts.RiskGuard != nil {
			if open, _ := opts.RiskGuard.IsCircuitOpen(cand.accountID); open {
				continue
			}
		}

		rep.Scanned++

		if cand.relistRound >= maxRounds {
			reason := fmt.Sprintf("连续 %d 轮重发后仍约 %d 天零曝光，自动下架归档", cand.relistRound, zeroDays)
			if err := autoArchiveZombieItemWithFn(ctx, store, opts.RiskGuard, cand.accountID, cand.itemID, reason, opts.MTOPOpts, nowFn, unshFn); err != nil {
				slog.Warn("zombie_auto archive item failed", "account_id", cand.accountID, "item_id", cand.itemID, "error", err)
				continue
			}
			rep.Archived++
			rep.ArchivedIDs = append(rep.ArchivedIDs, cand.itemID)
			if opts.NotifyFn != nil {
				opts.NotifyFn(ctx, "publish_result", "滞销商品已自动下架归档",
					fmt.Sprintf("商品 `%s`（%s）已完成 **%d** 轮洗白重发仍持续 %d 天零曝光，已自动下架并归档。",
						cand.itemID, cand.title, cand.relistRound, zeroDays))
			}
			continue
		}

		if relistedToday >= dailyCap {
			continue
		}

		prev, pErr := PreviewZombieRelist(ctx, store, opts.AIConfig, ZombieRelistPreviewReq{
			ItemID: cand.itemID,
		}, opts.MTOPOpts)
		if pErr != nil {
			slog.Warn("zombie_auto preview relist failed", "account_id", cand.accountID, "item_id", cand.itemID, "error", pErr)
			continue
		}
		if prev.ComplianceVerdict == compliance.VerdictBlock {
			slog.Warn("zombie_auto compliance blocked relist", "account_id", cand.accountID, "item_id", cand.itemID, "warnings", prev.ComplianceWarnings)
			continue
		}

		execRes, eErr := executeZombieRelist(ctx, store, opts.RiskGuard, ZombieRelistExecuteReq{
			ItemID:         cand.itemID,
			Title:          prev.NewTitle,
			Description:    prev.NewDescription,
			PriceCNY:       prev.NewPriceCNY,
			RefreshImage:   true,
			Mode:           "now",
			StaticRoot:     opts.StaticRoot,
			AIConfig:       opts.AIConfig,
			ImageOCRConfig: opts.ImageOCRConfig,
			nowFn:          nowFn,
		}, opts.MTOPOpts, pubFn, unshFn)
		if eErr != nil {
			slog.Warn("zombie_auto execute relist failed", "account_id", cand.accountID, "item_id", cand.itemID, "error", eErr)
			continue
		}

		relistedToday++
		rep.Relisted++
		rep.RelistedIDs = append(rep.RelistedIDs, cand.itemID)
		if opts.NotifyFn != nil {
			opts.NotifyFn(ctx, "publish_result", "滞销商品已自动洗白重发",
				fmt.Sprintf("原商品 `%s`（%s）持续 %d 天零曝光，已自动洗白重发为新商品 `%s`（第 **%d** 轮，旧商品下架=%v）。",
					cand.itemID, cand.title, zeroDays, execRes.NewItemID, execRes.RelistRound, execRes.OldUnshelved))
		}
	}

	return rep, nil
}
