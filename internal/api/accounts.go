package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type accountDTO struct {
	ID              int64   `json:"id"`
	AccountID       string  `json:"account_id"`
	Nickname        string  `json:"nickname"`
	SellerType      string  `json:"seller_type"`
	Enabled         bool    `json:"enabled"`
	WSConnected     bool    `json:"ws_connected"`
	AutoReply       bool    `json:"auto_reply"`
	AutoDelivery    bool    `json:"auto_delivery"`
	AutoPolish      bool    `json:"auto_polish"`
	AutoRate        bool    `json:"auto_rate"`
	AutoRelist      bool    `json:"auto_relist"`
	AutoFreeship    bool    `json:"auto_freeship"`
	AutoFlower      bool    `json:"auto_flower"`
	HasProxy        bool    `json:"has_proxy"`
	ProxyURLMasked  string  `json:"proxy_url_masked,omitempty"`
	CookieStatus    string  `json:"cookie_status"`
	LastSeenAt      *string `json:"last_seen_at"`
	LastError       *string `json:"last_error"`
	LastKeepaliveAt *string `json:"last_keepalive_at"`
	KeepaliveStatus string  `json:"keepalive_status"`
	KeepaliveError  *string `json:"keepalive_error"`
}

func (s *Server) queryAccountDTO(ctx context.Context, id int64) (*accountDTO, error) {
	_ = db.EnsureP3Migrations(ctx, s.Store.DB)
	var (
		a             accountDTO
		rawProxy      string
		lastSeen      sql.NullString
		lastErr       sql.NullString
		lastKeepalive sql.NullString
		keepaliveErr  sql.NullString
	)
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, account_id, nickname, seller_type, enabled, ws_connected,
		       auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
		       COALESCE(auto_freeship, 0), COALESCE(auto_flower, 0), COALESCE(proxy_url, ''),
		       cookie_status, last_seen_at, last_error,
		       last_keepalive_at, COALESCE(keepalive_status, 'unknown'), COALESCE(keepalive_error, '')
		FROM accounts WHERE id = ?
	`, id).Scan(
		&a.ID, &a.AccountID, &a.Nickname, &a.SellerType, &a.Enabled, &a.WSConnected,
		&a.AutoReply, &a.AutoDelivery, &a.AutoPolish, &a.AutoRate, &a.AutoRelist,
		&a.AutoFreeship, &a.AutoFlower, &rawProxy,
		&a.CookieStatus, &lastSeen, &lastErr,
		&lastKeepalive, &a.KeepaliveStatus, &keepaliveErr,
	)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(rawProxy) != "" {
		a.HasProxy = true
		if plain, pErr := s.Store.OpenSecret(rawProxy); pErr == nil {
			a.ProxyURLMasked = xianyu.MaskProxyURL(plain)
		} else {
			a.ProxyURLMasked = "***"
		}
	}
	if a.CookieStatus == "expired" {
		a.WSConnected = false
	} else if s.ConnMgr != nil {
		a.WSConnected = s.ConnMgr.IsConnected(a.ID)
	}
	if lastSeen.Valid && lastSeen.String != "" {
		v := lastSeen.String
		a.LastSeenAt = &v
	}
	if lastErr.Valid && lastErr.String != "" {
		v := lastErr.String
		a.LastError = &v
	}
	if lastKeepalive.Valid && lastKeepalive.String != "" {
		v := lastKeepalive.String
		a.LastKeepaliveAt = &v
	}
	if keepaliveErr.Valid && keepaliveErr.String != "" {
		v := keepaliveErr.String
		a.KeepaliveError = &v
	}
	return &a, nil
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	_ = db.EnsureP3Migrations(r.Context(), s.Store.DB)
	rows, err := s.Store.Reader().QueryContext(r.Context(), `
		SELECT id, account_id, nickname, seller_type, enabled, ws_connected,
		       auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
		       COALESCE(auto_freeship, 0), COALESCE(auto_flower, 0), COALESCE(proxy_url, ''),
		       cookie_status, last_seen_at, last_error,
		       last_keepalive_at, COALESCE(keepalive_status, 'unknown'), COALESCE(keepalive_error, '')
		FROM accounts
		WHERE seller_type != 'channel'
		ORDER BY id ASC
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	out := []accountDTO{}
	for rows.Next() {
		var (
			a             accountDTO
			rawProxy      string
			lastSeen      sql.NullString
			lastErr       sql.NullString
			lastKeepalive sql.NullString
			keepaliveErr  sql.NullString
		)
		if err := rows.Scan(
			&a.ID, &a.AccountID, &a.Nickname, &a.SellerType, &a.Enabled, &a.WSConnected,
			&a.AutoReply, &a.AutoDelivery, &a.AutoPolish, &a.AutoRate, &a.AutoRelist,
			&a.AutoFreeship, &a.AutoFlower, &rawProxy,
			&a.CookieStatus, &lastSeen, &lastErr,
			&lastKeepalive, &a.KeepaliveStatus, &keepaliveErr,
		); err != nil {
			continue
		}
		if strings.TrimSpace(rawProxy) != "" {
			a.HasProxy = true
			if plain, pErr := s.Store.OpenSecret(rawProxy); pErr == nil {
				a.ProxyURLMasked = xianyu.MaskProxyURL(plain)
			} else {
				a.ProxyURLMasked = "***"
			}
		}
		if a.CookieStatus == "expired" {
			a.WSConnected = false
		} else if s.ConnMgr != nil {
			a.WSConnected = s.ConnMgr.IsConnected(a.ID)
		}
		if lastSeen.Valid && lastSeen.String != "" {
			v := lastSeen.String
			a.LastSeenAt = &v
		}
		if lastErr.Valid && lastErr.String != "" {
			v := lastErr.String
			a.LastError = &v
		}
		if lastKeepalive.Valid && lastKeepalive.String != "" {
			v := lastKeepalive.String
			a.LastKeepaliveAt = &v
		}
		if keepaliveErr.Valid && keepaliveErr.String != "" {
			v := keepaliveErr.String
			a.KeepaliveError = &v
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Nickname string `json:"nickname"`
		Cookie   string `json:"cookie"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	cookie := strings.TrimSpace(body.Cookie)
	if cookie == "" {
		writeError(w, http.StatusBadRequest, "Cookie 不能为空")
		return
	}
	accKey := xianyu.ExtractAccountID(cookie)
	if accKey == "" {
		writeError(w, http.StatusBadRequest, "Cookie 中未找到 unb / userId，请检查后重试")
		return
	}
	nick := strings.TrimSpace(body.Nickname)
	if nick == "" {
		nick = "闲鱼账号_" + accKey
	}

	ctx := r.Context()
	nowStr := db.FormatUTCTime(db.NowUTC())
	sealedCookie, sealErr := s.Store.SealCookie(cookie)
	if sealErr != nil {
		writeInternalError(w, r, "api", sealErr)
		return
	}
	var existingID int64
	err := s.Store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&existingID)
	if err == nil {
		_, err = s.Store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET nickname = ?, cookie = ?, cookie_status = 'valid', last_error = '',
			    keepalive_status = 'ok', keepalive_error = '', updated_at = ?
			WHERE id = ?
		`, nick, sealedCookie, nowStr, existingID)
		if err != nil {
			writeInternalError(w, r, "api", err)
			return
		}
		dto, _ := s.queryAccountDTO(ctx, existingID)
		_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.update", fmt.Sprintf("更新账号 %s", nick))
		s.invalidateReadCache()
		writeJSON(w, http.StatusOK, dto)
		return
	}

	res, err := s.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (
			account_id, nickname, cookie, seller_type, enabled, ws_connected, status,
			cookie_status, last_error, auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
			created_at, updated_at
		) VALUES (?, ?, ?, 'personal', 1, 0, 'offline', 'valid', '', 0, 0, 0, 0, 0, ?, ?)
	`, accKey, nick, sealedCookie, nowStr, nowStr)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, _ := res.LastInsertId()
	if s.ConnMgr != nil {
		_ = s.ConnMgr.StartAccount(context.Background(), id)
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.create", fmt.Sprintf("添加账号 %s (%s)", nick, accKey))
	s.invalidateReadCache()
	dto, _ := s.queryAccountDTO(ctx, id)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handlePatchAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var body struct {
		Nickname     *string `json:"nickname"`
		Enabled      *bool   `json:"enabled"`
		AutoReply    *bool   `json:"auto_reply"`
		AutoDelivery *bool   `json:"auto_delivery"`
		AutoPolish   *bool   `json:"auto_polish"`
		AutoRate     *bool   `json:"auto_rate"`
		AutoRelist   *bool   `json:"auto_relist"`
		AutoFreeship *bool   `json:"auto_freeship"`
		AutoFlower   *bool   `json:"auto_flower"`
		ProxyURL     *string `json:"proxy_url"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ctx := r.Context()
	_ = db.EnsureP3Migrations(ctx, s.Store.DB)
	if _, err := s.queryAccountDTO(ctx, id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	if body.Nickname != nil {
		sets = append(sets, "nickname = ?")
		args = append(args, strings.TrimSpace(*body.Nickname))
	}
	if body.Enabled != nil {
		sets = append(sets, "enabled = ?")
		args = append(args, boolToInt(*body.Enabled))
	}
	if body.AutoReply != nil {
		sets = append(sets, "auto_reply = ?")
		args = append(args, boolToInt(*body.AutoReply))
	}
	if body.AutoDelivery != nil {
		sets = append(sets, "auto_delivery = ?")
		args = append(args, boolToInt(*body.AutoDelivery))
	}
	if body.AutoPolish != nil {
		sets = append(sets, "auto_polish = ?")
		args = append(args, boolToInt(*body.AutoPolish))
	}
	if body.AutoRate != nil {
		sets = append(sets, "auto_rate = ?")
		args = append(args, boolToInt(*body.AutoRate))
	}
	if body.AutoRelist != nil {
		sets = append(sets, "auto_relist = ?")
		args = append(args, boolToInt(*body.AutoRelist))
	}
	if body.AutoFreeship != nil {
		sets = append(sets, "auto_freeship = ?")
		args = append(args, boolToInt(*body.AutoFreeship))
	}
	if body.AutoFlower != nil {
		sets = append(sets, "auto_flower = ?")
		args = append(args, boolToInt(*body.AutoFlower))
	}
	if body.ProxyURL != nil {
		trimmed := strings.TrimSpace(*body.ProxyURL)
		if trimmed == "" {
			sets = append(sets, "proxy_url = ''")
		} else {
			if _, pErr := xianyu.ValidateProxyURL(trimmed); pErr != nil {
				writeError(w, http.StatusBadRequest, pErr.Error())
				return
			}
			sealedProxy, sErr := s.Store.SealSecret(trimmed)
			if sErr != nil {
				writeInternalError(w, r, "api", sErr)
				return
			}
			sets = append(sets, "proxy_url = ?")
			args = append(args, sealedProxy)
		}
	}
	args = append(args, id)

	_, err = s.Store.DB.ExecContext(ctx, "UPDATE accounts SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	if body.Enabled != nil && s.ConnMgr != nil {
		if *body.Enabled {
			_ = s.ConnMgr.StartAccount(context.Background(), id)
		} else {
			s.ConnMgr.StopAccount(context.Background(), id)
		}
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.patch", fmt.Sprintf("更新账号 #%d", id))
	s.invalidateReadCache()
	dto, _ := s.queryAccountDTO(ctx, id)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleReplaceCookie(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var body struct {
		Cookie   string  `json:"cookie"`
		Nickname *string `json:"nickname"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	cookie := strings.TrimSpace(body.Cookie)
	if cookie == "" {
		writeError(w, http.StatusBadRequest, "Cookie 不能为空")
		return
	}

	ctx := r.Context()
	if _, err := s.queryAccountDTO(ctx, id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	sealedCookie, sealErr := s.Store.SealCookie(cookie)
	if sealErr != nil {
		writeInternalError(w, r, "api", sealErr)
		return
	}
	if body.Nickname != nil && strings.TrimSpace(*body.Nickname) != "" {
		_, err = s.Store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET cookie = ?, nickname = ?, cookie_status = 'valid', last_error = '',
			    keepalive_status = 'ok', keepalive_error = '', updated_at = ?
			WHERE id = ?
		`, sealedCookie, strings.TrimSpace(*body.Nickname), nowStr, id)
	} else {
		_, err = s.Store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET cookie = ?, cookie_status = 'valid', last_error = '',
			    keepalive_status = 'ok', keepalive_error = '', updated_at = ?
			WHERE id = ?
		`, sealedCookie, nowStr, id)
	}
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if s.ConnMgr != nil {
		s.ConnMgr.ForceReconnect(context.Background(), id)
	}
	go func(accDBID int64) {
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, _, rErr := jobs.RecoverAndFulfillMissedOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, s.FulfillSvc, s.NotifySvc, accDBID); rErr != nil {
			log.Printf("[accounts] replace cookie recover account=%d error: %v", accDBID, rErr)
		}
	}(id)
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.cookie", fmt.Sprintf("替换账号 #%d Cookie", id))
	dto, _ := s.queryAccountDTO(ctx, id)
	s.EmitEvent("account.status", dto)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	ctx := r.Context()
	if s.ConnMgr != nil {
		s.ConnMgr.StopAccount(context.Background(), id)
	}
	res, err := s.Store.DB.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.delete", fmt.Sprintf("删除账号 #%d", id))
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleVerifyAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	ctx := r.Context()
	cookie, err := s.getAccountCookie(ctx, id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}

	capRes := xianyu.DetectCapability(ctx, cookie, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, id),
	})
	cookieStatus := "valid"
	if !capRes.Success {
		cookieStatus = "expired"
	}
	sellerType := capRes.SellerType
	if sellerType == "" {
		sellerType = "personal"
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	errText := ""
	if !capRes.Success {
		errText = capRes.Message
	}
	var uErr error
	if capRes.Success {
		_, uErr = s.Store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET seller_type = ?, cookie_status = 'valid', last_seen_at = ?, last_error = '',
			    keepalive_status = 'ok', keepalive_error = '', updated_at = ?
			WHERE id = ?
		`, sellerType, nowStr, nowStr, id)
	} else {
		_, uErr = s.Store.DB.ExecContext(ctx, `
			UPDATE accounts SET seller_type = ?, cookie_status = ?, last_seen_at = ?, last_error = ?, updated_at = ? WHERE id = ?
		`, sellerType, cookieStatus, nowStr, errText, nowStr, id)
	}
	if uErr != nil {
		slog.Error("update account capability verify result failed", "account_id", id, "err", uErr)
		writeInternalError(w, r, "保存验证状态失败", uErr)
		return
	}

	msg := "账号验证通过"
	if !capRes.Success {
		msg = capRes.Message
		if msg == "" {
			msg = "Cookie 已失效，请重新登录"
		}
	}
	dto, _ := s.queryAccountDTO(ctx, id)
	s.EmitEvent("account.status", dto)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            capRes.Success,
		"seller_type":   sellerType,
		"cookie_status": cookieStatus,
		"message":       msg,
	})
}

