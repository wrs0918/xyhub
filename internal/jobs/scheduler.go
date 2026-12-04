package jobs

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// Scheduler decouples read-only platform synchronization from active mutations
// guarded by the DB-persisted `automation_enabled` switch.
type Scheduler struct {
	Cfg        *config.Settings
	Store      *db.Store
	FulfillSvc *fulfillment.Service
	Watchdog   *watchdog.Watchdog
	RiskGuard  *xianyu.RiskGuard
	NotifySvc  *notify.Service
	ConnMgr    *xianyu.ConnectionManager

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewScheduler constructs a background job scheduler.
func NewScheduler(
	cfg *config.Settings,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	wd *watchdog.Watchdog,
	riskGuard *xianyu.RiskGuard,
	notifySvc *notify.Service,
	connMgr *xianyu.ConnectionManager,
) *Scheduler {
	return &Scheduler{
		Cfg:        cfg,
		Store:      store,
		FulfillSvc: fulfillSvc,
		Watchdog:   wd,
		RiskGuard:  riskGuard,
		NotifySvc:  notifySvc,
		ConnMgr:    connMgr,
	}
}

// Start launches all background loops until Stop is called or ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()

	pollSec := s.Cfg.OrderPollIntervalSec
	if pollSec < 15 {
		pollSec = 45
	}

	// 0. Initial startup sync 5 seconds after boot (orders + incremental chats)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-runCtx.Done():
			return
		case <-timer.C:
			initCtx, c := context.WithTimeout(runCtx, 90*time.Second)
			s.pollOrdersTick(initCtx)
			s.syncChatsTick(initCtx)
			c()
		}
	}()

	// 1. Read-only order poll + optional auto-fulfill when automation_enabled=true
	s.spawnLoop(runCtx, time.Duration(pollSec)*time.Second, s.pollOrdersTick)

	// 2. Incremental App/IM chat sync (every 2 minutes)
	s.spawnLoop(runCtx, 2*time.Minute, s.syncChatsTick)

	// 3. Low-frequency read-only item sync (every 10 minutes)
	s.spawnLoop(runCtx, 10*time.Minute, s.syncItemsTick)

	// 4. Upstream Watchdog loop (every 5 minutes when automation_enabled=true)
	s.spawnLoop(runCtx, 5*time.Minute, s.watchdogTick)

	// 5. Maintenance loop: polish / auto-rate / scheduled drafts (every 5 minutes when automation_enabled=true)
	s.spawnLoop(runCtx, 5*time.Minute, s.maintenanceTick)
}

// Stop gracefully stops all scheduler goroutines and waits for them to exit.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *Scheduler) spawnLoop(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tickCtx, cancel := context.WithTimeout(ctx, interval)
				fn(tickCtx)
				cancel()
			}
		}
	}()
}

type activeAccountRow struct {
	id           int64
	cookie       string
	autoDelivery bool
}

func (s *Scheduler) listActiveXianyuAccounts(ctx context.Context) []activeAccountRow {
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, cookie, auto_delivery FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var accts []activeAccountRow
	for rows.Next() {
		var a activeAccountRow
		if rows.Scan(&a.id, &a.cookie, &a.autoDelivery) == nil {
			accts = append(accts, a)
		}
	}
	return accts
}

