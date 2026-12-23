package channels

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/secretbox"
)

func setupChannelTestEnv(t *testing.T) (*db.Store, *fulfillment.Service, int64) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	nowStr := db.FormatUTCTime(time.Now().UTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-PRO', 'Pro License', 68.0, 'stock', 'KEY:{content}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()

	// Seed 5 stock items
	for i := 1; i <= 5; i++ {
		_, _ = store.DB.ExecContext(ctx, `INSERT INTO inventory_items (product_id, content, created_at) VALUES (?, ?, ?)`,
			prodID, "CARD-00"+strconv.Itoa(i), nowStr)
	}
	return store, fulfillment.NewService(store), prodID
}

func signHMAC(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestSellAuthWebhook_HMACAndIdempotency(t *testing.T) {
	ctx := context.Background()
	store, fulfillSvc, _ := setupChannelTestEnv(t)
	defer store.Close()

	secret := "sellauth-hmac-secret-123"
	nowStr := db.FormatUTCTime(time.Now().UTC())
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('sellauth', 'SellAuth Shop', 'sellauth', 1, ?, '{"product_map":{"var-99":"SKU-PRO"},"fx":7.0}', ?, ?)
	`, secret, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert channel_config: %v", err)
	}

	body := []byte(`{"invoice_id":"INV-555","product_id":10,"variant_id":"var-99","email":"buyer@example.com","price":10,"currency":"USD"}`)

	// Invalid signature must fail
	badHeaders := http.Header{"X-Sellauth-Signature": []string{"deadbeef"}}
	if _, err := HandleSellAuthWebhook(ctx, store, fulfillSvc, "sellauth", badHeaders, body); err == nil {
		t.Fatalf("expected signature failure")
	}

	// Valid signature delivers synchronously
	goodHeaders := http.Header{"X-Sellauth-Signature": []string{signHMAC(body, secret)}}
	res1, err := HandleSellAuthWebhook(ctx, store, fulfillSvc, "sellauth", goodHeaders, body)
	if err != nil {
		t.Fatalf("sellauth failed: %v", err)
	}
	if res1.OrderNo != "sellauth-INV-555" || res1.DeliveredContent != "KEY:CARD-001" || res1.Channel != "sellauth" {
		t.Fatalf("unexpected sellauth result: %+v", res1)
	}

	// Replay same webhook -> idempotent, must NOT consume CARD-002!
	res2, err := HandleSellAuthWebhook(ctx, store, fulfillSvc, "sellauth", goodHeaders, body)
	if err != nil {
		t.Fatalf("sellauth replay failed: %v", err)
	}
	if !res2.Idempotent || res2.DeliveredContent != "KEY:CARD-001" {
		t.Fatalf("expected idempotent replay with CARD-001, got %+v", res2)
	}

	var consumed int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumed)
	if consumed != 1 {
		t.Fatalf("expected 1 consumed card after replay, got %d", consumed)
	}
}

func TestDigisellerRedeem_AuthVerifyAndFulfill(t *testing.T) {
	ctx := context.Background()
	store, fulfillSvc, _ := setupChannelTestEnv(t)
	defer store.Close()

	apiKey := "digi-api-key-777"
	fixedTime := time.Unix(1700000000, 0).UTC()
	expectedSum := sha256.Sum256([]byte(apiKey + "1700000000"))
	expectedSign := hex.EncodeToString(expectedSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/apilogin":
			var req struct {
				SellerID  int64  `json:"seller_id"`
				Timestamp int64  `json:"timestamp"`
				Sign      string `json:"sign"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.SellerID != 4242 || req.Sign != expectedSign {
				_, _ = w.Write([]byte(`{"retval":1,"desc":"bad sign"}`))
				return
			}
			_, _ = w.Write([]byte(`{"retval":0,"token":"digi-tok-abc"}`))
		case r.Method == "GET" && r.URL.Path == "/purchases/unique-code/UCODE123456":
			if r.URL.Query().Get("token") != "digi-tok-abc" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"retval":0,"inv":88801,"id_goods":9001,"amount":12.0,"type_curr":"USD","email":"gg@example.com","cnt_goods":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, api_key, config_json, created_at, updated_at)
		VALUES ('ggsel', 'GGSel', 'digiseller', 1, ?, '{"seller_id":4242,"product_map":{"9001":"SKU-PRO"},"fx":7.0}', ?, ?)
	`, apiKey, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert digiseller config: %v", err)
	}

	client := &DigisellerClient{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		NowFn:      func() time.Time { return fixedTime },
	}

	res, err := HandleDigisellerRedeem(ctx, store, fulfillSvc, client, "ggsel", "UCODE123456", "", "")
	if err != nil {
		t.Fatalf("digiseller redeem failed: %v", err)
	}
	if res.OrderNo != "digiseller-88801" || res.Channel != "ggsel" || res.DeliveredContent != "KEY:CARD-001" {
		t.Fatalf("unexpected digiseller result: %+v", res)
	}
}

func TestInboundWebhook_BearerAndHMAC(t *testing.T) {
	ctx := context.Background()
	store, fulfillSvc, _ := setupChannelTestEnv(t)
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('acgfaka', 'ACG-Faka', 'inbound', 1, 'faka-secret-999', '{}', ?, ?)
	`, nowStr, nowStr)

	body := []byte(`{"order_no":"FK-001","sku":"SKU-PRO","amount_cny":68,"email":"u@test.com"}`)
	hdrs := http.Header{"Authorization": []string{"Bearer faka-secret-999"}}

	res, err := HandleInboundWebhook(ctx, store, fulfillSvc, "acgfaka", hdrs, body)
	if err != nil {
		t.Fatalf("inbound webhook failed: %v", err)
	}
	if res.OrderNo != "acgfaka-FK-001" || res.DeliveredContent != "KEY:CARD-001" {
		t.Fatalf("unexpected inbound result: %+v", res)
	}
}

