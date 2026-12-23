package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/wrs0918/xyhub/internal/api"
	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/jobs"
	"github.com/wrs0918/xyhub/internal/mcp"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/secretbox"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func setupP1APIServer(t *testing.T) (*api.Server, http.Handler, *config.Settings) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := config.DefaultSettings()
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "supersecretpassword"
	cfg.APIToken = "xy_p1_test_bearer_token_12345"
	cfg.DataDir = t.TempDir()
	cfg.UploadsDir = filepath.Join(cfg.DataDir, "uploads")

	mockFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>xyhub-spa</body></html>")},
	}
	srv := api.NewServer(cfg, store, &api.Options{WebFS: mockFS})
	return srv, srv.Router(), cfg
}

func doP1JSON(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = "127.0.0.1:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestP1Secrets_ImageGenKeysEncryptionAndDecrypt(t *testing.T) {
	ctx := context.Background()
	if !db.IsSensitiveSettingKey("image_gen_api_key") {
		t.Fatalf("expected image_gen_api_key to be marked sensitive")
	}
	if !db.IsSensitiveSettingKey("image_gen_proxy_url") {
		t.Fatalf("expected image_gen_proxy_url to be marked sensitive")
	}

	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "secrets_p1.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if err := store.SetSetting(ctx, "image_gen_api_key", "sk-imggen-secret-999"); err != nil {
		t.Fatalf("set image_gen_api_key: %v", err)
	}
	if err := store.SetSetting(ctx, "image_gen_proxy_url", "http://user:pass@127.0.0.1:7890"); err != nil {
		t.Fatalf("set image_gen_proxy_url: %v", err)
	}

	stats, err := store.ConfigureSecrets(ctx, "p1-master-secret-key-at-least-32-chars", true)
	if err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}
	if stats.SettingsTransformed < 2 {
		t.Fatalf("expected >= 2 sensitive settings encrypted, got %+v", stats)
	}

	for _, key := range []string{"image_gen_api_key", "image_gen_proxy_url"} {
		var diskVal string
		if err := store.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&diskVal); err != nil {
			t.Fatalf("query disk setting %s: %v", key, err)
		}
		if !secretbox.IsEncrypted(diskVal) {
			t.Fatalf("expected %s to be encrypted on disk, got %q", key, diskVal)
		}
	}

	gotKey, found, err := store.GetSetting(ctx, "image_gen_api_key", "")
	if err != nil || !found || gotKey != "sk-imggen-secret-999" {
		t.Fatalf("expected decrypted image_gen_api_key, got %q found=%v err=%v", gotKey, found, err)
	}
	gotProxy, found, err := store.GetSetting(ctx, "image_gen_proxy_url", "")
	if err != nil || !found || gotProxy != "http://user:pass@127.0.0.1:7890" {
		t.Fatalf("expected decrypted image_gen_proxy_url, got %q found=%v err=%v", gotProxy, found, err)
	}

	decStats, err := store.DecryptExistingSecrets(ctx)
	if err != nil {
		t.Fatalf("DecryptExistingSecrets: %v", err)
	}
	if decStats.SettingsTransformed < 2 {
		t.Fatalf("expected >= 2 settings decrypted, got %+v", decStats)
	}
	var plainKey string
	_ = store.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'image_gen_api_key'`).Scan(&plainKey)
	if plainKey != "sk-imggen-secret-999" {
		t.Fatalf("expected plaintext after DecryptExistingSecrets, got %q", plainKey)
	}
}

func TestP1Scheduler_PollOrdersTick_RefundingEvidencePackSQLDedup(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "refund_poll.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	var (
		mu      sync.Mutex
		pushes  []map[string]any
		pushCnt atomic.Int32
	)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		pushes = append(pushes, body)
		mu.Unlock()
		pushCnt.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer hookSrv.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "false")
	_ = store.SetSetting(ctx, "notify_webhook_url", hookSrv.URL)
	_ = store.SetSetting(ctx, "notify_events", "order_refunding")

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-ref', 'RefundShop', 'unb=1; _m_h5_tk=tok;', 'valid', 'personal', 1, 0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, warranty_type, active, created_at, updated_at)
		VALUES ('SKU-REF', '月卡权益', 'stock', '卡密：{{content}}', 'first_login', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	insertOrder := func(ono, source string, isHistory int) int64 {
		r, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, buyer_nick, conversation_id, item_title, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'buyer-1', '测试买家', ?, '月卡权益商品', 29.9, 1, 'refunding', ?, 'xianyu', ?, ?, ?, ?)
		`, accID, ono, prodID, "conv-"+ono, source, isHistory, nowStr, nowStr, nowStr)
		if iErr != nil {
			t.Fatalf("insert order %s: %v", ono, iErr)
		}
		oid, _ := r.LastInsertId()
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, delivered_content, msg_sent, ship_confirmed, created_at, updated_at)
			VALUES (?, ?, 'SKU-REF', 'delivered', 'stock', 'CARD-XYZ-001', 1, 1, ?, ?)
		`, oid, ono, nowStr, nowStr)
		return oid
	}

	// 1. Live non-history order already in 'refunding' (e.g. transitioned via WS/manual refresh/startup backfill before poll)
	ordLive := insertOrder("ORD-REF-LIVE-1", "ws", 0)
	// 2. Already-pushed refunding order (must not push again)
	ordAlready := insertOrder("ORD-REF-DONE-2", "poll", 0)
	if err := store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:      ordAlready,
		OrderNo:      "ORD-REF-DONE-2",
		SKUKey:       "default",
		EventType:    db.OrderEventRefundAlert,
		Stage:        "post_sale",
		Actor:        "api",
		Status:       "warn",
		Summary:      "already pushed",
		MetadataJSON: `{"evidence_pushed":true}`,
	}); err != nil {
		t.Fatalf("append pre-existing log: %v", err)
	}
	// 3. History orders (must NEVER push)
	ordHistFlag := insertOrder("ORD-REF-HIST-3", "poll", 1)
	ordHistSrc := insertOrder("ORD-REF-HIST-4", "history", 0)

	notifySvc := notify.NewService(store)
	notifySvc.AllowPrivate = true
	sched := jobs.NewScheduler(&config.Settings{}, store, nil, nil, nil, notifySvc, nil)

	// Tick 1: should push ONLY ordLive via SQL query (even though ordLive was already 'refunding' before tick!)
	sched.PollOrdersTick(ctx)
	if pushCnt.Load() != 1 {
		t.Fatalf("expected exactly 1 refunding evidence push, got %d", pushCnt.Load())
	}

	mu.Lock()
	pushed := pushes[0]
	mu.Unlock()
	if pushed["event"] != "order_refunding" {
		t.Fatalf("expected event=order_refunding, got %v", pushed["event"])
	}
	md, _ := pushed["content"].(string)
	if md == "" {
		md, _ = pushed["markdown"].(string)
	}
	if !strings.Contains(md, "ORD-REF-LIVE-1") || !strings.Contains(md, "小法庭") {
		t.Fatalf("expected evidence pack markdown to mention order & rebuttal, got: %q", md)
	}

	// Verify DB log written for ordLive and NOT written for history orders.
	var liveLogCnt, histLogCnt int
	_ = store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM order_operation_logs
		WHERE order_id = ? AND event_type = ? AND metadata_json LIKE '%"evidence_pushed":true%'
	`, ordLive, db.OrderEventRefundAlert).Scan(&liveLogCnt)
	_ = store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM order_operation_logs
		WHERE order_id IN (?, ?) AND event_type = ?
	`, ordHistFlag, ordHistSrc, db.OrderEventRefundAlert).Scan(&histLogCnt)
	if liveLogCnt != 1 || histLogCnt != 0 {
		t.Fatalf("unexpected log counts: live=%d hist=%d", liveLogCnt, histLogCnt)
	}

	// Tick 2: SQL dedup must prevent any duplicate push.
	sched.PollOrdersTick(ctx)
	if pushCnt.Load() != 1 {
		t.Fatalf("expected SQL dedup on second pollOrdersTick, got %d pushes", pushCnt.Load())
	}
}

func TestP1Scheduler_QuerySweepCandidates_Partial30dExemption(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "sweep_partial.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	ts30hAgo := db.FormatUTCTime(nowUTC.Add(-30 * time.Hour))
	ts31dAgo := db.FormatUTCTime(nowUTC.Add(-31 * 24 * time.Hour))
	ts10mAgo := db.FormatUTCTime(nowUTC.Add(-10 * time.Minute))

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, seller_type, enabled, auto_delivery, created_at, updated_at)
		VALUES ('acc-part', 'PartialShop', 'unb=1', 'valid', 'personal', 1, 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-PART', 'PartialProd', 'supplier', '卡密：{{content}}', 1, ?, ?)
	`, ts31dAgo, ts31dAgo)
	prodID, _ := res.LastInsertId()

	seedPartial := func(ono, source string, isHist int, paidAt, fStatus string) {
		r, _ := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
			VALUES (?, ?, ?, 'b1', ?, 20.0, 2, 'paid', ?, 'xianyu', ?, ?, ?, ?)
		`, accID, ono, prodID, "conv-"+ono, source, isHist, paidAt, paidAt, paidAt)
		oid, _ := r.LastInsertId()
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, order_no, sku_key, status, mode, external_order_id, upstream_status, error, error_category, retryable, created_at, updated_at)
			VALUES (?, ?, 'SKU-PART', ?, 'supplier', '', 'partial', 'partial procurement failed', 'SUPPLIER_TIMEOUT', 1, ?, ?)
		`, oid, ono, fStatus, ts10mAgo, ts10mAgo)
	}

	seedPartial("ORD-PARTIAL-DP-30H", "live", 0, ts30hAgo, "delivery_pending")
	seedPartial("ORD-PARTIAL-FAIL-30H", "live", 0, ts30hAgo, "failed")
	seedPartial("ORD-PARTIAL-STALE-31D", "live", 0, ts31dAgo, "failed")
	seedPartial("ORD-PARTIAL-HIST", "history", 0, ts30hAgo, "failed")
	seedPartial("ORD-PARTIAL-HIST-FLAG", "live", 1, ts30hAgo, "failed")

	cands, err := jobs.QuerySweepCandidateInfos(ctx, store.Reader(), accID, nowUTC, 50)
	if err != nil {
		t.Fatalf("QuerySweepCandidateInfos: %v", err)
	}
	got := map[string]bool{}
	for _, c := range cands {
		got[c.OrderNo] = true
	}
	if !got["ORD-PARTIAL-DP-30H"] || !got["ORD-PARTIAL-FAIL-30H"] {
		t.Fatalf("expected 30h partial orders in sweep candidates, got %v", got)
	}
	if got["ORD-PARTIAL-STALE-31D"] || got["ORD-PARTIAL-HIST"] || got["ORD-PARTIAL-HIST-FLAG"] {
		t.Fatalf("stale or history partial orders must be excluded, got %v", got)
	}
}

