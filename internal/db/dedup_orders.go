package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// maxExactFloat64Int is 2^53 (9007199254740992), the largest integer above which
// consecutive integers cannot all be represented exactly as IEEE-754 float64.
const maxExactFloat64Int int64 = 1 << 53

// Float64RoundedOrderNo returns the int64 decimal string that results from
// round-tripping orderNo through IEEE-754 float64.
//
// It returns (rounded, true) ONLY when:
//  1. orderNo is a valid positive base-10 int64 strictly greater than 2^53,
//  2. float64(n) fits back into int64 without overflow, and
//  3. the round-tripped value differs from orderNo (proving orderNo is an exact
//     17-19 digit ID that could NOT have been produced by float64 rounding).
//
// For example, "5127635378241018940" -> ("5127635378241018880", true),
// whereas "5127635378241018880" -> ("5127635378241018880", false).
func Float64RoundedOrderNo(orderNo string) (rounded string, corruptible bool) {
	trimmed := strings.TrimSpace(orderNo)
	if len(trimmed) < 16 {
		return "", false
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n <= maxExactFloat64Int {
		return "", false
	}
	f := float64(n)
	// Guard against rounding up to 2^63 which overflows signed int64.
	if f >= 9223372036854775808.0 || f < 0 {
		return "", false
	}
	r := int64(f)
	rs := strconv.FormatInt(r, 10)
	if rs == trimmed {
		return rs, false
	}
	return rs, true
}

type dedupOrderRow struct {
	ID             int64
	AccountID      int64
	OrderNo        string
	ProductID      sql.NullInt64
	ItemID         string
	ItemTitle      string
	ItemImage      string
	BuyerID        string
	BuyerNick      string
	ConversationID string
	Amount         float64
	Quantity       int
	Status         string
	Source         string
	Channel        string
	IsHistory      bool
	OrderCreatedAt sql.NullString
	PaidAt         sql.NullString
	ShippedAt      sql.NullString
	CompletedAt    sql.NullString
	RefundAt       sql.NullString
	ClosedAt       sql.NullString
	RatedAt        sql.NullString
}

type dedupFulfillmentRow struct {
	ID               int64
	OrderID          int64
	Status           string
	Mode             string
	ExternalOrderID  string
	DeliveredContent string
	ShipConfirmed    bool
	MsgSent          bool
	Error            string
	SupplierID       sql.NullInt64
	CostCNY          sql.NullFloat64
	UpstreamStatus   string
}

func orderStatusRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "交易成功":
		return 60
	case "pending_rate":
		return 55
	case "shipped", "已发货":
		return 50
	case "paid", "pending_ship", "待发货", "已付款", "买家已付款":
		return 40
	case "refunded", "已退款":
		return 45
	case "refunding", "退款中":
		return 42
	case "closed", "已关闭", "交易关闭", "cancelled", "canceled":
		return 30
	case "pending_pay", "pending_payment", "unpaid", "待付款":
		return 20
	default:
		return 10
	}
}

func fulfillmentStatusRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "delivered", "completed", "success":
		return 40
	case "pending_delivery", "processing":
		return 30
	case "pending":
		return 20
	case "failed":
		return 10
	default:
		return 5
	}
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func firstValidNullStr(a, b sql.NullString) sql.NullString {
	if a.Valid && strings.TrimSpace(a.String) != "" {
		return a
	}
	if b.Valid && strings.TrimSpace(b.String) != "" {
		return b
	}
	return sql.NullString{}
}

func firstValidNullInt64(a, b sql.NullInt64) sql.NullInt64 {
	if a.Valid && a.Int64 > 0 {
		return a
	}
	if b.Valid && b.Int64 > 0 {
		return b
	}
	return sql.NullInt64{}
}

func firstPositiveNullFloat64(a, b sql.NullFloat64) sql.NullFloat64 {
	if a.Valid && a.Float64 > 0 {
		return a
	}
	if b.Valid && b.Float64 > 0 {
		return b
	}
	if a.Valid {
		return a
	}
	return b
}

