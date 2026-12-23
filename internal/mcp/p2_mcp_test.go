package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func postMCPRPC(t *testing.T, h http.Handler, token string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func callMCPTool(t *testing.T, h http.Handler, token, toolName string, args map[string]any) (map[string]any, string) {
	t.Helper()
	rec := postMCPRPC(t, h, token, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("tools/call %s HTTP %d: %s", toolName, rec.Code, rec.Body.String())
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
		t.Fatalf("unmarshal rpcResp: %v body=%s", err, rec.Body.String())
	}
	if rpcResp.Error != nil {
		return nil, rpcResp.Error.Message
	}
	if len(rpcResp.Result.Content) == 0 {
		return nil, ""
	}
	txt := rpcResp.Result.Content[0].Text
	if rpcResp.Result.IsError {
		return nil, txt
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(txt), &parsed); err != nil {
		return nil, txt
	}
	return parsed, ""
}

func makeMCPTinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.Set(x, y, color.RGBA{R: 50, G: 100, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestP2MCP_ManageProductBindingsAndProductSync(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mockSup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/prod/sku-ok":
			_, _ = w.Write([]byte(`{"id":"sku-ok","name":"MCP OK SKU","price":15.5,"stock":12,"inStock":true,"requiresEmail":false}`))
		case "/prod/sku-email":
			_, _ = w.Write([]byte(`{"id":"sku-email","name":"MCP Email SKU","price":10.0,"stock":5,"inStock":true,"requiresEmail":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSup.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	supRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('MCPSup', 'generic_http', ?, 'k', '{"allow_private_network":true,"currency":"CNY","product":{"path":"/prod/{upstream_sku}"}}', 1, ?, ?)
	`, mockSup.URL, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := supRes.LastInsertId()

	sup2Res, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('MCPSup2', 'generic_http', ?, 'k2', '{"allow_private_network":true,"currency":"CNY","product":{"path":"/prod/{upstream_sku}"}}', 1, ?, ?)
	`, mockSup.URL, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier 2: %v", err)
	}
	sup2ID, _ := sup2Res.LastInsertId()

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_p2_token"
	h := NewHandlerWithOptions(cfg, store, &HandlerOptions{
		FulfillSvc:   fulfillment.NewService(store),
		SupplierOpts: []suppliers.BuildOption{suppliers.WithAllowPrivate(true)},
	})

	// 1. manage_product create with delivery_method="auto" -> syncs primary binding
	prodRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action":            "create",
		"sku_code":          "MCP-MULTI-1",
		"name":              "MCP Multi Product",
		"default_price_cny": 35.0,
		"delivery_mode":     "supplier",
		"delivery_method":   "auto",
		"warranty_type":     "first_login",
		"supplier_id":       supID,
		"upstream_sku":      "sku-ok",
	})
	if errMsg != "" || prodRes["ok"] != true {
		t.Fatalf("manage_product create failed: res=%+v err=%q", prodRes, errMsg)
	}
	prodID := int64(prodRes["id"].(float64))

	// List bindings -> 1 synced primary binding
	listRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":     "list",
		"product_id": prodID,
	})
	if errMsg != "" {
		t.Fatalf("manage_product_bindings list err=%q", errMsg)
	}
	if int(listRes["count"].(float64)) != 1 {
		t.Fatalf("expected 1 primary binding, got %+v", listRes)
	}

	// 2. Invalid warranty_tier -> rejected
	_, badErr := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":        "create",
		"product_id":    prodID,
		"supplier_id":   sup2ID,
		"upstream_sku":  "sku-ok",
		"warranty_tier": "bogus_tier",
	})
	if badErr == "" {
		t.Fatalf("expected invalid warranty_tier error")
	}

	// 3. Create secondary binding -> defaults verified=false
	createRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":          "create",
		"product_id":      prodID,
		"supplier_id":     sup2ID,
		"upstream_sku":    "sku-ok",
		"warranty_tier":   "first_login",
		"delivery_method": "auto",
		"priority":        2,
	})
	if errMsg != "" {
		t.Fatalf("manage_product_bindings create err=%q", errMsg)
	}
	bMap := createRes["binding"].(map[string]any)
	bID := int64(bMap["id"].(float64))
	if bMap["verified"] != false {
		t.Fatalf("expected verified=false by default, got %+v", bMap)
	}

	// 4. Verify binding -> ok=true, verified=true, last_cost_cny=15.5
	verifyRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":     "verify",
		"product_id": prodID,
		"binding_id": bID,
	})
	if errMsg != "" || verifyRes["ok"] != true {
		t.Fatalf("manage_product_bindings verify failed: res=%+v err=%q", verifyRes, errMsg)
	}
	vBind := verifyRes["binding"].(map[string]any)
	if vBind["verified"] != true || vBind["last_cost_cny"].(float64) != 15.5 {
		t.Fatalf("unexpected verified binding: %+v", vBind)
	}

	// 5. Update & verify email-conflict binding -> ok=false
	updRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":       "update",
		"product_id":   prodID,
		"binding_id":   bID,
		"upstream_sku": "sku-email",
	})
	if errMsg != "" || updRes["ok"] != true {
		t.Fatalf("manage_product_bindings update err=%q", errMsg)
	}
	verifyConflict, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":     "verify",
		"product_id": prodID,
		"binding_id": bID,
	})
	if errMsg != "" || verifyConflict["ok"] != false {
		t.Fatalf("expected email conflict to return ok=false, got res=%+v err=%q", verifyConflict, errMsg)
	}

	// 6. Delete secondary binding
	delRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product_bindings", map[string]any{
		"action":     "delete",
		"product_id": prodID,
		"binding_id": bID,
	})
	if errMsg != "" || delRes["ok"] != true {
		t.Fatalf("manage_product_bindings delete failed: res=%+v err=%q", delRes, errMsg)
	}
}

func TestP2MCP_ManageListingPublishOCRBlock(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dataDir := t.TempDir()
	uploadsDir := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uploadsDir, "qr.png"), makeMCPTinyPNG(t), 0o644); err != nil {
		t.Fatalf("write qr.png: %v", err)
	}

	mockOCR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"extracted_text\":\"加微信扫码\",\"has_qr_code\":true,\"has_contact_info\":true,\"has_external_url\":false,\"has_watermark\":false,\"risk_notes\":\"二维码\"}"}}]}`))
	}))
	defer mockOCR.Close()

	mcpOCRHTTPClient = mockOCR.Client()
	t.Cleanup(func() { mcpOCRHTTPClient = nil })

	_ = store.SetSetting(ctx, "image_ocr_enabled", "true")
	_ = store.SetSetting(ctx, "image_ocr_base_url", mockOCR.URL)
	_ = store.SetSetting(ctx, "image_ocr_api_key", "sk-mcp-ocr")
	_ = store.SetSetting(ctx, "image_ocr_model", "gpt-4o-mini")

	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-mcp-ocr', 'MCPOCRAcc', 'unb=123', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := accRes.LastInsertId()

	listRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, quantity, image_paths, status, created_at, updated_at)
		VALUES (?, 'OCR 测试商品', '描述', 18.0, 1, '["/uploads/qr.png"]', 'draft', ?, ?)
	`, accID, nowStr, nowStr)
	listingID, _ := listRes.LastInsertId()

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_p2_token"
	cfg.DataDir = dataDir
	h := NewHandler(cfg, store, fulfillment.NewService(store), nil, nil)

	_, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_listing", map[string]any{
		"action":     "publish",
		"listing_id": listingID,
		"dry_run":    false,
	})
	if errMsg == "" || !strings.Contains(errMsg, "主图 OCR 合规拦截") {
		t.Fatalf("expected OCR block error before PublishItem, got %q", errMsg)
	}
}

func TestP2MCP_ManageInventoryAndProductTriggerOutboundSync(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var hookCalls atomic.Int32
	mockHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hookCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer mockHook.Close()

	mcpChannelSyncOpts = []channels.OutboundSyncOptions{{
		HTTPClient:   mockHook.Client(),
		AllowPrivate: true,
	}}
	t.Cleanup(func() { mcpChannelSyncOpts = nil })

	nowStr := db.FormatUTCTime(db.NowUTC())
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, config_json, created_at, updated_at)
		VALUES ('mcp-ch', 'MCP Outbound', 'inbound', 1, ?, ?, ?)
	`, `{"outbound_webhook_url":"`+mockHook.URL+`/push","outbound_map":{"MCP-INV-1":"ext-inv-1"}}`, nowStr, nowStr); err != nil {
		t.Fatalf("insert channel: %v", err)
	}

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_p2_token"
	h := NewHandler(cfg, store, fulfillment.NewService(store), nil, nil)

	prodRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action":            "create",
		"sku_code":          "MCP-INV-1",
		"name":              "MCP Stock Prod",
		"default_price_cny": 20.0,
		"delivery_mode":     "stock",
		"active":            true,
	})
	if errMsg != "" {
		t.Fatalf("manage_product create err=%q", errMsg)
	}
	prodID := int64(prodRes["id"].(float64))

	invRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_inventory", map[string]any{
		"action":     "import",
		"product_id": prodID,
		"lines":      []string{"MCP-CARD-1", "MCP-CARD-2"},
	})
	if errMsg != "" || invRes["ok"] != true {
		t.Fatalf("manage_inventory import failed: res=%+v err=%q", invRes, errMsg)
	}
	channels.FlushOutboundSync()
	if hookCalls.Load() < 1 {
		t.Fatalf("expected manage_inventory import to trigger outbound sync, calls=%d", hookCalls.Load())
	}

	updRes, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_product", map[string]any{
		"action":            "update",
		"product_id":        prodID,
		"default_price_cny": 28.0,
	})
	if errMsg != "" || updRes["ok"] != true {
		t.Fatalf("manage_product update failed: res=%+v err=%q", updRes, errMsg)
	}
	channels.FlushOutboundSync()
	if hookCalls.Load() < 2 {
		t.Fatalf("expected manage_product update to trigger outbound sync, calls=%d", hookCalls.Load())
	}
}

