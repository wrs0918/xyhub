package xianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// sharedMTOPTransport is a high-concurrency pooled HTTP/1.1 + HTTP/2 transport reused across
// all Xianyu MTOP, Passport, QR login, and helper requests so TCP/TLS connections stay warm.
var sharedMTOPTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          128,
	MaxIdleConnsPerHost:   32,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

var (
	defaultMTOPHTTPClient    = &http.Client{Transport: sharedMTOPTransport, Timeout: 30 * time.Second}
	default20sPooledClient   = &http.Client{Transport: sharedMTOPTransport, Timeout: 20 * time.Second}
	default15sPooledClient   = &http.Client{Transport: sharedMTOPTransport, Timeout: 15 * time.Second}
)

// SharedHTTPTransport returns the package-wide pooled *http.Transport for Xianyu HTTP calls.
func SharedHTTPTransport() *http.Transport {
	return sharedMTOPTransport
}

func newPooledHTTPClient(timeout time.Duration) *http.Client {
	switch timeout {
	case 30 * time.Second:
		return defaultMTOPHTTPClient
	case 20 * time.Second:
		return default20sPooledClient
	case 15 * time.Second:
		return default15sPooledClient
	default:
		return &http.Client{Transport: sharedMTOPTransport, Timeout: timeout}
	}
}

func drainAndCloseBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64*1024))
	_ = body.Close()
}

// MTOP response classification markers.
var (
	TokenExpiredMarkers = []string{
		"FAIL_SYS_TOKEN_EXOIRED",
		"FAIL_SYS_TOKEN_EXPIRED",
		"FAIL_SYS_TOKEN_EMPTY",
		"TOKEN_EMPTY",
		"令牌过期",
		"令牌为空",
	}

	ValidateMarkers = []string{
		"FAIL_SYS_USER_VALIDATE",
		"RGV587",
		"FAIL_SYS_ILLEGAL_ACCESS",
		"FAIL_BIZ_WUA_IS_MACHINE",
		"WUA_IS_MACHINE",
		"哎哟喂",
		"挤爆",
		"punish",
		"captcha",
		"validate",
	}

	RGV587Markers = []string{
		"RGV587",
		"FAIL_SYS_USER_VALIDATE",
		"FAIL_BIZ_WUA_IS_MACHINE",
		"WUA_IS_MACHINE",
		"punish",
		"captcha",
		"哎哟喂",
		"挤爆",
	}
)

// MTOPBaseURL is the default Goofish MTOP gateway prefix.
const MTOPBaseURL = "https://h5api.m.goofish.com/h5"

// MTOPOptions configures a single MTOP request.
type MTOPOptions struct {
	Version        string
	AppKey         string
	Origin         string
	Referer        string
	Method         string // POST (default) or GET
	FormField      string // default "data"
	ExtraParams    map[string]string
	ExtraHeaders   map[string]string
	OnCookieUpdate func(ctx context.Context, newCookie string) error
	HTTPClient     *http.Client
	BaseURL        string // override for unit tests
	MaxAttempts    int    // default 3
	RiskGuard      *RiskGuard
	AccountDBID    int64
	IsWrite        bool
}

// MTOPResult represents the unified result of an MTOP API call.
type MTOPResult struct {
	Success              bool           `json:"success"`
	Data                 map[string]any `json:"data"`
	Ret                  []string       `json:"ret"`
	Cookie               string         `json:"-"`
	CookieUpdated        bool           `json:"cookie_updated"`
	Error                string         `json:"error"`
	Status               string         `json:"status"` // ok | session_expired | risk_blocked | error | network_error
	SessionExpired       bool           `json:"session_expired"`
	RiskBlocked          bool           `json:"risk_blocked"`
	RiskControl          bool           `json:"risk_control"`
	RGV587               bool           `json:"rgv587"`
	AccountInvalid       bool           `json:"account_invalid"`
	PunishURL            string         `json:"punish_url"`
	RequestStatusUnknown bool           `json:"_request_status_unknown"`
}

// InnerData returns res["data"] as map[string]any if present.
func (r *MTOPResult) InnerData() map[string]any {
	if r == nil || r.Data == nil {
		return nil
	}
	if m, ok := r.Data["data"].(map[string]any); ok {
		return m
	}
	return nil
}

// ExtractPunishURL extracts a punish/verification challenge URL if returned by MTOP.
func ExtractPunishURL(resJSON map[string]any) string {
	if resJSON == nil {
		return ""
	}
	dataNode, ok := resJSON["data"].(map[string]any)
	if !ok || dataNode == nil {
		return ""
	}
	return strings.TrimSpace(asString(dataNode["url"]))
}

