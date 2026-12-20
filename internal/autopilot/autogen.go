package autopilot

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// AutogenOptions configures automatic creation of `products` rules and `listings` presets.
type AutogenOptions struct {
	NowFn     func() time.Time
	AIConfig  xianyu.AIConfig
	NotifySvc *notify.Service
}

// AutogenReport summarizes one rule + preset auto-generation pass.
type AutogenReport struct {
	RulesCreated   int      `json:"rules_created"`
	RulesReused    int      `json:"rules_reused"`
	PresetsCreated int      `json:"presets_created"`
	PresetsSkipped int      `json:"presets_skipped"`
	CapReached     bool     `json:"cap_reached,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`
}

// AutoGenerateRulesAndPresets creates active supplier-mode `products` fulfillment rules
// (reusing EnsureProductRuleForOpportunity & AUTO-* idempotent sku_code) and matching
// `listings` preset templates (is_preset=1, status='preset', empty image_paths so images
// are never stolen) for eligible candidate SKUs when `rules_autogen_enabled=true`.
func AutoGenerateRulesAndPresets(ctx context.Context, store *db.Store, opts AutogenOptions) (*AutogenReport, error) {
	rep := &AutogenReport{}
	if store == nil || store.DB == nil {
		return rep, fmt.Errorf("store is nil")
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return rep, fmt.Errorf("ensure autopilot migrations: %w", err)
	}
	cfg, err := store.GetAutolistConfig(ctx)
	if err != nil {
		return rep, fmt.Errorf("read autolist config: %w", err)
	}
	if !cfg.RulesAutogenEnabled {
		return rep, nil
	}

	nowUTC := db.NowUTC()
	if opts.NowFn != nil {
		nowUTC = opts.NowFn().UTC()
	}
	nowStr := db.FormatUTCTime(nowUTC)

	unboundAutoCount, err := countUnboundAutoRules(ctx, store)
	if err != nil {
		return rep, err
	}

	candidates, err := loadAutogenCandidates(ctx, store)
	if err != nil {
		return rep, err
	}
	if len(candidates) == 0 {
		return rep, nil
	}

	presetAccID, hasPresetAcc, accErr := resolvePresetAccountID(ctx, store)
	if accErr != nil {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("查询账号失败（跳过模板生成）: %v", accErr))
	} else if !hasPresetAcc {
		rep.Warnings = append(rep.Warnings, "暂无闲鱼账号，已跳过商品模板自动生成（仅生成发货规则）")
	}

	for _, opp := range candidates {
		if ctx.Err() != nil {
			break
		}
		if rep.RulesCreated >= cfg.RulesAutogenBatchCap {
			rep.CapReached = true
			break
		}

		// If this opportunity doesn't already have an active rule, check total unbound auto cap first.
		alreadyBound, bErr := hasActiveSupplierRule(ctx, store, opp.supplierID, opp.upstreamSKU, opp.productID)
		if bErr != nil {
			return rep, bErr
		}
		if !alreadyBound && unboundAutoCount >= cfg.RulesAutogenTotalCap {
			rep.CapReached = true
			break
		}

		ruleRes, rErr := EnsureProductRuleForOpportunity(ctx, store, opp, cfg.MinProfitCNY, nowUTC)
		if rErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("SKU %s 自动建规则跳过: %v", opp.upstreamSKU, rErr))
			continue
		}
		if ruleRes.CreatedNew {
			rep.RulesCreated++
			unboundAutoCount++
		} else {
			rep.RulesReused++
		}

		if !hasPresetAcc {
			rep.PresetsSkipped++
			continue
		}
		hasPreset, pErr := productHasPresetTemplate(ctx, store, ruleRes.ProductID)
		if pErr != nil {
			return rep, pErr
		}
		if hasPreset {
			// Idempotent: never overwrite a user-modified or existing preset template.
			rep.PresetsSkipped++
			continue
		}

		title, desc := buildAutolistCopy(ctx, opts.AIConfig, opp)
		scanRes, sErr := compliance.ScanContentWithStore(ctx, store, title, desc)
		if sErr != nil {
			scanRes = compliance.ScanContent(title, desc)
		}
		if scanRes.Verdict == compliance.VerdictWarn {
			title = truncateRunes(scanRes.SanitizedTitle, 30)
			desc = scanRes.SanitizedDescription
			scanRes, sErr = compliance.ScanContentWithStore(ctx, store, title, desc)
			if sErr != nil {
				scanRes = compliance.ScanContent(title, desc)
			}
		}
		if !scanRes.Passed || scanRes.Verdict == compliance.VerdictBlock {
			rep.PresetsSkipped++
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("SKU %s 模板文案未通过合规扫描，已跳过模板生成", opp.upstreamSKU))
			continue
		}

		// Intentionally leave image_paths empty ('[]') so sellers upload original images; never steal images.
		if _, iErr := store.DB.ExecContext(ctx, `
			INSERT INTO listings (
				product_id, account_id, item_id, title, description, price, quantity,
				category_id, category_name, address_json, image_paths, shipping_method,
				status, is_preset, last_error, version, created_at, updated_at
			) VALUES (?, ?, '', ?, ?, ?, 1, '', '', '{}', '[]', 'none', 'preset', 1, '', 0, ?, ?)
		`, ruleRes.ProductID, presetAccID, title, desc, round2(opp.suggestedPriceCNY), nowStr, nowStr); iErr != nil {
			return rep, fmt.Errorf("insert preset template for product %d: %w", ruleRes.ProductID, iErr)
		}
		rep.PresetsCreated++
	}

	if rep.RulesCreated > 0 || rep.PresetsCreated > 0 {
		detail := fmt.Sprintf("自动生成发货规则 %d 条（复用 %d 条）、商品模板 %d 份（跳过 %d 份）",
			rep.RulesCreated, rep.RulesReused, rep.PresetsCreated, rep.PresetsSkipped)
		if lErr := store.LogAudit(ctx, "autopilot", "rules.autogen", detail); lErr != nil {
			slog.Warn("log rules.autogen audit failed", "error", lErr)
		}
		if opts.NotifySvc != nil {
			opts.NotifySvc.SendInternalOnly(ctx, "rules_autogen", "上游可售商品已自动建规则与模板", detail)
		}
	}
	return rep, nil
}

