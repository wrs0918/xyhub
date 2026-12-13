package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Standardized order_operation_logs event_type constants (SKILL.md B4).
const (
	OrderEventSynced            = "ORDER_SYNCED"
	OrderEventSKUMatched        = "SKU_MATCHED"
	OrderEventIdempotencyClaim  = "IDEMPOTENCY_CLAIMED"
	OrderEventStockLocked       = "STOCK_LOCKED"
	OrderEventSupplierPurchased = "SUPPLIER_PURCHASED"
	OrderEventIMMsgSent         = "IM_MSG_SENT"
	OrderEventPlatformShipped   = "PLATFORM_SHIPPED"
	OrderEventStockCommitted    = "STOCK_COMMITTED"
	OrderEventStockRolledBack   = "STOCK_ROLLED_BACK"
	OrderEventFulfillFailed     = "FULFILL_FAILED"
	OrderEventManualRetry       = "MANUAL_RETRY"
	OrderEventNudgeSent         = "NUDGE_SENT"
	OrderEventAutoRated         = "AUTO_RATED"
	OrderEventRefundAlert       = "REFUND_ALERT"
)

// OrderOperationLog mirrors a row in `order_operation_logs`.
type OrderOperationLog struct {
	ID            int64     `json:"id"`
	OrderID       int64     `json:"order_id"`
	OrderNo       string    `json:"order_no"`
	SKUKey        string    `json:"sku_key"`
	EventType     string    `json:"event_type"`
	Stage         string    `json:"stage"`          // sync | match | idempotency | stock | supplier | im | consign | post_sale
	Actor         string    `json:"actor"`          // system_ws | scheduler | admin | webhook | watchdog
	Status        string    `json:"status"`         // ok | warn | error
	ErrorCategory string    `json:"error_category"`
	ErrorCode     string    `json:"error_code"`
	DurationMs    int64     `json:"duration_ms"`
	Summary       string    `json:"summary"`
	MetadataJSON  string    `json:"metadata_json"`
	CreatedAt     time.Time `json:"created_at"`
	Secrets       []string  `json:"-"` // Optional caller-supplied secrets redacted before persistence
}

