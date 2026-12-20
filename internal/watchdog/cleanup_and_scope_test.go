package watchdog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func TestCleanOrphanSupplierRules_DebounceArchiveDeleteAndIsolation(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowUTC := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	nowStr := db.FormatUTCTime(nowUTC)
	oldGone := db.FormatUTCTime(nowUTC.Add(-25 * time.Hour))
	recentGone := db.FormatUTCTime(nowUTC.Add(-2 * time.Hour))

	supRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('CleanSup', 'generic_http', 'https://example.com', 'k', '{}', 1, ?, ?)
	`, nowStr, nowStr)
	supID, _ := supRes.LastInsertId()
	accRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-cl', 'CleanShop', 'unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := accRes.LastInsertId()

	insertProd := func(sku, mode string, streak int, goneSince any) int64 {
		t.Helper()
		res, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO products (
				sku_code, name, delivery_mode, supplier_id, upstream_sku, active,
				upstream_gone_streak, upstream_gone_since, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?)
		`, sku, "Name "+sku, mode, supID, "up-"+sku, streak, goneSince, nowStr, nowStr)
		if iErr != nil {
			t.Fatalf("insert product %s: %v", sku, iErr)
		}
		id, _ := res.LastInsertId()
		return id
	}

	// 1. Pure stock rule (even with streak/age) -> NEVER touched
	stockProd := insertProd("PURE-STOCK", "stock", 10, oldGone)
	// 2. Supplier rule with streak < 3 -> NOT cleaned
	lowStreakProd := insertProd("LOW-STREAK", "supplier", 2, oldGone)
	// 3. Supplier rule gone < 24h -> NOT cleaned
	youngGoneProd := insertProd("YOUNG-GONE", "supplier", 5, recentGone)
	// 4. Supplier rule bound to offline platform_item -> NOT cleaned
	boundProd := insertProd("BOUND-OFF", "supplier", 5, oldGone)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, ?, 'it-bound-off', 'Offline Bound', 19.9, 'offline', ?, ?)
	`, accID, boundProd, nowStr, nowStr)
	// 5. Supplier rule with local available card -> NOT cleaned
	localCardProd := insertProd("HAS-CARD", "supplier", 5, oldGone)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO inventory_items (product_id, content, content_hash, created_at)
		VALUES (?, 'CARD-1', 'hash-1', ?)
	`, localCardProd, nowStr)
	// 6. Supplier rule with in-flight order -> SKIPPED
	inFlightProd := insertProd("INFLIGHT", "supplier", 5, oldGone)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, product_id, order_no, amount, status, created_at, updated_at)
		VALUES (?, ?, 'ord-inf', 19.9, 'paid', ?, ?)
	`, accID, inFlightProd, nowStr, nowStr)
	// 7. Supplier rule with completed historical order -> ARCHIVED (active=0, archived_at set)
	archiveProd := insertProd("TO-ARCHIVE", "supplier", 4, oldGone)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, product_id, order_no, amount, status, created_at, updated_at)
		VALUES (?, ?, 'ord-done', 19.9, 'completed', ?, ?)
	`, accID, archiveProd, nowStr, nowStr)
	// 8. Supplier rule with zero references + opportunity_pool + unreferenced preset -> HARD DELETED
	deleteProd := insertProd("TO-DELETE", "supplier", 3, oldGone)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (supplier_id, upstream_sku, product_id, title, created_at, updated_at)
		VALUES (?, 'up-TO-DELETE', ?, 'Opp Ref', ?, ?)
	`, supID, deleteProd, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, product_id, title, description, price, status, is_preset, created_at, updated_at)
		VALUES (?, ?, 'Orphan Preset', 'Desc', 19.9, 'preset', 1, ?, ?)
	`, accID, deleteProd, nowStr, nowStr)

	var internalAlerts []string
	// Disabled switch -> no-op
	_ = store.SetSetting(ctx, "rules_autoclean_enabled", "false")
	repOff, err := CleanOrphanSupplierRules(ctx, store, OrphanCleanupOptions{
		NowFn: func() time.Time { return nowUTC },
		NotifyInternalFn: func(_ context.Context, _, title, _ string) error {
			internalAlerts = append(internalAlerts, title)
			return nil
		},
	})
	if err != nil || repOff.Archived != 0 || repOff.Deleted != 0 {
		t.Fatalf("expected no-op when disabled, got %+v err=%v", repOff, err)
	}

	// Enable switch -> execute cleanup
	_ = store.SetSetting(ctx, "rules_autoclean_enabled", "true")
	rep, err := CleanOrphanSupplierRules(ctx, store, OrphanCleanupOptions{
		NowFn: func() time.Time { return nowUTC },
		NotifyInternalFn: func(_ context.Context, _, title, _ string) error {
			internalAlerts = append(internalAlerts, title)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("CleanOrphanSupplierRules: %v", err)
	}
	if rep.Archived != 1 || rep.Deleted != 1 || rep.SkippedInFlight != 1 {
		t.Fatalf("expected archived=1 deleted=1 skipped=1, got %+v", rep)
	}
	if len(internalAlerts) != 2 {
		t.Fatalf("expected 2 internal-only alerts, got %v", internalAlerts)
	}

	// Untouched rules still exist & active
	for _, keepID := range []int64{stockProd, lowStreakProd, youngGoneProd, boundProd, localCardProd, inFlightProd} {
		var active int
		var archived *string
		if err := store.DB.QueryRowContext(ctx, `SELECT active, archived_at FROM products WHERE id = ?`, keepID).Scan(&active, &archived); err != nil {
			t.Fatalf("expected product %d preserved: %v", keepID, err)
		}
		if active != 1 || archived != nil {
			t.Fatalf("expected product %d active=1 archived=nil, got active=%d archived=%v", keepID, active, archived)
		}
	}

	// Archived rule preserved with active=0 and archived_at set
	var archActive int
	var archAt *string
	_ = store.DB.QueryRowContext(ctx, `SELECT active, archived_at FROM products WHERE id = ?`, archiveProd).Scan(&archActive, &archAt)
	if archActive != 0 || archAt == nil {
		t.Fatalf("expected archiveProd active=0 archived_at set, got active=%d archAt=%v", archActive, archAt)
	}

	// Hard-deleted rule, orphan preset deleted, opportunity_pool.product_id cleared
	var delCnt, presetCnt, oppLinked int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM products WHERE id = ?`, deleteProd).Scan(&delCnt)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM listings WHERE product_id = ?`, deleteProd).Scan(&presetCnt)
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM opportunity_pool WHERE product_id = ?`, deleteProd).Scan(&oppLinked)
	if delCnt != 0 || presetCnt != 0 || oppLinked != 0 {
		t.Fatalf("expected zero dangling refs after hard delete, got prod=%d preset=%d opp=%d", delCnt, presetCnt, oppLinked)
	}
}

func TestWatchdog_ScopedAlertsAndGoneTracking(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "watchdog_oos_confirm_count", "1")
	nowStr := db.FormatUTCTime(db.NowUTC())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/products/err-sku":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream 502"}`))
		case "/products/gone-404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case "/products/oos-online", "/products/oos-offline":
			sku := r.URL.Path[len("/products/"):]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": sku, "price": 10.0, "stock": 0, "inStock": false})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ok", "price": 10.0, "stock": 5, "inStock": true})
		}
	}))
	defer srv.Close()

	supCfg := `{"currency":"CNY","product":{"path":"/products/{upstream_sku}"}}`
	supRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at)
		VALUES ('ScopeSup', 'generic_http', ?, 'k', ?, 1, ?, ?)
	`, srv.URL, supCfg, nowStr, nowStr)
	supID, _ := supRes.LastInsertId()
	accRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-sc', 'ScopeShop', 'unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := accRes.LastInsertId()

	// 1. Online-bound OOS -> external NotifyFn
	resOn, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('S-ON', 'Online OOS', 39.9, 'supplier', ?, 'oos-online', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodOn, _ := resOn.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, ?, 'it-on', 'On Item', 39.9, 'online', ?, ?)
	`, accID, prodOn, nowStr, nowStr)

	// 2. Unbound OOS (with pre-existing streak=2 from old logic) -> internal-only AND resets upstream_gone_streak=0!
	resOff, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active,
			upstream_gone_streak, upstream_gone_since, created_at, updated_at
		) VALUES ('S-OFF', 'Unbound OOS', 39.9, 'supplier', ?, 'oos-offline', 1, 2, ?, ?, ?)
	`, supID, nowStr, nowStr, nowStr)
	prodOff, _ := resOff.LastInsertId()

	// 3. Network error (lookup_failed) on unbound -> internal-only AND must NOT increment upstream_gone_streak!
	resErr, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('S-ERR', 'Err SKU', 39.9, 'supplier', ?, 'err-sku', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodErr, _ := resErr.LastInsertId()

	// 4. HTTP 404 (not_found / delisted) on unbound -> internal-only AND increments upstream_gone_streak=1!
	res404, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('S-404', 'Gone 404 SKU', 39.9, 'supplier', ?, 'gone-404', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prod404, _ := res404.LastInsertId()

	var mu sync.Mutex
	var extAlerts, intAlerts []string
	wd := &Watchdog{
		Store:        store,
		SupplierOpts: []suppliers.BuildOption{suppliers.WithHTTPClient(srv.Client()), suppliers.WithAllowPrivate(true)},
		NotifyFn: func(_ context.Context, _, _, md string) error {
			mu.Lock()
			extAlerts = append(extAlerts, md)
			mu.Unlock()
			return nil
		},
		NotifyInternalFn: func(_ context.Context, _, _, md string) error {
			mu.Lock()
			intAlerts = append(intAlerts, md)
			mu.Unlock()
			return nil
		},
	}

	if _, err := wd.RunOnce(ctx); err != nil {
		t.Fatalf("watchdog RunOnce: %v", err)
	}
	if len(extAlerts) != 1 {
		t.Fatalf("expected exactly 1 external alert (online SKU only), got %d: %v", len(extAlerts), extAlerts)
	}
	if len(intAlerts) != 3 {
		t.Fatalf("expected 3 internal-only alerts (unbound OOS + lookup_failed + 404), got %d: %v", len(intAlerts), intAlerts)
	}

	var streakOff, streakErr, streak404 int
	var sinceOff *string
	_ = store.DB.QueryRowContext(ctx, `SELECT upstream_gone_streak, upstream_gone_since FROM products WHERE id = ?`, prodOff).Scan(&streakOff, &sinceOff)
	_ = store.DB.QueryRowContext(ctx, `SELECT upstream_gone_streak FROM products WHERE id = ?`, prodErr).Scan(&streakErr)
	_ = store.DB.QueryRowContext(ctx, `SELECT upstream_gone_streak FROM products WHERE id = ?`, prod404).Scan(&streak404)
	if streakOff != 0 || sinceOff != nil {
		t.Fatalf("expected OOS to NOT increment and reset existing streak/since to 0/NULL, got streak=%d since=%v", streakOff, sinceOff)
	}
	if streakErr != 0 {
		t.Fatalf("expected lookup_failed NOT to increment upstream_gone_streak, got %d", streakErr)
	}
	if streak404 != 1 {
		t.Fatalf("expected 404 not_found to increment upstream_gone_streak=1, got %d", streak404)
	}
}
