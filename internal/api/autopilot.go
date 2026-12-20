package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/autopilot"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type opportunityDTO struct {
	ID                 int64                     `json:"id"`
	Channel            string                    `json:"channel"`
	SupplierID         int64                     `json:"supplier_id"`
	SupplierName       string                    `json:"supplier_name,omitempty"`
	UpstreamSKU        string                    `json:"upstream_sku"`
	ProductID          *int64                    `json:"product_id"`
	PresetID           *int64                    `json:"preset_id,omitempty"`
	Title              string                    `json:"title"`
	CategoryKey        string                    `json:"category_key"`
	CategoryRisk       string                    `json:"category_risk"`
	CostCNY            float64                   `json:"cost_cny"`
	SuggestedPriceCNY  float64                   `json:"suggested_price_cny"`
	EstNetProfitCNY    float64                   `json:"est_net_profit_cny"`
	EstMarginPct       float64                   `json:"est_margin_pct"`
	RefundRiskCNY      float64                   `json:"refund_risk_cny"`
	DemandScore        float64                   `json:"demand_score"`
	UpstreamStock      *int                      `json:"upstream_stock"`
	InStock            bool                      `json:"in_stock"`
	PeerCount          int                       `json:"peer_count"`
	PeerMedianPriceCNY *float64                  `json:"peer_median_price_cny"`
	PeerWantSum        int                       `json:"peer_want_sum"`
	ComplianceStatus   string                    `json:"compliance_status"`
	Score              float64                   `json:"score"`
	ScoreBreakdown     *autopilot.ScoreBreakdown `json:"score_breakdown,omitempty"`
	Status             string                    `json:"status"`
	RejectReason       string                    `json:"reject_reason"`
	ImageFailCount     int                       `json:"image_fail_count,omitempty"`
	ImageFailReason    string                    `json:"image_fail_reason,omitempty"`
	ImageNextRetryAt   *string                   `json:"image_next_retry_at,omitempty"`
	EligibilityReason  string                    `json:"eligibility_reason,omitempty"`
	ViolationReason    string                    `json:"violation_reason,omitempty"`
	ListedItemID       string                    `json:"listed_item_id,omitempty"`
	ListedAccountID    *int64                    `json:"listed_account_id,omitempty"`
	ListedAt           *string                   `json:"listed_at,omitempty"`
	CreatedAt          string                    `json:"created_at"`
	UpdatedAt          string                    `json:"updated_at"`
}

type categoryBlacklistDTO struct {
	CategoryKey string `json:"category_key"`
	Reason      string `json:"reason"`
	CreatedAt   string `json:"created_at"`
}

type autopilotSummaryDTO struct {
	AutolistEnabled            bool     `json:"autolist_enabled"`
	AutomationEnabled          bool     `json:"automation_enabled"`
	ListedToday                int      `json:"listed_today"`
	RemainingToday             int      `json:"remaining_today"`
	DailyCap                   int      `json:"daily_cap"`
	OnlineCount                int      `json:"online_count"`
	OnlineCap                  int      `json:"online_cap"`
	MinProfitCNY               float64  `json:"min_profit_cny"`
	MinMarginPct               float64  `json:"min_margin_pct"`
	ProbeAfterMin              int      `json:"probe_after_min"`
	RulesAutocleanEnabled      bool     `json:"rules_autoclean_enabled"`
	RulesAutogenEnabled        bool     `json:"rules_autogen_enabled"`
	RulesAutogenBatchCap       int      `json:"rules_autogen_batch_cap"`
	RulesAutogenTotalCap       int      `json:"rules_autogen_total_cap"`
	CandidateCount             int      `json:"candidate_count"`
	ListedCount                int      `json:"listed_count"`
	ProbationCount             int      `json:"probation_count"`
	RejectedCount              int      `json:"rejected_count"`
	BlacklistedCount           int      `json:"blacklisted_count"`
	BlacklistedCategoriesCount int      `json:"blacklisted_categories_count"`
	NextScanAt                 *string  `json:"next_scan_at,omitempty"`
	NextPublishEarliestAt      *string  `json:"next_publish_earliest_at,omitempty"`
	BlockedReasons             []string `json:"blocked_reasons"`
	PausedReason               string   `json:"paused_reason,omitempty"`
}

