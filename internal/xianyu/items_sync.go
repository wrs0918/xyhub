package xianyu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/wrs0918/xyhub/internal/db"
	"log/slog"
	"strings"
)

// SyncAccountItems syncs all seller items for an account into the platform_items table.
// CRITICAL INVARIANT: Only marks missing local online/offline items as "deleted" when
// status == "all" AND FetchAllSellerItems returns Complete == true (zero errors).
func SyncAccountItems(ctx context.Context, store *db.Store, guard *RiskGuard, accountDBID int64, status string, maxPages int, opts *MTOPOptions) (*ItemSyncResult, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("database store is nil")
	}
	_ = db.EnsurePhase2Migrations(ctx, store.DB)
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
	nowStr := db.FormatUTCTime(db.NowUTC())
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
		var existingTitle, existingDesc, existingCat, existingImgs, existingVid string
		var existingPrice float64
		var existingWant, existingView, existingExpo int
		err := store.DB.QueryRowContext(ctx, `
			SELECT id, product_id, title, description, price_cny, category_id, image_urls_json, video_url, want_count, view_count, COALESCE(exposure_count, 0)
			FROM platform_items WHERE account_id = ? AND item_id = ?
		`, accountDBID, iid).Scan(&existingID, &existingProdID, &existingTitle, &existingDesc, &existingPrice, &existingCat, &existingImgs, &existingVid, &existingWant, &existingView, &existingExpo)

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
			_, err = store.DB.ExecContext(ctx, `
				UPDATE platform_items
				SET title = ?, description = ?, price_cny = ?, quantity = ?, status = ?,
				    category_id = ?, image_urls_json = ?, video_url = ?, want_count = ?, view_count = ?, exposure_count = ?,
				    synced_at = ?, updated_at = ?
				WHERE id = ?
			`, title, desc, price, entry.Quantity, entry.Status, cat, imgs, vid, wantC, viewC, expoC, nowStr, nowStr, existingID)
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
			SELECT id, item_id FROM platform_items
			WHERE account_id = ? AND status IN ('online', 'auditing', 'offline')
		`, accountDBID)
		if err != nil {
			return nil, err
		}
		var toDelete []int64
		for rows.Next() {
			var id int64
			var iid string
			if err := rows.Scan(&id, &iid); err == nil && !seen[iid] {
				toDelete = append(toDelete, id)
			}
		}
		_ = rows.Close()
		for _, id := range toDelete {
			if _, err := store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'deleted', synced_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, id); err == nil {
				out.Deleted++
			}
		}
	}

	acctLabel := firstNonEmpty(nickname, acctID)
	_ = store.LogAudit(ctx, "admin", "items.sync", fmt.Sprintf("account=%s synced=%d online=%d auditing=%d offline=%d sold=%d draft=%d deleted=%d pages=%d",
		acctLabel, out.Synced, out.Online, out.Auditing, out.Offline, out.Sold, out.Draft, out.Deleted, out.Pages))
	out.Message = fmt.Sprintf("已同步 %d 件商品（在售 %d / 审核中 %d / 已下架 %d / 已售出 %d）", out.Synced, out.Online, out.Auditing, out.Offline, out.Sold)
	return out, nil
}
