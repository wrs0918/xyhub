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
	if report.Checked != 3 || report.Alerted != 2 || report.Downshelved != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if notifyCount != 2 {
		t.Fatalf("expected 2 alerts, got %d", notifyCount)
	}
	if len(downshelvedIDs) != 2 || downshelvedIDs[0] != "xy-item-oos" || downshelvedIDs[1] != "xy-item-cost" {
		t.Fatalf("unexpected downshelved items: %v", downshelvedIDs)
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
