package autopilot

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestAutoCreateProductRule_IdempotentFailureAndFulfillmentMatch(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	daytimeUTC := time.Date(2026, 12, 19, 10, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(daytimeUTC)

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_min_profit_cny", "7.5")
	_ = store.SetSetting(ctx, "autolist_daily_cap", "5")

	// Seed an existing supplier-bound product rule so auto-create clones delivery_template convention.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at
		) VALUES ('EXIST-SUP-1', 'Existing Template', 'supplier', '发货凭证：{{content}}', ?, 'existing-sku', 1, ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("seed existing supplier rule: %v", err)
	}

	// 1. Candidate with NO product_id -> auto-creates rule before publish, binds platform_items & opportunity_pool.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, supplier_params_json, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'edu-new-1', '{"region":"us"}', 'Notion 教育权益月卡', '正规权益说明', 'https://img.example.com/n.png',
			'notion_edu', 'edu', 10.0, 39.9, 20.0, 50.1, 'pass', 95, 'candidate', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("insert edu-new-1: %v", err)
	}

	staticDir := t.TempDir()
	pubCalls := 0
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC },
		JitterFn:       func(time.Duration) time.Duration { return 0 },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 0), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(_ context.Context, _ string, _ xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalls++
			return &xianyu.PublishResult{Success: true, ItemID: "auto-item-rule-1"}
		},
	})
	if err != nil || rep.Published != 1 || pubCalls != 1 {
		t.Fatalf("expected 1 publish with auto-created rule, got rep=%+v err=%v calls=%d", rep, err, pubCalls)
	}

	var oppPID, itemPID int64
	if err := store.DB.QueryRowContext(ctx, `SELECT product_id FROM opportunity_pool WHERE upstream_sku = 'edu-new-1'`).Scan(&oppPID); err != nil || oppPID <= 0 {
		t.Fatalf("expected opportunity_pool.product_id backfilled, got %d err=%v", oppPID, err)
	}
	if err := store.DB.QueryRowContext(ctx, `SELECT product_id FROM platform_items WHERE item_id = 'auto-item-rule-1'`).Scan(&itemPID); err != nil || itemPID != oppPID {
		t.Fatalf("expected platform_items.product_id=%d, got %d err=%v", oppPID, itemPID, err)
	}

	// Verify exact field parity with template & Phase A guardrails.
	var (
		skuCode, dMode, dTmpl, paramsJSON, warranty string
		marginGuard, autoDown, active               int
		minProfit, maxCost                          float64
		rowSupID                                    int64
		upSKU                                       string
	)
	if err := store.DB.QueryRowContext(ctx, `
		SELECT sku_code, delivery_mode, delivery_template, supplier_id, upstream_sku, supplier_params_json,
		       margin_guard, min_profit_cny, max_cost_cny, warranty_type, auto_downshelf_on_oos, active
		FROM products WHERE id = ?
	`, oppPID).Scan(&skuCode, &dMode, &dTmpl, &rowSupID, &upSKU, &paramsJSON, &marginGuard, &minProfit, &maxCost, &warranty, &autoDown, &active); err != nil {
		t.Fatalf("inspect auto-created product: %v", err)
	}
	if skuCode != BuildAutoSKUCode(supID, "edu-new-1") {
		t.Fatalf("unexpected sku_code: %s", skuCode)
	}
	if dMode != "supplier" || dTmpl != "发货凭证：{{content}}" {
		t.Fatalf("expected cloned supplier template, got mode=%q tmpl=%q", dMode, dTmpl)
	}
	if rowSupID != supID || upSKU != "edu-new-1" || paramsJSON != `{"region":"us"}` {
		t.Fatalf("unexpected supplier binding: sup=%d sku=%s params=%s", rowSupID, upSKU, paramsJSON)
	}
	if marginGuard != 1 || math.Abs(minProfit-7.5) > 1e-6 || math.Abs(maxCost-12.5) > 1e-6 {
		t.Fatalf("unexpected guards: marginGuard=%d minProfit=%v maxCost=%v", marginGuard, minProfit, maxCost)
	}
	if warranty != "first_login" || autoDown != 1 || active != 1 {
		t.Fatalf("unexpected warranty/oos/active: warranty=%s down=%d active=%d", warranty, autoDown, active)
	}

	// Verify fulfillment order-matching resolves the newly listed item to the auto-created product rule.
	matchedPID := xianyu.MatchProductIDForOrder(ctx, store, accID, "auto-item-rule-1", "", "Notion 教育权益月卡")
	if matchedPID == nil || *matchedPID != oppPID {
		t.Fatalf("expected MatchProductIDForOrder to resolve %d, got %v", oppPID, matchedPID)
	}

	// Verify idempotency: calling EnsureProductRuleForOpportunity again reuses same product_id.
	var oppRow opportunityRow
	oppRow.id = 1
	oppRow.supplierID = supID
	oppRow.upstreamSKU = "edu-new-1"
	oppRow.costCNY = 10
	oppRow.suggestedPriceCNY = 39.9
	oppRow.categoryRisk = CategoryRiskEdu
	resAgain, rErr := EnsureProductRuleForOpportunity(ctx, store, oppRow, 7.5, daytimeUTC)
	if rErr != nil || resAgain.ProductID != oppPID || resAgain.CreatedNew {
		t.Fatalf("expected idempotent reuse of product %d, got %+v err=%v", oppPID, resAgain, rErr)
	}

	// 2. Rule creation failure (disabled supplier) -> MUST NOT call PublishFn!
	badSupRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('DisabledSup', 'generic_http', 'https://example.com', '', '{}', 0, ?, ?)
	`, nowStr, nowStr)
	badSupID, _ := badSupRes.LastInsertId()
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'fail-rule-sku', 'Adobe 摄影预设包', '预设素材', 'https://img.example.com/a.png',
			'adobe_preset', 'safe', 5.0, 29.9, 18.0, 60.0, 'pass', 99, 'candidate', ?, ?)
	`, badSupID, nowStr, nowStr); err != nil {
		t.Fatalf("insert fail-rule-sku: %v", err)
	}

	// 3. Publish failure on valid supplier -> auto-created rule MUST be set active=0 (no active orphan)!
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'pub-fail-sku', 'Canva 设计模板卡密', '正版兑换码', 'https://img.example.com/c.png',
			'canva_card', 'safe', 6.0, 29.9, 18.0, 60.0, 'pass', 90, 'candidate', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("insert pub-fail-sku: %v", err)
	}

	failPubCalls := 0
	repFail, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC.Add(2 * time.Hour) },
		JitterFn:       func(time.Duration) time.Duration { return 0 },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 2), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(_ context.Context, _ string, input xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
			failPubCalls++
			if input.Title == "" {
				t.Fatalf("unexpected empty title")
			}
			return &xianyu.PublishResult{Success: false, Message: "网络超时"}
		},
	})
	if err != nil || failPubCalls != 1 || repFail.Published != 0 {
		t.Fatalf("expected fail-rule-sku blocked before publish and pub-fail-sku called once, got rep=%+v err=%v calls=%d", repFail, err, failPubCalls)
	}
	var orphanActive int
	orphanSKU := BuildAutoSKUCode(supID, "pub-fail-sku")
	if err := store.DB.QueryRowContext(ctx, `SELECT active FROM products WHERE sku_code = ?`, orphanSKU).Scan(&orphanActive); err != nil {
		t.Fatalf("query orphan rule %s: %v", orphanSKU, err)
	}
	if orphanActive != 0 {
		t.Fatalf("expected failed publish rule deactivated (active=0), got active=%d", orphanActive)
	}
}

