package fulfillment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

// CanonicalOrderNo normalizes an order_no across Xianyu and external sales channels,
// trimming whitespace, ensuring consistent non-Xianyu channel prefixing without
// double-prefixing, and returning "" for empty inputs.
func CanonicalOrderNo(channel, rawOrderNo string) string {
	raw := strings.TrimSpace(rawOrderNo)
	if raw == "" {
		return ""
	}
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" || ch == "xianyu" {
		return raw
	}
	lowerRaw := strings.ToLower(raw)
	if strings.HasPrefix(lowerRaw, ch+"-") {
		suffix := strings.TrimSpace(raw[len(ch)+1:])
		if suffix == "" {
			return ""
		}
		return ch + "-" + suffix
	}
	// Digiseller orders run under channel="ggsel" or "digiseller" with "digiseller-<inv>" prefix.
	if (ch == "ggsel" || ch == "digiseller") && strings.HasPrefix(lowerRaw, "digiseller-") {
		suffix := strings.TrimSpace(raw[len("digiseller-"):])
		if suffix == "" {
			return ""
		}
		return "digiseller-" + suffix
	}
	return ch + "-" + raw
}

func shortSHA256Hex(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])[:16]
}

// ResolveSKUKey derives the canonical SKU discriminator for composite (order_no, sku_key) idempotency:
//  1. product.SKUCode when non-empty
//  2. "spec:" + shortSHA256(item_id + ":" + lower(sku_spec)) when skuSpec (or order.SKUSpec) is non-empty
//  3. "default"
func ResolveSKUKey(order *db.Order, product *db.Product, skuSpec string) string {
	if product != nil {
		if code := strings.TrimSpace(product.SKUCode); code != "" {
			return code
		}
	}
	spec := strings.TrimSpace(skuSpec)
	if spec == "" && order != nil {
		spec = strings.TrimSpace(order.SKUSpec)
	}
	if spec != "" {
		itemID := ""
		if order != nil {
			itemID = strings.TrimSpace(order.ItemID)
		}
		return "spec:" + shortSHA256Hex(itemID+":"+strings.ToLower(spec))
	}
	return "default"
}

// ComposeIdempotencyKey constructs the canonical in-memory & ledger key (`order_no::sku_key`).
func ComposeIdempotencyKey(canonicalOrderNo, skuKey string) string {
	cleanSKU := strings.TrimSpace(skuKey)
	if cleanSKU == "" {
		cleanSKU = "default"
	}
	return strings.TrimSpace(canonicalOrderNo) + "::" + cleanSKU
}

// execCriticalCheckpoint executes a critical state-persistence write using a detached
// non-cancellable timeout context with bounded exponential retries so checkpoints
// (msg_sent=1, ship_confirmed=1, CommitStockBatch, fulfillment_slots) are NEVER silently lost.
func execCriticalCheckpoint(ctx context.Context, opName string, fn func(cpCtx context.Context) error) error {
	const maxAttempts = 4
	backoffs := [maxAttempts]time.Duration{0, 25 * time.Millisecond, 75 * time.Millisecond, 200 * time.Millisecond}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if backoffs[attempt] > 0 {
			time.Sleep(backoffs[attempt])
		}
		cpCtx, cancel := checkpointCtx(ctx)
		err := fn(cpCtx)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		slog.Warn("retrying critical fulfillment checkpoint",
			"op", opName,
			"attempt", attempt+1,
			"error", err,
		)
	}
	slog.Error("critical fulfillment checkpoint failed after retries",
		"op", opName,
		"error", lastErr,
	)
	return fmt.Errorf("checkpoint %s: %w", opName, lastErr)
}

func isNoActiveTxErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "no transaction is active") || strings.Contains(lower, "cannot rollback")
}

// withImmediateTx runs fn inside an explicit SQLite `BEGIN IMMEDIATE` write transaction
// on the serialized writer pool, rolling back automatically on error or panic.
func withImmediateTx(ctx context.Context, sqlDB *sql.DB, fn func(conn *sql.Conn) error) (retErr error) {
	if sqlDB == nil {
		return fmt.Errorf("sqlite writer db is nil")
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite writer conn: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && retErr == nil {
			retErr = fmt.Errorf("close sqlite writer conn: %w", closeErr)
		}
	}()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if _, rbErr := conn.ExecContext(rbCtx, "ROLLBACK"); rbErr != nil && !isNoActiveTxErr(rbErr) {
				slog.Warn("sqlite immediate tx rollback error", "error", rbErr)
			}
			cancel()
		}
	}()

	if err := fn(conn); err != nil {
		return err
	}

	commitCtx, cancel := checkpointCtx(ctx)
	defer cancel()
	if _, err := conn.ExecContext(commitCtx, "COMMIT"); err != nil {
		return fmt.Errorf("commit immediate transaction: %w", err)
	}
	committed = true
	return nil
}

