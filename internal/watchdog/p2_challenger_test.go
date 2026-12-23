package watchdog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestP2Challenger_WatchdogCheapestSwitchAndFollowPriceClearsOOSDownshelved(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		supACost = 18.0
		supBCost = 13.0
		supBOOS  = false
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		cA, cB, bOOS := supACost, supBCost, supBOOS
		mu.Unlock()
		switch r.URL.Path {
		case "/a/products/SKU-A":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": cA, "stock": 5, "inStock": true})
		case "/b/products/SKU-B":
			st := 5
			if bOOS {
				st = 0
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": cB, "stock": st, "inStock": !bOOS})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_ch_switch.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "watchdog_oos_strategy", "price_hike")
	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-wdc', 'Shop', ?, ?)`, nowStr, nowStr)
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
			price_ref_cost_cny, active, oos_strategy, created_at, updated_at
		) VALUES ('P-WDC-1', 'CheapestAndFollow', 39.9, 'supplier', 'auto', ?, 'SKU-A', 'first_login', 1, 8.0, 20.0, 20.0, 1, 'price_hike', ?, ?)
	`, supA, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, oos_protected_at, created_at, updated_at)
		VALUES (?, ?, 'item-on', 'CheapestAndFollow', 39.9, 1, 'online', 0, NULL, NULL, ?, ?)
	`, accID, prodID, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_downshelved, oos_downshelved_at, created_at, updated_at)
		VALUES (?, ?, 'item-off', 'CheapestAndFollow', 39.9, 1, 'offline', 1, ?, ?, ?)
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
		RepriceFn: func(_ context.Context, item *db.PlatformItem, p float64) error {
			repriced[item.ItemID] = p
			return nil
		},
	}

	// Pass 1: Both healthy, SupB (11.0) cheaper than SupA (18.0) -> switches primary to SupB!
	rep1, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 1: %v", err)
	}
	if rep1.Alerted != 0 {
		t.Fatalf("expected 0 alerts on healthy cheapest switch, got %+v", rep1)
	}
	var curSupID int64
	var curSKU string
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if curSupID != supB || curSKU != "SKU-B" {
		t.Fatalf("expected switched to cheapest SupB/SKU-B, got sup=%d sku=%s", curSupID, curSKU)
	}

	// Pass 2: SupB goes OOS, SupA cost rises to 24.85 (> max_cost 20.0) -> follow-price switches to SupA and clears oos_downshelved!
	mu.Lock()
	supBOOS = true
	supACost = 24.85
	mu.Unlock()
	// Mark item-on as oos_protected=1 and item-off as oos_downshelved=1 to verify both OOS flags clear on follow-price switch.
	_, _ = store.DB.ExecContext(ctx, `UPDATE platform_items SET oos_protected = 1, pre_oos_price_cny = 39.9, price_cny = 999 WHERE item_id = 'item-on'`)
	_, _ = store.DB.ExecContext(ctx, `UPDATE platform_items SET oos_downshelved = 1 WHERE item_id = 'item-off'`)

	rep2, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 2: %v", err)
	}
	if rep2.PriceFollowed != 1 || repriced["item-on"] <= 39.9 {
		t.Fatalf("expected follow-price on item-on, got PriceFollowed=%d repriced=%v", rep2.PriceFollowed, repriced)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if curSupID != supA || curSKU != "SKU-A" {
		t.Fatalf("expected follow-price switched back to SupA/SKU-A, got sup=%d sku=%s", curSupID, curSKU)
	}
	var prot, down int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_protected FROM platform_items WHERE item_id = 'item-on'`).Scan(&prot)
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_downshelved FROM platform_items WHERE item_id = 'item-off'`).Scan(&down)
	if prot != 0 || down != 0 {
		t.Fatalf("expected oos_protected and oos_downshelved cleared on follow-price switch, got prot=%d down=%d", prot, down)
	}
}

