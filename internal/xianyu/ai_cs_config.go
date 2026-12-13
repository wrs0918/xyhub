package xianyu

import (
	"context"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

const (
	IntentHumanHandover = "human_handover"
	IntentRefundDispute = "refund_dispute"
	IntentBulkOrder     = "bulk_order"
	IntentBargain       = "bargain"
	IntentAvailability  = "availability"
	IntentProductQA     = "product_qa"

	defaultTakeoverPauseMinutes = 30
	defaultRateLimitPerMin      = 6
	defaultMaxDailyPerConv      = 30
	defaultMaxDailyGlobal       = 500
	defaultMaxConsecutiveAuto   = 8
	maxConversationHistoryTurns = 12
	maxKeywordRegexCacheEntries = 256
)

// AICSConfig holds runtime configuration for AI Smart Customer Service & Bargaining Guardrails.
type AICSConfig struct {
	AIEnabled            bool         `json:"ai_enabled"`
	AICSEnabled          bool         `json:"ai_cs_enabled"`
	BaseURL              string       `json:"ai_base_url"`
	APIKey               string       `json:"-"`
	APIKeySet            bool         `json:"ai_api_key_set"`
	Model                string       `json:"ai_model"`
	ProxyURL             string       `json:"ai_proxy_url"`
	SystemPrompt         string       `json:"ai_cs_system_prompt"`
	DefaultSystemPrompt  string       `json:"default_system_prompt"`
	MaxDiscountPct       float64      `json:"ai_cs_max_discount_pct"`
	TakeoverPauseMinutes int          `json:"ai_cs_takeover_pause_minutes"`
	RateLimitPerMin      int          `json:"ai_cs_rate_limit_per_min"`
	MaxDailyPerConv      int          `json:"ai_cs_max_daily_per_conv"`
	MaxDailyGlobal       int          `json:"ai_cs_max_daily_global"`
	MaxConsecutiveAuto   int          `json:"ai_cs_max_consecutive_auto"`
	HTTPClient           *http.Client `json:"-"`
}

// ToAIConfig converts AICSConfig into an OpenAI-compatible AIConfig.
func (c AICSConfig) ToAIConfig() AIConfig {
	return AIConfig{
		BaseURL:    c.BaseURL,
		APIKey:     c.APIKey,
		Model:      c.Model,
		ProxyURL:   c.ProxyURL,
		HTTPClient: c.HTTPClient,
	}
}

// AICSConfigPatch represents partial updates to AI CS settings via PUT/PATCH /api/ai-cs/config.
type AICSConfigPatch struct {
	AIEnabled            *bool    `json:"ai_enabled"`
	AICSEnabled          *bool    `json:"ai_cs_enabled"`
	BaseURL              *string  `json:"ai_base_url"`
	APIKey               *string  `json:"ai_api_key"`
	ClearAPIKey          bool     `json:"clear_ai_api_key"`
	Model                *string  `json:"ai_model"`
	ProxyURL             *string  `json:"ai_proxy_url"`
	SystemPrompt         *string  `json:"ai_cs_system_prompt"`
	MaxDiscountPct       *float64 `json:"ai_cs_max_discount_pct"`
	TakeoverPauseMinutes *int     `json:"ai_cs_takeover_pause_minutes"`
	RateLimitPerMin      *int     `json:"ai_cs_rate_limit_per_min"`
	MaxDailyPerConv      *int     `json:"ai_cs_max_daily_per_conv"`
	MaxDailyGlobal       *int     `json:"ai_cs_max_daily_global"`
	MaxConsecutiveAuto   *int     `json:"ai_cs_max_consecutive_auto"`
}

// LoadAICSConfig loads effective AI CS configuration from DB settings with env fallbacks.
func LoadAICSConfig(ctx context.Context, store *db.Store, fallback AIConfig) AICSConfig {
	cfg := AICSConfig{
		AIEnabled:            true,
		AICSEnabled:          false,
		BaseURL:              strings.TrimSpace(fallback.BaseURL),
		APIKey:               strings.TrimSpace(fallback.APIKey),
		Model:                strings.TrimSpace(fallback.Model),
		ProxyURL:             strings.TrimSpace(fallback.ProxyURL),
		SystemPrompt:         db.DefaultAICSSystemPrompt,
		DefaultSystemPrompt:  db.DefaultAICSSystemPrompt,
		MaxDiscountPct:       0,
		TakeoverPauseMinutes: defaultTakeoverPauseMinutes,
		RateLimitPerMin:      defaultRateLimitPerMin,
		MaxDailyPerConv:      defaultMaxDailyPerConv,
		MaxDailyGlobal:       defaultMaxDailyGlobal,
		MaxConsecutiveAuto:   defaultMaxConsecutiveAuto,
		HTTPClient:           fallback.HTTPClient,
	}
	if store == nil {
		cfg.APIKeySet = cfg.APIKey != ""
		return cfg
	}

	if v, found, _ := store.GetSetting(ctx, "ai_enabled", ""); found {
		cfg.AIEnabled = parseSettingBool(v, true)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_enabled", ""); found {
		cfg.AICSEnabled = parseSettingBool(v, false)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_base_url", ""); found && strings.TrimSpace(v) != "" {
		cfg.BaseURL = strings.TrimSpace(v)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_api_key", ""); found {
		cfg.APIKey = strings.TrimSpace(v)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_model", ""); found && strings.TrimSpace(v) != "" {
		cfg.Model = strings.TrimSpace(v)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_proxy_url", ""); found {
		cfg.ProxyURL = strings.TrimSpace(v)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_system_prompt", ""); found && strings.TrimSpace(v) != "" {
		cfg.SystemPrompt = strings.TrimSpace(v)
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_max_discount_pct", ""); found {
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			cfg.MaxDiscountPct = clampFloat(f, 0, 90)
		}
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_takeover_pause_minutes", ""); found {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			cfg.TakeoverPauseMinutes = clampInt(n, 0, 10080)
		}
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_rate_limit_per_min", ""); found {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.RateLimitPerMin = clampInt(n, 1, 60)
		}
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_max_daily_per_conv", ""); found {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.MaxDailyPerConv = clampInt(n, 1, 1000)
		}
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_max_daily_global", ""); found {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.MaxDailyGlobal = clampInt(n, 1, 50000)
		}
	}
	if v, found, _ := store.GetSetting(ctx, "ai_cs_max_consecutive_auto", ""); found {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.MaxConsecutiveAuto = clampInt(n, 1, 100)
		}
	}
	cfg.APIKeySet = cfg.APIKey != ""
	return cfg
}

