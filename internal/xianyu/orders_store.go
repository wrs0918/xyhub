package xianyu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"log/slog"
	"strings"
	"time"
)

// MatchProductIDForOrder resolves the bound product_id for an order via:
//  0. `product_spec_mappings` matching (platform_item_id == itemID OR ”) and skuSpec/itemTitle
//     ordered by `priority DESC, length(spec_keyword) DESC`
//
// 1..3) Fallback to MatchProductIDForItem (platform_items -> listings -> title_keywords_json).
func MatchProductIDForOrder(ctx context.Context, store *db.Store, accountDBID int64, itemID, skuSpec, itemTitle string) *int64 {
	if store == nil || store.DB == nil {
		return nil
	}
	if specPID := fulfillment.MatchSpecMapping(ctx, store, accountDBID, itemID, skuSpec, itemTitle); specPID != nil && *specPID > 0 {
		return specPID
	}
	return MatchProductIDForItem(ctx, store, accountDBID, itemID, itemTitle)
}

// MatchProductIDForItem resolves the bound product_id for an item via:
//  1. platform_items.product_id by (account_id, item_id)
//  2. listings.product_id by (account_id, item_id)
//  3. active products title_keywords_json case-insensitive match against itemTitle (longest keyword wins),
//     backfilling platform_items.product_id where NULL when itemID != "".
func MatchProductIDForItem(ctx context.Context, store *db.Store, accountDBID int64, itemID, itemTitle string) *int64 {
	if store == nil || store.DB == nil {
		return nil
	}
	iid := strings.TrimSpace(itemID)
	title := strings.TrimSpace(itemTitle)
	rdb := store.Reader()

	// 1. platform_items.product_id
	if iid != "" {
		var pid sql.NullInt64
		if err := rdb.QueryRowContext(ctx, `
			SELECT product_id FROM platform_items
			WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
			LIMIT 1
		`, accountDBID, iid).Scan(&pid); err == nil && pid.Valid {
			v := pid.Int64
			return &v
		}
		// 2. listings.product_id
		if err := rdb.QueryRowContext(ctx, `
			SELECT product_id FROM listings
			WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
			ORDER BY id DESC LIMIT 1
		`, accountDBID, iid).Scan(&pid); err == nil && pid.Valid {
			v := pid.Int64
			if _, updErr := store.DB.ExecContext(ctx, `
				UPDATE platform_items SET product_id = ?, updated_at = ?
				WHERE account_id = ? AND item_id = ? AND product_id IS NULL
			`, v, db.FormatUTCTime(db.NowUTC()), accountDBID, iid); updErr != nil {
				slog.Warn("backfill platform_items product_id from listings failed", "account_id", accountDBID, "item_id", iid, "err", updErr)
			}
			return &v
		}
	}

	// 3. Active products title_keywords_json (longest keyword wins, case-insensitive)
	if title == "" {
		return nil
	}
	lowerTitle := strings.ToLower(title)
	rows, err := rdb.QueryContext(ctx, `
		SELECT id, title_keywords_json FROM products
		WHERE active = 1 AND title_keywords_json != '' AND title_keywords_json != '[]'
		ORDER BY id ASC
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var bestPID *int64
	bestLen := 0
	for rows.Next() {
		var pid int64
		var kwJSON string
		if rows.Scan(&pid, &kwJSON) != nil {
			continue
		}
		var keywords []string
		if err := json.Unmarshal([]byte(kwJSON), &keywords); err != nil {
			continue
		}
		for _, kw := range keywords {
			k := strings.TrimSpace(kw)
			if k == "" {
				continue
			}
			if strings.Contains(lowerTitle, strings.ToLower(k)) {
				kLen := len([]rune(k))
				if kLen > bestLen {
					bestLen = kLen
					v := pid
					bestPID = &v
				}
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		slog.Warn("iterate products title_keywords_json failed", "err", rErr)
	}

	if bestPID != nil && iid != "" {
		if _, updErr := store.DB.ExecContext(ctx, `
			UPDATE platform_items SET product_id = ?, updated_at = ?
			WHERE account_id = ? AND item_id = ? AND product_id IS NULL
		`, *bestPID, db.FormatUTCTime(db.NowUTC()), accountDBID, iid); updErr != nil {
			slog.Warn("backfill platform_items product_id from keywords failed", "account_id", accountDBID, "item_id", iid, "err", updErr)
		}
	}
	return bestPID
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func isMissingSchemaErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column")
}

func withImmediateWriteConn(ctx context.Context, sqlDB *sql.DB, fn func(conn *sql.Conn) error) error {
	if sqlDB == nil {
		return fmt.Errorf("sql db is nil")
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite write conn: %w", err)
	}
	defer func() {
		if cErr := conn.Close(); cErr != nil && !errors.Is(cErr, sql.ErrConnDone) {
			slog.Warn("close sqlite write conn failed", "err", cErr)
		}
	}()

	var beginErr error
	for attempt := 0; attempt < 8; attempt++ {
		if _, beginErr = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); beginErr == nil {
			break
		}
		if !isSQLiteBusyError(beginErr) || ctx.Err() != nil {
			return fmt.Errorf("begin immediate tx: %w", beginErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(10*(attempt+1)) * time.Millisecond):
		}
	}
	if beginErr != nil {
		return fmt.Errorf("begin immediate tx: %w", beginErr)
	}

	committed := false
	defer func() {
		if !committed {
			rbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, rbErr := conn.ExecContext(rbCtx, "ROLLBACK"); rbErr != nil &&
				!strings.Contains(strings.ToLower(rbErr.Error()), "no transaction is active") {
				slog.Warn("rollback immediate tx failed", "err", rbErr)
			}
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit immediate tx: %w", err)
	}
	committed = true
	return nil
}

func resolveUpsertOrderStatus(existingStatus, incomingStatus string) string {
	exBucket := ClassifyOrderStatusBucket(existingStatus)
	incBucket := ClassifyOrderStatusBucket(incomingStatus)
	if exBucket == "" {
		return incomingStatus
	}
	if exBucket == "refunded" || exBucket == "closed" {
		if incBucket == "refunded" || incBucket == "closed" {
			return incomingStatus
		}
		return existingStatus
	}
	if exBucket == "completed" || exBucket == "pending_rate" {
		switch incBucket {
		case "completed", "pending_rate", "refunding", "refunded", "closed":
			return incomingStatus
		default:
			return existingStatus
		}
	}
	if exBucket == "shipped" {
		switch incBucket {
		case "pending_pay", "paid":
			return existingStatus
		default:
			return incomingStatus
		}
	}
	if exBucket == "paid" {
		if incBucket == "pending_pay" {
			return existingStatus
		}
		return incomingStatus
	}
	return incomingStatus
}

func releaseOrCommitTerminalOrderLockedStockConn(
	ctx context.Context,
	conn *sql.Conn,
	accountDBID, orderID int64,
	orderNo, terminalStatus, nowStr string,
) {
	var fStatus string
	var msgSent bool
	fErr := conn.QueryRowContext(ctx, `
		SELECT COALESCE(status, ''), COALESCE(msg_sent, 0)
		FROM fulfillments WHERE order_id = ?
	`, orderID).Scan(&fStatus, &msgSent)
	if fErr != nil && !errors.Is(fErr, sql.ErrNoRows) {
		if !isMissingSchemaErr(fErr) {
			slog.Warn("query fulfillment before terminal stock guard failed", "order_id", orderID, "err", fErr)
		}
		return
	}
	if fStatus == "processing" || fStatus == "delivered" {
		return
	}

	var outboundExists int
	extMsgID := fmt.Sprintf("fulfill-%d", orderID)
	if mErr := conn.QueryRowContext(ctx, `
		SELECT 1 FROM messages WHERE account_id = ? AND external_id = ? LIMIT 1
	`, accountDBID, extMsgID).Scan(&outboundExists); mErr == nil && outboundExists == 1 {
		msgSent = true
	}

	if msgSent {
		// IRON RED LINE: Card plaintext was already sent over IM — NEVER return to available!
		if _, cErr := conn.ExecContext(ctx, `
			UPDATE inventory_items
			SET status = 'consumed',
			    order_id = COALESCE(order_id, locked_order_id, ?),
			    order_no = CASE WHEN TRIM(COALESCE(order_no, '')) = '' THEN ? ELSE order_no END,
			    consumed_at = COALESCE(consumed_at, ?),
			    lock_expires_at = NULL
			WHERE status = 'locked'
			  AND (locked_order_id = ? OR (locked_order_no != '' AND locked_order_no = ?))
		`, orderID, orderNo, nowStr, orderID, orderNo); cErr != nil && !isMissingSchemaErr(cErr) {
			slog.Error("force commit locked stock after msg_sent=1 on terminal order failed", "order_id", orderID, "err", cErr)
		}
		return
	}

	res, rErr := conn.ExecContext(ctx, `
		UPDATE inventory_items
		SET status = 'available',
		    locked_order_id = NULL,
		    locked_order_no = '',
		    locked_sku_key = '',
		    locked_at = NULL,
		    lock_expires_at = NULL
		WHERE status = 'locked'
		  AND consumed_at IS NULL
		  AND (locked_order_id = ? OR (locked_order_no != '' AND locked_order_no = ?))
	`, orderID, orderNo)
	if rErr != nil {
		if !isMissingSchemaErr(rErr) {
			slog.Error("rollback locked stock on terminal order failed", "order_id", orderID, "err", rErr)
		}
		return
	}
	released, raErr := res.RowsAffected()
	if raErr != nil || released <= 0 {
		return
	}

	if _, uErr := conn.ExecContext(ctx, `
		UPDATE fulfillments
		SET delivered_content = '', updated_at = ?
		WHERE order_id = ? AND COALESCE(msg_sent, 0) = 0
	`, nowStr, orderID); uErr != nil && !isMissingSchemaErr(uErr) {
		slog.Warn("clear stale fulfillment content on terminal stock rollback failed", "order_id", orderID, "err", uErr)
	}
	if _, sErr := conn.ExecContext(ctx, `
		UPDATE fulfillment_slots
		SET state = 'rolled_back', updated_at = ?
		WHERE order_no = ? AND state IN ('claimed', 'locked')
	`, nowStr, orderNo); sErr != nil && !isMissingSchemaErr(sErr) {
		slog.Warn("mark fulfillment_slots rolled_back on terminal order failed", "order_no", orderNo, "err", sErr)
	}
	summary := fmt.Sprintf("订单变更为 %s 且私信未发出，自动释放 %d 张锁定卡密回可用池", terminalStatus, released)
	meta := fmt.Sprintf(`{"released_count":%d,"order_status":%q}`, released, terminalStatus)
	if _, lErr := conn.ExecContext(ctx, `
		INSERT INTO order_operation_logs (
			order_id, order_no, sku_key, event_type, stage, actor, status, summary, metadata_json, created_at
		) VALUES (?, ?, 'default', 'STOCK_ROLLED_BACK', 'stock', 'system_ws', 'warn', ?, ?, ?)
	`, orderID, orderNo, summary, meta, nowStr); lErr != nil && !isMissingSchemaErr(lErr) {
		slog.Warn("append STOCK_ROLLED_BACK log on terminal order failed", "order_id", orderID, "err", lErr)
	}
}

func mapOrderSyncActor(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "ws", "live_ws", "system_ws":
		return "system_ws"
	case "admin", "manual":
		return "admin"
	case "webhook":
		return "webhook"
	case "watchdog":
		return "watchdog"
	default:
		return "scheduler"
	}
}

// UpsertSyncedOrder persists a hydrated OrderNode to the orders table atomically via BEGIN IMMEDIATE
// + ON CONFLICT(order_no) DO UPDATE and returns (order, shouldAutoFulfill, error).
// CRITICAL INVARIANT: When isHistory is true or source == "history", is_history is recorded as 1 and
// shouldAutoFulfill is ALWAYS false!
func UpsertSyncedOrder(ctx context.Context, store *db.Store, accountDBID int64, node OrderNode, source string, isHistory bool) (*db.Order, bool, error) {
	startedAt := time.Now()
	node.OrderNo = strings.TrimSpace(node.OrderNo)
	if store == nil || store.DB == nil || node.OrderNo == "" {
		return nil, false, fmt.Errorf("invalid store or order_no")
	}
	if source == "" {
		source = "poll"
	}
	if strings.EqualFold(source, "history") {
		isHistory = true
	}

	incomingStatus := mapOrderStatusText(node)
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	orderCreatedAt := ParseOrderTime(node.CreateTime)
	paidAt := ParseOrderTime(node.PaidTime)
	shippedAt := ParseOrderTime(node.ShippedTime)
	completedAt := ParseOrderTime(node.CompletedTime)
	closedAt := ParseOrderTime(node.ClosedTime)
	refundAt := ParseOrderTime(node.RefundTime)
	if ClassifyOrderStatusBucket(incomingStatus) == "closed" &&
		(refundAt != nil || strings.Contains(node.StatusText, "退款")) {
		incomingStatus = "refunded"
	}

	if paidAt == nil && (incomingStatus == "paid" || incomingStatus == "shipped" || incomingStatus == "completed") {
		if orderCreatedAt != nil {
			t := *orderCreatedAt
			paidAt = &t
		} else if incomingStatus == "paid" {
			t := nowUTC
			paidAt = &t
		} else if shippedAt != nil {
			t := *shippedAt
			paidAt = &t
		} else if completedAt != nil {
			t := *completedAt
			paidAt = &t
		} else {
			t := nowUTC
			paidAt = &t
		}
	}
	if closedAt == nil && incomingStatus == "closed" {
		t := nowUTC
		closedAt = &t
	}
	if refundAt == nil && (incomingStatus == "refunded" || incomingStatus == "refunding") {
		t := nowUTC
		refundAt = &t
	}

	convID := stripGoofishDomain(node.ConversationID)
	if convID == "" {
		var foundCID string
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT conversation_id FROM chat_conversations
			WHERE account_id = ? AND order_no = ? AND TRIM(conversation_id) != ''
			ORDER BY id DESC LIMIT 1
		`, accountDBID, node.OrderNo).Scan(&foundCID); err == nil && foundCID != "" {
			convID = stripGoofishDomain(foundCID)
		} else if node.BuyerID != "" {
			if err := store.Reader().QueryRowContext(ctx, `
				SELECT conversation_id FROM chat_conversations
				WHERE account_id = ? AND buyer_id = ? AND TRIM(conversation_id) != ''
				ORDER BY last_message_at DESC, id DESC LIMIT 1
			`, accountDBID, stripGoofishDomain(node.BuyerID)).Scan(&foundCID); err == nil && foundCID != "" {
				convID = stripGoofishDomain(foundCID)
			}
		}
	}

	// Pre-resolve product matching hints outside the write transaction so we never call
	// store.DB / store.Reader() recursively while holding the single writer connection.
	var hintItemID, hintItemTitle, hintSKUSpec string
	if hErr := store.Reader().QueryRowContext(ctx, `
		SELECT item_id, item_title, COALESCE(sku_spec, '')
		FROM orders WHERE order_no = ?
	`, node.OrderNo).Scan(&hintItemID, &hintItemTitle, &hintSKUSpec); hErr != nil && !errors.Is(hErr, sql.ErrNoRows) {
		slog.Warn("pre-read order hints before upsert failed", "order_no", node.OrderNo, "err", hErr)
	}
	effItemIDHint := firstNonEmpty(node.ItemID, hintItemID)
	effItemTitleHint := firstNonEmpty(node.ItemTitle, hintItemTitle)
	effSKUSpecHint := firstNonEmpty(node.SKUSpec, hintSKUSpec)

	matchedProdID := MatchProductIDForOrder(ctx, store, accountDBID, effItemIDHint, effSKUSpecHint, effItemTitleHint)
	var strictSpecPID *int64
	if strings.TrimSpace(effSKUSpecHint) != "" {
		strictSpecPID = fulfillment.MatchSpecMappingStrictSpec(ctx, store, accountDBID, effItemIDHint, effSKUSpecHint)
	}

	var (
		ord           *db.Order
		wasInserted   bool
		statusChanged bool
		prevStatus    string
		loggedSKUSpec string
	)
	txErr := withImmediateWriteConn(ctx, store.DB, func(conn *sql.Conn) error {
		var existingID int64
		var existingProdID sql.NullInt64
		var existingConvID, existingItemID, existingItemTitle, existingSKUSpec, existingSource, existingStatus string
		var existingQty int
		var existingIsHist bool

		qErr := conn.QueryRowContext(ctx, `
			SELECT id, product_id, conversation_id, item_id, item_title, COALESCE(sku_spec, ''),
			       COALESCE(quantity, 1), is_history, source, COALESCE(status, '')
			FROM orders WHERE order_no = ?
		`, node.OrderNo).Scan(
			&existingID, &existingProdID, &existingConvID, &existingItemID, &existingItemTitle,
			&existingSKUSpec, &existingQty, &existingIsHist, &existingSource, &existingStatus,
		)
		if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
			return fmt.Errorf("query existing order %s: %w", node.OrderNo, qErr)
		}
		wasInserted = errors.Is(qErr, sql.ErrNoRows)
		prevStatus = strings.TrimSpace(existingStatus)

		effItemID := firstNonEmpty(node.ItemID, existingItemID)
		effItemTitle := firstNonEmpty(node.ItemTitle, existingItemTitle)
		effSKUSpec := firstNonEmpty(node.SKUSpec, existingSKUSpec)
		effQty := node.Quantity
		if existingQty > effQty {
			effQty = existingQty
		}
		if effQty < 1 {
			effQty = 1
		}

		effConvID := convID
		if effConvID == "" && existingConvID != "" {
			effConvID = stripGoofishDomain(existingConvID)
		}

		effIsHistory := isHistory
		effSource := source
		if qErr == nil && (existingIsHist || strings.EqualFold(existingSource, "history")) {
			effIsHistory = true
			effSource = existingSource
		}
		effStatus := incomingStatus
		if qErr == nil {
			effStatus = resolveUpsertOrderStatus(existingStatus, incomingStatus)
			if effStatus == existingStatus && ClassifyOrderStatusBucket(existingStatus) != ClassifyOrderStatusBucket(incomingStatus) {
				slog.Info("order status transition ignored", "order_no", node.OrderNo, "existing", existingStatus, "incoming", incomingStatus)
			}
		}

		var productID *int64
		if qErr == nil && existingProdID.Valid {
			v := existingProdID.Int64
			productID = &v
			if strings.TrimSpace(existingSKUSpec) == "" && strings.TrimSpace(effSKUSpec) != "" {
				var fStatus string
				fErr := conn.QueryRowContext(ctx, `SELECT status FROM fulfillments WHERE order_id = ?`, existingID).Scan(&fStatus)
				if fErr != nil && !errors.Is(fErr, sql.ErrNoRows) {
					slog.Warn("query fulfillment status during order upsert failed", "order_id", existingID, "err", fErr)
				}
				if fStatus != "delivered" && strictSpecPID != nil && *strictSpecPID > 0 {
					productID = strictSpecPID
				}
			}
		}
		if productID == nil {
			productID = matchedProdID
		}

		isHistInt := 0
		if effIsHistory {
			isHistInt = 1
		}

		res, execErr := conn.ExecContext(ctx, `
			INSERT INTO orders (
				account_id, order_no, product_id, item_id, item_title, item_image, sku_spec,
				buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history,
				order_created_at, paid_at, shipped_at, completed_at, closed_at, refund_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'xianyu', ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(order_no) DO UPDATE SET
				product_id = COALESCE(excluded.product_id, orders.product_id),
				item_id = CASE WHEN excluded.item_id != '' THEN excluded.item_id ELSE orders.item_id END,
				item_title = CASE WHEN excluded.item_title != '' THEN excluded.item_title ELSE orders.item_title END,
				item_image = CASE WHEN excluded.item_image != '' THEN excluded.item_image ELSE orders.item_image END,
				sku_spec = CASE WHEN excluded.sku_spec != '' THEN excluded.sku_spec ELSE orders.sku_spec END,
				buyer_id = CASE WHEN excluded.buyer_id != '' THEN excluded.buyer_id ELSE orders.buyer_id END,
				buyer_nick = CASE WHEN excluded.buyer_nick != '' THEN excluded.buyer_nick ELSE orders.buyer_nick END,
				conversation_id = CASE WHEN excluded.conversation_id != '' THEN excluded.conversation_id ELSE orders.conversation_id END,
				amount = CASE WHEN excluded.amount > 0 THEN excluded.amount ELSE orders.amount END,
				quantity = CASE WHEN excluded.quantity > orders.quantity THEN excluded.quantity ELSE orders.quantity END,
				status = excluded.status,
				is_history = CASE WHEN orders.is_history = 1 OR LOWER(orders.source) = 'history' THEN 1 ELSE excluded.is_history END,
				source = CASE WHEN orders.is_history = 1 OR LOWER(orders.source) = 'history' THEN orders.source ELSE excluded.source END,
				order_created_at = COALESCE(orders.order_created_at, excluded.order_created_at),
				paid_at = COALESCE(orders.paid_at, excluded.paid_at),
				shipped_at = COALESCE(orders.shipped_at, excluded.shipped_at),
				completed_at = COALESCE(orders.completed_at, excluded.completed_at),
				closed_at = COALESCE(orders.closed_at, excluded.closed_at),
				refund_at = COALESCE(orders.refund_at, excluded.refund_at),
				updated_at = excluded.updated_at
		`,
			accountDBID, node.OrderNo, productID, node.ItemID, node.ItemTitle, node.ItemImage, strings.TrimSpace(effSKUSpec),
			node.BuyerID, node.BuyerNick, effConvID, node.AmountCNY, effQty, effStatus, effSource, isHistInt,
			db.FormatUTCTimePtr(orderCreatedAt), db.FormatUTCTimePtr(paidAt), db.FormatUTCTimePtr(shippedAt),
			db.FormatUTCTimePtr(completedAt), db.FormatUTCTimePtr(closedAt), db.FormatUTCTimePtr(refundAt),
			nowStr, nowStr,
		)
		if execErr != nil {
			return fmt.Errorf("upsert order %s: %w", node.OrderNo, execErr)
		}

		if existingID <= 0 {
			if lastID, idErr := res.LastInsertId(); idErr == nil && lastID > 0 {
				existingID = lastID
			}
			if existingID <= 0 {
				if idErr := conn.QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ?`, node.OrderNo).Scan(&existingID); idErr != nil {
					return fmt.Errorf("fetch upserted order id %s: %w", node.OrderNo, idErr)
				}
			}
		}

		// When strictSpecPID refined an existing product_id, ensure product_id overrides orders.product_id cleanly.
		if qErr == nil && existingProdID.Valid && productID != nil && *productID != existingProdID.Int64 {
			if _, pErr := conn.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, *productID, nowStr, existingID); pErr != nil {
				return fmt.Errorf("refine order product_id %d: %w", existingID, pErr)
			}
		}

		if IsTerminalClosedOrRefundedOrderStatus(effStatus) {
			releaseOrCommitTerminalOrderLockedStockConn(ctx, conn, accountDBID, existingID, node.OrderNo, effStatus, nowStr)
		}
		statusChanged = !wasInserted && !strings.EqualFold(prevStatus, strings.TrimSpace(effStatus))
		loggedSKUSpec = strings.TrimSpace(effSKUSpec)

		ord = &db.Order{
			ID:             existingID,
			AccountID:      accountDBID,
			OrderNo:        node.OrderNo,
			ProductID:      productID,
			ItemID:         effItemID,
			ItemTitle:      effItemTitle,
			ItemImage:      node.ItemImage,
			SKUSpec:        loggedSKUSpec,
			BuyerID:        node.BuyerID,
			BuyerNick:      node.BuyerNick,
			ConversationID: effConvID,
			Amount:         node.AmountCNY,
			Quantity:       effQty,
			Status:         effStatus,
			Source:         effSource,
			Channel:        "xianyu",
			IsHistory:      effIsHistory,
			OrderCreatedAt: orderCreatedAt,
			PaidAt:         paidAt,
			ShippedAt:      shippedAt,
			CompletedAt:    completedAt,
			ClosedAt:       closedAt,
			RefundAt:       refundAt,
		}
		return nil
	})
	if txErr != nil {
		return nil, false, txErr
	}

	if ord != nil && (wasInserted || statusChanged) {
		var boundProd *db.Product
		if ord.ProductID != nil && *ord.ProductID > 0 {
			var skuCode string
			if pErr := store.Reader().QueryRowContext(ctx, `SELECT COALESCE(sku_code, '') FROM products WHERE id = ?`, *ord.ProductID).Scan(&skuCode); pErr == nil && strings.TrimSpace(skuCode) != "" {
				boundProd = &db.Product{ID: *ord.ProductID, SKUCode: strings.TrimSpace(skuCode)}
			}
		}
		skuKey := fulfillment.ResolveSKUKey(ord, boundProd, loggedSKUSpec)
		summary := fmt.Sprintf("同步创建闲鱼订单（状态：%s，数量：×%d，金额：¥%.2f）", ord.Status, ord.Quantity, ord.Amount)
		if !wasInserted {
			summary = fmt.Sprintf("订单状态同步变更：%s -> %s", prevStatus, ord.Status)
		}
		metaBytes, mErr := json.Marshal(map[string]any{
			"source":      source,
			"channel":     "xianyu",
			"status":      ord.Status,
			"prev_status": prevStatus,
			"quantity":    ord.Quantity,
			"amount_cny":  ord.Amount,
			"item_id":     ord.ItemID,
			"sku_spec":    loggedSKUSpec,
			"is_history":  ord.IsHistory,
			"product_id":  ord.ProductID,
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		if logErr := store.AppendOrderLog(ctx, db.OrderOperationLog{
			OrderID:      ord.ID,
			OrderNo:      ord.OrderNo,
			SKUKey:       skuKey,
			EventType:    db.OrderEventSynced,
			Stage:        "sync",
			Actor:        mapOrderSyncActor(source),
			Status:       "ok",
			DurationMs:   time.Since(startedAt).Milliseconds(),
			Summary:      summary,
			MetadataJSON: metaStr,
		}); logErr != nil {
			slog.Warn("append ORDER_SYNCED operation log failed", "order_id", ord.ID, "order_no", ord.OrderNo, "err", logErr)
		}
	}

	return ord, ShouldTriggerAutoFulfill(ord), nil
}

// RepairRoundedOrderNumbers delegates to transactional db.DedupFloat64CorruptedOrders so
// 19-digit float64-rounded twin merges and lone order_no repairs run atomically inside SQLite
// transactions across orders, fulfillments, inventory_items, redeem_codes, and chat_conversations.
func RepairRoundedOrderNumbers(ctx context.Context, store *db.Store) {
	if store == nil || store.DB == nil {
		return
	}
	if _, err := db.DedupFloat64CorruptedOrders(ctx, store.DB); err != nil {
		slog.Error("repair rounded order numbers failed", "err", err)
	}
}
