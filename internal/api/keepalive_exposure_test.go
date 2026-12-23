package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestSSEStreamZeroBufferingAndEmit(t *testing.T) {
	srv, router, cfg := setupTestServer(t)

	// 1. Unauthenticated SSE must be rejected
	rec := doJSON(t, router, http.MethodGet, "/api/events", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/events = %d, want 401", rec.Code)
	}

	// 2. Real HTTP server to verify zero-buffering streaming even when client sends Accept-Encoding: gzip
	ts := httptest.NewServer(router)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	req.Header.Set("Accept-Encoding", "gzip")

	client := &http.Client{
		Transport: &http.Transport{
			DisableCompression: true,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/events status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-cache") || !strings.Contains(cc, "no-transform") {
		t.Fatalf("Cache-Control = %q, want no-cache, no-transform", cc)
	}
	if xab := resp.Header.Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", xab)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding = %q, want empty (SSE must not be compressed)", ce)
	}

	reader := bufio.NewReader(resp.Body)
	readLine := func() string {
		lineCh := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			line, rErr := reader.ReadString('\n')
			if rErr != nil {
				errCh <- rErr
				return
			}
			lineCh <- line
		}()
		select {
		case line := <-lineCh:
			return line
		case rErr := <-errCh:
			t.Fatalf("read SSE line: %v", rErr)
			return ""
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for flushed SSE line")
			return ""
		}
	}

	// Read initial connected handshake: ": connected\n\nevent: connected\ndata: {\"ok\":true}\n\n"
	var initBuf strings.Builder
	for i := 0; i < 5; i++ {
		initBuf.WriteString(readLine())
	}
	initText := initBuf.String()
	if !strings.Contains(initText, ": connected") || !strings.Contains(initText, "event: connected") || !strings.Contains(initText, `{"ok":true}`) {
		t.Fatalf("unexpected initial SSE handshake: %q", initText)
	}

	// Emit a live event and verify it arrives immediately
	srv.EmitEvent("order.updated", map[string]any{"order_no": "1234567890", "status": "paid"})
	evLine := readLine()
	dataLine := readLine()
	_ = readLine() // trailing blank line
	if strings.TrimSpace(evLine) != "event: order.updated" {
		t.Fatalf("got event line %q, want event: order.updated", evLine)
	}
	if !strings.Contains(dataLine, `"order_no":"1234567890"`) {
		t.Fatalf("got data line %q, want order_no payload", dataLine)
	}
}

