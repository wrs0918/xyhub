package fulfillment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

// SendMessageFn delivers text to a buyer via platform IM (wired by go-server).
type SendMessageFn func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error

// ConfirmShipmentFn confirms virtual shipment on the platform (wired by go-server).
type ConfirmShipmentFn func(ctx context.Context, account *db.Account, orderNo string) error

// NotifyFn sends an operational alert (wired by go-server to internal/notify).
type NotifyFn func(ctx context.Context, event, title, markdown string) error

// FulfillOptions customizes a single Fulfill invocation.
type FulfillOptions struct {
	DryRun               bool
	ForceRetry           bool
	BypassSwitches       bool
	SkipPlatformDelivery bool   // true for non-Xianyu channels (SellAuth/GGSel/Inbound/Redeem)
	Actor                string // system_ws | scheduler | admin | webhook | watchdog
	SupplierOpts         []suppliers.BuildOption
}

func resolveFulfillActor(opts FulfillOptions) string {
	if a := strings.TrimSpace(opts.Actor); a != "" {
		return a
	}
	if opts.ForceRetry || opts.BypassSwitches {
		return "admin"
	}
	if opts.SkipPlatformDelivery {
		return "webhook"
	}
	return "scheduler"
}

type orderLockEntry struct {
	mu   sync.Mutex
	refs int
}

type fulfillJob struct {
	orderID  int64
	queueKey string
	idemKey  string
	opts     FulfillOptions
}

const (
	maxDeliveredCache             = 4096
	notifySemSize                 = 32
	staleProcessingThreshold      = 180 * time.Second
	resumeDeliveryPendingCooldown = 15 * time.Second
	peerAwaitWindow               = 5 * time.Second
	defaultDeliveryRetryDelay     = 800 * time.Millisecond
)

// Service orchestrates idempotent, composite-(order_no::sku_key)-locked fulfillment across
// text, stock, supplier, and webhook delivery modes, with 2-phase stock lock/commit/rollback,
// per-slot relational checkpointing, zero-leak ref-counted locks, fast delivered caching,
// and a panic-safe worker pool.
type Service struct {
	Store               *db.Store
	Notifier            *notify.Service
	SendMessage         SendMessageFn
	ConfirmShipment     ConfirmShipmentFn
	Notify              NotifyFn
	StockChangeHook     func(ctx context.Context, store *db.Store, notifier *notify.Service, productID int64)
	ResolveProduct      func(ctx context.Context, order *db.Order) (*int64, error)
	ResolveConversation func(ctx context.Context, account *db.Account, order *db.Order) (string, error)
	SupplierOpts        []suppliers.BuildOption

	locksMu sync.Mutex
	locks   map[string]*orderLockEntry

	deliveredMu        sync.RWMutex
	deliveredCache     map[string]db.Fulfillment
	deliveredByOrderID map[int64]string
	deliveredRing      []string
	deliveredHead      int

	notifySem          chan struct{}
	notifyWg           sync.WaitGroup
	deliveryRetryDelay time.Duration

	workerMu     sync.Mutex
	workerQueue  chan fulfillJob
	workerQueued map[string]struct{}
	workerCancel context.CancelFunc
	workerWg     sync.WaitGroup
}

// NewService constructs a fulfillment Service.
func NewService(store *db.Store) *Service {
	return &Service{
		Store:              store,
		locks:              make(map[string]*orderLockEntry),
		deliveredCache:     make(map[string]db.Fulfillment, 64),
		deliveredByOrderID: make(map[int64]string, 64),
		deliveredRing:      make([]string, 0, 64),
		notifySem:          make(chan struct{}, notifySemSize),
	}
}

func orderTier1LockKey(canonicalOrderNo string) string {
	clean := strings.TrimSpace(canonicalOrderNo)
	if clean == "" {
		return "order::empty"
	}
	return "order::" + clean
}

// acquireIdempotencyLock returns an unlock closure for a ref-counted mutex keyed by
// `idemKey` (`canonicalOrderNo::skuKey`). Entries auto-delete when `refs == 0` (zero memory leak).
func (s *Service) acquireIdempotencyLock(idemKey string) func() {
	key := strings.TrimSpace(idemKey)
	if key == "" {
		key = "empty::default"
	}
	s.locksMu.Lock()
	if s.locks == nil {
		s.locks = make(map[string]*orderLockEntry)
	}
	entry, ok := s.locks[key]
	if !ok {
		entry = &orderLockEntry{}
		s.locks[key] = entry
	}
	entry.refs++
	s.locksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.locksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.locks, key)
		}
		s.locksMu.Unlock()
	}
}

func cacheKeyForFulfillment(rec *db.Fulfillment) string {
	if rec == nil {
		return ""
	}
	if ordNo := strings.TrimSpace(rec.OrderNo); ordNo != "" {
		return ComposeIdempotencyKey(ordNo, rec.SKUKey)
	}
	return fmt.Sprintf("oid:%d", rec.OrderID)
}

func (s *Service) getCachedDelivered(orderID int64) (*db.Fulfillment, bool) {
	if orderID <= 0 {
		return nil, false
	}
	s.deliveredMu.RLock()
	key, hasKey := s.deliveredByOrderID[orderID]
	if !hasKey {
		s.deliveredMu.RUnlock()
		return nil, false
	}
	rec, ok := s.deliveredCache[key]
	s.deliveredMu.RUnlock()
	if !ok {
		return nil, false
	}
	cp := rec
	return &cp, true
}

func (s *Service) getCachedDeliveredByKey(idemKey string) (*db.Fulfillment, bool) {
	key := strings.TrimSpace(idemKey)
	if key == "" {
		return nil, false
	}
	s.deliveredMu.RLock()
	rec, ok := s.deliveredCache[key]
	s.deliveredMu.RUnlock()
	if !ok {
		return nil, false
	}
	cp := rec
	return &cp, true
}

func (s *Service) putCachedDelivered(rec *db.Fulfillment) {
	if rec == nil || rec.Status != "delivered" {
		return
	}
	key := cacheKeyForFulfillment(rec)
	if key == "" {
		return
	}
	cp := *rec
	s.deliveredMu.Lock()
	if s.deliveredCache == nil {
		s.deliveredCache = make(map[string]db.Fulfillment, 64)
	}
	if s.deliveredByOrderID == nil {
		s.deliveredByOrderID = make(map[int64]string, 64)
	}
	if _, exists := s.deliveredCache[key]; exists {
		s.deliveredCache[key] = cp
		if rec.OrderID > 0 {
			s.deliveredByOrderID[rec.OrderID] = key
		}
		s.deliveredMu.Unlock()
		return
	}
	if len(s.deliveredRing) < maxDeliveredCache && len(s.deliveredCache) < maxDeliveredCache {
		if s.deliveredRing == nil {
			s.deliveredRing = make([]string, 0, 64)
		}
		s.deliveredRing = append(s.deliveredRing, key)
		s.deliveredCache[key] = cp
		if rec.OrderID > 0 {
			s.deliveredByOrderID[rec.OrderID] = key
		}
		s.deliveredMu.Unlock()
		return
	}
	// O(1) FIFO ring partial eviction: evict strictly 1 oldest entry instead of wiping the whole cache.
	if len(s.deliveredRing) >= maxDeliveredCache {
		evictKey := s.deliveredRing[s.deliveredHead]
		if evicted, had := s.deliveredCache[evictKey]; had && evicted.OrderID > 0 {
			if s.deliveredByOrderID[evicted.OrderID] == evictKey {
				delete(s.deliveredByOrderID, evicted.OrderID)
			}
		}
		delete(s.deliveredCache, evictKey)
		s.deliveredRing[s.deliveredHead] = key
		s.deliveredHead = (s.deliveredHead + 1) % len(s.deliveredRing)
	} else {
		targetEvict := maxDeliveredCache / 4
		evicted := 0
		for k, v := range s.deliveredCache {
			if v.OrderID > 0 && s.deliveredByOrderID[v.OrderID] == k {
				delete(s.deliveredByOrderID, v.OrderID)
			}
			delete(s.deliveredCache, k)
			evicted++
			if evicted >= targetEvict {
				break
			}
		}
		s.deliveredRing = make([]string, 0, len(s.deliveredCache)+1)
		for k := range s.deliveredCache {
			s.deliveredRing = append(s.deliveredRing, k)
		}
		s.deliveredHead = 0
		s.deliveredRing = append(s.deliveredRing, key)
	}
	s.deliveredCache[key] = cp
	if rec.OrderID > 0 {
		s.deliveredByOrderID[rec.OrderID] = key
	}
	s.deliveredMu.Unlock()
}

func checkpointCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, 10*time.Second)
}

func isHighPriorityAlertEvent(event string) bool {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "fulfillment_failed", "order_failed", "account_risk", "cookie_expired", "order_refunding", "supplier_low_balance":
		return true
	default:
		return false
	}
}

type partialSupplierFailureError struct {
	Cause          error
	DeliveredCount int
	TotalQty       int
}

func (e *partialSupplierFailureError) Error() string {
	if e == nil || e.Cause == nil {
		return "多件订单部分采购失败"
	}
	return e.Cause.Error()
}

func (e *partialSupplierFailureError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (s *Service) persistNotificationBackpressureLog(event, title, detail string) {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return
	}
	pCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.Store.DB.ExecContext(pCtx, `
		INSERT INTO notification_logs (event, title, channel, success, detail, created_at)
		VALUES (?, ?, 'backpressure', 0, ?, ?)
	`, event, title, detail, db.FormatUTCTime(db.NowUTC())); err != nil {
		slog.Warn("insert backpressure notification_logs failed", "event", event, "error", err)
	}
}

func (s *Service) dispatchNotify(event, title, markdown string) {
	fn := s.Notify
	if fn == nil && s.Notifier != nil {
		nSvc := s.Notifier
		fn = func(nCtx context.Context, ev, ti, md string) error {
			nSvc.Send(nCtx, ev, ti, md, false)
			return nil
		}
	}
	if fn == nil {
		return
	}
	sem := s.notifySem
	if sem == nil {
		s.notifyWg.Add(1)
		go func() {
			defer s.notifyWg.Done()
			nCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := fn(nCtx, event, title, markdown); err != nil {
				slog.Warn("notification callback error", "event", event, "error", err)
			}
		}()
		return
	}
	select {
	case sem <- struct{}{}:
		s.notifyWg.Add(1)
		go func() {
			defer s.notifyWg.Done()
			defer func() { <-sem }()
			nCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := fn(nCtx, event, title, markdown); err != nil {
				slog.Warn("notification callback error", "event", event, "error", err)
			}
		}()
	default:
		slog.Warn("notification semaphore saturated", "event", event, "title", title)
		if isHighPriorityAlertEvent(event) {
			// High-priority alerts MUST NOT be silently dropped: wait up to 10s for a slot,
			// and persist to notification_logs if the backlog remains saturated.
			s.notifyWg.Add(1)
			go func() {
				defer s.notifyWg.Done()
				timer := time.NewTimer(10 * time.Second)
				defer timer.Stop()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
					nCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					if err := fn(nCtx, event, title, markdown); err != nil {
						slog.Warn("delayed high-priority notification error", "event", event, "error", err)
						s.persistNotificationBackpressureLog(event, title, fmt.Sprintf("延迟重试发送失败: %v", err))
					}
				case <-timer.C:
					slog.Error("high-priority alert persisted after semaphore timeout", "event", event, "title", title)
					s.persistNotificationBackpressureLog(event, title, "通知队列持续繁忙（notifySem 满载超 10s），已持久化高优告警记录")
				}
			}()
		} else {
			s.persistNotificationBackpressureLog(event, title, "通知并发队列已满，低优先级通知已降级记录")
		}
	}
}

// StartWorkers launches a bounded non-blocking worker pool for async fulfillment via Enqueue.
func (s *Service) StartWorkers(ctx context.Context, workers, queueSize int) {
	if workers <= 0 {
		workers = 8
	}
	if queueSize <= 0 {
		queueSize = 1024
	}
	s.workerMu.Lock()
	if s.workerCancel != nil {
		s.workerMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.workerCancel = cancel
	s.workerQueue = make(chan fulfillJob, queueSize)
	s.workerQueued = make(map[string]struct{}, 64)
	q := s.workerQueue
	s.workerMu.Unlock()

	for i := 0; i < workers; i++ {
		s.workerWg.Add(1)
		go func() {
			defer s.workerWg.Done()
			for {
				select {
				case <-runCtx.Done():
					return
				case job := <-q:
					s.runWorkerJob(runCtx, job)
				}
			}
		}()
	}
}

// StopWorkers gracefully shuts down the async worker pool and waits for in-flight jobs
// and async notification goroutines (bounded) to finish.
func (s *Service) StopWorkers() {
	s.workerMu.Lock()
	cancel := s.workerCancel
	s.workerCancel = nil
	s.workerMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.workerWg.Wait()

	notifyDone := make(chan struct{})
	go func() {
		s.notifyWg.Wait()
		close(notifyDone)
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-notifyDone:
	case <-timer.C:
		slog.Warn("fulfillment StopWorkers timed out waiting for async notifications")
	}
}

func (s *Service) markOrderPanicFailed(orderID int64, panicMsg string) {
	if s == nil || s.Store == nil || s.Store.DB == nil || orderID <= 0 {
		return
	}
	if runes := []rune(panicMsg); len(runes) > 1500 {
		panicMsg = string(runes[:1500])
	}
	pCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var orderNo, channel string
	if qErr := s.Store.DB.QueryRowContext(pCtx, `
		SELECT order_no, COALESCE(channel, 'xianyu') FROM orders WHERE id = ?
	`, orderID).Scan(&orderNo, &channel); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
		slog.Error("query order during worker panic recovery failed", "order_id", orderID, "error", qErr)
	}
	canonNo := CanonicalOrderNo(channel, orderNo)
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, uErr := s.Store.DB.ExecContext(pCtx, `
		UPDATE fulfillments
		SET status = 'failed',
		    error = ?,
		    error_category = ?,
		    error_code = 'WORKER_PANIC',
		    retryable = 0,
		    failed_stage = 'internal',
		    retry_count = COALESCE(retry_count, 0) + 1,
		    last_error_at = ?,
		    updated_at = ?
		WHERE order_id = ? AND status != 'delivered'
	`, panicMsg, ErrorCategoryInternal, nowStr, nowStr, orderID)
	if uErr != nil {
		slog.Error("update fulfillment failed after worker panic", "order_id", orderID, "error", uErr)
	} else if affected, aErr := res.RowsAffected(); aErr == nil && affected == 0 && canonNo != "" {
		if _, iErr := s.Store.DB.ExecContext(pCtx, `
			INSERT OR IGNORE INTO fulfillments (
				order_id, order_no, sku_key, status, mode, error,
				error_category, error_code, retryable, failed_stage, retry_count, last_error_at,
				created_at, updated_at
			) VALUES (?, ?, 'default', 'failed', '', ?, ?, 'WORKER_PANIC', 0, 'internal', 1, ?, ?, ?)
		`, orderID, canonNo, panicMsg, ErrorCategoryInternal, nowStr, nowStr, nowStr); iErr != nil {
			slog.Error("insert panic failed fulfillment error", "order_id", orderID, "error", iErr)
		}
	}

	if canonNo != "" {
		if logErr := s.Store.AppendOrderLog(pCtx, db.OrderOperationLog{
			OrderID:       orderID,
			OrderNo:       canonNo,
			SKUKey:        "default",
			EventType:     db.OrderEventFulfillFailed,
			Stage:         "internal",
			Actor:         "system_ws",
			Status:        "error",
			ErrorCategory: ErrorCategoryInternal,
			ErrorCode:     "WORKER_PANIC",
			Summary:       panicMsg,
			MetadataJSON:  `{"recovered_panic":true}`,
		}); logErr != nil {
			slog.Warn("append panic order log failed", "order_id", orderID, "error", logErr)
		}
	}
	s.dispatchNotify("fulfillment_failed", "自动发货异常告警", fmt.Sprintf("订单 `%s` (ID `%d`) 履约协程异常已安全拦截：%s", canonNo, orderID, panicMsg))
}

func (s *Service) runWorkerJob(runCtx context.Context, job fulfillJob) {
	defer func() {
		if r := recover(); r != nil {
			stack := string(debug.Stack())
			slog.Error("fulfillment worker panic recovered",
				"order_id", job.orderID,
				"idem_key", job.idemKey,
				"panic", fmt.Sprintf("%v", r),
				"stack", stack,
			)
			s.markOrderPanicFailed(job.orderID, fmt.Sprintf("内部履约协程异常恢复: %v", r))
		}
		s.workerMu.Lock()
		qk := job.queueKey
		if qk == "" {
			qk = job.idemKey
		}
		delete(s.workerQueued, qk)
		s.workerMu.Unlock()
	}()
	jobStart := time.Now()
	jobCtx, jobCancel := context.WithTimeout(runCtx, 60*time.Second)
	defer jobCancel()
	rec, err := s.Fulfill(jobCtx, job.orderID, job.opts)
	if err != nil {
		orderNo := ""
		if rec != nil {
			orderNo = rec.OrderNo
		}
		if orderNo == "" {
			if idx := strings.Index(job.idemKey, "::"); idx > 0 {
				orderNo = job.idemKey[:idx]
			}
		}
		var accountID int64
		if s.Store != nil && s.Store.Reader() != nil && job.orderID > 0 {
			if qErr := s.Store.Reader().QueryRowContext(runCtx, `SELECT account_id FROM orders WHERE id = ?`, job.orderID).Scan(&accountID); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				slog.Debug("lookup order account_id after worker failure", "order_id", job.orderID, "error", qErr)
			}
		}
		slog.Warn("async worker fulfillment failed",
			"order_id", job.orderID,
			"order_no", orderNo,
			"account_id", accountID,
			"idem_key", job.idemKey,
			"error_category", ExtractErrorCategory(err),
			"duration_ms", time.Since(jobStart).Milliseconds(),
			"error", err,
		)
	}
}