// SaveAICSConfig persists non-nil fields from patch into DB settings.
func SaveAICSConfig(ctx context.Context, store *db.Store, patch AICSConfigPatch) error {
	if store == nil {
		return fmt.Errorf("database store is nil")
	}
	setBool := func(key string, b bool) error {
		if b {
			return store.SetSetting(ctx, key, "true")
		}
		return store.SetSetting(ctx, key, "false")
	}
	if patch.AIEnabled != nil {
		if err := setBool("ai_enabled", *patch.AIEnabled); err != nil {
			return err
		}
	}
	if patch.AICSEnabled != nil {
		if err := setBool("ai_cs_enabled", *patch.AICSEnabled); err != nil {
			return err
		}
	}
	if patch.BaseURL != nil {
		if err := store.SetSetting(ctx, "ai_base_url", strings.TrimSpace(*patch.BaseURL)); err != nil {
			return err
		}
	}
	if patch.ClearAPIKey {
		if err := store.SetSetting(ctx, "ai_api_key", ""); err != nil {
			return err
		}
	} else if patch.APIKey != nil && strings.TrimSpace(*patch.APIKey) != "" {
		if err := store.SetSetting(ctx, "ai_api_key", strings.TrimSpace(*patch.APIKey)); err != nil {
			return err
		}
	}
	if patch.Model != nil {
		if err := store.SetSetting(ctx, "ai_model", strings.TrimSpace(*patch.Model)); err != nil {
			return err
		}
	}
	if patch.ProxyURL != nil {
		if err := store.SetSetting(ctx, "ai_proxy_url", strings.TrimSpace(*patch.ProxyURL)); err != nil {
			return err
		}
	}
	if patch.SystemPrompt != nil {
		prompt := strings.TrimSpace(*patch.SystemPrompt)
		if prompt == "" {
			prompt = db.DefaultAICSSystemPrompt
		}
		if err := store.SetSetting(ctx, "ai_cs_system_prompt", truncateRunes(prompt, 4000)); err != nil {
			return err
		}
	}
	if patch.MaxDiscountPct != nil {
		pct := clampFloat(*patch.MaxDiscountPct, 0, 90)
		if err := store.SetSetting(ctx, "ai_cs_max_discount_pct", strconv.FormatFloat(pct, 'f', -1, 64)); err != nil {
			return err
		}
	}
	if patch.TakeoverPauseMinutes != nil {
		mins := clampInt(*patch.TakeoverPauseMinutes, 0, 10080)
		if err := store.SetSetting(ctx, "ai_cs_takeover_pause_minutes", strconv.Itoa(mins)); err != nil {
			return err
		}
	}
	if patch.RateLimitPerMin != nil {
		rl := clampInt(*patch.RateLimitPerMin, 1, 60)
		if err := store.SetSetting(ctx, "ai_cs_rate_limit_per_min", strconv.Itoa(rl)); err != nil {
			return err
		}
	}
	if patch.MaxDailyPerConv != nil {
		v := clampInt(*patch.MaxDailyPerConv, 1, 1000)
		if err := store.SetSetting(ctx, "ai_cs_max_daily_per_conv", strconv.Itoa(v)); err != nil {
			return err
		}
	}
	if patch.MaxDailyGlobal != nil {
		v := clampInt(*patch.MaxDailyGlobal, 1, 50000)
		if err := store.SetSetting(ctx, "ai_cs_max_daily_global", strconv.Itoa(v)); err != nil {
			return err
		}
	}
	if patch.MaxConsecutiveAuto != nil {
		v := clampInt(*patch.MaxConsecutiveAuto, 1, 100)
		if err := store.SetSetting(ctx, "ai_cs_max_consecutive_auto", strconv.Itoa(v)); err != nil {
			return err
		}
	}
	return nil
}

// LoadAICSTakeoverPauseMinutes returns the configured human-takeover auto-pause duration in minutes (default 30).
func LoadAICSTakeoverPauseMinutes(ctx context.Context, store *db.Store) int {
	if store == nil {
		return defaultTakeoverPauseMinutes
	}
	raw, found, err := store.GetSetting(ctx, "ai_cs_takeover_pause_minutes", "")
	if err != nil || !found {
		return defaultTakeoverPauseMinutes
	}
	n, convErr := strconv.Atoi(strings.TrimSpace(raw))
	if convErr != nil {
		return defaultTakeoverPauseMinutes
	}
	return clampInt(n, 0, 10080)
}

// ---------------------------------------------------------------------------
// Internal Value Helpers
// ---------------------------------------------------------------------------

func parseSettingBool(raw string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func containsAnySubstring(haystack string, needles []string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(haystack, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

var _ = unicode.IsDigit
