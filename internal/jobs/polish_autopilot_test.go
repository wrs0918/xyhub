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

func TestRunScatteredAutoPolish_HonorsConfiguredHoursAndCalendarDay(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	loc := time.FixedZone("CST", 8*3600)
	todayCST := "2026-12-24"
	configuredHours := []int{10, 15}
	_ = store.SetSetting(ctx, "polish_hours", "10,15")

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, auto_polish, keepalive_status, created_at, updated_at)
		VALUES ('acc-cal', 'CalShop', 'unb=1; _m_h5_tk=tok_1', 'personal', 1, 1, 'ok', '2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Find an item whose slot falls in hour 10 (not 15), and verify slot hour is strictly in configuredHours.
	var itemID string
	var slotMin int
	for i := 1; i <= 100; i++ {
		cand := fmt.Sprintf("cal-item-%d", i)
		sm := polishSlotMinuteCST(todayCST, accID, cand, configuredHours)
		hr := sm / 60
		if hr != 10 && hr != 15 {
			t.Fatalf("polishSlotMinuteCST hour %d not in configuredHours %v", hr, configuredHours)
		}
		if hr == 10 && itemID == "" {
			itemID = cand
			slotMin = sm
		}
	}
	if itemID == "" {
		t.Fatal("failed to pick item with slot in 10:xx")
	}

	// Polished yesterday 14:00 CST (only 20h before 10:00 CST today, strictly inside old 20h window if checked at 09:50).
	yesterday14 := db.FormatUTCTime(time.Date(2026, 12, 23, 14, 0, 0, 0, loc).UTC())
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, polished_at, created_at, updated_at)
		VALUES (?, ?, 'Cal Item', 19.9, 'online', ?, '2026-12-20T00:00:00Z', '2026-12-23T06:00:00Z')
	`, accID, itemID, yesterday14)
	if err != nil {
		t.Fatalf("insert item: %v", err)
	}

	var calls []string
	sched := NewScheduler(&config.Settings{}, store, nil, nil, nil, nil, nil)
	sched.polishItemFn = func(ctx context.Context, cookie, id string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		calls = append(calls, id)
		return &xianyu.ItemMutationResult{Success: true, Message: "ok"}
	}

	// 1. One minute before its slot in configured hour 10 -> must NOT polish.
	beforeUTC := time.Date(2026, 12, 24, slotMin/60, slotMin%60, 0, 0, loc).Add(-time.Minute).UTC()
	sched.polishNowFn = func() time.Time { return beforeUTC }
	if n := sched.runScatteredAutoPolish(ctx); n != 0 || len(calls) != 0 {
		t.Fatalf("expected 0 polished before slot %02d:%02d CST, got %d (%v)", slotMin/60, slotMin%60, n, calls)
	}

	// 2. At exact slot minute -> MUST polish even though yesterday's polish was < 21h ago (different CST calendar day).
	atSlotUTC := time.Date(2026, 12, 24, slotMin/60, slotMin%60, 0, 0, loc).UTC()
	sched.polishNowFn = func() time.Time { return atSlotUTC }
	if n := sched.runScatteredAutoPolish(ctx); n != 1 || len(calls) != 1 || calls[0] != itemID {
		t.Fatalf("expected %s polished at %02d:%02d CST, got %d (%v)", itemID, slotMin/60, slotMin%60, n, calls)
	}

	// 3. Re-running later on the same CST day -> must NOT polish again.
	sched.mu.Lock()
	delete(sched.lastPolishAt, accID)
	sched.mu.Unlock()
	sched.polishNowFn = func() time.Time { return time.Date(2026, 12, 24, 16, 0, 0, 0, loc).UTC() }
	if n := sched.runScatteredAutoPolish(ctx); n != 0 {
		t.Fatalf("expected 0 polished on same CST day after already polished, got %d", n)
	}
}
