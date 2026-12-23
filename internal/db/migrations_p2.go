package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	p2MigratedDBs sync.Map // map[*sql.DB]struct{}
	p2MigrateMu   sync.Mutex
)

// EnsureP2Migrations idempotently applies all P2 schema additions:
//   - product_supplier_bindings table & indexes + backfill from legacy products(supplier_id, upstream_sku)
//   - products.delivery_method
//   - fulfillment_slots.supplier_id, fulfillment_slots.upstream_sku
//   - channel_configs.last_sync_at, last_sync_status, last_sync_error
//   - channel_sync_logs table & indexes
func EnsureP2Migrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := p2MigratedDBs.Load(sqlDB); ok {
		return nil
	}
	p2MigrateMu.Lock()
	defer p2MigrateMu.Unlock()
	if _, ok := p2MigratedDBs.Load(sqlDB); ok {
		return nil
	}

	// 1. product_supplier_bindings table & indexes.
	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS product_supplier_bindings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
			supplier_id INTEGER NOT NULL REFERENCES suppliers(id) ON DELETE CASCADE,
			upstream_sku VARCHAR(128) NOT NULL,
			supplier_params_json TEXT NOT NULL DEFAULT '{}',
			priority INTEGER NOT NULL DEFAULT 100,
			warranty_tier VARCHAR(32) NOT NULL DEFAULT '',
			delivery_method VARCHAR(32) NOT NULL DEFAULT '',
			enabled BOOLEAN NOT NULL DEFAULT 1,
			verified BOOLEAN NOT NULL DEFAULT 0,
			last_cost_cny NUMERIC(12, 2),
			last_stock INTEGER,
			last_checked_at DATETIME,
			last_error TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			CONSTRAINT uq_product_supplier_binding UNIQUE (product_id, supplier_id, upstream_sku)
		)
	`); err != nil {
		return fmt.Errorf("create product_supplier_bindings: %w", err)
	}
	psbIndexes := []string{
		`CREATE INDEX IF NOT EXISTS ix_psb_product_priority ON product_supplier_bindings (product_id, enabled, verified, priority ASC, id ASC)`,
		`CREATE INDEX IF NOT EXISTS ix_psb_supplier_id ON product_supplier_bindings (supplier_id, enabled)`,
	}
	for _, stmt := range psbIndexes {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create product_supplier_bindings index: %w", err)
		}
	}

	// 2. Column additions on existing tables.
	type tableSpec struct {
		table string
		cols  []columnMigration
	}
	specs := []tableSpec{
		{
			table: "products",
			cols: []columnMigration{
				{name: "delivery_method", def: "VARCHAR(32) NOT NULL DEFAULT ''"},
			},
		},
		{
			table: "fulfillment_slots",
			cols: []columnMigration{
				{name: "supplier_id", def: "INTEGER"},
				{name: "upstream_sku", def: "VARCHAR(128) NOT NULL DEFAULT ''"},
			},
		},
		{
			table: "channel_configs",
			cols: []columnMigration{
				{name: "last_sync_at", def: "DATETIME"},
				{name: "last_sync_status", def: "VARCHAR(24) NOT NULL DEFAULT ''"},
				{name: "last_sync_error", def: "TEXT NOT NULL DEFAULT ''"},
			},
		},
	}

	tableReady := make(map[string]bool, len(specs)+1)
	for _, spec := range specs {
		existing, err := tableColumns(ctx, sqlDB, spec.table)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", spec.table, err)
		}
		if len(existing) == 0 {
			continue
		}
		tableReady[spec.table] = true
		for _, col := range spec.cols {
			if _, ok := existing[col.name]; !ok {
				stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", spec.table, col.name, col.def)
				if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("alter %s.%s: %w", spec.table, col.name, err)
				}
			}
		}
	}

	// 3. channel_sync_logs table & indexes.
	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS channel_sync_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel_id INTEGER NOT NULL REFERENCES channel_configs(id) ON DELETE CASCADE,
			channel_code VARCHAR(64) NOT NULL,
			product_id INTEGER,
			sku_code VARCHAR(64) NOT NULL DEFAULT '',
			external_item_id VARCHAR(128) NOT NULL DEFAULT '',
			reason VARCHAR(32) NOT NULL DEFAULT '',
			status VARCHAR(24) NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		return fmt.Errorf("create channel_sync_logs: %w", err)
	}
	syncLogIndexes := []string{
		`CREATE INDEX IF NOT EXISTS ix_channel_sync_logs_ch_id ON channel_sync_logs (channel_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS ix_channel_sync_logs_prod_id ON channel_sync_logs (product_id, id DESC)`,
	}
	for _, stmt := range syncLogIndexes {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create channel_sync_logs index: %w", err)
		}
	}

	// 4. Backfill existing legacy 1:1 products(supplier_id, upstream_sku) rows.
	supCols, err := tableColumns(ctx, sqlDB, "suppliers")
	if err != nil {
		return fmt.Errorf("inspect suppliers: %w", err)
	}
	if len(supCols) > 0 {
		tableReady["suppliers"] = true
	}
	if tableReady["products"] && tableReady["suppliers"] {
		nowStr := FormatUTCTime(NowUTC())
		if _, err := sqlDB.ExecContext(ctx, `
			INSERT OR IGNORE INTO product_supplier_bindings (
				product_id, supplier_id, upstream_sku, supplier_params_json,
				priority, warranty_tier, delivery_method, enabled, verified,
				last_cost_cny, last_stock, last_checked_at, last_error,
				created_at, updated_at
			)
			SELECT
				p.id,
				p.supplier_id,
				TRIM(p.upstream_sku),
				COALESCE(NULLIF(TRIM(p.supplier_params_json), ''), '{}'),
				1,
				COALESCE(NULLIF(LOWER(TRIM(p.warranty_type)), ''), 'first_login'),
				CASE
					WHEN LOWER(TRIM(COALESCE(p.delivery_method, ''))) IN ('', 'instant', 'auto') THEN 'auto'
					ELSE LOWER(TRIM(p.delivery_method))
				END,
				1,
				1,
				p.upstream_cost_cny,
				p.upstream_stock,
				p.upstream_checked_at,
				'',
				?,
				?
			FROM products p
			WHERE p.supplier_id IS NOT NULL
			  AND p.supplier_id > 0
			  AND TRIM(COALESCE(p.upstream_sku, '')) != ''
			  AND EXISTS (SELECT 1 FROM suppliers s WHERE s.id = p.supplier_id)
		`, nowStr, nowStr); err != nil {
			return fmt.Errorf("backfill product_supplier_bindings: %w", err)
		}
	}

	if tableReady["products"] && tableReady["fulfillment_slots"] && tableReady["channel_configs"] && tableReady["suppliers"] {
		p2MigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
