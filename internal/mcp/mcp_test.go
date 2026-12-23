package mcp_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/mcp"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/secretbox"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func setupMCP(t *testing.T) (http.Handler, *config.Settings) {
	t.Helper()
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	fulfillSvc := fulfillment.NewService(store)
	h := mcp.NewHandler(cfg, store, fulfillSvc, nil, nil)
	return h, cfg
}

func postRPC(t *testing.T, h http.Handler, token string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	return postRPCFromAddr(t, h, token, "127.0.0.1:12345", nil, payload)
}

func postRPCFromAddr(t *testing.T, h http.Handler, token, remoteAddr string, headers map[string]string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.RemoteAddr = remoteAddr
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMCPAuthInitializeListAndCall(t *testing.T) {
	h, cfg := setupMCP(t)

	// 1. Missing bearer token -> 401
	rec := postRPC(t, h, "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /mcp = %d, want 401", rec.Code)
	}

	// 2. initialize
	rec = postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-06-18"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize = %d: %s", rec.Code, rec.Body.String())
	}
	var initResp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &initResp)
	if initResp.Result.ProtocolVersion != "2025-06-18" {
		t.Fatalf("expected protocolVersion 2025-06-18, got %q", initResp.Result.ProtocolVersion)
	}
	if rec.Header().Get("Mcp-Session-Id") == "" {
		t.Fatalf("expected Mcp-Session-Id header")
	}

	// 3. tools/list
	rec = postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	found := map[string]bool{}
	for _, tl := range listResp.Result.Tools {
		found[tl.Name] = true
	}
	for _, want := range []string{"system_status", "scan_compliance", "profit_analytics", "order_evidence_pack", "manage_channels", "manage_redeem_codes"} {
		if !found[want] {
			t.Fatalf("missing expected MCP tool: %s", want)
		}
	}

	// 4. tools/call: system_status
	rec = postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params":  map[string]any{"name": "system_status", "arguments": map[string]any{}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call system_status = %d: %s", rec.Code, rec.Body.String())
	}
	var callResp struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &callResp)
	if callResp.Result.IsError {
		t.Fatalf("system_status returned error: %s", rec.Body.String())
	}

	// 5. tools/call: scan_compliance
	rec = postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "scan_compliance",
			"arguments": map[string]any{"title": "VPN 机场 翻墙"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call scan_compliance = %d: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"verdict": "block"`)) && !bytes.Contains(rec.Body.Bytes(), []byte(`"verdict":"block"`)) {
		t.Fatalf("expected block verdict in scan_compliance: %s", rec.Body.String())
	}

	// 6. tools/call: profit_analytics
	rec = postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "profit_analytics",
			"arguments": map[string]any{"days": 30, "fx": 7.25},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call profit_analytics = %d: %s", rec.Code, rec.Body.String())
	}

	// 7. tools/call: manage_item must NOT fake-succeed for shelve/unsupported actions
	for _, act := range []string{"shelve", "unshelve", "polish", "bogus"} {
		rec = postRPC(t, h, cfg.APIToken, map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "manage_item",
				"arguments": map[string]any{"action": act, "item_id": "missing_item_999"},
			},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("manage_item(%s) HTTP = %d", act, rec.Code)
		}
		var rpcResp struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &rpcResp)
		if !rpcResp.Result.IsError {
			t.Fatalf("manage_item(%s) expected isError=true, got body=%s", act, rec.Body.String())
		}
	}

	// 8. tools/call: manage_supplier create rejects SSRF base_url
	for _, badURL := range []string{"http://127.0.0.1:8080/api", "http://169.254.169.254/latest/meta-data"} {
		rec = postRPC(t, h, cfg.APIToken, map[string]any{
			"jsonrpc": "2.0",
			"id":      11,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "manage_supplier",
				"arguments": map[string]any{
					"action":   "create",
					"name":     "EvilSup",
					"adapter":  "generic_http",
					"base_url": badURL,
				},
			},
		})
		var rpcResp struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &rpcResp)
		if !rpcResp.Result.IsError {
			t.Fatalf("manage_supplier create with %q expected SSRF isError=true, got body=%s", badURL, rec.Body.String())
		}
	}
}

func setupMCPStore(t *testing.T, connMgr *xianyu.ConnectionManager) (http.Handler, *config.Settings, *db.Store) {
	t.Helper()
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	fulfillSvc := fulfillment.NewService(store)
	h := mcp.NewHandler(cfg, store, fulfillSvc, connMgr, nil)
	return h, cfg, store
}

func callMCPTool(t *testing.T, h http.Handler, token, toolName string, args map[string]any) map[string]any {
	t.Helper()
	rec := postRPC(t, h, token, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call %s HTTP = %d: %s", toolName, rec.Code, rec.Body.String())
	}
	var rpcResp struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("decode RPC response for %s: %v (%s)", toolName, err, rec.Body.String())
	}
	if rpcResp.Error != nil {
		t.Fatalf("RPC error for %s: %s", toolName, rpcResp.Error.Message)
	}
	if rpcResp.Result.IsError {
		t.Fatalf("tool %s returned isError=true: %s", toolName, rec.Body.String())
	}
	if len(rpcResp.Result.Content) == 0 {
		t.Fatalf("tool %s returned empty content", toolName)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &payload); err != nil {
		t.Fatalf("decode tool %s JSON text: %v (%s)", toolName, err, rpcResp.Result.Content[0].Text)
	}
	return payload
}

func TestManageItemShelveUnshelveStatusOnlineOffline(t *testing.T) {
	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret": []string{"SUCCESS::ok"},
			"data": map[string]any{
				"itemId":   "item_100",
				"title":    "测试商品",
				"price":    "19.90",
				"quantity": 1,
			},
		})
	}))
	defer mtopSrv.Close()

	connMgr := &xianyu.ConnectionManager{
		MTOPOpts: &xianyu.MTOPOptions{
			BaseURL:    mtopSrv.URL,
			HTTPClient: mtopSrv.Client(),
		},
	}
	h, cfg, store := setupMCPStore(t, connMgr)
	ctx := context.Background()

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status, cookie_status)
		VALUES ('10001', '测试号', 'unb=10001; _m_h5_tk=tok_1', 'personal', 1, 'online', 'valid')
	`)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status)
		VALUES (?, 'item_100', '测试商品', 19.90, 'offline')
	`, accID); err != nil {
		t.Fatalf("insert platform_item: %v", err)
	}

	callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":     "shelve",
		"item_id":    "item_100",
		"account_id": accID,
	})
	var status string
	if err := store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'item_100' AND account_id = ?`, accID).Scan(&status); err != nil {
		t.Fatalf("query status after shelve: %v", err)
	}
	if status != "online" {
		t.Fatalf("status after shelve = %q, want 'online'", status)
	}

	callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":     "unshelve",
		"item_id":    "item_100",
		"account_id": accID,
	})
	if err := store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'item_100' AND account_id = ?`, accID).Scan(&status); err != nil {
		t.Fatalf("query status after unshelve: %v", err)
	}
	if status != "offline" {
		t.Fatalf("status after unshelve = %q, want 'offline'", status)
	}
}

func TestListOrdersFiltersByStatusAndChannel(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status, cookie_status)
		VALUES ('20001', '测试号2', 'unb=20001', 'personal', 1, 'online', 'valid')
	`)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	insertOrder := func(orderNo, channel, status, fulfillStatus string) {
		r, err := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, item_title, amount, status, channel)
			VALUES (?, ?, ?, 10.0, ?, ?)
		`, accID, orderNo, "商品_"+orderNo, status, channel)
		if err != nil {
			t.Fatalf("insert order %s: %v", orderNo, err)
		}
		if fulfillStatus != "" {
			oid, _ := r.LastInsertId()
			if _, err := store.DB.ExecContext(ctx, `
				INSERT INTO fulfillments (order_id, status) VALUES (?, ?)
			`, oid, fulfillStatus); err != nil {
				t.Fatalf("insert fulfillment for %s: %v", orderNo, err)
			}
		}
	}

	insertOrder("ORD_XY_PAID", "", "paid", "failed")
	insertOrder("ORD_XY_DONE", "xianyu", "completed", "delivered")
	insertOrder("ORD_SA_PAID", "sellauth", "paid", "delivery_pending")
	insertOrder("ORD_SA_CLOSED", "sellauth", "closed", "failed")
	insertOrder("ORD_DS_REFUND", "digiseller", "refunding", "delivered")

	extractOrderNos := func(payload map[string]any) []string {
		raw, _ := payload["orders"].([]any)
		nos := make([]string, 0, len(raw))
		for _, item := range raw {
			m, _ := item.(map[string]any)
			if s, ok := m["order_no"].(string); ok {
				nos = append(nos, s)
			}
		}
		return nos
	}
	assertSameSet := func(name string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		m := map[string]bool{}
		for _, g := range got {
			m[g] = true
		}
		for _, w := range want {
			if !m[w] {
				t.Fatalf("%s: missing %q in %v (want %v)", name, w, got, want)
			}
		}
	}

	assertSameSet("channel=sellauth",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"channel": "sellauth"})),
		[]string{"ORD_SA_PAID", "ORD_SA_CLOSED"},
	)
	assertSameSet("channel=xianyu (includes empty channel)",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"channel": "xianyu"})),
		[]string{"ORD_XY_PAID", "ORD_XY_DONE"},
	)
	assertSameSet("status=pending_ship",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"status": "pending_ship"})),
		[]string{"ORD_XY_PAID", "ORD_SA_PAID"},
	)
	assertSameSet("status=abnormal",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"status": "abnormal"})),
		[]string{"ORD_XY_PAID", "ORD_SA_PAID", "ORD_DS_REFUND"},
	)
	assertSameSet("status=failed (excludes closed)",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"status": "failed"})),
		[]string{"ORD_XY_PAID"},
	)
	assertSameSet("status=paid&channel=sellauth",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"status": "paid", "channel": "sellauth"})),
		[]string{"ORD_SA_PAID"},
	)
	assertSameSet("status=all&channel=all",
		extractOrderNos(callMCPTool(t, h, cfg.APIToken, "list_orders", map[string]any{"status": "all", "channel": "all"})),
		[]string{"ORD_XY_PAID", "ORD_XY_DONE", "ORD_SA_PAID", "ORD_SA_CLOSED", "ORD_DS_REFUND"},
	)
}

func TestManageAccountAutoDeliveryAddAndToggle(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()

	// 1. add with auto_delivery=false
	addRes := callMCPTool(t, h, cfg.APIToken, "manage_account", map[string]any{
		"action":        "add",
		"nickname":      "手动测试号",
		"cookie":        "unb=30001; _m_h5_tk=abc_1",
		"enabled":       true,
		"auto_delivery": false,
	})
	id := int64(addRes["id"].(float64))
	if addRes["auto_delivery"] != false {
		t.Fatalf("add result auto_delivery = %v, want false", addRes["auto_delivery"])
	}
	var enabled, autoDelivery bool
	if err := store.DB.QueryRowContext(ctx, `SELECT enabled, auto_delivery FROM accounts WHERE id = ?`, id).Scan(&enabled, &autoDelivery); err != nil {
		t.Fatalf("query added account: %v", err)
	}
	if !enabled || autoDelivery {
		t.Fatalf("after add: enabled=%v auto_delivery=%v, want true/false", enabled, autoDelivery)
	}

	// 2. toggle enabled=false while preserving auto_delivery=false
	tog1 := callMCPTool(t, h, cfg.APIToken, "manage_account", map[string]any{
		"action":     "toggle",
		"account_id": id,
		"enabled":    false,
	})
	if tog1["enabled"] != false || tog1["auto_delivery"] != false {
		t.Fatalf("toggle1 response = %+v, want enabled=false auto_delivery=false", tog1)
	}

	// 3. toggle ONLY auto_delivery=true -> must NOT reset enabled=false back to true
	tog2 := callMCPTool(t, h, cfg.APIToken, "manage_account", map[string]any{
		"action":        "toggle",
		"account_id":    id,
		"auto_delivery": true,
	})
	if tog2["enabled"] != false || tog2["auto_delivery"] != true {
		t.Fatalf("toggle2 response = %+v, want enabled=false auto_delivery=true", tog2)
	}
	if err := store.DB.QueryRowContext(ctx, `SELECT enabled, auto_delivery FROM accounts WHERE id = ?`, id).Scan(&enabled, &autoDelivery); err != nil {
		t.Fatalf("query toggled account: %v", err)
	}
	if enabled || !autoDelivery {
		t.Fatalf("after toggle2 DB: enabled=%v auto_delivery=%v, want false/true", enabled, autoDelivery)
	}

	// 4. toggle both enabled=true and auto_delivery=false
	tog3 := callMCPTool(t, h, cfg.APIToken, "manage_account", map[string]any{
		"action":        "toggle",
		"account_id":    id,
		"enabled":       true,
		"auto_delivery": false,
	})
	if tog3["enabled"] != true || tog3["auto_delivery"] != false {
		t.Fatalf("toggle3 response = %+v, want enabled=true auto_delivery=false", tog3)
	}
}

func TestManageChannelsSealsSecrets(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()

	if _, err := store.ConfigureSecrets(ctx, "0123456789abcdef0123456789abcdef", true); err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}

	res := callMCPTool(t, h, cfg.APIToken, "manage_channels", map[string]any{
		"action":  "create",
		"code":    "sellauth_mcp",
		"name":    "SellAuth MCP",
		"kind":    "sellauth",
		"secret":  "wh_secret_plain_value",
		"api_key": "api_key_plain_value",
	})
	id := int64(res["id"].(float64))

	var storedSecret, storedAPIKey string
	if err := store.DB.QueryRowContext(ctx, `SELECT secret, api_key FROM channel_configs WHERE id = ?`, id).Scan(&storedSecret, &storedAPIKey); err != nil {
		t.Fatalf("query channel_configs: %v", err)
	}
	if !secretbox.IsEncrypted(storedSecret) || strings.Contains(storedSecret, "wh_secret_plain_value") {
		t.Fatalf("expected encrypted secret, got %q", storedSecret)
	}
	if !secretbox.IsEncrypted(storedAPIKey) || strings.Contains(storedAPIKey, "api_key_plain_value") {
		t.Fatalf("expected encrypted api_key, got %q", storedAPIKey)
	}

	openedSecret, err := store.OpenSecret(storedSecret)
	if err != nil || openedSecret != "wh_secret_plain_value" {
		t.Fatalf("OpenSecret(secret) = %q, %v", openedSecret, err)
	}
	openedAPIKey, err := store.OpenSecret(storedAPIKey)
	if err != nil || openedAPIKey != "api_key_plain_value" {
		t.Fatalf("OpenSecret(api_key) = %q, %v", openedAPIKey, err)
	}
}

func callMCPToolExpectError(t *testing.T, h http.Handler, token, toolName string, args map[string]any) string {
	t.Helper()
	rec := postRPC(t, h, token, map[string]any{
		"jsonrpc": "2.0",
		"id":      99,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call %s HTTP = %d: %s", toolName, rec.Code, rec.Body.String())
	}
	var rpcResp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("decode error RPC response for %s: %v (%s)", toolName, err, rec.Body.String())
	}
	if rpcResp.Error != nil {
		return rpcResp.Error.Message
	}
	if !rpcResp.Result.IsError {
		t.Fatalf("expected %s to fail (isError=true), got success: %s", toolName, rec.Body.String())
	}
	if len(rpcResp.Result.Content) > 0 {
		return rpcResp.Result.Content[0].Text
	}
	return ""
}

func TestRequireIntranetGuardrails(t *testing.T) {
	h, cfg := setupMCP(t)
	pingBody := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}

	// Blocked external / non-intranet remote addresses
	blocked := []struct {
		name    string
		addr    string
		headers map[string]string
	}{
		{"public_ipv4", "203.0.113.10:54321", nil},
		{"testnet_ipv4", "192.0.2.1:1234", nil},
		{"public_ipv6", "[2001:db8::1]:443", nil},
		{"cgnat_low", "100.64.0.1:8080", nil},
		{"cgnat_high", "100.127.255.254:8080", nil},
		{"multicast", "224.0.0.1:9999", nil},
		{"unspecified", "0.0.0.0:1234", nil},
		{"ipv4_mapped_public", "[::ffff:203.0.113.5]:1234", nil},
		{"untrusted_xff_spoof", "203.0.113.10:1234", map[string]string{"X-Forwarded-For": "127.0.0.1"}},
		{"untrusted_xri_spoof", "203.0.113.10:1234", map[string]string{"X-Real-IP": "127.0.0.1"}},
		// Trusted proxy 127.0.0.1, but rightmost non-proxy hop in XFF is public (client spoofed 10.0.0.8 on left)
		{"trusted_proxy_spoofed_left_xff", "127.0.0.1:12345", map[string]string{"X-Forwarded-For": "10.0.0.8, 198.51.100.5"}},
		{"trusted_proxy_cgnat_xri", "127.0.0.1:12345", map[string]string{"X-Real-IP": "100.64.1.2"}},
	}
	for _, tc := range blocked {
		rec := postRPCFromAddr(t, h, cfg.APIToken, tc.addr, tc.headers, pingBody)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s (%s): status = %d, want 403; body=%s", tc.name, tc.addr, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "MCP 接口仅允许内网/本机访问") {
			t.Fatalf("%s: unexpected body=%s", tc.name, rec.Body.String())
		}
	}

	// Allowed intranet / loopback / link-local addresses
	allowed := []struct {
		name    string
		addr    string
		headers map[string]string
	}{
		{"loopback_v4", "127.0.0.1:12345", nil},
		{"loopback_v6", "[::1]:12345", nil},
		{"ipv4_mapped_loopback", "[::ffff:127.0.0.1]:12345", nil},
		{"rfc1918_10", "10.1.2.3:5000", nil},
		{"rfc1918_172", "172.16.5.4:5000", nil},
		{"rfc1918_192", "192.168.1.50:5000", nil},
		{"ipv4_mapped_private", "[::ffff:192.168.1.50]:5000", nil},
		{"link_local_v4", "169.254.1.1:5000", nil},
		{"link_local_v6", "[fe80::1]:5000", nil},
		{"trusted_proxy_private_xff", "127.0.0.1:12345", map[string]string{"X-Forwarded-For": "198.51.100.5, 10.0.0.8"}},
		{"trusted_proxy_private_xri", "127.0.0.1:12345", map[string]string{"X-Real-IP": "192.168.88.2"}},
	}
	for _, tc := range allowed {
		rec := postRPCFromAddr(t, h, cfg.APIToken, tc.addr, tc.headers, pingBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s (%s): status = %d, want 200; body=%s", tc.name, tc.addr, rec.Code, rec.Body.String())
		}
	}
}

func TestMCPRateLimiterAndJSONRPC32029(t *testing.T) {
	// 1. Unit test sliding window for high-impact (15/1m) vs dry_run vs global (60/1m)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	lim := mcp.NewMCPRateLimiter(60, 15, time.Minute)
	lim.SetNowFunc(func() time.Time { return now })

	// dry_run=true (or omitted) does NOT consume high-impact quota
	for i := 0; i < 20; i++ {
		if !lim.Allow("10.0.0.1", "fulfill_order", map[string]any{"order_id": 1}) {
			t.Fatalf("dry_run call %d should be allowed", i)
		}
	}
	// 15 live high-impact calls allowed, 16th rejected
	for i := 0; i < 15; i++ {
		if !lim.Allow("10.0.0.1", "fulfill_order", map[string]any{"order_id": 1, "dry_run": false}) {
			t.Fatalf("live high-impact call %d should be allowed", i)
		}
	}
	if lim.Allow("10.0.0.1", "send_message", map[string]any{"dry_run": false}) {
		t.Fatalf("16th live high-impact call should be rate-limited")
	}
	// Different IP has independent bucket
	if !lim.Allow("10.0.0.2", "send_message", map[string]any{"dry_run": false}) {
		t.Fatalf("separate IP should not be rate-limited")
	}
	// Read-only calls still allowed up to global 60 (20 + 15 = 35 consumed so far -> 25 remaining)
	for i := 0; i < 25; i++ {
		if !lim.Allow("10.0.0.1", "system_status", nil) {
			t.Fatalf("global call %d should be allowed", i)
		}
	}
	if lim.Allow("10.0.0.1", "system_status", nil) {
		t.Fatalf("61st global call within 1m should be rate-limited")
	}
	// Advance past 1m window -> resets
	now = now.Add(61 * time.Second)
	if !lim.Allow("10.0.0.1", "fulfill_order", map[string]any{"order_id": 1, "dry_run": false}) {
		t.Fatalf("call after 1m window should be allowed")
	}

	// 2. End-to-end HTTP test verifying JSON-RPC -32029 error on /mcp
	h, cfg := setupMCP(t)
	// Trigger 15 live high-impact calls (returns tool error because order doesn't exist, still consumes limit)
	for i := 0; i < 15; i++ {
		rec := postRPCFromAddr(t, h, cfg.APIToken, "192.168.10.5:1234", nil, map[string]any{
			"jsonrpc": "2.0",
			"id":      i + 1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "fulfill_order",
				"arguments": map[string]any{"order_id": 999, "dry_run": false},
			},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("call %d HTTP = %d", i, rec.Code)
		}
	}
	rec := postRPCFromAddr(t, h, cfg.APIToken, "192.168.10.5:1234", nil, map[string]any{
		"jsonrpc": "2.0",
		"id":      16,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "manage_item",
			"arguments": map[string]any{"action": "edit", "item_id": "1", "price_cny": 10, "dry_run": false},
		},
	})
	var rpcErr struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &rpcErr)
	if rpcErr.Error == nil || rpcErr.Error.Code != mcp.MCPRateLimitErrorCode {
		t.Fatalf("expected JSON-RPC -32029 on 16th live call, got: %s", rec.Body.String())
	}
}

func TestUseNumberPreserves19DigitIDs(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()

	// Insert account + 19-digit order_id (not exact in float64)
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('90001', '90001', 'unb=90001', 'personal', 1, 'online')`)
	accID, _ := res.LastInsertId()
	const bigOrderID int64 = 2491827364519283749
	_, err := store.DB.ExecContext(ctx, `INSERT INTO orders (id, account_id, order_no, item_title, amount, status) VALUES (?, ?, '2491827364519283749', 'BigOrder', 19.9, 'paid')`, bigOrderID, accID)
	if err != nil {
		t.Fatalf("insert big order: %v", err)
	}

	// Send raw JSON with unquoted 19-digit order_id
	rawRPC := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fulfill_order","arguments":{"order_id":2491827364519283749}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(rawRPC))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "2491827364519283749") {
		t.Fatalf("expected 19-digit order_id preserved without float64 rounding, got: %s", rec.Body.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestMCPManageListingPublish(t *testing.T) {
	var mtopCalls atomic.Int32
	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Host, "stream-upload.goofish.com") {
				body, _ := json.Marshal(map[string]any{
					"success": true,
					"object": map[string]any{
						"url": "https://img.alicdn.com/uploaded_cover.png",
						"pix": "800x800",
					},
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(body)),
				}, nil
			}
			mtopCalls.Add(1)
			apiName := r.URL.Query().Get("api")
			var respObj map[string]any
			switch apiName {
			case xianyu.BackendPregetAPI:
				respObj = map[string]any{
					"ret": []string{"FAIL_BIZ_NOT_FISH_SHOP::personal seller"},
					"data": map[string]any{},
				}
			case xianyu.PersonalPregetAPI:
				respObj = map[string]any{
					"ret": []string{"SUCCESS::ok"},
					"data": map[string]any{
						"commissionConfig": map[string]any{
							"defaultCommissionTitle": "基础软件服务费",
						},
					},
				}
			default:
				respObj = map[string]any{
					"ret": []string{"SUCCESS::ok"},
					"data": map[string]any{
						"itemId": "7788990011",
					},
				}
			}
			body, _ := json.Marshal(respObj)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	dataDir := t.TempDir()
	uploadsDir := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	// Valid 1x1 PNG bytes
	png1x1 := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(filepath.Join(uploadsDir, "cover.png"), png1x1, 0o644); err != nil {
		t.Fatalf("write cover.png: %v", err)
	}

	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	cfg.DataDir = dataDir
	connMgr := &xianyu.ConnectionManager{
		MTOPOpts: &xianyu.MTOPOptions{
			BaseURL:    "https://h5api.m.goofish.com/h5",
			HTTPClient: mockHTTP,
		},
	}
	riskGuard := xianyu.NewRiskGuardWithStore(10*time.Millisecond, store, nil)
	h := mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc: fulfillment.NewService(store),
		ConnMgr:    connMgr,
		RiskGuard:  riskGuard,
	})

	ctx := context.Background()
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status, cookie_status)
		VALUES ('40001', '发布测试号', 'unb=40001; _m_h5_tk=tok_1', 'personal', 1, 'online', 'valid')
	`)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Create listing with quantity=5 via MCP
	createRes := callMCPTool(t, h, cfg.APIToken, "manage_listing", map[string]any{
		"action":      "create",
		"account_id":  accID,
		"title":       "AI 自动化效率卡密月卡",
		"description": "拍下后站内自动发货",
		"price_cny":   29.9,
		"quantity":    5,
		"image_paths": []string{"/uploads/cover.png"},
	})
	listingID := int64(createRes["id"].(float64))

	// Default dry_run (omitted) -> dry_run=true, personal account effective_quantity=1, zero MTOP calls
	dryRes := callMCPTool(t, h, cfg.APIToken, "manage_listing", map[string]any{
		"action":     "publish",
		"listing_id": listingID,
	})
	if dryRes["dry_run"] != true || dryRes["status"] != "dry_run" || int(dryRes["effective_quantity"].(float64)) != 1 || dryRes["quantity_adjusted"] != true {
		t.Fatalf("unexpected dry_run publish result: %+v", dryRes)
	}
	if mtopCalls.Load() != 0 {
		t.Fatalf("expected 0 MTOP calls during dry_run publish, got %d", mtopCalls.Load())
	}

	// Preset duplicate check
	presetRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, quantity, image_paths, status, is_preset)
		VALUES (?, '同名在售模板', '描述', 19.9, 1, '["/uploads/cover.png"]', 'preset', 1)
	`, accID)
	if err != nil {
		t.Fatalf("insert preset: %v", err)
	}
	presetID, _ := presetRes.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, item_id, title, price_cny, status) VALUES (?, 'exist_1', '同名在售模板', 19.9, 'online')`, accID)

	dupRes := callMCPTool(t, h, cfg.APIToken, "manage_listing", map[string]any{
		"action":     "publish",
		"listing_id": presetID,
	})
	if dupRes["status"] != "duplicate" {
		t.Fatalf("expected duplicate status for preset, got %+v", dupRes)
	}

	// Live publish (dry_run=false) -> publishes and upserts platform_items
	pubRes := callMCPTool(t, h, cfg.APIToken, "manage_listing", map[string]any{
		"action":     "publish",
		"listing_id": listingID,
		"dry_run":    false,
	})
	if pubRes["ok"] != true || pubRes["dry_run"] != false || pubRes["platform_item_id"] != "7788990011" {
		t.Fatalf("unexpected live publish result: %+v", pubRes)
	}
	var piStatus string
	if err := store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE account_id = ? AND item_id = '7788990011'`, accID).Scan(&piStatus); err != nil || piStatus != "online" {
		t.Fatalf("expected platform_items online after publish, got %q, err=%v", piStatus, err)
	}
	var auditCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'listing.publish'`).Scan(&auditCnt)
	if auditCnt == 0 {
		t.Fatalf("expected audit_logs entry for listing.publish")
	}
}

func TestMCPManageItemEditGuardrailsAndSync(t *testing.T) {
	var mtopCalls atomic.Int32
	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mtopCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret": []string{"SUCCESS::ok"},
			"data": map[string]any{
				"itemId": "item_edit_1",
				"itemTextDTO": map[string]any{
					"title": "原标题",
					"desc":  "原描述",
				},
				"itemPriceDTO": map[string]any{
					"priceInCent":     "99900",
					"origPriceInCent": "99900",
				},
				"quantity":        1,
				"imageInfoDOList": []any{},
			},
		})
	}))
	defer mtopSrv.Close()

	dataDir := t.TempDir()
	uploadsDir := filepath.Join(dataDir, "uploads")
	_ = os.MkdirAll(uploadsDir, 0o755)
	_ = os.WriteFile(filepath.Join(uploadsDir, "ok.png"), []byte("png"), 0o644)

	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	cfg.DataDir = dataDir

	connMgr := &xianyu.ConnectionManager{
		MTOPOpts: &xianyu.MTOPOptions{
			BaseURL:    mtopSrv.URL,
			HTTPClient: mtopSrv.Client(),
		},
	}
	riskGuard := xianyu.NewRiskGuardWithStore(10*time.Millisecond, store, nil)
	h := mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc: fulfillment.NewService(store),
		ConnMgr:    connMgr,
		RiskGuard:  riskGuard,
	})

	ctx := context.Background()
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status, cookie_status)
		VALUES ('50001', '编辑测试号', 'unb=50001; _m_h5_tk=tok_1', 'personal', 1, 'online', 'valid')
	`)
	accID, _ := res.LastInsertId()
	prodRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, upstream_cost_cny, price_ref_cost_cny, active)
		VALUES ('SKU_EDIT', '测试商品', 29.9, 12.5, 10.0, 1)
	`)
	prodID, _ := prodRes.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, description, price_cny, status, oos_protected, pre_oos_price_cny)
		VALUES (?, ?, 'item_edit_1', '原标题', '原描述', 999.0, 'online', 1, 29.9)
	`, accID, prodID)

	// 1. Reject traversal & SSRF image_paths even during dry_run
	for _, badImg := range []string{
		"../secret.png",
		"/uploads/../secret.png",
		"/etc/passwd",
		"/static/ok.png",
		"http://127.0.0.1:8080/x.png",
		"http://169.254.169.254/latest/meta-data",
	} {
		errMsg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_item", map[string]any{
			"action":      "edit",
			"item_id":     "item_edit_1",
			"image_paths": []string{badImg},
		})
		if errMsg == "" {
			t.Fatalf("expected error for bad image_path %q", badImg)
		}
	}

	// 2. Reject compliance-blocked copy
	compErr := callMCPToolExpectError(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":  "edit",
		"item_id": "item_edit_1",
		"title":   "VPN 机场 翻墙",
	})
	if !strings.Contains(compErr, "合规") {
		t.Fatalf("expected compliance error, got: %s", compErr)
	}

	// 3. Default dry_run=true returns diff without calling MTOP
	dryRes := callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":      "edit",
		"item_id":     "item_edit_1",
		"price_cny":   35.0,
		"title":       "干净合规新标题",
		"image_paths": []string{"/uploads/ok.png"},
	})
	if dryRes["dry_run"] != true || mtopCalls.Load() != 0 {
		t.Fatalf("expected dry_run=true and 0 MTOP calls, got res=%+v calls=%d", dryRes, mtopCalls.Load())
	}

	// 4. Live edit (dry_run=false, price < 900) -> updates platform_items, resets OOS protection, syncs price_ref_cost_cny
	liveRes := callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":    "edit",
		"item_id":   "item_edit_1",
		"price_cny": 35.0,
		"title":     "干净合规新标题",
		"dry_run":   false,
	})
	if liveRes["ok"] != true || liveRes["dry_run"] != false {
		t.Fatalf("unexpected live edit res: %+v", liveRes)
	}
	var newPrice float64
	var oosProt int
	var preOOS sql.NullFloat64
	var lastEdit sql.NullString
	if err := store.DB.QueryRowContext(ctx, `SELECT price_cny, oos_protected, pre_oos_price_cny, last_core_edit_at FROM platform_items WHERE item_id = 'item_edit_1'`).Scan(&newPrice, &oosProt, &preOOS, &lastEdit); err != nil {
		t.Fatalf("query edited item: %v", err)
	}
	if newPrice != 35.0 || oosProt != 0 || preOOS.Valid || !lastEdit.Valid {
		t.Fatalf("expected price=35, oos_protected=0, pre_oos=NULL, last_core_edit_at set; got price=%v oos=%d preOOS=%+v lastEdit=%+v", newPrice, oosProt, preOOS, lastEdit)
	}
	var refCost float64
	_ = store.DB.QueryRowContext(ctx, `SELECT price_ref_cost_cny FROM products WHERE id = ?`, prodID).Scan(&refCost)
	if refCost != 12.5 {
		t.Fatalf("expected price_ref_cost_cny synced to 12.5, got %v", refCost)
	}

	// 5. Subsequent core edit within 7d cooldown blocked unless force=true
	cdErr := callMCPToolExpectError(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":    "edit",
		"item_id":   "item_edit_1",
		"price_cny": 36.0,
		"dry_run":   false,
	})
	if !strings.Contains(cdErr, "COOLDOWN_ACTIVE") {
		t.Fatalf("expected COOLDOWN_ACTIVE error, got: %s", cdErr)
	}

	// 6. force=true bypasses cooldown
	forceRes := callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":    "edit",
		"item_id":   "item_edit_1",
		"price_cny": 36.0,
		"dry_run":   false,
		"force":     true,
	})
	if forceRes["ok"] != true {
		t.Fatalf("expected force edit to succeed, got %+v", forceRes)
	}
}

