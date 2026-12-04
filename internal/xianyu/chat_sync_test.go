package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestNormalizeIMPaasConversationAndMessage(t *testing.T) {
	// 1. Base64-encoded contentType 101 -> inner text (buyer "in")
	buyerInner, _ := json.Marshal(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": "请问还在吗"},
	})
	buyerMsg := NormalizeIMPaasMessage(map[string]any{
		"msgStatus": 0,
		"conversationVersion": map[string]any{
			"convVersion": int64(42),
		},
		"message": map[string]any{
			"messageId": "msg-in-1",
			"cid":       "88001@goofish",
			"sender":    map[string]any{"uid": "20002@goofish"},
			"createAt":  int64(1700000001000),
			"content": map[string]any{
				"contentType": 101,
				"custom": map[string]any{
					"type": 1,
					"data": base64.StdEncoding.EncodeToString(buyerInner),
				},
			},
			"extension": map[string]any{
				"reminderTitle": "买家小李",
			},
		},
	}, "10001")
	if buyerMsg == nil || buyerMsg.Direction != "in" || buyerMsg.Content != "请问还在吗" || buyerMsg.SenderID != "20002" || buyerMsg.SessionID != "88001" {
		t.Fatalf("unexpected buyer IMPaas message: %+v", buyerMsg)
	}

	// 2. Seller App outbound message ("out")
	sellerInner, _ := json.Marshal(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": "在的，拍下自动发"},
	})
	sellerMsg := NormalizeIMPaasMessage(map[string]any{
		"message": map[string]any{
			"messageId": "msg-out-1",
			"cid":       "88001@goofish",
			"sender":    map[string]any{"uid": "10001@goofish"},
			"createAt":  int64(1700000002000),
			"content": map[string]any{
				"contentType": 101,
				"custom": map[string]any{
					"data": base64.StdEncoding.EncodeToString(sellerInner),
				},
			},
		},
	}, "10001")
	if sellerMsg == nil || sellerMsg.Direction != "out" || sellerMsg.Content != "在的，拍下自动发" {
		t.Fatalf("unexpected seller App IMPaas message: %+v", sellerMsg)
	}

	// 3. Withdraw message (msgStatus == 2 -> system)
	wdMsg := NormalizeIMPaasMessage(map[string]any{
		"msgStatus": 2,
		"message": map[string]any{
			"messageId": "msg-wd-1",
			"cid":       "88001@goofish",
			"sender":    map[string]any{"uid": "20002@goofish"},
			"createAt":  int64(1700000003000),
		},
	}, "10001")
	if wdMsg == nil || wdMsg.Direction != "system" || wdMsg.Content != "[撤回了一条消息]" {
		t.Fatalf("unexpected withdraw message: %+v", wdMsg)
	}

	// 4. MsgTips skipped
	tipSkip := NormalizeIMPaasMessage(map[string]any{
		"message": map[string]any{
			"messageId": "msg-tip-skip",
			"cid":       "88001@goofish",
			"extension": map[string]any{"extJson": `{"msgArg1":"MsgTips"}`},
		},
	}, "10001")
	if tipSkip != nil {
		t.Fatalf("expected MsgTips to be skipped, got %+v", tipSkip)
	}

	// 5. NormalizeIMPaasConversation skips bizType=3 and normalizes bizType=1
	sysConv := NormalizeIMPaasConversation(map[string]any{
		"singleChatUserConversation": map[string]any{
			"singleChatConversation": map[string]any{
				"cid":     "sys-999@goofish",
				"bizType": "3",
			},
		},
	}, "10001")
	if sysConv != nil {
		t.Fatalf("expected bizType=3 system feed to be skipped")
	}

	normConv := NormalizeIMPaasConversation(map[string]any{
		"singleChatUserConversation": map[string]any{
			"singleChatConversation": map[string]any{
				"cid":        "88001@goofish",
				"pairFirst":  "10001@goofish",
				"pairSecond": "20002@goofish",
				"bizType":    "1",
				"extension": map[string]any{
					"itemId":       "item-55",
					"itemSellerId": "10001",
				},
			},
			"redPoint":          2,
			"last_message_time": int64(1700000002000),
			"lastMessage": map[string]any{
				"message": map[string]any{
					"messageId": "msg-out-1",
					"cid":       "88001@goofish",
					"sender":    map[string]any{"uid": "10001@goofish"},
					"createAt":  int64(1700000002000),
					"content": map[string]any{
						"contentType": 101,
						"custom":      map[string]any{"data": base64.StdEncoding.EncodeToString(sellerInner)},
					},
					"extension": map[string]any{
						"reminderUrl": "fleamarket://order_detail?id=ORD-88001",
					},
				},
			},
		},
	}, "10001")
	if normConv == nil || normConv.ConversationID != "88001" || normConv.PeerID != "20002" || normConv.Role != "seller" || normConv.LastMessageDirection != "out" || normConv.OrderNo != "ORD-88001" {
		t.Fatalf("unexpected NormalizeIMPaasConversation: %+v", normConv)
	}
}