func (s *Service) resolveOrderLockKeysReadOnly(ctx context.Context, orderID int64) (string, string, error) {
	if s == nil || s.Store == nil || s.Store.Reader() == nil {
		fallback := fmt.Sprintf("oid:%d", orderID)
		return fallback, fallback, nil
	}
	order, skuSpec, err := s.loadOrderWithSpec(ctx, orderID)
	if err != nil {
		return "", "", err
	}
	canonNo := CanonicalOrderNo(order.Channel, order.OrderNo)
	if canonNo == "" {
		return "", "", fmt.Errorf("订单缺少有效的订单号 (order_id=%d)", orderID)
	}
	prod := s.previewProductReadOnly(ctx, order, skuSpec)
	skuKey := ResolveSKUKey(order, prod, skuSpec)
	return canonNo, ComposeIdempotencyKey(canonNo, skuKey), nil
}

func (s *Service) resolveOrderIdemKeyReadOnly(ctx context.Context, orderID int64) (string, error) {
	_, idemKey, err := s.resolveOrderLockKeysReadOnly(ctx, orderID)
	return idemKey, err
}

func (s *Service) previewProductReadOnly(ctx context.Context, order *db.Order, skuSpec string) *db.Product {
	if order == nil || s.Store == nil {
		return nil
	}
	var pid *int64
	if order.ProductID != nil && *order.ProductID > 0 {
		v := *order.ProductID
		pid = &v
		if strings.TrimSpace(skuSpec) != "" && strings.TrimSpace(order.ItemID) != "" {
			if specPID := MatchSpecMappingStrictSpec(ctx, s.Store, order.AccountID, order.ItemID, skuSpec); specPID != nil && *specPID > 0 && *specPID != v {
				var defaultPID sql.NullInt64
				if qErr := s.Store.Reader().QueryRowContext(ctx, `
					SELECT product_id FROM platform_items
					WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
					LIMIT 1
				`, order.AccountID, order.ItemID).Scan(&defaultPID); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
					slog.Debug("preview platform_items default product error", "error", qErr)
				}
				if !defaultPID.Valid {
					if qErr := s.Store.Reader().QueryRowContext(ctx, `
						SELECT product_id FROM listings
						WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
						ORDER BY id DESC LIMIT 1
					`, order.AccountID, order.ItemID).Scan(&defaultPID); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
						slog.Debug("preview listings default product error", "error", qErr)
					}
				}
				if defaultPID.Valid && defaultPID.Int64 == v {
					pid = specPID
				}
			}
		}
	} else {
		if specPID := MatchSpecMapping(ctx, s.Store, order.AccountID, order.ItemID, skuSpec, order.ItemTitle); specPID != nil && *specPID > 0 {
			pid = specPID
		}
	}
	if pid == nil || *pid <= 0 {
		return nil
	}
	p, err := s.loadProduct(ctx, *pid)
	if err != nil {
		return nil
	}
	return p
}

// Enqueue submits an order for non-blocking background fulfillment with composite `order_no::sku_key` deduplication.
// Returns true if accepted into the queue, or false if already delivered, already queued, or queue is full/stopped.
func (s *Service) Enqueue(orderID int64, opts FulfillOptions) bool {
	if !opts.DryRun {
		if _, ok := s.getCachedDelivered(orderID); ok {
			return false
		}
	}
	lookupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	canonNo, idemKey, err := s.resolveOrderLockKeysReadOnly(lookupCtx, orderID)
	cancel()
	if err != nil || strings.TrimSpace(idemKey) == "" {
		idemKey = fmt.Sprintf("oid:%d", orderID)
	}
	queueKey := idemKey
	if strings.TrimSpace(canonNo) != "" {
		queueKey = orderTier1LockKey(canonNo)
	}
	if !opts.DryRun {
		if _, ok := s.getCachedDeliveredByKey(idemKey); ok {
			return false
		}
	}

	s.workerMu.Lock()
	if s.workerCancel == nil || s.workerQueue == nil {
		s.workerMu.Unlock()
		return false
	}
	if _, dup := s.workerQueued[queueKey]; dup {
		s.workerMu.Unlock()
		return false
	}
	job := fulfillJob{orderID: orderID, queueKey: queueKey, idemKey: idemKey, opts: opts}
	select {
	case s.workerQueue <- job:
		s.workerQueued[queueKey] = struct{}{}
		s.workerMu.Unlock()
		return true
	default:
		s.workerMu.Unlock()
		return false
	}
}

var (
	blockedOrderStatuses = map[string]bool{
		"unpaid": true, "pending_payment": true, "pending_pay": true, "待付款": true,
		"closed": true, "已关闭": true, "交易关闭": true, "cancelled": true, "canceled": true,
		"refunding": true, "退款中": true, "refunded": true, "已退款": true,
	}
	shippableOrderStatuses = map[string]bool{
		"paid": true, "pending_ship": true, "待发货": true,
		"买家已付款": true, "已付款": true,
	}
)

// RenderDeliveryTemplate expands placeholders in product.DeliveryTemplate.
func RenderDeliveryTemplate(tmpl, content string, order *db.Order, product *db.Product) string {
	var items []string
	if strings.TrimSpace(content) != "" {
		items = []string{content}
	}
	return RenderMultiDeliveryTemplate(tmpl, items, order, product, "")
}

// Fulfill runs the persisted fulfillment state machine for an order serialized by composite `order_no::sku_key`.
func (s *Service) Fulfill(ctx context.Context, orderID int64, opts FulfillOptions) (*db.Fulfillment, error) {
	if s == nil || s.Store == nil {
		return nil, fmt.Errorf("fulfillment service not initialized")
	}
	if !opts.BypassSwitches {
		enabled, err := s.Store.IsAutomationEnabled(ctx, false)
		if err != nil {
			return nil, fmt.Errorf("check automation switch: %w", err)
		}
		if !enabled {
			return nil, fmt.Errorf("系统自动化总开关未启用")
		}
	}

	// Fast-path 1: O(1) zero-DB check by orderID.
	if !opts.DryRun {
		if cached, ok := s.getCachedDelivered(orderID); ok {
			return cached, nil
		}
	}

	canonNo, idemKey, err := s.resolveOrderLockKeysReadOnly(ctx, orderID)
	if err != nil {
		return nil, err
	}

	// Fast-path 2: O(1) composite `order_no::sku_key` check (deduplicates across twin order rows!).
	if !opts.DryRun {
		if cached, ok := s.getCachedDeliveredByKey(idemKey); ok {
			return cached, nil
		}
	}

	// Tier-1 lock on canonical orderNo prevents concurrent Fulfill calls from landing on
	// different SKU locks when product_id is resolved and written back mid-flight.
	unlockOrder := s.acquireIdempotencyLock(orderTier1LockKey(canonNo))
	defer unlockOrder()

	// Tier-2 lock on composite `order_no::sku_key` (always acquired after Tier-1).
	unlockSKU := s.acquireIdempotencyLock(idemKey)
	defer unlockSKU()

	// Re-check fast-paths after acquiring lock so 999 waiting goroutines return in nanoseconds.
	if !opts.DryRun {
		if cached, ok := s.getCachedDelivered(orderID); ok {
			return cached, nil
		}
		if cached, ok := s.getCachedDeliveredByKey(idemKey); ok {
			return cached, nil
		}
	}

	return s.fulfillLocked(ctx, orderID, opts)
}

