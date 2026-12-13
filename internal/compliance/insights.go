package compliance

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

var englishTokenRe = regexp.MustCompile(`[A-Za-z0-9+]{2,20}`)

var auditStopwords = map[string]bool{
	"全新": true, "正版": true, "闲鱼": true, "现货": true, "包邮": true,
	"支持": true, "可用": true, "使用": true, "服务": true, "体验": true,
	"个人": true, "独享": true, "专业": true, "会员": true, "订阅": true,
	"月卡": true, "年卡": true, "天卡": true, "周卡": true, "季卡": true,
	"代充": true, "代购": true, "开通": true, "充值": true, "账号": true,
	"官方": true, "稳定": true, "高速": true, "快速": true, "售后": true,
	"质保": true, "无忧": true, "平台": true, "担保": true, "私信": true,
	"拍下": true, "发货": true, "交付": true, "说明": true, "详见": true,
	"详情": true, "工具": true, "助手": true, "软件": true, "系统": true,
	"方案": true, "配置": true, "学习": true, "效率": true, "办公": true,
	"写作": true, "编程": true, "代码": true, "智能": true, "升级": true,
	"续费": true, "套餐": true, "版本": true, "标准": true, "高级": true,
	"企业": true, "团队": true, "家庭": true, "学生": true, "教育": true,
	"1个月": true, "30天": true, "365天": true, "pro": true, "plus": true,
	"max": true, "vip": true, "ai": true, "app": true, "ios": true,
	"mac": true, "win": true, "pc": true, "web": true, "api": true,
	"24h": true, "100": true,
}

