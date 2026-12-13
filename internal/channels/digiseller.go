package channels

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/security"
)

const DefaultDigisellerAPIBase = "https://api.digiseller.com/api"

var sharedDigisellerHTTPClient = security.NewSafeHTTPClient(15*time.Second, false)

// DigisellerClient wraps the Digiseller / GGSel Partner API with a mockable HTTPClient.
type DigisellerClient struct {
	BaseURL    string
	HTTPClient *http.Client
	NowFn      func() time.Time
}

// DigisellerPurchase is the parsed response from /purchases/unique-code/{code}.
type DigisellerPurchase struct {
	Inv         string  `json:"inv"`
	IDGoods     string  `json:"id_goods"`
	Amount      float64 `json:"amount"`
	Currency    string  `json:"currency"`
	Email       string  `json:"email"`
	CntGoods    int     `json:"cnt_goods"`
	OptionsSpec string  `json:"options_spec,omitempty"`
	DatePay     string  `json:"date_pay"`
	UniqueKey   string  `json:"unique_code"`
}

func (c *DigisellerClient) baseURL() string {
	if c != nil && strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	}
	return DefaultDigisellerAPIBase
}

func (c *DigisellerClient) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return sharedDigisellerHTTPClient
}

func (c *DigisellerClient) now() time.Time {
	if c != nil && c.NowFn != nil {
		return c.NowFn()
	}
	return time.Now().UTC()
}

