package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
)

const (
	defaultWebhookTimeout  = 15 * time.Second
	maxWebhookResponseBody = 256 * 1024
)

var reloginURLRegex = regexp.MustCompile(`https?://[^\s)\]"'<>]+/m/relogin[^\s)\]"'<>]*`)

// Service dispatches operational notifications over WeCom Smart Bot WebSocket
// and/or generic HTTP webhooks configured in DB settings.
type Service struct {
	Store           *db.Store
	HTTPClient      *http.Client
	WeComWSURL      string
	TelegramAPIBase string
	AllowPrivate    bool

	guardMu sync.Mutex
	guard   *AlertGuard

	wecomMu            sync.Mutex
	wecomActive        *wecomActiveConn
	wecomCheckInterval time.Duration // optional override for tests; defaults to 30s heartbeat / 15s idle poll
}

// NewService constructs a notification Service with sensible defaults.
func NewService(store *db.Store) *Service {
	return &Service{
		Store: store,
	}
}

func extractReloginURL(markdown string) string {
	return strings.TrimSpace(reloginURLRegex.FindString(markdown))
}

// BuildWebhookPayload formats the notification body for PushPlus, ServerChan,
// Telegram, WeCom, Feishu/Lark, DingTalk, Bark, or generic webhook receivers.
func BuildWebhookPayload(rawURL, event, title, markdown string) map[string]any {
	trimmedURL := strings.TrimSpace(rawURL)
	lower := strings.ToLower(trimmedURL)
	plain := strings.ReplaceAll(strings.ReplaceAll(markdown, "**", ""), "> ", "")

	switch {
	case strings.Contains(lower, "pushplus.plus"):
		tok := ""
		if u, err := url.Parse(trimmedURL); err == nil {
			tok = strings.TrimSpace(u.Query().Get("token"))
		}
		return map[string]any{
			"token":    tok,
			"title":    title,
			"content":  markdown,
			"template": "markdown",
		}
	case strings.Contains(lower, "sctapi.ftqq.com"):
		return map[string]any{
			"title": title,
			"desp":  markdown,
		}
	case strings.Contains(lower, "api.telegram.org"):
		chatID := ""
		if u, err := url.Parse(trimmedURL); err == nil {
			chatID = strings.TrimSpace(u.Query().Get("chat_id"))
		}
		return map[string]any{
			"chat_id": chatID,
			"text":    title + "\n\n" + plain,
		}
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
		p := map[string]any{
			"title": title,
			"body":  plain,
		}
		if event == "account_risk" || event == "order_refunding" || event == "fulfillment_failed" {
			p["level"] = "timeSensitive"
		}
		if reloginURL := extractReloginURL(markdown); reloginURL != "" {
			p["url"] = reloginURL
		}
		return p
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

	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBody))
	if readErr != nil && resp.StatusCode < 400 {
		slog.Warn("read notification webhook response body warning", "error", readErr)
	}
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
		if strings.Contains(strings.ToLower(urlStr), "api.telegram.org") {
			if okVal, exists := parsed["ok"]; exists {
				if b, isBool := okVal.(bool); isBool && !b {
					return false, security.Redact(fmt.Sprintf("Telegram 推送错误: %s", string(bodyBytes)), urlStr)
				}
			}
		}
		if strings.Contains(strings.ToLower(urlStr), "pushplus.plus") {
			if v, exists := parsed["code"]; exists && v != nil {
				if code, ok := toInt(v); ok && code != 200 {
					return false, security.Redact(fmt.Sprintf("PushPlus 推送错误: %s", string(bodyBytes)), urlStr)
				}
			}
		}
	}
	return true, "Webhook 推送成功"
}

