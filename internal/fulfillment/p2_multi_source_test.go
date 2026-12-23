package fulfillment

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func seedFulfillMSAccountAndProduct(
	t *testing.T,
	ctx context.Context,
	store *db.Store,
	skuCode string,
	refCost *float64,
	dropGuardPct float64,
) (accID, prodID int64) {
	t.Helper()
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at)
		VALUES (?, 'ShopMS', 1, 1, ?, ?)
	`, "acc-"+skuCode, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ = res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method, delivery_template,
			warranty_type, margin_guard, min_profit_cny, price_ref_cost_cny, cost_drop_guard_pct,
			active, created_at, updated_at
		) VALUES (?, ?, 30.0, 'supplier', 'auto', '卡密：\n{{codes}}', 'first_login', 1, 3.0, ?, ?, 1, ?, ?)
	`, skuCode, "Prod-"+skuCode, refCost, dropGuardPct, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ = res.LastInsertId()
	return accID, prodID
}

func seedFulfillMSSupplier(t *testing.T, ctx context.Context, store *db.Store, name, baseURL, cfgJSON string) int64 {
	t.Helper()
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES (?, 'generic_http', ?, '', ?, 1, ?, ?)
	`, name, baseURL, cfgJSON, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier %q: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestMultiSource_RuntimeFailoverOnDefinitePrePurchaseError(t *testing.T) {
	ctx := context.Background()
	var (
		supAPurchases atomic.Int32
		supBPurchases atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			// Cheaper (10.0), reports stock=5 on GetProduct, then 409 out_of_stock on Purchase!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 10.0, "stock": 5, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			supAPurchases.Add(1)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "out of stock"})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			// Backup (14.0)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 14.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			supBPurchases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B-1", "status": "delivered", "key": "BACKUP-KEY-001", "cost": 14.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "failover.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-FO", nil, 40)
	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"},"order":{"method":"POST","path":"` + prefix + `/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	}
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))

	if _, err := store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	}); err != nil {
		t.Fatalf("bind A: %v", err)
	}
	if _, err := store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	}); err != nil {
		t.Fatalf("bind B: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-MS-FAILOVER', ?, 'b1', 'conv-1', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	var sent []string
	svc.SendMessage = func(_ context.Context, _ int64, _, _, text string) error {
		sent = append(sent, text)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	rec, err := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err != nil || rec == nil || rec.Status != "delivered" {
		t.Fatalf("expected delivered via backup failover, got rec=%+v err=%v", rec, err)
	}
	if supAPurchases.Load() != 1 || supBPurchases.Load() != 1 {
		t.Fatalf("expected 1 purchase attempt on A and 1 on B, got A=%d B=%d", supAPurchases.Load(), supBPurchases.Load())
	}
	if !strings.Contains(rec.DeliveredContent, "BACKUP-KEY-001") {
		t.Fatalf("unexpected delivered content: %q", rec.DeliveredContent)
	}
	if rec.SupplierID == nil || *rec.SupplierID != supB {
		t.Fatalf("expected fulfillment.supplier_id=%d, got %v", supB, rec.SupplierID)
	}

	slots, err := svc.loadFulfillmentSlots(ctx, store.Reader(), "ORD-MS-FAILOVER", "MS-FO")
	if err != nil || len(slots) != 1 {
		t.Fatalf("loadFulfillmentSlots: len=%d err=%v", len(slots), err)
	}
	if slots[1].SupplierID == nil || *slots[1].SupplierID != supB || slots[1].UpstreamSKU != "SKU-B" {
		t.Fatalf("expected slot 1 locked to SupB/SKU-B, got %+v", slots[1])
	}

	logs, err := store.ListOrderLogs(ctx, orderID, "ORD-MS-FAILOVER", 50)
	if err != nil {
		t.Fatalf("ListOrderLogs: %v", err)
	}
	foundFailoverLog := false
	for _, lg := range logs {
		if strings.Contains(lg.Summary, "自动切换备用货源") {
			foundFailoverLog = true
			break
		}
	}
	if !foundFailoverLog {
		t.Fatalf("expected failover entry in order_operation_logs, got %+v", logs)
	}
}

func TestMultiSource_AmbiguousWithUnsupportedHistoryNeverFailsOver(t *testing.T) {
	ctx := context.Background()
	var (
		supAPurchases atomic.Int32
		supBPurchases atomic.Int32
		supAStock     = 5
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 10.0, "stock": supAStock, "inStock": supAStock > 0})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			call := supAPurchases.Add(1)
			if call == 1 {
				// Attempt 1: 502 ambiguous! SupA does NOT have order_history!
				supAStock = 0 // depleted on upstream!
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "upstream 502"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-A-IDEM", "status": "delivered", "key": "KEY-A", "cost": 10.0})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 12.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			supBPurchases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B-BAD", "status": "delivered", "key": "DOUBLE-BUY-B"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "lock_no_hist.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-LOCK", nil, 40)
	// Notice SupA has NO order_history section -> OrderHistoryProvider returns unsupported!
	cfgA := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/a/balance","balance_path":"balance"},"product":{"path":"/a/products/{upstream_sku}"},"order":{"method":"POST","path":"/a/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	cfgB := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/b/balance","balance_path":"balance"},"product":{"path":"/b/products/{upstream_sku}"},"order":{"method":"POST","path":"/b/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA-NoHist", srv.URL, cfgA)
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB-Healthy", srv.URL, cfgB)

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-LOCK-NOHIST', ?, 'b1', 'conv-lock', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1: 502 ambiguous on SupA -> parked ambiguous & locked to SupA.
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.UpstreamStatus != "ambiguous" {
		t.Fatalf("expected ambiguous park on attempt 1, got rec=%+v err=%v", rec1, err1)
	}
	slots, _ := svc.loadFulfillmentSlots(ctx, store.Reader(), "ORD-LOCK-NOHIST", "MS-LOCK")
	if slots[1].State != "ambiguous" || slots[1].SupplierID == nil || *slots[1].SupplierID != supA {
		t.Fatalf("expected slot 1 locked to SupA in ambiguous state, got %+v", slots[1])
	}

	// Attempt 2: Even though SupA is now stock=0 and SupB is healthy & in-stock,
	// because OrderHistoryProvider is unsupported, retry MUST stay strictly locked to SupA and NEVER fail over to SupB!
	_, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 == nil {
		t.Fatalf("expected attempt 2 blocked on SupA OOS without failing over to SupB")
	}
	if supBPurchases.Load() != 0 {
		t.Fatalf("DOUBLE PURCHASE RISK: SupB must NEVER be called when SupA OrderHistoryProvider is unsupported, got %d calls", supBPurchases.Load())
	}
}

func TestMultiSource_AmbiguousWithConfirmedAbsentSafelyFailsOver(t *testing.T) {
	ctx := context.Background()
	var (
		supAPurchases atomic.Int32
		supBPurchases atomic.Int32
		supAStock     = 5
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 10.0, "stock": supAStock, "inStock": supAStock > 0})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			supAPurchases.Add(1)
			supAStock = 0
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "proxy 502"})
		case r.Method == http.MethodGet && r.URL.Path == "/a/orders":
			// Confirmed absent on SupA!
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []any{}})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 14.0, "stock": 5, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			supBPurchases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B-SAFE", "status": "delivered", "key": "SAFE-B-KEY", "cost": 14.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "confirmed_absent.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-ABS", nil, 40)
	cfgA := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/a/balance","balance_path":"balance"},"product":{"path":"/a/products/{upstream_sku}"},"order":{"method":"POST","path":"/a/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"},"order_history":{"path":"/a/orders","items_path":"orders"}}`
	cfgB := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/b/balance","balance_path":"balance"},"product":{"path":"/b/products/{upstream_sku}"},"order":{"method":"POST","path":"/b/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA-Hist", srv.URL, cfgA)
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB-Bkp", srv.URL, cfgB)

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-CONF-ABSENT', ?, 'b1', 'conv-abs', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.UpstreamStatus != "ambiguous" {
		t.Fatalf("expected ambiguous park on attempt 1, got rec=%+v err=%v", rec1, err1)
	}

	// Attempt 2: ListOrders confirms absent on SupA, SupA is OOS -> safely fails over to SupB!
	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("expected safe failover delivery on attempt 2, got rec=%+v err=%v", rec2, err2)
	}
	if !strings.Contains(rec2.DeliveredContent, "SAFE-B-KEY") || supBPurchases.Load() != 1 {
		t.Fatalf("expected SupB delivery, content=%q bCalls=%d", rec2.DeliveredContent, supBPurchases.Load())
	}
}

