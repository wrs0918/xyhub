package api

import (
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/wrs0918/xyhub/internal/channels"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

type productPriceSyncItemResult struct {
	ItemID  string `json:"item_id"`
	Title   string `json:"title"`
	Status  string `json:"status"` // "updated" | "skipped" | "failed"
	Message string `json:"message,omitempty"`
}

func (s *Server) handleSyncProductPrice(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathInt64(r, "id")
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "无效的发货规则 ID")
		return
	}
	var body struct {
		PriceCNY float64 `json:"price_cny"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if math.IsNaN(body.PriceCNY) || math.IsInf(body.PriceCNY, 0) || body.PriceCNY <= 0 {
		writeError(w, http.StatusBadRequest, "售价必须大于 0")
		return
	}
	price := math.Round(body.PriceCNY*100) / 100
	ctx := r.Context()

	if err := db.EnsurePhase2Migrations(ctx, s.Store.DB); err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := s.Store.DB.ExecContext(ctx, `
		UPDATE products
		SET default_price_cny = ?, price_ref_cost_cny = upstream_cost_cny, updated_at = ?
		WHERE id = ?
	`, price, nowStr, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "发货规则不存在")
		return
	}

	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, account_id, item_id, COALESCE(title, ''), price_cny,
		       COALESCE(oos_protected, 0), pre_oos_price_cny
		FROM platform_items
		WHERE product_id = ? AND LOWER(status) = 'online'
		ORDER BY id ASC
		LIMIT 20
	`, id)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	type boundItemRow struct {
		dbID         int64
		accountID    int64
		itemID       string
		title        string
		priceCNY     float64
		oosProtected int
		preOOSPrice  sql.NullFloat64
	}
	var bound []boundItemRow
	for rows.Next() {
		var it boundItemRow
		if scanErr := rows.Scan(
			&it.dbID, &it.accountID, &it.itemID, &it.title, &it.priceCNY,
			&it.oosProtected, &it.preOOSPrice,
		); scanErr == nil {
			bound = append(bound, it)
		}
	}
	_ = rows.Close()

	updated := 0
	skipped := 0
	failed := 0
	results := make([]productPriceSyncItemResult, 0, len(bound))

	for _, it := range bound {
		if it.oosProtected == 1 {
			_, updErr := s.Store.DB.ExecContext(ctx, `
				UPDATE platform_items SET pre_oos_price_cny = ?, updated_at = ? WHERE id = ?
			`, price, db.FormatUTCTime(db.NowUTC()), it.dbID)
			if updErr != nil {
				failed++
				results = append(results, productPriceSyncItemResult{
					ItemID:  it.itemID,
					Title:   it.title,
					Status:  "failed",
					Message: updErr.Error(),
				})
				continue
			}
			skipped++
			results = append(results, productPriceSyncItemResult{
				ItemID:  it.itemID,
				Title:   it.title,
				Status:  "skipped",
				Message: "缺货保护中，补货后按新价恢复",
			})
			continue
		}

		if s.RiskGuard != nil && it.accountID > 0 {
			if rlErr := s.RiskGuard.EnforceAccountRateLimit(ctx, it.accountID, 2*time.Second); rlErr != nil {
				failed++
				results = append(results, productPriceSyncItemResult{
					ItemID:  it.itemID,
					Title:   it.title,
					Status:  "failed",
					Message: fmt.Sprintf("触发风控限流: %v", rlErr),
				})
				continue
			}
		}

		cookie, ckErr := s.getAccountCookie(ctx, it.accountID)
		if ckErr != nil || cookie == "" {
			msg := "闲鱼账号 Cookie 不可用"
			if ckErr != nil {
				msg = ckErr.Error()
			}
			failed++
			results = append(results, productPriceSyncItemResult{
				ItemID:  it.itemID,
				Title:   it.title,
				Status:  "failed",
				Message: msg,
			})
			continue
		}

		pVal := price
		editRes := xianyu.EditOnlineItem(ctx, cookie, it.itemID, &xianyu.ItemEditParams{
			PriceCNY: &pVal,
		}, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, it.accountID),
		})
		if !editRes.Success {
			failed++
			msg := editRes.Message
			if msg == "" {
				msg = "闲鱼改价失败"
			}
			results = append(results, productPriceSyncItemResult{
				ItemID:  it.itemID,
				Title:   it.title,
				Status:  "failed",
				Message: msg,
			})
			continue
		}

		_, _ = s.Store.DB.ExecContext(ctx, `
			UPDATE platform_items SET price_cny = ?, updated_at = ? WHERE id = ?
		`, price, db.FormatUTCTime(db.NowUTC()), it.dbID)
		updated++
		results = append(results, productPriceSyncItemResult{
			ItemID:  it.itemID,
			Title:   it.title,
			Status:  "updated",
			Message: fmt.Sprintf("已改价为 ¥%.2f", price),
		})
	}

	s.invalidateReadCache()
	channels.TriggerAsyncProductSync(s.Store, s.NotifySvc, []int64{id}, "product_update", s.ChannelSyncOpts...)
	_ = s.Store.LogAudit(
		ctx,
		actorFromRequest(r),
		"product.sync_price",
		fmt.Sprintf("规则 #%d 同步售价 ¥%.2f（成功 %d / 跳过 %d / 失败 %d）", id, price, updated, skipped, failed),
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"price_cny": price,
		"updated":   updated,
		"skipped":   skipped,
		"failed":    failed,
		"results":   results,
	})
}
