package db

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/secretbox"
)

func seedTestSupplier(t *testing.T, ctx context.Context, store *Store, name string) int64 {
	t.Helper()
	nowStr := FormatUTCTime(NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, enabled, created_at, updated_at)
		VALUES (?, 'generic_http', 'https://example.com', 1, ?, ?)
	`, name, nowStr, nowStr)
	if err != nil {
		t.Fatalf("seed supplier %q: %v", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("supplier LastInsertId: %v", err)
	}
	return id
}

func TestEnsureP2Migrations_BackfillAndIdempotency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "p2_legacy.db")

	// Simulate an existing pre-P2 database by running base + earlier migrations only.
	rawDB, err := sql.Open("sqlite", buildSQLiteDSN(dbPath, false))
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if err := Migrate(ctx, rawDB); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := EnsurePhase2Migrations(ctx, rawDB); err != nil {
		t.Fatalf("EnsurePhase2Migrations: %v", err)
	}
	if err := EnsureAutopilotMigrations(ctx, rawDB); err != nil {
		t.Fatalf("EnsureAutopilotMigrations: %v", err)
	}
	if err := EnsureRefactorMigrations(ctx, rawDB); err != nil {
		t.Fatalf("EnsureRefactorMigrations: %v", err)
	}

	nowStr := FormatUTCTime(NowUTC())
	supRes, err := rawDB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, enabled, created_at, updated_at)
		VALUES ('SupLegacy', 'generic_http', 'https://sup.example.com', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier: %v", err)
	}
	supID, _ := supRes.LastInsertId()

	// Legacy product 1: valid 1:1 supplier + upstream_sku + probe telemetry.
	checkedStr := "2026-12-20T10:00:00+00:00"
	p1Res, err := rawDB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode,
			supplier_id, upstream_sku, supplier_params_json,
			warranty_type, upstream_stock, upstream_cost_cny, upstream_checked_at,
			created_at, updated_at
		) VALUES ('SKU-LEG-1', 'Legacy 1', 50, 'supplier', ?, 'UP-1', '{"plan":"pro"}', 'full_period', 12, 18.5, ?, ?, ?)
	`, supID, checkedStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert legacy product 1: %v", err)
	}
	p1ID, _ := p1Res.LastInsertId()

	// Legacy product 2: empty warranty_type -> should default to 'first_login' and delivery_method='auto'.
	p2Res, err := rawDB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode,
			supplier_id, upstream_sku, warranty_type, created_at, updated_at
		) VALUES ('SKU-LEG-2', 'Legacy 2', 30, 'supplier', ?, 'UP-2', '', ?, ?)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert legacy product 2: %v", err)
	}
	p2ID, _ := p2Res.LastInsertId()

	// Legacy product 3: blank upstream_sku -> must NOT be backfilled.
	p3Res, err := rawDB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode,
			supplier_id, upstream_sku, created_at, updated_at
		) VALUES ('SKU-LEG-3', 'Legacy No SKU', 20, 'supplier', ?, '   ', ?, ?)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert legacy product 3: %v", err)
	}
	p3ID, _ := p3Res.LastInsertId()

	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	// Open via Store.Open -> triggers PingAndMigrate -> EnsureP2Migrations.
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Store.Open: %v", err)
	}
	defer store.Close()

	// Verify schema columns & tables.
	for _, tc := range []struct {
		table string
		cols  []string
	}{
		{"products", []string{"delivery_method"}},
		{"fulfillment_slots", []string{"supplier_id", "upstream_sku"}},
		{"channel_configs", []string{"last_sync_at", "last_sync_status", "last_sync_error"}},
		{"product_supplier_bindings", []string{"product_id", "supplier_id", "upstream_sku", "priority", "warranty_tier", "delivery_method", "enabled", "verified"}},
		{"channel_sync_logs", []string{"channel_id", "channel_code", "product_id", "status", "duration_ms"}},
	} {
		cols, cErr := tableColumns(ctx, store.Reader(), tc.table)
		if cErr != nil {
			t.Fatalf("tableColumns(%s): %v", tc.table, cErr)
		}
		for _, col := range tc.cols {
			if _, ok := cols[col]; !ok {
				t.Fatalf("table %s missing column %q", tc.table, col)
			}
		}
	}

	// Verify indexes exist.
	for _, idxName := range []string{
		"ix_psb_product_priority",
		"ix_psb_supplier_id",
		"ix_channel_sync_logs_ch_id",
		"ix_channel_sync_logs_prod_id",
	} {
		var foundName string
		if err := store.Reader().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idxName).Scan(&foundName); err != nil {
			t.Fatalf("missing index %q: %v", idxName, err)
		}
	}

	// Verify backfill of p1 and p2, and exclusion of p3.
	b1List, err := store.ListProductSupplierBindings(ctx, p1ID)
	if err != nil || len(b1List) != 1 {
		t.Fatalf("p1 bindings: len=%d err=%v", len(b1List), err)
	}
	b1 := b1List[0]
	if b1.SupplierID != supID || b1.UpstreamSKU != "UP-1" || b1.Priority != 1 || !b1.Enabled || !b1.Verified {
		t.Fatalf("unexpected b1 core fields: %+v", b1)
	}
	if b1.WarrantyTier != "full_period" || b1.DeliveryMethod != "auto" || b1.SupplierParamsJSON != `{"plan":"pro"}` {
		t.Fatalf("unexpected b1 spec/params: %+v", b1)
	}
	if b1.LastCostCNY == nil || *b1.LastCostCNY != 18.5 || b1.LastStock == nil || *b1.LastStock != 12 || b1.LastCheckedAt == nil {
		t.Fatalf("unexpected b1 probe telemetry: %+v", b1)
	}

	b2List, err := store.ListProductSupplierBindings(ctx, p2ID)
	if err != nil || len(b2List) != 1 {
		t.Fatalf("p2 bindings: len=%d err=%v", len(b2List), err)
	}
	if b2List[0].WarrantyTier != "first_login" || b2List[0].DeliveryMethod != "auto" {
		t.Fatalf("unexpected b2 defaults: %+v", b2List[0])
	}

	b3List, err := store.ListProductSupplierBindings(ctx, p3ID)
	if err != nil || len(b3List) != 0 {
		t.Fatalf("expected 0 bindings for blank upstream_sku, got len=%d err=%v", len(b3List), err)
	}

	// Mutate b1 priority and verified, then clear cache and re-run EnsureP2Migrations concurrently.
	newPri := 5
	newVer := false
	if _, err := store.UpdateProductSupplierBinding(ctx, b1.ID, ProductSupplierBindingPatch{
		Priority: &newPri,
		Verified: &newVer,
	}); err != nil {
		t.Fatalf("UpdateProductSupplierBinding: %v", err)
	}

	p2MigratedDBs.Delete(store.DB)
	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := EnsureP2Migrations(ctx, store.DB); e != nil {
				errCh <- e
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent EnsureP2Migrations error: %v", e)
	}

	// Existing binding edits must be preserved (INSERT OR IGNORE idempotency).
	b1After, err := store.GetProductSupplierBinding(ctx, b1.ID)
	if err != nil {
		t.Fatalf("GetProductSupplierBinding: %v", err)
	}
	if b1After.Priority != 5 || b1After.Verified {
		t.Fatalf("re-migration overwrote existing binding edits: %+v", b1After)
	}
}

