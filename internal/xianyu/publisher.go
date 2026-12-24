package xianyu

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	PersonalPublishAPI   = "mtop.idle.pc.idleitem.publish"
	BackendPublishAPI    = "mtop.idle.pc.backend.idleitem.publish"
	PersonalPregetAPI    = "mtop.idle.pc.idleitem.preget"
	BackendPregetAPI     = "mtop.idle.pc.backend.idleitem.preget"
	CategoryRecommendAPI = "mtop.taobao.idle.kgraph.property.recommend"
	CategoryRecommendVer = "2.0"
)

var itemIDFromURLRe = regexp.MustCompile(`(?i)[?&](?:id|itemId)=(\d+)|/item/(\d+)`)

// CapabilityResult describes whether a Xianyu account is a fish-shop ("鱼小铺") or personal seller.
type CapabilityResult struct {
	Success                   bool           `json:"success"`
	IsFishShop                bool           `json:"is_fish_shop"`
	SellerType                string         `json:"seller_type"` // fish_shop | personal
	DetectionReliable         bool           `json:"detection_reliable"`
	DetectionUnreliableReason string         `json:"detection_unreliable_reason,omitempty"`
	AccountInvalid            bool           `json:"account_invalid"`
	CookiesStr                string         `json:"-"`
	CommissionConfig          map[string]any `json:"commission_config,omitempty"`
	Message                   string         `json:"message"`
}

// PublishSpec defines one specification dimension (e.g. "套餐": ["月卡", "年卡"]).
type PublishSpec struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// PublishSKU defines one SKU combination's price and stock for fish-shop multi-SKU publishing.
type PublishSKU struct {
	SpecValues []string `json:"spec_values"`
	PriceCNY   float64  `json:"price_cny"`
	Quantity   int      `json:"quantity"`
}

// PublishInput encapsulates listing fields for PublishItem.
type PublishInput struct {
	Title          string
	Description    string
	PriceCNY       float64
	OriginalPrice  float64
	Quantity       int
	CategoryID     string
	CategoryName   string
	ShippingMethod string // free | distance | fixed | none
	Postage        float64
	SupportPickup  bool
	Address        map[string]any
	ImagePaths     []string
	Videos         []VideoUploadInput
	StaticRoot     string
	FishShop       *bool
	Specs          []PublishSpec
	SKUs           []PublishSKU
}

// PublishResult is returned by PublishItem.
type PublishResult struct {
	Success              bool   `json:"success"`
	Message              string `json:"message"`
	ItemID               string `json:"item_id,omitempty"`
	PlatformItemID       string `json:"platform_item_id,omitempty"`
	ItemURL              string `json:"item_url,omitempty"`
	EffectiveQuantity    int    `json:"effective_quantity,omitempty"`
	QuantityAdjusted     bool   `json:"quantity_adjusted,omitempty"`
	AccountInvalid       bool   `json:"account_invalid"`
	CookiesStr           string `json:"-"`
	RequestStatusUnknown bool   `json:"_request_status_unknown,omitempty"`
}

