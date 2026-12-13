package suppliers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/types"
)

var blockMessages = map[string]string{
	"supplier_disabled":    "供货商已停用",
	"not_found":            "上游商品不存在或已下架",
	"out_of_stock":         "上游当前断货/库存不足",
	"price_inversion":      "成本倒挂熔断",
	"lookup_failed":        "上游实时查询失败（为避免盲目下单已拦截）",
	"requires_email":       "该上游商品需买家邮箱手动开通，暂不支持自动采购",
	"insufficient_balance": "上游余额不足",
	"auth_failed":          "供货商 API Key 无效或未配置",
}

// PreflightResult holds the read-only pre-order safety evaluation.
type PreflightResult struct {
	OK            bool                   `json:"ok"`
	BlockedReason string                 `json:"blocked_reason,omitempty"`
	Error         string                 `json:"error,omitempty"`
	Upstream      *types.UpstreamProduct `json:"upstream,omitempty"`
	CostCNY       *float64               `json:"cost_cny,omitempty"`
	MarginCNY     *float64               `json:"margin_cny,omitempty"`
	StatusCode    int                    `json:"status_code,omitempty"`
	Warnings      []string               `json:"warnings,omitempty"`
	Balance       *types.BalanceResult   `json:"balance,omitempty"`
}

func (p *PreflightResult) block(reason, msg string) *PreflightResult {
	p.OK = false
	p.BlockedReason = reason
	if msg != "" {
		p.Error = msg
	} else if def, ok := blockMessages[reason]; ok {
		p.Error = def
	} else {
		p.Error = reason
	}
	return p
}

// MakeIdempotencyKey derives a deterministic upstream idempotency key (<=100 chars) from orderNo.
func MakeIdempotencyKey(orderNo string) string {
	key := "xy-" + strings.TrimSpace(orderNo)
	if len(key) <= 100 {
		return key
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(orderNo)))
	return "xy-" + hex.EncodeToString(sum[:])[:48]
}

// MakeSlotIdempotencyKey derives a deterministic upstream per-slot idempotency key
// (`xy-{order_no}-{sku_key}-{slot}`, <=100 chars) across composite (order_no, sku_key, slot_index).
func MakeSlotIdempotencyKey(orderNo, skuKey string, slot int) string {
	cleanOrder := strings.TrimSpace(orderNo)
	cleanSKU := strings.TrimSpace(skuKey)
	if cleanSKU == "" {
		cleanSKU = "default"
	}
	if slot < 1 {
		slot = 1
	}
	suffix := fmt.Sprintf("-%d", slot)
	key := fmt.Sprintf("xy-%s-%s%s", cleanOrder, cleanSKU, suffix)
	if len(key) <= 100 {
		return key
	}
	sum := sha256.Sum256([]byte(cleanOrder + "::" + cleanSKU))
	return "xy-" + hex.EncodeToString(sum[:])[:40] + suffix
}

