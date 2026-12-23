package fulfillment

import (
	"context"
	"encoding/json"
	"errors"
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

func TestP2Challenger_ConcurrentMultiSourceFulfillmentIdempotency(t *testing.T) {
	ctx := context.Background()
	var (
		supAPurchases atomic.Int32
		supBPurchases atomic.Int32
		imSent        atomic.Int32
		shipConfirmed atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 18.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			supAPurchases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-A", "status": "delivered", "key": "KEY-A", "cost": 18.0})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 9.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			supBPurchases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B-1", "status": "delivered", "key": "KEY-B-CHEAP", "cost": 9.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "concurrent_ms.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-CONC", nil, 40)
	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"},"order":{"method":"POST","path":"` + prefix + `/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	}
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	// Seed twin order rows with distinct raw order_no that normalize to the same canonical order_no ("sellauth-ORD-CONC-1")
	res1, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-CONC-1', ?, 'b1', 'conv-1', 30.0, 1, 'paid', 'live', 'sellauth', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert twin order 1: %v", err)
	}
	oid1, _ := res1.LastInsertId()
	res2, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'sellauth-ORD-CONC-1', ?, 'b1', 'conv-1', 30.0, 1, 'paid', 'live', 'sellauth', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert twin order 2: %v", err)
	}
	oid2, _ := res2.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		imSent.Add(1)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		shipConfirmed.Add(1)
		return nil
	}

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			target := oid1
			if idx%2 == 1 {
				target = oid2
			}
			rec, fErr := svc.Fulfill(ctx, target, FulfillOptions{})
			if fErr != nil || rec == nil || rec.Status != "delivered" {
				errs <- fmt.Errorf("worker %d failed: rec=%+v err=%v", idx, rec, fErr)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}

	if supAPurchases.Load() != 0 || supBPurchases.Load() != 1 {
		t.Fatalf("expected exactly 1 purchase on cheapest SupB and 0 on SupA, got A=%d B=%d", supAPurchases.Load(), supBPurchases.Load())
	}
	if imSent.Load() != 0 || shipConfirmed.Load() != 0 {
		t.Fatalf("expected 0 Xianyu IM/ConfirmShipment for sellauth twin orders, got im=%d ship=%d", imSent.Load(), shipConfirmed.Load())
	}
	var fulCount int
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM fulfillments WHERE order_no = 'sellauth-ORD-CONC-1'`).Scan(&fulCount)
	if fulCount != 1 {
		t.Fatalf("expected exactly 1 fulfillment row for twin sellauth orders, got %d", fulCount)
	}

	// Also test 12 concurrent goroutines on a Xianyu order -> exactly 1 purchase, 1 IM send, 1 ConfirmShipment.
	resXY, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-CONC-XY', ?, 'b1', 'conv-xy', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert xianyu order: %v", err)
	}
	oidXY, _ := resXY.LastInsertId()
	var wgXY sync.WaitGroup
	errsXY := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wgXY.Add(1)
		go func(idx int) {
			defer wgXY.Done()
			rec, fErr := svc.Fulfill(ctx, oidXY, FulfillOptions{})
			if fErr != nil || rec == nil || rec.Status != "delivered" {
				errsXY <- fmt.Errorf("xy worker %d failed: rec=%+v err=%v", idx, rec, fErr)
			}
		}(i)
	}
	wgXY.Wait()
	close(errsXY)
	for e := range errsXY {
		t.Fatal(e)
	}
	if supAPurchases.Load() != 0 || supBPurchases.Load() != 2 {
		t.Fatalf("expected total 2 purchases on SupB (1 sellauth + 1 xianyu) and 0 on SupA, got A=%d B=%d", supAPurchases.Load(), supBPurchases.Load())
	}
	if imSent.Load() != 1 || shipConfirmed.Load() != 1 {
		t.Fatalf("expected exactly 1 IM send and 1 ConfirmShipment for xianyu concurrent order, got im=%d ship=%d", imSent.Load(), shipConfirmed.Load())
	}
}

func TestP2Challenger_QtyGT1PartialFailureMsgSentNonRollbackAndResume(t *testing.T) {
	ctx := context.Background()
	var (
		mu          sync.Mutex
		supALeft    = 1
		supBBalance = 0.0
		supAPurch   atomic.Int32
		supBPurch   atomic.Int32
		sentMsgs    []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 8.0, "stock": supALeft + 1, "inStock": supALeft > 0})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			supAPurch.Add(1)
			if supALeft <= 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "out of stock"})
				return
			}
			supALeft--
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-A-1", "status": "delivered", "key": "CARD-A-1", "cost": 8.0})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": supBBalance})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 10.0, "stock": 5, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			supBPurch.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B-2", "status": "delivered", "key": "CARD-B-2", "cost": 10.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "partial_resume.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-PART", nil, 40)
	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"},"order":{"method":"POST","path":"` + prefix + `/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	}
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-MS-PART2', ?, 'b1', 'conv-p', 50.0, 2, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, text string) error {
		mu.Lock()
		sentMsgs = append(sentMsgs, text)
		mu.Unlock()
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1: Slot 1 delivered on SupA (CARD-A-1), Slot 2 fails over to SupB whose balance=0 -> partial failure!
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.Status != "failed" || !rec1.MsgSent || rec1.UpstreamStatus != "partial" {
		t.Fatalf("expected failed partial with MsgSent=true, got rec=%+v err=%v", rec1, err1)
	}
	if len(sentMsgs) != 1 || !strings.Contains(sentMsgs[0], "CARD-A-1") {
		t.Fatalf("expected 1 partial IM containing CARD-A-1, got %v", sentMsgs)
	}

	// IRON RED LINE: msg_sent == 1 MUST block RollbackOrderStock / RollbackStockBatch!
	if _, rbErr := svc.RollbackOrderStock(ctx, orderID, "admin", "test rollback"); !errors.Is(rbErr, ErrPlaintextAlreadySent) {
		t.Fatalf("expected ErrPlaintextAlreadySent when msg_sent==1, got %v", rbErr)
	}

	// Top up SupB and retry -> MUST NOT re-purchase Slot 1 or re-send CARD-A-1; buys only Slot 2 from SupB & sends CARD-B-2!
	mu.Lock()
	supBBalance = 100.0
	supAPurchBefore := supAPurch.Load()
	mu.Unlock()

	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("expected delivered on partial resume, got rec=%+v err=%v", rec2, err2)
	}
	if supAPurch.Load() != supAPurchBefore || supBPurch.Load() != 1 {
		t.Fatalf("expected Slot 1 NOT re-purchased and 1 purchase on SupB, got A_before=%d A_after=%d B=%d",
			supAPurchBefore, supAPurch.Load(), supBPurch.Load())
	}
	if len(sentMsgs) != 2 || strings.Contains(sentMsgs[1], "CARD-A-1") || !strings.Contains(sentMsgs[1], "CARD-B-2") {
		t.Fatalf("expected 2nd IM to contain ONLY unsent CARD-B-2, got %v", sentMsgs)
	}
	if !strings.Contains(rec2.DeliveredContent, "CARD-A-1") || !strings.Contains(rec2.DeliveredContent, "CARD-B-2") {
		t.Fatalf("expected combined DeliveredContent with both cards, got %q", rec2.DeliveredContent)
	}
}

// Regression test for Bug 1:
// When ReconcileOutcomeConfirmedAbsent confirms an ambiguous attempt on SupA never created an order,
// upstream_status='ambiguous' and slot.state='ambiguous' must be cleared so a subsequent definite
// pre-purchase failure on SupB (which lacks OrderHistoryProvider) does NOT permanently lock the order to SupB!
func TestP2Challenger_ConfirmedAbsentClearsStaleAmbiguousState(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		supAMode = "502" // "502" -> "oos" -> "healthy"
		supBMode = "oos" // always OOS on Purchase
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		mA := supAMode
		mB := supBMode
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			stock := 5
			if mA == "oos" {
				stock = 0
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 10.0, "stock": stock, "inStock": stock > 0})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			if mA == "502" {
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "proxy 502"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-A-RECOVERED", "status": "delivered", "key": "KEY-A-RECOVERED", "cost": 10.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []any{}})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 12.0, "stock": 5, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			if mB == "oos" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "out of stock"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B", "status": "delivered", "key": "KEY-B", "cost": 12.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "stale_ambig.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-STALE", nil, 40)
	cfgA := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/a/balance","balance_path":"balance"},"product":{"path":"/a/products/{upstream_sku}"},"order":{"method":"POST","path":"/a/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"},"order_history":{"path":"/a/orders","items_path":"orders"}}`
	cfgB := `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/b/balance","balance_path":"balance"},"product":{"path":"/b/products/{upstream_sku}"},"order":{"method":"POST","path":"/b/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA-Hist", srv.URL, cfgA)
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB-NoHist", srv.URL, cfgB)

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-STALE-AMBIG', ?, 'b1', 'conv-sa', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1: SupA returns 502 ambiguous
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.UpstreamStatus != "ambiguous" {
		t.Fatalf("attempt 1 expected ambiguous park, got rec=%+v err=%v", rec1, err1)
	}

	// Attempt 2: SupA ListOrders confirms absent AND SupA is OOS; fails over to SupB which returns definite 409 out_of_stock
	mu.Lock()
	supAMode = "oos"
	mu.Unlock()
	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 == nil || rec2 == nil || rec2.Status != "failed" {
		t.Fatalf("attempt 2 expected failed on SupB 409, got rec=%+v err=%v", rec2, err2)
	}
	if rec2.UpstreamStatus == "ambiguous" {
		t.Fatalf("BUG: upstream_status remained 'ambiguous' after SupA ConfirmedAbsent and SupB definite 409 out_of_stock!")
	}

	// Attempt 3: SupA restocks -> MUST succeed via SupA instead of falsely locking onto SupB!
	mu.Lock()
	supAMode = "healthy"
	mu.Unlock()
	rec3, err3 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err3 != nil || rec3 == nil || rec3.Status != "delivered" || !strings.Contains(rec3.DeliveredContent, "KEY-A-RECOVERED") {
		t.Fatalf("expected attempt 3 to recover via SupA, got rec=%+v err=%v", rec3, err3)
	}
}

// Regression test for Bug 2:
// In qty>=3 per-slot mode, a strictLocked slot (prior ambiguous on SupB without OrderHistoryProvider)
// only purchases Quantity: 1 for that slot, so its Preflight must check stock>=1 and single-slot budget,
// NOT remNeed (>1) across other fresh slots handled by SupC.
func TestP2Challenger_StrictLockedSlotPreflightsSingleUnitInQty3(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		supALeft = 1
		supBMode = "502" // first 502 ambiguous, then has stock=1 & balance=15 (enough for 1 unit at price=10, NOT 2!)
		supCOn   = false
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/a/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/a/products/SKU-A":
			st := 0
			if supALeft > 0 {
				st = 3
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-A", "price": 8.0, "stock": st, "inStock": supALeft > 0})
		case r.Method == http.MethodPost && r.URL.Path == "/a/orders":
			if supALeft <= 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "out of stock"})
				return
			}
			supALeft--
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-A-1", "status": "delivered", "key": "CARD-A-S1", "cost": 8.0})

		case r.Method == http.MethodGet && r.URL.Path == "/b/balance":
			bal := 100.0
			if supBMode == "recover" {
				bal = 15.0 // enough for 1 unit (price=10), NOT 2 units (20)!
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": bal})
		case r.Method == http.MethodGet && r.URL.Path == "/b/products/SKU-B":
			st := 5
			if supBMode == "recover" {
				st = 1 // enough for 1 unit (Slot 2), NOT 2 units!
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-B", "price": 10.0, "stock": st, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/b/orders":
			if supBMode == "502" {
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "502"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-B-2", "status": "delivered", "key": "CARD-B-S2", "cost": 10.0})

		case r.Method == http.MethodGet && r.URL.Path == "/c/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/c/products/SKU-C":
			st := 0
			if supCOn {
				st = 10
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-C", "price": 12.0, "stock": st, "inStock": supCOn})
		case r.Method == http.MethodPost && r.URL.Path == "/c/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "ORD-C-3", "status": "delivered", "key": "CARD-C-S3", "cost": 12.0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "qty3_strict.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	accID, prodID := seedFulfillMSAccountAndProduct(t, ctx, store, "MS-Q3", nil, 40)
	cfgTpl := func(prefix string) string {
		return `{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"` + prefix + `/balance","balance_path":"balance"},"product":{"path":"` + prefix + `/products/{upstream_sku}"},"order":{"method":"POST","path":"` + prefix + `/orders","order_id_path":"orderId","content_path":"key","cost_path":"cost"}}`
	}
	supA := seedFulfillMSSupplier(t, ctx, store, "SupA", srv.URL, cfgTpl("/a"))
	supB := seedFulfillMSSupplier(t, ctx, store, "SupB", srv.URL, cfgTpl("/b"))
	supC := seedFulfillMSSupplier(t, ctx, store, "SupC", srv.URL, cfgTpl("/c"))

	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supA, UpstreamSKU: "SKU-A", Priority: 1, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supB, UpstreamSKU: "SKU-B", Priority: 2, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})
	_, _ = store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID: prodID, SupplierID: supC, UpstreamSKU: "SKU-C", Priority: 3, WarrantyTier: "first_login", DeliveryMethod: "auto", Enabled: true, Verified: true,
	})

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-MS-Q3', ?, 'b1', 'conv-q3', 60.0, 3, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1: Slot 1 delivered on SupA, Slot 2 fails over to SupB -> 502 ambiguous
	_, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil {
		t.Fatalf("expected attempt 1 to fail on Slot 2 502 ambiguous")
	}

	// Attempt 2: SupB has stock=1 & balance=15 (enough for Slot 2 ONLY), SupC has stock=10 for Slot 3.
	mu.Lock()
	supBMode = "recover"
	supCOn = true
	mu.Unlock()

	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("expected qty=3 order delivered (Slot1=SupA, Slot2=SupB(stock=1), Slot3=SupC), got rec=%+v err=%v", rec2, err2)
	}
	if !strings.Contains(rec2.DeliveredContent, "CARD-A-S1") ||
		!strings.Contains(rec2.DeliveredContent, "CARD-B-S2") ||
		!strings.Contains(rec2.DeliveredContent, "CARD-C-S3") {
		t.Fatalf("missing delivered slot cards: %q", rec2.DeliveredContent)
	}
}
