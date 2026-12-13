package fulfillment

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func setupBenchFulfillEnv(tb testing.TB, stockCount, orderCount int) (*db.Store, *Service, int64, []int64) {
	tb.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(tb.TempDir(), "fulfill_bench.db")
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
	res, err := tx.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('seller-bench', 'Bench', 1, 1, ?, ?)`, nowStr, nowStr)
	if err != nil {
		tb.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	res, err = tx.ExecContext(ctx, `INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-STOCK', 'StockSKU', 19.9, 'stock', '您的卡密：{content}', 1, ?, ?)`, nowStr, nowStr)
	if err != nil {
		tb.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	for i := 0; i < stockCount; i++ {
		if _, err := tx.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, created_at) VALUES (?, ?, '', ?)`,
			prodID, fmt.Sprintf("KEY-%06d", i), nowStr); err != nil {
			tb.Fatalf("insert stock: %v", err)
		}
	}

	orderIDs := make([]int64, 0, orderCount)
	for i := 0; i < orderCount; i++ {
		r, err := tx.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at) VALUES (?, ?, ?, 'item-1', 'StockSKU', ?, ?, ?, 19.9, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)`,
			accID, fmt.Sprintf("5127635378242%06d", i), prodID, fmt.Sprintf("buyer-%d", i), fmt.Sprintf("Buyer%d", i), fmt.Sprintf("conv-%d", i), nowStr, nowStr, nowStr)
		if err != nil {
			tb.Fatalf("insert order: %v", err)
		}
		oid, _ := r.LastInsertId()
		orderIDs = append(orderIDs, oid)
	}
	if err := tx.Commit(); err != nil {
		tb.Fatalf("commit seed: %v", err)
	}

	svc := NewService(store)
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error { return nil }
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error { return nil }
	return store, svc, prodID, orderIDs
}

func BenchmarkFulfill_1000SameOrderContention(b *testing.B) {
	ctx := context.Background()
	for iter := 0; iter < b.N; iter++ {
		b.StopTimer()
		_, svc, _, orderIDs := setupBenchFulfillEnv(b, 10, 1)
		var sendCalls atomic.Int64
		svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
			sendCalls.Add(1)
			return nil
		}
		b.StartTimer()

		var wg sync.WaitGroup
		var errs atomic.Int64
		wg.Add(1000)
		for g := 0; g < 1000; g++ {
			go func() {
				defer wg.Done()
				rec, err := svc.Fulfill(ctx, orderIDs[0], FulfillOptions{})
				if err != nil || rec == nil || rec.Status != "delivered" {
					errs.Add(1)
				}
			}()
		}
		wg.Wait()

		b.StopTimer()
		if errs.Load() > 0 {
			b.Fatalf("expected 0 errors under 1000 concurrent triggers, got %d", errs.Load())
		}
		if sendCalls.Load() != 1 {
			b.Fatalf("DOUBLE FULFILLMENT: expected 1 send call, got %d", sendCalls.Load())
		}
	}
}

func BenchmarkFulfill_CachedDeliveredFastPath(b *testing.B) {
	ctx := context.Background()
	_, svc, _, orderIDs := setupBenchFulfillEnv(b, 4, 1)
	rec, err := svc.Fulfill(ctx, orderIDs[0], FulfillOptions{})
	if err != nil || rec == nil || rec.Status != "delivered" {
		b.Fatalf("warmup fulfill failed: rec=%+v err=%v", rec, err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			got, fErr := svc.Fulfill(ctx, orderIDs[0], FulfillOptions{})
			if fErr != nil || got == nil || got.Status != "delivered" {
				b.Fatalf("cached fulfill failed: %v", fErr)
			}
		}
	})
}

func BenchmarkDeliveredCache_RingEvictionNoSpike(b *testing.B) {
	svc := NewService(nil)
	for i := 1; i <= maxDeliveredCache; i++ {
		svc.putCachedDelivered(&db.Fulfillment{
			ID:      int64(i),
			OrderID: int64(i),
			Status:  "delivered",
		})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		oid := int64(maxDeliveredCache + 1 + i)
		svc.putCachedDelivered(&db.Fulfillment{
			ID:      oid,
			OrderID: oid,
			Status:  "delivered",
		})
	}
}
