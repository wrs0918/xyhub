package xianyu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

const (
	OrderDetailAPI          = "mtop.idle.web.trade.order.detail"
	OrderListAPI            = "mtop.taobao.idle.trade.merchant.sold.get"
	ConsignDummyAPI         = "mtop.taobao.idle.logistic.consign.dummy"
	MerchantConsignDummyAPI = "mtop.taobao.idle.logistics.merchant.consign.dummy"
	RatePublishAPI          = "mtop.taobao.idle.merchant.rate.create"
	PersonalRateAPI         = "mtop.taobao.idle.rate.create"
)

var (
	shipAllowedMarkers = []string{
		"等待卖家发货", "买家已付款", "已付款", "待发货", "NOT_SHIP", "WAIT_SELLER_SEND_GOODS",
	}
	shipBlockedMarkers = []string{
		"已关闭", "交易关闭", "TRADE_CLOSED", "退款中", "已退款", "退货", "REFUND",
		"等待买家付款", "待付款", "未付款", "NOT_PAY",
		"卖家已发货", "已发货", "待收货", "SHIPPED", "等待买家确认收货",
		"交易成功", "TRADE_SUCCESS", "TRADE_FINISHED",
	}
	completedMarkers = []string{
		"交易成功", "已完成", "买家已确认收货", "TRADE_SUCCESS", "TRADE_FINISHED",
	}
	orderIDPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:bizOrderId|orderId|tradeId|tid)[=":\s]+(\d{10,25})`),
		regexp.MustCompile(`order_detail\?(?:[^"'&\s]*&)*id=(\d{10,25})`),
	}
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
	if inRefund && !strings.Contains(statusText, "退款") {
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

// FetchOrderDetail queries mtop.idle.web.trade.order.detail with tid=orderNo.
func FetchOrderDetail(ctx context.Context, cookie, orderNo string, opts *MTOPOptions) *OrderDetailResult {
	clean := strings.TrimSpace(orderNo)
	if clean == "" {
		return &OrderDetailResult{Success: false, Message: "订单号不能为空"}
	}
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	res := MTOPCall(ctx, cookie, OrderDetailAPI, map[string]any{"tid": clean}, o)
	if !res.Success {
		return &OrderDetailResult{
			Success:   false,
			OrderNode: OrderNode{OrderNo: clean, Quantity: 1},
			Message:   firstNonEmpty(res.Error, "订单详情查询失败"),
			Raw:       res,
		}
	}
	parsed := NormalizeOrderNode(res.InnerData(), clean)
	return &OrderDetailResult{
		Success:   true,
		OrderNode: parsed,
		Message:   "ok",
		Raw:       res,
	}
}

// CheckCanShip verifies on platform MTOP that an order is genuinely paid and pending shipment.
func CheckCanShip(ctx context.Context, cookie, orderNo string, opts *MTOPOptions) (bool, string) {
	det := FetchOrderDetail(ctx, cookie, orderNo, opts)
	if !det.Success {
		return false, firstNonEmpty(det.Message, "订单查询失败")
	}
	if det.CanShip {
		return true, firstNonEmpty(det.StatusText, "等待卖家发货")
	}
	return false, fmt.Sprintf("平台订单不是已付款待发货状态（当前：%s）", firstNonEmpty(det.StatusText, "未知状态"))
}

// FetchMerchantSoldPage fetches one page (or explicit comma-separated orderIds batch) from
// mtop.taobao.idle.trade.merchant.sold.get v1.0, filtering out seller:false buyer orders.
func FetchMerchantSoldPage(ctx context.Context, cookie, queryCode string, page, pageSize int, orderIDs []string, opts *MTOPOptions) *MerchantSoldPageResult {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 50 {
		pageSize = 50
	}
	if queryCode == "" {
		queryCode = "ALL"
	}
	payload := map[string]any{
		"queryCode":        queryCode,
		"pageNumber":       page,
		"currentPage":      page,
		"rowsPerPage":      pageSize,
		"pageSize":         pageSize,
		"orderSearchParam": "{}",
	}
	if len(orderIDs) > 0 {
		var clean []string
		for _, id := range orderIDs {
			if s := strings.TrimSpace(id); s != "" {
				clean = append(clean, s)
			}
		}
		if len(clean) > 0 {
			payload["orderIds"] = strings.Join(clean, ",")
			payload["rowsPerPage"] = len(clean)
		} else {
			payload["orderIds"] = ""
			payload["tabCode"] = strings.ToLower(queryCode)
		}
	} else {
		payload["orderIds"] = ""
		payload["tabCode"] = strings.ToLower(queryCode)
	}

	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	if strings.TrimSpace(o.Origin) == "" {
		o.Origin = "https://seller.goofish.com"
	}
	if strings.TrimSpace(o.Referer) == "" {
		o.Referer = "https://seller.goofish.com/"
	}
	extraParams := make(map[string]string, len(o.ExtraParams)+2)
	for k, v := range o.ExtraParams {
		extraParams[k] = v
	}
	if _, ok := extraParams["valueType"]; !ok {
		extraParams["valueType"] = "string"
	}
	if _, ok := extraParams["spm_cnt"]; !ok {
		extraParams["spm_cnt"] = "a21107h.42826273.0.0"
	}
	o.ExtraParams = extraParams
	res := MTOPCall(ctx, cookie, OrderListAPI, payload, o)
	isRisk := res.RGV587 || res.RiskBlocked || res.RiskControl
	if !res.Success {
		return &MerchantSoldPageResult{
			Success:        false,
			RiskControl:    isRisk,
			RGV587:         res.RGV587,
			SessionExpired: res.SessionExpired,
			Message:        firstNonEmpty(res.Error, "查询卖家订单列表失败"),
			Raw:            res,
		}
	}

	dnode := res.InnerData()
	modNode := asMap(dnode["module"])
	if modNode == nil {
		modNode = dnode
	}
	rawEntries := extractRawOrderEntries(dnode)
	var orders []OrderNode
	seen := make(map[string]bool)
	for _, entry := range rawEntries {
		em := asMap(entry)
		if em == nil {
			continue
		}
		card := asMap(em["cardData"])
		if card == nil {
			card = em
		}
		parsed := NormalizeOrderNode(card, "")
		if !parsed.IsSeller {
			continue
		}
		if parsed.OrderNo != "" && !seen[parsed.OrderNo] {
			seen[parsed.OrderNo] = true
			orders = append(orders, parsed)
		}
	}

	hasMore := (asBool(modNode["nextPage"]) || asBool(modNode["hasMore"])) && len(orders) > 0
	total := asInt(modNode["totalCount"])
	if total < len(orders) {
		total = len(orders)
	}
	return &MerchantSoldPageResult{
		Success:    true,
		Orders:     orders,
		HasMore:    hasMore,
		TotalCount: total,
		Message:    "ok",
		Raw:        res,
	}
}

// DiscoverPersonalSellerOrdersViaIM scans recent seller IM sessions + messages to discover
// `{orderNo: conversationID}` for C2C personal sellers whose merchant.sold.get returns empty without orderIds.
func DiscoverPersonalSellerOrdersViaIM(ctx context.Context, cookie, sellerUID string, maxSessions int, opts *MTOPOptions) map[string]string {
	out := make(map[string]string)
	if strings.TrimSpace(sellerUID) == "" {
		return out
	}
	if maxSessions <= 0 {
		maxSessions = 12
	}
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	so := *callOpts
	so.Version = "3.0"
	sessRes := MTOPCall(ctx, currentCookie, IMSessionSyncAPI, map[string]any{
		"sessionTypes": "[1]",
		"fetchNum":     30,
	}, &so)
	if !sessRes.Success {
		return out
	}

	var sellerSessionIDs []string
	for _, rawEntry := range asSlice(sessRes.InnerData()["sessions"]) {
		em := asMap(rawEntry)
		if em == nil {
			continue
		}
		sObj := asMap(em["session"])
		if sObj == nil {
			sObj = em
		}
		sid := strings.TrimSpace(asString(sObj["sessionId"]))
		if sid == "" || !isAllDigits(sid) {
			continue
		}
		ownerUID := mapStr(asMap(sObj["ownerInfo"]), "userId")
		itemSellerUID := mapStr(asMap(asMap(sObj["itemInfo"])["sellerInfo"]), "userId")
		if ownerUID == sellerUID || itemSellerUID == sellerUID {
			sellerSessionIDs = append(sellerSessionIDs, sid)
		}
		if len(sellerSessionIDs) >= maxSessions {
			break
		}
	}

	for _, sid := range sellerSessionIDs {
		sidInt, _ := strconv.ParseInt(sid, 10, 64)
		reqBytes, _ := marshalCompactJSON(map[string]any{
			"type":              1,
			"fetchs":            25,
			"sessionId":         sidInt,
			"start":             0,
			"includeRequestMsg": true,
		})
		mo := *callOpts
		mo.Version = "1.0"
		msgRes := MTOPCall(ctx, currentCookie, IMMessageSyncAPI, map[string]any{"req": string(reqBytes)}, &mo)
		if !msgRes.Success {
			continue
		}
		msgs := asSlice(msgRes.InnerData()["messages"])
		var blobs []string
		if rawJSON, err := json.Marshal(msgs); err == nil {
			blobs = append(blobs, string(rawJSON))
		}
		for _, mItem := range msgs {
			mm := asMap(mItem)
			if mm == nil {
				continue
			}
			if ev := ExtractChatEvent(map[string]any{"body": map[string]any{"syncPushPackage": map[string]any{"data": []any{mm}}}}); ev != nil && ev.OrderID != "" {
				if _, exists := out[ev.OrderID]; !exists {
					out[ev.OrderID] = sid
				}
			}
			if rawB64 := asString(mm["data"]); len(rawB64) >= 16 {
				if dec, err := DecryptMsgPack(rawB64); err == nil && dec != "" {
					blobs = append(blobs, dec)
				}
			}
		}
		combined := strings.Join(blobs, "\n")
		for _, pat := range orderIDPatterns {
			for _, m := range pat.FindAllStringSubmatch(combined, -1) {
				if len(m) >= 2 && m[1] != "" {
					if _, exists := out[m[1]]; !exists {
						out[m[1]] = sid
					}
				}
			}
		}
	}
	return out
}

// HydrateOrdersByIDs batch-hydrates candidate order IDs via merchant.sold.get(orderIds=...)
// and order.detail timeline hydration, filtering out seller:false buyer orders.
func HydrateOrdersByIDs(ctx context.Context, cookie string, orderNos []string, convMap map[string]string, hydrateDetail bool, opts *MTOPOptions) *HydrateOrdersResult {
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	var orderedIDs []string
	seen := make(map[string]bool)
	for _, raw := range orderNos {
		c := strings.TrimSpace(raw)
		if c != "" && !seen[c] {
			seen[c] = true
			orderedIDs = append(orderedIDs, c)
		}
	}
	if len(orderedIDs) == 0 {
		return &HydrateOrdersResult{Success: true, Message: "ok"}
	}

	byNo := make(map[string]OrderNode)
	var skippedBuyer []string

	for off := 0; off < len(orderedIDs); off += 20 {
		end := off + 20
		if end > len(orderedIDs) {
			end = len(orderedIDs)
		}
		batch := orderedIDs[off:end]
		bRes := FetchMerchantSoldPage(ctx, currentCookie, "ALL", 1, len(batch), batch, callOpts)
		if !bRes.Success {
			if bRes.RiskControl || bRes.SessionExpired {
				return &HydrateOrdersResult{
					Success:         false,
					SkippedBuyerNos: skippedBuyer,
					RiskControl:     bRes.RiskControl,
					RGV587:          bRes.RGV587,
					SessionExpired:  bRes.SessionExpired,
					Message:         bRes.Message,
				}
			}
			continue
		}
		for _, ord := range bRes.Orders {
			if ord.OrderNo != "" {
				byNo[ord.OrderNo] = ord
			}
		}
	}

	if hydrateDetail {
		for _, ono := range orderedIDs {
			cur, exists := byNo[ono]
			needsDetail := !exists || cur.StatusText == "" || cur.CreateTime == "" || cur.BuyerID == "" || cur.ItemTitle == "" || cur.CanShip
			if !needsDetail {
				continue
			}
			det := FetchOrderDetail(ctx, currentCookie, ono, callOpts)
			if !det.Success {
				if det.Raw != nil && (det.Raw.RGV587 || det.Raw.RiskBlocked || det.Raw.SessionExpired) {
					return &HydrateOrdersResult{
						Success:         false,
						SkippedBuyerNos: skippedBuyer,
						RiskControl:     det.Raw.RGV587 || det.Raw.RiskBlocked,
						RGV587:          det.Raw.RGV587,
						SessionExpired:  det.Raw.SessionExpired,
						Message:         firstNonEmpty(det.Message, "获取订单详情触发风控或会话过期"),
					}
				}
				continue
			}
			if !det.IsSeller {
				skippedBuyer = append(skippedBuyer, ono)
				delete(byNo, ono)
				continue
			}
			if exists {
				byNo[ono] = mergeOrderNodes(cur, det.OrderNode)
			} else {
				byNo[ono] = det.OrderNode
			}
		}
	}

	var finalOrders []OrderNode
	var hydratedNos []string
	for _, ono := range orderedIDs {
		entry, ok := byNo[ono]
		if !ok || !entry.IsSeller {
			continue
		}
		if entry.ConversationID == "" && convMap != nil {
			entry.ConversationID = convMap[ono]
		}
		finalOrders = append(finalOrders, entry)
		hydratedNos = append(hydratedNos, ono)
	}

	return &HydrateOrdersResult{
		Success:         true,
		Orders:          finalOrders,
		HydratedNos:     hydratedNos,
		SkippedBuyerNos: skippedBuyer,
		Message:         "ok",
	}
}

// MatchProductIDForOrder resolves the bound product_id for an order via:
// 0) `product_spec_mappings` matching (platform_item_id == itemID OR '') and skuSpec/itemTitle
//    ordered by `priority DESC, length(spec_keyword) DESC`
// 1..3) Fallback to MatchProductIDForItem (platform_items -> listings -> title_keywords_json).
func MatchProductIDForOrder(ctx context.Context, store *db.Store, accountDBID int64, itemID, skuSpec, itemTitle string) *int64 {
	if store == nil || store.DB == nil {
		return nil
	}
	if specPID := fulfillment.MatchSpecMapping(ctx, store, accountDBID, itemID, skuSpec, itemTitle); specPID != nil && *specPID > 0 {
		return specPID
	}
	return MatchProductIDForItem(ctx, store, accountDBID, itemID, itemTitle)
}

// MatchProductIDForItem resolves the bound product_id for an item via:
// 1) platform_items.product_id by (account_id, item_id)
// 2) listings.product_id by (account_id, item_id)
// 3) active products title_keywords_json case-insensitive match against itemTitle (longest keyword wins),
//    backfilling platform_items.product_id where NULL when itemID != "".
func MatchProductIDForItem(ctx context.Context, store *db.Store, accountDBID int64, itemID, itemTitle string) *int64 {
	if store == nil || store.DB == nil {
		return nil
	}
	iid := strings.TrimSpace(itemID)
	title := strings.TrimSpace(itemTitle)
	rdb := store.Reader()

	// 1. platform_items.product_id
	if iid != "" {
		var pid sql.NullInt64
		if err := rdb.QueryRowContext(ctx, `
			SELECT product_id FROM platform_items
			WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
			LIMIT 1
		`, accountDBID, iid).Scan(&pid); err == nil && pid.Valid {
			v := pid.Int64
			return &v
		}
		// 2. listings.product_id
		if err := rdb.QueryRowContext(ctx, `
			SELECT product_id FROM listings
			WHERE account_id = ? AND item_id = ? AND product_id IS NOT NULL
			ORDER BY id DESC LIMIT 1
		`, accountDBID, iid).Scan(&pid); err == nil && pid.Valid {
			v := pid.Int64
			if _, updErr := store.DB.ExecContext(ctx, `
				UPDATE platform_items SET product_id = ?, updated_at = ?
				WHERE account_id = ? AND item_id = ? AND product_id IS NULL
			`, v, db.FormatUTCTime(db.NowUTC()), accountDBID, iid); updErr != nil {
				slog.Warn("backfill platform_items product_id from listings failed", "account_id", accountDBID, "item_id", iid, "err", updErr)
			}
			return &v
		}
	}

	// 3. Active products title_keywords_json (longest keyword wins, case-insensitive)
	if title == "" {
		return nil
	}
	lowerTitle := strings.ToLower(title)
	rows, err := rdb.QueryContext(ctx, `
		SELECT id, title_keywords_json FROM products
		WHERE active = 1 AND title_keywords_json != '' AND title_keywords_json != '[]'
		ORDER BY id ASC
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var bestPID *int64
	bestLen := 0
	for rows.Next() {
		var pid int64
		var kwJSON string
		if rows.Scan(&pid, &kwJSON) != nil {
			continue
		}
		var keywords []string
		if err := json.Unmarshal([]byte(kwJSON), &keywords); err != nil {
			continue
		}
		for _, kw := range keywords {
			k := strings.TrimSpace(kw)
			if k == "" {
				continue
			}
			if strings.Contains(lowerTitle, strings.ToLower(k)) {
				kLen := len([]rune(k))
				if kLen > bestLen {
					bestLen = kLen
					v := pid
					bestPID = &v
				}
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		slog.Warn("iterate products title_keywords_json failed", "err", rErr)
	}

	if bestPID != nil && iid != "" {
		if _, updErr := store.DB.ExecContext(ctx, `
			UPDATE platform_items SET product_id = ?, updated_at = ?
			WHERE account_id = ? AND item_id = ? AND product_id IS NULL
		`, *bestPID, db.FormatUTCTime(db.NowUTC()), accountDBID, iid); updErr != nil {
			slog.Warn("backfill platform_items product_id from keywords failed", "account_id", accountDBID, "item_id", iid, "err", updErr)
		}
	}
	return bestPID
}

// ListSellerOrders lists seller orders via merchant.sold.get, falling back to C2C IM discovery
// plus knownOrderNos batch hydration when personal sellers get an empty list.
func ListSellerOrders(ctx context.Context, cookie string, page, pageSize int, knownOrderNos []string, opts *MTOPOptions) *MerchantSoldPageResult {
	res := FetchMerchantSoldPage(ctx, cookie, "ALL", page, pageSize, nil, opts)
	if !res.Success {
		return res
	}
	if len(res.Orders) == 0 && page <= 1 {
		sellerUID := ExtractAccountID(cookie)
		convMap := DiscoverPersonalSellerOrdersViaIM(ctx, cookie, sellerUID, 12, opts)

		var candidates []string
		seen := make(map[string]bool)
		for oid := range convMap {
			if !seen[oid] {
				seen[oid] = true
				candidates = append(candidates, oid)
			}
		}
		for _, k := range knownOrderNos {
			c := strings.TrimSpace(k)
			if c != "" && !seen[c] {
				seen[c] = true
				candidates = append(candidates, c)
			}
		}
		if len(candidates) > 0 {
			hydrated := HydrateOrdersByIDs(ctx, cookie, candidates, convMap, false, opts)
			res.Orders = hydrated.Orders
			res.TotalCount = len(hydrated.Orders)
		}
	}

	// Hydrate any shippable order missing PaidTime or ConversationID via FetchOrderDetail.
	for i := range res.Orders {
		if res.Orders[i].CanShip && (res.Orders[i].PaidTime == "" || res.Orders[i].ConversationID == "") {
			det := FetchOrderDetail(ctx, cookie, res.Orders[i].OrderNo, opts)
			if det != nil && det.Success && det.IsSeller {
				res.Orders[i] = mergeOrderNodes(res.Orders[i], det.OrderNode)
			}
		}
	}
	return res
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func isMissingSchemaErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column")
}

func withImmediateWriteConn(ctx context.Context, sqlDB *sql.DB, fn func(conn *sql.Conn) error) error {
	if sqlDB == nil {
		return fmt.Errorf("sql db is nil")
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite write conn: %w", err)
	}
	defer func() {
		if cErr := conn.Close(); cErr != nil && !errors.Is(cErr, sql.ErrConnDone) {
			slog.Warn("close sqlite write conn failed", "err", cErr)
		}
	}()

	var beginErr error
	for attempt := 0; attempt < 8; attempt++ {
		if _, beginErr = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); beginErr == nil {
			break
		}
		if !isSQLiteBusyError(beginErr) || ctx.Err() != nil {
			return fmt.Errorf("begin immediate tx: %w", beginErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(10*(attempt+1)) * time.Millisecond):
		}
	}
	if beginErr != nil {
		return fmt.Errorf("begin immediate tx: %w", beginErr)
	}

	committed := false
	defer func() {
		if !committed {
			rbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, rbErr := conn.ExecContext(rbCtx, "ROLLBACK"); rbErr != nil &&
				!strings.Contains(strings.ToLower(rbErr.Error()), "no transaction is active") {
				slog.Warn("rollback immediate tx failed", "err", rbErr)
			}
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit immediate tx: %w", err)
	}
	committed = true
	return nil
}

func resolveUpsertOrderStatus(existingStatus, incomingStatus string) string {
	exBucket := ClassifyOrderStatusBucket(existingStatus)
	incBucket := ClassifyOrderStatusBucket(incomingStatus)
	if exBucket == "" {
		return incomingStatus
	}
	if exBucket == "refunded" || exBucket == "closed" {
		if incBucket == "refunded" || incBucket == "closed" {
			return incomingStatus
		}
		return existingStatus
	}
	if exBucket == "completed" || exBucket == "pending_rate" {
		switch incBucket {
		case "completed", "pending_rate", "refunding", "refunded":
			return incomingStatus
		default:
			return existingStatus
		}
	}
	if exBucket == "shipped" {
		switch incBucket {
		case "pending_pay", "paid":
			return existingStatus
		default:
			return incomingStatus
		}
	}
	if exBucket == "paid" {
		if incBucket == "pending_pay" {
			return existingStatus
		}
		return incomingStatus
	}
	return incomingStatus
}

func releaseOrCommitTerminalOrderLockedStockConn(
	ctx context.Context,
	conn *sql.Conn,
	accountDBID, orderID int64,
	orderNo, terminalStatus, nowStr string,
) {
	var fStatus string
	var msgSent bool
	fErr := conn.QueryRowContext(ctx, `
		SELECT COALESCE(status, ''), COALESCE(msg_sent, 0)
		FROM fulfillments WHERE order_id = ?
	`, orderID).Scan(&fStatus, &msgSent)
	if fErr != nil && !errors.Is(fErr, sql.ErrNoRows) {
		if !isMissingSchemaErr(fErr) {
			slog.Warn("query fulfillment before terminal stock guard failed", "order_id", orderID, "err", fErr)
		}
		return
	}
	if fStatus == "processing" || fStatus == "delivered" {
		return
	}

	var outboundExists int
	extMsgID := fmt.Sprintf("fulfill-%d", orderID)
	if mErr := conn.QueryRowContext(ctx, `
		SELECT 1 FROM messages WHERE account_id = ? AND external_id = ? LIMIT 1
	`, accountDBID, extMsgID).Scan(&outboundExists); mErr == nil && outboundExists == 1 {
		msgSent = true
	}

	if msgSent {
		// IRON RED LINE: Card plaintext was already sent over IM — NEVER return to available!
		if _, cErr := conn.ExecContext(ctx, `
			UPDATE inventory_items
			SET status = 'consumed',
			    order_id = COALESCE(order_id, locked_order_id, ?),
			    order_no = CASE WHEN TRIM(COALESCE(order_no, '')) = '' THEN ? ELSE order_no END,
			    consumed_at = COALESCE(consumed_at, ?),
			    lock_expires_at = NULL
			WHERE status = 'locked'
			  AND (locked_order_id = ? OR (locked_order_no != '' AND locked_order_no = ?))
		`, orderID, orderNo, nowStr, orderID, orderNo); cErr != nil && !isMissingSchemaErr(cErr) {
			slog.Error("force commit locked stock after msg_sent=1 on terminal order failed", "order_id", orderID, "err", cErr)
		}
		return
	}

	res, rErr := conn.ExecContext(ctx, `
		UPDATE inventory_items
		SET status = 'available',
		    locked_order_id = NULL,
		    locked_order_no = '',
		    locked_sku_key = '',
		    locked_at = NULL,
		    lock_expires_at = NULL
		WHERE status = 'locked'
		  AND consumed_at IS NULL
		  AND (locked_order_id = ? OR (locked_order_no != '' AND locked_order_no = ?))
	`, orderID, orderNo)
	if rErr != nil {
		if !isMissingSchemaErr(rErr) {
			slog.Error("rollback locked stock on terminal order failed", "order_id", orderID, "err", rErr)
		}
		return
	}
	released, raErr := res.RowsAffected()
	if raErr != nil || released <= 0 {
		return
	}

	if _, uErr := conn.ExecContext(ctx, `
		UPDATE fulfillments
		SET delivered_content = '', updated_at = ?
		WHERE order_id = ? AND COALESCE(msg_sent, 0) = 0
	`, nowStr, orderID); uErr != nil && !isMissingSchemaErr(uErr) {
		slog.Warn("clear stale fulfillment content on terminal stock rollback failed", "order_id", orderID, "err", uErr)
	}
	if _, sErr := conn.ExecContext(ctx, `
		UPDATE fulfillment_slots
		SET state = 'rolled_back', updated_at = ?
		WHERE order_no = ? AND state IN ('claimed', 'locked')
	`, nowStr, orderNo); sErr != nil && !isMissingSchemaErr(sErr) {
		slog.Warn("mark fulfillment_slots rolled_back on terminal order failed", "order_no", orderNo, "err", sErr)
	}
	summary := fmt.Sprintf("订单变更为 %s 且私信未发出，自动释放 %d 张锁定卡密回可用池", terminalStatus, released)
	meta := fmt.Sprintf(`{"released_count":%d,"order_status":%q}`, released, terminalStatus)
	if _, lErr := conn.ExecContext(ctx, `
		INSERT INTO order_operation_logs (
			order_id, order_no, sku_key, event_type, stage, actor, status, summary, metadata_json, created_at
		) VALUES (?, ?, 'default', 'STOCK_ROLLED_BACK', 'stock', 'system_ws', 'warn', ?, ?, ?)
	`, orderID, orderNo, summary, meta, nowStr); lErr != nil && !isMissingSchemaErr(lErr) {
		slog.Warn("append STOCK_ROLLED_BACK log on terminal order failed", "order_id", orderID, "err", lErr)
	}
}

func mapOrderSyncActor(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "ws", "live_ws", "system_ws":
		return "system_ws"
	case "admin", "manual":
		return "admin"
	case "webhook":
		return "webhook"
	case "watchdog":
		return "watchdog"
	default:
		return "scheduler"
	}
}

// UpsertSyncedOrder persists a hydrated OrderNode to the orders table atomically via BEGIN IMMEDIATE
// + ON CONFLICT(order_no) DO UPDATE and returns (order, shouldAutoFulfill, error).
// CRITICAL INVARIANT: When isHistory is true or source == "history", is_history is recorded as 1 and
// shouldAutoFulfill is ALWAYS false!
func UpsertSyncedOrder(ctx context.Context, store *db.Store, accountDBID int64, node OrderNode, source string, isHistory bool) (*db.Order, bool, error) {
	startedAt := time.Now()
	node.OrderNo = strings.TrimSpace(node.OrderNo)
	if store == nil || store.DB == nil || node.OrderNo == "" {
		return nil, false, fmt.Errorf("invalid store or order_no")
	}
	if source == "" {
		source = "poll"
	}
	if strings.EqualFold(source, "history") {
		isHistory = true
	}

	incomingStatus := mapOrderStatusText(node)
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	orderCreatedAt := ParseOrderTime(node.CreateTime)
	paidAt := ParseOrderTime(node.PaidTime)
	shippedAt := ParseOrderTime(node.ShippedTime)
	completedAt := ParseOrderTime(node.CompletedTime)
	closedAt := ParseOrderTime(node.ClosedTime)
	refundAt := ParseOrderTime(node.RefundTime)

	if paidAt == nil && (incomingStatus == "paid" || incomingStatus == "shipped" || incomingStatus == "completed") {
		if orderCreatedAt != nil {
			t := *orderCreatedAt
			paidAt = &t
		} else if incomingStatus == "paid" {
			t := nowUTC
			paidAt = &t
		} else if shippedAt != nil {
			t := *shippedAt
			paidAt = &t
		} else if completedAt != nil {
			t := *completedAt
			paidAt = &t
		} else {
			t := nowUTC
			paidAt = &t
		}
	}
	if closedAt == nil && incomingStatus == "closed" {
		t := nowUTC
		closedAt = &t
	}
	if refundAt == nil && (incomingStatus == "refunded" || incomingStatus == "refunding") {
		t := nowUTC
		refundAt = &t
	}

	convID := stripGoofishDomain(node.ConversationID)
	if convID == "" {
		var foundCID string
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT conversation_id FROM chat_conversations
			WHERE account_id = ? AND order_no = ? AND TRIM(conversation_id) != ''
			ORDER BY id DESC LIMIT 1
		`, accountDBID, node.OrderNo).Scan(&foundCID); err == nil && foundCID != "" {
			convID = stripGoofishDomain(foundCID)
		} else if node.BuyerID != "" {
			if err := store.Reader().QueryRowContext(ctx, `
				SELECT conversation_id FROM chat_conversations
				WHERE account_id = ? AND buyer_id = ? AND TRIM(conversation_id) != ''
				ORDER BY last_message_at DESC, id DESC LIMIT 1
			`, accountDBID, stripGoofishDomain(node.BuyerID)).Scan(&foundCID); err == nil && foundCID != "" {
				convID = stripGoofishDomain(foundCID)
			}
		}
	}

	// Pre-resolve product matching hints outside the write transaction so we never call
	// store.DB / store.Reader() recursively while holding the single writer connection.
	var hintItemID, hintItemTitle, hintSKUSpec string
	if hErr := store.Reader().QueryRowContext(ctx, `
		SELECT item_id, item_title, COALESCE(sku_spec, '')
		FROM orders WHERE order_no = ?
	`, node.OrderNo).Scan(&hintItemID, &hintItemTitle, &hintSKUSpec); hErr != nil && !errors.Is(hErr, sql.ErrNoRows) {
		slog.Warn("pre-read order hints before upsert failed", "order_no", node.OrderNo, "err", hErr)
	}
	effItemIDHint := firstNonEmpty(node.ItemID, hintItemID)
	effItemTitleHint := firstNonEmpty(node.ItemTitle, hintItemTitle)
	effSKUSpecHint := firstNonEmpty(node.SKUSpec, hintSKUSpec)

	matchedProdID := MatchProductIDForOrder(ctx, store, accountDBID, effItemIDHint, effSKUSpecHint, effItemTitleHint)
	var strictSpecPID *int64
	if strings.TrimSpace(effSKUSpecHint) != "" {
		strictSpecPID = fulfillment.MatchSpecMappingStrictSpec(ctx, store, accountDBID, effItemIDHint, effSKUSpecHint)
	}

	var (
		ord           *db.Order
		wasInserted   bool
		statusChanged bool
		prevStatus    string
		loggedSKUSpec string
	)
	txErr := withImmediateWriteConn(ctx, store.DB, func(conn *sql.Conn) error {
		var existingID int64
		var existingProdID sql.NullInt64
		var existingConvID, existingItemID, existingItemTitle, existingSKUSpec, existingSource, existingStatus string
		var existingQty int
		var existingIsHist bool

		qErr := conn.QueryRowContext(ctx, `
			SELECT id, product_id, conversation_id, item_id, item_title, COALESCE(sku_spec, ''),
			       COALESCE(quantity, 1), is_history, source, COALESCE(status, '')
			FROM orders WHERE order_no = ?
		`, node.OrderNo).Scan(
			&existingID, &existingProdID, &existingConvID, &existingItemID, &existingItemTitle,
			&existingSKUSpec, &existingQty, &existingIsHist, &existingSource, &existingStatus,
		)
		if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
			return fmt.Errorf("query existing order %s: %w", node.OrderNo, qErr)
		}
		wasInserted = errors.Is(qErr, sql.ErrNoRows)
		prevStatus = strings.TrimSpace(existingStatus)

		effItemID := firstNonEmpty(node.ItemID, existingItemID)
		effItemTitle := firstNonEmpty(node.ItemTitle, existingItemTitle)
		effSKUSpec := firstNonEmpty(node.SKUSpec, existingSKUSpec)
		effQty := node.Quantity
		if existingQty > effQty {
			effQty = existingQty
		}
		if effQty < 1 {
			effQty = 1
		}

		effConvID := convID
		if effConvID == "" && existingConvID != "" {
			effConvID = stripGoofishDomain(existingConvID)
		}

		effIsHistory := isHistory
		effSource := source
		if qErr == nil && (existingIsHist || strings.EqualFold(existingSource, "history")) {
			effIsHistory = true
			effSource = existingSource
		}
		effStatus := incomingStatus
		if qErr == nil {
			effStatus = resolveUpsertOrderStatus(existingStatus, incomingStatus)
		}

		var productID *int64
		if qErr == nil && existingProdID.Valid {
			v := existingProdID.Int64
			productID = &v
			if strings.TrimSpace(existingSKUSpec) == "" && strings.TrimSpace(effSKUSpec) != "" {
				var fStatus string
				fErr := conn.QueryRowContext(ctx, `SELECT status FROM fulfillments WHERE order_id = ?`, existingID).Scan(&fStatus)
				if fErr != nil && !errors.Is(fErr, sql.ErrNoRows) {
					slog.Warn("query fulfillment status during order upsert failed", "order_id", existingID, "err", fErr)
				}
				if fStatus != "delivered" && strictSpecPID != nil && *strictSpecPID > 0 {
					productID = strictSpecPID
				}
			}
		}
		if productID == nil {
			productID = matchedProdID
		}

		isHistInt := 0
		if effIsHistory {
			isHistInt = 1
		}

		res, execErr := conn.ExecContext(ctx, `
			INSERT INTO orders (
				account_id, order_no, product_id, item_id, item_title, item_image, sku_spec,
				buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history,
				order_created_at, paid_at, shipped_at, completed_at, closed_at, refund_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'xianyu', ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(order_no) DO UPDATE SET
				product_id = COALESCE(excluded.product_id, orders.product_id),
				item_id = CASE WHEN excluded.item_id != '' THEN excluded.item_id ELSE orders.item_id END,
				item_title = CASE WHEN excluded.item_title != '' THEN excluded.item_title ELSE orders.item_title END,
				item_image = CASE WHEN excluded.item_image != '' THEN excluded.item_image ELSE orders.item_image END,
				sku_spec = CASE WHEN excluded.sku_spec != '' THEN excluded.sku_spec ELSE orders.sku_spec END,
				buyer_id = CASE WHEN excluded.buyer_id != '' THEN excluded.buyer_id ELSE orders.buyer_id END,
				buyer_nick = CASE WHEN excluded.buyer_nick != '' THEN excluded.buyer_nick ELSE orders.buyer_nick END,
				conversation_id = CASE WHEN excluded.conversation_id != '' THEN excluded.conversation_id ELSE orders.conversation_id END,
				amount = CASE WHEN excluded.amount > 0 THEN excluded.amount ELSE orders.amount END,
				quantity = CASE WHEN excluded.quantity > orders.quantity THEN excluded.quantity ELSE orders.quantity END,
				status = excluded.status,
				is_history = CASE WHEN orders.is_history = 1 OR LOWER(orders.source) = 'history' THEN 1 ELSE excluded.is_history END,
				source = CASE WHEN orders.is_history = 1 OR LOWER(orders.source) = 'history' THEN orders.source ELSE excluded.source END,
				order_created_at = COALESCE(orders.order_created_at, excluded.order_created_at),
				paid_at = COALESCE(orders.paid_at, excluded.paid_at),
				shipped_at = COALESCE(orders.shipped_at, excluded.shipped_at),
				completed_at = COALESCE(orders.completed_at, excluded.completed_at),
				closed_at = COALESCE(orders.closed_at, excluded.closed_at),
				refund_at = COALESCE(orders.refund_at, excluded.refund_at),
				updated_at = excluded.updated_at
		`,
			accountDBID, node.OrderNo, productID, node.ItemID, node.ItemTitle, node.ItemImage, strings.TrimSpace(effSKUSpec),
			node.BuyerID, node.BuyerNick, effConvID, node.AmountCNY, effQty, effStatus, effSource, isHistInt,
			db.FormatUTCTimePtr(orderCreatedAt), db.FormatUTCTimePtr(paidAt), db.FormatUTCTimePtr(shippedAt),
			db.FormatUTCTimePtr(completedAt), db.FormatUTCTimePtr(closedAt), db.FormatUTCTimePtr(refundAt),
			nowStr, nowStr,
		)
		if execErr != nil {
			return fmt.Errorf("upsert order %s: %w", node.OrderNo, execErr)
		}

		if existingID <= 0 {
			if lastID, idErr := res.LastInsertId(); idErr == nil && lastID > 0 {
				existingID = lastID
			}
			if existingID <= 0 {
				if idErr := conn.QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ?`, node.OrderNo).Scan(&existingID); idErr != nil {
					return fmt.Errorf("fetch upserted order id %s: %w", node.OrderNo, idErr)
				}
			}
		}

		// When strictSpecPID refined an existing product_id, ensure product_id overrides orders.product_id cleanly.
		if qErr == nil && existingProdID.Valid && productID != nil && *productID != existingProdID.Int64 {
			if _, pErr := conn.ExecContext(ctx, `UPDATE orders SET product_id = ?, updated_at = ? WHERE id = ?`, *productID, nowStr, existingID); pErr != nil {
				return fmt.Errorf("refine order product_id %d: %w", existingID, pErr)
			}
		}

		if IsTerminalClosedOrRefundedOrderStatus(effStatus) {
			releaseOrCommitTerminalOrderLockedStockConn(ctx, conn, accountDBID, existingID, node.OrderNo, effStatus, nowStr)
		}
		statusChanged = !wasInserted && !strings.EqualFold(prevStatus, strings.TrimSpace(effStatus))
		loggedSKUSpec = strings.TrimSpace(effSKUSpec)

		ord = &db.Order{
			ID:             existingID,
			AccountID:      accountDBID,
			OrderNo:        node.OrderNo,
			ProductID:      productID,
			ItemID:         effItemID,
			ItemTitle:      effItemTitle,
			ItemImage:      node.ItemImage,
			SKUSpec:        loggedSKUSpec,
			BuyerID:        node.BuyerID,
			BuyerNick:      node.BuyerNick,
			ConversationID: effConvID,
			Amount:         node.AmountCNY,
			Quantity:       effQty,
			Status:         effStatus,
			Source:         effSource,
			Channel:        "xianyu",
			IsHistory:      effIsHistory,
			OrderCreatedAt: orderCreatedAt,
			PaidAt:         paidAt,
			ShippedAt:      shippedAt,
			CompletedAt:    completedAt,
			ClosedAt:       closedAt,
			RefundAt:       refundAt,
		}
		return nil
	})
	if txErr != nil {
		return nil, false, txErr
	}

	if ord != nil && (wasInserted || statusChanged) {
		var boundProd *db.Product
		if ord.ProductID != nil && *ord.ProductID > 0 {
			var skuCode string
			if pErr := store.Reader().QueryRowContext(ctx, `SELECT COALESCE(sku_code, '') FROM products WHERE id = ?`, *ord.ProductID).Scan(&skuCode); pErr == nil && strings.TrimSpace(skuCode) != "" {
				boundProd = &db.Product{ID: *ord.ProductID, SKUCode: strings.TrimSpace(skuCode)}
			}
		}
		skuKey := fulfillment.ResolveSKUKey(ord, boundProd, loggedSKUSpec)
		summary := fmt.Sprintf("同步创建闲鱼订单（状态：%s，数量：×%d，金额：¥%.2f）", ord.Status, ord.Quantity, ord.Amount)
		if !wasInserted {
			summary = fmt.Sprintf("订单状态同步变更：%s -> %s", prevStatus, ord.Status)
		}
		metaBytes, mErr := json.Marshal(map[string]any{
			"source":      source,
			"channel":     "xianyu",
			"status":      ord.Status,
			"prev_status": prevStatus,
			"quantity":    ord.Quantity,
			"amount_cny":  ord.Amount,
			"item_id":     ord.ItemID,
			"sku_spec":    loggedSKUSpec,
			"is_history":  ord.IsHistory,
			"product_id":  ord.ProductID,
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		if logErr := store.AppendOrderLog(ctx, db.OrderOperationLog{
			OrderID:      ord.ID,
			OrderNo:      ord.OrderNo,
			SKUKey:       skuKey,
			EventType:    db.OrderEventSynced,
			Stage:        "sync",
			Actor:        mapOrderSyncActor(source),
			Status:       "ok",
			DurationMs:   time.Since(startedAt).Milliseconds(),
			Summary:      summary,
			MetadataJSON: metaStr,
		}); logErr != nil {
			slog.Warn("append ORDER_SYNCED operation log failed", "order_id", ord.ID, "order_no", ord.OrderNo, "err", logErr)
		}
	}

	return ord, ShouldTriggerAutoFulfill(ord), nil
}

func isAlreadyShippedError(errText string) bool {
	up := strings.ToUpper(errText)
	return strings.Contains(up, "ORDER_ALREADY_DELIVERY") ||
		strings.Contains(up, "ALREADY_CONSIGN") ||
		strings.Contains(up, "ALREADY_DELIVER") ||
		strings.Contains(up, "ALREADY_SEND_GOODS") ||
		strings.Contains(up, "HAS_CONSIGNED") ||
		strings.Contains(up, "REPEAT_CONSIGN") ||
		strings.Contains(errText, "已发货") ||
		strings.Contains(errText, "已经发货") ||
		strings.Contains(errText, "无需重复发货") ||
		strings.Contains(errText, "请勿重复发货")
}

func isOrderStatusMismatchError(errText string) bool {
	up := strings.ToUpper(errText)
	return strings.Contains(up, "TRADE_STATUS_NOT_MATCH") ||
		strings.Contains(up, "STATUS_NOT_MATCH") ||
		strings.Contains(up, "ORDER_STATUS") ||
		strings.Contains(up, "ILLEGAL_ORDER_STATUS") ||
		strings.Contains(up, "STATUS_ERROR") ||
		strings.Contains(errText, "状态不支持") ||
		strings.Contains(errText, "状态不匹配") ||
		strings.Contains(errText, "状态已变更") ||
		strings.Contains(errText, "不能发货") ||
		strings.Contains(errText, "无法发货")
}

// ConfirmVirtualShipment confirms virtual/no-logistics shipment via mtop.taobao.idle.logistic.consign.dummy.
// Treats unambiguous already-shipped responses idempotently, and when MTOP returns TRADE_STATUS_NOT_MATCH
// or status-mismatch errors, cross-checks FetchOrderDetail so already-shipped/completed orders never get stuck.
func ConfirmVirtualShipment(ctx context.Context, cookie, orderNo string, opts *MTOPOptions) *OrderActionResult {
	clean := strings.TrimSpace(orderNo)
	if clean == "" {
		return &OrderActionResult{Success: false, Message: "订单号不能为空"}
	}
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	o := *callOpts
	o.Version = "1.0"
	o.IsWrite = true
	res := MTOPCall(ctx, currentCookie, ConsignDummyAPI, map[string]any{
		"orderId":      clean,
		"tradeText":    "",
		"picList":      []any{},
		"newUnconsign": true,
	}, &o)
	if !res.Success && isAlreadyShippedError(res.Error) {
		return &OrderActionResult{Success: true, Message: "订单已在平台发货（幂等跳过）", Raw: res}
	}
	statusMismatch := isOrderStatusMismatchError(res.Error)
	if !res.Success && !res.SessionExpired && !res.RGV587 && !res.RiskBlocked {
		mRes := MTOPCall(ctx, currentCookie, MerchantConsignDummyAPI, map[string]any{
			"orderId":      clean,
			"tradeText":    "",
			"picList":      "[]",
			"newUnconsign": true,
		}, &o)
		if !mRes.Success && isAlreadyShippedError(mRes.Error) {
			return &OrderActionResult{Success: true, Message: "订单已在平台发货（幂等跳过）", Raw: mRes}
		}
		if isOrderStatusMismatchError(mRes.Error) {
			statusMismatch = true
		}
		if mRes.Success {
			res = mRes
		}
	}
	if res.Success {
		return &OrderActionResult{Success: true, Message: "免物流确认发货成功", Raw: res}
	}
	if statusMismatch && !res.SessionExpired && !res.RGV587 && !res.RiskBlocked {
		ro := o
		ro.IsWrite = false
		det := FetchOrderDetail(ctx, currentCookie, clean, &ro)
		if det != nil && det.Success {
			mapped := mapOrderStatusText(det.OrderNode)
			if det.IsCompleted || mapped == "shipped" || mapped == "completed" {
				return &OrderActionResult{
					Success: true,
					Message: "订单已在平台发货或完成（幂等跳过）",
					Raw:     res,
				}
			}
		}
	}
	return &OrderActionResult{Success: false, Message: "确认发货失败：" + firstNonEmpty(res.Error, "未知错误"), Raw: res}
}

// RepairRoundedOrderNumbers delegates to transactional db.DedupFloat64CorruptedOrders so
// 19-digit float64-rounded twin merges and lone order_no repairs run atomically inside SQLite
// transactions across orders, fulfillments, inventory_items, redeem_codes, and chat_conversations.
func RepairRoundedOrderNumbers(ctx context.Context, store *db.Store) {
	if store == nil || store.DB == nil {
		return
	}
	if _, err := db.DedupFloat64CorruptedOrders(ctx, store.DB); err != nil {
		slog.Error("repair rounded order numbers failed", "err", err)
	}
}

// SyncAccountSellerOrders performs multi-tab, multi-page, and multi-source seller order
// discovery & hydration for an account, strictly enforcing is_history / source="history"
// redlines so historical/backfilled orders NEVER trigger auto-fulfillment.
func SyncAccountSellerOrders(
	ctx context.Context,
	store *db.Store,
	connMgr *ConnectionManager,
	guard *RiskGuard,
	accountDBID int64,
	fullHistory bool,
	opts *MTOPOptions,
) (fetched int, inserted int, autoFulfillCandidates []*db.Order, err error) {
	if store == nil || store.DB == nil {
		return 0, 0, nil, fmt.Errorf("store is nil")
	}

	var cookie, accountKey string
	if qErr := store.Reader().QueryRowContext(ctx, `SELECT cookie, account_id FROM accounts WHERE id = ?`, accountDBID).Scan(&cookie, &accountKey); qErr != nil {
		return 0, 0, nil, fmt.Errorf("account %d not found: %w", accountDBID, qErr)
	}
	if strings.TrimSpace(cookie) == "" {
		return 0, 0, nil, fmt.Errorf("account %d has empty cookie", accountDBID)
	}
	if guard != nil {
		if rlErr := guard.EnforceAccountReadRateLimit(ctx, accountDBID, 0); rlErr != nil {
			return 0, 0, nil, rlErr
		}
	}

	currentCookie := cookie
	dbCookieUpdater := MakeCookieUpdater(store, accountDBID)
	mtopOpts := cloneMTOPOptions(opts, func(c context.Context, nc string) error {
		currentCookie = nc
		if dbCookieUpdater != nil {
			if err := dbCookieUpdater(c, nc); err != nil {
				slog.Error("persist refreshed cookie during order sync failed", "account_id", accountDBID, "err", err)
			}
		}
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(c, nc)
		}
		return nil
	})
	mtopOpts.RiskGuard = guard
	mtopOpts.AccountDBID = accountDBID
	mtopOpts.IsWrite = false

	sellerUID := firstNonEmpty(strings.TrimSpace(accountKey), ExtractAccountID(currentCookie))
	myIDs := make(map[string]bool)
	if sellerUID != "" {
		myIDs[sellerUID] = true
	}
	if extUID := ExtractAccountID(currentCookie); extUID != "" {
		myIDs[extUID] = true
	}

	myItemIDs := make(map[string]bool)
	var soldItemsCount int
	rdb := store.Reader()
	func() {
		iRows, iErr := rdb.QueryContext(ctx, `SELECT item_id, LOWER(status) FROM platform_items WHERE account_id = ?`, accountDBID)
		if iErr != nil {
			return
		}
		defer iRows.Close()
		for iRows.Next() {
			var iid, st string
			if iRows.Scan(&iid, &st) == nil {
				if cleanIID := strings.TrimSpace(iid); cleanIID != "" {
					myItemIDs[cleanIID] = true
				}
				if st == "sold" {
					soldItemsCount++
				}
			}
		}
		if rErr := iRows.Err(); rErr != nil {
			slog.Warn("iterate platform_items during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()

	var localOrdersCount int
	if cErr := rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE account_id = ?`, accountDBID).Scan(&localOrdersCount); cErr != nil {
		slog.Warn("count local orders before sync failed", "account_id", accountDBID, "err", cErr)
	}

	// 1. Multi-tab FetchMerchantSoldPage
	byOrderNo := make(map[string]OrderNode)
	mergeIntoByOrderNo := func(nodes []OrderNode) {
		for _, ord := range nodes {
			if ord.OrderNo == "" || !ord.IsSeller {
				continue
			}
			if existing, ok := byOrderNo[ord.OrderNo]; ok {
				byOrderNo[ord.OrderNo] = mergeOrderNodes(existing, ord)
			} else {
				byOrderNo[ord.OrderNo] = ord
			}
		}
	}

	maxPages := 2
	if fullHistory {
		maxPages = 15
	}
	riskStopped := false
	for page := 1; page <= maxPages; page++ {
		if ctx.Err() != nil {
			break
		}
		res := FetchMerchantSoldPage(ctx, currentCookie, "ALL", page, 20, nil, mtopOpts)
		if !res.Success {
			if res.RiskControl || res.SessionExpired {
				riskStopped = true
				if guard != nil && res.RiskControl {
					guard.OpenCircuit(accountDBID)
				}
			}
			break
		}
		mergeIntoByOrderNo(res.Orders)
		if !res.HasMore {
			break
		}
	}

	if !riskStopped && ctx.Err() == nil {
		for _, tab := range []string{"NOT_PAY", "NOT_SHIP", "SHIPPED", "NOT_RATE", "REFUND"} {
			if ctx.Err() != nil {
				break
			}
			res := FetchMerchantSoldPage(ctx, currentCookie, tab, 1, 20, nil, mtopOpts)
			if !res.Success {
				if res.RiskControl || res.SessionExpired {
					riskStopped = true
					if guard != nil && res.RiskControl {
						guard.OpenCircuit(accountDBID)
					}
					break
				}
				continue
			}
			mergeIntoByOrderNo(res.Orders)
		}
	}

	// 2. Multi-source C2C Seller Order Discovery
	convMap := make(map[string]string)
	addCandidate := func(orderNo, convID string) {
		cleanNo := strings.TrimSpace(orderNo)
		if len(cleanNo) < 10 || !isAllDigits(cleanNo) {
			return
		}
		cleanCID := stripGoofishDomain(convID)
		if prev, exists := convMap[cleanNo]; !exists || (prev == "" && cleanCID != "") {
			convMap[cleanNo] = cleanCID
		}
	}
	extractIDsFromText := func(text, convID string) {
		if text == "" {
			return
		}
		for _, pat := range orderIDPatterns {
			for _, m := range pat.FindAllStringSubmatch(text, -1) {
				if len(m) >= 2 && m[1] != "" {
					addCandidate(m[1], convID)
				}
			}
		}
	}

	// Source A: Local SQLite chat_conversations & messages
	func() {
		cRows, cErr := rdb.QueryContext(ctx, `
			SELECT conversation_id, order_no FROM chat_conversations
			WHERE account_id = ? AND role != 'buyer' AND TRIM(order_no) != ''
		`, accountDBID)
		if cErr != nil {
			return
		}
		defer cRows.Close()
		for cRows.Next() {
			var cid, ono string
			if cRows.Scan(&cid, &ono) == nil {
				addCandidate(ono, cid)
			}
		}
		if rErr := cRows.Err(); rErr != nil {
			slog.Warn("iterate chat_conversations during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()
	func() {
		mRows, mErr := rdb.QueryContext(ctx, `
			SELECT m.conversation_id, m.payload_json, m.content
			FROM messages m
			JOIN chat_conversations c ON c.account_id = m.account_id AND c.conversation_id = m.conversation_id
			WHERE m.account_id = ? AND c.role != 'buyer'
			ORDER BY m.id DESC
			LIMIT 2000
		`, accountDBID)
		if mErr != nil {
			return
		}
		defer mRows.Close()
		for mRows.Next() {
			var cid, payloadJSON, content string
			if mRows.Scan(&cid, &payloadJSON, &content) == nil {
				extractIDsFromText(payloadJSON, cid)
				extractIDsFromText(content, cid)
			}
		}
		if rErr := mRows.Err(); rErr != nil {
			slog.Warn("iterate messages during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()

	// Source B: LWP IMPaas via connMgr.WithClient (when fullHistory or local orders < sold platform_items)
	if connMgr != nil && ctx.Err() == nil && (fullHistory || localOrdersCount < soldItemsCount) {
		if wErr := connMgr.WithClient(ctx, accountDBID, func(cctx context.Context, cli *XianyuLive) error {
			cursor := MaxSafeJSTimestamp
			seenCID := make(map[string]bool)
			var missingOrderCIDs []string
			for page := 0; page < 6; page++ {
				if cctx.Err() != nil {
					break
				}
				convs, nextCursor, hasMore, lErr := cli.ListConversationsPagination(cctx, cursor, 50)
				if lErr != nil || len(convs) == 0 {
					break
				}
				for _, raw := range convs {
					norm := NormalizeIMPaasConversation(raw, sellerUID)
					if norm == nil || norm.ConversationID == "" || seenCID[norm.ConversationID] {
						continue
					}
					seenCID[norm.ConversationID] = true
					isSellerConv := norm.Role != "buyer" || (norm.ItemID != "" && myItemIDs[norm.ItemID])
					if !isSellerConv {
						continue
					}
					if norm.OrderNo != "" {
						addCandidate(norm.OrderNo, norm.ConversationID)
					} else if len(missingOrderCIDs) < 40 {
						missingOrderCIDs = append(missingOrderCIDs, norm.ConversationID)
					}
				}
				if !hasMore || nextCursor <= 0 || nextCursor == cursor {
					break
				}
				cursor = nextCursor
			}

			nowStr := db.FormatUTCTime(db.NowUTC())
			for idx, cid := range missingOrderCIDs {
				if cctx.Err() != nil {
					break
				}
				if idx > 0 {
					select {
					case <-cctx.Done():
						return cctx.Err()
					case <-time.After(120 * time.Millisecond):
					}
				}
				models, _, _, mErr := cli.ListUserMessages(cctx, cid, MaxSafeJSTimestamp, 30)
				if mErr != nil {
					continue
				}
				var foundOrderNo string
				for _, rawUM := range models {
					if nm := NormalizeIMPaasMessage(rawUM, sellerUID); nm != nil && nm.OrderNo != "" {
						addCandidate(nm.OrderNo, cid)
						if foundOrderNo == "" {
							foundOrderNo = nm.OrderNo
						}
					}
				}
				if foundOrderNo != "" {
					if _, uErr := store.DB.ExecContext(cctx, `
						UPDATE chat_conversations
						SET order_no = ?, updated_at = ?
						WHERE account_id = ? AND conversation_id = ? AND TRIM(COALESCE(order_no, '')) = ''
					`, foundOrderNo, nowStr, accountDBID, cid); uErr != nil {
						slog.Warn("backfill conversation order_no during impaas sync failed", "account_id", accountDBID, "conversation_id", cid, "err", uErr)
					}
				}
			}
			return nil
		}); wErr != nil {
			slog.Debug("impaas order discovery skipped", "account_id", accountDBID, "err", wErr)
		}
	}

	// Source C: Legacy MTOP pc.session.sync v3.0 + pc.message.sync v1.0
	if !riskStopped && ctx.Err() == nil {
		sessMaxPages := 1
		msgMaxPages := 1
		if fullHistory {
			sessMaxPages = 12
			msgMaxPages = 2
		}
		var sortIndex int64
		var lastSessID string
		seenSess := make(map[string]bool)
		for sp := 0; sp < sessMaxPages; sp++ {
			if ctx.Err() != nil {
				break
			}
			sRes := FetchSessionsPage(ctx, currentCookie, myIDs, 30, sortIndex, lastSessID, mtopOpts)
			if !sRes.Success {
				if sRes.RiskBlocked || sRes.SessionExpired {
					riskStopped = true
				}
				break
			}
			for _, sess := range sRes.Items {
				if sess.ConversationID == "" || seenSess[sess.ConversationID] {
					continue
				}
				seenSess[sess.ConversationID] = true
				isSellerSess := sess.Role == "seller" || (sess.ItemID != "" && myItemIDs[sess.ItemID])
				if !isSellerSess {
					continue
				}
				if sess.OrderNo != "" {
					addCandidate(sess.OrderNo, sess.ConversationID)
				}
				var msgVer int64
				for mp := 0; mp < msgMaxPages; mp++ {
					if ctx.Err() != nil {
						break
					}
					mRes := FetchMessagesPage(ctx, currentCookie, sess.ConversationID, myIDs, sess.Role, sess.PeerID, 50, msgVer, mtopOpts)
					if !mRes.Success {
						if mRes.RiskBlocked || mRes.SessionExpired {
							riskStopped = true
						}
						break
					}
					for _, msg := range mRes.Items {
						if msg.OrderNo != "" {
							addCandidate(msg.OrderNo, sess.ConversationID)
						}
						if len(msg.Payload) > 0 {
							if pb, jErr := json.Marshal(msg.Payload); jErr == nil {
								extractIDsFromText(string(pb), sess.ConversationID)
							}
						}
						extractIDsFromText(msg.Content, sess.ConversationID)
					}
					if !mRes.HasMore || mRes.NextVersion <= 0 || mRes.NextVersion == msgVer {
						break
					}
					msgVer = mRes.NextVersion
				}
				if riskStopped {
					break
				}
			}
			if riskStopped || !sRes.HasMore || sRes.NextSortIndex <= 0 || (sRes.NextSortIndex == sortIndex && sRes.NextSessionID == lastSessID) {
				break
			}
			sortIndex = sRes.NextSortIndex
			lastSessID = sRes.NextSessionID
		}
	}

	// 3. Filter candidate IDs and batch-hydrate via HydrateOrdersByIDs
	terminalInDB := make(map[string]bool)
	if !fullHistory {
		func() {
			tRows, tErr := rdb.QueryContext(ctx, `
				SELECT order_no FROM orders
				WHERE account_id = ? AND LOWER(status) IN ('completed', 'closed', 'refunded')
			`, accountDBID)
			if tErr != nil {
				return
			}
			defer tRows.Close()
			for tRows.Next() {
				var ono string
				if tRows.Scan(&ono) == nil && ono != "" {
					terminalInDB[ono] = true
				}
			}
			if rErr := tRows.Err(); rErr != nil {
				slog.Warn("iterate terminal orders during order sync failed", "account_id", accountDBID, "err", rErr)
			}
		}()
	}

	var candidates []string
	for ono := range convMap {
		if _, already := byOrderNo[ono]; already {
			continue
		}
		if !fullHistory && terminalInDB[ono] {
			continue
		}
		candidates = append(candidates, ono)
	}

	if len(candidates) > 0 && !riskStopped && ctx.Err() == nil {
		hydRes := HydrateOrdersByIDs(ctx, currentCookie, candidates, convMap, true, mtopOpts)
		if hydRes != nil {
			if hydRes.RiskControl && guard != nil {
				guard.OpenCircuit(accountDBID)
			}
			mergeIntoByOrderNo(hydRes.Orders)
		}
	}

	// 4. Upsert each OrderNode with strict history redline
	existingNos := make(map[string]bool)
	func() {
		eRows, eErr := rdb.QueryContext(ctx, `SELECT order_no FROM orders WHERE account_id = ?`, accountDBID)
		if eErr != nil {
			return
		}
		defer eRows.Close()
		for eRows.Next() {
			var ono string
			if eRows.Scan(&ono) == nil && ono != "" {
				existingNos[ono] = true
			}
		}
		if rErr := eRows.Err(); rErr != nil {
			slog.Warn("iterate existing order_nos during order sync failed", "account_id", accountDBID, "err", rErr)
		}
	}()

	source := "live"
	if fullHistory {
		source = "history"
	}

	for _, node := range byOrderNo {
		if !node.IsSeller || node.OrderNo == "" {
			continue
		}
		if node.ConversationID == "" {
			if cid := convMap[node.OrderNo]; cid != "" {
				node.ConversationID = cid
			}
		}
		paidAt := ParseOrderTime(node.PaidTime)
		orderIsHistory := fullHistory || !node.CanShip || (paidAt != nil && time.Since(*paidAt) > 24*time.Hour)
		wasExisting := existingNos[node.OrderNo]

		ord, _, uErr := UpsertSyncedOrder(ctx, store, accountDBID, node, source, orderIsHistory)
		if uErr != nil || ord == nil {
			continue
		}
		fetched++
		if !wasExisting {
			inserted++
			existingNos[node.OrderNo] = true
		}
		if !orderIsHistory && IsPaidPendingShipOrderStatus(ord.Status) && ShouldTriggerAutoFulfill(ord) {
			autoFulfillCandidates = append(autoFulfillCandidates, ord)
		}
	}

	return fetched, inserted, autoFulfillCandidates, nil
}

// RateOrder submits seller rating for a completed order:
// tries mtop.taobao.idle.merchant.rate.create v1.0, falls back to mtop.taobao.idle.rate.create v4.0.
func RateOrder(ctx context.Context, cookie, orderNo, content string, score int, opts *MTOPOptions) *OrderActionResult {
	clean := strings.TrimSpace(orderNo)
	if clean == "" {
		return &OrderActionResult{Success: false, Message: "订单号不能为空"}
	}
	if strings.TrimSpace(content) == "" {
		content = "感谢购买，祝您使用愉快！"
	}
	if score == 0 {
		score = 1
	}
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	o1 := *callOpts
	o1.Version = "1.0"
	o1.IsWrite = true
	res := MTOPCall(ctx, currentCookie, RatePublishAPI, map[string]any{
		"bizOrderId": clean,
		"orderId":    clean,
		"feedback":   content,
		"rateType":   score,
		"raterType":  1,
	}, &o1)
	if !res.Success && !res.SessionExpired && !res.RGV587 {
		o4 := *callOpts
		o4.Version = "4.0"
		o4.IsWrite = true
		c2cRes := MTOPCall(ctx, currentCookie, PersonalRateAPI, map[string]any{
			"tradeId":    clean,
			"orderId":    clean,
			"bizOrderId": clean,
			"feedback":   content,
			"rate":       score,
			"rateType":   score,
			"raterType":  1,
		}, &o4)
		if c2cRes.Success {
			res = c2cRes
		}
	}
	if res.Success {
		return &OrderActionResult{Success: true, Message: "订单评价成功", Raw: res}
	}
	return &OrderActionResult{Success: false, Message: "订单评价失败：" + firstNonEmpty(res.Error, "未知错误"), Raw: res}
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
				if (kl == "title" || kl == "statustext" || kl == "orderstatustext" || kl == "headtitle" || kl == "maintitle") {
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
