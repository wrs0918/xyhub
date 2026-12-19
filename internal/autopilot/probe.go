package autopilot

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	probeMaxAge      = 24 * time.Hour
	probeMaxPages    = 3
	probePageSize    = 20
)

// SearchPageFunc searches Xianyu for keyword at page (1-based) and returns matching peer items.
type SearchPageFunc func(ctx context.Context, accountID int64, cookie, keyword string, page int) ([]xianyu.MarketItem, error)

// DelayedProbeOptions configures RunDelayedSearchProbe.
type DelayedProbeOptions struct {
	NowFn        func() time.Time
	RiskGuard    *xianyu.RiskGuard
	NotifySvc    *notify.Service
	SearchPageFn SearchPageFunc
}

// DelayedProbeReport summarizes one delayed search shadow-ban probe run (max 1 item/tick).
type DelayedProbeReport struct {
	SkippedReason       string `json:"skipped_reason,omitempty"`
	Probed              int    `json:"probed"`
	Visible             int    `json:"visible"`
	Blocked             int    `json:"blocked"`
	BlacklistedCategory bool   `json:"blacklisted_category,omitempty"`
	BlacklistedSKU      bool   `json:"blacklisted_sku,omitempty"`
	ItemID              string `json:"item_id,omitempty"`
	OpportunityID       int64  `json:"opportunity_id,omitempty"`
	Error               string `json:"error,omitempty"`
}

type probeCandidate struct {
	id           int64
	supplierID   int64
	upstreamSKU  string
	categoryKey  string
	categoryRisk string
	listedItemID string
	listedTitle  string
	accountID    sql.NullInt64
	listedAt     string
}

