package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/xianyu"
)

func (s *Server) handleMarketPriceSuggest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keyword      string   `json:"keyword"`
		ProductName  string   `json:"product_name"`
		ProductID    *int64   `json:"product_id"`
		CostCNY      *float64 `json:"cost_cny"`
		MinProfitCNY *float64 `json:"min_profit_cny"`
		AccountID    *int64   `json:"account_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	kw := strings.TrimSpace(body.Keyword)
	if kw == "" {
		writeError(w, http.StatusBadRequest, "请输入要查询的关键词")
		return
	}

	ctx := r.Context()
	productName := strings.TrimSpace(body.ProductName)
	var costCNY, minProfitCNY float64
	if body.CostCNY != nil && *body.CostCNY > 0 {
		costCNY = *body.CostCNY
	}
	if body.MinProfitCNY != nil && *body.MinProfitCNY > 0 {
		minProfitCNY = *body.MinProfitCNY
	}

	// Fill missing cost/min_profit/name from products table when product_id is provided.
	if body.ProductID != nil && *body.ProductID > 0 && (body.CostCNY == nil || body.MinProfitCNY == nil || productName == "") {
		var dbName string
		var dbCost sql.NullFloat64
		var dbMinProfit float64
		if err := s.Store.Reader().QueryRowContext(ctx, `
			SELECT COALESCE(name, ''), upstream_cost_cny, COALESCE(min_profit_cny, 0)
			FROM products WHERE id = ?
		`, *body.ProductID).Scan(&dbName, &dbCost, &dbMinProfit); err == nil {
			if productName == "" {
				productName = strings.TrimSpace(dbName)
			}
			if body.CostCNY == nil && dbCost.Valid && dbCost.Float64 > 0 {
				costCNY = dbCost.Float64
			}
			if body.MinProfitCNY == nil && dbMinProfit > 0 {
				minProfitCNY = dbMinProfit
			}
		}
	}

	var (
		resolvedAccID int64
		cookie        string
	)
	if body.AccountID != nil && *body.AccountID > 0 {
		resolvedAccID = *body.AccountID
		cookie, _ = s.getAccountCookie(ctx, resolvedAccID)
	} else {
		_ = s.Store.DB.QueryRowContext(ctx, `
			SELECT id, cookie FROM accounts
			WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
			ORDER BY id ASC LIMIT 1
		`).Scan(&resolvedAccID, &cookie)
		if opened, decErr := s.Store.OpenCookie(cookie); decErr == nil {
			cookie = opened
		} else {
			cookie = ""
		}
	}
	if strings.TrimSpace(cookie) == "" {
		writeError(w, http.StatusBadRequest, "请先配置至少一个可用的闲鱼账号")
		return
	}

	if s.RiskGuard != nil && resolvedAccID > 0 {
		if err := s.RiskGuard.EnforceAccountRateLimit(ctx, resolvedAccID, 2*time.Second); err != nil {
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("查询过于频繁，请稍后再试: %v", err))
			return
		}
	}

	var mtopOpts *xianyu.MTOPOptions
	if resolvedAccID > 0 {
		mtopOpts = &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, resolvedAccID),
		}
	}

	items, _, err := xianyu.SearchMarketItems(ctx, cookie, kw, 1, 30, mtopOpts)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("闲鱼同行价查询失败: %v", err))
		return
	}

	rawTotal := len(items)
	cleaned := make([]xianyu.MarketItem, 0, len(items))
	for _, it := range items {
		if isBookOrMerchNoise(it.Title) {
			continue
		}
		cleaned = append(cleaned, it)
	}

	suggestion := xianyu.BuildRulePriceSuggestion(kw, cleaned, costCNY, minProfitCNY)
	suggestion.SampleTotal = rawTotal

	if eff, effErr := s.loadEffectiveSettings(ctx); effErr == nil {
		aiCfg := xianyu.AIConfig{
			BaseURL:  eff.AIBaseURL,
			APIKey:   eff.AIAPIKey,
			Model:    eff.AIModel,
			ProxyURL: eff.AIProxyURL,
		}
		if aiCfg.IsConfigured() {
			if suggestion.SampleUsed >= 2 {
				if refined, aiErr := xianyu.RefinePriceSuggestionWithAI(ctx, aiCfg, productName, suggestion, cleaned, costCNY, minProfitCNY); aiErr == nil {
					refined.SampleTotal = rawTotal
					suggestion = refined
				} else {
					suggestion.AINotice = fmt.Sprintf("AI 分析失败（%v），已按同行统计给出参考价", aiErr)
				}
			}
		} else if suggestion.SampleUsed > 0 {
			suggestion.AINotice = "未配置 AI 模型，已按同行统计给出参考价；在「系统设置 → AI」配置后可获得 AI 同款筛选与定价"
		}
	}

	writeJSON(w, http.StatusOK, suggestion)
}
