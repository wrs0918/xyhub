package suppliers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

func TestSupplierHTTP_SharedConnectionPoolReuseAndConfig(t *testing.T) {
	// Verify transport pool configuration parameters
	for name, tr := range map[string]*http.Transport{
		"public":  sharedPublicTransport,
		"private": sharedPrivateTransport,
	} {
		if tr.MaxIdleConns != 128 {
			t.Fatalf("%s transport MaxIdleConns=%d, want 128", name, tr.MaxIdleConns)
		}
		if tr.MaxIdleConnsPerHost != 32 {
			t.Fatalf("%s transport MaxIdleConnsPerHost=%d, want 32", name, tr.MaxIdleConnsPerHost)
		}
		if tr.IdleConnTimeout != 90*time.Second {
			t.Fatalf("%s transport IdleConnTimeout=%v, want 90s", name, tr.IdleConnTimeout)
		}
	}

	var newConns atomic.Int32
	var reqCount atomic.Int32

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/products/SKU-POOL":
			// Include extra payload bytes to exercise full body reading + draining for keep-alive reuse
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "SKU-POOL",
				"name":    "Pooled Product",
				"price":   1.50,
				"stock":   999,
				"inStock": true,
			})
		case "/v1/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orderId": fmt.Sprintf("UP-POOL-%d", n),
				"status":  "delivered",
				"key":     fmt.Sprintf("POOL-KEY-%d", n),
				"cost":    1.50,
			})
		case "/webhook":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                true,
				"external_order_id": fmt.Sprintf("WH-POOL-%d", n),
				"content":           fmt.Sprintf("WH-KEY-%d", n),
				"cost_cny":          1.50,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	sup := &db.Supplier{
		ID:      101,
		Name:    "PooledVendor",
		Adapter: "generic_http",
		BaseURL: srv.URL + "/v1",
		APIKey:  "pool_key_12345678",
		ConfigJSON: `{
			"currency": "CNY",
			"fx": 1,
			"auth": {"type": "bearer"},
			"product": {"path": "/products/{upstream_sku}"},
			"order": {
				"method": "POST",
				"path": "/orders",
				"body": {"sku": "{upstream_sku}", "quantity": "{quantity}"},
				"order_id_path": "orderId",
				"content_path": "key",
				"cost_path": "cost"
			}
		}`,
		Enabled: true,
	}
	prod := &db.Product{
		ID:          201,
		SKUCode:     "POOL-LOCAL",
		Name:        "Pooled Product",
		UpstreamSKU: "SKU-POOL",
		WebhookURL:  srv.URL + "/webhook",
	}

	ctx := context.Background()
	// IMPORTANT: Do NOT pass WithHTTPClient — exercise the production sharedSafeHTTPClient(true) pool!
	opts := []BuildOption{WithAllowPrivate(true)}

	// 1. Sequential 10 PurchaseForOrder (20 HTTP requests) + 5 CallWebhookSupplier (5 HTTP requests) = 25 HTTP calls.
	// Every single call builds a fresh adapter, yet ALL 25 requests MUST reuse 1 single pooled TCP connection!
	for i := 0; i < 10; i++ {
		del, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
			OrderNo:   fmt.Sprintf("ORD-SEQ-%d", i),
			AmountCNY: 10.0,
			Quantity:  1,
		}, opts...)
		if err != nil || del == nil || del.Content == "" {
			t.Fatalf("sequential PurchaseForOrder #%d failed: del=%+v err=%v", i, del, err)
		}
	}
	for i := 0; i < 5; i++ {
		wh, err := CallWebhookSupplier(ctx, prod, WebhookRequest{
			OrderNo:   fmt.Sprintf("ORD-WH-SEQ-%d", i),
			AmountCNY: 10.0,
			Quantity:  1,
		}, opts...)
		if err != nil || wh == nil || wh.Content == "" {
			t.Fatalf("sequential CallWebhookSupplier #%d failed: wh=%+v err=%v", i, wh, err)
		}
	}
	if reqCount.Load() != 25 {
		t.Fatalf("expected 25 HTTP requests, got %d", reqCount.Load())
	}
	if gotConns := newConns.Load(); gotConns != 1 {
		t.Fatalf("CONNECTION POOL LEAK: expected exact 1 TCP connection reused across 25 sequential requests, got %d", gotConns)
	}

	// 2. Verify SSRF isolation: public transport (allowPrivate=false) STILL blocks loopback even after private pool warmed a connection!
	_, ssrfErr := CallWebhookSupplier(ctx, prod, WebhookRequest{OrderNo: "SSRF-CHECK", AmountCNY: 10})
	var se *types.SupplierError
	if !errors.As(ssrfErr, &se) || se.Code != "ssrf_blocked" {
		t.Fatalf("expected public transport to block loopback SSRF, got %v", ssrfErr)
	}

	// 3. Concurrent 24-goroutine burst under -race
	var wg sync.WaitGroup
	wg.Add(24)
	for g := 0; g < 24; g++ {
		idx := g
		go func() {
			defer wg.Done()
			del, err := PurchaseForOrder(ctx, sup, prod, PurchaseOrderInput{
				OrderNo:   fmt.Sprintf("ORD-CONC-%d", idx),
				AmountCNY: 10.0,
				Quantity:  1,
			}, opts...)
			if err != nil || del == nil || del.Content == "" {
				t.Errorf("concurrent PurchaseForOrder #%d failed: %v", idx, err)
			}
		}()
	}
	wg.Wait()
}
