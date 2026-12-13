package security

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
)

func TestPasswordHashAndVerifyScryptAndPBKDF2(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("expected error for short password")
	}

	scryptHash, err := HashPassword("MyStrongPass123!")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !VerifyPassword("MyStrongPass123!", scryptHash) {
		t.Fatal("VerifyPassword failed for valid scrypt hash")
	}
	if VerifyPassword("WrongPassword!", scryptHash) {
		t.Fatal("VerifyPassword accepted wrong password for scrypt hash")
	}

	pbkdf2Hash, err := HashPasswordPBKDF2("AnotherPass456!")
	if err != nil {
		t.Fatalf("HashPasswordPBKDF2 failed: %v", err)
	}
	if !VerifyPassword("AnotherPass456!", pbkdf2Hash) {
		t.Fatal("VerifyPassword failed for valid pbkdf2 hash")
	}
	if VerifyPassword("WrongPassword!", pbkdf2Hash) {
		t.Fatal("VerifyPassword accepted wrong password for pbkdf2 hash")
	}
}

func TestSessionCSRFAndBearerAuth(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := config.DefaultSettings()
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "AdminPassword123!"

	hash, err := EnsureAdminPasswordHash(ctx, store, cfg)
	if err != nil {
		t.Fatalf("EnsureAdminPasswordHash failed: %v", err)
	}
	if !VerifyPassword(cfg.AdminPassword, hash) {
		t.Fatal("stored hash did not verify admin password")
	}

	// Auto-generate API token
	apiToken, err := EnsureAPIToken(ctx, store, cfg)
	if err != nil {
		t.Fatalf("EnsureAPIToken failed: %v", err)
	}
	if !strings.HasPrefix(apiToken, "xy_") {
		t.Fatalf("expected xy_ prefix on auto-generated token, got %q", apiToken)
	}

	// Bearer auth succeeds
	reqBearer := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	reqBearer.Header.Set("Authorization", "Bearer "+apiToken)
	p, status, err := AuthenticateRequest(ctx, store, cfg, reqBearer)
	if err != nil || status != http.StatusOK || p.AuthMode != "bearer" {
		t.Fatalf("bearer auth failed: p=%+v status=%d err=%v", p, status, err)
	}

	// Invalid bearer fails with 401
	reqBadBearer := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	reqBadBearer.Header.Set("Authorization", "Bearer wrong_token")
	if _, status, err := AuthenticateRequest(ctx, store, cfg, reqBadBearer); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad bearer, got status=%d err=%v", status, err)
	}

	// Create admin session
	sessToken, csrf, err := CreateSession(ctx, store)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	// GET with session cookie succeeds without CSRF header
	reqGet := httptest.NewRequest(http.MethodGet, "/api/items", nil)
	reqGet.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sessToken})
	p, status, err = AuthenticateRequest(ctx, store, cfg, reqGet)
	if err != nil || status != http.StatusOK || p.AuthMode != "session" {
		t.Fatalf("session GET failed: p=%+v status=%d err=%v", p, status, err)
	}

	// POST with session cookie without CSRF fails with 403
	reqPostNoCSRF := httptest.NewRequest(http.MethodPost, "/api/items", nil)
	reqPostNoCSRF.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sessToken})
	if _, status, err := AuthenticateRequest(ctx, store, cfg, reqPostNoCSRF); err == nil || status != http.StatusForbidden {
		t.Fatalf("expected 403 for missing CSRF, got status=%d err=%v", status, err)
	}

	// POST with valid CSRF succeeds
	reqPostCSRF := httptest.NewRequest(http.MethodPost, "/api/items", nil)
	reqPostCSRF.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sessToken})
	reqPostCSRF.Header.Set("X-CSRF-Token", csrf)
	if _, status, err := AuthenticateRequest(ctx, store, cfg, reqPostCSRF); err != nil || status != http.StatusOK {
		t.Fatalf("expected 200 with valid CSRF, got status=%d err=%v", status, err)
	}

	// DeleteSession invalidates cookie
	if err := DeleteSession(ctx, store, p.TokenHash); err != nil {
		t.Fatal(err)
	}
	if _, status, err := AuthenticateRequest(ctx, store, cfg, reqGet); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("expected 401 after DeleteSession, got status=%d err=%v", status, err)
	}
}

