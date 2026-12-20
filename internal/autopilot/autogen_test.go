package autopilot

import (
	"context"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/watchdog"
)

func TestAutoGenerateRulesAndPresets_CapsIdempotencyAndCleanupCompat(t *testing.T) {
	ctx := context.Background()
	store, _, supID := setupAutolistTestDB(t)
	nowUTC := time.Date(2026, 12, 20, 10, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(nowUTC)
	nSvc := notify.NewService(store)

	insertOpp := func(sku, title, status string, inStock int, compStatus string, score float64) {
		t.Helper()
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url,
				category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				in_stock, compliance_status, score, status, created_at, updated_at
			) VALUES (?, ?, ?, '合规数字权益说明', 'https://remote.example.com/do-not-steal.png',
				'design_card', 'safe', 8.0, 39.9, 24.0, 60.0, ?, ?, ?, ?, ?, ?)
		`, supID, sku, title, inStock, compStatus, score, status, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert opp %s: %v", sku, err)
		}
	}
	insertOpp("ag-1", "Figma 模板授权码一号", StatusCandidate, 1, "pass", 95)
	insertOpp("ag-2", "Canva 设计兑换码二号", StatusCandidate, 1, "pass", 90)
	insertOpp("ag-3", "Adobe 预设激活码三号", StatusCandidate, 1, "pass", 85)
	insertOpp("ag-rej", "不可售商品", StatusRejected, 0, "pass", 20)
	insertOpp("ag-blk", "合规拦截商品", StatusCandidate, 1, "block", 99)

	// 1. Default rules_autogen_enabled=false -> creates nothing!
	repOff, err := AutoGenerateRulesAndPresets(ctx, store, AutogenOptions{NowFn: func() time.Time { return nowUTC }, NotifySvc: nSvc})
	if err != nil || repOff.RulesCreated != 0 || repOff.PresetsCreated != 0 {
		t.Fatalf("expected default disabled no-op, got %+v err=%v", repOff, err)
	}

	// 2. Enable with batch_cap=2 -> creates exactly 2 rules & 2 presets with empty image_paths!
	_ = store.SetSetting(ctx, "rules_autogen_enabled", "true")
	_ = store.SetSetting(ctx, "rules_autogen_batch_cap", "2")
	_ = store.SetSetting(ctx, "rules_autogen_total_cap", "200")
	rep1, err := AutoGenerateRulesAndPresets(ctx, store, AutogenOptions{NowFn: func() time.Time { return nowUTC }, NotifySvc: nSvc})
	if err != nil {
		t.Fatalf("AutoGenerateRulesAndPresets #1: %v", err)
	}
	if rep1.RulesCreated != 2 || rep1.PresetsCreated != 2 || !rep1.CapReached {
		t.Fatalf("expected batch cap 2 rules + 2 presets, got %+v", rep1)
	}

	// Verify presets have is_preset=1, status='preset', and empty image_paths='[]' (zero stolen images).
	var badImgCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM listings WHERE is_preset = 1 AND image_paths != '[]'`).Scan(&badImgCnt)
	if badImgCnt != 0 {
		t.Fatalf("expected empty image_paths on auto-generated presets, got %d non-empty", badImgCnt)
	}

	// Verify internal-only notification log recorded with channel='in_app'.
	var inAppCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_logs WHERE channel = 'in_app' AND event = 'rules_autogen'`).Scan(&inAppCnt)
	if inAppCnt != 1 {
		t.Fatalf("expected 1 in_app notification_logs row for rules_autogen, got %d", inAppCnt)
	}

	// 3. Simulate user editing preset title on ag-1; re-run MUST NOT overwrite user edit!
	var ag1ProdID int64
	_ = store.DB.QueryRowContext(ctx, `SELECT product_id FROM opportunity_pool WHERE upstream_sku = 'ag-1'`).Scan(&ag1ProdID)
	_, _ = store.DB.ExecContext(ctx, `UPDATE listings SET title = 'USER_EDITED_TITLE' WHERE product_id = ? AND is_preset = 1`, ag1ProdID)

	// Re-run with total_cap=2 -> ag-3 blocked by total_cap, ag-1 & ag-2 reused without overwriting preset!
	_ = store.SetSetting(ctx, "rules_autogen_total_cap", "2")
	rep2, err := AutoGenerateRulesAndPresets(ctx, store, AutogenOptions{NowFn: func() time.Time { return nowUTC }, NotifySvc: nSvc})
	if err != nil {
		t.Fatalf("AutoGenerateRulesAndPresets #2: %v", err)
	}
	if rep2.RulesCreated != 0 || rep2.PresetsCreated != 0 || !rep2.CapReached {
		t.Fatalf("expected total_cap=2 reuse with 0 new, got %+v", rep2)
	}
	var keptTitle string
	_ = store.DB.QueryRowContext(ctx, `SELECT title FROM listings WHERE product_id = ? AND is_preset = 1`, ag1ProdID).Scan(&keptTitle)
	if keptTitle != "USER_EDITED_TITLE" {
		t.Fatalf("expected user-edited preset title preserved, got %q", keptTitle)
	}

	// 4. Requirement 1 compatibility: fresh unbound auto-rule still present in catalog MUST NOT be cleaned!
	syncCatalogGoneState(ctx, store, supID, []types.UpstreamProduct{
		{SKU: "ag-1", InStock: ptrBool(true)},
		{SKU: "ag-2", InStock: ptrBool(true)},
	}, nowUTC)
	cRep, cErr := watchdog.CleanOrphanSupplierRules(ctx, store, watchdog.OrphanCleanupOptions{
		NowFn: func() time.Time { return nowUTC.Add(48 * time.Hour) },
	})
	if cErr != nil || cRep.Archived != 0 || cRep.Deleted != 0 {
		t.Fatalf("fresh auto-generated rules still in catalog must not be cleaned, got %+v err=%v", cRep, cErr)
	}
}