func TestReloginTokenLifecycleAndHealthStatus(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed two accounts: one healthy online, one expired with stale ws_connected=1
	res1, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, ws_connected, status, cookie_status, last_error, created_at, updated_at)
		VALUES ('10001', '健康账号', 'unb=10001; cookie2=abc', 'personal', 1, 1, 'online', 'valid', '', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account 1: %v", err)
	}
	acc1ID, _ := res1.LastInsertId()

	_, err = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, ws_connected, status, cookie_status, last_error, created_at, updated_at)
		VALUES ('10002', '过期账号', 'unb=10002; cookie2=old', 'personal', 1, 1, 'online', 'expired', 'SESSION_EXPIRED', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account 2: %v", err)
	}

	// Verify /api/health reports truthful online_accounts=1 and expired_accounts=1
	hRec := doJSON(t, router, http.MethodGet, "/api/health", nil, nil)
	if hRec.Code != http.StatusOK {
		t.Fatalf("GET /api/health = %d", hRec.Code)
	}
	var health map[string]any
	_ = json.Unmarshal(hRec.Body.Bytes(), &health)
	if int(health["online_accounts"].(float64)) != 1 {
		t.Fatalf("health online_accounts = %v, want 1", health["online_accounts"])
	}
	if int(health["expired_accounts"].(float64)) != 1 {
		t.Fatalf("health expired_accounts = %v, want 1", health["expired_accounts"])
	}

	// Verify GET /api/accounts sets ws_connected=false for expired account
	listRec := doJSON(t, router, http.MethodGet, "/api/accounts", nil, authHeaders)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts = %d: %s", listRec.Code, listRec.Body.String())
	}
	var accts []map[string]any
	_ = json.Unmarshal(listRec.Body.Bytes(), &accts)
	if len(accts) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(accts))
	}
	for _, a := range accts {
		if a["account_id"] == "10002" && a["ws_connected"] != false {
			t.Fatalf("expired account 10002 must have ws_connected=false, got %v", a["ws_connected"])
		}
		if _, hasKA := a["keepalive_status"]; !hasKA {
			t.Fatalf("account DTO missing keepalive_status")
		}
	}

	// Set public_base_url via settings and create relogin link
	pRec := doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"public_base_url": "https://xy.example.com/",
		"polish_hours":    "8,12,20",
	}, authHeaders)
	if pRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d: %s", pRec.Code, pRec.Body.String())
	}
	var setResp map[string]any
	_ = json.Unmarshal(pRec.Body.Bytes(), &setResp)
	if setResp["public_base_url"] != "https://xy.example.com" {
		t.Fatalf("public_base_url = %v, want https://xy.example.com", setResp["public_base_url"])
	}
	if setResp["polish_hours"] != "8,12,20" {
		t.Fatalf("polish_hours = %v, want 8,12,20", setResp["polish_hours"])
	}

	// Create relogin link
	linkRec := doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/accounts/%d/relogin-link", acc1ID), nil, authHeaders)
	if linkRec.Code != http.StatusOK {
		t.Fatalf("POST relogin-link = %d: %s", linkRec.Code, linkRec.Body.String())
	}
	var linkResp map[string]any
	_ = json.Unmarshal(linkRec.Body.Bytes(), &linkResp)
	tok, _ := linkResp["token"].(string)
	if len(tok) != 32 {
		t.Fatalf("token = %q, want 32-hex string", tok)
	}
	if linkResp["path"] != "/m/relogin?token="+tok {
		t.Fatalf("path = %v", linkResp["path"])
	}
	if linkResp["url"] != "https://xy.example.com/m/relogin?token="+tok {
		t.Fatalf("url = %v", linkResp["url"])
	}

	// Public GET /api/public/relogin/{token} (no auth headers!)
	pubRec := doJSON(t, router, http.MethodGet, "/api/public/relogin/"+tok, nil, nil)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("GET /api/public/relogin/%s = %d: %s", tok, pubRec.Code, pubRec.Body.String())
	}
	var pubResp map[string]any
	_ = json.Unmarshal(pubRec.Body.Bytes(), &pubResp)
	if pubResp["valid"] != true || pubResp["nickname"] != "健康账号" {
		t.Fatalf("unexpected public relogin resp: %+v", pubResp)
	}

	// Missing token -> 404
	missRec := doJSON(t, router, http.MethodGet, "/api/public/relogin/nonexistent_token", nil, nil)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("missing token status = %d, want 404", missRec.Code)
	}

	// Mark token used -> 410 Gone (token is stored as sha256(tok) in DB)
	_, _ = srv.Store.DB.ExecContext(ctx, `UPDATE relogin_tokens SET status = 'used' WHERE account_id = ?`, acc1ID)
	usedRec := doJSON(t, router, http.MethodGet, "/api/public/relogin/"+tok, nil, nil)
	if usedRec.Code != http.StatusGone {
		t.Fatalf("used token status = %d, want 410", usedRec.Code)
	}

	// Insert expired token -> 410 Gone
	pastStr := db.FormatUTCTime(db.NowUTC().Add(-2 * time.Hour))
	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO relogin_tokens (token, account_id, qr_session_json, status, expires_at, created_at)
		VALUES ('expiredtok1234567890123456789012', ?, '', 'pending', ?, ?)
	`, acc1ID, pastStr, pastStr)
	expRec := doJSON(t, router, http.MethodGet, "/api/public/relogin/expiredtok1234567890123456789012", nil, nil)
	if expRec.Code != http.StatusGone {
		t.Fatalf("expired token status = %d, want 410", expRec.Code)
	}
}

func TestExposureInsightsDiagnosisAndNotificationLogs(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	now := db.NowUTC()
	nowStr := db.FormatUTCTime(now)

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, ws_connected, status, cookie_status, last_error, created_at, updated_at)
		VALUES ('20001', '曝光测试号', 'unb=20001; cookie2=xyz', 'personal', 1, 1, 'online', 'valid', '', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// 1. hot: want_rate=10% >= 5.0 && want_count=5 >= 3
	// 2. low_conversion: view_count=120 >= 50 && want_rate=0.83% < 1.0
	// 3. zombie: days_online=7 >= 5 && view_count=3 < 10
	// 4. healthy: polished 1h ago (cannot polish now, polished today)
	sevenDaysAgo := db.FormatUTCTime(now.Add(-7 * 24 * time.Hour))
	oneDayAgo := db.FormatUTCTime(now.Add(-24 * time.Hour))
	cstLoc := time.FixedZone("CST", 8*3600)
	cstNow := now.In(cstLoc)
	cstDayStart := time.Date(cstNow.Year(), cstNow.Month(), cstNow.Day(), 0, 0, 0, 0, cstLoc).UTC()
	polishedTime := now.Add(-1 * time.Hour)
	if polishedTime.Before(cstDayStart) {
		polishedTime = cstDayStart
	}
	oneHourAgo := db.FormatUTCTime(polishedTime)

	seedItems := []struct {
		id         string
		title      string
		views      int
		wants      int
		polishedAt any
		createdAt  string
	}{
		{"item_hot", "爆款商品", 50, 5, nil, oneDayAgo},
		{"item_low", "有流量低转化商品", 120, 1, nil, oneDayAgo},
		{"item_zombie", "滞销僵尸商品", 3, 0, nil, sevenDaysAgo},
		{"item_healthy", "健康刚擦亮商品", 20, 1, oneHourAgo, oneDayAgo},
	}
	for _, it := range seedItems {
		_, err := srv.Store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (account_id, item_id, title, price_cny, status, view_count, want_count, polished_at, created_at, updated_at)
			VALUES (?, ?, ?, 19.9, 'online', ?, ?, ?, ?, ?)
		`, accID, it.id, it.title, it.views, it.wants, it.polishedAt, it.createdAt, nowStr)
		if err != nil {
			t.Fatalf("insert item %s: %v", it.id, err)
		}
	}

	rec := doJSON(t, router, http.MethodGet, "/api/exposure/insights", nil, authHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/exposure/insights = %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Summary struct {
			TotalOnline      int     `json:"total_online"`
			TotalViews       int     `json:"total_views"`
			TotalWants       int     `json:"total_wants"`
			AvgWantRate      float64 `json:"avg_want_rate"`
			PolishedToday    int     `json:"polished_today"`
			UnpolishedOnline int     `json:"unpolished_online"`
			ZombieCount      int     `json:"zombie_count"`
			HotCount         int     `json:"hot_count"`
			LowConvCount     int     `json:"low_conv_count"`
			PolishHours      string  `json:"polish_hours"`
		} `json:"summary"`
		Items []struct {
			ItemID       string `json:"item_id"`
			Diagnosis    string `json:"diagnosis"`
			CanPolishNow bool   `json:"can_polish_now"`
		} `json:"items"`
		Playbooks []struct {
			Title string `json:"title"`
		} `json:"playbooks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal exposure insights: %v", err)
	}

	if resp.Summary.TotalOnline != 4 || resp.Summary.TotalViews != 193 || resp.Summary.TotalWants != 7 {
		t.Fatalf("unexpected summary totals: %+v", resp.Summary)
	}
	if resp.Summary.HotCount != 1 || resp.Summary.LowConvCount != 1 || resp.Summary.ZombieCount != 1 {
		t.Fatalf("unexpected diagnosis counts: %+v", resp.Summary)
	}
	if resp.Summary.PolishedToday != 1 || resp.Summary.UnpolishedOnline != 3 {
		t.Fatalf("unexpected polish counts: %+v", resp.Summary)
	}
	if resp.Summary.PolishHours != "9,13,20" {
		t.Fatalf("default polish_hours = %q, want 9,13,20", resp.Summary.PolishHours)
	}
	if len(resp.Playbooks) < 5 {
		t.Fatalf("expected >= 5 playbooks, got %d", len(resp.Playbooks))
	}

	diagByID := map[string]string{}
	for _, it := range resp.Items {
		diagByID[it.ItemID] = it.Diagnosis
		if it.ItemID == "item_healthy" && it.CanPolishNow {
			t.Fatalf("item_healthy was polished 1h ago, expected can_polish_now=false")
		}
	}
	if diagByID["item_hot"] != "hot" || diagByID["item_low"] != "low_conversion" || diagByID["item_zombie"] != "zombie" || diagByID["item_healthy"] != "healthy" {
		t.Fatalf("unexpected item diagnoses: %+v", diagByID)
	}

	// Notification logs endpoint
	_, err = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO notification_logs (event, title, channel, success, detail, created_at)
		VALUES ('account_risk', '账号过期告警', 'wecom', 1, 'sent ok', ?),
		       ('order_delivered', '自动发货成功', 'webhook', 0, 'timeout', ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert notification_logs: %v", err)
	}

	logRec := doJSON(t, router, http.MethodGet, "/api/notifications/logs", nil, authHeaders)
	if logRec.Code != http.StatusOK {
		t.Fatalf("GET /api/notifications/logs = %d: %s", logRec.Code, logRec.Body.String())
	}
	var logs []struct {
		Event   string `json:"event"`
		Title   string `json:"title"`
		Channel string `json:"channel"`
		Success bool   `json:"success"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal(logRec.Body.Bytes(), &logs); err != nil {
		t.Fatalf("unmarshal notification logs: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("expected 2 notification logs, got %d", len(logs))
	}
	if logs[0].Event != "order_delivered" || logs[0].Success != false {
		t.Fatalf("unexpected newest log: %+v", logs[0])
	}
	if logs[1].Event != "account_risk" || logs[1].Success != true {
		t.Fatalf("unexpected older log: %+v", logs[1])
	}
}

func TestReplaceAccountCookie_ClearsLastErrorAndKeepaliveError(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (
			account_id, nickname, cookie, seller_type, enabled, ws_connected, status,
			cookie_status, last_error, keepalive_status, keepalive_error, created_at, updated_at
		) VALUES ('30001', '替换测试号', 'unb=30001; cookie2=old', 'personal', 1, 0, 'offline',
		          'expired', 'FAIL_SYS_SESSION_EXPIRED::Session过期', 'failed', 'keepalive failed', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	rec := doJSON(t, router, http.MethodPut, fmt.Sprintf("/api/accounts/%d/cookie", accID), map[string]any{
		"cookie": "unb=30001; cookie2=new_valid_cookie",
	}, authHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/accounts/%d/cookie = %d: %s", accID, rec.Code, rec.Body.String())
	}

	var cookieStatus, lastErr, kaStatus, kaErr string
	if err := srv.Store.DB.QueryRowContext(ctx, `
		SELECT cookie_status, last_error, keepalive_status, keepalive_error FROM accounts WHERE id = ?
	`, accID).Scan(&cookieStatus, &lastErr, &kaStatus, &kaErr); err != nil {
		t.Fatalf("query account: %v", err)
	}
	if cookieStatus != "valid" || lastErr != "" || kaStatus != "ok" || kaErr != "" {
		t.Fatalf("unexpected account state after replace cookie: cookie_status=%q last_error=%q keepalive_status=%q keepalive_error=%q",
			cookieStatus, lastErr, kaStatus, kaErr)
	}
}
