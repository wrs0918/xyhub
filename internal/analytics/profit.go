package analytics

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

// SKUProfitBreakdown holds profit metrics for a single SKU.
type SKUProfitBreakdown struct {
	SKUCode             string  `json:"sku_code"`
	ProductName         string  `json:"product_name"`
	OrderCount          int     `json:"order_count"`
	RefundCount         int     `json:"refund_count"`
	GrossRevenueCNY     float64 `json:"gross_revenue_cny"`
	UpstreamCostCNY     float64 `json:"upstream_cost_cny"`
	ChannelFeeCNY       float64 `json:"channel_fee_cny"`
	RiskReserveCNY      float64 `json:"risk_reserve_cny"`
	RefundLossCNY       float64 `json:"refund_loss_cny"`
	RefundRatePct       float64 `json:"refund_rate_pct"`
	TrueNetProfitCNY    float64 `json:"true_net_profit_cny"`
	MarginPct           float64 `json:"margin_pct"`
}

// ChannelProfitDetail extends ChannelProfitBreakdown with risk reserve and refund rate.
type ChannelProfitDetail struct {
	types.ChannelProfitBreakdown
	RefundCount      int     `json:"refund_count"`
	RiskReserveCNY   float64 `json:"risk_reserve_cny"`
	RefundRatePct    float64 `json:"refund_rate_pct"`
	TrueNetProfitCNY float64 `json:"true_net_profit_cny"`
}

// AttributionProfitDetail tracks orders, revenue, net profit, spend, CAC, and ROI per attribution source.
type AttributionProfitDetail struct {
	AttributionSource string   `json:"attribution_source"`
	OrderCount        int      `json:"order_count"`
	RefundCount       int      `json:"refund_count"`
	GrossRevenueCNY   float64  `json:"gross_revenue_cny"`
	TrueNetProfitCNY  float64  `json:"true_net_profit_cny"`
	SpendCNY          float64  `json:"spend_cny"`
	CACCNY            *float64 `json:"cac_cny,omitempty"`
	ROI               *float64 `json:"roi,omitempty"`
}

// ProfitReport is the full risk-adjusted profit analysis across channels, SKUs, and attribution sources.
type ProfitReport struct {
	Range            string                    `json:"range"`
	Days             int                       `json:"days"`
	FXRate           float64                   `json:"fx_rate"`
	OrderCount       int                       `json:"order_count"`
	RefundCount      int                       `json:"refund_count"`
	GrossRevenueCNY  float64                   `json:"gross_revenue_cny"`
	UpstreamCostCNY  float64                   `json:"upstream_cost_cny"`
	ChannelFeeCNY    float64                   `json:"channel_fee_cny"`
	RiskReserveCNY   float64                   `json:"risk_reserve_cny"`
	RefundLossCNY    float64                   `json:"refund_loss_cny"`
	RefundRatePct    float64                   `json:"refund_rate_pct"`
	TrueNetProfitCNY float64                   `json:"true_net_profit_cny"`
	MarginPct        float64                   `json:"margin_pct"`
	ByChannel        []ChannelProfitDetail     `json:"by_channel"`
	BySKU            []SKUProfitBreakdown      `json:"by_sku"`
	ByAttribution    []AttributionProfitDetail `json:"by_attribution"`
}