func (s *Scheduler) pollOrdersTick(ctx context.Context) {
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)
	accts := s.listActiveXianyuAccounts(ctx)
	rdb := s.Store.Reader()

	for _, a := range accts {
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}

		// Snapshot previously-known refunding order numbers so we only notify on newly-entered refunding state.
		prevRefunding := make(map[string]bool)
		if rRows, rErr := rdb.QueryContext(ctx, `
			SELECT order_no FROM orders WHERE account_id = ? AND LOWER(status) = 'refunding'
		`, a.id); rErr == nil {
			for rRows.Next() {
				var ono string
				if rRows.Scan(&ono) == nil && ono != "" {
					prevRefunding[ono] = true
				}
			}
			_ = rRows.Close()
		}

		_, _, autoCandidates, sErr := xianyu.SyncAccountSellerOrders(ctx, s.Store, s.ConnMgr, s.RiskGuard, a.id, false, nil)
		if sErr != nil {
			log.Printf("[scheduler] sync seller orders account=%d failed: %v", a.id, sErr)
		}

		if s.NotifySvc != nil {
			if nRows, nErr := rdb.QueryContext(ctx, `
				SELECT order_no, item_title, amount FROM orders
				WHERE account_id = ? AND LOWER(status) = 'refunding'
			`, a.id); nErr == nil {
				type refundAlert struct {
					ono, title string
					amt        float64
				}
				var alerts []refundAlert
				for nRows.Next() {
					var ra refundAlert
					if nRows.Scan(&ra.ono, &ra.title, &ra.amt) == nil && ra.ono != "" && !prevRefunding[ra.ono] {
						alerts = append(alerts, ra)
					}
				}
				_ = nRows.Close()
				for _, ra := range alerts {
					s.NotifySvc.Send(ctx, "order_refunding", "买家申请退款告警",
						fmt.Sprintf("订单 `%s`（%s，¥%.2f）已进入退款中状态，请及时处理或导出举证包。", ra.ono, ra.title, ra.amt), false)
				}
			}
		}

		// Active mutation ONLY when automation_enabled=true AND account auto_delivery=true
		if autoEnabled && a.autoDelivery && s.FulfillSvc != nil {
			for _, ord := range autoCandidates {
				if xianyu.ShouldTriggerAutoFulfill(ord) {
					if _, fErr := s.FulfillSvc.Fulfill(ctx, ord.ID, fulfillment.FulfillOptions{}); fErr != nil {
						log.Printf("[scheduler] auto-fulfill order %s failed: %v", ord.OrderNo, fErr)
					}
				}
			}
		}

		// Sweep local DB for unfulfilled live paid orders within last 24h (2m cooldown on failed).
		if autoEnabled && a.autoDelivery && s.FulfillSvc != nil {
			cutoff24h := db.FormatUTCTime(db.NowUTC().Add(-24 * time.Hour))
			cutoff2m := db.FormatUTCTime(db.NowUTC().Add(-2 * time.Minute))
			sRows, sErr := rdb.QueryContext(ctx, `
				SELECT o.id, o.order_no
				FROM orders o
				LEFT JOIN fulfillments f ON f.order_id = o.id
				WHERE o.account_id = ?
				  AND LOWER(o.status) = 'paid'
				  AND o.is_history = 0
				  AND LOWER(COALESCE(o.source, '')) != 'history'
				  AND COALESCE(o.paid_at, o.created_at) >= ?
				  AND (f.id IS NULL OR (f.status = 'failed' AND f.updated_at <= ?))
				ORDER BY o.id ASC
				LIMIT 10
			`, a.id, cutoff24h, cutoff2m)
			if sErr == nil {
				var pendingIDs []int64
				var pendingNos []string
				for sRows.Next() {
					var oid int64
					var ono string
					if sRows.Scan(&oid, &ono) == nil {
						pendingIDs = append(pendingIDs, oid)
						pendingNos = append(pendingNos, ono)
					}
				}
				_ = sRows.Close()
				for idx, oid := range pendingIDs {
					if _, fErr := s.FulfillSvc.Fulfill(ctx, oid, fulfillment.FulfillOptions{}); fErr != nil {
						log.Printf("[scheduler] sweep auto-fulfill order %s failed: %v", pendingNos[idx], fErr)
					}
				}
			}
		}
	}
}

func (s *Scheduler) syncChatsTick(ctx context.Context) {
	if s.ConnMgr == nil {
		return
	}
	for _, a := range s.listActiveXianyuAccounts(ctx) {
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}
		if _, _, err := xianyu.SyncAccountChats(ctx, s.Store, s.ConnMgr, s.RiskGuard, a.id, "incremental"); err != nil {
			log.Printf("[scheduler] incremental chat sync account=%d error: %v", a.id, err)
		}
	}
}

