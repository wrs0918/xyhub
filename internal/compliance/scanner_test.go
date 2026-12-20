package compliance

import (
	"context"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestScanContent_CleanPass(t *testing.T) {
	res := ScanContent("AI智能效率工具 独享体验方案 30天", "拍下后站内私信交付，全程闲鱼平台担保，质保说明见详情。")
	if res.Verdict != VerdictPass || !res.Passed || res.Score != 100 || len(res.Hits) != 0 {
		t.Fatalf("expected clean pass, got %+v", res)
	}
	if res.SanitizedTitle != "AI智能效率工具 独享体验方案 30天" {
		t.Fatalf("unexpected sanitized title: %q", res.SanitizedTitle)
	}
}

func TestScanContent_AllFourBuckets(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		desc        string
		wantBucket  string
		wantVerdict string
		wantPassed  bool
	}{
		{
			name:        "redline VPN",
			title:       "高速稳定VPN翻墙节点",
			desc:        "不限流量",
			wantBucket:  BucketRedline,
			wantVerdict: VerdictBlock,
			wantPassed:  false,
		},
		{
			name:        "traffic diversion",
			title:       "数字权益服务",
			desc:        "请加V联系或扫码拍另一个链接发你",
			wantBucket:  BucketTrafficDiversion,
			wantVerdict: VerdictBlock,
			wantPassed:  false,
		},
		{
			name:        "exaggeration",
			title:       "永久不掉 成品号 自动发货",
			desc:        "提供邮箱密码和2FA，绝对稳定",
			wantBucket:  BucketExaggeration,
			wantVerdict: VerdictWarn,
			wantPassed:  true,
		},
		{
			name:        "ai search blocked case-insensitive",
			title:       "chatgpt Plus 会员代办",
			desc:        "支持 claude 与 grammarly 体验",
			wantBucket:  BucketAISearchBlocked,
			wantVerdict: VerdictWarn,
			wantPassed:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := ScanContent(tc.title, tc.desc)
			if res.Verdict != tc.wantVerdict {
				t.Fatalf("verdict=%s, want %s (hits=%+v)", res.Verdict, tc.wantVerdict, res.Hits)
			}
			if res.Passed != tc.wantPassed {
				t.Fatalf("passed=%v, want %v", res.Passed, tc.wantPassed)
			}
			foundBucket := false
			for _, h := range res.Hits {
				if h.Category == tc.wantBucket {
					foundBucket = true
				}
				if h.Suggestion == "" {
					t.Errorf("hit %q missing suggestion", h.Term)
				}
				if h.MatchedText == "" {
					t.Errorf("hit %q missing matched_text", h.Term)
				}
				if h.EvidenceSource == "" {
					t.Errorf("hit %q missing evidence_source", h.Term)
				}
			}
			if !foundBucket {
				t.Fatalf("expected bucket %s in hits: %+v", tc.wantBucket, res.Hits)
			}
			if res.Score >= 100 {
				t.Fatalf("expected score penalty, got %d", res.Score)
			}
		})
	}
}

func TestScanContent_ToDTO(t *testing.T) {
	res := ScanContent("Grok 会员", "官方直充")
	dto := res.ToDTO()
	if dto.Score != res.Score || len(dto.Hits) != len(res.Hits) || dto.Passed != res.Passed {
		t.Fatalf("DTO mismatch: %+v vs %+v", dto, res)
	}
	if dto.SanitizedTitle != "智能检索助手 会员" || dto.SanitizedDescription != "正规权益开通" {
		t.Fatalf("unexpected DTO sanitized fields: title=%q desc=%q", dto.SanitizedTitle, dto.SanitizedDescription)
	}
}

