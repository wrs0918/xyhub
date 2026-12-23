package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestQuerySweepCandidates_PendingUpstreamExemptionAndHistoryRedline(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "sweep_p0.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")

	var deliveredReady atomic.Bool
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/v1/orders/UP-PA-30H":
				if deliveredReady.Load() {
					_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-PA-30H", "status": "delivered", "key": "KEY-PA-30H", "cost": 5.0})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-PA-30H", "status": "pending_activation"})
				return
			case "/v1/orders/approval_30h":
				if deliveredReady.Load() {
					_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "approval_30h", "status": "delivered", "key": "KEY-APR-30H", "cost": 6.0})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "approval_30h", "status": "pending_approval"})
				return
			case "/v1/orders/UP-AMB-30H":
				if deliveredReady.Load() {
					_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-AMB-30H", "status": "delivered", "key": "KEY-AMB-30H", "cost": 7.0})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-AMB-30H", "status": "processing"})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer supSrv.Close()

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	ts30hAgo := db.FormatUTCTime(nowUTC.Add(-30 * time.Hour))
	ts31dAgo := db.FormatUTCTime(nowUTC.Add(-31 * 24 * time.Hour))
	ts10mAgo := db.FormatUTCTime(nowUTC.Add(-10 * time.Minute))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-p0-sw', 'SweepShop', 'unb=1; _m_h5_tk=tok;', 'valid', 'personal', 1, 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	supCfg := `{
		"currency": "CNY", "fx": 1, "auth": {"type": "none"},
		"order": {"method": "POST", "path": "/v1/orders", "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"},
		"order_status": {"method": "GET", "path": "/v1/orders/{upstream_order_id}", "order_id_path": "orderId", "success_path": "status", "success_values": ["delivered", "completed"], "pending_values": ["pending_activation", "pending_approval", "processing"], "content_path": "key", "cost_path": "cost"}
	}`
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('SweepSup', 'generic_http', ?, '', ?, 1, ?, ?)
	`, supSrv.URL, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('SKU-SW-UP', 'SweepProd', 'supplier', '卡密：{{content}}', ?, 'UP-SKU', 1, ?, ?)
	`, supID, ts31dAgo, ts31dAgo)
	prodID, _ := res.LastInsertId()

	insertOrderWithFulfillment := func(orderNo, source string, isHistory int, paidAt string, fStatus, fUpStatus, fExtID, fErr, fErrCat string, fRetryable int) (int64, int64) {
		r, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'buyer-1', ?, 30.0, 1, 'paid', ?, 'xianyu', ?, ?, ?, ?)
		`, accID, orderNo, prodID, "conv-"+orderNo, source, isHistory, paidAt, paidAt, paidAt)
		if iErr != nil {
			t.Fatalf("insert order %s: %v", orderNo, iErr)
		}
		oid, _ := r.LastInsertId()
		if fStatus == "" {
			return oid, 0
		}
		rf, fErrDB := store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, supplier_id, external_order_id, upstream_status, error, error_category, retryable, created_at, updated_at)
			VALUES (?, ?, 'SKU-SW-UP', ?, 'supplier', ?, ?, ?, ?, ?, ?, ?, ?)
		`, oid, orderNo, fStatus, supID, fExtID, fUpStatus, fErr, fErrCat, fRetryable, ts10mAgo, ts10mAgo)
		if fErrDB != nil {
			t.Fatalf("insert fulfillment %s: %v", orderNo, fErrDB)
		}
		fid, _ := rf.LastInsertId()
		return oid, fid
	}

	// Exempted (> 24h, <= 30d, non-history, pending upstream):
	ordPA, _ := insertOrderWithFulfillment("ORD-PA-30H", "live", 0, ts30hAgo, "failed", "pending_activation", "UP-PA-30H", "pending_activation", "SUPPLIER_TIMEOUT", 1)
	ordApr, _ := insertOrderWithFulfillment("ORD-APR-30H", "live", 0, ts30hAgo, "failed", "pending_approval", "approval_30h", "waiting for approval_id=approval_30h", "SUPPLIER_TIMEOUT", 1)
	ordAmb, fidAmb := insertOrderWithFulfillment("ORD-AMB-30H", "live", 0, ts30hAgo, "failed", "ambiguous", "", "ambiguous 502", "SUPPLIER_TIMEOUT", 1)
	if _, sErr := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillment_slots (fulfillment_id, order_no, sku_key, slot_index, state, upstream_order_id, created_at, updated_at)
		VALUES (?, 'ORD-AMB-30H', 'SKU-SW-UP', 1, 'ambiguous', 'UP-AMB-30H', ?, ?)
	`, fidAmb, ts10mAgo, ts10mAgo); sErr != nil {
		t.Fatalf("insert ambiguous slot: %v", sErr)
	}
	// Error-text-only approval_id >24h candidate (verifies LIKE '%approval_id%' exemption clause)
	ordAprErrOnly, _ := insertOrderWithFulfillment("ORD-APR-ERR-30H", "live", 0, ts30hAgo, "failed", "", "", "upstream returned approval_id=pending", "SUPPLIER_TIMEOUT", 1)

	// Excluded (> 24h plain failed, > 24h unstarted, > 30d stale, and history redlines):
	insertOrderWithFulfillment("ORD-PLAIN-FAIL-30H", "live", 0, ts30hAgo, "failed", "", "", "bad request 400", "INTERNAL_ERR", 0)
	insertOrderWithFulfillment("ORD-UNSTARTED-30H", "live", 0, ts30hAgo, "", "", "", "", "", 0)
	insertOrderWithFulfillment("ORD-STALE-31D", "live", 0, ts31dAgo, "failed", "pending_activation", "UP-OLD-31D", "pending_activation", "SUPPLIER_TIMEOUT", 1)
	insertOrderWithFulfillment("ORD-HIST-FLAG", "live", 1, ts30hAgo, "failed", "pending_activation", "UP-HIST-1", "pending_activation", "SUPPLIER_TIMEOUT", 1)
	insertOrderWithFulfillment("ORD-HIST-SRC", "history", 0, ts30hAgo, "failed", "pending_activation", "UP-HIST-2", "pending_activation", "SUPPLIER_TIMEOUT", 1)

	cands, err := querySweepCandidates(ctx, store.Reader(), accID, nowUTC, 50)
	if err != nil {
		t.Fatalf("querySweepCandidates: %v", err)
	}

	gotOrderNos := make(map[string]sweepCandidate, len(cands))
	for _, c := range cands {
		gotOrderNos[c.orderNo] = c
	}

	wantIncluded := []string{"ORD-PA-30H", "ORD-APR-30H", "ORD-AMB-30H", "ORD-APR-ERR-30H"}
	for _, ono := range wantIncluded {
		if _, ok := gotOrderNos[ono]; !ok {
			t.Fatalf("expected >24h pending upstream order %s in sweep candidates, got %v", ono, gotOrderNos)
		}
	}
	wantExcluded := []string{"ORD-PLAIN-FAIL-30H", "ORD-UNSTARTED-30H", "ORD-STALE-31D", "ORD-HIST-FLAG", "ORD-HIST-SRC"}
	for _, ono := range wantExcluded {
		if _, ok := gotOrderNos[ono]; ok {
			t.Fatalf("order %s MUST NOT appear in sweep candidates", ono)
		}
	}

	// Upstream finishes activation/approval -> Fulfill sweep candidates!
	deliveredReady.Store(true)
	fulfillSvc := fulfillment.NewService(store)
	fulfillSvc.SupplierOpts = []suppliers.BuildOption{
		suppliers.WithHTTPClient(supSrv.Client()),
		suppliers.WithAllowPrivate(true),
	}
	var (
		mu         sync.Mutex
		sentByConv = make(map[string]string)
		shipByOrd  = make(map[string]int)
	)
	fulfillSvc.SendMessage = func(_ context.Context, _ int64, convID, _, text string) error {
		mu.Lock()
		sentByConv[convID] = text
		mu.Unlock()
		return nil
	}
	fulfillSvc.ConfirmShipment = func(_ context.Context, _ *db.Account, orderNo string) error {
		mu.Lock()
		shipByOrd[orderNo]++
		mu.Unlock()
		return nil
	}

	sched := NewScheduler(&config.Settings{AutomationEnabled: true}, store, fulfillSvc, nil, nil, nil, nil)
	for _, c := range cands {
		if c.orderID == ordAprErrOnly {
			// Skip error-only stub without upstream_order_id from hitting POST /orders; it verified SQL query selection above.
			continue
		}
		if !sched.shouldAttemptSweepOrder(ctx, store.Reader(), accID, c, nowUTC) {
			t.Fatalf("expected shouldAttemptSweepOrder=true for %s", c.orderNo)
		}
		if _, fErr := fulfillSvc.Fulfill(ctx, c.orderID, fulfillment.FulfillOptions{Actor: "scheduler"}); fErr != nil {
			t.Fatalf("expected Fulfill to recover %s, got err: %v", c.orderNo, fErr)
		}
	}

	for _, tc := range []struct {
		orderID int64
		orderNo string
		wantKey string
	}{
		{ordPA, "ORD-PA-30H", "KEY-PA-30H"},
		{ordApr, "ORD-APR-30H", "KEY-APR-30H"},
		{ordAmb, "ORD-AMB-30H", "KEY-AMB-30H"},
	} {
		var st, content string
		if qErr := store.Reader().QueryRowContext(ctx, `SELECT status, delivered_content FROM fulfillments WHERE order_id = ?`, tc.orderID).Scan(&st, &content); qErr != nil {
			t.Fatalf("query fulfillment %s: %v", tc.orderNo, qErr)
		}
		if st != "delivered" || !strings.Contains(content, tc.wantKey) {
			t.Fatalf("expected %s delivered with %s, got status=%q content=%q", tc.orderNo, tc.wantKey, st, content)
		}
		mu.Lock()
		if !strings.Contains(sentByConv["conv-"+tc.orderNo], tc.wantKey) || shipByOrd[tc.orderNo] != 1 {
			t.Fatalf("expected message and ship confirm for %s, got msg=%q ship=%d", tc.orderNo, sentByConv["conv-"+tc.orderNo], shipByOrd[tc.orderNo])
		}
		mu.Unlock()
	}
}

