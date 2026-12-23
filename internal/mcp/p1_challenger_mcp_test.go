package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/mcp"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestP1Challenger_IntranetBoundaryVectors(t *testing.T) {
	h, cfg := setupMCP(t)
	pingBody := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}

	blocked := []struct {
		name    string
		addr    string
		headers map[string]string
	}{
		{"ipv4_mapped_ipv6_203_bracketed", "[::ffff:203.0.113.1]:44321", nil},
		{"ipv4_mapped_ipv6_203_noport", "::ffff:203.0.113.1", nil},
		{"ipv4_mapped_ipv6_cgnat", "[::ffff:100.64.0.1]:44321", nil},
		{"cgnat_100_64_0_1", "100.64.0.1:1234", nil},
		{"cgnat_100_127_255_254", "100.127.255.254:1234", nil},
		{"cgnat_adjacent_low_public", "100.63.255.254:1234", nil},
		{"cgnat_adjacent_high_public", "100.128.0.1:1234", nil},
		{"untrusted_proxy_xff_spoof", "203.0.113.1:1234", map[string]string{"X-Forwarded-For": "127.0.0.1, 10.0.0.1"}},
		{"untrusted_proxy_xri_spoof", "100.64.0.1:1234", map[string]string{"X-Real-IP": "127.0.0.1"}},
		{"trusted_proxy_xff_mapped_203", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "127.0.0.1, ::ffff:203.0.113.1"}},
		{"trusted_proxy_xri_mapped_203", "127.0.0.1:1234", map[string]string{"X-Real-IP": "::ffff:203.0.113.1"}},
		{"trusted_proxy_xff_cgnat", "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "10.0.0.1, 100.64.0.1"}},
	}
	for _, tc := range blocked {
		rec := postRPCFromAddr(t, h, cfg.APIToken, tc.addr, tc.headers, pingBody)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s (%s): got HTTP %d, want 403; body=%s", tc.name, tc.addr, rec.Code, rec.Body.String())
		}
	}

	// Empty TrustedProxies ("none") disables trusting proxy headers even from 127.0.0.1
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	noProxyCfg := config.DefaultSettings()
	noProxyCfg.APIToken = cfg.APIToken
	noProxyCfg.TrustedProxies = "none"
	hNoProxy := mcp.NewHandler(noProxyCfg, store, fulfillment.NewService(store), nil, nil)
	rec := postRPCFromAddr(t, hNoProxy, cfg.APIToken, "127.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.1"}, pingBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("TrustedProxies=none should ignore XFF from 127.0.0.1, got %d", rec.Code)
	}
}

func TestP1Challenger_ManageItemImagePathSymlinkAndTraversal(t *testing.T) {
	dataDir := t.TempDir()
	uploadsDir := filepath.Join(dataDir, "uploads")
	outsideDir := t.TempDir()
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsideSecret, []byte("SECRET_BYTES"), 0o644); err != nil {
		t.Fatalf("write outside secret: %v", err)
	}
	// Symlink file escaping uploadsDir
	if err := os.Symlink(outsideSecret, filepath.Join(uploadsDir, "evil_link.png")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	// Symlink directory escaping uploadsDir
	if err := os.Symlink(outsideDir, filepath.Join(uploadsDir, "evil_dir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}

	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	cfg.DataDir = dataDir
	h := mcp.NewHandler(cfg, store, fulfillment.NewService(store), nil, nil)

	ctx := context.Background()
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('80001', '80001', 'unb=80001', 'personal', 1, 'online')`)
	accID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, item_id, title, price_cny, status) VALUES (?, '4123456789012345678', '测试', 10, 'online')`, accID)

	badPaths := []string{
		"/uploads/evil_link.png",
		"/uploads/evil_dir/secret.png",
		"/uploads/sub/../../secret.png",
		"/uploads/..\\..\\secret.png",
		"/uploads/bad\x00.png",
		"/listing_images/../uploads/ok.png",
		"/uploads/",
		"file:///etc/passwd",
		"http://[::ffff:127.0.0.1]/x.png",
		"http://100.64.0.1/x.png",
	}
	for _, p := range badPaths {
		errMsg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_item", map[string]any{
			"action":      "edit",
			"item_id":     "4123456789012345678",
			"image_paths": []string{p},
		})
		if errMsg == "" {
			t.Fatalf("manage_item edit allowed unsafe image_path %q", p)
		}
	}
}

