package watchdog

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

const (
	// DefaultOrphanGoneStreakMin requires at least 3 consecutive gone observations before cleanup.
	DefaultOrphanGoneStreakMin = 3
	// DefaultOrphanGoneMinAge requires upstream absence to persist for at least 24 hours before cleanup.
	DefaultOrphanGoneMinAge = 24 * time.Hour
)

// OrphanCleanupOptions configures CleanOrphanSupplierRules.
type OrphanCleanupOptions struct {
	NowFn            func() time.Time
	NotifyInternalFn NotifyFn
}

// OrphanCleanupReport summarizes one orphan supplier rule cleanup pass.
type OrphanCleanupReport struct {
	Archived        int     `json:"archived"`
	Deleted         int     `json:"deleted"`
	SkippedInFlight int     `json:"skipped_in_flight"`
	ArchivedIDs     []int64 `json:"archived_ids,omitempty"`
	DeletedIDs      []int64 `json:"deleted_ids,omitempty"`
}

// RecordUpstreamGone increments upstream_gone_streak and sets upstream_gone_since if absent.
// Call ONLY when upstream explicitly reports 404/delisted/deleted or SKU is absent from a
// complete non-empty catalog response. Temporary OOS and network/API errors must NEVER call this.
func RecordUpstreamGone(ctx context.Context, store *db.Store, productID int64, nowUTC time.Time) {
	if store == nil || store.DB == nil || productID <= 0 {
		return
	}
	nowStr := db.FormatUTCTime(nowUTC)
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE products
		SET upstream_gone_streak = COALESCE(upstream_gone_streak, 0) + 1,
		    upstream_gone_since = CASE
		        WHEN upstream_gone_since IS NULL OR TRIM(upstream_gone_since) = '' THEN ?
		        ELSE upstream_gone_since
		    END,
		    updated_at = ?
		WHERE id = ?
	`, nowStr, nowStr, productID); err != nil {
		slog.Warn("record upstream gone failed", "product_id", productID, "error", err)
	}
}

// ResetUpstreamGone clears upstream_gone_streak and upstream_gone_since when upstream recovers.
func ResetUpstreamGone(ctx context.Context, store *db.Store, productID int64) {
	if store == nil || store.DB == nil || productID <= 0 {
		return
	}
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE products
		SET upstream_gone_streak = 0, upstream_gone_since = NULL
		WHERE id = ? AND (COALESCE(upstream_gone_streak, 0) > 0 OR upstream_gone_since IS NOT NULL)
	`, productID); err != nil {
		slog.Warn("reset upstream gone failed", "product_id", productID, "error", err)
	}
}

