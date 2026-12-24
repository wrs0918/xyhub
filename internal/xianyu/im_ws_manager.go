package xianyu

import (
	"context"
	"errors"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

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
	if cookie, err = m.store.OpenCookie(cookie); err != nil {
		return fmt.Errorf("解密账号 Cookie 失败: %w", err)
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
		if cookie, err = m.store.OpenCookie(cookie); err != nil {
			slog.Warn("ws manager decrypt account cookie failed", "account_id", accountDBID, "error", err)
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
		client.AccountDBID = accountDBID
		if m.WSURL != "" {
			client.WSURL = m.WSURL
		}
		if m.MTOPOpts != nil {
			cp := *m.MTOPOpts
			if cp.AccountDBID == 0 {
				cp.AccountDBID = accountDBID
			}
			client.MTOPOpts = &cp
		} else {
			client.MTOPOpts = &MTOPOptions{AccountDBID: accountDBID}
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