// Preflight executes Fail-Closed pre-order checks: live product probe, stock check,
// email requirement check, margin_guard / min_profit_cny / max_cost_cny checks,
// and optional balance check. It never spends money.
func Preflight(
	ctx context.Context,
	adapter types.SupplierAdapter,
	product *db.Product,
	amountCNY float64,
	quantity int,
	checkBalance bool,
) *PreflightResult {
	pf := &PreflightResult{OK: true}
	if product == nil {
		return pf.block("lookup_failed", "商品配置为空")
	}
	if quantity <= 0 {
		quantity = 1
	}
	params := ParseJSONMap(product.SupplierParamsJSON)
	sku := strings.TrimSpace(product.UpstreamSKU)

	up, err := adapter.GetProduct(ctx, sku)
	if err != nil {
		if se, ok := errors.AsType[*types.SupplierError](err); ok && se != nil {
			pf.StatusCode = se.StatusCode
			switch se.Code {
			case "unsupported":
				up = nil
				pf.Warnings = append(pf.Warnings, "该供货商未配置实时查价接口，无法在下单前核验价格/库存")
			case "not_found", "auth_failed":
				return pf.block(se.Code, se.Message)
			default:
				return pf.block("lookup_failed", se.Message)
			}
		} else {
			return pf.block("lookup_failed", err.Error())
		}
	}
	pf.Upstream = up

	var costTotal *float64
	if up != nil {
		hasEmail := strings.TrimSpace(ContentToText(params["email"])) != ""
		if !hasEmail {
			if emails, ok := params["emails"].([]any); ok && len(emails) > 0 {
				hasEmail = true
			}
		}
		if up.RequiresEmail && !hasEmail {
			name := up.Name
			if name == "" {
				name = sku
			}
			return pf.block("requires_email", fmt.Sprintf("%s 需买家邮箱手动开通，暂不支持自动采购发货", name))
		}
		if (up.InStock != nil && !*up.InStock) || (up.Stock != nil && *up.Stock < quantity) {
			name := up.Name
			if name == "" {
				name = sku
			}
			return pf.block("out_of_stock", fmt.Sprintf("%s 上游当前断货/库存不足(stock=%v)，已拦截未扣款", name, up.Stock))
		}
		if up.InStock == nil {
			pf.Warnings = append(pf.Warnings, "上游未返回库存信息")
		}
		if up.PriceCNY != nil {
			costTotal = floatPtr(Round2(*up.PriceCNY * float64(quantity)))
		}
	} else {
		if manual, ok := ToFloat(params["cost_cny"]); ok {
			costTotal = floatPtr(Round2(manual * float64(quantity)))
		}
	}

	pf.CostCNY = costTotal
	if costTotal != nil {
		margin := Round2(amountCNY - *costTotal)
		pf.MarginCNY = floatPtr(margin)
		minProfit := product.MinProfitCNY
		if product.MarginGuard && *costTotal > amountCNY-minProfit+1e-9 {
			if minProfit > 0 {
				return pf.block("price_inversion", fmt.Sprintf("上游成本(¥%.2f)加最低毛利(¥%.2f)高于成交价(¥%.2f)，触发熔断拦截", *costTotal, minProfit, amountCNY))
			}
			return pf.block("price_inversion", fmt.Sprintf("上游成本(¥%.2f)高于成交价(¥%.2f)，触发熔断拦截", *costTotal, amountCNY))
		}
		if product.MaxCostCNY != nil && *costTotal > *product.MaxCostCNY+1e-9 {
			return pf.block("price_inversion", fmt.Sprintf("上游成本(¥%.2f)超过该规则成本上限(¥%.2f)", *costTotal, *product.MaxCostCNY))
		}
	} else if product.MarginGuard {
		pf.Warnings = append(pf.Warnings, "无法获得上游成本，毛利熔断未生效")
	}

	if checkBalance && adapter.Capabilities().Balance {
		bal, err := adapter.Balance(ctx)
		if err != nil {
			pf.Warnings = append(pf.Warnings, fmt.Sprintf("余额查询失败: %v", err))
		} else if bal != nil {
			pf.Balance = bal
			if bal.OK && bal.Amount != nil && up != nil && up.Price != nil {
				needed := *up.Price * float64(quantity)
				if *bal.Amount+1e-9 < needed {
					return pf.block("insufficient_balance", fmt.Sprintf("上游余额不足（%.2f %s < 需 %.2f %s）", *bal.Amount, bal.Currency, needed, up.Currency))
				}
			} else if !bal.OK {
				pf.Warnings = append(pf.Warnings, fmt.Sprintf("余额查询失败: %s", bal.Error))
			}
		}
	}

	return pf
}

// SupplierDelivery is the final delivered payload returned by PurchaseForOrder.
type SupplierDelivery struct {
	Content         string   `json:"content"`
	UpstreamOrderID string   `json:"upstream_order_id"`
	CostCNY         *float64 `json:"cost_cny,omitempty"`
	UpstreamStatus  string   `json:"upstream_status"`
}

// PurchaseOrderInput holds order metadata for purchasing from a supplier.
type PurchaseOrderInput struct {
	OrderNo                 string
	BuyerID                 string
	ItemID                  string
	AccountID               string
	AmountCNY               float64
	Quantity                int
	IdempotencyKey          string
	ExistingUpstreamOrderID string
}

