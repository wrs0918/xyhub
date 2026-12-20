package fulfillment

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
)

// TestProperty_StockAlertStateMachineInvariants verifies across 60 randomized trials
// (varying thresholds, initial stock, consume/restock/same-day-expiry/cooldown steps)
// that alerts fire strictly on downward transitions (ok->low, ok->empty, low->empty)
// or cooldown expiry, never spam on repeated low->low or empty->empty within cooldown,
// never fire on upward partial/full restocks, and always re-arm after restocking > threshold.
func TestProperty_StockAlertStateMachineInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(2026120503))
	ctx := context.Background()
	cooldown := 6 * time.Hour

	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for trial := 0; trial < 60; trial++ {
		threshold := 1 + rng.Intn(10)
		baseNow := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		nowStr := db.FormatUTCTime(baseNow)

		res, err := store.DB.ExecContext(ctx, `
			INSERT INTO products (sku_code, name, delivery_mode, low_stock_alert, low_stock_threshold, active, created_at, updated_at)
			VALUES (?, ?, 'stock', ?, ?, 1, ?, ?)
		`, fmt.Sprintf("PROP-SKU-%d", trial), fmt.Sprintf("Prop Product %d", trial), threshold, threshold, nowStr, nowStr)
		if err != nil {
			t.Fatalf("trial %d insert product: %v", trial, err)
		}
		prodID, _ := res.LastInsertId()

		curNow := baseNow
		cardSeq := 0

		insertValidCards := func(n int) {
			ts := db.FormatUTCTime(curNow)
			for i := 0; i < n; i++ {
				cardSeq++
				var expPtr *string
				if cardSeq%3 == 0 {
					// Future expiry in RFC3339 '+00:00' format
					fut := db.FormatUTCTime(curNow.Add(48 * time.Hour))
					expPtr = &fut
				}
				_, err := store.DB.ExecContext(ctx, `
					INSERT INTO inventory_items (product_id, content, content_hash, expires_at, created_at)
					VALUES (?, ?, ?, ?, ?)
				`, prodID, fmt.Sprintf("KEY-%d-%d", trial, cardSeq), fmt.Sprintf("hash-%d-%d", trial, cardSeq), expPtr, ts)
				if err != nil {
					t.Fatalf("insert card: %v", err)
				}
			}
		}

		consumeValidCards := func(n int) int {
			ts := db.FormatUTCTime(curNow)
			rows, err := store.DB.QueryContext(ctx, `
				SELECT id FROM inventory_items
				WHERE product_id = ? AND consumed_at IS NULL AND `+db.StockUnexpiredCond+`
				ORDER BY id ASC LIMIT ?
			`, prodID, ts, n)
			if err != nil {
				t.Fatalf("select valid cards: %v", err)
			}
			var ids []int64
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					ids = append(ids, id)
				}
			}
			_ = rows.Close()
			for _, id := range ids {
				_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET consumed_at = ? WHERE id = ?`, ts, id)
			}
			return len(ids)
		}

		expireValidCardsSameDay := func(n int) int {
			ts := db.FormatUTCTime(curNow)
			rows, err := store.DB.QueryContext(ctx, `
				SELECT id FROM inventory_items
				WHERE product_id = ? AND consumed_at IS NULL AND `+db.StockUnexpiredCond+`
				ORDER BY id ASC LIMIT ?
			`, prodID, ts, n)
			if err != nil {
				t.Fatalf("select cards to expire: %v", err)
			}
			var ids []int64
			for rows.Next() {
				var id int64
				if rows.Scan(&id) == nil {
					ids = append(ids, id)
				}
			}
			_ = rows.Close()
			for idx, id := range ids {
				// Mix RFC3339 '+00:00', 'Z', and SQLite space timestamps 5 minutes ago on the SAME day!
				past := curNow.Add(-5 * time.Minute)
				var expStr string
				switch idx % 3 {
				case 0:
					expStr = db.FormatUTCTime(past)
				case 1:
					expStr = past.UTC().Format(time.RFC3339)
				default:
					expStr = past.UTC().Format("2006-01-02 15:04:05")
				}
				_, _ = store.DB.ExecContext(ctx, `UPDATE inventory_items SET expires_at = ? WHERE id = ?`, expStr, id)
			}
			return len(ids)
		}

		// Reference state-machine oracle
		oracleStock := threshold + 2 + rng.Intn(10)
		insertValidCards(oracleStock)
		oracleLevel := StockLevelOK
		var oracleAlertedAt *time.Time

		for step := 0; step < 35; step++ {
			op := rng.Intn(10)
			switch {
			case op < 4:
				// Consume 1..5 cards
				k := 1 + rng.Intn(5)
				consumed := consumeValidCards(k)
				oracleStock -= consumed
				curNow = curNow.Add(time.Duration(1+rng.Intn(120)) * time.Second)
			case op < 6:
				// Same-day expire 1..3 cards
				k := 1 + rng.Intn(3)
				expired := expireValidCardsSameDay(k)
				oracleStock -= expired
				curNow = curNow.Add(time.Duration(1+rng.Intn(60)) * time.Second)
			case op < 8:
				// Restock (either partial <= threshold or full > threshold)
				var add int
				if rng.Intn(2) == 0 {
					add = 1 + rng.Intn(max(1, threshold))
				} else {
					add = threshold + 1 + rng.Intn(8)
				}
				insertValidCards(add)
				oracleStock += add
				curNow = curNow.Add(time.Duration(1+rng.Intn(60)) * time.Second)
			case op == 8:
				// Advance within cooldown (10m..2h)
				curNow = curNow.Add(time.Duration(10+rng.Intn(110)) * time.Minute)
			default:
				// Advance past cooldown (6h + 5m)
				curNow = curNow.Add(cooldown + 5*time.Minute)
			}

			expectedNewLevel := ComputeStockLevel(oracleStock, threshold)
			prevSev := stockLevelSeverity(oracleLevel)
			newSev := stockLevelSeverity(expectedNewLevel)

			expectedAlert := false
			switch {
			case expectedNewLevel == StockLevelOK:
				expectedAlert = false
				oracleAlertedAt = nil
			case newSev > prevSev:
				expectedAlert = true
				tCopy := curNow
				oracleAlertedAt = &tCopy
			case newSev == prevSev:
				if oracleAlertedAt != nil && curNow.Sub(*oracleAlertedAt) < cooldown {
					expectedAlert = false
				} else {
					expectedAlert = true
					tCopy := curNow
					oracleAlertedAt = &tCopy
				}
			default:
				// empty -> low partial restock
				expectedAlert = false
				if oracleAlertedAt == nil {
					tCopy := curNow
					oracleAlertedAt = &tCopy
				}
			}
			oracleLevel = expectedNewLevel

			firedCount := 0
			var firedEvent, firedTitle string
			dec, err := EvaluateStockAlert(ctx, store, func(_ context.Context, event, title, _ string) error {
				firedCount++
				firedEvent = event
				firedTitle = title
				return nil
			}, prodID, curNow, cooldown)
			if err != nil {
				t.Fatalf("trial %d step %d EvaluateStockAlert err: %v", trial, step, err)
			}
			if dec.Stock != oracleStock {
				t.Fatalf("trial %d step %d stock mismatch: got %d, want %d", trial, step, dec.Stock, oracleStock)
			}
			if dec.NewLevel != expectedNewLevel {
				t.Fatalf("trial %d step %d level mismatch: got %s, want %s", trial, step, dec.NewLevel, expectedNewLevel)
			}
			if dec.ShouldAlert != expectedAlert || (firedCount == 1) != expectedAlert {
				t.Fatalf("trial %d step %d alert mismatch: got shouldAlert=%v fired=%d (prev=%s new=%s stock=%d reason=%s), want %v",
					trial, step, dec.ShouldAlert, firedCount, dec.PrevLevel, dec.NewLevel, dec.Stock, dec.Reason, expectedAlert)
			}
			if expectedAlert && firedEvent != "low_stock" {
				t.Fatalf("trial %d step %d expected event 'low_stock', got %q (title=%q)", trial, step, firedEvent, firedTitle)
			}

			// Verify DB re-arm invariant when restocked above threshold
			if expectedNewLevel == StockLevelOK {
				var dbLevel string
				var dbAlerted sql.NullString
				if qErr := store.DB.QueryRowContext(ctx, `SELECT last_level, alerted_at FROM stock_alert_states WHERE product_id = ?`, prodID).Scan(&dbLevel, &dbAlerted); qErr != nil {
					t.Fatalf("trial %d step %d query state: %v", trial, step, qErr)
				}
				if dbLevel != StockLevelOK || dbAlerted.Valid {
					t.Fatalf("trial %d step %d expected re-armed ok/NULL, got level=%s alerted=%+v", trial, step, dbLevel, dbAlerted)
				}
			}
		}
	}
}

// TestStockAlert_100ConcurrentBursts_WebhookNoFlood verifies that 100 concurrent orders
// depleting stock on a WAL-backed SQLite database never flood webhook channels and leave
// zero leaked locks, then re-arm cleanly upon restock.
func TestStockAlert_100ConcurrentBursts_WebhookNoFlood(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "concurrent_alert.db")
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var webhookHits atomic.Int32
	var titlesMu sync.Mutex
	var titles []string

	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		webhookHits.Add(1)
		titlesMu.Lock()
		titles = append(titles, fmt.Sprint(payload["title"]))
		titlesMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer webhookSrv.Close()

	_ = store.SetSetting(ctx, "notify_webhook_url", webhookSrv.URL)
	_ = store.SetSetting(ctx, "notify_events", `["low_stock"]`)

	notifier := &notify.Service{
		Store:        store,
		HTTPClient:   webhookSrv.Client(),
		AllowPrivate: true,
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, low_stock_alert, low_stock_threshold, active, created_at, updated_at)
		VALUES ('BURST-SKU', '并发压测卡密商品', 'stock', 5, 5, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Bind an online listing so Requirement 5 online-scoped external alert delivery fires webhook.
	accRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-burst', 'BurstShop', 'unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, ?, 'item-burst-1', 'Burst Online Item', 19.9, 'online', ?, ?)
	`, accID, prodID, nowStr, nowStr); err != nil {
		t.Fatalf("insert online platform_item: %v", err)
	}

	for i := 0; i < 20; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, created_at)
			VALUES (?, ?, ?, ?)
		`, prodID, fmt.Sprintf("BURST-CARD-%03d", i), fmt.Sprintf("burst-hash-%03d", i), nowStr)
	}

	var wg sync.WaitGroup
	for g := 0; g < 100; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			ts := db.FormatUTCTime(db.NowUTC())
			_, _ = store.DB.ExecContext(ctx, `
				UPDATE inventory_items
				SET consumed_at = ?, order_no = ?
				WHERE id = (
					SELECT id FROM inventory_items
					WHERE product_id = ? AND consumed_at IS NULL
					ORDER BY id ASC LIMIT 1
				) AND consumed_at IS NULL
			`, ts, fmt.Sprintf("ord-%d", worker), prodID)
			NotifyStockChange(ctx, store, notifier, prodID)
		}(g)
	}
	wg.Wait()
	FlushStockAlerts()

	hits := int(webhookHits.Load())
	if hits < 1 || hits > 2 {
		t.Fatalf("expected 1 or 2 coalesced downward alerts (ok->low->empty or ok->empty) out of 100 concurrent calls, got %d (titles=%v)", hits, titles)
	}

	var finalLevel string
	var finalStock int
	if err := store.DB.QueryRowContext(ctx, `SELECT last_level, last_stock FROM stock_alert_states WHERE product_id = ?`, prodID).Scan(&finalLevel, &finalStock); err != nil {
		t.Fatalf("query final alert state: %v", err)
	}
	if finalLevel != StockLevelEmpty || finalStock != 0 {
		t.Fatalf("expected final state empty/0, got %s/%d", finalLevel, finalStock)
	}

	// Verify 50 more empty->empty calls within cooldown produce ZERO extra alerts
	for i := 0; i < 50; i++ {
		NotifyStockChange(ctx, store, notifier, prodID)
	}
	FlushStockAlerts()
	if int(webhookHits.Load()) != hits {
		t.Fatalf("expected 0 duplicate empty alerts within cooldown, got %d -> %d", hits, webhookHits.Load())
	}

	// Restock 8 cards (> threshold 5) -> re-arms to 'ok' without firing alert
	for i := 0; i < 8; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, created_at)
			VALUES (?, ?, ?, ?)
		`, prodID, fmt.Sprintf("RESTOCK-CARD-%d", i), fmt.Sprintf("restock-hash-%d", i), nowStr)
	}
	NotifyStockChange(ctx, store, notifier, prodID)
	FlushStockAlerts()

	if err := store.DB.QueryRowContext(ctx, `SELECT last_level, last_stock FROM stock_alert_states WHERE product_id = ?`, prodID).Scan(&finalLevel, &finalStock); err != nil {
		t.Fatalf("query restocked state: %v", err)
	}
	if finalLevel != StockLevelOK || finalStock != 8 {
		t.Fatalf("expected restocked state ok/8, got %s/%d", finalLevel, finalStock)
	}
	if int(webhookHits.Load()) != hits {
		t.Fatalf("restock should not send alert, got %d -> %d", hits, webhookHits.Load())
	}

	// Consume 4 cards (8 -> 4 <= 5) -> must immediately fire re-armed ok->low alert!
	_, _ = store.DB.ExecContext(ctx, `
		UPDATE inventory_items SET consumed_at = ?
		WHERE id IN (SELECT id FROM inventory_items WHERE product_id = ? AND consumed_at IS NULL ORDER BY id ASC LIMIT 4)
	`, nowStr, prodID)
	NotifyStockChange(ctx, store, notifier, prodID)
	FlushStockAlerts()

	if int(webhookHits.Load()) != hits+1 {
		t.Fatalf("expected immediate re-armed ok->low alert (%d -> %d), got %d", hits, hits+1, webhookHits.Load())
	}

	stockAlertLocksMu.Lock()
	leakedLocks := len(stockAlertLocks)
	stockAlertLocksMu.Unlock()
	if leakedLocks != 0 {
		t.Fatalf("expected 0 leaked per-product locks, got %d", leakedLocks)
	}
}

func TestStockAlert_GlobalSettingFallback(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = store.Close() }()
	_ = db.EnsureStockOpsMigrations(ctx, store.DB)
	_ = store.SetSetting(ctx, "low_stock_threshold", "7")

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	nowStr := db.FormatUTCTime(now)
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, low_stock_alert, low_stock_threshold, active, created_at, updated_at)
		VALUES ('FALLBACK-SKU', '全局阈值商品', 'stock', 0, 0, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	for i := 0; i < 6; i++ {
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, content_hash, created_at) VALUES (?, ?, ?, ?)`,
			prodID, fmt.Sprintf("FB-%d", i), fmt.Sprintf("fbh-%d", i), nowStr)
	}

	dec, err := EvaluateStockAlert(ctx, store, nil, prodID, now, DefaultStockAlertCooldown)
	if err != nil {
		t.Fatalf("EvaluateStockAlert: %v", err)
	}
	if dec.Threshold != 7 || dec.NewLevel != StockLevelLow || !dec.ShouldAlert {
		t.Fatalf("expected global threshold=7, level=low, shouldAlert=true; got %+v", dec)
	}
}