func TestCanonicalNormalizationAndSpecResolution(t *testing.T) {
	// NormalizeWarrantyTier
	for _, tier := range []string{"first_login", "FULL_PERIOD", " redeem_code ", "Custom", "none"} {
		norm, ok := NormalizeWarrantyTier(tier)
		if !ok || norm == "" {
			t.Fatalf("NormalizeWarrantyTier(%q) failed: (%q, %v)", tier, norm, ok)
		}
	}
	for _, bad := range []string{"", "   ", "lifetime", "auto", "unknown"} {
		if norm, ok := NormalizeWarrantyTier(bad); ok || norm != "" {
			t.Fatalf("NormalizeWarrantyTier(%q) expected false, got (%q, %v)", bad, norm, ok)
		}
	}

	// NormalizeDeliveryMethod
	if got := NormalizeDeliveryMethod("  INSTANT "); got != "auto" {
		t.Fatalf("expected instant->auto, got %q", got)
	}
	if got := NormalizeDeliveryMethod("Auto"); got != "auto" {
		t.Fatalf("expected Auto->auto, got %q", got)
	}
	distinctMethods := []string{"card", "key", "code", "account", "email", "email_activation", "manual"}
	seen := make(map[string]bool)
	for _, m := range distinctMethods {
		got := NormalizeDeliveryMethod(" " + m + " ")
		if got != m || seen[got] {
			t.Fatalf("NormalizeDeliveryMethod(%q) = %q (seen=%v)", m, got, seen[got])
		}
		seen[got] = true
	}

	// ResolveProductCanonicalSpec
	prod := &Product{WarrantyType: "redeem_code", DeliveryMethod: ""}
	bindings := []ProductSupplierBinding{
		{ID: 1, Priority: 10, Enabled: true, Verified: false, DeliveryMethod: "email"},
		{ID: 2, Priority: 5, Enabled: true, Verified: true, DeliveryMethod: "card"},
		{ID: 3, Priority: 2, Enabled: false, Verified: true, DeliveryMethod: "manual"},
	}
	wt, dm := ResolveProductCanonicalSpec(prod, bindings)
	if wt != "redeem_code" || dm != "card" {
		t.Fatalf("expected (redeem_code, card), got (%q, %q)", wt, dm)
	}

	// Product explicit delivery_method overrides bindings, instant normalizes to auto.
	prod.DeliveryMethod = "instant"
	prod.WarrantyType = ""
	wt, dm = ResolveProductCanonicalSpec(prod, bindings)
	if wt != "first_login" || dm != "auto" {
		t.Fatalf("expected (first_login, auto), got (%q, %q)", wt, dm)
	}

	// Nil product and empty bindings fallback cleanly.
	wt, dm = ResolveProductCanonicalSpec(nil, nil)
	if wt != "first_login" || dm != "auto" {
		t.Fatalf("expected fallback (first_login, auto), got (%q, %q)", wt, dm)
	}
}

