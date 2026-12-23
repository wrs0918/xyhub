package watchdog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

// DownshelfFn takes an online Xianyu PlatformItem offline when upstream OOS/margin breach occurs.
type DownshelfFn func(ctx context.Context, item *db.PlatformItem) error

// ShelveFn puts a watchdog-downshelved Xianyu PlatformItem back online once upstream restocks.
type ShelveFn func(ctx context.Context, item *db.PlatformItem) error

// RepriceFn adjusts the price of an online Xianyu PlatformItem (e.g. OOS weight-protection hike or restock restore).
type RepriceFn func(ctx context.Context, item *db.PlatformItem, newPriceCNY float64) error

// NotifyFn dispatches an operational alert.
type NotifyFn func(ctx context.Context, event, title, markdown string) error

// RunOptions configures a single watchdog sweep.
type RunOptions struct {
	// ProbeOnly updates products.upstream_* columns and builds the report without
	// invoking RepriceFn, DownshelfFn, ShelveFn, or NotifyFn.
	ProbeOnly bool
}

// UpstreamState classifies upstream SKU existence distinctly from temporary stock depletion.
type UpstreamState string

const (
	UpstreamStateUnknown UpstreamState = "unknown"
	UpstreamStateHealthy UpstreamState = "healthy"
	UpstreamStateOOS     UpstreamState = "oos"
	UpstreamStateGone    UpstreamState = "gone"
)

// ProductProbeResult records the outcome of probing a single supplier-mode product.
type ProductProbeResult struct {
	ProductID           int64         `json:"product_id"`
	SKUCode             string        `json:"sku_code"`
	ProductName         string        `json:"product_name,omitempty"`
	SupplierName        string        `json:"supplier_name,omitempty"`
	UpstreamSKU         string        `json:"upstream_sku"`
	OK                  bool          `json:"ok"`
	UpstreamState       UpstreamState `json:"upstream_state,omitempty"`
	InStock             *bool    `json:"in_stock,omitempty"`
	AlertReason         string   `json:"alert_reason,omitempty"`
	AlertMessage        string   `json:"alert_message,omitempty"`
	DefaultPriceCNY     float64  `json:"default_price_cny,omitempty"`
	UpstreamStock       *int     `json:"upstream_stock,omitempty"`
	UpstreamCost        *float64 `json:"upstream_cost_cny,omitempty"`
	OOSStrategy         string   `json:"oos_strategy,omitempty"`
	DownshelfCount      int      `json:"downshelf_count"`
	RelistedCount       int      `json:"relisted_count,omitempty"`
	PriceProtectedCount int      `json:"price_protected_count"`
	PriceRestoredCount  int      `json:"price_restored_count"`
	PriceFollowedCount   int      `json:"price_followed_count,omitempty"`
	FollowPriceCNY       *float64 `json:"follow_price_cny,omitempty"`
	FollowRatio          float64  `json:"follow_ratio,omitempty"`
	Debounced            bool     `json:"debounced,omitempty"`
	CooldownSkippedCount int      `json:"cooldown_skipped_count,omitempty"`
	RefundRate7d         *float64 `json:"refund_rate_7d,omitempty"`
	RefundOrders7d       int      `json:"refund_orders_7d,omitempty"`
}

// RunReport summarizes a single watchdog sweep.
type RunReport struct {
	ProbeOnly       bool                 `json:"probe_only,omitempty"`
	Checked         int                  `json:"checked"`
	Alerted         int                  `json:"alerted"`
	Downshelved     int                  `json:"downshelved"`
	Relisted        int                  `json:"relisted,omitempty"`
	PriceProtected  int                  `json:"price_protected"`
	PriceRestored   int                  `json:"price_restored"`
	PriceFollowed   int                  `json:"price_followed,omitempty"`
	CostDropBlocked int                  `json:"cost_drop_blocked,omitempty"`
	RefundBroken    int                  `json:"refund_broken,omitempty"`
	ArchivedCount   int                  `json:"archived_count,omitempty"`
	DeletedCount    int                  `json:"deleted_count,omitempty"`
	Results         []ProductProbeResult `json:"results"`
}

// Watchdog probes active supplier-mode products and optionally triggers auto-downshelf, auto-reshelf, price-hike protection, restock restore & alerts.
type Watchdog struct {
	Store            *db.Store
	DownshelfFn      DownshelfFn
	ShelveFn         ShelveFn
	RepriceFn        RepriceFn
	NotifyFn         NotifyFn
	NotifyInternalFn NotifyFn
	OnReport         func(report *RunReport, duration time.Duration, err error)
	SupplierOpts     []suppliers.BuildOption
}

