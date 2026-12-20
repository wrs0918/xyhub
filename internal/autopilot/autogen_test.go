package autopilot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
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
	rep1, err := AutoGenerateRulesAndPresets(ctx, store, AutogenOptions{NowFn: func() time.Time { return nowUTC }, NotifySvc: nSvc, GenerateCopyFn: fakeChineseCopy})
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

func TestCatalogGoneState_OOSResetsAndMissingIncrements(t *testing.T) {
	ctx := context.Background()
	store, _, supID := setupAutolistTestDB(t)
	nowUTC := time.Date(2026, 12, 20, 12, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(nowUTC)

	resOOS, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, active, upstream_gone_streak, upstream_gone_since, created_at, updated_at)
		VALUES ('CAT-OOS', 'OOS Still Listed', 'supplier', ?, 'sku-oos', 1, 2, ?, ?, ?)
	`, supID, nowStr, nowStr, nowStr)
	oosID, _ := resOOS.LastInsertId()
	resMiss, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('CAT-MISS', 'Removed From Catalog', 'supplier', ?, 'sku-miss', 1, ?, ?)
	`, supID, nowStr, nowStr)
	missID, _ := resMiss.LastInsertId()

	syncCatalogGoneState(ctx, store, supID, []types.UpstreamProduct{
		{SKU: "sku-oos", InStock: ptrBool(false), Stock: ptrInt(0)},
		{SKU: "sku-other", InStock: ptrBool(true), Stock: ptrInt(5)},
	}, nowUTC)

	var oosStreak, missStreak int
	var oosSince *string
	_ = store.DB.QueryRowContext(ctx, `SELECT upstream_gone_streak, upstream_gone_since FROM products WHERE id = ?`, oosID).Scan(&oosStreak, &oosSince)
	_ = store.DB.QueryRowContext(ctx, `SELECT upstream_gone_streak FROM products WHERE id = ?`, missID).Scan(&missStreak)
	if oosStreak != 0 || oosSince != nil {
		t.Fatalf("expected catalog OOS SKU to reset streak/since to 0/NULL, got streak=%d since=%v", oosStreak, oosSince)
	}
	if missStreak != 1 {
		t.Fatalf("expected catalog-missing SKU to increment streak=1, got %d", missStreak)
	}
}

func TestRunAutolistTick_CreatesPresetIdempotentlyAndFailureDoesNotRollback(t *testing.T) {
	ctx := context.Background()
	store, _, supID := setupAutolistTestDB(t)
	daytimeUTC := time.Date(2026, 12, 20, 14, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(daytimeUTC)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_daily_cap", "5")

	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'pub-preset-1', 'Figma 设计模板年卡', '正版模板兑换说明', 'https://img.example.com/p1.png',
			'figma_card', 'safe', 8.0, 39.9, 24.0, 60.0, 1, 'pass', 95, 'candidate', ?, ?)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert opp 1: %v", err)
	}

	staticDir := t.TempDir()
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC },
		JitterFn:       func(time.Duration) time.Duration { return 0 },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 0), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			return &xianyu.PublishResult{Success: true, ItemID: "preset-item-1"}
		},
	})
	if err != nil || rep.Published != 1 {
		t.Fatalf("expected 1 published, got rep=%+v err=%v", rep, err)
	}

	var prodID int64
	_ = store.DB.QueryRowContext(ctx, `SELECT product_id FROM platform_items WHERE item_id = 'preset-item-1'`).Scan(&prodID)
	if prodID <= 0 {
		t.Fatalf("expected bound product_id > 0")
	}

	// Verify 1 preset template created referencing local autolist image path.
	var presetCnt int
	var presetID int64
	var presetStatus, presetImg string
	var presetFlag int
	if err := store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(MIN(id), 0) FROM listings WHERE product_id = ? AND is_preset = 1
	`, prodID).Scan(&presetCnt, &presetID); err != nil || presetCnt != 1 {
		t.Fatalf("expected 1 preset template for product %d, got cnt=%d err=%v", prodID, presetCnt, err)
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT status, is_preset, image_paths FROM listings WHERE id = ?`, presetID).Scan(&presetStatus, &presetFlag, &presetImg)
	if presetStatus != "preset" || presetFlag != 1 || !strings.Contains(presetImg, "/uploads/autolist/") {
		t.Fatalf("unexpected preset row: status=%s is_preset=%d imgs=%s", presetStatus, presetFlag, presetImg)
	}

	// Simulate user edit; calling EnsurePresetTemplateForProduct again MUST be idempotent and keep user edit.
	_, _ = store.DB.ExecContext(ctx, `UPDATE listings SET title = 'MANUAL_PRESET_TITLE' WHERE id = ?`, presetID)
	reusedID, created, pErr := EnsurePresetTemplateForProduct(ctx, store, PresetTemplateInput{
		ProductID: prodID, Title: "New Title", Description: "New Desc", PriceCNY: 39.9, UseExactCopy: true, NowUTC: daytimeUTC,
	})
	if pErr != nil || created || reusedID != presetID {
		t.Fatalf("expected idempotent preset reuse %d, got id=%d created=%v err=%v", presetID, reusedID, created, pErr)
	}
	var kept string
	_ = store.DB.QueryRowContext(ctx, `SELECT title FROM listings WHERE id = ?`, presetID).Scan(&kept)
	if kept != "MANUAL_PRESET_TITLE" {
		t.Fatalf("expected user-edited preset title kept, got %q", kept)
	}

	// 2. Preset creation failure MUST log audit_logs and NOT rollback published listing!
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'pub-preset-fail', 'Canva 设计模板季卡', '正版兑换说明', 'https://img.example.com/p2.png',
			'canva_card', 'safe', 6.0, 29.9, 18.0, 60.0, 1, 'pass', 90, 'candidate', ?, ?)
	`, supID, nowStr, nowStr)

	rep2, err2 := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC.Add(2 * time.Hour) },
		JitterFn:       func(time.Duration) time.Duration { return 0 },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 1), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			return &xianyu.PublishResult{Success: true, ItemID: "preset-item-2"}
		},
		EnsurePresetFn: func(context.Context, *db.Store, PresetTemplateInput) (int64, bool, error) {
			return 0, false, errors.New("simulated preset failure")
		},
	})
	if err2 != nil || rep2.Published != 1 {
		t.Fatalf("preset failure must not rollback publish, got rep=%+v err=%v", rep2, err2)
	}
	var itemStatus string
	var failAuditCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'preset-item-2'`).Scan(&itemStatus)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'autolist.preset_failed'`).Scan(&failAuditCnt)
	if itemStatus != "online" || failAuditCnt != 1 {
		t.Fatalf("expected item online and preset_failed audited, got status=%s auditCnt=%d", itemStatus, failAuditCnt)
	}
}
