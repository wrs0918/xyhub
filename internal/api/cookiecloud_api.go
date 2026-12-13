package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const cookieCloudAlnumAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func randomHexString(byteLen int) (string, error) {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomAlnumString(length int) (string, error) {
	out := make([]byte, length)
	maxIdx := big.NewInt(int64(len(cookieCloudAlnumAlphabet)))
	for i := 0; i < length; i++ {
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", err
		}
		out[i] = cookieCloudAlnumAlphabet[n.Int64()]
	}
	return string(out), nil
}

func (s *Server) triggerPostCookieCloudSync(res *xianyu.CookieCloudSyncResult, source string) {
	if res == nil {
		return
	}
	if res.AccountDBID > 0 {
		go func(accDBID int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, _, rErr := jobs.RecoverAndFulfillMissedOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, s.FulfillSvc, s.NotifySvc, accDBID); rErr != nil {
				log.Printf("[cookiecloud] recover missed orders account=%d error: %v", accDBID, rErr)
			}
		}(res.AccountDBID)
	}
	s.EmitEvent("account.status", map[string]any{
		"account_id":    res.AccountDBID,
		"account_key":   res.AccountID,
		"nickname":      res.Nickname,
		"cookie_status": "valid",
		"source":        source,
	})
}

func (s *Server) validateCookieCloudPublicAccess(ctx context.Context, r *http.Request, uuidVal string) (savedUUID, savedPassword string, status int, msg string) {
	if s.cookieCloudLimiter != nil && !s.cookieCloudLimiter.Allow(s.clientIP(r)) {
		return "", "", http.StatusTooManyRequests, "请求过于频繁，请稍后再试"
	}
	enabledRaw, _, _ := s.Store.GetSetting(ctx, "cookiecloud_enabled", "")
	if !strings.EqualFold(strings.TrimSpace(enabledRaw), "true") && strings.TrimSpace(enabledRaw) != "1" {
		return "", "", http.StatusForbidden, "CookieCloud 同步未启用"
	}
	savedUUID, _, _ = s.Store.GetSetting(ctx, "cookiecloud_uuid", "")
	savedUUID = strings.TrimSpace(savedUUID)
	if savedUUID == "" || uuidVal == "" || subtle.ConstantTimeCompare([]byte(uuidVal), []byte(savedUUID)) != 1 {
		return "", "", http.StatusForbidden, "CookieCloud UUID 未配置或不匹配"
	}
	savedPassword, _, _ = s.Store.GetSetting(ctx, "cookiecloud_password", "")
	savedPassword = strings.TrimSpace(savedPassword)
	if savedPassword == "" {
		return "", "", http.StatusForbidden, "CookieCloud 未配置加密密码，拒绝访问"
	}
	return savedUUID, savedPassword, http.StatusOK, ""
}

func (s *Server) handlePublicCookieCloudUpdate(w http.ResponseWriter, r *http.Request) {
	var (
		uuidVal       string
		encrypted     string
		hasPlaintext  bool
	)

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusBadRequest, "表单解析失败")
			return
		}
		uuidVal = strings.TrimSpace(r.FormValue("uuid"))
		encrypted = strings.TrimSpace(r.FormValue("encrypted"))
		if strings.TrimSpace(r.FormValue("cookie_data")) != "" {
			hasPlaintext = true
		}
	} else {
		var body struct {
			UUID       string         `json:"uuid"`
			Encrypted  string         `json:"encrypted"`
			CookieData map[string]any `json:"cookie_data"`
		}
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "请求格式错误")
			return
		}
		uuidVal = strings.TrimSpace(body.UUID)
		encrypted = strings.TrimSpace(body.Encrypted)
		if len(body.CookieData) > 0 {
			hasPlaintext = true
		}
	}

	ctx := r.Context()
	savedUUID, savedPassword, status, msg := s.validateCookieCloudPublicAccess(ctx, r, uuidVal)
	if status != http.StatusOK {
		writeError(w, status, msg)
		return
	}
	if encrypted == "" || hasPlaintext {
		writeError(w, http.StatusBadRequest, "仅允许端到端加密的 CookieCloud 推送，拒绝明文 cookie_data")
		return
	}

	res, err := xianyu.ApplyCookieCloudPayload(ctx, s.Store, s.ConnMgr, s.RiskGuard, savedUUID, savedPassword, encrypted, nil, "cookiecloud_push")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.triggerPostCookieCloudSync(res, "cookiecloud_push")
	_ = s.Store.LogAudit(ctx, "cookiecloud_push", "cookiecloud.push", fmt.Sprintf("CookieCloud 推送同步账号 #%d (%s)，合并 %d 条 Cookie", res.AccountDBID, res.Nickname, res.CookiesMerged))

	writeJSON(w, http.StatusOK, map[string]any{
		"action": "done",
	})
}

