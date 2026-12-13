package analytics

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"testing"
	"testing/quick"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 0.005
}

func TestComputeProfit_ExactMathAndXianyuCap(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())

	// Create account
	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Seller', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Create 2 products:
	// 1. Account product (warranty_type = 'first_login' -> 15% risk reserve)
	res, err = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, warranty_type, created_at, updated_at) VALUES ('SKU-ACC', 'AI Account', 'first_login', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert prod1: %v", err)
	}
	prodAccID, _ := res.LastInsertId()

	// 2. Code product (warranty_type = 'none' -> 5% risk reserve)
	res, err = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, warranty_type, created_at, updated_at) VALUES ('SKU-CODE', 'Redeem Key', 'none', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert prod2: %v", err)
	}
	prodCodeID, _ := res.LastInsertId()

	insertOrder := func(orderNo string, prodID int64, amount float64, status, channel string, costCNY float64) {
		r, err := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'item', ?, 1, ?, ?, ?, ?, ?)
		`, accID, orderNo, prodID, amount, status, channel, nowStr, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert order %s: %v", orderNo, err)
		}
		oid, _ := r.LastInsertId()
		if costCNY > 0 {
			_, err = store.DB.ExecContext(ctx, `
				INSERT INTO fulfillments (order_id, status, mode, cost_cny, created_at, updated_at)
				VALUES (?, 'delivered', 'supplier', ?, ?, ?)
			`, oid, costCNY, nowStr, nowStr)
			if err != nil {
				t.Fatalf("insert fulfillment %s: %v", orderNo, err)
			}
		}
	}

	// Order 1: Xianyu high-ticket ¥20,000 (0.6% = ¥120 -> CAPPED at ¥60!), code product (5% reserve = ¥1000), cost ¥10,000
	insertOrder("xy-big", prodCodeID, 20000.0, "completed", "xianyu", 10000.0)
	// Order 2: Xianyu normal ¥100 (0.6% = ¥0.60), account product (15% reserve = ¥15), cost ¥40
	insertOrder("xy-small", prodAccID, 100.0, "paid", "xianyu", 40.0)
	// Order 3: GGSel ¥200 (12% fee = ¥24), account product (15% reserve = ¥30), cost ¥80
	insertOrder("gg-1", prodAccID, 200.0, "completed", "ggsel", 80.0)
	// Order 4: SellAuth ¥100 (0% fee), code product (5% reserve = ¥5), cost ¥30
	insertOrder("sa-1", prodCodeID, 100.0, "completed", "sellauth", 30.0)
	// Order 5: Redeem ¥100 (0.6% fee = ¥0.60), code product (5% reserve = ¥5), cost ¥20
	insertOrder("rd-1", prodCodeID, 100.0, "completed", "redeem", 20.0)
	// Order 6: SellAuth refunded ¥100, cost ¥30 already sunk (fee=0, reserve=0, refund_loss=100)
	insertOrder("sa-refund", prodCodeID, 100.0, "refunded", "sellauth", 30.0)
	// Order 7: Unpaid order (must be excluded)
	insertOrder("xy-unpaid", prodAccID, 999.0, "unpaid", "xianyu", 0)

	report, err := ComputeProfit(ctx, store, 30, 7.1)
	if err != nil {
		t.Fatalf("ComputeProfit error: %v", err)
	}

	// Totals:
	// Orders = 6, Refunds = 1, RefundRate = 1/6*100 = 16.67%
	// GrossRevenue = 20000 + 100 + 200 + 100 + 100 + 100 = 20600
	// UpstreamCost = 10000 + 40 + 80 + 30 + 20 + 30 = 10200
	// ChannelFee = 60 + 0.60 + 24 + 0 + 0.60 + 0 = 85.20
	// RiskReserve = 1000 + 15 + 30 + 5 + 5 + 0 = 1055.00
	// RefundLoss = 100.00
	// TrueNetProfit = 20600 - 10200 - 85.20 - 1055 - 100 = 9159.80
	if report.OrderCount != 6 || report.RefundCount != 1 {
		t.Fatalf("counts mismatch: orders=%d refunds=%d", report.OrderCount, report.RefundCount)
	}
	if !almostEqual(report.GrossRevenueCNY, 20600.0) {
		t.Errorf("GrossRevenueCNY=%v, want 20600", report.GrossRevenueCNY)
	}
	if !almostEqual(report.UpstreamCostCNY, 10200.0) {
		t.Errorf("UpstreamCostCNY=%v, want 10200", report.UpstreamCostCNY)
	}
	if !almostEqual(report.ChannelFeeCNY, 85.20) {
		t.Errorf("ChannelFeeCNY=%v, want 85.20", report.ChannelFeeCNY)
	}
	if !almostEqual(report.RiskReserveCNY, 1055.0) {
		t.Errorf("RiskReserveCNY=%v, want 1055", report.RiskReserveCNY)
	}
	if !almostEqual(report.RefundLossCNY, 100.0) {
		t.Errorf("RefundLossCNY=%v, want 100", report.RefundLossCNY)
	}
	if !almostEqual(report.TrueNetProfitCNY, 9159.80) {
		t.Errorf("TrueNetProfitCNY=%v, want 9159.80", report.TrueNetProfitCNY)
	}
	if !almostEqual(report.RefundRatePct, 16.67) {
		t.Errorf("RefundRatePct=%v, want 16.67", report.RefundRatePct)
	}

	// Verify Xianyu channel fee specifically (60 + 0.60 = 60.60)
	var xianyuFound bool
	for _, ch := range report.ByChannel {
		if ch.Channel == "xianyu" {
			xianyuFound = true
			if !almostEqual(ch.ChannelFee, 60.60) {
				t.Errorf("xianyu fee=%v, want 60.60 (¥60 cap applied)", ch.ChannelFee)
			}
		}
	}
	if !xianyuFound {
		t.Fatalf("xianyu channel missing from breakdown")
	}
	if len(report.BySKU) != 2 {
		t.Fatalf("expected 2 SKUs, got %d", len(report.BySKU))
	}
}

func TestComputeProfit_ZoomProManualUSDAndFallbacks(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-z', 'Seller', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	// Product 1: Zoom Pro with synced upstream_cost_cny = 6.75 ($0.95 * 7.1)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, warranty_type, upstream_cost_cny, created_at, updated_at)
		VALUES ('ZOOM-1M', 'Zoom Pro 1个月独享账号', 'first_login', 6.75, ?, ?)
	`, nowStr, nowStr)
	zoomProdID, _ := res.LastInsertId()

	// Product 2: Fallback via supplier_params_json cost_usd = 0.95
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, warranty_type, supplier_params_json, created_at, updated_at)
		VALUES ('ZOOM-USD', 'Zoom Pro USD Param', 'none', '{"cost_usd": 0.95}', ?, ?)
	`, nowStr, nowStr)
	usdProdID, _ := res.LastInsertId()

	// Manual order on Zoom Pro with NO fulfillment row -> must pick up products.upstream_cost_cny = 6.75!
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, '5127635378241018940', ?, 'Zoom Pro 1个月独享账号', 39.90, 1, 'shipped', 'xianyu', ?, ?, ?)
	`, accID, zoomProdID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert zoom order: %v", err)
	}

	// Manual order on USD-param product (qty=2) with NO fulfillment row -> 0.95 * 7.2 * 2 = 13.68
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, 'zoom-usd-1', ?, 'Zoom Pro USD Param', 80.00, 2, 'completed', 'xianyu', ?, ?, ?)
	`, accID, usdProdID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert usd order: %v", err)
	}

	report, err := ComputeProfit(ctx, store, 30, 7.2)
	if err != nil {
		t.Fatalf("ComputeProfit error: %v", err)
	}
	if len(report.BySKU) != 2 {
		t.Fatalf("expected 2 SKUs, got %d", len(report.BySKU))
	}

	skuByCode := map[string]SKUProfitBreakdown{}
	for _, s := range report.BySKU {
		skuByCode[s.SKUCode] = s
	}

	zoom := skuByCode["ZOOM-1M"]
	if !almostEqual(zoom.UpstreamCostCNY, 6.75) {
		t.Errorf("ZOOM-1M UpstreamCostCNY = %v, want 6.75", zoom.UpstreamCostCNY)
	}
	if zoom.TrueNetProfitCNY >= zoom.GrossRevenueCNY {
		t.Errorf("ZOOM-1M TrueNetProfitCNY=%v should deduct cost/fees from GrossRevenue=%v", zoom.TrueNetProfitCNY, zoom.GrossRevenueCNY)
	}

	usdSKU := skuByCode["ZOOM-USD"]
	if !almostEqual(usdSKU.UpstreamCostCNY, 13.68) {
		t.Errorf("ZOOM-USD UpstreamCostCNY = %v, want 13.68 (0.95 * 7.2 * 2)", usdSKU.UpstreamCostCNY)
	}
}

func TestProperty_SKUProfitAndMarginInvariants(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('prop-acc', 'Prop', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	prop := func(priceCents1, priceCents2 uint16, usdCents1, cnyCents2 uint16, qty1, qty2 uint8, fxTenths uint8) bool {
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM fulfillments`)
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM orders`)
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM products`)

		rev1 := round2(float64(priceCents1%20000+500) / 100.0)
		rev2 := round2(float64(priceCents2%20000+500) / 100.0)
		costUSD1 := round2(float64(usdCents1%2000+10) / 100.0)
		costCNY2 := round2(float64(cnyCents2%5000+10) / 100.0)
		q1 := int(qty1%3) + 1
		q2 := int(qty2%3) + 1
		fx := round2(6.0 + float64(fxTenths%30)/10.0)

		// SKU 1: USD cost via supplier_params_json (no fulfillment row)
		r1, err := store.DB.ExecContext(ctx, `
			INSERT INTO products (sku_code, name, warranty_type, supplier_params_json, created_at, updated_at)
			VALUES ('SKU-USD', 'USD Product', 'first_login', ?, ?, ?)
		`, fmt.Sprintf(`{"cost_usd": %.2f}`, costUSD1), nowStr, nowStr)
		if err != nil {
			return false
		}
		p1, _ := r1.LastInsertId()

		// SKU 2: Explicit CNY cost recorded in fulfillments
		r2, err := store.DB.ExecContext(ctx, `
			INSERT INTO products (sku_code, name, warranty_type, created_at, updated_at)
			VALUES ('SKU-CNY', 'CNY Product', 'none', ?, ?)
		`, nowStr, nowStr)
		if err != nil {
			return false
		}
		p2, _ := r2.LastInsertId()

		_, err = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
			VALUES (?, 'ord-p1', ?, 'USD Product', ?, ?, 'completed', 'xianyu', ?, ?, ?)
		`, accID, p1, rev1, q1, nowStr, nowStr, nowStr)
		if err != nil {
			return false
		}

		o2r, err := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
			VALUES (?, 'ord-p2', ?, 'CNY Product', ?, ?, 'completed', 'sellauth', ?, ?, ?)
		`, accID, p2, rev2, q2, nowStr, nowStr, nowStr)
		if err != nil {
			return false
		}
		o2ID, _ := o2r.LastInsertId()
		_, err = store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, status, mode, cost_cny, created_at, updated_at)
			VALUES (?, 'delivered', 'manual', ?, ?, ?)
		`, o2ID, costCNY2, nowStr, nowStr)
		if err != nil {
			return false
		}

		rep, err := ComputeProfit(ctx, store, 30, fx)
		if err != nil || len(rep.BySKU) != 2 {
			return false
		}

		var sumRev, sumCost, sumFee, sumRes, sumRef float64
		for _, s := range rep.BySKU {
			// Every SKU must satisfy exact profit & margin invariants.
			wantNet := round2(s.GrossRevenueCNY - s.UpstreamCostCNY - s.ChannelFeeCNY - s.RiskReserveCNY - s.RefundLossCNY)
			if !almostEqual(s.TrueNetProfitCNY, wantNet) {
				return false
			}
			wantMargin := round2(s.TrueNetProfitCNY / s.GrossRevenueCNY * 100.0)
			if !almostEqual(s.MarginPct, wantMargin) {
				return false
			}
			if s.SKUCode == "SKU-USD" {
				expectedCost := round2(costUSD1 * fx * float64(q1))
				if !almostEqual(s.UpstreamCostCNY, expectedCost) {
					return false
				}
			}
			if s.SKUCode == "SKU-CNY" {
				if !almostEqual(s.UpstreamCostCNY, costCNY2) {
					return false
				}
			}
			sumRev += s.GrossRevenueCNY
			sumCost += s.UpstreamCostCNY
			sumFee += s.ChannelFeeCNY
			sumRes += s.RiskReserveCNY
			sumRef += s.RefundLossCNY
		}

		// Grand total invariants (allow 0.01 tolerance for independent bucket rounding)
		if math.Abs(rep.GrossRevenueCNY-round2(sumRev)) > 0.011 || math.Abs(rep.UpstreamCostCNY-round2(sumCost)) > 0.011 {
			return false
		}
		wantTotalNet := round2(rep.GrossRevenueCNY - rep.UpstreamCostCNY - rep.ChannelFeeCNY - rep.RiskReserveCNY - rep.RefundLossCNY)
		return almostEqual(rep.TrueNetProfitCNY, wantTotalNet)
	}

	cfg := &quick.Config{
		MaxCount: 80,
		Rand:     rand.New(rand.NewSource(99)),
	}
	if err := quick.Check(prop, cfg); err != nil {
		t.Fatalf("SKU profit property failed: %v", err)
	}
}

// #16: ComputeProfit must exclude 'pending_pay' orders and label UNBOUND bucket consistently as "未绑定商品".
func TestComputeProfit_ExcludesPendingPayAndNormalizesUnboundName(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "profit_pending_pay.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('acc-p16', 'Shop', 'c=1', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	// pending_pay order must NOT be counted in revenue or order count.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-PP-1', NULL, 'Unpaid Item', 999.0, 1, 'pending_pay', 'xianyu', NULL, ?, ?)
	`, accID, nowStr, nowStr)

	// Two paid UNBOUND orders with different titles must aggregate under UNBOUND with ProductName == "未绑定商品".
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-UB-1', NULL, 'Random Title A', 20.0, 1, 'paid', 'xianyu', ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-UB-2', NULL, 'Random Title B', 30.0, 1, 'paid', 'xianyu', ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr)

	rep, err := ComputeProfit(ctx, store, 30, 7.2)
	if err != nil {
		t.Fatalf("ComputeProfit: %v", err)
	}
	if rep.OrderCount != 2 || !almostEqual(rep.GrossRevenueCNY, 50.0) {
		t.Fatalf("expected pending_pay excluded (2 orders, 50.0 CNY), got count=%d rev=%.2f", rep.OrderCount, rep.GrossRevenueCNY)
	}
	if len(rep.BySKU) != 1 || rep.BySKU[0].SKUCode != "UNBOUND" || rep.BySKU[0].ProductName != "未绑定商品" {
		t.Fatalf("expected UNBOUND bucket labeled '未绑定商品', got %+v", rep.BySKU)
	}
}
