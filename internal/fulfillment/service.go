package fulfillment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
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

// Service orchestrates idempotent, per-order-locked fulfillment across text, stock,
// supplier, and webhook delivery modes.
type Service struct {
	Store               *db.Store
	SendMessage         SendMessageFn
	ConfirmShipment     ConfirmShipmentFn
	Notify              NotifyFn
	ResolveProduct      func(ctx context.Context, order *db.Order) (*int64, error)
	ResolveConversation func(ctx context.Context, account *db.Account, order *db.Order) (string, error)
	SupplierOpts        []suppliers.BuildOption

	locksMu sync.Mutex
	locks   map[int64]*sync.Mutex
}

// NewService constructs a fulfillment Service.
func NewService(store *db.Store) *Service {
	return &Service{
		Store: store,
		locks: make(map[int64]*sync.Mutex),
	}
}

func (s *Service) orderLock(orderID int64) *sync.Mutex {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	mu, ok := s.locks[orderID]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[orderID] = mu
	}
	return mu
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
	t := strings.TrimSpace(tmpl)
	if t == "" {
		return content
	}
	itemTitle := order.ItemTitle
	if itemTitle == "" && product != nil {
		itemTitle = product.Name
	}
	prodName := ""
	skuCode := ""
	mode := ""
	if product != nil {
		prodName = product.Name
		skuCode = product.SKUCode
		mode = product.DeliveryMode
	}
	replacements := map[string]string{
		"{content}":      content,
		"{delivered}":    content,
		"{card}":         content,
		"{order_no}":     order.OrderNo,
		"{order_id}":     order.OrderNo,
		"{buyer_id}":     order.BuyerID,
		"{item_id}":      order.ItemID,
		"{item_title}":   itemTitle,
		"{amount_cny}":   fmt.Sprintf("%.2f", order.Amount),
		"{quantity}":     fmt.Sprintf("%d", order.Quantity),
		"{product_name}": prodName,
		"{sku_code}":     skuCode,
	}
	hasSlot := strings.Contains(t, "{content}") || strings.Contains(t, "{delivered}") || strings.Contains(t, "{card}")
	rendered := t
	for k, v := range replacements {
		rendered = strings.ReplaceAll(rendered, k, v)
	}
	if content != "" && !hasSlot && (mode == "stock" || mode == "webhook" || mode == "supplier") {
		rendered = rendered + "\n" + content
	}
	return strings.TrimSpace(rendered)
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

	mu := s.orderLock(orderID)
	mu.Lock()
	defer mu.Unlock()

	return s.fulfillLocked(ctx, orderID, opts)
}

