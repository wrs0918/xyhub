package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestHandleEditItem_AutoCooldownConflictAndDryRun(t *testing.T) {
	ctx := context.Background()
	srv, router, cfg := setupTestServer(t)
	_ = db.EnsureAutopilotMigrations(ctx, srv.Store.DB)

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	recentEdit := db.FormatUTCTime(nowUTC.Add(-2 * 24 * time.Hour))

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-cd', 'CDShop', 'unb=1; _m_h5_tk=abc_1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	_, err = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, quantity, status, last_core_edit_at, created_at, updated_at)
		VALUES (?, 'item-cd-1', 'Cooldown Item', 29.9, 1, 'online', ?, ?, ?)
	`, accID, recentEdit, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert item: %v", err)
	}

	// 1. Auto source inside 7-day cooldown MUST be rejected with 409 COOLDOWN_ACTIVE
	body, _ := json.Marshal(map[string]any{
		"account_id": accID,
		"price_cny":  25.9,
		"source":     "autopilot",
	})
	req := httptest.NewRequest(http.MethodPatch, "/api/items/item-cd-1", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 COOLDOWN_ACTIVE, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode 409 resp: %v", err)
	}
	if resp["code"] != "COOLDOWN_ACTIVE" {
		t.Fatalf("expected code=COOLDOWN_ACTIVE, got %v", resp["code"])
	}
	if dl, _ := resp["cooldown_days_left"].(float64); dl < 1 {
		t.Fatalf("expected cooldown_days_left >= 1, got %v", resp["cooldown_days_left"])
	}

	// 2. Listing items exposes last_core_edit_at & cooldown_days_left
	listReq := httptest.NewRequest(http.MethodGet, "/api/items", nil)
	listReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list items = %d: %s", listRec.Code, listRec.Body.String())
	}
	var items []map[string]any
	if err := json.Unmarshal(listRec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode items: %v", err)
	}
	if len(items) != 1 || items[0]["last_core_edit_at"] == nil {
		t.Fatalf("expected item cooldown metadata, got %+v", items)
	}
	if dl, _ := items[0]["cooldown_days_left"].(float64); dl < 1 {
		t.Fatalf("expected cooldown_days_left >= 1, got %v", items[0]["cooldown_days_left"])
	}

	// 3. Dry run with autopilot source still succeeds (no mutation, preview only)
	dryBody, _ := json.Marshal(map[string]any{
		"account_id": accID,
		"price_cny":  25.9,
		"source":     "autopilot",
		"dry_run":    true,
	})
	dryReq := httptest.NewRequest(http.MethodPatch, "/api/items/item-cd-1", bytes.NewReader(dryBody))
	dryReq.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	dryReq.Header.Set("Content-Type", "application/json")
	dryRec := httptest.NewRecorder()
	router.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("expected dry_run 200 even during cooldown, got %d: %s", dryRec.Code, dryRec.Body.String())
	}
}