func (s *Server) handleAutopilotOpportunities(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := db.EnsureAutopilotMigrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "ensure autopilot migrations", err)
		return
	}

	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)
	alCfg, err := s.Store.GetAutolistConfig(ctx)
	if err != nil {
		writeInternalError(w, r, "load autolist config", err)
		return
	}
	pausedReason, _, _ := s.Store.GetSetting(ctx, "autolist_paused_reason", "")

	nowCST := db.NowUTC().In(cstZone)
	dayStartUTC := db.FormatUTCTime(time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 0, 0, 0, 0, cstZone).UTC())

	summary := autopilotSummaryDTO{
		AutolistEnabled:       alCfg.Enabled,
		AutomationEnabled:     autoEnabled,
		DailyCap:              alCfg.DailyCap,
		OnlineCap:             alCfg.OnlineCap,
		MinProfitCNY:          alCfg.MinProfitCNY,
		MinMarginPct:          alCfg.MinMarginPct,
		ProbeAfterMin:         alCfg.ProbeAfterMin,
		RulesAutocleanEnabled: alCfg.RulesAutocleanEnabled,
		RulesAutogenEnabled:   alCfg.RulesAutogenEnabled,
		RulesAutogenBatchCap:  alCfg.RulesAutogenBatchCap,
		RulesAutogenTotalCap:  alCfg.RulesAutogenTotalCap,
		BlockedReasons:        []string{},
		PausedReason:          strings.TrimSpace(pausedReason),
	}

	if err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM platform_items WHERE LOWER(status) = 'online'
	`).Scan(&summary.OnlineCount); err != nil {
		writeInternalError(w, r, "count online items", err)
		return
	}
	if err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM opportunity_pool
		WHERE status IN ('listed', 'probation') AND listed_at IS NOT NULL AND listed_at >= ?
	`, dayStartUTC).Scan(&summary.ListedToday); err != nil {
		writeInternalError(w, r, "count autolist today", err)
		return
	}

	// Count by status (close rows immediately before next query).
	statusRows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT status, COUNT(*) FROM opportunity_pool GROUP BY status
	`)
	if err != nil {
		writeInternalError(w, r, "count opportunities by status", err)
		return
	}
	for statusRows.Next() {
		var st string
		var cnt int
		if statusRows.Scan(&st, &cnt) == nil {
			switch st {
			case autopilot.StatusCandidate:
				summary.CandidateCount = cnt
			case autopilot.StatusListed:
				summary.ListedCount = cnt
			case autopilot.StatusProbation:
				summary.ProbationCount = cnt
			case autopilot.StatusRejected:
				summary.RejectedCount = cnt
			case autopilot.StatusBlacklisted:
				summary.BlacklistedCount = cnt
			}
		}
	}
	if rErr := statusRows.Err(); rErr != nil {
		_ = statusRows.Close()
		writeInternalError(w, r, "iterate opportunity status counts", rErr)
		return
	}
	_ = statusRows.Close()

	// Load blacklisted categories.
	blRows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT category_key, reason, created_at FROM category_blacklist ORDER BY created_at DESC
	`)
	if err != nil {
		writeInternalError(w, r, "query category_blacklist", err)
		return
	}
	blacklistedCats := []categoryBlacklistDTO{}
	for blRows.Next() {
		var b categoryBlacklistDTO
		if blRows.Scan(&b.CategoryKey, &b.Reason, &b.CreatedAt) == nil {
			blacklistedCats = append(blacklistedCats, b)
		}
	}
	if rErr := blRows.Err(); rErr != nil {
		_ = blRows.Close()
		writeInternalError(w, r, "iterate category_blacklist", rErr)
		return
	}
	_ = blRows.Close()
	summary.BlacklistedCategoriesCount = len(blacklistedCats)

	// Build filtered opportunity query.
	limit := parseQueryInt(r, "limit", 100)
	if limit < 1 {
		limit = 1
	}
	if limit > 300 {
		limit = 300
	}
	var conds []string
	var args []any
	if st := strings.TrimSpace(r.URL.Query().Get("status")); st != "" && st != "all" {
		conds = append(conds, "o.status = ?")
		args = append(args, st)
	}
	if rk := strings.TrimSpace(r.URL.Query().Get("category_risk")); rk != "" && rk != "all" {
		conds = append(conds, "o.category_risk = ?")
		args = append(args, rk)
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit)

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT o.id, o.channel, o.supplier_id, COALESCE(s.name, ''), o.upstream_sku, o.product_id,
		       o.title, o.category_key, o.category_risk, o.cost_cny, o.suggested_price_cny,
		       o.est_net_profit_cny, o.est_margin_pct, o.refund_risk_cny, o.demand_score,
		       o.upstream_stock, o.in_stock, o.peer_count, o.peer_median_price_cny, o.peer_want_sum,
		       o.compliance_status, o.score, o.score_breakdown_json, o.status, o.reject_reason,
		       COALESCE(o.image_fail_count, 0), COALESCE(o.image_fail_reason, ''), o.image_next_retry_at,
		       o.violation_reason, o.listed_item_id, o.listed_account_id, o.listed_at,
		       (SELECT l.id FROM listings l WHERE l.product_id = o.product_id AND l.is_preset = 1 ORDER BY l.id ASC LIMIT 1) AS preset_id,
		       o.created_at, o.updated_at
		FROM opportunity_pool o
		LEFT JOIN suppliers s ON s.id = o.supplier_id
		`+where+`
		ORDER BY
			CASE o.status
				WHEN 'candidate' THEN 0
				WHEN 'probation' THEN 1
				WHEN 'listed' THEN 2
				WHEN 'rejected' THEN 3
				ELSE 4
			END ASC,
			o.score DESC,
			o.id DESC
		LIMIT ?
	`, args...)
	if err != nil {
		writeInternalError(w, r, "query opportunity_pool", err)
		return
	}
	items := []opportunityDTO{}
	for rows.Next() {
		var (
			d             opportunityDTO
			prodID        sql.NullInt64
			upStock       sql.NullInt64
			inStockInt    int
			peerMedian    sql.NullFloat64
			breakdownJSON string
			listedAccID   sql.NullInt64
			listedAt      sql.NullString
			presetID      sql.NullInt64
			imgNextRetry  sql.NullString
		)
		if scanErr := rows.Scan(
			&d.ID, &d.Channel, &d.SupplierID, &d.SupplierName, &d.UpstreamSKU, &prodID,
			&d.Title, &d.CategoryKey, &d.CategoryRisk, &d.CostCNY, &d.SuggestedPriceCNY,
			&d.EstNetProfitCNY, &d.EstMarginPct, &d.RefundRiskCNY, &d.DemandScore,
			&upStock, &inStockInt, &d.PeerCount, &peerMedian, &d.PeerWantSum,
			&d.ComplianceStatus, &d.Score, &breakdownJSON, &d.Status, &d.RejectReason,
			&d.ImageFailCount, &d.ImageFailReason, &imgNextRetry,
			&d.ViolationReason, &d.ListedItemID, &listedAccID, &listedAt, &presetID,
			&d.CreatedAt, &d.UpdatedAt,
		); scanErr != nil {
			_ = rows.Close()
			writeInternalError(w, r, "scan opportunity_pool", scanErr)
			return
		}
		if prodID.Valid && prodID.Int64 > 0 {
			v := prodID.Int64
			d.ProductID = &v
		}
		if upStock.Valid {
			v := int(upStock.Int64)
			d.UpstreamStock = &v
		}
		d.InStock = inStockInt != 0
		if peerMedian.Valid {
			v := peerMedian.Float64
			d.PeerMedianPriceCNY = &v
		}
		if listedAccID.Valid && listedAccID.Int64 > 0 {
			v := listedAccID.Int64
			d.ListedAccountID = &v
		}
		if listedAt.Valid && strings.TrimSpace(listedAt.String) != "" {
			v := listedAt.String
			d.ListedAt = &v
		}
		if presetID.Valid && presetID.Int64 > 0 {
			v := presetID.Int64
			d.PresetID = &v
		}
		if imgNextRetry.Valid && strings.TrimSpace(imgNextRetry.String) != "" {
			v := imgNextRetry.String
			d.ImageNextRetryAt = &v
		}
		if strings.TrimSpace(breakdownJSON) != "" && breakdownJSON != "{}" {
			var bd autopilot.ScoreBreakdown
			if json.Unmarshal([]byte(breakdownJSON), &bd) == nil {
				d.ScoreBreakdown = &bd
			}
		}
		d.EligibilityReason = buildEligibilityReason(d)
		items = append(items, d)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		writeInternalError(w, r, "iterate opportunity_pool", rErr)
		return
	}
	_ = rows.Close()

	summary.RemainingToday = summary.DailyCap - summary.ListedToday
	if summary.RemainingToday < 0 {
		summary.RemainingToday = 0
	}

	// Compute schedule visibility & plain-Chinese blocked reasons (Requirement 3).
	nowUTC := db.NowUTC()
	curMin := nowCST.Hour()*60 + nowCST.Minute()
	inWindow := curMin >= 8*60+30 && curMin <= 22*60+30
	todayWindowStart := time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), 8, 30, 0, 0, cstZone).UTC()
	tomorrowWindowStart := todayWindowStart.Add(24 * time.Hour)

	if summary.AutolistEnabled && summary.AutomationEnabled {
		nextScan := tomorrowWindowStart
		if nowUTC.Before(todayWindowStart) {
			nextScan = todayWindowStart
		}
		ns := db.FormatUTCTime(nextScan)
		summary.NextScanAt = &ns
	}
	if !summary.AutomationEnabled {
		summary.BlockedReasons = append(summary.BlockedReasons, "「24 小时自动发货」总开关已关闭")
	}
	if !summary.AutolistEnabled {
		summary.BlockedReasons = append(summary.BlockedReasons, "自动扩品开关已关闭")
	}
	if summary.PausedReason != "" {
		summary.BlockedReasons = append(summary.BlockedReasons, "上次因风控暂停："+summary.PausedReason)
	}
	if !inWindow {
		summary.BlockedReasons = append(summary.BlockedReasons, "当前不在 08:30–22:30 上架时段")
	}
	if summary.RemainingToday == 0 {
		summary.BlockedReasons = append(summary.BlockedReasons, "今日上架额度已用完")
	}
	if summary.OnlineCount >= summary.OnlineCap {
		summary.BlockedReasons = append(summary.BlockedReasons, "在售商品数量已达上限")
	}
	if summary.CandidateCount == 0 {
		summary.BlockedReasons = append(summary.BlockedReasons, "暂无符合条件的候选商品")
	}
	earliestPub := nowUTC
	if !inWindow {
		if nowUTC.Before(todayWindowStart) {
			earliestPub = todayWindowStart
		} else {
			earliestPub = tomorrowWindowStart
		}
	}
	if summary.RemainingToday == 0 && earliestPub.Before(tomorrowWindowStart) {
		earliestPub = tomorrowWindowStart
	}
	// Check account cooldown timestamp from autolist_next_at_<accID> (read first enabled account cleanly).
	var firstAccID int64
	if err := s.Store.Reader().QueryRowContext(ctx, `
		SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != '' ORDER BY id ASC LIMIT 1
	`).Scan(&firstAccID); err == nil && firstAccID > 0 {
		if rawNext, found, _ := s.Store.GetSetting(ctx, "autolist_next_at_"+strconvItoa(firstAccID), ""); found && strings.TrimSpace(rawNext) != "" {
			if nextAt, pErr := db.ParseUTCTime(rawNext); pErr == nil && nextAt.After(nowUTC) {
				summary.BlockedReasons = append(summary.BlockedReasons, "账号发品间隔冷却中（至少间隔 1 小时）")
				if nextAt.After(earliestPub) {
					earliestPub = nextAt
				}
			}
		}
	}
	if summary.AutolistEnabled && summary.AutomationEnabled && summary.OnlineCount < summary.OnlineCap {
		ep := db.FormatUTCTime(earliestPub)
		summary.NextPublishEarliestAt = &ep
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":                  items,
		"summary":                summary,
		"blacklisted_categories": blacklistedCats,
	})
}

func strconvItoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

func (s *Server) handleAutopilotScan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	report, err := autopilot.DiscoverOpportunities(ctx, s.Store, autopilot.DiscoveryOptions{
		SupplierOpts: s.SupplierOpts,
		RiskGuard:    s.RiskGuard,
		NotifySvc:    s.NotifySvc,
		AIConfig:     xianyu.LoadAICSConfig(ctx, s.Store, s.fallbackAIConfig()).ToAIConfig(),
		StaticRoot:   s.Cfg.DataDir,
	})
	if err != nil {
		writeInternalError(w, r, "autopilot opportunity scan", err)
		return
	}
	s.EmitEvent("autopilot.updated", map[string]any{
		"scanned":         report.Scanned,
		"candidates":      report.Candidates,
		"rejected":        report.Rejected,
		"blacklisted":     report.Blacklisted,
		"promoted":        report.Promoted,
		"rules_created":   report.RulesCreated,
		"presets_created": report.PresetsCreated,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"scanned":         report.Scanned,
		"candidates":      report.Candidates,
		"rejected":        report.Rejected,
		"blacklisted":     report.Blacklisted,
		"promoted":        report.Promoted,
		"rules_created":   report.RulesCreated,
		"presets_created": report.PresetsCreated,
		"warnings":        report.Warnings,
		"duration_ms":     report.DurationMS,
	})
}

func buildEligibilityReason(d opportunityDTO) string {
	switch d.Status {
	case autopilot.StatusListed:
		if d.ListedItemID != "" {
			return fmt.Sprintf("已上架闲鱼链接 %s", d.ListedItemID)
		}
		return "已上架在售"
	case autopilot.StatusProbation:
		return "高风险品类首件试水观察中，待首笔成交且无违规后放量"
	case autopilot.StatusBlacklisted:
		if strings.TrimSpace(d.RejectReason) != "" {
			return d.RejectReason
		}
		return "已被自动拉黑，不再扩品"
	case autopilot.StatusRejected:
		if strings.TrimSpace(d.RejectReason) != "" {
			return d.RejectReason
		}
		return "未满足选品硬门槛"
	default:
		if d.ImageFailCount > 0 && strings.TrimSpace(d.RejectReason) != "" {
			return d.RejectReason
		}
		if d.ScoreBreakdown != nil && d.ScoreBreakdown.RequiresProbation {
			return fmt.Sprintf("入选（净利 ¥%.2f / 毛利 %.1f%%，同行 %d 家/%d 人想要）；账号/教育/未分类品类首件先试水", d.EstNetProfitCNY, d.EstMarginPct, d.PeerCount, d.PeerWantSum)
		}
		return fmt.Sprintf("入选（净利 ¥%.2f / 毛利 %.1f%%，同行 %d 家/%d 人想要，合规通过）", d.EstNetProfitCNY, d.EstMarginPct, d.PeerCount, d.PeerWantSum)
	}
}
