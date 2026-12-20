package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	NowFn           func() time.Time
	AIConfig        xianyu.AIConfig
	NotifySvc       *notify.Service
	GenerateCopyFn  CopyGeneratorFunc
	LinkExtractOpts LinkExtractOptions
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

// PresetTemplateInput configures idempotent creation of a reusable `listings` preset template.
type PresetTemplateInput struct {
	ProductID       int64
	AccountID       int64
	Title           string
	Description     string
	PriceCNY        float64
	ImagePaths      []string
	UseExactCopy    bool
	AIConfig        xianyu.AIConfig
	Opp             opportunityRow
	NowUTC          time.Time
	GenerateCopyFn  CopyGeneratorFunc
	LinkExtractOpts LinkExtractOptions
}

// EnsurePresetTemplateForProduct idempotently creates a `listings` preset template
// (`is_preset=1`, `status='preset'`) linked to ProductID:
//   - If a preset already exists for ProductID, returns (id, false, nil) without overwriting user edits.
//   - Copy passes compliance.ScanContentWithStore (warn is sanitized, block returns an error).
//   - ImagePaths only retains local `/uploads/autolist/` paths; remote URLs are dropped (never stolen).
func EnsurePresetTemplateForProduct(ctx context.Context, store *db.Store, in PresetTemplateInput) (int64, bool, error) {
	if store == nil || store.DB == nil {
		return 0, false, errors.New("store is nil")
	}
	if in.ProductID <= 0 {
		return 0, false, errors.New("invalid product_id")
	}

	var existingID int64
	if err := store.Reader().QueryRowContext(ctx, `
		SELECT id FROM listings WHERE product_id = ? AND is_preset = 1 ORDER BY id ASC LIMIT 1
	`, in.ProductID).Scan(&existingID); err == nil && existingID > 0 {
		return existingID, false, nil
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("check preset template for product %d: %w", in.ProductID, err)
	}

	accID := in.AccountID
	if accID <= 0 {
		resolved, found, err := resolvePresetAccountID(ctx, store)
		if err != nil {
			return 0, false, fmt.Errorf("resolve preset account: %w", err)
		}
		if !found {
			return 0, false, errors.New("no account available for preset template")
		}
		accID = resolved
	}

	title := strings.TrimSpace(in.Title)
	desc := strings.TrimSpace(in.Description)
	if !in.UseExactCopy || title == "" || desc == "" {
		linkOpts := in.LinkExtractOpts
		if linkOpts.ProxyURL == "" {
			linkOpts.ProxyURL = in.AIConfig.ProxyURL
		}
		extraCtx, _ := ExtractExternalLinksContext(ctx, in.Opp.description, linkOpts)
		styleRefs := loadStyleReferenceTemplates(ctx, store, in.ProductID)
		genFn := in.GenerateCopyFn
		if genFn == nil {
			genFn = GenerateStyledChineseListing
		}
		genTitle, genDesc, genErr := genFn(ctx, in.AIConfig, in.Opp, extraCtx, styleRefs)
		if genErr != nil {
			return 0, false, fmt.Errorf("生成中文模板文案失败（已跳过创建）: %w", genErr)
		}
		if title == "" {
			title = genTitle
		}
		if desc == "" {
			desc = genDesc
		}
	}
	title = truncateRunes(SanitizeListingText(title), 30)
	desc = SanitizeListingText(desc)
	if title == "" || desc == "" {
		return 0, false, errors.New("清洗后模板标题或详情为空")
	}
	if HasExcessiveUntranslatedEnglish(title, desc) {
		return 0, false, errors.New("模板文案含大段未翻译英文，已拒绝创建模板")
	}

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
		return 0, false, errors.New("模板文案未通过合规扫描")
	}

	localImgs := make([]string, 0, len(in.ImagePaths))
	for _, p := range in.ImagePaths {
		trimmed := strings.TrimSpace(p)
		if strings.HasPrefix(trimmed, "/uploads/autolist/") {
			localImgs = append(localImgs, trimmed)
		}
	}
	imgJSON := "[]"
	if len(localImgs) > 0 {
		if b, mErr := json.Marshal(localImgs); mErr == nil {
			imgJSON = string(b)
		}
	}

	price := in.PriceCNY
	if price <= 0 {
		price = in.Opp.suggestedPriceCNY
	}
	nowUTC := in.NowUTC
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	nowStr := db.FormatUTCTime(nowUTC)

	res, iErr := store.DB.ExecContext(ctx, `
		INSERT INTO listings (
			product_id, account_id, item_id, title, description, price, quantity,
			category_id, category_name, address_json, image_paths, shipping_method,
			status, is_preset, last_error, version, created_at, updated_at
		) VALUES (?, ?, '', ?, ?, ?, 1, '', '', '{}', ?, 'none', 'preset', 1, '', 0, ?, ?)
	`, in.ProductID, accID, title, desc, round2(price), imgJSON, nowStr, nowStr)
	if iErr != nil {
		return 0, false, fmt.Errorf("insert preset template for product %d: %w", in.ProductID, iErr)
	}
	newID, idErr := res.LastInsertId()
	if idErr != nil {
		return 0, false, fmt.Errorf("read inserted preset id: %w", idErr)
	}
	return newID, true, nil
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
		_, created, pErr := EnsurePresetTemplateForProduct(ctx, store, PresetTemplateInput{
			ProductID:       ruleRes.ProductID,
			AccountID:       presetAccID,
			PriceCNY:        opp.suggestedPriceCNY,
			AIConfig:        opts.AIConfig,
			Opp:             opp,
			NowUTC:          nowUTC,
			GenerateCopyFn:  opts.GenerateCopyFn,
			LinkExtractOpts: opts.LinkExtractOpts,
		})
		if pErr != nil {
			rep.PresetsSkipped++
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("SKU %s 模板生成跳过: %v", opp.upstreamSKU, pErr))
			continue
		}
		if created {
			rep.PresetsCreated++
		} else {
			rep.PresetsSkipped++
		}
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
