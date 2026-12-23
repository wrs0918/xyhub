package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/mcp"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/watchdog"
)

func TestP2Challenger_ChannelSSRFValidationBypass(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. POST /api/channels with "***" anywhere in an SSRF URL must still be rejected (400).
	for _, badCfg := range []map[string]any{
		{"outbound_webhook_url": "http://169.254.169.254/latest/meta-data?x=***"},
		{"outbound_webhook_url": "http://127.0.0.1:8080/hook#***"},
		{"base_url": "http://169.254.169.254/api"},
	} {
		rec := doJSON(t, router, http.MethodPost, "/api/channels", map[string]any{
			"code":   "ssrf-bypass",
			"name":   "SSRF Bypass",
			"kind":   "digiseller",
			"config": badCfg,
		}, authHdr)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 rejecting SSRF config %+v, got %d: %s", badCfg, rec.Code, rec.Body.String())
		}
	}

	// 2. PATCH /api/channels/{id} changing outbound_webhook_url to an SSRF URL containing "***" must also be rejected (400).
	createRec := doJSON(t, router, http.MethodPost, "/api/channels", map[string]any{
		"code":   "legit-ch",
		"name":   "Legit Channel",
		"kind":   "inbound",
		"config": map[string]any{"outbound_webhook_url": "https://93.184.216.34/hook?token=secret123"},
	}, authHdr)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create legit channel = %d: %s", createRec.Code, createRec.Body.String())
	}
	var ch struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &ch)

	patchRec := doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/channels/%d", ch.ID), map[string]any{
		"config": map[string]any{
			"outbound_webhook_url": "http://127.0.0.1:9000/internal?token=***",
		},
	}, authHdr)
	if patchRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting SSRF PATCH with ***, got %d: %s", patchRec.Code, patchRec.Body.String())
	}
}

func TestP2Challenger_WatchdogProbeOnlyMustNotTriggerOutboundSync(t *testing.T) {
	srv, _, cfg := setupTestServer(t)
	ctx := context.Background()

	var outboundCalls atomic.Int32
	mockWebhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outboundCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer mockWebhook.Close()

	mockSup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"sku-1","name":"SupProd","price":10.0,"stock":5,"inStock":true}`))
	}))
	defer mockSup.Close()

	srv.SupplierOpts = append(srv.SupplierOpts, suppliers.WithAllowPrivate(true))
	srv.Watchdog.SupplierOpts = srv.SupplierOpts
	srv.ChannelSyncOpts = []channels.OutboundSyncOptions{{
		HTTPClient:   mockWebhook.Client(),
		AllowPrivate: true,
	}}

	nowStr := db.FormatUTCTime(db.NowUTC())
	supRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('SupProbe', 'generic_http', ?, 'k', '{"allow_private_network":true,"currency":"CNY","product":{"path":"/prod/{upstream_sku}"}}', 1, ?, ?)
	`, mockSup.URL, nowStr, nowStr)
	supID, _ := supRes.LastInsertId()

	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('PROBE-SKU', 'Probe Product', 30.0, 'supplier', ?, 'sku-1', 1, ?, ?)
	`, supID, nowStr, nowStr)

	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, config_json, created_at, updated_at)
		VALUES ('probe-wh', 'Probe WH', 'inbound', 1, ?, ?, ?)
	`, fmt.Sprintf(`{"outbound_webhook_url":"%s/sync","outbound_map":{"PROBE-SKU":"ext-1"}}`, mockWebhook.URL), nowStr, nowStr)

	// Wire MCP handler identically to cmd/xyhub/main.go (sharing srv.Watchdog).
	mcpHandler := mcp.NewHandlerWithOptions(cfg, srv.Store, &mcp.HandlerOptions{
		FulfillSvc:   srv.FulfillSvc,
		ConnMgr:      srv.ConnMgr,
		RiskGuard:    srv.RiskGuard,
		Watchdog:     srv.Watchdog,
		NotifySvc:    srv.NotifySvc,
		SupplierOpts: srv.SupplierOpts,
	})

	rpcBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_watchdog","arguments":{"action":"run","dry_run":true}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(rpcBody))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	rec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("MCP run_watchdog dry_run=true HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// Also verify direct ProbeOnly watchdog call.
	if _, err := srv.Watchdog.RunOnceWithOptions(ctx, watchdog.RunOptions{ProbeOnly: true}); err != nil {
		t.Fatalf("RunOnceWithOptions ProbeOnly: %v", err)
	}
	channels.FlushOutboundSync()

	if outboundCalls.Load() != 0 {
		t.Fatalf("ProbeOnly / dry_run=true watchdog MUST NOT trigger live outbound channel sync, got %d calls", outboundCalls.Load())
	}
}

func TestP2Challenger_TestDeliveryLocalCardShortcut(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	var upstreamCalled atomic.Bool
	mockSup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled.Store(true)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer mockSup.Close()
	srv.SupplierOpts = append(srv.SupplierOpts, suppliers.WithAllowPrivate(true))

	nowStr := db.FormatUTCTime(db.NowUTC())
	supRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('SupLocalFirst', 'generic_http', ?, 'k', '{"allow_private_network":true,"currency":"CNY","product":{"path":"/prod/{upstream_sku}"}}', 1, ?, ?)
	`, mockSup.URL, nowStr, nowStr)
	supID, _ := supRes.LastInsertId()

	prodRec := doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "HYBRID-LOCAL-1",
		"name":              "Hybrid Local First",
		"default_price_cny": 30.0,
		"delivery_mode":     "supplier",
		"delivery_method":   "auto",
		"supplier_id":       supID,
		"upstream_sku":      "sku-1",
	}, authHdr)
	if prodRec.Code != http.StatusOK {
		t.Fatalf("create product = %d: %s", prodRec.Code, prodRec.Body.String())
	}
	var prod struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(prodRec.Body.Bytes(), &prod)

	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, status, created_at)
		VALUES (?, 'LOCAL-CARD-ABC', 'available', ?)
	`, prod.ID, nowStr)

	tdRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/test-delivery", prod.ID), map[string]any{
		"amount_cny": 30.0,
	}, authHdr)
	if tdRec.Code != http.StatusOK {
		t.Fatalf("test-delivery = %d: %s", tdRec.Code, tdRec.Body.String())
	}
	var td struct {
		OK        bool   `json:"ok"`
		Mode      string `json:"mode"`
		Spent     bool   `json:"spent"`
		Available int    `json:"available"`
	}
	_ = json.Unmarshal(tdRec.Body.Bytes(), &td)
	if !td.OK || td.Mode != "stock" || td.Spent || td.Available != 1 {
		t.Fatalf("expected local card shortcut mode='stock' available=1, got %s", tdRec.Body.String())
	}
	if upstreamCalled.Load() {
		t.Fatalf("upstream supplier must NOT be called when local cards are available")
	}
}
