package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// --------------------------------------------------------------------------- Singleflight + Pre-marshaled JSON TTL Cache

type jsonCacheEntry struct {
	payload []byte
	expAt   time.Time
}

type sfCall struct {
	done    chan struct{}
	payload []byte
	err     error
}

type jsonTTLCache struct {
	mu       sync.RWMutex
	gen      uint64
	entries  map[string]jsonCacheEntry
	inflight map[string]*sfCall
}

func newJSONTTLCache() *jsonTTLCache {
	return &jsonTTLCache{
		entries:  make(map[string]jsonCacheEntry, 8),
		inflight: make(map[string]*sfCall, 4),
	}
}

func (c *jsonTTLCache) InvalidateAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.gen++
	clear(c.entries)
	c.mu.Unlock()
}

// GetOrCompute returns cached pre-marshaled JSON bytes if fresh; otherwise coalesces
// concurrent callers on the same key via singleflight so only 1 goroutine hits SQLite.
func (c *jsonTTLCache) GetOrCompute(key string, ttl time.Duration, compute func() (any, error)) ([]byte, error) {
	if c == nil {
		val, err := compute()
		if err != nil {
			return nil, err
		}
		return json.Marshal(val)
	}

	now := time.Now()
	c.mu.RLock()
	if ent, ok := c.entries[key]; ok && now.Before(ent.expAt) {
		c.mu.RUnlock()
		return ent.payload, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	if ent, ok := c.entries[key]; ok && time.Now().Before(ent.expAt) {
		c.mu.Unlock()
		return ent.payload, nil
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.payload, call.err
	}
	startGen := c.gen
	call := &sfCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	val, err := compute()
	var data []byte
	if err == nil {
		data, err = json.Marshal(val)
	}

	c.mu.Lock()
	call.payload = data
	call.err = err
	delete(c.inflight, key)
	// Only store if no write invalidation occurred while computing.
	if err == nil && c.gen == startGen {
		c.entries[key] = jsonCacheEntry{
			payload: data,
			expAt:   time.Now().Add(ttl),
		}
	}
	close(call.done)
	c.mu.Unlock()

	return data, err
}

func (s *Server) invalidateReadCache() {
	if s != nil && s.readCache != nil {
		s.readCache.InvalidateAll()
	}
}

func writeRawJSON(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// --------------------------------------------------------------------------- Health & Dashboard Handlers

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readCache.GetOrCompute("health", 1*time.Second, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

		var totalAccounts, onlineAccounts int
		_ = s.Store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(CASE WHEN ws_connected = 1 THEN 1 ELSE 0 END), 0)
			FROM accounts
			WHERE seller_type != 'channel'
		`).Scan(&totalAccounts, &onlineAccounts)

		return map[string]any{
			"status":          "ok",
			"automation":      autoEnabled,
			"online_accounts": onlineAccounts,
			"total_accounts":  totalAccounts,
		}, nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeRawJSON(w, http.StatusOK, raw)
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	raw, err := s.readCache.GetOrCompute("dashboard", 2*time.Second, func() (any, error) {
		return s.computeDashboardPayload()
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeRawJSON(w, http.StatusOK, raw)
}

func (s *Server) computeDashboardPayload() (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = db.EnsureStockOpsMigrations(ctx, s.Store.DB)
	rdb := s.Store.Reader()
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

	nowStr := db.FormatUTCTime(db.NowUTC())
	// Single consolidated scalar query for accounts, platform_items, drafts/cards, and orders.
	var (
		accountsTotal, onlineAccounts            int
		itemsOnline, itemsAuditing, itemsOffline int
		drafts, ordersTotal, ordersPending       int
	)
	_ = rdb.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM accounts WHERE seller_type != 'channel'),
			(SELECT COALESCE(SUM(CASE WHEN ws_connected = 1 THEN 1 ELSE 0 END), 0) FROM accounts WHERE seller_type != 'channel'),
			(SELECT COALESCE(SUM(CASE WHEN status = 'online' THEN 1 ELSE 0 END), 0) FROM platform_items WHERE status != 'deleted'),
			(SELECT COALESCE(SUM(CASE WHEN status = 'auditing' THEN 1 ELSE 0 END), 0) FROM platform_items WHERE status != 'deleted'),
			(SELECT COALESCE(SUM(CASE WHEN status = 'offline' THEN 1 ELSE 0 END), 0) FROM platform_items WHERE status != 'deleted'),
			(SELECT COUNT(*) FROM listings WHERE source_listing_id IS NULL AND (is_preset = 1 OR status IN ('preset', 'draft', 'approved'))),
			(SELECT COUNT(*) FROM orders),
			(SELECT COALESCE(SUM(CASE WHEN LOWER(status) IN ('paid', 'pending_ship', 'wait_ship', 'to_ship', 'wait_seller_send', '待发货', '已付款', '买家已付款', '等待卖家发货') THEN 1 ELSE 0 END), 0) FROM orders)
	`).Scan(
		&accountsTotal, &onlineAccounts,
		&itemsOnline, &itemsAuditing, &itemsOffline,
		&drafts, &ordersTotal, &ordersPending,
	)

	// Single GROUP BY SQL query for low-stock products (excludes expired cards!).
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
	if stockRows, err := rdb.QueryContext(ctx, `
		SELECT p.id, p.sku_code, p.name, p.low_stock_alert,
		       COALESCE(inv.avail, 0) AS avail
		FROM products p
		LEFT JOIN (
			SELECT product_id, COUNT(*) AS avail
			FROM inventory_items
			WHERE COALESCE(NULLIF(TRIM(status), ''), 'available') = 'available'
			  AND consumed_at IS NULL
			  AND `+db.StockUnexpiredCond+`
			GROUP BY product_id
		) inv ON inv.product_id = p.id
		WHERE p.active = 1 AND LOWER(p.delivery_mode) = 'stock'
		  AND COALESCE(inv.avail, 0) <= p.low_stock_alert
		ORDER BY avail ASC, p.id ASC
	`, nowStr); err == nil {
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
	if auditRows, err := rdb.QueryContext(ctx, `
		SELECT id, actor, action, detail, created_at
		FROM audit_logs
		ORDER BY id DESC
		LIMIT 10
	`); err == nil {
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
	if supRows, err := rdb.QueryContext(ctx, `
		SELECT id, name, adapter, enabled, last_status, last_error, last_balance, balance_currency, last_checked_at
		FROM suppliers
		ORDER BY id ASC
	`); err == nil {
		defer supRows.Close()
		for supRows.Next() {
			var (
				ss      supSummary
				lastErr sql.NullString
				lastBal sql.NullFloat64
				balCurr sql.NullString
				lastChk sql.NullString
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

	return map[string]any{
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
	}, nil
}

func (s *Server) handleSyncTouch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "triggered": []int64{}})
		return
	}

	var candidateIDs []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			candidateIDs = append(candidateIDs, id)
		}
	}
	_ = rows.Close()

	now := time.Now()
	triggered := []int64{}
	s.touchMu.Lock()
	for _, id := range candidateIDs {
		if last, ok := s.lastTouchAt[id]; ok && now.Sub(last) < 90*time.Second {
			continue
		}
		s.lastTouchAt[id] = now
		triggered = append(triggered, id)
	}
	s.touchMu.Unlock()

	for _, id := range triggered {
		accID := id
		s.TriggerIncrementalChatSync(accID)
		s.runTouchTask(func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			if _, err := xianyu.SyncAccountItems(bgCtx, s.Store, s.RiskGuard, accID, "all", 2, nil); err != nil {
				slog.Warn("touch sync account items failed", "account_id", accID, "err", err)
			}
		})
		s.runTouchTask(func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			if cookie, err := s.getAccountCookie(bgCtx, accID); err == nil {
				pageRes := xianyu.ListSellerOrders(bgCtx, cookie, 1, 20, nil, &xianyu.MTOPOptions{
					OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
				})
				for _, node := range pageRes.Orders {
					if _, _, uErr := xianyu.UpsertSyncedOrder(bgCtx, s.Store, accID, node, "live", false); uErr != nil {
						slog.Warn("touch upsert synced order failed", "account_id", accID, "order_no", node.OrderNo, "err", uErr)
					}
				}
			}
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"triggered": triggered,
	})
}

func (s *Server) runTouchTask(fn func()) {
	if s.touchSem == nil {
		go fn()
		return
	}
	select {
	case s.touchSem <- struct{}{}:
		go func() {
			defer func() { <-s.touchSem }()
			fn()
		}()
	default:
		// Skip when background sync workers are already saturated.
	}
}
