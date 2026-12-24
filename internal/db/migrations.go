package db

import (
	"context"
	"database/sql"
	"fmt"
)

var baseSchemaDDL = []string{
	`CREATE TABLE IF NOT EXISTS accounts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id VARCHAR(64) NOT NULL UNIQUE,
		nickname VARCHAR(100) NOT NULL DEFAULT '',
		cookie TEXT NOT NULL DEFAULT '',
		seller_type VARCHAR(24) NOT NULL DEFAULT 'unknown',
		enabled BOOLEAN NOT NULL DEFAULT 1,
		ws_connected BOOLEAN NOT NULL DEFAULT 0,
		status VARCHAR(24) NOT NULL DEFAULT 'offline',
		cookie_status VARCHAR(32) NOT NULL DEFAULT 'unknown',
		last_error TEXT NOT NULL DEFAULT '',
		last_seen_at DATETIME,
		auto_reply BOOLEAN NOT NULL DEFAULT 1,
		auto_delivery BOOLEAN NOT NULL DEFAULT 1,
		auto_polish BOOLEAN NOT NULL DEFAULT 0,
		auto_rate BOOLEAN NOT NULL DEFAULT 0,
		auto_relist BOOLEAN NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS suppliers (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name VARCHAR(100) NOT NULL UNIQUE,
		adapter VARCHAR(32) NOT NULL DEFAULT 'generic_http',
		base_url TEXT NOT NULL DEFAULT '',
		api_key TEXT NOT NULL DEFAULT '',
		config_json TEXT NOT NULL DEFAULT '{}',
		enabled BOOLEAN NOT NULL DEFAULT 1,
		last_status VARCHAR(16) NOT NULL DEFAULT 'unknown',
		last_error TEXT NOT NULL DEFAULT '',
		last_balance NUMERIC(14, 4),
		balance_currency VARCHAR(8) NOT NULL DEFAULT '',
		last_checked_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS products (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		sku_code VARCHAR(64) NOT NULL UNIQUE,
		name VARCHAR(200) NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		default_price_cny NUMERIC(12, 2) NOT NULL DEFAULT 0.00,
		delivery_mode VARCHAR(24) NOT NULL DEFAULT 'stock',
		delivery_template TEXT NOT NULL DEFAULT '{content}',
		title_keywords_json TEXT NOT NULL DEFAULT '[]',
		image_paths TEXT NOT NULL DEFAULT '[]',
		webhook_url TEXT NOT NULL DEFAULT '',
		webhook_method VARCHAR(12) NOT NULL DEFAULT 'POST',
		webhook_headers_json TEXT NOT NULL DEFAULT '{}',
		webhook_body_template TEXT NOT NULL DEFAULT '',
		webhook_response_field VARCHAR(120) NOT NULL DEFAULT 'content',
		webhook_timeout_sec INTEGER NOT NULL DEFAULT 20,
		supplier_id INTEGER REFERENCES suppliers(id) ON DELETE SET NULL,
		upstream_sku VARCHAR(128) NOT NULL DEFAULT '',
		supplier_params_json TEXT NOT NULL DEFAULT '{}',
		margin_guard BOOLEAN NOT NULL DEFAULT 1,
		min_profit_cny NUMERIC(12, 2) NOT NULL DEFAULT 0.00,
		max_cost_cny NUMERIC(12, 2),
		low_stock_alert INTEGER NOT NULL DEFAULT 3,
		auto_relist BOOLEAN NOT NULL DEFAULT 0,
		active BOOLEAN NOT NULL DEFAULT 1,
		warranty_type TEXT DEFAULT 'first_login',
		auto_downshelf_on_oos BOOLEAN DEFAULT 0,
		upstream_stock INTEGER,
		upstream_cost_cny NUMERIC(12, 2),
		upstream_checked_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS platform_items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		product_id INTEGER REFERENCES products(id) ON DELETE SET NULL,
		item_id VARCHAR(64) NOT NULL,
		title VARCHAR(200) NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		price_cny NUMERIC(12, 2) NOT NULL DEFAULT 0.00,
		quantity INTEGER NOT NULL DEFAULT 1,
		status VARCHAR(24) NOT NULL DEFAULT 'online',
		category_id VARCHAR(64) NOT NULL DEFAULT '',
		image_urls_json TEXT NOT NULL DEFAULT '[]',
		video_url TEXT NOT NULL DEFAULT '',
		want_count INTEGER NOT NULL DEFAULT 0,
		view_count INTEGER NOT NULL DEFAULT 0,
		polished_at DATETIME,
		relisted_item_id VARCHAR(64) NOT NULL DEFAULT '',
		synced_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		CONSTRAINT uq_platform_item_account UNIQUE (account_id, item_id)
	)`,
	`CREATE TABLE IF NOT EXISTS listings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		product_id INTEGER REFERENCES products(id) ON DELETE SET NULL,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		item_id VARCHAR(64) NOT NULL DEFAULT '',
		title VARCHAR(200) NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		price NUMERIC(12, 2) NOT NULL DEFAULT 0.01,
		quantity INTEGER NOT NULL DEFAULT 1,
		category_id VARCHAR(64) NOT NULL DEFAULT '',
		category_name VARCHAR(120) NOT NULL DEFAULT '',
		address_json TEXT NOT NULL DEFAULT '{}',
		image_paths TEXT NOT NULL DEFAULT '[]',
		video_path TEXT,
		shipping_method VARCHAR(24) NOT NULL DEFAULT 'none',
		status VARCHAR(24) NOT NULL DEFAULT 'draft',
		is_preset BOOLEAN NOT NULL DEFAULT 0,
		source_listing_id INTEGER,
		scheduled_at DATETIME,
		published_at DATETIME,
		last_error TEXT NOT NULL DEFAULT '',
		version INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS reply_rules (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name VARCHAR(100) NOT NULL DEFAULT '',
		account_id INTEGER REFERENCES accounts(id) ON DELETE CASCADE,
		item_id VARCHAR(64) NOT NULL DEFAULT '',
		keyword VARCHAR(200) NOT NULL DEFAULT '',
		match_type VARCHAR(24) NOT NULL DEFAULT 'contains',
		reply_text TEXT NOT NULL DEFAULT '',
		enabled BOOLEAN NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		external_id VARCHAR(128) NOT NULL DEFAULT '',
		conversation_id VARCHAR(128) NOT NULL,
		sender_id VARCHAR(64) NOT NULL DEFAULT '',
		buyer_name VARCHAR(100) NOT NULL DEFAULT '',
		item_id VARCHAR(64) NOT NULL DEFAULT '',
		direction VARCHAR(12) NOT NULL,
		content TEXT NOT NULL,
		handled BOOLEAN NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		msg_type VARCHAR(24) NOT NULL DEFAULT 'text',
		source VARCHAR(12) NOT NULL DEFAULT 'live',
		payload_json TEXT NOT NULL DEFAULT '{}',
		sender_nick VARCHAR(100) NOT NULL DEFAULT '',
		platform_version INTEGER NOT NULL DEFAULT 0,
		CONSTRAINT uq_message_external UNIQUE (account_id, external_id)
	)`,
	`CREATE TABLE IF NOT EXISTS chat_conversations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		conversation_id VARCHAR(128) NOT NULL,
		role VARCHAR(12) NOT NULL DEFAULT 'seller',
		buyer_id VARCHAR(64) NOT NULL DEFAULT '',
		buyer_nick VARCHAR(100) NOT NULL DEFAULT '',
		buyer_avatar TEXT NOT NULL DEFAULT '',
		item_id VARCHAR(64) NOT NULL DEFAULT '',
		item_title VARCHAR(200) NOT NULL DEFAULT '',
		item_image TEXT NOT NULL DEFAULT '',
		last_message TEXT NOT NULL DEFAULT '',
		last_message_at DATETIME,
		last_message_direction VARCHAR(12) NOT NULL DEFAULT '',
		unread_count INTEGER NOT NULL DEFAULT 0,
		message_count INTEGER NOT NULL DEFAULT 0,
		order_no VARCHAR(128) NOT NULL DEFAULT '',
		platform_version INTEGER NOT NULL DEFAULT 0,
		sort_index INTEGER NOT NULL DEFAULT 0,
		history_complete BOOLEAN NOT NULL DEFAULT 0,
		history_synced_at DATETIME,
		last_read_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		CONSTRAINT uq_chat_conversation UNIQUE (account_id, conversation_id)
	)`,
	`CREATE TABLE IF NOT EXISTS chat_sync_states (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
		status VARCHAR(24) NOT NULL DEFAULT 'idle',
		mode VARCHAR(16) NOT NULL DEFAULT '',
		phase VARCHAR(16) NOT NULL DEFAULT '',
		conversations_total INTEGER NOT NULL DEFAULT 0,
		conversations_done INTEGER NOT NULL DEFAULT 0,
		messages_imported INTEGER NOT NULL DEFAULT 0,
		messages_skipped INTEGER NOT NULL DEFAULT 0,
		started_at DATETIME,
		finished_at DATETIME,
		last_success_at DATETIME,
		last_incremental_at DATETIME,
		history_imported_at DATETIME,
		error TEXT NOT NULL DEFAULT '',
		risk_paused_until DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS orders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		order_no VARCHAR(128) NOT NULL UNIQUE,
		product_id INTEGER REFERENCES products(id) ON DELETE SET NULL,
		item_id VARCHAR(64) NOT NULL DEFAULT '',
		item_title VARCHAR(200) NOT NULL DEFAULT '',
		item_image TEXT NOT NULL DEFAULT '',
		buyer_id VARCHAR(64) NOT NULL DEFAULT '',
		buyer_nick VARCHAR(100) NOT NULL DEFAULT '',
		conversation_id VARCHAR(128) NOT NULL DEFAULT '',
		amount NUMERIC(12, 2) NOT NULL DEFAULT 0.00,
		quantity INTEGER NOT NULL DEFAULT 1,
		status VARCHAR(32) NOT NULL DEFAULT 'unknown',
		source VARCHAR(16) NOT NULL DEFAULT 'live',
		channel VARCHAR(32) DEFAULT 'xianyu',
		sku_spec TEXT NOT NULL DEFAULT '',
		is_history BOOLEAN NOT NULL DEFAULT 0,
		order_created_at DATETIME,
		paid_at DATETIME,
		shipped_at DATETIME,
		completed_at DATETIME,
		refund_at DATETIME,
		closed_at DATETIME,
		rated_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS sync_states (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
		running BOOLEAN NOT NULL DEFAULT 0,
		status VARCHAR(24) NOT NULL DEFAULT 'idle',
		scope VARCHAR(16) NOT NULL DEFAULT 'all',
		mode VARCHAR(16) NOT NULL DEFAULT 'full',
		phase VARCHAR(24) NOT NULL DEFAULT 'idle',
		percent INTEGER NOT NULL DEFAULT 0,
		cursor_json TEXT NOT NULL DEFAULT '{}',
		counts_json TEXT NOT NULL DEFAULT '{}',
		started_at DATETIME,
		finished_at DATETIME,
		last_sync_at DATETIME,
		last_full_sync_at DATETIME,
		risk_paused_until DATETIME,
		error TEXT NOT NULL DEFAULT '',
		message TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS inventory_items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
		content TEXT NOT NULL,
		content_hash VARCHAR(64) NOT NULL DEFAULT '',
		order_id INTEGER REFERENCES orders(id) ON DELETE SET NULL,
		order_no VARCHAR(128) NOT NULL DEFAULT '',
		consumed_at DATETIME,
		expires_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS fulfillments (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		order_id INTEGER NOT NULL UNIQUE REFERENCES orders(id) ON DELETE CASCADE,
		status VARCHAR(32) NOT NULL DEFAULT 'pending',
		mode VARCHAR(24) NOT NULL DEFAULT '',
		external_order_id VARCHAR(128) NOT NULL DEFAULT '',
		delivered_content TEXT NOT NULL DEFAULT '',
		ship_confirmed BOOLEAN NOT NULL DEFAULT 0,
		msg_sent BOOLEAN NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		supplier_id INTEGER,
		cost_cny NUMERIC(12, 2),
		upstream_status VARCHAR(32) NOT NULL DEFAULT '',
		sub_deliveries_json TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS admin_sessions (
		token_hash VARCHAR(64) PRIMARY KEY,
		csrf_token VARCHAR(64) NOT NULL,
		expires_at DATETIME NOT NULL,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS settings (
		key VARCHAR(80) PRIMARY KEY,
		value TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS audit_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		actor VARCHAR(40) NOT NULL DEFAULT 'admin',
		action VARCHAR(80) NOT NULL,
		detail TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS qr_login_sessions (
		session_id VARCHAR(64) PRIMARY KEY,
		state_json TEXT NOT NULL DEFAULT '{}',
		status VARCHAR(24) NOT NULL DEFAULT 'waiting',
		expires_at DATETIME NOT NULL,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS channel_configs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		code VARCHAR(64) NOT NULL UNIQUE,
		name VARCHAR(120) NOT NULL DEFAULT '',
		kind VARCHAR(32) NOT NULL DEFAULT 'inbound',
		enabled BOOLEAN NOT NULL DEFAULT 0,
		secret TEXT NOT NULL DEFAULT '',
		api_key TEXT NOT NULL DEFAULT '',
		config_json TEXT NOT NULL DEFAULT '{}',
		fee_rate NUMERIC(8, 4) NOT NULL DEFAULT 0,
		fee_cap_cny NUMERIC(12, 2),
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS redeem_codes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		code VARCHAR(64) NOT NULL UNIQUE,
		product_id INTEGER NOT NULL REFERENCES products(id) ON DELETE CASCADE,
		batch_id VARCHAR(64) NOT NULL DEFAULT '',
		channel VARCHAR(32) NOT NULL DEFAULT 'redeem',
		price_cny NUMERIC(12, 2) NOT NULL DEFAULT 0,
		status VARCHAR(24) NOT NULL DEFAULT 'unused',
		order_id INTEGER REFERENCES orders(id) ON DELETE SET NULL,
		delivered_content TEXT NOT NULL DEFAULT '',
		redeemed_at DATETIME,
		redeemed_ip VARCHAR(64) NOT NULL DEFAULT '',
		expires_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS compliance_rules (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		term VARCHAR(120) NOT NULL UNIQUE,
		mode VARCHAR(16) NOT NULL DEFAULT 'rule',
		category VARCHAR(32) NOT NULL DEFAULT 'exaggeration',
		severity VARCHAR(16) NOT NULL DEFAULT 'medium',
		penalty INTEGER NOT NULL DEFAULT 15,
		replacement TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		evidence_source VARCHAR(32) NOT NULL DEFAULT 'official_rule',
		enabled BOOLEAN NOT NULL DEFAULT 1,
		created_at VARCHAR(40) NOT NULL,
		updated_at VARCHAR(40) NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS product_spec_mappings (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		account_id INTEGER NOT NULL DEFAULT 0,
		platform_item_id TEXT NOT NULL DEFAULT '',
		spec_keyword TEXT NOT NULL,
		product_id INTEGER NOT NULL,
		priority INTEGER NOT NULL DEFAULT 0,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`,
}

