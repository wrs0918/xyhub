package xianyu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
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

// SellerItem is a normalized seller item returned from Goofish MTOP item APIs.
type SellerItem struct {
	ItemID      string   `json:"item_id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	PriceCNY    float64  `json:"price_cny"`
	Quantity    int      `json:"quantity"`
	Status      string   `json:"status"` // online | auditing | offline | sold | draft
	CategoryID  string   `json:"category_id"`
	ImageURLs   []string `json:"image_urls"`
	VideoURL    string   `json:"video_url"`
	WantCount   int      `json:"want_count"`
	ViewCount   int      `json:"view_count"`
}

// ItemListResult is returned by ListSellerItems and FetchAllSellerItems.
type ItemListResult struct {
	Success        bool           `json:"success"`
	Items          []SellerItem   `json:"items"`
	Total          int            `json:"total"`
	Pages          int            `json:"pages"`
	Counts         map[string]int `json:"counts,omitempty"`
	Complete       bool           `json:"complete"`
	Message        string         `json:"message"`
	SessionExpired bool           `json:"session_expired"`
	RiskControl    bool           `json:"risk_control"`
	RGV587         bool           `json:"rgv587"`
	Raw            *MTOPResult    `json:"-"`
}

// ItemDetailResult is returned by GetItemDetail.
type ItemDetailResult struct {
	Success    bool           `json:"success"`
	Item       *SellerItem    `json:"item,omitempty"`
	Snapshot   map[string]any `json:"snapshot,omitempty"`
	IsFishShop bool           `json:"is_fish_shop"`
	Message    string         `json:"message"`
	Raw        *MTOPResult    `json:"-"`
}

// ItemMutationResult is returned by EditOnlineItem, ShelveItem, UnshelveItem, PolishItem, DeleteItem.
type ItemMutationResult struct {
	Success           bool        `json:"success"`
	Message           string      `json:"message"`
	UploadedImageURLs []string    `json:"uploaded_image_urls,omitempty"`
	Raw               *MTOPResult `json:"-"`
}

// ItemEditParams specifies partial edits for EditOnlineItem.
type ItemEditParams struct {
	PriceCNY    *float64
	Quantity    *int
	Title       *string
	Description *string
	ImagePaths  []string
	StaticRoot  string
}

// ItemSyncResult summarizes SyncAccountItems.
type ItemSyncResult struct {
	OK             bool   `json:"ok"`
	Synced         int    `json:"synced"`
	Inserted       int    `json:"inserted"`
	Updated        int    `json:"updated"`
	Pages          int    `json:"pages"`
	Online         int    `json:"online"`
	Auditing       int    `json:"auditing"`
	Offline        int    `json:"offline"`
	Sold           int    `json:"sold"`
	Draft          int    `json:"draft"`
	Deleted        int    `json:"deleted"`
	RiskControl    bool   `json:"risk_control"`
	SessionExpired bool   `json:"session_expired"`
	Message        string `json:"message"`
}

// ParseCount parses Chinese view/want count strings like "1.2万" or integers.
func ParseCount(v any) int {
	if v == nil {
		return 0
	}
	if _, isBool := v.(bool); isBool {
		return 0
	}
	switch x := v.(type) {
	case int:
		if x < 0 {
			return 0
		}
		return x
	case int64:
		if x < 0 {
			return 0
		}
		return int(x)
	case float64:
		if x < 0 {
			return 0
		}
		return int(x)
	}
	raw := strings.TrimSpace(asString(v))
	if raw == "" {
		return 0
	}
	m := countRe.FindStringSubmatch(raw)
	if len(m) < 2 {
		return 0
	}
	num, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	if len(m) >= 3 && m[2] == "万" {
		num *= 10000
	}
	if num < 0 {
		return 0
	}
	return int(math.Round(num))
}

// ParsePriceCNY extracts item price in CNY from a Goofish item card or snapshot.
func ParsePriceCNY(card map[string]any) float64 {
	if card == nil {
		return 0
	}
	if priceDTO := asMap(card["itemPriceDTO"]); priceDTO != nil && priceDTO["priceInCent"] != nil {
		if cent := asFloat64(priceDTO["priceInCent"]); cent > 0 {
			return math.Round(cent) / 100.0
		}
	}
	if card["priceInCent"] != nil {
		if cent := asFloat64(card["priceInCent"]); cent > 0 {
			return math.Round(cent) / 100.0
		}
	}
	var candidates []any
	candidates = append(candidates, card["price"], card["soldPrice"])
	if pi := asMap(card["priceInfo"]); pi != nil {
		candidates = append(candidates, pi["price"])
	}
	for _, cand := range candidates {
		if cand == nil {
			continue
		}
		switch x := cand.(type) {
		case int:
			return math.Round(float64(x)*100) / 100
		case int64:
			return math.Round(float64(x)*100) / 100
		case float64:
			return math.Round(x*100) / 100
		case []any:
			var b strings.Builder
			for _, part := range x {
				if pm := asMap(part); pm != nil {
					b.WriteString(asString(pm["text"]))
				}
			}
			cleaned := strings.TrimSpace(strings.TrimLeft(b.String(), "¥￥"))
			if f, err := strconv.ParseFloat(cleaned, 64); err == nil {
				return math.Round(f*100) / 100
			}
		default:
			cleaned := strings.TrimSpace(strings.TrimLeft(asString(cand), "¥￥"))
			if f, err := strconv.ParseFloat(cleaned, 64); err == nil {
				return math.Round(f*100) / 100
			}
		}
	}
	return 0
}

// ParseItemStatus classifies a Xianyu item card into online | auditing | offline | sold | draft.
// NOTE: Goofish MTOP always populates soldPrice / detailParams.soldPrice with the item's asking
// price (even on online/auditing items), so soldPrice MUST NEVER be treated as a sold indicator.
func ParseItemStatus(card map[string]any, defaultStatus, source string) string {
	if defaultStatus == "" {
		defaultStatus = "online"
	}
	if card == nil {
		return defaultStatus
	}
	rawStatus := card["itemStatus"]
	if rawStatus == nil {
		rawStatus = card["status"]
	}
	statusStr := strings.ToLower(strings.TrimSpace(asString(rawStatus)))

	var descParts []string
	appendDesc := func(v any) {
		if s := strings.TrimSpace(asString(v)); s != "" {
			descParts = append(descParts, s)
		}
	}
	for _, k := range []string{
		"itemStatusDesc", "headTitle", "statusText", "subStatusDesc",
		"auditDesc", "downShelfReason", "rejectReason", "violationReason", "remindText",
	} {
		appendDesc(card[k])
	}
	collectTagGroups := func(groups map[string]any) {
		for _, tg := range groups {
			if tgm := asMap(tg); tgm != nil {
				for _, tag := range asSlice(tgm["tagList"]) {
					if tm := asMap(tag); tm != nil {
						if dm := asMap(tm["data"]); dm != nil {
							appendDesc(dm["content"])
						}
					}
				}
			}
		}
	}
	if fishTags := asMap(card["fishTags"]); fishTags != nil {
		collectTagGroups(fishTags)
	}
	if labelVO := asMap(card["itemLabelDataVO"]); labelVO != nil {
		if labelData := asMap(labelVO["labelData"]); labelData != nil {
			collectTagGroups(labelData)
		}
	}
	for _, nestedKey := range []string{"statusBar", "tipInfo", "auditInfo"} {
		if nm := asMap(card[nestedKey]); nm != nil {
			for _, field := range []string{"text", "content", "title", "desc"} {
				appendDesc(nm[field])
			}
		}
	}
	statusDesc := strings.Join(descParts, " ")

	// 1. Draft
	if statusStr == "draft" || strings.Contains(statusStr, "草稿") || strings.Contains(statusDesc, "草稿") {
		return "draft"
	}
	// 2. Violation / rejected / downshelf
	offlineKeywords := []string{"违规", "驳回", "未通过", "处罚", "屏蔽", "下架"}
	if containsAny(statusStr, offlineKeywords) || containsAny(statusDesc, offlineKeywords) ||
		statusStr == "offline" || statusStr == "downshelf" || statusStr == "down_shelf" ||
		statusStr == "-1" || statusStr == "-2" {
		return "offline"
	}
	// 3. Auditing keywords
	auditingKeywords := []string{"审核", "检测", "待处理"}
	if containsAny(statusStr, auditingKeywords) || containsAny(statusDesc, auditingKeywords) {
		return "auditing"
	}
	// 4. Explicit sold flags/text
	if statusStr == "sold" || statusStr == "sold_out" || statusStr == "soldout" ||
		strings.Contains(statusStr, "售出") || strings.Contains(statusStr, "卖掉") ||
		strings.Contains(statusDesc, "售出") || strings.Contains(statusDesc, "卖掉") ||
		asBool(card["sold"]) || asBool(card["soldOut"]) || asBool(card["isSold"]) {
		return "sold"
	}
	// 5. Numeric status 2 -> auditing
	if statusStr == "2" {
		return "auditing"
	}
	// 6. Numeric status 1 -> source-aware classification
	if statusStr == "1" {
		if source == "publish_items" || source == "pulloff" {
			return "auditing"
		}
		if defaultStatus == "offline" {
			return "offline"
		}
		return "sold"
	}
	// 7. Online / status 0
	if statusStr == "online" || statusStr == "onsale" || statusStr == "on_sale" || statusStr == "up_shelf" || statusStr == "0" {
		if source == "pulloff" || defaultStatus == "offline" {
			return "offline"
		}
		return "online"
	}
	// 8. Fallback to defaultStatus
	switch defaultStatus {
	case "online", "auditing", "offline", "sold", "draft":
		return defaultStatus
	default:
		return "online"
	}
}

// NormalizeSellerItem normalizes a raw MTOP item card into SellerItem.
func NormalizeSellerItem(rawEntry any, defaultStatus, source string) *SellerItem {
	m := asMap(rawEntry)
	if m == nil {
		return nil
	}
	card := asMap(m["cardData"])
	if card == nil {
		card = m
	}
	detailParams := asMap(card["detailParams"])
	draftID := firstNonEmpty(asString(card["draftId"]), asString(m["draftId"]))
	itemID := firstNonEmpty(
		asString(card["id"]),
		asString(card["itemId"]),
		asString(card["item_id"]),
		asString(card["idleItemId"]),
		asString(card["longItemId"]),
	)
	if itemID == "" && detailParams != nil {
		itemID = firstNonEmpty(asString(detailParams["itemId"]), asString(detailParams["id"]))
	}
	if itemID == "" && draftID != "" {
		itemID = "draft-" + draftID
	}
	if itemID == "" {
		return nil
	}

	textDTO := asMap(card["itemTextDTO"])
	title := firstNonEmpty(
		mapStr(textDTO, "title"),
		asString(card["title"]),
		mapStr(detailParams, "title"),
	)
	explicitDesc := firstNonEmpty(
		mapStr(textDTO, "desc"),
		asString(card["desc"]),
		asString(card["description"]),
	)
	desc := explicitDesc
	if desc == "" {
		desc = title
	}
	if title == "" && desc != "" {
		firstLine := strings.SplitN(desc, "\n", 2)[0]
		title = truncateRunes(firstLine, 60)
	}

	catDTO := asMap(card["itemCatDTO"])
	categoryID := firstNonEmpty(
		mapStr(catDTO, "channelCatId"),
		mapStr(catDTO, "catId"),
		asString(card["categoryId"]),
		asString(card["catId"]),
		asString(card["channelCatId"]),
	)

	var imageURLs []string
	seenImg := make(map[string]bool)
	addImg := func(u string) {
		u = strings.TrimSpace(u)
		if u != "" && !seenImg[u] {
			seenImg[u] = true
			imageURLs = append(imageURLs, u)
		}
	}

	videoDict := asMap(card["video"])
	videoURL := firstNonEmpty(asString(card["videoUrl"]), mapStr(videoDict, "videoUrl"))

	for _, entry := range asSlice(card["imageInfoDOList"]) {
		mm := asMap(entry)
		if mm == nil {
			continue
		}
		if asInt(mm["type"]) != 0 {
			if videoURL == "" {
				videoURL = firstNonEmpty(asString(mm["videoUrl"]), asString(mm["url"]))
			}
		} else {
			addImg(asString(mm["url"]))
		}
	}

	if len(imageURLs) == 0 {
		if picInfo := asMap(card["picInfo"]); picInfo != nil {
			addImg(asString(picInfo["picUrl"]))
		}
		rawImgInfos := card["imageInfos"]
		if detailParams != nil && detailParams["imageInfos"] != nil {
			rawImgInfos = detailParams["imageInfos"]
		}
		var parsedInfos []any
		switch x := rawImgInfos.(type) {
		case []any:
			parsedInfos = x
		case string:
			trimmed := strings.TrimSpace(x)
			if strings.HasPrefix(trimmed, "[") {
				_ = json.Unmarshal([]byte(trimmed), &parsedInfos)
			}
		}
		for _, info := range parsedInfos {
			if im := asMap(info); im != nil {
				addImg(firstNonEmpty(asString(im["url"]), asString(im["picUrl"])))
			}
		}
		if len(imageURLs) == 0 {
			addImg(firstNonEmpty(mapStr(detailParams, "picUrl"), asString(card["picUrl"])))
		}
		for _, arrKey := range []string{"imageUrls", "images", "picList", "imageList"} {
			for _, img := range asSlice(card[arrKey]) {
				if im := asMap(img); im != nil {
					addImg(firstNonEmpty(asString(im["picUrl"]), asString(im["url"])))
				} else {
					addImg(asString(img))
				}
			}
		}
	}

	wantCount := ParseCount(firstNonNil(card["wantCnt"], card["wantCount"], card["favorNum"], card["collectNum"]))
	if wantCount == 0 {
		if fishTags := asMap(card["fishTags"]); fishTags != nil {
			for _, tg := range fishTags {
				if tgm := asMap(tg); tgm != nil {
					for _, tag := range asSlice(tgm["tagList"]) {
						if tm := asMap(tag); tm != nil {
							if dm := asMap(tm["data"]); dm != nil {
								c := asString(dm["content"])
								if strings.Contains(c, "想要") {
									wantCount = ParseCount(c)
									break
								}
							}
						}
					}
				}
			}
		}
	}

	viewCount := ParseCount(firstNonNil(card["browseCnt"], card["browseCount"], card["viewCount"], card["pvCount"]))
	qty := 1
	if card["quantity"] != nil {
		qty = asInt(card["quantity"])
	} else if card["stock"] != nil {
		qty = asInt(card["stock"])
	}
	if qty < 0 {
		qty = 0
	}
	if imageURLs == nil {
		imageURLs = []string{}
	}

	return &SellerItem{
		ItemID:      itemID,
		Title:       title,
		Description: desc,
		PriceCNY:    ParsePriceCNY(card),
		Quantity:    qty,
		Status:      ParseItemStatus(card, defaultStatus, source),
		CategoryID:  categoryID,
		ImageURLs:   imageURLs,
		VideoURL:    videoURL,
		WantCount:   wantCount,
		ViewCount:   viewCount,
	}
}

func mergeSellerItem(existing, incoming SellerItem) SellerItem {
	merged := existing
	if len(incoming.Title) > len(merged.Title) {
		merged.Title = incoming.Title
	}
	if incoming.Description != "" && (merged.Description == "" || merged.Description == merged.Title) && incoming.Description != incoming.Title {
		merged.Description = incoming.Description
	} else if len(incoming.Description) > len(merged.Description) {
		merged.Description = incoming.Description
	}
	if incoming.PriceCNY > 0 && merged.PriceCNY <= 0 {
		merged.PriceCNY = incoming.PriceCNY
	}
	if incoming.Quantity > merged.Quantity {
		merged.Quantity = incoming.Quantity
	}
	// Priority: sold > auditing > offline > online > draft
	merged.Status = mergeStatusPriority(merged.Status, incoming.Status)
	if incoming.CategoryID != "" && merged.CategoryID == "" {
		merged.CategoryID = incoming.CategoryID
	}
	seen := make(map[string]bool, len(merged.ImageURLs))
	imgs := make([]string, 0, len(merged.ImageURLs)+len(incoming.ImageURLs))
	for _, u := range merged.ImageURLs {
		if u != "" && !seen[u] {
			seen[u] = true
			imgs = append(imgs, u)
		}
	}
	for _, u := range incoming.ImageURLs {
		if u != "" && !seen[u] {
			seen[u] = true
			imgs = append(imgs, u)
		}
	}
	merged.ImageURLs = imgs
	if incoming.VideoURL != "" && merged.VideoURL == "" {
		merged.VideoURL = incoming.VideoURL
	}
	if incoming.WantCount > merged.WantCount {
		merged.WantCount = incoming.WantCount
	}
	if incoming.ViewCount > merged.ViewCount {
		merged.ViewCount = incoming.ViewCount
	}
	return merged
}

func mergeStatusPriority(a, b string) string {
	for _, s := range []string{"sold", "auditing", "offline", "online", "draft"} {
		if a == s || b == s {
			return s
		}
	}
	if a != "" {
		return a
	}
	return b
}

func inferGroupStatus(grpName, defaultStatus string) string {
	if strings.Contains(grpName, "下架") {
		return "offline"
	}
	if strings.Contains(grpName, "售") || strings.Contains(grpName, "卖掉") || strings.Contains(grpName, "已卖") {
		return "sold"
	}
	if strings.Contains(grpName, "草稿") {
		return "draft"
	}
	if strings.Contains(grpName, "在售") || strings.Contains(grpName, "在卖") {
		return "online"
	}
	return defaultStatus
}

func extractRawItemCards(dataNode map[string]any) []any {
	if dataNode == nil {
		return nil
	}
	for _, k := range []string{"cardList", "itemCards", "itemList", "dataList", "searchList", "items"} {
		if s := asSlice(dataNode[k]); len(s) > 0 {
			return s
		}
	}
	return nil
}

func isFatalRiskOrAuth(res *MTOPResult) bool {
	if res == nil {
		return false
	}
	return res.SessionExpired || res.RGV587 || res.RiskBlocked
}

func shouldTryBackendFallback(res *MTOPResult) bool {
	if res == nil || res.Success || res.SessionExpired || res.RGV587 {
		return false
	}
	return true
}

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

	absorb := func(cards []any, defStatus, source string) int {
		added := 0
		for _, entry := range cards {
			parsed := NormalizeSellerItem(entry, defStatus, source)
			if parsed == nil {
				continue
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

// PolishItem polishes ("擦亮") an online item via mtop.taobao.idle.item.polish.
func PolishItem(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult {
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	o.IsWrite = true
	res := MTOPCall(ctx, cookie, PolishAPI, map[string]any{"itemId": strings.TrimSpace(itemID)}, o)
	if res.Success {
		return &ItemMutationResult{Success: true, Message: "商品擦亮成功", Raw: res}
	}
	return &ItemMutationResult{
		Success: false,
		Message: "商品擦亮失败：" + firstNonEmpty(res.Error, "未知错误"),
		Raw:     res,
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

// SyncAccountItems syncs all seller items for an account into the platform_items table.
// CRITICAL INVARIANT: Only marks missing local online/offline items as "deleted" when
// status == "all" AND FetchAllSellerItems returns Complete == true (zero errors).
func SyncAccountItems(ctx context.Context, store *db.Store, guard *RiskGuard, accountDBID int64, status string, maxPages int, opts *MTOPOptions) (*ItemSyncResult, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("database store is nil")
	}
	var acctCookie, acctID, nickname string
	err := store.Reader().QueryRowContext(ctx, `SELECT cookie, account_id, nickname FROM accounts WHERE id = ?`, accountDBID).
		Scan(&acctCookie, &acctID, &nickname)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(acctCookie) == "" {
		return nil, fmt.Errorf("闲鱼账号不存在或未配置 Cookie")
	}
	if err != nil {
		return nil, err
	}

	if guard != nil {
		if err := guard.EnforceAccountReadRateLimit(ctx, accountDBID, 0); err != nil {
			return nil, err
		}
	}

	callOpts := cloneMTOPOptions(opts, MakeCookieUpdater(store, accountDBID))
	callOpts.RiskGuard = guard
	callOpts.AccountDBID = accountDBID
	callOpts.IsWrite = false
	normStatus := strings.ToLower(strings.TrimSpace(status))
	if normStatus == "" {
		normStatus = "all"
	}

	res := FetchAllSellerItems(ctx, acctCookie, normStatus, maxPages, callOpts)
	if guard != nil {
		guard.InspectPlatformResultForRisk(ctx, store, accountDBID, map[string]any{
			"success":         res.Success,
			"message":         res.Message,
			"risk_control":    res.RiskControl,
			"rgv587":          res.RGV587,
			"session_expired": res.SessionExpired,
		})
	}
	if !res.Success {
		return &ItemSyncResult{
			OK:             false,
			Pages:          res.Pages,
			RiskControl:    res.RiskControl || res.RGV587,
			SessionExpired: res.SessionExpired,
			Message:        firstNonEmpty(res.Message, "同步闲鱼商品失败"),
		}, nil
	}

	seen := make(map[string]bool, len(res.Items))
	nowStr := db.FormatUTCTime(db.NowUTC())
	out := &ItemSyncResult{OK: true, Pages: res.Pages}

	for _, entry := range res.Items {
		iid := strings.TrimSpace(entry.ItemID)
		if iid == "" || seen[iid] {
			continue
		}
		seen[iid] = true

		imgsJSON, _ := json.Marshal(entry.ImageURLs)
		var existingID int64
		var existingProdID sql.NullInt64
		var existingTitle, existingDesc, existingCat, existingImgs, existingVid string
		var existingPrice float64
		var existingWant, existingView int
		err := store.DB.QueryRowContext(ctx, `
			SELECT id, product_id, title, description, price_cny, category_id, image_urls_json, video_url, want_count, view_count
			FROM platform_items WHERE account_id = ? AND item_id = ?
		`, accountDBID, iid).Scan(&existingID, &existingProdID, &existingTitle, &existingDesc, &existingPrice, &existingCat, &existingImgs, &existingVid, &existingWant, &existingView)

		if errors.Is(err, sql.ErrNoRows) {
			matchedPID := MatchProductIDForItem(ctx, store, accountDBID, iid, entry.Title)
			_, err = store.DB.ExecContext(ctx, `
				INSERT INTO platform_items
				(account_id, product_id, item_id, title, description, price_cny, quantity, status, category_id, image_urls_json, video_url, want_count, view_count, relisted_item_id, synced_at, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?)
			`, accountDBID, matchedPID, iid, truncateRunes(entry.Title, 200), entry.Description, entry.PriceCNY, entry.Quantity, entry.Status, entry.CategoryID, string(imgsJSON), entry.VideoURL, entry.WantCount, entry.ViewCount, nowStr, nowStr, nowStr)
			if err != nil {
				return nil, err
			}
			out.Inserted++
		} else if err == nil {
			title := firstNonEmpty(truncateRunes(entry.Title, 200), existingTitle)
			desc := entry.Description
			if existingDesc != "" && (desc == "" || (desc == title && existingDesc != existingTitle)) {
				desc = existingDesc
			}
			price := entry.PriceCNY
			if price <= 0 && existingPrice > 0 {
				price = existingPrice
			}
			cat := firstNonEmpty(entry.CategoryID, existingCat)
			imgs := string(imgsJSON)
			if len(entry.ImageURLs) == 0 {
				imgs = existingImgs
			}
			vid := firstNonEmpty(entry.VideoURL, existingVid)
			wantC := entry.WantCount
			if existingWant > wantC {
				wantC = existingWant
			}
			viewC := entry.ViewCount
			if existingView > viewC {
				viewC = existingView
			}
			_, err = store.DB.ExecContext(ctx, `
				UPDATE platform_items
				SET title = ?, description = ?, price_cny = ?, quantity = ?, status = ?,
				    category_id = ?, image_urls_json = ?, video_url = ?, want_count = ?, view_count = ?,
				    synced_at = ?, updated_at = ?
				WHERE id = ?
			`, title, desc, price, entry.Quantity, entry.Status, cat, imgs, vid, wantC, viewC, nowStr, nowStr, existingID)
			if err != nil {
				return nil, err
			}
			if !existingProdID.Valid {
				if matchedPID := MatchProductIDForItem(ctx, store, accountDBID, iid, title); matchedPID != nil {
					if _, bfErr := store.DB.ExecContext(ctx, `
						UPDATE platform_items
						SET product_id = ?, updated_at = ?
						WHERE id = ? AND product_id IS NULL
					`, *matchedPID, nowStr, existingID); bfErr != nil {
						slog.Warn("backfill platform_items.product_id failed", "account_id", accountDBID, "item_id", iid, "product_id", *matchedPID, "err", bfErr)
					}
				}
			}
			out.Updated++
		} else {
			return nil, err
		}

		out.Synced++
		switch entry.Status {
		case "online":
			out.Online++
		case "auditing":
			out.Auditing++
		case "offline":
			out.Offline++
		case "sold":
			out.Sold++
		case "draft":
			out.Draft++
		default:
			out.Offline++
		}
	}

	// Only mark missing local online/auditing/offline items as "deleted" when status=="all" and Complete==true.
	if normStatus == "all" && res.Complete {
		rows, err := store.DB.QueryContext(ctx, `
			SELECT id, item_id FROM platform_items
			WHERE account_id = ? AND status IN ('online', 'auditing', 'offline')
		`, accountDBID)
		if err != nil {
			return nil, err
		}
		var toDelete []int64
		for rows.Next() {
			var id int64
			var iid string
			if err := rows.Scan(&id, &iid); err == nil && !seen[iid] {
				toDelete = append(toDelete, id)
			}
		}
		_ = rows.Close()
		for _, id := range toDelete {
			if _, err := store.DB.ExecContext(ctx, `UPDATE platform_items SET status = 'deleted', synced_at = ?, updated_at = ? WHERE id = ?`, nowStr, nowStr, id); err == nil {
				out.Deleted++
			}
		}
	}

	acctLabel := firstNonEmpty(nickname, acctID)
	_ = store.LogAudit(ctx, "admin", "items.sync", fmt.Sprintf("account=%s synced=%d online=%d auditing=%d offline=%d sold=%d draft=%d deleted=%d pages=%d",
		acctLabel, out.Synced, out.Online, out.Auditing, out.Offline, out.Sold, out.Draft, out.Deleted, out.Pages))
	out.Message = fmt.Sprintf("已同步 %d 件商品（在售 %d / 审核中 %d / 已下架 %d / 已售出 %d）", out.Synced, out.Online, out.Auditing, out.Offline, out.Sold)
	return out, nil
}

func extractSnapshotDict(res *MTOPResult) map[string]any {
	dnode := res.InnerData()
	if len(dnode) == 0 {
		return nil
	}
	for _, k := range []string{"itemInfo", "editDetail", "itemDO", "item"} {
		if m := asMap(dnode[k]); len(m) > 0 {
			return m
		}
	}
	return dnode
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

func snapshotImageIndex(snapshot map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any)
	for _, entry := range asSlice(snapshot["imageInfoDOList"]) {
		if em := asMap(entry); em != nil && asInt(em["type"]) == 0 {
			if u := strings.TrimSpace(asString(em["url"])); u != "" {
				out[u] = em
			}
		}
	}
	return out
}

func normalizeSnapshotImage(entry map[string]any) map[string]any {
	w := asInt(entry["widthSize"])
	if w <= 0 {
		w = asInt(entry["width"])
	}
	if w <= 0 {
		w = 800
	}
	h := asInt(entry["heightSize"])
	if h <= 0 {
		h = asInt(entry["height"])
	}
	if h <= 0 {
		h = 800
	}
	return map[string]any{
		"type":       0,
		"url":        strings.TrimSpace(asString(entry["url"])),
		"widthSize":  w,
		"heightSize": h,
		"major":      asBool(entry["major"]),
		"isQrCode":   false,
	}
}

func snapshotVideoItems(snapshot map[string]any) []map[string]any {
	var out []map[string]any
	for _, entry := range asSlice(snapshot["imageInfoDOList"]) {
		if em := asMap(entry); em != nil && asInt(em["type"]) != 0 {
			out = append(out, cloneShallowMap(em))
		}
	}
	return out
}

func buildItemTextDTO(title, desc string) map[string]any {
	t := strings.TrimSpace(title)
	d := strings.TrimSpace(desc)
	if d == "" {
		d = t
	}
	return map[string]any{
		"title":        t,
		"desc":         d,
		"titleDescSeg": t + "\n" + d,
	}
}

func cloneMTOPOptions(opts *MTOPOptions, onCookie func(context.Context, string) error) *MTOPOptions {
	var out MTOPOptions
	if opts != nil {
		out = *opts
	}
	if onCookie != nil {
		out.OnCookieUpdate = onCookie
	}
	return &out
}

func cloneShallowMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func mapStr(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(asString(m[k]))
}
