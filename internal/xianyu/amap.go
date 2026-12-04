package xianyu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	AmapInputTipsURL = "https://restapi.amap.com/v3/assistant/inputtips"
	DefaultAmapKey   = "c9b68d4ce9a2a97f22a4a439404488ca"
	amapOrigin       = "https://seller.goofish.com"
)

var districtSplitRe = regexp.MustCompile(`^(.*?(?:省|自治区|特别行政区))?(.*?(?:市|自治州|地区|盟))?(.*)$`)

// AmapTip represents a single parsed Amap POI input tip.
type AmapTip struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	District      string `json:"district"`
	Adcode        string `json:"adcode"`
	Location      string `json:"location"`
	Address       string `json:"address"`
	Typecode      string `json:"typecode"`
	Prov          string `json:"prov"`
	City          string `json:"city"`
	Area          string `json:"area"`
	SearchKeyword string `json:"search_keyword"`
	ExpectedText  string `json:"expected_text"`
}

// AmapSearchResult is returned by AmapInputTipsService.Search.
type AmapSearchResult struct {
	Tips     []AmapTip `json:"tips"`
	Count    int       `json:"count"`
	Keywords string    `json:"keywords"`
}

// AmapInputTipsService queries Amap POI input tips for Xianyu item location selection.
type AmapInputTipsService struct {
	APIKey     string
	BaseURL    string
	HTTPClient *http.Client
}

// NewAmapInputTipsService creates a new Amap POI search service.
func NewAmapInputTipsService(apiKey string) *AmapInputTipsService {
	k := strings.TrimSpace(apiKey)
	if k == "" {
		k = DefaultAmapKey
	}
	return &AmapInputTipsService{
		APIKey:  k,
		BaseURL: AmapInputTipsURL,
		HTTPClient: &http.Client{
			Timeout: 20 * time.Second,
		},
	}
}

// Search queries Amap inputtips for the given keywords and city.
func (s *AmapInputTipsService) Search(ctx context.Context, keywords, city string) (*AmapSearchResult, error) {
	kw := strings.TrimSpace(keywords)
	if kw == "" {
		return nil, fmt.Errorf("请输入所在地关键词")
	}
	if strings.TrimSpace(city) == "" {
		city = "全国"
	}
	key := strings.TrimSpace(s.APIKey)
	if key == "" {
		key = DefaultAmapKey
	}
	baseURL := s.BaseURL
	if baseURL == "" {
		baseURL = AmapInputTipsURL
	}
	client := s.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}

	q := url.Values{}
	q.Set("s", "rsv3")
	q.Set("key", key)
	q.Set("platform", "JS")
	q.Set("logversion", "2.0")
	q.Set("sdkversion", "2.0")
	q.Set("appname", amapOrigin)
	q.Set("keywords", kw)
	q.Set("city", strings.TrimSpace(city))
	q.Set("citylimit", "false")
	q.Set("datatype", "all")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("所在地搜索接口请求失败，请稍后重试: %w", err)
	}
	req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	req.Header.Set("Origin", amapOrigin)
	req.Header.Set("Referer", amapOrigin+"/")
	req.Header.Set("User-Agent", DefaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("所在地搜索接口请求失败，请稍后重试: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("所在地搜索接口请求失败，请稍后重试: %w", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("所在地搜索失败：高德接口响应解析失败")
	}
	if strings.TrimSpace(asString(body["status"])) != "1" {
		info := strings.TrimSpace(amapText(body["info"]))
		if info == "" {
			info = "高德接口未返回成功状态"
		}
		return nil, fmt.Errorf("所在地搜索失败：%s", info)
	}

	var tips []AmapTip
	for _, rawTip := range asSlice(body["tips"]) {
		if tip := parseAmapTip(rawTip); tip != nil {
			tips = append(tips, *tip)
		}
	}
	if tips == nil {
		tips = []AmapTip{}
	}
	return &AmapSearchResult{
		Tips:     tips,
		Count:    len(tips),
		Keywords: kw,
	}, nil
}

func amapText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64, int, int64:
		return strings.TrimSpace(asString(x))
	default:
		return ""
	}
}

func splitDistrict(district, rawCity string) (prov, city, area string) {
	text := strings.TrimSpace(district)
	if text == "" {
		return "", rawCity, ""
	}
	for _, muni := range []string{"北京市", "上海市", "天津市", "重庆市"} {
		if strings.HasPrefix(text, muni) {
			return muni, muni, strings.TrimSpace(text[len(muni):])
		}
	}
	m := districtSplitRe.FindStringSubmatch(text)
	if len(m) == 4 {
		prov = strings.TrimSpace(m[1])
		city = strings.TrimSpace(m[2])
		if city == "" {
			city = firstNonEmpty(rawCity, prov)
		}
		area = strings.TrimSpace(m[3])
		if prov == "" {
			prov = city
		}
		return prov, city, area
	}
	return text, firstNonEmpty(rawCity, text), ""
}

func parseAmapTip(raw any) *AmapTip {
	m := asMap(raw)
	if m == nil {
		return nil
	}
	name := amapText(m["name"])
	if name == "" {
		return nil
	}
	district := amapText(m["district"])
	address := amapText(m["address"])
	rawCity := amapText(m["city"])
	prov, city, area := splitDistrict(district, rawCity)
	detailText := district + address
	expected := name
	if detailText != "" {
		expected = name + " / " + detailText
	}
	return &AmapTip{
		ID:            amapText(m["id"]),
		Name:          name,
		District:      district,
		Adcode:        amapText(m["adcode"]),
		Location:      amapText(m["location"]),
		Address:       address,
		Typecode:      amapText(m["typecode"]),
		Prov:          prov,
		City:          city,
		Area:          area,
		SearchKeyword: name,
		ExpectedText:  expected,
	}
}
