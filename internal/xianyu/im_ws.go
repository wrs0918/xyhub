package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/wrs0918/xyhub/internal/db"
)

const (
	WSURL       = "wss://wss-goofish.dingtalk.com/"
	IMTokenAPI  = "mtop.taobao.idlemessage.pc.login.token"
	LWPUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
)

// XianyuLive is a per-account Goofish DingTalk LWP WebSocket client.
type XianyuLive struct {
	AccountID         string
	MyID              string
	DeviceID          string
	HeartbeatInterval time.Duration
	WSURL             string
	MTOPOpts          *MTOPOptions

	OnMessage      func(ctx context.Context, frame map[string]any)
	OnCookieUpdate func(ctx context.Context, newCookie string) error
	OnStatusChange func(ctx context.Context, connected bool, errMsg string)

	mu        sync.Mutex
	cookie    string
	token     string
	conn      *websocket.Conn
	connected bool
	stopped   bool
	cancel    context.CancelFunc
}

// NewXianyuLive constructs a XianyuLive WebSocket client for the given account and cookie.
func NewXianyuLive(accountID, cookie string) (*XianyuLive, error) {
	cookies, _ := ParseCookie(cookie)
	myID := firstNonEmpty(cookies["unb"], cookies["munb"], accountID)
	if myID == "" {
		return nil, errors.New("Cookie 缺少 unb，请重新扫码登录")
	}
	acctID := firstNonEmpty(accountID, myID)
	return &XianyuLive{
		AccountID:         acctID,
		MyID:              myID,
		DeviceID:          GenerateDeviceID(myID),
		HeartbeatInterval: 15 * time.Second,
		WSURL:             WSURL,
		cookie:            cookie,
	}, nil
}

// Connected reports whether the WebSocket connection is currently active.
func (c *XianyuLive) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected && c.conn != nil && !c.stopped
}

// Cookie returns the latest cookie string held by this client.
func (c *XianyuLive) Cookie() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cookie
}

// RefreshToken fetches the LWP accessToken via mtop.taobao.idlemessage.pc.login.token v1.0.
// CRITICAL INVARIANT: MUST include {"appKey": "444e9908a51d1cb236a27862abc769c9", "deviceId": ...} in data.
func (c *XianyuLive) RefreshToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	curCookie := c.cookie
	c.mu.Unlock()

	opts := cloneMTOPOptions(c.MTOPOpts, func(cbCtx context.Context, nc string) error {
		c.mu.Lock()
		changed := nc != "" && nc != c.cookie
		if changed {
			c.cookie = nc
		}
		c.mu.Unlock()
		if changed && c.OnCookieUpdate != nil {
			return c.OnCookieUpdate(cbCtx, nc)
		}
		return nil
	})
	opts.Version = "1.0"

	res := MTOPCall(ctx, curCookie, IMTokenAPI, map[string]any{
		"appKey":   IMAppKey,
		"deviceId": c.DeviceID,
	}, opts)

	if res.Cookie != "" {
		c.mu.Lock()
		c.cookie = res.Cookie
		c.mu.Unlock()
	}

	if !res.Success {
		errMsg := firstNonEmpty(res.Error, "未知错误")
		if res.SessionExpired {
			return "", fmt.Errorf("闲鱼登录已失效（%s），请重新扫码登录", errMsg)
		}
		if res.RGV587 || res.RiskBlocked {
			return "", fmt.Errorf("闲鱼触发风控验证（%s）", errMsg)
		}
		return "", fmt.Errorf("获取闲鱼消息令牌失败：%s", errMsg)
	}

	token := strings.TrimSpace(mapStr(res.InnerData(), "accessToken"))
	if token == "" {
		return "", errors.New("闲鱼未返回消息 accessToken")
	}
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return token, nil
}

