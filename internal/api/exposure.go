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

type exposureSummary struct {
	TotalOnline      int     `json:"total_online"`
	TotalViews       int     `json:"total_views"`
	TotalWants       int     `json:"total_wants"`
	AvgWantRate      float64 `json:"avg_want_rate"`
	PolishedToday    int     `json:"polished_today"`
	UnpolishedOnline int     `json:"unpolished_online"`
	ZombieCount      int     `json:"zombie_count"`
	HotCount         int     `json:"hot_count"`
	LowConvCount     int     `json:"low_conv_count"`
	PolishHours      string  `json:"polish_hours"`
}

type exposureItemDTO struct {
	ItemID         string   `json:"item_id"`
	AccountID      int64    `json:"account_id"`
	Title          string   `json:"title"`
	PriceCNY       float64  `json:"price_cny"`
	ExposureCount  int      `json:"exposure_count"`
	ViewCount      int      `json:"view_count"`
	WantCount      int      `json:"want_count"`
	WantRate       float64  `json:"want_rate"`
	DaysOnline     int      `json:"days_online"`
	PolishedAt     *string  `json:"polished_at"`
	CanPolishNow   bool     `json:"can_polish_now"`
	Diagnosis      string   `json:"diagnosis"`
	Suggestion     string   `json:"suggestion"`
	OOSProtected   bool     `json:"oos_protected"`
	PreOOSPriceCNY *float64 `json:"pre_oos_price_cny"`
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
	case "hot":
		return 0
	case "low_conversion":
		return 1
	case "zombie":
		return 2
	default:
		return 3
	}
}

func (s *Server) handleExposureInsights(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = db.EnsurePhase2Migrations(ctx, s.Store.DB)
	polishHours := "9,13,20"
	if raw, found, _ := s.Store.GetSetting(ctx, "polish_hours", ""); found && strings.TrimSpace(raw) != "" {
		polishHours = strings.TrimSpace(raw)
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT item_id, account_id, title, price_cny, COALESCE(exposure_count, 0), view_count, want_count, polished_at, created_at,
		       COALESCE(oos_protected, 0), pre_oos_price_cny
		FROM platform_items
		WHERE LOWER(status) = 'online'
		ORDER BY id DESC
	`)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	defer rows.Close()

	nowUTC := db.NowUTC()
	todayCST := nowUTC.In(cstZone).Format("2006-01-02")

	items := []exposureItemDTO{}
	summary := exposureSummary{
		PolishHours: polishHours,
	}

	for rows.Next() {
		var (
			itemID          string
			accountID       int64
			title           string
			priceCNY        float64
			exposureCount   int
			viewCount       int
			wantCount       int
			polishedAt      sql.NullString
			createdAt       sql.NullString
			oosProtectedInt int
			preOOSPrice     sql.NullFloat64
		)
		if scanErr := rows.Scan(&itemID, &accountID, &title, &priceCNY, &exposureCount, &viewCount, &wantCount, &polishedAt, &createdAt, &oosProtectedInt, &preOOSPrice); scanErr != nil {
			continue
		}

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

		diag, sugg := diagnoseExposureItem(viewCount, wantCount, daysOnline, wantRate, canPolishNow)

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
			ItemID:         itemID,
			AccountID:      accountID,
			Title:          title,
			PriceCNY:       priceCNY,
			ExposureCount:  exposureCount,
			ViewCount:      viewCount,
			WantCount:      wantCount,
			WantRate:       wantRate,
			DaysOnline:     daysOnline,
			PolishedAt:     polishedPtr,
			CanPolishNow:   canPolishNow,
			Diagnosis:      diag,
			Suggestion:     sugg,
			OOSProtected:   oosProtectedInt != 0,
			PreOOSPriceCNY: preOOSPtr,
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

	writeJSON(w, http.StatusOK, map[string]any{
		"summary":   summary,
		"items":     items,
		"playbooks": defaultExposurePlaybooks,
	})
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
