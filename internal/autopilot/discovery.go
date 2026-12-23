package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
	"github.com/wrs0918/xyhub/internal/watchdog"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

// MarketProvider abstracts Xianyu peer search for opportunity discovery and testing.
type MarketProvider interface {
	Search(ctx context.Context, keyword string) ([]xianyu.MarketItem, xianyu.PriceReferenceResult, error)
}

// CatalogFetcher overrides upstream catalog loading in tests.
type CatalogFetcher func(ctx context.Context, sup *db.Supplier) ([]types.UpstreamProduct, error)

// ComplianceScanner overrides compliance scanning in tests.
type ComplianceScanner func(ctx context.Context, title, description string) (compliance.ScanResult, error)

// DiscoveryOptions configures one opportunity discovery run.
type DiscoveryOptions struct {
	Market         MarketProvider
	FetchCatalog   CatalogFetcher
	ComplianceScan ComplianceScanner
	SupplierOpts   []suppliers.BuildOption
	MaxPerSupplier int
	RiskGuard      *xianyu.RiskGuard
	NotifySvc      *notify.Service
	AIConfig       xianyu.AIConfig
	StaticRoot     string
}

// DiscoveryReport summarizes an opportunity discovery scan.
type DiscoveryReport struct {
	Scanned        int      `json:"scanned"`
	Candidates     int      `json:"candidates"`
	Rejected       int      `json:"rejected"`
	Blacklisted    int      `json:"blacklisted"`
	Promoted       int      `json:"promoted"`
	RulesCreated   int      `json:"rules_created"`
	PresetsCreated int      `json:"presets_created"`
	Warnings       []string `json:"warnings,omitempty"`
	DurationMS     int64    `json:"duration_ms"`
}

// XianyuMarketProvider queries Xianyu PC search MTOP API with RiskGuard read throttling.
type XianyuMarketProvider struct {
	Store     *db.Store
	AccountID int64
	Cookie    string
	RiskGuard *xianyu.RiskGuard
	MTOPOpts  *xianyu.MTOPOptions
}

// Search queries Xianyu for peer listings matching keyword.
func (p *XianyuMarketProvider) Search(ctx context.Context, keyword string) ([]xianyu.MarketItem, xianyu.PriceReferenceResult, error) {
	if p == nil || strings.TrimSpace(p.Cookie) == "" {
		return nil, xianyu.PriceReferenceResult{}, fmt.Errorf("no valid xianyu account cookie for market search")
	}
	if p.RiskGuard != nil && p.AccountID > 0 {
		if err := p.RiskGuard.EnforceAccountReadRateLimit(ctx, p.AccountID, 500*time.Millisecond); err != nil {
			return nil, xianyu.PriceReferenceResult{}, err
		}
	}
	opts := p.MTOPOpts
	if opts == nil && p.Store != nil && p.AccountID > 0 {
		opts = &xianyu.MTOPOptions{
			OnCookieUpdate: xianyu.MakeCookieUpdater(p.Store, p.AccountID),
		}
	}
	return xianyu.SearchMarketItems(ctx, p.Cookie, keyword, 1, 20, opts)
}

type existingOppState struct {
	id              int64
	status          string
	listedItemID    string
	productID       sql.NullInt64
	violationReason string
}

