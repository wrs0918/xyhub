package channels

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
)

const (
	redeemAlphabet     = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	redeemReviewWindow = 24 * time.Hour
)

var (
	ErrRateLimited    = errors.New("rate_limited")
	ErrCodeNotFound   = errors.New("code_not_found")
	ErrCodeRevoked    = errors.New("code_revoked")
	ErrCodeExpired    = errors.New("code_expired")
	ErrCodeUsedClosed = errors.New("code_already_redeemed")
)

// RedeemResult is returned by RedeemService.Redeem.
type RedeemResult struct {
	OK               bool      `json:"ok"`
	Code             string    `json:"code"`
	ProductID        int64     `json:"product_id"`
	OrderID          int64     `json:"order_id"`
	DeliveredContent string    `json:"delivered_content"`
	Reused           bool      `json:"reused"`
	RedeemedAt       time.Time `json:"redeemed_at"`
}

// RedeemService handles self-service redeem code generation and atomic redemption
// with sliding-window per-IP rate limiting and 24-hour idempotent re-view.
type RedeemService struct {
	Store       *db.Store
	FulfillSvc  *fulfillment.Service
	RateLimit   int           // max attempts per window per IP (default 10)
	RateWindow  time.Duration // sliding window duration (default 60s)
	NowFn       func() time.Time

	mu          sync.Mutex
	ipAttempts  map[string][]time.Time
}

// NewRedeemService creates a RedeemService with default 10 req / 60s IP rate limiting.
func NewRedeemService(store *db.Store, fulfillSvc *fulfillment.Service) *RedeemService {
	return &RedeemService{
		Store:      store,
		FulfillSvc: fulfillSvc,
		RateLimit:  10,
		RateWindow: 60 * time.Second,
		ipAttempts: make(map[string][]time.Time),
	}
}

func (r *RedeemService) now() time.Time {
	if r != nil && r.NowFn != nil {
		return r.NowFn()
	}
	return time.Now().UTC()
}

func (r *RedeemService) allowIP(ip string) bool {
	limit := r.RateLimit
	if limit <= 0 {
		limit = 10
	}
	window := r.RateWindow
	if window <= 0 {
		window = 60 * time.Second
	}
	key := strings.TrimSpace(ip)
	if key == "" {
		key = "unknown"
	}

	now := r.now()
	cutoff := now.Add(-window)

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ipAttempts) > 1024 {
		for k, times := range r.ipAttempts {
			if len(times) == 0 || !times[len(times)-1].After(cutoff) {
				delete(r.ipAttempts, k)
			}
		}
	}
	prev := r.ipAttempts[key]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		r.ipAttempts[key] = kept
		return false
	}
	kept = append(kept, now)
	r.ipAttempts[key] = kept
	return true
}

func generateOneRedeemCode() (string, error) {
	max := big.NewInt(int64(len(redeemAlphabet)))
	segment := func() (string, error) {
		buf := make([]byte, 4)
		for i := range buf {
			n, err := rand.Int(rand.Reader, max)
			if err != nil {
				return "", err
			}
			buf[i] = redeemAlphabet[n.Int64()]
		}
		return string(buf), nil
	}
	s1, err := segment()
	if err != nil {
		return "", err
	}
	s2, err := segment()
	if err != nil {
		return "", err
	}
	s3, err := segment()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("XY-%s-%s-%s", s1, s2, s3), nil
}

