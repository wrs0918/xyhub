package xianyu

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// SellerItem is a normalized seller item returned from Goofish MTOP item APIs.
type SellerItem struct {
	ItemID           string   `json:"item_id"`
	Title            string   `json:"title"`
	Description      string   `json:"description"`
	PriceCNY         float64  `json:"price_cny"`
	Quantity         int      `json:"quantity"`
	Status           string   `json:"status"` // online | auditing | offline | sold | draft
	CategoryID       string   `json:"category_id"`
	ImageURLs        []string `json:"image_urls"`
	VideoURL         string   `json:"video_url"`
	WantCount        int      `json:"want_count"`
	ViewCount        int      `json:"view_count"`
	ExposureCount    int      `json:"exposure_count"`
	HasWantCount     bool     `json:"-"`
	HasViewCount     bool     `json:"-"`
	HasExposureCount bool     `json:"-"`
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
	AlreadyPolished   bool        `json:"already_polished,omitempty"`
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

// RemovedItem records a local online/auditing item that disappeared from a complete platform sync.
type RemovedItem struct {
	ItemID     string `json:"item_id"`
	Title      string `json:"title"`
	PrevStatus string `json:"prev_status"`
}

// ItemSyncResult summarizes SyncAccountItems.
type ItemSyncResult struct {
	OK             bool          `json:"ok"`
	Synced         int           `json:"synced"`
	Inserted       int           `json:"inserted"`
	Updated        int           `json:"updated"`
	Pages          int           `json:"pages"`
	Online         int           `json:"online"`
	Auditing       int           `json:"auditing"`
	Offline        int           `json:"offline"`
	Sold           int           `json:"sold"`
	Draft          int           `json:"draft"`
	Deleted        int           `json:"deleted"`
	RemovedItems   []RemovedItem `json:"removed_items,omitempty"`
	RiskControl    bool          `json:"risk_control"`
	SessionExpired bool          `json:"session_expired"`
	Message        string        `json:"message"`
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

	wantCount, hasWant := extractMetricCount(card, []string{
		"wantCnt", "wantCount", "wantNum", "want", "favorNum", "favorCnt", "collectNum", "collectCount", "likeCnt",
	})
	exposureCount, hasExposure := extractMetricCount(card, []string{
		"exposureCnt", "exposureCount", "exposureNum", "exposure", "expoCnt", "showCnt", "impressionCnt", "impressions",
	})
	if wantCount == 0 || exposureCount == 0 {
		if fishTags := asMap(card["fishTags"]); fishTags != nil {
			for _, tg := range fishTags {
				if tgm := asMap(tg); tgm != nil {
					for _, tag := range asSlice(tgm["tagList"]) {
						if tm := asMap(tag); tm != nil {
							if dm := asMap(tm["data"]); dm != nil {
								c := asString(dm["content"])
								if wantCount == 0 && strings.Contains(c, "想要") {
									wantCount = ParseCount(c)
									hasWant = true
								}
								if exposureCount == 0 && strings.Contains(c, "曝光") {
									exposureCount = ParseCount(c)
									hasExposure = true
								}
							}
						}
					}
				}
			}
		}
	}

	viewCount, hasView := extractMetricCount(card, []string{
		"browseCnt", "browseCount", "viewCount", "pvCount", "viewNum", "browseNum",
	})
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
		ItemID:           itemID,
		Title:            title,
		Description:      desc,
		PriceCNY:         ParsePriceCNY(card),
		Quantity:         qty,
		Status:           ParseItemStatus(card, defaultStatus, source),
		CategoryID:       categoryID,
		ImageURLs:        imageURLs,
		VideoURL:         videoURL,
		WantCount:        wantCount,
		ViewCount:        viewCount,
		ExposureCount:    exposureCount,
		HasWantCount:     hasWant,
		HasViewCount:     hasView,
		HasExposureCount: hasExposure,
	}
}

var itemMetricKeyRe = regexp.MustCompile(`(?i)(want|expo|show|impress|browse|view|pv|collect|favor|like)`)

func extractMetricCount(card map[string]any, keys []string) (int, bool) {
	if card == nil {
		return 0, false
	}
	bestVal := 0
	found := false
	checkMap := func(m map[string]any) {
		if m == nil {
			return
		}
		for _, k := range keys {
			if raw, ok := m[k]; ok && raw != nil {
				v := ParseCount(raw)
				if !found || v > bestVal {
					bestVal = v
					found = true
				}
			}
		}
	}
	checkMap(card)
	priorityNested := []string{"itemData", "data", "detailParams", "statistics", "itemStat", "stat", "trackParams"}
	visited := make(map[string]bool, len(priorityNested))
	for _, nk := range priorityNested {
		visited[nk] = true
		if sub := asMap(card[nk]); sub != nil {
			checkMap(sub)
		}
	}
	for k, v := range card {
		if visited[k] {
			continue
		}
		if sub := asMap(v); sub != nil {
			checkMap(sub)
		}
	}
	return bestVal, found
}

// ExtractItemMetricRawKeys collects flattened metric-like keys (depth <= 3) from a raw MTOP item card for diagnostics.
func ExtractItemMetricRawKeys(rawEntry any) map[string]any {
	out := make(map[string]any)
	var walk func(prefix string, node any, depth int)
	walk = func(prefix string, node any, depth int) {
		if depth > 3 || node == nil {
			return
		}
		switch x := node.(type) {
		case map[string]any:
			for k, v := range x {
				path := k
				if prefix != "" {
					path = prefix + "." + k
				}
				switch vv := v.(type) {
				case map[string]any, []any:
					walk(path, vv, depth+1)
				default:
					if itemMetricKeyRe.MatchString(k) {
						s := strings.TrimSpace(asString(vv))
						if len([]rune(s)) <= 80 {
							out[path] = vv
						}
					}
				}
			}
		case []any:
			limit := len(x)
			if limit > 8 {
				limit = 8
			}
			for i := 0; i < limit; i++ {
				walk(prefix, x[i], depth+1)
			}
		}
	}
	walk("", rawEntry, 0)
	return out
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
	if incoming.HasWantCount {
		merged.HasWantCount = true
	}
	if incoming.WantCount > merged.WantCount {
		merged.WantCount = incoming.WantCount
	}
	if incoming.HasViewCount {
		merged.HasViewCount = true
	}
	if incoming.ViewCount > merged.ViewCount {
		merged.ViewCount = incoming.ViewCount
	}
	if incoming.HasExposureCount {
		merged.HasExposureCount = true
	}
	if incoming.ExposureCount > merged.ExposureCount {
		merged.ExposureCount = incoming.ExposureCount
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