func TestP1Scheduler_MaintenanceTick_HeatmapPolishZombieAndGrowthWiring(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "maint_wiring.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	_ = store.SetSetting(ctx, "auto_zombie_relist_enabled", "true")
	_ = store.SetSetting(ctx, "polish_heatmap_enabled", "true")
	_ = store.SetSetting(ctx, "confirm_nudge_enabled", "false")

	cst := time.FixedZone("CST", 8*3600)
	nowUTC := time.Date(2026, 12, 20, 22, 30, 0, 0, cst).UTC()
	nowStr := db.FormatUTCTime(nowUTC)

	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, seller_type, enabled, auto_polish, auto_delivery, keepalive_status, created_at, updated_at)
		VALUES ('acc-maint', 'MaintShop', 'unb=1; _m_h5_tk=tok;', 'valid', 'personal', 1, 1, 1, 'ok', ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	// Seed heatmap activity peaking at 15:00 CST -> recommended polish hour includes 14:00 CST.
	peakTS := db.FormatUTCTime(time.Date(2026, 12, 19, 15, 20, 0, 0, cst).UTC())
	for i := 0; i < 4; i++ {
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, last_message_at, created_at, updated_at)
			VALUES (?, ?, 'seller', ?, ?, ?, ?)
		`, accID, fmt.Sprintf("hm-c-%d", i), fmt.Sprintf("hm-b-%d", i), peakTS, peakTS, peakTS)
	}

	// Find an item ID whose heatmap slot (recHours=[14]) is in [14:00, 14:59] while uniform slot is >= 18:00,
	// so testing at 15:00 CST proves polish_heatmap_enabled dynamically changes polish scheduling!
	var chosenItemID string
	todayCST := nowUTC.In(cst).Format("2006-01-02")
	for i := 0; i < 500; i++ {
		cand := fmt.Sprintf("hm-probe-%d", i)
		hmMin := jobs.ComputeHeatmapPolishMinuteCST(todayCST, accID, cand, []int{14})
		uniMin := jobs.ComputeHeatmapPolishMinuteCST(todayCST, accID, cand, nil)
		if hmMin >= 14*60 && hmMin < 15*60 && uniMin >= 18*60 {
			chosenItemID = cand
			break
		}
	}
	if chosenItemID == "" {
		t.Fatalf("failed to find probe item differentiating heatmap vs uniform polish slot")
	}

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, view_count, want_count, created_at, updated_at)
		VALUES (?, ?, 'Heatmap Probe Item', 19.9, 'online', 30, 3, ?, ?)
	`, accID, chosenItemID, nowStr, nowStr)

	var polished []string
	sched := jobs.NewScheduler(&config.Settings{DataDir: t.TempDir(), AutomationEnabled: true}, store, nil, nil, nil, nil, nil)
	sched.SetPolishHooks(
		func() time.Time { return time.Date(2026, 12, 20, 15, 0, 0, 0, cst).UTC() },
		func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
			polished = append(polished, itemID)
			return &xianyu.ItemMutationResult{Success: true, Message: "ok"}
		},
	)

	// With polish_heatmap_enabled=false at 15:00 CST, uniform slot >= 18:00 so it must NOT polish yet.
	_ = store.SetSetting(ctx, "polish_heatmap_enabled", "false")
	if n := sched.RunScatteredAutoPolish(ctx); n != 0 || len(polished) != 0 {
		t.Fatalf("expected 0 polished at 15:00 CST when heatmap disabled, got %d (%v)", n, polished)
	}

	// Enable polish_heatmap_enabled=true -> heatmap puts item in 14:xx CST -> MaintenanceTick polishes it!
	_ = store.SetSetting(ctx, "polish_heatmap_enabled", "true")

	// Also seed a mature running growth_experiment whose post-start metrics improved -> MaintenanceTick marks it 'won'!
	// (And seed a 2-round offline/already-archived check or ensure zombie scan doesn't block).
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		t.Fatalf("ensure autopilot migrations: %v", err)
	}
	pbRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO optimization_playbooks (channel, category, pattern_type, title, rule_json, win_count, loss_count, confidence, active, created_at, updated_at)
		VALUES ('xianyu', '', 'copy_seo', 'Test Playbook', '{}', 0, 0, 0.5, 1, ?, ?)
	`, nowStr, nowStr)
	pbID, _ := pbRes.LastInsertId()

	expStart := time.Date(2026, 12, 10, 12, 0, 0, 0, cst).UTC()
	expEval := expStart.Add(7 * 24 * time.Hour)
	snapJSON, _ := json.Marshal(map[string]any{
		"account_id":    accID,
		"item_id":       chosenItemID,
		"title":         "Heatmap Probe Item",
		"description":   "desc",
		"price_cny":     19.9,
		"image_altered": false,
		"baseline_7d": map[string]any{
			"days":               7,
			"total_exposure":     70,
			"total_views":        14,
			"avg_daily_exposure": 10.0,
			"avg_daily_view":     2.0,
			"want_rate":          1.0,
		},
	})
	metaJSON, _ := json.Marshal(map[string]any{"playbook_id": pbID, "playbook_title": "Test Playbook"})
	expRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO growth_experiments (channel, experiment_type, hypothesis, target_ref, before_snapshot_json, success_metric, kill_condition, status, result_json, start_at, eval_at, created_at, updated_at)
		VALUES ('xianyu', 'low_exposure', 'test', ?, ?, 'exposure', 'drop', 'running', ?, ?, ?, ?, ?)
	`, fmt.Sprintf("%d:%s", accID, chosenItemID), string(snapJSON), string(metaJSON),
		db.FormatUTCTime(expStart), db.FormatUTCTime(expEval), nowStr, nowStr)
	expID, _ := expRes.LastInsertId()

	for d := 1; d <= 5; d++ {
		mDate := expStart.In(cst).AddDate(0, 0, d).Format("2006-01-02")
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO item_daily_metrics (account_id, item_id, metric_date, exposure_count, view_count, want_count, delta_exposure, delta_view, delta_want, created_at, updated_at)
			VALUES (?, ?, ?, 100, 20, 2, 30, 6, 1, ?, ?)
		`, accID, chosenItemID, mDate, nowStr, nowStr)
	}

	sched.MaintenanceTick(ctx)

	if len(polished) != 1 || polished[0] != chosenItemID {
		t.Fatalf("expected MaintenanceTick heatmap-weighted polish of %s, got %v", chosenItemID, polished)
	}

	var expStatus string
	_ = store.Reader().QueryRowContext(ctx, `SELECT status FROM growth_experiments WHERE id = ?`, expID).Scan(&expStatus)
	if expStatus != "won" {
		t.Fatalf("expected MaintenanceTick growth optimizer to mark experiment won, got %q", expStatus)
	}
	var winCnt int
	_ = store.Reader().QueryRowContext(ctx, `SELECT win_count FROM optimization_playbooks WHERE id = ?`, pbID).Scan(&winCnt)
	if winCnt != 1 {
		t.Fatalf("expected playbook win_count=1 after MaintenanceTick, got %d", winCnt)
	}
}

func TestP1API_ItemsArchivedSummaryAndList(t *testing.T) {
	srv, router, cfg := setupP1APIServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	nowStr := db.FormatUTCTime(db.NowUTC())

	res, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-arch', 'ArchShop', 'unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at)
		VALUES (?, 'it-on', 'Online Item', 19.9, 'online', ?, ?),
		       (?, 'it-off', 'Offline Item', 19.9, 'offline', ?, ?),
		       (?, 'it-arch', 'Archived Zombie Item', 19.9, 'archived', ?, ?),
		       (?, 'it-del', 'Deleted Item', 19.9, 'deleted', ?, ?)
	`, accID, nowStr, nowStr, accID, nowStr, nowStr, accID, nowStr, nowStr, accID, nowStr, nowStr)

	// 1. Summary counts archived separately and excludes archived from all & unbound_all
	sumRec := doP1JSON(t, router, http.MethodGet, "/api/items/summary", nil, authHeaders)
	if sumRec.Code != http.StatusOK {
		t.Fatalf("GET /api/items/summary = %d: %s", sumRec.Code, sumRec.Body.String())
	}
	var summary map[string]int
	_ = json.Unmarshal(sumRec.Body.Bytes(), &summary)
	if summary["all"] != 2 || summary["online"] != 1 || summary["offline"] != 1 || summary["archived"] != 1 || summary["deleted"] != 1 || summary["unbound_all"] != 2 {
		t.Fatalf("unexpected items summary: %+v", summary)
	}

	// 2. Default list (and status=all) excludes both deleted and archived
	for _, q := range []string{"/api/items", "/api/items?status=all"} {
		rec := doP1JSON(t, router, http.MethodGet, q, nil, authHeaders)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", q, rec.Code)
		}
		var list []map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		if len(list) != 2 {
			t.Fatalf("GET %s expected 2 items (excluding archived/deleted), got %d: %+v", q, len(list), list)
		}
		for _, it := range list {
			if it["status"] == "archived" || it["status"] == "deleted" {
				t.Fatalf("GET %s unexpectedly returned %v", q, it["item_id"])
			}
		}
	}

	// 3. ?status=archived returns ONLY archived items
	archRec := doP1JSON(t, router, http.MethodGet, "/api/items?status=archived", nil, authHeaders)
	if archRec.Code != http.StatusOK {
		t.Fatalf("GET /api/items?status=archived = %d", archRec.Code)
	}
	var archList []map[string]any
	_ = json.Unmarshal(archRec.Body.Bytes(), &archList)
	if len(archList) != 1 || archList[0]["item_id"] != "it-arch" {
		t.Fatalf("expected only it-arch for ?status=archived, got %+v", archList)
	}
}

