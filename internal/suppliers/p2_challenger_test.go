package suppliers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestP2Challenger_EvaluateBindings_CostDropBoundariesAndZeroPrice(t *testing.T) {
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case "/v1/products/SKU-EXACT":
			// Ref=10.0, guard=40% -> price=6.0 is exact 40.0% drop -> must PASS
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-EXACT", "price": 6.0, "stock": 5, "inStock": true})
		case "/v1/products/SKU-OVER":
			// Ref=10.0, guard=40% -> price=5.99 is 40.1% drop -> must BLOCK
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-OVER", "price": 5.99, "stock": 5, "inStock": true})
		case "/v1/products/SKU-ZERO":
			// Ref=10.0, guard=40% -> price=0.0 is 100% drop (mispriced) -> must BLOCK as cost_drop_anomaly!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-ZERO", "price": 0.0, "stock": 5, "inStock": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "eval_drop_bounds.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/v1/balance","balance_path":"balance"},"product":{"path":"/v1/products/{upstream_sku}"}}`
	supExact := seedMultiSourceSupplier(t, ctx, store, "SupExact", srv.URL, cfg, true)
	supOver := seedMultiSourceSupplier(t, ctx, store, "SupOver", srv.URL, cfg, true)
	supZero := seedMultiSourceSupplier(t, ctx, store, "SupZero", srv.URL, cfg, true)

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			warranty_type, margin_guard, min_profit_cny, price_ref_cost_cny, cost_drop_guard_pct,
			active, created_at, updated_at
		) VALUES ('SKU-DROP-BND', 'DropBound', 30.0, 'supplier', 'auto', 'first_login', 1, 2.0, 10.0, 40.0, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	for _, b := range []db.ProductSupplierBinding{
		{ProductID: prodID, SupplierID: supExact, UpstreamSKU: "SKU-EXACT", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supOver, UpstreamSKU: "SKU-OVER", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
	} {
		if _, cErr := store.CreateProductSupplierBinding(ctx, b); cErr != nil {
			t.Fatalf("create binding %s: %v", b.UpstreamSKU, cErr)
		}
	}

	refCost := 10.0
	prod := &db.Product{
		ID:               prodID,
		SKUCode:          "SKU-DROP-BND",
		DefaultPriceCNY:  30.0,
		DeliveryMode:     "supplier",
		DeliveryMethod:   "auto",
		WarrantyType:     "first_login",
		MarginGuard:      true,
		MinProfitCNY:     2.0,
		PriceRefCostCNY:  &refCost,
		CostDropGuardPct: 40.0,
		Active:           true,
	}

	// 1. Exact 40% drop passes, 40.1% drop is blocked.
	eval1, err := EvaluateBindings(ctx, store, prod, 30.0, 1, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("EvaluateBindings: %v", err)
	}
	if len(eval1.Passing) != 1 || eval1.Selected == nil || eval1.Selected.Binding.UpstreamSKU != "SKU-EXACT" {
		t.Fatalf("expected only SKU-EXACT passing at exact 40%% boundary, got passing=%+v evals=%+v", eval1.Passing, eval1.Evaluations)
	}

	// 2. Regression check: 100% drop to price=0.0 MUST also be blocked by cost_drop_guard_pct, not bypass as cheapest!
	if _, err := store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supZero, UpstreamSKU: "SKU-ZERO", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	}); err != nil {
		t.Fatalf("create zero binding: %v", err)
	}
	eval2, err := EvaluateBindings(ctx, store, prod, 30.0, 1, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("EvaluateBindings with zero price: %v", err)
	}
	if eval2.Selected == nil || eval2.Selected.Binding.UpstreamSKU != "SKU-EXACT" {
		t.Fatalf("price=0.0 (100%% cost drop from ref=10.0) bypassed cost_drop_guard_pct and beat SKU-EXACT: selected=%+v passing=%d", eval2.Selected, len(eval2.Passing))
	}
}