func TestMCPManageProductUpdateAndValidation(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()

	// Create with faq_guide + oos_strategy
	cRes := callMCPTool(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action":            "create",
		"sku_code":          "SKU_P1",
		"name":              "Claude 会员月卡",
		"default_price_cny": 58.0,
		"delivery_mode":     "supplier",
		"faq_guide":         "1. 请勿频繁切换 IP\n2. 首登质保 24h",
		"oos_strategy":      "price_hike",
		"oos_hike_price_cny": 999.0,
	})
	pid := int64(cRes["id"].(float64))

	// Update faq_guide & oos_strategy
	uRes := callMCPTool(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action":       "update",
		"product_id":   pid,
		"faq_guide":    "更新后的常见问题指南",
		"oos_strategy": "downshelf",
		"margin_guard": false,
	})
	if uRes["ok"] != true {
		t.Fatalf("manage_product update failed: %+v", uRes)
	}
	var faq, strat string
	var mg int
	_ = store.DB.QueryRowContext(ctx, `SELECT faq_guide, oos_strategy, margin_guard FROM products WHERE id = ?`, pid).Scan(&faq, &strat, &mg)
	if faq != "更新后的常见问题指南" || strat != "downshelf" || mg != 0 {
		t.Fatalf("unexpected updated product row: faq=%q strat=%q mg=%d", faq, strat, mg)
	}

	// Reject invalid enums, SSRF webhook_url, and missing product_id (RowsAffected==0)
	if msg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action": "update", "product_id": pid, "delivery_mode": "invalid_mode",
	}); !strings.Contains(msg, "delivery_mode") {
		t.Fatalf("expected delivery_mode validation error, got: %s", msg)
	}
	if msg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action": "update", "product_id": pid, "oos_strategy": "bad_strat",
	}); !strings.Contains(msg, "oos_strategy") {
		t.Fatalf("expected oos_strategy validation error, got: %s", msg)
	}
	if msg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action": "update", "product_id": pid, "webhook_url": "http://127.0.0.1:9000/hook",
	}); msg == "" {
		t.Fatalf("expected SSRF error for loopback webhook_url")
	}
	if msg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action": "update", "product_id": 999999, "name": "Missing",
	}); !strings.Contains(msg, "不存在") {
		t.Fatalf("expected not-found error for RowsAffected==0, got: %s", msg)
	}
}

