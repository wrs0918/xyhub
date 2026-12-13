package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestSupplierProductTestDeliveryUsesLocalCardFirst(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	if err := db.EnsurePhase2Migrations(ctx, srv.Store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations: %v", err)
	}
	if err := db.EnsureStockOpsMigrations(ctx, srv.Store.DB); err != nil {
		t.Fatalf("EnsureStockOpsMigrations: %v", err)
	}

	// Insert an unreachable supplier (would fail DryRunDelivery if called).
	supRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('UnreachableSup', 'generic_http', 'http://127.0.0.1:1', 'k', '{}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := supRes.LastInsertId()

	prodRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('framer-1y', 'Framer AI 1年', 45.9, 'supplier', '您的激活码：{{content}}', ?, '999', 1, ?, ?)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := prodRes.LastInsertId()

	// Add 1 available local card.
	if _, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, status, created_at)
		VALUES (?, 'FRAMER-ACT-123456', 'available', ?)
	`, prodID, nowStr); err != nil {
		t.Fatalf("insert inventory_items: %v", err)
	}

	rec := doJSON(t, router, http.MethodPost, "/api/products/"+strconv.FormatInt(prodID, 10)+"/test-delivery", map[string]any{
		"amount_cny": 45.9,
	}, authHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST test-delivery status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		OK            bool   `json:"ok"`
		Mode          string `json:"mode"`
		Available     int    `json:"available"`
		Message       string `json:"message"`
		SampleContent string `json:"sample_content"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v body=%s", err, rec.Body.String())
	}
	if !resp.OK {
		t.Fatalf("expected ok=true, got false: %+v", resp)
	}
	if resp.Mode != "stock" {
		t.Fatalf("expected mode=stock, got %q", resp.Mode)
	}
	if resp.Available != 1 {
		t.Fatalf("expected available=1, got %d", resp.Available)
	}
	if !strings.Contains(resp.Message, "货源代发规则·卡密优先") {
		t.Fatalf("unexpected message: %q", resp.Message)
	}
	if !strings.Contains(resp.SampleContent, "您的激活码：") || strings.Contains(resp.SampleContent, "FRAMER-ACT-123456") {
		t.Fatalf("expected masked sample content with template, got %q", resp.SampleContent)
	}
}
