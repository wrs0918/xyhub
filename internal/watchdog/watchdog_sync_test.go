package watchdog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestWatchdog_ProbeOnlySkipsSideEffects(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// Verify EnsurePhase2Migrations idempotency
	if err := db.EnsurePhase2Migrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations #1: %v", err)
	}
	if err := db.EnsurePhase2Migrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations #2: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"sku-oos","name":"OOS Item","price":2.0,"stock":0,"inStock":false}`))
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream', 'generic_http', ?, 'sk_probe_only', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, oos_strategy, created_at, updated_at)
		VALUES ('P-OOS', 'OOS Item', 50, 'supplier', ?, 'sku-oos', 1, 5, 1, 1, 'downshelf', ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-online-1', 'OOS Item', 50, 1, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	var downshelfCalls, shelveCalls, repriceCalls, notifyCalls, onReportCalls int
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelfCalls++
			return nil
		},
		ShelveFn: func(ctx context.Context, item *db.PlatformItem) error {
			shelveCalls++
			return nil
		},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repriceCalls++
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyCalls++
			return nil
		},
		OnReport: func(report *RunReport, duration time.Duration, err error) {
			onReportCalls++
		},
	}

	report, err := wd.RunOnceWithOptions(ctx, RunOptions{ProbeOnly: true})
	if err != nil {
		t.Fatalf("RunOnceWithOptions(ProbeOnly): %v", err)
	}
	if report.Checked != 1 || report.Alerted != 1 {
		t.Fatalf("unexpected report: checked=%d alerted=%d", report.Checked, report.Alerted)
	}
	if downshelfCalls != 0 || shelveCalls != 0 || repriceCalls != 0 || notifyCalls != 0 {
		t.Fatalf("ProbeOnly must not call side-effect callbacks: down=%d shelve=%d reprice=%d notify=%d",
			downshelfCalls, shelveCalls, repriceCalls, notifyCalls)
	}
	if onReportCalls != 1 {
		t.Fatalf("OnReport calls = %d, want 1", onReportCalls)
	}

	var upStock int
	var upCost float64
	var checkedAt string
	if err := store.Reader().QueryRowContext(ctx, `SELECT upstream_stock, upstream_cost_cny, upstream_checked_at FROM products WHERE id = ?`, prodID).Scan(&upStock, &upCost, &checkedAt); err != nil {
		t.Fatalf("read product upstream cols: %v", err)
	}
	if upStock != 0 || upCost != 14.0 || checkedAt == "" {
		t.Fatalf("unexpected upstream cols: stock=%d cost=%v checked_at=%q", upStock, upCost, checkedAt)
	}
}

func TestWatchdog_DownshelfMarkerAndAutoRelistOnlyMarkedItems(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	var stock atomic.Int64
	stock.Store(0)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if stock.Load() <= 0 {
			_, _ = w.Write([]byte(`{"id":"sku-1","name":"Figma","price":2.0,"stock":0,"inStock":false}`))
		} else {
			_, _ = w.Write([]byte(`{"id":"sku-1","name":"Figma","price":2.0,"stock":15,"inStock":true}`))
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream', 'generic_http', ?, 'sk_relist', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, oos_strategy, created_at, updated_at)
		VALUES ('P-FIGMA', 'Figma', 39.9, 'supplier', ?, 'sku-1', 1, 5, 1, 1, 'downshelf', ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")

	// Item 1: online -> watchdog downshelves and marks oos_downshelved=1
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-auto', 'Figma Auto', 39.9, 1, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	// Item 2: manually offline (oos_downshelved=0) -> must NEVER be auto-relisted
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-manual-offline', 'Figma Manual', 39.9, 1, 'offline', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	var downshelvedIDs []string
	var shelvedIDs []string
	var notifyEvents []string
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelvedIDs = append(downshelvedIDs, item.ItemID)
			return nil
		},
		ShelveFn: func(ctx context.Context, item *db.PlatformItem) error {
			shelvedIDs = append(shelvedIDs, item.ItemID)
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyEvents = append(notifyEvents, event+":"+title)
			return nil
		},
	}

	// Pass 1: OOS -> downshelf item-auto and set oos_downshelved=1
	rep1, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce #1: %v", err)
	}
	if rep1.Downshelved != 1 || len(downshelvedIDs) != 1 || downshelvedIDs[0] != "item-auto" {
		t.Fatalf("pass 1 downshelf mismatch: rep=%+v ids=%v", rep1, downshelvedIDs)
	}

	var status1 string
	var marked1 int
	_ = store.Reader().QueryRowContext(ctx, `SELECT status, oos_downshelved FROM platform_items WHERE item_id = 'item-auto'`).Scan(&status1, &marked1)
	if status1 != "offline" || marked1 != 1 {
		t.Fatalf("item-auto after downshelf: status=%q oos_downshelved=%d", status1, marked1)
	}

	// Pass 2: Restocked -> auto re-shelve ONLY item-auto, leave item-manual-offline untouched
	stock.Store(15)
	rep2, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce #2: %v", err)
	}
	if rep2.Relisted != 1 || len(shelvedIDs) != 1 || shelvedIDs[0] != "item-auto" {
		t.Fatalf("pass 2 relist mismatch: rep=%+v shelvedIDs=%v", rep2, shelvedIDs)
	}
	if len(rep2.Results) != 1 || rep2.Results[0].RelistedCount != 1 {
		t.Fatalf("pass 2 result RelistedCount mismatch: %+v", rep2.Results)
	}

	_ = store.Reader().QueryRowContext(ctx, `SELECT status, oos_downshelved FROM platform_items WHERE item_id = 'item-auto'`).Scan(&status1, &marked1)
	if status1 != "online" || marked1 != 0 {
		t.Fatalf("item-auto after relist: status=%q oos_downshelved=%d", status1, marked1)
	}
	var status2 string
	var marked2 int
	_ = store.Reader().QueryRowContext(ctx, `SELECT status, oos_downshelved FROM platform_items WHERE item_id = 'item-manual-offline'`).Scan(&status2, &marked2)
	if status2 != "offline" || marked2 != 0 {
		t.Fatalf("item-manual-offline must remain untouched: status=%q oos_downshelved=%d", status2, marked2)
	}
}

