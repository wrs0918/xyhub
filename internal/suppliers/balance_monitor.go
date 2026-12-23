package suppliers

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
)

// SupplierBalanceItem summarizes a single enabled supplier's balance & runway check.
type SupplierBalanceItem struct {
	SupplierID       int64    `json:"supplier_id"`
	SupplierName     string   `json:"supplier_name"`
	Balance          *float64 `json:"balance,omitempty"`
	Currency         string   `json:"currency"`
	BalanceCNY       float64  `json:"balance_cny"`
	Spend7dCNY       float64  `json:"spend_7d_cny"`
	DailyAvgSpendCNY float64  `json:"daily_avg_spend_cny"`
	EstimatedDays    *float64 `json:"estimated_days,omitempty"`
	LowBalance       bool     `json:"low_balance"`
	AlertSent        bool     `json:"alert_sent"`
	Error            string   `json:"error,omitempty"`
}

// SupplierBalanceReport summarizes a scheduled CheckSupplierBalances sweep.
type SupplierBalanceReport struct {
	CheckedAt time.Time             `json:"checked_at"`
	Checked   int                   `json:"checked"`
	Alerts    int                   `json:"alerts"`
	Items     []SupplierBalanceItem `json:"items"`
}

func loadConfiguredFXRate(ctx context.Context, store *db.Store) float64 {
	if store != nil && store.DB != nil {
		if raw, found, _ := store.GetSetting(ctx, "fx_rate_usd_cny", ""); found {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && parsed > 0 {
				return parsed
			}
		}
	}
	return 7.25
}

func countActiveProductsForSupplier(ctx context.Context, store *db.Store, supplierID int64) int {
	if store == nil || store.Reader() == nil {
		return 0
	}
	if store.DB != nil {
		_ = db.EnsureP2Migrations(ctx, store.DB)
	}
	var cnt int
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT p.id)
		FROM products p
		WHERE p.active = 1
		  AND p.archived_at IS NULL
		  AND (
		      p.supplier_id = ?
		      OR EXISTS (
		          SELECT 1 FROM product_supplier_bindings psb
		          WHERE psb.product_id = p.id
		            AND psb.supplier_id = ?
		            AND psb.enabled = 1
		      )
		  )
	`, supplierID, supplierID).Scan(&cnt)
	if err != nil {
		err = store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM products WHERE supplier_id = ? AND active = 1 AND archived_at IS NULL
		`, supplierID).Scan(&cnt)
		if err != nil {
			_ = store.Reader().QueryRowContext(ctx, `
				SELECT COUNT(*) FROM products WHERE supplier_id = ? AND active = 1
			`, supplierID).Scan(&cnt)
		}
	}
	return cnt
}

