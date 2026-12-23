package autopilot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

var skuCodeSafeRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// BuildAutoSKUCode derives a deterministic, unique, <=64-char SKU code for an
// auto-created supplier fulfillment rule keyed by (supplierID, upstreamSKU).
func BuildAutoSKUCode(supplierID int64, upstreamSKU string) string {
	cleanSKU := strings.TrimSpace(upstreamSKU)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d::%s", supplierID, cleanSKU)))
	hashSuffix := strings.ToUpper(hex.EncodeToString(sum[:])[:8])

	prefix := fmt.Sprintf("AUTO-%d-", supplierID)
	tok := skuCodeSafeRe.ReplaceAllString(cleanSKU, "-")
	tok = strings.Trim(strings.ToUpper(tok), "-_")
	if tok == "" {
		tok = "SKU"
	}
	maxTok := 64 - len(prefix) - 1 - len(hashSuffix)
	if maxTok < 3 {
		maxTok = 3
	}
	if len(tok) > maxTok {
		tok = strings.TrimRight(tok[:maxTok], "-_")
		if tok == "" {
			tok = "SKU"
		}
	}
	return prefix + tok + "-" + hashSuffix
}

// ProductRuleResult describes the resolved or auto-created `products` fulfillment rule.
type ProductRuleResult struct {
	ProductID        int64
	SKUCode          string
	CreatedNew       bool
	DeactivateOnFail bool
}

