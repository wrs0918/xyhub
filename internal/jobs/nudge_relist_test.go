package jobs

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

func TestSendOrderConfirmNudge_DryRunAndLiveSend(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at) VALUES ('seller1', 'Seller', 'unb=1', 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	// Shipped xianyu order with empty conversation_id (should resolve from chat_conversations)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history, shipped_at, created_at, updated_at)
		VALUES (?, 'ORD-SHIPPED-1', 'item-1', 'Test Item', 'buyer-1', 'BuyerOne', '', 29.9, 1, 'shipped', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, nowStr, nowStr, nowStr)
	shippedID, _ := res.LastInsertId()

	// Paid order (should be rejected)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, channel, created_at, updated_at)
		VALUES (?, 'ORD-PAID-1', 'buyer-2', 'conv-2', 19.9, 1, 'paid', 'xianyu', ?, ?)
	`, accID, nowStr, nowStr)
	paidID, _ := res.LastInsertId()

	// Non-xianyu channel order (should be rejected)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, channel, created_at, updated_at)
		VALUES (?, 'ORD-SA-1', 'buyer-3', 'conv-3', 19.9, 1, 'shipped', 'sellauth', ?, ?)
	`, accID, nowStr, nowStr)
	sellauthID, _ := res.LastInsertId()

	// Chat conversation matching ORD-SHIPPED-1
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, role, buyer_id, buyer_nick, order_no, created_at, updated_at)
		VALUES (?, 'conv-resolved-1', 'seller', 'buyer-1', 'BuyerOne', 'ORD-SHIPPED-1', ?, ?)
	`, accID, nowStr, nowStr)

	// 1. Validation failures
	if _, err := SendOrderConfirmNudge(ctx, store, nil, nil, paidID, "", true); err == nil {
		t.Fatalf("expected error for non-shipped order")
	}
	if _, err := SendOrderConfirmNudge(ctx, store, nil, nil, sellauthID, "", true); err == nil {
		t.Fatalf("expected error for non-xianyu order")
	}

	// 2. Dry-run preview with default text
	preview, err := SendOrderConfirmNudge(ctx, store, nil, nil, shippedID, "", true)
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if !preview.DryRun || preview.Sent || preview.NudgeText != DefaultConfirmNudgeText || preview.OrderNo != "ORD-SHIPPED-1" {
		t.Fatalf("unexpected dry-run result: %+v", preview)
	}

	// 3. Dry-run preview with DB setting override
	_ = store.SetSetting(ctx, "confirm_nudge_text", "亲，核验无误请帮忙确认收货哦～")
	preview2, err := SendOrderConfirmNudge(ctx, store, nil, nil, shippedID, "", true)
	if err != nil || preview2.NudgeText != "亲，核验无误请帮忙确认收货哦～" {
		t.Fatalf("expected DB setting nudge text, got %+v err=%v", preview2, err)
	}

	// 4. Live send with mocked sendTextWithIDFn
	origSend := sendTextWithIDFn
	defer func() { sendTextWithIDFn = origSend }()
	var gotConvID, gotReceiverID, gotText string
	sendTextWithIDFn = func(ctx context.Context, connMgr *xianyu.ConnectionManager, accountDBID int64, convID, receiverID, text string) (string, error) {
		gotConvID = convID
		gotReceiverID = receiverID
		gotText = text
		return "srv-msg-nudge-1", nil
	}

	connMgr := xianyu.NewConnectionManager(store, nil, nil)
	guard := xianyu.NewRiskGuard(time.Millisecond, nil)
	liveRes, err := SendOrderConfirmNudge(ctx, store, connMgr, guard, shippedID, "自定义温和提醒", false)
	if err != nil {
		t.Fatalf("live nudge failed: %v", err)
	}
	if liveRes.DryRun || !liveRes.Sent || liveRes.NudgeText != "自定义温和提醒" {
		t.Fatalf("unexpected live result: %+v", liveRes)
	}
	if gotConvID != "conv-resolved-1" || gotReceiverID != "buyer-1" || gotText != "自定义温和提醒" {
		t.Fatalf("unexpected send args: conv=%q recv=%q text=%q", gotConvID, gotReceiverID, gotText)
	}

	// Verify orders.nudge_sent_at & outbound messages row
	var nudgeSentAt sql.NullString
	var savedConvID string
	_ = store.DB.QueryRowContext(ctx, `SELECT nudge_sent_at, conversation_id FROM orders WHERE id = ?`, shippedID).Scan(&nudgeSentAt, &savedConvID)
	if !nudgeSentAt.Valid || nudgeSentAt.String == "" || savedConvID != "conv-resolved-1" {
		t.Fatalf("expected nudge_sent_at and resolved conversation_id saved, got nudge=%v conv=%q", nudgeSentAt, savedConvID)
	}
	var msgContent, msgDir string
	if err := store.DB.QueryRowContext(ctx, `SELECT content, direction FROM messages WHERE external_id = 'srv-msg-nudge-1'`).Scan(&msgContent, &msgDir); err != nil {
		t.Fatalf("expected outbound message row: %v", err)
	}
	if msgDir != "out" || msgContent != "自定义温和提醒" {
		t.Fatalf("unexpected message row: dir=%q content=%q", msgDir, msgContent)
	}
}

func TestRunAutoConfirmNudge_DaytimeAndEligibility(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at) VALUES ('s1', 'S1', 'unb=1', 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	insertOrder := func(orderNo, convID string, shippedAgo time.Duration, isHistory int, alreadyNudged bool, delivered bool) int64 {
		shippedAt := db.FormatUTCTime(nowUTC.Add(-shippedAgo))
		var nudgeAt any
		if alreadyNudged {
			nudgeAt = nowStr
		}
		r, err := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, shipped_at, nudge_sent_at, created_at, updated_at)
			VALUES (?, ?, 'b1', ?, 25, 1, 'shipped', 'live', 'xianyu', ?, ?, ?, ?, ?)
		`, accID, orderNo, convID, isHistory, shippedAt, nudgeAt, shippedAt, shippedAt)
		if err != nil {
			t.Fatalf("insert order %s: %v", orderNo, err)
		}
		oid, _ := r.LastInsertId()
		if delivered {
			_, _ = store.DB.ExecContext(ctx, `
				INSERT INTO fulfillments (order_id, status, mode, delivered_content, ship_confirmed, msg_sent, created_at, updated_at)
				VALUES (?, 'delivered', 'stock', 'code', 1, 1, ?, ?)
			`, oid, shippedAt, shippedAt)
		}
		return oid
	}

	// Eligible: 30h ago, delivered, no recent buyer msg
	insertOrder("ORD-ELIGIBLE", "conv-eligible", 30*time.Hour, 0, false, true)
	// Too new: 5h ago
	insertOrder("ORD-TOO-NEW", "conv-new", 5*time.Hour, 0, false, true)
	// Too old: 100h ago
	insertOrder("ORD-TOO-OLD", "conv-old", 100*time.Hour, 0, false, true)
	// History order
	insertOrder("ORD-HIST", "conv-hist", 30*time.Hour, 1, false, true)
	// Already nudged
	insertOrder("ORD-NUDGED", "conv-nudged", 30*time.Hour, 0, true, true)
	// No delivered fulfillment
	insertOrder("ORD-UNDELIV", "conv-undeliv", 30*time.Hour, 0, false, false)
	// Recent inbound buyer message (30m ago)
	insertOrder("ORD-RECENT-MSG", "conv-recent", 30*time.Hour, 0, false, true)
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, handled, created_at, msg_type, source)
		VALUES (?, 'in-recent-1', 'conv-recent', 'b1', 'in', '请问怎么用？', 0, ?, 'text', 'ws')
	`, accID, db.FormatUTCTime(nowUTC.Add(-30*time.Minute)))

	origSend := sendTextWithIDFn
	defer func() { sendTextWithIDFn = origSend }()
	var sentConvs []string
	sendTextWithIDFn = func(ctx context.Context, connMgr *xianyu.ConnectionManager, accountDBID int64, convID, receiverID, text string) (string, error) {
		sentConvs = append(sentConvs, convID)
		return "msg-" + convID, nil
	}

	s := NewScheduler(&config.Settings{}, store, nil, nil, xianyu.NewRiskGuard(time.Millisecond, nil), nil, xianyu.NewConnectionManager(store, nil, nil))
	cst := time.FixedZone("CST", 8*3600)

	// Nighttime 22:00 CST -> skipped
	if n := s.runAutoConfirmNudge(ctx, time.Date(2026, 12, 6, 22, 0, 0, 0, cst)); n != 0 {
		t.Fatalf("expected 0 nudges at 22:00 CST, got %d", n)
	}
	// Early morning 09:59 CST -> skipped
	if n := s.runAutoConfirmNudge(ctx, time.Date(2026, 12, 6, 9, 59, 0, 0, cst)); n != 0 {
		t.Fatalf("expected 0 nudges at 09:59 CST, got %d", n)
	}
	// Disabled setting -> skipped
	_ = store.SetSetting(ctx, "confirm_nudge_enabled", "false")
	if n := s.runAutoConfirmNudge(ctx, time.Date(2026, 12, 6, 14, 0, 0, 0, cst)); n != 0 {
		t.Fatalf("expected 0 nudges when disabled, got %d", n)
	}
	_ = store.SetSetting(ctx, "confirm_nudge_enabled", "true")

	// Daytime 14:00 CST -> sends ONLY to ORD-ELIGIBLE
	n := s.runAutoConfirmNudge(ctx, time.Date(2026, 12, 6, 14, 0, 0, 0, cst))
	if n != 1 || len(sentConvs) != 1 || sentConvs[0] != "conv-eligible" {
		t.Fatalf("expected 1 nudge to conv-eligible, got n=%d sent=%v", n, sentConvs)
	}
}

func TestRunScheduledRelists_PublishesUnshelvesAndBinds(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)
	pastStr := db.FormatUTCTime(nowUTC.Add(-10 * time.Minute))
	futureStr := db.FormatUTCTime(nowUTC.Add(2 * time.Hour))

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at) VALUES ('s1', 'S1', 'unb=1', 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, active, created_at, updated_at) VALUES ('SKU-R1', 'Relist Prod', 29.9, 'stock', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, product_id, item_id, title, price_cny, status, synced_at, created_at, updated_at)
		VALUES (?, ?, 'old-zombie-1', 'Old Zombie', 29.9, 'online', ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)

	// Due scheduled listing with source_item_id
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, quantity, category_id, image_paths, status, source_item_id, scheduled_at, created_at, updated_at)
		VALUES (?, ?, '【自动秒发】新标题', '全新描述', 29.9, 1, 'cat-1', '[]', 'scheduled', 'old-zombie-1', ?, ?, ?)
	`, prodID, accID, pastStr, nowStr, nowStr)
	dueID, _ := res.LastInsertId()

	// Future scheduled listing (should NOT run yet)
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO listings (product_id, account_id, title, description, price, quantity, category_id, image_paths, status, scheduled_at, created_at, updated_at)
		VALUES (?, ?, 'Future Title', 'Future Desc', 39.9, 1, 'cat-1', '[]', 'scheduled', ?, ?, ?)
	`, prodID, accID, futureStr, nowStr, nowStr)
	futureID, _ := res.LastInsertId()

	origPub := publishItemFn
	origUnshelve := unshelveItemFn
	defer func() {
		publishItemFn = origPub
		unshelveItemFn = origUnshelve
	}()

	var unshelvedIDs []string
	publishItemFn = func(ctx context.Context, cookie string, input xianyu.PublishInput, opts *xianyu.MTOPOptions) *xianyu.PublishResult {
		return &xianyu.PublishResult{Success: true, ItemID: "new-fresh-999", EffectiveQuantity: 1}
	}
	unshelveItemFn = func(ctx context.Context, cookie, itemID string, opts *xianyu.MTOPOptions) *xianyu.ItemMutationResult {
		unshelvedIDs = append(unshelvedIDs, itemID)
		return &xianyu.ItemMutationResult{Success: true}
	}

	s := NewScheduler(&config.Settings{}, store, nil, nil, xianyu.NewRiskGuard(time.Millisecond, nil), nil, nil)
	count := s.runScheduledRelists(ctx)
	if count != 1 {
		t.Fatalf("expected 1 scheduled listing published, got %d", count)
	}
	if len(unshelvedIDs) != 1 || unshelvedIDs[0] != "old-zombie-1" {
		t.Fatalf("expected old-zombie-1 unshelved, got %v", unshelvedIDs)
	}

	// Verify listing statuses
	var dueStatus, dueItemID, futureStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT status, item_id FROM listings WHERE id = ?`, dueID).Scan(&dueStatus, &dueItemID)
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM listings WHERE id = ?`, futureID).Scan(&futureStatus)
	if dueStatus != "published" || dueItemID != "new-fresh-999" || futureStatus != "scheduled" {
		t.Fatalf("unexpected listing states: due=(%s,%s) future=%s", dueStatus, dueItemID, futureStatus)
	}

	// Verify old platform_item offline + relisted_item_id, and new platform_item online + bound to product_id
	var oldStatus, oldRelisted string
	_ = store.DB.QueryRowContext(ctx, `SELECT status, relisted_item_id FROM platform_items WHERE item_id = 'old-zombie-1'`).Scan(&oldStatus, &oldRelisted)
	if oldStatus != "offline" || oldRelisted != "new-fresh-999" {
		t.Fatalf("unexpected old item state: status=%s relisted=%s", oldStatus, oldRelisted)
	}
	var newProdID sql.NullInt64
	var newStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT product_id, status FROM platform_items WHERE item_id = 'new-fresh-999'`).Scan(&newProdID, &newStatus)
	if !newProdID.Valid || newProdID.Int64 != prodID || newStatus != "online" {
		t.Fatalf("unexpected new item state: prodID=%v status=%s", newProdID, newStatus)
	}
}

