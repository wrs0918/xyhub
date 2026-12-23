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

func TestChallenger_HistoricalOrderRejection(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "hist_reject.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-hist', 'HistShop', 1, 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-HIST', 'HistProd', 'text', '固定交付内容', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	insertOrd := func(orderNo, source string, isHistory int) int64 {
		r, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'b1', 'conv-h', 10.0, 1, 'paid', ?, 'xianyu', ?, ?, ?, ?)
		`, accID, orderNo, prodID, source, isHistory, nowStr, nowStr, nowStr)
		if iErr != nil {
			t.Fatalf("insert order %s: %v", orderNo, iErr)
		}
		id, _ := r.LastInsertId()
		return id
	}

	histFlagID := insertOrd("ORD-HIST-FLAG", "live", 1)
	histSourceID := insertOrd("ORD-HIST-SRC", "history", 0)

	svc := NewService(store)
	var sendCalls atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		sendCalls.Add(1)
		return nil
	}

	for _, id := range []int64{histFlagID, histSourceID} {
		rec, fErr := svc.Fulfill(ctx, id, FulfillOptions{Actor: "scheduler"})
		if fErr == nil || rec != nil {
			t.Fatalf("historical order %d MUST be rejected, got rec=%+v err=%v", id, rec, fErr)
		}
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("historical order must never trigger IM send, got %d", sendCalls.Load())
	}
}

func TestChallenger_MultiStepPartialWebhookAndSupplierMsgSentGuard(t *testing.T) {
	ctx := context.Background()
	var (
		mu         sync.Mutex
		failStep   = 2 // Attempt 1 fails on slot 2 (409), Attempt 2 fails on slot 3 (409), Attempt 3 succeeds!
		whCalls    int
	)
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		whCalls++
		idem := r.Header.Get("Idempotency-Key")
		suffix := idem[len(idem)-1:]
		if (failStep == 2 && suffix == "2") || (failStep == 3 && suffix == "3") {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"ok":false,"error":"non-retryable oos on slot ` + suffix + `"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                true,
			"external_order_id": "WH-M-" + suffix,
			"content":           "KEY-M-" + suffix,
			"cost_cny":          3.0,
		})
	}))
	defer whSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "wh_multi_step.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-m', 'MShop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, webhook_url, webhook_method, active, created_at, updated_at)
		VALUES ('SKU-M', 'MProd', 'webhook', '{{codes}}', ?, 'POST', 1, ?, ?)
	`, whSrv.URL+"/wh", nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-M-3', ?, 'b-m', 'conv-m', 30.0, 3, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(whSrv.Client()), suppliers.WithAllowPrivate(true)}
	var sentMsgs []string
	var shipCalls atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, text string) error {
		sentMsgs = append(sentMsgs, text)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		shipCalls.Add(1)
		return nil
	}

	// Attempt 1: slot 1 delivered & sent, slot 2 fails -> partial-1
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || !rec1.MsgSent || rec1.UpstreamStatus != "partial" {
		t.Fatalf("attempt 1 mismatch: rec=%+v err=%v", rec1, err1)
	}
	if len(sentMsgs) != 1 || !strings.Contains(sentMsgs[0], "KEY-M-1") {
		t.Fatalf("attempt 1 must send KEY-M-1, got %v", sentMsgs)
	}
	if _, rbErr := svc.RollbackStockBatch(ctx, orderID, "ORD-M-3", "SKU-M", "test", "guard"); !errors.Is(rbErr, ErrPlaintextAlreadySent) {
		t.Fatalf("msg_sent==1 must block rollback, got %v", rbErr)
	}

	// Attempt 2: slot 2 succeeds, slot 3 fails -> must send ONLY KEY-M-2 (not KEY-M-1)!
	mu.Lock()
	failStep = 3
	mu.Unlock()
	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 == nil || rec2 == nil || !rec2.MsgSent || rec2.UpstreamStatus != "partial" {
		t.Fatalf("attempt 2 mismatch: rec=%+v err=%v", rec2, err2)
	}
	if len(sentMsgs) != 2 || !strings.Contains(sentMsgs[1], "KEY-M-2") || strings.Contains(sentMsgs[1], "KEY-M-1") {
		t.Fatalf("attempt 2 must send ONLY KEY-M-2, got %v", sentMsgs)
	}

	// Attempt 3: slot 3 succeeds -> must send ONLY KEY-M-3 and confirm shipment!
	mu.Lock()
	failStep = 0
	mu.Unlock()
	rec3, err3 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err3 != nil || rec3 == nil || rec3.Status != "delivered" || !rec3.ShipConfirmed {
		t.Fatalf("attempt 3 mismatch: rec=%+v err=%v", rec3, err3)
	}
	if len(sentMsgs) != 3 || !strings.Contains(sentMsgs[2], "KEY-M-3") || strings.Contains(sentMsgs[2], "KEY-M-1") || strings.Contains(sentMsgs[2], "KEY-M-2") {
		t.Fatalf("attempt 3 must send ONLY KEY-M-3, got %v", sentMsgs)
	}
	if shipCalls.Load() != 1 || whCalls != 5 { // Att1: 1+2(fail)=2; Att2: 2+3(fail)=2; Att3: 3=1 -> total 5
		t.Fatalf("unexpected shipCalls=%d whCalls=%d", shipCalls.Load(), whCalls)
	}
}

func TestChallenger_PushRefundingEvidencePack_MultiOrderConcurrentNoContentionError(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "refund_multi_conc.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-rm', 'RM', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, warranty_type, created_at, updated_at) VALUES ('SKU-RM', 'ProdRM', 'redeem_code', ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	const numOrders = 5
	orderIDs := make([]int64, numOrders)
	for i := 0; i < numOrders; i++ {
		r, _ := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'b', 'Buyer', 'conv-rm', 29.9, 1, 'refunding', 'xianyu', ?, ?, ?)
		`, accID, fmt.Sprintf("512763537824109900%d", i), prodID, nowStr, nowStr, nowStr)
		orderIDs[i], _ = r.LastInsertId()
	}

	var mu sync.Mutex
	pushedByOrder := make(map[string]int)
	notifyFn := func(ctx context.Context, event, title, markdown string) error {
		mu.Lock()
		pushedByOrder[title]++
		mu.Unlock()
		return nil
	}

	var wg sync.WaitGroup
	gate := make(chan struct{})
	for _, oid := range orderIDs {
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(id int64) {
				defer wg.Done()
				<-gate
				if _, pErr := PushRefundingEvidencePack(ctx, store, notifyFn, id, "conc_probe"); pErr != nil {
					t.Errorf("order %d PushRefundingEvidencePack error: %v", id, pErr)
				}
			}(oid)
		}
	}
	close(gate)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(pushedByOrder) != numOrders {
		t.Fatalf("expected %d unique order pushes, got %d (%v)", numOrders, len(pushedByOrder), pushedByOrder)
	}
	for title, cnt := range pushedByOrder {
		if cnt != 1 {
			t.Fatalf("expected 1 push for %q, got %d", title, cnt)
		}
	}
}