// DetectCapability checks whether the account has fish-shop ("鱼小铺") seller backend capability.
func DetectCapability(ctx context.Context, cookie string, opts *MTOPOptions) *CapabilityResult {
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
	bo.ExtraHeaders = map[string]string{
		"idle_site_biz_code":        "COMMONPRO",
		"idle_user_group_member_id": "",
	}
	backendRes := MTOPCall(ctx, currentCookie, BackendPregetAPI, map[string]any{"publishScene": "pcBackendPublish"}, &bo)
	if backendRes.Cookie != "" {
		currentCookie = backendRes.Cookie
	}
	if backendRes.SessionExpired || backendRes.AccountInvalid && backendRes.SessionExpired {
		return &CapabilityResult{
			Success:        false,
			AccountInvalid: true,
			CookiesStr:     currentCookie,
			Message:        firstNonEmpty(backendRes.Error, "登录态已失效"),
		}
	}
	if backendRes.Success {
		isShop, comm, _, _ := parseCapabilityData(backendRes.InnerData())
		if isShop != nil && *isShop {
			return &CapabilityResult{
				Success:           true,
				IsFishShop:        true,
				SellerType:        "fish_shop",
				DetectionReliable: true,
				CookiesStr:        currentCookie,
				CommissionConfig:  comm,
				Message:           "鱼小铺卖家",
			}
		}
	}

	reliable, reason := evaluateBackendFallbackTrust(backendRes)

	po := *callOpts
	po.Version = "1.0"
	po.Origin = WebOrigin
	po.Referer = WebPublishRef
	po.ExtraParams = map[string]string{"spm_cnt": "a21ybx.publish.0.0"}
	personalRes := MTOPCall(ctx, currentCookie, PersonalPregetAPI, map[string]any{}, &po)
	if personalRes.Cookie != "" {
		currentCookie = personalRes.Cookie
	}
	if !personalRes.Success {
		return &CapabilityResult{
			Success:        false,
			AccountInvalid: personalRes.AccountInvalid || personalRes.SessionExpired,
			CookiesStr:     currentCookie,
			Message:        firstNonEmpty(personalRes.Error, "账号发布能力检测失败"),
		}
	}
	isShop, comm, _, _ := parseCapabilityData(personalRes.InnerData())
	shopFlag := isShop != nil && *isShop
	sellerType := "personal"
	if shopFlag {
		sellerType = "fish_shop"
		reliable = true
		reason = ""
	}
	return &CapabilityResult{
		Success:                   true,
		IsFishShop:                shopFlag,
		SellerType:                sellerType,
		DetectionReliable:         reliable,
		DetectionUnreliableReason: reason,
		CookiesStr:                currentCookie,
		CommissionConfig:          comm,
		Message:                   "ok",
	}
}

// RecommendCategory calls mtop.taobao.idle.kgraph.property.recommend v2.0 to predict category IDs.
func RecommendCategory(ctx context.Context, cookie, accountID, title, description string, imageItems []map[string]any, opts *MTOPOptions) (map[string]string, string) {
	currentCookie := cookie
	var imgs []any
	for _, img := range imageItems {
		if asInt(img["type"]) == 0 && len(imgs) < 9 {
			imgs = append(imgs, img)
		}
	}
	suffix := "0000"
	if len(accountID) >= 4 {
		suffix = accountID[len(accountID)-4:]
	}
	o := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})
	o.Version = CategoryRecommendVer
	o.Origin = WebOrigin
	o.Referer = WebPublishRef
	o.ExtraParams = map[string]string{"spm_cnt": "a21ybx.publish.0.0"}

	res := MTOPCall(ctx, currentCookie, CategoryRecommendAPI, map[string]any{
		"title":        title,
		"description":  description,
		"lockCpv":      false,
		"multiSKU":     false,
		"publishScene": "mainPublish",
		"scene":        "newPublishChoice",
		"uniqueCode":   fmt.Sprintf("%d%s", time.Now().UnixMilli(), suffix),
		"imageInfos":   imgs,
	}, o)
	if res.Cookie != "" {
		currentCookie = res.Cookie
	}
	if !res.Success {
		return nil, currentCookie
	}
	return parseCategoryRecommendResponse(res.Data), currentCookie
}

