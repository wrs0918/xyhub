package xianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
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
)

func makeSyntheticImage(t *testing.T, w, h int, asPNG bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 2) % 256),
				G: uint8((y * 2) % 256),
				B: uint8(((x + y) * 3) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if asPNG {
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("encode png: %v", err)
		}
	} else {
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			t.Fatalf("encode jpeg: %v", err)
		}
	}
	return buf.Bytes()
}

func openRelistTestStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedRelistFixtures(t *testing.T, store *db.Store, staticRoot string) (acctDBID, prodID int64, imgRelPath string) {
	t.Helper()
	ctx := context.Background()
	now := db.FormatUTCTime(db.NowUTC())

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, cookie_status, created_at, updated_at)
		VALUES ('2200112233', '测试店铺', '_m_h5_tk=tok123_1700000000000; unb=2200112233; cookie2=abc', 'personal', 1, 'valid', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	acctDBID, _ = res.LastInsertId()

	pRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, description, default_price_cny, delivery_mode, created_at, updated_at)
		VALUES ('SKU-ZOMBIE-1', '专业云盘年卡会员', '正规权益，拍下快速交付', 29.9, 'stock', ?, ?)
	`, now, now)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ = pRes.LastInsertId()

	imgDir := filepath.Join(staticRoot, "uploads")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	imgBytes := makeSyntheticImage(t, 120, 120, false)
	if err := os.WriteFile(filepath.Join(imgDir, "orig.jpg"), imgBytes, 0o644); err != nil {
		t.Fatalf("write orig.jpg: %v", err)
	}
	imgRelPath = "/uploads/orig.jpg"
	imgJSON, _ := json.Marshal([]string{imgRelPath})

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (
			account_id, product_id, item_id, title, description, price_cny, quantity,
			status, category_id, image_urls_json, synced_at, created_at, updated_at
		) VALUES (?, ?, '9000111222', '【自动秒发】专业云盘年卡会员稳定好用', '正规数字权益，拍下后站内发货。', 29.9, 1, 'online', '50025461', ?, ?, ?, ?)
	`, acctDBID, prodID, string(imgJSON), now, now, now)
	if err != nil {
		t.Fatalf("insert platform_item: %v", err)
	}
	return acctDBID, prodID, imgRelPath
}

func TestPhase2MigrationsIdempotent(t *testing.T) {
	store := openRelistTestStore(t)
	ctx := context.Background()

	// Call again to confirm idempotency.
	if err := db.EnsurePhase2Migrations(ctx, store.DB); err != nil {
		t.Fatalf("second EnsurePhase2Migrations failed: %v", err)
	}

	checks := map[string][]string{
		"products":       {"oos_strategy", "oos_hike_price_cny"},
		"platform_items": {"oos_protected", "pre_oos_price_cny", "oos_protected_at"},
		"orders":         {"nudge_sent_at"},
		"listings":       {"source_item_id"},
	}
	for table, cols := range checks {
		rows, err := store.DB.QueryContext(ctx, "PRAGMA table_info("+table+")")
		if err != nil {
			t.Fatalf("PRAGMA table_info(%s): %v", table, err)
		}
		found := map[string]bool{}
		for rows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dflt any
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				t.Fatalf("scan pragma: %v", err)
			}
			found[name] = true
		}
		rows.Close()
		for _, c := range cols {
			if !found[c] {
				t.Errorf("expected column %s.%s to exist", table, c)
			}
		}
	}
}

func TestRefreshImageBytesForRelist_JPEGAndPNG(t *testing.T) {
	for _, tc := range []struct {
		name    string
		w, h    int
		asPNG   bool
		ext     string
		wantExt string
	}{
		{"jpeg_128", 128, 128, false, ".jpg", ".jpg"},
		{"png_128", 128, 128, true, ".png", ".png"},
		{"small_32", 32, 32, true, ".png", ".png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := makeSyntheticImage(t, tc.w, tc.h, tc.asPNG)
			ref, newExt, oldHash, newHash, err := RefreshImageBytesForRelist(orig, tc.ext)
			if err != nil {
				t.Fatalf("RefreshImageBytesForRelist: %v", err)
			}
			if newExt != tc.wantExt {
				t.Errorf("newExt=%q want %q", newExt, tc.wantExt)
			}
			if oldHash == "" || newHash == "" || oldHash == newHash {
				t.Errorf("expected distinct sha256 hashes, got old=%q new=%q", oldHash, newHash)
			}
			decoded, _, err := image.Decode(bytes.NewReader(ref))
			if err != nil {
				t.Fatalf("decode refreshed image: %v", err)
			}
			b := decoded.Bounds()
			if tc.w >= 64 && (b.Dx() >= tc.w || b.Dy() >= tc.h) {
				t.Errorf("expected inset crop for %dx%d, got %dx%d", tc.w, tc.h, b.Dx(), b.Dy())
			}
			if tc.w < 64 && (b.Dx() != tc.w || b.Dy() != tc.h) {
				t.Errorf("expected no crop for small %dx%d, got %dx%d", tc.w, tc.h, b.Dx(), b.Dy())
			}
		})
	}
}