func isSameOrderTwin(exact, corrupted dedupOrderRow) bool {
	if exact.AccountID != corrupted.AccountID {
		return false
	}
	// Amount must match within 1 cent unless one row has zero/missing amount.
	if exact.Amount > 0 && corrupted.Amount > 0 && math.Abs(exact.Amount-corrupted.Amount) > 0.01 {
		return false
	}
	// If both rows carry buyer_id, they must match.
	eBuyer := strings.TrimSpace(exact.BuyerID)
	cBuyer := strings.TrimSpace(corrupted.BuyerID)
	if eBuyer != "" && cBuyer != "" && eBuyer != cBuyer {
		return false
	}
	// If both rows carry buyer_nick, they must match.
	eNick := strings.TrimSpace(exact.BuyerNick)
	cNick := strings.TrimSpace(corrupted.BuyerNick)
	if eNick != "" && cNick != "" && eNick != cNick {
		return false
	}
	return true
}

func isNoSuchTableErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}

// DedupFloat64CorruptedOrders safely and idempotently detects and merges
// float64-rounded duplicate 19-digit order rows (e.g. "5127635378241018880")
// into their exact 19-digit order rows (e.g. "5127635378241018940") without
// losing order, fulfillment, inventory, redeem-code, or chat-conversation data.
//
// It also repairs lone float64-rounded order rows whose exact 19-digit order_no
// is recorded in chat_conversations.
//
// Safe to invoke on every database startup.
func DedupFloat64CorruptedOrders(ctx context.Context, sqlDB *sql.DB) (int, error) {
	if sqlDB == nil {
		return 0, nil
	}

	rows, err := sqlDB.QueryContext(ctx, `
		SELECT id, account_id, order_no, product_id, item_id, item_title, item_image,
		       buyer_id, buyer_nick, conversation_id, amount, quantity, status, source,
		       COALESCE(channel, 'xianyu'), is_history,
		       order_created_at, paid_at, shipped_at, completed_at, refund_at, closed_at, rated_at
		FROM orders
		WHERE LENGTH(TRIM(order_no)) >= 16
	`)
	if err != nil {
		if isNoSuchTableErr(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("dedup scan orders: %w", err)
	}

	type accOrderKey struct {
		accountID int64
		orderNo   string
	}
	byKey := make(map[accOrderKey]dedupOrderRow)
	var allOrders []dedupOrderRow

	for rows.Next() {
		var r dedupOrderRow
		if scanErr := rows.Scan(
			&r.ID, &r.AccountID, &r.OrderNo, &r.ProductID, &r.ItemID, &r.ItemTitle, &r.ItemImage,
			&r.BuyerID, &r.BuyerNick, &r.ConversationID, &r.Amount, &r.Quantity, &r.Status, &r.Source,
			&r.Channel, &r.IsHistory,
			&r.OrderCreatedAt, &r.PaidAt, &r.ShippedAt, &r.CompletedAt, &r.RefundAt, &r.ClosedAt, &r.RatedAt,
		); scanErr != nil {
			continue
		}
		r.OrderNo = strings.TrimSpace(r.OrderNo)
		allOrders = append(allOrders, r)
		byKey[accOrderKey{accountID: r.AccountID, orderNo: r.OrderNo}] = r
	}
	_ = rows.Close()

	merged := 0
	consumedCorrupted := make(map[int64]bool)

	// Phase 1: Merge duplicate twin rows in `orders` (corrupted -> exact).
	for _, exact := range allOrders {
		rounded, ok := Float64RoundedOrderNo(exact.OrderNo)
		if !ok {
			continue
		}
		corrupted, exists := byKey[accOrderKey{accountID: exact.AccountID, orderNo: rounded}]
		if !exists || corrupted.ID == exact.ID || consumedCorrupted[corrupted.ID] {
			continue
		}
		if !isSameOrderTwin(exact, corrupted) {
			continue
		}
		if err := mergeOrderTwinTx(ctx, sqlDB, exact, corrupted); err != nil {
			return merged, err
		}
		consumedCorrupted[corrupted.ID] = true
		merged++
	}

	// Phase 2: Repair lone corrupted order rows using exact order_no from chat_conversations.
	convRows, err := sqlDB.QueryContext(ctx, `
		SELECT o.id, o.account_id, o.order_no, o.status, c.order_no
		FROM orders o
		JOIN chat_conversations c ON c.account_id = o.account_id AND c.conversation_id = o.conversation_id
		WHERE TRIM(o.conversation_id) != ''
		  AND LENGTH(TRIM(o.order_no)) >= 16
		  AND LENGTH(TRIM(c.order_no)) >= 16
		  AND TRIM(o.order_no) != TRIM(c.order_no)
	`)
	if err != nil {
		if isNoSuchTableErr(err) {
			return merged, nil
		}
		return merged, fmt.Errorf("dedup scan chat_conversations: %w", err)
	}
	type convFix struct {
		orderID  int64
		accID    int64
		oOrderNo string
		oStatus  string
		cOrderNo string
	}
	var fixes []convFix
	for convRows.Next() {
		var f convFix
		if convRows.Scan(&f.orderID, &f.accID, &f.oOrderNo, &f.oStatus, &f.cOrderNo) == nil {
			f.oOrderNo = strings.TrimSpace(f.oOrderNo)
			f.cOrderNo = strings.TrimSpace(f.cOrderNo)
			fixes = append(fixes, f)
		}
	}
	_ = convRows.Close()

	for _, f := range fixes {
		if consumedCorrupted[f.orderID] {
			continue
		}
		rounded, ok := Float64RoundedOrderNo(f.cOrderNo)
		if !ok || rounded != f.oOrderNo {
			continue
		}
		repaired, err := repairLoneOrderNoTx(ctx, sqlDB, f.orderID, f.oOrderNo, f.cOrderNo, f.oStatus)
		if err != nil {
			return merged, err
		}
		if repaired {
			merged++
		}
	}

	return merged, nil
}

func mergeOrderTwinTx(ctx context.Context, sqlDB *sql.DB, exact, corrupted dedupOrderRow) error {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin dedup tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowStr := FormatUTCTime(NowUTC())

	// 1. Compute merged order fields (prefer exact, fill missing from corrupted).
	mergedProdID := firstValidNullInt64(exact.ProductID, corrupted.ProductID)
	mergedItemID := firstNonEmptyStr(exact.ItemID, corrupted.ItemID)
	mergedItemTitle := firstNonEmptyStr(exact.ItemTitle, corrupted.ItemTitle)
	mergedItemImage := firstNonEmptyStr(exact.ItemImage, corrupted.ItemImage)
	mergedBuyerID := firstNonEmptyStr(exact.BuyerID, corrupted.BuyerID)
	mergedBuyerNick := firstNonEmptyStr(exact.BuyerNick, corrupted.BuyerNick)
	mergedConvID := firstNonEmptyStr(exact.ConversationID, corrupted.ConversationID)
	mergedChannel := firstNonEmptyStr(exact.Channel, corrupted.Channel)
	if strings.TrimSpace(mergedChannel) == "" {
		mergedChannel = "xianyu"
	}
	mergedAmount := exact.Amount
	if mergedAmount <= 0 && corrupted.Amount > 0 {
		mergedAmount = corrupted.Amount
	}
	mergedQty := exact.Quantity
	if corrupted.Quantity > mergedQty {
		mergedQty = corrupted.Quantity
	}
	if mergedQty <= 0 {
		mergedQty = 1
	}
	mergedStatus := exact.Status
	if orderStatusRank(corrupted.Status) > orderStatusRank(exact.Status) {
		mergedStatus = corrupted.Status
	}
	mergedOrderCreatedAt := firstValidNullStr(exact.OrderCreatedAt, corrupted.OrderCreatedAt)
	mergedPaidAt := firstValidNullStr(exact.PaidAt, corrupted.PaidAt)
	mergedShippedAt := firstValidNullStr(exact.ShippedAt, corrupted.ShippedAt)
	mergedCompletedAt := firstValidNullStr(exact.CompletedAt, corrupted.CompletedAt)
	mergedRefundAt := firstValidNullStr(exact.RefundAt, corrupted.RefundAt)
	mergedClosedAt := firstValidNullStr(exact.ClosedAt, corrupted.ClosedAt)
	mergedRatedAt := firstValidNullStr(exact.RatedAt, corrupted.RatedAt)

	if _, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET product_id = ?, item_id = ?, item_title = ?, item_image = ?,
		    buyer_id = ?, buyer_nick = ?, conversation_id = ?, channel = ?,
		    amount = ?, quantity = ?, status = ?,
		    order_created_at = ?, paid_at = ?, shipped_at = ?, completed_at = ?,
		    refund_at = ?, closed_at = ?, rated_at = ?, updated_at = ?
		WHERE id = ?
	`,
		mergedProdID, mergedItemID, mergedItemTitle, mergedItemImage,
		mergedBuyerID, mergedBuyerNick, mergedConvID, mergedChannel,
		mergedAmount, mergedQty, mergedStatus,
		mergedOrderCreatedAt, mergedPaidAt, mergedShippedAt, mergedCompletedAt,
		mergedRefundAt, mergedClosedAt, mergedRatedAt, nowStr,
		exact.ID,
	); err != nil {
		return fmt.Errorf("merge order %d<-%d: %w", exact.ID, corrupted.ID, err)
	}

	// 2. Merge fulfillments (unique on order_id).
	if err := mergeFulfillmentTx(ctx, tx, exact.ID, corrupted.ID, nowStr); err != nil {
		return err
	}

	// 3. Re-point child tables referencing corrupted order_id / order_no.
	if _, err := tx.ExecContext(ctx, `
		UPDATE inventory_items SET order_id = ?, order_no = ? WHERE order_id = ? OR order_no = ?
	`, exact.ID, exact.OrderNo, corrupted.ID, corrupted.OrderNo); err != nil && !isNoSuchTableErr(err) {
		return fmt.Errorf("repoint inventory_items: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE redeem_codes SET order_id = ? WHERE order_id = ?
	`, exact.ID, corrupted.ID); err != nil && !isNoSuchTableErr(err) {
		return fmt.Errorf("repoint redeem_codes: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE chat_conversations SET order_no = ?, updated_at = ? WHERE account_id = ? AND order_no = ?
	`, exact.OrderNo, nowStr, exact.AccountID, corrupted.OrderNo); err != nil && !isNoSuchTableErr(err) {
		return fmt.Errorf("repoint chat_conversations: %w", err)
	}

	// 4. Delete the corrupted twin order row.
	if _, err := tx.ExecContext(ctx, `DELETE FROM orders WHERE id = ?`, corrupted.ID); err != nil {
		return fmt.Errorf("delete corrupted order %d: %w", corrupted.ID, err)
	}

	return tx.Commit()
}

func loadFulfillmentTx(ctx context.Context, tx *sql.Tx, orderID int64) (*dedupFulfillmentRow, error) {
	var f dedupFulfillmentRow
	err := tx.QueryRowContext(ctx, `
		SELECT id, order_id, status, mode, external_order_id, delivered_content,
		       ship_confirmed, msg_sent, error, supplier_id, cost_cny, upstream_status
		FROM fulfillments WHERE order_id = ?
	`, orderID).Scan(
		&f.ID, &f.OrderID, &f.Status, &f.Mode, &f.ExternalOrderID, &f.DeliveredContent,
		&f.ShipConfirmed, &f.MsgSent, &f.Error, &f.SupplierID, &f.CostCNY, &f.UpstreamStatus,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		if isNoSuchTableErr(err) {
			return nil, nil
		}
		return nil, err
	}
	return &f, nil
}

func mergeFulfillmentTx(ctx context.Context, tx *sql.Tx, exactOrderID, corruptedOrderID int64, nowStr string) error {
	corF, err := loadFulfillmentTx(ctx, tx, corruptedOrderID)
	if err != nil {
		return fmt.Errorf("load corrupted fulfillment: %w", err)
	}
	if corF == nil {
		return nil
	}
	exF, err := loadFulfillmentTx(ctx, tx, exactOrderID)
	if err != nil {
		return fmt.Errorf("load exact fulfillment: %w", err)
	}
	if exF == nil {
		// Re-point corrupted fulfillment directly to exact order.
		_, err = tx.ExecContext(ctx, `UPDATE fulfillments SET order_id = ?, updated_at = ? WHERE id = ?`, exactOrderID, nowStr, corF.ID)
		return err
	}

	// Both exist: merge richest fields into exact fulfillment, then delete corrupted fulfillment.
	mergedStatus := exF.Status
	if fulfillmentStatusRank(corF.Status) > fulfillmentStatusRank(exF.Status) {
		mergedStatus = corF.Status
	}
	mergedMode := firstNonEmptyStr(exF.Mode, corF.Mode)
	mergedExtID := firstNonEmptyStr(exF.ExternalOrderID, corF.ExternalOrderID)
	mergedContent := firstNonEmptyStr(exF.DeliveredContent, corF.DeliveredContent)
	mergedShipConfirmed := exF.ShipConfirmed || corF.ShipConfirmed
	mergedMsgSent := exF.MsgSent || corF.MsgSent
	mergedErr := exF.Error
	if mergedStatus == "delivered" || strings.Contains(mergedErr, "ORDER_NOT_EXIST") {
		mergedErr = ""
	}
	mergedSupID := firstValidNullInt64(exF.SupplierID, corF.SupplierID)
	mergedCost := firstPositiveNullFloat64(exF.CostCNY, corF.CostCNY)
	mergedUpStatus := firstNonEmptyStr(exF.UpstreamStatus, corF.UpstreamStatus)

	if _, err := tx.ExecContext(ctx, `
		UPDATE fulfillments
		SET status = ?, mode = ?, external_order_id = ?, delivered_content = ?,
		    ship_confirmed = ?, msg_sent = ?, error = ?,
		    supplier_id = ?, cost_cny = ?, upstream_status = ?, updated_at = ?
		WHERE id = ?
	`,
		mergedStatus, mergedMode, mergedExtID, mergedContent,
		mergedShipConfirmed, mergedMsgSent, mergedErr,
		mergedSupID, mergedCost, mergedUpStatus, nowStr,
		exF.ID,
	); err != nil {
		return fmt.Errorf("merge fulfillment %d: %w", exF.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM fulfillments WHERE id = ?`, corF.ID); err != nil {
		return fmt.Errorf("delete duplicate fulfillment %d: %w", corF.ID, err)
	}
	return nil
}

func repairLoneOrderNoTx(ctx context.Context, sqlDB *sql.DB, orderID int64, oldOrderNo, exactOrderNo, status string) (bool, error) {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if qErr := tx.QueryRowContext(ctx, `SELECT 1 FROM orders WHERE order_no = ? LIMIT 1`, exactOrderNo).Scan(&exists); qErr == nil && exists == 1 {
		return false, nil
	}

	nowStr := FormatUTCTime(NowUTC())
	if _, err := tx.ExecContext(ctx, `UPDATE orders SET order_no = ?, updated_at = ? WHERE id = ?`, exactOrderNo, nowStr, orderID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE inventory_items SET order_no = ? WHERE order_id = ? OR order_no = ?`, exactOrderNo, orderID, oldOrderNo); err != nil && !isNoSuchTableErr(err) {
		return false, err
	}
	st := strings.ToLower(strings.TrimSpace(status))
	if st == "shipped" || st == "completed" {
		_, _ = tx.ExecContext(ctx, `
			UPDATE fulfillments
			SET status = 'delivered', ship_confirmed = 1, msg_sent = 1, error = '', updated_at = ?
			WHERE order_id = ? AND status = 'failed' AND error LIKE '%ORDER_NOT_EXIST%'
		`, nowStr, orderID)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
