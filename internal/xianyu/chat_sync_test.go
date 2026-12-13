package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestIMPaasProtocolAlignments(t *testing.T) {
	// 1. isValidPeerNick checks
	for _, bad := range []string{"", "   ", "12345678", "[123456]", "交易消息", "[买家已付款]", "[系统消息]", "超时未付款，系统关闭了订单"} {
		if isValidPeerNick(bad) {
			t.Fatalf("expected isValidPeerNick(%q) == false", bad)
		}
	}
	for _, good := range []string{"买家小王", "user_123", "[潮玩卖家]"} {
		if !isValidPeerNick(good) {
			t.Fatalf("expected isValidPeerNick(%q) == true", good)
		}
	}

	// 2. peerID == "0" filtered out
	if c := NormalizeIMPaasConversation(map[string]any{
		"singleChatUserConversation": map[string]any{
			"singleChatConversation": map[string]any{
				"cid":        "zero@goofish",
				"pairFirst":  "10001@goofish",
				"pairSecond": "0@goofish",
				"bizType":    "1",
			},
		},
	}, "10001"); c != nil {
		t.Fatalf("expected peerID=0 conversation to be filtered, got %+v", c)
	}

	// 3. JSON-encoded string extension + lastMessage.message.extension reminderTitle -> PeerNick
	conv := NormalizeIMPaasConversation(map[string]any{
		"singleChatUserConversation": map[string]any{
			"singleChatConversation": map[string]any{
				"cid":        "c-ext-str@goofish",
				"pairFirst":  "10001@goofish",
				"pairSecond": "20009@goofish",
				"bizType":    "1",
				"extension":  `{"itemId":"item-99","itemSellerId":"10001"}`,
			},
			"lastMessage": map[string]any{
				"message": map[string]any{
					"messageId": "m-summary-1",
					"cid":       "c-ext-str@goofish",
					"createAt":  int64(1700000010000),
					"content": map[string]any{
						"contentType": 101,
						"custom": map[string]any{
							"summary": "<b>[买家已付款]</b>",
						},
					},
					"extension": `{"senderUserId":"20009@goofish","reminderTitle":"靠谱买家A"}`,
				},
			},
		},
	}, "10001")
	if conv == nil {
		t.Fatalf("expected normalized conversation")
	}
	if conv.ItemID != "item-99" || conv.Role != "seller" || conv.PeerNick != "靠谱买家A" || conv.LastMessage != "[买家已付款]" {
		t.Fatalf("unexpected conv: %+v", conv)
	}

	// 4. NormalizeIMPaasMessage senderID fallback to extension.senderUserId and custom.summary fallback
	nm := NormalizeIMPaasMessage(map[string]any{
		"message": map[string]any{
			"messageId": "m-fallback-1",
			"cid":       "c-ext-str@goofish",
			"createAt":  int64(1700000011000),
			"content": map[string]any{
				"contentType": 101,
				"custom":      map[string]any{"summary": "卡片摘要内容"},
			},
			"extension": `{"senderUserId":"20009@goofish","reminderTitle":"靠谱买家A"}`,
		},
	}, "10001")
	if nm == nil || nm.SenderID != "20009" || nm.Content != "卡片摘要内容" {
		t.Fatalf("unexpected normalized message: %+v", nm)
	}

	// 5. FetchIMUserInfo v4.0 payload + spm_cnt + v1.0 fallback
	var gotV4SPM, gotV4Data, gotV1Data string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.URL.Query()
		apiName := q.Get("api")
		if apiName == IMUserQueryPCAPI {
			gotV4SPM = q.Get("spm_cnt")
			gotV4Data = r.FormValue("data")
			// Fail v4.0 to exercise v1.0 fallback
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"FAIL_SYS::fallback"},
				"data": map[string]any{},
			})
			return
		}
		if apiName == IMUserQueryBaseAPI {
			gotV1Data = r.FormValue("data")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"userInfo": map[string]any{
						"fishNick": "闲鱼昵称V1",
						"logo":     "https://img.example.com/a.jpg",
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}})
	}))
	t.Cleanup(srv.Close)

	nick, avatar := FetchIMUserInfo(context.Background(), "unb=10001; _m_h5_tk=tok_1", "sess-123", "20009", true, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if nick != "闲鱼昵称V1" || avatar != "https://img.example.com/a.jpg" {
		t.Fatalf("FetchIMUserInfo = (%q, %q), want (闲鱼昵称V1, https://img.example.com/a.jpg)", nick, avatar)
	}
	if gotV4SPM != "a21ybx.im.0.0" {
		t.Fatalf("expected spm_cnt=a21ybx.im.0.0, got %q", gotV4SPM)
	}
	if !strings.Contains(gotV4Data, `"sessionType":1`) || !strings.Contains(gotV4Data, `"type":0`) || !strings.Contains(gotV4Data, `"sessionId":"sess-123"`) {
		t.Fatalf("unexpected v4.0 data: %s", gotV4Data)
	}
	if !strings.Contains(gotV1Data, `"type":1`) || !strings.Contains(gotV1Data, `"userId":"20009"`) || !strings.Contains(gotV1Data, `"sessionId":"sess-123"`) {
		t.Fatalf("unexpected v1.0 fallback data: %s", gotV1Data)
	}
}