func (s *Service) fulfillLocked(ctx context.Context, orderID int64, opts FulfillOptions) (*db.Fulfillment, error) {
	order, err := s.loadOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}

	rec, err := s.loadFulfillment(ctx, orderID)
	if err != nil {
		return nil, err
	}

	// Idempotency: already delivered -> return immediately without re-buying or re-consuming stock!
	if !opts.DryRun && rec != nil {
		if rec.Status == "delivered" {
			return rec, nil
		}
		if rec.Status == "processing" && !opts.ForceRetry {
			if time.Since(rec.UpdatedAt) < 180*time.Second {
				return rec, nil
			}
		}
		if !opts.ForceRetry && (rec.Status == "webhook_pending" || rec.Status == "delivery_pending") {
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
	if order.Quantity != 1 {
		return nil, fmt.Errorf("多件订单（quantity != 1）请人工核对处理")
	}
	if order.ProductID == nil && s.ResolveProduct != nil {
		if resolvedPID, rErr := s.ResolveProduct(ctx, order); rErr == nil && resolvedPID != nil && *resolvedPID > 0 {
			order.ProductID = resolvedPID
			_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, *resolvedPID, db.FormatUTCTime(db.NowUTC()), order.ID)
		}
	}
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

	// Create or update fulfillment record to "processing".
	nowStr := db.FormatUTCTime(db.NowUTC())
	if rec == nil {
		res, err := s.Store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, upstream_status, created_at, updated_at)
			VALUES (?, 'processing', ?, '', '', 0, 0, '', '', ?, ?)
		`, order.ID, mode, nowStr, nowStr)
		if err != nil {
			return nil, fmt.Errorf("create fulfillment: %w", err)
		}
		fid, _ := res.LastInsertId()
		rec = &db.Fulfillment{
			ID:        fid,
			OrderID:   order.ID,
			Status:    "processing",
			Mode:      mode,
			CreatedAt: db.NowUTC(),
			UpdatedAt: db.NowUTC(),
		}
	} else {
		_, err := s.Store.DB.ExecContext(ctx, `
			UPDATE fulfillments SET mode = ?, status = 'processing', error = '', updated_at = ? WHERE id = ?
		`, mode, nowStr, rec.ID)
		if err != nil {
			return nil, fmt.Errorf("mark fulfillment processing: %w", err)
		}
		rec.Mode = mode
		rec.Status = "processing"
		rec.Error = ""
	}

	supplierOpts := append([]suppliers.BuildOption{}, s.SupplierOpts...)
	supplierOpts = append(supplierOpts, opts.SupplierOpts...)

	// Step 1: Acquire content (reuse previously persisted delivered_content on retry!).
	renderedText := rec.DeliveredContent
	if strings.TrimSpace(renderedText) == "" {
		switch mode {
		case "text":
			renderedText = RenderDeliveryTemplate(product.DeliveryTemplate, "", order, product)
			if strings.TrimSpace(renderedText) == "" {
				return s.failFulfillment(ctx, rec, "固定话术渲染结果为空")
			}
		case "stock":
			rawContent, contentHash, err := s.claimStockFIFO(ctx, product.ID, order.ID, order.OrderNo)
			if err != nil {
				return s.failFulfillment(ctx, rec, err.Error())
			}
			renderedText = RenderDeliveryTemplate(product.DeliveryTemplate, rawContent, order, product)
			_ = contentHash
		case "supplier":
			if product.SupplierID == nil {
				return s.failFulfillment(ctx, rec, "supplier 模式规则未绑定有效供货商")
			}
			sup, err := s.loadSupplier(ctx, *product.SupplierID)
			if err != nil {
				return s.failFulfillment(ctx, rec, err.Error())
			}
			del, err := suppliers.PurchaseForOrder(ctx, sup, product, suppliers.PurchaseOrderInput{
				OrderNo:                 order.OrderNo,
				BuyerID:                 order.BuyerID,
				ItemID:                  order.ItemID,
				AccountID:               account.AccountID,
				AmountCNY:               order.Amount,
				Quantity:                order.Quantity,
				ExistingUpstreamOrderID: rec.ExternalOrderID,
			}, supplierOpts...)
			if err != nil {
				var se *types.SupplierError
				if errors.As(err, &se) && se.UpstreamOrderID != "" {
					rec.ExternalOrderID = se.UpstreamOrderID
					_, _ = s.Store.DB.ExecContext(ctx, `UPDATE fulfillments SET external_order_id = ?, updated_at = ? WHERE id = ?`, se.UpstreamOrderID, db.FormatUTCTime(db.NowUTC()), rec.ID)
				}
				return s.failFulfillment(ctx, rec, security.Redact(err.Error(), sup.APIKey))
			}
			rec.ExternalOrderID = del.UpstreamOrderID
			rec.SupplierID = &sup.ID
			rec.CostCNY = del.CostCNY
			rec.UpstreamStatus = del.UpstreamStatus
			renderedText = RenderDeliveryTemplate(product.DeliveryTemplate, del.Content, order, product)
		case "webhook":
			res, err := suppliers.CallWebhookSupplier(ctx, product, suppliers.WebhookRequest{
				OrderNo:   order.OrderNo,
				AccountID: account.AccountID,
				BuyerID:   order.BuyerID,
				ItemID:    order.ItemID,
				Quantity:  order.Quantity,
				AmountCNY: order.Amount,
			}, supplierOpts...)
			if err != nil {
				return s.failFulfillment(ctx, rec, security.Redact(err.Error()))
			}
			rec.ExternalOrderID = res.ExternalOrderID
			renderedText = RenderDeliveryTemplate(product.DeliveryTemplate, res.Content, order, product)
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
			_, _ = s.Store.DB.ExecContext(ctx, `
				INSERT OR IGNORE INTO messages
				(account_id, external_id, conversation_id, sender_id, sender_nick, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, platform_version)
				VALUES (?, ?, ?, ?, ?, ?, ?, 'out', ?, 1, ?, 'text', 'auto', '{}', 0)
			`, account.ID, extID, order.ConversationID, account.AccountID, account.Nickname, order.BuyerNick, order.ItemID, outboundText, sentAt)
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
						message_count = (SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = ?),
						updated_at = excluded.updated_at
				`, account.ID, order.ConversationID, order.BuyerID, order.BuyerNick, order.ItemID, order.ItemTitle,
					outboundText, sentAt, order.OrderNo, sentAt, sentAt, account.ID, order.ConversationID)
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
	doneAt := db.FormatUTCTime(db.NowUTC())
	rec.Status = "delivered"
	rec.Error = ""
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

	if s.Notify != nil {
		_ = s.Notify(ctx, "order_delivered", "自动发货成功", fmt.Sprintf("订单 `%s`（%s）已通过 `%s` 模式完成交付。", order.OrderNo, product.Name, mode))
	}
	return rec, nil
}

