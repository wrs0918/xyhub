package xianyu

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

const (
	// AdjustOrderPriceAPI modifies the total price of an unpaid (pending_pay) Xianyu order.
	AdjustOrderPriceAPI = "mtop.taobao.idle.trade.user.adjust.price"
	// FreeShippingBargainAPI performs free-shipping release on a two-stage bargain ("二人小刀") order.
	FreeShippingBargainAPI = "mtop.idle.groupon.activity.seller.freeshipping"
	// RequireFlowerAPI sends a red-flower request card ("求小红花") on a completed Xianyu order.
	RequireFlowerAPI = "mtop.taobao.idlemessage.red.flower"
)

// AdjustOrderPrice calls mtop.taobao.idle.trade.user.adjust.price v1.0 to change the price of an unpaid order.
// Referenced from Christ9038/Ydisks-Xianyu-Helper (Apache-2.0) protocol contract.
func AdjustOrderPrice(ctx context.Context, cookie, orderNo string, priceCNY, transportFeeCNY float64, opts *MTOPOptions) *OrderActionResult {
	cleanNo := strings.TrimSpace(orderNo)
	if cleanNo == "" {
		return &OrderActionResult{Success: false, Message: "订单号不能为空"}
	}
	if priceCNY <= 0 {
		return &OrderActionResult{Success: false, Message: "改价金额必须大于 0"}
	}
	if transportFeeCNY < 0 {
		transportFeeCNY = 0
	}
	priceCents := int64(math.Round(priceCNY * 100))
	if priceCents <= 0 {
		return &OrderActionResult{Success: false, Message: "改价金额必须至少 0.01 元"}
	}
	transportCents := int64(math.Round(transportFeeCNY * 100))

	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	o.Origin = WebOrigin
	o.Referer = "https://www.goofish.com/"
	o.IsWrite = true
	res := MTOPCall(ctx, cookie, AdjustOrderPriceAPI, map[string]any{
		"orderId":         cleanNo,
		"modifyFee":       priceCents,
		"newTransportFee": strconv.FormatInt(transportCents, 10),
	}, o)
	if !res.Success {
		return &OrderActionResult{
			Success: false,
			Message: "订单改价失败：" + firstNonEmpty(res.Error, "未知错误"),
			Raw:     res,
		}
	}
	if inner := res.InnerData(); inner != nil {
		if rawSuccess, exists := inner["success"]; exists && !asBool(rawSuccess) {
			return &OrderActionResult{
				Success: false,
				Message: "订单改价失败：平台未确认成功",
				Raw:     res,
			}
		}
	}
	return &OrderActionResult{
		Success: true,
		Message: fmt.Sprintf("订单已改价为 ¥%.2f", float64(priceCents)/100.0),
		Raw:     res,
	}
}

func isFreeShippingTransientSyncRet(ret []string) bool {
	for _, v := range ret {
		u := strings.ToUpper(strings.TrimSpace(v))
		if u == "GROUPON_INSTANCE_QUERY_ERROR" || strings.HasPrefix(u, "GROUPON_INSTANCE_QUERY_ERROR::") {
			return true
		}
	}
	return false
}

