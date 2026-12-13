package jobs

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// #13: Verify querySweepCandidates uses idx_orders_acct_status_hist_paid via EXPLAIN QUERY PLAN
// AND STOCK_INSUFFICIENT recovery checks StockUnexpiredCond and rolled-back older cards.
func TestQuerySweepCandidates_IndexPlanAndStockRecovery(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "sweep_plan.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	now := db.NowUTC()
	nowStr := db.FormatUTCTime(now)
	cutoff24h := db.FormatUTCTime(now.Add(-sweepWindow24h))
	cutoffProc3m := db.FormatUTCTime(now.Add(-sweepStaleProcessingAge))
	cutoffFailed90s := db.FormatUTCTime(now.Add(-sweepFailedCooldownAge))
	cutoffPending20s := db.FormatUTCTime(now.Add(-sweepDeliveryPendingAge))

	// 1. EXPLAIN QUERY PLAN proof
	rows, err := store.Reader().QueryContext(ctx, `
		EXPLAIN QUERY PLAN
		SELECT o.id, o.order_no
		FROM orders o
		JOIN accounts a ON a.id = o.account_id
		LEFT JOIN fulfillments f ON f.order_id = o.id
		LEFT JOIN products p ON p.id = o.product_id
		WHERE o.account_id = ?
		  AND o.is_history = 0
		  AND o.status IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款', 'shipped')
		  AND LOWER(COALESCE(o.source, '')) != 'history'
		  AND (o.paid_at >= ? OR (o.paid_at IS NULL AND o.created_at >= ?))
		  AND (
		      (
		          o.status IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款')
		          AND (
		              f.id IS NULL
		              OR f.status = 'pending'
		              OR (f.status = 'processing' AND f.updated_at <= ?)
		              OR (f.status = 'failed' AND f.updated_at <= ?)
		          )
		      )
		      OR (
		          o.status IN ('paid', 'pending_ship', '待发货', '已付款', '买家已付款', 'shipped')
		          AND f.status IN ('delivery_pending', 'webhook_pending')
		          AND f.updated_at <= ?
		      )
		  )
		LIMIT 50
	`, 1, cutoff24h, cutoff24h, cutoffProc3m, cutoffFailed90s, cutoffPending20s)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()

	var plans []string
	hitIdx := false
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plans = append(plans, detail)
		if strings.Contains(detail, "idx_orders_acct_status_hist_paid") {
			hitIdx = true
		}
	}
	t.Logf("EXPLAIN QUERY PLAN:\n%s", strings.Join(plans, "\n"))
	if !hitIdx {
		t.Fatalf("expected querySweepCandidates to use idx_orders_acct_status_hist_paid, got plan:\n%s", strings.Join(plans, "\n"))
	}

	// 2. STOCK_INSUFFICIENT recovery: expired card must NOT trigger, rolled-back older card MUST trigger.
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, enabled, seller_type, created_at, updated_at)
		VALUES ('acc-sw', 'Shop', 'c=1', 'valid', 1, 'personal', ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	oneHourAgo := db.FormatUTCTime(now.Add(-1 * time.Hour))
	resP, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, active, created_at, updated_at)
		VALUES ('SKU-SW', 'StockProd', 'stock', 1, ?, ?)
	`, oneHourAgo, oneHourAgo)
	prodID, _ := resP.LastInsertId()

	failUpdatedAt := db.FormatUTCTime(now.Add(-10 * time.Second)) // within 90s failed cooldown
	resO, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-SW-1', ?, 'b1', 'c1', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, oneHourAgo, oneHourAgo, oneHourAgo)
	ordID, _ := resO.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, error_category, updated_at, created_at)
		VALUES (?, 'ORD-SW-1', 'SKU-SW', 'failed', 'stock', 'STOCK_INSUFFICIENT', ?, ?)
	`, ordID, failUpdatedAt, failUpdatedAt)

	// Insert an EXPIRED available card -> must NOT trigger recovery.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, expires_at, created_at)
		VALUES (?, 'EXPIRED-CARD', 'h-exp', 'available', ?, ?)
	`, prodID, db.FormatUTCTime(now.Add(-1*time.Minute)), nowStr)

	cands, err := querySweepCandidates(ctx, store.Reader(), accID, now, 50)
	if err != nil {
		t.Fatalf("querySweepCandidates (expired): %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("expected 0 candidates when only expired card exists, got %d", len(cands))
	}

	// Insert a rolled-back OLDER card (created_at < failUpdatedAt) that is unexpired -> MUST trigger recovery.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, expires_at, created_at)
		VALUES (?, 'ROLLED-BACK-OLD-CARD', 'h-rb', 'available', ?, ?)
	`, prodID, db.FormatUTCTime(now.Add(24*time.Hour)), db.FormatUTCTime(now.Add(-2*time.Hour)))

	cands, err = querySweepCandidates(ctx, store.Reader(), accID, now, 50)
	if err != nil {
		t.Fatalf("querySweepCandidates (rolled back): %v", err)
	}
	if len(cands) != 1 || cands[0].orderID != ordID {
		t.Fatalf("expected rolled-back older unexpired card to trigger recovery, got %+v", cands)
	}
}