func TestV213_64BitIntPrecision_ExtractChatEvent(t *testing.T) {
	const wantOrderID = "3316615754123013598"
	rawFrame := `{
		"body": {
			"syncPushPackage": {
				"data": [{
					"1": {
						"2": "conv-64bit@goofish",
						"3": 9876543210987654321,
						"10": {
							"senderUserId": "20002@goofish",
							"reminderTitle": "买家测试",
							"reminderContent": "[买家已付款]",
							"orderId": 3316615754123013598
						}
					}
				}]
			}
		}
	}`
	ev := ExtractChatEvent(rawFrame)
	if ev == nil {
		t.Fatalf("expected LiveChatEvent")
	}
	if ev.OrderID != wantOrderID {
		t.Fatalf("OrderID = %q, want %q (64-bit precision lost!)", ev.OrderID, wantOrderID)
	}
	if ev.ExternalID != "9876543210987654321" {
		t.Fatalf("ExternalID = %q, want 9876543210987654321", ev.ExternalID)
	}
}

func TestV213_FetchIMUserInfo_IsOwnerFalse(t *testing.T) {
	var gotData string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Query().Get("api") == IMUserQueryPCAPI {
			gotData = r.FormValue("data")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"userInfo": map[string]any{
						"fishNick": "真实买家昵称",
						"logo":     "https://img.alicdn.com/buyer.jpg",
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}})
	}))
	t.Cleanup(srv.Close)

	nick, avatar := FetchIMUserInfo(context.Background(), "unb=10001; _m_h5_tk=tok_1", "sess-owner-test", "20009", false, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if nick != "真实买家昵称" || avatar != "https://img.alicdn.com/buyer.jpg" {
		t.Fatalf("FetchIMUserInfo = (%q, %q)", nick, avatar)
	}
	if !strings.Contains(gotData, `"isOwner":false`) {
		t.Fatalf("expected isOwner:false in pc.user.query request, got %s", gotData)
	}
}

func TestV213_CTAudioParsingAndUpsertUpgrade(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")

	// 1. Seed legacy tip row with [语音] and empty payload
	ins1, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "audio-msg-1",
		SessionID:  "conv-audio-1",
		SenderID:   "20002",
		Direction:  "system",
		Type:       "tip",
		Content:    "[语音]",
		Payload:    map[string]any{"transcript": "已有转写"},
	}, "sync")
	if err != nil || !ins1 {
		t.Fatalf("seed tip message failed: ins=%v err=%v", ins1, err)
	}

	// 2. Parse CTAudio = 3 from IMPaas message (duration in ms -> seconds)
	innerAudio, _ := json.Marshal(map[string]any{
		"contentType": CTAudio,
		"audio": map[string]any{
			"url":      "https://img.alicdn.com/voice/test.amr",
			"duration": 5400,
		},
	})
	nm := NormalizeIMPaasMessage(map[string]any{
		"message": map[string]any{
			"messageId": "audio-msg-1",
			"cid":       "conv-audio-1@goofish",
			"sender":    map[string]any{"uid": "20002@goofish"},
			"createAt":  int64(1700000020000),
			"content": map[string]any{
				"contentType": 101,
				"custom":      map[string]any{"data": base64.StdEncoding.EncodeToString(innerAudio)},
			},
		},
	}, "10001")
	if nm == nil {
		t.Fatalf("expected normalized audio message")
	}
	if nm.Type != "audio" || nm.Direction != "in" || nm.Content != "[语音]" {
		t.Fatalf("unexpected audio msg: %+v", nm)
	}
	if nm.Payload["audio_url"] != "https://img.alicdn.com/voice/test.amr" || nm.Payload["duration"] != 5 {
		t.Fatalf("unexpected audio payload: %+v", nm.Payload)
	}

	// 3. UpsertChatMessage upgrades tip -> audio and preserves existing transcript
	ins2, err := UpsertChatMessage(ctx, store, accID, *nm, "sync")
	if err != nil || ins2 {
		t.Fatalf("expected upgrade (inserted=false), got ins=%v err=%v", ins2, err)
	}
	var gotType, gotDir, gotPayload string
	if err := store.DB.QueryRowContext(ctx, `SELECT msg_type, direction, payload_json FROM messages WHERE account_id = ? AND external_id = 'audio-msg-1'`, accID).Scan(&gotType, &gotDir, &gotPayload); err != nil {
		t.Fatalf("query upgraded message: %v", err)
	}
	if gotType != "audio" || gotDir != "in" {
		t.Fatalf("expected upgraded audio/in, got %q/%q", gotType, gotDir)
	}
	if !strings.Contains(gotPayload, `"audio_url":"https://img.alicdn.com/voice/test.amr"`) || !strings.Contains(gotPayload, `"transcript":"已有转写"`) {
		t.Fatalf("expected payload to have audio_url and preserved transcript, got %s", gotPayload)
	}
}

