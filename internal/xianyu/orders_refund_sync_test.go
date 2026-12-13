package xianyu

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestResolveUpsertOrderStatus_CompletedToClosedAndRefund(t *testing.T) {
	if got := resolveUpsertOrderStatus("completed", "交易关闭"); ClassifyOrderStatusBucket(got) != "closed" {
		t.Fatalf("completed -> 交易关闭 = %q, want closed bucket", got)
	}
	if got := resolveUpsertOrderStatus("completed", "refunded"); got != "refunded" {
		t.Fatalf("completed -> refunded = %q, want refunded", got)
	}
	if got := resolveUpsertOrderStatus("pending_rate", "closed"); got != "closed" {
		t.Fatalf("pending_rate -> closed = %q, want closed", got)
	}
	// Existing ordering guarantees must remain intact
	if got := resolveUpsertOrderStatus("shipped", "paid"); got != "shipped" {
		t.Fatalf("shipped -> paid = %q, want shipped", got)
	}
	if got := resolveUpsertOrderStatus("paid", "pending_pay"); got != "paid" {
		t.Fatalf("paid -> pending_pay = %q, want paid", got)
	}
	if got := resolveUpsertOrderStatus("completed", "shipped"); got != "completed" {
		t.Fatalf("completed -> shipped = %q, want completed", got)
	}
}

func TestUpsertSyncedOrder_CompletedTransitionsToRefundedOnClosedWithRefundTime(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "orders_refund.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, enabled, seller_type, created_at, updated_at)
		VALUES ('acc1', 'Shop', 'cookie2=ok; unb=1', 'valid', 1, 'personal', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Step 1: initial synced order is completed
	ord1, _, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:     "5127641642534023429",
		ItemTitle:   "Framer会员1年年卡",
		AmountCNY:   45.9,
		Quantity:    1,
		StatusText:  "交易成功",
		IsCompleted: true,
		PaidTime:    nowStr,
	}, "live", false)
	if err != nil || ord1 == nil || ord1.Status != "completed" {
		t.Fatalf("step 1 upsert: ord=%+v err=%v", ord1, err)
	}

	// Step 2: Xianyu later reports closed with refund_time -> must transition to refunded
	ord2, _, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    "5127641642534023429",
		ItemTitle:  "Framer会员1年年卡",
		AmountCNY:  45.9,
		Quantity:   1,
		StatusText: "交易关闭",
		RefundTime: nowStr,
	}, "live", false)
	if err != nil || ord2 == nil {
		t.Fatalf("step 2 upsert: ord=%+v err=%v", ord2, err)
	}
	if ord2.Status != "refunded" {
		t.Fatalf("expected completed -> refunded, got status=%q", ord2.Status)
	}
}

func TestNormalizeOrderNode_ClosedWithRefundMarkersMapsToRefunded(t *testing.T) {
	// Case 1: 交易关闭 + inRefund: true
	n1 := NormalizeOrderNode(map[string]any{
		"commonData": map[string]any{
			"orderId":     "5127641642534023429",
			"orderStatus": "交易关闭",
			"inRefund":    true,
		},
	}, "")
	if got := mapOrderStatusText(n1); got != "refunded" {
		t.Fatalf("closed + inRefund -> %q (statusText=%q), want refunded", got, n1.StatusText)
	}

	// Case 2: 交易关闭 + orderStatusInfo.subTitle contains 退款
	n2 := NormalizeOrderNode(map[string]any{
		"commonData": map[string]any{
			"orderId": "5127635378241018940",
		},
		"components": []any{
			map[string]any{
				"orderStatusInfo": map[string]any{
					"title":    "交易关闭",
					"subTitle": "退款成功，钱款已原路退回",
				},
			},
		},
	}, "")
	if got := mapOrderStatusText(n2); got != "refunded" {
		t.Fatalf("closed + refund subTitle -> %q (statusText=%q), want refunded", got, n2.StatusText)
	}

	// Case 3: 交易关闭 + refundTime
	n3 := NormalizeOrderNode(map[string]any{
		"commonData": map[string]any{
			"orderId":     "5127635378241018941",
			"orderStatus": "交易关闭",
			"refundTime":  "2026-12-13 12:00:00",
		},
	}, "")
	if got := mapOrderStatusText(n3); got != "refunded" {
		t.Fatalf("closed + refundTime -> %q (statusText=%q), want refunded", got, n3.StatusText)
	}
}
