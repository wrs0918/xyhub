package xianyu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestMatchProductIDForItem_PriorityAndKeywordBackfill(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	res1, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-SHORT', 'Short', 'stock', '["pro"]', 1, ?, ?)
	`, nowStr, nowStr)
	pidShort, _ := res1.LastInsertId()

	res2, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-LONG', 'Long', 'stock', '["pro 30天会员"]', 1, ?, ?)
	`, nowStr, nowStr)
	pidLong, _ := res2.LastInsertId()

	res3, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-BOUND', 'Bound', 'stock', '[]', 1, ?, ?)
	`, nowStr, nowStr)
	pidBound, _ := res3.LastInsertId()

	// Seed platform_item without product_id for keyword backfill test
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, status, synced_at, created_at, updated_at)
		VALUES (?, 'item-kw-1', '正版 PRO 30天会员 自动发', 'online', ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr)

	// Priority 3: longest case-insensitive keyword wins AND backfills platform_items.product_id
	got := MatchProductIDForItem(ctx, store, accID, "item-kw-1", "正版 PRO 30天会员 自动发")
	if got == nil || *got != pidLong {
		t.Fatalf("expected longest keyword match pid=%d (short=%d), got %v", pidLong, pidShort, got)
	}
	var backfilled int64
	_ = store.DB.QueryRowContext(ctx, `SELECT product_id FROM platform_items WHERE item_id = 'item-kw-1'`).Scan(&backfilled)
	if backfilled != pidLong {
		t.Fatalf("expected platform_items.product_id backfilled to %d, got %d", pidLong, backfilled)
	}

	// Priority 1: explicit platform_items.product_id overrides keywords
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, status, synced_at, created_at, updated_at)
		VALUES (?, ?, 'item-bound-1', '正版 PRO 30天会员', 'online', ?, ?, ?)
	`, accID, pidBound, nowStr, nowStr, nowStr)
	gotBound := MatchProductIDForItem(ctx, store, accID, "item-bound-1", "正版 PRO 30天会员")
	if gotBound == nil || *gotBound != pidBound {
		t.Fatalf("expected platform_items binding pid=%d, got %v", pidBound, gotBound)
	}

	// Priority 2: listings.product_id fallback
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, product_id, item_id, title, created_at, updated_at)
		VALUES (?, ?, 'item-list-1', 'Listing Item', ?, ?)
	`, accID, pidBound, nowStr, nowStr)
	gotList := MatchProductIDForItem(ctx, store, accID, "item-list-1", "Listing Item")
	if gotList == nil || *gotList != pidBound {
		t.Fatalf("expected listings binding pid=%d, got %v", pidBound, gotList)
	}
}

func TestUpsertSyncedOrder_PaidAtPersistenceAndRefundingStatus(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed conversation for conversation_id auto-fill
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, created_at, updated_at)
		VALUES (?, 'conv-buyer-99', 'seller', 'buyer-99', ?, ?)
	`, accID, nowStr, nowStr)

	// Paid order with empty PaidTime -> MUST default paid_at to non-NULL!
	ord, shouldAuto, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    "ORD-PAID-NO-TIME",
		BuyerID:    "buyer-99",
		ItemID:     "item-1",
		ItemTitle:  "数字卡密",
		AmountCNY:  25.0,
		Quantity:   1,
		StatusText: "等待卖家发货",
		CanShip:    true,
		IsSeller:   true,
	}, "live", false)
	if err != nil {
		t.Fatalf("UpsertSyncedOrder: %v", err)
	}
	if !shouldAuto || ord.PaidAt == nil || ord.ConversationID != "conv-buyer-99" {
		t.Fatalf("unexpected UpsertSyncedOrder result: auto=%v paidAt=%v cid=%q", shouldAuto, ord.PaidAt, ord.ConversationID)
	}
	var dbPaidAt string
	_ = store.DB.QueryRowContext(ctx, `SELECT COALESCE(paid_at, '') FROM orders WHERE id = ?`, ord.ID).Scan(&dbPaidAt)
	if dbPaidAt == "" {
		t.Fatalf("expected orders.paid_at to be persisted non-empty in DB")
	}

	// Verify mapOrderStatusText distinguishes refunding vs refunded
	if got := mapOrderStatusText(OrderNode{StatusText: "买家申请退款"}); got != "refunding" {
		t.Fatalf("expected refunding, got %q", got)
	}
	if got := mapOrderStatusText(OrderNode{StatusText: "退款中"}); got != "refunding" {
		t.Fatalf("expected refunding, got %q", got)
	}
	if got := mapOrderStatusText(OrderNode{StatusText: "退款成功"}); got != "refunded" {
		t.Fatalf("expected refunded, got %q", got)
	}

	// Verify ListSellerOrders hydrates CanShip orders missing PaidTime / ConversationID
	var detailCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("api") {
		case OrderListAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"module": map[string]any{
						"items": []any{
							map[string]any{"orderId": "ORD-HYDRATE-1", "statusText": "等待卖家发货", "amount": "19.9", "seller": true},
						},
					},
				},
			})
		case OrderDetailAPI:
			detailCalled = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"commonData": map[string]any{
						"orderId":        "ORD-HYDRATE-1",
						"orderStatus":    "等待卖家发货",
						"paySuccessTime": "2026-12-04 12:00:00",
						"sessionId":      "conv-hydrated-1",
					},
				},
			})
		}
	}))
	defer srv.Close()

	listRes := ListSellerOrders(ctx, "unb=10001; _m_h5_tk=abc_1", 1, 20, nil, &MTOPOptions{BaseURL: srv.URL, HTTPClient: srv.Client()})
	if !detailCalled || len(listRes.Orders) != 1 || listRes.Orders[0].ConversationID != "conv-hydrated-1" || listRes.Orders[0].PaidTime == "" {
		t.Fatalf("expected ListSellerOrders to hydrate missing PaidTime/ConversationID: called=%v orders=%+v", detailCalled, listRes.Orders)
	}
}