func (s *Server) handleKeepAliveAccount(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	ctx := r.Context()
	if _, err := s.queryAccountDTO(ctx, id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	res := xianyu.RenewAccountSession(ctx, s.Store, s.RiskGuard, id, nil)
	dto, _ := s.queryAccountDTO(ctx, id)

	s.EmitEvent("keepalive.done", map[string]any{
		"account_id": id,
		"keepalive":  res,
		"account":    dto,
	})
	if dto != nil {
		s.EmitEvent("account.status", dto)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"keepalive": res,
		"account":   dto,
	})
}

func (s *Server) handleQRStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	res, err := xianyu.StartQRLogin(ctx, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("获取二维码失败: %v", err))
		return
	}
	stateJSON, _ := json.Marshal(res.State)
	now := db.NowUTC()
	exp := now.Add(time.Duration(res.ExpiresIn) * time.Second)
	_, err = s.Store.DB.ExecContext(ctx, `
		INSERT INTO qr_login_sessions (session_id, state_json, status, expires_at, created_at)
		VALUES (?, ?, 'waiting', ?, ?)
	`, res.SessionID, string(stateJSON), db.FormatUTCTime(exp), db.FormatUTCTime(now))
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":   res.SessionID,
		"qr_url":       res.QRURL,
		"qr_content":   res.QRContent,
		"app_jump_url": xianyu.BuildXianyuAppJumpURL(res.QRContent),
		"expires_in":   res.ExpiresIn,
	})
}

