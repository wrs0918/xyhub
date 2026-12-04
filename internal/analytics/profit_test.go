package analytics

import (
	"context"
	"math"
	"testing"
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