func TestConfirmVirtualShipment_IdempotentAlreadyDelivered(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("api") {
		case ConsignDummyAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"ORDER_ALREADY_DELIVERY::订单已发货"},
				"data": map[string]any{},
			})
		default:
			t.Errorf("unexpected fallback API call: %s", r.URL.Query().Get("api"))
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"FAIL::unexpected"}})
		}
	}))
	defer srv.Close()

	res := ConfirmVirtualShipment(ctx, "unb=10001; _m_h5_tk=abc_1", "3316615754123013598", &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if !res.Success {
		t.Fatalf("expected idempotent success for ORDER_ALREADY_DELIVERY, got: %+v", res)
	}
	if res.Message != "订单已在平台发货（幂等跳过）" {
		t.Fatalf("unexpected message: %q", res.Message)
	}
}

func TestRepairRoundedOrderNumbers(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed chat_conversations with exact 19-digit order_no
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, order_no, created_at, updated_at)
		VALUES (?, 'conv-round-1', 'seller', 'buyer-1', '3316615754123013598', ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert conv: %v", err)
	}

	// Seed orders with float64-rounded 19-digit order_no (3316615754123013632)
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, created_at, updated_at)
		VALUES (?, '3316615754123013632', 'buyer-1', 'conv-round-1', 15.0, 1, 'shipped', 'live', 'xianyu', 0, ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	orderID, _ := res.LastInsertId()

	// Seed failed fulfillment with ORDER_NOT_EXIST
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, upstream_status, created_at, updated_at)
		VALUES (?, 'failed', 'text', '', 'card-code', 0, 1, '平台确认发货失败: ORDER_NOT_EXIST', '', ?, ?)
	`, orderID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert fulfillment: %v", err)
	}

	RepairRoundedOrderNumbers(ctx, store)

	var fixedOrderNo string
	if err := store.DB.QueryRowContext(ctx, `SELECT order_no FROM orders WHERE id = ?`, orderID).Scan(&fixedOrderNo); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if fixedOrderNo != "3316615754123013598" {
		t.Fatalf("expected repaired order_no 3316615754123013598, got %q", fixedOrderNo)
	}

	var fStatus, fErr string
	var shipConf, msgSent bool
	if err := store.DB.QueryRowContext(ctx, `SELECT status, ship_confirmed, msg_sent, error FROM fulfillments WHERE order_id = ?`, orderID).Scan(&fStatus, &shipConf, &msgSent, &fErr); err != nil {
		t.Fatalf("query fulfillment: %v", err)
	}
	if fStatus != "delivered" || !shipConf || !msgSent || fErr != "" {
		t.Fatalf("expected healed fulfillment delivered/ship=true/msg=true/err='', got status=%q ship=%v msg=%v err=%q", fStatus, shipConf, msgSent, fErr)
	}
}

func TestSyncAccountSellerOrders_HydratesFromChatConversationsAndMarksHistory(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed seller conversation in local DB with exact order_no
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, order_no, created_at, updated_at)
		VALUES (?, 'conv-c2c-1', 'seller', 'buyer-c2c', '3316615754123013598', ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert chat_conversations: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiName := r.URL.Query().Get("api")
		_ = r.ParseForm()
		dataStr := r.FormValue("data")
		switch apiName {
		case OrderListAPI:
			var payload map[string]any
			_ = json.Unmarshal([]byte(dataStr), &payload)
			if oids, _ := payload["orderIds"].(string); oids != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ret": []string{"SUCCESS::ok"},
					"data": map[string]any{
						"module": map[string]any{
							"items": []any{
								map[string]any{
									"orderId":    "3316615754123013598",
									"statusText": "等待卖家发货",
									"amount":     "29.9",
									"itemTitle":  "测试虚拟卡密",
									"seller":     true,
								},
							},
						},
					},
				})
				return
			}
			// Simulate C2C personal seller returning empty merchant.sold.get without orderIds
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{"module": map[string]any{"items": []any{}}},
			})
		case OrderDetailAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"commonData": map[string]any{
						"orderId":        "3316615754123013598",
						"orderStatus":    "等待卖家发货",
						"createTime":     "2026-12-01 10:00:00",
						"paySuccessTime": "2026-12-01 10:01:00",
						"sessionId":      "conv-c2c-1",
						"seller":         true,
					},
					"buyerInfoVO": map[string]any{
						"buyerId":  "buyer-c2c",
						"userNick": "买家C2C",
					},
				},
			})
		case IMSessionSyncAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{"sessions": []any{}, "hasMore": false},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{},
			})
		}
	}))
	defer srv.Close()

	fetched, inserted, candidates, err := SyncAccountSellerOrders(ctx, store, nil, nil, accID, true, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("SyncAccountSellerOrders: %v", err)
	}
	if fetched != 1 || inserted != 1 {
		t.Fatalf("expected fetched=1 inserted=1, got fetched=%d inserted=%d", fetched, inserted)
	}
	if len(candidates) != 0 {
		t.Fatalf("REDLINE VIOLATED: fullHistory sync returned %d autoFulfillCandidates, want 0", len(candidates))
	}

	var isHist bool
	var src, convID, status string
	if err := store.DB.QueryRowContext(ctx, `SELECT is_history, source, conversation_id, status FROM orders WHERE order_no = '3316615754123013598'`).Scan(&isHist, &src, &convID, &status); err != nil {
		t.Fatalf("query hydrated order: %v", err)
	}
	if !isHist || src != "history" || convID != "conv-c2c-1" || status != "paid" {
		t.Fatalf("unexpected hydrated order row: is_history=%v source=%q conv=%q status=%q", isHist, src, convID, status)
	}
}

func TestConfirmVirtualShipment_AlreadyConsignAndStatusMismatchDetailCheck(t *testing.T) {
	ctx := context.Background()

	// Case 1: ALREADY_CONSIGN error marker -> immediate idempotent success
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"FAIL_BIZ_ALREADY_CONSIGN::该订单已经发货，请勿重复操作"},
			"data": map[string]any{},
		})
	}))
	defer srv1.Close()

	res1 := ConfirmVirtualShipment(ctx, "unb=10001; _m_h5_tk=abc_1", "3316615754123013501", &MTOPOptions{
		BaseURL:    srv1.URL,
		HTTPClient: srv1.Client(),
	})
	if !res1.Success {
		t.Fatalf("expected idempotent success for ALREADY_CONSIGN, got %+v", res1)
	}

	// Case 2: TRADE_STATUS_NOT_MATCH where order.detail confirms "卖家已发货" -> idempotent success
	detailStatus := "卖家已发货"
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("api") {
		case ConsignDummyAPI, MerchantConsignDummyAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"TRADE_STATUS_NOT_MATCH::当前订单状态不支持发货"},
				"data": map[string]any{},
			})
		case OrderDetailAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"commonData": map[string]any{
						"orderId":     "3316615754123013502",
						"orderStatus": detailStatus,
						"seller":      true,
					},
				},
			})
		}
	}))
	defer srv2.Close()

	res2 := ConfirmVirtualShipment(ctx, "unb=10001; _m_h5_tk=abc_1", "3316615754123013502", &MTOPOptions{
		BaseURL:    srv2.URL,
		HTTPClient: srv2.Client(),
	})
	if !res2.Success {
		t.Fatalf("expected TRADE_STATUS_NOT_MATCH with shipped detail to succeed idempotently, got %+v", res2)
	}

	// Case 3: TRADE_STATUS_NOT_MATCH where order.detail shows "退款成功" -> MUST fail (not false-positive!)
	detailStatus = "退款成功"
	res3 := ConfirmVirtualShipment(ctx, "unb=10001; _m_h5_tk=abc_1", "3316615754123013502", &MTOPOptions{
		BaseURL:    srv2.URL,
		HTTPClient: srv2.Client(),
	})
	if res3.Success {
		t.Fatalf("expected TRADE_STATUS_NOT_MATCH with refunded detail to return Success=false, got %+v", res3)
	}
}

func TestSharedMTOPTransport_PooledConfig(t *testing.T) {
	tr := SharedHTTPTransport()
	if tr == nil {
		t.Fatalf("SharedHTTPTransport returned nil")
	}
	if tr.MaxIdleConns < 128 || tr.MaxIdleConnsPerHost < 32 {
		t.Fatalf("unexpected pool sizing: MaxIdleConns=%d MaxIdleConnsPerHost=%d", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if defaultMTOPHTTPClient == nil || defaultMTOPHTTPClient.Transport != tr {
		t.Fatalf("defaultMTOPHTTPClient does not use SharedHTTPTransport")
	}
}

func TestUpsertSyncedOrder_ConcurrentContentionAndTerminalStockGuard(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "concurrent_upsert.db")
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	accID := insertTestAccount(t, store, "20088", "unb=20088; _m_h5_tk=abc_1")
	orderNo := "5127635378241018940"

	// 1. 60 concurrent goroutines colliding on the exact same new paid order_no across WS + Poll + SyncTouch + SyncOrders.
	const workers = 60
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	ids := make(chan int64, workers)

	sources := []string{"ws", "poll", "live", "sync"}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			ord, shouldAuto, uErr := UpsertSyncedOrder(ctx, store, accID, OrderNode{
				OrderNo:        orderNo,
				ItemID:         "item-race-1",
				ItemTitle:      "并发防撞车月卡",
				BuyerID:        "buyer-race-1",
				BuyerNick:      "买家小王",
				ConversationID: "conv-race-1",
				AmountCNY:      39.9,
				Quantity:       1,
				StatusText:     "等待卖家发货",
				CanShip:        true,
				IsSeller:       true,
			}, sources[idx%len(sources)], false)
			if uErr != nil {
				errs <- uErr
				return
			}
			if ord == nil || ord.ID <= 0 || !shouldAuto {
				errs <- context.Canceled
				return
			}
			ids <- ord.ID
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	close(ids)

	for e := range errs {
		t.Fatalf("concurrent UpsertSyncedOrder failed (must have ZERO UNIQUE constraint failures): %v", e)
	}

	var firstID int64
	for id := range ids {
		if firstID == 0 {
			firstID = id
		} else if id != firstID {
			t.Fatalf("expected all concurrent upserts to resolve to same order.ID=%d, got %d", firstID, id)
		}
	}

	var rowCount int
	if err := store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE order_no = ?`, orderNo).Scan(&rowCount); err != nil || rowCount != 1 {
		t.Fatalf("expected 1 order row, got count=%d err=%v", rowCount, err)
	}

	// 2. Terminal refund transition while stock is locked with msg_sent == 0 MUST release locked card back to available,
	//    and stale paid poll afterwards MUST NOT resurrect terminal refunded status!
	nowStr := db.FormatUTCTime(db.NowUTC())
	pRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, active, created_at, updated_at)
		VALUES ('RACE-SKU', 'Race Product', 'stock', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := pRes.LastInsertId()

	cRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_id, locked_order_no, locked_sku_key, locked_at, created_at)
		VALUES (?, 'CARD-LOCKED-SAFE-1', 'h-lock-1', 'locked', ?, ?, 'RACE-SKU', ?, ?)
	`, prodID, firstID, orderNo, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert locked card: %v", err)
	}
	cardID, _ := cRes.LastInsertId()

	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, upstream_status, created_at, updated_at)
		VALUES (?, ?, 'RACE-SKU', 'failed', 'stock', '', 'CARD-LOCKED-SAFE-1', 0, 0, 'IM disconnected', '', ?, ?)
	`, firstID, orderNo, nowStr, nowStr); err != nil {
		t.Fatalf("insert failed fulfillment: %v", err)
	}

	refOrd, shouldAutoAfterRefund, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    orderNo,
		StatusText: "退款成功",
		IsSeller:   true,
	}, "ws", false)
	if err != nil || refOrd == nil || refOrd.Status != "refunded" || shouldAutoAfterRefund {
		t.Fatalf("refunded upsert failed: ord=%+v auto=%v err=%v", refOrd, shouldAutoAfterRefund, err)
	}

	var cardStatus string
	if err := store.DB.QueryRowContext(ctx, `SELECT status FROM inventory_items WHERE id = ?`, cardID).Scan(&cardStatus); err != nil || cardStatus != "available" {
		t.Fatalf("expected locked card with msg_sent=0 to roll back to available on refund, got status=%q err=%v", cardStatus, err)
	}

	// Stale paid poll arriving late MUST NOT downgrade refunded -> paid!
	staleOrd, staleAuto, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    orderNo,
		StatusText: "等待卖家发货",
		CanShip:    true,
		IsSeller:   true,
	}, "poll", false)
	if err != nil || staleOrd.Status != "refunded" || staleAuto {
		t.Fatalf("stale paid poll resurrected refunded order! status=%q auto=%v err=%v", staleOrd.Status, staleAuto, err)
	}

	// 3. IRON RED LINE: when msg_sent == 1, terminal refund MUST force-commit locked -> consumed (NEVER back to available)!
	orderNoSent := "5127635378241018941"
	sentOrd, _, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    orderNoSent,
		StatusText: "等待卖家发货",
		CanShip:    true,
		IsSeller:   true,
	}, "ws", false)
	if err != nil {
		t.Fatalf("insert second order: %v", err)
	}
	cRes2, err := store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_id, locked_order_no, locked_sku_key, locked_at, created_at)
		VALUES (?, 'CARD-EXPOSED-999', 'h-lock-2', 'locked', ?, ?, 'RACE-SKU', ?, ?)
	`, prodID, sentOrd.ID, orderNoSent, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert exposed locked card: %v", err)
	}
	cardID2, _ := cRes2.LastInsertId()
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, error, upstream_status, created_at, updated_at)
		VALUES (?, ?, 'RACE-SKU', 'delivery_pending', 'stock', '', 'CARD-EXPOSED-999', 0, 1, 'consign failed', '', ?, ?)
	`, sentOrd.ID, orderNoSent, nowStr, nowStr); err != nil {
		t.Fatalf("insert msg_sent=1 fulfillment: %v", err)
	}

	if _, _, err := UpsertSyncedOrder(ctx, store, accID, OrderNode{
		OrderNo:    orderNoSent,
		StatusText: "退款成功",
		IsSeller:   true,
	}, "ws", false); err != nil {
		t.Fatalf("refund msg_sent=1 order: %v", err)
	}
	var card2Status string
	var card2ConsumedAt string
	if err := store.DB.QueryRowContext(ctx, `SELECT status, COALESCE(consumed_at, '') FROM inventory_items WHERE id = ?`, cardID2).Scan(&card2Status, &card2ConsumedAt); err != nil {
		t.Fatalf("query card2: %v", err)
	}
	if card2Status != "consumed" || card2ConsumedAt == "" {
		t.Fatalf("IRON RED LINE VIOLATED: msg_sent=1 card must force-commit to consumed, got status=%q consumed_at=%q", card2Status, card2ConsumedAt)
	}
}
