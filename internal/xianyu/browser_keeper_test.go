package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type mockCDPCall struct {
	Method string
	Params map[string]any
}

type mockCDPServer struct {
	srv *httptest.Server

	mu              sync.Mutex
	calls           []mockCDPCall
	currentURL      string
	title           string
	cookies         []cdpCookie
	setCookiesCalls [][]map[string]any
	screenshotData  string
	failStorageGet  bool
}

func newMockCDPServer(t *testing.T) *mockCDPServer {
	t.Helper()
	m := &mockCDPServer{
		currentURL:     "about:blank",
		title:          "blank",
		screenshotData: base64.StdEncoding.EncodeToString([]byte("fake-png-bytes")),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var req struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &req) != nil {
				continue
			}

			m.mu.Lock()
			m.calls = append(m.calls, mockCDPCall{Method: req.Method, Params: req.Params})
			var result any = map[string]any{}
			var rpcErr *cdpError
			emitLoad := false

			switch req.Method {
			case "Storage.getCookies":
				if m.failStorageGet {
					rpcErr = &cdpError{Code: -32601, Message: "Storage.getCookies unsupported"}
				} else {
					copied := append([]cdpCookie(nil), m.cookies...)
					result = map[string]any{"cookies": copied}
				}
			case "Network.getAllCookies":
				copied := append([]cdpCookie(nil), m.cookies...)
				result = map[string]any{"cookies": copied}
			case "Network.setCookies":
				var batch []map[string]any
				if rawSlice, ok := req.Params["cookies"].([]any); ok {
					for _, item := range rawSlice {
						if cm, ok := item.(map[string]any); ok {
							batch = append(batch, cm)
							m.cookies = append(m.cookies, cdpCookie{
								Name:   asString(cm["name"]),
								Value:  asString(cm["value"]),
								Domain: asString(cm["domain"]),
								Path:   asString(cm["path"]),
							})
						}
					}
				}
				m.setCookiesCalls = append(m.setCookiesCalls, batch)
			case "Page.navigate":
				if u := asString(req.Params["url"]); u != "" {
					m.currentURL = u
					if m.title == "blank" {
						m.title = "闲鱼 - 消息"
					}
				}
				emitLoad = true
			case "Page.reload":
				emitLoad = true
			case "Runtime.evaluate":
				meta, _ := json.Marshal(map[string]string{
					"url":   m.currentURL,
					"title": m.title,
				})
				result = map[string]any{
					"result": map[string]any{"type": "string", "value": string(meta)},
				}
			case "Page.captureScreenshot":
				result = map[string]any{"data": m.screenshotData}
			}
			m.mu.Unlock()

			resp := map[string]any{"id": req.ID}
			if rpcErr != nil {
				resp["error"] = rpcErr
			} else {
				resp["result"] = result
			}
			rawResp, _ := json.Marshal(resp)
			if err := conn.Write(ctx, websocket.MessageText, rawResp); err != nil {
				return
			}
			if emitLoad {
				ev, _ := json.Marshal(map[string]any{"method": "Page.loadEventFired", "params": map[string]any{}})
				_ = conn.Write(ctx, websocket.MessageText, ev)
			}
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockCDPServer) wsURL() string {
	return "ws" + strings.TrimPrefix(m.srv.URL, "http")
}

func (m *mockCDPServer) setPage(u, title string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.currentURL = u
	m.title = title
}

func (m *mockCDPServer) setCookies(cookies []cdpCookie) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cookies = append([]cdpCookie(nil), cookies...)
}

func (m *mockCDPServer) getCalls() []mockCDPCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]mockCDPCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *mockCDPServer) getSetCookiesCalls() [][]map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]map[string]any, len(m.setCookiesCalls))
	copy(out, m.setCookiesCalls)
	return out
}

