package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// PriceStats holds quartile summary statistics over filtered peer prices.
type PriceStats struct {
	Min    float64 `json:"min"`
	P25    float64 `json:"p25"`
	Median float64 `json:"median"`
	P75    float64 `json:"p75"`
	Max    float64 `json:"max"`
}

// PriceSuggestion is the structured response for POST /api/market/price-suggest.
type PriceSuggestion struct {
	Keyword              string       `json:"keyword"`
	SampleTotal          int          `json:"sample_total"`
	SampleUsed           int          `json:"sample_used"`
	Stats                *PriceStats  `json:"stats"`
	SuggestedPriceCNY    *float64     `json:"suggested_price_cny"`
	RangeLowCNY          *float64     `json:"range_low_cny"`
	RangeHighCNY         *float64     `json:"range_high_cny"`
	FloorCNY             *float64     `json:"floor_cny"`
	CostCNY              *float64     `json:"cost_cny"`
	ProfitAtSuggestedCNY *float64     `json:"profit_at_suggested_cny"`
	Source               string       `json:"source"` // "ai" | "rule" | "none"
	Reason               string       `json:"reason"`
	Warnings             []string     `json:"warnings"`
	Peers                []MarketItem `json:"peers"`
	AINotice             string       `json:"ai_notice,omitempty"`
}

// FilterPeerItems drops obvious placeholder/OOS prices (< 0.5 or >= 999) and,
// when at least 5 items remain, applies Tukey IQR fencing [Q1 - 1.5*IQR, Q3 + 1.5*IQR].
func FilterPeerItems(items []MarketItem) []MarketItem {
	base := make([]MarketItem, 0, len(items))
	for _, it := range items {
		if it.Price >= 0.5 && it.Price < 999 && !math.IsNaN(it.Price) && !math.IsInf(it.Price, 0) {
			base = append(base, it)
		}
	}
	if len(base) < 5 {
		return base
	}
	prices := make([]float64, len(base))
	for i, it := range base {
		prices[i] = it.Price
	}
	sort.Float64s(prices)
	q1 := percentile(prices, 0.25)
	q3 := percentile(prices, 0.75)
	iqr := q3 - q1
	lo := q1 - 1.5*iqr
	hi := q3 + 1.5*iqr

	out := make([]MarketItem, 0, len(base))
	for _, it := range base {
		if it.Price >= lo-1e-9 && it.Price <= hi+1e-9 {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return base
	}
	return out
}

func percentile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 || q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[n-1]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// RoundToNearest9 rounds p to a Xianyu-friendly price ending in .9 (or nearest 0.1 when p < 3).
func RoundToNearest9(p float64) float64 {
	if p <= 0 || math.IsNaN(p) || math.IsInf(p, 0) {
		return 0
	}
	if p < 3.0 {
		return math.Round(p*10) / 10
	}
	fl := math.Floor(p)
	lower := fl - 0.1
	upper := fl + 0.9
	if lower < 0.9 {
		return math.Round(upper*10) / 10
	}
	if math.Abs(p-lower) < math.Abs(upper-p) {
		return math.Round(lower*10) / 10
	}
	return math.Round(upper*10) / 10
}

// RoundUpTo9 rounds p up to the nearest value ending in .9 that is >= p (or nearest 0.1 up when p < 3).
func RoundUpTo9(p float64) float64 {
	if p <= 0 || math.IsNaN(p) || math.IsInf(p, 0) {
		return 0.9
	}
	if p < 3.0 {
		return math.Ceil(p*10-1e-9) / 10
	}
	return math.Round((math.Ceil(p-0.9-1e-9)+0.9)*10) / 10
}

func computeStats(items []MarketItem) *PriceStats {
	if len(items) == 0 {
		return nil
	}
	prices := make([]float64, len(items))
	for i, it := range items {
		prices[i] = it.Price
	}
	sort.Float64s(prices)
	return &PriceStats{
		Min:    round2(prices[0]),
		P25:    round2(percentile(prices, 0.25)),
		Median: round2(percentile(prices, 0.50)),
		P75:    round2(percentile(prices, 0.75)),
		Max:    round2(prices[len(prices)-1]),
	}
}

func topPeers(items []MarketItem, limit int) []MarketItem {
	cp := make([]MarketItem, len(items))
	copy(cp, items)
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].WantCount != cp[j].WantCount {
			return cp[i].WantCount > cp[j].WantCount
		}
		return cp[i].Price < cp[j].Price
	})
	if len(cp) > limit {
		cp = cp[:limit]
	}
	return cp
}

