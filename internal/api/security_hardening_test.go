package api

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func newHardeningTestServer(t *testing.T) (*Server, http.Handler, *config.Settings) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := db.Open(ctx, filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.DataDir = tmpDir
	cfg.UploadsDir = filepath.Join(tmpDir, "uploads")
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "TestPassword123!"
	cfg.APIToken = "xy_test_bearer_token_123456"

	srv := NewServer(cfg, store, nil)
	return srv, srv.Router(), cfg
}

func doTestJSON(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode json: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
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

func TestCookieCloudSecurityHardening(t *testing.T) {
	srv, router, cfg := newHardeningTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	// 1. Legacy 16-char UUID remains compatible when enabled + password set
	legacyUUID := "0123456789abcdef"
	legacyPass := "StrongPass123456"
	_ = srv.Store.SetSetting(ctx, "cookiecloud_enabled", "true")
	_ = srv.Store.SetSetting(ctx, "cookiecloud_uuid", legacyUUID)
	_ = srv.Store.SetSetting(ctx, "cookiecloud_password", legacyPass)

	rec := doTestJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/"+legacyUUID, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy UUID GET expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Plaintext cookie_data push must be rejected with 400
	rec = doTestJSON(t, router, http.MethodPost, "/api/public/cookiecloud/update", map[string]any{
		"uuid": legacyUUID,
		"cookie_data": map[string]any{
			"goofish.com": []map[string]any{{"name": "unb", "value": "123"}},
		},
	}, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("plaintext cookie_data push expected 400, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Disabled cookiecloud_enabled must reject both GET and UPDATE with 403
	_ = srv.Store.SetSetting(ctx, "cookiecloud_enabled", "false")
	rec = doTestJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/"+legacyUUID, nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled GET expected 403, got %d", rec.Code)
	}
	plainPayload, _ := json.Marshal(map[string]any{"cookie_data": map[string]any{}})
	enc, _ := xianyu.EncryptCookieCloudPayload(legacyUUID, legacyPass, plainPayload)
	rec = doTestJSON(t, router, http.MethodPost, "/api/public/cookiecloud/update", map[string]any{
		"uuid":      legacyUUID,
		"encrypted": enc,
	}, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled UPDATE expected 403, got %d", rec.Code)
	}

	// 4. Empty password must reject both GET and UPDATE with 403 even when enabled
	_ = srv.Store.SetSetting(ctx, "cookiecloud_enabled", "true")
	_ = srv.Store.SetSetting(ctx, "cookiecloud_password", "")
	rec = doTestJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/"+legacyUUID, nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("empty password GET expected 403, got %d", rec.Code)
	}

	// 5. Newly generated UUID must be 32 hex chars (16 bytes)
	rec = doTestJSON(t, router, http.MethodPost, "/api/cookiecloud/generate-credentials", nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("generate-credentials = %d", rec.Code)
	}
	var creds struct {
		UUID string `json:"uuid"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &creds)
	if len(creds.UUID) != 32 {
		t.Fatalf("generated UUID len = %d, want 32", len(creds.UUID))
	}

	// 6. Rate limiting triggers 429 after limit exceeded
	srv.cookieCloudLimiter = newSlidingWindowLimiter(2, 60e9)
	for i := 0; i < 2; i++ {
		rec = doTestJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/"+creds.UUID, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d expected 200, got %d", i, rec.Code)
		}
	}
	rec = doTestJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/"+creds.UUID, nil, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited request expected 429, got %d", rec.Code)
	}
}

func TestAuthSessionRevocationBearerRotationAndRateLimit(t *testing.T) {
	srv, router, cfg := newHardeningTestServer(t)
	ctx := context.Background()

	// 1. Login twice to create two separate sessions
	login := func() (cookie *http.Cookie, csrf string) {
		rec := doTestJSON(t, router, http.MethodPost, "/api/auth/login", map[string]string{
			"username": cfg.AdminUsername,
			"password": cfg.AdminPassword,
		}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			CSRFToken string `json:"csrf_token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		for _, c := range rec.Result().Cookies() {
			if c.Name == security.SessionCookieName {
				return c, out.CSRFToken
			}
		}
		t.Fatal("missing session cookie")
		return nil, ""
	}

	sess1, csrf1 := login()
	sess2, _ := login()

	// Change password using sess1 -> sess2 must be revoked, sess1 stays valid
	req := httptest.NewRequest(http.MethodPost, "/api/auth/password", strings.NewReader(`{"current_password":"`+cfg.AdminPassword+`","new_password":"NewStrongPass999!"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf1)
	req.AddCookie(sess1)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("change password = %d, body=%s", rec.Code, rec.Body.String())
	}

	// sess2 should now get 401
	req2 := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req2.AddCookie(sess2)
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("revoked sess2 expected 401, got %d", rec2.Code)
	}

	// sess1 should still get 200
	req1 := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req1.AddCookie(sess1)
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("current sess1 expected 200, got %d", rec1.Code)
	}

	// 2. Bearer token rotation: once regenerated in DB, old .env APIToken must be rejected
	oldEnvToken := cfg.APIToken
	ok, err := security.VerifyBearerToken(ctx, srv.Store, cfg, oldEnvToken)
	if err != nil || !ok {
		t.Fatalf("initial env token should work, ok=%v err=%v", ok, err)
	}
	newToken, err := security.RegenerateAPIToken(ctx, srv.Store)
	if err != nil {
		t.Fatalf("RegenerateAPIToken: %v", err)
	}
	ok, err = security.VerifyBearerToken(ctx, srv.Store, cfg, oldEnvToken)
	if err != nil || ok {
		t.Fatalf("old env token must be rejected after rotation, ok=%v err=%v", ok, err)
	}
	ok, err = security.VerifyBearerToken(ctx, srv.Store, cfg, newToken)
	if err != nil || !ok {
		t.Fatalf("new rotated token must be accepted, ok=%v err=%v", ok, err)
	}

	// 3. Login rate limiting
	srv.loginLimiter = newSlidingWindowLimiter(2, 60e9)
	for i := 0; i < 2; i++ {
		rec := doTestJSON(t, router, http.MethodPost, "/api/auth/login", map[string]string{
			"username": cfg.AdminUsername,
			"password": "wrong-password",
		}, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i, rec.Code)
		}
	}
	rec = doTestJSON(t, router, http.MethodPost, "/api/auth/login", map[string]string{
		"username": cfg.AdminUsername,
		"password": "wrong-password",
	}, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd attempt expected 429, got %d", rec.Code)
	}
}

func TestTrustedProxiesClientIPAndHTTPS(t *testing.T) {
	srv, _, _ := newHardeningTestServer(t)

	// Default trusted proxies = loopback only (127.0.0.1/32, ::1/128)
	// Untrusted peer cannot spoof X-Forwarded-For or X-Forwarded-Proto
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	reqUntrusted.RemoteAddr = "203.0.113.50:12345"
	reqUntrusted.Header.Set("X-Forwarded-For", "198.51.100.1")
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := srv.clientIP(reqUntrusted); got != "203.0.113.50" {
		t.Fatalf("untrusted peer clientIP = %q, want 203.0.113.50", got)
	}
	if srv.isHTTPSRequest(reqUntrusted) {
		t.Fatal("untrusted peer must not spoof HTTPS via X-Forwarded-Proto")
	}

	// Trusted loopback proxy can forward client IP and proto
	reqTrusted := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	reqTrusted.RemoteAddr = "127.0.0.1:54321"
	reqTrusted.Header.Set("X-Forwarded-For", "198.51.100.9, 127.0.0.1")
	reqTrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := srv.clientIP(reqTrusted); got != "198.51.100.9" {
		t.Fatalf("trusted peer clientIP = %q, want 198.51.100.9", got)
	}
	if !srv.isHTTPSRequest(reqTrusted) {
		t.Fatal("trusted peer X-Forwarded-Proto: https should be respected")
	}
}

func TestStaticUploadsNoListingNoSniffAndMagicBytes(t *testing.T) {
	srv, router, cfg := newHardeningTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// Put a file in uploads and listing_images
	_ = os.MkdirAll(srv.Cfg.UploadsDir, 0o755)
	_ = os.WriteFile(filepath.Join(srv.Cfg.UploadsDir, "hello.txt"), []byte("hello"), 0o644)
	listingDir := filepath.Join(srv.Cfg.DataDir, "listing_images")
	_ = os.MkdirAll(listingDir, 0o755)
	_ = os.WriteFile(filepath.Join(listingDir, "pic.png"), []byte("\x89PNG\r\n\x1a\n"), 0o644)

	// Directory listing must return 404
	for _, dirPath := range []string{"/uploads/", "/listing_images/"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, dirPath, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s expected 404 (no listing), got %d", dirPath, rec.Code)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("GET %s expected nosniff header, got %q", dirPath, got)
		}
	}

	// Valid file returns 200 with nosniff
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/listing_images/pic.png", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("GET /listing_images/pic.png code=%d nosniff=%q", rec.Code, rec.Header().Get("X-Content-Type-Options"))
	}

	uploadFile := func(filename string, content []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(content)
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/media/upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		r := httptest.NewRecorder()
		router.ServeHTTP(r, req)
		return r
	}

	// Spoofed HTML disguised as .png must be rejected
	badRec := uploadFile("evil.png", []byte("<html><script>alert(1)</script></html>"))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("spoofed .png expected 400, got %d body=%s", badRec.Code, badRec.Body.String())
	}

	// Real PNG header succeeds
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	okRec := uploadFile("good.png", pngHeader)
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid .png expected 200, got %d body=%s", okRec.Code, okRec.Body.String())
	}
}

func TestReloginTokenHardening(t *testing.T) {
	srv, router, cfg := newHardeningTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('relogin_acc', '重登测试号', 'unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatal(err)
	}
	accID, _ := res.LastInsertId()

	// 1. Created relogin token must be stored as sha256(token), not plaintext
	rec := doTestJSON(t, router, http.MethodPost, "/api/accounts/1/relogin-link", nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("create relogin link = %d %s", rec.Code, rec.Body.String())
	}
	var linkResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &linkResp)

	var storedToken string
	if err := srv.Store.DB.QueryRowContext(ctx, `SELECT token FROM relogin_tokens WHERE account_id = ?`, accID).Scan(&storedToken); err != nil {
		t.Fatal(err)
	}
	if storedToken == linkResp.Token || storedToken != hashReloginToken(linkResp.Token) {
		t.Fatalf("expected sha256 stored token, got %q (plain=%q)", storedToken, linkResp.Token)
	}

	// 2. Corrupted expires_at must fail-closed with 410 Gone
	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO relogin_tokens (token, account_id, qr_session_json, status, expires_at, created_at)
		VALUES (?, ?, '', 'pending', 'not-a-valid-timestamp', ?)
	`, hashReloginToken("corrupt_exp_tok"), accID, nowStr)
	rec = doTestJSON(t, router, http.MethodGet, "/api/public/relogin/corrupt_exp_tok", nil, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("corrupted expires_at expected 410, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Legacy unexpired plaintext token remains compatible
	futureStr := db.FormatUTCTime(db.NowUTC().Add(time.Hour))
	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO relogin_tokens (token, account_id, qr_session_json, status, expires_at, created_at)
		VALUES ('legacy_plain_token_1234567890ab', ?, '', 'pending', ?, ?)
	`, accID, futureStr, nowStr)
	rec = doTestJSON(t, router, http.MethodGet, "/api/public/relogin/legacy_plain_token_1234567890ab", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy plaintext token expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSupplierAndSettingsRedactionContract(t *testing.T) {
	srv, router, cfg := newHardeningTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	// 1. Supplier headers redaction & merge preservation
	rec := doTestJSON(t, router, http.MethodPost, "/api/suppliers", map[string]any{
		"name":     "SecretSupplier",
		"adapter":  "generic_http",
		"base_url": "https://api.example.com",
		"api_key":  "sup_secret_123",
		"config": map[string]any{
			"headers": map[string]any{
				"X-API-Key":  "static_header_secret",
				"X-Template": "Bearer {api_key}",
				"X-Public":   "hello",
			},
		},
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/suppliers = %d %s", rec.Code, rec.Body.String())
	}
	var supResp struct {
		ID     int64          `json:"id"`
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &supResp)
	hdrs, _ := supResp.Config["headers"].(map[string]any)
	if hdrs["X-API-Key"] != security.Mask {
		t.Fatalf("expected X-API-Key redacted to %q, got %v", security.Mask, hdrs["X-API-Key"])
	}
	if hdrs["X-Template"] != "Bearer {api_key}" || hdrs["X-Public"] != "hello" {
		t.Fatalf("unexpected non-secret headers: %+v", hdrs)
	}

	// PATCH supplier with "***" placeholder must preserve stored secret in DB
	rec = doTestJSON(t, router, http.MethodPatch, "/api/suppliers/1", map[string]any{
		"api_key": security.Mask,
		"config": map[string]any{
			"headers": map[string]any{
				"X-API-Key": security.Mask,
				"X-Public":  "updated",
			},
		},
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/suppliers/1 = %d %s", rec.Code, rec.Body.String())
	}
	storedSup, err := srv.loadSupplierRow(ctx, supResp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedSup.APIKey != "sup_secret_123" {
		t.Fatalf("api_key overwritten by mask: got %q", storedSup.APIKey)
	}
	if !strings.Contains(storedSup.ConfigJSON, "static_header_secret") || !strings.Contains(storedSup.ConfigJSON, "updated") {
		t.Fatalf("config_json lost secret or update: %s", storedSup.ConfigJSON)
	}

	// 2. Settings GET redacts api_token & notify_webhook_url; PATCH ignores placeholders; regenerate reveals once
	origWebhook := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=supersecretkey999"
	_ = srv.Store.SetSetting(ctx, "notify_webhook_url", origWebhook)

	rec = doTestJSON(t, router, http.MethodGet, "/api/settings", nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings = %d %s", rec.Code, rec.Body.String())
	}
	var setGet struct {
		APIToken            string `json:"api_token"`
		APITokenSet         bool   `json:"api_token_set"`
		APITokenMasked      bool   `json:"api_token_masked"`
		NotifyWebhookURL    string `json:"notify_webhook_url"`
		NotifyWebhookURLSet bool   `json:"notify_webhook_url_set"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &setGet)
	if !setGet.APITokenSet || !setGet.APITokenMasked || setGet.APIToken == cfg.APIToken || !strings.Contains(setGet.APIToken, security.Mask) {
		t.Fatalf("expected masked api_token on GET, got %+v", setGet)
	}
	if !setGet.NotifyWebhookURLSet || strings.Contains(setGet.NotifyWebhookURL, "supersecretkey999") {
		t.Fatalf("expected redacted notify_webhook_url on GET, got %+v", setGet)
	}

	// PATCH with redacted webhook URL must NOT overwrite stored webhook URL
	rec = doTestJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"notify_webhook_url": setGet.NotifyWebhookURL,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d %s", rec.Code, rec.Body.String())
	}
	gotWebhook, _, _ := srv.Store.GetSetting(ctx, "notify_webhook_url", "")
	if gotWebhook != origWebhook {
		t.Fatalf("redacted placeholder overwrote notify_webhook_url: got %q", gotWebhook)
	}

	// PATCH with regenerate_api_token=true reveals brand-new plaintext token once
	rec = doTestJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"regenerate_api_token": true,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH regenerate_api_token = %d %s", rec.Code, rec.Body.String())
	}
	var setRegen struct {
		APIToken       string `json:"api_token"`
		APITokenMasked bool   `json:"api_token_masked"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &setRegen)
	if setRegen.APITokenMasked || !strings.HasPrefix(setRegen.APIToken, "xy_") || strings.Contains(setRegen.APIToken, security.Mask) {
		t.Fatalf("expected one-time plaintext api_token on regenerate, got %+v", setRegen)
	}
}

func TestMaxBytesMiddlewareAndInternalErrorRedaction(t *testing.T) {
	_, router, cfg := newHardeningTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Oversized JSON request (>2MB) returns 413 Request Entity Too Large
	bigPayload := `{"name":"` + strings.Repeat("a", (2<<20)+1024) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/suppliers", strings.NewReader(bigPayload))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON expected 413, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. writeInternalError returns sanitized detail without leaking raw error
	recErr := httptest.NewRecorder()
	writeInternalError(recErr, httptest.NewRequest(http.MethodGet, "/api/orders", nil), "query orders", os.ErrPermission)
	if recErr.Code != http.StatusInternalServerError {
		t.Fatalf("writeInternalError status = %d, want 500", recErr.Code)
	}
	if strings.Contains(recErr.Body.String(), "permission denied") {
		t.Fatalf("writeInternalError leaked raw error: %s", recErr.Body.String())
	}

	// 3. /api/public/redeem error uses unified {"detail": "..."} format
	recRedeem := doTestJSON(t, router, http.MethodPost, "/api/public/redeem", map[string]string{"code": "NONEXISTENT_CODE"}, nil)
	if recRedeem.Code != http.StatusNotFound {
		t.Fatalf("redeem nonexistent code = %d, want 404", recRedeem.Code)
	}
	var errPayload map[string]any
	_ = json.Unmarshal(recRedeem.Body.Bytes(), &errPayload)
	if _, hasDetail := errPayload["detail"]; !hasDetail || len(errPayload) != 1 {
		t.Fatalf("expected unified {\"detail\": ...} error payload, got %+v", errPayload)
	}
}
