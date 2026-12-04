package watchdog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

// DownshelfFn takes an online Xianyu PlatformItem offline when upstream OOS/margin breach occurs.
type DownshelfFn func(ctx context.Context, item *db.PlatformItem) error

// NotifyFn dispatches an operational alert.
type NotifyFn func(ctx context.Context, event, title, markdown string) error

// ProductProbeResult records the outcome of probing a single supplier-mode product.
type ProductProbeResult struct {
	ProductID      int64    `json:"product_id"`
	SKUCode        string   `json:"sku_code"`
	UpstreamSKU    string   `json:"upstream_sku"`
	OK             bool     `json:"ok"`
	AlertReason    string   `json:"alert_reason,omitempty"`
	AlertMessage   string   `json:"alert_message,omitempty"`
	UpstreamStock  *int     `json:"upstream_stock,omitempty"`
	UpstreamCost   *float64 `json:"upstream_cost_cny,omitempty"`
	DownshelfCount int      `json:"downshelf_count"`
}

// RunReport summarizes a single watchdog sweep.
type RunReport struct {
	Checked     int                  `json:"checked"`
	Alerted     int                  `json:"alerted"`
	Downshelved int                  `json:"downshelved"`
	Results     []ProductProbeResult `json:"results"`
}

// Watchdog probes active supplier-mode products and optionally triggers auto-downshelf & alerts.
type Watchdog struct {
	Store        *db.Store
	DownshelfFn  DownshelfFn
	NotifyFn     NotifyFn
	SupplierOpts []suppliers.BuildOption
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
// upstream_checked_at, alerts on 404/OOS/cost-breach, and invokes DownshelfFn for bound online
// Xianyu items when auto_downshelf_on_oos is enabled.
func (w *Watchdog) RunOnce(ctx context.Context) (*RunReport, error) {
	if w == nil || w.Store == nil || w.Store.DB == nil {
		return nil, fmt.Errorf("watchdog store is nil")
	}

	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT id, sku_code, name, default_price_cny, supplier_id, upstream_sku,
		       margin_guard, min_profit_cny, max_cost_cny, auto_downshelf_on_oos
		FROM products
		WHERE active = 1
		  AND LOWER(delivery_mode) = 'supplier'
		  AND supplier_id IS NOT NULL
		  AND TRIM(upstream_sku) != ''
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query supplier products: %w", err)
	}
	defer rows.Close()

	var products []db.Product
	for rows.Next() {
		var (
			p          db.Product
			supplierID sql.NullInt64
			maxCost    sql.NullFloat64
		)
		if err := rows.Scan(
			&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &supplierID, &p.UpstreamSKU,
			&p.MarginGuard, &p.MinProfitCNY, &maxCost, &p.AutoDownshelfOnOOS,
		); err != nil {
			return nil, fmt.Errorf("scan product: %w", err)
		}
		if supplierID.Valid {
			v := supplierID.Int64
			p.SupplierID = &v
		}
		if maxCost.Valid {
			v := maxCost.Float64
			p.MaxCostCNY = &v
		}
		products = append(products, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	report := &RunReport{Results: make([]ProductProbeResult, 0, len(products))}
	supCache := make(map[int64]*db.Supplier, 4)

	for _, prod := range products {
		if prod.SupplierID == nil {
			continue
		}
		sup, cached := supCache[*prod.SupplierID]
		if !cached {
			var sErr error
			sup, sErr = w.loadSupplier(ctx, *prod.SupplierID)
			if sErr == nil {
				supCache[*prod.SupplierID] = sup
			}
		}
		if sup == nil || !sup.Enabled {
			continue
		}
		adapter, err := suppliers.BuildAdapter(sup, w.SupplierOpts...)
		if err != nil || !adapter.Capabilities().PriceLookup {
			continue
		}

		report.Checked++
		probe := ProductProbeResult{
			ProductID:   prod.ID,
			SKUCode:     prod.SKUCode,
			UpstreamSKU: prod.UpstreamSKU,
			OK:          true,
		}

		nowStr := db.FormatUTCTime(db.NowUTC())
		up, err := adapter.GetProduct(ctx, prod.UpstreamSKU)
		if err != nil {
			var se *types.SupplierError
			if errors.As(err, &se) && se.Code == "not_found" {
				zero := 0
				probe.OK = false
				probe.UpstreamStock = &zero
				probe.AlertReason = "not_found"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游商品不存在或已下架 (HTTP 404)", prod.Name, prod.SKUCode)
				_, _ = w.Store.DB.ExecContext(ctx, `
					UPDATE products SET upstream_stock = 0, upstream_checked_at = ?, updated_at = ? WHERE id = ?
				`, nowStr, nowStr, prod.ID)
			} else {
				probe.OK = false
				probe.AlertReason = "lookup_failed"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游巡检失败: %v", prod.Name, prod.SKUCode, err)
				_, _ = w.Store.DB.ExecContext(ctx, `
					UPDATE products SET upstream_checked_at = ?, updated_at = ? WHERE id = ?
				`, nowStr, nowStr, prod.ID)
			}
		} else if up != nil {
			probe.UpstreamStock = up.Stock
			probe.UpstreamCost = up.PriceCNY
			var stockVal any = nil
			if up.Stock != nil {
				stockVal = *up.Stock
			} else if up.InStock != nil && !*up.InStock {
				zero := 0
				probe.UpstreamStock = &zero
				stockVal = 0
			}
			var costVal any = nil
			if up.PriceCNY != nil {
				costVal = *up.PriceCNY
			}
			_, _ = w.Store.DB.ExecContext(ctx, `
				UPDATE products
				SET upstream_stock = ?, upstream_cost_cny = ?, upstream_checked_at = ?, updated_at = ?
				WHERE id = ?
			`, stockVal, costVal, nowStr, nowStr, prod.ID)

			// Evaluate OOS / cost breach rules
			isOOS := (up.InStock != nil && !*up.InStock) || (up.Stock != nil && *up.Stock <= 0)
			switch {
			case isOOS:
				probe.OK = false
				probe.AlertReason = "out_of_stock"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游断货 (stock=%v)", prod.Name, prod.SKUCode, up.Stock)
			case up.PriceCNY != nil && prod.MaxCostCNY != nil && *up.PriceCNY > *prod.MaxCostCNY+1e-9:
				probe.OK = false
				probe.AlertReason = "max_cost_breached"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游成本 ¥%.2f 超过成本上限 ¥%.2f", prod.Name, prod.SKUCode, *up.PriceCNY, *prod.MaxCostCNY)
			case up.PriceCNY != nil && prod.MarginGuard && prod.DefaultPriceCNY > 0 && *up.PriceCNY > prod.DefaultPriceCNY-prod.MinProfitCNY+1e-9:
				probe.OK = false
				probe.AlertReason = "min_profit_breached"
				probe.AlertMessage = fmt.Sprintf("商品 %s (%s) 上游成本 ¥%.2f 击穿毛利底线（售价 ¥%.2f，最低毛利 ¥%.2f）",
					prod.Name, prod.SKUCode, *up.PriceCNY, prod.DefaultPriceCNY, prod.MinProfitCNY)
			}
		}

		if !probe.OK {
			report.Alerted++
			if prod.AutoDownshelfOnOOS && w.DownshelfFn != nil && probe.AlertReason != "lookup_failed" {
				items, qErr := w.loadOnlineBoundItems(ctx, prod.ID)
				if qErr == nil {
					for i := range items {
						item := items[i]
						if dsErr := w.DownshelfFn(ctx, &item); dsErr == nil {
							probe.DownshelfCount++
							report.Downshelved++
							_, _ = w.Store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'offline', updated_at = ? WHERE id = ?`, db.FormatUTCTime(db.NowUTC()), item.ID)
						}
					}
				}
			}
			if w.NotifyFn != nil {
				md := fmt.Sprintf("**上游风控巡检告警**\n- SKU：`%s` (%s)\n- 原因：%s\n- 自动下架闲鱼商品数：%d",
					prod.SKUCode, prod.Name, probe.AlertMessage, probe.DownshelfCount)
				_ = w.NotifyFn(ctx, "watchdog_alert", "货源巡检告警", md)
			}
		}

		report.Results = append(report.Results, probe)
	}

	return report, nil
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
	return &s, nil
}

func (w *Watchdog) loadOnlineBoundItems(ctx context.Context, productID int64) ([]db.PlatformItem, error) {
	rows, err := w.Store.Reader().QueryContext(ctx, `
		SELECT id, account_id, product_id, item_id, title, price_cny, quantity, status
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
			it     db.PlatformItem
			prodID sql.NullInt64
		)
		if err := rows.Scan(&it.ID, &it.AccountID, &prodID, &it.ItemID, &it.Title, &it.PriceCNY, &it.Quantity, &it.Status); err != nil {
			return nil, err
		}
		if prodID.Valid {
			v := prodID.Int64
			it.ProductID = &v
		}
		if strings.EqualFold(it.Status, "online") {
			items = append(items, it)
		}
	}
	return items, rows.Err()
}
