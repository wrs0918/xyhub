package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/security"
)

const SettingKeyNotifyChannels = "notify_channels_json"

// ChannelSpec defines static metadata for one supported notification channel.
type ChannelSpec struct {
	ID             string
	Label          string
	Category       string // "free" | "advanced"
	FreeNoRealname bool
	SecretField    string // e.g. "password", "secret", "bot_token"
	SecretSetField string // e.g. "password_set", "secret_set", "bot_token_set"
}

// ChannelRecord is the persisted per-channel state inside notify_channels_json.
type ChannelRecord struct {
	Enabled bool           `json:"enabled"`
	Config  map[string]any `json:"config"`
}

// ChannelView is the redacted API representation of a single notification channel.
type ChannelView struct {
	ID             string         `json:"id"`
	Label          string         `json:"label"`
	Category       string         `json:"category"`
	FreeNoRealname bool           `json:"free_no_realname"`
	Enabled        bool           `json:"enabled"`
	Configured     bool           `json:"configured"`
	Config         map[string]any `json:"config"`
}

// ChannelsSnapshot summarizes all 9 channels and currently active ones.
type ChannelsSnapshot struct {
	ActiveCount    int           `json:"active_count"`
	ActiveChannels []string      `json:"active_channels"`
	ActiveLabels   []string      `json:"active_labels"`
	Channels       []ChannelView `json:"channels"`
}

var channelCatalog = []ChannelSpec{
	{
		ID:             "email_smtp",
		Label:          "邮箱推送（QQ邮箱白嫖个人微信弹窗）",
		Category:       "free",
		FreeNoRealname: true,
		SecretField:    "password",
		SecretSetField: "password_set",
	},
	{
		ID:             "bark",
		Label:          "Bark（iPhone 免费锁屏强提醒）",
		Category:       "free",
		FreeNoRealname: true,
	},
	{
		ID:             "ntfy",
		Label:          "ntfy（安卓/苹果免注册免实名免费推送）",
		Category:       "free",
		FreeNoRealname: true,
	},
	{
		ID:             "feishu",
		Label:          "飞书群机器人（个人免费无限推）",
		Category:       "free",
		FreeNoRealname: true,
		SecretField:    "secret",
		SecretSetField: "secret_set",
	},
	{
		ID:             "dingtalk",
		Label:          "钉钉群机器人（个人免费无限推·自动加签）",
		Category:       "free",
		FreeNoRealname: true,
		SecretField:    "secret",
		SecretSetField: "secret_set",
	},
	{
		ID:             "wecom_webhook",
		Label:          "企业微信群 Webhook 机器人",
		Category:       "advanced",
		FreeNoRealname: false,
	},
	{
		ID:             "telegram",
		Label:          "Telegram 机器人",
		Category:       "advanced",
		FreeNoRealname: true,
		SecretField:    "bot_token",
		SecretSetField: "bot_token_set",
	},
	{
		ID:             "wecom_bot",
		Label:          "企业微信智能机器人（长连接）",
		Category:       "advanced",
		FreeNoRealname: false,
		SecretField:    "secret",
		SecretSetField: "secret_set",
	},
	{
		ID:             "custom_webhook",
		Label:          "其他自定义 Webhook（Server酱 / PushPlus 等）",
		Category:       "advanced",
		FreeNoRealname: false,
	},
}

var telegramBotTokenRegex = regexp.MustCompile(`/bot([^/]+)/`)

// LookupChannelSpec returns the static specification for a channel ID.
func LookupChannelSpec(id string) (ChannelSpec, bool) {
	for _, spec := range channelCatalog {
		if spec.ID == id {
			return spec, true
		}
	}
	return ChannelSpec{}, false
}

// DetectLegacyWebhookChannel infers the channel ID for a legacy notify_webhook_url.
func DetectLegacyWebhookChannel(rawURL string) string {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	switch {
	case strings.Contains(lower, "api.day.app") || strings.Contains(lower, "/bark/"):
		return "bark"
	case strings.Contains(lower, "open.feishu.cn") || strings.Contains(lower, "open.larksuite.com"):
		return "feishu"
	case strings.Contains(lower, "oapi.dingtalk.com"):
		return "dingtalk"
	case strings.Contains(lower, "qyapi.weixin.qq.com"):
		return "wecom_webhook"
	case strings.Contains(lower, "api.telegram.org"):
		return "telegram"
	default:
		return "custom_webhook"
	}
}

// HasExplicitChannels reports whether notify_channels_json has been explicitly
// persisted in DB settings.
func (s *Service) HasExplicitChannels(ctx context.Context) bool {
	if s == nil || s.Store == nil {
		return false
	}
	raw, found, _ := s.Store.GetSetting(ctx, SettingKeyNotifyChannels, "")
	return found && strings.TrimSpace(raw) != ""
}

