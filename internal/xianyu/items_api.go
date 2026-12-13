package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/security"
)

const (
	SellerOrigin  = "https://seller.goofish.com"
	SellerReferer = "https://seller.goofish.com/?site=COMMONPRO"
	WebOrigin     = "https://www.goofish.com"
	WebPublishRef = "https://www.goofish.com/publish"

	XYHItemListAPI          = "mtop.idle.web.xyh.item.list"
	MaxXYHPageSize          = 20
	UserPublishItemsAPI     = "mtop.taobao.idle.user.publish.items"
	UserPublishItemsVersion = "9.3"
	UserPulloffItemsAPI     = "mtop.taobao.idle.user.pulloff.items"
	UserPulloffItemsVersion = "4.0"
	DraftListAPI            = "mtop.idle.idleitem.draft.list"
	DraftListVersion        = "1.0"

	BackendEditDetailAPI  = "mtop.idle.pc.backend.idleitem.editdetail"
	PersonalEditDetailAPI = "mtop.idle.pc.idleitem.editDetail"
	WebItemDetailAPI      = "mtop.taobao.idle.pc.detail"

	BackendEditAPI  = "mtop.idle.pc.backend.idleitem.edit"
	PersonalEditAPI = "mtop.idle.pc.idleitem.edit"

	DownshelfAPI        = "mtop.taobao.idle.item.downshelf"
	DownshelfAPIVersion = "2.0"
	BackendDownshelfAPI = "mtop.alibaba.idle.seller.pc.item.batch.offline"

	PolishAPI        = "mtop.taobao.idle.item.polish"
	DeleteAPI        = "com.taobao.idle.item.delete"
	DeleteAPIVersion = "1.1"
	BackendDeleteAPI = "mtop.alibaba.idle.seller.pc.item.delete"
)

