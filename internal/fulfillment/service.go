package fulfillment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	SkipPlatformDelivery bool // true for non-Xianyu channels (SellAuth/GGSel/Inbound/Redeem)
	SupplierOpts         []suppliers.BuildOption
}

type orderLockEntry struct {
	mu   sync.Mutex
	refs int
}

type fulfillJob struct {
	orderID int64
	opts    FulfillOptions
}

const (
	maxDeliveredCache = 4096
	notifySemSize     = 32
)

// Service orchestrates idempotent, per-order-locked fulfillment across text, stock,
// supplier, and webhook delivery modes, with zero-leak ref-counted locks, atomic
// DB-level idempotency, fast delivered caching, and an optional non-blocking worker pool.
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
	locks   map[int64]*orderLockEntry

	deliveredMu    sync.RWMutex
	deliveredCache map[int64]db.Fulfillment

	notifySem chan struct{}

	workerMu     sync.Mutex
	workerQueue  chan fulfillJob
	workerQueued map[int64]struct{}
	workerCancel context.CancelFunc
	workerWg     sync.WaitGroup
}

// NewService constructs a fulfillment Service.
func NewService(store *db.Store) *Service {
	return &Service{
		Store:          store,
		locks:          make(map[int64]*orderLockEntry),
		deliveredCache: make(map[int64]db.Fulfillment, 64),
		notifySem:      make(chan struct{}, notifySemSize),
	}
}

// acquireOrderLock returns an unlock closure for a ref-counted per-order mutex.
// Entries are automatically deleted when refs drops to 0 (zero memory leak).
func (s *Service) acquireOrderLock(orderID int64) func() {
	s.locksMu.Lock()
	if s.locks == nil {
		s.locks = make(map[int64]*orderLockEntry)
	}
	entry, ok := s.locks[orderID]
	if !ok {
		entry = &orderLockEntry{}
		s.locks[orderID] = entry
	}
	entry.refs++
	s.locksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.locksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.locks, orderID)
		}
		s.locksMu.Unlock()
	}
}

func (s *Service) getCachedDelivered(orderID int64) (*db.Fulfillment, bool) {
	s.deliveredMu.RLock()
	rec, ok := s.deliveredCache[orderID]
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
	cp := *rec
	s.deliveredMu.Lock()
	if s.deliveredCache == nil {
		s.deliveredCache = make(map[int64]db.Fulfillment, 64)
	}
	if len(s.deliveredCache) >= maxDeliveredCache {
		clear(s.deliveredCache)
	}
	s.deliveredCache[rec.OrderID] = cp
	s.deliveredMu.Unlock()
}

func (s *Service) dispatchNotify(event, title, markdown string) {
	fn := s.Notify
	if fn == nil {
		return
	}
	sem := s.notifySem
	if sem == nil {
		go func() {
			nCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = fn(nCtx, event, title, markdown)
		}()
		return
	}
	select {
	case sem <- struct{}{}:
		go func() {
			defer func() { <-sem }()
			nCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = fn(nCtx, event, title, markdown)
		}()
	default:
		// Drop alert rather than stalling fulfillment when notification backlog is saturated.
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
	s.workerQueued = make(map[int64]struct{}, 64)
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
					jobCtx, jobCancel := context.WithTimeout(runCtx, 60*time.Second)
					_, _ = s.Fulfill(jobCtx, job.orderID, job.opts)
					jobCancel()
					s.workerMu.Lock()
					delete(s.workerQueued, job.orderID)
					s.workerMu.Unlock()
				}
			}
		}()
	}
}

// StopWorkers gracefully shuts down the async worker pool and waits for in-flight jobs to finish.
func (s *Service) StopWorkers() {
	s.workerMu.Lock()
	cancel := s.workerCancel
	s.workerCancel = nil
	s.workerMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.workerWg.Wait()
}

// Enqueue submits an order for non-blocking background fulfillment with in-flight deduplication.
// Returns true if accepted into the queue, or false if already delivered, already queued, or queue is full/stopped.
func (s *Service) Enqueue(orderID int64, opts FulfillOptions) bool {
	if !opts.DryRun {
		if _, ok := s.getCachedDelivered(orderID); ok {
			return false
		}
	}
	s.workerMu.Lock()
	if s.workerCancel == nil || s.workerQueue == nil {
		s.workerMu.Unlock()
		return false
	}
	if _, dup := s.workerQueued[orderID]; dup {
		s.workerMu.Unlock()
		return false
	}
	select {
	case s.workerQueue <- fulfillJob{orderID: orderID, opts: opts}:
		s.workerQueued[orderID] = struct{}{}
		s.workerMu.Unlock()
		return true
	default:
		s.workerMu.Unlock()
		return false
	}
}

