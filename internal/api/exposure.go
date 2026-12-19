package api

import (
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

var cstZone = time.FixedZone("CST", 8*3600)

type hourlyHeatBucket struct {
	Hour     int `json:"hour"`
	Consults int `json:"consults"`
	Orders   int `json:"orders"`
}

type exposureSummary struct {
	TotalOnline       int     `json:"total_online"`
	TotalViews        int     `json:"total_views"`
	TotalWants        int     `json:"total_wants"`
	AvgWantRate       float64 `json:"avg_want_rate"`
	PolishedToday     int     `json:"polished_today"`
	UnpolishedOnline  int     `json:"unpolished_online"`
	ZombieCount       int     `json:"zombie_count"`
	HotCount          int     `json:"hot_count"`
	LowConvCount      int     `json:"low_conv_count"`
	ExposureDropCount int     `json:"exposure_drop_count"`
	PolishHours       string  `json:"polish_hours"`
	PolishDailyCap    int     `json:"polish_daily_cap"`
	PolishRiskPaused  bool    `json:"polish_risk_paused"`
	PolishRiskReason  string  `json:"polish_risk_reason,omitempty"`
}

type exposureItemDTO struct {
	ItemID             string   `json:"item_id"`
	AccountID          int64    `json:"account_id"`
	Title              string   `json:"title"`
	PriceCNY           float64  `json:"price_cny"`
	ExposureCount      int      `json:"exposure_count"`
	ViewCount          int      `json:"view_count"`
	WantCount          int      `json:"want_count"`
	DeltaExposureToday int      `json:"delta_exposure_today"`
	DeltaViewToday     int      `json:"delta_view_today"`
	ConsultCount7d     int      `json:"consult_count_7d"`
	OrderCount7d       int      `json:"order_count_7d"`
	RefundCount7d      int      `json:"refund_count_7d"`
	ExposureDrop       bool     `json:"exposure_drop"`
	ExposureDropPct    float64  `json:"exposure_drop_pct"`
	WantRate           float64  `json:"want_rate"`
	DaysOnline         int      `json:"days_online"`
	PolishedAt         *string  `json:"polished_at"`
	LastCoreEditAt     *string  `json:"last_core_edit_at"`
	CooldownDaysLeft   int      `json:"cooldown_days_left"`
	CanPolishNow       bool     `json:"can_polish_now"`
	Diagnosis          string   `json:"diagnosis"`
	Suggestion         string   `json:"suggestion"`
	OOSProtected       bool     `json:"oos_protected"`
	PreOOSPriceCNY     *float64 `json:"pre_oos_price_cny"`
}

type exposurePlaybook struct {
	Title  string `json:"title"`
	Tip    string `json:"tip"`
	Impact string `json:"impact"`
}

var defaultExposurePlaybooks = []exposurePlaybook{
	{
		Title:  "黄金时段错峰擦亮",
		Tip:    "闲鱼每日每个商品仅限擦亮1次，建议开启 09:00 / 13:00 / 20:00 三档高峰错峰自动擦亮，配合20小时冷却间隔，最大化早中晚通勤及睡前推荐流量。",
		Impact: "高曝光",
	},
	{
		Title:  "前12字SEO热词布局",
		Tip:    "搜索权重高度集中在标题前12个字，把「核心品类 + 规格 + 场景词」（如“自动秒发/独享/现货”）放最前面，避免无意义符号与重复堆砌。",
		Impact: "搜索排名",
	},
	{
		Title:  "5秒极速首响标",
		Tip:    "保持 IM 长连接在线并开启 AI 智能客服与关键词首响，买家咨询后5秒内回复可显著提升店铺活跃度与「极速回复」标签权重。",
		Impact: "转化提升",
	},
	{
		Title:  "秒级发货权重加成",
		Tip:    "开启卡密/货源自动发货并保持库存充足，付款后秒级交付与确认发货能大幅拉升履约分，持续获得系统推荐池加权。",
		Impact: "复购与权重",
	},
	{
		Title:  "无货保权重改价不下架",
		Tip:    "临时缺货时优先调高价格或减少库存而不是直接下架/删除，保留历史想要数与链接权重，补货后改回原价即可迅速恢复自然流量。",
		Impact: "保权重",
	},
}

func diagnoseExposureItem(viewCount, wantCount, daysOnline int, wantRate float64, canPolishNow bool) (string, string) {
	switch {
	case wantRate >= 5.0 && wantCount >= 3:
		return "hot", "爆款潜质！保持黄金时段擦亮与5秒极速首响，缺货时改高价保权重勿直接下架。"
	case viewCount >= 50 && wantRate < 1.0:
		return "low_conversion", "有浏览缺转化：建议更换高对比度首图、核对同行定价，并在前12字突出自动秒发与售后保障。"
	case daysOnline >= 5 && viewCount < 10:
		return "zombie", "低曝光滞销：建议重构标题前12字SEO热词并擦亮观察，连续无起色可优化素材后重新发布。"
	default:
		if canPolishNow {
			return "healthy", "流量健康且已满足擦亮冷却，建议立即擦亮获取新一轮推荐曝光。"
		}
		return "healthy", "曝光与转化状态健康，继续保持黄金时段定时擦亮与稳定自动发货。"
	}
}

func diagnosisRank(d string) int {
	switch d {
	case "exposure_drop":
		return 0
	case "hot":
		return 1
	case "low_conversion":
		return 2
	case "zombie":
		return 3
	default:
		return 4
	}
}

func (s *Server) handleExposureInsights(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = db.EnsurePhase2Migrations(ctx, s.Store.DB)
	_ = db.EnsureAutopilotMigrations(ctx, s.Store.DB)
	accIDPtr := parseQueryInt64Ptr(r, "account_id")
	cooldownDays := s.coreEditCooldownDays(ctx)

	polishHours := "9,13,20"
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_hours", ""); found && strings.TrimSpace(raw) != "" {
		polishHours = strings.TrimSpace(raw)
	}
	polishDailyCap := 20
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_daily_cap", ""); found {
		var parsed int
		if _, err := fmt.Sscanf(strings.TrimSpace(raw), "%d", &parsed); err == nil && parsed >= 1 && parsed <= 100 {
			polishDailyCap = parsed
		}
	}

	nowUTC := db.NowUTC()
	todayCST := nowUTC.In(cstZone).Format("2006-01-02")
	cutoff7d := db.FormatUTCTime(nowUTC.Add(-7 * 24 * time.Hour))
	cutoff30d := db.FormatUTCTime(nowUTC.Add(-30 * 24 * time.Hour))

	conds := []string{"LOWER(status) = 'online'"}
	args := []any{}
	var accFilterID int64
	if accIDPtr != nil && *accIDPtr > 0 {
		accFilterID = *accIDPtr
		conds = append(conds, "account_id = ?")
		args = append(args, accFilterID)
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT item_id, account_id, title, price_cny, COALESCE(exposure_count, 0), view_count, want_count,
		       polished_at, last_core_edit_at, created_at, COALESCE(oos_protected, 0), pre_oos_price_cny
		FROM platform_items
		WHERE `+strings.Join(conds, " AND ")+`
		ORDER BY id DESC
	`, args...)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	type rawItemRow struct {
		itemID          string
		accountID       int64
		title           string
		priceCNY        float64
		exposureCount   int
		viewCount       int
		wantCount       int
		polishedAt      sql.NullString
		lastCoreEdit    sql.NullString
		createdAt       sql.NullString
		oosProtectedInt int
		preOOSPrice     sql.NullFloat64
	}
	var rawItems []rawItemRow
	for rows.Next() {
		var ri rawItemRow
		if scanErr := rows.Scan(&ri.itemID, &ri.accountID, &ri.title, &ri.priceCNY, &ri.exposureCount, &ri.viewCount, &ri.wantCount, &ri.polishedAt, &ri.lastCoreEdit, &ri.createdAt, &ri.oosProtectedInt, &ri.preOOSPrice); scanErr != nil {
			continue
		}
		rawItems = append(rawItems, ri)
	}
	_ = rows.Close()

	// Pre-aggregate today's daily deltas, exposure drop alerts, 7d consults, and 7d orders/refunds.
	type deltaRec struct {
		expo int
		view int
	}
	todayDeltas := map[string]deltaRec{}
	if dRows, dErr := s.Store.Reader().QueryContext(ctx, `
		SELECT account_id, item_id, delta_exposure, delta_view
		FROM item_daily_metrics
		WHERE metric_date = ?
	`, todayCST); dErr == nil {
		for dRows.Next() {
			var aid int64
			var iid string
			var de, dv int
			if dRows.Scan(&aid, &iid, &de, &dv) == nil {
				todayDeltas[fmt.Sprintf("%d:%s", aid, iid)] = deltaRec{expo: de, view: dv}
			}
		}
		_ = dRows.Close()
	}

	dropMap := map[string]xianyu.ExposureDropAlert{}
	for _, da := range xianyu.DetectExposureDrops(ctx, s.Store, accFilterID, todayCST) {
		dropMap[fmt.Sprintf("%d:%s", da.AccountID, da.ItemID)] = da
	}

	consult7dMap := map[string]int{}
	if cRows, cErr := s.Store.Reader().QueryContext(ctx, `
		SELECT account_id, item_id, COUNT(DISTINCT COALESCE(NULLIF(buyer_id, ''), conversation_id))
		FROM chat_conversations
		WHERE TRIM(COALESCE(item_id, '')) != ''
		  AND COALESCE(last_message_at, created_at) >= ?
		GROUP BY account_id, item_id
	`, cutoff7d); cErr == nil {
		for cRows.Next() {
			var aid int64
			var iid string
			var cnt int
			if cRows.Scan(&aid, &iid, &cnt) == nil {
				consult7dMap[fmt.Sprintf("%d:%s", aid, iid)] = cnt
			}
		}
		_ = cRows.Close()
	}

	type orderStat struct {
		orders  int
		refunds int
	}
	order7dMap := map[string]orderStat{}
	if oRows, oErr := s.Store.Reader().QueryContext(ctx, `
		SELECT account_id, item_id,
		       COUNT(*),
		       SUM(CASE WHEN LOWER(status) IN ('refunding', 'refunded', '退款中', '已退款') THEN 1 ELSE 0 END)
		FROM orders
		WHERE TRIM(COALESCE(item_id, '')) != ''
		  AND is_history = 0
		  AND LOWER(COALESCE(status, '')) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
		  AND COALESCE(paid_at, order_created_at, created_at) >= ?
		GROUP BY account_id, item_id
	`, cutoff7d); oErr == nil {
		for oRows.Next() {
			var aid int64
			var iid string
			var oc, rc int
			if oRows.Scan(&aid, &iid, &oc, &rc) == nil {
				order7dMap[fmt.Sprintf("%d:%s", aid, iid)] = orderStat{orders: oc, refunds: rc}
			}
		}
		_ = oRows.Close()
	}

	items := []exposureItemDTO{}
	summary := exposureSummary{
		PolishHours:    polishHours,
		PolishDailyCap: polishDailyCap,
	}

	// Check whether auto-polish is currently risk-paused for the filtered account (or any enabled account).
	checkRiskPause := func(aid int64) (bool, string) {
		raw, found, _ := s.Store.GetSetting(ctx, fmt.Sprintf("polish_risk_paused_until_%d", aid), "")
		if !found || strings.TrimSpace(raw) == "" {
			return false, ""
		}
		until, pErr := db.ParseUTCTime(raw)
		if pErr != nil || !until.After(nowUTC) {
			return false, ""
		}
		reason, _, _ := s.Store.GetSetting(ctx, fmt.Sprintf("polish_risk_reason_%d", aid), "")
		return true, strings.TrimSpace(reason)
	}
	if accFilterID > 0 {
		summary.PolishRiskPaused, summary.PolishRiskReason = checkRiskPause(accFilterID)
	} else if aRows, aErr := s.Store.Reader().QueryContext(ctx, `SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel'`); aErr == nil {
		var enabledAccIDs []int64
		for aRows.Next() {
			var aid int64
			if aRows.Scan(&aid) == nil {
				enabledAccIDs = append(enabledAccIDs, aid)
			}
		}
		_ = aRows.Close()
		for _, aid := range enabledAccIDs {
			if paused, reason := checkRiskPause(aid); paused {
				summary.PolishRiskPaused = true
				summary.PolishRiskReason = reason
				break
			}
		}
	}

	for _, ri := range rawItems {
		itemID := ri.itemID
		accountID := ri.accountID
		title := ri.title
		priceCNY := ri.priceCNY
		exposureCount := ri.exposureCount
		viewCount := ri.viewCount
		wantCount := ri.wantCount
		polishedAt := ri.polishedAt
		lastCoreEdit := ri.lastCoreEdit
		createdAt := ri.createdAt
		oosProtectedInt := ri.oosProtectedInt
		preOOSPrice := ri.preOOSPrice

		wantRate := 0.0
		if viewCount > 0 {
			wantRate = math.Round((float64(wantCount)/float64(viewCount))*10000) / 100
		}

		daysOnline := 0
		if createdAt.Valid && strings.TrimSpace(createdAt.String) != "" {
			if ct, pErr := db.ParseUTCTime(createdAt.String); pErr == nil {
				d := int(nowUTC.Sub(ct).Hours() / 24)
				if d > 0 {
					daysOnline = d
				}
			}
		}

		canPolishNow := true
		polishedToday := false
		var polishedPtr *string
		if polishedAt.Valid && strings.TrimSpace(polishedAt.String) != "" {
			v := strings.TrimSpace(polishedAt.String)
			polishedPtr = &v
			if pt, pErr := db.ParseUTCTime(v); pErr == nil {
				if nowUTC.Sub(pt) < 20*time.Hour {
					canPolishNow = false
				}
				if pt.In(cstZone).Format("2006-01-02") == todayCST {
					polishedToday = true
				}
			}
		}

		lastEditPtr, cdDaysLeft := computeCooldownDaysLeft(lastCoreEdit.String, cooldownDays)
		key := fmt.Sprintf("%d:%s", accountID, itemID)
		dr := todayDeltas[key]
		os := order7dMap[key]
		da, hasDrop := dropMap[key]

		diag, sugg := diagnoseExposureItem(viewCount, wantCount, daysOnline, wantRate, canPolishNow)
		if hasDrop {
			diag = "exposure_drop"
			metricName := "曝光"
			if da.Degraded {
				metricName = "浏览"
			}
			sugg = fmt.Sprintf("%s环比腰斩 %.1f%%（今日 %d vs 前3日均 %.1f），请先排查是否命中屏蔽词或近期频繁改价。", metricName, da.DropPct, da.TodayVal, da.Prev3dAvg)
		}

		summary.TotalOnline++
		summary.TotalViews += viewCount
		summary.TotalWants += wantCount
		if polishedToday {
			summary.PolishedToday++
		}
		if canPolishNow {
			summary.UnpolishedOnline++
		}
		switch diag {
		case "exposure_drop":
			summary.ExposureDropCount++
		case "hot":
			summary.HotCount++
		case "low_conversion":
			summary.LowConvCount++
		case "zombie":
			summary.ZombieCount++
		}

		var preOOSPtr *float64
		if preOOSPrice.Valid {
			v := preOOSPrice.Float64
			preOOSPtr = &v
		}

		items = append(items, exposureItemDTO{
			ItemID:             itemID,
			AccountID:          accountID,
			Title:              title,
			PriceCNY:           priceCNY,
			ExposureCount:      exposureCount,
			ViewCount:          viewCount,
			WantCount:          wantCount,
			DeltaExposureToday: dr.expo,
			DeltaViewToday:     dr.view,
			ConsultCount7d:     consult7dMap[key],
			OrderCount7d:       os.orders,
			RefundCount7d:      os.refunds,
			ExposureDrop:       hasDrop,
			ExposureDropPct:    da.DropPct,
			WantRate:           wantRate,
			DaysOnline:         daysOnline,
			PolishedAt:         polishedPtr,
			LastCoreEditAt:     lastEditPtr,
			CooldownDaysLeft:   cdDaysLeft,
			CanPolishNow:       canPolishNow,
			Diagnosis:          diag,
			Suggestion:         sugg,
			OOSProtected:       oosProtectedInt != 0,
			PreOOSPriceCNY:     preOOSPtr,
		})
	}

	if summary.TotalViews > 0 {
		summary.AvgWantRate = math.Round((float64(summary.TotalWants)/float64(summary.TotalViews))*10000) / 100
	}

	sort.Slice(items, func(i, j int) bool {
		ri, rj := diagnosisRank(items[i].Diagnosis), diagnosisRank(items[j].Diagnosis)
		if ri != rj {
			return ri < rj
		}
		if items[i].CanPolishNow != items[j].CanPolishNow {
			return items[i].CanPolishNow
		}
		if items[i].ViewCount != items[j].ViewCount {
			return items[i].ViewCount > items[j].ViewCount
		}
		return items[i].ItemID < items[j].ItemID
	})

	heatmap := make([]hourlyHeatBucket, 24)
	for h := 0; h < 24; h++ {
		heatmap[h].Hour = h
	}
	if hcRows, hcErr := s.Store.Reader().QueryContext(ctx, `
		SELECT COALESCE(last_message_at, created_at) FROM chat_conversations
		WHERE COALESCE(last_message_at, created_at) >= ?
	`, cutoff30d); hcErr == nil {
		for hcRows.Next() {
			var raw string
			if hcRows.Scan(&raw) == nil {
				if t, pErr := db.ParseUTCTime(raw); pErr == nil {
					heatmap[t.In(cstZone).Hour()].Consults++
				}
			}
		}
		_ = hcRows.Close()
	}
	if hoRows, hoErr := s.Store.Reader().QueryContext(ctx, `
		SELECT COALESCE(paid_at, order_created_at, created_at) FROM orders
		WHERE is_history = 0
		  AND LOWER(COALESCE(status, '')) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
		  AND COALESCE(paid_at, order_created_at, created_at) >= ?
	`, cutoff30d); hoErr == nil {
		for hoRows.Next() {
			var raw string
			if hoRows.Scan(&raw) == nil {
				if t, pErr := db.ParseUTCTime(raw); pErr == nil {
					heatmap[t.In(cstZone).Hour()].Orders++
				}
			}
		}
		_ = hoRows.Close()
	}

	recommendedHours := computeRecommendedPolishHours(heatmap)

	writeJSON(w, http.StatusOK, map[string]any{
		"summary":                  summary,
		"items":                    items,
		"playbooks":                defaultExposurePlaybooks,
		"hourly_heatmap":           heatmap,
		"recommended_polish_hours": recommendedHours,
	})
}