func TestP1Challenger_19DigitIDPrecisionAcrossTools(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('80002', '80002', 'unb=80002', 'personal', 1, 'online')`)
	accID, _ := res.LastInsertId()

	const id19Str = "4123456789012345678"
	const id19Int int64 = 4123456789012345678
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, item_id, title, price_cny, status) VALUES (?, ?, '19位商品', 19.9, 'online')`, accID, id19Str)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (id, account_id, order_no, item_title, amount, status) VALUES (?, ?, ?, '19位订单', 19.9, 'paid')`, id19Int, accID, id19Str)

	// 1. manage_item edit with unquoted 19-digit JSON number item_id
	rawItemRPC := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"manage_item","arguments":{"action":"edit","item_id":4123456789012345678,"price_cny":25.0}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(rawItemRPC))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), id19Str) {
		t.Fatalf("manage_item failed to preserve 19-digit item_id: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. fulfill_order with unquoted 19-digit order_id
	rawOrdRPC := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fulfill_order","arguments":{"order_id":4123456789012345678}}}`
	req2 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(rawOrdRPC))
	req2.RemoteAddr = "127.0.0.1:12345"
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), id19Str) {
		t.Fatalf("fulfill_order failed to preserve 19-digit order_id: code=%d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestP1Challenger_RateLimitExactBoundaryAndConcurrency(t *testing.T) {
	// Exact 15 high-impact + 45 non-high-impact = 60 total boundary via HTTP
	h, cfg := setupMCP(t)
	ip := "10.20.30.40:5555"

	for i := 0; i < 15; i++ {
		rec := postRPCFromAddr(t, h, cfg.APIToken, ip, nil, map[string]any{
			"jsonrpc": "2.0",
			"id":      i + 1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "send_message",
				"arguments": map[string]any{"account_id": 1, "conversation_id": "c1", "receiver_id": "u1", "content": "hi", "dry_run": false},
			},
		})
		if strings.Contains(rec.Body.String(), "-32029") {
			t.Fatalf("call %d/15 unexpectedly rate-limited: %s", i+1, rec.Body.String())
		}
	}
	// 16th live high-impact call must fail with -32029
	rec16 := postRPCFromAddr(t, h, cfg.APIToken, ip, nil, map[string]any{
		"jsonrpc": "2.0",
		"id":      16,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "send_message",
			"arguments": map[string]any{"account_id": 1, "conversation_id": "c1", "receiver_id": "u1", "content": "hi", "dry_run": false},
		},
	})
	if !strings.Contains(rec16.Body.String(), "-32029") {
		t.Fatalf("16th live high-impact call must hit -32029, got: %s", rec16.Body.String())
	}

	// Remaining 45 read-only calls (15 successful calls counted toward 60 global; rejected call did NOT increment globalHits)
	for i := 0; i < 45; i++ {
		rec := postRPCFromAddr(t, h, cfg.APIToken, ip, nil, map[string]any{
			"jsonrpc": "2.0",
			"id":      100 + i,
			"method":  "tools/call",
			"params":  map[string]any{"name": "system_status", "arguments": map[string]any{}},
		})
		if strings.Contains(rec.Body.String(), "-32029") {
			t.Fatalf("global call %d/60 unexpectedly rate-limited: %s", 15+i+1, rec.Body.String())
		}
	}
	// 61st global call must hit -32029
	rec61 := postRPCFromAddr(t, h, cfg.APIToken, ip, nil, map[string]any{
		"jsonrpc": "2.0",
		"id":      161,
		"method":  "tools/call",
		"params":  map[string]any{"name": "system_status", "arguments": map[string]any{}},
	})
	if !strings.Contains(rec61.Body.String(), "-32029") {
		t.Fatalf("61st global call must hit -32029, got: %s", rec61.Body.String())
	}

	// Concurrency check on MCPRateLimiter: 50 goroutines -> at most 15 live allowed
	lim := mcp.NewMCPRateLimiter(60, 15, time.Minute)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if lim.Allow("192.168.1.99", "fulfill_order", map[string]any{"order_id": 1, "dry_run": false}) {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 15 {
		t.Fatalf("concurrent high-impact limit expected exactly 15 allowed, got %d", allowed.Load())
	}
}