var (
	blockedOrderStatuses = map[string]bool{
		"unpaid": true, "pending_payment": true, "待付款": true,
		"closed": true, "已关闭": true, "交易关闭": true,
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

// Fulfill runs the persisted fulfillment state machine for an order with per-order locking.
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

	// Fast-path: already delivered orders are terminal & immutable; avoid lock + DB roundtrip.
	if !opts.DryRun {
		if cached, ok := s.getCachedDelivered(orderID); ok {
			return cached, nil
		}
	}

	unlock := s.acquireOrderLock(orderID)
	defer unlock()

	// Re-check fast-path after acquiring lock so 999 waiting goroutines return in nanoseconds.
	if !opts.DryRun {
		if cached, ok := s.getCachedDelivered(orderID); ok {
			return cached, nil
		}
	}

	return s.fulfillLocked(ctx, orderID, opts)
}

func (s *Service) fulfillLocked(ctx context.Context, orderID int64, opts FulfillOptions) (*db.Fulfillment, error) {
	order, skuSpec, err := s.loadOrderWithSpec(ctx, orderID)
	if err != nil {
		return nil, err
	}

	rec, subDeliveriesJSON, err := s.loadFulfillmentWithSubs(ctx, orderID)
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
			if time.Since(rec.UpdatedAt) < 180*time.Second {
				return s.awaitPeerFulfillment(ctx, orderID, rec), nil
			}
		}
		if !opts.ForceRetry && (rec.Status == "webhook_pending" || rec.Status == "delivery_pending") {
			if time.Since(rec.UpdatedAt) < 5*time.Second {
				return s.awaitPeerFulfillment(ctx, orderID, rec), nil
			}
			return rec, nil
		}
	}

	account, err := s.loadAccount(ctx, order.AccountID)
	if err != nil {
		return nil, err
	}
	if !opts.BypassSwitches && (!account.Enabled || !account.AutoDelivery) {
		return nil, fmt.Errorf("账号未启用或未开启自动发货开关")
	}
	if !opts.BypassSwitches && (order.IsHistory || strings.EqualFold(strings.TrimSpace(order.Source), "history")) {
		return nil, fmt.Errorf("历史导入订单仅作归档展示，禁止自动触发发货")
	}
	statusLower := strings.ToLower(strings.TrimSpace(order.Status))
	allowShippedRetry := statusLower == "shipped" && opts.ForceRetry && (rec == nil || rec.Status != "delivered")
	if blockedOrderStatuses[statusLower] || (!shippableOrderStatuses[statusLower] && !allowShippedRetry) {
		return nil, fmt.Errorf("订单未确认付款或处于已发货/退款/关闭状态，已严格拦截")
	}
	if order.PaidAt == nil {
		nowUTC := db.NowUTC()
		order.PaidAt = &nowUTC
		nowStr := db.FormatUTCTime(nowUTC)
		_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET paid_at = COALESCE(paid_at, ?), updated_at = ? WHERE id = ?`, nowStr, nowStr, order.ID)
	}

	// Normalize multi-quantity (`qty = max(1, order.Quantity)`).
	qty := order.Quantity
	if qty < 1 {
		qty = 1
	}
	order.Quantity = qty

	// Multi-spec SKU resolution: check `product_spec_mappings` first, falling back to item/product binding.
	s.resolveOrderProductWithSpec(ctx, order, skuSpec)
	if order.ProductID == nil {
		return nil, fmt.Errorf("订单未绑定有效的自动发货商品规则")
	}
	product, err := s.loadProduct(ctx, *order.ProductID)
	if err != nil {
		return nil, err
	}
	if !product.Active {
		return nil, fmt.Errorf("订单绑定的自动发货商品规则已停用")
	}

	mode := strings.ToLower(strings.TrimSpace(product.DeliveryMode))
	if mode == "" {
		mode = "stock"
	}
	if mode != "text" && mode != "stock" && mode != "webhook" && mode != "supplier" {
		return nil, fmt.Errorf("未知发货模式: %s", mode)
	}

	// Atomically claim or transition fulfillment record to "processing" at the DB level
	// so even multiple Service instances / processes cannot double-fulfill the same order.
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	if rec == nil {
		res, err := s.Store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, upstream_status, sub_deliveries_json, created_at, updated_at)
			VALUES (?, 'processing', ?, '', '', 0, 0, '', '', '', ?, ?)
			ON CONFLICT(order_id) DO NOTHING
		`, order.ID, mode, nowStr, nowStr)
		if err != nil {
			return nil, fmt.Errorf("create fulfillment: %w", err)
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			// Another worker/instance inserted concurrently; await brief in-flight completion and honor its state.
			existing, _, lErr := s.loadFulfillmentFromWriter(ctx, order.ID)
			if lErr != nil || existing == nil {
				return nil, fmt.Errorf("fulfillment concurrent insert reload failed: %w", lErr)
			}
			return s.awaitPeerFulfillment(ctx, order.ID, existing), nil
		}
		fid, _ := res.LastInsertId()
		rec = &db.Fulfillment{
			ID:        fid,
			OrderID:   order.ID,
			Status:    "processing",
			Mode:      mode,
			CreatedAt: nowUTC,
			UpdatedAt: nowUTC,
		}
	} else {
		res, err := s.Store.DB.ExecContext(ctx, `
			UPDATE fulfillments SET mode = ?, status = 'processing', error = '', updated_at = ?
			WHERE id = ? AND status != 'delivered'
		`, mode, nowStr, rec.ID)
		if err != nil {
			return nil, fmt.Errorf("mark fulfillment processing: %w", err)
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			existing, _, lErr := s.loadFulfillmentFromWriter(ctx, order.ID)
			if lErr == nil && existing != nil {
				if existing.Status == "delivered" {
					s.putCachedDelivered(existing)
				}
				return existing, nil
			}
			return nil, fmt.Errorf("fulfillment state conflict")
		}
		rec.Mode = mode
		rec.Status = "processing"
		rec.Error = ""
		rec.UpdatedAt = nowUTC
	}

	supplierOpts := append([]suppliers.BuildOption{}, s.SupplierOpts...)
	supplierOpts = append(supplierOpts, opts.SupplierOpts...)

	// Step 1: Acquire content (reuse previously persisted delivered_content on retry!).
	renderedText := rec.DeliveredContent
	if strings.TrimSpace(renderedText) == "" {
		switch mode {
		case "text":
			renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, nil, order, product, skuSpec)
			if strings.TrimSpace(renderedText) == "" {
				return s.failFulfillment(ctx, rec, "固定话术渲染结果为空")
			}
		case "stock":
			claimedItems, err := s.claimStockBatch(ctx, product.ID, order.ID, order.OrderNo, qty)
			if err != nil {
				return s.failFulfillment(ctx, rec, err.Error())
			}
			renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, claimedItems, order, product, skuSpec)
		case "supplier":
			if product.SupplierID == nil {
				return s.failFulfillment(ctx, rec, "supplier 模式规则未绑定有效供货商")
			}
			sup, err := s.loadSupplier(ctx, *product.SupplierID)
			if err != nil {
				return s.failFulfillment(ctx, rec, err.Error())
			}
			delItems, sErr := s.fulfillSupplierItems(ctx, rec, subDeliveriesJSON, sup, product, order, account, qty, supplierOpts)
			if sErr != nil {
				return s.failFulfillment(ctx, rec, security.Redact(sErr.Error(), sup.APIKey))
			}
			renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, delItems, order, product, skuSpec)
		case "webhook":
			delItems, wErr := s.fulfillWebhookItems(ctx, rec, subDeliveriesJSON, product, order, account, qty, supplierOpts)
			if wErr != nil {
				return s.failFulfillment(ctx, rec, security.Redact(wErr.Error()))
			}
			renderedText = RenderMultiDeliveryTemplate(product.DeliveryTemplate, delItems, order, product, skuSpec)
		}

		// Persist acquired content before attempting external chat/shipment delivery!
		rec.DeliveredContent = renderedText
		rec.Status = "delivery_pending"
		_, err = s.Store.DB.ExecContext(ctx, `
			UPDATE fulfillments
			SET delivered_content = ?, external_order_id = ?, supplier_id = ?, cost_cny = ?,
			    upstream_status = ?, status = 'delivery_pending', updated_at = ?
			WHERE id = ?
		`, rec.DeliveredContent, rec.ExternalOrderID, rec.SupplierID, rec.CostCNY, rec.UpstreamStatus, db.FormatUTCTime(db.NowUTC()), rec.ID)
		if err != nil {
			return nil, fmt.Errorf("persist delivered_content: %w", err)
		}
	}

	// Step 2: Deliver to buyer (Xianyu IM + ConfirmShipment) unless skipped or non-Xianyu channel.
	isXianyu := order.Channel == "" || strings.EqualFold(order.Channel, "xianyu")
	if isXianyu && !opts.SkipPlatformDelivery {
		if strings.TrimSpace(order.ConversationID) == "" && s.ResolveConversation != nil {
			if resolvedCID, rErr := s.ResolveConversation(ctx, account, order); rErr == nil && strings.TrimSpace(resolvedCID) != "" {
				order.ConversationID = strings.TrimSpace(resolvedCID)
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET conversation_id = ?, updated_at = ? WHERE id = ?`, order.ConversationID, db.FormatUTCTime(db.NowUTC()), order.ID)
			}
		}

		jitterEnabled := s.isJitterEnabled(ctx)
		outboundText := ApplyJitter(renderedText, order.OrderNo, time.Now().UTC(), jitterEnabled)

		extID := fmt.Sprintf("fulfill-%d", order.ID)
		alreadySent := rec.MsgSent
		if !alreadySent {
			var exists int
			if qErr := s.Store.DB.QueryRowContext(ctx, `
				SELECT 1 FROM messages WHERE account_id = ? AND external_id = ? LIMIT 1
			`, account.ID, extID).Scan(&exists); qErr == nil && exists == 1 {
				alreadySent = true
				rec.MsgSent = true
			}
		}

		if s.SendMessage != nil && !(alreadySent && !rec.ShipConfirmed) && !alreadySent {
			if err := s.SendMessage(ctx, account.ID, order.ConversationID, order.BuyerID, outboundText); err != nil {
				return s.failFulfillment(ctx, rec, fmt.Sprintf("站内发货消息发送失败: %v", err))
			}
			// Persist msg_sent=1 BEFORE ConfirmShipment so retries never duplicate IM delivery.
			sentAt := db.FormatUTCTime(db.NowUTC())
			rec.MsgSent = true
			_, _ = s.Store.DB.ExecContext(ctx, `UPDATE fulfillments SET msg_sent = 1, updated_at = ? WHERE id = ?`, sentAt, rec.ID)
			// Persist outbound fulfillment message and update chat_conversations.
			msgRes, _ := s.Store.DB.ExecContext(ctx, `
				INSERT OR IGNORE INTO messages
				(account_id, external_id, conversation_id, sender_id, sender_nick, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, platform_version)
				VALUES (?, ?, ?, ?, ?, ?, ?, 'out', ?, 1, ?, 'text', 'auto', '{}', 0)
			`, account.ID, extID, order.ConversationID, account.AccountID, account.Nickname, order.BuyerNick, order.ItemID, outboundText, sentAt)
			msgInc := 0
			if msgRes != nil {
				if n, _ := msgRes.RowsAffected(); n > 0 {
					msgInc = 1
				}
			}
			if strings.TrimSpace(order.ConversationID) != "" {
				_, _ = s.Store.DB.ExecContext(ctx, `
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
					outboundText, sentAt, order.OrderNo, sentAt, sentAt, msgInc)
			}
		}
		if s.ConfirmShipment != nil && !rec.ShipConfirmed {
			if err := s.ConfirmShipment(ctx, account, order.OrderNo); err != nil {
				return s.failFulfillment(ctx, rec, fmt.Sprintf("平台确认发货失败: %v", err))
			}
			rec.ShipConfirmed = true
		}
	}

	// Step 3: Mark delivered + update order shipped_at.
	doneUTC := db.NowUTC()
	doneAt := db.FormatUTCTime(doneUTC)
	rec.Status = "delivered"
	rec.Error = ""
	rec.UpdatedAt = doneUTC
	_, err = s.Store.DB.ExecContext(ctx, `
		UPDATE fulfillments SET status = 'delivered', ship_confirmed = ?, msg_sent = ?, error = '', updated_at = ? WHERE id = ?
	`, rec.ShipConfirmed, rec.MsgSent, doneAt, rec.ID)
	if err != nil {
		return nil, fmt.Errorf("finalize fulfillment: %w", err)
	}
	_, _ = s.Store.DB.ExecContext(ctx, `
		UPDATE orders SET status = CASE WHEN status IN ('paid','pending_ship','待发货','已付款','买家已付款') THEN 'shipped' ELSE status END,
		                  shipped_at = COALESCE(shipped_at, ?), updated_at = ?
		WHERE id = ?
	`, doneAt, doneAt, order.ID)

	s.putCachedDelivered(rec)
	s.dispatchNotify("order_delivered", "自动发货成功", fmt.Sprintf("订单 `%s`（%s）已通过 `%s` 模式完成交付。", order.OrderNo, product.Name, mode))
	return rec, nil
}