// ToSummary converts ProfitReport to the shared types.ProfitSummary DTO.
func (r ProfitReport) ToSummary() types.ProfitSummary {
	byCh := make([]types.ChannelProfitBreakdown, 0, len(r.ByChannel))
	for _, ch := range r.ByChannel {
		byCh = append(byCh, ch.ChannelProfitBreakdown)
	}
	return types.ProfitSummary{
		Range:        r.Range,
		OrderCount:   r.OrderCount,
		RevenueCNY:   r.GrossRevenueCNY,
		CostCNY:      r.UpstreamCostCNY,
		ChannelFee:   r.ChannelFeeCNY,
		RefundCNY:    r.RefundLossCNY,
		NetProfitCNY: r.TrueNetProfitCNY,
		MarginPct:    r.MarginPct,
		ByChannel:    byCh,
	}
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func rangeLabel(days int) string {
	switch {
	case days <= 0:
		return "all"
	case days == 1:
		return "today"
	default:
		return fmt.Sprintf("%dd", days)
	}
}

type channelFeeRule struct {
	rate float64
	cap  float64 // 0 means uncapped
}

func loadChannelFeeRules(ctx context.Context, rdb *sql.DB) map[string]channelFeeRule {
	out := map[string]channelFeeRule{}
	rows, err := rdb.QueryContext(ctx, `SELECT LOWER(TRIM(code)), LOWER(TRIM(kind)), fee_rate, fee_cap_cny FROM channel_configs`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var code, kind string
		var rate float64
		var capVal sql.NullFloat64
		if rows.Scan(&code, &kind, &rate, &capVal) == nil && rate >= 0 {
			r := channelFeeRule{rate: rate}
			if capVal.Valid && capVal.Float64 > 0 {
				r.cap = capVal.Float64
			}
			if code != "" {
				out[code] = r
			}
			if kind != "" {
				if _, exists := out[kind]; !exists {
					out[kind] = r
				}
			}
		}
	}
	return out
}

const (
	// DefaultXianyuFeeRate is the fallback Xianyu commission rate (0.6%).
	DefaultXianyuFeeRate = 0.006
	// DefaultXianyuFeeCapCNY is the fallback Xianyu per-order fee cap (¥60).
	DefaultXianyuFeeCapCNY = 60.0
)

// XianyuChannelFeeCNY returns the Xianyu platform commission fee (0.6% capped at ¥60/order).
func XianyuChannelFeeCNY(amount float64) float64 {
	if amount <= 0 {
		return 0
	}
	return math.Min(amount*DefaultXianyuFeeRate, DefaultXianyuFeeCapCNY)
}

// OrderRiskReserveCNY returns the risk reserve provision for an order amount and warranty type
// (15% for first_login, 5% otherwise).
func OrderRiskReserveCNY(amount float64, warrantyType string) float64 {
	if amount <= 0 {
		return 0
	}
	if strings.EqualFold(strings.TrimSpace(warrantyType), "first_login") {
		return amount * 0.15
	}
	return amount * 0.05
}

func computeOrderChannelFee(channelKey string, amount float64, rules map[string]channelFeeRule) float64 {
	if amount <= 0 {
		return 0
	}
	if r, ok := rules[channelKey]; ok {
		fee := amount * r.rate
		if r.cap > 0 && fee > r.cap {
			return r.cap
		}
		return fee
	}
	switch channelKey {
	case "xianyu":
		return XianyuChannelFeeCNY(amount)
	case "ggsel", "digiseller":
		return amount * 0.12
	case "sellauth":
		return 0.0
	case "redeem":
		return amount * 0.006
	case "telegram_stars", "tg_stars":
		// Approximate platform/conversion haircut (~$0.013/star vs ~$0.02 purchase price)
		return amount * 0.35
	default:
		return 0.0
	}
}

// ComputeProfit computes Gross Revenue, Upstream Cost, Dynamic Channel Fees (from channel_configs
// with safe fallbacks: Xianyu 0.6% capped at ¥60/order, GGSel 12%, SellAuth 0%, Redeem 0.6%,
// Telegram Stars 35%), Risk Reserve (15% first_login / 5% otherwise), Refund Loss, Refund Rate,
// True Risk-Adjusted Net Profit, and per-attribution CAC/ROI.
func ComputeProfit(ctx context.Context, store *db.Store, days int, fxRate float64) (*ProfitReport, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if fxRate <= 0 {
		fxRate = 7.1
	}
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)

	feeRules := loadChannelFeeRules(ctx, store.Reader())
	args := []any{fxRate}
	timeFilter := ""
	cutoff := ""
	if days > 0 {
		cutoff = db.FormatUTCTime(time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour))
		timeFilter = "AND COALESCE(o.paid_at, o.order_created_at, o.created_at) >= ?"
		args = append(args, cutoff)
	}

	query := fmt.Sprintf(`
SELECT
	LOWER(COALESCE(NULLIF(TRIM(o.channel), ''), 'xianyu')) AS channel_key,
	COALESCE(NULLIF(TRIM(p.sku_code), ''), 'UNBOUND') AS sku_code,
	COALESCE(NULLIF(TRIM(p.name), ''), NULLIF(TRIM(o.item_title), ''), '未绑定商品') AS product_name,
	COALESCE(NULLIF(TRIM(o.attribution_source), ''), 'organic') AS attr_source,
	LOWER(COALESCE(o.status, '')) AS order_status,
	o.amount AS order_amount,
	CASE
		WHEN f.cost_cny IS NOT NULL AND f.cost_cny > 0 THEN f.cost_cny
		WHEN p.upstream_cost_cny IS NOT NULL AND p.upstream_cost_cny > 0 THEN p.upstream_cost_cny * MAX(COALESCE(o.quantity, 1), 1)
		WHEN p.supplier_params_json IS NOT NULL AND json_valid(p.supplier_params_json) AND CAST(COALESCE(json_extract(p.supplier_params_json, '$.cost_cny'), 0) AS REAL) > 0
			THEN CAST(json_extract(p.supplier_params_json, '$.cost_cny') AS REAL) * MAX(COALESCE(o.quantity, 1), 1)
		WHEN p.supplier_params_json IS NOT NULL AND json_valid(p.supplier_params_json) AND CAST(COALESCE(json_extract(p.supplier_params_json, '$.cost_usd'), 0) AS REAL) > 0
			THEN CAST(json_extract(p.supplier_params_json, '$.cost_usd') AS REAL) * ? * MAX(COALESCE(o.quantity, 1), 1)
		ELSE 0.0
	END AS upstream_cost_cny,
	LOWER(COALESCE(p.warranty_type, 'first_login')) AS warranty_type
FROM orders o
LEFT JOIN fulfillments f ON f.order_id = o.id
LEFT JOIN products p ON p.id = o.product_id
WHERE LOWER(o.status) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
  %s
`, timeFilter)

	rows, err := store.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("compute profit query: %w", err)
	}
	defer rows.Close()

	report := &ProfitReport{
		Range:         rangeLabel(days),
		Days:          days,
		FXRate:        fxRate,
		ByChannel:     []ChannelProfitDetail{},
		BySKU:         []SKUProfitBreakdown{},
		ByAttribution: []AttributionProfitDetail{},
	}

	channelMap := map[string]*ChannelProfitDetail{}
	skuMap := map[string]*SKUProfitBreakdown{}
	attrMap := map[string]*AttributionProfitDetail{}

	for rows.Next() {
		var (
			channelKey   string
			skuCode      string
			productName  string
			attrSource   string
			orderStatus  string
			grossRev     float64
			upstreamCost float64
			warrantyType string
		)
		if err := rows.Scan(
			&channelKey,
			&skuCode,
			&productName,
			&attrSource,
			&orderStatus,
			&grossRev,
			&upstreamCost,
			&warrantyType,
		); err != nil {
			return nil, fmt.Errorf("scan profit row: %w", err)
		}

		isRefunded := orderStatus == "refunded" || orderStatus == "已退款"
		orderCount := 1
		refundCount := 0
		channelFee := 0.0
		riskReserve := 0.0
		refundLoss := 0.0
		if isRefunded {
			refundCount = 1
			refundLoss = grossRev
		} else {
			channelFee = computeOrderChannelFee(channelKey, grossRev, feeRules)
			riskReserve = OrderRiskReserveCNY(grossRev, warrantyType)
		}
		netDelta := grossRev - upstreamCost - channelFee - riskReserve - refundLoss

		// Accumulate grand totals
		report.OrderCount += orderCount
		report.RefundCount += refundCount
		report.GrossRevenueCNY += grossRev
		report.UpstreamCostCNY += upstreamCost
		report.ChannelFeeCNY += channelFee
		report.RiskReserveCNY += riskReserve
		report.RefundLossCNY += refundLoss

		// Accumulate channel bucket
		ch, ok := channelMap[channelKey]
		if !ok {
			ch = &ChannelProfitDetail{
				ChannelProfitBreakdown: types.ChannelProfitBreakdown{
					Channel: channelKey,
				},
			}
			channelMap[channelKey] = ch
		}
		ch.OrderCount += orderCount
		ch.RefundCount += refundCount
		ch.RevenueCNY += grossRev
		ch.CostCNY += upstreamCost
		ch.ChannelFee += channelFee
		ch.RiskReserveCNY += riskReserve
		ch.RefundCNY += refundLoss

		// Accumulate SKU bucket
		sku, ok := skuMap[skuCode]
		if !ok {
			displayName := productName
			if skuCode == "UNBOUND" {
				displayName = "未绑定商品"
			}
			sku = &SKUProfitBreakdown{
				SKUCode:     skuCode,
				ProductName: displayName,
			}
			skuMap[skuCode] = sku
		}
		sku.OrderCount += orderCount
		sku.RefundCount += refundCount
		sku.GrossRevenueCNY += grossRev
		sku.UpstreamCostCNY += upstreamCost
		sku.ChannelFeeCNY += channelFee
		sku.RiskReserveCNY += riskReserve
		sku.RefundLossCNY += refundLoss

		// Accumulate attribution bucket
		attrKey := strings.TrimSpace(attrSource)
		if attrKey == "" {
			attrKey = "organic"
		}
		ad, ok := attrMap[attrKey]
		if !ok {
			ad = &AttributionProfitDetail{AttributionSource: attrKey}
			attrMap[attrKey] = ad
		}
		ad.OrderCount += orderCount
		ad.RefundCount += refundCount
		ad.GrossRevenueCNY += grossRev
		ad.TrueNetProfitCNY += netDelta
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profit rows: %w", err)
	}

	// Merge channel_spend_logs into ByAttribution for CAC and ROI calculation.
	spendArgs := []any{}
	spendFilter := ""
	if cutoff != "" {
		spendFilter = "WHERE spent_at >= ?"
		spendArgs = append(spendArgs, cutoff)
	}
	if sRows, sErr := store.Reader().QueryContext(ctx, `
		SELECT COALESCE(NULLIF(TRIM(attribution_source), ''), 'organic'),
		       COALESCE(SUM(CASE WHEN amount_cny > 0 THEN amount_cny ELSE amount_usd * ? END), 0.0)
		FROM channel_spend_logs
		`+spendFilter+`
		GROUP BY COALESCE(NULLIF(TRIM(attribution_source), ''), 'organic')
	`, append([]any{fxRate}, spendArgs...)...); sErr == nil {
		for sRows.Next() {
			var src string
			var spend float64
			if sRows.Scan(&src, &spend) == nil {
				ad, ok := attrMap[src]
				if !ok {
					ad = &AttributionProfitDetail{AttributionSource: src}
					attrMap[src] = ad
				}
				ad.SpendCNY += spend
			}
		}
		_ = sRows.Close()
	}

	// Finalize grand totals
	report.GrossRevenueCNY = round2(report.GrossRevenueCNY)
	report.UpstreamCostCNY = round2(report.UpstreamCostCNY)
	report.ChannelFeeCNY = round2(report.ChannelFeeCNY)
	report.RiskReserveCNY = round2(report.RiskReserveCNY)
	report.RefundLossCNY = round2(report.RefundLossCNY)
	report.TrueNetProfitCNY = round2(report.GrossRevenueCNY - report.UpstreamCostCNY - report.ChannelFeeCNY - report.RiskReserveCNY - report.RefundLossCNY)
	if report.OrderCount > 0 {
		report.RefundRatePct = round2(float64(report.RefundCount) / float64(report.OrderCount) * 100.0)
	}
	if report.GrossRevenueCNY > 0 {
		report.MarginPct = round2(report.TrueNetProfitCNY / report.GrossRevenueCNY * 100.0)
	}

	// Finalize channels
	for _, ch := range channelMap {
		ch.RevenueCNY = round2(ch.RevenueCNY)
		ch.CostCNY = round2(ch.CostCNY)
		ch.ChannelFee = round2(ch.ChannelFee)
		ch.RiskReserveCNY = round2(ch.RiskReserveCNY)
		ch.RefundCNY = round2(ch.RefundCNY)
		ch.TrueNetProfitCNY = round2(ch.RevenueCNY - ch.CostCNY - ch.ChannelFee - ch.RiskReserveCNY - ch.RefundCNY)
		ch.NetProfitCNY = ch.TrueNetProfitCNY
		if ch.OrderCount > 0 {
			ch.RefundRatePct = round2(float64(ch.RefundCount) / float64(ch.OrderCount) * 100.0)
		}
		if ch.RevenueCNY > 0 {
			ch.MarginPct = round2(ch.TrueNetProfitCNY / ch.RevenueCNY * 100.0)
		}
		report.ByChannel = append(report.ByChannel, *ch)
	}
	sort.Slice(report.ByChannel, func(i, j int) bool {
		return report.ByChannel[i].Channel < report.ByChannel[j].Channel
	})

	// Finalize SKUs
	for _, sku := range skuMap {
		sku.GrossRevenueCNY = round2(sku.GrossRevenueCNY)
		sku.UpstreamCostCNY = round2(sku.UpstreamCostCNY)
		sku.ChannelFeeCNY = round2(sku.ChannelFeeCNY)
		sku.RiskReserveCNY = round2(sku.RiskReserveCNY)
		sku.RefundLossCNY = round2(sku.RefundLossCNY)
		sku.TrueNetProfitCNY = round2(sku.GrossRevenueCNY - sku.UpstreamCostCNY - sku.ChannelFeeCNY - sku.RiskReserveCNY - sku.RefundLossCNY)
		if sku.OrderCount > 0 {
			sku.RefundRatePct = round2(float64(sku.RefundCount) / float64(sku.OrderCount) * 100.0)
		}
		if sku.GrossRevenueCNY > 0 {
			sku.MarginPct = round2(sku.TrueNetProfitCNY / sku.GrossRevenueCNY * 100.0)
		}
		report.BySKU = append(report.BySKU, *sku)
	}
	sort.Slice(report.BySKU, func(i, j int) bool {
		return report.BySKU[i].SKUCode < report.BySKU[j].SKUCode
	})

	// Finalize attribution ROI rows
	for _, ad := range attrMap {
		ad.GrossRevenueCNY = round2(ad.GrossRevenueCNY)
		ad.TrueNetProfitCNY = round2(ad.TrueNetProfitCNY)
		ad.SpendCNY = round2(ad.SpendCNY)
		if ad.SpendCNY > 0 {
			roi := round2(ad.TrueNetProfitCNY / ad.SpendCNY)
			ad.ROI = &roi
			if ad.OrderCount > 0 {
				cac := round2(ad.SpendCNY / float64(ad.OrderCount))
				ad.CACCNY = &cac
			}
		}
		report.ByAttribution = append(report.ByAttribution, *ad)
	}
	sort.Slice(report.ByAttribution, func(i, j int) bool {
		return report.ByAttribution[i].AttributionSource < report.ByAttribution[j].AttributionSource
	})

	return report, nil
}
