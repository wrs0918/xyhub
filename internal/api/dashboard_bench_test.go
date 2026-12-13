package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
)

func setupBenchDashboardServer(tb testing.TB) (*Server, http.Handler) {
	tb.Helper()
	ctx := context.Background()
	tmpDir := tb.TempDir()
	dbPath := filepath.Join(tmpDir, "api_bench.db")
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		tb.Fatalf("open db: %v", err)
	}
	tb.Cleanup(func() { _ = store.Close() })

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		tb.Fatalf("begin tx: %v", err)
	}
	res, _ := tx.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, ws_connected, auto_delivery, created_at, updated_at) VALUES ('acc-1', 'Shop', 1, 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	for i := 0; i < 30; i++ {
		r, _ := tx.ExecContext(ctx, `INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, low_stock_alert, active, created_at, updated_at) VALUES (?, ?, 19.9, 'stock', '{content}', 5, 1, ?, ?)`,
			fmt.Sprintf("SKU-%d", i), fmt.Sprintf("Prod %d", i), nowStr, nowStr)
		pid, _ := r.LastInsertId()
		for j := 0; j < 20; j++ {
			_, _ = tx.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, created_at) VALUES (?, ?, '', ?)`, pid, fmt.Sprintf("K-%d-%d", i, j), nowStr)
		}
	}
	for i := 0; i < 500; i++ {
		_, _ = tx.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, item_id, item_title, buyer_id, amount, quantity, status, source, channel, is_history, created_at, updated_at) VALUES (?, ?, 'i1', 't', 'b', 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?)`,
			accID, fmt.Sprintf("ORD-%06d", i), nowStr, nowStr)
	}
	for i := 0; i < 200; i++ {
		_, _ = tx.ExecContext(ctx, `INSERT INTO audit_logs (actor, action, detail, created_at) VALUES ('admin', 'test', 'detail', ?)`, nowStr)
	}
	if err := tx.Commit(); err != nil {
		tb.Fatalf("commit: %v", err)
	}

	cfg := &config.Settings{
		DataDir:    tmpDir,
		UploadsDir: filepath.Join(tmpDir, "uploads"),
		APIToken:   "bench-token-12345678",
	}
	srv := NewServer(cfg, store, nil)
	return srv, srv.Router()
}

func TestStress_1000ConcurrentUsers_APIReadAndInvalidation(t *testing.T) {
	srv, handler := setupBenchDashboardServer(t)

	// 1. 1000 concurrent users hitting /api/dashboard and /api/health
	var wg sync.WaitGroup
	var errs atomic.Int64
	wg.Add(1000)
	for u := 0; u < 1000; u++ {
		path := "/api/dashboard"
		if u%5 == 0 {
			path = "/api/health"
		}
		go func(p string) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, p, nil)
			req.Header.Set("Authorization", "Bearer bench-token-12345678")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs.Add(1)
			}
		}(path)
	}
	wg.Wait()
	if e := errs.Load(); e > 0 {
		t.Fatalf("1000 concurrent API requests had %d errors", e)
	}

	// 2. Verify cache invalidation immediately reflects writes
	_ = srv.Store.SetSetting(context.Background(), "automation_enabled", "false")
	srv.invalidateReadCache()
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("unexpected health response: code=%d", rec.Code)
	}
	if got := rec.Body.String(); !containsSubstr(got, `"automation":false`) {
		t.Fatalf("expected invalidated cache to reflect automation=false, got %s", got)
	}
}

func containsSubstr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexSubstr(s, sub) >= 0)
}

func indexSubstr(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func BenchmarkDashboard_1000ConcurrentUsers(b *testing.B) {
	_, handler := setupBenchDashboardServer(b)

	b.ResetTimer()
	for iter := 0; iter < b.N; iter++ {
		var wg sync.WaitGroup
		var errs atomic.Int64
		wg.Add(1000)
		for u := 0; u < 1000; u++ {
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
				req.Header.Set("Authorization", "Bearer bench-token-12345678")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					errs.Add(1)
				}
			}()
		}
		wg.Wait()
		if e := errs.Load(); e > 0 {
			b.Fatalf("dashboard 1000 concurrent requests had %d failures", e)
		}
	}
}

func BenchmarkOrdersSummary_ReaderPool(b *testing.B) {
	_, handler := setupBenchDashboardServer(b)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req := httptest.NewRequest(http.MethodGet, "/api/orders/summary", nil)
			req.Header.Set("Authorization", "Bearer bench-token-12345678")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Errorf("status=%d", rec.Code)
				return
			}
		}
	})
}

func BenchmarkListOrders_ReaderPool(b *testing.B) {
	_, handler := setupBenchDashboardServer(b)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req := httptest.NewRequest(http.MethodGet, "/api/orders?status=paid&limit=50", nil)
			req.Header.Set("Authorization", "Bearer bench-token-12345678")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Errorf("status=%d", rec.Code)
				return
			}
		}
	})
}
