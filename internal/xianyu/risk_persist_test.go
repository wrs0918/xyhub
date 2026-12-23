package xianyu

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestRiskGuardPersistenceAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "risk_persist.db")

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	// 1. Boot #1: open circuit for account 101 and verify persisted row.
	store1, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #1: %v", err)
	}
	guard1 := NewRiskGuardWithStore(time.Millisecond, store1, nil)
	guard1.nowFn = func() time.Time { return now }

	until := guard1.OpenCircuit(101)
	if !until.Equal(now.Add(DefaultCircuitCooldown)) {
		t.Fatalf("unexpected open_until: %v", until)
	}

	// Also seed an already-expired row for account 202 to verify BindStore prunes it.
	expiredAt := db.FormatUTCTime(now.Add(-5 * time.Minute))
	if _, err := store1.DB.ExecContext(ctx, `
		INSERT INTO risk_circuit_states (account_id, open_until, updated_at)
		VALUES (202, ?, ?)
	`, expiredAt, expiredAt); err != nil {
		store1.Close()
		t.Fatalf("seed expired circuit row: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}

	// 2. Boot #2 (5 minutes later): circuit for 101 should still be open (~10m remaining), 202 pruned.
	now = now.Add(5 * time.Minute)
	store2, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #2: %v", err)
	}
	guard2 := NewRiskGuard(time.Millisecond, nil)
	guard2.nowFn = func() time.Time { return now }
	guard2.BindStore(store2)

	open101, rem101 := guard2.IsCircuitOpen(101)
	if !open101 || rem101 != 10*time.Minute {
		store2.Close()
		t.Fatalf("expected account 101 circuit open with 10m remaining after restart, got open=%v rem=%v", open101, rem101)
	}
	if open202, _ := guard2.IsCircuitOpen(202); open202 {
		store2.Close()
		t.Fatalf("expected expired account 202 circuit to stay closed")
	}
	var cnt202 int
	_ = store2.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM risk_circuit_states WHERE account_id = 202`).Scan(&cnt202)
	if cnt202 != 0 {
		store2.Close()
		t.Fatalf("expected expired row 202 to be pruned from risk_circuit_states, got count=%d", cnt202)
	}

	// 3. Recovery via InspectPlatformResultForRisk clears both in-memory & DB state.
	acc101ID := insertTestAccount(t, store2, "acct-101", "unb=101; cookie2=ok")
	guard2.OpenCircuit(acc101ID)
	if status := guard2.InspectPlatformResultForRisk(ctx, store2, acc101ID, map[string]any{"success": true}); status != "valid" {
		store2.Close()
		t.Fatalf("expected valid recovery status, got %q", status)
	}
	if open, _ := guard2.IsCircuitOpen(acc101ID); open {
		store2.Close()
		t.Fatalf("expected circuit closed in memory after recovery")
	}
	var cntAcc int
	_ = store2.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM risk_circuit_states WHERE account_id = ?`, acc101ID).Scan(&cntAcc)
	if cntAcc != 0 {
		store2.Close()
		t.Fatalf("expected risk_circuit_states row deleted on recovery, got count=%d", cntAcc)
	}

	// 4. Reset clears all DB rows (including 101).
	guard2.Reset()
	var totalRows int
	_ = store2.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM risk_circuit_states`).Scan(&totalRows)
	if totalRows != 0 {
		store2.Close()
		t.Fatalf("expected Reset() to clear risk_circuit_states, got count=%d", totalRows)
	}
	_ = store2.Close()

	// 5. Boot #3: after Reset, 101 stays closed.
	store3, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open #3: %v", err)
	}
	defer store3.Close()
	guard3 := NewRiskGuardWithStore(time.Millisecond, store3, nil)
	if open, _ := guard3.IsCircuitOpen(101); open {
		t.Fatalf("expected account 101 circuit to stay closed after Reset + restart")
	}
}

func TestRiskGuard_NilStoreInMemoryFallback(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	guard := NewRiskGuardWithStore(time.Millisecond, nil, nil)
	guard.nowFn = func() time.Time { return now }

	guard.OpenCircuit(55)
	if open, rem := guard.IsCircuitOpen(55); !open || rem != DefaultCircuitCooldown {
		t.Fatalf("expected in-memory circuit open, got open=%v rem=%v", open, rem)
	}
	guard.Reset()
	if open, _ := guard.IsCircuitOpen(55); open {
		t.Fatalf("expected in-memory circuit closed after Reset")
	}
}
