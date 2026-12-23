package suppliers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/types"
)

var defaultGenericFields = map[string]string{
	"sku":      "id",
	"name":     "name",
	"price":    "price",
	"stock":    "stock",
	"in_stock": "inStock",
}

// GenericHTTPAdapter is a config-driven HTTP supplier adapter supporting
// configurable auth (header/bearer/query/none), JSON templates, and dot-path extraction.
type GenericHTTPAdapter struct {
	ctx  types.SupplierContext
	http *supplierHTTP
}

func (a *GenericHTTPAdapter) Key() string   { return "generic_http" }
func (a *GenericHTTPAdapter) Label() string { return "通用 HTTP 货源 (generic_http)" }

func (a *GenericHTTPAdapter) section(name string) map[string]any {
	if sec, ok := a.ctx.Config[name].(map[string]any); ok {
		return sec
	}
	return map[string]any{}
}

// DeliveryProfile returns a non-secret summary of how this supplier executes orders & extracts deliverables.
func (a *GenericHTTPAdapter) DeliveryProfile() map[string]any {
	orderSec := a.section("order")
	orderPath := strings.TrimSpace(ContentToText(orderSec["path"]))
	orderMethod := strings.ToUpper(strings.TrimSpace(ContentToText(orderSec["method"])))
	if orderMethod == "" && orderPath != "" {
		orderMethod = "POST"
	}
	authType := strings.ToLower(strings.TrimSpace(ContentToText(a.section("auth")["type"])))
	if authType == "" {
		authType = "header"
	}
	idemHeader := "Idempotency-Key"
	if v, exists := orderSec["idempotency_header"]; exists {
		idemHeader = strings.TrimSpace(ContentToText(v))
	}
	caps := a.Capabilities()
	return map[string]any{
		"has_order_api":         orderPath != "",
		"order_method":          orderMethod,
		"order_path":            orderPath,
		"content_path":          strings.TrimSpace(ContentToText(orderSec["content_path"])),
		"content_multi_path":    strings.TrimSpace(ContentToText(orderSec["content_multi_path"])),
		"order_id_path":         strings.TrimSpace(ContentToText(orderSec["order_id_path"])),
		"idempotency_header":    idemHeader,
		"supports_price_lookup": caps.PriceLookup,
		"supports_order_lookup": caps.OrderLookup,
		"supports_balance":      caps.Balance,
		"currency":              a.currency(),
		"fx":                    a.fx(),
		"auth_type":             authType,
	}
}

func (a *GenericHTTPAdapter) Capabilities() types.SupplierCapabilities {
	hasCatalog := strings.TrimSpace(ContentToText(a.section("catalog")["path"])) != ""
	hasProductPath := strings.TrimSpace(ContentToText(a.section("product")["path"])) != ""
	return types.SupplierCapabilities{
		Balance:     strings.TrimSpace(ContentToText(a.section("balance")["path"])) != "",
		Catalog:     hasCatalog,
		PriceLookup: hasProductPath || (hasCatalog && boolFromAny(a.section("product")["from_catalog"])),
		OrderLookup: strings.TrimSpace(ContentToText(a.section("order_status")["path"])) != "",
	}
}

func (a *GenericHTTPAdapter) currency() string {
	if c, ok := a.ctx.Config["currency"].(string); ok && strings.TrimSpace(c) != "" {
		return strings.ToUpper(strings.TrimSpace(c))
	}
	return "CNY"
}

// Currency returns the configured uppercase currency code (default "CNY").
func (a *GenericHTTPAdapter) Currency() string {
	return a.currency()
}

func (a *GenericHTTPAdapter) fx() float64 {
	if f, ok := ToFloat(a.ctx.Config["fx"]); ok && f > 0 {
		return f
	}
	return 1.0
}

// FXRate returns the configured FX rate to CNY (default 1.0).
func (a *GenericHTTPAdapter) FXRate() float64 {
	return a.fx()
}

// ConvertToCNY converts an amount in currency to CNY using fxRate (for non-CNY currencies).
func ConvertToCNY(amount float64, currency string, fxRate float64) float64 {
	if strings.EqualFold(strings.TrimSpace(currency), "CNY") {
		return Round2(amount)
	}
	if fxRate <= 0 {
		fxRate = 7.1
	}
	return Round2(amount * fxRate)
}

func (a *GenericHTTPAdapter) toCNY(amount *float64) *float64 {
	if amount == nil {
		return nil
	}
	return floatPtr(ConvertToCNY(*amount, a.currency(), a.fx()))
}

func (a *GenericHTTPAdapter) buildURL(path string) (string, error) {
	p := strings.TrimSpace(path)
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return "", &types.SupplierError{Code: "config_error", Message: "path 必须是相对路径，请把域名写在 Base URL 里"}
	}
	base := strings.TrimRight(strings.TrimSpace(a.ctx.BaseURL), "/")
	if base == "" {
		return "", &types.SupplierError{Code: "config_error", Message: "未配置 Base URL"}
	}
	if p == "" {
		return base, nil
	}
	return base + "/" + strings.TrimLeft(p, "/"), nil
}

func (a *GenericHTTPAdapter) authHeadersParams() (map[string]string, map[string]any, error) {
	auth := a.section("auth")
	kind := strings.ToLower(strings.TrimSpace(ContentToText(auth["type"])))
	if kind == "" {
		kind = "header"
	}
	headers := map[string]string{}
	params := map[string]any{}
	key := a.ctx.APIKey
	if kind != "none" && key == "" {
		return nil, nil, &types.SupplierError{Code: "auth_failed", Message: "未配置供货商 API Key"}
	}
	switch kind {
	case "bearer":
		headers["Authorization"] = "Bearer " + key
	case "query":
		name := strings.TrimSpace(ContentToText(auth["name"]))
		if name == "" {
			name = "api_key"
		}
		params[name] = key
	case "header":
		name := strings.TrimSpace(ContentToText(auth["name"]))
		if name == "" {
			name = "X-API-Key"
		}
		headers[name] = key
	case "none":
	default:
		return nil, nil, &types.SupplierError{Code: "config_error", Message: fmt.Sprintf("不支持的鉴权类型: %s", kind)}
	}
	if staticHeaders, ok := a.ctx.Config["headers"].(map[string]any); ok {
		baseVars := map[string]any{"api_key": key}
		for hk, hv := range staticHeaders {
			headers[hk] = RenderStr(fmt.Sprint(hv), baseVars)
		}
	}
	return headers, params, nil
}

