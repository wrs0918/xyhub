package suppliers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

func TestGenericHTTPAdapter_FullLifecycleAndRecovery(t *testing.T) {
	var orderCalls atomic.Int32
	apiKey := "sk_test_secret_1234567890"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad key ` + apiKey + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/balance":
			_, _ = w.Write([]byte(`{"balance": 50.5}`))
		case r.Method == "GET" && r.URL.Path == "/v1/products":
			// Direct array fallback even when catalog.items_path is configured
			_, _ = w.Write([]byte(`[{"id":"sku-1","name":"Demo Key","price":3.0,"stock":10,"inStock":true,"requiresEmailActivation":true,"imageUrl":"https://cdn.example.com/demo.png"}]`))
		case r.Method == "GET" && r.URL.Path == "/v1/products/sku-1":
			_, _ = w.Write([]byte(`{"id":"sku-1","name":"Demo Key","price":3.0,"stock":10,"inStock":true,"requiresEmail":false,"imageUrl":"https://cdn.example.com/demo.png"}`))
		case r.Method == "POST" && r.URL.Path == "/v1/orders":
			orderCalls.Add(1)
			if r.Header.Get("Idempotency-Key") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if qty, ok := body["quantity"].(float64); ok && qty > 1 {
				_, _ = w.Write([]byte(`{"orderId":"ord-multi-1","status":"delivered","amount":6.0,"quantity":2,"deliveredKey":"SINGLE-ONLY","deliveredKeys":["KEY-111","KEY-222"]}`))
				return
			}
			if body["productId"] == "sku-pending" {
				_, _ = w.Write([]byte(`{"orderId":"ord-pend-1","status":"pending","amount":3.0}`))
				return
			}
			_, _ = w.Write([]byte(`{"orderId":"ord-99","status":"delivered","amount":3.0,"deliveredKey":"KEY-AAA-BBB"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/orders/ord-99":
			_, _ = w.Write([]byte(`{"orderId":"ord-99","status":"delivered","amount":3.0,"deliveredKey":"KEY-AAA-BBB"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/orders/ord-pend-1":
			_, _ = w.Write([]byte(`{"orderId":"ord-pend-1","status":"delivered","amount":3.0,"deliveredKey":"KEY-RECOVERED"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfgJSON := `{
		"fx": 7.0,
		"currency": "USD",
		"auth": {"type": "header", "name": "X-API-Key"},
		"balance": {"path": "/balance", "balance_path": "balance"},
		"catalog": {"path": "/products", "items_path": "products"},
		"product": {"path": "/products/{upstream_sku}"},
		"order": {
			"method": "POST",
			"path": "/orders",
			"body": {"productId": "{upstream_sku}", "quantity": "{quantity}"},
			"order_id_path": "orderId",
			"success_path": "status",
			"success_values": ["delivered", "completed"],
			"pending_values": ["pending", "processing"],
			"content_path": "deliveredKey",
			"content_multi_path": "deliveredKeys",
			"cost_path": "amount"
		},
		"order_status": {
			"method": "GET",
			"path": "/orders/{upstream_order_id}",
			"order_id_path": "orderId",
			"success_path": "status",
			"success_values": ["delivered", "completed"],
			"pending_values": ["pending", "processing"],
			"content_path": "deliveredKey",
			"content_multi_path": "deliveredKeys",
			"cost_path": "amount"
		}
	}`

	sup := &db.Supplier{
		ID:         1,
		Name:       "Primary HTTP Supplier",
		Adapter:    "generic_http",
		BaseURL:    srv.URL + "/v1",
		APIKey:     apiKey,
		ConfigJSON: cfgJSON,
		Enabled:    true,
	}
	prod := &db.Product{
		ID:           1,
		SKUCode:      "LOCAL-1",
		Name:         "Demo Key",
		UpstreamSKU:  "sku-1",
		MarginGuard:  true,
		MinProfitCNY: 5.0,
	}

	ctx := context.Background()
	opts := []BuildOption{WithHTTPClient(srv.Client()), WithAllowPrivate(true)}

	// 0. Verify Balance + Catalog fallback & camelCase field auto-detection
	adp, err := BuildAdapter(sup, opts...)
	if err != nil {
		t.Fatalf("build adapter: %v", err)
	}
	bal, err := adp.Balance(ctx)
	if err != nil || !bal.OK || bal.Amount == nil || *bal.Amount != 50.5 {
		t.Fatalf("unexpected balance: %+v err=%v", bal, err)
	}
	items, err := adp.ListProducts(ctx)
	if err != nil || len(items) != 1 || !items[0].RequiresEmail || items[0].ImageURL != "https://cdn.example.com/demo.png" {
		t.Fatalf("unexpected catalog items: %+v err=%v", items, err)
	}

	// 1. DryRun must be zero-spend (POST /orders never called)
	dry := DryRunDelivery(ctx, sup, prod, 30.0, opts...)
	if !dry.OK || dry.Spent || dry.Blocked {
		t.Fatalf("expected dry run pass, got %+v", dry)
	}
	if orderCalls.Load() != 0 {
		t.Fatalf("dry run called POST /orders!")
	}
	if dry.CostCNY == nil || *dry.CostCNY != 21.0 {
		t.Fatalf("expected cost_cny=21.0 (3 USD * 7.0), got %v", dry.CostCNY)
	}
	if dry.MarginCNY == nil || *dry.MarginCNY != 9.0 {
		t.Fatalf("expected margin_cny=9.0, got %v", dry.MarginCNY)
	}

	// 2. Margin guard fail-closed when amount < cost + min_profit (25 < 21 + 5)
	_, err = PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
		OrderNo:   "ord-low-margin",
		AmountCNY: 25.0,
		Quantity:  1,
	}, opts...)
	var se *types.SupplierError
	if !errors.As(err, &se) || se.Code != "price_inversion" {
		t.Fatalf("expected price_inversion error, got %v", err)
	}
	if orderCalls.Load() != 0 {
		t.Fatalf("margin guard failure still called POST /orders!")
	}

	// 3. Real purchase succeeds
	del, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
		OrderNo:   "ord-ok-1",
		AmountCNY: 30.0,
		Quantity:  1,
	}, opts...)
	if err != nil {
		t.Fatalf("purchase failed: %v", err)
	}
	if del.Content != "KEY-AAA-BBB" || del.UpstreamOrderID != "ord-99" {
		t.Fatalf("unexpected delivery: %+v", del)
	}
	if orderCalls.Load() != 1 {
		t.Fatalf("expected 1 POST /orders call, got %d", orderCalls.Load())
	}

	// 4. Recovery via ExistingUpstreamOrderID does NOT re-purchase
	rec, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
		OrderNo:                 "ord-ok-1",
		AmountCNY:               30.0,
		Quantity:                1,
		ExistingUpstreamOrderID: "ord-99",
	}, opts...)
	if err != nil || rec.Content != "KEY-AAA-BBB" {
		t.Fatalf("recovery failed: %+v err=%v", rec, err)
	}
	if orderCalls.Load() != 1 {
		t.Fatalf("recovery re-called POST /orders! count=%d", orderCalls.Load())
	}

	// 5. Pending order recovery via LookupOrder
	pendRes, err := adp.Purchase(ctx, types.PurchaseRequest{
		SKU:            "sku-pending",
		Quantity:       1,
		IdempotencyKey: "idem-pend-1",
	})
	if err != nil || pendRes.Status != "pending" || pendRes.UpstreamOrderID != "ord-pend-1" {
		t.Fatalf("expected pending order, got %+v err=%v", pendRes, err)
	}
	recovered, err := adp.LookupOrder(ctx, "ord-pend-1")
	if err != nil || recovered.Status != "delivered" || recovered.Content != "KEY-RECOVERED" {
		t.Fatalf("pending order lookup failed: %+v err=%v", recovered, err)
	}

	// 6. Multi-quantity purchase prefers content_multi_path
	multiRes, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
		OrderNo:   "ord-multi-1",
		AmountCNY: 60.0,
		Quantity:  2,
	}, opts...)
	if err != nil {
		t.Fatalf("multi-quantity purchase failed: %v", err)
	}
	if multiRes.Content != "KEY-111\nKEY-222" {
		t.Fatalf("expected multi-key content from content_multi_path, got %q", multiRes.Content)
	}
}

