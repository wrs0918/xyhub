package autopilot

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/wrs0918/xyhub/internal/analytics"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	CategoryRiskSafe    = "safe"
	CategoryRiskAccount = "account"
	CategoryRiskEdu     = "edu"
	CategoryRiskUnknown = "unknown"

	StatusCandidate   = "candidate"
	StatusListed      = "listed"
	StatusRejected    = "rejected"
	StatusBlacklisted = "blacklisted"
	StatusProbation   = "probation"

	defaultSafePriorRefundRate = 0.08
	defaultRiskPriorRefundRate = 0.15
	refundPriorWeight          = 5.0
)

var (
	eduKeywords = []string{
		"edu", "education", "academic", "student", "campus",
		"edx", "coursera", "udemy", "sheerid", "github student",
		"教育", "校园", "学生", "学术",
	}
	accountKeywords = []string{
		"account", "acct", "gmail", "outlook", "hotmail", "icloud",
		"apple id", "appleid", "login", "password", "cookie", "2fa",
		"trial", "token", "profile",
		"账号", "成品号", "老号", "独享号", "接码", "邮箱", "代登",
	}
	safeKeywords = []string{
		"key", "cdk", "cdkey", "redeem", "code", "license", "voucher",
		"coupon", "gift", "card", "template", "plugin", "material",
		"course", "guide", "ebook", "tutorial", "preset",
		"卡密", "兑换码", "激活码", "礼品卡", "充值卡", "授权码",
		"素材", "模板", "插件", "教程", "资料", "电子书", "课程",
	}
	nonKeyRe = regexp.MustCompile(`[^a-z0-9\p{Han}_-]+`)
)

// ClassifyCategoryRisk derives a stable category_key and risk tier
// ('safe' | 'account' | 'edu' | 'unknown') with conservative precedence:
// edu > account > safe > unknown.
func ClassifyCategoryRisk(category, title, description, deliveryType string) (categoryKey string, risk string) {
	combined := strings.ToLower(strings.TrimSpace(strings.Join([]string{
		category, title, description, deliveryType,
	}, " ")))

	risk = CategoryRiskUnknown
	switch {
	case containsAny(combined, eduKeywords):
		risk = CategoryRiskEdu
	case containsAny(combined, accountKeywords):
		risk = CategoryRiskAccount
	case containsAny(combined, safeKeywords):
		risk = CategoryRiskSafe
	}

	categoryKey = normalizeCategoryKey(category)
	if categoryKey == "" {
		categoryKey = deriveCategoryKeyFromTitle(title, risk)
	}
	return categoryKey, risk
}

func containsAny(haystack string, needles []string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func normalizeCategoryKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, " ", "_")
	s = nonKeyRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_-")
	if len([]rune(s)) > 48 {
		s = string([]rune(s)[:48])
	}
	return s
}

func deriveCategoryKeyFromTitle(title, risk string) string {
	cleaned := strings.ToLower(strings.TrimSpace(title))
	// Strip leading bracket tags such as 【自动秒发】.
	cleaned = leadingTagRe.ReplaceAllString(cleaned, "")
	cleaned = nonKeyRe.ReplaceAllString(cleaned, " ")
	fields := strings.Fields(cleaned)
	for _, f := range fields {
		f = strings.Trim(f, "_-")
		if len([]rune(f)) < 2 {
			continue
		}
		// Skip pure numeric noise tokens like "30" or "2026".
		allDigits := true
		for _, r := range f {
			if !unicode.IsDigit(r) {
				allDigits = false
				break
			}
		}
		if allDigits {
			continue
		}
		if len([]rune(f)) > 32 {
			f = string([]rune(f)[:32])
		}
		return f
	}
	return "cat_" + risk
}

// RefundStats captures historical order/refund counts for Bayesian refund smoothing.
type RefundStats struct {
	SKUOrders       int
	SKURefunds      int
	SupplierOrders  int
	SupplierRefunds int
}