// CleanOrphanSupplierRules archives (if historically referenced) or physically deletes
// (if completely unreferenced) active supplier-mode `products` rules that satisfy ALL of:
//   - rules_autoclean_enabled = true
//   - supplier_id IS NOT NULL AND TRIM(upstream_sku) != '' AND LOWER(delivery_mode) = 'supplier'
//   - zero available/locked local inventory cards
//   - zero non-deleted platform_items bindings
//   - upstream_gone_streak >= 3 AND elapsed since upstream_gone_since >= 24h
//   - zero in-flight orders (paid / pending_ship / shipped / refunding with non-delivered fulfillment)
//
// Cleanup emits audit_logs and internal-only notifications (never external WeCom pushes).
func CleanOrphanSupplierRules(ctx context.Context, store *db.Store, opts OrphanCleanupOptions) (*OrphanCleanupReport, error) {
	rep := &OrphanCleanupReport{}
	if store == nil || store.DB == nil {
		return rep, fmt.Errorf("store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return rep, fmt.Errorf("ensure autopilot migrations: %w", err)
	}
	enabled, err := store.IsRulesAutocleanEnabled(ctx, true)
	if err != nil {
		return rep, fmt.Errorf("read rules_autoclean_enabled: %w", err)
	}
	if !enabled {
		return rep, nil
	}

	nowUTC := db.NowUTC()
	if opts.NowFn != nil {
		nowUTC = opts.NowFn().UTC()
	}
	nowStr := db.FormatUTCTime(nowUTC)

	type candidate struct {
		id          int64
		skuCode     string
		name        string
		upstreamSKU string
		goneStreak  int
		goneSince   string
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, sku_code, name, upstream_sku, COALESCE(upstream_gone_streak, 0), upstream_gone_since
		FROM products
		WHERE active = 1
		  AND archived_at IS NULL
		  AND LOWER(delivery_mode) = 'supplier'
		  AND supplier_id IS NOT NULL
		  AND TRIM(upstream_sku) != ''
		  AND COALESCE(upstream_gone_streak, 0) >= ?
		  AND upstream_gone_since IS NOT NULL
		  AND TRIM(upstream_gone_since) != ''
		ORDER BY id ASC
	`, DefaultOrphanGoneStreakMin)
	if err != nil {
		return rep, fmt.Errorf("query orphan rule candidates: %w", err)
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if scanErr := rows.Scan(&c.id, &c.skuCode, &c.name, &c.upstreamSKU, &c.goneStreak, &c.goneSince); scanErr != nil {
			_ = rows.Close()
			return rep, fmt.Errorf("scan orphan rule candidate: %w", scanErr)
		}
		cands = append(cands, c)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return rep, fmt.Errorf("iterate orphan rule candidates: %w", rErr)
	}
	_ = rows.Close()

	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		goneAt, pErr := db.ParseUTCTime(c.goneSince)
		if pErr != nil || nowUTC.Sub(goneAt) < DefaultOrphanGoneMinAge {
			continue
		}

		// Never touch rules holding local available or locked inventory cards.
		var localActive int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM inventory_items
			WHERE product_id = ? AND consumed_at IS NULL AND COALESCE(NULLIF(TRIM(status), ''), 'available') IN ('available', 'locked')
		`, c.id).Scan(&localActive); err != nil {
			return rep, fmt.Errorf("check local cards for product %d: %w", c.id, err)
		}
		if localActive > 0 {
			continue
		}

		// Never touch rules bound to any non-deleted platform item.
		var boundItems int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM platform_items
			WHERE product_id = ? AND LOWER(COALESCE(status, '')) != 'deleted'
		`, c.id).Scan(&boundItems); err != nil {
			return rep, fmt.Errorf("check bound items for product %d: %w", c.id, err)
		}
		if boundItems > 0 {
			continue
		}

		// Never touch rules with in-flight orders (undelivered paid/shipped or refunding).
		var inFlight int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM orders o
			LEFT JOIN fulfillments f ON f.order_id = o.id
			WHERE o.product_id = ?
			  AND (
			      LOWER(COALESCE(o.status, '')) IN ('refunding', '退款中')
			      OR (
			          LOWER(COALESCE(o.status, '')) IN ('paid', 'pending_ship', 'shipped', '待发货', '已付款', '买家已付款', '已发货')
			          AND COALESCE(f.status, '') != 'delivered'
			      )
			  )
		`, c.id).Scan(&inFlight); err != nil {
			return rep, fmt.Errorf("check in-flight orders for product %d: %w", c.id, err)
		}
		if inFlight > 0 {
			rep.SkippedInFlight++
			continue
		}

		hasHistory, hErr := productHasHistoricalRefs(ctx, store, c.id)
		if hErr != nil {
			return rep, hErr
		}

		if hasHistory {
			if err := archiveOrphanRule(ctx, store, c.id, nowStr); err != nil {
				return rep, err
			}
			rep.Archived++
			rep.ArchivedIDs = append(rep.ArchivedIDs, c.id)
			detail := fmt.Sprintf("上游连续缺货/消失 %d 次且超 24h，无在售绑定但存在历史引用，已自动归档规则 #%d (%s / %s)", c.goneStreak, c.id, c.skuCode, c.name)
			if lErr := store.LogAudit(ctx, "watchdog", "rule.autoclean.archive", detail); lErr != nil {
				slog.Warn("log rule.autoclean.archive failed", "product_id", c.id, "error", lErr)
			}
			if opts.NotifyInternalFn != nil {
				_ = opts.NotifyInternalFn(ctx, "rule_autoclean", "孤儿发货规则已自动归档", detail)
			}
			continue
		}

		if err := deleteOrphanRule(ctx, store, c.id); err != nil {
			return rep, err
		}
		rep.Deleted++
		rep.DeletedIDs = append(rep.DeletedIDs, c.id)
		detail := fmt.Sprintf("上游连续缺货/消失 %d 次且超 24h，无绑定且无历史引用，已物理删除规则 #%d (%s / %s) 并清理关联模板引用", c.goneStreak, c.id, c.skuCode, c.name)
		if lErr := store.LogAudit(ctx, "watchdog", "rule.autoclean.delete", detail); lErr != nil {
			slog.Warn("log rule.autoclean.delete failed", "product_id", c.id, "error", lErr)
		}
		if opts.NotifyInternalFn != nil {
			_ = opts.NotifyInternalFn(ctx, "rule_autoclean", "孤儿发货规则已自动删除", detail)
		}
	}
	return rep, nil
}

