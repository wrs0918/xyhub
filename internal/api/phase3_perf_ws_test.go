package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/vmihailenco/msgpack/v5"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func buildLiveLWPChatPushFrame(cid, senderUID, msgID, text, reminder string) map[string]any {
	inner, _ := json.Marshal(map[string]any{
		"contentType": 1,
		"text":        map[string]any{"text": text},
	})
	encoded := base64.StdEncoding.EncodeToString(inner)
	remContent := reminder
	if remContent == "" {
		remContent = text
	}
	pkg := map[string]any{
		"1": map[string]any{
			"2": cid + "@goofish",
			"3": msgID,
			"5": time.Now().UnixMilli(),
			"6": map[string]any{
				"1": 101,
				"6": map[string]any{
					"3": map[string]any{
						"5": encoded,
					},
				},
			},
			"10": map[string]any{
				"senderUserId":    senderUID,
				"reminderTitle":   "测试买家",
				"reminderContent": remContent,
			},
		},
	}
	mpBytes, _ := msgpack.Marshal(pkg)
	b64 := base64.StdEncoding.EncodeToString(mpBytes)
	return map[string]any{
		"lwp":     "/s/sync",
		"headers": map[string]any{"mid": "srv-" + msgID},
		"body": map[string]any{
			"syncPushPackage": map[string]any{
				"data": []any{
					map[string]any{
						"objectType": 40000,
						"data":       b64,
					},
				},
			},
		},
	}
}

