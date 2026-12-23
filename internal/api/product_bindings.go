package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/suppliers"
	"github.com/wrs0918/xyhub/internal/types"
)

type productBindingDTO struct {
	ID              int64          `json:"id"`
	ProductID       int64          `json:"product_id"`
	SupplierID      int64          `json:"supplier_id"`
	UpstreamSKU     string         `json:"upstream_sku"`
	SupplierParams  map[string]any `json:"supplier_params"`
	Priority        int            `json:"priority"`
	WarrantyTier    string         `json:"warranty_tier"`
	DeliveryMethod  string         `json:"delivery_method"`
	Enabled         bool           `json:"enabled"`
	Verified        bool           `json:"verified"`
	LastCostCNY     *float64       `json:"last_cost_cny"`
	LastStock       *int           `json:"last_stock"`
	LastCheckedAt   *string        `json:"last_checked_at"`
	LastError       string         `json:"last_error"`
	SupplierName    string         `json:"supplier_name"`
	SupplierAdapter string         `json:"supplier_adapter"`
	SupplierEnabled bool           `json:"supplier_enabled"`
	LastBalance     *float64       `json:"last_balance"`
	BalanceCurrency string         `json:"balance_currency"`
	CreatedAt       string         `json:"created_at"`
	UpdatedAt       string         `json:"updated_at"`
}

type supplierSummaryInfo struct {
	Name            string
	Adapter         string
	Enabled         bool
	LastBalance     *float64
	BalanceCurrency string
}

