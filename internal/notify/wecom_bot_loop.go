package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/security"
)

// WeComBotHandler processes inbound text messages from WeCom Smart Bot.
// Returning a non-empty string sends an immediate markdown reply; reply(md)
// can be invoked asynchronously (e.g. after background QR login polling).
type WeComBotHandler func(ctx context.Context, chatType int, chatID, userID, text string, reply func(md string)) string

type wecomActiveConn struct {
	botID   string
	secret  string
	conn    *websocket.Conn
	writeMu sync.Mutex
	pendMu  sync.Mutex
	pending map[string]chan map[string]any
	done    chan struct{}
}

func (c *wecomActiveConn) registerPending(reqID string) chan map[string]any {
	ch := make(chan map[string]any, 1)
	c.pendMu.Lock()
	c.pending[reqID] = ch
	c.pendMu.Unlock()
	return ch
}

func (c *wecomActiveConn) unregisterPending(reqID string) {
	c.pendMu.Lock()
	delete(c.pending, reqID)
	c.pendMu.Unlock()
}

func (c *wecomActiveConn) resolvePending(reqID string, frame map[string]any) bool {
	c.pendMu.Lock()
	ch, ok := c.pending[reqID]
	if ok {
		delete(c.pending, reqID)
	}
	c.pendMu.Unlock()
	if ok {
		select {
		case ch <- frame:
		default:
		}
		return true
	}
	return false
}

func (c *wecomActiveConn) sendAndWait(ctx context.Context, reqID string, payload []byte, timeout time.Duration) (map[string]any, error) {
	ch := c.registerPending(reqID)
	defer c.unregisterPending(reqID)

	c.writeMu.Lock()
	wCtx, wCancel := context.WithTimeout(ctx, timeout)
	err := c.conn.Write(wCtx, websocket.MessageText, payload)
	wCancel()
	c.writeMu.Unlock()
	if err != nil {
		return nil, err
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case resp := <-ch:
		return resp, nil
	case <-c.done:
		return nil, fmt.Errorf("连接已断开")
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("发送超时")
	}
}

func (c *wecomActiveConn) sendMarkdown(ctx context.Context, chatType int, chatID, markdown string) (bool, string) {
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
		return false, "消息序列化失败"
	}

	resp, err := c.sendAndWait(ctx, msgReqID, msgPayload, 12*time.Second)
	if err != nil {
		return false, security.Redact(err.Error(), c.secret)
	}
	if code, ok := extractErrCode(resp); ok && code == 0 {
		return true, "ok"
	}
	rawResp, _ := json.Marshal(resp)
	return false, security.Redact(string(rawResp), c.secret)
}

func (s *Service) getActiveWeComConn(botID string) *wecomActiveConn {
	s.wecomMu.Lock()
	defer s.wecomMu.Unlock()
	if s.wecomActive != nil && s.wecomActive.botID == botID {
		return s.wecomActive
	}
	return nil
}

func (s *Service) setActiveWeComConn(active *wecomActiveConn) {
	s.wecomMu.Lock()
	defer s.wecomMu.Unlock()
	s.wecomActive = active
}

func (s *Service) clearActiveWeComConn(active *wecomActiveConn) {
	s.wecomMu.Lock()
	defer s.wecomMu.Unlock()
	if s.wecomActive == active {
		s.wecomActive = nil
	}
}

func (s *Service) disconnectActiveWeComConn(reason string) {
	s.wecomMu.Lock()
	active := s.wecomActive
	s.wecomMu.Unlock()
	if active != nil && active.conn != nil {
		if err := active.conn.Close(websocket.StatusNormalClosure, reason); err != nil {
			slog.Debug("wecom bot disconnect active conn", "reason", reason, "error", err)
		}
	}
}

