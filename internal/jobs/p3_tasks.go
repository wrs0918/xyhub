package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	autoFlowerBatchLimit   = 5
	autoRateGiftBatchLimit = 5
)

// runAutoRedFlower sends red-flower requests ("求小红花") on recent completed non-history
// Xianyu orders for accounts with auto_flower=1. Atomic run_key guarantees at most once per order.
func (s *Scheduler) runAutoRedFlower(ctx context.Context) int {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return 0
	}
	if err := db.EnsureP3Migrations(ctx, s.Store.DB); err != nil {
		return 0
	}
	cutoff := db.FormatUTCTime(db.NowUTC().Add(-7 * 24 * time.Hour))
	type flowerCand struct {
		accID     int64
		orderNo   string
		itemTitle string
		cookie    string
	}
	var cands []flowerCand
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT o.account_id, o.order_no, COALESCE(o.item_title, ''), a.cookie
		FROM orders o
		JOIN accounts a ON a.id = o.account_id
		WHERE LOWER(o.status) IN ('completed', '交易成功')
		  AND o.is_history = 0
		  AND LOWER(COALESCE(o.source, '')) != 'history'
		  AND COALESCE(NULLIF(o.channel, ''), 'xianyu') = 'xianyu'
		  AND COALESCE(o.completed_at, o.updated_at, '') >= ?
		  AND a.enabled = 1 AND COALESCE(a.auto_flower, 0) = 1
		  AND TRIM(a.cookie) != ''
		  AND NOT EXISTS (
		      SELECT 1 FROM automation_runs ar
		      WHERE ar.run_key = 'flower:' || o.account_id || ':' || o.order_no
		  )
		ORDER BY o.id DESC
		LIMIT ?
	`, cutoff, autoFlowerBatchLimit)
	if err != nil {
		slog.Warn("scheduler query auto-flower candidates failed", "error", err)
		return 0
	}
	for rows.Next() {
		var c flowerCand
		if rows.Scan(&c.accID, &c.orderNo, &c.itemTitle, &c.cookie) == nil {
			if opened, decErr := s.Store.OpenCookie(c.cookie); decErr == nil {
				c.cookie = opened
				cands = append(cands, c)
			}
		}
	}
	_ = rows.Close()

	sent := 0
	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		if s.RiskGuard != nil {
			if err := s.RiskGuard.EnforceAccountRateLimit(ctx, c.accID, 5*time.Second); err != nil {
				continue
			}
		}
		runKey := fmt.Sprintf("flower:%d:%s", c.accID, c.orderNo)
		claimed, cErr := s.Store.ClaimAutomationRun(ctx, db.AutomationRun{
			RunKey:      runKey,
			TaskType:    "flower",
			AccountID:   c.accID,
			TargetID:    c.orderNo,
			TargetTitle: c.itemTitle,
			Status:      "claimed",
			Message:     "正在发送求小红花卡片",
		})
		if cErr != nil || !claimed {
			continue
		}
		start := time.Now()
		res := xianyu.RequireRedFlower(ctx, c.cookie, c.orderNo, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, c.accID),
			RiskGuard:      s.RiskGuard,
			AccountDBID:    c.accID,
			IsWrite:        true,
		})
		durMs := time.Since(start).Milliseconds()
		if res != nil && res.Success {
			sent++
			_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
				RunKey:      runKey,
				TaskType:    "flower",
				AccountID:   c.accID,
				TargetID:    c.orderNo,
				TargetTitle: c.itemTitle,
				Status:      "success",
				Message:     "已自动发送求小红花卡片",
				DurationMs:  durMs,
			})
			continue
		}
		errMsg := "求小红花失败"
		if res != nil && strings.TrimSpace(res.Message) != "" {
			errMsg = res.Message
		}
		if res != nil && res.Raw != nil && (res.Raw.SessionExpired || res.Raw.RGV587 || res.Raw.RiskBlocked) {
			s.Store.ReleaseAutomationRunClaim(ctx, runKey)
			break
		}
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			RunKey:      runKey,
			TaskType:    "flower",
			AccountID:   c.accID,
			TargetID:    c.orderNo,
			TargetTitle: c.itemTitle,
			Status:      "failed",
			Message:     errMsg,
			DurationMs:  durMs,
		})
	}
	return sent
}

// runAutoRateGift sends a configured post-rating gift message once the buyer has rated,
// respecting products.rate_gift_buyer_daily_once (at most once per buyer per CST day).
func (s *Scheduler) runAutoRateGift(ctx context.Context, nowCST time.Time) int {
	if s == nil || s.Store == nil || s.Store.DB == nil || s.ConnMgr == nil {
		return 0
	}
	if err := db.EnsureP3Migrations(ctx, s.Store.DB); err != nil {
		return 0
	}
	todayCST := nowCST.Format("2006-01-02")

	type giftCand struct {
		orderID     int64
		accID       int64
		orderNo     string
		convID      string
		buyerID     string
		buyerNick   string
		itemID      string
		itemTitle   string
		amountCNY   float64
		quantity    int
		skuSpec     string
		prodName    string
		skuCode     string
		content     string
		dailyOnce   bool
	}
	var cands []giftCand
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT o.id, o.account_id, o.order_no, COALESCE(o.conversation_id, ''),
		       COALESCE(o.buyer_id, ''), COALESCE(o.buyer_nick, ''),
		       COALESCE(o.item_id, ''), COALESCE(o.item_title, ''),
		       COALESCE(o.amount, 0), COALESCE(o.quantity, 1), COALESCE(o.sku_spec, ''),
		       COALESCE(p.name, ''), COALESCE(p.sku_code, ''),
		       COALESCE(p.rate_gift_content, ''), COALESCE(p.rate_gift_buyer_daily_once, 1)
		FROM orders o
		JOIN accounts a ON a.id = o.account_id
		JOIN products p ON p.id = o.product_id
		WHERE o.buyer_rated_at IS NOT NULL
		  AND TRIM(COALESCE(o.buyer_rated_at, '')) != ''
		  AND o.is_history = 0
		  AND LOWER(COALESCE(o.source, '')) != 'history'
		  AND COALESCE(NULLIF(o.channel, ''), 'xianyu') = 'xianyu'
		  AND TRIM(COALESCE(o.conversation_id, '')) != ''
		  AND a.enabled = 1
		  AND COALESCE(p.rate_gift_enabled, 0) = 1
		  AND TRIM(COALESCE(p.rate_gift_content, '')) != ''
		  AND NOT EXISTS (
		      SELECT 1 FROM automation_runs ar
		      WHERE ar.run_key = 'rate_gift:' || o.account_id || ':' || o.order_no
		  )
		ORDER BY o.id ASC
		LIMIT ?
	`, autoRateGiftBatchLimit)
	if err != nil {
		slog.Warn("scheduler query rate_gift candidates failed", "error", err)
		return 0
	}
	for rows.Next() {
		var c giftCand
		var dailyOnceInt int
		if rows.Scan(
			&c.orderID, &c.accID, &c.orderNo, &c.convID,
			&c.buyerID, &c.buyerNick, &c.itemID, &c.itemTitle,
			&c.amountCNY, &c.quantity, &c.skuSpec,
			&c.prodName, &c.skuCode, &c.content, &dailyOnceInt,
		) == nil {
			c.dailyOnce = dailyOnceInt != 0
			cands = append(cands, c)
		}
	}
	_ = rows.Close()

	sent := 0
	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		runKey := fmt.Sprintf("rate_gift:%d:%s", c.accID, c.orderNo)
		if c.dailyOnce && strings.TrimSpace(c.buyerID) != "" {
			dailyKey := fmt.Sprintf("rate_gift_daily:%d:%s:%s", c.accID, strings.TrimSpace(c.buyerID), todayCST)
			okDaily, dErr := s.Store.ClaimAutomationRun(ctx, db.AutomationRun{
				RunKey:      dailyKey,
				TaskType:    "rate_gift_daily",
				AccountID:   c.accID,
				TargetID:    c.buyerID,
				TargetTitle: c.buyerNick,
				Status:      "success",
				Message:     fmt.Sprintf("买家 %s 当日评价赠品占位", c.buyerID),
			})
			if dErr != nil {
				continue
			}
			if !okDaily {
				_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
					RunKey:      runKey,
					TaskType:    "rate_gift",
					AccountID:   c.accID,
					TargetID:    c.orderNo,
					TargetTitle: c.itemTitle,
					Status:      "skipped",
					Message:     "同一买家今日已发放过评价赠品，已跳过防刷",
				})
				continue
			}
		}

		claimed, cErr := s.Store.ClaimAutomationRun(ctx, db.AutomationRun{
			RunKey:      runKey,
			TaskType:    "rate_gift",
			AccountID:   c.accID,
			TargetID:    c.orderNo,
			TargetTitle: c.itemTitle,
			Status:      "claimed",
			Message:     "正在发送评价赠品",
		})
		if cErr != nil || !claimed {
			continue
		}

		rendered := db.RenderOrderPlaceholders(c.content, db.OrderTemplateVars{
			OrderNo:     c.orderNo,
			BuyerID:     c.buyerID,
			BuyerNick:   c.buyerNick,
			ItemID:      c.itemID,
			ItemTitle:   c.itemTitle,
			AmountCNY:   c.amountCNY,
			Quantity:    c.quantity,
			ProductName: c.prodName,
			SKUCode:     c.skuCode,
			SKUSpec:     c.skuSpec,
		})
		start := time.Now()
		xianyu.RecordAutoOutbound(c.accID, c.convID, rendered)
		err := s.ConnMgr.SendText(ctx, c.accID, c.convID, c.buyerID, rendered)
		durMs := time.Since(start).Milliseconds()
		if err != nil {
			_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
				RunKey:      runKey,
				TaskType:    "rate_gift",
				AccountID:   c.accID,
				TargetID:    c.orderNo,
				TargetTitle: c.itemTitle,
				Status:      "failed",
				Message:     err.Error(),
				DurationMs:  durMs,
			})
			continue
		}
		sent++
		_ = s.Store.RecordAutomationRun(ctx, db.AutomationRun{
			RunKey:      runKey,
			TaskType:    "rate_gift",
			AccountID:   c.accID,
			TargetID:    c.orderNo,
			TargetTitle: c.itemTitle,
			Status:      "success",
			Message:     "已自动发送评价赠品",
			DurationMs:  durMs,
		})
	}
	return sent
}
