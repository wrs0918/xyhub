package xianyu

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vmihailenco/msgpack/v5"

	"github.com/wrs0918/xyhub/internal/db"
)

func openTestStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func insertTestAccount(t *testing.T, store *db.Store, acctID, cookie string) int64 {
	t.Helper()
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.Exec(`
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, status, cookie_status, created_at, updated_at)
		VALUES (?, ?, ?, 'personal', 1, 'offline', 'valid', ?, ?)
	`, acctID, "测试号", cookie, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestGenerateSignAndCookieMerge(t *testing.T) {
	got := GenerateSign("1700000000000", "abc123", `{"a":1}`, "")
	sum := md5.Sum([]byte(`abc123&1700000000000&34839810&{"a":1}`))
	want := hex.EncodeToString(sum[:])
	if got != want {
		t.Fatalf("GenerateSign default appKey = %q, want %q", got, want)
	}

	gotVid := GenerateSign("1700000000000", "abc123", `{}`, VideoAppKey)
	sumVid := md5.Sum([]byte(`abc123&1700000000000&12574478&{}`))
	if gotVid != hex.EncodeToString(sumVid[:]) {
		t.Fatalf("GenerateSign video appKey mismatch")
	}

	merged := MergeCookieString("unb=12345; _m_h5_tk=old_111", map[string]string{
		"_m_h5_tk":     "new_222",
		"_m_h5_tk_enc": "encval",
	})
	parsed, err := ParseCookie(merged)
	if err != nil {
		t.Fatalf("ParseCookie: %v", err)
	}
	if parsed["unb"] != "12345" || parsed["_m_h5_tk"] != "new_222" || parsed["_m_h5_tk_enc"] != "encval" {
		t.Fatalf("unexpected merged cookies: %+v", parsed)
	}
	if ExtractAccountID(merged) != "12345" {
		t.Fatalf("ExtractAccountID = %q, want 12345", ExtractAccountID(merged))
	}
}

func TestMTOPCallTokenAutoRefreshAndCallback(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n == 1 {
			http.SetCookie(w, &http.Cookie{Name: "_m_h5_tk", Value: "fresh999_1700000000"})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"FAIL_SYS_TOKEN_EXOIRED::令牌过期"},
			})
			return
		}
		// Verify second attempt signed with fresh999
		ts := r.URL.Query().Get("t")
		gotSign := r.URL.Query().Get("sign")
		_ = r.ParseForm()
		rawData := r.FormValue("data")
		wantSign := GenerateSign(ts, "fresh999", rawData, DefaultAppKey)
		if gotSign != wantSign {
			t.Errorf("retry sign = %q, want %q", gotSign, wantSign)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::调用成功"},
			"data": map[string]any{"ok": true},
		})
	}))
	defer srv.Close()

	var updatedCookie string
	res := MTOPCall(context.Background(), "unb=10001; _m_h5_tk=stale000_1", "mtop.test.api", map[string]any{"k": "v"}, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		OnCookieUpdate: func(ctx context.Context, nc string) error {
			updatedCookie = nc
			return nil
		},
	})
	if !res.Success || !res.CookieUpdated {
		t.Fatalf("expected success with cookie update, got %+v", res)
	}
	if atomic.LoadInt32(&attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts)
	}
	if !strings.Contains(updatedCookie, "_m_h5_tk=fresh999_1700000000") {
		t.Fatalf("callback did not receive refreshed cookie: %q", updatedCookie)
	}
}

func TestIMLoginTokenPayloadContainsAppKeyAndDeviceID(t *testing.T) {
	var capturedData map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		_ = json.Unmarshal([]byte(r.FormValue("data")), &capturedData)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::调用成功"},
			"data": map[string]any{"accessToken": "tok_xyz"},
		})
	}))
	defer srv.Close()

	live, err := NewXianyuLive("10001", "unb=10001; _m_h5_tk=abc_1")
	if err != nil {
		t.Fatalf("NewXianyuLive: %v", err)
	}
	live.MTOPOpts = &MTOPOptions{BaseURL: srv.URL, HTTPClient: srv.Client()}

	tok, err := live.RefreshToken(context.Background())
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if tok != "tok_xyz" {
		t.Fatalf("token = %q, want tok_xyz", tok)
	}
	if capturedData["appKey"] != IMAppKey {
		t.Fatalf("data.appKey = %v, want %s", capturedData["appKey"], IMAppKey)
	}
	if capturedData["deviceId"] != live.DeviceID {
		t.Fatalf("data.deviceId = %v, want %s", capturedData["deviceId"], live.DeviceID)
	}
}

