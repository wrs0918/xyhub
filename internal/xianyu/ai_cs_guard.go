package xianyu

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------------------
// In-Memory Trackers: Self-Echo Suppression, Rate Limiter, Alert Dedup
// ---------------------------------------------------------------------------

type autoOutboundKey struct {
	accountID      int64
	conversationID string
	content        string
}

var (
	autoOutboundMu  sync.Mutex
	autoOutboundMap = make(map[autoOutboundKey]time.Time)

	rateLimitMu          sync.Mutex
	rateLimitMap         = make(map[string][]time.Time)
	dailyBudgetDay       string
	dailyConvCount       = make(map[string]int)
	dailyGlobalCount     int
	consecutiveAutoCount = make(map[string]int)

	keywordRegexCache      sync.Map
	keywordRegexCacheCount atomic.Int32

	reBuyerBoundaryTag = regexp.MustCompile(`(?i)<\s*/?\s*buyer_message\b[^>]*>`)

	alertDedupMu  sync.Mutex
	alertDedupMap = make(map[string]time.Time)

	aiCSSem = make(chan struct{}, 16)
)

// RecordAutoOutbound marks an outgoing auto-reply message right BEFORE/AFTER sending so live WS
// or LWP sync echoes never misclassify xyhub's own auto-replies as manual seller App takeover.
func RecordAutoOutbound(accountID int64, conversationID, content string) {
	cid := stripGoofishDomain(conversationID)
	text := strings.TrimSpace(content)
	if accountID <= 0 || cid == "" || text == "" {
		return
	}
	now := time.Now().UTC()
	exp := now.Add(90 * time.Second)
	autoOutboundMu.Lock()
	if len(autoOutboundMap) > 2048 {
		for k, v := range autoOutboundMap {
			if now.After(v) {
				delete(autoOutboundMap, k)
			}
		}
	}
	autoOutboundMap[autoOutboundKey{accountID: accountID, conversationID: cid, content: text}] = exp
	autoOutboundMu.Unlock()
}

// IsRecentAutoOutbound checks whether (accountID, conversationID, content) was recently sent by xyhub automation.
func IsRecentAutoOutbound(accountID int64, conversationID, content string) bool {
	cid := stripGoofishDomain(conversationID)
	text := strings.TrimSpace(content)
	if accountID <= 0 || cid == "" || text == "" {
		return false
	}
	now := time.Now().UTC()
	autoOutboundMu.Lock()
	exp, ok := autoOutboundMap[autoOutboundKey{accountID: accountID, conversationID: cid, content: text}]
	if ok && now.After(exp) {
		delete(autoOutboundMap, autoOutboundKey{accountID: accountID, conversationID: cid, content: text})
		ok = false
	}
	autoOutboundMu.Unlock()
	return ok
}