// BuildRulePriceSuggestion computes a deterministic competitor-based price suggestion
// clamped by ProfitFloor(costCNY, minProfitCNY).
func BuildRulePriceSuggestion(keyword string, items []MarketItem, costCNY, minProfitCNY float64) PriceSuggestion {
	filtered := FilterPeerItems(items)
	res := PriceSuggestion{
		Keyword:     strings.TrimSpace(keyword),
		SampleTotal: len(items),
		SampleUsed:  len(filtered),
		Warnings:    []string{},
		Peers:       []MarketItem{},
	}
	if costCNY > 0 {
		c := round2(costCNY)
		res.CostCNY = &c
	}
	floor := ProfitFloor(costCNY, minProfitCNY)
	if floor > 0 {
		f := round2(floor)
		res.FloorCNY = &f
	}

	if len(filtered) == 0 {
		res.Source = "none"
		res.Warnings = append(res.Warnings, "闲鱼没搜到同类在售商品（可能关键词被屏蔽或太冷门），换个关键词再试")
		return res
	}

	stats := computeStats(filtered)
	res.Stats = stats
	res.Peers = topPeers(filtered, 8)
	res.Source = "rule"

	low := stats.P25
	high := stats.P75
	res.RangeLowCNY = &low
	res.RangeHighCNY = &high

	suggested := RoundToNearest9((stats.P25 + stats.Median) / 2.0)
	if floor > 0 && suggested < floor-1e-6 {
		suggested = RoundUpTo9(floor)
		res.Warnings = append(res.Warnings, fmt.Sprintf("同行常见价 ¥%.2f 低于你的保底价 ¥%.2f，按保底价可能不好卖，建议换更便宜的货源或谨慎上架", stats.Median, floor))
	}
	if len(filtered) <= 2 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("同类样本只有 %d 条，参考价仅供参考，建议换更精确的关键词", len(filtered)))
	}

	sugVal := round2(suggested)
	res.SuggestedPriceCNY = &sugVal
	if costCNY > 0 {
		prof := round2(sugVal - costCNY)
		res.ProfitAtSuggestedCNY = &prof
	}
	res.Reason = fmt.Sprintf("按 %d 家同行价格统计（常见价 ¥%.2f–¥%.2f）给出", len(filtered), stats.P25, stats.P75)
	return res
}

type aiPricingPayload struct {
	MatchedIndexes []int   `json:"matched_indexes"`
	SuggestedPrice float64 `json:"suggested_price"`
	Low            float64 `json:"low"`
	High           float64 `json:"high"`
	Reason         string  `json:"reason"`
}

func applyAIPricingJSON(base PriceSuggestion, items []MarketItem, raw string, costCNY, minProfitCNY float64) (PriceSuggestion, error) {
	cleaned := stripMarkdownCodeFences(raw)
	var parsed aiPricingPayload
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return base, fmt.Errorf("AI 返回的定价 JSON 无法解析: %w", err)
	}
	if math.IsNaN(parsed.SuggestedPrice) || math.IsInf(parsed.SuggestedPrice, 0) || parsed.SuggestedPrice <= 0 {
		return base, fmt.Errorf("AI 返回的建议售价无效")
	}

	// Collect deduplicated valid matched items.
	seen := make(map[int]struct{}, len(parsed.MatchedIndexes))
	matched := make([]MarketItem, 0, len(parsed.MatchedIndexes))
	for _, idx := range parsed.MatchedIndexes {
		if idx < 0 || idx >= len(items) {
			continue
		}
		if _, dup := seen[idx]; dup {
			continue
		}
		seen[idx] = struct{}{}
		matched = append(matched, items[idx])
	}

	refPool := items
	if len(matched) >= 2 {
		refPool = matched
	}
	refStats := computeStats(refPool)
	if refStats == nil {
		return base, fmt.Errorf("缺少有效的同行参考样本")
	}
	// Validate suggested price falls within [0.5 * min, 1.5 * max] of the reference pool.
	if parsed.SuggestedPrice < refStats.Min*0.5-1e-6 || parsed.SuggestedPrice > refStats.Max*1.5+1e-6 {
		return base, fmt.Errorf("AI 建议售价 ¥%.2f 超出合理区间 [¥%.2f, ¥%.2f]", parsed.SuggestedPrice, refStats.Min*0.5, refStats.Max*1.5)
	}

	out := base
	out.Warnings = append([]string{}, base.Warnings...)
	if len(matched) >= 2 {
		out.Stats = refStats
		out.SampleUsed = len(matched)
		out.Peers = topPeers(matched, 8)
		lo := refStats.P25
		hi := refStats.P75
		if parsed.Low > 0 && parsed.High >= parsed.Low && parsed.Low >= refStats.Min*0.5 && parsed.High <= refStats.Max*1.5 {
			lo = round2(parsed.Low)
			hi = round2(parsed.High)
		}
		out.RangeLowCNY = &lo
		out.RangeHighCNY = &hi
	} else if parsed.Low > 0 && parsed.High >= parsed.Low && parsed.Low >= refStats.Min*0.5 && parsed.High <= refStats.Max*1.5 {
		lo := round2(parsed.Low)
		hi := round2(parsed.High)
		out.RangeLowCNY = &lo
		out.RangeHighCNY = &hi
	}

	// Rebuild floor-breach warning cleanly against the final stats & AI price.
	floor := ProfitFloor(costCNY, minProfitCNY)
	suggested := RoundToNearest9(parsed.SuggestedPrice)
	filteredWarnings := make([]string, 0, len(out.Warnings)+1)
	for _, w := range out.Warnings {
		if strings.Contains(w, "低于你的保底价") {
			continue
		}
		filteredWarnings = append(filteredWarnings, w)
	}
	if floor > 0 && suggested < floor-1e-6 {
		suggested = RoundUpTo9(floor)
		filteredWarnings = append(filteredWarnings, fmt.Sprintf("同行常见价 ¥%.2f 低于你的保底价 ¥%.2f，按保底价可能不好卖，建议换更便宜的货源或谨慎上架", out.Stats.Median, floor))
	}
	out.Warnings = filteredWarnings

	sugVal := round2(suggested)
	out.SuggestedPriceCNY = &sugVal
	if costCNY > 0 {
		prof := round2(sugVal - costCNY)
		out.ProfitAtSuggestedCNY = &prof
	}
	out.Source = "ai"
	if reason := strings.TrimSpace(parsed.Reason); reason != "" {
		out.Reason = truncateRunes(reason, 120)
	}
	return out, nil
}