func (s *Service) logDelivery(ctx context.Context, event, title, channel string, success bool, detail string) {
	if !success {
		slog.Warn("notification delivery failed", "channel", channel, "event", event, "title", title, "detail", detail)
	}
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return
	}
	successInt := 0
	if success {
		successInt = 1
	}
	if _, err := s.Store.DB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS notification_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event VARCHAR(40) NOT NULL DEFAULT '',
			title VARCHAR(200) NOT NULL DEFAULT '',
			channel VARCHAR(40) NOT NULL DEFAULT '',
			success INTEGER NOT NULL DEFAULT 0,
			detail TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		slog.Warn("ensure notification_logs table failed", "channel", channel, "event", event, "error", err)
		return
	}
	if _, err := s.Store.DB.ExecContext(ctx, `
		INSERT INTO notification_logs (event, title, channel, success, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, event, title, channel, successInt, detail, db.FormatUTCTime(db.NowUTC())); err != nil {
		slog.Warn("persist notification_logs failed", "channel", channel, "event", event, "error", err)
	}
}

// NotifyScope controls whether a notification dispatches externally or stays in-app only.
type NotifyScope int

const (
	// ScopeExternalAndInternal dispatches to all enabled external channels and logs to notification_logs.
	ScopeExternalAndInternal NotifyScope = iota
	// ScopeInternalOnly persists the notification to notification_logs (channel="in_app") without
	// invoking WeCom or any external webhook/email/push channel.
	ScopeInternalOnly
)

// SendInternalOnly records an in-app notification in `notification_logs` without calling
// WeCom or any external notification channel.
func (s *Service) SendInternalOnly(ctx context.Context, event, title, markdown string) (bool, string) {
	if s == nil || s.Store == nil {
		return false, "通知服务未绑定数据库"
	}
	plain := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(markdown, "**", ""), "> ", ""))
	if len([]rune(plain)) > 1000 {
		plain = string([]rune(plain)[:1000])
	}
	s.logDelivery(ctx, event, title, "in_app", true, plain)
	return true, "已记录站内通知（未推送外部渠道）"
}

// SendWithScope dispatches a notification according to scope.
func (s *Service) SendWithScope(ctx context.Context, scope NotifyScope, event, title, markdown string, force bool) (bool, string) {
	if scope == ScopeInternalOnly {
		return s.SendInternalOnly(ctx, event, title, markdown)
	}
	return s.Send(ctx, event, title, markdown, force)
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

	if event == "account_risk" {
		accountKey := extractAccountKeyFromMarkdown(markdown)
		if !force && !s.alertGuard().ShouldSend(accountKey) {
			return false, fmt.Sprintf("账号 %s 处于告警冷却期，已抑制重复推送", accountKey)
		}
		markdown = s.enrichAccountRiskMarkdown(ctx, accountKey, markdown)
	}

	if s.HasExplicitChannels(ctx) {
		return s.dispatchEnabledChannels(ctx, event, title, markdown)
	}

	var details []string
	anyOK := false

	botID, _, _ := s.Store.GetSetting(ctx, "notify_wecom_bot_id", "")
	botSecret, _, _ := s.Store.GetSetting(ctx, "notify_wecom_secret", "")
	chatIDsRaw, _, _ := s.Store.GetSetting(ctx, "notify_wecom_chat_ids", "")
	chatIDs := parseListSetting(chatIDsRaw)

	if strings.TrimSpace(botID) != "" && strings.TrimSpace(botSecret) != "" && len(chatIDs) > 0 {
		ok, msg := s.sendWeComViaActiveOrEphemeral(ctx, botID, botSecret, chatIDs, markdown)
		s.logDelivery(ctx, event, title, "wecom", ok, msg)
		anyOK = anyOK || ok
		details = append(details, msg)
	}

	webhookURL, _, _ := s.Store.GetSetting(ctx, "notify_webhook_url", "")
	if strings.TrimSpace(webhookURL) != "" {
		ok, msg := SendGenericWebhook(ctx, s.HTTPClient, webhookURL, event, title, markdown, s.AllowPrivate)
		s.logDelivery(ctx, event, title, "webhook", ok, msg)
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
		// Keep legacy "order_failed" and runtime "fulfillment_failed" mutually compatible.
		if (target == "fulfillment_failed" && item == "order_failed") ||
			(target == "order_failed" && item == "fulfillment_failed") {
			return true
		}
		// Route supplier low-balance alerts to users subscribed to low_stock or watchdog_alert as well.
		if target == "supplier_low_balance" &&
			(item == "low_stock" || item == "watchdog_alert") {
			return true
		}
	}
	return false
}