// DiscoverOpportunities scans enabled upstream supplier catalogs, pulls peer demand signals
// and refund history, scores every SKU, and upserts rows into `opportunity_pool`.
func DiscoverOpportunities(ctx context.Context, store *db.Store, opts DiscoveryOptions) (*DiscoveryReport, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("database store is nil")
	}
	started := time.Now()
	if err := db.EnsureAutopilotMigrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure autopilot migrations: %w", err)
	}

	cfg, err := store.GetAutolistConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load autolist config: %w", err)
	}
	maxPerSupplier := opts.MaxPerSupplier
	if maxPerSupplier <= 0 {
		maxPerSupplier = 50
	}

	report := &DiscoveryReport{}

	// 1. Load category blacklist (close rows immediately).
	blacklistedCats, err := loadCategoryBlacklist(ctx, store)
	if err != nil {
		return nil, err
	}

	// 2. Load existing opportunity_pool state (close rows immediately).
	existingOpps, err := loadExistingOpps(ctx, store)
	if err != nil {
		return nil, err
	}

	// 3. Load historical refund stats from orders + fulfillments + products.
	skuRefunds, supRefunds, err := loadHistoricalRefundStats(ctx, store)
	if err != nil {
		return nil, err
	}

	// 4. Promote probation items that have >=1 non-refunded order and zero violations.
	promoted, pErr := promoteGraduatedProbationItems(ctx, store, blacklistedCats)
	if pErr != nil {
		return nil, pErr
	}
	report.Promoted = promoted

	// 5. Load enabled suppliers (decrypt secrets after closing rows or inline without nested DB calls).
	sups, err := loadEnabledSuppliers(ctx, store)
	if err != nil {
		return nil, err
	}

	// 6. Optional fallback MarketProvider from first enabled Xianyu account if none injected.
	market := opts.Market
	if market == nil {
		accID, cookie, found, accErr := firstEnabledXianyuAccount(ctx, store)
		if accErr != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("读取闲鱼账号用于同行搜索失败: %v", accErr))
		} else if found {
			market = &XianyuMarketProvider{
				Store:     store,
				AccountID: accID,
				Cookie:    cookie,
				RiskGuard: opts.RiskGuard,
			}
		} else {
			report.Warnings = append(report.Warnings, "无可用闲鱼账号 Cookie，同行需求信号暂为空（相关 SKU 将被硬条件暂缓）")
		}
	}

	scanFn := opts.ComplianceScan
	if scanFn == nil {
		scanFn = func(c context.Context, title, desc string) (compliance.ScanResult, error) {
			return compliance.ScanContentWithStore(c, store, title, desc)
		}
	}

	fetchFn := opts.FetchCatalog
	if fetchFn == nil {
		fetchFn = func(c context.Context, sup *db.Supplier) ([]types.UpstreamProduct, error) {
			adp, adpErr := suppliers.BuildAdapter(sup, opts.SupplierOpts...)
			if adpErr != nil {
				return nil, adpErr
			}
			if !adp.Capabilities().Catalog {
				return nil, nil
			}
			return adp.ListProducts(c)
		}
	}

	// Map already-bound (supplier_id, upstream_sku) -> product_id (close rows immediately).
	boundProducts, err := loadBoundProductIDs(ctx, store)
	if err != nil {
		return nil, err
	}

	riskHalted := false
	nowStr := db.FormatUTCTime(db.NowUTC())

	for _, sup := range sups {
		if ctx.Err() != nil {
			break
		}
		prods, fetchErr := fetchFn(ctx, sup)
		if fetchErr != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("供货商 %s 拉取目录失败: %v", sup.Name, fetchErr))
			continue
		}
		if len(prods) == 0 {
			continue
		}
		// Update upstream_gone tracking against the FULL catalog returned before MaxPerSupplier truncation.
		syncCatalogGoneState(ctx, store, sup.ID, prods, db.NowUTC())
		if len(prods) > maxPerSupplier {
			prods = prods[:maxPerSupplier]
		}

		for _, up := range prods {
			if ctx.Err() != nil {
				break
			}
			sku := strings.TrimSpace(up.SKU)
			if sku == "" {
				continue
			}
			report.Scanned++

			oppKey := fmt.Sprintf("%d::%s", sup.ID, sku)
			existing := existingOpps[oppKey]
			skuBlacklisted := existing.status == StatusBlacklisted

			title := strings.TrimSpace(up.Name)
			if title == "" {
				title = sku
			}
			desc := strings.TrimSpace(up.Description)
			if desc == "" {
				desc = strings.TrimSpace(up.DeliveryInstructions)
			}

			catKey, catRisk := ClassifyCategoryRisk(up.Category, title, desc, up.DeliveryType)
			catBlacklisted := blacklistedCats[catKey]

			costCNY := 0.0
			if up.PriceCNY != nil && *up.PriceCNY > 0 {
				costCNY = *up.PriceCNY
			}
			inStock := true
			if up.InStock != nil {
				inStock = *up.InStock
			} else if up.Stock != nil {
				inStock = *up.Stock > 0
			}

			// Peer search signal (best effort; halt searches immediately on RGV587).
			var (
				peerCount    int
				peerWantSum  int
				peerMedian   float64
				peerSuggest  float64
			)
			searchKW := buildPeerSearchKeyword(title)
			skipForDelivery := up.RequiresEmail || (up.AutoDelivery != nil && !*up.AutoDelivery) || isUpstreamTestSKU(title)
			if market != nil && !riskHalted && !catBlacklisted && !skuBlacklisted && inStock && !skipForDelivery && searchKW != "" {
				peers, ref, sErr := market.Search(ctx, searchKW)
				if sErr != nil {
					if IsRiskError(sErr.Error()) {
						riskHalted = true
						report.Warnings = append(report.Warnings, fmt.Sprintf("同行搜索触发风控已中止后续搜索: %v", sErr))
					} else {
						report.Warnings = append(report.Warnings, fmt.Sprintf("搜索「%s」同行失败: %v", searchKW, sErr))
					}
				} else {
					filtered := xianyu.FilterPeerItems(peers)
					peerCount = len(filtered)
					for _, pf := range filtered {
						peerWantSum += pf.WantCount
					}
					if ref.MedianPriceCNY != nil {
						peerMedian = *ref.MedianPriceCNY
					}
					if ref.SuggestedPriceCNY != nil {
						peerSuggest = *ref.SuggestedPriceCNY
					}
				}
			}

			scanRes, cErr := scanFn(ctx, title, desc)
			if cErr != nil {
				slog.Warn("autopilot compliance scan fallback to default rules", "supplier_id", sup.ID, "sku", sku, "error", cErr)
				scanRes = compliance.ScanContent(title, desc)
			}

			sr := skuRefunds[oppKey]
			srSup := supRefunds[sup.ID]
			sr.SupplierOrders = srSup.SupplierOrders
			sr.SupplierRefunds = srSup.SupplierRefunds

			scored := ScoreCandidate(ScorecardInput{
				Config:              cfg,
				SupplierID:          sup.ID,
				UpstreamSKU:         sku,
				Title:               title,
				Description:         desc,
				Category:            up.Category,
				DeliveryType:        up.DeliveryType,
				CostCNY:             costCNY,
				Stock:               up.Stock,
				InStock:             inStock,
				PeerCount:           peerCount,
				PeerMedianPriceCNY:  peerMedian,
				PeerSuggestedCNY:    peerSuggest,
				PeerWantSum:         peerWantSum,
				RequiresEmail:       up.RequiresEmail,
				AutoDelivery:        up.AutoDelivery,
				RefundStats:         sr,
				Compliance:          &scanRes,
				CategoryBlacklisted: catBlacklisted,
				SKUBlacklisted:      skuBlacklisted,
			})

			finalStatus := scored.Status
			// Preserve terminal/active statuses so discovery never un-blacklists or re-lists an item.
			switch existing.status {
			case StatusBlacklisted:
				finalStatus = StatusBlacklisted
			case StatusListed:
				finalStatus = StatusListed
			case StatusProbation:
				finalStatus = StatusProbation
			}

			switch finalStatus {
			case StatusCandidate:
				report.Candidates++
			case StatusBlacklisted:
				report.Blacklisted++
			case StatusRejected:
				report.Rejected++
			}

			breakdownBytes, _ := json.Marshal(scored.Breakdown)
			var prodIDArg any
			if pid, ok := boundProducts[oppKey]; ok && pid > 0 {
				prodIDArg = pid
			} else if existing.productID.Valid && existing.productID.Int64 > 0 {
				prodIDArg = existing.productID.Int64
			}
			var stockArg any
			if up.Stock != nil {
				stockArg = *up.Stock
			}
			var medianArg any
			if peerMedian > 0 {
				medianArg = round2(peerMedian)
			}
			inStockInt := 0
			if inStock {
				inStockInt = 1
			}

			if _, uErr := store.DB.ExecContext(ctx, `
				INSERT INTO opportunity_pool (
					channel, supplier_id, upstream_sku, product_id, title, description, image_url,
					category_key, category_risk, cost_cny, suggested_price_cny, est_net_profit_cny,
					est_margin_pct, refund_risk_cny, demand_score, upstream_stock, in_stock,
					peer_count, peer_median_price_cny, peer_want_sum, compliance_status,
					score, score_breakdown_json, status, reject_reason, created_at, updated_at
				) VALUES (
					'xianyu', ?, ?, ?, ?, ?, ?,
					?, ?, ?, ?, ?,
					?, ?, ?, ?, ?,
					?, ?, ?, ?,
					?, ?, ?, ?, ?, ?
				)
				ON CONFLICT(supplier_id, upstream_sku) DO UPDATE SET
					product_id = COALESCE(excluded.product_id, opportunity_pool.product_id),
					title = excluded.title,
					description = excluded.description,
					image_url = CASE WHEN excluded.image_url != '' THEN excluded.image_url ELSE opportunity_pool.image_url END,
					category_key = excluded.category_key,
					category_risk = excluded.category_risk,
					cost_cny = excluded.cost_cny,
					suggested_price_cny = excluded.suggested_price_cny,
					est_net_profit_cny = excluded.est_net_profit_cny,
					est_margin_pct = excluded.est_margin_pct,
					refund_risk_cny = excluded.refund_risk_cny,
					demand_score = excluded.demand_score,
					upstream_stock = excluded.upstream_stock,
					in_stock = excluded.in_stock,
					peer_count = excluded.peer_count,
					peer_median_price_cny = excluded.peer_median_price_cny,
					peer_want_sum = excluded.peer_want_sum,
					compliance_status = excluded.compliance_status,
					score = excluded.score,
					score_breakdown_json = excluded.score_breakdown_json,
					status = CASE
						WHEN opportunity_pool.status IN ('blacklisted', 'listed', 'probation') THEN opportunity_pool.status
						WHEN opportunity_pool.status = 'rejected' AND COALESCE(opportunity_pool.image_fail_count, 0) >= 4 AND excluded.status = 'candidate' THEN opportunity_pool.status
						ELSE excluded.status
					END,
					reject_reason = CASE
						WHEN opportunity_pool.status IN ('blacklisted', 'listed', 'probation') THEN opportunity_pool.reject_reason
						WHEN opportunity_pool.status = 'rejected' AND COALESCE(opportunity_pool.image_fail_count, 0) >= 4 AND excluded.status = 'candidate' THEN opportunity_pool.reject_reason
						WHEN opportunity_pool.status = 'candidate' AND COALESCE(opportunity_pool.image_fail_count, 0) > 0 AND excluded.status = 'candidate' THEN opportunity_pool.reject_reason
						ELSE excluded.reject_reason
					END,
					updated_at = excluded.updated_at
			`,
				sup.ID, sku, prodIDArg, title, desc, strings.TrimSpace(up.ImageURL),
				catKey, catRisk, round2(costCNY), scored.SuggestedPriceCNY, scored.EstNetProfitCNY,
				scored.EstMarginPct, scored.RefundRiskCNY, scored.DemandScore, stockArg, inStockInt,
				peerCount, medianArg, peerWantSum, scored.ComplianceStatus,
				scored.Score, string(breakdownBytes), finalStatus, scored.RejectReason, nowStr, nowStr,
			); uErr != nil {
				return nil, fmt.Errorf("upsert opportunity_pool (%d, %s): %w", sup.ID, sku, uErr)
			}
		}
	}

	// Ensure any newly shipped built-in compliance rules are seeded before scanning.
	if cErr := compliance.EnsureDefaultRules(ctx, store); cErr != nil {
		slog.Warn("ensure default compliance rules before discovery failed", "error", cErr)
	}

	// Re-evaluate existing candidate/rejected rows against latest compliance rules
	// (e.g. newly added Proxy redlines must downgrade existing candidates to block).
	if reBlocked, reErr := ReevaluateExistingCompliance(ctx, store, scanFn); reErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("存量机会池合规重扫失败: %v", reErr))
	} else if reBlocked > 0 {
		slog.Info("reevaluated existing opportunity_pool compliance", "newly_blocked", reBlocked)
	}

	// Recover image-failed rejected entries once the seller adds a local image to their preset template.
	if recCnt, recErr := RecoverImageFailedCandidates(ctx, store, opts.StaticRoot); recErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("检查模板补图恢复失败: %v", recErr))
	} else if recCnt > 0 {
		slog.Info("recovered image-failed opportunities after local preset image added", "count", recCnt)
	}

	// Requirement 2: Auto-generate fulfillment rules + preset templates for eligible candidates when enabled.
	if agRep, agErr := AutoGenerateRulesAndPresets(ctx, store, AutogenOptions{
		AIConfig:  opts.AIConfig,
		NotifySvc: opts.NotifySvc,
	}); agErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("自动生成规则/模板失败: %v", agErr))
	} else if agRep != nil {
		report.RulesCreated = agRep.RulesCreated
		report.PresetsCreated = agRep.PresetsCreated
		report.Warnings = append(report.Warnings, agRep.Warnings...)
	}

	report.DurationMS = time.Since(started).Milliseconds()
	if logErr := store.LogAudit(ctx, "autopilot", "autolist.scan", fmt.Sprintf(
		"扫描 %d 个上游 SKU：候选 %d，拦截 %d，黑名单 %d，试水转正 %d，自动建规则 %d，自动建模板 %d",
		report.Scanned, report.Candidates, report.Rejected, report.Blacklisted, report.Promoted,
		report.RulesCreated, report.PresetsCreated,
	)); logErr != nil {
		slog.Warn("log autolist scan audit failed", "error", logErr)
	}
	return report, nil
}