// RunDelayedSearchProbe inspects at most 1 recently published (`listed` / `probation`)
// opportunity inside [autolist_probe_after_min, 24h] using an exact-title search across
// pages 1..3:
//   - Found in top 3 pages -> marks `probe_status='visible'`.
//   - Missing from all 3 pages -> marks `probe_status='blocked'` and:
//     * account/edu/unknown category -> calls BlacklistCategory (blacklists entire category).
//     * safe category -> blacklists ONLY this SKU (never the category) + notifies + audits.
//   - Search/network/RGV587 error -> NEVER treated as blocked; logs warning and leaves
//     `probed_at` NULL so a future tick retries safely.
func RunDelayedSearchProbe(ctx context.Context, store *db.Store, opts DelayedProbeOptions) (*DelayedProbeReport, error) {
	rep := &DelayedProbeReport{}
	if store == nil || store.DB == nil {
		return rep, fmt.Errorf("database store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return rep, fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	cfg, err := store.GetAutolistConfig(ctx)
	if err != nil {
		return rep, fmt.Errorf("read autolist config: %w", err)
	}
	probeAfter := time.Duration(cfg.ProbeAfterMin) * time.Minute
	if probeAfter < 5*time.Minute {
		probeAfter = 45 * time.Minute
	}

	nowUTC := db.NowUTC()
	if opts.NowFn != nil {
		nowUTC = opts.NowFn().UTC()
	}

	cand, found, err := loadNextProbeCandidate(ctx, store, nowUTC, probeAfter, probeMaxAge)
	if err != nil {
		return rep, err
	}
	if !found {
		rep.SkippedReason = "no_due_probe"
		return rep, nil
	}

	// Select account (prefer the account that published the item; else first enabled Xianyu account).
	acc, accFound, accErr := resolveProbeAccount(ctx, store, cand.accountID)
	if accErr != nil {
		return rep, accErr
	}
	if !accFound {
		rep.SkippedReason = "no_account"
		return rep, nil
	}

	// Protect against RGV587 / circuit open / keepalive异常 / polish_risk_paused.
	if acc.keepaliveStat == "risk_blocked" || acc.keepaliveStat == "expired" {
		rep.SkippedReason = "account_risk_paused"
		return rep, nil
	}
	if opts.RiskGuard != nil {
		if open, _ := opts.RiskGuard.IsCircuitOpen(acc.id); open {
			rep.SkippedReason = "risk_circuit_open"
			return rep, nil
		}
	}
	if paused, _ := isPolishRiskPaused(ctx, store, acc.id, nowUTC); paused {
		rep.SkippedReason = "polish_risk_paused"
		return rep, nil
	}

	searchFn := opts.SearchPageFn
	if searchFn == nil {
		searchFn = func(c context.Context, accountID int64, cookie, keyword string, page int) ([]xianyu.MarketItem, error) {
			items, _, sErr := xianyu.SearchMarketItems(c, cookie, keyword, page, probePageSize, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(store, accountID),
			})
			return items, sErr
		}
	}

	probeTitle := strings.TrimSpace(cand.listedTitle)
	normProbeTitle := NormalizeTitle(probeTitle)
	rep.OpportunityID = cand.id
	rep.ItemID = cand.listedItemID

	hit := false
	for page := 1; page <= probeMaxPages; page++ {
		if opts.RiskGuard != nil {
			if rlErr := opts.RiskGuard.EnforceAccountReadRateLimit(ctx, acc.id, 500*time.Millisecond); rlErr != nil {
				rep.SkippedReason = "risk_rate_limit"
				rep.Error = rlErr.Error()
				slog.Warn("delayed search probe skipped by risk guard", "opp_id", cand.id, "item_id", cand.listedItemID, "error", rlErr)
				return rep, nil
			}
		}

		items, sErr := searchFn(ctx, acc.id, acc.cookie, probeTitle, page)
		if sErr != nil {
			// NEVER treat search/network/risk errors as shadow-ban blocked!
			if opts.RiskGuard != nil && IsRiskError(sErr.Error()) {
				opts.RiskGuard.OpenCircuit(acc.id)
			}
			rep.SkippedReason = "probe_error"
			rep.Error = sErr.Error()
			slog.Warn("delayed search probe failed (will retry later)",
				"opp_id", cand.id,
				"item_id", cand.listedItemID,
				"page", page,
				"error", sErr,
			)
			return rep, nil
		}

		for _, it := range items {
			if cand.listedItemID != "" && strings.TrimSpace(it.ItemID) == strings.TrimSpace(cand.listedItemID) {
				hit = true
				break
			}
			if normProbeTitle != "" && NormalizeTitle(it.Title) == normProbeTitle {
				hit = true
				break
			}
		}
		if hit {
			break
		}
	}

	nowStr := db.FormatUTCTime(nowUTC)
	rep.Probed = 1
	if hit {
		rep.Visible = 1
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET probed_at = ?, probe_status = 'visible', probe_reason = '前3页搜索命中', updated_at = ?
			WHERE id = ?
		`, nowStr, nowStr, cand.id); uErr != nil {
			return rep, fmt.Errorf("mark probe visible for opp %d: %w", cand.id, uErr)
		}
		slog.Info("delayed search probe visible", "opp_id", cand.id, "item_id", cand.listedItemID, "title", probeTitle)
		return rep, nil
	}

	// Missing from all 3 pages -> blocked!
	rep.Blocked = 1
	blockReason := fmt.Sprintf("上架后延迟精确搜索「%s」前%d页未出现（疑似搜索屏蔽）", truncateRunes(probeTitle, 24), probeMaxPages)

	if _, uErr := store.DB.ExecContext(ctx, `
		UPDATE opportunity_pool
		SET probed_at = ?, probe_status = 'blocked', probe_reason = ?, updated_at = ?
		WHERE id = ?
	`, nowStr, blockReason, nowStr, cand.id); uErr != nil {
		return rep, fmt.Errorf("mark probe blocked for opp %d: %w", cand.id, uErr)
	}

	if cand.categoryRisk == CategoryRiskSafe {
		// Safe category: blacklist ONLY this SKU (never wipe the whole safe category).
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool
			SET status = 'blacklisted', reject_reason = ?, violation_reason = ?, updated_at = ?
			WHERE id = ?
		`, blockReason, blockReason, nowStr, cand.id); uErr != nil {
			return rep, fmt.Errorf("blacklist safe SKU opp %d: %w", cand.id, uErr)
		}
		if logErr := store.LogAudit(ctx, "autopilot", "autolist.sku_blacklist", fmt.Sprintf("opp=%d sku=%s item=%s reason=%s", cand.id, cand.upstreamSKU, cand.listedItemID, blockReason)); logErr != nil {
			slog.Warn("log sku_blacklist audit failed", "opp_id", cand.id, "error", logErr)
		}
		if opts.NotifySvc != nil {
			nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			opts.NotifySvc.Send(nCtx, "account_risk", "自动扩品单品搜索屏蔽告警",
				fmt.Sprintf("低风险品类 `%s` 下的商品 `%s`（`%s`）%s。已仅拉黑该 SKU，未影响同品类其他商品。",
					cand.categoryKey, cand.upstreamSKU, cand.listedItemID, blockReason), false)
			cancel()
		}
		rep.BlacklistedSKU = true
		return rep, nil
	}

	// account / edu / unknown category -> blacklist entire category!
	if bErr := BlacklistCategory(ctx, store, opts.NotifySvc, cand.categoryKey, cand.id, blockReason); bErr != nil {
		return rep, bErr
	}
	rep.BlacklistedCategory = true
	return rep, nil
}

