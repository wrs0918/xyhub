package fulfillment

import (
	"context"
	"encoding/json"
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
	"github.com/wrs0918/xyhub/internal/types"
)

func TestClassifyFulfillmentError_AmbiguousMapping(t *testing.T) {
	fe502 := ClassifyFulfillmentError("supplier", &types.SupplierError{
		Code:       "purchase_failed",
		StatusCode: 502,
		Ambiguous:  true,
		Message:    "上游下单结果未知（HTTP 502）",
	})
	if fe502.Category != SUPPLIER_TIMEOUT || fe502.Code != "SUPPLIER_AMBIGUOUS" || !fe502.Retryable {
		t.Fatalf("unexpected 502 ambiguous mapping: %+v", fe502)
	}

	feNet := ClassifyFulfillmentError("supplier", &types.SupplierError{
		Code:      "network",
		Ambiguous: true,
		Message:   "货源请求失败: EOF",
	})
	if feNet.Category != SUPPLIER_TIMEOUT || feNet.Code != "NETWORK" || !feNet.Retryable {
		t.Fatalf("unexpected network ambiguous mapping: %+v", feNet)
	}

	feRec := ClassifyFulfillmentError("supplier", &types.SupplierError{
		Code:      "upstream_reconcile_failed",
		Ambiguous: true,
		Message:   "对账失败",
	})
	if feRec.Category != SUPPLIER_TIMEOUT || feRec.Code != "UPSTREAM_RECONCILE_FAILED" || !feRec.Retryable {
		t.Fatalf("unexpected reconcile ambiguous mapping: %+v", feRec)
	}

	fe400 := ClassifyFulfillmentError("supplier", &types.SupplierError{
		Code:       "purchase_failed",
		StatusCode: 400,
		Ambiguous:  false,
		Message:    "上游拒绝下单（HTTP 400）bad param",
	})
	if fe400.Retryable {
		t.Fatalf("non-ambiguous 4xx purchase_failed MUST remain non-retryable, got %+v", fe400)
	}

	feBal := ClassifyFulfillmentError("supplier", &types.SupplierError{
		Code:    "insufficient_balance",
		Message: "上游余额不足",
	})
	if feBal.Category != SUPPLIER_COST_INVERTED || feBal.Code != "INSUFFICIENT_BALANCE" || feBal.Retryable {
		t.Fatalf("unexpected insufficient_balance mapping: %+v", feBal)
	}
}

