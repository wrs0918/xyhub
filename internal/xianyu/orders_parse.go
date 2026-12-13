package xianyu

import (
	"encoding/json"
	"github.com/wrs0918/xyhub/internal/db"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OrderNode represents a normalized Xianyu order from merchant.sold.get or order.detail.
type OrderNode struct {
	OrderNo        string  `json:"order_no"`
	BuyerID        string  `json:"buyer_id"`
	BuyerNick      string  `json:"buyer_nick"`
	ConversationID string  `json:"conversation_id"`
	ItemID         string  `json:"item_id"`
	ItemTitle      string  `json:"item_title"`
	ItemImage      string  `json:"item_image"`
	SKUSpec        string  `json:"sku_spec"`
	AmountCNY      float64 `json:"amount_cny"`
	Quantity       int     `json:"quantity"`
	StatusText     string  `json:"status_text"`
	CanShip        bool    `json:"can_ship"`
	IsCompleted    bool    `json:"is_completed"`
	IsSeller       bool    `json:"is_seller"`
	CreateTime     string  `json:"create_time"`
	PaidTime       string  `json:"paid_time"`
	ShippedTime    string  `json:"shipped_time"`
	CompletedTime  string  `json:"completed_time"`
	ClosedTime     string  `json:"closed_time"`
	RefundTime     string  `json:"refund_time"`
}

// OrderDetailResult is returned by FetchOrderDetail.
type OrderDetailResult struct {
	Success bool `json:"success"`
	OrderNode
	Message string      `json:"message"`
	Raw     *MTOPResult `json:"-"`
}

// MerchantSoldPageResult is returned by FetchMerchantSoldPage.
type MerchantSoldPageResult struct {
	Success        bool        `json:"success"`
	Orders         []OrderNode `json:"orders"`
	HasMore        bool        `json:"has_more"`
	TotalCount     int         `json:"total_count"`
	RiskControl    bool        `json:"risk_control"`
	RGV587         bool        `json:"rgv587"`
	SessionExpired bool        `json:"session_expired"`
	Message        string      `json:"message"`
	Raw            *MTOPResult `json:"-"`
}

// HydrateOrdersResult is returned by HydrateOrdersByIDs.
type HydrateOrdersResult struct {
	Success         bool        `json:"success"`
	Orders          []OrderNode `json:"orders"`
	HydratedNos     []string    `json:"hydrated_nos"`
	SkippedBuyerNos []string    `json:"skipped_buyer_nos"`
	RiskControl     bool        `json:"risk_control"`
	RGV587          bool        `json:"rgv587"`
	SessionExpired  bool        `json:"session_expired"`
	Message         string      `json:"message"`
}

// OrderActionResult is returned by ConfirmVirtualShipment and RateOrder.
type OrderActionResult struct {
	Success bool        `json:"success"`
	Message string      `json:"message"`
	Raw     *MTOPResult `json:"-"`
}

// ClassifyOrderStatusBucket normalizes raw English or Chinese order status tokens into one of:
// "pending_pay", "paid", "shipped", "pending_rate", "completed", "refunding", "refunded", "closed", or "".
func ClassifyOrderStatusBucket(raw string) string {
	st := strings.ToLower(strings.TrimSpace(raw))
	switch st {
	case "pending_pay", "pending_payment", "unpaid", "not_pay", "待付款", "未付款", "等待买家付款":
		return "pending_pay"
	case "paid", "pending_ship", "wait_ship", "to_ship", "wait_seller_send", "wait_seller_send_goods", "not_ship", "待发货", "已付款", "买家已付款", "等待卖家发货":
		return "paid"
	case "shipped", "delivered", "已发货", "待收货", "卖家已发货", "等待买家确认收货":
		return "shipped"
	case "pending_rate", "wait_rate", "to_rate", "not_rate", "待评价":
		return "pending_rate"
	case "completed", "success", "finished", "trade_success", "trade_finished", "done", "已完成", "交易成功", "买家已确认收货":
		return "completed"
	case "refunded", "已退款", "退款成功":
		return "refunded"
	case "refund", "refunding", "dispute", "after_sale", "aftersale", "退款中", "退货中", "售后中", "待卖家处理", "买家申请退款":
		return "refunding"
	case "closed", "cancelled", "canceled", "trade_closed", "timeout", "已关闭", "交易关闭":
		return "closed"
	default:
		return ""
	}
}

// IsTerminalClosedOrRefundedOrderStatus reports whether the status represents a permanently closed or refunded order.
func IsTerminalClosedOrRefundedOrderStatus(raw string) bool {
	b := ClassifyOrderStatusBucket(raw)
	return b == "closed" || b == "refunded"
}

// IsActiveRefundDisputeOrderStatus reports whether the status represents an in-progress refund or after-sale dispute.
func IsActiveRefundDisputeOrderStatus(raw string) bool {
	return ClassifyOrderStatusBucket(raw) == "refunding"
}

// IsPaidPendingShipOrderStatus reports whether the status represents a paid order awaiting shipment.
func IsPaidPendingShipOrderStatus(raw string) bool {
	return ClassifyOrderStatusBucket(raw) == "paid"
}

// ShouldTriggerAutoFulfill enforces the history sync redline:
// Orders imported via history sync (IsHistory=true or Source="history") MUST NEVER trigger auto-fulfillment.
func ShouldTriggerAutoFulfill(order *db.Order) bool {
	if order == nil {
		return false
	}
	if order.IsHistory {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(order.Source), "history") {
		return false
	}
	return IsPaidPendingShipOrderStatus(order.Status)
}

// NormalizeOrderNode extracts normalized order fields from MTOP order.detail or merchant.sold.get data.
// Ignores future uncompleted stepper nodes (`completed: false`) and marks `IsSeller: false` for buyer orders.
func NormalizeOrderNode(data map[string]any, fallbackOrderNo string) OrderNode {
	if data == nil {
		data = map[string]any{}
	}
	commonData := asMap(data["commonData"])
	commonInfo := asMap(data["commonInfo"])
	itemVO := asMap(data["itemVO"])
	itemInfo := asMap(data["itemInfo"])
	buyerVO := asMap(data["buyerInfoVO"])
	buyerInfo := asMap(data["buyerInfo"])
	priceVO := asMap(data["priceVO"])
	utArgs := asMap(data["utArgs"])

	walkTarget := any(data)
	if comp, ok := data["components"]; ok {
		walkTarget = comp
	}
	walked := walkOrderComponents(walkTarget)

	orderNo := firstNonEmpty(
		mapStr(commonData, "orderId"),
		asString(data["orderId"]),
		asString(data["bizOrderId"]),
		asString(data["tid"]),
		mapStr(utArgs, "orderId"),
		asString(data["id"]),
		fallbackOrderNo,
	)
	buyerID := firstNonEmpty(
		mapStr(buyerVO, "buyerId"),
		asString(data["peerUserId"]),
		asString(data["buyerId"]),
		asString(data["buyerUserId"]),
		mapStr(utArgs, "peerUserId"),
		mapStr(utArgs, "buyerId"),
		mapStr(buyerInfo, "userId"),
		walked.buyerID,
	)
	buyerNick := firstNonEmpty(
		mapStr(buyerVO, "userNick"),
		mapStr(buyerVO, "buyerNick"),
		mapStr(buyerInfo, "userNick"),
		mapStr(buyerInfo, "nick"),
		asString(data["buyerNick"]),
		mapStr(utArgs, "peerUserNick"),
		walked.buyerNick,
	)
	convID := strings.SplitN(firstNonEmpty(
		mapStr(commonData, "sessionId"),
		asString(data["sessionId"]),
		asString(data["cid"]),
		asString(data["chatId"]),
		mapStr(utArgs, "sessionId"),
		walked.conversationID,
	), "@", 2)[0]
	itemID := firstNonEmpty(
		mapStr(commonData, "itemId"),
		asString(data["itemId"]),
		mapStr(utArgs, "itemId"),
		mapStr(itemInfo, "itemId"),
		mapStr(itemInfo, "id"),
		walked.itemID,
	)
	itemTitle := firstNonEmpty(
		mapStr(itemVO, "title"),
		asString(data["itemTitle"]),
		mapStr(itemInfo, "title"),
		walked.itemTitle,
	)
	itemImage := firstNonEmpty(
		mapStr(itemVO, "itemPicUrl"),
		mapStr(itemVO, "picUrl"),
		mapStr(itemInfo, "itemMainPictCdnUrl"),
		mapStr(itemInfo, "picUrl"),
		walked.itemImage,
	)
	skuSpec := firstNonEmpty(
		extractSKUSpecFromMap(itemVO),
		extractSKUSpecFromMap(itemInfo),
		extractSKUSpecFromMap(commonData),
		extractSKUSpecFromMap(commonInfo),
		extractSKUSpecFromMap(utArgs),
		extractSKUSpecFromMap(data),
		walked.skuSpec,
	)

	amountCNY := firstPositiveMoney(
		parseMoney(priceVO["totalPrice"], false),
		parseMoney(priceVO["actualPayFee"], false),
		parseMoney(priceVO["auctionPrice"], false),
		parseMoney(data["amount"], false),
		parseMoney(data["actualPayFee"], false),
		parseMoney(data["actualPayFeeInCent"], true),
		parseMoney(data["price"], false),
		parseMoney(itemInfo["price"], false),
		walked.amountCNY,
	)
	qty := parseOrderQuantity(
		priceVO["buyNum"],
		priceVO["buyAmount"],
		priceVO["quantity"],
		priceVO["amountCount"],
		itemVO["buyAmount"],
		itemVO["quantity"],
		itemVO["buyNum"],
		itemVO["amountCount"],
		itemInfo["buyAmount"],
		itemInfo["quantity"],
		itemInfo["buyNum"],
		itemInfo["amountCount"],
		commonData["buyAmount"],
		commonData["quantity"],
		commonData["amountCount"],
		data["buyAmount"],
		data["quantity"],
		data["buyNum"],
		data["amountCount"],
	)
	if qty <= 0 {
		qty = walked.quantity
	}
	if qty <= 0 {
		qty = 1
	}

	rawStatusField := strings.TrimSpace(asString(data["status"]))
	nonNumericStatus := ""
	if rawStatusField != "" && !isSignedDigits(rawStatusField) {
		nonNumericStatus = rawStatusField
	}
	explicitStatus := firstNonEmpty(
		mapStr(commonData, "orderStatus"),
		mapStr(commonData, "orderStatusText"),
		asString(data["statusText"]),
		asString(data["orderStatusText"]),
		mapStr(utArgs, "orderMainTitle"),
		mapStr(utArgs, "orderStatusName"),
		mapStr(utArgs, "OrderStatusName"),
		walked.primaryStatus,
		nonNumericStatus,
	)

	inRefund := asBool(commonData["inRefund"]) || asBool(data["inRefund"])
	var statusParts []string
	if explicitStatus != "" {
		statusParts = append(statusParts, explicitStatus)
	}
	if utStatus := firstNonEmpty(mapStr(utArgs, "orderStatusName"), mapStr(utArgs, "OrderStatusName")); utStatus != "" {
		statusParts = append(statusParts, utStatus)
	}
	if inRefund {
		statusParts = append(statusParts, "退款中")
	}
	statusParts = append(statusParts, walked.titles...)

	combinedTitles := strings.TrimSpace(strings.Join(statusParts, " "))
	statusText := explicitStatus
	if statusText == "" && len(walked.titles) > 0 {
		statusText = walked.titles[0]
	}
	if containsAny(statusText, []string{"已关闭", "交易关闭", "TRADE_CLOSED"}) {
		if inRefund || containsAny(combinedTitles, []string{"退款", "退货", "REFUND"}) {
			statusText = "已退款"
		}
	} else if inRefund && !strings.Contains(statusText, "退款") {
		statusText = "退款中"
	}
	if itemTitle == "" && len(walked.titles) > 1 {
		for _, cand := range walked.titles {
			if cand != statusText {
				itemTitle = cand
				break
			}
		}
	}

	isSeller := true
	if v, ok := data["seller"]; ok && v == false {
		isSeller = false
	}
	if v, ok := commonData["seller"]; ok && v == false {
		isSeller = false
	}
	if strings.EqualFold(mapStr(utArgs, "seller"), "false") {
		isSeller = false
	}

	canShip, isCompleted := evaluateOrderFlags(combinedTitles)
	if !isSeller {
		canShip = false
	}

	return OrderNode{
		OrderNo:        orderNo,
		BuyerID:        buyerID,
		BuyerNick:      buyerNick,
		ConversationID: convID,
		ItemID:         itemID,
		ItemTitle:      itemTitle,
		ItemImage:      itemImage,
		SKUSpec:        skuSpec,
		AmountCNY:      amountCNY,
		Quantity:       qty,
		StatusText:     firstNonEmpty(statusText, combinedTitles),
		CanShip:        canShip,
		IsCompleted:    isCompleted,
		IsSeller:       isSeller,
		CreateTime:     normalizeOrderTimestamp(firstNonEmpty(mapStr(commonData, "createTime"), mapStr(commonInfo, "createTime"), walked.createTime)),
		PaidTime:       normalizeOrderTimestamp(firstNonEmpty(mapStr(commonData, "paySuccessTime"), walked.paidTime)),
		ShippedTime:    normalizeOrderTimestamp(firstNonEmpty(mapStr(commonData, "consignTime"), walked.shippedTime)),
		CompletedTime:  normalizeOrderTimestamp(firstNonEmpty(mapStr(commonData, "finishTime"), mapStr(commonData, "endTime"), walked.completedTime)),
		ClosedTime:     normalizeOrderTimestamp(firstNonEmpty(mapStr(commonData, "closeTime"), walked.closedTime)),
		RefundTime:     normalizeOrderTimestamp(firstNonEmpty(mapStr(commonData, "refundTime"), walked.refundTime)),
	}
}

// --- internal helpers ---

type walkedOrder struct {
	primaryStatus  string
	titles         []string
	itemID         string
	itemTitle      string
	itemImage      string
	skuSpec        string
	buyerID        string
	buyerNick      string
	conversationID string
	amountCNY      float64
	quantity       int
	createTime     string
	paidTime       string
	shippedTime    string
	completedTime  string
	closedTime     string
	refundTime     string
}

func walkOrderComponents(root any) walkedOrder {
	var acc walkedOrder
	var visit func(any)
	visit = func(node any) {
		switch x := node.(type) {
		case map[string]any:
			// CRITICAL: Skip uncompleted future timeline stepper nodes
			if v, ok := x["completed"]; ok && v == false {
				return
			}
			renderType := strings.TrimSpace(asString(x["render"]))
			if renderType == "userGuideVO" || renderType == "bannerVO" {
				return
			}
			if statusInfo := asMap(x["orderStatusInfo"]); statusInfo != nil {
				if st := mapStr(statusInfo, "title"); st != "" {
					if acc.primaryStatus == "" {
						acc.primaryStatus = st
					}
					acc.titles = append(acc.titles, st)
				}
				for _, subKey := range []string{"subTitle", "desc", "subStatus", "description"} {
					if sub := mapStr(statusInfo, subKey); sub != "" && strings.Contains(sub, "退款") {
						acc.titles = append(acc.titles, sub)
					}
				}
			}
			for _, rawStep := range asSlice(x["orderStatusNodeList"]) {
				step := asMap(rawStep)
				if step == nil || step["completed"] != true {
					continue
				}
				sTitle := mapStr(step, "title")
				sTime := mapStr(step, "time")
				if sTime == "" {
					continue
				}
				switch {
				case (strings.Contains(sTitle, "拍下") || strings.Contains(sTitle, "创建")) && acc.createTime == "":
					acc.createTime = sTime
				case strings.Contains(sTitle, "付款") && acc.paidTime == "":
					acc.paidTime = sTime
				case strings.Contains(sTitle, "发货") && acc.shippedTime == "":
					acc.shippedTime = sTime
				case (strings.Contains(sTitle, "交易成功") || strings.Contains(sTitle, "确认收货") || strings.Contains(sTitle, "完成")) && acc.completedTime == "":
					acc.completedTime = sTime
				case (strings.Contains(sTitle, "关闭") || strings.Contains(sTitle, "取消")) && acc.closedTime == "":
					acc.closedTime = sTime
				case strings.Contains(sTitle, "退款") && acc.refundTime == "":
					acc.refundTime = sTime
				}
			}
			nestedItem := asMap(x["itemInfo"])
			if nestedItem == nil {
				nestedItem = asMap(x["itemVO"])
			}
			if nestedItem != nil {
				if t := mapStr(nestedItem, "title"); t != "" && acc.itemTitle == "" {
					acc.itemTitle = t
				}
				if acc.itemImage == "" {
					acc.itemImage = firstNonEmpty(
						mapStr(nestedItem, "itemMainPictCdnUrl"),
						mapStr(nestedItem, "itemPicUrl"),
						mapStr(nestedItem, "picUrl"),
					)
				}
				if acc.amountCNY <= 0 {
					acc.amountCNY = parseMoney(nestedItem["price"], false)
				}
				if acc.skuSpec == "" {
					acc.skuSpec = extractSKUSpecFromMap(nestedItem)
				}
				if acc.quantity <= 0 {
					if q := parseOrderQuantity(nestedItem["buyAmount"], nestedItem["quantity"], nestedItem["buyNum"], nestedItem["amountCount"]); q > 0 {
						acc.quantity = q
					}
				}
				if acc.itemID == "" {
					acc.itemID = extractItemIDFromJumpURL(mapStr(nestedItem, "jumpUrl"))
				}
			}
			for _, rawRow := range asSlice(x["orderInfoList"]) {
				row := asMap(rawRow)
				if row == nil {
					continue
				}
				label := mapStr(row, "title")
				val := mapStr(row, "value")
				if val == "" {
					continue
				}
				switch label {
				case "创建时间", "下单时间":
					if acc.createTime == "" {
						acc.createTime = val
					}
				case "付款时间":
					if acc.paidTime == "" {
						acc.paidTime = val
					}
				case "发货时间":
					if acc.shippedTime == "" {
						acc.shippedTime = val
					}
				case "成交时间", "确认时间", "完成时间":
					if acc.completedTime == "" {
						acc.completedTime = val
					}
				case "关闭时间":
					if acc.closedTime == "" {
						acc.closedTime = val
					}
				case "退款时间":
					if acc.refundTime == "" {
						acc.refundTime = val
					}
				case "实付款", "总价":
					if acc.amountCNY <= 0 {
						acc.amountCNY = parseMoney(val, false)
					}
				case "商品规格", "规格", "款式", "套餐", "属性":
					if acc.skuSpec == "" {
						acc.skuSpec = strings.TrimSpace(val)
					}
				case "数量", "购买数量":
					if acc.quantity <= 0 {
						if q := parseOrderQuantity(val); q > 0 {
							acc.quantity = q
						}
					}
				}
			}
			for k, v := range x {
				if k == "orderInfoList" || k == "orderStatusNodeList" || k == "appBarVO" || k == "bottomBarVO" {
					continue
				}
				kl := strings.ToLower(k)
				if kl == "title" || kl == "statustext" || kl == "orderstatustext" || kl == "headtitle" || kl == "maintitle" {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" && strings.TrimSpace(s) != acc.itemTitle {
						acc.titles = append(acc.titles, strings.TrimSpace(s))
					}
				}
				switch kl {
				case "itemid", "item_id", "idleitemid":
					if acc.itemID == "" {
						acc.itemID = strings.TrimSpace(asString(v))
					}
				case "itemtitle", "goodstitle":
					if acc.itemTitle == "" {
						acc.itemTitle = strings.TrimSpace(asString(v))
					}
				case "itemmainpictcdnurl", "itempicurl":
					if acc.itemImage == "" {
						acc.itemImage = strings.TrimSpace(asString(v))
					}
				case "peeruserid", "buyerid", "buyeruserid":
					if acc.buyerID == "" {
						acc.buyerID = strings.TrimSpace(asString(v))
					}
				case "peerusernick", "buyernick":
					if acc.buyerNick == "" {
						acc.buyerNick = strings.TrimSpace(asString(v))
					}
				case "sessionid", "cid", "chatid":
					if acc.conversationID == "" {
						acc.conversationID = strings.SplitN(strings.TrimSpace(asString(v)), "@", 2)[0]
					}
				case "actualpayfeeincent", "payfeeincent", "totalfeeincent", "priceincent":
					if acc.amountCNY <= 0 {
						acc.amountCNY = parseMoney(v, true)
					}
				case "actualpayfee", "payfee", "amount", "totalprice", "price":
					if acc.amountCNY <= 0 {
						acc.amountCNY = parseMoney(v, false)
					}
				case "buyamount", "buynum", "quantity", "amountcount", "itemcount":
					if acc.quantity <= 0 {
						if q := parseOrderQuantity(v); q > 0 {
							acc.quantity = q
						}
					}
				case "skutext", "skudesc", "skuprops", "propertyvalue", "skuname", "skuspec", "spectext", "skupropertylist":
					if acc.skuSpec == "" {
						acc.skuSpec = extractSKUSpecValue(v)
					}
				}
				visit(v)
			}
		case []any:
			for _, item := range x {
				visit(item)
			}
		}
	}
	visit(root)
	return acc
}

