package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

var defaultEscalationIntervals = []time.Duration{
	0,
	20 * time.Minute,
	60 * time.Minute,
	4 * time.Hour,
}

type alertState struct {
	count      int
	lastSentAt time.Time
}

// AlertGuard deduplicates repeated alerts per key using escalating cooldown intervals
// (0m, 20m, 60m, 4h) until Reset is called upon recovery.
type AlertGuard struct {
	mu        sync.Mutex
	states    map[string]*alertState
	intervals []time.Duration
	nowFn     func() time.Time
}

// NewAlertGuard constructs an AlertGuard with default escalating intervals (0m, 20m, 60m, 4h).
func NewAlertGuard() *AlertGuard {
	return &AlertGuard{
		states:    make(map[string]*alertState),
		intervals: defaultEscalationIntervals,
		nowFn:     time.Now,
	}
}

// ShouldSend returns true if an alert for key should be dispatched now, updating internal
// escalation state. Returns false if still within the current cooldown window.
func (g *AlertGuard) ShouldSend(key string) bool {
	if g == nil {
		return true
	}
	k := strings.TrimSpace(key)
	if k == "" {
		k = "default"
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.nowFn()
	st, exists := g.states[k]
	if !exists {
		g.states[k] = &alertState{
			count:      1,
			lastSentAt: now,
		}
		return true
	}

	idx := st.count
	if idx >= len(g.intervals) {
		idx = len(g.intervals) - 1
	}
	if idx < 0 {
		idx = 0
	}
	cooldown := g.intervals[idx]
	if now.Sub(st.lastSentAt) < cooldown {
		return false
	}

	st.count++
	st.lastSentAt = now
	return true
}

// Reset clears the escalation state for key so future alerts fire immediately.
func (g *AlertGuard) Reset(key string) {
	if g == nil {
		return
	}
	k := strings.TrimSpace(key)
	if k == "" {
		k = "default"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.states, k)
}

func (s *Service) alertGuard() *AlertGuard {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.guard == nil {
		s.guard = NewAlertGuard()
	}
	return s.guard
}

func extractAccountKeyFromMarkdown(markdown string) string {
	for _, line := range strings.Split(markdown, "\n") {
		clean := strings.TrimSpace(strings.TrimLeft(line, ">*- "))
		for _, prefix := range []string{"账号：", "账号:"} {
			if strings.HasPrefix(clean, prefix) {
				if val := strings.TrimSpace(strings.TrimPrefix(clean, prefix)); val != "" {
					return val
				}
			}
		}
	}
	return "default"
}

func (s *Service) enrichAccountRiskMarkdown(ctx context.Context, accountKey, markdown string) string {
	if s == nil || s.Store == nil {
		return markdown
	}

	var b [16]byte
	tok := ""
	if _, err := rand.Read(b[:]); err == nil {
		tok = hex.EncodeToString(b[:])
	}

	if tok != "" && s.Store.DB != nil {
		var accountDBID int64
		if accountKey != "" && accountKey != "default" {
			if qErr := s.Store.Reader().QueryRowContext(ctx, `
				SELECT id FROM accounts WHERE nickname = ? OR account_id = ? LIMIT 1
			`, accountKey, accountKey).Scan(&accountDBID); qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				slog.Warn("lookup account for relogin token failed", "account_key", accountKey, "error", qErr)
			}
		}
		now := db.NowUTC()
		if _, err := s.Store.DB.ExecContext(ctx, `
			INSERT INTO relogin_tokens (token, account_id, qr_session_json, status, expires_at, created_at)
			VALUES (?, ?, '', 'pending', ?, ?)
		`, tok, accountDBID, db.FormatUTCTime(now.Add(24*time.Hour)), db.FormatUTCTime(now)); err != nil {
			slog.Warn("persist relogin_token failed", "account_id", accountDBID, "error", err)
			tok = ""
		}
	}

	var extra strings.Builder
	extra.WriteString(markdown)

	publicBaseURL, _, _ := s.Store.GetSetting(ctx, "public_base_url", "")
	publicBaseURL = strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	if publicBaseURL != "" && tok != "" {
		extra.WriteString(fmt.Sprintf("\n\n[👉 手机免电脑一键重登](%s/m/relogin?token=%s)", publicBaseURL, tok))
	}
	extra.WriteString("\n\n💡 电脑不在身边？直接在企业微信向本机器人回复「重登」即可在手机端一键唤起闲鱼恢复登录！")
	return extra.String()
}

// NotifyAccountRecovered resets the AlertGuard escalation cooldown for the recovered account
// and sends a recovery notification.
func (s *Service) NotifyAccountRecovered(ctx context.Context, accountKey, nickname string, fulfilledCount int) (bool, string) {
	if s == nil {
		return false, "通知服务未初始化"
	}
	guard := s.alertGuard()
	if strings.TrimSpace(accountKey) != "" {
		guard.Reset(accountKey)
	}
	if strings.TrimSpace(nickname) != "" && nickname != accountKey {
		guard.Reset(nickname)
	}

	displayName := strings.TrimSpace(nickname)
	if displayName == "" {
		displayName = strings.TrimSpace(accountKey)
	}
	if displayName == "" {
		displayName = "闲鱼账号"
	}

	cst := time.FixedZone("CST", 8*3600)
	var sb strings.Builder
	sb.WriteString("**✅ 闲鱼账号已恢复上线**\n")
	sb.WriteString(fmt.Sprintf("> 账号：%s\n", displayName))
	if fulfilledCount > 0 {
		sb.WriteString(fmt.Sprintf("> 自动补发订单：%d 笔\n", fulfilledCount))
	}
	sb.WriteString(fmt.Sprintf("> 恢复时间：%s", time.Now().In(cst).Format("2006-01-02 15:04:05")))

	return s.Send(ctx, "account_recovered", "✅ 闲鱼账号已恢复上线", sb.String(), true)
}