func (s *Service) wecomBotDaemonConfig(ctx context.Context) (botID, secret string, enabled bool) {
	if s == nil || s.Store == nil {
		return "", "", false
	}
	if s.HasExplicitChannels(ctx) {
		records := s.LoadChannels(ctx)
		rec := records["wecom_bot"]
		if !rec.Enabled {
			return "", "", false
		}
		botID = cfgString(rec.Config, "bot_id")
		secret = cfgString(rec.Config, "secret")
		return botID, secret, botID != "" && secret != ""
	}
	rawBotID, _, _ := s.Store.GetSetting(ctx, "notify_wecom_bot_id", "")
	rawSecret, _, _ := s.Store.GetSetting(ctx, "notify_wecom_secret", "")
	botID = strings.TrimSpace(rawBotID)
	secret = strings.TrimSpace(rawSecret)
	return botID, secret, botID != "" && secret != ""
}

func (s *Service) wecomAllowedChatIDs(ctx context.Context) []string {
	if s == nil || s.Store == nil {
		return nil
	}
	if s.HasExplicitChannels(ctx) {
		records := s.LoadChannels(ctx)
		return cfgStringSlice(records["wecom_bot"].Config, "chat_ids")
	}
	raw, _, _ := s.Store.GetSetting(ctx, "notify_wecom_chat_ids", "")
	return parseListSetting(raw)
}

func isWeComSenderAllowed(allowed []string, chatType int, chatID, userID string) bool {
	if len(allowed) == 0 {
		return false
	}
	chatID = strings.TrimSpace(chatID)
	userID = strings.TrimSpace(userID)
	for _, raw := range allowed {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			prefix := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
			rest := strings.TrimSpace(trimmed[idx+1:])
			if rest == "" {
				continue
			}
			switch prefix {
			case "1", "single", "user":
				if (userID != "" && rest == userID) || (chatType == 1 && chatID != "" && rest == chatID) {
					return true
				}
				continue
			case "2", "group":
				if chatType == 2 && chatID != "" && rest == chatID {
					return true
				}
				continue
			}
		}
		if (chatID != "" && trimmed == chatID) || (userID != "" && trimmed == userID) {
			return true
		}
	}
	return false
}

func buildWeComUnauthorizedReply(chatType int, chatID, userID string) string {
	displayUser := userID
	if displayUser == "" {
		displayUser = "未知"
	}
	if chatType == 2 {
		hint := fmt.Sprintf("`2:%s`（授权本群）", chatID)
		if userID != "" {
			hint = fmt.Sprintf("`2:%s`（授权本群）或 `1:%s`（仅授权本人）", chatID, userID)
		}
		return fmt.Sprintf(
			"当前会话尚未加入企微机器人白名单，已拒绝执行运维指令。\n> 发送者 UserID：`%s`\n> 群会话 ChatID：`%s`\n\n如需授权，请管理员在后台【系统设置 → 消息通知 → 企业微信智能机器人】将 %s 加入会话白名单。",
			displayUser, chatID, hint,
		)
	}
	target := userID
	if target == "" {
		target = chatID
	}
	return fmt.Sprintf(
		"当前会话尚未加入企微机器人白名单，已拒绝执行运维指令。\n> 发送者 UserID：`%s`\n> 会话 ChatID：`%s`\n\n如需授权，请管理员在后台【系统设置 → 消息通知 → 企业微信智能机器人】将 `1:%s` 加入会话白名单。",
		displayUser, chatID, target,
	)
}

