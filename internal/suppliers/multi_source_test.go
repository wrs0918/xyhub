package suppliers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

func seedMultiSourceSupplier(t *testing.T, ctx context.Context, store *db.Store, name, baseURL, cfgJSON string, enabled bool) int64 {
	t.Helper()
	nowStr := db.FormatUTCTime(db.NowUTC())
	enInt := 0
	if enabled {
		enInt = 1
	}
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES (?, 'generic_http', ?, '', ?, ?, ?, ?)
	`, name, baseURL, cfgJSON, enInt, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier %q: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestEvaluateBindings_StrictEligibilityRankingAndGuards(t *testing.T) {
	ctx := context.Background()
	var (
		mu             sync.Mutex
		probedPaths    = make(map[string]int)
		unlinkedProbed atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		probedPaths[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/supA/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case "/supA/products/SKU-A":
			// Priced 18.0 -> healthy
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "name": "ProdA", "price": 18.0, "stock": 5, "inStock": true})
		case "/supB/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case "/supB/products/SKU-B":
			// Priced 12.0 -> cheaper healthy winner
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "name": "ProdB", "price": 12.0, "stock": 8, "inStock": true})
		case "/supC/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case "/supC/products/SKU-DROP":
			// Ref cost is 15.0, drop guard is 40% -> 5.0 is a 66.7% drop -> blocked!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-DROP", "name": "ProdDrop", "price": 5.0, "stock": 10, "inStock": true})
		case "/supD/products/SKU-UNVERIFIED", "/supD/products/SKU-MISMATCH-TIER", "/supD/products/SKU-MISMATCH-DM":
			unlinkedProbed.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "BAD", "name": "Bad", "price": 1.0, "stock": 99, "inStock": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"}}`
	}
	supA := seedMultiSourceSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/supA"), true)
	supB := seedMultiSourceSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/supB"), true)
	supC := seedMultiSourceSupplier(t, ctx, store, "SupC", srv.URL, cfgTpl("/supC"), true)
	supD := seedMultiSourceSupplier(t, ctx, store, "SupD", srv.URL, cfgTpl("/supD"), true)

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			warranty_type, margin_guard, min_profit_cny, max_cost_cny,
			price_ref_cost_cny, cost_drop_guard_pct, active, created_at, updated_at
		) VALUES ('SKU-MS-1', 'MultiSourceItem', 30.0, 'supplier', 'auto', 'first_login', 1, 5.0, 25.0, 15.0, 40.0, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Create bindings:
	// 1. SupA (priority 1, cost 18)
	// 2. SupB (priority 2, cost 12) -> cheapest passing!
	// 3. SupC (priority 1, cost 5) -> blocked by cost_drop_anomaly!
	// 4. SupD unverified -> must NOT be probed
	// 5. SupD mismatched warranty_tier ('full_period' != 'first_login') -> must NOT be probed
	// 6. SupD mismatched delivery_method ('email' != 'auto') -> must NOT be probed
	for _, b := range []db.ProductSupplierBinding{
		{ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supC, UpstreamSKU: "SKU-DROP", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supD, UpstreamSKU: "SKU-UNVERIFIED", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: false},
		{ProductID: prodID, SupplierID: supD, UpstreamSKU: "SKU-MISMATCH-TIER", Priority: 1, WarrantyTier: "full_period", DeliveryMethod: "auto", Enabled: true, Verified: true},
		{ProductID: prodID, SupplierID: supD, UpstreamSKU: "SKU-MISMATCH-DM", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "email", Enabled: true, Verified: true},
	} {
		if _, cErr := store.CreateProductSupplierBinding(ctx, b); cErr != nil {
			t.Fatalf("CreateProductSupplierBinding(%s): %v", b.UpstreamSKU, cErr)
		}
	}

	refCost := 15.0
	maxCost := 25.0
	prod := &db.Product{
		ID:               prodID,
		SKUCode:          "SKU-MS-1",
		Name:             "MultiSourceItem",
		DefaultPriceCNY:  30.0,
		DeliveryMode:     "supplier",
		DeliveryMethod:   "auto",
		WarrantyType:     "first_login",
		MarginGuard:      true,
		MinProfitCNY:     5.0,
		MaxCostCNY:       &maxCost,
		PriceRefCostCNY:  &refCost,
		CostDropGuardPct: 40.0,
		Active:           true,
	}

	evalRes, err := EvaluateBindings(ctx, store, prod, 30.0, 1, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("EvaluateBindings: %v", err)
	}
	if unlinkedProbed.Load() != 0 {
		t.Fatalf("unverified or mismatched bindings MUST NEVER be probed, got %d probes", unlinkedProbed.Load())
	}
	if len(evalRes.Passing) != 2 {
		t.Fatalf("expected 2 passing candidates (SupB, SupA), got %d (evals=%+v)", len(evalRes.Passing), evalRes.Evaluations)
	}
	if evalRes.Selected == nil || evalRes.Selected.Binding.SupplierID != supB || evalRes.Selected.Binding.UpstreamSKU != "SKU-B" {
		t.Fatalf("expected SupB (SKU-B, cost 12) selected, got %+v", evalRes.Selected)
	}
	if evalRes.Passing[1].Binding.SupplierID != supA {
		t.Fatalf("expected SupA second in passing list, got %+v", evalRes.Passing[1])
	}

	// Verify telemetry persisted back to product_supplier_bindings.
	bindings, err := store.ListProductSupplierBindings(ctx, prodID)
	if err != nil {
		t.Fatalf("ListProductSupplierBindings: %v", err)
	}
	bySKU := make(map[string]db.ProductSupplierBinding, len(bindings))
	for _, b := range bindings {
		bySKU[b.UpstreamSKU] = b
	}
	if bySKU["SKU-B"].LastCostCNY == nil || *bySKU["SKU-B"].LastCostCNY != 12.0 || bySKU["SKU-B"].LastStock == nil || *bySKU["SKU-B"].LastStock != 8 {
		t.Fatalf("SKU-B telemetry not persisted: %+v", bySKU["SKU-B"])
	}
	if bySKU["SKU-DROP"].LastError == "" {
		t.Fatalf("SKU-DROP expected cost_drop_anomaly last_error persisted, got empty")
	}
}