func newMockBrowserKeeper(t *testing.T, mock *mockCDPServer, idleTimeout time.Duration, onClose func()) *BrowserKeeper {
	t.Helper()
	bk := NewBrowserKeeper(BrowserKeeperConfig{
		ProfileRoot: t.TempDir(),
		BrowserBin:  "/nonexistent/mock-browser",
		IdleTimeout: idleTimeout,
	})
	t.Cleanup(bk.Close)

	bk.mu.Lock()
	bk.available = true
	bk.browserBin = "/mock/chromium-browser"
	bk.initErr = ""
	bk.mu.Unlock()

	bk.refreshWait = 15 * time.Millisecond
	bk.actionDelay = 5 * time.Millisecond
	bk.launchFn = func(ctx context.Context, _ int64, _ string) (*browserProcess, error) {
		cdp, err := dialCDP(ctx, mock.wsURL())
		if err != nil {
			return nil, err
		}
		return &browserProcess{
			cdp:     cdp,
			closeFn: onClose,
		}, nil
	}
	return bk
}

func TestValidateAllowedBrowserURL_SSRFProtection(t *testing.T) {
	allowed := []string{
		"https://www.goofish.com/im",
		"https://goofish.com/",
		"https://passport.goofish.com/mini_login.htm?appName=xianyu",
		"https://login.taobao.com/member/login.jhtml",
		"https://g.alicdn.com/sd/baxia/1.0/index.js",
		"https://www.goofish.com:443/im",
	}
	for _, u := range allowed {
		if _, err := validateAllowedBrowserURL(u); err != nil {
			t.Errorf("expected allowed URL %q, got error: %v", u, err)
		}
	}

	blocked := []string{
		"",
		"http://www.goofish.com/im",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"chrome://settings",
		"https://127.0.0.1/admin",
		"https://169.254.169.254/latest/meta-data/",
		"https://evilgoofish.com/im",
		"https://goofish.com.evil.com/im",
		"https://goofish.com@evil.com/im",
		"https://www.goofish.com:8080/im",
		"https://example.com/",
	}
	for _, u := range blocked {
		if got, err := validateAllowedBrowserURL(u); err == nil {
			t.Errorf("expected SSRF URL %q to be rejected, got %q", u, got)
		}
	}
}

func TestMergeCDPCookies_DomainPriorityAndExpiry(t *testing.T) {
	now := time.Now().Unix()
	raw := []cdpCookie{
		{Name: "cookie2", Value: "from_taobao", Domain: ".taobao.com", Expires: float64(now + 3600)},
		{Name: "cookie2", Value: "from_idlefish", Domain: ".idlefish.com", Expires: float64(now + 3600)},
		{Name: "cookie2", Value: "from_goofish", Domain: ".goofish.com", Expires: float64(now + 3600)},
		{Name: "sgcookie", Value: "sg_taobao", Domain: ".taobao.com", Expires: -1}, // session cookie
		{Name: "unb", Value: "12345", Domain: ".goofish.com", Expires: 0},          // session cookie
		{Name: "expired_key", Value: "stale", Domain: ".goofish.com", Expires: float64(now - 60)},
		{Name: "evil_key", Value: "bad", Domain: ".evil.com", Expires: float64(now + 3600)},
		{Name: "empty_val", Value: "   ", Domain: ".goofish.com", Expires: float64(now + 3600)},
	}

	header, m, count := mergeCDPCookies(raw, now)
	if count != 3 {
		t.Fatalf("expected 3 valid cookies, got %d (%+v)", count, m)
	}
	if m["cookie2"] != "from_goofish" {
		t.Fatalf("expected goofish.com priority for cookie2, got %q", m["cookie2"])
	}
	if m["sgcookie"] != "sg_taobao" || m["unb"] != "12345" {
		t.Fatalf("unexpected merged cookies: %+v", m)
	}
	if _, ok := m["expired_key"]; ok {
		t.Fatalf("expired cookie should have been excluded")
	}
	if _, ok := m["evil_key"]; ok {
		t.Fatalf("non-allowlisted domain cookie should have been excluded")
	}
	if !strings.Contains(header, "cookie2=from_goofish") || !strings.Contains(header, "unb=12345") {
		t.Fatalf("unexpected cookie header: %q", header)
	}
}

