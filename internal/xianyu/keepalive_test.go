package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestKeepAliveMigrationsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	// Re-run explicitly to verify idempotency.
	if err := db.EnsureKeepAliveMigrations(ctx, store.DB); err != nil {
		t.Fatalf("second EnsureKeepAliveMigrations failed: %v", err)
	}

	// Verify accounts columns exist and are queryable.
	accID := insertTestAccount(t, store, "20001", "unb=20001; cookie2=orig")
	var devID, kaStatus, kaErr string
	if err := store.DB.QueryRowContext(ctx, `
		SELECT device_id, keepalive_status, keepalive_error FROM accounts WHERE id = ?
	`, accID).Scan(&devID, &kaStatus, &kaErr); err != nil {
		t.Fatalf("query keepalive columns on accounts: %v", err)
	}
	if kaStatus != "unknown" || devID != "" || kaErr != "" {
		t.Fatalf("unexpected defaults: device_id=%q keepalive_status=%q keepalive_error=%q", devID, kaStatus, kaErr)
	}

	// Verify relogin_tokens and notification_logs tables exist.
	nowStr := db.FormatUTCTime(db.NowUTC())
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO relogin_tokens (token, account_id, qr_session_json, status, expires_at, created_at)
		VALUES ('tok-1', ?, '{}', 'pending', ?, ?)
	`, accID, nowStr, nowStr); err != nil {
		t.Fatalf("insert relogin_tokens failed: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO notification_logs (event, title, channel, success, detail, created_at)
		VALUES ('session_expired', 'alert', 'bark', 1, 'ok', ?)
	`, nowStr); err != nil {
		t.Fatalf("insert notification_logs failed: %v", err)
	}
}

func TestAtomicCookieMerge_NoEmptyWipeAndConcurrentSafe(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "30001", "unb=30001; cookie2=c2_init; sgcookie=sg_init; _m_h5_tk=tk_init_1")

	// Empty values in incoming cookie MUST NOT wipe valid DB keys like unb or cookie2.
	if err := UpdateAccountCookiesByDBID(ctx, store, accID, "unb=; cookie2=; _m_h5_tk=tk_new_2"); err != nil {
		t.Fatalf("UpdateAccountCookiesByDBID: %v", err)
	}
	var dbCookie string
	_ = store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE id = ?`, accID).Scan(&dbCookie)
	parsed, err := ParseCookie(dbCookie)
	if err != nil {
		t.Fatalf("ParseCookie: %v", err)
	}
	if parsed["unb"] != "30001" || parsed["cookie2"] != "c2_init" || parsed["_m_h5_tk"] != "tk_new_2" {
		t.Fatalf("empty values clobbered valid keys: %+v", parsed)
	}

	// Concurrent updates touching disjoint keys must all be preserved without clobbering.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := fmt.Sprintf("k%d=v%d", idx, idx)
			if idx%2 == 0 {
				_ = UpdateAccountCookiesByDBID(ctx, store, accID, key)
			} else {
				_ = UpdateAccountCookiesInDB(ctx, store, "30001", key)
			}
		}(i)
	}
	wg.Wait()

	_ = store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE id = ?`, accID).Scan(&dbCookie)
	parsed, err = ParseCookie(dbCookie)
	if err != nil {
		t.Fatalf("ParseCookie after concurrent writes: %v", err)
	}
	if parsed["unb"] != "30001" || parsed["sgcookie"] != "sg_init" {
		t.Fatalf("base keys lost after concurrent updates: %+v", parsed)
	}
	for i := 0; i < 16; i++ {
		k := fmt.Sprintf("k%d", i)
		want := fmt.Sprintf("v%d", i)
		if parsed[k] != want {
			t.Fatalf("missing concurrent key %s: got %q want %q", k, parsed[k], want)
		}
	}
}

