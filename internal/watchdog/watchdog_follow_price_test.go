package watchdog

import (
	"context"
	"database/sql"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func fptr(v float64) *float64 { return &v }

func TestRoundPriceUp(t *testing.T) {
	cases := []struct {
		in, want float64
	}{
		{49.58, 49.9},
		{3.5, 3.9},
		{49.9, 49.9},
		{49.91, 50.9},
		{0.5, 0.9},
		{10.0, 10.9},
	}
	for _, tc := range cases {
		if got := roundPriceUp(tc.in); math.Abs(got-tc.want) > 1e-6 {
			t.Fatalf("roundPriceUp(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestComputeFollowPrice(t *testing.T) {
	// 1. Figma case: price=39.9, cost=24.85, minProfit=8, ref=nil, maxCost=20, maxRatio=1.6
	// ref=min(20, 31.9)=20, raw=39.9*24.85/20=49.57575 -> 49.9, ratio=49.9/39.9=1.250626..., newMax=round2(20*1.250626)=25.01
	newPrice, ratio, newMax, ok, reason := computeFollowPrice(39.9, 24.85, 8, nil, fptr(20), 1.6)
	if !ok || reason != "" {
		t.Fatalf("figma case failed: ok=%v reason=%q", ok, reason)
	}
	if math.Abs(newPrice-49.9) > 1e-6 {
		t.Fatalf("figma newPrice=%v, want 49.9", newPrice)
	}
	if newMax == nil || math.Abs(*newMax-25.01) > 0.02 {
		t.Fatalf("figma newMax=%v, want ~25.01 (ratio=%v)", newMax, ratio)
	}

	// 2. Stored ref=20, cost=22 -> 39.9 * 1.1 = 43.89 -> 43.9
	p2, _, m2, ok2, _ := computeFollowPrice(39.9, 22, 8, fptr(20), fptr(20), 1.6)
	if !ok2 || math.Abs(p2-43.9) > 1e-6 || m2 == nil || *m2 < 22 {
		t.Fatalf("stored ref case: ok=%v p=%v max=%v", ok2, p2, m2)
	}

	// 3. Ratio exceeds maxRatio (1.6): cost doubles 20 -> 40
	_, _, _, ok3, reason3 := computeFollowPrice(39.9, 40, 8, fptr(20), fptr(20), 1.6)
	if ok3 || reason3 == "" {
		t.Fatalf("expected ratio cap rejection, got ok=%v reason=%q", ok3, reason3)
	}

	// 4. Cost unchanged (ref=20, newCost=20) -> ok=false ("无需调价")
	_, _, _, ok4, reason4 := computeFollowPrice(39.9, 20, 8, fptr(20), fptr(20), 1.6)
	if ok4 || reason4 == "" {
		t.Fatalf("expected unchanged cost ok=false, got ok=%v reason=%q", ok4, reason4)
	}

	// 5. ref=nil and maxCost=nil -> fallback defaultPrice - minProfit = 39.9 - 8 = 31.9; newCost=35
	// raw = max(39.9*35/31.9=43.777, 35+8=43) -> 43.9
	p5, _, m5, ok5, _ := computeFollowPrice(39.9, 35, 8, nil, nil, 1.6)
	if !ok5 || math.Abs(p5-43.9) > 1e-6 || m5 != nil {
		t.Fatalf("no ref/maxCost fallback: ok=%v p=%v m=%v", ok5, p5, m5)
	}
}

func TestWatchdog_FollowPriceIntegration(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/products/sku-cost-up":
			// 3.55 USD * 7.0 = 24.85 CNY (> max_cost 20)
			_, _ = w.Write([]byte(`{"id":"sku-cost-up","name":"Figma","price":3.55,"stock":15,"inStock":true}`))
		case "/v1/products/sku-oos":
			_, _ = w.Write([]byte(`{"id":"sku-oos","name":"OOS","price":2.0,"stock":0,"inStock":false}`))
		case "/v1/products/sku-too-high":
			// 10 USD * 7.0 = 70 CNY (ratio > 1.6 over ref 20)
			_, _ = w.Write([]byte(`{"id":"sku-too-high","name":"HugeJump","price":10.0,"stock":10,"inStock":true}`))
		case "/v1/products/sku-alert-only":
			_, _ = w.Write([]byte(`{"id":"sku-alert-only","name":"AlertOnly","price":3.55,"stock":10,"inStock":true}`))
		case "/v1/products/sku-protected-cost":
			_, _ = w.Write([]byte(`{"id":"sku-protected-cost","name":"ProtectedCost","price":3.55,"stock":10,"inStock":true}`))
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
		VALUES ('HTTP-Up', 'generic_http', ?, 'sk_fp', '{"fx":7.0,"currency":"USD","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	_ = store.SetSetting(ctx, "watchdog_oos_strategy", "price_hike")
	_ = store.SetSetting(ctx, "watchdog_hike_price_cny", "999")
	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")
	_ = db.EnsurePhase2Migrations(ctx, store.DB)

	// 1. Cost breach under price_hike -> proportional follow price (49.9), NOT 999
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-FOLLOW', 'Figma', 39.9, 'supplier', ?, 'sku-cost-up', 1, 8, 20, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodFollow, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-follow', 'Figma', 39.9, 1, 'online', ?, ?)
	`, accID, prodFollow, nowStr, nowStr)

	// 2. OOS under price_hike -> still 999
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, active, oos_strategy, oos_hike_price_cny, created_at, updated_at)
		VALUES ('P-OOS', 'OOS', 35, 'supplier', ?, 'sku-oos', 1, 5, 1, 'price_hike', 999, ?, ?)
	`, supID, nowStr, nowStr)
	prodOOS, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-oos', 'OOS', 35, 1, 'online', ?, ?)
	`, accID, prodOOS, nowStr, nowStr)

	// 3. Cost breach exceeding maxRatio (1.6) -> no RepriceFn, product unchanged
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-CAP', 'HugeJump', 39.9, 'supplier', ?, 'sku-too-high', 1, 8, 20, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodCap, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-cap', 'HugeJump', 39.9, 1, 'online', ?, ?)
	`, accID, prodCap, nowStr, nowStr)

	// 4. alert_only -> no changes
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-ALERT', 'AlertOnly', 39.9, 'supplier', ?, 'sku-alert-only', 1, 8, 20, 1, 'alert_only', ?, ?)
	`, supID, nowStr, nowStr)
	prodAlert, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-alert', 'AlertOnly', 39.9, 1, 'online', ?, ?)
	`, accID, prodAlert, nowStr, nowStr)

	// 5. oos_protected item hit by cost breach -> repriced to pre_oos * ratio and flags cleared
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, max_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-PROT', 'ProtectedCost', 39.9, 'supplier', ?, 'sku-protected-cost', 1, 8, 20, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	prodProt, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, oos_protected_at, created_at, updated_at)
		VALUES (?, ?, 'item-prot', 'ProtectedCost', 999, 1, 'online', 1, 39.9, ?, ?, ?)
	`, accID, prodProt, nowStr, nowStr, nowStr)

	repriced := map[string]float64{}
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		RepriceFn: func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error {
			repriced[item.ItemID] = newPriceCNY
			return nil
		},
	}

	// ProbeOnly first -> must make ZERO price changes
	if _, err := wd.RunOnceWithOptions(ctx, RunOptions{ProbeOnly: true}); err != nil {
		t.Fatalf("ProbeOnly failed: %v", err)
	}
	if len(repriced) != 0 {
		t.Fatalf("ProbeOnly must not reprice, got %v", repriced)
	}

	// Normal RunOnce
	rep, err := wd.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if rep.PriceFollowed != 2 || rep.PriceProtected != 1 {
		t.Fatalf("unexpected report counts: PriceFollowed=%d PriceProtected=%d", rep.PriceFollowed, rep.PriceProtected)
	}

	// Verify 1: item-follow -> 49.9 (not 999), oos_protected=0, product updated
	if math.Abs(repriced["item-follow"]-49.9) > 1e-6 {
		t.Fatalf("item-follow repriced to %v, want 49.9", repriced["item-follow"])
	}
	var pDef, pMax, pRef float64
	_ = store.Reader().QueryRowContext(ctx, `SELECT default_price_cny, max_cost_cny, price_ref_cost_cny FROM products WHERE id = ?`, prodFollow).Scan(&pDef, &pMax, &pRef)
	if math.Abs(pDef-49.9) > 1e-6 || math.Abs(pMax-25.01) > 0.02 || math.Abs(pRef-24.85) > 1e-6 {
		t.Fatalf("prodFollow DB mismatch: def=%v max=%v ref=%v", pDef, pMax, pRef)
	}
	var followProt int
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_protected FROM platform_items WHERE item_id = 'item-follow'`).Scan(&followProt)
	if followProt != 0 {
		t.Fatalf("item-follow oos_protected=%d, want 0", followProt)
	}

	// Verify 2: item-oos -> 999
	if repriced["item-oos"] != 999 {
		t.Fatalf("item-oos repriced to %v, want 999", repriced["item-oos"])
	}

	// Verify 3 & 4: item-cap and item-alert untouched
	if _, touched := repriced["item-cap"]; touched {
		t.Fatalf("item-cap should not be repriced (over maxRatio)")
	}
	if _, touched := repriced["item-alert"]; touched {
		t.Fatalf("item-alert should not be repriced (alert_only)")
	}
	var capDef float64
	_ = store.Reader().QueryRowContext(ctx, `SELECT default_price_cny FROM products WHERE id = ?`, prodCap).Scan(&capDef)
	if capDef != 39.9 {
		t.Fatalf("prodCap default_price_cny changed to %v, want 39.9", capDef)
	}

	// Verify 5: item-prot restored from pre_oos(39.9)*ratio -> 49.9 and oos_protected cleared
	if math.Abs(repriced["item-prot"]-49.9) > 1e-6 {
		t.Fatalf("item-prot repriced to %v, want 49.9", repriced["item-prot"])
	}
	var protFlag int
	var prePrice sql.NullFloat64
	_ = store.Reader().QueryRowContext(ctx, `SELECT oos_protected, pre_oos_price_cny FROM platform_items WHERE item_id = 'item-prot'`).Scan(&protFlag, &prePrice)
	if protFlag != 0 || prePrice.Valid {
		t.Fatalf("item-prot flags not cleared: oos_protected=%d pre_oos_price_cny=%v", protFlag, prePrice)
	}
}

