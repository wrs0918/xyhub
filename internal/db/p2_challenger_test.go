package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
)

func TestP2Challenger_LegacyMigrationAndConcurrentReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "p2_challenger_mig.db")

	rawDB, err := sql.Open("sqlite", buildSQLiteDSN(dbPath, false))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	for _, fn := range []func(context.Context, *sql.DB) error{
		Migrate,
		EnsurePhase2Migrations,
		EnsureAutopilotMigrations,
		EnsureRefactorMigrations,
	} {
		if err := fn(ctx, rawDB); err != nil {
			t.Fatalf("pre-P2 migration failed: %v", err)
		}
	}

	nowStr := FormatUTCTime(NowUTC())
	res, err := rawDB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, enabled, created_at, updated_at)
		VALUES ('SupValid', 'generic_http', 'https://sup.example.com', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := res.LastInsertId()

	// Product 1: valid legacy 1:1
	res, err = rawDB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, warranty_type, created_at, updated_at)
		VALUES ('P-VALID', 'Valid', 30, 'supplier', ?, 'UP-VALID', 'redeem_code', ?, ?)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert p1: %v", err)
	}
	pValidID, _ := res.LastInsertId()

	// Product 2: orphan supplier_id (99999 does not exist in suppliers) -> must not fail migration or insert invalid FK row
	// Disable FK temporarily just to simulate dirty legacy data
	_, _ = rawDB.ExecContext(ctx, `PRAGMA foreign_keys=OFF`)
	res, err = rawDB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, warranty_type, created_at, updated_at)
		VALUES ('P-ORPHAN', 'Orphan', 30, 'supplier', 99999, 'UP-ORPHAN', 'first_login', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert pOrphan: %v", err)
	}
	pOrphanID, _ := res.LastInsertId()
	_, _ = rawDB.ExecContext(ctx, `PRAGMA foreign_keys=ON`)

	// Product 3: supplier_id = NULL -> must not be backfilled
	res, err = rawDB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, warranty_type, created_at, updated_at)
		VALUES ('P-NULL', 'NullSup', 30, 'supplier', NULL, 'UP-NULL', 'first_login', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert pNull: %v", err)
	}
	pNullID, _ := res.LastInsertId()
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	// Open Store and verify backfill
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Store.Open: %v", err)
	}
	defer store.Close()

	bValid, err := store.ListProductSupplierBindings(ctx, pValidID)
	if err != nil || len(bValid) != 1 || bValid[0].WarrantyTier != "redeem_code" || bValid[0].DeliveryMethod != "auto" {
		t.Fatalf("expected 1 valid binding, got len=%d err=%v list=%+v", len(bValid), err, bValid)
	}
	bOrphan, err := store.ListProductSupplierBindings(ctx, pOrphanID)
	if err != nil || len(bOrphan) != 0 {
		t.Fatalf("expected orphan supplier_id skipped, got len=%d err=%v", len(bOrphan), err)
	}
	bNull, err := store.ListProductSupplierBindings(ctx, pNullID)
	if err != nil || len(bNull) != 0 {
		t.Fatalf("expected NULL supplier_id skipped, got len=%d err=%v", len(bNull), err)
	}

	// Concurrent EnsureP2Migrations on same DB handle with cache cleared
	p2MigratedDBs.Delete(store.DB)
	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if mErr := EnsureP2Migrations(ctx, store.DB); mErr != nil {
				errs <- mErr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent EnsureP2Migrations failed: %v", e)
	}

	// Ensure no duplicate bindings created
	bValidAfter, err := store.ListProductSupplierBindings(ctx, pValidID)
	if err != nil || len(bValidAfter) != 1 {
		t.Fatalf("expected 1 binding after concurrent migrations, got %d err=%v", len(bValidAfter), err)
	}
}