func TestRunDelayedSearchProbe_WindowTieredBlacklistAndErrorRetry(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	nowUTC := time.Date(2026, 12, 19, 15, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(nowUTC)

	insertListed := func(sku, itemID, title, catKey, catRisk, status string, listedAt time.Time) int64 {
		t.Helper()
		res, err := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, listed_title, listed_item_id, listed_account_id,
				category_key, category_risk, status, listed_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, supID, sku, title, title, itemID, accID, catKey, catRisk, status, db.FormatUTCTime(listedAt), nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert listed %s: %v", sku, err)
		}
		id, _ := res.LastInsertId()
		return id
	}

	// Out-of-window items (too fresh: 20m, too old: 30h) must NOT be probed.
	insertListed("fresh", "item-fresh", "Fresh Item", "fresh_cat", CategoryRiskAccount, StatusProbation, nowUTC.Add(-20*time.Minute))
	insertListed("stale", "item-stale", "Stale Item", "stale_cat", CategoryRiskAccount, StatusListed, nowUTC.Add(-30*time.Hour))
	repNone, err := RunDelayedSearchProbe(ctx, store, DelayedProbeOptions{
		NowFn: func() time.Time { return nowUTC },
		SearchPageFn: func(context.Context, int64, string, string, int) ([]xianyu.MarketItem, error) {
			t.Fatalf("search must not be called for out-of-window items")
			return nil, nil
		},
	})
	if err != nil || repNone.SkippedReason != "no_due_probe" {
		t.Fatalf("expected no_due_probe, got rep=%+v err=%v", repNone, err)
	}

	// 1. Visible on page 2 -> marks probe_status='visible'.
	visID := insertListed("vis", "item-vis", "Visible Design Card", "vis_cat", CategoryRiskSafe, StatusListed, nowUTC.Add(-60*time.Minute))
	repVis, err := RunDelayedSearchProbe(ctx, store, DelayedProbeOptions{
		NowFn: func() time.Time { return nowUTC },
		SearchPageFn: func(_ context.Context, _ int64, _ string, _ string, page int) ([]xianyu.MarketItem, error) {
			if page == 2 {
				return []xianyu.MarketItem{{ItemID: "item-vis", Title: "Visible Design Card"}}, nil
			}
			return []xianyu.MarketItem{{ItemID: "other", Title: "Other"}}, nil
		},
	})
	if err != nil || repVis.Probed != 1 || repVis.Visible != 1 {
		t.Fatalf("expected visible probe on page 2, got rep=%+v err=%v", repVis, err)
	}
	var visProbeStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT probe_status FROM opportunity_pool WHERE id = ?`, visID).Scan(&visProbeStatus)
	if visProbeStatus != "visible" {
		t.Fatalf("expected probe_status=visible, got %q", visProbeStatus)
	}

	// 2. Network/search error -> NEVER treated as blocked; probed_at stays NULL for retry.
	safeID := insertListed("safe-sku", "item-safe", "Safe Card A", "safe_cat", CategoryRiskSafe, StatusListed, nowUTC.Add(-55*time.Minute))
	// Sibling safe candidate must remain untouched when safe-sku gets SKU-blacklisted.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (supplier_id, upstream_sku, title, category_key, category_risk, status, created_at, updated_at)
		VALUES (?, 'safe-sibling', 'Safe Card B', 'safe_cat', 'safe', 'candidate', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("insert safe sibling: %v", err)
	}

	repErr, err := RunDelayedSearchProbe(ctx, store, DelayedProbeOptions{
		NowFn: func() time.Time { return nowUTC },
		SearchPageFn: func(context.Context, int64, string, string, int) ([]xianyu.MarketItem, error) {
			return nil, errors.New("temporary timeout")
		},
	})
	if err != nil || repErr.SkippedReason != "probe_error" || repErr.Blocked != 0 {
		t.Fatalf("expected probe_error without blocking, got rep=%+v err=%v", repErr, err)
	}
	var probedNull bool
	_ = store.DB.QueryRowContext(ctx, `SELECT probed_at IS NULL FROM opportunity_pool WHERE id = ?`, safeID).Scan(&probedNull)
	if !probedNull {
		t.Fatalf("expected probed_at to remain NULL after search error")
	}

	// 3. Blocked (0 matches across pages 1..3) on SAFE category -> blacklist ONLY that SKU, NOT category_blacklist!
	repSafeBL, err := RunDelayedSearchProbe(ctx, store, DelayedProbeOptions{
		NowFn: func() time.Time { return nowUTC },
		SearchPageFn: func(context.Context, int64, string, string, int) ([]xianyu.MarketItem, error) {
			return []xianyu.MarketItem{{ItemID: "other", Title: "Unrelated"}}, nil
		},
	})
	if err != nil || repSafeBL.Blocked != 1 || !repSafeBL.BlacklistedSKU || repSafeBL.BlacklistedCategory {
		t.Fatalf("expected SKU-only blacklist for safe category, got rep=%+v err=%v", repSafeBL, err)
	}
	var safeCatBLCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM category_blacklist WHERE category_key = 'safe_cat'`).Scan(&safeCatBLCnt)
	var siblingStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE upstream_sku = 'safe-sibling'`).Scan(&siblingStatus)
	if safeCatBLCnt != 0 || siblingStatus != StatusCandidate {
		t.Fatalf("safe category must not be wiped: catBL=%d sibling=%s", safeCatBLCnt, siblingStatus)
	}

	// 4. Blocked on ACCOUNT/EDU/UNKNOWN category -> blacklist ENTIRE category!
	insertListed("acct-probe", "item-acct", "Edu Access", "edu_probe_cat", CategoryRiskEdu, StatusProbation, nowUTC.Add(-50*time.Minute))
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (supplier_id, upstream_sku, title, category_key, category_risk, status, created_at, updated_at)
		VALUES (?, 'acct-sibling', 'Edu Sibling', 'edu_probe_cat', 'edu', 'candidate', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("insert edu sibling: %v", err)
	}
	// Rate limit check: RGV587 open circuit skips probing without marking blocked.
	rg := xianyu.NewRiskGuard(time.Second, nil)
	rg.OpenCircuit(accID)
	repRG, err := RunDelayedSearchProbe(ctx, store, DelayedProbeOptions{
		NowFn:     func() time.Time { return nowUTC },
		RiskGuard: rg,
	})
	if err != nil || repRG.SkippedReason != "risk_circuit_open" {
		t.Fatalf("expected risk_circuit_open skip, got rep=%+v err=%v", repRG, err)
	}

	// Healthy guard -> probes edu_probe_cat, misses 3 pages -> whole category blacklisted!
	repCatBL, err := RunDelayedSearchProbe(ctx, store, DelayedProbeOptions{
		NowFn: func() time.Time { return nowUTC },
		SearchPageFn: func(context.Context, int64, string, string, int) ([]xianyu.MarketItem, error) {
			return nil, nil
		},
	})
	if err != nil || repCatBL.Blocked != 1 || !repCatBL.BlacklistedCategory {
		t.Fatalf("expected whole-category blacklist for edu category, got rep=%+v err=%v", repCatBL, err)
	}
	var eduCatBLCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM category_blacklist WHERE category_key = 'edu_probe_cat'`).Scan(&eduCatBLCnt)
	var eduSibStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE upstream_sku = 'acct-sibling'`).Scan(&eduSibStatus)
	if eduCatBLCnt != 1 || eduSibStatus != StatusBlacklisted {
		t.Fatalf("expected edu_probe_cat and sibling blacklisted, got catBL=%d sibling=%s", eduCatBLCnt, eduSibStatus)
	}
}