func TestItemStatusClassificationAndSyncDeleteGuard(t *testing.T) {
	// Auditing/violation items MUST NEVER classify as sold even when soldPrice is present
	cases := []struct {
		name   string
		card   map[string]any
		defSt  string
		source string
		want   string
	}{
		{"audit desc", map[string]any{"itemStatus": 1, "itemStatusDesc": "审核中"}, "online", "publish_items", "auditing"},
		{"violation", map[string]any{"itemStatus": 2, "auditDesc": "违规下架"}, "offline", "pulloff", "offline"},
		{"publish_items status 1 with soldPrice", map[string]any{"itemStatus": 1, "soldPrice": "39.90"}, "online", "publish_items", "auditing"},
		{"pulloff status 2 with soldPrice", map[string]any{"itemStatus": 2, "soldPrice": "39.90"}, "offline", "pulloff", "auditing"},
		{"labelDataVO auditing tag", map[string]any{
			"itemStatus": 0,
			"soldPrice":  "39.90",
			"itemLabelDataVO": map[string]any{
				"labelData": map[string]any{
					"r2": map[string]any{
						"tagList": []any{
							map[string]any{"data": map[string]any{"content": "审核中"}},
						},
					},
				},
			},
		}, "online", "publish_items", "auditing"},
		{"pulloff status -1 with soldPrice", map[string]any{"itemStatus": -1, "soldPrice": "2180.16"}, "offline", "pulloff", "offline"},
		{"pulloff itemStatusDesc offline", map[string]any{"itemStatus": 1, "soldPrice": "2180.16", "itemStatusDesc": "已下架"}, "offline", "pulloff", "offline"},
		{"xyh status 1 sold", map[string]any{"itemStatus": 1, "detailParams": map[string]any{"soldPrice": "70"}}, "online", "xyh", "sold"},
		{"normal online with soldPrice", map[string]any{"itemStatus": 0, "soldPrice": "29.90"}, "online", "xyh", "online"},
	}
	for _, tc := range cases {
		if got := ParseItemStatus(tc.card, tc.defSt, tc.source); got != tc.want {
			t.Errorf("%s: ParseItemStatus = %q, want %q", tc.name, got, tc.want)
		}
	}

	// Verify SyncAccountItems marks missing local items deleted ONLY on status=="all" && Complete==true
	store := openTestStore(t)
	acctDBID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, err := store.DB.Exec(`
		INSERT INTO platform_items (account_id, item_id, title, description, price_cny, quantity, status, synced_at, created_at, updated_at)
		VALUES (?, 'gone_item_1', '旧商品', '旧商品', 10.0, 1, 'online', ?, ?, ?)
	`, acctDBID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("seed platform_item: %v", err)
	}

	var sawPageSize int
	var failPulloff atomic.Bool
	failPulloff.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := r.URL.Query().Get("api")
		_ = r.ParseForm()
		var reqData map[string]any
		_ = json.Unmarshal([]byte(r.FormValue("data")), &reqData)
		switch api {
		case XYHItemListAPI:
			sawPageSize = asInt(reqData["pageSize"])
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"cardList": []any{
						map[string]any{"id": "keep_item_1", "title": "保留商品", "price": "19.9", "itemStatus": 0},
					},
					"nextPage": false,
				},
			})
		case UserPublishItemsAPI, DraftListAPI:
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{"cardList": []any{}, "nextPage": false}})
		case UserPulloffItemsAPI:
			if failPulloff.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"FAIL_BIZ_TEMP::临时失败"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{"cardList": []any{}, "nextPage": false}})
		}
	}))
	defer srv.Close()

	opts := &MTOPOptions{BaseURL: srv.URL, HTTPClient: srv.Client()}

	// Partial error -> must NOT delete gone_item_1
	syncRes, err := SyncAccountItems(context.Background(), store, nil, acctDBID, "all", 5, opts)
	if err != nil || !syncRes.OK {
		t.Fatalf("partial sync failed: %v %+v", err, syncRes)
	}
	if sawPageSize > MaxXYHPageSize {
		t.Fatalf("xyh pageSize = %d, exceeds hard cap %d", sawPageSize, MaxXYHPageSize)
	}
	if syncRes.Deleted != 0 {
		t.Fatalf("expected 0 deleted on partial sync, got %d", syncRes.Deleted)
	}

	// Complete sync -> must mark gone_item_1 as deleted
	failPulloff.Store(false)
	syncRes2, err := SyncAccountItems(context.Background(), store, nil, acctDBID, "all", 5, opts)
	if err != nil || !syncRes2.OK {
		t.Fatalf("complete sync failed: %v %+v", err, syncRes2)
	}
	if syncRes2.Deleted != 1 {
		t.Fatalf("expected 1 deleted on complete sync, got %d", syncRes2.Deleted)
	}
}

