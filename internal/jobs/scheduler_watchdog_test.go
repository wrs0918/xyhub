package jobs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/watchdog"
)

func TestScheduler_WatchdogTickRunsProbeOnlyWhenAutomationDisabled(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if err := store.SetSetting(ctx, "automation_enabled", "false"); err != nil {
		t.Fatalf("set automation_enabled=false: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"sku-probe","name":"Probe Item","price":2.0,"stock":0,"inStock":false}`))
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-Upstream', 'generic_http', ?, 'sk_sched', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, auto_downshelf_on_oos, oos_strategy, created_at, updated_at)
		VALUES ('P-PROBE', 'Probe Item', 50, 'supplier', ?, 'sku-probe', 1, 5, 1, 1, 'downshelf', ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-1', 'Probe Item', 50, 1, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)

	sideEffects := 0
	wd := &watchdog.Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		DownshelfFn: func(ctx context.Context, item *db.PlatformItem) error {
			sideEffects++
			return nil
		},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			sideEffects++
			return nil
		},
		ShelveFn: func(ctx context.Context, item *db.PlatformItem) error {
			sideEffects++
			return nil
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) error {
			sideEffects++
			return nil
		},
	}

	sched := NewScheduler(&config.Settings{AutomationEnabled: false}, store, nil, wd, nil, nil, nil)
	sched.watchdogTick(ctx)

	if sideEffects != 0 {
		t.Fatalf("expected 0 side effects when automation_enabled=false, got %d", sideEffects)
	}
	var checkedAt string
	var upStock int
	if err := store.Reader().QueryRowContext(ctx, `SELECT upstream_stock, COALESCE(upstream_checked_at, '') FROM products WHERE id = ?`, prodID).Scan(&upStock, &checkedAt); err != nil {
		t.Fatalf("query product: %v", err)
	}
	if checkedAt == "" || upStock != 0 {
		t.Fatalf("expected probe-only update to products.upstream_*, got stock=%d checked_at=%q", upStock, checkedAt)
	}
}
