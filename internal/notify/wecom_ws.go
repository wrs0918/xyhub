package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/security"
)

const DefaultWeComAIBotWSURL = "wss://openws.work.weixin.qq.com"

// wecomWSHeaderFixTransport works around Tencent WeCom Wwebsvr's non-RFC case-sensitive
// WebSocket handshake check: Go's net/http canonicalizes "Sec-WebSocket-Key" and
// "Sec-WebSocket-Version" to "Sec-Websocket-*", which Wwebsvr rejects with HTTP 404.
// Rewriting the Header map keys directly preserves exact casing on the wire.
type wecomWSHeaderFixTransport struct {
	base http.RoundTripper
}

func (t wecomWSHeaderFixTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for _, pair := range [][2]string{
		{"Sec-Websocket-Key", "Sec-WebSocket-Key"},
		{"Sec-Websocket-Version", "Sec-WebSocket-Version"},
		{"Sec-Websocket-Protocol", "Sec-WebSocket-Protocol"},
		{"Sec-Websocket-Extensions", "Sec-WebSocket-Extensions"},
	} {
		if vals, ok := clone.Header[pair[0]]; ok {
			delete(clone.Header, pair[0])
			clone.Header[pair[1]] = vals
		}
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func wecomDialOptions() *websocket.DialOptions {
	return &websocket.DialOptions{
		HTTPClient: &http.Client{
			Transport: wecomWSHeaderFixTransport{base: http.DefaultTransport},
		},
	}
}

// WeComConfig holds credentials and target chats for the WeCom Smart Bot WebSocket API.
type WeComConfig struct {
	BotID   string
	Secret  string
	ChatIDs []string
	WSURL   string // optional override for testing; defaults to DefaultWeComAIBotWSURL
	Timeout time.Duration
}

type wsFrame struct {
	Cmd     string         `json:"cmd,omitempty"`
	Headers map[string]any `json:"headers,omitempty"`
	Body    map[string]any `json:"body,omitempty"`
	ErrCode any            `json:"errcode,omitempty"`
	ErrMsg  string         `json:"errmsg,omitempty"`
}

func extractErrCode(frame map[string]any) (int, bool) {
	if frame == nil {
		return 0, false
	}
	if v, ok := frame["errcode"]; ok {
		if n, ok := toInt(v); ok {
			return n, true
		}
	}
	if body, ok := frame["body"].(map[string]any); ok {
		if v, ok := body["errcode"]; ok {
			if n, ok := toInt(v); ok {
				return n, true
			}
		}
	}
	return 0, false
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	default:
		return 0, false
	}
}

func wsRecvMatching(ctx context.Context, conn *websocket.Conn, reqID string, timeout time.Duration) (map[string]any, error) {
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		_, data, err := conn.Read(readCtx)
		if err != nil {
			return nil, err
		}
		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}
		if headers, ok := frame["headers"].(map[string]any); ok {
			if rid, _ := headers["req_id"].(string); rid == reqID {
				return frame, nil
			}
		}
	}
}

func parseChatTarget(raw string) (int, string) {
	chatStr := strings.TrimSpace(raw)
	chatType := 2
	chatID := chatStr
	if idx := strings.IndexByte(chatStr, ':'); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(chatStr[:idx]))
		rest := strings.TrimSpace(chatStr[idx+1:])
		switch prefix {
		case "1", "single", "user":
			chatType, chatID = 1, rest
		case "2", "group":
			chatType, chatID = 2, rest
		}
	}
	return chatType, chatID
}

// SendWeComAIBot pushes a markdown message via WeCom Smart Bot WebSocket
// (aibot_subscribe + aibot_send_msg).
func SendWeComAIBot(ctx context.Context, cfg WeComConfig, markdown string) (bool, string) {
	botID := strings.TrimSpace(cfg.BotID)
	secret := strings.TrimSpace(cfg.Secret)
	var targets []string
	for _, id := range cfg.ChatIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			targets = append(targets, trimmed)
		}
	}
	if botID == "" || secret == "" || len(targets) == 0 {
		return false, "企业微信智能机器人未配置完整（需 bot_id / secret / chat_ids）"
	}

	wsURL := strings.TrimSpace(cfg.WSURL)
	if wsURL == "" {
		wsURL = DefaultWeComAIBotWSURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 12 * time.Second
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, timeout)
	defer cancelDial()
	conn, _, err := websocket.Dial(dialCtx, wsURL, wecomDialOptions())
	if err != nil {
		return false, security.Redact(fmt.Sprintf("企微智能机器人连接异常: %v", err), secret)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	subReqID := strings.ReplaceAll(uuid.NewString(), "-", "")
	subPayload, err := json.Marshal(wsFrame{
		Cmd:     "aibot_subscribe",
		Headers: map[string]any{"req_id": subReqID},
		Body:    map[string]any{"bot_id": botID, "secret": secret},
	})
	if err != nil {
		return false, "企微订阅报文序列化失败"
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, timeout)
	err = conn.Write(writeCtx, websocket.MessageText, subPayload)
	cancelWrite()
	if err != nil {
		return false, security.Redact(fmt.Sprintf("企微智能机器人订阅发送失败: %v", err), secret)
	}

	subResp, err := wsRecvMatching(ctx, conn, subReqID, timeout)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("企微智能机器人订阅超时: %v", err), secret)
	}
	if code, ok := extractErrCode(subResp); !ok || code != 0 {
		rawResp, _ := json.Marshal(subResp)
		return false, security.Redact(fmt.Sprintf("企微智能机器人订阅失败: %s", string(rawResp)), secret)
	}

	delivered := 0
	var lastErr string
	for _, rawChat := range targets {
		chatType, chatID := parseChatTarget(rawChat)
		if chatID == "" {
			continue
		}
		msgReqID := strings.ReplaceAll(uuid.NewString(), "-", "")
		msgPayload, err := json.Marshal(wsFrame{
			Cmd:     "aibot_send_msg",
			Headers: map[string]any{"req_id": msgReqID},
			Body: map[string]any{
				"chatid":    chatID,
				"chat_type": chatType,
				"msgtype":   "markdown",
				"markdown":  map[string]any{"content": markdown},
			},
		})
		if err != nil {
			lastErr = "消息序列化失败"
			continue
		}
		wCtx, wCancel := context.WithTimeout(ctx, timeout)
		err = conn.Write(wCtx, websocket.MessageText, msgPayload)
		wCancel()
		if err != nil {
			lastErr = security.Redact(err.Error(), secret)
			continue
		}
		msgResp, err := wsRecvMatching(ctx, conn, msgReqID, timeout)
		if err != nil {
			lastErr = "发送超时"
			continue
		}
		if code, ok := extractErrCode(msgResp); ok && code == 0 {
			delivered++
		} else {
			rawResp, _ := json.Marshal(msgResp)
			lastErr = security.Redact(string(rawResp), secret)
		}
	}

	if delivered > 0 {
		return true, fmt.Sprintf("企微智能机器人已推送至 %d/%d 个会话", delivered, len(targets))
	}
	if lastErr == "" {
		lastErr = "未知错误"
	}
	return false, security.Redact(fmt.Sprintf("企微智能机器人发送失败: %s", lastErr), secret)
}