func TestV213_RepairPollutedChatData(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	// Seed polluted rows: buyer_id = '-1', buyer_id = myUID, and valid buyer with seller nick + polluted avatar
	for _, row := range []struct {
		cid, bid, nick, avatar string
	}{
		{"c-neg", "-1", "系统", "https://img.alicdn.com/a.jpg"},
		{"c-self", "10001", "卖家自己", "https://img.alicdn.com/self.jpg"},
		{"c-valid", "20002", "卖家自己", "https://img.alicdn.com/self.jpg"},
		{"c-msg-nick", "20003", "你有一条新消息", "https://img.alicdn.com/self.jpg"},
	} {
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, buyer_nick, buyer_avatar, last_message, created_at, updated_at)
			VALUES (?, ?, 'seller', ?, ?, ?, 'hi', ?, ?)
		`, accID, row.cid, row.bid, row.nick, row.avatar, nowStr, nowStr)
		if err != nil {
			t.Fatalf("seed conv %s: %v", row.cid, err)
		}
	}

	RepairPollutedChatData(ctx, store, accID, "10001", "卖家自己")

	var cntBad int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_conversations WHERE account_id = ? AND conversation_id IN ('c-neg', 'c-self')`, accID).Scan(&cntBad)
	if cntBad != 0 {
		t.Fatalf("expected invalid buyer_id rows deleted, got %d remaining", cntBad)
	}

	var nick1, avatar1, nick2 string
	_ = store.DB.QueryRowContext(ctx, `SELECT buyer_nick, buyer_avatar FROM chat_conversations WHERE account_id = ? AND conversation_id = 'c-valid'`, accID).Scan(&nick1, &avatar1)
	_ = store.DB.QueryRowContext(ctx, `SELECT buyer_nick FROM chat_conversations WHERE account_id = ? AND conversation_id = 'c-msg-nick'`, accID).Scan(&nick2)
	if nick1 != "" || avatar1 != "" || nick2 != "" {
		t.Fatalf("expected polluted nicks and avatar cleared, got nick1=%q avatar1=%q nick2=%q", nick1, avatar1, nick2)
	}

	// Second call should NOT clear newly fetched valid avatar because one-time flag is set
	_, _ = store.DB.ExecContext(ctx, `UPDATE chat_conversations SET buyer_avatar = 'https://img.alicdn.com/new.jpg' WHERE account_id = ? AND conversation_id = 'c-valid'`, accID)
	RepairPollutedChatData(ctx, store, accID, "10001", "卖家自己")
	var avatarAfter string
	_ = store.DB.QueryRowContext(ctx, `SELECT buyer_avatar FROM chat_conversations WHERE account_id = ? AND conversation_id = 'c-valid'`, accID).Scan(&avatarAfter)
	if avatarAfter != "https://img.alicdn.com/new.jpg" {
		t.Fatalf("expected one-time avatar fix not to re-clear avatar, got %q", avatarAfter)
	}
}

