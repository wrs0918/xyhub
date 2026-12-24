package xianyu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

var syncCSTZone = time.FixedZone("CST", 8*3600)

// ExposureDropAlert describes an item whose daily exposure/view delta dropped >=50% vs prior 3-day average.
type ExposureDropAlert struct {
	AccountID  int64   `json:"account_id"`
	ItemID     string  `json:"item_id"`
	Title      string  `json:"title"`
	MetricDate string  `json:"metric_date"`
	TodayVal   int     `json:"today_val"`
	Prev3dAvg  float64 `json:"prev_3d_avg"`
	DropPct    float64 `json:"drop_pct"`
	Degraded   bool    `json:"degraded"`
}

func upsertItemDailyMetric(
	ctx context.Context,
	execDB *sql.DB,
	accountID int64,
	itemID, metricDate string,
	expoC, viewC, wantC int,
	priceCNY float64,
	status, nowStr string,
) {
	if execDB == nil || accountID <= 0 || strings.TrimSpace(itemID) == "" {
		return
	}
	var prevExpo, prevView, prevWant int
	hasPrev := execDB.QueryRowContext(ctx, `
		SELECT exposure_count, view_count, want_count
		FROM item_daily_metrics
		WHERE account_id = ? AND item_id = ? AND metric_date < ?
		ORDER BY metric_date DESC
		LIMIT 1
	`, accountID, itemID, metricDate).Scan(&prevExpo, &prevView, &prevWant) == nil

	deltaExpo, deltaView, deltaWant := 0, 0, 0
	if hasPrev {
		if expoC > prevExpo {
			deltaExpo = expoC - prevExpo
		}
		if viewC > prevView {
			deltaView = viewC - prevView
		}
		if wantC > prevWant {
			deltaWant = wantC - prevWant
		}
	}
	degraded := 0
	if expoC == 0 && viewC > 0 {
		degraded = 1
	}

	_, err := execDB.ExecContext(ctx, `
		INSERT INTO item_daily_metrics (
			account_id, item_id, metric_date,
			exposure_count, view_count, want_count,
			delta_exposure, delta_view, delta_want,
			exposure_degraded, price_cny, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, item_id, metric_date) DO UPDATE SET
			exposure_count = MAX(item_daily_metrics.exposure_count, excluded.exposure_count),
			view_count = MAX(item_daily_metrics.view_count, excluded.view_count),
			want_count = MAX(item_daily_metrics.want_count, excluded.want_count),
			delta_exposure = CASE WHEN excluded.delta_exposure > item_daily_metrics.delta_exposure THEN excluded.delta_exposure ELSE item_daily_metrics.delta_exposure END,
			delta_view = CASE WHEN excluded.delta_view > item_daily_metrics.delta_view THEN excluded.delta_view ELSE item_daily_metrics.delta_view END,
			delta_want = CASE WHEN excluded.delta_want > item_daily_metrics.delta_want THEN excluded.delta_want ELSE item_daily_metrics.delta_want END,
			exposure_degraded = excluded.exposure_degraded,
			price_cny = excluded.price_cny,
			status = excluded.status,
			updated_at = excluded.updated_at
	`, accountID, itemID, metricDate, expoC, viewC, wantC, deltaExpo, deltaView, deltaWant, degraded, priceCNY, status, nowStr, nowStr)
	if err != nil {
		slog.Warn("upsert item_daily_metrics failed", "account_id", accountID, "item_id", itemID, "date", metricDate, "err", err)
	}
}

