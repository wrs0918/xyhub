package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	WSURL              = "wss://wss-goofish.dingtalk.com/"
	IMTokenAPI         = "mtop.taobao.idlemessage.pc.login.token"
	LWPUserAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
	MaxSafeJSTimestamp = int64(9007199254740991)

	lwpMsgQueueSize   = 256
	lwpMsgWorkerCount = 4
	lwpMsgOverflowMax = 16
)

var (
	lwpRateLimitBackoff     = 2 * time.Second
	lwpReconnectWaitMax     = 3 * time.Second
	lwpReconnectPollStep    = 150 * time.Millisecond
	lwpInitialReconnectWait = 1 * time.Second
	lastSeenPersistCooldown = 5 * time.Second
	lwpProbeEveryTicks      = 12
	lwpProbeTimeout         = 8 * time.Second
	lwpMinHealthyLifetime   = 30 * time.Second
)

// XianyuLive is a per-account Goofish DingTalk LWP WebSocket client.
type XianyuLive struct {
	AccountID         string
	AccountDBID       int64
	MyID              string
	DeviceID          string
	HeartbeatInterval time.Duration
	WSURL             string
	MTOPOpts          *MTOPOptions

	OnMessage      func(ctx context.Context, frame map[string]any)
	OnCookieUpdate func(ctx context.Context, newCookie string) error
	OnStatusChange func(ctx context.Context, connected bool, errMsg string)
	OnSyncTooLong  func(ctx context.Context)

	mu         sync.Mutex
	writeMu    sync.Mutex
	cookie     string
	token      string
	conn       *websocket.Conn
	connected  bool
	stopped    bool
	connecting atomic.Bool
	cancel     context.CancelFunc

	pendingMu  sync.Mutex
	pending    map[string]chan map[string]any
	syncAcking atomic.Bool
}

// NewXianyuLive constructs a XianyuLive WebSocket client for the given account and cookie.
func NewXianyuLive(accountID, cookie string) (*XianyuLive, error) {
	return NewXianyuLiveWithDevice(accountID, cookie, "")
}

// NewXianyuLiveWithDevice constructs a XianyuLive WebSocket client reusing a persisted deviceID
// when non-empty (falling back to GenerateDeviceID(myID)).
func NewXianyuLiveWithDevice(accountID, cookie, deviceID string) (*XianyuLive, error) {
	cookies, _ := ParseCookie(cookie)
	myID := firstNonEmpty(cookies["unb"], cookies["munb"], accountID)
	if myID == "" {
		return nil, errors.New("Cookie 缺少 unb，请重新扫码登录")
	}
	acctID := firstNonEmpty(accountID, myID)
	devID := strings.TrimSpace(deviceID)
	if devID == "" {
		devID = GenerateDeviceID(myID)
	}
	return &XianyuLive{
		AccountID:         acctID,
		MyID:              myID,
		DeviceID:          devID,
		HeartbeatInterval: 15 * time.Second,
		WSURL:             WSURL,
		cookie:            cookie,
		pending:           make(map[string]chan map[string]any),
	}, nil
}

func (c *XianyuLive) accountDBID() int64 {
	if c == nil {
		return 0
	}
	if c.AccountDBID > 0 {
		return c.AccountDBID
	}
	if c.MTOPOpts != nil && c.MTOPOpts.AccountDBID > 0 {
		return c.MTOPOpts.AccountDBID
	}
	return 0
}

// Connected reports whether the WebSocket connection is currently active.
func (c *XianyuLive) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected && c.conn != nil && !c.stopped
}