func TestBrowserKeeper_RefreshAccount_SeedWithoutClobberAndPersist(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "70001", "unb=70001; cookie2=db_old_c2; _tb_token_=db_tb; custom_key=db_custom")

	mock := newMockCDPServer(t)
	// Simulate Chromium's persistent profile already holding a FRESHER cookie2 on .goofish.com,
	// while missing _tb_token_ and custom_key (and missing .taobao.com cookies).
	mock.setCookies([]cdpCookie{
		{Name: "cookie2", Value: "profile_fresher_c2", Domain: ".goofish.com", Expires: float64(time.Now().Add(24 * time.Hour).Unix())},
		{Name: "unb", Value: "70001", Domain: ".goofish.com", Expires: float64(time.Now().Add(24 * time.Hour).Unix())},
		{Name: "_m_h5_tk", Value: "fresh_tk_123", Domain: ".goofish.com", Expires: float64(time.Now().Add(24 * time.Hour).Unix())},
	})

	bk := newMockBrowserKeeper(t, mock, 5*time.Minute, nil)
	res := bk.RefreshAccount(ctx, store, accID)
	if !res.Success || !res.LoggedIn || !res.CookieRotated || res.RiskBlocked {
		t.Fatalf("unexpected RefreshAccount result: %+v", res)
	}
	if res.CurrentURL != defaultGoofishIMURL {
		t.Fatalf("expected CurrentURL=%q, got %q", defaultGoofishIMURL, res.CurrentURL)
	}

	// Verify stealth script and Page.navigate were invoked.
	calls := mock.getCalls()
	var sawStealth, sawNavigate bool
	for _, c := range calls {
		if c.Method == "Page.addScriptToEvaluateOnNewDocument" && strings.Contains(asString(c.Params["source"]), "webdriver") {
			sawStealth = true
		}
		if c.Method == "Page.navigate" && asString(c.Params["url"]) == defaultGoofishIMURL {
			sawNavigate = true
		}
	}
	if !sawStealth || !sawNavigate {
		t.Fatalf("expected stealth=%v and navigate=%v", sawStealth, sawNavigate)
	}

	// Verify Network.setCookies NEVER overwrote .goofish.com's fresher cookie2,
	// while seeding missing keys (_tb_token_, custom_key on .goofish.com; cookie2/unb/_tb_token_ on .taobao.com).
	batches := mock.getSetCookiesCalls()
	if len(batches) == 0 {
		t.Fatalf("expected Network.setCookies to seed missing keys")
	}
	var seededCustomGoofish, seededCookie2Taobao bool
	for _, c := range batches[0] {
		name := asString(c["name"])
		dom := asString(c["domain"])
		if name == "cookie2" && dom == ".goofish.com" {
			t.Fatalf("MUST NOT clobber fresher cookie2 already present on .goofish.com: %+v", c)
		}
		if name == "custom_key" && dom == ".goofish.com" {
			seededCustomGoofish = true
		}
		if name == "cookie2" && dom == ".taobao.com" {
			seededCookie2Taobao = true
		}
	}
	if !seededCustomGoofish || !seededCookie2Taobao {
		t.Fatalf("expected missing keys seeded: customGoofish=%v cookie2Taobao=%v", seededCustomGoofish, seededCookie2Taobao)
	}

	// Verify DB persistence & profile marker.
	var dbCookie, cookieStatus, kaStatus, sessionRefreshed string
	if err := store.DB.QueryRowContext(ctx, `
		SELECT cookie, cookie_status, keepalive_status, COALESCE(session_refreshed_at, '')
		FROM accounts WHERE id = ?
	`, accID).Scan(&dbCookie, &cookieStatus, &kaStatus, &sessionRefreshed); err != nil {
		t.Fatalf("query DB: %v", err)
	}
	parsed, _ := ParseCookie(dbCookie)
	if parsed["cookie2"] != "profile_fresher_c2" || parsed["_m_h5_tk"] != "fresh_tk_123" {
		t.Fatalf("expected fresher profile cookies persisted to DB, got %+v", parsed)
	}
	if cookieStatus != "valid" || kaStatus != "ok" || sessionRefreshed == "" {
		t.Fatalf("unexpected account status after refresh: cookieStatus=%q kaStatus=%q sessionRefreshed=%q", cookieStatus, kaStatus, sessionRefreshed)
	}
	if !bk.HasProfile(accID) {
		t.Fatalf("expected HasProfile(%d) to be true after successful refresh", accID)
	}
	st := bk.Status()
	if !st.Available || st.ProfiledAccounts[accID] == "" {
		t.Fatalf("expected ProfiledAccounts[%d] populated in Status: %+v", accID, st)
	}
}

