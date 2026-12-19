package watchdog

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestWatchdog_OOSAndCostBreachTriggersAutoDownshelf(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/products/sku-oos":
			_, _ = w.Write([]byte(`{"id":"sku-oos","name":"OOS Item","price":2.0,"stock":0,"inStock":false}`))
		case "/v1/products/sku-cost":
			// 10 USD * 7.0 = ¥70 > max_cost_cny ¥50
			_, _ = w.Write([]byte(`{"id":"sku-cost","name":"Expensive Item","price":10.0,"stock":20,"inStock":true}`))
		case "/v1/products/sku-ok":
			_, _ = w.Write([]byte(`{"id":"sku-ok","name":"Healthy Item","price":3.0,"stock":15,"inStock":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream', 'generic_http', ?, 'sk_watchdog_123', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")

	// Product 1: OOS + auto_downshelf_on_oos = 1
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, created_at, updated_at)
		VALUES ('P-OOS', 'OOS Item', 50, 'supplier', ?, 'sku-oos', 1, 5, 1, 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodOOS, _ := res.LastInsertId()

	// Product 2: Cost breach + auto_downshelf_on_oos = 1
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, active, auto_downshelf_on_oos, created_at, updated_at)
		VALUES ('P-COST', 'Expensive Item', 100, 'supplier', ?, 'sku-cost', 1, 5, 50, 1, 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodCost, _ := res.LastInsertId()

	// Product 3: Healthy
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, created_at, updated_at)
		VALUES ('P-OK', 'Healthy Item', 50, 'supplier', ?, 'sku-ok', 1, 5, 1, 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodOK, _ := res.LastInsertId()

	// Bind online Xianyu platform_items
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at) VALUES (?, ?, 'xy-item-oos', 'OOS', 50, 'online', ?, ?, ?)`, accID, prodOOS, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at) VALUES (?, ?, 'xy-item-cost', 'COST', 100, 'online', ?, ?, ?)`, accID, prodCost, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at) VALUES (?, ?, 'xy-item-ok', 'OK', 50, 'online', ?, ?, ?)`, accID, prodOK, nowStr, nowStr, nowStr)

	var downshelvedIDs []string
	var notifyCount int
	w := &Watchdog{
		Store: store,
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelvedIDs = append(downshelvedIDs, item.ItemID)
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyCount++
			return nil
		},
		SupplierOpts: []suppliers.BuildOption{
			suppliers.WithHTTPClient(srv.Client()),
			suppliers.WithAllowPrivate(true),
		},
	}

	report, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if report.Checked != 3 || report.Alerted != 2 || report.Downshelved != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if notifyCount != 2 {
		t.Fatalf("expected 2 alerts, got %d", notifyCount)
	}
	if len(downshelvedIDs) != 1 || downshelvedIDs[0] != "xy-item-oos" {
		t.Fatalf("unexpected downshelved items (cost breach must follow price, not downshelf): %v", downshelvedIDs)
	}

	// Verify DB updated upstream_stock / upstream_cost_cny and platform_items status
	var okStock sql.NullInt64
	var okCost sql.NullFloat64
	_ = store.DB.QueryRowContext(ctx, `SELECT upstream_stock, upstream_cost_cny FROM products WHERE id = ?`, prodOK).Scan(&okStock, &okCost)
	if !okStock.Valid || okStock.Int64 != 15 || !okCost.Valid || okCost.Float64 != 21.0 {
		t.Fatalf("expected healthy product updated stock=15 cost=21.0, got stock=%v cost=%v", okStock, okCost)
	}

	var oosStatus, okStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'xy-item-oos'`).Scan(&oosStatus)
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'xy-item-ok'`).Scan(&okStatus)
	if oosStatus != "offline" || okStatus != "online" {
		t.Fatalf("unexpected platform_item statuses: oos=%s ok=%s", oosStatus, okStatus)
	}
}

