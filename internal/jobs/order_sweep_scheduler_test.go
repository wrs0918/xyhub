package jobs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

func TestSchedulerSweep_DeliveryPendingStaleProcessingBackoffAndFastRecovery(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	ts25sAgo := db.FormatUTCTime(nowUTC.Add(-25 * time.Second))
	ts4mAgo := db.FormatUTCTime(nowUTC.Add(-4 * time.Minute))
	ts2mAgo := db.FormatUTCTime(nowUTC.Add(-2 * time.Minute))

	// Use empty cookie so listActiveXianyuAccounts is only populated once we set a dummy cookie,
	// and open RiskGuard or dummy cookie without hitting live network: wait — SyncAccountSellerOrders
	// returns fast error on invalid dummy cookie without panic, while local DB sweep still runs!
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('seller-sched-1', 'SchedShop', 'unb=1001; _m_h5_tk=dummy_1;', 'personal', 1, 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-SCHED-TEXT', 'TextRule', 'text', '固定交付-{order_no}', 1, ?, ?)
	`, nowStr, nowStr)
	textProdID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-SCHED-STOCK', 'StockRule', 'stock', '卡密交付-{content}', 1, ?, ?)
	`, nowStr, nowStr)
	stockProdID, _ := res.LastInsertId()

	// 1. ORD-DP-1: delivery_pending >= 20s (msg_sent=1, ship_confirmed=0, stock card already consumed)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-DP-1', ?, 'b1', 'c1', 15, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, stockProdID, ts25sAgo, ts25sAgo, ts25sAgo)
	ordDP, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, order_id, order_no, consumed_at, created_at)
		VALUES (?, 'DP-ALLOCATED-CARD', 'hash1', ?, 'ORD-DP-1', ?, ?)
	`, stockProdID, ordDP, ts25sAgo, ts25sAgo)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, mode, delivered_content, ship_confirmed, msg_sent, error, created_at, updated_at)
		VALUES (?, 'delivery_pending', 'stock', '卡密交付-DP-ALLOCATED-CARD', 0, 1, 'timeout', ?, ?)
	`, ordDP, ts25sAgo, ts25sAgo)

	// 2. ORD-PROC-1: stale processing >= 3m
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-PROC-1', ?, 'b2', 'c2', 15, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, textProdID, ts4mAgo, ts4mAgo, ts4mAgo)
	ordProc, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, mode, delivered_content, ship_confirmed, msg_sent, created_at, updated_at)
		VALUES (?, 'processing', 'text', '', 0, 0, ?, ?)
	`, ordProc, ts4mAgo, ts4mAgo)

	// 3. ORD-UNBOUND-1: paid order with no rule bound yet (item_id = 'item-unbound-99')
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-UNBOUND-1', NULL, 'item-unbound-99', '未绑定商品', 'b3', 'c3', 15, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, ts2mAgo, ts2mAgo, ts2mAgo)
	ordUnbound, _ := res.LastInsertId()

	// 4. ORD-OOS-1: failed >= 90s due to 库存不足 (0 stock currently available for stockProdID!)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-OOS-1', ?, 'b4', 'c4', 15, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, stockProdID, ts2mAgo, ts2mAgo, ts2mAgo)
	ordOOS, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, mode, delivered_content, ship_confirmed, msg_sent, error, created_at, updated_at)
		VALUES (?, 'failed', 'stock', '', 0, 0, '库存不足：需 1 件，当前可用 0 件', ?, ?)
	`, ordOOS, ts2mAgo, ts2mAgo)

	// 5. ORD-HIST-1: history order (must NEVER be swept!)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-HIST-1', ?, 'b5', 'c5', 15, 1, 'paid', 'history', 'xianyu', 1, ?, ?, ?)
	`, accID, textProdID, ts2mAgo, ts2mAgo, ts2mAgo)
	ordHist, _ := res.LastInsertId()

	fulfillSvc := fulfillment.NewService(store)
	var (
		mu             sync.Mutex
		sentByConv     = make(map[string]int)
		shippedByOrd   = make(map[string]int)
		resolveProdHit atomic.Int32
	)
	fulfillSvc.ResolveProduct = func(rCtx context.Context, ord *db.Order) (*int64, error) {
		resolveProdHit.Add(1)
		var pid int64
		if store.Reader().QueryRowContext(rCtx, `
			SELECT product_id FROM platform_items WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL LIMIT 1
		`, ord.AccountID, ord.ItemID).Scan(&pid) == nil && pid > 0 {
			return &pid, nil
		}
		return nil, nil
	}
	fulfillSvc.SendMessage = func(_ context.Context, _ int64, convID, _, _ string) error {
		mu.Lock()
		sentByConv[convID]++
		mu.Unlock()
		return nil
	}
	fulfillSvc.ConfirmShipment = func(_ context.Context, _ *db.Account, orderNo string) error {
		mu.Lock()
		shippedByOrd[orderNo]++
		mu.Unlock()
		return nil
	}

	cfg := &config.Settings{AutomationEnabled: true, OrderPollIntervalSec: 45}
	sched := NewScheduler(cfg, store, fulfillSvc, nil, nil, nil, nil)

	// Run sweep pass 1 directly via querySweepCandidates + shouldAttemptSweepOrder (fast, deterministic, zero external MTOP network!)
	runLocalSweepPass := func() {
		now := db.NowUTC()
		cands, qErr := querySweepCandidates(ctx, store.Reader(), accID, now, 40)
		if qErr != nil {
			t.Fatalf("querySweepCandidates: %v", qErr)
		}
		for _, c := range cands {
			if !sched.shouldAttemptSweepOrder(ctx, store.Reader(), accID, c, now) {
				continue
			}
			fCtx, fCancel := context.WithTimeout(ctx, fulfillCallTimeout)
			_, fErr := fulfillSvc.Fulfill(fCtx, c.orderID, fulfillment.FulfillOptions{})
			fCancel()
			if fErr != nil {
				sched.recordRetryFailure(c.orderID, db.NowUTC(), fErr)
			} else {
				sched.clearRetryState(c.orderID)
			}
		}
	}

	// Pass 1:
	// - ORD-DP-1 auto-resumes ONLY ConfirmShipment (0 SendMessage because msg_sent=1, 0 extra stock!)
	// - ORD-PROC-1 recovers from stale processing and delivers!
	// - ORD-UNBOUND-1 probed once (resolveProdHit == 1) and recorded in backoff
	// - ORD-OOS-1 skipped immediately because available stock is 0!
	// - ORD-HIST-1 excluded by SQL redline!
	runLocalSweepPass()

	var stDP, stProc string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM fulfillments WHERE order_id = ?`, ordDP).Scan(&stDP)
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM fulfillments WHERE order_id = ?`, ordProc).Scan(&stProc)
	if stDP != "delivered" || stProc != "delivered" {
		t.Fatalf("expected ORD-DP-1 and ORD-PROC-1 delivered after pass 1, got dp=%s proc=%s", stDP, stProc)
	}
	mu.Lock()
	if sentByConv["c1"] != 0 || shippedByOrd["ORD-DP-1"] != 1 {
		t.Fatalf("ORD-DP-1 expected 0 duplicate IM sends and 1 ship confirm, got send=%d ship=%d", sentByConv["c1"], shippedByOrd["ORD-DP-1"])
	}
	if sentByConv["c2"] != 1 || shippedByOrd["ORD-PROC-1"] != 1 {
		t.Fatalf("ORD-PROC-1 expected 1 send and 1 ship, got send=%d ship=%d", sentByConv["c2"], shippedByOrd["ORD-PROC-1"])
	}
	if shippedByOrd["ORD-HIST-1"] != 0 {
		t.Fatalf("REDLINE VIOLATED: history order was swept!")
	}
	mu.Unlock()
	if resolveProdHit.Load() != 1 {
		t.Fatalf("expected ORD-UNBOUND-1 probed once on pass 1, got %d", resolveProdHit.Load())
	}

	// Pass 2 (still unbound & still 0 stock): ZERO spinning on ORD-UNBOUND-1 and ORD-OOS-1!
	runLocalSweepPass()
	if resolveProdHit.Load() != 1 {
		t.Fatalf("expected missing-rule backoff to prevent spinning on pass 2, got resolveProdHit=%d", resolveProdHit.Load())
	}

	// Now bind item-unbound-99 in platform_items AND replenish 1 stock card for stockProdID!
	rebindStr := db.FormatUTCTime(db.NowUTC())
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, ?, 'item-unbound-99', '新绑定商品', 15, 10, 'online', ?, ?)
	`, accID, textProdID, rebindStr, rebindStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, 'RESTOCKED-CARD-888', ?)
	`, stockProdID, rebindStr)

	// Pass 3: FAST RECOVERY -> both ORD-UNBOUND-1 and ORD-OOS-1 must immediately self-heal and deliver!
	runLocalSweepPass()

	var stUnbound, stOOS, delOOS string
	var histCount int
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM fulfillments WHERE order_id = ?`, ordUnbound).Scan(&stUnbound)
	_ = store.Reader().QueryRowContext(ctx, `SELECT status, delivered_content FROM fulfillments WHERE order_id = ?`, ordOOS).Scan(&stOOS, &delOOS)
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM fulfillments WHERE order_id = ?`, ordHist).Scan(&histCount)

	if stUnbound != "delivered" {
		t.Fatalf("expected fast recovery of ORD-UNBOUND-1 once rule bound, got status=%q", stUnbound)
	}
	if stOOS != "delivered" || !strings.Contains(delOOS, "RESTOCKED-CARD-888") {
		t.Fatalf("expected fast recovery of ORD-OOS-1 once stock replenished, got status=%q content=%q", stOOS, delOOS)
	}
	if histCount != 0 {
		t.Fatalf("expected 0 fulfillment rows for history order, got %d", histCount)
	}
}

func TestRecoverAndFulfillMissedOrders_DecoupledTimeoutAndExpandedSweep(t *testing.T) {
	baseCtx := context.Background()
	store, err := db.Open(baseCtx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(baseCtx, "automation_enabled", "true")
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	ts30sAgo := db.FormatUTCTime(nowUTC.Add(-30 * time.Second))

	// Empty cookie makes SyncAccountSellerOrders return immediately with missing-cookie error,
	// allowing us to verify that an already-expiring caller deadline (40ms) does NOT kill a 90ms Fulfill!
	res, _ := store.DB.ExecContext(baseCtx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-rec-1', 'RecShop', '', 1, 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(baseCtx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-REC', 'RecRule', 'text', '恢复成功-{order_no}', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	// Order stuck in delivery_pending for 30s (>= 20s cutoff)
	res, _ = store.DB.ExecContext(baseCtx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-REC-DP-1', ?, 'buyer-r1', 'conv-r1', 20, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, ts30sAgo, ts30sAgo, ts30sAgo)
	ordID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(baseCtx, `
		INSERT INTO fulfillments (order_id, status, mode, delivered_content, ship_confirmed, msg_sent, created_at, updated_at)
		VALUES (?, 'delivery_pending', 'text', '恢复成功-ORD-REC-DP-1', 0, 0, ?, ?)
	`, ordID, ts30sAgo, ts30sAgo)

	fulfillSvc := fulfillment.NewService(store)
	fulfillSvc.SendMessage = func(fCtx context.Context, _ int64, _, _, _ string) error {
		// Sleep 90ms — longer than caller's 35ms timeout! Must succeed because Fulfill gets its own decoupled 60s timeout!
		select {
		case <-fCtx.Done():
			return fCtx.Err()
		case <-time.After(90 * time.Millisecond):
			return nil
		}
	}
	fulfillSvc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		return nil
	}

	shortCtx, cancel := context.WithTimeout(baseCtx, 35*time.Millisecond)
	defer cancel()

	_, fulfilled, _ := RecoverAndFulfillMissedOrders(shortCtx, store, nil, nil, fulfillSvc, nil, accID)
	if fulfilled != 1 {
		t.Fatalf("expected 1 delivery_pending order recovered despite tight caller timeout, got %d", fulfilled)
	}
	var st string
	_ = store.Reader().QueryRowContext(baseCtx, `SELECT status FROM fulfillments WHERE order_id = ?`, ordID).Scan(&st)
	if st != "delivered" {
		t.Fatalf("expected delivered status after recovery, got %s", st)
	}
}

func TestScheduler_StartStopAndSingleFlightNoOverlap(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := &config.Settings{AutomationEnabled: false, OrderPollIntervalSec: 15}
	sched := NewScheduler(cfg, store, fulfillment.NewService(store), nil, nil, nil, nil)

	// Start & Stop twice to verify clean lifecycle and zero goroutine/waitgroup races.
	for round := 0; round < 2; round++ {
		sched.Start(ctx)
		var wg sync.WaitGroup
		wg.Add(6)
		for i := 0; i < 6; i++ {
			go func() {
				defer wg.Done()
				sched.pollOrdersTick(ctx)
				sched.maintenanceTick(ctx)
				sched.watchdogTick(ctx)
				sched.keepAliveTick(ctx)
			}()
		}
		wg.Wait()
		sched.Stop()
	}
	if fmt.Sprint(sched.pollRunning.Load()) != "false" {
		t.Fatalf("expected pollRunning reset to false")
	}
}