func TestLiveWS_AutoReplyAndPaidOrderAutoFulfill_NoDeadlockAndSSEInvalidation(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := db.Open(ctx, filepath.Join(tmpDir, "live_ws_e2e.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "message_jitter_enabled", "false")
	nowStr := db.FormatUTCTime(db.NowUTC())

	var (
		sentMu         sync.Mutex
		sentTexts      []string
		consignCalls   atomic.Int32
		activeWSConnMu sync.Mutex
		activeWSConn   *websocket.Conn
	)

	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("api") {
		case xianyu.IMTokenAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{"accessToken": "live_token"},
			})
		case xianyu.OrderDetailAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"commonData": map[string]any{
						"orderId":        "3316615754123019999",
						"orderStatus":    "等待卖家发货",
						"itemId":         "item-live-99",
						"sessionId":      "conv-live-99",
						"paySuccessTime": "2026-12-07 12:00:00",
						"seller":         true,
					},
					"buyerInfoVO": map[string]any{
						"buyerId":  "88001",
						"userNick": "测试买家",
					},
					"itemVO": map[string]any{
						"title":   "自动发货卡密测试",
						"skuText": "标准版",
					},
					"priceVO": map[string]any{
						"totalPrice": "19.90",
						"buyNum":     1,
					},
				},
			})
		case xianyu.ConsignDummyAPI:
			consignCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret":  []string{"SUCCESS::ok"},
				"data": map[string]any{},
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
		activeWSConnMu.Lock()
		activeWSConn = conn
		activeWSConnMu.Unlock()
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "bye") }()

		for {
			_, data, rErr := conn.Read(r.Context())
			if rErr != nil {
				return
			}
			var msg map[string]any
			if xianyu.UnmarshalJSONPreserveInts(data, &msg) != nil {
				continue
			}
			lwp, _ := msg["lwp"].(string)
			headers, _ := msg["headers"].(map[string]any)
			mid, _ := headers["mid"].(string)
			if lwp == "" || lwp == "/!" {
				continue
			}
			resp := map[string]any{
				"code":    200,
				"headers": map[string]any{"mid": mid},
				"body":    map[string]any{},
			}
			if lwp == "/r/MessageSend/sendByReceiverScope" {
				if bodySlice, ok := msg["body"].([]any); ok && len(bodySlice) > 0 {
					if m0, ok := bodySlice[0].(map[string]any); ok {
						if content, ok := m0["content"].(map[string]any); ok {
							if custom, ok := content["custom"].(map[string]any); ok {
								if b64, ok := custom["data"].(string); ok {
									if dec, dErr := base64.StdEncoding.DecodeString(b64); dErr == nil {
										sentMu.Lock()
										sentTexts = append(sentTexts, string(dec))
										sentMu.Unlock()
									}
								}
							}
						}
					}
				}
				resp["body"] = map[string]any{"messageId": "srv-sent-" + mid}
			}
			raw, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
		}
	}))
	t.Cleanup(wsSrv.Close)

	resAcc, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, ws_connected, status, cookie_status, auto_reply, auto_delivery, created_at, updated_at)
		VALUES ('10001', '测试店铺', 'unb=10001; _m_h5_tk=tok_1', 'personal', 1, 1, 'online', 'valid', 1, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := resAcc.LastInsertId()

	resProd, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-LIVE-99', '自动发卡商品', 19.90, 'stock', '您的激活码：{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := resProd.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at)
		VALUES (?, ?, 'item-live-99', '自动发货卡密测试', 19.90, 'online', ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, created_at)
		VALUES (?, 'KEY-LIVE-SECRET-888', 'hash888', ?)
	`, prodID, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO reply_rules (name, keyword, match_type, reply_text, enabled, created_at, updated_at)
		VALUES ('秒回规则', '还在吗', 'contains', '在的亲，24小时自动秒发！', 1, ?, ?)
	`, nowStr, nowStr)
	// Pre-seed conversation carrying order_no so even a payment reminder frame without embedded orderId resolves order_no!
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, order_no, created_at, updated_at)
		VALUES (?, 'conv-live-99', 'seller', '88001', '3316615754123019999', ?, ?)
	`, accID, nowStr, nowStr)

	connMgr := xianyu.NewConnectionManager(store, nil, nil)
	connMgr.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	connMgr.MTOPOpts = &xianyu.MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	cfg := &config.Settings{
		DataDir:           tmpDir,
		UploadsDir:        filepath.Join(tmpDir, "uploads"),
		APIToken:          "test-token-live-ws",
		AutomationEnabled: true,
	}
	srv := NewServer(cfg, store, &Options{ConnMgr: connMgr})
	srv.FulfillSvc.ConfirmShipment = func(cctx context.Context, account *db.Account, orderNo string) error {
		r := xianyu.ConfirmVirtualShipment(cctx, account.Cookie, orderNo, connMgr.MTOPOpts)
		if !r.Success {
			t.Errorf("ConfirmVirtualShipment failed: %s", r.Message)
		}
		return nil
	}
	connMgr.SetOnMessage(srv.HandleLiveWSFrame)
	if err := connMgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	t.Cleanup(func() { connMgr.StopAll(context.Background()) })

	deadline := time.Now().Add(3 * time.Second)
	for !connMgr.IsConnected(accID) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !connMgr.IsConnected(accID) {
		t.Fatalf("expected live WS to connect")
	}

	sseCh, sseUnsub := srv.sseHub.Subscribe()
	defer sseUnsub()

	pushWS := func(frame map[string]any) {
		activeWSConnMu.Lock()
		c := activeWSConn
		activeWSConnMu.Unlock()
		if c == nil {
			t.Fatalf("no active server WS conn")
		}
		raw, _ := json.Marshal(frame)
		if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatalf("push WS frame: %v", err)
		}
	}

	// Prime dashboard readCache before live WS events arrive
	handler := srv.Router()
	primeReq := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	primeReq.Header.Set("Authorization", "Bearer test-token-live-ws")
	primeRec := httptest.NewRecorder()
	handler.ServeHTTP(primeRec, primeReq)
	if primeRec.Code != http.StatusOK {
		t.Fatalf("prime dashboard status=%d", primeRec.Code)
	}

	// 1. Live buyer inquiry -> keyword auto-reply via SendTextWithID -> CallLWP over same WS (must NOT deadlock!)
	startReply := time.Now()
	pushWS(buildLiveLWPChatPushFrame("conv-live-99", "88001", "m-inq-1", "老板还在吗？", ""))

	autoReplied := false
	for time.Since(startReply) < 500*time.Millisecond {
		sentMu.Lock()
		for _, s := range sentTexts {
			if strings.Contains(s, "24小时自动秒发") {
				autoReplied = true
			}
		}
		sentMu.Unlock()
		if autoReplied {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !autoReplied {
		t.Fatalf("live WS auto-reply did not complete within 500ms (self-deadlock regression!)")
	}

	// 2. Live payment push frame WITHOUT embedded orderId -> resolves order_no from chat_conversations,
	// hydrates order.detail, delivers stock card over live WS, confirms MTOP shipment, emits SSE & invalidates readCache!
	pushWS(buildLiveLWPChatPushFrame("conv-live-99", "88001", "m-paid-1", "[买家已付款，请尽快发货]", "[买家已付款]"))

	seenFulfillSSE := false
	waitSSE := time.NewTimer(3 * time.Second)
	defer waitSSE.Stop()
	for !seenFulfillSSE {
		select {
		case ev := <-sseCh:
			if ev.Type == "fulfillment.updated" && strings.Contains(string(ev.Data), `"delivered"`) {
				seenFulfillSSE = true
			}
		case <-waitSSE.C:
			t.Fatalf("timed out waiting for SSE fulfillment.updated delivered event")
		}
	}

	if consignCalls.Load() != 1 {
		t.Fatalf("expected 1 ConfirmVirtualShipment call, got %d", consignCalls.Load())
	}
	sentMu.Lock()
	deliveredIM := false
	for _, s := range sentTexts {
		if strings.Contains(s, "KEY-LIVE-SECRET-888") {
			deliveredIM = true
		}
	}
	sentMu.Unlock()
	if !deliveredIM {
		t.Fatalf("expected stock card KEY-LIVE-SECRET-888 delivered over live WS")
	}

	// Dashboard readCache MUST be invalidated immediately upon fulfillment SSE so orders_total=1 is returned without 2s lag!
	dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	dashReq.Header.Set("Authorization", "Bearer test-token-live-ws")
	dashRec := httptest.NewRecorder()
	handler.ServeHTTP(dashRec, dashReq)
	if !strings.Contains(dashRec.Body.String(), `"orders_total":1`) {
		t.Fatalf("expected dashboard cache invalidated immediately after live WS fulfillment, got: %s", dashRec.Body.String())
	}
}

func TestProductTestDelivery_ExpandsAllTemplateMetadataPlaceholders(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := db.Open(ctx, filepath.Join(tmpDir, "test_deliv_preview.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	nowStr := db.FormatUTCTime(db.NowUTC())
	resProd, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-PRO-30D', 'Pro会员30天激活码', 29.90, 'stock', '商品：{{product_name}} / {{item_title}} ({{sku_code}}) 金额：¥{{amount_cny}} 订单：{{order_no}} 卡密：{{content}}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := resProd.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, created_at)
		VALUES (?, 'ABCDEF123456', 'h1', ?)
	`, prodID, nowStr)

	srv := NewServer(&config.Settings{
		DataDir:    tmpDir,
		UploadsDir: filepath.Join(tmpDir, "uploads"),
		APIToken:   "tok-preview",
	}, store, nil)
	handler := srv.Router()

	req := httptest.NewRequest(http.MethodPost, "/api/products/1/test-delivery", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer tok-preview")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	sample, _ := resp["sample_content"].(string)
	for _, want := range []string{"Pro会员30天激活码", "SKU-PRO-30D", "¥29.90", "DRYRUN-ORDER-001", "ABC****456"} {
		if !strings.Contains(sample, want) {
			t.Fatalf("expected sample_content to contain %q, got %q", want, sample)
		}
	}
	if strings.Contains(sample, "{{") {
		t.Fatalf("expected zero unexpanded {{...}} placeholders in sample_content, got %q", sample)
	}
}