func TestScanContent_ASCIIWordBoundaries(t *testing.T) {
	// False positives that MUST NOT match
	cleanRes := ScanContent(
		"支持 AVX512 指令集 tokenize 处理",
		"编码 aqqb 与 sha2fa 校验模块",
	)
	if len(cleanRes.Hits) != 0 {
		t.Fatalf("expected 0 hits for embedded ASCII substrings, got %+v", cleanRes.Hits)
	}

	// True positives that MUST match
	hitRes := ScanContent(
		"加VX123 联系看 Claude Token额度",
		"账号带2FA验证，支持ChatGPT体验",
	)
	found := map[string]bool{}
	for _, h := range hitRes.Hits {
		found[h.Term] = true
	}
	for _, want := range []string{"VX", "Claude", "Token", "2FA", "ChatGPT"} {
		if !found[want] {
			t.Errorf("expected term %q to match, got hits=%+v", want, hitRes.Hits)
		}
	}
	// ChatGPT should NOT double-match GPT because 't' precedes 'G'
	if found["GPT"] {
		t.Errorf("expected GPT NOT to double-match inside ChatGPT, hits=%+v", hitRes.Hits)
	}
}

func TestScanContent_WhitelistMaskingAndSanitize(t *testing.T) {
	rules := append(DefaultRules(), Rule{
		Term:           "Claude Pro",
		Mode:           ModeWhitelist,
		Category:       BucketCustom,
		Severity:       "low",
		Penalty:        0,
		EvidenceSource: EvidenceCustom,
		Enabled:        true,
	})

	res := ScanContentWithRules(
		"Claude Pro 成品号   VPN   秒发",
		"支持加V沟通\n官方直充  不掉",
		rules,
	)

	// "Claude" inside "Claude Pro" must be masked out!
	for _, h := range res.Hits {
		if h.Term == "Claude" {
			t.Fatalf("expected Claude to be masked by whitelist 'Claude Pro', hits=%+v", res.Hits)
		}
	}

	// Verify clean drop-in sanitization and whitespace collapsing
	wantTitle := "Claude Pro 个人独立版 在线即发"
	if res.SanitizedTitle != wantTitle {
		t.Fatalf("SanitizedTitle = %q, want %q", res.SanitizedTitle, wantTitle)
	}
	wantDesc := "支持站内私信沟通\n正规权益开通 稳定可用"
	if res.SanitizedDescription != wantDesc {
		t.Fatalf("SanitizedDescription = %q, want %q", res.SanitizedDescription, wantDesc)
	}
}

func TestComplianceStore_SeedCRUDAndScan(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := EnsureDefaultRules(ctx, store); err != nil {
		t.Fatalf("first EnsureDefaultRules: %v", err)
	}
	if err := EnsureDefaultRules(ctx, store); err != nil {
		t.Fatalf("second EnsureDefaultRules (idempotent): %v", err)
	}

	all, err := ListRules(ctx, store, "all")
	if err != nil {
		t.Fatalf("ListRules: %v", err)
	}
	if len(all) != 55 {
		t.Fatalf("expected 55 default rules, got %d", len(all))
	}

	// Verify newly added proxy/VPN-adjacent redline rules hard-block without false-positive on "approx".
	for _, bad := range []string{
		"Premium Rotating Proxy",
		"Residential Proxy 1GB",
		"海外住宅代理月卡",
		"优质代理IP",
		"动态代理/静态IP/IP池",
		"Clash 配置文件",
		"V2Ray 订阅",
		"Shadowsocks 节点",
		"科学上网工具",
	} {
		r := ScanContent(bad, "")
		if r.Verdict != VerdictBlock || r.Passed {
			t.Fatalf("expected %q to be blocked, got verdict=%s passed=%v", bad, r.Verdict, r.Passed)
		}
	}
	clean := ScanContent("Udemy Personal Plan 1个月", "Approx 26000 courses")
	if !clean.Passed || clean.Verdict != VerdictPass {
		t.Fatalf("expected clean title/desc to pass, got %+v", clean)
	}

	// Upsert a custom rule
	created, err := UpsertRule(ctx, store, UpsertRuleInput{
		Term:           "Cursor Pro",
		Mode:           ModeRule,
		Category:       BucketAISearchBlocked,
		Severity:       "medium",
		Replacement:    "AI代码编辑器",
		Reason:         "实测搜索0条",
		EvidenceSource: EvidenceSearchVerified,
	})
	if err != nil || created.ID == 0 {
		t.Fatalf("UpsertRule failed: %+v err=%v", created, err)
	}

	has, err := HasRuleTerm(ctx, store, "cursor pro")
	if err != nil || !has {
		t.Fatalf("expected HasRuleTerm true, got has=%v err=%v", has, err)
	}

	// Scan with store should detect custom rule
	scan1, err := ScanContentWithStore(ctx, store, "Cursor Pro 独享月卡", "")
	if err != nil {
		t.Fatalf("ScanContentWithStore: %v", err)
	}
	if len(scan1.Hits) != 1 || scan1.SanitizedTitle != "AI代码编辑器 独享月卡" {
		t.Fatalf("unexpected scan1 result: %+v", scan1)
	}

	// Patch to disable
	disabled := false
	patched, err := PatchRule(ctx, store, created.ID, PatchRuleInput{Enabled: &disabled})
	if err != nil || patched.Enabled {
		t.Fatalf("PatchRule disable failed: %+v err=%v", patched, err)
	}
	scan2, err := ScanContentWithStore(ctx, store, "Cursor Pro 独享月卡", "")
	if err != nil {
		t.Fatalf("ScanContentWithStore after disable: %v", err)
	}
	if len(scan2.Hits) != 0 {
		t.Fatalf("expected 0 hits after disabling rule, got %+v", scan2.Hits)
	}

	// Delete custom rule
	deleted, err := DeleteRule(ctx, store, created.ID)
	if err != nil || !deleted {
		t.Fatalf("DeleteRule failed: deleted=%v err=%v", deleted, err)
	}
}

