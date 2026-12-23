package fulfillment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

func isDefinitePrePurchaseFailoverError(se *types.SupplierError) bool {
	if se == nil || se.Ambiguous || strings.TrimSpace(se.UpstreamOrderID) != "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(se.Code)) {
	case "out_of_stock", "insufficient_balance", "price_inversion", "not_found", "supplier_disabled", "requires_email":
		return true
	default:
		return false
	}
}

func makeEffectiveSupplierProduct(base *db.Product, supplierID int64, upstreamSKU, paramsJSON string) db.Product {
	eff := *base
	idCopy := supplierID
	eff.SupplierID = &idCopy
	if strings.TrimSpace(upstreamSKU) != "" {
		eff.UpstreamSKU = strings.TrimSpace(upstreamSKU)
	}
	if strings.TrimSpace(paramsJSON) != "" {
		eff.SupplierParamsJSON = paramsJSON
	}
	return eff
}

func findBindingForSupplier(bindings []db.ProductSupplierBinding, supplierID int64, preferredSKU string) *db.ProductSupplierBinding {
	cleanPref := strings.TrimSpace(preferredSKU)
	if cleanPref != "" {
		for i := range bindings {
			if bindings[i].SupplierID == supplierID && strings.TrimSpace(bindings[i].UpstreamSKU) == cleanPref {
				return &bindings[i]
			}
		}
	}
	for i := range bindings {
		if bindings[i].SupplierID == supplierID {
			return &bindings[i]
		}
	}
	return nil
}

func resolveLockedSlotTarget(
	slotSupID *int64,
	slotSKU string,
	rec *db.Fulfillment,
	product *db.Product,
	bindings []db.ProductSupplierBinding,
) (supID *int64, upstreamSKU, paramsJSON string) {
	if slotSupID != nil && *slotSupID > 0 {
		v := *slotSupID
		supID = &v
	} else if rec != nil && rec.SupplierID != nil && *rec.SupplierID > 0 {
		v := *rec.SupplierID
		supID = &v
	} else if product != nil && product.SupplierID != nil && *product.SupplierID > 0 {
		v := *product.SupplierID
		supID = &v
	}

	upstreamSKU = strings.TrimSpace(slotSKU)
	if product != nil {
		paramsJSON = product.SupplierParamsJSON
	}
	if supID != nil {
		if b := findBindingForSupplier(bindings, *supID, upstreamSKU); b != nil {
			if upstreamSKU == "" {
				upstreamSKU = strings.TrimSpace(b.UpstreamSKU)
			}
			if strings.TrimSpace(b.SupplierParamsJSON) != "" {
				paramsJSON = b.SupplierParamsJSON
			}
		}
	}
	if upstreamSKU == "" && product != nil {
		upstreamSKU = strings.TrimSpace(product.UpstreamSKU)
	}
	return supID, upstreamSKU, paramsJSON
}

func (s *Service) logSourceSelectionOrFailover(
	ctx context.Context,
	orderID int64,
	canonicalOrderNo, skuKey, actor, status, summary string,
	meta map[string]any,
) {
	metaBytes, err := json.Marshal(meta)
	metaStr := "{}"
	if err == nil {
		metaStr = string(metaBytes)
	}
	s.appendOrderLogSafe(ctx, db.OrderOperationLog{
		OrderID:      orderID,
		OrderNo:      canonicalOrderNo,
		SKUKey:       skuKey,
		EventType:    db.OrderEventSKUMatched,
		Stage:        "supplier",
		Actor:        actor,
		Status:       status,
		Summary:      summary,
		MetadataJSON: metaStr,
	})
}

func (s *Service) fulfillSupplierItemsMultiSource(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey, subDeliveriesJSON string,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	actor string,
	supplierOpts []suppliers.BuildOption,
) ([]string, []string, *db.Supplier, error) {
	if product == nil {
		return nil, nil, nil, &types.SupplierError{Code: "config_error", Message: "商品规则不存在"}
	}

	var bindings []db.ProductSupplierBinding
	if product.ID > 0 {
		if bList, bErr := s.Store.ListProductSupplierBindings(ctx, product.ID); bErr == nil {
			bindings = bList
		}
	}

	supCache := make(map[int64]*db.Supplier, 4)
	adapterCache := make(map[int64]types.SupplierAdapter, 4)
	getSupplierAndAdapter := func(supplierID int64) (*db.Supplier, types.SupplierAdapter, error) {
		sup, hasSup := supCache[supplierID]
		if !hasSup {
			var err error
			sup, err = s.loadSupplier(ctx, supplierID)
			if err != nil {
				return nil, nil, err
			}
			supCache[supplierID] = sup
		}
		adp, hasAdp := adapterCache[supplierID]
		if !hasAdp {
			if !sup.Enabled {
				return sup, nil, &types.SupplierError{Code: "supplier_disabled", Message: "供货商已停用，已拦截下单"}
			}
			var err error
			adp, err = suppliers.BuildAdapter(sup, supplierOpts...)
			if err != nil {
				return sup, nil, err
			}
			adapterCache[supplierID] = adp
		}
		return sup, adp, nil
	}

	// Determine whether native single-call batch quantity applies:
	// - Always for qty == 1
	// - For qty > 1 when product itself enables native batch OR only 1 source exists and enables native batch
	useNativeBatch := qty == 1 || suppliers.SupportsNativeBatchQuantity(nil, product)
	if !useNativeBatch && qty > 1 && len(bindings) <= 1 {
		var singleSupID *int64
		if len(bindings) == 1 {
			v := bindings[0].SupplierID
			singleSupID = &v
		} else if product.SupplierID != nil {
			singleSupID = product.SupplierID
		}
		if singleSupID != nil {
			if sup, err := s.loadSupplier(ctx, *singleSupID); err == nil {
				supCache[*singleSupID] = sup
				if suppliers.SupportsNativeBatchQuantity(sup, product) {
					useNativeBatch = true
				}
			}
		}
	}

	if useNativeBatch {
		return s.fulfillSupplierSingleOrNativeBatch(
			ctx, rec, canonicalOrderNo, skuKey, product, order, account, qty, actor,
			bindings, getSupplierAndAdapter, supplierOpts,
		)
	}

	return s.fulfillSupplierPerSlotMultiSource(
		ctx, rec, canonicalOrderNo, skuKey, subDeliveriesJSON, product, order, account, qty, actor,
		bindings, getSupplierAndAdapter, supplierOpts,
	)
}