func TestScheduler_SupplierBalanceTick_LowBalanceAlertAndAlertGuardDedup(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "sched_bal.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// Balance monitoring runs independently of automation_enabled!
	_ = store.SetSetting(ctx, "automation_enabled", "false")

	var webhookHits atomic.Int32
	var lastEvent atomic.Value
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		webhookHits.Add(1)
		lastEvent.Store(body["event"])
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer hookSrv.Close()

	_ = store.SetSetting(ctx, "notify_webhook_url", hookSrv.URL)
	_ = store.SetSetting(ctx, "notify_events", "low_stock,fulfillment_failed")

	var balanceCalls atomic.Int32
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/balance" {
			balanceCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 40.0})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer supSrv.Close()

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	twoDaysAgo := db.FormatUTCTime(nowUTC.Add(-48 * time.Hour))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('SchedBalSup', 'generic_http', ?, '', '{"currency":"CNY","fx":1,"auth":{"type":"none"},"balance":{"path":"/balance","balance_path":"balance"}}', 1, ?, ?)
	`, supSrv.URL, nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-bal-tick', 'BalShop', 1, 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-BAL-7D', 'b1', 200, 1, 'shipped', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, twoDaysAgo, twoDaysAgo, twoDaysAgo)
	ordID, _ := res.LastInsertId()
	// 7-day spend = ¥140 -> daily avg = ¥20/day -> balance ¥40 = 2.0 days (< 3.0 days threshold)
	if _, fErr := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, supplier_id, cost_cny, created_at, updated_at)
		VALUES (?, 'ORD-BAL-7D', 'default', 'delivered', 'supplier', ?, 140.0, ?, ?)
	`, ordID, supID, twoDaysAgo, twoDaysAgo); fErr != nil {
		t.Fatalf("insert fulfillment: %v", fErr)
	}

	notifySvc := notify.NewService(store)
	notifySvc.AllowPrivate = true

	sched := NewScheduler(&config.Settings{AutomationEnabled: false}, store, nil, nil, nil, notifySvc, nil)
	sched.supplierOpts = []suppliers.BuildOption{
		suppliers.WithHTTPClient(supSrv.Client()),
		suppliers.WithAllowPrivate(true),
	}

	// Non-reentrancy check: while balanceRunning=true, tick skips cleanly.
	sched.balanceRunning.Store(true)
	sched.supplierBalanceTick(ctx)
	if balanceCalls.Load() != 0 {
		t.Fatalf("expected non-reentrant skip while balanceRunning=true, got %d calls", balanceCalls.Load())
	}
	sched.balanceRunning.Store(false)

	// Tick 1: runway 2.0 days < 3.0 -> triggers 1 supplier_low_balance alert even when automation_enabled=false!
	sched.supplierBalanceTick(ctx)
	if balanceCalls.Load() != 1 || webhookHits.Load() != 1 {
		t.Fatalf("expected 1 balance check and 1 webhook alert, got balCalls=%d hits=%d", balanceCalls.Load(), webhookHits.Load())
	}
	if lastEvent.Load() != "supplier_low_balance" {
		t.Fatalf("expected event supplier_low_balance, got %v", lastEvent.Load())
	}

	var dbBal float64
	var dbStatus string
	if qErr := store.Reader().QueryRowContext(ctx, `SELECT last_balance, last_status FROM suppliers WHERE id = ?`, supID).Scan(&dbBal, &dbStatus); qErr != nil {
		t.Fatalf("query supplier telemetry: %v", qErr)
	}
	if dbBal != 40.0 || dbStatus != "ok" {
		t.Fatalf("unexpected supplier DB telemetry: bal=%v status=%q", dbBal, dbStatus)
	}

	// Tick 2: immediate repeat -> AlertGuard suppresses duplicate webhook alert!
	sched.supplierBalanceTick(ctx)
	if balanceCalls.Load() != 2 || webhookHits.Load() != 1 {
		t.Fatalf("expected AlertGuard deduplication on second tick, got balCalls=%d hits=%d", balanceCalls.Load(), webhookHits.Load())
	}
}
