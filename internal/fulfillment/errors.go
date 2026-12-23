package fulfillment

import (
	"errors"
	"strings"

	"github.com/wrs0918/xyhub/internal/types"
)

// Canonical ErrorCategory values persisted on `fulfillments` & `order_operation_logs` (SKILL.md B3).
const (
	AUTH_EXPIRED            = "AUTH_EXPIRED"
	RISK_RGV587             = "RISK_RGV587"
	RULE_UNBOUND            = "RULE_UNBOUND"
	STOCK_INSUFFICIENT      = "STOCK_INSUFFICIENT"
	SUPPLIER_TIMEOUT        = "SUPPLIER_TIMEOUT"
	SUPPLIER_COST_INVERTED  = "SUPPLIER_COST_INVERTED"
	IM_DISCONNECTED         = "IM_DISCONNECTED"
	IM_SEND_REJECTED        = "IM_SEND_REJECTED"
	CONSIGN_STATUS_MISMATCH = "CONSIGN_STATUS_MISMATCH"
	DB_CONTENTION           = "DB_CONTENTION"
	INTERNAL_ERR            = "INTERNAL_ERR"

	// Idiomatic Go aliases for the 11 canonical ErrorCategory values.
	ErrorCategoryAuthExpired          = AUTH_EXPIRED
	ErrorCategoryRiskRGV587           = RISK_RGV587
	ErrorCategoryRuleUnbound          = RULE_UNBOUND
	ErrorCategoryStockInsufficient    = STOCK_INSUFFICIENT
	ErrorCategorySupplierTimeout      = SUPPLIER_TIMEOUT
	ErrorCategorySupplierCostInverted = SUPPLIER_COST_INVERTED
	ErrorCategoryIMDisconnected       = IM_DISCONNECTED
	ErrorCategoryIMSendRejected       = IM_SEND_REJECTED
	ErrorCategoryConsignMismatch      = CONSIGN_STATUS_MISMATCH
	ErrorCategoryDBContention         = DB_CONTENTION
	ErrorCategoryInternal             = INTERNAL_ERR
)

// AllErrorCategories enumerates all 11 canonical ErrorCategory strings.
var AllErrorCategories = []string{
	AUTH_EXPIRED,
	RISK_RGV587,
	RULE_UNBOUND,
	STOCK_INSUFFICIENT,
	SUPPLIER_TIMEOUT,
	SUPPLIER_COST_INVERTED,
	IM_DISCONNECTED,
	IM_SEND_REJECTED,
	CONSIGN_STATUS_MISMATCH,
	DB_CONTENTION,
	INTERNAL_ERR,
}

// FulfillmentError represents a structured, categorized fulfillment failure.
type FulfillmentError struct {
	Category  string
	Code      string
	Stage     string
	Message   string
	Retryable bool
	Err       error
}

func (e *FulfillmentError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Category
}

