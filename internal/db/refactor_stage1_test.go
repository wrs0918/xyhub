package db

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnsureRefactorMigrations_BackfillOrderLogsRedactionAndDedupMerge(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "refactor_stage1.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// 1. Verify new tables and columns exist and second EnsureRefactorMigrations is idempotent.
	for _, tbl := range []string{"fulfillment_slots", "order_operation_logs"} {
		cols, cErr := tableColumns(ctx, store.DB, tbl)
		if cErr != nil || len(cols) == 0 {
			t.Fatalf("expected table %q to exist, err=%v", tbl, cErr)
		}
	}
	invCols, err := tableColumns(ctx, store.DB, "inventory_items")
	if err != nil {
		t.Fatalf("tableColumns(inventory_items): %v", err)
	}
	for _, col := range []string{"status", "locked_order_id", "locked_order_no", "locked_sku_key", "locked_at", "lock_expires_at"} {
		if _, ok := invCols[col]; !ok {
			t.Fatalf("inventory_items missing column %q", col)
		}
	}
	fulCols, err := tableColumns(ctx, store.DB, "fulfillments")
	if err != nil {
		t.Fatalf("tableColumns(fulfillments): %v", err)
	}
	for _, col := range []string{"order_no", "sku_key", "error_category", "error_code", "retryable", "failed_stage", "retry_count", "last_error_at"} {
		if _, ok := fulCols[col]; !ok {
			t.Fatalf("fulfillments missing column %q", col)
		}
	}

	// 2. Test AppendOrderLog & ListOrderLogs chronological order + secret/card redaction!
	nowUTC := NowUTC()
	nowStr := FormatUTCTime(nowUTC)
	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-log', 'Seller', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, created_at, updated_at) VALUES ('SKU-LOG', 'LogProd', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	const exactNo = "5127635378241018940"
	const roundedNo = "5127635378241018880"

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, buyer_nick, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, ?, ?, 'buyer-1', '小王', 29.9, 2, 'paid', 'xianyu', ?, ?, ?)
	`, accID, exactNo, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert exact order: %v", err)
	}
	exactID, _ := res.LastInsertId()

	if err := store.AppendOrderLog(ctx, OrderOperationLog{
		OrderID:      exactID,
		OrderNo:      exactNo,
		SKUKey:       "SKU-LOG",
		EventType:    OrderEventSynced,
		Stage:        "sync",
		Actor:        "system_ws",
		Status:       "ok",
		Summary:      "同步订单成功 token=psk_supersecretkey123 cookie2=rawcookieval999",
		MetadataJSON: `{"api_key":"psk_supersecretkey123","delivered_content":"CARD-RAW-SECRET-998877","inventory_item_ids":[11,12]}`,
	}); err != nil {
		t.Fatalf("AppendOrderLog #1: %v", err)
	}

	// Insert corrupted float64 twin order with locked inventory, fulfillment + fulfillment_slot, and operation log!
	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, buyer_nick, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, ?, ?, 'buyer-1', '小王', 29.9, 2, 'shipped', 'xianyu', ?, ?, ?)
	`, accID, roundedNo, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert corrupted order: %v", err)
	}
	corruptedID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, delivered_content, ship_confirmed, msg_sent, created_at, updated_at)
		VALUES (?, ?, 'SKU-LOG', 'delivered', 'stock', 'CARD-1\nCARD-2', 1, 1, ?, ?)
	`, corruptedID, roundedNo, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert corrupted fulfillment: %v", err)
	}
	corFulID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_id, locked_order_no, locked_sku_key, created_at)
		VALUES (?, 'LOCKED-TWIN-CARD', 'h1', 'locked', ?, ?, 'SKU-LOG', ?)
	`, prodID, corruptedID, roundedNo, nowStr)
	if err != nil {
		t.Fatalf("insert locked twin inventory: %v", err)
	}
	invID, _ := res.LastInsertId()

	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillment_slots (fulfillment_id, order_no, sku_key, slot_index, state, inventory_item_id, content_cipher_or_text, created_at, updated_at)
		VALUES (?, ?, 'SKU-LOG', 1, 'delivered', ?, 'LOCKED-TWIN-CARD', ?, ?)
	`, corFulID, roundedNo, invID, nowStr, nowStr); err != nil {
		t.Fatalf("insert corrupted slot: %v", err)
	}

	if err := store.AppendOrderLog(ctx, OrderOperationLog{
		OrderID:      corruptedID,
		OrderNo:      roundedNo,
		SKUKey:       "SKU-LOG",
		EventType:    OrderEventPlatformShipped,
		Stage:        "consign",
		Actor:        "scheduler",
		Status:       "ok",
		Summary:      "平台已发货 Bearer secret_jwt_token_abcdef123456",
		MetadataJSON: `{"note":"ok"}`,
	}); err != nil {
		t.Fatalf("AppendOrderLog #2: %v", err)
	}

	// 3. Run DedupFloat64CorruptedOrders and verify slots, locked inventory, and operation logs all merged into exactID!
	merged, err := DedupFloat64CorruptedOrders(ctx, store.DB)
	if err != nil || merged != 1 {
		t.Fatalf("DedupFloat64CorruptedOrders = (%d, %v), want (1, nil)", merged, err)
	}

	var lockedOrdID int64
	var lockedOrdNo string
	if err := store.DB.QueryRowContext(ctx, `SELECT locked_order_id, locked_order_no FROM inventory_items WHERE id = ?`, invID).Scan(&lockedOrdID, &lockedOrdNo); err != nil {
		t.Fatalf("query merged locked inventory: %v", err)
	}
	if lockedOrdID != exactID || lockedOrdNo != exactNo {
		t.Fatalf("locked inventory not re-pointed to exact order: id=%d (want %d), no=%q (want %q)", lockedOrdID, exactID, lockedOrdNo, exactNo)
	}

	var slotOrderNo string
	if err := store.DB.QueryRowContext(ctx, `SELECT order_no FROM fulfillment_slots WHERE slot_index = 1`).Scan(&slotOrderNo); err != nil {
		t.Fatalf("query merged fulfillment_slots: %v", err)
	}
	if slotOrderNo != exactNo {
		t.Fatalf("fulfillment_slots.order_no = %q, want %q", slotOrderNo, exactNo)
	}

	logs, err := store.ListOrderLogs(ctx, exactID, exactNo, 50)
	if err != nil {
		t.Fatalf("ListOrderLogs: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("expected 2 merged chronological logs, got %d", len(logs))
	}
	if logs[0].ID >= logs[1].ID || logs[0].OrderNo != exactNo || logs[1].OrderNo != exactNo {
		t.Fatalf("unexpected merged logs order/order_no: %+v", logs)
	}
	for _, lg := range logs {
		for _, forbidden := range []string{"psk_supersecretkey123", "rawcookieval999", "CARD-RAW-SECRET-998877", "secret_jwt_token_abcdef123456"} {
			if strings.Contains(lg.Summary, forbidden) || strings.Contains(lg.MetadataJSON, forbidden) {
				t.Fatalf("SECRET LEAKED into order_operation_logs: %q found in summary=%q meta=%q", forbidden, lg.Summary, lg.MetadataJSON)
			}
		}
	}

	// 4. Verify backfill on inventory_items (consumed -> 'consumed', expired -> 'expired', unexpired -> 'available').
	pastExp := FormatUTCTime(nowUTC.Add(-2 * time.Hour))
	futExp := FormatUTCTime(nowUTC.Add(24 * time.Hour))
	if _, err := store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, consumed_at, status, created_at) VALUES (?, 'LEGACY-CONSUMED', ?, 'available', ?)`, prodID, nowStr, nowStr); err != nil {
		t.Fatalf("insert legacy consumed: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, expires_at, status, created_at) VALUES (?, 'LEGACY-EXPIRED', ?, 'available', ?)`, prodID, pastExp, nowStr); err != nil {
		t.Fatalf("insert legacy expired: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, expires_at, status, created_at) VALUES (?, 'LEGACY-AVAIL', ?, '', ?)`, prodID, futExp, nowStr); err != nil {
		t.Fatalf("insert legacy avail: %v", err)
	}

	refactorMigratedDBs.Delete(store.DB)
	if err := EnsureRefactorMigrations(ctx, store.DB); err != nil {
		t.Fatalf("re-run EnsureRefactorMigrations: %v", err)
	}

	checkStatus := func(content, want string) {
		t.Helper()
		var got string
		if qErr := store.DB.QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE content = ?`, content).Scan(&got); qErr != nil || got != want {
			t.Fatalf("inventory %q status = %q (err=%v), want %q", content, got, qErr, want)
		}
	}
	checkStatus("LEGACY-CONSUMED", "consumed")
	checkStatus("LEGACY-EXPIRED", "expired")
	checkStatus("LEGACY-AVAIL", "available")
	checkStatus("LOCKED-TWIN-CARD", "locked")
}
