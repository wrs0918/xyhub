package xianyu

import (
	"context"
	"encoding/json"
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

func newRelistMockVisionServer(t *testing.T, payload map[string]any) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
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

func countRelistTempFiles(dir string) int {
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

func TestExecuteZombieRelist_OCRBlockingAndFailClosed(t *testing.T) {
	t.Run("now_mode_ocr_blocks_without_publishing_or_unshelving", func(t *testing.T) {
		store := openRelistTestStore(t)
		tmpDir := t.TempDir()
		seedRelistFixtures(t, store, tmpDir)

		visionSrv, visionCalls := newRelistMockVisionServer(t, map[string]any{
			"extracted_text":   "扫码加V: test99",
			"has_qr_code":      true,
			"has_contact_info": true,
			"has_external_url": false,
			"has_watermark":    false,
		})

		var pubCalls, unshCalls atomic.Int32
		client := &http.Client{
			Transport: relistRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				u := r.URL.String()
				if strings.Contains(u, PersonalPublishAPI) {
					pubCalls.Add(1)
				}
				if strings.Contains(u, DownshelfAPI) || strings.Contains(u, BackendDownshelfAPI) {
					unshCalls.Add(1)
				}
				return makeJSONResponse(200, map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}}), nil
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
			ImageOCRConfig: &compliance.ImageOCRConfig{
				Enabled:    true,
				BaseURL:    visionSrv.URL + "/v1",
				APIKey:     "sk-ocr",
				Model:      "gpt-4o-mini",
				HTTPClient: visionSrv.Client(),
			},
		}, &MTOPOptions{HTTPClient: client})
		if err == nil || !strings.Contains(err.Error(), "主图 OCR 合规拦截") {
			t.Fatalf("expected OCR block error, got: %v", err)
		}
		if visionCalls.Load() != 1 || pubCalls.Load() != 0 || unshCalls.Load() != 0 {
			t.Fatalf("expected vision=1 pub=0 unsh=0, got vision=%d pub=%d unsh=%d", visionCalls.Load(), pubCalls.Load(), unshCalls.Load())
		}
		var oldStatus string
		_ = store.DB.QueryRow(`SELECT status FROM platform_items WHERE item_id = '9000111222'`).Scan(&oldStatus)
		if oldStatus != "online" {
			t.Fatalf("expected old item to remain online, got %q", oldStatus)
		}
		if n := countRelistTempFiles(filepath.Join(tmpDir, "uploads", "relist")); n != 0 {
			t.Fatalf("expected relist temp files cleaned up on OCR block, found %d", n)
		}
	})

	t.Run("now_mode_ocr_enabled_without_config_fails_closed", func(t *testing.T) {
		store := openRelistTestStore(t)
		tmpDir := t.TempDir()
		seedRelistFixtures(t, store, tmpDir)
		_ = store.SetSetting(context.Background(), "image_ocr_enabled", "true")

		var pubCalls, unshCalls atomic.Int32
		client := &http.Client{
			Transport: relistRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				u := r.URL.String()
				if strings.Contains(u, PersonalPublishAPI) {
					pubCalls.Add(1)
				}
				if strings.Contains(u, DownshelfAPI) || strings.Contains(u, BackendDownshelfAPI) {
					unshCalls.Add(1)
				}
				return makeJSONResponse(200, map[string]any{"ret": []string{"SUCCESS::ok"}, "data": map[string]any{}}), nil
			}),
		}

		_, err := ExecuteZombieRelist(context.Background(), store, nil, ZombieRelistExecuteReq{
			ItemID:       "9000111222",
			Title:        "专业云盘年卡权益 在线即发",
			Description:  "正规数字权益，拍下后站内交付。",
			PriceCNY:     29.9,
			RefreshImage: true,
			Mode:         "now",
			StaticRoot:   tmpDir,
		}, &MTOPOptions{HTTPClient: client})
		if err == nil || !strings.Contains(err.Error(), "未配置") {
			t.Fatalf("expected unconfigured OCR fail-closed error, got: %v", err)
		}
		if pubCalls.Load() != 0 || unshCalls.Load() != 0 {
			t.Fatalf("must not publish or unshelve when OCR unconfigured, pub=%d unsh=%d", pubCalls.Load(), unshCalls.Load())
		}
		if n := countRelistTempFiles(filepath.Join(tmpDir, "uploads", "relist")); n != 0 {
			t.Fatalf("expected relist temp files cleaned up, found %d", n)
		}
	})

	t.Run("schedule_peak_ocr_blocks_before_db_insert", func(t *testing.T) {
		store := openRelistTestStore(t)
		tmpDir := t.TempDir()
		seedRelistFixtures(t, store, tmpDir)

		visionSrv, visionCalls := newRelistMockVisionServer(t, map[string]any{
			"extracted_text":   "https://external-site.example.com",
			"has_qr_code":      false,
			"has_contact_info": false,
			"has_external_url": true,
			"has_watermark":    false,
		})

		_, err := ExecuteZombieRelist(context.Background(), store, nil, ZombieRelistExecuteReq{
			ItemID:       "9000111222",
			Title:        "专业云盘年卡权益 在线即发",
			Description:  "正规数字权益，拍下后站内交付。",
			PriceCNY:     29.9,
			RefreshImage: false,
			Mode:         "schedule_peak",
			PeakHourCST:  20,
			StaticRoot:   tmpDir,
			ImageOCRConfig: &compliance.ImageOCRConfig{
				Enabled:    true,
				BaseURL:    visionSrv.URL + "/v1",
				APIKey:     "sk-ocr",
				Model:      "gpt-4o-mini",
				HTTPClient: visionSrv.Client(),
			},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "主图 OCR 合规拦截") {
			t.Fatalf("expected OCR block error in schedule_peak, got: %v", err)
		}
		if visionCalls.Load() != 1 {
			t.Fatalf("expected 1 vision call, got %d", visionCalls.Load())
		}
		var listingCnt int
		_ = store.DB.QueryRow(`SELECT COUNT(*) FROM listings`).Scan(&listingCnt)
		if listingCnt != 0 {
			t.Fatalf("expected 0 scheduled listings inserted when OCR blocks, got %d", listingCnt)
		}
	})

	t.Run("now_mode_ocr_pass_succeeds_and_unshelves", func(t *testing.T) {
		store := openRelistTestStore(t)
		tmpDir := t.TempDir()
		seedRelistFixtures(t, store, tmpDir)

		visionSrv, visionCalls := newRelistMockVisionServer(t, map[string]any{
			"extracted_text":   "专业云盘年卡会员 站内交付",
			"has_qr_code":      false,
			"has_contact_info": false,
			"has_external_url": false,
			"has_watermark":    false,
		})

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
						"ret":  []string{"SUCCESS::调用成功"},
						"data": map[string]any{"itemId": "9000999777"},
					}), nil
				case strings.Contains(u, DownshelfAPI):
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
			ImageOCRConfig: &compliance.ImageOCRConfig{
				Enabled:    true,
				BaseURL:    visionSrv.URL + "/v1",
				APIKey:     "sk-ocr",
				Model:      "gpt-4o-mini",
				HTTPClient: visionSrv.Client(),
			},
		}, &MTOPOptions{HTTPClient: client})
		if err != nil {
			t.Fatalf("ExecuteZombieRelist now pass: %v", err)
		}
		if visionCalls.Load() != 1 || !res.Success || !res.OldUnshelved || res.NewItemID != "9000999777" {
			t.Fatalf("unexpected result: calls=%d res=%+v", visionCalls.Load(), res)
		}
	})
}

