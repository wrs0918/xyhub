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
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func newMockVisionServer(t *testing.T, payload map[string]any, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if status >= 400 {
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, "vision api error")
			return
		}
		b, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": string(b)}},
			},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func newMockImageGenServer(t *testing.T, imgBytes []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	b64 := base64.StdEncoding.EncodeToString(imgBytes)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/images/generations" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, b64)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func countFilesInDir(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cnt := 0
	for _, e := range entries {
		if !e.IsDir() {
			cnt++
		}
	}
	return cnt
}

func TestRunAutolistTick_PrePublishOCRBlockAndFailClosed(t *testing.T) {
	t.Run("ocr_blocks_qr_cleans_temp_files_and_no_orphan_rule", func(t *testing.T) {
		ctx := context.Background()
		store, _, supID := setupAutolistTestDB(t)
		nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cstZone).UTC()
		nowStr := db.FormatUTCTime(nowUTC)
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		_ = store.SetSetting(ctx, "autolist_enabled", "true")

		staticDir := t.TempDir()
		oppRes, _ := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url,
				category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				in_stock, compliance_status, score, status, created_at, updated_at
			) VALUES (?, 'sku-ocr-qr', 'Design Tool Pro', '正版权益', 'https://img.example.com/qr.png',
				'design_tool', 'safe', 6.0, 39.9, 25.0, 62.0, 1, 'pass', 85, 'candidate', ?, ?)
		`, supID, nowStr, nowStr)
		oppID, _ := oppRes.LastInsertId()

		visionSrv, visionCalls := newMockVisionServer(t, map[string]any{
			"extracted_text":   "扫码加微信",
			"has_qr_code":      true,
			"has_contact_info": true,
			"has_external_url": false,
			"has_watermark":    false,
		}, 200)

		publishCalled := false
		rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
			NowFn:          func() time.Time { return nowUTC },
			StaticRoot:     staticDir,
			GenerateCopyFn: fakeChineseCopy,
			ImageOCRConfig: &compliance.ImageOCRConfig{
				Enabled:    true,
				BaseURL:    visionSrv.URL + "/v1",
				APIKey:     "sk-ocr",
				Model:      "gpt-4o-mini",
				HTTPClient: visionSrv.Client(),
			},
			LoadImageFn: func(context.Context, string) ([]byte, string, error) {
				return makeTestPNG(t, 0), ".png", nil
			},
			ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
			PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
				publishCalled = true
				return &xianyu.PublishResult{Success: true, ItemID: "must-not-publish"}
			},
		})
		if err != nil {
			t.Fatalf("RunAutolistTick: %v", err)
		}
		if publishCalled {
			t.Fatalf("PublishFn must NEVER be called when OCR blocks main image")
		}
		if visionCalls.Load() != 1 || rep.Rejected != 1 || rep.Published != 0 {
			t.Fatalf("expected 1 vision call, rejected=1, published=0; got calls=%d rep=%+v", visionCalls.Load(), rep)
		}

		var st, rejectReason string
		_ = store.DB.QueryRowContext(ctx, `SELECT status, reject_reason FROM opportunity_pool WHERE id = ?`, oppID).Scan(&st, &rejectReason)
		if st != StatusRejected || !strings.Contains(rejectReason, "主图OCR合规拦截") {
			t.Fatalf("unexpected opp status=%q reject_reason=%q", st, rejectReason)
		}

		var activeRules int
		_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM products WHERE active = 1`).Scan(&activeRules)
		if activeRules != 0 {
			t.Fatalf("expected 0 active orphan product rules, got %d", activeRules)
		}

		if n := countFilesInDir(filepath.Join(staticDir, "uploads", "autolist")); n != 0 {
			t.Fatalf("expected staged autolist temp files deleted, found %d", n)
		}
	})

	t.Run("ocr_enabled_without_config_fails_closed", func(t *testing.T) {
		ctx := context.Background()
		store, _, supID := setupAutolistTestDB(t)
		nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cstZone).UTC()
		nowStr := db.FormatUTCTime(nowUTC)
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		_ = store.SetSetting(ctx, "autolist_enabled", "true")
		_ = store.SetSetting(ctx, "image_ocr_enabled", "true")

		staticDir := t.TempDir()
		oppRes, _ := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url,
				category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				in_stock, compliance_status, score, status, created_at, updated_at
			) VALUES (?, 'sku-ocr-nocfg', 'Design Tool Pro', '正版权益', 'https://img.example.com/ok.png',
				'design_tool', 'safe', 6.0, 39.9, 25.0, 62.0, 1, 'pass', 85, 'candidate', ?, ?)
		`, supID, nowStr, nowStr)
		oppID, _ := oppRes.LastInsertId()

		publishCalled := false
		rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
			NowFn:          func() time.Time { return nowUTC },
			StaticRoot:     staticDir,
			GenerateCopyFn: fakeChineseCopy,
			LoadImageFn: func(context.Context, string) ([]byte, string, error) {
				return makeTestPNG(t, 0), ".png", nil
			},
			ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
			PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
				publishCalled = true
				return &xianyu.PublishResult{Success: true, ItemID: "must-not-publish"}
			},
		})
		if err != nil {
			t.Fatalf("RunAutolistTick: %v", err)
		}
		if publishCalled || rep.Rejected != 1 || rep.Published != 0 {
			t.Fatalf("expected fail-closed reject without publish, got publishCalled=%v rep=%+v", publishCalled, rep)
		}
		var st string
		_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE id = ?`, oppID).Scan(&st)
		if st != StatusRejected {
			t.Fatalf("expected status=rejected, got %q", st)
		}
	})
}

