package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	stockOpsMigratedDBs sync.Map // map[*sql.DB]struct{}
	stockOpsMigrateMu   sync.Mutex
)

// SQLiteAvailableStockExpr is the SQL predicate for unconsumed and unexpired inventory_items
// (alias `i` or bare column names via StockUnexpiredExpr). It binds 1 parameter: `nowStr`
// (`db.FormatUTCTime(db.NowUTC())`) and uses SQLite `julianday()` so ISO-8601 `'T'`, `'Z'`,
// timezone offsets (`+00:00` / `+08:00`), and SQLite `' '` timestamps all compare accurately.
const (
	StockUnexpiredCond = `(expires_at IS NULL OR TRIM(expires_at) = '' OR julianday(expires_at) > julianday(?))`
	StockExpiredCond   = `(expires_at IS NOT NULL AND TRIM(expires_at) != '' AND julianday(expires_at) <= julianday(?))`
)

// EnsureStockOpsMigrations idempotently applies the Feature 3 schema additions:
//   - products.low_stock_threshold INTEGER NOT NULL DEFAULT 5
//   - products.min_price_cny REAL NOT NULL DEFAULT 0
//   - inventory_items.expires_at DATETIME
//   - inventory_items.batch_tag TEXT NOT NULL DEFAULT ''
//   - stock_alert_states table + composite indexes on inventory_items
func EnsureStockOpsMigrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := stockOpsMigratedDBs.Load(sqlDB); ok {
		return nil
	}
	stockOpsMigrateMu.Lock()
	defer stockOpsMigrateMu.Unlock()
	if _, ok := stockOpsMigratedDBs.Load(sqlDB); ok {
		return nil
	}

	prodCols, err := tableColumns(ctx, sqlDB, "products")
	if err != nil {
		return fmt.Errorf("inspect products: %w", err)
	}
	if len(prodCols) > 0 {
		if _, ok := prodCols["low_stock_threshold"]; !ok {
			if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE products ADD COLUMN low_stock_threshold INTEGER NOT NULL DEFAULT 5`); err != nil {
				return fmt.Errorf("alter products.low_stock_threshold: %w", err)
			}
			// Backfill from existing per-product low_stock_alert when positive, else default 5.
			if _, hasLegacy := prodCols["low_stock_alert"]; hasLegacy {
				if _, err := sqlDB.ExecContext(ctx, `
					UPDATE products
					SET low_stock_threshold = CASE WHEN low_stock_alert > 0 THEN low_stock_alert ELSE 5 END
				`); err != nil {
					return fmt.Errorf("backfill products.low_stock_threshold: %w", err)
				}
			}
		}
		if _, ok := prodCols["min_price_cny"]; !ok {
			if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE products ADD COLUMN min_price_cny REAL NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("alter products.min_price_cny: %w", err)
			}
		}
	}

	invCols, err := tableColumns(ctx, sqlDB, "inventory_items")
	if err != nil {
		return fmt.Errorf("inspect inventory_items: %w", err)
	}
	if len(invCols) > 0 {
		if _, ok := invCols["expires_at"]; !ok {
			if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE inventory_items ADD COLUMN expires_at DATETIME`); err != nil {
				return fmt.Errorf("alter inventory_items.expires_at: %w", err)
			}
		}
		if _, ok := invCols["batch_tag"]; !ok {
			if _, err := sqlDB.ExecContext(ctx, `ALTER TABLE inventory_items ADD COLUMN batch_tag TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("alter inventory_items.batch_tag: %w", err)
			}
		}
	}

	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS stock_alert_states (
			product_id INTEGER PRIMARY KEY REFERENCES products(id) ON DELETE CASCADE,
			last_level TEXT NOT NULL DEFAULT 'ok',
			last_stock INTEGER NOT NULL DEFAULT 0,
			alerted_at DATETIME
		)
	`); err != nil {
		return fmt.Errorf("create stock_alert_states: %w", err)
	}

	if len(invCols) > 0 {
		stockIndexes := []string{
			`CREATE INDEX IF NOT EXISTS ix_inventory_items_prod_consumed_exp ON inventory_items (product_id, consumed_at, expires_at)`,
			`CREATE INDEX IF NOT EXISTS ix_inventory_items_prod_hash_unconsumed ON inventory_items (product_id, content_hash) WHERE consumed_at IS NULL`,
		}
		for _, stmt := range stockIndexes {
			if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("create stock index: %w", err)
			}
		}
	}

	// Only cache once core tables were present and migrated.
	if len(prodCols) > 0 && len(invCols) > 0 {
		stockOpsMigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}

// ParseStockExpiresAt parses an optional user-supplied expiry string into UTC *time.Time.
// Empty/whitespace strings return (nil, nil). Date-only "YYYY-MM-DD" strings default to
// 23:59:59 UTC at the end of that date.
func ParseStockExpiresAt(raw string) (*time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if t, err := ParseUTCTime(s); err == nil {
		return &t, nil
	}
	extraLayouts := []string{
		"2006-01-02T15:04",
		"2006-01-02 15:04",
	}
	for _, layout := range extraLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u, nil
		}
	}
	if d, err := time.Parse("2006-01-02", s); err == nil {
		eod := time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 59, 0, time.UTC)
		return &eod, nil
	}
	return nil, fmt.Errorf("无效的过期时间格式: %q", raw)
}

// IsInventoryExpiredAt reports whether a nullable SQLite expires_at string is at or before now.
func IsInventoryExpiredAt(expiresAtRaw sql.NullString, now time.Time) bool {
	if !expiresAtRaw.Valid || strings.TrimSpace(expiresAtRaw.String) == "" {
		return false
	}
	t, err := ParseStockExpiresAt(expiresAtRaw.String)
	if err != nil || t == nil {
		return false
	}
	return !t.After(now.UTC())
}
