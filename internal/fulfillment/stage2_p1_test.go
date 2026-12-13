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
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

func TestStage2_All11ErrorCategoriesAndRuleUnboundDBPersistence(t *testing.T) {
	// 1. Verify all 11 canonical ErrorCategory classifications, Unwrap, and retryable flags.
	cases := []struct {
		name      string
		stage     string
		err       error
		wantCat   string
		wantRetry bool
	}{
		{"auth_expired", "im", errors.New("FAIL_SYS_SESSION_EXPIRED::Session过期"), AUTH_EXPIRED, false},
		{"risk_rgv587", "consign", errors.New("RGV587_ERROR::触发滑块验证"), RISK_RGV587, false},
		{"rule_unbound", "match", errors.New("订单未绑定有效的自动发货商品规则"), RULE_UNBOUND, false},
		{"stock_insufficient", "stock", errors.New("库存不足：需 2 件，当前可用 0 件"), STOCK_INSUFFICIENT, false},
		{"supplier_timeout", "supplier", &types.SupplierError{Code: "pending_delivery", Message: "上游处理中"}, SUPPLIER_TIMEOUT, true},
		{"supplier_cost_inverted", "supplier", &types.SupplierError{Code: "price_inversion", Message: "成本倒挂熔断"}, SUPPLIER_COST_INVERTED, false},
		{"im_disconnected", "im", errors.New("WebSocket 未连接"), IM_DISCONNECTED, true},
		{"im_send_rejected", "im", errors.New("会话包含违禁词被拒绝"), IM_SEND_REJECTED, false},
		{"consign_status_mismatch", "consign", errors.New("TRADE_CLOSED: 交易已关闭"), CONSIGN_STATUS_MISMATCH, false},
		{"db_contention", "idempotency", errors.New("SQLITE_BUSY: database is locked"), DB_CONTENTION, true},
		{"internal_err", "internal", errors.New("unexpected template failure"), INTERNAL_ERR, false},
	}

	seen := make(map[string]bool)
	for _, tc := range cases {
		fe := ClassifyFulfillmentError(tc.stage, tc.err)
		if fe == nil {
			t.Fatalf("%s: ClassifyFulfillmentError returned nil", tc.name)
		}
		if fe.Category != tc.wantCat || fe.Retryable != tc.wantRetry {
			t.Fatalf("%s: got (cat=%s, retryable=%v), want (cat=%s, retryable=%v)",
				tc.name, fe.Category, fe.Retryable, tc.wantCat, tc.wantRetry)
		}
		if !errors.Is(fe, tc.err) {
			t.Fatalf("%s: Unwrap() did not preserve underlying error chain", tc.name)
		}
		seen[fe.Category] = true
	}
	if len(seen) != 11 {
		t.Fatalf("expected all 11 ErrorCategories covered, got %d", len(seen))
	}

	// 2. Verify RULE_UNBOUND DB persistence across all 4 paid non-history pre-validation cases:
	//    (a) product_id == nil, (b) unmatched sku_spec, (c) inactive rule, (d) account auto_delivery == false,
	//    and verify error fields clear cleanly once fixed & delivered!
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "stage2_err.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	if err := store.SetSetting(ctx, "automation_enabled", "true"); err != nil {
		t.Fatalf("set automation_enabled: %v", err)
	}
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-on', 'OnShop', 1, 1, ?, ?)`, nowStr, nowStr)
	accOn, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-off', 'OffShop', 1, 0, ?, ?)`, nowStr, nowStr)
	accOff, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-INACTIVE', 'InactiveRule', 'text', 'OK-DELIVERED', 0, ?, ?)`, nowStr, nowStr)
	inactivePID, _ := res.LastInsertId()

	// (a) product_id == nil
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-S2-NULLPID', NULL, 'item-null', 'b1', 'c1', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accOn, nowStr, nowStr, nowStr)
	ordNullPID, _ := res.LastInsertId()

	// (b) unmatched sku_spec
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, sku_spec, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-S2-UNMATCHED-SPEC', NULL, 'item-spec', '尊享钻石版', 'b2', 'c2', 99, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accOn, nowStr, nowStr, nowStr)
	ordSpec, _ := res.LastInsertId()

	// (c) inactive rule
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-S2-INACTIVE', ?, 'item-inact', 'b3', 'c3', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accOn, inactivePID, nowStr, nowStr, nowStr)
	ordInactive, _ := res.LastInsertId()

	// (d) account auto_delivery == false
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-S2-ACCOFF', ?, 'item-off', 'b4', 'c4', 10, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accOff, inactivePID, nowStr, nowStr, nowStr)
	ordAccOff, _ := res.LastInsertId()

	svc := NewService(store)
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	for _, tc := range []struct {
		oid      int64
		wantCode string
	}{
		{ordNullPID, "RULE_UNBOUND"},
		{ordSpec, "SPEC_UNMATCHED"},
		{ordInactive, "RULE_INACTIVE"},
		{ordAccOff, "ACCOUNT_AUTO_DELIVERY_OFF"},
	} {
		rec, fErr := svc.Fulfill(ctx, tc.oid, FulfillOptions{Actor: "system_ws"})
		if fErr == nil || rec == nil {
			t.Fatalf("order %d expected RULE_UNBOUND failure, got rec=%+v err=%v", tc.oid, rec, fErr)
		}
		var dbStatus, dbCat, dbCode, dbStage string
		var dbRetryable bool
		var dbRetries int
		if qErr := store.DB.QueryRowContext(ctx, `
			SELECT status, error_category, error_code, retryable, failed_stage, retry_count
			FROM fulfillments WHERE order_id = ?
		`, tc.oid).Scan(&dbStatus, &dbCat, &dbCode, &dbRetryable, &dbStage, &dbRetries); qErr != nil {
			t.Fatalf("order %d fulfillment row not persisted: %v", tc.oid, qErr)
		}
		if dbStatus != "failed" || dbCat != RULE_UNBOUND || dbCode != tc.wantCode || dbRetryable || dbStage != "match" || dbRetries < 1 {
			t.Fatalf("order %d unexpected persisted RULE_UNBOUND state: status=%q cat=%q code=%q retryable=%v stage=%q retries=%d",
				tc.oid, dbStatus, dbCat, dbCode, dbRetryable, dbStage, dbRetries)
		}
	}

	// Activate rule on ordInactive and retry with ForceRetry -> must clear error_category, error_code, failed_stage!
	_, _ = store.DB.ExecContext(ctx, `UPDATE products SET active = 1, updated_at = ? WHERE id = ?`, db.FormatUTCTime(db.NowUTC()), inactivePID)
	recFixed, errFixed := svc.Fulfill(ctx, ordInactive, FulfillOptions{ForceRetry: true, Actor: "admin"})
	if errFixed != nil || recFixed == nil || recFixed.Status != "delivered" {
		t.Fatalf("expected ordInactive delivery after rule activation, got rec=%+v err=%v", recFixed, errFixed)
	}
	var cCat, cCode, cStage, cErr string
	_ = store.DB.QueryRowContext(ctx, `SELECT error, error_category, error_code, failed_stage FROM fulfillments WHERE order_id = ?`, ordInactive).Scan(&cErr, &cCat, &cCode, &cStage)
	if cErr != "" || cCat != "" || cCode != "" || cStage != "" {
		t.Fatalf("expected error fields cleared on delivered, got err=%q cat=%q code=%q stage=%q", cErr, cCat, cCode, cStage)
	}
}