func TestRedeemCodes_AtomicClaim_24hReview_RateLimit(t *testing.T) {
	ctx := context.Background()
	store, fulfillSvc, prodID := setupChannelTestEnv(t)
	defer store.Close()

	batchID, codes, err := GenerateRedeemCodes(ctx, store, prodID, 3, 68.0, "redeem", nil)
	if err != nil {
		t.Fatalf("GenerateRedeemCodes failed: %v", err)
	}
	if batchID == "" || len(codes) != 3 {
		t.Fatalf("unexpected batch: %s len=%d", batchID, len(codes))
	}
	codeRe := regexp.MustCompile(`^XY-[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}$`)
	for _, c := range codes {
		if !codeRe.MatchString(c) {
			t.Fatalf("invalid code format: %s", c)
		}
	}

	curTime := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	svc := NewRedeemService(store, fulfillSvc)
	svc.RateLimit = 20
	svc.NowFn = func() time.Time { return curTime }

	// 1. Concurrent atomic claim on codes[0] -> only 1 stock item consumed!
	var wg sync.WaitGroup
	var successCount atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := svc.Redeem(ctx, codes[0], "10.0.0."+strconv.Itoa(idx+1))
			if err == nil && res.OK {
				successCount.Add(1)
				if res.DeliveredContent != "KEY:CARD-001" {
					t.Errorf("expected KEY:CARD-001, got %s", res.DeliveredContent)
				}
			}
		}(i)
	}
	wg.Wait()

	if successCount.Load() < 1 {
		t.Fatalf("expected at least 1 successful redeem")
	}
	var consumed int
	_ = store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumed)
	if consumed != 1 {
		t.Fatalf("atomic claim double-spent stock! consumed=%d", consumed)
	}

	// 2. Idempotent re-view within 24h returns same content with Reused=true
	curTime = curTime.Add(12 * time.Hour)
	review, err := svc.Redeem(ctx, codes[0], "10.0.0.99")
	if err != nil {
		t.Fatalf("24h review failed: %v", err)
	}
	if !review.Reused || review.DeliveredContent != "KEY:CARD-001" {
		t.Fatalf("expected reused review with KEY:CARD-001, got %+v", review)
	}

	// 3. After 24h window -> blocked!
	curTime = curTime.Add(13 * time.Hour) // total 25h
	if _, err := svc.Redeem(ctx, codes[0], "10.0.0.99"); !errors.Is(err, ErrCodeUsedClosed) {
		t.Fatalf("expected ErrCodeUsedClosed after 24h, got %v", err)
	}

	// 4. Sliding-window IP rate limit
	rlSvc := NewRedeemService(store, fulfillSvc)
	rlSvc.RateLimit = 2
	rlSvc.RateWindow = time.Minute
	_, _ = rlSvc.Redeem(ctx, "XY-XXXX-XXXX-XXXX", "192.0.2.1")
	_, _ = rlSvc.Redeem(ctx, "XY-XXXX-XXXX-XXXX", "192.0.2.1")
	if _, err := rlSvc.Redeem(ctx, "XY-XXXX-XXXX-XXXX", "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited on 3rd attempt, got %v", err)
	}
}