var postMigrationIndexes = []string{
	`CREATE INDEX IF NOT EXISTS ix_accounts_seller_enabled ON accounts (seller_type, enabled)`,
	`CREATE INDEX IF NOT EXISTS ix_products_supplier_id ON products (supplier_id)`,
	`CREATE INDEX IF NOT EXISTS ix_products_active_mode ON products (active, delivery_mode)`,
	`CREATE INDEX IF NOT EXISTS ix_platform_items_account_id ON platform_items (account_id)`,
	`CREATE INDEX IF NOT EXISTS ix_platform_items_item_id ON platform_items (item_id)`,
	`CREATE INDEX IF NOT EXISTS ix_platform_items_status ON platform_items (status)`,
	`CREATE INDEX IF NOT EXISTS ix_platform_items_product_status ON platform_items (product_id, status)`,
	`CREATE INDEX IF NOT EXISTS ix_listings_source_listing_id ON listings (source_listing_id)`,
	`CREATE INDEX IF NOT EXISTS ix_listings_preset_status ON listings (is_preset, status)`,
	`CREATE INDEX IF NOT EXISTS ix_messages_conversation_id ON messages (conversation_id)`,
	`CREATE INDEX IF NOT EXISTS ix_messages_thread ON messages (account_id, conversation_id, created_at, id)`,
	`CREATE INDEX IF NOT EXISTS ix_chat_conversations_account_id ON chat_conversations (account_id)`,
	`CREATE INDEX IF NOT EXISTS ix_chat_conversations_conversation_id ON chat_conversations (conversation_id)`,
	`CREATE INDEX IF NOT EXISTS ix_chat_conversations_order_no ON chat_conversations (account_id, order_no)`,
	`CREATE INDEX IF NOT EXISTS ix_chat_conversations_buyer ON chat_conversations (account_id, buyer_id, last_message_at DESC)`,
	`CREATE INDEX IF NOT EXISTS ix_orders_account_status_created ON orders (account_id, status, created_at, id)`,
	`CREATE INDEX IF NOT EXISTS ix_orders_channel_status ON orders (channel, status, created_at)`,
	`CREATE INDEX IF NOT EXISTS ix_orders_status ON orders (status)`,
	`CREATE INDEX IF NOT EXISTS ix_orders_product_id ON orders (product_id)`,
	`CREATE INDEX IF NOT EXISTS ix_inventory_items_avail ON inventory_items (product_id, id) WHERE consumed_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS ix_inventory_items_order_id ON inventory_items (order_id) WHERE order_id IS NOT NULL`,
	`CREATE INDEX IF NOT EXISTS ix_inventory_items_content_hash ON inventory_items (content_hash)`,
	`CREATE INDEX IF NOT EXISTS ix_fulfillments_status_updated ON fulfillments (status, updated_at)`,
	`CREATE INDEX IF NOT EXISTS ix_redeem_codes_product_status ON redeem_codes (product_id, status)`,
	`CREATE INDEX IF NOT EXISTS ix_redeem_codes_batch ON redeem_codes (batch_id)`,
	`CREATE INDEX IF NOT EXISTS ix_compliance_rules_mode_enabled ON compliance_rules (mode, enabled)`,
	`CREATE INDEX IF NOT EXISTS ix_product_spec_mappings_lookup ON product_spec_mappings (enabled, platform_item_id, priority DESC)`,
	`CREATE INDEX IF NOT EXISTS ix_product_spec_mappings_product ON product_spec_mappings (product_id)`,
}