func TestP1API_SettingsExposureAndPlaceholderGuard(t *testing.T) {
	srv, router, cfg := setupP1APIServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()

	// 1. Default GET /api/settings exposes P1 fields
	getRec := doP1JSON(t, router, http.MethodGet, "/api/settings", nil, authHeaders)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings = %d", getRec.Code)
	}
	var s0 map[string]any
	_ = json.Unmarshal(getRec.Body.Bytes(), &s0)
	if s0["auto_zombie_relist_enabled"] != true || s0["polish_heatmap_enabled"] != true || int(s0["growth_daily_edit_cap"].(float64)) != 3 {
		t.Fatalf("unexpected default P1 settings: %+v", s0)
	}
	if _, hasRawKey := s0["image_gen_api_key"]; hasRawKey {
		t.Fatalf("image_gen_api_key must NEVER be serialized in JSON response")
	}

	// 2. PATCH valid P1 settings + secrets
	patchRec := doP1JSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"auto_zombie_relist_enabled": false,
		"polish_heatmap_enabled":     false,
		"growth_daily_edit_cap":      7,
		"image_gen_base_url":         "https://api.openai.com/v1",
		"image_gen_api_key":          "sk-real-imggen-key",
		"image_gen_model":            "dall-e-3",
		"image_gen_proxy_url":        "http://alice:secret@proxy.example.com:7890?token=tok123",
	}, authHeaders)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d: %s", patchRec.Code, patchRec.Body.String())
	}
	var s1 map[string]any
	_ = json.Unmarshal(patchRec.Body.Bytes(), &s1)
	if s1["auto_zombie_relist_enabled"] != false || s1["polish_heatmap_enabled"] != false || int(s1["growth_daily_edit_cap"].(float64)) != 7 {
		t.Fatalf("unexpected patched P1 toggles/cap: %+v", s1)
	}
	if s1["image_gen_api_key_set"] != true || s1["image_gen_model"] != "dall-e-3" {
		t.Fatalf("unexpected image_gen fields: %+v", s1)
	}
	if _, hasRawKey := s1["image_gen_api_key"]; hasRawKey {
		t.Fatalf("image_gen_api_key must remain json:\"-\"")
	}
	redactedProxy, _ := s1["image_gen_proxy_url"].(string)
	if strings.Contains(redactedProxy, "secret") || strings.Contains(redactedProxy, "tok123") ||
		(!strings.Contains(redactedProxy, "***") && !strings.Contains(strings.ToUpper(redactedProxy), "%2A%2A%2A")) {
		t.Fatalf("expected image_gen_proxy_url to be redacted in API response, got %q", redactedProxy)
	}

	// 3. Placeholder guard: sending masked round-trip values must NOT overwrite saved secrets!
	roundTripRec := doP1JSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"image_gen_api_key":   "sk-real***",
		"image_gen_proxy_url": redactedProxy,
	}, authHeaders)
	if roundTripRec.Code != http.StatusOK {
		t.Fatalf("round-trip PATCH /api/settings = %d", roundTripRec.Code)
	}
	savedKey, _, _ := srv.Store.GetSetting(ctx, "image_gen_api_key", "")
	savedProxy, _, _ := srv.Store.GetSetting(ctx, "image_gen_proxy_url", "")
	if savedKey != "sk-real-imggen-key" {
		t.Fatalf("placeholder overwrote image_gen_api_key! got %q", savedKey)
	}
	if savedProxy != "http://alice:secret@proxy.example.com:7890?token=tok123" {
		t.Fatalf("placeholder overwrote image_gen_proxy_url! got %q", savedProxy)
	}

	// 4. Out-of-range growth_daily_edit_cap -> 400
	badCapRec := doP1JSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"growth_daily_edit_cap": 99,
	}, authHeaders)
	if badCapRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range growth_daily_edit_cap, got %d", badCapRec.Code)
	}

	// 5. clear_image_gen_api_key clears key cleanly
	clrRec := doP1JSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"clear_image_gen_api_key": true,
	}, authHeaders)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear PATCH = %d", clrRec.Code)
	}
	var s2 map[string]any
	_ = json.Unmarshal(clrRec.Body.Bytes(), &s2)
	if s2["image_gen_api_key_set"] != false {
		t.Fatalf("expected image_gen_api_key_set=false after clear, got %v", s2["image_gen_api_key_set"])
	}
}

