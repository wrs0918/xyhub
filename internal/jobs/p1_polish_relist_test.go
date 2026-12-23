package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type m2RoundTripFunc func(*http.Request) (*http.Response, error)

func (f m2RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func m2JSONResp(status int, body any) *http.Response {
	b, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func makeM2TestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 3) % 256),
				G: uint8((y * 5) % 256),
				B: uint8(((x + y) * 7) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestComputeHourlyHeatmap_AndRecommendedPolishHours(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cst := time.FixedZone("CST", 8*3600)
	nowUTC := time.Date(2026, 12, 20, 12, 0, 0, 0, cst).UTC()

	// Empty DB -> 24 zero buckets + default [9, 13, 20].
	buckets, rec := xianyu.ComputeHourlyHeatmap(ctx, store.Reader(), nowUTC)
	if len(buckets) != 24 {
		t.Fatalf("expected 24 buckets, got %d", len(buckets))
	}
	if !reflect.DeepEqual(rec, []int{9, 13, 20}) {
		t.Fatalf("expected default recommended hours [9 13 20], got %v", rec)
	}

	nowStr := db.FormatUTCTime(nowUTC)
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('acc-hm', 'HeatShop', 'unb=1', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Seed recent (within 30d) consults at 14:xx CST (4) and 21:xx CST (2).
	ts14 := db.FormatUTCTime(time.Date(2026, 12, 19, 14, 15, 0, 0, cst).UTC())
	ts21 := db.FormatUTCTime(time.Date(2026, 12, 19, 21, 30, 0, 0, cst).UTC())
	ts08 := db.FormatUTCTime(time.Date(2026, 12, 19, 8, 10, 0, 0, cst).UTC())
	tsOld := db.FormatUTCTime(nowUTC.Add(-40 * 24 * time.Hour))

	for i := 0; i < 4; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, last_message_at, created_at, updated_at)
			VALUES (?, ?, 'seller', ?, ?, ?, ?)
		`, accID, fmt.Sprintf("c14-%d", i), fmt.Sprintf("b14-%d", i), ts14, ts14, ts14)
	}
	for i := 0; i < 2; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, last_message_at, created_at, updated_at)
			VALUES (?, ?, 'seller', ?, ?, ?, ?)
		`, accID, fmt.Sprintf("c21-%d", i), fmt.Sprintf("b21-%d", i), ts21, ts21, ts21)
	}
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, last_message_at, created_at, updated_at)
		VALUES (?, 'c08-0', 'seller', 'b08-0', ?, ?, ?)
	`, accID, ts08, ts08, ts08)
	// > 30d old conversation must be excluded.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, last_message_at, created_at, updated_at)
		VALUES (?, 'c-old', 'seller', 'b-old', ?, ?, ?)
	`, accID, tsOld, tsOld, tsOld)

	// Seed paid non-history orders at 21:xx CST (3 orders -> score 9 + 2 = 11),
	// 10:xx CST (1 order -> score 3), plus excluded unpaid & history orders.
	ts10 := db.FormatUTCTime(time.Date(2026, 12, 18, 10, 5, 0, 0, cst).UTC())
	for i := 0; i < 3; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, amount, status, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, 19.9, 'paid', 0, ?, ?, ?)
		`, accID, fmt.Sprintf("ORD-21-%d", i), ts21, ts21, ts21)
	}
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, amount, status, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-10-0', 19.9, 'completed', 0, ?, ?, ?)
	`, accID, ts10, ts10, ts10)
	// Excluded: unpaid and is_history=1 and >30d old
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, amount, status, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'ORD-UNPAID', 19.9, 'unpaid', 0, ?, ?, ?),
		       (?, 'ORD-HIST', 19.9, 'paid', 1, ?, ?, ?),
		       (?, 'ORD-OLD', 19.9, 'paid', 0, ?, ?, ?)
	`, accID, ts10, ts10, ts10, accID, ts10, ts10, ts10, accID, tsOld, tsOld, tsOld)

	buckets, rec = xianyu.ComputeHourlyHeatmap(ctx, store.Reader(), nowUTC)
	if buckets[14].Consults != 4 || buckets[21].Consults != 2 || buckets[21].Orders != 3 || buckets[10].Orders != 1 || buckets[8].Consults != 1 {
		t.Fatalf("unexpected buckets: h8=%+v h10=%+v h14=%+v h21=%+v", buckets[8], buckets[10], buckets[14], buckets[21])
	}
	// Top 3 peak hours: 21 (score 11 -> rec 20), 14 (score 4 -> rec 13), 10 (score 3 -> rec 9).
	if !reflect.DeepEqual(rec, []int{9, 13, 20}) {
		t.Fatalf("expected recommended hours [9 13 20], got %v", rec)
	}

	// Test clamping for hour 8 (8-1 -> 8).
	customRec := xianyu.ComputeRecommendedPolishHours([]xianyu.HourlyHeatBucket{
		{Hour: 8, Orders: 5},
		{Hour: 16, Orders: 4},
		{Hour: 22, Consults: 3},
	})
	if !reflect.DeepEqual(customRec, []int{8, 15, 21}) {
		t.Fatalf("expected [8 15 21], got %v", customRec)
	}
}

func TestComputeHeatmapPolishMinuteCST_BoundsAndWeighting(t *testing.T) {
	recHours := []int{9, 13, 20}
	recHourSet := map[int]bool{9: true, 13: true, 20: true}
	inRec := 0
	const total = 1000
	for i := 0; i < total; i++ {
		m := ComputeHeatmapPolishMinuteCST("2026-12-20", 1, fmt.Sprintf("item-%d", i), recHours)
		if m < 510 || m >= 1350 {
			t.Fatalf("minute %d out of [510, 1349] for item-%d", m, i)
		}
		if recHourSet[m/60] {
			inRec++
		}
	}
	// Expect ~80% in recommendedHours plus ~3/14 of remaining 20% (~84% total).
	if inRec < 720 || inRec > 920 {
		t.Fatalf("expected ~80%% heatmap clustering in recommended hours, got %d/%d", inRec, total)
	}

	// Boundary hours 8 and 22 must stay strictly inside [510, 1349].
	for i := 0; i < 300; i++ {
		m := ComputeHeatmapPolishMinuteCST("2026-12-21", 2, fmt.Sprintf("edge-%d", i), []int{8, 22})
		if m < 510 || m > 1349 {
			t.Fatalf("boundary minute %d out of [510, 1349]", m)
		}
	}
	// Empty recommendedHours still returns valid [510, 1349].
	for i := 0; i < 100; i++ {
		m := ComputeHeatmapPolishMinuteCST("2026-12-21", 3, fmt.Sprintf("empty-%d", i), nil)
		if m < 510 || m > 1349 {
			t.Fatalf("empty rec minute %d out of [510, 1349]", m)
		}
	}
}

func TestSyncAccountItems_PreservesArchivedWhenOffline(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if _, err := store.ConfigureSecrets(ctx, "test-secret-key-at-least-32-chars!!", true); err != nil {
		t.Fatalf("configure secrets: %v", err)
	}
	sealedCookie, err := store.SealCookie("_m_h5_tk=tok_1; unb=220011")
	if err != nil {
		t.Fatalf("seal cookie: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('220011', 'ArchShop', ?, 1, ?, ?)
	`, sealedCookie, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, 'arch-stay', 'Archived Stay', 19.9, 'archived', ?, ?),
		       (?, 'arch-reshelved', 'Archived Reshelved', 29.9, 'archived', ?, ?),
		       (?, 'arch-missing', 'Archived Missing', 39.9, 'archived', ?, ?)
	`, accID, nowStr, nowStr, accID, nowStr, nowStr, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert platform_items: %v", err)
	}

	client := &http.Client{
		Transport: m2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return m2JSONResp(200, map[string]any{
				"ret": []string{"SUCCESS::调用成功"},
				"data": map[string]any{
					"nextPage": false,
					"itemList": []map[string]any{
						{
							"itemId":     "arch-stay",
							"title":      "Archived Stay",
							"price":      "19.90",
							"itemStatus": -1, // offline
						},
						{
							"itemId":     "arch-reshelved",
							"title":      "Archived Reshelved",
							"price":      "29.90",
							"itemStatus": 0, // online (manually re-shelved!)
						},
					},
				},
			}), nil
		}),
	}

	syncRes, err := xianyu.SyncAccountItems(ctx, store, nil, accID, "all", 5, &xianyu.MTOPOptions{HTTPClient: client})
	if err != nil {
		t.Fatalf("SyncAccountItems: %v", err)
	}
	if !syncRes.OK {
		t.Fatalf("expected SyncAccountItems OK, got %+v", syncRes)
	}

	checkStatus := func(itemID, want string) {
		t.Helper()
		var got string
		if err := store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE account_id = ? AND item_id = ?`, accID, itemID).Scan(&got); err != nil {
			t.Fatalf("query %s: %v", itemID, err)
		}
		if got != want {
			t.Fatalf("item %s status=%q want %q", itemID, got, want)
		}
	}
	checkStatus("arch-stay", "archived")
	checkStatus("arch-reshelved", "online")
	checkStatus("arch-missing", "archived")
}

