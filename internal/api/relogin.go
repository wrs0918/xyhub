package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

func generateReloginToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func hashReloginToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

type reloginTokenRow struct {
	Token         string
	StoredToken   string
	AccountID     int64
	QRSessionJSON string
	Status        string
	ExpiresAt     string
}

// loadValidReloginToken loads and validates a token from relogin_tokens.
// Supports both sha256(token) rows and legacy unexpired plaintext rows.
// Returns HTTP status code (0 if valid, 404 if missing, 410 if expired/used) and error detail.
func (s *Server) loadValidReloginToken(ctx context.Context, token string) (*reloginTokenRow, int, string) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, http.StatusNotFound, "重登链接不存在"
	}
	tokHash := hashReloginToken(tok)
	var row reloginTokenRow
	row.Token = tok
	err := s.Store.DB.QueryRowContext(ctx, `
		SELECT token, account_id, COALESCE(qr_session_json, ''), COALESCE(status, 'pending'), expires_at
		FROM relogin_tokens
		WHERE token = ? OR token = ?
		LIMIT 1
	`, tokHash, tok).Scan(&row.StoredToken, &row.AccountID, &row.QRSessionJSON, &row.Status, &row.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, http.StatusNotFound, "重登链接不存在或已失效"
	}
	if err != nil {
		slog.Error("load relogin token failed", "err", err)
		return nil, http.StatusInternalServerError, "查询重登链接失败，请稍后重试"
	}
	if strings.ToLower(strings.TrimSpace(row.Status)) != "pending" {
		return nil, http.StatusGone, "该重登链接已使用，请重新生成"
	}
	exp, pErr := db.ParseUTCTime(row.ExpiresAt)
	if pErr != nil || db.NowUTC().After(exp) {
		return nil, http.StatusGone, "该重登链接已过期，请重新生成"
	}
	return &row, 0, ""
}

// handleCreateReloginLink handles POST /api/accounts/{id}/relogin-link (admin-protected).
func (s *Server) handleCreateReloginLink(w http.ResponseWriter, r *http.Request) {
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

	tok, err := generateReloginToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "生成重登令牌失败")
		return
	}

	now := db.NowUTC()
	exp := now.Add(24 * time.Hour)
	nowStr := db.FormatUTCTime(now)
	expStr := db.FormatUTCTime(exp)

	_, err = s.Store.DB.ExecContext(ctx, `
		INSERT INTO relogin_tokens (token, account_id, qr_session_json, status, expires_at, created_at)
		VALUES (?, ?, '', 'pending', ?, ?)
	`, hashReloginToken(tok), id, expStr, nowStr)
	if err != nil {
		writeInternalError(w, r, "insert relogin token", err)
		return
	}

	reloginPath := "/m/relogin?token=" + tok
	fullURL := ""
	if base, found, _ := s.Store.GetSetting(ctx, "public_base_url", ""); found {
		base = strings.TrimRight(strings.TrimSpace(base), "/")
		if base != "" {
			fullURL = base + reloginPath
		}
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "account.relogin_link", fmt.Sprintf("为账号 #%d 生成手机免电脑重登链接", id))
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"path":       reloginPath,
		"url":        fullURL,
		"expires_at": expStr,
	})
}