func TestP1API_ExposureDTO_RelistRoundHeatmapAndGrowthStats(t *testing.T) {
	srv, router, cfg := setupP1APIServer(t)
	authHeaders := map[string]string{"Authorization": "Bearer " + cfg.APIToken}
	ctx := context.Background()
	cst := time.FixedZone("CST", 8*3600)
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	res, _ := srv.Store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc-exp', 'ExpShop', 'unb=1', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, view_count, want_count, relist_round, created_at, updated_at)
		VALUES (?, 'exp-it-2', 'Relist Round 2 Item', 29.9, 'online', 10, 1, 2, ?, ?)
	`, accID, nowStr, nowStr)

	// Seed consults at 11:00 CST so heatmap recommended_polish_hours includes 10.
	ts11 := db.FormatUTCTime(time.Date(nowUTC.In(cst).Year(), nowUTC.In(cst).Month(), nowUTC.In(cst).Day(), 11, 5, 0, 0, cst).UTC())
	for i := 0; i < 3; i++ {
		_, _ = srv.Store.DB.ExecContext(ctx, `
			INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, last_message_at, created_at, updated_at)
			VALUES (?, ?, 'seller', ?, ?, ?, ?)
		`, accID, fmt.Sprintf("exp-c-%d", i), fmt.Sprintf("exp-b-%d", i), ts11, ts11, ts11)
	}

	_ = db.EnsureAutopilotMigrations(ctx, srv.Store.DB)
	for _, st := range []string{"running", "won", "rolled_back"} {
		_, _ = srv.Store.DB.ExecContext(ctx, `
			INSERT INTO growth_experiments (channel, experiment_type, hypothesis, target_ref, status, created_at, updated_at)
			VALUES ('xianyu', 'low_exposure', 'h', '1:exp-it-2', ?, ?, ?)
		`, st, nowStr, nowStr)
	}
	_, _ = srv.Store.DB.ExecContext(ctx, `
		INSERT INTO optimization_playbooks (channel, pattern_type, title, rule_json, active, created_at, updated_at)
		VALUES ('xianyu', 'copy_seo', 'ActivePB', '{}', 1, ?, ?),
		       ('xianyu', 'copy_seo', 'InactivePB', '{}', 0, ?, ?)
	`, nowStr, nowStr, nowStr, nowStr)

	rec := doP1JSON(t, router, http.MethodGet, "/api/exposure/insights", nil, authHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/exposure/insights = %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Items []struct {
			ItemID      string `json:"item_id"`
			RelistRound int    `json:"relist_round"`
		} `json:"items"`
		RecommendedPolishHours []int `json:"recommended_polish_hours"`
		GrowthExperiments      struct {
			Running         int `json:"running"`
			Won             int `json:"won"`
			RolledBack      int `json:"rolled_back"`
			PlaybooksActive int `json:"playbooks_active"`
		} `json:"growth_experiments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal exposure insights: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].ItemID != "exp-it-2" || resp.Items[0].RelistRound != 2 {
		t.Fatalf("expected relist_round=2 on exposure item, got %+v", resp.Items)
	}
	if len(resp.RecommendedPolishHours) != 1 || resp.RecommendedPolishHours[0] != 10 {
		t.Fatalf("expected recommended_polish_hours=[10] from ComputeHourlyHeatmap, got %v", resp.RecommendedPolishHours)
	}
	if resp.GrowthExperiments.Running != 1 || resp.GrowthExperiments.Won != 1 ||
		resp.GrowthExperiments.RolledBack != 1 || resp.GrowthExperiments.PlaybooksActive != 1 {
		t.Fatalf("unexpected growth_experiments stats: %+v", resp.GrowthExperiments)
	}
}

func TestP1Wiring_MCPNewHandlerWithOptions(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfg := config.DefaultSettings()
	cfg.APIToken = "xy_mcp_options_token_12345"
	cfg.DataDir = t.TempDir()

	notifySvc := notify.NewService(store)
	fulfillSvc := fulfillment.NewService(store)
	wd := &watchdog.Watchdog{Store: store}
	h := mcp.NewHandlerWithOptions(cfg, store, &mcp.HandlerOptions{
		FulfillSvc: fulfillSvc,
		Watchdog:   wd,
		NotifySvc:  notifySvc,
	})

	rec := doP1JSON(t, h, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "run_watchdog",
			"arguments": map[string]any{
				"action":  "run",
				"dry_run": true,
			},
		},
	}, map[string]string{"Authorization": "Bearer " + cfg.APIToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /mcp run_watchdog = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"dry_run":true`) && !strings.Contains(rec.Body.String(), `"dry_run": true`) {
		t.Fatalf("expected dry_run response from wired Watchdog, got %s", rec.Body.String())
	}
}