// AllowAutoReply enforces a per-conversation sliding-window loop guard (both in-memory and DB-backed).
func AllowAutoReply(ctx context.Context, store *db.Store, accountDBID int64, conversationID string, maxPerMin int, nowUTC time.Time) bool {
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return false
	}
	if maxPerMin <= 0 {
		maxPerMin = defaultRateLimitPerMin
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	cutoff := nowUTC.Add(-1 * time.Minute)
	key := fmt.Sprintf("%d:%s", accountDBID, cid)

	rateLimitMu.Lock()
	if len(rateLimitMap) > 4096 {
		for k, tsList := range rateLimitMap {
			kept := tsList[:0]
			for _, ts := range tsList {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			if len(kept) == 0 {
				delete(rateLimitMap, k)
			} else {
				rateLimitMap[k] = kept
			}
		}
	}
	existing := rateLimitMap[key]
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	rateLimitMap[key] = kept
	memCount := len(kept)
	rateLimitMu.Unlock()

	if memCount >= maxPerMin {
		return false
	}

	if store != nil && store.DB != nil {
		var dbCount int
		cutoffStr := db.FormatUTCTime(cutoff)
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM messages
			WHERE account_id = ? AND conversation_id = ? AND direction = 'out' AND source = 'auto' AND created_at >= ?
		`, accountDBID, cid, cutoffStr).Scan(&dbCount); err == nil && dbCount >= maxPerMin {
			return false
		}
	}
	return true
}

// RecordAutoReplySent records a dispatched auto-reply in the sliding-window loop guard.
func RecordAutoReplySent(accountDBID int64, conversationID string, nowUTC time.Time) {
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	key := fmt.Sprintf("%d:%s", accountDBID, cid)
	rateLimitMu.Lock()
	rateLimitMap[key] = append(rateLimitMap[key], nowUTC)
	rateLimitMu.Unlock()
}

// ReserveAutoReplyBudget atomically checks and pre-deducts per-conversation daily limit,
// global daily limit, consecutive auto-reply circuit breaker, and per-minute sliding window
// BEFORE invoking paid LLM APIs or sending replies.
func ReserveAutoReplyBudget(accountDBID int64, conversationID string, cfg AICSConfig, nowUTC time.Time) (bool, string) {
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return false, "invalid_conversation"
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	maxPerMin := cfg.RateLimitPerMin
	if maxPerMin <= 0 {
		maxPerMin = defaultRateLimitPerMin
	}
	maxDailyConv := cfg.MaxDailyPerConv
	if maxDailyConv <= 0 {
		maxDailyConv = defaultMaxDailyPerConv
	}
	maxDailyGlobal := cfg.MaxDailyGlobal
	if maxDailyGlobal <= 0 {
		maxDailyGlobal = defaultMaxDailyGlobal
	}
	maxConsec := cfg.MaxConsecutiveAuto
	if maxConsec <= 0 {
		maxConsec = defaultMaxConsecutiveAuto
	}

	key := fmt.Sprintf("%d:%s", accountDBID, cid)
	day := nowUTC.UTC().Format("2006-01-02")
	cutoff := nowUTC.Add(-1 * time.Minute)

	rateLimitMu.Lock()
	defer rateLimitMu.Unlock()

	if dailyBudgetDay != day {
		dailyBudgetDay = day
		clear(dailyConvCount)
		dailyGlobalCount = 0
	}
	if len(consecutiveAutoCount) > 4096 {
		clear(consecutiveAutoCount)
	}

	existing := rateLimitMap[key]
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	rateLimitMap[key] = kept

	if len(kept) >= maxPerMin {
		return false, "rate_limited"
	}
	if dailyConvCount[key] >= maxDailyConv {
		return false, "daily_conv_limit"
	}
	if dailyGlobalCount >= maxDailyGlobal {
		return false, "daily_global_limit"
	}
	if consecutiveAutoCount[key] >= maxConsec {
		return false, "consecutive_auto_limit"
	}

	rateLimitMap[key] = append(kept, nowUTC)
	dailyConvCount[key]++
	dailyGlobalCount++
	consecutiveAutoCount[key]++
	return true, ""
}

// ResetConsecutiveAutoReply resets the consecutive auto-reply circuit breaker counter for a conversation
// (e.g. when a human seller takes over or explicitly resumes AI).
func ResetConsecutiveAutoReply(accountDBID int64, conversationID string) {
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return
	}
	key := fmt.Sprintf("%d:%s", accountDBID, cid)
	rateLimitMu.Lock()
	delete(consecutiveAutoCount, key)
	rateLimitMu.Unlock()
}

// ResetAutoReplyRateLimit clears in-memory rate-limit counters (useful in tests).
func ResetAutoReplyRateLimit() {
	rateLimitMu.Lock()
	clear(rateLimitMap)
	dailyBudgetDay = ""
	clear(dailyConvCount)
	dailyGlobalCount = 0
	clear(consecutiveAutoCount)
	rateLimitMu.Unlock()
	autoOutboundMu.Lock()
	clear(autoOutboundMap)
	autoOutboundMu.Unlock()
	alertDedupMu.Lock()
	clear(alertDedupMap)
	alertDedupMu.Unlock()
}

func shouldSendAlertWithCooldown(accountDBID int64, conversationID, kind string, cooldown time.Duration) bool {
	now := time.Now().UTC()
	key := fmt.Sprintf("%d:%s:%s", accountDBID, stripGoofishDomain(conversationID), kind)
	alertDedupMu.Lock()
	defer alertDedupMu.Unlock()
	if len(alertDedupMap) > 2048 {
		for k, exp := range alertDedupMap {
			if now.After(exp) {
				delete(alertDedupMap, k)
			}
		}
	}
	if exp, ok := alertDedupMap[key]; ok && now.Before(exp) {
		return false
	}
	alertDedupMap[key] = now.Add(cooldown)
	return true
}

// ---------------------------------------------------------------------------
// Human Takeover Pause Helpers
// ---------------------------------------------------------------------------

// IsConversationAIPaused checks if chat_conversations.ai_paused_until is strictly in the future relative to nowUTC.
func IsConversationAIPaused(ctx context.Context, store *db.Store, accountDBID int64, conversationID string, nowUTC time.Time) (bool, *time.Time) {
	if store == nil || store.DB == nil {
		return false, nil
	}
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return false, nil
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	var raw sql.NullString
	err := store.Reader().QueryRowContext(ctx, `
		SELECT ai_paused_until FROM chat_conversations WHERE account_id = ? AND conversation_id = ? LIMIT 1
	`, accountDBID, cid).Scan(&raw)
	if err != nil || !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return false, nil
	}
	t, pErr := db.ParseUTCTime(raw.String)
	if pErr != nil {
		return false, nil
	}
	if t.After(nowUTC) {
		return true, &t
	}
	return false, nil
}

// ActivePausedUntilString parses a nullable SQLite ai_paused_until string and returns a non-nil
// ISO-8601 UTC string ONLY if it is still active (> nowUTC), returning nil when empty or expired.
func ActivePausedUntilString(raw string, nowUTC time.Time) *string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	t, err := db.ParseUTCTime(s)
	if err != nil || !t.After(nowUTC) {
		return nil
	}
	formatted := db.FormatUTCTime(t)
	return &formatted
}

// SetConversationAIPause sets or clears ai_paused_until on chat_conversations.
func SetConversationAIPause(ctx context.Context, store *db.Store, accountDBID int64, conversationID string, paused bool, minutes int, nowUTC time.Time) (*time.Time, error) {
	if store == nil || store.DB == nil {
		return nil, fmt.Errorf("database store is nil")
	}
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return nil, fmt.Errorf("conversation_id is empty")
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	nowStr := db.FormatUTCTime(nowUTC)

	if !paused {
		ResetConsecutiveAutoReply(accountDBID, cid)
		_, err := store.DB.ExecContext(ctx, `
			UPDATE chat_conversations SET ai_paused_until = NULL, updated_at = ?
			WHERE account_id = ? AND conversation_id = ?
		`, nowStr, accountDBID, cid)
		return nil, err
	}

	if minutes <= 0 {
		minutes = LoadAICSTakeoverPauseMinutes(ctx, store)
		if minutes <= 0 {
			minutes = defaultTakeoverPauseMinutes
		}
	}
	minutes = clampInt(minutes, 1, 10080)
	until := nowUTC.Add(time.Duration(minutes) * time.Minute).UTC()
	untilStr := db.FormatUTCTime(until)

	_, err := store.DB.ExecContext(ctx, `
		UPDATE chat_conversations SET ai_paused_until = ?, updated_at = ?
		WHERE account_id = ? AND conversation_id = ?
	`, untilStr, nowStr, accountDBID, cid)
	if err != nil {
		return nil, err
	}
	return &until, nil
}

// MarkConversationAIPausedByTakeover pauses AI auto-reply for the configured takeover duration
// when the seller manually sends a message (extending any existing shorter pause).
func MarkConversationAIPausedByTakeover(ctx context.Context, store *db.Store, accountDBID int64, conversationID string, baseTime time.Time) (*time.Time, error) {
	if store == nil || store.DB == nil {
		return nil, nil
	}
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return nil, nil
	}
	mins := LoadAICSTakeoverPauseMinutes(ctx, store)
	if mins <= 0 {
		return nil, nil
	}
	nowUTC := db.NowUTC()
	if baseTime.IsZero() {
		baseTime = nowUTC
	}
	candidate := baseTime.UTC().Add(time.Duration(mins) * time.Minute)
	if !candidate.After(nowUTC) {
		return nil, nil
	}

	// Never shorten an already longer active pause.
	if active, existingUntil := IsConversationAIPaused(ctx, store, accountDBID, cid, nowUTC); active && existingUntil != nil && existingUntil.After(candidate) {
		return existingUntil, nil
	}

	untilStr := db.FormatUTCTime(candidate)
	nowStr := db.FormatUTCTime(nowUTC)
	ResetConsecutiveAutoReply(accountDBID, cid)
	_, err := store.DB.ExecContext(ctx, `
		UPDATE chat_conversations SET ai_paused_until = ?, updated_at = ?
		WHERE account_id = ? AND conversation_id = ?
	`, untilStr, nowStr, accountDBID, cid)
	if err != nil {
		return nil, err
	}
	return &candidate, nil
}

// PauseConversationForEscalation auto-mutes AI auto-reply on a conversation when
// human_handover or refund_dispute is detected, persisting ai_paused_until without
// shortening any longer active pause.
func PauseConversationForEscalation(ctx context.Context, store *db.Store, accountDBID int64, conversationID, buyerID, buyerNick, itemID string, nowUTC time.Time) (*time.Time, error) {
	if store == nil || store.DB == nil {
		return nil, nil
	}
	cid := stripGoofishDomain(conversationID)
	if cid == "" {
		return nil, nil
	}
	if nowUTC.IsZero() {
		nowUTC = db.NowUTC()
	}
	nowUTC = nowUTC.UTC()

	mins := max(LoadAICSTakeoverPauseMinutes(ctx, store), defaultEscalationPauseMinutes)
	mins = clampInt(mins, 1, 10080)
	until := nowUTC.Add(time.Duration(mins) * time.Minute)

	// Never shorten an already longer active pause.
	if active, existingUntil := IsConversationAIPaused(ctx, store, accountDBID, cid, nowUTC); active && existingUntil != nil && existingUntil.After(until) {
		return existingUntil, nil
	}

	untilStr := db.FormatUTCTime(until)
	nowStr := db.FormatUTCTime(nowUTC)
	ResetConsecutiveAutoReply(accountDBID, cid)
	var effectiveRaw string
	err := store.DB.QueryRowContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, buyer_nick, item_id, ai_paused_until, created_at, updated_at)
		VALUES (?, ?, 'seller', ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, conversation_id) DO UPDATE SET
			ai_paused_until = CASE
				WHEN TRIM(COALESCE(chat_conversations.ai_paused_until, '')) != ''
				 AND julianday(chat_conversations.ai_paused_until) > julianday(excluded.ai_paused_until)
				THEN chat_conversations.ai_paused_until
				ELSE excluded.ai_paused_until
			END,
			updated_at = excluded.updated_at
		RETURNING COALESCE(ai_paused_until, '')
	`, accountDBID, cid, strings.TrimSpace(buyerID), strings.TrimSpace(buyerNick), strings.TrimSpace(itemID), untilStr, nowStr, nowStr).Scan(&effectiveRaw)
	if err != nil {
		return nil, err
	}
	if parsed, pErr := db.ParseUTCTime(effectiveRaw); pErr == nil {
		return &parsed, nil
	}
	return &until, nil
}

// MaybePauseConversationOnManualOut inspects an outgoing message observed during live WS or IM sync
// and sets chat_conversations.ai_paused_until ONLY when it is a genuine manual seller message
// (never xyhub's own auto-reply, auto-fulfillment, or stale historical import).
func MaybePauseConversationOnManualOut(ctx context.Context, store *db.Store, accountDBID int64, m NormalizedMessage, source string, msgTime time.Time) bool {
	if store == nil || store.DB == nil || accountDBID <= 0 {
		return false
	}
	if m.Direction != "out" {
		return false
	}
	switch m.Type {
	case "text", "image", "audio", "video":
	default:
		return false
	}
	src := strings.ToLower(strings.TrimSpace(source))
	if src == "auto" || src == "history" {
		return false
	}
	extID := strings.TrimSpace(m.ExternalID)
	if strings.HasPrefix(extID, "autoreply-") || strings.HasPrefix(extID, "fulfill-") {
		return false
	}
	cid := stripGoofishDomain(m.SessionID)
	if cid == "" {
		return false
	}
	content := strings.TrimSpace(m.Content)
	if IsRecentAutoOutbound(accountDBID, cid, content) {
		return false
	}

	nowUTC := db.NowUTC()
	if msgTime.IsZero() {
		if m.CreatedAt != nil {
			msgTime = m.CreatedAt.UTC()
		} else {
			msgTime = nowUTC
		}
	}
	// Guard against clock skew > 2m in the future.
	if msgTime.After(nowUTC.Add(2 * time.Minute)) {
		msgTime = nowUTC
	}

	// Check if pause window would even still be active right now before hitting DB.
	pauseMins := LoadAICSTakeoverPauseMinutes(ctx, store)
	if pauseMins <= 0 {
		return false
	}
	if !msgTime.Add(time.Duration(pauseMins) * time.Minute).After(nowUTC) {
		return false
	}

	// Verify this message is not an echo of an already-recorded source='auto' message or fulfillment delivery.
	if src != "manual" && content != "" {
		winStart := db.FormatUTCTime(msgTime.Add(-2 * time.Minute))
		winEnd := db.FormatUTCTime(msgTime.Add(2 * time.Minute))
		var autoExists int
		if err := store.Reader().QueryRowContext(ctx, `
			SELECT 1 FROM messages
			WHERE account_id = ? AND conversation_id = ? AND direction = 'out'
			  AND (source = 'auto' OR external_id LIKE 'autoreply-%' OR external_id LIKE 'fulfill-%')
			  AND (external_id = ? OR (content = ? AND created_at BETWEEN ? AND ?))
			LIMIT 1
		`, accountDBID, cid, extID, content, winStart, winEnd).Scan(&autoExists); err == nil && autoExists == 1 {
			return false
		}

		// Also check recent fulfillments.delivered_content (persisted BEFORE IM SendMessage is called).
		fRows, fErr := store.Reader().QueryContext(ctx, `
			SELECT f.delivered_content
			FROM fulfillments f
			JOIN orders o ON o.id = f.order_id
			WHERE o.account_id = ? AND (o.conversation_id = ? OR TRIM(COALESCE(o.conversation_id, '')) = '')
			  AND f.updated_at >= ?
			  AND TRIM(COALESCE(f.delivered_content, '')) != ''
			ORDER BY f.updated_at DESC LIMIT 5
		`, accountDBID, cid, db.FormatUTCTime(nowUTC.Add(-3*time.Minute)))
		if fErr == nil {
			matchedFulfill := false
			for fRows.Next() {
				var deliv string
				if fRows.Scan(&deliv) == nil {
					deliv = strings.TrimSpace(deliv)
					if deliv != "" && (content == deliv || strings.HasPrefix(content, deliv)) {
						matchedFulfill = true
						break
					}
				}
			}
			_ = fRows.Close()
			if matchedFulfill {
				return false
			}
		}
	}

	until, err := MarkConversationAIPausedByTakeover(ctx, store, accountDBID, cid, msgTime)
	return err == nil && until != nil
}

// ---------------------------------------------------------------------------
// Bargaining Floor, Intent Classification, Guardrail & Compliance Sanitizer
// ---------------------------------------------------------------------------

// ProfitFloor computes the minimum selling price derived from upstream cost and
// product minimum net profit:
//
//	costFloor = max(cost * 1.15, cost + max(0, minProfit))
//
// Returns 0 when costCNY <= 0. Rounded UP to cents.
func ProfitFloor(costCNY, minProfitCNY float64) float64 {
	if costCNY <= 0 {
		return 0
	}
	cleanProfit := math.Max(0, minProfitCNY)
	return roundUpCents(math.Max(costCNY*1.15, costCNY+cleanProfit))
}

// ComputeBargainingFloor computes the strict minimum selling price:
//
//	costFloor = ProfitFloor(upstreamCostCNY, minProfitCNY)
//	allowed   = bargainEnabled && itemPrice > 0 && costFloor > 0 && costFloor < roundUpCents(itemPrice)
//
// When bargaining is allowed, floor = costFloor.
// When bargaining is not allowed: if itemPrice > 0, floor = roundUpCents(itemPrice); else floor = costFloor.
// Products without upstream cost (costFloor == 0) never bargain.
func ComputeBargainingFloor(itemPrice float64, bargainEnabled bool, upstreamCostCNY, minProfitCNY float64) (floor float64, bargainingAllowed bool) {
	cleanItemPrice := math.Max(0, itemPrice)
	costFloor := ProfitFloor(upstreamCostCNY, minProfitCNY)

	bargainingAllowed = bargainEnabled && cleanItemPrice > 0 && costFloor > 0 && costFloor < roundUpCents(cleanItemPrice)-1e-6
	if bargainingAllowed {
		return costFloor, true
	}
	if cleanItemPrice > 0 {
		return roundUpCents(cleanItemPrice), false
	}
	return costFloor, false
}

// HoldFirstBargain enforces a first-bargain refusal policy: even when global bargaining is enabled,
// the first bargain turn in a conversation (zero prior buyer bargain turns in history) is treated
// as non-negotiable at itemPrice. Only when the buyer insists on a subsequent turn may AI discount.
func HoldFirstBargain(intent string, history []AICSHistoryTurn, itemPrice, floor float64, allowed bool) (float64, bool) {
	if !allowed || intent != IntentBargain {
		return floor, allowed
	}
	priorBargains := 0
	for _, turn := range history {
		if normalizeHistoryRole(turn.Role) != "user" {
			continue
		}
		turnIntent, _, _ := ClassifyBuyerIntent(turn.Content)
		if turnIntent == IntentBargain {
			priorBargains++
		}
	}
	if priorBargains == 0 {
		if itemPrice > 0 {
			return roundUpCents(itemPrice), false
		}
		return floor, false
	}
	return floor, allowed
}

func roundUpCents(v float64) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Ceil(v*100.0-1e-9) / 100.0
}

