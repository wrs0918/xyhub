package fulfillment

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestStage3_ErrorChainPreservation_ErrorsAsType_And_StructuredSlog(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "stage3_p2.db")
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open file-backed db: %v", err)
	}
	defer store.Close()

	if store.ReadDB == nil || store.ReadDB == store.DB {
		t.Fatalf("expected dedicated WAL ReadDB pool on file-backed SQLite store")
	}
	if err := store.SetSetting(ctx, "automation_enabled", "true"); err != nil {
		t.Fatalf("enable automation: %v", err)
	}

	nowStr := db.FormatUTCTime(db.NowUTC())
	accRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, cookie_status, enabled, auto_delivery, created_at, updated_at)
		VALUES ('xy_s3_acc', 'Stage3Seller', 'unb=3;cookie2=tok;', 'valid', 1, 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := accRes.LastInsertId()

	prodRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('S3-TXT', 'Stage3TextProd', 'text', '感谢 {{buyer_nick}} 购买，单号 {{order_no}}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := prodRes.LastInsertId()

	ordFailRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, '5900000000000000301', ?, 'item-s3', 'Stage3Item', 'buyer-s3', '测试买家', 'cid-s3@goofish', 9.9, 1, 'paid', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert fail order: %v", err)
	}
	ordFailID, _ := ordFailRes.LastInsertId()

	ordOKRes, err := store.DB.ExecContext(ctx, `
		INSERT INTO orders (account_id, order_no, product_id, item_id, item_title, buyer_id, buyer_nick, conversation_id, amount, quantity, status, channel, is_history, paid_at, created_at, updated_at)
		VALUES (?, '5900000000000000302', ?, 'item-s3', 'Stage3Item', 'buyer-s3', '测试买家', 'cid-s3@goofish', 9.9, 1, 'paid', 'xianyu', 0, ?, ?, ?)
	`, accID, prodID, nowStr, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert ok order: %v", err)
	}
	ordOKID, _ := ordOKRes.LastInsertId()

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prevLogger)

	sentinelIMReject := errors.New("buyer blocked seller IM permission denied")

	svc := NewService(store)
	svc.SendMessage = func(ctx context.Context, accountID int64, conversationID, buyerID, text string) error {
		if strings.Contains(text, "5900000000000000301") {
			return sentinelIMReject
		}
		return nil
	}
	svc.ConfirmShipment = func(ctx context.Context, account *db.Account, orderNo string) error {
		return nil
	}

	// 1. Failure path preserves %w sentinel chain AND Go 1.26 errors.AsType[*FulfillmentError].
	_, fErr := svc.Fulfill(ctx, ordFailID, FulfillOptions{Actor: "admin", ForceRetry: true, BypassSwitches: true})
	if fErr == nil {
		t.Fatalf("expected IM rejection error, got nil")
	}
	if !errors.Is(fErr, sentinelIMReject) {
		t.Fatalf("expected %%w error chain to preserve sentinelIMReject, got: %v", fErr)
	}
	fe, ok := errors.AsType[*FulfillmentError](fErr)
	if !ok || fe == nil {
		t.Fatalf("expected Go 1.26 errors.AsType[*FulfillmentError] to match, got: %T %v", fErr, fErr)
	}
	if fe.Category != IM_SEND_REJECTED {
		t.Fatalf("expected category %s, got %s", IM_SEND_REJECTED, fe.Category)
	}
	if gotCat := ExtractErrorCategory(fErr); gotCat != IM_SEND_REJECTED {
		t.Fatalf("expected ExtractErrorCategory=%s, got %s", IM_SEND_REJECTED, gotCat)
	}

	// 2. Success path emits structured slog JSON containing order_no, account_id, and duration_ms.
	recOK, okErr := svc.Fulfill(ctx, ordOKID, FulfillOptions{Actor: "scheduler"})
	if okErr != nil {
		t.Fatalf("expected ordOK delivered, got: %v", okErr)
	}
	if recOK == nil || recOK.Status != "delivered" {
		t.Fatalf("expected delivered record, got %+v", recOK)
	}
	logged := logBuf.String()
	for _, key := range []string{`"order_no":"5900000000000000302"`, `"account_id":`, `"duration_ms":`} {
		if !strings.Contains(logged, key) {
			t.Fatalf("expected structured slog output to contain %s, got:\n%s", key, logged)
		}
	}
}
