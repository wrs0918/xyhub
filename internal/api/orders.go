package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

func (s *Server) handleListInventory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	prodID := parseQueryInt64Ptr(r, "product_id")
	consumed := parseQueryBoolPtr(r, "consumed")

	// Counts per product_id (available)
	counts := map[string]int{}
	cRows, err := s.Store.DB.QueryContext(ctx, `
		SELECT product_id, COUNT(*) FROM inventory_items WHERE consumed_at IS NULL GROUP BY product_id
	`)
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var pid int64
			var cnt int
			if cRows.Scan(&pid, &cnt) == nil {
				counts[fmt.Sprintf("%d", pid)] = cnt
			}
		}
	}

	conds := []string{"1=1"}
	args := []any{}
	if prodID != nil {
		conds = append(conds, "product_id = ?")
		args = append(args, *prodID)
	}
	if consumed != nil {
		if *consumed {
			conds = append(conds, "consumed_at IS NOT NULL")
		} else {
			conds = append(conds, "consumed_at IS NULL")
		}
	}

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, product_id, content, order_no, created_at, consumed_at
		FROM inventory_items
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id DESC
		LIMIT 500
	`, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()

	type invDTO struct {
		ID            int64   `json:"id"`
		ProductID     int64   `json:"product_id"`
		ContentMasked string  `json:"content_masked"`
		Consumed      bool    `json:"consumed"`
		OrderNo       *string `json:"order_no"`
		CreatedAt     string  `json:"created_at"`
		ConsumedAt    *string `json:"consumed_at"`
	}
	items := []invDTO{}
	for rows.Next() {
		var (
			it         invDTO
			content    string
			orderNo    sql.NullString
			consumedAt sql.NullString
		)
		if err := rows.Scan(&it.ID, &it.ProductID, &content, &orderNo, &it.CreatedAt, &consumedAt); err != nil {
			continue
		}
		it.ContentMasked = maskCardContent(content)
		it.Consumed = consumedAt.Valid && strings.TrimSpace(consumedAt.String) != ""
		it.OrderNo = nullStrPtr(orderNo.String)
		it.ConsumedAt = nullStrPtr(consumedAt.String)
		items = append(items, it)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"counts": counts,
		"items":  items,
	})
}

func (s *Server) handleImportInventory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProductID int64    `json:"product_id"`
		Lines     []string `json:"lines"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if body.ProductID <= 0 {
		writeError(w, http.StatusBadRequest, "product_id 必填")
		return
	}

	ctx := r.Context()
	var exists int
	if err := s.Store.DB.QueryRowContext(ctx, `SELECT 1 FROM products WHERE id = ?`, body.ProductID).Scan(&exists); err != nil {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	added := 0
	skipped := 0
	for _, raw := range body.Lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		sum := sha256.Sum256([]byte(line))
		hash := hex.EncodeToString(sum[:])

		var dup int
		if err := s.Store.DB.QueryRowContext(ctx, `SELECT 1 FROM inventory_items WHERE product_id = ? AND content_hash = ? LIMIT 1`, body.ProductID, hash).Scan(&dup); err == nil {
			skipped++
			continue
		}
		_, err := s.Store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, order_no, created_at)
			VALUES (?, ?, ?, '', ?)
		`, body.ProductID, line, hash, nowStr)
		if err == nil {
			added++
		}
	}

	var avail int
	_ = s.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND consumed_at IS NULL`, body.ProductID).Scan(&avail)
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "inventory.import", fmt.Sprintf("商品 #%d 入库 %d 条（跳过重复 %d）", body.ProductID, added, skipped))

	writeJSON(w, http.StatusOK, map[string]any{
		"added":              added,
		"skipped_duplicates": skipped,
		"available":          avail,
	})
}

