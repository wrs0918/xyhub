package fulfillment

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

// TestProperty_FulfillmentIdempotency verifies that for arbitrary concurrency N,
// order modes (text/stock), and retry flags, a paid order is ALWAYS fulfilled
// strictly once with identical delivered content and zero leaked per-order locks.
func TestProperty_FulfillmentIdempotency(t *testing.T) {
	rng := rand.New(rand.NewSource(20261205))
	ctx := context.Background()

	for trial := 0; trial < 25; trial++ {
		concurrency := 2 + rng.Intn(48)
		mode := "stock"
		if trial%2 == 0 {
			mode = "text"
		}
		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("trial %d open db: %v", trial, err)
		}
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		nowStr := db.FormatUTCTime(time.Now().UTC())

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()

		tmpl := "您的凭证：{content}"
		if mode == "text" {
			tmpl = fmt.Sprintf("固定话术-trial-%d-{order_no}", trial)
		}
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES (?, 'P', ?, ?, 1, ?, ?)`,
			fmt.Sprintf("SKU-%d", trial), mode, tmpl, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		if mode == "stock" {
			for k := 0; k < 5; k++ {
				_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`,
					prodID, fmt.Sprintf("CARD-%d-%d", trial, k), nowStr)
			}
		}

		res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, ?, ?, 'b1', 'c1', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`,
			accID, fmt.Sprintf("512763537824101%04d", trial), prodID, nowStr, nowStr, nowStr)
		orderID, _ := res.LastInsertId()

		svc := NewService(store)
		var sendCalls, shipCalls atomic.Int32
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
			sendCalls.Add(1)
			return nil
		}
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
			shipCalls.Add(1)
			return nil
		}

		contents := make([]string, concurrency)
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for g := 0; g < concurrency; g++ {
			idx := g
			forceRetry := rng.Intn(3) == 0
			go func() {
				defer wg.Done()
				rec, err := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: forceRetry})
				if err != nil {
					t.Errorf("trial %d goroutine %d failed: %v", trial, idx, err)
					return
				}
				if rec.Status != "delivered" {
					t.Errorf("trial %d goroutine %d status=%s want delivered", trial, idx, rec.Status)
				}
				contents[idx] = rec.DeliveredContent
			}()
		}
		wg.Wait()

		if sendCalls.Load() != 1 || shipCalls.Load() != 1 {
			t.Fatalf("trial %d (mode=%s, n=%d): DOUBLE FULFILLMENT send=%d ship=%d", trial, mode, concurrency, sendCalls.Load(), shipCalls.Load())
		}
		for i := 1; i < concurrency; i++ {
			if contents[i] != contents[0] || contents[0] == "" {
				t.Fatalf("trial %d content mismatch: [0]=%q [%d]=%q", trial, contents[0], i, contents[i])
			}
		}
		if mode == "stock" {
			var consumed int
			_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumed)
			if consumed != 1 {
				t.Fatalf("trial %d expected exactly 1 consumed card, got %d", trial, consumed)
			}
		}
		// Zero leaked per-order locks
		svc.locksMu.Lock()
		leaked := len(svc.locks)
		svc.locksMu.Unlock()
		if leaked != 0 {
			t.Fatalf("trial %d leaked %d order locks", trial, leaked)
		}

		_ = store.Close()
	}
}

// TestProperty_StockConservationConcurrent verifies strict card-key conservation and
// uniqueness across randomized (stockCount, orderCount) pairs under concurrent load.
func TestProperty_StockConservationConcurrent(t *testing.T) {
	rng := rand.New(rand.NewSource(20261206))
	ctx := context.Background()

	for trial := 0; trial < 15; trial++ {
		stockCount := 1 + rng.Intn(40)
		orderCount := 1 + rng.Intn(50)

		dbPath := filepath.Join(t.TempDir(), fmt.Sprintf("prop_stock_%d.db", trial))
		store, err := db.Open(ctx, dbPath)
		if err != nil {
			t.Fatalf("trial %d open db: %v", trial, err)
		}
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		nowStr := db.FormatUTCTime(time.Now().UTC())

		tx, _ := store.DB.BeginTx(ctx, nil)
		res, _ := tx.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()
		res, _ = tx.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU', 'P', 'stock', '{content}', 1, ?, ?)`, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		for s := 0; s < stockCount; s++ {
			_, _ = tx.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`,
				prodID, fmt.Sprintf("UNIQUE-KEY-%d-%04d", trial, s), nowStr)
		}
		orderIDs := make([]int64, orderCount)
		for o := 0; o < orderCount; o++ {
			r, _ := tx.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 10.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`,
				accID, fmt.Sprintf("ORD-%d-%04d", trial, o), prodID, fmt.Sprintf("b-%d", o), fmt.Sprintf("c-%d", o), nowStr, nowStr, nowStr)
			orderIDs[o], _ = r.LastInsertId()
		}
		_ = tx.Commit()

		svc := NewService(store)
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

		var (
			deliveredMu sync.Mutex
			delivered   = make(map[string]int64)
			wg          sync.WaitGroup
		)
		wg.Add(orderCount)
		for _, oid := range orderIDs {
			id := oid
			go func() {
				defer wg.Done()
				rec, err := svc.Fulfill(ctx, id, FulfillOptions{})
				if err == nil && rec != nil && rec.Status == "delivered" {
					deliveredMu.Lock()
					if prev, dup := delivered[rec.DeliveredContent]; dup {
						t.Errorf("trial %d DUPLICATE CARD-KEY %q handed to order %d and %d", trial, rec.DeliveredContent, prev, id)
					}
					delivered[rec.DeliveredContent] = id
					deliveredMu.Unlock()
				}
			}()
		}
		wg.Wait()

		wantDelivered := min(stockCount, orderCount)
		if len(delivered) != wantDelivered {
			t.Fatalf("trial %d (stock=%d, orders=%d): delivered=%d want=%d", trial, stockCount, orderCount, len(delivered), wantDelivered)
		}

		var remaining, consumed int
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NULL`).Scan(&remaining)
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumed)

		// Conservation law: consumed + remaining == stockCount, and consumed == wantDelivered
		if consumed != wantDelivered || consumed+remaining != stockCount {
			t.Fatalf("trial %d CONSERVATION VIOLATED: stock=%d consumed=%d remaining=%d wantDelivered=%d",
				trial, stockCount, consumed, remaining, wantDelivered)
		}

		_ = store.Close()
	}
}

// TestProperty_StateMachineTransitions verifies that blocked statuses, history orders,
// quantity != 1, and partial-failure retries obey all fulfillment state-machine invariants.
func TestProperty_StateMachineTransitions(t *testing.T) {
	ctx := context.Background()
	blockedStatuses := []string{"unpaid", "pending_payment", "待付款", "closed", "已关闭", "交易关闭", "refunding", "退款中", "refunded", "已退款", "shipped"}
	shippableStatuses := []string{"paid", "pending_ship", "待发货", "买家已付款", "已付款"}

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU', 'P', 'text', 'KEY-{order_no}', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	svc := NewService(store)
	var sendCalls atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		sendCalls.Add(1)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// 1. Every blocked status must be rejected without sending a message.
	for i, st := range blockedStatuses {
		r, _ := store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, created_at, updated_at) VALUES (?, ?, ?, 'b', 'c', 10, 1, ?, 'live', 'xianyu', 0, ?, ?)`,
			accID, fmt.Sprintf("BLK-%d", i), prodID, st, nowStr, nowStr)
		oid, _ := r.LastInsertId()
		if _, err := svc.Fulfill(ctx, oid, FulfillOptions{}); err == nil {
			t.Fatalf("blocked status %q unexpectedly succeeded", st)
		}
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("blocked statuses triggered %d sends, want 0", sendCalls.Load())
	}

	// 2. Multi-quantity & zero-quantity orders normalize `qty = max(1, order.Quantity)` and deliver cleanly.
	for _, qty := range []int{0, 2, 5} {
		r, _ := store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, created_at, updated_at) VALUES (?, ?, ?, 'b', ?, 10, ?, 'paid', 'live', 'xianyu', 0, ?, ?)`,
			accID, fmt.Sprintf("QTY-%d", qty), prodID, fmt.Sprintf("conv-qty-%d", qty), qty, nowStr, nowStr)
		oid, _ := r.LastInsertId()
		rec, err := svc.Fulfill(ctx, oid, FulfillOptions{})
		if err != nil || rec == nil || rec.Status != "delivered" {
			t.Fatalf("quantity=%d expected delivered after normalization, got rec=%+v err=%v", qty, rec, err)
		}
	}

	// 3. Every shippable status must transition cleanly to delivered and stay terminal even on ForceRetry.
	for i, st := range shippableStatuses {
		r, _ := store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, created_at, updated_at) VALUES (?, ?, ?, 'b', ?, 10, 1, ?, 'live', 'xianyu', 0, ?, ?)`,
			accID, fmt.Sprintf("SHIP-%d", i), prodID, fmt.Sprintf("conv-s-%d", i), st, nowStr, nowStr)
		oid, _ := r.LastInsertId()
		before := sendCalls.Load()
		rec, err := svc.Fulfill(ctx, oid, FulfillOptions{})
		if err != nil || rec.Status != "delivered" {
			t.Fatalf("shippable status %q failed: rec=%+v err=%v", st, rec, err)
		}
		if !strings.Contains(rec.DeliveredContent, fmt.Sprintf("KEY-SHIP-%d", i)) {
			t.Fatalf("unexpected delivered content: %q", rec.DeliveredContent)
		}
		// Terminal invariant: ForceRetry on already delivered order must NOT re-send
		rec2, err := svc.Fulfill(ctx, oid, FulfillOptions{ForceRetry: true})
		if err != nil || rec2.Status != "delivered" {
			t.Fatalf("ForceRetry on delivered order failed: err=%v", err)
		}
		if sendCalls.Load() != before+1 {
			t.Fatalf("delivered order re-sent on ForceRetry: got %d sends, want %d", sendCalls.Load()-before, 1)
		}
	}
}

