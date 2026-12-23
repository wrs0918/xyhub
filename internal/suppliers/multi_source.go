package suppliers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

// BindingCandidateEvaluation records the eligibility and live preflight evaluation
// of a single product-supplier binding.
type BindingCandidateEvaluation struct {
	Binding         db.ProductSupplierBinding `json:"binding"`
	Supplier        *db.Supplier              `json:"-"`
	Adapter         types.SupplierAdapter     `json:"-"`
	SupplierName    string                    `json:"supplier_name"`
	SupplierAdapter string                    `json:"supplier_adapter"`
	Eligible        bool                      `json:"eligible"`
	Passed          bool                      `json:"passed"`
	BlockedReason   string                    `json:"blocked_reason,omitempty"`
	Error           string                    `json:"error,omitempty"`
	Upstream        *types.UpstreamProduct    `json:"upstream,omitempty"`
	CostCNY         *float64                  `json:"cost_cny,omitempty"`
	UnitCostCNY     *float64                  `json:"unit_cost_cny,omitempty"`
	MarginCNY       *float64                  `json:"margin_cny,omitempty"`
	Balance         *types.BalanceResult      `json:"balance,omitempty"`
	Warnings        []string                  `json:"warnings,omitempty"`
	StatusCode      int                       `json:"status_code,omitempty"`
	IsLegacy        bool                      `json:"is_legacy,omitempty"`
}

// BindingsEvaluationResult summarizes live multi-source comparison across all
// bindings of a product.
type BindingsEvaluationResult struct {
	CanonicalWarrantyTier   string                       `json:"canonical_warranty_tier"`
	CanonicalDeliveryMethod string                       `json:"canonical_delivery_method"`
	Passing                 []BindingCandidateEvaluation `json:"passing"`
	Selected                *BindingCandidateEvaluation  `json:"selected,omitempty"`
	Evaluations             []BindingCandidateEvaluation `json:"evaluations"`
	BlockedReason           string                       `json:"blocked_reason,omitempty"`
	Error                   string                       `json:"error,omitempty"`
}

// ReconcileOutcome classifies the result of pre-retry order-history reconciliation.
type ReconcileOutcome int

const (
	// ReconcileOutcomeDelivered indicates the upstream order already delivered content.
	ReconcileOutcomeDelivered ReconcileOutcome = iota
	// ReconcileOutcomePending indicates the upstream order exists and is pending delivery.
	ReconcileOutcomePending
	// ReconcileOutcomeConfirmedAbsent indicates OrderHistoryProvider succeeded and confirmed
	// the order is absent or cancelled/failed/refunded/expired.
	ReconcileOutcomeConfirmedAbsent
	// ReconcileOutcomeUnsupported indicates the adapter does not support OrderHistoryProvider.
	ReconcileOutcomeUnsupported
	// ReconcileOutcomeError indicates querying OrderHistoryProvider failed transiently.
	ReconcileOutcomeError
)