func TestWatchdog_OOSPriceHikeProtectionAndRestockAutoRestore(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	inStock := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/products/sku-hike-custom":
			if !inStock {
				_, _ = w.Write([]byte(`{"id":"sku-hike-custom","name":"Hike Custom","price":2.0,"stock":0,"inStock":false}`))
			} else {
				_, _ = w.Write([]byte(`{"id":"sku-hike-custom","name":"Hike Custom","price":2.0,"stock":12,"inStock":true}`))
			}
		case "/v1/products/sku-hike-formula":
			if !inStock {
				_, _ = w.Write([]byte(`{"id":"sku-hike-formula","name":"Hike Formula","price":1.0,"stock":0,"inStock":false}`))
			} else {
				_, _ = w.Write([]byte(`{"id":"sku-hike-formula","name":"Hike Formula","price":1.0,"stock":8,"inStock":true}`))
			}
		case "/v1/products/sku-404":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc2', 'Shop2', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream-2', 'generic_http', ?, 'sk_wd_2', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	// Product 1: explicit oos_strategy='price_hike' + custom hike price 999
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, oos_strategy, oos_hike_price_cny, created_at, updated_at)
		VALUES ('P-HIKE-1', 'Hike Custom', 35, 'supplier', ?, 'sku-hike-custom', 1, 5, 1, 0, 'price_hike', 999, ?, ?)
	`, supID, nowStr, nowStr)
	prod1, _ := res.LastInsertId()

	// Product 2: oos_strategy='price_hike' with oos_hike_price_cny=0 -> uses formula max(round(20*5), 20+90) = 110
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, oos_strategy, oos_hike_price_cny, created_at, updated_at)
		VALUES ('P-HIKE-2', 'Hike Formula', 20, 'supplier', ?, 'sku-hike-formula', 1, 5, 1, 0, 'price_hike', 0, ?, ?)
	`, supID, nowStr, nowStr)
	prod2, _ := res.LastInsertId()

	// Product 3: oos_strategy='price_hike' + auto_downshelf_on_oos=1 + permanent 404 -> should downshelf
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, oos_strategy, oos_hike_price_cny, created_at, updated_at)
		VALUES ('P-404', 'Gone 404', 40, 'supplier', ?, 'sku-404', 1, 5, 1, 1, 'price_hike', 888, ?, ?)
	`, supID, nowStr, nowStr)
	prod3, _ := res.LastInsertId()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")

	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at) VALUES (?, ?, 'xy-hike-1', 'Custom', 35, 'online', ?, ?, ?)`, accID, prod1, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at) VALUES (?, ?, 'xy-hike-2', 'Formula', 20, 'online', ?, ?, ?)`, accID, prod2, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at) VALUES (?, ?, 'xy-404', 'Gone', 40, 'online', ?, ?, ?)`, accID, prod3, nowStr, nowStr, nowStr)

	repriceCalls := make(map[string][]float64)
	var downshelved []string
	var notifyEvents []string

	w := &Watchdog{
		Store: store,
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelved = append(downshelved, item.ItemID)
			return nil
		},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repriceCalls[item.ItemID] = append(repriceCalls[item.ItemID], newPriceCNY)
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyEvents = append(notifyEvents, event)
			return nil
		},
		SupplierOpts: []suppliers.BuildOption{
			suppliers.WithHTTPClient(srv.Client()),
			suppliers.WithAllowPrivate(true),
		},
	}

	// Sweep 1: OOS triggers price hike for prod1 (999) and prod2 (110), downshelf for prod3 (404)
	rep1, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("Sweep 1 RunOnce failed: %v", err)
	}
	if rep1.Checked != 3 || rep1.Alerted != 3 || rep1.PriceProtected != 2 || rep1.Downshelved != 1 || rep1.PriceRestored != 0 {
		t.Fatalf("unexpected sweep 1 report: %+v", rep1)
	}
	if len(repriceCalls["xy-hike-1"]) != 1 || repriceCalls["xy-hike-1"][0] != 999 {
		t.Fatalf("expected xy-hike-1 repriced to 999, got %v", repriceCalls["xy-hike-1"])
	}
	if len(repriceCalls["xy-hike-2"]) != 1 || repriceCalls["xy-hike-2"][0] != 110 {
		t.Fatalf("expected xy-hike-2 repriced to 110, got %v", repriceCalls["xy-hike-2"])
	}
	if len(downshelved) != 1 || downshelved[0] != "xy-404" {
		t.Fatalf("expected xy-404 downshelved, got %v", downshelved)
	}

	// Verify DB state after hike
	var p1Price float64
	var p1Protected bool
	var p1PrePrice sql.NullFloat64
	var p1ProtAt sql.NullString
	_ = store.DB.QueryRowContext(ctx, `SELECT price_cny, oos_protected, pre_oos_price_cny, oos_protected_at FROM platform_items WHERE item_id = 'xy-hike-1'`).
		Scan(&p1Price, &p1Protected, &p1PrePrice, &p1ProtAt)
	if p1Price != 999 || !p1Protected || !p1PrePrice.Valid || p1PrePrice.Float64 != 35 || !p1ProtAt.Valid {
		t.Fatalf("unexpected DB state after hike: price=%v protected=%v pre=%v at=%v", p1Price, p1Protected, p1PrePrice, p1ProtAt)
	}

	// Sweep 2: still OOS -> idempotent, must NOT re-hike already protected items
	rep2, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("Sweep 2 RunOnce failed: %v", err)
	}
	if rep2.PriceProtected != 0 {
		t.Fatalf("expected 0 new price protections on repeat OOS sweep, got %d", rep2.PriceProtected)
	}
	if len(repriceCalls["xy-hike-1"]) != 1 || len(repriceCalls["xy-hike-2"]) != 1 {
		t.Fatalf("expected no duplicate reprice calls, got %v", repriceCalls)
	}

	// Sweep 3: upstream back in stock -> auto-restore original prices and send watchdog_restored alerts
	inStock = true
	notifyEvents = nil
	rep3, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("Sweep 3 RunOnce failed: %v", err)
	}
	if rep3.PriceRestored != 2 {
		t.Fatalf("expected 2 price restores on restock, got %+v", rep3)
	}
	if len(repriceCalls["xy-hike-1"]) != 2 || repriceCalls["xy-hike-1"][1] != 35 {
		t.Fatalf("expected xy-hike-1 restored to 35, got %v", repriceCalls["xy-hike-1"])
	}
	if len(repriceCalls["xy-hike-2"]) != 2 || repriceCalls["xy-hike-2"][1] != 20 {
		t.Fatalf("expected xy-hike-2 restored to 20, got %v", repriceCalls["xy-hike-2"])
	}

	// Verify DB state cleared after restore
	_ = store.DB.QueryRowContext(ctx, `SELECT price_cny, oos_protected, pre_oos_price_cny, oos_protected_at FROM platform_items WHERE item_id = 'xy-hike-1'`).
		Scan(&p1Price, &p1Protected, &p1PrePrice, &p1ProtAt)
	if p1Price != 35 || p1Protected || p1PrePrice.Valid || p1ProtAt.Valid {
		t.Fatalf("unexpected DB state after restore: price=%v protected=%v pre=%v at=%v", p1Price, p1Protected, p1PrePrice, p1ProtAt)
	}

	restoredNotifies := 0
	for _, ev := range notifyEvents {
		if ev == "watchdog_restored" {
			restoredNotifies++
		}
	}
	if restoredNotifies != 2 {
		t.Fatalf("expected 2 watchdog_restored notifications, got %d (%v)", restoredNotifies, notifyEvents)
	}
}
