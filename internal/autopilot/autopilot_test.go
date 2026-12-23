package autopilot

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func makeTestPNG(t *testing.T, pattern int) []byte {
	t.Helper()
	const w, h = 64, 64
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var v uint8
			switch pattern {
			case 0:
				// Left-to-right gradient
				v = uint8(x * 4)
			case 1:
				// Top-to-bottom inverted gradient (high Hamming distance from pattern 0)
				v = uint8((h - 1 - y) * 4)
			case 2:
				// Checkerboard
				if ((x/8)+(y/8))%2 == 0 {
					v = 240
				} else {
					v = 15
				}
			default:
				v = uint8((x + y) * 2)
			}
			img.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

type fakeMarket struct {
	peers []xianyu.MarketItem
	ref   xianyu.PriceReferenceResult
	err   error
}

func (f fakeMarket) Search(context.Context, string) ([]xianyu.MarketItem, xianyu.PriceReferenceResult, error) {
	return f.peers, f.ref, f.err
}

func ptrFloat(v float64) *float64 { return &v }
func ptrInt(v int) *int           { return &v }
func ptrBool(v bool) *bool        { return &v }

func TestScoreCandidate_GatesAndBreakdown(t *testing.T) {
	cfg := db.DefaultAutolistConfig()
	stock := 10

	// 1. Happy path: safe digital voucher with strong net profit, margin, peer demand, pass compliance.
	out := ScoreCandidate(ScorecardInput{
		Config:             cfg,
		SupplierID:         1,
		UpstreamSKU:        "cdk-figma-1y",
		Title:              "Figma 设计模板兑换码",
		Description:        "正版授权码，站内交付使用教程",
		Category:           "design_template",
		DeliveryType:       "redeem_code",
		CostCNY:            10.0,
		Stock:              &stock,
		InStock:            true,
		PeerCount:          8,
		PeerMedianPriceCNY: 39.9,
		PeerSuggestedCNY:   39.9,
		PeerWantSum:        25,
	})
	if !out.Eligible || out.Status != StatusCandidate {
		t.Fatalf("expected eligible candidate, got eligible=%v status=%s reason=%s", out.Eligible, out.Status, out.RejectReason)
	}
	if out.CategoryRisk != CategoryRiskSafe || out.RequiresProbation {
		t.Fatalf("expected safe/no-probation, got risk=%s prob=%v", out.CategoryRisk, out.RequiresProbation)
	}
	sumParts := out.Breakdown.ProfitScore + out.Breakdown.DemandScore + out.Breakdown.ComplianceScore + out.Breakdown.RiskScore
	if math.Abs(sumParts-out.Score) > 0.05 {
		t.Fatalf("score breakdown sum %.2f != total %.2f", sumParts, out.Score)
	}
	if out.RefundRiskCNY <= 0 {
		t.Fatalf("expected conservative prior refund risk > 0 even with 0 history")
	}

	// 2. Refund history discount knocks an otherwise borderline SKU below min profit.
	borderline := ScoreCandidate(ScorecardInput{
		Config:             cfg,
		SupplierID:         1,
		UpstreamSKU:        "border-1",
		Title:              "Figma 授权码",
		Description:        "兑换码",
		DeliveryType:       "redeem",
		CostCNY:            20.0,
		Stock:              &stock,
		InStock:            true,
		PeerCount:          5,
		PeerMedianPriceCNY: 34.9,
		PeerSuggestedCNY:   34.9,
		PeerWantSum:        10,
		RefundStats:        RefundStats{SKUOrders: 10, SKURefunds: 5},
	})
	if borderline.Eligible || borderline.Status != StatusRejected {
		t.Fatalf("expected high-refund SKU to be rejected, got eligible=%v status=%s profit=%.2f", borderline.Eligible, borderline.Status, borderline.EstNetProfitCNY)
	}
	if borderline.Breakdown.RefundRateSource != "sku_history" {
		t.Fatalf("expected sku_history refund source, got %s", borderline.Breakdown.RefundRateSource)
	}

	// 3. Compliance block (redline / traffic diversion).
	blocked := ScoreCandidate(ScorecardInput{
		Config:             cfg,
		SupplierID:         1,
		UpstreamSKU:        "bad-1",
		Title:              "加V发你破解激活码",
		Description:        "微信联系",
		CostCNY:            5,
		Stock:              &stock,
		InStock:            true,
		PeerCount:          5,
		PeerMedianPriceCNY: 29.9,
		PeerWantSum:        5,
	})
	if blocked.Eligible || blocked.Breakdown.HardGateFailed != "compliance_block" {
		t.Fatalf("expected compliance_block, got %+v", blocked)
	}

	// 4. Category blacklist & SKU blacklist.
	catBL := ScoreCandidate(ScorecardInput{
		Config:              cfg,
		Title:               "Notion 教育版",
		Category:            "notion_edu",
		CostCNY:             5,
		Stock:               &stock,
		InStock:             true,
		PeerCount:           5,
		PeerSuggestedCNY:    29.9,
		PeerWantSum:         5,
		CategoryBlacklisted: true,
	})
	if catBL.Status != StatusBlacklisted || catBL.Eligible {
		t.Fatalf("expected blacklisted status, got %+v", catBL)
	}
	if catBL.CategoryRisk != CategoryRiskEdu || !catBL.RequiresProbation {
		t.Fatalf("expected edu risk requiring probation, got risk=%s prob=%v", catBL.CategoryRisk, catBL.RequiresProbation)
	}

	// 5. Account risk classification requires probation.
	acct := ScoreCandidate(ScorecardInput{
		Config:           cfg,
		Title:            "Gmail 老号成品号",
		CostCNY:          5,
		Stock:            &stock,
		InStock:          true,
		PeerCount:        4,
		PeerSuggestedCNY: 29.9,
		PeerWantSum:      3,
	})
	if acct.CategoryRisk != CategoryRiskAccount || !acct.RequiresProbation {
		t.Fatalf("expected account risk requiring probation, got risk=%s prob=%v", acct.CategoryRisk, acct.RequiresProbation)
	}

	// 6. Out of stock & no peer signal.
	oos := ScoreCandidate(ScorecardInput{
		Config:           cfg,
		Title:            "Design Card",
		CostCNY:          5,
		Stock:            ptrInt(0),
		InStock:          false,
		PeerCount:        5,
		PeerSuggestedCNY: 29.9,
		PeerWantSum:      5,
	})
	if oos.Eligible || oos.Breakdown.HardGateFailed != "out_of_stock" {
		t.Fatalf("expected out_of_stock rejection, got %+v", oos)
	}

	noPeer := ScoreCandidate(ScorecardInput{
		Config:           cfg,
		Title:            "Design Card",
		CostCNY:          5,
		Stock:            &stock,
		InStock:          true,
		PeerCount:        0,
		PeerSuggestedCNY: 0,
	})
	if noPeer.Eligible || noPeer.Breakdown.HardGateFailed != "no_peer_signal" {
		t.Fatalf("expected no_peer_signal rejection, got %+v", noPeer)
	}
}

func TestDedup_TitleAndImageDHash(t *testing.T) {
	simSame := TitleSimilarity("【自动秒发】Figma 专业版模板兑换码", "Figma 专业版模板兑换码")
	if simSame < 0.99 {
		t.Fatalf("expected near-identical title similarity, got %v", simSame)
	}
	simDiff := TitleSimilarity("Figma 专业版设计模板素材", "Adobe Lightroom 摄影预设包")
	if simDiff >= DefaultMaxTitleSimilarity {
		t.Fatalf("expected distinct titles below threshold, got %v", simDiff)
	}

	imgA := makeTestPNG(t, 0)
	imgB := makeTestPNG(t, 1)
	hashA, err := ComputeDHashBytes(imgA)
	if err != nil {
		t.Fatalf("dHash A: %v", err)
	}
	hashB, err := ComputeDHashBytes(imgB)
	if err != nil {
		t.Fatalf("dHash B: %v", err)
	}
	if d := HammingDistance64(hashA, hashA); d != 0 {
		t.Fatalf("expected distance 0 for identical image, got %d", d)
	}
	if d := HammingDistance64(hashA, hashB); d < DefaultMinImageHammingDist {
		t.Fatalf("expected distinct images distance >= %d, got %d", DefaultMinImageHammingDist, d)
	}

	dupTitle := CheckListingDedup("Figma 模板兑换码", []uint64{hashA}, []string{"【现货直发】Figma 模板兑换码"}, nil, 0.72, 6)
	if dupTitle.Passed {
		t.Fatalf("expected duplicate title to be blocked")
	}
	dupImg := CheckListingDedup("完全不同的预设包名称", []uint64{hashA}, []string{"其他商品名称"}, []uint64{hashA}, 0.72, 6)
	if dupImg.Passed {
		t.Fatalf("expected duplicate image hash to be blocked")
	}
	ok := CheckListingDedup("完全不同的预设包名称", []uint64{hashB}, []string{"其他商品名称"}, []uint64{hashA}, 0.72, 6)
	if !ok.Passed {
		t.Fatalf("expected distinct title+image to pass, got %+v", ok)
	}
}

func setupAutolistTestDB(t *testing.T) (*db.Store, int64, int64) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, keepalive_status, created_at, updated_at)
		VALUES ('acc-auto', 'AutoShop', 'unb=1; _m_h5_tk=tok_1', 'personal', 1, 'ok', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	sRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('TestSup', 'generic_http', 'https://example.com', 'key', '{}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := sRes.LastInsertId()
	return store, accID, supID
}

func TestDiscoverOpportunities_AndProbationPromotion(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed a blacklisted category and a probation item with a proven sale.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO category_blacklist (category_key, reason, created_at) VALUES ('banned_cat', 'violation', ?)
	`, nowStr); err != nil {
		t.Fatalf("seed blacklist: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (supplier_id, upstream_sku, title, category_key, category_risk, status, listed_item_id, created_at, updated_at)
		VALUES (?, 'sku-prob', 'Graduated Item', 'cat_grad', 'account', 'probation', 'item-grad-1', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("seed probation opp: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, item_id, amount, status, created_at, updated_at)
		VALUES (?, 'ord-grad-1', 'item-grad-1', 39.9, 'completed', ?, ?)
	`, accID, nowStr, nowStr); err != nil {
		t.Fatalf("seed order: %v", err)
	}

	market := fakeMarket{
		peers: []xianyu.MarketItem{
			{ItemID: "p1", Title: "Peer 1", Price: 39.9, WantCount: 8},
			{ItemID: "p2", Title: "Peer 2", Price: 42.0, WantCount: 12},
		},
		ref: xianyu.PriceReferenceResult{MedianPriceCNY: ptrFloat(40.95), SuggestedPriceCNY: ptrFloat(39.9)},
	}
	report, err := DiscoverOpportunities(ctx, store, DiscoveryOptions{
		Market: market,
		FetchCatalog: func(context.Context, *db.Supplier) ([]types.UpstreamProduct, error) {
			return []types.UpstreamProduct{
				{SKU: "sku-good", Name: "Design Template Card", Category: "design_card", DeliveryType: "redeem_code", PriceCNY: ptrFloat(8.0), Stock: ptrInt(10), InStock: ptrBool(true)},
				{SKU: "sku-ban", Name: "Banned Cat Item", Category: "banned_cat", PriceCNY: ptrFloat(5.0), Stock: ptrInt(5), InStock: ptrBool(true)},
				{SKU: "sku-oos", Name: "OOS Item", Category: "design_card", PriceCNY: ptrFloat(5.0), Stock: ptrInt(0), InStock: ptrBool(false)},
				{SKU: "sku-prob", Name: "Graduated Item", Category: "cat_grad", PriceCNY: ptrFloat(8.0), Stock: ptrInt(5), InStock: ptrBool(true)},
			}, nil
		},
		ComplianceScan: func(_ context.Context, title, desc string) (compliance.ScanResult, error) {
			return compliance.ScanContent(title, desc), nil
		},
	})
	if err != nil {
		t.Fatalf("DiscoverOpportunities: %v", err)
	}
	if report.Scanned != 4 || report.Candidates != 1 || report.Blacklisted != 1 || report.Rejected != 1 || report.Promoted != 1 {
		t.Fatalf("unexpected discovery report: %+v", report)
	}
	var promotedStatus string
	if err := store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE upstream_sku = 'sku-prob'`).Scan(&promotedStatus); err != nil {
		t.Fatalf("query promoted status: %v", err)
	}
	if promotedStatus != StatusListed {
		t.Fatalf("expected sku-prob promoted to listed, got %s", promotedStatus)
	}
}

func TestRunAutolistTick_SwitchIsolationWindowCapsSpacingAndProbation(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	loc := cstZone
	daytimeUTC := time.Date(2026, 12, 19, 10, 0, 0, 0, loc).UTC()
	nowStr := db.FormatUTCTime(daytimeUTC)

	// Seed 2 account-risk candidates in the same category_key and 1 safe candidate.
	insertOpp := func(sku, title, catKey, catRisk string, score float64) {
		t.Helper()
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url, category_key, category_risk,
				cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				compliance_status, score, status, created_at, updated_at
			) VALUES (?, ?, ?, '正版数字权益', 'https://img.example.com/a.png', ?, ?, 8, 39.9, 25, 62, 'pass', ?, 'candidate', ?, ?)
		`, supID, sku, title, catKey, catRisk, score, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert opp %s: %v", sku, err)
		}
	}
	insertOpp("acct-1", "Notion 个人工作区一号", "notion_acct", CategoryRiskAccount, 92)
	insertOpp("acct-2", "Notion 团队模板二号", "notion_acct", CategoryRiskAccount, 90)
	insertOpp("safe-1", "Adobe Lightroom 摄影预设", "lr_preset", CategoryRiskSafe, 85)

	imgIdx := 0
	pubCalls := 0
	staticDir := t.TempDir()
	baseOpts := AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC },
		JitterFn:       func(time.Duration) time.Duration { return 0 },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			b := makeTestPNG(t, imgIdx%3)
			imgIdx++
			return b, ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(_ context.Context, _ string, _ xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalls++
			return &xianyu.PublishResult{Success: true, ItemID: "new-item-" + string(rune('0'+pubCalls))}
		},
	}

	// 1. autolist_enabled=false while growth_autopilot_enabled=true -> MUST NOT publish!
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "false")
	rep, err := RunAutolistTick(ctx, store, baseOpts)
	if err != nil || rep.Published != 0 || rep.SkippedReason != "autolist_disabled" || pubCalls != 0 {
		t.Fatalf("expected autolist_disabled isolation, got rep=%+v err=%v calls=%d", rep, err, pubCalls)
	}

	// 2. Enable autolist while growth_autopilot_enabled=false, outside window (03:00 CST) -> MUST NOT publish!
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "false")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")
	nightOpts := baseOpts
	nightOpts.NowFn = func() time.Time { return time.Date(2026, 12, 19, 3, 0, 0, 0, loc).UTC() }
	rep, err = RunAutolistTick(ctx, store, nightOpts)
	if err != nil || rep.Published != 0 || rep.SkippedReason != "outside_window" {
		t.Fatalf("expected outside_window skip, got rep=%+v err=%v", rep, err)
	}

	// 3. Inside window with growth_autopilot_enabled=false -> publishes acct-1 as probation!
	rep, err = RunAutolistTick(ctx, store, baseOpts)
	if err != nil || rep.Published != 1 || rep.Probation != 1 || pubCalls != 1 {
		t.Fatalf("expected 1 probation publish, got rep=%+v err=%v calls=%d", rep, err, pubCalls)
	}
	var st1 string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE upstream_sku = 'acct-1'`).Scan(&st1)
	if st1 != StatusProbation {
		t.Fatalf("expected acct-1 status=probation, got %s", st1)
	}

	// 4. Immediate retry within 1h -> skipped by account_cooldown!
	soonOpts := baseOpts
	soonOpts.NowFn = func() time.Time { return daytimeUTC.Add(30 * time.Minute) }
	rep, err = RunAutolistTick(ctx, store, soonOpts)
	if err != nil || rep.Published != 0 || rep.SkippedReason != "account_cooldown" {
		t.Fatalf("expected account_cooldown, got rep=%+v err=%v", rep, err)
	}

	// 5. After 65 minutes -> acct-2 MUST be skipped because notion_acct probation has no sale yet;
	// so safe-1 is published instead!
	laterOpts := baseOpts
	laterOpts.NowFn = func() time.Time { return daytimeUTC.Add(65 * time.Minute) }
	rep, err = RunAutolistTick(ctx, store, laterOpts)
	if err != nil || rep.Published != 1 || rep.Probation != 0 {
		t.Fatalf("expected safe-1 listed after probation blocked acct-2, got rep=%+v err=%v", rep, err)
	}
	var st2, stSafe string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE upstream_sku = 'acct-2'`).Scan(&st2)
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE upstream_sku = 'safe-1'`).Scan(&stSafe)
	if st2 != StatusCandidate || stSafe != StatusListed {
		t.Fatalf("expected acct-2 still candidate and safe-1 listed, got acct-2=%s safe-1=%s", st2, stSafe)
	}

	// 6. Daily cap default = 2 -> 3rd attempt same CST day MUST stop!
	capOpts := baseOpts
	capOpts.NowFn = func() time.Time { return daytimeUTC.Add(3 * time.Hour) }
	rep, err = RunAutolistTick(ctx, store, capOpts)
	if err != nil || rep.Published != 0 || rep.SkippedReason != "daily_cap_reached" {
		t.Fatalf("expected daily_cap_reached, got rep=%+v err=%v", rep, err)
	}

	// 7. Online cap check on next CST day.
	_ = store.SetSetting(ctx, "autolist_online_cap", "2")
	nextDayOpts := baseOpts
	nextDayOpts.NowFn = func() time.Time { return daytimeUTC.Add(24 * time.Hour) }
	rep, err = RunAutolistTick(ctx, store, nextDayOpts)
	if err != nil || rep.Published != 0 || rep.SkippedReason != "online_cap_reached" {
		t.Fatalf("expected online_cap_reached, got rep=%+v err=%v", rep, err)
	}

	// Verify last_core_edit_at was populated for newly listed items (Phase 0 7-day cooldown).
	var cdCount int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM platform_items WHERE account_id = ? AND last_core_edit_at IS NOT NULL`, accID).Scan(&cdCount)
	if cdCount != 2 {
		t.Fatalf("expected 2 published items protected by last_core_edit_at, got %d", cdCount)
	}
}

