package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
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

func (s *Server) handleDeleteInventoryItem(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的库存 ID")
		return
	}
	ctx := r.Context()
	var prodID int64
	_ = s.Store.Reader().QueryRowContext(ctx, `SELECT product_id FROM inventory_items WHERE id = ?`, id).Scan(&prodID)

	res, err := s.Store.DB.ExecContext(ctx, `DELETE FROM inventory_items WHERE id = ?`, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "库存项不存在")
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
	Quantity          int      `json:"quantity"`
	AmountCNY         float64  `json:"amount_cny"`
	Amount            float64  `json:"amount"`
	CostCNY           *float64 `json:"cost_cny,omitempty"`
	SupplierID        *int64   `json:"supplier_id,omitempty"`
	UpstreamOrderID   *string  `json:"upstream_order_id,omitempty"`
	Status            string   `json:"status"`
	OrderCreatedAt    *string  `json:"order_created_at"`
	PaidAt            *string  `json:"paid_at"`
	ShippedAt         *string  `json:"shipped_at"`
	CompletedAt       *string  `json:"completed_at"`
	RatedAt           *string  `json:"rated_at"`
	FulfillmentStatus string   `json:"fulfillment_status"`
	FulfillmentMode   *string  `json:"fulfillment_mode"`
	FulfillmentError  *string  `json:"fulfillment_error"`
	DeliveredPreview  *string  `json:"delivered_preview"`
}

