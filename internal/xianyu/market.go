package xianyu

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var marketWantRe = regexp.MustCompile(`(\d+(?:\.\d+)?)(万)?\s*人想要`)

// MarketItem represents a parsed competitor listing from Xianyu market search.
type MarketItem struct {
	ItemID     string  `json:"item_id"`
	Title      string  `json:"title"`
	Price      float64 `json:"price"`
	PriceCNY   float64 `json:"price_cny"`
	SellerName string  `json:"seller_name"`
	Area       string  `json:"area"`
	WantCount  int     `json:"want_count"`
	ItemURL    string  `json:"item_url"`
	MainImage  string  `json:"main_image"`
}

// PriceReferenceResult holds median and suggested competitor pricing.
type PriceReferenceResult struct {
	Median            *float64 `json:"median"`
	Suggested         *float64 `json:"suggested"`
	MedianPriceCNY    *float64 `json:"median_price_cny"`
	SuggestedPriceCNY *float64 `json:"suggested_price_cny"`
}

// ParseMarketPrice parses a market search price string/list/number into float64.
func ParseMarketPrice(raw any) (float64, bool) {
	if raw == nil {
		return 0, false
	}
	var s string
	switch x := raw.(type) {
	case []any:
		var b strings.Builder
		for _, part := range x {
			if pm := asMap(part); pm != nil {
				b.WriteString(asString(pm["text"]))
			}
		}
		s = b.String()
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		s = asString(raw)
	}
	s = strings.ReplaceAll(s, "¥", "")
	s = strings.ReplaceAll(s, "￥", "")
	s = strings.ReplaceAll(s, "当前价", "")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	mult := 1.0
	if strings.HasSuffix(s, "万") {
		mult = 10000.0
		s = strings.TrimSpace(strings.TrimSuffix(s, "万"))
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f * mult, true
}

// ParseMarketWantCount extracts the "N人想要" count from fishTags.
func ParseMarketWantCount(tags map[string]any) int {
	if tags == nil {
		return 0
	}
	for _, tg := range tags {
		tgm := asMap(tg)
		if tgm == nil {
			continue
		}
		for _, entry := range asSlice(tgm["tagList"]) {
			em := asMap(entry)
			if em == nil {
				continue
			}
			dm := asMap(em["data"])
			if dm == nil {
				continue
			}
			text := asString(dm["content"])
			if m := marketWantRe.FindStringSubmatch(text); len(m) >= 2 {
				val, err := strconv.ParseFloat(m[1], 64)
				if err == nil {
					if len(m) >= 3 && m[2] == "万" {
						val *= 10000
					}
					return int(val)
				}
			}
		}
	}
	return 0
}

// ParseMarketItem parses a raw search result entry into a MarketItem.
func ParseMarketItem(raw map[string]any) *MarketItem {
	if raw == nil {
		return nil
	}
	item := asMap(asMap(raw["data"])["item"])
	if item == nil {
		item = asMap(raw["item"])
	}
	if item == nil {
		item = raw
	}
	main := asMap(item["main"])
	if main == nil {
		return nil
	}
	content := asMap(main["exContent"])
	if content == nil {
		content = main
	}
	price, ok := ParseMarketPrice(content["price"])
	if !ok {
		return nil
	}
	click := asMap(main["clickParam"])
	if click == nil {
		click = asMap(raw["clickParam"])
	}
	args := asMap(click["args"])
	if args == nil {
		args = click
	}
	itemID := firstNonEmpty(mapStr(args, "item_id"), mapStr(args, "itemId"), mapStr(args, "id"))
	return &MarketItem{
		ItemID:     itemID,
		Title:      asString(content["title"]),
		Price:      price,
		PriceCNY:   price,
		SellerName: asString(content["userNickName"]),
		Area:       asString(content["area"]),
		WantCount:  ParseMarketWantCount(asMap(content["fishTags"])),
		ItemURL:    CanonicalItemURL(itemID),
		MainImage:  asString(content["picUrl"]),
	}
}

// PriceReference computes median and suggested (median * 0.98) competitor pricing.
func PriceReference(prices []float64) PriceReferenceResult {
	if len(prices) == 0 {
		return PriceReferenceResult{}
	}
	cp := make([]float64, len(prices))
	copy(cp, prices)
	sort.Float64s(cp)
	var mid float64
	n := len(cp)
	if n%2 == 1 {
		mid = cp[n/2]
	} else {
		mid = (cp[n/2-1] + cp[n/2]) / 2.0
	}
	mid = math.Round(mid*100) / 100
	sug := mid
	if mid > 1.0 {
		sug = math.Round(math.Max(0.01, mid*0.98)*100) / 100
	}
	return PriceReferenceResult{
		Median:            &mid,
		Suggested:         &sug,
		MedianPriceCNY:    &mid,
		SuggestedPriceCNY: &sug,
	}
}

// SearchMarketItems queries Xianyu PC search MTOP API for market price research.
func SearchMarketItems(ctx context.Context, cookie, keyword string, page, pageSize int, opts *MTOPOptions) ([]MarketItem, PriceReferenceResult, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 30 {
		pageSize = 20
	}
	o := cloneMTOPOptions(opts, nil)
	o.Version = "1.0"
	res := MTOPCall(ctx, cookie, "mtop.taobao.idlemtopsearch.pc.search", map[string]any{
		"pageNumber":      page,
		"keyword":         strings.TrimSpace(keyword),
		"fromFilter":      false,
		"rowsPerPage":     pageSize,
		"sortValue":       "",
		"sortField":       "",
		"customDistance":  "",
		"gps":             "",
		"propValueStr":    map[string]any{},
		"customGps":       "",
		"searchReqFromPage": "pcSearch",
		"extraFilterValue": "{}",
		"userPositionJson": "{}",
	}, o)
	if !res.Success {
		return nil, PriceReferenceResult{}, &MTOPError{Message: firstNonEmpty(res.Error, "搜索闲鱼行情失败"), Result: res}
	}
	dnode := res.InnerData()
	rawList := asSlice(dnode["resultList"])
	var items []MarketItem
	var prices []float64
	for _, entry := range rawList {
		if em := asMap(entry); em != nil {
			if parsed := ParseMarketItem(em); parsed != nil {
				items = append(items, *parsed)
				if parsed.Price >= 0.5 && parsed.Price < 999 {
					prices = append(prices, parsed.Price)
				}
			}
		}
	}
	return items, PriceReference(prices), nil
}

// MTOPError wraps a failed MTOPResult as a Go error.
type MTOPError struct {
	Message string
	Result  *MTOPResult
}

func (e *MTOPError) Error() string {
	return e.Message
}
