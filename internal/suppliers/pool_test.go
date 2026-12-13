package suppliers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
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

type errReadCloser struct{}

func (errReadCloser) Read([]byte) (int, error) { return 0, errors.New("stream reset by peer") }
func (errReadCloser) Close() error             { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCallWebhookSupplier_AmbiguousOnBodyReadErrorAnd5xx(t *testing.T) {
	prod := &db.Product{
		ID:         301,
		SKUCode:    "WH-AMB",
		Name:       "Webhook Ambiguous Test",
		WebhookURL: "http://127.0.0.1:9999/webhook",
	}

	// 1. Body read error with DryRun=false => Ambiguous=true
	readErrClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       errReadCloser{},
				Header:     make(http.Header),
			}, nil
		}),
	}
	_, err := CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "ORD-READ-1", DryRun: false},
		WithHTTPClient(readErrClient), WithAllowPrivate(true))
	var se *types.SupplierError
	if !errors.As(err, &se) || se.Code != "network" || !se.Ambiguous {
		t.Fatalf("expected Ambiguous=true network error on body read failure (DryRun=false), got %#v", err)
	}

	// 2. Body read error with DryRun=true => Ambiguous=false
	se = nil
	_, err = CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "ORD-READ-2", DryRun: true},
		WithHTTPClient(readErrClient), WithAllowPrivate(true))
	if !errors.As(err, &se) || se.Code != "network" || se.Ambiguous {
		t.Fatalf("expected Ambiguous=false network error on body read failure (DryRun=true), got %#v", err)
	}

	// 3. HTTP 502 with DryRun=false => Ambiguous=true; HTTP 400 => Ambiguous=false
	statusClient := func(code int) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: code,
					Body:       io.NopCloser(http.NoBody),
					Header:     make(http.Header),
				}, nil
			}),
		}
	}
	se = nil
	_, err = CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "ORD-502", DryRun: false},
		WithHTTPClient(statusClient(http.StatusBadGateway)), WithAllowPrivate(true))
	if !errors.As(err, &se) || se.StatusCode != 502 || !se.Ambiguous {
		t.Fatalf("expected Ambiguous=true on HTTP 502 (DryRun=false), got %#v", err)
	}

	se = nil
	_, err = CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "ORD-502-DRY", DryRun: true},
		WithHTTPClient(statusClient(http.StatusBadGateway)), WithAllowPrivate(true))
	if !errors.As(err, &se) || se.StatusCode != 502 || se.Ambiguous {
		t.Fatalf("expected Ambiguous=false on HTTP 502 (DryRun=true), got %#v", err)
	}

	se = nil
	_, err = CallWebhookSupplier(context.Background(), prod, WebhookRequest{OrderNo: "ORD-400", DryRun: false},
		WithHTTPClient(statusClient(http.StatusBadRequest)), WithAllowPrivate(true))
	if !errors.As(err, &se) || se.StatusCode != 400 || se.Ambiguous {
		t.Fatalf("expected Ambiguous=false on HTTP 400, got %#v", err)
	}
}

func TestSupplierTransport_BlocksFQDNMetadataTrailingDot(t *testing.T) {
	tr := newPooledSupplierTransport(false)
	for _, host := range []string{
		"metadata.google.internal.:80",
		"METADATA.GOOGLE.INTERNAL..:80",
		"metadata.:80",
		"instance-data.:80",
	} {
		_, err := tr.DialContext(context.Background(), "tcp", host)
		if !errors.Is(err, security.ErrSSRFBlocked) {
			t.Fatalf("expected ErrSSRFBlocked for %q, got %v", host, err)
		}
	}
}