func (s *Service) fulfillSupplierSingleOrNativeBatch(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey string,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	actor string,
	bindings []db.ProductSupplierBinding,
	getSupplierAndAdapter func(int64) (*db.Supplier, types.SupplierAdapter, error),
	supplierOpts []suppliers.BuildOption,
) ([]string, []string, *db.Supplier, error) {
	existingSlots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
	if err != nil {
		return nil, nil, nil, err
	}
	slot1 := existingSlots[1]
	priorAmbiguous := slot1.State == "ambiguous" ||
		strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "ambiguous") ||
		strings.EqualFold(strings.TrimSpace(rec.ErrorCode), "SUPPLIER_AMBIGUOUS")
	existingUpstreamID := strings.TrimSpace(rec.ExternalOrderID)
	if existingUpstreamID == "" && strings.TrimSpace(slot1.UpstreamOrderID) != "" {
		existingUpstreamID = strings.TrimSpace(slot1.UpstreamOrderID)
		rec.ExternalOrderID = existingUpstreamID
	}

	// Mid-flight anti-double-purchase lock: if upstream_order_id exists OR prior state was ambiguous,
	// reconcile ONLY against the locked supplier first.
	if existingUpstreamID != "" || priorAmbiguous {
		lockedSupID, lockedSKU, lockedParams := resolveLockedSlotTarget(slot1.SupplierID, slot1.UpstreamSKU, rec, product, bindings)
		if lockedSupID == nil || *lockedSupID <= 0 {
			return nil, nil, nil, &types.SupplierError{
				Code:      "upstream_reconcile_failed",
				Ambiguous: true,
				Message:   "已有上游单号或疑似超时状态，但缺少锁定供货商记录，已拦截防重下单",
			}
		}
		lockedSup, lockedAdp, lErr := getSupplierAndAdapter(*lockedSupID)
		if lErr != nil {
			return nil, nil, lockedSup, lErr
		}
		rec.SupplierID = &lockedSup.ID
		effProd := makeEffectiveSupplierProduct(product, lockedSup.ID, lockedSKU, lockedParams)
		idemKey := suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, 1)

		if existingUpstreamID != "" {
			if lockedAdp.Capabilities().OrderLookup {
				looked, lkErr := lockedAdp.LookupOrder(ctx, existingUpstreamID)
				if lkErr != nil {
					return nil, nil, lockedSup, lkErr
				}
				if looked.Status == "delivered" && strings.TrimSpace(looked.Content) != "" {
					oid := strings.TrimSpace(looked.UpstreamOrderID)
					if oid == "" {
						oid = existingUpstreamID
					}
					rawSt := strings.TrimSpace(looked.RawStatus)
					if rawSt == "" {
						rawSt = "delivered"
					}
					rec.ExternalOrderID = oid
					rec.CostCNY = looked.CostCNY
					rec.UpstreamStatus = rawSt
					items := splitBatchContent(looked.Content, qty)
					if pErr := s.persistNativeBatchSlotsWithSKU(ctx, rec, canonicalOrderNo, skuKey, items, oid, looked.CostCNY, rawSt, lockedSKU); pErr != nil {
						return nil, nil, lockedSup, pErr
					}
					return items, items, lockedSup, nil
				}
				return nil, nil, lockedSup, &types.SupplierError{
					Code:            "pending_delivery",
					UpstreamOrderID: existingUpstreamID,
					RawStatus:       looked.RawStatus,
					Message:         fmt.Sprintf("上游订单 %s 尚未发货（状态 %s），稍后重试", existingUpstreamID, looked.RawStatus),
				}
			}
			return nil, nil, lockedSup, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: existingUpstreamID,
				RawStatus:       rec.UpstreamStatus,
				Message:         fmt.Sprintf("上游订单 %s 已创建但供货商未配置回查接口，稍后重试", existingUpstreamID),
			}
		}

		// PriorAmbiguous == true && existingUpstreamID == "": reconcile via OrderHistoryProvider.
		del, outcome, recErr := suppliers.ReconcileSlotBeforeRetry(ctx, lockedAdp, &effProd, idemKey, canonicalOrderNo)
		switch outcome {
		case suppliers.ReconcileOutcomeDelivered:
			rec.ExternalOrderID = del.UpstreamOrderID
			rec.CostCNY = del.CostCNY
			rec.UpstreamStatus = del.UpstreamStatus
			items := splitBatchContent(del.Content, qty)
			if pErr := s.persistNativeBatchSlotsWithSKU(ctx, rec, canonicalOrderNo, skuKey, items, del.UpstreamOrderID, del.CostCNY, del.UpstreamStatus, lockedSKU); pErr != nil {
				return nil, nil, lockedSup, pErr
			}
			return items, items, lockedSup, nil

		case suppliers.ReconcileOutcomePending, suppliers.ReconcileOutcomeError:
			if se, ok := errors.AsType[*types.SupplierError](recErr); ok && se != nil {
				if cpErr := s.checkpointAmbiguousOrPendingSlot(ctx, rec, canonicalOrderNo, skuKey, 1, lockedSup.ID, lockedSKU, se); cpErr != nil {
					return nil, nil, lockedSup, errors.Join(recErr, cpErr)
				}
			}
			return nil, nil, lockedSup, recErr

		case suppliers.ReconcileOutcomeUnsupported:
			// CRITICAL: OrderHistoryProvider is unsupported — NEVER fail over to another supplier!
			// Stay strictly locked to lockedSup and retry idempotently with the exact same IdempotencyKey.
			if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID: rec.ID,
				OrderNo:       canonicalOrderNo,
				SKUKey:        skuKey,
				SlotIndex:     1,
				State:         "ambiguous",
				SupplierID:    &lockedSup.ID,
				UpstreamSKU:   lockedSKU,
			}); err != nil {
				return nil, nil, lockedSup, err
			}
			delRetry, retryErr := suppliers.PurchaseForOrder(ctx, lockedSup, &effProd, suppliers.PurchaseOrderInput{
				OrderNo:        canonicalOrderNo,
				BuyerID:        order.BuyerID,
				ItemID:         order.ItemID,
				AccountID:      account.AccountID,
				AmountCNY:      order.Amount,
				Quantity:       qty,
				IdempotencyKey: idemKey,
				PriorAmbiguous: false, // already checked ReconcileSlotBeforeRetry above
			}, supplierOpts...)
			if retryErr != nil {
				if se, ok := errors.AsType[*types.SupplierError](retryErr); ok && se != nil && (se.Ambiguous || se.UpstreamOrderID != "") {
					if cpErr := s.checkpointAmbiguousOrPendingSlot(ctx, rec, canonicalOrderNo, skuKey, 1, lockedSup.ID, lockedSKU, se); cpErr != nil {
						return nil, nil, lockedSup, errors.Join(retryErr, cpErr)
					}
				}
				return nil, nil, lockedSup, retryErr
			}
			rec.ExternalOrderID = delRetry.UpstreamOrderID
			rec.CostCNY = delRetry.CostCNY
			rec.UpstreamStatus = delRetry.UpstreamStatus
			items := splitBatchContent(delRetry.Content, qty)
			if pErr := s.persistNativeBatchSlotsWithSKU(ctx, rec, canonicalOrderNo, skuKey, items, delRetry.UpstreamOrderID, delRetry.CostCNY, delRetry.UpstreamStatus, lockedSKU); pErr != nil {
				return nil, nil, lockedSup, pErr
			}
			return items, items, lockedSup, nil

		case suppliers.ReconcileOutcomeConfirmedAbsent:
			// Confirmed by OrderHistoryProvider that zero active order exists on lockedSup:
			// clear stale ambiguous/upstream state before evaluating & failing over to backups.
			rec.UpstreamStatus = ""
			rec.ErrorCode = ""
			rec.ExternalOrderID = ""
			if cpErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID: rec.ID,
				OrderNo:       canonicalOrderNo,
				SKUKey:        skuKey,
				SlotIndex:     1,
				State:         "claimed",
			}); cpErr != nil {
				return nil, nil, lockedSup, cpErr
			}
			if cpErr := execCriticalCheckpoint(ctx, "clear_confirmed_absent_ambiguous", func(cpCtx context.Context) error {
				_, uErr := s.Store.DB.ExecContext(cpCtx, `
					UPDATE fulfillments
					SET upstream_status = '', error_code = '', external_order_id = '', updated_at = ?
					WHERE id = ?
				`, db.FormatUTCTime(db.NowUTC()), rec.ID)
				return uErr
			}); cpErr != nil {
				return nil, nil, lockedSup, cpErr
			}
		}
	}

	evalRes, err := suppliers.EvaluateBindings(ctx, s.Store, product, order.Amount, qty, supplierOpts...)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(evalRes.Passing) == 0 {
		code := evalRes.BlockedReason
		if code == "" {
			code = "lookup_failed"
		}
		return nil, nil, nil, &types.SupplierError{Code: code, Message: evalRes.Error}
	}

	if len(evalRes.Evaluations) > 1 && evalRes.Selected != nil {
		s.logSourceSelectionOrFailover(
			ctx, order.ID, canonicalOrderNo, skuKey, actor, "ok",
			fmt.Sprintf("多源比价选中供货商「%s」（SKU：%s，成本：¥%s）",
				evalRes.Selected.SupplierName, evalRes.Selected.Binding.UpstreamSKU, formatOptCost(evalRes.Selected.CostCNY)),
			map[string]any{
				"selected_supplier_id":   evalRes.Selected.Binding.SupplierID,
				"selected_supplier_name": evalRes.Selected.SupplierName,
				"selected_upstream_sku":  evalRes.Selected.Binding.UpstreamSKU,
				"selected_cost_cny":      evalRes.Selected.CostCNY,
				"passing_count":          len(evalRes.Passing),
				"total_bindings":         len(evalRes.Evaluations),
			},
		)
	}

	idemKey := suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, 1)
	for candIdx := range evalRes.Passing {
		cand := evalRes.Passing[candIdx]
		sup := cand.Supplier
		rec.SupplierID = &sup.ID
		candSKU := strings.TrimSpace(cand.Binding.UpstreamSKU)

		for slotIdx := 1; slotIdx <= qty; slotIdx++ {
			if cErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID: rec.ID,
				OrderNo:       canonicalOrderNo,
				SKUKey:        skuKey,
				SlotIndex:     slotIdx,
				State:         "claimed",
				SupplierID:    &sup.ID,
				UpstreamSKU:   candSKU,
			}); cErr != nil {
				return nil, nil, sup, cErr
			}
		}

		res, pErr := cand.Adapter.Purchase(ctx, types.PurchaseRequest{
			SKU:            candSKU,
			Quantity:       qty,
			IdempotencyKey: idemKey,
			OrderCtx: map[string]any{
				"order_no":   canonicalOrderNo,
				"buyer_id":   order.BuyerID,
				"item_id":    order.ItemID,
				"account_id": account.AccountID,
				"amount_cny": suppliers.Round2(order.Amount),
				"sku_code":   product.SKUCode,
			},
			Params: suppliers.ParseJSONMap(cand.Binding.SupplierParamsJSON),
		})
		if pErr != nil {
			if se, ok := errors.AsType[*types.SupplierError](pErr); ok && se != nil {
				if se.Ambiguous || strings.TrimSpace(se.UpstreamOrderID) != "" || se.Code == "pending_delivery" {
					if cpErr := s.checkpointAmbiguousOrPendingSlot(ctx, rec, canonicalOrderNo, skuKey, 1, sup.ID, candSKU, se); cpErr != nil {
						return nil, nil, sup, errors.Join(pErr, cpErr)
					}
					return nil, nil, sup, pErr
				}
				if isDefinitePrePurchaseFailoverError(se) && candIdx+1 < len(evalRes.Passing) {
					next := evalRes.Passing[candIdx+1]
					s.logSourceSelectionOrFailover(
						ctx, order.ID, canonicalOrderNo, skuKey, actor, "warn",
						fmt.Sprintf("供货商「%s」下单前失败(%s)，自动切换备用货源「%s」（SKU：%s）",
							sup.Name, se.Code, next.SupplierName, next.Binding.UpstreamSKU),
						map[string]any{
							"failover":           true,
							"from_supplier_id":   sup.ID,
							"from_upstream_sku":  candSKU,
							"fail_code":          se.Code,
							"to_supplier_id":     next.Binding.SupplierID,
							"to_upstream_sku":    next.Binding.UpstreamSKU,
							"to_cost_cny":        next.CostCNY,
						},
					)
					continue
				}
			}
			return nil, nil, sup, pErr
		}

		if res.Status != "delivered" || strings.TrimSpace(res.Content) == "" {
			se := &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: res.UpstreamOrderID,
				RawStatus:       res.RawStatus,
				Message:         fmt.Sprintf("上游订单 %s 已创建但尚未发货（状态 %s），稍后将自动回查", res.UpstreamOrderID, res.RawStatus),
			}
			if cpErr := s.checkpointAmbiguousOrPendingSlot(ctx, rec, canonicalOrderNo, skuKey, 1, sup.ID, candSKU, se); cpErr != nil {
				return nil, nil, sup, errors.Join(se, cpErr)
			}
			return nil, nil, sup, se
		}

		cost := cand.CostCNY
		if res.CostCNY != nil {
			cost = res.CostCNY
		}
		rawSt := res.RawStatus
		if rawSt == "" {
			rawSt = "delivered"
		}
		rec.ExternalOrderID = res.UpstreamOrderID
		rec.CostCNY = cost
		rec.UpstreamStatus = rawSt
		items := splitBatchContent(res.Content, qty)
		if pErr := s.persistNativeBatchSlotsWithSKU(ctx, rec, canonicalOrderNo, skuKey, items, res.UpstreamOrderID, cost, rawSt, candSKU); pErr != nil {
			return nil, nil, sup, pErr
		}
		return items, items, sup, nil
	}

	return nil, nil, nil, &types.SupplierError{Code: "lookup_failed", Message: "所有可用货源均下单失败"}
}