func (s *Server) handleQRPoll(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(chi.URLParam(r, "session_id"))
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "缺少 session_id")
		return
	}
	ctx := r.Context()
	var stateJSON, expiresRaw string
	err := s.Store.DB.QueryRowContext(ctx, `
		SELECT state_json, expires_at FROM qr_login_sessions WHERE session_id = ?
	`, sessionID).Scan(&stateJSON, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "扫码会话不存在")
		return
	}
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if exp, parseErr := db.ParseUTCTime(expiresRaw); parseErr == nil && db.NowUTC().After(exp) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "message": "二维码已过期"})
		return
	}

	var state xianyu.QRLoginState
	if err := json.Unmarshal([]byte(stateJSON), &state); err != nil {
		writeError(w, http.StatusInternalServerError, "会话状态损坏")
		return
	}

	poll := xianyu.PollQRLogin(ctx, &state, nil)
	resp := map[string]any{
		"status":  poll.Status,
		"message": poll.Message,
	}

	if poll.Status == "confirmed" && strings.TrimSpace(poll.Cookie) != "" {
		accKey := strings.TrimSpace(poll.AccountID)
		if accKey == "" {
			accKey = xianyu.ExtractAccountID(poll.Cookie)
		}
		if accKey == "" {
			writeError(w, http.StatusInternalServerError, "无法从扫码结果中解析有效的闲鱼账号标识")
			return
		}
		nick := strings.TrimSpace(poll.Nickname)
		if nick == "" {
			nick = "闲鱼账号_" + accKey
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		sealedCookie, sealErr := s.Store.SealCookie(poll.Cookie)
		if sealErr != nil {
			slog.Error("encrypt cookie in qr poll failed", "account_key", accKey, "err", sealErr)
			writeInternalError(w, r, "保存登录凭证失败", sealErr)
			return
		}
		var dbID int64
		qErr := s.Store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&dbID)
		if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
			slog.Error("query account during qr poll failed", "account_key", accKey, "err", qErr)
			writeInternalError(w, r, "查询账号失败", qErr)
			return
		}
		if qErr == nil {
			if _, updErr := s.Store.DB.ExecContext(ctx, `
				UPDATE accounts
				SET cookie = ?, nickname = ?, cookie_status = 'valid', last_error = '',
				    keepalive_status = 'ok', keepalive_error = '', last_keepalive_at = ?, updated_at = ?
				WHERE id = ?
			`, sealedCookie, nick, nowStr, nowStr, dbID); updErr != nil {
				slog.Error("persist refreshed cookie in qr poll failed", "account_id", dbID, "err", updErr)
				writeInternalError(w, r, "保存登录凭证失败", updErr)
				return
			}
		} else {
			res, insErr := s.Store.DB.ExecContext(ctx, `
				INSERT INTO accounts (
					account_id, nickname, cookie, seller_type, enabled, ws_connected, status,
					cookie_status, last_error, keepalive_status, keepalive_error, last_keepalive_at,
					auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
					created_at, updated_at
				) VALUES (?, ?, ?, 'personal', 1, 0, 'offline', 'valid', '', 'ok', '', ?, 0, 0, 0, 0, 0, ?, ?)
			`, accKey, nick, sealedCookie, nowStr, nowStr, nowStr)
			if insErr != nil {
				slog.Error("insert new account in qr poll failed", "account_key", accKey, "err", insErr)
				writeInternalError(w, r, "创建账号保存凭证失败", insErr)
				return
			}
			var idErr error
			dbID, idErr = res.LastInsertId()
			if idErr != nil || dbID <= 0 {
				slog.Error("read inserted account id in qr poll failed", "account_key", accKey, "err", idErr)
				writeError(w, http.StatusInternalServerError, "读取新账号 ID 失败")
				return
			}
		}
		if _, sessErr := s.Store.DB.ExecContext(ctx, `UPDATE qr_login_sessions SET status = 'confirmed' WHERE session_id = ?`, sessionID); sessErr != nil {
			slog.Warn("mark qr_login_sessions confirmed failed", "session_id", sessionID, "err", sessErr)
		}
		if dbID > 0 {
			_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.qr_confirmed", fmt.Sprintf("account_id=%s db_id=%d", accKey, dbID))
			if s.ConnMgr != nil {
				s.ConnMgr.ForceReconnect(context.Background(), dbID)
			}
			go func(accDBID int64) {
				bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				if _, _, rErr := jobs.RecoverAndFulfillMissedOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, s.FulfillSvc, s.NotifySvc, accDBID); rErr != nil {
					log.Printf("[accounts] qr poll recover account=%d error: %v", accDBID, rErr)
				}
			}(dbID)
			if dto, dErr := s.queryAccountDTO(ctx, dbID); dErr == nil {
				s.EmitEvent("account.status", dto)
			}
		}
		resp["account_id"] = accKey
		resp["nickname"] = nick
		resp["saved_account_db_id"] = dbID
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleStartAccountHistorySync(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var body struct {
		Scope string `json:"scope"`
		Mode  string `json:"mode"`
		Force bool   `json:"force"`
	}
	_ = decodeJSON(r, &body)
	if body.Scope == "" {
		body.Scope = "all"
	}
	if body.Mode == "" {
		body.Mode = "full"
	}

	ctx := r.Context()
	nowStr := db.FormatUTCTime(db.NowUTC())
	if _, initErr := s.Store.DB.ExecContext(ctx, `
		INSERT INTO sync_states (account_id, running, status, scope, mode, phase, percent, cursor_json, counts_json, error, message, started_at, updated_at, created_at)
		VALUES (?, 1, 'running', ?, ?, 'items', 5, '{}', '{}', '', '', ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			running = 1, status = 'running', scope = excluded.scope, mode = excluded.mode,
			phase = 'items', percent = 5, error = '', message = '同步中...', started_at = excluded.started_at, updated_at = excluded.updated_at
	`, id, body.Scope, body.Mode, nowStr, nowStr, nowStr); initErr != nil {
		slog.Error("init sync_states running failed", "account_id", id, "err", initErr)
		writeInternalError(w, r, "初始化同步状态失败", initErr)
		return
	}

	go func(accID int64, scope, mode string) {
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		counts := map[string]any{}
		var syncErrs []string

		if scope == "all" || scope == "items" {
			res, iErr := xianyu.SyncAccountItems(bgCtx, s.Store, s.RiskGuard, accID, "all", 20, nil)
			if iErr != nil {
				slog.Error("history sync items failed", "account_id", accID, "err", iErr)
				syncErrs = append(syncErrs, "宝贝同步失败: "+iErr.Error())
			} else if res != nil {
				counts["items_synced"] = res.Synced
				counts["items_online"] = res.Online
				counts["items_offline"] = res.Offline
			}
		}
		if scope == "all" || scope == "orders" {
			if _, pErr := s.Store.DB.ExecContext(bgCtx, `UPDATE sync_states SET phase = 'orders_discover', percent = 55, updated_at = ? WHERE account_id = ?`, db.FormatUTCTime(db.NowUTC()), accID); pErr != nil {
				slog.Warn("update sync_states orders_discover phase failed", "account_id", accID, "err", pErr)
			}
			fetched, inserted, _, sErr := xianyu.SyncAccountSellerOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, accID, true, nil)
			if sErr != nil {
				slog.Error("history sync seller orders failed", "account_id", accID, "err", sErr)
				syncErrs = append(syncErrs, "订单同步失败: "+sErr.Error())
			} else {
				counts["fetched"] = fetched
				counts["inserted"] = inserted
			}
		}

		countsJSON, mErr := json.Marshal(counts)
		if mErr != nil {
			countsJSON = []byte("{}")
		}
		finStr := db.FormatUTCTime(db.NowUTC())
		writeCtx := bgCtx
		if writeCtx.Err() != nil {
			var wCancel context.CancelFunc
			writeCtx, wCancel = context.WithTimeout(context.Background(), 10*time.Second)
			defer wCancel()
		}

		if len(syncErrs) > 0 {
			errMsg := strings.Join(syncErrs, "；")
			if _, fErr := s.Store.DB.ExecContext(writeCtx, `
				UPDATE sync_states
				SET running = 0, status = 'failed', phase = 'failed', counts_json = ?,
				    finished_at = ?, error = ?, message = ?, updated_at = ?
				WHERE account_id = ?
			`, string(countsJSON), finStr, errMsg, errMsg, finStr, accID); fErr != nil {
				slog.Error("persist failed sync_states failed", "account_id", accID, "err", fErr)
			}
			return
		}

		if _, fErr := s.Store.DB.ExecContext(writeCtx, `
			UPDATE sync_states
			SET running = 0, status = 'success', phase = 'done', percent = 100, counts_json = ?,
			    finished_at = ?, last_sync_at = ?, last_full_sync_at = CASE WHEN ? = 'full' THEN ? ELSE last_full_sync_at END,
			    error = '', message = '同步完成', updated_at = ?
			WHERE account_id = ?
		`, string(countsJSON), finStr, finStr, mode, finStr, finStr, accID); fErr != nil {
			slog.Error("persist success sync_states failed", "account_id", accID, "err", fErr)
		}
	}(id, body.Scope, body.Mode)

	state := s.loadSyncState(ctx, id)
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) handleAccountHistorySyncStatus(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	writeJSON(w, http.StatusOK, s.loadSyncState(r.Context(), id))
}

