package api

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/security"
)

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	storedHash, err := security.EnsureAdminPasswordHash(r.Context(), s.Store, s.Cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	userOK := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(body.Username)), []byte(s.Cfg.AdminUsername)) == 1
	passOK := security.VerifyPassword(body.Password, storedHash)
	if !userOK || !passOK {
		writeError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}

	token, csrf, err := security.CreateSession(r.Context(), s.Store)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "创建登录会话失败")
		return
	}

	isSecure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	security.SetSessionCookie(w, token, isSecure)
	_ = s.Store.LogAudit(r.Context(), s.Cfg.AdminUsername, "auth.login", "管理员登录成功")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"username":   s.Cfg.AdminUsername,
		"csrf_token": csrf,
	})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	p, ok := security.PrincipalFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "未登录")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"username":      p.Username,
		"csrf_token":    p.CSRFToken,
		"auth_mode":     p.AuthMode,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if p, ok := security.PrincipalFromContext(r.Context()); ok && p.TokenHash != "" {
		_ = security.DeleteSession(r.Context(), s.Store, p.TokenHash)
	}
	security.ClearSessionCookie(w)
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "auth.logout", "退出登录")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if len(body.NewPassword) < 8 {
		writeError(w, http.StatusBadRequest, "新密码至少需要 8 位")
		return
	}

	storedHash, err := security.EnsureAdminPasswordHash(r.Context(), s.Store, s.Cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !security.VerifyPassword(body.CurrentPassword, storedHash) {
		writeError(w, http.StatusBadRequest, "当前密码不正确")
		return
	}

	newHash, err := security.HashPassword(body.NewPassword)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.Store.SetSetting(r.Context(), "admin_password_hash", newHash); err != nil {
		writeError(w, http.StatusInternalServerError, "更新密码失败")
		return
	}
	_ = s.Store.SetSetting(r.Context(), "admin_password_source", "manual")
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "auth.password_change", "修改管理员密码")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "密码已修改",
	})
}