type lockedSlotTarget struct {
	sup    *db.Supplier
	adp    types.SupplierAdapter
	sku    string
	params string
}

func (s *Service) fulfillSupplierPerSlotMultiSource(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey, subDeliveriesJSON string,
	product *db.Product,
	order *db.Order,
	account *db.Account,
	qty int,
	actor string,
	bindings []db.ProductSupplierBinding,
	getSupplierAndAdapter func(int64) (*db.Supplier, types.SupplierAdapter, error),
	supplierOpts []suppliers.BuildOption,
) ([]string, []string, *db.Supplier, error) {
	slots, err := s.loadFulfillmentSlots(ctx, s.Store.DB, canonicalOrderNo, skuKey)
	if err != nil {
		return nil, nil, nil, err
	}
	slotAmbiguous := make(map[int]bool, len(slots))
	for idx, sl := range slots {
		if sl.State == "ambiguous" {
			slotAmbiguous[idx] = true
		}
	}
	byIdx := mergeSlotsIntoSubDeliveryMap(slots, parseSubDeliveryMap(subDeliveriesJSON))
	strictLocked := make(map[int]lockedSlotTarget)
	var lastUsedSup *db.Supplier

	// Step A: Reconcile/lookup all already-created pending or ambiguous slots BEFORE Preflight
	// so an already-succeeded ambiguous purchase isn't blocked by depleted balance or last-item OOS.
	for i := 1; i <= qty; i++ {
		cur, exists := byIdx[i]
		if exists && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			if cur.SupplierID != nil && *cur.SupplierID > 0 {
				if sup, _, lErr := getSupplierAndAdapter(*cur.SupplierID); lErr == nil {
					lastUsedSup = sup
				}
			}
			continue
		}

		isSlotAmbiguous := slotAmbiguous[i] ||
			cur.UpstreamStatus == "ambiguous" ||
			(len(slots) == 0 && i == 1 && (strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "ambiguous") || strings.EqualFold(strings.TrimSpace(rec.ErrorCode), "SUPPLIER_AMBIGUOUS")))

		if exists && strings.TrimSpace(cur.UpstreamOrderID) != "" {
			lockedSupID, lockedSKU, _ := resolveLockedSlotTarget(cur.SupplierID, cur.UpstreamSKU, rec, product, bindings)
			if lockedSupID == nil || *lockedSupID <= 0 {
				return nil, nil, lastUsedSup, &types.SupplierError{
					Code:            "pending_delivery",
					UpstreamOrderID: cur.UpstreamOrderID,
					RawStatus:       cur.UpstreamStatus,
					Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 缺少供货商信息，已拦截防重下单", i, qty, cur.UpstreamOrderID),
				}
			}
			slotSup, slotAdp, lErr := getSupplierAndAdapter(*lockedSupID)
			if lErr != nil {
				items, unsent, fErr := s.finishPartialOrError(byIdx, qty, lErr)
				return items, unsent, slotSup, fErr
			}
			lastUsedSup = slotSup
			rec.SupplierID = &slotSup.ID

			if slotAdp.Capabilities().OrderLookup {
				looked, lkErr := slotAdp.LookupOrder(ctx, cur.UpstreamOrderID)
				if lkErr != nil {
					items, unsent, fErr := s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件回查失败: %w", i, qty, lkErr))
					return items, unsent, slotSup, fErr
				}
				if looked.Status == "delivered" && strings.TrimSpace(looked.Content) != "" {
					oid := looked.UpstreamOrderID
					if oid == "" {
						oid = cur.UpstreamOrderID
					}
					cost := looked.CostCNY
					if cost == nil {
						cost = cur.CostCNY
					}
					rawSt := looked.RawStatus
					if rawSt == "" {
						rawSt = "delivered"
					}
					byIdx[i] = subDeliveryEntry{
						Index:           i,
						Status:          "delivered",
						Content:         looked.Content,
						SupplierID:      &slotSup.ID,
						UpstreamSKU:     lockedSKU,
						UpstreamOrderID: oid,
						CostCNY:         cost,
						UpstreamStatus:  rawSt,
						SentToBuyer:     cur.SentToBuyer,
					}
					if pErr := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr != nil {
						return nil, nil, slotSup, pErr
					}
					continue
				}
				rawSt := looked.RawStatus
				if rawSt == "" {
					rawSt = cur.UpstreamStatus
				}
				if rawSt != "" {
					rec.UpstreamStatus = rawSt
				}
				return nil, nil, slotSup, &types.SupplierError{
					Code:            "pending_delivery",
					UpstreamOrderID: cur.UpstreamOrderID,
					RawStatus:       rawSt,
					Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 尚未发货（状态 %s），稍后重试", i, qty, cur.UpstreamOrderID, rawSt),
				}
			}
			return nil, nil, slotSup, &types.SupplierError{
				Code:            "pending_delivery",
				UpstreamOrderID: cur.UpstreamOrderID,
				RawStatus:       cur.UpstreamStatus,
				Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 已创建但供货商未配置回查接口，稍后重试", i, qty, cur.UpstreamOrderID),
			}
		}

		if isSlotAmbiguous {
			lockedSupID, lockedSKU, lockedParams := resolveLockedSlotTarget(cur.SupplierID, cur.UpstreamSKU, rec, product, bindings)
			if lockedSupID == nil || *lockedSupID <= 0 {
				return nil, nil, lastUsedSup, &types.SupplierError{
					Code:      "upstream_reconcile_failed",
					Ambiguous: true,
					Message:   fmt.Sprintf("第 %d/%d 件处于疑似超时状态且缺少供货商记录，已拦截防重下单", i, qty),
				}
			}
			slotSup, slotAdp, lErr := getSupplierAndAdapter(*lockedSupID)
			if lErr != nil {
				items, unsent, fErr := s.finishPartialOrError(byIdx, qty, lErr)
				return items, unsent, slotSup, fErr
			}
			lastUsedSup = slotSup
			rec.SupplierID = &slotSup.ID
			effProd := makeEffectiveSupplierProduct(product, slotSup.ID, lockedSKU, lockedParams)
			idemKey := suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, i)

			del, outcome, recErr := suppliers.ReconcileSlotBeforeRetry(ctx, slotAdp, &effProd, idemKey, "")
			switch outcome {
			case suppliers.ReconcileOutcomeDelivered:
				rawSt := del.UpstreamStatus
				if rawSt == "" {
					rawSt = "delivered"
				}
				cost := del.CostCNY
				if cost == nil {
					cost = cur.CostCNY
				}
				byIdx[i] = subDeliveryEntry{
					Index:           i,
					Status:          "delivered",
					Content:         del.Content,
					SupplierID:      &slotSup.ID,
					UpstreamSKU:     lockedSKU,
					UpstreamOrderID: del.UpstreamOrderID,
					CostCNY:         cost,
					UpstreamStatus:  rawSt,
					SentToBuyer:     cur.SentToBuyer,
				}
				if pErr := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr != nil {
					return nil, nil, slotSup, pErr
				}
				continue

			case suppliers.ReconcileOutcomePending, suppliers.ReconcileOutcomeError:
				if se, ok := errors.AsType[*types.SupplierError](recErr); ok && se != nil {
					if se.UpstreamOrderID != "" {
						byIdx[i] = subDeliveryEntry{
							Index:           i,
							Status:          "pending",
							SupplierID:      &slotSup.ID,
							UpstreamSKU:     lockedSKU,
							UpstreamOrderID: se.UpstreamOrderID,
							UpstreamStatus:  se.RawStatus,
							SentToBuyer:     cur.SentToBuyer,
						}
						if pErr := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr != nil {
							return nil, nil, slotSup, errors.Join(recErr, pErr)
						}
						if se.RawStatus != "" {
							rec.UpstreamStatus = se.RawStatus
						}
					} else if se.Ambiguous {
						rec.UpstreamStatus = "ambiguous"
						if cErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
							FulfillmentID: rec.ID,
							OrderNo:       canonicalOrderNo,
							SKUKey:        skuKey,
							SlotIndex:     i,
							State:         "ambiguous",
							SupplierID:    &slotSup.ID,
							UpstreamSKU:   lockedSKU,
						}); cErr != nil {
							return nil, nil, slotSup, errors.Join(recErr, cErr)
						}
					}
				}
				items, unsent, fErr := s.finishPartialOrError(byIdx, qty, recErr)
				return items, unsent, slotSup, fErr

			case suppliers.ReconcileOutcomeUnsupported:
				// Strictly lock slot i to this supplier; NEVER fail over!
				strictLocked[i] = lockedSlotTarget{
					sup:    slotSup,
					adp:    slotAdp,
					sku:    lockedSKU,
					params: lockedParams,
				}

			case suppliers.ReconcileOutcomeConfirmedAbsent:
				// Confirmed absent on upstream order history: clear stale ambiguous state for slot i
				// so subsequent definite errors on backups don't inherit stale 'ambiguous'.
				slotAmbiguous[i] = false
				cur.UpstreamStatus = ""
				cur.UpstreamOrderID = ""
				byIdx[i] = cur
				if strings.EqualFold(strings.TrimSpace(rec.UpstreamStatus), "ambiguous") {
					rec.UpstreamStatus = ""
				}
				if strings.EqualFold(strings.TrimSpace(rec.ErrorCode), "SUPPLIER_AMBIGUOUS") {
					rec.ErrorCode = ""
				}
				if cpErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
					FulfillmentID: rec.ID,
					OrderNo:       canonicalOrderNo,
					SKUKey:        skuKey,
					SlotIndex:     i,
					State:         "claimed",
				}); cpErr != nil {
					return nil, nil, slotSup, cpErr
				}
				if cpErr := execCriticalCheckpoint(ctx, "clear_slot_confirmed_absent_ambiguous", func(cpCtx context.Context) error {
					_, uErr := s.Store.DB.ExecContext(cpCtx, `
						UPDATE fulfillments
						SET upstream_status = CASE WHEN LOWER(TRIM(upstream_status)) = 'ambiguous' THEN '' ELSE upstream_status END,
						    error_code = CASE WHEN UPPER(TRIM(error_code)) = 'SUPPLIER_AMBIGUOUS' THEN '' ELSE error_code END,
						    updated_at = ?
						WHERE id = ?
					`, db.FormatUTCTime(db.NowUTC()), rec.ID)
					return uErr
				}); cpErr != nil {
					return nil, nil, slotSup, cpErr
				}
			}
		}
	}

	// Step B: Evaluate multi-source candidates for remaining fresh slots.
	alreadySpent := 0.0
	needFreshCount := 0
	for i := 1; i <= qty; i++ {
		it, ok := byIdx[i]
		if ok && it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			if it.CostCNY != nil {
				alreadySpent += *it.CostCNY
			}
			continue
		}
		if _, isStrict := strictLocked[i]; !isStrict {
			if !ok || strings.TrimSpace(it.UpstreamOrderID) == "" {
				needFreshCount++
			}
		}
	}

	var (
		evalRes      *suppliers.BindingsEvaluationResult
		freshEvalErr error
	)
	if needFreshCount > 0 {
		var evalErr error
		evalRes, evalErr = suppliers.EvaluateBindings(ctx, s.Store, product, order.Amount-alreadySpent, needFreshCount, supplierOpts...)
		if evalErr != nil {
			freshEvalErr = evalErr
		} else {
			if len(strictLocked) > 0 && len(evalRes.Passing) > 0 {
				strictCountBySup := make(map[int64]int, len(strictLocked))
				for _, lt := range strictLocked {
					if lt.sup != nil {
						strictCountBySup[lt.sup.ID]++
					}
				}
				filtered := make([]suppliers.BindingCandidateEvaluation, 0, len(evalRes.Passing))
				var filteredErr error
				for _, cand := range evalRes.Passing {
					extra := strictCountBySup[cand.Binding.SupplierID]
					if extra > 0 {
						effProd := makeEffectiveSupplierProduct(product, cand.Supplier.ID, cand.Binding.UpstreamSKU, cand.Binding.SupplierParamsJSON)
						pfCombined := suppliers.Preflight(ctx, cand.Adapter, &effProd, order.Amount-alreadySpent, needFreshCount+extra, true)
						if !pfCombined.OK {
							code := pfCombined.BlockedReason
							if code == "" {
								code = "lookup_failed"
							}
							filteredErr = &types.SupplierError{Code: code, StatusCode: pfCombined.StatusCode, Message: pfCombined.Error}
							continue
						}
					}
					filtered = append(filtered, cand)
				}
				evalRes.Passing = filtered
				if len(evalRes.Passing) > 0 {
					sel := evalRes.Passing[0]
					evalRes.Selected = &sel
				} else {
					evalRes.Selected = nil
					if filteredErr != nil {
						freshEvalErr = filteredErr
					}
				}
			}
			if freshEvalErr == nil && len(evalRes.Passing) == 0 {
				code := evalRes.BlockedReason
				if code == "" {
					code = "lookup_failed"
				}
				freshEvalErr = &types.SupplierError{Code: code, Message: evalRes.Error}
			}
			if freshEvalErr == nil && len(evalRes.Evaluations) > 1 && evalRes.Selected != nil {
				s.logSourceSelectionOrFailover(
					ctx, order.ID, canonicalOrderNo, skuKey, actor, "ok",
					fmt.Sprintf("多源比价选中供货商「%s」（SKU：%s，总成本：¥%s，共 %d 件）",
						evalRes.Selected.SupplierName, evalRes.Selected.Binding.UpstreamSKU, formatOptCost(evalRes.Selected.CostCNY), needFreshCount),
					map[string]any{
						"selected_supplier_id":   evalRes.Selected.Binding.SupplierID,
						"selected_supplier_name": evalRes.Selected.SupplierName,
						"selected_upstream_sku":  evalRes.Selected.Binding.UpstreamSKU,
						"selected_cost_cny":      evalRes.Selected.CostCNY,
						"quantity":               needFreshCount,
					},
				)
			}
		}
		if freshEvalErr != nil && len(strictLocked) == 0 {
			items, unsent, fErr := s.finishPartialOrError(byIdx, qty, freshEvalErr)
			return items, unsent, lastUsedSup, fErr
		}
	}

	// Step C: Purchase remaining slots 1..qty with per-slot isolation and failover.
	activeCandIdx := 0
	preflightedCand := map[int]bool{0: len(strictLocked) == 0}

	for i := 1; i <= qty; i++ {
		cur, exists := byIdx[i]
		if exists && cur.Status == "delivered" && strings.TrimSpace(cur.Content) != "" {
			continue
		}

		// Strictly locked slot (prior ambiguous with unsupported OrderHistoryProvider):
		if locked, isStrict := strictLocked[i]; isStrict {
			lastUsedSup = locked.sup
			rec.SupplierID = &locked.sup.ID
			effProd := makeEffectiveSupplierProduct(product, locked.sup.ID, locked.sku, locked.params)
			if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID: rec.ID,
				OrderNo:       canonicalOrderNo,
				SKUKey:        skuKey,
				SlotIndex:     i,
				State:         "ambiguous",
				SupplierID:    &locked.sup.ID,
				UpstreamSKU:   locked.sku,
			}); err != nil {
				return nil, nil, locked.sup, err
			}

			remNeed, remAmount := remainingSlotNeedAndBudget(byIdx, qty, order.Amount)
			unitAmount := remAmount
			if remNeed > 0 {
				unitAmount = suppliers.Round2(remAmount / float64(remNeed))
			}
			pf := suppliers.Preflight(ctx, locked.adp, &effProd, unitAmount, 1, true)
			if pf.OK && product.PriceRefCostCNY != nil && *product.PriceRefCostCNY > 0 && product.CostDropGuardPct > 0 &&
				pf.Upstream != nil && pf.Upstream.PriceCNY != nil && *pf.Upstream.PriceCNY >= 0 {
				dropPct := ((*product.PriceRefCostCNY - *pf.Upstream.PriceCNY) / *product.PriceRefCostCNY) * 100.0
				if dropPct > product.CostDropGuardPct+1e-9 {
					pf = &suppliers.PreflightResult{OK: false, BlockedReason: "cost_drop_anomaly", Error: "上游成本异常暴跌已拦截"}
				}
			}
			if !pf.OK {
				code := pf.BlockedReason
				if code == "" {
					code = "lookup_failed"
				}
				items, unsent, fErr := s.finishPartialOrError(byIdx, qty, &types.SupplierError{Code: code, StatusCode: pf.StatusCode, Message: pf.Error})
				return items, unsent, locked.sup, fErr
			}

			res, pErr := locked.adp.Purchase(ctx, types.PurchaseRequest{
				SKU:            locked.sku,
				Quantity:       1,
				IdempotencyKey: suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, i),
				OrderCtx: map[string]any{
					"order_no":   canonicalOrderNo,
					"sku_key":    skuKey,
					"sub_index":  i,
					"buyer_id":   order.BuyerID,
					"item_id":    order.ItemID,
					"account_id": account.AccountID,
					"amount_cny": suppliers.Round2(order.Amount / float64(qty)),
					"sku_code":   product.SKUCode,
				},
				Params: suppliers.ParseJSONMap(locked.params),
			})
			if pErr != nil {
				if se, ok := errors.AsType[*types.SupplierError](pErr); ok && se != nil {
					if se.UpstreamOrderID != "" {
						byIdx[i] = subDeliveryEntry{
							Index:           i,
							Status:          "pending",
							SupplierID:      &locked.sup.ID,
							UpstreamSKU:     locked.sku,
							UpstreamOrderID: se.UpstreamOrderID,
							UpstreamStatus:  se.RawStatus,
							SentToBuyer:     cur.SentToBuyer,
						}
						if pErr2 := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr2 != nil {
							return nil, nil, locked.sup, errors.Join(pErr, pErr2)
						}
						if se.RawStatus != "" {
							rec.UpstreamStatus = se.RawStatus
						}
					} else if se.Ambiguous {
						rec.UpstreamStatus = "ambiguous"
						if cErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
							FulfillmentID: rec.ID,
							OrderNo:       canonicalOrderNo,
							SKUKey:        skuKey,
							SlotIndex:     i,
							State:         "ambiguous",
							SupplierID:    &locked.sup.ID,
							UpstreamSKU:   locked.sku,
						}); cErr != nil {
							return nil, nil, locked.sup, errors.Join(pErr, cErr)
						}
					}
				}
				items, unsent, fErr := s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, pErr))
				return items, unsent, locked.sup, fErr
			}
			if res.Status != "delivered" || strings.TrimSpace(res.Content) == "" {
				byIdx[i] = subDeliveryEntry{
					Index:           i,
					Status:          "pending",
					SupplierID:      &locked.sup.ID,
					UpstreamSKU:     locked.sku,
					UpstreamOrderID: res.UpstreamOrderID,
					UpstreamStatus:  res.RawStatus,
					SentToBuyer:     cur.SentToBuyer,
				}
				if pErr2 := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr2 != nil {
					return nil, nil, locked.sup, pErr2
				}
				if res.RawStatus != "" {
					rec.UpstreamStatus = res.RawStatus
				}
				return nil, nil, locked.sup, &types.SupplierError{
					Code:            "pending_delivery",
					UpstreamOrderID: res.UpstreamOrderID,
					RawStatus:       res.RawStatus,
					Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 已创建但尚未发货（状态 %s）", i, qty, res.UpstreamOrderID, res.RawStatus),
				}
			}

			itemCost := res.CostCNY
			if itemCost == nil && pf.CostCNY != nil {
				u := suppliers.Round2(*pf.CostCNY)
				itemCost = &u
			}
			rawSt := res.RawStatus
			if rawSt == "" {
				rawSt = "delivered"
			}
			byIdx[i] = subDeliveryEntry{
				Index:           i,
				Status:          "delivered",
				Content:         res.Content,
				SupplierID:      &locked.sup.ID,
				UpstreamSKU:     locked.sku,
				UpstreamOrderID: res.UpstreamOrderID,
				CostCNY:         itemCost,
				UpstreamStatus:  rawSt,
				SentToBuyer:     cur.SentToBuyer,
			}
			if pErr2 := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); pErr2 != nil {
				return nil, nil, locked.sup, pErr2
			}
			continue
		}

		// Fresh slot: try passing candidates starting at activeCandIdx, failing over on definite pre-purchase errors.
		if freshEvalErr != nil || evalRes == nil {
			errToReturn := freshEvalErr
			if errToReturn == nil {
				errToReturn = &types.SupplierError{Code: "lookup_failed", Message: "无可用供货商货源"}
			}
			items, unsent, fErr := s.finishPartialOrError(byIdx, qty, errToReturn)
			return items, unsent, lastUsedSup, fErr
		}
		slotDelivered := false
		for candIdx := activeCandIdx; candIdx < len(evalRes.Passing); candIdx++ {
			cand := evalRes.Passing[candIdx]
			sup := cand.Supplier
			lastUsedSup = sup
			candSKU := strings.TrimSpace(cand.Binding.UpstreamSKU)
			effProd := makeEffectiveSupplierProduct(product, sup.ID, candSKU, cand.Binding.SupplierParamsJSON)

			var unitCost *float64
			if cand.UnitCostCNY != nil {
				uc := *cand.UnitCostCNY
				unitCost = &uc
			} else if cand.CostCNY != nil && needFreshCount > 0 {
				uc := suppliers.Round2(*cand.CostCNY / float64(needFreshCount))
				unitCost = &uc
			}

			if !preflightedCand[candIdx] {
				remNeed, remAmount := remainingSlotNeedAndBudget(byIdx, qty, order.Amount)
				pf := suppliers.Preflight(ctx, cand.Adapter, &effProd, remAmount, remNeed, true)
				if pf.OK && product.PriceRefCostCNY != nil && *product.PriceRefCostCNY > 0 && product.CostDropGuardPct > 0 &&
					pf.Upstream != nil && pf.Upstream.PriceCNY != nil && *pf.Upstream.PriceCNY >= 0 {
					dropPct := ((*product.PriceRefCostCNY - *pf.Upstream.PriceCNY) / *product.PriceRefCostCNY) * 100.0
					if dropPct > product.CostDropGuardPct+1e-9 {
						pf = (&suppliers.PreflightResult{OK: false, BlockedReason: "cost_drop_anomaly", Error: "上游成本异常暴跌已拦截"})
					}
				}
				if !pf.OK {
					se := &types.SupplierError{Code: pf.BlockedReason, StatusCode: pf.StatusCode, Message: pf.Error}
					if se.Code == "" {
						se.Code = "lookup_failed"
					}
					if isDefinitePrePurchaseFailoverError(se) && candIdx+1 < len(evalRes.Passing) {
						next := evalRes.Passing[candIdx+1]
						s.logSourceSelectionOrFailover(
							ctx, order.ID, canonicalOrderNo, skuKey, actor, "warn",
							fmt.Sprintf("第 %d/%d 件切换备用货源「%s」（原货源「%s」预检失败：%s）",
								i, qty, next.SupplierName, sup.Name, se.Code),
							map[string]any{
								"failover":          true,
								"slot_index":        i,
								"from_supplier_id":  sup.ID,
								"from_upstream_sku": candSKU,
								"fail_code":         se.Code,
								"to_supplier_id":    next.Binding.SupplierID,
								"to_upstream_sku":   next.Binding.UpstreamSKU,
							},
						)
						continue
					}
					items, unsent, fErr := s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, se))
					return items, unsent, sup, fErr
				}
				preflightedCand[candIdx] = true
				if pf.CostCNY != nil && remNeed > 0 {
					uc := suppliers.Round2(*pf.CostCNY / float64(remNeed))
					unitCost = &uc
				}
			}

			rec.SupplierID = &sup.ID
			if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
				FulfillmentID:   rec.ID,
				OrderNo:         canonicalOrderNo,
				SKUKey:          skuKey,
				SlotIndex:       i,
				State:           "claimed",
				SupplierID:      &sup.ID,
				UpstreamSKU:     candSKU,
				UpstreamOrderID: cur.UpstreamOrderID,
			}); err != nil {
				return nil, nil, sup, err
			}

			res, pErr := cand.Adapter.Purchase(ctx, types.PurchaseRequest{
				SKU:            candSKU,
				Quantity:       1,
				IdempotencyKey: suppliers.MakeSlotIdempotencyKey(canonicalOrderNo, skuKey, i),
				OrderCtx: map[string]any{
					"order_no":   canonicalOrderNo,
					"sku_key":    skuKey,
					"sub_index":  i,
					"buyer_id":   order.BuyerID,
					"item_id":    order.ItemID,
					"account_id": account.AccountID,
					"amount_cny": suppliers.Round2(order.Amount / float64(qty)),
					"sku_code":   product.SKUCode,
				},
				Params: suppliers.ParseJSONMap(cand.Binding.SupplierParamsJSON),
			})
			if pErr != nil {
				if se, ok := errors.AsType[*types.SupplierError](pErr); ok && se != nil {
					if se.UpstreamOrderID != "" {
						byIdx[i] = subDeliveryEntry{
							Index:           i,
							Status:          "pending",
							SupplierID:      &sup.ID,
							UpstreamSKU:     candSKU,
							UpstreamOrderID: se.UpstreamOrderID,
							UpstreamStatus:  se.RawStatus,
							SentToBuyer:     cur.SentToBuyer,
						}
						if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
							return nil, nil, sup, errors.Join(pErr, err)
						}
						if se.RawStatus != "" {
							rec.UpstreamStatus = se.RawStatus
						}
						items, unsent, fErr := s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, pErr))
						return items, unsent, sup, fErr
					}
					if se.Ambiguous || se.Code == "pending_delivery" {
						rec.UpstreamStatus = "ambiguous"
						if cErr := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
							FulfillmentID: rec.ID,
							OrderNo:       canonicalOrderNo,
							SKUKey:        skuKey,
							SlotIndex:     i,
							State:         "ambiguous",
							SupplierID:    &sup.ID,
							UpstreamSKU:   candSKU,
						}); cErr != nil {
							return nil, nil, sup, errors.Join(pErr, cErr)
						}
						items, unsent, fErr := s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, pErr))
						return items, unsent, sup, fErr
					}
					if isDefinitePrePurchaseFailoverError(se) && candIdx+1 < len(evalRes.Passing) {
						next := evalRes.Passing[candIdx+1]
						s.logSourceSelectionOrFailover(
							ctx, order.ID, canonicalOrderNo, skuKey, actor, "warn",
							fmt.Sprintf("第 %d/%d 件供货商「%s」失败(%s)，自动切换备用货源「%s」（SKU：%s）",
								i, qty, sup.Name, se.Code, next.SupplierName, next.Binding.UpstreamSKU),
							map[string]any{
								"failover":          true,
								"slot_index":        i,
								"from_supplier_id":  sup.ID,
								"from_upstream_sku": candSKU,
								"fail_code":         se.Code,
								"to_supplier_id":    next.Binding.SupplierID,
								"to_upstream_sku":   next.Binding.UpstreamSKU,
							},
						)
						continue
					}
				}
				items, unsent, fErr := s.finishPartialOrError(byIdx, qty, fmt.Errorf("第 %d/%d 件采购失败: %w", i, qty, pErr))
				return items, unsent, sup, fErr
			}

			if res.Status != "delivered" || strings.TrimSpace(res.Content) == "" {
				byIdx[i] = subDeliveryEntry{
					Index:           i,
					Status:          "pending",
					SupplierID:      &sup.ID,
					UpstreamSKU:     candSKU,
					UpstreamOrderID: res.UpstreamOrderID,
					UpstreamStatus:  res.RawStatus,
					SentToBuyer:     cur.SentToBuyer,
				}
				if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
					return nil, nil, sup, err
				}
				if res.RawStatus != "" {
					rec.UpstreamStatus = res.RawStatus
				}
				return nil, nil, sup, &types.SupplierError{
					Code:            "pending_delivery",
					UpstreamOrderID: res.UpstreamOrderID,
					RawStatus:       res.RawStatus,
					Message:         fmt.Sprintf("第 %d/%d 件上游订单 %s 已创建但尚未发货（状态 %s）", i, qty, res.UpstreamOrderID, res.RawStatus),
				}
			}

			itemCost := res.CostCNY
			if itemCost == nil {
				itemCost = unitCost
			}
			rawSt := res.RawStatus
			if rawSt == "" {
				rawSt = "delivered"
			}
			byIdx[i] = subDeliveryEntry{
				Index:           i,
				Status:          "delivered",
				Content:         res.Content,
				SupplierID:      &sup.ID,
				UpstreamSKU:     candSKU,
				UpstreamOrderID: res.UpstreamOrderID,
				CostCNY:         itemCost,
				UpstreamStatus:  rawSt,
				SentToBuyer:     cur.SentToBuyer,
			}
			if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, qty, byIdx); err != nil {
				return nil, nil, sup, err
			}
			activeCandIdx = candIdx
			slotDelivered = true
			break
		}
		if !slotDelivered {
			items, unsent, fErr := s.finishPartialOrError(byIdx, qty, &types.SupplierError{Code: "lookup_failed", Message: fmt.Sprintf("第 %d/%d 件所有可用货源均采购失败", i, qty)})
			return items, unsent, lastUsedSup, fErr
		}
	}

	contents := make([]string, 0, qty)
	unsent := make([]string, 0, qty)
	for i := 1; i <= qty; i++ {
		contents = append(contents, byIdx[i].Content)
		if !byIdx[i].SentToBuyer {
			unsent = append(unsent, byIdx[i].Content)
		}
	}
	return contents, unsent, lastUsedSup, nil
}