func (s *Service) failFulfillment(ctx context.Context, rec *db.Fulfillment, errMsg string) (*db.Fulfillment, error) {
	if len([]rune(errMsg)) > 2000 {
		errMsg = string([]rune(errMsg)[:2000])
	}
	rec.Status = "failed"
	rec.Error = errMsg
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE fulfillments SET status = 'failed', error = ?, updated_at = ? WHERE id = ?`, errMsg, db.FormatUTCTime(db.NowUTC()), rec.ID)
	if s.Notify != nil {
		_ = s.Notify(ctx, "fulfillment_failed", "自动发货失败告警", fmt.Sprintf("订单ID `%d` 履约失败：%s", rec.OrderID, errMsg))
	}
	return rec, fmt.Errorf("%s", errMsg)
}

// claimStockFIFO atomically claims the oldest unused inventory item for productID inside a SQLite transaction.
func (s *Service) claimStockFIFO(ctx context.Context, productID, orderID int64, orderNo string) (string, string, error) {
	tx, err := s.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", "", fmt.Errorf("begin stock tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		invID       int64
		content     string
		contentHash string
	)
	err = tx.QueryRowContext(ctx, `
		SELECT id, content, content_hash
		FROM inventory_items
		WHERE product_id = ? AND consumed_at IS NULL
		ORDER BY id ASC
		LIMIT 1
	`, productID).Scan(&invID, &content, &contentHash)
	if err == sql.ErrNoRows {
		return "", "", fmt.Errorf("本地卡密库存不足（可用 0）")
	}
	if err != nil {
		return "", "", fmt.Errorf("query inventory: %w", err)
	}

	if strings.TrimSpace(contentHash) == "" {
		sum := sha256.Sum256([]byte(content))
		contentHash = hex.EncodeToString(sum[:])
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := tx.ExecContext(ctx, `
		UPDATE inventory_items
		SET order_id = ?, order_no = ?, content_hash = ?, consumed_at = ?
		WHERE id = ? AND consumed_at IS NULL
	`, orderID, orderNo, contentHash, nowStr, invID)
	if err != nil {
		return "", "", fmt.Errorf("consume inventory: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return "", "", fmt.Errorf("库存并发冲突，请重试")
	}
	if err := tx.Commit(); err != nil {
		return "", "", fmt.Errorf("commit stock tx: %w", err)
	}
	return content, contentHash, nil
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

func (s *Service) loadOrder(ctx context.Context, orderID int64) (*db.Order, error) {
	var (
		o       db.Order
		prodID  sql.NullInt64
		channel sql.NullString
		paidAt  sql.NullString
	)
	err := s.Store.DB.QueryRowContext(ctx, `
		SELECT id, account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick,
		       conversation_id, amount, quantity, status, source, channel, is_history, paid_at
		FROM orders WHERE id = ?
	`, orderID).Scan(
		&o.ID, &o.AccountID, &o.OrderNo, &prodID, &o.ItemID, &o.ItemTitle, &o.BuyerID, &o.BuyerNick,
		&o.ConversationID, &o.Amount, &o.Quantity, &o.Status, &o.Source, &channel, &o.IsHistory, &paidAt,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("订单不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("load order: %w", err)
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
	return &o, nil
}

func (s *Service) loadFulfillment(ctx context.Context, orderID int64) (*db.Fulfillment, error) {
	var (
		f          db.Fulfillment
		supplierID sql.NullInt64
		costCNY    sql.NullFloat64
		updatedRaw sql.NullString
	)
	err := s.Store.DB.QueryRowContext(ctx, `
		SELECT id, order_id, status, mode, external_order_id, delivered_content,
		       ship_confirmed, COALESCE(msg_sent, 0), error, supplier_id, cost_cny, upstream_status, updated_at
		FROM fulfillments WHERE order_id = ?
	`, orderID).Scan(
		&f.ID, &f.OrderID, &f.Status, &f.Mode, &f.ExternalOrderID, &f.DeliveredContent,
		&f.ShipConfirmed, &f.MsgSent, &f.Error, &supplierID, &costCNY, &f.UpstreamStatus, &updatedRaw,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load fulfillment: %w", err)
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
	return &f, nil
}

func (s *Service) loadAccount(ctx context.Context, accountID int64) (*db.Account, error) {
	var a db.Account
	err := s.Store.DB.QueryRowContext(ctx, `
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
	err := s.Store.DB.QueryRowContext(ctx, `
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
	err := s.Store.DB.QueryRowContext(ctx, `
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