func (w *Watchdog) hasOnlineBoundItem(ctx context.Context, productID int64) bool {
	if w == nil || w.Store == nil || productID <= 0 {
		return false
	}
	var cnt int
	if err := w.Store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM platform_items WHERE product_id = ? AND LOWER(status) = 'online'
	`, productID).Scan(&cnt); err != nil {
		return false
	}
	return cnt > 0
}

// emitScopedAlert routes watchdog alerts to external channels (WeCom etc.) ONLY when the
// affected SKU currently has an online bound listing (or forceExternal is true for
// in-flight order / money-safety alerts); otherwise it writes strictly to internal-only
// notification_logs via NotifyInternalFn.
func (w *Watchdog) emitScopedAlert(ctx context.Context, productID int64, forceExternal bool, event, title, markdown string) {
	if forceExternal || w.hasOnlineBoundItem(ctx, productID) {
		if w.NotifyFn != nil {
			_ = w.NotifyFn(ctx, event, title, markdown)
		}
		return
	}
	if w.NotifyInternalFn != nil {
		_ = w.NotifyInternalFn(ctx, event, title, markdown)
	}
}

// RunOnce is a convenience entry point that runs one watchdog sweep with the given downshelf callback.
func RunOnce(ctx context.Context, store *db.Store, downshelfFn DownshelfFn, opts ...suppliers.BuildOption) (*RunReport, error) {
	w := &Watchdog{
		Store:        store,
		DownshelfFn:  downshelfFn,
		SupplierOpts: opts,
	}
	return w.RunOnce(ctx)
}

// RunOnce probes all active supplier-mode products, updates upstream_stock / upstream_cost_cny /
// upstream_checked_at, alerts on 404/OOS/cost-breach, and applies configured OOS protection / recovery.
func (w *Watchdog) RunOnce(ctx context.Context) (*RunReport, error) {
	return w.RunOnceWithOptions(ctx, RunOptions{})
}

// RunOnceWithOptions runs a watchdog sweep with the specified RunOptions.
func (w *Watchdog) RunOnceWithOptions(ctx context.Context, runOpts RunOptions) (retReport *RunReport, retErr error) {
	started := time.Now()
	defer func() {
		if w != nil && w.OnReport != nil {
			w.OnReport(retReport, time.Since(started), retErr)
		}
	}()
	if w == nil || w.Store == nil || w.Store.DB == nil {
		return nil, fmt.Errorf("watchdog store is nil")
	}
	if err := db.EnsurePhase2Migrations(ctx, w.Store.DB); err != nil {
		return nil, fmt.Errorf("ensure phase2 migrations: %w", err)
	}
	if err := db.EnsureAutopilotMigrations(ctx, w.Store.DB); err != nil {
		return nil, fmt.Errorf("ensure autopilot migrations: %w", err)
	}
	if err := db.EnsureP2Migrations(ctx, w.Store.DB); err != nil {
		return nil, fmt.Errorf("ensure p2 migrations: %w", err)
	}

	globalStrategy := ""
	if raw, found, _ := w.Store.GetSetting(ctx, "watchdog_oos_strategy", ""); found {
		globalStrategy = strings.ToLower(strings.TrimSpace(raw))
	}
	var globalHikePrice float64
	if raw, found, _ := w.Store.GetSetting(ctx, "watchdog_hike_price_cny", ""); found {
		if f, pErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); pErr == nil && f > 0 {
			globalHikePrice = f
		}
	}
	followMaxRatio := 1.6
	if raw, found, _ := w.Store.GetSetting(ctx, "watchdog_follow_max_ratio", ""); found {
		if f, pErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); pErr == nil && f >= 1.05 && f <= 5.0 {
			followMaxRatio = f
		}
	}
	oosConfirmCount := 2
	if raw, found, _ := w.Store.GetSetting(ctx, "watchdog_oos_confirm_count", ""); found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 5 {
			oosConfirmCount = n
		}
	}
	cooldownDays := 7
	if raw, found, _ := w.Store.GetSetting(ctx, "core_edit_cooldown_days", ""); found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 0 && n <= 30 {
			cooldownDays = n
		}
	}
	refundMinOrders := 3
	if raw, found, _ := w.Store.GetSetting(ctx, "refund_breaker_min_orders", ""); found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 100 {
			refundMinOrders = n
		}
	}

	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT p.id, p.sku_code, p.name, p.default_price_cny, p.supplier_id, p.upstream_sku,
		       COALESCE(p.delivery_method, ''),
		       p.margin_guard, p.min_profit_cny, p.max_cost_cny, p.auto_downshelf_on_oos,
		       COALESCE(p.oos_strategy, ''), COALESCE(p.oos_hike_price_cny, 0),
		       p.price_ref_cost_cny, COALESCE(p.oos_streak, 0),
		       COALESCE(p.cost_drop_guard_pct, 40), COALESCE(p.refund_breaker_rate, 0.20),
		       COALESCE(p.upstream_gone_streak, 0), p.upstream_gone_since,
		       COALESCE(p.warranty_type, ''), COALESCE(p.supplier_params_json, '{}')
		FROM products p
		WHERE p.active = 1
		  AND p.archived_at IS NULL
		  AND LOWER(p.delivery_mode) = 'supplier'
		  AND (
		      EXISTS (SELECT 1 FROM product_supplier_bindings psb WHERE psb.product_id = p.id)
		      OR (p.supplier_id IS NOT NULL AND TRIM(COALESCE(p.upstream_sku, '')) != '')
		  )
		ORDER BY p.id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query supplier products: %w", err)
	}
	defer rows.Close()

	var products []db.Product
	var prodIDs []int64
	for rows.Next() {
		var (
			p          db.Product
			supplierID sql.NullInt64
			maxCost    sql.NullFloat64
			priceRef   sql.NullFloat64
			goneSince  sql.NullString
		)
		if err := rows.Scan(
			&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &supplierID, &p.UpstreamSKU,
			&p.DeliveryMethod,
			&p.MarginGuard, &p.MinProfitCNY, &maxCost, &p.AutoDownshelfOnOOS,
			&p.OOSStrategy, &p.OOSHikePriceCNY, &priceRef, &p.OOSStreak,
			&p.CostDropGuardPct, &p.RefundBreakerRate,
			&p.UpstreamGoneStreak, &goneSince,
			&p.WarrantyType, &p.SupplierParamsJSON,
		); err != nil {
			return nil, fmt.Errorf("scan product: %w", err)
		}
		if goneSince.Valid {
			if t, pErr := db.ParseUTCTime(goneSince.String); pErr == nil {
				p.UpstreamGoneSince = &t
			}
		}
		if supplierID.Valid {
			v := supplierID.Int64
			p.SupplierID = &v
		}
		if maxCost.Valid {
			v := maxCost.Float64
			p.MaxCostCNY = &v
		}
		if priceRef.Valid {
			v := priceRef.Float64
			p.PriceRefCostCNY = &v
		}
		products = append(products, p)
		prodIDs = append(prodIDs, p.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	bindingsByProduct, err := w.Store.ListProductSupplierBindingsBatch(ctx, prodIDs)
	if err != nil {
		return nil, fmt.Errorf("load product_supplier_bindings: %w", err)
	}

	report := &RunReport{ProbeOnly: runOpts.ProbeOnly, Results: make([]ProductProbeResult, 0, len(products))}
	supCache := make(map[int64]*db.Supplier, 4)
	adapterCache := make(map[int64]types.SupplierAdapter, 4)
	supBalCache := make(map[int64]watchdogBalanceCheck, 4)

	for _, prod := range products {
		allBindings := bindingsByProduct[prod.ID]
		if len(allBindings) > 1 {
			probe, ok := w.probeMultiSourceProduct(
				ctx, prod, allBindings, runOpts,
				globalStrategy, globalHikePrice, followMaxRatio, oosConfirmCount, cooldownDays,
				supCache, adapterCache, supBalCache, report,
			)
			if ok {
				report.Results = append(report.Results, probe)
			}
			continue
		}

		// Single-binding or legacy 1:1 path (preserves exact single-binding behavior).
		var singleBinding *db.ProductSupplierBinding
		supIDPtr := prod.SupplierID
		upSKU := strings.TrimSpace(prod.UpstreamSKU)
		if len(allBindings) == 1 {
			b := allBindings[0]
			if !b.Enabled || !b.Verified {
				continue
			}
			canonWT, canonDM := db.ResolveProductCanonicalSpec(&prod, allBindings)
			normWT, wtOK := db.NormalizeWarrantyTier(b.WarrantyTier)
			normDM := db.NormalizeDeliveryMethod(b.DeliveryMethod)
			if !wtOK || normWT != canonWT || normDM == "" || normDM != canonDM {
				continue
			}
			singleBinding = &b
			supIDPtr = &b.SupplierID
			upSKU = strings.TrimSpace(b.UpstreamSKU)
		}
		if supIDPtr == nil || upSKU == "" {
			continue
		}
		sup, cached := supCache[*supIDPtr]
		if !cached {
			var sErr error
			sup, sErr = w.loadSupplier(ctx, *supIDPtr)
			if sErr == nil {
				supCache[*supIDPtr] = sup
			}
		}
		if sup == nil || !sup.Enabled {
			continue
		}
		adapter, err := suppliers.BuildAdapter(sup, w.SupplierOpts...)
		if err != nil || !adapter.Capabilities().PriceLookup {
			continue
		}

		effectiveStrategy := resolveOOSStrategy(prod, globalStrategy)
		effSell := w.effectiveSellPrice(ctx, prod.ID, prod.DefaultPriceCNY)
		hadOnline := w.hasOnlineBoundItem(ctx, prod.ID)

		report.Checked++
		probe := ProductProbeResult{
			ProductID:       prod.ID,
			SKUCode:         prod.SKUCode,
			ProductName:     prod.Name,
			SupplierName:    sup.Name,
			UpstreamSKU:     upSKU,
			DefaultPriceCNY: effSell,
			OOSStrategy:     effectiveStrategy,
			OK:              true,
		}

		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)
		up, err := adapter.GetProduct(ctx, upSKU)
		if err != nil {
			var se *types.SupplierError
			if errors.As(err, &se) && se.Code == "not_found" {
				zero := 0
				f := false
				probe.OK = false
				probe.UpstreamState = UpstreamStateGone
				probe.InStock = &f
				probe.UpstreamStock = &zero
				probe.AlertReason = "not_found"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游商品不存在或已下架 (HTTP 404)", prod.Name, prod.SKUCode)
				_, _ = w.Store.DB.ExecContext(ctx, `
					UPDATE products SET upstream_stock = 0, upstream_checked_at = ?, updated_at = ? WHERE id = ?
				`, nowStr, nowStr, prod.ID)
				if singleBinding != nil {
					_ = w.Store.UpdateProductSupplierBindingProbe(ctx, singleBinding.ID, nil, &zero, nowUTC, probe.AlertMessage, nil)
				}
			} else {
				probe.OK = false
				probe.UpstreamState = UpstreamStateUnknown
				probe.AlertReason = "lookup_failed"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游巡检失败: %v", prod.Name, prod.SKUCode, err)
				_, _ = w.Store.DB.ExecContext(ctx, `
					UPDATE products SET upstream_checked_at = ?, updated_at = ? WHERE id = ?
				`, nowStr, nowStr, prod.ID)
				if singleBinding != nil {
					_ = w.Store.UpdateProductSupplierBindingProbe(ctx, singleBinding.ID, nil, nil, nowUTC, probe.AlertMessage, nil)
				}
			}
		} else if up != nil {
			probe.UpstreamStock = up.Stock
			probe.UpstreamCost = up.PriceCNY
			var stockVal any = nil
			var bindStock *int
			if up.Stock != nil {
				stockVal = *up.Stock
				sv := *up.Stock
				bindStock = &sv
			} else if up.InStock != nil && !*up.InStock {
				zero := 0
				probe.UpstreamStock = &zero
				stockVal = 0
				bindStock = &zero
			}
			var costVal any = nil
			var bindCost *float64
			if up.PriceCNY != nil {
				costVal = *up.PriceCNY
				cv := *up.PriceCNY
				bindCost = &cv
			}
			_, _ = w.Store.DB.ExecContext(ctx, `
				UPDATE products
				SET upstream_stock = ?, upstream_cost_cny = ?, upstream_checked_at = ?, updated_at = ?
				WHERE id = ?
			`, stockVal, costVal, nowStr, nowStr, prod.ID)

			// Evaluate OOS / cost breach rules
			isOOS := (up.InStock != nil && !*up.InStock) || (up.Stock != nil && *up.Stock <= 0)
			inStockVal := !isOOS
			probe.InStock = &inStockVal
			if isOOS {
				probe.UpstreamState = UpstreamStateOOS
			} else {
				probe.UpstreamState = UpstreamStateHealthy
			}
			switch {
			case isOOS:
				probe.OK = false
				probe.AlertReason = "out_of_stock"
				stockDesc := "0"
				if up.Stock != nil {
					stockDesc = fmt.Sprintf("%d", *up.Stock)
				}
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游断货 (stock=%s)", prod.Name, prod.SKUCode, stockDesc)
			case up.PriceCNY != nil && *up.PriceCNY >= 0 && prod.PriceRefCostCNY != nil && *prod.PriceRefCostCNY > 0 && prod.CostDropGuardPct > 0 &&
				((*prod.PriceRefCostCNY-*up.PriceCNY)/(*prod.PriceRefCostCNY))*100.0 > prod.CostDropGuardPct+1e-9:
				dropPct := ((*prod.PriceRefCostCNY - *up.PriceCNY) / (*prod.PriceRefCostCNY)) * 100.0
				probe.OK = false
				probe.AlertReason = "cost_drop_anomaly"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游成本异常暴跌 %.1f%%（基准 ¥%.2f → ¥%.2f，阈值 %.0f%%），疑似错价或黑卡批次已拦截",
					prod.Name, prod.SKUCode, dropPct, *prod.PriceRefCostCNY, *up.PriceCNY, prod.CostDropGuardPct)
				report.CostDropBlocked++
			case up.PriceCNY != nil && prod.MaxCostCNY != nil && *up.PriceCNY > *prod.MaxCostCNY+1e-9:
				probe.OK = false
				probe.AlertReason = "max_cost_breached"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游成本 ¥%.2f 超过成本上限 ¥%.2f", prod.Name, prod.SKUCode, *up.PriceCNY, *prod.MaxCostCNY)
			case up.PriceCNY != nil && prod.MarginGuard:
				if effSell > 0 && *up.PriceCNY > effSell-prod.MinProfitCNY+1e-9 {
					probe.OK = false
					probe.AlertReason = "min_profit_breached"
					probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游成本 ¥%.2f 击穿毛利底线（售价 ¥%.2f，最低毛利 ¥%.2f）",
						prod.Name, prod.SKUCode, *up.PriceCNY, effSell, prod.MinProfitCNY)
				}
			}
			if singleBinding != nil {
				_ = w.Store.UpdateProductSupplierBindingProbe(ctx, singleBinding.ID, bindCost, bindStock, nowUTC, probe.AlertMessage, nil)
			}
		}

		// Reset OOS streak whenever upstream probe is healthy.
		if probe.OK && prod.OOSStreak > 0 {
			_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
		}

		// Track upstream absence ONLY when SKU is truly gone (404 / delisted / missing from catalog).
		// Temporary OOS (SKU still exists with stock=0) and healthy probes MUST reset the streak;
		// network/API errors (UpstreamStateUnknown) leave it untouched.
		switch probe.UpstreamState {
		case UpstreamStateGone:
			if w.countAvailableLocalCards(ctx, prod.ID) > 0 {
				ResetUpstreamGone(ctx, w.Store, prod.ID)
			} else {
				RecordUpstreamGone(ctx, w.Store, prod.ID, db.NowUTC())
			}
		case UpstreamStateOOS, UpstreamStateHealthy:
			if prod.UpstreamGoneStreak > 0 || prod.UpstreamGoneSince != nil {
				ResetUpstreamGone(ctx, w.Store, prod.ID)
			}
		}

		// Baseline price_ref_cost_cny on healthy probes when not yet set (allowed even in ProbeOnly).
		if probe.OK && up != nil && up.PriceCNY != nil && *up.PriceCNY > 0 && prod.PriceRefCostCNY == nil {
			_, _ = w.Store.DB.ExecContext(ctx, `
				UPDATE products SET price_ref_cost_cny = ? WHERE id = ? AND price_ref_cost_cny IS NULL
			`, *up.PriceCNY, prod.ID)
		}

		if !probe.OK {
			report.Alerted++
			if !runOpts.ProbeOnly {
				isOOSReason := probe.AlertReason == "out_of_stock" || probe.AlertReason == "not_found"
				isCostReason := probe.AlertReason == "max_cost_breached" || probe.AlertReason == "min_profit_breached"
				isCostDropReason := probe.AlertReason == "cost_drop_anomaly"

				if isOOSReason {
					// If local unexpired cards are available, keep selling from local stock instead of 999 hike / downshelf,
					// reset OOS streak, and restore any items that were previously OOS-protected / OOS-downshelved.
					localCards := w.countAvailableLocalCards(ctx, prod.ID)
					if localCards > 0 {
						if prod.OOSStreak > 0 {
							_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
						}
						w.runRecovery(ctx, prod, &probe, report)
						if probe.PriceRestoredCount > 0 || probe.RelistedCount > 0 {
							probe.AlertMessage = fmt.Sprintf("%s（本地卡密余 %d 张，继续使用卡密发货，已恢复原价）", probe.AlertMessage, localCards)
						} else {
							probe.AlertMessage = fmt.Sprintf("%s（本地卡密余 %d 张，继续使用卡密发货）", probe.AlertMessage, localCards)
						}
						md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s\n- 自动下架闲鱼商品数：%d\n- 缺货涨价保权重商品数：%d",
							prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage, probe.DownshelfCount, probe.PriceProtectedCount)
						w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
					} else {
						// Debounce transient upstream OOS flaps: require consecutive confirmations before 999 hike/downshelf.
						newStreak := prod.OOSStreak + 1
						_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = ? WHERE id = ?`, newStreak, prod.ID)
						if newStreak < oosConfirmCount {
							probe.Debounced = true
							probe.AlertMessage = fmt.Sprintf("%s（断货防抖第 %d/%d 次，暂不触发改价/下架）", probe.AlertMessage, newStreak, oosConfirmCount)
							report.Results = append(report.Results, probe)
							continue
						}

						// Permanent 404 with auto_downshelf_on_oos falls back to downshelf even under price_hike.
						shouldDownshelf := effectiveStrategy == "downshelf" ||
							(effectiveStrategy == "price_hike" && probe.AlertReason == "not_found" && prod.AutoDownshelfOnOOS)

						if effectiveStrategy == "price_hike" && !shouldDownshelf && w.RepriceFn != nil {
							items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
							if qErr == nil {
								for i := range items {
									item := items[i]
									if item.OOSProtected {
										continue
									}
									hikePrice := computeHikePrice(item.PriceCNY, prod.OOSHikePriceCNY, globalHikePrice)
									if rpErr := w.RepriceFn(ctx, &item, hikePrice); rpErr == nil {
										nowProtect := db.FormatUTCTime(db.NowUTC())
										_, _ = w.Store.DB.ExecContext(ctx, `
											UPDATE platform_items
											SET price_cny = ?, oos_protected = 1, pre_oos_price_cny = ?, oos_protected_at = ?, updated_at = ?
											WHERE id = ?
										`, hikePrice, item.PriceCNY, nowProtect, nowProtect, item.ID)
										probe.PriceProtectedCount++
										report.PriceProtected++
									}
								}
							}
						} else if shouldDownshelf && w.DownshelfFn != nil {
							items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
							if qErr == nil {
								for i := range items {
									item := items[i]
									if dsErr := w.DownshelfFn(ctx, &item); dsErr == nil {
										probe.DownshelfCount++
										report.Downshelved++
										nowDown := db.FormatUTCTime(db.NowUTC())
										_, _ = w.Store.DB.ExecContext(ctx, `
											UPDATE platform_items
											SET status = 'offline', oos_downshelved = 1, oos_downshelved_at = ?, updated_at = ?
											WHERE id = ?
										`, nowDown, nowDown, item.ID)
									}
								}
							}
						}
						md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s\n- 自动下架闲鱼商品数：%d\n- 缺货涨价保权重商品数：%d",
							prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage, probe.DownshelfCount, probe.PriceProtectedCount)
						w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
					}
				} else if isCostDropReason {
					if prod.OOSStreak > 0 {
						_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
					}
					md := fmt.Sprintf("**上游成本异常暴跌拦截**\n- SKU：`%s` (%s)\n- 原因：%s\n- 处理：已保留原基准成本与售价，请人工核实是否错价或异常货源",
						prod.SKUCode, prod.Name, probe.AlertMessage)
					w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "上游成本暴跌拦截", md)
				} else if isCostReason {
					if prod.OOSStreak > 0 {
						_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
					}
					if (effectiveStrategy == "price_hike" || effectiveStrategy == "downshelf") && up != nil && up.PriceCNY != nil && *up.PriceCNY > 0 {
						newCost := *up.PriceCNY
						newPrice, ratio, newMaxCost, ok, reason := computeFollowPrice(
							effSell, newCost, prod.MinProfitCNY,
							prod.PriceRefCostCNY, prod.MaxCostCNY, followMaxRatio,
						)
						if ok {
							nowFollow := db.FormatUTCTime(db.NowUTC())
							if prod.DefaultPriceCNY > 0 {
								if newMaxCost != nil {
									_, _ = w.Store.DB.ExecContext(ctx, `
										UPDATE products
										SET default_price_cny = ?, max_cost_cny = ?, price_ref_cost_cny = ?, updated_at = ?
										WHERE id = ?
									`, newPrice, *newMaxCost, newCost, nowFollow, prod.ID)
								} else {
									_, _ = w.Store.DB.ExecContext(ctx, `
										UPDATE products
										SET default_price_cny = ?, price_ref_cost_cny = ?, updated_at = ?
										WHERE id = ?
									`, newPrice, newCost, nowFollow, prod.ID)
								}
							} else {
								if newMaxCost != nil {
									_, _ = w.Store.DB.ExecContext(ctx, `
										UPDATE products
										SET max_cost_cny = ?, price_ref_cost_cny = ?, updated_at = ?
										WHERE id = ?
									`, *newMaxCost, newCost, nowFollow, prod.ID)
								} else {
									_, _ = w.Store.DB.ExecContext(ctx, `
										UPDATE products
										SET price_ref_cost_cny = ?, updated_at = ?
										WHERE id = ?
									`, newCost, nowFollow, prod.ID)
								}
							}

							if w.RepriceFn != nil {
								nowUTC := db.NowUTC()
								items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
								if qErr == nil {
									for i := range items {
										item := items[i]
										basePrice := item.PriceCNY
										wasProtected := item.OOSProtected && item.PreOOSPriceCNY != nil && *item.PreOOSPriceCNY > 0
										if wasProtected {
											basePrice = *item.PreOOSPriceCNY
										}
										// 7-day core edit cooldown lock: skip non-emergency repricing; allow bypass ONLY when cost breaches profit floor.
										isEmergencyLoss := basePrice-prod.MinProfitCNY < newCost-1e-9
										if !isEmergencyLoss && cooldownDays > 0 && item.LastCoreEditAt != nil && nowUTC.Sub(*item.LastCoreEditAt) < time.Duration(cooldownDays)*24*time.Hour {
											probe.CooldownSkippedCount++
											continue
										}
										itemNew := roundPriceUp(math.Max(basePrice*ratio, newCost+prod.MinProfitCNY))
										if rpErr := w.RepriceFn(ctx, &item, itemNew); rpErr == nil {
											nowItem := db.FormatUTCTime(db.NowUTC())
											if wasProtected {
												_, _ = w.Store.DB.ExecContext(ctx, `
													UPDATE platform_items
													SET price_cny = ?, oos_protected = 0, pre_oos_price_cny = NULL, oos_protected_at = NULL, last_core_edit_at = ?, updated_at = ?
													WHERE id = ?
												`, itemNew, nowItem, nowItem, item.ID)
											} else {
												_, _ = w.Store.DB.ExecContext(ctx, `
													UPDATE platform_items SET price_cny = ?, last_core_edit_at = ?, updated_at = ? WHERE id = ?
												`, itemNew, nowItem, nowItem, item.ID)
											}
											probe.PriceFollowedCount++
											report.PriceFollowed++
										}
									}
								}
							}

							fp := newPrice
							probe.FollowPriceCNY = &fp
							probe.FollowRatio = ratio
							probe.DefaultPriceCNY = newPrice
							probe.AlertMessage = fmt.Sprintf("%s → 已按进货价涨幅自动跟价至 ¥%.2f", probe.AlertMessage, newPrice)
							if probe.CooldownSkippedCount > 0 {
								probe.AlertMessage = fmt.Sprintf("%s（%d 个商品处于 %d 天改价冷却期内已跳过）", probe.AlertMessage, probe.CooldownSkippedCount, cooldownDays)
							}
							oldCostStr := "基准"
							if prod.PriceRefCostCNY != nil && *prod.PriceRefCostCNY > 0 {
								oldCostStr = fmt.Sprintf("¥%.2f", *prod.PriceRefCostCNY)
							} else if prod.MaxCostCNY != nil && *prod.MaxCostCNY > 0 {
								oldCostStr = fmt.Sprintf("¥%.2f", *prod.MaxCostCNY)
							}
							md := fmt.Sprintf("**成本上涨自动跟价**\n- SKU：`%s` (%s)\n- 进货价：%s → ¥%.2f\n- 售价：¥%.2f → ¥%.2f（涨幅 +%.1f%%）\n- 同步改价在售商品数：%d\n- 冷却期跳过商品数：%d",
								prod.SKUCode, prod.Name, oldCostStr, newCost, effSell, newPrice, (ratio-1)*100, probe.PriceFollowedCount, probe.CooldownSkippedCount)
							w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "成本上涨自动跟价", md)
						} else {
							if reason != "" {
								probe.AlertMessage = fmt.Sprintf("%s（%s）", probe.AlertMessage, reason)
							}
							md := fmt.Sprintf("**上游成本异常告警（未自动改价）**\n- SKU：`%s` (%s)\n- 原因：%s",
								prod.SKUCode, prod.Name, probe.AlertMessage)
							w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
						}
					} else {
						md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s",
							prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage)
						w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
					}
				} else {
					// lookup_failed
					md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s",
						prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage)
					w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
				}
			}
		} else if !runOpts.ProbeOnly {
			// Upstream back in stock & cost healthy: auto-restore OOS price-protected items and re-shelve watchdog-downshelved items.
			w.runRecovery(ctx, prod, &probe, report)
		}

		report.Results = append(report.Results, probe)
	}

	// Check 7-day rolling refund-rate circuit breakers across ALL active products & channels.
	w.checkRefundRateBreakers(ctx, runOpts, refundMinOrders, report)

	// Requirement 1: Clean up debounced orphan supplier rules (>=3 consecutive gone & >=24h, zero bindings).
	if !runOpts.ProbeOnly {
		if cRep, cErr := CleanOrphanSupplierRules(ctx, w.Store, OrphanCleanupOptions{
			NotifyInternalFn: w.NotifyInternalFn,
		}); cErr == nil && cRep != nil {
			report.ArchivedCount = cRep.Archived
			report.DeletedCount = cRep.Deleted
		}
	}

	return report, nil
}