func TestMCPManageSupplierRedactionMergeCatalogAndTest(t *testing.T) {
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"balance": 123.45, "currency": "USD"},
			})
		case "/catalog":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"sku": "GPT-PLUS", "name": "ChatGPT Plus 独享号", "price": 12.0, "stock": 8},
					{"sku": "CLAUDE-PRO", "name": "Claude Pro 月卡", "price": 15.0, "stock": 3},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	_, _ = store.ConfigureSecrets(context.Background(), "0123456789abcdef0123456789abcdef", true)

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"

	h := mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc: fulfillment.NewService(store),
		SupplierOpts: []suppliers.BuildOption{
			suppliers.WithHTTPClient(supSrv.Client()),
			suppliers.WithAllowPrivate(true),
		},
	})

	// 1. Reject SSRF on feed.url inside config_json
	ssrfErr := callMCPToolExpectError(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":   "create",
		"name":     "FeedSSRF",
		"adapter":  "generic_http",
		"base_url": "https://93.184.216.34",
		"config_json": `{"feed":{"url":"http://169.254.169.254/feed.xml"}}`,
	})
	if !strings.Contains(ssrfErr, "feed.url") {
		t.Fatalf("expected feed.url SSRF rejection, got: %s", ssrfErr)
	}

	// 2. Create supplier with config containing sensitive header and public base_url
	cRes := callMCPTool(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":   "create",
		"name":     "TestSup",
		"adapter":  "generic_http",
		"base_url": "https://93.184.216.34",
		"api_key":  "sup_secret_12345",
		"config": map[string]any{
			"currency": "USD",
			"headers": map[string]any{
				"Authorization": "Bearer secret_header_token",
			},
			"balance": map[string]any{"path": "/balance", "balance_path": "data.balance"},
			"catalog": map[string]any{"path": "/catalog", "items_path": "data"},
		},
	})
	supID := int64(cRes["id"].(float64))

	// 3. List redacts secrets via security.RedactConfig and omits raw api_key
	listRes := callMCPTool(t, h, cfg.APIToken, "manage_supplier", map[string]any{"action": "list"})
	sups := listRes["suppliers"].([]any)
	supMap := sups[0].(map[string]any)
	if _, hasRawKey := supMap["api_key"]; hasRawKey {
		t.Fatalf("list must not expose api_key: %+v", supMap)
	}
	if supMap["has_key"] != true {
		t.Fatalf("expected has_key=true")
	}
	cfgOut := supMap["config"].(map[string]any)
	hdrsOut := cfgOut["headers"].(map[string]any)
	if hdrsOut["Authorization"] != security.Mask {
		t.Fatalf("expected redacted header ***, got %v", hdrsOut["Authorization"])
	}

	// 4. Update with "***" placeholder preserves existing api_key & Authorization header
	uRes := callMCPTool(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":      "update",
		"supplier_id": supID,
		"api_key":     security.Mask,
		"config": map[string]any{
			"currency": "USD",
			"headers": map[string]any{
				"Authorization": security.Mask,
			},
			"balance": map[string]any{"path": "/balance", "balance_path": "data.balance"},
			"catalog": map[string]any{"path": "/catalog", "items_path": "data"},
		},
	})
	if uRes["ok"] != true {
		t.Fatalf("update failed: %+v", uRes)
	}
	var dbKey, dbCfg string
	_ = store.DB.QueryRowContext(context.Background(), `SELECT api_key, config_json FROM suppliers WHERE id = ?`, supID).Scan(&dbKey, &dbCfg)
	openedKey, _ := store.OpenSecret(dbKey)
	openedCfg, _ := store.OpenSupplierConfig(dbCfg)
	if openedKey != "sup_secret_12345" {
		t.Fatalf("expected preserved api_key 'sup_secret_12345', got %q", openedKey)
	}
	if !strings.Contains(openedCfg, "secret_header_token") {
		t.Fatalf("expected MergeConfig to preserve Authorization secret, got %s", openedCfg)
	}

	// Point base_url to mock server (localhost skipped by direct SQL update for test call)
	_, _ = store.DB.ExecContext(context.Background(), `UPDATE suppliers SET base_url = ? WHERE id = ?`, supSrv.URL, supID)

	// 5. test action updates supplier status & balance
	testRes := callMCPTool(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":      "test",
		"supplier_id": supID,
	})
	if testRes["ok"] != true || testRes["amount"].(float64) != 123.45 {
		t.Fatalf("unexpected test result: %+v", testRes)
	}

	// 6. catalog action fetches & filters products
	catRes := callMCPTool(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action":      "catalog",
		"supplier_id": supID,
		"query":       "Claude",
	})
	if catRes["ok"] != true || int(catRes["total"].(float64)) != 1 {
		t.Fatalf("unexpected catalog result: %+v", catRes)
	}

	// 7. update missing supplier returns error (RowsAffected==0)
	if msg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_supplier", map[string]any{
		"action": "update", "supplier_id": 999999, "name": "Nope",
	}); !strings.Contains(msg, "不存在") {
		t.Fatalf("expected not-found error on missing supplier update, got: %s", msg)
	}
}

