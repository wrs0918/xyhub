package fulfillment

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

const DefaultStockLockLeaseTTL = 15 * time.Minute

// ErrPlaintextAlreadySent is returned when a caller attempts to roll back locked
// stock on an order whose card plaintext has already been sent over IM (`msg_sent == 1`).
var ErrPlaintextAlreadySent = errors.New("严禁回滚卡密：卡密明文已通过私信发送给买家（msg_sent=1），已强制转为已核销以防二次重卖")

// LockedStockItem represents an inventory_items row locked in Phase 1 (`LockStockBatch`).
type LockedStockItem struct {
	ID          int64
	Content     string
	ContentHash string
}

// LockStockBatch executes Phase 1 of the 2-phase inventory state machine inside an
// immediate write transaction (`BEGIN IMMEDIATE`):
//  1. Crash-recovery reuse of already-locked/consumed items for `(orderNo, skuKey)` / `orderID`.
//  2. All-or-Nothing FIFO allocation of `status = 'available' AND consumed_at IS NULL AND unexpired` items.
//  3. Sets `status = 'locked'`, 15-minute `lock_expires_at` lease, and checkpoints `fulfillment_slots`.
func (s *Service) LockStockBatch(
	ctx context.Context,
	fulfillmentID, productID, orderID int64,
	orderNo, skuKey string,
	qty int,
	leaseTTL time.Duration,
) ([]LockedStockItem, error) {
	return s.lockStockBatchWithActor(ctx, fulfillmentID, productID, orderID, orderNo, skuKey, qty, leaseTTL, "scheduler")
}

