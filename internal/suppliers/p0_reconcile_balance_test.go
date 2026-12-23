package suppliers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/types"
)

func TestReconcileBeforePurchaseRetry_RecoversAndGuardsDoubleBuy(t *testing.T) {
	ctx := context.Background()

	t.Run("RecoversDeliveredFromListOrdersAndLookupWhenStockAndBalanceDepleted", func(t *testing.T) {
		var purchaseCalls, lookupCalls atomic.Int32
		idemKey := MakeSlotIdempotencyKey("ORD-AMB-1", "SKU-1", 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/balance":
				// Balance depleted to 0 by the ambiguous first purchase!
				_ = json.NewEncoder(w).Encode(map[string]any{"balance": 0.0})
			case r.Method == http.MethodGet && r.URL.Path == "/products/UP-1":
				// Last stock item consumed by the ambiguous first purchase!
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "UP-1", "name": "Item", "price": 10.0, "stock": 0, "inStock": false})
			case r.Method == http.MethodGet && r.URL.Path == "/orders":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": []map[string]any{
						{
							"orderId":        "UP-AMB-901",
							"idempotencyKey": idemKey,
							"status":         "completed",
							"cost":           10.0,
						},
					},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/orders/UP-AMB-901":
				lookupCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orderId": "UP-AMB-901",
					"status":  "delivered",
					"key":     "RECOVERED-KEY-901",
					"cost":    10.0,
				})
			case r.Method == http.MethodPost && r.URL.Path == "/orders":
				purchaseCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		sup := &db.Supplier{
			ID:      1,
			Name:    "ReconcileSup",
			Adapter: "generic_http",
			BaseURL: srv.URL,
			Enabled: true,
			ConfigJSON: `{
				"currency": "CNY", "fx": 1, "auth": {"type": "none"},
				"balance": {"path": "/balance", "balance_path": "balance"},
				"product": {"path": "/products/{upstream_sku}"},
				"order": {"method": "POST", "path": "/orders", "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"},
				"order_status": {"method": "GET", "path": "/orders/{upstream_order_id}", "order_id_path": "orderId", "success_path": "status", "success_values": ["delivered", "completed"], "content_path": "key", "cost_path": "cost"},
				"order_history": {"path": "/orders", "items_path": "orders"}
			}`,
		}
		prod := &db.Product{ID: 1, SKUCode: "SKU-1", UpstreamSKU: "UP-1"}

		del, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
			OrderNo:        "ORD-AMB-1",
			AmountCNY:      50.0,
			Quantity:       1,
			IdempotencyKey: idemKey,
			PriorAmbiguous: true,
		}, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
		if err != nil {
			t.Fatalf("expected recovery without error, got: %v", err)
		}
		if del == nil || del.Content != "RECOVERED-KEY-901" || del.UpstreamOrderID != "UP-AMB-901" {
			t.Fatalf("unexpected delivery: %+v", del)
		}
		if purchaseCalls.Load() != 0 {
			t.Fatalf("expected 0 POST /orders calls during reconciliation, got %d", purchaseCalls.Load())
		}
		if lookupCalls.Load() != 1 {
			t.Fatalf("expected 1 LookupOrder call, got %d", lookupCalls.Load())
		}
	})

	t.Run("ListOrdersErrorBlocksPurchaseWithUpstreamReconcileFailed", func(t *testing.T) {
		var purchaseCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/orders" && r.Method == http.MethodGet {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"upstream degraded"}`))
				return
			}
			if r.URL.Path == "/orders" && r.Method == http.MethodPost {
				purchaseCalls.Add(1)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		sup := &db.Supplier{
			ID:      2,
			Name:    "DegradedSup",
			Adapter: "generic_http",
			BaseURL: srv.URL,
			Enabled: true,
			ConfigJSON: `{
				"currency": "CNY", "fx": 1, "auth": {"type": "none"},
				"order": {"method": "POST", "path": "/orders", "content_path": "key"},
				"order_history": {"path": "/orders", "items_path": "orders"}
			}`,
		}
		prod := &db.Product{ID: 2, SKUCode: "SKU-2", UpstreamSKU: "UP-2"}

		_, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
			OrderNo:        "ORD-AMB-2",
			AmountCNY:      50.0,
			Quantity:       1,
			PriorAmbiguous: true,
		}, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
		var se *types.SupplierError
		if !errors.As(err, &se) || se.Code != "upstream_reconcile_failed" || !se.Ambiguous {
			t.Fatalf("expected ambiguous upstream_reconcile_failed error, got: %v", err)
		}
		if purchaseCalls.Load() != 0 {
			t.Fatalf("must NOT call Purchase when ListOrders failed, got %d calls", purchaseCalls.Load())
		}
	})

	t.Run("ListOrdersPendingActivationReturnsPendingDeliveryWithoutRepurchase", func(t *testing.T) {
		var purchaseCalls atomic.Int32
		idemKey := MakeIdempotencyKey("ORD-AMB-3")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/orders" && r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": []map[string]any{
						{"orderId": "UP-PEND-3", "outTradeNo": idemKey, "status": "pending_activation"},
					},
				})
				return
			}
			if r.URL.Path == "/orders" && r.Method == http.MethodPost {
				purchaseCalls.Add(1)
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		sup := &db.Supplier{
			ID:      3,
			Name:    "PendSup",
			Adapter: "generic_http",
			BaseURL: srv.URL,
			Enabled: true,
			ConfigJSON: `{
				"currency": "CNY", "fx": 1, "auth": {"type": "none"},
				"order": {"method": "POST", "path": "/orders", "content_path": "key"},
				"order_history": {"path": "/orders", "items_path": "orders"}
			}`,
		}
		prod := &db.Product{ID: 3, SKUCode: "SKU-3", UpstreamSKU: "UP-3"}

		_, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
			OrderNo:        "ORD-AMB-3",
			AmountCNY:      50.0,
			Quantity:       1,
			IdempotencyKey: idemKey,
			PriorAmbiguous: true,
		}, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
		var se *types.SupplierError
		if !errors.As(err, &se) || se.Code != "pending_delivery" || se.UpstreamOrderID != "UP-PEND-3" || se.RawStatus != "pending_activation" {
			t.Fatalf("expected pending_delivery with UP-PEND-3 & pending_activation, got: %+v (%v)", se, err)
		}
		if purchaseCalls.Load() != 0 {
			t.Fatalf("must NOT re-purchase pending upstream order, got %d calls", purchaseCalls.Load())
		}
	})
}

