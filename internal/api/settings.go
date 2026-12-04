package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/wrs0918/xyhub/internal/security"
)

var defaultNotifyEvents = []string{
	"order_delivered",
	"order_failed",
	"low_stock",
	"account_risk",
	"publish_result",
}

type effectiveSettings struct {
	AutomationEnabled    bool     `json:"automation_enabled"`
	APIToken             string   `json:"api_token"`
	MCPEndpoint          string   `json:"mcp_endpoint"`
	AIBaseURL            string   `json:"ai_base_url"`
	AIAPIKey             string   `json:"-"`
	AIAPIKeySet          bool     `json:"ai_api_key_set"`
	AIModel              string   `json:"ai_model"`
	AmapKey              string   `json:"-"`
	AmapKeySet           bool     `json:"amap_key_set"`
	NotifyWeComBotID     string   `json:"notify_wecom_bot_id"`
	NotifyWeComSecret    string   `json:"-"`
	NotifyWeComSecretSet bool     `json:"notify_wecom_secret_set"`
	NotifyWeComChatIDs   []string `json:"notify_wecom_chat_ids"`
	NotifyWebhookURL     string   `json:"notify_webhook_url"`
	NotifyEvents         []string `json:"notify_events"`
	RateDefaultText      string   `json:"rate_default_text"`
	PolishHour           int      `json:"polish_hour"`
}

func (s *Server) loadEffectiveSettings(ctx context.Context) (*effectiveSettings, error) {
	apiToken, err := security.EnsureAPIToken(ctx, s.Store, s.Cfg)
	if err != nil {
		return nil, err
	}
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

	getOr := func(key, fallback string) string {
		v, found, _ := s.Store.GetSetting(ctx, key, "")
		if found {
			return v
		}
		return fallback
	}

	aiBaseURL := getOr("ai_base_url", s.Cfg.AIBaseURL)
	aiAPIKey := getOr("ai_api_key", s.Cfg.AIAPIKey)
	aiModel := getOr("ai_model", s.Cfg.AIModel)
	amapKey := getOr("amap_key", s.Cfg.AmapKey)
	botID := getOr("notify_wecom_bot_id", s.Cfg.NotifyWeComBotID)
	botSecret := getOr("notify_wecom_secret", s.Cfg.NotifyWeComSecret)
	webhookURL := getOr("notify_webhook_url", s.Cfg.NotifyWebhookURL)
	rateDefault := getOr("rate_default_text", s.Cfg.RateDefaultText)
	if rateDefault == "" {
		rateDefault = s.Cfg.RateDefaultText
	}

	polishHour := s.Cfg.PolishHour
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_hour", ""); found {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 0 && n <= 23 {
			polishHour = n
		}
	}

	chatIDs := []string{}
	if raw, found, _ := s.Store.GetSetting(ctx, "notify_wecom_chat_ids", ""); found {
		chatIDs = parseStringList(raw)
	} else if strings.TrimSpace(s.Cfg.NotifyWeComChatIDs) != "" {
		chatIDs = parseStringList(s.Cfg.NotifyWeComChatIDs)
	}

	notifyEvents := append([]string{}, defaultNotifyEvents...)
	if raw, found, _ := s.Store.GetSetting(ctx, "notify_events", ""); found {
		if parsed := parseStringList(raw); len(parsed) > 0 {
			notifyEvents = parsed
		}
	}

	return &effectiveSettings{
		AutomationEnabled:    autoEnabled,
		APIToken:             apiToken,
		MCPEndpoint:          "/mcp",
		AIBaseURL:            aiBaseURL,
		AIAPIKey:             aiAPIKey,
		AIAPIKeySet:          strings.TrimSpace(aiAPIKey) != "",
		AIModel:              aiModel,
		AmapKey:              amapKey,
		AmapKeySet:           strings.TrimSpace(amapKey) != "",
		NotifyWeComBotID:     botID,
		NotifyWeComSecret:    botSecret,
		NotifyWeComSecretSet: strings.TrimSpace(botSecret) != "",
		NotifyWeComChatIDs:   chatIDs,
		NotifyWebhookURL:     webhookURL,
		NotifyEvents:         notifyEvents,
		RateDefaultText:      rateDefault,
		PolishHour:           polishHour,
	}, nil
}

func parseStringList(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
			out := make([]string, 0, len(arr))
			for _, item := range arr {
				if v := strings.TrimSpace(item); v != "" {
					out = append(out, v)
				}
			}
			return out
		}
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	eff, err := s.loadEffectiveSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, eff)
}

