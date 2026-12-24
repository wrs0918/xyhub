package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/autopilot"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// WatchdogProductCheckResp matches web/src/types/index.ts WatchdogProductCheck.
type WatchdogProductCheckResp struct {
	ProductID       int64    `json:"product_id"`
	SKUCode         string   `json:"sku_code"`
	ProductName     string   `json:"product_name"`
	SupplierName    string   `json:"supplier_name,omitempty"`
	UpstreamSKU     string   `json:"upstream_sku,omitempty"`
	InStock         *bool    `json:"in_stock"`
	UpstreamStock   *int     `json:"upstream_stock,omitempty"`
	UpstreamCostCNY *float64 `json:"upstream_cost_cny,omitempty"`
	DefaultPriceCNY *float64 `json:"default_price_cny,omitempty"`
	MarginCNY       *float64 `json:"margin_cny,omitempty"`
	AlertReason         string   `json:"alert_reason,omitempty"`
	AlertMessage        string   `json:"alert_message,omitempty"`
	ActionTaken         string   `json:"action_taken,omitempty"`
	OOSStrategy         string   `json:"oos_strategy,omitempty"`
	PriceProtectedCount int      `json:"price_protected_count"`
	PriceRestoredCount  int      `json:"price_restored_count"`
	RelistedCount       int      `json:"relisted_count,omitempty"`
	PriceFollowedCount  int      `json:"price_followed_count,omitempty"`
	FollowPriceCNY      *float64 `json:"follow_price_cny,omitempty"`
	Error               *string  `json:"error,omitempty"`
	CheckedAt           string   `json:"checked_at,omitempty"`
}

// WatchdogStatusResp matches web/src/types/index.ts WatchdogStatus.
type WatchdogStatusResp struct {
	Enabled        bool                       `json:"enabled"`
	Running        bool                       `json:"running"`
	IntervalSec    int                        `json:"interval_sec"`
	OOSStrategy    string                     `json:"oos_strategy,omitempty"`
	LastRunAt      *string                    `json:"last_run_at"`
	LastDurationMS *int64                     `json:"last_duration_ms"`
	CheckedCount   int                        `json:"checked_count"`
	OOSCount       int                        `json:"oos_count"`
	DownshelfCount int                        `json:"downshelf_count"`
	Relisted       int                        `json:"relisted,omitempty"`
	PriceProtected int                        `json:"price_protected"`
	PriceRestored  int                        `json:"price_restored"`
	PriceFollowed  int                        `json:"price_followed,omitempty"`
	InversionCount int                        `json:"inversion_count"`
	LastError      *string                    `json:"last_error"`
	Results        []WatchdogProductCheckResp `json:"results"`
}

