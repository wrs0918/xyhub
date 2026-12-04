package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
)

const (
	defaultWebhookTimeout  = 15 * time.Second
	maxWebhookResponseBody = 256 * 1024
)

// Service dispatches operational notifications over WeCom Smart Bot WebSocket
// and/or generic HTTP webhooks configured in DB settings.
type Service struct {
	Store        *db.Store
	HTTPClient   *http.Client
	WeComWSURL   string
	AllowPrivate bool
}

// NewService constructs a notification Service with sensible defaults.
func NewService(store *db.Store) *Service {
	return &Service{
		Store: store,
	}
}

// BuildWebhookPayload formats the notification body for WeCom, Feishu/Lark,
// DingTalk, Bark, or generic webhook receivers.
func BuildWebhookPayload(rawURL, event, title, markdown string) map[string]any {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	plain := strings.ReplaceAll(strings.ReplaceAll(markdown, "**", ""), "> ", "")

	switch {
	case strings.Contains(lower, "open.feishu.cn") || strings.Contains(lower, "open.larksuite.com"):
		return map[string]any{
			"msg_type": "text",
			"content":  map[string]any{"text": title + "\n" + plain},
		}
	case strings.Contains(lower, "oapi.dingtalk.com"):
		return map[string]any{
			"msgtype":  "markdown",
			"markdown": map[string]any{"title": title, "text": markdown},
		}
	case strings.Contains(lower, "api.day.app") || strings.Contains(lower, "/bark/"):
		return map[string]any{
			"title": title,
			"body":  plain,
		}
	case strings.Contains(lower, "qyapi.weixin.qq.com"):
		return map[string]any{
			"msgtype":  "markdown",
			"markdown": map[string]any{"content": markdown},
		}
	default:
		return map[string]any{
			"event":    event,
			"title":    title,
			"content":  markdown,
			"text":     plain,
			"msgtype":  "markdown",
			"markdown": map[string]any{"content": markdown},
		}
	}
}

// SendGenericWebhook sends a notification payload to a generic HTTP webhook
// with SSRF validation, safe timeouts, and secret redaction.
func SendGenericWebhook(
	ctx context.Context,
	client *http.Client,
	webhookURL, event, title, markdown string,
	allowPrivate bool,
) (bool, string) {
	urlStr := strings.TrimSpace(webhookURL)
	if urlStr == "" {
		return false, "Webhook URL 未配置"
	}
	if _, err := security.ValidateURL(ctx, urlStr, security.SSRFOptions{
		AllowPrivate: allowPrivate,
		ResolveDNS:   client == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("Webhook 地址被拒绝: %v", err), urlStr)
	}

	httpClient := client
	if httpClient == nil {
		httpClient = security.NewSafeHTTPClient(defaultWebhookTimeout, allowPrivate)
	}

	payload := BuildWebhookPayload(urlStr, event, title, markdown)
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return false, "Webhook 报文序列化失败"
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultWebhookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, urlStr, bytes.NewReader(rawBody))
	if err != nil {
		return false, security.Redact(fmt.Sprintf("Webhook 请求构建失败: %v", err), urlStr)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("Webhook 请求失败: %v", err), urlStr)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBody))
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("Webhook 返回 HTTP %d", resp.StatusCode)
	}

	var parsed map[string]any
	if err := json.Unmarshal(bodyBytes, &parsed); err == nil && parsed != nil {
		if v, exists := parsed["errcode"]; exists && v != nil {
			if code, ok := toInt(v); ok && code != 0 {
				return false, security.Redact(fmt.Sprintf("Webhook 业务错误: %s", string(bodyBytes)), urlStr)
			}
			if s, ok := v.(string); ok && s != "" && s != "0" {
				return false, security.Redact(fmt.Sprintf("Webhook 业务错误: %s", string(bodyBytes)), urlStr)
			}
		}
	}
	return true, "Webhook 推送成功"
}

// Send dispatches an operational notification using DB-stored settings.
func (s *Service) Send(ctx context.Context, event, title, markdown string, force bool) (bool, string) {
	if s == nil || s.Store == nil {
		return false, "通知服务未绑定数据库"
	}

	if !force {
		rawEvents, found, _ := s.Store.GetSetting(ctx, "notify_events", "")
		if found {
			allowed := parseListSetting(rawEvents)
			if len(allowed) > 0 && !containsString(allowed, event) {
				return false, fmt.Sprintf("事件 %s 未勾选推送", event)
			}
		}
	}

	var details []string
	anyOK := false

	botID, _, _ := s.Store.GetSetting(ctx, "notify_wecom_bot_id", "")
	botSecret, _, _ := s.Store.GetSetting(ctx, "notify_wecom_secret", "")
	chatIDsRaw, _, _ := s.Store.GetSetting(ctx, "notify_wecom_chat_ids", "")
	chatIDs := parseListSetting(chatIDsRaw)

	if strings.TrimSpace(botID) != "" && strings.TrimSpace(botSecret) != "" && len(chatIDs) > 0 {
		ok, msg := SendWeComAIBot(ctx, WeComConfig{
			BotID:   botID,
			Secret:  botSecret,
			ChatIDs: chatIDs,
			WSURL:   s.WeComWSURL,
		}, markdown)
		anyOK = anyOK || ok
		details = append(details, msg)
	}

	webhookURL, _, _ := s.Store.GetSetting(ctx, "notify_webhook_url", "")
	if strings.TrimSpace(webhookURL) != "" {
		ok, msg := SendGenericWebhook(ctx, s.HTTPClient, webhookURL, event, title, markdown, s.AllowPrivate)
		anyOK = anyOK || ok
		details = append(details, msg)
	}

	if len(details) == 0 {
		return false, "未配置企业微信智能机器人或通知 Webhook URL"
	}
	return anyOK, strings.Join(details, "；")
}

func parseListSetting(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
			var out []string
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
	var out []string
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