func TestPreflight_CheckBalance_UpNilCurrencyConversion(t *testing.T) {
	ctx := context.Background()
	var balAmount atomic.Value
	balAmount.Store(1.0) // $1.00 * 7.2 = ¥7.20

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/balance" {
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": balAmount.Load()})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// No product.path configured -> GetProduct returns "unsupported" -> up == nil, uses cost_cny=10.0 from params.
	sup := &db.Supplier{
		ID:      10,
		Name:    "USDSup",
		Adapter: "generic_http",
		BaseURL: srv.URL,
		Enabled: true,
		ConfigJSON: `{
			"currency": "USD", "fx": 7.2, "auth": {"type": "none"},
			"balance": {"path": "/balance", "balance_path": "balance"}
		}`,
	}
	prod := &db.Product{
		ID:                 10,
		SKUCode:            "SKU-USD",
		UpstreamSKU:        "UP-USD",
		SupplierParamsJSON: `{"cost_cny": 10.0}`,
	}
	adapter, err := BuildAdapter(sup, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}

	// $1.00 * 7.2 = ¥7.20 < ¥10.00 -> blocked!
	pf1 := Preflight(ctx, adapter, prod, 30.0, 1, true)
	if pf1.OK || pf1.BlockedReason != "insufficient_balance" {
		t.Fatalf("expected insufficient_balance when converted ¥7.20 < ¥10.00, got %+v", pf1)
	}

	// $0.00 -> blocked!
	balAmount.Store(0.0)
	pf2 := Preflight(ctx, adapter, prod, 30.0, 1, true)
	if pf2.OK || pf2.BlockedReason != "insufficient_balance" {
		t.Fatalf("expected insufficient_balance when balance=0, got %+v", pf2)
	}

	// $2.00 * 7.2 = ¥14.40 >= ¥10.00 -> allowed!
	balAmount.Store(2.0)
	pf3 := Preflight(ctx, adapter, prod, 30.0, 1, true)
	if !pf3.OK {
		t.Fatalf("expected preflight pass when converted ¥14.40 >= ¥10.00, got %+v", pf3)
	}
}