func TestP2Challenger_WatchdogLocalCardFallbackVsMultiSourceOOSAndGone(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		mode     = "all_gone" // "all_gone" -> "partial_gone"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		m := mode
		mu.Unlock()
		switch r.URL.Path {
		case "/a/products/SKU-A":
			w.WriteHeader(http.StatusNotFound)
		case "/b/products/SKU-B":
			if m == "partial_gone" {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 10.0, "stock": 0, "inStock": false})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_local_fallback.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "watchdog_oos_strategy", "price_hike")
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")
	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-wdl', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"product":{"path":"` + prefix + `/products/{upstream_sku}"}}`
	}
	supA := seedWatchdogSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedWatchdogSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			supplier_id, upstream_sku, warranty_type, oos_streak, upstream_gone_streak,
			active, oos_strategy, created_at, updated_at
		) VALUES ('P-LOC-FB', 'LocalFallback', 30.0, 'supplier', 'auto', ?, 'SKU-A', 'first_login', 1, 1, 1, 'price_hike', ?, ?)
	`, supA, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, oos_protected_at, created_at, updated_at)
		VALUES (?, ?, 'item-loc', 'LocalFallback', 999, 1, 'online', 1, 30.0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)

	// Seed 1 available local card!
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, created_at)
		VALUES (?, 'LOCAL-CARD-1', 'hash-loc-1', 'available', ?)
	`, prodID, nowStr)

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	var repriced []float64
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(_ context.Context, _ *db.PlatformItem, p float64) error {
			repriced = append(repriced, p)
			return nil
		},
	}

	// Pass 1: Both suppliers 404 (all_gone), but local card exists -> NO hike, restores pre_oos_price=30, resets streaks to 0!
	rep1, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 1: %v", err)
	}
	if rep1.PriceProtected != 0 || rep1.PriceRestored != 1 || len(repriced) != 1 || repriced[0] != 30.0 {
		t.Fatalf("expected local card fallback restore to 30.0 without hike, got rep=%+v repriced=%v", rep1, repriced)
	}
	var oosStreak, goneStreak int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_streak, upstream_gone_streak FROM products WHERE id = ?`, prodID).Scan(&oosStreak, &goneStreak)
	if oosStreak != 0 || goneStreak != 0 {
		t.Fatalf("expected oos_streak=0 and upstream_gone_streak=0 with local cards, got oos=%d gone=%d", oosStreak, goneStreak)
	}

	// Consume local card, switch to partial_gone (A=404, B=OOS) -> oos_streak=1, gone_streak=0, triggers price hike!
	_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET status = 'consumed', consumed_at = ? WHERE product_id = ?`, nowStr, prodID)
	mu.Lock()
	mode = "partial_gone"
	mu.Unlock()

	rep2, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 2: %v", err)
	}
	if rep2.PriceProtected != 1 || rep2.Results[0].UpstreamState != UpstreamStateOOS {
		t.Fatalf("expected price hike on multi-source OOS after local cards depleted, got rep=%+v", rep2)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_streak, upstream_gone_streak FROM products WHERE id = ?`, prodID).Scan(&oosStreak, &goneStreak)
	if oosStreak != 1 || goneStreak != 0 {
		t.Fatalf("expected oos_streak=1 and gone_streak=0 on partial_gone, got oos=%d gone=%d", oosStreak, goneStreak)
	}

	// Switch to all_gone (A=404, B=404) -> gone_streak increments to 1!
	mu.Lock()
	mode = "all_gone"
	mu.Unlock()
	rep3, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce pass 3: %v", err)
	}
	if rep3.Results[0].UpstreamState != UpstreamStateGone {
		t.Fatalf("expected UpstreamStateGone on all_gone, got %s", rep3.Results[0].UpstreamState)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_streak, upstream_gone_streak FROM products WHERE id = ?`, prodID).Scan(&oosStreak, &goneStreak)
	if oosStreak != 2 || goneStreak != 1 {
		t.Fatalf("expected oos_streak=2 and gone_streak=1 on all_gone, got oos=%d gone=%d", oosStreak, goneStreak)
	}
}

// Regression test for Bug 3 in Watchdog:
// A mispriced ¥0.00 upstream price (100% drop from price_ref_cost_cny=15.0) must be blocked by
// cost_drop_guard_pct, NOT selected as the cheapest healthy source.
func TestP2Challenger_WatchdogCostDropZeroPriceBlocked(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/a/products/SKU-A":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 15.0, "stock": 5, "inStock": true})
		case "/b/products/SKU-ZERO":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-ZERO", "price": 0.0, "stock": 10, "inStock": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wd_zero_drop.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"product":{"path":"` + prefix + `/products/{upstream_sku}"}}`
	}
	supA := seedWatchdogSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedWatchdogSupplier(t, ctx, store, "SupB-Zero", srv.URL, cfgTpl("/b"))

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			supplier_id, upstream_sku, warranty_type, price_ref_cost_cny, cost_drop_guard_pct,
			active, created_at, updated_at
		) VALUES ('P-ZERO-WD', 'ZeroDropWD', 30.0, 'supplier', 'auto', ?, 'SKU-A', 'first_login', 15.0, 40.0, 1, ?, ?)
	`, supA, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-ZERO", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
	}

	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(rep.Results) != 1 || rep.Results[0].UpstreamSKU != "SKU-A" {
		t.Fatalf("Watchdog switched to mispriced price=0.0 SKU-ZERO instead of blocking via cost_drop_guard_pct: got %+v", rep.Results)
	}
}