func (s *Service) upsertFulfillmentSlot(ctx context.Context, slot db.FulfillmentSlot) error {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return fmt.Errorf("fulfillment store is nil")
	}
	orderNo := strings.TrimSpace(slot.OrderNo)
	if orderNo == "" || slot.FulfillmentID <= 0 {
		return fmt.Errorf("invalid fulfillment slot: order_no=%q fulfillment_id=%d", orderNo, slot.FulfillmentID)
	}
	skuKey := strings.TrimSpace(slot.SKUKey)
	if skuKey == "" {
		skuKey = "default"
	}
	slotIdx := slot.SlotIndex
	if slotIdx < 1 {
		slotIdx = 1
	}
	state := strings.TrimSpace(slot.State)
	if state == "" {
		state = "claimed"
	}

	return execCriticalCheckpoint(ctx, "upsert_fulfillment_slot", func(cpCtx context.Context) error {
		if err := db.EnsureP2Migrations(cpCtx, s.Store.DB); err != nil {
			return fmt.Errorf("ensure p2 migrations: %w", err)
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		_, err := s.Store.DB.ExecContext(cpCtx, `
			INSERT INTO fulfillment_slots (
				fulfillment_id, order_no, sku_key, slot_index, state,
				inventory_item_id, supplier_id, upstream_sku, upstream_order_id, content_cipher_or_text, cost_cny,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(order_no, sku_key, slot_index) DO UPDATE SET
				fulfillment_id = excluded.fulfillment_id,
				state = CASE
					WHEN fulfillment_slots.state = 'delivered' AND excluded.state = 'claimed' THEN 'delivered'
					ELSE excluded.state
				END,
				inventory_item_id = COALESCE(excluded.inventory_item_id, fulfillment_slots.inventory_item_id),
				supplier_id = COALESCE(excluded.supplier_id, fulfillment_slots.supplier_id),
				upstream_sku = CASE
					WHEN TRIM(excluded.upstream_sku) != '' THEN excluded.upstream_sku
					ELSE fulfillment_slots.upstream_sku
				END,
				upstream_order_id = CASE
					WHEN TRIM(excluded.upstream_order_id) != '' THEN excluded.upstream_order_id
					ELSE fulfillment_slots.upstream_order_id
				END,
				content_cipher_or_text = CASE
					WHEN TRIM(excluded.content_cipher_or_text) != '' THEN excluded.content_cipher_or_text
					WHEN excluded.state = 'rolled_back' THEN ''
					ELSE fulfillment_slots.content_cipher_or_text
				END,
				cost_cny = COALESCE(excluded.cost_cny, fulfillment_slots.cost_cny),
				updated_at = excluded.updated_at
		`,
			slot.FulfillmentID,
			orderNo,
			skuKey,
			slotIdx,
			state,
			slot.InventoryItemID,
			slot.SupplierID,
			strings.TrimSpace(slot.UpstreamSKU),
			strings.TrimSpace(slot.UpstreamOrderID),
			slot.ContentCipherOrText,
			slot.CostCNY,
			nowStr,
			nowStr,
		)
		return err
	})
}

func (s *Service) loadFulfillmentSlots(ctx context.Context, q *sql.DB, orderNo, skuKey string) (map[int]db.FulfillmentSlot, error) {
	out := make(map[int]db.FulfillmentSlot)
	if q == nil || strings.TrimSpace(orderNo) == "" {
		return out, nil
	}
	if s != nil && s.Store != nil && s.Store.DB != nil {
		if err := db.EnsureP2Migrations(ctx, s.Store.DB); err != nil {
			return nil, fmt.Errorf("ensure p2 migrations: %w", err)
		}
	}
	cleanSKU := strings.TrimSpace(skuKey)
	if cleanSKU == "" {
		cleanSKU = "default"
	}
	rows, err := q.QueryContext(ctx, `
		SELECT id, fulfillment_id, order_no, sku_key, slot_index, state,
		       inventory_item_id, supplier_id, COALESCE(upstream_sku, ''),
		       upstream_order_id, content_cipher_or_text, cost_cny
		FROM fulfillment_slots
		WHERE order_no = ? AND sku_key = ?
		ORDER BY slot_index ASC
	`, strings.TrimSpace(orderNo), cleanSKU)
	if err != nil {
		return nil, fmt.Errorf("query fulfillment_slots: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			sl    db.FulfillmentSlot
			invID sql.NullInt64
			supID sql.NullInt64
			cost  sql.NullFloat64
		)
		if err := rows.Scan(
			&sl.ID, &sl.FulfillmentID, &sl.OrderNo, &sl.SKUKey, &sl.SlotIndex, &sl.State,
			&invID, &supID, &sl.UpstreamSKU,
			&sl.UpstreamOrderID, &sl.ContentCipherOrText, &cost,
		); err != nil {
			return nil, fmt.Errorf("scan fulfillment_slots: %w", err)
		}
		if invID.Valid {
			v := invID.Int64
			sl.InventoryItemID = &v
		}
		if supID.Valid {
			v := supID.Int64
			sl.SupplierID = &v
		}
		if cost.Valid {
			v := cost.Float64
			sl.CostCNY = &v
		}
		out[sl.SlotIndex] = sl
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate fulfillment_slots: %w", err)
	}
	return out, nil
}
