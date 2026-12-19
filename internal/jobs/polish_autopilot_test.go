package jobs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestRunScatteredAutoPolish_WindowCapAndRiskPause(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	loc := time.FixedZone("CST", 8*3600)
	nowUTC := time.Date(2026, 12, 19, 22, 30, 0, 0, loc).UTC() // 22:30 CST (inside active window <=22:30, past all slots)
	nowStr := db.FormatUTCTime(nowUTC)

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_polish, keepalive_status, created_at, updated_at)
		VALUES ('acc-p', 'PolishShop', 'unb=1; _m_h5_tk=tok_1', 'personal', 1, 1, 'ok', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	for i := 1; i <= 5; i++ {
		_, err := store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (account_id, item_id, title, price_cny, status, created_at, updated_at)
			VALUES (?, ?, ?, 19.9, 'online', ?, ?)
		`, accID, fmt.Sprintf("p-item-%d", i), fmt.Sprintf("Item %d", i), nowStr, nowStr)
		if err != nil {
			t.Fatalf("insert item %d: %v", i, err)
		}
	}

	var calls []string
	sched := NewScheduler(&config.Settings{}, store, nil, nil, nil, nil, nil)
	sched.polishNowFn = func() time.Time { return nowUTC }
	sched.polishItemFn = func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		calls = append(calls, itemID)
		return &xianyu.ItemMutationResult{Success: true, Message: "ok"}
	}

	// 1. Outside active window (03:00 CST) -> 0 polished
	sched.polishNowFn = func() time.Time {
		return time.Date(2026, 12, 19, 3, 0, 0, 0, loc).UTC()
	}
	if n := sched.runScatteredAutoPolish(ctx); n != 0 || len(calls) != 0 {
		t.Fatalf("expected 0 polished outside active window, got %d calls=%v", n, calls)
	}

	// 2. Inside active window (22:00 CST) -> ONLY 1 polished immediately because per-account gap blocks 2nd item in same tick!
	sched.polishNowFn = func() time.Time { return nowUTC }
	if n := sched.runScatteredAutoPolish(ctx); n != 1 || len(calls) != 1 {
		t.Fatalf("expected 1 polished per tick under account gap, got %d calls=%v", n, calls)
	}

	// 3. Immediately calling again within gap -> 0 polished
	if n := sched.runScatteredAutoPolish(ctx); n != 0 {
		t.Fatalf("expected 0 polished inside 15-45m randomized gap, got %d", n)
	}

	// 4. Daily cap enforcement: set polish_daily_cap=1 and advance clock by 20m (use 22:30 slot for test item via helper)
	_ = store.SetSetting(ctx, "polish_daily_cap", "1")
	sched.mu.Lock()
	sched.polishNextInterval[accID] = 10 * time.Minute
	sched.mu.Unlock()
	// Advance to next day 22:30 CST is clean for step 5; check cap on same day at 22:30 CST after clearing lastPolishAt.
	sched.mu.Lock()
	delete(sched.lastPolishAt, accID)
	sched.mu.Unlock()
	if n := sched.runScatteredAutoPolish(ctx); n != 0 {
		t.Fatalf("expected 0 polished when daily cap reached, got %d", n)
	}

	// 5. Raise daily cap and simulate RGV587 risk signal -> MUST auto-pause polish for 24h
	_ = store.SetSetting(ctx, "polish_daily_cap", "20")
	sched.polishItemFn = func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		return &xianyu.ItemMutationResult{
			Success: false,
			Message: "触发滑块风控",
			Raw:     &xianyu.MTOPResult{Ret: []string{"FAIL_SYS_USER_VALIDATE::RGV587"}},
		}
	}
	if n := sched.runScatteredAutoPolish(ctx); n != 0 {
		t.Fatalf("expected 0 success on RGV587, got %d", n)
	}
	if !sched.isPolishRiskPaused(ctx, accID, nowUTC.Add(1*time.Minute)) {
		t.Fatalf("expected polish_risk_paused_until to be active for 24h after RGV587")
	}
}
