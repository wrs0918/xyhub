package db

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"testing"
	"testing/quick"
)

func TestDedupFloat64CorruptedOrders_RealRegression(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	// Verify exact float64 corruption relationship for the reported order.
	const exactNo = "5127635378241018940"
	const roundedNo = "5127635378241018880"
	gotRounded, corruptible := Float64RoundedOrderNo(exactNo)
	if !corruptible || gotRounded != roundedNo {
		t.Fatalf("Float64RoundedOrderNo(%q) = (%q, %v), want (%q, true)", exactNo, gotRounded, corruptible, roundedNo)
	}
	if _, corr := Float64RoundedOrderNo(roundedNo); corr {
		t.Fatalf("Float64RoundedOrderNo(%q) should not be corruptible", roundedNo)
	}

	nowStr := FormatUTCTime(NowUTC())
	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-1', 'Seller', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	res, err = store.DB.ExecContext(ctx, `INSERT INTO products (sku_code, name, created_at, updated_at) VALUES ('ZOOM-1M', 'Zoom Pro 1个月独享账号', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Insert corrupted twin row (with product_id, paid_at, and fulfillment cost_cny).
	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, buyer_id, buyer_nick, item_title, amount, quantity, status, channel, paid_at, created_at, updated_at)
		VALUES (?, ?, ?, 'buyer-1', '传播幸福者', 'Zoom Pro 1个月独享账号', 39.90, 1, 'shipped', 'xianyu', ?, ?, ?)
	`, accID, roundedNo, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert corrupted order: %v", err)
	}
	corruptedID, _ := res.LastInsertId()

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, mode, external_order_id, delivered_content, ship_confirmed, msg_sent, cost_cny, created_at, updated_at)
		VALUES (?, 'delivered', 'supplier', 'ps-ord-1', 'zoom-account@example.com', 1, 1, 6.75, ?, ?)
	`, corruptedID, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert corrupted fulfillment: %v", err)
	}

	// Insert exact 19-digit order row (missing product_id and fulfillment).
	res, err = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, buyer_id, buyer_nick, item_title, amount, quantity, status, channel, order_created_at, created_at, updated_at)
		VALUES (?, ?, 'buyer-1', '传播幸福者', 'Zoom Pro 1个月独享账号', 39.90, 1, 'paid', 'xianyu', ?, ?, ?)
	`, accID, exactNo, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert exact order: %v", err)
	}
	exactID, _ := res.LastInsertId()

	// Insert chat_conversation pointing to corrupted order_no.
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, buyer_id, buyer_nick, order_no, created_at, updated_at)
		VALUES (?, 'conv-1', 'buyer-1', '传播幸福者', ?, ?, ?)
	`, accID, roundedNo, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert conversation: %v", err)
	}

	merged, err := DedupFloat64CorruptedOrders(ctx, store.DB)
	if err != nil {
		t.Fatalf("DedupFloat64CorruptedOrders error: %v", err)
	}
	if merged != 1 {
		t.Fatalf("merged = %d, want 1", merged)
	}

	// Only the exact order row should remain, with merged status/product_id/fulfillment.
	var count int
	if err := store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("orders count = %d (err=%v), want 1", count, err)
	}
	var gotNo, gotStatus string
	var gotProdID int64
	if err := store.DB.QueryRowContext(ctx, `SELECT order_no, status, product_id FROM orders WHERE id = ?`, exactID).Scan(&gotNo, &gotStatus, &gotProdID); err != nil {
		t.Fatalf("query merged order: %v", err)
	}
	if gotNo != exactNo || gotStatus != "shipped" || gotProdID != prodID {
		t.Fatalf("merged order mismatch: no=%s status=%s prodID=%d", gotNo, gotStatus, gotProdID)
	}

	// Fulfillment should have moved to exactID with cost_cny intact.
	var gotCost float64
	var gotDelivered string
	if err := store.DB.QueryRowContext(ctx, `SELECT cost_cny, delivered_content FROM fulfillments WHERE order_id = ?`, exactID).Scan(&gotCost, &gotDelivered); err != nil {
		t.Fatalf("query merged fulfillment: %v", err)
	}
	if gotCost != 6.75 || gotDelivered != "zoom-account@example.com" {
		t.Fatalf("merged fulfillment mismatch: cost=%v delivered=%q", gotCost, gotDelivered)
	}

	// chat_conversations should now point to exactNo.
	var convOrderNo string
	if err := store.DB.QueryRowContext(ctx, `SELECT order_no FROM chat_conversations WHERE conversation_id = 'conv-1'`).Scan(&convOrderNo); err != nil || convOrderNo != exactNo {
		t.Fatalf("chat_conversations.order_no = %q (err=%v), want %q", convOrderNo, err, exactNo)
	}

	// Idempotency: running a second time must be a no-op.
	merged2, err := DedupFloat64CorruptedOrders(ctx, store.DB)
	if err != nil || merged2 != 0 {
		t.Fatalf("second run merged = %d (err=%v), want 0", merged2, err)
	}
}