func (a *GenericHTTPAdapter) call(
	ctx context.Context,
	sec map[string]any,
	vars map[string]any,
	defaultMethod string,
	extraHeaders map[string]string,
	ambiguous bool,
) (*httpResult, error) {
	method := strings.ToUpper(strings.TrimSpace(ContentToText(sec["method"])))
	if method == "" {
		method = defaultMethod
	}
	if method != "GET" && method != "POST" {
		return nil, &types.SupplierError{Code: "config_error", Message: fmt.Sprintf("不支持的 HTTP 方法: %s", method)}
	}

	pathVars := make(map[string]any, len(vars))
	queryVars := make(map[string]any, len(vars))
	for k, v := range vars {
		pathVars[k] = v
		queryVars[k] = v
	}
	for _, k := range []string{"upstream_sku", "upstream_order_id"} {
		if v, exists := vars[k]; exists {
			s := fmt.Sprint(v)
			pathVars[k] = url.PathEscape(s)
			queryVars[k] = url.QueryEscape(s)
		}
	}

	rawPath := ContentToText(sec["path"])
	var renderedPath string
	if idx := strings.IndexByte(rawPath, '?'); idx >= 0 {
		renderedPath = RenderStr(rawPath[:idx], pathVars) + "?" + RenderStr(rawPath[idx+1:], queryVars)
	} else {
		renderedPath = RenderStr(rawPath, pathVars)
	}
	targetURL, err := a.buildURL(renderedPath)
	if err != nil {
		return nil, err
	}

	headers, authParams, err := a.authHeadersParams()
	if err != nil {
		return nil, err
	}
	for k, v := range extraHeaders {
		headers[k] = v
	}

	query := map[string]any{}
	for k, v := range authParams {
		query[k] = v
	}
	if qMap, ok := sec["query"].(map[string]any); ok {
		if rendered, ok := RenderJSON(qMap, vars).(map[string]any); ok {
			for k, v := range rendered {
				query[k] = v
			}
		}
	}

	var body any
	if method == "POST" && sec["body"] != nil {
		body = RenderJSON(sec["body"], vars)
		if boolFromAny(sec["omit_empty_body"]) {
			if bMap, ok := body.(map[string]any); ok {
				for k, v := range bMap {
					if v == nil {
						delete(bMap, k)
						continue
					}
					if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
						delete(bMap, k)
					}
				}
			}
		}
	} else if method == "GET" {
		if bMap, ok := sec["body"].(map[string]any); ok {
			if rendered, ok := RenderJSON(bMap, vars).(map[string]any); ok {
				for k, v := range rendered {
					switch v.(type) {
					case map[string]any, []any:
					default:
						query[k] = v
					}
				}
			}
		}
	}

	canRetry429 := method == "GET"
	if !canRetry429 && method == "POST" {
		idemHeader := "Idempotency-Key"
		if v, exists := sec["idempotency_header"]; exists {
			idemHeader = strings.TrimSpace(ContentToText(v))
		}
		if idemHeader != "" && strings.TrimSpace(extraHeaders[idemHeader]) != "" {
			canRetry429 = true
		}
	}
	maxRetries := 2
	if rawRetries, exists := a.ctx.Config["rate_limit_retries"]; exists {
		if f, ok := ToFloat(rawRetries); ok {
			maxRetries = int(f)
			if maxRetries < 0 {
				maxRetries = 0
			}
			if maxRetries > 3 {
				maxRetries = 3
			}
		}
	}
	if !canRetry429 {
		maxRetries = 0
	}
	baseBackoff := 1100 * time.Millisecond
	if rawBO, exists := a.ctx.Config["rate_limit_backoff_ms"]; exists {
		if f, ok := ToFloat(rawBO); ok && f > 0 {
			ms := int64(f)
			if ms < 10 {
				ms = 10
			}
			if ms > 10000 {
				ms = 10000
			}
			baseBackoff = time.Duration(ms) * time.Millisecond
		}
	}

	var res *httpResult
	for attempt := 0; attempt <= maxRetries; attempt++ {
		res, err = a.http.request(ctx, method, targetURL, headers, query, body, ambiguous)
		if err != nil || res == nil || res.Status != 429 || attempt >= maxRetries {
			return res, err
		}
		wait := baseBackoff * time.Duration(attempt+1)
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
	return res, err
}

func (a *GenericHTTPAdapter) Balance(ctx context.Context) (*types.BalanceResult, error) {
	sec := a.section("balance")
	if strings.TrimSpace(ContentToText(sec["path"])) == "" {
		return &types.BalanceResult{OK: true, Message: "未配置余额接口，仅验证配置有效"}, nil
	}
	res, err := a.call(ctx, sec, map[string]any{"api_key": a.ctx.APIKey}, "GET", nil, false)
	if err != nil {
		return nil, err
	}
	if res.Status == 401 || res.Status == 403 {
		return &types.BalanceResult{OK: false, StatusCode: res.Status, Error: fmt.Sprintf("鉴权失败（HTTP %d）", res.Status), LatencyMS: res.ElapsedMS}, nil
	}
	if res.Status >= 400 {
		return &types.BalanceResult{
			OK:         false,
			StatusCode: res.Status,
			Error:      strings.TrimSpace(fmt.Sprintf("HTTP %d %s", res.Status, errorDetail(res, a.ctx.Secrets()))),
			LatencyMS:  res.ElapsedMS,
		}, nil
	}
	balPath := strings.TrimSpace(ContentToText(sec["balance_path"]))
	var amountPtr *float64
	if balPath != "" {
		val, ok := ToFloat(DotGet(res.Data, balPath))
		if !ok {
			return &types.BalanceResult{
				OK:         false,
				StatusCode: res.Status,
				Error:      fmt.Sprintf("响应中未找到余额字段 '%s'", balPath),
				LatencyMS:  res.ElapsedMS,
			}, nil
		}
		amountPtr = floatPtr(val)
	}
	return &types.BalanceResult{
		OK:         true,
		Amount:     amountPtr,
		Currency:   a.currency(),
		StatusCode: res.Status,
		Message:    "连接正常",
		LatencyMS:  res.ElapsedMS,
	}, nil
}

