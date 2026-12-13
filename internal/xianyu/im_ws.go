package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/wrs0918/xyhub/internal/db"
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
	dialCtx, dialCancel := context.WithTimeout(runCtx, 30*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin":     []string{"https://www.goofish.com"},
			"User-Agent": []string{LWPUserAgent},
		},
	})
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

// ConnectionManager manages live LWP WebSocket connections for all enabled accounts.
type ConnectionManager struct {
	store     *db.Store
	guard     *RiskGuard
	onMessage func(ctx context.Context, accountDBID int64, frame map[string]any)

	OnSyncTooLong func(ctx context.Context, accountDBID int64)
	WSURL         string
	MTOPOpts      *MTOPOptions

	mu         sync.Mutex
	clients    map[int64]*XianyuLive
	cancels    map[int64]context.CancelFunc
	loopSeq    uint64
	loopTokens map[int64]uint64
	lastSeenAt map[int64]time.Time
	wg         sync.WaitGroup
}

// NewConnectionManager creates a multi-account WebSocket connection manager.
func NewConnectionManager(store *db.Store, guard *RiskGuard, onMessage func(ctx context.Context, accountDBID int64, frame map[string]any)) *ConnectionManager {
	return &ConnectionManager{
		store:      store,
		guard:      guard,
		onMessage:  onMessage,
		clients:    make(map[int64]*XianyuLive),
		cancels:    make(map[int64]context.CancelFunc),
		loopTokens: make(map[int64]uint64),
		lastSeenAt: make(map[int64]time.Time),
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
	rows, err := m.store.Reader().QueryContext(ctx, `
		SELECT id FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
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
	if m.loopTokens == nil {
		m.loopTokens = make(map[int64]uint64)
	}
	m.loopSeq++
	tok := m.loopSeq
	loopCtx, cancel := context.WithCancel(context.Background())
	m.cancels[accountDBID] = cancel
	m.loopTokens[accountDBID] = tok
	m.mu.Unlock()

	m.wg.Add(1)
	go func(myTok uint64) {
		defer func() {
			m.mu.Lock()
			if m.loopTokens[accountDBID] == myTok {
				delete(m.cancels, accountDBID)
				delete(m.loopTokens, accountDBID)
				delete(m.clients, accountDBID)
			}
			m.mu.Unlock()
			m.wg.Done()
		}()
		m.runLoop(loopCtx, accountDBID)
	}(tok)
	return nil
}

// StopAccount stops a single account's WebSocket connection.
func (m *ConnectionManager) StopAccount(ctx context.Context, accountDBID int64) {
	m.mu.Lock()
	cancel := m.cancels[accountDBID]
	delete(m.cancels, accountDBID)
	delete(m.loopTokens, accountDBID)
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

// ForceReconnect tears down any existing WebSocket loop/client for accountDBID and restarts it
// if the account is enabled and automation is turned on.
func (m *ConnectionManager) ForceReconnect(ctx context.Context, accountDBID int64) {
	if m == nil || accountDBID <= 0 {
		return
	}
	m.StopAccount(ctx, accountDBID)
	if m.store == nil || m.store.DB == nil {
		return
	}
	var enabled bool
	if err := m.store.Reader().QueryRowContext(ctx, `SELECT enabled FROM accounts WHERE id = ?`, accountDBID).Scan(&enabled); err != nil || !enabled {
		return
	}
	autoOn, err := m.store.IsAutomationEnabled(ctx, false)
	if err != nil || !autoOn {
		return
	}
	_ = m.StartAccount(ctx, accountDBID)
}

// SetOnMessage updates the live WebSocket frame handler callback.
func (m *ConnectionManager) SetOnMessage(fn func(ctx context.Context, accountDBID int64, frame map[string]any)) {
	m.mu.Lock()
	m.onMessage = fn
	m.mu.Unlock()
}

func isTransientLWPConnError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "websocket 未连接") ||
		strings.Contains(msg, "连接已断开") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "closed network connection") ||
		strings.Contains(msg, "eof")
}

func (m *ConnectionManager) waitManagedClient(ctx context.Context, accountDBID int64) *XianyuLive {
	m.mu.Lock()
	existing := m.clients[accountDBID]
	_, managed := m.cancels[accountDBID]
	m.mu.Unlock()
	if existing != nil && existing.Connected() {
		return existing
	}
	if !managed || lwpReconnectWaitMax <= 0 {
		return nil
	}
	step := lwpReconnectPollStep
	if step <= 0 {
		step = 100 * time.Millisecond
	}
	deadline := time.Now().Add(lwpReconnectWaitMax)
	timer := time.NewTimer(step)
	defer timer.Stop()
	for {
		m.mu.Lock()
		existing = m.clients[accountDBID]
		_, managed = m.cancels[accountDBID]
		m.mu.Unlock()
		if existing != nil && existing.Connected() {
			return existing
		}
		if !managed || time.Now().After(deadline) {
			return nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil
		}
		wait := step
		if rem < wait {
			wait = rem
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}

// WithClient executes fn with an active XianyuLive client for accountDBID.
// Reuses the persistent managed client if connected (waiting briefly if mid-reconnect);
// otherwise opens an ephemeral LWP connection.
func (m *ConnectionManager) WithClient(ctx context.Context, accountDBID int64, fn func(ctx context.Context, cli *XianyuLive) error) error {
	if fn == nil {
		return nil
	}
	if existing := m.waitManagedClient(ctx, accountDBID); existing != nil {
		err := fn(ctx, existing)
		if err == nil || !isTransientLWPConnError(err) || ctx.Err() != nil {
			return err
		}
		// Managed socket dropped mid-RPC; wait briefly for reconnect and retry once before opening ephemeral.
		if retryCli := m.waitManagedClient(ctx, accountDBID); retryCli != nil {
			return fn(ctx, retryCli)
		}
	}

	m.mu.Lock()
	wsURL := m.WSURL
	mtopOpts := m.MTOPOpts
	m.mu.Unlock()

	if m.store == nil || m.store.DB == nil {
		return errors.New("账号 WebSocket 未连接")
	}
	var acctID, cookie string
	err := m.store.Reader().QueryRowContext(ctx, `SELECT account_id, cookie FROM accounts WHERE id = ?`, accountDBID).
		Scan(&acctID, &cookie)
	if err != nil {
		return fmt.Errorf("加载账号失败: %w", err)
	}
	if strings.TrimSpace(cookie) == "" {
		return errors.New("账号未配置 Cookie")
	}

	myID := firstNonEmpty(ExtractAccountID(cookie), acctID)
	deviceID := EnsureAccountDeviceID(ctx, m.store, accountDBID, myID)
	cli, err := NewXianyuLiveWithDevice(acctID, cookie, deviceID)
	if err != nil {
		return err
	}
	if wsURL != "" {
		cli.WSURL = wsURL
	}
	if mtopOpts != nil {
		cli.MTOPOpts = mtopOpts
	}
	cli.OnCookieUpdate = MakeCookieUpdater(m.store, accountDBID)

	readyCh := make(chan struct{})
	var readyOnce sync.Once
	cli.OnStatusChange = func(_ context.Context, connected bool, _ string) {
		if connected {
			readyOnce.Do(func() { close(readyCh) })
		}
	}

	ephCtx, ephCancel := context.WithCancel(ctx)
	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- cli.Run(ephCtx)
	}()
	defer func() {
		cli.Stop()
		ephCancel()
		<-runErrCh
	}()

	connectTimeout := 15 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < connectTimeout {
			connectTimeout = rem
		}
	}
	timer := time.NewTimer(connectTimeout)
	defer timer.Stop()

	select {
	case <-readyCh:
		return fn(ctx, cli)
	case rErr := <-runErrCh:
		if rErr != nil {
			return rErr
		}
		return errors.New("临时 LWP 连接已提前关闭")
	case <-timer.C:
		return errors.New("临时 LWP 连接超时")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CreateSingleConversation gets or creates a 1:1 Goofish conversation ID via LWP.
func (m *ConnectionManager) CreateSingleConversation(ctx context.Context, accountDBID int64, peerUID, itemID, orderNo string) (string, error) {
	var cid string
	err := m.WithClient(ctx, accountDBID, func(cctx context.Context, cli *XianyuLive) error {
		var cErr error
		cid, cErr = cli.CreateSingleConversation(cctx, peerUID, itemID, orderNo)
		return cErr
	})
	return cid, err
}

// SendTextWithID sends a plain-text chat message through the active WebSocket (or ephemeral LWP connection) for accountDBID
// and returns the canonical server messageId if present in the response body.
func (m *ConnectionManager) SendTextWithID(ctx context.Context, accountDBID int64, conversationID, receiverID, text string) (string, error) {
	var msgID string
	err := m.WithClient(ctx, accountDBID, func(cctx context.Context, cli *XianyuLive) error {
		var sErr error
		msgID, sErr = cli.SendTextWithID(cctx, conversationID, receiverID, text)
		return sErr
	})
	return msgID, err
}

// SendText sends a plain-text chat message through the active WebSocket (or ephemeral LWP connection) for accountDBID.
func (m *ConnectionManager) SendText(ctx context.Context, accountDBID int64, conversationID, receiverID, text string) error {
	_, err := m.SendTextWithID(ctx, accountDBID, conversationID, receiverID, text)
	return err
}

// RecallMessage recalls an outbound message over the active (or ephemeral) LWP connection for accountDBID.
func (m *ConnectionManager) RecallMessage(ctx context.Context, accountDBID int64, conversationID, messageID, originText string) error {
	return m.WithClient(ctx, accountDBID, func(cctx context.Context, cli *XianyuLive) error {
		return cli.RecallMessage(cctx, conversationID, messageID, originText)
	})
}

// TryMarkReadActive syncs conversation read status upstream ONLY when an active WebSocket client
// is already connected for accountDBID (never opens an ephemeral connection).
func (m *ConnectionManager) TryMarkReadActive(ctx context.Context, accountDBID int64, conversationID, lastMessageID string, unreadInMessageIDs []string) {
	if m == nil || accountDBID <= 0 {
		return
	}
	m.mu.Lock()
	existing := m.clients[accountDBID]
	m.mu.Unlock()
	if existing == nil || !existing.Connected() {
		return
	}
	existing.MarkRead(ctx, conversationID, lastMessageID, unreadInMessageIDs)
}

func (m *ConnectionManager) shouldPersistLastSeen(accountDBID int64, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastSeenAt == nil {
		m.lastSeenAt = make(map[int64]time.Time)
	}
	if prev, ok := m.lastSeenAt[accountDBID]; ok && now.Sub(prev) < lastSeenPersistCooldown {
		return false
	}
	m.lastSeenAt[accountDBID] = now
	return true
}

func (m *ConnectionManager) runLoop(ctx context.Context, accountDBID int64) {
	initDelay := lwpInitialReconnectWait
	if initDelay <= 0 {
		initDelay = time.Second
	}
	delay := initDelay
	for {
		if ctx.Err() != nil {
			return
		}
		var acctID, cookie string
		var enabled bool
		if m.store == nil || m.store.DB == nil {
			return
		}
		err := m.store.Reader().QueryRowContext(ctx, `SELECT account_id, cookie, enabled FROM accounts WHERE id = ?`, accountDBID).
			Scan(&acctID, &cookie, &enabled)
		if err != nil || !enabled {
			return
		}
		autoOn, _ := m.store.IsAutomationEnabled(ctx, false)
		if !autoOn {
			return
		}

		myID := firstNonEmpty(ExtractAccountID(cookie), acctID)
		deviceID := EnsureAccountDeviceID(ctx, m.store, accountDBID, myID)
		client, err := NewXianyuLiveWithDevice(acctID, cookie, deviceID)
		if err != nil {
			m.setStatus(ctx, accountDBID, false, err.Error())
			sleepWithCtx(ctx, 60*time.Second)
			continue
		}
		m.mu.Lock()
		if m.WSURL != "" {
			client.WSURL = m.WSURL
		}
		if m.MTOPOpts != nil {
			client.MTOPOpts = m.MTOPOpts
		}
		m.mu.Unlock()
		client.OnCookieUpdate = MakeCookieUpdater(m.store, accountDBID)
		client.OnStatusChange = func(cbCtx context.Context, connected bool, errMsg string) {
			m.setStatus(cbCtx, accountDBID, connected, errMsg)
		}
		client.OnSyncTooLong = func(cbCtx context.Context) {
			m.mu.Lock()
			cb := m.OnSyncTooLong
			m.mu.Unlock()
			if cb != nil {
				cb(cbCtx, accountDBID)
			}
		}
		client.OnMessage = func(cbCtx context.Context, frame map[string]any) {
			nowUTC := db.NowUTC()
			if m.store != nil && m.store.DB != nil && m.shouldPersistLastSeen(accountDBID, nowUTC) {
				nowStr := db.FormatUTCTime(nowUTC)
				if _, err := m.store.DB.ExecContext(cbCtx, `UPDATE accounts SET last_seen_at = ? WHERE id = ?`, nowStr, accountDBID); err != nil {
					slog.Warn("update account last_seen_at failed", "account_id", accountDBID, "err", err)
				}
			}
			m.mu.Lock()
			cb := m.onMessage
			m.mu.Unlock()
			if cb != nil {
				cb(cbCtx, accountDBID, frame)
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

		lived := time.Since(started)
		if runErr != nil {
			errStr := runErr.Error()
			m.setStatus(ctx, accountDBID, false, errStr)
			isRiskOrExpired := containsAny(errStr, []string{"登录已失效", "SESSION_EXPIRED", "风控", "RGV587"})
			if isRiskOrExpired {
				if m.guard != nil {
					m.guard.InspectPlatformResultForRisk(ctx, m.store, accountDBID, map[string]any{
						"success":         false,
						"error":           errStr,
						"session_expired": strings.Contains(errStr, "登录已失效") || strings.Contains(errStr, "SESSION_EXPIRED"),
						"risk_control":    strings.Contains(errStr, "风控") || strings.Contains(errStr, "RGV587"),
					})
				}
			}
			var sleepFor time.Duration
			sleepFor, delay = nextReconnectBackoff(delay, initDelay, lived, true, isRiskOrExpired)
			sleepWithCtx(ctx, sleepFor)
		} else {
			var sleepFor time.Duration
			sleepFor, delay = nextReconnectBackoff(delay, initDelay, lived, false, false)
			sleepWithCtx(ctx, sleepFor)
		}
	}
}

func jitterReconnectDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	factor := 0.8 + rand.Float64()*0.4 // ±20% jitter
	d := time.Duration(float64(base) * factor)
	if d <= 0 {
		return time.Millisecond
	}
	return d
}

func nextReconnectBackoff(curDelay, initDelay, lived time.Duration, hasErr, isRiskOrExpired bool) (sleepFor, nextDelay time.Duration) {
	if curDelay <= 0 {
		curDelay = initDelay
	}
	if hasErr && isRiskOrExpired {
		if curDelay < 60*time.Second {
			curDelay = 60 * time.Second
		}
	} else if lived >= lwpMinHealthyLifetime {
		curDelay = initDelay
	}
	sleepFor = jitterReconnectDelay(curDelay)
	if hasErr || lived < lwpMinHealthyLifetime {
		nextDelay = curDelay * 2
		if nextDelay > 300*time.Second {
			nextDelay = 300 * time.Second
		}
	} else {
		nextDelay = initDelay
	}
	return sleepFor, nextDelay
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
		if _, err := m.store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET ws_connected = 1, status = ?, cookie_status = 'valid', last_error = '', last_seen_at = ?, updated_at = ?
			WHERE id = ?
		`, status, nowStr, nowStr, accountDBID); err != nil {
			slog.Warn("update account ws connected status failed", "account_id", accountDBID, "err", err)
		}
	} else if errMsg != "" {
		if _, err := m.store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET ws_connected = 0, status = ?, last_error = ?, updated_at = ?
			WHERE id = ?
		`, status, truncateRunes(errMsg, 1000), nowStr, accountDBID); err != nil {
			slog.Warn("update account ws error status failed", "account_id", accountDBID, "err", err)
		}
	} else {
		if _, err := m.store.DB.ExecContext(ctx, `
			UPDATE accounts
			SET ws_connected = 0, status = ?, updated_at = ?
			WHERE id = ?
		`, status, nowStr, accountDBID); err != nil {
			slog.Warn("update account ws offline status failed", "account_id", accountDBID, "err", err)
		}
	}
}