// Authenticate exchanges seller_id + api_key for a Digiseller API token:
// POST /apilogin with sign = SHA256(api_key + timestamp).
func (c *DigisellerClient) Authenticate(ctx context.Context, sellerID int64, apiKey string) (string, error) {
	apiKey = strings.TrimSpace(apiKey)
	if sellerID <= 0 || apiKey == "" {
		return "", fmt.Errorf("Digiseller 缺少 seller_id 或 api_key")
	}
	ts := c.now().Unix()
	sum := sha256.Sum256([]byte(apiKey + strconv.FormatInt(ts, 10)))
	sign := hex.EncodeToString(sum[:])

	body, err := json.Marshal(map[string]any{
		"seller_id": sellerID,
		"timestamp": ts,
		"sign":      sign,
	})
	if err != nil {
		return "", fmt.Errorf("marshal digiseller login payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/apilogin", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("Digiseller 登录请求失败: %s", security.Redact(err.Error(), apiKey))
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if readErr != nil {
		return "", fmt.Errorf("Digiseller 登录响应读取失败: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Digiseller 登录失败 (HTTP %d)", resp.StatusCode)
	}
	var parsed struct {
		Retval int    `json:"retval"`
		Desc   string `json:"desc"`
		Token  string `json:"token"`
	}
	if err := unmarshalWithNumber(raw, &parsed); err != nil {
		return "", fmt.Errorf("Digiseller 登录响应解析失败: %w", err)
	}
	if parsed.Retval != 0 || strings.TrimSpace(parsed.Token) == "" {
		return "", fmt.Errorf("Digiseller 登录被拒 (retval=%d): %s", parsed.Retval, security.Redact(parsed.Desc, apiKey))
	}
	return strings.TrimSpace(parsed.Token), nil
}

// VerifyUniqueCode calls GET /purchases/unique-code/{code}?token=... to verify a buyer's purchase.
func (c *DigisellerClient) VerifyUniqueCode(ctx context.Context, token, uniqueCode string) (*DigisellerPurchase, error) {
	code := strings.TrimSpace(uniqueCode)
	if code == "" {
		return nil, fmt.Errorf("缺少 uniquecode")
	}
	endpoint := fmt.Sprintf("%s/purchases/unique-code/%s?token=%s", c.baseURL(), url.PathEscape(code), url.QueryEscape(token))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("Digiseller 核销查询失败: %s", security.Redact(err.Error(), token))
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if readErr != nil {
		return nil, fmt.Errorf("Digiseller 核销响应读取失败: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Digiseller 核销查询失败 (HTTP %d)", resp.StatusCode)
	}

	var parsed struct {
		Retval   int              `json:"retval"`
		Retdesc  string           `json:"retdesc"`
		Inv      any              `json:"inv"`
		IDGoods  any              `json:"id_goods"`
		Amount   float64          `json:"amount"`
		Currency string           `json:"type_curr"`
		Email    string           `json:"email"`
		CntGoods any              `json:"cnt_goods"`
		DatePay  string           `json:"date_pay"`
		Options  []map[string]any `json:"options"`
	}
	if err := unmarshalWithNumber(raw, &parsed); err != nil {
		return nil, fmt.Errorf("Digiseller 核销响应解析失败: %w", err)
	}
	if parsed.Retval != 0 {
		return nil, fmt.Errorf("Digiseller 核销码无效 (retval=%d): %s", parsed.Retval, security.Redact(parsed.Retdesc, token))
	}
	var optParts []string
	for _, opt := range parsed.Options {
		val := firstChannelStr(anyToIDString(opt["value"]), anyToIDString(opt["user_data"]), anyToIDString(opt["text"]))
		if val == "" {
			continue
		}
		name := anyToIDString(opt["name"])
		if name != "" && !strings.Contains(val, name) {
			optParts = append(optParts, name+": "+val)
		} else {
			optParts = append(optParts, val)
		}
	}
	return &DigisellerPurchase{
		Inv:         anyToIDString(parsed.Inv),
		IDGoods:     anyToIDString(parsed.IDGoods),
		Amount:      parsed.Amount,
		Currency:    parsed.Currency,
		Email:       strings.TrimSpace(parsed.Email),
		CntGoods:    parseChannelQty(parsed.CntGoods),
		OptionsSpec: strings.Join(optParts, " / "),
		DatePay:     parsed.DatePay,
		UniqueKey:   code,
	}, nil
}

// HandleDigisellerRedeem verifies a GGSel / Digiseller uniquecode, maps id_goods to a local Product,
// creates/reuses an idempotent order ("digiseller-<inv>"), and fulfills under channel="ggsel".
func HandleDigisellerRedeem(
	ctx context.Context,
	store *db.Store,
	fulfillSvc *fulfillment.Service,
	client *DigisellerClient,
	channelCode string,
	uniqueCode string,
	idD string,
	invHint string,
) (*ChannelDeliveryResult, error) {
	if store == nil || fulfillSvc == nil {
		return nil, fmt.Errorf("store or fulfillment service is nil")
	}
	code := strings.TrimSpace(channelCode)
	if code == "" {
		code = "digiseller"
	}
	cfg, err := loadChannelConfig(ctx, store, code, "digiseller")
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, fmt.Errorf("渠道 %s 未启用", cfg.Code)
	}
	cfgMap := parseConfigJSON(cfg.ConfigJSON)

	var sellerID int64
	if rawSID, ok := cfgMap["seller_id"]; ok {
		parsedSID, sidErr := strconv.ParseInt(anyToIDString(rawSID), 10, 64)
		if sidErr == nil {
			sellerID = parsedSID
		}
	}
	if client == nil {
		client = &DigisellerClient{}
	}

	token, err := client.Authenticate(ctx, sellerID, cfg.APIKey)
	if err != nil {
		return nil, err
	}
	purchase, err := client.VerifyUniqueCode(ctx, token, uniqueCode)
	if err != nil {
		return nil, err
	}

	var lookupKeys []string
	if purchase.IDGoods != "" {
		lookupKeys = append(lookupKeys, purchase.IDGoods)
	}
	if strings.TrimSpace(idD) != "" {
		lookupKeys = append(lookupKeys, strings.TrimSpace(idD))
	}
	product, err := resolveChannelProduct(ctx, store, cfgMap, purchase.IDGoods, purchase.OptionsSpec, lookupKeys...)
	if err != nil {
		return nil, fmt.Errorf("Digiseller 商品映射失败: %w", err)
	}

	inv := purchase.Inv
	if inv == "" {
		inv = strings.TrimSpace(invHint)
	}
	if inv == "" {
		inv = strings.TrimSpace(uniqueCode)
	}
	orderNo := "digiseller-" + inv

	qty := purchase.CntGoods
	if qty < 1 {
		qty = 1
	}
	amountCNY := purchase.Amount
	if amountCNY <= 0 {
		amountCNY = product.DefaultPriceCNY * float64(qty)
	} else if strings.EqualFold(purchase.Currency, "USD") || strings.EqualFold(purchase.Currency, "WMZ") {
		fx := 7.1
		if f := anyToFloat64(cfgMap["fx"]); f > 0 {
			fx = f
		}
		amountCNY = amountCNY * fx
	}

	return fulfillChannelOrder(ctx, store, fulfillSvc, channelOrderParams{
		Channel:   "ggsel",
		OrderNo:   orderNo,
		Product:   product,
		ItemID:    firstChannelStr(purchase.IDGoods, strings.TrimSpace(idD), product.SKUCode),
		SKUSpec:   purchase.OptionsSpec,
		Quantity:  qty,
		BuyerID:   purchase.Email,
		BuyerNick: purchase.Email,
		AmountCNY: amountCNY,
	})
}
