package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

var defaultNotifyEvents = []string{
	"order_delivered",
	"fulfillment_failed",
	"order_failed",
	"order_refunding",
	"low_stock",
	"watchdog_alert",
	"account_risk",
	"publish_result",
}

type effectiveSettings struct {
	AutomationEnabled       bool     `json:"automation_enabled"`
	GrowthAutopilotEnabled  bool     `json:"growth_autopilot_enabled"`
	AutoZombieRelistEnabled bool     `json:"auto_zombie_relist_enabled"`
	PolishHeatmapEnabled    bool     `json:"polish_heatmap_enabled"`
	GrowthDailyEditCap      int      `json:"growth_daily_edit_cap"`
	AutolistEnabled         bool     `json:"autolist_enabled"`
	AutolistDailyCap        int      `json:"autolist_daily_cap"`
	AutolistOnlineCap       int      `json:"autolist_online_cap"`
	AutolistMinProfitCNY    float64  `json:"autolist_min_profit_cny"`
	AutolistMinMarginPct    float64  `json:"autolist_min_margin_pct"`
	AutolistProbeAfterMin   int      `json:"autolist_probe_after_min"`
	RulesAutocleanEnabled   bool     `json:"rules_autoclean_enabled"`
	RulesAutogenEnabled     bool     `json:"rules_autogen_enabled"`
	RulesAutogenBatchCap    int      `json:"rules_autogen_batch_cap"`
	RulesAutogenTotalCap    int      `json:"rules_autogen_total_cap"`
	MessageJitterEnabled    bool     `json:"message_jitter_enabled"`
	FXRateUSDCNY            float64  `json:"fx_rate_usd_cny"`
	WatchdogIntervalSec     int      `json:"watchdog_interval_sec"`
	APIToken                string   `json:"api_token"`
	APITokenSet             bool     `json:"api_token_set"`
	APITokenMasked          bool     `json:"api_token_masked"`
	MCPEndpoint             string   `json:"mcp_endpoint"`
	AIBaseURL               string   `json:"ai_base_url"`
	AIAPIKey                string   `json:"-"`
	AIAPIKeySet             bool     `json:"ai_api_key_set"`
	AIModel                 string   `json:"ai_model"`
	AIProxyURL              string   `json:"ai_proxy_url"`
	ImageGenBaseURL                string   `json:"image_gen_base_url"`
	ImageGenAPIKey                 string   `json:"-"`
	ImageGenAPIKeySet              bool     `json:"image_gen_api_key_set"`
	ImageGenModel                  string   `json:"image_gen_model"`
	ImageGenProxyURL               string   `json:"image_gen_proxy_url"`
	ImageOCREnabled                bool     `json:"image_ocr_enabled"`
	ImageOCRBaseURL                string   `json:"image_ocr_base_url"`
	ImageOCRAPIKey                 string   `json:"-"`
	ImageOCRAPIKeySet              bool     `json:"image_ocr_api_key_set"`
	ImageOCRModel                  string   `json:"image_ocr_model"`
	ImageOCRProxyURL               string   `json:"image_ocr_proxy_url"`
	AutolistAIImageFallbackEnabled bool     `json:"autolist_ai_image_fallback_enabled"`
	AmapKey                        string   `json:"-"`
	AmapKeySet           bool     `json:"amap_key_set"`
	NotifyWeComBotID     string   `json:"notify_wecom_bot_id"`
	NotifyWeComSecret    string   `json:"-"`
	NotifyWeComSecretSet bool     `json:"notify_wecom_secret_set"`
	NotifyWeComChatIDs   []string `json:"notify_wecom_chat_ids"`
	NotifyWebhookURL     string   `json:"notify_webhook_url"`
	NotifyWebhookURLSet  bool     `json:"notify_webhook_url_set"`
	NotifyEvents         []string `json:"notify_events"`
	NotifyActiveCount    int      `json:"notify_active_count"`
	NotifyActiveChannels []string `json:"notify_active_channels"`
	RateDefaultText        string   `json:"rate_default_text"`
	PolishHour             int      `json:"polish_hour"`
	PolishHours            string   `json:"polish_hours"`
	PolishDailyCap         int      `json:"polish_daily_cap"`
	PublicBaseURL          string   `json:"public_base_url"`
	ConfirmNudgeEnabled    bool     `json:"confirm_nudge_enabled"`
	ConfirmNudgeHours      int      `json:"confirm_nudge_hours"`
	ConfirmNudgeText       string   `json:"confirm_nudge_text"`
	AICSDebounceSec        int      `json:"ai_cs_debounce_sec"`
	WatchdogOOSStrategy    string   `json:"watchdog_oos_strategy"`
	WatchdogHikePriceCNY   float64  `json:"watchdog_hike_price_cny"`
	CookieCloudEnabled     bool     `json:"cookiecloud_enabled"`
	CookieCloudURL         string   `json:"cookiecloud_url"`
	CookieCloudUUID        string   `json:"cookiecloud_uuid"`
	CookieCloudPassword    string   `json:"-"`
	CookieCloudPasswordSet bool     `json:"cookiecloud_password_set"`
}

