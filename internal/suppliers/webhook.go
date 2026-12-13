package suppliers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/types"
)

// WebhookRequest holds order context for a legacy outbound webhook supplier call.
type WebhookRequest struct {
	OrderNo        string
	AccountID      string
	BuyerID        string
	ItemID         string
	Quantity       int
	SubIndex       int
	IdempotencyKey string
	AmountCNY      float64
	DryRun         bool
	ExtraHeaders   map[string]string
}

// WebhookResult is returned by CallWebhookSupplier.
type WebhookResult struct {
	OK              bool     `json:"ok"`
	StatusCode      int      `json:"status_code"`
	Content         string   `json:"content"`
	ExternalOrderID string   `json:"external_order_id"`
	CostCNY         *float64 `json:"cost_cny,omitempty"`
	Raw             any      `json:"raw,omitempty"`
}

func jsonEscapeInline(val any) string {
	switch v := val.(type) {
	case int, int64, float64, json.Number:
		return fmt.Sprint(v)
	default:
		b, _ := json.Marshal(fmt.Sprint(v))
		s := string(b)
		if len(s) >= 2 {
			return s[1 : len(s)-1]
		}
		return s
	}
}

// BuildWebhookPayload constructs the JSON body for an outbound webhook call.
func BuildWebhookPayload(product *db.Product, req WebhookRequest) (map[string]any, error) {
	if math.IsNaN(req.AmountCNY) || math.IsInf(req.AmountCNY, 0) || req.AmountCNY < 0 {
		return nil, &types.SupplierError{Code: "config_error", Message: "订单金额不合法，已拒绝请求外部货源"}
	}
	qty := req.Quantity
	if qty <= 0 {
		qty = 1
	}
	defaultBody := map[string]any{
		"order_id":   req.OrderNo,
		"account_id": req.AccountID,
		"buyer_id":   req.BuyerID,
		"item_id":    req.ItemID,
		"sku_key":    product.SKUCode,
		"quantity":   qty,
		"amount_cny": Round2(req.AmountCNY),
	}
	tmpl := strings.TrimSpace(product.WebhookBodyTemplate)
	if tmpl == "" {
		return defaultBody, nil
	}
	subs := map[string]any{
		"order_id":   defaultBody["order_id"],
		"order_no":   defaultBody["order_id"],
		"account_id": defaultBody["account_id"],
		"buyer_id":   defaultBody["buyer_id"],
		"item_id":    defaultBody["item_id"],
		"sku_key":    defaultBody["sku_key"],
		"sku_code":   defaultBody["sku_key"],
		"quantity":   defaultBody["quantity"],
		"sub_index":  req.SubIndex,
		"amount_cny": defaultBody["amount_cny"],
	}
	rendered := tmpl
	for k, v := range subs {
		escaped := jsonEscapeInline(v)
		rendered = strings.ReplaceAll(rendered, "{{"+k+"}}", escaped)
		rendered = strings.ReplaceAll(rendered, "{"+k+"}", escaped)
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(rendered))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil, &types.SupplierError{Code: "config_error", Message: fmt.Sprintf("Webhook 请求体 JSON 模板语法错误: %v", err)}
	}
	return parsed, nil
}

// ExtractWebhookContent extracts delivered content from a webhook response using dot-path notation.
func ExtractWebhookContent(data any, responseField string) (string, error) {
	if s, ok := data.(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed, nil
		}
		return "", &types.SupplierError{Code: "empty_delivery", Message: "外部货源返回空文本"}
	}
	m, ok := data.(map[string]any)
	if !ok {
		return "", &types.SupplierError{Code: "lookup_failed", Message: "外部货源返回格式无法识别"}
	}
	if okVal, exists := m["ok"]; exists {
		if b, isBool := okVal.(bool); isBool && !b {
			errMsg := ContentToText(m["error"])
			if errMsg == "" {
				errMsg = ContentToText(m["message"])
			}
			if errMsg == "" {
				errMsg = "外部货源返回失败"
			}
			return "", &types.SupplierError{Code: "purchase_failed", Message: errMsg}
		}
	}

	field := strings.TrimSpace(responseField)
	if field == "" {
		field = "content"
	}
	extracted := DotGet(m, field)
	if extracted == nil && field != "content" {
		extracted = m["content"]
	}
	if extracted == nil {
		if rawData, exists := m["data"]; exists {
			switch d := rawData.(type) {
			case string:
				extracted = d
			case map[string]any:
				for _, k := range []string{"content", "key", "code"} {
					if v, ok := d[k]; ok && v != nil {
						extracted = v
						break
					}
				}
			}
		}
	}
	if extracted == nil {
		return "", &types.SupplierError{Code: "empty_delivery", Message: fmt.Sprintf("外部货源响应中未找到字段 '%s'", field)}
	}
	text := ContentToText(extracted)
	if text == "" {
		return "", &types.SupplierError{Code: "empty_delivery", Message: "外部货源返回内容为空"}
	}
	return text, nil
}

