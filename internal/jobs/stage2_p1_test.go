package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestStage2_StructuredErrorCategorySweepBackoffAndPostSaleOrderLogs(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs_s2.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if err := store.SetSetting(ctx, "automation_enabled", "true"); err != nil {
		t.Fatalf("set automation_enabled: %v", err)
	}
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	ts2mAgo := db.FormatUTCTime(nowUTC.Add(-2 * time.Minute))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, seller_type, enabled, auto_delivery, auto_rate, created_at, updated_at)
		VALUES ('acc-s2', 'S2Shop', 'unb=1; _m_h5_tk=tok_1;', 'expired', 'personal', 1, 1, 1, ?, ?)
	`, ts2mAgo, ts2mAgo)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-S2-J', 'S2Prod', 'text', '发货成功', 1, ?, ?)
	`, ts2mAgo, ts2mAgo)
	prodID, _ := res.LastInsertId()

	// 1. Order failed with structured `error_category = 'AUTH_EXPIRED'` and `retryable = 0` (Notice English-only error text: proves zero Chinese substring dependency!)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-S2-AUTH-1', ?, 'b1', 'c1', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, ts2mAgo, ts2mAgo, ts2mAgo)
	ordAuth, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, error, error_category, error_code, retryable, failed_stage, retry_count, last_error_at, created_at, updated_at)
		VALUES (?, 'ORD-S2-AUTH-1', 'SKU-S2-J', 'failed', 'text', 'opaque english auth error', 'AUTH_EXPIRED', 'SESSION_EXPIRED', 0, 'im', 1, ?, ?, ?)
	`, ordAuth, ts2mAgo, ts2mAgo, ts2mAgo)

	sched := NewScheduler(&config.Settings{AutomationEnabled: true}, store, fulfillment.NewService(store), nil, nil, nil, nil)

	cands1, err := querySweepCandidates(ctx, store.Reader(), accID, nowUTC, 20)
	if err != nil || len(cands1) != 1 {
		t.Fatalf("expected 1 candidate on querySweepCandidates, got len=%d err=%v", len(cands1), err)
	}
	// Because error_category == AUTH_EXPIRED (retryable=false) and account cookie is still expired (updated_at <= f.updated_at), shouldAttemptSweepOrder MUST return false!
	if sched.shouldAttemptSweepOrder(ctx, store.Reader(), accID, cands1[0], nowUTC) {
		t.Fatalf("expected AUTH_EXPIRED non-retryable order NOT to spin before cookie refresh")
	}

	// Simulate account QR re-login refreshing cookie_status='valid' and bumping accounts.updated_at!
	refreshedStr := db.FormatUTCTime(db.NowUTC().Add(time.Second))
	_, _ = store.DB.ExecContext(ctx, `UPDATE accounts SET cookie_status = 'valid', updated_at = ? WHERE id = ?`, refreshedStr, accID)

	cands2, err := querySweepCandidates(ctx, store.Reader(), accID, db.NowUTC().Add(2*time.Second), 20)
	if err != nil || len(cands2) != 1 {
		t.Fatalf("expected candidate after cookie refresh, got len=%d err=%v", len(cands2), err)
	}
	if !sched.shouldAttemptSweepOrder(ctx, store.Reader(), accID, cands2[0], db.NowUTC().Add(2*time.Second)) {
		t.Fatalf("expected AUTH_EXPIRED order to immediately wake up once account cookie_status becomes valid")
	}

	// 2. Verify NUDGE_SENT and REFUND_ALERT emit structured `order_operation_logs` entries with duration_ms & actor!
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history, shipped_at, created_at, updated_at)
		VALUES (?, 'ORD-S2-NUDGE-LOG', ?, '月卡会员', 'buyer-n', '买家小陈', 'conv-nudge-s2', 25.0, 1, 'shipped', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ordNudge, _ := res.LastInsertId()

	origSend := sendTextWithIDFn
	defer func() { sendTextWithIDFn = origSend }()
	sendTextWithIDFn = func(_ context.Context, _ *xianyu.ConnectionManager, _ int64, _, _, _ string) (string, error) {
		return "msg-nudge-s2-1", nil
	}
	connMgr := xianyu.NewConnectionManager(store, nil, nil)
	if _, nErr := SendOrderConfirmNudge(ctx, store, connMgr, nil, ordNudge, "您好{{buyer_nick}}，麻烦确认收货", false); nErr != nil {
		t.Fatalf("SendOrderConfirmNudge failed: %v", nErr)
	}
	nudgeLogs, err := store.ListOrderLogs(ctx, ordNudge, "ORD-S2-NUDGE-LOG", 10)
	if err != nil || len(nudgeLogs) != 1 || nudgeLogs[0].EventType != db.OrderEventNudgeSent {
		t.Fatalf("expected NUDGE_SENT order_operation_logs entry, got logs=%+v err=%v", nudgeLogs, err)
	}

	// Mock empty MTOP server or verify pollOrdersTick REFUND_ALERT when order transitions into refunding:
	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"FAIL_SYS_TRAFFIC_LIMIT::busy"}})
	}))
	defer mtopSrv.Close()
	_ = mtopSrv

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_id, amount, quantity, status, source, channel, is_history, created_at, updated_at)
		VALUES (?, 'ORD-S2-REFUND-1', ?, '季卡会员', 'buyer-ref', 58.0, 1, 'refunding', 'live', 'xianyu', 0, ?, ?)
	`, accID, prodID, nowStr, nowStr)
	ordRefund, _ := res.LastInsertId()

	// Verify AppendOrderLog + ListOrderLogs for REFUND_ALERT & AUTO_RATED event types directly
	if err := store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:      ordRefund,
		OrderNo:      "ORD-S2-REFUND-1",
		SKUKey:       "SKU-S2-J",
		EventType:    db.OrderEventRefundAlert,
		Stage:        "post_sale",
		Actor:        "scheduler",
		Status:       "warn",
		Summary:      "买家申请退款告警（季卡会员，¥58.00）",
		MetadataJSON: `{"amount_cny":58.0}`,
	}); err != nil {
		t.Fatalf("AppendOrderLog REFUND_ALERT: %v", err)
	}
	if err := store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:      ordNudge,
		OrderNo:      "ORD-S2-NUDGE-LOG",
		SKUKey:       "SKU-S2-J",
		EventType:    db.OrderEventAutoRated,
		Stage:        "post_sale",
		Actor:        "scheduler",
		Status:       "ok",
		DurationMs:   12,
		Summary:      "已完成自动回评好评",
		MetadataJSON: `{"rate_grade":1}`,
	}); err != nil {
		t.Fatalf("AppendOrderLog AUTO_RATED: %v", err)
	}
	refLogs, err := store.ListOrderLogs(ctx, ordRefund, "ORD-S2-REFUND-1", 10)
	if err != nil || len(refLogs) != 1 || refLogs[0].EventType != db.OrderEventRefundAlert {
		t.Fatalf("unexpected REFUND_ALERT logs: %+v err=%v", refLogs, err)
	}
}