func TestDeleteAndDownshelfEndpoints(t *testing.T) {
	var called []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = append(called, r.URL.Query().Get("api")+":"+r.URL.Query().Get("v"))
		_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}})
	}))
	defer srv.Close()

	opts := &MTOPOptions{BaseURL: srv.URL, HTTPClient: srv.Client()}
	cookie := "unb=10001; _m_h5_tk=abc_1"

	if res := DeleteItem(context.Background(), cookie, "999", opts); !res.Success {
		t.Fatalf("DeleteItem failed: %+v", res)
	}
	if res := UnshelveItem(context.Background(), cookie, "999", opts); !res.Success {
		t.Fatalf("UnshelveItem failed: %+v", res)
	}
	if len(called) != 2 || called[0] != "com.taobao.idle.item.delete:1.1" || called[1] != "mtop.taobao.idle.item.downshelf:2.0" {
		t.Fatalf("unexpected API calls: %v", called)
	}
}

func TestMP4TkhdParserAndRSAEncryption(t *testing.T) {
	// Construct a minimal synthetic tkhd v0 box (width=1080, height=1920 in 16.16 fixed-point)
	buf := make([]byte, 100)
	binary.BigEndian.PutUint32(buf[0:4], 92)
	copy(buf[4:8], []byte("tkhd"))
	buf[8] = 0 // version 0
	binary.BigEndian.PutUint32(buf[84:88], 1080<<16)
	binary.BigEndian.PutUint32(buf[88:92], 1920<<16)

	w, h := ParseMP4Dimensions(buf)
	if w != 1080 || h != 1920 {
		t.Fatalf("ParseMP4Dimensions = (%d, %d), want (1080, 1920)", w, h)
	}

	// Construct minimal mvhd v0 box (timescale=1000, duration=5500 -> 5.5s)
	mvhd := make([]byte, 40)
	copy(mvhd[4:8], []byte("mvhd"))
	mvhd[8] = 0
	binary.BigEndian.PutUint32(mvhd[20:24], 1000)
	binary.BigEndian.PutUint32(mvhd[24:28], 5500)
	if dur := ParseMP4Duration(mvhd); dur != 5.5 {
		t.Fatalf("ParseMP4Duration = %v, want 5.5", dur)
	}

	// Test RSA PKCS1v15 encryption & round-trip decryption
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))

	payloadBytes := []byte("hello-xianyu-video")
	cipherB64, err := EncryptSecondUpload(pubPEM, payloadBytes, len(payloadBytes))
	if err != nil {
		t.Fatalf("EncryptSecondUpload: %v", err)
	}
	cipherRaw, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	plain, err := rsa.DecryptPKCS1v15(rand.Reader, priv, cipherRaw)
	if err != nil {
		t.Fatalf("rsa.DecryptPKCS1v15: %v", err)
	}
	sum := md5.Sum(payloadBytes)
	wantPlain := `{"md5":"` + strings.ToUpper(hex.EncodeToString(sum[:])) + `","fileSize":18}`
	if string(plain) != wantPlain {
		t.Fatalf("decrypted = %q, want %q", string(plain), wantPlain)
	}

	// Test pure-Go JPEG cover fallback when content is not a valid video
	coverBytes, cw, ch, err := ExtractOrGenerateVideoCover(context.Background(), []byte("not-a-video"), "clip.mp4", 640, 480)
	if err != nil {
		t.Fatalf("ExtractOrGenerateVideoCover: %v", err)
	}
	if cw != 640 || ch != 480 {
		t.Fatalf("cover dims = (%d,%d), want (640,480)", cw, ch)
	}
	if _, err := jpeg.Decode(bytes.NewReader(coverBytes)); err != nil {
		t.Fatalf("fallback cover is not valid JPEG: %v", err)
	}
}