func TestP2MCP_ManageItemEditOCRBlock(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dataDir := t.TempDir()
	uploadsDir := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uploadsDir, "qr.png"), makeMCPTinyPNG(t), 0o644); err != nil {
		t.Fatalf("write qr.png: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-mcp-item-ocr', 'MCPItemOCRAcc', 'unb=123', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_p2_token"
	cfg.DataDir = dataDir
	h := NewHandler(cfg, store, fulfillment.NewService(store), nil, nil)

	// 1. Fail-closed when image_ocr_enabled=true but OCR interface is unconfigured.
	_ = store.SetSetting(ctx, "image_ocr_enabled", "true")
	_, errMsg := callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":      "edit",
		"account_id":  accID,
		"item_id":     "item-ocr-1",
		"image_paths": []string{"/uploads/qr.png"},
		"dry_run":     false,
	})
	if errMsg == "" || !strings.Contains(errMsg, "主图 OCR 合规拦截") {
		t.Fatalf("expected OCR fail-closed config error on manage_item edit, got %q", errMsg)
	}

	// 2. Fail-closed when OCR is configured and detects QR code / risky image.
	var ocrCalls atomic.Int32
	mockOCR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ocrCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"extracted_text\":\"加微信扫码\",\"has_qr_code\":true,\"has_contact_info\":true,\"has_external_url\":false,\"has_watermark\":false,\"risk_notes\":\"二维码\"}"}}]}`))
	}))
	defer mockOCR.Close()

	mcpOCRHTTPClient = mockOCR.Client()
	t.Cleanup(func() { mcpOCRHTTPClient = nil })

	_ = store.SetSetting(ctx, "image_ocr_base_url", mockOCR.URL)
	_ = store.SetSetting(ctx, "image_ocr_api_key", "sk-mcp-item-ocr")
	_ = store.SetSetting(ctx, "image_ocr_model", "gpt-4o-mini")

	_, errMsg = callMCPTool(t, h, cfg.APIToken, "manage_item", map[string]any{
		"action":      "edit",
		"account_id":  accID,
		"item_id":     "item-ocr-1",
		"image_paths": []string{"/uploads/qr.png"},
		"dry_run":     false,
	})
	if errMsg == "" || !strings.Contains(errMsg, "主图 OCR 合规拦截") {
		t.Fatalf("expected OCR block error on manage_item edit, got %q", errMsg)
	}
	if ocrCalls.Load() == 0 {
		t.Fatalf("expected mock OCR endpoint to be called")
	}
}