// #14: DB read error on settings must fail-closed on active write tasks.
func TestJobs_FailClosedOnSettingsError(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "failclosed.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	_ = store.Close() // closed DB forces GetSetting / IsAutomationEnabled to return errors

	sched := &Scheduler{Store: store, ConnMgr: &xianyu.ConnectionManager{}}
	noonCST := time.Date(2026, 12, 13, 12, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if n := sched.runAutoConfirmNudge(ctx, noonCST); n != 0 {
		t.Fatalf("expected fail-closed 0 nudges on DB error, got %d", n)
	}
	if healed := sched.tryCookieCloudAutoHeal(ctx); healed {
		t.Fatalf("expected fail-closed false on CookieCloud auto-heal DB error")
	}
}

// #44: runScheduledRelists CAS-claims scheduled -> publishing and persists outcome even if tick ctx cancels.
func TestRunScheduledRelists_CASClaimAndDetachedPersist(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "relist_cas.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	now := db.NowUTC()
	nowStr := db.FormatUTCTime(now)
	pastSched := db.FormatUTCTime(now.Add(-2 * time.Minute))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, enabled, seller_type, created_at, updated_at)
		VALUES ('acc-rl', 'Shop', 'cookie2=ok', 'valid', 1, 'personal', ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	resL, _ := store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, quantity, status, scheduled_at, created_at, updated_at)
		VALUES (?, 'Relist Item', 'Desc', 19.9, 1, 'scheduled', ?, ?, ?)
	`, accID, pastSched, nowStr, nowStr)
	listingID, _ := resL.LastInsertId()

	tickCtx, tickCancel := context.WithCancel(ctx)
	origPublish := publishItemFn
	defer func() { publishItemFn = origPublish }()

	var statusDuringPublish string
	publishItemFn = func(pCtx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult {
		_ = store.Reader().QueryRowContext(context.Background(), `SELECT status FROM listings WHERE id = ?`, listingID).Scan(&statusDuringPublish)
		// Simulate tick context expiring right as upstream publish succeeds!
		tickCancel()
		return &xianyu.PublishResult{Success: true, ItemID: "NEW-ITEM-999", EffectiveQuantity: 1}
	}

	sched := &Scheduler{Store: store}
	published := sched.runScheduledRelists(tickCtx)
	if published != 1 {
		t.Fatalf("expected 1 published, got %d", published)
	}
	if statusDuringPublish != "publishing" {
		t.Fatalf("expected CAS status 'publishing' before publish call, got %q", statusDuringPublish)
	}

	var finalStatus, finalItemID string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status, item_id FROM listings WHERE id = ?`, listingID).Scan(&finalStatus, &finalItemID)
	if finalStatus != "published" || finalItemID != "NEW-ITEM-999" {
		t.Fatalf("expected detached persist to mark published with NEW-ITEM-999, got status=%q item_id=%q", finalStatus, finalItemID)
	}
}