func TestWatchdog_FollowPrice_ZeroDefaultPrice(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/products/sku-zero-follow":
			// 13.0 CNY (> 14.9 - 3.0 = 11.9, triggers min_profit_breached)
			_, _ = w.Write([]byte(`{"id":"sku-zero-follow","name":"ZeroDefault","price":13.0,"stock":20,"inStock":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc_zf', 'ShopZF', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('HTTP-ZF', 'generic_http', ?, 'sk_zf', '{"fx":1.0,"currency":"CNY","product":{"path":"/products/{upstream_sku}"}}', 1, ?, ?)
	`, srv.URL+"/v1", nowStr, nowStr)
	supID, _ := res.LastInsertId()

	_ = store.SetSetting(ctx, "watchdog_oos_strategy", "price_hike")
	_ = db.EnsurePhase2Migrations(ctx, store.DB)

	// Rule with default_price_cny = 0, price_ref_cost_cny = 10, min_profit_cny = 3, bound to online item at 14.9
	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, margin_guard, min_profit_cny, price_ref_cost_cny, active, oos_strategy, created_at, updated_at)
		VALUES ('P-ZERO-FOLLOW', 'ZeroDefault', 0, 'supplier', ?, 'sku-zero-follow', 1, 3, 10, 1, 'price_hike', ?, ?)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-zero-follow', '在售14.9', 14.9, 1, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert item: %v", err)
	}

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
		t.Fatalf("RunOnce failed: %v", err)
	}
	// effSell = 14.9, ref = 10, newCost = 13 -> raw = max(14.9*13/10=19.37, 13+3=16) = 19.37 -> roundPriceUp = 19.9
	if rep.PriceFollowed != 1 {
		t.Fatalf("expected PriceFollowed=1, got %d (results=%+v)", rep.PriceFollowed, rep.Results)
	}
	if math.Abs(repriced["item-zero-follow"]-19.9) > 1e-6 {
		t.Fatalf("item-zero-follow repriced to %v, want 19.9", repriced["item-zero-follow"])
	}

	var pDef, pRef, itemPrice float64
	_ = store.Reader().QueryRowContext(ctx, `SELECT default_price_cny, price_ref_cost_cny FROM products WHERE id = ?`, prodID).Scan(&pDef, &pRef)
	_ = store.Reader().QueryRowContext(ctx, `SELECT price_cny FROM platform_items WHERE item_id = 'item-zero-follow'`).Scan(&itemPrice)
	if pDef != 0 {
		t.Fatalf("expected products.default_price_cny to remain 0, got %v", pDef)
	}
	if math.Abs(pRef-13.0) > 1e-6 {
		t.Fatalf("expected products.price_ref_cost_cny=13.0, got %v", pRef)
	}
	if math.Abs(itemPrice-19.9) > 1e-6 {
		t.Fatalf("expected platform_items.price_cny=19.9, got %v", itemPrice)
	}
}