func TestAmbiguous5xx_SafeRetryReconcilesWithoutDoubleChargeEvenWhenBalanceZero(t *testing.T) {
	ctx := context.Background()
	var (
		mu             sync.Mutex
		purchaseCalls  int
		balanceAmount  = 15.0
		upstreamStock  = 1
		upstreamOrders []map[string]any
	)

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": balanceAmount})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/products/UP-LAST":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "UP-LAST", "name": "LastOne", "price": 10.0,
				"stock": upstreamStock, "inStock": upstreamStock > 0,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			purchaseCalls++
			idem := r.Header.Get("Idempotency-Key")
			// Upstream actually succeeded, charged balance to 0 & took the last stock,
			// but proxy timed out / returned 500!
			balanceAmount = 0.0
			upstreamStock = 0
			upstreamOrders = append(upstreamOrders, map[string]any{
				"orderId":        "UP-500-RECOVER",
				"idempotencyKey": idem,
				"status":         "completed",
				"cost":           10.0,
			})
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "proxy 500"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": upstreamOrders})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/orders/UP-500-RECOVER":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orderId": "UP-500-RECOVER",
				"status":  "delivered",
				"key":     "RECOVERED-FROM-500",
				"cost":    10.0,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "ambiguous.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-amb', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	supCfg := `{
		"currency": "CNY", "fx": 1, "auth": {"type": "none"},
		"balance": {"path": "/v1/balance", "balance_path": "balance"},
		"product": {"path": "/v1/products/{upstream_sku}"},
		"order": {"method": "POST", "path": "/v1/orders", "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"},
		"order_status": {"method": "GET", "path": "/v1/orders/{upstream_order_id}", "order_id_path": "orderId", "success_path": "status", "success_values": ["delivered", "completed"], "content_path": "key", "cost_path": "cost"},
		"order_history": {"path": "/v1/orders", "items_path": "orders"}
	}`
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('AmbSup', 'generic_http', ?, '', ?, 1, ?, ?)`, supSrv.URL, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-AMB', 'AmbProd', 'supplier', '卡密：{{content}}', ?, 'UP-LAST', 1, ?, ?)`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, '5127635378241099001', ?, 'b1', 'conv-amb', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(supSrv.Client()), suppliers.WithAllowPrivate(true)}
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

	// Attempt 1: 500 ambiguous -> failed but retryable=true and upstream_status='ambiguous' persisted!
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.Status != "failed" {
		t.Fatalf("expected attempt 1 failure, got rec=%+v err=%v", rec1, err1)
	}
	if !rec1.Retryable || rec1.ErrorCategory != SUPPLIER_TIMEOUT || rec1.ErrorCode != "SUPPLIER_AMBIGUOUS" || rec1.UpstreamStatus != "ambiguous" {
		t.Fatalf("unexpected ambiguous failure classification: %+v", rec1)
	}

	reloaded1, _, _ := svc.loadFulfillmentFromWriter(ctx, orderID)
	if reloaded1 == nil || reloaded1.UpstreamStatus != "ambiguous" || !reloaded1.Retryable {
		t.Fatalf("ambiguous state not persisted in DB: %+v", reloaded1)
	}
	var slotState string
	_ = store.Reader().QueryRowContext(ctx, `SELECT state FROM fulfillment_slots WHERE order_no = '5127635378241099001' AND slot_index = 1`).Scan(&slotState)
	if slotState != "ambiguous" {
		t.Fatalf("expected slot_index=1 state='ambiguous', got %q", slotState)
	}

	// Attempt 2: Even though balance=0 and stock=0, reconciliation runs BEFORE Preflight(..., checkBalance=true)!
	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("expected ambiguous retry to reconcile and deliver, got rec=%+v err=%v", rec2, err2)
	}
	if !strings.Contains(rec2.DeliveredContent, "RECOVERED-FROM-500") || len(sentMsgs) != 1 || shipCalls.Load() != 1 {
		t.Fatalf("unexpected delivery state: content=%q msgs=%d ship=%d", rec2.DeliveredContent, len(sentMsgs), shipCalls.Load())
	}
	mu.Lock()
	if purchaseCalls != 1 {
		t.Fatalf("DOUBLE CHARGE: expected exactly 1 POST /orders call, got %d", purchaseCalls)
	}
	mu.Unlock()
}