func TestDedupFloat64CorruptedOrders_LoneOrderViaChatConversation(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	const exactNo = "3316615754123013598"
	roundedNo, ok := Float64RoundedOrderNo(exactNo)
	if !ok {
		t.Fatalf("expected %s to be corruptible", exactNo)
	}

	nowStr := FormatUTCTime(NowUTC())
	res, _ := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('acc-2', 'S2', ?, ?)`, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	res, _ = store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, conversation_id, amount, status, created_at, updated_at)
		VALUES (?, ?, 'conv-lone', 29.9, 'shipped', ?, ?)
	`, accID, roundedNo, nowStr, nowStr)
	orderID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO fulfillments (order_id, status, error, created_at, updated_at)
		VALUES (?, 'failed', 'ORDER_NOT_EXIST::订单不存在', ?, ?)
	`, orderID, nowStr, nowStr)

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO chat_conversations (account_id, conversation_id, order_no, created_at, updated_at)
		VALUES (?, 'conv-lone', ?, ?, ?)
	`, accID, exactNo, nowStr, nowStr)

	merged, err := DedupFloat64CorruptedOrders(ctx, store.DB)
	if err != nil || merged != 1 {
		t.Fatalf("DedupFloat64CorruptedOrders = (%d, %v), want (1, nil)", merged, err)
	}
	var gotNo, fStatus string
	_ = store.DB.QueryRowContext(ctx, `SELECT order_no FROM orders WHERE id = ?`, orderID).Scan(&gotNo)
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM fulfillments WHERE order_id = ?`, orderID).Scan(&fStatus)
	if gotNo != exactNo || fStatus != "delivered" {
		t.Fatalf("lone repair mismatch: order_no=%s fulfillment_status=%s", gotNo, fStatus)
	}
}

func TestProperty_19DigitOrderID_JSONRoundtripAndDBDedup(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	nowStr := FormatUTCTime(NowUTC())
	res, err := store.DB.ExecContext(ctx, `INSERT INTO accounts (account_id, nickname, created_at, updated_at) VALUES ('prop-acc', 'Prop', ?, ?)`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	// Property: For any 19-digit order ID in [1e18, 9e18] that loses precision in float64:
	// 1. JSON decode with UseNumber() preserves the exact 19-digit string.
	// 2. Inserting exact + float64-rounded twin into SQLite and running DedupFloat64CorruptedOrders
	//    eliminates the twin, preserves exact ID & fulfillment cost, and is idempotent.
	prop := func(seed uint64, amountCents uint16, costCents uint16) bool {
		// Map seed into [1_000_000_000_000_000_000, 8_999_999_999_999_999_999]
		n := int64(1_000_000_000_000_000_000 + (seed % 7_999_999_999_999_999_999))
		// Ensure it is not already a multiple of 1024 so float64(n) != n
		if n%1024 == 0 {
			n += 60
		}
		exactStr := strconv.FormatInt(n, 10)
		roundedStr, ok := Float64RoundedOrderNo(exactStr)
		if !ok || roundedStr == exactStr {
			return false
		}

		// 1. JSON roundtrip with UseNumber() must preserve exact 19-digit ID.
		rawJSON := fmt.Sprintf(`{"orderId": %s}`, exactStr)
		var decoded map[string]any
		dec := json.NewDecoder(bytes.NewReader([]byte(rawJSON)))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err != nil {
			return false
		}
		num, isNum := decoded["orderId"].(json.Number)
		if !isNum || num.String() != exactStr {
			return false
		}

		// Clean tables for this trial
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM fulfillments`)
		_, _ = store.DB.ExecContext(ctx, `DELETE FROM orders`)

		amount := float64(amountCents%50000+100) / 100.0
		cost := float64(costCents%10000+10) / 100.0

		// Insert exact & corrupted twins
		_, err1 := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, buyer_id, amount, status, created_at, updated_at)
			VALUES (?, ?, 'b-prop', ?, 'paid', ?, ?)
		`, accID, exactStr, amount, nowStr, nowStr)
		r2, err2 := store.DB.ExecContext(ctx, `
			INSERT INTO orders (account_id, order_no, buyer_id, amount, status, created_at, updated_at)
			VALUES (?, ?, 'b-prop', ?, 'shipped', ?, ?)
		`, accID, roundedStr, amount, nowStr, nowStr)
		if err1 != nil || err2 != nil {
			return false
		}
		corID, _ := r2.LastInsertId()
		_, _ = store.DB.ExecContext(ctx, `
			INSERT INTO fulfillments (order_id, status, mode, cost_cny, created_at, updated_at)
			VALUES (?, 'delivered', 'manual', ?, ?, ?)
		`, corID, cost, nowStr, nowStr)

		merged, err := DedupFloat64CorruptedOrders(ctx, store.DB)
		if err != nil || merged != 1 {
			return false
		}

		var cnt int
		var keptNo string
		var keptCost float64
		if err := store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`).Scan(&cnt); err != nil || cnt != 1 {
			return false
		}
		if err := store.DB.QueryRowContext(ctx, `SELECT o.order_no, f.cost_cny FROM orders o JOIN fulfillments f ON f.order_id = o.id`).Scan(&keptNo, &keptCost); err != nil {
			return false
		}
		if keptNo != exactStr || keptCost != cost {
			return false
		}

		// Idempotency check
		mergedAgain, err := DedupFloat64CorruptedOrders(ctx, store.DB)
		return err == nil && mergedAgain == 0
	}

	cfg := &quick.Config{
		MaxCount: 60,
		Rand:     rand.New(rand.NewSource(42)),
	}
	if err := quick.Check(prop, cfg); err != nil {
		t.Fatalf("19-digit order ID property failed: %v", err)
	}
}