func TestRenewAccountSession_PassportHasLoginAndMTOP(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "40001", "unb=40001; cookie2=old_c2; _tb_token_=old_tb; _m_h5_tk=oldtk_1; tracknick=seller40001")

	var asyncCalled, iframeCalled, mtopCalled bool
	var capturedDeviceID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hasLogin.do":
			if r.Method != http.MethodPost {
				t.Errorf("expected POST to hasLogin.do, got %s", r.Method)
			}
			_ = r.ParseForm()
			if r.FormValue("appName") != "xianyu" || r.FormValue("fromSite") != "77" || r.FormValue("_csrf_token") != "old_tb" {
				t.Errorf("unexpected hasLogin form: %+v", r.Form)
			}
			http.SetCookie(w, &http.Cookie{Name: "cookie2", Value: "rotated_c2"})
			http.SetCookie(w, &http.Cookie{Name: "_tb_token_", Value: "rotated_tb"})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": map[string]any{
					"data": map[string]any{
						"asyncUrls":         []string{"http://" + r.Host + "/sso/async1"},
						"iframeRedirectUrl": "http://" + r.Host + "/sso/iframe",
					},
				},
			})
		case "/sso/async1":
			asyncCalled = true
			http.SetCookie(w, &http.Cookie{Name: "sgcookie", Value: "rotated_sg"})
			w.WriteHeader(http.StatusOK)
		case "/sso/iframe":
			iframeCalled = true
			http.SetCookie(w, &http.Cookie{Name: "unb", Value: "40001"})
			w.WriteHeader(http.StatusOK)
		default:
			if r.URL.Query().Get("api") == IMTokenAPI {
				mtopCalled = true
				_ = r.ParseForm()
				var payload map[string]any
				_ = json.Unmarshal([]byte(r.FormValue("data")), &payload)
				capturedDeviceID = asString(payload["deviceId"])
				http.SetCookie(w, &http.Cookie{Name: "_m_h5_tk", Value: "newtk_999"})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ret": []string{"SUCCESS::调用成功"},
					"data": map[string]any{
						"accessToken": "lwp_tok_123",
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origURL := passportHasLoginURL
	passportHasLoginURL = srv.URL + "/hasLogin.do"
	defer func() { passportHasLoginURL = origURL }()

	origValidator := ssoURLValidator
	ssoURLValidator = func(u string) bool {
		return strings.HasPrefix(u, srv.URL+"/") || origValidator(u)
	}
	defer func() { ssoURLValidator = origValidator }()

	guard := NewRiskGuard(time.Millisecond, nil)
	res := RenewAccountSession(ctx, store, guard, accID, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})

	if !res.Success || !res.CookieRotated || res.SessionExpired || res.RiskBlocked {
		t.Fatalf("unexpected RenewAccountSession result: %+v", res)
	}
	if !asyncCalled || !iframeCalled || !mtopCalled {
		t.Fatalf("expected all stages called: async=%v iframe=%v mtop=%v", asyncCalled, iframeCalled, mtopCalled)
	}
	if capturedDeviceID == "" {
		t.Fatalf("expected persistent deviceId sent to IMTokenAPI")
	}

	var dbCookie, dbDevID, kaStatus, sessionRefreshed string
	if err := store.DB.QueryRowContext(ctx, `
		SELECT cookie, device_id, keepalive_status, COALESCE(session_refreshed_at, '')
		FROM accounts WHERE id = ?
	`, accID).Scan(&dbCookie, &dbDevID, &kaStatus, &sessionRefreshed); err != nil {
		t.Fatalf("query accounts after keepalive: %v", err)
	}
	if kaStatus != "ok" || sessionRefreshed == "" || dbDevID != capturedDeviceID {
		t.Fatalf("unexpected DB state: kaStatus=%q sessionRefreshed=%q dbDevID=%q captured=%q", kaStatus, sessionRefreshed, dbDevID, capturedDeviceID)
	}
	parsed, _ := ParseCookie(dbCookie)
	if parsed["cookie2"] != "rotated_c2" || parsed["sgcookie"] != "rotated_sg" || parsed["_m_h5_tk"] != "newtk_999" {
		t.Fatalf("expected rotated cookies persisted, got %+v", parsed)
	}
}

