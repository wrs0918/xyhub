package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func maskCardContent(raw string) string {
	runes := []rune(strings.TrimSpace(raw))
	n := len(runes)
	if n == 0 {
		return ""
	}
	if n <= 6 {
		return string(runes[:1]) + "***" + string(runes[n-1:])
	}
	return string(runes[:3]) + "****" + string(runes[n-3:])
}

// --------------------------------------------------------------------------- Inventory

const deleteLockedOrConsumedStockMsg = "该卡密处于已锁定或已核销状态，为保障发货安全与维权举证严禁删除"

func (s *Server) handleDeleteInventoryItem(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的库存 ID")
		return
	}
	ctx := r.Context()
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	tx, err := s.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		prodID     int64
		status     string
		consumedAt sql.NullString
	)
	qErr := tx.QueryRowContext(ctx, `
		SELECT product_id, LOWER(TRIM(COALESCE(status, 'available'))), consumed_at
		FROM inventory_items WHERE id = ?
	`, id).Scan(&prodID, &status, &consumedAt)
	if errors.Is(qErr, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "库存项不存在")
		return
	}
	if qErr != nil {
		writeInternalError(w, r, "api", qErr)
		return
	}
	if (consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "") || status == "locked" || status == "consumed" {
		writeError(w, http.StatusConflict, deleteLockedOrConsumedStockMsg)
		return
	}

	res, err := tx.ExecContext(ctx, `
		DELETE FROM inventory_items
		WHERE id = ?
		  AND consumed_at IS NULL
		  AND LOWER(TRIM(COALESCE(status, 'available'))) NOT IN ('locked', 'consumed')
	`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	affected, raErr := res.RowsAffected()
	if raErr != nil {
		writeInternalError(w, r, "api", raErr)
		return
	}
	if affected == 0 {
		writeError(w, http.StatusConflict, deleteLockedOrConsumedStockMsg)
		return
	}
	if err := tx.Commit(); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	if prodID > 0 {
		fulfillment.NotifyStockChange(ctx, s.Store, s.NotifySvc, prodID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --------------------------------------------------------------------------- Orders

type orderDTO struct {
	ID                int64    `json:"id"`
	OrderNo           string   `json:"order_no"`
	AccountID         int64    `json:"account_id"`
	ProductID         *int64   `json:"product_id"`
	Channel           string   `json:"channel"`
	PlatformItemID    string   `json:"platform_item_id,omitempty"`
	BuyerID           string   `json:"buyer_id"`
	BuyerNick         string   `json:"buyer_nick,omitempty"`
	ConversationID    string   `json:"conversation_id"`
	ItemTitle         string   `json:"item_title"`
	ItemImage         string   `json:"item_image,omitempty"`
	SKUSpec           string   `json:"sku_spec"`
	SKUKey            string   `json:"sku_key"`
	Quantity          int      `json:"quantity"`
	AmountCNY         float64  `json:"amount_cny"`
	Amount            float64  `json:"amount"`
	CostCNY           *float64 `json:"cost_cny,omitempty"`
	SupplierID        *int64   `json:"supplier_id,omitempty"`
	UpstreamOrderID   *string  `json:"upstream_order_id,omitempty"`
	Status            string   `json:"status"`
	IsHistory         bool     `json:"is_history"`
	OrderCreatedAt    *string  `json:"order_created_at"`
	PaidAt            *string  `json:"paid_at"`
	ShippedAt         *string  `json:"shipped_at"`
	CompletedAt       *string  `json:"completed_at"`
	RatedAt           *string  `json:"rated_at"`
	NudgeSentAt       *string  `json:"nudge_sent_at"`
	FulfillmentStatus string   `json:"fulfillment_status"`
	FulfillmentMode   *string  `json:"fulfillment_mode"`
	FulfillmentError  *string  `json:"fulfillment_error"`
	DeliveredPreview  *string  `json:"delivered_preview"`
	MsgSent           bool     `json:"msg_sent"`
	ShipConfirmed     bool     `json:"ship_confirmed"`
	StockLockState    string   `json:"stock_lock_state"` // "none" | "locked" | "consumed"
	ErrorCategory     string   `json:"error_category"`
	ErrorCode         string   `json:"error_code"`
	Retryable         bool     `json:"retryable"`
	FailedStage       string   `json:"failed_stage"`
	RetryCount        int      `json:"retry_count"`
	LastErrorAt       *string  `json:"last_error_at,omitempty"`
}

const (
	sqlTerminalClosedOrRefundedOrder = `LOWER(TRIM(COALESCE(o.status, ''))) IN ('closed', 'cancelled', 'canceled', 'trade_closed', 'timeout', '已关闭', '交易关闭', 'refunded', '已退款')`
	sqlActiveRefundDisputeOrder      = `LOWER(TRIM(COALESCE(o.status, ''))) IN ('refund', 'refunding', 'dispute', 'after_sale', 'aftersale', '退款中', '退货中', '售后中')`
	sqlPaidUnshippedOrder            = `LOWER(TRIM(COALESCE(o.status, ''))) IN ('paid', 'pending_ship', 'wait_ship', 'to_ship', 'wait_seller_send', '待发货', '已付款', '买家已付款', '等待卖家发货')`
)

const orderSelectColumns = `
	SELECT o.id, o.order_no, o.account_id, o.product_id, COALESCE(NULLIF(o.channel, ''), 'xianyu'),
	       o.item_id, o.buyer_id, o.buyer_nick, o.conversation_id, o.item_title, o.item_image, COALESCE(o.sku_spec, ''), o.quantity,
	       o.amount, o.status, COALESCE(o.is_history, 0),
	       o.order_created_at, o.paid_at, o.shipped_at, o.completed_at, o.rated_at, o.nudge_sent_at,
	       COALESCE(f.status, 'pending'), f.mode, f.error, f.delivered_content,
	       f.cost_cny, f.supplier_id, f.external_order_id,
	       COALESCE(f.msg_sent, 0), COALESCE(f.ship_confirmed, 0),
	       COALESCE(NULLIF(TRIM(f.sku_key), ''), 'default'),
	       COALESCE(f.error_category, ''), COALESCE(f.error_code, ''), COALESCE(f.retryable, 0),
	       COALESCE(f.failed_stage, ''), COALESCE(f.retry_count, 0), f.last_error_at
	FROM orders o
	LEFT JOIN fulfillments f ON f.order_id = o.id
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanOrderDTO(s rowScanner) (orderDTO, error) {
	var (
		d              orderDTO
		prodID         sql.NullInt64
		orderCreatedAt sql.NullString
		paidAt         sql.NullString
		shipAt         sql.NullString
		completedAt    sql.NullString
		ratedAt        sql.NullString
		nudgeSentAt    sql.NullString
		fMode          sql.NullString
		fErr           sql.NullString
		fDeliv         sql.NullString
		fCostCNY       sql.NullFloat64
		fSupplierID    sql.NullInt64
		fExtOrderID    sql.NullString
		fLastErrAt     sql.NullString
	)
	if err := s.Scan(
		&d.ID, &d.OrderNo, &d.AccountID, &prodID, &d.Channel,
		&d.PlatformItemID, &d.BuyerID, &d.BuyerNick, &d.ConversationID, &d.ItemTitle, &d.ItemImage, &d.SKUSpec, &d.Quantity,
		&d.Amount, &d.Status, &d.IsHistory,
		&orderCreatedAt, &paidAt, &shipAt, &completedAt, &ratedAt, &nudgeSentAt,
		&d.FulfillmentStatus, &fMode, &fErr, &fDeliv,
		&fCostCNY, &fSupplierID, &fExtOrderID,
		&d.MsgSent, &d.ShipConfirmed,
		&d.SKUKey,
		&d.ErrorCategory, &d.ErrorCode, &d.Retryable,
		&d.FailedStage, &d.RetryCount, &fLastErrAt,
	); err != nil {
		return d, err
	}
	if d.Quantity < 1 {
		d.Quantity = 1
	}
	if strings.TrimSpace(d.SKUKey) == "" {
		d.SKUKey = "default"
	}
	d.StockLockState = "none"
	d.AmountCNY = d.Amount
	if prodID.Valid {
		v := prodID.Int64
		d.ProductID = &v
	}
	if fCostCNY.Valid && fCostCNY.Float64 > 0 {
		v := suppliers.Round2(fCostCNY.Float64)
		d.CostCNY = &v
	}
	if fSupplierID.Valid && fSupplierID.Int64 > 0 {
		v := fSupplierID.Int64
		d.SupplierID = &v
	}
	d.UpstreamOrderID = nullStrPtr(fExtOrderID.String)
	d.OrderCreatedAt = nullStrPtr(orderCreatedAt.String)
	d.PaidAt = nullStrPtr(paidAt.String)
	d.ShippedAt = nullStrPtr(shipAt.String)
	d.CompletedAt = nullStrPtr(completedAt.String)
	d.RatedAt = nullStrPtr(ratedAt.String)
	d.NudgeSentAt = nullStrPtr(nudgeSentAt.String)
	d.FulfillmentMode = nullStrPtr(fMode.String)
	d.FulfillmentError = nullStrPtr(fErr.String)
	d.LastErrorAt = nullStrPtr(fLastErrAt.String)
	if fDeliv.Valid && strings.TrimSpace(fDeliv.String) != "" {
		preview := maskCardContent(fDeliv.String)
		d.DeliveredPreview = &preview
	}
	return d, nil
}

func (s *Server) populateOrderStockLockStates(ctx context.Context, orders []orderDTO) {
	if len(orders) == 0 || s == nil || s.Store == nil || s.Store.Reader() == nil {
		return
	}
	rdb := s.Store.Reader()

	idxByID := make(map[int64][]int, len(orders))
	idxByNo := make(map[string][]int, len(orders))
	for i := range orders {
		orders[i].StockLockState = "none"
		if orders[i].ID > 0 {
			idxByID[orders[i].ID] = append(idxByID[orders[i].ID], i)
		}
		if no := strings.TrimSpace(orders[i].OrderNo); no != "" {
			idxByNo[no] = append(idxByNo[no], i)
		}
	}

	// 1. Check active locked inventory items via partial index (status = 'locked').
	func() {
		lRows, err := rdb.QueryContext(ctx, `
			SELECT COALESCE(locked_order_id, 0), TRIM(COALESCE(locked_order_no, ''))
			FROM inventory_items
			WHERE status = 'locked' AND consumed_at IS NULL
		`)
		if err != nil {
			return
		}
		defer lRows.Close()
		for lRows.Next() {
			var lid int64
			var lno string
			if lRows.Scan(&lid, &lno) != nil {
				continue
			}
			if lid > 0 {
				for _, idx := range idxByID[lid] {
					orders[idx].StockLockState = "locked"
				}
			}
			if lno != "" {
				for _, idx := range idxByNo[lno] {
					orders[idx].StockLockState = "locked"
				}
			}
		}
		if rErr := lRows.Err(); rErr != nil {
			slog.Warn("iterate locked inventory state rows failed", "err", rErr)
		}
	}()

	// 2. Check consumed inventory items for remaining unlocked orders using indexed IN queries.
	idArgs := make([]any, 0, len(orders))
	idPH := make([]string, 0, len(orders))
	noArgs := make([]any, 0, len(orders))
	noPH := make([]string, 0, len(orders))
	seenNo := make(map[string]struct{}, len(orders))

	for i := range orders {
		if orders[i].StockLockState == "locked" {
			continue
		}
		if orders[i].ID > 0 {
			idPH = append(idPH, "?")
			idArgs = append(idArgs, orders[i].ID)
		}
		if no := strings.TrimSpace(orders[i].OrderNo); no != "" {
			if _, ok := seenNo[no]; !ok {
				seenNo[no] = struct{}{}
				noPH = append(noPH, "?")
				noArgs = append(noArgs, no)
			}
		}
	}

	if len(idPH) > 0 {
		func() {
			cRows, cErr := rdb.QueryContext(ctx, `
				SELECT DISTINCT order_id FROM inventory_items
				WHERE (consumed_at IS NOT NULL OR status = 'consumed')
				  AND order_id IN (`+strings.Join(idPH, ",")+`)
			`, idArgs...)
			if cErr != nil {
				return
			}
			defer cRows.Close()
			for cRows.Next() {
				var oid sql.NullInt64
				if cRows.Scan(&oid) == nil && oid.Valid {
					for _, idx := range idxByID[oid.Int64] {
						if orders[idx].StockLockState != "locked" {
							orders[idx].StockLockState = "consumed"
						}
					}
				}
			}
			if rErr := cRows.Err(); rErr != nil {
				slog.Warn("iterate consumed order_id state rows failed", "err", rErr)
			}
		}()
	}
	if len(noPH) > 0 {
		func() {
			cRows, cErr := rdb.QueryContext(ctx, `
				SELECT DISTINCT TRIM(order_no) FROM inventory_items
				WHERE (consumed_at IS NOT NULL OR status = 'consumed')
				  AND order_no IN (`+strings.Join(noPH, ",")+`)
			`, noArgs...)
			if cErr != nil {
				return
			}
			defer cRows.Close()
			for cRows.Next() {
				var ono string
				if cRows.Scan(&ono) == nil && ono != "" {
					for _, idx := range idxByNo[ono] {
						if orders[idx].StockLockState != "locked" {
							orders[idx].StockLockState = "consumed"
						}
					}
				}
			}
			if rErr := cRows.Err(); rErr != nil {
				slog.Warn("iterate consumed order_no state rows failed", "err", rErr)
			}
		}()
	}
}

func (s *Server) handleOrdersSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT LOWER(TRIM(COALESCE(o.status, ''))),
		       LOWER(TRIM(COALESCE(f.status, 'pending'))),
		       CASE WHEN o.rated_at IS NULL THEN 0 ELSE 1 END,
		       COUNT(*)
		FROM orders o
		LEFT JOIN fulfillments f ON f.order_id = o.id
		GROUP BY LOWER(TRIM(COALESCE(o.status, ''))),
		         LOWER(TRIM(COALESCE(f.status, 'pending'))),
		         CASE WHEN o.rated_at IS NULL THEN 0 ELSE 1 END
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	summary := map[string]int{
		"all":              0,
		"pending_pay":      0,
		"paid":             0,
		"shipped":          0,
		"pending_rate":     0,
		"completed":        0,
		"refunded":         0,
		"closed":           0,
		"abnormal":         0,
		"failed":           0,
		"delivery_pending": 0,
	}
	for rows.Next() {
		var st, fst string
		var rated int
		var cnt int
		if rows.Scan(&st, &fst, &rated, &cnt) != nil {
			continue
		}
		summary["all"] += cnt

		isTerminalClosedRefunded := xianyu.IsTerminalClosedOrRefundedOrderStatus(st)
		isActiveDispute := xianyu.IsActiveRefundDisputeOrderStatus(st)

		switch xianyu.ClassifyOrderStatusBucket(st) {
		case "pending_pay":
			summary["pending_pay"] += cnt
		case "paid":
			summary["paid"] += cnt
		case "shipped":
			summary["shipped"] += cnt
		case "pending_rate":
			summary["pending_rate"] += cnt
			summary["completed"] += cnt
		case "completed":
			summary["completed"] += cnt
			if rated == 0 {
				summary["pending_rate"] += cnt
			}
		case "refunded", "refunding":
			summary["refunded"] += cnt
		case "closed":
			summary["closed"] += cnt
		}

		if !isTerminalClosedRefunded {
			switch fst {
			case "failed":
				summary["failed"] += cnt
				summary["abnormal"] += cnt
			case "delivery_pending", "webhook_pending", "pending_delivery":
				summary["delivery_pending"] += cnt
				summary["abnormal"] += cnt
			default:
				if isActiveDispute {
					summary["abnormal"] += cnt
				}
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		writeInternalError(w, r, "api", rErr)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	accID := parseQueryInt64Ptr(r, "account_id")
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	sortMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := parseQueryInt(r, "limit", 100)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}

	conds := []string{"1=1"}
	args := []any{}
	if accID != nil {
		conds = append(conds, "o.account_id = ?")
		args = append(args, *accID)
	}
	if status != "" && status != "all" {
		switch strings.ToLower(status) {
		case "abnormal":
			conds = append(conds, "((NOT ("+sqlTerminalClosedOrRefundedOrder+") AND LOWER(TRIM(COALESCE(f.status, ''))) IN ('failed', 'delivery_pending', 'webhook_pending', 'pending_delivery')) OR ("+sqlActiveRefundDisputeOrder+"))")
		case "failed":
			conds = append(conds, "NOT ("+sqlTerminalClosedOrRefundedOrder+") AND LOWER(TRIM(COALESCE(f.status, ''))) = 'failed'")
		case "delivery_pending":
			conds = append(conds, "NOT ("+sqlTerminalClosedOrRefundedOrder+") AND LOWER(TRIM(COALESCE(f.status, ''))) IN ('delivery_pending', 'webhook_pending', 'pending_delivery')")
		case "refund", "refunded", "refunding":
			conds = append(conds, "LOWER(o.status) IN ('refund', 'refunded', 'refunding', 'dispute', 'after_sale', 'aftersale', '已退款', '退款中', '退货中', '售后中')")
		case "pending_ship", "paid", "wait_ship", "to_ship":
			conds = append(conds, "LOWER(o.status) IN ('paid', 'pending_ship', 'wait_ship', 'to_ship', 'wait_seller_send', '待发货', '已付款', '买家已付款', '等待卖家发货')")
		case "shipped", "delivered":
			conds = append(conds, "LOWER(o.status) IN ('shipped', 'delivered', '已发货', '待收货', '卖家已发货', '等待买家确认收货')")
		case "pending_rate", "wait_rate", "to_rate":
			conds = append(conds, "(LOWER(o.status) IN ('pending_rate', 'wait_rate', 'to_rate', '待评价') OR (LOWER(o.status) IN ('completed', '交易成功') AND o.rated_at IS NULL))")
		case "completed", "success", "finished":
			conds = append(conds, "LOWER(o.status) IN ('completed', 'success', 'finished', 'trade_success', 'done', '已完成', '交易成功')")
		case "closed", "cancelled", "canceled":
			conds = append(conds, "LOWER(o.status) IN ('closed', 'cancelled', 'canceled', 'trade_closed', 'timeout', '已关闭', '交易关闭')")
		case "pending_pay", "unpaid", "pending_payment":
			conds = append(conds, "LOWER(o.status) IN ('pending_pay', 'pending_payment', 'unpaid', '待付款')")
		default:
			conds = append(conds, "LOWER(o.status) = LOWER(?)")
			args = append(args, status)
		}
	}
	if channel != "" && channel != "all" {
		conds = append(conds, "LOWER(COALESCE(NULLIF(o.channel, ''), 'xianyu')) = LOWER(?)")
		args = append(args, channel)
	}
	if q != "" {
		like := "%" + q + "%"
		conds = append(conds, "(o.order_no LIKE ? OR o.item_title LIKE ? OR COALESCE(o.sku_spec, '') LIKE ? OR o.buyer_id LIKE ? OR o.buyer_nick LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	orderByClause := `ORDER BY COALESCE(o.order_created_at, o.paid_at, o.created_at) DESC, o.id DESC`
	if sortMode == "" || sortMode == "abnormal_first" || sortMode == "abnormal-first" {
		overdueCutoff := db.FormatUTCTime(db.NowUTC().Add(-2 * time.Minute))
		args = append(args, overdueCutoff)
		orderByClause = `
		ORDER BY
			CASE
				WHEN LOWER(TRIM(COALESCE(f.status, ''))) = 'failed'
				     AND NOT (` + sqlTerminalClosedOrRefundedOrder + `) THEN 0
				WHEN LOWER(TRIM(COALESCE(f.status, ''))) IN ('delivery_pending', 'webhook_pending', 'pending_delivery')
				     AND NOT (` + sqlTerminalClosedOrRefundedOrder + `) THEN 1
				WHEN ` + sqlActiveRefundDisputeOrder + ` THEN 2
				WHEN (` + sqlPaidUnshippedOrder + `)
				     AND COALESCE(o.is_history, 0) = 0
				     AND LOWER(TRIM(COALESCE(o.source, ''))) != 'history'
				     AND LOWER(TRIM(COALESCE(f.status, 'pending'))) IN ('', 'pending') THEN 3
				WHEN LOWER(TRIM(COALESCE(f.status, ''))) = 'processing' THEN 4
				ELSE 5
			END ASC,
			CASE
				WHEN (` + sqlPaidUnshippedOrder + `)
				     AND COALESCE(o.is_history, 0) = 0
				     AND LOWER(TRIM(COALESCE(o.source, ''))) != 'history'
				     AND LOWER(TRIM(COALESCE(f.status, 'pending'))) IN ('', 'pending')
				     AND o.paid_at IS NOT NULL AND TRIM(o.paid_at) != '' AND julianday(o.paid_at) <= julianday(?) THEN 0
				ELSE 1
			END ASC,
			COALESCE(o.order_created_at, o.paid_at, o.created_at) DESC,
			o.id DESC`
	}
	args = append(args, limit)

	rows, err := s.Store.Reader().QueryContext(ctx, orderSelectColumns+`
		WHERE `+strings.Join(conds, " AND ")+`
		`+orderByClause+`
		LIMIT ?
	`, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	out := []orderDTO{}
	for rows.Next() {
		d, scanErr := scanOrderDTO(rows)
		if scanErr != nil {
			continue
		}
		out = append(out, d)
	}
	if rErr := rows.Err(); rErr != nil {
		writeInternalError(w, r, "api", rErr)
		return
	}
	s.populateOrderStockLockStates(ctx, out)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	ctx := r.Context()
	if err := db.EnsureRefactorMigrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	d, err := scanOrderDTO(s.Store.Reader().QueryRowContext(ctx, orderSelectColumns+` WHERE o.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	list := []orderDTO{d}
	s.populateOrderStockLockStates(ctx, list)
	writeJSON(w, http.StatusOK, list[0])
}

func (s *Server) handleGetOrderLogs(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	ctx := r.Context()
	var orderNo string
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT order_no FROM orders WHERE id = ?`, id).Scan(&orderNo); qErr != nil {
		if errors.Is(qErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "订单不存在")
			return
		}
		writeInternalError(w, r, "api", qErr)
		return
	}
	limit := parseQueryInt(r, "limit", 200)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	logs, lErr := s.Store.ListOrderLogs(ctx, id, orderNo, limit)
	if lErr != nil {
		writeInternalError(w, r, "api", lErr)
		return
	}
	if logs == nil {
		logs = []db.OrderOperationLog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"order_id": id,
		"order_no": orderNo,
		"logs":     logs,
	})
}

func (s *Server) handleReleaseOrderStock(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	ctx := r.Context()
	if s.FulfillSvc == nil {
		writeError(w, http.StatusInternalServerError, "履约服务未初始化")
		return
	}

	var (
		orderNo string
		accID   int64
	)
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT order_no, account_id FROM orders WHERE id = ?`, id).Scan(&orderNo, &accID); qErr != nil {
		if errors.Is(qErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "订单不存在")
			return
		}
		writeInternalError(w, r, "api", qErr)
		return
	}

	var body struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if dErr := decodeJSON(r, &body); dErr != nil {
			slog.Debug("ignore optional release-stock body decode error", "order_id", id, "err", dErr)
		}
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" {
		reason = "管理员手动释放锁定卡密"
	}

	released, rbErr := s.FulfillSvc.RollbackOrderStock(ctx, id, "admin", reason)
	if rbErr != nil {
		if errors.Is(rbErr, fulfillment.ErrPlaintextAlreadySent) || strings.Contains(rbErr.Error(), "禁止回滚") || strings.Contains(rbErr.Error(), "严禁回滚") {
			writeError(w, http.StatusConflict, rbErr.Error())
			return
		}
		writeError(w, http.StatusBadRequest, rbErr.Error())
		return
	}

	if aErr := s.Store.LogAudit(ctx, actorFromRequest(r), "order.release_stock", fmt.Sprintf("订单 #%d (%s) 手动释放锁定卡密 %d 张", id, orderNo, released)); aErr != nil {
		slog.Warn("log audit for order.release_stock failed", "order_id", id, "err", aErr)
	}
	s.invalidateReadCache()
	s.EmitEvent("fulfillment.updated", map[string]any{
		"order_id": id,
		"order_no": orderNo,
	})
	s.EmitEvent("order.updated", map[string]any{
		"order_id":       id,
		"order_no":       orderNo,
		"account_id":     accID,
		"stock_released": released,
	})

	msg := fmt.Sprintf("已安全释放 %d 张锁定卡密回可用库存", released)
	if released == 0 {
		msg = "当前订单没有处于锁定状态的待释放卡密"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"order_id": id,
		"order_no": orderNo,
		"released": released,
		"message":  msg,
	})
}