func TestPickRateTemplate(t *testing.T) {
	if got := pickRateTemplate(""); got == "" {
		t.Fatalf("expected non-empty fallback template")
	}
	if got := pickRateTemplate("好评！ "); got != "好评！" {
		t.Fatalf("expected trimmed single template, got %q", got)
	}
	allowed := map[string]bool{"感谢支持！": true, "交易愉快！": true, "欢迎下次光临！": true}
	for i := 0; i < 20; i++ {
		got := pickRateTemplate("感谢支持！ | 交易愉快！\n欢迎下次光临！")
		if !allowed[got] {
			t.Fatalf("unexpected picked template: %q", got)
		}
	}
}

func TestTryCookieCloudAutoHeal(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	origPull := pullCookieCloudFn
	defer func() { pullCookieCloudFn = origPull }()
	called := 0
	pullCookieCloudFn = func(ctx context.Context, store *db.Store, connMgr *xianyu.ConnectionManager, guard *xianyu.RiskGuard, serverURL, uuidStr, password string) (*xianyu.CookieCloudSyncResult, error) {
		called++
		return &xianyu.CookieCloudSyncResult{Success: true, AccountID: "12345", CookiesMerged: 5}, nil
	}

	s := NewScheduler(&config.Settings{}, store, nil, nil, nil, nil, nil)
	if s.tryCookieCloudAutoHeal(ctx) || called != 0 {
		t.Fatalf("expected auto-heal skipped when unconfigured")
	}

	_ = store.SetSetting(ctx, "cookiecloud_enabled", "true")
	_ = store.SetSetting(ctx, "cookiecloud_url", "https://cc.example.com")
	_ = store.SetSetting(ctx, "cookiecloud_uuid", "uuid1234")
	_ = store.SetSetting(ctx, "cookiecloud_password", "pass1234")

	if !s.tryCookieCloudAutoHeal(ctx) || called != 1 {
		t.Fatalf("expected auto-heal called once and succeeded, called=%d", called)
	}
}

func TestConfirmNudge_BuyerNickPlaceholderParity(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, created_at, updated_at) VALUES ('acc-nudge-p', 'Shop', 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, created_at, updated_at) VALUES ('SKU-NP', '月卡规则', ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, shipped_at, created_at, updated_at)
		VALUES (?, 'ORD-NUDGE-NICK', ?, '月卡会员', 'b-nick-1', '闲鱼小李', 'conv-nudge-p', 19.9, 2, 'shipped', 'xianyu', ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	ordID, _ := res.LastInsertId()

	out, err := SendOrderConfirmNudge(ctx, store, nil, nil, ordID, "{{buyer_nick}}您好，您的订单{{order_no}}（{{item_title}} ×{{quantity}}）请确认收货哟～", true)
	if err != nil {
		t.Fatalf("SendOrderConfirmNudge dryRun failed: %v", err)
	}
	want := "闲鱼小李您好，您的订单ORD-NUDGE-NICK（月卡会员 ×2）请确认收货哟～"
	if out.NudgeText != want {
		t.Fatalf("NudgeText = %q, want %q", out.NudgeText, want)
	}
}