// Run connects to the Goofish LWP WebSocket, registers, maintains heartbeats, and dispatches frames.
func (c *XianyuLive) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.stopped = false
	c.cancel = cancel
	c.mu.Unlock()
	defer cancel()

	var errMsg string
	defer func() {
		c.mu.Lock()
		wasConn := c.connected
		c.connected = false
		conn := c.conn
		c.conn = nil
		c.mu.Unlock()
		if conn != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "bye")
		}
		if (wasConn || errMsg != "") && c.OnStatusChange != nil {
			c.OnStatusChange(context.Background(), false, errMsg)
		}
	}()

	token, err := c.RefreshToken(runCtx)
	if err != nil {
		errMsg = err.Error()
		return err
	}

	wsURL := c.WSURL
	if wsURL == "" {
		wsURL = WSURL
	}
	dialCtx, dialCancel := context.WithTimeout(runCtx, 30*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, nil)
	dialCancel()
	if err != nil {
		errMsg = err.Error()
		return err
	}
	conn.SetReadLimit(4 * 1024 * 1024)

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()

	initFrame := map[string]any{
		"lwp": "/reg",
		"headers": map[string]any{
			"cache-header": "app-key token ua wv",
			"app-key":      IMAppKey,
			"token":        token,
			"ua":           LWPUserAgent,
			"dt":           "j",
			"wv":           "im:3,au:3,sy:6",
			"sync":         "0,0;0;0;",
			"did":          c.DeviceID,
			"mid":          GenerateMID(),
		},
	}
	if err := c.writeJSON(runCtx, conn, initFrame); err != nil {
		errMsg = err.Error()
		return err
	}

	c.mu.Lock()
	c.connected = true
	c.mu.Unlock()
	if c.OnStatusChange != nil {
		c.OnStatusChange(runCtx, true, "")
	}

	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		interval := c.HeartbeatInterval
		if interval <= 0 {
			interval = 15 * time.Second
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if !c.Connected() {
					return
				}
				_ = c.writeJSON(runCtx, conn, map[string]any{
					"lwp":     "/!",
					"headers": map[string]any{"mid": GenerateMID()},
				})
			}
		}
	}()
	defer func() {
		cancel()
		<-hbDone
	}()

	for {
		_, data, err := conn.Read(runCtx)
		if err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			errMsg = err.Error()
			return err
		}
		var msg map[string]any
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if asString(msg["lwp"]) == "/!" {
			continue
		}
		headers := asMap(msg["headers"])
		mid := mapStr(headers, "mid")
		if mid != "" && strings.HasPrefix(asString(msg["lwp"]), "/s/") {
			_ = c.writeJSON(runCtx, conn, map[string]any{
				"code":    200,
				"headers": map[string]any{"mid": mid},
			})
		}
		if _, hasBody := msg["body"]; hasBody && c.OnMessage != nil {
			c.OnMessage(runCtx, msg)
		}
	}
}

// Stop cleanly closes the active WebSocket connection and stops heartbeats.
func (c *XianyuLive) Stop() {
	c.mu.Lock()
	c.stopped = true
	c.connected = false
	cancel := c.cancel
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "stop")
	}
}

// SendText sends a plain-text chat message over the LWP WebSocket.
func (c *XianyuLive) SendText(ctx context.Context, conversationID, receiverID, text string) error {
	msgText := strings.TrimSpace(text)
	if msgText == "" {
		return errors.New("消息内容不能为空")
	}
	c.mu.Lock()
	conn := c.conn
	ok := c.connected && conn != nil && !c.stopped
	c.mu.Unlock()
	if !ok {
		return errors.New("WebSocket 未连接")
	}

	cid := ensureGoofishJID(conversationID)
	rid := ensureGoofishJID(receiverID)
	myJID := ensureGoofishJID(c.MyID)

	contentBytes, err := marshalCompactJSON(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": msgText},
	})
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(contentBytes)
	frame := map[string]any{
		"lwp":     "/r/MessageSend/sendByReceiverScope",
		"headers": map[string]any{"mid": GenerateMID()},
		"body": []any{
			map[string]any{
				"uuid":                 GenerateUUID(),
				"cid":                  cid,
				"conversationType":     1,
				"content":              map[string]any{"contentType": 101, "custom": map[string]any{"type": 1, "data": encoded}},
				"redPointPolicy":       0,
				"extension":            map[string]any{"extJson": "{}"},
				"ctx":                  map[string]any{"appVersion": "1.0", "platform": "web"},
				"mtags":                map[string]any{},
				"msgReadStatusSetting": 1,
			},
			map[string]any{
				"actualReceivers": []string{rid, myJID},
			},
		},
	}
	if err := c.writeJSON(ctx, conn, frame); err != nil {
		c.mu.Lock()
		c.connected = false
		c.mu.Unlock()
		return err
	}
	return nil
}