func TestPreOrderBalanceBlock_BlocksBeforePurchaseAndFiresInstantAlert(t *testing.T) {
	ctx := context.Background()
	var purchaseCalls atomic.Int32

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 0.5}) // < $2.00
		case r.Method == http.MethodGet && r.URL.Path == "/v1/products/UP-BAL":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "UP-BAL", "name": "Expensive", "price": 2.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			purchaseCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "bal_block.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-bal', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	supCfg := `{
		"currency": "USD", "fx": 7.0, "auth": {"type": "none"},
		"balance": {"path": "/v1/balance", "balance_path": "balance"},
		"product": {"path": "/v1/products/{upstream_sku}"},
		"order": {"method": "POST", "path": "/v1/orders", "content_path": "key"}
	}`
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('LowBalSup', 'generic_http', ?, '', ?, 1, ?, ?)`, supSrv.URL, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-BAL', 'BalProd', 'supplier', '{{content}}', ?, 'UP-BAL', 1, ?, ?)`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-BAL-BLOCK', ?, 'b1', 'conv-bal', 30.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(supSrv.Client()), suppliers.WithAllowPrivate(true)}
	var notifyMu sync.Mutex
	var events []string
	svc.Notify = func(_ context.Context, event, _, _ string) error {
		notifyMu.Lock()
		events = append(events, event)
		notifyMu.Unlock()
		return nil
	}

	rec, fErr := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if fErr == nil || rec == nil || rec.Status != "failed" {
		t.Fatalf("expected pre-order balance block failure, got rec=%+v err=%v", rec, fErr)
	}
	if purchaseCalls.Load() != 0 {
		t.Fatalf("must NOT call POST /orders when balance insufficient, got %d calls", purchaseCalls.Load())
	}
	if rec.ErrorCategory != SUPPLIER_COST_INVERTED || rec.ErrorCode != "INSUFFICIENT_BALANCE" || rec.Retryable {
		t.Fatalf("unexpected error classification: %+v", rec)
	}
	svc.StopWorkers()

	notifyMu.Lock()
	hasFulfillFailed, hasLowBalance := false, false
	for _, ev := range events {
		if ev == "fulfillment_failed" {
			hasFulfillFailed = true
		}
		if ev == "supplier_low_balance" {
			hasLowBalance = true
		}
	}
	notifyMu.Unlock()
	if !hasFulfillFailed || !hasLowBalance {
		t.Fatalf("expected both fulfillment_failed and supplier_low_balance alerts, got %v", events)
	}
}