// LoadChannels returns the full per-channel config map keyed by channel ID.
// If notify_channels_json is absent/empty in DB, it hydrates initial state from
// legacy notify_wecom_* and notify_webhook_url settings.
func (s *Service) LoadChannels(ctx context.Context) map[string]ChannelRecord {
	records := defaultChannelRecords()
	if s == nil || s.Store == nil {
		return records
	}

	raw, found, _ := s.Store.GetSetting(ctx, SettingKeyNotifyChannels, "")
	if found && strings.TrimSpace(raw) != "" {
		var stored map[string]ChannelRecord
		if err := json.Unmarshal([]byte(raw), &stored); err == nil && stored != nil {
			for _, spec := range channelCatalog {
				if rec, ok := stored[spec.ID]; ok {
					records[spec.ID] = ChannelRecord{
						Enabled: rec.Enabled,
						Config:  normalizeChannelConfig(spec.ID, rec.Config),
					}
				}
			}
			return records
		}
	}

	// Hydrate from legacy settings when notify_channels_json is absent/empty.
	botID, _, _ := s.Store.GetSetting(ctx, "notify_wecom_bot_id", "")
	botSecret, _, _ := s.Store.GetSetting(ctx, "notify_wecom_secret", "")
	chatIDsRaw, _, _ := s.Store.GetSetting(ctx, "notify_wecom_chat_ids", "")
	chatIDs := parseListSetting(chatIDsRaw)
	if chatIDs == nil {
		chatIDs = []string{}
	}
	if strings.TrimSpace(botID) != "" || strings.TrimSpace(botSecret) != "" || len(chatIDs) > 0 {
		enabled := strings.TrimSpace(botID) != "" && strings.TrimSpace(botSecret) != "" && len(chatIDs) > 0
		records["wecom_bot"] = ChannelRecord{
			Enabled: enabled,
			Config: map[string]any{
				"bot_id":   strings.TrimSpace(botID),
				"secret":   strings.TrimSpace(botSecret),
				"chat_ids": chatIDs,
			},
		}
	}

	webhookURL, _, _ := s.Store.GetSetting(ctx, "notify_webhook_url", "")
	webhookURL = strings.TrimSpace(webhookURL)
	if webhookURL != "" {
		chID := DetectLegacyWebhookChannel(webhookURL)
		switch chID {
		case "bark":
			records["bark"] = ChannelRecord{
				Enabled: true,
				Config:  map[string]any{"device_key_or_url": webhookURL},
			}
		case "feishu":
			records["feishu"] = ChannelRecord{
				Enabled: true,
				Config:  map[string]any{"webhook_url": webhookURL, "secret": ""},
			}
		case "dingtalk":
			records["dingtalk"] = ChannelRecord{
				Enabled: true,
				Config:  map[string]any{"webhook_url": webhookURL, "secret": ""},
			}
		case "wecom_webhook":
			records["wecom_webhook"] = ChannelRecord{
				Enabled: true,
				Config:  map[string]any{"webhook_url": webhookURL},
			}
		case "telegram":
			tok, chatID := parseLegacyTelegramURL(webhookURL)
			records["telegram"] = ChannelRecord{
				Enabled: tok != "" && chatID != "",
				Config: map[string]any{
					"bot_token": tok,
					"chat_id":   chatID,
					"proxy_url": "",
				},
			}
		default:
			records["custom_webhook"] = ChannelRecord{
				Enabled: true,
				Config:  map[string]any{"webhook_url": webhookURL},
			}
		}
	}

	return records
}

// GetChannelsSnapshot returns the redacted view of all 9 channels and active summary.
func (s *Service) GetChannelsSnapshot(ctx context.Context) ChannelsSnapshot {
	records := s.LoadChannels(ctx)
	return buildChannelsSnapshot(records)
}

// UpdateChannel updates a single channel's enabled flag and config in DB,
// preserving existing secrets unless clearSecret is true or a new non-empty secret is provided.
func (s *Service) UpdateChannel(
	ctx context.Context,
	channelID string,
	enabled *bool,
	incomingCfg map[string]any,
	clearSecret bool,
) (ChannelView, ChannelsSnapshot, error) {
	if s == nil || s.Store == nil {
		return ChannelView{}, ChannelsSnapshot{}, fmt.Errorf("通知服务未绑定数据库")
	}
	spec, ok := LookupChannelSpec(channelID)
	if !ok {
		return ChannelView{}, ChannelsSnapshot{}, fmt.Errorf("未知通知渠道: %s", channelID)
	}

	records := s.LoadChannels(ctx)
	cur := records[channelID]
	if enabled != nil {
		cur.Enabled = *enabled
	}
	cur.Config = mergeChannelConfig(spec, cur.Config, incomingCfg, clearSecret)
	records[channelID] = cur

	rawBytes, err := json.Marshal(records)
	if err != nil {
		return ChannelView{}, ChannelsSnapshot{}, fmt.Errorf("序列化通知渠道配置失败: %w", err)
	}
	if err := s.Store.SetSetting(ctx, SettingKeyNotifyChannels, string(rawBytes)); err != nil {
		return ChannelView{}, ChannelsSnapshot{}, err
	}

	// Keep legacy WeCom Smart Bot settings synced so the long-connection daemon picks up changes.
	if channelID == "wecom_bot" {
		botID := cfgString(cur.Config, "bot_id")
		secret := cfgString(cur.Config, "secret")
		chatIDs := cfgStringSlice(cur.Config, "chat_ids")
		if err := s.Store.SetSetting(ctx, "notify_wecom_bot_id", botID); err != nil {
			slog.Warn("sync notify_wecom_bot_id failed", "error", err)
		}
		if err := s.Store.SetSetting(ctx, "notify_wecom_secret", secret); err != nil {
			slog.Warn("sync notify_wecom_secret failed", "error", err)
		}
		if chatRaw, mErr := json.Marshal(chatIDs); mErr == nil {
			if err := s.Store.SetSetting(ctx, "notify_wecom_chat_ids", string(chatRaw)); err != nil {
				slog.Warn("sync notify_wecom_chat_ids failed", "error", err)
			}
		}
		if !cur.Enabled {
			s.disconnectActiveWeComConn("channel disabled")
		} else {
			s.wecomMu.Lock()
			active := s.wecomActive
			s.wecomMu.Unlock()
			if active != nil && (active.botID != botID || active.secret != secret) {
				s.disconnectActiveWeComConn("credentials changed")
			}
		}
	}

	snap := buildChannelsSnapshot(records)
	view := buildChannelView(spec, cur)
	return view, snap, nil
}