func countUnboundAutoRules(ctx context.Context, store *db.Store) (int, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM products p
		WHERE p.sku_code LIKE 'AUTO-%'
		  AND p.active = 1
		  AND p.archived_at IS NULL
		  AND NOT EXISTS (
		      SELECT 1 FROM platform_items pi
		      WHERE pi.product_id = p.id AND LOWER(pi.status) = 'online'
		  )
	`).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("count unbound auto rules: %w", err)
	}
	return cnt, nil
}

func loadAutogenCandidates(ctx context.Context, store *db.Store) ([]opportunityRow, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, supplier_id, upstream_sku, COALESCE(supplier_params_json, '{}'), product_id,
		       title, COALESCE(description, ''), COALESCE(image_url, ''), category_key, category_risk,
		       cost_cny, suggested_price_cny, compliance_status, score
		FROM opportunity_pool
		WHERE status = 'candidate'
		  AND in_stock = 1
		  AND cost_cny > 0
		  AND compliance_status != 'block'
		ORDER BY score DESC, id ASC
		LIMIT 200
	`)
	if err != nil {
		return nil, fmt.Errorf("query autogen candidates: %w", err)
	}
	defer rows.Close()
	var out []opportunityRow
	for rows.Next() {
		var o opportunityRow
		if scanErr := rows.Scan(
			&o.id, &o.supplierID, &o.upstreamSKU, &o.supplierParamsJSON, &o.productID,
			&o.title, &o.description, &o.imageURL, &o.categoryKey, &o.categoryRisk,
			&o.costCNY, &o.suggestedPriceCNY, &o.complianceStatus, &o.score,
		); scanErr != nil {
			return nil, fmt.Errorf("scan autogen candidate: %w", scanErr)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func hasActiveSupplierRule(ctx context.Context, store *db.Store, supID int64, upSKU string, prodID sql.NullInt64) (bool, error) {
	if prodID.Valid && prodID.Int64 > 0 {
		var active int
		if err := store.Reader().QueryRowContext(ctx, `SELECT active FROM products WHERE id = ?`, prodID.Int64).Scan(&active); err == nil && active == 1 {
			return true, nil
		}
	}
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM products
		WHERE (supplier_id = ? AND upstream_sku = ?) OR sku_code = ?
	`, supID, strings.TrimSpace(upSKU), BuildAutoSKUCode(supID, upSKU)).Scan(&cnt); err != nil {
		return false, fmt.Errorf("check existing supplier rule: %w", err)
	}
	return cnt > 0, nil
}

func productHasPresetTemplate(ctx context.Context, store *db.Store, productID int64) (bool, error) {
	var cnt int
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM listings WHERE product_id = ? AND is_preset = 1
	`, productID).Scan(&cnt); err != nil {
		return false, fmt.Errorf("check preset template for product %d: %w", productID, err)
	}
	return cnt > 0, nil
}

func resolvePresetAccountID(ctx context.Context, store *db.Store) (int64, bool, error) {
	var id int64
	err := store.Reader().QueryRowContext(ctx, `
		SELECT id FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel'
		ORDER BY id ASC LIMIT 1
	`).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if err != sql.ErrNoRows {
		return 0, false, err
	}
	err2 := store.Reader().QueryRowContext(ctx, `SELECT id FROM accounts ORDER BY id ASC LIMIT 1`).Scan(&id)
	if err2 == nil {
		return id, true, nil
	}
	if err2 == sql.ErrNoRows {
		return 0, false, nil
	}
	return 0, false, err2
}
