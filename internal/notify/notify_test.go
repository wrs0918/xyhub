package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/wrs0918/xyhub/internal/db"
)

func TestSendWeComAIBot_SuccessAndRedaction(t *testing.T) {
	var receivedSubscribe, receivedSend map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "ok")

		ctx := r.Context()
		// 1. Expect aibot_subscribe
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(data, &receivedSubscribe)
		reqID := receivedSubscribe["headers"].(map[string]any)["req_id"].(string)
		resp, _ := json.Marshal(map[string]any{
			"headers": map[string]any{"req_id": reqID},
			"errcode": 0,
		})
		_ = conn.Write(ctx, websocket.MessageText, resp)

		// 2. Expect aibot_send_msg
		_, data, err = conn.Read(ctx)
		if err != nil {
			return
		}
		_ = json.Unmarshal(data, &receivedSend)
		msgReqID := receivedSend["headers"].(map[string]any)["req_id"].(string)
		msgResp, _ := json.Marshal(map[string]any{
			"headers": map[string]any{"req_id": msgReqID},
			"body":    map[string]any{"errcode": 0},
		})
		_ = conn.Write(ctx, websocket.MessageText, msgResp)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ok, msg := SendWeComAIBot(context.Background(), WeComConfig{
		BotID:   "bot-123",
		Secret:  "super-secret-wecom-token",
		ChatIDs: []string{"user:alice"},
		WSURL:   wsURL,
	}, "**订单告警**")

	if !ok {
		t.Fatalf("expected ok=true, got false: %s", msg)
	}
	if receivedSubscribe["cmd"] != "aibot_subscribe" {
		t.Fatalf("unexpected subscribe cmd: %v", receivedSubscribe["cmd"])
	}
	body := receivedSend["body"].(map[string]any)
	if body["chatid"] != "alice" || int(body["chat_type"].(float64)) != 1 {
		t.Fatalf("unexpected chat target: %+v", body)
	}
}

func TestSendWeComAIBot_SubscribeErrorRedactsSecret(t *testing.T) {
	secret := "wecom-secret-99999"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "err")

		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var frame map[string]any
		_ = json.Unmarshal(data, &frame)
		reqID := frame["headers"].(map[string]any)["req_id"].(string)
		resp, _ := json.Marshal(map[string]any{
			"headers": map[string]any{"req_id": reqID},
			"errcode": 40001,
			"errmsg":  "invalid secret " + secret,
		})
		_ = conn.Write(r.Context(), websocket.MessageText, resp)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ok, msg := SendWeComAIBot(context.Background(), WeComConfig{
		BotID:   "bot-1",
		Secret:  secret,
		ChatIDs: []string{"group:g1"},
		WSURL:   wsURL,
	}, "hello")
	if ok {
		t.Fatalf("expected failure")
	}
	if strings.Contains(msg, secret) {
		t.Fatalf("secret leaked in error message: %s", msg)
	}
}

func TestSendGenericWebhook_AndServiceSettings(t *testing.T) {
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "notify_webhook_url", srv.URL)
	_ = store.SetSetting(ctx, "notify_events", `["order_refund","watchdog_oos"]`)

	svc := NewService(store)
	svc.HTTPClient = srv.Client()
	svc.AllowPrivate = true

	// Filtered event without force should skip
	ok, msg := svc.Send(ctx, "other_event", "Title", "**Body**", false)
	if ok {
		t.Fatalf("expected filtered event to be skipped, got ok: %s", msg)
	}

	// Allowed event should send
	ok, msg = svc.Send(ctx, "watchdog_oos", "断货告警", "**SKU断货**", false)
	if !ok {
		t.Fatalf("expected webhook success, got: %s", msg)
	}
	if gotPayload["event"] != "watchdog_oos" || gotPayload["title"] != "断货告警" {
		t.Fatalf("unexpected webhook payload: %+v", gotPayload)
	}

	// Alias compatibility: legacy "order_failed" allows runtime "fulfillment_failed"
	_ = store.SetSetting(ctx, "notify_events", `["order_failed"]`)
	ok, msg = svc.Send(ctx, "fulfillment_failed", "发货失败", "测试内容", false)
	if !ok {
		t.Fatalf("expected fulfillment_failed allowed by order_failed alias, got: %s", msg)
	}

	// SSRF guard blocks loopback when allowPrivate=false
	ok, msg = SendGenericWebhook(ctx, nil, "http://127.0.0.1:8080/hook", "test", "t", "m", false)
	if ok || !strings.Contains(msg, "拒绝") {
		t.Fatalf("expected SSRF block for 127.0.0.1, got ok=%v msg=%s", ok, msg)
	}
}