// waitUntilConnected waits up to lwpReconnectWaitMax when Run is actively mid-handshake
// so callers racing a brief connect/reconnect window don't immediately fail with "WebSocket 未连接".
func (c *XianyuLive) waitUntilConnected(ctx context.Context) bool {
	if c.Connected() {
		return true
	}
	c.mu.Lock()
	stopped := c.stopped
	c.mu.Unlock()
	if stopped || !c.connecting.Load() || lwpReconnectWaitMax <= 0 {
		return false
	}
	step := lwpReconnectPollStep
	if step <= 0 {
		step = 100 * time.Millisecond
	}
	deadline := time.Now().Add(lwpReconnectWaitMax)
	timer := time.NewTimer(step)
	defer timer.Stop()
	for {
		if c.Connected() {
			return true
		}
		c.mu.Lock()
		stopped = c.stopped
		c.mu.Unlock()
		if stopped || !c.connecting.Load() || time.Now().After(deadline) {
			return c.Connected()
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return c.Connected()
		}
		wait := step
		if rem < wait {
			wait = rem
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
	}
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

// CallLWP sends an LWP RPC request frame and waits for the correlated response by mid.
func (c *XianyuLive) CallLWP(ctx context.Context, lwpPath string, headers map[string]any, body []any) (map[string]any, error) {
	if lwpPath != "/reg" && !c.Connected() {
		_ = c.waitUntilConnected(ctx)
	}
	c.mu.Lock()
	conn := c.conn
	stopped := c.stopped
	connected := c.connected
	c.mu.Unlock()
	if conn == nil || stopped || (lwpPath != "/reg" && !connected) {
		return nil, errors.New("WebSocket 未连接")
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
	}

	mid := GenerateMID()
	mergedHeaders := make(map[string]any, len(headers)+1)
	for k, v := range headers {
		mergedHeaders[k] = v
	}
	mergedHeaders["mid"] = mid

	frame := map[string]any{
		"lwp":     lwpPath,
		"headers": mergedHeaders,
	}
	if !(body == nil && lwpPath == "/reg") {
		if body == nil {
			frame["body"] = []any{}
		} else {
			frame["body"] = body
		}
	}

	respCh := make(chan map[string]any, 1)
	c.pendingMu.Lock()
	if c.pending == nil {
		c.pending = make(map[string]chan map[string]any)
	}
	c.pending[mid] = respCh
	c.pendingMu.Unlock()

	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, mid)
		c.pendingMu.Unlock()
	}()

	if err := c.writeJSON(ctx, conn, frame); err != nil {
		return nil, fmt.Errorf("LWP %s 发送失败: %w", lwpPath, err)
	}

	select {
	case resp, ok := <-respCh:
		if !ok || resp == nil {
			return nil, fmt.Errorf("LWP %s 连接已断开", lwpPath)
		}
		code := asInt(resp["code"])
		if code != 200 {
			reason := firstNonEmpty(asString(resp["reason"]), mapStr(asMap(resp["headers"]), "reason"))
			hdrBytes, _ := json.Marshal(resp["headers"])
			return resp, fmt.Errorf("LWP %s 返回非 200 (code=%d, reason=%q, headers=%s)", lwpPath, code, reason, string(hdrBytes))
		}
		return resp, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("LWP %s 超时或已取消: %w", lwpPath, ctx.Err())
	}
}

func (c *XianyuLive) clearPending() {
	c.pendingMu.Lock()
	for mid, ch := range c.pending {
		delete(c.pending, mid)
		close(ch)
	}
	c.pendingMu.Unlock()
}

func (c *XianyuLive) ackSyncHead(ctx context.Context, triggerCallback bool) {
	if !c.syncAcking.CompareAndSwap(false, true) {
		return
	}
	defer c.syncAcking.Store(false)

	ackCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	resp, err := c.CallLWP(ackCtx, "/r/SyncStatus/getState", nil, []any{map[string]any{"topic": "sync"}})
	if err != nil || resp == nil || resp["body"] == nil {
		return
	}
	if _, ackErr := c.CallLWP(ackCtx, "/r/SyncStatus/ackDiff", nil, []any{resp["body"]}); ackErr != nil {
		slog.Debug("lwp sync ackDiff failed", "err", ackErr)
	}

	if triggerCallback && c.OnSyncTooLong != nil {
		c.OnSyncTooLong(ctx)
	}
}

