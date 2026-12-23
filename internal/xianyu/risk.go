package xianyu

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

// RiskKeywords are scanned ONLY on error fields and raw.ret (never on successful item titles/descriptions).
var RiskKeywords = []string{"RGV587", "FAIL_SYS_USER_VALIDATE", "USER_VALIDATE", "小二", "滑块", "风控"}

// ExpiredKeywords indicate an expired Xianyu login session.
var ExpiredKeywords = []string{"SESSION_EXPIRED", "FAIL_SYS_SESSION_EXPIRED", "TOKEN_EMPTY", "未登录", "登录已过期"}

// DefaultCircuitCooldown is the 15-minute per-account circuit breaker duration on RGV587.
const DefaultCircuitCooldown = 15 * time.Minute

// RiskControlError is returned when an account is paused by RGV587 / session risk control.
type RiskControlError struct {
	AccountDBID int64
	Remaining   time.Duration
	Message     string
}

func (e *RiskControlError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("账号触发风控熔断保护，冷却剩余 %d 秒，请先在闲鱼 App 检查账号状态", int(e.Remaining.Seconds()))
}

// RiskAlertFunc is an optional callback invoked when risk control or session expiry is detected.
type RiskAlertFunc func(ctx context.Context, event, title, markdown string)

// DefaultReadRateInterval is the default minimum interval between MTOP read calls per account.
const DefaultReadRateInterval = 300 * time.Millisecond

// RiskGuard manages per-account mutation/read rate limiting and 15-minute RGV587 circuit breaking.
type RiskGuard struct {
	mu               sync.Mutex
	store            *db.Store
	accountLocks     map[int64]*sync.Mutex
	readLocks        map[int64]*sync.Mutex
	lastMutation     map[int64]time.Time
	lastRead         map[int64]time.Time
	circuitOpenUntil map[int64]time.Time
	defaultInterval  time.Duration
	readInterval     time.Duration
	cooldown         time.Duration
	nowFn            func() time.Time
	onAlert          RiskAlertFunc
	OnRecovery       func(ctx context.Context, accountDBID int64, nickname string)
}

// NewRiskGuard creates a RiskGuard with default 2s mutation interval, 300ms read interval, and 15m circuit breaker.
func NewRiskGuard(defaultInterval time.Duration, onAlert RiskAlertFunc) *RiskGuard {
	if defaultInterval <= 0 {
		defaultInterval = 2 * time.Second
	}
	readInterval := DefaultReadRateInterval
	if defaultInterval < readInterval {
		readInterval = defaultInterval
	}
	return &RiskGuard{
		accountLocks:     make(map[int64]*sync.Mutex),
		readLocks:        make(map[int64]*sync.Mutex),
		lastMutation:     make(map[int64]time.Time),
		lastRead:         make(map[int64]time.Time),
		circuitOpenUntil: make(map[int64]time.Time),
		defaultInterval:  defaultInterval,
		readInterval:     readInterval,
		cooldown:         DefaultCircuitCooldown,
		nowFn:            time.Now,
		onAlert:          onAlert,
	}
}

// NewRiskGuardWithStore constructs a RiskGuard backed by SQLite persistence for circuit breaker state.
func NewRiskGuardWithStore(defaultInterval time.Duration, store *db.Store, onAlert RiskAlertFunc) *RiskGuard {
	return NewRiskGuard(defaultInterval, onAlert).BindStore(store)
}