// EnsureProductRuleForOpportunity idempotently resolves or atomically creates an active
// supplier-mode `products` fulfillment rule for opp BEFORE publishing to Xianyu, and
// backfills `opportunity_pool.product_id`.
//
// Template convention (`delivery_mode`, `delivery_template`) is cloned from an existing
// supplier-bound product row when present, otherwise defaulting to `supplier` / `{content}`.
func EnsureProductRuleForOpportunity(
	ctx context.Context,
	store *db.Store,
	opp opportunityRow,
	minProfitCNY float64,
	nowUTC time.Time,
) (*ProductRuleResult, error) {
	if store == nil || store.DB == nil {
		return nil, errors.New("database store is nil")
	}
	if opp.supplierID <= 0 {
		return nil, errors.New("缺少有效供货商 ID，无法自动创建发货规则")
	}
	upSKU := strings.TrimSpace(opp.upstreamSKU)
	if upSKU == "" {
		return nil, errors.New("缺少上游 SKU，无法自动创建发货规则")
	}
	if opp.costCNY <= 0 {
		return nil, errors.New("上游成本无效，无法自动创建发货规则")
	}
	if minProfitCNY < 0 {
		minProfitCNY = 0
	}

	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure stock ops migrations: %w", err)
	}
	if err := db.EnsurePhase2Migrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure phase2 migrations: %w", err)
	}
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	paramsJSON := normalizeSupplierParamsJSON(opp.supplierParamsJSON)
	autoSKU := BuildAutoSKUCode(opp.supplierID, upSKU)
	warrantyType := warrantyTypeForCategoryRisk(opp.categoryRisk)
	maxCostCNY := round2(opp.costCNY * 1.25)
	costCNY := round2(opp.costCNY)
	nowStr := db.FormatUTCTime(nowUTC)

	// Do all reads and writes on the single transaction connection to avoid SQLite :memory: self-deadlock.
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin ensure product rule tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Validate supplier exists and is enabled.
	var supEnabled int
	if err := tx.QueryRowContext(ctx, `SELECT enabled FROM suppliers WHERE id = ?`, opp.supplierID).Scan(&supEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("供货商 #%d 不存在，无法创建发货规则", opp.supplierID)
		}
		return nil, fmt.Errorf("check supplier %d: %w", opp.supplierID, err)
	}
	if supEnabled == 0 {
		return nil, fmt.Errorf("供货商 #%d 已停用，禁止自动创建发货规则", opp.supplierID)
	}

	// 2. If opportunity already carries product_id, verify it exists and is active.
	if opp.productID.Valid && opp.productID.Int64 > 0 {
		var (
			pid     int64
			skuCode string
			active  int
		)
		qErr := tx.QueryRowContext(ctx, `SELECT id, sku_code, active FROM products WHERE id = ?`, opp.productID.Int64).Scan(&pid, &skuCode, &active)
		if qErr == nil {
			if active == 0 {
				return nil, fmt.Errorf("已绑定的发货规则 #%d (%s) 处于停用状态，已中止上架", pid, skuCode)
			}
			if err := tx.Commit(); err != nil {
				return nil, fmt.Errorf("commit existing product rule tx: %w", err)
			}
			if bErr := store.EnsurePrimaryBindingFromProduct(ctx, pid); bErr != nil {
				return nil, fmt.Errorf("ensure primary binding for product %d: %w", pid, bErr)
			}
			return &ProductRuleResult{ProductID: pid, SKUCode: skuCode, CreatedNew: false, DeactivateOnFail: false}, nil
		}
		if !errors.Is(qErr, sql.ErrNoRows) {
			return nil, fmt.Errorf("query bound product %d: %w", opp.productID.Int64, qErr)
		}
	}

	// 3. Idempotent lookup by (supplier_id, upstream_sku) OR deterministic auto sku_code.
	var (
		existingID     int64
		existingSKU    string
		existingActive int
	)
	lookupErr := tx.QueryRowContext(ctx, `
		SELECT id, sku_code, active FROM products
		WHERE (supplier_id = ? AND upstream_sku = ?) OR sku_code = ?
		ORDER BY CASE WHEN active = 1 THEN 0 ELSE 1 END, id ASC
		LIMIT 1
	`, opp.supplierID, upSKU, autoSKU).Scan(&existingID, &existingSKU, &existingActive)
	if lookupErr == nil {
		deactivateOnFail := false
		if existingActive == 0 {
			// Only auto-reactivate rules originally created by autolist (AUTO-*).
			if existingSKU != autoSKU {
				return nil, fmt.Errorf("同上游 SKU 的手动发货规则 #%d (%s) 已被停用，已中止上架", existingID, existingSKU)
			}
			if _, uErr := tx.ExecContext(ctx, `
				UPDATE products
				SET active = 1,
				    default_price_cny = ?,
				    margin_guard = 1,
				    min_profit_cny = ?,
				    max_cost_cny = ?,
				    upstream_cost_cny = ?,
				    price_ref_cost_cny = ?,
				    warranty_type = ?,
				    auto_downshelf_on_oos = 1,
				    supplier_params_json = ?,
				    updated_at = ?
				WHERE id = ?
			`, round2(opp.suggestedPriceCNY), round2(minProfitCNY), maxCostCNY, costCNY, costCNY, warrantyType, paramsJSON, nowStr, existingID); uErr != nil {
				return nil, fmt.Errorf("reactivate auto product rule %d: %w", existingID, uErr)
			}
			deactivateOnFail = true
		}
		if _, uErr := tx.ExecContext(ctx, `
			UPDATE opportunity_pool SET product_id = ?, updated_at = ? WHERE id = ?
		`, existingID, nowStr, opp.id); uErr != nil {
			return nil, fmt.Errorf("backfill opportunity_pool.product_id: %w", uErr)
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit reused product rule tx: %w", err)
		}
		if bErr := store.EnsurePrimaryBindingFromProduct(ctx, existingID); bErr != nil {
			return nil, fmt.Errorf("ensure primary binding for product %d: %w", existingID, bErr)
		}
		return &ProductRuleResult{
			ProductID:        existingID,
			SKUCode:          existingSKU,
			CreatedNew:       false,
			DeactivateOnFail: deactivateOnFail,
		}, nil
	}
	if !errors.Is(lookupErr, sql.ErrNoRows) {
		return nil, fmt.Errorf("lookup existing supplier product: %w", lookupErr)
	}

	// 4. Read existing supplier-bound product as delivery_mode / delivery_template template.
	deliveryMode := "supplier"
	deliveryTemplate := "{content}"
	var tplMode, tplText string
	if tplErr := tx.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(TRIM(delivery_mode), ''), 'supplier'),
		       COALESCE(NULLIF(TRIM(delivery_template), ''), '{content}')
		FROM products
		WHERE LOWER(delivery_mode) = 'supplier' AND supplier_id IS NOT NULL
		ORDER BY active DESC, id ASC
		LIMIT 1
	`).Scan(&tplMode, &tplText); tplErr == nil {
		if strings.EqualFold(tplMode, "supplier") {
			deliveryMode = "supplier"
		}
		if strings.TrimSpace(tplText) != "" {
			deliveryTemplate = tplText
		}
	}

	prodName := truncateRunes(strings.TrimSpace(opp.title), 200)
	if prodName == "" {
		prodName = autoSKU
	}

	// 5. Insert active supplier fulfillment rule with full Phase 0/A guardrails.
	insRes, insErr := tx.ExecContext(ctx, `
		INSERT INTO products (
			sku_code, name, description, default_price_cny, delivery_mode, delivery_template,
			title_keywords_json, image_paths, supplier_id, upstream_sku, supplier_params_json,
			margin_guard, min_profit_cny, max_cost_cny, upstream_cost_cny, price_ref_cost_cny,
			low_stock_alert, low_stock_threshold, active, warranty_type, auto_downshelf_on_oos,
			created_at, updated_at
		) VALUES (
			?, ?, ?, ?, ?, ?,
			'[]', '[]', ?, ?, ?,
			1, ?, ?, ?, ?,
			3, 5, 1, ?, 1,
			?, ?
		)
	`, autoSKU, prodName, strings.TrimSpace(opp.description), round2(opp.suggestedPriceCNY),
		deliveryMode, deliveryTemplate, opp.supplierID, upSKU, paramsJSON,
		round2(minProfitCNY), maxCostCNY, costCNY, costCNY, warrantyType,
		nowStr, nowStr,
	)
	if insErr != nil {
		return nil, fmt.Errorf("insert auto product rule %s: %w", autoSKU, insErr)
	}
	newPID, idErr := insRes.LastInsertId()
	if idErr != nil || newPID <= 0 {
		return nil, fmt.Errorf("read inserted auto product rule id: %w", idErr)
	}

	// 6. Backfill opportunity_pool.product_id atomically.
	if _, uErr := tx.ExecContext(ctx, `
		UPDATE opportunity_pool SET product_id = ?, updated_at = ? WHERE id = ?
	`, newPID, nowStr, opp.id); uErr != nil {
		return nil, fmt.Errorf("backfill opportunity_pool.product_id: %w", uErr)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit new product rule tx: %w", err)
	}
	if bErr := store.EnsurePrimaryBindingFromProduct(ctx, newPID); bErr != nil {
		return nil, fmt.Errorf("ensure primary binding for product %d: %w", newPID, bErr)
	}

	return &ProductRuleResult{
		ProductID:        newPID,
		SKUCode:          autoSKU,
		CreatedNew:       true,
		DeactivateOnFail: true,
	}, nil
}

// DeactivateOrphanProductRule sets active=0 on an auto-created product rule whose publish failed,
// ensuring no active orphan fulfillment rule remains behind.
func DeactivateOrphanProductRule(ctx context.Context, store *db.Store, productID int64, nowUTC time.Time) {
	if store == nil || store.DB == nil || productID <= 0 {
		return
	}
	dCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := store.DB.ExecContext(dCtx, `
		UPDATE products SET active = 0, updated_at = ? WHERE id = ?
	`, db.FormatUTCTime(nowUTC), productID); err != nil {
		slog.Warn("deactivate orphan auto-created product rule failed", "product_id", productID, "error", err)
	}
}

func warrantyTypeForCategoryRisk(risk string) string {
	switch risk {
	case CategoryRiskSafe:
		return "full_period"
	default:
		// account, edu, and unknown conservatively use first_login warranty.
		return "first_login"
	}
}

func normalizeSupplierParamsJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || m == nil {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}