func (a *GenericHTTPAdapter) Test(ctx context.Context) (*types.BalanceResult, error) {
	if strings.TrimSpace(ContentToText(a.section("balance")["path"])) != "" {
		return a.Balance(ctx)
	}
	targetURL, err := a.buildURL("")
	if err != nil {
		return nil, err
	}
	headers, params, err := a.authHeadersParams()
	if err != nil {
		return nil, err
	}
	res, err := a.http.request(ctx, "GET", targetURL, headers, params, nil, false)
	if err != nil {
		return nil, err
	}
	if res.Status >= 500 {
		return &types.BalanceResult{OK: false, StatusCode: res.Status, Error: fmt.Sprintf("服务端错误 HTTP %d", res.Status), LatencyMS: res.ElapsedMS}, nil
	}
	return &types.BalanceResult{
		OK:         true,
		StatusCode: res.Status,
		Message:    fmt.Sprintf("已连通（HTTP %d；未配置余额接口）", res.Status),
		LatencyMS:  res.ElapsedMS,
	}, nil
}

func (a *GenericHTTPAdapter) mapProduct(item any, fieldsCfg map[string]any, skuHint string) types.UpstreamProduct {
	f := make(map[string]string, len(defaultGenericFields))
	for k, v := range defaultGenericFields {
		f[k] = v
	}
	for k, v := range fieldsCfg {
		if s := strings.TrimSpace(ContentToText(v)); s != "" {
			f[k] = s
		}
	}
	var pricePtr *float64
	if p, ok := ToFloat(DotGet(item, f["price"])); ok {
		pricePtr = floatPtr(p)
	}
	stock := toIntPtr(DotGet(item, f["stock"]))
	inRaw := DotGet(item, f["in_stock"])
	var inStock *bool
	if b, ok := inRaw.(bool); ok {
		inStock = boolPtr(b)
	} else if inRaw != nil {
		s := strings.ToLower(strings.TrimSpace(fmt.Sprint(inRaw)))
		switch s {
		case "1", "true", "yes", "y", "ok", "in_stock":
			inStock = boolPtr(true)
		default:
			inStock = boolPtr(false)
		}
	} else if stock != nil {
		inStock = boolPtr(*stock > 0)
	}
	if inStock != nil && *inStock && stock != nil && *stock <= 0 {
		inStock = boolPtr(false)
	}
	sku := ContentToText(DotGet(item, f["sku"]))
	if sku == "" {
		sku = skuHint
	}
	var reqEmail bool
	if reqEmailField := f["requires_email"]; reqEmailField != "" {
		reqEmail = boolFromAny(DotGet(item, reqEmailField))
	} else {
		for _, cand := range []string{"requires_email", "requiresEmail", "requiresEmailActivation", "requires_activation_email", "requiresActivationEmail"} {
			if v := DotGet(item, cand); v != nil {
				reqEmail = boolFromAny(v)
				break
			}
		}
	}
	delType := ""
	if delTypeField := f["delivery_type"]; delTypeField != "" {
		delType = ContentToText(DotGet(item, delTypeField))
	} else {
		for _, cand := range []string{
			"delivery_type", "deliveryType", "delivery.type", "fulfillment_type", "fulfillmentType",
			"delivery_method", "deliveryMethod", "delivery_mode", "deliveryMode",
			"product_type", "productType", "type",
		} {
			if v := ContentToText(DotGet(item, cand)); v != "" {
				delType = v
				break
			}
		}
	}

	firstText := func(fieldKey string, cands ...string) string {
		if fp := f[fieldKey]; fp != "" {
			if v := ContentToText(DotGet(item, fp)); v != "" {
				return v
			}
		}
		for _, cand := range cands {
			if v := ContentToText(DotGet(item, cand)); v != "" {
				return v
			}
		}
		return ""
	}

	description := firstText("description",
		"description", "shortDescription", "short_description", "desc", "summary", "details", "productDescription", "info",
	)
	deliveryInstructions := firstText("delivery_instructions",
		"delivery_instructions", "deliveryInstructions", "instructions", "activation_guide", "activationGuide",
		"activationPrompt", "activation_prompt",
		"redeem_instructions", "redeemInstructions", "guide", "usage", "howToUse", "how_to_use",
		"delivery_note", "deliveryNote", "notes", "note",
	)
	category := firstText("category", "category", "categoryName", "category_name", "group", "brand")
	duration := firstText("duration", "duration", "validity", "period", "planDuration", "plan_duration")
	region := firstText("region", "region", "country", "area", "zone")
	warranty := firstText("warranty", "warranty", "guarantee", "afterSale", "after_sale", "warranty_info", "warrantyInfo")

	var autoDelivery *bool
	if adField := f["auto_delivery"]; adField != "" {
		if v := DotGet(item, adField); v != nil {
			autoDelivery = boolPtr(boolFromAny(v))
		}
	} else {
		for _, cand := range []string{"auto_delivery", "autoDelivery", "instant_delivery", "instantDelivery", "isAutoDelivery", "instant"} {
			if v := DotGet(item, cand); v != nil {
				autoDelivery = boolPtr(boolFromAny(v))
				break
			}
		}
		if autoDelivery == nil {
			reqSupAct := boolFromAny(DotGet(item, "requiresSupplierActivation")) || boolFromAny(DotGet(item, "requires_supplier_activation"))
			isManualAct := boolFromAny(DotGet(item, "manual_activation")) || boolFromAny(DotGet(item, "manualActivation"))
			delLower := strings.ToLower(strings.TrimSpace(delType))
			if isManualAct || delLower == "manual_activation" || delLower == "manual" {
				autoDelivery = boolPtr(false)
			} else if reqSupAct || reqEmail {
				autoDelivery = boolPtr(false)
			} else if delLower == "instant" || delLower == "auto" || delLower == "account" || delLower == "key" || delLower == "code" {
				autoDelivery = boolPtr(true)
			}
		}
	}

	var requiredParams []string
	var reqParamRaw any
	if rpField := f["required_params"]; rpField != "" {
		reqParamRaw = DotGet(item, rpField)
	} else {
		for _, cand := range []string{"required_params", "requiredParams", "required_fields", "requiredFields", "customFields", "custom_fields", "inputs", "params"} {
			if v := DotGet(item, cand); v != nil {
				reqParamRaw = v
				break
			}
		}
	}
	if arr, ok := reqParamRaw.([]any); ok {
		for _, el := range arr {
			switch x := el.(type) {
			case string:
				if s := strings.TrimSpace(x); s != "" {
					requiredParams = append(requiredParams, s)
				}
			case map[string]any:
				label := ContentToText(firstDotVal(x, "label", "name", "key", "field", "title"))
				if label != "" {
					requiredParams = append(requiredParams, label)
				}
			}
		}
	}

	renderURLField := func(fieldSpec string, fallbacks ...string) string {
		spec := strings.TrimSpace(fieldSpec)
		if spec != "" {
			if strings.Contains(spec, "{sku}") || strings.Contains(spec, "{upstream_sku}") ||
				strings.HasPrefix(spec, "http://") || strings.HasPrefix(spec, "https://") {
				if strings.TrimSpace(sku) != "" {
					vars := map[string]any{
						"sku":          url.PathEscape(sku),
						"upstream_sku": url.PathEscape(sku),
					}
					return strings.TrimSpace(RenderStr(spec, vars))
				}
				return ""
			}
			return ContentToText(DotGet(item, spec))
		}
		for _, cand := range fallbacks {
			if v := ContentToText(DotGet(item, cand)); v != "" {
				return v
			}
		}
		return ""
	}

	imgURL := renderURLField(f["image_url"], "image_url", "imageUrl", "image", "thumbnail", "icon")
	productURL := renderURLField(f["product_url"], "product_url", "productUrl", "link", "url")

	if (warranty == "" || deliveryInstructions == "") && description != "" {
		w, inst := extractDescriptionSections(description)
		if warranty == "" && w != "" {
			warranty = w
		}
		if deliveryInstructions == "" && inst != "" {
			deliveryInstructions = inst
		}
	}

	rawMap := sanitizeRawProductMap(item, a.ctx.Secrets())

	return types.UpstreamProduct{
		SKU:                  sku,
		Name:                 ContentToText(DotGet(item, f["name"])),
		Price:                pricePtr,
		Currency:             a.currency(),
		PriceCNY:             a.toCNY(pricePtr),
		Stock:                stock,
		InStock:              inStock,
		RequiresEmail:        reqEmail,
		DeliveryType:         delType,
		ImageURL:             imgURL,
		ProductURL:           productURL,
		Description:          description,
		DeliveryInstructions: deliveryInstructions,
		Category:             category,
		Duration:             duration,
		Region:               region,
		Warranty:             warranty,
		RequiredParams:       requiredParams,
		AutoDelivery:         autoDelivery,
		Raw:                  rawMap,
	}
}

func isSecretLikeKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	return strings.Contains(lk, "secret") ||
		strings.Contains(lk, "password") ||
		strings.Contains(lk, "passwd") ||
		strings.Contains(lk, "token") ||
		strings.Contains(lk, "api_key") ||
		strings.Contains(lk, "apikey") ||
		strings.Contains(lk, "authorization") ||
		strings.Contains(lk, "cookie")
}

func sanitizeRawValue(v any, secrets []string, depth int) (any, bool) {
	if v == nil || depth > 6 {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		redacted := security.Redact(strings.TrimSpace(x), secrets...)
		runes := []rune(redacted)
		if len(runes) > 1500 {
			redacted = string(runes[:1500]) + "…"
		}
		return redacted, true
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSecretLikeKey(k) {
				continue
			}
			if sv, ok := sanitizeRawValue(val, secrets, depth+1); ok {
				out[k] = sv
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		if len(ContentToText(out)) > 4096 {
			return nil, false
		}
		return out, true
	case []any:
		out := make([]any, 0, len(x))
		for i, el := range x {
			if i >= 50 {
				break
			}
			if sv, ok := sanitizeRawValue(el, secrets, depth+1); ok {
				out = append(out, sv)
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		if len(ContentToText(out)) > 4096 {
			return nil, false
		}
		return out, true
	default:
		return x, true
	}
}

func sanitizeRawProductMap(item any, secrets []string) map[string]any {
	src, ok := item.(map[string]any)
	if !ok || len(src) == 0 {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		if isSecretLikeKey(k) {
			continue
		}
		if sv, ok := sanitizeRawValue(v, secrets, 1); ok {
			out[k] = sv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *GenericHTTPAdapter) GetProduct(ctx context.Context, sku string) (*types.UpstreamProduct, error) {
	sec := a.section("product")
	sku = strings.TrimSpace(sku)
	if sku == "" {
		return nil, &types.SupplierError{Code: "config_error", Message: "未配置上游商品 ID"}
	}
	if strings.TrimSpace(ContentToText(sec["path"])) == "" {
		if boolFromAny(sec["from_catalog"]) && strings.TrimSpace(ContentToText(a.section("catalog")["path"])) != "" {
			products, err := a.listProductsCached(ctx)
			if err != nil {
				return nil, err
			}
			for _, p := range products {
				if strings.EqualFold(strings.TrimSpace(p.SKU), sku) {
					if p.Price == nil || *p.Price < 0 {
						return nil, &types.SupplierError{Code: "price_invalid", Message: "上游返回价格缺失或异常"}
					}
					matched := cloneUpstreamProduct(p)
					return &matched, nil
				}
			}
			return nil, &types.SupplierError{Code: "not_found", StatusCode: 404, Message: "上游商品不存在或已下架（目录未命中）"}
		}
		return nil, &types.SupplierError{Code: "unsupported", Message: "该供货商未配置实时查价接口 (product.path)"}
	}
	res, err := a.call(ctx, sec, map[string]any{"api_key": a.ctx.APIKey, "upstream_sku": sku}, "GET", nil, false)
	if err != nil {
		return nil, err
	}
	if res.Status == 401 || res.Status == 403 {
		return nil, &types.SupplierError{Code: "auth_failed", StatusCode: res.Status, Message: fmt.Sprintf("鉴权失败（HTTP %d）", res.Status)}
	}
	if res.Status == 404 {
		return nil, &types.SupplierError{Code: "not_found", StatusCode: 404, Message: "上游商品不存在或已下架（HTTP 404）"}
	}
	if res.Status >= 400 || res.Data == nil {
		return nil, &types.SupplierError{
			Code:       "lookup_failed",
			StatusCode: res.Status,
			Message:    strings.TrimSpace(fmt.Sprintf("上游商品查询失败: HTTP %d %s", res.Status, errorDetail(res, a.ctx.Secrets()))),
		}
	}
	fields, _ := sec["fields"].(map[string]any)
	if itemsPath := strings.TrimSpace(ContentToText(sec["items_path"])); itemsPath != "" {
		if arr, ok := DotGet(res.Data, itemsPath).([]any); ok {
			for _, item := range arr {
				if _, isMap := item.(map[string]any); !isMap {
					continue
				}
				cand := a.mapProduct(item, fields, "")
				if strings.EqualFold(strings.TrimSpace(cand.SKU), sku) {
					if cand.Price == nil || *cand.Price < 0 {
						return nil, &types.SupplierError{Code: "price_invalid", Message: "上游返回价格缺失或异常"}
					}
					return &cand, nil
				}
			}
			return nil, &types.SupplierError{Code: "not_found", StatusCode: 404, Message: "上游商品不存在或已下架（列表未命中）"}
		}
	}
	payload := res.Data
	if itemPath := strings.TrimSpace(ContentToText(sec["item_path"])); itemPath != "" {
		if sub := DotGet(res.Data, itemPath); sub != nil {
			payload = sub
		}
	}
	prod := a.mapProduct(payload, fields, sku)
	if (prod.Price == nil || *prod.Price < 0) && len(fields) == 0 {
		if top, ok := res.Data.(map[string]any); ok {
			for _, wrapKey := range []string{"product", "data", "item"} {
				if sub, ok := top[wrapKey].(map[string]any); ok {
					cand := a.mapProduct(sub, fields, sku)
					if cand.Price != nil && *cand.Price >= 0 {
						prod = cand
						break
					}
				}
			}
		}
	}
	if prod.Price == nil || *prod.Price < 0 {
		return nil, &types.SupplierError{Code: "price_invalid", Message: "上游返回价格缺失或异常"}
	}
	return &prod, nil
}

func (a *GenericHTTPAdapter) ListProducts(ctx context.Context) ([]types.UpstreamProduct, error) {
	sec := a.section("catalog")
	if strings.TrimSpace(ContentToText(sec["path"])) == "" {
		return nil, &types.SupplierError{Code: "unsupported", Message: "该供货商未配置商品目录接口 (catalog.path)"}
	}
	res, err := a.call(ctx, sec, map[string]any{"api_key": a.ctx.APIKey}, "GET", nil, false)
	if err != nil {
		return nil, err
	}
	if res.Status == 401 || res.Status == 403 {
		return nil, &types.SupplierError{Code: "auth_failed", StatusCode: res.Status, Message: fmt.Sprintf("鉴权失败（HTTP %d）", res.Status)}
	}
	if res.Status >= 400 {
		return nil, &types.SupplierError{
			Code:       "lookup_failed",
			StatusCode: res.Status,
			Message:    strings.TrimSpace(fmt.Sprintf("拉取目录失败: HTTP %d %s", res.Status, errorDetail(res, a.ctx.Secrets()))),
		}
	}
	itemsPath := strings.TrimSpace(ContentToText(sec["items_path"]))
	raw := res.Data
	if itemsPath != "" {
		raw = DotGet(res.Data, itemsPath)
		if raw == nil {
			if directArr, ok := res.Data.([]any); ok {
				raw = directArr
			}
		}
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, &types.SupplierError{Code: "lookup_failed", Message: "目录响应中未找到商品数组，请检查 catalog.items_path"}
	}
	fields, _ := sec["fields"].(map[string]any)
	out := make([]types.UpstreamProduct, 0, len(arr))
	for _, item := range arr {
		if _, isMap := item.(map[string]any); isMap {
			out = append(out, a.mapProduct(item, fields, ""))
		}
	}
	if feedURL := strings.TrimSpace(ContentToText(sec["feed_url"])); feedURL != "" {
		ttl := defaultFeedCacheTTL
		if rawTTL, exists := sec["feed_cache_ttl_sec"]; exists {
			if f, ok := ToFloat(rawTTL); ok && f > 0 {
				ttl = time.Duration(f * float64(time.Second))
			}
		}
		if feedMap := fetchMerchantFeedCached(ctx, a.http, feedURL, ttl); len(feedMap) > 0 {
			secrets := a.ctx.Secrets()
			for i := range out {
				if fm, ok := feedMap[strings.TrimSpace(out[i].SKU)]; ok {
					enrichProductFromFeed(&out[i], fm, secrets)
				}
			}
		}
	}
	a.setCatalogCache(out)
	return out, nil
}

func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (a *GenericHTTPAdapter) parseOrderResponse(res *httpResult, sec map[string]any, quantity int) (*types.PurchaseResult, error) {
	secrets := a.ctx.Secrets()
	data := res.Data
	oidPath := strings.TrimSpace(ContentToText(sec["order_id_path"]))
	oid := ""
	if oidPath != "" {
		oid = ContentToText(DotGet(data, oidPath))
	}
	if oid == "" {
		for _, alt := range toStringSlice(sec["order_id_alt_paths"]) {
			if v := ContentToText(DotGet(data, alt)); v != "" {
				oid = v
				break
			}
		}
	}

	statusVal := ""
	successPath := strings.TrimSpace(ContentToText(sec["success_path"]))
	errPath := strings.TrimSpace(ContentToText(sec["error_path"]))

	if successPath != "" {
		sv := DotGet(data, successPath)
		if sv != nil {
			statusVal = strings.ToLower(strings.TrimSpace(fmt.Sprint(sv)))
		}
		for _, pv := range toStringSlice(sec["pending_values"]) {
			if sv != nil && statusVal == strings.ToLower(pv) {
				return &types.PurchaseResult{
					UpstreamOrderID: oid,
					Status:          "pending",
					RawStatus:       statusVal,
				}, nil
			}
		}
		okVals := toStringSlice(sec["success_values"])
		if len(okVals) > 0 {
			matched := false
			for _, ov := range okVals {
				if statusVal == strings.ToLower(ov) {
					matched = true
					break
				}
			}
			if !matched {
				shown := ""
				if errPath != "" {
					shown = ContentToText(DotGet(data, errPath))
				}
				if shown == "" {
					svDisp := statusVal
					if svDisp == "" {
						svDisp = "空"
					}
					shown = fmt.Sprintf("%s=%s", successPath, svDisp)
				}
				return nil, &types.SupplierError{
					Code:            "purchase_failed",
					Message:         "上游下单失败: " + security.Redact(shown, secrets...),
					UpstreamOrderID: oid,
				}
			}
		}
	} else if errPath != "" {
		if ev := ContentToText(DotGet(data, errPath)); ev != "" {
			return nil, &types.SupplierError{
				Code:            "purchase_failed",
				Message:         "上游下单失败: " + security.Redact(ev, secrets...),
				UpstreamOrderID: oid,
			}
		}
	}

	// Optional secondary status_path (e.g. instant orders omit "status" while async/approval orders include it).
	if statusPath := strings.TrimSpace(ContentToText(sec["status_path"])); statusPath != "" {
		rawSt := DotGet(data, statusPath)
		if rawSt == nil || strings.TrimSpace(fmt.Sprint(rawSt)) == "" {
			for _, alt := range toStringSlice(sec["status_alt_paths"]) {
				if v := DotGet(data, alt); v != nil && strings.TrimSpace(fmt.Sprint(v)) != "" {
					rawSt = v
					statusPath = alt
					break
				}
			}
		}
		if rawSt != nil {
			stLower := strings.ToLower(strings.TrimSpace(fmt.Sprint(rawSt)))
			if stLower != "" {
				statusVal = stLower
				for _, pv := range toStringSlice(sec["pending_values"]) {
					if stLower == strings.ToLower(pv) {
						return &types.PurchaseResult{
							UpstreamOrderID: oid,
							Status:          "pending",
							RawStatus:       stLower,
						}, nil
					}
				}
				for _, fv := range toStringSlice(sec["failed_values"]) {
					if stLower == strings.ToLower(fv) {
						shown := ""
						if errPath != "" {
							shown = ContentToText(DotGet(data, errPath))
						}
						if shown == "" {
							shown = fmt.Sprintf("%s=%s", statusPath, stLower)
						}
						return nil, &types.SupplierError{
							Code:            "purchase_failed",
							Message:         "上游订单失败: " + security.Redact(shown, secrets...),
							UpstreamOrderID: oid,
						}
					}
				}
				if okStVals := toStringSlice(sec["status_success_values"]); len(okStVals) > 0 {
					matched := false
					for _, ov := range okStVals {
						if stLower == strings.ToLower(ov) {
							matched = true
							break
						}
					}
					if !matched {
						shown := ""
						if errPath != "" {
							shown = ContentToText(DotGet(data, errPath))
						}
						if shown == "" {
							shown = fmt.Sprintf("%s=%s", statusPath, stLower)
						}
						return nil, &types.SupplierError{
							Code:            "purchase_failed",
							Message:         "上游订单失败: " + security.Redact(shown, secrets...),
							UpstreamOrderID: oid,
						}
					}
				}
			}
		}
	}

	contentMultiPath := strings.TrimSpace(ContentToText(sec["content_multi_path"]))
	contentPath := strings.TrimSpace(ContentToText(sec["content_path"]))
	var paths []string
	if quantity > 1 && contentMultiPath != "" {
		paths = append(paths, contentMultiPath)
	}
	if contentPath != "" {
		paths = append(paths, contentPath)
	}
	paths = append(paths, toStringSlice(sec["content_alt_paths"])...)

	content := ""
	for _, p := range paths {
		if c := ContentToText(DotGet(data, p)); c != "" {
			content = c
			break
		}
	}
	if content == "" {
		actStatusPath := strings.TrimSpace(ContentToText(sec["activation_status_path"]))
		actEmailPath := strings.TrimSpace(ContentToText(sec["activation_success_email_path"]))
		if actStatusPath != "" && actEmailPath != "" {
			if strings.EqualFold(strings.TrimSpace(ContentToText(DotGet(data, actStatusPath))), "success") {
				if email := strings.TrimSpace(ContentToText(DotGet(data, actEmailPath))); email != "" {
					content = fmt.Sprintf("已向邮箱 %s 发送开通邀请，请查收邮件（含垃圾箱）确认激活", email)
				}
			}
		}
	}
	if content == "" && contentPath == "" && data == nil {
		content = strings.TrimSpace(res.Text)
	}
	if strings.TrimSpace(content) == "" {
		oidDisp := oid
		if oidDisp == "" {
			oidDisp = "?"
		}
		return nil, &types.SupplierError{
			Code:            "empty_delivery",
			Message:         fmt.Sprintf("上游订单(%s)返回空发货内容，请人工核查", oidDisp),
			UpstreamOrderID: oid,
		}
	}

	var costPtr *float64
	if costPath := strings.TrimSpace(ContentToText(sec["cost_path"])); costPath != "" {
		if c, ok := ToFloat(DotGet(data, costPath)); ok {
			costPtr = floatPtr(c)
		}
	}
	return &types.PurchaseResult{
		UpstreamOrderID: oid,
		Status:          "delivered",
		Content:         content,
		Cost:            costPtr,
		CostCNY:         a.toCNY(costPtr),
		RawStatus:       statusVal,
	}, nil
}

func (a *GenericHTTPAdapter) Purchase(ctx context.Context, req types.PurchaseRequest) (*types.PurchaseResult, error) {
	sec := a.section("order")
	if strings.TrimSpace(ContentToText(sec["path"])) == "" {
		return nil, &types.SupplierError{Code: "config_error", Message: "该供货商未配置下单接口 (order.path)"}
	}
	qty := req.Quantity
	if qty <= 0 {
		qty = 1
	}
	idemMaxLen := 100
	if rawMax, exists := sec["idempotency_max_len"]; exists {
		if f, ok := ToFloat(rawMax); ok && int(f) > 0 && int(f) <= 120 {
			idemMaxLen = int(f)
		}
	}
	idem := strings.TrimSpace(req.IdempotencyKey)
	if len(idem) > idemMaxLen {
		idem = idem[:idemMaxLen]
	}

	vars := map[string]any{
		"api_key":         a.ctx.APIKey,
		"upstream_sku":    strings.TrimSpace(req.SKU),
		"quantity":        qty,
		"idempotency_key": idem,
		"param":           req.Params,
	}
	for k, v := range req.OrderCtx {
		if k != "param" {
			vars[k] = v
		}
	}

	extraHeaders := map[string]string{}
	idemHeader := "Idempotency-Key"
	if v, exists := sec["idempotency_header"]; exists {
		idemHeader = strings.TrimSpace(ContentToText(v))
	}
	if idemHeader != "" && idem != "" {
		extraHeaders[idemHeader] = idem
	}

	res, err := a.call(ctx, sec, vars, "POST", extraHeaders, true)
	if err != nil {
		return nil, err
	}
	detail := errorDetail(res, a.ctx.Secrets())
	detailLower := strings.ToLower(detail)
	switch {
	case res.Status == 401 || res.Status == 403:
		return nil, &types.SupplierError{Code: "auth_failed", StatusCode: res.Status, Message: fmt.Sprintf("鉴权失败（HTTP %d）", res.Status)}
	case res.Status == 402 || (res.Status == 400 && (strings.Contains(detailLower, "insufficient balance") || strings.Contains(detail, "余额不足"))):
		return nil, &types.SupplierError{Code: "insufficient_balance", StatusCode: res.Status, Message: fmt.Sprintf("上游余额不足（HTTP %d）%s", res.Status, detail)}
	case res.Status == 404:
		return nil, &types.SupplierError{Code: "not_found", StatusCode: 404, Message: "上游商品不存在或已下架（HTTP 404）"}
	case res.Status == 409:
		return nil, &types.SupplierError{Code: "out_of_stock", StatusCode: 409, Message: fmt.Sprintf("上游库存不足/冲突（HTTP 409）%s", detail)}
	case res.Status == 429:
		return nil, &types.SupplierError{Code: "rate_limited", StatusCode: 429, Message: "触发上游限流（HTTP 429）"}
	case res.Status >= 400 && res.Status < 500:
		return nil, &types.SupplierError{Code: "purchase_failed", StatusCode: res.Status, Message: fmt.Sprintf("上游拒绝下单（HTTP %d）%s", res.Status, detail)}
	case res.Status >= 500:
		return nil, &types.SupplierError{
			Code:       "purchase_failed",
			StatusCode: res.Status,
			Ambiguous:  true,
			Message:    fmt.Sprintf("上游下单结果未知（HTTP %d）%s", res.Status, detail),
		}
	}
	return a.parseOrderResponse(res, sec, qty)
}

func (a *GenericHTTPAdapter) LookupOrder(ctx context.Context, upstreamOrderID string) (*types.PurchaseResult, error) {
	sec := a.section("order_status")
	if strings.TrimSpace(ContentToText(sec["path"])) == "" {
		return nil, &types.SupplierError{Code: "unsupported", Message: "未配置订单回查接口 (order_status.path)"}
	}
	cleanID := strings.TrimSpace(upstreamOrderID)
	reqSec := sec
	approvalPrefix := strings.TrimSpace(ContentToText(sec["approval_prefix"]))
	approvalPath := strings.TrimSpace(ContentToText(sec["approval_path"]))
	if approvalPrefix != "" && approvalPath != "" && strings.HasPrefix(cleanID, approvalPrefix) {
		cloned := make(map[string]any, len(sec))
		for k, v := range sec {
			cloned[k] = v
		}
		cloned["path"] = approvalPath
		reqSec = cloned
	}
	res, err := a.call(ctx, reqSec, map[string]any{
		"api_key":           a.ctx.APIKey,
		"upstream_order_id": cleanID,
	}, "GET", nil, false)
	if err != nil {
		return nil, err
	}
	if res.Status >= 400 {
		return nil, &types.SupplierError{Code: "lookup_failed", StatusCode: res.Status, Message: fmt.Sprintf("订单回查失败: HTTP %d", res.Status)}
	}
	qty := 1
	if q, ok := ToFloat(firstDotVal(res.Data, "quantity", "order.quantity")); ok && int(q) > 1 {
		qty = int(q)
	}
	result, err := a.parseOrderResponse(res, reqSec, qty)
	if err != nil {
		return nil, err
	}
	if result.UpstreamOrderID == "" {
		result.UpstreamOrderID = cleanID
	}
	return result, nil
}

// UpstreamOrder represents a single historical or manually placed order fetched
// from an upstream supplier's orders/history endpoint.
type UpstreamOrder struct {
	UpstreamOrderID string   `json:"upstream_order_id"`
	IdempotencyKey  string   `json:"idempotency_key,omitempty"`
	SKU             string   `json:"sku"`
	ProductName     string   `json:"product_name"`
	Quantity        int      `json:"quantity"`
	Cost            *float64 `json:"cost,omitempty"`
	Currency        string   `json:"currency"`
	CostCNY         *float64 `json:"cost_cny,omitempty"`
	Status          string   `json:"status"`
	Content         string   `json:"content,omitempty"`
	CreatedAt       string   `json:"created_at,omitempty"`
}

// OrderHistoryProvider is an optional interface implemented by supplier adapters
// that support listing historical/manual upstream orders for cost reconciliation.
type OrderHistoryProvider interface {
	ListOrders(ctx context.Context, limit int) ([]UpstreamOrder, error)
}

func firstDotVal(item any, primary string, fallbacks ...string) any {
	if strings.TrimSpace(primary) != "" {
		if v := DotGet(item, primary); v != nil {
			return v
		}
	}
	for _, fb := range fallbacks {
		if v := DotGet(item, fb); v != nil {
			return v
		}
	}
	return nil
}

func (a *GenericHTTPAdapter) mapUpstreamOrder(item any, fieldsCfg map[string]any, costPathHint string) UpstreamOrder {
	fieldStr := func(key string) string {
		if fieldsCfg == nil {
			return ""
		}
		return strings.TrimSpace(ContentToText(fieldsCfg[key]))
	}

	oid := ContentToText(firstDotVal(item, fieldStr("order_id"), "orderId", "id", "order_id", "orderNo"))
	idemKey := ContentToText(firstDotVal(item, fieldStr("idempotency_key"), "idempotencyKey", "idempotency_key", "idem", "outTradeNo", "out_trade_no", "clientOrderId", "client_order_id", "external_order_id"))
	sku := ContentToText(firstDotVal(item, fieldStr("sku"), "productId", "product_id", "service_id", "sku", "product.id"))
	prodName := ContentToText(firstDotVal(item, fieldStr("product_name"), "productName", "product_name", "service", "product.name", "name", "title"))
	status := strings.ToLower(ContentToText(firstDotVal(item, fieldStr("status"), "status", "state")))
	content := ContentToText(firstDotVal(item, fieldStr("content"), "content", "key", "code", "cards", "data.content", "deliveredKey", "deliveredKeys"))
	createdAt := ContentToText(firstDotVal(item, fieldStr("created_at"), "createdAt", "created_at", "date", "timestamp"))

	qty := 1
	if q, ok := ToFloat(firstDotVal(item, fieldStr("quantity"), "quantity", "qty")); ok && int(q) > 0 {
		qty = int(q)
	}

	costField := fieldStr("cost")
	if costField == "" {
		costField = strings.TrimSpace(costPathHint)
	}
	var costPtr *float64
	if c, ok := ToFloat(firstDotVal(item, costField, "totalAmount", "amount", "total", "cost", "price", "totalPrice")); ok && c >= 0 {
		costPtr = floatPtr(c)
	}

	curr := a.currency()
	if itemCurr := strings.ToUpper(ContentToText(firstDotVal(item, fieldStr("currency"), "currency"))); itemCurr != "" {
		curr = itemCurr
	}

	var costCNY *float64
	if costPtr != nil {
		costCNY = floatPtr(ConvertToCNY(*costPtr, curr, a.fx()))
	}

	return UpstreamOrder{
		UpstreamOrderID: oid,
		IdempotencyKey:  idemKey,
		SKU:             sku,
		ProductName:     prodName,
		Quantity:        qty,
		Cost:            costPtr,
		Currency:        curr,
		CostCNY:         costCNY,
		Status:          status,
		Content:         content,
		CreatedAt:       createdAt,
	}
}

// ListOrders fetches recent orders from the supplier's order history endpoint.
// It uses config section "order_history" (or "orders"), falling back to GET on
// "order.path" (e.g. "/orders" for Prodseller-compatible APIs).
func (a *GenericHTTPAdapter) ListOrders(ctx context.Context, limit int) ([]UpstreamOrder, error) {
	sec := a.section("order_history")
	if len(sec) == 0 {
		sec = a.section("orders")
	}
	reqSec := make(map[string]any, len(sec)+2)
	for k, v := range sec {
		reqSec[k] = v
	}
	orderSec := a.section("order")
	if strings.TrimSpace(ContentToText(reqSec["path"])) == "" {
		orderPath := strings.TrimSpace(ContentToText(orderSec["path"]))
		if orderPath == "" {
			return nil, &types.SupplierError{Code: "unsupported", Message: "该供货商未配置订单历史接口 (order_history.path)"}
		}
		reqSec["path"] = orderPath
		reqSec["method"] = "GET"
		delete(reqSec, "body")
	}
	if strings.TrimSpace(ContentToText(reqSec["method"])) == "" {
		reqSec["method"] = "GET"
	}

	vars := map[string]any{"api_key": a.ctx.APIKey}
	if maxLimitRaw, exists := reqSec["max_limit"]; exists {
		if f, ok := ToFloat(maxLimitRaw); ok && int(f) > 0 && limit > int(f) {
			limit = int(f)
		}
	}
	if limit > 0 {
		vars["limit"] = limit
	}
	res, err := a.call(ctx, reqSec, vars, "GET", nil, false)
	if err != nil {
		return nil, err
	}
	if res.Status == 401 || res.Status == 403 {
		return nil, &types.SupplierError{Code: "auth_failed", StatusCode: res.Status, Message: fmt.Sprintf("鉴权失败（HTTP %d）", res.Status)}
	}
	if res.Status == 404 || res.Status == 405 {
		return nil, &types.SupplierError{Code: "unsupported", StatusCode: res.Status, Message: fmt.Sprintf("供货商不支持订单列表查询（HTTP %d）", res.Status)}
	}
	if res.Status >= 400 {
		return nil, &types.SupplierError{
			Code:       "lookup_failed",
			StatusCode: res.Status,
			Message:    strings.TrimSpace(fmt.Sprintf("拉取上游订单历史失败: HTTP %d %s", res.Status, errorDetail(res, a.ctx.Secrets()))),
		}
	}

	var raw any
	itemsPath := strings.TrimSpace(ContentToText(reqSec["items_path"]))
	if itemsPath != "" {
		raw = DotGet(res.Data, itemsPath)
	}
	if raw == nil {
		if arr, ok := res.Data.([]any); ok {
			raw = arr
		} else {
			for _, cand := range []string{"orders", "data.orders", "data.items", "items", "data", "results"} {
				if v := DotGet(res.Data, cand); v != nil {
					if _, isArr := v.([]any); isArr {
						raw = v
						break
					}
				}
			}
		}
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, &types.SupplierError{Code: "lookup_failed", Message: "订单历史响应中未找到订单数组，请检查 order_history.items_path"}
	}

	fields, _ := reqSec["fields"].(map[string]any)
	costPathHint := ContentToText(orderSec["cost_path"])
	out := make([]UpstreamOrder, 0, len(arr))
	for _, item := range arr {
		if _, isMap := item.(map[string]any); !isMap {
			continue
		}
		uo := a.mapUpstreamOrder(item, fields, costPathHint)
		if limit > 0 && len(out) >= limit {
			break
		}
		out = append(out, uo)
	}
	return out, nil
}

// MakeSubIdempotencyKey derives a distinct, deterministic upstream idempotency key
// (`xy-{order_no}-{subIndex}`) for multi-quantity sub-fulfillment items (<=100 chars).
func MakeSubIdempotencyKey(orderNo string, subIndex int) string {
	if subIndex <= 0 {
		return MakeIdempotencyKey(orderNo)
	}
	suffix := "-" + strconv.Itoa(subIndex)
	key := "xy-" + orderNo + suffix
	if len(key) <= 100 {
		return key
	}
	sum := sha256.Sum256([]byte(orderNo))
	return "xy-" + hex.EncodeToString(sum[:])[:40] + suffix
}

// SupportsNativeBatchQuantity returns true when a product's supplier_params_json or
// supplier config explicitly enables single-call native batch quantity purchasing.
// By default (false), multi-quantity orders execute 1..qty sub-fulfillments with
// per-item idempotency keys (`xy-{order_no}-{i}`) and partial-retry persistence.
func SupportsNativeBatchQuantity(supplier *db.Supplier, product *db.Product) bool {
	if product != nil {
		params := ParseJSONMap(product.SupplierParamsJSON)
		if boolFromAny(params["batch_quantity"]) || boolFromAny(params["native_batch"]) || boolFromAny(params["supports_batch_quantity"]) {
			return true
		}
	}
	if supplier != nil {
		cfg := ParseJSONMap(supplier.ConfigJSON)
		if boolFromAny(cfg["batch_quantity"]) || boolFromAny(cfg["native_batch"]) {
			return true
		}
		if orderSec, ok := cfg["order"].(map[string]any); ok {
			if boolFromAny(orderSec["batch_quantity"]) || boolFromAny(orderSec["native_batch"]) {
				return true
			}
		}
	}
	return false
}
