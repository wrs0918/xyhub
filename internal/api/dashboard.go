package api

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/wrs0918/xyhub/internal/xianyu"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

	var totalAccounts, onlineAccounts int
	_ = s.Store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN ws_connected = 1 THEN 1 ELSE 0 END), 0)
		FROM accounts
		WHERE seller_type != 'channel'
	`).Scan(&totalAccounts, &onlineAccounts)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"automation":      autoEnabled,
		"online_accounts": onlineAccounts,
		"total_accounts":  totalAccounts,
	})
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

	var accountsTotal, onlineAccounts int
	_ = s.Store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN ws_connected = 1 THEN 1 ELSE 0 END), 0)
		FROM accounts
		WHERE seller_type != 'channel'
	`).Scan(&accountsTotal, &onlineAccounts)

	var itemsOnline, itemsAuditing, itemsOffline int
	_ = s.Store.DB.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN status = 'online' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'auditing' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'offline' THEN 1 ELSE 0 END), 0)
		FROM platform_items
		WHERE status != 'deleted'
	`).Scan(&itemsOnline, &itemsAuditing, &itemsOffline)

	var drafts int
	_ = s.Store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM listings WHERE is_preset = 0 AND status IN ('draft', 'approved')
	`).Scan(&drafts)

	var ordersTotal, ordersPending int
	_ = s.Store.DB.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN LOWER(status) IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款') THEN 1 ELSE 0 END), 0)
		FROM orders
	`).Scan(&ordersTotal, &ordersPending)

	// Single GROUP BY SQL query for low-stock products (ZERO N+1!)
	type lowStockRow struct {
		ID             int64  `json:"id"`
		SKUCode        string `json:"sku_code"`
		Name           string `json:"name"`
		StockAvailable int    `json:"stock_available"`
		Available      int    `json:"available"`
		LowStockAlert  int    `json:"low_stock_alert"`
		Alert          int    `json:"alert"`
	}
	lowStock := []lowStockRow{}
	stockRows, err := s.Store.DB.QueryContext(ctx, `
		SELECT p.id, p.sku_code, p.name, p.low_stock_alert,
		       COALESCE(SUM(CASE WHEN i.id IS NOT NULL AND i.consumed_at IS NULL THEN 1 ELSE 0 END), 0) AS avail
		FROM products p
		LEFT JOIN inventory_items i ON i.product_id = p.id
		WHERE p.active = 1 AND LOWER(p.delivery_mode) = 'stock'
		GROUP BY p.id, p.sku_code, p.name, p.low_stock_alert
		HAVING avail <= p.low_stock_alert
		ORDER BY avail ASC, p.id ASC
	`)
	if err == nil {
		defer stockRows.Close()
		for stockRows.Next() {
			var row lowStockRow
			if scanErr := stockRows.Scan(&row.ID, &row.SKUCode, &row.Name, &row.LowStockAlert, &row.StockAvailable); scanErr == nil {
				row.Available = row.StockAvailable
				row.Alert = row.LowStockAlert
				lowStock = append(lowStock, row)
			}
		}
	}

	// Recent audit logs
	type auditEntry struct {
		ID        int64  `json:"id"`
		Actor     string `json:"actor"`
		Action    string `json:"action"`
		Detail    string `json:"detail"`
		CreatedAt string `json:"created_at"`
	}
	recentAudits := []auditEntry{}
	auditRows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, actor, action, detail, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT 10
	`)
	if err == nil {
		defer auditRows.Close()
		for auditRows.Next() {
			var a auditEntry
			if scanErr := auditRows.Scan(&a.ID, &a.Actor, &a.Action, &a.Detail, &a.CreatedAt); scanErr == nil {
				recentAudits = append(recentAudits, a)
			}
		}
	}

	// Suppliers summary
	type supSummary struct {
		ID         int64          `json:"id"`
		Name       string         `json:"name"`
		Adapter    string         `json:"adapter"`
		Enabled    bool           `json:"enabled"`
		LastStatus string         `json:"last_status"`
		LastError  *string        `json:"last_error"`
		Balance    map[string]any `json:"balance"`
	}
	supList := []supSummary{}
	supRows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, name, adapter, enabled, last_status, last_error, last_balance, balance_currency, last_checked_at
		FROM suppliers
		ORDER BY id ASC
	`)
	if err == nil {
		defer supRows.Close()
		for supRows.Next() {
			var (
				ss         supSummary
				lastErr    sql.NullString
				lastBal    sql.NullFloat64
				balCurr    sql.NullString
				lastChk    sql.NullString
			)
			if scanErr := supRows.Scan(&ss.ID, &ss.Name, &ss.Adapter, &ss.Enabled, &ss.LastStatus, &lastErr, &lastBal, &balCurr, &lastChk); scanErr == nil {
				if lastErr.Valid && lastErr.String != "" {
					v := lastErr.String
					ss.LastError = &v
				}
				if lastBal.Valid {
					curr := "USD"
					if balCurr.Valid && balCurr.String != "" {
						curr = balCurr.String
					}
					var chkPtr *string
					if lastChk.Valid && lastChk.String != "" {
						v := lastChk.String
						chkPtr = &v
					}
					ss.Balance = map[string]any{
						"amount":     lastBal.Float64,
						"currency":   curr,
						"checked_at": chkPtr,
					}
				}
				supList = append(supList, ss)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"automation_enabled": autoEnabled,
		"accounts":           accountsTotal,
		"online_accounts":    onlineAccounts,
		"items_online":       itemsOnline,
		"items_auditing":     itemsAuditing,
		"items_offline":      itemsOffline,
		"drafts":             drafts,
		"orders_total":       ordersTotal,
		"orders_pending":     ordersPending,
		"low_stock_products": lowStock,
		"recent_audits":      recentAudits,
		"suppliers":          supList,
	})
}

func (s *Server) handleSyncTouch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "triggered": []int64{}})
		return
	}
	defer rows.Close()

	now := time.Now()
	triggered := []int64{}
	s.touchMu.Lock()
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			continue
		}
		if last, ok := s.lastTouchAt[id]; ok && now.Sub(last) < 90*time.Second {
			continue
		}
		s.lastTouchAt[id] = now
		triggered = append(triggered, id)
	}
	s.touchMu.Unlock()

	for _, id := range triggered {
		accID := id
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			_, _ = xianyu.SyncAccountItems(bgCtx, s.Store, s.RiskGuard, accID, "all", 2, nil)
		}()
		s.TriggerIncrementalChatSync(accID)
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			if cookie, err := s.getAccountCookie(bgCtx, accID); err == nil {
				pageRes := xianyu.ListSellerOrders(bgCtx, cookie, 1, 20, nil, &xianyu.MTOPOptions{
					OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
				})
				for _, node := range pageRes.Orders {
					_, _, _ = xianyu.UpsertSyncedOrder(bgCtx, s.Store, accID, node, "live", false)
				}
			}
		}()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"triggered": triggered,
	})
}