func (s *Service) fulfillLocked(ctx context.Context, orderID int64, opts FulfillOptions) (*db.Fulfillment, error) {
	fulfillStart := time.Now()
	effActor := resolveFulfillActor(opts)

	order, skuSpec, err := s.loadOrderWithSpec(ctx, orderID)
	if err != nil {
		return nil, err
	}
	order.SKUSpec = skuSpec

	canonicalOrderNo := CanonicalOrderNo(order.Channel, order.OrderNo)
	if canonicalOrderNo == "" {
		return nil, fmt.Errorf("订单缺少有效的订单号")
	}

	rec, subDeliveriesJSON, err := s.loadFulfillmentForOrder(ctx, s.Store.Reader(), orderID, canonicalOrderNo)
	if err != nil {
		return nil, err
	}

	// Idempotency: already delivered -> cache & return immediately without re-buying or re-consuming stock!
	if !opts.DryRun && rec != nil {
		if rec.Status == "delivered" {
			s.putCachedDelivered(rec)
			return rec, nil
		}
		if rec.Status == "processing" && !opts.ForceRetry {
			if !rec.UpdatedAt.IsZero() && time.Since(rec.UpdatedAt) < staleProcessingThreshold {
				return s.awaitPeerFulfillment(ctx, orderID, canonicalOrderNo, rec.SKUKey, rec), nil
			}
			// Stale processing (>= 180s, e.g. container restarted mid-fulfillment): fall through to crash-safe recovery!
		}
		if !opts.ForceRetry && (rec.Status == "webhook_pending" || rec.Status == "delivery_pending") {
			if !rec.UpdatedAt.IsZero() && time.Since(rec.UpdatedAt) < peerAwaitWindow {
				return s.awaitPeerFulfillment(ctx, orderID, canonicalOrderNo, rec.SKUKey, rec), nil
			}
			if !rec.UpdatedAt.IsZero() && time.Since(rec.UpdatedAt) < resumeDeliveryPendingCooldown {
				return rec, nil
			}
			// >= 15s in delivery_pending / webhook_pending: DO NOT return early — safely RESUME delivery phase!
		}
	}

	account, err := s.loadAccount(ctx, order.AccountID)
	if err != nil {
		return nil, err
	}

	// Check history redline & non-shippable/terminal statuses BEFORE RULE_UNBOUND persistence
	// so history/unpaid/closed/already-shipped orders never get spurious failed fulfillment rows.
	if !opts.BypassSwitches && (order.IsHistory || strings.EqualFold(strings.TrimSpace(order.Source), "history")) {
		return nil, fmt.Errorf("历史导入订单仅作归档展示，禁止自动触发发货")
	}

	statusLower := strings.ToLower(strings.TrimSpace(order.Status))
	// Automatic rollback trigger ①: terminal refunded/closed/cancelled order before IM message sent!
	if !opts.DryRun && isTerminalOrderCancelOrRefund(statusLower) {
		if _, rbErr := s.RollbackStockBatch(ctx, order.ID, canonicalOrderNo, "", effActor,
			fmt.Sprintf("订单处于终态 (%s)，拦截发货并处理锁定卡密", order.Status)); rbErr != nil && !errors.Is(rbErr, ErrPlaintextAlreadySent) {
			slog.Warn("terminal order automatic stock rollback warning", "order_id", order.ID, "error", rbErr)
		}
	}

	hasAllocatedContent := rec != nil && rec.Status != "delivered" &&
		(strings.TrimSpace(rec.DeliveredContent) != "" || strings.TrimSpace(subDeliveriesJSON) != "" || strings.TrimSpace(rec.ExternalOrderID) != "")
	if !hasAllocatedContent && statusLower == "shipped" && rec != nil && rec.Status != "delivered" {
		hasAllocatedContent = s.orderHasClaimedInventory(ctx, order.ID, canonicalOrderNo)
	}
	allowShippedRetry := statusLower == "shipped" && (opts.ForceRetry || hasAllocatedContent) && (rec == nil || rec.Status != "delivered")
	if blockedOrderStatuses[statusLower] || (!shippableOrderStatuses[statusLower] && !allowShippedRetry) {
		return nil, fmt.Errorf("订单未确认付款或处于已发货/退款/关闭状态，已严格拦截")
	}

	// Paid non-history order pre-validation: surface RULE_UNBOUND on `fulfillments` (`status='failed'`)
	// rather than leaving the order invisibly hidden as `pending`!
	if !opts.BypassSwitches && (!account.Enabled || !account.AutoDelivery) {
		fe := &FulfillmentError{
			Category:  RULE_UNBOUND,
			Code:      "ACCOUNT_AUTO_DELIVERY_OFF",
			Stage:     "match",
			Retryable: false,
			Message:   "账号未启用或未开启自动发货开关",
		}
		if opts.DryRun {
			return nil, fe
		}
		return s.upsertPreValidationFailure(ctx, rec, order, canonicalOrderNo, skuSpec, effActor, opts.ForceRetry, fe, time.Since(fulfillStart))
	}

	if !opts.DryRun && order.PaidAt == nil {
		nowUTC := db.NowUTC()
		order.PaidAt = &nowUTC
		nowStr := db.FormatUTCTime(nowUTC)
		if _, uErr := s.Store.DB.ExecContext(ctx, `
			UPDATE orders SET paid_at = COALESCE(paid_at, ?), updated_at = ? WHERE id = ?
		`, nowStr, nowStr, order.ID); uErr != nil {
			slog.Warn("backfill order paid_at failed", "order_id", order.ID, "error", uErr)
		}
	}

	// Normalize multi-quantity (`qty = max(1, order.Quantity)`).
	qty := order.Quantity
	if qty < 1 {
		qty = 1
	}
	order.Quantity = qty

	// Multi-spec SKU resolution: check `product_spec_mappings` first, falling back to item/product binding.
	matchStart := time.Now()
	s.resolveOrderProductWithSpec(ctx, order, skuSpec, opts.DryRun)
	var product *db.Product
	var mode string
	var prodLoadErr error
	if order.ProductID != nil {
		p, pErr := s.loadProduct(ctx, *order.ProductID)
		if pErr == nil {
			product = p
		} else {
			prodLoadErr = pErr
		}
	}
	if product == nil {
		if rec == nil || strings.TrimSpace(rec.DeliveredContent) == "" {
			code := "RULE_UNBOUND"
			msg := "订单未绑定有效的自动发货商品规则"
			if prodLoadErr != nil {
				code = "RULE_NOT_FOUND"
				msg = prodLoadErr.Error()
			} else if strings.TrimSpace(skuSpec) != "" {
				code = "SPEC_UNMATCHED"
				msg = fmt.Sprintf("订单未绑定有效的自动发货商品规则（拍下规格「%s」未匹配）", strings.TrimSpace(skuSpec))
			}
			fe := &FulfillmentError{
				Category:  RULE_UNBOUND,
				Code:      code,
				Stage:     "match",
				Retryable: false,
				Message:   msg,
				Err:       prodLoadErr,
			}
			if opts.DryRun {
				return nil, fe
			}
			return s.upsertPreValidationFailure(ctx, rec, order, canonicalOrderNo, skuSpec, effActor, opts.ForceRetry, fe, time.Since(matchStart))
		}
		mode = strings.ToLower(strings.TrimSpace(rec.Mode))
	} else {
		if !product.Active && (rec == nil || strings.TrimSpace(rec.DeliveredContent) == "") {
			fe := &FulfillmentError{
				Category:  RULE_UNBOUND,
				Code:      "RULE_INACTIVE",
				Stage:     "match",
				Retryable: false,
				Message:   "订单绑定的自动发货商品规则已停用",
			}
			if opts.DryRun {
				return nil, fe
			}
			return s.upsertPreValidationFailure(ctx, rec, order, canonicalOrderNo, skuSpec, effActor, opts.ForceRetry, fe, time.Since(matchStart))
		}
		mode = strings.ToLower(strings.TrimSpace(product.DeliveryMode))
	}
	if mode == "" {
		mode = "stock"
	}
	hybridPickedStock := false
	if mode == "supplier" && product != nil {
		mode = s.resolveHybridMode(ctx, rec, product, canonicalOrderNo, qty)
		if mode == "stock" {
			hybridPickedStock = true
		}
	}
	if mode != "text" && mode != "stock" && mode != "webhook" && mode != "supplier" {
		fe := &FulfillmentError{
			Category:  INTERNAL_ERR,
			Code:      "UNKNOWN_DELIVERY_MODE",
			Stage:     "match",
			Retryable: false,
			Message:   fmt.Sprintf("未知发货模式: %s", mode),
		}
		if opts.DryRun {
			return nil, fe
		}
		return s.upsertPreValidationFailure(ctx, rec, order, canonicalOrderNo, skuSpec, effActor, opts.ForceRetry, fe, time.Since(matchStart))
	}
	matchDurMs := time.Since(matchStart).Milliseconds()

	newSKUKey := ResolveSKUKey(order, product, skuSpec)

	// Zero-spend, zero-mutation DryRun preview path.
	if opts.DryRun {
		if rec != nil && strings.TrimSpace(rec.DeliveredContent) != "" {
			return &db.Fulfillment{
				OrderID:          order.ID,
				OrderNo:          canonicalOrderNo,
				SKUKey:           newSKUKey,
				Status:           "dry_run",
				Mode:             mode,
				DeliveredContent: rec.DeliveredContent,
			}, nil
		}
		var previewItems []string
		if mode != "text" {
			previewItems = make([]string, qty)
			for i := 0; i < qty; i++ {
				previewItems[i] = fmt.Sprintf("[DRY-RUN-PREVIEW-%d]", i+1)
			}
		}
		tmpl := ""
		if product != nil {
			tmpl = product.DeliveryTemplate
		}
		return &db.Fulfillment{
			OrderID:          order.ID,
			OrderNo:          canonicalOrderNo,
			SKUKey:           newSKUKey,
			Status:           "dry_run",
			Mode:             mode,
			DeliveredContent: RenderMultiDeliveryTemplate(tmpl, previewItems, order, product, skuSpec),
		}, nil
	}

	// Determine effective SKU key (preserving already-sent SKU key if msg_sent == 1).
	effSKUKey := newSKUKey
	prevSKUKey := ""
	if rec != nil {
		prevSKUKey = strings.TrimSpace(rec.SKUKey)
		if rec.MsgSent && prevSKUKey != "" && prevSKUKey != "default" && prevSKUKey != newSKUKey {
			effSKUKey = prevSKUKey
		}
	}

	// Atomically claim or transition fulfillment record to "processing" at the DB level
	// honoring BOTH `UNIQUE(order_id)` and `uq_fulfillments_order_no_sku(order_no, sku_key)`.
	// IMPORTANT: Do NOT mutate `fulfillments.updated_at` before winning this CAS transition!
	claimStart := time.Now()
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	prevErr := ""
	if rec == nil {
		res, err := s.Store.DB.ExecContext(ctx, `
			INSERT OR IGNORE INTO fulfillments (
				order_id, order_no, sku_key, status, mode, external_order_id, delivered_content,
				ship_confirmed, msg_sent, error, error_category, error_code, retryable, failed_stage,
				retry_count, upstream_status, sub_deliveries_json, created_at, updated_at
			) VALUES (?, ?, ?, 'processing', ?, '', '', 0, 0, '', '', '', 0, '', 0, '', '', ?, ?)
		`, order.ID, canonicalOrderNo, effSKUKey, mode, nowStr, nowStr)
		if err != nil {
			return nil, fmt.Errorf("create fulfillment: %w", err)
		}
		affected, aErr := res.RowsAffected()
		if aErr != nil {
			return nil, fmt.Errorf("check create fulfillment rows affected: %w", aErr)
		}
		if affected == 0 {
			// Another worker/instance or twin order inserted concurrently; await brief in-flight completion and honor its state.
			existing, _, lErr := s.loadFulfillmentForOrder(ctx, s.Store.DB, order.ID, canonicalOrderNo, effSKUKey)
			if lErr != nil || existing == nil {
				return nil, fmt.Errorf("fulfillment concurrent insert reload failed: %w", lErr)
			}
			return s.awaitPeerFulfillment(ctx, order.ID, canonicalOrderNo, effSKUKey, existing), nil
		}
		fid, idErr := res.LastInsertId()
		if idErr != nil {
			return nil, fmt.Errorf("read fulfillment last insert id: %w", idErr)
		}
		rec = &db.Fulfillment{
			ID:        fid,
			OrderID:   order.ID,
			OrderNo:   canonicalOrderNo,
			SKUKey:    effSKUKey,
			Status:    "processing",
			Mode:      mode,
			CreatedAt: nowUTC,
			UpdatedAt: nowUTC,
		}
	} else {
		prevErr = rec.Error
		prevMode := strings.ToLower(strings.TrimSpace(rec.Mode))
		prevExtOrderID := strings.TrimSpace(rec.ExternalOrderID)
		var (
			res  sql.Result
			uErr error
		)
		if opts.ForceRetry {
			res, uErr = s.Store.DB.ExecContext(ctx, `
				UPDATE fulfillments
				SET order_no = ?, sku_key = ?, mode = ?, status = 'processing', error = '', updated_at = ?
				WHERE id = ? AND status != 'delivered'
			`, canonicalOrderNo, effSKUKey, mode, nowStr, rec.ID)
		} else {
			staleProcCutoff := db.FormatUTCTime(nowUTC.Add(-staleProcessingThreshold))
			pendResumeCutoff := db.FormatUTCTime(nowUTC.Add(-resumeDeliveryPendingCooldown))
			res, uErr = s.Store.DB.ExecContext(ctx, `
				UPDATE fulfillments
				SET order_no = ?, sku_key = ?, mode = ?, status = 'processing', error = '', updated_at = ?
				WHERE id = ?
				  AND status != 'delivered'
				  AND (
				      status NOT IN ('processing', 'delivery_pending', 'webhook_pending')
				      OR (status IN ('delivery_pending', 'webhook_pending') AND updated_at <= ?)
				      OR (status = 'processing' AND updated_at <= ?)
				  )
			`, canonicalOrderNo, effSKUKey, mode, nowStr, rec.ID, pendResumeCutoff, staleProcCutoff)
		}
		if uErr != nil {
			return nil, fmt.Errorf("mark fulfillment processing: %w", uErr)
		}
		affected, aErr := res.RowsAffected()
		if aErr != nil {
			return nil, fmt.Errorf("check mark processing rows affected: %w", aErr)
		}
		if affected == 0 {
			existing, _, lErr := s.loadFulfillmentForOrder(ctx, s.Store.DB, order.ID, canonicalOrderNo, effSKUKey)
			if lErr == nil && existing != nil {
				if existing.Status == "delivered" {
					s.putCachedDelivered(existing)
					return existing, nil
				}
				return s.awaitPeerFulfillment(ctx, order.ID, canonicalOrderNo, effSKUKey, existing), nil
			}
			return nil, fmt.Errorf("fulfillment state conflict")
		}
		// Reload latest committed writer snapshot after winning CAS lock.
		if latest, latestSubs, lErr := s.loadFulfillmentForOrder(ctx, s.Store.DB, order.ID, canonicalOrderNo, effSKUKey); lErr == nil && latest != nil {
			rec = latest
			subDeliveriesJSON = latestSubs
		} else {
			rec.OrderNo = canonicalOrderNo
			rec.SKUKey = effSKUKey
			rec.Mode = mode
			rec.Status = "processing"
			rec.Error = ""
			rec.UpdatedAt = nowUTC
		}

		// Automatic rollback trigger ②: AFTER winning CAS, if a real prior SKU rule changed on retry
		// (`prevSKUKey != "" && prevSKUKey != "default" && prevSKUKey != newSKUKey`) OR locked stock
		// exists under a different product_id while `msg_sent == 0`, release old locked stock & stale content
		// ONLY when the previous fulfillment was stock-backed with no paid upstream order.
		ruleChanged := prevSKUKey != "" && prevSKUKey != "default" && prevSKUKey != newSKUKey
		if !ruleChanged && product != nil && !rec.MsgSent {
			ruleChanged = s.orderHasLockedStockForOtherProduct(ctx, order.ID, canonicalOrderNo, product.ID)
		}
		hasUpstreamPaid := prevExtOrderID != "" || s.orderHasUpstreamFulfillmentSlot(ctx, canonicalOrderNo)
		if ruleChanged && !rec.MsgSent && prevMode == "stock" && !hasUpstreamPaid {
			rbSKU := prevSKUKey
			if rbSKU == "default" {
				rbSKU = ""
			}
			_, rbErr := s.RollbackStockBatch(ctx, order.ID, canonicalOrderNo, rbSKU, effActor,
				fmt.Sprintf("重试检测到发货规则由 %s 变更为 %s，自动回滚旧规则锁定卡密", prevSKUKey, newSKUKey))
			if errors.Is(rbErr, ErrPlaintextAlreadySent) {
				rec.MsgSent = true
				if prevSKUKey != "" && prevSKUKey != "default" {
					effSKUKey = prevSKUKey
					rec.SKUKey = prevSKUKey
				}
			} else if rbErr != nil {
				return nil, fmt.Errorf("切换规则释放旧锁定卡密失败: %w", rbErr)
			} else {
				rec.DeliveredContent = ""
				subDeliveriesJSON = ""
				rec.SKUKey = newSKUKey
				effSKUKey = newSKUKey
			}
		}
	}
	claimDurMs := time.Since(claimStart).Milliseconds()

	if opts.ForceRetry {
		s.appendOrderLogSafe(ctx, db.OrderOperationLog{
			OrderID:      order.ID,
			OrderNo:      canonicalOrderNo,
			SKUKey:       effSKUKey,
			EventType:    db.OrderEventManualRetry,
			Stage:        "idempotency",
			Actor:        effActor,
			Status:       "ok",
			DurationMs:   claimDurMs,
			Summary:      "触发订单手动安全补发/重试",
			MetadataJSON: fmt.Sprintf(`{"force_retry":true,"bypass_switches":%v}`, opts.BypassSwitches),
		})
	}
	if product != nil && strings.TrimSpace(rec.DeliveredContent) == "" {
		metaBytes, mErr := json.Marshal(map[string]any{
			"product_id":    product.ID,
			"product_name":  product.Name,
			"delivery_mode": mode,
			"sku_key":       effSKUKey,
			"sku_spec":      skuSpec,
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		s.appendOrderLogSafe(ctx, db.OrderOperationLog{
			OrderID:      order.ID,
			OrderNo:      canonicalOrderNo,
			SKUKey:       effSKUKey,
			EventType:    db.OrderEventSKUMatched,
			Stage:        "match",
			Actor:        effActor,
			Status:       "ok",
			DurationMs:   matchDurMs,
			Summary:      fmt.Sprintf("已匹配自动发货规则「%s」（模式：%s，SKU：%s）", product.Name, mode, effSKUKey),
			MetadataJSON: metaStr,
		})
	}
	s.appendOrderLogSafe(ctx, db.OrderOperationLog{
		OrderID:      order.ID,
		OrderNo:      canonicalOrderNo,
		SKUKey:       effSKUKey,
		EventType:    db.OrderEventIdempotencyClaim,
		Stage:        "idempotency",
		Actor:        effActor,
		Status:       "ok",
		DurationMs:   claimDurMs,
		Summary:      fmt.Sprintf("已抢占复合幂等锁 %s::%s（数量 ×%d）", canonicalOrderNo, effSKUKey, qty),
		MetadataJSON: fmt.Sprintf(`{"fulfillment_id":%d,"idem_key":%q,"quantity":%d,"resumed":%v}`, rec.ID, ComposeIdempotencyKey(canonicalOrderNo, effSKUKey), qty, strings.TrimSpace(rec.DeliveredContent) != ""),
	})

	if hybridPickedStock {
		s.appendOrderLogSafe(ctx, db.OrderOperationLog{
			OrderID:    order.ID,
			OrderNo:    canonicalOrderNo,
			SKUKey:     effSKUKey,
			EventType:  db.OrderEventSKUMatched,
			Stage:      "match",
			Actor:      effActor,
			Status:     "ok",
			DurationMs: 0,
			Summary:    "已优先使用本地卡密发货（规则为货源代发）",
		})
	}
	supplierOpts := append([]suppliers.BuildOption{}, s.SupplierOpts...)
	supplierOpts = append(supplierOpts, opts.SupplierOpts...)

	isXianyu := order.Channel == "" || strings.EqualFold(order.Channel, "xianyu")
	resolveConvIfNeeded := func() {
		if strings.TrimSpace(order.ConversationID) == "" && s.ResolveConversation != nil {
			if resolvedCID, rErr := s.ResolveConversation(ctx, account, order); rErr == nil && strings.TrimSpace(resolvedCID) != "" {
				order.ConversationID = strings.TrimSpace(resolvedCID)
				if cErr := execCriticalCheckpoint(ctx, "persist_order_conversation_id", func(cpCtx context.Context) error {
					_, uErr := s.Store.DB.ExecContext(cpCtx, `
						UPDATE orders SET conversation_id = ?, updated_at = ? WHERE id = ?
					`, order.ConversationID, db.FormatUTCTime(db.NowUTC()), order.ID)
					return uErr
				}); cErr != nil {
					slog.Warn("persist resolved conversation_id failed", "order_id", order.ID, "error", cErr)
				}
			}
		}
	}

	partialResume := rec != nil && strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "partial")

	runSupplierAcquire := func() (string, string, bool, *db.Fulfillment, error) {
		if allItems, unsentItems, ok, rErr := s.recoverCompletedSlotsOrSubsWithUnsent(ctx, rec, canonicalOrderNo, effSKUKey, subDeliveriesJSON, qty); rErr != nil {
			return "", "", false, nil, rErr
		} else if ok {
			full := RenderMultiDeliveryTemplate(product.DeliveryTemplate, allItems, order, product, skuSpec)
			if partialResume && len(unsentItems) > 0 {
				im := RenderMultiDeliveryTemplate(product.DeliveryTemplate, unsentItems, order, product, skuSpec)
				return im, full, true, nil, nil
			}
			return full, full, false, nil, nil
		}
		supStart := time.Now()
		if product.SupplierID == nil {
			f, fErr := s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, 0, "match", nil, "supplier 模式规则未绑定有效供货商")
			return "", "", false, f, fErr
		}
		sup, err := s.loadSupplier(ctx, *product.SupplierID)
		if err != nil {
			f, fErr := s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, time.Since(supStart).Milliseconds(), "match", err, err.Error())
			return "", "", false, f, fErr
		}
		allItems, unsentItems, sErr := s.fulfillSupplierItems(ctx, rec, canonicalOrderNo, effSKUKey, subDeliveriesJSON, sup, product, order, account, qty, supplierOpts)
		supDurMs := time.Since(supStart).Milliseconds()
		if sErr != nil {
			var pfe *partialSupplierFailureError
			if errors.As(sErr, &pfe) && pfe != nil {
				f, fErr := s.handlePartialSupplierFailure(
					ctx, rec, prevErr, opts, effActor, supDurMs,
					canonicalOrderNo, effSKUKey, subDeliveriesJSON,
					sup, product, order, account, skuSpec, qty, isXianyu, resolveConvIfNeeded, pfe,
				)
				return "", "", false, f, fErr
			}
			f, fErr := s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, supDurMs, "supplier", sErr, security.Redact(sErr.Error(), sup.APIKey))
			return "", "", false, f, fErr
		}
		s.logSupplierPurchased(ctx, order.ID, canonicalOrderNo, effSKUKey, effActor, "supplier", sup.Name, rec.ExternalOrderID, rec.CostCNY, allItems, supDurMs)
		full := RenderMultiDeliveryTemplate(product.DeliveryTemplate, allItems, order, product, skuSpec)
		if partialResume && len(unsentItems) > 0 {
			im := RenderMultiDeliveryTemplate(product.DeliveryTemplate, unsentItems, order, product, skuSpec)
			return im, full, true, nil, nil
		}
		return full, full, false, nil, nil
	}

	// Step 1: Acquire content (reuse previously persisted delivered_content, fulfillment_slots, or sub_deliveries_json!).
	renderedText := rec.DeliveredContent
	fullDeliveredContent := rec.DeliveredContent
	hasUnsentPartialItems := false
	if strings.TrimSpace(renderedText) == "" || partialResume {
		if product == nil {
			return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, 0, "match", nil, "订单未绑定有效的自动发货商品规则")
		}
		switch mode {
		case "text":
			renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, nil, order, product, skuSpec)
			if strings.TrimSpace(renderedText) == "" {
				return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, 0, "internal", nil, "固定话术渲染结果为空")
			}
			fullDeliveredContent = renderedText
			if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID:       rec.ID,
				OrderNo:             canonicalOrderNo,
				SKUKey:              effSKUKey,
				SlotIndex:           1,
				State:               "delivered",
				ContentCipherOrText: renderedText,
			}); err != nil {
				return nil, fmt.Errorf("checkpoint text fulfillment_slot: %w", err)
			}

		case "stock":
			lockStart := time.Now()
			lockedItems, err := s.lockStockBatchWithActor(ctx, rec.ID, product.ID, order.ID, canonicalOrderNo, effSKUKey, qty, DefaultStockLockLeaseTTL, effActor)
			if err != nil {
				var fe *FulfillmentError
				isStockShort := errors.As(err, &fe) && fe.Code == "STOCK_INSUFFICIENT"
				if isStockShort && strings.EqualFold(strings.TrimSpace(product.DeliveryMode), "supplier") && len(lockedItems) == 0 {
					mode = "supplier"
					rec.Mode = "supplier"
					_, _ = s.Store.DB.ExecContext(ctx, `UPDATE fulfillments SET mode = 'supplier', updated_at = ? WHERE id = ?`, db.FormatUTCTime(db.NowUTC()), rec.ID)
					s.appendOrderLogSafe(ctx, db.OrderOperationLog{
						OrderID:    order.ID,
						OrderNo:    canonicalOrderNo,
						SKUKey:     effSKUKey,
						EventType:  db.OrderEventSKUMatched,
						Stage:      "stock",
						Actor:      effActor,
						Status:     "ok",
						DurationMs: time.Since(lockStart).Milliseconds(),
						Summary:    "订单优先卡密不足，自动转上游货源",
					})
					imText, fullText, hasUnsent, failRec, failErr := runSupplierAcquire()
					if failRec != nil || failErr != nil {
						return failRec, failErr
					}
					renderedText = imText
					fullDeliveredContent = fullText
					hasUnsentPartialItems = hasUnsent
				} else {
					return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, time.Since(lockStart).Milliseconds(), "stock", err, err.Error())
				}
			} else {
				claimedContents := make([]string, 0, len(lockedItems))
				for _, it := range lockedItems {
					claimedContents = append(claimedContents, it.Content)
				}
				renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, claimedContents, order, product, skuSpec)
				fullDeliveredContent = renderedText
			}

		case "supplier":
			imText, fullText, hasUnsent, failRec, failErr := runSupplierAcquire()
			if failRec != nil || failErr != nil {
				return failRec, failErr
			}
			renderedText = imText
			fullDeliveredContent = fullText
			hasUnsentPartialItems = hasUnsent

		case "webhook":
			if allItems, unsentItems, ok, rErr := s.recoverCompletedSlotsOrSubsWithUnsent(ctx, rec, canonicalOrderNo, effSKUKey, subDeliveriesJSON, qty); rErr != nil {
				return nil, rErr
			} else if ok {
				full := RenderMultiDeliveryTemplate(product.DeliveryTemplate, allItems, order, product, skuSpec)
				if partialResume && len(unsentItems) > 0 {
					renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, unsentItems, order, product, skuSpec)
					hasUnsentPartialItems = true
				} else {
					renderedText = full
				}
				fullDeliveredContent = full
			} else {
				whStart := time.Now()
				allItems, unsentItems, wErr := s.fulfillWebhookItems(ctx, rec, canonicalOrderNo, effSKUKey, subDeliveriesJSON, product, order, account, qty, supplierOpts)
				whDurMs := time.Since(whStart).Milliseconds()
				if wErr != nil {
					var pfe *partialSupplierFailureError
					if errors.As(wErr, &pfe) && pfe != nil {
						return s.handlePartialSupplierFailure(
							ctx, rec, prevErr, opts, effActor, whDurMs,
							canonicalOrderNo, effSKUKey, subDeliveriesJSON,
							nil, product, order, account, skuSpec, qty, isXianyu, resolveConvIfNeeded, pfe,
						)
					}
					return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, whDurMs, "supplier", wErr, security.Redact(wErr.Error()))
				}
				s.logSupplierPurchased(ctx, order.ID, canonicalOrderNo, effSKUKey, effActor, "webhook", "", rec.ExternalOrderID, rec.CostCNY, allItems, whDurMs)
				full := RenderMultiDeliveryTemplate(product.DeliveryTemplate, allItems, order, product, skuSpec)
				if partialResume && len(unsentItems) > 0 {
					renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, unsentItems, order, product, skuSpec)
					hasUnsentPartialItems = true
				} else {
					renderedText = full
				}
				fullDeliveredContent = full
			}
		}

		if strings.TrimSpace(fullDeliveredContent) == "" {
			fullDeliveredContent = renderedText
		}

		// Persist acquired content with retrying critical checkpoint so allocated stock/supplier deliverables are NEVER lost!
		if err := execCriticalCheckpoint(ctx, "persist_delivered_content", func(cpCtx context.Context) error {
			cpTime := db.NowUTC()
			rec.DeliveredContent = fullDeliveredContent
			rec.Status = "delivery_pending"
			if partialResume && hasUnsentPartialItems && isXianyu && !opts.SkipPlatformDelivery && s.SendMessage != nil {
				rec.UpstreamStatus = "partial"
			} else if strings.TrimSpace(rec.UpstreamStatus) == "" || strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "partial") {
				rec.UpstreamStatus = "delivered"
			}
			rec.UpdatedAt = cpTime
			_, uErr := s.Store.DB.ExecContext(cpCtx, `
				UPDATE fulfillments
				SET delivered_content = ?, external_order_id = ?, supplier_id = ?, cost_cny = ?,
				    upstream_status = ?, status = 'delivery_pending', updated_at = ?
				WHERE id = ?
			`, rec.DeliveredContent, rec.ExternalOrderID, rec.SupplierID, rec.CostCNY, rec.UpstreamStatus, db.FormatUTCTime(cpTime), rec.ID)
			return uErr
		}); err != nil {
			return nil, fmt.Errorf("persist delivered_content: %w", err)
		}
	}

	// Step 2: Deliver to buyer (Xianyu IM + ConfirmShipment) unless skipped or non-Xianyu channel.
	stockCommitted := false
	if isXianyu && !opts.SkipPlatformDelivery {
		resolveConvIfNeeded()

		extID := fmt.Sprintf("fulfill-%d", order.ID)
		alreadySent := rec.MsgSent
		if partialResume && hasUnsentPartialItems {
			alreadySent = false
		}
		if !alreadySent {
			var exists int
			qErr := s.Store.DB.QueryRowContext(ctx, `
				SELECT 1 FROM messages
				WHERE account_id = ?
				  AND (external_id = ? OR external_id = ?)
				LIMIT 1
			`, account.ID, extID, fmt.Sprintf("fulfill-%d", rec.OrderID)).Scan(&exists)
			if qErr == nil && exists == 1 {
				alreadySent = true
				rec.MsgSent = true
				if cErr := execCriticalCheckpoint(ctx, "sync_msg_sent_from_messages", func(cpCtx context.Context) error {
					_, uErr := s.Store.DB.ExecContext(cpCtx, `
						UPDATE fulfillments SET msg_sent = 1, updated_at = ? WHERE id = ?
					`, db.FormatUTCTime(db.NowUTC()), rec.ID)
					return uErr
				}); cErr != nil {
					return nil, cErr
				}
			}
		}

		if s.SendMessage != nil && !alreadySent {
			imStart := time.Now()
			jitterEnabled := s.isJitterEnabled(ctx)
			outboundText := ApplyJitter(renderedText, order.OrderNo, time.Now().UTC(), jitterEnabled)

			sendErr := s.SendMessage(ctx, account.ID, order.ConversationID, order.BuyerID, outboundText)
			if sendErr != nil && isTransientDeliveryNetworkError(sendErr) && ctx.Err() == nil {
				if s.waitRetryBackoff(ctx) {
					resolveConvIfNeeded()
					sendErr = s.SendMessage(ctx, account.ID, order.ConversationID, order.BuyerID, outboundText)
				}
			}
			imDurMs := time.Since(imStart).Milliseconds()
			if sendErr != nil {
				wrappedSendErr := fmt.Errorf("站内发货消息发送失败: %w", sendErr)
				errMsg := wrappedSendErr.Error()
				if isTransientDeliveryNetworkError(sendErr) || ctx.Err() != nil {
					return s.parkDeliveryPending(ctx, rec, "im", wrappedSendErr, errMsg)
				}
				return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, imDurMs, "im", wrappedSendErr, errMsg)
			}

			// Persist msg_sent=1 BEFORE ConfirmShipment using retrying critical checkpoint so retries NEVER duplicate IM delivery.
			if err := execCriticalCheckpoint(ctx, "persist_msg_sent_and_message", func(cpCtx context.Context) error {
				sentUTC := db.NowUTC()
				sentAt := db.FormatUTCTime(sentUTC)
				rec.MsgSent = true
				rec.UpdatedAt = sentUTC
				if _, uErr := s.Store.DB.ExecContext(cpCtx, `
					UPDATE fulfillments SET msg_sent = 1, updated_at = ? WHERE id = ?
				`, sentAt, rec.ID); uErr != nil {
					return fmt.Errorf("update fulfillments msg_sent=1: %w", uErr)
				}
				msgRes, mErr := s.Store.DB.ExecContext(cpCtx, `
					INSERT OR IGNORE INTO messages
					(account_id, external_id, conversation_id, sender_id, sender_nick, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, platform_version)
					VALUES (?, ?, ?, ?, ?, ?, ?, 'out', ?, 1, ?, 'text', 'auto', '{}', 0)
				`, account.ID, extID, order.ConversationID, account.AccountID, account.Nickname, order.BuyerNick, order.ItemID, outboundText, sentAt)
				if mErr != nil {
					return fmt.Errorf("insert outbound fulfillment message: %w", mErr)
				}
				msgInc := 0
				if msgRes != nil {
					if n, aErr := msgRes.RowsAffected(); aErr == nil && n > 0 {
						msgInc = 1
					}
				}
				if strings.TrimSpace(order.ConversationID) != "" {
					if _, cErr := s.Store.DB.ExecContext(cpCtx, `
						INSERT INTO chat_conversations
						(account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar, item_id, item_title, item_image,
						 last_message, last_message_at, last_message_direction, order_no, unread_count, message_count, platform_version, sort_index, history_complete, created_at, updated_at)
						VALUES (?, ?, 'seller', ?, ?, '', ?, ?, '', ?, ?, 'out', ?, 0, 1, 0, 0, 0, ?, ?)
						ON CONFLICT(account_id, conversation_id) DO UPDATE SET
							buyer_id = CASE WHEN excluded.buyer_id != '' THEN excluded.buyer_id ELSE chat_conversations.buyer_id END,
							buyer_nick = CASE WHEN excluded.buyer_nick != '' THEN excluded.buyer_nick ELSE chat_conversations.buyer_nick END,
							item_id = CASE WHEN excluded.item_id != '' THEN excluded.item_id ELSE chat_conversations.item_id END,
							item_title = CASE WHEN excluded.item_title != '' THEN excluded.item_title ELSE chat_conversations.item_title END,
							last_message = excluded.last_message,
							last_message_at = excluded.last_message_at,
							last_message_direction = 'out',
							order_no = CASE WHEN excluded.order_no != '' THEN excluded.order_no ELSE chat_conversations.order_no END,
							unread_count = 0,
							message_count = chat_conversations.message_count + ?,
							updated_at = excluded.updated_at
					`, account.ID, order.ConversationID, order.BuyerID, order.BuyerNick, order.ItemID, order.ItemTitle,
						outboundText, sentAt, order.OrderNo, sentAt, sentAt, msgInc); cErr != nil {
						return fmt.Errorf("upsert chat_conversations after send: %w", cErr)
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}

			s.appendOrderLogSafe(ctx, db.OrderOperationLog{
				OrderID:      order.ID,
				OrderNo:      canonicalOrderNo,
				SKUKey:       effSKUKey,
				EventType:    db.OrderEventIMMsgSent,
				Stage:        "im",
				Actor:        effActor,
				Status:       "ok",
				DurationMs:   imDurMs,
				Summary:      "闲鱼站内信自动发货消息已送达买家",
				MetadataJSON: fmt.Sprintf(`{"conversation_id":%q,"external_id":%q}`, order.ConversationID, extID),
			})
			if partialResume {
				if mErr := s.markAllSlotsSentToBuyer(ctx, rec, canonicalOrderNo, effSKUKey, qty); mErr != nil {
					slog.Warn("markAllSlotsSentToBuyer warning", "order_id", order.ID, "error", mErr)
				}
				rec.UpstreamStatus = "delivered"
			}
		}

		// B2 state machine: msg_sent == 1 is the irreversible point of consumption.
		// Commit locked stock immediately BEFORE ConfirmShipment so a shipment confirmation
		// failure never leaves sent cards lingering in `locked` until the lease sweeper runs.
		if mode == "stock" && rec.MsgSent {
			if _, err := s.commitStockBatchWithActor(ctx, rec.ID, order.ID, canonicalOrderNo, effSKUKey, effActor); err != nil {
				return nil, fmt.Errorf("commit 2-phase stock batch after msg_sent: %w", err)
			}
			stockCommitted = true
		}

		if s.ConfirmShipment != nil && !rec.ShipConfirmed {
			shipStart := time.Now()
			msgDeliveredOrNotRequired := rec.MsgSent || s.SendMessage == nil
			shipErr := s.ConfirmShipment(ctx, account, order.OrderNo)
			if shipErr != nil && msgDeliveredOrNotRequired && isAlreadyShippedConfirmError(shipErr) {
				shipErr = nil
			}
			if shipErr != nil && isTransientDeliveryNetworkError(shipErr) && ctx.Err() == nil {
				if s.waitRetryBackoff(ctx) {
					shipErr = s.ConfirmShipment(ctx, account, order.OrderNo)
					if shipErr != nil && msgDeliveredOrNotRequired && isAlreadyShippedConfirmError(shipErr) {
						shipErr = nil
					}
				}
			}
			shipDurMs := time.Since(shipStart).Milliseconds()
			if shipErr != nil {
				wrappedShipErr := fmt.Errorf("平台确认发货失败: %w", shipErr)
				errMsg := wrappedShipErr.Error()
				if isTransientDeliveryNetworkError(shipErr) || ctx.Err() != nil {
					return s.parkDeliveryPending(ctx, rec, "consign", wrappedShipErr, errMsg)
				}
				return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, shipDurMs, "consign", wrappedShipErr, errMsg)
			}
			rec.ShipConfirmed = true
			if err := execCriticalCheckpoint(ctx, "persist_ship_confirmed", func(cpCtx context.Context) error {
				_, uErr := s.Store.DB.ExecContext(cpCtx, `
					UPDATE fulfillments SET ship_confirmed = 1, updated_at = ? WHERE id = ?
				`, db.FormatUTCTime(db.NowUTC()), rec.ID)
				return uErr
			}); err != nil {
				return nil, err
			}

			s.appendOrderLogSafe(ctx, db.OrderOperationLog{
				OrderID:      order.ID,
				OrderNo:      canonicalOrderNo,
				SKUKey:       effSKUKey,
				EventType:    db.OrderEventPlatformShipped,
				Stage:        "consign",
				Actor:        effActor,
				Status:       "ok",
				DurationMs:   shipDurMs,
				Summary:      "闲鱼平台虚拟确认发货已完成",
				MetadataJSON: `{"ship_confirmed":true}`,
			})
		}
	}

	// Step 3: Phase 2A CommitStockBatch (`locked -> consumed`) for non-IM/SkipPlatformDelivery paths + Finalize fulfillment `'delivered'`!
	if mode == "stock" && !stockCommitted {
		if _, err := s.commitStockBatchWithActor(ctx, rec.ID, order.ID, canonicalOrderNo, effSKUKey, effActor); err != nil {
			return nil, fmt.Errorf("commit 2-phase stock batch: %w", err)
		}
	}

	if err := execCriticalCheckpoint(ctx, "finalize_fulfillment_delivered", func(cpCtx context.Context) error {
		doneUTC := db.NowUTC()
		doneAt := db.FormatUTCTime(doneUTC)
		rec.OrderNo = canonicalOrderNo
		rec.SKUKey = effSKUKey
		rec.Status = "delivered"
		if strings.TrimSpace(fullDeliveredContent) != "" {
			rec.DeliveredContent = fullDeliveredContent
		}
		if strings.TrimSpace(rec.UpstreamStatus) == "" || strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "partial") {
			rec.UpstreamStatus = "delivered"
		}
		rec.Error = ""
		rec.ErrorCategory = ""
		rec.ErrorCode = ""
		rec.Retryable = false
		rec.FailedStage = ""
		rec.UpdatedAt = doneUTC

		if _, uErr := s.Store.DB.ExecContext(cpCtx, `
			UPDATE fulfillments
			SET order_no = ?, sku_key = ?, status = 'delivered', ship_confirmed = ?, msg_sent = ?,
			    delivered_content = ?, upstream_status = ?,
			    error = '', error_category = '', error_code = '', retryable = 0, failed_stage = '',
			    updated_at = ?
			WHERE id = ?
		`, canonicalOrderNo, effSKUKey, rec.ShipConfirmed, rec.MsgSent, rec.DeliveredContent, rec.UpstreamStatus, doneAt, rec.ID); uErr != nil {
			return fmt.Errorf("update fulfillments delivered: %w", uErr)
		}
		if _, oErr := s.Store.DB.ExecContext(cpCtx, `
			UPDATE orders
			SET status = CASE WHEN status IN ('paid','pending_ship','待发货','已付款','买家已付款') THEN 'shipped' ELSE status END,
			    shipped_at = COALESCE(shipped_at, ?),
			    updated_at = ?
			WHERE id = ?
		`, doneAt, doneAt, order.ID); oErr != nil {
			return fmt.Errorf("update order shipped status: %w", oErr)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("finalize fulfillment: %w", err)
	}

	s.putCachedDelivered(rec)
	slog.Info("order fulfillment delivered",
		"order_no", canonicalOrderNo,
		"account_id", order.AccountID,
		"sku_key", effSKUKey,
		"mode", mode,
		"actor", effActor,
		"duration_ms", time.Since(fulfillStart).Milliseconds(),
	)
	prodName := order.ItemTitle
	if product != nil && strings.TrimSpace(product.Name) != "" {
		prodName = product.Name
	}
	s.dispatchNotify("order_delivered", "自动发货成功", fmt.Sprintf("订单 `%s`（%s）已通过 `%s` 模式完成交付。", order.OrderNo, prodName, mode))
	return rec, nil
}

func (s *Service) waitRetryBackoff(ctx context.Context) bool {
	base := s.deliveryRetryDelay
	if base <= 0 {
		base = defaultDeliveryRetryDelay
	}
	jitterWindow := base / 4
	d := base
	if jitterWindow > 0 {
		d = base - jitterWindow/2 + time.Duration(rand.Int64N(int64(jitterWindow)+1))
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func isAlreadyShippedConfirmError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	for _, neg := range []string{
		"未付款", "待付款", "已关闭", "交易关闭", "退款",
		"not_pay", "wait_buyer_pay", "trade_closed", "refund",
		"session_expired", "rgv587", "user_validate", "未登录", "cookie",
	} {
		if strings.Contains(msg, neg) {
			return false
		}
	}
	for _, marker := range []string{
		"already shipped", "already_shipped",
		"already consigned", "already_consign", "has_consigned", "consign_already",
		"repeat_consign", "duplicate_consign", "dummy_consign_status",
		"已发货", "已经发货", "重复发货", "无需重复发货", "卖家已发货",
		"等待买家确认收货", "交易成功", "已完成", "trade_finished", "trade_success",
		"状态不支持发货", "当前状态不支持发货", "订单状态不支持发货",
		"trade_status_not_match", "status_not_match",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func isTransientDeliveryNetworkError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	for _, perm := range []string{
		"session_expired", "rgv587", "fail_sys_user_validate",
		"order_not_exist", "未登录", "滑块", "风控",
	} {
		if strings.Contains(msg, perm) {
			return false
		}
	}
	for _, marker := range []string{
		"websocket 未连接", "websocket not connected", "ws not connected",
		"未连接", "连接已关闭", "connection closed", "close sent",
		"use of closed network connection", "broken pipe", "connection reset",
		"connection refused", "eof", "i/o timeout", "tls handshake timeout",
		"context deadline exceeded", "timeout", "timed out", "超时",
		"network", "dial tcp", "no such host", "temporary failure", "server misbehaving",
		"502", "503", "504", "bad gateway", "service unavailable", "gateway timeout",
		"rate limit", "too many requests", "429",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func (s *Service) appendOrderLogSafe(ctx context.Context, entry db.OrderOperationLog) {
	if s == nil || s.Store == nil {
		return
	}
	lCtx, lCancel := checkpointCtx(ctx)
	defer lCancel()
	if logErr := s.Store.AppendOrderLog(lCtx, entry); logErr != nil {
		slog.Warn("append order_operation_logs warning", "event_type", entry.EventType, "order_id", entry.OrderID, "error", logErr)
	}
}

func (s *Service) logSupplierPurchased(
	ctx context.Context,
	orderID int64,
	canonicalOrderNo, skuKey, actor, mode, supplierName, upstreamOrderID string,
	costCNY *float64,
	items []string,
	durationMs int64,
) {
	previews := make([]string, 0, len(items))
	for _, it := range items {
		previews = append(previews, db.MaskCardPreview(it))
	}
	meta := map[string]any{
		"mode":              mode,
		"upstream_order_id": upstreamOrderID,
		"slot_count":        len(items),
		"masked_previews":   previews,
	}
	if supplierName != "" {
		meta["supplier_name"] = supplierName
	}
	if costCNY != nil {
		meta["cost_cny"] = *costCNY
	}
	metaBytes, mErr := json.Marshal(meta)
	metaStr := "{}"
	if mErr == nil {
		metaStr = string(metaBytes)
	}
	summary := fmt.Sprintf("上游货源取货成功（共 %d 件）", len(items))
	if strings.TrimSpace(upstreamOrderID) != "" {
		summary = fmt.Sprintf("上游货源取货成功（共 %d 件，上游单号：%s）", len(items), upstreamOrderID)
	}
	s.appendOrderLogSafe(ctx, db.OrderOperationLog{
		OrderID:      orderID,
		OrderNo:      canonicalOrderNo,
		SKUKey:       skuKey,
		EventType:    db.OrderEventSupplierPurchased,
		Stage:        "supplier",
		Actor:        actor,
		Status:       "ok",
		DurationMs:   durationMs,
		Summary:      summary,
		MetadataJSON: metaStr,
	})
}

func (s *Service) upsertPreValidationFailure(
	ctx context.Context,
	rec *db.Fulfillment,
	order *db.Order,
	canonicalOrderNo, skuSpec, actor string,
	forceNotify bool,
	fe *FulfillmentError,
	dur time.Duration,
) (*db.Fulfillment, error) {
	errMsg := fe.Error()
	if runes := []rune(errMsg); len(runes) > 2000 {
		errMsg = string(runes[:2000])
	}
	skuKey := ResolveSKUKey(order, nil, skuSpec)
	if rec != nil && strings.TrimSpace(rec.SKUKey) != "" && strings.TrimSpace(rec.SKUKey) != "default" {
		skuKey = strings.TrimSpace(rec.SKUKey)
	}
	prevErr := ""
	if rec != nil {
		prevErr = rec.Error
	}
	retryableInt := 0
	if fe.Retryable {
		retryableInt = 1
	}

	if cErr := execCriticalCheckpoint(ctx, "upsert_prevalidation_failure", func(cpCtx context.Context) error {
		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		if rec == nil {
			res, iErr := s.Store.DB.ExecContext(cpCtx, `
				INSERT OR IGNORE INTO fulfillments (
					order_id, order_no, sku_key, status, mode, external_order_id, delivered_content,
					ship_confirmed, msg_sent, error, error_category, error_code, retryable, failed_stage,
					retry_count, last_error_at, upstream_status, sub_deliveries_json, created_at, updated_at
				) VALUES (?, ?, ?, 'failed', '', '', '', 0, 0, ?, ?, ?, ?, ?, 1, ?, '', '', ?, ?)
			`, order.ID, canonicalOrderNo, skuKey, errMsg, fe.Category, fe.Code, retryableInt, fe.Stage, nowStr, nowStr, nowStr)
			if iErr != nil {
				return iErr
			}
			if affected, aErr := res.RowsAffected(); aErr == nil && affected > 0 {
				fid, _ := res.LastInsertId()
				rec = &db.Fulfillment{
					ID:            fid,
					OrderID:       order.ID,
					OrderNo:       canonicalOrderNo,
					SKUKey:        skuKey,
					Status:        "failed",
					Error:         errMsg,
					ErrorCategory: fe.Category,
					ErrorCode:     fe.Code,
					Retryable:     fe.Retryable,
					FailedStage:   fe.Stage,
					RetryCount:    1,
					LastErrorAt:   &nowUTC,
					CreatedAt:     nowUTC,
					UpdatedAt:     nowUTC,
				}
				return nil
			}
			if existing, _, lErr := s.loadFulfillmentForOrder(cpCtx, s.Store.DB, order.ID, canonicalOrderNo); lErr == nil && existing != nil {
				rec = existing
				if rec.Status == "delivered" {
					return nil
				}
			}
		}
		if rec != nil && rec.Status != "delivered" {
			rec.OrderNo = canonicalOrderNo
			rec.SKUKey = skuKey
			rec.Status = "failed"
			rec.Error = errMsg
			rec.ErrorCategory = fe.Category
			rec.ErrorCode = fe.Code
			rec.Retryable = fe.Retryable
			rec.FailedStage = fe.Stage
			rec.RetryCount++
			rec.LastErrorAt = &nowUTC
			rec.UpdatedAt = nowUTC
			_, uErr := s.Store.DB.ExecContext(cpCtx, `
				UPDATE fulfillments
				SET order_no = ?, sku_key = ?, status = 'failed', error = ?,
				    error_category = ?, error_code = ?, retryable = ?, failed_stage = ?,
				    retry_count = COALESCE(retry_count, 0) + 1, last_error_at = ?, updated_at = ?
				WHERE id = ? AND status != 'delivered'
			`, canonicalOrderNo, skuKey, errMsg, fe.Category, fe.Code, retryableInt, fe.Stage, nowStr, nowStr, rec.ID)
			return uErr
		}
		return nil
	}); cErr != nil {
		slog.Error("upsertPreValidationFailure checkpoint failed", "order_id", order.ID, "error", cErr)
	}

	if rec != nil && rec.Status == "delivered" {
		s.putCachedDelivered(rec)
		return rec, nil
	}

	if forceNotify || strings.TrimSpace(prevErr) != strings.TrimSpace(errMsg) {
		retryCnt := 1
		if rec != nil && rec.RetryCount > 0 {
			retryCnt = rec.RetryCount
		}
		s.appendOrderLogSafe(ctx, db.OrderOperationLog{
			OrderID:       order.ID,
			OrderNo:       canonicalOrderNo,
			SKUKey:        skuKey,
			EventType:     db.OrderEventFulfillFailed,
			Stage:         fe.Stage,
			Actor:         actor,
			Status:        "error",
			ErrorCategory: fe.Category,
			ErrorCode:     fe.Code,
			DurationMs:    dur.Milliseconds(),
			Summary:       errMsg,
			MetadataJSON:  fmt.Sprintf(`{"retryable":%v,"retry_count":%d,"sku_spec":%q}`, fe.Retryable, retryCnt, skuSpec),
		})
		s.dispatchNotify("fulfillment_failed", "自动发货失败告警", fmt.Sprintf("订单 `%s` 履约拦截（%s）：%s", canonicalOrderNo, fe.Category, errMsg))
	}
	return rec, fe
}

func (s *Service) parkDeliveryPending(ctx context.Context, rec *db.Fulfillment, stage string, cause error, errMsg string) (*db.Fulfillment, error) {
	if runes := []rune(errMsg); len(runes) > 2000 {
		errMsg = string(runes[:2000])
	}
	fe := classifyFulfillmentErrorWithMsg(stage, cause, errMsg)
	fe.Retryable = true

	if cErr := execCriticalCheckpoint(ctx, "park_delivery_pending", func(cpCtx context.Context) error {
		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		rec.Status = "delivery_pending"
		rec.Error = errMsg
		rec.ErrorCategory = fe.Category
		rec.ErrorCode = fe.Code
		rec.Retryable = true
		rec.FailedStage = fe.Stage
		rec.RetryCount++
		rec.LastErrorAt = &nowUTC
		rec.UpdatedAt = nowUTC

		_, uErr := s.Store.DB.ExecContext(cpCtx, `
			UPDATE fulfillments
			SET status = 'delivery_pending', ship_confirmed = ?, msg_sent = ?, error = ?,
			    error_category = ?, error_code = ?, retryable = 1, failed_stage = ?,
			    retry_count = COALESCE(retry_count, 0) + 1, last_error_at = ?, updated_at = ?
			WHERE id = ?
		`, rec.ShipConfirmed, rec.MsgSent, errMsg, fe.Category, fe.Code, fe.Stage, nowStr, nowStr, rec.ID)
		if uErr != nil {
			return uErr
		}
		// Refresh lock lease while actively parked in delivery_pending before IM message is sent.
		if !rec.MsgSent && strings.TrimSpace(rec.OrderNo) != "" {
			expStr := db.FormatUTCTime(nowUTC.Add(DefaultStockLockLeaseTTL))
			if _, lErr := s.Store.DB.ExecContext(cpCtx, `
				UPDATE inventory_items
				SET lock_expires_at = ?
				WHERE status = 'locked' AND (locked_order_id = ? OR locked_order_no = ?)
			`, expStr, rec.OrderID, rec.OrderNo); lErr != nil {
				return lErr
			}
		}
		return nil
	}); cErr != nil {
		slog.Error("parkDeliveryPending checkpoint failed", "fulfillment_id", rec.ID, "error", cErr)
	}
	return rec, fe
}

func (s *Service) failFulfillmentWithActor(ctx context.Context, rec *db.Fulfillment, prevErr string, forceNotify bool, actor string, durationMs int64, stage string, cause error, errMsg string) (*db.Fulfillment, error) {
	if runes := []rune(errMsg); len(runes) > 2000 {
		errMsg = string(runes[:2000])
	}
	cleanActor := strings.TrimSpace(actor)
	if cleanActor == "" {
		cleanActor = "scheduler"
	}

	var pfe *partialSupplierFailureError
	isPartial := errors.As(cause, &pfe) && pfe != nil

	var (
		fe          *FulfillmentError
		origErrCode string
	)
	if isPartial {
		origFE := classifyFulfillmentErrorWithMsg(stage, pfe.Cause, errMsg)
		origErrCode = origFE.Code
		fe = &FulfillmentError{
			Category:  origFE.Category,
			Code:      "PARTIAL_DELIVERY_FAILED",
			Stage:     firstStage(stage, "supplier"),
			Retryable: false,
			Message:   errMsg,
			Err:       cause,
		}
	} else {
		fe = classifyFulfillmentErrorWithMsg(stage, cause, errMsg)
	}

	retryableInt := 0
	if fe.Retryable {
		retryableInt = 1
	}

	if cErr := execCriticalCheckpoint(ctx, "fail_fulfillment", func(cpCtx context.Context) error {
		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		rec.Status = "failed"
		rec.Error = errMsg
		rec.ErrorCategory = fe.Category
		rec.ErrorCode = fe.Code
		rec.Retryable = fe.Retryable
		rec.FailedStage = fe.Stage
		rec.RetryCount++
		rec.LastErrorAt = &nowUTC
		rec.UpdatedAt = nowUTC

		_, uErr := s.Store.DB.ExecContext(cpCtx, `
			UPDATE fulfillments
			SET status = 'failed',
			    supplier_id = ?, external_order_id = ?, delivered_content = ?, upstream_status = ?, cost_cny = ?,
			    ship_confirmed = ?, msg_sent = ?, error = ?,
			    error_category = ?, error_code = ?, retryable = ?, failed_stage = ?,
			    retry_count = COALESCE(retry_count, 0) + 1, last_error_at = ?, updated_at = ?
			WHERE id = ?
		`, rec.SupplierID, rec.ExternalOrderID, rec.DeliveredContent, rec.UpstreamStatus, rec.CostCNY,
			rec.ShipConfirmed, rec.MsgSent, errMsg, fe.Category, fe.Code, retryableInt, fe.Stage, nowStr, nowStr, rec.ID)
		return uErr
	}); cErr != nil {
		slog.Error("failFulfillment checkpoint failed", "fulfillment_id", rec.ID, "error", cErr)
	}

	if strings.TrimSpace(rec.OrderNo) != "" || rec.OrderID > 0 {
		summary := errMsg
		metaJSON := fmt.Sprintf(`{"retryable":%v,"retry_count":%d}`, fe.Retryable, rec.RetryCount)
		if isPartial {
			summary = fmt.Sprintf("多件订单部分履约失败（已发 %d/%d 件，剩余 %d 件需人工补发）：%s", pfe.DeliveredCount, pfe.TotalQty, pfe.TotalQty-pfe.DeliveredCount, errMsg)
			metaJSON = fmt.Sprintf(`{"retryable":false,"retry_count":%d,"underlying_error_code":%q,"delivered_count":%d,"total_qty":%d}`,
				rec.RetryCount, origErrCode, pfe.DeliveredCount, pfe.TotalQty)
		}
		s.appendOrderLogSafe(ctx, db.OrderOperationLog{
			OrderID:       rec.OrderID,
			OrderNo:       rec.OrderNo,
			SKUKey:        rec.SKUKey,
			EventType:     db.OrderEventFulfillFailed,
			Stage:         fe.Stage,
			Actor:         cleanActor,
			Status:        "error",
			ErrorCategory: fe.Category,
			ErrorCode:     fe.Code,
			DurationMs:    durationMs,
			Summary:       summary,
			MetadataJSON:  metaJSON,
		})
	}

	if forceNotify || strings.TrimSpace(prevErr) != strings.TrimSpace(errMsg) {
		ordLabel := fmt.Sprintf("ID `%d`", rec.OrderID)
		if strings.TrimSpace(rec.OrderNo) != "" {
			ordLabel = fmt.Sprintf("`%s`", rec.OrderNo)
		}
		if isPartial {
			s.dispatchNotify(
				"fulfillment_failed",
				"⚠️ 多件订单部分发货失败（需人工补发）",
				fmt.Sprintf("订单 %s 共 %d 件，已先为买家发出 %d/%d 件，剩余 %d 件采购失败，请人工补发剩余件数：%s",
					ordLabel, pfe.TotalQty, pfe.DeliveredCount, pfe.TotalQty, pfe.TotalQty-pfe.DeliveredCount, errMsg),
			)
			if origErrCode == "INSUFFICIENT_BALANCE" {
				s.dispatchNotify(
					"supplier_low_balance",
					"⚠️ 供货商余额不足（订单已前置拦截）",
					fmt.Sprintf("订单 %s 在采购剩余件数前被余额前置拦截，请尽快充值供货商账户：%s", ordLabel, errMsg),
				)
			}
		} else {
			s.dispatchNotify("fulfillment_failed", "自动发货失败告警", fmt.Sprintf("订单 %s 履约失败（%s）：%s", ordLabel, fe.Category, errMsg))
			if fe.Code == "INSUFFICIENT_BALANCE" {
				s.dispatchNotify(
					"supplier_low_balance",
					"⚠️ 供货商余额不足（订单已前置拦截）",
					fmt.Sprintf("订单 %s 在下单前已被余额前置拦截，请尽快充值供货商账户：%s", ordLabel, errMsg),
				)
			}
		}
	}
	return rec, fe
}

func (s *Service) handlePartialSupplierFailure(
	ctx context.Context,
	rec *db.Fulfillment,
	prevErr string,
	opts FulfillOptions,
	effActor string,
	supDurMs int64,
	canonicalOrderNo, effSKUKey, prevSubJSON string,
	sup *db.Supplier,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	skuSpec string,
	qty int,
	isXianyu bool,
	resolveConvIfNeeded func(),
	pfe *partialSupplierFailureError,
) (*db.Fulfillment, error) {
	slots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, effSKUKey)
	if err != nil {
		slog.Warn("load slots in partial failure handler failed", "order_no", canonicalOrderNo, "error", err)
	}
	latestSubJSON := prevSubJSON
	if latestRec, subStr, lErr := s.loadFulfillmentForOrder(ctx, s.Store.DB, order.ID, canonicalOrderNo, effSKUKey); lErr == nil && latestRec != nil {
		if strings.TrimSpace(subStr) != "" {
			latestSubJSON = subStr
		}
		if strings.TrimSpace(latestRec.ExternalOrderID) != "" {
			rec.ExternalOrderID = latestRec.ExternalOrderID
		}
		if latestRec.CostCNY != nil {
			rec.CostCNY = latestRec.CostCNY
		}
	}
	byIdx := mergeSlotsIntoSubDeliveryMap(slots, parseSubDeliveryMap(latestSubJSON))

	var (
		allDelivered    []string
		unsentDelivered []string
		unsentIndices   []int
	)
	for i := 1; i <= qty; i++ {
		it, ok := byIdx[i]
		if !ok || it.Status != "delivered" || strings.TrimSpace(it.Content) == "" {
			continue
		}
		allDelivered = append(allDelivered, it.Content)
		if !it.SentToBuyer {
			unsentDelivered = append(unsentDelivered, it.Content)
			unsentIndices = append(unsentIndices, i)
		}
	}

	if len(allDelivered) > 0 && product != nil {
		rec.DeliveredContent = RenderMultiDeliveryTemplate(product.DeliveryTemplate, allDelivered, order, product, skuSpec)
	}
	rec.UpstreamStatus = "partial"
	rec.ShipConfirmed = false

	if len(unsentDelivered) > 0 && isXianyu && !opts.SkipPlatformDelivery && s.SendMessage != nil {
		if resolveConvIfNeeded != nil {
			resolveConvIfNeeded()
		}
		partialExtID := fmt.Sprintf("fulfill-%d-partial-%d", order.ID, len(allDelivered))
		var alreadyPartialSent int
		_ = s.Store.DB.QueryRowContext(ctx, `
			SELECT 1 FROM messages WHERE account_id = ? AND external_id = ? LIMIT 1
		`, account.ID, partialExtID).Scan(&alreadyPartialSent)

		if alreadyPartialSent != 1 {
			partialBody := RenderMultiDeliveryTemplate(product.DeliveryTemplate, unsentDelivered, order, product, skuSpec)
			notice := fmt.Sprintf("\n\n⚠️ 本单共 %d 件，已先为您发出 %d 件，剩余 %d 件因货源异常正在人工加急补发中，请稍候~",
				qty, len(unsentDelivered), qty-len(allDelivered))
			outboundText := ApplyJitter(partialBody+notice, order.OrderNo, time.Now().UTC(), s.isJitterEnabled(ctx))

			imStart := time.Now()
			sendErr := s.SendMessage(ctx, account.ID, order.ConversationID, order.BuyerID, outboundText)
			if sendErr != nil && isTransientDeliveryNetworkError(sendErr) && ctx.Err() == nil {
				if s.waitRetryBackoff(ctx) {
					if resolveConvIfNeeded != nil {
						resolveConvIfNeeded()
					}
					sendErr = s.SendMessage(ctx, account.ID, order.ConversationID, order.BuyerID, outboundText)
				}
			}
			imDurMs := time.Since(imStart).Milliseconds()
			if sendErr == nil {
				if cpErr := execCriticalCheckpoint(ctx, "persist_partial_msg_sent", func(cpCtx context.Context) error {
					sentUTC := db.NowUTC()
					sentAt := db.FormatUTCTime(sentUTC)
					rec.MsgSent = true
					rec.UpdatedAt = sentUTC
					if _, uErr := s.Store.DB.ExecContext(cpCtx, `
						UPDATE fulfillments SET msg_sent = 1, updated_at = ? WHERE id = ?
					`, sentAt, rec.ID); uErr != nil {
						return fmt.Errorf("update fulfillments msg_sent=1 on partial: %w", uErr)
					}
					msgRes, mErr := s.Store.DB.ExecContext(cpCtx, `
						INSERT OR IGNORE INTO messages
						(account_id, external_id, conversation_id, sender_id, sender_nick, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, platform_version)
						VALUES (?, ?, ?, ?, ?, ?, ?, 'out', ?, 1, ?, 'text', 'auto', '{}', 0)
					`, account.ID, partialExtID, order.ConversationID, account.AccountID, account.Nickname, order.BuyerNick, order.ItemID, outboundText, sentAt)
					if mErr != nil {
						return fmt.Errorf("insert outbound partial message: %w", mErr)
					}
					msgInc := 0
					if msgRes != nil {
						if n, aErr := msgRes.RowsAffected(); aErr == nil && n > 0 {
							msgInc = 1
						}
					}
					if strings.TrimSpace(order.ConversationID) != "" {
						if _, cErr := s.Store.DB.ExecContext(cpCtx, `
							INSERT INTO chat_conversations
							(account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar, item_id, item_title, item_image,
							 last_message, last_message_at, last_message_direction, order_no, unread_count, message_count, platform_version, sort_index, history_complete, created_at, updated_at)
							VALUES (?, ?, 'seller', ?, ?, '', ?, ?, '', ?, ?, 'out', ?, 0, 1, 0, 0, 0, ?, ?)
							ON CONFLICT(account_id, conversation_id) DO UPDATE SET
								last_message = excluded.last_message,
								last_message_at = excluded.last_message_at,
								last_message_direction = 'out',
								unread_count = 0,
								message_count = chat_conversations.message_count + ?,
								updated_at = excluded.updated_at
						`, account.ID, order.ConversationID, order.BuyerID, order.BuyerNick, order.ItemID, order.ItemTitle,
							outboundText, sentAt, order.OrderNo, sentAt, sentAt, msgInc); cErr != nil {
							return fmt.Errorf("upsert chat_conversations after partial send: %w", cErr)
						}
					}
					return nil
				}); cpErr != nil {
					slog.Warn("persist partial msg_sent failed", "order_id", order.ID, "error", cpErr)
				} else {
					for _, idx := range unsentIndices {
						it := byIdx[idx]
						it.SentToBuyer = true
						byIdx[idx] = it
					}
					if pErr := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, effSKUKey, qty, byIdx); pErr != nil {
						slog.Warn("persist sent_to_buyer state failed", "order_id", order.ID, "error", pErr)
					}
					s.appendOrderLogSafe(ctx, db.OrderOperationLog{
						OrderID:      order.ID,
						OrderNo:      canonicalOrderNo,
						SKUKey:       effSKUKey,
						EventType:    db.OrderEventIMMsgSent,
						Stage:        "im",
						Actor:        effActor,
						Status:       "ok",
						DurationMs:   imDurMs,
						Summary:      fmt.Sprintf("多件订单部分采购成功，已先行向买家发出 %d/%d 件", len(unsentDelivered), qty),
						MetadataJSON: fmt.Sprintf(`{"partial":true,"sent_count":%d,"total_qty":%d,"external_id":%q}`, len(unsentDelivered), qty, partialExtID),
					})
				}
			} else {
				slog.Warn("partial delivery IM send failed", "order_id", order.ID, "error", sendErr)
			}
		} else {
			rec.MsgSent = true
			for _, idx := range unsentIndices {
				it := byIdx[idx]
				it.SentToBuyer = true
				byIdx[idx] = it
			}
			_ = s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, effSKUKey, qty, byIdx)
		}
	}

	var secrets []string
	if sup != nil && sup.APIKey != "" {
		secrets = append(secrets, sup.APIKey)
	}
	return s.failFulfillmentWithActor(ctx, rec, prevErr, opts.ForceRetry, effActor, supDurMs, "supplier", pfe, security.Redact(pfe.Error(), secrets...))
}

func (s *Service) notifyStockChange(ctx context.Context, productID int64) {
	if s == nil || productID <= 0 {
		return
	}
	NotifyStockChange(ctx, s.Store, s.Notifier, productID)
	if s.StockChangeHook != nil {
		s.StockChangeHook(ctx, s.Store, s.Notifier, productID)
	}
}

func (s *Service) resolveOrderProductWithSpec(ctx context.Context, order *db.Order, skuSpec string, dryRun bool) {
	if order == nil || s.Store == nil {
		return
	}
	if order.ProductID == nil {
		if specPID := MatchSpecMapping(ctx, s.Store, order.AccountID, order.ItemID, skuSpec, order.ItemTitle); specPID != nil && *specPID > 0 {
			order.ProductID = specPID
			if !dryRun {
				if _, uErr := s.Store.DB.ExecContext(ctx, `
					UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?
				`, *specPID, db.FormatUTCTime(db.NowUTC()), order.ID); uErr != nil {
					slog.Warn("persist spec-matched product_id failed", "order_id", order.ID, "error", uErr)
				}
			}
			return
		}
		if s.ResolveProduct != nil {
			if resolvedPID, rErr := s.ResolveProduct(ctx, order); rErr == nil && resolvedPID != nil && *resolvedPID > 0 {
				order.ProductID = resolvedPID
				if !dryRun {
					if _, uErr := s.Store.DB.ExecContext(ctx, `
						UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?
					`, *resolvedPID, db.FormatUTCTime(db.NowUTC()), order.ID); uErr != nil {
						slog.Warn("persist resolved product_id failed", "order_id", order.ID, "error", uErr)
					}
				}
			}
		}
		return
	}

	if strings.TrimSpace(skuSpec) != "" && strings.TrimSpace(order.ItemID) != "" {
		if specPID := MatchSpecMappingStrictSpec(ctx, s.Store, order.AccountID, order.ItemID, skuSpec); specPID != nil && *specPID > 0 && *specPID != *order.ProductID {
			var defaultPID sql.NullInt64
			if qErr := s.Store.Reader().QueryRowContext(ctx, `
				SELECT product_id FROM platform_items
				WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
				LIMIT 1
			`, order.AccountID, order.ItemID).Scan(&defaultPID); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				slog.Debug("query platform_items product_id error", "error", qErr)
			}
			if !defaultPID.Valid {
				if qErr := s.Store.Reader().QueryRowContext(ctx, `
					SELECT product_id FROM listings
					WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
					ORDER BY id DESC LIMIT 1
				`, order.AccountID, order.ItemID).Scan(&defaultPID); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
					slog.Debug("query listings product_id error", "error", qErr)
				}
			}
			if defaultPID.Valid && defaultPID.Int64 == *order.ProductID {
				order.ProductID = specPID
				if !dryRun {
					if _, uErr := s.Store.DB.ExecContext(ctx, `
						UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?
					`, *specPID, db.FormatUTCTime(db.NowUTC()), order.ID); uErr != nil {
						slog.Warn("persist spec-overridden product_id failed", "order_id", order.ID, "error", uErr)
					}
				}
			}
		}
	}
}