// FreeShippingBargain calls mtop.idle.groupon.activity.seller.freeshipping v1.0 for two-stage bargain orders.
// NOTE: itemID and buyerID MUST be serialized as unsigned integers; bizOrderId MUST be a string.
// Retries up to 3 times on GROUPON_INSTANCE_QUERY_ERROR transient synchronization lag.
func FreeShippingBargain(ctx context.Context, cookie, orderNo, itemID, buyerID string, opts *MTOPOptions) *OrderActionResult {
	cleanNo := strings.TrimSpace(orderNo)
	if cleanNo == "" {
		return &OrderActionResult{Success: false, Message: "订单号不能为空"}
	}
	itemNum, err := strconv.ParseUint(strings.TrimSpace(itemID), 10, 64)
	if err != nil {
		return &OrderActionResult{Success: false, Message: "免拼发货商品 ID 不是有效数字"}
	}
	buyerNum, err := strconv.ParseUint(strings.TrimSpace(buyerID), 10, 64)
	if err != nil {
		return &OrderActionResult{Success: false, Message: "免拼发货买家 ID 不是有效数字"}
	}

	var lastRes *MTOPResult
	for attempt := 0; attempt < 4; attempt++ {
		o := cloneMTOPOptions(opts, nil)
		o.Version = "1.0"
		o.Origin = WebOrigin
		o.Referer = "https://www.goofish.com/"
		o.IsWrite = true
		res := MTOPCall(ctx, cookie, FreeShippingBargainAPI, map[string]any{
			"bizOrderId": cleanNo,
			"itemId":     itemNum,
			"buyerId":    buyerNum,
		}, o)
		lastRes = res
		if res.Success {
			return &OrderActionResult{
				Success: true,
				Message: "免拼成功（等待平台进入待发货阶段后自动发卡）",
				Raw:     res,
			}
		}
		if res.SessionExpired || res.RGV587 || res.RiskBlocked || !isFreeShippingTransientSyncRet(res.Ret) || attempt == 3 {
			break
		}
		timer := time.NewTimer(1500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return &OrderActionResult{Success: false, Message: "免拼等待超时取消", Raw: res}
		case <-timer.C:
		}
	}
	msg := "未知错误"
	if lastRes != nil {
		msg = firstNonEmpty(lastRes.Error, strings.Join(lastRes.Ret, "; "), "未知错误")
	}
	return &OrderActionResult{
		Success: false,
		Message: "二人小刀免拼失败：" + msg,
		Raw:     lastRes,
	}
}

// RequireRedFlower calls mtop.taobao.idlemessage.red.flower v1.0 to request a red flower from a buyer
// on a completed Xianyu order. Referenced from Christ9038/Ydisks-Xianyu-Helper (Apache-2.0).
func RequireRedFlower(ctx context.Context, cookie, orderNo string, opts *MTOPOptions) *OrderActionResult {
	cleanNo := strings.TrimSpace(orderNo)
	if cleanNo == "" {
		return &OrderActionResult{Success: false, Message: "订单号不能为空"}
	}
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	o.Origin = WebOrigin
	o.Referer = "https://www.goofish.com/"
	o.IsWrite = true
	res := MTOPCall(ctx, cookie, RequireFlowerAPI, map[string]any{
		"orderId": cleanNo,
	}, o)
	if !res.Success {
		return &OrderActionResult{
			Success: false,
			Message: "求小红花失败：" + firstNonEmpty(res.Error, "未知错误"),
			Raw:     res,
		}
	}
	return &OrderActionResult{
		Success: true,
		Message: "已发送求小红花卡片",
		Raw:     res,
	}
}