func TestMultiSource_MultiQtyPerSlotIsolationAndFailover(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		supALeft = 1
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			// Reports stock=2, actually only 1 left when purchasing slot 2!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 8.0, "stock": 2, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			if supALeft <= 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "out of stock"})
				return
			}
			supALeft--
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-A-1", "status": "delivered", "key": "CARD-A-SLOT1", "cost": 8.0})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 10.0, "stock": 5, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			idem := r.Header.Get("Idempotency-Key")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orderId": fmt.Sprintf("ORD-B-%s", idem[len(idem)-1:]),
				"status":  "delivered",
				"key":     "CARD-B-SLOT2",
				"cost":    10.0,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "mq_failover.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-MQ", nil, 40)
	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"},"order":{"method":"POST","path":"` + prefix + `/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	}
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA-MQ", srv.URL, cfgTpl("/a"))
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB-MQ", srv.URL, cfgTpl("/b"))

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-MS-MQ2', ?, 'b1', 'conv-mq', 50.0, 2, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	var sent []string
	svc.SendMessage = func(_ context.Context, _ int64, _, _, text string) error {
		sent = append(sent, text)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	rec, err := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err != nil || rec == nil || rec.Status != "delivered" {
		t.Fatalf("expected qty=2 order delivered across A+B slots, got rec=%+v err=%v", rec, err)
	}
	if !strings.Contains(rec.DeliveredContent, "CARD-A-SLOT1") || !strings.Contains(rec.DeliveredContent, "CARD-B-SLOT2") {
		t.Fatalf("missing slot cards in delivered content: %q", rec.DeliveredContent)
	}
	if len(sent) != 1 || !rec.MsgSent || !rec.ShipConfirmed {
		t.Fatalf("expected 1 IM message and ShipConfirmed=true, got sent=%d msgSent=%v ship=%v", len(sent), rec.MsgSent, rec.ShipConfirmed)
	}

	slots, err := svc.loadFulfillmentSlots(ctx, store.Reader(), "ORD-MS-MQ2", "MS-MQ")
	if err != nil || len(slots) != 2 {
		t.Fatalf("expected 2 slots, got %d err=%v", len(slots), err)
	}
	if slots[1].SupplierID == nil || *slots[1].SupplierID != supA || slots[1].UpstreamSKU != "SKU-A" {
		t.Fatalf("slot 1 expected SupA/SKU-A, got %+v", slots[1])
	}
	if slots[2].SupplierID == nil || *slots[2].SupplierID != supB || slots[2].UpstreamSKU != "SKU-B" {
		t.Fatalf("slot 2 expected SupB/SKU-B, got %+v", slots[2])
	}
}

func TestMultiSource_CostDropGuardBlocksAnomalousAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	var purchaseCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-DROP":
			// Ref cost 20.0, drop guard 40% -> 4.0 is 80% drop -> blocked!
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-DROP", "price": 4.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost:
			purchaseCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "drop_failclosed.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	refCost := 20.0
	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-DROP", &refCost, 40)
	cfgA := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/a/balance","balance_path":"balance"},"product":{"path":"/a/products/{upstream_sku}"},"order":{"method":"POST","path":"/a/orders","order_id_path":"orderId","content_path":"key"}}`
	supA := seedFulfillMSSupplier(t, ctx, store, "SupDrop", srv.URL, cfgA)
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-DROP", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-MS-DROP', ?, 'b1', 'conv-drop', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}

	rec, fErr := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if fErr == nil || rec == nil || rec.Status != "failed" {
		t.Fatalf("expected fail-closed on cost_drop_anomaly, got rec=%+v err=%v", rec, fErr)
	}
	if purchaseCalls.Load() != 0 {
		t.Fatalf("fail-closed must spend 0, got %d purchase calls", purchaseCalls.Load())
	}
}