// Run connects to the Goofish LWP WebSocket, registers, maintains heartbeats, and dispatches frames.
func (c *XianyuLive) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.stopped = false
	c.cancel = cancel
	c.mu.Unlock()
	c.connecting.Store(true)
	defer c.connecting.Store(false)
	defer cancel()

	var errMsg string
	defer func() {
		c.connecting.Store(false)
		c.mu.Lock()
		wasConn := c.connected
		c.connected = false
		conn := c.conn
		c.conn = nil
		c.mu.Unlock()
		c.clearPending()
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
	dialOpts := &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin":     []string{"https://www.goofish.com"},
			"User-Agent": []string{LWPUserAgent},
		},
	}
	if proxyClient, pErr := ResolveAccountHTTPClient(runCtx, getGlobalProxyStore(), c.accountDBID(), nil); pErr != nil {
		errMsg = pErr.Error()
		return pErr
	} else if proxyClient != nil {
		dialOpts.HTTPClient = proxyClient
	}
	dialCtx, dialCancel := context.WithTimeout(runCtx, 30*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, dialOpts)
	dialCancel()
	if err != nil {
		errMsg = err.Error()
		return err
	}
	conn.SetReadLimit(4 * 1024 * 1024)

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()

	// Decouple OnMessage from conn.Read via a bounded worker pool + semaphore-guarded overflow
	// so OnMessage calling CallLWP (e.g. SendText / CreateSingleConversation / Fulfill) NEVER
	// self-deadlocks conn.Read, never causes head-of-line blocking, and never drops payment frames.
	msgQueue := make(chan map[string]any, lwpMsgQueueSize)
	overflowSem := make(chan struct{}, lwpMsgOverflowMax)
	var dispatchWg sync.WaitGroup
	deliverMessage := func(frame map[string]any) {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("xianyu lwp ws dispatch worker panic recovered",
					"panic", r,
					"stack", string(debug.Stack()),
				)
			}
		}()
		if fn := c.OnMessage; fn != nil {
			fn(runCtx, frame)
		}
	}
	for w := 0; w < lwpMsgWorkerCount; w++ {
		dispatchWg.Add(1)
		go func() {
			defer dispatchWg.Done()
			for frame := range msgQueue {
				if runCtx.Err() != nil {
					continue
				}
				deliverMessage(frame)
			}
		}()
	}

	readErrCh := make(chan error, 1)
	go func() {
		defer close(msgQueue)
		defer c.clearPending()
		for {
			_, data, rErr := conn.Read(runCtx)
			if rErr != nil {
				readErrCh <- rErr
				return
			}
			var msg map[string]any
			if err := UnmarshalJSONPreserveInts(data, &msg); err != nil {
				continue
			}
			lwp := asString(msg["lwp"])
			if lwp == "/!" {
				continue
			}
			headers := asMap(msg["headers"])
			mid := mapStr(headers, "mid")
			if strings.HasPrefix(lwp, "/s/") {
				if mid != "" {
					_ = c.writeJSON(runCtx, conn, map[string]any{
						"code":    200,
						"headers": map[string]any{"mid": mid},
					})
				}
				syncExtra := asMap(asMap(msg["body"])["syncExtraType"])
				if t := asInt(syncExtra["type"]); t == 1 || t == 2 {
					go c.ackSyncHead(runCtx, true)
					continue
				}
				if _, hasBody := msg["body"]; hasBody && c.OnMessage != nil {
					select {
					case msgQueue <- msg:
					default:
						dispatchWg.Add(1)
						go func(m map[string]any) {
							defer dispatchWg.Done()
							select {
							case overflowSem <- struct{}{}:
								defer func() { <-overflowSem }()
							case <-runCtx.Done():
								return
							}
							if runCtx.Err() != nil {
								return
							}
							deliverMessage(m)
						}(msg)
					}
				}
				continue
			}
			if mid != "" {
				c.pendingMu.Lock()
				ch, ok := c.pending[mid]
				if ok {
					delete(c.pending, mid)
				}
				c.pendingMu.Unlock()
				if ok {
					select {
					case ch <- msg:
					default:
					}
					continue
				}
			}
		}
	}()

	regHeaders := map[string]any{
		"cache-header": "app-key token ua wv",
		"app-key":      IMAppKey,
		"token":        token,
		"ua":           LWPUserAgent,
		"dt":           "j",
		"wv":           "im:3,au:3,sy:6",
		"sync":         "0,0;0;0;",
		"did":          c.DeviceID,
	}
	if _, err := c.CallLWP(runCtx, "/reg", regHeaders, nil); err != nil {
		errMsg = err.Error()
		cancel()
		_ = conn.Close(websocket.StatusNormalClosure, "reg failed")
		<-readErrCh
		dispatchWg.Wait()
		return err
	}

	c.mu.Lock()
	c.connected = true
	c.mu.Unlock()
	c.connecting.Store(false)
	if c.OnStatusChange != nil {
		c.OnStatusChange(runCtx, true, "")
	}

	go c.ackSyncHead(runCtx, false)

	hbDone := make(chan struct{})
	hbErrCh := make(chan error, 1)
	go func() {
		defer close(hbDone)
		interval := c.HeartbeatInterval
		if interval <= 0 {
			interval = 15 * time.Second
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		tickCount := 0
		consecutiveAuthFails := 0
		consecutiveProbeFails := 0
		probeEvery := lwpProbeEveryTicks
		if probeEvery <= 0 {
			probeEvery = 12
		}
		probeTimeout := lwpProbeTimeout
		if probeTimeout <= 0 {
			probeTimeout = 8 * time.Second
		}
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if !c.Connected() {
					return
				}
				if err := c.writeJSON(runCtx, conn, map[string]any{
					"lwp":     "/!",
					"headers": map[string]any{"mid": GenerateMID()},
				}); err != nil {
					hbErr := fmt.Errorf("LWP 心跳写错，强制断开重连：%w", err)
					select {
					case hbErrCh <- hbErr:
					default:
					}
					cancel()
					_ = conn.Close(websocket.StatusNormalClosure, "lwp heartbeat write failed")
					return
				}
				tickCount++
				// Every 3 minutes (every 12th 15s tick), actively probe LWP session auth state
				// so zombie connections (TCP alive but LWP session expired or half-open) are torn down cleanly.
				if tickCount%probeEvery == 0 {
					probeCtx, probeCancel := context.WithTimeout(runCtx, probeTimeout)
					probeResp, probeErr := c.CallLWP(probeCtx, "/r/SyncStatus/getState", nil, []any{map[string]any{"topic": "sync"}})
					probeCancel()
					if probeErr == nil {
						consecutiveAuthFails = 0
						consecutiveProbeFails = 0
					} else if isLWPAuthProbeError(probeResp, probeErr) {
						consecutiveAuthFails++
						if consecutiveAuthFails >= 2 {
							authErr := errors.New("LWP 会话鉴权失效，触发重连校验")
							select {
							case hbErrCh <- authErr:
							default:
							}
							cancel()
							_ = conn.Close(websocket.StatusNormalClosure, "lwp auth expired")
							return
						}
					} else {
						consecutiveProbeFails++
						if consecutiveProbeFails >= 2 {
							netErr := fmt.Errorf("LWP 探活连续超时/网络失败，强制断开重连：%w", probeErr)
							select {
							case hbErrCh <- netErr:
							default:
							}
							cancel()
							_ = conn.Close(websocket.StatusNormalClosure, "lwp probe timeout")
							return
						}
					}
				}
			}
		}
	}()
	defer func() {
		cancel()
		<-hbDone
		dispatchWg.Wait()
	}()

	rErr := <-readErrCh
	select {
	case authErr := <-hbErrCh:
		errMsg = authErr.Error()
		return authErr
	default:
	}
	if runCtx.Err() != nil {
		return nil
	}
	errMsg = rErr.Error()
	return rErr
}

