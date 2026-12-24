package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wrs0918/xyhub/internal/autopilot"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	sweepWindow24h             = 24 * time.Hour
	sweepPendingUpstreamWindow = 30 * 24 * time.Hour
	sweepDeliveryPendingAge    = 20 * time.Second
	sweepStaleProcessingAge    = 3 * time.Minute
	sweepFailedCooldownAge     = 90 * time.Second
	fulfillCallTimeout         = 60 * time.Second
	orderSyncAccountTimeout    = 45 * time.Second
	maxRetryBackoffEntries     = 2048
)

type orderRetryState struct {
	failures    int
	lastAttempt time.Time
	lastErr     string
	category    string
	retryable   bool
}

// Scheduler decouples read-only platform synchronization from active mutations
// guarded by the DB-persisted `automation_enabled` switch.
type Scheduler struct {
	Cfg        *config.Settings
	Store      *db.Store
	FulfillSvc *fulfillment.Service
	Watchdog   *watchdog.Watchdog
	RiskGuard  *xianyu.RiskGuard
	NotifySvc  *notify.Service
	ConnMgr    *xianyu.ConnectionManager

	mu             sync.Mutex
	runCtx         context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	lastWatchdogAt     time.Time
	lastDiscoveryDate  string
	retryBackoff       map[int64]orderRetryState
	lastPolishAt       map[int64]time.Time
	polishNextInterval map[int64]time.Duration
	polishFailStreak   map[int64]int
	polishNowFn        func() time.Time
	polishItemFn       func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult
	supplierOpts       []suppliers.BuildOption

	pollRunning      atomic.Bool
	chatsRunning     atomic.Bool
	itemsRunning     atomic.Bool
	watchdogRunning  atomic.Bool
	maintRunning     atomic.Bool
	keepAliveRunning atomic.Bool
	autolistRunning  atomic.Bool
	balanceRunning   atomic.Bool
}

// NewScheduler constructs a background job scheduler.
func NewScheduler(
	cfg *config.Settings,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	wd *watchdog.Watchdog,
	riskGuard *xianyu.RiskGuard,
	notifySvc *notify.Service,
	connMgr *xianyu.ConnectionManager,
) *Scheduler {
	registerGlobalOutboundStockHook()
	return &Scheduler{
		Cfg:        cfg,
		Store:      store,
		FulfillSvc: fulfillSvc,
		Watchdog:   wd,
		RiskGuard:  riskGuard,
		NotifySvc:  notifySvc,
		ConnMgr:    connMgr,
	}
}

func registerGlobalOutboundStockHook() {
	fulfillment.SetGlobalStockChangeHook(func(_ context.Context, store *db.Store, notifier *notify.Service, productID int64) {
		if productID <= 0 {
			return
		}
		channels.TriggerAsyncProductSync(store, notifier, []int64{productID}, "inventory")
	})
}

// SweepCandidateInfo summarizes a candidate returned by querySweepCandidates.
type SweepCandidateInfo struct {
	OrderID       int64
	OrderNo       string
	FulfillStatus string
}

// QuerySweepCandidateInfos returns sweep candidate summaries for the given account.
func QuerySweepCandidateInfos(ctx context.Context, rdb *sql.DB, accountID int64, nowUTC time.Time, limit int) ([]SweepCandidateInfo, error) {
	cands, err := querySweepCandidates(ctx, rdb, accountID, nowUTC, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SweepCandidateInfo, 0, len(cands))
	for _, c := range cands {
		out = append(out, SweepCandidateInfo{
			OrderID:       c.orderID,
			OrderNo:       c.orderNo,
			FulfillStatus: c.fulfillStatus,
		})
	}
	return out, nil
}

// PollOrdersTick triggers one order-sync + refund-evidence + auto-fulfill sweep tick.
func (s *Scheduler) PollOrdersTick(ctx context.Context) { s.pollOrdersTick(ctx) }

// MaintenanceTick triggers one maintenance tick (polish, auto-rate, scheduled relist, confirm nudge, zombie relist, growth experiments).
func (s *Scheduler) MaintenanceTick(ctx context.Context) { s.maintenanceTick(ctx) }

// RunScatteredAutoPolish executes one scattered auto-polish pass.
func (s *Scheduler) RunScatteredAutoPolish(ctx context.Context) int { return s.runScatteredAutoPolish(ctx) }

// SetPolishHooks overrides the clock and polish function used by RunScatteredAutoPolish (for deterministic testing).
func (s *Scheduler) SetPolishHooks(nowFn func() time.Time, itemFn func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult) {
	s.mu.Lock()
	s.polishNowFn = nowFn
	s.polishItemFn = itemFn
	s.mu.Unlock()
}

// Start launches all background loops until Stop is called or ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	registerGlobalOutboundStockHook()
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.runCtx = runCtx
	s.cancel = cancel
	if s.retryBackoff == nil {
		s.retryBackoff = make(map[int64]orderRetryState, 64)
	}
	s.mu.Unlock()

	pollSec := 45
	if s.Cfg != nil && s.Cfg.OrderPollIntervalSec >= 15 {
		pollSec = s.Cfg.OrderPollIntervalSec
	}

	// 0. Initial startup sync 5 seconds after boot (orders + incremental chats)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-runCtx.Done():
			return
		case <-timer.C:
			s.pollOrdersTick(runCtx)
			chatCtx, c := context.WithTimeout(runCtx, 90*time.Second)
			s.syncChatsTick(chatCtx)
			c()
		}
	}()

	// 1. Read-only order poll + optional auto-fulfill when automation_enabled=true
	// Uses 0 loop-level timeout so SyncAccountSellerOrders and each Fulfill call get independent timeouts!
	s.spawnLoop(runCtx, time.Duration(pollSec)*time.Second, 0, s.pollOrdersTick)

	// 2. Incremental App/IM chat sync (every 2 minutes)
	s.spawnLoop(runCtx, 2*time.Minute, 2*time.Minute, s.syncChatsTick)

	// 3. Low-frequency read-only item sync (every 10 minutes)
	s.spawnLoop(runCtx, 10*time.Minute, 5*time.Minute, s.syncItemsTick)

	// 4. Upstream Watchdog loop (polled at 1m granularity, respecting DB watchdog_interval_sec)
	s.spawnLoop(runCtx, 1*time.Minute, 90*time.Second, s.watchdogTick)

	// 5. Maintenance loop: polish / auto-rate / scheduled drafts (every 5 minutes when automation_enabled=true)
	s.spawnLoop(runCtx, 5*time.Minute, 4*time.Minute, s.maintenanceTick)

	// 5b. Phase A auto-list flywheel loop (every 15 minutes; strictly gated by automation_enabled && autolist_enabled)
	s.spawnLoop(runCtx, 15*time.Minute, 4*time.Minute, s.autolistTick)

	// 6. Session Keep-Alive loop: every 25 minutes + initial run 45s after boot
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(45 * time.Second)
		defer timer.Stop()
		select {
		case <-runCtx.Done():
			return
		case <-timer.C:
			initCtx, c := context.WithTimeout(runCtx, 2*time.Minute)
			s.keepAliveTick(initCtx)
			c()
		}
	}()
	s.spawnLoop(runCtx, 25*time.Minute, 5*time.Minute, s.keepAliveTick)

	// 7. Scheduled supplier balance & <3d runway alert loop: every 60 minutes + initial run 30s after boot
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-runCtx.Done():
			return
		case <-timer.C:
			balCtx, c := context.WithTimeout(runCtx, 2*time.Minute)
			s.supplierBalanceTick(balCtx)
			c()
		}
	}()
	s.spawnLoop(runCtx, 60*time.Minute, 2*time.Minute, s.supplierBalanceTick)
}

// Stop gracefully stops all scheduler goroutines and waits for them to exit.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.runCtx = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *Scheduler) baseContext(fallback context.Context) context.Context {
	s.mu.Lock()
	rc := s.runCtx
	s.mu.Unlock()
	if rc != nil {
		return rc
	}
	if fallback != nil {
		return fallback
	}
	return context.Background()
}

func (s *Scheduler) spawnLoop(ctx context.Context, interval, tickTimeout time.Duration, fn func(context.Context)) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if tickTimeout > 0 {
					tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
					fn(tickCtx)
					cancel()
				} else {
					fn(ctx)
				}
			}
		}
	}()
}

type activeAccountRow struct {
	id           int64
	cookie       string
	autoDelivery bool
}