func syncCatalogGoneState(ctx context.Context, store *db.Store, supplierID int64, catalog []types.UpstreamProduct, nowUTC time.Time) {
	// Only SKU presence matters for upstream_gone tracking: temporary OOS (present in catalog
	// with stock=0) is NOT "gone" and must reset any accumulated gone streak.
	catalogPresent := make(map[string]bool, len(catalog))
	for _, p := range catalog {
		sku := strings.TrimSpace(p.SKU)
		if sku == "" {
			continue
		}
		catalogPresent[sku] = true
	}
	type ruleRef struct {
		id  int64
		sku string
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, upstream_sku FROM products
		WHERE active = 1 AND archived_at IS NULL AND LOWER(delivery_mode) = 'supplier'
		  AND supplier_id = ? AND TRIM(upstream_sku) != ''
	`, supplierID)
	if err != nil {
		return
	}
	var refs []ruleRef
	for rows.Next() {
		var r ruleRef
		if rows.Scan(&r.id, &r.sku) == nil {
			refs = append(refs, r)
		}
	}
	_ = rows.Close()
	for _, r := range refs {
		if catalogPresent[strings.TrimSpace(r.sku)] {
			watchdog.ResetUpstreamGone(ctx, store, r.id)
		} else {
			watchdog.RecordUpstreamGone(ctx, store, r.id, nowUTC)
		}
	}
}

func buildPeerSearchKeyword(title string) string {
	clean := strings.TrimSpace(leadingTagRe.ReplaceAllString(strings.TrimSpace(title), ""))
	clean = strings.ReplaceAll(clean, "\n", " ")
	runes := []rune(clean)
	if len(runes) > 20 {
		clean = strings.TrimSpace(string(runes[:20]))
	}
	return clean
}

func loadCategoryBlacklist(ctx context.Context, store *db.Store) (map[string]bool, error) {
	out := make(map[string]bool)
	rows, err := store.Reader().QueryContext(ctx, `SELECT category_key FROM category_blacklist`)
	if err != nil {
		return nil, fmt.Errorf("query category_blacklist: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if scanErr := rows.Scan(&key); scanErr != nil {
			return nil, fmt.Errorf("scan category_blacklist: %w", scanErr)
		}
		if k := normalizeCategoryKey(key); k != "" {
			out[k] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate category_blacklist: %w", err)
	}
	return out, nil
}

func loadExistingOpps(ctx context.Context, store *db.Store) (map[string]existingOppState, error) {
	out := make(map[string]existingOppState)
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, supplier_id, upstream_sku, status, COALESCE(listed_item_id, ''), product_id, COALESCE(violation_reason, '')
		FROM opportunity_pool
	`)
	if err != nil {
		return nil, fmt.Errorf("query existing opportunity_pool: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			supID int64
			sku   string
			st    existingOppState
		)
		if scanErr := rows.Scan(&st.id, &supID, &sku, &st.status, &st.listedItemID, &st.productID, &st.violationReason); scanErr != nil {
			return nil, fmt.Errorf("scan opportunity_pool: %w", scanErr)
		}
		out[fmt.Sprintf("%d::%s", supID, strings.TrimSpace(sku))] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate opportunity_pool: %w", err)
	}
	return out, nil
}

