package compliance

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wrs0918/xyhub/internal/types"
)

const (
	BucketRedline          = "redline"
	BucketTrafficDiversion = "traffic_diversion"
	BucketExaggeration     = "exaggeration"
	BucketAISearchBlocked  = "ai_search_blocked"

	VerdictPass  = "pass"
	VerdictWarn  = "warn"
	VerdictBlock = "block"
)

// ScanResult extends types.ComplianceScanResult with an explicit pass/warn/block verdict.
type ScanResult struct {
	Passed   bool                  `json:"passed"`
	Verdict  string                `json:"verdict"` // pass | warn | block
	Score    int                   `json:"score"`   // 0-100
	Hits     []types.ComplianceHit `json:"hits"`
	Warnings []string              `json:"warnings,omitempty"`
}

// ToDTO converts ScanResult into the shared types.ComplianceScanResult DTO.
func (r ScanResult) ToDTO() types.ComplianceScanResult {
	return types.ComplianceScanResult{
		Passed:   r.Passed,
		Score:    r.Score,
		Hits:     r.Hits,
		Warnings: r.Warnings,
	}
}

type rule struct {
	term       string
	category   string
	severity   string
	penalty    int
	suggestion string
}

var rules = []rule{
	// 1. Redline (platform ban / legal redline)
	{term: "VPN", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词（平台红线禁售网络代理类商品）"},
	{term: "机场", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词（涉网络代理红线词）"},
	{term: "梯子", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词（涉网络代理红线词）"},
	{term: "节点", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词或改为「服务线路/配置说明」"},
	{term: "翻墙", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词（平台红线禁售）"},
	{term: "破解", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词，仅描述正版/合法权益"},
	{term: "盗版", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词，仅描述正版/合法权益"},
	{term: "外挂", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词（平台红线禁售）"},
	{term: "黑卡", category: BucketRedline, severity: "high", penalty: 50, suggestion: "删除违规词（涉违规支付红线）"},

	// 2. Traffic diversion (off-platform contact / payment)
	{term: "加V", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「拍下后闲鱼站内私信沟通」"},
	{term: "微信", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「站内私信联系，全程平台担保」"},
	{term: "VX", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「闲鱼站内消息沟通」"},
	{term: "V信", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「闲鱼站内消息沟通」"},
	{term: "QQ", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「闲鱼站内消息沟通」"},
	{term: "扫码", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "删除「扫码」引导，避免触发站外引流风控"},
	{term: "站外", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「全程闲鱼站内交付」"},
	{term: "链接发你", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "改为「拍下后站内发送使用指引」"},
	{term: "拍另一个", category: BucketTrafficDiversion, severity: "high", penalty: 40, suggestion: "删除诱导跳转话术，在当前商品直接下单"},

	// 3. Exaggeration / sensitive virtual-goods wording
	{term: "官方直充", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「正规渠道权益开通/辅助办理」"},
	{term: "永久", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「按周期使用 / 长期可用（以官方政策为准）」"},
	{term: "终身", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「按周期使用（以官方规则为准）」"},
	{term: "绝对稳定", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「体验流畅 / 稳定可用」"},
	{term: "不掉", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「正常使用稳定，质保详见说明」"},
	{term: "秒发", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「拍下后快速交付 / 在线即发」"},
	{term: "自动发货", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「拍下后快速交付 / 24小时响应」"},
	{term: "成品号", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「独享学习体验方案 / 现成可用配置」"},
	{term: "接码", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「辅助验证支持」"},
	{term: "邮箱密码", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「登录凭证（拍后站内交付）」"},
	{term: "Token", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「使用额度 / 接口体验卡」"},
	{term: "2FA", category: BucketExaggeration, severity: "medium", penalty: 15, suggestion: "改为「安全验证指引」"},

	// 4. AI search-blocked terms (Xianyu shadow-bans search visibility)
	{term: "ChatGPT", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「AI智能对话助手 / 效率写作工具」避免搜索屏蔽"},
	{term: "OpenAI", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「AI大模型效率工具」避免搜索屏蔽"},
	{term: "GPT", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「AI对话助手 / 智能问答工具」避免搜索屏蔽"},
	{term: "Codex", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「AI编程辅助工具 / 代码助手」避免搜索屏蔽"},
	{term: "Grok", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「X平台AI助手 / 智能检索工具」避免搜索屏蔽"},
	{term: "Claude", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「AI长文本写作与编程助手」避免搜索屏蔽"},
	{term: "Grammarly", category: BucketAISearchBlocked, severity: "medium", penalty: 20, suggestion: "改为「英文语法润色润稿工具」避免搜索屏蔽"},
}

// ScanContent scans a listing title and description against all four Xianyu
// compliance severity buckets and returns a scored verdict with replacement suggestions.
func ScanContent(title, description string) ScanResult {
	res := ScanResult{
		Passed:  true,
		Verdict: VerdictPass,
		Score:   100,
		Hits:    []types.ComplianceHit{},
	}

	hasBlock := false
	hasWarn := false
	seenWarnBucket := map[string]bool{}

	scanField := func(field, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		lowerText := strings.ToLower(text)
		for _, r := range rules {
			lowerTerm := strings.ToLower(r.term)
			searchFrom := 0
			for {
				idx := strings.Index(lowerText[searchFrom:], lowerTerm)
				if idx < 0 {
					break
				}
				bytePos := searchFrom + idx
				runePos := utf8.RuneCountInString(lowerText[:bytePos])
				matched := sliceRunes(text, runePos, utf8.RuneCountInString(r.term))

				res.Hits = append(res.Hits, types.ComplianceHit{
					Term:        r.term,
					Category:    r.category,
					Severity:    r.severity,
					Field:       field,
					Suggestion:  r.suggestion,
					Position:    runePos,
					MatchedText: matched,
				})
				res.Score -= r.penalty
				if r.category == BucketRedline || r.category == BucketTrafficDiversion {
					hasBlock = true
				} else {
					hasWarn = true
				}
				if !seenWarnBucket[r.category] {
					seenWarnBucket[r.category] = true
					res.Warnings = append(res.Warnings, bucketWarning(r.category))
				}

				searchFrom = bytePos + len(lowerTerm)
				if searchFrom >= len(lowerText) {
					break
				}
			}
		}
	}

	scanField("title", title)
	scanField("description", description)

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

func sliceRunes(s string, start, length int) string {
	runes := []rune(s)
	if start < 0 || start >= len(runes) {
		return ""
	}
	end := start + length
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[start:end])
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
