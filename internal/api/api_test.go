package api_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func setupTestServer(t *testing.T) (*api.Server, http.Handler, *config.Settings) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "supersecretpassword"
	cfg.APIToken = "xy_test_bearer_token_12345"
	cfg.DataDir = t.TempDir()
	cfg.UploadsDir = cfg.DataDir + "/uploads"

	mockFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>xyhub-spa</body></html>")},
	}

	srv := api.NewServer(cfg, store, &api.Options{WebFS: mockFS})
	return srv, srv.Router(), cfg
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAuthAndHealthAndDashboard(t *testing.T) {
	_, router, cfg := setupTestServer(t)

	// 1. Public health
	rec := doJSON(t, router, http.MethodGet, "/api/health", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health = %d, want 200", rec.Code)
	}

	// 2. Unauthorized dashboard
	rec = doJSON(t, router, http.MethodGet, "/api/dashboard", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/dashboard = %d, want 401", rec.Code)
	}

	// 3. Bearer token auth
	rec = doJSON(t, router, http.MethodGet, "/api/dashboard", nil, map[string]string{
		"Authorization": "Bearer " + cfg.APIToken,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer GET /api/dashboard = %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Session login + CSRF enforcement
	rec = doJSON(t, router, http.MethodPost, "/api/auth/login", map[string]string{
		"username": cfg.AdminUsername,
		"password": cfg.AdminPassword,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/login = %d: %s", rec.Code, rec.Body.String())
	}
	var loginResp struct {
		OK        bool   `json:"ok"`
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &loginResp)
	if !loginResp.OK || loginResp.CSRFToken == "" {
		t.Fatalf("unexpected login response: %s", rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie")
	}

	// Mutating request without CSRF -> 403
	rec = doJSON(t, router, http.MethodPost, "/api/compliance/scan", map[string]string{"title": "hello"}, nil, cookies...)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF POST = %d, want 403", rec.Code)
	}

	// Mutating request WITH CSRF -> 200
	rec = doJSON(t, router, http.MethodPost, "/api/compliance/scan", map[string]string{
		"title": "ChatGPT 账号 加V 联系",
	}, map[string]string{"X-CSRF-Token": loginResp.CSRFToken}, cookies...)
	if rec.Code != http.StatusOK {
		t.Fatalf("CSRF POST /api/compliance/scan = %d: %s", rec.Code, rec.Body.String())
	}
	var scanResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &scanResp)
	if scanResp["verdict"] != "block" || scanResp["risk_level"] != "high" {
		t.Fatalf("expected block/high verdict, got %v", scanResp)
	}

	// SPA fallback on /redeem
	rec = doJSON(t, router, http.MethodGet, "/redeem", nil, nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("xyhub-spa")) {
		t.Fatalf("SPA fallback /redeem failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRedeemCodeE2EAndEvidencePackAndProfit(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Create stock product
	rec := doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "GPT-PLUS-1M",
		"name":              "AI 效率工具月卡",
		"default_price_cny": 68.0,
		"delivery_mode":     "stock",
		"delivery_template": "您的凭证：{content}",
		"warranty_type":     "first_login",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create product failed: %d %s", rec.Code, rec.Body.String())
	}
	var prod struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &prod)
	if prod.ID <= 0 {
		t.Fatalf("invalid product id: %s", rec.Body.String())
	}

	// 2. Import inventory
	rec = doJSON(t, router, http.MethodPost, "/api/inventory", map[string]any{
		"product_id": prod.ID,
		"lines":      []string{"CARD-ALPHA-001", "CARD-BETA-002"},
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("import inventory failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Generate redeem code
	rec = doJSON(t, router, http.MethodPost, "/api/redeem-codes", map[string]any{
		"product_id": prod.ID,
		"count":      1,
		"price_cny":  68.0,
		"channel":    "redeem",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create redeem codes failed: %d %s", rec.Code, rec.Body.String())
	}
	var genResp struct {
		OK    bool `json:"ok"`
		Codes []struct {
			Code string `json:"code"`
		} `json:"codes"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &genResp)
	if !genResp.OK || len(genResp.Codes) != 1 {
		t.Fatalf("unexpected redeem code gen: %s", rec.Body.String())
	}
	code := genResp.Codes[0].Code

	// 4. Public redeem (first time)
	rec = doJSON(t, router, http.MethodPost, "/api/public/redeem", map[string]any{
		"code": code,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("public redeem failed: %d %s", rec.Code, rec.Body.String())
	}
	var redeem1 struct {
		OK               bool   `json:"ok"`
		DeliveredContent string `json:"delivered_content"`
		Reused           bool   `json:"reused"`
		OrderID          int64  `json:"order_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &redeem1)
	if !redeem1.OK || redeem1.Reused || redeem1.DeliveredContent != "您的凭证：CARD-ALPHA-001" {
		t.Fatalf("unexpected first redeem: %+v", redeem1)
	}

	// 5. Public redeem (24h idempotent re-query)
	rec = doJSON(t, router, http.MethodPost, "/api/public/redeem", map[string]any{
		"code": code,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("second public redeem failed: %d %s", rec.Code, rec.Body.String())
	}
	var redeem2 struct {
		OK               bool   `json:"ok"`
		DeliveredContent string `json:"delivered_content"`
		Reused           bool   `json:"reused"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &redeem2)
	if !redeem2.OK || !redeem2.Reused || redeem2.DeliveredContent != redeem1.DeliveredContent {
		t.Fatalf("expected idempotent re-query, got: %+v", redeem2)
	}

	// 6. Evidence Pack for the redeemed order
	rec = doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/orders/%d/evidence-pack", redeem1.OrderID), nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("evidence-pack failed: %d %s", rec.Code, rec.Body.String())
	}
	var evPack struct {
		OrderNo         string `json:"order_no"`
		MarkdownSummary string `json:"markdown_summary"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &evPack)
	if evPack.OrderNo == "" || evPack.MarkdownSummary == "" {
		t.Fatalf("empty evidence pack: %s", rec.Body.String())
	}

	// 7. Profit analytics
	rec = doJSON(t, router, http.MethodGet, "/api/analytics/profit?days=30&fx=7.25", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("profit analytics failed: %d %s", rec.Code, rec.Body.String())
	}
	var profit struct {
		Summary struct {
			OrdersCount     int     `json:"orders_count"`
			GrossRevenueCNY float64 `json:"gross_revenue_cny"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &profit)
	if profit.Summary.OrdersCount != 1 || profit.Summary.GrossRevenueCNY != 68.0 {
		t.Fatalf("unexpected profit summary: %s", rec.Body.String())
	}
}

func TestSellAuthWebhookE2E(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Create product + stock
	rec := doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "SA-SKU-1",
		"name":              "SellAuth Digital Key",
		"default_price_cny": 50.0,
		"delivery_mode":     "stock",
		"delivery_template": "{content}",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create product: %d %s", rec.Code, rec.Body.String())
	}
	var prod struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &prod)

	_ = doJSON(t, router, http.MethodPost, "/api/inventory", map[string]any{
		"product_id": prod.ID,
		"lines":      []string{"SA-KEY-9999"},
	}, authHdr)

	// 2. Create SellAuth channel config
	secret := "sellauth_hmac_secret_xyz"
	rec = doJSON(t, router, http.MethodPost, "/api/channels", map[string]any{
		"code":    "sellauth",
		"name":    "SellAuth Store",
		"kind":    "sellauth",
		"enabled": true,
		"secret":  secret,
		"config": map[string]any{
			"product_map": map[string]any{"var_100": "SA-SKU-1"},
			"fx":          7.2,
		},
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create channel: %d %s", rec.Code, rec.Body.String())
	}
	var chResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &chResp)
	if chResp["has_secret"] != true {
		t.Fatalf("expected has_secret=true, got %v", chResp)
	}
	if _, leaked := chResp["secret"]; leaked {
		t.Fatalf("secret should be masked from channel response")
	}

	// 3. Call SellAuth webhook with valid HMAC-SHA256
	payloadBytes, _ := json.Marshal(map[string]any{
		"invoice_id": "INV-888",
		"variant_id": "var_100",
		"email":      "buyer@example.com",
		"amount":     10.0,
		"currency":   "USD",
	})
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payloadBytes)
	sig := hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/sellauth", bytes.NewReader(payloadBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-SellAuth-Signature", sig)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sellauth webhook = %d: %s", rec.Code, rec.Body.String())
	}
	var saResp struct {
		OK               bool   `json:"ok"`
		DeliveredContent string `json:"delivered_content"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &saResp)
	if !saResp.OK || saResp.DeliveredContent != "SA-KEY-9999" {
		t.Fatalf("unexpected sellauth response: %+v", saResp)
	}

	// 4. Invalid signature -> 401
	badReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/sellauth", bytes.NewReader(payloadBytes))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("X-SellAuth-Signature", "deadbeef")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("bad hmac = %d, want 401", badRec.Code)
	}
}

func TestComplianceV21Endpoints(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Default 37 rules seeded
	rec := doJSON(t, router, http.MethodGet, "/api/compliance/rules?mode=all", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("list rules: %d %s", rec.Code, rec.Body.String())
	}
	var rules []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &rules)
	if len(rules) != 55 {
		t.Fatalf("expected 55 seeded rules, got %d", len(rules))
	}

	// 2. Scan returns replacement, reason, evidence_source, sanitized_title
	rec = doJSON(t, router, http.MethodPost, "/api/compliance/scan", map[string]any{
		"title":       "ChatGPT 成品号 AVX512",
		"description": "加V联系 官方直充",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan: %d %s", rec.Code, rec.Body.String())
	}
	var scanResp struct {
		SanitizedTitle       string `json:"sanitized_title"`
		SanitizedDescription string `json:"sanitized_description"`
		Hits                 []struct {
			Word           string `json:"word"`
			MatchedText    string `json:"matched_text"`
			Replacement    string `json:"replacement"`
			Reason         string `json:"reason"`
			EvidenceSource string `json:"evidence_source"`
		} `json:"hits"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &scanResp)
	if scanResp.SanitizedTitle != "AI智能助手 个人独立版 AVX512" {
		t.Fatalf("unexpected sanitized_title: %q", scanResp.SanitizedTitle)
	}
	if scanResp.SanitizedDescription != "站内私信联系 正规权益开通" {
		t.Fatalf("unexpected sanitized_description: %q", scanResp.SanitizedDescription)
	}
	if len(scanResp.Hits) != 4 {
		t.Fatalf("expected 4 hits, got %+v", scanResp.Hits)
	}

	// 3. Add whitelist and verify scan respects it
	rec = doJSON(t, router, http.MethodPost, "/api/compliance/rules", map[string]any{
		"term": "ChatGPT",
		"mode": "whitelist",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert whitelist: %d %s", rec.Code, rec.Body.String())
	}
	var wlRule struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wlRule)

	rec = doJSON(t, router, http.MethodPost, "/api/compliance/scan", map[string]any{
		"title": "ChatGPT 体验",
	}, authHdr)
	_ = json.Unmarshal(rec.Body.Bytes(), &scanResp)
	if len(scanResp.Hits) != 0 {
		t.Fatalf("expected 0 hits after whitelisting ChatGPT, got %+v", scanResp.Hits)
	}

	// 4. Patch & delete rule
	rec = doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/compliance/rules/%d", wlRule.ID), map[string]any{
		"enabled": false,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch rule: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodDelete, fmt.Sprintf("/api/compliance/rules/%d", wlRule.ID), nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete rule: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Audit insights endpoint
	rec = doJSON(t, router, http.MethodGet, "/api/compliance/audit-insights", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit-insights: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRecallChatMessageValidation(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	now := db.NowUTC()
	nowStr := db.FormatUTCTime(now)

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('10001', '测试卖家', 'unb=10001; _m_h5_tk=abc_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// 1. Inbound message -> 400
	inRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, handled, created_at, msg_type, source, payload_json)
		VALUES (?, 'msg-in-1', 'conv-1', '20002', 'in', '你好', 1, ?, 'text', 'live', '{}')
	`, accID, nowStr)
	inID, _ := inRes.LastInsertId()
	rec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/chat/messages/%d/recall", inID), map[string]any{}, authHdr)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for inbound recall, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Old outbound message (> 2 minutes) -> 400
	oldStr := db.FormatUTCTime(now.Add(-5 * time.Minute))
	oldRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, handled, created_at, msg_type, source, payload_json)
		VALUES (?, 'msg-out-old', 'conv-1', '10001', 'out', '很久以前', 1, ?, 'text', 'manual', '{}')
	`, accID, oldStr)
	oldID, _ := oldRes.LastInsertId()
	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/chat/messages/%d/recall", oldID), map[string]any{}, authHdr)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >2m recall, got %d %s", rec.Code, rec.Body.String())
	}

	// 3. Already recalled outbound message -> 200 idempotent
	alrRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, handled, created_at, msg_type, source, payload_json)
		VALUES (?, 'msg-out-recalled', 'conv-1', '10001', 'out', '已撤回内容', 1, ?, 'text', 'manual', '{"recalled":true}')
	`, accID, nowStr)
	alrID, _ := alrRes.LastInsertId()
	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/chat/messages/%d/recall", alrID), map[string]any{}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 idempotent recall, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSettingsAIProxyURLAndClearAPIKey(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Save AI settings including ai_proxy_url
	rec := doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"ai_base_url":  "https://generativelanguage.googleapis.com/v1beta/openai",
		"ai_api_key":   "AIza-secret-settings-key",
		"ai_model":     "gemini-2.5-flash",
		"ai_proxy_url": "http://192.168.31.85:6152",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("AIza-secret-settings-key")) {
		t.Fatalf("PATCH /api/settings leaked raw API key: %s", rec.Body.String())
	}
	var eff struct {
		AIBaseURL   string `json:"ai_base_url"`
		AIAPIKeySet bool   `json:"ai_api_key_set"`
		AIModel     string `json:"ai_model"`
		AIProxyURL  string `json:"ai_proxy_url"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &eff)
	if !eff.AIAPIKeySet || eff.AIProxyURL != "http://192.168.31.85:6152" || eff.AIModel != "gemini-2.5-flash" {
		t.Fatalf("unexpected settings response: %+v", eff)
	}

	// 2. Patching with empty ai_api_key without clear_ai_api_key preserves existing key
	rec = doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"ai_api_key": "",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings empty key = %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &eff)
	if !eff.AIAPIKeySet {
		t.Fatalf("expected ai_api_key_set to remain true when clear_ai_api_key is false")
	}

	// 3. Patching with clear_ai_api_key=true clears the key
	rec = doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"clear_ai_api_key": true,
		"ai_proxy_url":     "socks5h://127.0.0.1:1080",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings clear = %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &eff)
	if eff.AIAPIKeySet {
		t.Fatalf("expected ai_api_key_set=false after clear_ai_api_key=true")
	}
	if eff.AIProxyURL != "socks5h://127.0.0.1:1080" {
		t.Fatalf("expected updated ai_proxy_url, got %q", eff.AIProxyURL)
	}

	// 4. PUT /api/ai-cs/config also persists ai_proxy_url and ai_api_key cleanly
	rec = doJSON(t, router, http.MethodPut, "/api/ai-cs/config", map[string]any{
		"ai_base_url":  "https://api.openai.com/v1",
		"ai_api_key":   "sk-aics-key-123",
		"ai_model":     "gpt-4o-mini",
		"ai_proxy_url": "http://192.168.31.85:6152",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/ai-cs/config = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-aics-key-123")) {
		t.Fatalf("PUT /api/ai-cs/config leaked raw API key")
	}
	var aicsResp struct {
		BaseURL   string `json:"ai_base_url"`
		APIKeySet bool   `json:"ai_api_key_set"`
		Model     string `json:"ai_model"`
		ProxyURL  string `json:"ai_proxy_url"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &aicsResp)
	if !aicsResp.APIKeySet || aicsResp.ProxyURL != "http://192.168.31.85:6152" || aicsResp.Model != "gpt-4o-mini" {
		t.Fatalf("unexpected PUT /api/ai-cs/config response: %+v", aicsResp)
	}
}

func TestPostAITestEndpoint(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	var seenAuth string
	var seenMaxTokens float64
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if v, ok := payload["max_tokens"].(float64); ok {
			seenMaxTokens = v
		}
		if r.URL.Path == "/fail/chat/completions" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key sk-override-secret-key"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
	}))
	defer mockLLM.Close()

	// Save effective settings first
	rec := doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"ai_base_url": mockLLM.URL + "/v1/chat/completions",
		"ai_api_key":  "AIza-saved-secret-key",
		"ai_model":    "gemini-2.5-flash",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d: %s", rec.Code, rec.Body.String())
	}

	// 1. POST /api/ai/test with empty body falls back to saved settings
	rec = doJSON(t, router, http.MethodPost, "/api/ai/test", map[string]any{}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/test = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("AIza-saved-secret-key")) {
		t.Fatalf("POST /api/ai/test leaked saved API key: %s", rec.Body.String())
	}
	var testResp struct {
		OK        bool   `json:"ok"`
		Model     string `json:"model"`
		BaseURL   string `json:"base_url"`
		Reply     string `json:"reply"`
		LatencyMs int64  `json:"latency_ms"`
		Message   string `json:"message"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &testResp)
	if !testResp.OK || testResp.Reply != "OK" || testResp.Model != "gemini-2.5-flash" {
		t.Fatalf("unexpected POST /api/ai/test success response: %+v", testResp)
	}
	if testResp.BaseURL != mockLLM.URL+"/v1" {
		t.Fatalf("expected normalized base_url %q, got %q", mockLLM.URL+"/v1", testResp.BaseURL)
	}
	if seenAuth != "Bearer AIza-saved-secret-key" {
		t.Fatalf("unexpected Authorization header: %q", seenAuth)
	}
	if seenMaxTokens != 1024 {
		t.Fatalf("expected gemini max_tokens bumped to 1024, got %v", seenMaxTokens)
	}

	// 2. POST /api/ai/test with override failing endpoint scrubs API key
	rec = doJSON(t, router, http.MethodPost, "/api/ai/test", map[string]any{
		"ai_base_url": mockLLM.URL + "/fail",
		"ai_api_key":  "sk-override-secret-key",
		"ai_model":    "gpt-4o-mini",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/test failure = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-override-secret-key")) {
		t.Fatalf("POST /api/ai/test leaked override API key: %s", rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &testResp)
	if testResp.OK {
		t.Fatalf("expected ok=false on 401, got %+v", testResp)
	}
	if !bytes.Contains([]byte(testResp.Message), []byte("invalid api key")) {
		t.Fatalf("expected parsed error message, got %q", testResp.Message)
	}
}

func TestSupplierCatalogEndpointsAndPresetPublishDryRun(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// Mock upstream supplier returning 3 products
	mockSupplier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/products" {
			_, _ = w.Write([]byte(`{"products":[
				{"id":"sku_a","name":"Product A","price":1.5,"inStock":true},
				{"id":"sku_b","name":"Product B","price":2.0,"inStock":false},
				{"id":"sku_c","name":"Product C","price":3.0,"inStock":true}
			]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockSupplier.Close()

	// Create supplier
	rec := doJSON(t, router, http.MethodPost, "/api/suppliers", map[string]any{
		"name":     "MockSupplier",
		"adapter":  "generic_http",
		"base_url": mockSupplier.URL,
		"api_key":  "mock-key",
		"config": map[string]any{
			"allow_private_network": true,
			"currency":              "USD",
			"fx":                    7.1,
			"auth":     map[string]any{"type": "header", "name": "X-API-Key"},
			"catalog": map[string]any{
				"path":       "/products",
				"items_path": "products",
			},
		},
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/suppliers = %d: %s", rec.Code, rec.Body.String())
	}
	var sup struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sup)

	// 1. Single supplier catalog returns BOTH items and products uncapped
	rec = doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/suppliers/%d/catalog", sup.ID), nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/suppliers/%d/catalog = %d: %s", sup.ID, rec.Code, rec.Body.String())
	}
	var catResp struct {
		OK       bool             `json:"ok"`
		Supported bool            `json:"supported"`
		Total    int              `json:"total"`
		Items    []map[string]any `json:"items"`
		Products []map[string]any `json:"products"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &catResp)
	if !catResp.OK || !catResp.Supported || catResp.Total != 3 || len(catResp.Items) != 3 || len(catResp.Products) != 3 {
		t.Fatalf("unexpected single catalog response: %+v", catResp)
	}

	// 2. Aggregated all-suppliers catalog returns all items tagged with supplier_id & supplier_name
	rec = doJSON(t, router, http.MethodGet, "/api/suppliers/catalog", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/suppliers/catalog = %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &catResp)
	if !catResp.OK || catResp.Total != 3 || len(catResp.Items) != 3 {
		t.Fatalf("unexpected all catalog response: %+v", catResp)
	}
	if catResp.Items[0]["supplier_name"] != "MockSupplier" {
		t.Fatalf("expected supplier_name MockSupplier, got %v", catResp.Items[0]["supplier_name"])
	}

	// 3. Preset card dry-run publish on personal seller clamps effective_quantity to 1
	nowStr := db.FormatUTCTime(db.NowUTC())
	resAcc, err := srv.Store.DB.Exec(`
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc_personal_1', '个人测试号', 'unb=123; _m_h5_tk=abc_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := resAcc.LastInsertId()

	rec = doJSON(t, router, http.MethodPost, "/api/listings", map[string]any{
		"account_id":  accID,
		"title":       "Notion Plus 1年",
		"description": "测试卡片",
		"price_cny":   13.9,
		"quantity":    10,
		"category_id": "50023904",
		"is_preset":   true,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/listings = %d: %s", rec.Code, rec.Body.String())
	}
	var createdListing struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createdListing)

	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/listings/%d/publish", createdListing.ID), map[string]any{
		"dry_run":    true,
		"account_id": accID,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/listings/%d/publish = %d: %s", createdListing.ID, rec.Code, rec.Body.String())
	}
	var dryResp struct {
		OK                bool `json:"ok"`
		EffectiveQuantity int  `json:"effective_quantity"`
		QuantityAdjusted  bool `json:"quantity_adjusted"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dryResp)
	if !dryResp.OK || dryResp.EffectiveQuantity != 1 || !dryResp.QuantityAdjusted {
		t.Fatalf("expected dry-run personal clamp to 1, got %+v", dryResp)
	}
}

func TestAIModelsEndpointAndSettingsPersistenceAndAuditFixes(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Mock LLM /models endpoint
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			if r.Header.Get("Authorization") != "Bearer sk-models-saved-key" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"bad token sk-override-bad-key"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini","owned_by":"openai"},{"id":"models/gemini-2.5-flash","owned_by":"google"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockLLM.Close()

	// 2. PATCH /api/settings persists message_jitter_enabled, fx_rate_usd_cny, watchdog_interval_sec
	rec := doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"ai_base_url":            mockLLM.URL + "/v1",
		"ai_api_key":             "sk-models-saved-key",
		"ai_proxy_url":           "http://127.0.0.1:1", // unreachable proxy to test explicit clear override
		"message_jitter_enabled": false,
		"fx_rate_usd_cny":        7.35,
		"watchdog_interval_sec":  900,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d: %s", rec.Code, rec.Body.String())
	}
	var st struct {
		MessageJitterEnabled bool    `json:"message_jitter_enabled"`
		FXRateUSDCNY         float64 `json:"fx_rate_usd_cny"`
		WatchdogIntervalSec  int     `json:"watchdog_interval_sec"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st.MessageJitterEnabled || st.FXRateUSDCNY != 7.35 || st.WatchdogIntervalSec != 900 {
		t.Fatalf("settings did not persist new fields: %+v", st)
	}

	// GET /api/watchdog/status reflects watchdog_interval_sec
	rec = doJSON(t, router, http.MethodGet, "/api/watchdog/status", nil, authHdr)
	var wdResp struct {
		IntervalSec int `json:"interval_sec"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wdResp)
	if wdResp.IntervalSec != 900 {
		t.Fatalf("expected watchdog interval_sec=900, got %d", wdResp.IntervalSec)
	}

	// 3. POST /api/ai/models with explicit empty ai_proxy_url overrides unreachable saved proxy
	rec = doJSON(t, router, http.MethodPost, "/api/ai/models", map[string]any{
		"ai_proxy_url": "",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/models = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-models-saved-key")) {
		t.Fatalf("POST /api/ai/models leaked saved API key")
	}
	var modelsResp struct {
		OK     bool `json:"ok"`
		Count  int  `json:"count"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &modelsResp)
	if !modelsResp.OK || modelsResp.Count != 2 || len(modelsResp.Models) != 2 {
		t.Fatalf("unexpected POST /api/ai/models response: %s", rec.Body.String())
	}
	if modelsResp.Models[0].ID != "gemini-2.5-flash" || modelsResp.Models[1].ID != "gpt-4o-mini" {
		t.Fatalf("unexpected model IDs: %+v", modelsResp.Models)
	}

	// 4. POST /api/ai/models scrubs override API key on error
	rec = doJSON(t, router, http.MethodPost, "/api/ai/models", map[string]any{
		"ai_api_key":   "sk-override-bad-key",
		"ai_proxy_url": "",
	}, authHdr)
	if rec.Code != http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte("sk-override-bad-key")) {
		t.Fatalf("POST /api/ai/models error leaked key or failed status: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Enriched supplier catalog + single product detail + delivery_profile
	mockSup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/products":
			_, _ = w.Write([]byte(`{"products":[{"id":"zoom-1m","name":"Zoom Pro 1M","price":0.95,"stock":12,"inStock":true,"deliveryType":"instant_account","description":"Private account","deliveryInstructions":"Login at zoom.us","warranty":"First login","category":"Video","duration":"30 days","secretToken":"should-be-stripped"}]}`))
		case "/products/zoom-1m":
			_, _ = w.Write([]byte(`{"id":"zoom-1m","name":"Zoom Pro 1M","price":0.95,"stock":12,"inStock":true,"deliveryType":"instant_account","description":"Full detail desc","deliveryInstructions":"Step 1: login","requiredParams":["email"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSup.Close()

	rec = doJSON(t, router, http.MethodPost, "/api/suppliers", map[string]any{
		"name":     "RichSupplier",
		"adapter":  "generic_http",
		"base_url": mockSup.URL,
		"api_key":  "sup-secret-xyz",
		"config": map[string]any{
			"allow_private_network": true,
			"currency":              "USD",
			"fx":                    7.1,
			"auth":                  map[string]any{"type": "header", "name": "X-API-Key"},
			"catalog":               map[string]any{"path": "/products", "items_path": "products"},
			"product":               map[string]any{"path": "/products/{upstream_sku}"},
			"order":                 map[string]any{"method": "POST", "path": "/orders", "content_path": "deliveredKey"},
		},
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create supplier: %d %s", rec.Code, rec.Body.String())
	}
	var supResp struct {
		ID              int64          `json:"id"`
		DeliveryProfile map[string]any `json:"delivery_profile"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &supResp)
	if supResp.DeliveryProfile["has_order_api"] != true || supResp.DeliveryProfile["content_path"] != "deliveredKey" {
		t.Fatalf("expected delivery_profile on supplier DTO, got %+v", supResp.DeliveryProfile)
	}

	rec = doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/suppliers/%d/catalog", supResp.ID), nil, authHdr)
	if bytes.Contains(rec.Body.Bytes(), []byte("should-be-stripped")) {
		t.Fatalf("secret-like raw field should be stripped from catalog")
	}
	var catResp struct {
		Items []struct {
			DeliveryType         string `json:"delivery_type"`
			Description          string `json:"description"`
			DeliveryInstructions string `json:"delivery_instructions"`
			Warranty             string `json:"warranty"`
			Category             string `json:"category"`
		} `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &catResp)
	if len(catResp.Items) != 1 || catResp.Items[0].DeliveryType != "instant_account" || catResp.Items[0].DeliveryInstructions != "Login at zoom.us" {
		t.Fatalf("unexpected enriched catalog item: %+v", catResp.Items)
	}

	rec = doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/suppliers/%d/products/zoom-1m", supResp.ID), nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET product detail = %d: %s", rec.Code, rec.Body.String())
	}
	var prodDet struct {
		SKU                  string         `json:"sku"`
		Description          string         `json:"description"`
		DeliveryInstructions string         `json:"delivery_instructions"`
		RequiredParams       []string       `json:"required_params"`
		DeliveryProfile      map[string]any `json:"delivery_profile"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &prodDet)
	if prodDet.SKU != "zoom-1m" || prodDet.Description != "Full detail desc" || len(prodDet.RequiredParams) != 1 || prodDet.DeliveryProfile["order_path"] != "/orders" {
		t.Fatalf("unexpected product detail response: %+v", prodDet)
	}

	// 6. Orders status=refund filter & rule account_id reset to null
	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, _ := srv.Store.DB.Exec(`INSERT INTO accounts (account_id, nickname, enabled, created_at, updated_at) VALUES ('a1', 'Acc1', 1, ?, ?)`, nowStr, nowStr)
	accID, _ := accRes.LastInsertId()
	_, _ = srv.Store.DB.Exec(`INSERT INTO orders (account_id, order_no, item_title, buyer_id, amount, quantity, status, channel, created_at, updated_at) VALUES (?, 'ORD-REF-1', 'Test Item', 'b1', 20, 1, 'refunding', 'xianyu', ?, ?)`, accID, nowStr, nowStr)

	rec = doJSON(t, router, http.MethodGet, "/api/orders?status=refund", nil, authHdr)
	var refOrders []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &refOrders)
	if len(refOrders) != 1 || refOrders[0]["order_no"] != "ORD-REF-1" {
		t.Fatalf("GET /api/orders?status=refund failed: %s", rec.Body.String())
	}

	// Create account-scoped reply rule then PATCH account_id: null to reset to all accounts
	rec = doJSON(t, router, http.MethodPost, "/api/rules", map[string]any{
		"name":       "TestRule",
		"keyword":    "在吗",
		"reply_text": "在的",
		"account_id": accID,
	}, authHdr)
	var ruleResp struct {
		ID        int64  `json:"id"`
		AccountID *int64 `json:"account_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &ruleResp)
	if ruleResp.AccountID == nil || *ruleResp.AccountID != accID {
		t.Fatalf("expected account_id=%d, got %+v", accID, ruleResp)
	}
	rec = doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/rules/%d", ruleResp.ID), map[string]any{
		"account_id": nil,
	}, authHdr)
	_ = json.Unmarshal(rec.Body.Bytes(), &ruleResp)
	if ruleResp.AccountID != nil {
		t.Fatalf("expected account_id reset to nil, got %v", *ruleResp.AccountID)
	}
}

func TestAuditRegressions_SpecialSKUsWatchdogDashboardDryRunPreset(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Mock supplier serving special-character SKUs, cost-inverted in-stock item, and OOS item
	var lastWebhookAmount float64
	mockSup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/webhook":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if amt, ok := body["amount"].(float64); ok {
				lastWebhookAmount = amt
			}
			_, _ = w.Write([]byte(`{"content":"WH-DRY-KEY-123","order_id":"wh-dry-1"}`))
		case r.URL.Path == "/products/by-sku":
			sku := r.URL.Query().Get("sku")
			switch sku {
			case "cat/sub+1 50%20off", "code%20literal":
				_, _ = w.Write([]byte(`{"product":{"id":"` + sku + `","name":"Special SKU","price":12.5,"stock":9,"inStock":true}}`))
			case "sku-inv":
				_, _ = w.Write([]byte(`{"id":"sku-inv","name":"Inverted Item","price":89.0,"stock":42,"inStock":true}`))
			case "sku-oos":
				_, _ = w.Write([]byte(`{"id":"sku-oos","name":"OOS Item","price":10.0,"stock":0,"inStock":false}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSup.Close()

	// Create supplier with CNY currency & query-based product lookup
	rec := doJSON(t, router, http.MethodPost, "/api/suppliers", map[string]any{
		"name":     "CNY Audit Supplier",
		"adapter":  "generic_http",
		"base_url": mockSup.URL,
		"api_key":  "sup-audit-key",
		"config": map[string]any{
			"allow_private_network": true,
			"currency":              "CNY",
			"product":               map[string]any{"path": "/products/by-sku?sku={upstream_sku}"},
		},
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create supplier = %d: %s", rec.Code, rec.Body.String())
	}
	var supResp struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &supResp)

	// 2. Special-character SKU lookup via ?sku= (lossless for '/', '+', ' ', literal '%20')
	for _, wantSKU := range []string{"cat/sub+1 50%20off", "code%20literal"} {
		rec = doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/suppliers/%d/products/lookup?sku=%s", supResp.ID, url.QueryEscape(wantSKU)), nil, authHdr)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET product ?sku=%q = %d: %s", wantSKU, rec.Code, rec.Body.String())
		}
		var det struct {
			SKU   string  `json:"sku"`
			Price float64 `json:"price"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &det)
		if det.SKU != wantSKU || det.Price != 12.5 {
			t.Fatalf("unexpected special SKU detail for %q: %+v", wantSKU, det)
		}
	}

	// Path-only lookup with literal '%20' encoded as '%2520' must NOT double-unescape to space
	rec = doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/suppliers/%d/products/code%%2520literal", supResp.ID), nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET path-only percent SKU = %d: %s", rec.Code, rec.Body.String())
	}
	var pctDet struct {
		SKU string `json:"sku"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &pctDet)
	if pctDet.SKU != "code%20literal" {
		t.Fatalf("path-only SKU double-unescaped: got %q, want 'code%%20literal'", pctDet.SKU)
	}

	// 3. Watchdog accuracy: cost-inverted in-stock item must report in_stock=true, error=nil, margin_cny<0;
	// OOS item must report stock=0 (never 0x pointer address).
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, err := srv.Store.DB.Exec(`
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, default_price_cny, min_profit_cny, active, created_at, updated_at)
		VALUES ('P-INV', 'Inverted Item', 'supplier', ?, 'sku-inv', 20.0, 2.0, 1, ?, ?),
		       ('P-OOS', 'OOS Item', 'supplier', ?, 'sku-oos', 30.0, 2.0, 1, ?, ?)
	`, supResp.ID, nowStr, nowStr, supResp.ID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert watchdog products: %v", err)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/watchdog/run", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/watchdog/run = %d: %s", rec.Code, rec.Body.String())
	}
	var wdRun struct {
		Enabled bool `json:"enabled"`
		Results []struct {
			SKUCode         string   `json:"sku_code"`
			ProductName     string   `json:"product_name"`
			SupplierName    string   `json:"supplier_name"`
			InStock         *bool    `json:"in_stock"`
			UpstreamStock   *int     `json:"upstream_stock"`
			DefaultPriceCNY *float64 `json:"default_price_cny"`
			MarginCNY       *float64 `json:"margin_cny"`
			AlertReason     string   `json:"alert_reason"`
			AlertMessage    string   `json:"alert_message"`
			Error           *string  `json:"error"`
		} `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &wdRun)
	if !wdRun.Enabled || len(wdRun.Results) != 2 {
		t.Fatalf("unexpected watchdog run response: %s", rec.Body.String())
	}
	for _, p := range wdRun.Results {
		switch p.SKUCode {
		case "P-INV":
			if p.InStock == nil || !*p.InStock || p.UpstreamStock == nil || *p.UpstreamStock != 42 {
				t.Fatalf("cost-inverted in-stock item misreported stock: %+v", p)
			}
			if p.Error != nil && *p.Error != "" {
				t.Fatalf("cost-inverted item should not set Error field: %+v", p)
			}
			if (p.AlertReason != "min_profit_breached" && p.AlertReason != "max_cost_breached") || p.MarginCNY == nil || *p.MarginCNY >= 0 {
				t.Fatalf("expected margin breach with negative margin: %+v", p)
			}
			if p.ProductName != "Inverted Item" || p.SupplierName != "CNY Audit Supplier" {
				t.Fatalf("missing names on watchdog item: %+v", p)
			}
		case "P-OOS":
			if p.InStock == nil || *p.InStock || p.AlertReason != "out_of_stock" {
				t.Fatalf("expected OOS alert: %+v", p)
			}
			if strings.Contains(p.AlertMessage, "0x") || !strings.Contains(p.AlertMessage, "stock=0") {
				t.Fatalf("OOS alert_message leaked pointer or missed stock=0: %q", p.AlertMessage)
			}
		}
	}

	// Background Watchdog.RunOnce must update GET /api/watchdog/status via OnReport hook
	if _, err := srv.Watchdog.RunOnce(context.Background()); err != nil {
		t.Fatalf("Watchdog.RunOnce: %v", err)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/watchdog/status", nil, authHdr)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"last_run_at"`)) || bytes.Contains(rec.Body.Bytes(), []byte(`"last_run_at":null`)) {
		t.Fatalf("GET /api/watchdog/status missing last_run_at after background run: %s", rec.Body.String())
	}

	// 4. Dashboard: expired-only stock product appears in low_stock_products; preset card counts in drafts; wait_seller_send counts in orders_pending
	_ = db.EnsureStockOpsMigrations(context.Background(), srv.Store.DB)
	pStockRes, err := srv.Store.DB.Exec(`
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, low_stock_alert, active, created_at, updated_at)
		VALUES ('P-EXP', 'Expired Only Product', 'stock', '您的兑换码：{{codes}}，单号：{{order_no}}', 5, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert stock product: %v", err)
	}
	pStockID, _ := pStockRes.LastInsertId()
	pastStr := db.FormatUTCTime(db.NowUTC().Add(-24 * time.Hour))
	_, err = srv.Store.DB.Exec(`
		INSERT INTO inventory_items (product_id, content, content_hash, expires_at, created_at)
		VALUES (?, 'EXPIRED-CODE-1', 'hash-exp-1', ?, ?)
	`, pStockID, pastStr, nowStr)
	if err != nil {
		t.Fatalf("insert expired inventory: %v", err)
	}

	accRes, _ := srv.Store.DB.Exec(`INSERT INTO accounts (account_id, nickname, enabled, created_at, updated_at) VALUES ('acc-dash', 'DashAcc', 1, ?, ?)`, nowStr, nowStr)
	accID, _ := accRes.LastInsertId()
	_, _ = srv.Store.DB.Exec(`
		INSERT INTO orders (account_id, order_no, item_title, buyer_id, amount, quantity, status, channel, created_at, updated_at)
		VALUES (?, 'ORD-PEND-1', 'Pending Item', 'b1', 15, 1, 'wait_seller_send', 'xianyu', ?, ?)
	`, accID, nowStr, nowStr)

	// Create draft listing, then PATCH is_preset: true -> must become preset and count in dashboard.drafts
	rec = doJSON(t, router, http.MethodPost, "/api/listings", map[string]any{
		"account_id": accID,
		"title":      "Reusable Preset Card",
		"price_cny":  19.9,
		"is_preset":  false,
	}, authHdr)
	var listResp struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)

	rec = doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/listings/%d", listResp.ID), map[string]any{
		"is_preset": true,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/listings is_preset = %d: %s", rec.Code, rec.Body.String())
	}
	var patchedList struct {
		Status   string `json:"status"`
		IsPreset bool   `json:"is_preset"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &patchedList)
	if !patchedList.IsPreset || patchedList.Status != "preset" {
		t.Fatalf("PATCH is_preset failed: %+v", patchedList)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/dashboard", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dashboard = %d: %s", rec.Code, rec.Body.String())
	}
	var dash struct {
		Drafts           int `json:"drafts"`
		OrdersPending    int `json:"orders_pending"`
		LowStockProducts []struct {
			SKUCode        string `json:"sku_code"`
			AvailableStock int    `json:"available_stock"`
		} `json:"low_stock_products"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dash)
	if dash.Drafts < 1 {
		t.Fatalf("expected preset card counted in dashboard.drafts, got %d", dash.Drafts)
	}
	if dash.OrdersPending < 1 {
		t.Fatalf("expected wait_seller_send counted in dashboard.orders_pending, got %d", dash.OrdersPending)
	}
	foundExp := false
	for _, ls := range dash.LowStockProducts {
		if ls.SKUCode == "P-EXP" && ls.AvailableStock == 0 {
			foundExp = true
		}
	}
	if !foundExp {
		t.Fatalf("expired-only stock product P-EXP missing from dashboard.low_stock_products: %+v", dash.LowStockProducts)
	}

	// 5. Dry-run preview: first verify expired-only product reports available=0, expired=1;
	// then insert one valid card and verify {{codes}} and {{order_no}} are expanded cleanly.
	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/test-delivery", pStockID), map[string]any{
		"amount_cny": 25.0,
		"quantity":   1,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("stock test-delivery (expired only) = %d: %s", rec.Code, rec.Body.String())
	}
	var dryStock struct {
		OK            bool   `json:"ok"`
		Available     int    `json:"available"`
		Expired       int    `json:"expired"`
		SampleContent string `json:"sample_content"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dryStock)
	if dryStock.OK || dryStock.Available != 0 || dryStock.Expired != 1 {
		t.Fatalf("expected available=0 expired=1 for expired-only stock, got %+v", dryStock)
	}

	_, err = srv.Store.DB.Exec(`
		INSERT INTO inventory_items (product_id, content, content_hash, created_at)
		VALUES (?, 'VALID-CARD-XYZ-9999', 'hash-valid-1', ?)
	`, pStockID, nowStr)
	if err != nil {
		t.Fatalf("insert valid inventory: %v", err)
	}
	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/test-delivery", pStockID), map[string]any{
		"amount_cny": 25.0,
		"quantity":   1,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("stock test-delivery (valid) = %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dryStock)
	if !dryStock.OK || dryStock.Available != 1 || strings.Contains(dryStock.SampleContent, "{{codes}}") || strings.Contains(dryStock.SampleContent, "{{order_no}}") || !strings.Contains(dryStock.SampleContent, "DRYRUN-ORDER-001") {
		t.Fatalf("stock dry-run failed to expand placeholders: %+v", dryStock)
	}

	// 6. Webhook test-delivery honors simulated amount_cny and expands {{codes}}/{{order_no}}
	srv.SupplierOpts = append(srv.SupplierOpts, suppliers.WithAllowPrivate(true))
	whRes, err := srv.Store.DB.Exec(`
		INSERT INTO products (sku_code, name, delivery_mode, default_price_cny, delivery_template, webhook_url, webhook_method, webhook_body_template, webhook_response_field, active, created_at, updated_at)
		VALUES ('P-WH', 'Webhook Product', 'webhook', 10.0, '密钥：{{codes}} / {{order_no}}', ?, 'POST', '{"order_no":"{{order_no}}","amount":{{amount_cny}}}', 'content', 1, ?, ?)
	`, mockSup.URL+"/webhook", nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert webhook product: %v", err)
	}
	whID, _ := whRes.LastInsertId()
	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/products/%d/test-delivery", whID), map[string]any{
		"amount_cny": 66.5,
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook test-delivery = %d: %s", rec.Code, rec.Body.String())
	}
	var dryWH struct {
		OK            bool   `json:"ok"`
		SampleContent string `json:"sample_content"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dryWH)
	if !dryWH.OK || lastWebhookAmount != 66.5 || !strings.Contains(dryWH.SampleContent, "WH-DRY-KEY-123") || strings.Contains(dryWH.SampleContent, "{{order_no}}") {
		t.Fatalf("webhook dry-run failed: amount=%v resp=%+v", lastWebhookAmount, dryWH)
	}
}
