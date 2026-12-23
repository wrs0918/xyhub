package suppliers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

func TestMerchantFeedEnrichmentAndDegradation(t *testing.T) {
	var feedStatus atomic.Int32
	feedStatus.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/merchant-feed.xml":
			if st := feedStatus.Load(); st != http.StatusOK {
				w.WriteHeader(int(st))
				_, _ = w.Write([]byte("feed down"))
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss xmlns:g="http://base.google.com/ns/1.0" version="2.0"><channel>
<title>Example Shop</title>
<item>
  <g:id>3</g:id>
  <title>Video Editor Pro 30D</title>
  <link>https://shop.example.test/product/3/video-editor-pro</link>
  <g:image_link>https://shop.example.test/media/product/3</g:image_link>
  <g:product_type>Video Tools</g:product_type>
  <g:price>1.99 USD</g:price>
  <description>Retail fallback desc</description>
</item>
</channel></rss>`))
		case "/api/v1/products":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"services":[
				{
					"service_id":"3",
					"name":"Video Editor Pro 30D",
					"price":1.20,
					"stock":32,
					"type":"account",
					"manual_activation":false,
					"description":"What you get\nPrivate account\n\n🛡 Warranty\n30 days replacement\n\n⚠️ Important\nUse max 2 devices.\nDo not change email."
				},
				{
					"service_id":"17",
					"name":"Design Team Invite",
					"price":0.40,
					"stock":50,
					"type":"activation",
					"requires_activation_email":true,
					"manual_activation":false,
					"description":"Invite on buyer email."
				},
				{
					"service_id":"62",
					"name":"Manual Boost",
					"price":2.85,
					"stock":10,
					"type":"manual_activation",
					"manual_activation":true,
					"description":"Handled manually."
				}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	buildCfg := func(feedPath string) string {
		return `{
			"currency": "USD",
			"fx": 7.1,
			"auth": {"type": "header", "name": "X-API-Key"},
			"catalog": {
				"method": "GET",
				"path": "/api/v1/products",
				"items_path": "services",
				"feed_url": "` + srv.URL + feedPath + `",
				"fields": {
					"sku": "service_id",
					"name": "name",
					"price": "price",
					"stock": "stock",
					"requires_email": "requires_activation_email",
					"delivery_type": "type",
					"description": "description",
					"image_url": "https://shop.example.test/media/product/{sku}"
				}
			}
		}`
	}

	sup := &db.Supplier{
		ID:         101,
		Name:       "ExampleFeedVendor",
		Adapter:    "generic_http",
		BaseURL:    srv.URL,
		APIKey:     "test_key_feed_001",
		ConfigJSON: buildCfg("/merchant-feed.xml"),
		Enabled:    true,
	}
	adp, err := BuildAdapter(sup, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}
	items, err := adp.ListProducts(context.Background())
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}

	p3 := items[0]
	// Live API wholesale price & stock must never be overwritten by feed retail price
	if p3.Price == nil || *p3.Price != 1.20 || p3.PriceCNY == nil || *p3.PriceCNY != 8.52 {
		t.Fatalf("expected API wholesale price 1.20 USD / 8.52 CNY, got price=%v cny=%v", p3.Price, p3.PriceCNY)
	}
	if p3.Stock == nil || *p3.Stock != 32 || p3.InStock == nil || !*p3.InStock {
		t.Fatalf("expected stock=32 in_stock=true, got stock=%v in=%v", p3.Stock, p3.InStock)
	}
	if p3.ImageURL != "https://shop.example.test/media/product/3" {
		t.Fatalf("unexpected ImageURL: %q", p3.ImageURL)
	}
	if p3.ProductURL != "https://shop.example.test/product/3/video-editor-pro" {
		t.Fatalf("unexpected ProductURL: %q", p3.ProductURL)
	}
	if p3.Category != "Video Tools" {
		t.Fatalf("unexpected Category: %q", p3.Category)
	}
	if !strings.Contains(p3.Warranty, "30 days replacement") {
		t.Fatalf("expected warranty extracted, got %q", p3.Warranty)
	}
	if !strings.Contains(p3.DeliveryInstructions, "Use max 2 devices.") {
		t.Fatalf("expected instructions extracted, got %q", p3.DeliveryInstructions)
	}
	if p3.Raw["retail_price"] != "1.99 USD" || p3.Raw["product_url"] != "https://shop.example.test/product/3/video-editor-pro" {
		t.Fatalf("expected retail_price/product_url in Raw, got %+v", p3.Raw)
	}
	if p3.AutoDelivery == nil || !*p3.AutoDelivery {
		t.Fatalf("expected account type AutoDelivery=true, got %v", p3.AutoDelivery)
	}

	p17 := items[1]
	if !p17.RequiresEmail || p17.AutoDelivery == nil || *p17.AutoDelivery {
		t.Fatalf("expected SKU 17 requires_email=true & auto_delivery=false, got %+v", p17)
	}
	p62 := items[2]
	if p62.AutoDelivery == nil || *p62.AutoDelivery {
		t.Fatalf("expected SKU 62 manual_activation auto_delivery=false, got %+v", p62)
	}

	// Degrade gracefully when feed returns HTTP 500
	feedStatus.Store(http.StatusInternalServerError)
	supFail := &db.Supplier{
		ID:         102,
		Name:       "ExampleFeedDown",
		Adapter:    "generic_http",
		BaseURL:    srv.URL,
		APIKey:     "test_key_feed_002",
		ConfigJSON: buildCfg("/merchant-feed.xml?down=1"),
		Enabled:    true,
	}
	adpFail, err := BuildAdapter(supFail, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter fail: %v", err)
	}
	itemsFail, err := adpFail.ListProducts(context.Background())
	if err != nil {
		t.Fatalf("ListProducts should degrade gracefully on feed 500, got err=%v", err)
	}
	if len(itemsFail) != 3 || itemsFail[0].ImageURL != "https://shop.example.test/media/product/3" {
		t.Fatalf("expected image_url template fallback when feed down, got %+v", itemsFail[0])
	}
}

func TestFromCatalogCacheCoalescingAndNotFound(t *testing.T) {
	var catalogCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/products" {
			catalogCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"services":[
				{"service_id":"3","name":"Item Three","price":1.5,"stock":4,"type":"account"},
				{"service_id":"9","name":"Item Nine","price":2.0,"stock":0,"type":"account"}
			]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sup := &db.Supplier{
		ID:      201,
		Name:    "CatalogOnlyVendor",
		Adapter: "generic_http",
		BaseURL: srv.URL,
		APIKey:  "test_key_cache_001",
		ConfigJSON: `{
			"currency": "USD",
			"fx": 7.0,
			"auth": {"type": "header", "name": "X-API-Key"},
			"catalog": {
				"method": "GET",
				"path": "/api/v1/products",
				"items_path": "services",
				"fields": {"sku": "service_id", "name": "name", "price": "price", "stock": "stock", "delivery_type": "type"}
			},
			"product": {"from_catalog": true, "cache_ttl_sec": 10}
		}`,
		Enabled: true,
	}
	adp, err := BuildAdapter(sup, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}
	if !adp.Capabilities().PriceLookup {
		t.Fatalf("expected Capabilities().PriceLookup == true when product.from_catalog=true")
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, gErr := adp.GetProduct(context.Background(), "3")
			if gErr != nil {
				errs <- gErr
				return
			}
			if p.Price == nil || *p.Price != 1.5 || p.Stock == nil || *p.Stock != 4 {
				errs <- errors.New("unexpected product quote")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent GetProduct failed: %v", e)
	}

	// Sequential lookup of OOS item and missing item should also hit the same snapshot cache
	p9, err := adp.GetProduct(context.Background(), "9")
	if err != nil || p9.Stock == nil || *p9.Stock != 0 || p9.InStock == nil || *p9.InStock {
		t.Fatalf("expected OOS SKU 9 stock=0 in_stock=false, got %+v err=%v", p9, err)
	}
	_, err = adp.GetProduct(context.Background(), "999")
	var se *types.SupplierError
	if !errors.As(err, &se) || se.Code != "not_found" {
		t.Fatalf("expected not_found for missing SKU, got %v", err)
	}
	if calls := catalogCalls.Load(); calls != 1 {
		t.Fatalf("expected exactly 1 upstream catalog request via cache/coalescing, got %d", calls)
	}
}

func TestOrderTriStateOmitEmptyApprovalBalanceAnd429Retry(t *testing.T) {
	var (
		mu              sync.Mutex
		lastBody        map[string]any
		lastIdemHeader  string
		retryAttempt    atomic.Int32
		approvalQueried atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/order":
			mu.Lock()
			lastIdemHeader = r.Header.Get("Idempotency-Key")
			lastBody = nil
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
			sku := ContentToText(lastBody["service_id"])
			mu.Unlock()

			switch sku {
			case "instant":
				// No "status" field on instant delivery
				_, _ = w.Write([]byte(`{"success":true,"order_id":"API_1","total_cost":0.5,"products":["user@example.test:pass123"]}`))
			case "activate":
				_, _ = w.Write([]byte(`{"success":true,"order_id":"API_3","total_cost":0.4,"status":"pending_activation","activation_email":"buyer@example.test"}`))
			case "approve":
				_, _ = w.Write([]byte(`{"success":true,"pending_approval":true,"approval_id":"APR_12","status":"pending","expected_total":120.0}`))
			case "poor":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"success":false,"error":"Insufficient balance"}`))
			case "flaky429":
				if retryAttempt.Add(1) == 1 {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"success":false,"error":"Too many requests"}`))
					return
				}
				_, _ = w.Write([]byte(`{"success":true,"order_id":"API_429","total_cost":0.2,"products":["KEY-AFTER-429"]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == "GET" && r.URL.Path == "/api/v1/pending/APR_12":
			approvalQueried.Store(true)
			_, _ = w.Write([]byte(`{"success":true,"approval_id":"APR_12","order_id":"API_12","total_cost":120.0,"products":["BIG-KEY-1"]}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/order/API_3":
			_, _ = w.Write([]byte(`{"success":true,"order":{"order_id":"API_3","service_id":"17","service":"Team Invite","quantity":1,"amount":0.4,"status":"completed","activation_status":"success","activation_email":"buyer@example.test"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/orders":
			if got := r.URL.Query().Get("limit"); got != "200" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"success":false,"error":"limit exceeded: ` + got + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"orders":[{"order_id":"API_9","service_id":"3","service":"Editor Pro","quantity":1,"amount":1.2,"status":"completed","created_at":"2026-12-23 12:00:00"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sup := &db.Supplier{
		ID:      301,
		Name:    "TriStateVendor",
		Adapter: "generic_http",
		BaseURL: srv.URL,
		APIKey:  "test_key_order_001",
		ConfigJSON: `{
			"currency": "USD",
			"fx": 7.1,
			"rate_limit_retries": 2,
			"rate_limit_backoff_ms": 15,
			"auth": {"type": "header", "name": "X-API-Key"},
			"order": {
				"method": "POST",
				"path": "/api/v1/order",
				"idempotency_header": "Idempotency-Key",
				"omit_empty_body": true,
				"body": {
					"service_id": "{upstream_sku}",
					"quantity": "{quantity}",
					"external_order_id": "{idempotency_key}",
					"activation_email": "{param.email}"
				},
				"order_id_path": "order_id",
				"order_id_alt_paths": ["approval_id"],
				"success_path": "success",
				"success_values": ["true"],
				"status_path": "status",
				"pending_values": ["pending", "pending_activation", "queued", "processing"],
				"failed_values": ["cancelled", "canceled", "rejected", "failed", "refunded"],
				"error_path": "error",
				"cost_path": "total_cost",
				"content_path": "products",
				"content_multi_path": "products"
			},
			"order_status": {
				"method": "GET",
				"path": "/api/v1/order/{upstream_order_id}",
				"approval_prefix": "APR_",
				"approval_path": "/api/v1/pending/{upstream_order_id}",
				"order_id_path": "order.order_id",
				"order_id_alt_paths": ["order_id", "approval_id"],
				"success_path": "success",
				"success_values": ["true"],
				"status_path": "order.status",
				"status_alt_paths": ["status"],
				"pending_values": ["pending", "pending_activation", "queued", "processing"],
				"failed_values": ["cancelled", "canceled", "rejected", "failed", "refunded"],
				"error_path": "error",
				"cost_path": "order.amount",
				"content_path": "order.products",
				"content_multi_path": "order.products",
				"content_alt_paths": ["products"],
				"activation_status_path": "order.activation_status",
				"activation_success_email_path": "order.activation_email"
			},
			"order_history": {
				"method": "GET",
				"path": "/api/v1/orders",
				"max_limit": 200,
				"query": {"page": 1, "limit": "{limit}"},
				"items_path": "orders",
				"fields": {"order_id": "order_id", "sku": "service_id", "product_name": "service", "quantity": "quantity", "cost": "amount", "status": "status", "created_at": "created_at"}
			}
		}`,
		Enabled: true,
	}
	adp, err := BuildAdapter(sup, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}
	ctx := context.Background()

	// 1. Instant delivery (no status field) & omit_empty_body drops blank activation_email
	res1, err := adp.Purchase(ctx, types.PurchaseRequest{SKU: "instant", Quantity: 1, IdempotencyKey: "xy-order-1"})
	if err != nil || res1.Status != "delivered" || res1.Content != "user@example.test:pass123" || res1.UpstreamOrderID != "API_1" {
		t.Fatalf("instant purchase unexpected: %+v err=%v", res1, err)
	}
	mu.Lock()
	if _, hasEmail := lastBody["activation_email"]; hasEmail {
		mu.Unlock()
		t.Fatalf("expected empty activation_email omitted, got body=%+v", lastBody)
	}
	if lastIdemHeader != "xy-order-1" || lastBody["external_order_id"] != "xy-order-1" {
		mu.Unlock()
		t.Fatalf("expected header/body idem match, header=%q body=%+v", lastIdemHeader, lastBody)
	}
	mu.Unlock()

	// 2. Async activation -> pending, then LookupOrder returns confirmation text
	res2, err := adp.Purchase(ctx, types.PurchaseRequest{SKU: "activate", Quantity: 1, IdempotencyKey: "xy-order-2", Params: map[string]any{"email": "buyer@example.test"}})
	if err != nil || res2.Status != "pending" || res2.UpstreamOrderID != "API_3" {
		t.Fatalf("activation purchase unexpected: %+v err=%v", res2, err)
	}
	lu2, err := adp.LookupOrder(ctx, "API_3")
	if err != nil || lu2.Status != "delivered" || !strings.Contains(lu2.Content, "buyer@example.test") {
		t.Fatalf("activation lookup unexpected: %+v err=%v", lu2, err)
	}

	// 3. Approval pending -> captures approval_id and LookupOrder routes to approval_path
	res3, err := adp.Purchase(ctx, types.PurchaseRequest{SKU: "approve", Quantity: 1, IdempotencyKey: "xy-order-3"})
	if err != nil || res3.Status != "pending" || res3.UpstreamOrderID != "APR_12" {
		t.Fatalf("approval purchase unexpected: %+v err=%v", res3, err)
	}
	lu3, err := adp.LookupOrder(ctx, "APR_12")
	if err != nil || !approvalQueried.Load() || lu3.Status != "delivered" || lu3.Content != "BIG-KEY-1" {
		t.Fatalf("approval lookup unexpected: %+v err=%v queried=%v", lu3, err, approvalQueried.Load())
	}

	// 4. HTTP 400 Insufficient balance maps to insufficient_balance
	_, err = adp.Purchase(ctx, types.PurchaseRequest{SKU: "poor", Quantity: 1, IdempotencyKey: "xy-order-4"})
	var se *types.SupplierError
	if !errors.As(err, &se) || se.Code != "insufficient_balance" {
		t.Fatalf("expected insufficient_balance on HTTP 400, got %v", err)
	}

	// 5. HTTP 429 retries safely on idempotent POST
	res5, err := adp.Purchase(ctx, types.PurchaseRequest{SKU: "flaky429", Quantity: 1, IdempotencyKey: "xy-order-5"})
	if err != nil || res5.Status != "delivered" || res5.Content != "KEY-AFTER-429" || retryAttempt.Load() != 2 {
		t.Fatalf("expected 429 retry success on attempt 2, got res=%+v err=%v attempts=%d", res5, err, retryAttempt.Load())
	}

	// 6. ListOrders maps service_id/service/amount and clamps limit to max_limit=200
	hist, ok := adp.(OrderHistoryProvider)
	if !ok {
		t.Fatalf("expected OrderHistoryProvider")
	}
	orders, err := hist.ListOrders(ctx, 500)
	if err != nil || len(orders) != 1 {
		t.Fatalf("ListOrders failed: len=%d err=%v", len(orders), err)
	}
	if orders[0].SKU != "3" || orders[0].ProductName != "Editor Pro" || orders[0].Cost == nil || *orders[0].Cost != 1.2 {
		t.Fatalf("unexpected mapped order: %+v", orders[0])
	}
}