// PublishItem publishes a single item to Xianyu (supporting both personal & fish-shop sellers + optional video).
func PublishItem(ctx context.Context, cookie string, input PublishInput, opts *MTOPOptions) *PublishResult {
	currentCookie := cookie
	accountID := firstNonEmpty(ExtractAccountID(cookie), "0000")

	title := strings.TrimSpace(input.Title)
	desc := strings.TrimSpace(input.Description)
	if title == "" || desc == "" {
		return &PublishResult{Success: false, Message: "商品标题和商品描述不能为空", CookiesStr: currentCookie}
	}
	if len(input.ImagePaths) == 0 {
		return &PublishResult{Success: false, Message: "请至少上传一张商品图片", CookiesStr: currentCookie}
	}
	if input.PriceCNY <= 0 {
		return &PublishResult{Success: false, Message: "商品售价必须大于 0", CookiesStr: currentCookie}
	}

	isFishShop := false
	if input.FishShop != nil {
		isFishShop = *input.FishShop
	} else {
		capRes := DetectCapability(ctx, currentCookie, opts)
		currentCookie = firstNonEmpty(capRes.CookiesStr, currentCookie)
		if !capRes.Success {
			return &PublishResult{
				Success:        false,
				Message:        firstNonEmpty(capRes.Message, "账号发布能力检测失败"),
				AccountInvalid: capRes.AccountInvalid,
				CookiesStr:     currentCookie,
			}
		}
		if !capRes.IsFishShop && !capRes.DetectionReliable {
			return &PublishResult{
				Success:    false,
				Message:    firstNonEmpty(capRes.DetectionUnreliableReason, "无法可靠判断账号发布类型，已停止发布"),
				CookiesStr: currentCookie,
			}
		}
		isFishShop = capRes.IsFishShop
	}

	postFee, err := buildPostFeeDTO(input.ShippingMethod, input.Postage, input.SupportPickup)
	if err != nil {
		return &PublishResult{Success: false, Message: err.Error(), CookiesStr: currentCookie}
	}

	// Upload optional videos
	var videoItems []any
	for idx, vid := range input.Videos {
		if idx >= 3 {
			break
		}
		vPayload, nc, err := UploadPublishVideo(ctx, vid, currentCookie, accountID, input.StaticRoot, opts)
		if err != nil {
			return &PublishResult{Success: false, Message: "视频上传失败：" + err.Error(), CookiesStr: nc}
		}
		currentCookie = nc
		vPayload["major"] = idx == 0
		videoItems = append(videoItems, vPayload)
	}

	// Upload images (up to 9)
	var imageItems []map[string]any
	limit := len(input.ImagePaths)
	if limit > 9 {
		limit = 9
	}
	for idx, imgPath := range input.ImagePaths[:limit] {
		uploaded, err := UploadPublishImage(ctx, imgPath, currentCookie, input.StaticRoot, opts)
		if err != nil {
			return &PublishResult{Success: false, Message: fmt.Sprintf("第 %d 张图片上传失败：%v", idx+1, err), CookiesStr: currentCookie}
		}
		uploaded["major"] = idx == 0
		imageItems = append(imageItems, uploaded)
	}

	// Category recommendation
	catDTO := map[string]any{
		"catId":        strings.TrimSpace(input.CategoryID),
		"catName":      firstNonEmpty(input.CategoryName, "虚拟商品"),
		"channelCatId": strings.TrimSpace(input.CategoryID),
		"tbCatId":      "",
	}
	if rec, nc := RecommendCategory(ctx, currentCookie, accountID, title, desc, imageItems, opts); rec != nil {
		currentCookie = nc
		catDTO["catId"] = rec["catId"]
		catDTO["catName"] = firstNonEmpty(rec["catName"], asString(catDTO["catName"]))
		catDTO["channelCatId"] = firstNonEmpty(rec["channelCatId"], rec["catId"])
		catDTO["tbCatId"] = rec["tbCatId"]
		if rec["leafId"] != "" {
			catDTO["leafId"] = rec["leafId"]
		}
	}

	var mediaList []any
	mediaList = append(mediaList, videoItems...)
	for _, img := range imageItems {
		mediaList = append(mediaList, img)
	}

	origPrice := input.OriginalPrice
	if origPrice < input.PriceCNY {
		origPrice = input.PriceCNY
	}
	requestedQty := input.Quantity
	if requestedQty <= 0 {
		requestedQty = 1
	}
	qty := requestedQty
	qtyAdjusted := false
	if !isFishShop && qty > 1 {
		qty = 1
		qtyAdjusted = true
	}
	suffix := "0000"
	if len(accountID) >= 4 {
		suffix = accountID[len(accountID)-4:]
	}
	addrDTO := input.Address
	if addrDTO == nil {
		addrDTO = map[string]any{}
	}

	scene := "pcMainPublish"
	qtyVal := any(strconv.Itoa(qty))
	if isFishShop {
		scene = "pcBackendPublish"
		qtyVal = qty
	}

	payload := map[string]any{
		"freebies":            false,
		"itemTypeStr":         "b",
		"quantity":            qtyVal,
		"simpleItem":          "true",
		"imageInfoDOList":     mediaList,
		"itemTextDTO":         buildItemTextDTO(title, desc),
		"itemLabelExtList":    []any{},
		"userRightsProtocols": []any{},
		"itemPostFeeDTO":      postFee,
		"itemAddrDTO":         addrDTO,
		"itemPriceDTO": map[string]any{
			"origPriceInCent": strconv.FormatInt(int64(math.Round(origPrice*100)), 10),
			"priceInCent":     strconv.FormatInt(int64(math.Round(input.PriceCNY*100)), 10),
		},
		"defaultPrice": false,
		"itemCatDTO":   catDTO,
		"uniqueCode":   fmt.Sprintf("%d%s", time.Now().UnixMilli(), suffix),
		"sourceId":     scene,
		"bizcode":      "pcMainPublish",
		"publishScene": scene,
	}
	if len(input.Specs) > 0 && len(input.SKUs) > 0 {
		props, skuList, totalQty := buildPublishMultiSKUPayload(input.Specs, input.SKUs)
		if len(props) > 0 && len(skuList) > 0 {
			payload["itemProperties"] = props
			payload["itemSkuList"] = skuList
			if totalQty > 0 {
				qty = totalQty
				if isFishShop {
					payload["quantity"] = qty
				} else {
					payload["quantity"] = strconv.Itoa(qty)
				}
			}
		}
	}

	callOpts := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
		currentCookie = nc
		if opts != nil && opts.OnCookieUpdate != nil {
			return opts.OnCookieUpdate(ctx, nc)
		}
		return nil
	})

	doPublishCall := func() *MTOPResult {
		if isFishShop {
			rawJSON, _ := marshalCompactJSON(payload)
			bo := *callOpts
			bo.Version = "1.0"
			bo.Origin = SellerOrigin
			bo.Referer = SellerReferer
			bo.ExtraParams = sellerExtraParams
			bo.ExtraHeaders = sellerExtraHeaders
			return MTOPCall(ctx, currentCookie, BackendPublishAPI, map[string]any{"inputJson": string(rawJSON)}, &bo)
		}
		po := *callOpts
		po.Version = "1.0"
		po.Origin = WebOrigin
		po.Referer = WebPublishRef
		po.ExtraParams = map[string]string{"spm_cnt": "a21ybx.publish.0.0"}
		return MTOPCall(ctx, currentCookie, PersonalPublishAPI, payload, &po)
	}

	res := doPublishCall()
	if res.Cookie != "" {
		currentCookie = res.Cookie
	}

	// Fallback: even if capability detection reported fish-shop, some accounts/categories still reject multi-inventory.
	if !res.Success && qty > 1 && (strings.Contains(res.Error, "MULTI_INVENTORY_ITEM_CAN_NOT_PUBLISH") || strings.Contains(res.Error, "不能发布多库存")) {
		qty = 1
		qtyAdjusted = true
		if isFishShop {
			payload["quantity"] = 1
		} else {
			payload["quantity"] = "1"
		}
		payload["uniqueCode"] = fmt.Sprintf("%d%s", time.Now().UnixMilli(), suffix)
		res = doPublishCall()
		if res.Cookie != "" {
			currentCookie = res.Cookie
		}
	}

	if !res.Success {
		msg := "闲鱼接口发布失败：" + firstNonEmpty(res.Error, "未知错误")
		if strings.Contains(res.Error, "MULTI_INVENTORY_ITEM_CAN_NOT_PUBLISH") || strings.Contains(res.Error, "不能发布多库存") {
			msg += "（个人号不支持多规格/多库存发布，请改用单规格配合规格关键词分流，或使用鱼小铺账号）"
		}
		if strings.Contains(msg, "ITEM_CAT") {
			msg += "（闲鱼类目校验失败：分类ID无效或与标题不匹配）"
		}
		return &PublishResult{
			Success:              false,
			Message:              msg,
			EffectiveQuantity:    qty,
			QuantityAdjusted:     qtyAdjusted,
			AccountInvalid:       res.AccountInvalid,
			CookiesStr:           currentCookie,
			RequestStatusUnknown: res.RequestStatusUnknown,
		}
	}

	itemID, itemURL := findPublishedItemReference(res.Data)
	if itemID != "" {
		itemURL = CanonicalItemURL(itemID)
	} else if itemURL != "" {
		if extracted := extractItemIDFromURL(itemURL); extracted != "" {
			itemID = extracted
			itemURL = CanonicalItemURL(extracted)
		}
	}
	successMsg := "商品发布成功"
	if qtyAdjusted {
		successMsg = fmt.Sprintf("商品发布成功（当前闲鱼账号不支持多库存，已自动按库存 1 件上架；原设 %d 件）", requestedQty)
	}
	return &PublishResult{
		Success:           true,
		Message:           successMsg,
		ItemID:            itemID,
		PlatformItemID:    itemID,
		ItemURL:           itemURL,
		EffectiveQuantity: qty,
		QuantityAdjusted:  qtyAdjusted,
		CookiesStr:        currentCookie,
	}
}

