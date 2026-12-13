package fulfillment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestHybridSupplierRule_CardsFirstAndSupplierFallback(t *testing.T) {
	ctx := context.Background()
	store, accID := openSafetyTestStore(t)

	var supCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		supCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"sku-hyb","name":"Framer","price":3.0,"stock":10,"inStock":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"orderId":"UP-ORD-1001","key":"SUP-CODE-9999","cost":3.0}`))
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('FakeUp', 'generic_http', ?, 'sk_hyb', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"},"order":{"path":"/orders","method":"POST","body":{"sku":"{upstream_sku}"},"order_id_path":"orderId","content_path":"key","cost_path":"cost"}}', 1, ?, ?)
	`, srv.URL, nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, supplier_id, upstream_sku, margin_guard, min_profit_cny, low_stock_threshold, active, created_at, updated_at)
		VALUES ('HYB-SKU', 'Framer Hybrid', 45.9, 'supplier', '激活码：{{content}}', ?, 'sku-hyb', 1, 5, 5, 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	// Seed 2 local cards
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, status, created_at) VALUES
		(?, 'LOCAL-CARD-1', 'available', ?),
		(?, 'LOCAL-CARD-2', 'available', ?)
	`, prodID, nowStr, prodID, nowStr)

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	var sentMsgs []string
	svc.SendMessage = func(ctx context.Context, accountID int64, convID, buyerID, text string) error {
		sentMsgs = append(sentMsgs, text)
		return nil
	}
	svc.ConfirmShipment = func(ctx context.Context, acc *db.Account, orderNo string) error {
		return nil
	}

	// Case 1: qty=2, cards=2 -> delivers from local stock with ZERO supplier calls
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-HYB-1', ?, 'b1', 'c1', 91.8, 2, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord1, _ := res.LastInsertId()

	ful1, err := svc.Fulfill(ctx, ord1, FulfillOptions{BypassSwitches: true, Actor: "test"})
	if err != nil {
		t.Fatalf("case 1 Fulfill failed: %v", err)
	}
	if ful1.Status != "delivered" || ful1.Mode != "stock" {
		t.Fatalf("case 1 expected delivered/stock, got %s/%s", ful1.Status, ful1.Mode)
	}
	if supCalls.Load() != 0 {
		t.Fatalf("case 1 expected 0 supplier calls, got %d", supCalls.Load())
	}
	if !strings.Contains(ful1.DeliveredContent, "LOCAL-CARD-1") || !strings.Contains(ful1.DeliveredContent, "LOCAL-CARD-2") {
		t.Fatalf("case 1 unexpected delivered content: %q", ful1.DeliveredContent)
	}

	// Verify low-stock alert is skipped for supplier-mode rules
	alertCalls := 0
	dec, aErr := EvaluateStockAlert(ctx, store, func(ctx context.Context, event, title, md string) error {
		alertCalls++
		return nil
	}, prodID, db.NowUTC(), time.Hour)
	if aErr != nil {
		t.Fatalf("EvaluateAndNotifyStockAlert err: %v", aErr)
	}
	if dec != nil || alertCalls != 0 {
		t.Fatalf("expected supplier rule stock alert to be skipped, got dec=%+v calls=%d", dec, alertCalls)
	}

	// Case 2: cards=0 (< qty=1) -> falls back to upstream supplier
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-HYB-2', ?, 'b2', 'c2', 45.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord2, _ := res.LastInsertId()

	ful2, err := svc.Fulfill(ctx, ord2, FulfillOptions{BypassSwitches: true, Actor: "test"})
	if err != nil {
		t.Fatalf("case 2 Fulfill failed: %v", err)
	}
	if ful2.Status != "delivered" || ful2.Mode != "supplier" || !strings.Contains(ful2.DeliveredContent, "SUP-CODE-9999") {
		t.Fatalf("case 2 expected delivered/supplier with SUP-CODE-9999, got %+v", ful2)
	}
	if supCalls.Load() == 0 {
		t.Fatalf("case 2 expected supplier calls > 0")
	}

	// Case 3: resume with existing supplier slot MUST NOT switch to stock even if new cards are added
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, status, created_at) VALUES (?, 'LOCAL-CARD-3', 'available', ?)`, prodID, nowStr)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-HYB-3', ?, 'b3', 'c3', 45.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord3, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, delivered_content, msg_sent, created_at, updated_at)
		VALUES (?, 'ORD-HYB-3', 'HYB-SKU', 'failed', 'supplier', 'UP-EXISTING-1', '', 0, ?, ?)
	`, ord3, nowStr, nowStr)
	ful3ID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillment_slots (fulfillment_id, order_no, sku_key, slot_index, state, upstream_order_id, content_cipher_or_text, created_at, updated_at)
		VALUES (?, 'ORD-HYB-3', 'HYB-SKU', 1, 'delivered', 'UP-EXISTING-1', 'RECOVERED-UP-CODE', ?, ?)
	`, ful3ID, nowStr, nowStr)

	beforeCalls := supCalls.Load()
	ful3, err := svc.Fulfill(ctx, ord3, FulfillOptions{BypassSwitches: true, ForceRetry: true, Actor: "test"})
	if err != nil {
		t.Fatalf("case 3 Fulfill failed: %v", err)
	}
	if ful3.Mode != "supplier" || !strings.Contains(ful3.DeliveredContent, "RECOVERED-UP-CODE") {
		t.Fatalf("case 3 must keep supplier & recover slot, got %+v", ful3)
	}
	if supCalls.Load() != beforeCalls {
		t.Fatalf("case 3 must not double-buy from supplier")
	}

	// Case 4: lock race fallback — existing rec.Mode='stock' (simulating card consumed between count & lock) with 0 cards left -> falls back to supplier
	_, _ = store.DB.ExecContext(ctx, `DELETE FROM inventory_items WHERE product_id = ?`, prodID)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-HYB-4', ?, 'b4', 'c4', 45.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord4, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, delivered_content, msg_sent, created_at, updated_at)
		VALUES (?, 'ORD-HYB-4', 'HYB-SKU', 'failed', 'stock', '', 0, ?, ?)
	`, ord4, nowStr, nowStr)

	ful4, err := svc.Fulfill(ctx, ord4, FulfillOptions{BypassSwitches: true, ForceRetry: true, Actor: "test"})
	if err != nil {
		t.Fatalf("case 4 Fulfill failed: %v", err)
	}
	if ful4.Status != "delivered" || ful4.Mode != "supplier" || !strings.Contains(ful4.DeliveredContent, "SUP-CODE-9999") {
		t.Fatalf("case 4 expected stock-race fallback to supplier, got %+v", ful4)
	}
}