func TestV214_LiveAndSyncDeduplication(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")

	// Case 1: Live WS push where bizTag.messageId differs from message["3"]
	ev := ExtractChatEvent(map[string]any{
		"body": map[string]any{
			"syncPushPackage": map[string]any{
				"data": []any{
					map[string]any{
						"1": map[string]any{
							"2": "conv-dedup-1@goofish",
							"3": "77001122334455@goofish",
							"5": int64(1700000100000),
							"10": map[string]any{
								"senderUserId":    "20002@goofish",
								"reminderTitle":   "买家A",
								"reminderContent": "老板在吗",
								"bizTag":          `{"messageId":"biz-9999"}`,
							},
						},
					},
				},
			},
		},
	})
	if ev == nil {
		t.Fatalf("expected LiveChatEvent")
	}
	if ev.ExternalID != "77001122334455" {
		t.Fatalf("expected canonical message['3'] first, got %q", ev.ExternalID)
	}
	if ev.TimestampMS != 1700000100000 {
		t.Fatalf("expected TimestampMS=1700000100000, got %d", ev.TimestampMS)
	}
	if len(ev.CandidateIDs) < 2 {
		t.Fatalf("expected at least 2 CandidateIDs, got %+v", ev.CandidateIDs)
	}

	evTime := MSToTime(ev.TimestampMS)
	ins1, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID:   ev.ExternalID,
		CandidateIDs: ev.CandidateIDs,
		SessionID:    ev.ConversationID,
		SenderID:     ev.SenderID,
		Direction:    "in",
		Content:      ev.Content,
		Type:         "text",
		CreatedAt:    evTime,
	}, "live")
	if err != nil || !ins1 {
		t.Fatalf("live upsert failed: ins=%v err=%v", ins1, err)
	}

	// Now ListUserMessages returns the same message with timestamp differing by 400ms
	innerText, _ := json.Marshal(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": "老板在吗"},
	})
	nm := NormalizeIMPaasMessage(map[string]any{
		"message": map[string]any{
			"messageId": "77001122334455",
			"cid":       "conv-dedup-1@goofish",
			"sender":    map[string]any{"uid": "20002@goofish"},
			"createAt":  int64(1700000100400),
			"content": map[string]any{
				"contentType": 101,
				"custom":      map[string]any{"data": base64.StdEncoding.EncodeToString(innerText)},
			},
		},
	}, "10001")
	if nm == nil {
		t.Fatalf("expected NormalizedMessage")
	}
	ins2, err := UpsertChatMessage(ctx, store, accID, *nm, "incremental")
	if err != nil || ins2 {
		t.Fatalf("expected sync upsert to deduplicate (ins=false), got ins=%v err=%v", ins2, err)
	}

	// Case 2: Live WS push with synthetic lwp-* ID and timestamp 400ms earlier than sync canonical ID
	tLive := time.UnixMilli(1700000200000).UTC()
	ins3, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "lwp-conv-dedup-1-20002-1700000200000",
		SessionID:  "conv-dedup-1",
		SenderID:   "20002",
		Direction:  "in",
		Content:    "能便宜点吗",
		Type:       "text",
		CreatedAt:  &tLive,
	}, "live")
	if err != nil || !ins3 {
		t.Fatalf("synthetic live insert failed: ins=%v err=%v", ins3, err)
	}

	tSync := time.UnixMilli(1700000200400).UTC()
	ins4, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "88001122334466",
		SessionID:  "conv-dedup-1",
		SenderID:   "20002",
		Direction:  "in",
		Content:    "能便宜点吗",
		Type:       "text",
		CreatedAt:  &tSync,
	}, "incremental")
	if err != nil || ins4 {
		t.Fatalf("expected 400ms cross-source dedup (ins=false), got ins=%v err=%v", ins4, err)
	}

	var total int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = 'conv-dedup-1'`, accID).Scan(&total)
	if total != 2 {
		t.Fatalf("expected 2 total deduplicated messages, got %d", total)
	}

	// Verify synthetic lwp-* external_id was upgraded to canonical 88001122334466
	var upgradedExtID string
	_ = store.DB.QueryRowContext(ctx, `SELECT external_id FROM messages WHERE account_id = ? AND content = '能便宜点吗'`, accID).Scan(&upgradedExtID)
	if upgradedExtID != "88001122334466" {
		t.Fatalf("expected upgraded canonical external_id 88001122334466, got %q", upgradedExtID)
	}
}

func TestV214_ManualSendAndEchoDeduplication(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")

	// Verify extractSentMessageID handles common LWP response shapes
	if got := extractSentMessageID(map[string]any{"messageId": "9001@goofish"}); got != "9001" {
		t.Fatalf("extractSentMessageID map messageId = %q, want 9001", got)
	}
	if got := extractSentMessageID(map[string]any{"1": "9002"}); got != "9002" {
		t.Fatalf("extractSentMessageID map 1 = %q, want 9002", got)
	}
	if got := extractSentMessageID([]any{map[string]any{"1": map[string]any{"messageId": "9003"}}}); got != "9003" {
		t.Fatalf("extractSentMessageID slice nested = %q, want 9003", got)
	}
	if got := extractSentMessageID(map[string]any{"messageId": "0"}); got != "" {
		t.Fatalf("extractSentMessageID sentinel 0 = %q, want empty", got)
	}

	// 1. Manual send persisted with manual-* fallback ID
	tManual := time.UnixMilli(1700000300000).UTC()
	ins1, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "manual-uuid-1234",
		SessionID:  "conv-echo-1",
		SenderID:   "me",
		Direction:  "out",
		Content:    "好的，马上发货",
		Type:       "text",
		CreatedAt:  &tManual,
	}, "manual")
	if err != nil || !ins1 {
		t.Fatalf("manual insert failed: ins=%v err=%v", ins1, err)
	}

	// 2. Live WS echo arrives 500ms later with canonical server ID
	tEcho := time.UnixMilli(1700000300500).UTC()
	ins2, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "555666777888",
		SessionID:  "conv-echo-1",
		SenderID:   "10001",
		Direction:  "out",
		Content:    "好的，马上发货",
		Type:       "text",
		CreatedAt:  &tEcho,
	}, "live")
	if err != nil || ins2 {
		t.Fatalf("expected live echo to dedup against manual-* (ins=false), got ins=%v err=%v", ins2, err)
	}

	// 3. Subsequent incremental sync arrives with same canonical server ID
	ins3, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "555666777888",
		SessionID:  "conv-echo-1",
		SenderID:   "10001",
		Direction:  "out",
		Content:    "好的，马上发货",
		Type:       "text",
		CreatedAt:  &tEcho,
	}, "incremental")
	if err != nil || ins3 {
		t.Fatalf("expected incremental sync to dedup (ins=false), got ins=%v err=%v", ins3, err)
	}

	var cnt int
	var extID string
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE account_id = ? AND conversation_id = 'conv-echo-1'`, accID).Scan(&cnt)
	_ = store.DB.QueryRowContext(ctx, `SELECT external_id FROM messages WHERE account_id = ? AND conversation_id = 'conv-echo-1'`, accID).Scan(&extID)
	if cnt != 1 || extID != "555666777888" {
		t.Fatalf("expected 1 row with canonical external_id 555666777888, got cnt=%d extID=%q", cnt, extID)
	}
}

