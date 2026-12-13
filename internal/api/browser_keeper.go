package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const browserUnavailableMsg = "长效托管浏览器当前不可用（未检测到 Chromium 内核，请确认容器已安装 Chromium 或已配置 BROWSER_BIN）"

func (s *Server) browserKeeper() *xianyu.BrowserKeeper {
	if s.BrowserKeeper != nil {
		return s.BrowserKeeper
	}
	return xianyu.DefaultBrowserKeeper()
}

// handleBrowserKeeperStatus handles GET /api/browser-keeper/status.
func (s *Server) handleBrowserKeeperStatus(w http.ResponseWriter, r *http.Request) {
	bk := s.browserKeeper()
	if bk == nil {
		writeJSON(w, http.StatusOK, xianyu.BrowserKeeperStatus{
			Available:        false,
			ActiveSessions:   []int64{},
			ProfiledAccounts: map[int64]string{},
		})
		return
	}
	st := bk.Status()
	if st.ActiveSessions == nil {
		st.ActiveSessions = []int64{}
	}
	if st.ProfiledAccounts == nil {
		st.ProfiledAccounts = map[int64]string{}
	}
	writeJSON(w, http.StatusOK, st)
}

// handleBrowserRefresh handles POST /api/accounts/{id}/browser/refresh.
func (s *Server) handleBrowserRefresh(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	if _, err := s.queryAccountDTO(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	bk := s.browserKeeper()
	if bk == nil || !bk.Available() {
		writeError(w, http.StatusServiceUnavailable, browserUnavailableMsg)
		return
	}

	refreshCtx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
	defer cancel()

	res := bk.RefreshAccount(refreshCtx, s.Store, id)
	if res != nil && res.Success && res.CookieRotated && s.ConnMgr != nil {
		s.ConnMgr.ForceReconnect(context.Background(), id)
	}

	dto, _ := s.queryAccountDTO(r.Context(), id)
	if res != nil && res.Success && res.CookieRotated {
		if dto != nil {
			s.EmitEvent("account.status", dto)
		} else {
			s.EmitEvent("account.status", map[string]any{
				"account_id":    id,
				"cookie_status": "valid",
				"source":        "browser_refresh",
			})
		}
	}

	auditDetail := fmt.Sprintf("账号 #%d 浏览器续期失败", id)
	if res != nil {
		if res.Success {
			auditDetail = fmt.Sprintf("账号 #%d 浏览器续期成功（轮换=%v，Cookie=%d）：%s", id, res.CookieRotated, res.CookiesCount, res.Message)
		} else {
			auditDetail = fmt.Sprintf("账号 #%d 浏览器续期未成功：%s", id, res.Message)
		}
	}
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "account.browser_refresh", auditDetail)

	writeJSON(w, http.StatusOK, map[string]any{
		"refresh": res,
		"account": dto,
	})
}

// handleBrowserSessionStart handles POST /api/accounts/{id}/browser/session/start.
func (s *Server) handleBrowserSessionStart(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if _, err := s.queryAccountDTO(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	bk := s.browserKeeper()
	if bk == nil || !bk.Available() {
		writeError(w, http.StatusServiceUnavailable, browserUnavailableMsg)
		return
	}

	startCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	state, err := bk.StartInteractive(startCtx, s.Store, id, strings.TrimSpace(body.URL))
	if err != nil {
		writeBrowserKeeperError(w, "启动托管浏览器失败", err)
		return
	}

	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "account.browser_session_start",
		fmt.Sprintf("账号 #%d 启动长效托管浏览器会话", id))
	if state != nil && state.Synced {
		s.onBrowserSessionSynced(r.Context(), actorFromRequest(r), id, state)
	}

	writeJSON(w, http.StatusOK, state)
}

