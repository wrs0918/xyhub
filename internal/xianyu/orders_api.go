package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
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
