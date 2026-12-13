package db

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFreshDBInitAndHelpers(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "fresh.db")

	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open fresh DB failed: %v", err)
	}
	defer store.Close()

	// Verify WAL mode and foreign_keys=ON
	var journalMode string
	if err := store.DB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode failed: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", journalMode)
	}
	var fk int
	if err := store.DB.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatalf("PRAGMA foreign_keys failed: %v", err)
	}
	if fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fk)
	}

	// Verify all 19 expected tables exist
	expectedTables := []string{
		"accounts", "products", "platform_items", "listings", "reply_rules",
		"messages", "chat_conversations", "chat_sync_states", "orders",
		"sync_states", "inventory_items", "fulfillments", "admin_sessions",
		"settings", "audit_logs", "qr_login_sessions", "suppliers",
		"channel_configs", "redeem_codes",
	}
	for _, tbl := range expectedTables {
		cols, err := tableColumns(ctx, store.DB, tbl)
		if err != nil {
			t.Fatalf("tableColumns(%s) failed: %v", tbl, err)
		}
		if len(cols) == 0 {
			t.Fatalf("expected table %q to exist", tbl)
		}
	}

	// Verify new columns on products and orders
	prodCols, err := tableColumns(ctx, store.DB, "products")
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"warranty_type", "auto_downshelf_on_oos", "upstream_stock", "upstream_cost_cny", "upstream_checked_at"} {
		if _, ok := prodCols[col]; !ok {
			t.Fatalf("products missing column %q", col)
		}
	}
	ordCols, err := tableColumns(ctx, store.DB, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ordCols["channel"]; !ok {
		t.Fatalf("orders missing column %q", "channel")
	}

	// Test Settings helpers
	if val, found, err := store.GetSetting(ctx, "missing", "fallback"); err != nil || found || val != "fallback" {
		t.Fatalf("unexpected GetSetting missing: val=%q found=%v err=%v", val, found, err)
	}
	if err := store.SetSetting(ctx, "theme", "dark"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, "theme", "light"); err != nil {
		t.Fatal(err)
	}
	if val, found, err := store.GetSetting(ctx, "theme", ""); err != nil || !found || val != "light" {
		t.Fatalf("unexpected GetSetting theme: val=%q found=%v err=%v", val, found, err)
	}

	// Test IsAutomationEnabled
	enabled, err := store.IsAutomationEnabled(ctx, false)
	if err != nil || enabled {
		t.Fatalf("expected automation default false, got %v err=%v", enabled, err)
	}
	if err := store.SetSetting(ctx, "automation_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	enabled, err = store.IsAutomationEnabled(ctx, false)
	if err != nil || !enabled {
		t.Fatalf("expected automation true from DB, got %v err=%v", enabled, err)
	}

	// Test LogAudit
	if err := store.LogAudit(ctx, "", "test.action", "hello audit"); err != nil {
		t.Fatal(err)
	}
	var actor, action, detail, createdAt string
	if err := store.DB.QueryRowContext(ctx, "SELECT actor, action, detail, created_at FROM audit_logs LIMIT 1").Scan(&actor, &action, &detail, &createdAt); err != nil {
		t.Fatal(err)
	}
	if actor != "admin" || action != "test.action" || detail != "hello audit" {
		t.Fatalf("unexpected audit row: actor=%q action=%q detail=%q", actor, action, detail)
	}
	if _, err := ParseUTCTime(createdAt); err != nil {
		t.Fatalf("invalid created_at timestamp %q: %v", createdAt, err)
	}

	// Re-running Migrate must be idempotent
	if err := Migrate(ctx, store.DB); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}
}

func TestUTCTimestampRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 4, 7, 15, 30, 123456000, time.UTC)
	formatted := FormatUTCTime(now)
	if formatted != "2026-12-04T07:15:30.123456+00:00" {
		t.Fatalf("unexpected formatted UTC time: %q", formatted)
	}
	parsed, err := ParseUTCTime(formatted)
	if err != nil {
		t.Fatalf("ParseUTCTime failed: %v", err)
	}
	if !parsed.Equal(now) {
		t.Fatalf("round-trip mismatch: got %v want %v", parsed, now)
	}
	// Also parse SQLAlchemy space-separated naive UTC timestamp
	parsedNaive, err := ParseUTCTime("2026-12-03 12:58:00.123456")
	if err != nil {
		t.Fatalf("ParseUTCTime naive failed: %v", err)
	}
	if parsedNaive.Year() != 2026 || parsedNaive.Month() != 12 || parsedNaive.Day() != 3 {
		t.Fatalf("unexpected parsed naive date: %v", parsedNaive)
	}
}

func TestIdempotentMigrationOnExistingXianyuDBCopy(t *testing.T) {
	srcPath := filepath.Join("..", "..", "data", "xianyu.db")
	if _, err := os.Stat(srcPath); os.IsNotExist(err) {
		t.Skip("data/xianyu.db not present; skipping existing DB migration test")
	}

	dstPath := filepath.Join(t.TempDir(), "xianyu_copy.db")
	if err := copyFile(srcPath, dstPath); err != nil {
		t.Fatalf("copy existing db failed: %v", err)
	}

	ctx := context.Background()
	store, err := Open(ctx, dstPath)
	if err != nil {
		t.Fatalf("Open/Migrate on copy of data/xianyu.db failed: %v", err)
	}
	defer store.Close()

	// Verify new tables and columns exist after migration
	for _, tbl := range []string{"channel_configs", "redeem_codes"} {
		cols, err := tableColumns(ctx, store.DB, tbl)
		if err != nil || len(cols) == 0 {
			t.Fatalf("expected migrated table %q, err=%v", tbl, err)
		}
	}
	prodCols, err := tableColumns(ctx, store.DB, "products")
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"warranty_type", "auto_downshelf_on_oos", "upstream_stock", "upstream_cost_cny", "upstream_checked_at"} {
		if _, ok := prodCols[col]; !ok {
			t.Fatalf("migrated products missing column %q", col)
		}
	}
	ordCols, err := tableColumns(ctx, store.DB, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ordCols["channel"]; !ok {
		t.Fatalf("migrated orders missing column %q", "channel")
	}

	// Second Migrate must also succeed cleanly
	if err := Migrate(ctx, store.DB); err != nil {
		t.Fatalf("idempotent re-migrate on copy failed: %v", err)
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func TestEnsurePerfMigrations_CoveringIndexesAndQueryPlans(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "perf_idx.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Re-run EnsurePerfMigrations idempotently
	if err := EnsurePerfMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsurePerfMigrations idempotent re-run: %v", err)
	}

	expectedIndexes := []string{
		"idx_orders_acct_status_hist_paid",
		"idx_orders_status_created",
		"idx_orders_lower_status_rated",
		"ix_fulfillments_status_updated",
		"ix_chat_conversations_order_no",
		"ix_chat_conversations_buyer",
		"idx_platform_items_acct_status_prod",
		"idx_inventory_items_prod_consumed_id",
		"idx_listings_acct_item_id",
		"idx_reply_rules_enabled_acct_item",
	}
	droppedIndexes := []string{
		"idx_fulfillments_status_updated",
		"idx_chat_conv_acct_order",
		"idx_chat_conv_acct_buyer_last",
		"ix_inventory_items_product_id",
	}
	present := make(map[string]bool)
	rows, err := store.Reader().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'index'`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			present[name] = true
		}
	}
	_ = rows.Close()

	for _, idx := range expectedIndexes {
		if !present[idx] {
			t.Fatalf("expected covering index %q to exist in sqlite_master", idx)
		}
	}
	for _, idx := range droppedIndexes {
		if present[idx] {
			t.Fatalf("expected redundant/duplicate index %q to be dropped", idx)
		}
	}
}