// MTOPCall executes a signed Xianyu MTOP API request with automatic _m_h5_tk
// bootstrap/refresh, retry on token expiry, cookie persistence callback, and risk detection.
func MTOPCall(ctx context.Context, cookie, api string, data map[string]any, opts *MTOPOptions) *MTOPResult {
	if opts == nil {
		opts = &MTOPOptions{}
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "1.0"
	}
	appKey := strings.TrimSpace(opts.AppKey)
	if appKey == "" {
		appKey = DefaultAppKey
	}
	origin := strings.TrimSpace(opts.Origin)
	if origin == "" {
		origin = "https://www.goofish.com"
	}
	referer := strings.TrimSpace(opts.Referer)
	if referer == "" {
		referer = "https://www.goofish.com/"
	}
	method := strings.ToUpper(strings.TrimSpace(opts.Method))
	if method == "" {
		method = http.MethodPost
	}
	formField := strings.TrimSpace(opts.FormField)
	if formField == "" {
		formField = "data"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = MTOPBaseURL
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	isCustomClient := opts.HTTPClient != nil || opts.BaseURL != ""
	client := opts.HTTPClient
	if client == nil && opts.AccountDBID > 0 {
		proxyCli, pErr := ResolveAccountHTTPClient(ctx, getGlobalProxyStore(), opts.AccountDBID, nil)
		if pErr != nil {
			return &MTOPResult{
				Success: false,
				Cookie:  strings.TrimSpace(cookie),
				Error:   pErr.Error(),
				Status:  "network_error",
			}
		}
		if proxyCli != nil {
			client = proxyCli
			isCustomClient = true
		}
	}
	if client == nil {
		client = defaultMTOPHTTPClient
	}

	payload := data
	if payload == nil {
		payload = map[string]any{}
	}

	initialCookie := strings.TrimSpace(cookie)
	currentCookie := initialCookie
	if currentCookie == "" {
		return &MTOPResult{
			Success:        false,
			Ret:            []string{"SESSION_EXPIRED::Cookie为空"},
			Error:          "Cookie为空",
			Status:         "session_expired",
			SessionExpired: true,
			AccountInvalid: true,
		}
	}

	if opts.RiskGuard != nil && opts.AccountDBID > 0 {
		if rlErr := opts.RiskGuard.EnforceMTOP(ctx, opts.AccountDBID, opts.IsWrite); rlErr != nil {
			var rcErr *RiskControlError
			isRisk := errors.As(rlErr, &rcErr)
			status := "error"
			if isRisk {
				status = "risk_blocked"
			}
			return &MTOPResult{
				Success:     false,
				Cookie:      currentCookie,
				Error:       rlErr.Error(),
				Status:      status,
				RiskBlocked: isRisk,
				RiskControl: isRisk,
			}
		}
	}

	endpoint := fmt.Sprintf("%s/%s/%s/", baseURL, api, version)
	lastError := ""

	for attempt := 0; attempt < maxAttempts; attempt++ {
		cookies, err := ParseCookie(currentCookie)
		if err != nil {
			return &MTOPResult{
				Success:        false,
				Cookie:         currentCookie,
				Error:          fmt.Sprintf("Cookie解析失败: %v", err),
				Status:         "session_expired",
				SessionExpired: true,
				AccountInvalid: true,
			}
		}

		rawH5Tk := cookies["_m_h5_tk"]
		token := ""
		if rawH5Tk != "" {
			if idx := strings.IndexByte(rawH5Tk, '_'); idx >= 0 {
				token = rawH5Tk[:idx]
			} else {
				token = rawH5Tk
			}
		}

		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		rawDataBytes, err := marshalCompactJSON(payload)
		if err != nil {
			return &MTOPResult{
				Success: false,
				Cookie:  currentCookie,
				Error:   fmt.Sprintf("JSON序列化失败: %v", err),
				Status:  "error",
			}
		}
		rawData := string(rawDataBytes)
		sign := GenerateSign(ts, token, rawData, appKey)

		q := url.Values{}
		q.Set("jsv", "2.7.2")
		q.Set("appKey", appKey)
		q.Set("t", ts)
		q.Set("sign", sign)
		q.Set("v", version)
		q.Set("type", "originaljson")
		q.Set("accountSite", "xianyu")
		q.Set("dataType", "json")
		q.Set("timeout", "20000")
		q.Set("api", api)
		q.Set("sessionOption", "AutoLoginOnly")
		q.Set("spm_cnt", "a21ybx.item.0.0")
		for k, v := range opts.ExtraParams {
			q.Set(k, v)
		}

		var req *http.Request
		switch method {
		case http.MethodGet:
			q.Set(formField, rawData)
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
		case http.MethodPost:
			form := url.Values{}
			form.Set(formField, rawData)
			req, err = http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"?"+q.Encode(), strings.NewReader(form.Encode()))
		default:
			return &MTOPResult{
				Success:       false,
				Cookie:        currentCookie,
				CookieUpdated: currentCookie != initialCookie,
				Error:         fmt.Sprintf("不支持的 mtop 请求方法: %s", method),
				Status:        "error",
			}
		}
		if err != nil {
			lastError = fmt.Sprintf("请求构造失败: %v", err)
			continue
		}

		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", referer)
		req.Header.Set("User-Agent", DefaultUserAgent)
		req.Header.Set("Cookie", currentCookie)
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for k, v := range opts.ExtraHeaders {
			req.Header.Set(k, v)
		}

		resp, err := client.Do(req)
		if err != nil {
			lastError = fmt.Sprintf("请求异常: %v", err)
			if !isCustomClient && attempt+1 < maxAttempts {
				sleepWithCtx(ctx, 300*time.Millisecond)
			}
			continue
		}

		setCookies := ExtractCookiesFromResponse(resp)
		bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		drainAndCloseBody(resp.Body)
		if readErr != nil {
			lastError = fmt.Sprintf("读取响应失败: %v", readErr)
			if !isCustomClient && attempt+1 < maxAttempts {
				sleepWithCtx(ctx, 300*time.Millisecond)
			}
			continue
		}

		var resJSON map[string]any
		if err := UnmarshalJSONPreserveInts(bodyBytes, &resJSON); err != nil {
			lastError = fmt.Sprintf("响应JSON解析失败: %v", err)
			if !isCustomClient && attempt+1 < maxAttempts {
				sleepWithCtx(ctx, 300*time.Millisecond)
			}
			continue
		}

		if len(setCookies) > 0 {
			currentCookie = MergeCookieString(currentCookie, setCookies)
		}

		retList := extractRetList(resJSON)
		retMsg := ""
		if len(retList) > 0 {
			retMsg = retList[0]
		}

		if strings.Contains(retMsg, "SUCCESS::") || retMsg == "SUCCESS" {
			cookieUpdated := currentCookie != initialCookie
			if cookieUpdated && opts.OnCookieUpdate != nil {
				if err := opts.OnCookieUpdate(ctx, currentCookie); err != nil {
					slog.Error("mtop cookie update callback failed", "api", api, "err", err)
				}
			}
			return &MTOPResult{
				Success:       true,
				Data:          resJSON,
				Ret:           retList,
				Cookie:        currentCookie,
				CookieUpdated: cookieUpdated,
				Status:        "ok",
			}
		}

		if containsAny(retMsg, TokenExpiredMarkers) {
			if len(setCookies) == 0 && !isCustomClient {
				if boot := bootstrapH5Token(ctx, client, baseURL, currentCookie, appKey, origin, referer); len(boot) > 0 {
					currentCookie = MergeCookieString(currentCookie, boot)
				}
			}
			lastError = retMsg
			if lastError == "" {
				lastError = "令牌过期"
			}
			if !isCustomClient && attempt+1 < maxAttempts {
				sleepWithCtx(ctx, 150*time.Millisecond)
			}
			continue
		}

		sessionExpired := IsSessionExpiredError(retList)
		if sessionExpired && attempt == 0 && !isCustomClient {
			if refreshed, _ := tryPassportHasLoginRefresh(ctx, client, currentCookie); len(refreshed) > 0 {
				newCookie2 := strings.TrimSpace(refreshed["cookie2"])
				newTbToken := strings.TrimSpace(refreshed["_tb_token_"])
				if (newCookie2 != "" && newCookie2 != cookies["cookie2"]) ||
					(newTbToken != "" && newTbToken != cookies["_tb_token_"]) {
					currentCookie = MergeCookieString(currentCookie, refreshed)
					lastError = retMsg
					if attempt+1 < maxAttempts {
						sleepWithCtx(ctx, 150*time.Millisecond)
					}
					continue
				}
			}
		}

		cookieUpdated := currentCookie != initialCookie
		if cookieUpdated && opts.OnCookieUpdate != nil {
			if err := opts.OnCookieUpdate(ctx, currentCookie); err != nil {
				slog.Error("mtop cookie update callback failed", "api", api, "err", err)
			}
		}

		rgv587 := containsAny(retMsg, RGV587Markers)
		riskBlocked := rgv587 || containsAny(retMsg, ValidateMarkers)
		punishURL := ""
		if riskBlocked {
			punishURL = ExtractPunishURL(resJSON)
		}
		if punishURL != "" {
			riskBlocked = true
			rgv587 = true
		}

		status := "error"
		if sessionExpired {
			status = "session_expired"
		} else if riskBlocked {
			status = "risk_blocked"
		}
		errMsg := retMsg
		if errMsg == "" {
			errMsg = "闲鱼接口调用失败"
		}

		return &MTOPResult{
			Success:        false,
			Data:           resJSON,
			Ret:            retList,
			Cookie:         currentCookie,
			CookieUpdated:  cookieUpdated,
			Error:          errMsg,
			Status:         status,
			SessionExpired: sessionExpired,
			RiskBlocked:    riskBlocked,
			RiskControl:    riskBlocked,
			RGV587:         rgv587,
			AccountInvalid: sessionExpired || riskBlocked,
			PunishURL:      punishURL,
		}
	}

	cookieUpdated := currentCookie != initialCookie
	if cookieUpdated && opts.OnCookieUpdate != nil {
		if err := opts.OnCookieUpdate(ctx, currentCookie); err != nil {
			slog.Error("mtop cookie update callback failed", "api", api, "err", err)
		}
	}

	isTokenLoop := containsAny(lastError, TokenExpiredMarkers)
	status := "network_error"
	if isTokenLoop {
		status = "session_expired"
	}
	errMsg := lastError
	if errMsg == "" {
		errMsg = "闲鱼令牌刷新或网络重试失败"
	}
	var ret []string
	if lastError != "" {
		ret = []string{lastError}
	}
	return &MTOPResult{
		Success:              false,
		Ret:                  ret,
		Cookie:               currentCookie,
		CookieUpdated:        cookieUpdated,
		Error:                errMsg,
		Status:               status,
		SessionExpired:       isTokenLoop,
		AccountInvalid:       isTokenLoop,
		RequestStatusUnknown: lastError != "" && !isTokenLoop,
	}
}