// DetectExposureDrops compares the given CST date's daily delta (falling back to delta_view when exposure is degraded)
// against the prior 3-day average delta. Requires prior 3-day average >= 20 to avoid small-sample noise.
func DetectExposureDrops(ctx context.Context, store *db.Store, accountDBID int64, metricDate string) []ExposureDropAlert {
	if store == nil || store.DB == nil {
		return nil
	}
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)
	conds := []string{"LOWER(pi.status) = 'online'"}
	args := []any{}
	if accountDBID > 0 {
		conds = append(conds, "pi.account_id = ?")
		args = append(args, accountDBID)
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT pi.account_id, pi.item_id, COALESCE(pi.title, '')
		FROM platform_items pi
		WHERE `+strings.Join(conds, " AND "), args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	type itemKey struct {
		accID  int64
		itemID string
		title  string
	}
	var items []itemKey
	for rows.Next() {
		var k itemKey
		if rows.Scan(&k.accID, &k.itemID, &k.title) == nil {
			items = append(items, k)
		}
	}
	_ = rows.Close()

	var alerts []ExposureDropAlert
	for _, it := range items {
		var todayDE, todayDV, todayDeg int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT delta_exposure, delta_view, exposure_degraded
			FROM item_daily_metrics
			WHERE account_id = ? AND item_id = ? AND metric_date = ?
		`, it.accID, it.itemID, metricDate).Scan(&todayDE, &todayDV, &todayDeg); err != nil {
			continue
		}

		// Exclude the very first baseline day (which always has delta=0) when computing prior average.
		var minDate string
		_ = store.Reader().QueryRowContext(ctx, `
			SELECT MIN(metric_date) FROM item_daily_metrics WHERE account_id = ? AND item_id = ?
		`, it.accID, it.itemID).Scan(&minDate)

		pRows, pErr := store.Reader().QueryContext(ctx, `
			SELECT delta_exposure, delta_view, exposure_degraded
			FROM item_daily_metrics
			WHERE account_id = ? AND item_id = ? AND metric_date < ? AND metric_date > ?
			ORDER BY metric_date DESC
			LIMIT 3
		`, it.accID, it.itemID, metricDate, minDate)
		if pErr != nil {
			continue
		}
		var prevSum int
		var prevCount int
		useView := todayDeg == 1
		type prevRow struct {
			de, dv, deg int
		}
		var hist []prevRow
		for pRows.Next() {
			var pr prevRow
			if pRows.Scan(&pr.de, &pr.dv, &pr.deg) == nil {
				hist = append(hist, pr)
				if pr.deg == 1 {
					useView = true
				}
			}
		}
		_ = pRows.Close()
		if len(hist) < 2 {
			continue
		}
		for _, pr := range hist {
			if useView {
				prevSum += pr.dv
			} else {
				prevSum += pr.de
			}
			prevCount++
		}
		if prevCount == 0 {
			continue
		}
		avg := float64(prevSum) / float64(prevCount)
		if avg < 20.0 {
			continue
		}
		todayVal := todayDE
		if useView {
			todayVal = todayDV
		}
		dropPct := (avg - float64(todayVal)) / avg * 100.0
		if dropPct >= 50.0 {
			alerts = append(alerts, ExposureDropAlert{
				AccountID:  it.accID,
				ItemID:     it.itemID,
				Title:      it.title,
				MetricDate: metricDate,
				TodayVal:   todayVal,
				Prev3dAvg:  math.Round(avg*10) / 10,
				DropPct:    math.Round(dropPct*10) / 10,
				Degraded:   useView,
			})
		}
	}
	return alerts
}