func TestConcurrentWebhookReplay_AtomicEnsureIdempotentOrderOnWAL(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "wal_channels.db")
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open WAL: %v", err)
	}
	defer store.Close()

	nowStr := db.FormatUTCTime(db.NowUTC())
	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, delivery_template, active, created_at, updated_at)
		VALUES ('SKU-WAL', 'WAL Atomic License', 29.9, 'stock', 'KEY:{content}', 1, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert product: %v", err)
	}
	prodID, _ := res.LastInsertId()
	for i := 1; i <= 10; i++ {
		if _, err := store.DB.ExecContext(ctx, `
			INSERT INTO inventory_items (product_id, content, content_hash, status, created_at)
			VALUES (?, ?, ?, 'available', ?)
		`, prodID, "WAL-CARD-"+strconv.Itoa(i), "wh-"+strconv.Itoa(i), nowStr); err != nil {
			t.Fatalf("seed stock: %v", err)
		}
	}

	secret := "wal-replay-secret"
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('sellauth', 'SellAuth WAL', 'sellauth', 1, ?, '{"product_map":{"var-wal":"SKU-WAL"}}', ?, ?)
	`, secret, nowStr, nowStr); err != nil {
		t.Fatalf("insert channel_config: %v", err)
	}

	fulfillSvc := fulfillment.NewService(store)
	body := []byte(`{"invoice_id":"5127635378241018940","product_id":1,"variant_id":"var-wal","email":"race@example.com","amount":29.9,"currency":"CNY"}`)
	hdrs := http.Header{"X-Sellauth-Signature": []string{signHMAC(body, secret)}}

	const replays = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, replays)
	contents := make(chan string, replays)
	var createdCount atomic.Int32
	var reusedCount atomic.Int32

	for i := 0; i < replays; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out, hErr := HandleSellAuthWebhook(ctx, store, fulfillSvc, "sellauth", hdrs, body)
			if hErr != nil {
				errs <- hErr
				return
			}
			if out.Idempotent {
				reusedCount.Add(1)
			} else {
				createdCount.Add(1)
			}
			contents <- out.DeliveredContent
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	close(contents)

	for e := range errs {
		t.Fatalf("concurrent webhook replay failed on WAL store: %v", e)
	}
	if createdCount.Load() != 1 || reusedCount.Load() != replays-1 {
		t.Fatalf("expected exactly 1 primary creation and %d idempotent reuses, got created=%d reused=%d",
			replays-1, createdCount.Load(), reusedCount.Load())
	}

	var expectedContent string
	for c := range contents {
		if expectedContent == "" {
			expectedContent = c
		} else if c != expectedContent {
			t.Fatalf("divergent delivered content across replays: %q vs %q", expectedContent, c)
		}
	}

	var consumed int
	if err := store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM inventory_items WHERE consumed_at IS NOT NULL`).Scan(&consumed); err != nil || consumed != 1 {
		t.Fatalf("expected exactly 1 consumed card across %d concurrent webhook replays, got %d (err=%v)", replays, consumed, err)
	}
}

func TestDigisellerClient_ReusesSharedHTTPClient(t *testing.T) {
	c1 := &DigisellerClient{}
	c2 := &DigisellerClient{}
	if c1.httpClient() != c2.httpClient() {
		t.Fatalf("expected DigisellerClient to reuse package-level shared HTTP client")
	}
	if c1.httpClient() != sharedDigisellerHTTPClient {
		t.Fatalf("expected DigisellerClient.httpClient() to return sharedDigisellerHTTPClient")
	}
}

func TestSellAuthAnyToIDString_Preserves19DigitID(t *testing.T) {
	raw := []byte(`{"invoice_id":3316615754123013598,"product_id":9007199254740993}`)
	var p sellAuthPayload
	if err := unmarshalWithNumber(raw, &p); err != nil {
		t.Fatalf("unmarshalWithNumber: %v", err)
	}
	if got := anyToIDString(p.InvoiceID); got != "3316615754123013598" {
		t.Fatalf("invoice_id precision lost: got %q", got)
	}
	if got := anyToIDString(p.ProductID); got != "9007199254740993" {
		t.Fatalf("product_id precision lost: got %q", got)
	}
}