// handleUpdateOrderCost records or updates an order's actual upstream cost (in USD or CNY).
func (s *Server) handleUpdateOrderCost(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	var body struct {
		Cost            *float64 `json:"cost"`
		CostCNY         *float64 `json:"cost_cny"`
		Currency        string   `json:"currency"`
		FXRate          *float64 `json:"fx_rate"`
		SupplierID      *int64   `json:"supplier_id"`
		UpstreamOrderID string   `json:"upstream_order_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	ctx := r.Context()
	curr := strings.ToUpper(strings.TrimSpace(body.Currency))
	var amount float64
	switch {
	case body.Cost != nil:
		amount = *body.Cost
		if curr == "" {
			curr = "CNY"
		}
	case body.CostCNY != nil:
		amount = *body.CostCNY
		curr = "CNY"
	default:
		writeError(w, http.StatusBadRequest, "请提供 cost 或 cost_cny")
		return
	}
	if amount < 0 {
		writeError(w, http.StatusBadRequest, "成本金额不能为负数")
		return
	}

	fx := s.configuredFXRate(ctx)
	if body.FXRate != nil && *body.FXRate > 0 {
		fx = *body.FXRate
	} else if curr != "CNY" && body.SupplierID != nil && *body.SupplierID > 0 {
		if sup, sErr := s.loadSupplierRow(ctx, *body.SupplierID); sErr == nil {
			cfg := suppliers.ParseJSONMap(sup.ConfigJSON)
			if f, ok := suppliers.ToFloat(cfg["fx"]); ok && f > 0 {
				fx = f
			}
		}
	}

	costCNY, err := suppliers.RecordOrderUpstreamCost(ctx, s.Store, id, amount, curr, fx, body.SupplierID, body.UpstreamOrderID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, "订单不存在")
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "order.cost", fmt.Sprintf("更新订单 #%d 上游成本 %.2f %s -> ¥%.2f", id, amount, curr, costCNY))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"order_id": id,
		"cost":     amount,
		"currency": curr,
		"fx_rate":  fx,
		"cost_cny": costCNY,
	})
}

// handleSyncOrdersCost reconciles manual upstream orders and product costs from enabled suppliers.
func (s *Server) handleSyncOrdersCost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SupplierID *int64   `json:"supplier_id"`
		FXRate     *float64 `json:"fx_rate"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	fxOverride := 0.0
	if body.FXRate != nil && *body.FXRate > 0 {
		fxOverride = *body.FXRate
	}

	query := `SELECT id FROM suppliers WHERE enabled = 1`
	args := []any{}
	if body.SupplierID != nil && *body.SupplierID > 0 {
		query += ` AND id = ?`
		args = append(args, *body.SupplierID)
	}
	var supIDs []int64
	if err := func() error {
		rows, qErr := s.Store.Reader().QueryContext(ctx, query, args...)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var sid int64
			if rows.Scan(&sid) == nil {
				supIDs = append(supIDs, sid)
			}
		}
		return rows.Err()
	}(); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	totalReconciled := 0
	totalProducts := 0
	results := make([]*suppliers.ReconcileResult, 0, len(supIDs))
	for _, sid := range supIDs {
		sup, lErr := s.loadSupplierRow(ctx, sid)
		if lErr != nil {
			continue
		}
		res, rErr := suppliers.ReconcileSupplierOrders(ctx, s.Store, sup, fxOverride, s.SupplierOpts...)
		if rErr != nil {
			results = append(results, &suppliers.ReconcileResult{
				OK:           false,
				SupplierID:   sup.ID,
				SupplierName: sup.Name,
				Warnings:     []string{rErr.Error()},
			})
			continue
		}
		totalReconciled += res.OrdersReconciled
		totalProducts += res.ProductsUpdated
		results = append(results, res)
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "orders.sync_cost", fmt.Sprintf("同步上游成本：对账订单 %d 笔，更新商品成本 %d 个", totalReconciled, totalProducts))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"orders_reconciled": totalReconciled,
		"products_updated":  totalProducts,
		"results":           results,
		"message":           fmt.Sprintf("已对账 %d 笔上游订单成本，更新 %d 个商品参考成本", totalReconciled, totalProducts),
	})
}

