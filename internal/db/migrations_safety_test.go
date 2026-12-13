package db

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// #15: Concurrent Ensure*Migrations on a cold DB must never race on ALTER TABLE ADD COLUMN.
func TestEnsureMigrations_ConcurrentSafety(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "concurrent_mig.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Clear caches to simulate cold concurrent startup across all 6 Ensure*Migrations.
	refactorMigratedDBs.Delete(store.DB)
	stockOpsMigratedDBs.Delete(store.DB)
	perfMigratedDBs.Delete(store.DB)
	keepAliveMigratedDBs.Delete(store.DB)
	phase2MigratedDBs.Delete(store.DB)
	aicsMigratedDBs.Delete(store.DB)

	const goroutines = 12
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines*6)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := EnsureRefactorMigrations(ctx, store.DB); err != nil {
				errCh <- err
			}
			if err := EnsureStockOpsMigrations(ctx, store.DB); err != nil {
				errCh <- err
			}
			if err := EnsurePerfMigrations(ctx, store.DB); err != nil {
				errCh <- err
			}
			if err := EnsureKeepAliveMigrations(ctx, store.DB); err != nil {
				errCh <- err
			}
			if err := EnsurePhase2Migrations(ctx, store.DB); err != nil {
				errCh <- err
			}
			if err := EnsureAICSMigrations(ctx, store.DB); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent migration error: %v", e)
	}
}

// #15: Legacy duplicate (order_no, sku_key) dedup must preserve delivered / msg_sent=1 rows over newer failed rows.
func TestEnsureRefactorMigrations_DedupPreservesDeliveredRow(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "dedup_delivered.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	nowStr := FormatUTCTime(NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('acc-dd', 'Shop', 'c=1', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	r1, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, created_at, updated_at)
		VALUES (?, 'ORD-DUP-1', 'b1', 'c1', 10, 1, 'paid', ?, ?)
	`, accID, nowStr, nowStr)
	o1, _ := r1.LastInsertId()
	r2, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, created_at, updated_at)
		VALUES (?, 'ORD-DUP-2', 'b1', 'c1', 10, 1, 'paid', ?, ?)
	`, accID, nowStr, nowStr)
	o2, _ := r2.LastInsertId()

	// Drop unique index temporarily to inject legacy duplicate (order_no, sku_key) rows.
	if _, err := store.DB.ExecContext(ctx, `DROP INDEX IF EXISTS uq_fulfillments_order_no_sku`); err != nil {
		t.Fatalf("drop unique index: %v", err)
	}
	f1Res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, msg_sent, created_at, updated_at)
		VALUES (?, 'ORD-SAME', 'SKU-X', 'delivered', 'stock', 1, ?, ?)
	`, o1, nowStr, nowStr)
	f1ID, _ := f1Res.LastInsertId()
	f2Res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, msg_sent, created_at, updated_at)
		VALUES (?, 'ORD-SAME', 'SKU-X', 'failed', 'stock', 0, ?, ?)
	`, o2, nowStr, nowStr)
	f2ID, _ := f2Res.LastInsertId()

	refactorMigratedDBs.Delete(store.DB)
	if err := EnsureRefactorMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureRefactorMigrations: %v", err)
	}

	var f1OrdNo, f2OrdNo string
	_ = store.Reader().QueryRowContext(ctx, `SELECT order_no FROM fulfillments WHERE id = ?`, f1ID).Scan(&f1OrdNo)
	_ = store.Reader().QueryRowContext(ctx, `SELECT order_no FROM fulfillments WHERE id = ?`, f2ID).Scan(&f2OrdNo)
	if f1OrdNo != "ORD-SAME" {
		t.Fatalf("delivered row lost order_no: got %q, want ORD-SAME", f1OrdNo)
	}
	if f2OrdNo != "" {
		t.Fatalf("newer failed duplicate row should have order_no cleared, got %q", f2OrdNo)
	}
}

// #13 & #18: EnsurePerfMigrations normalizes uppercase orders.status to lowercase and drops legacy duplicate indexes.
func TestEnsurePerfMigrations_LowercaseStatusAndDropsDuplicateIndexes(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "perf_upgrade.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	nowStr := FormatUTCTime(NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('acc-up', 'Shop', 'c=1', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, created_at, updated_at)
		VALUES (?, 'ORD-UPPER', 'b1', 'c1', 10, 1, 'PAID', ?, ?)
	`, accID, nowStr, nowStr)

	// Re-create the legacy duplicate indexes to simulate upgrading an existing NAS DB.
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_fulfillments_status_updated ON fulfillments(status, updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_conv_acct_order ON chat_conversations(account_id, order_no)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_conv_acct_buyer_last ON chat_conversations(account_id, buyer_id, last_message_at DESC)`,
		`CREATE INDEX IF NOT EXISTS ix_inventory_items_product_id ON inventory_items(product_id)`,
	} {
		if _, err := store.DB.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("create legacy duplicate index: %v", err)
		}
	}

	perfMigratedDBs.Delete(store.DB)
	if err := EnsurePerfMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsurePerfMigrations: %v", err)
	}

	var status string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM orders WHERE order_no = 'ORD-UPPER'`).Scan(&status)
	if status != "paid" {
		t.Fatalf("expected status normalized to 'paid', got %q", status)
	}
	for _, dropped := range []string{
		"idx_fulfillments_status_updated",
		"idx_chat_conv_acct_order",
		"idx_chat_conv_acct_buyer_last",
		"ix_inventory_items_product_id",
	} {
		var cnt int
		_ = store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, dropped).Scan(&cnt)
		if cnt != 0 {
			t.Fatalf("expected legacy duplicate index %q to be dropped on upgrade", dropped)
		}
	}
}

// #46: OrderOperationLog redacts custom secrets, third-party tokens, and generic key=value pairs.
func TestAppendOrderLog_CustomSecretRedaction(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "log_redact.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	nowStr := FormatUTCTime(NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('acc-rd', 'Shop', 'c=1', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	rOrd, _ := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, created_at, updated_at)
		VALUES (?, 'ORD-REDACT-1', 'b1', 'c1', 10, 1, 'paid', ?, ?)
	`, accID, nowStr, nowStr)
	ordID, _ := rOrd.LastInsertId()

	if err := store.AppendOrderLog(ctx, OrderOperationLog{
		OrderID:      ordID,
		OrderNo:      "ORD-REDACT-1",
		EventType:    OrderEventFulfillFailed,
		Stage:        "supplier",
		Actor:        "scheduler",
		Status:       "error",
		Summary:      "upstream error with custom=MY_SUPER_SECRET_999 and api_key=abc12345678 and sk-1234567890abcdef1234",
		MetadataJSON: `{"detail":"failed with MY_SUPER_SECRET_999 and webhook_secret=whsec_99887766"}`,
		Secrets:      []string{"MY_SUPER_SECRET_999"},
	}); err != nil {
		t.Fatalf("AppendOrderLog: %v", err)
	}

	logs, err := store.ListOrderLogs(ctx, ordID, "ORD-REDACT-1", 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("ListOrderLogs: len=%d err=%v", len(logs), err)
	}
	for _, forbidden := range []string{"MY_SUPER_SECRET_999", "abc12345678", "sk-1234567890abcdef1234", "whsec_99887766"} {
		if strings.Contains(logs[0].Summary, forbidden) || strings.Contains(logs[0].MetadataJSON, forbidden) {
			t.Fatalf("secret %q leaked into order log: summary=%q meta=%q", forbidden, logs[0].Summary, logs[0].MetadataJSON)
		}
	}
}
