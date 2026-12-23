package autopilot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func openGrowthTestStore(t *testing.T) *db.Store {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("db.Open(:memory:): %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		t.Fatalf("EnsureAutopilotMigrations: %v", err)
	}
	return store
}

func seedGrowthAccountAndItem(
	t *testing.T,
	store *db.Store,
	rawCookie string,
	itemID string,
	title string,
	desc string,
	viewCount int,
	wantCount int,
	createdAt time.Time,
	lastCoreEditAt *time.Time,
) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	nowStr := db.FormatUTCTime(createdAt)

	sealedCookie, err := store.SealCookie(rawCookie)
	if err != nil {
		t.Fatalf("SealCookie: %v", err)
	}
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES (?, ?, ?, 'personal', 1, ?, ?)
	`, "uid-"+itemID, "测试店-"+itemID, sealedCookie, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	pRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, description, default_price_cny, delivery_mode, faq_guide, active, created_at, updated_at)
		VALUES (?, ?, '商品说明', 19.9, 'stock', '拍下后按站内指引激活即可', 1, ?, ?)
	`, "SKU-"+itemID, "产品-"+itemID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := pRes.LastInsertId()

	var editAt any
	if lastCoreEditAt != nil {
		editAt = db.FormatUTCTime(*lastCoreEditAt)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (
			account_id, product_id, item_id, title, description, price_cny, quantity, status,
			image_urls_json, view_count, want_count, exposure_count, last_core_edit_at, synced_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, 19.9, 1, 'online', '[]', ?, ?, 0, ?, ?, ?, ?)
	`, accID, prodID, itemID, title, desc, viewCount, wantCount, editAt, nowStr, nowStr, nowStr); err != nil {
		t.Fatalf("insert platform_item: %v", err)
	}
	return accID, prodID
}

func TestRunGrowthExperimentsTick_RuntimeGatingFailClosed(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)

	// 1. automation_enabled = false -> skipped
	_ = store.SetSetting(ctx, "automation_enabled", "false")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.SkippedReason != "automation_disabled" {
		t.Fatalf("expected automation_disabled, got %q", rep.SkippedReason)
	}

	// 2. automation_enabled = true, growth_autopilot_enabled = false -> skipped
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "false")
	rep, err = RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.SkippedReason != "growth_autopilot_disabled" {
		t.Fatalf("expected growth_autopilot_disabled, got %q", rep.SkippedReason)
	}
}

func TestRunGrowthExperimentsTick_CooldownAndEncryptedCookieAndGalleryBackup(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	if _, err := store.ConfigureSecrets(ctx, "0123456789abcdef0123456789abcdef", true); err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")

	staticRoot := t.TempDir()
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	createdAt := now.Add(-10 * 24 * time.Hour)
	recentEdit := now.Add(-3 * 24 * time.Hour) // within 7-day cooldown
	oldEdit := now.Add(-8 * 24 * time.Hour)    // outside 7-day cooldown

	// Item 1: inside 7-day cooldown -> must be skipped
	_, _ = seedGrowthAccountAndItem(t, store, "unb=cool; _m_h5_tk=tk1_1", "item-cool", "原标题冷却中", "原描述", 2, 0, createdAt, &recentEdit)

	// Item 2: eligible low-exposure item with encrypted cookie + live gallery + preset image rotation
	plainCookie := "unb=eligible; _m_h5_tk=secret_tk_1"
	accID, prodID := seedGrowthAccountAndItem(t, store, plainCookie, "item-go", "英文助手会员月卡", "原描述比较简单", 3, 0, createdAt, &oldEdit)

	// Seed preset template with 2 local images so SelectCandidateImagesForItem picks preset_rotate
	presetDir := filepath.Join(staticRoot, "uploads", "autolist")
	if err := os.MkdirAll(presetDir, 0o755); err != nil {
		t.Fatalf("mkdir presetDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(presetDir, "p0.png"), makeTestPNG(t, 0), 0o644); err != nil {
		t.Fatalf("write p0.png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(presetDir, "p1.png"), makeTestPNG(t, 1), 0o644); err != nil {
		t.Fatalf("write p1.png: %v", err)
	}
	imgPathsJSON := `["/uploads/autolist/p0.png","/uploads/autolist/p1.png"]`
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, quantity, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, '预设模板', '预设详情', 19.9, 1, ?, 'preset', 1, ?, ?)
	`, prodID, accID, imgPathsJSON, db.FormatUTCTime(createdAt), db.FormatUTCTime(createdAt)); err != nil {
		t.Fatalf("insert preset listing: %v", err)
	}

	var gotCookieDetail, gotCookieEdit string
	var gotEditItemID string
	var gotEditParams *xianyu.ItemEditParams

	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return now },
		StaticRoot: staticRoot,
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			gotCookieDetail = cookie
			return &xianyu.ItemDetailResult{
				Success: true,
				Item: &xianyu.SellerItem{
					ItemID: itemID,
					Title:  "英文助手会员月卡",
					ImageURLs: []string{
						"https://img.example.com/orig_cover.png",
						"https://img.example.com/orig_detail_1.png",
						"https://img.example.com/orig_detail_2.png",
					},
				},
			}
		},
		LoadImageFn: func(ctx context.Context, rawURL string) ([]byte, string, error) {
			if strings.Contains(rawURL, "orig_cover") {
				return makeTestPNG(t, 0), ".png", nil
			}
			return makeTestPNG(t, 2), ".png", nil
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			gotCookieEdit = cookie
			gotEditItemID = itemID
			gotEditParams = params
			return &xianyu.ItemMutationResult{
				Success:           true,
				Message:           "商品编辑成功",
				UploadedImageURLs: []string{"https://cdn.goofish.com/new_cover.png", "https://img.example.com/orig_cover.png"},
			}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.Started != 1 {
		t.Fatalf("expected 1 started experiment, got %+v", rep)
	}
	if gotCookieDetail != plainCookie || gotCookieEdit != plainCookie {
		t.Fatalf("expected decrypted cookie %q, got detail=%q edit=%q", plainCookie, gotCookieDetail, gotCookieEdit)
	}
	if gotEditItemID != "item-go" {
		t.Fatalf("expected item-go edited (item-cool should be skipped by cooldown), got %q", gotEditItemID)
	}
	if gotEditParams == nil || len(gotEditParams.ImagePaths) != 4 {
		t.Fatalf("expected merged gallery of 4 images (1 new + 3 existing), got %+v", gotEditParams)
	}
	if !strings.HasPrefix(gotEditParams.ImagePaths[0], "/uploads/growth/") {
		t.Fatalf("expected new cover staged under /uploads/growth/, got %q", gotEditParams.ImagePaths[0])
	}
	if gotEditParams.ImagePaths[1] != "https://img.example.com/orig_cover.png" || gotEditParams.ImagePaths[3] != "https://img.example.com/orig_detail_2.png" {
		t.Fatalf("existing live gallery photos were not preserved in order: %+v", gotEditParams.ImagePaths)
	}

	exps, err := ListGrowthExperiments(ctx, store, "running", 10)
	if err != nil || len(exps) != 1 {
		t.Fatalf("ListGrowthExperiments: err=%v len=%d", err, len(exps))
	}
	var snap growthBeforeSnapshot
	if err := json.Unmarshal([]byte(exps[0].BeforeSnapshotJSON), &snap); err != nil {
		t.Fatalf("unmarshal before_snapshot_json: %v", err)
	}
	if !snap.ImageAltered || len(snap.BackupImagePaths) != 3 {
		t.Fatalf("expected image_altered=true and 3 backup paths, got altered=%v backups=%v", snap.ImageAltered, snap.BackupImagePaths)
	}
	for _, bp := range snap.BackupImagePaths {
		full, ok := resolveSafeLocalAsset(staticRoot, bp)
		if !ok {
			t.Fatalf("invalid backup path %q", bp)
		}
		if _, err := os.Stat(full); err != nil {
			t.Fatalf("backup file missing on disk %q: %v", full, err)
		}
	}
}

