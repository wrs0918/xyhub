package compliance

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

const (
	BucketRedline          = "redline"
	BucketTrafficDiversion = "traffic_diversion"
	BucketExaggeration     = "exaggeration"
	BucketAISearchBlocked  = "ai_search_blocked"
	BucketCustom           = "custom"

	VerdictPass  = "pass"
	VerdictWarn  = "warn"
	VerdictBlock = "block"

	ModeRule      = "rule"
	ModeWhitelist = "whitelist"

	EvidenceOfficialRule   = "official_rule"
	EvidenceSearchVerified = "search_verified"
	EvidenceAuditLearned   = "audit_learned"
	EvidenceCustom         = "custom"
)

// Rule is a single compliance rule or whitelist phrase used by the scanner.
type Rule struct {
	ID             int64
	Term           string
	Mode           string // rule | whitelist
	Category       string
	Severity       string // high | medium | low
	Penalty        int
	Replacement    string
	Reason         string
	EvidenceSource string // official_rule | search_verified | audit_learned | custom
	Enabled        bool
}

// ScanResult extends types.ComplianceScanResult with an explicit pass/warn/block verdict.
type ScanResult struct {
	Passed               bool                  `json:"passed"`
	Verdict              string                `json:"verdict"` // pass | warn | block
	Score                int                   `json:"score"`   // 0-100
	Hits                 []types.ComplianceHit `json:"hits"`
	Warnings             []string              `json:"warnings,omitempty"`
	SanitizedTitle       string                `json:"sanitized_title"`
	SanitizedDescription string                `json:"sanitized_description"`
}

// ToDTO converts ScanResult into the shared types.ComplianceScanResult DTO.
func (r ScanResult) ToDTO() types.ComplianceScanResult {
	return types.ComplianceScanResult{
		Passed:               r.Passed,
		Score:                r.Score,
		Hits:                 r.Hits,
		Warnings:             r.Warnings,
		SanitizedTitle:       r.SanitizedTitle,
		SanitizedDescription: r.SanitizedDescription,
	}
}

