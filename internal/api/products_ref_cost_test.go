package api_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestPatchProductRebaselinesPriceRefCost(t *testing.T) {
	srv, router, cfg := setupTestServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	if err := db.EnsurePhase2Migrations(ctx, srv.Store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations: %v", err)
	}

	res, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, upstream_cost_cny, price_ref_cost_cny, active, created_at, updated_at)
		VALUES ('figma-ref', 'Figma', 39.9, 'supplier', 24.85, 20.0, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	rec := doJSON(t, router, http.MethodPatch, "/api/products/"+strconv.FormatInt(prodID, 10), map[string]any{
		"default_price_cny": 45.9,
	}, authHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH product status=%d body=%s", rec.Code, rec.Body.String())
	}

	var refCost float64
	if err := srv.Store.Reader().QueryRowContext(ctx, `SELECT price_ref_cost_cny FROM products WHERE id = ?`, prodID).Scan(&refCost); err != nil {
		t.Fatalf("query price_ref_cost_cny: %v", err)
	}
	if refCost != 24.85 {
		t.Fatalf("price_ref_cost_cny = %v, want 24.85 (upstream_cost_cny)", refCost)
	}
}
