package autopilot

import (
	"context"
	"encoding/json"
	"errors"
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

func fakeChineseCopy(_ context.Context, _ xianyu.AIConfig, opp opportunityRow, _ string, _ []StyleReference) (string, string, error) {
	base := truncateRunes(SanitizeListingText(opp.title), 20)
	if countHanRunes(base) < 2 {
		base = "精选数字订阅权益"
	}
	variants := CandidateTitleVariants(base)
	title := variants[int(opp.id)%len(variants)]
	desc := "【核心权益】" + base + "，包含完整在线功能与周期使用权益。\n【适用人群】适合日常学习、效率办公与创作人群。\n【发货与激活步骤】拍下后站内消息及时交付，按指引完成激活。\n【质保说明】首次登录异常可联系站内客服协助核查处理。"
	return title, desc, nil
}

func TestPhaseA5_ExistingPresetReusesExactCopyAndAllLocalImages(t *testing.T) {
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
	_ = os.WriteFile(filepath.Join(uploadsDir, "udemy_1.png"), makeTestPNG(t, 0), 0o644)
	_ = os.WriteFile(filepath.Join(uploadsDir, "udemy_2.png"), makeTestPNG(t, 2), 0o644)

	prodRes, _ := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, supplier_id, upstream_sku, active, created_at, updated_at)
		VALUES ('udemy_preset', 'Udemy 1个月', 'supplier', ?, 'udemy-p', 1, ?, ?)
	`, supID, nowStr, nowStr)
	prodID, _ := prodRes.LastInsertId()

	presetTitle := "Udemy个人版1个月学习卡 2.6万门编程AI课程"
	presetDesc := "【核心权益】畅学 2.6 万门高分课程，支持电脑手机平板。\n【适用人群】适合编程、设计、英语与职场进阶学习者。\n【发货与激活步骤】拍下后站内快速交付，按指引即可登录学习。\n【质保说明】首次登录异常随时站内私信协助处理。"
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, ?, ?, ?, 26.9, '["/uploads/udemy_1.png", "/uploads/udemy_2.png"]', 'preset', 1, ?, ?)
	`, prodID, accID, presetTitle, presetDesc, nowStr, nowStr)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, product_id, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'udemy-p', ?, 'Udemy Personal Plan – 1 Month', 'English description https://drive.google.com/file/d/xyz', 'https://encrypted-tbn0.gstatic.com/timeout.png',
			'udemy', 'edu', 6.04, 37.9, 24.89, 65.67, 1, 'pass', 72.45, 'candidate', ?, ?)
	`, supID, prodID, nowStr, nowStr)

	var gotInput xianyu.PublishInput
	aiCalled := false
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:      func() time.Time { return nowUTC },
		JitterFn:   func(time.Duration) time.Duration { return 0 },
		StaticRoot: staticDir,
		GenerateCopyFn: func(context.Context, xianyu.AIConfig, opportunityRow, string, []StyleReference) (string, string, error) {
			aiCalled = true
			return "", "", errors.New("must not call AI when Chinese preset exists")
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		PublishFn: func(_ context.Context, _ string, input xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
			gotInput = input
			return &xianyu.PublishResult{Success: true, ItemID: "udemy-multi-img-1"}
		},
	})
	if err != nil || rep.Published != 1 {
		t.Fatalf("expected 1 published, got rep=%+v err=%v", rep, err)
	}
	if aiCalled {
		t.Fatalf("must reuse existing preset copy instead of invoking AI")
	}
	if gotInput.Title != truncateRunes(presetTitle, 30) || gotInput.Description != presetDesc {
		t.Fatalf("expected exact preset copy reused, got title=%q desc=%q", gotInput.Title, gotInput.Description)
	}
	if len(gotInput.ImagePaths) != 2 {
		t.Fatalf("expected ALL 2 preset local images uploaded, got %d: %v", len(gotInput.ImagePaths), gotInput.ImagePaths)
	}
	var savedImgsJSON string
	_ = store.DB.QueryRowContext(ctx, `SELECT image_urls_json FROM platform_items WHERE item_id = 'udemy-multi-img-1'`).Scan(&savedImgsJSON)
	var savedImgs []string
	_ = json.Unmarshal([]byte(savedImgsJSON), &savedImgs)
	if len(savedImgs) != 2 {
		t.Fatalf("expected platform_items.image_urls_json to record 2 images, got %s", savedImgsJSON)
	}
}

func TestPhaseA5_NewSKUStyleRefsAndNoEnglishFallback(t *testing.T) {
	ctx := context.Background()
	store, accID, supID := setupAutolistTestDB(t)
	nowUTC := time.Date(2026, 12, 20, 14, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(nowUTC)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_daily_cap", "5")

	// Seed an existing Chinese preset used as Few-Shot style reference.
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (account_id, title, description, price, image_paths, status, is_preset, created_at, updated_at)
		VALUES (?, 'Notion专业版年度会员 效率协作笔记工具', '【核心权益】解锁无限页面与团队协作空间。\n【适用人群】适合学生与职场人士记录知识库。\n【发货与激活步骤】拍下后站内快速交付。\n【质保说明】首登异常随时联系站内客服。', 19.9, '[]', 'preset', 1, ?, ?)
	`, accID, nowStr, nowStr)

	tutorialSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><style>body{color:red}</style><script>alert(1)</script></head><body><h1>Login Guide</h1><p>Step 1: Open the official portal and sign in with your delivered credentials. More info https://evil.example.com/x</p></body></html>`))
	}))
	defer tutorialSrv.Close()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, status, created_at, updated_at
		) VALUES (?, 'new-en-sku', 'Coursera Plus 1 Month', 'Unlimited courses. Guide: `+tutorialSrv.URL+`', 'https://img.example.com/c.png',
			'coursera', 'edu', 8.0, 39.9, 22.0, 55.0, 1, 'pass', 88, 'candidate', ?, ?)
	`, supID, nowStr, nowStr)

	staticDir := t.TempDir()
	// 1. AI failure MUST skip publishing (never fall back to English!) and record reject_reason.
	pubCalls := 0
	repFail, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:           func() time.Time { return nowUTC },
		StaticRoot:      staticDir,
		LinkExtractOpts: LinkExtractOptions{HTTPClient: tutorialSrv.Client(), AllowPrivate: true},
		GenerateCopyFn: func(context.Context, xianyu.AIConfig, opportunityRow, string, []StyleReference) (string, string, error) {
			return "", "", errors.New("API timeout")
		},
		PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalls++
			return &xianyu.PublishResult{Success: true, ItemID: "must-not"}
		},
	})
	if err != nil || pubCalls != 0 || repFail.Published != 0 {
		t.Fatalf("expected skip on AI failure with zero publishes, got rep=%+v err=%v calls=%d", repFail, err, pubCalls)
	}
	var failReason string
	_ = store.DB.QueryRowContext(ctx, `SELECT reject_reason FROM opportunity_pool WHERE upstream_sku = 'new-en-sku'`).Scan(&failReason)
	if !strings.Contains(failReason, "文案未就绪") {
		t.Fatalf("expected visible reject_reason when AI fails, got %q", failReason)
	}

	// 2. Mock AI receives styleRefs + extracted link text -> publishes natural Chinese copy & saves faq_guide.
	var seenStyleCount int
	var seenExtra string
	var publishedDesc string
	repOK, errOK := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:           func() time.Time { return nowUTC },
		JitterFn:        func(time.Duration) time.Duration { return 0 },
		StaticRoot:      staticDir,
		LinkExtractOpts: LinkExtractOptions{HTTPClient: tutorialSrv.Client(), AllowPrivate: true},
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 1), ".png", nil
		},
		ExistingImageHashesFn: func(context.Context, int64) ([]uint64, error) { return nil, nil },
		GenerateCopyFn: func(_ context.Context, _ xianyu.AIConfig, _ opportunityRow, extra string, refs []StyleReference) (string, string, error) {
			seenStyleCount = len(refs)
			seenExtra = extra
			return "Coursera在线学习会员1个月 编程商业课程畅学",
				"【核心权益】畅学全球名校精选在线课程与项目实战。\n【适用人群】适合编程、数据与职场技能提升人群。\n【发货与激活步骤】拍下后站内交付登录指引，按步骤打开官网登录即可学习。\n【质保说明】首登异常联系站内客服协助处理。",
				nil
		},
		PublishFn: func(_ context.Context, _ string, input xianyu.PublishInput, _ *xianyu.MTOPOptions) *xianyu.PublishResult {
			publishedDesc = input.Description
			return &xianyu.PublishResult{Success: true, ItemID: "coursera-zh-1"}
		},
	})
	if errOK != nil || repOK.Published != 1 {
		t.Fatalf("expected 1 Chinese published, got rep=%+v err=%v", repOK, errOK)
	}
	if seenStyleCount != 1 {
		t.Fatalf("expected 1 Chinese style reference passed to AI, got %d", seenStyleCount)
	}
	if !strings.Contains(seenExtra, "official portal") || strings.Contains(seenExtra, "https://") || strings.Contains(seenExtra, "alert(1)") {
		t.Fatalf("expected clean extracted link text with scripts/URLs stripped, got %q", seenExtra)
	}
	if strings.Contains(publishedDesc, "http://") || strings.Contains(publishedDesc, "https://") {
		t.Fatalf("final published desc must contain zero URLs, got %q", publishedDesc)
	}
	var savedFAQ string
	_ = store.DB.QueryRowContext(ctx, `SELECT faq_guide FROM products WHERE upstream_sku = 'new-en-sku'`).Scan(&savedFAQ)
	if !strings.Contains(savedFAQ, "official portal") {
		t.Fatalf("expected extracted link context saved into products.faq_guide, got %q", savedFAQ)
	}
}

func TestPhaseA5_LinkExtractorHTMLBinaryTimeoutAndDocsURL(t *testing.T) {
	if got := normalizeDocsExportURL("https://docs.google.com/document/d/1AbC_xyz-99/edit?usp=sharing"); got != "https://docs.google.com/document/d/1AbC_xyz-99/export?format=txt" {
		t.Fatalf("unexpected google docs export url: %s", got)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/text", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Step 1 login guide. Visit https://strip-me.example.com for more details."))
	})
	mux.HandleFunc("/video", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p'})
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(10 * time.Second):
		case <-r.Context().Done():
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Text extraction strips embedded URL.
	txt, _ := ExtractExternalLinksContext(context.Background(), "See "+srv.URL+"/text", LinkExtractOptions{
		HTTPClient:   srv.Client(),
		AllowPrivate: true,
	})
	if !strings.Contains(txt, "Step 1 login guide") || strings.Contains(txt, "https://") {
		t.Fatalf("unexpected extracted plain text: %q", txt)
	}

	// Binary/video safely skipped with warning.
	binTxt, binWarn := ExtractExternalLinksContext(context.Background(), "Video "+srv.URL+"/video", LinkExtractOptions{
		HTTPClient:   srv.Client(),
		AllowPrivate: true,
	})
	if binTxt != "" || len(binWarn) == 0 {
		t.Fatalf("expected binary video skipped with warning, got txt=%q warns=%v", binTxt, binWarn)
	}

	// Timeout safely skipped without blocking.
	shortCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	slowTxt, slowWarn := ExtractExternalLinksContext(shortCtx, "Slow "+srv.URL+"/slow", LinkExtractOptions{
		HTTPClient:   srv.Client(),
		AllowPrivate: true,
	})
	if slowTxt != "" || len(slowWarn) == 0 {
		t.Fatalf("expected timeout skipped safely with warning, got txt=%q warns=%v", slowTxt, slowWarn)
	}

	// Excessively English text detection rejects English, accepts natural Chinese with brand names.
	if !HasExcessiveUntranslatedEnglish("Udemy Personal Plan – 1 Month", "Unlimited access to 26,000+ curated courses in Programming, IT, AI, Business, Design.") {
		t.Fatalf("expected English listing flagged")
	}
	if HasExcessiveUntranslatedEnglish("Udemy个人版1个月学习卡", "【核心权益】畅学 2.6 万门编程、AI 与设计精品课，拍下后站内消息及时交付。") {
		t.Fatalf("expected natural Chinese listing with brand name accepted")
	}
}
