package fulfillment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/notify"
)

const (
	StockLevelOK    = "ok"
	StockLevelLow   = "low"
	StockLevelEmpty = "empty"

	DefaultLowStockThreshold  = 5
	DefaultStockAlertCooldown = 6 * time.Hour
)

// StockAlertDecision records the outcome of a single stock-level state evaluation.
type StockAlertDecision struct {
	ProductID   int64
	SKUCode     string
	ProductName string
	Stock       int
	Threshold   int
	PrevLevel   string
	NewLevel    string
	ShouldAlert bool
	Reason      string
}

type stockAlertKey struct {
	db        *sql.DB
	productID int64
}

type stockProductLock struct {
	mu   sync.Mutex
	refs int
}

var (
	stockAlertLocksMu sync.Mutex
	stockAlertLocks   = make(map[stockAlertKey]*stockProductLock)

	stockAlertAsyncMu sync.Mutex
	stockAlertRunning = make(map[stockAlertKey]bool)
	stockAlertDirty   = make(map[stockAlertKey]bool)
	stockAlertSem     = make(chan struct{}, 16)
	stockAlertWg      sync.WaitGroup

	stockChangeHookMu     sync.RWMutex
	globalStockChangeHook func(ctx context.Context, store *db.Store, notifier *notify.Service, productID int64)
)

// SetGlobalStockChangeHook registers a cycle-free process-wide callback invoked asynchronously
// inside NotifyStockChange after stock mutations (e.g. to trigger multi-channel outbound sync).
func SetGlobalStockChangeHook(fn func(ctx context.Context, store *db.Store, notifier *notify.Service, productID int64)) {
	stockChangeHookMu.Lock()
	globalStockChangeHook = fn
	stockChangeHookMu.Unlock()
}

func lockStockAlertProduct(sqlDB *sql.DB, productID int64) func() {
	k := stockAlertKey{db: sqlDB, productID: productID}
	stockAlertLocksMu.Lock()
	entry, ok := stockAlertLocks[k]
	if !ok {
		entry = &stockProductLock{}
		stockAlertLocks[k] = entry
	}
	entry.refs++
	stockAlertLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		stockAlertLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(stockAlertLocks, k)
		}
		stockAlertLocksMu.Unlock()
	}
}

func stockLevelSeverity(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case StockLevelEmpty:
		return 2
	case StockLevelLow:
		return 1
	default:
		return 0
	}
}

// ComputeStockLevel classifies available stock against threshold into ok / low / empty.
func ComputeStockLevel(stock, threshold int) string {
	if stock <= 0 {
		return StockLevelEmpty
	}
	if threshold > 0 && stock <= threshold {
		return StockLevelLow
	}
	return StockLevelOK
}

// NotifyStockChange asynchronously and non-blockingly evaluates the current unexpired,
// unconsumed stock of productID, updates stock_alert_states, and dispatches WeCom/Webhook
// alerts on downward transitions (ok->low, ok->empty, low->empty) with cooldown deduplication.
// Concurrent bursts for the same product are coalesced into at most 1 background worker.
func NotifyStockChange(ctx context.Context, store *db.Store, notifier *notify.Service, productID int64) {
	if store == nil || store.DB == nil || productID <= 0 {
		return
	}
	nSvc := notifier
	if nSvc == nil {
		nSvc = notify.NewService(store)
	}

	key := stockAlertKey{
		db:        store.DB,
		productID: productID,
	}

	stockAlertAsyncMu.Lock()
	if stockAlertRunning[key] {
		stockAlertDirty[key] = true
		stockAlertAsyncMu.Unlock()
		return
	}
	stockAlertRunning[key] = true
	stockAlertWg.Add(1)
	stockAlertAsyncMu.Unlock()

	go func() {
		defer stockAlertWg.Done()
		stockAlertSem <- struct{}{}
		defer func() { <-stockAlertSem }()

		sendFn := func(nCtx context.Context, event, title, markdown string) error {
			var onlineCnt int
			if qErr := store.Reader().QueryRowContext(nCtx, `
				SELECT COUNT(*) FROM platform_items WHERE product_id = ? AND LOWER(status) = 'online'
			`, productID).Scan(&onlineCnt); qErr != nil {
				slog.Warn("check online items for low_stock scope failed (fallback internal)", "product_id", productID, "error", qErr)
			}
			if onlineCnt > 0 {
				nSvc.Send(nCtx, event, title, markdown, false)
			} else {
				nSvc.SendInternalOnly(nCtx, event, title, markdown)
			}
			return nil
		}

		for {
			evalCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			if _, err := EvaluateStockAlert(evalCtx, store, sendFn, productID, db.NowUTC(), DefaultStockAlertCooldown); err != nil {
				slog.Warn("evaluate stock alert failed", "product_id", productID, "error", err)
			}
			cancel()

			stockChangeHookMu.RLock()
			hookFn := globalStockChangeHook
			stockChangeHookMu.RUnlock()
			if hookFn != nil {
				hookCtx, hookCancel := context.WithTimeout(context.Background(), 30*time.Second)
				hookFn(hookCtx, store, nSvc, productID)
				hookCancel()
			}

			stockAlertAsyncMu.Lock()
			if stockAlertDirty[key] {
				delete(stockAlertDirty, key)
				stockAlertAsyncMu.Unlock()
				continue
			}
			delete(stockAlertRunning, key)
			stockAlertAsyncMu.Unlock()
			return
		}
	}()
}

