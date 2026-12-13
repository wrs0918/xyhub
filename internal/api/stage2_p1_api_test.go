package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestStage2_AbnormalFirstSQLSort_200CompletedPlus5hOldFailedPinnedAtZero(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	ctx := context.Background()
	now := db.NowUTC()
	nowStr := db.FormatUTCTime(now)

	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-s2-sort', 'Stage2SortShop', 'unb=100; _m_h5_tk=a_1', 'personal', 1, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	// 1. Insert a 5-hour-old FAILED order (Tier 0)
	fiveHoursAgo := db.FormatUTCTime(now.Add(-5 * time.Hour))
	failOrdRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO orders (
			account_id, order_no, item_title, sku_spec, buyer_id, buyer_nick,
			amount, quantity, status, source, channel, is_history,
			order_created_at, paid_at, created_at, updated_at
		) VALUES (?, 'ORD-FAIL-5H-OLD', '月卡自动发货', '30天', 'b-fail', '异常买家', 29.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?, ?)
	`, accID, fiveHoursAgo, fiveHoursAgo, fiveHoursAgo, fiveHoursAgo)
	if err != nil {
		t.Fatalf("insert 5h failed order: %v", err)
	}
	failOrdID, _ := failOrdRes.LastInsertId()

	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (
			order_id, order_no, sku_key, status, mode, external_order_id, delivered_content,
			ship_confirmed, msg_sent, error, error_category, error_code, retryable, failed_stage, retry_count, last_error_at,
			upstream_status, created_at, updated_at
		) VALUES (?, 'ORD-FAIL-5H-OLD', 'SKU-PIN', 'failed', 'stock', '', '', 0, 0, '库存不足', 'STOCK_INSUFFICIENT', 'STOCK_EMPTY', 0, 'stock', 2, ?, '', ?, ?)
	`, failOrdID, fiveHoursAgo, fiveHoursAgo, fiveHoursAgo); err != nil {
		t.Fatalf("insert failed fulfillment: %v", err)
	}

	// 2. Insert a 4-hour-old DELIVERY_PENDING order (Tier 1)
	fourHoursAgo := db.FormatUTCTime(now.Add(-4 * time.Hour))
	dpOrdRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO orders (
			account_id, order_no, item_title, buyer_id, amount, quantity, status, source, channel, is_history,
			order_created_at, paid_at, created_at, updated_at
		) VALUES (?, 'ORD-DP-4H-OLD', '季卡半成功待确认', 'b-dp', 59.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?, ?)
	`, accID, fourHoursAgo, fourHoursAgo, fourHoursAgo, fourHoursAgo)
	if err != nil {
		t.Fatalf("insert 4h delivery_pending order: %v", err)
	}
	dpOrdID, _ := dpOrdRes.LastInsertId()
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (
			order_id, order_no, sku_key, status, mode, external_order_id, delivered_content,
			ship_confirmed, msg_sent, error, error_category, retryable, failed_stage, retry_count,
			upstream_status, created_at, updated_at
		) VALUES (?, 'ORD-DP-4H-OLD', 'SKU-Q', 'delivery_pending', 'stock', '', 'SECRET-CARD-999', 0, 1, 'consign timeout', 'CONSIGN_STATUS_MISMATCH', 1, 'consign', 1, '', ?, ?)
	`, dpOrdID, fourHoursAgo, fourHoursAgo); err != nil {
		t.Fatalf("insert delivery_pending fulfillment: %v", err)
	}

	// 3. Insert a 3-hour-old REFUNDING dispute order (Tier 2)
	threeHoursAgo := db.FormatUTCTime(now.Add(-3 * time.Hour))
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO orders (
			account_id, order_no, item_title, buyer_id, amount, quantity, status, source, channel, is_history,
			order_created_at, paid_at, created_at, updated_at
		) VALUES (?, 'ORD-REFUNDING-3H', '年卡退款中', 'b-ref', 99.0, 1, 'refunding', 'live', 'xianyu', 0, ?, ?, ?, ?)
	`, accID, threeHoursAgo, threeHoursAgo, threeHoursAgo, threeHoursAgo); err != nil {
		t.Fatalf("insert refunding order: %v", err)
	}

	// 4. Insert a 2-hour-old live PAID unfulfilled order (Tier 3)
	twoHoursAgo := db.FormatUTCTime(now.Add(-2 * time.Hour))
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO orders (
			account_id, order_no, item_title, buyer_id, amount, quantity, status, source, channel, is_history,
			order_created_at, paid_at, created_at, updated_at
		) VALUES (?, 'ORD-PAID-OVERDUE-2H', '待发货超时订单', 'b-paid', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?, ?)
	`, accID, twoHoursAgo, twoHoursAgo, twoHoursAgo, twoHoursAgo); err != nil {
		t.Fatalf("insert overdue paid order: %v", err)
	}

	// 5. Insert 200 brand-new COMPLETED + DELIVERED orders created in the last 10 minutes (Tier 5)
	tx, err := srv.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin seed 200 completed tx: %v", err)
	}
	for i := 1; i <= 200; i++ {
		ts := db.FormatUTCTime(now.Add(-time.Duration(201-i) * time.Second))
		ono := fmt.Sprintf("ORD-NEW-DONE-%03d", i)
		oRes, iErr := tx.ExecContext(ctx, `
			INSERT INTO orders (
				account_id, order_no, item_title, buyer_id, amount, quantity, status, source, channel, is_history,
				order_created_at, paid_at, shipped_at, completed_at, rated_at, created_at, updated_at
			) VALUES (?, ?, '正常已完成订单', 'b-ok', 9.9, 1, 'completed', 'live', 'xianyu', 0, ?, ?, ?, ?, ?, ?, ?)
		`, accID, ono, ts, ts, ts, ts, ts, ts, ts)
		if iErr != nil {
			_ = tx.Rollback()
			t.Fatalf("seed completed order %d: %v", i, iErr)
		}
		oid, _ := oRes.LastInsertId()
		if _, fErr := tx.ExecContext(ctx, `
			INSERT INTO fulfillments (
				order_id, order_no, sku_key, status, mode, external_order_id, delivered_content,
				ship_confirmed, msg_sent, error, upstream_status, created_at, updated_at
			) VALUES (?, ?, 'SKU-OK', 'delivered', 'text', '', 'thanks', 1, 1, '', '', ?, ?)
		`, oid, ono, ts, ts); fErr != nil {
			_ = tx.Rollback()
			t.Fatalf("seed completed fulfillment %d: %v", i, fErr)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit 200 completed orders: %v", err)
	}

	// Verify GET /api/orders?limit=50 pins Tier 0 -> Tier 1 -> Tier 2 -> Tier 3 at indices 0..3 ahead of all 200 newer orders!
	listRec := stockReq(t, h, http.MethodGet, "/api/orders?limit=50", nil, authHdr)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/orders = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listed []orderDTO
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode orders: %v", err)
	}
	if len(listed) != 50 {
		t.Fatalf("expected 50 orders, got %d", len(listed))
	}
	if listed[0].OrderNo != "ORD-FAIL-5H-OLD" {
		t.Fatalf("expected 5h-old failed order pinned at index 0, got %s (%s)", listed[0].OrderNo, listed[0].FulfillmentStatus)
	}
	if listed[0].ErrorCategory != "STOCK_INSUFFICIENT" || listed[0].ErrorCode != "STOCK_EMPTY" ||
		listed[0].Retryable || listed[0].FailedStage != "stock" || listed[0].RetryCount != 2 || listed[0].SKUKey != "SKU-PIN" {
		t.Fatalf("unexpected extended orderDTO fields on failed order: %+v", listed[0])
	}
	if listed[1].OrderNo != "ORD-DP-4H-OLD" || !listed[1].MsgSent || listed[1].ShipConfirmed {
		t.Fatalf("expected 4h-old delivery_pending order at index 1, got %+v", listed[1])
	}
	if listed[2].OrderNo != "ORD-REFUNDING-3H" {
		t.Fatalf("expected 3h-old refunding order at index 2, got %s", listed[2].OrderNo)
	}
	if listed[3].OrderNo != "ORD-PAID-OVERDUE-2H" {
		t.Fatalf("expected 2h-old unfulfilled paid order at index 3, got %s", listed[3].OrderNo)
	}
	if listed[4].OrderNo != "ORD-NEW-DONE-200" {
		t.Fatalf("expected newest completed order at index 4, got %s", listed[4].OrderNo)
	}

	// Verify sort=newest preserves pure chronological descending sort.
	newestRec := stockReq(t, h, http.MethodGet, "/api/orders?limit=5&sort=newest", nil, authHdr)
	if newestRec.Code != http.StatusOK {
		t.Fatalf("GET /api/orders?sort=newest = %d", newestRec.Code)
	}
	var newest []orderDTO
	_ = json.Unmarshal(newestRec.Body.Bytes(), &newest)
	if len(newest) != 5 || newest[0].OrderNo != "ORD-NEW-DONE-200" {
		t.Fatalf("expected sort=newest to place ORD-NEW-DONE-200 at index 0, got %+v", newest)
	}

	// Verify GET /api/orders/summary includes abnormal, failed, and delivery_pending counts.
	sumRec := stockReq(t, h, http.MethodGet, "/api/orders/summary", nil, authHdr)
	if sumRec.Code != http.StatusOK {
		t.Fatalf("GET /api/orders/summary = %d: %s", sumRec.Code, sumRec.Body.String())
	}
	var summary map[string]int
	_ = json.Unmarshal(sumRec.Body.Bytes(), &summary)
	if summary["all"] != 204 || summary["failed"] != 1 || summary["delivery_pending"] != 1 || summary["abnormal"] != 3 {
		t.Fatalf("unexpected orders summary counts: %+v", summary)
	}
}

