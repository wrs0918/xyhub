package api_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	_ "modernc.org/sqlite"

	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// legacySQLAlchemyDDL mirrors Python SQLAlchemy v1 CREATE TABLE DDLs where NOT NULL
// columns have NO SQL DEFAULT clause (SQLAlchemy only sets Python-side defaults).
var legacySQLAlchemyDDL = []string{
	`CREATE TABLE accounts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id VARCHAR(64) NOT NULL UNIQUE,
		nickname VARCHAR(100) NOT NULL,
		cookie TEXT NOT NULL,
		seller_type VARCHAR(24) NOT NULL,
		enabled BOOLEAN NOT NULL,
		ws_connected BOOLEAN NOT NULL,
		status VARCHAR(24) NOT NULL,
		cookie_status VARCHAR(32) NOT NULL,
		last_error TEXT NOT NULL,
		last_seen_at DATETIME,
		auto_reply BOOLEAN NOT NULL,
		auto_delivery BOOLEAN NOT NULL,
		auto_polish BOOLEAN NOT NULL,
		auto_rate BOOLEAN NOT NULL,
		auto_relist BOOLEAN NOT NULL,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	)`,
	`CREATE TABLE platform_items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		product_id INTEGER,
		item_id VARCHAR(64) NOT NULL,
		title VARCHAR(200) NOT NULL,
		description TEXT NOT NULL,
		price_cny NUMERIC(12, 2) NOT NULL,
		quantity INTEGER NOT NULL,
		status VARCHAR(24) NOT NULL,
		category_id VARCHAR(64) NOT NULL,
		image_urls_json TEXT NOT NULL,
		video_url TEXT NOT NULL,
		want_count INTEGER NOT NULL,
		view_count INTEGER NOT NULL,
		polished_at DATETIME,
		relisted_item_id VARCHAR(64) NOT NULL,
		synced_at DATETIME NOT NULL,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		CONSTRAINT uq_platform_item_account UNIQUE (account_id, item_id)
	)`,
	`CREATE TABLE messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		external_id VARCHAR(128) NOT NULL,
		conversation_id VARCHAR(128) NOT NULL,
		sender_id VARCHAR(64) NOT NULL,
		buyer_name VARCHAR(100) NOT NULL,
		item_id VARCHAR(64) NOT NULL,
		direction VARCHAR(12) NOT NULL,
		content TEXT NOT NULL,
		handled BOOLEAN NOT NULL,
		created_at DATETIME NOT NULL,
		msg_type VARCHAR(24) NOT NULL,
		source VARCHAR(12) NOT NULL,
		payload_json TEXT NOT NULL,
		sender_nick VARCHAR(100) NOT NULL,
		platform_version INTEGER NOT NULL,
		CONSTRAINT uq_message_external UNIQUE (account_id, external_id)
	)`,
	`CREATE TABLE chat_conversations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		conversation_id VARCHAR(128) NOT NULL,
		role VARCHAR(12) NOT NULL,
		buyer_id VARCHAR(64) NOT NULL,
		buyer_nick VARCHAR(100) NOT NULL,
		buyer_avatar TEXT NOT NULL,
		item_id VARCHAR(64) NOT NULL,
		item_title VARCHAR(200) NOT NULL,
		item_image TEXT NOT NULL,
		last_message TEXT NOT NULL,
		last_message_at DATETIME,
		last_message_direction VARCHAR(12) NOT NULL,
		unread_count INTEGER NOT NULL,
		message_count INTEGER NOT NULL,
		order_no VARCHAR(128) NOT NULL,
		platform_version INTEGER NOT NULL,
		sort_index INTEGER NOT NULL,
		history_complete BOOLEAN NOT NULL,
		history_synced_at DATETIME,
		last_read_at DATETIME,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		CONSTRAINT uq_chat_conversation UNIQUE (account_id, conversation_id)
	)`,
	`CREATE TABLE chat_sync_states (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
		status VARCHAR(24) NOT NULL,
		mode VARCHAR(16) NOT NULL,
		phase VARCHAR(16) NOT NULL,
		conversations_total INTEGER NOT NULL,
		conversations_done INTEGER NOT NULL,
		messages_imported INTEGER NOT NULL,
		messages_skipped INTEGER NOT NULL,
		started_at DATETIME,
		finished_at DATETIME,
		last_success_at DATETIME,
		last_incremental_at DATETIME,
		history_imported_at DATETIME,
		error TEXT NOT NULL,
		risk_paused_until DATETIME,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	)`,
	`CREATE TABLE orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		order_no VARCHAR(128) NOT NULL UNIQUE,
		product_id INTEGER,
		item_id VARCHAR(64) NOT NULL,
		item_title VARCHAR(200) NOT NULL,
		item_image TEXT NOT NULL,
		buyer_id VARCHAR(64) NOT NULL,
		buyer_nick VARCHAR(100) NOT NULL,
		conversation_id VARCHAR(128) NOT NULL,
		amount NUMERIC(12, 2) NOT NULL,
		quantity INTEGER NOT NULL,
		status VARCHAR(32) NOT NULL,
		source VARCHAR(16) NOT NULL,
		channel VARCHAR(32),
		is_history BOOLEAN NOT NULL,
		order_created_at DATETIME,
		paid_at DATETIME,
		shipped_at DATETIME,
		completed_at DATETIME,
		refund_at DATETIME,
		closed_at DATETIME,
		rated_at DATETIME,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	)`,
	`CREATE TABLE fulfillments (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		order_id INTEGER NOT NULL UNIQUE REFERENCES orders(id) ON DELETE CASCADE,
		status VARCHAR(32) NOT NULL,
		mode VARCHAR(24) NOT NULL,
		external_order_id VARCHAR(128) NOT NULL,
		delivered_content TEXT NOT NULL,
		ship_confirmed BOOLEAN NOT NULL,
		error TEXT NOT NULL,
		supplier_id INTEGER,
		cost_cny NUMERIC(12, 2),
		upstream_status VARCHAR(32) NOT NULL,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL
	)`,
}