// BindStore attaches a *db.Store for persistent circuit breaker state and loads any active
// (non-expired) circuit breaker windows from `risk_circuit_states`, pruning expired rows best-effort.
func (g *RiskGuard) BindStore(store *db.Store) *RiskGuard {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	g.store = store
	now := g.nowFn()
	g.mu.Unlock()

	if store == nil || store.DB == nil {
		return g
	}
	reader := store.Reader()
	if reader == nil {
		reader = store.DB
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	rows, err := reader.QueryContext(ctx, `SELECT account_id, open_until FROM risk_circuit_states`)
	if err != nil {
		slog.Warn("load risk_circuit_states failed", "err", err)
		return g
	}
	type loadedCircuit struct {
		accountID int64
		until     time.Time
	}
	var active []loadedCircuit
	var expiredIDs []int64
	for rows.Next() {
		var acctID int64
		var openUntilStr string
		if scanErr := rows.Scan(&acctID, &openUntilStr); scanErr != nil {
			continue
		}
		until, parseErr := db.ParseUTCTime(openUntilStr)
		if parseErr != nil || !until.After(now) {
			expiredIDs = append(expiredIDs, acctID)
			continue
		}
		active = append(active, loadedCircuit{accountID: acctID, until: until})
	}
	if rErr := rows.Err(); rErr != nil {
		slog.Warn("iterate risk_circuit_states failed", "err", rErr)
	}
	_ = rows.Close()

	if len(active) > 0 {
		g.mu.Lock()
		for _, item := range active {
			if cur, exists := g.circuitOpenUntil[item.accountID]; !exists || item.until.After(cur) {
				g.circuitOpenUntil[item.accountID] = item.until
			}
		}
		g.mu.Unlock()
	}

	for _, id := range expiredIDs {
		if _, dErr := store.DB.ExecContext(ctx, `DELETE FROM risk_circuit_states WHERE account_id = ?`, id); dErr != nil {
			slog.Warn("prune expired risk_circuit_states row failed", "account_id", id, "err", dErr)
		}
	}
	return g
}

// Reset clears all rate-limit timestamps and circuit breaker windows.
func (g *RiskGuard) Reset() {
	g.mu.Lock()
	g.lastMutation = make(map[int64]time.Time)
	g.lastRead = make(map[int64]time.Time)
	g.circuitOpenUntil = make(map[int64]time.Time)
	store := g.store
	g.mu.Unlock()

	if store != nil && store.DB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := store.DB.ExecContext(ctx, `DELETE FROM risk_circuit_states`); err != nil {
			slog.Warn("clear risk_circuit_states failed", "err", err)
		}
	}
}

// IsCircuitOpen returns true and remaining duration if the account is currently in risk cooldown.
func (g *RiskGuard) IsCircuitOpen(accountDBID int64) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	until, ok := g.circuitOpenUntil[accountDBID]
	if !ok {
		return false, 0
	}
	now := g.nowFn()
	if until.After(now) {
		return true, until.Sub(now)
	}
	delete(g.circuitOpenUntil, accountDBID)
	return false, 0
}

// OpenCircuit opens the per-account circuit breaker for the configured cooldown (default 15m).
func (g *RiskGuard) OpenCircuit(accountDBID int64) time.Time {
	g.mu.Lock()
	now := g.nowFn()
	until := now.Add(g.cooldown)
	g.circuitOpenUntil[accountDBID] = until
	store := g.store
	g.mu.Unlock()

	if store != nil && store.DB != nil && accountDBID > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := store.DB.ExecContext(ctx, `
			INSERT INTO risk_circuit_states (account_id, open_until, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET
				open_until = excluded.open_until,
				updated_at = excluded.updated_at
		`, accountDBID, db.FormatUTCTime(until), db.FormatUTCTime(now)); err != nil {
			slog.Warn("persist risk_circuit_states failed", "account_id", accountDBID, "err", err)
		}
	}
	return until
}

