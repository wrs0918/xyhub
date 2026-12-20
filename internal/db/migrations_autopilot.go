package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	autopilotMigratedDBs sync.Map // map[*sql.DB]struct{}
	autopilotMigrateMu   sync.Mutex
)

// EnsureAutopilotMigrations idempotently applies the Phase 0 autopilot schema:
//   - Tables: item_daily_metrics, growth_experiments, optimization_playbooks,
//     channel_spend_logs, budget_buckets (with default 3-bucket caps).
//   - Columns on platform_items, orders, and products for cooldown locks,
//     OOS debouncing, cost-drop guards, refund breakers, FAQ guides, and attribution.
//
// Xianyu (`xianyu`) is configured as the default first-stage experimental channel.
func EnsureAutopilotMigrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := autopilotMigratedDBs.Load(sqlDB); ok {
		return nil
	}
	autopilotMigrateMu.Lock()
	defer autopilotMigrateMu.Unlock()
	if _, ok := autopilotMigratedDBs.Load(sqlDB); ok {
		return nil
	}

	tableDDLs := []string{
		`CREATE TABLE IF NOT EXISTS item_daily_metrics (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			item_id TEXT NOT NULL,
			metric_date TEXT NOT NULL,
			exposure_count INTEGER NOT NULL DEFAULT 0,
			view_count INTEGER NOT NULL DEFAULT 0,
			want_count INTEGER NOT NULL DEFAULT 0,
			delta_exposure INTEGER NOT NULL DEFAULT 0,
			delta_view INTEGER NOT NULL DEFAULT 0,
			delta_want INTEGER NOT NULL DEFAULT 0,
			exposure_degraded INTEGER NOT NULL DEFAULT 0,
			consult_count INTEGER NOT NULL DEFAULT 0,
			order_count INTEGER NOT NULL DEFAULT 0,
			refund_count INTEGER NOT NULL DEFAULT 0,
			price_cny REAL NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(account_id, item_id, metric_date)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_item_daily_metrics_date ON item_daily_metrics(metric_date)`,
		`CREATE INDEX IF NOT EXISTS idx_item_daily_metrics_acct_item_date ON item_daily_metrics(account_id, item_id, metric_date DESC)`,

		`CREATE TABLE IF NOT EXISTS growth_experiments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel TEXT NOT NULL DEFAULT 'xianyu',
			experiment_type TEXT NOT NULL,
			hypothesis TEXT NOT NULL,
			target_ref TEXT NOT NULL DEFAULT '',
			budget_bucket TEXT NOT NULL DEFAULT '',
			budget_cap_cny REAL NOT NULL DEFAULT 0,
			before_snapshot_json TEXT NOT NULL DEFAULT '{}',
			success_metric TEXT NOT NULL DEFAULT '',
			kill_condition TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'proposed',
			result_json TEXT NOT NULL DEFAULT '{}',
			start_at TEXT,
			eval_at TEXT,
			ended_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_growth_experiments_status_ch ON growth_experiments(status, channel)`,
		`CREATE INDEX IF NOT EXISTS idx_growth_experiments_target ON growth_experiments(target_ref, status)`,

		`CREATE TABLE IF NOT EXISTS optimization_playbooks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel TEXT NOT NULL DEFAULT 'xianyu',
			category TEXT NOT NULL DEFAULT '',
			pattern_type TEXT NOT NULL,
			title TEXT NOT NULL,
			rule_json TEXT NOT NULL DEFAULT '{}',
			win_count INTEGER NOT NULL DEFAULT 0,
			loss_count INTEGER NOT NULL DEFAULT 0,
			confidence REAL NOT NULL DEFAULT 0,
			active INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_optimization_playbooks_ch_active ON optimization_playbooks(channel, active, pattern_type)`,

		`CREATE TABLE IF NOT EXISTS channel_spend_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel TEXT NOT NULL DEFAULT 'xianyu',
			attribution_source TEXT NOT NULL DEFAULT 'organic',
			experiment_id INTEGER,
			budget_bucket TEXT NOT NULL DEFAULT '',
			amount_cny REAL NOT NULL DEFAULT 0,
			amount_usd REAL NOT NULL DEFAULT 0,
			note TEXT NOT NULL DEFAULT '',
			spent_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_channel_spend_logs_spent_at ON channel_spend_logs(spent_at)`,
		`CREATE INDEX IF NOT EXISTS idx_channel_spend_logs_attr ON channel_spend_logs(attribution_source, spent_at)`,

		`CREATE TABLE IF NOT EXISTS budget_buckets (
			code TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			monthly_cap_usd REAL NOT NULL DEFAULT 0,
			spent_usd REAL NOT NULL DEFAULT 0,
			single_cap_usd REAL NOT NULL DEFAULT 0,
			consecutive_failures INTEGER NOT NULL DEFAULT 0,
			paused INTEGER NOT NULL DEFAULT 0,
			pause_reason TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,

		// Phase A: Auto-list flywheel opportunity pool & category blacklist.
		`CREATE TABLE IF NOT EXISTS opportunity_pool (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel TEXT NOT NULL DEFAULT 'xianyu',
			supplier_id INTEGER NOT NULL,
			upstream_sku TEXT NOT NULL,
			product_id INTEGER,
			title TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			image_url TEXT NOT NULL DEFAULT '',
			image_fail_count INTEGER NOT NULL DEFAULT 0,
			image_fail_reason TEXT NOT NULL DEFAULT '',
			image_next_retry_at TEXT,
			supplier_params_json TEXT NOT NULL DEFAULT '{}',
			category_key TEXT NOT NULL DEFAULT '',
			category_risk TEXT NOT NULL DEFAULT 'unknown',
			cost_cny REAL NOT NULL DEFAULT 0,
			suggested_price_cny REAL NOT NULL DEFAULT 0,
			est_net_profit_cny REAL NOT NULL DEFAULT 0,
			est_margin_pct REAL NOT NULL DEFAULT 0,
			refund_risk_cny REAL NOT NULL DEFAULT 0,
			demand_score REAL NOT NULL DEFAULT 0,
			upstream_stock INTEGER,
			in_stock INTEGER NOT NULL DEFAULT 0,
			peer_count INTEGER NOT NULL DEFAULT 0,
			peer_median_price_cny REAL,
			peer_want_sum INTEGER NOT NULL DEFAULT 0,
			compliance_status TEXT NOT NULL DEFAULT 'pending',
			score REAL NOT NULL DEFAULT 0,
			score_breakdown_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL DEFAULT 'candidate',
			reject_reason TEXT NOT NULL DEFAULT '',
			violation_reason TEXT NOT NULL DEFAULT '',
			listed_item_id TEXT NOT NULL DEFAULT '',
			listed_title TEXT NOT NULL DEFAULT '',
			listed_account_id INTEGER,
			listed_at TEXT,
			probed_at TEXT,
			probe_status TEXT NOT NULL DEFAULT '',
			probe_reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(supplier_id, upstream_sku)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_opportunity_pool_status_score ON opportunity_pool(status, score DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_opportunity_pool_category ON opportunity_pool(category_key, status)`,

		`CREATE TABLE IF NOT EXISTS category_blacklist (
			category_key TEXT PRIMARY KEY,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
	}
	for _, ddl := range tableDDLs {
		if _, err := sqlDB.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("create autopilot schema: %w", err)
		}
	}

	// Idempotently seed the 3 isolated monthly budget buckets from the consensus plan.
	nowStr := FormatUTCTime(NowUTC())
	seedBuckets := []struct {
		code      string
		name      string
		monthCap  float64
		singleCap float64
	}{
		{"bucket_ads", "买量测投预算桶", 30.0, 10.0},
		{"bucket_sourcing", "选品与新源测试预算桶", 20.0, 5.0},
		{"bucket_channel", "渠道入驻与域名杂项预算桶", 20.0, 10.0},
	}
	for _, b := range seedBuckets {
		if _, err := sqlDB.ExecContext(ctx, `
			INSERT OR IGNORE INTO budget_buckets
				(code, name, monthly_cap_usd, spent_usd, single_cap_usd, consecutive_failures, paused, pause_reason, updated_at)
			VALUES (?, ?, ?, 0, ?, 0, 0, '', ?)
		`, b.code, b.name, b.monthCap, b.singleCap, nowStr); err != nil {
			return fmt.Errorf("seed budget bucket %s: %w", b.code, err)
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
			table: "platform_items",
			cols: []colDef{
				{name: "last_core_edit_at", ddl: `ALTER TABLE platform_items ADD COLUMN last_core_edit_at TEXT`},
				{name: "relist_round", ddl: `ALTER TABLE platform_items ADD COLUMN relist_round INTEGER NOT NULL DEFAULT 0`},
			},
		},
		{
			table: "orders",
			cols: []colDef{
				{name: "attribution_source", ddl: `ALTER TABLE orders ADD COLUMN attribution_source TEXT NOT NULL DEFAULT ''`},
				{name: "experiment_id", ddl: `ALTER TABLE orders ADD COLUMN experiment_id INTEGER`},
			},
		},
		{
			table: "products",
			cols: []colDef{
				{name: "oos_streak", ddl: `ALTER TABLE products ADD COLUMN oos_streak INTEGER NOT NULL DEFAULT 0`},
				{name: "cost_drop_guard_pct", ddl: `ALTER TABLE products ADD COLUMN cost_drop_guard_pct REAL NOT NULL DEFAULT 40`},
				{name: "refund_breaker_rate", ddl: `ALTER TABLE products ADD COLUMN refund_breaker_rate REAL NOT NULL DEFAULT 0.20`},
				{name: "faq_guide", ddl: `ALTER TABLE products ADD COLUMN faq_guide TEXT NOT NULL DEFAULT ''`},
				{name: "upstream_gone_streak", ddl: `ALTER TABLE products ADD COLUMN upstream_gone_streak INTEGER NOT NULL DEFAULT 0`},
				{name: "upstream_gone_since", ddl: `ALTER TABLE products ADD COLUMN upstream_gone_since TEXT`},
				{name: "archived_at", ddl: `ALTER TABLE products ADD COLUMN archived_at TEXT`},
			},
		},
		{
			table: "opportunity_pool",
			cols: []colDef{
				{name: "supplier_params_json", ddl: `ALTER TABLE opportunity_pool ADD COLUMN supplier_params_json TEXT NOT NULL DEFAULT '{}'`},
				{name: "listed_title", ddl: `ALTER TABLE opportunity_pool ADD COLUMN listed_title TEXT NOT NULL DEFAULT ''`},
				{name: "probed_at", ddl: `ALTER TABLE opportunity_pool ADD COLUMN probed_at TEXT`},
				{name: "probe_status", ddl: `ALTER TABLE opportunity_pool ADD COLUMN probe_status TEXT NOT NULL DEFAULT ''`},
				{name: "probe_reason", ddl: `ALTER TABLE opportunity_pool ADD COLUMN probe_reason TEXT NOT NULL DEFAULT ''`},
				{name: "image_fail_count", ddl: `ALTER TABLE opportunity_pool ADD COLUMN image_fail_count INTEGER NOT NULL DEFAULT 0`},
				{name: "image_fail_reason", ddl: `ALTER TABLE opportunity_pool ADD COLUMN image_fail_reason TEXT NOT NULL DEFAULT ''`},
				{name: "image_next_retry_at", ddl: `ALTER TABLE opportunity_pool ADD COLUMN image_next_retry_at TEXT`},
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
		autopilotMigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