func evaluateOrderFlags(statusText string) (canShip, isCompleted bool) {
	hasBlocked := containsAny(statusText, shipBlockedMarkers)
	canShip = !hasBlocked && containsAny(statusText, shipAllowedMarkers)
	badForComplete := []string{"已关闭", "交易关闭", "TRADE_CLOSED", "已退款", "退款中", "REFUND"}
	isCompleted = containsAny(statusText, completedMarkers) && !containsAny(statusText, badForComplete)
	return canShip, isCompleted
}

func extractRawOrderEntries(dataNode map[string]any) []any {
	if dataNode == nil {
		return nil
	}
	if mod := asMap(dataNode["module"]); mod != nil {
		if items := asSlice(mod["items"]); len(items) > 0 {
			return items
		}
	}
	for _, k := range []string{"items", "orderList", "cardList", "dataList"} {
		if s := asSlice(dataNode[k]); len(s) > 0 {
			return s
		}
	}
	return nil
}

func mergeOrderNodes(base, extra OrderNode) OrderNode {
	m := base
	if m.BuyerID == "" {
		m.BuyerID = extra.BuyerID
	}
	if m.BuyerNick == "" {
		m.BuyerNick = extra.BuyerNick
	}
	if m.ConversationID == "" {
		m.ConversationID = extra.ConversationID
	}
	if m.ItemID == "" {
		m.ItemID = extra.ItemID
	}
	if m.ItemTitle == "" {
		m.ItemTitle = extra.ItemTitle
	}
	if m.ItemImage == "" {
		m.ItemImage = extra.ItemImage
	}
	if m.SKUSpec == "" {
		m.SKUSpec = extra.SKUSpec
	}
	if m.CreateTime == "" {
		m.CreateTime = extra.CreateTime
	}
	if m.PaidTime == "" {
		m.PaidTime = extra.PaidTime
	}
	if m.ShippedTime == "" {
		m.ShippedTime = extra.ShippedTime
	}
	if m.CompletedTime == "" {
		m.CompletedTime = extra.CompletedTime
	}
	if m.ClosedTime == "" {
		m.ClosedTime = extra.ClosedTime
	}
	if m.RefundTime == "" {
		m.RefundTime = extra.RefundTime
	}
	if m.AmountCNY <= 0 && extra.AmountCNY > 0 {
		m.AmountCNY = extra.AmountCNY
	}
	if extra.Quantity > m.Quantity {
		m.Quantity = extra.Quantity
	}
	if !extra.IsSeller {
		m.IsSeller = false
		m.CanShip = false
	} else if extra.StatusText != "" {
		m.StatusText = extra.StatusText
		m.CanShip = extra.CanShip
		m.IsCompleted = extra.IsCompleted
	}
	return m
}

