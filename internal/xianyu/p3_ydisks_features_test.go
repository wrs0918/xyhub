package xianyu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestP3_AdjustOrderPrice_FreeShipping_AndRedFlower(t *testing.T) {
	var lastAPI string
	var lastData map[string]any
	var calls atomic.Int32

	cli := &http.Client{
		Transport: removedTestRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			rawBody, _ := io.ReadAll(r.Body)
			_ = r.ParseForm()
			lastAPI = r.URL.Query().Get("api")
			if lastAPI == "" {
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				if len(parts) >= 2 {
					lastAPI = parts[1]
				}
			}
			// Extract form data JSON
			dataRaw := ""
			for _, kv := range strings.Split(string(rawBody), "&") {
				if strings.HasPrefix(kv, "data=") {
					u, _ := http.NewRequest("GET", "/?"+kv, nil)
					dataRaw = u.URL.Query().Get("data")
				}
			}
			lastData = map[string]any{}
			dec := json.NewDecoder(strings.NewReader(dataRaw))
			dec.UseNumber()
			_ = dec.Decode(&lastData)

			return removedJSONResp(map[string]any{
				"ret":  []string{"SUCCESS::调用成功"},
				"data": map[string]any{"success": true},
			}), nil
		}),
	}
	opts := &MTOPOptions{HTTPClient: cli}
	cookie := "unb=1; _m_h5_tk=tok_1"

	// 1. AdjustOrderPrice -> modifyFee in integer cents
	res := AdjustOrderPrice(context.Background(), cookie, "5127641642534023429", 19.9, 0, opts)
	if !res.Success {
		t.Fatalf("AdjustOrderPrice failed: %+v", res)
	}
	if lastAPI != AdjustOrderPriceAPI {
		t.Fatalf("unexpected API: %s", lastAPI)
	}
	if got := lastData["modifyFee"].(json.Number).String(); got != "1990" {
		t.Fatalf("expected modifyFee=1990 cents, got %v", lastData["modifyFee"])
	}
	if got := lastData["orderId"]; got != "5127641642534023429" {
		t.Fatalf("expected 19-digit orderId preserved, got %v", got)
	}

	// 2. FreeShippingBargain -> itemId & buyerId MUST be numbers, bizOrderId string
	res2 := FreeShippingBargain(context.Background(), cookie, "5127641642534023429", "1104254962536", "1921383382", opts)
	if !res2.Success {
		t.Fatalf("FreeShippingBargain failed: %+v", res2)
	}
	if _, isNum := lastData["itemId"].(json.Number); !isNum {
		t.Fatalf("expected itemId to be JSON number, got %T (%v)", lastData["itemId"], lastData["itemId"])
	}
	if _, isNum := lastData["buyerId"].(json.Number); !isNum {
		t.Fatalf("expected buyerId to be JSON number, got %T (%v)", lastData["buyerId"], lastData["buyerId"])
	}

	// 3. RequireRedFlower
	res3 := RequireRedFlower(context.Background(), cookie, "5127641642534023429", opts)
	if !res3.Success {
		t.Fatalf("RequireRedFlower failed: %+v", res3)
	}
	if lastAPI != RequireFlowerAPI {
		t.Fatalf("expected %s, got %s", RequireFlowerAPI, lastAPI)
	}
}

