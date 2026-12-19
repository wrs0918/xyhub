package xianyu

import (
	"context"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestDailyMetricsDeltaAndExposureDropDetection(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-m', 'MShop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	// Online item 1: normal exposure metric drops from avg 100/day -> 20/day (80% drop!)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at) VALUES (?, 'it-drop', 'DropItem', 19.9, 'online', ?, ?)`, accID, nowStr, nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-drop", "2026-12-16", 100, 10, 1, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-drop", "2026-12-17", 200, 20, 2, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-drop", "2026-12-18", 300, 30, 3, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-drop", "2026-12-19", 320, 32, 3, 19.9, "online", nowStr)

	// Online item 2: degraded (exposure_count=0, view_count>0) -> falls back to delta_view (50/day -> 10/day = 80% drop!)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at) VALUES (?, 'it-deg', 'DegradedItem', 19.9, 'online', ?, ?)`, accID, nowStr, nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-deg", "2026-12-16", 0, 50, 1, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-deg", "2026-12-17", 0, 100, 2, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-deg", "2026-12-18", 0, 150, 3, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-deg", "2026-12-19", 0, 160, 3, 19.9, "online", nowStr)

	// Online item 3: small-sample noise (avg 10/day < 20) -> MUST NOT alert
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at) VALUES (?, 'it-small', 'SmallItem', 19.9, 'online', ?, ?)`, accID, nowStr, nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-small", "2026-12-16", 10, 1, 0, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-small", "2026-12-17", 20, 2, 0, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-small", "2026-12-18", 30, 3, 0, 19.9, "online", nowStr)
	upsertItemDailyMetric(ctx, store.DB, accID, "it-small", "2026-12-19", 30, 3, 0, 19.9, "online", nowStr)

	// Verify first-day delta=0 and second-day delta=100 for it-drop
	var d1, d2 int
	_ = store.DB.QueryRowContext(ctx, `SELECT delta_exposure FROM item_daily_metrics WHERE account_id=? AND item_id='it-drop' AND metric_date='2026-12-16'`, accID).Scan(&d1)
	_ = store.DB.QueryRowContext(ctx, `SELECT delta_exposure FROM item_daily_metrics WHERE account_id=? AND item_id='it-drop' AND metric_date='2026-12-17'`, accID).Scan(&d2)
	if d1 != 0 || d2 != 100 {
		t.Fatalf("unexpected deltas: day1=%d day2=%d (want 0, 100)", d1, d2)
	}

	alerts := DetectExposureDrops(ctx, store, accID, "2026-12-19")
	if len(alerts) != 2 {
		t.Fatalf("expected 2 exposure drop alerts (normal + degraded), got %d: %+v", len(alerts), alerts)
	}
	foundDrop, foundDeg := false, false
	for _, a := range alerts {
		if a.ItemID == "it-drop" && !a.Degraded && a.TodayVal == 20 && a.DropPct >= 79 {
			foundDrop = true
		}
		if a.ItemID == "it-deg" && a.Degraded && a.TodayVal == 10 && a.DropPct >= 79 {
			foundDeg = true
		}
	}
	if !foundDrop || !foundDeg {
		t.Fatalf("unexpected alert details: %+v", alerts)
	}
}