// TestSingleChannel merges overrideCfg onto the saved DB config for ONLY channelID
// (preserving saved secret when override secret is empty), dispatches ONLY to channelID,
// records to notification_logs, and returns ok, detail, latencyMs.
func (s *Service) TestSingleChannel(
	ctx context.Context,
	channelID string,
	overrideCfg map[string]any,
	message string,
) (bool, string, int64) {
	spec, ok := LookupChannelSpec(channelID)
	if !ok {
		return false, fmt.Sprintf("未知通知渠道: %s", channelID), 0
	}

	records := s.LoadChannels(ctx)
	saved := records[channelID]
	mergedCfg := mergeChannelConfig(spec, saved.Config, overrideCfg, false)

	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = "这是一条来自【闲鱼个人经营台】的单渠道连通性测试消息。"
	}
	title := "单渠道连通性测试"

	start := time.Now()
	sentOK, detail := s.dispatchChannel(ctx, channelID, mergedCfg, "test", title, msg)
	latencyMs := time.Since(start).Milliseconds()

	s.logDelivery(ctx, "test", fmt.Sprintf("单渠道测试 (%s)", spec.Label), channelID, sentOK, detail)
	return sentOK, detail, latencyMs
}

func (s *Service) dispatchEnabledChannels(ctx context.Context, event, title, markdown string) (bool, string) {
	records := s.LoadChannels(ctx)
	var details []string
	anyOK := false

	for _, spec := range channelCatalog {
		rec := records[spec.ID]
		if !rec.Enabled {
			continue
		}
		ok, msg := s.dispatchChannel(ctx, spec.ID, rec.Config, event, title, markdown)
		s.logDelivery(ctx, event, title, spec.ID, ok, msg)
		anyOK = anyOK || ok
		details = append(details, fmt.Sprintf("[%s] %s", spec.ID, msg))
	}

	if len(details) == 0 {
		return false, "未启用任何通知渠道，请前往【系统设置 → 消息通知】开启至少一个渠道"
	}
	return anyOK, strings.Join(details, "；")
}

func (s *Service) dispatchChannel(
	ctx context.Context,
	channelID string,
	cfg map[string]any,
	event, title, markdown string,
) (bool, string) {
	switch channelID {
	case "email_smtp":
		return SendEmailSMTP(ctx, EmailSMTPConfig{
			SMTPHost:     cfgString(cfg, "smtp_host"),
			SMTPPort:     cfgInt(cfg, "smtp_port", 465),
			Username:     cfgString(cfg, "username"),
			Password:     cfgString(cfg, "password"),
			ToEmail:      cfgString(cfg, "to_email"),
			AllowPrivate: s.AllowPrivate,
		}, title, markdown)

	case "bark":
		return s.sendBarkChannel(ctx, cfg, event, title, markdown)

	case "ntfy":
		return s.sendNtfyChannel(ctx, cfg, event, title, markdown)

	case "feishu":
		return s.sendFeishuChannel(ctx, cfg, title, markdown)

	case "dingtalk":
		return s.sendDingTalkChannel(ctx, cfg, title, markdown)

	case "wecom_webhook":
		return s.sendWeComWebhookChannel(ctx, cfg, title, markdown)

	case "telegram":
		return s.sendTelegramChannel(ctx, cfg, title, markdown)

	case "wecom_bot":
		botID := cfgString(cfg, "bot_id")
		secret := cfgString(cfg, "secret")
		chatIDs := cfgStringSlice(cfg, "chat_ids")
		if botID == "" || secret == "" || len(chatIDs) == 0 {
			return false, "企业微信智能机器人未完整配置（需填写 BotID、Secret 且至少有一个会话 ID）"
		}
		return s.sendWeComViaActiveOrEphemeral(ctx, botID, secret, chatIDs, markdown)

	case "custom_webhook":
		webhookURL := cfgString(cfg, "webhook_url")
		if webhookURL == "" {
			return false, "自定义 Webhook URL 未配置"
		}
		return SendGenericWebhook(ctx, s.HTTPClient, webhookURL, event, title, markdown, s.AllowPrivate)

	default:
		return false, fmt.Sprintf("不支持的通知渠道: %s", channelID)
	}
}

// NormalizeBarkURL turns a bare Bark device key into https://api.day.app/<key>/
// or returns a full http(s) URL unchanged.
func NormalizeBarkURL(deviceKeyOrURL string) string {
	trimmed := strings.TrimSpace(deviceKeyOrURL)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return trimmed
	}
	key := strings.Trim(trimmed, "/")
	if key == "" {
		return ""
	}
	return "https://api.day.app/" + key + "/"
}

