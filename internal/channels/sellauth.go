package channels

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

// ChannelDeliveryResult is returned synchronously by inbound multi-channel handlers.
type ChannelDeliveryResult struct {
	OK               bool    `json:"ok"`
	Channel          string  `json:"channel"`
	OrderID          int64   `json:"order_id"`
	OrderNo          string  `json:"order_no"`
	ProductID        int64   `json:"product_id"`
	DeliveredContent string  `json:"delivered_content"`
	Idempotent       bool    `json:"idempotent"`
	AmountCNY        float64 `json:"amount_cny"`
}

// VerifyHMACSHA256 verifies a hex-encoded HMAC-SHA256 signature (with optional "sha256=" prefix).
func VerifyHMACSHA256(body []byte, sigHeader, secret string) bool {
	secret = strings.TrimSpace(secret)
	sig := strings.TrimSpace(sigHeader)
	if secret == "" || sig == "" {
		return false
	}
	sig = strings.TrimPrefix(strings.ToLower(sig), "sha256=")
	sigBytes, err := hex.DecodeString(sig)
	if err != nil || len(sigBytes) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(sigBytes, expected)
}

type sellAuthPayload struct {
	ID            any     `json:"id"`
	InvoiceID     any     `json:"invoice_id"`
	ProductID     any     `json:"product_id"`
	VariantID     any     `json:"variant_id"`
	SKU           string  `json:"sku"`
	Email         string  `json:"email"`
	CustomerEmail string  `json:"customer_email"`
	Price         float64 `json:"price"`
	Amount        float64 `json:"amount"`
	Currency      string  `json:"currency"`
	Quantity      int     `json:"quantity"`
}

func anyToIDString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return strings.TrimSpace(x.String())
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// HandleSellAuthWebhook verifies SellAuth's HMAC-SHA256 signature, maps product/variant
// to a local Product, creates/reuses an idempotent order ("sellauth-<invoiceID>"),
// fulfills via fulfillment.Service, and returns the delivered text synchronously.
func HandleSellAuthWebhook(
	ctx context.Context,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	channelCode string,
	headers http.Header,
	rawBody []byte,
) (*ChannelDeliveryResult, error) {
	if store == nil || fulfillSvc == nil {
		return nil, fmt.Errorf("store or fulfillment service is nil")
	}
	code := strings.TrimSpace(channelCode)
	if code == "" {
		code = "sellauth"
	}
	cfg, err := loadChannelConfig(ctx, store, code, "sellauth")
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, fmt.Errorf("渠道 %s 未启用", cfg.Code)
	}

	cfgMap := parseConfigJSON(cfg.ConfigJSON)
	sigHeaderName := "X-SellAuth-Signature"
	if h, ok := cfgMap["signature_header"].(string); ok && strings.TrimSpace(h) != "" {
		sigHeaderName = strings.TrimSpace(h)
	}
	sigVal := headers.Get(sigHeaderName)
	if !VerifyHMACSHA256(rawBody, sigVal, cfg.Secret) {
		return nil, fmt.Errorf("SellAuth 签名校验失败")
	}

	var payload sellAuthPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return nil, fmt.Errorf("SellAuth 请求体解析失败: %w", err)
	}
	invoiceID := anyToIDString(payload.InvoiceID)
	if invoiceID == "" {
		invoiceID = anyToIDString(payload.ID)
	}
	if invoiceID == "" {
		return nil, fmt.Errorf("SellAuth 请求缺少 invoice_id")
	}

	var lookupKeys []string
	if v := anyToIDString(payload.VariantID); v != "" {
		lookupKeys = append(lookupKeys, v)
	}
	if p := anyToIDString(payload.ProductID); p != "" {
		lookupKeys = append(lookupKeys, p)
	}
	if s := strings.TrimSpace(payload.SKU); s != "" {
		lookupKeys = append(lookupKeys, s)
	}
	product, err := resolveMappedProduct(ctx, store, cfgMap, lookupKeys...)
	if err != nil {
		return nil, fmt.Errorf("SellAuth 商品映射失败: %w", err)
	}

	amount := payload.Amount
	if amount <= 0 {
		amount = payload.Price
	}
	if amount <= 0 {
		amount = product.DefaultPriceCNY
	}
	if strings.EqualFold(payload.Currency, "USD") {
		fx := 7.1
		if f, ok := cfgMap["fx"].(float64); ok && f > 0 {
			fx = f
		}
		amount = amount * fx
	}

	buyer := strings.TrimSpace(payload.Email)
	if buyer == "" {
		buyer = strings.TrimSpace(payload.CustomerEmail)
	}
	orderNo := "sellauth-" + invoiceID

	return fulfillChannelOrder(ctx, store, fulfillSvc, channelOrderParams{
		Channel:   "sellauth",
		OrderNo:   orderNo,
		Product:   product,
		BuyerID:   buyer,
		BuyerNick: buyer,
		AmountCNY: amount,
	})
}