func TestMsgPackChatDecodingAndMaskedUserIDRestoration(t *testing.T) {
	// 1. Live MsgPack frame decoding
	pkg := map[string]any{
		"1": map[string]any{
			"2": "987654321@goofish",
			"3": "msg_ext_001",
			"5": int64(1700000000000),
			"10": map[string]any{
				"senderUserId":    "2220001",
				"reminderTitle":   "买家小明",
				"reminderContent": "[买家已付款]",
				"reminderUrl":     "fleamarket://order_detail?id=2026120400001&itemId=888777",
			},
		},
	}
	mpBytes, err := msgpack.Marshal(pkg)
	if err != nil {
		t.Fatalf("msgpack.Marshal: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString(mpBytes)
	ev := ExtractChatEvent(map[string]any{
		"body": map[string]any{
			"syncPushPackage": map[string]any{
				"data": []any{b64},
			},
		},
	})
	if ev == nil {
		t.Fatalf("ExtractChatEvent returned nil")
	}
	if ev.ConversationID != "987654321" || ev.SenderID != "2220001" || ev.OrderID != "2026120400001" || ev.ItemID != "888777" || !ev.IsPaidEvent {
		t.Fatalf("unexpected LiveChatEvent: %+v", ev)
	}

	// 2. Session squadName_<ownerUid> item title + masked userId restoration in NormalizeMessage
	myIDs := map[string]bool{"1000009": true}
	sess := NormalizeSession(map[string]any{
		"session": map[string]any{
			"sessionId": "55555",
			"ownerInfo": map[string]any{"userId": "1000009", "fishNick": "我"},
			"userInfo":  map[string]any{"userId": "2000008", "fishNick": "买家A"},
			"attributeMap": map[string]any{
				"itemId":            "777888",
				"squadName_1000009": "正版月卡自动发货",
			},
		},
	}, myIDs)
	if sess == nil || sess.Role != "seller" || sess.ItemTitle != "正版月卡自动发货" {
		t.Fatalf("unexpected session: %+v", sess)
	}

	msg := NormalizeMessage(map[string]any{
		"version": 100,
		"extJson": `{"messageId":"m100"}`,
		"content": map[string]any{
			"contentType": CTText,
			"text":        map[string]any{"text": "请问有货吗"},
		},
		"senderInfo": map[string]any{"userId": "2***8", "fishNick": "买家A"},
		"sessionInfo": map[string]any{
			"sessionId": "55555",
			"ownerInfo": map[string]any{"userId": "1***9", "fishNick": "我"},
			"userInfo":  map[string]any{"userId": "2***8", "fishNick": "买家A"},
		},
	}, myIDs, "seller", "2000008")
	if msg == nil || msg.Direction != "in" || msg.SenderID != "2000008" {
		t.Fatalf("masked userId not restored properly: %+v", msg)
	}
}

func TestC2COrderHydrationAndHistoryNoAutoFulfillGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := r.URL.Query().Get("api")
		_ = r.ParseForm()
		var reqData map[string]any
		_ = json.Unmarshal([]byte(r.FormValue("data")), &reqData)
		switch api {
		case OrderListAPI:
			if reqData["orderIds"] == nil {
				// Personal C2C seller gets empty list without orderIds
				_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{"module": map[string]any{"items": []any{}}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"module": map[string]any{
						"items": []any{
							map[string]any{"orderId": "ORD_SELLER_1", "statusText": "等待卖家发货", "amount": "29.90", "seller": true},
							map[string]any{"orderId": "ORD_BUYER_2", "statusText": "等待卖家发货", "amount": "15.00", "seller": false},
						},
					},
				},
			})
		case OrderDetailAPI:
			tid := asString(reqData["tid"])
			if tid == "ORD_BUYER_2" {
				_ = json.NewEncoder(w).Encode(map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{"orderId": tid, "seller": false}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ret": []string{"SUCCESS::ok"},
				"data": map[string]any{
					"commonData": map[string]any{"orderId": tid, "orderStatus": "等待卖家发货", "createTime": "2026-12-04 10:00:00"},
					"components": []any{
						// Future uncompleted node with "交易成功" MUST be ignored!
						map[string]any{"completed": false, "title": "交易成功"},
					},
					"buyerInfoVO": map[string]any{"buyerId": "buyer_9", "userNick": "小明"},
					"itemVO":      map[string]any{"title": "虚拟卡密"},
				},
			})
		}
	}))
	defer srv.Close()

	opts := &MTOPOptions{BaseURL: srv.URL, HTTPClient: srv.Client()}
	hyd := HydrateOrdersByIDs(context.Background(), "unb=10001; _m_h5_tk=abc_1", []string{"ORD_SELLER_1", "ORD_BUYER_2"}, nil, true, opts)
	if !hyd.Success || len(hyd.Orders) != 1 || hyd.Orders[0].OrderNo != "ORD_SELLER_1" {
		t.Fatalf("unexpected hydration result: %+v", hyd)
	}
	if !hyd.Orders[0].CanShip || hyd.Orders[0].IsCompleted {
		t.Fatalf("future uncompleted node polluted status: %+v", hyd.Orders[0])
	}
	if len(hyd.SkippedBuyerNos) != 1 || hyd.SkippedBuyerNos[0] != "ORD_BUYER_2" {
		t.Fatalf("expected ORD_BUYER_2 to be skipped, got %v", hyd.SkippedBuyerNos)
	}

	// History sync redline: MUST NEVER trigger auto-fulfill
	store := openTestStore(t)
	acctDBID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")

	ordHist, autoHist, err := UpsertSyncedOrder(context.Background(), store, acctDBID, hyd.Orders[0], "history", true)
	if err != nil {
		t.Fatalf("UpsertSyncedOrder history: %v", err)
	}
	if !ordHist.IsHistory || autoHist {
		t.Fatalf("HISTORY SYNC REDLINE VIOLATED: isHistory=%v shouldAutoFulfill=%v", ordHist.IsHistory, autoHist)
	}

	// Live paid order CAN trigger auto-fulfill
	liveNode := hyd.Orders[0]
	liveNode.OrderNo = "ORD_LIVE_3"
	_, autoLive, err := UpsertSyncedOrder(context.Background(), store, acctDBID, liveNode, "live_ws", false)
	if err != nil {
		t.Fatalf("UpsertSyncedOrder live: %v", err)
	}
	if !autoLive {
		t.Fatalf("expected live paid order to allow auto-fulfill")
	}
}