func (s *Service) sendBarkChannel(ctx context.Context, cfg map[string]any, event, title, markdown string) (bool, string) {
	rawTarget := cfgString(cfg, "device_key_or_url")
	targetURL := NormalizeBarkURL(rawTarget)
	if targetURL == "" {
		return false, "Bark Key 或推送地址未配置"
	}
	if _, err := security.ValidateURL(ctx, targetURL, security.SSRFOptions{
		AllowPrivate: s.AllowPrivate,
		ResolveDNS:   s.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("Bark 地址被拒绝: %v", err), rawTarget, targetURL)
	}

	payload := map[string]any{
		"title": title,
		"body":  markdownToPlain(markdown),
	}
	if isUrgentEvent(event) {
		payload["level"] = "timeSensitive"
	}
	if reloginURL := extractReloginURL(markdown); reloginURL != "" {
		payload["url"] = reloginURL
	}

	status, body, err := s.postJSON(ctx, s.httpClient(nil), targetURL, payload)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("Bark 推送失败: %v", err), rawTarget, targetURL)
	}
	if status >= 400 {
		return false, fmt.Sprintf("Bark 返回 HTTP %d", status)
	}
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil && parsed != nil {
		if v, exists := parsed["code"]; exists && v != nil {
			if code, ok := toInt(v); ok && code != 200 {
				return false, security.Redact(fmt.Sprintf("Bark 业务错误: %s", string(body)), rawTarget, targetURL)
			}
		}
	}
	return true, "Bark 推送成功"
}

// EncodeNtfyTitle returns an HTTP-header-safe ASCII or RFC2047 UTF-8 encoded title.
func EncodeNtfyTitle(title string) string {
	clean := sanitizeHeaderValue(title)
	if clean == "" {
		return "xyhub"
	}
	for i := 0; i < len(clean); i++ {
		if clean[i] < 0x20 || clean[i] > 0x7E {
			return mime.BEncoding.Encode("utf-8", clean)
		}
	}
	return clean
}

func (s *Service) sendNtfyChannel(ctx context.Context, cfg map[string]any, event, title, markdown string) (bool, string) {
	serverURL := strings.TrimRight(cfgString(cfg, "server_url"), "/")
	if serverURL == "" {
		serverURL = "https://ntfy.sh"
	}
	topic := strings.TrimLeft(cfgString(cfg, "topic"), "/")
	if topic == "" {
		return false, "ntfy 主题名 (topic) 未配置"
	}
	targetURL := serverURL + "/" + topic
	if _, err := security.ValidateURL(ctx, targetURL, security.SSRFOptions{
		AllowPrivate: s.AllowPrivate,
		ResolveDNS:   s.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("ntfy 地址被拒绝: %v", err), topic, targetURL)
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultWebhookTimeout)
	defer cancel()
	plain := markdownToPlain(markdown)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, strings.NewReader(plain))
	if err != nil {
		return false, security.Redact(fmt.Sprintf("ntfy 请求构建失败: %v", err), topic)
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", EncodeNtfyTitle(title))
	if isUrgentEvent(event) {
		req.Header.Set("Priority", "urgent")
	} else {
		req.Header.Set("Priority", "default")
	}
	if reloginURL := extractReloginURL(markdown); reloginURL != "" {
		req.Header.Set("Click", reloginURL)
	}

	resp, err := s.httpClient(nil).Do(req)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("ntfy 推送失败: %v", err), topic, targetURL)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBody))
	if resp.StatusCode >= 400 {
		return false, security.Redact(fmt.Sprintf("ntfy 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), topic)
	}
	return true, "ntfy 推送成功"
}

// ComputeFeishuSign computes Feishu custom bot HMAC-SHA256 signature:
// Base64(HMAC-SHA256(key = fmt.Sprintf("%d\n%s", timestamp, secret), msg = "")).
func ComputeFeishuSign(timestamp int64, secret string) string {
	stringToSign := fmt.Sprintf("%d\n%s", timestamp, secret)
	mac := hmac.New(sha256.New, []byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) sendFeishuChannel(ctx context.Context, cfg map[string]any, title, markdown string) (bool, string) {
	webhookURL := cfgString(cfg, "webhook_url")
	secret := cfgString(cfg, "secret")
	if webhookURL == "" {
		return false, "飞书 Webhook URL 未配置"
	}
	if _, err := security.ValidateURL(ctx, webhookURL, security.SSRFOptions{
		AllowPrivate: s.AllowPrivate,
		ResolveDNS:   s.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("飞书地址被拒绝: %v", err), webhookURL, secret)
	}

	payload := map[string]any{
		"msg_type": "text",
		"content": map[string]any{
			"text": title + "\n" + markdownToPlain(markdown),
		},
	}
	if secret != "" {
		ts := time.Now().Unix()
		payload["timestamp"] = strconv.FormatInt(ts, 10)
		payload["sign"] = ComputeFeishuSign(ts, secret)
	}

	status, body, err := s.postJSON(ctx, s.httpClient(nil), webhookURL, payload)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("飞书推送失败: %v", err), webhookURL, secret)
	}
	if status >= 400 {
		return false, fmt.Sprintf("飞书返回 HTTP %d", status)
	}
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil && parsed != nil {
		for _, key := range []string{"code", "StatusCode", "errcode"} {
			if v, exists := parsed[key]; exists && v != nil {
				if code, ok := toInt(v); ok && code != 0 {
					return false, security.Redact(fmt.Sprintf("飞书业务错误: %s", string(body)), webhookURL, secret)
				}
			}
		}
	}
	return true, "飞书推送成功"
}

