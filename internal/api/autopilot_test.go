package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestAutolistSettingsAndOpportunitiesAPI(t *testing.T) {
	ctx := context.Background()
	srv, router, cfg := setupTestServer(t)
	_ = db.EnsureAutopilotMigrations(ctx, srv.Store.DB)

	// 1. GET /api/settings returns safe defaults (autolist_enabled=false).
	getReq := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	getReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings = %d: %s", getRec.Code, getRec.Body.String())
	}
	var initial map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &initial); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if initial["autolist_enabled"] != false {
		t.Fatalf("expected autolist_enabled=false default, got %v", initial["autolist_enabled"])
	}
	if initial["autolist_daily_cap"] != float64(2) || initial["autolist_online_cap"] != float64(25) {
		t.Fatalf("unexpected default caps: daily=%v online=%v", initial["autolist_daily_cap"], initial["autolist_online_cap"])
	}
	if initial["autolist_min_profit_cny"] != float64(5) || initial["autolist_min_margin_pct"] != float64(30) || initial["autolist_probe_after_min"] != float64(45) {
		t.Fatalf("unexpected default profit/margin/probe: %v / %v / %v", initial["autolist_min_profit_cny"], initial["autolist_min_margin_pct"], initial["autolist_probe_after_min"])
	}

	// 2. PUT /api/settings updates autolist fields independently of growth_autopilot_enabled.
	putBody, _ := json.Marshal(map[string]any{
		"autolist_enabled":        true,
		"autolist_daily_cap":      3,
		"autolist_online_cap":     20,
		"autolist_min_profit_cny": 8.5,
		"autolist_min_margin_pct": 35,
	})
	putReq := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(putBody))
	putReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings = %d: %s", putRec.Code, putRec.Body.String())
	}
	var updated map[string]any
	if err := json.Unmarshal(putRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated settings: %v", err)
	}
	if updated["autolist_enabled"] != true || updated["growth_autopilot_enabled"] != false {
		t.Fatalf("expected autolist=true and growth=false isolation, got %v / %v", updated["autolist_enabled"], updated["growth_autopilot_enabled"])
	}
	if updated["autolist_daily_cap"] != float64(3) || updated["autolist_online_cap"] != float64(20) {
		t.Fatalf("unexpected updated caps: %+v", updated)
	}

	// 3. Invalid bounds return 400.
	badBody, _ := json.Marshal(map[string]any{"autolist_daily_cap": 99})
	badReq := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(badBody))
	badReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid autolist_daily_cap, got %d: %s", badRec.Code, badRec.Body.String())
	}
	badProbeBody, _ := json.Marshal(map[string]any{"autolist_probe_after_min": 2})
	badProbeReq := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(badProbeBody))
	badProbeReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	badProbeReq.Header.Set("Content-Type", "application/json")
	badProbeRec := httptest.NewRecorder()
	router.ServeHTTP(badProbeRec, badProbeReq)
	if badProbeRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid autolist_probe_after_min, got %d: %s", badProbeRec.Code, badProbeRec.Body.String())
	}

	// 4. Seed supplier, opportunity_pool, online item, and category_blacklist; test GET /api/autopilot/opportunities.
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-api', 'APIShop', 'unb=1; _m_h5_tk=tok_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, 'on-1', 'Existing Online', 19.9, 'online', ?, ?)
	`, accID, nowStr, nowStr); err != nil {
		t.Fatalf("insert online item: %v", err)
	}
	supRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('MockSup', 'generic_http', 'https://example.com', '', '{}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := supRes.LastInsertId()
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, category_key, category_risk, cost_cny, suggested_price_cny,
			est_net_profit_cny, est_margin_pct, refund_risk_cny, demand_score, compliance_status,
			score, score_breakdown_json, status, listed_at, created_at, updated_at
		) VALUES
			(?, 'sku-cand', 'Figma Card', 'figma_card', 'safe', 8, 39.9, 25, 62, 0.64, 22, 'pass', 86.5, '{"profit_score":35,"demand_score":22,"compliance_score":15,"risk_score":14.5,"total_score":86.5}', 'candidate', NULL, ?, ?),
			(?, 'sku-listed', 'Done Card', 'done_card', 'safe', 6, 29.9, 18, 60, 0.48, 18, 'pass', 80.0, '{}', 'listed', ?, ?, ?)
	`, supID, nowStr, nowStr, supID, db.FormatUTCTime(nowUTC.Add(-5*time.Minute)), nowStr, nowStr); err != nil {
		t.Fatalf("insert opportunities: %v", err)
	}
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO category_blacklist (category_key, reason, created_at) VALUES ('bad_cat', '扣分', ?)
	`, nowStr); err != nil {
		t.Fatalf("insert blacklist: %v", err)
	}

	oppReq := httptest.NewRequest(http.MethodGet, "/api/autopilot/opportunities", nil)
	oppReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	oppRec := httptest.NewRecorder()
	router.ServeHTTP(oppRec, oppReq)
	if oppRec.Code != http.StatusOK {
		t.Fatalf("GET /api/autopilot/opportunities = %d: %s", oppRec.Code, oppRec.Body.String())
	}
	var oppResp struct {
		Items                 []map[string]any `json:"items"`
		Summary               map[string]any   `json:"summary"`
		BlacklistedCategories []map[string]any `json:"blacklisted_categories"`
	}
	if err := json.Unmarshal(oppRec.Body.Bytes(), &oppResp); err != nil {
		t.Fatalf("decode opportunities: %v", err)
	}
	if len(oppResp.Items) != 2 || len(oppResp.BlacklistedCategories) != 1 {
		t.Fatalf("unexpected counts: items=%d blacklisted_cats=%d", len(oppResp.Items), len(oppResp.BlacklistedCategories))
	}
	if oppResp.Summary["online_count"] != float64(1) || oppResp.Summary["listed_today"] != float64(1) {
		t.Fatalf("unexpected summary counts: %+v", oppResp.Summary)
	}
	if oppResp.Summary["candidate_count"] != float64(1) || oppResp.Summary["blacklisted_categories_count"] != float64(1) {
		t.Fatalf("unexpected summary statuses: %+v", oppResp.Summary)
	}
	if oppResp.Summary["remaining_today"] != float64(2) || oppResp.Summary["rules_autoclean_enabled"] != true || oppResp.Summary["rules_autogen_enabled"] != false {
		t.Fatalf("unexpected phase-a2 summary fields: %+v", oppResp.Summary)
	}
	if reasons, ok := oppResp.Summary["blocked_reasons"].([]any); !ok || len(reasons) == 0 {
		t.Fatalf("expected non-empty blocked_reasons, got %+v", oppResp.Summary["blocked_reasons"])
	}
	if oppResp.Items[0]["eligibility_reason"] == "" || oppResp.Items[0]["eligibility_reason"] == nil {
		t.Fatalf("expected eligibility_reason on opportunity item, got %+v", oppResp.Items[0])
	}

	// Filter by status=candidate
	filtReq := httptest.NewRequest(http.MethodGet, "/api/autopilot/opportunities?status=candidate", nil)
	filtReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	filtRec := httptest.NewRecorder()
	router.ServeHTTP(filtRec, filtReq)
	if filtRec.Code != http.StatusOK {
		t.Fatalf("GET filtered opportunities = %d: %s", filtRec.Code, filtRec.Body.String())
	}
	var filtResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(filtRec.Body.Bytes(), &filtResp)
	if len(filtResp.Items) != 1 || filtResp.Items[0]["upstream_sku"] != "sku-cand" {
		t.Fatalf("expected only sku-cand, got %+v", filtResp.Items)
	}

	// 5. POST /api/autopilot/scan runs cleanly (supplier has no catalog configured -> 0 scanned, ok=true).
	scanReq := httptest.NewRequest(http.MethodPost, "/api/autopilot/scan", nil)
	scanReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	scanRec := httptest.NewRecorder()
	router.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("POST /api/autopilot/scan = %d: %s", scanRec.Code, scanRec.Body.String())
	}
	var scanResp map[string]any
	if err := json.Unmarshal(scanRec.Body.Bytes(), &scanResp); err != nil {
		t.Fatalf("decode scan resp: %v", err)
	}
	if scanResp["ok"] != true {
		t.Fatalf("expected scan ok=true, got %+v", scanResp)
	}
}

func TestPatchProduct_FAQGuideOnly(t *testing.T) {
	ctx := context.Background()
	srv, router, cfg := setupTestServer(t)
	_ = db.EnsureAutopilotMigrations(ctx, srv.Store.DB)
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, min_profit_cny, active, created_at, updated_at)
		VALUES ('faq-sku', 'FAQ Prod', 'supplier', 'OLD_TPL', 9.5, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	pid, _ := res.LastInsertId()

	body, _ := json.Marshal(map[string]any{
		"delivery_template": "NEW_TPL {content}",
		"faq_guide":         "1. 免密验证码登录",
	})
	req := httptest.NewRequest(http.MethodPatch, "/api/products/"+strconv.FormatInt(pid, 10), bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/products = %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode product: %v", err)
	}
	if got["delivery_template"] != "NEW_TPL {content}" || got["faq_guide"] != "1. 免密验证码登录" {
		t.Fatalf("expected updated template & faq_guide, got %+v", got)
	}
	if got["min_profit_cny"] != float64(9.5) || got["sku_code"] != "faq-sku" || got["active"] != true {
		t.Fatalf("unrelated fields must remain unchanged: %+v", got)
	}
}