// AnalyzeStoreAuditDiff compares online vs auditing/offline platform_items in the local store,
// diagnoses auditing/offline items with active compliance rules, and extracts candidate terms
// that appear in auditing items (auditing_count >= 1) but never in online items (online_count == 0).
func AnalyzeStoreAuditDiff(ctx context.Context, store *db.Store, accountID *int64) (types.AuditInsightsResult, error) {
	result := types.AuditInsightsResult{
		DiagnosedItems: []types.AuditingItemDiagnosis{},
		CandidateTerms: []types.AuditCandidateTerm{},
	}
	if store == nil || store.DB == nil {
		return result, nil
	}
	if err := EnsureDefaultRules(ctx, store); err != nil {
		return result, err
	}
	activeRules, err := LoadActiveRules(ctx, store)
	if err != nil {
		return result, err
	}

	// Build set of existing rule/whitelist terms (lowercased) so we don't re-suggest them.
	existingTerms := make(map[string]bool, len(activeRules))
	allRuleRows, err := ListRules(ctx, store, "all")
	if err == nil {
		for _, r := range allRuleRows {
			existingTerms[strings.ToLower(strings.TrimSpace(r.Term))] = true
		}
	}

	query := `
		SELECT item_id, account_id, title, description, status
		FROM platform_items
		WHERE status IN ('online', 'auditing', 'offline')
	`
	var qArgs []any
	if accountID != nil && *accountID > 0 {
		query += ` AND account_id = ?`
		qArgs = append(qArgs, *accountID)
	}
	query += ` ORDER BY updated_at DESC, id DESC`

	rows, err := store.Reader().QueryContext(ctx, query, qArgs...)
	if err != nil {
		return result, err
	}
	defer rows.Close()

	type tokenStat struct {
		display       string
		auditingItems map[string]bool
		onlineItems   map[string]bool
		samples       []string
		sampleSeen    map[string]bool
	}
	stats := make(map[string]*tokenStat)

	ensureStat := func(key, display string) *tokenStat {
		st, ok := stats[key]
		if !ok {
			st = &tokenStat{
				display:       display,
				auditingItems: make(map[string]bool),
				onlineItems:   make(map[string]bool),
				sampleSeen:    make(map[string]bool),
			}
			stats[key] = st
		}
		return st
	}

	for rows.Next() {
		var (
			itemID, title, desc, status string
			accID                       int64
		)
		if err := rows.Scan(&itemID, &accID, &title, &desc, &status); err != nil {
			return result, err
		}
		switch status {
		case "online":
			result.OnlineCount++
			for _, tok := range extractTitleTokens(title) {
				key := strings.ToLower(tok)
				st := ensureStat(key, tok)
				st.onlineItems[itemID] = true
			}
		case "auditing":
			result.AuditingCount++
			scanRes := ScanContentWithRules(title, desc, activeRules)
			result.DiagnosedItems = append(result.DiagnosedItems, types.AuditingItemDiagnosis{
				ItemID:    itemID,
				AccountID: accID,
				Title:     title,
				Status:    status,
				Score:     scanRes.Score,
				Verdict:   scanRes.Verdict,
				Hits:      scanRes.Hits,
			})
			for _, tok := range extractTitleTokens(title) {
				key := strings.ToLower(tok)
				st := ensureStat(key, tok)
				st.auditingItems[itemID] = true
				if len(st.samples) < 3 && !st.sampleSeen[title] {
					st.sampleSeen[title] = true
					st.samples = append(st.samples, title)
				}
			}
		case "offline":
			result.OfflineCount++
			scanRes := ScanContentWithRules(title, desc, activeRules)
			if len(scanRes.Hits) > 0 {
				result.DiagnosedItems = append(result.DiagnosedItems, types.AuditingItemDiagnosis{
					ItemID:    itemID,
					AccountID: accID,
					Title:     title,
					Status:    status,
					Score:     scanRes.Score,
					Verdict:   scanRes.Verdict,
					Hits:      scanRes.Hits,
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}

	for key, st := range stats {
		if len(st.auditingItems) < 1 || len(st.onlineItems) > 0 {
			continue
		}
		if existingTerms[key] || auditStopwords[key] || isPureDigitsOrSymbols(key) {
			continue
		}
		result.CandidateTerms = append(result.CandidateTerms, types.AuditCandidateTerm{
			Term:          st.display,
			AuditingCount: len(st.auditingItems),
			OnlineCount:   0,
			SampleTitles:  st.samples,
		})
	}

	sort.Slice(result.CandidateTerms, func(i, j int) bool {
		a, b := result.CandidateTerms[i], result.CandidateTerms[j]
		if a.AuditingCount != b.AuditingCount {
			return a.AuditingCount > b.AuditingCount
		}
		// Prefer English/brand-like tokens or longer phrases
		la, lb := len([]rune(a.Term)), len([]rune(b.Term))
		if la != lb {
			return la > lb
		}
		return a.Term < b.Term
	})
	if len(result.CandidateTerms) > 30 {
		result.CandidateTerms = result.CandidateTerms[:30]
	}

	return result, nil
}

// extractTitleTokens extracts English tokens ([A-Za-z0-9+]{2,20}) and Chinese 2-4 rune phrases.
func extractTitleTokens(title string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		lower := strings.ToLower(tok)
		if seen[lower] || auditStopwords[lower] || isPureDigitsOrSymbols(lower) {
			return
		}
		seen[lower] = true
		out = append(out, tok)
	}

	// 1. English / alphanumeric tokens
	for _, m := range englishTokenRe.FindAllString(title, -1) {
		if hasASCIILetter([]rune(m)) {
			add(m)
		}
	}

	// 2. Contiguous Chinese runs -> 2..4 rune n-grams
	var hanRun []rune
	flushRun := func() {
		n := len(hanRun)
		if n >= 2 {
			for i := 0; i < n; i++ {
				for l := 2; l <= 4 && i+l <= n; l++ {
					add(string(hanRun[i : i+l]))
				}
			}
		}
		hanRun = hanRun[:0]
	}
	for _, r := range title {
		if unicode.Is(unicode.Han, r) {
			hanRun = append(hanRun, r)
		} else {
			flushRun()
		}
	}
	flushRun()

	return out
}

func isPureDigitsOrSymbols(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.Is(unicode.Han, r) {
			return false
		}
	}
	return true
}