func (s *Server) handleSyncOrders(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID   *int64 `json:"account_id"`
		AutoFulfill bool   `json:"auto_fulfill"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	query := `SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''`
	args := []any{}
	if body.AccountID != nil && *body.AccountID > 0 {
		query += ` AND id = ?`
		args = append(args, *body.AccountID)
	}
	var accountIDs []int64
	if err := func() error {
		rows, qErr := s.Store.Reader().QueryContext(ctx, query, args...)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var accID int64
			if rows.Scan(&accID) == nil {
				accountIDs = append(accountIDs, accID)
			}
		}
		return rows.Err()
	}(); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	synced := 0
	autoFulfilled := 0
	for _, accID := range accountIDs {
		fetched, _, candidates, sErr := xianyu.SyncAccountSellerOrders(ctx, s.Store, s.ConnMgr, s.RiskGuard, accID, false, nil)
		if sErr != nil {
			continue
		}
		synced += fetched
		if body.AutoFulfill && s.FulfillSvc != nil {
			for _, ord := range candidates {
				if xianyu.ShouldTriggerAutoFulfill(ord) {
					if _, fErr := s.FulfillSvc.Fulfill(ctx, ord.ID, fulfillment.FulfillOptions{
						Actor: "admin",
					}); fErr == nil {
						autoFulfilled++
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"synced":         synced,
		"auto_fulfilled": autoFulfilled,
		"message":        fmt.Sprintf("同步订单 %d 笔，自动发货 %d 笔", synced, autoFulfilled),
	})
}

func (s *Server) handleOrdersHistorySync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID *int64 `json:"account_id"`
	}
	_ = decodeJSON(r, &body)

	var targetIDs []int64
	if body.AccountID != nil && *body.AccountID > 0 {
		targetIDs = append(targetIDs, *body.AccountID)
	} else {
		func() {
			rows, err := s.Store.Reader().QueryContext(r.Context(), `
				SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
			`)
			if err != nil {
				return
			}
			defer rows.Close()
			for rows.Next() {
				var accID int64
				if rows.Scan(&accID) == nil {
					targetIDs = append(targetIDs, accID)
				}
			}
			if rErr := rows.Err(); rErr != nil {
				slog.Warn("iterate accounts for orders history sync failed", "err", rErr)
			}
		}()
	}

	if len(targetIDs) > 0 {
		go func(ids []int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			for _, accID := range ids {
				if _, _, _, sErr := xianyu.SyncAccountSellerOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, accID, true, nil); sErr != nil {
					slog.Warn("orders history sync failed", "account_id", accID, "err", sErr)
				}
			}
		}(targetIDs)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "started"})
}

func (s *Server) handleOrdersHistorySyncStatus(w http.ResponseWriter, r *http.Request) {
	s.handleSyncStatusAll(w, r)
}

func (s *Server) handleFulfillOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	var body struct {
		DryRun     bool `json:"dry_run"`
		ForceRetry bool `json:"force_retry"`
	}
	_ = decodeJSON(r, &body)

	if body.DryRun {
		ctx := r.Context()
		rdb := s.Store.Reader()
		var (
			ord     db.Order
			prodID  sql.NullInt64
			channel sql.NullString
			skuSpec string
		)
		err := rdb.QueryRowContext(ctx, `
			SELECT id, account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick,
			       conversation_id, amount, quantity, status, COALESCE(NULLIF(channel, ''), 'xianyu'), COALESCE(sku_spec, '')
			FROM orders WHERE id = ?
		`, id).Scan(
			&ord.ID, &ord.AccountID, &ord.OrderNo, &prodID, &ord.ItemID, &ord.ItemTitle,
			&ord.BuyerID, &ord.BuyerNick, &ord.ConversationID, &ord.Amount, &ord.Quantity, &ord.Status, &channel, &skuSpec,
		)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "订单不存在")
			return
		}
		if err != nil {
			writeInternalError(w, r, "api", err)
			return
		}
		if ord.Quantity < 1 {
			ord.Quantity = 1
		}
		ord.Channel = channel.String
		if prodID.Valid {
			v := prodID.Int64
			ord.ProductID = &v
			if strings.TrimSpace(skuSpec) != "" {
				if specPID := fulfillment.MatchSpecMappingStrictSpec(ctx, s.Store, ord.AccountID, ord.ItemID, skuSpec); specPID != nil && *specPID > 0 {
					ord.ProductID = specPID
				}
			}
		} else {
			ord.ProductID = xianyu.MatchProductIDForOrder(ctx, s.Store, ord.AccountID, ord.ItemID, skuSpec, ord.ItemTitle)
		}
		convID := strings.TrimSpace(ord.ConversationID)
		if convID == "" {
			_ = rdb.QueryRowContext(ctx, `
				SELECT conversation_id FROM chat_conversations
				WHERE account_id = ? AND (order_no = ? OR buyer_id = ?) AND TRIM(conversation_id) != ''
				ORDER BY CASE WHEN order_no = ? THEN 0 ELSE 1 END, id DESC LIMIT 1
			`, ord.AccountID, ord.OrderNo, ord.BuyerID, ord.OrderNo).Scan(&convID)
		}

		preview := map[string]any{
			"order_id":        ord.ID,
			"order_no":        ord.OrderNo,
			"status":          ord.Status,
			"sku_spec":        skuSpec,
			"quantity":        ord.Quantity,
			"conversation_id": convID,
			"product_id":      ord.ProductID,
		}
		if ord.ProductID == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      false,
				"dry_run": true,
				"status":  "dry_run",
				"preview": preview,
				"message": "试运行失败：订单未匹配到有效的自动发货商品规则",
			})
			return
		}
		prod, pErr := s.loadProductRow(ctx, *ord.ProductID)
		if pErr != nil || prod == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      false,
				"dry_run": true,
				"status":  "dry_run",
				"preview": preview,
				"message": "试运行失败：关联的商品规则不存在",
			})
			return
		}
		mode := strings.ToLower(strings.TrimSpace(prod.DeliveryMode))
		if mode == "" {
			mode = "stock"
		}
		preview["product_name"] = prod.Name
		preview["sku_code"] = prod.SKUCode
		preview["delivery_mode"] = mode

		placeholders := make([]string, ord.Quantity)
		for i := 0; i < ord.Quantity; i++ {
			if ord.Quantity == 1 {
				placeholders[i] = "<卡密占位符>"
			} else {
				placeholders[i] = fmt.Sprintf("<卡密占位符#%d>", i+1)
			}
		}

		ok := true
		msg := "订单履约试运行预览成功（未执行实际发货）"
		switch mode {
		case "supplier":
			var sup *db.Supplier
			if prod.SupplierID != nil {
				sup, _ = s.loadSupplierRow(ctx, *prod.SupplierID)
			}
			dryRes := suppliers.DryRunDelivery(ctx, sup, prod, ord.Amount, s.SupplierOpts...)
			preview["supplier_dry_run"] = dryRes
			ok = dryRes.OK
			msg = dryRes.Message
		case "stock":
			var avail int
			nowStr := db.FormatUTCTime(db.NowUTC())
			if qErr := rdb.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM inventory_items
				WHERE product_id = ?
				  AND COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available'
				  AND consumed_at IS NULL
				  AND `+db.StockUnexpiredCond,
				prod.ID, nowStr,
			).Scan(&avail); qErr != nil {
				slog.Warn("count dry-run stock available failed", "product_id", prod.ID, "err", qErr)
			}
			preview["stock_available"] = avail
			preview["rendered_preview"] = fulfillment.RenderMultiDeliveryTemplate(prod.DeliveryTemplate, placeholders, &ord, prod, skuSpec)
			if avail < ord.Quantity {
				ok = false
				msg = fmt.Sprintf("试运行提示：库存不足：需 %d 件，当前可用 %d 件", ord.Quantity, avail)
			}
		case "text":
			rendered := fulfillment.RenderMultiDeliveryTemplate(prod.DeliveryTemplate, nil, &ord, prod, skuSpec)
			preview["rendered_preview"] = rendered
			if strings.TrimSpace(rendered) == "" {
				ok = false
				msg = "试运行提示：固定话术渲染结果为空"
			}
		default:
			preview["rendered_preview"] = fulfillment.RenderMultiDeliveryTemplate(prod.DeliveryTemplate, placeholders, &ord, prod, skuSpec)
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      ok,
			"dry_run": true,
			"status":  "dry_run",
			"preview": preview,
			"message": msg,
		})
		return
	}

	rec, err := s.FulfillSvc.Fulfill(r.Context(), id, fulfillment.FulfillOptions{
		ForceRetry:     body.ForceRetry,
		BypassSwitches: true,
		Actor:          "admin",
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "order.fulfill", fmt.Sprintf("手动触发订单 #%d 发货 (%s)", id, rec.Status))
	s.EmitEvent("fulfillment.updated", map[string]any{
		"order_id": id,
		"status":   rec.Status,
	})
	s.EmitEvent("order.updated", map[string]any{
		"order_id":           id,
		"fulfillment_status": rec.Status,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"dry_run": false,
		"status":  rec.Status,
		"message": "发货完成",
	})
}

