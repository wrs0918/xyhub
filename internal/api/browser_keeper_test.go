package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func seedBrowserTestAccount(t *testing.T, store *db.Store) int64 {
	t.Helper()
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(context.Background(), `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, ws_connected, status, cookie_status, last_error, created_at, updated_at)
		VALUES ('20001', '测试浏览器账号', 'unb=20001; cookie2=testval', 'personal', 1, 0, 'offline', 'valid', '', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert test account: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil || id <= 0 {
		t.Fatalf("last insert id: %v (id=%d)", err, id)
	}
	return id
}

func TestBrowserKeeperEndpointsUnauthenticated(t *testing.T) {
	_, router, _ := setupTestServer(t)

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/browser-keeper/status", nil},
		{http.MethodPost, "/api/accounts/1/browser/refresh", nil},
		{http.MethodPost, "/api/accounts/1/browser/session/start", map[string]string{}},
		{http.MethodGet, "/api/accounts/1/browser/session/screenshot", nil},
		{http.MethodPost, "/api/accounts/1/browser/session/action", map[string]any{"type": "click", "x": 10, "y": 20}},
		{http.MethodPost, "/api/accounts/1/browser/session/stop", nil},
	}

	for _, tc := range cases {
		rec := doJSON(t, router, tc.method, tc.path, tc.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated = %d, want 401 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestBrowserKeeperStatusNilAndFallback(t *testing.T) {
	prevDefault := xianyu.DefaultBrowserKeeper()
	xianyu.SetDefaultBrowserKeeper(nil)
	t.Cleanup(func() { xianyu.SetDefaultBrowserKeeper(prevDefault) })

	srv, router, cfg := setupTestServer(t)
	auth := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Nil BrowserKeeper & nil default returns available:false with empty array/map (not null)
	rec := doJSON(t, router, http.MethodGet, "/api/browser-keeper/status", nil, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/browser-keeper/status (nil) = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rawBody := rec.Body.String()
	if strings.Contains(rawBody, `"active_sessions":null`) || strings.Contains(rawBody, `"profiled_accounts":null`) {
		t.Fatalf("expected non-null active_sessions and profiled_accounts, got: %s", rawBody)
	}
	var st xianyu.BrowserKeeperStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Available {
		t.Fatalf("expected available=false when keeper is nil")
	}
	if st.ActiveSessions == nil || len(st.ActiveSessions) != 0 {
		t.Fatalf("expected empty active_sessions, got %#v", st.ActiveSessions)
	}
	if st.ProfiledAccounts == nil || len(st.ProfiledAccounts) != 0 {
		t.Fatalf("expected empty profiled_accounts, got %#v", st.ProfiledAccounts)
	}

	// 2. Fallback to xianyu.DefaultBrowserKeeper() when srv.BrowserKeeper is nil
	profileDir := t.TempDir()
	bk := xianyu.NewBrowserKeeper(xianyu.BrowserKeeperConfig{
		ProfileRoot: profileDir,
		BrowserBin:  "/nonexistent/xyhub-test-chromium",
	})
	t.Cleanup(bk.Close)
	xianyu.SetDefaultBrowserKeeper(bk)

	rec2 := doJSON(t, router, http.MethodGet, "/api/browser-keeper/status", nil, auth)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/browser-keeper/status (default fallback) = %d, want 200: %s", rec2.Code, rec2.Body.String())
	}
	var st2 xianyu.BrowserKeeperStatus
	if err := json.Unmarshal(rec2.Body.Bytes(), &st2); err != nil {
		t.Fatalf("decode status 2: %v", err)
	}
	if st2.ProfileRoot != profileDir {
		t.Fatalf("profile_root = %q, want %q", st2.ProfileRoot, profileDir)
	}

	// 3. Explicit srv.BrowserKeeper takes precedence over default
	profileDir2 := t.TempDir()
	bk2 := xianyu.NewBrowserKeeper(xianyu.BrowserKeeperConfig{
		ProfileRoot: profileDir2,
		BrowserBin:  "/nonexistent/xyhub-test-chromium-2",
	})
	t.Cleanup(bk2.Close)
	srv.BrowserKeeper = bk2

	rec3 := doJSON(t, router, http.MethodGet, "/api/browser-keeper/status", nil, auth)
	if rec3.Code != http.StatusOK {
		t.Fatalf("GET /api/browser-keeper/status (explicit) = %d, want 200", rec3.Code)
	}
	var st3 xianyu.BrowserKeeperStatus
	if err := json.Unmarshal(rec3.Body.Bytes(), &st3); err != nil {
		t.Fatalf("decode status 3: %v", err)
	}
	if st3.ProfileRoot != profileDir2 {
		t.Fatalf("explicit keeper profile_root = %q, want %q", st3.ProfileRoot, profileDir2)
	}
}

func TestBrowserKeeperValidationAndUnavailable(t *testing.T) {
	prevDefault := xianyu.DefaultBrowserKeeper()
	xianyu.SetDefaultBrowserKeeper(nil)
	t.Cleanup(func() { xianyu.SetDefaultBrowserKeeper(prevDefault) })

	srv, router, cfg := setupTestServer(t)
	auth := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	accID := seedBrowserTestAccount(t, srv.Store)

	// 1. Invalid account ID -> 400 across all account-scoped endpoints
	badIDs := []string{"abc", "0", "-5"}
	for _, bad := range badIDs {
		endpoints := []struct {
			method string
			path   string
			body   any
		}{
			{http.MethodPost, "/api/accounts/" + bad + "/browser/refresh", nil},
			{http.MethodPost, "/api/accounts/" + bad + "/browser/session/start", map[string]string{}},
			{http.MethodGet, "/api/accounts/" + bad + "/browser/session/screenshot", nil},
			{http.MethodPost, "/api/accounts/" + bad + "/browser/session/action", map[string]any{"type": "reload"}},
			{http.MethodPost, "/api/accounts/" + bad + "/browser/session/stop", nil},
		}
		for _, ep := range endpoints {
			rec := doJSON(t, router, ep.method, ep.path, ep.body, auth)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s = %d, want 400 (body=%s)", ep.method, ep.path, rec.Code, rec.Body.String())
			}
		}
	}

	// 2. Non-existent account ID -> 404
	notFoundEndpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/accounts/99999/browser/refresh", nil},
		{http.MethodPost, "/api/accounts/99999/browser/session/start", map[string]string{}},
		{http.MethodGet, "/api/accounts/99999/browser/session/screenshot", nil},
		{http.MethodPost, "/api/accounts/99999/browser/session/action", map[string]any{"type": "reload"}},
	}
	for _, ep := range notFoundEndpoints {
		rec := doJSON(t, router, ep.method, ep.path, ep.body, auth)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404 (body=%s)", ep.method, ep.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Invalid JSON / missing action type -> 400
	badReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/accounts/%d/browser/session/start", accID), strings.NewReader("{bad json"))
	badReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Errorf("malformed JSON start = %d, want 400", badRec.Code)
	}

	emptyActRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/accounts/%d/browser/session/action", accID), map[string]any{}, auth)
	if emptyActRec.Code != http.StatusBadRequest {
		t.Errorf("empty action type = %d, want 400 (body=%s)", emptyActRec.Code, emptyActRec.Body.String())
	}

	// 4. Browser unavailable (nil keeper) -> 503 with Chinese message
	unavailEndpoints := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, fmt.Sprintf("/api/accounts/%d/browser/refresh", accID), nil},
		{http.MethodPost, fmt.Sprintf("/api/accounts/%d/browser/session/start", accID), map[string]string{"url": "https://www.goofish.com/im"}},
		{http.MethodGet, fmt.Sprintf("/api/accounts/%d/browser/session/screenshot", accID), nil},
		{http.MethodPost, fmt.Sprintf("/api/accounts/%d/browser/session/action", accID), map[string]any{"type": "click", "x": 100, "y": 200}},
	}
	for _, ep := range unavailEndpoints {
		rec := doJSON(t, router, ep.method, ep.path, ep.body, auth)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s (unavailable) = %d, want 503 (body=%s)", ep.method, ep.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "不可用") {
			t.Errorf("%s %s (unavailable) expected Chinese unavailable message, got: %s", ep.method, ep.path, rec.Body.String())
		}
	}

	// 5. Stop is idempotent -> 200 {ok: true}
	stopRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/accounts/%d/browser/session/stop", accID), nil, auth)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("POST stop = %d, want 200 (body=%s)", stopRec.Code, stopRec.Body.String())
	}
	var stopPayload map[string]any
	if err := json.Unmarshal(stopRec.Body.Bytes(), &stopPayload); err != nil {
		t.Fatalf("decode stop response: %v", err)
	}
	if okVal, _ := stopPayload["ok"].(bool); !okVal {
		t.Fatalf("stop response ok = %v, want true", stopPayload["ok"])
	}
}
