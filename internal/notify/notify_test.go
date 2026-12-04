package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
}
