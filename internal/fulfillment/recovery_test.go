package fulfillment

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestFulfill_DeliveryPendingAutoResume_ZeroDuplicateStockAndSupplier(t *testing.T) {
	ctx := context.Background()

	t.Run("StockMode_WSBlipQuickRetryParkAndAutoResume", func(t *testing.T) {
		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()
		_ = store.SetSetting(ctx, "automation_enabled", "true")

		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-dp-1', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-DP-STOCK', 'StockCard', 'stock', '卡密：{content}', 1, ?, ?)`, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		for _, code := range []string{"CARD-DP-001", "CARD-DP-002", "CARD-DP-003"} {
			_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`, prodID, code, nowStr)
		}

		res, _ = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, 'ORD-DP-STOCK-1', ?, 'buyer-dp', 'conv-dp-1', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, prodID, nowStr, nowStr, nowStr)
		orderID, _ := res.LastInsertId()

		svc := NewService(store)
		svc.deliveryRetryDelay = 10 * time.Millisecond

		var wsOnline atomic.Bool
		var sendCalls, shipCalls atomic.Int32
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
			sendCalls.Add(1)
			if !wsOnline.Load() {
				return fmt.Errorf("WebSocket 未连接")
			}
			return nil
		}
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
			shipCalls.Add(1)
			return nil
		}

		// Attempt 1: WS is offline -> 1 initial attempt + 1 bounded retry = 2 SendMessage calls, then parks in delivery_pending!
		rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
		if err1 == nil {
			t.Fatalf("expected error while WS is offline")
		}
		if rec1 == nil || rec1.Status != "delivery_pending" {
			t.Fatalf("expected status=delivery_pending on transient WS outage, got %+v", rec1)
		}
		if sendCalls.Load() != 2 || shipCalls.Load() != 0 {
			t.Fatalf("expected 2 send attempts (initial + 1 quick retry) and 0 ship calls, got send=%d ship=%d", sendCalls.Load(), shipCalls.Load())
		}
		if !strings.Contains(rec1.DeliveredContent, "CARD-DP-001") {
			t.Fatalf("expected CARD-DP-001 allocated in DeliveredContent, got %q", rec1.DeliveredContent)
		}

		var consumedAfter1, lockedAfter1 int
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumedAfter1)
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE status = 'locked' AND consumed_at IS NULL`).Scan(&lockedAfter1)
		if consumedAfter1 != 0 || lockedAfter1 != 1 {
			t.Fatalf("expected 2-phase Phase 1 lock (0 consumed, 1 locked) while delivery_pending, got consumed=%d locked=%d", consumedAfter1, lockedAfter1)
		}

		// Within <15s grace window without ForceRetry: returns delivery_pending early.
		wsOnline.Store(true)
		freshTs := db.FormatUTCTime(db.NowUTC().Add(-8 * time.Second))
		_, _ = store.DB.ExecContext(ctx, `UPDATE fulfillments SET updated_at = ? WHERE id = ?`, freshTs, rec1.ID)
		recEarly, errEarly := svc.Fulfill(ctx, orderID, FulfillOptions{})
		if errEarly != nil || recEarly == nil || recEarly.Status != "delivery_pending" {
			t.Fatalf("expected early grace return of delivery_pending at 8s, got rec=%+v err=%v", recEarly, errEarly)
		}

		// >=15s (scheduler sweep without ForceRetry): MUST auto-resume delivery WITHOUT consuming extra stock!
		agedTs := db.FormatUTCTime(db.NowUTC().Add(-16 * time.Second))
		_, _ = store.DB.ExecContext(ctx, `UPDATE fulfillments SET updated_at = ? WHERE id = ?`, agedTs, rec1.ID)

		rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{})
		if err2 != nil {
			t.Fatalf("auto-resume from delivery_pending failed: %v", err2)
		}
		if rec2 == nil || rec2.Status != "delivered" || !rec2.MsgSent || !rec2.ShipConfirmed {
			t.Fatalf("unexpected resumed fulfillment: %+v", rec2)
		}
		if sendCalls.Load() != 3 || shipCalls.Load() != 1 {
			t.Fatalf("expected 1 successful send + 1 ship on resume, got total send=%d ship=%d", sendCalls.Load(), shipCalls.Load())
		}

		var consumedAfterResume int
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumedAfterResume)
		if consumedAfterResume != 1 {
			t.Fatalf("DOUBLE STOCK CONSUMPTION: expected exact 1 consumed item after resume, got %d", consumedAfterResume)
		}
	})

	t.Run("SupplierMode_MsgSentTrueConfirmTimedOut_AutoResumesOnlyShipmentZeroSupplierCalls", func(t *testing.T) {
		var productCalls, orderCalls atomic.Int32
		supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/products/SKU-UP-1":
				productCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "SKU-UP-1", "name": "ProAccount", "price": 5.0, "stock": 10, "inStock": true})
			case "/orders":
				orderCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-ORD-701", "key": "SUPPLIER-SECRET-701", "cost": 5.0})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer supSrv.Close()

		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		nowStr := db.FormatUTCTime(db.NowUTC())

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-dp-2', 'Shop2', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()

		supCfg := `{
			"currency": "CNY",
			"fx": 1,
			"auth": {"type": "none"},
			"product": {"path": "/products/{upstream_sku}"},
			"order": {
				"method": "POST",
				"path": "/orders",
				"body": {"sku": "{upstream_sku}", "qty": "{quantity}"},
				"order_id_path": "orderId",
				"content_path": "key",
				"cost_path": "cost"
			}
		}`
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('MockSup', 'generic_http', ?, '', ?, 1, ?, ?)`,
			supSrv.URL, supCfg, nowStr, nowStr)
		supID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-SUP-DP', 'SupProd', 'supplier', '账号凭证：{content}', ?, 'SKU-UP-1', 1, ?, ?)`,
			supID, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, 'ORD-DP-SUP-1', ?, 'buyer-sup', 'conv-sup-1', 29.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, prodID, nowStr, nowStr, nowStr)
		orderID, _ := res.LastInsertId()

		svc := NewService(store)
		svc.deliveryRetryDelay = 10 * time.Millisecond
		svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithAllowPrivate(true)}

		var sendCalls, shipCalls atomic.Int32
		var mtopHealthy atomic.Bool
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
			sendCalls.Add(1)
			return nil
		}
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
			shipCalls.Add(1)
			if !mtopHealthy.Load() {
				return fmt.Errorf("dial tcp: i/o timeout")
			}
			return nil
		}

		// Attempt 1: Supplier purchased (1 call), IM sent (1 call), ConfirmShipment times out twice (initial + 1 retry) -> delivery_pending!
		rec1, err1 := svc.Fulfill(ctx, orderID, FulfillOptions{})
		if err1 == nil {
			t.Fatalf("expected ConfirmShipment timeout error")
		}
		if rec1 == nil || rec1.Status != "delivery_pending" || !rec1.MsgSent || rec1.ShipConfirmed {
			t.Fatalf("unexpected rec1 state: %+v", rec1)
		}
		if orderCalls.Load() != 1 || sendCalls.Load() != 1 || shipCalls.Load() != 2 {
			t.Fatalf("unexpected call counts after attempt 1: order=%d send=%d ship=%d", orderCalls.Load(), sendCalls.Load(), shipCalls.Load())
		}

		// Age record by 20s and let MTOP recover -> auto-resume with ForceRetry=false!
		mtopHealthy.Store(true)
		agedTs := db.FormatUTCTime(db.NowUTC().Add(-20 * time.Second))
		_, _ = store.DB.ExecContext(ctx, `UPDATE fulfillments SET updated_at = ? WHERE id = ?`, agedTs, rec1.ID)

		rec2, err2 := svc.Fulfill(ctx, orderID, FulfillOptions{})
		if err2 != nil {
			t.Fatalf("expected auto-resume to succeed, got: %v", err2)
		}
		if rec2 == nil || rec2.Status != "delivered" || !rec2.MsgSent || !rec2.ShipConfirmed {
			t.Fatalf("unexpected rec2 state: %+v", rec2)
		}
		// ZERO duplicate supplier calls and ZERO duplicate IM sends!
		if orderCalls.Load() != 1 || productCalls.Load() != 1 {
			t.Fatalf("DUPLICATE SUPPLIER CALL DETECTED: orderCalls=%d productCalls=%d", orderCalls.Load(), productCalls.Load())
		}
		if sendCalls.Load() != 1 {
			t.Fatalf("DUPLICATE IM MESSAGE DETECTED: sendCalls=%d want 1", sendCalls.Load())
		}
		if shipCalls.Load() != 3 {
			t.Fatalf("expected shipCalls=3, got %d", shipCalls.Load())
		}
	})
}