func (s *Server) handleDeleteInventoryItem(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的库存 ID")
		return
	}
	res, err := s.Store.DB.ExecContext(r.Context(), `DELETE FROM inventory_items WHERE id = ?`, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "库存项不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --------------------------------------------------------------------------- Orders

type orderDTO struct {
	ID                int64   `json:"id"`
	OrderNo           string  `json:"order_no"`
	AccountID         int64   `json:"account_id"`
	ProductID         *int64  `json:"product_id"`
	Channel           string  `json:"channel"`
	PlatformItemID    string  `json:"platform_item_id,omitempty"`
	BuyerID           string  `json:"buyer_id"`
	BuyerNick         string  `json:"buyer_nick,omitempty"`
	ConversationID    string  `json:"conversation_id"`
	ItemTitle         string  `json:"item_title"`
	ItemImage         string  `json:"item_image,omitempty"`
	Quantity          int     `json:"quantity"`
	AmountCNY         float64 `json:"amount_cny"`
	Amount            float64 `json:"amount"`
	Status            string  `json:"status"`
	OrderCreatedAt    *string `json:"order_created_at"`
	PaidAt            *string `json:"paid_at"`
	ShippedAt         *string `json:"shipped_at"`
	CompletedAt       *string `json:"completed_at"`
	RatedAt           *string `json:"rated_at"`
	FulfillmentStatus string  `json:"fulfillment_status"`
	FulfillmentMode   *string `json:"fulfillment_mode"`
	FulfillmentError  *string `json:"fulfillment_error"`
	DeliveredPreview  *string `json:"delivered_preview"`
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
		conds = append(conds, "(o.order_no LIKE ? OR o.item_title LIKE ? OR o.buyer_id LIKE ? OR o.buyer_nick LIKE ?)")
		args = append(args, like, like, like, like)
	}
	args = append(args, limit)

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT o.id, o.order_no, o.account_id, o.product_id, COALESCE(NULLIF(o.channel, ''), 'xianyu'),
		       o.item_id, o.buyer_id, o.buyer_nick, o.conversation_id, o.item_title, o.item_image, o.quantity,
		       o.amount, o.status, o.order_created_at, o.paid_at, o.shipped_at, o.completed_at, o.rated_at,
		       COALESCE(f.status, 'pending'), f.mode, f.error, f.delivered_content
		FROM orders o
		LEFT JOIN fulfillments f ON f.order_id = o.id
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
		)
		if err := rows.Scan(
			&d.ID, &d.OrderNo, &d.AccountID, &prodID, &d.Channel,
			&d.PlatformItemID, &d.BuyerID, &d.BuyerNick, &d.ConversationID, &d.ItemTitle, &d.ItemImage, &d.Quantity,
			&d.Amount, &d.Status, &orderCreatedAt, &paidAt, &shipAt, &completedAt, &ratedAt,
			&d.FulfillmentStatus, &fMode, &fErr, &fDeliv,
		); err != nil {
			continue
		}
		d.AmountCNY = d.Amount
		if prodID.Valid {
			v := prodID.Int64
			d.ProductID = &v
		}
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
	)
	err = s.Store.DB.QueryRowContext(r.Context(), `
		SELECT o.id, o.order_no, o.account_id, o.product_id, COALESCE(NULLIF(o.channel, ''), 'xianyu'),
		       o.item_id, o.buyer_id, o.buyer_nick, o.conversation_id, o.item_title, o.item_image, o.quantity,
		       o.amount, o.status, o.order_created_at, o.paid_at, o.shipped_at, o.completed_at, o.rated_at,
		       COALESCE(f.status, 'pending'), f.mode, f.error, f.delivered_content
		FROM orders o
		LEFT JOIN fulfillments f ON f.order_id = o.id
		WHERE o.id = ?
	`, id).Scan(
		&d.ID, &d.OrderNo, &d.AccountID, &prodID, &d.Channel,
		&d.PlatformItemID, &d.BuyerID, &d.BuyerNick, &d.ConversationID, &d.ItemTitle, &d.ItemImage, &d.Quantity,
		&d.Amount, &d.Status, &orderCreatedAt, &paidAt, &shipAt, &completedAt, &ratedAt,
		&d.FulfillmentStatus, &fMode, &fErr, &fDeliv,
	)
	if err == sql.ErrNoRows {
		writeError(w, http.StatusNotFound, "订单不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	d.AmountCNY = d.Amount
	if prodID.Valid {
		v := prodID.Int64
		d.ProductID = &v
	}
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
	writeJSON(w, http.StatusOK, d)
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
		)
		err := s.Store.DB.QueryRowContext(ctx, `
			SELECT id, account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick,
			       conversation_id, amount, quantity, status, COALESCE(NULLIF(channel, ''), 'xianyu')
			FROM orders WHERE id = ?
		`, id).Scan(
			&ord.ID, &ord.AccountID, &ord.OrderNo, &prodID, &ord.ItemID, &ord.ItemTitle,
			&ord.BuyerID, &ord.BuyerNick, &ord.ConversationID, &ord.Amount, &ord.Quantity, &ord.Status, &channel,
		)
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, "订单不存在")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		ord.Channel = channel.String
		if prodID.Valid {
			v := prodID.Int64
			ord.ProductID = &v
		} else {
			ord.ProductID = xianyu.MatchProductIDForItem(ctx, s.Store, ord.AccountID, ord.ItemID, ord.ItemTitle)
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
			_ = s.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND consumed_at IS NULL`, prod.ID).Scan(&avail)
			preview["stock_available"] = avail
			preview["rendered_preview"] = fulfillment.RenderDeliveryTemplate(prod.DeliveryTemplate, "<卡密占位符>", &ord, prod)
			if avail <= 0 {
				ok = false
				msg = "试运行提示：本地卡密库存不足（可用 0）"
			}
		case "text":
			rendered := fulfillment.RenderDeliveryTemplate(prod.DeliveryTemplate, "", &ord, prod)
			preview["rendered_preview"] = rendered
			if strings.TrimSpace(rendered) == "" {
				ok = false
				msg = "试运行提示：固定话术渲染结果为空"
			}
		default:
			preview["rendered_preview"] = fulfillment.RenderDeliveryTemplate(prod.DeliveryTemplate, "<Webhook 响应内容>", &ord, prod)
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
