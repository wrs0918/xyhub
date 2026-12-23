package watchdog

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func seedWatchdogSupplier(t *testing.T, ctx context.Context, store *db.Store, name, baseURL, cfgJSON string) int64 {
	t.Helper()
	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES (?, 'generic_http', ?, 'sk_wd', ?, 1, ?, ?)
	`, name, baseURL, cfgJSON, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier %q: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestWatchdog_MultiSourceHealthySwitchAndNoFalseOOS(t *testing.T) {
	ctx := context.Background()
	var unverifiedProbed atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case "/a/products/SKU-A":
			// Primary is OOS!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 10.0, "stock": 0, "inStock": false})

		case "/b/balance":
			// SupB has 0 balance -> must NOT be picked even though price=8!
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 0.0})
		case "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 8.0, "stock": 10, "inStock": true})

		case "/c/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 80.0})
		case "/c/products/SKU-C":
			// SupC is healthy & funded -> must win!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-C", "price": 12.0, "stock": 15, "inStock": true})

		case "/d/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 80.0})
		case "/d/products/SKU-BAD":
			unverifiedProbed.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-BAD", "price": 1.0, "stock": 99, "inStock": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_ms_switch.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "watchdog_oos_strategy", "price_hike")
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-wdms', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"}}`
	}
	supA := seedWatchdogSupplier(t, ctx, store, "SupA-OOS", srv.URL, cfgTpl("/a"))
	supB := seedWatchdogSupplier(t, ctx, store, "SupB-NoBal", srv.URL, cfgTpl("/b"))
	supC := seedWatchdogSupplier(t, ctx, store, "SupC-Healthy", srv.URL, cfgTpl("/c"))
	supD := seedWatchdogSupplier(t, ctx, store, "SupD-Bad", srv.URL, cfgTpl("/d"))

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			supplier_id, upstream_sku, warranty_type, margin_guard, min_profit_cny,
			oos_streak, upstream_gone_streak, active, oos_strategy, created_at, updated_at
		) VALUES ('P-WD-MS', 'MultiProd', 30.0, 'supplier', 'auto', ?, 'SKU-A', 'first_login', 1, 5.0, 2, 1, 1, 'price_hike', ?, ?)
	`, supA, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Previously OOS-protected & OOS-downshelved items -> must be restored once backup is found!
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, oos_protected_at, created_at, updated_at)
		VALUES (?, ?, 'item-prot', 'MultiProd', 999, 1, 'online', 1, 30.0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_downshelved, oos_downshelved_at, created_at, updated_at)
		VALUES (?, ?, 'item-down', 'MultiProd', 30.0, 1, 'offline', 1, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)

	for _, b := range []db.ProductSupplierBinding{
		{ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supC, UpstreamSKU: "SKU-C", Priority: 3, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supD, UpstreamSKU: "SKU-BAD", Priority: 1, WarrantyTier: "full_period", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supD, UpstreamSKU: "SKU-BAD", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: false},
	} {
		// Note unique constraint on (product_id, supplier_id, upstream_sku), so use distinct SKU for second D binding.
		if !b.Verified {
			b.UpstreamSKU = "SKU-BAD-UNVER"
		}
		if _, cErr := store.CreateProductSupplierBinding(ctx, b); cErr != nil {
			t.Fatalf("create binding: %v", cErr)
		}
	}

	var repriced []float64
	var shelved []string
	var alerts []string
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(_ context.Context, _ *db.PlatformItem, p float64) error {
			repriced = append(repriced, p)
			return nil
		},
		ShelveFn: func(_ context.Context, item *db.PlatformItem) error {
			shelved = append(shelved, item.ItemID)
			return nil
		},
		NotifyFn: func(_ context.Context, event, title, _ string) error {
			alerts = append(alerts, event+":"+title)
			return nil
		},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if unverifiedProbed.Load() != 0 {
		t.Fatalf("unverified or mismatched bindings must not be probed, got %d", unverifiedProbed.Load())
	}
	if rep.Checked != 1 || rep.Alerted != 0 || rep.PriceProtected != 0 || rep.Downshelved != 0 {
		t.Fatalf("expected healthy backup failover without OOS alarm, got %+v", rep)
	}
	if rep.PriceRestored != 1 || rep.Relisted != 1 {
		t.Fatalf("expected runRecovery restore+relist, got PriceRestored=%d Relisted=%d", rep.PriceRestored, rep.Relisted)
	}
	if len(repriced) != 1 || repriced[0] != 30.0 || len(shelved) != 1 || shelved[0] != "item-down" {
		t.Fatalf("unexpected recovery actions: repriced=%v shelved=%v", repriced, shelved)
	}

	var curSupID int64
	var curSKU string
	var oosStreak, goneStreak int
	var curCost float64
	var curStock int
	_ = store.Reader().QueryRowContext(ctx, `
		SELECT supplier_id, upstream_sku, oos_streak, upstream_gone_streak, upstream_cost_cny, upstream_stock
		FROM products WHERE id = ?
	`, prodID).Scan(&curSupID, &curSKU, &oosStreak, &goneStreak, &curCost, &curStock)
	if curSupID != supC || curSKU != "SKU-C" || oosStreak != 0 || goneStreak != 0 || curCost != 12.0 || curStock != 15 {
		t.Fatalf("product not switched/reset cleanly: sup=%d sku=%s oos=%d gone=%d cost=%v stock=%d",
			curSupID, curSKU, oosStreak, goneStreak, curCost, curStock)
	}

	var auditCount int
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'watchdog.source_switch'`).Scan(&auditCount)
	if auditCount != 1 {
		t.Fatalf("expected 1 watchdog.source_switch audit log, got %d", auditCount)
	}
	if len(alerts) == 0 {
		t.Fatalf("expected scoped switch alert emitted")
	}
}