func (s *Service) lockStockBatchWithActor(
	ctx context.Context,
	fulfillmentID, productID, orderID int64,
	orderNo, skuKey string,
	qty int,
	leaseTTL time.Duration,
	actor string,
) ([]LockedStockItem, error) {
	start := time.Now()
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return nil, fmt.Errorf("fulfillment store is nil")
	}
	if qty < 1 {
		qty = 1
	}
	if leaseTTL <= 0 {
		leaseTTL = DefaultStockLockLeaseTTL
	}
	cleanActor := strings.TrimSpace(actor)
	if cleanActor == "" {
		cleanActor = "scheduler"
	}
	cleanOrderNo := strings.TrimSpace(orderNo)
	cleanSKUKey := strings.TrimSpace(skuKey)
	if cleanSKUKey == "" {
		cleanSKUKey = "default"
	}

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	expStr := db.FormatUTCTime(nowUTC.Add(leaseTTL))

	var (
		lockedItems []LockedStockItem
		newlyLocked []int64
	)

	txErr := withImmediateTx(ctx, s.Store.DB, func(conn *sql.Conn) error {
		// 1. Crash-recovery reuse: inspect items already locked or consumed for this (orderNo, skuKey)
		// (or legacy pre-2-phase rows already stamped with order_id / order_no).
		reusedRows, err := conn.QueryContext(ctx, `
			SELECT id, content, content_hash, COALESCE(status, 'available')
			FROM inventory_items
			WHERE product_id = ?
			  AND (
			      (locked_order_no = ? AND locked_sku_key = ? AND status IN ('locked', 'consumed'))
			      OR (TRIM(COALESCE(locked_order_no, '')) = '' AND (order_id = ? OR (order_no = ? AND order_no != '')))
			  )
			ORDER BY id ASC
		`, productID, cleanOrderNo, cleanSKUKey, orderID, cleanOrderNo)
		if err != nil {
			return fmt.Errorf("query reused locked inventory: %w", err)
		}
		defer reusedRows.Close()

		type reusedRow struct {
			LockedStockItem
			status string
		}
		var reused []reusedRow
		for reusedRows.Next() {
			var r reusedRow
			if scanErr := reusedRows.Scan(&r.ID, &r.Content, &r.ContentHash, &r.status); scanErr != nil {
				if closeErr := reusedRows.Close(); closeErr != nil {
					return fmt.Errorf("scan reused locked inventory: %w", scanErr)
				}
				return fmt.Errorf("scan reused locked inventory: %w", scanErr)
			}
			reused = append(reused, r)
		}
		if rErr := reusedRows.Err(); rErr != nil {
			if closeErr := reusedRows.Close(); closeErr != nil {
				return fmt.Errorf("iterate reused locked inventory: %w", rErr)
			}
			return fmt.Errorf("iterate reused locked inventory: %w", rErr)
		}
		if closeErr := reusedRows.Close(); closeErr != nil {
			return fmt.Errorf("close reused locked inventory rows: %w", closeErr)
		}

		// Extend lease & normalize metadata on reused items up to qty.
		limitReuse := len(reused)
		if limitReuse > qty {
			limitReuse = qty
		}
		lockedItems = make([]LockedStockItem, 0, qty)
		for idx := 0; idx < limitReuse; idx++ {
			r := reused[idx]
			hash := ensureCardSHA256(r.Content, r.ContentHash)
			r.ContentHash = hash
			slotState := "locked"
			if r.status == "consumed" {
				slotState = "delivered"
			} else {
				if _, uErr := conn.ExecContext(ctx, `
					UPDATE inventory_items
					SET status = 'locked',
					    locked_order_id = ?,
					    locked_order_no = ?,
					    locked_sku_key = ?,
					    locked_at = COALESCE(locked_at, ?),
					    lock_expires_at = ?,
					    content_hash = ?
					WHERE id = ?
				`, orderID, cleanOrderNo, cleanSKUKey, nowStr, expStr, hash, r.ID); uErr != nil {
					return fmt.Errorf("refresh reused locked inventory #%d: %w", r.ID, uErr)
				}
			}
			if fulfillmentID > 0 && cleanOrderNo != "" {
				if err := upsertSlotOnConn(ctx, conn, fulfillmentID, cleanOrderNo, cleanSKUKey, idx+1, slotState, r.ID, r.Content, nowStr); err != nil {
					return err
				}
			}
			lockedItems = append(lockedItems, r.LockedStockItem)
		}

		if len(lockedItems) >= qty {
			return nil
		}

		// 2. All-or-Nothing FIFO allocation for remaining shortfall.
		needed := qty - len(lockedItems)
		candRows, err := conn.QueryContext(ctx, `
			SELECT id, content, content_hash
			FROM inventory_items
			WHERE product_id = ?
			  AND status = 'available'
			  AND consumed_at IS NULL
			  AND `+db.StockUnexpiredCond+`
			ORDER BY id ASC
			LIMIT ?
		`, productID, nowStr, needed)
		if err != nil {
			return fmt.Errorf("query available FIFO inventory: %w", err)
		}
		defer candRows.Close()
		candidates := make([]LockedStockItem, 0, needed)
		for candRows.Next() {
			var c LockedStockItem
			if scanErr := candRows.Scan(&c.ID, &c.Content, &c.ContentHash); scanErr != nil {
				if closeErr := candRows.Close(); closeErr != nil {
					return fmt.Errorf("scan available FIFO inventory: %w", scanErr)
				}
				return fmt.Errorf("scan available FIFO inventory: %w", scanErr)
			}
			candidates = append(candidates, c)
		}
		if rErr := candRows.Err(); rErr != nil {
			if closeErr := candRows.Close(); closeErr != nil {
				return fmt.Errorf("iterate available FIFO inventory: %w", rErr)
			}
			return fmt.Errorf("iterate available FIFO inventory: %w", rErr)
		}
		if closeErr := candRows.Close(); closeErr != nil {
			return fmt.Errorf("close available FIFO inventory rows: %w", closeErr)
		}

		if len(candidates) < needed {
			return &FulfillmentError{
				Category:  ErrorCategoryStockInsufficient,
				Code:      "STOCK_INSUFFICIENT",
				Retryable: false,
				Stage:     "stock",
				Message:   fmt.Sprintf("库存不足：需 %d 件，当前可用 %d 件", qty, len(lockedItems)+len(candidates)),
			}
		}

		baseSlot := len(lockedItems)
		newlyLocked = make([]int64, 0, len(candidates))
		for k, cand := range candidates {
			hash := ensureCardSHA256(cand.Content, cand.ContentHash)
			cand.ContentHash = hash
			res, uErr := conn.ExecContext(ctx, `
				UPDATE inventory_items
				SET status = 'locked',
				    locked_order_id = ?,
				    locked_order_no = ?,
				    locked_sku_key = ?,
				    locked_at = ?,
				    lock_expires_at = ?,
				    content_hash = ?
				WHERE id = ?
				  AND status = 'available'
				  AND consumed_at IS NULL
			`, orderID, cleanOrderNo, cleanSKUKey, nowStr, expStr, hash, cand.ID)
			if uErr != nil {
				return fmt.Errorf("lock inventory #%d: %w", cand.ID, uErr)
			}
			affected, aErr := res.RowsAffected()
			if aErr != nil {
				return fmt.Errorf("check lock rows affected #%d: %w", cand.ID, aErr)
			}
			if affected != 1 {
				return &FulfillmentError{
					Category:  ErrorCategoryDBContention,
					Code:      "STOCK_CAS_CONFLICT",
					Retryable: true,
					Stage:     "stock",
					Message:   "库存并发锁定冲突，请重试",
				}
			}
			if fulfillmentID > 0 && cleanOrderNo != "" {
				if err := upsertSlotOnConn(ctx, conn, fulfillmentID, cleanOrderNo, cleanSKUKey, baseSlot+k+1, "locked", cand.ID, cand.Content, nowStr); err != nil {
					return err
				}
			}
			lockedItems = append(lockedItems, cand)
			newlyLocked = append(newlyLocked, cand.ID)
		}
		return nil
	})

	s.notifyStockChange(ctx, productID)
	if txErr != nil {
		return nil, txErr
	}

	if len(newlyLocked) > 0 && cleanOrderNo != "" {
		previews := make([]string, 0, len(lockedItems))
		allIDs := make([]int64, 0, len(lockedItems))
		for _, it := range lockedItems {
			allIDs = append(allIDs, it.ID)
			previews = append(previews, db.MaskCardPreview(it.Content))
		}
		metaBytes, mErr := json.Marshal(map[string]any{
			"product_id":         productID,
			"inventory_item_ids": allIDs,
			"masked_previews":    previews,
			"lease_minutes":      int(leaseTTL.Minutes()),
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		lCtx, lCancel := checkpointCtx(ctx)
		if logErr := s.Store.AppendOrderLog(lCtx, db.OrderOperationLog{
			OrderID:      orderID,
			OrderNo:      cleanOrderNo,
			SKUKey:       cleanSKUKey,
			EventType:    db.OrderEventStockLocked,
			Stage:        "stock",
			Actor:        cleanActor,
			Status:       "ok",
			DurationMs:   time.Since(start).Milliseconds(),
			Summary:      fmt.Sprintf("已锁定 %d 张可用卡密（15分钟安全租约）", len(lockedItems)),
			MetadataJSON: metaStr,
		}); logErr != nil {
			slog.Warn("append STOCK_LOCKED order log failed", "order_no", cleanOrderNo, "error", logErr)
		}
		lCancel()
	}

	return lockedItems, nil
}

// CommitStockBatch executes Phase 2A of the 2-phase inventory state machine:
// once platform delivery succeeds (or non-Xianyu response is persisted), it atomically
// transitions locked items for `(orderNo, skuKey)` / `orderID` to `status = 'consumed'`,
// stamps `consumed_at`, `order_id`, `order_no`, clears `lock_expires_at`, and updates `fulfillment_slots`.
func (s *Service) CommitStockBatch(ctx context.Context, fulfillmentID, orderID int64, orderNo, skuKey string) (int, error) {
	return s.commitStockBatchWithActor(ctx, fulfillmentID, orderID, orderNo, skuKey, "scheduler")
}

func (s *Service) commitStockBatchWithActor(ctx context.Context, fulfillmentID, orderID int64, orderNo, skuKey, actor string) (int, error) {
	start := time.Now()
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return 0, fmt.Errorf("fulfillment store is nil")
	}
	cleanActor := strings.TrimSpace(actor)
	if cleanActor == "" {
		cleanActor = "scheduler"
	}
	cleanOrderNo := strings.TrimSpace(orderNo)
	cleanSKUKey := strings.TrimSpace(skuKey)
	if cleanSKUKey == "" {
		cleanSKUKey = "default"
	}

	var (
		committedCount int
		committedIDs   []int64
	)

	err := execCriticalCheckpoint(ctx, "commit_stock_batch", func(cpCtx context.Context) error {
		committedCount = 0
		committedIDs = nil
		return withImmediateTx(cpCtx, s.Store.DB, func(conn *sql.Conn) error {
			nowStr := db.FormatUTCTime(db.NowUTC())
			rows, qErr := conn.QueryContext(cpCtx, `
				SELECT id FROM inventory_items
				WHERE status = 'locked'
				  AND (
				      (locked_order_no = ? AND locked_sku_key = ? AND ? != '')
				      OR (locked_order_id = ? AND ? > 0)
				  )
				ORDER BY id ASC
			`, cleanOrderNo, cleanSKUKey, cleanOrderNo, orderID, orderID)
			if qErr != nil {
				return fmt.Errorf("query locked stock for commit: %w", qErr)
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				if scanErr := rows.Scan(&id); scanErr != nil {
					if closeErr := rows.Close(); closeErr != nil {
						return scanErr
					}
					return scanErr
				}
				committedIDs = append(committedIDs, id)
			}
			if rErr := rows.Err(); rErr != nil {
				if closeErr := rows.Close(); closeErr != nil {
					return rErr
				}
				return rErr
			}
			if closeErr := rows.Close(); closeErr != nil {
				return closeErr
			}

			for _, id := range committedIDs {
				res, uErr := conn.ExecContext(cpCtx, `
					UPDATE inventory_items
					SET status = 'consumed',
					    consumed_at = COALESCE(consumed_at, ?),
					    order_id = COALESCE(locked_order_id, NULLIF(?, 0)),
					    order_no = CASE WHEN TRIM(COALESCE(locked_order_no, '')) != '' THEN locked_order_no ELSE ? END,
					    lock_expires_at = NULL
					WHERE id = ? AND status = 'locked'
				`, nowStr, orderID, cleanOrderNo, id)
				if uErr != nil {
					return fmt.Errorf("commit locked inventory #%d: %w", id, uErr)
				}
				if n, aErr := res.RowsAffected(); aErr == nil {
					committedCount += int(n)
				}
			}

			if cleanOrderNo != "" {
				if _, sErr := conn.ExecContext(cpCtx, `
					UPDATE fulfillment_slots
					SET state = 'delivered', updated_at = ?
					WHERE order_no = ? AND sku_key = ? AND state IN ('claimed', 'locked')
				`, nowStr, cleanOrderNo, cleanSKUKey); sErr != nil {
					return fmt.Errorf("mark fulfillment_slots delivered: %w", sErr)
				}
			} else if fulfillmentID > 0 {
				if _, sErr := conn.ExecContext(cpCtx, `
					UPDATE fulfillment_slots
					SET state = 'delivered', updated_at = ?
					WHERE fulfillment_id = ? AND state IN ('claimed', 'locked')
				`, nowStr, fulfillmentID); sErr != nil {
					return fmt.Errorf("mark fulfillment_slots delivered by id: %w", sErr)
				}
			}
			return nil
		})
	})
	if err != nil {
		return 0, err
	}

	if committedCount > 0 && cleanOrderNo != "" {
		metaBytes, mErr := json.Marshal(map[string]any{
			"inventory_item_ids": committedIDs,
			"committed_count":    committedCount,
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		lCtx, lCancel := checkpointCtx(ctx)
		if logErr := s.Store.AppendOrderLog(lCtx, db.OrderOperationLog{
			OrderID:      orderID,
			OrderNo:      cleanOrderNo,
			SKUKey:       cleanSKUKey,
			EventType:    db.OrderEventStockCommitted,
			Stage:        "stock",
			Actor:        cleanActor,
			Status:       "ok",
			DurationMs:   time.Since(start).Milliseconds(),
			Summary:      fmt.Sprintf("买家交付完成，已正式核销 %d 张锁定卡密", committedCount),
			MetadataJSON: metaStr,
		}); logErr != nil {
			slog.Warn("append STOCK_COMMITTED order log failed", "order_no", cleanOrderNo, "error", logErr)
		}
		lCancel()
	}
	return committedCount, nil
}

// RollbackOrderStock is the exported entry point to release locked inventory items
// back to `available` for orderID when `msg_sent == 0`, strictly enforcing the
// `msg_sent == 1` IRON RED LINE inside an immediate SQLite write transaction.
func (s *Service) RollbackOrderStock(ctx context.Context, orderID int64, actor, reason string) (int, error) {
	if orderID <= 0 {
		return 0, fmt.Errorf("无效的订单 ID: %d", orderID)
	}
	return s.RollbackStockBatch(ctx, orderID, "", "", actor, reason)
}

// RollbackStockBatch executes Phase 2B of the 2-phase inventory state machine.
//
// IRON RED LINE: Inside `BEGIN IMMEDIATE` on `Store.DB`, it re-reads `fulfillments.msg_sent`
// AND `EXISTS(SELECT 1 FROM messages WHERE account_id = ? AND external_id = 'fulfill-' || ?)`.
// If `msg_sent == 1` (card plaintext was already transmitted over IM), it NEVER rolls back
// to `available` — instead it force-commits `locked -> consumed`, commits the transaction,
// and returns `ErrPlaintextAlreadySent`.
func (s *Service) RollbackStockBatch(
	ctx context.Context,
	orderID int64,
	orderNo, skuKey, actor, reason string,
) (int, error) {
	return s.rollbackStockBatch(ctx, orderID, orderNo, skuKey, actor, reason, false)
}

// RollbackExpiredStockBatch is the sweeper-safe variant of RollbackStockBatch.
// Inside the BEGIN IMMEDIATE write transaction it re-verifies that the fulfillment
// is not actively processing/delivery_pending/webhook_pending/delivered and (unless
// the order is in a terminal cancelled/refunded state) that each locked inventory
// item's lease has actually expired (`lock_expires_at < now`).
func (s *Service) RollbackExpiredStockBatch(
	ctx context.Context,
	orderID int64,
	orderNo, skuKey, actor, reason string,
) (int, error) {
	return s.rollbackStockBatch(ctx, orderID, orderNo, skuKey, actor, reason, true)
}

func (s *Service) rollbackStockBatch(
	ctx context.Context,
	orderID int64,
	orderNo, skuKey, actor, reason string,
	sweepMode bool,
) (int, error) {
	start := time.Now()
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return 0, fmt.Errorf("fulfillment store is nil")
	}
	cleanActor := strings.TrimSpace(actor)
	if cleanActor == "" {
		cleanActor = "admin"
	}
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "释放未发送订单锁定卡密"
	}

	var (
		releasedCount   int
		releasedIDs     []int64
		affectedProdIDs []int64
		resolvedOrderID = orderID
		resolvedOrderNo = strings.TrimSpace(orderNo)
		resolvedSKUKey  = strings.TrimSpace(skuKey)
		redLineHit      bool
		alreadyDoneHit  bool
		forcedCommitted int
	)

	txErr := withImmediateTx(ctx, s.Store.DB, func(conn *sql.Conn) error {
		nowUTC := db.NowUTC()
		nowStr := db.FormatUTCTime(nowUTC)

		var (
			accountID int64
			channel   sql.NullString
			rawOrdNo  string
			ordStatus string
		)
		if resolvedOrderID > 0 {
			err := conn.QueryRowContext(ctx, `
				SELECT account_id, order_no, channel, COALESCE(status, '') FROM orders WHERE id = ?
			`, resolvedOrderID).Scan(&accountID, &rawOrdNo, &channel, &ordStatus)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("load order for stock rollback: %w", err)
			}
			if strings.TrimSpace(rawOrdNo) != "" && resolvedOrderNo == "" {
				resolvedOrderNo = CanonicalOrderNo(channel.String, rawOrdNo)
			}
		} else if resolvedOrderNo != "" {
			err := conn.QueryRowContext(ctx, `
				SELECT id, account_id, order_no, channel, COALESCE(status, '') FROM orders WHERE order_no = ? LIMIT 1
			`, resolvedOrderNo).Scan(&resolvedOrderID, &accountID, &rawOrdNo, &channel, &ordStatus)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("lookup order by order_no for stock rollback: %w", err)
			}
		}

		// Re-read fulfillment msg_sent, status, mode & updated_at directly on the writer connection!
		var (
			fulID      int64
			fulOrderNo string
			fulSKUKey  string
			fulStatus  string
			msgSentDB  bool
			fulMode    string
			fulExtID   string
			fulUpdated string
		)
		if resolvedOrderID > 0 {
			err := conn.QueryRowContext(ctx, `
				SELECT id, COALESCE(order_no, ''), COALESCE(NULLIF(TRIM(sku_key), ''), 'default'),
				       COALESCE(status, ''), COALESCE(msg_sent, 0),
				       COALESCE(mode, ''), COALESCE(external_order_id, ''), COALESCE(updated_at, '')
				FROM fulfillments WHERE order_id = ?
			`, resolvedOrderID).Scan(&fulID, &fulOrderNo, &fulSKUKey, &fulStatus, &msgSentDB, &fulMode, &fulExtID, &fulUpdated)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("load fulfillment on writer for rollback: %w", err)
			}
		}
		if fulID == 0 && resolvedOrderNo != "" && resolvedSKUKey != "" {
			err := conn.QueryRowContext(ctx, `
				SELECT id, order_id, COALESCE(order_no, ''), COALESCE(NULLIF(TRIM(sku_key), ''), 'default'),
				       COALESCE(status, ''), COALESCE(msg_sent, 0),
				       COALESCE(mode, ''), COALESCE(external_order_id, ''), COALESCE(updated_at, '')
				FROM fulfillments WHERE order_no = ? AND sku_key = ?
				ORDER BY id DESC LIMIT 1
			`, resolvedOrderNo, resolvedSKUKey).Scan(&fulID, &resolvedOrderID, &fulOrderNo, &fulSKUKey, &fulStatus, &msgSentDB, &fulMode, &fulExtID, &fulUpdated)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("lookup fulfillment by order_no+sku on writer: %w", err)
			}
		}
		if fulID == 0 && resolvedOrderNo != "" {
			err := conn.QueryRowContext(ctx, `
				SELECT id, order_id, COALESCE(order_no, ''), COALESCE(NULLIF(TRIM(sku_key), ''), 'default'),
				       COALESCE(status, ''), COALESCE(msg_sent, 0),
				       COALESCE(mode, ''), COALESCE(external_order_id, ''), COALESCE(updated_at, '')
				FROM fulfillments WHERE order_no = ?
				ORDER BY id DESC LIMIT 1
			`, resolvedOrderNo).Scan(&fulID, &resolvedOrderID, &fulOrderNo, &fulSKUKey, &fulStatus, &msgSentDB, &fulMode, &fulExtID, &fulUpdated)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("lookup fulfillment by order_no on writer: %w", err)
			}
		}
		if resolvedOrderNo == "" && strings.TrimSpace(fulOrderNo) != "" {
			resolvedOrderNo = strings.TrimSpace(fulOrderNo)
		}
		effSKU := resolvedSKUKey
		if effSKU == "" && strings.TrimSpace(fulSKUKey) != "" {
			effSKU = strings.TrimSpace(fulSKUKey)
		}

		// IRON RED LINE CHECK #2: verify outbound IM message table (`external_id = 'fulfill-' || order_id`)!
		msgRowExists := 0
		if resolvedOrderID > 0 {
			if accountID > 0 {
				if qErr := conn.QueryRowContext(ctx, `
					SELECT 1 FROM messages
					WHERE account_id = ? AND external_id = 'fulfill-' || CAST(? AS TEXT)
					LIMIT 1
				`, accountID, resolvedOrderID).Scan(&msgRowExists); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
					return fmt.Errorf("check outbound message redline: %w", qErr)
				}
			} else {
				if qErr := conn.QueryRowContext(ctx, `
					SELECT 1 FROM messages
					WHERE external_id = 'fulfill-' || CAST(? AS TEXT)
					LIMIT 1
				`, resolvedOrderID).Scan(&msgRowExists); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
					return fmt.Errorf("check outbound message redline without account: %w", qErr)
				}
			}
		}

		// IRON RED LINE ENFORCEMENT:
		// If msg_sent == 1 OR messages contains 'fulfill-{orderID}' OR status == 'delivered':
		// NEVER roll back to available — force-commit locked -> consumed!
		if msgSentDB || msgRowExists == 1 || strings.EqualFold(strings.TrimSpace(fulStatus), "delivered") {
			if msgSentDB || msgRowExists == 1 {
				redLineHit = true
			} else {
				alreadyDoneHit = true
			}
			if fulID > 0 && msgRowExists == 1 && !msgSentDB {
				if _, uErr := conn.ExecContext(ctx, `
					UPDATE fulfillments SET msg_sent = 1, updated_at = ? WHERE id = ?
				`, nowStr, fulID); uErr != nil {
					return fmt.Errorf("sync msg_sent=1 on redline: %w", uErr)
				}
			}
			res, uErr := conn.ExecContext(ctx, `
				UPDATE inventory_items
				SET status = 'consumed',
				    consumed_at = COALESCE(consumed_at, ?),
				    order_id = COALESCE(locked_order_id, NULLIF(?, 0)),
				    order_no = CASE WHEN TRIM(COALESCE(locked_order_no, '')) != '' THEN locked_order_no ELSE ? END,
				    lock_expires_at = NULL
				WHERE status = 'locked'
				  AND (
				      (locked_order_id = ? AND ? > 0)
				      OR (locked_order_no = ? AND ? != '')
				  )
			`, nowStr, resolvedOrderID, resolvedOrderNo, resolvedOrderID, resolvedOrderID, resolvedOrderNo, resolvedOrderNo)
			if uErr != nil {
				return fmt.Errorf("force-commit locked inventory on msg_sent=1 redline: %w", uErr)
			}
			if n, aErr := res.RowsAffected(); aErr == nil {
				forcedCommitted = int(n)
			}
			if resolvedOrderNo != "" {
				if _, sErr := conn.ExecContext(ctx, `
					UPDATE fulfillment_slots
					SET state = 'delivered', updated_at = ?
					WHERE order_no = ? AND state IN ('claimed', 'locked')
				`, nowStr, resolvedOrderNo); sErr != nil {
					return fmt.Errorf("force-deliver slots on msg_sent=1 redline: %w", sErr)
				}
			}
			// Return nil so withImmediateTx COMMITS the protective locked -> consumed transition!
			return nil
		}

		// TOCTOU guard for lease sweeper: re-verify inside BEGIN IMMEDIATE that the
		// fulfillment did not transition to an active state and that the lease is genuinely
		// expired (unless the order is in a terminal cancelled/refunded state).
		terminalOrder := isTerminalOrderCancelOrRefund(ordStatus)
		if sweepMode {
			fSt := strings.ToLower(strings.TrimSpace(fulStatus))
			staleProcCutoff := db.FormatUTCTime(nowUTC.Add(-DefaultStockLockLeaseTTL))
			if fSt == "processing" && (fulUpdated == "" || fulUpdated > staleProcCutoff) {
				return nil
			}
			if !terminalOrder && (fSt == "delivery_pending" || fSt == "webhook_pending") {
				return nil
			}
		}

		// Verified msg_sent == 0: locate locked items eligible for rollback to available.
		lockQuery := `
			SELECT id, product_id
			FROM inventory_items
			WHERE status = 'locked'
			  AND consumed_at IS NULL
			  AND (
			      (locked_order_id = ? AND ? > 0)
			      OR (locked_order_no = ? AND ? != '')
			  )
			  AND (? = '' OR locked_sku_key = ? OR TRIM(COALESCE(locked_sku_key, '')) = '')
		`
		lockArgs := []any{
			resolvedOrderID, resolvedOrderID,
			resolvedOrderNo, resolvedOrderNo,
			resolvedSKUKey, resolvedSKUKey,
		}
		if sweepMode && !terminalOrder {
			lockQuery += ` AND (lock_expires_at IS NULL OR TRIM(lock_expires_at) = '' OR julianday(lock_expires_at) < julianday(?))`
			lockArgs = append(lockArgs, nowStr)
		}
		lockQuery += ` ORDER BY id ASC`

		rows, qErr := conn.QueryContext(ctx, lockQuery, lockArgs...)
		if qErr != nil {
			return fmt.Errorf("query locked stock for rollback: %w", qErr)
		}
		defer rows.Close()
		prodSeen := make(map[int64]bool)
		for rows.Next() {
			var iid, pid int64
			if scanErr := rows.Scan(&iid, &pid); scanErr != nil {
				if closeErr := rows.Close(); closeErr != nil {
					return scanErr
				}
				return scanErr
			}
			releasedIDs = append(releasedIDs, iid)
			if pid > 0 && !prodSeen[pid] {
				prodSeen[pid] = true
				affectedProdIDs = append(affectedProdIDs, pid)
			}
		}
		if rErr := rows.Err(); rErr != nil {
			if closeErr := rows.Close(); closeErr != nil {
				return rErr
			}
			return rErr
		}
		if closeErr := rows.Close(); closeErr != nil {
			return closeErr
		}

		for _, iid := range releasedIDs {
			res, uErr := conn.ExecContext(ctx, `
				UPDATE inventory_items
				SET status = 'available',
				    locked_order_id = NULL,
				    locked_order_no = '',
				    locked_sku_key = '',
				    locked_at = NULL,
				    lock_expires_at = NULL
				WHERE id = ? AND status = 'locked' AND consumed_at IS NULL
			`, iid)
			if uErr != nil {
				return fmt.Errorf("release locked inventory #%d: %w", iid, uErr)
			}
			if n, aErr := res.RowsAffected(); aErr == nil {
				releasedCount += int(n)
			}
		}

		if sweepMode && releasedCount == 0 {
			return nil
		}

		// Mark corresponding stock fulfillment_slots as rolled_back and clear stale delivered_content
		// ONLY for stock-backed slots (never wipe supplier/webhook paid deliverables).
		if resolvedOrderNo != "" {
			if _, sErr := conn.ExecContext(ctx, `
				UPDATE fulfillment_slots
				SET state = 'rolled_back',
				    content_cipher_or_text = '',
				    updated_at = ?
				WHERE order_no = ?
				  AND (? = '' OR sku_key = ?)
				  AND state IN ('claimed', 'locked')
				  AND inventory_item_id IS NOT NULL
				  AND TRIM(COALESCE(upstream_order_id, '')) = ''
			`, nowStr, resolvedOrderNo, resolvedSKUKey, resolvedSKUKey); sErr != nil {
				return fmt.Errorf("mark fulfillment_slots rolled_back: %w", sErr)
			}
		} else if fulID > 0 {
			if _, sErr := conn.ExecContext(ctx, `
				UPDATE fulfillment_slots
				SET state = 'rolled_back',
				    content_cipher_or_text = '',
				    updated_at = ?
				WHERE fulfillment_id = ?
				  AND (? = '' OR sku_key = ?)
				  AND state IN ('claimed', 'locked')
				  AND inventory_item_id IS NOT NULL
				  AND TRIM(COALESCE(upstream_order_id, '')) = ''
			`, nowStr, fulID, resolvedSKUKey, resolvedSKUKey); sErr != nil {
				return fmt.Errorf("mark fulfillment_slots rolled_back by id: %w", sErr)
			}
		}

		if fulID > 0 && strings.EqualFold(strings.TrimSpace(fulMode), "stock") && strings.TrimSpace(fulExtID) == "" {
			if _, fErr := conn.ExecContext(ctx, `
				UPDATE fulfillments
				SET delivered_content = '',
				    sub_deliveries_json = '',
				    updated_at = ?
				WHERE id = ?
				  AND COALESCE(msg_sent, 0) = 0
				  AND mode = 'stock'
				  AND TRIM(COALESCE(external_order_id, '')) = ''
			`, nowStr, fulID); fErr != nil {
				return fmt.Errorf("clear stale delivered_content on rollback: %w", fErr)
			}
		}

		if effSKU != "" && resolvedSKUKey == "" {
			resolvedSKUKey = effSKU
		}
		return nil
	})
	if txErr != nil {
		return 0, txErr
	}

	if redLineHit {
		if resolvedOrderNo != "" || resolvedOrderID > 0 {
			metaBytes, mErr := json.Marshal(map[string]any{
				"force_committed": forcedCommitted,
				"blocked_reason":  "msg_sent==1",
				"request_reason":  cleanReason,
			})
			metaStr := "{}"
			if mErr == nil {
				metaStr = string(metaBytes)
			}
			if logErr := s.Store.AppendOrderLog(ctx, db.OrderOperationLog{
				OrderID:      resolvedOrderID,
				OrderNo:      resolvedOrderNo,
				SKUKey:       resolvedSKUKey,
				EventType:    db.OrderEventStockCommitted,
				Stage:        "stock",
				Actor:        cleanActor,
				Status:       "warn",
				DurationMs:   time.Since(start).Milliseconds(),
				Summary:      "拦截回滚请求：卡密明文已私信发出（msg_sent=1），已强制转为已核销防重卖",
				MetadataJSON: metaStr,
			}); logErr != nil {
				slog.Warn("append redline STOCK_COMMITTED log failed", "order_id", resolvedOrderID, "error", logErr)
			}
		}
		return 0, fmt.Errorf("%w", ErrPlaintextAlreadySent)
	}
	if alreadyDoneHit {
		return 0, fmt.Errorf("订单已完成发货交付，已锁定卡密已转为已核销，禁止回滚")
	}

	for _, pid := range affectedProdIDs {
		s.notifyStockChange(ctx, pid)
	}

	if releasedCount > 0 && (resolvedOrderNo != "" || resolvedOrderID > 0) {
		metaBytes, mErr := json.Marshal(map[string]any{
			"inventory_item_ids": releasedIDs,
			"released_count":     releasedCount,
			"reason":             cleanReason,
		})
		metaStr := "{}"
		if mErr == nil {
			metaStr = string(metaBytes)
		}
		if logErr := s.Store.AppendOrderLog(ctx, db.OrderOperationLog{
			OrderID:      resolvedOrderID,
			OrderNo:      resolvedOrderNo,
			SKUKey:       resolvedSKUKey,
			EventType:    db.OrderEventStockRolledBack,
			Stage:        "stock",
			Actor:        cleanActor,
			Status:       "ok",
			DurationMs:   time.Since(start).Milliseconds(),
			Summary:      fmt.Sprintf("已安全回滚释放 %d 张未发送卡密回可用库存（%s）", releasedCount, cleanReason),
			MetadataJSON: metaStr,
		}); logErr != nil {
			slog.Warn("append STOCK_ROLLED_BACK log failed", "order_id", resolvedOrderID, "error", logErr)
		}
	}

	return releasedCount, nil
}

