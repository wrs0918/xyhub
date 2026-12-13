package suppliers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

// ReconcileMatch describes a single local order reconciled with an upstream supplier order.
type ReconcileMatch struct {
	OrderID         int64   `json:"order_id"`
	OrderNo         string  `json:"order_no"`
	UpstreamOrderID string  `json:"upstream_order_id"`
	SKU             string  `json:"sku"`
	Cost            float64 `json:"cost"`
	Currency        string  `json:"currency"`
	CostCNY         float64 `json:"cost_cny"`
}

// ReconcileResult summarizes an upstream supplier order & product cost sync.
type ReconcileResult struct {
	OK                  bool             `json:"ok"`
	SupplierID          int64            `json:"supplier_id"`
	SupplierName        string           `json:"supplier_name"`
	Currency            string           `json:"currency"`
	FXRate              float64          `json:"fx_rate"`
	UpstreamOrdersFound int              `json:"upstream_orders_found"`
	OrdersReconciled    int              `json:"orders_reconciled"`
	ProductsUpdated     int              `json:"products_updated"`
	Matched             []ReconcileMatch `json:"matched,omitempty"`
	Warnings            []string         `json:"warnings,omitempty"`
}

// RecordOrderUpstreamCost records or updates an order's actual upstream cost in CNY
// (converting from USD/foreign currency via fxRate when needed) into `fulfillments`.
// If no fulfillment row exists yet for the order, a `manual` fulfillment row is created.
func RecordOrderUpstreamCost(
	ctx context.Context,
	store *db.Store,
	orderID int64,
	costAmount float64,
	currency string,
	fxRate float64,
	supplierID *int64,
	upstreamOrderID string,
) (costCNY float64, err error) {
	if store == nil || store.DB == nil {
		return 0, fmt.Errorf("store is nil")
	}
	if orderID <= 0 {
		return 0, fmt.Errorf("invalid order_id")
	}
	if math.IsNaN(costAmount) || math.IsInf(costAmount, 0) || costAmount < 0 {
		return 0, fmt.Errorf("invalid cost amount")
	}
	curr := strings.ToUpper(strings.TrimSpace(currency))
	if curr == "" {
		curr = "CNY"
	}
	costCNY = ConvertToCNY(costAmount, curr, fxRate)

	var orderStatus string
	if qErr := store.Reader().QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, orderID).Scan(&orderStatus); qErr != nil {
		return 0, fmt.Errorf("order %d not found: %w", orderID, qErr)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	initStatus := "delivered"
	stLower := strings.ToLower(strings.TrimSpace(orderStatus))
	if stLower == "paid" || stLower == "pending_ship" || stLower == "待发货" || stLower == "pending_pay" || stLower == "unpaid" {
		initStatus = "pending"
	}
	extID := strings.TrimSpace(upstreamOrderID)
	var supArg any
	if supplierID != nil && *supplierID > 0 {
		supArg = *supplierID
	}

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (
			order_id, status, mode, external_order_id, delivered_content,
			ship_confirmed, msg_sent, error, supplier_id, cost_cny, upstream_status,
			created_at, updated_at
		) VALUES (?, ?, 'manual', ?, '', 0, 0, '', ?, ?, 'reconciled', ?, ?)
		ON CONFLICT(order_id) DO UPDATE SET
			cost_cny = excluded.cost_cny,
			supplier_id = COALESCE(excluded.supplier_id, fulfillments.supplier_id),
			external_order_id = CASE
				WHEN TRIM(excluded.external_order_id) != '' THEN excluded.external_order_id
				ELSE fulfillments.external_order_id
			END,
			upstream_status = CASE
				WHEN TRIM(fulfillments.upstream_status) = '' THEN excluded.upstream_status
				ELSE fulfillments.upstream_status
			END,
			updated_at = excluded.updated_at
	`, orderID, initStatus, extID, supArg, costCNY, nowStr, nowStr)
	if err != nil {
		return 0, fmt.Errorf("upsert fulfillment cost: %w", err)
	}
	return costCNY, nil
}

type localOrderCandidate struct {
	OrderID         int64
	OrderNo         string
	ProductID       sql.NullInt64
	ProductName     string
	UpstreamSKU     string
	SupplierID      sql.NullInt64
	ItemTitle       string
	Quantity        int
	Status          string
	OrderTime       *time.Time
	ExistingCost    sql.NullFloat64
	ExternalOrderID string
}

func normalizeMatchText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	repl := strings.NewReplacer("-", " ", "_", " ", "/", " ", "(", " ", ")", " ", "【", " ", "】", " ")
	return strings.Join(strings.Fields(repl.Replace(s)), " ")
}

func titlesOverlap(localTitle, productName, upstreamName string) bool {
	u := normalizeMatchText(upstreamName)
	if u == "" {
		return false
	}
	uTokens := strings.Fields(u)
	if len(uTokens) == 0 {
		return false
	}
	hay := normalizeMatchText(localTitle + " " + productName)
	if hay == "" {
		return false
	}
	if strings.Contains(hay, u) || strings.Contains(u, normalizeMatchText(productName)) && strings.TrimSpace(productName) != "" {
		return true
	}
	// Require the leading brand/product token (len >= 3) to appear in local title/product name.
	for _, tok := range uTokens {
		if len(tok) >= 3 && strings.Contains(hay, tok) {
			return true
		}
	}
	return false
}

// ReconcileSupplierOrders queries an upstream supplier's order history (if supported)
// to match manually placed upstream orders to local orders missing cost_cny, and
// refreshes products.upstream_cost_cny from the supplier's live catalog/price API.
func ReconcileSupplierOrders(
	ctx context.Context,
	store *db.Store,
	sup *db.Supplier,
	fxOverride float64,
	opts ...BuildOption,
) (*ReconcileResult, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if sup == nil {
		return nil, &types.SupplierError{Code: "config_error", Message: "供货商为空"}
	}
	adapter, err := BuildAdapter(sup, opts...)
	if err != nil {
		return nil, err
	}

	currency := "CNY"
	fxRate := 1.0
	if ga, ok := adapter.(*GenericHTTPAdapter); ok {
		currency = ga.Currency()
		fxRate = ga.FXRate()
	} else {
		cfg := ParseJSONMap(sup.ConfigJSON)
		if c, ok := cfg["currency"].(string); ok && strings.TrimSpace(c) != "" {
			currency = strings.ToUpper(strings.TrimSpace(c))
		}
		if f, ok := ToFloat(cfg["fx"]); ok && f > 0 {
			fxRate = f
		}
	}
	if currency != "CNY" {
		if fxOverride > 0 {
			fxRate = fxOverride
		} else if fxRate <= 1.0 {
			fxRate = 7.1
		}
	}

	res := &ReconcileResult{
		OK:           true,
		SupplierID:   sup.ID,
		SupplierName: sup.Name,
		Currency:     currency,
		FXRate:       fxRate,
		Matched:      []ReconcileMatch{},
		Warnings:     []string{},
	}

	// 1. Fetch upstream order history if adapter supports OrderHistoryProvider.
	var upOrders []UpstreamOrder
	if histProvider, ok := adapter.(OrderHistoryProvider); ok {
		fetched, histErr := histProvider.ListOrders(ctx, 200)
		if histErr != nil {
			if se, ok := errors.AsType[*types.SupplierError](histErr); ok && se != nil && se.Code == "unsupported" {
				res.Warnings = append(res.Warnings, se.Message)
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("拉取上游订单历史失败: %v", histErr))
			}
		} else {
			upOrders = fetched
			res.UpstreamOrdersFound = len(fetched)
		}
	}

	// 2. Match upstream orders to local orders missing cost_cny.
	if len(upOrders) > 0 {
		candidates, qErr := loadLocalReconcileCandidates(ctx, store.Reader())
		if qErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("查询本地待对账订单失败: %v", qErr))
		} else {

			usedLocal := make(map[int64]bool)
			usedUpstream := make(map[string]bool)

			// Pass A: Exact external_order_id match.
			for _, uo := range upOrders {
				if uo.Cost == nil || *uo.Cost <= 0 || uo.UpstreamOrderID == "" {
					continue
				}
				if uo.Status == "cancelled" || uo.Status == "canceled" || uo.Status == "failed" || uo.Status == "refunded" {
					continue
				}
				for _, c := range candidates {
					if usedLocal[c.OrderID] {
						continue
					}
					if c.ExternalOrderID != "" && c.ExternalOrderID == uo.UpstreamOrderID {
						uoCurr := uo.Currency
						if uoCurr == "" {
							uoCurr = currency
						}
						supID := sup.ID
						costCNY, rErr := RecordOrderUpstreamCost(ctx, store, c.OrderID, *uo.Cost, uoCurr, fxRate, &supID, uo.UpstreamOrderID)
						if rErr == nil {
							usedLocal[c.OrderID] = true
							usedUpstream[uo.UpstreamOrderID] = true
							res.OrdersReconciled++
							res.Matched = append(res.Matched, ReconcileMatch{
								OrderID:         c.OrderID,
								OrderNo:         c.OrderNo,
								UpstreamOrderID: uo.UpstreamOrderID,
								SKU:             uo.SKU,
								Cost:            *uo.Cost,
								Currency:        uoCurr,
								CostCNY:         costCNY,
							})
						}
						break
					}
				}
			}

			// Pass B: Match manual upstream orders by SKU or product title + closest timestamp.
			for _, uo := range upOrders {
				if uo.Cost == nil || *uo.Cost <= 0 {
					continue
				}
				if uo.UpstreamOrderID != "" && usedUpstream[uo.UpstreamOrderID] {
					continue
				}
				if uo.Status == "cancelled" || uo.Status == "canceled" || uo.Status == "failed" || uo.Status == "refunded" {
					continue
				}
				var uoTime *time.Time
				if strings.TrimSpace(uo.CreatedAt) != "" {
					if parsed, pErr := db.ParseUTCTime(uo.CreatedAt); pErr == nil {
						uoTime = &parsed
					}
				}

				bestIdx := -1
				bestScore := math.MaxFloat64
				for idx, c := range candidates {
					if usedLocal[c.OrderID] {
						continue
					}
					// If product is explicitly bound to a DIFFERENT supplier, skip.
					if c.SupplierID.Valid && c.SupplierID.Int64 != sup.ID {
						continue
					}
					skuMatch := uo.SKU != "" && strings.EqualFold(strings.TrimSpace(c.UpstreamSKU), strings.TrimSpace(uo.SKU))
					titleMatch := titlesOverlap(c.ItemTitle, c.ProductName, uo.ProductName)
					if !skuMatch && !titleMatch {
						continue
					}
					score := 1000.0
					if skuMatch {
						score = 0.0
					}
					if uoTime != nil && c.OrderTime != nil {
						diffHours := math.Abs(uoTime.Sub(*c.OrderTime).Hours())
						if diffHours > 72 {
							continue
						}
						score += diffHours
					}
					if score < bestScore {
						bestScore = score
						bestIdx = idx
					}
				}
				if bestIdx >= 0 {
					c := candidates[bestIdx]
					uoCurr := uo.Currency
					if uoCurr == "" {
						uoCurr = currency
					}
					supID := sup.ID
					costCNY, rErr := RecordOrderUpstreamCost(ctx, store, c.OrderID, *uo.Cost, uoCurr, fxRate, &supID, uo.UpstreamOrderID)
					if rErr == nil {
						usedLocal[c.OrderID] = true
						if uo.UpstreamOrderID != "" {
							usedUpstream[uo.UpstreamOrderID] = true
						}
						res.OrdersReconciled++
						res.Matched = append(res.Matched, ReconcileMatch{
							OrderID:         c.OrderID,
							OrderNo:         c.OrderNo,
							UpstreamOrderID: uo.UpstreamOrderID,
							SKU:             uo.SKU,
							Cost:            *uo.Cost,
							Currency:        uoCurr,
							CostCNY:         costCNY,
						})
					}
				}
			}
		}
	}

	// 3. Refresh products.upstream_cost_cny for products bound to this supplier.
	boundProds, pErr := loadSupplierBoundProducts(ctx, store.Reader(), sup.ID)
	if pErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("查询关联商品规则失败: %v", pErr))
	} else if len(boundProds) > 0 {
		catalogMap := make(map[string]types.UpstreamProduct)
		if adapter.Capabilities().Catalog {
			if prods, cErr := adapter.ListProducts(ctx); cErr == nil {
				for _, up := range prods {
					if up.SKU != "" {
						catalogMap[strings.ToLower(strings.TrimSpace(up.SKU))] = up
					}
				}
			}
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		for _, bp := range boundProds {
			var upPtr *types.UpstreamProduct
			if found, ok := catalogMap[strings.ToLower(strings.TrimSpace(bp.UpstreamSKU))]; ok {
				upPtr = &found
			} else if adapter.Capabilities().PriceLookup {
				if looked, gErr := adapter.GetProduct(ctx, bp.UpstreamSKU); gErr == nil {
					upPtr = looked
				}
			}
			if upPtr != nil && upPtr.Price != nil && *upPtr.Price > 0 {
				uCurr := upPtr.Currency
				if uCurr == "" {
					uCurr = currency
				}
				costCNY := ConvertToCNY(*upPtr.Price, uCurr, fxRate)
				if _, uErr := store.DB.ExecContext(ctx, `
					UPDATE products
					SET upstream_cost_cny = ?, upstream_stock = COALESCE(?, upstream_stock),
					    upstream_checked_at = ?, updated_at = ?
					WHERE id = ?
				`, costCNY, upPtr.Stock, nowStr, nowStr, bp.ID); uErr == nil {
					res.ProductsUpdated++
				}
			}
		}
	}

	return res, nil
}

type supplierBoundProdRef struct {
	ID          int64
	UpstreamSKU string
	Name        string
}

func loadLocalReconcileCandidates(ctx context.Context, rdb *sql.DB) ([]localOrderCandidate, error) {
	rows, err := rdb.QueryContext(ctx, `
		SELECT o.id, o.order_no, o.product_id, COALESCE(p.name, ''), COALESCE(p.upstream_sku, ''),
		       p.supplier_id, COALESCE(o.item_title, ''), COALESCE(o.quantity, 1), o.status,
		       COALESCE(o.paid_at, o.order_created_at, o.created_at),
		       f.cost_cny, COALESCE(f.external_order_id, '')
		FROM orders o
		LEFT JOIN products p ON p.id = o.product_id
		LEFT JOIN fulfillments f ON f.order_id = o.id
		WHERE LOWER(o.status) NOT IN ('unpaid', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled')
		  AND (f.cost_cny IS NULL OR f.cost_cny <= 0)
		ORDER BY COALESCE(o.paid_at, o.order_created_at, o.created_at) DESC, o.id DESC
		LIMIT 500
	`)
	if err != nil {
		return nil, fmt.Errorf("query local reconcile candidates: %w", err)
	}
	defer rows.Close()

	var candidates []localOrderCandidate
	for rows.Next() {
		var c localOrderCandidate
		var tsStr sql.NullString
		if err := rows.Scan(
			&c.OrderID, &c.OrderNo, &c.ProductID, &c.ProductName, &c.UpstreamSKU,
			&c.SupplierID, &c.ItemTitle, &c.Quantity, &c.Status,
			&tsStr, &c.ExistingCost, &c.ExternalOrderID,
		); err != nil {
			return nil, fmt.Errorf("scan local reconcile candidate: %w", err)
		}
		if parsedTS, pErr := db.ParseNullUTCTime(tsStr); pErr == nil {
			c.OrderTime = parsedTS
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate local reconcile candidates: %w", err)
	}
	return candidates, nil
}

func loadSupplierBoundProducts(ctx context.Context, rdb *sql.DB, supplierID int64) ([]supplierBoundProdRef, error) {
	pRows, err := rdb.QueryContext(ctx, `
		SELECT id, upstream_sku, name FROM products WHERE supplier_id = ? AND TRIM(upstream_sku) != ''
	`, supplierID)
	if err != nil {
		return nil, fmt.Errorf("query supplier bound products: %w", err)
	}
	defer pRows.Close()

	var boundProds []supplierBoundProdRef
	for pRows.Next() {
		var pr supplierBoundProdRef
		if err := pRows.Scan(&pr.ID, &pr.UpstreamSKU, &pr.Name); err != nil {
			return nil, fmt.Errorf("scan supplier bound product: %w", err)
		}
		boundProds = append(boundProds, pr)
	}
	if err := pRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate supplier bound products: %w", err)
	}
	return boundProds, nil
}