// MaybeAutoRepricePendingOrder applies products.auto_reprice_cny to a newly-observed unpaid
// (pending_pay) non-history order, strictly enforcing the ProfitFloor guardrail (fail-closed)
// and claiming an atomic run_key so each order is auto-repriced at most once.
func MaybeAutoRepricePendingOrder(
	ctx context.Context,
	store *db.Store,
	guard *RiskGuard,
	accountDBID int64,
	ord *db.Order,
	cookie string,
	opts *MTOPOptions,
) (bool, string) {
	if store == nil || store.DB == nil || ord == nil || accountDBID <= 0 || strings.TrimSpace(cookie) == "" {
		return false, ""
	}
	if ord.IsHistory || strings.EqualFold(strings.TrimSpace(ord.Source), "history") {
		return false, ""
	}
	if ClassifyOrderStatusBucket(ord.Status) != "pending_pay" {
		return false, ""
	}
	if ord.ProductID == nil || *ord.ProductID <= 0 {
		return false, ""
	}
	if err := db.EnsureP3Migrations(ctx, store.DB); err != nil {
		return false, ""
	}
	autoOn, _ := store.IsAutomationEnabled(ctx, false)
	if !autoOn {
		return false, ""
	}

	var (
		targetPrice  float64
		upstreamCost float64
		minProfit    float64
	)
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(auto_reprice_cny, 0), COALESCE(upstream_cost_cny, 0), COALESCE(min_profit_cny, 0)
		FROM products WHERE id = ?
	`, *ord.ProductID).Scan(&targetPrice, &upstreamCost, &minProfit)
	if err != nil || targetPrice <= 0 {
		return false, ""
	}
	if math.Abs(ord.Amount-targetPrice) < 0.01 {
		return false, ""
	}

	runKey := fmt.Sprintf("unpaid_reprice:%d:%s", accountDBID, ord.OrderNo)
	// Fail-closed profit floor check before mutating price.
	costRef := upstreamCost
	if costRef <= 0 && ord.ID > 0 {
		var ordCost float64
		_ = store.Reader().QueryRowContext(ctx, `SELECT COALESCE(cost_cny, 0) FROM orders WHERE id = ?`, ord.ID).Scan(&ordCost)
		if ordCost > 0 {
			costRef = ordCost
		}
	}
	if costRef > 0 {
		floor := ProfitFloor(costRef, minProfit)
		if floor > 0 && targetPrice < floor-1e-6 {
			msg := fmt.Sprintf("自动改价 ¥%.2f 低于保底线 ¥%.2f，已拦截", targetPrice, floor)
			_ = store.RecordAutomationRun(ctx, db.AutomationRun{
				RunKey:      runKey,
				TaskType:    "unpaid_reprice",
				AccountID:   accountDBID,
				TargetID:    ord.OrderNo,
				TargetTitle: ord.ItemTitle,
				Status:      "failed",
				Message:     msg,
			})
			return false, msg
		}
	}

	claimed, cErr := store.ClaimAutomationRun(ctx, db.AutomationRun{
		RunKey:      runKey,
		TaskType:    "unpaid_reprice",
		AccountID:   accountDBID,
		TargetID:    ord.OrderNo,
		TargetTitle: ord.ItemTitle,
		Status:      "claimed",
		Message:     fmt.Sprintf("准备自动改价至 ¥%.2f", targetPrice),
	})
	if cErr != nil || !claimed {
		return false, ""
	}

	if guard != nil {
		if rlErr := guard.EnforceAccountRateLimit(ctx, accountDBID, 2*time.Second); rlErr != nil {
			store.ReleaseAutomationRunClaim(ctx, runKey)
			return false, rlErr.Error()
		}
	}

	start := time.Now()
	res := AdjustOrderPrice(ctx, cookie, ord.OrderNo, targetPrice, 0, opts)
	durMs := time.Since(start).Milliseconds()
	if res == nil || !res.Success {
		errMsg := "改价失败"
		if res != nil && res.Message != "" {
			errMsg = res.Message
		}
		if res != nil && res.Raw != nil && (res.Raw.SessionExpired || res.Raw.RGV587 || res.Raw.RiskBlocked) {
			store.ReleaseAutomationRunClaim(ctx, runKey)
		} else {
			_ = store.RecordAutomationRun(ctx, db.AutomationRun{
				RunKey:      runKey,
				TaskType:    "unpaid_reprice",
				AccountID:   accountDBID,
				TargetID:    ord.OrderNo,
				TargetTitle: ord.ItemTitle,
				Status:      "failed",
				Message:     errMsg,
				DurationMs:  durMs,
			})
		}
		return false, errMsg
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	_, _ = store.DB.ExecContext(ctx, `UPDATE orders SET amount = ?, updated_at = ? WHERE id = ?`, targetPrice, nowStr, ord.ID)
	_ = store.AppendOrderLog(ctx, db.OrderOperationLog{
		OrderID:    ord.ID,
		OrderNo:    ord.OrderNo,
		EventType:  "PRICE_ADJUSTED",
		Stage:      "pre_pay",
		Actor:      "auto_reprice",
		Status:     "ok",
		DurationMs: durMs,
		Summary:    fmt.Sprintf("待付款订单已自动改价：¥%.2f → ¥%.2f", ord.Amount, targetPrice),
	})
	_ = store.RecordAutomationRun(ctx, db.AutomationRun{
		RunKey:      runKey,
		TaskType:    "unpaid_reprice",
		AccountID:   accountDBID,
		TargetID:    ord.OrderNo,
		TargetTitle: ord.ItemTitle,
		Status:      "success",
		Message:     fmt.Sprintf("¥%.2f → ¥%.2f", ord.Amount, targetPrice),
		DurationMs:  durMs,
	})
	return true, res.Message
}