func (w *Watchdog) runRecovery(ctx context.Context, prod db.Product, probe *ProductProbeResult, report *RunReport) {
	if w.RepriceFn != nil {
		protectedItems, qErr := w.loadOOSProtectedOnlineItems(ctx, prod.ID)
		if qErr == nil {
			for i := range protectedItems {
				item := protectedItems[i]
				if item.PreOOSPriceCNY == nil || *item.PreOOSPriceCNY <= 0 {
					continue
				}
				origPrice := *item.PreOOSPriceCNY
				if rpErr := w.RepriceFn(ctx, &item, origPrice); rpErr == nil {
					nowRestore := db.FormatUTCTime(db.NowUTC())
					_, _ = w.Store.DB.ExecContext(ctx, `
						UPDATE platform_items
						SET price_cny = ?, oos_protected = 0, pre_oos_price_cny = NULL, oos_protected_at = NULL, updated_at = ?
						WHERE id = ?
					`, origPrice, nowRestore, item.ID)
					probe.PriceRestoredCount++
					report.PriceRestored++
				}
			}
		}
		if probe.PriceRestoredCount > 0 {
			md := fmt.Sprintf("**库存可用自动恢复原价**\n- SKU：`%s` (%s)\n- 恢复原价闲鱼商品数：%d",
				prod.SKUCode, prod.Name, probe.PriceRestoredCount)
			w.emitScopedAlert(ctx, prod.ID, true, "watchdog_restored", "库存可用自动恢复原价", md)
		}
	}
	if w.ShelveFn != nil {
		downshelvedItems, qErr := w.loadOOSDownshelvedItems(ctx, prod.ID)
		if qErr == nil {
			for i := range downshelvedItems {
				item := downshelvedItems[i]
				if shErr := w.ShelveFn(ctx, &item); shErr == nil {
					nowRelist := db.FormatUTCTime(db.NowUTC())
					_, _ = w.Store.DB.ExecContext(ctx, `
						UPDATE platform_items
						SET status = 'online', oos_downshelved = 0, oos_downshelved_at = NULL, updated_at = ?
						WHERE id = ?
					`, nowRelist, item.ID)
					probe.RelistedCount++
					report.Relisted++
				}
			}
		}
		if probe.RelistedCount > 0 {
			md := fmt.Sprintf("**库存可用自动重新上架**\n- SKU：`%s` (%s)\n- 重新上架闲鱼商品数：%d",
				prod.SKUCode, prod.Name, probe.RelistedCount)
			w.emitScopedAlert(ctx, prod.ID, true, "watchdog_restored", "库存可用自动重新上架", md)
		}
	}
}