// SweepExpiredStockLocks reclaims orphaned or terminal-order `status = 'locked'` inventory items
// while strictly honoring the `msg_sent == 1` IRON RED LINE:
//   - Locked items on terminal cancelled/refunded/closed orders: rolled back if `msg_sent == 0`,
//     or force-committed if `msg_sent == 1`.
//   - Locked items whose `lock_expires_at < now` where fulfillment is NOT `processing` (active),
//     `delivered`, or active `delivery_pending`: rolled back if `msg_sent == 0`,
//     or force-committed if `msg_sent == 1` / `delivered`.
func (s *Service) SweepExpiredStockLocks(ctx context.Context) (released int, forceCommitted int, err error) {
	if s == nil || s.Store == nil || s.Store.DB == nil {
		return 0, 0, nil
	}
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	staleProcCutoff := db.FormatUTCTime(nowUTC.Add(-DefaultStockLockLeaseTTL))

	type sweepTarget struct {
		orderID     int64
		orderNo     string
		skuKey      string
		reason      string
		forceCommit bool
	}

	rows, qErr := s.Store.Reader().QueryContext(ctx, `
		SELECT COALESCE(i.locked_order_id, 0),
		       COALESCE(i.locked_order_no, ''),
		       COALESCE(i.locked_sku_key, ''),
		       COALESCE(o.status, ''),
		       COALESCE(f.status, ''),
		       COALESCE(f.msg_sent, 0),
		       COALESCE(f.updated_at, ''),
		       MIN(COALESCE(i.lock_expires_at, ''))
		FROM inventory_items i
		LEFT JOIN orders o ON (o.id = i.locked_order_id OR (i.locked_order_id IS NULL AND i.locked_order_no != '' AND o.order_no = i.locked_order_no))
		LEFT JOIN fulfillments f ON (f.order_id = o.id OR (o.id IS NULL AND i.locked_order_no != '' AND f.order_no = i.locked_order_no))
		WHERE i.status = 'locked'
		  AND i.consumed_at IS NULL
		GROUP BY COALESCE(i.locked_order_id, 0), COALESCE(i.locked_order_no, ''), COALESCE(i.locked_sku_key, '')
		LIMIT 100
	`)
	if qErr != nil {
		return 0, 0, fmt.Errorf("query locked stock leases: %w", qErr)
	}
	defer rows.Close()

	var targets []sweepTarget
	for rows.Next() {
		var (
			ordID        int64
			ordNo        string
			skuKey       string
			ordStatus    string
			fulStatus    string
			msgSent      bool
			fulUpdated   string
			lockExpRaw   string
		)
		if scanErr := rows.Scan(&ordID, &ordNo, &skuKey, &ordStatus, &fulStatus, &msgSent, &fulUpdated, &lockExpRaw); scanErr != nil {
			continue
		}
		fSt := strings.ToLower(strings.TrimSpace(fulStatus))
		oSt := strings.ToLower(strings.TrimSpace(ordStatus))

		// Case A: Already delivered or msg_sent==1 with expired lease -> force-commit locked -> consumed.
		leaseExpired := false
		if strings.TrimSpace(lockExpRaw) != "" {
			if expTime, pErr := db.ParseUTCTime(lockExpRaw); pErr == nil && expTime.Before(nowUTC) {
				leaseExpired = true
			}
		} else {
			leaseExpired = true
		}

		if fSt == "delivered" || (msgSent && (leaseExpired || isTerminalOrderCancelOrRefund(oSt))) {
			targets = append(targets, sweepTarget{
				orderID:     ordID,
				orderNo:     ordNo,
				skuKey:      skuKey,
				reason:      "已完成私信交付（msg_sent=1），自动确认核销锁定卡密",
				forceCommit: true,
			})
			continue
		}

		// Case B: Order transitioned to terminal refunded/closed/cancelled while msg_sent==0 -> immediate rollback!
		if isTerminalOrderCancelOrRefund(oSt) && fSt != "processing" {
			targets = append(targets, sweepTarget{
				orderID: ordID,
				orderNo: ordNo,
				skuKey:  skuKey,
				reason:  fmt.Sprintf("订单已处于终态（%s）且未发送私信，自动回滚释放卡密", ordStatus),
			})
			continue
		}

		// Case C: Lease expired (`lock_expires_at < now`) AND fulfillment is NOT active processing, delivered, or active delivery_pending!
		if !leaseExpired {
			continue
		}
		if fSt == "delivered" || fSt == "delivery_pending" || fSt == "webhook_pending" {
			continue
		}
		if fSt == "processing" && (fulUpdated == "" || fulUpdated > staleProcCutoff) {
			continue
		}
		targets = append(targets, sweepTarget{
			orderID: ordID,
			orderNo: ordNo,
			skuKey:  skuKey,
			reason:  fmt.Sprintf("卡密锁定租约已超时（%s）且未发送私信，自动回滚释放孤儿锁", nowStr),
		})
	}
	if rErr := rows.Err(); rErr != nil {
		if closeErr := rows.Close(); closeErr != nil {
			return 0, 0, rErr
		}
		return 0, 0, rErr
	}
	if closeErr := rows.Close(); closeErr != nil {
		return 0, 0, closeErr
	}

	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		// Serialize with Tier-1 order lock then Tier-2 order/SKU idempotency lock when orderNo is present
		// so we never race an in-flight Fulfill (even if skuKey changes mid-flight)!
		var unlockOrder, unlockSKU func()
		if cleanOrdNo := strings.TrimSpace(t.orderNo); cleanOrdNo != "" {
			unlockOrder = s.acquireIdempotencyLock(orderTier1LockKey(cleanOrdNo))
			unlockSKU = s.acquireIdempotencyLock(ComposeIdempotencyKey(cleanOrdNo, t.skuKey))
		}
		if t.forceCommit {
			n, cErr := s.CommitStockBatch(ctx, 0, t.orderID, t.orderNo, t.skuKey)
			if cErr == nil {
				forceCommitted += n
			}
		} else {
			n, rErr := s.RollbackExpiredStockBatch(ctx, t.orderID, t.orderNo, t.skuKey, "scheduler", t.reason)
			if rErr != nil {
				if errors.Is(rErr, ErrPlaintextAlreadySent) {
					forceCommitted++
				} else {
					slog.Warn("stock lease sweeper rollback warning", "order_id", t.orderID, "order_no", t.orderNo, "error", rErr)
				}
			} else {
				released += n
			}
		}
		if unlockSKU != nil {
			unlockSKU()
		}
		if unlockOrder != nil {
			unlockOrder()
		}
	}

	return released, forceCommitted, nil
}