func TestMultiQtyPartialFailure_SendsPartialItemsAlertsManualReissueAndResumesIdempotently(t *testing.T) {
	ctx := context.Background()
	var (
		mu            sync.Mutex
		stockLeft     = 2
		purchaseCalls int
		idemCounts    = make(map[string]int)
	)

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": 100.0})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/products/UP-MQ":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "UP-MQ", "name": "MQCard", "price": 5.0,
				"stock": 10, "inStock": true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			purchaseCalls++
			idem := r.Header.Get("Idempotency-Key")
			idemCounts[idem]++
			if stockLeft <= 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "out of stock"})
				return
			}
			stockLeft--
			seq := purchaseCalls
			// Use order-independent slot card naming based on idem suffix
			slotLabel := idem[len(idem)-1:]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orderId": fmt.Sprintf("UP-MQ-%d", seq),
				"status":  "completed",
				"key":     fmt.Sprintf("CARD-SLOT-%s", slotLabel),
				"cost":    5.0,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "partial_mq.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-pmq', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	supCfg := `{
		"currency": "CNY", "fx": 1, "auth": {"type": "none"},
		"balance": {"path": "/v1/balance", "balance_path": "balance"},
		"product": {"path": "/v1/products/{upstream_sku}"},
		"order": {"method": "POST", "path": "/v1/orders", "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"}
	}`
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('PMQSup', 'generic_http', ?, '', ?, 1, ?, ?)`, supSrv.URL, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-PMQ', 'PMQProd', 'supplier', '激活码：\n{{codes}}', ?, 'UP-MQ', 1, ?, ?)`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-PMQ-3', ?, 'b1', 'conv-pmq', 60.0, 3, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(supSrv.Client()), suppliers.WithAllowPrivate(true)}
	var sentMsgs []string
	var shipCalls atomic.Int32
	var notifyMu sync.Mutex
	var notifyMsgs []string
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
		notifyMsgs = append(notifyMsgs, event+"|"+title+"|"+md)
		notifyMu.Unlock()
		return nil
	}

	// Attempt 1: slots 1 & 2 succeed, slot 3 fails with 409 out_of_stock (non-retryable) -> partial delivery!
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.Status != "failed" {
		t.Fatalf("expected attempt 1 partial failure, got rec=%+v err=%v", rec1, err1)
	}
	if rec1.UpstreamStatus != "partial" || rec1.ErrorCode != "PARTIAL_DELIVERY_FAILED" || rec1.Retryable {
		t.Fatalf("unexpected partial status/error fields: %+v", rec1)
	}
	if !rec1.MsgSent || rec1.ShipConfirmed {
		t.Fatalf("expected MsgSent=true and ShipConfirmed=false on partial delivery, got msgSent=%v ship=%v", rec1.MsgSent, rec1.ShipConfirmed)
	}
	if shipCalls.Load() != 0 {
		t.Fatalf("must NOT confirm shipment until all qty delivered, got %d ship calls", shipCalls.Load())
	}
	if len(sentMsgs) != 1 || !strings.Contains(sentMsgs[0], "CARD-SLOT-1") || !strings.Contains(sentMsgs[0], "CARD-SLOT-2") || !strings.Contains(sentMsgs[0], "已先为您发出 2 件") {
		t.Fatalf("unexpected partial IM message: %v", sentMsgs)
	}
	var partialMsgID int64
	_ = store.Reader().QueryRowContext(ctx, `SELECT id FROM messages WHERE external_id = ?`, fmt.Sprintf("fulfill-%d-partial-2", orderID)).Scan(&partialMsgID)
	if partialMsgID == 0 {
		t.Fatalf("expected partial message external_id fulfill-%d-partial-2 persisted", orderID)
	}

	// Verify DB reload preserves upstream_status='partial' & partial delivered_content
	reloaded1, _, _ := svc.loadFulfillmentFromWriter(ctx, orderID)
	if reloaded1 == nil || reloaded1.UpstreamStatus != "partial" || !strings.Contains(reloaded1.DeliveredContent, "CARD-SLOT-1") || !strings.Contains(reloaded1.DeliveredContent, "CARD-SLOT-2") {
		t.Fatalf("DB reload lost partial state/content: %+v", reloaded1)
	}

	svc.StopWorkers()
	notifyMu.Lock()
	foundManualAlert := false
	for _, m := range notifyMsgs {
		if strings.Contains(m, "人工补发") {
			foundManualAlert = true
		}
	}
	notifyMu.Unlock()
	if !foundManualAlert {
		t.Fatalf("expected manual reissue alert, got %v", notifyMsgs)
	}

	// Attempt 2: Upstream restocked; ForceRetry MUST skip slots 1 & 2, buy ONLY slot 3,
	// send ONLY CARD-SLOT-3 to buyer, confirm shipment, and finalize all 3 items!
	mu.Lock()
	stockLeft = 5
	mu.Unlock()

	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("attempt 2 partial resume failed: rec=%+v err=%v", rec2, err2)
	}
	if rec2.UpstreamStatus != "delivered" || !rec2.MsgSent || !rec2.ShipConfirmed {
		t.Fatalf("unexpected rec2 finalized state: %+v", rec2)
	}
	if len(sentMsgs) != 2 {
		t.Fatalf("expected 2nd IM send for remaining slot 3, got %d messages: %v", len(sentMsgs), sentMsgs)
	}
	if !strings.Contains(sentMsgs[1], "CARD-SLOT-3") || strings.Contains(sentMsgs[1], "CARD-SLOT-1") || strings.Contains(sentMsgs[1], "CARD-SLOT-2") {
		t.Fatalf("2nd IM message must send ONLY newly-acquired slot 3, got %q", sentMsgs[1])
	}
	if shipCalls.Load() != 1 {
		t.Fatalf("expected 1 ConfirmShipment after all slots delivered, got %d", shipCalls.Load())
	}
	if !strings.Contains(rec2.DeliveredContent, "CARD-SLOT-1") || !strings.Contains(rec2.DeliveredContent, "CARD-SLOT-2") || !strings.Contains(rec2.DeliveredContent, "CARD-SLOT-3") {
		t.Fatalf("final DeliveredContent must contain all 3 items, got %q", rec2.DeliveredContent)
	}

	mu.Lock()
	if idemCounts["xy-ORD-PMQ-3-SKU-PMQ-1"] != 1 || idemCounts["xy-ORD-PMQ-3-SKU-PMQ-2"] != 1 {
		t.Fatalf("DOUBLE BUY on already-delivered slots 1..2: %v", idemCounts)
	}
	mu.Unlock()

	// Attempt 3: Terminal idempotency -> 0 extra upstream or IM calls
	if _, err3 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true}); err3 != nil {
		t.Fatalf("post-delivery retry error: %v", err3)
	}
	if len(sentMsgs) != 2 || shipCalls.Load() != 1 {
		t.Fatalf("post-delivery retry sent duplicate IM or shipment!")
	}
}