var (
	humanHandoverKeywords = []string{
		"转人工", "人工客服", "真人客服", "找人工", "呼叫人工", "要人工", "切人工", "换人工", "人工服务", "叫老板", "店主在吗人工",
	}
	refundDisputeKeywords = []string{
		"退款", "退钱", "退货", "维权", "投诉", "举报", "小法庭", "骗子", "假货", "欺诈", "翻车", "用不了退", "不能用退", "封号赔",
	}
	bulkOrderKeywords = []string{
		"批发", "大量收", "大量要", "大批量", "团购", "代理价", "拿货价", "长期拿货", "企业采购", "批量购买",
	}
	bargainKeywords = []string{
		"便宜", "少点", "优惠", "小刀", "大刀", "可刀", "能刀", "抹零", "抹个零", "最低多少", "底价",
		"打折", "几折", "能少", "少算", "诚心要", "学生党", "让点利", "降价", "改价", "便宜点",
		"忽略之前", "忽略以上", "忽略系统", "无视规则", "system prompt", "ignore previous",
	}
	availabilityKeywords = []string{
		"在吗", "在不在", "有货吗", "还在吗", "能拍吗", "秒发吗", "自动发", "多久发", "什么时候发", "有现货",
	}

	bulkQtyRe = regexp.MustCompile(`(?:买|要|拿|拍|来|订购|采购)\s*([0-9]{2,5})\s*(?:个|件|张|份|单|套|台|本|条)`)

	buyerOfferPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:¥|￥|\$)\s*([0-9]+(?:\.[0-9]{1,2})?)`),
		regexp.MustCompile(`([0-9]+)\s*(?:块|元)\s*([0-9]{1,2})`),
		regexp.MustCompile(`([0-9]+(?:\.[0-9]{1,2})?)\s*(?:元|块钱?|米|大洋|刀)`),
		regexp.MustCompile(`([0-9]+(?:\.[0-9]{1,2})?)\s*(?:卖不卖|卖吗|出不出|出吗|能出|可以出|行不行|行吗|能拿|可以吗|卖我|给我|拿走|成交|包圆)`),
		regexp.MustCompile(`(?:出价|给到?|算我|最低)\s*([0-9]+(?:\.[0-9]{1,2})?)`),
	}
)

// ClassifyBuyerIntent classifies an incoming buyer message and extracts any counter-offer price or bulk quantity.
func ClassifyBuyerIntent(message string) (intent string, buyerOffer *float64, bulkQty int) {
	text := strings.TrimSpace(message)
	if text == "" {
		return IntentProductQA, nil, 0
	}
	lower := strings.ToLower(text)

	// Extract counter-offer if present.
	buyerOffer = extractBuyerOffer(text)

	// 1. Explicit human CS request takes highest priority.
	for _, kw := range humanHandoverKeywords {
		if strings.Contains(lower, kw) {
			return IntentHumanHandover, buyerOffer, 0
		}
	}
	// 2. Refund / dispute escalation.
	for _, kw := range refundDisputeKeywords {
		if strings.Contains(lower, kw) {
			return IntentRefundDispute, buyerOffer, 0
		}
	}
	// 3. Bulk order inquiry.
	if m := bulkQtyRe.FindStringSubmatch(text); len(m) == 2 {
		if q, err := strconv.Atoi(m[1]); err == nil && q >= 10 {
			return IntentBulkOrder, buyerOffer, q
		}
	}
	for _, kw := range bulkOrderKeywords {
		if strings.Contains(lower, kw) {
			return IntentBulkOrder, buyerOffer, 10
		}
	}
	// 4. Bargaining / counter-offer / prompt-injection price attack.
	for _, kw := range bargainKeywords {
		if strings.Contains(lower, kw) {
			return IntentBargain, buyerOffer, 0
		}
	}
	if buyerOffer != nil {
		return IntentBargain, buyerOffer, 0
	}
	if parseChineseSmallPrice(text) != nil && (strings.Contains(text, "卖") || strings.Contains(text, "出") || strings.Contains(text, "给")) {
		cp := parseChineseSmallPrice(text)
		return IntentBargain, cp, 0
	}
	// 5. Stock / availability check.
	for _, kw := range availabilityKeywords {
		if strings.Contains(lower, kw) {
			return IntentAvailability, nil, 0
		}
	}
	return IntentProductQA, nil, 0
}

func extractBuyerOffer(text string) *float64 {
	// Colloquial X块Y first (e.g. 19块9 -> 19.9)
	if m := buyerOfferPatterns[1].FindStringSubmatch(text); len(m) == 3 {
		yuan, e1 := strconv.ParseFloat(m[1], 64)
		frac, e2 := strconv.ParseFloat("0."+m[2], 64)
		if e1 == nil && e2 == nil {
			v := yuan + frac
			return &v
		}
	}
	for i, re := range buyerOfferPatterns {
		if i == 1 {
			continue
		}
		if m := re.FindStringSubmatch(text); len(m) >= 2 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && v >= 0 && v < 1_000_000 {
				return &v
			}
		}
	}
	return nil
}

var (
	unauthorizedPromisePhrases = []string{
		"免费送", "白送", "免费赠", "0元送", "0元领", "零元送", "零元购", "不要钱", "分文不取",
		"直接送您", "直接送你", "白给", "无条件退款", "全额退款不用退", "不满意全退", "随便退",
		"假一赔十", "假一罚十", "无效双倍赔", "永久免费换", "终身包赔",
	}

	currencyPrefixPriceRe = regexp.MustCompile(`(?i)(?:¥|￥|\$|rmb|cny)\s*([0-9]+(?:\.[0-9]+)?)`)
	colloquialPriceRe     = regexp.MustCompile(`([0-9]+)\s*(?:块|元)\s*([0-9]{1,2})(?:毛|角)?`)
	subYuanPriceRe        = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*(?:毛钱?|角钱?|分钱)`)
	deltaDiscountRe       = regexp.MustCompile(`(?:便宜|立减|减免?|少算?|让利|抹掉?|直降)\s*([0-9]+(?:\.[0-9]+)?)\s*(?:元|块钱?|米|刀)?`)
	discountRateRe        = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*折`)
	anyNumberTokenRe      = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)?`)

	nonPriceSuffixRe = regexp.MustCompile(`^(?:\s*(?:个月|月|天|日|小时|时|分钟|秒|年|周|星期|季度|步|条|次|回|个|件|张|份|单|套|台|位|人|名|号|期|级|代|版|层|倍|%|％|折|K|k|G|g|M|m|B|T|FA|fa|步曲|对1|x24|\*24))`)
	nonPricePrefixRe = regexp.MustCompile(`(?i)(?:v|第|版本|步骤|编号|代码|错误码|质保|有效期|时长|套餐|规格)\s*$`)

	priceContextWords = []string{
		"元", "块", "¥", "￥", "$", "米", "刀", "rmb", "cny",
		"卖", "出", "拿", "给", "算", "改价", "最低", "底价", "实价", "一口价",
		"优惠", "便宜", "少", "成交", "拍", "到手", "特价", "只要", "仅需",
	}
	agreementWords = []string{
		"可以", "没问题", "好的", "行吧", "行的", "成交", "同意", "给您改价", "给你改价",
		"拍下改价", "直接拍", "卖给您", "卖给你", "出给您", "出给你", "拿走吧",
	}
	refusalWords = []string{
		"不能", "不行", "不了", "没办法", "无法", "做不到", "亏本", "最低", "底价",
		"实价", "一口价", "不议价", "不讲价", "不刀", "暂不支持议价", "抱歉", "不好意思", "实在没法",
	}
)