func (s *Server) handleComplianceScan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Text        string `json:"text"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	desc := body.Description
	if strings.TrimSpace(desc) == "" && strings.TrimSpace(body.Text) != "" {
		desc = body.Text
	}
	res, err := compliance.ScanContentWithStore(r.Context(), s.Store, body.Title, desc)
	if err != nil {
		// Fall back to in-memory default rules if DB is unavailable.
		res = compliance.ScanContent(body.Title, desc)
	}

	riskLevel := "low"
	switch res.Verdict {
	case compliance.VerdictBlock:
		riskLevel = "high"
	case compliance.VerdictWarn:
		riskLevel = "medium"
	}

	type hitDTO struct {
		Word           string `json:"word"`
		Term           string `json:"term"`
		MatchedText    string `json:"matched_text"`
		Replacement    string `json:"replacement"`
		Reason         string `json:"reason,omitempty"`
		Suggestion     string `json:"suggestion,omitempty"`
		EvidenceSource string `json:"evidence_source,omitempty"`
		Category       string `json:"category"`
		Severity       string `json:"severity"`
		Field          string `json:"field"`
		Positions      []int  `json:"positions"`
	}
	hits := make([]hitDTO, 0, len(res.Hits))
	suggestions := make([]string, 0, len(res.Hits))
	seenSug := map[string]bool{}
	for _, h := range res.Hits {
		sev := "warn"
		if h.Severity == "high" {
			sev = "block"
		}
		hits = append(hits, hitDTO{
			Word:           h.Term,
			Term:           h.Term,
			MatchedText:    h.MatchedText,
			Replacement:    h.Replacement,
			Reason:         h.Reason,
			Suggestion:     h.Suggestion,
			EvidenceSource: h.EvidenceSource,
			Category:       h.Category,
			Severity:       sev,
			Field:          h.Field,
			Positions:      []int{h.Position},
		})
		if h.Suggestion != "" && !seenSug[h.Suggestion] {
			seenSug[h.Suggestion] = true
			suggestions = append(suggestions, h.Term+": "+h.Suggestion)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"safe":                  res.Passed && len(hits) == 0,
		"passed":                res.Passed,
		"verdict":               res.Verdict,
		"risk_level":            riskLevel,
		"score":                 res.Score,
		"hits":                  hits,
		"warnings":              res.Warnings,
		"suggestions":           suggestions,
		"sanitized_title":       res.SanitizedTitle,
		"sanitized_description": res.SanitizedDescription,
	})
}

func (s *Server) loadComplianceFallbackAI(ctx context.Context) compliance.ImageOCRFallbackAI {
	aiCfg := xianyu.LoadAICSConfig(ctx, s.Store, s.fallbackAIConfig()).ToAIConfig()
	return compliance.ImageOCRFallbackAI{
		BaseURL:    aiCfg.BaseURL,
		APIKey:     aiCfg.APIKey,
		Model:      aiCfg.Model,
		ProxyURL:   aiCfg.ProxyURL,
		HTTPClient: s.ImageOCRHTTPClient,
	}
}

func (s *Server) handleComplianceScanImage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ImagePath string `json:"image_path"`
		ImageURL  string `json:"image_url"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	target := strings.TrimSpace(body.ImagePath)
	if target == "" {
		target = strings.TrimSpace(body.ImageURL)
	}
	if target == "" {
		writeError(w, http.StatusBadRequest, "image_path 或 image_url 不能为空")
		return
	}

	ctx := r.Context()
	ocrCfg := compliance.LoadImageOCRConfig(ctx, s.Store, s.loadComplianceFallbackAI(ctx))
	// Explicit manual scan endpoint runs OCR when configured, or returns ConfigMissing (HTTP 400).
	ocrCfg.Enabled = true
	if !ocrCfg.IsConfigured() {
		res := compliance.ImageOCRResult{
			Passed:        false,
			ConfigMissing: true,
			Verdict:       compliance.VerdictBlock,
			Reason:        "已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口",
		}
		writeJSON(w, http.StatusBadRequest, res)
		return
	}

	staticRoot := "data"
	if s.Cfg != nil && strings.TrimSpace(s.Cfg.DataDir) != "" {
		staticRoot = s.Cfg.DataDir
	}
	res, err := compliance.ScanImageFileOrURLWithOCR(ctx, s.Store, ocrCfg, staticRoot, target)
	if err != nil && (res.ConfigMissing || strings.Contains(res.Reason, "未通过安全校验") || strings.Contains(res.Reason, "受限路径")) {
		writeJSON(w, http.StatusBadRequest, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleComplianceScanImages(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ImageURLs []string `json:"image_urls"`
		ItemID    string   `json:"item_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ctx := r.Context()
	targets := make([]string, 0, len(body.ImageURLs))
	for _, u := range body.ImageURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			targets = append(targets, trimmed)
		}
	}
	if len(targets) == 0 && strings.TrimSpace(body.ItemID) != "" {
		var imgJSON string
		if err := s.Store.Reader().QueryRowContext(ctx, `
			SELECT COALESCE(image_urls_json, '[]') FROM platform_items WHERE item_id = ? LIMIT 1
		`, strings.TrimSpace(body.ItemID)).Scan(&imgJSON); err == nil {
			_ = json.Unmarshal([]byte(imgJSON), &targets)
		}
	}
	if len(targets) == 0 {
		writeError(w, http.StatusBadRequest, "未提供需要检测的图片地址")
		return
	}
	if len(targets) > 9 {
		targets = targets[:9]
	}

	ocrCfg := compliance.LoadImageOCRConfig(ctx, s.Store, s.loadComplianceFallbackAI(ctx))
	ocrCfg.Enabled = true
	if !ocrCfg.IsConfigured() {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":      false,
			"passed":  false,
			"results": []any{},
			"message": "未配置有效的 Vision/AI 模型接口，无法执行图片文字合规检测",
		})
		return
	}

	staticRoot := "data"
	if s.Cfg != nil && strings.TrimSpace(s.Cfg.DataDir) != "" {
		staticRoot = s.Cfg.DataDir
	}

	type imageScanItemResult struct {
		Index         int                   `json:"index"`
		URL           string                `json:"url"`
		Passed        bool                  `json:"passed"`
		ExtractedText string                `json:"extracted_text,omitempty"`
		Hits          []types.ComplianceHit `json:"hits,omitempty"`
		Message       string                `json:"message,omitempty"`
	}

	results := make([]imageScanItemResult, 0, len(targets))
	allPassed := true
	for i, imgURL := range targets {
		res, err := compliance.ScanImageFileOrURLWithOCR(ctx, s.Store, ocrCfg, staticRoot, imgURL)
		passed := err == nil && res.Passed && res.Verdict != compliance.VerdictBlock
		if !passed {
			allPassed = false
		}
		msg := res.Reason
		if passed && strings.TrimSpace(msg) == "" {
			msg = "未发现明显违规文字或引流水印"
		}
		results = append(results, imageScanItemResult{
			Index:         i + 1,
			URL:           imgURL,
			Passed:        passed,
			ExtractedText: res.ExtractedText,
			Hits:          res.ComplianceHits,
			Message:       msg,
		})
	}
	status := "success"
	summary := fmt.Sprintf("检测 %d 张图片，全部通过", len(results))
	if !allPassed {
		status = "failed"
		summary = fmt.Sprintf("检测 %d 张图片，存在疑似违规图片", len(results))
	}
	_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
		TaskType: "image_ocr_gate",
		TargetID: strings.TrimSpace(body.ItemID),
		Status:   status,
		Message:  summary,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"passed":  allPassed,
		"results": results,
		"message": summary,
	})
}

func (s *Server) handleListComplianceRules(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	rules, err := compliance.ListRules(r.Context(), s.Store, mode)
	if err != nil {
		writeInternalError(w, r, "读取合规词库失败", err)
		return
	}
	writeJSON(w, http.StatusOK, rules)
}

func (s *Server) handleUpsertComplianceRule(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Term           string `json:"term"`
		Mode           string `json:"mode"`
		Category       string `json:"category"`
		Severity       string `json:"severity"`
		Penalty        *int   `json:"penalty"`
		Replacement    string `json:"replacement"`
		Reason         string `json:"reason"`
		EvidenceSource string `json:"evidence_source"`
		Enabled        *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Term) == "" {
		writeError(w, http.StatusBadRequest, "term 不能为空")
		return
	}
	item, err := compliance.UpsertRule(r.Context(), s.Store, compliance.UpsertRuleInput{
		Term:           body.Term,
		Mode:           body.Mode,
		Category:       body.Category,
		Severity:       body.Severity,
		Penalty:        body.Penalty,
		Replacement:    body.Replacement,
		Reason:         body.Reason,
		EvidenceSource: body.EvidenceSource,
		Enabled:        body.Enabled,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handlePatchComplianceRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效规则 ID")
		return
	}
	var body struct {
		Term           *string `json:"term"`
		Mode           *string `json:"mode"`
		Category       *string `json:"category"`
		Severity       *string `json:"severity"`
		Penalty        *int    `json:"penalty"`
		Replacement    *string `json:"replacement"`
		Reason         *string `json:"reason"`
		EvidenceSource *string `json:"evidence_source"`
		Enabled        *bool   `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	item, err := compliance.PatchRule(r.Context(), s.Store, id, compliance.PatchRuleInput{
		Term:           body.Term,
		Mode:           body.Mode,
		Category:       body.Category,
		Severity:       body.Severity,
		Penalty:        body.Penalty,
		Replacement:    body.Replacement,
		Reason:         body.Reason,
		EvidenceSource: body.EvidenceSource,
		Enabled:        body.Enabled,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "规则不存在")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleDeleteComplianceRule(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效规则 ID")
		return
	}
	deleted, err := compliance.DeleteRule(r.Context(), s.Store, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "规则不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

var bookNoiseKeywords = []string{
	"实体书", "纸质书", "正版书", "二手书", "全新书籍", "书籍", "图书", "教材",
	"教程书", "出版社", "精装", "平装", "小说", "漫画", "杂志",
	"周边", "手办", "抱枕", "贴纸", "徽章", "钥匙扣", "鼠标垫", "手机壳",
	"卫衣", "T恤", "短袖", "帆布包", "挂件", "立牌", "明信片",
}

func isBookOrMerchNoise(title string) bool {
	lower := strings.ToLower(title)
	for _, kw := range bookNoiseKeywords {
		if strings.Contains(lower, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

func (s *Server) handleComplianceProbeKeyword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keyword     string `json:"keyword"`
		CategoryKey string `json:"category_key"`
		AccountID   *int64 `json:"account_id"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Keyword) == "" {
		writeError(w, http.StatusBadRequest, "keyword 不能为空")
		return
	}
	kw := strings.TrimSpace(body.Keyword)
	ctx := r.Context()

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
		writeError(w, http.StatusBadRequest, "请先配置至少一个可用的闲鱼个人账号 Cookie")
		return
	}

	if s.RiskGuard != nil && resolvedAccID > 0 {
		if err := s.RiskGuard.EnforceAccountRateLimit(ctx, resolvedAccID, 2*time.Second); err != nil {
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("触发风控限流: %v", err))
			return
		}
	}

	var mtopOpts *xianyu.MTOPOptions
	if resolvedAccID > 0 {
		mtopOpts = &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, resolvedAccID),
		}
	}

	items, ref, err := xianyu.SearchMarketItems(ctx, cookie, kw, 1, 20, mtopOpts)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("闲鱼搜索探针失败: %v", err))
		return
	}

	bookNoise := 0
	sampleTitles := make([]string, 0, 5)
	for _, it := range items {
		if isBookOrMerchNoise(it.Title) {
			bookNoise++
		}
		if len(sampleTitles) < 5 && strings.TrimSpace(it.Title) != "" {
			sampleTitles = append(sampleTitles, it.Title)
		}
	}

	verdict := "visible"
	msg := fmt.Sprintf("闲鱼实时搜索返回 %d 条商品，曝光正常。", len(items))
	if len(items) == 0 {
		verdict = "blocked"
		msg = "闲鱼实时搜索返回 0 条结果，该词极可能已被平台搜索屏蔽。"
		if catKey := strings.TrimSpace(body.CategoryKey); catKey != "" {
			if bErr := autopilot.BlacklistCategory(ctx, s.Store, s.NotifySvc, catKey, 0, fmt.Sprintf("精准搜索探针「%s」返回 0 条（疑似搜索屏蔽）", kw)); bErr != nil {
				writeInternalError(w, r, "blacklist category on probe failure", bErr)
				return
			}
			msg += fmt.Sprintf(" 已自动拉黑品类「%s」。", catKey)
		}
	} else if len(items) >= 2 && bookNoise*4 >= len(items)*3 {
		verdict = "shadow_filtered"
		msg = fmt.Sprintf("返回 %d 条中 %d 条为实体书/周边噪声（≥75%%），虚拟数字商品可能被搜索折叠。", len(items), bookNoise)
	}

	alreadyInRules, _ := compliance.HasRuleTerm(ctx, s.Store, kw)

	writeJSON(w, http.StatusOK, types.KeywordProbeResult{
		Keyword:        kw,
		Verdict:        verdict,
		Count:          len(items),
		BookNoiseCount: bookNoise,
		MedianPriceCNY: ref.MedianPriceCNY,
		SampleTitles:   sampleTitles,
		AlreadyInRules: alreadyInRules,
		Message:        msg,
	})
}

func (s *Server) handleComplianceAuditInsights(w http.ResponseWriter, r *http.Request) {
	accID := parseQueryInt64Ptr(r, "account_id")
	res, err := compliance.AnalyzeStoreAuditDiff(r.Context(), s.Store, accID)
	if err != nil {
		writeInternalError(w, r, "分析店内卡审数据失败", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleWatchdogStatus(w http.ResponseWriter, r *http.Request) {
	s.watchdogMu.RLock()
	st := s.watchdogState
	st.Running = s.watchdogActive
	s.watchdogMu.RUnlock()
	if s.Store != nil && s.Store.DB != nil {
		if raw, found, _ := s.Store.GetSetting(r.Context(), "watchdog_interval_sec", ""); found {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n >= 60 && n <= 86400 {
				st.IntervalSec = n
			}
		}
		if raw, found, _ := s.Store.GetSetting(r.Context(), "watchdog_oos_strategy", ""); found {
			st.OOSStrategy = strings.TrimSpace(raw)
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) recordWatchdogReport(report *watchdog.RunReport, duration time.Duration, err error) WatchdogStatusResp {
	durMS := duration.Milliseconds()
	nowStr := db.FormatUTCTime(db.NowUTC())

	var snapshot WatchdogStatusResp
	s.watchdogMu.Lock()
	s.watchdogActive = false
	s.watchdogState.LastRunAt = &nowStr
	s.watchdogState.LastDurationMS = &durMS

	if err != nil {
		eStr := err.Error()
		s.watchdogState.LastError = &eStr
		snapshot = s.watchdogState
		s.watchdogMu.Unlock()
		s.EmitEvent("watchdog.updated", map[string]any{
			"checked":   snapshot.CheckedCount,
			"oos":       snapshot.OOSCount,
			"inversion": snapshot.InversionCount,
			"relisted":  snapshot.Relisted,
			"error":     eStr,
		})
		return snapshot
	}
	if report == nil {
		snapshot = s.watchdogState
		s.watchdogMu.Unlock()
		return snapshot
	}

	oosCnt := 0
	invCnt := 0
	results := make([]WatchdogProductCheckResp, 0, len(report.Results))
	for _, r := range report.Results {
		var inStockPtr *bool
		if r.InStock != nil {
			v := *r.InStock
			inStockPtr = &v
		} else if r.AlertReason == "out_of_stock" || r.AlertReason == "not_found" {
			f := false
			inStockPtr = &f
		} else if r.OK {
			t := true
			inStockPtr = &t
		}
		if r.AlertReason == "out_of_stock" || r.AlertReason == "not_found" {
			oosCnt++
		}
		if r.AlertReason == "max_cost_breached" || r.AlertReason == "min_profit_breached" {
			invCnt++
		}
		action := "none"
		switch {
		case r.PriceFollowedCount > 0 || r.FollowPriceCNY != nil:
			action = "price_follow"
		case r.PriceProtectedCount > 0:
			action = "price_hike"
		case r.PriceRestoredCount > 0:
			action = "price_restored"
		case r.RelistedCount > 0:
			action = "reshelf"
		case r.DownshelfCount > 0:
			action = "downshelf"
		case !r.OK:
			action = "alert"
		}
		var errPtr *string
		// Only mark Error for real probe/lookup failures; cost/stock alerts belong in alert_message so UI renders proper badges.
		if (r.AlertReason == "lookup_failed" || r.AlertReason == "not_found") && r.AlertMessage != "" {
			msg := r.AlertMessage
			errPtr = &msg
		}
		prodName := strings.TrimSpace(r.ProductName)
		if prodName == "" {
			prodName = r.SKUCode
		}
		var defPricePtr, marginPtr *float64
		if r.DefaultPriceCNY > 0 {
			dp := r.DefaultPriceCNY
			defPricePtr = &dp
			if r.UpstreamCost != nil {
				m := suppliers.Round2(dp - *r.UpstreamCost)
				marginPtr = &m
			}
		}
		results = append(results, WatchdogProductCheckResp{
			ProductID:           r.ProductID,
			SKUCode:             r.SKUCode,
			ProductName:         prodName,
			SupplierName:        r.SupplierName,
			UpstreamSKU:         r.UpstreamSKU,
			InStock:             inStockPtr,
			UpstreamStock:       r.UpstreamStock,
			UpstreamCostCNY:     r.UpstreamCost,
			DefaultPriceCNY:     defPricePtr,
			MarginCNY:           marginPtr,
			AlertReason:         r.AlertReason,
			AlertMessage:        r.AlertMessage,
			ActionTaken:         action,
			OOSStrategy:         r.OOSStrategy,
			PriceProtectedCount: r.PriceProtectedCount,
			PriceRestoredCount:  r.PriceRestoredCount,
			RelistedCount:       r.RelistedCount,
			PriceFollowedCount:  r.PriceFollowedCount,
			FollowPriceCNY:      r.FollowPriceCNY,
			Error:               errPtr,
			CheckedAt:           nowStr,
		})
	}

	s.watchdogState.CheckedCount = report.Checked
	s.watchdogState.OOSCount = oosCnt
	s.watchdogState.DownshelfCount = report.Downshelved
	s.watchdogState.Relisted = report.Relisted
	s.watchdogState.PriceProtected = report.PriceProtected
	s.watchdogState.PriceRestored = report.PriceRestored
	s.watchdogState.PriceFollowed = report.PriceFollowed
	s.watchdogState.InversionCount = invCnt
	s.watchdogState.LastError = nil
	s.watchdogState.Results = results
	snapshot = s.watchdogState
	s.watchdogMu.Unlock()

	s.EmitEvent("watchdog.updated", map[string]any{
		"checked":   snapshot.CheckedCount,
		"oos":       snapshot.OOSCount,
		"inversion": snapshot.InversionCount,
		"relisted":  snapshot.Relisted,
	})
	return snapshot
}

func (s *Server) handleWatchdogRun(w http.ResponseWriter, r *http.Request) {
	s.watchdogMu.Lock()
	if s.watchdogActive {
		st := s.watchdogState
		st.Running = true
		s.watchdogMu.Unlock()
		writeJSON(w, http.StatusOK, st)
		return
	}
	s.watchdogActive = true
	s.watchdogMu.Unlock()

	started := time.Now()
	report, err := s.Watchdog.RunOnce(r.Context())
	// Note: s.Watchdog.OnReport already records the report if wired, but calling recordWatchdogReport
	// ensures state is always updated even if Watchdog was constructed without OnReport.
	st := s.recordWatchdogReport(report, time.Since(started), err)
	if s.Store != nil && s.Store.DB != nil {
		if raw, found, _ := s.Store.GetSetting(r.Context(), "watchdog_interval_sec", ""); found {
			if n, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && n >= 60 && n <= 86400 {
				st.IntervalSec = n
			}
		}
		if raw, found, _ := s.Store.GetSetting(r.Context(), "watchdog_oos_strategy", ""); found {
			st.OOSStrategy = strings.TrimSpace(raw)
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleWatchdogApplyStrategy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OOSStrategy     string   `json:"oos_strategy"`
		OOSHikePriceCNY *float64 `json:"oos_hike_price_cny"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	strategy := strings.TrimSpace(body.OOSStrategy)
	switch strategy {
	case "price_hike", "downshelf", "alert_only":
	default:
		writeError(w, http.StatusBadRequest, "oos_strategy 必须为 price_hike / downshelf / alert_only")
		return
	}

	ctx := r.Context()
	hikePrice := 999.0
	if raw, found, _ := s.Store.GetSetting(ctx, "watchdog_hike_price_cny", ""); found {
		if parsed, convErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); convErr == nil && parsed > 0 {
			hikePrice = parsed
		}
	}
	if body.OOSHikePriceCNY != nil {
		if *body.OOSHikePriceCNY <= 0 {
			writeError(w, http.StatusBadRequest, "oos_hike_price_cny 必须大于 0")
			return
		}
		hikePrice = *body.OOSHikePriceCNY
	}

	_ = s.Store.SetSetting(ctx, "watchdog_oos_strategy", strategy)
	_ = s.Store.SetSetting(ctx, "watchdog_hike_price_cny", strconv.FormatFloat(hikePrice, 'f', -1, 64))

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(ctx, `
		UPDATE products
		SET oos_strategy = ?, oos_hike_price_cny = ?, updated_at = ?
		WHERE active = 1 AND LOWER(delivery_mode) = 'supplier'
	`, strategy, hikePrice, nowStr)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	updatedProducts, _ := res.RowsAffected()

	s.watchdogMu.Lock()
	s.watchdogState.OOSStrategy = strategy
	s.watchdogMu.Unlock()

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "watchdog.apply_strategy", fmt.Sprintf("应用上游断货保权重策略 %s (挂价 ¥%.2f)，更新 %d 个商品", strategy, hikePrice, updatedProducts))

	writeJSON(w, http.StatusOK, map[string]any{
		"updated_products":   updatedProducts,
		"oos_strategy":       strategy,
		"oos_hike_price_cny": hikePrice,
	})
}
