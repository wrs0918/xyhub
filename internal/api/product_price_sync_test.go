package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestQueryProducts_ListingPriceSummary(t *testing.T) {
	srv, _, _ := setupStockOpsTestEnv(t)
	ctx := context.Background()
	if err := db.EnsurePhase2Migrations(ctx, srv.Store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc1', 'Shop1', '', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	prodRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, active, created_at, updated_at)
		VALUES ('SKU-PRICE-1', '测试规则', 19.90, 'supplier', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := prodRes.LastInsertId()

	// 1) online item at 15.90
	// 2) online item OOS-protected at 999.00 with pre_oos_price_cny = 12.90 -> effective 12.90
	// 3) offline item at 5.00 -> must NOT be counted
	_, err = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, synced_at, created_at, updated_at)
		VALUES
		  (?, ?, 'item_online_1', '在售1', 15.90, 1, 'online', 0, NULL, ?, ?, ?),
		  (?, ?, 'item_online_oos', '在售缺货保护', 999.00, 1, 'online', 1, 12.90, ?, ?, ?),
		  (?, ?, 'item_offline_1', '已下架', 5.00, 1, 'offline', 0, NULL, ?, ?, ?)
	`,
		accID, prodID, nowStr, nowStr, nowStr,
		accID, prodID, nowStr, nowStr, nowStr,
		accID, prodID, nowStr, nowStr, nowStr,
	)
	if err != nil {
		t.Fatalf("insert platform_items: %v", err)
	}

	prods, err := srv.queryProducts(ctx, &prodID)
	if err != nil || len(prods) != 1 {
		t.Fatalf("queryProducts: err=%v len=%d", err, len(prods))
	}
	p := prods[0]
	if p.ListingOnlineCount != 2 {
		t.Fatalf("expected ListingOnlineCount=2, got %d", p.ListingOnlineCount)
	}
	if p.ListingMinPriceCNY == nil || math.Abs(*p.ListingMinPriceCNY-12.90) > 1e-6 {
		t.Fatalf("expected ListingMinPriceCNY=12.90, got %v", p.ListingMinPriceCNY)
	}
	if p.ListingMaxPriceCNY == nil || math.Abs(*p.ListingMaxPriceCNY-15.90) > 1e-6 {
		t.Fatalf("expected ListingMaxPriceCNY=15.90 (999 excluded), got %v", p.ListingMaxPriceCNY)
	}
}

func TestHandleSyncProductPrice(t *testing.T) {
	srv, handler, headers := setupStockOpsTestEnv(t)
	ctx := context.Background()
	if err := db.EnsurePhase2Migrations(ctx, srv.Store.DB); err != nil {
		t.Fatalf("EnsurePhase2Migrations: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc_sync', 'ShopSync', '', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	prodRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, active, created_at, updated_at)
		VALUES ('SKU-SYNC-1', '同步测试规则', 19.90, 'supplier', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := prodRes.LastInsertId()

	_, err = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, quantity, status, oos_protected, pre_oos_price_cny, synced_at, created_at, updated_at)
		VALUES
		  (?, ?, 'item_oos_sync', '缺货保护宝贝', 999.00, 1, 'online', 1, 19.90, ?, ?, ?),
		  (?, ?, 'item_normal_nocookie', '普通在售宝贝', 19.90, 1, 'online', 0, NULL, ?, ?, ?)
	`,
		accID, prodID, nowStr, nowStr, nowStr,
		accID, prodID, nowStr, nowStr, nowStr,
	)
	if err != nil {
		t.Fatalf("insert platform_items: %v", err)
	}

	// 1. Invalid price <= 0 returns 400
	badReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/products/%d/sync-price", prodID), bytes.NewBufferString(`{"price_cny":0}`))
	for k, v := range headers {
		badReq.Header.Set(k, v)
	}
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for price_cny=0, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Valid price updates default_price_cny, updates pre_oos_price_cny on OOS-protected item (skipped),
	//    and gracefully reports failed on the item without cookie (no panic).
	okReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/products/%d/sync-price", prodID), bytes.NewBufferString(`{"price_cny":24.9}`))
	for k, v := range headers {
		okReq.Header.Set(k, v)
	}
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid sync-price, got %d: %s", okRec.Code, okRec.Body.String())
	}

	var resp struct {
		OK       bool    `json:"ok"`
		PriceCNY float64 `json:"price_cny"`
		Updated  int     `json:"updated"`
		Skipped  int     `json:"skipped"`
		Failed   int     `json:"failed"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || math.Abs(resp.PriceCNY-24.9) > 1e-6 || resp.Skipped != 1 || resp.Failed != 1 {
		t.Fatalf("unexpected sync-price response: %+v", resp)
	}

	var defPrice, preOOS float64
	_ = srv.Store.Reader().QueryRowContext(ctx, `SELECT default_price_cny FROM products WHERE id = ?`, prodID).Scan(&defPrice)
	_ = srv.Store.Reader().QueryRowContext(ctx, `SELECT pre_oos_price_cny FROM platform_items WHERE item_id = 'item_oos_sync'`).Scan(&preOOS)
	if math.Abs(defPrice-24.9) > 1e-6 {
		t.Fatalf("expected products.default_price_cny=24.9, got %.2f", defPrice)
	}
	if math.Abs(preOOS-24.9) > 1e-6 {
		t.Fatalf("expected pre_oos_price_cny=24.9, got %.2f", preOOS)
	}
}