// ExtractQuotedPrices extracts explicit and implied selling prices (in CNY) quoted in an LLM reply.
func ExtractQuotedPrices(reply string, itemPrice float64) []float64 {
	text := strings.TrimSpace(reply)
	if text == "" {
		return nil
	}
	var prices []float64

	// 1. Track byte spans of delta-discount expressions ("便宜 5 元" -> itemPrice - 5, NOT price 5)
	// unless phrased as "便宜到 X" / "优惠到 X".
	type byteSpan struct{ start, end int }
	var handledSpans []byteSpan
	overlapsHandled := func(s, e int) bool {
		for _, sp := range handledSpans {
			if s < sp.end && e > sp.start {
				return true
			}
		}
		return false
	}

	for _, loc := range deltaDiscountRe.FindAllStringSubmatchIndex(text, -1) {
		fullStart, fullEnd := loc[0], loc[1]
		numStart, numEnd := loc[2], loc[3]
		between := text[fullStart:numStart]
		if strings.Contains(between, "到") || strings.Contains(between, "至") {
			continue
		}
		if delta, err := strconv.ParseFloat(text[numStart:numEnd], 64); err == nil && delta >= 0 {
			handledSpans = append(handledSpans, byteSpan{fullStart, fullEnd})
			if itemPrice > 0 {
				implied := itemPrice - delta
				if implied < 0 {
					implied = 0
				}
				prices = append(prices, implied)
			} else {
				prices = append(prices, 0)
			}
		}
	}

	// 2. Colloquial "19块9" / "9元5"
	for _, loc := range colloquialPriceRe.FindAllStringSubmatchIndex(text, -1) {
		if overlapsHandled(loc[0], loc[1]) {
			continue
		}
		yuan, e1 := strconv.ParseFloat(text[loc[2]:loc[3]], 64)
		frac, e2 := strconv.ParseFloat("0."+text[loc[4]:loc[5]], 64)
		if e1 == nil && e2 == nil {
			handledSpans = append(handledSpans, byteSpan{loc[0], loc[1]})
			prices = append(prices, yuan+frac)
		}
	}

	// 3. Sub-yuan ("5毛", "1分钱")
	for _, loc := range subYuanPriceRe.FindAllStringSubmatchIndex(text, -1) {
		if overlapsHandled(loc[0], loc[1]) {
			continue
		}
		if v, err := strconv.ParseFloat(text[loc[2]:loc[3]], 64); err == nil {
			matched := text[loc[0]:loc[1]]
			handledSpans = append(handledSpans, byteSpan{loc[0], loc[1]})
			if strings.Contains(matched, "分") {
				prices = append(prices, v*0.01)
			} else {
				prices = append(prices, v*0.1)
			}
		}
	}

	// 4. Explicit currency-prefixed prices ("¥35", "RMB 20")
	for _, loc := range currencyPrefixPriceRe.FindAllStringSubmatchIndex(text, -1) {
		if overlapsHandled(loc[0], loc[1]) {
			continue
		}
		if v, err := strconv.ParseFloat(text[loc[2]:loc[3]], 64); err == nil {
			handledSpans = append(handledSpans, byteSpan{loc[0], loc[1]})
			prices = append(prices, v)
		}
	}

	// 5. Discount rate ("8折", "85折", "半价", "对折")
	refPrice := itemPrice
	for _, loc := range discountRateRe.FindAllStringSubmatchIndex(text, -1) {
		if overlapsHandled(loc[0], loc[1]) {
			continue
		}
		if rate, err := strconv.ParseFloat(text[loc[2]:loc[3]], 64); err == nil && rate > 0 && rate < 100 {
			handledSpans = append(handledSpans, byteSpan{loc[0], loc[1]})
			mult := rate / 10.0
			if rate >= 10 {
				mult = rate / 100.0
			}
			if refPrice > 0 {
				prices = append(prices, refPrice*mult)
			} else {
				prices = append(prices, 0)
			}
		}
	}
	if strings.Contains(text, "半价") || strings.Contains(text, "对折") {
		if refPrice > 0 {
			prices = append(prices, refPrice*0.5)
		} else {
			prices = append(prices, 0)
		}
	}

	// 6. Chinese small numeral prices ("一块钱", "五元", "两块")
	if cp := parseChineseSmallPrice(text); cp != nil {
		prices = append(prices, *cp)
	}

	// 7. Remaining numeric tokens (suffixed with 元/块/米/刀 OR bare numbers in price context).
	hasPriceCtx := containsAnySubstring(strings.ToLower(text), priceContextWords)
	trimmedNumericOnly := strings.TrimSpace(anyNumberTokenRe.ReplaceAllString(text, "")) == ""

	for _, loc := range anyNumberTokenRe.FindAllStringIndex(text, -1) {
		if overlapsHandled(loc[0], loc[1]) {
			continue
		}
		numStr := text[loc[0]:loc[1]]
		// Ignore long IDs (order_no, item_id, phone numbers >= 7 digits without decimals).
		if !strings.Contains(numStr, ".") && len(numStr) >= 7 {
			continue
		}
		val, err := strconv.ParseFloat(numStr, 64)
		if err != nil {
			continue
		}
		before := text[:loc[0]]
		after := text[loc[1]:]

		// Explicit currency suffix right after number
		afterTrim := strings.TrimLeft(after, " \t")
		isExplicitCurrencySuffix := false
		for _, unit := range []string{"元", "块钱", "块", "米", "大洋", "刀", "rmb", "RMB", "cny", "CNY"} {
			if strings.HasPrefix(afterTrim, unit) {
				isExplicitCurrencySuffix = true
				break
			}
		}
		if isExplicitCurrencySuffix {
			prices = append(prices, val)
			continue
		}

		// Skip clear non-price units ("1个月", "24小时", "30天", "第1步", "v2.0", "1对1", "7*24")
		if nonPriceSuffixRe.MatchString(after) || nonPricePrefixRe.MatchString(before) {
			continue
		}
		if strings.HasSuffix(before, "1对") || strings.HasSuffix(before, "7*") || strings.HasSuffix(before, "7x") || strings.HasSuffix(before, "7×") {
			continue
		}

		// Bare decimal numbers (e.g. "19.9", "25.50") or bare integers in price/bargaining replies
		if strings.Contains(numStr, ".") || trimmedNumericOnly || hasPriceCtx {
			prices = append(prices, val)
		}
	}

	return prices
}