type subDeliveryEntry struct {
	Index           int      `json:"index"`
	Status          string   `json:"status"` // "delivered" | "pending"
	Content         string   `json:"content,omitempty"`
	UpstreamOrderID string   `json:"upstream_order_id,omitempty"`
	CostCNY         *float64 `json:"cost_cny,omitempty"`
	UpstreamStatus  string   `json:"upstream_status,omitempty"`
	SentToBuyer     bool     `json:"sent_to_buyer,omitempty"`
}

type subDeliveryState struct {
	TotalQty int                `json:"total_qty"`
	Items    []subDeliveryEntry `json:"items"`
}

func parseSubDeliveryMap(raw string) map[int]subDeliveryEntry {
	out := make(map[int]subDeliveryEntry)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	var st subDeliveryState
	if err := json.Unmarshal([]byte(trimmed), &st); err != nil {
		return out
	}
	for _, it := range st.Items {
		if it.Index > 0 {
			out[it.Index] = it
		}
	}
	return out
}

func mergeSlotsIntoSubDeliveryMap(slots map[int]db.FulfillmentSlot, byIdx map[int]subDeliveryEntry) map[int]subDeliveryEntry {
	if byIdx == nil {
		byIdx = make(map[int]subDeliveryEntry)
	}
	for idx, sl := range slots {
		if idx <= 0 || sl.State == "rolled_back" {
			continue
		}
		existing, hasExisting := byIdx[idx]
		st := "pending"
		if sl.State == "delivered" && strings.TrimSpace(sl.ContentCipherOrText) != "" {
			st = "delivered"
		} else if hasExisting && existing.Status == "delivered" && strings.TrimSpace(existing.Content) != "" {
			st = "delivered"
		}
		content := strings.TrimSpace(sl.ContentCipherOrText)
		if content == "" && hasExisting {
			content = existing.Content
		}
		upID := strings.TrimSpace(sl.UpstreamOrderID)
		if upID == "" && hasExisting {
			upID = existing.UpstreamOrderID
		}
		cost := sl.CostCNY
		if cost == nil && hasExisting {
			cost = existing.CostCNY
		}
		upStatus := ""
		if hasExisting {
			upStatus = existing.UpstreamStatus
		}
		if st == "delivered" && (upStatus == "" || upStatus == "ambiguous") {
			upStatus = "delivered"
		} else if st != "delivered" && sl.State == "ambiguous" && upStatus == "" {
			upStatus = "ambiguous"
		}
		sentToBuyer := hasExisting && existing.SentToBuyer
		byIdx[idx] = subDeliveryEntry{
			Index:           idx,
			Status:          st,
			Content:         content,
			UpstreamOrderID: upID,
			CostCNY:         cost,
			UpstreamStatus:  upStatus,
			SentToBuyer:     sentToBuyer,
		}
	}
	return byIdx
}