func TestPreviewZombieRelist_FallbackNoAI(t *testing.T) {
	store := openRelistTestStore(t)
	tmpDir := t.TempDir()
	seedRelistFixtures(t, store, tmpDir)

	prev, err := PreviewZombieRelist(context.Background(), store, AIConfig{}, ZombieRelistPreviewReq{
		ItemID: "9000111222",
	}, nil)
	if err != nil {
		t.Fatalf("PreviewZombieRelist: %v", err)
	}
	if prev.UsedAI {
		t.Errorf("expected UsedAI=false when AI unconfigured")
	}
	if prev.RewriteSource != "seo_template" {
		t.Errorf("RewriteSource=%q want seo_template", prev.RewriteSource)
	}
	if len([]rune(prev.NewTitle)) > 30 {
		t.Errorf("NewTitle exceeds 30 runes: %d (%q)", len([]rune(prev.NewTitle)), prev.NewTitle)
	}
	if strings.HasPrefix(prev.NewTitle, "【自动秒发】") {
		t.Errorf("expected prefix rotation away from existing 【自动秒发】, got %q", prev.NewTitle)
	}
	if prev.ImageCount != 1 {
		t.Errorf("ImageCount=%d want 1", prev.ImageCount)
	}
	if prev.ComplianceVerdict == "" {
		t.Errorf("expected non-empty ComplianceVerdict")
	}
}

func TestPreviewZombieRelist_WithAI(t *testing.T) {
	store := openRelistTestStore(t)
	tmpDir := t.TempDir()
	seedRelistFixtures(t, store, tmpDir)

	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"content": `{"title":"专业云盘年卡权益 快速交付 稳定可用","description":"• 正规云盘年卡权益\n• 拍下后站内快速交付\n• 全程平台担保交易"}`,
					},
				},
			},
		})
	}))
	defer aiSrv.Close()

	aiCfg := AIConfig{
		BaseURL:    aiSrv.URL,
		APIKey:     "test-key",
		Model:      "gpt-4o-mini",
		HTTPClient: aiSrv.Client(),
	}
	prev, err := PreviewZombieRelist(context.Background(), store, aiCfg, ZombieRelistPreviewReq{
		ItemID:      "9000111222",
		NewPriceCNY: 31.5,
	}, nil)
	if err != nil {
		t.Fatalf("PreviewZombieRelist with AI: %v", err)
	}
	if !prev.UsedAI || prev.RewriteSource != "ai" {
		t.Errorf("expected UsedAI=true RewriteSource=ai, got %v %q", prev.UsedAI, prev.RewriteSource)
	}
	if prev.NewPriceCNY != 31.5 {
		t.Errorf("NewPriceCNY=%v want 31.5", prev.NewPriceCNY)
	}
	if prev.ComplianceVerdict != compliance.VerdictPass {
		t.Errorf("ComplianceVerdict=%q want pass (warnings=%v)", prev.ComplianceVerdict, prev.ComplianceWarnings)
	}
}

