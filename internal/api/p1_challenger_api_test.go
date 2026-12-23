package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
)

func setupChallengerAPIServer(t *testing.T) (*Server, http.Handler, *config.Settings) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "api_challenger.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "supersecretpassword"
	cfg.APIToken = "xy_challenger_bearer_12345"
	cfg.DataDir = t.TempDir()
	cfg.UploadsDir = filepath.Join(cfg.DataDir, "uploads")

	srv := NewServer(cfg, store, &Options{
		WebFS: fstest.MapFS{"index.html": {Data: []byte("<html></html>")}},
	})
	return srv, srv.Router(), cfg
}

func doChallengerJSON(t *testing.T, h http.Handler, method, path string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	var rBody *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rBody = bytes.NewReader(raw)
	} else {
		rBody = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rBody)
	req.RemoteAddr = "127.0.0.1:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestP1Challenger_SettingsPlaceholderGuardExhaustive(t *testing.T) {
	srv, router, cfg := setupChallengerAPIServer(t)
	ctx := context.Background()

	// Seed real secrets
	_ = srv.Store.SetSetting(ctx, "image_gen_api_key", "sk-img-real-1234")
	_ = srv.Store.SetSetting(ctx, "image_gen_proxy_url", "http://alice:pass123@proxy.example.com:8080?token=tok1")
	_ = srv.Store.SetSetting(ctx, "ai_api_key", "sk-ai-real-5678")
	_ = srv.Store.SetSetting(ctx, "ai_proxy_url", "http://bob:pass456@proxy.example.com:8081?key=k2")
	_ = srv.Store.SetSetting(ctx, "notify_wecom_secret", "wecom-sec-real")
	_ = srv.Store.SetSetting(ctx, "notify_webhook_url", "https://api.day.app/my_device_key")
	_ = srv.Store.SetSetting(ctx, "cookiecloud_password", "cc-pass-real")

	// GET redacted values
	getRec := doChallengerJSON(t, router, http.MethodGet, "/api/settings", nil, cfg.APIToken)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings = %d", getRec.Code)
	}
	var got map[string]any
	_ = json.Unmarshal(getRec.Body.Bytes(), &got)
	for _, hiddenKey := range []string{"image_gen_api_key", "ai_api_key", "notify_wecom_secret", "cookiecloud_password", "amap_key"} {
		if _, exists := got[hiddenKey]; exists {
			t.Fatalf("secret %q leaked in GET /api/settings", hiddenKey)
		}
	}

	// Send placeholders & masked URLs back via PATCH
	placeholders := []map[string]any{
		{
			"image_gen_api_key":   security.Mask,
			"image_gen_proxy_url": got["image_gen_proxy_url"],
			"ai_api_key":          "sk-ai-***",
			"ai_proxy_url":        got["ai_proxy_url"],
			"notify_wecom_secret": "***",
			"notify_webhook_url":  got["notify_webhook_url"],
			"cookiecloud_password": "   ",
		},
		{
			"image_gen_api_key":   "   ",
			"image_gen_proxy_url": "http://%2a%2a%2a:%2a%2a%2a@proxy.example.com:8080",
		},
	}
	for idx, patch := range placeholders {
		rec := doChallengerJSON(t, router, http.MethodPatch, "/api/settings", patch, cfg.APIToken)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH #%d = %d: %s", idx, rec.Code, rec.Body.String())
		}
	}

	want := map[string]string{
		"image_gen_api_key":    "sk-img-real-1234",
		"image_gen_proxy_url":  "http://alice:pass123@proxy.example.com:8080?token=tok1",
		"ai_api_key":           "sk-ai-real-5678",
		"ai_proxy_url":         "http://bob:pass456@proxy.example.com:8081?key=k2",
		"notify_wecom_secret":  "wecom-sec-real",
		"notify_webhook_url":   "https://api.day.app/my_device_key",
		"cookiecloud_password": "cc-pass-real",
	}
	for k, expected := range want {
		actual, found, err := srv.Store.GetSetting(ctx, k, "")
		if err != nil || !found || actual != expected {
			t.Fatalf("setting %q overwritten by placeholder: got=%q want=%q (err=%v)", k, actual, expected, err)
		}
	}

	// Clearing proxy explicitly with "" works
	recClr := doChallengerJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"image_gen_proxy_url": "",
	}, cfg.APIToken)
	if recClr.Code != http.StatusOK {
		t.Fatalf("clear image_gen_proxy_url = %d", recClr.Code)
	}
	actualProxy, _, _ := srv.Store.GetSetting(ctx, "image_gen_proxy_url", "")
	if actualProxy != "" {
		t.Fatalf("expected cleared image_gen_proxy_url='', got %q", actualProxy)
	}
}