// PurchaseForOrder buys from the configured supplier with Fail-Closed preflight,
// deterministic idempotency key, and existing-order recovery via LookupOrder.
func PurchaseForOrder(
	ctx context.Context,
	supplier *db.Supplier,
	product *db.Product,
	in PurchaseOrderInput,
	opts ...BuildOption,
) (*SupplierDelivery, error) {
	if supplier == nil || !supplier.Enabled {
		return nil, &types.SupplierError{Code: "supplier_disabled", Message: "供货商已停用，已拦截下单"}
	}
	adapter, err := BuildAdapter(supplier, opts...)
	if err != nil {
		return nil, err
	}
	qty := in.Quantity
	if qty <= 0 {
		qty = 1
	}

	// Recovery path: if an upstream order ID already exists, look it up instead of buying again!
	if strings.TrimSpace(in.ExistingUpstreamOrderID) != "" && adapter.Capabilities().OrderLookup {
		looked, err := adapter.LookupOrder(ctx, in.ExistingUpstreamOrderID)
		if err != nil {
			return nil, err
		}
		if looked.Status == "delivered" && strings.TrimSpace(looked.Content) != "" {
			oid := looked.UpstreamOrderID
			if oid == "" {
				oid = in.ExistingUpstreamOrderID
			}
			rawStatus := looked.RawStatus
			if rawStatus == "" {
				rawStatus = "delivered"
			}
			return &SupplierDelivery{
				Content:         looked.Content,
				UpstreamOrderID: oid,
				CostCNY:         looked.CostCNY,
				UpstreamStatus:  rawStatus,
			}, nil
		}
		return nil, &types.SupplierError{
			Code:            "pending_delivery",
			UpstreamOrderID: in.ExistingUpstreamOrderID,
			Message:         fmt.Sprintf("上游订单 %s 尚未发货（状态 %s），稍后重试", in.ExistingUpstreamOrderID, looked.RawStatus),
		}
	}

	pf := Preflight(ctx, adapter, product, in.AmountCNY, qty, false)
	if !pf.OK {
		code := pf.BlockedReason
		if code == "" {
			code = "lookup_failed"
		}
		return nil, &types.SupplierError{Code: code, StatusCode: pf.StatusCode, Message: pf.Error}
	}

	idemKey := strings.TrimSpace(in.IdempotencyKey)
	if idemKey == "" {
		idemKey = MakeIdempotencyKey(in.OrderNo)
	}
	res, err := adapter.Purchase(ctx, types.PurchaseRequest{
		SKU:            strings.TrimSpace(product.UpstreamSKU),
		Quantity:       qty,
		IdempotencyKey: idemKey,
		OrderCtx: map[string]any{
			"order_no":   in.OrderNo,
			"buyer_id":   in.BuyerID,
			"item_id":    in.ItemID,
			"account_id": in.AccountID,
			"amount_cny": Round2(in.AmountCNY),
			"sku_code":   product.SKUCode,
		},
		Params: ParseJSONMap(product.SupplierParamsJSON),
	})
	if err != nil {
		return nil, err
	}
	if res.Status != "delivered" || strings.TrimSpace(res.Content) == "" {
		return nil, &types.SupplierError{
			Code:            "pending_delivery",
			UpstreamOrderID: res.UpstreamOrderID,
			Message:         fmt.Sprintf("上游订单 %s 已创建但尚未发货（状态 %s），稍后将自动回查", res.UpstreamOrderID, res.RawStatus),
		}
	}
	cost := pf.CostCNY
	if res.CostCNY != nil {
		cost = res.CostCNY
	}
	rawStatus := res.RawStatus
	if rawStatus == "" {
		rawStatus = "delivered"
	}
	return &SupplierDelivery{
		Content:         res.Content,
		UpstreamOrderID: res.UpstreamOrderID,
		CostCNY:         cost,
		UpstreamStatus:  rawStatus,
	}, nil
}

// DryRunResult summarizes a zero-spend supplier delivery dry-run.
type DryRunResult struct {
	OK            bool                   `json:"ok"`
	Mode          string                 `json:"mode"`
	DryRun        bool                   `json:"dry_run"`
	Spent         bool                   `json:"spent"`
	Message       string                 `json:"message"`
	UpstreamSKU   string                 `json:"upstream_sku"`
	Upstream      *types.UpstreamProduct `json:"upstream,omitempty"`
	AmountCNY     float64                `json:"amount_cny"`
	CostCNY       *float64               `json:"cost_cny,omitempty"`
	MarginCNY     *float64               `json:"margin_cny,omitempty"`
	MinProfitCNY  float64                `json:"min_profit_cny"`
	Balance       *types.BalanceResult   `json:"balance,omitempty"`
	Blocked       bool                   `json:"blocked"`
	BlockedReason string                 `json:"blocked_reason,omitempty"`
	SampleContent string                 `json:"sample_content,omitempty"`
	Warnings      []string               `json:"warnings,omitempty"`
	Error         string                 `json:"error,omitempty"`
}