func TestV214_DeduplicateChatMessages(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, buyer_nick, last_message, message_count, created_at, updated_at)
		VALUES (?, 'conv-clean-1', 'seller', '20002', '买家B', '你好', 99, ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("seed conversation: %v", err)
	}

	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	insertRaw := func(extID, dir, content, msgType, source, payload string, offset time.Duration) {
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO messages (account_id, external_id, conversation_id, sender_id, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, sender_nick, platform_version)
			VALUES (?, ?, 'conv-clean-1', '20002', '', '', ?, ?, 1, ?, ?, ?, ?, '', 0)
		`, accID, extID, dir, content, db.FormatUTCTime(base.Add(offset)), msgType, source, payload)
		if err != nil {
			t.Fatalf("insertRaw %s: %v", extID, err)
		}
	}

	// 1. Existing live + incremental duplicate pair (within 2s) -> should collapse to 1 (keeping canonical sync row)
	insertRaw("lwp-dup-1", "in", "在不在", "text", "live", "{}", 0)
	insertRaw("900001", "in", "在不在", "text", "incremental", `{"extra":"rich"}`, 1500*time.Millisecond)

	// 2. Existing fulfill-* + sync echo pair -> should collapse to 1, keeping fulfill-*
	insertRaw("fulfill-ord-1", "out", "卡密：ABCD-1234", "text", "auto", "{}", 20*time.Second)
	insertRaw("900002", "out", "卡密：ABCD-1234", "text", "sync", "{}", 22*time.Second)

	// 3. Two genuine separate buyer messages with same text 3s apart (both incremental, canonical IDs) -> keep BOTH
	insertRaw("900003", "in", "你好", "text", "incremental", "{}", 60*time.Second)
	insertRaw("900004", "in", "你好", "text", "incremental", "{}", 63*time.Second)

	deleted := DeduplicateChatMessages(ctx, store, accID)
	if deleted != 2 {
		t.Fatalf("expected 2 duplicates deleted, got %d", deleted)
	}

	var remaining []string
	rows, err := store.DB.QueryContext(ctx, `SELECT external_id FROM messages WHERE account_id = ? AND conversation_id = 'conv-clean-1' ORDER BY created_at ASC, id ASC`, accID)
	if err != nil {
		t.Fatalf("query remaining: %v", err)
	}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			remaining = append(remaining, id)
		}
	}
	_ = rows.Close()

	want := []string{"900001", "fulfill-ord-1", "900003", "900004"}
	if len(remaining) != len(want) {
		t.Fatalf("remaining = %v, want %v", remaining, want)
	}
	for i := range want {
		if remaining[i] != want[i] {
			t.Fatalf("remaining[%d] = %q, want %q (all=%v)", i, remaining[i], want[i], remaining)
		}
	}

	var msgCount int
	_ = store.DB.QueryRowContext(ctx, `SELECT message_count FROM chat_conversations WHERE account_id = ? AND conversation_id = 'conv-clean-1'`, accID).Scan(&msgCount)
	if msgCount != 4 {
		t.Fatalf("expected refreshed message_count=4, got %d", msgCount)
	}
}

func TestNormalizeIMPaasMessage_ReadAndRecallStatus(t *testing.T) {
	mkText := func(s string) string {
		b, _ := json.Marshal(map[string]any{"contentType": 1, "text": map[string]any{"text": s}})
		return base64.StdEncoding.EncodeToString(b)
	}

	// 1. Outbound message with unreadCount == 1 -> peer_read: false
	outUnread := NormalizeIMPaasMessage(map[string]any{
		"msgStatus": 1,
		"message": map[string]any{
			"messageId":            "m-out-unread",
			"cid":                  "88001@goofish",
			"sender":               map[string]any{"uid": "10001@goofish"},
			"createAt":             int64(1700000010000),
			"receiverCount":        1,
			"unreadCount":          1,
			"msgReadStatusSetting": 1,
			"content":              map[string]any{"contentType": 101, "custom": map[string]any{"data": mkText("你好")}},
		},
	}, "10001")
	if outUnread == nil || outUnread.Payload["peer_read"] != false {
		t.Fatalf("expected peer_read=false, got %+v", outUnread)
	}

	// 2. Outbound message with omitted unreadCount + msgReadStatusSetting == 1 -> peer_read: true
	outReadOmitted := NormalizeIMPaasMessage(map[string]any{
		"msgStatus": 1,
		"message": map[string]any{
			"messageId":            "m-out-read-omitted",
			"cid":                  "88001@goofish",
			"sender":               map[string]any{"uid": "10001@goofish"},
			"createAt":             int64(1700000011000),
			"receiverCount":        1,
			"msgReadStatusSetting": 1,
			"content":              map[string]any{"contentType": 101, "custom": map[string]any{"data": mkText("已看")}},
		},
	}, "10001")
	if outReadOmitted == nil || outReadOmitted.Payload["peer_read"] != true {
		t.Fatalf("expected peer_read=true when unreadCount omitted and msgReadStatusSetting=1, got %+v", outReadOmitted)
	}

	// 3. Inbound message readStatus == 2 -> self_read: true; readStatus == 0 -> self_read: false
	inRead := NormalizeIMPaasMessage(map[string]any{
		"msgStatus":  1,
		"readStatus": 2,
		"message": map[string]any{
			"messageId": "m-in-read",
			"cid":       "88001@goofish",
			"sender":    map[string]any{"uid": "20002@goofish"},
			"createAt":  int64(1700000012000),
			"content":   map[string]any{"contentType": 101, "custom": map[string]any{"data": mkText("收到")}},
		},
	}, "10001")
	if inRead == nil || inRead.Payload["self_read"] != true {
		t.Fatalf("expected self_read=true, got %+v", inRead)
	}
	inUnread := NormalizeIMPaasMessage(map[string]any{
		"msgStatus":  1,
		"readStatus": 0,
		"message": map[string]any{
			"messageId": "m-in-unread",
			"cid":       "88001@goofish",
			"sender":    map[string]any{"uid": "20002@goofish"},
			"createAt":  int64(1700000013000),
			"content":   map[string]any{"contentType": 101, "custom": map[string]any{"data": mkText("新消息")}},
		},
	}, "10001")
	if inUnread == nil || inUnread.Payload["self_read"] != false {
		t.Fatalf("expected self_read=false, got %+v", inUnread)
	}
}

func TestUpsertChatMessage_RecallPreservesOriginalContentAndMatchesSynthetic(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	t0 := time.Date(2026, 12, 5, 2, 19, 30, 0, time.UTC)

	// 1. Existing canonical outbound text message -> synced recall (msgStatus=2) preserves content & sets recalled=true
	if _, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "msg-recall-100",
		SessionID:  "conv-recall-1",
		SenderID:   "10001",
		Direction:  "out",
		Content:    "测试撤回原内容",
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &t0,
	}, "manual"); err != nil {
		t.Fatalf("insert original: %v", err)
	}

	recalled := NormalizeIMPaasMessage(map[string]any{
		"msgStatus": 2,
		"recallFeature": map[string]any{
			"operatorUid": "10001@goofish",
			"extension":   map[string]any{"textContent": "测试撤回原内容"},
		},
		"message": map[string]any{
			"messageId": "msg-recall-100",
			"cid":       "conv-recall-1@goofish",
			"sender":    map[string]any{"uid": "10001@goofish"},
			"createAt":  t0.UnixMilli(),
		},
	}, "10001")
	if recalled == nil {
		t.Fatalf("expected non-nil recalled NormalizedMessage")
	}
	if ins, err := UpsertChatMessage(ctx, store, accID, *recalled, "sync"); err != nil || ins {
		t.Fatalf("expected update (ins=false, err=nil), got ins=%v err=%v", ins, err)
	}

	var dir, msgType, content, payloadJSON string
	if err := store.DB.QueryRowContext(ctx, `SELECT direction, msg_type, content, payload_json FROM messages WHERE external_id = 'msg-recall-100'`).Scan(&dir, &msgType, &content, &payloadJSON); err != nil {
		t.Fatalf("query recalled row: %v", err)
	}
	if dir != "out" || msgType != "text" || content != "测试撤回原内容" || !strings.Contains(payloadJSON, `"recalled":true`) {
		t.Fatalf("unexpected recalled row: dir=%q type=%q content=%q payload=%s", dir, msgType, content, payloadJSON)
	}

	// 2. Synthetic manual-* row recalled before canonical ID synced -> matches ±10s without duplicating
	t1 := t0.Add(30 * time.Second)
	if _, err := UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "manual-temp-uuid",
		SessionID:  "conv-recall-1",
		SenderID:   "me",
		Direction:  "out",
		Content:    "手发消息撤回",
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &t1,
	}, "manual"); err != nil {
		t.Fatalf("insert synthetic manual: %v", err)
	}
	recalledSyn := NormalizeIMPaasMessage(map[string]any{
		"msgStatus": 2,
		"message": map[string]any{
			"messageId": "msg-recall-200",
			"cid":       "conv-recall-1@goofish",
			"sender":    map[string]any{"uid": "10001@goofish"},
			"createAt":  t1.Add(2 * time.Second).UnixMilli(),
		},
	}, "10001")
	if ins, err := UpsertChatMessage(ctx, store, accID, *recalledSyn, "sync"); err != nil || ins {
		t.Fatalf("expected synthetic recall match (ins=false, err=nil), got ins=%v err=%v", ins, err)
	}
	var cnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE conversation_id = 'conv-recall-1'`).Scan(&cnt)
	if cnt != 2 {
		t.Fatalf("expected 2 total rows (no duplicate withdraw row), got %d", cnt)
	}
	if err := store.DB.QueryRowContext(ctx, `SELECT external_id, content, payload_json FROM messages WHERE external_id = 'msg-recall-200'`).Scan(&msgType, &content, &payloadJSON); err != nil {
		t.Fatalf("expected synthetic row upgraded to msg-recall-200: %v", err)
	}
	if content != "手发消息撤回" || !strings.Contains(payloadJSON, `"recalled":true`) {
		t.Fatalf("unexpected upgraded synthetic row: content=%q payload=%s", content, payloadJSON)
	}
}