func (s *Server) loadEffectiveSettings(ctx context.Context) (*effectiveSettings, error) {
	apiToken, err := security.EnsureAPIToken(ctx, s.Store, s.Cfg)
	if err != nil {
		return nil, err
	}
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)
	growthEnabled, _ := s.Store.IsGrowthAutopilotEnabled(ctx, false)
	autolistCfg, alErr := s.Store.GetAutolistConfig(ctx)
	if alErr != nil {
		return nil, alErr
	}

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
	aiProxyURL := getOr("ai_proxy_url", s.Cfg.AIProxyURL)
	imageGenBaseURL := strings.TrimSpace(getOr("image_gen_base_url", ""))
	imageGenAPIKey := strings.TrimSpace(getOr("image_gen_api_key", ""))
	imageGenModel := strings.TrimSpace(getOr("image_gen_model", ""))
	imageGenProxyURL := strings.TrimSpace(getOr("image_gen_proxy_url", ""))
	imageOCREnabled := false
	if raw, found, _ := s.Store.GetSetting(ctx, "image_ocr_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			imageOCREnabled = true
		case "0", "false", "no", "off":
			imageOCREnabled = false
		}
	}
	imageOCRBaseURL := strings.TrimSpace(getOr("image_ocr_base_url", ""))
	imageOCRAPIKey := strings.TrimSpace(getOr("image_ocr_api_key", ""))
	imageOCRModel := strings.TrimSpace(getOr("image_ocr_model", ""))
	imageOCRProxyURL := strings.TrimSpace(getOr("image_ocr_proxy_url", ""))
	autolistAIImageFallbackEnabled := true
	if raw, found, _ := s.Store.GetSetting(ctx, "autolist_ai_image_fallback_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "no", "off":
			autolistAIImageFallbackEnabled = false
		case "1", "true", "yes", "on":
			autolistAIImageFallbackEnabled = true
		}
	}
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

	polishHours := "9,13,20"
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_hours", ""); found && strings.TrimSpace(raw) != "" {
		polishHours = strings.TrimSpace(raw)
	}
	polishDailyCap := 20
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_daily_cap", ""); found {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 1 && n <= 100 {
			polishDailyCap = n
		}
	}
	autoZombieRelistEnabled := true
	if raw, found, _ := s.Store.GetSetting(ctx, "auto_zombie_relist_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "no", "off":
			autoZombieRelistEnabled = false
		case "1", "true", "yes", "on":
			autoZombieRelistEnabled = true
		}
	}
	polishHeatmapEnabled := true
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_heatmap_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "no", "off":
			polishHeatmapEnabled = false
		case "1", "true", "yes", "on":
			polishHeatmapEnabled = true
		}
	}
	growthDailyEditCap := 3
	if raw, found, _ := s.Store.GetSetting(ctx, "growth_daily_edit_cap", ""); found {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 1 && n <= 20 {
			growthDailyEditCap = n
		}
	}
	publicBaseURL := strings.TrimRight(strings.TrimSpace(getOr("public_base_url", "")), "/")

	messageJitterEnabled := true
	if raw, found, _ := s.Store.GetSetting(ctx, "message_jitter_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "no", "off":
			messageJitterEnabled = false
		case "1", "true", "yes", "on":
			messageJitterEnabled = true
		}
	}

	fxRate := 7.25
	if raw, found, _ := s.Store.GetSetting(ctx, "fx_rate_usd_cny", ""); found {
		if parsed, convErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); convErr == nil && parsed > 0 {
			fxRate = parsed
		}
	}

	watchdogIntervalSec := 300
	if raw, found, _ := s.Store.GetSetting(ctx, "watchdog_interval_sec", ""); found {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 60 && n <= 86400 {
			watchdogIntervalSec = n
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

	confirmNudgeEnabled := true
	if raw, found, _ := s.Store.GetSetting(ctx, "confirm_nudge_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "no", "off":
			confirmNudgeEnabled = false
		case "1", "true", "yes", "on":
			confirmNudgeEnabled = true
		}
	}
	confirmNudgeHours := 24
	if raw, found, _ := s.Store.GetSetting(ctx, "confirm_nudge_hours", ""); found {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 1 && n <= 168 {
			confirmNudgeHours = n
		}
	}
	confirmNudgeText := strings.TrimSpace(getOr("confirm_nudge_text", ""))

	aiCSDebounceSec := 0
	if raw, found, _ := s.Store.GetSetting(ctx, "ai_cs_debounce_sec", ""); found {
		if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 0 {
			if n > 15 {
				n = 15
			}
			aiCSDebounceSec = n
		}
	}

	watchdogOOSStrategy := strings.TrimSpace(getOr("watchdog_oos_strategy", ""))
	watchdogHikePriceCNY := 999.0
	if raw, found, _ := s.Store.GetSetting(ctx, "watchdog_hike_price_cny", ""); found {
		if parsed, convErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); convErr == nil && parsed > 0 {
			watchdogHikePriceCNY = parsed
		}
	}

	cookieCloudEnabled := false
	if raw, found, _ := s.Store.GetSetting(ctx, "cookiecloud_enabled", ""); found {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "yes", "on":
			cookieCloudEnabled = true
		case "0", "false", "no", "off":
			cookieCloudEnabled = false
		}
	}
	cookieCloudURL := strings.TrimRight(strings.TrimSpace(getOr("cookiecloud_url", "")), "/")
	cookieCloudUUID := strings.TrimSpace(getOr("cookiecloud_uuid", ""))
	cookieCloudPassword := strings.TrimSpace(getOr("cookiecloud_password", ""))

	notifyActiveCount := 0
	notifyActiveChannels := []string{}
	if s.NotifySvc != nil {
		snap := s.NotifySvc.GetChannelsSnapshot(ctx)
		notifyActiveCount = snap.ActiveCount
		notifyActiveChannels = snap.ActiveChannels
	}

	return &effectiveSettings{
		AutomationEnabled:       autoEnabled,
		GrowthAutopilotEnabled:  growthEnabled,
		AutoZombieRelistEnabled: autoZombieRelistEnabled,
		PolishHeatmapEnabled:    polishHeatmapEnabled,
		GrowthDailyEditCap:      growthDailyEditCap,
		AutolistEnabled:         autolistCfg.Enabled,
		AutolistDailyCap:        autolistCfg.DailyCap,
		AutolistOnlineCap:       autolistCfg.OnlineCap,
		AutolistMinProfitCNY:    autolistCfg.MinProfitCNY,
		AutolistMinMarginPct:    autolistCfg.MinMarginPct,
		AutolistProbeAfterMin:   autolistCfg.ProbeAfterMin,
		RulesAutocleanEnabled:   autolistCfg.RulesAutocleanEnabled,
		RulesAutogenEnabled:     autolistCfg.RulesAutogenEnabled,
		RulesAutogenBatchCap:    autolistCfg.RulesAutogenBatchCap,
		RulesAutogenTotalCap:    autolistCfg.RulesAutogenTotalCap,
		MessageJitterEnabled:    messageJitterEnabled,
		FXRateUSDCNY:            fxRate,
		WatchdogIntervalSec:     watchdogIntervalSec,
		APIToken:                apiToken,
		APITokenSet:             strings.TrimSpace(apiToken) != "",
		MCPEndpoint:             "/mcp",
		AIBaseURL:               aiBaseURL,
		AIAPIKey:                aiAPIKey,
		AIAPIKeySet:             strings.TrimSpace(aiAPIKey) != "",
		AIModel:                 aiModel,
		AIProxyURL:              aiProxyURL,
		ImageGenBaseURL:                imageGenBaseURL,
		ImageGenAPIKey:                 imageGenAPIKey,
		ImageGenAPIKeySet:              strings.TrimSpace(imageGenAPIKey) != "",
		ImageGenModel:                  imageGenModel,
		ImageGenProxyURL:               imageGenProxyURL,
		ImageOCREnabled:                imageOCREnabled,
		ImageOCRBaseURL:                imageOCRBaseURL,
		ImageOCRAPIKey:                 imageOCRAPIKey,
		ImageOCRAPIKeySet:              strings.TrimSpace(imageOCRAPIKey) != "",
		ImageOCRModel:                  imageOCRModel,
		ImageOCRProxyURL:               imageOCRProxyURL,
		AutolistAIImageFallbackEnabled: autolistAIImageFallbackEnabled,
		AmapKey:                        amapKey,
		AmapKeySet:             strings.TrimSpace(amapKey) != "",
		NotifyWeComBotID:       botID,
		NotifyWeComSecret:      botSecret,
		NotifyWeComSecretSet:   strings.TrimSpace(botSecret) != "",
		NotifyWeComChatIDs:     chatIDs,
		NotifyWebhookURL:       webhookURL,
		NotifyWebhookURLSet:    strings.TrimSpace(webhookURL) != "",
		NotifyEvents:           notifyEvents,
		NotifyActiveCount:      notifyActiveCount,
		NotifyActiveChannels:   notifyActiveChannels,
		RateDefaultText:        rateDefault,
		PolishHour:             polishHour,
		PolishHours:            polishHours,
		PolishDailyCap:         polishDailyCap,
		PublicBaseURL:          publicBaseURL,
		ConfirmNudgeEnabled:    confirmNudgeEnabled,
		ConfirmNudgeHours:      confirmNudgeHours,
		ConfirmNudgeText:       confirmNudgeText,
		AICSDebounceSec:        aiCSDebounceSec,
		WatchdogOOSStrategy:    watchdogOOSStrategy,
		WatchdogHikePriceCNY:   watchdogHikePriceCNY,
		CookieCloudEnabled:     cookieCloudEnabled,
		CookieCloudURL:         cookieCloudURL,
		CookieCloudUUID:        cookieCloudUUID,
		CookieCloudPassword:    cookieCloudPassword,
		CookieCloudPasswordSet: cookieCloudPassword != "",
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

func maskAPIToken(tok string) string {
	t := strings.TrimSpace(tok)
	if t == "" {
		return ""
	}
	if len(t) <= 10 {
		return security.Mask
	}
	return t[:6] + security.Mask + t[len(t)-4:]
}

func redactURLSecrets(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return security.Mask
	}
	changed := false
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass || u.User.Username() != "" {
			u.User = url.UserPassword(security.Mask, security.Mask)
			changed = true
		}
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k, vals := range q {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "key") || strings.Contains(lk, "token") || strings.Contains(lk, "secret") ||
				strings.Contains(lk, "pass") || strings.Contains(lk, "sign") || strings.Contains(lk, "auth") {
				for i := range vals {
					if strings.TrimSpace(vals[i]) != "" {
						vals[i] = security.Mask
						changed = true
					}
				}
				q[k] = vals
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	// Bark / webhook path-embedded secrets (e.g. https://api.day.app/<device_key> or /hook/<token>)
	hostLower := strings.ToLower(u.Hostname())
	if strings.Contains(hostLower, "day.app") || strings.Contains(hostLower, "feishu.cn") || strings.Contains(hostLower, "larksuite.com") {
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) > 0 && segs[len(segs)-1] != "" {
			segs[len(segs)-1] = security.Mask
			u.Path = "/" + strings.Join(segs, "/")
			changed = true
		}
	}
	if !changed {
		return trimmed
	}
	return u.String()
}

