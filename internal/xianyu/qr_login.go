package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	qrGenerateURL   = "https://passport.goofish.com/newlogin/qrcode/generate.do"
	qrQueryURL      = "https://passport.goofish.com/newlogin/qrcode/query.do"
	passportOrigin  = "https://passport.goofish.com"
	passportReferer = "https://passport.goofish.com/mini_login.htm?lang=zh_cn&appName=xianyu&appEntrance=web&styleType=vertical&bizParams=&notLoadSsoView=false&notKeepLogin=false&isMobile=false&qrCodeFirst=true&stitched=true"
	qrDefaultExpire = 180
)

// QRLoginState holds the persisted session state between generate.do and query.do calls.
type QRLoginState struct {
	SessionID string  `json:"session_id"`
	T         string  `json:"t"`
	CK        string  `json:"ck"`
	QRURL     string  `json:"qr_url"`
	QRContent string  `json:"qr_content"`
	Cookies   string  `json:"cookies"`
	CreatedAt float64 `json:"created_at"`
	ExpiresIn int     `json:"expires_in"`
}

// QRStartResult is returned by StartQRLogin.
type QRStartResult struct {
	SessionID string       `json:"session_id"`
	QRURL     string       `json:"qr_url"`
	QRContent string       `json:"qr_content"`
	State     QRLoginState `json:"state"`
	ExpiresIn int          `json:"expires_in"`
}

// QRPollResult is returned by PollQRLogin.
type QRPollResult struct {
	Status    string        `json:"status"` // waiting | scanned | confirmed | expired | error
	Cookie    string        `json:"cookie,omitempty"`
	AccountID string        `json:"account_id,omitempty"`
	Nickname  string        `json:"nickname,omitempty"`
	State     *QRLoginState `json:"state,omitempty"`
	Message   string        `json:"message"`
}

// QROptions allows overriding HTTP client or endpoints for testing.
type QROptions struct {
	HTTPClient  *http.Client
	GenerateURL string
	QueryURL    string
}

// StartQRLogin initiates a pure-HTTP Goofish passport QR login session.
func StartQRLogin(ctx context.Context, opts *QROptions) (*QRStartResult, error) {
	if opts == nil {
		opts = &QROptions{}
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	genURL := opts.GenerateURL
	if genURL == "" {
		genURL = qrGenerateURL
	}

	q := url.Values{}
	q.Set("appName", "xianyu")
	q.Set("fromSite", "77")
	q.Set("appEntrance", "web")
	q.Set("isMobile", "false")
	q.Set("lang", "zh_cn")
	q.Set("returnUrl", "")
	q.Set("fromStable", "true")
	q.Set("bizParams", "")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, genURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("获取闲鱼登录二维码失败：%w", err)
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", passportOrigin)
	req.Header.Set("Referer", passportReferer)
	req.Header.Set("User-Agent", DefaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("获取闲鱼登录二维码失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("获取闲鱼登录二维码失败：HTTP %d", resp.StatusCode)
	}

	setCookies := ExtractCookiesFromResponse(resp)
	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("获取闲鱼登录二维码失败：%w", err)
	}
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return nil, fmt.Errorf("获取闲鱼登录二维码失败：%w", err)
	}

	content := asMap(body["content"])
	data := asMap(content["data"])
	tVal := strings.TrimSpace(asString(data["t"]))
	ckVal := strings.TrimSpace(asString(data["ck"]))
	if data == nil || tVal == "" || ckVal == "" {
		errMsg := ""
		if data != nil {
			errMsg = strings.TrimSpace(asString(data["titleMsg"]))
		}
		if errMsg == "" && content != nil {
			errMsg = strings.TrimSpace(asString(content["message"]))
		}
		if errMsg == "" {
			errMsg = "响应缺少 t/ck 参数"
		}
		return nil, fmt.Errorf("获取闲鱼登录二维码失败：%s", errMsg)
	}

	qrContent := strings.TrimSpace(asString(data["codeContent"]))
	if qrContent == "" {
		qrContent = strings.TrimSpace(asString(data["url"]))
	}
	qrURL := normalizeQRURL(asString(data["url"]), asString(data["qrUrl"]), qrContent)
	initialCookie := MergeCookieString("", setCookies)
	sessionID := strings.ReplaceAll(uuid.New().String(), "-", "")
	expiresIn := asInt(data["expireSeconds"])
	if expiresIn <= 0 {
		expiresIn = qrDefaultExpire
	}

	state := QRLoginState{
		SessionID: sessionID,
		T:         tVal,
		CK:        ckVal,
		QRURL:     qrURL,
		QRContent: qrContent,
		Cookies:   initialCookie,
		CreatedAt: float64(time.Now().Unix()),
		ExpiresIn: expiresIn,
	}
	return &QRStartResult{
		SessionID: sessionID,
		QRURL:     qrURL,
		QRContent: qrContent,
		State:     state,
		ExpiresIn: expiresIn,
	}, nil
}

