package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	phase2MigratedDBs sync.Map // map[*sql.DB]struct{}
	phase2MigrateMu   sync.Mutex
)

// EnsurePhase2Migrations idempotently applies the Phase 2 schema additions for
// OOS price-hike protection, order confirmation nudging, and zombie-item relisting.
func EnsurePhase2Migrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := phase2MigratedDBs.Load(sqlDB); ok {
		return nil
	}
	phase2MigrateMu.Lock()
	defer phase2MigrateMu.Unlock()
	if _, ok := phase2MigratedDBs.Load(sqlDB); ok {
		return nil
	}

	type colDef struct {
		name string
		ddl  string
	}
	type tableSpec struct {
		table string
		cols  []colDef
	}

	specs := []tableSpec{
		{
			table: "products",
			cols: []colDef{
				{name: "oos_strategy", ddl: `ALTER TABLE products ADD COLUMN oos_strategy TEXT NOT NULL DEFAULT ''`},
				{name: "oos_hike_price_cny", ddl: `ALTER TABLE products ADD COLUMN oos_hike_price_cny REAL NOT NULL DEFAULT 0`},
				{name: "price_ref_cost_cny", ddl: `ALTER TABLE products ADD COLUMN price_ref_cost_cny REAL`},
			},
		},
		{
			table: "platform_items",
			cols: []colDef{
				{name: "oos_protected", ddl: `ALTER TABLE platform_items ADD COLUMN oos_protected INTEGER NOT NULL DEFAULT 0`},
				{name: "pre_oos_price_cny", ddl: `ALTER TABLE platform_items ADD COLUMN pre_oos_price_cny REAL`},
				{name: "oos_protected_at", ddl: `ALTER TABLE platform_items ADD COLUMN oos_protected_at TEXT`},
				{name: "oos_downshelved", ddl: `ALTER TABLE platform_items ADD COLUMN oos_downshelved INTEGER NOT NULL DEFAULT 0`},
				{name: "oos_downshelved_at", ddl: `ALTER TABLE platform_items ADD COLUMN oos_downshelved_at TEXT`},
				{name: "exposure_count", ddl: `ALTER TABLE platform_items ADD COLUMN exposure_count INTEGER NOT NULL DEFAULT 0`},
				{name: "removed_at", ddl: `ALTER TABLE platform_items ADD COLUMN removed_at TEXT`},
				{name: "removed_reason", ddl: `ALTER TABLE platform_items ADD COLUMN removed_reason TEXT NOT NULL DEFAULT ''`},
				{name: "removed_suspected_violation", ddl: `ALTER TABLE platform_items ADD COLUMN removed_suspected_violation INTEGER NOT NULL DEFAULT 0`},
			},
		},
		{
			table: "orders",
			cols: []colDef{
				{name: "nudge_sent_at", ddl: `ALTER TABLE orders ADD COLUMN nudge_sent_at TEXT`},
			},
		},
		{
			table: "listings",
			cols: []colDef{
				{name: "source_item_id", ddl: `ALTER TABLE listings ADD COLUMN source_item_id TEXT NOT NULL DEFAULT ''`},
			},
		},
	}

	migratedAny := 0
	for _, spec := range specs {
		existing, err := tableColumns(ctx, sqlDB, spec.table)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", spec.table, err)
		}
		if len(existing) == 0 {
			continue
		}
		migratedAny++
		for _, col := range spec.cols {
			if _, ok := existing[col.name]; !ok {
				if _, err := sqlDB.ExecContext(ctx, col.ddl); err != nil {
					return fmt.Errorf("alter %s.%s: %w", spec.table, col.name, err)
				}
			}
		}
	}

	if migratedAny == len(specs) {
		phase2MigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