func TestBrowserKeeper_RefreshAccount_RiskAndLoginDetection(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "70002", "unb=70002; cookie2=c2")

	mock := newMockCDPServer(t)
	mock.setCookies([]cdpCookie{
		{Name: "unb", Value: "70002", Domain: ".goofish.com"},
		{Name: "cookie2", Value: "c2", Domain: ".goofish.com"},
	})
	mock.setPage("https://sec.taobao.com/query.htm?punish=rgv587", "安全验证")
	bk := newMockBrowserKeeper(t, mock, 5*time.Minute, nil)
	// Keep page stuck on punish URL after navigate by overriding title/url check.
	origLaunch := bk.launchFn
	bk.launchFn = func(ctx context.Context, id int64, dir string) (*browserProcess, error) {
		p, err := origLaunch(ctx, id, dir)
		if err == nil {
			go func() {
				time.Sleep(5 * time.Millisecond)
				mock.setPage("https://sec.taobao.com/query.htm?punish=rgv587", "安全验证")
			}()
		}
		return p, err
	}

	res := bk.RefreshAccount(ctx, store, accID)
	if res.Success || !res.RiskBlocked || res.LoggedIn {
		t.Fatalf("expected risk-blocked result, got %+v", res)
	}
}

func TestBrowserKeeper_InteractiveSessionActionsAutoSyncAndIdleReap(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "70003", "unb=70003; cookie2=old_expired")
	_, _ = store.DB.ExecContext(ctx, `UPDATE accounts SET cookie_status = 'expired' WHERE id = ?`, accID)

	mock := newMockCDPServer(t)
	// Start on login page with no valid cookies yet.
	mock.setPage("https://passport.goofish.com/mini_login.htm", "闲鱼登录")

	var closedCount atomic.Int32
	bk := newMockBrowserKeeper(t, mock, 120*time.Millisecond, func() {
		closedCount.Add(1)
	})

	// 1. Start interactive session on passport login page.
	state, err := bk.StartInteractive(ctx, store, accID, "https://passport.goofish.com/mini_login.htm")
	if err != nil {
		t.Fatalf("StartInteractive failed: %v", err)
	}
	if !state.Active || state.ViewportW != 1280 || state.ViewportH != 800 || state.ScreenshotB64 == "" {
		t.Fatalf("unexpected start state: %+v", state)
	}
	if state.LoggedIn || state.Synced {
		t.Fatalf("should not be logged in on passport page: %+v", state)
	}

	// Verify active session shows up in Status().
	st := bk.Status()
	if len(st.ActiveSessions) != 1 || st.ActiveSessions[0] != accID {
		t.Fatalf("expected active session [%d], got %+v", accID, st.ActiveSessions)
	}

	// 2. Click action.
	if _, err := bk.PerformInteractiveAction(ctx, store, accID, BrowserAction{Type: "click", X: 320, Y: 240}); err != nil {
		t.Fatalf("click action failed: %v", err)
	}

	// 3. Drag action (Alibaba slider captcha: move + press + 14 interpolated moves + release = 17 mouse events).
	beforeDragCalls := len(mock.getCalls())
	if _, err := bk.PerformInteractiveAction(ctx, store, accID, BrowserAction{
		Type: "drag", X: 100, Y: 400, ToX: 380, ToY: 402,
	}); err != nil {
		t.Fatalf("drag action failed: %v", err)
	}
	dragMouseEvents := 0
	for _, c := range mock.getCalls()[beforeDragCalls:] {
		if c.Method == "Input.dispatchMouseEvent" {
			dragMouseEvents++
		}
	}
	if dragMouseEvents != 17 {
		t.Fatalf("expected 17 mouse events for 14-step drag (move+down+14*move+up), got %d", dragMouseEvents)
	}

	// 4. Type + Key actions.
	if _, err := bk.PerformInteractiveAction(ctx, store, accID, BrowserAction{Type: "type", Text: "hello"}); err != nil {
		t.Fatalf("type action failed: %v", err)
	}
	if _, err := bk.PerformInteractiveAction(ctx, store, accID, BrowserAction{Type: "key", Key: "Enter"}); err != nil {
		t.Fatalf("key action failed: %v", err)
	}

	// 5. Navigate SSRF rejection vs allowed URL.
	if _, err := bk.PerformInteractiveAction(ctx, store, accID, BrowserAction{Type: "navigate", URL: "http://127.0.0.1:9081/api/health"}); err == nil {
		t.Fatalf("expected SSRF navigate URL to fail")
	}
	if _, err := bk.PerformInteractiveAction(ctx, store, accID, BrowserAction{Type: "reload"}); err != nil {
		t.Fatalf("reload action failed: %v", err)
	}

	// 6. Simulate user completing QR scan -> redirected to www.goofish.com/im with fresh cookies.
	mock.setPage("https://www.goofish.com/im", "闲鱼 - 消息")
	mock.setCookies([]cdpCookie{
		{Name: "unb", Value: "70003", Domain: ".goofish.com"},
		{Name: "cookie2", Value: "brand_new_c2", Domain: ".goofish.com"},
		{Name: "sgcookie", Value: "brand_new_sg", Domain: ".taobao.com"},
	})

	// CaptureInteractive should auto-sync and return Synced=true on the FIRST capture.
	cap1, err := bk.CaptureInteractive(ctx, store, accID)
	if err != nil {
		t.Fatalf("CaptureInteractive 1 failed: %v", err)
	}
	if !cap1.LoggedIn || !cap1.Synced || cap1.AccountKey != "70003" {
		t.Fatalf("expected auto-sync on first capture, got %+v", cap1)
	}

	// Subsequent CaptureInteractive with unchanged cookies should NOT repeatedly set Synced=true.
	cap2, err := bk.CaptureInteractive(ctx, store, accID)
	if err != nil {
		t.Fatalf("CaptureInteractive 2 failed: %v", err)
	}
	if !cap2.LoggedIn || cap2.Synced {
		t.Fatalf("expected LoggedIn=true Synced=false on second unchanged capture, got %+v", cap2)
	}

	// Explicit SyncInteractiveCookies MUST return Synced=true.
	syncState, err := bk.SyncInteractiveCookies(ctx, store, accID)
	if err != nil {
		t.Fatalf("SyncInteractiveCookies failed: %v", err)
	}
	if !syncState.Synced || !syncState.LoggedIn {
		t.Fatalf("expected Synced=true from SyncInteractiveCookies, got %+v", syncState)
	}

	// RefreshAccount while interactive session is open must reuse cleanly without fighting lock.
	refreshWhileOpen := bk.RefreshAccount(ctx, store, accID)
	if !refreshWhileOpen.Success || !refreshWhileOpen.LoggedIn {
		t.Fatalf("expected RefreshAccount to reuse live interactive session cleanly: %+v", refreshWhileOpen)
	}

	// 7. Verify idle reaper closes the session automatically after idleTimeout (120ms).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if closedCount.Load() > 0 && len(bk.Status().ActiveSessions) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if closedCount.Load() == 0 || len(bk.Status().ActiveSessions) != 0 {
		t.Fatalf("expected idle session to be reaped: closedCount=%d active=%+v", closedCount.Load(), bk.Status().ActiveSessions)
	}

	// CaptureInteractive after reap returns Active=false gracefully.
	afterReap, err := bk.CaptureInteractive(ctx, store, accID)
	if err != nil || afterReap.Active {
		t.Fatalf("expected Active=false after idle reap, got state=%+v err=%v", afterReap, err)
	}
}