func buildPublishMultiSKUPayload(specs []PublishSpec, skus []PublishSKU) (props []map[string]any, skuList []map[string]any, totalQty int) {
	props = make([]map[string]any, 0, len(specs))
	for i, sp := range specs {
		name := strings.TrimSpace(sp.Name)
		if name == "" || len(sp.Values) == 0 {
			continue
		}
		vals := make([]map[string]any, 0, len(sp.Values))
		for j, rawVal := range sp.Values {
			v := strings.TrimSpace(rawVal)
			if v == "" {
				continue
			}
			vals = append(vals, map[string]any{
				"propertyId":   fmt.Sprintf("custom_p_%d", i+1),
				"propertyName": name,
				"valueId":      fmt.Sprintf("custom_v_%d_%d", i+1, j+1),
				"valueName":    v,
			})
		}
		if len(vals) > 0 {
			props = append(props, map[string]any{
				"propertyId":   fmt.Sprintf("custom_p_%d", i+1),
				"propertyName": name,
				"values":       vals,
			})
		}
	}
	skuList = make([]map[string]any, 0, len(skus))
	for _, sk := range skus {
		if sk.PriceCNY <= 0 || sk.Quantity <= 0 {
			continue
		}
		totalQty += sk.Quantity
		kv := make([]map[string]any, 0, len(sk.SpecValues))
		for idx, val := range sk.SpecValues {
			pName := ""
			if idx < len(specs) {
				pName = strings.TrimSpace(specs[idx].Name)
			}
			kv = append(kv, map[string]any{
				"propertyName": pName,
				"valueName":    strings.TrimSpace(val),
			})
		}
		skuList = append(skuList, map[string]any{
			"priceInCent": strconv.FormatInt(int64(math.Round(sk.PriceCNY*100)), 10),
			"quantity":    sk.Quantity,
			"specText":    strings.Join(sk.SpecValues, "/"),
			"properties":  kv,
		})
	}
	return props, skuList, totalQty
}