// handlePublicReloginStatus handles GET /api/public/relogin/{token} (public, token-validated).
func (s *Server) handlePublicReloginStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tokRow, statusCode, errMsg := s.loadValidReloginToken(ctx, chi.URLParam(r, "token"))
	if statusCode != 0 {
		writeError(w, statusCode, errMsg)
		return
	}

	nickname := ""
	cookieStatus := "unknown"
	if tokRow.AccountID > 0 {
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT COALESCE(nickname, ''), COALESCE(cookie_status, 'unknown')
			FROM accounts WHERE id = ?
		`, tokRow.AccountID).Scan(&nickname, &cookieStatus)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"valid":         true,
		"account_db_id": tokRow.AccountID,
		"nickname":      nickname,
		"cookie_status": cookieStatus,
		"expires_at":    tokRow.ExpiresAt,
	})
}

// handlePublicReloginQRStart handles POST /api/public/relogin/{token}/qr/start (public, token-validated).
func (s *Server) handlePublicReloginQRStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tokRow, statusCode, errMsg := s.loadValidReloginToken(ctx, chi.URLParam(r, "token"))
	if statusCode != 0 {
		writeError(w, statusCode, errMsg)
		return
	}

	res, err := xianyu.StartQRLogin(ctx, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("获取二维码失败: %v", err))
		return
	}

	stateJSON, _ := json.Marshal(res.State)
	if _, err := s.Store.DB.ExecContext(ctx, `
		UPDATE relogin_tokens SET qr_session_json = ? WHERE token = ?
	`, string(stateJSON), tokRow.StoredToken); err != nil {
		writeInternalError(w, r, "update relogin qr session", err)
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

// handlePublicReloginQRPoll handles POST /api/public/relogin/{token}/qr/poll (public, token-validated).
func (s *Server) handlePublicReloginQRPoll(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tokRow, statusCode, errMsg := s.loadValidReloginToken(ctx, chi.URLParam(r, "token"))
	if statusCode != 0 {
		writeError(w, statusCode, errMsg)
		return
	}
	if strings.TrimSpace(tokRow.QRSessionJSON) == "" {
		writeError(w, http.StatusBadRequest, "请先获取登录二维码")
		return
	}

	var state xianyu.QRLoginState
	if err := json.Unmarshal([]byte(tokRow.QRSessionJSON), &state); err != nil {
		writeError(w, http.StatusInternalServerError, "扫码会话状态损坏，请重新获取二维码")
		return
	}

	poll := xianyu.PollQRLogin(ctx, &state, nil)
	if updatedStateJSON, mErr := json.Marshal(&state); mErr == nil {
		if _, uErr := s.Store.DB.ExecContext(ctx, `UPDATE relogin_tokens SET qr_session_json = ? WHERE token = ?`, string(updatedStateJSON), tokRow.StoredToken); uErr != nil {
			slog.Warn("update relogin qr_session_json failed", "err", uErr)
		}
	}

	if poll.Status == "confirmed" && strings.TrimSpace(poll.Cookie) != "" {
		nowStr := db.FormatUTCTime(db.NowUTC())

		// Atomically claim the pending token before updating account / reconnecting / recovering orders.
		claimRes, claimErr := s.Store.DB.ExecContext(ctx, `
			UPDATE relogin_tokens SET status = 'used', used_at = ?
			WHERE token = ? AND status = 'pending'
		`, nowStr, tokRow.StoredToken)
		if claimErr != nil {
			writeInternalError(w, r, "claim relogin token", claimErr)
			return
		}
		affected, _ := claimRes.RowsAffected()
		if affected != 1 {
			writeError(w, http.StatusGone, "该重登链接已使用，请勿重复提交")
			return
		}

		accKey := strings.TrimSpace(poll.AccountID)
		if accKey == "" {
			accKey = xianyu.ExtractAccountID(poll.Cookie)
		}
		nick := strings.TrimSpace(poll.Nickname)
		if nick == "" && accKey != "" {
			nick = "闲鱼账号_" + accKey
		}

		targetDBID := tokRow.AccountID

		if targetDBID > 0 {
			var exists int
			if qErr := s.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ?`, targetDBID).Scan(&exists); qErr != nil {
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE relogin_tokens SET status = 'pending', used_at = '' WHERE token = ?`, tokRow.StoredToken)
				writeInternalError(w, r, "query target account during mobile relogin", qErr)
				return
			} else if exists == 0 {
				targetDBID = 0
			}
		}

		var persistErr error
		sealedCookie, sealErr := s.Store.SealCookie(poll.Cookie)
		if sealErr != nil {
			persistErr = sealErr
		} else if targetDBID > 0 {
			if nick != "" {
				_, persistErr = s.Store.DB.ExecContext(ctx, `
					UPDATE accounts
					SET cookie = ?, nickname = ?, cookie_status = 'valid', last_error = '',
					    keepalive_status = 'ok', keepalive_error = '', last_keepalive_at = ?, updated_at = ?
					WHERE id = ?
				`, sealedCookie, nick, nowStr, nowStr, targetDBID)
			} else {
				_, persistErr = s.Store.DB.ExecContext(ctx, `
					UPDATE accounts
					SET cookie = ?, cookie_status = 'valid', last_error = '',
					    keepalive_status = 'ok', keepalive_error = '', last_keepalive_at = ?, updated_at = ?
					WHERE id = ?
				`, sealedCookie, nowStr, nowStr, targetDBID)
			}
		} else if accKey != "" {
			var existingID int64
			qErr := s.Store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&existingID)
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				persistErr = qErr
			} else if qErr == nil && existingID > 0 {
				targetDBID = existingID
				_, persistErr = s.Store.DB.ExecContext(ctx, `
					UPDATE accounts
					SET cookie = ?, nickname = ?, cookie_status = 'valid', last_error = '',
					    keepalive_status = 'ok', keepalive_error = '', last_keepalive_at = ?, updated_at = ?
					WHERE id = ?
				`, sealedCookie, nick, nowStr, nowStr, targetDBID)
			} else {
				var res sql.Result
				res, persistErr = s.Store.DB.ExecContext(ctx, `
					INSERT INTO accounts (
						account_id, nickname, cookie, seller_type, enabled, ws_connected, status,
						cookie_status, last_error, keepalive_status, keepalive_error, last_keepalive_at,
						auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
						created_at, updated_at
					) VALUES (?, ?, ?, 'personal', 1, 0, 'offline', 'valid', '', 'ok', '', ?, 0, 0, 0, 0, 0, ?, ?)
				`, accKey, nick, sealedCookie, nowStr, nowStr, nowStr)
				if persistErr == nil {
					targetDBID, persistErr = res.LastInsertId()
				}
			}
		} else {
			persistErr = fmt.Errorf("无法从扫码凭证中解析有效的闲鱼账号标识")
		}

		if persistErr != nil || targetDBID <= 0 {
			_, _ = s.Store.DB.ExecContext(ctx, `UPDATE relogin_tokens SET status = 'pending', used_at = '' WHERE token = ?`, tokRow.StoredToken)
			writeInternalError(w, r, "persist mobile relogin cookies", persistErr)
			return
		}

		if targetDBID > 0 {
			if s.ConnMgr != nil {
				s.ConnMgr.ForceReconnect(context.Background(), targetDBID)
			}
			go func(accDBID int64) {
				bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				if _, _, rErr := jobs.RecoverAndFulfillMissedOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, s.FulfillSvc, s.NotifySvc, accDBID); rErr != nil {
					log.Printf("[relogin] recover missed orders account=%d error: %v", accDBID, rErr)
				}
			}(targetDBID)
		}

		s.EmitEvent("account.status", map[string]any{
			"account_id":    targetDBID,
			"account_key":   accKey,
			"nickname":      nick,
			"cookie_status": "valid",
			"source":        "mobile_relogin",
		})
		_ = s.Store.LogAudit(ctx, "mobile_relogin", "account.relogin", fmt.Sprintf("账号 #%d (%s) 通过手机免电脑重登恢复上线", targetDBID, nick))

		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "confirmed",
			"account_id": accKey,
			"nickname":   nick,
			"message":    "登录已恢复，正在自动补单发货",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  poll.Status,
		"message": poll.Message,
	})
}