func TestFulfill_StaleProcessingCrashRecovery_ZeroDoubleSpend(t *testing.T) {
	ctx := context.Background()

	t.Run("CrashedAfterStockClaimBeforeDeliveredContent", func(t *testing.T) {
		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()
		_ = store.SetSetting(ctx, "automation_enabled", "true")

		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		staleStr := db.FormatUTCTime(nowUTC.Add(-190 * time.Second))

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-crash-1', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-CRASH-S', 'CrashStock', 'stock', '{{codes}}', 1, ?, ?)`, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, 'ORD-CRASH-STOCK-2', ?, 'buyer-c1', 'conv-c1', 39.8, 2, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, prodID, nowStr, nowStr, nowStr)
		orderID, _ := res.LastInsertId()

		// 2 items already claimed for orderID before process crashed; 3 items remain unconsumed.
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, order_id, order_no, consumed_at, created_at) VALUES (?, 'CLAIMED-1', 'h1', ?, 'ORD-CRASH-STOCK-2', ?, ?)`, prodID, orderID, staleStr, staleStr)
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, order_id, order_no, consumed_at, created_at) VALUES (?, 'CLAIMED-2', 'h2', ?, 'ORD-CRASH-STOCK-2', ?, ?)`, prodID, orderID, staleStr, staleStr)
		for i := 3; i <= 5; i++ {
			_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`, prodID, fmt.Sprintf("SPARE-%d", i), nowStr)
		}

		// Stale processing row (>180s) with empty delivered_content
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, status, mode, delivered_content, ship_confirmed, msg_sent, created_at, updated_at)
			VALUES (?, 'processing', 'stock', '', 0, 0, ?, ?)
		`, orderID, staleStr, staleStr)

		svc1 := NewService(store)
		svc2 := NewService(store)
		var sendCalls, shipCalls atomic.Int32
		sendFn := func(_ context.Context, _ int64, _, _, _ string) error {
			sendCalls.Add(1)
			return nil
		}
		shipFn := func(_ context.Context, _ *db.Account, _ string) error {
			shipCalls.Add(1)
			return nil
		}
		svc1.SendMessage, svc1.ConfirmShipment = sendFn, shipFn
		svc2.SendMessage, svc2.ConfirmShipment = sendFn, shipFn

		// Concurrently trigger recovery across TWO Service instances without ForceRetry!
		var wg sync.WaitGroup
		wg.Add(8)
		for i := 0; i < 8; i++ {
			s := svc1
			if i%2 == 1 {
				s = svc2
			}
			go func() {
				defer wg.Done()
				rec, fErr := s.Fulfill(ctx, orderID, FulfillOptions{})
				if fErr != nil || rec == nil || rec.Status != "delivered" {
					t.Errorf("concurrent crash recovery failed: rec=%+v err=%v", rec, fErr)
				}
			}()
		}
		wg.Wait()

		if sendCalls.Load() != 1 || shipCalls.Load() != 1 {
			t.Fatalf("expected 1 send and 1 ship across concurrent stale-processing recovery, got send=%d ship=%d", sendCalls.Load(), shipCalls.Load())
		}
		var unconsumed int
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NULL`).Scan(&unconsumed)
		if unconsumed != 3 {
			t.Fatalf("expected all 3 spare stock items untouched, got %d unconsumed", unconsumed)
		}
		recFinal, _, _ := svc1.loadFulfillmentFromWriter(ctx, orderID)
		if !strings.Contains(recFinal.DeliveredContent, "CLAIMED-1") || !strings.Contains(recFinal.DeliveredContent, "CLAIMED-2") {
			t.Fatalf("expected recovered content to contain CLAIMED-1 and CLAIMED-2, got %q", recFinal.DeliveredContent)
		}
	})

	t.Run("CrashedAfterSubDeliveriesJSONBeforeDeliveredContent", func(t *testing.T) {
		var supplierHits atomic.Int32
		supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			supplierHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer supSrv.Close()

		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()
		_ = store.SetSetting(ctx, "automation_enabled", "true")

		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		staleStr := db.FormatUTCTime(nowUTC.Add(-200 * time.Second))

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-crash-2', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('Sup', 'generic_http', ?, '', '{}', 1, ?, ?)`, supSrv.URL, nowStr, nowStr)
		supID, _ := res.LastInsertId()
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-CRASH-SUP', 'CrashSup', 'supplier', '{{codes}}', ?, 'S1', 1, ?, ?)`, supID, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		res, _ = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, 'ORD-CRASH-SUP-2', ?, 'buyer-c2', 'conv-c2', 50, 2, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, prodID, nowStr, nowStr, nowStr)
		orderID, _ := res.LastInsertId()

		subJSON := `{"total_qty":2,"items":[{"index":1,"status":"delivered","content":"SUB-KEY-1","upstream_order_id":"UP-1","cost_cny":6.75},{"index":2,"status":"delivered","content":"SUB-KEY-2","upstream_order_id":"UP-2","cost_cny":6.75}]}`
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, status, mode, delivered_content, sub_deliveries_json, ship_confirmed, msg_sent, created_at, updated_at)
			VALUES (?, 'processing', 'supplier', '', ?, 0, 0, ?, ?)
		`, orderID, subJSON, staleStr, staleStr)

		svc := NewService(store)
		svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithAllowPrivate(true)}
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

		rec, fErr := svc.Fulfill(ctx, orderID, FulfillOptions{})
		if fErr != nil || rec == nil || rec.Status != "delivered" {
			t.Fatalf("expected crash recovery from sub_deliveries_json to succeed, got rec=%+v err=%v", rec, fErr)
		}
		if supplierHits.Load() != 0 {
			t.Fatalf("expected 0 supplier HTTP hits when sub_deliveries_json was already complete, got %d", supplierHits.Load())
		}
		if !strings.Contains(rec.DeliveredContent, "SUB-KEY-1") || !strings.Contains(rec.DeliveredContent, "SUB-KEY-2") {
			t.Fatalf("unexpected recovered delivered content: %q", rec.DeliveredContent)
		}
		if rec.CostCNY == nil || *rec.CostCNY != 13.5 {
			t.Fatalf("expected recovered cost_cny=13.5, got %v", rec.CostCNY)
		}
	})
}

func TestFulfill_AlreadyShippedIdempotencyAndNegativeGuard(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-idem', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-IDEM', 'IdemText', 'text', '发货内容-OK', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	alreadyShippedErrors := []string{
		"确认发货失败：ALREADY_CONSIGN::订单已发货",
		"确认发货失败：状态不支持发货(already consigned)",
		"TRADE_STATUS_NOT_MATCH: 卖家已发货，等待买家确认收货",
	}
	for idx, errText := range alreadyShippedErrors {
		r, _ := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'b', ?, 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, fmt.Sprintf("ORD-IDEM-%d", idx), prodID, fmt.Sprintf("conv-idem-%d", idx), nowStr, nowStr, nowStr)
		oid, _ := r.LastInsertId()

		svc := NewService(store)
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
		msg := errText
		svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
			return fmt.Errorf("%s", msg)
		}

		rec, fErr := svc.Fulfill(ctx, oid, FulfillOptions{})
		if fErr != nil || rec == nil || rec.Status != "delivered" || !rec.MsgSent || !rec.ShipConfirmed {
			t.Fatalf("case %d (%q): expected idempotent ShipConfirmed=true & delivered, got rec=%+v err=%v", idx, errText, rec, fErr)
		}
	}

	// Negative guard: refund/closed error mentioning 状态不支持发货 MUST NOT be treated as shipped!
	r, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-REFUND-ERR', ?, 'b', 'conv-ref', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	refundOID, _ := r.LastInsertId()

	svcNeg := NewService(store)
	svcNeg.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svcNeg.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		return fmt.Errorf("状态不支持发货：买家已申请退款")
	}
	recNeg, errNeg := svcNeg.Fulfill(ctx, refundOID, FulfillOptions{})
	if errNeg == nil || recNeg == nil || recNeg.Status != "failed" || recNeg.ShipConfirmed {
		t.Fatalf("expected refund ConfirmShipment error to fail rather than mark shipped, got rec=%+v err=%v", recNeg, errNeg)
	}
}

func TestFulfill_DryRunZeroMutationAndDeliveredRingEviction(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-dry', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-DRY', 'DryStock', 'stock', '预览：{content}', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, 'REAL-CARD-1', ?)`, prodID, nowStr)

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-DRY-1', ?, 'b', 'c', 15, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	oid, _ := res.LastInsertId()

	svc := NewService(store)
	var called atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { called.Add(1); return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { called.Add(1); return nil }

	dryRec, err := svc.Fulfill(ctx, oid, FulfillOptions{DryRun: true})
	if err != nil || dryRec == nil || dryRec.Status != "dry_run" {
		t.Fatalf("DryRun failed: rec=%+v err=%v", dryRec, err)
	}
	if called.Load() != 0 {
		t.Fatalf("DryRun invoked platform delivery callbacks!")
	}
	var consumed, fulfillRows int
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumed)
	_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM fulfillments`).Scan(&fulfillRows)
	if consumed != 0 || fulfillRows != 0 {
		t.Fatalf("DryRun mutated DB: consumed=%d fulfillRows=%d", consumed, fulfillRows)
	}

	// Verify O(1) FIFO ring eviction retains maxDeliveredCache-1 warm items instead of full clear() wipe!
	totalInserts := maxDeliveredCache + 500
	for i := 1; i <= totalInserts; i++ {
		svc.putCachedDelivered(&db.Fulfillment{
			ID:      int64(i),
			OrderID: int64(i),
			Status:  "delivered",
		})
	}
	svc.deliveredMu.RLock()
	cacheLen := len(svc.deliveredCache)
	svc.deliveredMu.RUnlock()
	if cacheLen != maxDeliveredCache {
		t.Fatalf("expected ring eviction to keep cache warm at %d entries, got %d", maxDeliveredCache, cacheLen)
	}
	if _, evictedOldest := svc.getCachedDelivered(1); evictedOldest {
		t.Fatalf("expected oldest entry #1 to be evicted by FIFO ring")
	}
	if _, keptNewest := svc.getCachedDelivered(int64(totalInserts)); !keptNewest {
		t.Fatalf("expected newest entry #%d to be present in cache", totalInserts)
	}
	if _, keptRecent := svc.getCachedDelivered(501); !keptRecent {
		t.Fatalf("expected entry #501 to remain warm in FIFO ring cache")
	}
}