func TestP1Challenger_ItemsArchivedFilteringWithAccountAndKeyword(t *testing.T) {
	srv, router, cfg := setupChallengerAPIServer(t)
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	r1, _ := srv.Store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at) VALUES ('a1', 'A1', 'unb=1', 'personal', 1, ?, ?)`, nowStr, nowStr)
	acc1, _ := r1.LastInsertId()
	r2, _ := srv.Store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at) VALUES ('a2', 'A2', 'unb=2', 'personal', 1, ?, ?)`, nowStr, nowStr)
	acc2, _ := r2.LastInsertId()

	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, 'it1', 'GPT Plus 月卡', 20, 'online', ?, ?),
		       (?, 'it2', 'GPT 僵尸归档', 20, 'archived', ?, ?),
		       (?, 'it3', 'Claude 归档', 20, 'archived', ?, ?),
		       (?, 'it4', 'GPT 删除', 20, 'deleted', ?, ?)
	`, acc1, nowStr, nowStr, acc1, nowStr, nowStr, acc2, nowStr, nowStr, acc1, nowStr, nowStr)

	// Summary filtered by account_id & keyword=GPT
	sumRec := doChallengerJSON(t, router, http.MethodGet, "/api/items/summary?account_id=1&keyword=GPT", nil, cfg.APIToken)
	if sumRec.Code != http.StatusOK {
		t.Fatalf("summary = %d", sumRec.Code)
	}
	var sum map[string]int
	_ = json.Unmarshal(sumRec.Body.Bytes(), &sum)
	if sum["all"] != 1 || sum["online"] != 1 || sum["archived"] != 1 || sum["deleted"] != 1 {
		t.Fatalf("unexpected filtered summary: %+v", sum)
	}

	// Default list with keyword=GPT excludes archived & deleted
	listRec := doChallengerJSON(t, router, http.MethodGet, "/api/items?keyword=GPT", nil, cfg.APIToken)
	var items []map[string]any
	_ = json.Unmarshal(listRec.Body.Bytes(), &items)
	if len(items) != 1 || items[0]["item_id"] != "it1" {
		t.Fatalf("expected only it1 in default GPT search, got %+v", items)
	}

	// status=archived&keyword=GPT returns ONLY it2
	archRec := doChallengerJSON(t, router, http.MethodGet, "/api/items?status=archived&keyword=GPT", nil, cfg.APIToken)
	var archItems []map[string]any
	_ = json.Unmarshal(archRec.Body.Bytes(), &archItems)
	if len(archItems) != 1 || archItems[0]["item_id"] != "it2" {
		t.Fatalf("expected only it2 in archived GPT search, got %+v", archItems)
	}

	// Verify 19-digit order_no preserved in /api/orders/{id}/evidence-pack
	ordRes, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, item_title, amount, status, channel, created_at, updated_at)
		VALUES (?, '4123456789012345678', 'b1', '19位举证', 29.9, 'refunding', 'xianyu', ?, ?)
	`, acc1, nowStr, nowStr)
	oid, _ := ordRes.LastInsertId()
	evRec := doChallengerJSON(t, router, http.MethodGet, "/api/orders/"+itoa64(oid)+"/evidence-pack", nil, cfg.APIToken)
	if evRec.Code != http.StatusOK || !strings.Contains(evRec.Body.String(), "4123456789012345678") {
		t.Fatalf("evidence-pack failed or lost 19-digit order_no: code=%d body=%s", evRec.Code, evRec.Body.String())
	}
}

func itoa64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