func TestRiskGuardBreakerAndSafeItemTitleIgnore(t *testing.T) {
	store := openTestStore(t)
	acctDBID := insertTestAccount(t, store, "10001", "unb=10001; _m_h5_tk=abc_1")
	guard := NewRiskGuard(10*time.Millisecond, nil)

	// Successful response containing "风控" in item title MUST NOT trip the circuit breaker
	st := guard.InspectPlatformResultForRisk(context.Background(), store, acctDBID, map[string]any{
		"success": true,
		"items":   []any{map[string]any{"title": "防风控神器教程"}},
	})
	if st != "valid" {
		t.Fatalf("expected valid status for successful item with 风控 in title, got %q", st)
	}
	if open, _ := guard.IsCircuitOpen(acctDBID); open {
		t.Fatalf("circuit breaker MUST NOT open on successful item response")
	}

	// RGV587 error MUST open 15-minute circuit breaker
	st2 := guard.InspectPlatformResultForRisk(context.Background(), store, acctDBID, map[string]any{
		"success": false,
		"raw":     map[string]any{"ret": []string{"FAIL_SYS_USER_VALIDATE::RGV587"}},
	})
	if st2 != "risk_control" {
		t.Fatalf("expected risk_control, got %q", st2)
	}
	open, remain := guard.IsCircuitOpen(acctDBID)
	if !open || remain < 14*time.Minute {
		t.Fatalf("expected ~15m circuit breaker, got open=%v remain=%v", open, remain)
	}

	err := guard.EnforceAccountRateLimit(context.Background(), acctDBID, 10*time.Millisecond)
	var rcErr *RiskControlError
	if !errors.As(err, &rcErr) {
		t.Fatalf("expected RiskControlError while circuit open, got %v", err)
	}
}