var (
	sellerExtraParams  = map[string]string{"idle_site_biz_code": "COMMONPRO", "spm_cnt": "a21107h.42826273.0.0"}
	sellerExtraHeaders = map[string]string{"idle_site_biz_code": "COMMONPRO"}
	countRe            = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*(万)?`)
)

// FetchAllSellerItems paginates all seller item groups (xyh.item.list with pageSize <= 20,
// user.publish.items v9.3, user.pulloff.items v4.0, draft.list v1.0) with dedupe.
func FetchAllSellerItems(ctx context.Context, cookie, status string, maxPages int, opts *MTOPOptions) *ItemListResult {
	userID := ExtractAccountID(cookie)
	currentCookie := cookie
	normStatus := strings.ToLower(strings.TrimSpace(status))
	if normStatus == "" {
		normStatus = "all"
	}
	if maxPages <= 0 {
		maxPages = 50
	}
	if maxPages > 200 {
		maxPages = 200
	}

	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	byID := make(map[string]SellerItem)
	var orderIDs []string
	pagesFetched := 0
	partialError := false
	loggedMetricCards := 0

	absorb := func(cards []any, defStatus, source string) int {
		added := 0
		for _, entry := range cards {
			parsed := NormalizeSellerItem(entry, defStatus, source)
			if parsed == nil {
				continue
			}
			if loggedMetricCards < 2 {
				loggedMetricCards++
				slog.Info("item metrics raw keys",
					"item_id", parsed.ItemID,
					"source", source,
					"view", parsed.ViewCount,
					"want", parsed.WantCount,
					"exposure", parsed.ExposureCount,
					"keys", ExtractItemMetricRawKeys(entry),
				)
			}
			if prev, exists := byID[parsed.ItemID]; exists {
				byID[parsed.ItemID] = mergeSellerItem(prev, *parsed)
			} else {
				byID[parsed.ItemID] = *parsed
				orderIDs = append(orderIDs, parsed.ItemID)
				added++
			}
		}
		return added
	}

	collectItems := func() []SellerItem {
		out := make([]SellerItem, 0, len(orderIDs))
		for _, id := range orderIDs {
			out = append(out, byID[id])
		}
		return out
	}

	failFrom := func(res *MTOPResult, fallback string) *ItemListResult {
		msg := fallback
		if res != nil && res.Error != "" {
			msg = res.Error
		}
		items := collectItems()
		return &ItemListResult{
			Success:        false,
			Items:          items,
			Total:          len(items),
			Pages:          pagesFetched,
			Message:        msg,
			SessionExpired: res != nil && res.SessionExpired,
			RiskControl:    res != nil && (res.RiskControl || res.RiskBlocked || res.RGV587),
			RGV587:         res != nil && res.RGV587,
			Raw:            res,
		}
	}

	var pageXYHGroup func(grp map[string]any, defSt string) *MTOPResult
	pageXYHGroup = func(grp map[string]any, defSt string) *MTOPResult {
		var nextPageModel any
		var nextPageNum any
		var discoveredGroups []map[string]any

		for pno := 1; pno <= maxPages; pno++ {
			req := map[string]any{
				"needGroupInfo": grp == nil && pno == 1,
				"pageNumber":    pno,
				"pageSize":      MaxXYHPageSize,
				"userId":        userID,
			}
			if grp != nil {
				for _, k := range []string{"groupId", "groupName", "defaultGroup", "groupSortId", "filterPanelGroupId"} {
					if v, ok := grp[k]; ok && v != nil {
						req[k] = v
					}
				}
			} else if normStatus == "online" || normStatus == "offline" || normStatus == "sold" {
				req["itemStatus"] = normStatus
			}
			if nextPageModel != nil {
				req["nextPageModel"] = nextPageModel
			}
			if nextPageNum != nil {
				req["nextPageNum"] = nextPageNum
			}

			o := *callOpts
			o.Version = "1.0"
			res := MTOPCall(ctx, currentCookie, XYHItemListAPI, req, &o)
			if !res.Success {
				if isFatalRiskOrAuth(res) || (grp == nil && pno == 1) {
					return res
				}
				partialError = true
				break
			}
			pagesFetched++
			dnode := res.InnerData()
			if grp == nil && pno == 1 && dnode != nil {
				for _, rawG := range asSlice(dnode["itemGroupList"]) {
					if gm := asMap(rawG); gm != nil {
						discoveredGroups = append(discoveredGroups, gm)
					}
				}
			}
			cards := extractRawItemCards(dnode)
			added := absorb(cards, defSt, "xyh")
			if dnode != nil {
				nextPageModel = dnode["nextPageModel"]
				nextPageNum = dnode["nextPageNum"]
			}
			hasNext := dnode != nil && (asBool(dnode["nextPage"]) || asBool(dnode["hasMore"]))
			if !hasNext || len(cards) == 0 || (pno > 1 && added == 0 && nextPageModel == nil && nextPageNum == nil) {
				break
			}
			if pno == maxPages {
				partialError = true
			}
		}

		if grp == nil && len(discoveredGroups) > 0 {
			for _, g := range discoveredGroups {
				if asBool(g["defaultGroup"]) || g["groupId"] == nil {
					continue
				}
				gStatus := inferGroupStatus(asString(g["groupName"]), "online")
				if normStatus != "all" && normStatus != gStatus {
					continue
				}
				if errRes := pageXYHGroup(g, gStatus); errRes != nil {
					if isFatalRiskOrAuth(errRes) {
						return errRes
					}
					partialError = true
				}
			}
		}
		return nil
	}

	defSt := "online"
	if normStatus == "online" || normStatus == "offline" || normStatus == "sold" {
		defSt = normStatus
	}
	if normStatus == "all" || normStatus == "online" || normStatus == "offline" || normStatus == "sold" {
		if errRes := pageXYHGroup(nil, defSt); errRes != nil {
			return failFrom(errRes, "查询卖家主页商品列表失败")
		}
	}

	// 2. user.publish.items v9.3
	if normStatus == "all" || normStatus == "online" || normStatus == "auditing" {
		for pno := 1; pno <= maxPages; pno++ {
			o := *callOpts
			o.Version = UserPublishItemsVersion
			pubRes := MTOPCall(ctx, currentCookie, UserPublishItemsAPI, map[string]any{
				"pageNumber":   pno,
				"rowsPerPage":  MaxXYHPageSize,
				"auctionTypes": []string{"b", "d", "a"},
				"onlineSubTab": 1,
				"tabChange":    pno == 1,
			}, &o)
			if !pubRes.Success {
				if isFatalRiskOrAuth(pubRes) {
					return failFrom(pubRes, "查询卖家在售商品失败")
				}
				partialError = true
				break
			}
			pagesFetched++
			dnode := pubRes.InnerData()
			cards := extractRawItemCards(dnode)
			added := absorb(cards, "online", "publish_items")
			if dnode == nil || !asBool(dnode["nextPage"]) || len(cards) == 0 || (pno > 1 && added == 0) {
				break
			}
			if pno == maxPages {
				partialError = true
			}
		}
	}

	// 3. user.pulloff.items v4.0
	if normStatus == "all" || normStatus == "offline" || normStatus == "sold" || normStatus == "auditing" {
		for pno := 1; pno <= maxPages; pno++ {
			o := *callOpts
			o.Version = UserPulloffItemsVersion
			offRes := MTOPCall(ctx, currentCookie, UserPulloffItemsAPI, map[string]any{
				"rowsPerPage":  MaxXYHPageSize,
				"pageNumber":   pno,
				"auctionTypes": []string{"a", "b", "d"},
			}, &o)
			if !offRes.Success {
				if isFatalRiskOrAuth(offRes) {
					return failFrom(offRes, "查询已下架商品列表失败")
				}
				partialError = true
				break
			}
			pagesFetched++
			dnode := offRes.InnerData()
			rawCards := asSlice(dnode["cardList"])
			var filtered []any
			for _, c := range rawCards {
				cm := asMap(c)
				if cm == nil {
					continue
				}
				if cm["cardType"] == nil || asInt(cm["cardType"]) == 4001 || asMap(cm["cardData"]) != nil {
					filtered = append(filtered, cm)
				}
			}
			added := absorb(filtered, "offline", "pulloff")
			if dnode == nil || !asBool(dnode["nextPage"]) || len(filtered) == 0 || (pno > 1 && added == 0) {
				break
			}
			if pno == maxPages {
				partialError = true
			}
		}
	}

	// 4. draft.list v1.0
	if normStatus == "all" || normStatus == "draft" {
		o := *callOpts
		o.Version = DraftListVersion
		draftRes := MTOPCall(ctx, currentCookie, DraftListAPI, map[string]any{}, &o)
		if !draftRes.Success {
			if isFatalRiskOrAuth(draftRes) || normStatus == "draft" {
				return failFrom(draftRes, "查询云端草稿失败")
			}
			partialError = true
		} else {
			pagesFetched++
			absorb(extractRawItemCards(draftRes.InnerData()), "draft", "")
		}
	}

	allItems := collectItems()
	var items []SellerItem
	if normStatus == "online" || normStatus == "auditing" || normStatus == "offline" || normStatus == "sold" || normStatus == "draft" {
		for _, it := range allItems {
			if it.Status == normStatus {
				items = append(items, it)
			}
		}
	} else {
		items = allItems
	}

	counts := map[string]int{"online": 0, "auditing": 0, "offline": 0, "sold": 0, "draft": 0}
	for _, it := range items {
		counts[it.Status]++
	}
	return &ItemListResult{
		Success:  true,
		Items:    items,
		Total:    len(items),
		Pages:    pagesFetched,
		Counts:   counts,
		Complete: normStatus == "all" && !partialError,
		Message:  "ok",
	}
}

// GetItemDetail fetches an editable snapshot for a single Xianyu item.
func GetItemDetail(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemDetailResult {
	cleanID := strings.TrimSpace(itemID)
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	bo := *callOpts
	bo.Version = "1.0"
	bo.Origin = SellerOrigin
	bo.Referer = SellerReferer
	bo.ExtraParams = sellerExtraParams
	bo.ExtraHeaders = sellerExtraHeaders
	backendRes := MTOPCall(ctx, currentCookie, BackendEditDetailAPI, map[string]any{
		"itemId":       cleanID,
		"publishScene": "pcBackendPublish",
	}, &bo)
	if backendRes.Success {
		snap := extractSnapshotDict(backendRes)
		if snap == nil {
			snap = map[string]any{}
		}
		if _, ok := snap["itemId"]; !ok {
			snap["itemId"] = cleanID
		}
		return &ItemDetailResult{
			Success:    true,
			Item:       NormalizeSellerItem(snap, "online", ""),
			Snapshot:   snap,
			IsFishShop: true,
			Message:    "ok",
			Raw:        backendRes,
		}
	}
	if backendRes.SessionExpired || backendRes.RGV587 {
		return &ItemDetailResult{
			Success: false,
			Message: firstNonEmpty(backendRes.Error, "获取商品详情失败"),
			Raw:     backendRes,
		}
	}

	po := *callOpts
	po.Version = "1.0"
	po.Origin = WebOrigin
	po.Referer = WebPublishRef
	personalRes := MTOPCall(ctx, currentCookie, PersonalEditDetailAPI, map[string]any{"itemId": cleanID}, &po)
	if personalRes.Success {
		snap := extractSnapshotDict(personalRes)
		if snap == nil {
			snap = map[string]any{}
		}
		if _, ok := snap["itemId"]; !ok {
			snap["itemId"] = cleanID
		}
		return &ItemDetailResult{
			Success:    true,
			Item:       NormalizeSellerItem(snap, "online", ""),
			Snapshot:   snap,
			IsFishShop: false,
			Message:    "ok",
			Raw:        personalRes,
		}
	}

	if shouldTryBackendFallback(personalRes) {
		wo := *callOpts
		wo.Version = "1.0"
		webRes := MTOPCall(ctx, currentCookie, WebItemDetailAPI, map[string]any{"itemId": cleanID}, &wo)
		if webRes.Success {
			snap := extractSnapshotDict(webRes)
			if snap == nil {
				snap = map[string]any{}
			}
			if _, ok := snap["itemId"]; !ok {
				snap["itemId"] = cleanID
			}
			return &ItemDetailResult{
				Success:    true,
				Item:       NormalizeSellerItem(snap, "online", ""),
				Snapshot:   snap,
				IsFishShop: false,
				Message:    "ok",
				Raw:        webRes,
			}
		}
	}

	return &ItemDetailResult{
		Success: false,
		Message: firstNonEmpty(personalRes.Error, backendRes.Error, "获取商品详情失败"),
		Raw:     personalRes,
	}
}

// EditOnlineItem fetches the item snapshot, applies partial edits, and submits idleitem.edit.
func EditOnlineItem(ctx context.Context, cookie, itemID string, params *ItemEditParams, opts *MTOPOptions) *ItemMutationResult {
	cleanID := strings.TrimSpace(itemID)
	currentCookie := cookie
	accountID := ExtractAccountID(cookie)
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	detail := GetItemDetail(ctx, currentCookie, cleanID, callOpts)
	if !detail.Success || detail.Snapshot == nil {
		return &ItemMutationResult{
			Success: false,
			Message: firstNonEmpty(detail.Message, "无法获取商品编辑快照"),
			Raw:     detail.Raw,
		}
	}

	payload, err := buildMergedEditPayload(ctx, detail.Snapshot, cleanID, currentCookie, accountID, detail.IsFishShop, params, callOpts)
	if err != nil {
		return &ItemMutationResult{Success: false, Message: err.Error()}
	}

	doEditCall := func() *MTOPResult {
		if detail.IsFishShop {
			rawJSON, _ := marshalCompactJSON(payload)
			bo := *callOpts
			bo.Version = "1.0"
			bo.Origin = SellerOrigin
			bo.Referer = SellerReferer
			bo.ExtraParams = sellerExtraParams
			bo.ExtraHeaders = sellerExtraHeaders
			bo.IsWrite = true
			return MTOPCall(ctx, currentCookie, BackendEditAPI, map[string]any{"inputJson": string(rawJSON)}, &bo)
		}
		po := *callOpts
		po.Version = "1.0"
		po.Origin = WebOrigin
		po.Referer = WebPublishRef
		po.IsWrite = true
		return MTOPCall(ctx, currentCookie, PersonalEditAPI, payload, &po)
	}

	editRes := doEditCall()
	if !editRes.Success && (strings.Contains(editRes.Error, "MULTI_INVENTORY_ITEM_CAN_NOT_PUBLISH") || strings.Contains(editRes.Error, "不能发布多库存")) {
		if detail.IsFishShop {
			payload["quantity"] = 1
		} else {
			payload["quantity"] = "1"
		}
		suffix := "0000"
		if len(accountID) >= 4 {
			suffix = accountID[len(accountID)-4:]
		}
		payload["uniqueCode"] = fmt.Sprintf("%d%s", time.Now().UnixMilli(), suffix)
		editRes = doEditCall()
	}

	if editRes.Success {
		var uploadedURLs []string
		for _, entry := range asSlice(payload["imageInfoDOList"]) {
			if em := asMap(entry); em != nil && asInt(em["type"]) == 0 {
				if u := strings.TrimSpace(asString(em["url"])); u != "" {
					uploadedURLs = append(uploadedURLs, u)
				}
			}
		}
		return &ItemMutationResult{
			Success:           true,
			Message:           "商品编辑成功",
			UploadedImageURLs: uploadedURLs,
			Raw:               editRes,
		}
	}
	return &ItemMutationResult{
		Success: false,
		Message: "商品编辑失败：" + firstNonEmpty(editRes.Error, "闲鱼接口返回失败"),
		Raw:     editRes,
	}
}

// ShelveItem re-shelves an offline item by re-submitting its snapshot via idleitem.edit.
func ShelveItem(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult {
	res := EditOnlineItem(ctx, cookie, itemID, nil, opts)
	if res.Success {
		return &ItemMutationResult{Success: true, Message: "商品上架成功", Raw: res.Raw}
	}
	msg := res.Message
	if strings.HasPrefix(msg, "商品编辑失败：") {
		msg = strings.Replace(msg, "商品编辑失败：", "商品上架失败：", 1)
	} else if !strings.HasPrefix(msg, "商品上架失败") {
		msg = "商品上架失败：" + firstNonEmpty(msg, "未知错误")
	}
	return &ItemMutationResult{Success: false, Message: msg, Raw: res.Raw}
}

// UnshelveItem takes an online item offline via mtop.taobao.idle.item.downshelf v2.0.
func UnshelveItem(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult {
	cleanID := strings.TrimSpace(itemID)
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	o := *callOpts
	o.Version = DownshelfAPIVersion
	o.IsWrite = true
	res := MTOPCall(ctx, currentCookie, DownshelfAPI, map[string]any{"itemId": cleanID}, &o)
	if !res.Success && shouldTryBackendFallback(res) {
		bo := *callOpts
		bo.Version = "1.0"
		bo.Origin = SellerOrigin
		bo.Referer = SellerReferer
		bo.ExtraParams = sellerExtraParams
		bo.ExtraHeaders = sellerExtraHeaders
		bo.IsWrite = true
		bRes := MTOPCall(ctx, currentCookie, BackendDownshelfAPI, map[string]any{
			"itemId":  cleanID,
			"itemIds": []string{cleanID},
		}, &bo)
		if bRes.Success {
			res = bRes
		}
	}
	if res.Success {
		return &ItemMutationResult{Success: true, Message: "商品下架成功", Raw: res}
	}
	return &ItemMutationResult{
		Success: false,
		Message: "商品下架失败：" + firstNonEmpty(res.Error, "未知错误"),
		Raw:     res,
	}
}

var polishFailureKeywords = []string{
	"失败", "不能", "无法", "限制", "已擦亮", "上限", "频繁", "不支持", "请到", "升级",
}

func polishBusinessOutcome(data map[string]any) (bool, string) {
	return polishBusinessOutcomeDepth(data, 0)
}

func polishBusinessOutcomeDepth(data map[string]any, depth int) (bool, string) {
	if len(data) == 0 {
		return true, ""
	}

	pickMsg := func(m map[string]any) string {
		for _, k := range []string{"errorMsg", "errMsg", "msg", "message", "errorCode", "errCode", "error_code"} {
			if v, ok := m[k]; ok && v != nil {
				if s := strings.TrimSpace(fmt.Sprint(v)); s != "" && s != "<nil>" {
					return s
				}
			}
		}
		return ""
	}

	for _, k := range []string{"success", "isSuccess", "succeed"} {
		if v, ok := data[k]; ok && v != nil {
			switch tv := v.(type) {
			case bool:
				if !tv {
					return false, firstNonEmpty(pickMsg(data), "业务返回未成功")
				}
			case string:
				if strings.EqualFold(strings.TrimSpace(tv), "false") {
					return false, firstNonEmpty(pickMsg(data), "业务返回未成功")
				}
			}
		}
	}

	if v, ok := data["result"]; ok && v != nil {
		if b, isBool := v.(bool); isBool && !b {
			return false, firstNonEmpty(pickMsg(data), "业务返回未成功")
		}
	}

	for _, k := range []string{"errorCode", "errCode", "error_code"} {
		if v, ok := data[k]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" && s != "<nil>" && s != "0" {
				return false, firstNonEmpty(pickMsg(data), s)
			}
		}
	}

	if v, ok := data["code"]; ok && v != nil {
		codeStr := strings.TrimSpace(fmt.Sprint(v))
		switch strings.ToUpper(codeStr) {
		case "", "0", "200", "SUCCESS":
		default:
			return false, firstNonEmpty(pickMsg(data), codeStr)
		}
	}

	for _, k := range []string{"errorMsg", "errMsg", "message", "msg"} {
		if v, ok := data[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s == "" || s == "<nil>" {
				continue
			}
			for _, kw := range polishFailureKeywords {
				if strings.Contains(s, kw) {
					return false, s
				}
			}
		}
	}

	if depth < 1 {
		for _, k := range []string{"result", "model"} {
			if sub, ok := data[k].(map[string]any); ok && len(sub) > 0 {
				if subOK, subMsg := polishBusinessOutcomeDepth(sub, depth+1); !subOK {
					return false, firstNonEmpty(subMsg, pickMsg(data), "业务返回未成功")
				}
			}
		}
	}

	return true, ""
}

func friendlyPolishError(ret []string, fallback string) (string, bool) {
	joined := strings.Join(ret, "; ")
	upper := strings.ToUpper(joined)
	if strings.Contains(upper, "FAIL_BIZ_IDLEITEM_POLISH_AGAIN") ||
		strings.Contains(joined, "已经擦亮") ||
		strings.Contains(joined, "已擦亮") ||
		strings.Contains(fallback, "已经擦亮") ||
		strings.Contains(fallback, "已擦亮") {
		return "今天已经擦亮过了（闲鱼每件商品每天只能擦亮一次）", true
	}
	if strings.Contains(upper, "RGV587") || strings.Contains(joined, "滑块") || strings.Contains(fallback, "滑块") {
		return "触发闲鱼风控滑块验证，请在「账号管理」用托管浏览器完成验证后再试", false
	}
	if strings.Contains(upper, "FAIL_SYS_SESSION_EXPIRED") || strings.Contains(upper, "SESSION_EXPIRED") {
		return "闲鱼登录已过期，请重新扫码登录", false
	}
	rawMsg := strings.TrimSpace(firstNonEmpty(fallback, joined, "未知错误"))
	return "商品擦亮失败：" + rawMsg, false
}

// PolishItem polishes ("擦亮") an online item via mtop.taobao.idle.item.polish.
func PolishItem(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult {
	cleanID := strings.TrimSpace(itemID)
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	o.IsWrite = true
	res := MTOPCall(ctx, cookie, PolishAPI, map[string]any{"itemId": cleanID}, o)

	dataJSON := "{}"
	if len(res.Data) > 0 {
		if rawBytes, err := json.Marshal(res.Data); err == nil {
			dataJSON = security.Redact(string(rawBytes))
			if len(dataJSON) > 1500 {
				dataJSON = dataJSON[:1500] + "...(truncated)"
			}
		}
	}
	slog.Info("xianyu polish result", "item_id", cleanID, "ret", res.Ret, "data", dataJSON)

	if res.Success {
		if ok, bizMsg := polishBusinessOutcome(res.Data); !ok {
			msg, already := friendlyPolishError(res.Ret, firstNonEmpty(bizMsg, "业务返回未成功"))
			return &ItemMutationResult{
				Success:         false,
				AlreadyPolished: already,
				Message:         msg,
				Raw:             res,
			}
		}
		return &ItemMutationResult{Success: true, Message: "商品擦亮成功", Raw: res}
	}
	if res.SessionExpired {
		return &ItemMutationResult{
			Success: false,
			Message: "闲鱼登录已过期，请重新扫码登录",
			Raw:     res,
		}
	}
	if res.RGV587 || res.RiskBlocked {
		return &ItemMutationResult{
			Success: false,
			Message: "触发闲鱼风控滑块验证，请在「账号管理」用托管浏览器完成验证后再试",
			Raw:     res,
		}
	}
	msg, already := friendlyPolishError(res.Ret, res.Error)
	return &ItemMutationResult{
		Success:         false,
		AlreadyPolished: already,
		Message:         msg,
		Raw:             res,
	}
}

// DeleteItem deletes an item via com.taobao.idle.item.delete v1.1 (NOT mtop.taobao.*).
// Auto-downshelves if required and falls back to fish-shop delete endpoint when applicable.
func DeleteItem(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult {
	cleanID := strings.TrimSpace(itemID)
	currentCookie := cookie
	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	o := *callOpts
	o.Version = DeleteAPIVersion
	o.IsWrite = true
	res := MTOPCall(ctx, currentCookie, DeleteAPI, map[string]any{"itemId": cleanID}, &o)
	if !res.Success && strings.Contains(res.Error, "下架") {
		downRes := UnshelveItem(ctx, currentCookie, cleanID, callOpts)
		if downRes.Success {
			res = MTOPCall(ctx, currentCookie, DeleteAPI, map[string]any{"itemId": cleanID}, &o)
		}
	}
	if !res.Success && shouldTryBackendFallback(res) {
		bo := *callOpts
		bo.Version = "1.0"
		bo.Origin = SellerOrigin
		bo.Referer = SellerReferer
		bo.ExtraParams = sellerExtraParams
		bo.ExtraHeaders = sellerExtraHeaders
		bo.IsWrite = true
		bRes := MTOPCall(ctx, currentCookie, BackendDeleteAPI, map[string]any{
			"itemId":  cleanID,
			"draftId": nil,
		}, &bo)
		if bRes.Success {
			res = bRes
		}
	}
	if res.Success {
		return &ItemMutationResult{Success: true, Message: "商品删除成功", Raw: res}
	}
	return &ItemMutationResult{
		Success: false,
		Message: "商品删除失败：" + firstNonEmpty(res.Error, "未知错误"),
		Raw:     res,
	}
}

func buildMergedEditPayload(
	ctx context.Context,
	snapshot map[string]any,
	itemID, cookie, accountID string,
	isFishShop bool,
	params *ItemEditParams,
	opts *MTOPOptions,
) (map[string]any, error) {
	textDTO := asMap(snapshot["itemTextDTO"])
	oldTitle := firstNonEmpty(mapStr(textDTO, "title"), asString(snapshot["title"]))
	oldDesc := firstNonEmpty(mapStr(textDTO, "desc"), asString(snapshot["desc"]), asString(snapshot["description"]), oldTitle)

	newTitle := oldTitle
	newDesc := oldDesc
	if params != nil && params.Title != nil {
		newTitle = strings.TrimSpace(*params.Title)
	}
	if params != nil && params.Description != nil {
		newDesc = strings.TrimSpace(*params.Description)
	}
	if newTitle == "" {
		return nil, fmt.Errorf("商品标题不能为空")
	}
	if newDesc == "" {
		newDesc = newTitle
	}

	oldPrice := ParsePriceCNY(snapshot)
	targetPrice := oldPrice
	if targetPrice <= 0 {
		targetPrice = 1.0
	}
	if params != nil && params.PriceCNY != nil {
		targetPrice = *params.PriceCNY
	}
	targetQty := asInt(snapshot["quantity"])
	if targetQty <= 0 {
		targetQty = 1
	}
	if params != nil && params.Quantity != nil {
		targetQty = *params.Quantity
	}
	if targetQty < 0 {
		targetQty = 0
	}
	if !isFishShop && targetQty > 1 {
		targetQty = 1
	}

	// Preserve images or upload new ones
	var normalizedImages []map[string]any
	if params != nil && len(params.ImagePaths) > 0 {
		snapIdx := snapshotImageIndex(snapshot)
		limit := len(params.ImagePaths)
		if limit > 9 {
			limit = 9
		}
		for idx, rawImg := range params.ImagePaths[:limit] {
			imgStr := strings.TrimSpace(rawImg)
			if imgStr == "" {
				continue
			}
			var entry map[string]any
			if prev, ok := snapIdx[imgStr]; ok {
				entry = normalizeSnapshotImage(prev)
			} else {
				var err error
				entry, err = UploadPublishImage(ctx, imgStr, cookie, params.StaticRoot, opts)
				if err != nil {
					return nil, fmt.Errorf("第 %d 张图片上传失败：%w", idx+1, err)
				}
			}
			entry["major"] = len(normalizedImages) == 0
			normalizedImages = append(normalizedImages, entry)
		}
	} else {
		for _, entry := range asSlice(snapshot["imageInfoDOList"]) {
			em := asMap(entry)
			if em != nil && asInt(em["type"]) == 0 && strings.TrimSpace(asString(em["url"])) != "" {
				n := normalizeSnapshotImage(em)
				n["major"] = len(normalizedImages) == 0
				normalizedImages = append(normalizedImages, n)
			}
		}
	}

	var mediaList []any
	for _, v := range snapshotVideoItems(snapshot) {
		mediaList = append(mediaList, v)
	}
	for _, img := range normalizedImages {
		mediaList = append(mediaList, img)
	}

	priceDTO := cloneShallowMap(asMap(snapshot["itemPriceDTO"]))
	newCent := int64(math.Round(targetPrice * 100))
	origCent := asInt64(priceDTO["origPriceInCent"])
	if origCent < newCent {
		origCent = newCent
	}
	priceDTO["priceInCent"] = strconv.FormatInt(newCent, 10)
	priceDTO["origPriceInCent"] = strconv.FormatInt(origCent, 10)

	postFeeDTO := asMap(snapshot["itemPostFeeDTO"])
	if len(postFeeDTO) == 0 {
		postFeeDTO = map[string]any{
			"canFreeShipping": false,
			"supportFreight":  false,
			"onlyTakeSelf":    false,
		}
	}

	suffix := "0000"
	if len(accountID) >= 4 {
		suffix = accountID[len(accountID)-4:]
	}
	qtyField := any(strconv.Itoa(targetQty))
	scene := "pcMainPublish"
	if isFishShop {
		qtyField = targetQty
		scene = "pcBackendPublish"
	}

	labelExt := asSlice(snapshot["itemLabelExtList"])
	if labelExt == nil {
		labelExt = []any{}
	}
	rights := asSlice(snapshot["userRightsProtocols"])
	if rights == nil {
		rights = []any{}
	}

	payload := map[string]any{
		"itemId":              itemID,
		"freebies":            asBool(snapshot["freebies"]),
		"itemTypeStr":         firstNonEmpty(asString(snapshot["itemTypeStr"]), "b"),
		"quantity":            qtyField,
		"simpleItem":          "true",
		"imageInfoDOList":     mediaList,
		"itemTextDTO":         buildItemTextDTO(newTitle, newDesc),
		"itemLabelExtList":    labelExt,
		"userRightsProtocols": rights,
		"itemPostFeeDTO":      postFeeDTO,
		"itemAddrDTO":         asMap(snapshot["itemAddrDTO"]),
		"itemPriceDTO":        priceDTO,
		"defaultPrice":        false,
		"itemCatDTO":          asMap(snapshot["itemCatDTO"]),
		"uniqueCode":          fmt.Sprintf("%d%s", time.Now().UnixMilli(), suffix),
		"sourceId":            scene,
		"bizcode":             "pcMainPublish",
		"publishScene":        scene,
	}

	if skuRaw := asSlice(snapshot["itemSkuList"]); len(skuRaw) > 0 {
		skuList := make([]any, 0, len(skuRaw))
		for _, s := range skuRaw {
			if sm := asMap(s); sm != nil {
				cp := cloneShallowMap(sm)
				if params != nil && params.PriceCNY != nil {
					cp["priceInCent"] = strconv.FormatInt(newCent, 10)
				}
				if params != nil && params.Quantity != nil && len(skuRaw) == 1 {
					cp["quantity"] = targetQty
				}
				skuList = append(skuList, cp)
			}
		}
		payload["itemSkuList"] = skuList
		if props := asSlice(snapshot["itemProperties"]); props != nil {
			payload["itemProperties"] = props
		}
	}
	return payload, nil
}