// handleBrowserSessionScreenshot handles GET /api/accounts/{id}/browser/session/screenshot.
func (s *Server) handleBrowserSessionScreenshot(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	if _, err := s.queryAccountDTO(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	bk := s.browserKeeper()
	if bk == nil || !bk.Available() {
		writeError(w, http.StatusServiceUnavailable, browserUnavailableMsg)
		return
	}

	capCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	state, err := bk.CaptureInteractive(capCtx, s.Store, id)
	if err != nil {
		writeBrowserKeeperError(w, "获取浏览器画面失败", err)
		return
	}
	if state != nil && state.Synced {
		s.onBrowserSessionSynced(r.Context(), actorFromRequest(r), id, state)
	}

	writeJSON(w, http.StatusOK, state)
}

// handleBrowserSessionAction handles POST /api/accounts/{id}/browser/session/action.
func (s *Server) handleBrowserSessionAction(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var act xianyu.BrowserAction
	if err := decodeJSON(r, &act); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	act.Type = strings.TrimSpace(act.Type)
	if act.Type == "" {
		writeError(w, http.StatusBadRequest, "缺少操作类型 type")
		return
	}
	if _, err := s.queryAccountDTO(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "账号不存在")
		return
	}

	bk := s.browserKeeper()
	if bk == nil || !bk.Available() {
		writeError(w, http.StatusServiceUnavailable, browserUnavailableMsg)
		return
	}

	actCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()

	state, err := bk.PerformInteractiveAction(actCtx, s.Store, id, act)
	if err != nil {
		writeBrowserKeeperError(w, "执行浏览器操作失败", err)
		return
	}
	if state != nil && state.Synced {
		s.onBrowserSessionSynced(r.Context(), actorFromRequest(r), id, state)
	}

	writeJSON(w, http.StatusOK, state)
}

// handleBrowserSessionStop handles POST /api/accounts/{id}/browser/session/stop.
func (s *Server) handleBrowserSessionStop(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	if bk := s.browserKeeper(); bk != nil {
		bk.StopInteractive(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) onBrowserSessionSynced(ctx context.Context, actor string, accountDBID int64, state *xianyu.BrowserInteractiveState) {
	if s.ConnMgr != nil {
		s.ConnMgr.ForceReconnect(context.Background(), accountDBID)
	}
	go func(accDBID int64) {
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, _, rErr := jobs.RecoverAndFulfillMissedOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, s.FulfillSvc, s.NotifySvc, accDBID); rErr != nil {
			slog.Warn("browser keeper synced recover missed orders warning", "account_id", accDBID, "err", rErr)
		}
	}(accountDBID)

	if dto, err := s.queryAccountDTO(ctx, accountDBID); err == nil && dto != nil {
		s.EmitEvent("account.status", dto)
	} else {
		s.EmitEvent("account.status", map[string]any{
			"account_id":    accountDBID,
			"account_key":   state.AccountKey,
			"nickname":      state.Nickname,
			"cookie_status": "valid",
			"source":        "browser_keeper",
		})
	}
	nick := strings.TrimSpace(state.Nickname)
	if nick == "" {
		nick = fmt.Sprintf("#%d", accountDBID)
	}
	_ = s.Store.LogAudit(ctx, actor, "account.browser_synced",
		fmt.Sprintf("账号 #%d (%s) 通过长效托管浏览器同步凭证（%d 条 Cookie）", accountDBID, nick, state.CookiesCount))
}

func writeBrowserKeeperError(w http.ResponseWriter, prefix string, err error) {
	msg := strings.TrimSpace(err.Error())
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "不可用") || strings.Contains(lower, "unavailable") || strings.Contains(lower, "not available"):
		writeError(w, http.StatusServiceUnavailable, msg)
	case strings.Contains(msg, "未启动") || strings.Contains(msg, "会话不存在") || strings.Contains(msg, "没有活跃") ||
		strings.Contains(lower, "no active") || strings.Contains(lower, "session not found"):
		writeError(w, http.StatusNotFound, msg)
	case strings.Contains(msg, "不允许") || strings.Contains(msg, "仅允许") || strings.Contains(msg, "仅支持") ||
		strings.Contains(msg, "无效") || strings.Contains(msg, "不支持") || strings.Contains(msg, "缺少") ||
		strings.Contains(lower, "invalid") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "disallowed"):
		writeError(w, http.StatusBadRequest, msg)
	default:
		writeError(w, http.StatusBadGateway, fmt.Sprintf("%s: %s", prefix, msg))
	}
}
