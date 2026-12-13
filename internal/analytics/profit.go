package analytics

import (
	"context"
	"fmt"
	"math"
	"sort"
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

// ProfitReport is the full risk-adjusted profit analysis across channels and SKUs.
type ProfitReport struct {
	Range            string                `json:"range"`
	Days             int                   `json:"days"`
	FXRate           float64               `json:"fx_rate"`
	OrderCount       int                   `json:"order_count"`
	RefundCount      int                   `json:"refund_count"`
	GrossRevenueCNY  float64               `json:"gross_revenue_cny"`
	UpstreamCostCNY  float64               `json:"upstream_cost_cny"`
	ChannelFeeCNY    float64               `json:"channel_fee_cny"`
	RiskReserveCNY   float64               `json:"risk_reserve_cny"`
	RefundLossCNY    float64               `json:"refund_loss_cny"`
	RefundRatePct    float64               `json:"refund_rate_pct"`
	TrueNetProfitCNY float64               `json:"true_net_profit_cny"`
	MarginPct        float64               `json:"margin_pct"`
	ByChannel        []ChannelProfitDetail `json:"by_channel"`
	BySKU            []SKUProfitBreakdown  `json:"by_sku"`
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

// ComputeProfit executes a single aggregated SQL query across orders, fulfillments,
// and products to compute Gross Revenue, Upstream Cost, Channel Fees (Xianyu 0.6%
// capped at ¥60/order, GGSel 12%, SellAuth 0%, Redeem 0.6%), Risk Reserve (15%
// account / 5% code), Refund Loss, Refund Rate, and True Risk-Adjusted Net Profit
// grouped by Channel and by SKU.
func ComputeProfit(ctx context.Context, store *db.Store, days int, fxRate float64) (*ProfitReport, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if fxRate <= 0 {
		fxRate = 7.1
	}

	args := []any{fxRate}
	timeFilter := ""
	if days > 0 {
		cutoff := db.FormatUTCTime(time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour))
		timeFilter = "AND COALESCE(o.paid_at, o.order_created_at, o.created_at) >= ?"
		args = append(args, cutoff)
	}

	query := fmt.Sprintf(`
SELECT
	LOWER(COALESCE(NULLIF(TRIM(o.channel), ''), 'xianyu')) AS channel_key,
	COALESCE(NULLIF(TRIM(p.sku_code), ''), 'UNBOUND') AS sku_code,
	COALESCE(NULLIF(TRIM(p.name), ''), NULLIF(TRIM(o.item_title), ''), '未绑定商品') AS product_name,
	COUNT(o.id) AS order_count,
	SUM(CASE WHEN LOWER(o.status) IN ('refunded', '已退款') THEN 1 ELSE 0 END) AS refund_count,
	COALESCE(SUM(o.amount), 0.0) AS gross_revenue_cny,
	COALESCE(SUM(
		CASE
			WHEN f.cost_cny IS NOT NULL AND f.cost_cny > 0 THEN f.cost_cny
			WHEN p.upstream_cost_cny IS NOT NULL AND p.upstream_cost_cny > 0 THEN p.upstream_cost_cny * MAX(COALESCE(o.quantity, 1), 1)
			WHEN p.supplier_params_json IS NOT NULL AND json_valid(p.supplier_params_json) AND CAST(COALESCE(json_extract(p.supplier_params_json, '$.cost_cny'), 0) AS REAL) > 0
				THEN CAST(json_extract(p.supplier_params_json, '$.cost_cny') AS REAL) * MAX(COALESCE(o.quantity, 1), 1)
			WHEN p.supplier_params_json IS NOT NULL AND json_valid(p.supplier_params_json) AND CAST(COALESCE(json_extract(p.supplier_params_json, '$.cost_usd'), 0) AS REAL) > 0
				THEN CAST(json_extract(p.supplier_params_json, '$.cost_usd') AS REAL) * ? * MAX(COALESCE(o.quantity, 1), 1)
			ELSE 0.0
		END
	), 0.0) AS upstream_cost_cny,
	COALESCE(SUM(
		CASE
			WHEN LOWER(o.status) IN ('refunded', '已退款') THEN 0.0
			WHEN LOWER(COALESCE(NULLIF(TRIM(o.channel), ''), 'xianyu')) = 'xianyu' THEN MIN(o.amount * 0.006, 60.0)
			WHEN LOWER(COALESCE(NULLIF(TRIM(o.channel), ''), 'xianyu')) IN ('ggsel', 'digiseller') THEN o.amount * 0.12
			WHEN LOWER(COALESCE(NULLIF(TRIM(o.channel), ''), 'xianyu')) = 'sellauth' THEN 0.0
			WHEN LOWER(COALESCE(NULLIF(TRIM(o.channel), ''), 'xianyu')) = 'redeem' THEN o.amount * 0.006
			ELSE 0.0
		END
	), 0.0) AS channel_fee_cny,
	COALESCE(SUM(
		CASE
			WHEN LOWER(o.status) IN ('refunded', '已退款') THEN 0.0
			WHEN LOWER(COALESCE(p.warranty_type, 'first_login')) = 'first_login' THEN o.amount * 0.15
			ELSE o.amount * 0.05
		END
	), 0.0) AS risk_reserve_cny,
	COALESCE(SUM(
		CASE
			WHEN LOWER(o.status) IN ('refunded', '已退款') THEN o.amount
			ELSE 0.0
		END
	), 0.0) AS refund_loss_cny
FROM orders o
LEFT JOIN fulfillments f ON f.order_id = o.id
LEFT JOIN products p ON p.id = o.product_id
WHERE LOWER(o.status) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
  %s
GROUP BY channel_key, sku_code, product_name
`, timeFilter)

	rows, err := store.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("compute profit query: %w", err)
	}
	defer rows.Close()

	report := &ProfitReport{
		Range:     rangeLabel(days),
		Days:      days,
		FXRate:    fxRate,
		ByChannel: []ChannelProfitDetail{},
		BySKU:     []SKUProfitBreakdown{},
	}

	channelMap := map[string]*ChannelProfitDetail{}
	skuMap := map[string]*SKUProfitBreakdown{}

	for rows.Next() {
		var (
			channelKey   string
			skuCode      string
			productName  string
			orderCount   int
			refundCount  int
			grossRev     float64
			upstreamCost float64
			channelFee   float64
			riskReserve  float64
			refundLoss   float64
		)
		if err := rows.Scan(
			&channelKey,
			&skuCode,
			&productName,
			&orderCount,
			&refundCount,
			&grossRev,
			&upstreamCost,
			&channelFee,
			&riskReserve,
			&refundLoss,
		); err != nil {
			return nil, fmt.Errorf("scan profit row: %w", err)
		}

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
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profit rows: %w", err)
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

	return report, nil
}