var (
	logPSKRe        = regexp.MustCompile(`psk_[A-Za-z0-9_\-]{6,}`)
	logXYTokenRe    = regexp.MustCompile(`xy_[A-Za-z0-9_\-]{12,}`)
	logThirdPartyRe = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_\-]{16,}|ghp_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9\-]{10,})`)
	logBearerRe     = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{8,}`)
	logCookieKVRe   = regexp.MustCompile(`(?i)\b(cookie2|_m_h5_tk|_m_h5_tk_enc|unb|sgcookie|_tb_token_)=([^;\s"']+)`)
	logSecretKVRe   = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|secret[_-]?key|app[_-]?secret|client[_-]?secret|webhook[_-]?secret|x-api-key|authorization)(\s*[:=]\s*["']?)([^"'\s&;,}{]{4,})(["']?)`)
	logSensitiveKey = regexp.MustCompile(`(?i)(api_key|apikey|secret|password|passwd|cookie|token|raw_card|raw_content|delivered_content|card_secret|content_cipher_or_text)`)
)

// MaskCardPreview returns a redacted preview of a card code / account secret
// (e.g. "X9K881920172P" -> "X9K****72P") so plaintext card deliverables never
// leak into operation logs.
func MaskCardPreview(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	runes := []rune(s)
	n := len(runes)
	switch {
	case n <= 4:
		return "****"
	case n <= 7:
		return string(runes[:1]) + "****" + string(runes[n-1:])
	default:
		return string(runes[:3]) + "****" + string(runes[n-3:])
	}
}

// RedactOrderLogText strips API keys, bearer tokens, Goofish session cookies,
// and optional caller-supplied secrets from log summaries or metadata strings.
func RedactOrderLogText(text string, secrets ...string) string {
	out := text
	for _, sec := range secrets {
		if len(sec) >= 4 {
			out = strings.ReplaceAll(out, sec, "***")
		}
	}
	out = logPSKRe.ReplaceAllString(out, "***")
	out = logXYTokenRe.ReplaceAllString(out, "***")
	out = logThirdPartyRe.ReplaceAllString(out, "***")
	out = logBearerRe.ReplaceAllString(out, "${1}***")
	out = logCookieKVRe.ReplaceAllString(out, "${1}=***")
	out = logSecretKVRe.ReplaceAllString(out, "${1}${2}***${4}")
	return out
}

func sanitizeMetadataJSON(raw string, secrets ...string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	redacted := RedactOrderLogText(trimmed, secrets...)
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(redacted))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		// Wrap non-JSON or malformed input safely without losing diagnostic text.
		b, mErr := json.Marshal(map[string]string{"note": redacted})
		if mErr != nil {
			return "{}"
		}
		return string(b)
	}
	sanitizeMetadataMap(parsed, secrets...)
	b, err := json.Marshal(parsed)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func sanitizeMetadataMap(m map[string]any, secrets ...string) {
	for k, v := range m {
		if logSensitiveKey.MatchString(k) {
			switch val := v.(type) {
			case string:
				m[k] = MaskCardPreview(val)
			default:
				m[k] = "***"
			}
			continue
		}
		switch val := v.(type) {
		case string:
			m[k] = RedactOrderLogText(val, secrets...)
		case map[string]any:
			sanitizeMetadataMap(val, secrets...)
		case []any:
			for i, elem := range val {
				if subMap, ok := elem.(map[string]any); ok {
					sanitizeMetadataMap(subMap, secrets...)
				} else if subStr, ok := elem.(string); ok {
					val[i] = RedactOrderLogText(subStr, secrets...)
				}
			}
		}
	}
}

// AppendOrderLog inserts a redacted per-order lifecycle event into `order_operation_logs`.
func (s *Store) AppendOrderLog(ctx context.Context, entry OrderOperationLog) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("store is nil")
	}
	if err := EnsureRefactorMigrations(ctx, s.DB); err != nil {
		return fmt.Errorf("ensure refactor migrations: %w", err)
	}

	orderNo := strings.TrimSpace(entry.OrderNo)
	if orderNo == "" && entry.OrderID > 0 {
		var lookedUp string
		if qErr := s.Reader().QueryRowContext(ctx, `SELECT order_no FROM orders WHERE id = ?`, entry.OrderID).Scan(&lookedUp); qErr == nil {
			orderNo = strings.TrimSpace(lookedUp)
		}
	}
	if orderNo == "" && entry.OrderID <= 0 {
		return fmt.Errorf("order_no or order_id is required for order_operation_logs")
	}

	skuKey := strings.TrimSpace(entry.SKUKey)
	if skuKey == "" {
		skuKey = "default"
	}
	eventType := strings.TrimSpace(entry.EventType)
	if eventType == "" {
		eventType = "UNKNOWN_EVENT"
	}
	stage := strings.TrimSpace(entry.Stage)
	if stage == "" {
		stage = "sync"
	}
	actor := strings.TrimSpace(entry.Actor)
	if actor == "" {
		actor = "system_ws"
	}
	status := strings.TrimSpace(entry.Status)
	if status == "" {
		status = "ok"
	}

	createdAt := entry.CreatedAt
	if createdAt.IsZero() {
		createdAt = NowUTC()
	}

	summary := RedactOrderLogText(strings.TrimSpace(entry.Summary), entry.Secrets...)
	if runes := []rune(summary); len(runes) > 2000 {
		summary = string(runes[:2000])
	}
	metaJSON := sanitizeMetadataJSON(entry.MetadataJSON, entry.Secrets...)
	dur := entry.DurationMs
	if dur < 0 {
		dur = 0
	}

	var resolvedOrderID sql.NullInt64
	if entry.OrderID > 0 {
		var exists int64
		if qErr := s.Reader().QueryRowContext(ctx, `SELECT id FROM orders WHERE id = ?`, entry.OrderID).Scan(&exists); qErr == nil && exists > 0 {
			resolvedOrderID = sql.NullInt64{Int64: exists, Valid: true}
		}
	}
	if !resolvedOrderID.Valid && orderNo != "" {
		var lookedUpID int64
		if qErr := s.Reader().QueryRowContext(ctx, `SELECT id FROM orders WHERE order_no = ? LIMIT 1`, orderNo).Scan(&lookedUpID); qErr == nil && lookedUpID > 0 {
			resolvedOrderID = sql.NullInt64{Int64: lookedUpID, Valid: true}
		}
	}

	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO order_operation_logs (
			order_id, order_no, sku_key, event_type, stage, actor, status,
			error_category, error_code, duration_ms, summary, metadata_json, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		resolvedOrderID,
		orderNo,
		skuKey,
		eventType,
		stage,
		actor,
		status,
		strings.TrimSpace(entry.ErrorCategory),
		strings.TrimSpace(entry.ErrorCode),
		dur,
		summary,
		metaJSON,
		FormatUTCTime(createdAt),
	)
	if err != nil {
		return fmt.Errorf("insert order_operation_logs: %w", err)
	}
	return nil
}

// ListOrderLogs returns chronological (`id ASC`) lifecycle logs for an order by orderID and/or orderNo.
func (s *Store) ListOrderLogs(ctx context.Context, orderID int64, orderNo string, limit int) ([]OrderOperationLog, error) {
	if s == nil || s.Reader() == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if s.DB != nil {
		if err := EnsureRefactorMigrations(ctx, s.DB); err != nil {
			return nil, fmt.Errorf("ensure refactor migrations: %w", err)
		}
	}

	trimmedNo := strings.TrimSpace(orderNo)
	if orderID <= 0 && trimmedNo == "" {
		return []OrderOperationLog{}, nil
	}
	if limit <= 0 {
		limit = 200
	} else if limit > 1000 {
		limit = 1000
	}

	const selectCols = `
		SELECT id, order_id, order_no, sku_key, event_type, stage, actor, status,
		       error_category, error_code, duration_ms, summary, metadata_json, created_at
		FROM order_operation_logs
	`

	var (
		query string
		args  []any
	)
	switch {
	case orderID > 0 && trimmedNo != "":
		query = selectCols + ` WHERE order_id = ? OR order_no = ? ORDER BY id ASC LIMIT ?`
		args = []any{orderID, trimmedNo, limit}
	case orderID > 0:
		query = selectCols + ` WHERE order_id = ? ORDER BY id ASC LIMIT ?`
		args = []any{orderID, limit}
	default:
		query = selectCols + ` WHERE order_no = ? ORDER BY id ASC LIMIT ?`
		args = []any{trimmedNo, limit}
	}

	rows, err := s.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query order_operation_logs: %w", err)
	}
	defer rows.Close()

	out := make([]OrderOperationLog, 0)
	for rows.Next() {
		var (
			item      OrderOperationLog
			oid       sql.NullInt64
			createdAt sql.NullString
		)
		if err := rows.Scan(
			&item.ID,
			&oid,
			&item.OrderNo,
			&item.SKUKey,
			&item.EventType,
			&item.Stage,
			&item.Actor,
			&item.Status,
			&item.ErrorCategory,
			&item.ErrorCode,
			&item.DurationMs,
			&item.Summary,
			&item.MetadataJSON,
			&createdAt,
		); err != nil {
			return nil, fmt.Errorf("scan order_operation_logs: %w", err)
		}
		if oid.Valid {
			item.OrderID = oid.Int64
		}
		if t, parseErr := ParseNullUTCTime(createdAt); parseErr == nil && t != nil {
			item.CreatedAt = *t
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate order_operation_logs: %w", err)
	}
	return out, nil
}