// SyncAccountItems syncs all seller items for an account into the platform_items table.
// CRITICAL INVARIANT: Only marks missing local online/offline items as "deleted" when
// status == "all" AND FetchAllSellerItems returns Complete == true (zero errors).
func SyncAccountItems(ctx context.Context, store *db.Store, guard *RiskGuard, accountDBID int64, status string, maxPages int, opts *MTOPOptions) (*ItemSyncResult, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("database store is nil")
	}
	_ = db.EnsurePhase2Migrations(ctx, store.DB)
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)
	var acctCookie, acctID, nickname string
	err := store.Reader().QueryRowContext(ctx, `SELECT cookie, account_id, nickname FROM accounts WHERE id = ?`, accountDBID).
		Scan(&acctCookie, &acctID, &nickname)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(acctCookie) == "" {
		return nil, fmt.Errorf("闲鱼账号不存在或未配置 Cookie")
	}
	if err != nil {
		return nil, err
	}
	if acctCookie, err = store.OpenCookie(acctCookie); err != nil {
		return nil, fmt.Errorf("解密账号 Cookie 失败: %w", err)
	}

	if guard != nil {
		if err := guard.EnforceAccountReadRateLimit(ctx, accountDBID, 0); err != nil {
			return nil, err
		}
	}

	callOpts := cloneMTOPOptions(opts, MakeCookieUpdater(store, accountDBID))
	callOpts.RiskGuard = guard
	callOpts.AccountDBID = accountDBID
	callOpts.IsWrite = false
	normStatus := strings.ToLower(strings.TrimSpace(status))
	if normStatus == "" {
		normStatus = "all"
	}

	res := FetchAllSellerItems(ctx, acctCookie, normStatus, maxPages, callOpts)
	if guard != nil {
		guard.InspectPlatformResultForRisk(ctx, store, accountDBID, map[string]any{
			"success":         res.Success,
			"message":         res.Message,
			"risk_control":    res.RiskControl,
			"rgv587":          res.RGV587,
			"session_expired": res.SessionExpired,
		})
	}
	if !res.Success {
		return &ItemSyncResult{
			OK:             false,
			Pages:          res.Pages,
			RiskControl:    res.RiskControl || res.RGV587,
			SessionExpired: res.SessionExpired,
			Message:        firstNonEmpty(res.Message, "同步闲鱼商品失败"),
		}, nil
	}

	seen := make(map[string]bool, len(res.Items))
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	todayCST := nowUTC.In(syncCSTZone).Format("2006-01-02")
	out := &ItemSyncResult{OK: true, Pages: res.Pages}

	for _, entry := range res.Items {
		iid := strings.TrimSpace(entry.ItemID)
		if iid == "" || seen[iid] {
			continue
		}
		seen[iid] = true

		imgsJSON, _ := json.Marshal(entry.ImageURLs)
		var existingID int64
		var existingProdID sql.NullInt64
		var existingTitle, existingDesc, existingCat, existingImgs, existingVid, existingStatus string
		var existingPrice float64
		var existingWant, existingView, existingExpo int
		err := store.DB.QueryRowContext(ctx, `
			SELECT id, product_id, title, description, price_cny, category_id, image_urls_json, video_url, want_count, view_count, COALESCE(exposure_count, 0), COALESCE(status, '')
			FROM platform_items WHERE account_id = ? AND item_id = ?
		`, accountDBID, iid).Scan(&existingID, &existingProdID, &existingTitle, &existingDesc, &existingPrice, &existingCat, &existingImgs, &existingVid, &existingWant, &existingView, &existingExpo, &existingStatus)

		if errors.Is(err, sql.ErrNoRows) {
			matchedPID := MatchProductIDForItem(ctx, store, accountDBID, iid, entry.Title)
			_, err = store.DB.ExecContext(ctx, `
				INSERT INTO platform_items
				(account_id, product_id, item_id, title, description, price_cny, quantity, status, category_id, image_urls_json, video_url, want_count, view_count, exposure_count, relisted_item_id, synced_at, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?)
			`, accountDBID, matchedPID, iid, truncateRunes(entry.Title, 200), entry.Description, entry.PriceCNY, entry.Quantity, entry.Status, entry.CategoryID, string(imgsJSON), entry.VideoURL, entry.WantCount, entry.ViewCount, entry.ExposureCount, nowStr, nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			upsertItemDailyMetric(ctx, store.DB, accountDBID, iid, todayCST, entry.ExposureCount, entry.ViewCount, entry.WantCount, entry.PriceCNY, entry.Status, nowStr)
			out.Inserted++
		} else if err == nil {
			title := firstNonEmpty(truncateRunes(entry.Title, 200), existingTitle)
			desc := entry.Description
			if existingDesc != "" && (desc == "" || (desc == title && existingDesc != existingTitle)) {
				desc = existingDesc
			}
			price := entry.PriceCNY
			if price <= 0 && existingPrice > 0 {
				price = existingPrice
			}
			cat := firstNonEmpty(entry.CategoryID, existingCat)
			imgs := string(imgsJSON)
			if len(entry.ImageURLs) == 0 {
				imgs = existingImgs
			}
			vid := firstNonEmpty(entry.VideoURL, existingVid)
			wantC := existingWant
			if entry.HasWantCount && entry.WantCount > wantC {
				wantC = entry.WantCount
			}
			viewC := existingView
			if entry.HasViewCount && entry.ViewCount > viewC {
				viewC = entry.ViewCount
			}
			expoC := existingExpo
			if entry.HasExposureCount && entry.ExposureCount > expoC {
				expoC = entry.ExposureCount
			}
			nextStatus := entry.Status
			if strings.EqualFold(existingStatus, "archived") && entry.Status == "offline" {
				nextStatus = "archived"
			}
			_, err = store.DB.ExecContext(ctx, `
				UPDATE platform_items
				SET title = ?, description = ?, price_cny = ?, quantity = ?, status = ?,
				    category_id = ?, image_urls_json = ?, video_url = ?, want_count = ?, view_count = ?, exposure_count = ?,
				    removed_at = CASE WHEN LOWER(COALESCE(status, '')) = 'deleted' THEN NULL ELSE removed_at END,
				    removed_reason = CASE WHEN LOWER(COALESCE(status, '')) = 'deleted' THEN '' ELSE removed_reason END,
				    removed_suspected_violation = CASE WHEN LOWER(COALESCE(status, '')) = 'deleted' THEN 0 ELSE removed_suspected_violation END,
				    synced_at = ?, updated_at = ?
				WHERE id = ?
			`, title, desc, price, entry.Quantity, nextStatus, cat, imgs, vid, wantC, viewC, expoC, nowStr, nowStr, existingID)
			if err != nil {
				return nil, err
			}
			if !existingProdID.Valid {
				if matchedPID := MatchProductIDForItem(ctx, store, accountDBID, iid, title); matchedPID != nil {
					if _, bfErr := store.DB.ExecContext(ctx, `
						UPDATE platform_items
						SET product_id = ?, updated_at = ?
						WHERE id = ? AND product_id IS NULL
					`, *matchedPID, nowStr, existingID); bfErr != nil {
						slog.Warn("backfill platform_items.product_id failed", "account_id", accountDBID, "item_id", iid, "product_id", *matchedPID, "err", bfErr)
					}
				}
			}
			upsertItemDailyMetric(ctx, store.DB, accountDBID, iid, todayCST, expoC, viewC, wantC, price, nextStatus, nowStr)
			out.Updated++
		} else {
			return nil, err
		}

		out.Synced++
		switch entry.Status {
		case "online":
			out.Online++
		case "auditing":
			out.Auditing++
		case "offline":
			out.Offline++
		case "sold":
			out.Sold++
		case "draft":
			out.Draft++
		default:
			out.Offline++
		}
	}

	// Only mark missing local online/auditing/offline items as "deleted" when status=="all" and Complete==true.
	if normStatus == "all" && res.Complete {
		rows, err := store.DB.QueryContext(ctx, `
			SELECT id, item_id, COALESCE(title, ''), COALESCE(status, '') FROM platform_items
			WHERE account_id = ? AND status IN ('online', 'auditing', 'offline')
		`, accountDBID)
		if err != nil {
			return nil, err
		}
		type missingRow struct {
			id         int64
			itemID     string
			title      string
			prevStatus string
		}
		var toDelete []missingRow
		for rows.Next() {
			var mr missingRow
			if err := rows.Scan(&mr.id, &mr.itemID, &mr.title, &mr.prevStatus); err == nil && !seen[mr.itemID] {
				toDelete = append(toDelete, mr)
			}
		}
		_ = rows.Close()
		for _, mr := range toDelete {
			prevLower := strings.ToLower(strings.TrimSpace(mr.prevStatus))
			if prevLower == "online" || prevLower == "auditing" {
				if _, err := store.DB.ExecContext(ctx, `
					UPDATE platform_items
					SET status = 'deleted', removed_at = ?, removed_reason = ?, synced_at = ?, updated_at = ?
					WHERE id = ?
				`, nowStr, DefaultRemovedItemReason, nowStr, nowStr, mr.id); err == nil {
					out.Deleted++
					out.RemovedItems = append(out.RemovedItems, RemovedItem{
						ItemID:     mr.itemID,
						Title:      mr.title,
						PrevStatus: prevLower,
					})
				}
			} else {
				if _, err := store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'deleted', synced_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, mr.id); err == nil {
					out.Deleted++
				}
			}
		}
	}

	acctLabel := firstNonEmpty(nickname, acctID)
	_ = store.LogAudit(ctx, "admin", "items.sync", fmt.Sprintf("account=%s synced=%d online=%d auditing=%d offline=%d sold=%d draft=%d deleted=%d pages=%d",
		acctLabel, out.Synced, out.Online, out.Auditing, out.Offline, out.Sold, out.Draft, out.Deleted, out.Pages))
	out.Message = fmt.Sprintf("已同步 %d 件商品（在售 %d / 审核中 %d / 已下架 %d / 已售出 %d）", out.Synced, out.Online, out.Auditing, out.Offline, out.Sold)
	return out, nil
}