// ComputeEffectiveRefundRate returns a conservative Bayesian-smoothed refund rate
// combining SKU history, supplier history, and category-risk prior.
func ComputeEffectiveRefundRate(risk string, stats RefundStats) (rate float64, source string) {
	basePrior := defaultRiskPriorRefundRate
	if risk == CategoryRiskSafe {
		basePrior = defaultSafePriorRefundRate
	}
	prior := basePrior
	source = "prior"
	if stats.SupplierOrders > 0 {
		supRefunds := float64(stats.SupplierRefunds)
		if supRefunds < 0 {
			supRefunds = 0
		}
		if supRefunds > float64(stats.SupplierOrders) {
			supRefunds = float64(stats.SupplierOrders)
		}
		prior = (supRefunds + basePrior*refundPriorWeight) / (float64(stats.SupplierOrders) + refundPriorWeight)
		source = "supplier_prior"
	}
	if stats.SKUOrders > 0 {
		skuRefunds := float64(stats.SKURefunds)
		if skuRefunds < 0 {
			skuRefunds = 0
		}
		if skuRefunds > float64(stats.SKUOrders) {
			skuRefunds = float64(stats.SKUOrders)
		}
		rate = (skuRefunds + prior*refundPriorWeight) / (float64(stats.SKUOrders) + refundPriorWeight)
		source = "sku_history"
		return round4(clampFloat(rate, 0, 1)), source
	}
	return round4(clampFloat(prior, 0, 1)), source
}

// ScorecardInput is the pure input for evaluating one upstream candidate SKU.
type ScorecardInput struct {
	Config              db.AutolistConfig
	SupplierID          int64
	UpstreamSKU         string
	Title               string
	Description         string
	Category            string
	DeliveryType        string
	CostCNY             float64
	Stock               *int
	InStock             bool
	PeerCount           int
	PeerMedianPriceCNY  float64
	PeerSuggestedCNY    float64
	PeerWantSum         int
	RequiresEmail       bool
	AutoDelivery        *bool
	RefundStats         RefundStats
	Compliance          *compliance.ScanResult
	CategoryBlacklisted bool
	SKUBlacklisted      bool
	WarrantyType        string // optional override; defaults by category risk
}

// ScoreBreakdown provides an explainable 0-100 score breakdown.
type ScoreBreakdown struct {
	ProfitScore          float64 `json:"profit_score"`
	DemandScore          float64 `json:"demand_score"`
	ComplianceScore      float64 `json:"compliance_score"`
	RiskScore            float64 `json:"risk_score"`
	TotalScore           float64 `json:"total_score"`
	ChannelFeeCNY        float64 `json:"channel_fee_cny"`
	RiskReserveCNY       float64 `json:"risk_reserve_cny"`
	RefundRate           float64 `json:"refund_rate"`
	RefundRateSource     string  `json:"refund_rate_source"`
	RefundRiskCNY        float64 `json:"refund_risk_cny"`
	WarrantyType         string  `json:"warranty_type"`
	PeerCount            int     `json:"peer_count"`
	PeerWantSum          int     `json:"peer_want_sum"`
	PeerMedianPriceCNY   float64 `json:"peer_median_price_cny"`
	ComplianceVerdict    string  `json:"compliance_verdict"`
	ComplianceWarnings   int     `json:"compliance_warnings"`
	RequiresProbation    bool    `json:"requires_probation"`
	HardGateFailed       string  `json:"hard_gate_failed,omitempty"`
}

// ScorecardOutput is the result of evaluating a candidate SKU.
type ScorecardOutput struct {
	Eligible          bool
	Status            string // candidate | rejected | blacklisted
	RejectReason      string
	CategoryKey       string
	CategoryRisk      string
	RequiresProbation bool
	SuggestedPriceCNY float64
	EstNetProfitCNY   float64
	EstMarginPct      float64
	RefundRiskCNY     float64
	DemandScore       float64
	ComplianceStatus  string // pass | warn | block
	Score             float64
	Breakdown         ScoreBreakdown
}

func isUpstreamTestSKU(title string) bool {
	norm := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(title)), " "))
	switch norm {
	case "api test", "test", "test product", "test item", "sandbox test":
		return true
	}
	return false
}