func (s *Service) persistSubDeliveryState(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey string,
	totalQty int,
	byIdx map[int]subDeliveryEntry,
) error {
	items := make([]subDeliveryEntry, 0, len(byIdx))
	var (
		extIDs   []string
		totalCNY float64
		hasCost  bool
	)
	for i := 1; i <= totalQty; i++ {
		it, ok := byIdx[i]
		if !ok {
			continue
		}
		items = append(items, it)
		if oid := strings.TrimSpace(it.UpstreamOrderID); oid != "" {
			extIDs = append(extIDs, oid)
		}
		if it.Status == "delivered" && it.CostCNY != nil {
			totalCNY += *it.CostCNY
			hasCost = true
		}

		slotState := "claimed"
		if it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			slotState = "delivered"
		}
		if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
			FulfillmentID:       rec.ID,
			OrderNo:             canonicalOrderNo,
			SKUKey:              skuKey,
			SlotIndex:           i,
			State:               slotState,
			UpstreamOrderID:     it.UpstreamOrderID,
			ContentCipherOrText: it.Content,
			CostCNY:             it.CostCNY,
		}); err != nil {
			return fmt.Errorf("persist fulfillment_slot #%d: %w", i, err)
		}
	}

	rawBytes, mErr := json.Marshal(subDeliveryState{
		TotalQty: totalQty,
		Items:    items,
	})
	if mErr != nil {
		return fmt.Errorf("marshal sub_deliveries_json: %w", mErr)
	}
	rec.ExternalOrderID = strings.Join(extIDs, ",")
	if hasCost {
		v := suppliers.Round2(totalCNY)
		rec.CostCNY = &v
	}
	return execCriticalCheckpoint(ctx, "persist_sub_delivery_state", func(cpCtx context.Context) error {
		_, err := s.Store.DB.ExecContext(cpCtx, `
			UPDATE fulfillments
			SET sub_deliveries_json = ?, external_order_id = ?, supplier_id = ?, cost_cny = ?, updated_at = ?
			WHERE id = ?
		`, string(rawBytes), rec.ExternalOrderID, rec.SupplierID, rec.CostCNY, db.FormatUTCTime(db.NowUTC()), rec.ID)
		return err
	})
}