func resolveOOSStrategy(prod db.Product, globalStrategy string) string {
	if s := strings.ToLower(strings.TrimSpace(prod.OOSStrategy)); s != "" {
		return s
	}
	if prod.AutoDownshelfOnOOS {
		return "downshelf"
	}
	if s := strings.ToLower(strings.TrimSpace(globalStrategy)); s != "" {
		return s
	}
	return "alert_only"
}

func computeHikePrice(currentPrice, prodHikePrice, globalHikePrice float64) float64 {
	if prodHikePrice > currentPrice {
		return prodHikePrice
	}
	if globalHikePrice > currentPrice {
		return globalHikePrice
	}
	return math.Max(math.Round(currentPrice*5), currentPrice+90)
}

// roundPriceUp rounds price p up to the nearest value ending in .9 that is >= p.
func roundPriceUp(p float64) float64 {
	if p <= 0 {
		return 0.9
	}
	return math.Round((math.Ceil(p-0.9-1e-9)+0.9)*10) / 10
}

// computeFollowPrice scales selling price proportionally to the upstream cost rise,
// ensuring at least newCost+minProfit, rounding up to .9, and capping at maxRatio.
func computeFollowPrice(defaultPrice, newCost, minProfit float64, refCost, maxCost *float64, maxRatio float64) (newPrice, ratio float64, newMaxCost *float64, ok bool, reason string) {
	if defaultPrice <= 0 || newCost <= 0 {
		return 0, 0, nil, false, "售价或成本无效"
	}
	if maxRatio <= 1.0 {
		maxRatio = 1.6
	}

	var ref float64
	if refCost != nil && *refCost > 0 {
		ref = *refCost
	} else {
		var candidates []float64
		if maxCost != nil && *maxCost > 0 {
			candidates = append(candidates, *maxCost)
		}
		if defaultPrice-minProfit > 0 {
			candidates = append(candidates, defaultPrice-minProfit)
		}
		if len(candidates) > 0 {
			ref = candidates[0]
			for _, c := range candidates[1:] {
				if c < ref {
					ref = c
				}
			}
		} else {
			ref = newCost
		}
	}

	raw := defaultPrice * newCost / ref
	if floor := newCost + minProfit; floor > raw {
		raw = floor
	}
	newPrice = roundPriceUp(raw)
	ratio = newPrice / defaultPrice
	if ratio <= 1.0001 {
		return 0, ratio, nil, false, "无需调价"
	}
	if ratio > maxRatio+1e-9 {
		return 0, ratio, nil, false, fmt.Sprintf("涨幅 %.1f%% 超过自动跟价上限 %.0f%%，请人工确认", (ratio-1)*100, (maxRatio-1)*100)
	}
	if maxCost != nil && *maxCost > 0 {
		mc := suppliers.Round2(math.Max(*maxCost*ratio, newCost))
		newMaxCost = &mc
	}
	return newPrice, ratio, newMaxCost, true, ""
}

func (w *Watchdog) loadSupplier(ctx context.Context, id int64) (*db.Supplier, error) {
	var s db.Supplier
	err := w.Store.Reader().QueryRowContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled
		FROM suppliers WHERE id = ?
	`, id).Scan(&s.ID, &s.Name, &s.Adapter, &s.BaseURL, &s.APIKey, &s.ConfigJSON, &s.Enabled)
	if err != nil {
		return nil, err
	}
	if s.APIKey, err = w.Store.OpenSecret(s.APIKey); err != nil {
		return nil, err
	}
	if s.ConfigJSON, err = w.Store.OpenSupplierConfig(s.ConfigJSON); err != nil {
		return nil, err
	}
	return &s, nil
}

// effectiveSellPrice returns the lowest active Xianyu listing price bound to prodID
// (using pre_oos_price_cny for OOS-protected listings), falling back to fallback when none exist.
func (w *Watchdog) effectiveSellPrice(ctx context.Context, prodID int64, fallback float64) float64 {
	var minPrice sql.NullFloat64
	err := w.Store.Reader().QueryRowContext(ctx, `
		SELECT MIN(CASE WHEN COALESCE(oos_protected, 0) = 1 AND COALESCE(pre_oos_price_cny, 0) > 0 THEN pre_oos_price_cny ELSE price_cny END)
		FROM platform_items
		WHERE product_id = ? AND LOWER(status) = 'online' AND price_cny > 0
	`, prodID).Scan(&minPrice)
	if err == nil && minPrice.Valid && minPrice.Float64 > 0 {
		return minPrice.Float64
	}
	return fallback
}

func (w *Watchdog) loadOnlineBoundItems(ctx context.Context, productID int64) ([]db.PlatformItem, error) {
	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT id, account_id, product_id, item_id, title, price_cny, quantity, status,
		       COALESCE(oos_protected, 0), pre_oos_price_cny, last_core_edit_at
		FROM platform_items
		WHERE product_id = ? AND LOWER(status) = 'online'
		ORDER BY id ASC
	`, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []db.PlatformItem
	for rows.Next() {
		var (
			it           db.PlatformItem
			prodID       sql.NullInt64
			preOOSPrice  sql.NullFloat64
			lastCoreEdit sql.NullString
		)
		if err := rows.Scan(
			&it.ID, &it.AccountID, &prodID, &it.ItemID, &it.Title, &it.PriceCNY, &it.Quantity, &it.Status,
			&it.OOSProtected, &preOOSPrice, &lastCoreEdit,
		); err != nil {
			return nil, err
		}
		if prodID.Valid {
			v := prodID.Int64
			it.ProductID = &v
		}
		if preOOSPrice.Valid {
			v := preOOSPrice.Float64
			it.PreOOSPriceCNY = &v
		}
		if lastCoreEdit.Valid && strings.TrimSpace(lastCoreEdit.String) != "" {
			if t, pErr := db.ParseUTCTime(lastCoreEdit.String); pErr == nil {
				it.LastCoreEditAt = &t
			}
		}
		if strings.EqualFold(it.Status, "online") {
			items = append(items, it)
		}
	}
	return items, rows.Err()
}