// RenderDryRunPreview renders a buyer-facing dry-run sample message, expanding all
// supported delivery template placeholders ({{content}}, {content}, {{codes}}, {codes},
// {{code}}, {code}, {{buyer_nick}}, {buyer_nick}, {{order_no}}, {order_no}, {{quantity}}, etc.).
func RenderDryRunPreview(tmpl, sampleVal string) string {
	return renderDryRunPreviewForProduct(tmpl, sampleVal, nil, 0)
}

func renderDryRunPreviewForProduct(tmpl, sampleVal string, product *db.Product, amountCNY float64) string {
	t := strings.TrimSpace(tmpl)
	if t == "" {
		return sampleVal
	}
	contentReplacer := strings.NewReplacer(
		"{{content}}", sampleVal,
		"{content}", sampleVal,
		"{{codes}}", sampleVal,
		"{codes}", sampleVal,
		"{{code}}", sampleVal,
		"{code}", sampleVal,
		"{{delivered}}", sampleVal,
		"{delivered}", sampleVal,
		"{{card}}", sampleVal,
		"{card}", sampleVal,
	)
	withContent := contentReplacer.Replace(t)
	prodName := "示例自动发货规则"
	skuCode := "DEMO-SKU"
	if product != nil {
		if strings.TrimSpace(product.Name) != "" {
			prodName = strings.TrimSpace(product.Name)
		}
		if strings.TrimSpace(product.SKUCode) != "" {
			skuCode = strings.TrimSpace(product.SKUCode)
		}
	}
	return db.RenderOrderPlaceholders(withContent, db.OrderTemplateVars{
		OrderNo:     "DRYRUN-ORDER-001",
		BuyerID:     "buyer_001",
		BuyerNick:   "闲鱼买家",
		ItemID:      "item_001",
		ItemTitle:   prodName,
		AmountCNY:   amountCNY,
		Quantity:    1,
		ProductName: prodName,
		SKUCode:     skuCode,
		SKUSpec:     "默认规格",
	})
}

// DryRunDelivery performs a zero-spend read-only preview of supplier-mode delivery.
func DryRunDelivery(
	ctx context.Context,
	supplier *db.Supplier,
	product *db.Product,
	amountCNY float64,
	opts ...BuildOption,
) *DryRunResult {
	out := &DryRunResult{
		OK:           false,
		Mode:         "supplier",
		DryRun:       true,
		Spent:        false,
		AmountCNY:    Round2(amountCNY),
		Blocked:      true,
	}
	if product != nil {
		out.UpstreamSKU = strings.TrimSpace(product.UpstreamSKU)
		out.MinProfitCNY = product.MinProfitCNY
	}
	if supplier == nil {
		out.BlockedReason = "supplier_disabled"
		out.Error = "规则未绑定供货商"
		out.Message = out.Error
		return out
	}
	if out.UpstreamSKU == "" {
		out.BlockedReason = "lookup_failed"
		out.Error = "未配置上游商品 ID"
		out.Message = out.Error
		return out
	}
	if !supplier.Enabled {
		out.BlockedReason = "supplier_disabled"
		out.Error = blockMessages["supplier_disabled"]
		out.Message = out.Error
		return out
	}
	adapter, err := BuildAdapter(supplier, opts...)
	if err != nil {
		out.BlockedReason = "lookup_failed"
		out.Error = err.Error()
		out.Message = err.Error()
		return out
	}
	pf := Preflight(ctx, adapter, product, amountCNY, 1, true)
	out.Upstream = pf.Upstream
	out.CostCNY = pf.CostCNY
	out.MarginCNY = pf.MarginCNY
	out.Balance = pf.Balance
	out.Warnings = pf.Warnings
	out.Blocked = !pf.OK
	out.BlockedReason = pf.BlockedReason
	out.Error = pf.Error
	out.OK = pf.OK
	if pf.OK {
		out.Message = "试运行通过：上游价格/库存正常，毛利达标（本次未下单、未扣款）"
		if product != nil {
			out.SampleContent = renderDryRunPreviewForProduct(product.DeliveryTemplate, "[模拟上游返回的卡密/账号凭证]", product, amountCNY)
		}
	} else {
		out.Message = fmt.Sprintf("试运行未通过：%s（未扣款）", pf.Error)
	}
	return out
}
