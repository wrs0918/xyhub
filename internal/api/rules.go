package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type replyRuleDTO struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Keyword   string `json:"keyword"`
	MatchType string `json:"match_type"`
	ReplyText string `json:"reply_text"`
	AccountID *int64 `json:"account_id"`
	Enabled   bool   `json:"enabled"`
}

func (s *Server) handleListRules(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.Reader().QueryContext(r.Context(), `
		SELECT id, name, keyword, match_type, reply_text, account_id, enabled
		FROM reply_rules
		ORDER BY id DESC
	`)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	out := []replyRuleDTO{}
	for rows.Next() {
		var (
			d     replyRuleDTO
			accID sql.NullInt64
		)
		if rows.Scan(&d.ID, &d.Name, &d.Keyword, &d.MatchType, &d.ReplyText, &accID, &d.Enabled) != nil {
			continue
		}
		if accID.Valid {
			v := accID.Int64
			d.AccountID = &v
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		Keyword   string `json:"keyword"`
		MatchType string `json:"match_type"`
		ReplyText string `json:"reply_text"`
		AccountID *int64 `json:"account_id"`
		Enabled   *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if strings.TrimSpace(body.Keyword) == "" || strings.TrimSpace(body.ReplyText) == "" {
		writeError(w, http.StatusBadRequest, "keyword 和 reply_text 不能为空")
		return
	}
	if body.MatchType == "" {
		body.MatchType = "contains"
	}
	if strings.TrimSpace(body.Name) == "" {
		body.Name = body.Keyword
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO reply_rules (name, account_id, item_id, keyword, match_type, reply_text, enabled, created_at, updated_at)
		VALUES (?, ?, '', ?, ?, ?, ?, ?, ?)
	`, strings.TrimSpace(body.Name), body.AccountID, strings.TrimSpace(body.Keyword), body.MatchType, body.ReplyText, boolToInt(enabled), nowStr, nowStr)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, replyRuleDTO{
		ID:        id,
		Name:      strings.TrimSpace(body.Name),
		Keyword:   strings.TrimSpace(body.Keyword),
		MatchType: body.MatchType,
		ReplyText: body.ReplyText,
		AccountID: body.AccountID,
		Enabled:   enabled,
	})
}

func (s *Server) handlePatchRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的规则 ID")
		return
	}
	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	sets := []string{"updated_at = ?"}
	args := []any{db.FormatUTCTime(db.NowUTC())}
	if v, ok := raw["name"]; ok && v != nil {
		sets = append(sets, "name = ?")
		args = append(args, strings.TrimSpace(fmt.Sprint(v)))
	}
	if v, ok := raw["keyword"]; ok && v != nil {
		sets = append(sets, "keyword = ?")
		args = append(args, strings.TrimSpace(fmt.Sprint(v)))
	}
	if v, ok := raw["match_type"]; ok && v != nil {
		sets = append(sets, "match_type = ?")
		args = append(args, fmt.Sprint(v))
	}
	if v, ok := raw["reply_text"]; ok && v != nil {
		sets = append(sets, "reply_text = ?")
		args = append(args, fmt.Sprint(v))
	}
	if v, ok := raw["account_id"]; ok {
		if v == nil {
			sets = append(sets, "account_id = NULL")
		} else if f, ok := suppliers.ToFloat(v); ok && int64(f) > 0 {
			sets = append(sets, "account_id = ?")
			args = append(args, int64(f))
		} else {
			sets = append(sets, "account_id = NULL")
		}
	}
	if v, ok := raw["enabled"]; ok {
		if b, ok := v.(bool); ok {
			sets = append(sets, "enabled = ?")
			args = append(args, boolToInt(b))
		}
	}
	args = append(args, id)

	res, err := s.Store.DB.ExecContext(r.Context(), "UPDATE reply_rules SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "规则不存在")
		return
	}

	var d replyRuleDTO
	var accID sql.NullInt64
	_ = s.Store.Reader().QueryRowContext(r.Context(), `
		SELECT id, name, keyword, match_type, reply_text, account_id, enabled FROM reply_rules WHERE id = ?
	`, id).Scan(&d.ID, &d.Name, &d.Keyword, &d.MatchType, &d.ReplyText, &accID, &d.Enabled)
	if accID.Valid {
		v := accID.Int64
		d.AccountID = &v
	}
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的规则 ID")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), `DELETE FROM reply_rules WHERE id = ?`, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "规则不存在")
		return
	}
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "rule.delete", fmt.Sprintf("删除自动回复规则 #%d", id))
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) fallbackAIConfig() xianyu.AIConfig {
	if s == nil || s.Cfg == nil {
		return xianyu.AIConfig{}
	}
	return xianyu.AIConfig{
		BaseURL:  s.Cfg.AIBaseURL,
		APIKey:   s.Cfg.AIAPIKey,
		Model:    s.Cfg.AIModel,
		ProxyURL: s.Cfg.AIProxyURL,
	}
}

func (s *Server) handleGetAICSConfig(w http.ResponseWriter, r *http.Request) {
	if s.Store != nil && s.Store.DB != nil {
		_ = db.EnsureAICSMigrations(r.Context(), s.Store.DB)
	}
	cfg := xianyu.LoadAICSConfig(r.Context(), s.Store, s.fallbackAIConfig())
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handlePutAICSConfig(w http.ResponseWriter, r *http.Request) {
	if s.Store != nil && s.Store.DB != nil {
		_ = db.EnsureAICSMigrations(r.Context(), s.Store.DB)
	}
	var patch xianyu.AICSConfigPatch
	if err := decodeJSON(r, &patch); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := xianyu.SaveAICSConfig(r.Context(), s.Store, patch); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Store.InvalidateSettingsCache()
	s.invalidateReadCache()
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "ai_cs.config.update", "更新 AI 智能客服与议价防线设置")
	cfg := xianyu.LoadAICSConfig(r.Context(), s.Store, s.fallbackAIConfig())
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleTestAICS(w http.ResponseWriter, r *http.Request) {
	if s.Store != nil && s.Store.DB != nil {
		_ = db.EnsureAICSMigrations(r.Context(), s.Store.DB)
	}
	var body struct {
		Message         string   `json:"message"`
		ItemTitle       string   `json:"item_title"`
		ItemPrice       float64  `json:"item_price"`
		MinPriceCNY     float64  `json:"min_price_cny"`
		MaxDiscountPct  *float64 `json:"max_discount_pct"`
		UpstreamCostCNY float64  `json:"upstream_cost_cny"`
		ItemDescription string   `json:"item_description"`
		InStock         *bool    `json:"in_stock"`
		History         []struct {
			Role      string `json:"role"`
			Direction string `json:"direction"`
			Content   string `json:"content"`
		} `json:"history"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if strings.TrimSpace(body.Message) == "" {
		writeError(w, http.StatusBadRequest, "message 不能为空")
		return
	}
	turns := make([]xianyu.AICSHistoryTurn, 0, len(body.History))
	for _, h := range body.History {
		role := strings.TrimSpace(h.Role)
		if role == "" {
			role = strings.TrimSpace(h.Direction)
		}
		turns = append(turns, xianyu.AICSHistoryTurn{
			Role:    role,
			Content: h.Content,
		})
	}
	cfg := xianyu.LoadAICSConfig(r.Context(), s.Store, s.fallbackAIConfig())
	res, err := xianyu.RunAICSTest(r.Context(), s.Store, cfg, xianyu.AICSTestInput{
		Message:         body.Message,
		ItemTitle:       body.ItemTitle,
		ItemPrice:       body.ItemPrice,
		MinPriceCNY:     body.MinPriceCNY,
		MaxDiscountPct:  body.MaxDiscountPct,
		UpstreamCostCNY: body.UpstreamCostCNY,
		ItemDescription: body.ItemDescription,
		InStock:         body.InStock,
		History:         turns,
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