func TestRunAutolistTick_ViolationBlacklistAndRiskPause(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	daytimeUTC := time.Date(2026, 12, 19, 11, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(daytimeUTC)

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")

	for _, sku := range []string{"v1", "v2"} {
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url, category_key, category_risk,
				cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				compliance_status, score, status, created_at, updated_at
			) VALUES (?, ?, ?, '数字权益服务', 'https://img.example.com/v.png', 'risky_cat', 'safe', 5, 29.9, 18, 60, 'pass', 88, 'candidate', ?, ?)
		`, supID, sku, "测试商品 "+sku+" 卡密", nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert opp %s: %v", sku, err)
		}
	}

	staticDir := t.TempDir()
	// 1. Publish violation signal -> MUST auto-blacklist entire category_key!
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 2), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			return &xianyu.PublishResult{Success: false, Message: "发布被拒：商品涉嫌违规扣分"}
		},
	})
	if err != nil {
		t.Fatalf("RunAutolistTick violation: %v", err)
	}
	if rep.Blacklisted == 0 {
		t.Fatalf("expected violation to blacklist category, got %+v", rep)
	}
	var blReason string
	if err := store.DB.QueryRowContext(ctx, `SELECT reason FROM category_blacklist WHERE category_key = 'risky_cat'`).Scan(&blReason); err != nil {
		t.Fatalf("expected risky_cat in category_blacklist: %v", err)
	}
	var blItems int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunity_pool WHERE category_key = 'risky_cat' AND status = 'blacklisted'`).Scan(&blItems)
	if blItems != 2 {
		t.Fatalf("expected both items in risky_cat blacklisted, got %d", blItems)
	}

	// 2. polish_risk_paused active -> MUST auto-pause autolist_enabled=false and write audit log!
	_ = store.SetSetting(ctx, "polish_risk_paused_until_"+string(rune('0'+accID)), db.FormatUTCTime(daytimeUTC.Add(12*time.Hour)))
	_ = store.SetSetting(ctx, "polish_risk_reason_"+string(rune('0'+accID)), "RGV587滑块")
	rep2, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:      func() time.Time { return daytimeUTC },
		StaticRoot: staticDir,
	})
	if err != nil || !rep2.Paused {
		t.Fatalf("expected autolist auto-pause under polish_risk_paused, got rep=%+v err=%v", rep2, err)
	}
	enabledAfter, _ := store.IsAutolistEnabled(ctx, true)
	if enabledAfter {
		t.Fatalf("expected autolist_enabled=false after risk pause")
	}

	var auditCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action IN ('autolist.category_blacklist', 'autolist.risk_pause')`).Scan(&auditCnt)
	if auditCnt < 2 {
		t.Fatalf("expected audit logs for blacklist and risk pause, got %d", auditCnt)
	}
}

func TestRunAutolistTick_ProbeBlacklistDedupAndGraduation(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	daytimeUTC := time.Date(2026, 12, 19, 14, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(daytimeUTC)

	_ = store.SetSetting(ctx, "automation_enabled", "false")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")

	// 1. automation_enabled=false MUST block autolist even when autolist_enabled=true.
	repOff, err := RunAutolistTick(ctx, store, AutolistTickOptions{NowFn: func() time.Time { return daytimeUTC }})
	if err != nil || repOff.SkippedReason != "automation_disabled" || repOff.Published != 0 {
		t.Fatalf("expected automation_disabled skip, got rep=%+v err=%v", repOff, err)
	}

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_daily_cap", "5")
	dupImg := makeTestPNG(t, 0)
	dupHash, _ := ComputeDHashBytes(dupImg)

	// 2. Duplicate image dHash MUST be rejected without calling PublishFn.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url, category_key, category_risk,
			cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'dup-sku', 'Canva 设计模板素材', '设计模板', 'https://img.example.com/dup.png', 'canva_tpl', 'safe', 5, 29.9, 18, 60, 'pass', 95, 'candidate', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("insert dup-sku: %v", err)
	}
	// Seed probe-sku that uses a distinct image and triggers ProbeSearchFn blocked.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url, category_key, category_risk,
			cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'probe-sku', 'Miro 协作白板卡密', '白板授权码', 'https://img.example.com/miro.png', 'miro_cat', 'safe', 5, 29.9, 18, 60, 'pass', 80, 'candidate', ?, ?)
	`, supID, nowStr, nowStr); err != nil {
		t.Fatalf("insert probe-sku: %v", err)
	}

	staticDir := t.TempDir()
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:          func() time.Time { return daytimeUTC },
		StaticRoot:     staticDir,
		GenerateCopyFn: fakeChineseCopy,
		LoadImageFn: func(_ context.Context, rawURL string) ([]byte, string, error) {
			if rawURL == "https://img.example.com/dup.png" {
				return dupImg, ".png", nil
			}
			return makeTestPNG(t, 1), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) {
			return []uint64{dupHash}, nil
		},
		PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			return &xianyu.PublishResult{Success: true, ItemID: "probe-item-1"}
		},
		ProbeSearchFn: func(context.Context, int64, string, string) (bool, string, error) {
			return true, "精准搜索返回0条", nil
		},
	})
	if err != nil {
		t.Fatalf("RunAutolistTick probe/dedup: %v", err)
	}
	if rep.Rejected != 1 || rep.Published != 1 || rep.Blacklisted != 1 {
		t.Fatalf("expected 1 rejected (dup image), 1 published, 1 blacklisted (probe), got %+v", rep)
	}
	var dupStatus, dupReason string
	_ = store.DB.QueryRowContext(ctx, `SELECT status, reject_reason FROM opportunity_pool WHERE upstream_sku = 'dup-sku'`).Scan(&dupStatus, &dupReason)
	if dupStatus != StatusRejected || dupReason == "" {
		t.Fatalf("expected dup-sku rejected, got status=%s reason=%s", dupStatus, dupReason)
	}
	var blCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM category_blacklist WHERE category_key = 'miro_cat'`).Scan(&blCnt)
	if blCnt != 1 {
		t.Fatalf("expected miro_cat in category_blacklist after failed search probe")
	}

	// 3. Probation graduation allows second SKU once first has a non-refunded order.
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (supplier_id, upstream_sku, title, category_key, category_risk, status, listed_item_id, listed_account_id, listed_at, created_at, updated_at)
		VALUES (?, 'ed-1', 'Coursera 课程账号', 'coursera_edu', 'edu', 'probation', 'ed-item-1', ?, ?, ?, ?)
	`, supID, accID, db.FormatUTCTime(daytimeUTC.Add(-2*time.Hour)), nowStr, nowStr); err != nil {
		t.Fatalf("seed ed-1: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, item_id, amount, status, created_at, updated_at)
		VALUES (?, 'ord-ed-1', 'ed-item-1', 39.9, 'paid', ?, ?)
	`, accID, nowStr, nowStr); err != nil {
		t.Fatalf("seed order ed-1: %v", err)
	}
	allowed, pErr := checkCategoryProbationAllowed(ctx, store, "coursera_edu", map[string]bool{})
	if pErr != nil || !allowed {
		t.Fatalf("expected graduated edu category to allow 2nd SKU, got allowed=%v err=%v", allowed, pErr)
	}

	// 4. Open RiskGuard circuit (RGV587) MUST auto-pause autolist.
	rg := xianyu.NewRiskGuard(time.Second, nil)
	rg.OpenCircuit(accID)
	repRG, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:     func() time.Time { return daytimeUTC.Add(2 * time.Hour) },
		RiskGuard: rg,
	})
	if err != nil || !repRG.Paused || repRG.SkippedReason != "risk_circuit_open" {
		t.Fatalf("expected risk_circuit_open pause, got rep=%+v err=%v", repRG, err)
	}
}

func TestScoreCandidate_BlocksTestEmailAndManualDelivery(t *testing.T) {
	cfg := db.DefaultAutolistConfig()
	stock := 10
	base := ScorecardInput{
		Config:             cfg,
		SupplierID:         1,
		UpstreamSKU:        "sku-check",
		Title:              "Figma 设计模板兑换码",
		Description:        "正版授权码，站内交付",
		Category:           "design_template",
		DeliveryType:       "redeem_code",
		CostCNY:            10.0,
		Stock:              &stock,
		InStock:            true,
		PeerCount:          8,
		PeerMedianPriceCNY: 39.9,
		PeerSuggestedCNY:   39.9,
		PeerWantSum:        25,
	}

	// 1. Upstream API test item
	inTest := base
	inTest.Title = "Api test"
	resTest := ScoreCandidate(inTest)
	if resTest.Eligible || resTest.Breakdown.HardGateFailed != "test_sku" {
		t.Fatalf("expected test_sku rejection, got %+v", resTest)
	}

	// 2. Requires buyer email activation
	inEmail := base
	inEmail.RequiresEmail = true
	resEmail := ScoreCandidate(inEmail)
	if resEmail.Eligible || resEmail.Breakdown.HardGateFailed != "requires_email" {
		t.Fatalf("expected requires_email rejection, got %+v", resEmail)
	}

	// 3. Manual / non-auto delivery
	manual := false
	inManual := base
	inManual.AutoDelivery = &manual
	resManual := ScoreCandidate(inManual)
	if resManual.Eligible || resManual.Breakdown.HardGateFailed != "manual_delivery" {
		t.Fatalf("expected manual_delivery rejection, got %+v", resManual)
	}
}