func TestP2Challenger_EvaluateBindings_PriceLookupFalseRankingBalanceNilVsZeroAndUnlinkedCatalog(t *testing.T) {
	ctx := context.Background()
	var catalogCalled atomic.Int32
	var unlinkedProbed atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/catalog":
			catalogCalled.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				map[string]any{"id": "SKU-UNLINKED-CHEAP", "name": "Cheap", "price": 1.0, "stock": 99},
			}})
		case "/products/SKU-UNLINKED-CHEAP":
			unlinkedProbed.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-UNLINKED-CHEAP", "price": 1.0, "stock": 99, "inStock": true})
		case "/priced/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 50.0})
		case "/priced/products/SKU-PRICED":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-PRICED", "price": 19.0, "stock": 5, "inStock": true})
		case "/priced/products/SKU-PRICED-OOS":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-PRICED-OOS", "price": 19.0, "stock": 0, "inStock": false})
		case "/zero-bal/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 0.0})
		case "/zero-bal/products/SKU-ZERO-BAL":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-ZERO-BAL", "price": 5.0, "stock": 10, "inStock": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "eval_misc.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// SupNoLookup: PriceLookup=false, Balance=false (nil balance)
	cfgNoLookup := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"catalog":{"path":"/catalog"},"order":{"method":"POST","path":"/nop/orders"}}`
	// SupPriced: PriceLookup=true, Balance=true (50.0)
	cfgPriced := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/priced/balance","balance_path":"balance"},"product":{"path":"/priced/products/{upstream_sku}"}}`
	// SupNilBal: PriceLookup=true, Balance=true but balance_path omitted (Amount == nil)
	cfgNilBal := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/priced/balance"},"product":{"path":"/priced/products/{upstream_sku}"}}`
	// SupZeroBal: balance=0
	cfgZeroBal := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/zero-bal/balance","balance_path":"balance"},"product":{"path":"/zero-bal/products/{upstream_sku}"}}`

	supNoLookup := seedMultiSourceSupplier(t, ctx, store, "SupNoLookup", srv.URL, cfgNoLookup, true)
	supPriced := seedMultiSourceSupplier(t, ctx, store, "SupPriced", srv.URL, cfgPriced, true)
	supNilBal := seedMultiSourceSupplier(t, ctx, store, "SupNilBal", srv.URL, cfgNilBal, true)
	supZeroBal := seedMultiSourceSupplier(t, ctx, store, "SupZeroBal", srv.URL, cfgZeroBal, true)

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			warranty_type, margin_guard, min_profit_cny, active, created_at, updated_at
		) VALUES ('SKU-RANK', 'RankTest', 30.0, 'supplier', 'instant', 'first_login', 1, 5.0, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Insert:
	// - SupNoLookup at priority=1 (PriceLookup=false -> CostCNY=nil)
	// - SupPriced at priority=10 (PriceLookup=true, price=19.0) -> MUST beat priority=1 unknown-price!
	// - SupNilBal at priority=20 (price=19.0, nil balance) -> valid fallback behind SupPriced!
	// - SupZeroBal at priority=1 (balance=0) -> MUST be blocked with insufficient_balance!
	// - Empty warranty_tier/delivery_method inserted via raw SQL -> MUST be rejected as ineligible_mismatch!
	for _, b := range []db.ProductSupplierBinding{
		{ProductID: prodID, SupplierID: supNoLookup, UpstreamSKU: "SKU-NOLK", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supPriced, UpstreamSKU: "SKU-PRICED", Priority: 10, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supNilBal, UpstreamSKU: "SKU-PRICED", Priority: 20, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supZeroBal, UpstreamSKU: "SKU-ZERO-BAL", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
	} {
		if _, cErr := store.CreateProductSupplierBinding(ctx, b); cErr != nil {
			t.Fatalf("create binding %s: %v", b.UpstreamSKU, cErr)
		}
	}
	// Insert raw binding with empty warranty_tier & empty delivery_method
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO product_supplier_bindings (product_id, supplier_id, upstream_sku, priority, warranty_tier, delivery_method, enabled, verified, created_at, updated_at)
		VALUES (?, ?, 'SKU-EMPTY-SPEC', 1, '', '', 1, 1, ?, ?)
	`, prodID, supPriced, nowStr, nowStr); err != nil {
		t.Fatalf("insert raw empty spec binding: %v", err)
	}

	prod := &db.Product{
		ID:              prodID,
		SKUCode:         "SKU-RANK",
		DefaultPriceCNY: 30.0,
		DeliveryMode:    "supplier",
		DeliveryMethod:  "instant", // normalizes to "auto"
		WarrantyType:    "first_login",
		MarginGuard:     true,
		MinProfitCNY:    5.0,
		Active:          true,
	}

	evalRes, err := EvaluateBindings(ctx, store, prod, 30.0, 1, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("EvaluateBindings: %v", err)
	}
	if catalogCalled.Load() != 0 || unlinkedProbed.Load() != 0 {
		t.Fatalf("EvaluateBindings must never scan unlinked catalog SKUs, got catalog=%d unlinked=%d", catalogCalled.Load(), unlinkedProbed.Load())
	}
	if len(evalRes.Passing) != 3 {
		t.Fatalf("expected 3 passing (SupPriced, SupNilBal, SupNoLookup), got %d (%+v)", len(evalRes.Passing), evalRes.Evaluations)
	}
	// Priced must rank strictly ahead of unknown-price (even though SupNoLookup had priority=1 vs priority=10)!
	if evalRes.Selected == nil || evalRes.Selected.Binding.SupplierID != supPriced {
		t.Fatalf("expected priced SupPriced selected ahead of PriceLookup=false, got %+v", evalRes.Selected)
	}
	if evalRes.Passing[1].Binding.SupplierID != supNilBal {
		t.Fatalf("expected SupNilBal (nil balance, priced) second, got %+v", evalRes.Passing[1])
	}
	if evalRes.Passing[2].Binding.SupplierID != supNoLookup {
		t.Fatalf("expected SupNoLookup (PriceLookup=false, nil cost) last, got %+v", evalRes.Passing[2])
	}

	// Verify zero-balance and empty-spec reasons in Evaluations
	reasonsBySKU := map[string]string{}
	for _, ev := range evalRes.Evaluations {
		reasonsBySKU[ev.Binding.UpstreamSKU] = ev.BlockedReason
	}
	if reasonsBySKU["SKU-ZERO-BAL"] != "insufficient_balance" {
		t.Fatalf("expected balance=0 blocked with insufficient_balance, got %q", reasonsBySKU["SKU-ZERO-BAL"])
	}
	if reasonsBySKU["SKU-EMPTY-SPEC"] != "ineligible_mismatch" {
		t.Fatalf("expected empty warranty_tier/delivery_method rejected as ineligible_mismatch, got %q", reasonsBySKU["SKU-EMPTY-SPEC"])
	}
}