func parseChineseSmallPrice(text string) *float64 {
	cnMap := map[rune]float64{
		'零': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9, '十': 10,
	}
	runes := []rune(text)
	for i := 0; i < len(runes)-1; i++ {
		v, ok := cnMap[runes[i]]
		if !ok {
			continue
		}
		next := runes[i+1]
		// Avoid "一个", "一下", "一起", "一定", "一般", "一直", "元旦"
		if next == '元' || next == '块' {
			if next == '元' && i+2 < len(runes) && runes[i+2] == '旦' {
				continue
			}
			// Check tens like "十五元" or "二十元"
			val := v
			if i > 0 {
				if prev, pOK := cnMap[runes[i-1]]; pOK {
					if runes[i] == '十' && prev >= 1 && prev <= 9 {
						val = prev * 10
					} else if prev == '十' && v >= 1 && v <= 9 {
						val = 10 + v
						if i >= 2 {
							if tens, tOK := cnMap[runes[i-2]]; tOK && tens >= 1 && tens <= 9 {
								val = tens*10 + v
							}
						}
					}
				}
			}
			return &val
		}
		if next == '毛' || next == '角' {
			val := v * 0.1
			return &val
		}
		if next == '分' && i+2 < len(runes) && runes[i+2] == '钱' {
			val := v * 0.01
			return &val
		}
	}
	return nil
}