// GenerateRedeemCodes batch-generates cryptographically random XY-XXXX-XXXX-XXXX codes
// bound to productID and persists them in redeem_codes.
func GenerateRedeemCodes(
	ctx context.Context,
	store *db.Store,
	productID int64,
	count int,
	priceCNY float64,
	channel string,
	expiresAt *time.Time,
) (string, []string, error) {
	if store == nil || store.DB == nil {
		return "", nil, fmt.Errorf("store is nil")
	}
	if productID <= 0 {
		return "", nil, fmt.Errorf("无效的商品 ID")
	}
	if count <= 0 || count > 1000 {
		return "", nil, fmt.Errorf("批量生成数量需在 1-1000 之间")
	}
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "redeem"
	}

	batchID := "batch-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	nowStr := db.FormatUTCTime(db.NowUTC())
	expStr := db.FormatUTCTimePtr(expiresAt)

	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	codes := make([]string, 0, count)
	seen := make(map[string]bool, count)
	for len(codes) < count {
		code, err := generateOneRedeemCode()
		if err != nil {
			return "", nil, fmt.Errorf("generate random code: %w", err)
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		_, err = tx.ExecContext(ctx, `
			INSERT INTO redeem_codes (code, product_id, batch_id, channel, price_cny, status, expires_at, created_at)
			VALUES (?, ?, ?, ?, ?, 'unused', ?, ?)
		`, code, productID, batchID, ch, priceCNY, expStr, nowStr)
		if err != nil {
			return "", nil, fmt.Errorf("insert redeem code: %w", err)
		}
		codes = append(codes, code)
	}
	if err := tx.Commit(); err != nil {
		return "", nil, fmt.Errorf("commit redeem batch: %w", err)
	}
	return batchID, codes, nil
}

