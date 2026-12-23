package channels

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

type inboundPayload struct {
	OrderNo   string  `json:"order_no"`
	OrderID   string  `json:"order_id"`
	TradeNo   string  `json:"trade_no"`
	SKU       string  `json:"sku"`
	SKUCode   string  `json:"sku_code"`
	SKUSpec   string  `json:"sku_spec"`
	Spec      string  `json:"spec"`
	Variant   string  `json:"variant"`
	ProductID any     `json:"product_id"`
	Quantity  any     `json:"quantity"`
	Qty       any     `json:"qty"`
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
	if err := unmarshalWithNumber(rawBody, &payload); err != nil {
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
	skuSpec := firstChannelStr(payload.SKUSpec, payload.Spec, payload.Variant)
	qty := parseChannelQty(payload.Quantity, payload.Qty)
	extItemID := anyToIDString(payload.ProductID)

	var keys []string
	if s := strings.TrimSpace(payload.SKUCode); s != "" {
		keys = append(keys, s)
	}
	if s := strings.TrimSpace(payload.SKU); s != "" {
		keys = append(keys, s)
	}
	if extItemID != "" {
		keys = append(keys, extItemID)
	}
	product, err := resolveChannelProduct(ctx, store, cfgMap, extItemID, skuSpec, keys...)
	if err != nil {
		return nil, fmt.Errorf("入站 Webhook 商品映射失败: %w", err)
	}

	amount := payload.AmountCNY
	if amount <= 0 {
		amount = payload.Amount
	}
	if amount <= 0 {
		amount = product.DefaultPriceCNY * float64(qty)
	}
	buyer := strings.TrimSpace(payload.BuyerID)
	if buyer == "" {
		buyer = strings.TrimSpace(payload.Email)
	}

	return fulfillChannelOrder(ctx, store, fulfillSvc, channelOrderParams{
		Channel:   cfg.Code,
		OrderNo:   cfg.Code + "-" + extOrder,
		Product:   product,
		ItemID:    firstChannelStr(extItemID, product.SKUCode),
		SKUSpec:   skuSpec,
		Quantity:  qty,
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
	ItemID    string
	SKUSpec   string
	Quantity  int
	BuyerID   string
	BuyerNick string
	AmountCNY float64
}

func isChannelSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func withChannelImmediateWriteConn(ctx context.Context, sqlDB *sql.DB, fn func(conn *sql.Conn) error) error {
	if sqlDB == nil {
		return fmt.Errorf("store db is nil")
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite write conn: %w", err)
	}
	defer func() {
		if cErr := conn.Close(); cErr != nil && !errors.Is(cErr, sql.ErrConnDone) {
			slog.Warn("close channel sqlite write conn failed", "err", cErr)
		}
	}()

	var beginErr error
	for attempt := 0; attempt < 8; attempt++ {
		if _, beginErr = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); beginErr == nil {
			break
		}
		if !isChannelSQLiteBusy(beginErr) || ctx.Err() != nil {
			return fmt.Errorf("begin immediate tx: %w", beginErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(10*(attempt+1)) * time.Millisecond):
		}
	}
	if beginErr != nil {
		return fmt.Errorf("begin immediate tx: %w", beginErr)
	}

	committed := false
	defer func() {
		if !committed {
			rbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, rbErr := conn.ExecContext(rbCtx, "ROLLBACK"); rbErr != nil &&
				!strings.Contains(strings.ToLower(rbErr.Error()), "no transaction is active") {
				slog.Warn("rollback channel immediate tx failed", "err", rbErr)
			}
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit immediate tx: %w", err)
	}
	committed = true
	return nil
}

func fulfillChannelOrder(
	ctx context.Context,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	p channelOrderParams,
) (*ChannelDeliveryResult, error) {
	startedAt := time.Now()
	p.OrderNo = strings.TrimSpace(p.OrderNo)
	if p.OrderNo == "" {
		return nil, fmt.Errorf("渠道订单缺少 order_no")
	}
	accountID, err := ensureChannelAccount(ctx, store, p.Channel)
	if err != nil {
		return nil, err
	}
	orderID, alreadyExisted, err := ensureIdempotentOrder(ctx, store, accountID, p)
	if err != nil {
		return nil, err
	}

	if !alreadyExisted {
		qty := p.Quantity
		if qty < 1 {
			qty = 1
		}
		itemID := strings.TrimSpace(p.ItemID)
		if itemID == "" && p.Product != nil {
			itemID = p.Product.SKUCode
		}
		skuKey := fulfillment.ResolveSKUKey(&db.Order{
			ID:      orderID,
			OrderNo: p.OrderNo,
			ItemID:  itemID,
			SKUSpec: strings.TrimSpace(p.SKUSpec),
		}, p.Product, p.SKUSpec)
		prodName := ""
		var prodID int64
		if p.Product != nil {
			prodName = p.Product.Name
			prodID = p.Product.ID
		}
		metaBytes, mErr := json.Marshal(map[string]any{
			"channel":    p.Channel,
			"product_id": prodID,
			"item_id":    itemID,
			"sku_spec":   strings.TrimSpace(p.SKUSpec),
			"quantity":   qty,
			"amount_cny": p.AmountCNY,
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		if logErr := store.AppendOrderLog(ctx, db.OrderOperationLog{
			OrderID:      orderID,
			OrderNo:      p.OrderNo,
			SKUKey:       skuKey,
			EventType:    db.OrderEventSynced,
			Stage:        "sync",
			Actor:        "webhook",
			Status:       "ok",
			DurationMs:   time.Since(startedAt).Milliseconds(),
			Summary:      fmt.Sprintf("渠道 [%s] 回调创建订单（商品：%s，数量：×%d，金额：¥%.2f）", p.Channel, prodName, qty, p.AmountCNY),
			MetadataJSON: metaStr,
		}); logErr != nil {
			slog.Warn("append channel ORDER_SYNCED log failed", "order_id", orderID, "order_no", p.OrderNo, "err", logErr)
		}
	}

	rec, err := fulfillSvc.Fulfill(ctx, orderID, fulfillment.FulfillOptions{
		BypassSwitches:       true,
		SkipPlatformDelivery: true,
		Actor:                "webhook",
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
	err := withChannelImmediateWriteConn(ctx, store.DB, func(conn *sql.Conn) error {
		qErr := conn.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&id)
		if qErr == nil {
			return nil
		}
		if !errors.Is(qErr, sql.ErrNoRows) {
			return fmt.Errorf("query channel account: %w", qErr)
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		res, insErr := conn.ExecContext(ctx, `
			INSERT INTO accounts (
				account_id, nickname, cookie, seller_type, enabled, ws_connected, status,
				cookie_status, last_error, auto_reply, auto_delivery, auto_polish, auto_rate, auto_relist,
				created_at, updated_at
			) VALUES (?, ?, '', 'channel', 1, 0, 'online', 'valid', '', 0, 1, 0, 0, 0, ?, ?)
			ON CONFLICT(account_id) DO NOTHING
		`, accKey, "Channel "+channel, nowStr, nowStr)
		if insErr != nil {
			return fmt.Errorf("create channel account: %w", insErr)
		}
		if affected, aErr := res.RowsAffected(); aErr == nil && affected > 0 {
			if lastID, idErr := res.LastInsertId(); idErr == nil && lastID > 0 {
				id = lastID
				return nil
			}
		}
		if sErr := conn.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ?`, accKey).Scan(&id); sErr != nil {
			return fmt.Errorf("fetch channel account id: %w", sErr)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func ensureIdempotentOrder(ctx context.Context, store *db.Store, accountID int64, p channelOrderParams) (int64, bool, error) {
	orderNo := strings.TrimSpace(p.OrderNo)
	if orderNo == "" {
		return 0, false, fmt.Errorf("order_no is empty")
	}

	qty := p.Quantity
	if qty < 1 {
		qty = 1
	}
	itemID := strings.TrimSpace(p.ItemID)
	if itemID == "" {
		itemID = p.Product.SKUCode
	}
	skuSpec := strings.TrimSpace(p.SKUSpec)

	var (
		orderID        int64
		alreadyExisted bool
	)
	err := withChannelImmediateWriteConn(ctx, store.DB, func(conn *sql.Conn) error {
		qErr := conn.QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ?`, orderNo).Scan(&orderID)
		if qErr == nil {
			alreadyExisted = true
			return nil
		}
		if !errors.Is(qErr, sql.ErrNoRows) {
			return fmt.Errorf("lookup order: %w", qErr)
		}

		nowStr := db.FormatUTCTime(db.NowUTC())
		res, insErr := conn.ExecContext(ctx, `
			INSERT INTO orders (
				account_id, order_no, product_id, item_id, item_title, item_image, sku_spec, buyer_id, buyer_nick, conversation_id,
				amount, quantity, status, source, channel, is_history, paid_at, order_created_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, '', ?, ?, ?, '', ?, ?, 'paid', 'live', ?, 0, ?, ?, ?, ?)
			ON CONFLICT(order_no) DO NOTHING
		`, accountID, orderNo, p.Product.ID, itemID, p.Product.Name, skuSpec, p.BuyerID, p.BuyerNick,
			p.AmountCNY, qty, p.Channel, nowStr, nowStr, nowStr, nowStr)
		if insErr != nil {
			return fmt.Errorf("insert channel order: %w", insErr)
		}
		affected, aErr := res.RowsAffected()
		if aErr != nil {
			return fmt.Errorf("check channel order rows affected: %w", aErr)
		}
		if affected > 0 {
			alreadyExisted = false
			if lastID, idErr := res.LastInsertId(); idErr == nil && lastID > 0 {
				orderID = lastID
				return nil
			}
		} else {
			alreadyExisted = true
		}
		if sErr := conn.QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ?`, orderNo).Scan(&orderID); sErr != nil {
			return fmt.Errorf("fetch channel order id: %w", sErr)
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return orderID, alreadyExisted, nil
}

func loadChannelConfig(ctx context.Context, store *db.Store, code, fallbackKind string) (*db.ChannelConfig, error) {
	var cfg db.ChannelConfig
	var feeCap sql.NullFloat64
	err := store.Reader().QueryRowContext(ctx, `
		SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny
		FROM channel_configs
		WHERE code = ?
	`, code).Scan(&cfg.ID, &cfg.Code, &cfg.Name, &cfg.Kind, &cfg.Enabled, &cfg.Secret, &cfg.APIKey, &cfg.ConfigJSON, &cfg.FeeRate, &feeCap)
	if errors.Is(err, sql.ErrNoRows) && fallbackKind != "" {
		err = store.Reader().QueryRowContext(ctx, `
			SELECT id, code, name, kind, enabled, secret, api_key, config_json, fee_rate, fee_cap_cny
			FROM channel_configs
			WHERE kind = ?
			LIMIT 1
		`, fallbackKind).Scan(&cfg.ID, &cfg.Code, &cfg.Name, &cfg.Kind, &cfg.Enabled, &cfg.Secret, &cfg.APIKey, &cfg.ConfigJSON, &cfg.FeeRate, &feeCap)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("未找到渠道配置: %s", code)
	}
	if err != nil {
		return nil, fmt.Errorf("load channel config: %w", err)
	}
	if feeCap.Valid {
		v := feeCap.Float64
		cfg.FeeCapCNY = &v
	}
	if cfg.Secret != "" {
		plainSecret, openErr := store.OpenSecret(cfg.Secret)
		if openErr != nil {
			return nil, fmt.Errorf("decrypt channel %q secret: %w", cfg.Code, openErr)
		}
		cfg.Secret = plainSecret
	}
	if cfg.APIKey != "" {
		plainKey, openErr := store.OpenSecret(cfg.APIKey)
		if openErr != nil {
			return nil, fmt.Errorf("decrypt channel %q api_key: %w", cfg.Code, openErr)
		}
		cfg.APIKey = plainKey
	}
	return &cfg, nil
}

func unmarshalWithNumber(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(dst)
}

func anyToFloat64(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}

func parseConfigJSON(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	if err := unmarshalWithNumber([]byte(raw), &out); err != nil {
		slog.Warn("parse channel config_json failed", "err", err)
	}
	return out
}

func firstChannelStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseChannelQty(vals ...any) int {
	for _, v := range vals {
		if v == nil {
			continue
		}
		switch x := v.(type) {
		case int:
			if x > 0 {
				return x
			}
		case int64:
			if x > 0 {
				return int(x)
			}
		case float64:
			if int(x) > 0 {
				return int(x)
			}
		case json.Number:
			if n, err := strconv.ParseInt(strings.TrimSpace(x.String()), 10, 64); err == nil && n > 0 {
				return int(n)
			}
			if f, err := x.Float64(); err == nil && int(f) > 0 {
				return int(f)
			}
		case string:
			cleaned := strings.TrimSpace(x)
			cleaned = strings.TrimLeft(cleaned, "xX×* ")
			if n, err := strconv.Atoi(strings.TrimSpace(cleaned)); err == nil && n > 0 {
				return n
			}
			if f, err := strconv.ParseFloat(strings.TrimSpace(cleaned), 64); err == nil && int(f) > 0 {
				return int(f)
			}
		}
	}
	return 1
}

func resolveChannelProduct(ctx context.Context, store *db.Store, cfgMap map[string]any, platformItemID, skuSpec string, externalKeys ...string) (*db.Product, error) {
	if strings.TrimSpace(skuSpec) != "" {
		if specPID := fulfillment.MatchSpecMapping(ctx, store, 0, platformItemID, skuSpec, ""); specPID != nil && *specPID > 0 {
			var p db.Product
			if err := store.Reader().QueryRowContext(ctx, `
				SELECT id, sku_code, name, default_price_cny, delivery_mode, active
				FROM products WHERE id = ?
			`, *specPID).Scan(&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &p.DeliveryMode, &p.Active); err == nil {
				return &p, nil
			}
		}
	}
	return resolveMappedProduct(ctx, store, cfgMap, externalKeys...)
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
		err := store.Reader().QueryRowContext(ctx, `
			SELECT id, sku_code, name, default_price_cny, delivery_mode, active
			FROM products WHERE sku_code = ?
		`, c).Scan(&p.ID, &p.SKUCode, &p.Name, &p.DefaultPriceCNY, &p.DeliveryMode, &p.Active)
		if err == nil {
			return &p, nil
		}
		if idNum, convErr := strconv.ParseInt(c, 10, 64); convErr == nil && idNum > 0 {
			err = store.Reader().QueryRowContext(ctx, `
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
