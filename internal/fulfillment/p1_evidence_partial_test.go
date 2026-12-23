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
	"unicode/utf8"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestPushRefundingEvidencePack_IdempotentConcurrentAndWeComSafe(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "refund_evidence.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-ref', 'ShopRef', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	longTitle := "企业级 AI 助手会员年卡独享" + strings.Repeat("超长标题文字填充测试", 40)
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, description, warranty_type, created_at, updated_at) VALUES ('SKU-REF', ?, '仅保首登，激活后不退换', 'first_login', ?, ?)`, longTitle, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, paid_at, shipped_at, created_at, updated_at)
		VALUES (?, '5127635378241099888', ?, ?, 'buyer-r1', 'DisputeBuyer', 'conv-ref-1', 199.00, 1, 'refunding', 'xianyu', ?, ?, ?, ?)
	`, accID, prodID, longTitle, nowStr, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, created_at, updated_at)
		VALUES (?, '5127635378241099888', 'delivered', 'supplier', 'UP-EXT-999', 'secret-card-do-not-leak', 1, 1, ?, ?)
	`, orderID, nowStr, nowStr)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, order_id, status, consumed_at, created_at)
		VALUES (?, 'CARD-HASH-CHECK', 'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789', ?, 'consumed', ?, ?)
	`, prodID, orderID, nowStr, nowStr)

	for i := 1; i <= 5; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO messages (account_id, external_id, conversation_id, sender_id, sender_nick, direction, content, created_at)
			VALUES (?, ?, 'conv-ref-1', 'buyer-r1', 'DisputeBuyer', 'in', ?, ?)
		`, accID, fmt.Sprintf("msg-ref-%d", i), fmt.Sprintf("第%d条消息：%s", i, strings.Repeat("详细描述测试内容", 40)), nowStr)
	}

	// 1. Notify error does NOT poison idempotency marker.
	var pushCalls atomic.Int32
	pushedErr, err := PushRefundingEvidencePack(ctx, store, func(ctx context.Context, event, title, markdown string) error {
		pushCalls.Add(1)
		return errors.New("wecom transient error")
	}, orderID, "scheduler")
	if err == nil || pushedErr {
		t.Fatalf("expected error on notify failure, got pushed=%v err=%v", pushedErr, err)
	}

	// 2. Concurrent callers on same orderID MUST serialize via per-orderID lock and push EXACTLY once!
	var (
		mu         sync.Mutex
		pushedMD   string
		pushedEv   string
		pushedTit  string
		trueCount  int
		falseCount int
	)
	notifyOK := func(ctx context.Context, event, title, markdown string) error {
		pushCalls.Add(1)
		mu.Lock()
		pushedEv = event
		pushedTit = title
		pushedMD = markdown
		mu.Unlock()
		return nil
	}

	var wg sync.WaitGroup
	var resMu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, pErr := PushRefundingEvidencePack(ctx, store, notifyOK, orderID, "poll_orders")
			if pErr != nil {
				t.Errorf("concurrent PushRefundingEvidencePack error: %v", pErr)
				return
			}
			resMu.Lock()
			if p {
				trueCount++
			} else {
				falseCount++
			}
			resMu.Unlock()
		}()
	}
	wg.Wait()

	if trueCount != 1 || falseCount != 7 {
		t.Fatalf("expected exactly 1 push and 7 idempotent skips, got true=%d false=%d", trueCount, falseCount)
	}
	// Total calls = 1 failed + 1 succeeded = 2
	if pushCalls.Load() != 2 {
		t.Fatalf("expected total 2 notify calls (1 failed + 1 succeeded), got %d", pushCalls.Load())
	}

	mu.Lock()
	ev, tit, md := pushedEv, pushedTit, pushedMD
	mu.Unlock()
	if ev != "order_refunding" || !strings.Contains(tit, "5127635378241099888") {
		t.Fatalf("unexpected notify event/title: ev=%q title=%q", ev, tit)
	}
	if len(md) > 3500 {
		t.Fatalf("WeCom markdown exceeded 3500 bytes: got %d", len(md))
	}
	if !utf8.ValidString(md) {
		t.Fatalf("truncated WeCom markdown is not valid UTF-8")
	}
	for _, want := range []string{"5127635378241099888", "first_login", "UP-EXT-999", "abcdef0123456789", "第5条消息"} {
		if !strings.Contains(md, want) {
			t.Fatalf("WeCom evidence markdown missing %q:\n%s", want, md)
		}
	}

	// Verify order_operation_logs recorded REFUND_ALERT with evidence_pushed=true exactly once.
	logs, err := store.ListOrderLogs(ctx, orderID, "", 50)
	if err != nil {
		t.Fatalf("ListOrderLogs: %v", err)
	}
	alertLogCount := 0
	for _, lg := range logs {
		if lg.EventType == db.OrderEventRefundAlert && strings.Contains(lg.MetadataJSON, `"evidence_pushed":true`) {
			alertLogCount++
		}
	}
	if alertLogCount != 1 {
		t.Fatalf("expected 1 REFUND_ALERT log with evidence_pushed=true, got %d (%+v)", alertLogCount, logs)
	}

	// Subsequent call is idempotent (returns false, nil).
	again, err := PushRefundingEvidencePack(ctx, store, notifyOK, orderID, "manual")
	if err != nil || again || pushCalls.Load() != 2 {
		t.Fatalf("expected idempotent no-op, got pushed=%v err=%v calls=%d", again, err, pushCalls.Load())
	}
}

func TestWebhookMultiQtyPartialFailure_SendsPartialAlertsAndResumesIdempotently(t *testing.T) {
	ctx := context.Background()
	var (
		mu          sync.Mutex
		failSlot3   = true
		whCalls     int
		idemCalls   = make(map[string]int)
	)

	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		whCalls++
		idem := r.Header.Get("Idempotency-Key")
		idemCalls[idem]++
		if strings.HasSuffix(idem, "-3") && failSlot3 {
			w.WriteHeader(http.StatusConflict) // non-retryable 4xx -> triggers partial failure handling!
			_, _ = w.Write([]byte(`{"ok":false,"error":"slot 3 out of stock"}`))
			return
		}
		suffix := idem[len(idem)-1:]
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                true,
			"external_order_id": "WH-EXT-" + suffix,
			"content":           "WH-KEY-" + suffix,
			"cost_cny":          4.50,
		})
	}))
	defer whSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wh_partial.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-whp', 'WHShop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, webhook_url, webhook_method, active, created_at, updated_at)
		VALUES ('SKU-WHP', 'WHPartialProd', 'webhook', '卡密：\n{{codes}}', ?, 'POST', 1, ?, ?)
	`, whSrv.URL+"/fulfill", nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-WHP-3', ?, 'b1', 'conv-whp', 45.0, 3, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(whSrv.Client()), suppliers.WithAllowPrivate(true)}
	var sentMsgs []string
	var shipCalls atomic.Int32
	var notifyMu sync.Mutex
	var alerts []string
	svc.SendMessage = func(_ context.Context, _ int64, _, _, text string) error {
		sentMsgs = append(sentMsgs, text)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		shipCalls.Add(1)
		return nil
	}
	svc.Notify = func(_ context.Context, event, title, md string) error {
		notifyMu.Lock()
		alerts = append(alerts, event+"|"+title+"|"+md)
		notifyMu.Unlock()
		return nil
	}

	// Attempt 1: slots 1 & 2 succeed, slot 3 fails with 409 -> partial send + manual reissue alert!
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.Status != "failed" {
		t.Fatalf("expected attempt 1 partial failure, got rec=%+v err=%v", rec1, err1)
	}
	if rec1.UpstreamStatus != "partial" || rec1.ErrorCode != "PARTIAL_DELIVERY_FAILED" || rec1.Retryable {
		t.Fatalf("unexpected webhook partial fields: %+v", rec1)
	}
	if !rec1.MsgSent || rec1.ShipConfirmed || shipCalls.Load() != 0 {
		t.Fatalf("expected MsgSent=true, ShipConfirmed=false, shipCalls=0; got msg=%v ship=%v calls=%d", rec1.MsgSent, rec1.ShipConfirmed, shipCalls.Load())
	}
	if len(sentMsgs) != 1 || !strings.Contains(sentMsgs[0], "WH-KEY-1") || !strings.Contains(sentMsgs[0], "WH-KEY-2") || !strings.Contains(sentMsgs[0], "已先为您发出 2 件") {
		t.Fatalf("unexpected partial IM message: %v", sentMsgs)
	}

	// Verify msg_sent == 1 strictly blocks stock rollback.
	if _, rbErr := svc.RollbackStockBatch(ctx, orderID, "ORD-WHP-3", "SKU-WHP", "test", "should block"); !errors.Is(rbErr, ErrPlaintextAlreadySent) {
		t.Fatalf("expected ErrPlaintextAlreadySent when msg_sent==1, got %v", rbErr)
	}

	svc.StopWorkers()
	notifyMu.Lock()
	foundManualAlert := false
	for _, a := range alerts {
		if strings.Contains(a, "人工补发") {
			foundManualAlert = true
		}
	}
	notifyMu.Unlock()
	if !foundManualAlert {
		t.Fatalf("expected manual reissue alert on webhook partial failure, got %v", alerts)
	}

	// Attempt 2: slot 3 fixed -> ForceRetry sends ONLY WH-KEY-3, never re-buys slots 1 & 2, confirms shipment!
	mu.Lock()
	failSlot3 = false
	mu.Unlock()

	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("attempt 2 webhook partial resume failed: rec=%+v err=%v", rec2, err2)
	}
	if rec2.UpstreamStatus != "delivered" || !rec2.MsgSent || !rec2.ShipConfirmed {
		t.Fatalf("unexpected rec2 state: %+v", rec2)
	}
	if len(sentMsgs) != 2 || !strings.Contains(sentMsgs[1], "WH-KEY-3") || strings.Contains(sentMsgs[1], "WH-KEY-1") || strings.Contains(sentMsgs[1], "WH-KEY-2") {
		t.Fatalf("2nd IM message must send ONLY WH-KEY-3, got %v", sentMsgs)
	}
	if shipCalls.Load() != 1 {
		t.Fatalf("expected 1 ConfirmShipment after completion, got %d", shipCalls.Load())
	}
	if !strings.Contains(rec2.DeliveredContent, "WH-KEY-1") || !strings.Contains(rec2.DeliveredContent, "WH-KEY-2") || !strings.Contains(rec2.DeliveredContent, "WH-KEY-3") {
		t.Fatalf("final DeliveredContent missing keys: %q", rec2.DeliveredContent)
	}

	mu.Lock()
	if whCalls != 4 { // 2 success + 1 fail on slot 3 + 1 retry on slot 3
		t.Fatalf("expected 4 total webhook HTTP calls (zero re-buy for slots 1..2), got %d (%v)", whCalls, idemCalls)
	}
	if idemCalls["xy-ORD-WHP-3-SKU-WHP-1"] != 1 || idemCalls["xy-ORD-WHP-3-SKU-WHP-2"] != 1 || idemCalls["xy-ORD-WHP-3-SKU-WHP-3"] != 2 {
		t.Fatalf("unexpected idempotency call distribution: %v", idemCalls)
	}
	mu.Unlock()

	// Attempt 3: Terminal idempotency -> 0 extra webhook, IM, or shipment calls.
	if _, err3 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true}); err3 != nil {
		t.Fatalf("post-delivery retry failed: %v", err3)
	}
	if len(sentMsgs) != 2 || shipCalls.Load() != 1 {
		t.Fatalf("post-delivery retry sent duplicate IM or shipment")
	}
}