func TestRedactAndConfigMerge(t *testing.T) {
	in := "error with psk_abc123456 and Bearer secretToken12345 and xy_1234567890abcdef and myCustomSecret"
	out := Redact(in, "myCustomSecret")
	for _, leaked := range []string{"psk_abc123456", "secretToken12345", "xy_1234567890abcdef", "myCustomSecret"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("Redact leaked %q in %q", leaked, out)
		}
	}
	if !strings.Contains(out, "Bearer ***") {
		t.Fatalf("expected Bearer prefix preserved, got %q", out)
	}

	oldCfg := map[string]any{
		"headers": map[string]any{
			"X-API-Key":  "top_secret_val",
			"X-Custom":   "public_val",
			"X-Template": "Bearer {api_key}",
		},
	}
	redacted := RedactConfig(oldCfg)
	rh := redacted["headers"].(map[string]any)
	if rh["X-API-Key"] != Mask {
		t.Fatalf("expected X-API-Key masked, got %v", rh["X-API-Key"])
	}
	if rh["X-Template"] != "Bearer {api_key}" {
		t.Fatalf("expected template header preserved, got %v", rh["X-Template"])
	}

	merged := MergeConfig(oldCfg, map[string]any{
		"headers": map[string]any{
			"X-API-Key": Mask,
			"X-Custom":  "updated",
		},
	})
	mh := merged["headers"].(map[string]any)
	if mh["X-API-Key"] != "top_secret_val" {
		t.Fatalf("expected MergeConfig to restore masked secret, got %v", mh["X-API-Key"])
	}
	if mh["X-Custom"] != "updated" {
		t.Fatalf("expected X-Custom updated, got %v", mh["X-Custom"])
	}
}

func TestSSRFValidator(t *testing.T) {
	ctx := context.Background()
	noDNS := SSRFOptions{AllowPrivate: false, ResolveDNS: false}

	blockedCases := []struct {
		url     string
		wantErr error
	}{
		{"ftp://example.com/file", ErrConfigInvalid},
		{"file:///etc/passwd", ErrConfigInvalid},
		{"https://user:pass@example.com/api", ErrConfigInvalid},
		{"http://127.0.0.1:8080/admin", ErrSSRFBlocked},
		{"http://[::1]:8080/admin", ErrSSRFBlocked},
		{"http://[::ffff:127.0.0.1]/admin", ErrSSRFBlocked},
		{"http://10.0.0.1/internal", ErrSSRFBlocked},
		{"http://192.168.1.1/router", ErrSSRFBlocked},
		{"http://172.16.0.5/internal", ErrSSRFBlocked},
		{"http://169.254.169.254/latest/meta-data", ErrSSRFBlocked},
		{"http://100.100.100.200/latest/meta-data", ErrSSRFBlocked},
		{"http://100.64.0.1/cgnat", ErrSSRFBlocked},
		{"http://0.0.0.0/zero", ErrSSRFBlocked},
		{"http://0.1.2.3/zero-net", ErrSSRFBlocked},
		{"http://metadata.google.internal/computeMetadata/v1/", ErrSSRFBlocked},
		{"http://metadata.google.internal./computeMetadata/v1/", ErrSSRFBlocked},
		{"http://metadata./computeMetadata/v1/", ErrSSRFBlocked},
		{"http://localhost:8080/health", ErrSSRFBlocked},
		{"http://localhost.:8080/health", ErrSSRFBlocked},
	}

	for _, tc := range blockedCases {
		_, err := ValidateURL(ctx, tc.url, noDNS)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("ValidateURL(%q) err=%v, want %v", tc.url, err, tc.wantErr)
		}
	}

	// Safe transport blocks trailing-dot metadata and loopback without fallback
	tr := NewSafeTransport(2e9, false)
	for _, addr := range []string{"metadata.google.internal.:80", "localhost.:80", "100.64.0.1:80", "0.0.0.0:80"} {
		_, err := tr.DialContext(ctx, "tcp", addr)
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("NewSafeTransport.DialContext(%q) err=%v, want ErrSSRFBlocked", addr, err)
		}
	}

	// Public IP and hostname allowed
	if _, err := ValidateURL(ctx, "https://8.8.8.8/api", noDNS); err != nil {
		t.Fatalf("expected public IP allowed, got %v", err)
	}
	if _, err := ValidateURL(ctx, "https://api.example.com/v1", noDNS); err != nil {
		t.Fatalf("expected public hostname allowed, got %v", err)
	}

	// Private IP allowed when AllowPrivate=true, but metadata/link-local STILL blocked
	allowPriv := SSRFOptions{AllowPrivate: true, ResolveDNS: false}
	if _, err := ValidateURL(ctx, "http://192.168.1.10:9080/api", allowPriv); err != nil {
		t.Fatalf("expected RFC1918 allowed when AllowPrivate=true, got %v", err)
	}
	if _, err := ValidateURL(ctx, "http://169.254.169.254/latest/meta-data", allowPriv); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected link-local metadata still blocked even with AllowPrivate=true, got %v", err)
	}
}