func mapOrderStatusText(n OrderNode) string {
	st := n.StatusText
	switch {
	case containsAny(st, []string{"退款成功", "已退款", "钱款已原路退返"}):
		return "refunded"
	case containsAny(st, []string{"退款中", "退货中", "待卖家处理", "买家申请退款"}):
		return "refunding"
	case containsAny(st, []string{"退款", "退货", "REFUND"}):
		return "refunded"
	case containsAny(st, []string{"已关闭", "交易关闭", "TRADE_CLOSED"}):
		if strings.TrimSpace(n.RefundTime) != "" {
			return "refunded"
		}
		return "closed"
	case n.IsCompleted:
		return "completed"
	case containsAny(st, []string{"已发货", "待收货", "SHIPPED", "等待买家确认收货"}):
		return "shipped"
	case n.CanShip:
		return "paid"
	case containsAny(st, []string{"等待买家付款", "待付款", "未付款", "NOT_PAY"}):
		return "pending_pay"
	default:
		return "pending_pay"
	}
}

func parseMoney(v any, inCent bool) float64 {
	amt, ok := parseEventAmount(v, inCent)
	if !ok {
		return 0
	}
	return math.Round(amt*100) / 100
}

func firstPositiveMoney(vals ...float64) float64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func extractItemIDFromJumpURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	q := u.Query()
	for _, k := range []string{"itemId", "id", "item_id", "idleItemId"} {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

func isSignedDigits(s string) bool {
	s = strings.TrimPrefix(s, "-")
	return isAllDigits(s)
}

var shanghaiCST = time.FixedZone("CST", 8*3600)

// ParseOrderTime tries parsing common Xianyu order timestamp strings into UTC *time.Time.
// Bare Goofish timestamps without an explicit timezone (e.g. "2006-01-02 15:04:05") are
// ALWAYS interpreted in Asia/Shanghai (UTC+8) and converted to UTC — never treated as UTC.
func ParseOrderTime(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}

	// 1. Explicit timezone formats first (RFC3339 / RFC3339Nano / offset-qualified strings).
	explicitTZLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999-07:00",
		"2006-01-02 15:04:05.999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02T15:04:05.999999+00:00",
		"2006-01-02 15:04:05.999999+00:00",
	}
	for _, layout := range explicitTZLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			utc := t.UTC()
			return &utc
		}
	}

	// 2. Bare Goofish CST (Asia/Shanghai, UTC+8) timestamps.
	cstLayouts := []string{
		"2006-01-02 15:04:05.999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999",
		"2006-01-02T15:04:05",
		"2006/01/02 15:04:05",
	}
	for _, layout := range cstLayouts {
		if t, err := time.ParseInLocation(layout, s, shanghaiCST); err == nil {
			utc := t.UTC()
			return &utc
		}
	}

	// 3. Fallback to generic UTC parser for any other formats.
	if t, err := db.ParseUTCTime(s); err == nil {
		utc := t.UTC()
		return &utc
	}
	return nil
}