func TestGenericHTTPAdapter_TemplatesAndDotPath(t *testing.T) {
	var receivedBody map[string]any
	var receivedAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/product/ITEM-7":
			_, _ = w.Write([]byte(`{"data":{"price":12.5,"stock":5}}`))
		case "/api/order":
			_ = json.NewDecoder(r.Body).Decode(&receivedBody)
			_, _ = w.Write([]byte(`{"code":"0","data":{"order_id":"G-100","cards":["CARD-1"],"cost":12.5}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := `{
		"currency":"CNY",
		"fx":1,
		"auth":{"type":"bearer"},
		"product":{"path":"/api/product/{upstream_sku}","fields":{"price":"data.price","stock":"data.stock"}},
		"order":{
			"method":"POST",
			"path":"/api/order",
			"body":{"sku":"{upstream_sku}","qty":"{quantity}","out_trade_no":"{order_no}","idem":"{idempotency_key}"},
			"success_path":"code",
			"success_values":["0"],
			"content_path":"data.cards",
			"order_id_path":"data.order_id",
			"cost_path":"data.cost"
		}
	}`
	sup := &db.Supplier{
		ID:         2,
		Name:       "GenericVendor",
		Adapter:    "generic_http",
		BaseURL:    srv.URL,
		APIKey:     "tok_generic_98765",
		ConfigJSON: cfg,
		Enabled:    true,
	}
	maxCost := 15.0
	prod := &db.Product{
		ID:           2,
		SKUCode:      "GEN-1",
		UpstreamSKU:  "ITEM-7",
		MarginGuard:  true,
		MinProfitCNY: 2.0,
		MaxCostCNY:   &maxCost,
	}

	del, err := PurchaseForOrder(context.Background(), sup, prod, PurchaseOrderInput{
		OrderNo:   "ord-gen-1",
		AmountCNY: 20.0,
		Quantity:  1,
	}, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("generic purchase failed: %v", err)
	}
	if receivedAuth != "Bearer tok_generic_98765" {
		t.Fatalf("unexpected auth header: %s", receivedAuth)
	}
	if del.Content != "CARD-1" || del.UpstreamOrderID != "G-100" {
		t.Fatalf("unexpected delivery: %+v", del)
	}
	// Verify native int type preserved for "{quantity}"
	if qtyVal, ok := receivedBody["qty"].(float64); !ok || qtyVal != 1 {
		t.Fatalf("expected numeric qty=1, got %T %v", receivedBody["qty"], receivedBody["qty"])
	}
}

func TestSSRFGuardAndFailClosedLookup(t *testing.T) {
	ctx := context.Background()
	cfg := `{"product":{"path":"/products/{upstream_sku}"}}`
	sup := &db.Supplier{
		ID:         3,
		Name:       "Evil",
		Adapter:    "generic_http",
		BaseURL:    "http://169.254.169.254/latest",
		APIKey:     "sk_secret_should_not_leak",
		ConfigJSON: cfg,
		Enabled:    true,
	}
	adapter, err := BuildAdapter(sup)
	if err != nil {
		t.Fatalf("build adapter: %v", err)
	}
	_, err = adapter.GetProduct(ctx, "sku-1")
	var se *types.SupplierError
	if !errors.As(err, &se) || se.Code != "ssrf_blocked" {
		t.Fatalf("expected ssrf_blocked, got %v", err)
	}
	if strings.Contains(se.Message, "sk_secret_should_not_leak") {
		t.Fatalf("secret leaked in error: %s", se.Message)
	}

	// Fail-Closed when upstream returns 500 during preflight
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"db down sk_secret_should_not_leak"}`))
	}))
	defer srv500.Close()

	sup500 := &db.Supplier{
		ID:         4,
		Name:       "Broken",
		Adapter:    "generic_http",
		BaseURL:    srv500.URL,
		APIKey:     "sk_secret_should_not_leak",
		ConfigJSON: cfg,
		Enabled:    true,
	}
	prod := &db.Product{SKUCode: "S1", UpstreamSKU: "u1", MarginGuard: true}
	_, err = PurchaseForOrder(ctx, sup500, prod, PurchaseOrderInput{OrderNo: "o1", AmountCNY: 100}, WithHTTPClient(srv500.Client()), WithAllowPrivate(true))
	if !errors.As(err, &se) || se.Code != "lookup_failed" {
		t.Fatalf("expected fail-closed lookup_failed, got %v", err)
	}
	if strings.Contains(se.Message, "sk_secret_should_not_leak") {
		t.Fatalf("secret leaked in 500 error: %s", se.Message)
	}
}

