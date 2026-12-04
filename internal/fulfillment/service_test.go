package fulfillment

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestFulfill_AutoResolvesProductConversationPaidAtAndPersistsMessage(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('seller-1', '小店', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-TEXT', '自动发货话术', 'text', '感谢购买 {order_no}，您的兑换码是 DEMO-1234', 1, ?, ?)
	`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	// Insert paid order with NULL product_id, empty conversation_id, and NULL paid_at
	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'XY-AUTO-2001', NULL, 'item-100', '自动发货话术', 'buyer-100', '小红', '', 19.9, 1, 'paid', 'live', 'xianyu', 0, NULL, ?, ?)
	`, accID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	svc.ResolveProduct = func(_ context.Context, _ *db.Order) (*int64, error) {
		v := prodID
		return &v, nil
	}
	svc.ResolveConversation = func(_ context.Context, _ *db.Account, _ *db.Order) (string, error) {
		return "conv-auto-2001", nil
	}

	var sentConvID, sentText string
	svc.SendMessage = func(_ context.Context, _ int64, convID, _ string, text string) error {
		sentConvID = convID
		sentText = text
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		return nil
	}

	rec, err := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err != nil {
		t.Fatalf("Fulfill failed: %v", err)
	}
	if rec.Status != "delivered" || sentConvID != "conv-auto-2001" || !strings.Contains(sentText, "DEMO-1234") {
		t.Fatalf("unexpected delivery: status=%s cid=%q text=%q", rec.Status, sentConvID, sentText)
	}

	// Verify DB persisted product_id, conversation_id, paid_at, outbound message, and chat_conversations
	var dbProdID int64
	var dbConvID, dbPaidAt string
	_ = store.DB.QueryRowContext(ctx, `SELECT product_id, conversation_id, COALESCE(paid_at, '') FROM orders WHERE id = ?`, orderID).Scan(&dbProdID, &dbConvID, &dbPaidAt)
	if dbProdID != prodID || dbConvID != "conv-auto-2001" || dbPaidAt == "" {
		t.Fatalf("expected DB backfill on orders: pid=%d cid=%q paidAt=%q", dbProdID, dbConvID, dbPaidAt)
	}

	var msgExtID, msgDir, msgSource string
	_ = store.DB.QueryRowContext(ctx, `SELECT external_id, direction, source FROM messages WHERE conversation_id = 'conv-auto-2001'`).Scan(&msgExtID, &msgDir, &msgSource)
	if msgExtID != fmt.Sprintf("fulfill-%d", orderID) || msgDir != "out" || msgSource != "auto" {
		t.Fatalf("unexpected persisted outbound message: ext=%q dir=%q source=%q", msgExtID, msgDir, msgSource)
	}

	var convLastDir, convOrderNo string
	_ = store.DB.QueryRowContext(ctx, `SELECT last_message_direction, order_no FROM chat_conversations WHERE conversation_id = 'conv-auto-2001'`).Scan(&convLastDir, &convOrderNo)
	if convLastDir != "out" || convOrderNo != "XY-AUTO-2001" {
		t.Fatalf("unexpected chat_conversations upsert: dir=%q orderNo=%q", convLastDir, convOrderNo)
	}
}

func TestFulfill_ShippedAndHistoryRedlines(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('seller-2', 'Shop2', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-R', 'Rule', 'text', 'hi', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	// 1. Already shipped order MUST NEVER auto-fulfill
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'XY-SHIPPED-1', ?, 'b1', 'c1', 10.0, 1, 'shipped', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	shippedID, _ := res.LastInsertId()

	// 2. History order MUST NEVER auto-fulfill
	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'XY-HIST-1', ?, 'b2', 'c2', 10.0, 1, 'paid', 'history', 'xianyu', 1, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	histID, _ := res.LastInsertId()

	svc := NewService(store)
	var sendCalls atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		sendCalls.Add(1)
		return nil
	}

	if _, err := svc.Fulfill(ctx, shippedID, FulfillOptions{}); err == nil {
		t.Fatalf("REDLINE VIOLATED: shipped order auto-fulfilled without ForceRetry")
	}
	if _, err := svc.Fulfill(ctx, histID, FulfillOptions{}); err == nil {
		t.Fatalf("REDLINE VIOLATED: history order auto-fulfilled")
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("expected 0 send calls for blocked orders, got %d", sendCalls.Load())
	}

	// Explicit ForceRetry on shipped order with no prior delivered record IS allowed
	rec, err := svc.Fulfill(ctx, shippedID, FulfillOptions{ForceRetry: true, BypassSwitches: true})
	if err != nil || rec.Status != "delivered" {
		t.Fatalf("expected ForceRetry on undelivered shipped order to succeed, got rec=%+v err=%v", rec, err)
	}
}

func TestFulfillSkipsSendMessageOnConfirmShipmentRetry(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	_ = store.SetSetting(ctx, "automation_enabled", "true")
	nowStr := db.FormatUTCTime(time.Now().UTC())

	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, enabled, auto_delivery, created_at, updated_at) VALUES ('seller-3', 'Shop3', 1, 1, ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()
	res, _ = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at) VALUES ('SKU-RETRY', 'RetryRule', 'text', '卡密: CODE-9999', 1, ?, ?)`, nowStr, nowStr)
	prodID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, conversation_id, amount, quantity, status, source, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, 'XY-RETRY-1', ?, 'buyer-3', 'conv-retry-1', 12.0, 1, 'paid', 'live', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}
	orderID, _ := res.LastInsertId()

	svc := NewService(store)
	var sendCalls atomic.Int32
	var shipCalls atomic.Int32
	svc.SendMessage = func(_ context.Context, _ int64, _, _, _ string) error {
		sendCalls.Add(1)
		return nil
	}
	svc.ConfirmShipment = func(_ context.Context, _ *db.Account, _ string) error {
		n := shipCalls.Add(1)
		if n == 1 {
			return fmt.Errorf("ORDER_NOT_EXIST: transient error")
		}
		return nil
	}

	// Attempt 1: SendMessage succeeds, ConfirmShipment fails -> status=failed, msg_sent=1
	rec1, err := svc.Fulfill(ctx, orderID, FulfillOptions{})
	if err == nil {
		t.Fatalf("expected attempt 1 to fail on ConfirmShipment")
	}
	if rec1 == nil || rec1.Status != "failed" || !rec1.MsgSent || rec1.ShipConfirmed {
		t.Fatalf("unexpected attempt 1 rec: %+v", rec1)
	}
	if sendCalls.Load() != 1 || shipCalls.Load() != 1 {
		t.Fatalf("expected 1 send and 1 ship call, got send=%d ship=%d", sendCalls.Load(), shipCalls.Load())
	}

	// Attempt 2: Retry -> MUST SKIP SendMessage and succeed on ConfirmShipment
	rec2, err := svc.Fulfill(ctx, orderID, FulfillOptions{ForceRetry: true})
	if err != nil {
		t.Fatalf("expected attempt 2 retry to succeed, got err=%v", err)
	}
	if rec2 == nil || rec2.Status != "delivered" || !rec2.MsgSent || !rec2.ShipConfirmed {
		t.Fatalf("unexpected attempt 2 rec: %+v", rec2)
	}
	if sendCalls.Load() != 1 {
		t.Fatalf("REDLINE VIOLATED: SendMessage was called %d times on ConfirmShipment retry, want 1", sendCalls.Load())
	}
	if shipCalls.Load() != 2 {
		t.Fatalf("expected ConfirmShipment called 2 times, got %d", shipCalls.Load())
	}
}
