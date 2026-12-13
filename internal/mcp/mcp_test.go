package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/mcp"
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
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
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
