package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestStage3P2_OrderStatusHelpersParityWithSummary(t *testing.T) {
	cases := []struct {
		raw       string
		bucket    string
		terminal  bool
		dispute   bool
		paidAwait bool
	}{
		{"待付款", "pending_pay", false, false, false},
		{"NOT_PAY", "pending_pay", false, false, false},
		{"wait_seller_send", "paid", false, false, true},
		{"买家已付款", "paid", false, false, true},
		{"等待买家确认收货", "shipped", false, false, false},
		{"待评价", "pending_rate", false, false, false},
		{"交易成功", "completed", false, false, false},
		{"售后中", "refunding", false, true, false},
		{"已退款", "refunded", true, false, false},
		{"交易关闭", "closed", true, false, false},
		{"unknown_custom_state", "", false, false, false},
	}

	for _, tc := range cases {
		if got := xianyu.ClassifyOrderStatusBucket(tc.raw); got != tc.bucket {
			t.Fatalf("ClassifyOrderStatusBucket(%q) = %q, want %q", tc.raw, got, tc.bucket)
		}
		if got := xianyu.IsTerminalClosedOrRefundedOrderStatus(tc.raw); got != tc.terminal {
			t.Fatalf("IsTerminalClosedOrRefundedOrderStatus(%q) = %v, want %v", tc.raw, got, tc.terminal)
		}
		if got := xianyu.IsActiveRefundDisputeOrderStatus(tc.raw); got != tc.dispute {
			t.Fatalf("IsActiveRefundDisputeOrderStatus(%q) = %v, want %v", tc.raw, got, tc.dispute)
		}
		if got := xianyu.IsPaidPendingShipOrderStatus(tc.raw); got != tc.paidAwait {
			t.Fatalf("IsPaidPendingShipOrderStatus(%q) = %v, want %v", tc.raw, got, tc.paidAwait)
		}
	}

	if !xianyu.ShouldTriggerAutoFulfill(&db.Order{Status: "wait_seller_send", Source: "live", IsHistory: false}) {
		t.Fatalf("expected wait_seller_send live order to trigger auto-fulfill")
	}
	if xianyu.ShouldTriggerAutoFulfill(&db.Order{Status: "wait_seller_send", Source: "history", IsHistory: false}) {
		t.Fatalf("expected history source order NOT to trigger auto-fulfill")
	}

	srv, h, authHdr := setupStockOpsTestEnv(t)
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-s3-status', 'Stage3StatusShop', 'unb=300; _m_h5_tk=a_1', 'personal', 1, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	seedStatuses := []string{
		"待付款",
		"买家已付款",
		"等待买家确认收货",
		"待评价",
		"交易成功",
		"售后中",
		"已退款",
		"交易关闭",
	}
	for idx, st := range seedStatuses {
		ono := fmt.Sprintf("ORD-S3-ST-%02d", idx+1)
		if _, err := srv.Store.DB.ExecContext(ctx, `
			INSERT INTO orders (
				account_id, order_no, item_title, buyer_id, amount, quantity, status, source, channel, is_history,
				order_created_at, created_at, updated_at
			) VALUES (?, ?, '状态聚合测试', 'b-s3', 10.0, 1, ?, 'live', 'xianyu', 0, ?, ?, ?)
		`, accID, ono, st, nowStr, nowStr, nowStr); err != nil {
			t.Fatalf("seed order %s (%s): %v", ono, st, err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/orders/summary", nil)
	for k, v := range authHdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/orders/summary code=%d body=%s", rr.Code, rr.Body.String())
	}

	var summary map[string]int
	if err := json.Unmarshal(rr.Body.Bytes(), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary["all"] != 8 || summary["pending_pay"] != 1 || summary["paid"] != 1 ||
		summary["shipped"] != 1 || summary["completed"] != 2 || summary["pending_rate"] != 2 ||
		summary["refunded"] != 2 || summary["closed"] != 1 || summary["abnormal"] != 1 {
		t.Fatalf("unexpected summary counts: %+v", summary)
	}
}

func TestStage3P2_PreparedContentHashBackfillInImportAndDedup(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	createRec := stockReq(t, h, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "SKU-S3-BF",
		"name":              "Stage3哈希回填测试",
		"default_price_cny": 9.9,
		"delivery_mode":     "stock",
		"delivery_template": "{{card}}",
	}, authHdr)
	if createRec.Code != http.StatusOK && createRec.Code != http.StatusCreated {
		t.Fatalf("create product: %d %s", createRec.Code, createRec.Body.String())
	}
	var createdProd productDTO
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdProd); err != nil {
		t.Fatalf("decode product: %v", err)
	}
	prodID := createdProd.ID

	// Insert legacy rows with empty content_hash:
	// - LEGACY-SOLD-01 (consumed, protected)
	// - LEGACY-AVAIL-01 (available)
	// - LEGACY-AVAIL-01 (duplicate available with empty hash)
	// - LEGACY-SOLD-01 (accidental unconsumed duplicate of already-sold card with empty hash)
	_, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, order_no, created_at, consumed_at)
		VALUES
			(?, 'LEGACY-SOLD-01', '', 'consumed', 'ORD-OLD-1', ?, ?),
			(?, 'LEGACY-AVAIL-01', '', 'available', '', ?, NULL),
			(?, 'LEGACY-AVAIL-01', '', 'available', '', ?, NULL),
			(?, 'LEGACY-SOLD-01', '', 'available', '', ?, NULL)
	`, prodID, nowStr, nowStr, prodID, nowStr, prodID, nowStr, prodID, nowStr)
	if err != nil {
		t.Fatalf("seed legacy empty-hash rows: %v", err)
	}

	// 1. Run dedup: should backfill hashes via prepared statement and remove the 2 unprotected duplicates!
	dedupReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/products/%d/stock/dedup", prodID), strings.NewReader(`{}`))
	for k, v := range authHdr {
		dedupReq.Header.Set(k, v)
	}
	dedupReq.Header.Set("Content-Type", "application/json")
	dedupRR := httptest.NewRecorder()
	h.ServeHTTP(dedupRR, dedupReq)
	if dedupRR.Code != http.StatusOK {
		t.Fatalf("POST stock/dedup code=%d body=%s", dedupRR.Code, dedupRR.Body.String())
	}
	var dedupResp struct {
		Removed        int `json:"removed"`
		AvailableCount int `json:"available_count"`
	}
	if err := json.Unmarshal(dedupRR.Body.Bytes(), &dedupResp); err != nil {
		t.Fatalf("decode dedup response: %v", err)
	}
	if dedupResp.Removed != 2 || dedupResp.AvailableCount != 1 {
		t.Fatalf("expected removed=2 available_count=1, got %+v", dedupResp)
	}

	// Verify zero rows have empty content_hash now
	var emptyHashes int
	if err := srv.Store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND TRIM(COALESCE(content_hash, '')) = ''
	`, prodID).Scan(&emptyHashes); err != nil {
		t.Fatalf("count empty hashes after dedup: %v", err)
	}
	if emptyHashes != 0 {
		t.Fatalf("expected 0 empty content_hash rows after dedup backfill, got %d", emptyHashes)
	}

	// Clear content_hash on remaining rows again to test handleBatchImportStock prepared backfill too!
	if _, err := srv.Store.DB.ExecContext(ctx, `UPDATE inventory_items SET content_hash = '' WHERE product_id = ?`, prodID); err != nil {
		t.Fatalf("reset content_hash for import backfill test: %v", err)
	}

	importBody := `{"content":"LEGACY-SOLD-01\nLEGACY-AVAIL-01\nBRAND-NEW-01"}`
	impReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prodID), strings.NewReader(importBody))
	for k, v := range authHdr {
		impReq.Header.Set(k, v)
	}
	impReq.Header.Set("Content-Type", "application/json")
	impRR := httptest.NewRecorder()
	h.ServeHTTP(impRR, impReq)
	if impRR.Code != http.StatusOK {
		t.Fatalf("POST stock import code=%d body=%s", impRR.Code, impRR.Body.String())
	}
	var impResp struct {
		Imported          int `json:"imported"`
		SkippedDuplicates int `json:"skipped_duplicates"`
		AvailableCount    int `json:"available_count"`
	}
	if err := json.Unmarshal(impRR.Body.Bytes(), &impResp); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if impResp.Imported != 1 || impResp.SkippedDuplicates != 2 || impResp.AvailableCount != 2 {
		t.Fatalf("expected imported=1 skipped_duplicates=2 available_count=2, got %+v", impResp)
	}
	if err := srv.Store.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND TRIM(COALESCE(content_hash, '')) = ''
	`, prodID).Scan(&emptyHashes); err != nil {
		t.Fatalf("count empty hashes after import: %v", err)
	}
	if emptyHashes != 0 {
		t.Fatalf("expected 0 empty content_hash rows after import backfill, got %d", emptyHashes)
	}
}

func TestStage3P2_StructuredAPILogMiddleware_RedactionAndLevels(t *testing.T) {
	_, h, authHdr := setupStockOpsTestEnv(t)

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	testLogger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(testLogger)
	t.Cleanup(func() {
		slog.SetDefault(prevLogger)
	})

	// 1. 200 GET /api/health should not emit mutation/error noise
	healthReq := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	healthRR := httptest.NewRecorder()
	h.ServeHTTP(healthRR, healthReq)
	if healthRR.Code != http.StatusOK {
		t.Fatalf("GET /api/health code=%d", healthRR.Code)
	}
	if strings.TrimSpace(logBuf.String()) != "" {
		t.Fatalf("expected 200 GET /api/health to emit zero info logs, got: %s", logBuf.String())
	}

	// 2. Public relogin & cookiecloud & webhook requests with secrets in path and query
	secretReloginTok := "SUPER_SECRET_RELOGIN_TOK_918273"
	secretQueryTok := "QUERY_TOK_SECRET_554433"
	secretUniqueCode := "DIGI_UC_SECRET_778899"
	reloginURL := fmt.Sprintf("/api/public/relogin/%s/qr/start?token=%s&uniquecode=%s&page=2", secretReloginTok, secretQueryTok, secretUniqueCode)
	relReq := httptest.NewRequest(http.MethodPost, reloginURL, strings.NewReader(`{}`))
	relRR := httptest.NewRecorder()
	h.ServeHTTP(relRR, relReq)

	secretCCUUID := "CC_SECRET_UUID_112233"
	secretAPIKey := "MY_RAW_API_KEY_667788"
	ccURL := fmt.Sprintf("/api/public/cookiecloud/get/%s?api_key=%s", secretCCUUID, secretAPIKey)
	ccReq := httptest.NewRequest(http.MethodGet, ccURL, nil)
	ccRR := httptest.NewRecorder()
	h.ServeHTTP(ccRR, ccReq)

	// 3. Authenticated mutation POST /api/products -> 200/201 INFO log
	prodReq := httptest.NewRequest(http.MethodPost, "/api/products", strings.NewReader(`{"sku_code":"SKU-LOG-TEST","name":"日志测试商品","price":1.5,"delivery_mode":"stock"}`))
	for k, v := range authHdr {
		prodReq.Header.Set(k, v)
	}
	prodReq.Header.Set("Content-Type", "application/json")
	prodRR := httptest.NewRecorder()
	h.ServeHTTP(prodRR, prodReq)
	if prodRR.Code != http.StatusOK && prodRR.Code != http.StatusCreated {
		t.Fatalf("POST /api/products code=%d body=%s", prodRR.Code, prodRR.Body.String())
	}

	logged := logBuf.String()
	for _, secret := range []string{secretReloginTok, secretQueryTok, secretUniqueCode, secretCCUUID, secretAPIKey} {
		if strings.Contains(logged, secret) {
			t.Fatalf("SECURITY VIOLATION: secret %q leaked into structured HTTP log output: %s", secret, logged)
		}
	}
	if !strings.Contains(logged, `"http api client error"`) {
		t.Fatalf("expected 'http api client error' log entry, got: %s", logged)
	}
	if !strings.Contains(logged, `"/api/public/relogin/***/qr/start"`) {
		t.Fatalf("expected redacted relogin path in log output, got: %s", logged)
	}
	if !strings.Contains(logged, `"token=***&uniquecode=***&page=2"`) {
		t.Fatalf("expected redacted query preserving non-sensitive params in log output, got: %s", logged)
	}
	if !strings.Contains(logged, `"http api mutation"`) || !strings.Contains(logged, `"/api/products"`) {
		t.Fatalf("expected 'http api mutation' log entry for POST /api/products, got: %s", logged)
	}
}

func BenchmarkStage3P2_BatchImportDryRun500(b *testing.B) {
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(prevLogger) })

	ctx := context.Background()
	cfg := config.DefaultSettings()
	cfg.APIToken = "bench-admin-token"
	cfg.DataDir = b.TempDir()
	cfg.UploadsDir = cfg.DataDir + "/uploads"

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		b.Fatalf("open bench db: %v", err)
	}
	b.Cleanup(func() { _ = store.Close() })
	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		b.Fatalf("stock migrations: %v", err)
	}
	if err := db.EnsureRefactorMigrations(ctx, store.DB); err != nil {
		b.Fatalf("refactor migrations: %v", err)
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	pRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-BENCH-500', 'Bench500', 9.9, 'stock', '{{card}}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		b.Fatalf("insert bench product: %v", err)
	}
	prodID, _ := pRes.LastInsertId()

	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		b.Fatalf("begin seed tx: %v", err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, order_no, created_at)
		VALUES (?, ?, ?, 'available', '', ?)
	`)
	if err != nil {
		b.Fatalf("prepare seed stmt: %v", err)
	}
	for i := 0; i < 500; i++ {
		line, hash, _ := NormalizeStockLine(fmt.Sprintf("EXISTING-BENCH-CARD-%04d", i))
		if _, err := stmt.ExecContext(ctx, prodID, line, hash, nowStr); err != nil {
			b.Fatalf("seed row %d: %v", i, err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit seed tx: %v", err)
	}

	var lines []string
	for i := 250; i < 750; i++ {
		lines = append(lines, fmt.Sprintf("EXISTING-BENCH-CARD-%04d", i))
	}
	payloadBytes, _ := json.Marshal(map[string]any{
		"dry_run": true,
		"lines":   lines,
	})

	srv := NewServer(cfg, store, nil)
	h := srv.Router()
	urlPath := fmt.Sprintf("/api/products/%d/stock", prodID)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(http.MethodPost, urlPath, bytes.NewReader(payloadBytes))
		req.Header.Set("Authorization", "Bearer bench-admin-token")
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			b.Fatalf("unexpected status %d: %s", rr.Code, rr.Body.String())
		}
	}
}