func bootstrapH5Token(ctx context.Context, client *http.Client, baseURL, cookieStr, appKey, origin, referer string) map[string]string {
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	raw := "{}"
	q := url.Values{}
	q.Set("jsv", "2.7.2")
	q.Set("appKey", appKey)
	q.Set("t", ts)
	q.Set("sign", GenerateSign(ts, "", raw, appKey))
	q.Set("v", "1.0")
	q.Set("type", "originaljson")
	q.Set("accountSite", "xianyu")
	q.Set("dataType", "json")
	q.Set("api", "mtop.taobao.idlemessage.pc.login.token")
	q.Set("sessionOption", "AutoLoginOnly")

	form := url.Values{}
	form.Set("data", raw)
	endpoint := baseURL + "/mtop.taobao.idlemessage.pc.login.token/1.0/?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", cookieStr)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", referer)
	req.Header.Set("User-Agent", DefaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer drainAndCloseBody(resp.Body)
	return ExtractCookiesFromResponse(resp)
}

func extractRetList(resJSON map[string]any) []string {
	if resJSON == nil {
		return nil
	}
	raw, ok := resJSON["ret"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		out = append(out, asString(item))
	}
	return out
}

func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func marshalCompactJSON(v any) ([]byte, error) {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSuffix(buf.String(), "\n")), nil
}