func TestBuildXianyuAppJumpURL(t *testing.T) {
	if got := BuildXianyuAppJumpURL("   "); got != "" {
		t.Fatalf("expected empty jump URL for blank input, got %q", got)
	}
	qr := "https://login.m.taobao.com/qrcodeCheck.htm?lgToken=abc123&tbScanOpenType=Notification"
	got := BuildXianyuAppJumpURL(qr)
	want := "fleamarket://2.taobao.com/onepiece?url=https%3A%2F%2Flogin.m.taobao.com%2FqrcodeCheck.htm%3FlgToken%3Dabc123%26tbScanOpenType%3DNotification"
	if got != want {
		t.Fatalf("BuildXianyuAppJumpURL mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func TestEnsureAccountDeviceID_Persistent(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "50001", "unb=50001; cookie2=abc")

	id1 := EnsureAccountDeviceID(ctx, store, accID, "50001")
	if id1 == "" || !strings.HasSuffix(id1, "-50001") {
		t.Fatalf("unexpected generated device_id: %q", id1)
	}
	id2 := EnsureAccountDeviceID(ctx, store, accID, "50001")
	if id2 != id1 {
		t.Fatalf("expected persistent device_id %q, got %q", id1, id2)
	}

	live, err := NewXianyuLiveWithDevice("50001", "unb=50001; cookie2=abc", id1)
	if err != nil {
		t.Fatalf("NewXianyuLiveWithDevice: %v", err)
	}
	if live.DeviceID != id1 {
		t.Fatalf("expected XianyuLive.DeviceID=%q, got %q", id1, live.DeviceID)
	}
}

func TestCSTOrderTimestampConversion(t *testing.T) {
	// Bare Goofish timestamp is Asia/Shanghai (UTC+8), NOT UTC.
	pt := ParseOrderTime("2026-12-06 20:30:00")
	if pt == nil {
		t.Fatalf("ParseOrderTime returned nil")
	}
	if got := pt.UTC().Format(time.RFC3339); got != "2026-12-06T12:30:00Z" {
		t.Fatalf("expected 2026-12-06T12:30:00Z (CST-8h), got %s", got)
	}

	// Explicit UTC timestamp must remain unchanged.
	ptUTC := ParseOrderTime("2026-12-06T12:30:00Z")
	if ptUTC == nil || ptUTC.UTC().Format(time.RFC3339) != "2026-12-06T12:30:00Z" {
		t.Fatalf("explicit UTC timestamp altered: %v", ptUTC)
	}

	// NormalizeOrderNode formats CST Goofish fields as UTC RFC3339 (2006-01-02T15:04:05Z).
	node := NormalizeOrderNode(map[string]any{
		"commonData": map[string]any{
			"orderId":        "999000111222333",
			"orderStatus":    "等待卖家发货",
			"createTime":     "2026-12-06 00:15:00",
			"paySuccessTime": "2026-12-06 00:16:30",
			"consignTime":    "2026-12-06 08:00:00",
		},
	}, "")
	if node.CreateTime != "2026-12-05T16:15:00Z" {
		t.Fatalf("CreateTime expected 2026-12-05T16:15:00Z, got %q", node.CreateTime)
	}
	if node.PaidTime != "2026-12-05T16:16:30Z" {
		t.Fatalf("PaidTime expected 2026-12-05T16:16:30Z, got %q", node.PaidTime)
	}
	if node.ShippedTime != "2026-12-06T00:00:00Z" {
		t.Fatalf("ShippedTime expected 2026-12-06T00:00:00Z, got %q", node.ShippedTime)
	}
}

func TestXianyuLive_ZombieWSAuthProbeDisconnects(t *testing.T) {
	// Mock MTOP token endpoint.
	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::ok"},
			"data": map[string]any{"accessToken": "tok-probe"},
		})
	}))
	defer mtopSrv.Close()

	// Mock WS server that accepts /reg, responds 200 to initial ackSyncHead, then returns 400 on probes.
	var probeCalls int
	var probeMu sync.Mutex
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			var frame map[string]any
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			lwp := asString(frame["lwp"])
			mid := mapStr(asMap(frame["headers"]), "mid")
			switch lwp {
			case "/reg":
				raw, _ := json.Marshal(map[string]any{"code": 200, "headers": map[string]any{"mid": mid}})
				_ = conn.Write(ctx, websocket.MessageText, raw)
			case "/r/SyncStatus/getState":
				probeMu.Lock()
				probeCalls++
				n := probeCalls
				probeMu.Unlock()
				code := 400
				if n == 1 {
					// Initial ackSyncHead on connect succeeds.
					code = 200
				}
				raw, _ := json.Marshal(map[string]any{
					"code":    code,
					"reason":  "auth expired",
					"headers": map[string]any{"mid": mid},
					"body":    map[string]any{},
				})
				_ = conn.Write(ctx, websocket.MessageText, raw)
			case "/r/SyncStatus/ackDiff":
				raw, _ := json.Marshal(map[string]any{"code": 200, "headers": map[string]any{"mid": mid}})
				_ = conn.Write(ctx, websocket.MessageText, raw)
			}
		}
	}))
	defer wsSrv.Close()

	live, err := NewXianyuLiveWithDevice("60001", "unb=60001; _m_h5_tk=abc_1", "fixed-dev-60001")
	if err != nil {
		t.Fatalf("NewXianyuLiveWithDevice: %v", err)
	}
	live.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	live.HeartbeatInterval = 10 * time.Millisecond
	live.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	runCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runErr := live.Run(runCtx)
	if runErr == nil || !strings.Contains(runErr.Error(), "LWP 会话鉴权失效") {
		t.Fatalf("expected LWP auth probe disconnect error, got: %v", runErr)
	}
}