func buildPostFeeDTO(method string, postage float64, onlyTakeSelf bool) (map[string]any, error) {
	m := strings.TrimSpace(method)
	if m == "" {
		m = "none"
	}
	switch m {
	case "free":
		return map[string]any{"canFreeShipping": true, "supportFreight": true, "onlyTakeSelf": onlyTakeSelf}, nil
	case "distance":
		return map[string]any{"canFreeShipping": false, "supportFreight": true, "onlyTakeSelf": onlyTakeSelf, "templateId": "-100"}, nil
	case "fixed":
		if postage < 0 || postage > 1000 {
			return nil, fmt.Errorf("宝贝运费必须在0到1000元之间")
		}
		return map[string]any{
			"canFreeShipping": false,
			"supportFreight":  true,
			"onlyTakeSelf":    onlyTakeSelf,
			"postPriceInCent": strconv.FormatInt(int64(math.Round(postage*100)), 10),
			"templateId":      "0",
		}, nil
	case "none":
		return map[string]any{"canFreeShipping": false, "supportFreight": false, "onlyTakeSelf": onlyTakeSelf, "templateId": "0"}, nil
	default:
		return nil, fmt.Errorf("不支持的发货方式: %s", m)
	}
}

func parseCapabilityData(raw map[string]any) (*bool, map[string]any, any, bool) {
	if raw == nil {
		return nil, nil, nil, false
	}
	comm := asMap(raw["commissionConfig"])
	supportSKU := raw["supportSkuOrInventory"]
	tipURL := mapStr(comm, "tipUrl")
	commTitle := mapStr(comm, "defaultCommissionTitle")
	commTitle2 := mapStr(comm, "commissionTitle")

	if strings.Contains(tipURL, "fish-shop-service-fee-rule") || strings.Contains(commTitle, "鱼小铺") || strings.Contains(commTitle2, "鱼小铺") {
		t := true
		return &t, comm, supportSKU, true
	}
	if strings.Contains(tipURL, "fish-seller-service-fee-rule") || commTitle == "基础软件服务费" {
		f := false
		return &f, comm, supportSKU, true
	}
	if b, ok := supportSKU.(bool); ok {
		return &b, comm, supportSKU, false
	}
	return nil, comm, supportSKU, false
}

