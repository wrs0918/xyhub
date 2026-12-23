package channels

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/secretbox"
	"github.com/wrs0918/xyhub/internal/security"
)

const (
	DefaultSellAuthAPIBase   = "https://api.sellauth.com/v1"
	DefaultOutboundFXUSD     = 7.25
	outboundSyncTimeout      = 30 * time.Second
	perChannelSyncTimeout    = 10 * time.Second
	maxConcurrentChannelSync = 16
	maxOutboundRespBytes     = 64 * 1024
)

var (
	outboundSyncSem = make(chan struct{}, 8)
	outboundSyncWg  sync.WaitGroup
)

// OutboundSyncPayload describes a normalized product inventory/price/status snapshot
// pushed to an outbound sales channel.
type OutboundSyncPayload struct {
	ProductID         int64   `json:"product_id"`
	SKUCode           string  `json:"sku_code"`
	ProductName       string  `json:"product_name"`
	ExternalItemID    string  `json:"external_item_id"`
	ExternalVariantID string  `json:"external_variant_id,omitempty"`
	PriceCNY          float64 `json:"price_cny"`
	PriceChannel      float64 `json:"price_channel"`
	Currency          string  `json:"currency"`
	Stock             *int    `json:"stock,omitempty"`
	InStock           bool    `json:"in_stock"`
	Status            string  `json:"status"` // "online" | "offline"
	Reason            string  `json:"reason"` // "watchdog" | "inventory" | "product_update" | "manual"
}

// ChannelOutboundAdapter abstracts outbound product state synchronization for a channel kind.
type ChannelOutboundAdapter interface {
	Kind() string
	CanSyncOutbound(cfg *db.ChannelConfig, cfgMap map[string]any) bool
	SyncProduct(ctx context.Context, cfg *db.ChannelConfig, cfgMap map[string]any, item OutboundSyncPayload) error
}

// OutboundSyncOptions configures outbound channel sync behavior and test hooks.
type OutboundSyncOptions struct {
	ChannelIDs   []int64
	HTTPClient   *http.Client
	AllowPrivate bool
	NowFn        func() time.Time
	Adapters     map[string]ChannelOutboundAdapter
}

// ChannelSyncSummary summarizes sync results for a single channel.
type ChannelSyncSummary struct {
	ChannelID    int64  `json:"channel_id"`
	ChannelCode  string `json:"channel_code"`
	Kind         string `json:"kind"`
	Status       string `json:"status"` // "ok" | "partial" | "error" | "skipped"
	SyncedCount  int    `json:"synced_count"`
	FailedCount  int    `json:"failed_count"`
	SkippedCount int    `json:"skipped_count"`
	LastError    string `json:"last_error,omitempty"`
	DurationMs   int64  `json:"duration_ms"`
}

// OutboundSyncReport aggregates outbound sync execution across all matching channels.
type OutboundSyncReport struct {
	Reason   string               `json:"reason"`
	Channels []ChannelSyncSummary `json:"channels"`
	Synced   int                  `json:"synced"`
	Failed   int                  `json:"failed"`
	Skipped  int                  `json:"skipped"`
}

func mergeOutboundSyncOptions(opts []OutboundSyncOptions) OutboundSyncOptions {
	var merged OutboundSyncOptions
	for _, o := range opts {
		if len(o.ChannelIDs) > 0 {
			merged.ChannelIDs = append(merged.ChannelIDs, o.ChannelIDs...)
		}
		if o.HTTPClient != nil {
			merged.HTTPClient = o.HTTPClient
		}
		if o.AllowPrivate {
			merged.AllowPrivate = true
		}
		if o.NowFn != nil {
			merged.NowFn = o.NowFn
		}
		if len(o.Adapters) > 0 {
			if merged.Adapters == nil {
				merged.Adapters = make(map[string]ChannelOutboundAdapter, len(o.Adapters))
			}
			for k, v := range o.Adapters {
				merged.Adapters[strings.ToLower(strings.TrimSpace(k))] = v
			}
		}
	}
	return merged
}

func (o OutboundSyncOptions) now() time.Time {
	if o.NowFn != nil {
		return o.NowFn().UTC()
	}
	return db.NowUTC()
}

func (o OutboundSyncOptions) httpClient() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return security.NewSafeHTTPClient(15*time.Second, o.AllowPrivate)
}

// SignWebhookHMACSHA256 returns "sha256=<hex>" for body signed with secret.
func SignWebhookHMACSHA256(body []byte, secret string) string {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(trimmed))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// --------------------------------------------------------------------------- Outbound Adapters

// SellAuthOutboundAdapter pushes stock/price/status updates to SellAuth's REST API.
type SellAuthOutboundAdapter struct {
	HTTPClient   *http.Client
	AllowPrivate bool
}

func (a *SellAuthOutboundAdapter) Kind() string { return "sellauth" }

func (a *SellAuthOutboundAdapter) CanSyncOutbound(cfg *db.ChannelConfig, cfgMap map[string]any) bool {
	if cfg == nil || strings.TrimSpace(cfg.APIKey) == "" {
		return false
	}
	return anyToIDString(cfgMap["shop_id"]) != "" || extractNestedOutboundString(cfgMap, "url", "outbound_url") != ""
}

