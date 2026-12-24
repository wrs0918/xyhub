package xianyu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
)

const (
	ExtAgentProtocolWebhookV1 = "webhook_v1"
	ExtAgentProtocolDify      = "dify"
	ExtAgentProtocolFastGPT   = "fastgpt"
)

// ExtAgentConfig configures external agent / Dify / FastGPT reply delegation.
// Referenced from Christ9038/Ydisks-Xianyu-Helper (Apache-2.0) protocol contracts.
type ExtAgentConfig struct {
	Enabled        bool         `json:"enabled"`
	Protocol       string       `json:"protocol"` // webhook_v1 | dify | fastgpt
	BaseURL        string       `json:"base_url"`
	APIKey         string       `json:"-"`
	TimeoutSec     int          `json:"timeout_sec"`
	PassOrderStage bool         `json:"pass_order_stage"`
	HTTPClient     *http.Client `json:"-"`
}

// ExtAgentRequest represents one buyer turn forwarded to an external Agent.
type ExtAgentRequest struct {
	AccountDBID    int64
	ConversationID string
	BuyerID        string
	BuyerNick      string
	ItemID         string
	ItemTitle      string
	ItemPriceCNY   float64
	OrderStage     string
	Text           string
}

// ExtAgentResult reports whether the external Agent handled the turn.
type ExtAgentResult struct {
	Handled        bool   `json:"handled"`
	ReplyText      string `json:"reply_text,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
}

var difyConversationCache sync.Map // map[string]string (sessionKey -> dify conversation_id)

// ExternalAgentSessionKey derives a deterministic non-PII session identifier for Dify/FastGPT.
func ExternalAgentSessionKey(accountDBID int64, convID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", accountDBID, strings.TrimSpace(convID))))
	return hex.EncodeToString(sum[:16])
}

// LoadExtAgentConfig loads ext_agent_* settings from DB (decrypting ext_agent_api_key).
func LoadExtAgentConfig(ctx context.Context, store *db.Store) ExtAgentConfig {
	cfg := ExtAgentConfig{
		Protocol:   ExtAgentProtocolWebhookV1,
		TimeoutSec: 20,
	}
	if store == nil || store.DB == nil {
		return cfg
	}
	if raw, found, _ := store.GetSetting(ctx, "ext_agent_enabled", ""); found {
		v := strings.ToLower(strings.TrimSpace(raw))
		cfg.Enabled = v == "true" || v == "1" || v == "yes" || v == "on"
	}
	if raw, found, _ := store.GetSetting(ctx, "ext_agent_protocol", ""); found {
		p := strings.ToLower(strings.TrimSpace(raw))
		switch p {
		case ExtAgentProtocolDify, ExtAgentProtocolFastGPT, ExtAgentProtocolWebhookV1:
			cfg.Protocol = p
		}
	}
	if raw, found, _ := store.GetSetting(ctx, "ext_agent_base_url", ""); found {
		cfg.BaseURL = strings.TrimSpace(raw)
	}
	if raw, found, _ := store.GetSetting(ctx, "ext_agent_api_key", ""); found {
		if plain, err := store.OpenSecret(raw); err == nil {
			cfg.APIKey = strings.TrimSpace(plain)
		}
	}
	if raw, found, _ := store.GetSetting(ctx, "ext_agent_timeout_sec", ""); found {
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &n); err == nil && n >= 3 && n <= 60 {
			cfg.TimeoutSec = n
		}
	}
	if raw, found, _ := store.GetSetting(ctx, "ext_agent_pass_order_stage", ""); found {
		v := strings.ToLower(strings.TrimSpace(raw))
		cfg.PassOrderStage = v == "true" || v == "1" || v == "yes" || v == "on"
	}
	return cfg
}

// CallExternalAgent forwards one buyer turn to the configured webhook_v1, Dify, or FastGPT endpoint.
func CallExternalAgent(ctx context.Context, cfg ExtAgentConfig, req ExtAgentRequest) (ExtAgentResult, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return ExtAgentResult{}, errors.New("外部 Agent 地址未配置")
	}
	proto := strings.ToLower(strings.TrimSpace(cfg.Protocol))
	if proto == "" {
		proto = ExtAgentProtocolWebhookV1
	}

	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout < 3*time.Second || timeout > 60*time.Second {
		timeout = 20 * time.Second
	}
	allowPrivate := cfg.HTTPClient != nil
	validatedBase, err := security.ValidateURL(ctx, base, security.SSRFOptions{
		AllowPrivate: allowPrivate,
		ResolveDNS:   !allowPrivate,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		return ExtAgentResult{}, fmt.Errorf("外部 Agent 地址未通过安全校验: %w", err)
	}
	base = strings.TrimRight(validatedBase, "/")

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	sessionKey := ExternalAgentSessionKey(req.AccountDBID, req.ConversationID)
	vars := map[string]any{}
	if req.ItemID != "" {
		vars["item_id"] = req.ItemID
	}
	if req.ItemTitle != "" {
		vars["item_title"] = req.ItemTitle
	}
	if req.ItemPriceCNY > 0 {
		vars["item_price"] = fmt.Sprintf("%.2f", req.ItemPriceCNY)
	}
	if cfg.PassOrderStage && req.OrderStage != "" {
		vars["order_stage"] = req.OrderStage
	}

	switch proto {
	case ExtAgentProtocolDify:
		return callDifyAgent(ctx, client, base, cfg.APIKey, sessionKey, vars, req.Text)
	case ExtAgentProtocolFastGPT:
		return callFastGPTAgent(ctx, client, base, cfg.APIKey, sessionKey, vars, req.Text)
	default:
		return callWebhookV1Agent(ctx, client, base, cfg.APIKey, sessionKey, req, cfg.PassOrderStage)
	}
}

func resolveDifyEndpoint(base string) string {
	if strings.HasSuffix(base, "/chat-messages") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat-messages"
	}
	return base + "/v1/chat-messages"
}

func callDifyAgent(ctx context.Context, client *http.Client, base, apiKey, sessionKey string, inputs map[string]any, query string) (ExtAgentResult, error) {
	endpoint := resolveDifyEndpoint(base)
	cacheKey := base + "|" + sessionKey
	storedCID, _ := difyConversationCache.Load(cacheKey)
	convID, _ := storedCID.(string)

	send := func(cid string) (int, []byte, error) {
		payload := map[string]any{
			"inputs":          inputs,
			"query":           query,
			"response_mode":   "blocking",
			"user":            sessionKey,
			"conversation_id": cid,
		}
		b, _ := json.Marshal(payload)
		hReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
		if err != nil {
			return 0, nil, err
		}
		hReq.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			hReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(hReq)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, raw, err
	}

	code, raw, err := send(convID)
	if err != nil {
		return ExtAgentResult{}, err
	}
	if (code == http.StatusNotFound || strings.Contains(strings.ToLower(string(raw)), "not_found")) && convID != "" {
		difyConversationCache.Delete(cacheKey)
		code, raw, err = send("")
		if err != nil {
			return ExtAgentResult{}, err
		}
	}
	if code < 200 || code >= 300 {
		return ExtAgentResult{}, fmt.Errorf("Dify 返回 HTTP %d", code)
	}
	var parsed struct {
		Answer         string `json:"answer"`
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExtAgentResult{}, fmt.Errorf("解析 Dify 响应失败: %w", err)
	}
	if strings.TrimSpace(parsed.ConversationID) != "" {
		difyConversationCache.Store(cacheKey, strings.TrimSpace(parsed.ConversationID))
	}
	ans := strings.TrimSpace(parsed.Answer)
	return ExtAgentResult{Handled: ans != "", ReplyText: ans, ConversationID: parsed.ConversationID}, nil
}

func resolveFastGPTEndpoint(base string) string {
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/api/v1") {
		return base + "/chat/completions"
	}
	if strings.HasSuffix(base, "/api") {
		return base + "/v1/chat/completions"
	}
	return base + "/api/v1/chat/completions"
}

func callFastGPTAgent(ctx context.Context, client *http.Client, base, apiKey, sessionKey string, vars map[string]any, query string) (ExtAgentResult, error) {
	endpoint := resolveFastGPTEndpoint(base)
	payload := map[string]any{
		"chatId":    sessionKey,
		"stream":    false,
		"detail":    false,
		"variables": vars,
		"messages": []map[string]any{
			{"role": "user", "content": query},
		},
	}
	b, _ := json.Marshal(payload)
	hReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return ExtAgentResult{}, err
	}
	hReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		hReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(hReq)
	if err != nil {
		return ExtAgentResult{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ExtAgentResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExtAgentResult{}, fmt.Errorf("FastGPT 返回 HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExtAgentResult{}, fmt.Errorf("解析 FastGPT 响应失败: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return ExtAgentResult{Handled: false}, nil
	}
	ans := strings.TrimSpace(parsed.Choices[0].Message.Content)
	return ExtAgentResult{Handled: ans != "", ReplyText: ans}, nil
}

func callWebhookV1Agent(ctx context.Context, client *http.Client, endpoint, apiKey, sessionKey string, req ExtAgentRequest, passStage bool) (ExtAgentResult, error) {
	payload := map[string]any{
		"account_id":      req.AccountDBID,
		"conversation_id": req.ConversationID,
		"session_key":     sessionKey,
		"buyer_id":        req.BuyerID,
		"buyer_nick":      req.BuyerNick,
		"item_id":         req.ItemID,
		"item_title":      req.ItemTitle,
		"item_price":      req.ItemPriceCNY,
		"text":            req.Text,
	}
	if passStage && req.OrderStage != "" {
		payload["order_stage"] = req.OrderStage
	}
	b, _ := json.Marshal(payload)
	hReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return ExtAgentResult{}, err
	}
	hReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		hReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(hReq)
	if err != nil {
		return ExtAgentResult{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ExtAgentResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExtAgentResult{}, fmt.Errorf("Webhook Agent 返回 HTTP %d", resp.StatusCode)
	}
	var out struct {
		Handled   bool   `json:"handled"`
		ReplyText string `json:"reply_text"`
		Reply     string `json:"reply"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return ExtAgentResult{}, fmt.Errorf("解析 Webhook Agent 响应失败: %w", err)
	}
	text := strings.TrimSpace(firstNonEmpty(out.ReplyText, out.Reply))
	return ExtAgentResult{Handled: out.Handled && text != "", ReplyText: text}, nil
}

// sanitizeExternalAgentReply applies compliance checks to an external Agent's reply
// so external workflows can never emit contact/off-platform solicitation words.
func sanitizeExternalAgentReply(ctx context.Context, store *db.Store, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	scanRes, err := compliance.ScanContentWithStore(ctx, store, "", trimmed)
	if err != nil {
		scanRes = compliance.ScanContent("", trimmed)
	}
	if scanRes.Verdict == compliance.VerdictBlock {
		return ""
	}
	if scanRes.Verdict == compliance.VerdictWarn && strings.TrimSpace(scanRes.SanitizedDescription) != "" {
		trimmed = strings.TrimSpace(scanRes.SanitizedDescription)
	}
	return security.Redact(trimmed)
}