func normalizeOrderTimestamp(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if t := ParseOrderTime(s); t != nil {
		return t.UTC().Format(time.RFC3339)
	}
	return s
}

func parseOrderQuantity(vals ...any) int {
	for _, v := range vals {
		if v == nil {
			continue
		}
		if q := asInt(v); q > 0 {
			return q
		}
		if s, ok := v.(string); ok {
			cleaned := strings.TrimSpace(s)
			cleaned = strings.TrimLeft(cleaned, "xX×* ")
			cleaned = strings.TrimRight(cleaned, "件个份条张 ")
			if n, err := strconv.Atoi(strings.TrimSpace(cleaned)); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func extractSKUSpecFromMap(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	for _, key := range []string{
		"skuText", "skuDesc", "skuSpec", "sku_spec", "specText",
		"skuName", "propertyValue", "skuProps", "skuPropertyList", "skuInfo",
	} {
		if raw, exists := m[key]; exists && raw != nil {
			if s := extractSKUSpecValue(raw); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractSKUSpecValue(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "" || s == "{}" || s == "[]" || strings.EqualFold(s, "null") {
			return ""
		}
		if (strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]")) || (strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")) {
			var decoded any
			dec := json.NewDecoder(strings.NewReader(s))
			dec.UseNumber()
			if err := dec.Decode(&decoded); err == nil && decoded != nil {
				if inner := extractSKUSpecValue(decoded); inner != "" {
					return inner
				}
			}
		}
		return s
	case []any:
		var parts []string
		for _, elem := range x {
			if p := extractSKUSpecValue(elem); p != "" {
				parts = append(parts, p)
			}
		}
		return strings.Join(parts, " / ")
	case map[string]any:
		for _, directKey := range []string{"skuText", "skuDesc", "specText", "fullText"} {
			if ds := strings.TrimSpace(asString(x[directKey])); ds != "" {
				return ds
			}
		}
		propName := firstNonEmpty(mapStr(x, "propName"), mapStr(x, "propertyName"), mapStr(x, "name"), mapStr(x, "label"))
		propVal := firstNonEmpty(mapStr(x, "valueName"), mapStr(x, "propertyValue"), mapStr(x, "propValue"), mapStr(x, "value"), mapStr(x, "text"), mapStr(x, "desc"))
		if propVal != "" {
			if propName != "" && !strings.Contains(propVal, propName) {
				return propName + ": " + propVal
			}
			return propVal
		}
		if list, ok := x["props"]; ok {
			return extractSKUSpecValue(list)
		}
		if list, ok := x["properties"]; ok {
			return extractSKUSpecValue(list)
		}
	}
	return ""
}