func (e *FulfillmentError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ClassifyFulfillmentError maps any error at a pipeline stage into a canonical *FulfillmentError.
func ClassifyFulfillmentError(stage string, err error) *FulfillmentError {
	rawMsg := ""
	if err != nil {
		rawMsg = err.Error()
	}
	return classifyFulfillmentErrorWithMsg(stage, err, rawMsg)
}

// ExtractErrorCategory inspects err via Go 1.26 errors.AsType[*FulfillmentError] first,
// falling back to ClassifyFulfillmentError when err is not yet wrapped as *FulfillmentError.
func ExtractErrorCategory(err error) string {
	if err == nil {
		return ""
	}
	if fe, ok := errors.AsType[*FulfillmentError](err); ok && fe != nil && strings.TrimSpace(fe.Category) != "" {
		return fe.Category
	}
	return ClassifyFulfillmentError("", err).Category
}

func classifyFulfillmentErrorWithMsg(stage string, err error, rawMsg string) *FulfillmentError {
	if fe, ok := errors.AsType[*FulfillmentError](err); ok && fe != nil {
		out := *fe
		if out.Stage == "" {
			out.Stage = stage
		}
		if out.Message == "" && rawMsg != "" {
			out.Message = rawMsg
		}
		return &out
	}

	msg := strings.TrimSpace(rawMsg)
	if msg == "" && err != nil {
		msg = strings.TrimSpace(err.Error())
	}
	lower := strings.ToLower(msg)

	if se, ok := errors.AsType[*types.SupplierError](err); ok && se != nil {
		switch se.Code {
		case "price_inversion", "insufficient_balance":
			return &FulfillmentError{
				Category:  SUPPLIER_COST_INVERTED,
				Code:      strings.ToUpper(se.Code),
				Retryable: false,
				Stage:     firstStage(stage, "supplier"),
				Message:   msg,
				Err:       err,
			}
		case "pending_delivery", "timeout", "upstream_5xx", "network_error", "rate_limited":
			return &FulfillmentError{
				Category:  SUPPLIER_TIMEOUT,
				Code:      strings.ToUpper(se.Code),
				Retryable: true,
				Stage:     firstStage(stage, "supplier"),
				Message:   msg,
				Err:       err,
			}
		case "out_of_stock":
			return &FulfillmentError{
				Category:  STOCK_INSUFFICIENT,
				Code:      "UPSTREAM_OUT_OF_STOCK",
				Retryable: false,
				Stage:     firstStage(stage, "supplier"),
				Message:   msg,
				Err:       err,
			}
		case "supplier_disabled", "requires_email", "config_error", "not_found":
			return &FulfillmentError{
				Category:  RULE_UNBOUND,
				Code:      strings.ToUpper(se.Code),
				Retryable: false,
				Stage:     firstStage(stage, "supplier"),
				Message:   msg,
				Err:       err,
			}
		case "auth_failed":
			return &FulfillmentError{
				Category:  INTERNAL_ERR,
				Code:      "SUPPLIER_AUTH_FAILED",
				Retryable: false,
				Stage:     firstStage(stage, "supplier"),
				Message:   msg,
				Err:       err,
			}
		}
		if se.Ambiguous || se.Code == "network" {
			code := strings.ToUpper(se.Code)
			if se.Ambiguous && (se.Code == "" || strings.EqualFold(se.Code, "purchase_failed")) {
				code = "SUPPLIER_AMBIGUOUS"
			}
			return &FulfillmentError{
				Category:  SUPPLIER_TIMEOUT,
				Code:      code,
				Retryable: true,
				Stage:     firstStage(stage, "supplier"),
				Message:   msg,
				Err:       err,
			}
		}
	}

	switch {
	case containsAny(lower, "rgv587", "fail_sys_user_validate", "滑块", "风控", "频控", "circuit open"):
		return &FulfillmentError{
			Category:  RISK_RGV587,
			Code:      "RGV587_RISK_CONTROL",
			Retryable: false,
			Stage:     firstStage(stage, "consign"),
			Message:   msg,
			Err:       err,
		}
	case containsAny(lower, "session_expired", "fail_sys_session_expired", "cookie", "未登录", "登录失效", "账号掉线"):
		return &FulfillmentError{
			Category:  AUTH_EXPIRED,
			Code:      "SESSION_EXPIRED",
			Retryable: false,
			Stage:     firstStage(stage, "im"),
			Message:   msg,
			Err:       err,
		}
	case containsAny(lower, "未绑定有效的自动发货商品规则", "未匹配到有效的自动发货商品规则", "商品规则已停用", "商品规则不存在", "未绑定有效供货商", "供货商已停用", "供货商不存在", "自动化总开关未启用", "未开启自动发货开关", "账号未启用"):
		return &FulfillmentError{
			Category:  RULE_UNBOUND,
			Code:      "RULE_UNBOUND",
			Retryable: false,
			Stage:     firstStage(stage, "match"),
			Message:   msg,
			Err:       err,
		}
	case containsAny(lower, "库存不足", "out_of_stock", "断货"):
		return &FulfillmentError{
			Category:  STOCK_INSUFFICIENT,
			Code:      "STOCK_INSUFFICIENT",
			Retryable: false,
			Stage:     firstStage(stage, "stock"),
			Message:   msg,
			Err:       err,
		}
	case containsAny(lower, "成本", "毛利", "熔断", "余额不足", "price_inversion", "insufficient_balance"):
		return &FulfillmentError{
			Category:  SUPPLIER_COST_INVERTED,
			Code:      "COST_GUARD_BLOCKED",
			Retryable: false,
			Stage:     firstStage(stage, "supplier"),
			Message:   msg,
			Err:       err,
		}
	case containsAny(lower, "sqlite_busy", "database is locked", "并发冲突", "并发锁定冲突"):
		return &FulfillmentError{
			Category:  DB_CONTENTION,
			Code:      "SQLITE_BUSY",
			Retryable: true,
			Stage:     firstStage(stage, "idempotency"),
			Message:   msg,
			Err:       err,
		}
	case stage == "supplier" && (isTransientDeliveryNetworkError(err) || containsAny(lower, "尚未发货", "pending_delivery", "timeout", "timed out", "超时", "502", "503", "504", "429", "bad gateway", "service unavailable", "gateway timeout")):
		return &FulfillmentError{
			Category:  SUPPLIER_TIMEOUT,
			Code:      "SUPPLIER_TRANSIENT",
			Retryable: true,
			Stage:     "supplier",
			Message:   msg,
			Err:       err,
		}
	case stage == "im" && (isTransientDeliveryNetworkError(err) || containsAny(lower, "websocket", "未连接", "连接已关闭", "timeout", "timed out", "超时")):
		return &FulfillmentError{
			Category:  IM_DISCONNECTED,
			Code:      "IM_WS_DISCONNECTED",
			Retryable: true,
			Stage:     "im",
			Message:   msg,
			Err:       err,
		}
	case stage == "im":
		return &FulfillmentError{
			Category:  IM_SEND_REJECTED,
			Code:      "IM_SEND_REJECTED",
			Retryable: false,
			Stage:     "im",
			Message:   msg,
			Err:       err,
		}
	case stage == "consign" || containsAny(lower, "平台确认发货失败", "order_not_exist", "退款", "已关闭", "交易关闭", "未付款", "状态不支持发货", "trade_closed"):
		retryable := isTransientDeliveryNetworkError(err)
		cat := CONSIGN_STATUS_MISMATCH
		code := "CONSIGN_REJECTED"
		if retryable {
			code = "CONSIGN_TRANSIENT"
		}
		return &FulfillmentError{
			Category:  cat,
			Code:      code,
			Retryable: retryable,
			Stage:     firstStage(stage, "consign"),
			Message:   msg,
			Err:       err,
		}
	default:
		return &FulfillmentError{
			Category:  INTERNAL_ERR,
			Code:      "INTERNAL_ERR",
			Retryable: false,
			Stage:     firstStage(stage, "internal"),
			Message:   msg,
			Err:       err,
		}
	}
}

func firstStage(a, fallback string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return fallback
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