// SignDingTalkURL appends &timestamp=<ms>&sign=<urlEncodedBase64HmacSha256(ts+"\n"+secret)>
// to a DingTalk webhook URL.
func SignDingTalkURL(rawURL string, timestampMs int64, secret string) string {
	stringToSign := fmt.Sprintf("%d\n%s", timestampMs, secret)
	mac := hmac.New(sha256.New, []byte(secret))
	if _, err := mac.Write([]byte(stringToSign)); err != nil {
		slog.Warn("dingtalk hmac write error", "error", err)
	}
	sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%stimestamp=%d&sign=%s", rawURL, sep, timestampMs, sign)
}

func (s *Service) sendDingTalkChannel(ctx context.Context, cfg map[string]any, title, markdown string) (bool, string) {
	webhookURL := cfgString(cfg, "webhook_url")
	secret := cfgString(cfg, "secret")
	if webhookURL == "" {
		return false, "钉钉 Webhook URL 未配置"
	}
	if _, err := security.ValidateURL(ctx, webhookURL, security.SSRFOptions{
		AllowPrivate: s.AllowPrivate,
		ResolveDNS:   s.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("钉钉地址被拒绝: %v", err), webhookURL, secret)
	}

	targetURL := webhookURL
	if secret != "" {
		targetURL = SignDingTalkURL(webhookURL, time.Now().UnixMilli(), secret)
	}

	payload := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": title,
			"text":  markdown,
		},
	}

	status, body, err := s.postJSON(ctx, s.httpClient(nil), targetURL, payload)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("钉钉推送失败: %v", err), webhookURL, targetURL, secret)
	}
	if status >= 400 {
		return false, fmt.Sprintf("钉钉返回 HTTP %d", status)
	}
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil && parsed != nil {
		if v, exists := parsed["errcode"]; exists && v != nil {
			if code, ok := toInt(v); ok && code != 0 {
				return false, security.Redact(fmt.Sprintf("钉钉业务错误: %s", string(body)), webhookURL, targetURL, secret)
			}
		}
	}
	return true, "钉钉推送成功"
}

func (s *Service) sendWeComWebhookChannel(ctx context.Context, cfg map[string]any, title, markdown string) (bool, string) {
	webhookURL := cfgString(cfg, "webhook_url")
	if webhookURL == "" {
		return false, "企业微信群 Webhook URL 未配置"
	}
	if _, err := security.ValidateURL(ctx, webhookURL, security.SSRFOptions{
		AllowPrivate: s.AllowPrivate,
		ResolveDNS:   s.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("企微 Webhook 地址被拒绝: %v", err), webhookURL)
	}

	content := markdown
	if strings.TrimSpace(title) != "" && !strings.Contains(markdown, title) {
		content = "**" + title + "**\n" + markdown
	}
	payload := map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"content": content},
	}
	status, body, err := s.postJSON(ctx, s.httpClient(nil), webhookURL, payload)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("企微群 Webhook 推送失败: %v", err), webhookURL)
	}
	if status >= 400 {
		return false, fmt.Sprintf("企微群 Webhook 返回 HTTP %d", status)
	}
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil && parsed != nil {
		if v, exists := parsed["errcode"]; exists && v != nil {
			if code, ok := toInt(v); ok && code != 0 {
				return false, security.Redact(fmt.Sprintf("企微群 Webhook 业务错误: %s", string(body)), webhookURL)
			}
		}
	}
	return true, "企业微信群 Webhook 推送成功"
}

func (s *Service) sendTelegramChannel(ctx context.Context, cfg map[string]any, title, markdown string) (bool, string) {
	botToken := cfgString(cfg, "bot_token")
	chatID := cfgString(cfg, "chat_id")
	proxyURLStr := cfgString(cfg, "proxy_url")
	if botToken == "" {
		return false, "Telegram Bot Token 未配置"
	}
	if chatID == "" {
		return false, "Telegram Chat ID 未配置"
	}

	var parsedProxy *url.URL
	if proxyURLStr != "" {
		u, err := url.Parse(proxyURLStr)
		if err != nil || u.Host == "" {
			return false, "Telegram 代理地址格式无效"
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
			return false, "Telegram 代理地址仅支持 http/https/socks5"
		}
		if u.User != nil {
			return false, "Telegram 代理地址不允许内嵌账号密码"
		}
		validateTarget := proxyURLStr
		if scheme == "socks5" || scheme == "socks5h" {
			validateTarget = "http://" + u.Host
		}
		if _, err := security.ValidateURL(ctx, validateTarget, security.SSRFOptions{
			AllowPrivate: s.AllowPrivate,
			ResolveDNS:   s.HTTPClient == nil,
			DNSTimeout:   5 * time.Second,
		}); err != nil {
			return false, security.Redact(fmt.Sprintf("Telegram 代理地址被拒绝: %v", err), botToken, proxyURLStr)
		}
		parsedProxy = u
	}

	apiBase := "https://api.telegram.org"
	if s.TelegramAPIBase != "" {
		apiBase = strings.TrimRight(s.TelegramAPIBase, "/")
	}
	targetURL := fmt.Sprintf("%s/bot%s/sendMessage", apiBase, botToken)
	if _, err := security.ValidateURL(ctx, targetURL, security.SSRFOptions{
		AllowPrivate: s.AllowPrivate,
		ResolveDNS:   s.HTTPClient == nil && parsedProxy == nil,
		DNSTimeout:   5 * time.Second,
	}); err != nil {
		return false, security.Redact(fmt.Sprintf("Telegram 地址被拒绝: %v", err), botToken, proxyURLStr)
	}

	payload := map[string]any{
		"chat_id": chatID,
		"text":    title + "\n\n" + markdownToPlain(markdown),
	}
	status, body, err := s.postJSON(ctx, s.httpClient(parsedProxy), targetURL, payload)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("Telegram 推送失败: %v", err), botToken, proxyURLStr)
	}
	if status >= 400 {
		return false, security.Redact(fmt.Sprintf("Telegram 返回 HTTP %d", status), botToken, proxyURLStr)
	}
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil && parsed != nil {
		if okVal, exists := parsed["ok"]; exists {
			if b, isBool := okVal.(bool); isBool && !b {
				return false, security.Redact(fmt.Sprintf("Telegram 推送错误: %s", string(body)), botToken, proxyURLStr)
			}
		}
	}
	return true, "Telegram 推送成功"
}