func TestMultiQtyAmbiguousSlot_ReconcilesBeforePreflightAndCheckBalance(t *testing.T) {
	ctx := context.Background()
	var (
		mu             sync.Mutex
		purchaseCalls  int
		balanceAmount  = 20.0
		upstreamOrders []map[string]any
	)

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/balance":
			_ = json.NewEncoder(w).Encode(map[string]any{"balance": balanceAmount})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/products/UP-MQA":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "UP-MQA", "name": "MQA", "price": 10.0, "stock": 10, "inStock": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/orders":
			purchaseCalls++
			idem := r.Header.Get("Idempotency-Key")
			if strings.HasSuffix(idem, "-1") {
				balanceAmount = 10.0
				upstreamOrders = append(upstreamOrders, map[string]any{
					"orderId":        "UP-MQA-1",
					"idempotencyKey": idem,
					"status":         "completed",
					"content":        "MQA-CARD-1",
					"cost":           10.0,
				})
				_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-MQA-1", "status": "completed", "key": "MQA-CARD-1", "cost": 10.0})
				return
			}
			// Slot 2 actually succeeds upstream and drains balance to 0, but returns HTTP 502!
			balanceAmount = 0.0
			upstreamOrders = append(upstreamOrders, map[string]any{
				"orderId":        "UP-MQA-2",
				"idempotencyKey": idem,
				"status":         "completed",
				"content":        "MQA-CARD-2",
				"cost":           10.0,
			})
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "502 bad gateway"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": upstreamOrders})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "mqa.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-mqa', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	supCfg := `{
		"currency": "CNY", "fx": 1, "auth": {"type": "none"},
		"balance": {"path": "/v1/balance", "balance_path": "balance"},
		"product": {"path": "/v1/products/{upstream_sku}"},
		"order": {"method": "POST", "path": "/v1/orders", "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"},
		"order_history": {"path": "/v1/orders", "items_path": "orders"}
	}`
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('MQASup', 'generic_http', ?, '', ?, 1, ?, ?)`, supSrv.URL, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-MQA', 'MQAProd', 'supplier', '{{codes}}', ?, 'UP-MQA', 1, ?, ?)`, supID, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-MQA-2', ?, 'b1', 'conv-mqa', 60.0, 2, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(supSrv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// Attempt 1: slot 1 delivered, slot 2 ambiguous 502 (retryable -> no partial IM send yet)
	rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err1 == nil || rec1 == nil || rec1.Status != "failed" || !rec1.Retryable || rec1.MsgSent {
		t.Fatalf("expected retryable ambiguous failure on slot 2 without partial send, got rec=%+v err=%v", rec1, err1)
	}

	// Attempt 2: even with balance=0, slot 2 reconciles BEFORE Preflight(..., checkBalance=true)!
	rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err2 != nil || rec2 == nil || rec2.Status != "delivered" {
		t.Fatalf("expected ambiguous slot 2 recovery to succeed, got rec=%+v err=%v", rec2, err2)
	}
	if !strings.Contains(rec2.DeliveredContent, "MQA-CARD-1") || !strings.Contains(rec2.DeliveredContent, "MQA-CARD-2") {
		t.Fatalf("expected both cards delivered, got %q", rec2.DeliveredContent)
	}
	mu.Lock()
	if purchaseCalls != 2 {
		t.Fatalf("expected exactly 2 total POST /orders calls (zero duplicate), got %d", purchaseCalls)
	}
	mu.Unlock()
}