func productHasHistoricalRefs(ctx context.Context, store *db.Store, productID int64) (bool, error) {
	checks := []string{
		`SELECT COUNT(*) FROM orders WHERE product_id = ?`,
		`SELECT COUNT(*) FROM inventory_items WHERE product_id = ?`,
		`SELECT COUNT(*) FROM redeem_codes WHERE product_id = ?`,
		`SELECT COUNT(*) FROM product_spec_mappings WHERE product_id = ?`,
		`SELECT COUNT(*) FROM platform_items WHERE product_id = ?`,
	}
	for _, q := range checks {
		var cnt int
		if err := store.Reader().QueryRowContext(ctx, q, productID).Scan(&cnt); err != nil {
			return false, fmt.Errorf("check historical refs for product %d: %w", productID, err)
		}
		if cnt > 0 {
			return true, nil
		}
	}
	return false, nil
}

func archiveOrphanRule(ctx context.Context, store *db.Store, productID int64, nowStr string) error {
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin archive rule tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		UPDATE products SET active = 0, archived_at = ?, updated_at = ? WHERE id = ?
	`, nowStr, nowStr, productID); err != nil {
		return fmt.Errorf("archive product %d: %w", productID, err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE opportunity_pool SET product_id = NULL, updated_at = ? WHERE product_id = ?
	`, nowStr, productID); err != nil {
		return fmt.Errorf("unlink opportunity_pool for archived product %d: %w", productID, err)
	}
	return tx.Commit()
}

func deleteOrphanRule(ctx context.Context, store *db.Store, productID int64) error {
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete rule tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE opportunity_pool SET product_id = NULL WHERE product_id = ?`, productID); err != nil {
		return fmt.Errorf("unlink opportunity_pool for deleted product %d: %w", productID, err)
	}
	// Delete unreferenced preset templates generated for this rule so /cards leaves zero dangling presets.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM listings
		WHERE product_id = ?
		  AND is_preset = 1
		  AND LOWER(status) = 'preset'
		  AND NOT EXISTS (SELECT 1 FROM listings c WHERE c.source_listing_id = listings.id)
	`, productID); err != nil {
		return fmt.Errorf("delete orphan presets for product %d: %w", productID, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE listings SET product_id = NULL WHERE product_id = ?`, productID); err != nil {
		return fmt.Errorf("unlink listings for deleted product %d: %w", productID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_alert_states WHERE product_id = ?`, productID); err != nil {
		return fmt.Errorf("delete stock_alert_states for product %d: %w", productID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM products WHERE id = ?`, productID); err != nil {
		return fmt.Errorf("delete product %d: %w", productID, err)
	}
	return tx.Commit()
}
