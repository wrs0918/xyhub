package suppliers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/types"
)

const (
	defaultFeedCacheTTL    = 5 * time.Minute
	maxFeedCacheTTL        = 1 * time.Hour
	defaultCatalogCacheTTL = 5 * time.Second
	maxCatalogCacheTTL     = 60 * time.Second
	maxWarrantyRunes       = 200
	maxInstructionsRunes   = 800
)

type merchantFeedItem struct {
	ID          string
	Title       string
	Description string
	Link        string
	ImageLink   string
	ProductType string
	Price       string
}

type rssFeed struct {
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Items []rssItem `xml:"item"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Description string `xml:"description"`
	Link        string `xml:"link"`
	ID          string `xml:"http://base.google.com/ns/1.0 id"`
	ImageLink   string `xml:"http://base.google.com/ns/1.0 image_link"`
	ProductType string `xml:"http://base.google.com/ns/1.0 product_type"`
	Price       string `xml:"http://base.google.com/ns/1.0 price"`
}

// parseMerchantFeedXML parses a Google Merchant RSS 2.0 XML document into a map keyed by <g:id>.
// Invalid XML returns an empty map without panicking.
func parseMerchantFeedXML(raw []byte) map[string]merchantFeedItem {
	out := make(map[string]merchantFeedItem)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return out
	}
	var doc rssFeed
	if err := xml.Unmarshal(trimmed, &doc); err != nil {
		return out
	}
	for _, it := range doc.Channel.Items {
		id := strings.TrimSpace(it.ID)
		if id == "" {
			continue
		}
		out[id] = merchantFeedItem{
			ID:          id,
			Title:       strings.TrimSpace(it.Title),
			Description: strings.TrimSpace(it.Description),
			Link:        strings.TrimSpace(it.Link),
			ImageLink:   strings.TrimSpace(it.ImageLink),
			ProductType: strings.TrimSpace(it.ProductType),
			Price:       strings.TrimSpace(it.Price),
		}
	}
	return out
}

type feedCacheEntry struct {
	items     map[string]merchantFeedItem
	expiresAt time.Time
	done      chan struct{}
	ready     bool
}

var (
	feedCacheMu sync.Mutex
	feedCache   = make(map[string]*feedCacheEntry)
)

// fetchMerchantFeedCached retrieves and caches a Google Merchant RSS feed using the SSRF-guarded
// supplier HTTP client. Failures degrade gracefully (log warning, return nil) and never block catalog calls.
func fetchMerchantFeedCached(ctx context.Context, h *supplierHTTP, feedURL string, ttl time.Duration) map[string]merchantFeedItem {
	cleanURL := strings.TrimSpace(feedURL)
	if cleanURL == "" || h == nil {
		return nil
	}
	if ttl <= 0 {
		ttl = defaultFeedCacheTTL
	}
	if ttl > maxFeedCacheTTL {
		ttl = maxFeedCacheTTL
	}
	// Scope cache key by URL and allowPrivate flag to avoid cross-context leakage.
	cacheKey := fmt.Sprintf("%v|%s", h.allowPrivate, cleanURL)

	feedCacheMu.Lock()
	if existing, ok := feedCache[cacheKey]; ok {
		if existing.ready && time.Now().Before(existing.expiresAt) {
			items := existing.items
			feedCacheMu.Unlock()
			return items
		}
		if !existing.ready && existing.done != nil {
			done := existing.done
			feedCacheMu.Unlock()
			select {
			case <-done:
				feedCacheMu.Lock()
				var items map[string]merchantFeedItem
				if cur, still := feedCache[cacheKey]; still && cur.ready {
					items = cur.items
				}
				feedCacheMu.Unlock()
				return items
			case <-ctx.Done():
				return nil
			}
		}
	}
	entry := &feedCacheEntry{done: make(chan struct{})}
	feedCache[cacheKey] = entry
	feedCacheMu.Unlock()

	var fetched map[string]merchantFeedItem
	res, err := h.request(ctx, "GET", cleanURL, map[string]string{"Accept": "application/xml, text/xml, */*;q=0.1"}, nil, nil, false)
	if err != nil {
		slog.Warn("supplier merchant feed fetch failed; degrading without feed metadata", "error", err)
	} else if res.Status < 200 || res.Status >= 300 {
		slog.Warn("supplier merchant feed returned non-2xx; degrading without feed metadata", "status", res.Status)
	} else {
		parsed := parseMerchantFeedXML([]byte(res.Text))
		if len(parsed) == 0 {
			slog.Warn("supplier merchant feed XML yielded zero items; degrading without feed metadata")
		} else {
			fetched = parsed
		}
	}

	feedCacheMu.Lock()
	if len(fetched) > 0 {
		entry.items = fetched
		entry.expiresAt = time.Now().Add(ttl)
		entry.ready = true
	} else {
		delete(feedCache, cacheKey)
	}
	close(entry.done)
	feedCacheMu.Unlock()
	return fetched
}

// enrichProductFromFeed merges storefront metadata (image, category, product_url, description,
// warranty, delivery instructions, retail_price) into p without EVER altering live API price/stock.
func enrichProductFromFeed(p *types.UpstreamProduct, fm merchantFeedItem, secrets []string) {
	if p == nil {
		return
	}
	if strings.TrimSpace(p.ImageURL) == "" && strings.TrimSpace(fm.ImageLink) != "" {
		p.ImageURL = strings.TrimSpace(fm.ImageLink)
	}
	if strings.TrimSpace(p.Category) == "" && strings.TrimSpace(fm.ProductType) != "" {
		p.Category = strings.TrimSpace(fm.ProductType)
	}
	if strings.TrimSpace(p.ProductURL) == "" && strings.TrimSpace(fm.Link) != "" {
		p.ProductURL = strings.TrimSpace(fm.Link)
	}
	if strings.TrimSpace(p.Description) == "" && strings.TrimSpace(fm.Description) != "" {
		p.Description = security.Redact(strings.TrimSpace(fm.Description), secrets...)
	}
	if strings.TrimSpace(fm.Link) != "" || strings.TrimSpace(fm.Price) != "" {
		if p.Raw == nil {
			p.Raw = make(map[string]any, 2)
		}
		if strings.TrimSpace(fm.Link) != "" {
			if _, exists := p.Raw["product_url"]; !exists {
				p.Raw["product_url"] = strings.TrimSpace(fm.Link)
			}
		}
		if strings.TrimSpace(fm.Price) != "" {
			if _, exists := p.Raw["retail_price"]; !exists {
				p.Raw["retail_price"] = strings.TrimSpace(fm.Price)
			}
		}
	}
	if (strings.TrimSpace(p.Warranty) == "" || strings.TrimSpace(p.DeliveryInstructions) == "") && strings.TrimSpace(p.Description) != "" {
		w, inst := extractDescriptionSections(p.Description)
		if strings.TrimSpace(p.Warranty) == "" && w != "" {
			p.Warranty = w
		}
		if strings.TrimSpace(p.DeliveryInstructions) == "" && inst != "" {
			p.DeliveryInstructions = inst
		}
	}
}

func stripLeadingHeadingSymbols(s string) string {
	return strings.TrimSpace(strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsSymbol(r) || unicode.IsPunct(r) || r == '\uFE0F' || r == '\u200D'
	}))
}

func truncateRunesLen(s string, maxLen int) string {
	if maxLen <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= maxLen {
		return s
	}
	return strings.TrimSpace(string(rs[:maxLen]))
}

// extractDescriptionSections extracts warranty and important/requirements sections
// from structured supplier product descriptions.
func extractDescriptionSections(desc string) (warranty, instructions string) {
	if strings.TrimSpace(desc) == "" {
		return "", ""
	}
	var (
		mode       string // "" | "warranty" | "instructions"
		wLines     []string
		instLines  []string
	)
	lines := strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		clean := stripLeadingHeadingSymbols(line)
		lower := strings.ToLower(clean)

		// Inline single-line note: e.g. "Note: Buy only 1 quantity..."
		if strings.HasPrefix(lower, "note:") || strings.HasPrefix(lower, "notes:") ||
			strings.HasPrefix(lower, "important:") || strings.HasPrefix(lower, "warning:") {
			mode = "instructions"
			instLines = append(instLines, strings.TrimSpace(clean))
			continue
		}
		if strings.HasPrefix(lower, "warranty:") || strings.HasPrefix(lower, "guarantee:") || strings.HasPrefix(lower, "质保:") || strings.HasPrefix(lower, "质保：") {
			mode = "warranty"
			wLines = append(wLines, strings.TrimSpace(clean))
			continue
		}

		// Heading detection
		switch {
		case lower == "warranty" || lower == "guarantee" || lower == "质保" || lower == "质保说明":
			mode = "warranty"
			continue
		case lower == "important" || lower == "requirements" || lower == "requirement" ||
			lower == "note" || lower == "notes" || lower == "how to use" || lower == "注意事项" || lower == "使用说明":
			mode = "instructions"
			continue
		case lower == "what you get" || lower == "features" || lower == "description" || lower == "overview" || lower == "includes":
			mode = ""
			continue
		}

		switch mode {
		case "warranty":
			wLines = append(wLines, strings.TrimSpace(line))
		case "instructions":
			instLines = append(instLines, strings.TrimSpace(line))
		}
	}
	if len(wLines) > 0 {
		warranty = truncateRunesLen(strings.Join(wLines, "\n"), maxWarrantyRunes)
	}
	if len(instLines) > 0 {
		instructions = truncateRunesLen(strings.Join(instLines, "\n"), maxInstructionsRunes)
	}
	return warranty, instructions
}

// --------------------------------------------------------------------------- Short-TTL catalog snapshot cache

type catalogCacheEntry struct {
	products  []types.UpstreamProduct
	expiresAt time.Time
	done      chan struct{}
	ready     bool
	err       error
}

var (
	catalogCacheMu sync.Mutex
	catalogCache   = make(map[string]*catalogCacheEntry)
)

func (a *GenericHTTPAdapter) catalogCacheKey() string {
	keySum := sha256.Sum256([]byte(a.ctx.APIKey))
	catSec := a.section("catalog")
	catPath := strings.TrimSpace(ContentToText(catSec["path"]))
	feedURL := strings.TrimSpace(ContentToText(catSec["feed_url"]))
	return fmt.Sprintf("%d|%s|%s|%s|%s",
		a.ctx.ID,
		strings.TrimRight(strings.TrimSpace(a.ctx.BaseURL), "/"),
		catPath,
		feedURL,
		hex.EncodeToString(keySum[:8]),
	)
}

func (a *GenericHTTPAdapter) catalogCacheTTL() time.Duration {
	if raw, ok := a.section("product")["cache_ttl_sec"]; ok {
		if f, ok := ToFloat(raw); ok && f >= 0 {
			d := time.Duration(f * float64(time.Second))
			if d > maxCatalogCacheTTL {
				return maxCatalogCacheTTL
			}
			return d
		}
	}
	if raw, ok := a.section("catalog")["cache_ttl_sec"]; ok {
		if f, ok := ToFloat(raw); ok && f >= 0 {
			d := time.Duration(f * float64(time.Second))
			if d > maxCatalogCacheTTL {
				return maxCatalogCacheTTL
			}
			return d
		}
	}
	return defaultCatalogCacheTTL
}

func cloneUpstreamProducts(src []types.UpstreamProduct) []types.UpstreamProduct {
	if src == nil {
		return nil
	}
	out := make([]types.UpstreamProduct, len(src))
	for i, p := range src {
		out[i] = cloneUpstreamProduct(p)
	}
	return out
}

func cloneUpstreamProduct(p types.UpstreamProduct) types.UpstreamProduct {
	cp := p
	if p.Price != nil {
		v := *p.Price
		cp.Price = &v
	}
	if p.PriceCNY != nil {
		v := *p.PriceCNY
		cp.PriceCNY = &v
	}
	if p.Stock != nil {
		v := *p.Stock
		cp.Stock = &v
	}
	if p.InStock != nil {
		v := *p.InStock
		cp.InStock = &v
	}
	if p.AutoDelivery != nil {
		v := *p.AutoDelivery
		cp.AutoDelivery = &v
	}
	if p.RequiredParams != nil {
		cp.RequiredParams = append([]string(nil), p.RequiredParams...)
	}
	if p.Raw != nil {
		raw := make(map[string]any, len(p.Raw))
		for k, v := range p.Raw {
			raw[k] = v
		}
		cp.Raw = raw
	}
	return cp
}

func (a *GenericHTTPAdapter) setCatalogCache(products []types.UpstreamProduct) {
	ttl := a.catalogCacheTTL()
	if ttl <= 0 {
		return
	}
	key := a.catalogCacheKey()
	catalogCacheMu.Lock()
	catalogCache[key] = &catalogCacheEntry{
		products:  cloneUpstreamProducts(products),
		expiresAt: time.Now().Add(ttl),
		ready:     true,
	}
	catalogCacheMu.Unlock()
}

// listProductsCached coalesces concurrent/bursty GetProduct calls into a single upstream catalog GET
// within the configured short TTL window.
func (a *GenericHTTPAdapter) listProductsCached(ctx context.Context) ([]types.UpstreamProduct, error) {
	ttl := a.catalogCacheTTL()
	if ttl <= 0 {
		return a.ListProducts(ctx)
	}
	key := a.catalogCacheKey()
	catalogCacheMu.Lock()
	if existing, ok := catalogCache[key]; ok {
		if existing.ready && time.Now().Before(existing.expiresAt) {
			out := cloneUpstreamProducts(existing.products)
			catalogCacheMu.Unlock()
			return out, nil
		}
		if !existing.ready && existing.done != nil {
			done := existing.done
			catalogCacheMu.Unlock()
			select {
			case <-done:
				catalogCacheMu.Lock()
				var out []types.UpstreamProduct
				var cachedErr error
				if cur, still := catalogCache[key]; still && cur.ready {
					out = cloneUpstreamProducts(cur.products)
					cachedErr = cur.err
				}
				catalogCacheMu.Unlock()
				if cachedErr != nil {
					return nil, cachedErr
				}
				if out != nil {
					return out, nil
				}
				return a.ListProducts(ctx)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	entry := &catalogCacheEntry{done: make(chan struct{})}
	catalogCache[key] = entry
	catalogCacheMu.Unlock()

	products, err := a.ListProducts(ctx)

	catalogCacheMu.Lock()
	if err == nil {
		entry.products = cloneUpstreamProducts(products)
		entry.expiresAt = time.Now().Add(ttl)
		entry.ready = true
	} else {
		entry.err = err
		entry.ready = true
		delete(catalogCache, key)
	}
	close(entry.done)
	catalogCacheMu.Unlock()
	if err != nil {
		return nil, err
	}
	return cloneUpstreamProducts(products), nil
}