func (s *Server) handleSyncStatusAll(w http.ResponseWriter, r *http.Request) {
	accID := parseQueryInt64Ptr(r, "account_id")
	ctx := r.Context()
	if accID != nil {
		st := s.loadSyncState(ctx, *accID)
		writeJSON(w, http.StatusOK, map[string]any{
			"items":   []map[string]any{st},
			"running": st["running"],
		})
		return
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT account_id, running, status, scope, mode, phase, percent, counts_json,
		       started_at, finished_at, last_sync_at, last_full_sync_at, risk_paused_until, error, message
		FROM sync_states
		ORDER BY account_id ASC
	`)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{}, "running": false})
		return
	}
	defer rows.Close()

	items := []map[string]any{}
	anyRunning := false
	for rows.Next() {
		var (
			accountID       int64
			running         bool
			status, scope   string
			mode, phase     string
			percent         int
			countsRaw       string
			startedAt       sql.NullString
			finishedAt      sql.NullString
			lastSyncAt      sql.NullString
			lastFullSyncAt  sql.NullString
			riskPausedUntil sql.NullString
			errMsg, msg     string
		)
		if rows.Scan(
			&accountID, &running, &status, &scope, &mode, &phase, &percent, &countsRaw,
			&startedAt, &finishedAt, &lastSyncAt, &lastFullSyncAt, &riskPausedUntil, &errMsg, &msg,
		) != nil {
			continue
		}
		if running {
			anyRunning = true
		}
		counts := map[string]any{}
		_ = json.Unmarshal([]byte(countsRaw), &counts)
		items = append(items, map[string]any{
			"account_id":        accountID,
			"running":           running,
			"status":            status,
			"scope":             scope,
			"mode":              mode,
			"phase":             phase,
			"percent":           percent,
			"counts":            counts,
			"started_at":        nullStrPtr(startedAt.String),
			"finished_at":       nullStrPtr(finishedAt.String),
			"last_sync_at":      nullStrPtr(lastSyncAt.String),
			"last_full_sync_at": nullStrPtr(lastFullSyncAt.String),
			"risk_paused_until": nullStrPtr(riskPausedUntil.String),
			"error":             errMsg,
			"message":           msg,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":   items,
		"running": anyRunning,
	})
}

func (s *Server) loadSyncState(ctx context.Context, accountID int64) map[string]any {
	var (
		running         bool
		status, scope   string
		mode, phase     string
		percent         int
		countsRaw       string
		startedAt       sql.NullString
		finishedAt      sql.NullString
		lastSyncAt      sql.NullString
		lastFullSyncAt  sql.NullString
		riskPausedUntil sql.NullString
		errMsg, msg     string
	)
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT running, status, scope, mode, phase, percent, counts_json,
		       started_at, finished_at, last_sync_at, last_full_sync_at, risk_paused_until, error, message
		FROM sync_states WHERE account_id = ?
	`, accountID).Scan(
		&running, &status, &scope, &mode, &phase, &percent, &countsRaw,
		&startedAt, &finishedAt, &lastSyncAt, &lastFullSyncAt, &riskPausedUntil, &errMsg, &msg,
	)
	if err != nil {
		return map[string]any{
			"account_id": accountID,
			"running":    false,
			"status":     "idle",
			"scope":      "all",
			"mode":       "full",
			"phase":      "idle",
			"percent":    0,
			"counts":     map[string]any{},
		}
	}
	counts := map[string]any{}
	_ = json.Unmarshal([]byte(countsRaw), &counts)
	return map[string]any{
		"account_id":        accountID,
		"running":           running,
		"status":            status,
		"scope":             scope,
		"mode":              mode,
		"phase":             phase,
		"percent":           percent,
		"counts":            counts,
		"started_at":        nullStrPtr(startedAt.String),
		"finished_at":       nullStrPtr(finishedAt.String),
		"last_sync_at":      nullStrPtr(lastSyncAt.String),
		"last_full_sync_at": nullStrPtr(lastFullSyncAt.String),
		"risk_paused_until": nullStrPtr(riskPausedUntil.String),
		"error":             errMsg,
		"message":           msg,
	}
}