func (c *XianyuLive) writeJSON(ctx context.Context, conn *websocket.Conn, payload any) error {
	raw, err := marshalCompactJSON(payload)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, raw)
}

func ensureGoofishJID(id string) string {
	id = strings.TrimSpace(id)
	if strings.Contains(id, "@") {
		return id
	}
	return id + "@goofish"
}

// ConnectionManager manages live LWP WebSocket connections for all enabled accounts.
type ConnectionManager struct {
	store     *db.Store
	guard     *RiskGuard
	onMessage func(ctx context.Context, accountDBID int64, frame map[string]any)

	mu      sync.Mutex
	clients map[int64]*XianyuLive
	cancels map[int64]context.CancelFunc
	wg      sync.WaitGroup
}

// NewConnectionManager creates a multi-account WebSocket connection manager.
func NewConnectionManager(store *db.Store, guard *RiskGuard, onMessage func(ctx context.Context, accountDBID int64, frame map[string]any)) *ConnectionManager {
	return &ConnectionManager{
		store:     store,
		guard:     guard,
		onMessage: onMessage,
		clients:   make(map[int64]*XianyuLive),
		cancels:   make(map[int64]context.CancelFunc),
	}
}

// IsConnected reports whether the given account DB ID currently has an active WebSocket.
func (m *ConnectionManager) IsConnected(accountDBID int64) bool {
	m.mu.Lock()
	c := m.clients[accountDBID]
	m.mu.Unlock()
	return c != nil && c.Connected()
}

// StartAll starts WebSocket connections for all enabled accounts when automation is enabled.
func (m *ConnectionManager) StartAll(ctx context.Context) error {
	if m.store == nil || m.store.DB == nil {
		return nil
	}
	enabled, err := m.store.IsAutomationEnabled(ctx, false)
	if err != nil || !enabled {
		return err
	}
	rows, err := m.store.DB.QueryContext(ctx, `SELECT id FROM accounts WHERE enabled = 1`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()
	for _, id := range ids {
		_ = m.StartAccount(ctx, id)
	}
	return nil
}

// StopAll stops all running account WebSocket loops and waits for cleanup.
func (m *ConnectionManager) StopAll(ctx context.Context) {
	m.mu.Lock()
	ids := make([]int64, 0, len(m.cancels))
	for id := range m.cancels {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.StopAccount(ctx, id)
	}
	m.wg.Wait()
}

// StartAccount starts the reconnect loop for a single account DB ID.
func (m *ConnectionManager) StartAccount(ctx context.Context, accountDBID int64) error {
	m.mu.Lock()
	if _, running := m.cancels[accountDBID]; running {
		m.mu.Unlock()
		return nil
	}
	loopCtx, cancel := context.WithCancel(context.Background())
	m.cancels[accountDBID] = cancel
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.runLoop(loopCtx, accountDBID)
	}()
	return nil
}

// StopAccount stops a single account's WebSocket connection.
func (m *ConnectionManager) StopAccount(ctx context.Context, accountDBID int64) {
	m.mu.Lock()
	cancel := m.cancels[accountDBID]
	delete(m.cancels, accountDBID)
	client := m.clients[accountDBID]
	delete(m.clients, accountDBID)
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if client != nil {
		client.Stop()
	}
	m.setStatus(ctx, accountDBID, false, "")
}

// SendText sends a plain-text chat message through the active WebSocket for accountDBID.
func (m *ConnectionManager) SendText(ctx context.Context, accountDBID int64, conversationID, receiverID, text string) error {
	m.mu.Lock()
	client := m.clients[accountDBID]
	m.mu.Unlock()
	if client == nil {
		return errors.New("账号 WebSocket 未连接")
	}
	return client.SendText(ctx, conversationID, receiverID, text)
}

