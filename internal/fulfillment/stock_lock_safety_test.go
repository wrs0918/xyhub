package fulfillment

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func openSafetyTestStore(t *testing.T) (*db.Store, int64) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "safety.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, enabled, seller_type, created_at, updated_at)
		VALUES ('acc-safety', 'SafetyShop', 'cookie2=ok; unb=123', 'valid', 1, 'personal', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()
	return store, accID
}

// #1: RollbackExpiredStockBatch must re-verify active fulfillment state and lease expiry inside BEGIN IMMEDIATE.
func TestRollbackExpiredStockBatch_TOCTOUGuards(t *testing.T) {
	ctx := context.Background()
	store, accID := openSafetyTestStore(t)
	svc := NewService(store)

	now := db.NowUTC()
	nowStr := db.FormatUTCTime(now)
	futureExp := db.FormatUTCTime(now.Add(15 * time.Minute))
	pastExp := db.FormatUTCTime(now.Add(-5 * time.Minute))

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-TOCTOU', 'TOCTOU卡密', 'stock', '{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Case 1: delivery_pending with renewed lease must NOT be rolled back by sweeper.
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-DP-1', ?, 'b1', 'c1', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ord1, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, delivered_content, msg_sent, created_at, updated_at)
		VALUES (?, 'ORD-DP-1', 'SKU-TOCTOU', 'delivery_pending', 'stock', 'CARD-DP-1', 0, ?, ?)
	`, ord1, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_id, locked_order_no, locked_sku_key, locked_at, lock_expires_at, created_at)
		VALUES (?, 'CARD-DP-1', 'h-dp-1', 'locked', ?, 'ORD-DP-1', 'SKU-TOCTOU', ?, ?, ?)
	`, prodID, ord1, nowStr, futureExp, nowStr)

	released, err := svc.RollbackExpiredStockBatch(ctx, ord1, "ORD-DP-1", "SKU-TOCTOU", "scheduler", "stale sweep target")
	if err != nil {
		t.Fatalf("RollbackExpiredStockBatch case 1 error: %v", err)
	}
	if released != 0 {
		t.Fatalf("expected 0 released for active delivery_pending, got %d", released)
	}
	var invStatus, delContent string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'CARD-DP-1'`).Scan(&invStatus)
	_ = store.Reader().QueryRowContext(ctx, `SELECT delivered_content FROM fulfillments WHERE order_id = ?`, ord1).Scan(&delContent)
	if invStatus != "locked" || delContent != "CARD-DP-1" {
		t.Fatalf("delivery_pending card or content was corrupted: status=%q content=%q", invStatus, delContent)
	}

	// Case 2: active processing (fresh updated_at) must NOT be rolled back even if lock_expires_at is past.
	_, _ = store.DB.ExecContext(ctx, `UPDATE fulfillments SET status = 'processing', updated_at = ? WHERE order_id = ?`, nowStr, ord1)
	_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET lock_expires_at = ? WHERE content = 'CARD-DP-1'`, pastExp)
	released, err = svc.RollbackExpiredStockBatch(ctx, ord1, "ORD-DP-1", "SKU-TOCTOU", "scheduler", "stale sweep target")
	if err != nil || released != 0 {
		t.Fatalf("expected 0 released for active processing, got released=%d err=%v", released, err)
	}

	// Case 3: failed with renewed lease (futureExp) must NOT be rolled back by sweeper.
	_, _ = store.DB.ExecContext(ctx, `UPDATE fulfillments SET status = 'failed', updated_at = ? WHERE order_id = ?`, nowStr, ord1)
	_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET lock_expires_at = ? WHERE content = 'CARD-DP-1'`, futureExp)
	released, err = svc.RollbackExpiredStockBatch(ctx, ord1, "ORD-DP-1", "SKU-TOCTOU", "scheduler", "stale sweep target")
	if err != nil || released != 0 {
		t.Fatalf("expected 0 released for renewed lease, got released=%d err=%v", released, err)
	}

	// Case 4: failed with genuinely expired lease MUST be rolled back cleanly.
	_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET lock_expires_at = ? WHERE content = 'CARD-DP-1'`, pastExp)
	released, err = svc.RollbackExpiredStockBatch(ctx, ord1, "ORD-DP-1", "SKU-TOCTOU", "scheduler", "expired lease")
	if err != nil || released != 1 {
		t.Fatalf("expected 1 released for expired failed lock, got released=%d err=%v", released, err)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'CARD-DP-1'`).Scan(&invStatus)
	if invStatus != "available" {
		t.Fatalf("expected card rolled back to available, got %q", invStatus)
	}
}

// #2: Concurrent Fulfill calls where order.product_id is initially NULL must serialize via Tier-1 canonical order lock.
func TestFulfill_ConcurrentTier1OrderLockBeforeProductResolve(t *testing.T) {
	ctx := context.Background()
	store, accID := openSafetyTestStore(t)
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-TIER1', 'Tier1商品', 'stock', '卡密:{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	for i := 0; i < 5; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, status, created_at)
			VALUES (?, ?, ?, 'available', ?)
		`, prodID, fmt.Sprintf("TIER1-CARD-%d", i), fmt.Sprintf("h-t1-%d", i), nowStr)
	}

	// Order starts with product_id = NULL so ResolveProduct backfills it mid-flight!
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-TIER1-RACE', NULL, 'item-t1', 'Tier1商品', 'b1', 'c1', 25, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr)
	ordID, _ := res.LastInsertId()

	var sendCount atomic.Int32
	svc := NewService(store)
	svc.ResolveProduct = func(ctx context.Context, order *db.Order) (*int64, error) {
		p := prodID
		return &p, nil
	}
	svc.SendMessage = func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error {
		sendCount.Add(1)
		time.Sleep(40 * time.Millisecond)
		return nil
	}
	svc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
		return nil
	}

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, err := svc.Fulfill(ctx, ordID, FulfillOptions{BypassSwitches: true})
			if err != nil {
				errs <- err
				return
			}
			if rec == nil || rec.Status != "delivered" {
				errs <- fmt.Errorf("unexpected status: %+v", rec)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent Fulfill error: %v", e)
	}
	if sendCount.Load() != 1 {
		t.Fatalf("expected SendMessage called exactly 1 time, got %d", sendCount.Load())
	}
	var consumed int
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND status = 'consumed'`, prodID).Scan(&consumed)
	if consumed != 1 {
		t.Fatalf("expected exactly 1 card consumed, got %d", consumed)
	}
}

// #3: Rule-change retry or RollbackStockBatch must NOT wipe paid supplier/webhook delivered_content or fulfillment_slots.
func TestRuleChangeRetry_SupplierModePreservesDeliveredContentAndSlots(t *testing.T) {
	ctx := context.Background()
	store, accID := openSafetyTestStore(t)
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-NEW-SUP', '新规则商品', 'stock', '{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-SUP-PAID', ?, 'b1', 'c1', 50, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ordID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, delivered_content, msg_sent, created_at, updated_at)
		VALUES (?, 'ORD-SUP-PAID', 'SKU-OLD-SUP', 'failed', 'supplier', 'UP-ORDER-888', 'PAID-UPSTREAM-SECRET', 0, ?, ?)
	`, ordID, nowStr, nowStr)
	fulID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillment_slots (fulfillment_id, order_no, sku_key, slot_index, state, upstream_order_id, content_cipher_or_text, created_at, updated_at)
		VALUES (?, 'ORD-SUP-PAID', 'SKU-OLD-SUP', 1, 'claimed', 'UP-ORDER-888', 'PAID-UPSTREAM-SECRET', ?, ?)
	`, fulID, nowStr, nowStr)

	svc := NewService(store)
	// Direct RollbackStockBatch on supplier fulfillment must NOT wipe delivered_content or slot.
	if _, err := svc.RollbackStockBatch(ctx, ordID, "ORD-SUP-PAID", "SKU-OLD-SUP", "admin", "test"); err != nil {
		t.Fatalf("RollbackStockBatch: %v", err)
	}
	var gotContent, gotSlotState, gotSlotContent string
	_ = store.Reader().QueryRowContext(ctx, `SELECT delivered_content FROM fulfillments WHERE id = ?`, fulID).Scan(&gotContent)
	_ = store.Reader().QueryRowContext(ctx, `SELECT state, content_cipher_or_text FROM fulfillment_slots WHERE fulfillment_id = ?`, fulID).Scan(&gotSlotState, &gotSlotContent)
	if gotContent != "PAID-UPSTREAM-SECRET" {
		t.Fatalf("supplier delivered_content was wiped: %q", gotContent)
	}
	if gotSlotState != "claimed" || gotSlotContent != "PAID-UPSTREAM-SECRET" {
		t.Fatalf("supplier fulfillment_slot was wiped: state=%q content=%q", gotSlotState, gotSlotContent)
	}

	// Retry via Fulfill with ForceRetry must reuse existing delivered_content and deliver it without wiping.
	var deliveredText string
	svc.SendMessage = func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error {
		deliveredText = text
		return nil
	}
	svc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
		return nil
	}
	rec, err := svc.Fulfill(ctx, ordID, FulfillOptions{BypassSwitches: true, ForceRetry: true})
	if err != nil {
		t.Fatalf("Fulfill ForceRetry: %v", err)
	}
	if rec.Status != "delivered" || deliveredText != "PAID-UPSTREAM-SECRET" {
		t.Fatalf("expected reuse of paid supplier content, got status=%q text=%q", rec.Status, deliveredText)
	}
}

// #11: CommitStockBatch must execute immediately after SendMessage persists msg_sent=1, BEFORE ConfirmShipment.
func TestCommitStockBatch_ImmediatelyAfterMsgSentBeforeConfirmShipment(t *testing.T) {
	ctx := context.Background()
	store, accID := openSafetyTestStore(t)
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-COMMIT-EARLY', '提前核销测试', 'stock', '{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, created_at)
		VALUES (?, 'EARLY-CARD-001', 'h-early-1', 'available', ?)
	`, prodID, nowStr)

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-EARLY-COMMIT', ?, 'b1', 'c1', 15, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ordID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.deliveryRetryDelay = time.Millisecond
	svc.SendMessage = func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error {
		return nil
	}
	svc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
		return errors.New("connection reset by peer")
	}

	rec, err := svc.Fulfill(ctx, ordID, FulfillOptions{BypassSwitches: true})
	if err == nil {
		t.Fatalf("expected ConfirmShipment error while parked in delivery_pending")
	}
	if rec == nil || rec.Status != "delivery_pending" || !rec.MsgSent {
		t.Fatalf("expected delivery_pending with msg_sent=true, got rec=%+v", rec)
	}
	var invStatus string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = 'EARLY-CARD-001'`).Scan(&invStatus)
	if invStatus != "consumed" {
		t.Fatalf("expected inventory card immediately consumed after msg_sent=1, got %q", invStatus)
	}
}

// #17: StopWorkers waits for in-flight dispatchNotify goroutines to finish.
func TestStopWorkers_WaitsForAsyncNotify(t *testing.T) {
	ctx := context.Background()
	store, _ := openSafetyTestStore(t)
	svc := NewService(store)
	var finished atomic.Bool
	svc.Notify = func(nCtx context.Context, event, title, markdown string) error {
		time.Sleep(120 * time.Millisecond)
		finished.Store(true)
		return nil
	}
	svc.StartWorkers(ctx, 1, 8)
	svc.dispatchNotify("test_event", "title", "body")
	svc.StopWorkers()
	if !finished.Load() {
		t.Fatalf("expected StopWorkers to wait for in-flight dispatchNotify goroutine")
	}
}

// #45: loadFulfillmentByOrderNoOn respects sku_key before falling back.
func TestLoadFulfillmentByOrderNoOn_RespectsSKUKey(t *testing.T) {
	ctx := context.Background()
	store, accID := openSafetyTestStore(t)
	nowStr := db.FormatUTCTime(db.NowUTC())

	res1, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, created_at, updated_at)
		VALUES (?, 'ORD-SKU-1', 'b1', 'c1', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?)
	`, accID, nowStr, nowStr)
	o1, _ := res1.LastInsertId()
	res2, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, created_at, updated_at)
		VALUES (?, 'ORD-SKU-2', 'b1', 'c1', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?)
	`, accID, nowStr, nowStr)
	o2, _ := res2.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, delivered_content, created_at, updated_at)
		VALUES (?, 'ORD-SHARED', 'SKU-A', 'delivered', 'text', 'CONTENT-A', ?, ?)
	`, o1, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, delivered_content, created_at, updated_at)
		VALUES (?, 'ORD-SHARED', 'SKU-B', 'delivered', 'text', 'CONTENT-B', ?, ?)
	`, o2, nowStr, nowStr)

	svc := NewService(store)
	recA, _, err := svc.loadFulfillmentByOrderNoOn(ctx, store.Reader(), "ORD-SHARED", "SKU-A")
	if err != nil || recA == nil || recA.SKUKey != "SKU-A" || recA.DeliveredContent != "CONTENT-A" {
		t.Fatalf("expected SKU-A fulfillment, got rec=%+v err=%v", recA, err)
	}
	recB, _, err := svc.loadFulfillmentByOrderNoOn(ctx, store.Reader(), "ORD-SHARED", "SKU-B")
	if err != nil || recB == nil || recB.SKUKey != "SKU-B" || recB.DeliveredContent != "CONTENT-B" {
		t.Fatalf("expected SKU-B fulfillment, got rec=%+v err=%v", recB, err)
	}
	recC, _, err := svc.loadFulfillmentByOrderNoOn(ctx, store.Reader(), "ORD-SHARED", "SKU-C")
	if err != nil || recC != nil {
		t.Fatalf("expected nil for unmatched distinct SKU-C, got rec=%+v err=%v", recC, err)
	}
}