func TestRenewAccountSession_UnavailableBrowserGracefulFallback(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "80001", "unb=80001; cookie2=c2_ok; _m_h5_tk=tk_1")

	unavailBK := NewBrowserKeeper(BrowserKeeperConfig{
		ProfileRoot: t.TempDir(),
		BrowserBin:  "/nonexistent/chromium-binary",
	})
	defer unavailBK.Close()
	if unavailBK.Available() {
		t.Fatalf("expected Available()=false for nonexistent browser binary")
	}

	prevBK := DefaultBrowserKeeper()
	SetDefaultBrowserKeeper(unavailBK)
	defer SetDefaultBrowserKeeper(prevBK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hasLogin.do" {
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]any{"data": map[string]any{}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::调用成功"},
			"data": map[string]any{"accessToken": "tok_ok"},
		})
	}))
	defer srv.Close()

	origURL := passportHasLoginURL
	passportHasLoginURL = srv.URL + "/hasLogin.do"
	defer func() { passportHasLoginURL = origURL }()

	res := RenewAccountSession(ctx, store, nil, accID, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if !res.Success || res.Method != "passport+mtop" {
		t.Fatalf("expected graceful fallback to passport+mtop, got %+v", res)
	}
}

func TestRenewAccountSession_BrowserFirstAndSelfHealFallback(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "80002", "unb=80002; cookie2=stale_c2; _m_h5_tk=old_tk_1")

	mock := newMockCDPServer(t)
	mock.setCookies([]cdpCookie{
		{Name: "unb", Value: "80002", Domain: ".goofish.com"},
		{Name: "cookie2", Value: "healed_c2", Domain: ".goofish.com"},
		{Name: "_m_h5_tk", Value: "healed_tk_2", Domain: ".goofish.com"},
	})
	bk := newMockBrowserKeeper(t, mock, 5*time.Minute, nil)

	prevBK := DefaultBrowserKeeper()
	SetDefaultBrowserKeeper(bk)
	defer SetDefaultBrowserKeeper(prevBK)

	var mtopAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hasLogin.do" {
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]any{"data": map[string]any{}}})
			return
		}
		n := mtopAttempts.Add(1)
		if n == 1 && strings.Contains(r.Header.Get("Cookie"), "stale_c2") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"FAIL_SYS_SESSION_EXPIRED::Session过期"},
			})
			return
		}
		if !strings.Contains(r.Header.Get("Cookie"), "healed_c2") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"FAIL_SYS_SESSION_EXPIRED::missing healed cookie"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::调用成功"},
			"data": map[string]any{"accessToken": "tok_healed"},
		})
	}))
	defer srv.Close()

	origURL := passportHasLoginURL
	passportHasLoginURL = srv.URL + "/hasLogin.do"
	defer func() { passportHasLoginURL = origURL }()

	// First run: account has NO profile yet -> MTOP fails with SESSION_EXPIRED -> self-heals via BrowserKeeper -> retries MTOP -> succeeds!
	res1 := RenewAccountSession(ctx, store, nil, accID, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if !res1.Success || res1.Method != "browser+mtop" || !res1.CookieRotated {
		t.Fatalf("expected self-heal browser+mtop success, got %+v", res1)
	}
	if mtopAttempts.Load() != 2 {
		t.Fatalf("expected 2 MTOP attempts (initial fail + healed retry), got %d", mtopAttempts.Load())
	}
	if !bk.HasProfile(accID) {
		t.Fatalf("expected profile marker written after self-heal")
	}

	// Second run: account NOW has a profile -> runs BrowserKeeper FIRST, then MTOP once!
	mtopAttempts.Store(0)
	mock.setCookies([]cdpCookie{
		{Name: "unb", Value: "80002", Domain: ".goofish.com"},
		{Name: "cookie2", Value: "healed_c2", Domain: ".goofish.com"},
		{Name: "_m_h5_tk", Value: "healed_tk_3", Domain: ".goofish.com"},
	})
	res2 := RenewAccountSession(ctx, store, nil, accID, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if !res2.Success || res2.Method != "browser+mtop" || !res2.CookieRotated {
		t.Fatalf("expected browser-first browser+mtop success, got %+v", res2)
	}
	if mtopAttempts.Load() != 1 {
		t.Fatalf("expected 1 MTOP attempt when browser ran first, got %d", mtopAttempts.Load())
	}
}

func TestBrowserKeeper_FallbackGetAllCookiesStopAndJSONContract(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "80003", "unb=80003; cookie2=init")

	mock := newMockCDPServer(t)
	mock.failStorageGet = true
	mock.setCookies([]cdpCookie{
		{Name: "unb", Value: "80003", Domain: ".goofish.com"},
		{Name: "cookie2", Value: "from_network_fallback", Domain: ".goofish.com"},
	})
	var closed atomic.Bool
	bk := newMockBrowserKeeper(t, mock, 5*time.Minute, func() { closed.Store(true) })

	// Status JSON must serialize non-nil empty slices/maps as [] and {}.
	stBytes, err := json.Marshal(bk.Status())
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	stJSON := string(stBytes)
	if !strings.Contains(stJSON, `"active_sessions":[]`) || !strings.Contains(stJSON, `"profiled_accounts":{}`) {
		t.Fatalf("expected non-null active_sessions and profiled_accounts in JSON: %s", stJSON)
	}

	// Start interactive, verify Network.getAllCookies fallback works, then StopInteractive cleanly closes it.
	state, err := bk.StartInteractive(ctx, store, accID, "")
	if err != nil {
		t.Fatalf("StartInteractive: %v", err)
	}
	if !state.LoggedIn || !state.Synced {
		t.Fatalf("expected fallback Network.getAllCookies to detect login and sync, got %+v", state)
	}
	bk.StopInteractive(accID)
	if !closed.Load() {
		t.Fatalf("expected StopInteractive to invoke process close")
	}
	if len(bk.Status().ActiveSessions) != 0 {
		t.Fatalf("expected 0 active sessions after StopInteractive, got %+v", bk.Status().ActiveSessions)
	}
}