func TestWatchdog_MultiSourceCostBreachFollowPriceSwitchesAndClearsOOSFlags(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/a/products/SKU-A":
			// Primary is OOS
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 20.0, "stock": 0, "inStock": false})
		case "/b/products/SKU-B":
			// Backup is in-stock but cost rose 20 -> 24.85 (> max_cost 20)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 24.85, "stock": 10, "inStock": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_ms_follow.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "watchdog_oos_strategy", "price_hike")
	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-wdf', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"product":{"path":"` + prefix + `/products/{upstream_sku}"}}`
	}
	supA := seedWatchdogSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedWatchdogSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			supplier_id, upstream_sku, warranty_type, margin_guard, min_profit_cny, max_cost_cny,
			active, oos_strategy, created_at, updated_at
		) VALUES ('P-MS-FOL', 'FollowSwitch', 39.9, 'supplier', 'auto', ?, 'SKU-A', 'first_login', 1, 8.0, 20.0, 1, 'price_hike', ?, ?)
	`, supA, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (
			account_id, product_id, item_id, title, price_cny, quantity, status,
			oos_protected, pre_oos_price_cny, oos_protected_at, created_at, updated_at
		) VALUES (?, ?, 'item-ms-fol', 'FollowSwitch', 999, 1, 'online', 1, 39.9, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	repriced := map[string]float64{}
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(_ context.Context, item *db.PlatformItem, newPrice float64) error {
			repriced[item.ItemID] = newPrice
			return nil
		},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if rep.PriceFollowed != 1 || math.Abs(repriced["item-ms-fol"]-49.9) > 1e-6 {
		t.Fatalf("expected follow price 49.9, got PriceFollowed=%d repriced=%v", rep.PriceFollowed, repriced)
	}

	var curSupID int64
	var curSKU string
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if curSupID != supB || curSKU != "SKU-B" {
		t.Fatalf("expected switched to SupB/SKU-B on follow-price, got sup=%d sku=%s", curSupID, curSKU)
	}

	var oosProt int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_protected FROM platform_items WHERE item_id = 'item-ms-fol'`).Scan(&oosProt)
	if oosProt != 0 {
		t.Fatalf("expected oos_protected cleared on follow-price switch, got %d", oosProt)
	}

	var switchLogs int
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'watchdog.source_switch'`).Scan(&switchLogs)
	if switchLogs != 1 {
		t.Fatalf("expected 1 watchdog.source_switch audit log, got %d", switchLogs)
	}
}

func TestWatchdog_MultiSourceGoneOnlyWhenAllGoneAndUnknownNeverIncrementsStreaks(t *testing.T) {
	ctx := context.Background()
	var mode atomic.Int32 // 1: A=404 B=OOS, 2: A=404 B=404, 3: A=500 B=404

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		m := mode.Load()
		switch r.URL.Path {
		case "/a/products/SKU-A":
			if m == 3 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/b/products/SKU-B":
			if m == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 10.0, "stock": 0, "inStock": false})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_ms_gone.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "5")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"product":{"path":"` + prefix + `/products/{upstream_sku}"}}`
	}
	supA := seedWatchdogSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedWatchdogSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_method, supplier_id, upstream_sku, warranty_type, active, created_at, updated_at)
		VALUES ('P-GONE', 'GoneProd', 30.0, 'supplier', 'auto', ?, 'SKU-A', 'first_login', 1, ?, ?)
	`, supA, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
	}

	// Pass 1: A=404, B=OOS -> oos_streak=1, upstream_gone_streak=0
	mode.Store(1)
	rep1, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 1: %v", err)
	}
	var oos1, gone1 int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_streak, upstream_gone_streak FROM products WHERE id = ?`, prodID).Scan(&oos1, &gone1)
	if oos1 != 1 || gone1 != 0 || rep1.Results[0].UpstreamState != UpstreamStateOOS {
		t.Fatalf("pass 1 expected OOS with gone=0, got oos=%d gone=%d state=%s", oos1, gone1, rep1.Results[0].UpstreamState)
	}

	// Pass 2: A=404, B=404 (ALL Gone) -> oos_streak=2, upstream_gone_streak=1
	mode.Store(2)
	rep2, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 2: %v", err)
	}
	var oos2, gone2 int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_streak, upstream_gone_streak FROM products WHERE id = ?`, prodID).Scan(&oos2, &gone2)
	if oos2 != 2 || gone2 != 1 || rep2.Results[0].UpstreamState != UpstreamStateGone {
		t.Fatalf("pass 2 expected Gone with gone=1, got oos=%d gone=%d state=%s", oos2, gone2, rep2.Results[0].UpstreamState)
	}

	// Pass 3: A=500 (Unknown), B=404 -> UpstreamStateUnknown, streaks MUST remain unchanged (oos=2, gone=1)!
	mode.Store(3)
	rep3, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 3: %v", err)
	}
	var oos3, gone3 int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_streak, upstream_gone_streak FROM products WHERE id = ?`, prodID).Scan(&oos3, &gone3)
	if oos3 != 2 || gone3 != 1 || rep3.Results[0].UpstreamState != UpstreamStateUnknown {
		t.Fatalf("pass 3 expected Unknown with unchanged streaks (2,1), got oos=%d gone=%d state=%s", oos3, gone3, rep3.Results[0].UpstreamState)
	}
	_ = strings.TrimSpace("")
}