func TestZombieRelist_RoundPropagation_ScheduledAndNow(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	tmpDir := t.TempDir()
	imgDir := filepath.Join(tmpDir, "uploads")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "seed.jpg"), makeM2TestJPEG(t, 120, 120), 0o644); err != nil {
		t.Fatalf("write seed.jpg: %v", err)
	}

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	pastStr := db.FormatUTCTime(nowUTC.Add(-5 * time.Minute))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-r', 'RoundShop', '_m_h5_tk=tok_1; unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, description, price_cny, status, category_id, image_urls_json, relist_round, created_at, updated_at)
		VALUES (?, 'old-now-0', 'Now Round 0', '正规服务描述', 19.9, 'online', '50025461', '["/uploads/seed.jpg"]', 0, ?, ?),
		       (?, 'old-sched-1', 'Sched Round 1', '正规服务描述', 29.9, 'online', '50025461', '["/uploads/seed.jpg"]', 1, ?, ?)
	`, accID, nowStr, nowStr, accID, nowStr, nowStr)

	// 1. ExecuteZombieRelist mode="now" increments relist_round 0 -> 1 and returns RelistRound.
	client := &http.Client{
		Transport: m2RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			switch {
			case strings.Contains(u, "stream-upload.goofish.com"):
				return m2JSONResp(200, map[string]any{
					"success": true,
					"object":  map[string]any{"url": "https://img.alicdn.com/r.jpg", "pix": "116x116"},
				}), nil
			case strings.Contains(u, xianyu.CategoryRecommendAPI):
				return m2JSONResp(200, map[string]any{
					"ret":  []string{"SUCCESS::调用成功"},
					"data": map[string]any{"catId": "50025461", "catName": "虚拟商品"},
				}), nil
			case strings.Contains(u, xianyu.PersonalPublishAPI):
				return m2JSONResp(200, map[string]any{
					"ret":  []string{"SUCCESS::调用成功"},
					"data": map[string]any{"itemId": "900010001"},
				}), nil
			default:
				return m2JSONResp(200, map[string]any{"ret": []string{"SUCCESS::调用成功"}, "data": map[string]any{}}), nil
			}
		}),
	}
	execRes, err := xianyu.ExecuteZombieRelist(ctx, store, nil, xianyu.ZombieRelistExecuteReq{
		ItemID:       "old-now-0",
		Title:        "【24h秒发】新标题测试",
		Description:  "正规数字权益，拍下快速交付。",
		PriceCNY:     19.9,
		RefreshImage: true,
		Mode:         "now",
		StaticRoot:   tmpDir,
	}, &xianyu.MTOPOptions{HTTPClient: client})
	if err != nil {
		t.Fatalf("ExecuteZombieRelist now: %v", err)
	}
	if execRes.RelistRound != 1 {
		t.Fatalf("expected RelistRound=1, got %d", execRes.RelistRound)
	}
	var roundNow int
	_ = store.DB.QueryRowContext(ctx, `SELECT relist_round FROM platform_items WHERE item_id = '900010001'`).Scan(&roundNow)
	if roundNow != 1 {
		t.Fatalf("expected db relist_round=1 for 900010001, got %d", roundNow)
	}

	// 2. runScheduledRelists increments source relist_round 1 -> 2.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, quantity, category_id, image_paths, status, source_item_id, scheduled_at, created_at, updated_at)
		VALUES (?, '【24h秒发】定时重发标题', '定时描述', 29.9, 1, '50025461', '[]', 'scheduled', 'old-sched-1', ?, ?, ?)
	`, accID, pastStr, nowStr, nowStr)

	origPub := publishItemFn
	origUnsh := unshelveItemFn
	defer func() {
		publishItemFn = origPub
		unshelveItemFn = origUnsh
	}()
	publishItemFn = func(ctx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult {
		return &xianyu.PublishResult{Success: true, ItemID: "new-sched-2", EffectiveQuantity: 1}
	}
	unshelveItemFn = func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		return &xianyu.ItemMutationResult{Success: true}
	}

	s := NewScheduler(&config.Settings{}, store, nil, nil, nil, nil, nil)
	if n := s.runScheduledRelists(ctx); n != 1 {
		t.Fatalf("expected 1 scheduled relist published, got %d", n)
	}
	var roundSched int
	_ = store.DB.QueryRowContext(ctx, `SELECT relist_round FROM platform_items WHERE item_id = 'new-sched-2'`).Scan(&roundSched)
	if roundSched != 2 {
		t.Fatalf("expected db relist_round=2 for new-sched-2, got %d", roundSched)
	}
}