func TestP2Challenger_DualSyncReplaceClearAndDeleteVerifiedVsUnverified(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "p2_dualsync.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	sup1 := seedTestSupplier(t, ctx, store, "Sup1")
	sup2 := seedTestSupplier(t, ctx, store, "Sup2")
	sup3 := seedTestSupplier(t, ctx, store, "Sup3")
	sup4 := seedTestSupplier(t, ctx, store, "Sup4")
	nowStr := FormatUTCTime(NowUTC())

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			warranty_type, supplier_id, upstream_sku, created_at, updated_at
		) VALUES ('SKU-DS', 'DualSync', 50, 'supplier', 'card', 'full_period', ?, 'SKU-1', ?, ?)
	`, sup1, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	if err := store.EnsurePrimaryBindingFromProduct(ctx, prodID); err != nil {
		t.Fatalf("EnsurePrimaryBindingFromProduct init: %v", err)
	}

	// Add an unverified binding with lower priority (priority=2) and a verified binding with higher priority number (priority=10).
	bUnverified, err := store.CreateProductSupplierBinding(ctx, ProductSupplierBinding{
		ProductID:   prodID,
		SupplierID:  sup2,
		UpstreamSKU: "SKU-2-UNVER",
		Priority:    2,
		Enabled:     true,
		Verified:    false,
	})
	if err != nil {
		t.Fatalf("create unverified: %v", err)
	}
	bVerifiedBackup, err := store.CreateProductSupplierBinding(ctx, ProductSupplierBinding{
		ProductID:   prodID,
		SupplierID:  sup3,
		UpstreamSKU: "SKU-3-VER",
		Priority:    10,
		Enabled:     true,
		Verified:    true,
	})
	if err != nil {
		t.Fatalf("create verified backup: %v", err)
	}

	// Deleting unverified binding does not disturb primary sup1/SKU-1 on products.
	bTempUnver, err := store.CreateProductSupplierBinding(ctx, ProductSupplierBinding{
		ProductID:   prodID,
		SupplierID:  sup4,
		UpstreamSKU: "SKU-4-TEMP",
		Priority:    5,
		Enabled:     true,
		Verified:    false,
	})
	if err != nil {
		t.Fatalf("create temp unverified: %v", err)
	}
	if err := store.DeleteProductSupplierBinding(ctx, bTempUnver.ID); err != nil {
		t.Fatalf("delete temp unverified: %v", err)
	}
	if err := store.SyncPrimaryBindingToProduct(ctx, prodID); err != nil {
		t.Fatalf("SyncPrimaryBindingToProduct after deleting unverified: %v", err)
	}
	var curSupID sql.NullInt64
	var curSKU string
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if !curSupID.Valid || curSupID.Int64 != sup1 || curSKU != "SKU-1" {
		t.Fatalf("expected primary sup1/SKU-1 untouched after deleting unverified, got sup=%v sku=%q", curSupID, curSKU)
	}

	// Replace primary on products -> sup4/SKU-4: old primary (sup1) must be disabled & demoted, backups preserved.
	if _, err := store.DB.ExecContext(ctx, `UPDATE products SET supplier_id = ?, upstream_sku = 'SKU-4' WHERE id = ?`, sup4, prodID); err != nil {
		t.Fatalf("update product to sup4: %v", err)
	}
	if err := store.EnsurePrimaryBindingFromProduct(ctx, prodID); err != nil {
		t.Fatalf("EnsurePrimaryBindingFromProduct replace sup4: %v", err)
	}

	// Re-promote sup1/SKU-1 back to primary -> sup4 must now be disabled & demoted, sup1 re-enabled at priority=1!
	if _, err := store.DB.ExecContext(ctx, `UPDATE products SET supplier_id = ?, upstream_sku = 'SKU-1' WHERE id = ?`, sup1, prodID); err != nil {
		t.Fatalf("update product back to sup1: %v", err)
	}
	if err := store.EnsurePrimaryBindingFromProduct(ctx, prodID); err != nil {
		t.Fatalf("EnsurePrimaryBindingFromProduct re-promote sup1: %v", err)
	}
	list, _ := store.ListProductSupplierBindings(ctx, prodID)
	bySup := map[int64]ProductSupplierBinding{}
	for _, b := range list {
		bySup[b.SupplierID] = b
	}
	if !bySup[sup1].Enabled || !bySup[sup1].Verified || bySup[sup1].Priority != 1 {
		t.Fatalf("expected sup1 re-enabled at priority=1, got %+v", bySup[sup1])
	}
	if bySup[sup4].Enabled || bySup[sup4].Priority != 100 {
		t.Fatalf("expected sup4 demoted & disabled, got %+v", bySup[sup4])
	}

	// Delete verified primary sup1 -> SyncPrimaryBindingToProduct MUST promote verified backup sup3 (priority=10)
	// over unverified sup2 (priority=2)!
	if err := store.DeleteProductSupplierBinding(ctx, bySup[sup1].ID); err != nil {
		t.Fatalf("delete verified primary sup1: %v", err)
	}
	if err := store.SyncPrimaryBindingToProduct(ctx, prodID); err != nil {
		t.Fatalf("SyncPrimaryBindingToProduct after deleting verified primary: %v", err)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if !curSupID.Valid || curSupID.Int64 != sup3 || curSKU != "SKU-3-VER" {
		t.Fatalf("expected verified sup3 (pri=10) promoted over unverified sup2 (pri=2), got sup=%v sku=%q", curSupID, curSKU)
	}

	// Delete verified backup sup3 -> SyncPrimaryBindingToProduct falls back to remaining enabled unverified sup2.
	if err := store.DeleteProductSupplierBinding(ctx, bVerifiedBackup.ID); err != nil {
		t.Fatalf("delete verified backup sup3: %v", err)
	}
	if err := store.SyncPrimaryBindingToProduct(ctx, prodID); err != nil {
		t.Fatalf("SyncPrimaryBindingToProduct fallback to unverified: %v", err)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if !curSupID.Valid || curSupID.Int64 != sup2 || curSKU != "SKU-2-UNVER" {
		t.Fatalf("expected fallback to enabled sup2 when no verified remain, got sup=%v sku=%q", curSupID, curSKU)
	}

	// Delete last enabled binding sup2 -> products.supplier_id cleared to NULL and upstream_sku = ''.
	if err := store.DeleteProductSupplierBinding(ctx, bUnverified.ID); err != nil {
		t.Fatalf("delete last enabled binding sup2: %v", err)
	}
	if err := store.SyncPrimaryBindingToProduct(ctx, prodID); err != nil {
		t.Fatalf("SyncPrimaryBindingToProduct clear: %v", err)
	}
	_ = store.Reader().QueryRowContext(ctx, `SELECT supplier_id, upstream_sku FROM products WHERE id = ?`, prodID).Scan(&curSupID, &curSKU)
	if curSupID.Valid || curSKU != "" {
		t.Fatalf("expected cleared supplier_id/upstream_sku, got sup=%v sku=%q", curSupID, curSKU)
	}
}
