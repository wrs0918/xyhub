package channels

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

type inboundPayload struct {
	OrderNo   string  `json:"order_no"`
	OrderID   string  `json:"order_id"`
	TradeNo   string  `json:"trade_no"`
	SKU       string  `json:"sku"`
	SKUCode   string  `json:"sku_code"`
	ProductID any     `json:"product_id"`
	AmountCNY float64 `json:"amount_cny"`
	Amount    float64 `json:"amount"`
	BuyerID   string  `json:"buyer_id"`
	Email     string  `json:"email"`
}

// HandleInboundWebhook authenticates a generic storefront webhook (ACG-Faka / custom)
// via Bearer token or HMAC-SHA256 signature against channel_configs, then fulfills idempotently.
func HandleInboundWebhook(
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
		return nil, fmt.Errorf("缺少渠道编码 channelCode")
	}
	cfg, err := loadChannelConfig(ctx, store, code, "inbound")
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, fmt.Errorf("渠道 %s 未启用", cfg.Code)
	}

	if !verifyInboundAuth(headers, rawBody, cfg) {
		return nil, fmt.Errorf("入站 Webhook 鉴权失败")
	}

	var payload inboundPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return nil, fmt.Errorf("入站 Webhook 请求体解析失败: %w", err)
	}
	extOrder := strings.TrimSpace(payload.OrderNo)
	if extOrder == "" {
		extOrder = strings.TrimSpace(payload.OrderID)
	}
	if extOrder == "" {
		extOrder = strings.TrimSpace(payload.TradeNo)
	}
	if extOrder == "" {
		return nil, fmt.Errorf("入站 Webhook 缺少 order_no")
	}

	cfgMap := parseConfigJSON(cfg.ConfigJSON)
	var keys []string
	if s := strings.TrimSpace(payload.SKUCode); s != "" {
		keys = append(keys, s)
	}
	if s := strings.TrimSpace(payload.SKU); s != "" {
		keys = append(keys, s)
	}
	if p := anyToIDString(payload.ProductID); p != "" {
		keys = append(keys, p)
	}
	product, err := resolveMappedProduct(ctx, store, cfgMap, keys...)
	if err != nil {
		return nil, fmt.Errorf("入站 Webhook 商品映射失败: %w", err)
	}

	amount := payload.AmountCNY
	if amount <= 0 {
		amount = payload.Amount
	}
	if amount <= 0 {
		amount = product.DefaultPriceCNY
	}
	buyer := strings.TrimSpace(payload.BuyerID)
	if buyer == "" {
		buyer = strings.TrimSpace(payload.Email)
	}

	return fulfillChannelOrder(ctx, store, fulfillSvc, channelOrderParams{
		Channel:   cfg.Code,
		OrderNo:   cfg.Code + "-" + extOrder,
		Product:   product,
		BuyerID:   buyer,
		BuyerNick: buyer,
		AmountCNY: amount,
	})
}

func verifyInboundAuth(headers http.Header, rawBody []byte, cfg *db.ChannelConfig) bool {
	// 1. Check HMAC-SHA256 if signature header is provided
	for _, hName := range []string{"X-Signature", "X-Hub-Signature-256", "X-Webhook-Signature"} {
		if sig := strings.TrimSpace(headers.Get(hName)); sig != "" {
			return VerifyHMACSHA256(rawBody, sig, cfg.Secret)
		}
	}
	// 2. Check Bearer token against secret or api_key
	authHeader := strings.TrimSpace(headers.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		token := strings.TrimSpace(authHeader[7:])
		if cfg.Secret != "" && subtle.ConstantTimeCompare([]byte(token), []byte(cfg.Secret)) == 1 {
			return true
		}
		if cfg.APIKey != "" && subtle.ConstantTimeCompare([]byte(token), []byte(cfg.APIKey)) == 1 {
			return true
		}
	}
	return false
}

// --------------------------------------------------------------------------- Shared channel helpers

type channelOrderParams struct {
	Channel   string
	OrderNo   string
	Product   *db.Product
	BuyerID   string
	BuyerNick string
	AmountCNY float64
}

func fulfillChannelOrder(
	ctx context.Context,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	p channelOrderParams,
) (*ChannelDeliveryResult, error) {
	accountID, err := ensureChannelAccount(ctx, store, p.Channel)
	if err != nil {
		return nil, err
	}
	orderID, alreadyExisted, err := ensureIdempotentOrder(ctx, store, accountID, p)
	if err != nil {
		return nil, err
	}

	rec, err := fulfillSvc.Fulfill(ctx, orderID, fulfillment.FulfillOptions{
		BypassSwitches:       true,
		SkipPlatformDelivery: true,
	})
	if err != nil {
		return nil, err
	}
	return &ChannelDeliveryResult{
		OK:               true,
		Channel:          p.Channel,
		OrderID:          orderID,
		OrderNo:          p.OrderNo,
		ProductID:        p.Product.ID,
		DeliveredContent: rec.DeliveredContent,
		Idempotent:       alreadyExisted,
		AmountCNY:        p.AmountCNY,
	}, nil
}