func loadHistoricalRefundStats(ctx context.Context, store *db.Store) (skuStats map[string]RefundStats, supStats map[int64]RefundStats, err error) {
	skuStats = make(map[string]RefundStats)
	supStats = make(map[int64]RefundStats)

	// Query SKU-level counts via orders + fulfillments + products.
	rows, qErr := store.Reader().QueryContext(ctx, `
		SELECT COALESCE(f.supplier_id, p.supplier_id, 0) AS sup_id,
		       COALESCE(p.upstream_sku, '') AS up_sku,
		       LOWER(COALESCE(o.status, '')) AS ord_status
		FROM orders o
		LEFT JOIN fulfillments f ON f.order_id = o.id
		LEFT JOIN products p ON p.id = o.product_id
		WHERE LOWER(COALESCE(o.status, '')) NOT IN ('unpaid', 'pending_pay', 'pending_payment', '待付款', 'closed', '已关闭', '交易关闭', 'cancelled', 'canceled', 'unknown')
		  AND COALESCE(f.supplier_id, p.supplier_id, 0) > 0
	`)
	if qErr != nil {
		return nil, nil, fmt.Errorf("query refund history: %w", qErr)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			supID  int64
			upSKU  string
			status string
		)
		if scanErr := rows.Scan(&supID, &upSKU, &status); scanErr != nil {
			return nil, nil, fmt.Errorf("scan refund history: %w", scanErr)
		}
		isRefund := status == "refunded" || status == "已退款" || status == "refunding" || status == "退款中"

		ss := supStats[supID]
		ss.SupplierOrders++
		if isRefund {
			ss.SupplierRefunds++
		}
		supStats[supID] = ss

		if trimmedSKU := strings.TrimSpace(upSKU); trimmedSKU != "" {
			k := fmt.Sprintf("%d::%s", supID, trimmedSKU)
			sk := skuStats[k]
			sk.SKUOrders++
			if isRefund {
				sk.SKURefunds++
			}
			skuStats[k] = sk
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return nil, nil, fmt.Errorf("iterate refund history: %w", rErr)
	}
	return skuStats, supStats, nil
}