func isTerminalOrderCancelOrRefund(statusLower string) bool {
	switch strings.ToLower(strings.TrimSpace(statusLower)) {
	case "closed", "已关闭", "交易关闭", "cancelled", "canceled", "refunded", "已退款":
		return true
	default:
		return false
	}
}

func ensureCardSHA256(content, existingHash string) string {
	h := strings.TrimSpace(existingHash)
	if h != "" {
		return h
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func upsertSlotOnConn(
	ctx context.Context,
	conn *sql.Conn,
	fulfillmentID int64,
	orderNo, skuKey string,
	slotIdx int,
	state string,
	inventoryItemID int64,
	content, nowStr string,
) error {
	_, err := conn.ExecContext(ctx, `
		INSERT INTO fulfillment_slots (
			fulfillment_id, order_no, sku_key, slot_index, state,
			inventory_item_id, upstream_order_id, content_cipher_or_text, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?)
		ON CONFLICT(order_no, sku_key, slot_index) DO UPDATE SET
			fulfillment_id = excluded.fulfillment_id,
			state = excluded.state,
			inventory_item_id = excluded.inventory_item_id,
			content_cipher_or_text = excluded.content_cipher_or_text,
			updated_at = excluded.updated_at
	`, fulfillmentID, orderNo, skuKey, slotIdx, state, inventoryItemID, content, nowStr, nowStr)
	if err != nil {
		return fmt.Errorf("upsert stock fulfillment_slot #%d: %w", slotIdx, err)
	}
	return nil
}
