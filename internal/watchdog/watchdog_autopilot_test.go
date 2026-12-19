package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestWatchdog_OOSDebounceTwoStrikesAndResetOnHealthy(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	var inStock atomic.Bool
	inStock.Store(false)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if inStock.Load() {
			_, _ = w.Write([]byte(`{"id":"sku-flap","name":"Flap","price":2.0,"stock":10,"inStock":true}`))
		} else {
			_, _ = w.Write([]byte(`{"id":"sku-flap","name":"Flap","price":2.0,"stock":0,"inStock":false}`))
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP', 'generic_http', ?, 'sk_db', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL, nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-FLAP', 'Flap', 39.9, 'supplier', ?, 'sku-flap', 1, 5, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, ?, 'item-flap', 'Flap', 39.9, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	repriceCalls := 0
	notifyCalls := 0
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repriceCalls++
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyCalls++
			return nil
		},
	}

	// Pass 1 (OOS #1): must debounce (NO reprice, NO notify)
	rep1, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if !rep1.Results[0].Debounced || repriceCalls != 0 || notifyCalls != 0 {
		t.Fatalf("expected pass 1 debounced, got rep=%+v reprice=%d notify=%d", rep1.Results[0], repriceCalls, notifyCalls)
	}

	// Pass 2 (transient recovery): must reset oos_streak back to 0
	inStock.Store(true)
	if _, err := wd.RunOnce(ctx); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	var streak int
	_ = store.DB.QueryRowContext(ctx, `SELECT oos_streak FROM products WHERE id = ?`, prodID).Scan(&streak)
	if streak != 0 {
		t.Fatalf("expected oos_streak reset to 0 after healthy probe, got %d", streak)
	}

	// Pass 3 (OOS #1 again): still debounced!
	inStock.Store(false)
	rep3, _ := wd.RunOnce(ctx)
	if !rep3.Results[0].Debounced || repriceCalls != 0 {
		t.Fatalf("expected pass 3 debounced after reset, got rep=%+v reprice=%d", rep3.Results[0], repriceCalls)
	}

	// Pass 4 (OOS #2 consecutive): NOW triggers 999 hike protection & notify!
	rep4, _ := wd.RunOnce(ctx)
	if rep4.Results[0].Debounced || rep4.PriceProtected != 1 || repriceCalls != 1 || notifyCalls != 1 {
		t.Fatalf("expected pass 4 to trigger price_hike, got rep=%+v reprice=%d notify=%d", rep4.Results[0], repriceCalls, notifyCalls)
	}
}