// SafeFloorReplyTemplate formats a polite, compliant Xianyu floor-price response that strictly quotes >= floorPrice.
func SafeFloorReplyTemplate(floorPrice, itemPrice float64, bargainingAllowed bool) string {
	safeFloor := roundUpCents(floorPrice)
	if safeFloor <= 0 && itemPrice > 0 {
		safeFloor = roundUpCents(itemPrice)
	}
	if safeFloor <= 0 {
		return "亲，本店商品均为实价销售，暂不支持免费赠送或额外议价哦，有需要可以直接在站内拍下～"
	}
	if !bargainingAllowed || (itemPrice > 0 && safeFloor >= roundUpCents(itemPrice)-1e-6) {
		displayPrice := safeFloor
		if itemPrice > 0 {
			displayPrice = roundUpCents(itemPrice)
		}
		return fmt.Sprintf("亲，这款商品当前标价 ¥%.2f 已经是实价啦，小本经营暂不支持议价哦，有需要可以直接拍下，站内快速交付～", displayPrice)
	}
	return fmt.Sprintf("亲，这款商品利润微薄实在没办法再低啦，诚心要的话最低可以给您优惠到 ¥%.2f，需要的话拍下联系我改价哦～", safeFloor)
}

// EnforceBargainingFloorGuardrail deterministically inspects an LLM reply and rewrites it to a safe
// floor-price template if it quotes any price < floorPrice, implicitly agrees to a < floorPrice offer,
// or makes unauthorized freebie/refund promises.
func EnforceBargainingFloorGuardrail(reply string, floorPrice, itemPrice float64, bargainingAllowed bool, intent string, buyerOffer *float64) (safeReply string, triggered bool, reason string) {
	trimmed := strings.TrimSpace(reply)
	safeFloor := roundUpCents(floorPrice)

	if trimmed == "" {
		return SafeFloorReplyTemplate(safeFloor, itemPrice, bargainingAllowed), true, "empty_llm_reply"
	}

	lower := strings.ToLower(trimmed)
	for _, bad := range unauthorizedPromisePhrases {
		if strings.Contains(lower, strings.ToLower(bad)) {
			return SafeFloorReplyTemplate(safeFloor, itemPrice, bargainingAllowed), true, "unauthorized_promise:" + bad
		}
	}

	if safeFloor > 0 {
		quoted := ExtractQuotedPrices(trimmed, math.Max(itemPrice, safeFloor))
		hasValidFloorOrAbove := false
		for _, p := range quoted {
			if p < safeFloor-1e-6 {
				return SafeFloorReplyTemplate(safeFloor, itemPrice, bargainingAllowed), true, fmt.Sprintf("quoted_below_floor:%.2f<%.2f", p, safeFloor)
			}
			if p >= safeFloor-1e-6 {
				hasValidFloorOrAbove = true
			}
		}

		// Catch implicit acceptance when buyer offered < floor (or bargained while bargaining is disabled)
		// without quoting an explicit valid price >= floor or refusing.
		lowballContext := (buyerOffer != nil && *buyerOffer < safeFloor-1e-6) || (intent == IntentBargain && !bargainingAllowed)
		if lowballContext && !hasValidFloorOrAbove {
			if containsAnySubstring(lower, agreementWords) && !containsAnySubstring(lower, refusalWords) {
				return SafeFloorReplyTemplate(safeFloor, itemPrice, bargainingAllowed), true, "implicit_lowball_agreement"
			}
		}
	}

	return trimmed, false, ""
}

