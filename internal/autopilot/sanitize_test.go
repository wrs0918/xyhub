package autopilot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestSanitizeListingText_StripsURLsDriveAndContacts(t *testing.T) {
	raw := "Udemy Personal Plan 1 Month\n" +
		"Unlimited access to 26,000+ courses.\n" +
		"How to login Video : https://drive.google.com/file/d/1tRCKMrA85MOWafeyslLR3vFKJOBzNw64/view?usp=sharing\n" +
		"备用网盘：pan.baidu.com/s/1abcDEF234\n" +
		"详情见 https://example.com/guide?a=1 或 www.foo-bar.cn/help\n" +
		"邮箱联系 support@example.com\n" +
		"微信：my_wx_8888 QQ号: 123456789 电话: 13800138000"

	got := SanitizeListingText(raw)
	for _, forbidden := range []string{
		"http://", "https://", "drive.google.com", "pan.baidu.com", "www.foo-bar.cn",
		"support@example.com", "my_wx_8888", "123456789", "13800138000", "How to login Video",
	} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("expected %q stripped from sanitized text, got:\n%s", forbidden, got)
		}
	}
	if !strings.Contains(got, "26,000+ courses") {
		t.Fatalf("expected legitimate description content preserved, got:\n%s", got)
	}
}

func TestComplianceReeval_BlocksExistingProxyCandidateAndNeverLists(t *testing.T) {
	ctx := context.Background()
	store, _, supID := setupAutolistTestDB(t)
	nowUTC := time.Date(2026, 12, 20, 12, 0, 0, 0, cstZone).UTC()
	nowStr := db.FormatUTCTime(nowUTC)
	if err := compliance.EnsureDefaultRules(ctx, store); err != nil {
		t.Fatalf("seed compliance rules: %v", err)
	}

	// Simulate legacy #35 Premium Rotating Proxy stored with stale compliance_status='pass'.
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO opportunity_pool (
			supplier_id, upstream_sku, title, description, image_url,
			category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny, est_margin_pct,
			in_stock, compliance_status, score, score_breakdown_json, status, reject_reason, created_at, updated_at
		) VALUES (
			?, 'proxy-35', 'Premium Rotating Proxy', 'Residential IP pool', 'https://img.example.com/p.png',
			'premium', 'account', 5, 39.9, 25, 62,
			1, 'pass', 74.0, '{"total_score":74}', 'candidate', '', ?, ?
		)
	`, supID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert proxy-35: %v", err)
	}

	// 1. ReevaluateExistingCompliance downgrades proxy-35 to rejected + compliance_status='block' + score=0.
	blockedCnt, err := ReevaluateExistingCompliance(ctx, store, nil)
	if err != nil || blockedCnt != 1 {
		t.Fatalf("expected 1 newly blocked row, got cnt=%d err=%v", blockedCnt, err)
	}
	var status, compStatus, reason string
	var score float64
	_ = store.DB.QueryRowContext(ctx, `
		SELECT status, compliance_status, score, reject_reason FROM opportunity_pool WHERE upstream_sku = 'proxy-35'
	`).Scan(&status, &compStatus, &score, &reason)
	if status != StatusRejected || compStatus != "block" || score != 0 || !strings.Contains(strings.ToLower(reason), "proxy") {
		t.Fatalf("unexpected proxy-35 after re-eval: status=%s comp=%s score=%v reason=%q", status, compStatus, score, reason)
	}

	// 2. Even if someone forces it back to 'candidate', RunAutolistTick MUST reject before PublishFn!
	_, _ = store.DB.ExecContext(ctx, `UPDATE opportunity_pool SET status = 'candidate', compliance_status = 'pass' WHERE upstream_sku = 'proxy-35'`)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")
	pubCalls := 0
	rep, err := RunAutolistTick(ctx, store, AutolistTickOptions{
		NowFn:      func() time.Time { return nowUTC },
		StaticRoot: t.TempDir(),
		LoadImageFn: func(context.Context, string) ([]byte, string, error) {
			return makeTestPNG(t, 0), ".png", nil
		},
		PublishFn: func(context.Context, string, xianyu.PublishInput, *xianyu.MTOPOptions) *xianyu.PublishResult {
			pubCalls++
			return &xianyu.PublishResult{Success: true, ItemID: "must-not-publish"}
		},
	})
	if err != nil || pubCalls != 0 || rep.Published != 0 || rep.Rejected != 1 {
		t.Fatalf("proxy SKU must never publish, got rep=%+v err=%v calls=%d", rep, err, pubCalls)
	}
}