// recoverCompletedSlotsOrSubs reconstructs delivered items from relational `fulfillment_slots`
// (or legacy `sub_deliveries_json`) without touching upstream suppliers or webhooks.
func (s *Service) recoverCompletedSlotsOrSubs(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey, subDeliveriesJSON string,
	qty int,
) ([]string, bool, error) {
	allItems, _, ok, err := s.recoverCompletedSlotsOrSubsWithUnsent(ctx, rec, canonicalOrderNo, skuKey, subDeliveriesJSON, qty)
	return allItems, ok, err
}

func (s *Service) recoverCompletedSlotsOrSubsWithUnsent(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey, subDeliveriesJSON string,
	qty int,
) ([]string, []string, bool, error) {
	slots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
	if err != nil {
		return nil, nil, false, err
	}
	byIdx := mergeSlotsIntoSubDeliveryMap(slots, parseSubDeliveryMap(subDeliveriesJSON))
	if len(byIdx) == 0 {
		return nil, nil, false, nil
	}

	var (
		contents       = make([]string, 0, qty)
		unsentContents = make([]string, 0, qty)
		extIDs         []string
		totalCNY       float64
		hasCost        bool
		allOK          = true
	)
	for i := 1; i <= qty; i++ {
		it, ok := byIdx[i]
		if !ok || it.Status != "delivered" || strings.TrimSpace(it.Content) == "" {
			allOK = false
			break
		}
		contents = append(contents, it.Content)
		if !it.SentToBuyer {
			unsentContents = append(unsentContents, it.Content)
		}
		if oid := strings.TrimSpace(it.UpstreamOrderID); oid != "" {
			extIDs = append(extIDs, oid)
		}
		if it.CostCNY != nil {
			totalCNY += *it.CostCNY
			hasCost = true
		}
	}
	if allOK && len(contents) == qty {
		if len(extIDs) > 0 {
			rec.ExternalOrderID = strings.Join(extIDs, ",")
		}
		if hasCost {
			v := suppliers.Round2(totalCNY)
			rec.CostCNY = &v
		}
		if rec.UpstreamStatus == "" {
			rec.UpstreamStatus = "delivered"
		}
		return contents, unsentContents, true, nil
	}

	// Native batch single-entry checkpoint (`TotalQty == 1` in legacy sub_deliveries_json)
	if len(byIdx) == 1 && strings.TrimSpace(subDeliveriesJSON) != "" {
		if it, ok := byIdx[1]; ok && it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			var st subDeliveryState
			if json.Unmarshal([]byte(strings.TrimSpace(subDeliveriesJSON)), &st) == nil && st.TotalQty == 1 {
				if oid := strings.TrimSpace(it.UpstreamOrderID); oid != "" {
					rec.ExternalOrderID = oid
				}
				if it.CostCNY != nil {
					v := suppliers.Round2(*it.CostCNY)
					rec.CostCNY = &v
				}
				if it.UpstreamStatus != "" {
					rec.UpstreamStatus = it.UpstreamStatus
				} else if rec.UpstreamStatus == "" {
					rec.UpstreamStatus = "delivered"
				}
				split := splitBatchContent(it.Content, qty)
				unsent := split
				if it.SentToBuyer {
					unsent = nil
				}
				return split, unsent, true, nil
			}
		}
	}
	return nil, nil, false, nil
}