// CheckSupplierBalances probes balances for all enabled suppliers with Balance capability,
// updates DB balance telemetry, computes 7-day rolling daily spend & runway, and dispatches
// `"supplier_low_balance"` alerts via AlertGuard when estimated runway < 3 days (or balance <= 0
// with active bound products).
func CheckSupplierBalances(
	ctx context.Context,
	store *db.Store,
	notifySvc *notify.Service,
	nowUTC time.Time,
	opts ...BuildOption,
) (*SupplierBalanceReport, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	} else {
		nowUTC = nowUTC.UTC()
	}

	report := &SupplierBalanceReport{
		CheckedAt: nowUTC,
		Items:     []SupplierBalanceItem{},
	}

	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled
		FROM suppliers
		WHERE enabled = 1
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query enabled suppliers: %w", err)
	}
	defer rows.Close()

	var sups []db.Supplier
	for rows.Next() {
		var s db.Supplier
		if scanErr := rows.Scan(&s.ID, &s.Name, &s.Adapter, &s.BaseURL, &s.APIKey, &s.ConfigJSON, &s.Enabled); scanErr != nil {
			return nil, fmt.Errorf("scan supplier: %w", scanErr)
		}
		sups = append(sups, s)
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, fmt.Errorf("iterate suppliers: %w", rErr)
	}

	defaultFX := loadConfiguredFXRate(ctx, store)
	cutoff7d := db.FormatUTCTime(nowUTC.Add(-7 * 24 * time.Hour))
	nowStr := db.FormatUTCTime(nowUTC)

	for i := range sups {
		if ctx.Err() != nil {
			break
		}
		sup := sups[i]
		if decKey, decErr := store.OpenSecret(sup.APIKey); decErr == nil {
			sup.APIKey = decKey
		} else {
			slog.Warn("decrypt supplier api_key failed in balance check", "supplier_id", sup.ID, "error", decErr)
			continue
		}
		if decCfg, decErr := store.OpenSupplierConfig(sup.ConfigJSON); decErr == nil {
			sup.ConfigJSON = decCfg
		} else {
			slog.Warn("decrypt supplier config_json failed in balance check", "supplier_id", sup.ID, "error", decErr)
			continue
		}

		adapter, aErr := BuildAdapter(&sup, opts...)
		if aErr != nil {
			report.Items = append(report.Items, SupplierBalanceItem{
				SupplierID:   sup.ID,
				SupplierName: sup.Name,
				Error:        aErr.Error(),
			})
			continue
		}
		if !adapter.Capabilities().Balance {
			continue
		}
		report.Checked++

		item := SupplierBalanceItem{
			SupplierID:   sup.ID,
			SupplierName: sup.Name,
		}

		bal, bErr := adapter.Balance(ctx)
		if bErr != nil || bal == nil || !bal.OK {
			errMsg := ""
			if bErr != nil {
				errMsg = bErr.Error()
			} else if bal != nil {
				errMsg = bal.Error
			} else {
				errMsg = "余额查询返回空响应"
			}
			item.Error = errMsg
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE suppliers
				SET last_checked_at = ?, last_status = 'error', last_error = ?, updated_at = ?
				WHERE id = ?
			`, nowStr, errMsg, nowStr, sup.ID); uErr != nil {
				slog.Warn("update supplier error status failed", "supplier_id", sup.ID, "error", uErr)
			}
			report.Items = append(report.Items, item)
			continue
		}

		balCurr := strings.ToUpper(strings.TrimSpace(bal.Currency))
		fxRate := 1.0
		if ga, ok := adapter.(*GenericHTTPAdapter); ok {
			if balCurr == "" {
				balCurr = ga.Currency()
			}
			fxRate = ga.FXRate()
			if balCurr != "CNY" {
				if _, hasExplicitFX := ToFloat(ga.ctx.Config["fx"]); !hasExplicitFX || fxRate <= 1.0 {
					fxRate = defaultFX
				}
			}
		} else {
			if balCurr == "" {
				balCurr = "CNY"
			}
			if balCurr != "CNY" {
				fxRate = defaultFX
			}
		}
		item.Currency = balCurr

		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE suppliers
			SET last_balance = ?, balance_currency = ?, last_checked_at = ?,
			    last_status = 'ok', last_error = '', updated_at = ?
			WHERE id = ?
		`, bal.Amount, balCurr, nowStr, nowStr, sup.ID); uErr != nil {
			slog.Warn("update supplier balance telemetry failed", "supplier_id", sup.ID, "error", uErr)
		}

		if bal.Amount == nil {
			report.Items = append(report.Items, item)
			continue
		}
		balAmt := *bal.Amount
		item.Balance = &balAmt
		balCNY := ConvertToCNY(balAmt, balCurr, fxRate)
		item.BalanceCNY = balCNY

		var spend7d float64
		if qErr := store.Reader().QueryRowContext(ctx, `
			SELECT COALESCE(SUM(f.cost_cny), 0)
			FROM fulfillments f
			LEFT JOIN orders o ON o.id = f.order_id
			WHERE f.supplier_id = ?
			  AND f.cost_cny > 0
			  AND f.status IN ('delivered', 'delivery_pending')
			  AND COALESCE(o.is_history, 0) = 0
			  AND COALESCE(NULLIF(TRIM(o.paid_at), ''), f.created_at) >= ?
		`, sup.ID, cutoff7d).Scan(&spend7d); qErr != nil {
			slog.Warn("query supplier 7d spend failed", "supplier_id", sup.ID, "error", qErr)
		}
		item.Spend7dCNY = Round2(spend7d)
		dailyAvg := spend7d / 7.0
		item.DailyAvgSpendCNY = Round2(dailyAvg)

		var estDaysRaw float64
		if dailyAvg > 0 {
			estDaysRaw = balCNY / dailyAvg
			rounded := Round2(estDaysRaw)
			item.EstimatedDays = &rounded
		}

		activeBound := countActiveProductsForSupplier(ctx, store, sup.ID)
		lowBalance := (dailyAvg > 0 && estDaysRaw < 3.0) || (balAmt <= 0 && activeBound > 0)
		item.LowBalance = lowBalance

		guardKey := fmt.Sprintf("supplier_balance:%d", sup.ID)
		if lowBalance {
			shouldSend := true
			if notifySvc != nil {
				shouldSend = notifySvc.AlertGuard().ShouldSend(guardKey)
			}
			if shouldSend {
				report.Alerts++
				if notifySvc != nil {
					estLabel := "0.0 天（余额已耗尽）"
					if item.EstimatedDays != nil {
						estLabel = fmt.Sprintf("%.1f 天", *item.EstimatedDays)
					}
					md := fmt.Sprintf(
						"**⚠️ 供货商余额低预警**\n> 供货商：%s (ID `%d`)\n> 当前余额：%.2f %s（约 ¥%.2f）\n> 近 7 日消耗：¥%.2f（日均 ¥%.2f/天）\n> 预计可用天数：%s（阈值 `< 3.0` 天）\n> 请及时充值，避免自动发货被前置拦截。",
						sup.Name, sup.ID, balAmt, balCurr, balCNY, item.Spend7dCNY, item.DailyAvgSpendCNY, estLabel,
					)
					ok, _ := notifySvc.Send(ctx, "supplier_low_balance", "⚠️ 供货商余额低预警", md, false)
					item.AlertSent = ok
				}
			}
		} else if balAmt > 0 && (dailyAvg <= 0 || estDaysRaw >= 3.0) {
			if notifySvc != nil {
				notifySvc.AlertGuard().Reset(guardKey)
			}
		}

		report.Items = append(report.Items, item)
	}

	return report, nil
}