func openLegacySQLAlchemyStore(t *testing.T) *db.Store {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy_v1.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	for _, ddl := range legacySQLAlchemyDDL {
		if _, err := rawDB.ExecContext(ctx, ddl); err != nil {
			_ = rawDB.Close()
			t.Fatalf("exec legacy ddl: %v\nDDL: %s", err, ddl)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw sqlite: %v", err)
	}

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open (Migrate) on legacy schema: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func startMockIMServersForAPI(t *testing.T) (*httptest.Server, *httptest.Server) {
	t.Helper()
	innerMsg, _ := json.Marshal(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": "买家发来的咨询消息"},
	})
	innerB64 := base64.StdEncoding.EncodeToString(innerMsg)

	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiName := r.URL.Query().Get("api")
		switch apiName {
		case xianyu.IMTokenAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{"accessToken": "legacy_mock_token"},
			})
		case xianyu.IMUserQueryPCAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"userInfo": map[string]any{
						"fishNick": "闲鱼买家张三",
						"logo":     "https://img.example.com/avatar.png",
					},
				},
			})
		case xianyu.XYHItemListAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"cardList": []any{
						map[string]any{
							"id":       "item-legacy-1",
							"title":    "测试虚拟商品",
							"price":    "19.90",
							"quantity": 1,
						},
					},
					"nextPage": false,
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{},
			})
		}
	}))
	t.Cleanup(mtopSrv.Close)

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			lwp, _ := msg["lwp"].(string)
			hdrs, _ := msg["headers"].(map[string]any)
			mid, _ := hdrs["mid"].(string)
			if lwp == "" || lwp == "/!" {
				continue
			}
			var resp map[string]any
			switch lwp {
			case "/reg":
				resp = map[string]any{"code": 200}
			case "/r/SingleChatConversation/create":
				resp = map[string]any{
					"code": 200,
					"body": map[string]any{
						"singleChatConversation": map[string]any{"cid": "conv-open-888@goofish"},
					},
				}
			case "/r/Conversation/listNewestPagination":
				resp = map[string]any{
					"code": 200,
					"body": map[string]any{
						"userConvs": []any{
							map[string]any{
								"singleChatUserConversation": map[string]any{
									"singleChatConversation": map[string]any{
										"cid":        "conv-sync-999@goofish",
										"pairFirst":  "10001@goofish",
										"pairSecond": "20002@goofish",
										"bizType":    "1",
										"extension":  `{"itemSellerId":"10001","itemId":"item-legacy-1"}`,
									},
									"last_message_time": int64(1700000009000),
								},
							},
						},
						"hasMore":    false,
						"nextCursor": int64(0),
					},
				}
			case "/r/MessageManager/listUserMessages":
				reqCID := "conv-open-888@goofish"
				if b, ok := msg["body"].([]any); ok && len(b) > 0 {
					if s, ok := b[0].(string); ok && s != "" {
						reqCID = s
					}
				}
				resp = map[string]any{
					"code": 200,
					"body": map[string]any{
						"userMessageModels": []any{
							map[string]any{
								"message": map[string]any{
									"messageId": "m-lazy-" + reqCID,
									"cid":       reqCID,
									"sender":    map[string]any{"uid": "20002@goofish"},
									"createAt":  int64(1700000009000),
									"content": map[string]any{
										"contentType": 101,
										"custom":      map[string]any{"data": innerB64},
									},
									"extension": map[string]any{
										"senderUserId":  "20002@goofish",
										"reminderTitle": "闲鱼买家张三",
									},
								},
							},
						},
						"hasMore":    false,
						"nextCursor": int64(0),
					},
				}
			case "/r/MessageSend/sendByReceiverScope":
				resp = map[string]any{
					"code": 200,
					"body": map[string]any{"messageId": "m-sent-1"},
				}
			default:
				resp = map[string]any{"code": 200, "body": map[string]any{}}
			}
			resp["headers"] = map[string]any{"mid": mid}
			raw, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
		}
	}))
	t.Cleanup(wsSrv.Close)

	return mtopSrv, wsSrv
}