func TestRunAutoZombieRelistTick_GatesAndWindow(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cst := time.FixedZone("CST", 8*3600)
	daytimeUTC := time.Date(2026, 12, 20, 14, 0, 0, 0, cst).UTC()
	nightUTC := time.Date(2026, 12, 20, 3, 0, 0, 0, cst).UTC()

	// 1. automation_enabled=false -> skipped
	rep, err := xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		DefaultAutomationEnabled: false,
		NowFn:                    func() time.Time { return daytimeUTC },
	})
	if err != nil || rep.SkippedReason != "automation_disabled" {
		t.Fatalf("expected automation_disabled, got rep=%+v err=%v", rep, err)
	}

	// 2. automation_enabled=true, auto_zombie_relist_enabled='false' -> skipped
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "auto_zombie_relist_enabled", "false")
	rep, err = xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn: func() time.Time { return daytimeUTC },
	})
	if err != nil || rep.SkippedReason != "auto_zombie_relist_disabled" {
		t.Fatalf("expected auto_zombie_relist_disabled, got rep=%+v err=%v", rep, err)
	}

	// 3. Delete setting -> defaults to enabled (true); check outside window -> skipped
	_, _ = store.DB.ExecContext(ctx, `DELETE FROM settings WHERE key = 'auto_zombie_relist_enabled'`)
	store.InvalidateSettingsCache()
	rep, err = xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn: func() time.Time { return nightUTC },
	})
	if err != nil || rep.SkippedReason != "outside_active_window" {
		t.Fatalf("expected outside_active_window, got rep=%+v err=%v", rep, err)
	}

	// 4. Inside window with default (absent) setting -> runs cleanly (0 scanned)
	rep, err = xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn: func() time.Time { return daytimeUTC },
	})
	if err != nil || rep.SkippedReason != "" || rep.Scanned != 0 {
		t.Fatalf("expected clean scan with default enabled, got rep=%+v err=%v", rep, err)
	}

	// 5. Closed DB -> fail-closed error
	_ = store.Close()
	rep, err = xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		DefaultAutomationEnabled: true,
		NowFn:                    func() time.Time { return daytimeUTC },
	})
	if err == nil || rep.SkippedReason == "" {
		t.Fatalf("expected fail-closed error on closed DB, got rep=%+v err=%v", rep, err)
	}
}