func TestP3_MaybeAutoReprice_ProfitFloorFailClosed(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, upstream_cost_cny, min_profit_cny, auto_reprice_cny, active, created_at, updated_at)
		VALUES ('sku-rp', 'Test Product', 50, 'supplier', 30, 10, 20, 1, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')
	`)
	prodID, _ := res.LastInsertId()

	var mtopCalls atomic.Int32
	cli := &http.Client{
		Transport: removedTestRoundTrip(func(r *http.Request) (*http.Response, error) {
			mtopCalls.Add(1)
			return removedJSONResp(map[string]any{"ret": []string{"SUCCESS::调用成功"}, "data": map[string]any{"success": true}}), nil
		}),
	}
	ord := &db.Order{
		ID:        1,
		AccountID: 1,
		OrderNo:   "5127641642534023999",
		ProductID: &prodID,
		Amount:    50,
		Status:    "pending_pay",
	}
	ok, msg := MaybeAutoRepricePendingOrder(ctx, store, nil, 1, ord, "unb=1; _m_h5_tk=tok_1", &MTOPOptions{HTTPClient: cli})
	if ok || mtopCalls.Load() != 0 || !strings.Contains(msg, "保底") {
		t.Fatalf("expected auto-reprice below ProfitFloor to be blocked without calling MTOP, got ok=%v calls=%d msg=%q", ok, mtopCalls.Load(), msg)
	}
}

func TestP3_BargainMarkers_AndOfficialSystemUsers(t *testing.T) {
	if detectPaidEvent("我已小刀，待刀成") {
		t.Fatal("Stage 1 '我已小刀，待刀成' MUST NOT trigger detectPaidEvent")
	}
	if !IsBargainPendingCard("我已小刀，待刀成", nil) {
		t.Fatal("expected IsBargainPendingCard true")
	}
	if !detectPaidEvent("我已成功小刀，待发货") {
		t.Fatal("Stage 2 '我已成功小刀，待发货' MUST trigger detectPaidEvent")
	}
	if !IsBargainSuccessCard("我已成功小刀，待发货", nil) {
		t.Fatal("expected IsBargainSuccessCard true")
	}
	if !IsOfficialSystemPeerID("1400@goofish", "") || !IsOfficialSystemPeerID("100", "") {
		t.Fatal("expected 1400 and 100 to be recognized as official system users")
	}
	if IsOfficialSystemPeerID("1921383382", "") {
		t.Fatal("normal buyer ID must not be treated as official system user")
	}
	if ShouldProcessIncomingMessage("in", "text", "你好", "1400@goofish", "999", false) {
		t.Fatal("messages from 1400 (闲小蜜) must be skipped by auto-reply")
	}
	got := extractReadableSystemText(map[string]any{"tip": map[string]any{"text": "商品违规提醒"}})
	if got != "商品违规提醒" {
		t.Fatalf("expected readable system text, got %q", got)
	}
}

func TestP3_EnhancedReplyRules_AndExtAgent(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// Seed account #1 and a first_consult rule scoped to item-A and a reply_once keyword rule.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO accounts (id, account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES (1, 'acc-rr', 'RRShop', 'unb=1', 1, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')
	`)
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO reply_rules (name, account_id, item_id, item_ids_json, rule_type, keyword, match_type, reply_text, reply_once, handoff_notify, enabled, created_at, updated_at)
		VALUES
			('Welcome', 1, 'item-A', '[]', 'first_consult', '', 'contains', '欢迎咨询A商品', 0, 0, 1, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z'),
			('OnceKW', 1, '', '["item-B"]', 'keyword', '人工', 'contains', '已通知客服', 1, 1, 1, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("insert reply_rules: %v", err)
	}

	if m := MatchReplyRuleDetail(ctx, store, 1, "conv-1", "item-B", "first_consult", "hi"); m != nil {
		t.Fatalf("item-A scoped first_consult must not match item-B, got %+v", m)
	}
	if m := MatchReplyRuleDetail(ctx, store, 1, "conv-1", "item-A", "first_consult", "hi"); m == nil || m.ReplyText != "欢迎咨询A商品" {
		t.Fatalf("expected item-A first_consult match, got %+v", m)
	}
	if m1 := MatchReplyRuleDetail(ctx, store, 1, "conv-2", "item-B", "keyword", "转人工"); m1 == nil || !m1.HandoffNotify {
		t.Fatalf("expected first reply_once match with handoff_notify=true, got %+v", m1)
	}
	if m2 := MatchReplyRuleDetail(ctx, store, 1, "conv-2", "item-B", "keyword", "再转人工"); m2 != nil {
		t.Fatalf("second trigger of reply_once rule in same conv must be skipped, got %+v", m2)
	}

	// External Agent mock (Dify + FastGPT + Webhook v1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "chat-messages"):
			_, _ = w.Write([]byte(`{"answer":"来自Dify的回复","conversation_id":"cid-dify-1"}`))
		case strings.Contains(r.URL.Path, "chat/completions"):
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"来自FastGPT的回复"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"handled":true,"reply_text":"来自Webhook的回复"}`))
		}
	}))
	defer ts.Close()

	dRes, err := CallExternalAgent(ctx, ExtAgentConfig{Protocol: ExtAgentProtocolDify, BaseURL: ts.URL, HTTPClient: ts.Client()}, ExtAgentRequest{AccountDBID: 1, ConversationID: "c1", Text: "hi"})
	if err != nil || !dRes.Handled || dRes.ReplyText != "来自Dify的回复" {
		t.Fatalf("Dify mock failed: res=%+v err=%v", dRes, err)
	}
	fRes, err := CallExternalAgent(ctx, ExtAgentConfig{Protocol: ExtAgentProtocolFastGPT, BaseURL: ts.URL, HTTPClient: ts.Client()}, ExtAgentRequest{AccountDBID: 1, ConversationID: "c1", Text: "hi"})
	if err != nil || !fRes.Handled || fRes.ReplyText != "来自FastGPT的回复" {
		t.Fatalf("FastGPT mock failed: res=%+v err=%v", fRes, err)
	}
	wRes, err := CallExternalAgent(ctx, ExtAgentConfig{Protocol: ExtAgentProtocolWebhookV1, BaseURL: ts.URL, HTTPClient: ts.Client()}, ExtAgentRequest{AccountDBID: 1, ConversationID: "c1", Text: "hi"})
	if err != nil || !wRes.Handled || wRes.ReplyText != "来自Webhook的回复" {
		t.Fatalf("Webhook v1 mock failed: res=%+v err=%v", wRes, err)
	}
}

func TestP3_AccountProxyFailClosed_AndMasking(t *testing.T) {
	if got := MaskProxyURL("socks5://user:supersecret@127.0.0.1:1080"); strings.Contains(got, "supersecret") {
		t.Fatalf("MaskProxyURL leaked password: %s", got)
	}
	if _, err := BuildProxyHTTPClient("ftp://127.0.0.1:21", 0); err == nil {
		t.Fatal("unsupported proxy scheme must fail closed")
	}
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, proxy_url, enabled, created_at, updated_at)
		VALUES ('acc-px', 'PxShop', 'unb=1', 'invalid-not-a-proxy', 1, '2026-12-24T00:00:00Z', '2026-12-24T00:00:00Z')
	`)
	accID, _ := res.LastInsertId()
	if cli, pErr := ResolveAccountHTTPClient(ctx, store, accID, nil); pErr == nil || cli != nil {
		t.Fatalf("invalid account proxy MUST fail closed (no direct fallback), got cli=%v err=%v", cli, pErr)
	}
}