// FlushStockAlerts waits for all in-flight asynchronous NotifyStockChange evaluations to complete.
func FlushStockAlerts() {
	stockAlertWg.Wait()
}

// EvaluateStockAlert synchronously evaluates and persists the low-stock / out-of-stock state
// transition for productID at timestamp `now`, invoking `send` outside the DB lock only when
// an alert should fire.
func EvaluateStockAlert(
	ctx context.Context,
	store *db.Store,
	send NotifyFn,
	productID int64,
	now time.Time,
	cooldown time.Duration,
) (*StockAlertDecision, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if productID <= 0 {
		return nil, fmt.Errorf("invalid product_id: %d", productID)
	}
	if now.IsZero() {
		now = db.NowUTC()
	} else {
		now = now.UTC()
	}
	if cooldown <= 0 {
		cooldown = DefaultStockAlertCooldown
	}

	if err := db.EnsureStockOpsMigrations(ctx, store.DB); err != nil {
		return nil, err
	}
	if err := db.EnsureRefactorMigrations(ctx, store.DB); err != nil {
		return nil, err
	}

	var decision *StockAlertDecision
	err := func() error {
		unlock := lockStockAlertProduct(store.DB, productID)
		defer unlock()

		var (
			skuCode         string
			prodName        string
			deliveryMode    string
			prodThreshold   int
			legacyThreshold int
		)
		err := store.DB.QueryRowContext(ctx, `
			SELECT sku_code, name, COALESCE(delivery_mode, 'stock'), COALESCE(low_stock_threshold, 0), COALESCE(low_stock_alert, 0)
			FROM products WHERE id = ?
		`, productID).Scan(&skuCode, &prodName, &deliveryMode, &prodThreshold, &legacyThreshold)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("query product for stock alert: %w", err)
		}
		// Non-stock rules (e.g. supplier hybrid stock-first) fall back automatically when local cards run out; skip low-stock alerts.
		if !strings.EqualFold(strings.TrimSpace(deliveryMode), "stock") {
			return nil
		}

		threshold := resolveLowStockThreshold(ctx, store, prodThreshold, legacyThreshold)
		nowStr := db.FormatUTCTime(now)

		var stock int
		if err := store.DB.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM inventory_items
			WHERE product_id = ? AND status = 'available' AND consumed_at IS NULL AND `+db.StockUnexpiredCond,
			productID, nowStr,
		).Scan(&stock); err != nil {
			return fmt.Errorf("count available stock: %w", err)
		}

		newLevel := ComputeStockLevel(stock, threshold)

		var (
			prevLevel    = StockLevelOK
			prevStock    int
			alertedAtRaw sql.NullString
		)
		err = store.DB.QueryRowContext(ctx, `
			SELECT last_level, last_stock, alerted_at
			FROM stock_alert_states WHERE product_id = ?
		`, productID).Scan(&prevLevel, &prevStock, &alertedAtRaw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("load stock_alert_states: %w", err)
		}
		prevLevel = normalizeStockLevel(prevLevel)
		prevAlertedAt, _ := db.ParseNullUTCTime(alertedAtRaw)

		var (
			shouldAlert   bool
			reason        string
			nextAlertedAt *string
		)

		prevSev := stockLevelSeverity(prevLevel)
		newSev := stockLevelSeverity(newLevel)

		switch {
		case newLevel == StockLevelOK:
			// Restocked above threshold -> re-arm to 'ok' so future depletion fires immediately.
			shouldAlert = false
			nextAlertedAt = nil
			if prevLevel == StockLevelOK {
				reason = "unchanged_ok"
			} else {
				reason = "restocked_ok"
			}

		case newSev > prevSev:
			// Escalating downward transition: ok->low, ok->empty, or low->empty.
			shouldAlert = true
			s := nowStr
			nextAlertedAt = &s
			reason = "transition"

		case newSev == prevSev:
			// Same degraded level (low->low or empty->empty): enforce cooldown deduplication.
			if prevAlertedAt != nil && now.Sub(*prevAlertedAt) < cooldown {
				shouldAlert = false
				prevStr := db.FormatUTCTime(*prevAlertedAt)
				nextAlertedAt = &prevStr
				reason = "suppressed_cooldown"
			} else {
				shouldAlert = true
				s := nowStr
				nextAlertedAt = &s
				reason = "cooldown_expired"
			}

		default:
			// Upward move still <= threshold (empty -> low): do NOT spam an alert on partial restock,
			// update level to 'low' so a subsequent drop back to 0 fires low->empty immediately,
			// while keeping cooldown timestamp so repeated low->low stays quiet.
			shouldAlert = false
			if prevAlertedAt != nil {
				prevStr := db.FormatUTCTime(*prevAlertedAt)
				nextAlertedAt = &prevStr
			} else {
				s := nowStr
				nextAlertedAt = &s
			}
			reason = "upward_no_alert"
		}

		if _, err := store.DB.ExecContext(ctx, `
			INSERT INTO stock_alert_states (product_id, last_level, last_stock, alerted_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(product_id) DO UPDATE SET
				last_level = excluded.last_level,
				last_stock = excluded.last_stock,
				alerted_at = excluded.alerted_at
		`, productID, newLevel, stock, nextAlertedAt); err != nil {
			return fmt.Errorf("upsert stock_alert_states: %w", err)
		}

		decision = &StockAlertDecision{
			ProductID:   productID,
			SKUCode:     skuCode,
			ProductName: prodName,
			Stock:       stock,
			Threshold:   threshold,
			PrevLevel:   prevLevel,
			NewLevel:    newLevel,
			ShouldAlert: shouldAlert,
			Reason:      reason,
		}
		return nil
	}()
	if err != nil || decision == nil {
		return decision, err
	}

	if decision.ShouldAlert && send != nil {
		title, markdown := buildStockAlertMessage(decision)
		if err := send(ctx, "low_stock", title, markdown); err != nil {
			slog.Warn("dispatch low_stock alert failed", "product_id", productID, "error", err)
		}
	}
	return decision, nil
}

func resolveLowStockThreshold(ctx context.Context, store *db.Store, prodThreshold, legacyThreshold int) int {
	if prodThreshold > 0 {
		return prodThreshold
	}
	if raw, found, err := store.GetSetting(ctx, "low_stock_threshold", ""); err == nil && found {
		if v, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && v > 0 {
			return v
		}
	}
	if legacyThreshold > 0 {
		return legacyThreshold
	}
	return DefaultLowStockThreshold
}

func normalizeStockLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case StockLevelEmpty:
		return StockLevelEmpty
	case StockLevelLow:
		return StockLevelLow
	default:
		return StockLevelOK
	}
}

func buildStockAlertMessage(d *StockAlertDecision) (string, string) {
	name := strings.TrimSpace(d.ProductName)
	if name == "" {
		name = d.SKUCode
	}
	if d.NewLevel == StockLevelEmpty {
		title := fmt.Sprintf("🚨 卡密库存已耗尽：%s", name)
		md := fmt.Sprintf(
			"**🚨 本地卡密缺货告警（已售罄）**\n"+
				"> 商品规则：%s (`%s`)\n"+
				"> 当前可用：**0** 条（预警阈值 %d 条）\n"+
				"> 状态变更：`%s` → `empty`\n"+
				"> 请及时补充卡密库存，避免后续订单自动发货失败。",
			name, d.SKUCode, d.Threshold, d.PrevLevel,
		)
		return title, md
	}

	title := fmt.Sprintf("⚠️ 卡密库存不足：%s（剩余 %d）", name, d.Stock)
	md := fmt.Sprintf(
		"**⚠️ 本地卡密低库存预警**\n"+
			"> 商品规则：%s (`%s`)\n"+
			"> 当前可用：**%d** 条（预警阈值 %d 条）\n"+
			"> 状态变更：`%s` → `low`\n"+
			"> 建议尽快批量补货。",
		name, d.SKUCode, d.Stock, d.Threshold, d.PrevLevel,
	)
	return title, md
}