func TestPersistBrowserCookies_ClearsStaleLastError(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "80004", "unb=80004; cookie2=init")

	for _, rotated := range []bool{true, false} {
		if _, err := store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET cookie_status = 'expired', keepalive_status = 'failed',
			    keepalive_error = 'old browser error', last_error = 'FAIL_SYS_SESSION_EXPIRED::Session过期'
			WHERE id = ?
		`, accID); err != nil {
			t.Fatalf("seed stale error (rotated=%v): %v", rotated, err)
		}

		if err := persistBrowserCookies(ctx, store, accID, "unb=80004; cookie2=fresh", rotated); err != nil {
			t.Fatalf("persistBrowserCookies(rotated=%v): %v", rotated, err)
		}

		var cookieStatus, kaStatus, kaErr, lastErr string
		if err := store.DB.QueryRowContext(ctx, `
			SELECT cookie_status, keepalive_status, keepalive_error, last_error FROM accounts WHERE id = ?
		`, accID).Scan(&cookieStatus, &kaStatus, &kaErr, &lastErr); err != nil {
			t.Fatalf("query account: %v", err)
		}
		if cookieStatus != "valid" || kaStatus != "ok" || kaErr != "" || lastErr != "" {
			t.Fatalf("unexpected state after persistBrowserCookies(rotated=%v): cookie_status=%q keepalive_status=%q keepalive_error=%q last_error=%q",
				rotated, cookieStatus, kaStatus, kaErr, lastErr)
		}
	}
}