func TestWatchdog_CostDropAnomalyAndCooldownLock(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/products/sku-drop":
			// 1.0 USD * 7.0 = 7.0 CNY vs ref 20.0 CNY -> 65% drop (>40% guard!)
			_, _ = w.Write([]byte(`{"id":"sku-drop","name":"Drop","price":1.0,"stock":20,"inStock":true}`))
		case "/products/sku-cool-non-emerg":
			// 3.5 USD * 7.0 = 24.5 CNY (> max_cost 20, but sell 39.9 - min_profit 5 = 34.9 >= 24.5 -> NOT emergency loss)
			_, _ = w.Write([]byte(`{"id":"sku-cool-non-emerg","name":"Cool","price":3.5,"stock":20,"inStock":true}`))
		case "/products/sku-cool-emerg":
			// 5.5 USD * 7.0 = 38.5 CNY (sell 39.9 - min_profit 5 = 34.9 < 38.5 -> EMERGENCY loss bypass!)
			_, _ = w.Write([]byte(`{"id":"sku-cool-emerg","name":"Emerg","price":5.5,"stock":20,"inStock":true}`))
		}
	}))
	defer srv.Close()

	nowUTC := time.Now().UTC()
	nowStr := db.FormatUTCTime(nowUTC)
	recentEdit := db.FormatUTCTime(nowUTC.Add(-2 * 24 * time.Hour))

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP', 'generic_http', ?, 'sk_cd', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL, nowStr, nowStr)
	supID, _ := res.LastInsertId()

	// Product 1: cost drop anomaly
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, price_ref_cost_cny, cost_drop_guard_pct, active, oos_strategy, created_at, updated_at)
		VALUES ('P-DROP', 'Drop', 39.9, 'supplier', ?, 'sku-drop', 1, 5, 20.0, 40, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodDrop, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at) VALUES (?, ?, 'it-drop', 'Drop', 39.9, 'online', ?, ?)`, accID, prodDrop, nowStr, nowStr)

	// Product 2: non-emergency cost rise within 7d cooldown -> skipped!
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, price_ref_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-COOL', 'Cool', 39.9, 'supplier', ?, 'sku-cool-non-emerg', 1, 5, 20.0, 18.0, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodCool, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, last_core_edit_at, created_at, updated_at) VALUES (?, ?, 'it-cool', 'Cool', 39.9, 'online', ?, ?, ?)`, accID, prodCool, recentEdit, nowStr, nowStr)

	// Product 3: emergency loss within 7d cooldown -> bypasses cooldown!
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, price_ref_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-EMERG', 'Emerg', 39.9, 'supplier', ?, 'sku-cool-emerg', 1, 5, 20.0, 26.0, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodEmerg, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, last_core_edit_at, created_at, updated_at) VALUES (?, ?, 'it-emerg', 'Emerg', 39.9, 'online', ?, ?, ?)`, accID, prodEmerg, recentEdit, nowStr, nowStr)

	repriced := map[string]float64{}
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repriced[item.ItemID] = newPriceCNY
			return nil
		},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if rep.CostDropBlocked != 1 {
		t.Fatalf("expected CostDropBlocked=1, got %+v", rep)
	}
	if _, called := repriced["it-drop"]; called {
		t.Fatalf("cost drop anomaly must not trigger repricing")
	}
	if _, called := repriced["it-cool"]; called {
		t.Fatalf("non-emergency cost rise inside 7d cooldown must be skipped")
	}
	if _, called := repriced["it-emerg"]; !called {
		t.Fatalf("emergency loss breaching profit floor must bypass 7d cooldown")
	}
}

func TestWatchdog_RefundRateBreakerShelvesWithoutOOSMarker(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowUTC := time.Now().UTC()
	nowStr := db.FormatUTCTime(nowUTC)
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, refund_breaker_rate, active, created_at, updated_at)
		VALUES ('P-BAD', 'BadTrial', 29.9, 'stock', 0.20, 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, ?, 'item-bad', 'BadTrial', 29.9, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	// 4 recent orders across xianyu + sellauth: 1 refunded => 25% >= 20% breaker!
	for i, st := range []struct {
		no, ch, status string
	}{
		{"o1", "xianyu", "completed"},
		{"o2", "xianyu", "completed"},
		{"o3", "sellauth", "completed"},
		{"o4", "sellauth", "refunded"},
	} {
		_ = i
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, channel, amount, status, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, 29.9, ?, 0, ?, ?, ?)
		`, accID, st.no, prodID, st.ch, st.status, nowStr, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert order %s: %v", st.no, err)
		}
	}

	var downshelved []string
	var notified int
	wd := &Watchdog{
		Store: store,
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelved = append(downshelved, item.ItemID)
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notified++
			return nil
		},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if rep.RefundBroken != 1 || len(downshelved) != 1 || downshelved[0] != "item-bad" || notified != 1 {
		t.Fatalf("expected refund breaker downshelf, got rep=%+v down=%v notified=%d", rep, downshelved, notified)
	}

	var status string
	var oosDown int
	_ = store.DB.QueryRowContext(ctx, `SELECT status, COALESCE(oos_downshelved, 0) FROM platform_items WHERE item_id = 'item-bad'`).Scan(&status, &oosDown)
	if status != "offline" || oosDown != 0 {
		t.Fatalf("refund-broken item must be offline with oos_downshelved=0, got status=%s oos_downshelved=%d", status, oosDown)
	}
}
