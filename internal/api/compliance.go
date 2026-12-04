package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// WatchdogProductCheckResp matches web/src/types/index.ts WatchdogProductCheck.
type WatchdogProductCheckResp struct {
	ProductID       int64    `json:"product_id"`
	SKUCode         string   `json:"sku_code"`
	ProductName     string   `json:"product_name"`
	UpstreamSKU     string   `json:"upstream_sku,omitempty"`
	InStock         *bool    `json:"in_stock"`
	UpstreamStock   *int     `json:"upstream_stock,omitempty"`
	UpstreamCostCNY *float64 `json:"upstream_cost_cny,omitempty"`
	ActionTaken     string   `json:"action_taken,omitempty"`
	Error           *string  `json:"error,omitempty"`
	CheckedAt       string   `json:"checked_at,omitempty"`
}

// WatchdogStatusResp matches web/src/types/index.ts WatchdogStatus.
type WatchdogStatusResp struct {
	Enabled        bool                       `json:"enabled"`
	Running        bool                       `json:"running"`
	IntervalSec    int                        `json:"interval_sec"`
	LastRunAt      *string                    `json:"last_run_at"`
	LastDurationMS *int64                     `json:"last_duration_ms"`
	CheckedCount   int                        `json:"checked_count"`
	OOSCount       int                        `json:"oos_count"`
	DownshelfCount int                        `json:"downshelf_count"`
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

func (s *Server) handleListComplianceRules(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	rules, err := compliance.ListRules(r.Context(), s.Store, mode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("读取合规词库失败: %v", err))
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
		writeError(w, http.StatusInternalServerError, err.Error())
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
		Keyword   string `json:"keyword"`
		AccountID *int64 `json:"account_id"`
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
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("分析店内卡审数据失败: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleWatchdogStatus(w http.ResponseWriter, r *http.Request) {
	s.watchdogMu.RLock()
	st := s.watchdogState
	st.Running = s.watchdogActive
	s.watchdogMu.RUnlock()
	writeJSON(w, http.StatusOK, st)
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
	durMS := time.Since(started).Milliseconds()
	nowStr := db.FormatUTCTime(db.NowUTC())

	s.watchdogMu.Lock()
	defer s.watchdogMu.Unlock()
	s.watchdogActive = false
	s.watchdogState.LastRunAt = &nowStr
	s.watchdogState.LastDurationMS = &durMS

	if err != nil {
		eStr := err.Error()
		s.watchdogState.LastError = &eStr
		writeJSON(w, http.StatusOK, s.watchdogState)
		return
	}

	oosCnt := 0
	invCnt := 0
	results := make([]WatchdogProductCheckResp, 0, len(report.Results))
	for _, r := range report.Results {
		inStock := r.OK
		if r.AlertReason == "out_of_stock" || r.AlertReason == "not_found" {
			oosCnt++
			inStock = false
		}
		if r.AlertReason == "max_cost_breached" || r.AlertReason == "min_profit_breached" {
			invCnt++
		}
		action := "none"
		if r.DownshelfCount > 0 {
			action = "downshelf"
		} else if !r.OK {
			action = "alert"
		}
		var errPtr *string
		if r.AlertMessage != "" {
			msg := r.AlertMessage
			errPtr = &msg
		}
		results = append(results, WatchdogProductCheckResp{
			ProductID:       r.ProductID,
			SKUCode:         r.SKUCode,
			ProductName:     r.SKUCode,
			UpstreamSKU:     r.UpstreamSKU,
			InStock:         &inStock,
			UpstreamStock:   r.UpstreamStock,
			UpstreamCostCNY: r.UpstreamCost,
			ActionTaken:     action,
			Error:           errPtr,
			CheckedAt:       nowStr,
		})
	}

	s.watchdogState.CheckedCount = report.Checked
	s.watchdogState.OOSCount = oosCnt
	s.watchdogState.DownshelfCount = report.Downshelved
	s.watchdogState.InversionCount = invCnt
	s.watchdogState.LastError = nil
	s.watchdogState.Results = results

	writeJSON(w, http.StatusOK, s.watchdogState)
}