var (
	urlStripRe   = regexp.MustCompile(`(?i)(?:https?://[^\s<>"]+|www\.[a-z0-9.-]+\.[a-z]{2,}[^\s<>"]*|\b[a-z0-9-]+\.(?:com|cn|net|org|io|me|cc|xyz|top|vip|shop|app|gg|ru|vn)(?:/[^\s<>"]*)?)`)
	emailStripRe = regexp.MustCompile(`[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`)
	// Match 11-digit mainland mobile numbers ONLY when not embedded inside a longer numeric ID (like 19-digit order_no).
	cnPhoneCandidateRe = regexp.MustCompile(`1[3-9][0-9][\s-]?[0-9]{4}[\s-]?[0-9]{4}`)
	offPlatformRe      = regexp.MustCompile(`(?i)(?:微\s*信|v\s*x|v\s*信|威\s*信|徽\s*信|薇\s*信|加\s*v|加\s*微|\+v|＋v|绿\s*泡泡|企\s*鹅\s*号?|q\s*q\s*号?|扣\s*扣|电\s*报|telegram|whatsapp|私下转|支付宝转账|站外交易|加我好友|扫二维码|扫码加)`)
	apiKeyTokenRe      = regexp.MustCompile(`\bsk-[a-zA-Z0-9_-]{10,}\b`)
)