func TestAnalyzeStoreAuditDiff(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = store.Close() }()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, created_at, updated_at)
		VALUES ('acc1', '测试号', 'unb=123', 'personal', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	items := []struct {
		id     string
		title  string
		desc   string
		status string
	}{
		{"i1", "AI智能办公助手 30天独享体验", "站内交付", "online"},
		{"i2", "AI智能写作工具 个人专业版", "站内交付", "online"},
		{"i3", "Perplexity 独享成品号 秘钥直登", "自动发货", "auditing"},
		{"i4", "Perplexity 高级版 秘钥分享", "拍下即发", "auditing"},
		{"i5", "ChatGPT 会员体验", "支持使用", "offline"},
	}
	for _, it := range items {
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (account_id, item_id, title, description, price_cny, quantity, status, synced_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, 19.9, 1, ?, ?, ?, ?)
		`, accID, it.id, it.title, it.desc, it.status, nowStr, nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert item %s: %v", it.id, err)
		}
	}

	insights, err := AnalyzeStoreAuditDiff(ctx, store, &accID)
	if err != nil {
		t.Fatalf("AnalyzeStoreAuditDiff: %v", err)
	}
	if insights.OnlineCount != 2 || insights.AuditingCount != 2 || insights.OfflineCount != 1 {
		t.Fatalf("unexpected counts: %+v", insights)
	}
	// DiagnosedItems should include both auditing items + the offline item with ChatGPT hit
	if len(insights.DiagnosedItems) != 3 {
		t.Fatalf("expected 3 diagnosed items, got %d: %+v", len(insights.DiagnosedItems), insights.DiagnosedItems)
	}

	// CandidateTerms should surface "Perplexity" (auditing_count=2, online_count=0) and NOT "成品号" (already in rules)
	foundPerplexity := false
	for _, cand := range insights.CandidateTerms {
		if strings.EqualFold(cand.Term, "Perplexity") {
			foundPerplexity = true
			if cand.AuditingCount != 2 || cand.OnlineCount != 0 || len(cand.SampleTitles) != 2 {
				t.Fatalf("unexpected Perplexity candidate: %+v", cand)
			}
		}
		if cand.Term == "成品号" {
			t.Fatalf("existing rule term '成品号' should not appear in candidates")
		}
	}
	if !foundPerplexity {
		t.Fatalf("expected Perplexity in candidate terms, got %+v", insights.CandidateTerms)
	}
}