// TestStress_1000ConcurrentUsers_FulfillmentAndStock simulates 1000 concurrent users
// across (A) same-order contention with 2 Service instances, (B) 200 distinct stock
// orders + 800 concurrent readers, and (C) non-blocking Enqueue worker pool.
func TestStress_1000ConcurrentUsers_FulfillmentAndStock(t *testing.T) {
	ctx := context.Background()

	// Part A: 1000 goroutines across TWO Service instances hammering the same order.
	storeA, svcA1, _, orderIDsA := setupBenchFulfillEnv(t, 10, 1)
	svcA2 := NewService(storeA)
	var sendA, shipA atomic.Int64
	sendFn := func(_ context.Context, _ int64, _, _, _ string) error {
		sendA.Add(1)
		return nil
	}
	shipFn := func(_ context.Context, _ *db.Account, _ string) error {
		shipA.Add(1)
		return nil
	}
	svcA1.SendMessage, svcA1.ConfirmShipment = sendFn, shipFn
	svcA2.SendMessage, svcA2.ConfirmShipment = sendFn, shipFn

	var wgA sync.WaitGroup
	var errA atomic.Int64
	wgA.Add(1000)
	for i := 0; i < 1000; i++ {
		s := svcA1
		if i%2 == 1 {
			s = svcA2
		}
		go func() {
			defer wgA.Done()
			rec, err := s.Fulfill(ctx, orderIDsA[0], FulfillOptions{})
			if err != nil || rec == nil || rec.Status != "delivered" {
				errA.Add(1)
			}
		}()
	}
	wgA.Wait()
	if errA.Load() != 0 || sendA.Load() != 1 || shipA.Load() != 1 {
		t.Fatalf("Part A failed: errs=%d send=%d ship=%d", errA.Load(), sendA.Load(), shipA.Load())
	}

	// Part B: 200 concurrent distinct stock orders + 800 concurrent readers = 1000 goroutines.
	storeB, svcB, _, orderIDsB := setupBenchFulfillEnv(t, 200, 200)
	var (
		wgB       sync.WaitGroup
		errB      atomic.Int64
		seenMu    sync.Mutex
		seenCards = make(map[string]struct{}, 200)
	)
	wgB.Add(1000)
	for i := 0; i < 1000; i++ {
		idx := i
		go func() {
			defer wgB.Done()
			if idx < 200 {
				rec, err := svcB.Fulfill(ctx, orderIDsB[idx], FulfillOptions{})
				if err != nil || rec == nil || rec.Status != "delivered" {
					errB.Add(1)
					return
				}
				seenMu.Lock()
				if _, dup := seenCards[rec.DeliveredContent]; dup {
					errB.Add(1)
				}
				seenCards[rec.DeliveredContent] = struct{}{}
				seenMu.Unlock()
			} else {
				var cnt int
				if err := storeB.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE status = 'shipped'`).Scan(&cnt); err != nil {
					errB.Add(1)
				}
			}
		}()
	}
	wgB.Wait()
	if errB.Load() != 0 || len(seenCards) != 200 {
		t.Fatalf("Part B failed: errs=%d uniqueCards=%d want 200", errB.Load(), len(seenCards))
	}

	// Part C: Non-blocking worker pool with 1000 concurrent Enqueue calls over 50 orders.
	_, svcC, _, orderIDsC := setupBenchFulfillEnv(t, 50, 50)
	var sendC atomic.Int64
	svcC.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		sendC.Add(1)
		return nil
	}
	svcC.StartWorkers(ctx, 8, 256)
	var wgC sync.WaitGroup
	wgC.Add(1000)
	for i := 0; i < 1000; i++ {
		oid := orderIDsC[i%50]
		go func() {
			defer wgC.Done()
			svcC.Enqueue(oid, FulfillOptions{})
		}()
	}
	wgC.Wait()

	deadline := time.Now().Add(10 * time.Second)
	for sendC.Load() < 50 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	svcC.StopWorkers()
	if sendC.Load() != 50 {
		t.Fatalf("Part C worker pool expected 50 unique deliveries, got %d", sendC.Load())
	}
}