// RefinePriceSuggestionWithAI asks the configured LLM to pick same-spec peers from Xianyu
// search results and recommend a competitive selling price respecting the profit floor.
func RefinePriceSuggestionWithAI(
	ctx context.Context,
	cfg AIConfig,
	productName string,
	base PriceSuggestion,
	items []MarketItem,
	costCNY, minProfitCNY float64,
) (PriceSuggestion, error) {
	if !cfg.IsConfigured() {
		return base, fmt.Errorf("未配置 AI 模型")
	}
	filtered := FilterPeerItems(items)
	if len(filtered) == 0 {
		return base, fmt.Errorf("无有效同行样本")
	}
	if len(filtered) > 20 {
		filtered = filtered[:20]
	}

	var listBuilder strings.Builder
	for i, it := range filtered {
		title := truncateRunes(strings.TrimSpace(it.Title), 60)
		fmt.Fprintf(&listBuilder, "#%d ¥%.2f | 想要%d | %s\n", i, it.Price, it.WantCount, title)
	}

	floor := ProfitFloor(costCNY, minProfitCNY)
	var userBuilder strings.Builder
	if strings.TrimSpace(productName) != "" {
		fmt.Fprintf(&userBuilder, "商品名称：%s\n", strings.TrimSpace(productName))
	}
	fmt.Fprintf(&userBuilder, "搜索关键词：%s\n", base.Keyword)
	if costCNY > 0 {
		fmt.Fprintf(&userBuilder, "我的进价：¥%.2f，最低净利：¥%.2f，保底价：¥%.2f\n", costCNY, math.Max(0, minProfitCNY), floor)
	}
	if base.Stats != nil {
		fmt.Fprintf(&userBuilder, "初筛统计（%d 条）：最低 ¥%.2f / P25 ¥%.2f / 中位 ¥%.2f / P75 ¥%.2f / 最高 ¥%.2f\n",
			len(filtered), base.Stats.Min, base.Stats.P25, base.Stats.Median, base.Stats.P75, base.Stats.Max)
	}
	userBuilder.WriteString("\n闲鱼在售同行列表：\n")
	userBuilder.WriteString(listBuilder.String())

	sysPrompt := "你是闲鱼虚拟商品定价分析师。请从下面的闲鱼在售列表里，找出与「商品名称/搜索关键词」**同款且同规格/时长**的在售商品（排除月卡与年卡混用、实体教程/书籍/周边/代下载、引流低价等无关项），综合销量热度（想要人数）与竞争度，给出能卖得动、又不低于保底价的建议售价。" +
		"只输出一个 JSON 对象，不要包含其他文字或代码块，格式：" +
		`{"matched_indexes":[int],"suggested_price":number,"low":number,"high":number,"reason":"不超过60字的中文理由"}`

	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := CallChatCompletion(callCtx, cfg, []LLMChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userBuilder.String()},
	}, 0.2, 800, true)
	if err != nil {
		return base, err
	}
	return applyAIPricingJSON(base, filtered, raw, costCNY, minProfitCNY)
}