func TestWatchdog_UpstreamOOSWithLocalCardsSkipsProtection(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"sku-oos-cards","name":"Framer","price":3.0,"stock":0,"inStock":false}`))
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream', 'generic_http', ?, 'sk_cards', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, oos_strategy, oos_hike_price_cny, created_at, updated_at)
		VALUES ('P-CARDS', 'Framer', 45.9, 'supplier', ?, 'sku-oos-cards', 1, 5, 1, 'price_hike', 999, ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-with-cards', 'Framer', 45.9, 1, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, status, created_at) VALUES
		(?, 'CARD-A', 'available', ?),
		(?, 'CARD-B', 'available', ?)
	`, prodID, nowStr, prodID, nowStr)

	repriceCalls, downshelfCalls, notifyCalls := 0, 0, 0
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repriceCalls++
			return nil
		},
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			downshelfCalls++
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			notifyCalls++
			return nil
		},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if repriceCalls != 0 || downshelfCalls != 0 || rep.PriceProtected != 0 || rep.Downshelved != 0 {
		t.Fatalf("expected 0 protection calls when local cards exist, got reprice=%d down=%d rep=%+v", repriceCalls, downshelfCalls, rep)
	}
	if notifyCalls != 1 {
		t.Fatalf("expected 1 notify call, got %d", notifyCalls)
	}
}

func TestWatchdog_RestoresOOSProtectedPriceWhenLocalCardsExist(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_restore_cards.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()
	if err := db.EnsurePhase2Migrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations: %v", err)
	}
	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureStockOpsMigrations: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"sku-oos-restore","name":"Framer","price":3.9,"stock":0,"in_stock":false}`))
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, enabled, seller_type, created_at, updated_at)
		VALUES ('acc-restore', 'Shop', 'cookie2=ok; unb=1', 'valid', 1, 'personal', ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream', 'generic_http', ?, 'sk_restore', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, oos_strategy, oos_hike_price_cny, created_at, updated_at)
		VALUES ('P-RESTORE', 'Framer', 45.9, 'supplier', ?, 'sku-oos-restore', 1, 5, 1, 'price_hike', 999, ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, oos_protected_at, created_at, updated_at)
		VALUES (?, ?, '1104254962536', 'Framer', 999, 1, 'online', 1, 45.9, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, status, created_at)
		VALUES (?, 'FRAMER-CARD-1', 'available', ?)
	`, prodID, nowStr)

	var repricedTo []float64
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repricedTo = append(repricedTo, newPriceCNY)
			return nil
		},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if len(repricedTo) != 1 || repricedTo[0] != 45.9 {
		t.Fatalf("expected single reprice to 45.9, got %v", repricedTo)
	}
	if rep.PriceRestored != 1 || rep.PriceProtected != 0 {
		t.Fatalf("unexpected report counts: %+v", rep)
	}
	var price float64
	var protected int
	if err := store.Reader().QueryRowContext(ctx, `SELECT price_cny, oos_protected FROM platform_items WHERE item_id = '1104254962536'`).Scan(&price, &protected); err != nil {
		t.Fatalf("query restored item: %v", err)
	}
	if price != 45.9 || protected != 0 {
		t.Fatalf("expected price=45.9 protected=0, got price=%v protected=%d", price, protected)
	}
}