func TestExtractAndApplyWSStateEvents(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	t0 := time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	nowStr := db.FormatUTCTime(t1)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, buyer_nick, last_message, last_message_at, unread_count, message_count, created_at, updated_at)
		VALUES (?, 'conv-ws-state', 'seller', '20002', '买家S', '第二条', ?, 3, 2, ?, ?)
	`, accID, nowStr, nowStr, nowStr)

	_, _ = UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "fulfill-99",
		SessionID:  "conv-ws-state",
		SenderID:   "10001",
		Direction:  "out",
		Content:    "卡密内容",
		Type:       "text",
		Payload:    map[string]any{"peer_read": false, "server_msg_id": "srv-msg-1"},
		CreatedAt:  &t0,
	}, "auto")
	_, _ = UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "srv-msg-2",
		SessionID:  "conv-ws-state",
		SenderID:   "10001",
		Direction:  "out",
		Content:    "第二条",
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &t1,
	}, "manual")

	// 1. 40103 peer read receipt (single + list), 40104 recall, 40004 clearRedPoint
	readBytes, _ := json.Marshal(map[string]any{
		"1": "srv-msg-1",
		"2": 1,
		"3": 0,
		"4": "conv-ws-state@goofish",
		"6": t1.Add(5 * time.Second).UnixMilli(),
	})
	recallBytes, _ := json.Marshal(map[string]any{
		"1": "srv-msg-2",
		"2": "conv-ws-state@goofish",
		"4": "10001@goofish",
		"5": t1.Add(8 * time.Second).UnixMilli(),
		"6": "10001@goofish",
		"7": t1.UnixMilli(),
	})
	clearBytes, _ := json.Marshal(map[string]any{
		"1": "conv-ws-state@goofish",
		"3": "srv-msg-2",
		"4": t1.Add(9 * time.Second).UnixMilli(),
	})

	frame := map[string]any{
		"body": map[string]any{
			"syncPushPackage": map[string]any{
				"data": []any{
					map[string]any{"objectType": 40103, "bizType": 111, "data": base64.StdEncoding.EncodeToString(readBytes)},
					map[string]any{"objectType": 40104, "bizType": 111, "data": base64.StdEncoding.EncodeToString(recallBytes)},
					map[string]any{"objectType": 40004, "bizType": 111, "data": base64.StdEncoding.EncodeToString(clearBytes)},
				},
			},
		},
	}

	// ExtractChatEvent must ignore non-40000 state packages
	if ev := ExtractChatEvent(frame); ev != nil {
		t.Fatalf("expected ExtractChatEvent to ignore state frame, got %+v", ev)
	}

	stateEvents := ExtractWSStateEvents(frame)
	if len(stateEvents) != 3 {
		t.Fatalf("expected 3 state events, got %d: %+v", len(stateEvents), stateEvents)
	}
	ApplyWSStateEvents(ctx, store, accID, "10001", stateEvents)

	var p1, p2, content2, lastMsg string
	var unreadCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT payload_json FROM messages WHERE external_id = 'fulfill-99'`).Scan(&p1)
	_ = store.DB.QueryRowContext(ctx, `SELECT content, payload_json FROM messages WHERE external_id = 'srv-msg-2'`).Scan(&content2, &p2)
	_ = store.DB.QueryRowContext(ctx, `SELECT last_message, unread_count FROM chat_conversations WHERE conversation_id = 'conv-ws-state'`).Scan(&lastMsg, &unreadCnt)

	if !strings.Contains(p1, `"peer_read":true`) {
		t.Fatalf("expected fulfill-99 marked peer_read=true via server_msg_id, got %s", p1)
	}
	if content2 != "第二条" || !strings.Contains(p2, `"recalled":true`) {
		t.Fatalf("expected srv-msg-2 content preserved and recalled=true, got content=%q payload=%s", content2, p2)
	}
	if lastMsg != "[撤回了一条消息]" || unreadCnt != 0 {
		t.Fatalf("expected conversation last_message='[撤回了一条消息]' and unread_count=0, got %q %d", lastMsg, unreadCnt)
	}

	// Verify monotonic peer_read: stale peer_read=false sync must NOT downgrade peer_read=true
	_, _ = UpsertChatMessage(ctx, store, accID, NormalizedMessage{
		ExternalID: "fulfill-99",
		SessionID:  "conv-ws-state",
		SenderID:   "10001",
		Direction:  "out",
		Content:    "卡密内容",
		Type:       "text",
		Payload:    map[string]any{"peer_read": false},
		CreatedAt:  &t0,
	}, "live")
	_ = store.DB.QueryRowContext(ctx, `SELECT payload_json FROM messages WHERE external_id = 'fulfill-99'`).Scan(&p1)
	if !strings.Contains(p1, `"peer_read":true`) {
		t.Fatalf("expected monotonic peer_read=true preserved, got %s", p1)
	}
}