// EnforceAccountRateLimit checks the per-account circuit breaker and serializes mutations
// with at least minInterval between consecutive calls.
func (g *RiskGuard) EnforceAccountRateLimit(ctx context.Context, accountDBID int64, minInterval time.Duration) error {
	if open, remain := g.IsCircuitOpen(accountDBID); open {
		return &RiskControlError{
			AccountDBID: accountDBID,
			Remaining:   remain,
		}
	}
	interval := minInterval
	if interval <= 0 {
		interval = g.defaultInterval
	}

	g.mu.Lock()
	acctMu, ok := g.accountLocks[accountDBID]
	if !ok {
		acctMu = &sync.Mutex{}
		g.accountLocks[accountDBID] = acctMu
	}
	g.mu.Unlock()

	acctMu.Lock()
	defer acctMu.Unlock()

	g.mu.Lock()
	prev := g.lastMutation[accountDBID]
	g.mu.Unlock()

	now := g.nowFn()
	if !prev.IsZero() {
		elapsed := now.Sub(prev)
		if elapsed < interval {
			wait := interval - elapsed
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}

	g.mu.Lock()
	g.lastMutation[accountDBID] = g.nowFn()
	g.mu.Unlock()
	return nil
}

// EnforceAccountReadRateLimit checks the per-account circuit breaker and rate-limits
// read-only MTOP calls (default ~300ms) so bursts do not trigger RGV587.
func (g *RiskGuard) EnforceAccountReadRateLimit(ctx context.Context, accountDBID int64, minInterval time.Duration) error {
	if open, remain := g.IsCircuitOpen(accountDBID); open {
		return &RiskControlError{
			AccountDBID: accountDBID,
			Remaining:   remain,
		}
	}
	interval := minInterval
	if interval <= 0 {
		interval = g.readInterval
		if interval <= 0 {
			interval = DefaultReadRateInterval
		}
	}

	g.mu.Lock()
	if g.readLocks == nil {
		g.readLocks = make(map[int64]*sync.Mutex)
	}
	if g.lastRead == nil {
		g.lastRead = make(map[int64]time.Time)
	}
	rMu, ok := g.readLocks[accountDBID]
	if !ok {
		rMu = &sync.Mutex{}
		g.readLocks[accountDBID] = rMu
	}
	g.mu.Unlock()

	rMu.Lock()
	defer rMu.Unlock()

	g.mu.Lock()
	prev := g.lastRead[accountDBID]
	g.mu.Unlock()

	now := g.nowFn()
	if !prev.IsZero() {
		elapsed := now.Sub(prev)
		if elapsed < interval {
			wait := interval - elapsed
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}

	g.mu.Lock()
	g.lastRead[accountDBID] = g.nowFn()
	g.mu.Unlock()
	return nil
}

// EnforceMTOP enforces circuit breaker + tiered rate limiting (~2s writes, ~300ms reads).
func (g *RiskGuard) EnforceMTOP(ctx context.Context, accountDBID int64, isWrite bool) error {
	if g == nil || accountDBID <= 0 {
		return nil
	}
	if isWrite {
		return g.EnforceAccountRateLimit(ctx, accountDBID, 0)
	}
	return g.EnforceAccountReadRateLimit(ctx, accountDBID, 0)
}

// MakeCookieUpdater returns an MTOP OnCookieUpdate callback that persists cookies to SQLite.
func MakeCookieUpdater(store *db.Store, accountDBID int64) func(ctx context.Context, newCookie string) error {
	return func(ctx context.Context, newCookie string) error {
		return UpdateAccountCookiesByDBID(ctx, store, accountDBID, newCookie)
	}
}

// InspectPlatformResultForRisk inspects a platform result map for RGV587 or session expiry.
// CRITICAL INVARIANT: It ONLY scans error fields (message, error, ret, status, code) + raw.ret.
// It NEVER scans successful item titles or descriptions (which might legitimately contain "风控").
func (g *RiskGuard) InspectPlatformResultForRisk(ctx context.Context, store *db.Store, accountDBID int64, result map[string]any) (status string) {
	if result == nil {
		return ""
	}
	explicitRisk := asBool(result["risk_control"]) || asBool(result["rgv587"]) || asBool(result["risk_blocked"])
	explicitExpired := asBool(result["account_invalid"]) || asBool(result["session_expired"])

	if (result["success"] == true || result["ok"] == true) && !explicitRisk && !explicitExpired {
		if accountDBID > 0 {
			g.mu.Lock()
			delete(g.circuitOpenUntil, accountDBID)
			g.mu.Unlock()
		}
		persistStore := store
		if persistStore == nil {
			g.mu.Lock()
			persistStore = g.store
			g.mu.Unlock()
		}
		if persistStore != nil && persistStore.DB != nil && accountDBID > 0 {
			var prevStatus, nick, acctID sql.NullString
			_ = persistStore.DB.QueryRowContext(ctx, `SELECT cookie_status, nickname, account_id FROM accounts WHERE id = ?`, accountDBID).Scan(&prevStatus, &nick, &acctID)
			wasDown := prevStatus.String == "expired" || prevStatus.String == "risk_control"

			nowStr := db.FormatUTCTime(db.NowUTC())
			if _, dErr := persistStore.DB.ExecContext(ctx, `DELETE FROM risk_circuit_states WHERE account_id = ?`, accountDBID); dErr != nil {
				slog.Warn("delete recovered risk_circuit_states failed", "account_id", accountDBID, "err", dErr)
			}
			if _, uErr := persistStore.DB.ExecContext(ctx, `
				UPDATE accounts SET cookie_status = 'valid', last_error = '', last_seen_at = ?, updated_at = ? WHERE id = ?
			`, nowStr, nowStr, accountDBID); uErr != nil {
				slog.Warn("clear recovered account risk status failed", "account_id", accountDBID, "err", uErr)
			}

			if wasDown && g.OnRecovery != nil {
				nickname := fmt.Sprintf("%d", accountDBID)
				if strings.TrimSpace(nick.String) != "" {
					nickname = strings.TrimSpace(nick.String)
				} else if strings.TrimSpace(acctID.String) != "" {
					nickname = strings.TrimSpace(acctID.String)
				}
				g.OnRecovery(ctx, accountDBID, nickname)
			}
		}
		return "valid"
	}

	rawRet := ""
	if rawMap := asMap(result["raw"]); rawMap != nil {
		rawRet = formatRetField(rawMap["ret"])
	}
	var parts []string
	for _, k := range []string{"message", "error", "ret", "status", "code"} {
		if v, exists := result[k]; exists && v != nil {
			parts = append(parts, formatRetField(v))
		}
	}
	if rawRet != "" {
		parts = append(parts, rawRet)
	}
	blob := strings.Join(parts, " ")

	isRisk := explicitRisk || containsAny(blob, RiskKeywords)
	isExpired := explicitExpired || containsAny(blob, ExpiredKeywords)
	if !isRisk && !isExpired {
		return ""
	}

	newCookieStatus := "expired"
	if isRisk {
		newCookieStatus = "risk_control"
		g.OpenCircuit(accountDBID)
	}

	reason := strings.TrimSpace(asString(result["message"]))
	if reason == "" {
		reason = strings.TrimSpace(asString(result["error"]))
	}
	if reason == "" {
		reason = truncateRunes(blob, 200)
	}

	nickname := fmt.Sprintf("%d", accountDBID)
	if store != nil && store.DB != nil && accountDBID > 0 {
		var nick, acctID sql.NullString
		err := store.DB.QueryRowContext(ctx, `SELECT nickname, account_id FROM accounts WHERE id = ?`, accountDBID).Scan(&nick, &acctID)
		if err == nil {
			if strings.TrimSpace(nick.String) != "" {
				nickname = nick.String
			} else if strings.TrimSpace(acctID.String) != "" {
				nickname = acctID.String
			}
		}
		nowStr := db.FormatUTCTime(db.NowUTC())
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE accounts SET cookie_status = ?, last_error = ?, updated_at = ? WHERE id = ?
		`, newCookieStatus, truncateRunes(reason, 1000), nowStr, accountDBID); uErr != nil {
			slog.Error("persist account risk/expired cookie_status failed", "account_id", accountDBID, "status", newCookieStatus, "err", uErr)
		}
		if aErr := store.LogAudit(ctx, "system", "account."+newCookieStatus, fmt.Sprintf("%s: %s", nickname, truncateRunes(reason, 300))); aErr != nil {
			slog.Warn("log audit for account risk/expired status failed", "account_id", accountDBID, "err", aErr)
		}
	}

	if g.onAlert != nil {
		md := fmt.Sprintf("**【闲鱼账号告警】**\n> 账号：%s\n> 状态：%s\n> 详情：%s", nickname, newCookieStatus, truncateRunes(reason, 300))
		g.onAlert(ctx, "account_risk", "闲鱼账号风控/登录态告警", md)
	}
	return newCookieStatus
}

// InspectMTOPResult is a convenience wrapper around InspectPlatformResultForRisk for *MTOPResult.
func (g *RiskGuard) InspectMTOPResult(ctx context.Context, store *db.Store, accountDBID int64, res *MTOPResult) string {
	if res == nil {
		return ""
	}
	return g.InspectPlatformResultForRisk(ctx, store, accountDBID, map[string]any{
		"success":         res.Success,
		"error":           res.Error,
		"ret":             res.Ret,
		"status":          res.Status,
		"risk_control":    res.RiskControl,
		"rgv587":          res.RGV587,
		"risk_blocked":    res.RiskBlocked,
		"account_invalid": res.AccountInvalid,
		"session_expired": res.SessionExpired,
		"raw":             res.Data,
	})
}

func formatRetField(v any) string {
	switch x := v.(type) {
	case []string:
		return strings.Join(x, " ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, asString(item))
		}
		return strings.Join(parts, " ")
	default:
		return asString(v)
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