func TestLegacySQLAlchemySchema_AllWritePathsAndOpenConversation(t *testing.T) {
	ctx := context.Background()
	store := openLegacySQLAlchemyStore(t)
	if err := store.SetSetting(ctx, "automation_enabled", "1"); err != nil {
		t.Fatalf("set automation_enabled: %v", err)
	}

	mtopSrv, wsSrv := startMockIMServersForAPI(t)
	connMgr := xianyu.NewConnectionManager(store, nil, nil)
	connMgr.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	connMgr.MTOPOpts = &xianyu.MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	cfg := config.DefaultSettings()
	cfg.APIToken = "legacy_test_token"
	cfg.DataDir = t.TempDir()
	cfg.UploadsDir = filepath.Join(cfg.DataDir, "uploads")

	fulfillSvc := fulfillment.NewService(store)
	fulfillSvc.SendMessage = func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error {
		return nil
	}
	fulfillSvc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
		return nil
	}

	srv := api.NewServer(cfg, store, &api.Options{
		ConnMgr:    connMgr,
		FulfillSvc: fulfillSvc,
	})
	router := srv.Router()
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Create account via API (tests INSERT INTO accounts on legacy schema)
	rec := doJSON(t, router, http.MethodPost, "/api/accounts", map[string]any{
		"nickname": "测试主号",
		"cookie":   "unb=10001; _m_h5_tk=tok_1",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d: %s", rec.Code, rec.Body.String())
	}
	var accResp struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &accResp)
	accID := accResp.ID
	_, _ = store.DB.ExecContext(ctx, `UPDATE accounts SET auto_delivery = 1, auto_reply = 1 WHERE id = ?`, accID)

	// 2. SyncAccountItems (tests INSERT INTO platform_items with relisted_item_id)
	itemRes, err := xianyu.SyncAccountItems(ctx, store, nil, accID, "online", 1, connMgr.MTOPOpts)
	if err != nil || !itemRes.OK || itemRes.Inserted != 1 {
		t.Fatalf("SyncAccountItems on legacy schema = (%+v, %v)", itemRes, err)
	}

	// 3. UpsertChatConversation + UpsertChatMessage (tests message_count, history_complete, etc.)
	now := db.NowUTC()
	if err := xianyu.UpsertChatConversation(ctx, store, accID, xianyu.NormalizedSession{
		ConversationID: "conv-direct-1",
		PeerID:         "20002",
		Role:           "seller",
		LastMessage:    "你好",
		LastMessageAt:  &now,
	}); err != nil {
		t.Fatalf("UpsertChatConversation on legacy schema failed: %v", err)
	}
	if ins, err := xianyu.UpsertChatMessage(ctx, store, accID, xianyu.NormalizedMessage{
		ExternalID: "msg-direct-1",
		SessionID:  "conv-direct-1",
		SenderID:   "20002",
		Direction:  "in",
		Content:    "你好",
		Type:       "text",
		CreatedAt:  &now,
	}, "sync"); err != nil || !ins {
		t.Fatalf("UpsertChatMessage on legacy schema = (%v, %v)", ins, err)
	}

	// 4. SyncAccountChats (tests chat_sync_states + chat_conversations + messages + last_message backfill)
	convsTotal, msgsImp, err := xianyu.SyncAccountChats(ctx, store, connMgr, nil, accID, "incremental")
	if err != nil || convsTotal != 1 || msgsImp < 1 {
		t.Fatalf("SyncAccountChats on legacy schema = (%d, %d, %v)", convsTotal, msgsImp, err)
	}
	var syncedLastMsg string
	_ = store.DB.QueryRowContext(ctx, `SELECT last_message FROM chat_conversations WHERE account_id = ? AND conversation_id = 'conv-sync-999'`, accID).Scan(&syncedLastMsg)
	if syncedLastMsg == "" {
		t.Fatalf("expected SyncAccountChats to backfill empty last_message from messages")
	}

	// 5. UpsertSyncedOrder + Fulfillment (tests orders + fulfillments + outbound message + chat_conversations)
	nowStr := db.FormatUTCTime(db.NowUTC())
	pRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-LEG-1', '测试固定话术商品', 19.9, 'text', '发货内容: 订单 {order_no}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := pRes.LastInsertId()

	ord, created, err := xianyu.UpsertSyncedOrder(ctx, store, accID, xianyu.OrderNode{
		OrderNo:        "ORD-LEG-001",
		ItemID:         "item-legacy-1",
		ItemTitle:      "测试虚拟商品",
		BuyerID:        "20002",
		BuyerNick:      "闲鱼买家张三",
		ConversationID: "conv-direct-1",
		AmountCNY:      19.9,
		Quantity:       1,
		StatusText:     "买家已付款",
		CanShip:        true,
	}, "ws", false)
	if err != nil || !created || ord == nil {
		t.Fatalf("UpsertSyncedOrder on legacy schema = (%+v, %v, %v)", ord, created, err)
	}
	_, _ = store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ? WHERE id = ?`, prodID, ord.ID)

	fRec, err := fulfillSvc.Fulfill(ctx, ord.ID, fulfillment.FulfillOptions{})
	if err != nil || fRec == nil || fRec.Status != "delivered" {
		t.Fatalf("Fulfill on legacy schema = (%+v, %v)", fRec, err)
	}

	// Safety check: history order MUST NEVER auto-fulfill
	histOrd, _, err := xianyu.UpsertSyncedOrder(ctx, store, accID, xianyu.OrderNode{
		OrderNo:   "ORD-HIST-001",
		BuyerID:   "20002",
		AmountCNY:  19.9,
		Quantity:   1,
		StatusText: "买家已付款",
		CanShip:    true,
	}, "history", true)
	if err != nil {
		t.Fatalf("insert history order: %v", err)
	}
	_, _ = store.DB.ExecContext(ctx, `UPDATE orders SET product_id = ? WHERE id = ?`, prodID, histOrd.ID)
	if _, fErr := fulfillSvc.Fulfill(ctx, histOrd.ID, fulfillment.FulfillOptions{}); fErr == nil {
		t.Fatalf("expected history order to be blocked from auto-fulfill")
	}

	// 6. POST /api/chat/conversations/open (creates single conv via LWP, enriches user info, lazy syncs messages)
	rec = doJSON(t, router, http.MethodPost, "/api/chat/conversations/open", map[string]any{
		"account_id": accID,
		"buyer_id":   "30003",
		"item_id":    "item-legacy-1",
		"order_no":   "ORD-OPEN-1",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/chat/conversations/open = %d: %s", rec.Code, rec.Body.String())
	}
	var openDTO map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &openDTO)
	if openDTO["conversation_id"] != "conv-open-888" {
		t.Fatalf("expected conversation_id=conv-open-888, got %+v", openDTO)
	}
	if openDTO["buyer_nick"] != "闲鱼买家张三" {
		t.Fatalf("expected enriched buyer_nick=闲鱼买家张三, got %+v", openDTO["buyer_nick"])
	}
	if openDTO["last_message"] != "买家发来的咨询消息" {
		t.Fatalf("expected backfilled last_message, got %+v", openDTO["last_message"])
	}

	// Alias route POST /api/conversations/open returns existing conversation
	rec = doJSON(t, router, http.MethodPost, "/api/conversations/open", map[string]any{
		"account_id":      accID,
		"conversation_id": "conv-open-888",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/conversations/open = %d: %s", rec.Code, rec.Body.String())
	}

	// 7. GET /api/chat/conversations/{id}/messages triggers lazy sync when local messages == 0
	if err := xianyu.UpsertChatConversation(ctx, store, accID, xianyu.NormalizedSession{
		ConversationID: "conv-lazy-empty",
		PeerID:         "20002",
		Role:           "seller",
	}); err != nil {
		t.Fatalf("seed empty conv: %v", err)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/chat/conversations/conv-lazy-empty/messages", nil, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET messages lazy sync = %d: %s", rec.Code, rec.Body.String())
	}

	// 8. Manual reply + POST /api/messages/send (tests INSERT INTO messages on legacy schema)
	rec = doJSON(t, router, http.MethodPost, "/api/chat/conversations/conv-open-888/reply", map[string]any{
		"content": "手动回复测试",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST reply on legacy schema = %d: %s", rec.Code, rec.Body.String())
	}
	var manualCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE conversation_id = 'conv-open-888' AND source = 'manual'`).Scan(&manualCnt)
	if manualCnt != 1 {
		t.Fatalf("expected 1 manual reply persisted in messages, got %d", manualCnt)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/messages/send", map[string]any{
		"account_id":      accID,
		"conversation_id": "conv-open-888",
		"receiver_id":     "30003",
		"content":         "直接发送测试",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/messages/send on legacy schema = %d: %s", rec.Code, rec.Body.String())
	}

	// 9. Inbound webhook order creation (tests ensureChannelAccount + ensureIdempotentOrder + Fulfill on legacy schema)
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json, fee_rate, created_at, updated_at)
		VALUES ('acg-test', 'ACG Test', 'inbound', 1, 'sec-123', '', '{}', 0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert channel_config: %v", err)
	}
	hdr := http.Header{"Authorization": []string{"Bearer sec-123"}}
	inBody := []byte(`{"order_no":"INB-9001","sku_code":"SKU-LEG-1","amount_cny":19.9,"buyer_id":"buyer@example.com"}`)
	inRes, err := channels.HandleInboundWebhook(ctx, store, fulfillSvc, "acg-test", hdr, inBody)
	if err != nil || !inRes.OK || !strings.Contains(inRes.DeliveredContent, "acg-test-INB-9001") {
		t.Fatalf("HandleInboundWebhook on legacy schema = (%+v, %v)", inRes, err)
	}
	_ = time.Second
}