func TestProductSupplierBindings_CRUDAndDualSync(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "bindings_crud.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	sup1 := seedTestSupplier(t, ctx, store, "Sup-One")
	sup2 := seedTestSupplier(t, ctx, store, "Sup-Two")
	sup3 := seedTestSupplier(t, ctx, store, "Sup-Three")
	nowStr := FormatUTCTime(NowUTC())

	pRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, delivery_method,
			warranty_type, supplier_id, upstream_sku, created_at, updated_at
		) VALUES ('SKU-SYNC', 'Sync Prod', 99, 'supplier', 'card', 'redeem_code', ?, 'SKU-A1', ?, ?)
	`, sup1, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := pRes.LastInsertId()

	// EnsurePrimaryBindingFromProduct creates primary (priority=1, enabled=1, verified=1).
	if err := store.EnsurePrimaryBindingFromProduct(ctx, prodID); err != nil {
		t.Fatalf("EnsurePrimaryBindingFromProduct: %v", err)
	}
	list, err := store.ListProductSupplierBindings(ctx, prodID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListProductSupplierBindings: len=%d err=%v", len(list), err)
	}
	b1 := list[0]
	if b1.SupplierID != sup1 || b1.UpstreamSKU != "SKU-A1" || b1.Priority != 1 || !b1.Enabled || !b1.Verified {
		t.Fatalf("unexpected primary binding: %+v", b1)
	}
	if b1.WarrantyTier != "redeem_code" || b1.DeliveryMethod != "card" {
		t.Fatalf("unexpected primary spec: %+v", b1)
	}

	// Create secondary binding (verified defaults to false, warranty_tier/delivery_method inherit from product).
	b2, err := store.CreateProductSupplierBinding(ctx, ProductSupplierBinding{
		ProductID:  prodID,
		SupplierID: sup2,
		UpstreamSKU: "SKU-B2",
		Priority:   2,
		Enabled:    true,
	})
	if err != nil {
		t.Fatalf("CreateProductSupplierBinding b2: %v", err)
	}
	if b2.Verified || b2.WarrantyTier != "redeem_code" || b2.DeliveryMethod != "card" || b2.SupplierParamsJSON != "{}" {
		t.Fatalf("unexpected created b2: %+v", b2)
	}

	// Invalid warranty_tier must fail on create and update.
	if _, err := store.CreateProductSupplierBinding(ctx, ProductSupplierBinding{
		ProductID:    prodID,
		SupplierID:   sup3,
		UpstreamSKU:  "SKU-BAD",
		WarrantyTier: "forever",
	}); !errors.Is(err, ErrInvalidWarrantyTier) {
		t.Fatalf("expected ErrInvalidWarrantyTier on create, got %v", err)
	}
	badWT := "invalid_tier"
	if _, err := store.UpdateProductSupplierBinding(ctx, b2.ID, ProductSupplierBindingPatch{
		WarrantyTier: &badWT,
	}); !errors.Is(err, ErrInvalidWarrantyTier) {
		t.Fatalf("expected ErrInvalidWarrantyTier on update, got %v", err)
	}

	// UpdateProbe sets telemetry & verified=true.
	cost := 22.5
	stock := 7
	verTrue := true
	probeAt := time.Date(2026, 12, 23, 12, 30, 0, 0, time.UTC)
	if err := store.UpdateProductSupplierBindingProbe(ctx, b2.ID, &cost, &stock, probeAt, "", &verTrue); err != nil {
		t.Fatalf("UpdateProductSupplierBindingProbe: %v", err)
	}
	b2Got, err := store.GetProductSupplierBinding(ctx, b2.ID)
	if err != nil {
		t.Fatalf("GetProductSupplierBinding: %v", err)
	}
	if !b2Got.Verified || b2Got.LastCostCNY == nil || *b2Got.LastCostCNY != 22.5 || b2Got.LastStock == nil || *b2Got.LastStock != 7 {
		t.Fatalf("unexpected b2 after probe: %+v", b2Got)
	}

	// Batch list.
	batch, err := store.ListProductSupplierBindingsBatch(ctx, []int64{prodID, prodID, 999999})
	if err != nil || len(batch[prodID]) != 2 {
		t.Fatalf("ListProductSupplierBindingsBatch: len=%d err=%v", len(batch[prodID]), err)
	}

	// Replace legacy products.(supplier_id, upstream_sku) -> sup3 / SKU-C3:
	// old primary b1 (priority=1) must be demoted & disabled, while secondary b2 (priority=2) remains enabled!
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE products SET supplier_id = ?, upstream_sku = 'SKU-C3' WHERE id = ?
	`, sup3, prodID); err != nil {
		t.Fatalf("update product supplier: %v", err)
	}
	if err := store.EnsurePrimaryBindingFromProduct(ctx, prodID); err != nil {
		t.Fatalf("EnsurePrimaryBindingFromProduct replace: %v", err)
	}
	b1AfterReplace, _ := store.GetProductSupplierBinding(ctx, b1.ID)
	if b1AfterReplace.Enabled || b1AfterReplace.Priority != 100 {
		t.Fatalf("expected old primary b1 disabled & demoted to priority 100, got %+v", b1AfterReplace)
	}
	b2AfterReplace, _ := store.GetProductSupplierBinding(ctx, b2.ID)
	if !b2AfterReplace.Enabled || b2AfterReplace.Priority != 2 {
		t.Fatalf("expected secondary b2 to stay enabled at priority 2, got %+v", b2AfterReplace)
	}
	listAfterReplace, _ := store.ListProductSupplierBindings(ctx, prodID)
	if len(listAfterReplace) != 3 || listAfterReplace[0].SupplierID != sup3 || listAfterReplace[0].UpstreamSKU != "SKU-C3" || listAfterReplace[0].Priority != 1 {
		t.Fatalf("expected new primary sup3/SKU-C3 at index 0, got %+v", listAfterReplace)
	}
	b3ID := listAfterReplace[0].ID

	// Clear legacy supplier_id on products -> EnsurePrimaryBindingFromProduct disables primary b3.
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE products SET supplier_id = NULL, upstream_sku = '' WHERE id = ?
	`, prodID); err != nil {
		t.Fatalf("clear product supplier: %v", err)
	}
	if err := store.EnsurePrimaryBindingFromProduct(ctx, prodID); err != nil {
		t.Fatalf("EnsurePrimaryBindingFromProduct clear: %v", err)
	}
	b3AfterClear, _ := store.GetProductSupplierBinding(ctx, b3ID)
	if b3AfterClear.Enabled {
		t.Fatalf("expected primary b3 to be disabled after clearing product supplier, got %+v", b3AfterClear)
	}

	// SyncPrimaryBindingToProduct should now promote remaining enabled+verified b2 (sup2/SKU-B2) back to products.
	if err := store.SyncPrimaryBindingToProduct(ctx, prodID); err != nil {
		t.Fatalf("SyncPrimaryBindingToProduct: %v", err)
	}
	var syncedSupID sql.NullInt64
	var syncedSKU string
	var syncedCost sql.NullFloat64
	var syncedStock sql.NullInt64
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT supplier_id, upstream_sku, upstream_cost_cny, upstream_stock FROM products WHERE id = ?
	`, prodID).Scan(&syncedSupID, &syncedSKU, &syncedCost, &syncedStock); err != nil {
		t.Fatalf("query synced product: %v", err)
	}
	if !syncedSupID.Valid || syncedSupID.Int64 != sup2 || syncedSKU != "SKU-B2" || !syncedCost.Valid || syncedCost.Float64 != 22.5 || !syncedStock.Valid || syncedStock.Int64 != 7 {
		t.Fatalf("unexpected synced product: sup=%v sku=%q cost=%v stock=%v", syncedSupID, syncedSKU, syncedCost, syncedStock)
	}

	// Delete remaining enabled binding b2 -> SyncPrimaryBindingToProduct clears products.(supplier_id, upstream_sku).
	if err := store.DeleteProductSupplierBinding(ctx, b2.ID); err != nil {
		t.Fatalf("DeleteProductSupplierBinding: %v", err)
	}
	if err := store.DeleteProductSupplierBinding(ctx, b2.ID); !errors.Is(err, ErrBindingNotFound) || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrBindingNotFound & sql.ErrNoRows on missing delete, got %v", err)
	}
	if err := store.SyncPrimaryBindingToProduct(ctx, prodID); err != nil {
		t.Fatalf("SyncPrimaryBindingToProduct after delete: %v", err)
	}
	var clearedSupID sql.NullInt64
	var clearedSKU string
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT supplier_id, upstream_sku FROM products WHERE id = ?
	`, prodID).Scan(&clearedSupID, &clearedSKU); err != nil {
		t.Fatalf("query cleared product: %v", err)
	}
	if clearedSupID.Valid || clearedSKU != "" {
		t.Fatalf("expected cleared product supplier_id/upstream_sku, got sup=%v sku=%q", clearedSupID, clearedSKU)
	}
}

func TestImageOCRSecretsRegisteredAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "p2_ocr_secrets.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	for _, k := range []string{"image_ocr_api_key", "image_ocr_proxy_url"} {
		if !IsSensitiveSettingKey(k) {
			t.Fatalf("expected %q to be registered in sensitiveSettingKeys", k)
		}
	}

	if _, err := store.ConfigureSecrets(ctx, testSecretKey, true); err != nil {
		t.Fatalf("ConfigureSecrets(true): %v", err)
	}
	if err := store.SetSetting(ctx, "image_ocr_api_key", "sk-ocr-secret-123"); err != nil {
		t.Fatalf("SetSetting key: %v", err)
	}
	if err := store.SetSetting(ctx, "image_ocr_proxy_url", "http://user:pass@127.0.0.1:8888"); err != nil {
		t.Fatalf("SetSetting proxy: %v", err)
	}

	for k, want := range map[string]string{
		"image_ocr_api_key":   "sk-ocr-secret-123",
		"image_ocr_proxy_url": "http://user:pass@127.0.0.1:8888",
	} {
		var disk string
		if err := store.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, k).Scan(&disk); err != nil {
			t.Fatalf("scan %q: %v", k, err)
		}
		if !secretbox.IsEncrypted(disk) {
			t.Fatalf("expected %q encrypted on disk, got %q", k, disk)
		}
		store.InvalidateSettingsCache()
		got, found, err := store.GetSetting(ctx, k, "")
		if err != nil || !found || got != want {
			t.Fatalf("GetSetting(%q) = (%q, %v, %v), want (%q, true, nil)", k, got, found, err, want)
		}
	}

	decStats, err := store.DecryptExistingSecrets(ctx)
	if err != nil {
		t.Fatalf("DecryptExistingSecrets: %v", err)
	}
	if decStats.SettingsTransformed != 2 {
		t.Fatalf("expected 2 decrypted settings, got %+v", decStats)
	}
}