func remainingSlotNeedAndBudget(byIdx map[int]subDeliveryEntry, qty int, totalAmount float64) (int, float64) {
	rem := 0
	spent := 0.0
	for i := 1; i <= qty; i++ {
		if it, ok := byIdx[i]; ok && it.Status == "delivered" && strings.TrimSpace(it.Content) != "" {
			if it.CostCNY != nil {
				spent += *it.CostCNY
			}
			continue
		}
		rem++
	}
	if rem < 1 {
		rem = 1
	}
	return rem, totalAmount - spent
}

func (s *Service) checkpointAmbiguousOrPendingSlot(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey string,
	slotIdx int,
	supplierID int64,
	upstreamSKU string,
	se *types.SupplierError,
) error {
	if se == nil {
		return nil
	}
	slotState := "claimed"
	if se.Ambiguous {
		slotState = "ambiguous"
		rec.UpstreamStatus = "ambiguous"
	} else if strings.TrimSpace(se.RawStatus) != "" {
		rec.UpstreamStatus = strings.TrimSpace(se.RawStatus)
	}
	if strings.TrimSpace(se.UpstreamOrderID) != "" {
		rec.ExternalOrderID = strings.TrimSpace(se.UpstreamOrderID)
	}
	if se.UpstreamOrderID != "" || se.Ambiguous {
		if err := s.upsertFulfillmentSlot(ctx, db.FulfillmentSlot{
			FulfillmentID:   rec.ID,
			OrderNo:         canonicalOrderNo,
			SKUKey:          skuKey,
			SlotIndex:       slotIdx,
			State:           slotState,
			SupplierID:      &supplierID,
			UpstreamSKU:     upstreamSKU,
			UpstreamOrderID: se.UpstreamOrderID,
		}); err != nil {
			return err
		}
		if err := execCriticalCheckpoint(ctx, "checkpoint_pending_supplier_order_id", func(cpCtx context.Context) error {
			_, uErr := s.Store.DB.ExecContext(cpCtx, `
				UPDATE fulfillments SET external_order_id = ?, supplier_id = ?, upstream_status = ?, updated_at = ? WHERE id = ?
			`, rec.ExternalOrderID, rec.SupplierID, rec.UpstreamStatus, db.FormatUTCTime(db.NowUTC()), rec.ID)
			return uErr
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) persistNativeBatchSlotsWithSKU(
	ctx context.Context,
	rec *db.Fulfillment,
	canonicalOrderNo, skuKey string,
	items []string,
	upstreamOrderID string,
	totalCostCNY *float64,
	upstreamStatus string,
	upstreamSKU string,
) error {
	n := len(items)
	if n == 0 {
		return nil
	}
	var unitCost *float64
	if totalCostCNY != nil {
		u := suppliers.Round2(*totalCostCNY / float64(n))
		unitCost = &u
	}
	byIdx := make(map[int]subDeliveryEntry, n)
	for idx, item := range items {
		costForSlot := unitCost
		if idx == n-1 && totalCostCNY != nil && n > 1 && unitCost != nil {
			rem := suppliers.Round2(*totalCostCNY - (*unitCost * float64(n-1)))
			costForSlot = &rem
		}
		byIdx[idx+1] = subDeliveryEntry{
			Index:           idx + 1,
			Status:          "delivered",
			Content:         item,
			SupplierID:      rec.SupplierID,
			UpstreamSKU:     upstreamSKU,
			UpstreamOrderID: upstreamOrderID,
			CostCNY:         costForSlot,
			UpstreamStatus:  upstreamStatus,
		}
	}
	if err := s.persistSubDeliveryState(ctx, rec, canonicalOrderNo, skuKey, n, byIdx); err != nil {
		return err
	}
	rec.ExternalOrderID = upstreamOrderID
	rec.CostCNY = totalCostCNY
	return nil
}

func formatOptCost(c *float64) string {
	if c == nil {
		return "未知"
	}
	return fmt.Sprintf("%.2f", *c)
}