func TestMCPListConversationsAndMessages(t *testing.T) {
	h, cfg, store := setupMCPStore(t, nil)
	ctx := context.Background()
	_ = db.EnsureAICSMigrations(ctx, store.DB)

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('60001', '客服号', 'unb=60001', 'personal', 1, 'online')`)
	accID, _ := res.LastInsertId()
	future := db.FormatUTCTime(db.NowUTC().Add(30 * time.Minute))

	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, buyer_nick, item_title, last_message, unread_count, message_count, ai_paused_until)
		VALUES (?, 'conv_101', 'seller', 'buyer_1', '小王', 'GPT月卡', '请问怎么使用？', 2, 1, ?)
	`, accID, future)
	if err != nil {
		t.Fatalf("insert conv: %v", err)
	}
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, msg_type, payload_json)
		VALUES (?, 'msg_1', 'conv_101', 'buyer_1', 'in', '请问怎么使用？', 'text', '{"order_id":2491827364519283749}')
	`, accID)
	if err != nil {
		t.Fatalf("insert msg: %v", err)
	}

	convRes := callMCPTool(t, h, cfg.APIToken, "list_conversations", map[string]any{
		"account_id":  accID,
		"unread_only": true,
		"q":           "GPT",
	})
	if int(convRes["total"].(float64)) != 1 || int(convRes["unread_total"].(float64)) != 2 {
		t.Fatalf("unexpected list_conversations res: %+v", convRes)
	}
	items := convRes["items"].([]any)
	firstConv := items[0].(map[string]any)
	if firstConv["ai_paused"] != true {
		t.Fatalf("expected ai_paused=true, got %+v", firstConv)
	}

	recMsg := postRPC(t, h, cfg.APIToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "list_messages",
			"arguments": map[string]any{
				"account_id":      accID,
				"conversation_id": "conv_101",
			},
		},
	})
	if recMsg.Code != http.StatusOK || !strings.Contains(recMsg.Body.String(), "2491827364519283749") {
		t.Fatalf("expected 19-digit order_id preserved in message payload: code=%d body=%s", recMsg.Code, recMsg.Body.String())
	}
}

func TestMCPRunAutopilotAndWatchdog(t *testing.T) {
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	_ = db.EnsureAutopilotMigrations(context.Background(), store.DB)

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"sku": "UP_OOS", "name": "缺货测试", "stock": 0, "price": 10.0},
		})
	}))
	defer supSrv.Close()

	ctx := context.Background()
	supRes, _ := store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled) VALUES ('SupWD', 'generic_http', ?, 'wd_key', '{"auth":{"type":"none"},"product":{"path":"/p","item_path":"data","fields":{"sku":"sku","stock":"stock","price":"price"}}}', 1)`, supSrv.URL)
	supID, _ := supRes.LastInsertId()
	accRes, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status) VALUES ('70001', '巡检号', 'unb=70001', 'personal', 1, 'online')`)
	accID, _ := accRes.LastInsertId()
	prodRes, _ := store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, oos_strategy, auto_downshelf_on_oos, active) VALUES ('WD_SKU', '缺货测试', 20.0, 'supplier', ?, 'UP_OOS', 'downshelf', 1, 1)`, supID)
	prodID, _ := prodRes.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at) VALUES (?, ?, 'wd_item_1', '缺货测试商品', 20.0, 'online', '2026-01-01 00:00:00')`, accID, prodID)

	var downshelfCalls, notifyCalls atomic.Int32
	wd := &watchdog.Watchdog{
		Store: store,
		SupplierOpts: []suppliers.BuildOption{
			suppliers.WithHTTPClient(supSrv.Client()),
			suppliers.WithAllowPrivate(true),
		},
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelfCalls.Add(1)
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyCalls.Add(1)
			return nil
		},
	}

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_secret_token"
	cfg.AutomationEnabled = false

	h := mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc: fulfillment.NewService(store),
		Watchdog:   wd,
		NotifySvc:  notify.NewService(store),
		SupplierOpts: []suppliers.BuildOption{
			suppliers.WithHTTPClient(supSrv.Client()),
			suppliers.WithAllowPrivate(true),
		},
	})

	// 1. run_autopilot dry_run defaults (strictly read-only, zero DB mutations)
	for _, act := range []string{"autolist_tick", "growth_tick", "zombie_relist_tick"} {
		res := callMCPTool(t, h, cfg.APIToken, "run_autopilot", map[string]any{"action": act})
		if res["dry_run"] != true {
			t.Fatalf("run_autopilot(%s) expected dry_run=true by default, got %+v", act, res)
		}
	}
	var expCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM growth_experiments`).Scan(&expCnt)
	if expCnt != 0 {
		t.Fatalf("growth_tick dry_run must be strictly read-only, got %d experiments", expCnt)
	}

	// opportunities read-only
	oppRes := callMCPTool(t, h, cfg.APIToken, "run_autopilot", map[string]any{"action": "opportunities"})
	if oppRes["count"] == nil {
		t.Fatalf("expected opportunities count in %+v", oppRes)
	}

	// 2. run_watchdog status
	stRes := callMCPTool(t, h, cfg.APIToken, "run_watchdog", map[string]any{"action": "status"})
	if stRes["watchdog_configured"] != true {
		t.Fatalf("expected watchdog_configured=true, got %+v", stRes)
	}

	// 3. run_watchdog run defaults to dry_run=true (ProbeOnly: true -> 0 downshelf/notify calls)
	wdDry := callMCPTool(t, h, cfg.APIToken, "run_watchdog", map[string]any{"action": "run"})
	if wdDry["dry_run"] != true || wdDry["probe_only"] != true {
		t.Fatalf("expected dry_run=true and probe_only=true, got %+v", wdDry)
	}
	if downshelfCalls.Load() != 0 || notifyCalls.Load() != 0 {
		t.Fatalf("dry_run watchdog must not invoke DownshelfFn or NotifyFn, got ds=%d notify=%d", downshelfCalls.Load(), notifyCalls.Load())
	}

	// 4. run_watchdog live run blocked when automation_enabled=false
	wdBlocked := callMCPToolExpectError(t, h, cfg.APIToken, "run_watchdog", map[string]any{"action": "run", "dry_run": false})
	if !strings.Contains(wdBlocked, "总开关已关闭") {
		t.Fatalf("expected automation_enabled guard error, got: %s", wdBlocked)
	}

	// 5. Enable automation_enabled=true -> live run executes downshelf/notify
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")
	wdLive := callMCPTool(t, h, cfg.APIToken, "run_watchdog", map[string]any{"action": "run", "dry_run": false})
	if wdLive["dry_run"] != false || wdLive["probe_only"] != false {
		t.Fatalf("expected live watchdog run, got %+v", wdLive)
	}
	if downshelfCalls.Load() == 0 {
		t.Fatalf("expected live watchdog run to invoke DownshelfFn on OOS item; wdLive=%+v", wdLive)
	}

	// 6. run_autopilot scan defaults to dry_run=true (read-only) and dry_run=false counts as high-impact
	if !mcp.IsHighImpactToolCall("run_autopilot", map[string]any{"action": "scan", "dry_run": false}) {
		t.Fatalf("expected run_autopilot(scan, dry_run=false) to be high-impact")
	}
	if mcp.IsHighImpactToolCall("run_autopilot", map[string]any{"action": "scan"}) {
		t.Fatalf("expected run_autopilot(scan) with omitted dry_run to default to dry_run=true (not high-impact)")
	}
	scanDry := callMCPTool(t, h, cfg.APIToken, "run_autopilot", map[string]any{"action": "scan"})
	if scanDry["dry_run"] != true {
		t.Fatalf("expected scan default dry_run=true, got %+v", scanDry)
	}

	// 7. manage_listing publish validates DB-stored image_paths against traversal/SSRF
	badListRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, quantity, image_paths, status)
		VALUES (?, '恶意图片草稿', '描述', 10.0, 1, '["/etc/passwd"]', 'draft')
	`, accID)
	if err != nil {
		t.Fatalf("insert bad listing: %v", err)
	}
	badListID, _ := badListRes.LastInsertId()
	if msg := callMCPToolExpectError(t, h, cfg.APIToken, "manage_listing", map[string]any{
		"action":     "publish",
		"listing_id": badListID,
		"dry_run":    true,
	}); msg == "" {
		t.Fatalf("expected manage_listing publish to reject unsafe DB image_paths")
	}
}