func TestUpsertChatConversationBackfillsOrderConversationID(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed an order with empty conversation_id
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, created_at, updated_at)
		VALUES (?, 'ORD-BACKFILL-1', 'item-77', '测试商品', 'buyer-77', '小明', '', 19.9, 1, 'paid', ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("seed order: %v", err)
	}

	err = UpsertChatConversation(ctx, store, accID, NormalizedSession{
		ConversationID:       "conv-backfill-77",
		PeerID:               "buyer-77",
		ItemID:               "item-77",
		OrderNo:              "ORD-BACKFILL-1",
		LastMessage:          "已付款",
		LastMessageDirection: "in",
	})
	if err != nil {
		t.Fatalf("UpsertChatConversation: %v", err)
	}

	var gotCID string
	_ = store.DB.QueryRowContext(ctx, `SELECT conversation_id FROM orders WHERE order_no = 'ORD-BACKFILL-1'`).Scan(&gotCID)
	if gotCID != "conv-backfill-77" {
		t.Fatalf("expected orders.conversation_id backfilled to conv-backfill-77, got %q", gotCID)
	}

	// Verify PeerNick & ItemTitle enriched from orders
	var gotNick, gotTitle, gotRole string
	_ = store.DB.QueryRowContext(ctx, `SELECT buyer_nick, item_title, role FROM chat_conversations WHERE conversation_id = 'conv-backfill-77'`).Scan(&gotNick, &gotTitle, &gotRole)
	if gotNick != "小明" || gotTitle != "测试商品" || gotRole != "seller" {
		t.Fatalf("unexpected enriched conversation: nick=%q title=%q role=%q", gotNick, gotTitle, gotRole)
	}
}

func TestExtractChatEvent_ReceiversAndEmptyTextOrder(t *testing.T) {
	ev := ExtractChatEvent(map[string]any{
		"body": map[string]any{
			"syncPushPackage": map[string]any{
				"data": []any{
					map[string]any{
						"1": map[string]any{
							"2":  "conv-123@goofish",
							"3":  "ext-123",
							"11": []any{"10001@goofish", "20002@goofish"},
							"10": map[string]any{
								"senderUserId": "10001@goofish",
								"reminderUrl":  "fleamarket://order_detail?id=ORD-EMPTY-TEXT",
							},
						},
					},
				},
			},
		},
	})
	if ev == nil {
		t.Fatalf("expected LiveChatEvent for empty-text order message")
	}
	if ev.Content != "[订单消息]" || ev.OrderID != "ORD-EMPTY-TEXT" || len(ev.Receivers) != 2 {
		t.Fatalf("unexpected LiveChatEvent: %+v", ev)
	}
}

func TestSyncAccountChats_LWPAndFailureState(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")

	innerJSON, _ := json.Marshal(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": "App端消息"},
	})
	innerB64 := base64.StdEncoding.EncodeToString(innerJSON)

	mtopSrv, wsSrv, _ := startMockLWPServer(t, func(lwp string, frame map[string]any) map[string]any {
		switch lwp {
		case "/r/Conversation/listNewestPagination":
			return map[string]any{
				"code": 200,
				"body": map[string]any{
					"userConvs": []any{
						map[string]any{
							"singleChatUserConversation": map[string]any{
								"singleChatConversation": map[string]any{
									"cid":        "conv-sync-1@goofish",
									"pairFirst":  "10001@goofish",
									"pairSecond": "20002@goofish",
									"bizType":    "1",
									"extension":  map[string]any{"itemSellerId": "10001"},
								},
								"last_message_time": int64(1700000005000),
							},
						},
					},
					"hasMore":    false,
					"nextCursor": int64(0),
				},
			}
		case "/r/MessageManager/listUserMessages":
			return map[string]any{
				"code": 200,
				"body": map[string]any{
					"userMessageModels": []any{
						map[string]any{
							"message": map[string]any{
								"messageId": "sync-m-1",
								"cid":       "conv-sync-1@goofish",
								"sender":    map[string]any{"uid": "10001@goofish"},
								"createAt":  int64(1700000005000),
								"content": map[string]any{
									"contentType": 101,
									"custom":      map[string]any{"data": innerB64},
								},
							},
						},
					},
					"hasMore":    false,
					"nextCursor": int64(0),
				},
			}
		default:
			return map[string]any{"code": 200, "body": map[string]any{}}
		}
	})

	mgr := NewConnectionManager(store, nil, nil)
	mgr.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	mgr.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	convs, msgs, err := SyncAccountChats(ctx, store, mgr, nil, accID, "incremental")
	if err != nil || convs != 1 || msgs != 1 {
		t.Fatalf("SyncAccountChats = (%d, %d, %v), want (1, 1, nil)", convs, msgs, err)
	}

	var status string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM chat_sync_states WHERE account_id = ?`, accID).Scan(&status)
	if status != "done" {
		t.Fatalf("expected chat_sync_states.status = done, got %q", status)
	}

	// Failure case: empty cookie must mark status = 'error', NEVER 'done'
	accBad := insertTestAccount(t, store, "10002", "")
	_, _, err = SyncAccountChats(ctx, store, mgr, nil, accBad, "incremental")
	if err == nil {
		t.Fatalf("expected error for empty cookie")
	}
	var badStatus, badErr string
	_ = store.DB.QueryRowContext(ctx, `SELECT status, error FROM chat_sync_states WHERE account_id = ?`, accBad).Scan(&badStatus, &badErr)
	if badStatus != "error" || badErr == "" {
		t.Fatalf("expected error state, got status=%q err=%q", badStatus, badErr)
	}
}
