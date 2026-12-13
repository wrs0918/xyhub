package fulfillment

import (
	"context"
	"database/sql"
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
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestStage1_100GoroutineCompositeIdempotencyAndZeroLockLeak(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "idem100.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if err := store.SetSetting(ctx, "automation_enabled", "true"); err != nil {
		t.Fatalf("set automation_enabled: %v", err)
	}
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('seller-100', 'Shop100', 1, 1, ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-100-PRO', 'Pro会员月卡', 'stock', '{{buyer_nick}}您好，您的卡密：{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	for i := 1; i <= 10; i++ {
		if _, err := store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`,
			prodID, fmt.Sprintf("CARD-100-%03d", i), nowStr); err != nil {
			t.Fatalf("insert stock: %v", err)
		}
	}

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, '5127635378241018940', ?, 'item-100', 'Pro会员月卡', 'buyer-100', '闲鱼小张', 'conv-100', 29.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.StartWorkers(ctx, 8, 256)
	defer svc.StopWorkers()

	var sendCalls, shipCalls atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		sendCalls.Add(1)
		time.Sleep(5 * time.Millisecond)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		shipCalls.Add(1)
		return nil
	}

	// Hammer simultaneously from 100 goroutines mixing synchronous Fulfill and async Enqueue!
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(100)
	for g := 0; g < 100; g++ {
		idx := g
		go func() {
			defer wg.Done()
			<-startGate
			if idx%5 == 0 {
				svc.Enqueue(orderID, FulfillOptions{})
			}
			rec, fErr := svc.Fulfill(ctx, orderID, FulfillOptions{})
			if fErr != nil {
				t.Errorf("goroutine %d Fulfill error: %v", idx, fErr)
				return
			}
			if rec == nil || rec.Status != "delivered" {
				t.Errorf("goroutine %d unexpected status: %+v", idx, rec)
			}
		}()
	}
	close(startGate)
	wg.Wait()

	if sendCalls.Load() != 1 || shipCalls.Load() != 1 {
		t.Fatalf("expected exact 1 send & 1 ship under 100-goroutine contention, got send=%d ship=%d", sendCalls.Load(), shipCalls.Load())
	}

	var consumed, locked, available int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE status = 'consumed' AND consumed_at IS NOT NULL`).Scan(&consumed)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE status = 'locked'`).Scan(&locked)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE status = 'available' AND consumed_at IS NULL`).Scan(&available)
	if consumed != 1 || locked != 0 || available != 9 {
		t.Fatalf("2-phase stock conservation mismatch: consumed=%d locked=%d available=%d", consumed, locked, available)
	}

	var fOrderNo, fSKUKey string
	var slotCount int
	_ = store.DB.QueryRowContext(ctx, `SELECT order_no, sku_key FROM fulfillments WHERE order_id = ?`, orderID).Scan(&fOrderNo, &fSKUKey)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fulfillment_slots WHERE order_no = '5127635378241018940' AND sku_key = 'SKU-100-PRO' AND state = 'delivered'`).Scan(&slotCount)
	if fOrderNo != "5127635378241018940" || fSKUKey != "SKU-100-PRO" || slotCount != 1 {
		t.Fatalf("unexpected persisted composite keys or slot ledger: order_no=%q sku_key=%q slots=%d", fOrderNo, fSKUKey, slotCount)
	}

	// Verify CanonicalOrderNo & ResolveSKUKey contracts.
	if got := CanonicalOrderNo("sellauth", " INV-901 "); got != "sellauth-INV-901" {
		t.Fatalf("CanonicalOrderNo sellauth = %q", got)
	}
	if got := CanonicalOrderNo("sellauth", "sellauth-INV-901"); got != "sellauth-INV-901" {
		t.Fatalf("CanonicalOrderNo sellauth idempotent = %q", got)
	}
	if got := CanonicalOrderNo("ggsel", "digiseller-7788"); got != "digiseller-7788" {
		t.Fatalf("CanonicalOrderNo ggsel/digiseller = %q", got)
	}
	if got := CanonicalOrderNo("xianyu", "   "); got != "" {
		t.Fatalf("expected empty CanonicalOrderNo for blank input, got %q", got)
	}
	specKey := ResolveSKUKey(&db.Order{ItemID: "item-1"}, nil, "独享季卡")
	if !strings.HasPrefix(specKey, "spec:") {
		t.Fatalf("expected spec: hash key when product is nil, got %q", specKey)
	}

	// Verify zero ref-counted lock memory leak once all goroutines settle.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.locksMu.Lock()
		n := len(svc.locks)
		svc.locksMu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	svc.locksMu.Lock()
	remLocks := len(svc.locks)
	svc.locksMu.Unlock()
	if remLocks != 0 {
		t.Fatalf("expected 0 in-memory lock entries after completion, got %d", remLocks)
	}
}

func TestStage1_MultiQtyFulfillmentSlotsRelationalRecoveryZeroDoubleSpend(t *testing.T) {
	ctx := context.Background()
	var (
		mu             sync.Mutex
		idemHits       = make(map[string]int)
		upstreamIssued int
	)

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/products/UP-PRO":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "UP-PRO", "name": "Pro", "price": 3.0, "stock": 20, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			idem := r.Header.Get("Idempotency-Key")
			mu.Lock()
			idemHits[idem]++
			hit := idemHits[idem]
			// Fault-inject slot 3 on attempt 1!
			if idem == "xy-ORD-SLOT-4-SKU-SLOT-3" && hit == 1 {
				mu.Unlock()
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "gateway 502"})
				return
			}
			upstreamIssued++
			n := upstreamIssued
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orderId": fmt.Sprintf("UP-SLOT-%d", n),
				"status":  "completed",
				"key":     fmt.Sprintf("SLOT-SECRET-%d", n),
				"cost":    3.0,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "slots.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-s', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	supCfg := `{
		"currency": "CNY", "fx": 1, "auth": {"type": "none"},
		"product": {"path": "/v1/products/{upstream_sku}"},
		"order": {"path": "/v1/orders", "method": "POST", "body": {"sku": "{upstream_sku}"}, "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"}
	}`
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('SlotSup', 'generic_http', ?, '', ?, 1, ?, ?)`, supSrv.URL, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-SLOT', 'SlotProd', 'supplier', '{{codes}}', ?, 'UP-PRO', 1, ?, ?)`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-SLOT-4', ?, 'b1', 'c1', 80, 4, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(supSrv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1: slots 1 & 2 succeed, slot 3 fails with 502.
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.Status != "failed" {
		t.Fatalf("expected attempt 1 failure at slot 3, got rec=%+v err=%v", rec1, err1)
	}

	var deliveredSlots int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fulfillment_slots WHERE order_no = 'ORD-SLOT-4' AND sku_key = 'SKU-SLOT' AND state = 'delivered'`).Scan(&deliveredSlots)
	if deliveredSlots != 2 {
		t.Fatalf("expected 2 delivered fulfillment_slots persisted after slot 3 failure, got %d", deliveredSlots)
	}

	// Wipe legacy sub_deliveries_json to prove recovery comes directly from relational `fulfillment_slots`!
	if _, err := store.DB.ExecContext(ctx, `UPDATE fulfillments SET sub_deliveries_json = '' WHERE id = ?`, rec1.ID); err != nil {
		t.Fatalf("clear sub_deliveries_json: %v", err)
	}

	// Attempt 2: MUST skip slots 1 & 2 via `fulfillment_slots` and only buy slots 3 & 4!
	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("attempt 2 failed: rec=%+v err=%v", rec2, err2)
	}

	mu.Lock()
	defer mu.Unlock()
	if upstreamIssued != 4 {
		t.Fatalf("DOUBLE SPEND: upstreamIssued = %d, want exact 4", upstreamIssued)
	}
	for slot := 1; slot <= 4; slot++ {
		key := fmt.Sprintf("xy-ORD-SLOT-4-SKU-SLOT-%d", slot)
		want := 1
		if slot == 3 {
			want = 2
		}
		if idemHits[key] != want {
			t.Fatalf("idempotency key %s hits = %d, want %d", key, idemHits[key], want)
		}
	}
}

func TestStage1_TwoPhaseStockStateMachineAndMsgSentIronRedLine(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "stock2phase.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-2p', 'Shop2P', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, low_stock_threshold, active, created_at, updated_at) VALUES ('SKU-2P-A', 'RuleA', 'stock', '卡密A：{{content}}', 2, 1, ?, ?)`, nowStr, nowStr)
	prodA, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-2P-B', 'RuleB', 'stock', '卡密B：{{content}}', 1, ?, ?)`, nowStr, nowStr)
	prodB, _ := res.LastInsertId()

	for i := 1; i <= 4; i++ {
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`, prodA, fmt.Sprintf("CARD-A-%d", i), nowStr)
	}
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, 'CARD-B-1', ?)`, prodB, nowStr)

	// --- Scenario 1: IRON RED LINE (msg_sent == 1 MUST NEVER roll back to available; must force-commit consumed!) ---
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-REDLINE-1', ?, 'b1', 'conv-rl-1', 20, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodA, nowStr, nowStr, nowStr)
	ordRedline, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		return nil // IM plaintext sent!
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		return fmt.Errorf("ORDER_NOT_EXIST: consign rejected")
	}

	recRL, errRL := svc.Fulfill(ctx, ordRedline, FulfillOptions{})
	if errRL == nil || recRL == nil || !recRL.MsgSent || recRL.Status != "failed" {
		t.Fatalf("expected failed fulfillment after IM sent, got rec=%+v err=%v", recRL, errRL)
	}

	// Verify stock_alert counts ONLY 'available' (3 available, 1 locked -> stock=3)
	dec, aErr := EvaluateStockAlert(ctx, store, nil, prodA, nowUTC, time.Hour)
	if aErr != nil || dec.Stock != 3 {
		t.Fatalf("expected EvaluateStockAlert to exclude locked card (want stock=3), got dec=%+v err=%v", dec, aErr)
	}

	// Attempt rollback when msg_sent == 1 -> IRON RED LINE MUST reject & force-commit locked -> consumed!
	released, rbErr := svc.RollbackOrderStock(ctx, ordRedline, "admin", "manual release attempt")
	if !errors.Is(rbErr, ErrPlaintextAlreadySent) || released != 0 {
		t.Fatalf("IRON RED LINE FAILED: expected ErrPlaintextAlreadySent and released=0, got released=%d err=%v", released, rbErr)
	}
	var cardA1Status string
	var cardA1Consumed sql.NullString
	_ = store.DB.QueryRowContext(ctx, `SELECT status, consumed_at FROM inventory_items WHERE content = 'CARD-A-1'`).Scan(&cardA1Status, &cardA1Consumed)
	if cardA1Status != "consumed" || !cardA1Consumed.Valid {
		t.Fatalf("IRON RED LINE FAILED: CARD-A-1 must be force-committed to consumed, got status=%q consumed_at=%+v", cardA1Status, cardA1Consumed)
	}

	// Also verify IRON RED LINE via `messages` table (`external_id = 'fulfill-' || order_id`) even if `fulfillments.msg_sent` was 0!
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-REDLINE-MSG', ?, 'b1', 'conv-rl-2', 20, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accID, prodA, nowStr, nowStr, nowStr)
	ordMsgRL, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, msg_sent, created_at, updated_at) VALUES (?, 'ORD-REDLINE-MSG', 'SKU-2P-A', 'failed', 'stock', 0, ?, ?)`, ordMsgRL, nowStr, nowStr)
	fulMsgRL, _ := res.LastInsertId()
	if _, lErr := svc.LockStockBatch(ctx, fulMsgRL, prodA, ordMsgRL, "ORD-REDLINE-MSG", "SKU-2P-A", 1, time.Minute); lErr != nil {
		t.Fatalf("LockStockBatch: %v", lErr)
	}
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO messages (account_id, external_id, conversation_id, direction, content, created_at) VALUES (?, ?, 'conv-rl-2', 'out', 'secret', ?)`, accID, fmt.Sprintf("fulfill-%d", ordMsgRL), nowStr)
	if _, rbErr2 := svc.RollbackOrderStock(ctx, ordMsgRL, "admin", "test messages redline"); !errors.Is(rbErr2, ErrPlaintextAlreadySent) {
		t.Fatalf("expected messages table redline to block rollback, got err=%v", rbErr2)
	}
	var cardA2Status string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'CARD-A-2'`).Scan(&cardA2Status)
	if cardA2Status != "consumed" {
		t.Fatalf("expected CARD-A-2 force-committed to consumed via messages redline, got %q", cardA2Status)
	}

	// --- Scenario 2: Trigger ② (Product/SKU rule changed on retry while msg_sent == 0 -> auto-rollback old card!) ---
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-SWITCH-RULE', ?, 'b2', 'conv-sw', 20, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodA, nowStr, nowStr, nowStr)
	ordSwitch, _ := res.LastInsertId()

	imFail := true
	svcSwitch := NewService(store)
	svcSwitch.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		if imFail {
			return fmt.Errorf("敏感词发送被拒绝")
		}
		return nil
	}
	svcSwitch.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1 under prodA fails BEFORE IM send (`msg_sent == 0`) -> CARD-A-3 is locked.
	if _, err := svcSwitch.Fulfill(ctx, ordSwitch, FulfillOptions{}); err == nil {
		t.Fatalf("expected IM rejection on attempt 1")
	}
	var cardA3Status string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'CARD-A-3'`).Scan(&cardA3Status)
	if cardA3Status != "locked" {
		t.Fatalf("expected CARD-A-3 locked after failed IM send, got %q", cardA3Status)
	}

	// Seller switches order binding from prodA (`SKU-2P-A`) to prodB (`SKU-2P-B`) and retries!
	_, _ = store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, prodB, db.FormatUTCTime(db.NowUTC()), ordSwitch)
	imFail = false
	recSw, errSw := svcSwitch.Fulfill(ctx, ordSwitch, FulfillOptions{ForceRetry: true})
	if errSw != nil || recSw == nil || recSw.Status != "delivered" || !strings.Contains(recSw.DeliveredContent, "CARD-B-1") {
		t.Fatalf("expected retry after rule switch to deliver CARD-B-1, got rec=%+v err=%v", recSw, errSw)
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'CARD-A-3'`).Scan(&cardA3Status)
	var cardB1Status, oldSlotState string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'CARD-B-1'`).Scan(&cardB1Status)
	_ = store.DB.QueryRowContext(ctx, `SELECT state FROM fulfillment_slots WHERE order_no = 'ORD-SWITCH-RULE' AND sku_key = 'SKU-2P-A' AND slot_index = 1`).Scan(&oldSlotState)
	if cardA3Status != "available" || cardB1Status != "consumed" || oldSlotState != "rolled_back" {
		t.Fatalf("rule switch rollback mismatch: CARD-A-3=%q (want available), CARD-B-1=%q (want consumed), oldSlot=%q (want rolled_back)",
			cardA3Status, cardB1Status, oldSlotState)
	}

	// --- Scenario 3: Trigger ① (Terminal refunded/closed) & Trigger ③ (Expired lease sweeper) ---
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-EXPIRED-LEASE', ?, 'b3', 'conv-exp', 20, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodA, nowStr, nowStr, nowStr)
	ordLease, _ := res.LastInsertId()
	imFail = true
	_, _ = svcSwitch.Fulfill(ctx, ordLease, FulfillOptions{})

	// Age lock_expires_at past 15m while fulfillment.status == 'failed' and msg_sent == 0.
	expiredTs := db.FormatUTCTime(db.NowUTC().Add(-20 * time.Minute))
	_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET lock_expires_at = ? WHERE locked_order_id = ?`, expiredTs, ordLease)

	relCnt, fcCnt, swErr := svcSwitch.SweepExpiredStockLocks(ctx)
	if swErr != nil || relCnt != 1 || fcCnt != 0 {
		t.Fatalf("SweepExpiredStockLocks = (rel=%d, fc=%d, err=%v), want (1, 0, nil)", relCnt, fcCnt, swErr)
	}
	var clearedContent string
	_ = store.DB.QueryRowContext(ctx, `SELECT delivered_content FROM fulfillments WHERE order_id = ?`, ordLease).Scan(&clearedContent)
	if clearedContent != "" {
		t.Fatalf("expected SweepExpiredStockLocks to clear stale delivered_content, got %q", clearedContent)
	}
}

func TestStage1_WorkerPanicRecoverySaturatedNotifyAndBuyerNickParity(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "panic_tmpl.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-p', 'ShopP', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-P', 'PanicRule', 'text', '亲爱的{{buyer_nick}}({buyer_nick})，感谢购买{{item_title}}', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	// 1. {{buyer_nick}} & {buyer_nick} parity + fallback chain (BuyerNick -> BuyerID -> "亲")
	got1 := RenderMultiDeliveryTemplate("您好 {{buyer_nick}} / {buyer_nick}，卡密：{{content}}", []string{"K1"}, &db.Order{BuyerNick: "传播幸福者", BuyerID: "u1"}, &db.Product{DeliveryMode: "stock"}, "")
	if !strings.Contains(got1, "您好 传播幸福者 / 传播幸福者") {
		t.Fatalf("expected BuyerNick substitution, got %q", got1)
	}
	got2 := RenderMultiDeliveryTemplate("您好 {{buyer_nick}}", []string{"K1"}, &db.Order{BuyerNick: "", BuyerID: "xy_user_88"}, &db.Product{DeliveryMode: "stock"}, "")
	if !strings.Contains(got2, "您好 xy_user_88") {
		t.Fatalf("expected BuyerID fallback, got %q", got2)
	}
	got3 := RenderMultiDeliveryTemplate("您好 {{buyer_nick}}", []string{"K1"}, &db.Order{}, &db.Product{DeliveryMode: "stock"}, "")
	if !strings.Contains(got3, "您好 亲") {
		t.Fatalf("expected '亲' fallback, got %q", got3)
	}
	dryPreview := suppliers.RenderDryRunPreview("{{buyer_nick}}您好，订单 {{order_no}}：{{content}}", "SAMPLE-CODE")
	if strings.Contains(dryPreview, "{{buyer_nick}}") || !strings.Contains(dryPreview, "SAMPLE-CODE") {
		t.Fatalf("suppliers.RenderDryRunPreview did not expand {{buyer_nick}}: %q", dryPreview)
	}

	// 2. Worker panic recovery -> must NOT crash process, must mark fulfillment failed with INTERNAL_ERR + order_operation_logs!
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-PANIC-1', ?, '会员月卡', 'b-panic', '买家A', 'conv-p', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	panicOrdID, _ := res.LastInsertId()

	svc := NewService(store)
	// Bound notifySem to 1 and hold it briefly to test saturated high-priority alert delivery!
	svc.notifySem = make(chan struct{}, 1)
	svc.notifySem <- struct{}{}
	var highPrioDelivered atomic.Int32
	svc.Notify = func(_ context.Context, event, _, _ string) error {
		if event == "fulfillment_failed" {
			highPrioDelivered.Add(1)
		}
		return nil
	}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		panic("simulated nil pointer dereference in custom callback")
	}

	svc.StartWorkers(ctx, 2, 16)
	defer svc.StopWorkers()

	if !svc.Enqueue(panicOrdID, FulfillOptions{}) {
		t.Fatalf("Enqueue returned false")
	}

	// Release saturated slot after 150ms so high-priority waiter delivers the alert!
	go func() {
		time.Sleep(150 * time.Millisecond)
		<-svc.notifySem
	}()

	deadline := time.Now().Add(3 * time.Second)
	var fStatus, fCat, fCode string
	for time.Now().Before(deadline) {
		_ = store.DB.QueryRowContext(ctx, `SELECT status, error_category, error_code FROM fulfillments WHERE order_id = ?`, panicOrdID).Scan(&fStatus, &fCat, &fCode)
		if fStatus == "failed" && highPrioDelivered.Load() >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if fStatus != "failed" || fCat != ErrorCategoryInternal || fCode != "WORKER_PANIC" {
		t.Fatalf("expected worker panic to mark fulfillment failed/INTERNAL_ERR/WORKER_PANIC, got status=%q cat=%q code=%q", fStatus, fCat, fCode)
	}
	if highPrioDelivered.Load() < 1 {
		t.Fatalf("expected saturated notifySem to still deliver high-priority fulfillment_failed alert!")
	}
	logs, lErr := store.ListOrderLogs(ctx, panicOrdID, "ORD-PANIC-1", 10)
	if lErr != nil || len(logs) == 0 {
		t.Fatalf("expected panic order_operation_logs entry, got len=%d err=%v", len(logs), lErr)
	}
}
