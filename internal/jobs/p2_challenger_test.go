package jobs

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func makeChallengerPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 100, G: 150, B: 200, A: 255})
		}
	}
	var fpathBuf strings.Builder
	_ = fpathBuf
	tmp := filepath.Join(t.TempDir(), "tmp.png")
	f, err := os.Create(tmp)
	if err != nil {
		t.Fatalf("create tmp png: %v", err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatalf("encode png: %v", err)
	}
	_ = f.Close()
	data, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatalf("read tmp png: %v", err)
	}
	return data
}

func TestP2Challenger_RunScheduledRelists_OCRBlockAndFailClosed(t *testing.T) {
	ctx := context.Background()

	t.Run("ocr_blocks_risky_image_without_publishing_or_unshelving", func(t *testing.T) {
		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()

		dataDir := t.TempDir()
		uploadsDir := filepath.Join(dataDir, "uploads")
		if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
			t.Fatalf("mkdir uploads: %v", err)
		}
		if err := os.WriteFile(filepath.Join(uploadsDir, "risky.png"), makeChallengerPNG(t), 0o644); err != nil {
			t.Fatalf("write risky.png: %v", err)
		}

		visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			b, _ := json.Marshal(map[string]any{
				"extracted_text":   "扫码加V: evil123",
				"has_qr_code":      true,
				"has_contact_info": true,
				"has_external_url": false,
				"has_watermark":    false,
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": string(b)}},
				},
			})
		}))
		defer visionSrv.Close()

		_ = store.SetSetting(ctx, "image_ocr_enabled", "true")
		_ = store.SetSetting(ctx, "image_ocr_base_url", visionSrv.URL+"/v1")
		_ = store.SetSetting(ctx, "image_ocr_api_key", "sk-ocr-sched")
		_ = store.SetSetting(ctx, "image_ocr_model", "gpt-4o-mini")

		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		pastStr := db.FormatUTCTime(nowUTC.Add(-5 * time.Minute))

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at) VALUES ('s-ocr', 'SOcr', 'unb=1', 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()
		res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, active, created_at, updated_at) VALUES ('SKU-OCR', 'OCR Prod', 29.9, 'stock', 1, ?, ?)`, nowStr, nowStr)
		prodID, _ := res.LastInsertId()

		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at)
			VALUES (?, ?, 'old-keep-online', 'Old Item', 29.9, 'online', ?, ?, ?)
		`, accID, prodID, nowStr, nowStr, nowStr)

		res, _ = store.DB.ExecContext(ctx, `
			INSERT INTO listings (product_id, account_id, title, description, price, quantity, category_id, image_paths, status, source_item_id, scheduled_at, created_at, updated_at)
			VALUES (?, ?, '定时洗白标题', '合规描述', 29.9, 1, 'cat-1', '["/uploads/risky.png"]', 'scheduled', 'old-keep-online', ?, ?, ?)
		`, prodID, accID, pastStr, nowStr, nowStr)
		listingID, _ := res.LastInsertId()

		origPub := publishItemFn
		origUnsh := unshelveItemFn
		origOCR := scanImageFileOrURLWithOCRFn
		defer func() {
			publishItemFn = origPub
			unshelveItemFn = origUnsh
			scanImageFileOrURLWithOCRFn = origOCR
		}()

		var pubCalls, unshCalls atomic.Int32
		publishItemFn = func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalls.Add(1)
			return &xianyu.PublishResult{Success: true, ItemID: "must-not-publish"}
		}
		unshelveItemFn = func(context.Context, string, string, *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			unshCalls.Add(1)
			return &xianyu.ItemMutationResult{Success: true}
		}
		scanImageFileOrURLWithOCRFn = func(c context.Context, st *db.Store, cfg compliance.ImageOCRConfig, root, p string) (compliance.ImageOCRResult, error) {
			cfg.HTTPClient = visionSrv.Client()
			return compliance.ScanImageFileOrURLWithOCR(c, st, cfg, root, p)
		}

		s := NewScheduler(&config.Settings{DataDir: dataDir}, store, nil, nil, xianyu.NewRiskGuard(time.Millisecond, nil), nil, nil)
		published := s.runScheduledRelists(ctx)
		if published != 0 {
			t.Fatalf("expected 0 published when OCR blocks, got %d", published)
		}
		if pubCalls.Load() != 0 || unshCalls.Load() != 0 {
			t.Fatalf("must NOT publish or unshelve when OCR blocks, pub=%d unsh=%d", pubCalls.Load(), unshCalls.Load())
		}

		var listStatus, lastErr string
		_ = store.DB.QueryRowContext(ctx, `SELECT status, last_error FROM listings WHERE id = ?`, listingID).Scan(&listStatus, &lastErr)
		if listStatus != "failed" || !strings.Contains(lastErr, "主图 OCR 合规拦截") {
			t.Fatalf("expected listing marked failed with OCR reason, got status=%q err=%q", listStatus, lastErr)
		}
		var oldStatus string
		_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'old-keep-online'`).Scan(&oldStatus)
		if oldStatus != "online" {
			t.Fatalf("expected old item to stay online, got %q", oldStatus)
		}
	})

	t.Run("ocr_enabled_without_config_fails_closed", func(t *testing.T) {
		store, err := db.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer store.Close()

		_ = store.SetSetting(ctx, "image_ocr_enabled", "true")
		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		pastStr := db.FormatUTCTime(nowUTC.Add(-5 * time.Minute))

		res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at) VALUES ('s-nocfg', 'SNocfg', 'unb=1', 1, ?, ?)`, nowStr, nowStr)
		accID, _ := res.LastInsertId()
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (account_id, item_id, title, price_cny, status, synced_at, created_at, updated_at)
			VALUES (?, 'old-nocfg', 'Old Item', 29.9, 'online', ?, ?, ?)
		`, accID, nowStr, nowStr, nowStr)
		res, _ = store.DB.ExecContext(ctx, `
			INSERT INTO listings (account_id, title, description, price, quantity, category_id, image_paths, status, source_item_id, scheduled_at, created_at, updated_at)
			VALUES (?, '定时洗白标题', '合规描述', 29.9, 1, 'cat-1', '["/uploads/a.png"]', 'scheduled', 'old-nocfg', ?, ?, ?)
		`, accID, pastStr, nowStr, nowStr)
		listingID, _ := res.LastInsertId()

		origPub := publishItemFn
		origUnsh := unshelveItemFn
		defer func() {
			publishItemFn = origPub
			unshelveItemFn = origUnsh
		}()
		var pubCalls, unshCalls atomic.Int32
		publishItemFn = func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalls.Add(1)
			return &xianyu.PublishResult{Success: true, ItemID: "must-not-publish"}
		}
		unshelveItemFn = func(context.Context, string, string, *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			unshCalls.Add(1)
			return &xianyu.ItemMutationResult{Success: true}
		}

		s := NewScheduler(&config.Settings{DataDir: t.TempDir()}, store, nil, nil, nil, nil, nil)
		published := s.runScheduledRelists(ctx)
		if published != 0 || pubCalls.Load() != 0 || unshCalls.Load() != 0 {
			t.Fatalf("expected fail-closed with 0 publish/unshelve, got pub=%d unsh=%d", pubCalls.Load(), unshCalls.Load())
		}
		var listStatus, lastErr string
		_ = store.DB.QueryRowContext(ctx, `SELECT status, last_error FROM listings WHERE id = ?`, listingID).Scan(&listStatus, &lastErr)
		if listStatus != "failed" || !strings.Contains(lastErr, "未配置") {
			t.Fatalf("expected failed status with unconfigured reason, got status=%q err=%q", listStatus, lastErr)
		}
	})
}