func (s *Server) handlePublicCookieCloudGet(w http.ResponseWriter, r *http.Request) {
	uuidVal := strings.TrimSpace(chi.URLParam(r, "uuid"))
	ctx := r.Context()

	savedUUID, savedPassword, status, msg := s.validateCookieCloudPublicAccess(ctx, r, uuidVal)
	if status != http.StatusOK {
		writeError(w, status, msg)
		return
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT cookie FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
		ORDER BY id ASC
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	type ccCookieItem struct {
		Name   string `json:"name"`
		Value  string `json:"value"`
		Domain string `json:"domain"`
		Path   string `json:"path"`
	}
	cookieMap := map[string]ccCookieItem{}
	cookieOrder := []string{}
	for rows.Next() {
		var rawCookie string
		if rows.Scan(&rawCookie) != nil {
			continue
		}
		if opened, decErr := s.Store.OpenCookie(rawCookie); decErr == nil {
			rawCookie = opened
		} else {
			continue
		}
		for _, part := range strings.Split(rawCookie, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			eq := strings.IndexByte(part, '=')
			if eq <= 0 {
				continue
			}
			name := strings.TrimSpace(part[:eq])
			val := strings.TrimSpace(part[eq+1:])
			if name == "" {
				continue
			}
			if _, exists := cookieMap[name]; !exists {
				cookieOrder = append(cookieOrder, name)
			}
			cookieMap[name] = ccCookieItem{
				Name:   name,
				Value:  val,
				Domain: ".goofish.com",
				Path:   "/",
			}
		}
	}

	items := make([]ccCookieItem, 0, len(cookieOrder))
	for _, name := range cookieOrder {
		items = append(items, cookieMap[name])
	}

	payload := map[string]any{
		"cookie_data": map[string]any{
			"goofish.com": items,
		},
		"local_storage_data": map[string]any{},
	}
	plainJSON, err := json.Marshal(payload)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	enc, err := xianyu.EncryptCookieCloudPayload(savedUUID, savedPassword, plainJSON)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"encrypted": enc,
	})
}

func (s *Server) handleCookieCloudGenerateCredentials(w http.ResponseWriter, r *http.Request) {
	uuidStr, err := randomHexString(16) // 32 hex chars (128-bit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成 UUID 失败")
		return
	}
	password, err := randomAlnumString(16)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成密码失败")
		return
	}

	ctx := r.Context()
	_ = s.Store.SetSetting(ctx, "cookiecloud_enabled", "true")
	_ = s.Store.SetSetting(ctx, "cookiecloud_uuid", uuidStr)
	_ = s.Store.SetSetting(ctx, "cookiecloud_password", password)
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "cookiecloud.generate_credentials", "生成新的 CookieCloud 本地接收端凭据")

	writeJSON(w, http.StatusOK, map[string]any{
		"uuid":            uuidStr,
		"password":        password,
		"push_server_url": "/api/public/cookiecloud",
	})
}

func (s *Server) handleCookieCloudPull(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL      string `json:"url"`
		UUID     string `json:"uuid"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ctx := r.Context()
	serverURL := strings.TrimRight(strings.TrimSpace(body.URL), "/")
	if serverURL == "" {
		raw, _, _ := s.Store.GetSetting(ctx, "cookiecloud_url", "")
		serverURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	ccUUID := strings.TrimSpace(body.UUID)
	if ccUUID == "" {
		raw, _, _ := s.Store.GetSetting(ctx, "cookiecloud_uuid", "")
		ccUUID = strings.TrimSpace(raw)
	}
	ccPassword := strings.TrimSpace(body.Password)
	if ccPassword == "" {
		raw, _, _ := s.Store.GetSetting(ctx, "cookiecloud_password", "")
		ccPassword = strings.TrimSpace(raw)
	}

	if serverURL == "" || ccUUID == "" || ccPassword == "" {
		writeError(w, http.StatusBadRequest, "请先配置完整的 CookieCloud 服务器地址、UUID 和加密密码")
		return
	}

	res, err := xianyu.PullFromCookieCloudServer(ctx, s.Store, s.ConnMgr, s.RiskGuard, serverURL, ccUUID, ccPassword, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}

	s.triggerPostCookieCloudSync(res, "cookiecloud_pull")
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "cookiecloud.pull", fmt.Sprintf("从远端 CookieCloud 拉取账号 #%d (%s)，合并 %d 条 Cookie", res.AccountDBID, res.Nickname, res.CookiesMerged))

	writeJSON(w, http.StatusOK, res)
}
