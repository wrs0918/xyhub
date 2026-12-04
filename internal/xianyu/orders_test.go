package xianyu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestMatchProductIDForItem_PriorityAndKeywordBackfill(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res1, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-SHORT', 'Short', 'stock', '["pro"]', 1, ?, ?)
	`, nowStr, nowStr)
	pidShort, _ := res1.LastInsertId()

	res2, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-LONG', 'Long', 'stock', '["pro 30天会员"]', 1, ?, ?)
	`, nowStr, nowStr)
	pidLong, _ := res2.LastInsertId()

	res3, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-BOUND', 'Bound', 'stock', '[]', 1, ?, ?)
	`, nowStr, nowStr)
	pidBound, _ := res3.LastInsertId()

	// Seed platform_item without product_id for keyword backfill test
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, status, synced_at, created_at, updated_at)
		VALUES (?, 'item-kw-1', '正版 PRO 30天会员 自动发', 'online', ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr)

	// Priority 3: longest case-insensitive keyword wins AND backfills platform_items.product_id
	got := MatchProductIDForItem(ctx, store, accID, "item-kw-1", "正版 PRO 30天会员 自动发")
	if got == nil || *got != pidLong {
		t.Fatalf("expected longest keyword match pid=%d (short=%d), got %v", pidLong, pidShort, got)
	}
	var backfilled int64
	_ = store.DB.QueryRowContext(ctx, `SELECT product_id FROM platform_items WHERE item_id = 'item-kw-1'`).Scan(&backfilled)
	if backfilled != pidLong {
		t.Fatalf("expected platform_items.product_id backfilled to %d, got %d", pidLong, backfilled)
	}

	// Priority 1: explicit platform_items.product_id overrides keywords
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, status, synced_at, created_at, updated_at)
		VALUES (?, ?, 'item-bound-1', '正版 PRO 30天会员', 'online', ?, ?, ?)
	`, accID, pidBound, nowStr, nowStr, nowStr)
	gotBound := MatchProductIDForItem(ctx, store, accID, "item-bound-1", "正版 PRO 30天会员")
	if gotBound == nil || *gotBound != pidBound {
		t.Fatalf("expected platform_items binding pid=%d, got %v", pidBound, gotBound)
	}

	// Priority 2: listings.product_id fallback
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, product_id, item_id, title, created_at, updated_at)
		VALUES (?, ?, 'item-list-1', 'Listing Item', ?, ?)
	`, accID, pidBound, nowStr, nowStr)
	gotList := MatchProductIDForItem(ctx, store, accID, "item-list-1", "Listing Item")
	if gotList == nil || *gotList != pidBound {
		t.Fatalf("expected listings binding pid=%d, got %v", pidBound, gotList)
	}
}

func TestUpsertSyncedOrder_PaidAtPersistenceAndRefundingStatus(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed conversation for conversation_id auto-fill
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, created_at, updated_at)
		VALUES (?, 'conv-buyer-99', 'seller', 'buyer-99', ?, ?)
	`, accID, nowStr, nowStr)

	// Paid order with empty PaidTime -> MUST default paid_at to non-NULL!
	ord, shouldAuto, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    "ORD-PAID-NO-TIME",
		BuyerID:    "buyer-99",
		ItemID:     "item-1",
		ItemTitle:  "数字卡密",
		AmountCNY:  25.0,
		Quantity:   1,
		StatusText: "等待卖家发货",
		CanShip:    true,
		IsSeller:   true,
	}, "live", false)
	if err != nil {
		t.Fatalf("UpsertSyncedOrder: %v", err)
	}
	if !shouldAuto || ord.PaidAt == nil || ord.ConversationID != "conv-buyer-99" {
		t.Fatalf("unexpected UpsertSyncedOrder result: auto=%v paidAt=%v cid=%q", shouldAuto, ord.PaidAt, ord.ConversationID)
	}
	var dbPaidAt string
	_ = store.DB.QueryRowContext(ctx, `SELECT COALESCE(paid_at, '') FROM orders WHERE id = ?`, ord.ID).Scan(&dbPaidAt)
	if dbPaidAt == "" {
		t.Fatalf("expected orders.paid_at to be persisted non-empty in DB")
	}

	// Verify mapOrderStatusText distinguishes refunding vs refunded
	if got := mapOrderStatusText(OrderNode{StatusText: "买家申请退款"}); got != "refunding" {
		t.Fatalf("expected refunding, got %q", got)
	}
	if got := mapOrderStatusText(OrderNode{StatusText: "退款中"}); got != "refunding" {
		t.Fatalf("expected refunding, got %q", got)
	}
	if got := mapOrderStatusText(OrderNode{StatusText: "退款成功"}); got != "refunded" {
		t.Fatalf("expected refunded, got %q", got)
	}

	// Verify ListSellerOrders hydrates CanShip orders missing PaidTime / ConversationID
	var detailCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("api") {
		case OrderListAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"module": map[string]any{
						"items": []any{
							map[string]any{"orderId": "ORD-HYDRATE-1", "statusText": "等待卖家发货", "amount": "19.9", "seller": true},
						},
					},
				},
			})
		case OrderDetailAPI:
			detailCalled = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"commonData": map[string]any{
						"orderId":        "ORD-HYDRATE-1",
						"orderStatus":    "等待卖家发货",
						"paySuccessTime": "2026-12-04 12:00:00",
						"sessionId":      "conv-hydrated-1",
					},
				},
			})
		}
	}))
	defer srv.Close()

	listRes := ListSellerOrders(ctx, "unb=10001; _m_h5_tk=abc_1", 1, 20, nil, &MTOPOptions{BaseURL: srv.URL, HTTPClient: srv.Client()})
	if !detailCalled || len(listRes.Orders) != 1 || listRes.Orders[0].ConversationID != "conv-hydrated-1" || listRes.Orders[0].PaidTime == "" {
		t.Fatalf("expected ListSellerOrders to hydrate missing PaidTime/ConversationID: called=%v orders=%+v", detailCalled, listRes.Orders)
	}
}
