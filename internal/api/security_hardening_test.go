package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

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