func TestBuildWebhookPayload_Providers(t *testing.T) {
	feishu := BuildWebhookPayload("https://open.feishu.cn/open-apis/bot/v2/hook/abc", "evt", "标题", "**正文**")
	if feishu["msg_type"] != "text" {
		t.Fatalf("expected feishu text payload, got %+v", feishu)
	}
	ding := BuildWebhookPayload("https://oapi.dingtalk.com/robot/send?access_token=1", "evt", "标题", "**正文**")
	if ding["msgtype"] != "markdown" {
		t.Fatalf("expected dingtalk markdown payload, got %+v", ding)
	}
	bark := BuildWebhookPayload("https://api.day.app/key/", "evt", "标题", "**正文**")
	if bark["title"] != "标题" || bark["body"] != "正文" {
		t.Fatalf("expected bark payload, got %+v", bark)
	}
	wecom := BuildWebhookPayload("https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=1", "evt", "标题", "**正文**")
	if wecom["msgtype"] != "markdown" {
		t.Fatalf("expected wecom payload, got %+v", wecom)
	}

	// PushPlus
	pp := BuildWebhookPayload("https://www.pushplus.plus/send?token=pp-tok-123", "account_risk", "账号告警", "**掉线了**")
	if pp["token"] != "pp-tok-123" || pp["title"] != "账号告警" || pp["content"] != "**掉线了**" || pp["template"] != "markdown" {
		t.Fatalf("unexpected pushplus payload: %+v", pp)
	}

	// ServerChan
	sc := BuildWebhookPayload("https://sctapi.ftqq.com/SCT12345.send", "account_risk", "账号告警", "**掉线了**")
	if sc["title"] != "账号告警" || sc["desp"] != "**掉线了**" {
		t.Fatalf("unexpected serverchan payload: %+v", sc)
	}

	// Telegram
	tg := BuildWebhookPayload("https://api.telegram.org/bot123:abc/sendMessage?chat_id=-100999", "account_risk", "账号告警", "**掉线了**")
	if tg["chat_id"] != "-100999" || tg["text"] != "账号告警\n\n掉线了" {
		t.Fatalf("unexpected telegram payload: %+v", tg)
	}

	// Bark timeSensitive + relogin url
	barkRisk := BuildWebhookPayload(
		"https://api.day.app/key/",
		"account_risk",
		"账号告警",
		"请重登 [👉 手机免电脑一键重登](https://xy.example.com/m/relogin?token=abc123)",
	)
	if barkRisk["level"] != "timeSensitive" {
		t.Fatalf("expected bark timeSensitive level, got %+v", barkRisk)
	}
	if barkRisk["url"] != "https://xy.example.com/m/relogin?token=abc123" {
		t.Fatalf("expected bark relogin url, got %+v", barkRisk)
	}

	barkRefund := BuildWebhookPayload("https://api.day.app/key/", "order_refunding", "退款", "买家退款")
	if barkRefund["level"] != "timeSensitive" {
		t.Fatalf("expected bark timeSensitive for order_refunding, got %+v", barkRefund)
	}
	barkFail := BuildWebhookPayload("https://api.day.app/key/", "fulfillment_failed", "发货失败", "失败")
	if barkFail["level"] != "timeSensitive" {
		t.Fatalf("expected bark timeSensitive for fulfillment_failed, got %+v", barkFail)
	}
	if _, hasLevel := bark["level"]; hasLevel {
		t.Fatalf("did not expect timeSensitive level for generic evt: %+v", bark)
	}
}

func TestAlertGuard_DeduplicationEscalationAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	g := NewAlertGuard()
	g.nowFn = func() time.Time { return now }

	// 1st alert: 0m -> allowed immediately
	if !g.ShouldSend("acctA") {
		t.Fatal("expected 1st alert to be allowed")
	}
	// Another account is independent
	if !g.ShouldSend("acctB") {
		t.Fatal("expected independent account alert to be allowed")
	}

	// Within 20m cooldown -> suppressed
	now = now.Add(5 * time.Minute)
	if g.ShouldSend("acctA") {
		t.Fatal("expected 2nd alert within 20m to be suppressed")
	}

	// At 20m -> allowed (2nd send)
	now = now.Add(15 * time.Minute)
	if !g.ShouldSend("acctA") {
		t.Fatal("expected 2nd alert after 20m to be allowed")
	}

	// Within 60m cooldown -> suppressed
	now = now.Add(30 * time.Minute)
	if g.ShouldSend("acctA") {
		t.Fatal("expected 3rd alert within 60m to be suppressed")
	}

	// At 60m -> allowed (3rd send)
	now = now.Add(30 * time.Minute)
	if !g.ShouldSend("acctA") {
		t.Fatal("expected 3rd alert after 60m to be allowed")
	}

	// Within 4h cooldown -> suppressed
	now = now.Add(2 * time.Hour)
	if g.ShouldSend("acctA") {
		t.Fatal("expected 4th alert within 4h to be suppressed")
	}

	// At 4h -> allowed (4th send)
	now = now.Add(2 * time.Hour)
	if !g.ShouldSend("acctA") {
		t.Fatal("expected 4th alert after 4h to be allowed")
	}

	// Reset on recovery -> next alert allowed immediately
	g.Reset("acctA")
	if !g.ShouldSend("acctA") {
		t.Fatal("expected alert after Reset to be allowed immediately")
	}
}