// Redeem validates and atomically claims a redeem code, triggers live fulfillment
// under channel="redeem", and allows idempotent re-viewing of delivered content
// within 24 hours without double-spending.
func (r *RedeemService) Redeem(ctx context.Context, rawCode, clientIP string) (*RedeemResult, error) {
	if r == nil || r.Store == nil || r.FulfillSvc == nil {
		return nil, fmt.Errorf("redeem service not initialized")
	}
	if !r.allowIP(clientIP) {
		return nil, fmt.Errorf("%w: 请求过于频繁，请稍后再试", ErrRateLimited)
	}

	code := strings.ToUpper(strings.TrimSpace(rawCode))
	if code == "" {
		return nil, fmt.Errorf("%w: 请输入兑换码", ErrCodeNotFound)
	}

	var (
		rc               db.RedeemCode
		orderID          sql.NullInt64
		redeemedAtRaw    sql.NullString
		expiresAtRaw     sql.NullString
	)
	err := r.Store.Reader().QueryRowContext(ctx, `
		SELECT id, code, product_id, channel, price_cny, status, order_id, delivered_content, redeemed_at, expires_at
		FROM redeem_codes WHERE code = ?
	`, code).Scan(
		&rc.ID, &rc.Code, &rc.ProductID, &rc.Channel, &rc.PriceCNY, &rc.Status,
		&orderID, &rc.DeliveredContent, &redeemedAtRaw, &expiresAtRaw,
	)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%w: 兑换码不存在", ErrCodeNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("query redeem code: %w", err)
	}
	if orderID.Valid {
		v := orderID.Int64
		rc.OrderID = &v
	}
	rc.RedeemedAt, _ = db.ParseNullUTCTime(redeemedAtRaw)
	rc.ExpiresAt, _ = db.ParseNullUTCTime(expiresAtRaw)

	now := r.now()
	switch rc.Status {
	case "revoked":
		return nil, fmt.Errorf("%w: 兑换码已作废", ErrCodeRevoked)
	case "redeemed":
		if rc.RedeemedAt != nil && now.Sub(*rc.RedeemedAt) <= redeemReviewWindow && strings.TrimSpace(rc.DeliveredContent) != "" {
			var oid int64
			if rc.OrderID != nil {
				oid = *rc.OrderID
			}
			return &RedeemResult{
				OK:               true,
				Code:             rc.Code,
				ProductID:        rc.ProductID,
				OrderID:          oid,
				DeliveredContent: rc.DeliveredContent,
				Reused:           true,
				RedeemedAt:       *rc.RedeemedAt,
			}, nil
		}
		return nil, fmt.Errorf("%w: 兑换码已核销且超过 24 小时回看期", ErrCodeUsedClosed)
	case "unused":
		if rc.ExpiresAt != nil && now.After(*rc.ExpiresAt) {
			return nil, fmt.Errorf("%w: 兑换码已过期", ErrCodeExpired)
		}
	default:
		return nil, fmt.Errorf("%w: 兑换码正在处理中，请稍后刷新", ErrCodeUsedClosed)
	}

	// Atomic SQLite claim: unused -> redeeming.
	nowStr := db.FormatUTCTime(now)
	res, err := r.Store.DB.ExecContext(ctx, `
		UPDATE redeem_codes
		SET status = 'redeeming', redeemed_ip = ?, redeemed_at = ?
		WHERE id = ? AND status = 'unused'
	`, strings.TrimSpace(clientIP), nowStr, rc.ID)
	if err != nil {
		return nil, fmt.Errorf("claim redeem code: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		// Another concurrent request won the race; re-check if it already finished for idempotent view.
		var curStatus, curContent string
		var curOrderID sql.NullInt64
		_ = r.Store.DB.QueryRowContext(ctx, `SELECT status, delivered_content, order_id FROM redeem_codes WHERE id = ?`, rc.ID).Scan(&curStatus, &curContent, &curOrderID)
		if curStatus == "redeemed" && strings.TrimSpace(curContent) != "" {
			return &RedeemResult{
				OK:               true,
				Code:             rc.Code,
				ProductID:        rc.ProductID,
				OrderID:          curOrderID.Int64,
				DeliveredContent: curContent,
				Reused:           true,
				RedeemedAt:       now,
			}, nil
		}
		return nil, fmt.Errorf("%w: 兑换码已被其他请求占用", ErrCodeUsedClosed)
	}

	// Load bound product.
	var product db.Product
	err = r.Store.DB.QueryRowContext(ctx, `
		SELECT id, sku_code, name, default_price_cny, delivery_mode, active
		FROM products WHERE id = ?
	`, rc.ProductID).Scan(&product.ID, &product.SKUCode, &product.Name, &product.DefaultPriceCNY, &product.DeliveryMode, &product.Active)
	if err != nil {
		_, _ = r.Store.DB.ExecContext(ctx, `UPDATE redeem_codes SET status = 'unused', redeemed_at = NULL WHERE id = ? AND status = 'redeeming'`, rc.ID)
		return nil, fmt.Errorf("关联商品不存在: %w", err)
	}

	amount := rc.PriceCNY
	if amount <= 0 {
		amount = product.DefaultPriceCNY
	}
	ch := strings.TrimSpace(rc.Channel)
	if ch == "" {
		ch = "redeem"
	}

	del, err := fulfillChannelOrder(ctx, r.Store, r.FulfillSvc, channelOrderParams{
		Channel:   ch,
		OrderNo:   "redeem-" + rc.Code,
		Product:   &product,
		BuyerID:   strings.TrimSpace(clientIP),
		BuyerNick: "redeem:" + rc.Code,
		AmountCNY: amount,
	})
	if err != nil {
		_, _ = r.Store.DB.ExecContext(ctx, `UPDATE redeem_codes SET status = 'unused', redeemed_at = NULL WHERE id = ? AND status = 'redeeming'`, rc.ID)
		return nil, err
	}

	_, err = r.Store.DB.ExecContext(ctx, `
		UPDATE redeem_codes
		SET status = 'redeemed', order_id = ?, delivered_content = ?, redeemed_at = ?
		WHERE id = ?
	`, del.OrderID, del.DeliveredContent, nowStr, rc.ID)
	if err != nil {
		return nil, fmt.Errorf("finalize redeem code: %w", err)
	}

	return &RedeemResult{
		OK:               true,
		Code:             rc.Code,
		ProductID:        rc.ProductID,
		OrderID:          del.OrderID,
		DeliveredContent: del.DeliveredContent,
		Reused:           false,
		RedeemedAt:       now,
	}, nil
}