func (s *Service) httpClient(proxyURL *url.URL) *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	if proxyURL != nil {
		return &http.Client{
			Timeout: defaultWebhookTimeout,
			Transport: &http.Transport{
				Proxy:       http.ProxyURL(proxyURL),
				DialContext: newSafeDialContext(defaultWebhookTimeout, s.AllowPrivate),
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return security.NewSafeHTTPClient(defaultWebhookTimeout, s.AllowPrivate)
}

func (s *Service) postJSON(ctx context.Context, client *http.Client, targetURL string, payload map[string]any) (int, []byte, error) {
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultWebhookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBody))
	return resp.StatusCode, bodyBytes, nil
}

func defaultChannelRecords() map[string]ChannelRecord {
	out := make(map[string]ChannelRecord, len(channelCatalog))
	for _, spec := range channelCatalog {
		out[spec.ID] = ChannelRecord{
			Enabled: false,
			Config:  normalizeChannelConfig(spec.ID, nil),
		}
	}
	return out
}

func normalizeChannelConfig(channelID string, raw map[string]any) map[string]any {
	switch channelID {
	case "email_smtp":
		return map[string]any{
			"smtp_host": cfgString(raw, "smtp_host"),
			"smtp_port": cfgInt(raw, "smtp_port", 465),
			"username":  cfgString(raw, "username"),
			"password":  cfgString(raw, "password"),
			"to_email":  cfgString(raw, "to_email"),
		}
	case "bark":
		return map[string]any{
			"device_key_or_url": cfgString(raw, "device_key_or_url"),
		}
	case "ntfy":
		srv := cfgString(raw, "server_url")
		if srv == "" {
			srv = "https://ntfy.sh"
		}
		return map[string]any{
			"server_url": srv,
			"topic":      cfgString(raw, "topic"),
		}
	case "feishu":
		return map[string]any{
			"webhook_url": cfgString(raw, "webhook_url"),
			"secret":      cfgString(raw, "secret"),
		}
	case "dingtalk":
		return map[string]any{
			"webhook_url": cfgString(raw, "webhook_url"),
			"secret":      cfgString(raw, "secret"),
		}
	case "wecom_webhook":
		return map[string]any{
			"webhook_url": cfgString(raw, "webhook_url"),
		}
	case "telegram":
		return map[string]any{
			"bot_token": cfgString(raw, "bot_token"),
			"chat_id":   cfgString(raw, "chat_id"),
			"proxy_url": cfgString(raw, "proxy_url"),
		}
	case "wecom_bot":
		return map[string]any{
			"bot_id":   cfgString(raw, "bot_id"),
			"secret":   cfgString(raw, "secret"),
			"chat_ids": cfgStringSlice(raw, "chat_ids"),
		}
	case "custom_webhook":
		return map[string]any{
			"webhook_url": cfgString(raw, "webhook_url"),
		}
	default:
		return map[string]any{}
	}
}

func mergeChannelConfig(spec ChannelSpec, existing, incoming map[string]any, clearSecret bool) map[string]any {
	base := normalizeChannelConfig(spec.ID, existing)
	if incoming != nil {
		for k, v := range incoming {
			if spec.SecretField != "" && k == spec.SecretField {
				continue
			}
			if spec.SecretSetField != "" && k == spec.SecretSetField {
				continue
			}
			if k == "device_key_or_url_set" || k == "webhook_url_set" {
				continue
			}
			if spec.ID == "bark" && k == "device_key_or_url" {
				existingVal := cfgString(base, "device_key_or_url")
				incomingVal := cfgString(incoming, "device_key_or_url")
				if isMaskedPlaceholder(incomingVal, existingVal, MaskBarkTarget(existingVal)) {
					continue
				}
			}
			if (spec.ID == "feishu" || spec.ID == "dingtalk" || spec.ID == "wecom_webhook" || spec.ID == "custom_webhook") && k == "webhook_url" {
				existingVal := cfgString(base, "webhook_url")
				incomingVal := cfgString(incoming, "webhook_url")
				if isMaskedPlaceholder(incomingVal, existingVal, MaskWebhookURL(existingVal)) {
					continue
				}
			}
			if spec.ID == "telegram" && k == "proxy_url" {
				existingVal := cfgString(base, "proxy_url")
				incomingVal := cfgString(incoming, "proxy_url")
				if isMaskedPlaceholder(incomingVal, existingVal, MaskWebhookURL(existingVal)) {
					continue
				}
			}
			base[k] = v
		}
	}

	if spec.SecretField != "" {
		if clearSecret {
			base[spec.SecretField] = ""
		} else if incoming != nil {
			if rawSec, exists := incoming[spec.SecretField]; exists {
				secStr := strings.TrimSpace(fmt.Sprintf("%v", rawSec))
				if rawSec != nil && secStr != "" && secStr != security.Mask && !strings.Contains(secStr, security.Mask) {
					base[spec.SecretField] = secStr
				}
			}
		}
	}

	return normalizeChannelConfig(spec.ID, base)
}

