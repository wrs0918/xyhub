package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	perfMigratedDBs sync.Map // map[*sql.DB]struct{}
	perfMigrateMu   sync.Mutex
)

type perfIndexSpec struct {
	table   string
	reqCols []string
	ddl     string
}

var hotPathPerfIndexes = []perfIndexSpec{
	{
		table:   "orders",
		reqCols: []string{"account_id", "status", "is_history", "paid_at"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_orders_acct_status_hist_paid ON orders(account_id, status, is_history, paid_at)`,
	},
	{
		table:   "orders",
		reqCols: []string{"status", "created_at"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_orders_status_created ON orders(status, created_at DESC)`,
	},
	{
		table:   "orders",
		reqCols: []string{"status", "rated_at", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_orders_lower_status_rated ON orders(LOWER(status), rated_at, id DESC)`,
	},
	{
		table:   "orders",
		reqCols: []string{"account_id", "created_at", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_orders_acct_created_id ON orders(account_id, created_at DESC, id DESC)`,
	},
	{
		table:   "chat_conversations",
		reqCols: []string{"role", "account_id", "unread_count", "last_message_at", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_chat_conv_role_acct_last ON chat_conversations(role, account_id, unread_count, last_message_at DESC, id DESC)`,
	},
	{
		table:   "platform_items",
		reqCols: []string{"account_id", "status", "product_id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_platform_items_acct_status_prod ON platform_items(account_id, status, product_id)`,
	},
	{
		table:   "platform_items",
		reqCols: []string{"status", "updated_at", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_platform_items_status_updated ON platform_items(status, updated_at DESC, id DESC)`,
	},
	{
		table:   "inventory_items",
		reqCols: []string{"product_id", "consumed_at", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_inventory_items_prod_consumed_id ON inventory_items(product_id, consumed_at, id)`,
	},
	{
		table:   "inventory_items",
		reqCols: []string{"product_id", "expires_at", "id", "consumed_at"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_inventory_items_avail_exp_id ON inventory_items(product_id, expires_at, id) WHERE consumed_at IS NULL`,
	},
	{
		table:   "stock_items",
		reqCols: []string{"product_id", "is_used", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_stock_items_prod_used_id ON stock_items(product_id, is_used, id)`,
	},
	{
		table:   "listings",
		reqCols: []string{"account_id", "item_id", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_listings_acct_item_id ON listings(account_id, item_id, id DESC)`,
	},
	{
		table:   "reply_rules",
		reqCols: []string{"enabled", "account_id", "item_id", "id"},
		ddl:     `CREATE INDEX IF NOT EXISTS idx_reply_rules_enabled_acct_item ON reply_rules(enabled, account_id, item_id, id DESC)`,
	},
}

// EnsurePerfMigrations idempotently applies hot-path covering indexes across orders,
// fulfillments, chat_conversations, platform_items, inventory_items, listings, and reply_rules.
func EnsurePerfMigrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := perfMigratedDBs.Load(sqlDB); ok {
		return nil
	}
	perfMigrateMu.Lock()
	defer perfMigrateMu.Unlock()
	if _, ok := perfMigratedDBs.Load(sqlDB); ok {
		return nil
	}

	colsCache := make(map[string]map[string]struct{}, 8)
	getCols := func(table string) (map[string]struct{}, error) {
		if cols, ok := colsCache[table]; ok {
			return cols, nil
		}
		cols, err := tableColumns(ctx, sqlDB, table)
		if err != nil {
			return nil, err
		}
		colsCache[table] = cols
		return cols, nil
	}

	coreTablesReady := true
	coreTables := []string{"orders", "fulfillments", "chat_conversations", "platform_items", "inventory_items"}
	for _, tbl := range coreTables {
		cols, err := getCols(tbl)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", tbl, err)
		}
		if len(cols) == 0 {
			coreTablesReady = false
		}
	}

	for _, spec := range hotPathPerfIndexes {
		cols, err := getCols(spec.table)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", spec.table, err)
		}
		if len(cols) == 0 {
			continue
		}
		allPresent := true
		for _, c := range spec.reqCols {
			if _, ok := cols[c]; !ok {
				allPresent = false
				break
			}
		}
		if !allPresent {
			continue
		}
		if _, err := sqlDB.ExecContext(ctx, spec.ddl); err != nil {
			return fmt.Errorf("create perf index on %s: %w", spec.table, err)
		}
	}

	// Drop 3 exact duplicate indexes (already defined in migrations.go) and
	// 1 prefix-covered inventory_items index (ix_inventory_items_product_id is
	// strictly prefix-covered by ix_inventory_items_avail_fifo(product_id, status, expires_at, id)).
	dropRedundantIndexes := []string{
		`DROP INDEX IF EXISTS idx_fulfillments_status_updated`,
		`DROP INDEX IF EXISTS idx_chat_conv_acct_order`,
		`DROP INDEX IF EXISTS idx_chat_conv_acct_buyer_last`,
		`DROP INDEX IF EXISTS ix_inventory_items_product_id`,
	}
	for _, stmt := range dropRedundantIndexes {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("drop redundant index: %w", err)
		}
	}

	// Normalize legacy uppercase orders.status values to lowercase so hot-path
	// queries can use direct equality (`o.status IN (...)`) and hit indexes.
	if ordCols, err := getCols("orders"); err == nil && len(ordCols) > 0 {
		if _, hasStatus := ordCols["status"]; hasStatus {
			if _, err := sqlDB.ExecContext(ctx, `
				UPDATE orders SET status = LOWER(status)
				WHERE status IS NOT NULL AND status != LOWER(status)
			`); err != nil {
				return fmt.Errorf("normalize orders.status lowercase: %w", err)
			}
		}
	}

	if coreTablesReady {
		perfMigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