func computeRecommendedPolishHours(heatmap []hourlyHeatBucket) []int {
	type scored struct {
		hour  int
		score int
	}
	totalActivity := 0
	var list []scored
	for _, b := range heatmap {
		sc := b.Orders*3 + b.Consults
		totalActivity += sc
		if b.Hour >= 8 && b.Hour <= 22 && sc > 0 {
			list = append(list, scored{hour: b.Hour, score: sc})
		}
	}
	if totalActivity == 0 || len(list) == 0 {
		return []int{9, 13, 20}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].hour < list[j].hour
	})
	seen := map[int]bool{}
	var out []int
	for _, s := range list {
		recH := s.hour - 1
		if recH < 8 {
			recH = 8
		}
		if !seen[recH] {
			seen[recH] = true
			out = append(out, recH)
		}
		if len(out) >= 3 {
			break
		}
	}
	sort.Ints(out)
	return out
}

func shouldSkipRecentlyPolished(polishedAt string, nowUTC time.Time, force bool, hasExplicitItems bool) bool {
	if force && hasExplicitItems {
		return false
	}
	trimmed := strings.TrimSpace(polishedAt)
	if trimmed == "" {
		return false
	}
	pt, err := db.ParseUTCTime(trimmed)
	return err == nil && nowUTC.Sub(pt) < 20*time.Hour
}