func TestWebhookSupplier_CallAndSSRF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Dry-Run") != "true" {
			t.Errorf("expected X-Dry-Run header")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"card":{"key":"WH-KEY-888"}},"order_id":"wh-1"}`))
	}))
	defer srv.Close()

	prod := &db.Product{
		SKUCode:              "WH-SKU",
		WebhookURL:           srv.URL,
		WebhookMethod:        "POST",
		WebhookResponseField: "data.card.key",
	}

	// Blocked without allowPrivate
	_, err := CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "o1", AmountCNY: 10})
	var se *types.SupplierError
	if !errors.As(err, &se) || se.Code != "ssrf_blocked" {
		t.Fatalf("expected ssrf_blocked on loopback webhook, got %v", err)
	}

	// Succeeds with allowPrivate
	res, err := CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "o1", AmountCNY: 10, DryRun: true}, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("webhook call failed: %v", err)
	}
	if res.Content != "WH-KEY-888" || res.ExternalOrderID != "wh-1" {
		t.Fatalf("unexpected webhook result: %+v", res)
	}
}

func TestWebhookSupplier_Preserves19DigitOrderID(t *testing.T) {
	const exactOrderNo = "5127635378241018940"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Return unquoted 19-digit numeric order_id in JSON response
		_, _ = w.Write([]byte(`{"content":"KEY-19","order_id":5127635378241018940}`))
	}))
	defer srv.Close()

	prod := &db.Product{
		SKUCode:              "WH-19",
		WebhookURL:           srv.URL,
		WebhookMethod:        "POST",
		WebhookBodyTemplate:  `{"order_no":{order_no},"sku":"{sku_code}"}`,
		WebhookResponseField: "content",
	}

	payload, err := BuildWebhookPayload(prod, WebhookRequest{OrderNo: exactOrderNo, AmountCNY: 39.9})
	if err != nil {
		t.Fatalf("BuildWebhookPayload error: %v", err)
	}
	if got := ContentToText(payload["order_no"]); got != exactOrderNo {
		t.Fatalf("BuildWebhookPayload corrupted 19-digit order_no: got %q, want %q", got, exactOrderNo)
	}

	res, err := CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: exactOrderNo, AmountCNY: 39.9}, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("CallWebhookSupplier error: %v", err)
	}
	if res.ExternalOrderID != exactOrderNo {
		t.Fatalf("CallWebhookSupplier corrupted 19-digit external_order_id: got %q, want %q", res.ExternalOrderID, exactOrderNo)
	}
}

func TestReconcileSupplierOrders_ProdsellerManualOrderUSD(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/orders":
			_, _ = w.Write([]byte(`{
				"orders": [
					{
						"orderId": "ps-manual-zoom-1",
						"productId": "zoom-pro-1m",
						"productName": "Zoom Pro 1 Month Private Account",
						"quantity": 1,
						"amount": 0.95,
						"status": "completed",
						"createdAt": "` + db.FormatUTCTime(db.NowUTC()) + `"
					}
				]
			}`))
		case r.Method == "GET" && r.URL.Path == "/v1/products":
			_, _ = w.Write([]byte(`{
				"products": [
					{"id": "zoom-pro-1m", "name": "Zoom Pro 1 Month Private Account", "price": 0.95, "stock": 25, "inStock": true}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	cfgJSON := `{
		"fx": 7.1,
		"currency": "USD",
		"auth": {"type": "header", "name": "X-API-Key"},
		"catalog": {"path": "/products", "items_path": "products"},
		"order": {"method": "POST", "path": "/orders", "cost_path": "amount"}
	}`
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('Prodseller', 'generic_http', ?, 'sk_test_123456', ?, 1, ?, ?)
	`, srv.URL+"/v1", cfgJSON, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-1', 'Seller', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, created_at, updated_at)
		VALUES ('ZOOM-1M', 'Zoom Pro 1个月独享账号', 'supplier', ?, 'zoom-pro-1m', ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_nick, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, '5127635378241018940', ?, 'Zoom Pro 1个月独享账号', '传播幸福者', 39.90, 1, 'shipped', 'xianyu', ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	sup := &db.Supplier{
		ID:         supID,
		Name:       "Prodseller",
		Adapter:    "generic_http",
		BaseURL:    srv.URL + "/v1",
		APIKey:     "sk_test_123456",
		ConfigJSON: cfgJSON,
		Enabled:    true,
	}

	rec, err := ReconcileSupplierOrders(ctx, store, sup, 0, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("ReconcileSupplierOrders error: %v", err)
	}
	if rec.OrdersReconciled != 1 || rec.ProductsUpdated != 1 {
		t.Fatalf("unexpected reconcile summary: %+v", rec)
	}
	// $0.95 * 7.1 = 6.745 -> rounded to 6.75 CNY
	var costCNY float64
	var extID string
	if err := store.DB.QueryRowContext(ctx, `SELECT cost_cny, external_order_id FROM fulfillments WHERE order_id = ?`, orderID).Scan(&costCNY, &extID); err != nil {
		t.Fatalf("query reconciled fulfillment: %v", err)
	}
	if costCNY != 6.75 || extID != "ps-manual-zoom-1" {
		t.Fatalf("reconciled fulfillment = (cost=%v, ext=%q), want (6.75, 'ps-manual-zoom-1')", costCNY, extID)
	}

	var prodCost float64
	if err := store.DB.QueryRowContext(ctx, `SELECT upstream_cost_cny FROM products WHERE id = ?`, prodID).Scan(&prodCost); err != nil || prodCost != 6.75 {
		t.Fatalf("products.upstream_cost_cny = %v (err=%v), want 6.75", prodCost, err)
	}

	// Idempotent second run: order already has cost_cny > 0, so 0 new reconciliations.
	rec2, err := ReconcileSupplierOrders(ctx, store, sup, 0, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil || rec2.OrdersReconciled != 0 {
		t.Fatalf("second reconcile = (%+v, %v), want 0 new reconciliations", rec2, err)
	}
}

func TestGenericHTTP_NestedSecretRedactionAndWrappedProduct(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/products":
			_, _ = w.Write([]byte(`{
				"products": [{
					"id": "p-nested",
					"name": "Nested Secret Product",
					"price": 19.9,
					"stock": 5,
					"inStock": true,
					"nested": {
						"api_key": "top-secret-nested-key",
						"secretToken": "top-secret-nested-tok",
						"items": [{"password": "nested-array-password", "ok": "visible"}],
						"note": "Authorization: Bearer sk-nested-inline-secret"
					}
				}]
			}`))
		case "/products/p-nested":
			_, _ = w.Write([]byte(`{
				"product": {
					"id": "p-nested",
					"name": "Wrapped Detail Product",
					"price": 21.5,
					"stock": 7,
					"inStock": true,
					"meta": {"cookie": "session=supersecretcookie", "region": "Global"}
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sup := &db.Supplier{
		ID:      99,
		Name:    "SecVendor",
		Adapter: "generic_http",
		BaseURL: srv.URL,
		APIKey:  "sup-key-99",
		ConfigJSON: `{
			"currency": "CNY",
			"catalog": {"path": "/products", "items_path": "products"},
			"product": {"path": "/products/{upstream_sku}"}
		}`,
		Enabled: true,
	}
	adapter, err := BuildAdapter(sup, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}

	items, err := adapter.ListProducts(context.Background())
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 catalog item, got %d", len(items))
	}
	rawJSON, _ := json.Marshal(items[0].Raw)
	rawStr := string(rawJSON)
	for _, leak := range []string{"top-secret-nested-key", "top-secret-nested-tok", "nested-array-password", "sk-nested-inline-secret"} {
		if strings.Contains(rawStr, leak) {
			t.Fatalf("catalog Raw leaked nested secret %q: %s", leak, rawStr)
		}
	}
	if !strings.Contains(rawStr, "visible") {
		t.Fatalf("expected non-secret nested value to be preserved: %s", rawStr)
	}

	// Wrapped {"product": {...}} detail unwraps price/name/stock and strips nested cookie
	det, err := adapter.GetProduct(context.Background(), "p-nested")
	if err != nil {
		t.Fatalf("GetProduct: %v", err)
	}
	if det.Name != "Wrapped Detail Product" || det.Price == nil || *det.Price != 21.5 || det.Stock == nil || *det.Stock != 7 {
		t.Fatalf("GetProduct failed to unwrap product wrapper: %+v", det)
	}
	detRaw, _ := json.Marshal(det.Raw)
	if strings.Contains(string(detRaw), "supersecretcookie") {
		t.Fatalf("GetProduct Raw leaked nested cookie: %s", string(detRaw))
	}
}

func TestWebhookDoubleBracesAndDryRunPreviewPlaceholders(t *testing.T) {
	prod := &db.Product{
		SKUCode:             "SKU-WH-DBL",
		WebhookBodyTemplate: `{"order_no":"{{order_no}}","sku":"{sku_code}","amount":{{amount_cny}},"qty":{quantity}}`,
	}
	payload, err := BuildWebhookPayload(prod, WebhookRequest{
		OrderNo:   "ORD-9988",
		AmountCNY: 29.5,
		Quantity:  2,
	})
	if err != nil {
		t.Fatalf("BuildWebhookPayload: %v", err)
	}
	if payload["order_no"] != "ORD-9988" || payload["sku"] != "SKU-WH-DBL" {
		t.Fatalf("double/single brace substitution failed: %+v", payload)
	}

	rendered := RenderDryRunPreview("您的兑换码：{{codes}}，订单号：{{order_no}}，数量：{quantity}", "SAMPLE-CODE-1")
	if strings.Contains(rendered, "{{") || strings.Contains(rendered, "{quantity}") {
		t.Fatalf("RenderDryRunPreview left unexpanded placeholders: %q", rendered)
	}
	if !strings.Contains(rendered, "SAMPLE-CODE-1") || !strings.Contains(rendered, "DRYRUN-ORDER-001") {
		t.Fatalf("RenderDryRunPreview missing expanded values: %q", rendered)
	}
}

func TestGenericHTTPMapProductNestedDeliveryObject(t *testing.T) {
	sup := &db.Supplier{
		ID:         7,
		Name:       "NestedDeliveryVendor",
		Adapter:    "generic_http",
		BaseURL:    "https://example.com/v1",
		ConfigJSON: `{"currency":"USD","fx":7.1}`,
	}
	adp, err := BuildAdapter(sup)
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}
	ga := adp.(*GenericHTTPAdapter)

	instantItem := map[string]any{
		"id":                         "p1",
		"name":                       "Instant Item",
		"price":                      0.25,
		"inStock":                    true,
		"delivery":                   map[string]any{"type": "instant"},
		"requiresEmailActivation":    false,
		"requiresSupplierActivation": false,
	}
	p1 := ga.mapProduct(instantItem, nil, "")
	if p1.DeliveryType != "instant" || p1.AutoDelivery == nil || !*p1.AutoDelivery {
		t.Fatalf("expected DeliveryType=instant and AutoDelivery=true, got %+v", p1)
	}

	manualItem := map[string]any{
		"id":                         "p2",
		"name":                       "Email Activation Item",
		"price":                      0.60,
		"inStock":                    true,
		"delivery":                   map[string]any{"type": "instant"},
		"requiresEmailActivation":    true,
		"requiresSupplierActivation": false,
		"activationPrompt":           "Provide buyer email",
	}
	p2 := ga.mapProduct(manualItem, nil, "")
	if p2.DeliveryType != "instant" || p2.AutoDelivery == nil || *p2.AutoDelivery {
		t.Fatalf("expected AutoDelivery=false when requiresEmailActivation=true, got %+v", p2)
	}
	if p2.DeliveryInstructions != "Provide buyer email" {
		t.Fatalf("expected activationPrompt extracted, got %q", p2.DeliveryInstructions)
	}
}
