package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/wrs0918/xyhub/internal/analytics"
	"github.com/wrs0918/xyhub/internal/suppliers"
)

func (s *Server) configuredFXRate(ctx context.Context) float64 {
	if s.Store != nil && s.Store.DB != nil {
		if rawSetting, found, _ := s.Store.GetSetting(ctx, "fx_rate_usd_cny", ""); found {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(rawSetting), 64); err == nil && parsed > 0 {
				return parsed
			}
		}
	}
	return 7.25
}

func (s *Server) handleProfitAnalytics(w http.ResponseWriter, r *http.Request) {
	days := parseQueryInt(r, "days", 30)
	fx := s.configuredFXRate(r.Context())
	if rawFX := strings.TrimSpace(r.URL.Query().Get("fx")); rawFX != "" {
		if parsed, err := strconv.ParseFloat(rawFX, 64); err == nil && parsed > 0 {
			fx = parsed
		}
	}

	report, err := analytics.ComputeProfit(r.Context(), s.Store, days, fx)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	byChannel := make([]map[string]any, 0, len(report.ByChannel))
	for _, ch := range report.ByChannel {
		byChannel = append(byChannel, map[string]any{
			"channel":           ch.Channel,
			"orders_count":      ch.OrderCount,
			"refund_count":      ch.RefundCount,
			"gross_revenue_cny": ch.RevenueCNY,
			"cost_cny":          ch.CostCNY,
			"fee_cny":           ch.ChannelFee,
			"risk_reserve_cny":  ch.RiskReserveCNY,
			"refund_cny":        ch.RefundCNY,
			"refund_rate_pct":   ch.RefundRatePct,
			"net_profit_cny":    ch.TrueNetProfitCNY,
			"margin_pct":        ch.MarginPct,
		})
	}

	bySKU := make([]map[string]any, 0, len(report.BySKU))
	for _, sku := range report.BySKU {
		avgPrice := 0.0
		if sku.OrderCount > 0 {
			avgPrice = suppliers.Round2(sku.GrossRevenueCNY / float64(sku.OrderCount))
		}
		bySKU = append(bySKU, map[string]any{
			"sku_code":          sku.SKUCode,
			"product_name":      sku.ProductName,
			"orders_count":      sku.OrderCount,
			"refund_count":      sku.RefundCount,
			"avg_price_cny":     avgPrice,
			"gross_revenue_cny": sku.GrossRevenueCNY,
			"cost_cny":          sku.UpstreamCostCNY,
			"fee_cny":           sku.ChannelFeeCNY,
			"risk_reserve_cny":  sku.RiskReserveCNY,
			"refund_cny":        sku.RefundLossCNY,
			"refund_rate_pct":   sku.RefundRatePct,
			"net_profit_cny":    sku.TrueNetProfitCNY,
			"margin_pct":        sku.MarginPct,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"period_days": report.Days,
		"range":       report.Range,
		"fx_rate":     report.FXRate,
		"summary": map[string]any{
			"orders_count":      report.OrderCount,
			"fulfilled_count":   report.OrderCount - report.RefundCount,
			"refund_count":      report.RefundCount,
			"gross_revenue_cny": report.GrossRevenueCNY,
			"total_cost_cny":    report.UpstreamCostCNY,
			"total_fee_cny":     report.ChannelFeeCNY,
			"risk_reserve_cny":  report.RiskReserveCNY,
			"total_refund_cny":  report.RefundLossCNY,
			"refund_rate_pct":   report.RefundRatePct,
			"net_profit_cny":    report.TrueNetProfitCNY,
			"margin_pct":        report.MarginPct,
		},
		"by_channel":     byChannel,
		"by_sku":         bySKU,
		"by_attribution": report.ByAttribution,
	})
}