func TestRunGrowthExperimentsTick_BackupFailureFallsBackToCopyOnly(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")

	staticRoot := t.TempDir()
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	accID, prodID := seedGrowthAccountAndItem(t, store, "unb=fb", "item-fb", "工具会员月卡", "原详情内容", 2, 0, now.Add(-10*24*time.Hour), nil)

	presetDir := filepath.Join(staticRoot, "uploads", "autolist")
	_ = os.MkdirAll(presetDir, 0o755)
	_ = os.WriteFile(filepath.Join(presetDir, "p0.png"), makeTestPNG(t, 1), 0o644)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, quantity, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, '模板', '详情', 19.9, 1, '["/uploads/autolist/p0.png"]', 'preset', 1, ?, ?)
	`, prodID, accID, db.FormatUTCTime(now), db.FormatUTCTime(now))

	var capturedImagePaths []string
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return now },
		StaticRoot: staticRoot,
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			return &xianyu.ItemDetailResult{
				Success: true,
				Item: &xianyu.SellerItem{
					ItemID:    itemID,
					Title:     "工具会员月卡",
					ImageURLs: []string{"https://unreachable.example.com/cover.png"},
				},
			}
		},
		LoadImageFn: func(ctx context.Context, rawURL string) ([]byte, string, error) {
			return nil, "", errors.New("network timeout")
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			capturedImagePaths = params.ImagePaths
			return &xianyu.ItemMutationResult{Success: true, Message: "ok"}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.Started != 1 {
		t.Fatalf("expected copy-only fallback to still start experiment, got %+v", rep)
	}
	if len(capturedImagePaths) != 0 {
		t.Fatalf("expected ImagePaths nil on backup failure fallback, got %v", capturedImagePaths)
	}
	exps, _ := ListGrowthExperiments(ctx, store, "running", 10)
	var snap growthBeforeSnapshot
	_ = json.Unmarshal([]byte(exps[0].BeforeSnapshotJSON), &snap)
	if snap.ImageAltered {
		t.Fatalf("expected image_altered=false when backup failed")
	}
}

func TestRunGrowthExperimentsTick_CompletedDayKillConditionAndRollbacks(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	if err := EnsureDefaultPlaybooks(ctx, store); err != nil {
		t.Fatalf("EnsureDefaultPlaybooks: %v", err)
	}
	playbooks, _ := ListOptimizationPlaybooks(ctx, store, true)
	pbID := playbooks[0].ID

	staticRoot := t.TempDir()
	growthDir := filepath.Join(staticRoot, "uploads", "growth")
	_ = os.MkdirAll(growthDir, 0o755)
	_ = os.WriteFile(filepath.Join(growthDir, "backup_1_0.png"), makeTestPNG(t, 0), 0o644)

	// Start at 2026-12-20 12:00 CST (04:00 UTC)
	startAt := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	evalAt := startAt.Add(7 * 24 * time.Hour)
	accID, _ := seedGrowthAccountAndItem(t, store, "unb=eval", "item-kill", "新标题", "新详情", 50, 0, startAt.Add(-15*24*time.Hour), &startAt)

	snapBytes, _ := json.Marshal(growthBeforeSnapshot{
		AccountID:        accID,
		ItemID:           "item-kill",
		Title:            "原保留标题",
		Description:      "原保留详情",
		PriceCNY:         19.9,
		ImageURLs:        []string{"https://cdn.example.com/orig.png"},
		ImageAltered:     true,
		BackupImagePaths: []string{"/uploads/growth/backup_1_0.png"},
		Baseline7d: baselineMetrics{
			Days:             7,
			TotalExposure:    210,
			TotalViews:       70,
			AvgDailyExposure: 30.0,
			AvgDailyView:     10.0,
		},
	})
	metaBytes, _ := json.Marshal(experimentResultMeta{PlaybookID: pbID})
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (
			id, channel, experiment_type, hypothesis, target_ref, before_snapshot_json,
			status, result_json, start_at, eval_at, created_at, updated_at
		) VALUES (1, 'xianyu', 'low_exposure', 'test', ?, ?, 'running', ?, ?, ?, ?, ?)
	`, fmt.Sprintf("%d:item-kill", accID), string(snapBytes), string(metaBytes),
		db.FormatUTCTime(startAt), db.FormatUTCTime(evalAt), db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
	if err != nil {
		t.Fatalf("insert running exp: %v", err)
	}

	// Day 2026-12-21 (completed) + Day 2026-12-22 (intra-day today): only 1 completed day -> MUST NOT kill yet!
	for _, m := range []struct {
		date string
		expo int
		view int
	}{
		{"2026-12-20", 5, 1},  // start date (excluded)
		{"2026-12-21", 4, 1},  // 1st completed day
		{"2026-12-22", 0, 0},  // todayCST (intra-day, excluded)
	} {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (account_id, item_id, metric_date, delta_exposure, delta_view, delta_want, created_at, updated_at)
			VALUES (?, 'item-kill', ?, ?, ?, 0, ?, ?)
		`, accID, m.date, m.expo, m.view, db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
	}

	nowDay2 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC) // 2026-12-22 13:00 CST
	editCalls := 0
	rep1, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return nowDay2 },
		StaticRoot: staticRoot,
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			editCalls++
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("tick day2: %v", err)
	}
	if rep1.RolledBack != 0 || editCalls != 0 {
		t.Fatalf("must not trigger kill with < 2 completed days, got rep=%+v calls=%d", rep1, editCalls)
	}

	// Now advance to 2026-12-23 CST: both 2026-12-21 and 2026-12-22 are completed days (2 days <= 50% of 30) -> kills & restores backup image!
	nowDay3 := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	var rollbackParams *xianyu.ItemEditParams
	rep2, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return nowDay3 },
		StaticRoot: staticRoot,
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			rollbackParams = params
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("tick day3: %v", err)
	}
	if rep2.RolledBack != 1 {
		t.Fatalf("expected 1 rollback on >=2 completed kill days, got %+v", rep2)
	}
	if rollbackParams == nil || *rollbackParams.Title != "原保留标题" {
		t.Fatalf("expected title restored, got %+v", rollbackParams)
	}
	if len(rollbackParams.ImagePaths) != 1 || rollbackParams.ImagePaths[0] != "/uploads/growth/backup_1_0.png" {
		t.Fatalf("expected backup image path restored when image_altered=true, got %+v", rollbackParams.ImagePaths)
	}
	// Verify playbook loss_count incremented
	pbs, _ := ListOptimizationPlaybooks(ctx, store, false)
	for _, pb := range pbs {
		if pb.ID == pbID && pb.LossCount != 1 {
			t.Fatalf("expected playbook %d loss_count=1, got %d", pbID, pb.LossCount)
		}
	}
}

func TestRunGrowthExperimentsTick_7DayWinAndCopyOnlyRollback(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	if err := EnsureDefaultPlaybooks(ctx, store); err != nil {
		t.Fatalf("EnsureDefaultPlaybooks: %v", err)
	}
	playbooks, _ := ListOptimizationPlaybooks(ctx, store, true)
	pbWinID := playbooks[0].ID
	pbLossID := playbooks[1].ID

	startAt := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	evalAt := startAt.Add(7 * 24 * time.Hour)
	nowMature := evalAt.Add(24 * time.Hour) // 2026-12-18

	accWin, _ := seedGrowthAccountAndItem(t, store, "unb=win", "item-win", "新赢标题", "新详情", 200, 10, startAt.Add(-20*24*time.Hour), &startAt)
	accCopy, _ := seedGrowthAccountAndItem(t, store, "unb=copy", "item-copy", "新纯文案标题", "新纯文案详情", 10, 0, startAt.Add(-20*24*time.Hour), &startAt)

	winSnap, _ := json.Marshal(growthBeforeSnapshot{
		AccountID: accWin, ItemID: "item-win", Title: "原标题", Description: "原详情", ImageAltered: false,
		Baseline7d: baselineMetrics{Days: 7, AvgDailyExposure: 10, AvgDailyView: 2},
	})
	winMeta, _ := json.Marshal(experimentResultMeta{PlaybookID: pbWinID})
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (channel, experiment_type, hypothesis, target_ref, before_snapshot_json, status, result_json, start_at, eval_at, created_at, updated_at)
		VALUES ('xianyu', 'low_exposure', 'win test', ?, ?, 'running', ?, ?, ?, ?, ?)
	`, fmt.Sprintf("%d:item-win", accWin), string(winSnap), string(winMeta),
		db.FormatUTCTime(startAt), db.FormatUTCTime(evalAt), db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))

	copySnap, _ := json.Marshal(growthBeforeSnapshot{
		AccountID: accCopy, ItemID: "item-copy", Title: "原纯文案标题", Description: "原纯文案详情",
		ImageURLs:    []string{"https://cdn.example.com/must-not-touch.png"},
		ImageAltered: false, // copy-only: rollback MUST pass nil ImagePaths!
		Baseline7d:   baselineMetrics{Days: 7, AvgDailyExposure: 20, AvgDailyView: 5},
	})
	copyMeta, _ := json.Marshal(experimentResultMeta{PlaybookID: pbLossID})
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (channel, experiment_type, hypothesis, target_ref, before_snapshot_json, status, result_json, start_at, eval_at, created_at, updated_at)
		VALUES ('xianyu', 'low_exposure', 'copy loss test', ?, ?, 'running', ?, ?, ?, ?, ?)
	`, fmt.Sprintf("%d:item-copy", accCopy), string(copySnap), string(copyMeta),
		db.FormatUTCTime(startAt), db.FormatUTCTime(evalAt), db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))

	// Post-start metrics for days Dec 11..Dec 17
	for d := 11; d <= 17; d++ {
		dateStr := fmt.Sprintf("2026-12-%02d", d)
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (account_id, item_id, metric_date, delta_exposure, delta_view, delta_want, created_at, updated_at)
			VALUES (?, 'item-win', ?, 25, 6, 1, ?, ?)
		`, accWin, dateStr, db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (account_id, item_id, metric_date, delta_exposure, delta_view, delta_want, created_at, updated_at)
			VALUES (?, 'item-copy', ?, 18, 4, 0, ?, ?)
		`, accCopy, dateStr, db.FormatUTCTime(startAt), db.FormatUTCTime(startAt))
	}

	var copyRollbackParams *xianyu.ItemEditParams
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn: func() time.Time { return nowMature },
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			if itemID == "item-copy" {
				copyRollbackParams = params
			}
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if rep.Evaluated != 2 || rep.Won != 1 || rep.RolledBack != 1 {
		t.Fatalf("expected evaluated=2 won=1 rolled_back=1, got %+v", rep)
	}
	if copyRollbackParams == nil {
		t.Fatalf("expected EditItemFn called for item-copy rollback")
	}
	if copyRollbackParams.ImagePaths != nil {
		t.Fatalf("copy-only rollback MUST leave ImagePaths nil, got %v", copyRollbackParams.ImagePaths)
	}

	pbs, _ := ListOptimizationPlaybooks(ctx, store, false)
	for _, pb := range pbs {
		if pb.ID == pbWinID && (pb.WinCount != 1 || pb.Confidence != 1.0) {
			t.Fatalf("expected winning playbook win_count=1 confidence=1.0, got %+v", pb)
		}
		if pb.ID == pbLossID && (pb.LossCount != 1 || pb.Confidence != 0.0) {
			t.Fatalf("expected losing playbook loss_count=1 confidence=0.0, got %+v", pb)
		}
	}
}

func TestGenerateListingImage_MockedProviderAndSecretScrubAndSSRF(t *testing.T) {
	pngBytes := makeTestPNG(t, 2)
	b64 := base64.StdEncoding.EncodeToString(pngBytes)

	var seenPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Prompt string `json:"prompt"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		seenPrompt = req.Prompt
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, b64)
	}))
	defer srv.Close()

	staticRoot := t.TempDir()
	cfg := ImageGenConfig{
		BaseURL:    srv.URL + "/v1",
		APIKey:     "sk-super-secret-token-xyz",
		Model:      "flux-schnell",
		HTTPClient: srv.Client(),
	}
	rel, outBytes, err := GenerateListingImage(context.Background(), cfg, "Notion AI 订阅 https://evil.com VX:abc123", "efficiency", "", staticRoot)
	if err != nil {
		t.Fatalf("GenerateListingImage: %v", err)
	}
	if !strings.HasPrefix(rel, "/uploads/growth/") || len(outBytes) == 0 {
		t.Fatalf("unexpected generated path=%q bytes=%d", rel, len(outBytes))
	}
	if strings.Contains(seenPrompt, "evil.com") || strings.Contains(seenPrompt, "abc123") {
		t.Fatalf("prompt was not sanitized: %q", seenPrompt)
	}

	// Verify API key is scrubbed from errors
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, "invalid key sk-super-secret-token-xyz")
	}))
	defer errSrv.Close()
	cfgErr := cfg
	cfgErr.BaseURL = errSrv.URL + "/v1"
	cfgErr.HTTPClient = errSrv.Client()
	_, _, genErr := GenerateListingImage(context.Background(), cfgErr, "test", "", "", staticRoot)
	if genErr == nil || strings.Contains(genErr.Error(), "sk-super-secret-token-xyz") {
		t.Fatalf("expected scrubbed error, got %v", genErr)
	}

	// Verify SSRF block when HTTPClient is nil (production mode)
	ssrfCfg := ImageGenConfig{
		BaseURL: "http://127.0.0.1:8080/v1",
		APIKey:  "sk-test",
		Model:   "dall-e-3",
	}
	_, _, ssrfErr := GenerateListingImage(context.Background(), ssrfCfg, "test", "", "", staticRoot)
	if ssrfErr == nil {
		t.Fatalf("expected SSRF error for loopback base URL")
	}
}