// checkRefundRateBreakers evaluates rolling 7-day refund rates across ALL channels for every active SKU.
// When orders >= minOrders and refundRate >= product.refund_breaker_rate (default 0.20), it shelves bound
// online Xianyu listings WITHOUT setting oos_downshelved=1 so restock jobs never auto-relist them.
func (w *Watchdog) checkRefundRateBreakers(ctx context.Context, runOpts RunOptions, minOrders int, report *RunReport) {
	if minOrders <= 0 {
		minOrders = 3
	}
	cutoff7d := db.FormatUTCTime(db.NowUTC().Add(-7 * 24 * time.Hour))
	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT p.id, p.sku_code, p.name, COALESCE(p.refund_breaker_rate, 0.20),
		       COUNT(o.id) AS total_orders,
		       SUM(CASE WHEN LOWER(o.status) IN ('refunding', 'refunded', '退款中', '已退款') THEN 1 ELSE 0 END) AS refund_orders
		FROM products p
		JOIN orders o ON o.product_id = p.id
		WHERE p.active = 1
		  AND o.is_history = 0
		  AND LOWER(COALESCE(o.status, '')) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
		  AND COALESCE(o.paid_at, o.order_created_at, o.created_at) >= ?
		GROUP BY p.id, p.sku_code, p.name, p.refund_breaker_rate
		HAVING COUNT(o.id) >= ?
	`, cutoff7d, minOrders)
	if err != nil {
		return
	}
	defer rows.Close()

	type breakerRow struct {
		prodID       int64
		skuCode      string
		name         string
		threshold    float64
		totalOrders  int
		refundOrders int
	}
	var candidates []breakerRow
	for rows.Next() {
		var r breakerRow
		if rows.Scan(&r.prodID, &r.skuCode, &r.name, &r.threshold, &r.totalOrders, &r.refundOrders) == nil {
			if r.threshold <= 0 {
				r.threshold = 0.20
			}
			candidates = append(candidates, r)
		}
	}

	for _, c := range candidates {
		rate := float64(c.refundOrders) / float64(c.totalOrders)
		if rate < c.threshold-1e-9 {
			continue
		}
		rateCopy := math.Round(rate*10000) / 100
		probeIdx := -1
		for i := range report.Results {
			if report.Results[i].ProductID == c.prodID {
				probeIdx = i
				break
			}
		}
		if probeIdx >= 0 {
			report.Results[probeIdx].RefundRate7d = &rateCopy
			report.Results[probeIdx].RefundOrders7d = c.refundOrders
		}

		items, _ := w.loadOnlineBoundItems(ctx, c.prodID)
		if len(items) == 0 && runOpts.ProbeOnly {
			continue
		}
		msg := fmt.Sprintf("商品 %s (%s) 近 7 天全渠道退款率 %.1f%%（%d/%d），达到熔断阈值 %.0f%%",
			c.name, c.skuCode, rateCopy, c.refundOrders, c.totalOrders, c.threshold*100)

		if probeIdx >= 0 {
			report.Results[probeIdx].OK = false
			report.Results[probeIdx].AlertReason = "refund_rate_breaker"
			report.Results[probeIdx].AlertMessage = msg
		} else {
			report.Results = append(report.Results, ProductProbeResult{
				ProductID:      c.prodID,
				SKUCode:        c.skuCode,
				ProductName:    c.name,
				OK:             false,
				AlertReason:    "refund_rate_breaker",
				AlertMessage:   msg,
				RefundRate7d:   &rateCopy,
				RefundOrders7d: c.refundOrders,
			})
		}
		report.RefundBroken++
		report.Alerted++

		if runOpts.ProbeOnly || len(items) == 0 {
			continue
		}

		downshelved := 0
		if w.DownshelfFn != nil {
			for i := range items {
				item := items[i]
				if dsErr := w.DownshelfFn(ctx, &item); dsErr == nil {
					nowDown := db.FormatUTCTime(db.NowUTC())
					// Deliberately keep oos_downshelved = 0 so restock recovery never re-shelves a refund-broken SKU.
					_, _ = w.Store.DB.ExecContext(ctx, `
						UPDATE platform_items
						SET status = 'offline', oos_downshelved = 0, oos_downshelved_at = NULL, updated_at = ?
						WHERE id = ?
					`, nowDown, item.ID)
					downshelved++
					report.Downshelved++
				}
			}
		}
		if w.NotifyFn != nil {
			md := fmt.Sprintf("**高退款率自动熔断停售**\n- SKU：`%s` (%s)\n- 近 7 天：%d / %d 单退款（**%.1f%%**，阈值 %.0f%%）\n- 已自动下架闲鱼商品数：%d\n- 说明：未标记为缺货下架，补货不会自动重上架，请核查货源质量后再恢复",
				c.skuCode, c.name, c.refundOrders, c.totalOrders, rateCopy, c.threshold*100, downshelved)
			_ = w.NotifyFn(ctx, "watchdog_alert", "高退款率自动熔断", md)
		}
	}
}

func (w *Watchdog) loadOOSProtectedOnlineItems(ctx context.Context, productID int64) ([]db.PlatformItem, error) {
	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT id, account_id, product_id, item_id, title, price_cny, quantity, status,
		       COALESCE(oos_protected, 0), pre_oos_price_cny
		FROM platform_items
		WHERE product_id = ?
		  AND LOWER(status) = 'online'
		  AND COALESCE(oos_protected, 0) = 1
		  AND pre_oos_price_cny IS NOT NULL
		  AND pre_oos_price_cny > 0
		ORDER BY id ASC
	`, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []db.PlatformItem
	for rows.Next() {
		var (
			it          db.PlatformItem
			prodID      sql.NullInt64
			preOOSPrice sql.NullFloat64
		)
		if err := rows.Scan(
			&it.ID, &it.AccountID, &prodID, &it.ItemID, &it.Title, &it.PriceCNY, &it.Quantity, &it.Status,
			&it.OOSProtected, &preOOSPrice,
		); err != nil {
			return nil, err
		}
		if prodID.Valid {
			v := prodID.Int64
			it.ProductID = &v
		}
		if preOOSPrice.Valid {
			v := preOOSPrice.Float64
			it.PreOOSPriceCNY = &v
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (w *Watchdog) loadOOSDownshelvedItems(ctx context.Context, productID int64) ([]db.PlatformItem, error) {
	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT id, account_id, product_id, item_id, title, price_cny, quantity, status,
		       COALESCE(oos_protected, 0), pre_oos_price_cny
		FROM platform_items
		WHERE product_id = ?
		  AND COALESCE(oos_downshelved, 0) = 1
		ORDER BY id ASC
	`, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []db.PlatformItem
	for rows.Next() {
		var (
			it          db.PlatformItem
			prodID      sql.NullInt64
			preOOSPrice sql.NullFloat64
		)
		if err := rows.Scan(
			&it.ID, &it.AccountID, &prodID, &it.ItemID, &it.Title, &it.PriceCNY, &it.Quantity, &it.Status,
			&it.OOSProtected, &preOOSPrice,
		); err != nil {
			return nil, err
		}
		if prodID.Valid {
			v := prodID.Int64
			it.ProductID = &v
		}
		if preOOSPrice.Valid {
			v := preOOSPrice.Float64
			it.PreOOSPriceCNY = &v
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (w *Watchdog) countAvailableLocalCards(ctx context.Context, productID int64) int {
	if w == nil || w.Store == nil || productID <= 0 {
		return 0
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	var cnt int
	_ = w.Store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM inventory_items
		WHERE product_id = ? AND status = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond,
		productID, nowStr,
	).Scan(&cnt)
	return cnt
}

type watchdogBalanceCheck struct {
	checked bool
	bal     *types.BalanceResult
	err     error
}

type multiBindingProbe struct {
	binding db.ProductSupplierBinding
	sup     *db.Supplier
	cost    *float64
	stock   *int
	reason  string
	msg     string
}

func (w *Watchdog) getWatchdogSupplierAndAdapter(
	ctx context.Context,
	supID int64,
	supCache map[int64]*db.Supplier,
	adapterCache map[int64]types.SupplierAdapter,
) (*db.Supplier, types.SupplierAdapter) {
	sup, cached := supCache[supID]
	if !cached {
		var sErr error
		sup, sErr = w.loadSupplier(ctx, supID)
		if sErr == nil {
			supCache[supID] = sup
		}
	}
	if sup == nil || !sup.Enabled {
		return sup, nil
	}
	adp, hasAdp := adapterCache[supID]
	if !hasAdp {
		var aErr error
		adp, aErr = suppliers.BuildAdapter(sup, w.SupplierOpts...)
		if aErr != nil {
			return sup, nil
		}
		adapterCache[supID] = adp
	}
	return sup, adp
}

func (w *Watchdog) checkWatchdogBindingBalance(
	ctx context.Context,
	sup *db.Supplier,
	adapter types.SupplierAdapter,
	up *types.UpstreamProduct,
	supBalCache map[int64]watchdogBalanceCheck,
) (ok bool, msg string) {
	if sup == nil || adapter == nil || !adapter.Capabilities().Balance {
		return true, ""
	}
	bc, cached := supBalCache[sup.ID]
	if !cached {
		bal, err := adapter.Balance(ctx)
		bc = watchdogBalanceCheck{checked: true, bal: bal, err: err}
		supBalCache[sup.ID] = bc
	}
	if bc.err != nil || bc.bal == nil || !bc.bal.OK || bc.bal.Amount == nil {
		return true, ""
	}
	bal := bc.bal
	balCurr := strings.ToUpper(strings.TrimSpace(bal.Currency))
	if balCurr == "" {
		balCurr = "CNY"
	}
	fx := 1.0
	if ga, ok := adapter.(*suppliers.GenericHTTPAdapter); ok {
		fx = ga.FXRate()
		if balCurr != "CNY" && fx <= 1.0 {
			fx = 7.1
		}
	} else if balCurr != "CNY" {
		fx = 7.1
	}

	isFreeItem := up != nil && up.Price != nil && *up.Price <= 0
	if *bal.Amount <= 0 && !isFreeItem {
		return false, fmt.Sprintf("供货商 %s 账户余额不足 (%.2f %s)", sup.Name, *bal.Amount, balCurr)
	}
	if up != nil && up.Price != nil {
		upCurr := strings.ToUpper(strings.TrimSpace(up.Currency))
		if upCurr == "" || upCurr == balCurr {
			if *bal.Amount+1e-9 < *up.Price {
				return false, fmt.Sprintf("供货商 %s 余额不足（%.2f %s < 需 %.2f %s）", sup.Name, *bal.Amount, balCurr, *up.Price, up.Currency)
			}
		} else if up.PriceCNY != nil && *up.PriceCNY > 0 {
			balCNY := suppliers.ConvertToCNY(*bal.Amount, balCurr, fx)
			if balCNY+1e-9 < *up.PriceCNY {
				return false, fmt.Sprintf("供货商 %s 余额不足（%.2f %s ≈ ¥%.2f < 需 ¥%.2f）", sup.Name, *bal.Amount, balCurr, balCNY, *up.PriceCNY)
			}
		}
	} else if up != nil && up.PriceCNY != nil && *up.PriceCNY > 0 {
		balCNY := suppliers.ConvertToCNY(*bal.Amount, balCurr, fx)
		if balCNY+1e-9 < *up.PriceCNY {
			return false, fmt.Sprintf("供货商 %s 余额不足（%.2f %s ≈ ¥%.2f < 需 ¥%.2f）", sup.Name, *bal.Amount, balCurr, balCNY, *up.PriceCNY)
		}
	}
	return true, ""
}

func sortMultiBindingProbes(list []multiBindingProbe) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.cost != nil && b.cost == nil {
			return true
		}
		if a.cost == nil && b.cost != nil {
			return false
		}
		if a.cost != nil && b.cost != nil {
			if math.Abs(*a.cost-*b.cost) > 1e-9 {
				return *a.cost < *b.cost
			}
		}
		if a.binding.Priority != b.binding.Priority {
			return a.binding.Priority < b.binding.Priority
		}
		return a.binding.ID < b.binding.ID
	})
}

func (w *Watchdog) switchActiveProductSource(
	ctx context.Context,
	prod *db.Product,
	best multiBindingProbe,
	nowStr string,
) (bool, error) {
	if prod == nil {
		return false, nil
	}
	oldSupID := int64(0)
	if prod.SupplierID != nil {
		oldSupID = *prod.SupplierID
	}
	oldSKU := strings.TrimSpace(prod.UpstreamSKU)
	newSKU := strings.TrimSpace(best.binding.UpstreamSKU)
	if oldSupID == best.binding.SupplierID && oldSKU == newSKU {
		return false, nil
	}

	params := strings.TrimSpace(best.binding.SupplierParamsJSON)
	if params == "" {
		params = "{}"
	}
	if _, err := w.Store.DB.ExecContext(ctx, `
		UPDATE products
		SET supplier_id = ?, upstream_sku = ?, supplier_params_json = ?, updated_at = ?
		WHERE id = ?
	`, best.binding.SupplierID, newSKU, params, nowStr, prod.ID); err != nil {
		return false, fmt.Errorf("switch active product source for product %d: %w", prod.ID, err)
	}

	newSupID := best.binding.SupplierID
	prod.SupplierID = &newSupID
	prod.UpstreamSKU = newSKU
	prod.SupplierParamsJSON = params

	costLabel := "未知"
	if best.cost != nil {
		costLabel = fmt.Sprintf("¥%.2f", *best.cost)
	}
	supName := fmt.Sprintf("#%d", best.binding.SupplierID)
	if best.sup != nil && best.sup.Name != "" {
		supName = best.sup.Name
	}
	detail := fmt.Sprintf("商品 %s (%s) 货源切换: supplier #%d (%s) -> %s #%d (%s, 成本 %s)",
		prod.Name, prod.SKUCode, oldSupID, oldSKU, supName, best.binding.SupplierID, newSKU, costLabel)
	if err := w.Store.LogAudit(ctx, "watchdog", "watchdog.source_switch", detail); err != nil {
		slog.Warn("log watchdog.source_switch failed", "product_id", prod.ID, "error", err)
	}
	return true, nil
}

func (w *Watchdog) probeMultiSourceProduct(
	ctx context.Context,
	prod db.Product,
	allBindings []db.ProductSupplierBinding,
	runOpts RunOptions,
	globalStrategy string,
	globalHikePrice float64,
	followMaxRatio float64,
	oosConfirmCount int,
	cooldownDays int,
	supCache map[int64]*db.Supplier,
	adapterCache map[int64]types.SupplierAdapter,
	supBalCache map[int64]watchdogBalanceCheck,
	report *RunReport,
) (ProductProbeResult, bool) {
	effectiveStrategy := resolveOOSStrategy(prod, globalStrategy)
	effSell := w.effectiveSellPrice(ctx, prod.ID, prod.DefaultPriceCNY)
	hadOnline := w.hasOnlineBoundItem(ctx, prod.ID)

	canonWT, canonDM := db.ResolveProductCanonicalSpec(&prod, allBindings)

	type eligiblePair struct {
		binding db.ProductSupplierBinding
		sup     *db.Supplier
		adp     types.SupplierAdapter
	}
	var eligible []eligiblePair
	for _, b := range allBindings {
		if !b.Enabled || !b.Verified {
			continue
		}
		cleanSKU := strings.TrimSpace(b.UpstreamSKU)
		if cleanSKU == "" {
			continue
		}
		normWT, wtOK := db.NormalizeWarrantyTier(b.WarrantyTier)
		normDM := db.NormalizeDeliveryMethod(b.DeliveryMethod)
		if !wtOK || normWT != canonWT || normDM == "" || normDM != canonDM {
			continue
		}
		sup, adp := w.getWatchdogSupplierAndAdapter(ctx, b.SupplierID, supCache, adapterCache)
		if sup == nil || !sup.Enabled || adp == nil || !adp.Capabilities().PriceLookup {
			continue
		}
		eligible = append(eligible, eligiblePair{binding: b, sup: sup, adp: adp})
	}

	probe := ProductProbeResult{
		ProductID:       prod.ID,
		SKUCode:         prod.SKUCode,
		ProductName:     prod.Name,
		UpstreamSKU:     prod.UpstreamSKU,
		DefaultPriceCNY: effSell,
		OOSStrategy:     effectiveStrategy,
		OK:              true,
	}
	if prod.SupplierID != nil {
		if sup, ok := supCache[*prod.SupplierID]; ok && sup != nil {
			probe.SupplierName = sup.Name
		}
	}

	if len(eligible) == 0 {
		report.Checked++
		report.Alerted++
		probe.OK = false
		probe.UpstreamState = UpstreamStateUnknown
		probe.AlertReason = "no_eligible_binding"
		probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 无可用的已验证同规格供货商绑定", prod.Name, prod.SKUCode)
		if !runOpts.ProbeOnly {
			md := fmt.Sprintf("**货源巡检告警**\n- SKU：`%s` (%s)\n- 原因：%s", prod.SKUCode, prod.Name, probe.AlertMessage)
			w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
		}
		return probe, true
	}

	report.Checked++
	var (
		validHealthy    []multiBindingProbe
		costBreached    []multiBindingProbe
		costDropBlocked []multiBindingProbe
		balanceEmpty    []multiBindingProbe
		oosList         []multiBindingProbe
		goneList        []multiBindingProbe
		unknownList     []multiBindingProbe
	)

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	for _, ep := range eligible {
		b := ep.binding
		sup := ep.sup
		adp := ep.adp
		upSKU := strings.TrimSpace(b.UpstreamSKU)

		up, err := adp.GetProduct(ctx, upSKU)
		if err != nil {
			var se *types.SupplierError
			if errors.As(err, &se) && se.Code == "not_found" {
				zero := 0
				msg := fmt.Sprintf("商品 %s (%s) 绑定 %s/%s 不存在或已下架 (HTTP 404)", prod.Name, prod.SKUCode, sup.Name, upSKU)
				goneList = append(goneList, multiBindingProbe{binding: b, sup: sup, stock: &zero, reason: "not_found", msg: msg})
				if uErr := w.Store.UpdateProductSupplierBindingProbe(ctx, b.ID, nil, &zero, nowUTC, msg, nil); uErr != nil {
					slog.Warn("update binding probe failed", "binding_id", b.ID, "error", uErr)
				}
			} else {
				msg := fmt.Sprintf("商品 %s (%s) 绑定 %s/%s 巡检失败: %v", prod.Name, prod.SKUCode, sup.Name, upSKU, err)
				unknownList = append(unknownList, multiBindingProbe{binding: b, sup: sup, reason: "lookup_failed", msg: msg})
				if uErr := w.Store.UpdateProductSupplierBindingProbe(ctx, b.ID, nil, nil, nowUTC, msg, nil); uErr != nil {
					slog.Warn("update binding probe failed", "binding_id", b.ID, "error", uErr)
				}
			}
			continue
		}
		if up == nil {
			msg := fmt.Sprintf("商品 %s (%s) 绑定 %s/%s 返回空数据", prod.Name, prod.SKUCode, sup.Name, upSKU)
			unknownList = append(unknownList, multiBindingProbe{binding: b, sup: sup, reason: "lookup_failed", msg: msg})
			if uErr := w.Store.UpdateProductSupplierBindingProbe(ctx, b.ID, nil, nil, nowUTC, msg, nil); uErr != nil {
				slog.Warn("update binding probe failed", "binding_id", b.ID, "error", uErr)
			}
			continue
		}

		var bindStock *int
		if up.Stock != nil {
			sv := *up.Stock
			bindStock = &sv
		} else if up.InStock != nil && !*up.InStock {
			zero := 0
			bindStock = &zero
		}
		var bindCost *float64
		if up.PriceCNY != nil {
			cv := *up.PriceCNY
			bindCost = &cv
		}

		isOOS := (up.InStock != nil && !*up.InStock) || (up.Stock != nil && *up.Stock <= 0)
		var probeErr string
		switch {
		case isOOS:
			stockDesc := "0"
			if up.Stock != nil {
				stockDesc = fmt.Sprintf("%d", *up.Stock)
			}
			probeErr = fmt.Sprintf("商品 %s (%s) 绑定 %s/%s 上游断货 (stock=%s)", prod.Name, prod.SKUCode, sup.Name, upSKU, stockDesc)
			oosList = append(oosList, multiBindingProbe{binding: b, sup: sup, cost: bindCost, stock: bindStock, reason: "out_of_stock", msg: probeErr})

		default:
			balOK, balMsg := w.checkWatchdogBindingBalance(ctx, sup, adp, up, supBalCache)
			if !balOK {
				probeErr = balMsg
				balanceEmpty = append(balanceEmpty, multiBindingProbe{binding: b, sup: sup, cost: bindCost, stock: bindStock, reason: "insufficient_balance", msg: probeErr})
			} else if up.PriceCNY != nil && *up.PriceCNY >= 0 && prod.PriceRefCostCNY != nil && *prod.PriceRefCostCNY > 0 && prod.CostDropGuardPct > 0 &&
				((*prod.PriceRefCostCNY-*up.PriceCNY)/(*prod.PriceRefCostCNY))*100.0 > prod.CostDropGuardPct+1e-9 {
				dropPct := ((*prod.PriceRefCostCNY - *up.PriceCNY) / (*prod.PriceRefCostCNY)) * 100.0
				probeErr = fmt.Sprintf("商品 %s (%s) 绑定 %s/%s 成本异常暴跌 %.1f%%（基准 ¥%.2f → ¥%.2f，阈值 %.0f%%），已拦截",
					prod.Name, prod.SKUCode, sup.Name, upSKU, dropPct, *prod.PriceRefCostCNY, *up.PriceCNY, prod.CostDropGuardPct)
				costDropBlocked = append(costDropBlocked, multiBindingProbe{binding: b, sup: sup, cost: bindCost, stock: bindStock, reason: "cost_drop_anomaly", msg: probeErr})
			} else if up.PriceCNY != nil && prod.MaxCostCNY != nil && *up.PriceCNY > *prod.MaxCostCNY+1e-9 {
				probeErr = fmt.Sprintf("商品 %s (%s) 上游成本 ¥%.2f 超过成本上限 ¥%.2f", prod.Name, prod.SKUCode, *up.PriceCNY, *prod.MaxCostCNY)
				costBreached = append(costBreached, multiBindingProbe{binding: b, sup: sup, cost: bindCost, stock: bindStock, reason: "max_cost_breached", msg: probeErr})
			} else if up.PriceCNY != nil && prod.MarginGuard && effSell > 0 && *up.PriceCNY > effSell-prod.MinProfitCNY+1e-9 {
				probeErr = fmt.Sprintf("商品 %s (%s) 上游成本 ¥%.2f 击穿毛利底线（售价 ¥%.2f，最低毛利 ¥%.2f）",
					prod.Name, prod.SKUCode, *up.PriceCNY, effSell, prod.MinProfitCNY)
				costBreached = append(costBreached, multiBindingProbe{binding: b, sup: sup, cost: bindCost, stock: bindStock, reason: "min_profit_breached", msg: probeErr})
			} else {
				validHealthy = append(validHealthy, multiBindingProbe{binding: b, sup: sup, cost: bindCost, stock: bindStock})
			}
		}

		if uErr := w.Store.UpdateProductSupplierBindingProbe(ctx, b.ID, bindCost, bindStock, nowUTC, probeErr, nil); uErr != nil {
			slog.Warn("update binding probe failed", "binding_id", b.ID, "error", uErr)
		}
	}

	sortMultiBindingProbes(validHealthy)
	sortMultiBindingProbes(costBreached)

	// 1. At least one valid healthy binding exists -> pick cheapest, switch if needed, recover OOS/streak!
	if len(validHealthy) > 0 {
		best := validHealthy[0]
		trueVal := true
		probe.OK = true
		probe.UpstreamState = UpstreamStateHealthy
		probe.InStock = &trueVal
		probe.UpstreamStock = best.stock
		probe.UpstreamCost = best.cost
		probe.SupplierName = best.sup.Name
		probe.UpstreamSKU = strings.TrimSpace(best.binding.UpstreamSKU)

		var stockVal any = nil
		if best.stock != nil {
			stockVal = *best.stock
		}
		var costVal any = nil
		if best.cost != nil {
			costVal = *best.cost
		}
		if _, uErr := w.Store.DB.ExecContext(ctx, `
			UPDATE products
			SET upstream_stock = ?, upstream_cost_cny = ?, upstream_checked_at = ?, updated_at = ?
			WHERE id = ?
		`, stockVal, costVal, nowStr, nowStr, prod.ID); uErr != nil {
			slog.Warn("update product telemetry failed", "product_id", prod.ID, "error", uErr)
		}

		oldSupName := ""
		if prod.SupplierID != nil {
			if s, ok := supCache[*prod.SupplierID]; ok && s != nil {
				oldSupName = s.Name
			}
		}
		oldSKU := strings.TrimSpace(prod.UpstreamSKU)
		switched, swErr := w.switchActiveProductSource(ctx, &prod, best, nowStr)
		if swErr != nil {
			slog.Warn("switch active product source failed", "product_id", prod.ID, "error", swErr)
		} else if switched && !runOpts.ProbeOnly {
			costText := "未知"
			if best.cost != nil {
				costText = fmt.Sprintf("¥%.2f", *best.cost)
			}
			md := fmt.Sprintf("**货源自动切换**\n- SKU：`%s` (%s)\n- 原货源：%s (`%s`)\n- 新货源：%s (`%s`，成本 %s)",
				prod.SKUCode, prod.Name, oldSupName, oldSKU, best.sup.Name, probe.UpstreamSKU, costText)
			w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源自动切换", md)
		}

		if prod.OOSStreak > 0 {
			_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
		}
		if prod.UpstreamGoneStreak > 0 || prod.UpstreamGoneSince != nil {
			ResetUpstreamGone(ctx, w.Store, prod.ID)
		}
		if best.cost != nil && *best.cost > 0 && prod.PriceRefCostCNY == nil {
			_, _ = w.Store.DB.ExecContext(ctx, `
				UPDATE products SET price_ref_cost_cny = ? WHERE id = ? AND price_ref_cost_cny IS NULL
			`, *best.cost, prod.ID)
		}
		if !runOpts.ProbeOnly {
			w.runRecovery(ctx, prod, &probe, report)
		}
		return probe, true
	}

	// 2. Zero valid healthy bindings:
	probe.OK = false
	report.Alerted++

	localCards := w.countAvailableLocalCards(ctx, prod.ID)
	if localCards > 0 {
		// Existing hybrid local card fallback: never hike 999 / downshelf while local cards remain.
		switch {
		case len(costBreached) > 0:
			best := costBreached[0]
			trueVal := true
			probe.SupplierName = best.sup.Name
			probe.UpstreamSKU = strings.TrimSpace(best.binding.UpstreamSKU)
			probe.UpstreamCost = best.cost
			probe.UpstreamStock = best.stock
			probe.InStock = &trueVal
			probe.UpstreamState = UpstreamStateHealthy
			probe.AlertReason = best.reason
			probe.AlertMessage = best.msg
		case len(oosList) > 0:
			f := false
			zero := 0
			probe.InStock = &f
			probe.UpstreamStock = &zero
			probe.UpstreamState = UpstreamStateOOS
			probe.AlertReason = "out_of_stock"
			probe.AlertMessage = oosList[0].msg
		case len(goneList) == len(eligible):
			f := false
			zero := 0
			probe.InStock = &f
			probe.UpstreamStock = &zero
			probe.UpstreamState = UpstreamStateGone
			probe.AlertReason = "not_found"
			probe.AlertMessage = goneList[0].msg
		case len(balanceEmpty) > 0:
			probe.UpstreamState = UpstreamStateUnknown
			probe.AlertReason = "insufficient_balance"
			probe.AlertMessage = balanceEmpty[0].msg
		case len(costDropBlocked) > 0:
			probe.UpstreamState = UpstreamStateHealthy
			probe.AlertReason = "cost_drop_anomaly"
			probe.AlertMessage = costDropBlocked[0].msg
			report.CostDropBlocked++
		default:
			probe.UpstreamState = UpstreamStateUnknown
			probe.AlertReason = "lookup_failed"
			if len(unknownList) > 0 {
				probe.AlertMessage = unknownList[0].msg
			}
		}

		if prod.OOSStreak > 0 {
			_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
		}
		if prod.UpstreamGoneStreak > 0 || prod.UpstreamGoneSince != nil {
			ResetUpstreamGone(ctx, w.Store, prod.ID)
		}
		if !runOpts.ProbeOnly {
			w.runRecovery(ctx, prod, &probe, report)
			if probe.PriceRestoredCount > 0 || probe.RelistedCount > 0 {
				probe.AlertMessage = fmt.Sprintf("%s（本地卡密余 %d 张，继续使用卡密发货，已恢复原价）", probe.AlertMessage, localCards)
			} else {
				probe.AlertMessage = fmt.Sprintf("%s（本地卡密余 %d 张，继续使用卡密发货）", probe.AlertMessage, localCards)
			}
			md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s\n- 自动下架闲鱼商品数：%d\n- 缺货涨价保权重商品数：%d",
				prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage, probe.DownshelfCount, probe.PriceProtectedCount)
			w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
		}
		return probe, true
	}

	// 2a. Cost-breached in-stock eligible binding exists -> follow price on cheapest one.
	if len(costBreached) > 0 {
		best := costBreached[0]
		trueVal := true
		probe.SupplierName = best.sup.Name
		probe.UpstreamSKU = strings.TrimSpace(best.binding.UpstreamSKU)
		probe.UpstreamCost = best.cost
		probe.UpstreamStock = best.stock
		probe.InStock = &trueVal
		probe.UpstreamState = UpstreamStateHealthy
		probe.AlertReason = best.reason
		probe.AlertMessage = best.msg

		var stockVal any = nil
		if best.stock != nil {
			stockVal = *best.stock
		}
		var costVal any = nil
		if best.cost != nil {
			costVal = *best.cost
		}
		_, _ = w.Store.DB.ExecContext(ctx, `
			UPDATE products
			SET upstream_stock = ?, upstream_cost_cny = ?, upstream_checked_at = ?, updated_at = ?
			WHERE id = ?
		`, stockVal, costVal, nowStr, nowStr, prod.ID)

		if prod.OOSStreak > 0 {
			_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
		}
		if prod.UpstreamGoneStreak > 0 || prod.UpstreamGoneSince != nil {
			ResetUpstreamGone(ctx, w.Store, prod.ID)
		}

		if !runOpts.ProbeOnly {
			if (effectiveStrategy == "price_hike" || effectiveStrategy == "downshelf") && best.cost != nil && *best.cost > 0 {
				newCost := *best.cost
				newPrice, ratio, newMaxCost, ok, reason := computeFollowPrice(
					effSell, newCost, prod.MinProfitCNY,
					prod.PriceRefCostCNY, prod.MaxCostCNY, followMaxRatio,
				)
				if ok {
					nowFollow := db.FormatUTCTime(db.NowUTC())
					if prod.DefaultPriceCNY > 0 {
						if newMaxCost != nil {
							_, _ = w.Store.DB.ExecContext(ctx, `
								UPDATE products
								SET default_price_cny = ?, max_cost_cny = ?, price_ref_cost_cny = ?, updated_at = ?
								WHERE id = ?
							`, newPrice, *newMaxCost, newCost, nowFollow, prod.ID)
						} else {
							_, _ = w.Store.DB.ExecContext(ctx, `
								UPDATE products
								SET default_price_cny = ?, price_ref_cost_cny = ?, updated_at = ?
								WHERE id = ?
							`, newPrice, newCost, nowFollow, prod.ID)
						}
					} else {
						if newMaxCost != nil {
							_, _ = w.Store.DB.ExecContext(ctx, `
								UPDATE products
								SET max_cost_cny = ?, price_ref_cost_cny = ?, updated_at = ?
								WHERE id = ?
							`, *newMaxCost, newCost, nowFollow, prod.ID)
						} else {
							_, _ = w.Store.DB.ExecContext(ctx, `
								UPDATE products
								SET price_ref_cost_cny = ?, updated_at = ?
								WHERE id = ?
							`, newCost, nowFollow, prod.ID)
						}
					}

					if switched, swErr := w.switchActiveProductSource(ctx, &prod, best, nowFollow); swErr != nil {
						slog.Warn("switch source on cost follow failed", "product_id", prod.ID, "error", swErr)
					} else if switched {
						// Clear stale OOS flags across items bound to this product after source switch.
						_, _ = w.Store.DB.ExecContext(ctx, `
							UPDATE platform_items
							SET oos_downshelved = 0, oos_downshelved_at = NULL
							WHERE product_id = ? AND COALESCE(oos_downshelved, 0) = 1
						`, prod.ID)
					}

					if w.RepriceFn != nil {
						nowRepriceUTC := db.NowUTC()
						items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
						if qErr == nil {
							for i := range items {
								item := items[i]
								basePrice := item.PriceCNY
								wasProtected := item.OOSProtected && item.PreOOSPriceCNY != nil && *item.PreOOSPriceCNY > 0
								if wasProtected {
									basePrice = *item.PreOOSPriceCNY
								}
								isEmergencyLoss := basePrice-prod.MinProfitCNY < newCost-1e-9
								if !isEmergencyLoss && cooldownDays > 0 && item.LastCoreEditAt != nil && nowRepriceUTC.Sub(*item.LastCoreEditAt) < time.Duration(cooldownDays)*24*time.Hour {
									probe.CooldownSkippedCount++
									continue
								}
								itemNew := roundPriceUp(math.Max(basePrice*ratio, newCost+prod.MinProfitCNY))
								if rpErr := w.RepriceFn(ctx, &item, itemNew); rpErr == nil {
									nowItem := db.FormatUTCTime(db.NowUTC())
									_, _ = w.Store.DB.ExecContext(ctx, `
										UPDATE platform_items
										SET price_cny = ?, oos_protected = 0, pre_oos_price_cny = NULL, oos_protected_at = NULL,
										    oos_downshelved = 0, oos_downshelved_at = NULL, last_core_edit_at = ?, updated_at = ?
										WHERE id = ?
									`, itemNew, nowItem, nowItem, item.ID)
									probe.PriceFollowedCount++
									report.PriceFollowed++
								}
							}
						}
					}

					fp := newPrice
					probe.FollowPriceCNY = &fp
					probe.FollowRatio = ratio
					probe.DefaultPriceCNY = newPrice
					probe.AlertMessage = fmt.Sprintf("%s → 已按进货价涨幅自动跟价至 ¥%.2f", probe.AlertMessage, newPrice)
					if probe.CooldownSkippedCount > 0 {
						probe.AlertMessage = fmt.Sprintf("%s（%d 个商品处于 %d 天改价冷却期内已跳过）", probe.AlertMessage, probe.CooldownSkippedCount, cooldownDays)
					}
					oldCostStr := "基准"
					if prod.PriceRefCostCNY != nil && *prod.PriceRefCostCNY > 0 {
						oldCostStr = fmt.Sprintf("¥%.2f", *prod.PriceRefCostCNY)
					} else if prod.MaxCostCNY != nil && *prod.MaxCostCNY > 0 {
						oldCostStr = fmt.Sprintf("¥%.2f", *prod.MaxCostCNY)
					}
					md := fmt.Sprintf("**成本上涨自动跟价**\n- SKU：`%s` (%s)\n- 进货价：%s → ¥%.2f\n- 售价：¥%.2f → ¥%.2f（涨幅 +%.1f%%）\n- 同步改价在售商品数：%d\n- 冷却期跳过商品数：%d",
						prod.SKUCode, prod.Name, oldCostStr, newCost, effSell, newPrice, (ratio-1)*100, probe.PriceFollowedCount, probe.CooldownSkippedCount)
					w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "成本上涨自动跟价", md)
				} else {
					if reason != "" {
						probe.AlertMessage = fmt.Sprintf("%s（%s）", probe.AlertMessage, reason)
					}
					md := fmt.Sprintf("**上游成本异常告警（未自动改价）**\n- SKU：`%s` (%s)\n- 原因：%s",
						prod.SKUCode, prod.Name, probe.AlertMessage)
					w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
				}
			} else {
				md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s",
					prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage)
				w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
			}
		}
		return probe, true
	}

	// 2b. All eligible bindings blocked by cost_drop_anomaly -> block & alert.
	if len(costDropBlocked) == len(eligible) {
		best := costDropBlocked[0]
		trueVal := true
		probe.SupplierName = best.sup.Name
		probe.UpstreamSKU = strings.TrimSpace(best.binding.UpstreamSKU)
		probe.UpstreamCost = best.cost
		probe.UpstreamStock = best.stock
		probe.InStock = &trueVal
		probe.UpstreamState = UpstreamStateHealthy
		probe.AlertReason = "cost_drop_anomaly"
		probe.AlertMessage = best.msg
		report.CostDropBlocked++

		_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET upstream_checked_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, prod.ID)
		if prod.OOSStreak > 0 {
			_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = 0 WHERE id = ?`, prod.ID)
		}
		if prod.UpstreamGoneStreak > 0 || prod.UpstreamGoneSince != nil {
			ResetUpstreamGone(ctx, w.Store, prod.ID)
		}
		if !runOpts.ProbeOnly {
			md := fmt.Sprintf("**上游成本异常暴跌拦截**\n- SKU：`%s` (%s)\n- 原因：%s\n- 处理：已保留原基准成本与售价，请人工核实是否错价或异常货源",
				prod.SKUCode, prod.Name, probe.AlertMessage)
			w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "上游成本暴跌拦截", md)
		}
		return probe, true
	}

	// 2c. All eligible bindings are OOS or Gone (0 unknown, 0 balanceEmpty, 0 costDropBlocked).
	if len(oosList)+len(goneList) == len(eligible) {
		zero := 0
		f := false
		probe.InStock = &f
		probe.UpstreamStock = &zero
		_, _ = w.Store.DB.ExecContext(ctx, `
			UPDATE products SET upstream_stock = 0, upstream_checked_at = ?, updated_at = ? WHERE id = ?
		`, nowStr, nowStr, prod.ID)

		if len(goneList) == len(eligible) {
			probe.UpstreamState = UpstreamStateGone
			probe.AlertReason = "not_found"
			probe.AlertMessage = goneList[0].msg
			RecordUpstreamGone(ctx, w.Store, prod.ID, nowUTC)
		} else {
			probe.UpstreamState = UpstreamStateOOS
			probe.AlertReason = "out_of_stock"
			probe.AlertMessage = oosList[0].msg
			if prod.UpstreamGoneStreak > 0 || prod.UpstreamGoneSince != nil {
				ResetUpstreamGone(ctx, w.Store, prod.ID)
			}
		}

		if !runOpts.ProbeOnly {
			newStreak := prod.OOSStreak + 1
			_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET oos_streak = ? WHERE id = ?`, newStreak, prod.ID)
			if newStreak < oosConfirmCount {
				probe.Debounced = true
				probe.AlertMessage = fmt.Sprintf("%s（断货防抖第 %d/%d 次，暂不触发改价/下架）", probe.AlertMessage, newStreak, oosConfirmCount)
				return probe, true
			}

			shouldDownshelf := effectiveStrategy == "downshelf" ||
				(effectiveStrategy == "price_hike" && probe.AlertReason == "not_found" && prod.AutoDownshelfOnOOS)

			if effectiveStrategy == "price_hike" && !shouldDownshelf && w.RepriceFn != nil {
				items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
				if qErr == nil {
					for i := range items {
						item := items[i]
						if item.OOSProtected {
							continue
						}
						hikePrice := computeHikePrice(item.PriceCNY, prod.OOSHikePriceCNY, globalHikePrice)
						if rpErr := w.RepriceFn(ctx, &item, hikePrice); rpErr == nil {
							nowProtect := db.FormatUTCTime(db.NowUTC())
							_, _ = w.Store.DB.ExecContext(ctx, `
								UPDATE platform_items
								SET price_cny = ?, oos_protected = 1, pre_oos_price_cny = ?, oos_protected_at = ?, updated_at = ?
								WHERE id = ?
							`, hikePrice, item.PriceCNY, nowProtect, nowProtect, item.ID)
							probe.PriceProtectedCount++
							report.PriceProtected++
						}
					}
				}
			} else if shouldDownshelf && w.DownshelfFn != nil {
				items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
				if qErr == nil {
					for i := range items {
						item := items[i]
						if dsErr := w.DownshelfFn(ctx, &item); dsErr == nil {
							probe.DownshelfCount++
							report.Downshelved++
							nowDown := db.FormatUTCTime(db.NowUTC())
							_, _ = w.Store.DB.ExecContext(ctx, `
								UPDATE platform_items
								SET status = 'offline', oos_downshelved = 1, oos_downshelved_at = ?, updated_at = ?
								WHERE id = ?
							`, nowDown, nowDown, item.ID)
						}
					}
				}
			}
			md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s\n- 自动下架闲鱼商品数：%d\n- 缺货涨价保权重商品数：%d",
				prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage, probe.DownshelfCount, probe.PriceProtectedCount)
			w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
		}
		return probe, true
	}

	// 2d. Mixed unknown / balance empty / partial cost_drop_anomaly -> UpstreamStateUnknown;
	// NEVER increment oos_streak or upstream_gone_streak!
	probe.UpstreamState = UpstreamStateUnknown
	switch {
	case len(unknownList) == 0 && len(balanceEmpty) > 0:
		probe.AlertReason = "insufficient_balance"
		probe.AlertMessage = balanceEmpty[0].msg
	case len(unknownList) > 0:
		probe.AlertReason = "lookup_failed"
		probe.AlertMessage = unknownList[0].msg
	case len(costDropBlocked) > 0:
		probe.AlertReason = "cost_drop_anomaly"
		probe.AlertMessage = costDropBlocked[0].msg
		report.CostDropBlocked++
	default:
		probe.AlertReason = "lookup_failed"
		probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游巡检异常", prod.Name, prod.SKUCode)
	}
	_, _ = w.Store.DB.ExecContext(ctx, `UPDATE products SET upstream_checked_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, prod.ID)
	if !runOpts.ProbeOnly {
		md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 策略：`%s`\n- 原因：%s",
			prod.SKUCode, prod.Name, effectiveStrategy, probe.AlertMessage)
		w.emitScopedAlert(ctx, prod.ID, hadOnline, "watchdog_alert", "货源巡检告警", md)
	}
	return probe, true
}
