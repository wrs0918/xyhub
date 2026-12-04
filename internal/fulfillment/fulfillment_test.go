package fulfillment

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestFulfillment_StockFIFOIdempotencyAndJitter(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "message_jitter_enabled", "true")

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('seller1', 'Shop', 1, 1, ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, warranty_type, created_at, updated_at)
		VALUES ('SKU-STOCK', 'Pro Key', 'stock', '您的卡密：{content}', 1, 'none', ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Insert 2 FIFO inventory items
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, 'CARD-FIRST-001', ?)`, prodID, nowStr)
	_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, 'CARD-SECOND-002', ?)`, prodID, nowStr)

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, 'XY-ORD-1001', ?, 'item1', 'Pro Key 30D', 'buyer1', 'Alice', 'conv-1', 50.0, 1, 'paid', 'xianyu', ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	var sendCalls, shipCalls atomic.Int32
	var lastSentText string
	var textMu sync.Mutex

	svc.SendMessage = func(ctx context.Context, accountID int64, convID, buyerID, text string) error {
		sendCalls.Add(1)
		textMu.Lock()
		lastSentText = text
		textMu.Unlock()
		return nil
	}
	svc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
		shipCalls.Add(1)
		return nil
	}

	// Hammer concurrently with 8 goroutines -> must deliver exactly once!
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, err := svc.Fulfill(ctx, orderID, FulfillOptions{})
			if err != nil {
				t.Errorf("concurrent fulfill failed: %v", err)
				return
			}
			if rec.Status != "delivered" {
				t.Errorf("expected delivered, got %s", rec.Status)
			}
		}()
	}
	wg.Wait()

	if sendCalls.Load() != 1 || shipCalls.Load() != 1 {
		t.Fatalf("expected 1 send & 1 ship call, got send=%d ship=%d", sendCalls.Load(), shipCalls.Load())
	}

	// Verify FIFO: first card consumed with SHA-256 hash, second still untouched
	var consumedCount int
	var contentHash string
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumedCount)
	_ = store.DB.QueryRowContext(ctx, `SELECT content_hash FROM inventory_items WHERE order_id = ?`, orderID).Scan(&contentHash)
	if consumedCount != 1 {
		t.Fatalf("expected 1 consumed inventory item, got %d", consumedCount)
	}
	if len(contentHash) != 64 {
		t.Fatalf("expected 64-char SHA-256 content_hash, got %q", contentHash)
	}

	// Verify jitter wrapped message without mutating credential
	if !strings.Contains(lastSentText, "您的卡密：CARD-FIRST-001") {
		t.Fatalf("credential altered in jittered message: %s", lastSentText)
	}
	if !strings.Contains(lastSentText, "[回执 #") {
		t.Fatalf("missing jitter receipt footer: %s", lastSentText)
	}
}

func TestApplyJitter_DisabledPreservesExactBody(t *testing.T) {
	body := "user@example.com:Pass!1234"
	if got := ApplyJitter(body, "ord-1", time.Now(), false); got != body {
		t.Fatalf("disabled jitter modified body: got %q", got)
	}
	j1 := ApplyJitter(body, "ord-1", time.Now(), true)
	j2 := ApplyJitter(body, "ord-1", time.Now(), true)
	if !strings.Contains(j1, body) || !strings.Contains(j2, body) {
		t.Fatalf("jitter altered credentials")
	}
	if j1 == j2 {
		t.Fatalf("expected unique receipt hashes across calls, got identical %q", j1)
	}
}

func TestBuildEvidencePack(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc1', 'Shop', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, description, warranty_type, created_at, updated_at) VALUES ('SKU1', 'AI Tool 30D', '仅保首次登录', 'first_login', ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, paid_at, shipped_at, created_at, updated_at)
		VALUES (?, 'XY-DISP-99', ?, 'AI Tool 30D', 'b1', 'DisputeBuyer', 'conv-99', 88.5, 1, 'refunding', 'xianyu', ?, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, mode, external_order_id, delivered_content, created_at, updated_at)
		VALUES (?, 'delivered', 'supplier', 'UP-EXT-777', 'account:pass123', ?, ?)
	`, orderID, nowStr, nowStr)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, sender_nick, direction, content, created_at)
		VALUES (?, 'm1', 'conv-99', 'acc1', 'Shop', 'out', '您好，凭证：account:pass123', ?)
	`, accID, nowStr)

	pack, err := BuildEvidencePack(ctx, store, orderID)
	if err != nil {
		t.Fatalf("BuildEvidencePack error: %v", err)
	}
	if pack.OrderNo != "XY-DISP-99" || len(pack.Messages) != 1 {
		t.Fatalf("unexpected evidence pack: %+v", pack)
	}
	for _, mustContain := range []string{
		"XY-DISP-99",
		"UP-EXT-777",
		"仅保首登",
		"CST ",
		"消费者权益保护法",
		"account:pass123",
	} {
		if !strings.Contains(pack.MarkdownSummary, mustContain) {
			t.Errorf("evidence markdown missing %q:\n%s", mustContain, pack.MarkdownSummary)
		}
	}
}