func TestP1Challenger_RunAutopilotTickDryRunTrueIsReadOnly(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('80003', '80003', 'unb=80003', 'personal', 1, 'online')`)
	accID, _ := res.LastInsertId()
	oldDate := db.FormatUTCTime(db.NowUTC().Add(-10 * 24 * time.Hour))
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, relist_round, created_at, updated_at)
		VALUES (?, 'zomb_1', '零曝光商品', 19.9, 'online', 2, ?, ?)
	`, accID, oldDate, oldDate)

	for _, act := range []string{"autolist_tick", "growth_tick", "zombie_relist_tick"} {
		out := callMCPTool(t, h, cfg.APIToken, "run_autopilot", map[string]any{"action": act, "dry_run": true})
		if out["dry_run"] != true {
			t.Fatalf("%s dry_run=true returned %+v", act, out)
		}
	}

	var status string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'zomb_1'`).Scan(&status)
	if status != "online" {
		t.Fatalf("zombie_relist_tick dry_run=true mutated item status to %q", status)
	}
}

// Reproducible bug: manage_supplier leaks nested secrets in config on `list`,
// overwrites nested or partially masked secrets on `update`, misses `catalog.feed_url` SSRF,
// and loses 19-digit precision in `config` via security.cloneMap.
func TestP1Challenger_ManageSupplierNestedSecretLeakAndPlaceholderOverwrite(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()
	_, _ = store.ConfigureSecrets(ctx, "0123456789abcdef0123456789abcdef", true)

	// 1. Create supplier with nested secrets AND a 19-digit integer in config
	rawCreate := `{
		"jsonrpc": "2.0",
		"id": 1,
		"method": "tools/call",
		"params": {
			"name": "manage_supplier",
			"arguments": {
				"action": "create",
				"name": "NestedSecretSup",
				"adapter": "generic_http",
				"base_url": "https://93.184.216.34",
				"api_key": "sup_master_key_999",
				"config_json": "{\"auth\":{\"type\":\"header\",\"token\":\"nested_auth_token_secret\",\"secret\":\"nested_auth_secret_val\"},\"headers\":{\"Authorization\":\"Bearer top_hdr_secret\"},\"order\":{\"path\":\"/order\",\"headers\":{\"X-Order-Token\":\"nested_order_hdr_secret\"},\"query\":{\"api_key\":\"nested_query_secret\"}},\"catalog\":{\"path\":\"/cat\",\"default_id\":4123456789012345678,\"feed_url\":\"https://93.184.216.34/feed.xml?token=feed_qs_secret\"}}"
			}
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(rawCreate))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create HTTP=%d: %s", rec.Code, rec.Body.String())
	}
	var createWrap struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createWrap)
	if createWrap.Result.IsError {
		t.Fatalf("create failed: %s", rec.Body.String())
	}
	supID := int64(createWrap.Result.StructuredContent["id"].(float64))

	// 2. List must redact ALL nested secrets and preserve 19-digit IDs
	listRec := postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": "manage_supplier", "arguments": map[string]any{"action": "list"}},
	})
	listBody := listRec.Body.String()
	for _, leaked := range []string{
		"nested_auth_token_secret",
		"nested_auth_secret_val",
		"nested_order_hdr_secret",
		"nested_query_secret",
		"feed_qs_secret",
		"top_hdr_secret",
	} {
		if strings.Contains(listBody, leaked) {
			t.Errorf("manage_supplier list leaked nested secret %q in response: %s", leaked, listBody)
		}
	}
	if !strings.Contains(listBody, "4123456789012345678") {
		t.Errorf("manage_supplier list lost 19-digit ID precision: %s", listBody)
	}

	// 3. Update with redacted/partial placeholders must NOT overwrite stored nested secrets
	_ = callMCPTool(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":      "update",
		"supplier_id": supID,
		"config": map[string]any{
			"auth": map[string]any{
				"type":   "header",
				"token":  security.Mask,
				"secret": security.Mask,
			},
			"headers": map[string]any{
				"Authorization": "Bearer " + security.Mask,
			},
			"order": map[string]any{
				"path": "/order",
				"headers": map[string]any{
					"X-Order-Token": security.Mask,
				},
				"query": map[string]any{
					"api_key": security.Mask,
				},
			},
			"catalog": map[string]any{
				"path":       "/cat",
				"default_id": json.Number("4123456789012345678"),
				"feed_url":   "https://93.184.216.34/feed.xml?token=" + security.Mask,
			},
		},
	})

	var dbCfgEnc string
	_ = store.DB.QueryRowContext(ctx, `SELECT config_json FROM suppliers WHERE id = ?`, supID).Scan(&dbCfgEnc)
	openedCfg, err := store.OpenSupplierConfig(dbCfgEnc)
	if err != nil {
		t.Fatalf("OpenSupplierConfig: %v", err)
	}
	for _, want := range []string{
		"nested_auth_token_secret",
		"nested_auth_secret_val",
		"top_hdr_secret",
		"nested_order_hdr_secret",
		"nested_query_secret",
		"feed_qs_secret",
		"4123456789012345678",
	} {
		if !strings.Contains(openedCfg, want) {
			t.Errorf("manage_supplier update overwrote/corrupted %q in config_json: %s", want, openedCfg)
		}
	}

	// 4. SSRF check must also reject catalog.feed_url targeting metadata/private IPs
	ssrfMsg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":   "create",
		"name":     "CatalogFeedSSRF",
		"adapter":  "generic_http",
		"base_url": "https://93.184.216.34",
		"config": map[string]any{
			"catalog": map[string]any{
				"path":     "/cat",
				"feed_url": "http://169.254.169.254/latest/meta-data",
			},
		},
	})
	if ssrfMsg == "" {
		t.Errorf("expected SSRF rejection for catalog.feed_url pointing to cloud metadata")
	}
}