func sleepWithCtx(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// UnmarshalJSONPreserveInts decodes JSON using json.Number so 64-bit integers
// (e.g. 19-digit Xianyu order IDs) never lose precision via float64.
func UnmarshalJSONPreserveInts(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(dst)
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case json.Number:
		return x.String()
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint32:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(x)
	}
}

func asInt(v any) int {
	switch x := v.(type) {
	case json.Number:
		if n, err := strconv.ParseInt(strings.TrimSpace(x.String()), 10, 64); err == nil {
			return int(n)
		}
		if f, err := x.Float64(); err == nil {
			return int(f)
		}
		return 0
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case uint32:
		return int(x)
	case uint64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}

func asInt64(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := strconv.ParseInt(strings.TrimSpace(x.String()), 10, 64); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
		return 0
	case int64:
		return x
	case int32:
		return int64(x)
	case int:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		return int64(x)
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}

func asFloat64(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case float64:
		return x
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case uint32:
		return float64(x)
	case uint64:
		return float64(x)
	case string:
		s := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(x), "¥"), "￥"))
		f, _ := strconv.ParseFloat(s, 64)
		return f
	default:
		return 0
	}
}

func asBool(v any) bool {
	switch x := v.(type) {
	case json.Number:
		s := strings.TrimSpace(x.String())
		return s != "" && s != "0" && s != "0.0"
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1" || s == "yes"
	case int:
		return x != 0
	case int32:
		return x != 0
	case int64:
		return x != 0
	case uint32:
		return x != 0
	case uint64:
		return x != 0
	case float64:
		return x != 0
	default:
		return false
	}
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}
