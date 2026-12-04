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
	"testing"
	"testing/fstest"

	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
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
	if len(rules) != 37 {
		t.Fatalf("expected 37 seeded rules, got %d", len(rules))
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