// DefaultRules returns the 55 built-in Xianyu compliance rules with clean drop-in replacements.
func DefaultRules() []Rule {
	return []Rule{
		// 1. Redline (platform ban / legal redline) — 27 rules
		{Term: "VPN", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理类商品，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "Proxy", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理类商品，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "Rotating Proxy", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售动态/轮换代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "Residential Proxy", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售住宅代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "住宅代理", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "代理IP", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售代理IP类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "动态代理", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售动态代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "静态IP", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售静态IP代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "IP池", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售IP池代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "机场", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "涉网络代理红线词，严禁发布，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "梯子", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "涉网络代理红线词，严禁发布，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "节点", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "线路配置", Reason: "易触发网络代理风控，建议替换为「线路配置」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "翻墙", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售词，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "科学上网", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "魔法上网", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理类商品，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "Shadowsocks", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理工具，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "SSR", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理工具，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "V2Ray", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理工具，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "VMess", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理协议，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "VLESS", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理协议，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "Trojan", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理协议，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "Clash", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理工具，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "WireGuard", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售网络代理协议，严禁发布", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "破解", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "涉盗版侵权红线词，请直接删除并仅描述正版权益", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "盗版", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "涉盗版侵权红线词，请直接删除并仅描述正版权益", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "外挂", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "平台红线禁售词，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "黑卡", Mode: ModeRule, Category: BucketRedline, Severity: "high", Penalty: 50, Replacement: "", Reason: "涉违规支付红线词，请直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},

		// 2. Traffic diversion (off-platform contact / payment) — 9 rules
		{Term: "加V", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内私信", Reason: "站外引流敏感词，极易触发封号/下架，改为「站内私信」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "微信", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内私信", Reason: "站外引流敏感词，改为「站内私信」保持平台担保", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "VX", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内私信", Reason: "站外引流变体词，改为「站内私信」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "V信", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内私信", Reason: "站外引流变体词，改为「站内私信」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "QQ", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内私信", Reason: "站外引流敏感词，改为「站内私信」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "扫码", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "", Reason: "扫码引导易触发站外引流风控，建议直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "站外", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内交付", Reason: "站外交易提示词，改为「站内交付」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "链接发你", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "站内交付", Reason: "外链引导话术，改为「站内交付」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "拍另一个", Mode: ModeRule, Category: BucketTrafficDiversion, Severity: "high", Penalty: 40, Replacement: "", Reason: "诱导跳转拍单易触发风控，建议直接删除", EvidenceSource: EvidenceOfficialRule, Enabled: true},

		// 3. Exaggeration / sensitive virtual-goods wording — 12 rules
		{Term: "官方直充", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "正规权益开通", Reason: "虚拟直充表述易触发品牌审核，改为「正规权益开通」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "永久", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "按周期使用", Reason: "极限承诺词易引发售后纠纷与审核拦截，改为「按周期使用」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "终身", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "按周期使用", Reason: "极限承诺词易触发广告法/平台审核，改为「按周期使用」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "绝对稳定", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "稳定可用", Reason: "绝对化极限用语，改为「稳定可用」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "不掉", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "稳定可用", Reason: "绝对化售后承诺易引发纠纷，改为「稳定可用」", EvidenceSource: EvidenceOfficialRule, Enabled: true},
		{Term: "秒发", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "在线即发", Reason: "虚拟品高频卡审词，改为「在线即发」", EvidenceSource: EvidenceAuditLearned, Enabled: true},
		{Term: "自动发货", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "快速交付", Reason: "虚拟品高频卡审词，改为「快速交付」", EvidenceSource: EvidenceAuditLearned, Enabled: true},
		{Term: "成品号", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "个人独立版", Reason: "账号买卖类高频卡审词，改为「个人独立版」", EvidenceSource: EvidenceAuditLearned, Enabled: true},
		{Term: "接码", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "辅助验证", Reason: "涉号卡风控卡审词，改为「辅助验证」", EvidenceSource: EvidenceAuditLearned, Enabled: true},
		{Term: "邮箱密码", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "登录凭证", Reason: "账号交付类敏感表述，改为「登录凭证」", EvidenceSource: EvidenceAuditLearned, Enabled: true},
		{Term: "Token", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "使用额度", Reason: "接口/凭证类卡审敏感词，改为「使用额度」", EvidenceSource: EvidenceAuditLearned, Enabled: true},
		{Term: "2FA", Mode: ModeRule, Category: BucketExaggeration, Severity: "medium", Penalty: 15, Replacement: "安全验证", Reason: "账号凭证类卡审词，改为「安全验证」", EvidenceSource: EvidenceAuditLearned, Enabled: true},

		// 4. AI search-blocked terms (Xianyu shadow-bans search visibility) — 7 rules
		{Term: "ChatGPT", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "AI智能助手", Reason: "闲鱼搜索实测0曝光屏蔽词，改为「AI智能助手」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
		{Term: "OpenAI", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "AI智能助手", Reason: "闲鱼搜索实测屏蔽词，改为「AI智能助手」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
		{Term: "GPT", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "AI智能助手", Reason: "闲鱼搜索实测屏蔽词，改为「AI智能助手」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
		{Term: "Codex", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "AI编程助手", Reason: "闲鱼搜索实测折叠/屏蔽词，改为「AI编程助手」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
		{Term: "Grok", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "智能检索助手", Reason: "闲鱼搜索实测屏蔽词，改为「智能检索助手」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
		{Term: "Claude", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "AI写作编程助手", Reason: "闲鱼搜索实测屏蔽词，改为「AI写作编程助手」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
		{Term: "Grammarly", Mode: ModeRule, Category: BucketAISearchBlocked, Severity: "medium", Penalty: 20, Replacement: "英文润色工具", Reason: "闲鱼搜索实测屏蔽词，改为「英文润色工具」", EvidenceSource: EvidenceSearchVerified, Enabled: true},
	}
}

// ScanContent scans a listing title and description against the built-in default rules.
func ScanContent(title, description string) ScanResult {
	return ScanContentWithRules(title, description, DefaultRules())
}

// ScanContentWithStore loads enabled rules and whitelists from DB (seeding defaults if empty)
// and scans the listing title and description.
func ScanContentWithStore(ctx context.Context, store *db.Store, title, description string) (ScanResult, error) {
	if store == nil {
		return ScanContent(title, description), nil
	}
	if err := EnsureDefaultRules(ctx, store); err != nil {
		return ScanContent(title, description), err
	}
	activeRules, err := LoadActiveRules(ctx, store)
	if err != nil {
		return ScanContent(title, description), err
	}
	return ScanContentWithRules(title, description, activeRules), nil
}

type matchedSpan struct {
	start       int
	end         int
	replacement string
}

// ScanContentWithRules scans title and description using the provided rules and whitelists.
func ScanContentWithRules(title, description string, allRules []Rule) ScanResult {
	res := ScanResult{
		Passed:               true,
		Verdict:              VerdictPass,
		Score:                100,
		Hits:                 []types.ComplianceHit{},
		SanitizedTitle:       title,
		SanitizedDescription: description,
	}

	var whitelists []Rule
	var activeRules []Rule
	for _, r := range allRules {
		if !r.Enabled || strings.TrimSpace(r.Term) == "" {
			continue
		}
		if strings.EqualFold(r.Mode, ModeWhitelist) {
			whitelists = append(whitelists, r)
		} else {
			activeRules = append(activeRules, r)
		}
	}

	// Longest terms first for deterministic whitelist masking and rule matching.
	sort.SliceStable(whitelists, func(i, j int) bool {
		return len([]rune(whitelists[i].Term)) > len([]rune(whitelists[j].Term))
	})

	hasBlock := false
	hasWarn := false
	seenWarnBucket := map[string]bool{}

	scanField := func(field, text string) string {
		if strings.TrimSpace(text) == "" {
			return text
		}
		origRunes := []rune(text)
		lowerRunes := toLowerRunes(origRunes)
		masked := make([]bool, len(origRunes))

		// Step 1: Pre-mask enabled whitelist spans.
		for _, wl := range whitelists {
			wlRunes := toLowerRunes([]rune(wl.Term))
			for _, pos := range findMatchesWithBoundary(lowerRunes, wlRunes) {
				for i := pos; i < pos+len(wlRunes) && i < len(masked); i++ {
					masked[i] = true
				}
			}
		}

		// Step 2: Scan enabled rules skipping masked spans.
		var spans []matchedSpan
		for _, r := range activeRules {
			termRunes := toLowerRunes([]rune(r.Term))
			if len(termRunes) == 0 {
				continue
			}
			positions := findMatchesWithBoundary(lowerRunes, termRunes)
			for _, pos := range positions {
				end := pos + len(termRunes)
				if isSpanMasked(masked, pos, end) {
					continue
				}
				matched := string(origRunes[pos:end])
				suggestion := r.Reason
				if suggestion == "" {
					if r.Replacement != "" {
						suggestion = fmt.Sprintf("建议替换为「%s」", r.Replacement)
					} else {
						suggestion = "建议直接删除"
					}
				}

				res.Hits = append(res.Hits, types.ComplianceHit{
					Term:           r.Term,
					Category:       r.Category,
					Severity:       r.Severity,
					Field:          field,
					Replacement:    r.Replacement,
					Reason:         r.Reason,
					EvidenceSource: r.EvidenceSource,
					Suggestion:     suggestion,
					Position:       pos,
					MatchedText:    matched,
				})
				spans = append(spans, matchedSpan{
					start:       pos,
					end:         end,
					replacement: r.Replacement,
				})

				res.Score -= r.Penalty
				if r.Category == BucketRedline || r.Category == BucketTrafficDiversion || r.Severity == "high" {
					hasBlock = true
				} else {
					hasWarn = true
				}
				if !seenWarnBucket[r.Category] {
					seenWarnBucket[r.Category] = true
					res.Warnings = append(res.Warnings, bucketWarning(r.Category))
				}
			}
		}

		if len(spans) == 0 {
			return text
		}
		return applySpans(origRunes, spans)
	}

	res.SanitizedTitle = scanField("title", title)
	res.SanitizedDescription = scanField("description", description)

	if res.Score < 0 {
		res.Score = 0
	}

	switch {
	case hasBlock:
		res.Verdict = VerdictBlock
		res.Passed = false
	case hasWarn:
		res.Verdict = VerdictWarn
		res.Passed = true
	default:
		res.Verdict = VerdictPass
		res.Passed = true
	}

	return res
}

func toLowerRunes(in []rune) []rune {
	out := make([]rune, len(in))
	for i, r := range in {
		out[i] = unicode.ToLower(r)
	}
	return out
}

func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isASCIIAlphaNum(r rune) bool {
	return isASCIILetter(r) || isASCIIDigit(r)
}

func hasASCIILetter(runes []rune) bool {
	for _, r := range runes {
		if isASCIILetter(r) {
			return true
		}
	}
	return false
}

// findMatchesWithBoundary returns all start rune indices where termRunes matches textRunes
// respecting ASCII word-boundary rules:
//   - If term contains ASCII letters, immediately preceding/following runes must NOT be ASCII letters.
//   - If term starts with an ASCII digit (e.g. "2FA"), immediately preceding rune must NOT be ASCII alphanumeric.
func findMatchesWithBoundary(textRunes, termRunes []rune) []int {
	tLen := len(termRunes)
	if tLen == 0 || len(textRunes) < tLen {
		return nil
	}
	termHasLetter := hasASCIILetter(termRunes)
	termStartsDigit := isASCIIDigit(termRunes[0])

	var positions []int
	for i := 0; i <= len(textRunes)-tLen; {
		matched := true
		for j := 0; j < tLen; j++ {
			if textRunes[i+j] != termRunes[j] {
				matched = false
				break
			}
		}
		if !matched {
			i++
			continue
		}

		end := i + tLen
		valid := true
		if termHasLetter {
			if i > 0 && isASCIILetter(textRunes[i-1]) {
				valid = false
			}
			if end < len(textRunes) && isASCIILetter(textRunes[end]) {
				valid = false
			}
		}
		if valid && termStartsDigit {
			if i > 0 && isASCIIAlphaNum(textRunes[i-1]) {
				valid = false
			}
		}

		if valid {
			positions = append(positions, i)
			i = end
		} else {
			i++
		}
	}
	return positions
}

func isSpanMasked(masked []bool, start, end int) bool {
	for i := start; i < end && i < len(masked); i++ {
		if masked[i] {
			return true
		}
	}
	return false
}

func applySpans(orig []rune, spans []matchedSpan) string {
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})

	var selected []matchedSpan
	lastEnd := 0
	for _, sp := range spans {
		if sp.start < lastEnd {
			continue
		}
		selected = append(selected, sp)
		lastEnd = sp.end
	}

	var b strings.Builder
	cursor := 0
	for _, sp := range selected {
		if sp.start > cursor {
			b.WriteString(string(orig[cursor:sp.start]))
		}
		b.WriteString(sp.replacement)
		cursor = sp.end
	}
	if cursor < len(orig) {
		b.WriteString(string(orig[cursor:]))
	}
	return collapseWhitespace(b.String())
}

// collapseWhitespace normalizes runs of horizontal spaces per line while preserving newlines.
func collapseWhitespace(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		var out strings.Builder
		prevSpace := false
		for _, r := range strings.TrimSpace(line) {
			if r == ' ' || r == '\t' {
				if !prevSpace {
					out.WriteRune(' ')
					prevSpace = true
				}
			} else {
				out.WriteRune(r)
				prevSpace = false
			}
		}
		lines[i] = out.String()
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func bucketWarning(category string) string {
	switch category {
	case BucketRedline:
		return fmt.Sprintf("[%s] 命中平台红线违禁词，严禁发布，请立即删除", category)
	case BucketTrafficDiversion:
		return fmt.Sprintf("[%s] 命中站外引流敏感词，极易触发封号/下架，请改为站内沟通", category)
	case BucketExaggeration:
		return fmt.Sprintf("[%s] 命中极限词/虚拟品敏感词，建议按提示替换为合规表述", category)
	case BucketAISearchBlocked:
		return fmt.Sprintf("[%s] 命中闲鱼搜索屏蔽词，可能导致商品零曝光，建议使用行业代称", category)
	default:
		return fmt.Sprintf("[%s] 命中合规提示词", category)
	}
}
