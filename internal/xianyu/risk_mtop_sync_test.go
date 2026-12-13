package xianyu

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestMTOPCall_RiskGuardCircuitBreakerAndTieredRateLimit(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ret":["SUCCESS::ok"],"data":{}}`))
	}))
	defer srv.Close()

	guard := NewRiskGuard(80*time.Millisecond, nil)
	guard.readInterval = 25 * time.Millisecond
	cookie := "unb=10001; _m_h5_tk=tok123_1700000000000"

	// 1. Open circuit blocks PolishItem / ConfirmVirtualShipment / RateOrder before any HTTP call
	guard.OpenCircuit(42)
	opts := &MTOPOptions{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		RiskGuard:   guard,
		AccountDBID: 42,
	}
	if res := PolishItem(context.Background(), cookie, "999", opts); res.Success || res.Raw == nil || !res.Raw.RiskBlocked {
		t.Fatalf("expected PolishItem to be circuit-broken, got %+v", res)
	}
	if res := ConfirmVirtualShipment(context.Background(), cookie, "3316615754123013598", opts); res.Success || res.Raw == nil || !res.Raw.RiskBlocked {
		t.Fatalf("expected ConfirmVirtualShipment to be circuit-broken, got %+v", res)
	}
	if res := RateOrder(context.Background(), cookie, "3316615754123013598", "good", 1, opts); res.Success || res.Raw == nil || !res.Raw.RiskBlocked {
		t.Fatalf("expected RateOrder to be circuit-broken, got %+v", res)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls while circuit open, got %d", hits.Load())
	}

	// 2. Reset circuit -> consecutive write calls enforce write interval (~80ms)
	guard.Reset()
	t0 := time.Now()
	if res := PolishItem(context.Background(), cookie, "999", opts); !res.Success {
		t.Fatalf("1st PolishItem failed: %+v", res)
	}
	if res := PolishItem(context.Background(), cookie, "999", opts); !res.Success {
		t.Fatalf("2nd PolishItem failed: %+v", res)
	}
	if elapsed := time.Since(t0); elapsed < 70*time.Millisecond {
		t.Fatalf("expected 2 consecutive writes to be throttled >=70ms, took %v", elapsed)
	}

	// 3. Consecutive read calls use shorter read interval (~25ms), independent of write interval
	t1 := time.Now()
	if res := MTOPCall(context.Background(), cookie, "mtop.test.read", nil, opts); !res.Success {
		t.Fatalf("1st read failed: %+v", res)
	}
	if res := MTOPCall(context.Background(), cookie, "mtop.test.read", nil, opts); !res.Success {
		t.Fatalf("2nd read failed: %+v", res)
	}
	if elapsed := time.Since(t1); elapsed < 20*time.Millisecond {
		t.Fatalf("expected 2 consecutive reads to be throttled >=20ms, took %v", elapsed)
	}
}

func TestSyncAccountItems_BackfillsProductIDOnExistingRow(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	defer store.Close()

	resAcc, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('u10001', '测试卖家', 'unb=10001; _m_h5_tk=tok123_1700000000000', 1, '2026-12-13T00:00:00Z', '2026-12-13T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := resAcc.LastInsertId()

	resProd, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, title_keywords_json, active, created_at, updated_at)
		VALUES ('SKU-PRO', 'Pro会员', 29.9, 'stock', '["PRO会员"]', 1, '2026-12-13T00:00:00Z', '2026-12-13T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := resProd.LastInsertId()

	// Seed an existing platform_items row with product_id = NULL
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, quantity, status, created_at, updated_at)
		VALUES (?, '900001', '正版 PRO会员 30天', 29.9, 1, 'online', '2026-12-13T00:00:00Z', '2026-12-13T00:00:00Z')
	`, accID); err != nil {
		t.Fatalf("insert platform_items: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"ret": ["SUCCESS::调用成功"],
			"data": {
				"cardList": [
					{
						"cardData": {
							"id": "900001",
							"title": "正版 PRO会员 30天 自动发货",
							"priceInfo": {"price": "29.90"},
							"itemStatus": 0
						}
					}
				],
				"nextPage": false
			}
		}`))
	}))
	defer srv.Close()

	guard := NewRiskGuard(time.Millisecond, nil)
	_, err = SyncAccountItems(ctx, store, guard, accID, "online", 1, &MTOPOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("SyncAccountItems: %v", err)
	}

	var gotProdID sql.NullInt64
	if err := store.Reader().QueryRowContext(ctx, `SELECT product_id FROM platform_items WHERE account_id = ? AND item_id = '900001'`, accID).Scan(&gotProdID); err != nil {
		t.Fatalf("query platform_items: %v", err)
	}
	if !gotProdID.Valid || gotProdID.Int64 != prodID {
		t.Fatalf("expected product_id=%d to be backfilled, got %+v", prodID, gotProdID)
	}
}