func ensureChannelAccount(ctx context.Context, store *db.Store, channel string) (int64, error) {
	accKey := "channel:" + strings.ToLower(strings.TrimSpace(channel))
	var id int64
	err := store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return 0, fmt.Errorf("query channel account: %w", err)
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (
			account_id, nickname, cookie, seller_type, enabled, ws_connected, status,
			cookie_status, last_error, auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
			created_at, updated_at
		) VALUES (?, ?, '', 'channel', 1, 0, 'online', 'valid', '', 0, 1, 0, 0, 0, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET updated_at = excluded.updated_at
	`, accKey, "Channel "+channel, nowStr, nowStr)
	if err != nil {
		return 0, fmt.Errorf("create channel account: %w", err)
	}
	if err := store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&id); err == nil {
		return id, nil
	}
	id, _ = res.LastInsertId()
	return id, nil
}

func ensureIdempotentOrder(ctx context.Context, store *db.Store, accountID int64, p channelOrderParams) (int64, bool, error) {
	var existingID int64
	err := store.DB.QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ?`, p.OrderNo).Scan(&existingID)
	if err == nil {
		return existingID, true, nil
	}
	if err != sql.ErrNoRows {
		return 0, false, fmt.Errorf("lookup order: %w", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (
			account_id, order_no, product_id, item_id, item_title, item_image, buyer_id, buyer_nick, conversation_id,
			amount, quantity, status, source, channel, is_history, paid_at, order_created_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, '', ?, ?, '', ?, 1, 'paid', 'live', ?, 0, ?, ?, ?, ?)
	`, accountID, p.OrderNo, p.Product.ID, p.Product.SKUCode, p.Product.Name, p.BuyerID, p.BuyerNick,
		p.AmountCNY, p.Channel, nowStr, nowStr, nowStr, nowStr)
	if err != nil {
		// Handle concurrent insert race gracefully.
		if qErr := store.DB.QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ?`, p.OrderNo).Scan(&existingID); qErr == nil {
			return existingID, true, nil
		}
		return 0, false, fmt.Errorf("insert channel order: %w", err)
	}
	oid, _ := res.LastInsertId()
	return oid, false, nil
}

func loadChannelConfig(ctx context.Context, store *db.Store, code, fallbackKind string) (*db.ChannelConfig, error) {
	var cfg db.ChannelConfig
	var feeCap sql.NullFloat64
	err := store.DB.QueryRowContext(ctx, `
		SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny
		FROM channel_configs
		WHERE code = ?
	`, code).Scan(&cfg.ID, &cfg.Code, &cfg.Name, &cfg.Kind, &cfg.Enabled, &cfg.Secret, &cfg.APIKey, &cfg.ConfigJSON, &cfg.FeeRate, &feeCap)
	if err == sql.ErrNoRows && fallbackKind != "" {
		err = store.DB.QueryRowContext(ctx, `
			SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny
			FROM channel_configs
			WHERE kind = ?
			LIMIT 1
		`, fallbackKind).Scan(&cfg.ID, &cfg.Code, &cfg.Name, &cfg.Kind, &cfg.Enabled, &cfg.Secret, &cfg.APIKey, &cfg.ConfigJSON, &cfg.FeeRate, &feeCap)
	}
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("未找到渠道配置: %s", code)
	}
	if err != nil {
		return nil, fmt.Errorf("load channel config: %w", err)
	}
	if feeCap.Valid {
		v := feeCap.Float64
		cfg.FeeCapCNY = &v
	}
	return &cfg, nil
}

func parseConfigJSON(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func resolveMappedProduct(ctx context.Context, store *db.Store, cfgMap map[string]any, externalKeys ...string) (*db.Product, error) {
	var candidates []string
	if pm, ok := cfgMap["product_map"].(map[string]any); ok {
		for _, k := range externalKeys {
			if mapped, exists := pm[k]; exists {
				if s := anyToIDString(mapped); s != "" {
					candidates = append(candidates, s)
				}
			}
		}
	}
	candidates = append(candidates, externalKeys...)

	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		var p db.Product
		err := store.DB.QueryRowContext(ctx, `
			SELECT id, sku_code, name, default_price_cny, delivery_mode, active
			FROM products WHERE sku_code = ?
		`, c).Scan(&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &p.DeliveryMode, &p.Active)
		if err == nil {
			return &p, nil
		}
		if idNum, convErr := strconv.ParseInt(c, 10, 64); convErr == nil && idNum > 0 {
			err = store.DB.QueryRowContext(ctx, `
				SELECT id, sku_code, name, default_price_cny, delivery_mode, active
				FROM products WHERE id = ?
			`, idNum).Scan(&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &p.DeliveryMode, &p.Active)
			if err == nil {
				return &p, nil
			}
		}
	}
	return nil, fmt.Errorf("未找到匹配的本地商品 (keys=%v)", externalKeys)
}