func TestService_AccountRiskEnrichmentAndRecovery(t *testing.T) {
	var mu sync.Mutex
	var payloads []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		payloads = append(payloads, p)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "notify_webhook_url", srv.URL)
	_ = store.SetSetting(ctx, "notify_events", `["account_risk"]`)
	_ = store.SetSetting(ctx, "public_base_url", "https://xy.example.com/")

	svc := NewService(store)
	svc.HTTPClient = srv.Client()
	svc.AllowPrivate = true

	md := "**【闲鱼账号告警】**\n> 账号：小鱼一号\n> 状态：expired\n> 详情：SESSION_EXPIRED"
	ok, msg := svc.Send(ctx, "account_risk", "闲鱼账号风控/登录态告警", md, false)
	if !ok {
		t.Fatalf("expected first account_risk send to succeed, got: %s", msg)
	}

	// Second immediate send should be suppressed by AlertGuard
	ok2, msg2 := svc.Send(ctx, "account_risk", "闲鱼账号风控/登录态告警", md, false)
	if ok2 || !strings.Contains(msg2, "冷却期") {
		t.Fatalf("expected second account_risk send to be suppressed, got ok=%v msg=%s", ok2, msg2)
	}

	mu.Lock()
	if len(payloads) != 1 {
		t.Fatalf("expected 1 webhook call, got %d", len(payloads))
	}
	content, _ := payloads[0]["content"].(string)
	mu.Unlock()
	if !strings.Contains(content, "https://xy.example.com/m/relogin?token=") {
		t.Fatalf("expected relogin link in enriched markdown, got: %s", content)
	}
	if !strings.Contains(content, "回复「重登」") {
		t.Fatalf("expected mobile recovery tip in enriched markdown, got: %s", content)
	}

	// NotifyAccountRecovered resets cooldown and sends recovery alert
	okRec, msgRec := svc.NotifyAccountRecovered(ctx, "小鱼一号", "小鱼一号", 3)
	if !okRec {
		t.Fatalf("expected recovery notification to succeed, got: %s", msgRec)
	}

	mu.Lock()
	if len(payloads) != 2 {
		t.Fatalf("expected 2 webhook calls after recovery, got %d", len(payloads))
	}
	recContent, _ := payloads[1]["content"].(string)
	mu.Unlock()
	if !strings.Contains(recContent, "闲鱼账号已恢复上线") || !strings.Contains(recContent, "3 笔") {
		t.Fatalf("unexpected recovery markdown: %s", recContent)
	}

	// After recovery reset, a new account_risk fires immediately
	ok3, msg3 := svc.Send(ctx, "account_risk", "闲鱼账号风控/登录态告警", md, false)
	if !ok3 {
		t.Fatalf("expected account_risk after recovery to fire immediately, got: %s", msg3)
	}
}