func TestRenewAccountSession_ClearsStaleLastErrorAndCircuitOnSuccess(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "40002", "unb=40002; cookie2=c2_init; _m_h5_tk=tk_init_1")

	// Seed stale last_error alongside cookie_status='valid' and failed keepalive fields.
	nowStr := db.FormatUTCTime(db.NowUTC())
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE accounts
		SET cookie_status = 'valid', last_error = 'FAIL_SYS_SESSION_EXPIRED::Session过期',
		    keepalive_status = 'failed', keepalive_error = 'old keepalive error', updated_at = ?
		WHERE id = ?
	`, nowStr, accID); err != nil {
		t.Fatalf("seed stale error: %v", err)
	}

	guard := NewRiskGuard(time.Millisecond, nil)
	guard.OpenCircuit(accID)

	var rotateCookie atomicBool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hasLogin.do" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":{"success":true}}`))
			return
		}
		if rotateCookie.Load() {
			w.Header().Add("Set-Cookie", "cookie2=c2_rotated; Path=/; Domain=.goofish.com")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ret":["SUCCESS::调用成功"],"data":{"accessToken":"tok-ok"}}`))
	}))
	defer srv.Close()

	origHasLogin := passportHasLoginURL
	passportHasLoginURL = srv.URL + "/hasLogin.do"
	defer func() { passportHasLoginURL = origHasLogin }()

	for _, tc := range []struct {
		name   string
		rotate bool
	}{
		{name: "non-rotated", rotate: false},
		{name: "rotated", rotate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rotateCookie.Store(tc.rotate)
			if _, err := store.DB.ExecContext(ctx, `
				UPDATE accounts
				SET cookie_status = 'valid', last_error = 'FAIL_SYS_SESSION_EXPIRED::Session过期',
				    keepalive_status = 'failed', keepalive_error = 'old keepalive error'
				WHERE id = ?
			`, accID); err != nil {
				t.Fatalf("re-seed stale error: %v", err)
			}
			guard.OpenCircuit(accID)

			res := RenewAccountSession(ctx, store, guard, accID, &MTOPOptions{
				BaseURL:    srv.URL,
				HTTPClient: srv.Client(),
			})
			if !res.Success {
				t.Fatalf("expected RenewAccountSession success, got %+v", res)
			}
			if open, _ := guard.IsCircuitOpen(accID); open {
				t.Fatalf("expected RiskGuard circuit to be cleared on keepalive success")
			}

			var cookieStatus, kaStatus, kaErr, lastErr string
			if err := store.DB.QueryRowContext(ctx, `
				SELECT cookie_status, keepalive_status, keepalive_error, last_error FROM accounts WHERE id = ?
			`, accID).Scan(&cookieStatus, &kaStatus, &kaErr, &lastErr); err != nil {
				t.Fatalf("query account: %v", err)
			}
			if cookieStatus != "valid" || kaStatus != "ok" || kaErr != "" || lastErr != "" {
				t.Fatalf("unexpected account state after %s keepalive: cookie_status=%q keepalive_status=%q keepalive_error=%q last_error=%q",
					tc.name, cookieStatus, kaStatus, kaErr, lastErr)
			}
		})
	}
}

type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (b *atomicBool) Load() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.v
}

func (b *atomicBool) Store(v bool) {
	b.mu.Lock()
	b.v = v
	b.mu.Unlock()
}
