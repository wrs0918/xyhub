package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	p3MigratedDBs sync.Map // map[*sql.DB]struct{}
	p3MigrateMu   sync.Mutex
)

// EnsureP3Migrations idempotently applies the P3 schema additions inspired by
// Ydisks-Xianyu-Helper, XianyuAutoAgent, and FishAgent:
//   - automation_runs table for unified automation execution visibility & atomic idempotency claims
//   - accounts: auto_freeship, auto_flower, proxy_url
//   - products: auto_reprice_cny, rate_gift_enabled, rate_gift_content, rate_gift_buyer_daily_once
//   - orders: buyer_rated_at, bargain_stage
//   - reply_rules: item_ids_json, rule_type, reply_once, handoff_notify
//   - chat_conversations: buyer_note
func EnsureP3Migrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := p3MigratedDBs.Load(sqlDB); ok {
		return nil
	}
	p3MigrateMu.Lock()
	defer p3MigrateMu.Unlock()
	if _, ok := p3MigratedDBs.Load(sqlDB); ok {
		return nil
	}

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS automation_runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_key TEXT NOT NULL DEFAULT '',
			task_type TEXT NOT NULL,
			account_id INTEGER NOT NULL DEFAULT 0,
			target_id TEXT NOT NULL DEFAULT '',
			target_title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'success',
			message TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_automation_runs_key ON automation_runs(run_key) WHERE run_key != ''`,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_created ON automation_runs(created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_automation_runs_type_acc ON automation_runs(task_type, account_id, created_at DESC)`,
	}
	for _, stmt := range stmts {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("p3 ddl: %w", err)
		}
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
			table: "accounts",
			cols: []colDef{
				{name: "auto_freeship", ddl: `ALTER TABLE accounts ADD COLUMN auto_freeship INTEGER NOT NULL DEFAULT 0`},
				{name: "auto_flower", ddl: `ALTER TABLE accounts ADD COLUMN auto_flower INTEGER NOT NULL DEFAULT 0`},
				{name: "proxy_url", ddl: `ALTER TABLE accounts ADD COLUMN proxy_url TEXT NOT NULL DEFAULT ''`},
			},
		},
		{
			table: "products",
			cols: []colDef{
				{name: "auto_reprice_cny", ddl: `ALTER TABLE products ADD COLUMN auto_reprice_cny REAL NOT NULL DEFAULT 0`},
				{name: "rate_gift_enabled", ddl: `ALTER TABLE products ADD COLUMN rate_gift_enabled INTEGER NOT NULL DEFAULT 0`},
				{name: "rate_gift_content", ddl: `ALTER TABLE products ADD COLUMN rate_gift_content TEXT NOT NULL DEFAULT ''`},
				{name: "rate_gift_buyer_daily_once", ddl: `ALTER TABLE products ADD COLUMN rate_gift_buyer_daily_once INTEGER NOT NULL DEFAULT 1`},
			},
		},
		{
			table: "orders",
			cols: []colDef{
				{name: "buyer_rated_at", ddl: `ALTER TABLE orders ADD COLUMN buyer_rated_at TEXT`},
				{name: "bargain_stage", ddl: `ALTER TABLE orders ADD COLUMN bargain_stage TEXT NOT NULL DEFAULT ''`},
			},
		},
		{
			table: "reply_rules",
			cols: []colDef{
				{name: "item_ids_json", ddl: `ALTER TABLE reply_rules ADD COLUMN item_ids_json TEXT NOT NULL DEFAULT '[]'`},
				{name: "rule_type", ddl: `ALTER TABLE reply_rules ADD COLUMN rule_type TEXT NOT NULL DEFAULT 'keyword'`},
				{name: "reply_once", ddl: `ALTER TABLE reply_rules ADD COLUMN reply_once INTEGER NOT NULL DEFAULT 0`},
				{name: "handoff_notify", ddl: `ALTER TABLE reply_rules ADD COLUMN handoff_notify INTEGER NOT NULL DEFAULT 0`},
			},
		},
		{
			table: "chat_conversations",
			cols: []colDef{
				{name: "buyer_note", ddl: `ALTER TABLE chat_conversations ADD COLUMN buyer_note TEXT NOT NULL DEFAULT ''`},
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
		p3MigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