func TestStage2_OrderLogs_ReleaseStockMsgSentGuard_And_StockDryRunConflictPreview(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-s2-ops', 'Stage2OpsShop', 'unb=200; _m_h5_tk=b_1', 'personal', 1, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	pRec := stockReq(t, h, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "S2-CARD-PRO",
		"name":              "Stage 2 Pro Card",
		"default_price_cny": 39.9,
		"delivery_mode":     "stock",
		"delivery_template": "卡密：{{content}}",
	}, authHdr)
	if pRec.Code != http.StatusOK {
		t.Fatalf("create product: %d %s", pRec.Code, pRec.Body.String())
	}
	var prod productDTO
	_ = json.Unmarshal(pRec.Body.Bytes(), &prod)

	// 1. UpsertSyncedOrder emits ORDER_SYNCED -> GET /api/orders/{id}/logs returns chronological logs.
	ord1, _, err := xianyu.UpsertSyncedOrder(ctx, srv.Store, accID, xianyu.OrderNode{
		OrderNo:    "5127635378241019001",
		ItemID:     "item-s2-1",
		ItemTitle:  "Stage 2 Pro Card",
		BuyerID:    "buyer-s2-1",
		BuyerNick:  "买家李四",
		AmountCNY:  39.9,
		Quantity:   2,
		StatusText: "等待卖家发货",
		CanShip:    true,
		IsSeller:   true,
	}, "ws", false)
	if err != nil || ord1 == nil {
		t.Fatalf("UpsertSyncedOrder ord1: %v", err)
	}

	// Seed 2 locked cards for ord1 with msg_sent == 0
	for i := 1; i <= 2; i++ {
		code := fmt.Sprintf("S2-LOCK-SAFE-%d", i)
		_, ch, _ := NormalizeStockLine(code)
		if _, err := srv.Store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_id, locked_order_no, locked_sku_key, locked_at, created_at)
			VALUES (?, ?, ?, 'locked', ?, ?, 'S2-CARD-PRO', ?, ?)
		`, prod.ID, code, ch, ord1.ID, ord1.OrderNo, nowStr, nowStr); err != nil {
			t.Fatalf("insert locked card %d: %v", i, err)
		}
	}
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, error_category, retryable, failed_stage, upstream_status, created_at, updated_at)
		VALUES (?, ?, 'S2-CARD-PRO', 'failed', 'stock', '', 'S2-LOCK-SAFE-1', 0, 0, 'IM disconnected', 'IM_DISCONNECTED', 1, 'im', '', ?, ?)
	`, ord1.ID, ord1.OrderNo, nowStr, nowStr); err != nil {
		t.Fatalf("insert ord1 fulfillment: %v", err)
	}

	// Check GET /api/orders/{id} reports stock_lock_state == "locked"
	getRec1 := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/orders/%d", ord1.ID), nil, authHdr)
	var dto1 orderDTO
	_ = json.Unmarshal(getRec1.Body.Bytes(), &dto1)
	if dto1.StockLockState != "locked" {
		t.Fatalf("expected stock_lock_state='locked' before release, got %q", dto1.StockLockState)
	}

	// Release stock via POST /api/orders/{id}/release-stock (msg_sent == 0 -> 200 OK, released=2)
	relRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/orders/%d/release-stock", ord1.ID), map[string]any{
		"reason": "切换发货规则前手动释放",
	}, authHdr)
	if relRec.Code != http.StatusOK {
		t.Fatalf("POST /api/orders/%d/release-stock = %d: %s", ord1.ID, relRec.Code, relRec.Body.String())
	}
	var relResp struct {
		OK       bool `json:"ok"`
		Released int  `json:"released"`
	}
	_ = json.Unmarshal(relRec.Body.Bytes(), &relResp)
	if !relResp.OK || relResp.Released != 2 {
		t.Fatalf("expected released=2, got %+v", relResp)
	}

	// Verify stock_lock_state flipped to "none" and GET /api/orders/{id}/logs contains ORDER_SYNCED + STOCK_ROLLED_BACK
	getRec1After := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/orders/%d", ord1.ID), nil, authHdr)
	_ = json.Unmarshal(getRec1After.Body.Bytes(), &dto1)
	if dto1.StockLockState != "none" {
		t.Fatalf("expected stock_lock_state='none' after release, got %q", dto1.StockLockState)
	}

	logsRec := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/orders/%d/logs", ord1.ID), nil, authHdr)
	if logsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/orders/%d/logs = %d: %s", ord1.ID, logsRec.Code, logsRec.Body.String())
	}
	var logsResp struct {
		OrderID int64                  `json:"order_id"`
		OrderNo string                 `json:"order_no"`
		Logs    []db.OrderOperationLog `json:"logs"`
	}
	if err := json.Unmarshal(logsRec.Body.Bytes(), &logsResp); err != nil {
		t.Fatalf("decode order logs: %v", err)
	}
	if logsResp.OrderID != ord1.ID || logsResp.OrderNo != ord1.OrderNo || len(logsResp.Logs) < 2 {
		t.Fatalf("expected >=2 logs (ORDER_SYNCED + STOCK_ROLLED_BACK), got %+v", logsResp)
	}
	if logsResp.Logs[0].EventType != db.OrderEventSynced || logsResp.Logs[0].Actor != "system_ws" {
		t.Fatalf("expected first log ORDER_SYNCED by system_ws, got %+v", logsResp.Logs[0])
	}
	foundRollbackLog := false
	for _, lg := range logsResp.Logs {
		if lg.EventType == db.OrderEventStockRolledBack {
			foundRollbackLog = true
		}
		if strings.Contains(lg.MetadataJSON, "S2-LOCK-SAFE-1") || strings.Contains(lg.Summary, "S2-LOCK-SAFE-1") {
			t.Fatalf("card plaintext leaked into order_operation_logs: %+v", lg)
		}
	}
	if !foundRollbackLog {
		t.Fatalf("expected STOCK_ROLLED_BACK in order logs: %+v", logsResp.Logs)
	}

	// 2. IRON RED LINE on POST /api/orders/{id}/release-stock: msg_sent == 1 MUST return HTTP 409 Conflict!
	ord2, _, err := xianyu.UpsertSyncedOrder(ctx, srv.Store, accID, xianyu.OrderNode{
		OrderNo:    "5127635378241019002",
		BuyerID:    "buyer-s2-2",
		AmountCNY:  39.9,
		Quantity:   1,
		StatusText: "等待卖家发货",
		CanShip:    true,
		IsSeller:   true,
	}, "ws", false)
	if err != nil {
		t.Fatalf("UpsertSyncedOrder ord2: %v", err)
	}
	_, chExposed, _ := NormalizeStockLine("S2-EXPOSED-CARD-777")
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_id, locked_order_no, locked_sku_key, locked_at, created_at)
		VALUES (?, 'S2-EXPOSED-CARD-777', ?, 'locked', ?, ?, 'S2-CARD-PRO', ?, ?)
	`, prod.ID, chExposed, ord2.ID, ord2.OrderNo, nowStr, nowStr); err != nil {
		t.Fatalf("insert exposed locked card: %v", err)
	}
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, upstream_status, created_at, updated_at)
		VALUES (?, ?, 'S2-CARD-PRO', 'delivery_pending', 'stock', '', 'S2-EXPOSED-CARD-777', 0, 1, 'consign failed', '', ?, ?)
	`, ord2.ID, ord2.OrderNo, nowStr, nowStr); err != nil {
		t.Fatalf("insert ord2 msg_sent=1 fulfillment: %v", err)
	}

	relBlocked := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/orders/%d/release-stock", ord2.ID), nil, authHdr)
	if relBlocked.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict when releasing stock on msg_sent==1 order, got %d: %s", relBlocked.Code, relBlocked.Body.String())
	}

	getRec2 := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/orders/%d", ord2.ID), nil, authHdr)
	var dto2 orderDTO
	_ = json.Unmarshal(getRec2.Body.Bytes(), &dto2)
	if dto2.StockLockState != "consumed" {
		t.Fatalf("expected force-committed stock_lock_state='consumed' after msg_sent=1 rollback rejection, got %q", dto2.StockLockState)
	}

	// 3. POST /api/products/{id}/stock with dry_run: true -> zero DB writes + exact conflict breakdown!
	// Current state for prod.ID:
	//   - S2-LOCK-SAFE-1 (available)
	//   - S2-LOCK-SAFE-2 (available)
	//   - S2-EXPOSED-CARD-777 (consumed)
	// Add 1 locked card so all 3 existing buckets (available, locked, consumed) are represented:
	_, chStillLocked, _ := NormalizeStockLine("S2-ACTIVE-LOCKED-888")
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_no, locked_sku_key, locked_at, created_at)
		VALUES (?, 'S2-ACTIVE-LOCKED-888', ?, 'locked', '5127635378241019999', 'S2-CARD-PRO', ?, ?)
	`, prod.ID, chStillLocked, nowStr, nowStr); err != nil {
		t.Fatalf("insert active locked card: %v", err)
	}

	var countBefore int
	_ = srv.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ?`, prod.ID).Scan(&countBefore)

	dryRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prod.ID), map[string]any{
		"dry_run": true,
		"lines": []string{
			"S2-LOCK-SAFE-1",       // existing available conflict (1)
			"S2-ACTIVE-LOCKED-888", // existing locked conflict (1)
			"S2-EXPOSED-CARD-777",  // existing consumed conflict (1)
			"S2-BRAND-NEW-A",       // net importable (1)
			"  S2-BRAND-NEW-A \r",  // intra-batch duplicate (1)
			"S2-BRAND-NEW-B",       // net importable (2)
			"S2-LOCK-SAFE-1",       // intra-batch duplicate (2)
		},
	}, authHdr)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("POST /api/products/%d/stock dry_run = %d: %s", prod.ID, dryRec.Code, dryRec.Body.String())
	}
	var dryResp struct {
		DryRun                     bool `json:"dry_run"`
		TotalLines                 int  `json:"total_lines"`
		IntraDuplicates            int  `json:"intra_duplicates"`
		ExistingAvailableConflicts int  `json:"existing_available_conflicts"`
		ExistingLockedConflicts    int  `json:"existing_locked_conflicts"`
		ExistingConsumedConflicts  int  `json:"existing_consumed_conflicts"`
		ExistingConflicts          int  `json:"existing_conflicts"`
		NetImportable              int  `json:"net_importable"`
		Available                  int  `json:"available"`
	}
	if err := json.Unmarshal(dryRec.Body.Bytes(), &dryResp); err != nil {
		t.Fatalf("decode dry_run response: %v", err)
	}
	if !dryResp.DryRun || dryResp.TotalLines != 7 || dryResp.IntraDuplicates != 2 ||
		dryResp.ExistingAvailableConflicts != 1 || dryResp.ExistingLockedConflicts != 1 ||
		dryResp.ExistingConsumedConflicts != 1 || dryResp.ExistingConflicts != 3 ||
		dryResp.NetImportable != 2 || dryResp.Available != 2 {
		t.Fatalf("unexpected dry_run conflict stats: %+v", dryResp)
	}

	var countAfter int
	_ = srv.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ?`, prod.ID).Scan(&countAfter)
	if countAfter != countBefore {
		t.Fatalf("dry_run MUST perform zero DB writes: countBefore=%d countAfter=%d", countBefore, countAfter)
	}
}