// Stop cleanly closes the active WebSocket connection and stops heartbeats.
func (c *XianyuLive) Stop() {
	c.connecting.Store(false)
	c.mu.Lock()
	c.stopped = true
	c.connected = false
	cancel := c.cancel
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()

	c.clearPending()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "stop")
	}
}

// ListConversationsPagination calls /r/Conversation/listNewestPagination over LWP.
// Retries up to 3 times with backoff if body.code == "400600001" (rate-limit).
func (c *XianyuLive) ListConversationsPagination(ctx context.Context, cursorMs int64, limit int) (userConvs []map[string]any, nextCursor int64, hasMore bool, err error) {
	if cursorMs <= 0 {
		cursorMs = MaxSafeJSTimestamp
	}
	if limit <= 0 {
		limit = 30
	}
	var resp map[string]any
	for attempt := 0; attempt < 3; attempt++ {
		resp, err = c.CallLWP(ctx, "/r/Conversation/listNewestPagination", nil, []any{cursorMs, limit})
		if err != nil {
			return nil, 0, false, err
		}
		body := asMap(resp["body"])
		if strings.TrimSpace(asString(body["code"])) == "400600001" {
			if attempt < 2 {
				select {
				case <-ctx.Done():
					return nil, 0, false, ctx.Err()
				case <-time.After(lwpRateLimitBackoff):
				}
				continue
			}
			return nil, 0, false, fmt.Errorf("LWP listNewestPagination 触发频率限制 (400600001)")
		}
		for _, raw := range asSlice(body["userConvs"]) {
			if m := asMap(raw); m != nil {
				userConvs = append(userConvs, m)
			}
		}
		hasMore = asBool(body["hasMore"])
		nextCursor = asInt64(body["nextCursor"])
		return userConvs, nextCursor, hasMore, nil
	}
	return nil, 0, false, fmt.Errorf("LWP listNewestPagination 触发频率限制 (400600001)")
}