func TestCheckSupplierBalances_7DayRunwayAlertGuardAndRecovery(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	var webhookHits atomic.Int32
	var lastEvent atomic.Value
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		webhookHits.Add(1)
		lastEvent.Store(body["event"])
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer hookSrv.Close()

	_ = store.SetSetting(ctx, "notify_webhook_url", hookSrv.URL)
	_ = store.SetSetting(ctx, "notify_events", "low_stock,fulfillment_failed")

	var balA, balB atomic.Value
	balA.Store(40.0) // 7d spend = ¥140 (¥20/day) -> 2.0 days < 3.0 -> ALERT!
	balB.Store(50.0) // 7d spend = ¥70  (¥10/day) -> 5.0 days >= 3.0 -> OK!

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": balA.Load()})
		case "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": balB.Load()})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	nowStr := db.FormatUTCTime(nowUTC)

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('SupA', 'generic_http', ?, '', '{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/balance","balance_path":"balance"}}', 1, ?, ?)
	`, supSrv.URL+"/a", nowStr, nowStr)
	supAID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('SupB', 'generic_http', ?, '', '{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/balance","balance_path":"balance"}}', 1, ?, ?)
	`, supSrv.URL+"/b", nowStr, nowStr)
	supBID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-bm', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	insertOrderAndFulfill := func(orderNo string, supID int64, costCNY float64, paidAt *string, createdAt string, isHistory int) {
		r, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, buyer_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, 'b', 200, 1, 'shipped', 'live', 'xianyu', ?, ?, ?, ?)
		`, accID, orderNo, isHistory, paidAt, createdAt, createdAt)
		if iErr != nil {
			t.Fatalf("insert order %s: %v", orderNo, iErr)
		}
		oid, _ := r.LastInsertId()
		if _, fErr := store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, supplier_id, cost_cny, created_at, updated_at)
			VALUES (?, ?, 'default', 'delivered', 'supplier', ?, ?, ?, ?)
		`, oid, orderNo, supID, costCNY, createdAt, createdAt); fErr != nil {
			t.Fatalf("insert fulfillment %s: %v", orderNo, fErr)
		}
	}

	recentPaid := db.FormatUTCTime(nowUTC.Add(-2 * 24 * time.Hour))
	oldPaid := db.FormatUTCTime(nowUTC.Add(-10 * 24 * time.Hour))
	// SupA: ¥140 within 7d (plus ¥500 history order & ¥500 >7d old order that MUST be excluded)
	insertOrderAndFulfill("BM-A-1", supAID, 140.0, &recentPaid, recentPaid, 0)
	insertOrderAndFulfill("BM-A-HIST", supAID, 500.0, &recentPaid, recentPaid, 1)
	insertOrderAndFulfill("BM-A-OLD", supAID, 500.0, &oldPaid, oldPaid, 0)
	// SupB: ¥70 within 7d via fallback f.created_at (paid_at NULL)
	insertOrderAndFulfill("BM-B-1", supBID, 70.0, nil, recentPaid, 0)

	notifySvc := notify.NewService(store)
	notifySvc.AllowPrivate = true

	// 1. First check: SupA triggers low-balance alert (2.0d < 3.0d), SupB does not (5.0d >= 3.0d).
	rep1, err := CheckSupplierBalances(ctx, store, notifySvc, nowUTC, WithHTTPClient(supSrv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("CheckSupplierBalances 1: %v", err)
	}
	if rep1.Checked != 2 || rep1.Alerts != 1 || webhookHits.Load() != 1 {
		t.Fatalf("expected checked=2 alerts=1 webhookHits=1, got rep=%+v hits=%d", rep1, webhookHits.Load())
	}
	if lastEvent.Load() != "supplier_low_balance" {
		t.Fatalf("expected event supplier_low_balance, got %v", lastEvent.Load())
	}

	// Verify DB telemetry persisted
	var gotBalA float64
	var gotCurrA, gotStatusA string
	_ = store.Reader().QueryRowContext(ctx, `SELECT last_balance, balance_currency, last_status FROM suppliers WHERE id = ?`, supAID).Scan(&gotBalA, &gotCurrA, &gotStatusA)
	if gotBalA != 40.0 || gotCurrA != "CNY" || gotStatusA != "ok" {
		t.Fatalf("unexpected SupA telemetry: bal=%v curr=%q status=%q", gotBalA, gotCurrA, gotStatusA)
	}

	// 2. Immediate repeat check: AlertGuard suppresses duplicate alert within cooldown.
	rep2, err := CheckSupplierBalances(ctx, store, notifySvc, nowUTC.Add(5*time.Minute), WithHTTPClient(supSrv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("CheckSupplierBalances 2: %v", err)
	}
	if rep2.Alerts != 0 || webhookHits.Load() != 1 {
		t.Fatalf("expected AlertGuard suppression on repeat check, got alerts=%d hits=%d", rep2.Alerts, webhookHits.Load())
	}

	// 3. Top up SupA to ¥100 (5.0 days >= 3.0) -> AlertGuard resets!
	balA.Store(100.0)
	rep3, err := CheckSupplierBalances(ctx, store, notifySvc, nowUTC.Add(6*time.Minute), WithHTTPClient(supSrv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("CheckSupplierBalances 3: %v", err)
	}
	if rep3.Alerts != 0 {
		t.Fatalf("expected 0 alerts after top-up, got %d", rep3.Alerts)
	}

	// 4. Drop SupA again to ¥20 (1.0 day < 3.0) -> fires immediately because AlertGuard was reset!
	balA.Store(20.0)
	rep4, err := CheckSupplierBalances(ctx, store, notifySvc, nowUTC.Add(7*time.Minute), WithHTTPClient(supSrv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("CheckSupplierBalances 4: %v", err)
	}
	if rep4.Alerts != 1 || webhookHits.Load() != 2 {
		t.Fatalf("expected re-armed alert after reset, got alerts=%d hits=%d", rep4.Alerts, webhookHits.Load())
	}
}
