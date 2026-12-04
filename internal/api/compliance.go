package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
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
	res := compliance.ScanContent(body.Title, desc)

	riskLevel := "low"
	switch res.Verdict {
	case compliance.VerdictBlock:
		riskLevel = "high"
	case compliance.VerdictWarn:
		riskLevel = "medium"
	}

	type hitDTO struct {
		Word       string `json:"word"`
		Term       string `json:"term"`
		Category   string `json:"category"`
		Severity   string `json:"severity"`
		Field      string `json:"field"`
		Suggestion string `json:"suggestion,omitempty"`
		Positions  []int  `json:"positions"`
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
			Word:       h.Term,
			Term:       h.Term,
			Category:   h.Category,
			Severity:   sev,
			Field:      h.Field,
			Suggestion: h.Suggestion,
			Positions:  []int{h.Position},
		})
		if h.Suggestion != "" && !seenSug[h.Suggestion] {
			seenSug[h.Suggestion] = true
			suggestions = append(suggestions, h.Term+": "+h.Suggestion)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"safe":        res.Passed && len(hits) == 0,
		"passed":      res.Passed,
		"verdict":     res.Verdict,
		"risk_level":  riskLevel,
		"score":       res.Score,
		"hits":        hits,
		"warnings":    res.Warnings,
		"suggestions": suggestions,
	})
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