func evaluateBackendFallbackTrust(res *MTOPResult) (bool, string) {
	if res == nil {
		return false, "鱼小铺后台接口未返回结果"
	}
	if res.Success {
		return false, "鱼小铺后台返回了无法识别的发布配置"
	}
	if res.Data == nil {
		return false, fmt.Sprintf("鱼小铺后台接口未返回结果（%s）", firstNonEmpty(res.Error, "网络异常或重试次数耗尽"))
	}
	if len(res.Ret) == 0 || strings.TrimSpace(res.Ret[0]) == "" {
		return false, "鱼小铺后台接口未返回错误码（响应中缺少 ret）"
	}
	retMsg := res.Ret[0]
	if strings.Contains(retMsg, "FAIL_SYS_") || containsAny(retMsg, ValidateMarkers) {
		return false, fmt.Sprintf("鱼小铺后台接口系统级失败（%s）", retMsg)
	}
	return true, ""
}

func parseCategoryRecommendResponse(res any) map[string]string {
	if found := findCategoryPredictResult(res); found != nil {
		return found
	}
	return findFallbackCategory(res)
}

func extractCategoryFields(m map[string]any) map[string]string {
	catID := mapStr(m, "catId")
	if catID == "" {
		return nil
	}
	return map[string]string{
		"catId":          catID,
		"catName":        mapStr(m, "catName"),
		"channelCatId":   firstNonEmpty(mapStr(m, "channelCatId"), mapStr(m, "channelCateId")),
		"channelCatName": firstNonEmpty(mapStr(m, "channelCatName"), mapStr(m, "channelCateName")),
		"tbCatId":        mapStr(m, "tbCatId"),
		"leafId":         mapStr(m, "leafId"),
	}
}

func findCategoryPredictResult(obj any) map[string]string {
	switch x := obj.(type) {
	case map[string]any:
		if val, ok := x["categoryPredictResult"]; ok {
			if vm := asMap(val); vm != nil {
				if f := extractCategoryFields(vm); f != nil {
					return f
				}
			}
			for _, item := range asSlice(val) {
				if im := asMap(item); im != nil {
					if f := extractCategoryFields(im); f != nil {
						return f
					}
				}
			}
		}
		for _, v := range x {
			if f := findCategoryPredictResult(v); f != nil {
				return f
			}
		}
	case []any:
		for _, item := range x {
			if f := findCategoryPredictResult(item); f != nil {
				return f
			}
		}
	}
	return nil
}

func findFallbackCategory(obj any) map[string]string {
	switch x := obj.(type) {
	case map[string]any:
		if f := extractCategoryFields(x); f != nil && (f["channelCatId"] != "" || f["tbCatId"] != "") {
			return f
		}
		for _, v := range x {
			if f := findFallbackCategory(v); f != nil {
				return f
			}
		}
	case []any:
		for _, item := range x {
			if f := findFallbackCategory(item); f != nil {
				return f
			}
		}
	}
	return nil
}

func findPublishedItemReference(obj any) (string, string) {
	var itemID, itemURL string
	var walk func(any)
	walk = func(v any) {
		if itemID != "" && itemURL != "" {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for _, k := range []string{"itemId", "idleItemId", "id"} {
				if itemID == "" {
					if s := strings.TrimSpace(asString(x[k])); len(s) >= 8 && isAllDigits(s) {
						itemID = s
					}
				}
			}
			for _, k := range []string{"itemUrl", "detailUrl", "url"} {
				if itemURL == "" {
					if s := strings.TrimSpace(asString(x[k])); strings.Contains(s, "goofish.com") || strings.Contains(s, "item") {
						itemURL = s
					}
				}
			}
			for _, val := range x {
				walk(val)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(obj)
	return itemID, itemURL
}

func extractItemIDFromURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		if id := u.Query().Get("id"); isAllDigits(id) && id != "" {
			return id
		}
		if id := u.Query().Get("itemId"); isAllDigits(id) && id != "" {
			return id
		}
	}
	if m := itemIDFromURLRe.FindStringSubmatch(raw); len(m) >= 3 {
		return firstNonEmpty(m[1], m[2])
	}
	return ""
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