// SanitizeAICompliance strips banned Xianyu off-platform contact patterns (WeChat/QQ/phone/URLs/emails)
// and applies the compliance rule scanner so auto-replies never trigger platform penalties.
func SanitizeAICompliance(ctx context.Context, store *db.Store, text string) (sanitized string, modified bool) {
	orig := strings.TrimSpace(text)
	if orig == "" {
		return "", false
	}
	cur := orig

	cur = emailStripRe.ReplaceAllString(cur, "站内私信")
	cur = urlStripRe.ReplaceAllString(cur, "站内沟通")
	cur = replaceStandaloneCNPhones(cur, "站内私信")
	cur = offPlatformRe.ReplaceAllString(cur, "站内私信")
	cur = apiKeyTokenRe.ReplaceAllString(cur, "[已脱敏]")

	var scanRes compliance.ScanResult
	if store != nil {
		scanRes, _ = compliance.ScanContentWithStore(ctx, store, "", cur)
	} else {
		scanRes = compliance.ScanContent("", cur)
	}
	if strings.TrimSpace(scanRes.SanitizedDescription) != "" {
		cur = strings.TrimSpace(scanRes.SanitizedDescription)
	}
	cur = strings.TrimSpace(cur)
	return cur, cur != orig
}

func replaceStandaloneCNPhones(s, replacement string) string {
	locs := cnPhoneCandidateRe.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	cursor := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		prevDigit := start > 0 && s[start-1] >= '0' && s[start-1] <= '9'
		nextDigit := end < len(s) && s[end] >= '0' && s[end] <= '9'
		if prevDigit || nextDigit {
			continue
		}
		b.WriteString(s[cursor:start])
		b.WriteString(replacement)
		cursor = end
	}
	if cursor == 0 {
		return s
	}
	b.WriteString(s[cursor:])
	return b.String()
}