// ListUserMessages calls /r/MessageManager/listUserMessages over LWP.
func (c *XianyuLive) ListUserMessages(ctx context.Context, conversationID string, cursorMs int64, count int) (models []map[string]any, nextCursor int64, hasMore bool, err error) {
	if cursorMs <= 0 {
		cursorMs = MaxSafeJSTimestamp
	}
	if count <= 0 {
		count = 30
	}
	resp, err := c.CallLWP(ctx, "/r/MessageManager/listUserMessages", nil, []any{
		ensureGoofishJID(conversationID),
		false,
		cursorMs,
		count,
		false,
	})
	if err != nil {
		return nil, 0, false, err
	}
	body := asMap(resp["body"])
	for _, raw := range asSlice(body["userMessageModels"]) {
		if m := asMap(raw); m != nil {
			models = append(models, m)
		}
	}
	hasMore = asBool(body["hasMore"])
	nextCursor = asInt64(body["nextCursor"])
	return models, nextCursor, hasMore, nil
}

// CreateSingleConversation calls /r/SingleChatConversation/create to get or create a 1:1 conversation ID.
func (c *XianyuLive) CreateSingleConversation(ctx context.Context, peerUID, itemID, orderNo string) (string, error) {
	myID := stripGoofishDomain(c.MyID)
	peerID := stripGoofishDomain(peerUID)
	if myID == "" || peerID == "" {
		return "", errors.New("创建单聊会话失败：缺少己方或对方用户 ID")
	}

	first, second := myID, peerID
	myNum, err1 := strconv.ParseInt(myID, 10, 64)
	peerNum, err2 := strconv.ParseInt(peerID, 10, 64)
	if err1 == nil && err2 == nil {
		if peerNum < myNum {
			first, second = peerID, myID
		}
	} else if peerID < myID {
		first, second = peerID, myID
	}

	resp, err := c.CallLWP(ctx, "/r/SingleChatConversation/create", nil, []any{
		map[string]any{
			"pairFirst":  first + "@goofish",
			"pairSecond": second + "@goofish",
			"bizType":    "1",
			"extension": map[string]string{
				"itemId":  strings.TrimSpace(itemID),
				"orderId": strings.TrimSpace(orderNo),
				"source":  "",
			},
			"ctx": map[string]string{
				"appVersion": "1.0",
				"platform":   "web",
			},
		},
	})
	if err != nil {
		return "", err
	}
	body := asMap(resp["body"])
	cid := firstNonEmpty(
		mapStr(asMap(body["singleChatConversation"]), "cid"),
		mapStr(body, "cid"),
	)
	cid = stripGoofishDomain(cid)
	if cid == "" {
		return "", errors.New("创建单聊会话未返回有效 cid")
	}
	return cid, nil
}

