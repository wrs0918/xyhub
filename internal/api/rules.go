package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type replyRuleDTO struct {
	ID            int64    `json:"id"`
	Name          string   `json:"name"`
	Keyword       string   `json:"keyword"`
	MatchType     string   `json:"match_type"`
	RuleType      string   `json:"rule_type"`
	ItemID        string   `json:"item_id"`
	ItemIDs       []string `json:"item_ids"`
	ReplyText     string   `json:"reply_text"`
	ReplyOnce     bool     `json:"reply_once"`
	HandoffNotify bool     `json:"handoff_notify"`
	AccountID     *int64   `json:"account_id"`
	Enabled       bool     `json:"enabled"`
}

func parseItemIDsSlice(raw string) []string {
	var out []string
	if t := strings.TrimSpace(raw); t != "" && t != "[]" {
		_ = json.Unmarshal([]byte(t), &out)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func normalizeRuleType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "first_consult", "default_fallback":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "keyword"
	}
}

func (s *Server) handleListRules(w http.ResponseWriter, r *http.Request) {
	_ = db.EnsureP3Migrations(r.Context(), s.Store.DB)
	rows, err := s.Store.Reader().QueryContext(r.Context(), `
		SELECT id, name, keyword, match_type, COALESCE(rule_type, 'keyword'),
		       COALESCE(item_id, ''), COALESCE(item_ids_json, '[]'),
		       reply_text, COALESCE(reply_once, 0), COALESCE(handoff_notify, 0),
		       account_id, enabled
		FROM reply_rules
		ORDER BY id DESC
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	out := []replyRuleDTO{}
	for rows.Next() {
		var (
			d             replyRuleDTO
			accID         sql.NullInt64
			itemIDsJSON   string
			replyOnce     int
			handoffNotify int
		)
		if rows.Scan(
			&d.ID, &d.Name, &d.Keyword, &d.MatchType, &d.RuleType,
			&d.ItemID, &itemIDsJSON, &d.ReplyText, &replyOnce, &handoffNotify,
			&accID, &d.Enabled,
		) != nil {
			continue
		}
		d.RuleType = normalizeRuleType(d.RuleType)
		d.ItemIDs = parseItemIDsSlice(itemIDsJSON)
		d.ReplyOnce = replyOnce != 0
		d.HandoffNotify = handoffNotify != 0
		if accID.Valid {
			v := accID.Int64
			d.AccountID = &v
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	_ = db.EnsureP3Migrations(r.Context(), s.Store.DB)
	var body struct {
		Name          string   `json:"name"`
		Keyword       string   `json:"keyword"`
		MatchType     string   `json:"match_type"`
		RuleType      string   `json:"rule_type"`
		ItemID        string   `json:"item_id"`
		ItemIDs       []string `json:"item_ids"`
		ReplyText     string   `json:"reply_text"`
		ReplyOnce     bool     `json:"reply_once"`
		HandoffNotify bool     `json:"handoff_notify"`
		AccountID     *int64   `json:"account_id"`
		Enabled       *bool    `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ruleType := normalizeRuleType(body.RuleType)
	if strings.TrimSpace(body.ReplyText) == "" {
		writeError(w, http.StatusBadRequest, "reply_text 不能为空")
		return
	}
	if ruleType == "keyword" && strings.TrimSpace(body.Keyword) == "" {
		writeError(w, http.StatusBadRequest, "关键词规则的 keyword 不能为空")
		return
	}
	if body.MatchType == "" {
		body.MatchType = "contains"
	}
	if strings.TrimSpace(body.Name) == "" {
		if ruleType == "first_consult" {
			body.Name = "首次咨询欢迎语"
		} else if ruleType == "default_fallback" {
			body.Name = "默认兜底回复"
		} else {
			body.Name = body.Keyword
		}
	}
	cleanItemIDs := make([]string, 0, len(body.ItemIDs))
	for _, it := range body.ItemIDs {
		if t := strings.TrimSpace(it); t != "" {
			cleanItemIDs = append(cleanItemIDs, t)
		}
	}
	itemIDsBytes, _ := json.Marshal(cleanItemIDs)
	primaryItemID := strings.TrimSpace(body.ItemID)
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(r.Context(), `
		INSERT INTO reply_rules (
			name, account_id, item_id, item_ids_json, rule_type, keyword, match_type,
			reply_text, reply_once, handoff_notify, enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, strings.TrimSpace(body.Name), body.AccountID, primaryItemID, string(itemIDsBytes), ruleType,
		strings.TrimSpace(body.Keyword), body.MatchType, body.ReplyText,
		boolToInt(body.ReplyOnce), boolToInt(body.HandoffNotify), boolToInt(enabled), nowStr, nowStr)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	id, _ := res.LastInsertId()
	s.invalidateReadCache()
	writeJSON(w, http.StatusOK, replyRuleDTO{
		ID:            id,
		Name:          strings.TrimSpace(body.Name),
		Keyword:       strings.TrimSpace(body.Keyword),
		MatchType:     body.MatchType,
		RuleType:      ruleType,
		ItemID:        primaryItemID,
		ItemIDs:       cleanItemIDs,
		ReplyText:     body.ReplyText,
		ReplyOnce:     body.ReplyOnce,
		HandoffNotify: body.HandoffNotify,
		AccountID:     body.AccountID,
		Enabled:       enabled,
	})
}

func (s *Server) handlePatchRule(w http.ResponseWriter, r *http.Request) {
	_ = db.EnsureP3Migrations(r.Context(), s.Store.DB)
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
	if v, ok := raw["rule_type"]; ok && v != nil {
		sets = append(sets, "rule_type = ?")
		args = append(args, normalizeRuleType(fmt.Sprint(v)))
	}
	if v, ok := raw["item_id"]; ok {
		if v == nil {
			sets = append(sets, "item_id = ''")
		} else {
			sets = append(sets, "item_id = ?")
			args = append(args, strings.TrimSpace(fmt.Sprint(v)))
		}
	}
	if v, ok := raw["item_ids"]; ok {
		var clean []string
		if sl, ok := v.([]any); ok {
			for _, it := range sl {
				if t := strings.TrimSpace(fmt.Sprint(it)); t != "" {
					clean = append(clean, t)
				}
			}
		}
		if clean == nil {
			clean = []string{}
		}
		b, _ := json.Marshal(clean)
		sets = append(sets, "item_ids_json = ?")
		args = append(args, string(b))
	}
	if v, ok := raw["reply_text"]; ok && v != nil {
		sets = append(sets, "reply_text = ?")
		args = append(args, fmt.Sprint(v))
	}
	if v, ok := raw["reply_once"]; ok {
		if b, ok := v.(bool); ok {
			sets = append(sets, "reply_once = ?")
			args = append(args, boolToInt(b))
		}
	}
	if v, ok := raw["handoff_notify"]; ok {
		if b, ok := v.(bool); ok {
			sets = append(sets, "handoff_notify = ?")
			args = append(args, boolToInt(b))
		}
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
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "规则不存在")
		return
	}

	var (
		d             replyRuleDTO
		accID         sql.NullInt64
		itemIDsJSON   string
		replyOnce     int
		handoffNotify int
	)
	_ = s.Store.Reader().QueryRowContext(r.Context(), `
		SELECT id, name, keyword, match_type, COALESCE(rule_type, 'keyword'),
		       COALESCE(item_id, ''), COALESCE(item_ids_json, '[]'),
		       reply_text, COALESCE(reply_once, 0), COALESCE(handoff_notify, 0),
		       account_id, enabled
		FROM reply_rules WHERE id = ?
	`, id).Scan(
		&d.ID, &d.Name, &d.Keyword, &d.MatchType, &d.RuleType,
		&d.ItemID, &itemIDsJSON, &d.ReplyText, &replyOnce, &handoffNotify,
		&accID, &d.Enabled,
	)
	d.RuleType = normalizeRuleType(d.RuleType)
	d.ItemIDs = parseItemIDsSlice(itemIDsJSON)
	d.ReplyOnce = replyOnce != 0
	d.HandoffNotify = handoffNotify != 0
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
		writeInternalError(w, r, "api", err)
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
		writeInternalError(w, r, "api", err)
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
		MinProfitCNY    float64  `json:"min_profit_cny"`
		BargainEnabled  *bool    `json:"bargain_enabled"`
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
		MinProfitCNY:    body.MinProfitCNY,
		BargainEnabled:  body.BargainEnabled,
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