// PollQRLogin polls the Goofish passport QR login status.
func PollQRLogin(ctx context.Context, state *QRLoginState, opts *QROptions) *QRPollResult {
	if state == nil || strings.TrimSpace(state.T) == "" || strings.TrimSpace(state.CK) == "" {
		return &QRPollResult{
			Status:  "error",
			Message: "二维码会话状态无效，请重新生成二维码",
		}
	}
	expiresIn := float64(state.ExpiresIn)
	if expiresIn <= 0 {
		expiresIn = qrDefaultExpire
	}
	if state.CreatedAt > 0 && (float64(time.Now().Unix())-state.CreatedAt) > (expiresIn+60) {
		return &QRPollResult{
			Status:  "expired",
			Message: "二维码已过期，请重新生成",
		}
	}

	if opts == nil {
		opts = &QROptions{}
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	queryURL := opts.QueryURL
	if queryURL == "" {
		queryURL = qrQueryURL
	}

	currentCookie := state.Cookies
	form := url.Values{}
	form.Set("t", state.T)
	form.Set("ck", state.CK)
	form.Set("appName", "xianyu")
	form.Set("fromSite", "77")
	form.Set("appEntrance", "web")
	form.Set("isMobile", "false")
	form.Set("lang", "zh_cn")
	form.Set("returnUrl", "")
	form.Set("fromStable", "true")
	form.Set("bizParams", "")
	form.Set("navPlatform", "MacIntel")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, queryURL+"?appName=xianyu&fromSite=77", strings.NewReader(form.Encode()))
	if err != nil {
		return &QRPollResult{Status: "error", Message: fmt.Sprintf("轮询请求失败：%v", err)}
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", passportOrigin)
	req.Header.Set("Referer", passportReferer)
	req.Header.Set("User-Agent", DefaultUserAgent)
	if currentCookie != "" {
		req.Header.Set("Cookie", currentCookie)
	}

	resp, err := client.Do(req)
	if err != nil {
		return &QRPollResult{Status: "error", Message: fmt.Sprintf("轮询请求失败：%v", err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return &QRPollResult{Status: "error", Message: fmt.Sprintf("轮询请求失败：HTTP %d", resp.StatusCode)}
	}
	currentCookie = MergeCookieString(currentCookie, ExtractCookiesFromResponse(resp))

	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return &QRPollResult{Status: "error", Message: fmt.Sprintf("轮询请求失败：%v", err)}
	}
	var body map[string]any
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return &QRPollResult{Status: "error", Message: fmt.Sprintf("轮询请求失败：%v", err)}
	}

	content := asMap(body["content"])
	data := asMap(content["data"])
	if data == nil {
		return &QRPollResult{Status: "error", Message: "二维码轮询返回结构异常"}
	}

	if rawCookies := asSlice(data["cookies"]); len(rawCookies) > 0 {
		inlineUpdates := make(map[string]string)
		for _, item := range rawCookies {
			part := strings.TrimSpace(asString(item))
			if idx := strings.IndexByte(part, ';'); idx >= 0 {
				part = strings.TrimSpace(part[:idx])
			}
			if idx := strings.IndexByte(part, '='); idx > 0 {
				k := strings.TrimSpace(part[:idx])
				v := strings.TrimSpace(part[idx+1:])
				if k != "" {
					inlineUpdates[k] = v
				}
			}
		}
		if len(inlineUpdates) > 0 {
			currentCookie = MergeCookieString(currentCookie, inlineUpdates)
		}
	}

	stateCopy := *state
	stateCopy.Cookies = currentCookie
	qrStatus := strings.ToUpper(strings.TrimSpace(asString(data["qrCodeStatus"])))

	switch qrStatus {
	case "NEW":
		return &QRPollResult{
			Status:  "waiting",
			State:   &stateCopy,
			Message: "等待使用手机闲鱼扫码",
		}
	case "SCANED", "SCANNED":
		return &QRPollResult{
			Status:   "scanned",
			Nickname: extractQRNickname(data, currentCookie),
			State:    &stateCopy,
			Message:  "已扫码，请在手机端点击确认登录",
		}
	case "EXPIRED", "CANCELED", "CANCELLED":
		return &QRPollResult{
			Status:  "expired",
			State:   &stateCopy,
			Message: "二维码已过期或已取消，请重新获取",
		}
	case "CONFIRMED":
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
			if strings.HasPrefix(ssoURL, "//") {
				ssoURL = "https:" + ssoURL
			}
			if !strings.HasPrefix(ssoURL, "http://") && !strings.HasPrefix(ssoURL, "https://") {
				continue
			}
			ssoReq, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, ssoURL, nil)
			if reqErr != nil {
				continue
			}
			ssoReq.Header.Set("User-Agent", DefaultUserAgent)
			ssoReq.Header.Set("Referer", "https://www.goofish.com/")
			if currentCookie != "" {
				ssoReq.Header.Set("Cookie", currentCookie)
			}
			if ssoResp, doErr := client.Do(ssoReq); doErr == nil {
				currentCookie = MergeCookieString(currentCookie, ExtractCookiesFromResponse(ssoResp))
				_, _ = io.Copy(io.Discard, ssoResp.Body)
				_ = ssoResp.Body.Close()
			}
		}

		accountID := ExtractAccountID(currentCookie)
		if accountID == "" {
			fallbackUID := strings.TrimSpace(asString(data["userId"]))
			if fallbackUID == "" {
				fallbackUID = strings.TrimSpace(asString(data["havanaId"]))
			}
			if fallbackUID != "" {
				accountID = fallbackUID
				currentCookie = MergeCookieString(currentCookie, map[string]string{"unb": fallbackUID})
			}
		}
		stateCopy.Cookies = currentCookie
		nickname := extractQRNickname(data, currentCookie)
		if nickname == "" {
			nickname = accountID
		}
		if currentCookie == "" || accountID == "" {
			return &QRPollResult{
				Status:    "error",
				Cookie:    currentCookie,
				AccountID: accountID,
				Nickname:  nickname,
				Message:   "扫码已确认，但未获取到有效登录 Cookie（缺少 unb）",
			}
		}
		return &QRPollResult{
			Status:    "confirmed",
			Cookie:    currentCookie,
			AccountID: accountID,
			Nickname:  nickname,
			State:     &stateCopy,
			Message:   "扫码登录成功",
		}
	default:
		errMsg := strings.TrimSpace(asString(data["titleMsg"]))
		if errMsg == "" && content != nil {
			errMsg = strings.TrimSpace(asString(content["message"]))
		}
		if errMsg == "" {
			if qrStatus == "" {
				qrStatus = "EMPTY"
			}
			errMsg = fmt.Sprintf("未知状态(%s)", qrStatus)
		}
		return &QRPollResult{
			Status:  "error",
			Message: "二维码状态异常：" + errMsg,
		}
	}
}

func normalizeQRURL(rawURL, qrURL, qrContent string) string {
	for _, candidate := range []string{rawURL, qrURL} {
		clean := strings.TrimSpace(candidate)
		if strings.HasPrefix(clean, "//") {
			return "https:" + clean
		}
		if clean != "" {
			return clean
		}
	}
	return qrContent
}

func decodeCookieNick(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if unescaped, err := url.QueryUnescape(s); err == nil {
		s = unescaped
	}
	if strings.Contains(s, `\u`) {
		if unquoted, err := strconv.Unquote(`"` + strings.ReplaceAll(s, `"`, `\"`) + `"`); err == nil {
			s = unquoted
		}
	}
	return strings.TrimSpace(s)
}

func extractQRNickname(data map[string]any, cookieStr string) string {
	for _, key := range []string{"nick", "taobaoNick", "snsNick", "userNick", "loginId"} {
		if val := strings.TrimSpace(asString(data[key])); val != "" {
			return val
		}
	}
	if cookies, err := ParseCookie(cookieStr); err == nil {
		for _, key := range []string{"tracknick", "_nk_", "dnk", "lgc"} {
			if decoded := decodeCookieNick(cookies[key]); decoded != "" {
				return decoded
			}
		}
	}
	return ""
}