// ScoreCandidate evaluates a single upstream SKU against all hard admission gates
// and computes an explainable 0-100 score. It is completely pure (no DB or network).
func ScoreCandidate(in ScorecardInput) ScorecardOutput {
	cfg := in.Config
	if cfg.DailyCap <= 0 {
		def := db.DefaultAutolistConfig()
		if cfg.MinProfitCNY == 0 {
			cfg.MinProfitCNY = def.MinProfitCNY
		}
		if cfg.MinMarginPct == 0 {
			cfg.MinMarginPct = def.MinMarginPct
		}
		cfg.DailyCap = def.DailyCap
		if cfg.OnlineCap <= 0 {
			cfg.OnlineCap = def.OnlineCap
		}
	}

	catKey, catRisk := ClassifyCategoryRisk(in.Category, in.Title, in.Description, in.DeliveryType)
	requiresProbation := catRisk == CategoryRiskAccount || catRisk == CategoryRiskEdu || catRisk == CategoryRiskUnknown

	warrantyType := strings.TrimSpace(in.WarrantyType)
	if warrantyType == "" {
		if catRisk == CategoryRiskSafe {
			warrantyType = "full_period"
		} else {
			warrantyType = "first_login"
		}
	}

	var scan compliance.ScanResult
	if in.Compliance != nil {
		scan = *in.Compliance
	} else {
		scan = compliance.ScanContent(in.Title, in.Description)
	}
	compStatus := strings.TrimSpace(scan.Verdict)
	if compStatus == "" {
		if scan.Passed {
			compStatus = compliance.VerdictPass
		} else {
			compStatus = compliance.VerdictBlock
		}
	}

	// Determine suggested price from real peer signal (never artificially inflate above market).
	suggestedPrice := 0.0
	switch {
	case in.PeerSuggestedCNY > 0:
		suggestedPrice = xianyu.RoundToNearest9(in.PeerSuggestedCNY)
	case in.PeerMedianPriceCNY > 0:
		suggestedPrice = xianyu.RoundToNearest9(in.PeerMedianPriceCNY * 0.98)
	}

	refundRate, refundSource := ComputeEffectiveRefundRate(catRisk, in.RefundStats)
	channelFee := analytics.XianyuChannelFeeCNY(suggestedPrice)
	riskReserve := analytics.OrderRiskReserveCNY(suggestedPrice, warrantyType)
	refundRisk := 0.0
	if in.CostCNY > 0 {
		refundRisk = round2(refundRate * in.CostCNY)
	}
	estNetProfit := round2(suggestedPrice - in.CostCNY - channelFee - riskReserve - refundRisk)
	estMarginPct := 0.0
	if suggestedPrice > 0 {
		estMarginPct = round2(estNetProfit / suggestedPrice * 100.0)
	}

	// Explainable component scores (sum to 0..100).
	profitScore := 0.0
	if estNetProfit > 0 {
		profitScore += math.Min(20.0, estNetProfit/25.0*20.0)
	}
	if estMarginPct > 0 {
		profitScore += math.Min(20.0, estMarginPct/60.0*20.0)
	}
	demandScore := 0.0
	if in.PeerCount > 0 {
		demandScore += math.Min(12.0, float64(in.PeerCount)/10.0*12.0)
	}
	if in.PeerWantSum > 0 {
		demandScore += math.Min(18.0, math.Log1p(float64(in.PeerWantSum))/math.Log1p(50.0)*18.0)
	}
	compScore := 0.0
	switch compStatus {
	case compliance.VerdictPass:
		compScore = 15.0
	case compliance.VerdictWarn:
		compScore = math.Max(0, 8.0-float64(len(scan.Hits)))
	default:
		compScore = 0.0
	}
	riskBase := 8.0
	switch catRisk {
	case CategoryRiskSafe:
		riskBase = 15.0
	case CategoryRiskAccount:
		riskBase = 6.0
	case CategoryRiskEdu:
		riskBase = 4.0
	default:
		riskBase = 8.0
	}
	riskScore := clampFloat(riskBase-refundRate*25.0, 0, 15.0)
	totalScore := round2(clampFloat(profitScore+demandScore+compScore+riskScore, 0, 100.0))

	out := ScorecardOutput{
		Eligible:          true,
		Status:            StatusCandidate,
		CategoryKey:       catKey,
		CategoryRisk:      catRisk,
		RequiresProbation: requiresProbation,
		SuggestedPriceCNY: round2(suggestedPrice),
		EstNetProfitCNY:   estNetProfit,
		EstMarginPct:      estMarginPct,
		RefundRiskCNY:     refundRisk,
		DemandScore:       round2(demandScore),
		ComplianceStatus:  compStatus,
		Score:             totalScore,
		Breakdown: ScoreBreakdown{
			ProfitScore:        round2(profitScore),
			DemandScore:        round2(demandScore),
			ComplianceScore:    round2(compScore),
			RiskScore:          round2(riskScore),
			TotalScore:         totalScore,
			ChannelFeeCNY:      round2(channelFee),
			RiskReserveCNY:     round2(riskReserve),
			RefundRate:         refundRate,
			RefundRateSource:   refundSource,
			RefundRiskCNY:      refundRisk,
			WarrantyType:       warrantyType,
			PeerCount:          in.PeerCount,
			PeerWantSum:        in.PeerWantSum,
			PeerMedianPriceCNY: round2(in.PeerMedianPriceCNY),
			ComplianceVerdict:  compStatus,
			ComplianceWarnings: len(scan.Warnings),
			RequiresProbation:  requiresProbation,
		},
	}

	reject := func(status, gate, reason string) ScorecardOutput {
		out.Eligible = false
		out.Status = status
		out.RejectReason = reason
		out.Breakdown.HardGateFailed = gate
		return out
	}

	// Hard admission gates (deterministic order).
	if in.CategoryBlacklisted {
		return reject(StatusBlacklisted, "category_blacklist", fmt.Sprintf("品类 %s 已被拉黑", catKey))
	}
	if in.SKUBlacklisted {
		return reject(StatusBlacklisted, "sku_blacklist", "该上游 SKU 已被拉黑")
	}
	if !in.InStock || (in.Stock != nil && *in.Stock <= 0) {
		return reject(StatusRejected, "out_of_stock", "上游当前无货或库存不足")
	}
	if in.CostCNY <= 0 {
		return reject(StatusRejected, "invalid_cost", "上游成本缺失或无效")
	}
	if isUpstreamTestSKU(in.Title) {
		return reject(StatusRejected, "test_sku", "上游接口测试专用条目，已自动排除")
	}
	if in.RequiresEmail {
		return reject(StatusRejected, "requires_email", "该商品需买家邮箱激活，暂不支持全自动秒发")
	}
	if in.AutoDelivery != nil && !*in.AutoDelivery {
		return reject(StatusRejected, "manual_delivery", "该商品为人工或异步交付，暂不支持全自动秒发")
	}
	if !scan.Passed || compStatus == compliance.VerdictBlock {
		detail := "命中违禁红线或引流词"
		if len(scan.Hits) > 0 && scan.Hits[0].Term != "" {
			detail = fmt.Sprintf("命中违禁词「%s」", scan.Hits[0].Term)
		}
		return reject(StatusRejected, "compliance_block", "合规预检未通过："+detail)
	}
	if in.PeerCount <= 0 || (in.PeerCount < 2 && in.PeerWantSum <= 0) {
		return reject(StatusRejected, "no_peer_signal", "缺少同行真实在售或想要成交信号")
	}
	if suggestedPrice <= 0 {
		return reject(StatusRejected, "no_peer_price", "无法从同行样本获得有效参考售价")
	}
	if estNetProfit+1e-9 < cfg.MinProfitCNY {
		return reject(StatusRejected, "min_profit", fmt.Sprintf("预计净毛利 ¥%.2f 低于门槛 ¥%.2f", estNetProfit, cfg.MinProfitCNY))
	}
	if estMarginPct+1e-9 < cfg.MinMarginPct {
		return reject(StatusRejected, "min_margin", fmt.Sprintf("预计净毛利率 %.1f%% 低于门槛 %.1f%%", estMarginPct, cfg.MinMarginPct))
	}

	return out
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}