// SendTextWithID sends a plain-text chat message over the LWP WebSocket and returns
// the canonical server messageId if present in the response body.
func (c *XianyuLive) SendTextWithID(ctx context.Context, conversationID, receiverID, text string) (string, error) {
	msgText := strings.TrimSpace(text)
	if msgText == "" {
		return "", errors.New("消息内容不能为空")
	}
	if !c.waitUntilConnected(ctx) {
		return "", errors.New("WebSocket 未连接")
	}

	cidRaw := stripGoofishDomain(conversationID)
	ridRaw := stripGoofishDomain(receiverID)
	if cidRaw == "" && ridRaw != "" {
		created, err := c.CreateSingleConversation(ctx, ridRaw, "", "")
		if err != nil {
			return "", fmt.Errorf("缺少会话 conversation_id 且无法创建单聊会话: %w", err)
		}
		cidRaw = created
	}
	if cidRaw == "" {
		return "", errors.New("缺少会话 conversation_id 且无法创建单聊会话")
	}

	cid := ensureGoofishJID(cidRaw)
	rid := ensureGoofishJID(ridRaw)
	myJID := ensureGoofishJID(stripGoofishDomain(c.MyID))

	contentBytes, err := marshalCompactJSON(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": msgText},
	})
	if err != nil {
		return "", err
	}
	encoded := base64.StdEncoding.EncodeToString(contentBytes)
	receivers := []string{myJID}
	if ridRaw != "" {
		receivers = []string{rid, myJID}
	}
	body := []any{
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
			"actualReceivers": receivers,
		},
	}
	resp, err := c.CallLWP(ctx, "/r/MessageSend/sendByReceiverScope", nil, body)
	if err != nil {
		return "", err
	}
	if rejectErr := inspectSendTextBodyError(resp["body"]); rejectErr != nil {
		return "", rejectErr
	}
	return extractSentMessageID(resp["body"]), nil
}

// SendText sends a plain-text chat message over the LWP WebSocket.
func (c *XianyuLive) SendText(ctx context.Context, conversationID, receiverID, text string) error {
	_, err := c.SendTextWithID(ctx, conversationID, receiverID, text)
	return err
}

// RecallMessage recalls a previously sent message over the LWP WebSocket.
// Uses /r/MessageManager/recallMessageByFeature first, falling back to /r/MessageManager/recallMessage.
func (c *XianyuLive) RecallMessage(ctx context.Context, conversationID, messageID, originText string) error {
	msgID := strings.TrimSpace(messageID)
	if msgID == "" {
		return errors.New("缺少有效的平台消息 ID")
	}
	if !c.waitUntilConnected(ctx) {
		return errors.New("WebSocket 未连接")
	}
	myJID := ensureGoofishJID(stripGoofishDomain(c.MyID))
	recallFeature := map[string]any{
		"showRecallStatusSetting": 1,
		"operatorType":            0,
		"operatorUid":             myJID,
		"code":                    "200",
		"extension": map[string]string{
			"originContentType": "1",
			"textContent":       originText,
		},
	}
	resp, err := c.CallLWP(ctx, "/r/MessageManager/recallMessageByFeature", nil, []any{
		map[string]any{},
		msgID,
		recallFeature,
	})
	if err != nil {
		resp, err = c.CallLWP(ctx, "/r/MessageManager/recallMessage", nil, []any{msgID})
		if err != nil {
			return err
		}
	}
	if rejectErr := inspectLWPActionBodyError(resp["body"], "撤回消息"); rejectErr != nil {
		return rejectErr
	}
	return nil
}

