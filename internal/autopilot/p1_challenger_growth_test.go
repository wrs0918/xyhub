package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestChallenger_GrowthOptimizer_ZeroDeltaDailyMetricsNotPollutedByLifetimeCounts(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")

	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	createdAt := now.Add(-30 * 24 * time.Hour)
	// Item had 700 exposure / 140 views / 2 wants weeks ago (want_rate = 1.43% >= 1.0%),
	// but 0 daily exposure and 0 daily views across all 7 days in item_daily_metrics.
	accID, _ := seedGrowthAccountAndItem(t, store, "unb=zero7d", "item-stale-7d", "老商品标题", "老商品描述", 140, 2, createdAt, nil)
	_, _ = store.DB.ExecContext(ctx, `UPDATE platform_items SET exposure_count = 700 WHERE account_id = ? AND item_id = 'item-stale-7d'`, accID)

	cst := time.FixedZone("CST", 8*3600)
	for d := 0; d < 7; d++ {
		mDate := now.In(cst).AddDate(0, 0, -d).Format("2006-01-02")
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (
				account_id, item_id, metric_date, exposure_count, view_count, want_count,
				delta_exposure, delta_view, delta_want, created_at, updated_at
			) VALUES (?, 'item-stale-7d', ?, 700, 140, 2, 0, 0, 0, ?, ?)
		`, accID, mDate, db.FormatUTCTime(createdAt), db.FormatUTCTime(createdAt))
		if err != nil {
			t.Fatalf("insert daily metric: %v", err)
		}
	}

	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return now },
		StaticRoot: t.TempDir(),
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			return &xianyu.ItemDetailResult{Success: true, Item: &xianyu.SellerItem{ItemID: itemID, Title: "老商品标题"}}
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.Started != 1 {
		t.Fatalf("expected dead item with 7 zero-delta daily rows to start low_exposure experiment, got %+v", rep)
	}

	exps, err := ListGrowthExperiments(ctx, store, "running", 10)
	if err != nil || len(exps) != 1 {
		t.Fatalf("ListGrowthExperiments: err=%v len=%d", err, len(exps))
	}
	if exps[0].ExperimentType != "low_exposure" {
		t.Fatalf("expected low_exposure experiment, got %q", exps[0].ExperimentType)
	}
	var snap growthBeforeSnapshot
	if err := json.Unmarshal([]byte(exps[0].BeforeSnapshotJSON), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.Baseline7d.TotalExposure != 0 || snap.Baseline7d.TotalViews != 0 || snap.Baseline7d.AvgDailyExposure != 0 {
		t.Fatalf("baseline_7d was polluted by lifetime cumulative platform_items counts: %+v", snap.Baseline7d)
	}
}

func TestChallenger_GrowthOptimizer_MixedDegradedDaysDoNotDiluteExposureAverage(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	if err := EnsureDefaultPlaybooks(ctx, store); err != nil {
		t.Fatalf("EnsureDefaultPlaybooks: %v", err)
	}

	startAt := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	evalAt := startAt.Add(7 * 24 * time.Hour)
	accID, _ := seedGrowthAccountAndItem(t, store, "unb=deg", "item-deg", "优化标题", "优化详情", 200, 5, startAt.Add(-15*24*time.Hour), &startAt)

	snapBytes, _ := json.Marshal(growthBeforeSnapshot{
		AccountID: accID,
		ItemID:    "item-deg",
		Title:     "原标题",
		Baseline7d: baselineMetrics{
			Days:             7,
			TotalExposure:    280,
			TotalViews:       70,
			AvgDailyExposure: 40.0,
			AvgDailyView:     10.0,
		},
	})
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (
			id, channel, experiment_type, hypothesis, target_ref, before_snapshot_json,
			status, result_json, start_at, eval_at, created_at, updated_at
		) VALUES (1, 'xianyu', 'low_exposure', 'test', ?, ?, 'running', '{}', ?, ?, ?, ?)
	`, fmt.Sprintf("%d:item-deg", accID), string(snapBytes),
		db.FormatUTCTime(startAt), db.FormatUTCTime(evalAt), db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
	if err != nil {
		t.Fatalf("insert experiment: %v", err)
	}

	// Day 1 (Dec 21): healthy exposure=38, view=12
	// Day 2 (Dec 22): exposure_degraded=1 (exposure scrape failed -> delta_exposure=0), view=12
	// Views increased (12 vs 10) and only measured exposure day is 38 (~95% of 40) -> MUST NOT trigger kill rollback!
	for _, row := range []struct {
		date string
		de   int
		dv   int
		deg  int
	}{
		{"2026-12-21", 38, 12, 0},
		{"2026-12-22", 0, 12, 1},
	} {
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (
				account_id, item_id, metric_date, delta_exposure, delta_view, delta_want,
				exposure_degraded, created_at, updated_at
			) VALUES (?, 'item-deg', ?, ?, ?, 0, ?, ?, ?)
		`, accID, row.date, row.de, row.dv, row.deg, db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
		if err != nil {
			t.Fatalf("insert metric %s: %v", row.date, err)
		}
	}

	nowDay3 := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	editCalls := 0
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn: func() time.Time { return nowDay3 },
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			editCalls++
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.RolledBack != 0 || editCalls != 0 {
		t.Fatalf("degraded day delta_exposure=0 must not dilute avgDailyExpo to trigger false-positive kill rollback, got rep=%+v calls=%d", rep, editCalls)
	}
}

func TestChallenger_GrowthOptimizer_ConcurrentTicksSerialized(t *testing.T) {
	store, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "growth_conc.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureAutopilotMigrations: %v", err)
	}
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	_ = store.SetSetting(ctx, "growth_daily_edit_cap", "1")
	if err := EnsureDefaultPlaybooks(ctx, store); err != nil {
		t.Fatalf("EnsureDefaultPlaybooks: %v", err)
	}
	playbooks, _ := ListOptimizationPlaybooks(ctx, store, true)
	pbID := playbooks[0].ID

	startAt := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	evalAt := startAt.Add(7 * 24 * time.Hour)
	nowMature := evalAt.Add(24 * time.Hour)

	// 1. One mature losing running experiment
	accLoss, _ := seedGrowthAccountAndItem(t, store, "unb=loss", "item-conc-loss", "新标题", "新详情", 10, 0, startAt.Add(-20*24*time.Hour), &startAt)
	lossSnap, _ := json.Marshal(growthBeforeSnapshot{
		AccountID: accLoss, ItemID: "item-conc-loss", Title: "原标题", Description: "原详情",
		Baseline7d: baselineMetrics{Days: 7, AvgDailyExposure: 30, AvgDailyView: 10},
	})
	lossMeta, _ := json.Marshal(experimentResultMeta{PlaybookID: pbID})
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (channel, experiment_type, hypothesis, target_ref, before_snapshot_json, status, result_json, start_at, eval_at, created_at, updated_at)
		VALUES ('xianyu', 'low_exposure', 'conc loss', ?, ?, 'running', ?, ?, ?, ?, ?)
	`, fmt.Sprintf("%d:item-conc-loss", accLoss), string(lossSnap), string(lossMeta),
		db.FormatUTCTime(startAt), db.FormatUTCTime(evalAt), db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
	for d := 11; d <= 17; d++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (account_id, item_id, metric_date, delta_exposure, delta_view, delta_want, created_at, updated_at)
			VALUES (?, 'item-conc-loss', ?, 5, 1, 0, ?, ?)
		`, accLoss, fmt.Sprintf("2026-12-%02d", d), db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
	}

	// 2. One eligible new low-exposure candidate
	_, _ = seedGrowthAccountAndItem(t, store, "unb=new", "item-conc-new", "待优化商品", "原描述", 1, 0, nowMature.Add(-10*24*time.Hour), nil)

	var rollbackEdits atomic.Int32
	var startEdits atomic.Int32
	gate := make(chan struct{})
	var barrier sync.WaitGroup
	barrier.Add(2)

	opts := GrowthOptimizerOptions{
		NowFn:      func() time.Time { return nowMature },
		StaticRoot: t.TempDir(),
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			time.Sleep(20 * time.Millisecond)
			return &xianyu.ItemDetailResult{Success: true, Item: &xianyu.SellerItem{ItemID: itemID, Title: "待优化商品"}}
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			time.Sleep(25 * time.Millisecond)
			if itemID == "item-conc-loss" {
				rollbackEdits.Add(1)
			} else if itemID == "item-conc-new" {
				startEdits.Add(1)
			}
			return &xianyu.ItemMutationResult{Success: true}
		},
	}

	var errs [2]error
	for i := 0; i < 2; i++ {
		go func(idx int) {
			defer barrier.Done()
			<-gate
			_, errs[idx] = RunGrowthExperimentsTick(ctx, store, opts)
		}(i)
	}
	close(gate)
	barrier.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent tick %d error: %v", i, e)
		}
	}
	if rollbackEdits.Load() != 1 {
		t.Fatalf("expected exactly 1 rollback EditOnlineItem call across concurrent ticks, got %d", rollbackEdits.Load())
	}
	if startEdits.Load() != 1 {
		t.Fatalf("expected exactly 1 start EditOnlineItem call across concurrent ticks, got %d", startEdits.Load())
	}

	var runningForNew int
	_ = store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM growth_experiments WHERE target_ref LIKE '%:item-conc-new' AND status = 'running'
	`).Scan(&runningForNew)
	if runningForNew != 1 {
		t.Fatalf("expected exactly 1 running experiment for item-conc-new, got %d", runningForNew)
	}

	pbs, _ := ListOptimizationPlaybooks(ctx, store, false)
	for _, pb := range pbs {
		if pb.ID == pbID && pb.LossCount != 1 {
			t.Fatalf("expected playbook %d loss_count=1 (not double-counted), got %d", pbID, pb.LossCount)
		}
	}
}

func TestChallenger_GrowthOptimizer_PartialImageBackupFailsSafelyToCopyOnly(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")

	staticRoot := t.TempDir()
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	accID, prodID := seedGrowthAccountAndItem(t, store, "unb=partialbk", "item-partial-bk", "会员月卡", "原详情", 2, 0, now.Add(-10*24*time.Hour), nil)

	presetDir := filepath.Join(staticRoot, "uploads", "autolist")
	_ = os.MkdirAll(presetDir, 0o755)
	_ = os.WriteFile(filepath.Join(presetDir, "p0.png"), makeTestPNG(t, 1), 0o644)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, quantity, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, '模板', '详情', 19.9, 1, '["/uploads/autolist/p0.png"]', 'preset', 1, ?, ?)
	`, prodID, accID, db.FormatUTCTime(now), db.FormatUTCTime(now))

	// Direct unit check on BackupItemImagesLocally: partial failure (1 ok, 2 failed) MUST error.
	_, bkErr := BackupItemImagesLocally(ctx, 99, []string{
		"https://cdn.example.com/ok.png",
		"https://cdn.example.com/fail1.png",
		"https://cdn.example.com/fail2.png",
	}, staticRoot, func(ctx context.Context, rawURL string) ([]byte, string, error) {
		if strings.Contains(rawURL, "ok.png") {
			return makeTestPNG(t, 0), ".png", nil
		}
		return nil, "", errors.New("cdn timeout")
	})
	if bkErr == nil {
		t.Fatalf("BackupItemImagesLocally MUST fail when any gallery image fails to back up (partial backup risks permanent gallery loss on rollback)")
	}

	// End-to-end RunGrowthExperimentsTick check: partial backup failure falls back to copy-only.
	var editImagePaths []string
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return now },
		StaticRoot: staticRoot,
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			return &xianyu.ItemDetailResult{
				Success: true,
				Item: &xianyu.SellerItem{
					ItemID: itemID,
					Title:  "会员月卡",
					ImageURLs: []string{
						"https://cdn.example.com/ok.png",
						"https://cdn.example.com/fail1.png",
						"https://cdn.example.com/fail2.png",
					},
				},
			}
		},
		LoadImageFn: func(ctx context.Context, rawURL string) ([]byte, string, error) {
			if strings.Contains(rawURL, "ok.png") {
				return makeTestPNG(t, 0), ".png", nil
			}
			return nil, "", errors.New("cdn timeout")
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			editImagePaths = params.ImagePaths
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.Started != 1 {
		t.Fatalf("expected fallback to copy-only start, got %+v", rep)
	}
	if len(editImagePaths) != 0 {
		t.Fatalf("expected ImagePaths nil on partial gallery backup failure, got %v", editImagePaths)
	}
}

func TestChallenger_GrowthOptimizer_CooldownExactBoundaryAndImageGenErrorPaths(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	// Attempt to lower cooldown below 7 days must be clamped to >= 7 days.
	_ = store.SetSetting(ctx, "core_edit_cooldown_days", "2")

	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	createdAt := now.Add(-14 * 24 * time.Hour)
	stillCooling := now.Add(-7*24*time.Hour + time.Second) // 6d23h59m59s ago -> MUST skip
	exactBoundary := now.Add(-7 * 24 * time.Hour)          // exactly 7d ago -> eligible

	_, _ = seedGrowthAccountAndItem(t, store, "unb=c1", "item-7d-minus1s", "冷却中商品", "原描述", 1, 0, createdAt, &stillCooling)
	_, _ = seedGrowthAccountAndItem(t, store, "unb=c2", "item-7d-exact", "到期商品", "原描述", 1, 0, createdAt, &exactBoundary)

	var edited []string
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return now },
		StaticRoot: t.TempDir(),
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			return &xianyu.ItemDetailResult{Success: true, Item: &xianyu.SellerItem{ItemID: itemID, Title: "到期商品"}}
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			edited = append(edited, itemID)
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.Started != 1 || len(edited) != 1 || edited[0] != "item-7d-exact" {
		t.Fatalf("expected only item-7d-exact edited at exact 7d boundary, got rep=%+v edited=%v", rep, edited)
	}

	// Probe AI image generation error paths: non-image bytes, >10MB download, invalid base64, malformed JSON.
	staticRoot := t.TempDir()
	var mode string
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/images/generations":
			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "bad_json":
				_, _ = w.Write([]byte(`{not-json`))
			case "bad_b64":
				_, _ = w.Write([]byte(`{"data":[{"b64_json":"!!!invalid-base64!!!"}]}`))
			case "not_image":
				_, _ = w.Write([]byte(`{"data":[{"b64_json":"PGh0bWw+e308L2h0bWw+"}]}`))
			case "oversize_url":
				_, _ = fmt.Fprintf(w, `{"data":[{"url":"http://%s/big.png"}]}`, r.Host)
			}
		case "/big.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(bytes.Repeat([]byte("A"), maxGeneratedImageBytes+1024))
		}
	}))
	defer imgSrv.Close()

	cfg := ImageGenConfig{
		BaseURL:    imgSrv.URL + "/v1",
		APIKey:     "sk-err-test",
		Model:      "flux-schnell",
		HTTPClient: imgSrv.Client(),
	}
	for _, m := range []string{"bad_json", "bad_b64", "not_image", "oversize_url"} {
		mode = m
		if _, _, gErr := GenerateListingImage(ctx, cfg, "测试商品", "tools", "", staticRoot); gErr == nil {
			t.Fatalf("expected GenerateListingImage error for mode=%s", m)
		}
	}
}