func (s *Service) markAllSlotsSentToBuyer(ctx context.Context, rec *db.Fulfillment, canonicalOrderNo, skuKey string, qty int) error {
	if s == nil || s.Store == nil || s.Store.DB == nil || rec == nil {
		return nil
	}
	slots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
	if err != nil {
		return err
	}
	var rawSub string
	_ = s.Store.DB.QueryRowContext(ctx, `SELECT COALESCE(sub_deliveries_json, '') FROM fulfillments WHERE id = ?`, rec.ID).Scan(&rawSub)
	byIdx := mergeSlotsIntoSubDeliveryMap(slots, parseSubDeliveryMap(rawSub))
	if len(byIdx) == 0 {
		return nil
	}
	changed := false
	for i := 1; i <= qty; i++ {
		if it, ok := byIdx[i]; ok && it.Status == "delivered" && !it.SentToBuyer {
			it.SentToBuyer = true
			byIdx[i] = it
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx)
}

func splitBatchContent(content string, qty int) []string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil
	}
	if qty <= 1 {
		return []string{trimmed}
	}
	lines := strings.Split(trimmed, "\n")
	nonEmpty := make([]string, 0, len(lines))
	for _, ln := range lines {
		if s := strings.TrimSpace(ln); s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	if len(nonEmpty) == qty {
		return nonEmpty
	}
	return []string{trimmed}
}

func (s *Service) persistNativeBatchSlots(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey string,
	items []string,
	upstreamOrderID string,
	totalCostCNY *float64,
	upstreamStatus string,
) error {
	n := len(items)
	if n == 0 {
		return nil
	}
	var unitCost *float64
	if totalCostCNY != nil {
		u := suppliers.Round2(*totalCostCNY / float64(n))
		unitCost = &u
	}
	byIdx := make(map[int]subDeliveryEntry, n)
	for idx, item := range items {
		costForSlot := unitCost
		if idx == n-1 && totalCostCNY != nil && n > 1 && unitCost != nil {
			rem := suppliers.Round2(*totalCostCNY - (*unitCost * float64(n-1)))
			costForSlot = &rem
		}
		byIdx[idx+1] = subDeliveryEntry{
			Index:           idx + 1,
			Status:          "delivered",
			Content:         item,
			UpstreamOrderID: upstreamOrderID,
			CostCNY:         costForSlot,
			UpstreamStatus:  upstreamStatus,
		}
	}
	if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, n, byIdx); err != nil {
		return err
	}
	rec.ExternalOrderID = upstreamOrderID
	rec.CostCNY = totalCostCNY
	return nil
}

func (s *Service) finishPartialOrError(
	byIdx map[int]subDeliveryEntry,
	qty int,
	err error,
) ([]string, []string, error) {
	if err == nil {
		return nil, nil, nil
	}
	deliveredCount := 0
	for i := 1; i <= qty; i++ {
		if it, ok := byIdx[i]; ok && it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			deliveredCount++
		}
	}
	if qty > 1 && deliveredCount >= 1 && deliveredCount < qty && !ClassifyFulfillmentError("supplier", err).Retryable {
		return nil, nil, &partialSupplierFailureError{
			Cause:          err,
			DeliveredCount: deliveredCount,
			TotalQty:       qty,
		}
	}
	return nil, nil, err
}

func (s *Service) fulfillSupplierItems(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey, subDeliveriesJSON string,
	sup *db.Supplier,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	supplierOpts []suppliers.BuildOption,
) ([]string, []string, error) {
	rec.SupplierID = &sup.ID

	// Single-item OR native batch-quantity supplier mode:
	if qty == 1 || suppliers.SupportsNativeBatchQuantity(sup, product) {
		existingSlots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
		if err != nil {
			return nil, nil, err
		}
		slot1 := existingSlots[1]
		priorAmbiguous := slot1.State == "ambiguous" ||
			strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "ambiguous") ||
			strings.EqualFold(strings.TrimSpace(rec.ErrorCode), "SUPPLIER_AMBIGUOUS")
		existingUpstreamID := strings.TrimSpace(rec.ExternalOrderID)
		if existingUpstreamID == "" && strings.TrimSpace(slot1.UpstreamOrderID) != "" {
			existingUpstreamID = strings.TrimSpace(slot1.UpstreamOrderID)
			rec.ExternalOrderID = existingUpstreamID
		}

		for slotIdx := 1; slotIdx <= qty; slotIdx++ {
			if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID: rec.ID,
				OrderNo:       canonicalOrderNo,
				SKUKey:        skuKey,
				SlotIndex:     slotIdx,
				State:         "claimed",
			}); err != nil {
				return nil, nil, err
			}
		}

		del, err := suppliers.PurchaseForOrder(ctx, sup, product, suppliers.PurchaseOrderInput{
			OrderNo:                 canonicalOrderNo,
			BuyerID:                 order.BuyerID,
			ItemID:                  order.ItemID,
			AccountID:               account.AccountID,
			AmountCNY:               order.Amount,
			Quantity:                qty,
			IdempotencyKey:          suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, 1),
			ExistingUpstreamOrderID: existingUpstreamID,
			PriorAmbiguous:          priorAmbiguous,
		}, supplierOpts...)
		if err != nil {
			if se, ok := errors.AsType[*types.SupplierError](err); ok && se != nil {
				slotState := "claimed"
				if se.Ambiguous {
					slotState = "ambiguous"
					rec.UpstreamStatus = "ambiguous"
				} else if strings.TrimSpace(se.RawStatus) != "" {
					rec.UpstreamStatus = strings.TrimSpace(se.RawStatus)
				}
				if se.UpstreamOrderID != "" {
					rec.ExternalOrderID = se.UpstreamOrderID
				}
				if se.UpstreamOrderID != "" || se.Ambiguous {
					if cErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
						FulfillmentID:   rec.ID,
						OrderNo:         canonicalOrderNo,
						SKUKey:          skuKey,
						SlotIndex:       1,
						State:           slotState,
						UpstreamOrderID: se.UpstreamOrderID,
					}); cErr != nil {
						return nil, nil, errors.Join(err, cErr)
					}
					if cErr := execCriticalCheckpoint(ctx, "checkpoint_pending_supplier_order_id", func(cpCtx context.Context) error {
						_, uErr := s.Store.DB.ExecContext(cpCtx, `
							UPDATE fulfillments SET external_order_id = ?, supplier_id = ?, upstream_status = ?, updated_at = ? WHERE id = ?
						`, rec.ExternalOrderID, rec.SupplierID, rec.UpstreamStatus, db.FormatUTCTime(db.NowUTC()), rec.ID)
						return uErr
					}); cErr != nil {
						return nil, nil, errors.Join(err, cErr)
					}
				}
			}
			return nil, nil, err
		}
		rec.ExternalOrderID = del.UpstreamOrderID
		rec.CostCNY = del.CostCNY
		rec.UpstreamStatus = del.UpstreamStatus
		items := splitBatchContent(del.Content, qty)
		if err := s.persistNativeBatchSlots(ctx, rec, canonicalOrderNo, skuKey, items, del.UpstreamOrderID, del.CostCNY, del.UpstreamStatus); err != nil {
			return nil, nil, err
		}
		return items, items, nil
	}

	// Multi-quantity (qty > 1) sub-fulfillment mode with per-slot `fulfillment_slots` ledger
	// and deterministic upstream idempotency keys (`xy-{order_no}-{sku_key}-{slot}`).
	if !sup.Enabled {
		return nil, nil, &types.SupplierError{Code: "supplier_disabled", Message: "供货商已停用，已拦截下单"}
	}
	adapter, err := suppliers.BuildAdapter(sup, supplierOpts...)
	if err != nil {
		return nil, nil, err
	}

	slots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
	if err != nil {
		return nil, nil, err
	}
	slotAmbiguous := make(map[int]bool, len(slots))
	for idx, sl := range slots {
		if sl.State == "ambiguous" {
			slotAmbiguous[idx] = true
		}
	}
	byIdx := mergeSlotsIntoSubDeliveryMap(slots, parseSubDeliveryMap(subDeliveriesJSON))

	// Step A: Reconcile/lookup all already-created pending or ambiguous slots BEFORE Preflight
	// so an already-succeeded ambiguous purchase isn't blocked by depleted balance or last-item OOS.
	for i := 1; i <= qty; i++ {
		cur, exists := byIdx[i]
		if exists && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			continue
		}
		if exists && strings.TrimSpace(cur.UpstreamOrderID) != "" {
			if adapter.Capabilities().OrderLookup {
				looked, lErr := adapter.LookupOrder(ctx, cur.UpstreamOrderID)
				if lErr != nil {
					return s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件回查失败: %w", i, qty, lErr))
				}
				if looked.Status == "delivered" && strings.TrimSpace(looked.Content) != "" {
					oid := looked.UpstreamOrderID
					if oid == "" {
						oid = cur.UpstreamOrderID
					}
					cost := looked.CostCNY
					if cost == nil {
						cost = cur.CostCNY
					}
					rawSt := looked.RawStatus
					if rawSt == "" {
						rawSt = "delivered"
					}
					byIdx[i] = subDeliveryEntry{
						Index:           i,
						Status:          "delivered",
						Content:         looked.Content,
						UpstreamOrderID: oid,
						CostCNY:         cost,
						UpstreamStatus:  rawSt,
						SentToBuyer:     cur.SentToBuyer,
					}
					if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
						return nil, nil, err
					}
					continue
				}
				rawSt := looked.RawStatus
				if rawSt == "" {
					rawSt = cur.UpstreamStatus
				}
				if rawSt != "" {
					rec.UpstreamStatus = rawSt
				}
				return nil, nil, &types.SupplierError{
					Code:            "pending_delivery",
					UpstreamOrderID: cur.UpstreamOrderID,
					RawStatus:       rawSt,
					Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 尚未发货（状态 %s），稍后重试", i, qty, cur.UpstreamOrderID, rawSt),
				}
			}
			return nil, nil, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: cur.UpstreamOrderID,
				RawStatus:       cur.UpstreamStatus,
				Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 已创建但供货商未配置回查接口，稍后重试", i, qty, cur.UpstreamOrderID),
			}
		}

		isSlotAmbiguous := slotAmbiguous[i] ||
			cur.UpstreamStatus == "ambiguous" ||
			(len(slots) == 0 && i == 1 && (strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "ambiguous") || strings.EqualFold(strings.TrimSpace(rec.ErrorCode), "SUPPLIER_AMBIGUOUS")))
		if isSlotAmbiguous {
			idemKey := suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, i)
			del, recErr := suppliers.ReconcileBeforePurchaseRetry(ctx, adapter, product, idemKey, "")
			if recErr != nil {
				if se, ok := errors.AsType[*types.SupplierError](recErr); ok && se != nil {
					if se.UpstreamOrderID != "" {
						byIdx[i] = subDeliveryEntry{
							Index:           i,
							Status:          "pending",
							UpstreamOrderID: se.UpstreamOrderID,
							UpstreamStatus:  se.RawStatus,
							SentToBuyer:     cur.SentToBuyer,
						}
						if pErr := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr != nil {
							return nil, nil, errors.Join(recErr, pErr)
						}
						if se.RawStatus != "" {
							rec.UpstreamStatus = se.RawStatus
						}
					} else if se.Ambiguous {
						rec.UpstreamStatus = "ambiguous"
						_ = s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
							FulfillmentID: rec.ID,
							OrderNo:       canonicalOrderNo,
							SKUKey:        skuKey,
							SlotIndex:     i,
							State:         "ambiguous",
						})
					}
				}
				return s.finishPartialOrError(byIdx, qty, recErr)
			}
			if del != nil {
				rawSt := del.UpstreamStatus
				if rawSt == "" {
					rawSt = "delivered"
				}
				cost := del.CostCNY
				if cost == nil {
					cost = cur.CostCNY
				}
				byIdx[i] = subDeliveryEntry{
					Index:           i,
					Status:          "delivered",
					Content:         del.Content,
					UpstreamOrderID: del.UpstreamOrderID,
					CostCNY:         cost,
					UpstreamStatus:  rawSt,
					SentToBuyer:     cur.SentToBuyer,
				}
				if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
					return nil, nil, err
				}
				continue
			}
		}
	}

	// Step B: Preflight (with checkBalance=true) ONLY for remaining un-purchased slots.
	alreadyDone := 0
	alreadySpent := 0.0
	needNewPurchaseCount := 0
	for i := 1; i <= qty; i++ {
		if it, ok := byIdx[i]; ok && it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			alreadyDone++
			if it.CostCNY != nil {
				alreadySpent += *it.CostCNY
			}
		} else if !ok || strings.TrimSpace(it.UpstreamOrderID) == "" {
			needNewPurchaseCount++
		}
	}

	var unitPreflightCostCNY *float64
	if needNewPurchaseCount > 0 {
		pf := suppliers.Preflight(ctx, adapter, product, order.Amount-alreadySpent, needNewPurchaseCount, true)
		if !pf.OK {
			code := pf.BlockedReason
			if code == "" {
				code = "lookup_failed"
			}
			return s.finishPartialOrError(byIdx, qty, &types.SupplierError{Code: code, StatusCode: pf.StatusCode, Message: pf.Error})
		}
		if pf.CostCNY != nil {
			u := suppliers.Round2(*pf.CostCNY / float64(needNewPurchaseCount))
			unitPreflightCostCNY = &u
		}
	}

	// Step C: Purchase remaining un-delivered slots 1..qty.
	for i := 1; i <= qty; i++ {
		cur, exists := byIdx[i]
		if exists && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			continue
		}

		// Atomically claim slot i in `fulfillment_slots` before issuing external call.
		if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
			FulfillmentID:   rec.ID,
			OrderNo:         canonicalOrderNo,
			SKUKey:          skuKey,
			SlotIndex:       i,
			State:           "claimed",
			UpstreamOrderID: cur.UpstreamOrderID,
		}); err != nil {
			return nil, nil, err
		}

		res, pErr := adapter.Purchase(ctx, types.PurchaseRequest{
			SKU:            strings.TrimSpace(product.UpstreamSKU),
			Quantity:       1,
			IdempotencyKey: suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, i),
			OrderCtx: map[string]any{
				"order_no":   canonicalOrderNo,
				"sku_key":    skuKey,
				"sub_index":  i,
				"buyer_id":   order.BuyerID,
				"item_id":    order.ItemID,
				"account_id": account.AccountID,
				"amount_cny": suppliers.Round2(order.Amount / float64(qty)),
				"sku_code":   product.SKUCode,
			},
			Params: suppliers.ParseJSONMap(product.SupplierParamsJSON),
		})
		if pErr != nil {
			if se, ok := errors.AsType[*types.SupplierError](pErr); ok && se != nil {
				if se.UpstreamOrderID != "" {
					byIdx[i] = subDeliveryEntry{
						Index:           i,
						Status:          "pending",
						UpstreamOrderID: se.UpstreamOrderID,
						UpstreamStatus:  se.RawStatus,
						SentToBuyer:     cur.SentToBuyer,
					}
					if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
						return nil, nil, errors.Join(pErr, err)
					}
					if se.RawStatus != "" {
						rec.UpstreamStatus = se.RawStatus
					}
				} else if se.Ambiguous {
					rec.UpstreamStatus = "ambiguous"
					_ = s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
						FulfillmentID: rec.ID,
						OrderNo:       canonicalOrderNo,
						SKUKey:        skuKey,
						SlotIndex:     i,
						State:         "ambiguous",
					})
				}
			}
			return s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, pErr))
		}
		if res.Status != "delivered" || strings.TrimSpace(res.Content) == "" {
			byIdx[i] = subDeliveryEntry{
				Index:           i,
				Status:          "pending",
				UpstreamOrderID: res.UpstreamOrderID,
				UpstreamStatus:  res.RawStatus,
				SentToBuyer:     cur.SentToBuyer,
			}
			if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
				return nil, nil, err
			}
			if res.RawStatus != "" {
				rec.UpstreamStatus = res.RawStatus
			}
			return nil, nil, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: res.UpstreamOrderID,
				RawStatus:       res.RawStatus,
				Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 已创建但尚未发货（状态 %s）", i, qty, res.UpstreamOrderID, res.RawStatus),
			}
		}

		itemCost := res.CostCNY
		if itemCost == nil {
			itemCost = unitPreflightCostCNY
		}
		rawSt := res.RawStatus
		if rawSt == "" {
			rawSt = "delivered"
		}
		byIdx[i] = subDeliveryEntry{
			Index:           i,
			Status:          "delivered",
			Content:         res.Content,
			UpstreamOrderID: res.UpstreamOrderID,
			CostCNY:         itemCost,
			UpstreamStatus:  rawSt,
			SentToBuyer:     cur.SentToBuyer,
		}
		if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
			return nil, nil, err
		}
	}

	contents := make([]string, 0, qty)
	unsent := make([]string, 0, qty)
	for i := 1; i <= qty; i++ {
		contents = append(contents, byIdx[i].Content)
		if !byIdx[i].SentToBuyer {
			unsent = append(unsent, byIdx[i].Content)
		}
	}
	if len(unsent) == qty {
		// Standard non-partial completion: caller doesn't need partial-resume split
	}
	return contents, unsent, nil
}

