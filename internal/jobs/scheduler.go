package jobs

import (
	"context"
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
) *Scheduler {
	return &Scheduler{
		Cfg:        cfg,
		Store:      store,
		FulfillSvc: fulfillSvc,
		Watchdog:   wd,
		RiskGuard:  riskGuard,
		NotifySvc:  notifySvc,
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

	// 1. Read-only order poll + optional auto-fulfill when automation_enabled=true
	s.spawnLoop(runCtx, time.Duration(pollSec)*time.Second, s.pollOrdersTick)

	// 2. Low-frequency read-only item sync (every 10 minutes)
	s.spawnLoop(runCtx, 10*time.Minute, s.syncItemsTick)

	// 3. Upstream Watchdog loop (every 5 minutes when automation_enabled=true)
	s.spawnLoop(runCtx, 5*time.Minute, s.watchdogTick)

	// 4. Maintenance loop: polish / auto-rate / scheduled drafts (every 5 minutes when automation_enabled=true)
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

func (s *Scheduler) pollOrdersTick(ctx context.Context) {
	autoEnabled, _ := s.Store.IsAutomationEnabled(ctx, s.Cfg.AutomationEnabled)

	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id, cookie, auto_delivery FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var accID int64
		var cookie string
		var autoDelivery bool
		if rows.Scan(&accID, &cookie, &autoDelivery) != nil {
			continue
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(accID); open {
				continue
			}
		}
		pageRes := xianyu.ListSellerOrders(ctx, cookie, 1, 20, nil, &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
		})
		for _, node := range pageRes.Orders {
			ord, _, err := xianyu.UpsertSyncedOrder(ctx, s.Store, accID, node, "live", false)
			if err != nil || ord == nil {
				continue
			}
			// Active mutation ONLY when automation_enabled=true AND account auto_delivery=true
			if autoEnabled && autoDelivery && s.FulfillSvc != nil && xianyu.ShouldTriggerAutoFulfill(ord) {
				if _, fErr := s.FulfillSvc.Fulfill(ctx, ord.ID, fulfillment.FulfillOptions{}); fErr != nil {
					log.Printf("[scheduler] auto-fulfill order %s failed: %v", ord.OrderNo, fErr)
				}
			}
		}
	}
}

func (s *Scheduler) syncItemsTick(ctx context.Context) {
	rows, err := s.Store.DB.QueryContext(ctx, `
		SELECT id FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
	`)
	if err != nil {
		return
	}
	defer rows.Close()

	for rows.Next() {
		var accID int64
		if rows.Scan(&accID) != nil {
			continue
		}
		if s.RiskGuard != nil {
			if open, _ := s.RiskGuard.IsCircuitOpen(accID); open {
				continue
			}
		}
		_, _ = xianyu.SyncAccountItems(ctx, s.Store, s.RiskGuard, accID, "all", 5, nil)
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
	loc := time.FixedZone("CST", 8*3600)
	nowCST := time.Now().In(loc)
	if nowCST.Hour() == s.Cfg.PolishHour {
		rows, err := s.Store.DB.QueryContext(ctx, `
			SELECT pi.account_id, a.cookie, pi.item_id
			FROM platform_items pi
			JOIN accounts a ON a.id = pi.account_id
			WHERE pi.status = 'online' AND a.enabled = 1 AND a.auto_polish = 1
			  AND TRIM(a.cookie) != ''
			  AND (pi.polished_at IS NULL OR pi.polished_at < ?)
			LIMIT 10
		`, db.FormatUTCTime(db.NowUTC().Add(-20*time.Hour)))
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var accID int64
				var cookie, itemID string
				if rows.Scan(&accID, &cookie, &itemID) != nil {
					continue
				}
				if s.RiskGuard != nil {
					if err := s.RiskGuard.EnforceAccountRateLimit(ctx, accID, 2*time.Second); err != nil {
						continue
					}
				}
				res := xianyu.PolishItem(ctx, cookie, itemID, &xianyu.MTOPOptions{
					OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
				})
				if res.Success {
					nowStr := db.FormatUTCTime(db.NowUTC())
					_, _ = s.Store.DB.ExecContext(ctx, `UPDATE platform_items SET polished_at = ?, updated_at = ? WHERE item_id = ? AND account_id = ?`, nowStr, nowStr, itemID, accID)
				}
			}
		}
	}

	// 2. Auto-rate completed orders
	rateText := s.Cfg.RateDefaultText
	if raw, found, _ := s.Store.GetSetting(ctx, "rate_default_text", ""); found && strings.TrimSpace(raw) != "" {
		rateText = strings.TrimSpace(raw)
	}
	rateRows, err := s.Store.DB.QueryContext(ctx, `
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
		defer rateRows.Close()
		for rateRows.Next() {
			var ordID, accID int64
			var orderNo, cookie string
			if rateRows.Scan(&ordID, &accID, &orderNo, &cookie) != nil {
				continue
			}
			res := xianyu.RateOrder(ctx, cookie, orderNo, rateText, 5, &xianyu.MTOPOptions{
				OnCookieUpdate: xianyu.MakeCookieUpdater(s.Store, accID),
			})
			if res.Success {
				nowStr := db.FormatUTCTime(db.NowUTC())
				_, _ = s.Store.DB.ExecContext(ctx, `UPDATE orders SET rated_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, ordID)
			}
		}
	}
}