func loadNextProbeCandidate(
	ctx context.Context,
	store *db.Store,
	nowUTC time.Time,
	minAge time.Duration,
	maxAge time.Duration,
) (probeCandidate, bool, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, supplier_id, upstream_sku, category_key, category_risk,
		       COALESCE(listed_item_id, ''), COALESCE(NULLIF(TRIM(listed_title), ''), title),
		       listed_account_id, listed_at
		FROM opportunity_pool
		WHERE status IN ('listed', 'probation')
		  AND listed_at IS NOT NULL AND TRIM(listed_at) != ''
		  AND probed_at IS NULL
		ORDER BY listed_at ASC, id ASC
		LIMIT 50
	`)
	if err != nil {
		return probeCandidate{}, false, fmt.Errorf("query probe candidates: %w", err)
	}
	var list []probeCandidate
	for rows.Next() {
		var c probeCandidate
		if scanErr := rows.Scan(
			&c.id, &c.supplierID, &c.upstreamSKU, &c.categoryKey, &c.categoryRisk,
			&c.listedItemID, &c.listedTitle, &c.accountID, &c.listedAt,
		); scanErr != nil {
			_ = rows.Close()
			return probeCandidate{}, false, fmt.Errorf("scan probe candidate: %w", scanErr)
		}
		list = append(list, c)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return probeCandidate{}, false, fmt.Errorf("iterate probe candidates: %w", rErr)
	}
	_ = rows.Close()

	for _, c := range list {
		if strings.TrimSpace(c.listedTitle) == "" {
			continue
		}
		listedAt, pErr := db.ParseUTCTime(c.listedAt)
		if pErr != nil {
			continue
		}
		age := nowUTC.Sub(listedAt)
		if age >= minAge && age <= maxAge {
			return c, true, nil
		}
	}
	return probeCandidate{}, false, nil
}

func resolveProbeAccount(ctx context.Context, store *db.Store, preferredID sql.NullInt64) (autolistAccount, bool, error) {
	accts, err := loadAutolistAccounts(ctx, store)
	if err != nil {
		return autolistAccount{}, false, err
	}
	if len(accts) == 0 {
		return autolistAccount{}, false, nil
	}
	if preferredID.Valid && preferredID.Int64 > 0 {
		for _, a := range accts {
			if a.id == preferredID.Int64 {
				return a, true, nil
			}
		}
	}
	return accts[0], true, nil
}
