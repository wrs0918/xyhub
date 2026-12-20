package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/security"
)

func setupStockOpsTestEnv(t *testing.T) (*Server, http.Handler, map[string]string) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureStockOpsMigrations: %v", err)
	}

	cfg := config.DefaultSettings()
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "stockops-secret-pass"
	cfg.APIToken = "xy_stockops_test_token"
	cfg.DataDir = t.TempDir()
	cfg.UploadsDir = cfg.DataDir + "/uploads"

	mockFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>spa</body></html>")},
	}
	srv := NewServer(cfg, store, &Options{WebFS: mockFS})
	baseRouter := srv.Router()

	// Use srv.Router() directly once central server.go routes are wired;
	// fall back to mounting the identical admin-protected routes if server.go is still unwired.
	probeReq := httptest.NewRequest(http.MethodGet, "/api/products/1/stock/export", nil)
	probeRec := httptest.NewRecorder()
	baseRouter.ServeHTTP(probeRec, probeReq)

	var handler http.Handler = baseRouter
	if probeRec.Code != http.StatusUnauthorized {
		r := chi.NewRouter()
		r.Route("/api", func(apiR chi.Router) {
			apiR.Use(security.RequireAdmin(srv.Store, srv.Cfg))
			apiR.Get("/products", srv.handleListProducts)
			apiR.Post("/products", srv.handleCreateProduct)
			apiR.Patch("/products/{id}", srv.handlePatchProduct)
			apiR.Put("/products/{id}", srv.handlePatchProduct)
			apiR.Delete("/products/{id}", srv.handleDeleteProduct)
			apiR.Post("/products/{id}/test-delivery", srv.handleTestProductDelivery)
			apiR.Get("/products/{id}/stock", srv.handleListStock)
			apiR.Post("/products/{id}/stock", srv.handleBatchImportStock)
			apiR.Delete("/products/{id}/stock", srv.handlePurgeStock)
			apiR.Post("/products/{id}/stock/dedup", srv.handleDedupStock)
			apiR.Get("/products/{id}/stock/export", srv.handleExportStock)
			apiR.Post("/products/{id}/stock/purge", srv.handlePurgeStock)
			apiR.Get("/inventory", srv.handleListStock)
			apiR.Post("/inventory", srv.handleBatchImportStock)
			apiR.Post("/inventory/dedup", srv.handleDedupStock)
			apiR.Get("/inventory/export", srv.handleExportStock)
			apiR.Post("/inventory/purge", srv.handlePurgeStock)
			apiR.Get("/audit-logs", srv.handleAuditLogs)
		})
		handler = r
	}

	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	return srv, handler, authHdr
}