// CallWebhookSupplier invokes a legacy product-level outbound webhook with SSRF guard,
// redirect-disabled 2MB-capped client, and secret redaction.
func CallWebhookSupplier(ctx context.Context, product *db.Product, req WebhookRequest, opts ...BuildOption) (*WebhookResult, error) {
	if product == nil {
		return nil, &types.SupplierError{Code: "config_error", Message: "商品配置为空"}
	}
	var bo buildOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&bo)
		}
	}
	allowPriv := false
	if bo.allowPrivate != nil {
		allowPriv = *bo.allowPrivate
	}

	rawHeaders := ParseJSONMap(product.WebhookHeadersJSON)
	var secrets []string
	for _, v := range rawHeaders {
		if s, ok := v.(string); ok && len(s) >= 8 {
			secrets = append(secrets, s)
		}
	}

	validatedURL, err := security.ValidateURL(ctx, product.WebhookURL, security.SSRFOptions{
		AllowPrivate: allowPriv,
		ResolveDNS:   bo.httpClient == nil,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		code := "ssrf_blocked"
		if errors.Is(err, security.ErrConfigInvalid) {
			code = "config_error"
		}
		return nil, &types.SupplierError{Code: code, Message: security.Redact(err.Error(), secrets...)}
	}

	method := strings.ToUpper(strings.TrimSpace(product.WebhookMethod))
	if method != "GET" && method != "POST" {
		method = "POST"
	}

	payload, err := BuildWebhookPayload(product, req)
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		payload["dry_run"] = true
	}

	timeoutSec := product.WebhookTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 20
	}
	if timeoutSec < 3 {
		timeoutSec = 3
	}
	if timeoutSec > 120 {
		timeoutSec = 120
	}
	timeout := time.Duration(timeoutSec) * time.Second

	var httpReq *http.Request
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if method == "GET" {
		u, err := url.Parse(validatedURL)
		if err != nil {
			return nil, &types.SupplierError{Code: "config_error", Message: "Webhook URL 无效"}
		}
		q := u.Query()
		for k, v := range payload {
			q.Set(k, fmt.Sprint(v))
		}
		u.RawQuery = q.Encode()
		httpReq, err = http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, &types.SupplierError{Code: "config_error", Message: security.Redact(err.Error(), secrets...)}
		}
	} else {
		bodyBytes, err := json.Marshal(payload)
		if err != nil {
			return nil, &types.SupplierError{Code: "config_error", Message: "Webhook 请求体序列化失败"}
		}
		httpReq, err = http.NewRequestWithContext(reqCtx, http.MethodPost, validatedURL, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, &types.SupplierError{Code: "config_error", Message: security.Redact(err.Error(), secrets...)}
		}
		httpReq.Header.Set("Content-Type", "application/json")
	}

	httpReq.Header.Set("Accept", "application/json")
	idemKey := strings.TrimSpace(req.IdempotencyKey)
	if idemKey == "" {
		if req.SubIndex > 0 {
			idemKey = MakeSubIdempotencyKey(req.OrderNo, req.SubIndex)
		} else {
			idemKey = MakeIdempotencyKey(req.OrderNo)
		}
	}
	httpReq.Header.Set("Idempotency-Key", idemKey)
	for k, v := range rawHeaders {
		httpReq.Header.Set(k, fmt.Sprint(v))
	}
	if req.DryRun {
		httpReq.Header.Set("X-Dry-Run", "true")
	}
	for k, v := range req.ExtraHeaders {
		httpReq.Header.Set(k, v)
	}

	client := bo.httpClient
	if client == nil {
		client = sharedSafeHTTPClient(allowPriv)
	} else {
		cp := *client
		cp.CheckRedirect = noRedirectPolicy
		client = &cp
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, &types.SupplierError{
			Code:      "network",
			Ambiguous: !req.DryRun,
			Message:   fmt.Sprintf("外部货源请求失败: %s", security.Redact(err.Error(), secrets...)),
		}
	}
	defer drainAndCloseBody(resp.Body)

	limited, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, &types.SupplierError{
			Code:      "network",
			Ambiguous: !req.DryRun,
			Message:   "读取外部货源响应失败",
		}
	}
	if len(limited) > MaxResponseBytes {
		return nil, &types.SupplierError{Code: "lookup_failed", StatusCode: resp.StatusCode, Message: "外部货源响应体过大(>2MB)，已拒绝"}
	}

	var rawData any
	dec := json.NewDecoder(bytes.NewReader(limited))
	dec.UseNumber()
	if err := dec.Decode(&rawData); err != nil {
		rawData = string(limited)
	}

	if resp.StatusCode >= 400 {
		detail := ""
		if m, ok := rawData.(map[string]any); ok {
			for _, k := range []string{"error", "detail", "message"} {
				if v := ContentToText(m[k]); v != "" {
					detail = v
					break
				}
			}
		} else if s, ok := rawData.(string); ok {
			detail = s
		}
		detail = security.Redact(detail, secrets...)
		if len([]rune(detail)) > 200 {
			detail = string([]rune(detail)[:200])
		}
		msg := fmt.Sprintf("外部货源拒绝请求（HTTP %d）", resp.StatusCode)
		if detail != "" {
			msg += "：" + detail
		}
		return nil, &types.SupplierError{
			Code:       "purchase_failed",
			StatusCode: resp.StatusCode,
			Ambiguous:  !req.DryRun && resp.StatusCode >= 500,
			Message:    msg,
		}
	}

	content, err := ExtractWebhookContent(rawData, product.WebhookResponseField)
	if err != nil {
		return nil, err
	}
	extID := ""
	var costCNY *float64
	if m, ok := rawData.(map[string]any); ok {
		for _, k := range []string{"external_order_id", "order_id", "orderId"} {
			if v := ContentToText(m[k]); v != "" {
				extID = v
				break
			}
		}
		for _, k := range []string{"cost_cny", "costCNY", "cost"} {
			if c, ok := ToFloat(m[k]); ok && c >= 0 {
				costCNY = floatPtr(Round2(c))
				break
			}
		}
	}
	return &WebhookResult{
		OK:              true,
		StatusCode:      resp.StatusCode,
		Content:         content,
		ExternalOrderID: extID,
		CostCNY:         costCNY,
		Raw:             rawData,
	}, nil
}