func (s *Server) handleShipOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	var body struct {
		DryRun bool `json:"dry_run"`
	}
	_ = decodeJSON(r, &body)

	ctx := r.Context()
	var accID int64
	var orderNo string
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT account_id, order_no FROM orders WHERE id = ?`, id).Scan(&accID, &orderNo); err != nil {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"dry_run": true,
			"status":  "dry_run",
			"preview": map[string]any{"order_id": id, "order_no": orderNo},
			"message": "确认发货试运行预览",
		})
		return
	}
	cookie, err := s.getAccountCookie(ctx, accID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res := xianyu.ConfirmVirtualShipment(ctx, cookie, orderNo, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	tx, err := s.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		slog.Error("begin handleShipOrder tx failed", "order_id", id, "err", err)
		writeInternalError(w, r, "平台已发货，但开启本地事务失败", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE orders
		SET status = 'shipped', shipped_at = COALESCE(shipped_at, ?), updated_at = ?
		WHERE id = ?
	`, nowStr, nowStr, id); err != nil {
		slog.Error("update orders shipped in handleShipOrder failed", "order_id", id, "err", err)
		writeInternalError(w, r, "平台已发货，但更新订单状态失败", err)
		return
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE fulfillments
		SET ship_confirmed = 1,
		    status = CASE
		        WHEN COALESCE(msg_sent, 0) = 1 AND status IN ('delivery_pending', 'failed', 'processing', 'pending') THEN 'delivered'
		        ELSE status
		    END,
		    error = CASE
		        WHEN COALESCE(msg_sent, 0) = 1 AND status IN ('delivery_pending', 'failed') THEN ''
		        ELSE error
		    END,
		    updated_at = ?
		WHERE order_id = ?
	`, nowStr, id); err != nil {
		slog.Error("update fulfillments ship_confirmed in handleShipOrder failed", "order_id", id, "err", err)
		writeInternalError(w, r, "平台已发货，但更新履约状态失败", err)
		return
	}
	// If IM message was already sent and stock was locked awaiting ship_confirmed, commit locked stock now.
	var msgSent bool
	if qErr := tx.QueryRowContext(ctx, `SELECT COALESCE(msg_sent, 0) FROM fulfillments WHERE order_id = ?`, id).Scan(&msgSent); qErr == nil && msgSent {
		if _, sErr := tx.ExecContext(ctx, `
			UPDATE inventory_items
			SET status = 'consumed',
			    order_id = COALESCE(order_id, locked_order_id, ?),
			    order_no = CASE WHEN TRIM(COALESCE(order_no, '')) = '' THEN ? ELSE order_no END,
			    consumed_at = COALESCE(consumed_at, ?),
			    lock_expires_at = NULL
			WHERE status = 'locked'
			  AND (locked_order_id = ? OR (locked_order_no != '' AND locked_order_no = ?))
		`, id, orderNo, nowStr, id, orderNo); sErr != nil {
			slog.Warn("commit locked stock during handleShipOrder failed", "order_id", id, "err", sErr)
		}
	}
	if err := tx.Commit(); err != nil {
		slog.Error("commit handleShipOrder tx failed", "order_id", id, "err", err)
		writeInternalError(w, r, "平台已发货，但提交本地状态失败", err)
		return
	}
	s.EmitEvent("order.updated", map[string]any{
		"order_id":   id,
		"order_no":   orderNo,
		"account_id": accID,
		"status":     "shipped",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"dry_run": false,
		"status":  "shipped",
		"message": res.Message,
	})
}

func (s *Server) handleRateOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	var body struct {
		Content string `json:"content"`
		Score   int    `json:"score"`
	}
	_ = decodeJSON(r, &body)
	score := body.Score
	if score == 0 {
		score = 1
	}

	ctx := r.Context()
	var accID int64
	var orderNo string
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT account_id, order_no FROM orders WHERE id = ?`, id).Scan(&accID, &orderNo); err != nil {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	cookie, err := s.getAccountCookie(ctx, accID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	content := strings.TrimSpace(body.Content)
	if content == "" {
		if raw, found, _ := s.Store.GetSetting(ctx, "rate_default_text", ""); found && strings.TrimSpace(raw) != "" {
			content = strings.TrimSpace(raw)
		} else if s.Cfg != nil && strings.TrimSpace(s.Cfg.RateDefaultText) != "" {
			content = strings.TrimSpace(s.Cfg.RateDefaultText)
		}
	}

	res := xianyu.RateOrder(ctx, cookie, orderNo, content, score, &xianyu.MTOPOptions{
		OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
	})
	if !res.Success {
		writeError(w, http.StatusBadGateway, res.Message)
		return
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	if _, err := s.Store.DB.ExecContext(ctx, `UPDATE orders SET rated_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, id); err != nil {
		slog.Error("update order rated_at failed", "order_id", id, "err", err)
		writeInternalError(w, r, "评价已提交，但更新本地评价状态失败", err)
		return
	}
	if auditErr := s.Store.LogAudit(ctx, actorFromRequest(r), "order.rate", fmt.Sprintf("评价订单 #%d (%s)", id, orderNo)); auditErr != nil {
		slog.Warn("log audit for order.rate failed", "order_id", id, "err", auditErr)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"rated_at": nowStr,
		"message":  res.Message,
	})
}

func (s *Server) handleNudgeOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	var body struct {
		DryRun     bool   `json:"dry_run"`
		CustomText string `json:"custom_text"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	res, err := jobs.SendOrderConfirmNudge(r.Context(), s.Store, s.ConnMgr, s.RiskGuard, id, body.CustomText, body.DryRun)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(err.Error(), "不存在") || strings.Contains(lower, "not found") {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if !body.DryRun && res != nil && res.Sent {
		_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "order.nudge", fmt.Sprintf("温和提醒订单 #%d (%s) 确认收货", id, res.OrderNo))
		s.EmitEvent("order.updated", map[string]any{
			"order_id":   id,
			"order_no":   res.OrderNo,
			"nudge_sent": true,
		})
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleOrderEvidencePack(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	pack, err := fulfillment.BuildEvidencePack(r.Context(), s.Store, id)
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}

	// Build timeline and chat_excerpt matching web/src/types/index.ts EvidencePack
	timeline := []map[string]string{}
	if pack.PaidAt != "" {
		timeline = append(timeline, map[string]string{"time": pack.PaidAt, "event": "买家付款"})
	}
	if pack.ShippedAt != "" {
		timeline = append(timeline, map[string]string{"time": pack.ShippedAt, "event": "卖家发货", "detail": pack.FulfillmentState})
	}
	if pack.CompletedAt != "" {
		timeline = append(timeline, map[string]string{"time": pack.CompletedAt, "event": "交易完成"})
	}

	chatExcerpt := make([]map[string]string, 0, len(pack.Messages))
	for _, m := range pack.Messages {
		chatExcerpt = append(chatExcerpt, map[string]string{
			"time":      m.CreatedAt,
			"direction": m.Direction,
			"sender":    m.Sender,
			"content":   m.Content,
		})
	}

	var maskedContent *string
	if strings.TrimSpace(pack.DeliveredContent) != "" {
		m := maskCardContent(pack.DeliveredContent)
		maskedContent = &m
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"order_id":                 id,
		"order_no":                 pack.OrderNo,
		"channel":                  pack.Channel,
		"generated_at":             db.FormatUTCTime(pack.GeneratedAt),
		"buyer_id":                 pack.BuyerNick,
		"buyer_nick":               pack.BuyerNick,
		"item_title":               pack.ItemTitle,
		"amount_cny":               pack.AmountCNY,
		"paid_at":                  nullStrPtr(pack.PaidAt),
		"shipped_at":               nullStrPtr(pack.ShippedAt),
		"fulfillment_status":       pack.FulfillmentState,
		"fulfillment_mode":         nullStrPtr(pack.FulfillmentMode),
		"delivered_content_masked": maskedContent,
		"warranty_type":            pack.WarrantyType,
		"warranty_statement":       fulfillment.WarrantyDescription(pack.WarrantyType),
		"timeline":                 timeline,
		"chat_excerpt":             chatExcerpt,
		"markdown_summary":         pack.MarkdownSummary,
	})
}

func (s *Server) handleRefreshOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	ctx := r.Context()

	var (
		accountID  int64
		orderNo    string
		source     string
		channel    string
		isHistInt  int
		prevStatus string
	)
	qErr := s.Store.Reader().QueryRowContext(ctx, `
		SELECT account_id, order_no, COALESCE(source, 'poll'), COALESCE(NULLIF(channel, ''), 'xianyu'), COALESCE(is_history, 0), COALESCE(status, '')
		FROM orders WHERE id = ?
	`, id).Scan(&accountID, &orderNo, &source, &channel, &isHistInt, &prevStatus)
	if errors.Is(qErr, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if qErr != nil {
		writeInternalError(w, r, "api", qErr)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(channel), "xianyu") {
		writeError(w, http.StatusBadRequest, "仅闲鱼订单支持从平台刷新状态")
		return
	}

	cookie, cErr := s.getAccountCookie(ctx, accountID)
	if cErr != nil {
		writeError(w, http.StatusBadRequest, "获取账号登录态失败："+cErr.Error())
		return
	}

	var mtopOpts *xianyu.MTOPOptions
	if s.ConnMgr != nil && s.ConnMgr.MTOPOpts != nil {
		cp := *s.ConnMgr.MTOPOpts
		cp.OnCookieUpdate = xianyu.MakeCookieUpdater(s.Store, accountID)
		cp.RiskGuard = s.RiskGuard
		cp.AccountDBID = accountID
		mtopOpts = &cp
	} else {
		mtopOpts = &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accountID),
			RiskGuard:      s.RiskGuard,
			AccountDBID:    accountID,
		}
	}

	det := xianyu.FetchOrderDetail(ctx, cookie, orderNo, mtopOpts)
	if det == nil || !det.Success {
		msg := "从闲鱼查询订单详情失败"
		if det != nil && strings.TrimSpace(det.Message) != "" {
			msg = det.Message
		}
		writeError(w, http.StatusBadGateway, msg)
		return
	}

	ord, _, uErr := xianyu.UpsertSyncedOrder(ctx, s.Store, accountID, det.OrderNode, source, isHistInt != 0)
	if uErr != nil {
		writeInternalError(w, r, "api", uErr)
		return
	}
	status := ""
	if ord != nil {
		status = ord.Status
		if !ord.IsHistory && strings.EqualFold(ord.Status, "refunding") && !strings.EqualFold(prevStatus, "refunding") {
			var refundNotifyFn func(context.Context, string, string, string) error
			if s.NotifySvc != nil {
				refundNotifyFn = func(nCtx context.Context, event, title, markdown string) error {
					c, cancel := context.WithTimeout(context.WithoutCancel(nCtx), 15*time.Second)
					defer cancel()
					ok, detail := s.NotifySvc.Send(c, event, title, markdown, false)
					if !ok && !strings.Contains(detail, "未配置") && !strings.Contains(detail, "未勾选推送") && !strings.Contains(detail, "未启用") && !strings.Contains(detail, "冷却期") {
						return fmt.Errorf("通知推送失败: %s", detail)
					}
					return nil
				}
			}
			if _, pErr := fulfillment.PushRefundingEvidencePack(ctx, s.Store, refundNotifyFn, ord.ID, actorFromRequest(r)); pErr != nil {
				slog.Warn("push refunding evidence pack on order refresh failed", "order_id", ord.ID, "order_no", ord.OrderNo, "err", pErr)
			}
		}
	}
	s.EmitEvent("order.updated", map[string]any{
		"order_id": id,
		"order_no": orderNo,
		"status":   status,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": status,
		"raw": map[string]any{
			"status_text":    det.StatusText,
			"is_completed":   det.IsCompleted,
			"refund_time":    det.RefundTime,
			"closed_time":    det.ClosedTime,
			"completed_time": det.CompletedTime,
		},
	})
}