func stockReq(t *testing.T, h http.Handler, method, path string, body any, hdrs map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestProperty_BatchImportAndDedupIdempotency verifies across 35 randomized trials that:
//  1. Multi-batch imports (using `lines`, `items`, and `content` with CRLF/whitespace noise,
//     intra-batch duplicates, and cross-batch overlapping keys) always converge to the exact
//     unique set of card-keys with 0 duplicates.
//  2. When duplicates exist (via `skip_duplicates: false` or legacy rows with empty `content_hash`),
//     `POST /api/products/{id}/stock/dedup` removes all duplicate unconsumed rows while strictly
//     keeping the earliest ID per unique key, never touching consumed rows, and remaining idempotent
//     on repeated calls.
func TestProperty_BatchImportAndDedupIdempotency(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	rng := rand.New(rand.NewSource(2026120599))
	ctx := context.Background()

	for trial := 0; trial < 35; trial++ {
		rec := stockReq(t, h, http.MethodPost, "/api/products", map[string]any{
			"sku_code":            fmt.Sprintf("DEDUP-PROP-%d", trial),
			"name":                fmt.Sprintf("Dedup Property %d", trial),
			"default_price_cny":   29.9,
			"min_price_cny":       19.9,
			"low_stock_threshold": 5,
			"delivery_mode":       "stock",
		}, authHdr)
		if rec.Code != http.StatusOK {
			t.Fatalf("trial %d create product: %d %s", trial, rec.Code, rec.Body.String())
		}
		var prod productDTO
		_ = json.Unmarshal(rec.Body.Bytes(), &prod)

		uniqueCount := 3 + rng.Intn(22)
		uniquePool := make([]string, uniqueCount)
		expectedSet := make(map[string]struct{}, uniqueCount)
		for i := 0; i < uniqueCount; i++ {
			key := fmt.Sprintf("CARD-%d-%03d-secret,val=%d", trial, i, rng.Intn(100000))
			uniquePool[i] = key
			expectedSet[key] = struct{}{}
		}

		// Pre-insert a consumed historical item using uniquePool[0] to prove already-sold
		// historical card codes BLOCK re-import (never re-sold to a second buyer!) and NEVER
		// get deleted by dedup.
		soldKey := uniquePool[0]
		expectedAvailCount := len(expectedSet) - 1
		nowStr := db.FormatUTCTime(db.NowUTC())
		_, startHash, _ := NormalizeStockLine(soldKey)
		_, err := srv.Store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, status, order_no, consumed_at, created_at)
			VALUES (?, ?, ?, 'consumed', 'ORD-HIST-1', ?, ?)
		`, prod.ID, soldKey, startHash, nowStr, nowStr)
		if err != nil {
			t.Fatalf("trial %d insert consumed row: %v", trial, err)
		}

		// Phase A: 3 overlapping batches with skip_duplicates=true (default)
		totalImported := 0
		totalSkipped := 0
		totalSubmittedNonEmpty := 0
		seenGlobalAvail := make(map[string]struct{})

		for b := 0; b < 3; b++ {
			batchSize := 4 + rng.Intn(20)
			batchLines := make([]string, 0, batchSize+2)
			for j := 0; j < batchSize; j++ {
				chosen := uniquePool[rng.Intn(len(uniquePool))]
				totalSubmittedNonEmpty++
				if chosen != soldKey {
					seenGlobalAvail[chosen] = struct{}{}
				}
				// Add random whitespace / CRLF padding noise
				switch j % 4 {
				case 0:
					batchLines = append(batchLines, "  "+chosen+"\r")
				case 1:
					batchLines = append(batchLines, "\t"+chosen+"  ")
				default:
					batchLines = append(batchLines, chosen)
				}
			}
			batchLines = append(batchLines, "", "   \r")

			var payload map[string]any
			switch b % 3 {
			case 0:
				payload = map[string]any{"lines": batchLines, "batch_tag": fmt.Sprintf("b-%d", b)}
			case 1:
				payload = map[string]any{"items": batchLines, "batch_tag": fmt.Sprintf("b-%d", b)}
			default:
				payload = map[string]any{"content": strings.Join(batchLines, "\r\n")}
			}

			iRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prod.ID), payload, authHdr)
			if iRec.Code != http.StatusOK {
				t.Fatalf("trial %d batch %d import failed: %d %s", trial, b, iRec.Code, iRec.Body.String())
			}
			var iResp struct {
				Imported          int `json:"imported"`
				SkippedDuplicates int `json:"skipped_duplicates"`
				AvailableCount    int `json:"available_count"`
			}
			_ = json.Unmarshal(iRec.Body.Bytes(), &iResp)
			totalImported += iResp.Imported
			totalSkipped += iResp.SkippedDuplicates
			if iResp.AvailableCount != len(seenGlobalAvail) {
				t.Fatalf("trial %d batch %d available_count=%d, want %d", trial, b, iResp.AvailableCount, len(seenGlobalAvail))
			}
		}

		// Import entire uniquePool one final time to guarantee full coverage of uniquePool[1..]
		fullRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prod.ID), map[string]any{
			"lines": uniquePool,
		}, authHdr)
		if fullRec.Code != http.StatusOK {
			t.Fatalf("trial %d final import: %d %s", trial, fullRec.Code, fullRec.Body.String())
		}
		var fullResp struct {
			Imported          int `json:"imported"`
			SkippedDuplicates int `json:"skipped_duplicates"`
			AvailableCount    int `json:"available_count"`
		}
		_ = json.Unmarshal(fullRec.Body.Bytes(), &fullResp)
		totalImported += fullResp.Imported
		totalSkipped += fullResp.SkippedDuplicates
		totalSubmittedNonEmpty += len(uniquePool)

		if totalImported != expectedAvailCount {
			t.Fatalf("trial %d totalImported=%d, want %d (soldKey must be skipped)", trial, totalImported, expectedAvailCount)
		}
		if totalImported+totalSkipped != totalSubmittedNonEmpty {
			t.Fatalf("trial %d accounting mismatch: imported(%d)+skipped(%d) != submitted(%d)",
				trial, totalImported, totalSkipped, totalSubmittedNonEmpty)
		}

		// Record earliest unconsumed ID for each unsold key before injecting forced duplicates
		earliestIDByKey := make(map[string]int64, expectedAvailCount)
		rows, _ := srv.Store.DB.QueryContext(ctx, `SELECT id, content FROM inventory_items WHERE product_id = ? AND consumed_at IS NULL ORDER BY id ASC`, prod.ID)
		for rows.Next() {
			var id int64
			var c string
			if rows.Scan(&id, &c) == nil {
				earliestIDByKey[c] = id
			}
		}
		_ = rows.Close()
		if _, leakedSold := earliestIDByKey[soldKey]; leakedSold {
			t.Fatalf("trial %d historical consumed key %q was re-imported into unconsumed pool!", trial, soldKey)
		}

		// Phase B: Force-insert duplicates via skip_duplicates=false AND legacy empty-hash row
		extraDups := make([]string, 0, 8)
		for k := 0; k < 5; k++ {
			extraDups = append(extraDups, uniquePool[rng.Intn(len(uniquePool))])
		}
		forceRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prod.ID), map[string]any{
			"lines":           extraDups,
			"skip_duplicates": false,
		}, authHdr)
		if forceRec.Code != http.StatusOK {
			t.Fatalf("trial %d force import: %d", trial, forceRec.Code)
		}
		// Legacy row with empty content_hash duplicating soldKey
		_, _ = srv.Store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, created_at)
			VALUES (?, ?, '', ?)
		`, prod.ID, soldKey, nowStr)

		// Run One-Click Dedup
		dRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock/dedup", prod.ID), nil, authHdr)
		if dRec.Code != http.StatusOK {
			t.Fatalf("trial %d dedup failed: %d %s", trial, dRec.Code, dRec.Body.String())
		}
		var dResp struct {
			Removed        int `json:"removed"`
			AvailableCount int `json:"available_count"`
		}
		_ = json.Unmarshal(dRec.Body.Bytes(), &dResp)
		if dResp.Removed != len(extraDups)+1 {
			t.Fatalf("trial %d dedup removed=%d, want %d", trial, dResp.Removed, len(extraDups)+1)
		}
		if dResp.AvailableCount != expectedAvailCount {
			t.Fatalf("trial %d dedup available_count=%d, want %d", trial, dResp.AvailableCount, expectedAvailCount)
		}

		// Idempotency: 2nd dedup removes 0
		dRec2 := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock/dedup", prod.ID), nil, authHdr)
		var dResp2 struct {
			Removed        int `json:"removed"`
			AvailableCount int `json:"available_count"`
		}
		_ = json.Unmarshal(dRec2.Body.Bytes(), &dResp2)
		if dResp2.Removed != 0 || dResp2.AvailableCount != expectedAvailCount {
			t.Fatalf("trial %d second dedup not idempotent: %+v", trial, dResp2)
		}

		// Verify kept IDs are strictly the earliest IDs and soldKey is absent from available pool
		rowsAfter, _ := srv.Store.DB.QueryContext(ctx, `SELECT id, content FROM inventory_items WHERE product_id = ? AND consumed_at IS NULL ORDER BY id ASC`, prod.ID)
		keptCount := 0
		for rowsAfter.Next() {
			var id int64
			var c string
			if rowsAfter.Scan(&id, &c) == nil {
				keptCount++
				if wantID := earliestIDByKey[c]; id != wantID {
					t.Fatalf("trial %d key %q kept id=%d, want earliest id=%d", trial, c, id, wantID)
				}
			}
		}
		_ = rowsAfter.Close()
		if keptCount != expectedAvailCount {
			t.Fatalf("trial %d keptCount=%d, want %d", trial, keptCount, expectedAvailCount)
		}

		// Verify historical consumed row is still intact
		var consumedStillThere int
		_ = srv.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND consumed_at IS NOT NULL`, prod.ID).Scan(&consumedStillThere)
		if consumedStillThere != 1 {
			t.Fatalf("trial %d consumed audit row lost: count=%d", trial, consumedStillThere)
		}
	}
}

// TestProperty_ExpiryFilterAndPurgeInvariants verifies across 35 randomized trials that:
//  1. Expired items (including same-day expired 5 minutes ago in RFC3339 '+00:00', 'Z',
//     and SQLite ' ' formats) NEVER count as `available` in `/api/products`, `/api/inventory`,
//     `/api/products/{id}/test-delivery`, or TXT `available` export.
//  2. Purging `scope="expired"` removes 100% of expired unconsumed items while leaving
//     unexpired and consumed order-evidence rows completely untouched.
//  3. Deleting by `ids` without `force_consumed` never deletes consumed audit rows.
func TestProperty_ExpiryFilterAndPurgeInvariants(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	rng := rand.New(rand.NewSource(2026120577))
	ctx := context.Background()

	for trial := 0; trial < 35; trial++ {
		rec := stockReq(t, h, http.MethodPost, "/api/products", map[string]any{
			"sku_code":          fmt.Sprintf("EXP-PROP-%d", trial),
			"name":              fmt.Sprintf("Expiry Property %d", trial),
			"default_price_cny": 39.9,
			"delivery_mode":     "stock",
		}, authHdr)
		if rec.Code != http.StatusOK {
			t.Fatalf("trial %d create product: %d", trial, rec.Code)
		}
		var prod productDTO
		_ = json.Unmarshal(rec.Body.Bytes(), &prod)

		now := db.NowUTC()
		nowStr := db.FormatUTCTime(now)

		nNoExp := rng.Intn(8)
		nFutureExp := 1 + rng.Intn(8)
		nPastExp := 1 + rng.Intn(10)
		nConsumed := 1 + rng.Intn(6)

		seq := 0
		var availIDs, consumedIDs []int64

		// Class A: Unconsumed, no expiry
		for i := 0; i < nNoExp; i++ {
			seq++
			line, hash, _ := NormalizeStockLine(fmt.Sprintf("NOEXP-%d-%d", trial, seq))
			r, _ := srv.Store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, created_at) VALUES (?, ?, ?, ?)`,
				prod.ID, line, hash, nowStr)
			id, _ := r.LastInsertId()
			availIDs = append(availIDs, id)
		}

		// Class B: Unconsumed, future expiry (including same-day +10m and multi-day)
		for i := 0; i < nFutureExp; i++ {
			seq++
			line, hash, _ := NormalizeStockLine(fmt.Sprintf("FUTEXP-%d-%d", trial, seq))
			fut := now.Add(time.Duration(10+rng.Intn(7200)) * time.Minute)
			var expStr string
			if i%2 == 0 {
				expStr = db.FormatUTCTime(fut)
			} else {
				expStr = fut.UTC().Format(time.RFC3339)
			}
			r, _ := srv.Store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
				prod.ID, line, hash, expStr, nowStr)
			id, _ := r.LastInsertId()
			availIDs = append(availIDs, id)
		}

		// Class C: Unconsumed, expired (specifically testing same-day 5 min ago across 3 formats!)
		for i := 0; i < nPastExp; i++ {
			seq++
			line, hash, _ := NormalizeStockLine(fmt.Sprintf("PASTEXP-%d-%d", trial, seq))
			var past time.Time
			if i%2 == 0 {
				past = now.Add(-5 * time.Minute) // Same-day expired 5 min ago!
			} else {
				past = now.Add(-time.Duration(1+rng.Intn(72)) * time.Hour)
			}
			var expStr string
			switch i % 3 {
			case 0:
				expStr = db.FormatUTCTime(past) // 'T...+00:00'
			case 1:
				expStr = past.UTC().Format(time.RFC3339) // 'T...Z'
			default:
				expStr = past.UTC().Format("2006-01-02 15:04:05") // SQLite space
			}
			_, _ = srv.Store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
				prod.ID, line, hash, expStr, nowStr)
		}

		// Class D: Consumed (with past & future expires_at — must always be 'consumed', never purged)
		for i := 0; i < nConsumed; i++ {
			seq++
			line, hash, _ := NormalizeStockLine(fmt.Sprintf("CONSUMED-%d-%d", trial, seq))
			pastExp := db.FormatUTCTime(now.Add(-2 * time.Hour))
			r, _ := srv.Store.DB.ExecContext(ctx, `
				INSERT INTO inventory_items (product_id, content, content_hash, expires_at, order_no, consumed_at, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)
			`, prod.ID, line, hash, pastExp, fmt.Sprintf("ORD-%d-%d", trial, i), nowStr, nowStr)
			id, _ := r.LastInsertId()
			consumedIDs = append(consumedIDs, id)
		}

		wantAvail := nNoExp + nFutureExp
		wantExpired := nPastExp
		wantConsumed := nConsumed
		wantTotal := wantAvail + wantExpired + wantConsumed

		// 1. Check /api/products stock counts
		pListRec := stockReq(t, h, http.MethodGet, "/api/products", nil, authHdr)
		var pList []productDTO
		_ = json.Unmarshal(pListRec.Body.Bytes(), &pList)
		var foundProd *productDTO
		for i := range pList {
			if pList[i].ID == prod.ID {
				foundProd = &pList[i]
				break
			}
		}
		if foundProd == nil {
			t.Fatalf("trial %d product %d missing from /api/products", trial, prod.ID)
		}
		if foundProd.StockAvailable != wantAvail || foundProd.StockExpired != wantExpired || foundProd.StockUsed != wantConsumed {
			t.Fatalf("trial %d product counts mismatch: got avail=%d exp=%d used=%d, want %d/%d/%d",
				trial, foundProd.StockAvailable, foundProd.StockExpired, foundProd.StockUsed, wantAvail, wantExpired, wantConsumed)
		}

		// 2. Check /api/inventory?product_id=...&status=expired
		invRec := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/inventory?product_id=%d&status=expired", prod.ID), nil, authHdr)
		var invResp struct {
			Counts map[string]int `json:"counts"`
			Items  []stockItemDTO `json:"items"`
		}
		_ = json.Unmarshal(invRec.Body.Bytes(), &invResp)
		if invResp.Counts["all"] != wantTotal || invResp.Counts["available"] != wantAvail ||
			invResp.Counts["expired"] != wantExpired || invResp.Counts["consumed"] != wantConsumed {
			t.Fatalf("trial %d inventory counts=%+v, want all=%d avail=%d exp=%d cons=%d",
				trial, invResp.Counts, wantTotal, wantAvail, wantExpired, wantConsumed)
		}
		if len(invResp.Items) != wantExpired {
			t.Fatalf("trial %d expired items len=%d, want %d", trial, len(invResp.Items), wantExpired)
		}
		for _, it := range invResp.Items {
			if !it.Expired || it.Consumed || it.Status != "expired" {
				t.Fatalf("trial %d unexpected expired item flags: %+v", trial, it)
			}
		}

		// 3. Check dry-run test-delivery excludes expired items
		tdRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/test-delivery", prod.ID), nil, authHdr)
		var tdResp struct {
			Available int `json:"available"`
			Expired   int `json:"expired"`
		}
		_ = json.Unmarshal(tdRec.Body.Bytes(), &tdResp)
		if tdResp.Available != wantAvail || tdResp.Expired != wantExpired {
			t.Fatalf("trial %d test-delivery got avail=%d exp=%d, want %d/%d", trial, tdResp.Available, tdResp.Expired, wantAvail, wantExpired)
		}

		// 4. Purge expired items
		purgeRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock/purge", prod.ID), map[string]any{
			"scope": "expired",
		}, authHdr)
		if purgeRec.Code != http.StatusOK {
			t.Fatalf("trial %d purge expired failed: %d %s", trial, purgeRec.Code, purgeRec.Body.String())
		}
		var purgeResp struct {
			Deleted        int `json:"deleted"`
			AvailableCount int `json:"available_count"`
		}
		_ = json.Unmarshal(purgeRec.Body.Bytes(), &purgeResp)
		if purgeResp.Deleted != wantExpired || purgeResp.AvailableCount != wantAvail {
			t.Fatalf("trial %d purge got deleted=%d avail=%d, want %d/%d",
				trial, purgeResp.Deleted, purgeResp.AvailableCount, wantExpired, wantAvail)
		}

		// 5. Attempt batch delete by IDs mixing 1 available ID + all consumed IDs (must preserve consumed!)
		targetIDs := append([]int64{availIDs[0]}, consumedIDs...)
		delRec := stockReq(t, h, http.MethodDelete, fmt.Sprintf("/api/products/%d/stock", prod.ID), map[string]any{
			"ids": targetIDs,
		}, authHdr)
		if delRec.Code != http.StatusOK {
			t.Fatalf("trial %d delete by ids failed: %d %s", trial, delRec.Code, delRec.Body.String())
		}
		var delResp struct {
			Deleted        int `json:"deleted"`
			AvailableCount int `json:"available_count"`
		}
		_ = json.Unmarshal(delRec.Body.Bytes(), &delResp)
		if delResp.Deleted != 1 || delResp.AvailableCount != wantAvail-1 {
			t.Fatalf("trial %d delete by ids got deleted=%d avail=%d, want 1/%d",
				trial, delResp.Deleted, delResp.AvailableCount, wantAvail-1)
		}

		var remainingConsumed int
		_ = srv.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE product_id = ? AND consumed_at IS NOT NULL`, prod.ID).Scan(&remainingConsumed)
		if remainingConsumed != wantConsumed {
			t.Fatalf("trial %d consumed audit history modified! got %d, want %d", trial, remainingConsumed, wantConsumed)
		}
	}
}

func TestStockOps_ExportTxtCsv_ThresholdSync_AndRestockReArm(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	ctx := context.Background()

	var alertCount atomic.Int32
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alertCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer webhookSrv.Close()

	_ = srv.Store.SetSetting(ctx, "notify_webhook_url", webhookSrv.URL)
	_ = srv.Store.SetSetting(ctx, "notify_events", `["low_stock"]`)
	srv.NotifySvc = &notify.Service{
		Store:        srv.Store,
		HTTPClient:   webhookSrv.Client(),
		AllowPrivate: true,
	}

	// 1. Create product with low_stock_threshold=3 and min_price_cny=18.8
	rec := stockReq(t, h, http.MethodPost, "/api/products", map[string]any{
		"sku_code":            "ZOOM-PRO-1M",
		"name":                "Zoom Pro 独享月卡",
		"default_price_cny":   39.9,
		"min_price_cny":       18.8,
		"low_stock_threshold": 3,
		"delivery_mode":       "stock",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("create product: %d %s", rec.Code, rec.Body.String())
	}
	var prod productDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &prod)
	if prod.MinPriceCNY != 18.8 || prod.LowStockThreshold != 3 || prod.LowStockAlert != 3 {
		t.Fatalf("unexpected product fields: %+v", prod)
	}
	// Bind an online listing so Requirement 5 online-scoped external webhook alert fires.
	stNowStr := db.FormatUTCTime(db.NowUTC())
	stAccRes, stErr := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-stockops', 'StockOpsShop', 'unb=1', 'personal', 1, ?, ?)
	`, stNowStr, stNowStr)
	if stErr != nil {
		t.Fatalf("insert account: %v", stErr)
	}
	stAccID, _ := stAccRes.LastInsertId()
	if _, stErr = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, ?, 'item-zoom-online', 'Zoom Pro Online', 39.9, 'online', ?, ?)
	`, stAccID, prod.ID, stNowStr, stNowStr); stErr != nil {
		t.Fatalf("insert online platform_item: %v", stErr)
	}

	// 2. PUT /api/products/{id} updates both min_price_cny and low_stock_threshold
	putRec := stockReq(t, h, http.MethodPut, fmt.Sprintf("/api/products/%d", prod.ID), map[string]any{
		"min_price_cny":       22.5,
		"low_stock_threshold": 4,
	}, authHdr)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT product: %d %s", putRec.Code, putRec.Body.String())
	}
	_ = json.Unmarshal(putRec.Body.Bytes(), &prod)
	if prod.MinPriceCNY != 22.5 || prod.LowStockThreshold != 4 || prod.LowStockAlert != 4 {
		t.Fatalf("PUT product did not sync fields: %+v", prod)
	}
	fulfillment.FlushStockAlerts()
	// Note: PUT changed threshold on empty product (ok -> empty), firing 1 initial alert!
	initialAlerts := alertCount.Load()
	if initialAlerts != 1 {
		t.Fatalf("expected 1 initial alert on threshold update with 0 stock, got %d", initialAlerts)
	}

	// 3. Batch import 6 items (> threshold 4) with batch_tag and future expires_at -> re-arms to 'ok'!
	futExp := db.NowUTC().Add(72 * time.Hour).Format(time.RFC3339)
	impRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prod.ID), map[string]any{
		"lines": []string{
			"user1@example.com----pass,with,comma",
			`user2@example.com----pass"quote"`,
			"user3@example.com----pass3",
			"user4@example.com----pass4",
			"user5@example.com----pass5",
			"user6@example.com----pass6",
		},
		"batch_tag":  "batch-dec-05",
		"expires_at": futExp,
	}, authHdr)
	if impRec.Code != http.StatusOK {
		t.Fatalf("batch import: %d %s", impRec.Code, impRec.Body.String())
	}
	fulfillment.FlushStockAlerts()

	var stateLevel string
	_ = srv.Store.DB.QueryRowContext(ctx, `SELECT last_level FROM stock_alert_states WHERE product_id = ?`, prod.ID).Scan(&stateLevel)
	if stateLevel != fulfillment.StockLevelOK {
		t.Fatalf("expected import > threshold to re-arm state to 'ok', got %q", stateLevel)
	}

	// Mark item #1 consumed by an order
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = srv.Store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('exp-acc', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	var accID int64
	_ = srv.Store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = 'exp-acc'`).Scan(&accID)
	oRes, _ := srv.Store.DB.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, status, created_at, updated_at) VALUES (?, '5127635378241018940', ?, 'shipped', ?, ?)`, accID, prod.ID, nowStr, nowStr)
	ordID, _ := oRes.LastInsertId()
	_, _ = srv.Store.DB.ExecContext(ctx, `
		UPDATE inventory_items SET order_id = ?, order_no = '5127635378241018940', consumed_at = ?
		WHERE id = (SELECT id FROM inventory_items WHERE product_id = ? ORDER BY id ASC LIMIT 1)
	`, ordID, nowStr, prod.ID)

	// 4. Export TXT (available = 5 lines)
	txtRec := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/products/%d/stock/export?status=available&format=txt", prod.ID), nil, authHdr)
	if txtRec.Code != http.StatusOK {
		t.Fatalf("export txt: %d %s", txtRec.Code, txtRec.Body.String())
	}
	if !strings.Contains(txtRec.Header().Get("Content-Disposition"), "stock_ZOOM-PRO-1M_available_") {
		t.Fatalf("unexpected Content-Disposition: %q", txtRec.Header().Get("Content-Disposition"))
	}
	txtLines := strings.Split(strings.TrimSpace(txtRec.Body.String()), "\n")
	if len(txtLines) != 5 || txtLines[0] != `user2@example.com----pass"quote"` {
		t.Fatalf("unexpected txt export lines (%d): %v", len(txtLines), txtLines)
	}

	// 5. Export CSV (all = header + 6 rows, properly quoting comma and quote)
	csvRec := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/products/%d/stock/export?status=all&format=csv", prod.ID), nil, authHdr)
	if csvRec.Code != http.StatusOK {
		t.Fatalf("export csv: %d %s", csvRec.Code, csvRec.Body.String())
	}
	records, err := csv.NewReader(bytes.NewReader(csvRec.Body.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("parse exported csv: %v", err)
	}
	if len(records) != 7 {
		t.Fatalf("expected 7 csv rows (1 header + 6 items), got %d", len(records))
	}
	wantHeader := []string{"id", "content", "status", "batch_tag", "expires_at", "consumed_order_id", "created_at"}
	if strings.Join(records[0], ",") != strings.Join(wantHeader, ",") {
		t.Fatalf("csv header = %v, want %v", records[0], wantHeader)
	}
	if records[1][1] != "user1@example.com----pass,with,comma" || records[1][2] != "consumed" ||
		records[1][3] != "batch-dec-05" || records[1][5] != fmt.Sprintf("%d", ordID) {
		t.Fatalf("unexpected first csv data row: %v", records[1])
	}
	if records[2][1] != `user2@example.com----pass"quote"` || records[2][2] != "available" || records[2][5] != "" {
		t.Fatalf("unexpected second csv data row: %v", records[2])
	}

	// 6. Verify stock.export audit log was recorded
	auditRec := stockReq(t, h, http.MethodGet, "/api/audit-logs?limit=20", nil, authHdr)
	var logs []struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(auditRec.Body.Bytes(), &logs)
	actions := make([]string, 0, len(logs))
	for _, l := range logs {
		actions = append(actions, l.Action)
	}
	sort.Strings(actions)
	if !strings.Contains(strings.Join(actions, ","), "stock.export") {
		t.Fatalf("expected stock.export in audit logs, got %v", actions)
	}
}

func TestStage1P0_LockedAndConsumedDeleteGuard_LockedCounts_AndHistorySyncFailure(t *testing.T) {
	srv, h, authHdr := setupStockOpsTestEnv(t)
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	// 1. Create product and seed 1 available, 1 locked, and 1 consumed item.
	pRec := stockReq(t, h, http.MethodPost, "/api/products", map[string]any{
		"sku_code":          "P0-GUARD-1",
		"name":              "P0 2-Phase Stock Guard",
		"default_price_cny": 19.9,
		"delivery_mode":     "stock",
	}, authHdr)
	if pRec.Code != http.StatusOK {
		t.Fatalf("create product: %d %s", pRec.Code, pRec.Body.String())
	}
	var prod productDTO
	_ = json.Unmarshal(pRec.Body.Bytes(), &prod)

	_, hAvail, _ := NormalizeStockLine("AVAIL-CODE-1001")
	_, hLocked, _ := NormalizeStockLine("LOCKED-CODE-1002")
	_, hConsumed, _ := NormalizeStockLine("CONSUMED-CODE-1003")

	rAvail, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, created_at)
		VALUES (?, 'AVAIL-CODE-1001', ?, 'available', ?)
	`, prod.ID, hAvail, nowStr)
	if err != nil {
		t.Fatalf("insert avail: %v", err)
	}
	availID, _ := rAvail.LastInsertId()

	rLocked, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, locked_order_no, locked_sku_key, locked_at, created_at)
		VALUES (?, 'LOCKED-CODE-1002', ?, 'locked', '5127635378241018940', 'P0-GUARD-1', ?, ?)
	`, prod.ID, hLocked, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert locked: %v", err)
	}
	lockedID, _ := rLocked.LastInsertId()

	rConsumed, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, status, order_no, consumed_at, created_at)
		VALUES (?, 'CONSUMED-CODE-1003', ?, 'consumed', '5127635378241018941', ?, ?)
	`, prod.ID, hConsumed, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert consumed: %v", err)
	}
	consumedID, _ := rConsumed.LastInsertId()

	// 2. Verify /api/products reports stock_available=1 (excluding locked!), stock_locked=1, stock_used=1.
	listProdRec := stockReq(t, h, http.MethodGet, "/api/products", nil, authHdr)
	var prods []productDTO
	_ = json.Unmarshal(listProdRec.Body.Bytes(), &prods)
	if len(prods) == 0 || prods[0].StockAvailable != 1 || prods[0].StockLocked != 1 || prods[0].StockUsed != 1 {
		t.Fatalf("expected stock_available=1 stock_locked=1 stock_used=1, got %+v", prods)
	}

	// 3. Verify /api/inventory includes counts.locked=1 and counts.available=1.
	invRec := stockReq(t, h, http.MethodGet, fmt.Sprintf("/api/inventory?product_id=%d", prod.ID), nil, authHdr)
	var invResp struct {
		Counts map[string]int `json:"counts"`
		Items  []stockItemDTO `json:"items"`
	}
	_ = json.Unmarshal(invRec.Body.Bytes(), &invResp)
	if invResp.Counts["all"] != 3 || invResp.Counts["available"] != 1 || invResp.Counts["locked"] != 1 || invResp.Counts["consumed"] != 1 {
		t.Fatalf("unexpected inventory counts: %+v", invResp.Counts)
	}

	// 4. Re-importing locked OR consumed historical codes MUST be skipped!
	reimpRec := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/products/%d/stock", prod.ID), map[string]any{
		"lines": []string{"LOCKED-CODE-1002", "CONSUMED-CODE-1003", "FRESH-CODE-1004"},
	}, authHdr)
	if reimpRec.Code != http.StatusOK {
		t.Fatalf("reimport: %d %s", reimpRec.Code, reimpRec.Body.String())
	}
	var reimpResp struct {
		Imported          int `json:"imported"`
		SkippedDuplicates int `json:"skipped_duplicates"`
		AvailableCount    int `json:"available_count"`
	}
	_ = json.Unmarshal(reimpRec.Body.Bytes(), &reimpResp)
	if reimpResp.Imported != 1 || reimpResp.SkippedDuplicates != 2 || reimpResp.AvailableCount != 2 {
		t.Fatalf("expected imported=1 skipped=2 available=2, got %+v", reimpResp)
	}

	// 5. DELETE /api/inventory/{id} MUST return 409 Conflict for locked and consumed items, and 200 OK for available item!
	delLocked := stockReq(t, h, http.MethodDelete, fmt.Sprintf("/api/inventory/%d", lockedID), nil, authHdr)
	if delLocked.Code != http.StatusConflict || !strings.Contains(delLocked.Body.String(), "严禁删除") {
		t.Fatalf("expected 409 Conflict when deleting locked card, got %d: %s", delLocked.Code, delLocked.Body.String())
	}
	delConsumed := stockReq(t, h, http.MethodDelete, fmt.Sprintf("/api/inventory/%d", consumedID), nil, authHdr)
	if delConsumed.Code != http.StatusConflict || !strings.Contains(delConsumed.Body.String(), "严禁删除") {
		t.Fatalf("expected 409 Conflict when deleting consumed card, got %d: %s", delConsumed.Code, delConsumed.Body.String())
	}
	delAvail := stockReq(t, h, http.MethodDelete, fmt.Sprintf("/api/inventory/%d", availID), nil, authHdr)
	if delAvail.Code != http.StatusOK {
		t.Fatalf("expected 200 OK when deleting available card, got %d: %s", delAvail.Code, delAvail.Body.String())
	}

	// 6. Account history sync with empty cookie MUST record status='failed' in sync_states (never fake 'success').
	accRes, err := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-empty-ck', 'EmptyCookieAcc', '', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert empty-cookie account: %v", err)
	}
	emptyAccID, _ := accRes.LastInsertId()

	syncStart := stockReq(t, h, http.MethodPost, fmt.Sprintf("/api/accounts/%d/sync", emptyAccID), map[string]any{
		"scope": "orders",
		"mode":  "full",
	}, authHdr)
	if syncStart.Code != http.StatusOK {
		t.Fatalf("start history sync: %d %s", syncStart.Code, syncStart.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	var finalStatus, finalErr string
	for time.Now().Before(deadline) {
		var running bool
		_ = srv.Store.DB.QueryRowContext(ctx, `SELECT running, status, error FROM sync_states WHERE account_id = ?`, emptyAccID).Scan(&running, &finalStatus, &finalErr)
		if !running && finalStatus != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalStatus != "failed" || strings.TrimSpace(finalErr) == "" {
		t.Fatalf("expected sync_states status='failed' with non-empty error on failed sync, got status=%q error=%q", finalStatus, finalErr)
	}
}