func loadEnabledSuppliers(ctx context.Context, store *db.Store) ([]*db.Supplier, error) {
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled
		FROM suppliers
		WHERE enabled = 1
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query enabled suppliers: %w", err)
	}
	var list []*db.Supplier
	for rows.Next() {
		var sup db.Supplier
		if scanErr := rows.Scan(&sup.ID, &sup.Name, &sup.Adapter, &sup.BaseURL, &sup.APIKey, &sup.ConfigJSON, &sup.Enabled); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan supplier: %w", scanErr)
		}
		list = append(list, &sup)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate suppliers: %w", rErr)
	}
	_ = rows.Close()

	out := make([]*db.Supplier, 0, len(list))
	for _, sup := range list {
		key, decErr := store.OpenSecret(sup.APIKey)
		if decErr != nil {
			slog.Warn("autopilot decrypt supplier api_key failed", "supplier_id", sup.ID, "error", decErr)
			continue
		}
		cfg, decErr := store.OpenSupplierConfig(sup.ConfigJSON)
		if decErr != nil {
			slog.Warn("autopilot decrypt supplier config_json failed", "supplier_id", sup.ID, "error", decErr)
			continue
		}
		sup.APIKey = key
		sup.ConfigJSON = cfg
		out = append(out, sup)
	}
	return out, nil
}

