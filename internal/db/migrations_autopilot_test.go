package db

import (
	"context"
	"testing"
)

func TestEnsureAutopilotMigrations_IdempotentAndSeedsBuckets(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// Run explicitly twice to verify idempotency.
	if err := EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureAutopilotMigrations #1: %v", err)
	}
	if err := EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureAutopilotMigrations #2: %v", err)
	}

	// Verify tables exist.
	tables := []string{
		"item_daily_metrics",
		"growth_experiments",
		"optimization_playbooks",
		"channel_spend_logs",
		"budget_buckets",
	}
	for _, tbl := range tables {
		var name string
		if err := store.DB.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name); err != nil {
			t.Fatalf("missing table %s: %v", tbl, err)
		}
	}

	// Verify 3 seeded budget buckets.
	var bucketCount int
	if err := store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM budget_buckets`).Scan(&bucketCount); err != nil {
		t.Fatalf("count budget_buckets: %v", err)
	}
	if bucketCount != 3 {
		t.Fatalf("expected 3 seeded budget buckets, got %d", bucketCount)
	}

	var adsCap, adsSingle float64
	if err := store.DB.QueryRowContext(ctx, `SELECT monthly_cap_usd, single_cap_usd FROM budget_buckets WHERE code = 'bucket_ads'`).Scan(&adsCap, &adsSingle); err != nil {
		t.Fatalf("query bucket_ads: %v", err)
	}
	if adsCap != 30.0 || adsSingle != 10.0 {
		t.Fatalf("unexpected bucket_ads caps: monthly=%v single=%v", adsCap, adsSingle)
	}

	// Verify default channel is xianyu on growth_experiments & optimization_playbooks.
	nowStr := FormatUTCTime(NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (experiment_type, hypothesis, created_at, updated_at)
		VALUES ('title_ab', 'test xianyu default', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert growth_experiment: %v", err)
	}
	id, _ := res.LastInsertId()
	var ch, status string
	if err := store.DB.QueryRowContext(ctx, `SELECT channel, status FROM growth_experiments WHERE id = ?`, id).Scan(&ch, &status); err != nil {
		t.Fatalf("scan growth_experiment: %v", err)
	}
	if ch != "xianyu" || status != "proposed" {
		t.Fatalf("expected default channel=xianyu status=proposed, got %s/%s", ch, status)
	}

	// Verify added columns on existing tables.
	checkCol := func(tbl, col string) {
		t.Helper()
		cols, cErr := tableColumns(ctx, store.DB, tbl)
		if cErr != nil {
			t.Fatalf("inspect %s: %v", tbl, cErr)
		}
		if _, ok := cols[col]; !ok {
			t.Fatalf("missing column %s.%s", tbl, col)
		}
	}
	checkCol("platform_items", "last_core_edit_at")
	checkCol("platform_items", "relist_round")
	checkCol("orders", "attribution_source")
	checkCol("orders", "experiment_id")
	checkCol("products", "oos_streak")
	checkCol("products", "cost_drop_guard_pct")
	checkCol("products", "refund_breaker_rate")
	checkCol("products", "faq_guide")

	// Verify IsGrowthAutopilotEnabled defaults to false and toggles cleanly.
	enabled, err := store.IsGrowthAutopilotEnabled(ctx, false)
	if err != nil || enabled {
		t.Fatalf("expected default growth_autopilot_enabled=false, got enabled=%v err=%v", enabled, err)
	}
	if err := store.SetSetting(ctx, "growth_autopilot_enabled", "true"); err != nil {
		t.Fatalf("set growth_autopilot_enabled: %v", err)
	}
	enabled, err = store.IsGrowthAutopilotEnabled(ctx, false)
	if err != nil || !enabled {
		t.Fatalf("expected growth_autopilot_enabled=true, got enabled=%v err=%v", enabled, err)
	}
}