func (s *Scheduler) syncItemsTick(ctx context.Context) {
	for _, a := range s.listActiveXianyuAccounts(ctx) {
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(a.id); open {
				continue
			}
		}
		_, _ = xianyu.SyncAccountItems(ctx, s.Store, s.RiskGuard, a.id, "all", 5, nil)
	}
}

func (s *Scheduler) watchdogTick(ctx context.Context) {
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)
	if !autoEnabled || s.Watchdog == nil {
		return
	}
	if _, err := s.Watchdog.RunOnce(ctx); err != nil {
		log.Printf("[scheduler] watchdog run error: %v", err)
	}
}

func (s *Scheduler) maintenanceTick(ctx context.Context) {
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)
	if !autoEnabled {
		return
	}

	// 1. Auto-polish once per day around polish_hour (CST)
	rdb := s.Store.Reader()
	loc := time.FixedZone("CST", 8*3600)
	nowCST := time.Now().In(loc)
	if nowCST.Hour() == s.Cfg.PolishHour {
		rows, err := rdb.QueryContext(ctx, `
			SELECT pi.account_id, a.cookie, pi.item_id
			FROM platform_items pi
			JOIN accounts a ON a.id = pi.account_id
			WHERE pi.status = 'online' AND a.enabled = 1 AND a.auto_polish = 1
			  AND TRIM(a.cookie) != ''
			  AND (pi.polished_at IS NULL OR pi.polished_at < ?)
			LIMIT 10
		`, db.FormatUTCTime(db.NowUTC().Add(-20*time.Hour)))
		if err == nil {
			type polishTarget struct {
				accID          int64
				cookie, itemID string
			}
			var targets []polishTarget
			for rows.Next() {
				var t polishTarget
				if rows.Scan(&t.accID, &t.cookie, &t.itemID) == nil {
					targets = append(targets, t)
				}
			}
			_ = rows.Close()
			for _, t := range targets {
				if s.RiskGuard != nil {
					if err := s.RiskGuard.EnforceAccountRateLimit(ctx, t.accID, 2*time.Second); err != nil {
						continue
					}
				}
				res := xianyu.PolishItem(ctx, t.cookie, t.itemID, &xianyu.MTOPOptions{
					OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, t.accID),
				})
				if res.Success {
					nowStr := db.FormatUTCTime(db.NowUTC())
					_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, nowStr, t.itemID, t.accID)
				}
			}
		}
	}

	// 2. Auto-rate completed orders
	rateText := s.Cfg.RateDefaultText
	if raw, found, _ := s.Store.GetSetting(ctx, "rate_default_text", ""); found && strings.TrimSpace(raw) != "" {
		rateText = strings.TrimSpace(raw)
	}
	rateRows, err := rdb.QueryContext(ctx, `
		SELECT o.id, o.account_id, o.order_no, a.cookie
		FROM orders o
		JOIN accounts a ON a.id = o.account_id
		WHERE LOWER(o.status) IN ('completed', '交易成功')
		  AND o.rated_at IS NULL
		  AND a.enabled = 1 AND a.auto_rate = 1 AND TRIM(a.cookie) != ''
		  AND COALESCE(NULLIF(o.channel, ''), 'xianyu') = 'xianyu'
		LIMIT 5
	`)
	if err == nil {
		type rateTarget struct {
			ordID, accID    int64
			orderNo, cookie string
		}
		var targets []rateTarget
		for rateRows.Next() {
			var t rateTarget
			if rateRows.Scan(&t.ordID, &t.accID, &t.orderNo, &t.cookie) == nil {
				targets = append(targets, t)
			}
		}
		_ = rateRows.Close()
		for _, t := range targets {
			res := xianyu.RateOrder(ctx, t.cookie, t.orderNo, rateText, 5, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, t.accID),
			})
			if res.Success {
				nowStr := db.FormatUTCTime(db.NowUTC())
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET rated_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, t.ordID)
			}
		}
	}
}