func loadBoundProductIDs(ctx context.Context, store *db.Store) (map[string]int64, error) {
	out := make(map[string]int64)
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, supplier_id, upstream_sku
		FROM products
		WHERE supplier_id IS NOT NULL AND TRIM(upstream_sku) != ''
	`)
	if err != nil {
		return nil, fmt.Errorf("query bound products: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var pid, supID int64
		var sku string
		if scanErr := rows.Scan(&pid, &supID, &sku); scanErr != nil {
			return nil, fmt.Errorf("scan bound product: %w", scanErr)
		}
		out[fmt.Sprintf("%d::%s", supID, strings.TrimSpace(sku))] = pid
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bound products: %w", err)
	}
	return out, nil
}

func firstEnabledXianyuAccount(ctx context.Context, store *db.Store) (accID int64, cookie string, found bool, err error) {
	row := store.Reader().QueryRowContext(ctx, `
		SELECT id, cookie FROM accounts
		WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != ''
		ORDER BY id ASC LIMIT 1
	`)
	var rawCookie string
	if scanErr := row.Scan(&accID, &rawCookie); scanErr != nil {
		if scanErr == sql.ErrNoRows {
			return 0, "", false, nil
		}
		return 0, "", false, fmt.Errorf("query first enabled xianyu account: %w", scanErr)
	}
	opened, decErr := store.OpenCookie(rawCookie)
	if decErr != nil {
		return 0, "", false, fmt.Errorf("decrypt account %d cookie: %w", accID, decErr)
	}
	if strings.TrimSpace(opened) == "" {
		return 0, "", false, nil
	}
	return accID, opened, true, nil
}

// promoteGraduatedProbationItems promotes probation entries to listed once they have
// at least 1 non-refunded valid order and zero category violations/blacklists.
func promoteGraduatedProbationItems(ctx context.Context, store *db.Store, blacklistedCats map[string]bool) (int, error) {
	type probRow struct {
		id           int64
		categoryKey  string
		listedItemID string
		productID    sql.NullInt64
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT id, category_key, COALESCE(listed_item_id, ''), product_id
		FROM opportunity_pool
		WHERE status = 'probation' AND TRIM(COALESCE(violation_reason, '')) = ''
	`)
	if err != nil {
		return 0, fmt.Errorf("query probation rows: %w", err)
	}
	var list []probRow
	for rows.Next() {
		var pr probRow
		if scanErr := rows.Scan(&pr.id, &pr.categoryKey, &pr.listedItemID, &pr.productID); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan probation row: %w", scanErr)
		}
		list = append(list, pr)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate probation rows: %w", rErr)
	}
	_ = rows.Close()

	promoted := 0
	nowStr := db.FormatUTCTime(db.NowUTC())
	for _, pr := range list {
		if blacklistedCats[pr.categoryKey] {
			continue
		}
		hasSale, sErr := hasProvenSale(ctx, store, pr.listedItemID, pr.productID)
		if sErr != nil {
			return promoted, sErr
		}
		if !hasSale {
			continue
		}
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE opportunity_pool SET status = 'listed', updated_at = ? WHERE id = ? AND status = 'probation'
		`, nowStr, pr.id); uErr != nil {
			return promoted, fmt.Errorf("promote probation opp %d: %w", pr.id, uErr)
		}
		promoted++
	}
	return promoted, nil
}

func hasProvenSale(ctx context.Context, store *db.Store, listedItemID string, productID sql.NullInt64) (bool, error) {
	itemID := strings.TrimSpace(listedItemID)
	if itemID == "" && (!productID.Valid || productID.Int64 <= 0) {
		return false, nil
	}
	var cnt int
	var err error
	if itemID != "" && productID.Valid && productID.Int64 > 0 {
		err = store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM orders
			WHERE (item_id = ? OR product_id = ?)
			  AND LOWER(COALESCE(status, '')) IN ('paid', 'pending_ship', 'shipped', 'completed', '待发货', '已付款', '买家已付款', '已发货', '交易成功')
		`, itemID, productID.Int64).Scan(&cnt)
	} else if itemID != "" {
		err = store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM orders
			WHERE item_id = ?
			  AND LOWER(COALESCE(status, '')) IN ('paid', 'pending_ship', 'shipped', 'completed', '待发货', '已付款', '买家已付款', '已发货', '交易成功')
		`, itemID).Scan(&cnt)
	} else {
		err = store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM orders
			WHERE product_id = ?
			  AND LOWER(COALESCE(status, '')) IN ('paid', 'pending_ship', 'shipped', 'completed', '待发货', '已付款', '买家已付款', '已发货', '交易成功')
		`, productID.Int64).Scan(&cnt)
	}
	if err != nil {
		return false, fmt.Errorf("check proven sale: %w", err)
	}
	return cnt > 0, nil
}