func TestRunAutoZombieRelistTick_TwoRoundsAndAutoArchive(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if _, err := store.ConfigureSecrets(ctx, "test-secret-key-at-least-32-chars!!", true); err != nil {
		t.Fatalf("configure secrets: %v", err)
	}
	sealedCookie, err := store.SealCookie("_m_h5_tk=tok_z; unb=998877")
	if err != nil {
		t.Fatalf("seal cookie: %v", err)
	}
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	tmpDir := t.TempDir()
	imgDir := filepath.Join(tmpDir, "uploads")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "z.jpg"), makeM2TestJPEG(t, 120, 120), 0o644); err != nil {
		t.Fatalf("write z.jpg: %v", err)
	}

	cst := time.FixedZone("CST", 8*3600)
	day0UTC := time.Date(2026, 12, 20, 14, 0, 0, 0, cst).UTC()
	age8dStr := db.FormatUTCTime(day0UTC.Add(-8 * 24 * time.Hour))
	age2dStr := db.FormatUTCTime(day0UTC.Add(-2 * 24 * time.Hour))

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, keepalive_status, created_at, updated_at)
		VALUES ('998877', 'ZombieShop', ?, 'personal', 1, 'ok', ?, ?)
	`, sealedCookie, age8dStr, age8dStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Seed:
	// 1. z-item-0: 8d old, zero exposure, relist_round=0 (SHOULD RELIST)
	// 2. z-new: 2d old, zero exposure (TOO NEW -> SKIP)
	// 3. z-oos: 8d old, oos_protected=1 (PROTECTED -> SKIP)
	// 4. z-sched: 8d old, has scheduled listing (PENDING -> SKIP)
	// 5. z-active: 8d old, exposure_count=50 (ACTIVE -> SKIP)
	// 6. z-metrics-0: 8d old, historical exposure_count=100, but 7d item_daily_metrics all 0 deltas (SHOULD RELIST)
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, description, price_cny, status, category_id, image_urls_json, exposure_count, view_count, want_count, oos_protected, relist_round, created_at, updated_at)
		VALUES (?, 'z-item-0', '云盘会员年卡稳定版', '正规数字权益，拍下交付。', 29.9, 'online', '50025461', '["/uploads/z.jpg"]', 0, 0, 0, 0, 0, ?, ?),
		       (?, 'z-new', '刚上架商品', '正规数字权益，拍下交付。', 29.9, 'online', '50025461', '["/uploads/z.jpg"]', 0, 0, 0, 0, 0, ?, ?),
		       (?, 'z-oos', '缺货保护商品', '正规数字权益，拍下交付。', 999, 'online', '50025461', '["/uploads/z.jpg"]', 0, 0, 0, 1, 0, ?, ?),
		       (?, 'z-sched', '待定时重发商品', '正规数字权益，拍下交付。', 29.9, 'online', '50025461', '["/uploads/z.jpg"]', 0, 0, 0, 0, 0, ?, ?),
		       (?, 'z-active', '正常曝光商品', '正规数字权益，拍下交付。', 29.9, 'online', '50025461', '["/uploads/z.jpg"]', 50, 12, 2, 0, 0, ?, ?),
		       (?, 'z-metrics-0', '曾经有曝光现已死水', '正规数字权益，拍下交付。', 29.9, 'online', '50025461', '["/uploads/z.jpg"]', 100, 20, 1, 0, 0, ?, ?)
	`, accID, age8dStr, age8dStr,
		accID, age2dStr, age2dStr,
		accID, age8dStr, age8dStr,
		accID, age8dStr, age8dStr,
		accID, age8dStr, age8dStr,
		accID, age8dStr, age8dStr)
	if err != nil {
		t.Fatalf("insert platform_items: %v", err)
	}
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, quantity, status, source_item_id, scheduled_at, created_at, updated_at)
		VALUES (?, 'Pending', 'Desc', 29.9, 1, 'scheduled', 'z-sched', ?, ?, ?)
	`, accID, age8dStr, age8dStr, age8dStr)
	for d := 0; d < 7; d++ {
		mDate := day0UTC.In(cst).AddDate(0, 0, -d).Format("2006-01-02")
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (account_id, item_id, metric_date, exposure_count, view_count, want_count, delta_exposure, delta_view, delta_want, order_count, created_at, updated_at)
			VALUES (?, 'z-metrics-0', ?, 100, 20, 1, 0, 0, 0, 0, ?, ?)
		`, accID, mDate, age8dStr, age8dStr)
	}

	var mu sync.Mutex
	var events []string
	var notifications []string
	roundSeq := 0
	pubFn := func(ctx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult {
		if !strings.Contains(cookie, "unb=998877") {
			t.Errorf("expected decrypted cookie, got %q", cookie)
		}
		mu.Lock()
		defer mu.Unlock()
		roundSeq++
		newID := fmt.Sprintf("z-item-r%d", roundSeq)
		events = append(events, "publish:"+newID)
		return &xianyu.PublishResult{Success: true, ItemID: newID, EffectiveQuantity: 1}
	}
	unshFn := func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		if !strings.Contains(cookie, "unb=998877") {
			t.Errorf("expected decrypted cookie in unshelve, got %q", cookie)
		}
		mu.Lock()
		defer mu.Unlock()
		events = append(events, "unshelve:"+itemID)
		return &xianyu.ItemMutationResult{Success: true}
	}
	notifyFn := func(ctx context.Context, event, title, markdown string) {
		mu.Lock()
		defer mu.Unlock()
		notifications = append(notifications, event+":"+title)
	}

	// Tick 1: z-item-0 relisted -> z-item-r1 (relist_round=1); z-metrics-0 stays queued due to MaxPerTick=1
	rep1, err := xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn:      func() time.Time { return day0UTC },
		StaticRoot: tmpDir,
		MaxPerTick: 1,
		DailyCap:   2,
		NotifyFn:   notifyFn,
		PublishFn:  pubFn,
		UnshelveFn: unshFn,
	})
	if err != nil {
		t.Fatalf("Tick 1 failed: %v", err)
	}
	if rep1.Relisted != 1 || rep1.Archived != 0 || len(rep1.RelistedIDs) != 1 || rep1.RelistedIDs[0] != "z-item-0" {
		t.Fatalf("unexpected Tick 1 report: %+v", rep1)
	}
	if len(events) != 2 || events[0] != "publish:z-item-r1" || events[1] != "unshelve:z-item-0" {
		t.Fatalf("expected publish BEFORE unshelve, got events=%v", events)
	}
	var r1Round int
	var old0Status, old0Relisted string
	_ = store.DB.QueryRowContext(ctx, `SELECT relist_round FROM platform_items WHERE item_id = 'z-item-r1'`).Scan(&r1Round)
	_ = store.DB.QueryRowContext(ctx, `SELECT status, relisted_item_id FROM platform_items WHERE item_id = 'z-item-0'`).Scan(&old0Status, &old0Relisted)
	if r1Round != 1 || old0Status != "offline" || old0Relisted != "z-item-r1" {
		t.Fatalf("Tick 1 DB state mismatch: r1Round=%d old0=(%s,%s)", r1Round, old0Status, old0Relisted)
	}

	// Verify z-metrics-0 was also picked up when DailyCap=2 allows another relist on Tick 1b.
	rep1b, err := xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn:      func() time.Time { return day0UTC.Add(5 * time.Minute) },
		StaticRoot: tmpDir,
		MaxPerTick: 1,
		DailyCap:   2,
		NotifyFn:   notifyFn,
		PublishFn:  pubFn,
		UnshelveFn: unshFn,
	})
	if err != nil || rep1b.Relisted != 1 || rep1b.RelistedIDs[0] != "z-metrics-0" {
		t.Fatalf("expected z-metrics-0 relisted on Tick 1b, got rep=%+v err=%v", rep1b, err)
	}

	// Tick 2 (8 days later): z-item-r1 (relist_round=1) has zero exposure -> relisted to z-item-r3 (relist_round=2)
	day8UTC := day0UTC.Add(8 * 24 * time.Hour)
	rep2, err := xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn:      func() time.Time { return day8UTC },
		StaticRoot: tmpDir,
		MaxPerTick: 1,
		DailyCap:   2,
		NotifyFn:   notifyFn,
		PublishFn:  pubFn,
		UnshelveFn: unshFn,
	})
	if err != nil || rep2.Relisted != 1 || rep2.Archived != 0 {
		t.Fatalf("unexpected Tick 2 report: %+v err=%v", rep2, err)
	}
	var r3Round int
	_ = store.DB.QueryRowContext(ctx, `SELECT relist_round FROM platform_items WHERE item_id = 'z-item-r3'`).Scan(&r3Round)
	if r3Round != 2 {
		t.Fatalf("expected z-item-r3 relist_round=2, got %d", r3Round)
	}

	// Tick 3 (16 days later): z-item-r3 has relist_round=2 >= MaxRelistRounds(2) -> MUST auto-archive (no publish)!
	day16UTC := day8UTC.Add(8 * 24 * time.Hour)
	eventsBefore := len(events)
	rep3, err := xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn:      func() time.Time { return day16UTC },
		StaticRoot: tmpDir,
		MaxPerTick: 1,
		DailyCap:   2,
		NotifyFn:   notifyFn,
		PublishFn:  pubFn,
		UnshelveFn: unshFn,
	})
	if err != nil {
		t.Fatalf("Tick 3 failed: %v", err)
	}
	if rep3.Archived != 1 || rep3.Relisted != 0 || len(rep3.ArchivedIDs) != 1 || rep3.ArchivedIDs[0] != "z-item-r3" {
		t.Fatalf("unexpected Tick 3 report: %+v", rep3)
	}
	newEvents := events[eventsBefore:]
	if len(newEvents) != 1 || newEvents[0] != "unshelve:z-item-r3" {
		t.Fatalf("expected ONLY unshelve:z-item-r3 on round-2 archive, got %v", newEvents)
	}

	var r3Status string
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'z-item-r3'`).Scan(&r3Status)
	if r3Status != "archived" {
		t.Fatalf("expected z-item-r3 status='archived', got %q", r3Status)
	}
	var auditCnt int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'relist.auto_archive' AND detail LIKE '%z-item-r3%'`).Scan(&auditCnt)
	if auditCnt != 1 {
		t.Fatalf("expected 1 relist.auto_archive audit log, got %d", auditCnt)
	}
	if len(notifications) < 4 {
		t.Fatalf("expected notifications for relists and archive, got %v", notifications)
	}

	// Verify protected/new/active items were untouched.
	for _, id := range []string{"z-new", "z-oos", "z-sched", "z-active"} {
		var st string
		_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = ?`, id).Scan(&st)
		if st != "online" {
			t.Fatalf("expected non-zombie item %s to remain online, got %q", id, st)
		}
	}

	// Verify Scheduler.runAutoZombieRelist wrapper executes cleanly (disabled -> skipped cleanly).
	_ = store.SetSetting(ctx, "auto_zombie_relist_enabled", "false")
	sched := NewScheduler(&config.Settings{DataDir: tmpDir}, store, nil, nil, nil, nil, nil)
	schedRep := sched.runAutoZombieRelist(ctx)
	if schedRep == nil || schedRep.SkippedReason != "auto_zombie_relist_disabled" {
		t.Fatalf("expected scheduler wrapper to respect auto_zombie_relist_enabled=false, got %+v", schedRep)
	}
}

func TestRunAutoZombieRelistTick_SkipsActiveGrowthExperimentAndRecentCoreEdit(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")

	tmpDir := t.TempDir()
	imgDir := filepath.Join(tmpDir, "uploads")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "ge.jpg"), makeM2TestJPEG(t, 120, 120), 0o644); err != nil {
		t.Fatalf("write ge.jpg: %v", err)
	}

	cst := time.FixedZone("CST", 8*3600)
	nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cst).UTC()
	age10dStr := db.FormatUTCTime(nowUTC.Add(-10 * 24 * time.Hour))
	age3dStr := db.FormatUTCTime(nowUTC.Add(-3 * 24 * time.Hour))

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, keepalive_status, created_at, updated_at)
		VALUES ('acc-ge', 'GrowthGuardShop', '_m_h5_tk=tok_ge; unb=556677', 'personal', 1, 'ok', ?, ?)
	`, age10dStr, age10dStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, description, price_cny, status, category_id, image_urls_json, exposure_count, view_count, want_count, last_core_edit_at, created_at, updated_at)
		VALUES (?, 'z-ge-running', '实验运行中商品', '正规数字权益', 19.9, 'online', '50025461', '["/uploads/ge.jpg"]', 0, 0, 0, NULL, ?, ?),
		       (?, 'z-ge-recent-edit', '近期刚优化商品', '正规数字权益', 19.9, 'online', '50025461', '["/uploads/ge.jpg"]', 0, 0, 0, ?, ?, ?),
		       (?, 'z-ge-eligible', '可重发僵尸商品', '正规数字权益', 19.9, 'online', '50025461', '["/uploads/ge.jpg"]', 0, 0, 0, ?, ?, ?)
	`, accID, age10dStr, age10dStr,
		accID, age3dStr, age10dStr, age10dStr,
		accID, age10dStr, age10dStr, age10dStr)
	if err != nil {
		t.Fatalf("insert platform_items: %v", err)
	}

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (channel, experiment_type, hypothesis, target_ref, status, start_at, eval_at, created_at, updated_at)
		VALUES ('xianyu', 'low_exposure', 'test', ?, 'running', ?, ?, ?, ?)
	`, fmt.Sprintf("%d:z-ge-running", accID), age10dStr, age3dStr, age10dStr, age10dStr)
	if err != nil {
		t.Fatalf("insert growth_experiment: %v", err)
	}

	var pubCalled []string
	var unshCalled []string
	rep, err := xianyu.RunAutoZombieRelistTick(ctx, store, xianyu.AutoZombieRelistOptions{
		NowFn:      func() time.Time { return nowUTC },
		StaticRoot: tmpDir,
		MaxPerTick: 5,
		DailyCap:   5,
		PublishFn: func(ctx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalled = append(pubCalled, input.Title)
			return &xianyu.PublishResult{Success: true, ItemID: "9000888001", EffectiveQuantity: 1}
		},
		UnshelveFn: func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			unshCalled = append(unshCalled, itemID)
			return &xianyu.ItemMutationResult{Success: true}
		},
	})
	if err != nil {
		t.Fatalf("RunAutoZombieRelistTick: %v", err)
	}
	if rep.Scanned != 1 || rep.Relisted != 1 || len(rep.RelistedIDs) != 1 || rep.RelistedIDs[0] != "z-ge-eligible" {
		t.Fatalf("expected ONLY z-ge-eligible scanned & relisted, got %+v", rep)
	}
	if len(pubCalled) != 1 || len(unshCalled) != 1 || unshCalled[0] != "z-ge-eligible" {
		t.Fatalf("unexpected publish/unshelve calls: pub=%v unsh=%v", pubCalled, unshCalled)
	}

	for _, id := range []string{"z-ge-running", "z-ge-recent-edit"} {
		var st, relisted string
		_ = store.DB.QueryRowContext(ctx, `SELECT status, COALESCE(relisted_item_id, '') FROM platform_items WHERE account_id = ? AND item_id = ?`, accID, id).Scan(&st, &relisted)
		if st != "online" || relisted != "" {
			t.Fatalf("expected %s to remain online & unrelisited, got status=%q relisted=%q", id, st, relisted)
		}
	}
}