// Reproducible bug: manage_listing create/publish does not validate image_paths against
// traversal/symlink/SSRF, allowing arbitrary local file reads via PublishItem.
func TestP1Challenger_ManageListingImagePathTraversalAndSymlinkEscape(t *testing.T) {
	dataDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "host_secret.txt")
	if err := os.WriteFile(outsideFile, []byte("TOP_SECRET_HOST_DATA"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	uploadsDir := filepath.Join(dataDir, "uploads")
	_ = os.MkdirAll(uploadsDir, 0o755)
	_ = os.Symlink(outsideFile, filepath.Join(uploadsDir, "leak.png"))

	var uploadedBody atomic.Value
	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Host, "stream-upload.goofish.com") {
				b, _ := io.ReadAll(r.Body)
				uploadedBody.Store(string(b))
				respB, _ := json.Marshal(map[string]any{
					"success": true,
					"object":  map[string]any{"url": "https://img.alicdn.com/x.png", "pix": "800x800"},
				})
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(respB))}, nil
			}
			apiName := r.URL.Query().Get("api")
			var respObj map[string]any
			switch apiName {
			case xianyu.BackendPregetAPI:
				respObj = map[string]any{"ret": []string{"FAIL_BIZ_NOT_FISH_SHOP::personal"}, "data": map[string]any{}}
			case xianyu.PersonalPregetAPI:
				respObj = map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{"commissionConfig": map[string]any{}}}
			default:
				respObj = map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{"itemId": "99887766"}}
			}
			respB, _ := json.Marshal(respObj)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(respB))}, nil
		}),
	}

	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	cfg.DataDir = dataDir
	h := mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc: fulfillment.NewService(store),
		ConnMgr:    &xianyu.ConnectionManager{MTOPOpts: &xianyu.MTOPOptions{BaseURL: "https://h5api.m.goofish.com/h5", HTTPClient: mockHTTP}},
	})

	ctx := context.Background()
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('80004', '80004', 'unb=80004; _m_h5_tk=t', 'personal', 1, 'online')`)
	accID, _ := res.LastInsertId()

	// Creating or publishing a listing with arbitrary outside path / symlink / SSRF URL must be rejected.
	for _, badImg := range []string{outsideFile, "/uploads/leak.png", "http://169.254.169.254/latest/meta-data"} {
		rec := postRPC(t, h, cfg.APIToken, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "manage_listing",
				"arguments": map[string]any{
					"action":      "create",
					"account_id":  accID,
					"title":       "干净合规测试商品",
					"description": "站内自动发货",
					"price_cny":   10.0,
					"image_paths": []string{badImg},
				},
			},
		})
		var wrap struct {
			Result struct {
				IsError           bool           `json:"isError"`
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &wrap)
		if !wrap.Result.IsError {
			// If create didn't reject, check whether publish leaks the file!
			if idVal, ok := wrap.Result.StructuredContent["id"].(float64); ok {
				_ = postRPC(t, h, cfg.APIToken, map[string]any{
					"jsonrpc": "2.0",
					"id":      2,
					"method":  "tools/call",
					"params": map[string]any{
						"name":      "manage_listing",
						"arguments": map[string]any{"action": "publish", "listing_id": int64(idVal), "dry_run": false},
					},
				})
			}
			if uploaded, ok := uploadedBody.Load().(string); ok && strings.Contains(uploaded, "TOP_SECRET_HOST_DATA") {
				t.Fatalf("manage_listing allowed arbitrary file exfiltration for %q!", badImg)
			}
			t.Errorf("manage_listing create/publish failed to reject unsafe image_path %q", badImg)
		}
	}
}

// Reproducible bug: run_autopilot(action="scan", dry_run=true) skips high-impact rate limit
// in guardrails.go yet still executes mutating DiscoverOpportunities.
func TestP1Challenger_RunAutopilotScanDryRunTrueDoesNotMutate(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "SCAN-SKU-1", "name": "GPT Plus 独享月卡", "price": 10.0, "stock": 5},
			},
		})
	}))
	defer supSrv.Close()

	// Point supplier to mock server via direct DB insert + build options
	store2, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store2.Close()
	_ = db.EnsureAutopilotMigrations(ctx, store2.DB)
	_, _ = store2.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled)
		VALUES ('ScanSup', 'generic_http', ?, 'k', '{"auth":{"type":"none"},"currency":"CNY","catalog":{"path":"/cat","items_path":"data"}}', 1)
	`, supSrv.URL)

	h2 := mcp.NewHandlerWithOptions(cfg, store2, &mcp.HandlerOptions{
		FulfillSvc: fulfillment.NewService(store2),
		SupplierOpts: []suppliers.BuildOption{
			suppliers.WithHTTPClient(supSrv.Client()),
			suppliers.WithAllowPrivate(true),
		},
	})
	_ = h
	_ = store

	out := callMCPTool(t, h2, cfg.APIToken, "run_autopilot", map[string]any{
		"action":  "scan",
		"dry_run": true,
	})
	var oppCount int
	_ = store2.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunity_pool`).Scan(&oppCount)
	if oppCount != 0 {
		t.Fatalf("run_autopilot(scan, dry_run=true) mutated opportunity_pool (%d rows); resp=%+v", oppCount, out)
	}
}
