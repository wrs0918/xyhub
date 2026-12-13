package db

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedBenchDB(b *testing.B) (*Store, func()) {
	b.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "bench.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		b.Fatalf("open bench db: %v", err)
	}
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := FormatUTCTime(time.Now().UTC())

	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		b.Fatalf("begin seed tx: %v", err)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, ws_connected, auto_delivery, created_at, updated_at) VALUES ('bench-acc-1', 'BenchShop', 1, 1, 1, ?, ?)`, nowStr, nowStr)
	if err != nil {
		b.Fatalf("seed account: %v", err)
	}
	accID, _ := res.LastInsertId()

	var prodID int64
	for i := 0; i < 30; i++ {
		r, err := tx.ExecContext(ctx, `INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, low_stock_alert, active, created_at, updated_at) VALUES (?, ?, 29.9, 'stock', '{content}', 5, 1, ?, ?)`,
			fmt.Sprintf("SKU-%03d", i), fmt.Sprintf("Product %d", i), nowStr, nowStr)
		if err != nil {
			b.Fatalf("seed product: %v", err)
		}
		if i == 0 {
			prodID, _ = r.LastInsertId()
		}
	}
	for i := 0; i < 500; i++ {
		_, err := tx.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, created_at) VALUES (?, ?, '', ?)`,
			prodID, fmt.Sprintf("CARD-KEY-%05d", i), nowStr)
		if err != nil {
			b.Fatalf("seed inventory: %v", err)
		}
	}
	for i := 0; i < 500; i++ {
		st := "shipped"
		if i%10 == 0 {
			st = "paid"
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, amount, quantity, status, source, channel, is_history, created_at, updated_at) VALUES (?, ?, ?, 'item-1', 'Title', 'buyer-1', 29.9, 1, ?, 'live', 'xianyu', 0, ?, ?)`,
			accID, fmt.Sprintf("51276353782410%05d", i), prodID, st, nowStr, nowStr)
		if err != nil {
			b.Fatalf("seed order: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatalf("commit seed: %v", err)
	}
	return store, func() { _ = store.Close() }
}

func BenchmarkDB_SettingsHotRead(b *testing.B) {
	store, cleanup := seedBenchDB(b)
	defer cleanup()
	ctx := context.Background()

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, err := store.IsAutomationEnabled(ctx, false)
			if err != nil {
				b.Errorf("IsAutomationEnabled: %v", err)
				return
			}
		}
	})
}

func BenchmarkDB_ConcurrentReadWrite_1000(b *testing.B) {
	store, cleanup := seedBenchDB(b)
	defer cleanup()
	ctx := context.Background()

	b.ResetTimer()
	for iter := 0; iter < b.N; iter++ {
		var wg sync.WaitGroup
		var errs atomic.Int64
		const totalUsers = 1000
		wg.Add(totalUsers)
		for u := 0; u < totalUsers; u++ {
			userID := u
			go func() {
				defer wg.Done()
				if userID%20 == 0 {
					// 5% writers
					if err := store.LogAudit(ctx, "bench", "ping", "ok"); err != nil {
						errs.Add(1)
					}
				} else {
					// 95% readers
					var cnt int
					if err := store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE status = 'paid'`).Scan(&cnt); err != nil {
						errs.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		if e := errs.Load(); e > 0 {
			b.Fatalf("1000-user read/write encountered %d SQLite errors", e)
		}
	}
}

func BenchmarkDB_HotOrderSweepCoveringIndex(b *testing.B) {
	store, cleanup := seedBenchDB(b)
	defer cleanup()
	ctx := context.Background()
	cutoff := FormatUTCTime(time.Now().UTC().Add(-24 * time.Hour))

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rows, err := store.Reader().QueryContext(ctx, `
				SELECT o.id
				FROM orders o
				LEFT JOIN fulfillments f ON f.order_id = o.id
				WHERE o.account_id = 1 AND o.status = 'paid' AND o.is_history = 0
				  AND (o.paid_at IS NULL OR o.paid_at >= ?)
				  AND (f.id IS NULL OR f.status IN ('pending', 'delivery_pending'))
				LIMIT 20
			`, cutoff)
			if err != nil {
				b.Errorf("sweep query: %v", err)
				return
			}
			for rows.Next() {
				var id int64
				_ = rows.Scan(&id)
			}
			_ = rows.Close()
		}
	})
}

func BenchmarkDB_StockAvailabilityLookup(b *testing.B) {
	store, cleanup := seedBenchDB(b)
	defer cleanup()
	ctx := context.Background()
	nowStr := FormatUTCTime(time.Now().UTC())

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			var avail int
			if err := store.Reader().QueryRowContext(ctx, `
				SELECT COUNT(*) FROM inventory_items
				WHERE product_id = 1 AND consumed_at IS NULL AND `+StockUnexpiredCond,
				nowStr,
			).Scan(&avail); err != nil {
				b.Errorf("stock count: %v", err)
				return
			}
		}
	})
}
