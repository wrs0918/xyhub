package autopilot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestAutolist_LocalPresetImagePriorityAndNoRemoteFetch(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	nowUTC := time.Date(2026, 12, 20, 14, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(nowUTC)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")

	staticDir := t.TempDir()
	uploadsDir := filepath.Join(staticDir, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uploadsDir, "preset_ok.png"), makeTestPNG(t, 2), 0o644); err != nil {
		t.Fatalf("write preset png: %v", err)
	}

	prodRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('udemy_local', 'Udemy 1个月', 'supplier', ?, 'udemy-loc', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := prodRes.LastInsertId()
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, 'Udemy 本地模板', '说明', 37.9, '["/uploads/preset_ok.png"]', 'preset', 1, ?, ?)
	`, prodID, accID, nowStr, nowStr)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, product_id, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'udemy-loc', ?, 'Udemy Personal Plan 1M', '学习订阅 https://drive.google.com/file/d/abc', 'https://encrypted-tbn0.gstatic.com/unreachable.png',
			'udemy', 'edu', 6.04, 37.9, 24.89, 65.67, 1, 'pass', 80, 'candidate', ?, ?)
	`, supID, prodID, nowStr, nowStr)

	remoteCalled := false
	var publishedDesc string
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:      func() time.Time { return nowUTC },
		JitterFn:   func(time.Duration) time.Duration { return 0 },
		StaticRoot: staticDir,
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			remoteCalled = true
			return nil, "", errors.New("must not fetch remote when local preset exists")
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(_ context.Context, _ string, input xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
			publishedDesc = input.Description
			return &xianyu.PublishResult{Success: true, ItemID: "udemy-item-local-1"}
		},
	})
	if err != nil || rep.Published != 1 || remoteCalled {
		t.Fatalf("expected publish using local preset image with zero remote call, got rep=%+v err=%v remoteCalled=%v", rep, err, remoteCalled)
	}
	if len(publishedDesc) == 0 || containsAny(publishedDesc, []string{"https://", "drive.google.com"}) {
		t.Fatalf("expected Google Drive URL stripped from published description, got:\n%s", publishedDesc)
	}
}

func TestAutolist_ImageBackoffRejectAndRecoverOnPresetImage(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	baseUTC := time.Date(2026, 12, 20, 10, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(baseUTC)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")

	staticDir := t.TempDir()
	prodRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('img_retry_sku', 'Retry Item', 'supplier', ?, 'img-r1', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := prodRes.LastInsertId()
	// Preset exists WITHOUT local images yet.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, 'Retry Preset', 'Desc', 37.9, '[]', 'preset', 1, ?, ?)
	`, prodID, accID, nowStr, nowStr)
	oppRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, product_id, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'img-r1', ?, 'Design Card Retry', '正规数字权益', 'https://encrypted-tbn0.gstatic.com/timeout.png',
			'design_card', 'safe', 6.0, 37.9, 24.0, 63.0, 1, 'pass', 80, 'candidate', ?, ?)
	`, supID, prodID, nowStr, nowStr)
	oppID, _ := oppRes.LastInsertId()

	fetchCalls := 0
	optsAt := func(tNow time.Time) AutolistTickOptions {
		return AutolistTickOptions{
			NowFn:          func() time.Time { return tNow },
			StaticRoot:     staticDir,
			GenerateCopyFn: fakeChineseCopy,
			LoadImageFn: func(context.Context, string) ([]byte, string, error) {
				fetchCalls++
				return nil, "", errors.New("timeout")
			},
			ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
			PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
				t.Fatalf("PublishFn must not be called when image fetch fails")
				return nil
			},
		}
	}

	// Failure 1 -> backoff 15m, visible reason, still candidate.
	_, _ = RunAutolistTick(ctx, store, optsAt(baseUTC))
	var cnt int
	var st, reason string
	var nextRetry *string
	_ = store.DB.QueryRowContext(ctx, `SELECT image_fail_count, status, reject_reason, image_next_retry_at FROM opportunity_pool WHERE id = ?`, oppID).Scan(&cnt, &st, &reason, &nextRetry)
	if cnt != 1 || st != StatusCandidate || reason == "" || nextRetry == nil {
		t.Fatalf("after fail #1 unexpected state: cnt=%d st=%s reason=%q next=%v", cnt, st, reason, nextRetry)
	}

	// Inside 15m backoff -> must NOT fetch again.
	_, _ = RunAutolistTick(ctx, store, optsAt(baseUTC.Add(5*time.Minute)))
	if fetchCalls != 1 {
		t.Fatalf("expected backoff to skip retry, got fetchCalls=%d", fetchCalls)
	}

	// Trigger failures #2 (after +16m), #3 (after +2h), #4 (after +9h) -> terminal rejected!
	_, _ = RunAutolistTick(ctx, store, optsAt(baseUTC.Add(16*time.Minute)))
	_, _ = RunAutolistTick(ctx, store, optsAt(baseUTC.Add(2*time.Hour)))
	rep4, _ := RunAutolistTick(ctx, store, optsAt(baseUTC.Add(9*time.Hour)))
	_ = store.DB.QueryRowContext(ctx, `SELECT image_fail_count, status, reject_reason, image_next_retry_at FROM opportunity_pool WHERE id = ?`, oppID).Scan(&cnt, &st, &reason, &nextRetry)
	if fetchCalls != 4 || rep4.Rejected != 1 || cnt != 4 || st != StatusRejected || reason != imageExhaustedRejectText || nextRetry != nil {
		t.Fatalf("after fail #4 unexpected state: calls=%d rep=%+v cnt=%d st=%s reason=%q next=%v", fetchCalls, rep4, cnt, st, reason, nextRetry)
	}

	// Seller adds a local PNG to preset template -> RecoverImageFailedCandidates restores candidate & resets counters!
	uploadsDir := filepath.Join(staticDir, "uploads")
	_ = os.MkdirAll(uploadsDir, 0o755)
	_ = os.WriteFile(filepath.Join(uploadsDir, "seller_fixed.png"), makeTestPNG(t, 0), 0o644)
	_, _ = store.DB.ExecContext(ctx, `UPDATE listings SET image_paths = '["/uploads/seller_fixed.png"]' WHERE product_id = ? AND is_preset = 1`, prodID)

	recCnt, err := RecoverImageFailedCandidates(ctx, store, staticDir)
	if err != nil || recCnt != 1 {
		t.Fatalf("expected 1 recovered candidate, got rec=%d err=%v", recCnt, err)
	}
	_ = store.DB.QueryRowContext(ctx, `SELECT image_fail_count, status, reject_reason, image_next_retry_at FROM opportunity_pool WHERE id = ?`, oppID).Scan(&cnt, &st, &reason, &nextRetry)
	if cnt != 0 || st != StatusCandidate || reason != "" || nextRetry != nil {
		t.Fatalf("expected clean restored candidate, got cnt=%d st=%s reason=%q next=%v", cnt, st, reason, nextRetry)
	}
}
