package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestPhase2_ExposureRelistPreviewAndOOSProtectedFields(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc_relist_1', '测试卖家', 'unb=123456; _m_h5_tk=tok_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	_, err = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (
			account_id, item_id, title, description, price_cny, status,
			view_count, want_count, oos_protected, pre_oos_price_cny, created_at, updated_at
		) VALUES (?, 'item_zombie_1', '正版会员月卡', '稳定发货，有问题随时联系', 19.9, 'online', 3, 0, 1, 19.9, ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert platform_item: %v", err)
	}

	// 1. Exposure insights must include oos_protected and pre_oos_price_cny
	rec := doJSON(t, router, http.MethodGet, "/api/exposure/insights", nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/exposure/insights = %d, body=%s", rec.Code, rec.Body.String())
	}
	var insResp struct {
		Items []struct {
			ItemID         string   `json:"item_id"`
			OOSProtected   bool     `json:"oos_protected"`
			PreOOSPriceCNY *float64 `json:"pre_oos_price_cny"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &insResp); err != nil {
		t.Fatalf("decode insights: %v", err)
	}
	if len(insResp.Items) != 1 {
		t.Fatalf("expected 1 exposure item, got %d", len(insResp.Items))
	}
	if !insResp.Items[0].OOSProtected || insResp.Items[0].PreOOSPriceCNY == nil || *insResp.Items[0].PreOOSPriceCNY != 19.9 {
		t.Fatalf("unexpected oos_protected fields: %+v", insResp.Items[0])
	}

	// 2. Relist preview without AI key must succeed via deterministic seo_template fallback
	rec = doJSON(t, router, http.MethodPost, "/api/exposure/relist-preview", map[string]any{
		"item_id":       "item_zombie_1",
		"new_price_cny": 18.8,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/exposure/relist-preview = %d, body=%s", rec.Code, rec.Body.String())
	}
	var prev xianyu.ZombieRelistPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode relist preview: %v", err)
	}
	if prev.ItemID != "item_zombie_1" {
		t.Fatalf("preview.ItemID = %q, want item_zombie_1", prev.ItemID)
	}
	if strings.TrimSpace(prev.NewTitle) == "" {
		t.Fatalf("preview.NewTitle should not be empty")
	}
	if prev.RewriteSource != "seo_template" && prev.RewriteSource != "ai" {
		t.Fatalf("unexpected rewrite_source = %q", prev.RewriteSource)
	}
	if prev.NewPriceCNY != 18.8 {
		t.Fatalf("preview.NewPriceCNY = %v, want 18.8", prev.NewPriceCNY)
	}
}

func TestPhase2_OrderNudgeDryRunAndTimestamps(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc_nudge_1', '催收测试卖家', 'unb=777; _m_h5_tk=tok_2', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	ordRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO orders (
			order_no, account_id, channel, item_id, buyer_id, buyer_nick, conversation_id,
			item_title, amount, quantity, status, shipped_at, rated_at, nudge_sent_at, created_at, updated_at
		) VALUES ('ORD_NUDGE_001', ?, 'xianyu', 'item_n1', 'buyer_1', '测试买家', 'conv_n1',
			'会员月卡', 25.0, 1, 'shipped', ?, ?, ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	ordID, _ := ordRes.LastInsertId()

	// 1. Order detail exposes nudge_sent_at & rated_at
	rec := doJSON(t, router, http.MethodGet, fmt.Sprintf("/api/orders/%d", ordID), nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/orders/%d = %d, body=%s", ordID, rec.Code, rec.Body.String())
	}
	var ordResp struct {
		ID          int64   `json:"id"`
		NudgeSentAt *string `json:"nudge_sent_at"`
		RatedAt     *string `json:"rated_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ordResp); err != nil {
		t.Fatalf("decode order: %v", err)
	}
	if ordResp.NudgeSentAt == nil || *ordResp.NudgeSentAt == "" {
		t.Fatalf("expected non-empty nudge_sent_at")
	}
	if ordResp.RatedAt == nil || *ordResp.RatedAt == "" {
		t.Fatalf("expected non-empty rated_at")
	}

	// 2. Dry-run nudge preview
	customMsg := "亲，宝贝已自动发出，核验无误麻烦点一下确认收货哟~"
	rec = doJSON(t, router, http.MethodPost, fmt.Sprintf("/api/orders/%d/nudge", ordID), map[string]any{
		"dry_run":     true,
		"custom_text": customMsg,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/orders/%d/nudge = %d, body=%s", ordID, rec.Code, rec.Body.String())
	}
	var nudgeResp struct {
		OrderID   int64  `json:"order_id"`
		OrderNo   string `json:"order_no"`
		DryRun    bool   `json:"dry_run"`
		Sent      bool   `json:"sent"`
		NudgeText string `json:"nudge_text"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &nudgeResp); err != nil {
		t.Fatalf("decode nudge response: %v", err)
	}
	if nudgeResp.OrderID != ordID || nudgeResp.OrderNo != "ORD_NUDGE_001" {
		t.Fatalf("unexpected nudge order identity: %+v", nudgeResp)
	}
	if !nudgeResp.DryRun || nudgeResp.Sent {
		t.Fatalf("expected dry_run=true, sent=false, got %+v", nudgeResp)
	}
	if nudgeResp.NudgeText != customMsg {
		t.Fatalf("nudge_text = %q, want %q", nudgeResp.NudgeText, customMsg)
	}
}

func TestPhase2_WatchdogApplyStrategyAndProductsOOSFields(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// Create 1 supplier product and 1 stock product
	rec := doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "SUP_SKU_1",
		"name":              "上游货源商品1",
		"default_price_cny": 29.9,
		"delivery_mode":     "supplier",
		"oos_strategy":      "downshelf",
		"oos_hike_price_cny": 500,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/products supplier = %d, body=%s", rec.Code, rec.Body.String())
	}
	var supProd struct {
		ID              int64   `json:"id"`
		OOSStrategy     string  `json:"oos_strategy"`
		OOSHikePriceCNY float64 `json:"oos_hike_price_cny"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &supProd); err != nil {
		t.Fatalf("decode product: %v", err)
	}
	if supProd.OOSStrategy != "downshelf" || supProd.OOSHikePriceCNY != 500 {
		t.Fatalf("unexpected created product oos fields: %+v", supProd)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "STK_SKU_1",
		"name":              "本地库存商品1",
		"default_price_cny": 15.0,
		"delivery_mode":     "stock",
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/products stock = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Apply watchdog strategy globally to active supplier products
	rec = doJSON(t, router, http.MethodPost, "/api/watchdog/apply-strategy", map[string]any{
		"oos_strategy":       "price_hike",
		"oos_hike_price_cny": 999,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/watchdog/apply-strategy = %d, body=%s", rec.Code, rec.Body.String())
	}
	var applyResp struct {
		UpdatedProducts int64   `json:"updated_products"`
		OOSStrategy     string  `json:"oos_strategy"`
		OOSHikePriceCNY float64 `json:"oos_hike_price_cny"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &applyResp); err != nil {
		t.Fatalf("decode apply-strategy: %v", err)
	}
	if applyResp.UpdatedProducts != 1 || applyResp.OOSStrategy != "price_hike" || applyResp.OOSHikePriceCNY != 999 {
		t.Fatalf("unexpected apply-strategy response: %+v", applyResp)
	}

	// Verify watchdog status reflects oos_strategy
	rec = doJSON(t, router, http.MethodGet, "/api/watchdog/status", nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/watchdog/status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var wdStatus struct {
		OOSStrategy    string `json:"oos_strategy"`
		PriceProtected int    `json:"price_protected"`
		PriceRestored  int    `json:"price_restored"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wdStatus); err != nil {
		t.Fatalf("decode watchdog status: %v", err)
	}
	if wdStatus.OOSStrategy != "price_hike" {
		t.Fatalf("watchdog status oos_strategy = %q, want price_hike", wdStatus.OOSStrategy)
	}

	// Patch per-product oos_strategy
	rec = doJSON(t, router, http.MethodPatch, fmt.Sprintf("/api/products/%d", supProd.ID), map[string]any{
		"oos_strategy":       "alert_only",
		"oos_hike_price_cny": 888,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/products/%d = %d, body=%s", supProd.ID, rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &supProd); err != nil {
		t.Fatalf("decode patched product: %v", err)
	}
	if supProd.OOSStrategy != "alert_only" || supProd.OOSHikePriceCNY != 888 {
		t.Fatalf("unexpected patched product oos fields: %+v", supProd)
	}
}

func TestPhase2_CookieCloudRoundtripAndSettings(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	headers := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	// 1. Before credentials are generated, public endpoints must return 403
	rec := doJSON(t, router, http.MethodPost, "/api/public/cookiecloud/update", map[string]any{
		"uuid":      "anything",
		"encrypted": "abc",
	}, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unconfigured /api/public/cookiecloud/update = %d, want 403", rec.Code)
	}

	// 2. Generate credentials
	rec = doJSON(t, router, http.MethodPost, "/api/cookiecloud/generate-credentials", nil, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/cookiecloud/generate-credentials = %d, body=%s", rec.Code, rec.Body.String())
	}
	var creds struct {
		UUID          string `json:"uuid"`
		Password      string `json:"password"`
		PushServerURL string `json:"push_server_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &creds); err != nil {
		t.Fatalf("decode creds: %v", err)
	}
	if len(creds.UUID) != 32 || len(creds.Password) != 16 || creds.PushServerURL != "/api/public/cookiecloud" {
		t.Fatalf("unexpected generated credentials: %+v", creds)
	}

	// 3. Mismatched UUID -> 403
	rec = doJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/wrong-uuid", nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong uuid GET /get = %d, want 403", rec.Code)
	}

	// 4. Push encrypted CookieCloud payload to /api/public/cookiecloud/update
	plainPayload, _ := json.Marshal(map[string]any{
		"cookie_data": map[string]any{
			"goofish.com": []map[string]any{
				{"name": "unb", "value": "99887766", "domain": ".goofish.com", "path": "/"},
				{"name": "_m_h5_tk", "value": "token_abc_123456", "domain": ".goofish.com", "path": "/"},
				{"name": "x5sec", "value": "sec_cookie_val", "domain": ".goofish.com", "path": "/"},
			},
		},
		"local_storage_data": map[string]any{},
	})
	encrypted, err := xianyu.EncryptCookieCloudPayload(creds.UUID, creds.Password, plainPayload)
	if err != nil {
		t.Fatalf("EncryptCookieCloudPayload: %v", err)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/public/cookiecloud/update", map[string]any{
		"uuid":      creds.UUID,
		"encrypted": encrypted,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/public/cookiecloud/update = %d, body=%s", rec.Code, rec.Body.String())
	}
	var updResp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &updResp); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if updResp["action"] != "done" {
		t.Fatalf("update action = %q, want done", updResp["action"])
	}

	// 5. GET /api/public/cookiecloud/get/{uuid} roundtrip decrypt
	rec = doJSON(t, router, http.MethodGet, "/api/public/cookiecloud/get/"+creds.UUID, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/public/cookiecloud/get/%s = %d, body=%s", creds.UUID, rec.Code, rec.Body.String())
	}
	var getResp struct {
		Encrypted string `json:"encrypted"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode get response: %v", err)
	}
	if getResp.Encrypted == "" {
		t.Fatalf("expected non-empty encrypted payload from /get")
	}
	decrypted, err := xianyu.DecryptCookieCloudPayload(creds.UUID, creds.Password, getResp.Encrypted)
	if err != nil {
		t.Fatalf("DecryptCookieCloudPayload: %v", err)
	}
	if !strings.Contains(string(decrypted), "99887766") || !strings.Contains(string(decrypted), "sec_cookie_val") {
		t.Fatalf("decrypted payload missing expected cookies: %s", string(decrypted))
	}

	// 6. Verify Phase-2 Settings GET/PATCH
	rec = doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"confirm_nudge_enabled":    false,
		"confirm_nudge_hours":      36,
		"confirm_nudge_text":       "自定义催收话术",
		"watchdog_oos_strategy":    "price_hike",
		"watchdog_hike_price_cny":  1288,
		"cookiecloud_url":          "https://cc.example.com/",
		"clear_cookiecloud_password": true,
	}, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d, body=%s", rec.Code, rec.Body.String())
	}
	var setResp struct {
		ConfirmNudgeEnabled    bool    `json:"confirm_nudge_enabled"`
		ConfirmNudgeHours      int     `json:"confirm_nudge_hours"`
		ConfirmNudgeText       string  `json:"confirm_nudge_text"`
		WatchdogOOSStrategy    string  `json:"watchdog_oos_strategy"`
		WatchdogHikePriceCNY   float64 `json:"watchdog_hike_price_cny"`
		CookieCloudEnabled     bool    `json:"cookiecloud_enabled"`
		CookieCloudURL         string  `json:"cookiecloud_url"`
		CookieCloudUUID        string  `json:"cookiecloud_uuid"`
		CookieCloudPasswordSet bool    `json:"cookiecloud_password_set"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setResp); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if setResp.ConfirmNudgeEnabled != false || setResp.ConfirmNudgeHours != 36 || setResp.ConfirmNudgeText != "自定义催收话术" {
		t.Fatalf("unexpected nudge settings: %+v", setResp)
	}
	if setResp.WatchdogOOSStrategy != "price_hike" || setResp.WatchdogHikePriceCNY != 1288 {
		t.Fatalf("unexpected watchdog settings: %+v", setResp)
	}
	if !setResp.CookieCloudEnabled || setResp.CookieCloudURL != "https://cc.example.com" || setResp.CookieCloudUUID != creds.UUID || setResp.CookieCloudPasswordSet {
		t.Fatalf("unexpected cookiecloud settings: %+v", setResp)
	}
}