func isChannelConfigured(channelID string, cfg map[string]any) bool {
	switch channelID {
	case "email_smtp":
		return cfgString(cfg, "smtp_host") != "" && cfgString(cfg, "username") != "" && cfgString(cfg, "password") != ""
	case "bark":
		return cfgString(cfg, "device_key_or_url") != ""
	case "ntfy":
		return cfgString(cfg, "topic") != ""
	case "feishu", "dingtalk", "wecom_webhook", "custom_webhook":
		return cfgString(cfg, "webhook_url") != ""
	case "telegram":
		return cfgString(cfg, "bot_token") != "" && cfgString(cfg, "chat_id") != ""
	case "wecom_bot":
		return cfgString(cfg, "bot_id") != "" && cfgString(cfg, "secret") != "" && len(cfgStringSlice(cfg, "chat_ids")) > 0
	default:
		return false
	}
}

func redactChannelConfig(spec ChannelSpec, cfg map[string]any) map[string]any {
	norm := normalizeChannelConfig(spec.ID, cfg)
	if spec.SecretField != "" {
		hasSecret := cfgString(norm, spec.SecretField) != ""
		delete(norm, spec.SecretField)
		norm[spec.SecretSetField] = hasSecret
	}
	switch spec.ID {
	case "bark":
		raw := cfgString(norm, "device_key_or_url")
		norm["device_key_or_url"] = MaskBarkTarget(raw)
		norm["device_key_or_url_set"] = raw != ""
	case "feishu", "dingtalk", "wecom_webhook", "custom_webhook":
		raw := cfgString(norm, "webhook_url")
		norm["webhook_url"] = MaskWebhookURL(raw)
		norm["webhook_url_set"] = raw != ""
	case "telegram":
		rawProxy := cfgString(norm, "proxy_url")
		if rawProxy != "" {
			norm["proxy_url"] = MaskWebhookURL(rawProxy)
		}
	}
	return norm
}

func isMaskedPlaceholder(incoming, existing, maskedExisting string) bool {
	if existing == "" {
		return false
	}
	inc := strings.TrimSpace(incoming)
	if inc == "" {
		return false
	}
	if inc == security.Mask || strings.Contains(inc, security.Mask) {
		return true
	}
	if maskedExisting != "" && inc == maskedExisting {
		return true
	}
	return false
}

func maskSecretToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	n := len(runes)
	if n <= 6 {
		return security.Mask
	}
	if n <= 10 {
		return string(runes[:2]) + security.Mask + string(runes[n-2:])
	}
	return string(runes[:3]) + security.Mask + string(runes[n-3:])
}

func isSensitiveQueryKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, kw := range []string{"token", "key", "secret", "sign", "pass", "pwd", "auth"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func maskSensitiveRawQuery(rawQuery string) (string, bool) {
	if rawQuery == "" {
		return "", false
	}
	parts := strings.Split(rawQuery, "&")
	maskedAny := false
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		k, v, hasEq := strings.Cut(part, "=")
		decodedKey, err := url.QueryUnescape(k)
		if err != nil {
			decodedKey = k
		}
		if hasEq && isSensitiveQueryKey(decodedKey) {
			decodedVal, vErr := url.QueryUnescape(v)
			if vErr != nil {
				decodedVal = v
			}
			out = append(out, k+"="+maskSecretToken(decodedVal))
			maskedAny = true
		} else {
			out = append(out, part)
		}
	}
	return strings.Join(out, "&"), maskedAny
}

func formatMaskedURL(u *url.URL, rawQuery string) string {
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme)
		b.WriteString("://")
	}
	if u.User != nil {
		b.WriteString(security.Mask)
		b.WriteByte('@')
	}
	b.WriteString(u.Host)
	b.WriteString(u.Path)
	if rawQuery != "" {
		b.WriteByte('?')
		b.WriteString(rawQuery)
	}
	if u.Fragment != "" {
		b.WriteByte('#')
		b.WriteString(u.Fragment)
	}
	return b.String()
}

// MaskBarkTarget masks the device key inside a Bark device_key_or_url value for API GET responses.
func MaskBarkTarget(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return maskSecretToken(trimmed)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return maskSecretToken(trimmed)
	}
	maskedQuery, _ := maskSensitiveRawQuery(u.RawQuery)
	if u.Path != "" && u.Path != "/" {
		segs := strings.Split(u.Path, "/")
		var nonEmptyIdx []int
		for i, seg := range segs {
			if seg != "" {
				nonEmptyIdx = append(nonEmptyIdx, i)
			}
		}
		start := 0
		if len(nonEmptyIdx) >= 2 && strings.EqualFold(segs[nonEmptyIdx[0]], "bark") {
			start = 1
		}
		for _, idx := range nonEmptyIdx[start:] {
			segs[idx] = maskSecretToken(segs[idx])
		}
		u.Path = strings.Join(segs, "/")
	}
	return formatMaskedURL(u, maskedQuery)
}