func (s *Service) fulfillWebhookItems(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey, subDeliveriesJSON string,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	supplierOpts []suppliers.BuildOption,
) ([]string, []string, error) {
	if qty == 1 || suppliers.SupportsNativeBatchQuantity(nil, product) {
		for slotIdx := 1; slotIdx <= qty; slotIdx++ {
			if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID: rec.ID,
				OrderNo:       canonicalOrderNo,
				SKUKey:        skuKey,
				SlotIndex:     slotIdx,
				State:         "claimed",
			}); err != nil {
				return nil, nil, err
			}
		}

		res, err := suppliers.CallWebhookSupplier(ctx, product, suppliers.WebhookRequest{
			OrderNo:        canonicalOrderNo,
			AccountID:      account.AccountID,
			BuyerID:        order.BuyerID,
			ItemID:         order.ItemID,
			Quantity:       qty,
			IdempotencyKey: suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, 1),
			AmountCNY:      order.Amount,
		}, supplierOpts...)
		if err != nil {
			return nil, nil, err
		}
		rec.ExternalOrderID = res.ExternalOrderID
		if res.CostCNY != nil {
			rec.CostCNY = res.CostCNY
		}
		items := splitBatchContent(res.Content, qty)
		if err := s.persistNativeBatchSlots(ctx, rec, canonicalOrderNo, skuKey, items, res.ExternalOrderID, res.CostCNY, "delivered"); err != nil {
			return nil, nil, err
		}
		return items, items, nil
	}

	slots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
	if err != nil {
		return nil, nil, err
	}
	byIdx := mergeSlotsIntoSubDeliveryMap(slots, parseSubDeliveryMap(subDeliveriesJSON))
	for i := 1; i <= qty; i++ {
		cur, exists := byIdx[i]
		if exists && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			continue
		}
		if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
			FulfillmentID: rec.ID,
			OrderNo:       canonicalOrderNo,
			SKUKey:        skuKey,
			SlotIndex:     i,
			State:         "claimed",
		}); err != nil {
			return nil, nil, err
		}

		res, err := suppliers.CallWebhookSupplier(ctx, product, suppliers.WebhookRequest{
			OrderNo:        canonicalOrderNo,
			AccountID:      account.AccountID,
			BuyerID:        order.BuyerID,
			ItemID:         order.ItemID,
			Quantity:       1,
			SubIndex:       i,
			IdempotencyKey: suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, i),
			AmountCNY:      suppliers.Round2(order.Amount / float64(qty)),
		}, supplierOpts...)
		if err != nil {
			return s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件外部货源请求失败: %w", i, qty, err))
		}
		byIdx[i] = subDeliveryEntry{
			Index:           i,
			Status:          "delivered",
			Content:         res.Content,
			UpstreamOrderID: res.ExternalOrderID,
			CostCNY:         res.CostCNY,
			UpstreamStatus:  "delivered",
			SentToBuyer:     cur.SentToBuyer,
		}
		if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
			return nil, nil, err
		}
	}

	contents := make([]string, 0, qty)
	unsent := make([]string, 0, qty)
	for i := 1; i <= qty; i++ {
		contents = append(contents, byIdx[i].Content)
		if !byIdx[i].SentToBuyer {
			unsent = append(unsent, byIdx[i].Content)
		}
	}
	return contents, unsent, nil
}

func (s *Service) isJitterEnabled(ctx context.Context) bool {
	raw, found, err := s.Store.GetSetting(ctx, "message_jitter_enabled", "")
	if err != nil || !found {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// --------------------------------------------------------------------------- DB loaders

func (s *Service) loadOrderWithSpec(ctx context.Context, orderID int64) (*db.Order, string, error) {
	var (
		o       db.Order
		prodID  sql.NullInt64
		channel sql.NullString
		skuSpec sql.NullString
		paidAt  sql.NullString
	)
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick,
		       conversation_id, amount, quantity, status, source, channel, COALESCE(sku_spec, ''), is_history, paid_at
		FROM orders WHERE id = ?
	`, orderID).Scan(
		&o.ID, &o.AccountID, &o.OrderNo, &prodID, &o.ItemID, &o.ItemTitle, &o.BuyerID, &o.BuyerNick,
		&o.ConversationID, &o.Amount, &o.Quantity, &o.Status, &o.Source, &channel, &skuSpec, &o.IsHistory, &paidAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("订单不存在")
	}
	if err != nil {
		return nil, "", fmt.Errorf("load order: %w", err)
	}
	if prodID.Valid {
		v := prodID.Int64
		o.ProductID = &v
	}
	if channel.Valid {
		o.Channel = channel.String
	}
	if t, err := db.ParseNullUTCTime(paidAt); err == nil {
		o.PaidAt = t
	}
	specStr := strings.TrimSpace(skuSpec.String)
	o.SKUSpec = specStr
	return &o, specStr, nil
}

func (s *Service) loadFulfillmentFromWriter(ctx context.Context, orderID int64) (*db.Fulfillment, string, error) {
	return s.loadFulfillmentOn(ctx, s.Store.DB, orderID)
}

func (s *Service) loadFulfillmentForOrder(ctx context.Context, q *sql.DB, orderID int64, canonicalOrderNo string, skuKey ...string) (*db.Fulfillment, string, error) {
	rec, subJSON, err := s.loadFulfillmentOn(ctx, q, orderID)
	if err != nil || rec != nil {
		return rec, subJSON, err
	}
	if strings.TrimSpace(canonicalOrderNo) == "" {
		return nil, "", nil
	}
	targetSKU := ""
	if len(skuKey) > 0 {
		targetSKU = strings.TrimSpace(skuKey[0])
	}
	return s.loadFulfillmentByOrderNoOn(ctx, q, canonicalOrderNo, targetSKU)
}

// awaitPeerFulfillment briefly polls when another Service instance is actively finishing
// the same order so concurrent callers observe the settled terminal state ("delivered") cleanly.
func (s *Service) awaitPeerFulfillment(ctx context.Context, orderID int64, canonicalOrderNo, skuKey string, cur *db.Fulfillment) *db.Fulfillment {
	if cur == nil {
		return nil
	}
	if cur.Status == "delivered" {
		s.putCachedDelivered(cur)
		return cur
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	sleepDur := time.Millisecond
	timer := time.NewTimer(sleepDur)
	defer timer.Stop()
	for time.Now().Before(deadline) {
		timer.Reset(sleepDur)
		select {
		case <-ctx.Done():
			return cur
		case <-timer.C:
		}
		latest, _, err := s.loadFulfillmentForOrder(ctx, s.Store.Reader(), orderID, canonicalOrderNo, skuKey)
		if err == nil && latest != nil {
			cur = latest
			if cur.Status == "delivered" {
				s.putCachedDelivered(cur)
				return cur
			}
			if cur.Status == "failed" {
				return cur
			}
		}
		if sleepDur < 16*time.Millisecond {
			sleepDur *= 2
		}
	}
	return cur
}

func (s *Service) orderHasClaimedInventory(ctx context.Context, orderID int64, canonicalOrderNo string) bool {
	if s == nil || s.Store == nil || (orderID <= 0 && strings.TrimSpace(canonicalOrderNo) == "") {
		return false
	}
	var exists int
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT 1 FROM inventory_items
		WHERE order_id = ?
		   OR locked_order_id = ?
		   OR (locked_order_no != '' AND locked_order_no = ?)
		LIMIT 1
	`, orderID, orderID, strings.TrimSpace(canonicalOrderNo)).Scan(&exists)
	return err == nil && exists == 1
}

func (s *Service) orderHasUpstreamFulfillmentSlot(ctx context.Context, canonicalOrderNo string) bool {
	if s == nil || s.Store == nil || strings.TrimSpace(canonicalOrderNo) == "" {
		return false
	}
	var exists int
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT 1 FROM fulfillment_slots
		WHERE order_no = ?
		  AND (TRIM(COALESCE(upstream_order_id, '')) != '' OR state = 'ambiguous')
		LIMIT 1
	`, strings.TrimSpace(canonicalOrderNo)).Scan(&exists)
	return err == nil && exists == 1
}

func (s *Service) orderHasLockedStockForOtherProduct(ctx context.Context, orderID int64, canonicalOrderNo string, currentProductID int64) bool {
	if s == nil || s.Store == nil || currentProductID <= 0 {
		return false
	}
	var exists int
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT 1 FROM inventory_items
		WHERE status = 'locked'
		  AND product_id != ?
		  AND (locked_order_id = ? OR (locked_order_no != '' AND locked_order_no = ?))
		LIMIT 1
	`, currentProductID, orderID, strings.TrimSpace(canonicalOrderNo)).Scan(&exists)
	return err == nil && exists == 1
}

const fulfillmentSelectCols = `
	SELECT id, order_id, COALESCE(order_no, ''), COALESCE(NULLIF(TRIM(sku_key), ''), 'default'),
	       status, mode, external_order_id, delivered_content,
	       ship_confirmed, COALESCE(msg_sent, 0), error,
	       COALESCE(error_category, ''), COALESCE(error_code, ''), COALESCE(retryable, 0),
	       COALESCE(failed_stage, ''), COALESCE(retry_count, 0), last_error_at,
	       supplier_id, cost_cny, upstream_status,
	       COALESCE(sub_deliveries_json, ''), updated_at
	FROM fulfillments
`

func scanFulfillmentRow(row *sql.Row) (*db.Fulfillment, string, error) {
	var (
		f           db.Fulfillment
		supplierID  sql.NullInt64
		costCNY     sql.NullFloat64
		subJSON     sql.NullString
		lastErrRaw  sql.NullString
		updatedRaw  sql.NullString
	)
	err := row.Scan(
		&f.ID, &f.OrderID, &f.OrderNo, &f.SKUKey,
		&f.Status, &f.Mode, &f.ExternalOrderID, &f.DeliveredContent,
		&f.ShipConfirmed, &f.MsgSent, &f.Error,
		&f.ErrorCategory, &f.ErrorCode, &f.Retryable,
		&f.FailedStage, &f.RetryCount, &lastErrRaw,
		&supplierID, &costCNY, &f.UpstreamStatus,
		&subJSON, &updatedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("load fulfillment: %w", err)
	}
	if supplierID.Valid {
		v := supplierID.Int64
		f.SupplierID = &v
	}
	if costCNY.Valid {
		v := costCNY.Float64
		f.CostCNY = &v
	}
	if t, pErr := db.ParseNullUTCTime(lastErrRaw); pErr == nil && t != nil {
		f.LastErrorAt = t
	}
	if t, pErr := db.ParseNullUTCTime(updatedRaw); pErr == nil && t != nil {
		f.UpdatedAt = *t
	}
	return &f, subJSON.String, nil
}

func (s *Service) loadFulfillmentOn(ctx context.Context, q *sql.DB, orderID int64) (*db.Fulfillment, string, error) {
	return scanFulfillmentRow(q.QueryRowContext(ctx, fulfillmentSelectCols+` WHERE order_id = ?`, orderID))
}

func (s *Service) loadFulfillmentByOrderNoOn(ctx context.Context, q *sql.DB, canonicalOrderNo, skuKey string) (*db.Fulfillment, string, error) {
	cleanNo := strings.TrimSpace(canonicalOrderNo)
	cleanSKU := strings.TrimSpace(skuKey)
	if cleanSKU != "" {
		rec, subJSON, err := scanFulfillmentRow(q.QueryRowContext(ctx, fulfillmentSelectCols+` WHERE order_no = ? AND sku_key = ? ORDER BY id DESC LIMIT 1`, cleanNo, cleanSKU))
		if err != nil || rec != nil {
			return rec, subJSON, err
		}
		if cleanSKU != "default" {
			return scanFulfillmentRow(q.QueryRowContext(ctx, fulfillmentSelectCols+` WHERE order_no = ? AND sku_key = 'default' ORDER BY id DESC LIMIT 1`, cleanNo))
		}
		return nil, "", nil
	}
	return scanFulfillmentRow(q.QueryRowContext(ctx, fulfillmentSelectCols+` WHERE order_no = ? ORDER BY id DESC LIMIT 1`, cleanNo))
}

func (s *Service) loadAccount(ctx context.Context, accountID int64) (*db.Account, error) {
	var a db.Account
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, account_id, nickname, cookie, enabled, auto_delivery
		FROM accounts WHERE id = ?
	`, accountID).Scan(&a.ID, &a.AccountID, &a.Nickname, &a.Cookie, &a.Enabled, &a.AutoDelivery)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("订单关联的账号不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("load account: %w", err)
	}
	if a.Cookie, err = s.Store.OpenCookie(a.Cookie); err != nil {
		return nil, fmt.Errorf("decrypt account cookie: %w", err)
	}
	return &a, nil
}

func (s *Service) loadProduct(ctx context.Context, productID int64) (*db.Product, error) {
	var (
		p          db.Product
		supplierID sql.NullInt64
		maxCost    sql.NullFloat64
	)
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, sku_code, name, description, default_price_cny, delivery_mode, delivery_template,
		       webhook_url, webhook_method, webhook_headers_json, webhook_body_template,
		       webhook_response_field, webhook_timeout_sec, supplier_id, upstream_sku,
		       supplier_params_json, margin_guard, min_profit_cny, max_cost_cny, active, warranty_type
		FROM products WHERE id = ?
	`, productID).Scan(
		&p.ID, &p.SKUCode, &p.Name, &p.Description, &p.DefaultPriceCNY, &p.DeliveryMode, &p.DeliveryTemplate,
		&p.WebhookURL, &p.WebhookMethod, &p.WebhookHeadersJSON, &p.WebhookBodyTemplate,
		&p.WebhookResponseField, &p.WebhookTimeoutSec, &supplierID, &p.UpstreamSKU,
		&p.SupplierParamsJSON, &p.MarginGuard, &p.MinProfitCNY, &maxCost, &p.Active, &p.WarrantyType,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("商品规则不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("load product: %w", err)
	}
	if supplierID.Valid {
		v := supplierID.Int64
		p.SupplierID = &v
	}
	if maxCost.Valid {
		v := maxCost.Float64
		p.MaxCostCNY = &v
	}
	return &p, nil
}

func (s *Service) loadSupplier(ctx context.Context, supplierID int64) (*db.Supplier, error) {
	var sup db.Supplier
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled
		FROM suppliers WHERE id = ?
	`, supplierID).Scan(&sup.ID, &sup.Name, &sup.Adapter, &sup.BaseURL, &sup.APIKey, &sup.ConfigJSON, &sup.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("供货商不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("load supplier: %w", err)
	}
	if sup.APIKey, err = s.Store.OpenSecret(sup.APIKey); err != nil {
		return nil, fmt.Errorf("decrypt supplier api_key: %w", err)
	}
	if sup.ConfigJSON, err = s.Store.OpenSupplierConfig(sup.ConfigJSON); err != nil {
		return nil, fmt.Errorf("decrypt supplier config_json: %w", err)
	}
	return &sup, nil
}

// resolveHybridMode implements stock-first hybrid delivery for supplier-mode rules:
// - If an existing non-delivered fulfillment already used stock, keep "stock" so locked cards are reused.
// - If an existing fulfillment already purchased from upstream, keep "supplier" (never double-buy).
// - Otherwise, if available unexpired local cards >= qty, pick "stock"; else "supplier".
func (s *Service) resolveHybridMode(
	ctx context.Context,
	rec *db.Fulfillment,
	product *db.Product,
	canonicalOrderNo string,
	qty int,
) string {
	if product == nil || !strings.EqualFold(strings.TrimSpace(product.DeliveryMode), "supplier") {
		if product != nil {
			return strings.ToLower(strings.TrimSpace(product.DeliveryMode))
		}
		return "supplier"
	}
	if rec != nil {
		if strings.EqualFold(strings.TrimSpace(rec.Mode), "stock") && rec.Status != "delivered" {
			return "stock"
		}
		upSt := strings.ToLower(strings.TrimSpace(rec.UpstreamStatus))
		if strings.TrimSpace(rec.ExternalOrderID) != "" || upSt == "ambiguous" || upSt == "partial" || s.orderHasUpstreamFulfillmentSlot(ctx, canonicalOrderNo) {
			return "supplier"
		}
	}
	if qty < 1 {
		qty = 1
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	var avail int
	if err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM inventory_items
		WHERE product_id = ? AND status = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond,
		product.ID, nowStr,
	).Scan(&avail); err == nil && avail >= qty {
		return "stock"
	}
	return "supplier"
}