// MarkRead clears the conversation red point and marks incoming messages as read on Goofish LWP.
func (c *XianyuLive) MarkRead(ctx context.Context, conversationID, lastMessageID string, unreadInMessageIDs []string) {
	if !c.Connected() {
		return
	}
	cidRaw := stripGoofishDomain(conversationID)
	lastID := strings.TrimSpace(lastMessageID)
	if cidRaw != "" && lastID != "" {
		if _, err := c.CallLWP(ctx, "/r/Conversation/clearRedPoint", nil, []any{
			[]any{
				map[string]any{
					"cid":       ensureGoofishJID(cidRaw),
					"messageId": lastID,
				},
			},
		}); err != nil {
			slog.Debug("lwp clearRedPoint failed", "conversation_id", cidRaw, "err", err)
		}
	}
	if len(unreadInMessageIDs) > 0 {
		cleaned := make([]string, 0, len(unreadInMessageIDs))
		for _, id := range unreadInMessageIDs {
			if s := strings.TrimSpace(id); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		if len(cleaned) > 0 {
			if _, err := c.CallLWP(ctx, "/r/MessageStatus/read", nil, []any{cleaned}); err != nil {
				slog.Debug("lwp mark messages read failed", "conversation_id", cidRaw, "err", err)
			}
		}
	}
}

func extractSentMessageID(rawBody any) string {
	var extractFromMap func(m map[string]any, depth int) string
	extractFromMap = func(m map[string]any, depth int) string {
		if m == nil || depth > 3 {
			return ""
		}
		if id := normalizeIMMessageID(m["messageId"]); id != "" {
			return id
		}
		if sub := asMap(m["1"]); sub != nil {
			if id := extractFromMap(sub, depth+1); id != "" {
				return id
			}
		} else if id := normalizeIMMessageID(m["1"]); id != "" {
			return id
		}
		for _, k := range []string{"message", "data", "result"} {
			if sub := asMap(m[k]); sub != nil {
				if id := extractFromMap(sub, depth+1); id != "" {
					return id
				}
			}
		}
		return ""
	}

	if m := asMap(rawBody); m != nil {
		return extractFromMap(m, 0)
	}
	for _, item := range asSlice(rawBody) {
		if m := asMap(item); m != nil {
			if id := extractFromMap(m, 0); id != "" {
				return id
			}
		}
	}
	return ""
}

func inspectSendTextBodyError(rawBody any) error {
	return inspectLWPActionBodyError(rawBody, "发送消息")
}

func inspectLWPActionBodyError(rawBody any, actionLabel string) error {
	if strings.TrimSpace(actionLabel) == "" {
		actionLabel = "操作"
	}
	checkMap := func(m map[string]any) error {
		if m == nil {
			return nil
		}
		reason := strings.TrimSpace(mapStr(m, "reason"))
		code := strings.TrimSpace(asString(m["code"]))
		codeUpper := strings.ToUpper(code)
		isFailCode := code != "" && code != "0" && code != "200" && codeUpper != "OK" && codeUpper != "SUCCESS"
		if reason != "" || isFailCode {
			if reason != "" && code != "" {
				return fmt.Errorf("闲鱼拒绝%s: %s (%s)", actionLabel, reason, code)
			}
			if reason != "" {
				return fmt.Errorf("闲鱼拒绝%s: %s", actionLabel, reason)
			}
			return fmt.Errorf("闲鱼拒绝%s: code=%s", actionLabel, code)
		}
		return nil
	}
	if m := asMap(rawBody); m != nil {
		return checkMap(m)
	}
	for _, item := range asSlice(rawBody) {
		if err := checkMap(asMap(item)); err != nil {
			return err
		}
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
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return conn.Write(writeCtx, websocket.MessageText, raw)
}

func ensureGoofishJID(id string) string {
	id = strings.TrimSpace(id)
	if strings.Contains(id, "@") {
		return id
	}
	return id + "@goofish"
}

func isLWPAuthProbeError(resp map[string]any, err error) bool {
	if err == nil {
		return false
	}
	if resp != nil {
		code := asInt(resp["code"])
		if code >= 400 && code < 500 {
			return true
		}
		if code != 0 && code != 200 {
			reason := strings.ToLower(firstNonEmpty(asString(resp["reason"]), mapStr(asMap(resp["headers"]), "reason")))
			if containsAny(reason, []string{"auth", "token", "session", "login", "expired", "invalid", "unauth", "400", "401", "403"}) {
				return true
			}
		}
	}
	errLower := strings.ToLower(err.Error())
	return strings.Contains(errLower, "返回非 200") && containsAny(errLower, []string{"code=400", "code=401", "code=403", "auth", "token", "session"})
}