func (m *ConnectionManager) runLoop(ctx context.Context, accountDBID int64) {
	delay := 5 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		var acctID, cookie string
		var enabled bool
		if m.store == nil || m.store.DB == nil {
			return
		}
		err := m.store.DB.QueryRowContext(ctx, `SELECT account_id, cookie, enabled FROM accounts WHERE id = ?`, accountDBID).
			Scan(&acctID, &cookie, &enabled)
		if err != nil || !enabled {
			return
		}
		autoOn, _ := m.store.IsAutomationEnabled(ctx, false)
		if !autoOn {
			return
		}

		client, err := NewXianyuLive(acctID, cookie)
		if err != nil {
			m.setStatus(ctx, accountDBID, false, err.Error())
			sleepWithCtx(ctx, 60*time.Second)
			continue
		}
		client.OnCookieUpdate = MakeCookieUpdater(m.store, accountDBID)
		client.OnStatusChange = func(cbCtx context.Context, connected bool, errMsg string) {
			m.setStatus(cbCtx, accountDBID, connected, errMsg)
		}
		client.OnMessage = func(cbCtx context.Context, frame map[string]any) {
			if m.store != nil && m.store.DB != nil {
				nowStr := db.FormatUTCTime(db.NowUTC())
				_, _ = m.store.DB.ExecContext(cbCtx, `UPDATE accounts SET last_seen_at = ? WHERE id = ?`, nowStr, accountDBID)
			}
			if m.onMessage != nil {
				m.onMessage(cbCtx, accountDBID, frame)
			}
		}

		m.mu.Lock()
		m.clients[accountDBID] = client
		m.mu.Unlock()

		started := time.Now()
		runErr := client.Run(ctx)
		if ctx.Err() != nil {
			return
		}

		if runErr != nil {
			errStr := runErr.Error()
			m.setStatus(ctx, accountDBID, false, errStr)
			if containsAny(errStr, []string{"登录已失效", "SESSION_EXPIRED", "风控", "RGV587"}) {
				if m.guard != nil {
					m.guard.InspectPlatformResultForRisk(ctx, m.store, accountDBID, map[string]any{
						"success":         false,
						"error":           errStr,
						"session_expired": strings.Contains(errStr, "登录已失效") || strings.Contains(errStr, "SESSION_EXPIRED"),
						"risk_control":    strings.Contains(errStr, "风控") || strings.Contains(errStr, "RGV587"),
					})
				}
				if delay < 60*time.Second {
					delay = 60 * time.Second
				}
			} else if time.Since(started) >= time.Minute {
				delay = 5 * time.Second
			}
			sleepWithCtx(ctx, delay)
			delay *= 2
			if delay > 300*time.Second {
				delay = 300 * time.Second
			}
		} else {
			if time.Since(started) >= time.Minute {
				delay = 5 * time.Second
			}
			sleepWithCtx(ctx, 5*time.Second)
		}
	}
}

func (m *ConnectionManager) setStatus(ctx context.Context, accountDBID int64, connected bool, errMsg string) {
	if m.store == nil || m.store.DB == nil {
		return
	}
	status := "offline"
	if connected {
		status = "online"
	} else if errMsg != "" {
		status = "error"
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	if connected {
		_, _ = m.store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET ws_connected = 1, status = ?, cookie_status = 'valid', last_error = '', last_seen_at = ?, updated_at = ?
			WHERE id = ?
		`, status, nowStr, nowStr, accountDBID)
	} else if errMsg != "" {
		_, _ = m.store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET ws_connected = 0, status = ?, last_error = ?, updated_at = ?
			WHERE id = ?
		`, status, truncateRunes(errMsg, 1000), nowStr, accountDBID)
	} else {
		_, _ = m.store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET ws_connected = 0, status = ?, updated_at = ?
			WHERE id = ?
		`, status, nowStr, accountDBID)
	}
}