func TestEvaluateBindings_FailClosedAndNoLegacyFallbackWhenBindingsExist(t *testing.T) {
	ctx := context.Background()
	var purchaseCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 0.0})
		case "/v1/products/SKU-LEGACY":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-LEGACY", "price": 5.0, "stock": 10, "inStock": true})
		case "/v1/products/SKU-OOS":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-OOS", "price": 10.0, "stock": 0, "inStock": false})
		default:
			purchaseCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "failclosed.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/v1/balance","balance_path":"balance"},"product":{"path":"/v1/products/{upstream_sku}"}}`
	supID := seedMultiSourceSupplier(t, ctx, store, "SupFC", srv.URL, cfg, true)
	nowStr := db.FormatUTCTime(time.Now().UTC())

	// Product A: 0 rows in product_supplier_bindings -> legacy fallback works.
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('SKU-NO-BIND', 'NoBind', 20.0, 'supplier', ?, 'SKU-LEGACY', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodNoBindID, _ := res.LastInsertId()
	// Delete auto-backfill if any (there wasn't any since inserted after Open, so 0 bindings exist).
	prodNoBind := &db.Product{
		ID:              prodNoBindID,
		SKUCode:         "SKU-NO-BIND",
		DefaultPriceCNY: 20.0,
		DeliveryMode:    "supplier",
		SupplierID:      &supID,
		UpstreamSKU:     "SKU-LEGACY",
		WarrantyType:    "first_login",
	}
	evalLegacy, err := EvaluateBindings(ctx, store, prodNoBind, 20.0, 1, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("EvaluateBindings legacy: %v", err)
	}
	// Balance is 0.0 -> blocked with insufficient_balance (fail closed, 0 passing).
	if len(evalLegacy.Passing) != 0 || evalLegacy.BlockedReason != "insufficient_balance" {
		t.Fatalf("expected legacy fail-closed insufficient_balance, got passing=%d reason=%q", len(evalLegacy.Passing), evalLegacy.BlockedReason)
	}

	// Product B: has a disabled binding in product_supplier_bindings AND legacy supplier_id set ->
	// MUST NOT fall back to legacy supplier_id when >=1 row exists in product_supplier_bindings!
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('SKU-HAS-DIS', 'HasDis', 20.0, 'supplier', ?, 'SKU-LEGACY', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodHasDisID, _ := res.LastInsertId()
	if _, cErr := store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID:      prodHasDisID,
		SupplierID:     supID,
		UpstreamSKU:    "SKU-OOS",
		Priority:       1,
		WarrantyTier:   "first_login",
		DeliveryMethod: "auto",
		Enabled:        false,
		Verified:       true,
	}); cErr != nil {
		t.Fatalf("create disabled binding: %v", cErr)
	}
	prodHasDis := &db.Product{
		ID:              prodHasDisID,
		SKUCode:         "SKU-HAS-DIS",
		DefaultPriceCNY: 20.0,
		DeliveryMode:    "supplier",
		SupplierID:      &supID,
		UpstreamSKU:     "SKU-LEGACY",
		WarrantyType:    "first_login",
	}
	evalDis, err := EvaluateBindings(ctx, store, prodHasDis, 20.0, 1, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("EvaluateBindings disabled: %v", err)
	}
	if len(evalDis.Passing) != 0 || evalDis.BlockedReason != "no_eligible_binding" {
		t.Fatalf("expected no_eligible_binding when bindings exist (no legacy fallback), got passing=%d reason=%q", len(evalDis.Passing), evalDis.BlockedReason)
	}
	if purchaseCalls.Load() != 0 {
		t.Fatalf("EvaluateBindings must never purchase, got %d calls", purchaseCalls.Load())
	}
}

func TestReconcileSlotBeforeRetry_DistinguishesUnsupportedVsConfirmedAbsent(t *testing.T) {
	ctx := context.Background()

	ordersResp := []map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": ordersResp})
		case "/missing-history":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Adapter without order_history -> ReconcileOutcomeUnsupported
	supNoHist := &db.Supplier{
		ID:         1,
		Name:       "NoHist",
		Adapter:    "generic_http",
		BaseURL:    srv.URL,
		ConfigJSON: `{"auth":{"type":"none"}}`,
		Enabled:    true,
	}
	adpNoHist, err := BuildAdapter(supNoHist, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}
	_, out1, err1 := ReconcileSlotBeforeRetry(ctx, adpNoHist, nil, "xy-1-default-1", "1")
	if out1 != ReconcileOutcomeUnsupported || err1 != nil {
		t.Fatalf("expected ReconcileOutcomeUnsupported, got out=%v err=%v", out1, err1)
	}

	// 2. Adapter with order_history returning 404 -> ReconcileOutcomeUnsupported
	sup404Hist := &db.Supplier{
		ID:         2,
		Name:       "404Hist",
		Adapter:    "generic_http",
		BaseURL:    srv.URL,
		ConfigJSON: `{"auth":{"type":"none"},"order_history":{"path":"/missing-history"}}`,
		Enabled:    true,
	}
	adp404, _ := BuildAdapter(sup404Hist, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	_, out2, err2 := ReconcileSlotBeforeRetry(ctx, adp404, nil, "xy-1-default-1", "1")
	if out2 != ReconcileOutcomeUnsupported || err2 != nil {
		t.Fatalf("expected ReconcileOutcomeUnsupported on 404, got out=%v err=%v", out2, err2)
	}

	// 3. Adapter with order_history returning empty list -> ReconcileOutcomeConfirmedAbsent
	supWithHist := &db.Supplier{
		ID:         3,
		Name:       "WithHist",
		Adapter:    "generic_http",
		BaseURL:    srv.URL,
		ConfigJSON: `{"auth":{"type":"none"},"order_history":{"path":"/orders","items_path":"orders"}}`,
		Enabled:    true,
	}
	adpWithHist, _ := BuildAdapter(supWithHist, WithHTTPClient(srv.Client()), WithAllowPrivate(true))
	_, out3, err3 := ReconcileSlotBeforeRetry(ctx, adpWithHist, nil, "xy-1-default-1", "1")
	if out3 != ReconcileOutcomeConfirmedAbsent || err3 != nil {
		t.Fatalf("expected ReconcileOutcomeConfirmedAbsent, got out=%v err=%v", out3, err3)
	}

	// 4. Adapter with order_history returning cancelled match -> ReconcileOutcomeConfirmedAbsent
	ordersResp = []map[string]any{
		{"orderId": "UP-CANCEL", "idempotencyKey": "xy-1-default-1", "status": "cancelled"},
	}
	_, out4, err4 := ReconcileSlotBeforeRetry(ctx, adpWithHist, nil, "xy-1-default-1", "1")
	if out4 != ReconcileOutcomeConfirmedAbsent || err4 != nil {
		t.Fatalf("expected ReconcileOutcomeConfirmedAbsent for cancelled, got out=%v err=%v", out4, err4)
	}

	// 5. Adapter with order_history returning delivered match -> ReconcileOutcomeDelivered
	ordersResp = []map[string]any{
		{"orderId": "UP-OK", "idempotencyKey": "xy-1-default-1", "status": "delivered", "content": "KEY-123", "cost": 9.5},
	}
	del5, out5, err5 := ReconcileSlotBeforeRetry(ctx, adpWithHist, nil, "xy-1-default-1", "1")
	if out5 != ReconcileOutcomeDelivered || err5 != nil || del5 == nil || del5.Content != "KEY-123" {
		t.Fatalf("expected ReconcileOutcomeDelivered, got del=%+v out=%v err=%v", del5, out5, err5)
	}
}

func TestCountActiveProductsForSupplier_IncludesBindings(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "count.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	sup1 := seedMultiSourceSupplier(t, ctx, store, "Sup1", "https://example.com", `{}`, true)
	sup2 := seedMultiSourceSupplier(t, ctx, store, "Sup2", "https://example.com", `{}`, true)
	nowStr := db.FormatUTCTime(time.Now().UTC())

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('SKU-CNT', 'CntProd', 20, 'supplier', ?, 'UP-1', 1, ?, ?)
	`, sup1, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	if _, err := store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: sup2, UpstreamSKU: "UP-2", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: false,
	}); err != nil {
		t.Fatalf("create binding: %v", err)
	}

	if got := countActiveProductsForSupplier(ctx, store, sup2); got != 1 {
		t.Fatalf("expected countActiveProductsForSupplier(sup2)=1 via product_supplier_bindings, got %d", got)
	}
	// Verify type reference so types import stays clean even if refactored.
	_ = types.SupplierError{}
}