func (s *Service) failFulfillment(ctx context.Context, rec *db.Fulfillment, errMsg string) (*db.Fulfillment, error) {
	if len([]rune(errMsg)) > 2000 {
		errMsg = string([]rune(errMsg)[:2000])
	}
	rec.Status = "failed"
	rec.Error = errMsg
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE fulfillments SET status = 'failed', error = ?, updated_at = ? WHERE id = ?`, errMsg, db.FormatUTCTime(db.NowUTC()), rec.ID)
	s.dispatchNotify("fulfillment_failed", "自动发货失败告警", fmt.Sprintf("订单ID `%d` 履约失败：%s", rec.OrderID, errMsg))
	return rec, fmt.Errorf("%s", errMsg)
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

func (s *Service) resolveOrderProductWithSpec(ctx context.Context, order *db.Order, skuSpec string) {
	if order == nil || s.Store == nil {
		return
	}
	if order.ProductID == nil {
		if specPID := MatchSpecMapping(ctx, s.Store, order.AccountID, order.ItemID, skuSpec, order.ItemTitle); specPID != nil && *specPID > 0 {
			order.ProductID = specPID
			_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, *specPID, db.FormatUTCTime(db.NowUTC()), order.ID)
			return
		}
		if s.ResolveProduct != nil {
			if resolvedPID, rErr := s.ResolveProduct(ctx, order); rErr == nil && resolvedPID != nil && *resolvedPID > 0 {
				order.ProductID = resolvedPID
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, *resolvedPID, db.FormatUTCTime(db.NowUTC()), order.ID)
			}
		}
		return
	}

	// If order already has a default item-level product_id (e.g. from platform_items/listings),
	// allow an explicit sku_spec mapping rule to override the item-level default.
	if strings.TrimSpace(skuSpec) != "" && strings.TrimSpace(order.ItemID) != "" {
		if specPID := MatchSpecMappingStrictSpec(ctx, s.Store, order.AccountID, order.ItemID, skuSpec); specPID != nil && *specPID > 0 && *specPID != *order.ProductID {
			var defaultPID sql.NullInt64
			_ = s.Store.Reader().QueryRowContext(ctx, `
				SELECT product_id FROM platform_items
				WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
				LIMIT 1
			`, order.AccountID, order.ItemID).Scan(&defaultPID)
			if !defaultPID.Valid {
				_ = s.Store.Reader().QueryRowContext(ctx, `
					SELECT product_id FROM listings
					WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
					ORDER BY id DESC LIMIT 1
				`, order.AccountID, order.ItemID).Scan(&defaultPID)
			}
			if defaultPID.Valid && defaultPID.Int64 == *order.ProductID {
				order.ProductID = specPID
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, *specPID, db.FormatUTCTime(db.NowUTC()), order.ID)
			}
		}
	}
}

// claimStockBatch atomically claims `qty` distinct unconsumed, non-expired inventory items
// in FIFO order within a single serialized write transaction (strict All-or-Nothing).
func (s *Service) claimStockBatch(ctx context.Context, productID, orderID int64, orderNo string, qty int) ([]string, error) {
	if qty < 1 {
		qty = 1
	}
	nowStr := db.FormatUTCTime(db.NowUTC())

	tx, err := s.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin stock claim tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Crash-recovery guard: if a previous attempt already claimed `qty` items for this orderID
	// before crashing prior to updating `fulfillments.delivered_content`, reuse them cleanly.
	alreadyRows, aErr := tx.QueryContext(ctx, `
		SELECT content FROM inventory_items WHERE order_id = ? ORDER BY id ASC
	`, orderID)
	if aErr == nil {
		var already []string
		for alreadyRows.Next() {
			var c string
			if alreadyRows.Scan(&c) == nil {
				already = append(already, c)
			}
		}
		_ = alreadyRows.Close()
		if len(already) == qty {
			_ = tx.Commit()
			return already, nil
		}
	}

	type candRow struct {
		id          int64
		content     string
		contentHash string
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, content, content_hash
		FROM inventory_items
		WHERE product_id = ?
		  AND consumed_at IS NULL
		  AND (expires_at IS NULL OR TRIM(expires_at) = '' OR julianday(expires_at) > julianday(?))
		ORDER BY id ASC
		LIMIT ?
	`, productID, nowStr, qty)
	if err != nil {
		return nil, fmt.Errorf("query available inventory: %w", err)
	}
	candidates := make([]candRow, 0, qty)
	for rows.Next() {
		var cr candRow
		if scanErr := rows.Scan(&cr.id, &cr.content, &cr.contentHash); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan available inventory: %w", scanErr)
		}
		candidates = append(candidates, cr)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate available inventory: %w", rErr)
	}
	_ = rows.Close()

	// Strict All-or-Nothing: if available non-expired stock < qty, roll back 0 items!
	if len(candidates) < qty {
		_ = tx.Rollback()
		s.notifyStockChange(ctx, productID)
		return nil, fmt.Errorf("库存不足：需 %d 件，当前可用 %d 件", qty, len(candidates))
	}

	contents := make([]string, 0, qty)
	for _, cand := range candidates {
		hash := strings.TrimSpace(cand.contentHash)
		if hash == "" {
			sum := sha256.Sum256([]byte(cand.content))
			hash = hex.EncodeToString(sum[:])
		}
		res, uErr := tx.ExecContext(ctx, `
			UPDATE inventory_items
			SET order_id = ?, order_no = ?, consumed_at = ?, content_hash = ?
			WHERE id = ? AND consumed_at IS NULL
		`, orderID, orderNo, nowStr, hash, cand.id)
		if uErr != nil {
			return nil, fmt.Errorf("update claimed inventory #%d: %w", cand.id, uErr)
		}
		affected, _ := res.RowsAffected()
		if affected != 1 {
			return nil, fmt.Errorf("库存并发冲突，请重试")
		}
		contents = append(contents, cand.content)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit inventory claim: %w", err)
	}
	s.notifyStockChange(ctx, productID)
	return contents, nil
}