func (s *Server) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AutomationEnabled  *bool     `json:"automation_enabled"`
		RegenerateAPIToken bool      `json:"regenerate_api_token"`
		AIBaseURL          *string   `json:"ai_base_url"`
		AIAPIKey           *string   `json:"ai_api_key"`
		AIModel            *string   `json:"ai_model"`
		AmapKey            *string   `json:"amap_key"`
		NotifyWeComBotID   *string   `json:"notify_wecom_bot_id"`
		NotifyWeComSecret  *string   `json:"notify_wecom_secret"`
		NotifyWeComChatIDs *[]string `json:"notify_wecom_chat_ids"`
		NotifyWebhookURL   *string   `json:"notify_webhook_url"`
		NotifyEvents       *[]string `json:"notify_events"`
		RateDefaultText    *string   `json:"rate_default_text"`
		PolishHour         *int      `json:"polish_hour"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ctx := r.Context()

	if body.AutomationEnabled != nil {
		val := "false"
		if *body.AutomationEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "automation_enabled", val)
	}
	if body.RegenerateAPIToken {
		_, _ = security.RegenerateAPIToken(ctx, s.Store)
	}
	if body.AIBaseURL != nil {
		_ = s.Store.SetSetting(ctx, "ai_base_url", strings.TrimSpace(*body.AIBaseURL))
	}
	if body.AIAPIKey != nil {
		_ = s.Store.SetSetting(ctx, "ai_api_key", strings.TrimSpace(*body.AIAPIKey))
	}
	if body.AIModel != nil {
		_ = s.Store.SetSetting(ctx, "ai_model", strings.TrimSpace(*body.AIModel))
	}
	if body.AmapKey != nil {
		_ = s.Store.SetSetting(ctx, "amap_key", strings.TrimSpace(*body.AmapKey))
	}
	if body.NotifyWeComBotID != nil {
		_ = s.Store.SetSetting(ctx, "notify_wecom_bot_id", strings.TrimSpace(*body.NotifyWeComBotID))
	}
	if body.NotifyWeComSecret != nil {
		_ = s.Store.SetSetting(ctx, "notify_wecom_secret", strings.TrimSpace(*body.NotifyWeComSecret))
	}
	if body.NotifyWeComChatIDs != nil {
		raw, _ := json.Marshal(*body.NotifyWeComChatIDs)
		_ = s.Store.SetSetting(ctx, "notify_wecom_chat_ids", string(raw))
	}
	if body.NotifyWebhookURL != nil {
		_ = s.Store.SetSetting(ctx, "notify_webhook_url", strings.TrimSpace(*body.NotifyWebhookURL))
	}
	if body.NotifyEvents != nil {
		raw, _ := json.Marshal(*body.NotifyEvents)
		_ = s.Store.SetSetting(ctx, "notify_events", string(raw))
	}
	if body.RateDefaultText != nil {
		_ = s.Store.SetSetting(ctx, "rate_default_text", strings.TrimSpace(*body.RateDefaultText))
	}
	if body.PolishHour != nil {
		if *body.PolishHour < 0 || *body.PolishHour > 23 {
			writeError(w, http.StatusBadRequest, "polish_hour 必须在 0-23 之间")
			return
		}
		_ = s.Store.SetSetting(ctx, "polish_hour", strconv.Itoa(*body.PolishHour))
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "settings.update", "更新系统设置")
	eff, err := s.loadEffectiveSettings(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, eff)
}

func (s *Server) handleTestNotify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Message string `json:"message"`
	}
	_ = decodeJSON(r, &body)
	msg := strings.TrimSpace(body.Message)
	if msg == "" {
		msg = "这是一条来自【闲鱼个人经营台】的通知连通性测试消息。"
	}
	ok, detail := s.NotifySvc.Send(r.Context(), "test", "连通性测试", msg, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     ok,
		"detail": detail,
	})
}

func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	limit := parseQueryInt(r, "limit", 100)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.Store.DB.QueryContext(r.Context(), `
		SELECT id, actor, action, detail, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	type entry struct {
		ID        int64  `json:"id"`
		Actor     string `json:"actor"`
		Action    string `json:"action"`
		Detail    string `json:"detail"`
		CreatedAt string `json:"created_at"`
	}
	out := []entry{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Detail, &e.CreatedAt); err == nil {
			out = append(out, e)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