func (s *Server) loadSupplierSummaryMap(ctx context.Context, supplierIDs []int64) (map[int64]supplierSummaryInfo, error) {
	out := make(map[int64]supplierSummaryInfo, len(supplierIDs))
	if len(supplierIDs) == 0 {
		return out, nil
	}
	seen := make(map[int64]struct{}, len(supplierIDs))
	placeholders := make([]string, 0, len(supplierIDs))
	args := make([]any, 0, len(supplierIDs))
	for _, sid := range supplierIDs {
		if sid <= 0 {
			continue
		}
		if _, ok := seen[sid]; ok {
			continue
		}
		seen[sid] = struct{}{}
		placeholders = append(placeholders, "?")
		args = append(args, sid)
	}
	if len(args) == 0 {
		return out, nil
	}
	rows, err := s.Store.Reader().QueryContext(ctx, `
		SELECT id, name, adapter, enabled, last_balance, COALESCE(balance_currency, 'USD')
		FROM suppliers
		WHERE id IN (`+strings.Join(placeholders, ",")+`)
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query suppliers summary: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id   int64
			info supplierSummaryInfo
			bal  sql.NullFloat64
		)
		if scanErr := rows.Scan(&id, &info.Name, &info.Adapter, &info.Enabled, &bal, &info.BalanceCurrency); scanErr != nil {
			return nil, fmt.Errorf("scan supplier summary: %w", scanErr)
		}
		if bal.Valid {
			v := bal.Float64
			info.LastBalance = &v
		}
		if strings.TrimSpace(info.BalanceCurrency) == "" {
			info.BalanceCurrency = "USD"
		}
		out[id] = info
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate suppliers summary: %w", err)
	}
	return out, nil
}

func toProductBindingDTO(b db.ProductSupplierBinding, supMap map[int64]supplierSummaryInfo) productBindingDTO {
	params := suppliers.ParseJSONMap(b.SupplierParamsJSON)
	if params == nil {
		params = map[string]any{}
	}
	var checkedAtPtr *string
	if b.LastCheckedAt != nil {
		s := db.FormatUTCTime(*b.LastCheckedAt)
		checkedAtPtr = &s
	}
	dto := productBindingDTO{
		ID:              b.ID,
		ProductID:       b.ProductID,
		SupplierID:      b.SupplierID,
		UpstreamSKU:     b.UpstreamSKU,
		SupplierParams:  params,
		Priority:        b.Priority,
		WarrantyTier:    b.WarrantyTier,
		DeliveryMethod:  b.DeliveryMethod,
		Enabled:         b.Enabled,
		Verified:        b.Verified,
		LastCostCNY:     b.LastCostCNY,
		LastStock:       b.LastStock,
		LastCheckedAt:   checkedAtPtr,
		LastError:       b.LastError,
		BalanceCurrency: "USD",
		CreatedAt:       db.FormatUTCTime(b.CreatedAt),
		UpdatedAt:       db.FormatUTCTime(b.UpdatedAt),
	}
	if info, ok := supMap[b.SupplierID]; ok {
		dto.SupplierName = info.Name
		dto.SupplierAdapter = info.Adapter
		dto.SupplierEnabled = info.Enabled
		dto.LastBalance = info.LastBalance
		dto.BalanceCurrency = info.BalanceCurrency
	}
	return dto
}

func (s *Server) buildBindingDTO(ctx context.Context, b db.ProductSupplierBinding) (productBindingDTO, error) {
	supMap, err := s.loadSupplierSummaryMap(ctx, []int64{b.SupplierID})
	if err != nil {
		return productBindingDTO{}, err
	}
	return toProductBindingDTO(b, supMap), nil
}

func (s *Server) handleListProductBindings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	productID, err := parsePathInt64(r, "id")
	if err != nil || productID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	if _, err := s.ensureProductExists(ctx, productID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "商品不存在")
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}

	bindings, err := s.Store.ListProductSupplierBindings(ctx, productID)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	supIDs := make([]int64, 0, len(bindings))
	for _, b := range bindings {
		supIDs = append(supIDs, b.SupplierID)
	}
	supMap, err := s.loadSupplierSummaryMap(ctx, supIDs)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}

	out := make([]productBindingDTO, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, toProductBindingDTO(b, supMap))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateProductBinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	productID, err := parsePathInt64(r, "id")
	if err != nil || productID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	if _, err := s.ensureProductExists(ctx, productID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "商品不存在")
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}

	var body struct {
		SupplierID     int64          `json:"supplier_id"`
		UpstreamSKU    string         `json:"upstream_sku"`
		Priority       *int           `json:"priority"`
		WarrantyTier   *string        `json:"warranty_tier"`
		DeliveryMethod *string        `json:"delivery_method"`
		Enabled        *bool          `json:"enabled"`
		Verified       *bool          `json:"verified"`
		SupplierParams map[string]any `json:"supplier_params"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if body.SupplierID <= 0 {
		writeError(w, http.StatusBadRequest, "supplier_id 必须为正整数")
		return
	}
	var supExists int
	if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT 1 FROM suppliers WHERE id = ?`, body.SupplierID).Scan(&supExists); qErr != nil {
		if errors.Is(qErr, sql.ErrNoRows) {
			writeError(w, http.StatusBadRequest, "供货商不存在")
			return
		}
		writeInternalError(w, r, "api", qErr)
		return
	}
	upstreamSKU := strings.TrimSpace(body.UpstreamSKU)
	if upstreamSKU == "" {
		writeError(w, http.StatusBadRequest, "upstream_sku 不能为空")
		return
	}

	var warrantyTier string
	if body.WarrantyTier != nil {
		wt, ok := db.NormalizeWarrantyTier(*body.WarrantyTier)
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("无效的 warranty_tier: %q", *body.WarrantyTier))
			return
		}
		warrantyTier = wt
	}

	var deliveryMethod string
	if body.DeliveryMethod != nil {
		dm := db.NormalizeDeliveryMethod(*body.DeliveryMethod)
		if dm == "" {
			writeError(w, http.StatusBadRequest, "delivery_method 不能为空")
			return
		}
		deliveryMethod = dm
	}

	priority := 100
	if body.Priority != nil && *body.Priority > 0 {
		priority = *body.Priority
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	verified := false
	if body.Verified != nil {
		verified = *body.Verified
	}
	paramsJSON := "{}"
	if body.SupplierParams != nil {
		raw, mErr := json.Marshal(body.SupplierParams)
		if mErr != nil {
			writeError(w, http.StatusBadRequest, "supplier_params 格式无效")
			return
		}
		paramsJSON = string(raw)
	}

	created, err := s.Store.CreateProductSupplierBinding(ctx, db.ProductSupplierBinding{
		ProductID:          productID,
		SupplierID:         body.SupplierID,
		UpstreamSKU:        upstreamSKU,
		SupplierParamsJSON: paramsJSON,
		Priority:           priority,
		WarrantyTier:       warrantyTier,
		DeliveryMethod:     deliveryMethod,
		Enabled:            enabled,
		Verified:           verified,
	})
	if err != nil {
		if errors.Is(err, db.ErrInvalidWarrantyTier) || errors.Is(err, db.ErrInvalidBinding) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			writeError(w, http.StatusConflict, "该商品已绑定相同的供货商与上游 SKU")
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}

	if syncErr := s.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
		writeInternalError(w, r, "api", syncErr)
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "product_binding.create", fmt.Sprintf("商品 #%d 新增货源绑定 #%d (supplier=%d sku=%s)", productID, created.ID, created.SupplierID, created.UpstreamSKU))

	dto, err := s.buildBindingDTO(ctx, *created)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handlePatchProductBinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	productID, err := parsePathInt64(r, "id")
	if err != nil || productID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	bindingID, err := parsePathInt64(r, "binding_id")
	if err != nil || bindingID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的绑定 ID")
		return
	}

	existing, err := s.Store.GetProductSupplierBinding(ctx, bindingID)
	if err != nil || existing.ProductID != productID {
		if err != nil && !errors.Is(err, db.ErrBindingNotFound) {
			writeInternalError(w, r, "api", err)
			return
		}
		writeError(w, http.StatusNotFound, "货源绑定不存在")
		return
	}

	var raw map[string]any
	if err := decodeJSON(r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}

	var patch db.ProductSupplierBindingPatch
	if v, ok := raw["supplier_id"]; ok {
		if v == nil {
			writeError(w, http.StatusBadRequest, "supplier_id 不能为空")
			return
		}
		f, okF := suppliers.ToFloat(v)
		sid := int64(f)
		if !okF || sid <= 0 {
			writeError(w, http.StatusBadRequest, "supplier_id 必须为正整数")
			return
		}
		var supExists int
		if qErr := s.Store.Reader().QueryRowContext(ctx, `SELECT 1 FROM suppliers WHERE id = ?`, sid).Scan(&supExists); qErr != nil {
			if errors.Is(qErr, sql.ErrNoRows) {
				writeError(w, http.StatusBadRequest, "供货商不存在")
				return
			}
			writeInternalError(w, r, "api", qErr)
			return
		}
		patch.SupplierID = &sid
	}
	if v, ok := raw["upstream_sku"]; ok {
		if v == nil || strings.TrimSpace(fmt.Sprint(v)) == "" {
			writeError(w, http.StatusBadRequest, "upstream_sku 不能为空")
			return
		}
		sku := strings.TrimSpace(fmt.Sprint(v))
		patch.UpstreamSKU = &sku
	}
	if v, ok := raw["priority"]; ok && v != nil {
		f, okF := suppliers.ToFloat(v)
		p := int(f)
		if !okF || p <= 0 {
			writeError(w, http.StatusBadRequest, "priority 必须大于 0")
			return
		}
		patch.Priority = &p
	}
	if v, ok := raw["warranty_tier"]; ok {
		if v == nil {
			writeError(w, http.StatusBadRequest, "warranty_tier 不能为空")
			return
		}
		wt, okWT := db.NormalizeWarrantyTier(fmt.Sprint(v))
		if !okWT {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("无效的 warranty_tier: %q", fmt.Sprint(v)))
			return
		}
		patch.WarrantyTier = &wt
	}
	if v, ok := raw["delivery_method"]; ok {
		if v == nil {
			writeError(w, http.StatusBadRequest, "delivery_method 不能为空")
			return
		}
		dm := db.NormalizeDeliveryMethod(fmt.Sprint(v))
		if dm == "" {
			writeError(w, http.StatusBadRequest, "delivery_method 不能为空")
			return
		}
		patch.DeliveryMethod = &dm
	}
	if v, ok := raw["enabled"]; ok && v != nil {
		b, okB := v.(bool)
		if !okB {
			writeError(w, http.StatusBadRequest, "enabled 必须为布尔值")
			return
		}
		patch.Enabled = &b
	}
	if v, ok := raw["verified"]; ok && v != nil {
		b, okB := v.(bool)
		if !okB {
			writeError(w, http.StatusBadRequest, "verified 必须为布尔值")
			return
		}
		patch.Verified = &b
	}
	if v, ok := raw["supplier_params"]; ok {
		if v == nil {
			empty := "{}"
			patch.SupplierParamsJSON = &empty
		} else {
			b, mErr := json.Marshal(v)
			if mErr != nil {
				writeError(w, http.StatusBadRequest, "supplier_params 格式无效")
				return
			}
			s := string(b)
			patch.SupplierParamsJSON = &s
		}
	}

	updated, err := s.Store.UpdateProductSupplierBinding(ctx, bindingID, patch)
	if err != nil {
		if errors.Is(err, db.ErrInvalidWarrantyTier) || errors.Is(err, db.ErrInvalidBinding) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			writeError(w, http.StatusConflict, "该商品已存在相同的供货商与上游 SKU 绑定")
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}

	if syncErr := s.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
		writeInternalError(w, r, "api", syncErr)
		return
	}

	dto, err := s.buildBindingDTO(ctx, *updated)
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleDeleteProductBinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	productID, err := parsePathInt64(r, "id")
	if err != nil || productID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	bindingID, err := parsePathInt64(r, "binding_id")
	if err != nil || bindingID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的绑定 ID")
		return
	}

	existing, err := s.Store.GetProductSupplierBinding(ctx, bindingID)
	if err != nil || existing.ProductID != productID {
		if err != nil && !errors.Is(err, db.ErrBindingNotFound) {
			writeInternalError(w, r, "api", err)
			return
		}
		writeError(w, http.StatusNotFound, "货源绑定不存在")
		return
	}

	if err := s.Store.DeleteProductSupplierBinding(ctx, bindingID); err != nil {
		if errors.Is(err, db.ErrBindingNotFound) {
			writeError(w, http.StatusNotFound, "货源绑定不存在")
			return
		}
		writeInternalError(w, r, "api", err)
		return
	}
	if syncErr := s.Store.SyncPrimaryBindingToProduct(ctx, productID); syncErr != nil {
		writeInternalError(w, r, "api", syncErr)
		return
	}
	_ = s.Store.LogAudit(ctx, actorFromRequest(r), "product_binding.delete", fmt.Sprintf("商品 #%d 删除货源绑定 #%d", productID, bindingID))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": bindingID})
}

func VerifyProductSupplierBindingLive(
	ctx context.Context,
	store *db.Store,
	binding *db.ProductSupplierBinding,
	opts ...suppliers.BuildOption,
) (ok bool, updated *db.ProductSupplierBinding, upstream *types.UpstreamProduct, warnings []string, errMsg string, err error) {
	warnings = []string{}
	if store == nil || binding == nil {
		return false, nil, nil, warnings, "参数无效", fmt.Errorf("store or binding is nil")
	}

	sup, supErr := suppliers.LoadDecryptedSupplier(ctx, store, binding.SupplierID)
	if supErr != nil {
		falseVal := false
		msg := fmt.Sprintf("加载供货商失败: %v", supErr)
		_ = store.UpdateProductSupplierBindingProbe(ctx, binding.ID, nil, nil, db.NowUTC(), msg, &falseVal)
		reloaded, _ := store.GetProductSupplierBinding(ctx, binding.ID)
		return false, reloaded, nil, warnings, msg, nil
	}

	adp, adpErr := suppliers.BuildAdapter(sup, opts...)
	if adpErr != nil {
		falseVal := false
		msg := adpErr.Error()
		_ = store.UpdateProductSupplierBindingProbe(ctx, binding.ID, nil, nil, db.NowUTC(), msg, &falseVal)
		reloaded, _ := store.GetProductSupplierBinding(ctx, binding.ID)
		return false, reloaded, nil, warnings, msg, nil
	}

	up, getErr := adp.GetProduct(ctx, binding.UpstreamSKU)
	nowUTC := db.NowUTC()
	if getErr != nil {
		falseVal := false
		msg := getErr.Error()
		_ = store.UpdateProductSupplierBindingProbe(ctx, binding.ID, nil, nil, nowUTC, msg, &falseVal)
		_ = store.SyncPrimaryBindingToProduct(ctx, binding.ProductID)
		reloaded, _ := store.GetProductSupplierBinding(ctx, binding.ID)
		return false, reloaded, nil, warnings, msg, nil
	}

	var unitCostPtr *float64
	if up != nil && up.PriceCNY != nil {
		uc := suppliers.Round2(*up.PriceCNY)
		unitCostPtr = &uc
	}
	var stockPtr *int
	if up != nil {
		if up.Stock != nil {
			sv := *up.Stock
			stockPtr = &sv
		} else if up.InStock != nil && !*up.InStock {
			zero := 0
			stockPtr = &zero
		}
	}

	if up == nil {
		falseVal := false
		msg := "上游商品不存在或已下架"
		_ = store.UpdateProductSupplierBindingProbe(ctx, binding.ID, unitCostPtr, stockPtr, nowUTC, msg, &falseVal)
		_ = store.SyncPrimaryBindingToProduct(ctx, binding.ProductID)
		reloaded, _ := store.GetProductSupplierBinding(ctx, binding.ID)
		return false, reloaded, nil, warnings, msg, nil
	}

	params := suppliers.ParseJSONMap(binding.SupplierParamsJSON)
	hasEmail := strings.TrimSpace(suppliers.ContentToText(params["email"])) != ""
	if !hasEmail {
		if emails, okEmails := params["emails"].([]any); okEmails && len(emails) > 0 {
			hasEmail = true
		}
	}
	dm := db.NormalizeDeliveryMethod(binding.DeliveryMethod)
	isEmailMethod := dm == "email" || dm == "email_activation"

	if up != nil && up.RequiresEmail && !isEmailMethod && !hasEmail {
		falseVal := false
		msg := fmt.Sprintf("上游商品需要买家邮箱开通，与绑定发货方式(%s)冲突且未配置默认邮箱参数", binding.DeliveryMethod)
		warnings = append(warnings, msg)
		if uErr := store.UpdateProductSupplierBindingProbe(ctx, binding.ID, unitCostPtr, stockPtr, nowUTC, msg, &falseVal); uErr != nil {
			return false, nil, up, warnings, msg, uErr
		}
		_ = store.SyncPrimaryBindingToProduct(ctx, binding.ProductID)
		reloaded, rErr := store.GetProductSupplierBinding(ctx, binding.ID)
		return false, reloaded, up, warnings, msg, rErr
	}

	if up != nil && up.InStock != nil && !*up.InStock {
		warnings = append(warnings, "上游当前缺货（仍允许作为备选绑定）")
	}

	trueVal := true
	if uErr := store.UpdateProductSupplierBindingProbe(ctx, binding.ID, unitCostPtr, stockPtr, nowUTC, "", &trueVal); uErr != nil {
		return false, nil, up, warnings, uErr.Error(), uErr
	}
	if syncErr := store.SyncPrimaryBindingToProduct(ctx, binding.ProductID); syncErr != nil {
		return false, nil, up, warnings, syncErr.Error(), syncErr
	}
	reloaded, rErr := store.GetProductSupplierBinding(ctx, binding.ID)
	return true, reloaded, up, warnings, "", rErr
}

func (s *Server) handleVerifyProductBinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	productID, err := parsePathInt64(r, "id")
	if err != nil || productID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的商品 ID")
		return
	}
	bindingID, err := parsePathInt64(r, "binding_id")
	if err != nil || bindingID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的绑定 ID")
		return
	}

	existing, err := s.Store.GetProductSupplierBinding(ctx, bindingID)
	if err != nil || existing.ProductID != productID {
		if err != nil && !errors.Is(err, db.ErrBindingNotFound) {
			writeInternalError(w, r, "api", err)
			return
		}
		writeError(w, http.StatusNotFound, "货源绑定不存在")
		return
	}

	ok, updated, upstream, warnings, errMsg, vErr := VerifyProductSupplierBindingLive(ctx, s.Store, existing, s.SupplierOpts...)
	if vErr != nil {
		writeInternalError(w, r, "api", vErr)
		return
	}

	var dto *productBindingDTO
	if updated != nil {
		d, dErr := s.buildBindingDTO(ctx, *updated)
		if dErr != nil {
			writeInternalError(w, r, "api", dErr)
			return
		}
		dto = &d
	}

	resp := map[string]any{
		"ok":                     ok,
		"binding":                dto,
		"upstream":               upstream,
		"compatibility_warnings": warnings,
	}
	if errMsg != "" {
		resp["error"] = errMsg
	}
	writeJSON(w, http.StatusOK, resp)
}