func TestRunAutolistTick_AIImageGenFallbackAndOCRRules(t *testing.T) {
	t.Run("ai_fallback_clean_with_rule_a_ocr_publishes", func(t *testing.T) {
		ctx := context.Background()
		store, _, supID := setupAutolistTestDB(t)
		nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cstZone).UTC()
		nowStr := db.FormatUTCTime(nowUTC)
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		_ = store.SetSetting(ctx, "autolist_enabled", "true")
		_ = store.SetSetting(ctx, "autolist_ai_image_fallback_enabled", "true")

		staticDir := t.TempDir()
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url,
				category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				in_stock, compliance_status, score, status, created_at, updated_at
			) VALUES (?, 'sku-aigen-ok', 'Notion AI Workspace', '正版权益', '',
				'efficiency', 'safe', 6.0, 39.9, 25.0, 62.0, 1, 'pass', 90, 'candidate', ?, ?)
		`, supID, nowStr, nowStr)

		imgSrv, imgCalls := newMockImageGenServer(t, makeTestPNG(t, 2))
		visionSrv, visionCalls := newMockVisionServer(t, map[string]any{
			"extracted_text":   "效率工具权益",
			"has_qr_code":      false,
			"has_contact_info": false,
			"has_external_url": false,
			"has_watermark":    false,
		}, 200)

		var publishedImgs []string
		rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
			NowFn:          func() time.Time { return nowUTC },
			JitterFn:       func(time.Duration) time.Duration { return 0 },
			StaticRoot:     staticDir,
			GenerateCopyFn: fakeChineseCopy,
			ImageGenConfig: &ImageGenConfig{
				BaseURL:    imgSrv.URL + "/v1",
				APIKey:     "sk-img",
				Model:      "flux",
				HTTPClient: imgSrv.Client(),
			},
			ImageOCRConfig: &compliance.ImageOCRConfig{
				Enabled:    true,
				BaseURL:    visionSrv.URL + "/v1",
				APIKey:     "sk-ocr",
				Model:      "gpt-4o-mini",
				HTTPClient: visionSrv.Client(),
			},
			ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
			PublishFn: func(_ context.Context, _ string, input xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
				publishedImgs = input.ImagePaths
				return &xianyu.PublishResult{Success: true, ItemID: "item-aigen-1"}
			},
		})
		if err != nil {
			t.Fatalf("RunAutolistTick: %v", err)
		}
		if rep.Published != 1 || imgCalls.Load() != 1 || visionCalls.Load() != 1 {
			t.Fatalf("expected published=1 imgCalls=1 visionCalls=1, got rep=%+v img=%d vis=%d", rep, imgCalls.Load(), visionCalls.Load())
		}
		if len(publishedImgs) != 1 || !strings.HasPrefix(publishedImgs[0], "/uploads/autolist/") {
			t.Fatalf("expected staged autolist image path, got %v", publishedImgs)
		}
		if n := countFilesInDir(filepath.Join(staticDir, "uploads", "growth")); n != 0 {
			t.Fatalf("expected intermediate growth image cleaned up, found %d", n)
		}
	})

	t.Run("ai_fallback_rule_b_explicit_ocr_blocks_risky_generated_image", func(t *testing.T) {
		ctx := context.Background()
		store, _, supID := setupAutolistTestDB(t)
		nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cstZone).UTC()
		nowStr := db.FormatUTCTime(nowUTC)
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		_ = store.SetSetting(ctx, "autolist_enabled", "true")
		// image_ocr_enabled is FALSE, but explicit OCR config is set (Rule B).
		_ = store.SetSetting(ctx, "image_ocr_enabled", "false")
		_ = store.SetSetting(ctx, "image_ocr_model", "gpt-4o-vision")

		staticDir := t.TempDir()
		oppRes, _ := store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url,
				category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				in_stock, compliance_status, score, status, created_at, updated_at
			) VALUES (?, 'sku-aigen-ruleb', 'Design Fallback', '正版权益', 'https://img.example.com/down.png',
				'design_tool', 'safe', 6.0, 39.9, 25.0, 62.0, 1, 'pass', 90, 'candidate', ?, ?)
		`, supID, nowStr, nowStr)
		oppID, _ := oppRes.LastInsertId()

		_ = store.SetSetting(ctx, "image_ocr_base_url", "") // will use injected HTTPClient + BaseURL via DB or AIConfig
		visionSrv, visionCalls := newMockVisionServer(t, map[string]any{
			"extracted_text":   "https://phishing.example.com",
			"has_qr_code":      false,
			"has_contact_info": false,
			"has_external_url": true,
			"has_watermark":    false,
		}, 200)
		_ = store.SetSetting(ctx, "image_ocr_base_url", visionSrv.URL+"/v1")
		_ = store.SetSetting(ctx, "image_ocr_api_key", "sk-ocr-explicit")
		ocrCfg := compliance.LoadImageOCRConfig(ctx, store, compliance.ImageOCRFallbackAI{HTTPClient: visionSrv.Client()})
		if ocrCfg.Enabled || !ocrCfg.HasExplicitConfig() || !ocrCfg.IsConfigured() {
			t.Fatalf("expected Rule B config (Enabled=false, HasExplicitConfig=true, IsConfigured=true), got %+v", ocrCfg)
		}

		imgSrv, _ := newMockImageGenServer(t, makeTestPNG(t, 2))
		publishCalled := false
		rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
			NowFn:          func() time.Time { return nowUTC },
			StaticRoot:     staticDir,
			GenerateCopyFn: fakeChineseCopy,
			LoadImageFn: func(context.Context, string) ([]byte, string, error) {
				return nil, "", errors.New("upstream image 404")
			},
			ImageGenConfig: &ImageGenConfig{
				BaseURL:    imgSrv.URL + "/v1",
				APIKey:     "sk-img",
				Model:      "flux",
				HTTPClient: imgSrv.Client(),
			},
			ImageOCRConfig:        &ocrCfg,
			ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
			PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
				publishCalled = true
				return &xianyu.PublishResult{Success: true, ItemID: "must-not-publish"}
			},
		})
		if err != nil {
			t.Fatalf("RunAutolistTick: %v", err)
		}
		if publishCalled || visionCalls.Load() != 1 || rep.Rejected != 1 {
			t.Fatalf("expected Rule B OCR block, got publishCalled=%v visionCalls=%d rep=%+v", publishCalled, visionCalls.Load(), rep)
		}
		var st string
		_ = store.DB.QueryRowContext(ctx, `SELECT status FROM opportunity_pool WHERE id = ?`, oppID).Scan(&st)
		if st != StatusRejected {
			t.Fatalf("expected status=rejected, got %q", st)
		}
		if n := countFilesInDir(filepath.Join(staticDir, "uploads", "growth")); n != 0 {
			t.Fatalf("expected generated growth image cleaned up on Rule B block, found %d", n)
		}
	})

	t.Run("ai_fallback_rule_b_no_explicit_ocr_config_skips_text_only_ai", func(t *testing.T) {
		ctx := context.Background()
		store, _, supID := setupAutolistTestDB(t)
		nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cstZone).UTC()
		nowStr := db.FormatUTCTime(nowUTC)
		_ = store.SetSetting(ctx, "automation_enabled", "true")
		_ = store.SetSetting(ctx, "autolist_enabled", "true")
		_ = store.SetSetting(ctx, "image_ocr_enabled", "false")
		// Generic text-only AI settings (NOT explicit image_ocr_model/base_url)
		_ = store.SetSetting(ctx, "ai_base_url", "https://text-only.example.com/v1")
		_ = store.SetSetting(ctx, "ai_api_key", "sk-text")
		_ = store.SetSetting(ctx, "ai_model", "deepseek-chat")

		staticDir := t.TempDir()
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO opportunity_pool (
				supplier_id, upstream_sku, title, description, image_url,
				category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
				in_stock, compliance_status, score, status, created_at, updated_at
			) VALUES (?, 'sku-aigen-noocr', 'Design No OCR', '正版权益', '',
				'design_tool', 'safe', 6.0, 39.9, 25.0, 62.0, 1, 'pass', 90, 'candidate', ?, ?)
		`, supID, nowStr, nowStr)

		imgSrv, _ := newMockImageGenServer(t, makeTestPNG(t, 2))
		rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
			NowFn:          func() time.Time { return nowUTC },
			JitterFn:       func(time.Duration) time.Duration { return 0 },
			StaticRoot:     staticDir,
			GenerateCopyFn: fakeChineseCopy,
			ImageGenConfig: &ImageGenConfig{
				BaseURL:    imgSrv.URL + "/v1",
				APIKey:     "sk-img",
				Model:      "flux",
				HTTPClient: imgSrv.Client(),
			},
			ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
			PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
				return &xianyu.PublishResult{Success: true, ItemID: "item-no-ocr-1"}
			},
		})
		if err != nil {
			t.Fatalf("RunAutolistTick: %v", err)
		}
		if rep.Published != 1 {
			t.Fatalf("expected published=1 without calling text-only AI for OCR, got %+v", rep)
		}
	})
}

func TestGrowthOptimizer_OCRGatesCoverImageMutation(t *testing.T) {
	store := openGrowthTestStore(t)
	ctx := context.Background()
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")

	staticRoot := t.TempDir()
	now := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	createdAt := now.Add(-10 * 24 * time.Hour)
	oldEdit := now.Add(-8 * 24 * time.Hour)

	accID, prodID := seedGrowthAccountAndItem(t, store, "unb=growthocr", "item-gocr", "设计工具会员月卡", "原描述比较简单", 3, 0, createdAt, &oldEdit)

	// Seed preset template with a local cover image that Vision OCR will flag as having a watermark/QR.
	presetDir := filepath.Join(staticRoot, "uploads", "autolist")
	_ = os.MkdirAll(presetDir, 0o755)
	_ = os.WriteFile(filepath.Join(presetDir, "p0.png"), makeTestPNG(t, 1), 0o644)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, quantity, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, '预设模板', '预设详情', 19.9, 1, '["/uploads/autolist/p0.png"]', 'preset', 1, ?, ?)
	`, prodID, accID, db.FormatUTCTime(createdAt), db.FormatUTCTime(createdAt))

	visionSrv, visionCalls := newMockVisionServer(t, map[string]any{
		"extracted_text":   "加V: mywechat99",
		"has_qr_code":      false,
		"has_contact_info": true,
		"has_external_url": false,
		"has_watermark":    true,
	}, 200)

	var gotEditParams *xianyu.ItemEditParams
	rep, err := RunGrowthExperimentsTick(ctx, store, GrowthOptimizerOptions{
		NowFn:      func() time.Time { return now },
		StaticRoot: staticRoot,
		ImageOCRConfig: &compliance.ImageOCRConfig{
			Enabled:    true,
			BaseURL:    visionSrv.URL + "/v1",
			APIKey:     "sk-ocr",
			Model:      "gpt-4o-mini",
			HTTPClient: visionSrv.Client(),
		},
		GetDetailFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemDetailResult {
			return &xianyu.ItemDetailResult{
				Success: true,
				Item: &xianyu.SellerItem{
					ItemID:    itemID,
					Title:     "设计工具会员月卡",
					ImageURLs: []string{"https://img.example.com/orig.png"},
				},
			}
		},
		LoadImageFn: func(ctx context.Context, rawURL string) ([]byte, string, error) {
			return makeTestPNG(t, 0), ".png", nil
		},
		EditItemFn: func(ctx context.Context, cookie, itemID string, params *xianyu.ItemEditParams, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			gotEditParams = params
			return &xianyu.ItemMutationResult{Success: true, Message: "ok"}
		},
	})
	if err != nil {
		t.Fatalf("RunGrowthExperimentsTick: %v", err)
	}
	if visionCalls.Load() != 1 || rep.Started != 1 {
		t.Fatalf("expected 1 vision call and copy-only started=1, got calls=%d rep=%+v", visionCalls.Load(), rep)
	}
	if gotEditParams == nil || gotEditParams.ImagePaths != nil {
		t.Fatalf("expected image mutation skipped (ImagePaths == nil) when OCR blocked cover, got %+v", gotEditParams)
	}
	if n := countFilesInDir(filepath.Join(staticRoot, "uploads", "growth")); n != 0 {
		t.Fatalf("expected blocked staged growth cover file deleted, found %d", n)
	}
	exps, _ := ListGrowthExperiments(ctx, store, "running", 10)
	var snap growthBeforeSnapshot
	_ = json.Unmarshal([]byte(exps[0].BeforeSnapshotJSON), &snap)
	if snap.ImageAltered {
		t.Fatalf("expected ImageAltered=false when OCR blocked cover image")
	}
}