func TestExecuteZombieRelist_ComplianceBlock(t *testing.T) {
	store := openRelistTestStore(t)
	tmpDir := t.TempDir()
	seedRelistFixtures(t, store, tmpDir)

	_, err := ExecuteZombieRelist(context.Background(), store, nil, ZombieRelistExecuteReq{
		ItemID:       "9000111222",
		Title:        "加微信扫码优惠",
		Description:  "站外私聊发货",
		PriceCNY:     29.9,
		RefreshImage: true,
		Mode:         "schedule_peak",
		StaticRoot:   tmpDir,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "合规拦截") {
		t.Fatalf("expected compliance block error, got: %v", err)
	}
}

func TestExecuteZombieRelist_SchedulePeak(t *testing.T) {
	store := openRelistTestStore(t)
	tmpDir := t.TempDir()
	seedRelistFixtures(t, store, tmpDir)

	res, err := ExecuteZombieRelist(context.Background(), store, nil, ZombieRelistExecuteReq{
		ItemID:       "9000111222",
		Title:        "专业云盘年卡权益 在线即发",
		Description:  "正规数字权益，拍下后站内交付。",
		PriceCNY:     28.8,
		RefreshImage: true,
		Mode:         "schedule_peak",
		PeakHourCST:  20,
		StaticRoot:   tmpDir,
	}, nil)
	if err != nil {
		t.Fatalf("ExecuteZombieRelist schedule_peak: %v", err)
	}
	if !res.Success || res.Mode != "schedule_peak" || res.ListingID <= 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.OldUnshelved {
		t.Errorf("schedule_peak must never unshelve old item")
	}
	if res.ImagesRefreshed != 1 || len(res.OriginalHashes) != 1 || len(res.RefreshedHashes) != 1 || res.OriginalHashes[0] == res.RefreshedHashes[0] {
		t.Errorf("expected 1 refreshed image with distinct hash, got %+v", res)
	}

	var status, srcItemID, schedAt, imgPaths string
	if err := store.DB.QueryRow(`SELECT status, source_item_id, scheduled_at, image_paths FROM listings WHERE id = ?`, res.ListingID).
		Scan(&status, &srcItemID, &schedAt, &imgPaths); err != nil {
		t.Fatalf("query listing: %v", err)
	}
	if status != "scheduled" || srcItemID != "9000111222" {
		t.Errorf("listing status=%q source_item_id=%q", status, srcItemID)
	}
	parsedSched, err := db.ParseUTCTime(schedAt)
	if err != nil {
		t.Fatalf("parse scheduled_at %q: %v", schedAt, err)
	}
	cst := time.FixedZone("CST", 8*3600)
	if parsedSched.In(cst).Hour() != 20 {
		t.Errorf("expected scheduled hour 20 CST, got %v", parsedSched.In(cst))
	}
	if !strings.Contains(imgPaths, "/uploads/relist/") {
		t.Errorf("expected refreshed image path in listings.image_paths, got %q", imgPaths)
	}
}

type relistRoundTripFunc func(*http.Request) (*http.Response, error)

func (f relistRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func makeJSONResponse(status int, body any) *http.Response {
	b, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func TestExecuteZombieRelist_Now_AtomicSafety(t *testing.T) {
	t.Run("publish_fails_never_unshelves", func(t *testing.T) {
		store := openRelistTestStore(t)
		tmpDir := t.TempDir()
		seedRelistFixtures(t, store, tmpDir)

		var downshelfCalls atomic.Int32
		client := &http.Client{
			Transport: relistRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				u := r.URL.String()
				switch {
				case strings.Contains(u, "stream-upload.goofish.com"):
					return makeJSONResponse(200, map[string]any{
						"success": true,
						"object":  map[string]any{"url": "https://img.alicdn.com/new.jpg", "pix": "116x116"},
					}), nil
				case strings.Contains(u, CategoryRecommendAPI):
					return makeJSONResponse(200, map[string]any{
						"ret":  []string{"SUCCESS::调用成功"},
						"data": map[string]any{"catId": "50025461", "catName": "虚拟商品"},
					}), nil
				case strings.Contains(u, PersonalPublishAPI):
					return makeJSONResponse(200, map[string]any{
						"ret":  []string{"FAIL_BIZ::模拟发布失败"},
						"data": map[string]any{},
					}), nil
				case strings.Contains(u, DownshelfAPI), strings.Contains(u, BackendDownshelfAPI):
					downshelfCalls.Add(1)
					return makeJSONResponse(200, map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}}), nil
				default:
					return makeJSONResponse(200, map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}}), nil
				}
			}),
		}

		guard := NewRiskGuard(time.Millisecond, nil)
		_, err := ExecuteZombieRelist(context.Background(), store, guard, ZombieRelistExecuteReq{
			ItemID:       "9000111222",
			Title:        "专业云盘年卡权益 在线即发",
			Description:  "正规数字权益，拍下后站内交付。",
			PriceCNY:     29.9,
			RefreshImage: true,
			Mode:         "now",
			StaticRoot:   tmpDir,
		}, &MTOPOptions{HTTPClient: client})
		if err == nil {
			t.Fatalf("expected error when publish fails")
		}
		if downshelfCalls.Load() != 0 {
			t.Fatalf("atomic safety violated: UnshelveItem called %d times after publish failure", downshelfCalls.Load())
		}
		var oldStatus string
		_ = store.DB.QueryRow(`SELECT status FROM platform_items WHERE item_id = '9000111222'`).Scan(&oldStatus)
		if oldStatus != "online" {
			t.Errorf("expected old item to remain online, got %q", oldStatus)
		}
	})

	t.Run("publish_succeeds_then_unshelves_and_binds_product", func(t *testing.T) {
		store := openRelistTestStore(t)
		tmpDir := t.TempDir()
		_, prodID, _ := seedRelistFixtures(t, store, tmpDir)

		var publishSeen atomic.Bool
		var downshelfAfterPublish atomic.Bool
		client := &http.Client{
			Transport: relistRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				u := r.URL.String()
				switch {
				case strings.Contains(u, "stream-upload.goofish.com"):
					return makeJSONResponse(200, map[string]any{
						"success": true,
						"object":  map[string]any{"url": "https://img.alicdn.com/new.jpg", "pix": "116x116"},
					}), nil
				case strings.Contains(u, CategoryRecommendAPI):
					return makeJSONResponse(200, map[string]any{
						"ret":  []string{"SUCCESS::调用成功"},
						"data": map[string]any{"catId": "50025461", "catName": "虚拟商品"},
					}), nil
				case strings.Contains(u, PersonalPublishAPI):
					publishSeen.Store(true)
					return makeJSONResponse(200, map[string]any{
						"ret":  []string{"SUCCESS::调用成功"},
						"data": map[string]any{"itemId": "9000999888"},
					}), nil
				case strings.Contains(u, DownshelfAPI):
					if publishSeen.Load() {
						downshelfAfterPublish.Store(true)
					}
					return makeJSONResponse(200, map[string]any{
						"ret":  []string{"SUCCESS::调用成功"},
						"data": map[string]any{},
					}), nil
				default:
					return makeJSONResponse(200, map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}}), nil
				}
			}),
		}

		guard := NewRiskGuard(time.Millisecond, nil)
		res, err := ExecuteZombieRelist(context.Background(), store, guard, ZombieRelistExecuteReq{
			ItemID:       "9000111222",
			Title:        "专业云盘年卡权益 在线即发",
			Description:  "正规数字权益，拍下后站内交付。",
			PriceCNY:     29.9,
			RefreshImage: true,
			Mode:         "now",
			StaticRoot:   tmpDir,
		}, &MTOPOptions{HTTPClient: client})
		if err != nil {
			t.Fatalf("ExecuteZombieRelist now: %v", err)
		}
		if !res.Success || res.NewItemID != "9000999888" || !res.OldUnshelved {
			t.Fatalf("unexpected result: %+v", res)
		}
		if !downshelfAfterPublish.Load() {
			t.Errorf("expected UnshelveItem to be called AFTER PublishItem")
		}

		var oldStatus, relistedID string
		if err := store.DB.QueryRow(`SELECT status, relisted_item_id FROM platform_items WHERE item_id = '9000111222'`).Scan(&oldStatus, &relistedID); err != nil {
			t.Fatalf("query old item: %v", err)
		}
		if oldStatus != "offline" || relistedID != "9000999888" {
			t.Errorf("old item status=%q relisted_item_id=%q", oldStatus, relistedID)
		}

		var newProdID int64
		var newStatus string
		if err := store.DB.QueryRow(`SELECT COALESCE(product_id, 0), status FROM platform_items WHERE item_id = '9000999888'`).Scan(&newProdID, &newStatus); err != nil {
			t.Fatalf("query new item: %v", err)
		}
		if newProdID != prodID || newStatus != "online" {
			t.Errorf("new item product_id=%d (want %d) status=%q", newProdID, prodID, newStatus)
		}
	})
}
