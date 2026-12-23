package jobs_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/notify"
)

// Reproducible bug: pollOrdersTick's refundNotifyFn swallows NotifySvc.Send failures
// and returns nil, causing PushRefundingEvidencePack to record evidence_pushed=true
// in order_operation_logs and permanently suppress retries after transient webhook/WeCom errors.
func TestP1Challenger_PollOrdersTick_NotifyFailureMustNotPoisonEvidenceDedup(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "refund_notify_fail.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	var failMode atomic.Bool
	failMode.Store(true)
	var successCount atomic.Int32

	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"err":"transient 500"}`))
			return
		}
		successCount.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer hookSrv.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "false")
	_ = store.SetSetting(ctx, "notify_webhook_url", hookSrv.URL)
	_ = store.SetSetting(ctx, "notify_events", "order_refunding")

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-rf', 'RFShop', 'unb=1; _m_h5_tk=tok;', 'valid', 'personal', 1, 0, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, warranty_type, active, created_at, updated_at)
		VALUES ('SKU-RF', '月卡', 'stock', '{{content}}', 'first_login', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	r, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, buyer_nick, conversation_id, item_title, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-RETRY-EVIDENCE-1', ?, 'b1', 'Buyer', 'conv-rf-1', '月卡商品', 29.9, 1, 'refunding', 'ws', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ordID, _ := r.LastInsertId()

	notifySvc := notify.NewService(store)
	notifySvc.AllowPrivate = true
	sched := jobs.NewScheduler(&config.Settings{}, store, nil, nil, nil, notifySvc, nil)

	// Tick 1: webhook returns 500 -> evidence_pushed must NOT be recorded!
	sched.PollOrdersTick(ctx)

	var logCnt int
	_ = store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM order_operation_logs
		WHERE order_id = ? AND event_type = ? AND metadata_json LIKE '%"evidence_pushed":true%'
	`, ordID, db.OrderEventRefundAlert).Scan(&logCnt)
	if logCnt != 0 {
		t.Fatalf("failed NotifySvc.Send poisoned order_operation_logs with evidence_pushed=true (count=%d)", logCnt)
	}

	// Tick 2: webhook recovers -> must retry and succeed!
	failMode.Store(false)
	sched.PollOrdersTick(ctx)
	if successCount.Load() != 1 {
		t.Fatalf("expected retry push after transient notify failure, got %d pushes", successCount.Load())
	}
}