func (a *SellAuthOutboundAdapter) SyncProduct(ctx context.Context, cfg *db.ChannelConfig, cfgMap map[string]any, item OutboundSyncPayload) error {
	if cfg == nil {
		return fmt.Errorf("channel config is nil")
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" || secretbox.IsEncrypted(apiKey) {
		return fmt.Errorf("SellAuth 缺少有效 api_key")
	}
	shopID := anyToIDString(cfgMap["shop_id"])

	targetURL := extractNestedOutboundString(cfgMap, "url", "outbound_url")
	if targetURL != "" {
		targetURL = expandOutboundPlaceholders(targetURL, shopID, item, true)
	} else {
		if shopID == "" {
			return fmt.Errorf("SellAuth 出站同步缺少 shop_id")
		}
		apiBase := firstConfigString(cfgMap, "outbound_api_base", "api_base")
		if apiBase == "" {
			apiBase = DefaultSellAuthAPIBase
		}
		apiBase = strings.TrimRight(apiBase, "/")

		pathTmpl := extractNestedOutboundString(cfgMap, "path", "outbound_path")
		if pathTmpl == "" {
			if strings.TrimSpace(item.ExternalVariantID) != "" {
				pathTmpl = "/shops/{shop_id}/products/{external_item_id}/variants/{external_variant_id}"
			} else {
				pathTmpl = "/shops/{shop_id}/products/{external_item_id}"
			}
		}
		expandedPath := expandOutboundPlaceholders(pathTmpl, shopID, item, true)
		targetURL = apiBase + "/" + strings.TrimLeft(expandedPath, "/")
	}

	allowPriv := a.AllowPrivate || a.HTTPClient != nil
	validatedURL, err := security.ValidateURL(ctx, targetURL, security.SSRFOptions{
		AllowPrivate: allowPriv,
		ResolveDNS:   a.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("SellAuth 出站 URL 校验失败: %w", err)
	}

	method := strings.ToUpper(extractNestedOutboundString(cfgMap, "method", "outbound_method"))
	if method == "" {
		method = http.MethodPut
	}

	bodyPayload := map[string]any{
		"product_id":          item.ProductID,
		"sku_code":            item.SKUCode,
		"product_name":        item.ProductName,
		"external_item_id":    item.ExternalItemID,
		"external_variant_id": item.ExternalVariantID,
		"price":               item.PriceChannel,
		"price_cny":           item.PriceCNY,
		"price_channel":       item.PriceChannel,
		"currency":            item.Currency,
		"stock":               item.Stock,
		"in_stock":            item.InStock,
		"status":              item.Status,
		"reason":              item.Reason,
	}
	rawBody, err := json.Marshal(bodyPayload)
	if err != nil {
		return fmt.Errorf("marshal sellauth payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, method, validatedURL, bytes.NewReader(rawBody))
	if err != nil {
		return fmt.Errorf("build sellauth request: %s", security.Redact(err.Error(), apiKey, cfg.Secret))
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client := a.HTTPClient
	if client == nil {
		client = security.NewSafeHTTPClient(15*time.Second, a.AllowPrivate)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("SellAuth 同步请求失败: %s", security.Redact(err.Error(), apiKey, cfg.Secret))
	}
	defer resp.Body.Close()

	respRaw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOutboundRespBytes))
	if readErr != nil && resp.StatusCode < 400 {
		slog.Warn("read sellauth outbound response warning", "channel", cfg.Code, "error", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := security.Redact(strings.TrimSpace(string(respRaw)), apiKey, cfg.Secret)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		if snippet != "" {
			return fmt.Errorf("SellAuth 同步返回 HTTP %d: %s", resp.StatusCode, snippet)
		}
		return fmt.Errorf("SellAuth 同步返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// DigisellerOutboundAdapter pushes stock/price/status updates via Digiseller / GGSel Partner API.
type DigisellerOutboundAdapter struct {
	HTTPClient   *http.Client
	AllowPrivate bool
	NowFn        func() time.Time
}

func (a *DigisellerOutboundAdapter) Kind() string { return "digiseller" }

func (a *DigisellerOutboundAdapter) CanSyncOutbound(cfg *db.ChannelConfig, cfgMap map[string]any) bool {
	if cfg == nil || strings.TrimSpace(cfg.APIKey) == "" {
		return false
	}
	return parseSellerIDFromMap(cfgMap) > 0
}

func (a *DigisellerOutboundAdapter) SyncProduct(ctx context.Context, cfg *db.ChannelConfig, cfgMap map[string]any, item OutboundSyncPayload) error {
	if cfg == nil {
		return fmt.Errorf("channel config is nil")
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" || secretbox.IsEncrypted(apiKey) {
		return fmt.Errorf("Digiseller 缺少有效 api_key")
	}
	sellerID := parseSellerIDFromMap(cfgMap)
	if sellerID <= 0 {
		return fmt.Errorf("Digiseller 缺少有效 seller_id")
	}

	baseURL := firstConfigString(cfgMap, "outbound_api_base", "api_base", "base_url")
	if baseURL == "" {
		baseURL = DefaultDigisellerAPIBase
	}
	baseURL = strings.TrimRight(baseURL, "/")

	allowPriv := a.AllowPrivate || a.HTTPClient != nil
	validatedBase, err := security.ValidateURL(ctx, baseURL, security.SSRFOptions{
		AllowPrivate: allowPriv,
		ResolveDNS:   a.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("Digiseller 出站 BaseURL 校验失败: %w", err)
	}

	client := a.HTTPClient
	if client == nil {
		client = security.NewSafeHTTPClient(15*time.Second, a.AllowPrivate)
	}
	digi := &DigisellerClient{
		BaseURL:    validatedBase,
		HTTPClient: client,
		NowFn:      a.NowFn,
	}
	token, err := digi.Authenticate(ctx, sellerID, apiKey)
	if err != nil {
		return fmt.Errorf("%s", security.Redact(err.Error(), apiKey, cfg.Secret))
	}

	pathTmpl := extractNestedOutboundString(cfgMap, "path", "outbound_path")
	if pathTmpl == "" {
		pathTmpl = "/product/edit/fixed"
	}
	expandedPath := expandOutboundPlaceholders(pathTmpl, strconv.FormatInt(sellerID, 10), item, true)
	rawTarget := strings.TrimRight(validatedBase, "/") + "/" + strings.TrimLeft(expandedPath, "/")

	parsedURL, err := url.Parse(rawTarget)
	if err != nil {
		return fmt.Errorf("解析 Digiseller 目标 URL 失败: %w", err)
	}
	q := parsedURL.Query()
	q.Set("token", token)
	parsedURL.RawQuery = q.Encode()

	validatedTarget, err := security.ValidateURL(ctx, parsedURL.String(), security.SSRFOptions{
		AllowPrivate: allowPriv,
		ResolveDNS:   a.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("Digiseller 出站 URL 校验失败: %w", err)
	}

	var idGoods any = item.ExternalItemID
	if parsedID, convErr := strconv.ParseInt(strings.TrimSpace(item.ExternalItemID), 10, 64); convErr == nil && parsedID > 0 {
		idGoods = parsedID
	}

	bodyPayload := map[string]any{
		"id_goods":     idGoods,
		"price":        item.PriceChannel,
		"currency":     item.Currency,
		"enabled":      item.Status == "online",
		"status":       item.Status,
		"in_stock":     item.InStock,
		"stock":        item.Stock,
		"sku_code":     item.SKUCode,
		"product_id":   item.ProductID,
		"price_cny":    item.PriceCNY,
		"reason":       item.Reason,
	}
	rawBody, err := json.Marshal(bodyPayload)
	if err != nil {
		return fmt.Errorf("marshal digiseller outbound payload: %w", err)
	}

	method := strings.ToUpper(extractNestedOutboundString(cfgMap, "method", "outbound_method"))
	if method == "" {
		method = http.MethodPost
	}

	req, err := http.NewRequestWithContext(ctx, method, validatedTarget, bytes.NewReader(rawBody))
	if err != nil {
		return fmt.Errorf("build digiseller outbound request: %s", security.Redact(err.Error(), apiKey, token, cfg.Secret))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Digiseller 同步请求失败: %s", security.Redact(err.Error(), apiKey, token, cfg.Secret))
	}
	defer resp.Body.Close()

	respRaw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOutboundRespBytes))
	if readErr != nil && resp.StatusCode < 400 {
		slog.Warn("read digiseller outbound response warning", "channel", cfg.Code, "error", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := security.Redact(strings.TrimSpace(string(respRaw)), apiKey, token, cfg.Secret)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		if snippet != "" {
			return fmt.Errorf("Digiseller 同步返回 HTTP %d: %s", resp.StatusCode, snippet)
		}
		return fmt.Errorf("Digiseller 同步返回 HTTP %d", resp.StatusCode)
	}

	var apiResp map[string]any
	if len(respRaw) > 0 && unmarshalWithNumber(respRaw, &apiResp) == nil && apiResp != nil {
		if rvRaw, hasRetval := apiResp["retval"]; hasRetval && rvRaw != nil {
			if rv, ok := anyToInt(rvRaw); ok && rv != 0 {
				desc := security.Redact(firstChannelStr(anyToIDString(apiResp["retdesc"]), anyToIDString(apiResp["desc"])), apiKey, token, cfg.Secret)
				return fmt.Errorf("Digiseller 同步被拒 (retval=%d): %s", rv, desc)
			}
		}
	}
	return nil
}

// WebhookOutboundAdapter pushes signed product snapshots to private storefronts / custom faka webhooks.
type WebhookOutboundAdapter struct {
	HTTPClient   *http.Client
	AllowPrivate bool
}

func (a *WebhookOutboundAdapter) Kind() string { return "inbound" }

func (a *WebhookOutboundAdapter) CanSyncOutbound(cfg *db.ChannelConfig, cfgMap map[string]any) bool {
	if cfg == nil {
		return false
	}
	return extractWebhookOutboundURL(cfgMap) != ""
}

func (a *WebhookOutboundAdapter) SyncProduct(ctx context.Context, cfg *db.ChannelConfig, cfgMap map[string]any, item OutboundSyncPayload) error {
	if cfg == nil {
		return fmt.Errorf("channel config is nil")
	}
	secret := strings.TrimSpace(cfg.Secret)
	apiKey := strings.TrimSpace(cfg.APIKey)
	if secretbox.IsEncrypted(secret) || secretbox.IsEncrypted(apiKey) {
		return fmt.Errorf("渠道凭据尚未解密")
	}

	rawURL := extractWebhookOutboundURL(cfgMap)
	if rawURL == "" {
		return fmt.Errorf("未配置出站 Webhook URL")
	}
	rawURL = expandOutboundPlaceholders(rawURL, "", item, true)

	allowPriv := a.AllowPrivate || a.HTTPClient != nil
	validatedURL, err := security.ValidateURL(ctx, rawURL, security.SSRFOptions{
		AllowPrivate: allowPriv,
		ResolveDNS:   a.HTTPClient == nil,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		return fmt.Errorf("出站 Webhook URL 校验失败: %s", security.Redact(err.Error(), apiKey, secret))
	}

	rawBody, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("marshal outbound webhook payload: %w", err)
	}

	method := strings.ToUpper(extractNestedOutboundString(cfgMap, "method", "outbound_method"))
	if method == "" {
		method = http.MethodPost
	}

	req, err := http.NewRequestWithContext(ctx, method, validatedURL, bytes.NewReader(rawBody))
	if err != nil {
		return fmt.Errorf("build outbound webhook request: %s", security.Redact(err.Error(), apiKey, secret))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if sig := SignWebhookHMACSHA256(rawBody, secret); sig != "" {
		req.Header.Set("X-Webhook-Signature", sig)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	client := a.HTTPClient
	if client == nil {
		client = security.NewSafeHTTPClient(15*time.Second, a.AllowPrivate)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("出站 Webhook 请求失败: %s", security.Redact(err.Error(), apiKey, secret))
	}
	defer resp.Body.Close()

	respRaw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOutboundRespBytes))
	if readErr != nil && resp.StatusCode < 400 {
		slog.Warn("read outbound webhook response warning", "channel", cfg.Code, "error", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := security.Redact(strings.TrimSpace(string(respRaw)), apiKey, secret)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		if snippet != "" {
			return fmt.Errorf("出站 Webhook 返回 HTTP %d: %s", resp.StatusCode, snippet)
		}
		return fmt.Errorf("出站 Webhook 返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// --------------------------------------------------------------------------- Target Resolution & Payload Computation

type outboundTarget struct {
	ExternalItemID    string
	ExternalVariantID string
	Currency          string
	FX                float64
}

func resolveChannelOutboundTargets(cfgMap map[string]any, product *db.Product) []outboundTarget {
	if product == nil || cfgMap == nil {
		return nil
	}
	prodIDStr := strconv.FormatInt(product.ID, 10)
	skuCode := strings.TrimSpace(product.SKUCode)

	var targets []outboundTarget
	seen := make(map[string]struct{})
	addTarget := func(t outboundTarget) {
		t.ExternalItemID = strings.TrimSpace(t.ExternalItemID)
		t.ExternalVariantID = strings.TrimSpace(t.ExternalVariantID)
		t.Currency = strings.TrimSpace(t.Currency)
		if t.ExternalItemID == "" {
			return
		}
		k := t.ExternalItemID + "|" + t.ExternalVariantID
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		targets = append(targets, t)
	}

	if rawOutMap, ok := cfgMap["outbound_map"]; ok && rawOutMap != nil {
		switch m := rawOutMap.(type) {
		case map[string]any:
			for _, lookupKey := range []string{skuCode, prodIDStr} {
				if lookupKey == "" {
					continue
				}
				if val, exists := m[lookupKey]; exists {
					for _, t := range parseOutboundTargetEntries(val) {
						addTarget(t)
					}
				}
			}
		case []any:
			for _, rawItem := range m {
				obj, ok := rawItem.(map[string]any)
				if !ok {
					continue
				}
				matchID := anyToIDString(obj["product_id"])
				matchSKU := strings.TrimSpace(anyToIDString(obj["sku_code"]))
				if matchSKU == "" {
					matchSKU = strings.TrimSpace(anyToIDString(obj["sku"]))
				}
				if (matchSKU != "" && matchSKU == skuCode) || (matchID != "" && matchID == prodIDStr) {
					for _, t := range parseOutboundTargetEntries(obj) {
						addTarget(t)
					}
				}
			}
		}
	}

	// Fallback: invert product_map (external_key -> local_sku_code_or_id) when outbound_map had no entries.
	if len(targets) == 0 {
		if pm, ok := cfgMap["product_map"].(map[string]any); ok && len(pm) > 0 {
			keys := make([]string, 0, len(pm))
			for k := range pm {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, extKey := range keys {
				localRef := strings.TrimSpace(anyToIDString(pm[extKey]))
				if localRef == "" {
					continue
				}
				if (skuCode != "" && localRef == skuCode) || localRef == prodIDStr {
					addTarget(outboundTarget{
						ExternalItemID: extKey,
					})
				}
			}
		}
	}

	return targets
}

func parseOutboundTargetEntries(raw any) []outboundTarget {
	switch v := raw.(type) {
	case nil:
		return nil
	case string, json.Number, int, int64, float64:
		s := anyToIDString(v)
		if s == "" {
			return nil
		}
		return []outboundTarget{{ExternalItemID: s}}
	case []any:
		var out []outboundTarget
		for _, elem := range v {
			out = append(out, parseOutboundTargetEntries(elem)...)
		}
		return out
	case map[string]any:
		extItemID := firstChannelStr(
			anyToIDString(v["external_item_id"]),
			anyToIDString(v["item_id"]),
			anyToIDString(v["product_id"]),
			anyToIDString(v["id_goods"]),
			anyToIDString(v["id"]),
		)
		extVarID := firstChannelStr(
			anyToIDString(v["external_variant_id"]),
			anyToIDString(v["variant_id"]),
		)
		if extItemID == "" && extVarID != "" {
			extItemID = extVarID
			extVarID = ""
		}
		if extItemID == "" {
			return nil
		}
		return []outboundTarget{{
			ExternalItemID:    extItemID,
			ExternalVariantID: extVarID,
			Currency:          strings.ToUpper(anyToIDString(v["currency"])),
			FX:                anyToFloat64(v["fx"]),
		}}
	default:
		return nil
	}
}

func computeOutboundSyncPayload(
	ctx context.Context,
	store *db.Store,
	cfg *db.ChannelConfig,
	cfgMap map[string]any,
	product *db.Product,
	target outboundTarget,
	reason string,
	now time.Time,
	dbFXRate float64,
	precomputedLocalAvail *int,
) (OutboundSyncPayload, error) {
	var localAvail int
	if precomputedLocalAvail != nil {
		localAvail = *precomputedLocalAvail
	} else {
		nowStr := db.FormatUTCTime(now)
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM inventory_items
			WHERE product_id = ? AND status = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond,
			product.ID, nowStr,
		).Scan(&localAvail); err != nil {
			return OutboundSyncPayload{}, fmt.Errorf("count available inventory for product %d: %w", product.ID, err)
		}
	}

	var (
		stock   *int
		inStock bool
	)
	mode := strings.ToLower(strings.TrimSpace(product.DeliveryMode))
	switch mode {
	case "", "stock":
		s := localAvail
		stock = &s
		inStock = localAvail > 0
	case "supplier":
		upStock := 0
		if product.UpstreamStock != nil && *product.UpstreamStock > 0 {
			upStock = *product.UpstreamStock
		}
		if localAvail > 0 {
			inStock = true
			if product.UpstreamStock != nil {
				s := localAvail + upStock
				stock = &s
			} else {
				s := localAvail
				stock = &s
			}
		} else if product.UpstreamStock != nil {
			s := upStock
			stock = &s
			inStock = *product.UpstreamStock > 0 && product.OOSStreak == 0
		} else {
			stock = nil
			inStock = product.Active && product.ArchivedAt == nil && product.OOSStreak == 0
		}
	default: // "text" | "webhook"
		stock = nil
		inStock = product.Active && product.ArchivedAt == nil
	}

	status := "offline"
	if product.Active && product.ArchivedAt == nil && inStock {
		status = "online"
	}

	currency := strings.ToUpper(strings.TrimSpace(target.Currency))
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(anyToIDString(cfgMap["currency"])))
	}
	if currency == "" {
		switch strings.ToLower(strings.TrimSpace(cfg.Kind)) {
		case "sellauth", "digiseller":
			currency = "USD"
		default:
			currency = "CNY"
		}
	}

	fx := target.FX
	if fx <= 0 {
		fx = anyToFloat64(cfgMap["fx"])
	}
	if fx <= 0 && strings.EqualFold(currency, "USD") {
		if dbFXRate > 0 {
			fx = dbFXRate
		} else {
			fx = DefaultOutboundFXUSD
		}
	}

	priceChannel := math.Round(product.DefaultPriceCNY*100) / 100
	if !strings.EqualFold(currency, "CNY") && fx > 0 {
		priceChannel = math.Round((product.DefaultPriceCNY/fx)*100) / 100
	}

	return OutboundSyncPayload{
		ProductID:         product.ID,
		SKUCode:           product.SKUCode,
		ProductName:       product.Name,
		ExternalItemID:    target.ExternalItemID,
		ExternalVariantID: target.ExternalVariantID,
		PriceCNY:          math.Round(product.DefaultPriceCNY*100) / 100,
		PriceChannel:      priceChannel,
		Currency:          currency,
		Stock:             stock,
		InStock:           inStock,
		Status:            status,
		Reason:            reason,
	}, nil
}

// --------------------------------------------------------------------------- Orchestration, Persistence & Alerts

type loadedChannelForSync struct {
	cfg        *db.ChannelConfig
	cfgMap     map[string]any
	decryptErr error
}

// SyncProductsToChannels synchronously pushes stock/price/status updates for productIDs
// (or all non-archived products when productIDs is empty) to all enabled outbound channels.
// Each channel runs independently so a failure in one channel never prevents others from syncing.
func SyncProductsToChannels(
	ctx context.Context,
	store *db.Store,
	notifySvc *notify.Service,
	productIDs []int64,
	reason string,
	opts ...OutboundSyncOptions,
) (*OutboundSyncReport, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := db.EnsureP2Migrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure p2 migrations: %w", err)
	}

	opt := mergeOutboundSyncOptions(opts)
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "manual"
	}

	products, err := loadProductsForOutboundSync(ctx, store, productIDs)
	if err != nil {
		return nil, err
	}

	channels, err := loadChannelsForOutboundSync(ctx, store, opt.ChannelIDs)
	if err != nil {
		return nil, err
	}

	report := &OutboundSyncReport{
		Reason:   cleanReason,
		Channels: make([]ChannelSyncSummary, 0, len(channels)),
	}
	if len(channels) == 0 || len(products) == 0 {
		for _, ch := range channels {
			summary := ChannelSyncSummary{
				ChannelID:   ch.cfg.ID,
				ChannelCode: ch.cfg.Code,
				Kind:        ch.cfg.Kind,
				Status:      "skipped",
			}
			if ch.decryptErr != nil {
				summary.Status = "error"
				summary.LastError = ch.decryptErr.Error()
			}
			report.Channels = append(report.Channels, summary)
			report.Skipped++
		}
		return report, nil
	}

	dbFXRate := DefaultOutboundFXUSD
	if rawFX, found, fxErr := store.GetSetting(ctx, "fx_rate_usd_cny", ""); fxErr != nil {
		slog.Warn("outbound sync load fx_rate_usd_cny failed", "error", fxErr)
	} else if found {
		if parsedFX, convErr := strconv.ParseFloat(strings.TrimSpace(rawFX), 64); convErr == nil && parsedFX > 0 {
			dbFXRate = parsedFX
		}
	}

	defaultAdapters := buildDefaultOutboundAdapters(opt)
	now := opt.now()
	localAvailByProduct := loadLocalAvailByProduct(ctx, store, products, now)

	summaries := make([]ChannelSyncSummary, len(channels))
	workerCount := min(len(channels), maxConcurrentChannelSync)
	jobCh := make(chan int, len(channels))
	for idx := range channels {
		jobCh <- idx
	}
	close(jobCh)

	var wg sync.WaitGroup
	for w := 0; w < workerCount; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobCh {
				ch := channels[idx]
				chCtx, chCancel := context.WithTimeout(ctx, perChannelSyncTimeout)
				summaries[idx] = syncSingleChannel(
					chCtx, store, notifySvc, ch, products, localAvailByProduct,
					cleanReason, now, dbFXRate, opt, defaultAdapters,
				)
				chCancel()
			}
		}()
	}
	wg.Wait()

	for _, summary := range summaries {
		report.Synced += summary.SyncedCount
		report.Failed += summary.FailedCount
		report.Skipped += summary.SkippedCount
		report.Channels = append(report.Channels, summary)
	}

	return report, nil
}

func loadLocalAvailByProduct(ctx context.Context, store *db.Store, products []db.Product, now time.Time) map[int64]int {
	out := make(map[int64]int, len(products))
	if store == nil || len(products) == 0 {
		return out
	}
	nowStr := db.FormatUTCTime(now)
	placeholders := make([]string, 0, len(products))
	args := make([]any, 0, len(products)+1)
	args = append(args, nowStr)
	for _, p := range products {
		if p.ID <= 0 {
			continue
		}
		out[p.ID] = 0
		placeholders = append(placeholders, "?")
		args = append(args, p.ID)
	}
	if len(placeholders) == 0 {
		return out
	}
	rows, err := store.Reader().QueryContext(ctx, `
		SELECT product_id, COUNT(*)
		FROM inventory_items
		WHERE status = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond+`
		  AND product_id IN (`+strings.Join(placeholders, ",")+`)
		GROUP BY product_id
	`, args...)
	if err != nil {
		slog.Warn("preload available inventory counts failed", "error", err)
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var pid int64
		var cnt int
		if rows.Scan(&pid, &cnt) == nil {
			out[pid] = cnt
		}
	}
	if rErr := rows.Err(); rErr != nil {
		slog.Warn("iterate preloaded available inventory counts failed", "error", rErr)
	}
	return out
}

func syncSingleChannel(
	ctx context.Context,
	store *db.Store,
	notifySvc *notify.Service,
	ch loadedChannelForSync,
	products []db.Product,
	localAvailByProduct map[int64]int,
	cleanReason string,
	now time.Time,
	dbFXRate float64,
	opt OutboundSyncOptions,
	defaultAdapters map[string]ChannelOutboundAdapter,
) ChannelSyncSummary {
	chStart := time.Now()
	cfg := ch.cfg
	summary := ChannelSyncSummary{
		ChannelID:   cfg.ID,
		ChannelCode: cfg.Code,
		Kind:        cfg.Kind,
		Status:      "skipped",
	}

	if !cfg.Enabled {
		summary.DurationMs = time.Since(chStart).Milliseconds()
		summary.SkippedCount = 1
		return summary
	}

	if ch.decryptErr != nil {
		errMsg := security.Redact(ch.decryptErr.Error(), cfg.APIKey, cfg.Secret)
		summary.Status = "error"
		summary.FailedCount = 1
		summary.LastError = errMsg
		summary.DurationMs = time.Since(chStart).Milliseconds()

		recordChannelSyncLog(ctx, store, cfg, nil, "", "", cleanReason, "error", errMsg, summary.DurationMs)
		updateChannelSyncStatus(ctx, store, cfg.ID, now, "error", errMsg)
		notifyChannelSyncFailure(ctx, notifySvc, cfg, errMsg)
		return summary
	}

	kindKey := strings.ToLower(strings.TrimSpace(cfg.Kind))
	adapter := opt.Adapters[kindKey]
	if adapter == nil {
		adapter = defaultAdapters[kindKey]
	}
	if adapter == nil || !adapter.CanSyncOutbound(cfg, ch.cfgMap) {
		summary.DurationMs = time.Since(chStart).Milliseconds()
		return summary
	}

	type syncWorkItem struct {
		product *db.Product
		target  outboundTarget
	}
	var work []syncWorkItem
	for i := range products {
		p := &products[i]
		targets := resolveChannelOutboundTargets(ch.cfgMap, p)
		if len(targets) == 0 {
			summary.SkippedCount++
			continue
		}
		for _, t := range targets {
			work = append(work, syncWorkItem{product: p, target: t})
		}
	}

	if len(work) == 0 {
		summary.DurationMs = time.Since(chStart).Milliseconds()
		return summary
	}

	var errMsgs []string
	for _, itemWork := range work {
		if ctx.Err() != nil {
			errMsg := security.Redact(ctx.Err().Error(), cfg.APIKey, cfg.Secret)
			summary.FailedCount++
			errMsgs = append(errMsgs, errMsg)
			pid := itemWork.product.ID
			recordChannelSyncLog(ctx, store, cfg, &pid, itemWork.product.SKUCode, itemWork.target.ExternalItemID, cleanReason, "error", errMsg, 0)
			continue
		}

		itemStart := time.Now()
		var preAvail *int
		if localAvailByProduct != nil {
			if cnt, ok := localAvailByProduct[itemWork.product.ID]; ok {
				c := cnt
				preAvail = &c
			}
		}
		payload, compErr := computeOutboundSyncPayload(ctx, store, cfg, ch.cfgMap, itemWork.product, itemWork.target, cleanReason, now, dbFXRate, preAvail)
		pid := itemWork.product.ID
		if compErr != nil {
			dur := time.Since(itemStart).Milliseconds()
			errMsg := security.Redact(compErr.Error(), cfg.APIKey, cfg.Secret)
			summary.FailedCount++
			errMsgs = append(errMsgs, errMsg)
			slog.Warn("outbound sync payload computation failed",
				"channel", cfg.Code,
				"product_id", pid,
				"sku_code", itemWork.product.SKUCode,
				"reason", cleanReason,
				"duration_ms", dur,
				"error", errMsg,
			)
			recordChannelSyncLog(ctx, store, cfg, &pid, itemWork.product.SKUCode, itemWork.target.ExternalItemID, cleanReason, "error", errMsg, dur)
			continue
		}

		syncErr := adapter.SyncProduct(ctx, cfg, ch.cfgMap, payload)
		dur := time.Since(itemStart).Milliseconds()
		if syncErr != nil {
			errMsg := security.Redact(syncErr.Error(), cfg.APIKey, cfg.Secret)
			summary.FailedCount++
			errMsgs = append(errMsgs, errMsg)
			slog.Warn("outbound channel sync failed",
				"channel", cfg.Code,
				"kind", cfg.Kind,
				"product_id", pid,
				"sku_code", payload.SKUCode,
				"external_item_id", payload.ExternalItemID,
				"reason", cleanReason,
				"duration_ms", dur,
				"error", errMsg,
			)
			recordChannelSyncLog(ctx, store, cfg, &pid, payload.SKUCode, payload.ExternalItemID, cleanReason, "error", errMsg, dur)
			continue
		}

		summary.SyncedCount++
		detail := fmt.Sprintf("status=%s price=%.2f %s in_stock=%t", payload.Status, payload.PriceChannel, payload.Currency, payload.InStock)
		if payload.Stock != nil {
			detail += fmt.Sprintf(" stock=%d", *payload.Stock)
		}
		slog.Info("outbound channel sync succeeded",
			"channel", cfg.Code,
			"kind", cfg.Kind,
			"product_id", pid,
			"sku_code", payload.SKUCode,
			"external_item_id", payload.ExternalItemID,
			"reason", cleanReason,
			"status", payload.Status,
			"duration_ms", dur,
		)
		recordChannelSyncLog(ctx, store, cfg, &pid, payload.SKUCode, payload.ExternalItemID, cleanReason, "ok", detail, dur)
	}

	summary.DurationMs = time.Since(chStart).Milliseconds()
	switch {
	case summary.FailedCount == 0 && summary.SyncedCount > 0:
		summary.Status = "ok"
		summary.LastError = ""
		if notifySvc != nil && notifySvc.AlertGuard() != nil {
			notifySvc.AlertGuard().Reset("channel_sync:" + cfg.Code)
		}
	case summary.FailedCount > 0 && summary.SyncedCount > 0:
		summary.Status = "partial"
		summary.LastError = joinCompactErrors(errMsgs)
	case summary.FailedCount > 0:
		summary.Status = "error"
		summary.LastError = joinCompactErrors(errMsgs)
	default:
		summary.Status = "skipped"
	}

	updateChannelSyncStatus(ctx, store, cfg.ID, now, summary.Status, summary.LastError)
	if summary.FailedCount > 0 {
		notifyChannelSyncFailure(ctx, notifySvc, cfg, summary.LastError)
	}
	return summary
}

// TriggerAsyncProductSync dispatches SyncProductsToChannels in a bounded background goroutine
// with a 30-second timeout so callers (Watchdog, Fulfillment, Inventory API) never block.
func TriggerAsyncProductSync(
	store *db.Store,
	notifySvc *notify.Service,
	productIDs []int64,
	reason string,
	opts ...OutboundSyncOptions,
) {
	if store == nil || store.DB == nil {
		return
	}
	var idsCopy []int64
	if len(productIDs) > 0 {
		idsCopy = append([]int64(nil), productIDs...)
	}
	optsCopy := append([]OutboundSyncOptions(nil), opts...)

	outboundSyncWg.Add(1)
	go func() {
		defer outboundSyncWg.Done()

		ctx, cancel := context.WithTimeout(context.Background(), outboundSyncTimeout)
		defer cancel()

		select {
		case outboundSyncSem <- struct{}{}:
			defer func() { <-outboundSyncSem }()
		case <-ctx.Done():
			slog.Warn("outbound async sync dropped waiting for worker slot", "reason", reason, "error", ctx.Err())
			return
		}

		if _, err := SyncProductsToChannels(ctx, store, notifySvc, idsCopy, reason, optsCopy...); err != nil {
			slog.Warn("outbound async sync failed", "reason", reason, "error", err)
		}
	}()
}

// FlushOutboundSync waits for all in-flight TriggerAsyncProductSync goroutines to finish.
func FlushOutboundSync() {
	outboundSyncWg.Wait()
}

// ListChannelSyncLogs queries recent outbound sync logs, optionally filtered by channelID.
func ListChannelSyncLogs(ctx context.Context, store *db.Store, channelID int64, limit int) ([]db.ChannelSyncLog, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if err := db.EnsureP2Migrations(ctx, store.DB); err != nil {
		return nil, fmt.Errorf("ensure p2 migrations: %w", err)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}

	var (
		rows *sql.Rows
		err  error
	)
	if channelID > 0 {
		rows, err = store.Reader().QueryContext(ctx, `
			SELECT id, channel_id, channel_code, product_id, sku_code, external_item_id, reason, status, detail, duration_ms, created_at
			FROM channel_sync_logs
			WHERE channel_id = ?
			ORDER BY id DESC
			LIMIT ?
		`, channelID, limit)
	} else {
		rows, err = store.Reader().QueryContext(ctx, `
			SELECT id, channel_id, channel_code, product_id, sku_code, external_item_id, reason, status, detail, duration_ms, created_at
			FROM channel_sync_logs
			ORDER BY id DESC
			LIMIT ?
		`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("query channel_sync_logs: %w", err)
	}
	defer rows.Close()

	out := make([]db.ChannelSyncLog, 0, limit)
	for rows.Next() {
		var (
			item      db.ChannelSyncLog
			prodID    sql.NullInt64
			createdAt sql.NullString
		)
		if scanErr := rows.Scan(
			&item.ID, &item.ChannelID, &item.ChannelCode, &prodID,
			&item.SKUCode, &item.ExternalItemID, &item.Reason, &item.Status,
			&item.Detail, &item.DurationMs, &createdAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan channel_sync_log: %w", scanErr)
		}
		if prodID.Valid {
			v := prodID.Int64
			item.ProductID = &v
		}
		if parsed, pErr := db.ParseNullUTCTime(createdAt); pErr == nil && parsed != nil {
			item.CreatedAt = *parsed
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate channel_sync_logs: %w", err)
	}
	return out, nil
}

// --------------------------------------------------------------------------- Internal DB & Alert Helpers

func buildDefaultOutboundAdapters(opt OutboundSyncOptions) map[string]ChannelOutboundAdapter {
	return map[string]ChannelOutboundAdapter{
		"sellauth": &SellAuthOutboundAdapter{
			HTTPClient:   opt.HTTPClient,
			AllowPrivate: opt.AllowPrivate,
		},
		"digiseller": &DigisellerOutboundAdapter{
			HTTPClient:   opt.HTTPClient,
			AllowPrivate: opt.AllowPrivate,
			NowFn:        opt.NowFn,
		},
		"inbound": &WebhookOutboundAdapter{
			HTTPClient:   opt.HTTPClient,
			AllowPrivate: opt.AllowPrivate,
		},
	}
}

func loadProductsForOutboundSync(ctx context.Context, store *db.Store, productIDs []int64) ([]db.Product, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if len(productIDs) == 0 {
		rows, err = store.Reader().QueryContext(ctx, `
			SELECT id, sku_code, name, default_price_cny, COALESCE(delivery_mode, 'stock'), active,
			       upstream_stock, COALESCE(oos_streak, 0), archived_at
			FROM products
			WHERE archived_at IS NULL
			ORDER BY id ASC
		`)
	} else {
		seen := make(map[int64]struct{}, len(productIDs))
		placeholders := make([]string, 0, len(productIDs))
		args := make([]any, 0, len(productIDs))
		for _, pid := range productIDs {
			if pid <= 0 {
				continue
			}
			if _, ok := seen[pid]; ok {
				continue
			}
			seen[pid] = struct{}{}
			placeholders = append(placeholders, "?")
			args = append(args, pid)
		}
		if len(args) == 0 {
			return nil, nil
		}
		query := `
			SELECT id, sku_code, name, default_price_cny, COALESCE(delivery_mode, 'stock'), active,
			       upstream_stock, COALESCE(oos_streak, 0), archived_at
			FROM products
			WHERE id IN (` + strings.Join(placeholders, ",") + `)
			ORDER BY id ASC
		`
		rows, err = store.Reader().QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, fmt.Errorf("query products for outbound sync: %w", err)
	}
	defer rows.Close()

	var out []db.Product
	for rows.Next() {
		var (
			p          db.Product
			upStock    sql.NullInt64
			archivedAt sql.NullString
		)
		if scanErr := rows.Scan(
			&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &p.DeliveryMode, &p.Active,
			&upStock, &p.OOSStreak, &archivedAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan product for outbound sync: %w", scanErr)
		}
		if upStock.Valid {
			v := int(upStock.Int64)
			p.UpstreamStock = &v
		}
		if parsed, pErr := db.ParseNullUTCTime(archivedAt); pErr == nil {
			p.ArchivedAt = parsed
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate products for outbound sync: %w", err)
	}
	return out, nil
}

func loadChannelsForOutboundSync(ctx context.Context, store *db.Store, channelIDs []int64) ([]loadedChannelForSync, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if len(channelIDs) == 0 {
		rows, err = store.Reader().QueryContext(ctx, `
			SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny
			FROM channel_configs
			WHERE enabled = 1
			ORDER BY id ASC
		`)
	} else {
		seen := make(map[int64]struct{}, len(channelIDs))
		placeholders := make([]string, 0, len(channelIDs))
		args := make([]any, 0, len(channelIDs))
		for _, cid := range channelIDs {
			if cid <= 0 {
				continue
			}
			if _, ok := seen[cid]; ok {
				continue
			}
			seen[cid] = struct{}{}
			placeholders = append(placeholders, "?")
			args = append(args, cid)
		}
		if len(args) == 0 {
			return nil, nil
		}
		query := `
			SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny
			FROM channel_configs
			WHERE id IN (` + strings.Join(placeholders, ",") + `)
			ORDER BY id ASC
		`
		rows, err = store.Reader().QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, fmt.Errorf("query channel_configs for outbound sync: %w", err)
	}
	defer rows.Close()

	var out []loadedChannelForSync
	for rows.Next() {
		var (
			cfg    db.ChannelConfig
			feeCap sql.NullFloat64
		)
		if scanErr := rows.Scan(
			&cfg.ID, &cfg.Code, &cfg.Name, &cfg.Kind, &cfg.Enabled,
			&cfg.Secret, &cfg.APIKey, &cfg.ConfigJSON, &cfg.FeeRate, &feeCap,
		); scanErr != nil {
			return nil, fmt.Errorf("scan channel_config for outbound sync: %w", scanErr)
		}
		if feeCap.Valid {
			v := feeCap.Float64
			cfg.FeeCapCNY = &v
		}

		var decErr error
		if cfg.Secret != "" {
			plainSecret, openErr := store.OpenSecret(cfg.Secret)
			if openErr != nil {
				decErr = fmt.Errorf("decrypt channel %q secret: %w", cfg.Code, openErr)
				cfg.Secret = ""
			} else {
				cfg.Secret = plainSecret
			}
		}
		if cfg.APIKey != "" {
			plainKey, openErr := store.OpenSecret(cfg.APIKey)
			if openErr != nil {
				if decErr == nil {
					decErr = fmt.Errorf("decrypt channel %q api_key: %w", cfg.Code, openErr)
				}
				cfg.APIKey = ""
			} else {
				cfg.APIKey = plainKey
			}
		}

		out = append(out, loadedChannelForSync{
			cfg:        &cfg,
			cfgMap:     parseConfigJSON(cfg.ConfigJSON),
			decryptErr: decErr,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate channel_configs for outbound sync: %w", err)
	}
	return out, nil
}

func recordChannelSyncLog(
	ctx context.Context,
	store *db.Store,
	cfg *db.ChannelConfig,
	productID *int64,
	skuCode string,
	externalItemID string,
	reason string,
	status string,
	detail string,
	durationMs int64,
) {
	if store == nil || store.DB == nil || cfg == nil {
		return
	}
	wCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	safeDetail := security.Redact(detail, cfg.APIKey, cfg.Secret)
	if len(safeDetail) > 1000 {
		safeDetail = safeDetail[:1000]
	}
	if _, err := store.DB.ExecContext(wCtx, `
		INSERT INTO channel_sync_logs (
			channel_id, channel_code, product_id, sku_code, external_item_id,
			reason, status, detail, duration_ms, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, cfg.ID, cfg.Code, productID, skuCode, externalItemID, reason, status, safeDetail, durationMs, db.FormatUTCTime(db.NowUTC())); err != nil {
		slog.Warn("persist channel_sync_logs failed", "channel", cfg.Code, "error", err)
	}
}

func updateChannelSyncStatus(ctx context.Context, store *db.Store, channelID int64, syncedAt time.Time, status, lastErr string) {
	if store == nil || store.DB == nil || channelID <= 0 {
		return
	}
	wCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if len(lastErr) > 1000 {
		lastErr = lastErr[:1000]
	}
	nowStr := db.FormatUTCTime(syncedAt)
	if _, err := store.DB.ExecContext(wCtx, `
		UPDATE channel_configs
		SET last_sync_at = ?, last_sync_status = ?, last_sync_error = ?, updated_at = ?
		WHERE id = ?
	`, nowStr, status, lastErr, nowStr, channelID); err != nil {
		slog.Warn("update channel_configs sync status failed", "channel_id", channelID, "error", err)
	}
}

func notifyChannelSyncFailure(ctx context.Context, notifySvc *notify.Service, cfg *db.ChannelConfig, errMsg string) {
	if notifySvc == nil || cfg == nil {
		return
	}
	guardKey := "channel_sync:" + cfg.Code
	if guard := notifySvc.AlertGuard(); guard != nil && !guard.ShouldSend(guardKey) {
		return
	}
	safeErr := security.Redact(errMsg, cfg.APIKey, cfg.Secret)
	title := fmt.Sprintf("⚠️ 多渠道出站同步异常：%s", cfg.Name)
	md := fmt.Sprintf(
		"**⚠️ 多渠道库存/价格出站同步失败**\n"+
			"> 渠道：`%s` (%s)\n"+
			"> 失败原因：%s\n"+
			"> 说明：其他渠道及闲鱼主流程不受影响，请检查渠道凭据或网络配置。",
		cfg.Code, cfg.Kind, safeErr,
	)
	nCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	ok, detail := notifySvc.Send(nCtx, "watchdog_alert", title, md, false)
	if !ok && !strings.Contains(detail, "未配置") && !strings.Contains(detail, "未勾选") {
		slog.Warn("send channel sync failure alert failed", "channel", cfg.Code, "detail", detail)
	}
}

// --------------------------------------------------------------------------- Config Parsing Helpers

func firstConfigString(cfgMap map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(anyToIDString(cfgMap[k])); s != "" {
			return s
		}
	}
	return ""
}

func extractNestedOutboundString(cfgMap map[string]any, nestedKey string, topKeys ...string) string {
	if ob, ok := cfgMap["outbound"].(map[string]any); ok {
		if s := strings.TrimSpace(anyToIDString(ob[nestedKey])); s != "" {
			return s
		}
	}
	return firstConfigString(cfgMap, topKeys...)
}

func extractWebhookOutboundURL(cfgMap map[string]any) string {
	if s := strings.TrimSpace(anyToIDString(cfgMap["outbound_webhook_url"])); s != "" {
		return s
	}
	return extractNestedOutboundString(cfgMap, "url", "outbound_url")
}

func expandOutboundPlaceholders(tmpl, shopID string, item OutboundSyncPayload, pathEscape bool) string {
	esc := func(v string) string {
		if pathEscape {
			return url.PathEscape(v)
		}
		return v
	}
	replacer := strings.NewReplacer(
		"{shop_id}", esc(shopID),
		"{seller_id}", esc(shopID),
		"{external_item_id}", esc(item.ExternalItemID),
		"{external_variant_id}", esc(item.ExternalVariantID),
		"{product_id}", strconv.FormatInt(item.ProductID, 10),
		"{sku_code}", esc(item.SKUCode),
	)
	return replacer.Replace(tmpl)
}

func parseSellerIDFromMap(cfgMap map[string]any) int64 {
	rawSID, ok := cfgMap["seller_id"]
	if !ok {
		return 0
	}
	sid, err := strconv.ParseInt(anyToIDString(rawSID), 10, 64)
	if err != nil || sid <= 0 {
		return 0
	}
	return sid
}

func anyToInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
		if f, err := x.Float64(); err == nil {
			return int(f), true
		}
		return 0, false
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func joinCompactErrors(errs []string) string {
	if len(errs) == 0 {
		return ""
	}
	if len(errs) == 1 {
		return errs[0]
	}
	return strings.Join(errs[:min(len(errs), 3)], "; ")
}