func TestWeComBotDaemon_SingleConnectionReuseAndCallback(t *testing.T) {
	connCount := 0
	var mu sync.Mutex
	var sentMsgs []map[string]any
	gotReplyCh := make(chan string, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "ok")

		mu.Lock()
		connCount++
		mu.Unlock()

		ctx := r.Context()
		// 1. Expect aibot_subscribe
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var sub map[string]any
		_ = json.Unmarshal(data, &sub)
		reqID := sub["headers"].(map[string]any)["req_id"].(string)
		resp, _ := json.Marshal(map[string]any{
			"headers": map[string]any{"req_id": reqID},
			"errcode": 0,
		})
		_ = conn.Write(ctx, websocket.MessageText, resp)

		// 2. Push an inbound aibot_msg_callback to daemon
		cb, _ := json.Marshal(map[string]any{
			"cmd": "aibot_msg_callback",
			"body": map[string]any{
				"chattype": "single",
				"msgtype":  "text",
				"from":     map[string]any{"userid": "boss_01"},
				"text":     map[string]any{"content": " 状态 "},
			},
		})
		_ = conn.Write(ctx, websocket.MessageText, cb)

		// 3. Handle outbound aibot_send_msg frames on the SAME connection
		for {
			_, msgData, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var frame map[string]any
			_ = json.Unmarshal(msgData, &frame)
			if frame["cmd"] == "aibot_send_msg" {
				rid := frame["headers"].(map[string]any)["req_id"].(string)
				mu.Lock()
				sentMsgs = append(sentMsgs, frame)
				mu.Unlock()
				ack, _ := json.Marshal(map[string]any{
					"headers": map[string]any{"req_id": rid},
					"body":    map[string]any{"errcode": 0},
				})
				_ = conn.Write(ctx, websocket.MessageText, ack)
				if body, ok := frame["body"].(map[string]any); ok {
					if md, ok := body["markdown"].(map[string]any); ok {
						gotReplyCh <- md["content"].(string)
					}
				}
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "notify_wecom_bot_id", "bot-single")
	_ = store.SetSetting(ctx, "notify_wecom_secret", "sec-single")
	_ = store.SetSetting(ctx, "notify_wecom_chat_ids", "1:boss_01")

	svc := NewService(store)
	svc.WeComWSURL = "ws" + strings.TrimPrefix(srv.URL, "http")

	svc.StartWeComBotDaemon(ctx, func(ctx context.Context, chatType int, chatID, userID, text string, reply func(md string)) string {
		if chatType != 1 || chatID != "boss_01" || text != "状态" {
			return "bad:" + text
		}
		return "运行正常"
	})

	select {
	case content := <-gotReplyCh:
		if content != "运行正常" {
			t.Fatalf("unexpected bot reply: %s", content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WeCom bot reply")
	}

	// Now send a notification via svc.Send — it MUST reuse the single daemon connection!
	ok, msg := svc.Send(ctx, "test_evt", "测试", "复用连接推送", true)
	if !ok {
		t.Fatalf("expected svc.Send via daemon to succeed, got: %s", msg)
	}

	select {
	case content := <-gotReplyCh:
		if content != "复用连接推送" {
			t.Fatalf("unexpected pushed content: %s", content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pushed content")
	}

	mu.Lock()
	cc := connCount
	mu.Unlock()
	if cc != 1 {
		t.Fatalf("expected exactly 1 WebSocket connection (no duplicate subscribe), got %d", cc)
	}
}

func TestNtfyChannel_HeadersPriorityAndClick(t *testing.T) {
	var (
		gotPath     string
		gotTitle    string
		gotPriority string
		gotClick    string
		gotBody     string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotTitle = r.Header.Get("Title")
		gotPriority = r.Header.Get("Priority")
		gotClick = r.Header.Get("Click")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	svc.HTTPClient = srv.Client()
	svc.AllowPrivate = true

	enabled := true
	_, _, err = svc.UpdateChannel(ctx, "ntfy", &enabled, map[string]any{
		"server_url": srv.URL,
		"topic":      "xyhub-secret-topic-99",
	}, false)
	if err != nil {
		t.Fatalf("UpdateChannel ntfy: %v", err)
	}

	ok, msg := svc.Send(
		ctx,
		"account_risk",
		"闲鱼账号掉线告警",
		"**请尽快重登** https://xy.example.com/m/relogin?token=tok123",
		true,
	)
	if !ok {
		t.Fatalf("expected ntfy send ok, got: %s", msg)
	}
	if gotPath != "/xyhub-secret-topic-99" {
		t.Fatalf("unexpected ntfy path: %q", gotPath)
	}
	if !strings.HasPrefix(gotTitle, "=?utf-8?b?") && !strings.HasPrefix(gotTitle, "=?UTF-8?B?") {
		t.Fatalf("expected RFC2047 encoded non-ASCII Title header, got: %q", gotTitle)
	}
	if gotPriority != "urgent" {
		t.Fatalf("expected urgent priority for account_risk, got: %q", gotPriority)
	}
	if gotClick != "https://xy.example.com/m/relogin?token=tok123" {
		t.Fatalf("expected Click header with relogin URL, got: %q", gotClick)
	}
	if !strings.Contains(gotBody, "请尽快重登") {
		t.Fatalf("expected UTF-8 body, got: %q", gotBody)
	}

	// Non-urgent event should use Priority=default and no Click header
	ok, msg = svc.Send(ctx, "order_delivered", "Order OK", "Delivered", true)
	if !ok {
		t.Fatalf("expected second ntfy send ok, got: %s", msg)
	}
	if gotTitle != "Order OK" {
		t.Fatalf("expected raw ASCII Title header, got: %q", gotTitle)
	}
	if gotPriority != "default" {
		t.Fatalf("expected default priority for order_delivered, got: %q", gotPriority)
	}
	if gotClick != "" {
		t.Fatalf("expected empty Click header when no relogin URL, got: %q", gotClick)
	}
}

func TestDingTalkSigning_AndDispatch(t *testing.T) {
	secret := "SECtestsecret123456"
	tsMs := int64(1700000000000)
	signed := SignDingTalkURL("https://oapi.dingtalk.com/robot/send?access_token=abc", tsMs, secret)

	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse signed url: %v", err)
	}
	if u.Query().Get("timestamp") != "1700000000000" {
		t.Fatalf("unexpected timestamp query: %q", u.Query().Get("timestamp"))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("1700000000000\n" + secret))
	expectedSign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if u.Query().Get("sign") != expectedSign {
		t.Fatalf("dingtalk sign mismatch: got %q want %q", u.Query().Get("sign"), expectedSign)
	}

	var (
		gotQuery   url.Values
		gotPayload map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	svc.HTTPClient = srv.Client()
	svc.AllowPrivate = true

	ok, detail, _ := svc.TestSingleChannel(ctx, "dingtalk", map[string]any{
		"webhook_url": srv.URL + "/robot/send?access_token=tok1",
		"secret":      secret,
	}, "测试钉钉加签")
	if !ok {
		t.Fatalf("expected dingtalk test ok, got: %s", detail)
	}
	if gotQuery.Get("timestamp") == "" || gotQuery.Get("sign") == "" {
		t.Fatalf("expected timestamp & sign query params on dingtalk request, got: %v", gotQuery)
	}
	if gotPayload["msgtype"] != "markdown" {
		t.Fatalf("expected markdown payload, got: %+v", gotPayload)
	}
}

func TestFeishuSigning_AndDispatch(t *testing.T) {
	secret := "feishu-sec-999"
	ts := int64(1700000123)
	got := ComputeFeishuSign(ts, secret)

	mac := hmac.New(sha256.New, []byte("1700000123\n"+secret))
	mac.Write([]byte{})
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got != want {
		t.Fatalf("feishu sign mismatch: got %q want %q", got, want)
	}

	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	svc.HTTPClient = srv.Client()
	svc.AllowPrivate = true

	enabled := true
	view, _, err := svc.UpdateChannel(ctx, "feishu", &enabled, map[string]any{
		"webhook_url": srv.URL + "/hook",
		"secret":      secret,
	}, false)
	if err != nil {
		t.Fatalf("UpdateChannel feishu: %v", err)
	}
	if view.Config["secret_set"] != true {
		t.Fatalf("expected secret_set=true, got: %+v", view.Config)
	}
	if _, leaked := view.Config["secret"]; leaked {
		t.Fatalf("raw secret leaked in ChannelView: %+v", view.Config)
	}

	// TestSingleChannel with empty override secret MUST preserve saved secret
	ok, detail, _ := svc.TestSingleChannel(ctx, "feishu", map[string]any{
		"webhook_url": srv.URL + "/hook",
		"secret":      "",
	}, "测试飞书签名")
	if !ok {
		t.Fatalf("expected feishu test ok, got: %s", detail)
	}
	if gotPayload["timestamp"] == nil || gotPayload["sign"] == nil {
		t.Fatalf("expected timestamp & sign in feishu payload, got: %+v", gotPayload)
	}
	if gotPayload["msg_type"] != "text" {
		t.Fatalf("expected msg_type=text, got: %+v", gotPayload)
	}
}

func TestPerChannelDispatchIsolation_AndSingleChannelTestIsolation(t *testing.T) {
	var (
		mu          sync.Mutex
		barkHits    int
		ntfyHits    int
		customHits  int
	)
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		barkHits++
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer barkSrv.Close()

	ntfySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ntfyHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer ntfySrv.Close()

	customSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		customHits++
		mu.Unlock()
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer customSrv.Close()

	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	svc.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	svc.AllowPrivate = true

	enTrue := true
	enFalse := false
	_, _, err = svc.UpdateChannel(ctx, "bark", &enTrue, map[string]any{
		"device_key_or_url": barkSrv.URL + "/mykey/",
	}, false)
	if err != nil {
		t.Fatalf("update bark: %v", err)
	}
	_, _, err = svc.UpdateChannel(ctx, "ntfy", &enFalse, map[string]any{
		"server_url": ntfySrv.URL,
		"topic":      "disabled-topic",
	}, false)
	if err != nil {
		t.Fatalf("update ntfy: %v", err)
	}
	_, snap, err := svc.UpdateChannel(ctx, "custom_webhook", &enFalse, map[string]any{
		"webhook_url": customSrv.URL + "/hook",
	}, false)
	if err != nil {
		t.Fatalf("update custom_webhook: %v", err)
	}
	if snap.ActiveCount != 1 || len(snap.ActiveChannels) != 1 || snap.ActiveChannels[0] != "bark" {
		t.Fatalf("expected only bark active, got: %+v", snap)
	}

	// 1. Service.Send MUST dispatch ONLY to enabled channel (bark), NOT disabled ntfy/custom_webhook.
	ok, detail := svc.Send(ctx, "order_delivered", "发货成功", "买家已收到卡密", true)
	if !ok {
		t.Fatalf("expected Send ok, got: %s", detail)
	}
	mu.Lock()
	if barkHits != 1 || ntfyHits != 0 || customHits != 0 {
		t.Fatalf("dispatch isolation violated: bark=%d ntfy=%d custom=%d", barkHits, ntfyHits, customHits)
	}
	mu.Unlock()

	// 2. TestSingleChannel("ntfy") MUST fire ONLY ntfy even though bark is enabled and ntfy is disabled!
	ok, detail, _ = svc.TestSingleChannel(ctx, "ntfy", nil, "单渠道隔离测试")
	if !ok {
		t.Fatalf("expected single-channel ntfy test ok, got: %s", detail)
	}
	mu.Lock()
	if barkHits != 1 || ntfyHits != 1 || customHits != 0 {
		t.Fatalf("single-channel test isolation violated: bark=%d ntfy=%d custom=%d", barkHits, ntfyHits, customHits)
	}
	mu.Unlock()

	// Verify notification_logs recorded exact channel IDs ("bark" and "ntfy")
	rows, err := store.DB.QueryContext(ctx, `SELECT channel, success FROM notification_logs ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("query notification_logs: %v", err)
	}
	defer rows.Close()
	var logged []string
	for rows.Next() {
		var ch string
		var succ int
		if err := rows.Scan(&ch, &succ); err == nil {
			logged = append(logged, ch)
		}
	}
	if len(logged) != 2 || logged[0] != "bark" || logged[1] != "ntfy" {
		t.Fatalf("expected notification_logs=[bark ntfy], got: %v", logged)
	}
}

func TestLegacyHydration_AndHelpers(t *testing.T) {
	if got := NormalizeBarkURL("MyKey123"); got != "https://api.day.app/MyKey123/" {
		t.Fatalf("unexpected normalized bark url: %q", got)
	}
	if got := NormalizeBarkURL("https://bark.myhost.com/abc/"); got != "https://bark.myhost.com/abc/" {
		t.Fatalf("unexpected passthrough bark url: %q", got)
	}

	cases := map[string]string{
		"https://api.day.app/key/":                           "bark",
		"https://open.feishu.cn/open-apis/bot/v2/hook/abc":   "feishu",
		"https://oapi.dingtalk.com/robot/send?access_token=1": "dingtalk",
		"https://qyapi.weixin.qq.com/cgi-bin/webhook/send":   "wecom_webhook",
		"https://api.telegram.org/bot123:abc/sendMessage":    "telegram",
		"https://www.pushplus.plus/send?token=123":           "custom_webhook",
	}
	for rawURL, want := range cases {
		if got := DetectLegacyWebhookChannel(rawURL); got != want {
			t.Fatalf("DetectLegacyWebhookChannel(%q) = %q, want %q", rawURL, got, want)
		}
	}

	// Verify MIME builder produces UTF-8 subject and multipart/alternative
	mimeRaw := string(BuildMIMEMessage("from@qq.com", []string{"to@qq.com"}, "闲鱼告警", "纯文本", "<p>HTML</p>"))
	if !strings.Contains(mimeRaw, "Content-Type: multipart/alternative;") || !strings.Contains(mimeRaw, "Subject: =?utf-8?b?") {
		t.Fatalf("unexpected MIME output: %s", mimeRaw)
	}
}

func TestWeComBotDaemon_RejectsUnauthorizedAndDoesNotAutoRegister(t *testing.T) {
	gotReplyCh := make(chan string, 4)
	var (
		mu             sync.Mutex
		handlerCalls   int
		inboundTrigger = make(chan map[string]any, 4)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "ok")

		ctx := r.Context()
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var sub map[string]any
		_ = json.Unmarshal(data, &sub)
		reqID := sub["headers"].(map[string]any)["req_id"].(string)
		resp, _ := json.Marshal(map[string]any{
			"headers": map[string]any{"req_id": reqID},
			"errcode": 0,
		})
		_ = conn.Write(ctx, websocket.MessageText, resp)

		go func() {
			for frame := range inboundTrigger {
				raw, _ := json.Marshal(frame)
				if wErr := conn.Write(ctx, websocket.MessageText, raw); wErr != nil {
					return
				}
			}
		}()

		for {
			_, msgData, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var frame map[string]any
			_ = json.Unmarshal(msgData, &frame)
			if frame["cmd"] == "aibot_send_msg" {
				rid := frame["headers"].(map[string]any)["req_id"].(string)
				ack, _ := json.Marshal(map[string]any{
					"headers": map[string]any{"req_id": rid},
					"body":    map[string]any{"errcode": 0},
				})
				_ = conn.Write(ctx, websocket.MessageText, ack)
				if body, ok := frame["body"].(map[string]any); ok {
					if md, ok := body["markdown"].(map[string]any); ok {
						gotReplyCh <- md["content"].(string)
					}
				}
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "notify_wecom_bot_id", "bot-auth")
	_ = store.SetSetting(ctx, "notify_wecom_secret", "sec-auth")

	svc := NewService(store)
	svc.WeComWSURL = "ws" + strings.TrimPrefix(srv.URL, "http")
	svc.StartWeComBotDaemon(ctx, func(ctx context.Context, chatType int, chatID, userID, text string, reply func(md string)) string {
		mu.Lock()
		handlerCalls++
		mu.Unlock()
		return "executed:" + text
	})

	// 1. Empty whitelist: single chat sender must be rejected and NOT auto-saved.
	inboundTrigger <- map[string]any{
		"cmd": "aibot_msg_callback",
		"body": map[string]any{
			"chattype": "single",
			"msgtype":  "text",
			"from":     map[string]any{"userid": "stranger_01"},
			"text":     map[string]any{"content": "重登"},
		},
	}

	select {
	case reply := <-gotReplyCh:
		if !strings.Contains(reply, "白名单") || !strings.Contains(reply, "stranger_01") {
			t.Fatalf("expected polite rejection reply with userID, got: %s", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unauthorized single chat reply")
	}

	savedChats, _, _ := store.GetSetting(ctx, "notify_wecom_chat_ids", "")
	if strings.TrimSpace(savedChats) != "" {
		t.Fatalf("expected notify_wecom_chat_ids to remain empty, got %q", savedChats)
	}

	// 2. Group chat not in whitelist: must be rejected and include both userID and chatID.
	_ = store.SetSetting(ctx, "notify_wecom_chat_ids", `["1:boss_01","2:ops_group"]`)
	inboundTrigger <- map[string]any{
		"cmd": "aibot_msg_callback",
		"body": map[string]any{
			"chattype": "group",
			"chatid":   "evil_group",
			"msgtype":  "text",
			"from":     map[string]any{"userid": "mallory"},
			"text":     map[string]any{"content": "待发货"},
		},
	}

	select {
	case reply := <-gotReplyCh:
		if !strings.Contains(reply, "mallory") || !strings.Contains(reply, "evil_group") {
			t.Fatalf("expected group rejection reply with userID & chatID, got: %s", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unauthorized group reply")
	}

	mu.Lock()
	if handlerCalls != 0 {
		t.Fatalf("expected 0 handler calls for unauthorized messages, got %d", handlerCalls)
	}
	mu.Unlock()

	// 3. Authorized group chat must execute handler.
	inboundTrigger <- map[string]any{
		"cmd": "aibot_msg_callback",
		"body": map[string]any{
			"chattype": "group",
			"chatid":   "ops_group",
			"msgtype":  "text",
			"from":     map[string]any{"userid": "ops_member"},
			"text":     map[string]any{"content": "状态"},
		},
	}

	select {
	case reply := <-gotReplyCh:
		if reply != "executed:状态" {
			t.Fatalf("expected authorized group command to execute, got: %s", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for authorized group reply")
	}
	close(inboundTrigger)
}

func TestWeComBotDaemon_DisablingChannelDisconnectsWebSocket(t *testing.T) {
	connectedCh := make(chan struct{}, 4)
	disconnectedCh := make(chan struct{}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			conn.Close(websocket.StatusNormalClosure, "bye")
			disconnectedCh <- struct{}{}
		}()

		ctx := r.Context()
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var sub map[string]any
		_ = json.Unmarshal(data, &sub)
		reqID := sub["headers"].(map[string]any)["req_id"].(string)
		resp, _ := json.Marshal(map[string]any{
			"headers": map[string]any{"req_id": reqID},
			"errcode": 0,
		})
		_ = conn.Write(ctx, websocket.MessageText, resp)
		connectedCh <- struct{}{}

		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	svc.WeComWSURL = "ws" + strings.TrimPrefix(srv.URL, "http")
	svc.wecomCheckInterval = 100 * time.Millisecond

	enTrue := true
	_, _, err = svc.UpdateChannel(ctx, "wecom_bot", &enTrue, map[string]any{
		"bot_id":   "bot-toggle",
		"secret":   "sec-toggle",
		"chat_ids": []string{"1:boss_01"},
	}, false)
	if err != nil {
		t.Fatalf("enable wecom_bot: %v", err)
	}

	svc.StartWeComBotDaemon(ctx, nil)

	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial WeCom bot connection")
	}

	// Disable wecom_bot via UpdateChannel: active WS must close promptly and NOT reconnect.
	enFalse := false
	_, _, err = svc.UpdateChannel(ctx, "wecom_bot", &enFalse, nil, false)
	if err != nil {
		t.Fatalf("disable wecom_bot: %v", err)
	}

	select {
	case <-disconnectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WeCom bot WS disconnect after disabling channel")
	}

	// Ensure daemon does not reconnect while disabled.
	select {
	case <-connectedCh:
		t.Fatal("expected WeCom bot daemon NOT to reconnect while disabled")
	case <-time.After(400 * time.Millisecond):
	}
}

func TestSendEmailSMTP_SSRFBlocked(t *testing.T) {
	ctx := context.Background()
	secretPwd := "smtp-secret-pass-9876"
	blockedHosts := []string{
		"127.0.0.1",
		"10.0.0.1",
		"192.168.1.10",
		"169.254.169.254",
		"100.100.100.200",
		"localhost",
		"metadata.google.internal",
		"metadata.google.internal.",
	}
	for _, host := range blockedHosts {
		ok, msg := SendEmailSMTP(ctx, EmailSMTPConfig{
			SMTPHost: host,
			SMTPPort: 465,
			Username: "bot@example.com",
			Password: secretPwd,
			ToEmail:  "boss@example.com",
		}, "测试", "正文")
		if ok {
			t.Fatalf("expected SSRF block for SMTP host %q, got ok", host)
		}
		if !strings.Contains(msg, "被拒绝") {
			t.Fatalf("expected SSRF rejection message for %q, got: %s", host, msg)
		}
		if strings.Contains(msg, secretPwd) {
			t.Fatalf("SMTP password leaked in error for %q: %s", host, msg)
		}
	}
}

func TestSendTelegramChannel_ProxySSRFBlocked(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	svc.AllowPrivate = false

	cases := []struct {
		name     string
		proxyURL string
	}{
		{"loopback_http", "http://127.0.0.1:7890"},
		{"loopback_socks5", "socks5://127.0.0.1:1080"},
		{"private_http", "http://10.0.0.5:8080"},
		{"metadata_ip", "http://169.254.169.254:80"},
		{"metadata_host", "http://metadata.google.internal:80"},
		{"embedded_creds", "http://user:pass@1.1.1.1:8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, detail := svc.sendTelegramChannel(ctx, map[string]any{
				"bot_token": "123456:ABCDEF_secret_token",
				"chat_id":   "99999",
				"proxy_url": tc.proxyURL,
			}, "测试", "正文")
			if ok {
				t.Fatalf("expected proxy %q to be rejected", tc.proxyURL)
			}
			if strings.Contains(detail, "123456:ABCDEF_secret_token") {
				t.Fatalf("bot token leaked in error: %s", detail)
			}
		})
	}

	// Verify proxy transport uses safe DialContext that blocks loopback.
	parsedProxy, err := url.Parse("http://1.1.1.1:8080")
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	client := svc.httpClient(parsedProxy)
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.DialContext == nil {
		t.Fatalf("expected proxy client Transport with safe DialContext")
	}
	if _, dialErr := tr.DialContext(ctx, "tcp", "127.0.0.1:80"); dialErr == nil {
		t.Fatal("expected proxy safe DialContext to block 127.0.0.1:80")
	}
}

func TestChannelRedaction_MasksSensitiveFieldsAndPreservesOnUpdate(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	svc := NewService(store)
	enTrue := true
	enFalse := false

	// 1. Bark URL masking & placeholder preservation
	barkRaw := "https://api.day.app/MySuperSecretBarkKey/"
	barkView, _, err := svc.UpdateChannel(ctx, "bark", &enTrue, map[string]any{
		"device_key_or_url": barkRaw,
	}, false)
	if err != nil {
		t.Fatalf("update bark: %v", err)
	}
	barkMasked, _ := barkView.Config["device_key_or_url"].(string)
	if strings.Contains(barkMasked, "MySuperSecretBarkKey") || !strings.Contains(barkMasked, "***") {
		t.Fatalf("expected masked bark url, got: %q", barkMasked)
	}
	if barkView.Config["device_key_or_url_set"] != true {
		t.Fatalf("expected device_key_or_url_set=true, got: %+v", barkView.Config)
	}

	// Re-submit masked placeholder while toggling enabled -> raw stored value must be preserved.
	if _, _, err := svc.UpdateChannel(ctx, "bark", &enFalse, map[string]any{
		"device_key_or_url": barkMasked,
	}, false); err != nil {
		t.Fatalf("update bark with masked placeholder: %v", err)
	}
	if got := cfgString(svc.LoadChannels(ctx)["bark"].Config, "device_key_or_url"); got != barkRaw {
		t.Fatalf("expected raw bark url preserved, got %q", got)
	}

	// Overwrite with bare key -> GET must mask bare key.
	barkView2, _, err := svc.UpdateChannel(ctx, "bark", &enTrue, map[string]any{
		"device_key_or_url": "NewBarkKey987654",
	}, false)
	if err != nil {
		t.Fatalf("update bark bare key: %v", err)
	}
	if got, _ := barkView2.Config["device_key_or_url"].(string); strings.Contains(got, "NewBarkKey987654") || !strings.Contains(got, "***") {
		t.Fatalf("expected masked bare bark key, got: %q", got)
	}

	// 2. DingTalk webhook_url (?access_token=...) + secret
	dingRawURL := "https://oapi.dingtalk.com/robot/send?access_token=ding_secret_token_9999"
	dingSecret := "SEC_ding_secret_12345"
	dingView, _, err := svc.UpdateChannel(ctx, "dingtalk", &enTrue, map[string]any{
		"webhook_url": dingRawURL,
		"secret":      dingSecret,
	}, false)
	if err != nil {
		t.Fatalf("update dingtalk: %v", err)
	}
	dingMaskedURL, _ := dingView.Config["webhook_url"].(string)
	if strings.Contains(dingMaskedURL, "ding_secret_token_9999") || !strings.Contains(dingMaskedURL, "access_token=") || !strings.Contains(dingMaskedURL, "***") {
		t.Fatalf("expected masked dingtalk webhook_url, got: %q", dingMaskedURL)
	}
	if _, leaked := dingView.Config["secret"]; leaked {
		t.Fatalf("dingtalk secret leaked in view: %+v", dingView.Config)
	}
	if dingView.Config["secret_set"] != true || dingView.Config["webhook_url_set"] != true {
		t.Fatalf("expected secret_set and webhook_url_set true, got: %+v", dingView.Config)
	}

	// Re-submit masked webhook_url + "***" secret -> both raw values preserved.
	if _, _, err := svc.UpdateChannel(ctx, "dingtalk", &enTrue, map[string]any{
		"webhook_url": dingMaskedURL,
		"secret":      "***",
	}, false); err != nil {
		t.Fatalf("update dingtalk with masked values: %v", err)
	}
	dingStored := svc.LoadChannels(ctx)["dingtalk"].Config
	if cfgString(dingStored, "webhook_url") != dingRawURL || cfgString(dingStored, "secret") != dingSecret {
		t.Fatalf("expected dingtalk raw config preserved, got: %+v", dingStored)
	}

	// 3. WeCom webhook (?key=...), Feishu (/hook/<uuid>), Custom webhook (ServerChan)
	wecomRaw := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=693a91f6-7xxx-4bc4-97a0-0ec2sifa5aaa"
	wecomView, _, err := svc.UpdateChannel(ctx, "wecom_webhook", &enTrue, map[string]any{"webhook_url": wecomRaw}, false)
	if err != nil {
		t.Fatalf("update wecom_webhook: %v", err)
	}
	if got, _ := wecomView.Config["webhook_url"].(string); strings.Contains(got, "693a91f6-7xxx") || !strings.Contains(got, "***") {
		t.Fatalf("expected masked wecom_webhook url, got: %q", got)
	}

	feishuRaw := "https://open.feishu.cn/open-apis/bot/v2/hook/a1b2c3d4-e5f6-7890-abcd"
	feishuView, _, err := svc.UpdateChannel(ctx, "feishu", &enTrue, map[string]any{"webhook_url": feishuRaw}, false)
	if err != nil {
		t.Fatalf("update feishu: %v", err)
	}
	if got, _ := feishuView.Config["webhook_url"].(string); strings.Contains(got, "a1b2c3d4-e5f6") || !strings.Contains(got, "***") {
		t.Fatalf("expected masked feishu webhook url, got: %q", got)
	}

	scRaw := "https://sctapi.ftqq.com/SCT1234567890abcdef.send"
	scView, _, err := svc.UpdateChannel(ctx, "custom_webhook", &enTrue, map[string]any{"webhook_url": scRaw}, false)
	if err != nil {
		t.Fatalf("update custom_webhook: %v", err)
	}
	if got, _ := scView.Config["webhook_url"].(string); strings.Contains(got, "SCT1234567890abcdef") || !strings.HasSuffix(got, ".send") || !strings.Contains(got, "***") {
		t.Fatalf("expected masked ServerChan url, got: %q", got)
	}

	// 4. TestSingleChannel with masked webhook_url must dispatch to the real stored URL.
	var gotHit bool
	testSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") == "real-wecom-secret-key-888" {
			gotHit = true
		}
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer testSrv.Close()

	svc.HTTPClient = testSrv.Client()
	svc.AllowPrivate = true
	realTestURL := testSrv.URL + "/cgi-bin/webhook/send?key=real-wecom-secret-key-888"
	vTest, _, err := svc.UpdateChannel(ctx, "wecom_webhook", &enTrue, map[string]any{"webhook_url": realTestURL}, false)
	if err != nil {
		t.Fatalf("update wecom_webhook for test: %v", err)
	}
	maskedTestURL, _ := vTest.Config["webhook_url"].(string)
	ok, detail, _ := svc.TestSingleChannel(ctx, "wecom_webhook", map[string]any{
		"webhook_url": maskedTestURL,
	}, "测试脱敏占位值复用")
	if !ok || !gotHit {
		t.Fatalf("expected TestSingleChannel with masked url to hit real stored url, ok=%v gotHit=%v detail=%s", ok, gotHit, detail)
	}
}