// EvaluateBindings compares all eligible verified bindings for prod, runs Preflight
// (with checkBalance=true) and cost_drop_guard_pct checks, persists probe telemetry to
// product_supplier_bindings, and ranks passing candidates by lowest cost, priority, id.
//
// Legacy fallback: ONLY when product_supplier_bindings has 0 rows for prod.ID and
// prod.SupplierID != nil && prod.UpstreamSKU != "", an in-memory legacy binding is
// synthesized. When 0 eligible bindings pass, it fails closed with deterministic reason.
func EvaluateBindings(
	ctx context.Context,
	store *db.Store,
	prod *db.Product,
	amountCNY float64,
	qty int,
	opts ...BuildOption,
) (*BindingsEvaluationResult, error) {
	if store == nil || store.Reader() == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if prod == nil {
		return nil, fmt.Errorf("product is nil")
	}
	if qty <= 0 {
		qty = 1
	}

	var (
		bindings []db.ProductSupplierBinding
		isLegacy bool
	)
	if prod.ID > 0 {
		var err error
		bindings, err = store.ListProductSupplierBindings(ctx, prod.ID)
		if err != nil {
			return nil, fmt.Errorf("list product_supplier_bindings for product %d: %w", prod.ID, err)
		}
	}
	if len(bindings) == 0 && prod.SupplierID != nil && *prod.SupplierID > 0 && strings.TrimSpace(prod.UpstreamSKU) != "" {
		wt, ok := db.NormalizeWarrantyTier(prod.WarrantyType)
		if !ok {
			wt = "first_login"
		}
		dm := db.NormalizeDeliveryMethod(prod.DeliveryMethod)
		if dm == "" {
			dm = "auto"
		}
		bindings = []db.ProductSupplierBinding{
			{
				ID:                 0,
				ProductID:          prod.ID,
				SupplierID:         *prod.SupplierID,
				UpstreamSKU:        strings.TrimSpace(prod.UpstreamSKU),
				SupplierParamsJSON: prod.SupplierParamsJSON,
				Priority:           1,
				WarrantyTier:       wt,
				DeliveryMethod:     dm,
				Enabled:            true,
				Verified:           true,
			},
		}
		isLegacy = true
	}

	canonWarranty, canonDelivery := db.ResolveProductCanonicalSpec(prod, bindings)
	out := &BindingsEvaluationResult{
		CanonicalWarrantyTier:   canonWarranty,
		CanonicalDeliveryMethod: canonDelivery,
		Passing:                 []BindingCandidateEvaluation{},
		Evaluations:             make([]BindingCandidateEvaluation, 0, len(bindings)),
	}

	if len(bindings) == 0 {
		out.BlockedReason = "no_eligible_binding"
		out.Error = "未配置任何可用的供货商货源绑定"
		return out, nil
	}

	supCache := make(map[int64]*db.Supplier, len(bindings))
	supErrCache := make(map[int64]error, len(bindings))

	for i := range bindings {
		b := bindings[i]
		eval := BindingCandidateEvaluation{
			Binding:  b,
			IsLegacy: isLegacy,
		}

		sup, cached := supCache[b.SupplierID]
		supErr := supErrCache[b.SupplierID]
		if !cached && supErr == nil {
			sup, supErr = LoadDecryptedSupplier(ctx, store, b.SupplierID)
			if supErr != nil {
				supErrCache[b.SupplierID] = supErr
			} else {
				supCache[b.SupplierID] = sup
			}
		}
		if sup != nil {
			eval.Supplier = sup
			eval.SupplierName = sup.Name
			eval.SupplierAdapter = sup.Adapter
		}

		// Strict eligibility gates (zero fuzzy/keyword guessing).
		if !b.Enabled {
			eval.BlockedReason = "disabled"
			eval.Error = "该货源绑定已停用"
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		if !b.Verified {
			eval.BlockedReason = "unverified"
			eval.Error = "该货源绑定尚未验证通过"
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		if supErr != nil || sup == nil {
			eval.BlockedReason = "supplier_disabled"
			if supErr != nil {
				eval.Error = fmt.Sprintf("加载供货商失败: %v", supErr)
			} else {
				eval.Error = "供货商不存在"
			}
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		if !sup.Enabled {
			eval.BlockedReason = "supplier_disabled"
			eval.Error = blockMessages["supplier_disabled"]
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		cleanSKU := strings.TrimSpace(b.UpstreamSKU)
		if cleanSKU == "" {
			eval.BlockedReason = "lookup_failed"
			eval.Error = "绑定缺少上游商品 SKU"
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		normTier, tierOK := db.NormalizeWarrantyTier(b.WarrantyTier)
		if !tierOK || normTier != canonWarranty {
			eval.BlockedReason = "ineligible_mismatch"
			eval.Error = fmt.Sprintf("绑定质保类型(%q)与商品规范(%q)不一致", b.WarrantyTier, canonWarranty)
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		normDM := db.NormalizeDeliveryMethod(b.DeliveryMethod)
		if normDM == "" || normDM != canonDelivery {
			eval.BlockedReason = "ineligible_mismatch"
			eval.Error = fmt.Sprintf("绑定发货方式(%q)与商品规范(%q)不一致", b.DeliveryMethod, canonDelivery)
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}

		eval.Eligible = true

		adapter, aErr := BuildAdapter(sup, opts...)
		if aErr != nil {
			eval.BlockedReason = "lookup_failed"
			eval.Error = aErr.Error()
			if b.ID > 0 && store.DB != nil {
				if uErr := store.UpdateProductSupplierBindingProbe(ctx, b.ID, nil, nil, db.NowUTC(), eval.Error, nil); uErr != nil {
					slog.Warn("update binding probe error failed", "binding_id", b.ID, "error", uErr)
				}
			}
			out.Evaluations = append(out.Evaluations, eval)
			continue
		}
		eval.Adapter = adapter

		effectiveProd := *prod
		supIDCopy := sup.ID
		effectiveProd.SupplierID = &supIDCopy
		effectiveProd.UpstreamSKU = cleanSKU
		if strings.TrimSpace(b.SupplierParamsJSON) != "" {
			effectiveProd.SupplierParamsJSON = b.SupplierParamsJSON
		}

		pf := Preflight(ctx, adapter, &effectiveProd, amountCNY, qty, true)

		// Enforce cost_drop_guard_pct on live unit cost when reference cost is present (including 0.0 = 100% drop).
		if pf.OK && prod.PriceRefCostCNY != nil && *prod.PriceRefCostCNY > 0 && prod.CostDropGuardPct > 0 &&
			pf.Upstream != nil && pf.Upstream.PriceCNY != nil && *pf.Upstream.PriceCNY >= 0 {
			dropPct := ((*prod.PriceRefCostCNY - *pf.Upstream.PriceCNY) / *prod.PriceRefCostCNY) * 100.0
			if dropPct > prod.CostDropGuardPct+1e-9 {
				pf.block("cost_drop_anomaly", fmt.Sprintf(
					"上游成本异常暴跌 %.1f%%（基准 ¥%.2f → ¥%.2f，阈值 %.0f%%），疑似错价或异常货源已拦截",
					dropPct, *prod.PriceRefCostCNY, *pf.Upstream.PriceCNY, prod.CostDropGuardPct,
				))
			}
		}

		eval.Upstream = pf.Upstream
		eval.CostCNY = pf.CostCNY
		eval.MarginCNY = pf.MarginCNY
		eval.Balance = pf.Balance
		eval.Warnings = pf.Warnings
		eval.StatusCode = pf.StatusCode
		eval.Passed = pf.OK
		eval.BlockedReason = pf.BlockedReason
		eval.Error = pf.Error

		var unitCostPtr *float64
		if pf.Upstream != nil && pf.Upstream.PriceCNY != nil {
			uc := Round2(*pf.Upstream.PriceCNY)
			unitCostPtr = &uc
		} else if pf.CostCNY != nil && qty > 0 {
			uc := Round2(*pf.CostCNY / float64(qty))
			unitCostPtr = &uc
		}
		eval.UnitCostCNY = unitCostPtr

		var stockPtr *int
		if pf.Upstream != nil {
			if pf.Upstream.Stock != nil {
				sv := *pf.Upstream.Stock
				stockPtr = &sv
			} else if pf.Upstream.InStock != nil && !*pf.Upstream.InStock {
				zero := 0
				stockPtr = &zero
			}
		}

		if b.ID > 0 && store.DB != nil {
			probeErr := ""
			if !pf.OK {
				probeErr = pf.Error
			}
			if uErr := store.UpdateProductSupplierBindingProbe(ctx, b.ID, unitCostPtr, stockPtr, db.NowUTC(), probeErr, nil); uErr != nil {
				slog.Warn("persist binding probe telemetry failed", "binding_id", b.ID, "error", uErr)
			} else {
				eval.Binding.LastCostCNY = unitCostPtr
				eval.Binding.LastStock = stockPtr
				eval.Binding.LastError = probeErr
				nowUTC := db.NowUTC()
				eval.Binding.LastCheckedAt = &nowUTC
			}
		}

		out.Evaluations = append(out.Evaluations, eval)
		if eval.Passed {
			out.Passing = append(out.Passing, eval)
		}
	}

	if len(out.Passing) > 0 {
		sort.SliceStable(out.Passing, func(i, j int) bool {
			a, b := out.Passing[i], out.Passing[j]
			if a.CostCNY != nil && b.CostCNY == nil {
				return true
			}
			if a.CostCNY == nil && b.CostCNY != nil {
				return false
			}
			if a.CostCNY != nil && b.CostCNY != nil {
				if math.Abs(*a.CostCNY-*b.CostCNY) > 1e-9 {
					return *a.CostCNY < *b.CostCNY
				}
			}
			if a.Binding.Priority != b.Binding.Priority {
				return a.Binding.Priority < b.Binding.Priority
			}
			return a.Binding.ID < b.Binding.ID
		})
		sel := out.Passing[0]
		out.Selected = &sel
		return out, nil
	}

	// Fail closed with deterministic reason.
	reasonPriority := []string{
		"cost_drop_anomaly",
		"price_inversion",
		"insufficient_balance",
		"out_of_stock",
		"requires_email",
		"not_found",
		"auth_failed",
		"lookup_failed",
	}
	hasEligible := false
	for _, ev := range out.Evaluations {
		if ev.Eligible {
			hasEligible = true
			break
		}
	}
	if !hasEligible {
		out.BlockedReason = "no_eligible_binding"
		out.Error = "无满足同质保与同发货方式且已验证启用的供货商绑定"
		if len(out.Evaluations) == 1 && out.Evaluations[0].Error != "" {
			out.Error = out.Evaluations[0].Error
		}
		return out, nil
	}

	for _, wantReason := range reasonPriority {
		for _, ev := range out.Evaluations {
			if ev.Eligible && ev.BlockedReason == wantReason {
				out.BlockedReason = ev.BlockedReason
				out.Error = ev.Error
				if out.Error == "" {
					out.Error = blockMessages[wantReason]
				}
				return out, nil
			}
		}
	}
	out.BlockedReason = "lookup_failed"
	out.Error = "所有可用供货商绑定均未通过前置校验"
	return out, nil
}

// LoadDecryptedSupplier fetches a supplier row by ID and decrypts its secrets.
func LoadDecryptedSupplier(ctx context.Context, store *db.Store, supplierID int64) (*db.Supplier, error) {
	if store == nil || store.Reader() == nil {
		return nil, fmt.Errorf("store is nil")
	}
	var sup db.Supplier
	err := store.Reader().QueryRowContext(ctx, `
		SELECT id, name, adapter, base_url, api_key, config_json, enabled
		FROM suppliers WHERE id = ?
	`, supplierID).Scan(&sup.ID, &sup.Name, &sup.Adapter, &sup.BaseURL, &sup.APIKey, &sup.ConfigJSON, &sup.Enabled)
	if err != nil {
		return nil, fmt.Errorf("load supplier %d: %w", supplierID, err)
	}
	if sup.APIKey, err = store.OpenSecret(sup.APIKey); err != nil {
		return nil, fmt.Errorf("decrypt supplier %d api_key: %w", supplierID, err)
	}
	if sup.ConfigJSON, err = store.OpenSupplierConfig(sup.ConfigJSON); err != nil {
		return nil, fmt.Errorf("decrypt supplier %d config_json: %w", supplierID, err)
	}
	return &sup, nil
}

// ReconcileSlotBeforeRetry distinguishes between:
//   - ReconcileOutcomeDelivered: recovered delivered order from OrderHistoryProvider/LookupOrder
//   - ReconcileOutcomePending: order found in pending/processing state (or lacks content/lookup)
//   - ReconcileOutcomeConfirmedAbsent: OrderHistoryProvider succeeded and confirmed absent or cancelled/failed/refunded/expired
//   - ReconcileOutcomeUnsupported: adapter does not implement OrderHistoryProvider or returned code "unsupported"
//   - ReconcileOutcomeError: querying OrderHistoryProvider failed transiently
func ReconcileSlotBeforeRetry(
	ctx context.Context,
	adapter types.SupplierAdapter,
	product *db.Product,
	idemKey string,
	orderNo string,
) (*SupplierDelivery, ReconcileOutcome, error) {
	if adapter == nil {
		return nil, ReconcileOutcomeUnsupported, nil
	}
	histProvider, ok := adapter.(OrderHistoryProvider)
	if !ok {
		return nil, ReconcileOutcomeUnsupported, nil
	}
	orders, err := histProvider.ListOrders(ctx, 50)
	if err != nil {
		if se, ok := errors.AsType[*types.SupplierError](err); ok && se != nil && se.Code == "unsupported" {
			return nil, ReconcileOutcomeUnsupported, nil
		}
		return nil, ReconcileOutcomeError, &types.SupplierError{
			Code:      "upstream_reconcile_failed",
			Ambiguous: true,
			Message:   fmt.Sprintf("重试前上游订单对账失败（为防止重复扣款已暂停下单）: %v", err),
		}
	}

	cleanIdem := strings.TrimSpace(idemKey)
	cleanOrderNo := strings.TrimSpace(orderNo)
	var matched *UpstreamOrder
	for i := range orders {
		uo := &orders[i]
		uoIdem := strings.TrimSpace(uo.IdempotencyKey)
		uoID := strings.TrimSpace(uo.UpstreamOrderID)
		if (cleanIdem != "" && ((uoIdem != "" && strings.EqualFold(uoIdem, cleanIdem)) || (uoID != "" && strings.EqualFold(uoID, cleanIdem)))) ||
			(cleanOrderNo != "" && uoIdem != "" && strings.EqualFold(uoIdem, cleanOrderNo)) {
			matched = uo
			break
		}
	}
	if matched == nil {
		return nil, ReconcileOutcomeConfirmedAbsent, nil
	}

	st := strings.ToLower(strings.TrimSpace(matched.Status))
	oid := strings.TrimSpace(matched.UpstreamOrderID)
	switch st {
	case "delivered", "completed", "success", "finished", "done":
		if strings.TrimSpace(matched.Content) != "" {
			return &SupplierDelivery{
				Content:         matched.Content,
				UpstreamOrderID: oid,
				CostCNY:         matched.CostCNY,
				UpstreamStatus:  st,
			}, ReconcileOutcomeDelivered, nil
		}
		if adapter.Capabilities().OrderLookup && oid != "" {
			looked, lErr := adapter.LookupOrder(ctx, oid)
			if lErr == nil && looked != nil && looked.Status == "delivered" && strings.TrimSpace(looked.Content) != "" {
				resOID := strings.TrimSpace(looked.UpstreamOrderID)
				if resOID == "" {
					resOID = oid
				}
				rawSt := strings.TrimSpace(looked.RawStatus)
				if rawSt == "" {
					rawSt = st
				}
				cost := looked.CostCNY
				if cost == nil {
					cost = matched.CostCNY
				}
				return &SupplierDelivery{
					Content:         looked.Content,
					UpstreamOrderID: resOID,
					CostCNY:         cost,
					UpstreamStatus:  rawSt,
				}, ReconcileOutcomeDelivered, nil
			}
			rawSt := st
			if looked != nil && strings.TrimSpace(looked.RawStatus) != "" {
				rawSt = looked.RawStatus
			}
			msg := fmt.Sprintf("上游订单 %s 尚未完成发货（状态 %s），稍后重试", oid, rawSt)
			if lErr != nil {
				msg = fmt.Sprintf("上游订单 %s 已匹配但回查详情失败（为防止重复下单已保留单号）: %v", oid, lErr)
			}
			return nil, ReconcileOutcomePending, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: oid,
				RawStatus:       rawSt,
				Message:         msg,
			}
		}
		if oid != "" {
			return nil, ReconcileOutcomePending, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: oid,
				RawStatus:       st,
				Message:         fmt.Sprintf("上游订单 %s 已匹配且状态为 %s，但列表未含发货内容且未配置回查接口，请人工核查", oid, st),
			}
		}
		return nil, ReconcileOutcomePending, &types.SupplierError{
			Code:      "pending_delivery",
			RawStatus: st,
			Message:   fmt.Sprintf("上游订单已匹配（幂等键 %s，状态 %s）但缺少发货内容，已拦截防重下单", cleanIdem, st),
		}

	case "pending", "processing", "pending_activation", "pending_approval", "awaiting_approval", "approval_pending", "created", "paid":
		return nil, ReconcileOutcomePending, &types.SupplierError{
			Code:            "pending_delivery",
			UpstreamOrderID: oid,
			RawStatus:       st,
			Message:         fmt.Sprintf("上游订单 %s 已创建并处于 %s 状态，等待发货", oid, st),
		}

	case "cancelled", "canceled", "failed", "refunded", "rejected", "expired":
		return nil, ReconcileOutcomeConfirmedAbsent, nil
	}

	if strings.TrimSpace(matched.Content) != "" {
		rawSt := st
		if rawSt == "" {
			rawSt = "delivered"
		}
		return &SupplierDelivery{
			Content:         matched.Content,
			UpstreamOrderID: oid,
			CostCNY:         matched.CostCNY,
			UpstreamStatus:  rawSt,
		}, ReconcileOutcomeDelivered, nil
	}
	if oid != "" {
		return nil, ReconcileOutcomePending, &types.SupplierError{
			Code:            "pending_delivery",
			UpstreamOrderID: oid,
			RawStatus:       st,
			Message:         fmt.Sprintf("上游订单 %s 已存在（状态 %s），等待确认", oid, st),
		}
	}
	return nil, ReconcileOutcomeConfirmedAbsent, nil
}
