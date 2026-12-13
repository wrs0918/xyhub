package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	refactorMigratedDBs sync.Map // map[*sql.DB]struct{}
	refactorMigrateMu   sync.Mutex
)

// EnsureRefactorMigrations idempotently applies all P0–P2 fulfillment reliability
// schema columns, tables, indexes, and safe startup backfills:
//   - fulfillments: order_no, sku_key, error_category, error_code, retryable,
//     failed_stage, retry_count, last_error_at + uq_fulfillments_order_no_sku
//   - fulfillment_slots: per-unit slot ledger with UNIQUE(order_no, sku_key, slot_index)
//   - inventory_items: 2-phase status ('available'|'locked'|'consumed'|'expired'),
//     locked_order_id, locked_order_no, locked_sku_key, locked_at, lock_expires_at + FIFO/lock indexes
//   - order_operation_logs: append-only per-order lifecycle observability ledger + indexes
func EnsureRefactorMigrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := refactorMigratedDBs.Load(sqlDB); ok {
		return nil
	}
	refactorMigrateMu.Lock()
	defer refactorMigrateMu.Unlock()
	if _, ok := refactorMigratedDBs.Load(sqlDB); ok {
		return nil
	}

	// 1. fulfillments columns, backfill, and composite unique index.
	fulCols, err := tableColumns(ctx, sqlDB, "fulfillments")
	if err != nil {
		return fmt.Errorf("inspect fulfillments: %w", err)
	}
	if len(fulCols) > 0 {
		fulAdditions := []columnMigration{
			{name: "order_no", def: "VARCHAR(128) NOT NULL DEFAULT ''"},
			{name: "sku_key", def: "VARCHAR(128) NOT NULL DEFAULT 'default'"},
			{name: "error_category", def: "VARCHAR(32) NOT NULL DEFAULT ''"},
			{name: "error_code", def: "VARCHAR(64) NOT NULL DEFAULT ''"},
			{name: "retryable", def: "BOOLEAN NOT NULL DEFAULT 0"},
			{name: "failed_stage", def: "VARCHAR(32) NOT NULL DEFAULT ''"},
			{name: "retry_count", def: "INTEGER NOT NULL DEFAULT 0"},
			{name: "last_error_at", def: "DATETIME"},
		}
		for _, col := range fulAdditions {
			if _, ok := fulCols[col.name]; !ok {
				stmt := fmt.Sprintf("ALTER TABLE fulfillments ADD COLUMN %s %s", col.name, col.def)
				if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("alter fulfillments.%s: %w", col.name, err)
				}
			}
		}

		// Ensure sku_key is never empty before creating composite unique index.
		if _, err := sqlDB.ExecContext(ctx, `
			UPDATE fulfillments
			SET sku_key = 'default'
			WHERE sku_key IS NULL OR TRIM(sku_key) = ''
		`); err != nil {
			return fmt.Errorf("backfill fulfillments.sku_key: %w", err)
		}

		// Backfill fulfillments.order_no from orders where empty.
		ordCols, ordErr := tableColumns(ctx, sqlDB, "orders")
		if ordErr != nil {
			return fmt.Errorf("inspect orders for fulfillments backfill: %w", ordErr)
		}
		if len(ordCols) > 0 {
			if _, err := sqlDB.ExecContext(ctx, `
				UPDATE fulfillments
				SET order_no = COALESCE(
					(SELECT TRIM(o.order_no) FROM orders o WHERE o.id = fulfillments.order_id),
					''
				)
				WHERE order_no = '' OR TRIM(order_no) = ''
			`); err != nil {
				return fmt.Errorf("backfill fulfillments.order_no: %w", err)
			}
		}

		// Guard against any legacy whitespace-duplicate (order_no, sku_key) rows before creating unique index.
		// Prefer keeping delivered rows first, then msg_sent=1 rows, then newest id so unique protection
		// is NEVER stripped from an already-delivered fulfillment.
		if _, err := sqlDB.ExecContext(ctx, `
			UPDATE fulfillments
			SET order_no = ''
			WHERE order_no != ''
			  AND id NOT IN (
				SELECT id FROM (
					SELECT id,
					       ROW_NUMBER() OVER (
					           PARTITION BY order_no, sku_key
					           ORDER BY
					               CASE WHEN LOWER(COALESCE(status, '')) = 'delivered' THEN 0 ELSE 1 END ASC,
					               CASE WHEN COALESCE(msg_sent, 0) = 1 THEN 0 ELSE 1 END ASC,
					               id DESC
					       ) AS rn
					FROM fulfillments
					WHERE order_no != ''
				)
				WHERE rn = 1
			  )
		`); err != nil {
			return fmt.Errorf("dedup legacy fulfillments order_no_sku: %w", err)
		}

		if _, err := sqlDB.ExecContext(ctx, `
			CREATE UNIQUE INDEX IF NOT EXISTS uq_fulfillments_order_no_sku
			ON fulfillments (order_no, sku_key)
			WHERE order_no != ''
		`); err != nil {
			return fmt.Errorf("create uq_fulfillments_order_no_sku: %w", err)
		}
	}

	// 2. fulfillment_slots per-unit slot ledger.
	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS fulfillment_slots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			fulfillment_id INTEGER NOT NULL REFERENCES fulfillments(id) ON DELETE CASCADE,
			order_no VARCHAR(128) NOT NULL,
			sku_key VARCHAR(128) NOT NULL DEFAULT 'default',
			slot_index INTEGER NOT NULL DEFAULT 1,
			state VARCHAR(24) NOT NULL DEFAULT 'claimed',
			inventory_item_id INTEGER REFERENCES inventory_items(id) ON DELETE SET NULL,
			upstream_order_id VARCHAR(128) NOT NULL DEFAULT '',
			content_cipher_or_text TEXT NOT NULL DEFAULT '',
			cost_cny NUMERIC(12, 2),
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			CONSTRAINT uq_fulfillment_slot UNIQUE (order_no, sku_key, slot_index)
		)
	`); err != nil {
		return fmt.Errorf("create fulfillment_slots: %w", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS ix_fulfillment_slots_fulfillment_id
		ON fulfillment_slots (fulfillment_id, slot_index ASC)
	`); err != nil {
		return fmt.Errorf("create ix_fulfillment_slots_fulfillment_id: %w", err)
	}

	// 3. inventory_items 2-phase state machine columns, backfill, and indexes.
	invCols, err := tableColumns(ctx, sqlDB, "inventory_items")
	if err != nil {
		return fmt.Errorf("inspect inventory_items: %w", err)
	}
	if len(invCols) > 0 {
		invAdditions := []columnMigration{
			{name: "expires_at", def: "DATETIME"},
			{name: "status", def: "VARCHAR(20) NOT NULL DEFAULT 'available'"},
			{name: "locked_order_id", def: "INTEGER REFERENCES orders(id) ON DELETE SET NULL"},
			{name: "locked_order_no", def: "VARCHAR(128) NOT NULL DEFAULT ''"},
			{name: "locked_sku_key", def: "VARCHAR(128) NOT NULL DEFAULT ''"},
			{name: "locked_at", def: "DATETIME"},
			{name: "lock_expires_at", def: "DATETIME"},
		}
		for _, col := range invAdditions {
			if _, ok := invCols[col.name]; !ok {
				stmt := fmt.Sprintf("ALTER TABLE inventory_items ADD COLUMN %s %s", col.name, col.def)
				if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("alter inventory_items.%s: %w", col.name, err)
				}
			}
		}

		// Safe backfill of existing inventory_items rows:
		//  - consumed_at IS NOT NULL -> 'consumed'
		//  - empty/NULL status on unconsumed rows -> 'available'
		//  - unconsumed 'available' rows with expires_at <= now -> 'expired'
		//  - active 'locked' rows are preserved across restarts for lease recovery.
		if _, err := sqlDB.ExecContext(ctx, `
			UPDATE inventory_items
			SET status = 'consumed'
			WHERE consumed_at IS NOT NULL
			  AND TRIM(CAST(consumed_at AS TEXT)) != ''
			  AND status != 'consumed'
		`); err != nil {
			return fmt.Errorf("backfill consumed inventory_items: %w", err)
		}
		if _, err := sqlDB.ExecContext(ctx, `
			UPDATE inventory_items
			SET status = 'available'
			WHERE (consumed_at IS NULL OR TRIM(CAST(consumed_at AS TEXT)) = '')
			  AND (status IS NULL OR TRIM(status) = '')
		`); err != nil {
			return fmt.Errorf("backfill available inventory_items: %w", err)
		}
		nowStr := FormatUTCTime(NowUTC())
		if _, err := sqlDB.ExecContext(ctx, `
			UPDATE inventory_items
			SET status = 'expired'
			WHERE (consumed_at IS NULL OR TRIM(CAST(consumed_at AS TEXT)) = '')
			  AND status = 'available'
			  AND `+StockExpiredCond, nowStr); err != nil {
			return fmt.Errorf("backfill expired inventory_items: %w", err)
		}

		invIndexes := []string{
			`CREATE INDEX IF NOT EXISTS ix_inventory_items_avail_fifo ON inventory_items (product_id, status, expires_at, id)`,
			`CREATE INDEX IF NOT EXISTS ix_inventory_items_lock_lookup ON inventory_items (locked_order_no, locked_sku_key, status)`,
			`CREATE INDEX IF NOT EXISTS ix_inventory_items_lock_expires ON inventory_items (status, lock_expires_at) WHERE status = 'locked'`,
		}
		for _, stmt := range invIndexes {
			if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("create inventory refactor index: %w", err)
			}
		}
	}

	// 4. order_operation_logs table & indexes.
	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS order_operation_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			order_id INTEGER REFERENCES orders(id) ON DELETE CASCADE,
			order_no VARCHAR(128) NOT NULL,
			sku_key VARCHAR(128) NOT NULL DEFAULT 'default',
			event_type VARCHAR(40) NOT NULL,
			stage VARCHAR(32) NOT NULL,
			actor VARCHAR(32) NOT NULL,
			status VARCHAR(16) NOT NULL,
			error_category VARCHAR(32) NOT NULL DEFAULT '',
			error_code VARCHAR(64) NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			summary TEXT NOT NULL DEFAULT '',
			metadata_json TEXT NOT NULL DEFAULT '{}',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		return fmt.Errorf("create order_operation_logs: %w", err)
	}
	logIndexes := []string{
		`CREATE INDEX IF NOT EXISTS ix_order_op_logs_order_id ON order_operation_logs (order_id, id ASC)`,
		`CREATE INDEX IF NOT EXISTS ix_order_op_logs_order_no ON order_operation_logs (order_no, id ASC)`,
	}
	for _, stmt := range logIndexes {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create order_operation_logs index: %w", err)
		}
	}

	if len(fulCols) > 0 && len(invCols) > 0 {
		refactorMigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