func (s *Scheduler) listActiveXianyuAccounts(ctx context.Context) []activeAccountRow {
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, cookie, auto_delivery FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var accts []activeAccountRow
	for rows.Next() {
		var a activeAccountRow
		if rows.Scan(&a.id, &a.cookie, &a.autoDelivery) == nil {
			if opened, decErr := s.Store.OpenCookie(a.cookie); decErr == nil {
				a.cookie = opened
				accts = append(accts, a)
			} else {
				slog.Warn("scheduler decrypt active account cookie failed", "account_id", a.id, "error", decErr)
			}
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("iterate active xianyu accounts error", "error", err)
	}
	return accts
}

type sweepCandidate struct {
	orderID          int64
	orderNo          string
	itemID           string
	productID        sql.NullInt64
	orderUpdatedAt   string
	fulfillStatus    string
	fulfillError     string
	errorCategory    string
	retryable        bool
	fulfillUpdatedAt string
	productActive    bool
	productUpdatedAt string
	deliveryMode     string
	accountUpdatedAt string
	cookieStatus     string
}

func (c sweepCandidate) effectiveClassification() (category string, retryable bool) {
	cat := strings.TrimSpace(c.errorCategory)
	if cat != "" {
		return cat, c.retryable
	}
	if strings.TrimSpace(c.fulfillError) == "" {
		return "", true
	}
	fe := fulfillment.ClassifyFulfillmentError("", errors.New(c.fulfillError))
	return fe.Category, fe.Retryable
}

func querySweepCandidates(ctx context.Context, rdb *sql.DB, accountID int64, nowUTC time.Time, limit int) ([]sweepCandidate, error) {
	if limit <= 0 {
		limit = 30
	}
	nowStr := db.FormatUTCTime(nowUTC)
	cutoff24h := db.FormatUTCTime(nowUTC.Add(-sweepWindow24h))
	cutoff30d := db.FormatUTCTime(nowUTC.Add(-sweepPendingUpstreamWindow))
	cutoffProc3m := db.FormatUTCTime(nowUTC.Add(-sweepStaleProcessingAge))
	cutoffFailed90s := db.FormatUTCTime(nowUTC.Add(-sweepFailedCooldownAge))
	cutoffPending20s := db.FormatUTCTime(nowUTC.Add(-sweepDeliveryPendingAge))

	rows, err := rdb.QueryContext(ctx, `
		SELECT o.id, o.order_no, COALESCE(o.item_id, ''), o.product_id, COALESCE(o.updated_at, ''),
		       COALESCE(f.status, ''), COALESCE(f.error, ''),
		       COALESCE(f.error_category, ''), COALESCE(f.retryable, 0), COALESCE(f.updated_at, ''),
		       COALESCE(p.active, 0), COALESCE(p.updated_at, ''), COALESCE(p.delivery_mode, ''),
		       COALESCE(a.updated_at, ''), COALESCE(a.cookie_status, '')
		FROM orders o
		JOIN accounts a ON a.id = o.account_id
		LEFT JOIN fulfillments f ON f.order_id = o.id
		LEFT JOIN products p ON p.id = o.product_id
		WHERE o.account_id = ?
		  AND o.is_history = 0
		  AND o.status IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款', 'shipped')
		  AND LOWER(COALESCE(o.source, '')) != 'history'
		  AND (
		      o.paid_at >= ?
		      OR (o.paid_at IS NULL AND o.created_at >= ?)
		      OR (
		          (o.paid_at >= ? OR (o.paid_at IS NULL AND o.created_at >= ?))
		          AND f.status IN ('failed', 'delivery_pending', 'webhook_pending', 'processing')
		          AND (
		              TRIM(COALESCE(f.external_order_id, '')) != ''
		              OR LOWER(COALESCE(f.upstream_status, '')) IN ('pending_activation', 'pending_approval', 'approval_pending', 'pending', 'awaiting_approval', 'processing', 'partial')
		              OR LOWER(COALESCE(f.error, '')) LIKE '%pending_activation%'
		              OR LOWER(COALESCE(f.error, '')) LIKE '%approval_id%'
		              OR LOWER(COALESCE(f.external_order_id, '')) LIKE 'approval%'
		              OR EXISTS (
		                  SELECT 1 FROM fulfillment_slots fs
		                  WHERE fs.fulfillment_id = f.id
		                    AND fs.state IN ('claimed', 'ambiguous')
		                    AND TRIM(COALESCE(fs.upstream_order_id, '')) != ''
		              )
		          )
		      )
		  )
		  AND (
		      (
		          o.status IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款')
		          AND (
		              f.id IS NULL
		              OR f.status = 'pending'
		              OR (f.status = 'processing' AND f.updated_at <= ?)
		              OR (
		                  f.status = 'failed'
		                  AND (
		                      f.updated_at <= ?
		                      OR COALESCE(o.updated_at, '') > f.updated_at
		                      OR COALESCE(p.updated_at, '') > f.updated_at
		                      OR (
		                          f.error_category IN ('AUTH_EXPIRED', 'RISK_RGV587')
		                          AND COALESCE(a.updated_at, '') > f.updated_at
		                          AND COALESCE(a.cookie_status, '') = 'valid'
		                      )
		                      OR (
		                          (f.error_category = 'STOCK_INSUFFICIENT' OR (f.error_category = '' AND f.error LIKE '%库存不足%'))
		                          AND o.product_id IS NOT NULL
		                          AND EXISTS (
		                              SELECT 1 FROM inventory_items ii
		                              WHERE ii.product_id = o.product_id
		                                AND ii.status = 'available'
		                                AND ii.consumed_at IS NULL
		                                AND (ii.expires_at IS NULL OR TRIM(ii.expires_at) = '' OR julianday(ii.expires_at) > julianday(?))
		                          )
		                      )
		                      OR (
		                          f.error_category = 'RULE_UNBOUND'
		                          AND (
		                              (o.product_id IS NOT NULL AND COALESCE(p.active, 0) = 1 AND COALESCE(p.updated_at, '') >= f.updated_at)
		                              OR (
		                                  COALESCE(o.item_id, '') != ''
		                                  AND EXISTS (
		                                      SELECT 1 FROM platform_items pi
		                                      JOIN products p2 ON p2.id = pi.product_id
		                                      WHERE pi.account_id = o.account_id
		                                        AND pi.item_id = o.item_id
		                                        AND p2.active = 1
		                                        AND (COALESCE(pi.updated_at, '') >= f.updated_at OR COALESCE(p2.updated_at, '') >= f.updated_at)
		                                  )
		                              )
		                              OR (
		                                  COALESCE(o.item_id, '') != ''
		                                  AND EXISTS (
		                                      SELECT 1 FROM listings l
		                                      JOIN products p3 ON p3.id = l.product_id
		                                      WHERE l.account_id = o.account_id
		                                        AND l.item_id = o.item_id
		                                        AND p3.active = 1
		                                        AND (COALESCE(l.updated_at, '') >= f.updated_at OR COALESCE(p3.updated_at, '') >= f.updated_at)
		                                  )
		                              )
		                              OR EXISTS (
		                                  SELECT 1 FROM product_spec_mappings m
		                                  JOIN products p4 ON p4.id = m.product_id
		                                  WHERE m.enabled = 1
		                                    AND p4.active = 1
		                                    AND (m.account_id = 0 OR m.account_id = o.account_id)
		                                    AND (m.platform_item_id = '' OR m.platform_item_id = COALESCE(o.item_id, ''))
		                                    AND (COALESCE(m.created_at, '') >= f.updated_at OR COALESCE(p4.updated_at, '') >= f.updated_at)
		                              )
		                          )
		                      )
		                  )
		              )
		          )
		      )
		      OR (
		          o.status IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款', 'shipped')
		          AND f.status IN ('delivery_pending', 'webhook_pending')
		          AND f.updated_at <= ?
		      )
		  )
		ORDER BY
		  CASE
		    WHEN f.status IN ('delivery_pending', 'webhook_pending') THEN 0
		    WHEN f.status = 'processing' THEN 1
		    WHEN f.id IS NULL OR f.status = 'pending' THEN 2
		    ELSE 3
		  END ASC,
		  o.id ASC
		LIMIT ?
	`, accountID, cutoff24h, cutoff24h, cutoff30d, cutoff30d, cutoffProc3m, cutoffFailed90s, nowStr, cutoffPending20s, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []sweepCandidate
	for rows.Next() {
		var c sweepCandidate
		if rows.Scan(
			&c.orderID, &c.orderNo, &c.itemID, &c.productID, &c.orderUpdatedAt,
			&c.fulfillStatus, &c.fulfillError,
			&c.errorCategory, &c.retryable, &c.fulfillUpdatedAt,
			&c.productActive, &c.productUpdatedAt, &c.deliveryMode,
			&c.accountUpdatedAt, &c.cookieStatus,
		) == nil {
			out = append(out, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sweep candidates: %w", err)
	}
	return out, nil
}

func canResolveActiveRuleNow(ctx context.Context, rdb *sql.DB, accountID int64, c sweepCandidate) bool {
	if c.productID.Valid && c.productID.Int64 > 0 {
		return c.productActive
	}
	var exists int
	sinceTs := strings.TrimSpace(c.fulfillUpdatedAt)
	if iid := strings.TrimSpace(c.itemID); iid != "" {
		if rdb.QueryRowContext(ctx, `
			SELECT 1 FROM platform_items pi
			JOIN products p ON p.id = pi.product_id
			WHERE pi.account_id = ? AND pi.item_id = ? AND p.active = 1
			  AND (? = '' OR COALESCE(pi.updated_at, '') >= ? OR COALESCE(p.updated_at, '') >= ?)
			LIMIT 1
		`, accountID, iid, sinceTs, sinceTs, sinceTs).Scan(&exists) == nil && exists == 1 {
			return true
		}
		if rdb.QueryRowContext(ctx, `
			SELECT 1 FROM listings l
			JOIN products p ON p.id = l.product_id
			WHERE l.account_id = ? AND l.item_id = ? AND p.active = 1
			  AND (? = '' OR COALESCE(l.updated_at, '') >= ? OR COALESCE(p.updated_at, '') >= ?)
			LIMIT 1
		`, accountID, iid, sinceTs, sinceTs, sinceTs).Scan(&exists) == nil && exists == 1 {
			return true
		}
	}
	if rdb.QueryRowContext(ctx, `
		SELECT 1 FROM product_spec_mappings m
		JOIN products p ON p.id = m.product_id
		WHERE m.enabled = 1 AND p.active = 1
		  AND (m.account_id = 0 OR m.account_id = ?)
		  AND (m.platform_item_id = '' OR m.platform_item_id = ?)
		  AND (? = '' OR COALESCE(m.created_at, '') >= ? OR COALESCE(p.updated_at, '') >= ?)
		LIMIT 1
	`, accountID, strings.TrimSpace(c.itemID), sinceTs, sinceTs, sinceTs).Scan(&exists) == nil && exists == 1 {
		return true
	}
	return false
}

func hasAvailableStockNow(ctx context.Context, rdb *sql.DB, productID int64, nowUTC time.Time) bool {
	if productID <= 0 {
		return false
	}
	var exists int
	nowStr := db.FormatUTCTime(nowUTC)
	err := rdb.QueryRowContext(ctx, `
		SELECT 1 FROM inventory_items
		WHERE product_id = ? AND status = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond+`
		LIMIT 1
	`, productID, nowStr).Scan(&exists)
	return err == nil && exists == 1
}

func (s *Scheduler) getRetryState(orderID int64) (orderRetryState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retryBackoff == nil {
		return orderRetryState{}, false
	}
	st, ok := s.retryBackoff[orderID]
	return st, ok
}

func (s *Scheduler) clearRetryState(orderID int64) {
	s.mu.Lock()
	if s.retryBackoff != nil {
		delete(s.retryBackoff, orderID)
	}
	s.mu.Unlock()
}

func (s *Scheduler) recordRetryFailure(orderID int64, nowUTC time.Time, err error) {
	errStr := ""
	cat := ""
	retryable := true
	if err != nil {
		errStr = err.Error()
		if fe, ok := errors.AsType[*fulfillment.FulfillmentError](err); ok && fe != nil && strings.TrimSpace(fe.Category) != "" {
			cat = fe.Category
			retryable = fe.Retryable
		} else {
			classified := fulfillment.ClassifyFulfillmentError("", err)
			cat = classified.Category
			retryable = classified.Retryable
		}
	}
	s.mu.Lock()
	if s.retryBackoff == nil {
		s.retryBackoff = make(map[int64]orderRetryState, 64)
	}
	if len(s.retryBackoff) >= maxRetryBackoffEntries {
		cutoff := nowUTC.Add(-sweepWindow24h)
		for k, v := range s.retryBackoff {
			if v.lastAttempt.Before(cutoff) {
				delete(s.retryBackoff, k)
			}
		}
		if len(s.retryBackoff) >= maxRetryBackoffEntries {
			evicted := 0
			for k := range s.retryBackoff {
				delete(s.retryBackoff, k)
				evicted++
				if evicted >= maxRetryBackoffEntries/4 {
					break
				}
			}
		}
	}
	prev := s.retryBackoff[orderID]
	s.retryBackoff[orderID] = orderRetryState{
		failures:    prev.failures + 1,
		lastAttempt: nowUTC,
		lastErr:     errStr,
		category:    cat,
		retryable:   retryable,
	}
	s.mu.Unlock()
}

func computeFailedBackoff(failures int) time.Duration {
	switch {
	case failures <= 1:
		return 90 * time.Second
	case failures == 2:
		return 3 * time.Minute
	case failures == 3:
		return 6 * time.Minute
	case failures == 4:
		return 12 * time.Minute
	default:
		return 25 * time.Minute
	}
}

func (s *Scheduler) shouldAttemptSweepOrder(ctx context.Context, rdb *sql.DB, accountID int64, c sweepCandidate, nowUTC time.Time) bool {
	st, hasBackoff := s.getRetryState(c.orderID)

	// 1. Orders with no fulfillment row yet (`f.id IS NULL` or `f.status = 'pending'`):
	if c.fulfillStatus == "" || c.fulfillStatus == "pending" {
		if !hasBackoff {
			return true
		}
		if st.category == fulfillment.RULE_UNBOUND {
			if canResolveActiveRuleNow(ctx, rdb, accountID, c) {
				s.clearRetryState(c.orderID)
				return true
			}
			return nowUTC.Sub(st.lastAttempt) >= 15*time.Minute
		}
		return nowUTC.Sub(st.lastAttempt) >= computeFailedBackoff(st.failures)
	}

	// 2. Partial delivery (`delivery_pending` / `webhook_pending`) or crashed `processing`:
	if c.fulfillStatus == "delivery_pending" || c.fulfillStatus == "webhook_pending" || c.fulfillStatus == "processing" {
		if !hasBackoff {
			return true
		}
		wait := 20 * time.Second
		for i := 1; i < st.failures && wait < 5*time.Minute; i++ {
			wait *= 2
		}
		if wait > 5*time.Minute {
			wait = 5 * time.Minute
		}
		return nowUTC.Sub(st.lastAttempt) >= wait
	}

	// 3. Failed orders (`f.status = 'failed'`): dispatch directly on structured `error_category` & `retryable`!
	category, retryable := c.effectiveClassification()
	editedSinceFail := (c.orderUpdatedAt != "" && c.fulfillUpdatedAt != "" && c.orderUpdatedAt > c.fulfillUpdatedAt) ||
		(c.productUpdatedAt != "" && c.fulfillUpdatedAt != "" && c.productUpdatedAt > c.fulfillUpdatedAt)

	switch category {
	case fulfillment.STOCK_INSUFFICIENT:
		mode := strings.ToLower(strings.TrimSpace(c.deliveryMode))
		if c.productID.Valid && (mode == "" || mode == "stock") {
			if hasAvailableStockNow(ctx, rdb, c.productID.Int64, nowUTC) {
				s.clearRetryState(c.orderID)
				return true
			}
			return false
		}
		if editedSinceFail {
			s.clearRetryState(c.orderID)
			return true
		}
		// Upstream supplier out-of-stock: re-probe gently every 15m.
		if hasBackoff {
			return nowUTC.Sub(st.lastAttempt) >= 15*time.Minute
		}
		if ft, pErr := db.ParseUTCTime(c.fulfillUpdatedAt); pErr == nil {
			return nowUTC.Sub(ft) >= 15*time.Minute
		}
		return false

	case fulfillment.RULE_UNBOUND:
		if editedSinceFail || canResolveActiveRuleNow(ctx, rdb, accountID, c) {
			s.clearRetryState(c.orderID)
			return true
		}
		if hasBackoff && nowUTC.Sub(st.lastAttempt) < 30*time.Minute {
			return false
		}
		if !hasBackoff && c.fulfillUpdatedAt != "" {
			if ft, pErr := db.ParseUTCTime(c.fulfillUpdatedAt); pErr == nil && nowUTC.Sub(ft) < 30*time.Minute {
				return false
			}
		}
		return true

	case fulfillment.AUTH_EXPIRED, fulfillment.RISK_RGV587:
		if editedSinceFail || (c.accountUpdatedAt != "" && c.fulfillUpdatedAt != "" && c.accountUpdatedAt > c.fulfillUpdatedAt && c.cookieStatus == "valid") {
			s.clearRetryState(c.orderID)
			return true
		}
		if hasBackoff && nowUTC.Sub(st.lastAttempt) < 30*time.Minute {
			return false
		}
		if !hasBackoff && c.fulfillUpdatedAt != "" {
			if ft, pErr := db.ParseUTCTime(c.fulfillUpdatedAt); pErr == nil && nowUTC.Sub(ft) < 30*time.Minute {
				return false
			}
		}
		return true
	}

	if editedSinceFail {
		s.clearRetryState(c.orderID)
		return true
	}
	if !retryable {
		if hasBackoff && nowUTC.Sub(st.lastAttempt) < 30*time.Minute {
			return false
		}
		if !hasBackoff && c.fulfillUpdatedAt != "" {
			if ft, pErr := db.ParseUTCTime(c.fulfillUpdatedAt); pErr == nil && nowUTC.Sub(ft) < 30*time.Minute {
				return false
			}
		}
		return true
	}

	// Retryable categories (`SUPPLIER_TIMEOUT`, `IM_DISCONNECTED`, `DB_CONTENTION`):
	if !hasBackoff {
		return true
	}
	if st.failures >= 12 {
		return nowUTC.Sub(st.lastAttempt) >= 30*time.Minute
	}
	return nowUTC.Sub(st.lastAttempt) >= computeFailedBackoff(st.failures)
}

func (s *Scheduler) pollOrdersTick(ctx context.Context) {
	if !s.pollRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.pollRunning.Store(false)

	baseCtx := s.baseContext(ctx)
	if baseCtx.Err() != nil {
		return
	}

	// Sweep expired orphan 2-phase stock locks and terminal cancelled/refunded order locks.
	if s.FulfillSvc != nil {
		leaseCtx, leaseCancel := context.WithTimeout(baseCtx, 15*time.Second)
		if rel, fc, lErr := s.FulfillSvc.SweepExpiredStockLocks(leaseCtx); lErr != nil {
			slog.Warn("scheduler stock lease sweeper error", "error", lErr)
		} else if rel > 0 || fc > 0 {
			slog.Info("scheduler swept locked stock leases", "released", rel, "force_committed", fc)
		}
		leaseCancel()
	}

	defaultAuto := false
	if s.Cfg != nil {
		defaultAuto = s.Cfg.AutomationEnabled
	}
	autoEnabled, aErr := s.Store.IsAutomationEnabled(baseCtx, defaultAuto)
	if aErr != nil {
		slog.Warn("scheduler pollOrdersTick read automation_enabled failed (fail-closed)", "error", aErr)
		autoEnabled = false
	}
	accts := s.listActiveXianyuAccounts(baseCtx)
	rdb := s.Store.Reader()

	for _, a := range accts {
		if baseCtx.Err() != nil {
			return
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}

		// Bound MTOP/IM order sync to its own context so a slow sync NEVER starves Fulfill!
		syncStart := time.Now()
		syncCtx, syncCancel := context.WithTimeout(baseCtx, orderSyncAccountTimeout)
		_, _, autoCandidates, sErr := xianyu.SyncAccountSellerOrders(syncCtx, s.Store, s.ConnMgr, s.RiskGuard, a.id, false, nil)
		syncCancel()
		if sErr != nil {
			slog.Warn("scheduler sync seller orders failed",
				"account_id", a.id,
				"duration_ms", time.Since(syncStart).Milliseconds(),
				"error", sErr,
			)
		}

		if baseCtx.Err() == nil {
			var refundNotifyFn func(context.Context, string, string, string) error
			if s.NotifySvc != nil {
				refundNotifyFn = func(nCtx context.Context, event, title, markdown string) error {
					c, nCancel := context.WithTimeout(context.WithoutCancel(nCtx), 15*time.Second)
					defer nCancel()
					ok, detail := s.NotifySvc.Send(c, event, title, markdown, false)
					if !ok && !isUnconfiguredOrFilteredNotify(detail) {
						return fmt.Errorf("通知推送失败: %s", detail)
					}
					return nil
				}
			}
			for _, ordID := range queryPendingRefundingEvidenceOrders(baseCtx, rdb, a.id, db.NowUTC()) {
				if baseCtx.Err() != nil {
					break
				}
				if _, pErr := fulfillment.PushRefundingEvidencePack(baseCtx, s.Store, refundNotifyFn, ordID, "scheduler"); pErr != nil {
					slog.Warn("push refunding evidence pack failed", "order_id", ordID, "account_id", a.id, "error", pErr)
				}
			}
		}

		// Active mutation ONLY when automation_enabled=true AND account auto_delivery=true
		attemptedThisTick := make(map[int64]bool)
		if autoEnabled && a.autoDelivery && s.FulfillSvc != nil {
			for _, ord := range autoCandidates {
				if baseCtx.Err() != nil {
					return
				}
				if ord == nil || attemptedThisTick[ord.ID] {
					continue
				}
				if xianyu.ShouldTriggerAutoFulfill(ord) {
					attemptedThisTick[ord.ID] = true
					fStart := time.Now()
					fCtx, fCancel := context.WithTimeout(baseCtx, fulfillCallTimeout)
					_, fErr := s.FulfillSvc.Fulfill(fCtx, ord.ID, fulfillment.FulfillOptions{Actor: "scheduler"})
					fCancel()
					if fErr != nil {
						s.recordRetryFailure(ord.ID, db.NowUTC(), fErr)
						slog.Warn("scheduler auto-fulfill failed",
							"order_no", ord.OrderNo,
							"account_id", a.id,
							"error_category", fulfillment.ExtractErrorCategory(fErr),
							"duration_ms", time.Since(fStart).Milliseconds(),
							"error", fErr,
						)
					} else {
						s.clearRetryState(ord.ID)
					}
				}
			}
		}

		// Sweep local DB for unfulfilled / delivery_pending / stale processing / recoverable failed orders within last 24h
		// (or up to 30d for non-history orders awaiting upstream activation/approval).
		if autoEnabled && a.autoDelivery && s.FulfillSvc != nil && baseCtx.Err() == nil {
			nowUTC := db.NowUTC()
			cands, qErr := querySweepCandidates(baseCtx, rdb, a.id, nowUTC, 40)
			if qErr != nil {
				slog.Warn("scheduler query sweep candidates failed", "account_id", a.id, "error", qErr)
			} else {
				executed := 0
				for _, c := range cands {
					if baseCtx.Err() != nil || executed >= 15 {
						break
					}
					if attemptedThisTick[c.orderID] {
						continue
					}
					if !s.shouldAttemptSweepOrder(baseCtx, rdb, a.id, c, nowUTC) {
						continue
					}
					attemptedThisTick[c.orderID] = true
					executed++
					fStart := time.Now()
					fCtx, fCancel := context.WithTimeout(baseCtx, fulfillCallTimeout)
					_, fErr := s.FulfillSvc.Fulfill(fCtx, c.orderID, fulfillment.FulfillOptions{Actor: "scheduler"})
					fCancel()
					if fErr != nil {
						s.recordRetryFailure(c.orderID, db.NowUTC(), fErr)
						slog.Warn("scheduler sweep auto-fulfill failed",
							"order_no", c.orderNo,
							"account_id", a.id,
							"prev_status", c.fulfillStatus,
							"error_category", fulfillment.ExtractErrorCategory(fErr),
							"duration_ms", time.Since(fStart).Milliseconds(),
							"error", fErr,
						)
					} else {
						s.clearRetryState(c.orderID)
					}
				}
			}
		}
	}
}

func isUnconfiguredOrFilteredNotify(detail string) bool {
	return strings.Contains(detail, "未配置") ||
		strings.Contains(detail, "未勾选推送") ||
		strings.Contains(detail, "未启用") ||
		strings.Contains(detail, "冷却期")
}

func queryPendingRefundingEvidenceOrders(ctx context.Context, rdb *sql.DB, accountID int64, nowUTC time.Time) []int64 {
	if rdb == nil {
		return nil
	}
	cutoff30d := db.FormatUTCTime(nowUTC.Add(-sweepPendingUpstreamWindow))
	rows, err := rdb.QueryContext(ctx, `
		SELECT o.id
		FROM orders o
		WHERE o.account_id = ?
		  AND o.is_history = 0
		  AND LOWER(COALESCE(o.source, '')) != 'history'
		  AND LOWER(COALESCE(o.status, '')) = 'refunding'
		  AND COALESCE(o.updated_at, o.created_at) >= ?
		  AND NOT EXISTS (
		      SELECT 1 FROM order_operation_logs l
		      WHERE l.order_id = o.id
		        AND l.event_type = ?
		        AND l.metadata_json LIKE '%"evidence_pushed":true%'
		  )
		ORDER BY o.id ASC
		LIMIT 20
	`, accountID, cutoff30d, db.OrderEventRefundAlert)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("iterate pending refunding evidence orders warning", "account_id", accountID, "error", err)
	}
	return ids
}

func (s *Scheduler) syncChatsTick(ctx context.Context) {
	if s.ConnMgr == nil {
		return
	}
	if !s.chatsRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.chatsRunning.Store(false)

	baseCtx := s.baseContext(ctx)
	for _, a := range s.listActiveXianyuAccounts(baseCtx) {
		if baseCtx.Err() != nil {
			return
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}
		chatStart := time.Now()
		acctCtx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
		_, _, err := xianyu.SyncAccountChats(acctCtx, s.Store, s.ConnMgr, s.RiskGuard, a.id, "incremental")
		cancel()
		if err != nil {
			slog.Warn("scheduler incremental chat sync failed",
				"account_id", a.id,
				"duration_ms", time.Since(chatStart).Milliseconds(),
				"error", err,
			)
		}
	}
}

func (s *Scheduler) syncItemsTick(ctx context.Context) {
	if !s.itemsRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.itemsRunning.Store(false)

	baseCtx := s.baseContext(ctx)
	for _, a := range s.listActiveXianyuAccounts(baseCtx) {
		if baseCtx.Err() != nil {
			return
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}
		itemStart := time.Now()
		acctCtx, cancel := context.WithTimeout(baseCtx, 90*time.Second)
		if syncRes, err := xianyu.SyncAccountItems(acctCtx, s.Store, s.RiskGuard, a.id, "all", 5, nil); err != nil {
			slog.Warn("scheduler periodic item sync failed",
				"account_id", a.id,
				"duration_ms", time.Since(itemStart).Milliseconds(),
				"error", err,
			)
		} else {
			if syncRes != nil && syncRes.OK && len(syncRes.RemovedItems) > 0 {
				alertTitle, alertBody, alertCount := xianyu.ProbeRemovedItemsAndBuildAlert(acctCtx, s.Store, s.RiskGuard, a.id, syncRes.RemovedItems)
				if alertCount > 0 && s.NotifySvc != nil {
					nCtx, nCancel := context.WithTimeout(context.WithoutCancel(baseCtx), 15*time.Second)
					s.NotifySvc.Send(nCtx, "account_risk", alertTitle, alertBody, false)
					nCancel()
				}
			}
			todayCST := db.NowUTC().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
			drops := xianyu.DetectExposureDrops(acctCtx, s.Store, a.id, todayCST)
			if len(drops) > 0 {
				var newlyAlerted []xianyu.ExposureDropAlert
				for _, d := range drops {
					dedupKey := fmt.Sprintf("exposure_drop_alerted_%s_%s", todayCST, d.ItemID)
					if _, found, _ := s.Store.GetSetting(acctCtx, dedupKey, ""); !found {
						_ = s.Store.SetSetting(acctCtx, dedupKey, "1")
						newlyAlerted = append(newlyAlerted, d)
					}
				}
				if len(newlyAlerted) > 0 && s.NotifySvc != nil {
					var sb strings.Builder
					sb.WriteString(fmt.Sprintf("**曝光腰斩告警（账号 #%d，%d 件）**\n", a.id, len(newlyAlerted)))
					for _, d := range newlyAlerted {
						metricName := "曝光"
						if d.Degraded {
							metricName = "浏览（降级口径）"
						}
						sb.WriteString(fmt.Sprintf("- `%s` %s：%s今日 **%d** vs 前3日均 %.1f（**-%.1f%%**）\n", d.ItemID, d.Title, metricName, d.TodayVal, d.Prev3dAvg, d.DropPct))
					}
					nCtx, nCancel := context.WithTimeout(context.WithoutCancel(baseCtx), 15*time.Second)
					s.NotifySvc.Send(nCtx, "account_risk", "闲鱼商品曝光腰斩告警", sb.String(), false)
					nCancel()
				}
				if len(drops) >= 3 && !s.isPolishRiskPaused(acctCtx, a.id, db.NowUTC()) {
					s.pausePolishForRisk(acctCtx, a.id, db.NowUTC(), fmt.Sprintf("当日 %d 件商品同时曝光腰斩 >=50%%", len(drops)))
				}
			}
		}
		cancel()
	}
}

func (s *Scheduler) watchdogTick(ctx context.Context) {
	if !s.watchdogRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.watchdogRunning.Store(false)

	defaultAuto := false
	if s.Cfg != nil {
		defaultAuto = s.Cfg.AutomationEnabled
	}
	autoEnabled, aErr := s.Store.IsAutomationEnabled(ctx, defaultAuto)
	if aErr != nil {
		slog.Warn("scheduler watchdogTick read automation_enabled failed (fail-closed)", "error", aErr)
		return
	}
	if s.Watchdog == nil {
		return
	}
	intervalSec := 300
	if raw, found, gErr := s.Store.GetSetting(ctx, "watchdog_interval_sec", ""); gErr != nil {
		slog.Warn("scheduler read watchdog_interval_sec failed", "error", gErr)
	} else if found {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 60 && n <= 86400 {
			intervalSec = n
		}
	}
	s.mu.Lock()
	if !s.lastWatchdogAt.IsZero() && time.Since(s.lastWatchdogAt) < time.Duration(intervalSec)*time.Second {
		s.mu.Unlock()
		return
	}
	s.lastWatchdogAt = time.Now()
	s.mu.Unlock()

	wdStart := time.Now()
	var (
		report *watchdog.RunReport
		err    error
	)
	if !autoEnabled {
		report, err = s.Watchdog.RunOnceWithOptions(ctx, watchdog.RunOptions{ProbeOnly: true})
	} else {
		report, err = s.Watchdog.RunOnce(ctx)
	}
	if err != nil {
		slog.Warn("scheduler watchdog run failed", "duration_ms", time.Since(wdStart).Milliseconds(), "probe_only", !autoEnabled, "error", err)
		return
	}
	if autoEnabled && report != nil && s.Watchdog.OnReport == nil {
		productIDs := make([]int64, 0, len(report.Results))
		for _, r := range report.Results {
			if r.ProductID > 0 {
				productIDs = append(productIDs, r.ProductID)
			}
		}
		if len(productIDs) > 0 {
			channels.TriggerAsyncProductSync(s.Store, s.NotifySvc, productIDs, "watchdog")
		}
	}
}

func (s *Scheduler) maintenanceTick(ctx context.Context) {
	if !s.maintRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.maintRunning.Store(false)

	// Reclaim expired orphan stock locks even when automation_enabled is toggled off.
	if s.FulfillSvc != nil && ctx.Err() == nil {
		leaseCtx, leaseCancel := context.WithTimeout(ctx, 15*time.Second)
		if _, _, lErr := s.FulfillSvc.SweepExpiredStockLocks(leaseCtx); lErr != nil {
			slog.Warn("maintenance stock lease sweeper error", "error", lErr)
		}
		leaseCancel()
	}

	defaultAuto := false
	if s.Cfg != nil {
		defaultAuto = s.Cfg.AutomationEnabled
	}
	autoEnabled, aErr := s.Store.IsAutomationEnabled(ctx, defaultAuto)
	if aErr != nil {
		slog.Warn("scheduler maintenanceTick read automation_enabled failed (fail-closed)", "error", aErr)
		return
	}
	if !autoEnabled {
		return
	}

	// 1. Scattered human-like Auto-polish (active window 08:30–22:30 CST, max 2/tick,
	// 15–45m random gap per account, daily hard cap per account, auto risk-pause 24h on RGV587/3 consecutive failures).
	s.runScatteredAutoPolish(ctx)

	rdb := s.Store.Reader()
	loc := time.FixedZone("CST", 8*3600)
	nowCST := time.Now().In(loc)
	// 2. Auto-rate completed orders (supporting `|` or `\n` separated templates, shared {{buyer_nick}} placeholders, + RiskGuard rate limit)
	rateText := ""
	if s.Cfg != nil {
		rateText = s.Cfg.RateDefaultText
	}
	if raw, found, gErr := s.Store.GetSetting(ctx, "rate_default_text", ""); gErr != nil {
		slog.Warn("scheduler read rate_default_text failed", "error", gErr)
	} else if found && strings.TrimSpace(raw) != "" {
		rateText = strings.TrimSpace(raw)
	}
	type rateTarget struct {
		ordID, accID    int64
		orderNo, cookie string
		buyerID         string
		buyerNick       string
		itemID          string
		itemTitle       string
		amountCNY       float64
		quantity        int
		skuSpec         string
		prodName        string
		skuCode         string
	}
	rateTargets, rErr := func() ([]rateTarget, error) {
		rateRows, qErr := rdb.QueryContext(ctx, `
			SELECT o.id, o.account_id, o.order_no, COALESCE(o.buyer_id, ''), COALESCE(o.buyer_nick, ''),
			       COALESCE(o.item_id, ''), COALESCE(o.item_title, ''), COALESCE(o.amount, 0),
			       COALESCE(o.quantity, 1), COALESCE(o.sku_spec, ''),
			       COALESCE(p.name, ''), COALESCE(p.sku_code, ''), a.cookie
			FROM orders o
			JOIN accounts a ON a.id = o.account_id
			LEFT JOIN products p ON p.id = o.product_id
			WHERE LOWER(o.status) IN ('completed', '交易成功')
			  AND o.rated_at IS NULL
			  AND a.enabled = 1 AND a.auto_rate = 1 AND TRIM(a.cookie) != ''
			  AND COALESCE(NULLIF(o.channel, ''), 'xianyu') = 'xianyu'
			LIMIT 5
		`)
		if qErr != nil {
			return nil, qErr
		}
		defer rateRows.Close()
		var list []rateTarget
		for rateRows.Next() {
			var t rateTarget
			if rateRows.Scan(
				&t.ordID, &t.accID, &t.orderNo, &t.buyerID, &t.buyerNick,
				&t.itemID, &t.itemTitle, &t.amountCNY, &t.quantity, &t.skuSpec,
				&t.prodName, &t.skuCode, &t.cookie,
			) == nil {
				if opened, decErr := s.Store.OpenCookie(t.cookie); decErr == nil {
					t.cookie = opened
					list = append(list, t)
				} else {
					slog.Warn("scheduler decrypt rate account cookie failed", "account_id", t.accID, "error", decErr)
				}
			}
		}
		return list, rateRows.Err()
	}()
	if rErr != nil {
		slog.Warn("scheduler query auto-rate targets failed", "error", rErr)
	} else {
		for _, t := range rateTargets {
			if ctx.Err() != nil {
				break
			}
			if s.RiskGuard != nil {
				if err := s.RiskGuard.EnforceAccountRateLimit(ctx, t.accID, 2*time.Second); err != nil {
					continue
				}
			}
			chosenText := db.RenderOrderPlaceholders(pickRateTemplate(rateText), db.OrderTemplateVars{
				OrderNo:     t.orderNo,
				BuyerID:     t.buyerID,
				BuyerNick:   t.buyerNick,
				ItemID:      t.itemID,
				ItemTitle:   t.itemTitle,
				AmountCNY:   t.amountCNY,
				Quantity:    t.quantity,
				ProductName: t.prodName,
				SKUCode:     t.skuCode,
				SKUSpec:     t.skuSpec,
			})
			rateStart := time.Now()
			res := xianyu.RateOrder(ctx, t.cookie, t.orderNo, chosenText, 1, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, t.accID),
			})
			rateDurMs := time.Since(rateStart).Milliseconds()
			if res.Success {
				nowStr := db.FormatUTCTime(db.NowUTC())
				if _, uErr := s.Store.DB.ExecContext(ctx, `
					UPDATE orders SET rated_at = ?, updated_at = ? WHERE id = ?
				`, nowStr, nowStr, t.ordID); uErr != nil {
					slog.Warn("scheduler update rated_at failed", "order_no", t.orderNo, "account_id", t.accID, "error", uErr)
				} else if logErr := s.Store.AppendOrderLog(ctx, db.OrderOperationLog{
					OrderID:      t.ordID,
					OrderNo:      t.orderNo,
					SKUKey:       t.skuCode,
					EventType:    db.OrderEventAutoRated,
					Stage:        "post_sale",
					Actor:        "scheduler",
					Status:       "ok",
					DurationMs:   rateDurMs,
					Summary:      "已完成自动回评好评",
					MetadataJSON: `{"rate_grade":1}`,
				}); logErr != nil {
					slog.Warn("append AUTO_RATED order log failed", "order_id", t.ordID, "order_no", t.orderNo, "error", logErr)
				}
				_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
					RunKey:      fmt.Sprintf("auto_rate:%d:%s", t.accID, t.orderNo),
					TaskType:    "auto_rate",
					AccountID:   t.accID,
					TargetID:    t.orderNo,
					TargetTitle: t.itemTitle,
					Status:      "success",
					Message:     "已完成自动回评好评",
					DurationMs:  rateDurMs,
				})
			} else {
				_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
					TaskType:    "auto_rate",
					AccountID:   t.accID,
					TargetID:    t.orderNo,
					TargetTitle: t.itemTitle,
					Status:      "failed",
					Message:     res.Message,
					DurationMs:  rateDurMs,
				})
			}
		}
	}

	// 3. Scheduled Peak Relist Runner
	s.runScheduledRelists(ctx)

	// 4. Daytime Auto Confirm-Receipt Nudge (10:00–20:59 CST)
	s.runAutoConfirmNudge(ctx, nowCST)

	// 4.5 Auto Red Flower & Post-Rating Gift
	if ctx.Err() == nil {
		s.runAutoRedFlower(ctx)
		s.runAutoRateGift(ctx, nowCST)
	}

	// 5. P1 Auto Zombie Relist & 2-round Auto-Archive
	if ctx.Err() == nil {
		s.runAutoZombieRelist(ctx)
	}

	// 6. P1 Data-Driven Copy & Image Optimization Experiments
	if ctx.Err() == nil {
		aiCfg := s.loadAutolistAIConfig(ctx)
		staticRoot := ""
		if s.Cfg != nil {
			staticRoot = s.Cfg.DataDir
		}
		if gRep, gErr := autopilot.RunGrowthExperimentsTick(ctx, s.Store, autopilot.GrowthOptimizerOptions{
			DefaultAutomationEnabled: defaultAuto,
			RiskGuard:                s.RiskGuard,
			NotifySvc:                s.NotifySvc,
			AIConfig:                 aiCfg,
			ImageGenConfig:           autopilot.LoadImageGenConfig(ctx, s.Store, aiCfg),
			StaticRoot:               staticRoot,
		}); gErr != nil {
			slog.Warn("scheduler growth experiments tick failed", "error", gErr)
		} else if gRep != nil && (gRep.Evaluated > 0 || gRep.Started > 0 || gRep.Won > 0 || gRep.RolledBack > 0) {
			slog.Info("scheduler growth experiments tick completed",
				"evaluated", gRep.Evaluated,
				"won", gRep.Won,
				"rolled_back", gRep.RolledBack,
				"started", gRep.Started,
			)
			_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
				TaskType: "growth_experiment",
				Status:   "success",
				Message:  fmt.Sprintf("评估 %d / 胜出 %d / 回滚 %d / 新启动 %d", gRep.Evaluated, gRep.Won, gRep.RolledBack, gRep.Started),
			})
		}
	}
}

func (s *Scheduler) keepAliveTick(ctx context.Context) {
	if !s.keepAliveRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.keepAliveRunning.Store(false)

	baseCtx := s.baseContext(ctx)
	accts := s.listActiveXianyuAccounts(baseCtx)
	cookieCloudAttempted := false
	for idx, a := range accts {
		if baseCtx.Err() != nil {
			return
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}
		kaStart := time.Now()
		kaCtx, cancel := context.WithTimeout(baseCtx, 90*time.Second)
		res := xianyu.RenewAccountSession(kaCtx, s.Store, s.RiskGuard, a.id, nil)
		cancel()
		if res != nil && (!res.Success || res.CookieRotated) {
			slog.Info("scheduler keepalive session check",
				"account_id", a.id,
				"success", res.Success,
				"cookie_rotated", res.CookieRotated,
				"method", res.Method,
				"message", res.Message,
				"duration_ms", time.Since(kaStart).Milliseconds(),
			)
		}
		if res != nil && (res.SessionExpired || res.RiskBlocked) && !cookieCloudAttempted {
			cookieCloudAttempted = true
			s.tryCookieCloudAutoHeal(baseCtx)
		}
		if idx < len(accts)-1 {
			if !sleepJitter(baseCtx, 2*time.Second, 5*time.Second) {
				return
			}
		}
	}
}

func (s *Scheduler) supplierBalanceTick(ctx context.Context) {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return
	}
	if !s.balanceRunning.CompareAndSwap(false, true) {
		return
	}
	defer s.balanceRunning.Store(false)

	baseCtx := s.baseContext(ctx)
	if baseCtx.Err() != nil {
		return
	}
	checkCtx, cancel := context.WithTimeout(baseCtx, 2*time.Minute)
	defer cancel()

	var opts []suppliers.BuildOption
	if len(s.supplierOpts) > 0 {
		opts = s.supplierOpts
	} else if s.FulfillSvc != nil && len(s.FulfillSvc.SupplierOpts) > 0 {
		opts = s.FulfillSvc.SupplierOpts
	}

	balStart := time.Now()
	rep, err := suppliers.CheckSupplierBalances(checkCtx, s.Store, s.NotifySvc, db.NowUTC(), opts...)
	if err != nil {
		slog.Warn("scheduler supplier balance check failed",
			"duration_ms", time.Since(balStart).Milliseconds(),
			"error", err,
		)
		return
	}
	if rep != nil && rep.Alerts > 0 {
		slog.Info("scheduler supplier balance check triggered low-balance alerts",
			"checked", rep.Checked,
			"alerts", rep.Alerts,
			"duration_ms", time.Since(balStart).Milliseconds(),
		)
	}
}

func (s *Scheduler) resolvePolishDailyCap(ctx context.Context) int {
	capVal := 20
	if raw, found, err := s.Store.GetSetting(ctx, "polish_daily_cap", ""); err == nil && found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 100 {
			capVal = n
		}
	}
	return capVal
}

func (s *Scheduler) isPolishRiskPaused(ctx context.Context, accID int64, nowUTC time.Time) bool {
	key := fmt.Sprintf("polish_risk_paused_until_%d", accID)
	raw, found, err := s.Store.GetSetting(ctx, key, "")
	if err != nil || !found || strings.TrimSpace(raw) == "" {
		return false
	}
	until, pErr := db.ParseUTCTime(raw)
	return pErr == nil && until.After(nowUTC)
}

func (s *Scheduler) pausePolishForRisk(ctx context.Context, accID int64, nowUTC time.Time, reason string) {
	until := nowUTC.Add(24 * time.Hour)
	_ = s.Store.SetSetting(ctx, fmt.Sprintf("polish_risk_paused_until_%d", accID), db.FormatUTCTime(until))
	_ = s.Store.SetSetting(ctx, fmt.Sprintf("polish_risk_reason_%d", accID), reason)
	s.mu.Lock()
	if s.polishFailStreak != nil {
		s.polishFailStreak[accID] = 0
	}
	s.mu.Unlock()
	if s.NotifySvc != nil {
		nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		s.NotifySvc.Send(nCtx, "account_risk", "自动擦亮已触发风控自停",
			fmt.Sprintf("账号 `#%d` 检测到风控或连续擦亮失败（%s），已**自动暂停自动擦亮 24 小时**。\n订单同步、AI 客服与自动发货**不受影响**。", accID, reason), false)
		cancel()
	}
}

func polishSlotMinuteCST(todayCST string, accID int64, itemID string, hours []int) int {
	clean := make([]int, 0, len(hours))
	seen := make(map[int]bool, len(hours))
	for _, hr := range hours {
		if hr < 6 {
			hr = 6
		} else if hr > 23 {
			hr = 23
		}
		if !seen[hr] {
			seen[hr] = true
			clean = append(clean, hr)
		}
	}
	if len(clean) == 0 {
		clean = []int{9, 13, 20}
	}
	sort.Ints(clean)

	h := fnv.New32a()
	_, _ = h.Write([]byte(fmt.Sprintf("%s|%d|%s", todayCST, accID, itemID)))
	hashVal := h.Sum32()
	n := uint32(len(clean))
	targetHour := clean[int(hashVal%n)]
	minute := int((hashVal / n) % 50)
	return targetHour*60 + minute
}

func (s *Scheduler) runScatteredAutoPolish(ctx context.Context) int {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return 0
	}
	nowUTC := db.NowUTC()
	if s.polishNowFn != nil {
		nowUTC = s.polishNowFn().UTC()
	}
	loc := time.FixedZone("CST", 8*3600)
	nowCST := nowUTC.In(loc)
	curMin := nowCST.Hour()*60 + nowCST.Minute()
	// Active window: 06:00–23:59 CST
	if curMin < 6*60 || curMin > 23*60+59 {
		return 0
	}
	// If user explicitly cleared polish_hours to empty string (not absent), pause polishing.
	if raw, found, err := s.Store.GetSetting(ctx, "polish_hours", ""); err == nil && found && strings.TrimSpace(raw) == "" {
		return 0
	}

	todayCST := nowCST.Format("2006-01-02")
	dayStartUTC := db.FormatUTCTime(time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 0, 0, 0, 0, loc).UTC())
	dailyCap := s.resolvePolishDailyCap(ctx)

	hourSet := s.resolvePolishHours(ctx)
	polishHours := make([]int, 0, len(hourSet))
	for hr := range hourSet {
		polishHours = append(polishHours, hr)
	}
	sort.Ints(polishHours)

	polishFn := xianyu.PolishItem
	if s.polishItemFn != nil {
		polishFn = s.polishItemFn
	}

	type polishTarget struct {
		accID          int64
		cookie, itemID string
		keepaliveStat  string
	}
	var candidates []polishTarget
	qErr := func() error {
		rows, err := s.Store.Reader().QueryContext(ctx, `
			SELECT pi.account_id, a.cookie, pi.item_id, COALESCE(a.keepalive_status, '')
			FROM platform_items pi
			JOIN accounts a ON a.id = pi.account_id
			WHERE LOWER(pi.status) = 'online' AND a.enabled = 1 AND a.auto_polish = 1
			  AND TRIM(a.cookie) != ''
			  AND (pi.polished_at IS NULL OR pi.polished_at < ?)
			ORDER BY pi.polished_at IS NOT NULL ASC, pi.polished_at ASC, pi.id ASC
			LIMIT 60
		`, dayStartUTC)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t polishTarget
			if rows.Scan(&t.accID, &t.cookie, &t.itemID, &t.keepaliveStat) == nil {
				if opened, decErr := s.Store.OpenCookie(t.cookie); decErr == nil {
					t.cookie = opened
					candidates = append(candidates, t)
				} else {
					slog.Warn("scheduler decrypt polish account cookie failed", "account_id", t.accID, "error", decErr)
				}
			}
		}
		return rows.Err()
	}()
	if qErr != nil {
		slog.Warn("scheduler query auto-polish targets failed", "error", qErr)
		return 0
	}

	todayCounts := map[int64]int{}
	countAccountToday := func(accID int64) int {
		if c, ok := todayCounts[accID]; ok {
			return c
		}
		var cnt int
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM platform_items
			WHERE account_id = ? AND polished_at IS NOT NULL AND polished_at >= ?
		`, accID, dayStartUTC).Scan(&cnt)
		todayCounts[accID] = cnt
		return cnt
	}

	polishedCount := 0
	const maxPerTick = 2

	for _, t := range candidates {
		if ctx.Err() != nil || polishedCount >= maxPerTick {
			break
		}
		if t.keepaliveStat == "risk_blocked" || t.keepaliveStat == "expired" {
			continue
		}
		if s.isPolishRiskPaused(ctx, t.accID, nowUTC) {
			continue
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(t.accID); open {
				continue
			}
		}
		if countAccountToday(t.accID) >= dailyCap {
			continue
		}
		// Check deterministic scattered minute slot inside configured polish_hours for this item today.
		schedMin := polishSlotMinuteCST(todayCST, t.accID, t.itemID, polishHours)
		if curMin < schedMin {
			continue
		}

		// Enforce per-account randomized 15–45 minute spacing between auto-polish calls.
		s.mu.Lock()
		if s.lastPolishAt == nil {
			s.lastPolishAt = make(map[int64]time.Time)
		}
		if s.polishNextInterval == nil {
			s.polishNextInterval = make(map[int64]time.Duration)
		}
		if s.polishFailStreak == nil {
			s.polishFailStreak = make(map[int64]int)
		}
		lastAt := s.lastPolishAt[t.accID]
		minGap := s.polishNextInterval[t.accID]
		if minGap <= 0 {
			minGap = time.Duration(15+rand.IntN(31)) * time.Minute
			s.polishNextInterval[t.accID] = minGap
		}
		s.mu.Unlock()
		if !lastAt.IsZero() && nowUTC.Sub(lastAt) < minGap {
			continue
		}

		if s.RiskGuard != nil {
			if err := s.RiskGuard.EnforceAccountRateLimit(ctx, t.accID, 2*time.Second); err != nil {
				continue
			}
		}

		polishStart := time.Now()
		res := polishFn(ctx, t.cookie, t.itemID, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, t.accID),
		})
		polishDurMs := time.Since(polishStart).Milliseconds()
		if s.RiskGuard != nil && res != nil {
			s.RiskGuard.InspectPlatformResultForRisk(ctx, s.Store, t.accID, map[string]any{
				"success": res.Success,
				"message": res.Message,
				"raw":     res.Raw,
			})
		}

		nextGap := time.Duration(15+rand.IntN(31)) * time.Minute
		s.mu.Lock()
		s.lastPolishAt[t.accID] = nowUTC
		s.polishNextInterval[t.accID] = nextGap
		s.mu.Unlock()

		if res != nil && (res.Success || res.AlreadyPolished) {
			nowStr := db.FormatUTCTime(nowUTC)
			if _, uErr := s.Store.DB.ExecContext(ctx, `
				UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?
			`, nowStr, nowStr, t.itemID, t.accID); uErr != nil {
				slog.Warn("scheduler update polished_at failed", "account_id", t.accID, "item_id", t.itemID, "error", uErr)
			}
			todayCounts[t.accID] = countAccountToday(t.accID) + 1
			s.mu.Lock()
			s.polishFailStreak[t.accID] = 0
			s.mu.Unlock()
			polishedCount++
			msg := "自动擦亮成功"
			if res.AlreadyPolished {
				msg = "平台提示今日已擦亮（按成功记录）"
			}
			_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
				TaskType:   "polish",
				AccountID:  t.accID,
				TargetID:   t.itemID,
				Status:     "success",
				Message:    msg,
				DurationMs: polishDurMs,
			})
			continue
		}

		// Failure handling: detect RGV587/risk or >= 3 consecutive failures -> auto-pause polish 24h!
		errMsg := "擦亮失败"
		isRisk := false
		if res != nil {
			if strings.TrimSpace(res.Message) != "" {
				errMsg = res.Message
			}
			upper := strings.ToUpper(errMsg)
			if strings.Contains(upper, "RGV587") || strings.Contains(upper, "USER_VALIDATE") || strings.Contains(errMsg, "滑块") || strings.Contains(errMsg, "风控") {
				isRisk = true
			}
			if res.Raw != nil {
				for _, rt := range res.Raw.Ret {
					ru := strings.ToUpper(rt)
					if strings.Contains(ru, "RGV587") || strings.Contains(ru, "USER_VALIDATE") {
						isRisk = true
						break
					}
				}
			}
		}

		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType:   "polish",
			AccountID:  t.accID,
			TargetID:   t.itemID,
			Status:     "failed",
			Message:    errMsg,
			DurationMs: polishDurMs,
		})

		s.mu.Lock()
		s.polishFailStreak[t.accID]++
		streak := s.polishFailStreak[t.accID]
		s.mu.Unlock()

		if isRisk {
			s.pausePolishForRisk(ctx, t.accID, nowUTC, "命中风控/滑块信号: "+errMsg)
			continue
		}
		if streak >= 3 {
			s.pausePolishForRisk(ctx, t.accID, nowUTC, fmt.Sprintf("连续擦亮失败 %d 次: %s", streak, errMsg))
		}
	}
	return polishedCount
}

func (s *Scheduler) resolvePolishHours(ctx context.Context) map[int]bool {
	hours := make(map[int]bool)
	if raw, found, gErr := s.Store.GetSetting(ctx, "polish_hours", ""); gErr != nil {
		slog.Warn("scheduler read polish_hours failed", "error", gErr)
	} else if found && strings.TrimSpace(raw) != "" {
		for _, part := range strings.Split(raw, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n >= 0 && n <= 23 {
				hours[n] = true
			}
		}
		if len(hours) > 0 {
			return hours
		}
	}
	if raw, found, gErr := s.Store.GetSetting(ctx, "polish_hour", ""); gErr != nil {
		slog.Warn("scheduler read polish_hour failed", "error", gErr)
	} else if found && strings.TrimSpace(raw) != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 0 && n <= 23 {
			hours[n] = true
			return hours
		}
	}
	for _, h := range []int{9, 13, 20} {
		hours[h] = true
	}
	return hours
}

func sleepJitter(ctx context.Context, minD, maxD time.Duration) bool {
	if maxD <= minD {
		maxD = minD + time.Second
	}
	d := minD + time.Duration(rand.Int64N(int64(maxD-minD)))
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// RecoverAndFulfillMissedOrders runs seller order sync + incremental chat sync + sweeps
// unfulfilled non-history paid orders within the last 24h via fulfillSvc.Fulfill when
// automation_enabled and account.auto_delivery are active.
func RecoverAndFulfillMissedOrders(
	ctx context.Context,
	store *db.Store,
	connMgr *xianyu.ConnectionManager,
	guard *xianyu.RiskGuard,
	fulfillSvc *fulfillment.Service,
	notifySvc *notify.Service,
	accountDBID int64,
) (synced int, fulfilled int, err error) {
	if store == nil || store.DB == nil {
		return 0, 0, fmt.Errorf("store is nil")
	}

	// Decouple MTOP order sync and incremental chat sync timeouts from subsequent Fulfill executions!
	// Single Handling Rule: wrap and return sErr to caller without logging it twice here.
	syncCtx, syncCancel := context.WithTimeout(ctx, orderSyncAccountTimeout)
	fetched, _, autoCandidates, sErr := xianyu.SyncAccountSellerOrders(syncCtx, store, connMgr, guard, accountDBID, false, nil)
	syncCancel()
	synced = fetched
	if sErr != nil {
		err = fmt.Errorf("sync seller orders for account %d: %w", accountDBID, sErr)
	}

	if connMgr != nil && !errors.Is(ctx.Err(), context.Canceled) {
		chatStart := time.Now()
		chatCtx, chatCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		if _, _, cErr := xianyu.SyncAccountChats(chatCtx, store, connMgr, guard, accountDBID, "incremental"); cErr != nil {
			slog.Warn("recovery incremental chat sync failed",
				"account_id", accountDBID,
				"duration_ms", time.Since(chatStart).Milliseconds(),
				"error", cErr,
			)
		}
		chatCancel()
	}

	if errors.Is(ctx.Err(), context.Canceled) {
		return synced, 0, err
	}

	checkCtx, checkCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	autoEnabled, aErr := store.IsAutomationEnabled(checkCtx, false)
	if aErr != nil {
		slog.Warn("check automation_enabled during recovery warning", "account_id", accountDBID, "error", aErr)
	}
	var autoDelivery bool
	if qErr := store.Reader().QueryRowContext(checkCtx, `SELECT auto_delivery FROM accounts WHERE id = ?`, accountDBID).Scan(&autoDelivery); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
		slog.Warn("query account auto_delivery during recovery warning", "account_id", accountDBID, "error", qErr)
	}
	checkCancel()

	if !autoEnabled || !autoDelivery || fulfillSvc == nil {
		return synced, 0, err
	}

	fulfillBase := context.WithoutCancel(ctx)
	fulfilledIDs := make(map[int64]bool)
	for _, ord := range autoCandidates {
		if errors.Is(ctx.Err(), context.Canceled) {
			break
		}
		if ord == nil || fulfilledIDs[ord.ID] {
			continue
		}
		if xianyu.ShouldTriggerAutoFulfill(ord) {
			fStart := time.Now()
			fCtx, fCancel := context.WithTimeout(fulfillBase, fulfillCallTimeout)
			_, fErr := fulfillSvc.Fulfill(fCtx, ord.ID, fulfillment.FulfillOptions{Actor: "scheduler"})
			fCancel()
			if fErr != nil {
				slog.Warn("recovery auto-fulfill failed",
					"order_no", ord.OrderNo,
					"account_id", accountDBID,
					"error_category", fulfillment.ExtractErrorCategory(fErr),
					"duration_ms", time.Since(fStart).Milliseconds(),
					"error", fErr,
				)
			} else {
				fulfilledIDs[ord.ID] = true
				fulfilled++
			}
		}
	}

	qCtx, qCancel := context.WithTimeout(fulfillBase, 10*time.Second)
	nowUTC := db.NowUTC()
	cands, qErr := querySweepCandidates(qCtx, store.Reader(), accountDBID, nowUTC, 30)
	qCancel()
	if qErr != nil {
		slog.Warn("recovery query sweep candidates failed", "account_id", accountDBID, "error", qErr)
	} else {
		for _, p := range cands {
			if errors.Is(ctx.Err(), context.Canceled) {
				break
			}
			if fulfilledIDs[p.orderID] {
				continue
			}
			cat, _ := p.effectiveClassification()
			if p.fulfillStatus == "failed" && cat == fulfillment.STOCK_INSUFFICIENT && p.productID.Valid {
				mode := strings.ToLower(strings.TrimSpace(p.deliveryMode))
				if (mode == "" || mode == "stock") && !hasAvailableStockNow(fulfillBase, store.Reader(), p.productID.Int64, nowUTC) {
					continue
				}
			}
			if (p.fulfillStatus == "" || p.fulfillStatus == "failed") && cat == fulfillment.RULE_UNBOUND {
				if !canResolveActiveRuleNow(fulfillBase, store.Reader(), accountDBID, p) &&
					!(p.productUpdatedAt != "" && p.fulfillUpdatedAt != "" && p.productUpdatedAt > p.fulfillUpdatedAt) {
					continue
				}
			}
			fStart := time.Now()
			fCtx, fCancel := context.WithTimeout(fulfillBase, fulfillCallTimeout)
			_, fErr := fulfillSvc.Fulfill(fCtx, p.orderID, fulfillment.FulfillOptions{Actor: "scheduler"})
			fCancel()
			if fErr != nil {
				slog.Warn("recovery sweep auto-fulfill failed",
					"order_no", p.orderNo,
					"account_id", accountDBID,
					"prev_status", p.fulfillStatus,
					"error_category", fulfillment.ExtractErrorCategory(fErr),
					"duration_ms", time.Since(fStart).Milliseconds(),
					"error", fErr,
				)
			} else {
				fulfilledIDs[p.orderID] = true
				fulfilled++
			}
		}
	}

	return synced, fulfilled, err
}
