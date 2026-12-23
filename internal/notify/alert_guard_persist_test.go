package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestAlertGuardPersistenceAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "alert_guard_persist.db")
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	// 1. Boot #1: 1st send succeeds (count=1), 2nd within 20m is suppressed.
	store1, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #1: %v", err)
	}
	svc1 := NewService(store1)
	guard1 := svc1.AlertGuard()
	if guard1 == nil {
		store1.Close()
		t.Fatal("expected non-nil Service.AlertGuard()")
	}
	guard1.nowFn = func() time.Time { return now }

	if !guard1.ShouldSend("supplier_balance:7") {
		store1.Close()
		t.Fatal("expected 1st ShouldSend to return true")
	}
	if guard1.ShouldSend("supplier_balance:7") {
		store1.Close()
		t.Fatal("expected immediate duplicate ShouldSend to return false")
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}

	// 2. Boot #2 (+10m): cooldown from count=1 is 20m, so ShouldSend stays false across restart.
	now = now.Add(10 * time.Minute)
	store2, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #2: %v", err)
	}
	svc2 := NewService(store2)
	guard2 := svc2.AlertGuard()
	guard2.nowFn = func() time.Time { return now }

	if guard2.ShouldSend("supplier_balance:7") {
		store2.Close()
		t.Fatal("expected alert to remain suppressed 10m after boot #1 (20m cooldown)")
	}

	// Advance +10m (total 20m): allowed -> count=2 (next cooldown 60m).
	now = now.Add(10 * time.Minute)
	if !guard2.ShouldSend("supplier_balance:7") {
		store2.Close()
		t.Fatal("expected 2nd alert at 20m to be allowed")
	}
	if err := store2.Close(); err != nil {
		t.Fatalf("store2.Close: %v", err)
	}

	// 3. Boot #3 (+40m): within 60m cooldown -> suppressed, then Reset clears DB and allows immediate send.
	now = now.Add(40 * time.Minute)
	store3, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #3: %v", err)
	}
	guard3 := NewAlertGuardWithStore(store3)
	guard3.nowFn = func() time.Time { return now }

	if guard3.ShouldSend("supplier_balance:7") {
		store3.Close()
		t.Fatal("expected 3rd alert at 40m to be suppressed by persisted 60m cooldown")
	}

	guard3.Reset("supplier_balance:7")
	var rowCnt int
	_ = store3.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_guard_states WHERE guard_key = 'supplier_balance:7'`).Scan(&rowCnt)
	if rowCnt != 0 {
		store3.Close()
		t.Fatalf("expected Reset to delete DB row, got count=%d", rowCnt)
	}
	_ = store3.Close()

	// 4. Boot #4: after Reset, alert fires immediately.
	store4, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #4: %v", err)
	}
	defer store4.Close()
	guard4 := NewAlertGuardWithStore(store4)
	guard4.nowFn = func() time.Time { return now }
	if !guard4.ShouldSend("supplier_balance:7") {
		t.Fatal("expected alert to fire immediately after Reset + restart")
	}
}

func TestAlertGuard_NilStoreFallback(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	g := NewAlertGuardWithStore(nil)
	g.nowFn = func() time.Time { return now }

	if !g.ShouldSend("k1") {
		t.Fatal("expected 1st in-memory ShouldSend to return true")
	}
	if g.ShouldSend("k1") {
		t.Fatal("expected duplicate in-memory ShouldSend to return false")
	}
	g.Reset("k1")
	if !g.ShouldSend("k1") {
		t.Fatal("expected ShouldSend after Reset to return true")
	}
}

func TestSupplierLowBalanceEventAliases(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srv.Close()

	if err := store.SetSetting(ctx, "notify_webhook_url", srv.URL); err != nil {
		t.Fatalf("SetSetting webhook: %v", err)
	}
	svc := NewService(store)
	svc.HTTPClient = srv.Client()
	svc.AllowPrivate = true

	// Each of these notify_events entries must route "supplier_low_balance".
	for i, events := range []string{`["supplier_low_balance"]`, `["low_stock"]`, `["watchdog_alert"]`} {
		if err := store.SetSetting(ctx, "notify_events", events); err != nil {
			t.Fatalf("SetSetting notify_events %s: %v", events, err)
		}
		ok, msg := svc.Send(ctx, "supplier_low_balance", "余额不足", "预计可用 < 3 天", false)
		if !ok {
			t.Fatalf("case %d (%s): expected Send to succeed, got ok=false msg=%q", i, events, msg)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 3 webhook dispatches, got %d", hits.Load())
	}

	// Unrelated notify_events must NOT dispatch "supplier_low_balance".
	if err := store.SetSetting(ctx, "notify_events", `["order_paid"]`); err != nil {
		t.Fatalf("SetSetting unrelated notify_events: %v", err)
	}
	ok, _ := svc.Send(ctx, "supplier_low_balance", "余额不足", "预计可用 < 3 天", false)
	if ok {
		t.Fatal("expected supplier_low_balance to be filtered out when notify_events=['order_paid']")
	}
	if hits.Load() != 3 {
		t.Fatalf("expected still 3 webhook dispatches, got %d", hits.Load())
	}
}