func TestRunAutoZombieRelistTick_RespectsOCRBlock(t *testing.T) {
	store := openRelistTestStore(t)
	ctx := context.Background()
	tmpDir := t.TempDir()
	acctID, _, _ := seedRelistFixtures(t, store, tmpDir)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "auto_zombie_relist_enabled", "true")

	// Backdate item created_at by 10 days so it qualifies as a 7-day zero-exposure zombie.
	nowUTC := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC) // 14:00 CST
	oldCreated := db.FormatUTCTime(nowUTC.Add(-10 * 24 * time.Hour))
	_, err := store.DB.ExecContext(ctx, `UPDATE platform_items SET created_at = ? WHERE account_id = ?`, oldCreated, acctID)
	if err != nil {
		t.Fatalf("backdate platform_item: %v", err)
	}

	visionSrv, visionCalls := newRelistMockVisionServer(t, map[string]any{
		"extracted_text":   "高速VPN破解版",
		"has_qr_code":      false,
		"has_contact_info": false,
		"has_external_url": false,
		"has_watermark":    false,
	})

	var pubCalls, unshCalls atomic.Int32
	rep, err := RunAutoZombieRelistTick(ctx, store, AutoZombieRelistOptions{
		NowFn:      func() time.Time { return nowUTC },
		StaticRoot: tmpDir,
		ImageOCRConfig: &compliance.ImageOCRConfig{
			Enabled:    true,
			BaseURL:    visionSrv.URL + "/v1",
			APIKey:     "sk-ocr",
			Model:      "gpt-4o-mini",
			HTTPClient: visionSrv.Client(),
		},
		PublishFn: func(context.Context, string, PublishInput, *MTOPOptions) *PublishResult {
			pubCalls.Add(1)
			return &PublishResult{Success: true, ItemID: "must-not-publish"}
		},
		UnshelveFn: func(context.Context, string, string, *MTOPOptions) *ItemMutationResult {
			unshCalls.Add(1)
			return &ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunAutoZombieRelistTick: %v", err)
	}
	if visionCalls.Load() != 1 || pubCalls.Load() != 0 || unshCalls.Load() != 0 || rep.Relisted != 0 {
		t.Fatalf("expected OCR to block auto zombie relist, got vision=%d pub=%d unsh=%d rep=%+v",
			visionCalls.Load(), pubCalls.Load(), unshCalls.Load(), rep)
	}
}
