package xianyu

import (
	"context"
	"database/sql"
	"log/slog"
	"sort"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

var heatmapCSTZone = time.FixedZone("CST", 8*3600)

// HourlyHeatBucket aggregates buyer consultations and paid orders for one CST hour [0, 23].
type HourlyHeatBucket struct {
	Hour     int `json:"hour"`
	Consults int `json:"consults"`
	Orders   int `json:"orders"`
}

// ComputeHourlyHeatmap aggregates the last 30 days of consultations and non-history paid orders
// into 24 CST hourly buckets and returns both the heatmap and recommended polish hours.
func ComputeHourlyHeatmap(ctx context.Context, rdb *sql.DB, nowUTC time.Time) ([]HourlyHeatBucket, []int) {
	heatmap := make([]HourlyHeatBucket, 24)
	for h := 0; h < 24; h++ {
		heatmap[h].Hour = h
	}
	if rdb == nil {
		return heatmap, ComputeRecommendedPolishHours(heatmap)
	}

	cutoff30d := db.FormatUTCTime(nowUTC.UTC().Add(-30 * 24 * time.Hour))

	if hcRows, hcErr := rdb.QueryContext(ctx, `
		SELECT COALESCE(last_message_at, created_at) FROM chat_conversations
		WHERE COALESCE(last_message_at, created_at) >= ?
	`, cutoff30d); hcErr != nil {
		slog.Warn("heatmap query chat_conversations failed", "error", hcErr)
	} else {
		defer hcRows.Close()
		for hcRows.Next() {
			var raw string
			if hcRows.Scan(&raw) == nil {
				if t, pErr := db.ParseUTCTime(raw); pErr == nil {
					heatmap[t.In(heatmapCSTZone).Hour()].Consults++
				}
			}
		}
		if rErr := hcRows.Err(); rErr != nil {
			slog.Warn("heatmap iterate chat_conversations failed", "error", rErr)
		}
	}

	if hoRows, hoErr := rdb.QueryContext(ctx, `
		SELECT COALESCE(paid_at, order_created_at, created_at) FROM orders
		WHERE is_history = 0
		  AND LOWER(COALESCE(status, '')) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
		  AND COALESCE(paid_at, order_created_at, created_at) >= ?
	`, cutoff30d); hoErr != nil {
		slog.Warn("heatmap query orders failed", "error", hoErr)
	} else {
		defer hoRows.Close()
		for hoRows.Next() {
			var raw string
			if hoRows.Scan(&raw) == nil {
				if t, pErr := db.ParseUTCTime(raw); pErr == nil {
					heatmap[t.In(heatmapCSTZone).Hour()].Orders++
				}
			}
		}
		if rErr := hoRows.Err(); rErr != nil {
			slog.Warn("heatmap iterate orders failed", "error", rErr)
		}
	}

	return heatmap, ComputeRecommendedPolishHours(heatmap)
}

// ComputeRecommendedPolishHours picks up to 3 daytime CST hours (one hour before top peak activity
// hours in [08, 22], clamped to >= 8), defaulting to [9, 13, 20] when no activity exists.
func ComputeRecommendedPolishHours(heatmap []HourlyHeatBucket) []int {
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
	seen := make(map[int]bool, 3)
	out := make([]int, 0, 3)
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
