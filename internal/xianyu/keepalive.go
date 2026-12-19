package xianyu

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

var passportHasLoginURL = "https://passport.goofish.com/newlogin/hasLogin.do?appName=xianyu&fromSite=77"

// KeepAliveResult summarizes a single account session renewal & validation pass.
type KeepAliveResult struct {
	AccountID      int64  `json:"account_id"`
	Success        bool   `json:"success"`
	CookieRotated  bool   `json:"cookie_rotated"`
	SessionExpired bool   `json:"session_expired"`
	RiskBlocked    bool   `json:"risk_blocked"`
	Method         string `json:"method"`
	Message        string `json:"message"`
	CheckedAt      string `json:"checked_at"`
}

// BuildXianyuAppJumpURL wraps a Goofish QR login content URL in a fleamarket:// deep link
// so mobile users can jump directly into the Xianyu app to confirm login.
func BuildXianyuAppJumpURL(qrContent string) string {
	trimmed := strings.TrimSpace(qrContent)
	if trimmed == "" {
		return ""
	}
	return "fleamarket://2.taobao.com/onepiece?url=" + url.QueryEscape(trimmed)
}

// EnsureAccountDeviceID returns the persisted device_id for accountDBID, generating and
// persisting a stable one if not yet assigned.
func EnsureAccountDeviceID(ctx context.Context, store *db.Store, accountDBID int64, userID string) string {
	cleanUID := strings.TrimSpace(userID)
	if store == nil || store.DB == nil || accountDBID <= 0 {
		return GenerateDeviceID(cleanUID)
	}

	var existingDeviceID, acctID, cookie string
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(device_id, ''), COALESCE(account_id, ''), COALESCE(cookie, '')
		FROM accounts WHERE id = ?
	`, accountDBID).Scan(&existingDeviceID, &acctID, &cookie)
	if err == nil && strings.TrimSpace(existingDeviceID) != "" {
		return strings.TrimSpace(existingDeviceID)
	}
	if opened, decErr := store.OpenCookie(cookie); decErr == nil {
		cookie = opened
	}

	uid := firstNonEmpty(cleanUID, strings.TrimSpace(acctID), ExtractAccountID(cookie))
	newDeviceID := GenerateDeviceID(uid)

	res, execErr := store.DB.ExecContext(ctx, `
		UPDATE accounts
		SET device_id = ?
		WHERE id = ? AND TRIM(COALESCE(device_id, '')) = ''
	`, newDeviceID, accountDBID)
	if execErr == nil {
		if affected, _ := res.RowsAffected(); affected == 0 {
			// Another goroutine may have persisted a device_id concurrently; re-read it.
			var persisted string
			if qErr := store.DB.QueryRowContext(ctx, `SELECT COALESCE(device_id, '') FROM accounts WHERE id = ?`, accountDBID).Scan(&persisted); qErr == nil && strings.TrimSpace(persisted) != "" {
				return strings.TrimSpace(persisted)
			}
		}
	}
	return newDeviceID
}

var trustedSSODomainSuffixes = []string{
	"goofish.com",
	"taobao.com",
	"tmall.com",
	"alibaba.com",
	"alipay.com",
}

func isTrustedSSORedirectURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return false
	}
	for _, suffix := range trustedSSODomainSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

var ssoURLValidator = isTrustedSSORedirectURL

// fetchSSORedirectCookies performs a GET request to an SSO URL while manually following
// up to 5 HTTP 3xx redirects so Set-Cookie headers emitted on intermediate redirect hops
// are preserved rather than silently discarded by Go's default http.Client redirector.
func fetchSSORedirectCookies(ctx context.Context, baseClient *http.Client, rawURL, workingCookie string) map[string]string {
	collected := make(map[string]string)
	target := strings.TrimSpace(rawURL)
	if strings.HasPrefix(target, "//") {
		target = "https:" + target
	}
	if !ssoURLValidator(target) {
		return collected
	}

	noRedirectClient := &http.Client{
		Transport: sharedMTOPTransport,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if baseClient != nil {
		if baseClient.Transport != nil {
			noRedirectClient.Transport = baseClient.Transport
		}
		if baseClient.Timeout > 0 {
			noRedirectClient.Timeout = baseClient.Timeout
		}
	}

	curURL := target
	curCookie := workingCookie
	for hop := 0; hop < 5; hop++ {
		ssoReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, curURL, nil)
		if reqErr != nil {
			break
		}
		ssoReq.Header.Set("User-Agent", DefaultUserAgent)
		ssoReq.Header.Set("Referer", "https://www.goofish.com/")
		if curCookie != "" {
			ssoReq.Header.Set("Cookie", curCookie)
		}
		ssoResp, doErr := noRedirectClient.Do(ssoReq)
		if doErr != nil {
			break
		}
		hopCookies := filterNonEmptyCookies(ExtractCookiesFromResponse(ssoResp))
		loc := strings.TrimSpace(ssoResp.Header.Get("Location"))
		status := ssoResp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(ssoResp.Body, 64*1024))
		_ = ssoResp.Body.Close()

		for k, v := range hopCookies {
			collected[k] = v
		}
		if len(hopCookies) > 0 {
			curCookie = MergeCookieString(curCookie, hopCookies)
		}

		if status >= 300 && status < 400 && loc != "" {
			nextRef, parseErr := ssoReq.URL.Parse(loc)
			if parseErr != nil {
				break
			}
			nextURL := nextRef.String()
			if !ssoURLValidator(nextURL) {
				break
			}
			curURL = nextURL
			continue
		}
		break
	}
	return collected
}

// tryPassportHasLoginRefresh calls Goofish passport hasLogin.do and follows up to 5 SSO
// asyncUrls / iframeRedirectUrl redirects to refresh cookie2/sgcookie/unb/_tb_token_.
func tryPassportHasLoginRefresh(ctx context.Context, client *http.Client, currentCookie string) (map[string]string, bool) {
	if strings.TrimSpace(currentCookie) == "" {
		return nil, false
	}
	existing, err := ParseCookie(currentCookie)
	if err != nil {
		return nil, false
	}
	if client == nil {
		client = newPooledHTTPClient(15 * time.Second)
	}

	loginID := firstNonEmpty(
		decodeCookieNick(existing["tracknick"]),
		decodeCookieNick(existing["_nk_"]),
		decodeCookieNick(existing["dnk"]),
		decodeCookieNick(existing["lgc"]),
		strings.TrimSpace(existing["unb"]),
		strings.TrimSpace(existing["munb"]),
	)
	csrfToken := strings.TrimSpace(existing["_tb_token_"])
	umidToken := firstNonEmpty(strings.TrimSpace(existing["umidToken"]), strings.TrimSpace(existing["cna"]))

	form := url.Values{}
	form.Set("loginId", loginID)
	form.Set("appName", "xianyu")
	form.Set("appEntrance", "web")
	form.Set("fromSite", "77")
	form.Set("isMobile", "false")
	form.Set("_csrf_token", csrfToken)
	form.Set("umidToken", umidToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, passportHasLoginURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://passport.goofish.com")
	req.Header.Set("Referer", "https://www.goofish.com/")
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Cookie", currentCookie)

	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	harvested := filterNonEmptyCookies(ExtractCookiesFromResponse(resp))
	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	drainAndCloseBody(resp.Body)

	workingCookie := currentCookie
	if len(harvested) > 0 {
		workingCookie = MergeCookieString(workingCookie, harvested)
	}

	if readErr == nil && len(rawBody) > 0 {
		var body map[string]any
		if UnmarshalJSONPreserveInts(rawBody, &body) == nil {
			content := asMap(body["content"])
			data := asMap(content["data"])
			if data != nil {
				if rawCookies := asSlice(data["cookies"]); len(rawCookies) > 0 {
					for _, item := range rawCookies {
						part := strings.TrimSpace(asString(item))
						if idx := strings.IndexByte(part, ';'); idx >= 0 {
							part = strings.TrimSpace(part[:idx])
						}
						if idx := strings.IndexByte(part, '='); idx > 0 {
							k := strings.TrimSpace(part[:idx])
							v := strings.TrimSpace(part[idx+1:])
							if k != "" && v != "" {
								harvested[k] = v
							}
						}
					}
					if len(harvested) > 0 {
						workingCookie = MergeCookieString(workingCookie, harvested)
					}
				}

				var ssoURLs []string
				for _, u := range asSlice(data["asyncUrls"]) {
					if s := strings.TrimSpace(asString(u)); s != "" {
						ssoURLs = append(ssoURLs, s)
					}
				}
				if s := strings.TrimSpace(asString(data["iframeRedirectUrl"])); s != "" {
					ssoURLs = append(ssoURLs, s)
				}
				if len(ssoURLs) > 5 {
					ssoURLs = ssoURLs[:5]
				}
				for _, ssoURL := range ssoURLs {
					ssoCookies := fetchSSORedirectCookies(ctx, client, ssoURL, workingCookie)
					for k, v := range ssoCookies {
						harvested[k] = v
					}
					if len(ssoCookies) > 0 {
						workingCookie = MergeCookieString(workingCookie, ssoCookies)
					}
				}
			}
		}
	}

	rotated := false
	for k, v := range harvested {
		if existing[k] != v {
			rotated = true
			break
		}
	}
	return harvested, rotated
}

// RenewAccountSession performs a two-stage session keep-alive for accountDBID:
// (a) Passport hasLogin.do + asyncUrls/iframeRedirectUrl cookie renewal,
// (b) MTOP mtop.taobao.idlemessage.pc.login.token validation with the account's persistent device_id,
// (c) Atomic cookie persistence and accounts keepalive status/timestamp updates.
func RenewAccountSession(ctx context.Context, store *db.Store, guard *RiskGuard, accountDBID int64, opts *MTOPOptions) *KeepAliveResult {
	nowStr := db.FormatUTCTime(db.NowUTC())
	result := &KeepAliveResult{
		AccountID: accountDBID,
		Method:    "passport+mtop",
		CheckedAt: nowStr,
	}

	if store == nil || store.DB == nil || accountDBID <= 0 {
		result.Message = "无效的数据库或账号 ID"
		return result
	}

	var acctID, initialCookie string
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(account_id, ''), COALESCE(cookie, '')
		FROM accounts WHERE id = ?
	`, accountDBID).Scan(&acctID, &initialCookie)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			result.Message = "账号不存在"
		} else {
			result.Message = "读取账号失败: " + err.Error()
		}
		return result
	}
	if opened, decErr := store.OpenCookie(initialCookie); decErr != nil {
		result.Message = "解密账号 Cookie 失败: " + decErr.Error()
		return result
	} else {
		initialCookie = opened
	}

	bk := DefaultBrowserKeeper()
	browserAvail := bk != nil && bk.Available()
	hasBrowserProfile := browserAvail && bk.HasProfile(accountDBID)
	browserRefreshed := false
	cookieRotated := false

	reloadCookieFromDB := func(fallback string) string {
		var latest string
		if qErr := store.Reader().QueryRowContext(ctx, `SELECT COALESCE(cookie, '') FROM accounts WHERE id = ?`, accountDBID).Scan(&latest); qErr == nil && strings.TrimSpace(latest) != "" {
			if opened, decErr := store.OpenCookie(latest); decErr == nil && strings.TrimSpace(opened) != "" {
				return strings.TrimSpace(opened)
			}
		}
		return fallback
	}

	initialCookie = strings.TrimSpace(initialCookie)
	if initialCookie == "" && hasBrowserProfile {
		if br := bk.RefreshAccount(ctx, store, accountDBID); br != nil && br.Success {
			browserRefreshed = true
			result.Method = "browser+mtop"
			if br.CookieRotated {
				cookieRotated = true
			}
			initialCookie = reloadCookieFromDB(initialCookie)
		}
	}
	if initialCookie == "" {
		result.SessionExpired = true
		result.Message = "账号 Cookie 为空"
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET last_keepalive_at = ?, keepalive_status = 'failed', keepalive_error = ?, updated_at = ?
			WHERE id = ?
		`, nowStr, result.Message, nowStr, accountDBID); uErr != nil {
			slog.Error("update keepalive empty cookie status failed", "account_id", accountDBID, "err", uErr)
		}
		return result
	}

	var httpClient *http.Client
	if opts != nil && opts.HTTPClient != nil {
		httpClient = opts.HTTPClient
	} else {
		httpClient = newPooledHTTPClient(20 * time.Second)
	}

	currentCookie := initialCookie

	// Stage (0): If a persistent Chromium profile exists for this account, wake it first
	// so Goofish's real Passport/Havana/MTOP JS refreshes long-lived cookies before MTOP validation.
	if hasBrowserProfile && !browserRefreshed {
		if br := bk.RefreshAccount(ctx, store, accountDBID); br != nil && br.Success {
			browserRefreshed = true
			result.Method = "browser+mtop"
			if br.CookieRotated {
				cookieRotated = true
			}
			currentCookie = reloadCookieFromDB(currentCookie)
		}
	}

	// Stage (a): Passport hasLogin.do renewal (when browser refresh did not already run)
	if !browserRefreshed {
		if passportCookies, rotated := tryPassportHasLoginRefresh(ctx, httpClient, currentCookie); len(passportCookies) > 0 {
			merged := MergeCookieString(currentCookie, passportCookies)
			if merged != currentCookie {
				currentCookie = merged
				cookieRotated = true
			} else if rotated {
				cookieRotated = true
			}
		}
	}

	// Stage (b): MTOP IM login token call with persistent device_id
	myID := firstNonEmpty(strings.TrimSpace(acctID), ExtractAccountID(currentCookie))
	deviceID := EnsureAccountDeviceID(ctx, store, accountDBID, myID)

	callOpts := cloneMTOPOptions(opts, func(cbCtx context.Context, nc string) error {
		if strings.TrimSpace(nc) != "" && nc != currentCookie {
			currentCookie = nc
			cookieRotated = true
		}
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(cbCtx, nc)
		}
		return nil
	})
	callOpts.Version = "1.0"

	mtopRes := MTOPCall(ctx, currentCookie, IMTokenAPI, map[string]any{
		"appKey":   IMAppKey,
		"deviceId": deviceID,
	}, callOpts)

	if strings.TrimSpace(mtopRes.Cookie) != "" && mtopRes.Cookie != currentCookie {
		currentCookie = mtopRes.Cookie
		cookieRotated = true
	}

	// Self-heal fallback: if Stage (b) hit SessionExpired or RiskBlocked and browser keeper is available,
	// wake headless Chromium to refresh the session and retry MTOP validation once.
	if !mtopRes.Success && browserAvail && !browserRefreshed &&
		(mtopRes.SessionExpired || mtopRes.RiskBlocked || mtopRes.RGV587 || mtopRes.RiskControl) {
		if br := bk.RefreshAccount(ctx, store, accountDBID); br != nil && br.Success {
			browserRefreshed = true
			result.Method = "browser+mtop"
			if br.CookieRotated {
				cookieRotated = true
			}
			currentCookie = reloadCookieFromDB(currentCookie)
			mtopRes = MTOPCall(ctx, currentCookie, IMTokenAPI, map[string]any{
				"appKey":   IMAppKey,
				"deviceId": deviceID,
			}, callOpts)
			if strings.TrimSpace(mtopRes.Cookie) != "" && mtopRes.Cookie != currentCookie {
				currentCookie = mtopRes.Cookie
				cookieRotated = true
			}
		}
	}

	if currentCookie != initialCookie {
		cookieRotated = true
	}

	// Stage (c): On success, let RiskGuard observe any prior expired/risk_control state
	// BEFORE persisting rotated cookies (which flips cookie_status to 'valid').
	if mtopRes.Success && guard != nil {
		guard.InspectMTOPResult(ctx, store, accountDBID, mtopRes)
	}

	// Persist merged cookies & update accounts keepalive columns
	if cookieRotated {
		if err := UpdateAccountCookiesByDBID(ctx, store, accountDBID, currentCookie); err != nil {
			slog.Error("persist rotated keepalive cookies failed", "account_id", accountDBID, "err", err)
		}
	}

	checkedAt := db.FormatUTCTime(db.NowUTC())
	result.CheckedAt = checkedAt
	result.CookieRotated = cookieRotated

	if mtopRes.Success {
		result.Success = true
		if cookieRotated {
			result.Message = "会话保活成功（Cookie 已刷新）"
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE accounts
				SET last_keepalive_at = ?, keepalive_status = 'ok', keepalive_error = '', last_error = '',
				    session_refreshed_at = ?, cookie_status = 'valid', updated_at = ?
				WHERE id = ?
			`, checkedAt, checkedAt, checkedAt, accountDBID); uErr != nil {
				slog.Error("update keepalive ok rotated status failed", "account_id", accountDBID, "err", uErr)
			}
		} else {
			result.Message = "会话保活成功"
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE accounts
				SET last_keepalive_at = ?, keepalive_status = 'ok', keepalive_error = '', last_error = '',
				    cookie_status = 'valid', updated_at = ?
				WHERE id = ?
			`, checkedAt, checkedAt, accountDBID); uErr != nil {
				slog.Error("update keepalive ok status failed", "account_id", accountDBID, "err", uErr)
			}
		}
		return result
	}

	result.Success = false
	result.SessionExpired = mtopRes.SessionExpired
	result.RiskBlocked = mtopRes.RiskBlocked || mtopRes.RGV587 || mtopRes.RiskControl
	result.Message = firstNonEmpty(mtopRes.Error, "保活校验失败")

	if cookieRotated {
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET last_keepalive_at = ?, keepalive_status = 'failed', keepalive_error = ?,
			    session_refreshed_at = ?, updated_at = ?
			WHERE id = ?
		`, checkedAt, truncateRunes(result.Message, 1000), checkedAt, checkedAt, accountDBID); uErr != nil {
			slog.Error("update keepalive failed rotated status failed", "account_id", accountDBID, "err", uErr)
		}
	} else {
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET last_keepalive_at = ?, keepalive_status = 'failed', keepalive_error = ?,
			    updated_at = ?
			WHERE id = ?
		`, checkedAt, truncateRunes(result.Message, 1000), checkedAt, accountDBID); uErr != nil {
			slog.Error("update keepalive failed status failed", "account_id", accountDBID, "err", uErr)
		}
	}

	if (result.SessionExpired || result.RiskBlocked) && guard != nil {
		guard.InspectMTOPResult(ctx, store, accountDBID, mtopRes)
	}
	return result
}