type columnMigration struct {
	name string
	def  string
}

var columnMigrations = map[string][]columnMigration{
	"accounts": {
		{name: "seller_type", def: "VARCHAR(24) DEFAULT 'unknown'"},
		{name: "ws_connected", def: "BOOLEAN DEFAULT 0"},
		{name: "cookie_status", def: "VARCHAR(32) DEFAULT 'unknown'"},
	},
	"listings": {
		{name: "quantity", def: "INTEGER DEFAULT 1"},
		{name: "category_id", def: "VARCHAR(64) DEFAULT ''"},
		{name: "category_name", def: "VARCHAR(120) DEFAULT ''"},
		{name: "address_json", def: "TEXT DEFAULT '{}'"},
		{name: "video_path", def: "TEXT"},
		{name: "shipping_method", def: "VARCHAR(24) DEFAULT 'none'"},
		{name: "is_preset", def: "BOOLEAN DEFAULT 0"},
		{name: "source_listing_id", def: "INTEGER"},
	},
	"reply_rules": {
		{name: "name", def: "VARCHAR(100) DEFAULT ''"},
		{name: "match_type", def: "VARCHAR(24) DEFAULT 'contains'"},
		{name: "reply_text", def: "TEXT DEFAULT ''"},
	},
	"messages": {
		{name: "sender_id", def: "VARCHAR(64) DEFAULT ''"},
		{name: "buyer_name", def: "VARCHAR(100) DEFAULT ''"},
		{name: "msg_type", def: "VARCHAR(24) DEFAULT 'text'"},
		{name: "source", def: "VARCHAR(12) DEFAULT 'live'"},
		{name: "payload_json", def: "TEXT DEFAULT '{}'"},
		{name: "sender_nick", def: "VARCHAR(100) DEFAULT ''"},
		{name: "platform_version", def: "INTEGER DEFAULT 0"},
	},
	"orders": {
		{name: "item_title", def: "VARCHAR(200) DEFAULT ''"},
		{name: "item_image", def: "TEXT DEFAULT ''"},
		{name: "buyer_nick", def: "VARCHAR(100) DEFAULT ''"},
		{name: "source", def: "VARCHAR(16) DEFAULT 'live'"},
		{name: "is_history", def: "BOOLEAN DEFAULT 0"},
		{name: "order_created_at", def: "DATETIME"},
		{name: "shipped_at", def: "DATETIME"},
		{name: "completed_at", def: "DATETIME"},
		{name: "refund_at", def: "DATETIME"},
		{name: "closed_at", def: "DATETIME"},
		{name: "rated_at", def: "DATETIME"},
		{name: "channel", def: "VARCHAR(32) DEFAULT 'xianyu'"},
		{name: "sku_spec", def: "TEXT NOT NULL DEFAULT ''"},
	},
	"inventory_items": {
		{name: "content_hash", def: "VARCHAR(64) DEFAULT ''"},
		{name: "order_no", def: "VARCHAR(128) DEFAULT ''"},
		{name: "expires_at", def: "DATETIME"},
	},
	"fulfillments": {
		{name: "mode", def: "VARCHAR(24) DEFAULT ''"},
		{name: "external_order_id", def: "VARCHAR(128) DEFAULT ''"},
		{name: "delivered_content", def: "TEXT DEFAULT ''"},
		{name: "ship_confirmed", def: "BOOLEAN DEFAULT 0"},
		{name: "msg_sent", def: "BOOLEAN DEFAULT 0"},
		{name: "supplier_id", def: "INTEGER"},
		{name: "cost_cny", def: "NUMERIC(12, 2)"},
		{name: "upstream_status", def: "VARCHAR(32) DEFAULT ''"},
		{name: "sub_deliveries_json", def: "TEXT NOT NULL DEFAULT ''"},
	},
	"products": {
		{name: "supplier_id", def: "INTEGER REFERENCES suppliers(id) ON DELETE SET NULL"},
		{name: "upstream_sku", def: "VARCHAR(128) DEFAULT ''"},
		{name: "supplier_params_json", def: "TEXT DEFAULT '{}'"},
		{name: "margin_guard", def: "BOOLEAN DEFAULT 1"},
		{name: "min_profit_cny", def: "NUMERIC(12, 2) DEFAULT 0"},
		{name: "max_cost_cny", def: "NUMERIC(12, 2)"},
		{name: "warranty_type", def: "TEXT DEFAULT 'first_login'"},
		{name: "auto_downshelf_on_oos", def: "BOOLEAN DEFAULT 0"},
		{name: "upstream_stock", def: "INTEGER"},
		{name: "upstream_cost_cny", def: "NUMERIC(12, 2)"},
		{name: "upstream_checked_at", def: "DATETIME"},
	},
	"audit_logs": {
		{name: "actor", def: "VARCHAR(40) DEFAULT 'admin'"},
	},
}