func TestMarketPriceReferenceAndAmapSplit(t *testing.T) {
	ref := PriceReference([]float64{10, 20, 30})
	if ref.Median == nil || *ref.Median != 20.0 {
		t.Fatalf("median = %v, want 20", ref.Median)
	}
	if ref.Suggested == nil || *ref.Suggested != 19.6 {
		t.Fatalf("suggested = %v, want 19.6", ref.Suggested)
	}

	prov, city, area := splitDistrict("浙江省杭州市西湖区", "")
	if prov != "浙江省" || city != "杭州市" || area != "西湖区" {
		t.Fatalf("splitDistrict = (%q,%q,%q)", prov, city, area)
	}
	prov2, city2, area2 := splitDistrict("北京市朝阳区", "")
	if prov2 != "北京市" || city2 != "北京市" || area2 != "朝阳区" {
		t.Fatalf("splitDistrict muni = (%q,%q,%q)", prov2, city2, area2)
	}
}

func TestUnmarshalJSONPreserveIntsAndMTOPCall(t *testing.T) {
	const wantOrderID = "3316615754123013598"
	var m map[string]any
	if err := UnmarshalJSONPreserveInts([]byte(`{"orderId":3316615754123013598,"count":42,"price":19.9}`), &m); err != nil {
		t.Fatalf("UnmarshalJSONPreserveInts: %v", err)
	}
	if got := asString(m["orderId"]); got != wantOrderID {
		t.Fatalf("asString(orderId) = %q, want %q", got, wantOrderID)
	}
	if got := asInt64(m["orderId"]); got != 3316615754123013598 {
		t.Fatalf("asInt64(orderId) = %d, want 3316615754123013598", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ret":["SUCCESS::调用成功"],"data":{"orderId":3316615754123013598}}`))
	}))
	t.Cleanup(srv.Close)

	res := MTOPCall(context.Background(), "unb=10001; _m_h5_tk=tok_1", "mtop.test.order", map[string]any{}, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if !res.Success {
		t.Fatalf("MTOPCall failed: %+v", res)
	}
	if got := asString(res.InnerData()["orderId"]); got != wantOrderID {
		t.Fatalf("MTOPCall orderId = %q, want %q", got, wantOrderID)
	}
}

