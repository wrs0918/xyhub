package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

var (
	keepAliveMigratedDBs sync.Map // map[*sql.DB]struct{}
	keepAliveMigrateMu   sync.Mutex
)

// EnsureKeepAliveMigrations idempotently applies the account keep-alive,
// relogin_tokens, notification_logs, risk_circuit_states, and alert_guard_states schema additions.
func EnsureKeepAliveMigrations(ctx context.Context, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return fmt.Errorf("sqlDB is nil")
	}
	if _, ok := keepAliveMigratedDBs.Load(sqlDB); ok {
		return nil
	}
	keepAliveMigrateMu.Lock()
	defer keepAliveMigrateMu.Unlock()
	if _, ok := keepAliveMigratedDBs.Load(sqlDB); ok {
		return nil
	}

	acctCols, err := tableColumns(ctx, sqlDB, "accounts")
	if err != nil {
		return fmt.Errorf("inspect accounts: %w", err)
	}
	if len(acctCols) > 0 {
		type colDef struct {
			name string
			ddl  string
		}
		accountAdditions := []colDef{
			{name: "device_id", ddl: `ALTER TABLE accounts ADD COLUMN device_id TEXT NOT NULL DEFAULT ''`},
			{name: "last_keepalive_at", ddl: `ALTER TABLE accounts ADD COLUMN last_keepalive_at TEXT`},
			{name: "keepalive_status", ddl: `ALTER TABLE accounts ADD COLUMN keepalive_status TEXT NOT NULL DEFAULT 'unknown'`},
			{name: "keepalive_error", ddl: `ALTER TABLE accounts ADD COLUMN keepalive_error TEXT NOT NULL DEFAULT ''`},
			{name: "session_refreshed_at", ddl: `ALTER TABLE accounts ADD COLUMN session_refreshed_at TEXT`},
		}
		for _, col := range accountAdditions {
			if _, ok := acctCols[col.name]; !ok {
				if _, err := sqlDB.ExecContext(ctx, col.ddl); err != nil {
					return fmt.Errorf("alter accounts.%s: %w", col.name, err)
				}
			}
		}
	}

	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS relogin_tokens (
			token TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL DEFAULT 0,
			qr_session_json TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			expires_at TEXT NOT NULL,
			used_at TEXT,
			created_at TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create relogin_tokens: %w", err)
	}

	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS notification_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			channel TEXT NOT NULL DEFAULT '',
			success INTEGER NOT NULL DEFAULT 0,
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create notification_logs: %w", err)
	}

	if _, err := sqlDB.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_notification_logs_created_at ON notification_logs(created_at DESC)
	`); err != nil {
		return fmt.Errorf("create idx_notification_logs_created_at: %w", err)
	}

	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS risk_circuit_states (
			account_id INTEGER PRIMARY KEY,
			open_until TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create risk_circuit_states: %w", err)
	}

	if _, err := sqlDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS alert_guard_states (
			guard_key TEXT PRIMARY KEY,
			count INTEGER NOT NULL,
			last_sent_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("create alert_guard_states: %w", err)
	}

	if len(acctCols) > 0 {
		keepAliveMigratedDBs.Store(sqlDB, struct{}{})
	}
	return nil
}