func TestSelectCandidateImagesForItem_SupplierFeedAndAIGen(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	staticRoot := t.TempDir()

	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO suppliers (id, name, adapter, base_url, api_key, config_json, enabled, created_at, updated_at) VALUES (1, 'sup', 'generic_http', 'https://sup.example.com', '', '{}', 1, ?, ?)`, nowStr, nowStr)
	pRes, _ := store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, description, default_price_cny, delivery_mode, active, created_at, updated_at) VALUES ('SKU1', 'Prod', 'Desc', 19.9, 'supplier', 1, ?, ?)`, nowStr, nowStr)
	pid, _ := pRes.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (supplier_id, upstream_sku, product_id, title, image_url, category_key, category_risk, status, created_at, updated_at)
		VALUES (1, 'up1', ?, 'Prod', 'https://feed.example.com/new-cover.png', 'tools', 'safe', 'listed', ?, ?)
	`, pid, nowStr, nowStr)

	live := []string{"https://live.example.com/0.png", "https://live.example.com/1.png"}
	merged, srcTag, err := SelectCandidateImagesForItem(
		ctx, store, &pid, "item-feed", live, "Prod", staticRoot, ImageGenConfig{},
		func(ctx context.Context, rawURL string) ([]byte, string, error) {
			if strings.Contains(rawURL, "feed.example.com") {
				return makeTestPNG(t, 1), ".png", nil
			}
			return makeTestPNG(t, 0), ".png", nil
		},
		nil,
	)
	if err != nil {
		t.Fatalf("SelectCandidateImagesForItem feed: %v", err)
	}
	if srcTag != "supplier_feed" || len(merged) != 3 {
		t.Fatalf("expected supplier_feed with 3 merged images, got tag=%q merged=%v", srcTag, merged)
	}

	// Now test AI image gen fallback when no preset/feed exists
	mergedAI, srcTagAI, err := SelectCandidateImagesForItem(
		ctx, store, nil, "item-ai", live, "Prod AI", staticRoot,
		ImageGenConfig{BaseURL: "https://api.example.com/v1", APIKey: "k", Model: "m"},
		func(ctx context.Context, rawURL string) ([]byte, string, error) {
			return makeTestPNG(t, 0), ".png", nil
		},
		func(ctx context.Context, cfg ImageGenConfig, title, category, styleHint, sr string) (string, []byte, error) {
			return "/uploads/growth/gen_mock.png", makeTestPNG(t, 2), nil
		},
	)
	if err != nil {
		t.Fatalf("SelectCandidateImagesForItem AI: %v", err)
	}
	if srcTagAI != "ai_image_gen" || len(mergedAI) != 3 || mergedAI[0] != "/uploads/growth/gen_mock.png" {
		t.Fatalf("expected ai_image_gen merged ahead of live gallery, got tag=%q merged=%v", srcTagAI, mergedAI)
	}
}

func TestLoadImageGenConfig_KeyFallbackRules(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "image_gen_model", "dall-e-3")

	fallback := xianyu.AIConfig{
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "sk-main-ai",
		Model:    "gpt-4o",
		ProxyURL: "http://127.0.0.1:7890",
	}

	// 1. Model set, base_url empty -> inherits fallback BaseURL & APIKey & ProxyURL
	cfg1 := LoadImageGenConfig(ctx, store, fallback)
	if !cfg1.IsConfigured() || cfg1.APIKey != "sk-main-ai" || cfg1.BaseURL != fallback.BaseURL {
		t.Fatalf("expected fallback inheritance, got %+v", cfg1)
	}

	// 2. Different base_url explicitly set without image_gen_api_key -> MUST NOT leak ai_api_key
	_ = store.SetSetting(ctx, "image_gen_base_url", "https://other-provider.example.com/v1")
	cfg2 := LoadImageGenConfig(ctx, store, fallback)
	if cfg2.APIKey != "" || cfg2.IsConfigured() {
		t.Fatalf("expected no ai_api_key leak to foreign base_url, got %+v", cfg2)
	}
}