// Migrate creates all required tables and applies idempotent column & index
// upgrades so both fresh databases and existing Python SQLite files work seamlessly.
func Migrate(ctx context.Context, sqlDB *sql.DB) error {
	for _, stmt := range baseSchemaDDL {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply base schema: %w", err)
		}
	}

	for tableName, cols := range columnMigrations {
		existing, err := tableColumns(ctx, sqlDB, tableName)
		if err != nil {
			return fmt.Errorf("inspect table %s: %w", tableName, err)
		}
		if len(existing) == 0 {
			continue
		}
		for _, col := range cols {
			if _, ok := existing[col.name]; !ok {
				alter := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", tableName, col.name, col.def)
				if _, err := sqlDB.ExecContext(ctx, alter); err != nil {
					return fmt.Errorf("alter %s.%s: %w", tableName, col.name, err)
				}
			}
		}
	}

	// Idempotent post-migration upgrades mirroring app/db.py
	if cols, err := tableColumns(ctx, sqlDB, "listings"); err == nil && len(cols) > 0 {
		if _, err := sqlDB.ExecContext(ctx, `
			UPDATE listings
			SET is_preset = 1, status = 'preset'
			WHERE source_listing_id IS NULL
			  AND (item_id IS NULL OR item_id = '')
			  AND status IN ('draft', 'approved', 'failed')
		`); err != nil {
			return fmt.Errorf("upgrade preset listings: %w", err)
		}
	}

	for _, stmt := range postMigrationIndexes {
		if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create index: %w", err)
		}
	}

	return nil
}

type rowQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func tableColumns(ctx context.Context, sqlDB rowQueryer, tableName string) (map[string]struct{}, error) {
	rows, err := sqlDB.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", tableName))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]struct{})
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultVal, &pk); err != nil {
			return nil, err
		}
		cols[name] = struct{}{}
	}
	return cols, rows.Err()
}
