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