type subDeliveryEntry struct {
	Index           int      `json:"index"`
	Status          string   `json:"status"` // "delivered" | "pending"
	Content         string   `json:"content,omitempty"`
	UpstreamOrderID string   `json:"upstream_order_id,omitempty"`
	CostCNY         *float64 `json:"cost_cny,omitempty"`
	UpstreamStatus  string   `json:"upstream_status,omitempty"`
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

func (s *Service) persistSubDeliveryState(ctx context.Context, rec *db.Fulfillment, totalQty int, byIdx map[int]subDeliveryEntry) {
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
	}
	rawBytes, _ := json.Marshal(subDeliveryState{
		TotalQty: totalQty,
		Items:    items,
	})
	rec.ExternalOrderID = strings.Join(extIDs, ",")
	if hasCost {
		v := suppliers.Round2(totalCNY)
		rec.CostCNY = &v
	}
	_, _ = s.Store.DB.ExecContext(ctx, `
		UPDATE fulfillments
		SET sub_deliveries_json = ?, external_order_id = ?, supplier_id = ?, cost_cny = ?, updated_at = ?
		WHERE id = ?
	`, string(rawBytes), rec.ExternalOrderID, rec.SupplierID, rec.CostCNY, db.FormatUTCTime(db.NowUTC()), rec.ID)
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

func (s *Service) fulfillSupplierItems(
	ctx context.Context,
	rec *db.Fulfillment,
	subDeliveriesJSON string,
	sup *db.Supplier,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	supplierOpts []suppliers.BuildOption,
) ([]string, error) {
	rec.SupplierID = &sup.ID

	// Single-item OR native batch-quantity supplier mode:
	if qty == 1 || suppliers.SupportsNativeBatchQuantity(sup, product) {
		del, err := suppliers.PurchaseForOrder(ctx, sup, product, suppliers.PurchaseOrderInput{
			OrderNo:                 order.OrderNo,
			BuyerID:                 order.BuyerID,
			ItemID:                  order.ItemID,
			AccountID:               account.AccountID,
			AmountCNY:               order.Amount,
			Quantity:                qty,
			ExistingUpstreamOrderID: rec.ExternalOrderID,
		}, supplierOpts...)
		if err != nil {
			var se *types.SupplierError
			if errors.As(err, &se) && se.UpstreamOrderID != "" {
				rec.ExternalOrderID = se.UpstreamOrderID
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE fulfillments SET external_order_id = ?, supplier_id = ?, updated_at = ? WHERE id = ?`,
					se.UpstreamOrderID, rec.SupplierID, db.FormatUTCTime(db.NowUTC()), rec.ID)
			}
			return nil, err
		}
		rec.ExternalOrderID = del.UpstreamOrderID
		rec.CostCNY = del.CostCNY
		rec.UpstreamStatus = del.UpstreamStatus
		return splitBatchContent(del.Content, qty), nil
	}

	// Multi-quantity (qty > 1) sub-fulfillment mode with per-item idempotency keys (`xy-{order_no}-{i}`)
	// and immediate SQLite checkpointing so partial retries NEVER double-buy 1..k-1.
	if !sup.Enabled {
		return nil, &types.SupplierError{Code: "supplier_disabled", Message: "供货商已停用，已拦截下单"}
	}
	adapter, err := suppliers.BuildAdapter(sup, supplierOpts...)
	if err != nil {
		return nil, err
	}

	byIdx := parseSubDeliveryMap(subDeliveriesJSON)
	alreadyDone := 0
	alreadySpent := 0.0
	for i := 1; i <= qty; i++ {
		if it, ok := byIdx[i]; ok && it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			alreadyDone++
			if it.CostCNY != nil {
				alreadySpent += *it.CostCNY
			}
		}
	}

	var unitPreflightCostCNY *float64
	remaining := qty - alreadyDone
	if remaining > 0 {
		pf := suppliers.Preflight(ctx, adapter, product, order.Amount-alreadySpent, remaining, false)
		if !pf.OK {
			code := pf.BlockedReason
			if code == "" {
				code = "lookup_failed"
			}
			return nil, &types.SupplierError{Code: code, StatusCode: pf.StatusCode, Message: pf.Error}
		}
		if pf.CostCNY != nil {
			u := suppliers.Round2(*pf.CostCNY / float64(remaining))
			unitPreflightCostCNY = &u
		}
	}

	for i := 1; i <= qty; i++ {
		cur, exists := byIdx[i]
		if exists && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			continue
		}

		// Recover pending upstream order for slot i if present.
		if exists && strings.TrimSpace(cur.UpstreamOrderID) != "" && adapter.Capabilities().OrderLookup {
			looked, lErr := adapter.LookupOrder(ctx, cur.UpstreamOrderID)
			if lErr != nil {
				return nil, fmt.Errorf("第 %d/%d 件回查失败: %w", i, qty, lErr)
			}
			if looked.Status == "delivered" && strings.TrimSpace(looked.Content) != "" {
				oid := looked.UpstreamOrderID
				if oid == "" {
					oid = cur.UpstreamOrderID
				}
				cost := looked.CostCNY
				if cost == nil {
					cost = unitPreflightCostCNY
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
				}
				s.persistSubDeliveryState(ctx, rec, qty, byIdx)
				continue
			}
			return nil, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: cur.UpstreamOrderID,
				Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 尚未发货（状态 %s），稍后重试", i, qty, cur.UpstreamOrderID, looked.RawStatus),
			}
		}

		res, pErr := adapter.Purchase(ctx, types.PurchaseRequest{
			SKU:            strings.TrimSpace(product.UpstreamSKU),
			Quantity:       1,
			IdempotencyKey: suppliers.MakeSubIdempotencyKey(order.OrderNo, i),
			OrderCtx: map[string]any{
				"order_no":   order.OrderNo,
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
			var se *types.SupplierError
			if errors.As(pErr, &se) && se.UpstreamOrderID != "" {
				byIdx[i] = subDeliveryEntry{
					Index:           i,
					Status:          "pending",
					UpstreamOrderID: se.UpstreamOrderID,
				}
				s.persistSubDeliveryState(ctx, rec, qty, byIdx)
			}
			return nil, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, pErr)
		}
		if res.Status != "delivered" || strings.TrimSpace(res.Content) == "" {
			byIdx[i] = subDeliveryEntry{
				Index:           i,
				Status:          "pending",
				UpstreamOrderID: res.UpstreamOrderID,
				UpstreamStatus:  res.RawStatus,
			}
			s.persistSubDeliveryState(ctx, rec, qty, byIdx)
			return nil, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: res.UpstreamOrderID,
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
		}
		s.persistSubDeliveryState(ctx, rec, qty, byIdx)
	}

	contents := make([]string, 0, qty)
	for i := 1; i <= qty; i++ {
		contents = append(contents, byIdx[i].Content)
	}
	rec.UpstreamStatus = "delivered"
	return contents, nil
}

func (s *Service) fulfillWebhookItems(
	ctx context.Context,
	rec *db.Fulfillment,
	subDeliveriesJSON string,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	supplierOpts []suppliers.BuildOption,
) ([]string, error) {
	if qty == 1 || suppliers.SupportsNativeBatchQuantity(nil, product) {
		res, err := suppliers.CallWebhookSupplier(ctx, product, suppliers.WebhookRequest{
			OrderNo:   order.OrderNo,
			AccountID: account.AccountID,
			BuyerID:   order.BuyerID,
			ItemID:    order.ItemID,
			Quantity:  qty,
			AmountCNY: order.Amount,
		}, supplierOpts...)
		if err != nil {
			return nil, err
		}
		rec.ExternalOrderID = res.ExternalOrderID
		if res.CostCNY != nil {
			rec.CostCNY = res.CostCNY
		}
		return splitBatchContent(res.Content, qty), nil
	}

	byIdx := parseSubDeliveryMap(subDeliveriesJSON)
	for i := 1; i <= qty; i++ {
		if cur, ok := byIdx[i]; ok && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			continue
		}
		res, err := suppliers.CallWebhookSupplier(ctx, product, suppliers.WebhookRequest{
			OrderNo:        order.OrderNo,
			AccountID:      account.AccountID,
			BuyerID:        order.BuyerID,
			ItemID:         order.ItemID,
			Quantity:       1,
			SubIndex:       i,
			IdempotencyKey: suppliers.MakeSubIdempotencyKey(order.OrderNo, i),
			AmountCNY:      suppliers.Round2(order.Amount / float64(qty)),
		}, supplierOpts...)
		if err != nil {
			return nil, fmt.Errorf("第 %d/%d 件外部货源请求失败: %w", i, qty, err)
		}
		byIdx[i] = subDeliveryEntry{
			Index:           i,
			Status:          "delivered",
			Content:         res.Content,
			UpstreamOrderID: res.ExternalOrderID,
			CostCNY:         res.CostCNY,
			UpstreamStatus:  "delivered",
		}
		s.persistSubDeliveryState(ctx, rec, qty, byIdx)
	}

	contents := make([]string, 0, qty)
	for i := 1; i <= qty; i++ {
		contents = append(contents, byIdx[i].Content)
	}
	return contents, nil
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
	if err == sql.ErrNoRows {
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
	return &o, strings.TrimSpace(skuSpec.String), nil
}

func (s *Service) loadFulfillmentWithSubs(ctx context.Context, orderID int64) (*db.Fulfillment, string, error) {
	return s.loadFulfillmentOn(ctx, s.Store.Reader(), orderID)
}

func (s *Service) loadFulfillmentFromWriter(ctx context.Context, orderID int64) (*db.Fulfillment, string, error) {
	return s.loadFulfillmentOn(ctx, s.Store.DB, orderID)
}

// awaitPeerFulfillment briefly polls when another Service instance is actively finishing
// the same order so concurrent callers observe the settled terminal state ("delivered") cleanly.
func (s *Service) awaitPeerFulfillment(ctx context.Context, orderID int64, cur *db.Fulfillment) *db.Fulfillment {
	if cur == nil {
		return nil
	}
	if cur.Status == "delivered" {
		s.putCachedDelivered(cur)
		return cur
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	sleepDur := time.Millisecond
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return cur
		case <-time.After(sleepDur):
		}
		latest, _, err := s.loadFulfillmentWithSubs(ctx, orderID)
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

func (s *Service) loadFulfillmentOn(ctx context.Context, q *sql.DB, orderID int64) (*db.Fulfillment, string, error) {
	var (
		f          db.Fulfillment
		supplierID sql.NullInt64
		costCNY    sql.NullFloat64
		subJSON    sql.NullString
		updatedRaw sql.NullString
	)
	err := q.QueryRowContext(ctx, `
		SELECT id, order_id, status, mode, external_order_id, delivered_content,
		       ship_confirmed, COALESCE(msg_sent, 0), error, supplier_id, cost_cny, upstream_status,
		       COALESCE(sub_deliveries_json, ''), updated_at
		FROM fulfillments WHERE order_id = ?
	`, orderID).Scan(
		&f.ID, &f.OrderID, &f.Status, &f.Mode, &f.ExternalOrderID, &f.DeliveredContent,
		&f.ShipConfirmed, &f.MsgSent, &f.Error, &supplierID, &costCNY, &f.UpstreamStatus,
		&subJSON, &updatedRaw,
	)
	if err == sql.ErrNoRows {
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
	if t, err := db.ParseNullUTCTime(updatedRaw); err == nil && t != nil {
		f.UpdatedAt = *t
	}
	return &f, subJSON.String, nil
}

func (s *Service) loadAccount(ctx context.Context, accountID int64) (*db.Account, error) {
	var a db.Account
	err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id, account_id, nickname, cookie, enabled, auto_delivery
		FROM accounts WHERE id = ?
	`, accountID).Scan(&a.ID, &a.AccountID, &a.Nickname, &a.Cookie, &a.Enabled, &a.AutoDelivery)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("订单关联的账号不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("load account: %w", err)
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
	if err == sql.ErrNoRows {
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
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("供货商不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("load supplier: %w", err)
	}
	return &sup, nil
}