const orderSelectColumns = `
	SELECT o.id, o.order_no, o.account_id, o.product_id, COALESCE(NULLIF(o.channel, ''), 'xianyu'),
	       o.item_id, o.buyer_id, o.buyer_nick, o.conversation_id, o.item_title, o.item_image, COALESCE(o.sku_spec, ''), o.quantity,
	       o.amount, o.status, o.order_created_at, o.paid_at, o.shipped_at, o.completed_at, o.rated_at,
	       COALESCE(f.status, 'pending'), f.mode, f.error, f.delivered_content,
	       f.cost_cny, f.supplier_id, f.external_order_id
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
		fMode          sql.NullString
		fErr           sql.NullString
		fDeliv         sql.NullString
		fCostCNY       sql.NullFloat64
		fSupplierID    sql.NullInt64
		fExtOrderID    sql.NullString
	)
	if err := s.Scan(
		&d.ID, &d.OrderNo, &d.AccountID, &prodID, &d.Channel,
		&d.PlatformItemID, &d.BuyerID, &d.BuyerNick, &d.ConversationID, &d.ItemTitle, &d.ItemImage, &d.SKUSpec, &d.Quantity,
		&d.Amount, &d.Status, &orderCreatedAt, &paidAt, &shipAt, &completedAt, &ratedAt,
		&d.FulfillmentStatus, &fMode, &fErr, &fDeliv,
		&fCostCNY, &fSupplierID, &fExtOrderID,
	); err != nil {
		return d, err
	}
	if d.Quantity < 1 {
		d.Quantity = 1
	}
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
	d.FulfillmentMode = nullStrPtr(fMode.String)
	d.FulfillmentError = nullStrPtr(fErr.String)
	if fDeliv.Valid && strings.TrimSpace(fDeliv.String) != "" {
		preview := maskCardContent(fDeliv.String)
		d.DeliveredPreview = &preview
	}
	return d, nil
}

func (s *Server) handleOrdersSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT LOWER(status), CASE WHEN rated_at IS NULL THEN 0 ELSE 1 END, COUNT(*)
		FROM orders
		GROUP BY LOWER(status), CASE WHEN rated_at IS NULL THEN 0 ELSE 1 END
	`)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	summary := map[string]int{
		"all":          0,
		"pending_pay":  0,
		"paid":         0,
		"shipped":      0,
		"pending_rate": 0,
		"completed":    0,
		"refunded":     0,
		"closed":       0,
	}
	for rows.Next() {
		var st string
		var rated int
		var cnt int
		if rows.Scan(&st, &rated, &cnt) != nil {
			continue
		}
		summary["all"] += cnt
		switch st {
		case "pending_pay", "pending_payment", "unpaid", "待付款":
			summary["pending_pay"] += cnt
		case "paid", "pending_ship", "待发货", "已付款", "买家已付款":
			summary["paid"] += cnt
		case "shipped", "已发货":
			summary["shipped"] += cnt
		case "pending_rate":
			summary["pending_rate"] += cnt
			summary["completed"] += cnt
		case "completed", "交易成功":
			summary["completed"] += cnt
			if rated == 0 {
				summary["pending_rate"] += cnt
			}
		case "refunded", "refunding", "已退款", "退款中":
			summary["refunded"] += cnt
		case "closed", "已关闭", "交易关闭":
			summary["closed"] += cnt
		}
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accID := parseQueryInt64Ptr(r, "account_id")
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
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
		if strings.EqualFold(status, "refunded") {
			conds = append(conds, "LOWER(o.status) IN ('refunded', 'refunding')")
		} else if strings.EqualFold(status, "pending_rate") {
			conds = append(conds, "(LOWER(o.status) = 'pending_rate' OR (LOWER(o.status) IN ('completed', '交易成功') AND o.rated_at IS NULL))")
		} else if strings.EqualFold(status, "pending_pay") {
			conds = append(conds, "LOWER(o.status) IN ('pending_pay', 'pending_payment', 'unpaid', '待付款')")
		} else {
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
	args = append(args, limit)

	rows, err := s.Store.DB.QueryContext(ctx, orderSelectColumns+`
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY COALESCE(o.order_created_at, o.paid_at, o.created_at) DESC, o.id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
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
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的订单 ID")
		return
	}
	d, err := scanOrderDTO(s.Store.DB.QueryRowContext(r.Context(), orderSelectColumns+` WHERE o.id = ?`, id))
	if err == sql.ErrNoRows {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d)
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
	rows, err := s.Store.DB.QueryContext(ctx, query, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var supIDs []int64
	for rows.Next() {
		var sid int64
		if rows.Scan(&sid) == nil {
			supIDs = append(supIDs, sid)
		}
	}
	_ = rows.Close()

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
	rows, err := s.Store.DB.QueryContext(ctx, query, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var accountIDs []int64
	for rows.Next() {
		var accID int64
		if rows.Scan(&accID) == nil {
			accountIDs = append(accountIDs, accID)
		}
	}
	_ = rows.Close()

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
					if _, fErr := s.FulfillSvc.Fulfill(ctx, ord.ID, fulfillment.FulfillOptions{}); fErr == nil {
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
		if rows, err := s.Store.DB.QueryContext(r.Context(), `
			SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
		`); err == nil {
			for rows.Next() {
				var accID int64
				if rows.Scan(&accID) == nil {
					targetIDs = append(targetIDs, accID)
				}
			}
			_ = rows.Close()
		}
	}

	if len(targetIDs) > 0 {
		go func(ids []int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			for _, accID := range ids {
				_, _, _, _ = xianyu.SyncAccountSellerOrders(bgCtx, s.Store, s.ConnMgr, s.RiskGuard, accID, true, nil)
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
		var (
			ord     db.Order
			prodID  sql.NullInt64
			channel sql.NullString
			skuSpec string
		)
		err := s.Store.DB.QueryRowContext(ctx, `
			SELECT id, account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick,
			       conversation_id, amount, quantity, status, COALESCE(NULLIF(channel, ''), 'xianyu'), COALESCE(sku_spec, '')
			FROM orders WHERE id = ?
		`, id).Scan(
			&ord.ID, &ord.AccountID, &ord.OrderNo, &prodID, &ord.ItemID, &ord.ItemTitle,
			&ord.BuyerID, &ord.BuyerNick, &ord.ConversationID, &ord.Amount, &ord.Quantity, &ord.Status, &channel, &skuSpec,
		)
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, "订单不存在")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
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
			_ = s.Store.DB.QueryRowContext(ctx, `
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
			_ = s.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND consumed_at IS NULL AND `+db.StockUnexpiredCond, prod.ID, nowStr).Scan(&avail)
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
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.Store.LogAudit(r.Context(), actorFromRequest(r), "order.fulfill", fmt.Sprintf("手动触发订单 #%d 发货 (%s)", id, rec.Status))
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
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET status = 'shipped', shipped_at = COALESCE(shipped_at, ?), updated_at = ? WHERE id = ?`, nowStr, nowStr, id)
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
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET rated_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, id)
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "order.rate", fmt.Sprintf("评价订单 #%d (%s)", id, orderNo))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"rated_at": nowStr,
		"message":  res.Message,
	})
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
		"delivered_content_masked": maskedContent,
		"warranty_type":            pack.WarrantyType,
		"timeline":                 timeline,
		"chat_excerpt":             chatExcerpt,
		"markdown_summary":         pack.MarkdownSummary,
	})
}