func TestPublishItemPersonalClampAndMultiInventoryRetry(t *testing.T) {
	// Write a minimal valid 1x1 PNG to temp dir
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	tmpDir := t.TempDir()
	imgFile := tmpDir + "/cover.png"
	if err := os.WriteFile(imgFile, pngBytes, 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}

	// Case 1: Personal seller (isFishShop=false) with Quantity=10 must clamp to "1"
	var personalSeenQty any
	personalClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Host, "stream-upload.goofish.com") {
				_, _ = rec.WriteString(`{"success":true,"object":{"url":"https://img.goofish.com/a.png","pix":"800x800"}}`)
				return rec.Result(), nil
			}
			apiName := r.URL.Query().Get("api")
			_ = r.ParseForm()
			switch apiName {
			case CategoryRecommendAPI:
				_, _ = rec.WriteString(`{"ret":["SUCCESS::ok"],"data":{"categoryPredictResult":{"catId":"50023904","catName":"虚拟商品","channelCatId":"50023904"}}}`)
			case PersonalPublishAPI:
				var payload map[string]any
				_ = json.Unmarshal([]byte(r.FormValue("data")), &payload)
				personalSeenQty = payload["quantity"]
				_, _ = rec.WriteString(`{"ret":["SUCCESS::ok"],"data":{"itemId":"9988776655"}}`)
			default:
				_, _ = rec.WriteString(`{"ret":["SUCCESS::ok"],"data":{}}`)
			}
			return rec.Result(), nil
		}),
	}
	isPersonal := false
	pubRes := PublishItem(context.Background(), "unb=10001; _m_h5_tk=tok_1", PublishInput{
		Title:       "测试个人号发品",
		Description: "测试描述",
		PriceCNY:    19.9,
		Quantity:    10,
		CategoryID:  "50023904",
		ImagePaths:  []string{imgFile},
		FishShop:    &isPersonal,
	}, &MTOPOptions{
		BaseURL:    "https://mtop.test.local",
		HTTPClient: personalClient,
	})
	if !pubRes.Success || pubRes.ItemID != "9988776655" {
		t.Fatalf("personal PublishItem failed: %+v", pubRes)
	}
	if fmt.Sprint(personalSeenQty) != "1" {
		t.Fatalf("personal publish quantity = %v, want 1", personalSeenQty)
	}
	if pubRes.EffectiveQuantity != 1 || !pubRes.QuantityAdjusted {
		t.Fatalf("expected EffectiveQuantity=1 & QuantityAdjusted=true, got %+v", pubRes)
	}

	// Case 2: Backend fish-shop returns MULTI_INVENTORY_ITEM_CAN_NOT_PUBLISH -> automatic retry with quantity=1
	var backendCalls int
	var backendQtys []float64
	fishShopClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Host, "stream-upload.goofish.com") {
				_, _ = rec.WriteString(`{"success":true,"object":{"url":"https://img.goofish.com/b.png","pix":"800x800"}}`)
				return rec.Result(), nil
			}
			apiName := r.URL.Query().Get("api")
			_ = r.ParseForm()
			switch apiName {
			case CategoryRecommendAPI:
				_, _ = rec.WriteString(`{"ret":["SUCCESS::ok"],"data":{"categoryPredictResult":{"catId":"50023904","catName":"虚拟商品","channelCatId":"50023904"}}}`)
			case BackendPublishAPI:
				backendCalls++
				var outer map[string]any
				_ = json.Unmarshal([]byte(r.FormValue("data")), &outer)
				var inner map[string]any
				if raw, ok := outer["inputJson"].(string); ok {
					_ = json.Unmarshal([]byte(raw), &inner)
				}
				if q, ok := inner["quantity"].(float64); ok {
					backendQtys = append(backendQtys, q)
				}
				if backendCalls == 1 {
					_, _ = rec.WriteString(`{"ret":["FAIL_BIZ_ITEM_ERROR_MULTI_INVENTORY_ITEM_CAN_NOT_PUBLISH::亲，您不能发布多库存宝贝哦"],"data":{}}`)
				} else {
					_, _ = rec.WriteString(`{"ret":["SUCCESS::ok"],"data":{"itemId":"1122334455"}}`)
				}
			default:
				_, _ = rec.WriteString(`{"ret":["SUCCESS::ok"],"data":{}}`)
			}
			return rec.Result(), nil
		}),
	}
	isFish := true
	pubRes2 := PublishItem(context.Background(), "unb=10002; _m_h5_tk=tok_2", PublishInput{
		Title:       "测试多库存自动降级",
		Description: "测试描述",
		PriceCNY:    29.9,
		Quantity:    5,
		CategoryID:  "50023904",
		ImagePaths:  []string{imgFile},
		FishShop:    &isFish,
	}, &MTOPOptions{
		BaseURL:    "https://mtop.test.local",
		HTTPClient: fishShopClient,
	})
	if !pubRes2.Success || pubRes2.ItemID != "1122334455" {
		t.Fatalf("fish-shop fallback PublishItem failed: %+v", pubRes2)
	}
	if backendCalls != 2 || len(backendQtys) != 2 || backendQtys[0] != 5 || backendQtys[1] != 1 {
		t.Fatalf("expected 2 backend calls with qtys [5, 1], got calls=%d qtys=%v", backendCalls, backendQtys)
	}
	if pubRes2.EffectiveQuantity != 1 || !pubRes2.QuantityAdjusted {
		t.Fatalf("expected fallback EffectiveQuantity=1 & QuantityAdjusted=true, got %+v", pubRes2)
	}
}