func TestChannelWebhooks_WithEncryptedSecretsAtRest(t *testing.T) {
	ctx := context.Background()
	store, fulfillSvc, _ := setupChannelTestEnv(t)
	defer store.Close()

	const secretKey = "channels-at-rest-test-key-0123456"
	if _, err := store.ConfigureSecrets(ctx, secretKey, true); err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}

	nowStr := db.FormatUTCTime(time.Now().UTC())
	saSecret := "enc-sellauth-secret"
	inSecret := "enc-inbound-secret"
	inKey := "enc-inbound-apikey"
	dgKey := "enc-digiseller-apikey"

	sealedSASec, _ := store.SealSecret(saSecret)
	sealedInSec, _ := store.SealSecret(inSecret)
	sealedInKey, _ := store.SealSecret(inKey)
	sealedDGKey, _ := store.SealSecret(dgKey)

	for name, ct := range map[string]string{
		"saSecret": sealedSASec,
		"inSecret": sealedInSec,
		"inKey":    sealedInKey,
		"dgKey":    sealedDGKey,
	} {
		if !secretbox.IsEncrypted(ct) {
			t.Fatalf("%s was not encrypted: %q", name, ct)
		}
	}

	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('sellauth', 'SellAuth Enc', 'sellauth', 1, ?, '{"product_map":{"var-99":"SKU-PRO"},"fx":7.0}', ?, ?)
	`, sealedSASec, nowStr, nowStr); err != nil {
		t.Fatalf("insert sellauth: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json, created_at, updated_at)
		VALUES ('acgfaka', 'Faka Enc', 'inbound', 1, ?, ?, '{}', ?, ?)
	`, sealedInSec, sealedInKey, nowStr, nowStr); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}

	fixedTime := time.Unix(1700000000, 0).UTC()
	expectedSum := sha256.Sum256([]byte(dgKey + "1700000000"))
	expectedSign := hex.EncodeToString(expectedSum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/apilogin":
			var req struct {
				SellerID  int64  `json:"seller_id"`
				Timestamp int64  `json:"timestamp"`
				Sign      string `json:"sign"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.SellerID != 4242 || req.Sign != expectedSign {
				_, _ = w.Write([]byte(`{"retval":1,"desc":"bad sign"}`))
				return
			}
			_, _ = w.Write([]byte(`{"retval":0,"token":"digi-tok-enc"}`))
		case r.Method == "GET" && r.URL.Path == "/purchases/unique-code/UCODEENC":
			_, _ = w.Write([]byte(`{"retval":0,"inv":99901,"id_goods":9001,"amount":12.0,"type_curr":"USD","email":"gg@example.com","cnt_goods":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, api_key, config_json, created_at, updated_at)
		VALUES ('ggsel', 'GGSel Enc', 'digiseller', 1, ?, '{"seller_id":4242,"product_map":{"9001":"SKU-PRO"},"fx":7.0}', ?, ?)
	`, sealedDGKey, nowStr, nowStr); err != nil {
		t.Fatalf("insert digiseller: %v", err)
	}

	// 1. SellAuth authenticates using decrypted secret
	saBody := []byte(`{"invoice_id":"INV-ENC-1","variant_id":"var-99","email":"b@test.com","price":10,"currency":"USD"}`)
	saRes, err := HandleSellAuthWebhook(ctx, store, fulfillSvc, "sellauth", http.Header{"X-Sellauth-Signature": []string{signHMAC(saBody, saSecret)}}, saBody)
	if err != nil || !saRes.OK {
		t.Fatalf("SellAuth with encrypted secret failed: %+v, err=%v", saRes, err)
	}

	// 2. Inbound authenticates with encrypted api_key Bearer token and HMAC secret
	inBody := []byte(`{"order_no":"FK-ENC-1","sku":"SKU-PRO","amount_cny":68,"email":"u@test.com"}`)
	inRes, err := HandleInboundWebhook(ctx, store, fulfillSvc, "acgfaka", http.Header{"Authorization": []string{"Bearer " + inKey}}, inBody)
	if err != nil || !inRes.OK {
		t.Fatalf("Inbound with encrypted api_key failed: %+v, err=%v", inRes, err)
	}

	// 3. Digiseller authenticates with decrypted api_key
	dgClient := &DigisellerClient{BaseURL: srv.URL, HTTPClient: srv.Client(), NowFn: func() time.Time { return fixedTime }}
	dgRes, err := HandleDigisellerRedeem(ctx, store, fulfillSvc, dgClient, "ggsel", "UCODEENC", "", "")
	if err != nil || !dgRes.OK {
		t.Fatalf("Digiseller with encrypted api_key failed: %+v, err=%v", dgRes, err)
	}

	// 4. Without SECRET_KEY configured, encrypted channel_configs must fail decryption cleanly
	store.SetSecretBox(nil)
	if _, err := HandleInboundWebhook(ctx, store, fulfillSvc, "acgfaka", http.Header{"Authorization": []string{"Bearer " + inKey}}, inBody); err == nil {
		t.Fatalf("expected decryption error when secret box is cleared")
	}
}