var staticWebhookPathWords = map[string]struct{}{
	"webhook":     {},
	"webhooks":    {},
	"hook":        {},
	"hooks":       {},
	"notify":      {},
	"send":        {},
	"callback":    {},
	"message":     {},
	"sendmessage": {},
	"events":      {},
	"alerts":      {},
	"robot":       {},
}

var secretPathPrefixes = map[string]struct{}{
	"hook":     {},
	"hooks":    {},
	"webhook":  {},
	"webhooks": {},
	"services": {},
	"push":     {},
}

// MaskWebhookURL masks credentials, sensitive query parameters (access_token/key/token/secret),
// and token-bearing path segments (Feishu hook IDs, ServerChan keys, Telegram bot tokens) in a webhook URL.
func MaskWebhookURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return maskSecretToken(trimmed)
	}

	maskedAny := u.User != nil
	maskedQuery, qMasked := maskSensitiveRawQuery(u.RawQuery)
	if qMasked {
		maskedAny = true
	}

	if u.Path != "" && u.Path != "/" {
		segs := strings.Split(u.Path, "/")
		lastNonEmpty := -1
		for i, seg := range segs {
			if seg == "" {
				continue
			}
			lastNonEmpty = i
			lowerSeg := strings.ToLower(seg)
			// Telegram /bot<token>/sendMessage
			if strings.HasPrefix(lowerSeg, "bot") && len(seg) > 6 {
				segs[i] = seg[:3] + maskSecretToken(seg[3:])
				maskedAny = true
				continue
			}
			// ServerChan /SCTxxxxx.send
			if strings.HasSuffix(lowerSeg, ".send") && strings.HasPrefix(strings.ToUpper(seg), "SCT") {
				keyPart := seg[:len(seg)-len(".send")]
				segs[i] = maskSecretToken(keyPart) + ".send"
				maskedAny = true
				continue
			}
			// Segment immediately following /hook/, /webhooks/, /services/, etc.
			if i > 0 {
				if _, isPrefix := secretPathPrefixes[strings.ToLower(segs[i-1])]; isPrefix {
					if _, isStatic := staticWebhookPathWords[lowerSeg]; !isStatic {
						segs[i] = maskSecretToken(seg)
						maskedAny = true
						continue
					}
				}
			}
		}
		if !maskedAny && lastNonEmpty >= 0 {
			last := segs[lastNonEmpty]
			if _, isStatic := staticWebhookPathWords[strings.ToLower(last)]; !isStatic && len(last) >= 8 {
				segs[lastNonEmpty] = maskSecretToken(last)
			}
		}
		u.Path = strings.Join(segs, "/")
	}

	return formatMaskedURL(u, maskedQuery)
}

func buildChannelView(spec ChannelSpec, rec ChannelRecord) ChannelView {
	return ChannelView{
		ID:             spec.ID,
		Label:          spec.Label,
		Category:       spec.Category,
		FreeNoRealname: spec.FreeNoRealname,
		Enabled:        rec.Enabled,
		Configured:     isChannelConfigured(spec.ID, rec.Config),
		Config:         redactChannelConfig(spec, rec.Config),
	}
}

func buildChannelsSnapshot(records map[string]ChannelRecord) ChannelsSnapshot {
	views := make([]ChannelView, 0, len(channelCatalog))
	activeIDs := []string{}
	activeLabels := []string{}

	for _, spec := range channelCatalog {
		rec := records[spec.ID]
		v := buildChannelView(spec, rec)
		views = append(views, v)
		if v.Enabled && v.Configured {
			activeIDs = append(activeIDs, v.ID)
			activeLabels = append(activeLabels, v.Label)
		}
	}
	return ChannelsSnapshot{
		ActiveCount:    len(activeIDs),
		ActiveChannels: activeIDs,
		ActiveLabels:   activeLabels,
		Channels:       views,
	}
}

func parseLegacyTelegramURL(rawURL string) (botToken, chatID string) {
	if m := telegramBotTokenRegex.FindStringSubmatch(rawURL); len(m) >= 2 {
		botToken = strings.TrimSpace(m[1])
	}
	if u, err := url.Parse(rawURL); err == nil {
		chatID = strings.TrimSpace(u.Query().Get("chat_id"))
	}
	return botToken, chatID
}

func isUrgentEvent(event string) bool {
	switch event {
	case "account_risk", "order_refunding", "fulfillment_failed", "order_failed":
		return true
	default:
		return false
	}
}

func cfgString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return ""
	}
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case json.Number:
		return strings.TrimSpace(s.String())
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
}

func cfgInt(cfg map[string]any, key string, fallback int) int {
	if cfg == nil {
		return fallback
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case int:
		if n > 0 {
			return n
		}
	case int64:
		if n > 0 {
			return int(n)
		}
	case float64:
		if n > 0 {
			return int(n)
		}
	case json.Number:
		if parsed, err := n.Int64(); err == nil && parsed > 0 {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func cfgStringSlice(cfg map[string]any, key string) []string {
	if cfg == nil {
		return []string{}
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return []string{}
	}
	switch arr := v.(type) {
	case []string:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if item == nil {
				continue
			}
			if s := strings.TrimSpace(fmt.Sprintf("%v", item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		res := parseListSetting(arr)
		if res == nil {
			return []string{}
		}
		return res
	default:
		return []string{}
	}
}