func isRedactedPlaceholder(v string) bool {
	trimmed := strings.TrimSpace(v)
	return strings.Contains(trimmed, security.Mask) || strings.Contains(strings.ToUpper(trimmed), "%2A%2A%2A")
}

func (e *effectiveSettings) redactedForAPI(revealAPIToken bool) *effectiveSettings {
	if e == nil {
		return nil
	}
	cp := *e
	if !revealAPIToken && strings.TrimSpace(cp.APIToken) != "" {
		cp.APIToken = maskAPIToken(cp.APIToken)
		cp.APITokenMasked = true
	} else {
		cp.APITokenMasked = false
	}
	cp.NotifyWebhookURL = redactURLSecrets(cp.NotifyWebhookURL)
	cp.AIProxyURL = redactURLSecrets(cp.AIProxyURL)
	cp.ImageGenProxyURL = redactURLSecrets(cp.ImageGenProxyURL)
	cp.ImageOCRProxyURL = redactURLSecrets(cp.ImageOCRProxyURL)
	return &cp
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	eff, err := s.loadEffectiveSettings(r.Context())
	if err != nil {
		writeInternalError(w, r, "load settings", err)
		return
	}
	writeJSON(w, http.StatusOK, eff.redactedForAPI(false))
}

func (s *Server) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AutomationEnabled       *bool     `json:"automation_enabled"`
		GrowthAutopilotEnabled  *bool     `json:"growth_autopilot_enabled"`
		AutoZombieRelistEnabled *bool     `json:"auto_zombie_relist_enabled"`
		PolishHeatmapEnabled    *bool     `json:"polish_heatmap_enabled"`
		GrowthDailyEditCap      *int      `json:"growth_daily_edit_cap"`
		AutolistEnabled         *bool     `json:"autolist_enabled"`
		AutolistDailyCap        *int      `json:"autolist_daily_cap"`
		AutolistOnlineCap       *int      `json:"autolist_online_cap"`
		AutolistMinProfitCNY    *float64  `json:"autolist_min_profit_cny"`
		AutolistMinMarginPct    *float64  `json:"autolist_min_margin_pct"`
		AutolistProbeAfterMin   *int      `json:"autolist_probe_after_min"`
		RulesAutocleanEnabled   *bool     `json:"rules_autoclean_enabled"`
		RulesAutogenEnabled     *bool     `json:"rules_autogen_enabled"`
		RulesAutogenBatchCap    *int      `json:"rules_autogen_batch_cap"`
		RulesAutogenTotalCap    *int      `json:"rules_autogen_total_cap"`
		MessageJitterEnabled    *bool     `json:"message_jitter_enabled"`
		FXRateUSDCNY            *float64  `json:"fx_rate_usd_cny"`
		WatchdogIntervalSec     *int      `json:"watchdog_interval_sec"`
		RegenerateAPIToken      bool      `json:"regenerate_api_token"`
		AIBaseURL               *string   `json:"ai_base_url"`
		AIAPIKey                *string   `json:"ai_api_key"`
		ClearAIAPIKey           bool      `json:"clear_ai_api_key"`
		AIModel                 *string   `json:"ai_model"`
		AIProxyURL              *string   `json:"ai_proxy_url"`
		ImageGenBaseURL                *string   `json:"image_gen_base_url"`
		ImageGenAPIKey                 *string   `json:"image_gen_api_key"`
		ClearImageGenAPIKey            bool      `json:"clear_image_gen_api_key"`
		ImageGenModel                  *string   `json:"image_gen_model"`
		ImageGenProxyURL               *string   `json:"image_gen_proxy_url"`
		ImageOCREnabled                *bool     `json:"image_ocr_enabled"`
		ImageOCRBaseURL                *string   `json:"image_ocr_base_url"`
		ImageOCRAPIKey                 *string   `json:"image_ocr_api_key"`
		ClearImageOCRAPIKey            bool      `json:"clear_image_ocr_api_key"`
		ImageOCRModel                  *string   `json:"image_ocr_model"`
		ImageOCRProxyURL               *string   `json:"image_ocr_proxy_url"`
		AutolistAIImageFallbackEnabled *bool     `json:"autolist_ai_image_fallback_enabled"`
		AmapKey                        *string   `json:"amap_key"`
		NotifyWeComBotID     *string   `json:"notify_wecom_bot_id"`
		NotifyWeComSecret    *string   `json:"notify_wecom_secret"`
		NotifyWeComChatIDs   *[]string `json:"notify_wecom_chat_ids"`
		NotifyWebhookURL     *string   `json:"notify_webhook_url"`
		NotifyEvents         *[]string `json:"notify_events"`
		RateDefaultText          *string   `json:"rate_default_text"`
		PolishHour               *int      `json:"polish_hour"`
		PolishHours              *string   `json:"polish_hours"`
		PolishDailyCap           *int      `json:"polish_daily_cap"`
		PublicBaseURL            *string   `json:"public_base_url"`
		ConfirmNudgeEnabled      *bool     `json:"confirm_nudge_enabled"`
		ConfirmNudgeHours        *int      `json:"confirm_nudge_hours"`
		ConfirmNudgeText         *string   `json:"confirm_nudge_text"`
		AICSDebounceSec          *int      `json:"ai_cs_debounce_sec"`
		WatchdogOOSStrategy      *string   `json:"watchdog_oos_strategy"`
		WatchdogHikePriceCNY     *float64  `json:"watchdog_hike_price_cny"`
		CookieCloudEnabled       *bool     `json:"cookiecloud_enabled"`
		CookieCloudURL           *string   `json:"cookiecloud_url"`
		CookieCloudUUID          *string   `json:"cookiecloud_uuid"`
		CookieCloudPassword      *string   `json:"cookiecloud_password"`
		ClearCookieCloudPassword bool      `json:"clear_cookiecloud_password"`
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
		if s.ConnMgr != nil {
			enableNow := *body.AutomationEnabled
			go func() {
				if enableNow {
					_ = s.ConnMgr.StartAll(context.Background())
				} else {
					s.ConnMgr.StopAll(context.Background())
				}
			}()
		}
	}
	if body.GrowthAutopilotEnabled != nil {
		val := "false"
		if *body.GrowthAutopilotEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "growth_autopilot_enabled", val)
	}
	if body.AutoZombieRelistEnabled != nil {
		val := "false"
		if *body.AutoZombieRelistEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "auto_zombie_relist_enabled", val)
	}
	if body.PolishHeatmapEnabled != nil {
		val := "false"
		if *body.PolishHeatmapEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "polish_heatmap_enabled", val)
	}
	if body.GrowthDailyEditCap != nil {
		if *body.GrowthDailyEditCap < 1 || *body.GrowthDailyEditCap > 20 {
			writeError(w, http.StatusBadRequest, "growth_daily_edit_cap 必须在 1~20 之间")
			return
		}
		_ = s.Store.SetSetting(ctx, "growth_daily_edit_cap", strconv.Itoa(*body.GrowthDailyEditCap))
	}
	if body.AutolistEnabled != nil {
		val := "false"
		if *body.AutolistEnabled {
			val = "true"
		}
		if err := s.Store.SetSetting(ctx, "autolist_enabled", val); err != nil {
			writeInternalError(w, r, "save autolist_enabled", err)
			return
		}
		if *body.AutolistEnabled {
			if err := s.Store.SetSetting(ctx, "autolist_paused_reason", ""); err != nil {
				writeInternalError(w, r, "clear autolist_paused_reason", err)
				return
			}
		}
	}
	if body.AutolistDailyCap != nil {
		if *body.AutolistDailyCap < 1 || *body.AutolistDailyCap > 25 {
			writeError(w, http.StatusBadRequest, "autolist_daily_cap 必须在 1~25 之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "autolist_daily_cap", strconv.Itoa(*body.AutolistDailyCap)); err != nil {
			writeInternalError(w, r, "save autolist_daily_cap", err)
			return
		}
	}
	if body.AutolistOnlineCap != nil {
		if *body.AutolistOnlineCap < 1 || *body.AutolistOnlineCap > 50 {
			writeError(w, http.StatusBadRequest, "autolist_online_cap 必须在 1~50 之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "autolist_online_cap", strconv.Itoa(*body.AutolistOnlineCap)); err != nil {
			writeInternalError(w, r, "save autolist_online_cap", err)
			return
		}
	}
	if body.AutolistMinProfitCNY != nil {
		if *body.AutolistMinProfitCNY < 0 || *body.AutolistMinProfitCNY > 10000 {
			writeError(w, http.StatusBadRequest, "autolist_min_profit_cny 必须在 0~10000 之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "autolist_min_profit_cny", strconv.FormatFloat(*body.AutolistMinProfitCNY, 'f', -1, 64)); err != nil {
			writeInternalError(w, r, "save autolist_min_profit_cny", err)
			return
		}
	}
	if body.AutolistMinMarginPct != nil {
		if *body.AutolistMinMarginPct < 0 || *body.AutolistMinMarginPct > 95 {
			writeError(w, http.StatusBadRequest, "autolist_min_margin_pct 必须在 0~95 之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "autolist_min_margin_pct", strconv.FormatFloat(*body.AutolistMinMarginPct, 'f', -1, 64)); err != nil {
			writeInternalError(w, r, "save autolist_min_margin_pct", err)
			return
		}
	}
	if body.AutolistProbeAfterMin != nil {
		if *body.AutolistProbeAfterMin < 5 || *body.AutolistProbeAfterMin > 1440 {
			writeError(w, http.StatusBadRequest, "autolist_probe_after_min 必须在 5~1440 分钟之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "autolist_probe_after_min", strconv.Itoa(*body.AutolistProbeAfterMin)); err != nil {
			writeInternalError(w, r, "save autolist_probe_after_min", err)
			return
		}
	}
	if body.RulesAutocleanEnabled != nil {
		val := "false"
		if *body.RulesAutocleanEnabled {
			val = "true"
		}
		if err := s.Store.SetSetting(ctx, "rules_autoclean_enabled", val); err != nil {
			writeInternalError(w, r, "save rules_autoclean_enabled", err)
			return
		}
	}
	if body.RulesAutogenEnabled != nil {
		val := "false"
		if *body.RulesAutogenEnabled {
			val = "true"
		}
		if err := s.Store.SetSetting(ctx, "rules_autogen_enabled", val); err != nil {
			writeInternalError(w, r, "save rules_autogen_enabled", err)
			return
		}
	}
	if body.RulesAutogenBatchCap != nil {
		if *body.RulesAutogenBatchCap < 1 || *body.RulesAutogenBatchCap > 100 {
			writeError(w, http.StatusBadRequest, "rules_autogen_batch_cap 必须在 1~100 之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "rules_autogen_batch_cap", strconv.Itoa(*body.RulesAutogenBatchCap)); err != nil {
			writeInternalError(w, r, "save rules_autogen_batch_cap", err)
			return
		}
	}
	if body.RulesAutogenTotalCap != nil {
		if *body.RulesAutogenTotalCap < 1 || *body.RulesAutogenTotalCap > 2000 {
			writeError(w, http.StatusBadRequest, "rules_autogen_total_cap 必须在 1~2000 之间")
			return
		}
		if err := s.Store.SetSetting(ctx, "rules_autogen_total_cap", strconv.Itoa(*body.RulesAutogenTotalCap)); err != nil {
			writeInternalError(w, r, "save rules_autogen_total_cap", err)
			return
		}
	}
	if body.PolishDailyCap != nil {
		n := *body.PolishDailyCap
		if n < 1 {
			n = 1
		}
		if n > 100 {
			n = 100
		}
		_ = s.Store.SetSetting(ctx, "polish_daily_cap", strconv.Itoa(n))
	}
	if body.MessageJitterEnabled != nil {
		val := "false"
		if *body.MessageJitterEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "message_jitter_enabled", val)
	}
	if body.FXRateUSDCNY != nil {
		if *body.FXRateUSDCNY <= 0 || *body.FXRateUSDCNY > 100 {
			writeError(w, http.StatusBadRequest, "fx_rate_usd_cny 必须在 0~100 之间")
			return
		}
		_ = s.Store.SetSetting(ctx, "fx_rate_usd_cny", strconv.FormatFloat(*body.FXRateUSDCNY, 'f', -1, 64))
	}
	if body.WatchdogIntervalSec != nil {
		if *body.WatchdogIntervalSec < 60 || *body.WatchdogIntervalSec > 86400 {
			writeError(w, http.StatusBadRequest, "watchdog_interval_sec 必须在 60~86400 秒之间")
			return
		}
		_ = s.Store.SetSetting(ctx, "watchdog_interval_sec", strconv.Itoa(*body.WatchdogIntervalSec))
		s.watchdogMu.Lock()
		s.watchdogState.IntervalSec = *body.WatchdogIntervalSec
		s.watchdogMu.Unlock()
	}
	if body.RegenerateAPIToken {
		_, _ = security.RegenerateAPIToken(ctx, s.Store)
	}
	if body.AIBaseURL != nil {
		_ = s.Store.SetSetting(ctx, "ai_base_url", strings.TrimSpace(*body.AIBaseURL))
	}
	if body.ClearAIAPIKey {
		_ = s.Store.SetSetting(ctx, "ai_api_key", "")
	} else if body.AIAPIKey != nil && strings.TrimSpace(*body.AIAPIKey) != "" && !isRedactedPlaceholder(*body.AIAPIKey) {
		_ = s.Store.SetSetting(ctx, "ai_api_key", strings.TrimSpace(*body.AIAPIKey))
	}
	if body.AIModel != nil {
		_ = s.Store.SetSetting(ctx, "ai_model", strings.TrimSpace(*body.AIModel))
	}
	if body.AIProxyURL != nil && !isRedactedPlaceholder(*body.AIProxyURL) {
		_ = s.Store.SetSetting(ctx, "ai_proxy_url", strings.TrimSpace(*body.AIProxyURL))
	}
	if body.ImageGenBaseURL != nil {
		_ = s.Store.SetSetting(ctx, "image_gen_base_url", strings.TrimSpace(*body.ImageGenBaseURL))
	}
	if body.ClearImageGenAPIKey {
		_ = s.Store.SetSetting(ctx, "image_gen_api_key", "")
	} else if body.ImageGenAPIKey != nil && strings.TrimSpace(*body.ImageGenAPIKey) != "" && !isRedactedPlaceholder(*body.ImageGenAPIKey) {
		_ = s.Store.SetSetting(ctx, "image_gen_api_key", strings.TrimSpace(*body.ImageGenAPIKey))
	}
	if body.ImageGenModel != nil {
		_ = s.Store.SetSetting(ctx, "image_gen_model", strings.TrimSpace(*body.ImageGenModel))
	}
	if body.ImageGenProxyURL != nil && !isRedactedPlaceholder(*body.ImageGenProxyURL) {
		_ = s.Store.SetSetting(ctx, "image_gen_proxy_url", strings.TrimSpace(*body.ImageGenProxyURL))
	}
	if body.ImageOCREnabled != nil {
		val := "false"
		if *body.ImageOCREnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "image_ocr_enabled", val)
	}
	if body.ImageOCRBaseURL != nil {
		_ = s.Store.SetSetting(ctx, "image_ocr_base_url", strings.TrimSpace(*body.ImageOCRBaseURL))
	}
	if body.ClearImageOCRAPIKey {
		_ = s.Store.SetSetting(ctx, "image_ocr_api_key", "")
	} else if body.ImageOCRAPIKey != nil && strings.TrimSpace(*body.ImageOCRAPIKey) != "" && !isRedactedPlaceholder(*body.ImageOCRAPIKey) {
		_ = s.Store.SetSetting(ctx, "image_ocr_api_key", strings.TrimSpace(*body.ImageOCRAPIKey))
	}
	if body.ImageOCRModel != nil {
		_ = s.Store.SetSetting(ctx, "image_ocr_model", strings.TrimSpace(*body.ImageOCRModel))
	}
	if body.ImageOCRProxyURL != nil && !isRedactedPlaceholder(*body.ImageOCRProxyURL) {
		_ = s.Store.SetSetting(ctx, "image_ocr_proxy_url", strings.TrimSpace(*body.ImageOCRProxyURL))
	}
	if body.AutolistAIImageFallbackEnabled != nil {
		val := "false"
		if *body.AutolistAIImageFallbackEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "autolist_ai_image_fallback_enabled", val)
	}
	if body.AmapKey != nil && !isRedactedPlaceholder(*body.AmapKey) {
		_ = s.Store.SetSetting(ctx, "amap_key", strings.TrimSpace(*body.AmapKey))
	}
	if body.NotifyWeComBotID != nil {
		_ = s.Store.SetSetting(ctx, "notify_wecom_bot_id", strings.TrimSpace(*body.NotifyWeComBotID))
	}
	if body.NotifyWeComSecret != nil && !isRedactedPlaceholder(*body.NotifyWeComSecret) {
		_ = s.Store.SetSetting(ctx, "notify_wecom_secret", strings.TrimSpace(*body.NotifyWeComSecret))
	}
	if body.NotifyWeComChatIDs != nil {
		raw, _ := json.Marshal(*body.NotifyWeComChatIDs)
		_ = s.Store.SetSetting(ctx, "notify_wecom_chat_ids", string(raw))
	}
	if body.NotifyWebhookURL != nil && !isRedactedPlaceholder(*body.NotifyWebhookURL) {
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
	if body.PolishHours != nil {
		trimmed := strings.TrimSpace(*body.PolishHours)
		if trimmed == "" {
			_ = s.Store.SetSetting(ctx, "polish_hours", "9,13,20")
		} else {
			parts := strings.Split(trimmed, ",")
			normalized := make([]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				h, convErr := strconv.Atoi(p)
				if convErr != nil || h < 0 || h > 23 {
					writeError(w, http.StatusBadRequest, "polish_hours 必须是逗号分隔的 0-23 小时数，例如 9,13,20")
					return
				}
				normalized = append(normalized, strconv.Itoa(h))
			}
			if len(normalized) == 0 {
				normalized = []string{"9", "13", "20"}
			}
			_ = s.Store.SetSetting(ctx, "polish_hours", strings.Join(normalized, ","))
		}
	}
	if body.PublicBaseURL != nil {
		cleaned := strings.TrimRight(strings.TrimSpace(*body.PublicBaseURL), "/")
		_ = s.Store.SetSetting(ctx, "public_base_url", cleaned)
	}
	if body.ConfirmNudgeEnabled != nil {
		val := "false"
		if *body.ConfirmNudgeEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "confirm_nudge_enabled", val)
	}
	if body.ConfirmNudgeHours != nil {
		if *body.ConfirmNudgeHours < 1 || *body.ConfirmNudgeHours > 168 {
			writeError(w, http.StatusBadRequest, "confirm_nudge_hours 必须在 1~168 小时之间")
			return
		}
		_ = s.Store.SetSetting(ctx, "confirm_nudge_hours", strconv.Itoa(*body.ConfirmNudgeHours))
	}
	if body.ConfirmNudgeText != nil {
		_ = s.Store.SetSetting(ctx, "confirm_nudge_text", strings.TrimSpace(*body.ConfirmNudgeText))
	}
	if body.AICSDebounceSec != nil {
		if *body.AICSDebounceSec < 0 || *body.AICSDebounceSec > 15 {
			writeError(w, http.StatusBadRequest, "ai_cs_debounce_sec 必须在 0~15 秒之间")
			return
		}
		_ = s.Store.SetSetting(ctx, "ai_cs_debounce_sec", strconv.Itoa(*body.AICSDebounceSec))
	}
	if body.WatchdogOOSStrategy != nil {
		st := strings.TrimSpace(*body.WatchdogOOSStrategy)
		switch st {
		case "", "price_hike", "downshelf", "alert_only":
			_ = s.Store.SetSetting(ctx, "watchdog_oos_strategy", st)
		default:
			writeError(w, http.StatusBadRequest, "watchdog_oos_strategy 必须为 price_hike / downshelf / alert_only 或空")
			return
		}
	}
	if body.WatchdogHikePriceCNY != nil {
		if *body.WatchdogHikePriceCNY <= 0 {
			writeError(w, http.StatusBadRequest, "watchdog_hike_price_cny 必须大于 0")
			return
		}
		_ = s.Store.SetSetting(ctx, "watchdog_hike_price_cny", strconv.FormatFloat(*body.WatchdogHikePriceCNY, 'f', -1, 64))
	}
	if body.CookieCloudEnabled != nil {
		val := "false"
		if *body.CookieCloudEnabled {
			val = "true"
		}
		_ = s.Store.SetSetting(ctx, "cookiecloud_enabled", val)
	}
	if body.CookieCloudURL != nil {
		cleaned := strings.TrimRight(strings.TrimSpace(*body.CookieCloudURL), "/")
		_ = s.Store.SetSetting(ctx, "cookiecloud_url", cleaned)
	}
	if body.CookieCloudUUID != nil {
		_ = s.Store.SetSetting(ctx, "cookiecloud_uuid", strings.TrimSpace(*body.CookieCloudUUID))
	}
	if body.ClearCookieCloudPassword {
		_ = s.Store.SetSetting(ctx, "cookiecloud_password", "")
	} else if body.CookieCloudPassword != nil && strings.TrimSpace(*body.CookieCloudPassword) != "" && !isRedactedPlaceholder(*body.CookieCloudPassword) {
		_ = s.Store.SetSetting(ctx, "cookiecloud_password", strings.TrimSpace(*body.CookieCloudPassword))
	}

	s.Store.InvalidateSettingsCache()
	s.invalidateReadCache()
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "settings.update", "更新系统设置")
	eff, err := s.loadEffectiveSettings(ctx)
	if err != nil {
		writeInternalError(w, r, "reload settings after patch", err)
		return
	}
	s.EmitEvent("settings.updated", map[string]any{
		"automation_enabled": eff.AutomationEnabled,
		"autolist_enabled":   eff.AutolistEnabled,
	})
	writeJSON(w, http.StatusOK, eff.redactedForAPI(body.RegenerateAPIToken))
}

func (s *Server) handleTestAIConnection(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AIBaseURL  *string `json:"ai_base_url"`
		AIAPIKey   *string `json:"ai_api_key"`
		AIModel    *string `json:"ai_model"`
		AIProxyURL *string `json:"ai_proxy_url"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	eff, err := s.loadEffectiveSettings(r.Context())
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	baseURL := strings.TrimSpace(eff.AIBaseURL)
	if body.AIBaseURL != nil && strings.TrimSpace(*body.AIBaseURL) != "" {
		baseURL = strings.TrimSpace(*body.AIBaseURL)
	}
	baseURL = xianyu.NormalizeAIBaseURL(baseURL)

	apiKey := strings.TrimSpace(eff.AIAPIKey)
	if body.AIAPIKey != nil && strings.TrimSpace(*body.AIAPIKey) != "" {
		apiKey = strings.TrimSpace(*body.AIAPIKey)
	}

	model := strings.TrimSpace(eff.AIModel)
	if body.AIModel != nil && strings.TrimSpace(*body.AIModel) != "" {
		model = strings.TrimSpace(*body.AIModel)
	}

	proxyURL := strings.TrimSpace(eff.AIProxyURL)
	if body.AIProxyURL != nil {
		proxyURL = strings.TrimSpace(*body.AIProxyURL)
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	start := time.Now()
	reply, callErr := xianyu.CallChatCompletion(callCtx, xianyu.AIConfig{
		BaseURL:  baseURL,
		APIKey:   apiKey,
		Model:    model,
		ProxyURL: proxyURL,
	}, []xianyu.LLMChatMessage{
		{Role: "user", Content: "请仅回复 OK"},
	}, 0, 32, false)
	latencyMs := time.Since(start).Milliseconds()

	if callErr != nil {
		msg := callErr.Error()
		if apiKey != "" {
			msg = strings.ReplaceAll(msg, apiKey, "[REDACTED]")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"model":      model,
			"base_url":   baseURL,
			"reply":      "",
			"latency_ms": latencyMs,
			"message":    msg,
		})
		return
	}

	if apiKey != "" {
		reply = strings.ReplaceAll(reply, apiKey, "[REDACTED]")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"model":      model,
		"base_url":   baseURL,
		"reply":      reply,
		"latency_ms": latencyMs,
		"message":    "连接成功",
	})
}

func (s *Server) handleListAIModels(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Purpose    *string `json:"purpose"`
		AIBaseURL  *string `json:"ai_base_url"`
		AIAPIKey   *string `json:"ai_api_key"`
		AIProxyURL *string `json:"ai_proxy_url"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	eff, err := s.loadEffectiveSettings(r.Context())
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	purpose := ""
	if body.Purpose != nil {
		purpose = strings.TrimSpace(*body.Purpose)
	}

	var baseURL, apiKey, proxyURL string
	if purpose == "image_gen" {
		rawBase := strings.TrimSpace(eff.ImageGenBaseURL)
		if body.AIBaseURL != nil && strings.TrimSpace(*body.AIBaseURL) != "" {
			rawBase = strings.TrimSpace(*body.AIBaseURL)
		} else if rawBase == "" {
			rawBase = strings.TrimSpace(eff.AIBaseURL)
		}
		baseURL = xianyu.NormalizeAIBaseURL(rawBase)

		normTextBase := xianyu.NormalizeAIBaseURL(strings.TrimSpace(eff.AIBaseURL))
		if body.AIAPIKey != nil && strings.TrimSpace(*body.AIAPIKey) != "" {
			apiKey = strings.TrimSpace(*body.AIAPIKey)
		} else if strings.TrimSpace(eff.ImageGenAPIKey) != "" {
			apiKey = strings.TrimSpace(eff.ImageGenAPIKey)
		} else if baseURL != "" && normTextBase != "" && strings.EqualFold(baseURL, normTextBase) {
			apiKey = strings.TrimSpace(eff.AIAPIKey)
		}

		if body.AIProxyURL != nil && strings.TrimSpace(*body.AIProxyURL) != "" {
			proxyURL = strings.TrimSpace(*body.AIProxyURL)
		} else if strings.TrimSpace(eff.ImageGenProxyURL) != "" {
			proxyURL = strings.TrimSpace(eff.ImageGenProxyURL)
		} else {
			proxyURL = strings.TrimSpace(eff.AIProxyURL)
		}
	} else {
		baseURL = strings.TrimSpace(eff.AIBaseURL)
		if body.AIBaseURL != nil && strings.TrimSpace(*body.AIBaseURL) != "" {
			baseURL = strings.TrimSpace(*body.AIBaseURL)
		}
		baseURL = xianyu.NormalizeAIBaseURL(baseURL)

		apiKey = strings.TrimSpace(eff.AIAPIKey)
		if body.AIAPIKey != nil && strings.TrimSpace(*body.AIAPIKey) != "" {
			apiKey = strings.TrimSpace(*body.AIAPIKey)
		}

		proxyURL = strings.TrimSpace(eff.AIProxyURL)
		if body.AIProxyURL != nil {
			proxyURL = strings.TrimSpace(*body.AIProxyURL)
		}
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	start := time.Now()
	models, listErr := xianyu.ListModels(callCtx, xianyu.AIConfig{
		BaseURL:  baseURL,
		APIKey:   apiKey,
		ProxyURL: proxyURL,
	})
	latencyMs := time.Since(start).Milliseconds()

	if listErr != nil {
		msg := listErr.Error()
		if apiKey != "" {
			msg = strings.ReplaceAll(msg, apiKey, "[REDACTED]")
		}
		if savedImgKey := strings.TrimSpace(eff.ImageGenAPIKey); savedImgKey != "" && savedImgKey != apiKey {
			msg = strings.ReplaceAll(msg, savedImgKey, "[REDACTED]")
		}
		if savedTextKey := strings.TrimSpace(eff.AIAPIKey); savedTextKey != "" && savedTextKey != apiKey {
			msg = strings.ReplaceAll(msg, savedTextKey, "[REDACTED]")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"base_url":   baseURL,
			"models":     []xianyu.AIModelInfo{},
			"count":      0,
			"latency_ms": latencyMs,
			"message":    msg,
		})
		return
	}
	if models == nil {
		models = []xianyu.AIModelInfo{}
	}
	msg := fmt.Sprintf("已拉取 %d 个可用模型", len(models))
	if len(models) == 0 {
		msg = "接口返回成功，但模型列表为空，可手动输入模型名称"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"base_url":   baseURL,
		"models":     models,
		"count":      len(models),
		"latency_ms": latencyMs,
		"message":    msg,
	})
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
	rows, err := s.Store.Reader().QueryContext(r.Context(), `
		SELECT id, actor, action, detail, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		writeInternalError(w, r, "api", err)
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

func (s *Server) handleNotificationLogs(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Store.Reader().QueryContext(r.Context(), `
		SELECT id, event, title, channel, success, detail, created_at
		FROM notification_logs
		ORDER BY id DESC
		LIMIT 50
	`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	type notifLogDTO struct {
		ID        int64  `json:"id"`
		Event     string `json:"event"`
		Title     string `json:"title"`
		Channel   string `json:"channel"`
		Success   bool   `json:"success"`
		Detail    string `json:"detail"`
		CreatedAt string `json:"created_at"`
	}
	out := []notifLogDTO{}
	for rows.Next() {
		var (
			item    notifLogDTO
			succInt int
		)
		if rows.Scan(&item.ID, &item.Event, &item.Title, &item.Channel, &succInt, &item.Detail, &item.CreatedAt) == nil {
			item.Success = succInt != 0
			out = append(out, item)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