func TestStage2_FullLinkOrderOperationLogsAndZeroSecretLeakage(t *testing.T) {
	ctx := context.Background()
	const rawSupplierSecret = "SUP-PLAIN-CARD-987654321"
	const rawSupplierAPIKey = "psk_top_secret_supplier_key_999"
	const rawStockCard = "STOCK-PLAIN-CARD-11223344"

	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/products/S2-UP":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "S2-UP", "name": "UpCard", "price": 4.5, "stock": 10, "inStock": true})
		case "/v1/orders":
			_ = json.NewEncoder(w).Encode(map[string]any{"orderId": "UP-S2-9001", "status": "completed", "key": rawSupplierSecret, "cost": 4.5})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer supSrv.Close()

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "stage2_logs.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('acc-logs', 'LogShop', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	supCfg := `{
		"currency": "CNY", "fx": 1, "auth": {"type": "header", "name": "X-API-Key"},
		"product": {"path": "/v1/products/{upstream_sku}"},
		"order": {"path": "/v1/orders", "method": "POST", "body": {"sku": "{upstream_sku}"}, "order_id_path": "orderId", "content_path": "key", "cost_path": "cost"}
	}`
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES ('S2Sup', 'generic_http', ?, ?, ?, 1, ?, ?)`,
		supSrv.URL, rawSupplierAPIKey, supCfg, nowStr, nowStr)
	supID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at) VALUES ('SKU-S2-SUP', 'SupRule', 'supplier', '卡密：{{content}}', ?, 'S2-UP', 1, ?, ?)`, supID, nowStr, nowStr)
	supProdID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-S2-STK', 'StockRule', 'stock', '卡密：{{content}}', 1, ?, ?)`, nowStr, nowStr)
	stkProdID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`, stkProdID, rawStockCard, nowStr)

	svc := NewService(store)
	svc.SupplierOpts = []suppliers.BuildOption{suppliers.WithHTTPClient(supSrv.Client()), suppliers.WithAllowPrivate(true)}
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }

	// 1. Supplier order full lifecycle: SKU_MATCHED -> IDEMPOTENCY_CLAIMED -> SUPPLIER_PURCHASED -> IM_MSG_SENT -> PLATFORM_SHIPPED
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-S2-SUP-LOG', ?, 'b1', 'conv-sup', 29.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accID, supProdID, nowStr, nowStr, nowStr)
	ordSup, _ := res.LastInsertId()
	if _, err := svc.Fulfill(ctx, ordSup, FulfillOptions{Actor: "system_ws"}); err != nil {
		t.Fatalf("supplier fulfill failed: %v", err)
	}

	supLogs, err := store.ListOrderLogs(ctx, ordSup, "ORD-S2-SUP-LOG", 50)
	if err != nil {
		t.Fatalf("ListOrderLogs supplier: %v", err)
	}
	wantSupEvents := []string{
		db.OrderEventSKUMatched,
		db.OrderEventIdempotencyClaim,
		db.OrderEventSupplierPurchased,
		db.OrderEventIMMsgSent,
		db.OrderEventPlatformShipped,
	}
	if len(supLogs) != len(wantSupEvents) {
		t.Fatalf("supplier logs count = %d (%+v), want %d", len(supLogs), supLogs, len(wantSupEvents))
	}
	for i, wantEv := range wantSupEvents {
		if supLogs[i].EventType != wantEv || supLogs[i].Actor != "system_ws" {
			t.Fatalf("supplier log[%d] = (%s, actor=%s), want (%s, system_ws)", i, supLogs[i].EventType, supLogs[i].Actor, wantEv)
		}
		if strings.Contains(supLogs[i].Summary, rawSupplierSecret) || strings.Contains(supLogs[i].MetadataJSON, rawSupplierSecret) ||
			strings.Contains(supLogs[i].Summary, rawSupplierAPIKey) || strings.Contains(supLogs[i].MetadataJSON, rawSupplierAPIKey) {
			t.Fatalf("SECRET LEAKED in supplier log[%d]: summary=%q meta=%q", i, supLogs[i].Summary, supLogs[i].MetadataJSON)
		}
	}

	// 2. Stock order fail -> rollback -> manual retry -> commit lifecycle:
	//    SKU_MATCHED -> IDEMPOTENCY_CLAIMED -> STOCK_LOCKED -> FULFILL_FAILED -> STOCK_ROLLED_BACK -> MANUAL_RETRY -> ... -> STOCK_COMMITTED
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, 'ORD-S2-STK-LOG', ?, 'b2', 'conv-stk', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`, accID, stkProdID, nowStr, nowStr, nowStr)
	ordStk, _ := res.LastInsertId()

	failIM := true
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		if failIM {
			return fmt.Errorf("敏感词发送被拒绝")
		}
		return nil
	}
	if _, err := svc.Fulfill(ctx, ordStk, FulfillOptions{Actor: "scheduler"}); err == nil {
		t.Fatalf("expected IM failure on attempt 1")
	}
	if rel, rbErr := svc.RollbackOrderStock(ctx, ordStk, "admin", "手动释放测试"); rbErr != nil || rel != 1 {
		t.Fatalf("RollbackOrderStock failed: rel=%d err=%v", rel, rbErr)
	}
	failIM = false
	if _, err := svc.Fulfill(ctx, ordStk, FulfillOptions{ForceRetry: true, Actor: "admin"}); err != nil {
		t.Fatalf("manual retry failed: %v", err)
	}

	stkLogs, err := store.ListOrderLogs(ctx, ordStk, "ORD-S2-STK-LOG", 50)
	if err != nil {
		t.Fatalf("ListOrderLogs stock: %v", err)
	}
	eventSet := make(map[string]bool)
	for _, lg := range stkLogs {
		eventSet[lg.EventType] = true
		if strings.Contains(lg.Summary, rawStockCard) || strings.Contains(lg.MetadataJSON, rawStockCard) {
			t.Fatalf("RAW STOCK CARD LEAKED in order_operation_logs: summary=%q meta=%q", lg.Summary, lg.MetadataJSON)
		}
	}
	for _, reqEv := range []string{
		db.OrderEventSKUMatched,
		db.OrderEventIdempotencyClaim,
		db.OrderEventStockLocked,
		db.OrderEventFulfillFailed,
		db.OrderEventStockRolledBack,
		db.OrderEventManualRetry,
		db.OrderEventIMMsgSent,
		db.OrderEventPlatformShipped,
		db.OrderEventStockCommitted,
	} {
		if !eventSet[reqEv] {
			t.Fatalf("missing expected stock lifecycle event %q in logs: %+v", reqEv, stkLogs)
		}
	}
}