func (s *Service) sendWeComViaActiveOrEphemeral(ctx context.Context, botID, secret string, chatIDs []string, markdown string) (bool, string) {
	botID = strings.TrimSpace(botID)
	secret = strings.TrimSpace(secret)
	if active := s.getActiveWeComConn(botID); active != nil {
		var targets []string
		for _, id := range chatIDs {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				targets = append(targets, trimmed)
			}
		}
		if len(targets) == 0 {
			return false, "企业微信智能机器人未配置 chat_ids"
		}
		delivered := 0
		var lastErr string
		for _, rawChat := range targets {
			chatType, chatID := parseChatTarget(rawChat)
			if chatID == "" {
				continue
			}
			ok, detail := active.sendMarkdown(ctx, chatType, chatID, markdown)
			if ok {
				delivered++
			} else {
				lastErr = detail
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

	return SendWeComAIBot(ctx, WeComConfig{
		BotID:   botID,
		Secret:  secret,
		ChatIDs: chatIDs,
		WSURL:   s.WeComWSURL,
	}, markdown)
}

func (s *Service) sendWeComReply(ctx context.Context, botID, secret string, chatType int, chatID, markdown string) {
	if strings.TrimSpace(markdown) == "" || strings.TrimSpace(chatID) == "" {
		return
	}
	target := fmt.Sprintf("%d:%s", chatType, chatID)
	ok, msg := s.sendWeComViaActiveOrEphemeral(ctx, botID, secret, []string{target}, markdown)
	if !ok {
		slog.Warn("wecom bot reply failed", "target", target, "detail", msg)
	}
}

// StartWeComBotDaemon runs a single persistent WeCom Smart Bot WebSocket connection
// that handles both outbound notifications (reusing the active connection) and inbound
// remote-control text commands via handler.
func (s *Service) StartWeComBotDaemon(ctx context.Context, handler func(ctx context.Context, chatType int, chatID, userID, text string, reply func(md string)) string) {
	if s == nil || s.Store == nil {
		return
	}
	go s.runWeComBotLoop(ctx, handler)
}

func (s *Service) runWeComBotLoop(ctx context.Context, handler WeComBotHandler) {
	backoff := 2 * time.Second
	idlePoll := 15 * time.Second
	if s.wecomCheckInterval > 0 {
		idlePoll = s.wecomCheckInterval
	}
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		botID, secret, enabled := s.wecomBotDaemonConfig(ctx)
		if !enabled {
			timer := time.NewTimer(idlePoll)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}

		connected, err := s.runWeComBotSession(ctx, botID, secret, handler)
		if connected {
			backoff = 2 * time.Second
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("wecom bot disconnected", "error", security.Redact(err.Error(), secret), "reconnect_backoff", backoff.String())
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (s *Service) runWeComBotSession(ctx context.Context, botID, secret string, handler WeComBotHandler) (bool, error) {
	wsURL := strings.TrimSpace(s.WeComWSURL)
	if wsURL == "" {
		wsURL = DefaultWeComAIBotWSURL
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, wecomDialOptions())
	cancelDial()
	if err != nil {
		return false, fmt.Errorf("dial failed: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "closing")

	// Subscribe first before accepting outbound traffic.
	subReqID := strings.ReplaceAll(uuid.NewString(), "-", "")
	subPayload, err := json.Marshal(wsFrame{
		Cmd:     "aibot_subscribe",
		Headers: map[string]any{"req_id": subReqID},
		Body:    map[string]any{"bot_id": botID, "secret": secret},
	})
	if err != nil {
		return false, fmt.Errorf("marshal subscribe: %w", err)
	}

	wCtx, wCancel := context.WithTimeout(ctx, 12*time.Second)
	err = conn.Write(wCtx, websocket.MessageText, subPayload)
	wCancel()
	if err != nil {
		return false, fmt.Errorf("write subscribe: %w", err)
	}

	subResp, err := wsRecvMatching(ctx, conn, subReqID, 12*time.Second)
	if err != nil {
		return false, fmt.Errorf("subscribe timeout: %w", err)
	}
	if code, ok := extractErrCode(subResp); !ok || code != 0 {
		rawResp, _ := json.Marshal(subResp)
		return false, fmt.Errorf("subscribe rejected: %s", string(rawResp))
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()

	active := &wecomActiveConn{
		botID:   botID,
		secret:  secret,
		conn:    conn,
		pending: make(map[string]chan map[string]any),
		done:    make(chan struct{}),
	}
	s.setActiveWeComConn(active)
	defer func() {
		s.clearActiveWeComConn(active)
		close(active.done)
	}()

	slog.Info("wecom bot persistent WebSocket connected", "bot_id", botID)

	// Heartbeat + settings change monitor goroutine.
	heartbeatInterval := 30 * time.Second
	if s.wecomCheckInterval > 0 {
		heartbeatInterval = s.wecomCheckInterval
	}
	go func() {
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-ticker.C:
				curBot, curSec, curEnabled := s.wecomBotDaemonConfig(sessionCtx)
				if !curEnabled || curBot != botID || curSec != secret {
					if cErr := conn.Close(websocket.StatusNormalClosure, "config changed or disabled"); cErr != nil {
						slog.Debug("wecom bot close on config change", "error", cErr)
					}
					return
				}
				pingReqID := strings.ReplaceAll(uuid.NewString(), "-", "")
				pingPayload, mErr := json.Marshal(wsFrame{
					Cmd:     "ping",
					Headers: map[string]any{"req_id": pingReqID},
				})
				if mErr == nil {
					if _, pErr := active.sendAndWait(sessionCtx, pingReqID, pingPayload, 10*time.Second); pErr != nil {
						if cErr := conn.Close(websocket.StatusGoingAway, "ping failed"); cErr != nil {
							slog.Debug("wecom bot close on ping failure", "error", cErr)
						}
						return
					}
				}
			}
		}
	}()

	for {
		_, data, err := conn.Read(sessionCtx)
		if err != nil {
			return true, err
		}

		var frame map[string]any
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}

		// Deliver pending request-response replies first.
		if headers, ok := frame["headers"].(map[string]any); ok {
			if rid, _ := headers["req_id"].(string); rid != "" {
				if active.resolvePending(rid, frame) {
					continue
				}
			}
		}

		cmd, _ := frame["cmd"].(string)
		if cmd != "aibot_msg_callback" {
			continue
		}

		s.handleWeComMsgCallback(sessionCtx, botID, secret, frame, handler)
	}
}

func (s *Service) handleWeComMsgCallback(ctx context.Context, botID, secret string, frame map[string]any, handler WeComBotHandler) {
	body, _ := frame["body"].(map[string]any)
	if body == nil {
		return
	}
	msgType, _ := body["msgtype"].(string)
	if !strings.EqualFold(strings.TrimSpace(msgType), "text") {
		return
	}
	textObj, _ := body["text"].(map[string]any)
	if textObj == nil {
		return
	}
	rawText, _ := textObj["content"].(string)
	trimmed := strings.TrimSpace(rawText)
	// Strip leading @mention in group chats if present (e.g. "@xyhub 状态").
	if strings.HasPrefix(trimmed, "@") {
		if idx := strings.IndexAny(trimmed, " \t\n\u2005"); idx > 0 {
			trimmed = strings.TrimSpace(trimmed[idx+1:])
		}
	}
	if trimmed == "" {
		return
	}

	fromObj, _ := body["from"].(map[string]any)
	userID := ""
	if fromObj != nil {
		userID, _ = fromObj["userid"].(string)
		userID = strings.TrimSpace(userID)
	}

	chatTypeStr, _ := body["chattype"].(string)
	chatID, _ := body["chatid"].(string)
	chatID = strings.TrimSpace(chatID)

	chatType := 2
	if strings.EqualFold(strings.TrimSpace(chatTypeStr), "single") || chatTypeStr == "" {
		chatType = 1
		if userID != "" {
			chatID = userID
		}
	}
	if chatID == "" {
		return
	}

	allowed := s.wecomAllowedChatIDs(ctx)
	if !isWeComSenderAllowed(allowed, chatType, chatID, userID) {
		slog.Warn("wecom bot command rejected: sender/chat not in whitelist",
			"chat_type", chatType,
			"chat_id", chatID,
			"user_id", userID,
		)
		go func() {
			rCtx, rCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer rCancel()
			s.sendWeComReply(rCtx, botID, secret, chatType, chatID, buildWeComUnauthorizedReply(chatType, chatID, userID))
		}()
		return
	}
	if handler == nil {
		return
	}

	go func() {
		cmdCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		defer cancel()
		replyFn := func(md string) {
			rCtx, rCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer rCancel()
			s.sendWeComReply(rCtx, botID, secret, chatType, chatID, md)
		}
		resp := handler(cmdCtx, chatType, chatID, userID, trimmed, replyFn)
		if strings.TrimSpace(resp) != "" {
			replyFn(resp)
		}
	}()
}
