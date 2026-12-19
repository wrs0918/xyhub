package analytics

import (
	"context"
	"math"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestComputeProfit_DynamicChannelFeesAndAttributionROI(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-roi', 'ROI Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, warranty_type, active, created_at, updated_at)
		VALUES ('P-ROI', 'Pro Plan', 100, 'stock', 'none', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	// Override SellAuth fee_rate to 3.4% (e.g., card gateway fee) and GGSel to 10%
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, fee_rate, created_at, updated_at)
		VALUES ('sellauth', 'SellAuth', 'sellauth', 1, 0.034, ?, ?),
		       ('ggsel', 'GGSel', 'digiseller', 1, 0.10, ?, ?)
	`, nowStr, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert channel_configs: %v", err)
	}

	// Order 1: sellauth ¥100, attr=tg_ad_1, cost ¥20
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, channel, attribution_source, amount, status, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'sa-1', ?, 'sellauth', 'tg_ad_1', 100, 'completed', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord1, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO fulfillments (order_id, order_no, status, mode, cost_cny, created_at, updated_at) VALUES (?, 'sa-1', 'delivered', 'stock', 20, ?, ?)`, ord1, nowStr, nowStr)

	// Order 2: telegram_stars ¥100 (fallback 35% haircut), attr=organic, cost ¥20
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, channel, attribution_source, amount, status, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'tg-1', ?, 'telegram_stars', 'organic', 100, 'completed', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord2, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO fulfillments (order_id, order_no, status, mode, cost_cny, created_at, updated_at) VALUES (?, 'tg-1', 'delivered', 'stock', 20, ?, ?)`, ord2, nowStr, nowStr)

	// Record spend ¥35 for tg_ad_1
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO channel_spend_logs (channel, attribution_source, amount_cny, spent_at, created_at)
		VALUES ('telegram', 'tg_ad_1', 35.0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert spend log: %v", err)
	}

	report, err := ComputeProfit(ctx, store, 30, 7.2)
	if err != nil {
		t.Fatalf("ComputeProfit: %v", err)
	}

	// Verify dynamic SellAuth fee = 3.40 and Telegram Stars fallback fee = 35.00
	chFee := map[string]float64{}
	for _, ch := range report.ByChannel {
		chFee[ch.Channel] = ch.ChannelFee
	}
	if math.Abs(chFee["sellauth"]-3.40) > 1e-6 {
		t.Fatalf("expected dynamic sellauth fee 3.40, got %v", chFee["sellauth"])
	}
	if math.Abs(chFee["telegram_stars"]-35.0) > 1e-6 {
		t.Fatalf("expected telegram_stars fallback fee 35.0, got %v", chFee["telegram_stars"])
	}

	// Verify tg_ad_1 attribution ROI: net = 100 - 20 - 3.4 - 5 (warranty none -> 5%) = 71.6; ROI = 71.6 / 35 = 2.05
	var foundTG bool
	for _, ad := range report.ByAttribution {
		if ad.AttributionSource == "tg_ad_1" {
			foundTG = true
			if math.Abs(ad.TrueNetProfitCNY-71.6) > 1e-6 {
				t.Fatalf("expected tg_ad_1 net 71.6, got %v", ad.TrueNetProfitCNY)
			}
			if ad.CACCNY == nil || math.Abs(*ad.CACCNY-35.0) > 1e-6 {
				t.Fatalf("expected tg_ad_1 CAC 35.0, got %v", ad.CACCNY)
			}
			if ad.ROI == nil || math.Abs(*ad.ROI-2.05) > 1e-6 {
				t.Fatalf("expected tg_ad_1 ROI 2.05, got %v", ad.ROI)
			}
		}
	}
	if !foundTG {
		t.Fatalf("missing tg_ad_1 row in ByAttribution: %+v", report.ByAttribution)
	}
}