func (s *Server) handleExposurePolishBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ItemIDs []string `json:"item_ids"`
		Limit   int      `json:"limit"`
		Force   bool     `json:"force"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	limit := body.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}

	ctx := r.Context()
	nowUTC := db.NowUTC()

	wantedSet := make(map[string]struct{}, len(body.ItemIDs))
	for _, raw := range body.ItemIDs {
		if id := strings.TrimSpace(raw); id != "" {
			wantedSet[id] = struct{}{}
		}
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT pi.item_id, pi.account_id, pi.polished_at, a.cookie
		FROM platform_items pi
		JOIN accounts a ON a.id = pi.account_id
		WHERE LOWER(pi.status) = 'online'
		  AND a.enabled = 1
		  AND TRIM(a.cookie) != ''
		ORDER BY pi.polished_at IS NOT NULL ASC, pi.polished_at ASC, pi.view_count DESC
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	type candidate struct {
		ItemID    string
		AccountID int64
		Cookie    string
	}
	var candidates []candidate
	for rows.Next() {
		var (
			itemID     string
			accID      int64
			polishedAt sql.NullString
			cookie     string
		)
		if rows.Scan(&itemID, &accID, &polishedAt, &cookie) != nil {
			continue
		}
		if opened, decErr := s.Store.OpenCookie(cookie); decErr == nil {
			cookie = opened
		} else {
			continue
		}
		if len(wantedSet) > 0 {
			if _, ok := wantedSet[itemID]; !ok {
				continue
			}
		}
		if polishedAt.Valid && shouldSkipRecentlyPolished(polishedAt.String, nowUTC, body.Force, len(wantedSet) > 0) {
			continue
		}
		candidates = append(candidates, candidate{
			ItemID:    itemID,
			AccountID: accID,
			Cookie:    cookie,
		})
		if len(candidates) >= limit {
			break
		}
	}
	_ = rows.Close()

	type polishResult struct {
		ItemID  string         `json:"item_id"`
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Ret     []string       `json:"ret,omitempty"`
		Data    map[string]any `json:"data,omitempty"`
	}

	results := make([]polishResult, 0, len(candidates))
	polished := 0
	failed := 0

	for _, c := range candidates {
		if s.RiskGuard != nil {
			if rErr := s.RiskGuard.EnforceAccountRateLimit(ctx, c.AccountID, 0); rErr != nil {
				failed++
				results = append(results, polishResult{
					ItemID:  c.ItemID,
					Success: false,
					Message: rErr.Error(),
				})
				continue
			}
		}

		res := xianyu.PolishItem(ctx, c.Cookie, c.ItemID, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, c.AccountID),
		})
		if s.RiskGuard != nil {
			s.RiskGuard.InspectPlatformResultForRisk(ctx, s.Store, c.AccountID, map[string]any{
				"success": res.Success,
				"message": res.Message,
				"raw":     res.Raw,
			})
		}
		var rawRet []string
		var rawData map[string]any
		if res.Raw != nil {
			rawRet = res.Raw.Ret
			rawData = res.Raw.Data
		}
		if res.Success || res.AlreadyPolished {
			polished++
			nowStr := db.FormatUTCTime(db.NowUTC())
			_, _ = s.Store.DB.ExecContext(ctx, `
				UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?
			`, nowStr, nowStr, c.ItemID, c.AccountID)
			msg := res.Message
			if res.AlreadyPolished {
				msg = "今日已擦亮"
			} else if msg == "" {
				msg = "擦亮成功"
			}
			results = append(results, polishResult{
				ItemID:  c.ItemID,
				Success: true,
				Message: msg,
				Ret:     rawRet,
				Data:    rawData,
			})
		} else {
			failed++
			msg := res.Message
			if msg == "" {
				msg = "擦亮失败"
			}
			results = append(results, polishResult{
				ItemID:  c.ItemID,
				Success: false,
				Message: msg,
				Ret:     rawRet,
				Data:    rawData,
			})
		}
	}

	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "exposure.polish_batch", fmt.Sprintf("批量擦亮完成：成功 %d，失败 %d", polished, failed))
	s.EmitEvent("exposure.polished", map[string]any{
		"polished": polished,
		"failed":   failed,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"polished": polished,
		"failed":   failed,
		"results":  results,
	})
}
