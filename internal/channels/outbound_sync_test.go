package channels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/fulfillment"
	"github.com/wrs0918/xyhub/internal/notify"
	"github.com/wrs0918/xyhub/internal/secretbox"
)

func TestOutboundSync_SellAuth_Digiseller_Webhook_EncryptedSecrets(t *testing.T) {
	ctx := context.Background()
	store, _, prodID := setupChannelTestEnv(t)
	defer store.Close()

	const masterKey = "outbound-sync-master-secret-key-01"
	if _, err := store.ConfigureSecrets(ctx, masterKey, true); err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}

	nowStr := db.FormatUTCTime(time.Now().UTC())
	// Seed a second supplier-mode product with nil UpstreamStock and 0 local stock.
	resSup, err := store.DB.ExecContext(ctx, `
		INSERT INTO products (sku_code, name, default_price_cny, delivery_mode, active, upstream_stock, oos_streak, created_at, updated_at)
		VALUES ('SKU-SUP', 'Supplier Nil Stock', 145.0, 'supplier', 1, NULL, 0, ?, ?)
	`, nowStr, nowStr)
	if err != nil {
		t.Fatalf("insert supplier product: %v", err)
	}
	supProdID, _ := resSup.LastInsertId()

	// 1. SellAuth mock server
	var saMu sync.Mutex
	var saCalls []struct {
		method string
		path   string
		auth   string
		body   map[string]any
	}
	saSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		saMu.Lock()
		saCalls = append(saCalls, struct {
			method string
			path   string
			auth   string
			body   map[string]any
		}{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
			body:   body,
		})
		saMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer saSrv.Close()

	// 2. Digiseller mock server
	dgAPIKey := "dg-secret-key-plain-999"
	fixedTime := time.Unix(1700000100, 0).UTC()
	expectedSum := sha256.Sum256([]byte(dgAPIKey + "1700000100"))
	expectedSign := hex.EncodeToString(expectedSum[:])
	var dgMu sync.Mutex
	var dgEditCalls []struct {
		token string
		body  map[string]any
	}
	dgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/apilogin":
			var req struct {
				SellerID  int64  `json:"seller_id"`
				Timestamp int64  `json:"timestamp"`
				Sign      string `json:"sign"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.SellerID != 5150 || req.Sign != expectedSign {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"retval":1,"desc":"bad auth"}`))
				return
			}
			_, _ = w.Write([]byte(`{"retval":0,"token":"dg-live-token-xyz"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/product/edit/fixed":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = unmarshalWithNumber(raw, &body)
			dgMu.Lock()
			dgEditCalls = append(dgEditCalls, struct {
				token string
				body  map[string]any
			}{
				token: r.URL.Query().Get("token"),
				body:  body,
			})
			dgMu.Unlock()
			_, _ = w.Write([]byte(`{"retval":0,"retdesc":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dgSrv.Close()

	// 3. Private storefront (inbound webhook) mock server
	whSecret := "storefront-hmac-secret-abc"
	whAPIKey := "storefront-bearer-key-def"
	var whMu sync.Mutex
	var whPayloads []OutboundSyncPayload
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if got := r.Header.Get("Authorization"); got != "Bearer "+whAPIKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("bad bearer"))
			return
		}
		if !VerifyHMACSHA256(raw, r.Header.Get("X-Webhook-Signature"), whSecret) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("bad hmac"))
			return
		}
		var p OutboundSyncPayload
		_ = json.Unmarshal(raw, &p)
		whMu.Lock()
		whPayloads = append(whPayloads, p)
		whMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer whSrv.Close()

	saAPIKey := "sa-api-key-plain-123"
	sealedSAKey, err := store.SealSecret(saAPIKey)
	if err != nil || !secretbox.IsEncrypted(sealedSAKey) {
		t.Fatalf("seal sellauth key failed: %v", err)
	}
	sealedDGKey, err := store.SealSecret(dgAPIKey)
	if err != nil || !secretbox.IsEncrypted(sealedDGKey) {
		t.Fatalf("seal digiseller key failed: %v", err)
	}
	sealedWHSec, err := store.SealSecret(whSecret)
	if err != nil || !secretbox.IsEncrypted(sealedWHSec) {
		t.Fatalf("seal webhook secret failed: %v", err)
	}
	sealedWHKey, err := store.SealSecret(whAPIKey)
	if err != nil || !secretbox.IsEncrypted(sealedWHKey) {
		t.Fatalf("seal webhook key failed: %v", err)
	}

	// Insert SellAuth config (uses outbound_map for SKU-PRO, product_map fallback for SKU-SUP)
	saCfgJSON, _ := json.Marshal(map[string]any{
		"shop_id":  "shop-88",
		"api_base": saSrv.URL,
		"fx":       7.0,
		"outbound_map": map[string]any{
			"SKU-PRO": map[string]any{
				"external_item_id":    "prod-10",
				"external_variant_id": "var-99",
			},
		},
		"product_map": map[string]any{
			"prod-sup": "SKU-SUP",
		},
	})
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, api_key, config_json, created_at, updated_at)
		VALUES ('sellauth', 'SellAuth', 'sellauth', 1, ?, ?, ?, ?)
	`, sealedSAKey, string(saCfgJSON), nowStr, nowStr); err != nil {
		t.Fatalf("insert sellauth: %v", err)
	}

	// Insert Digiseller config
	dgCfgJSON, _ := json.Marshal(map[string]any{
		"seller_id": 5150,
		"api_base":  dgSrv.URL,
		"fx":        7.25,
		"product_map": map[string]any{
			"9001": "SKU-PRO",
		},
	})
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, api_key, config_json, created_at, updated_at)
		VALUES ('ggsel', 'GGSel', 'digiseller', 1, ?, ?, ?, ?)
	`, sealedDGKey, string(dgCfgJSON), nowStr, nowStr); err != nil {
		t.Fatalf("insert digiseller: %v", err)
	}

	// Insert Private Storefront (inbound webhook) config
	whCfgJSON, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": whSrv.URL + "/sync",
		"product_map": map[string]any{
			"faka-pro": "SKU-PRO",
		},
	})
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json, created_at, updated_at)
		VALUES ('faka', 'Private Faka', 'inbound', 1, ?, ?, ?, ?, ?)
	`, sealedWHSec, sealedWHKey, string(whCfgJSON), nowStr, nowStr); err != nil {
		t.Fatalf("insert inbound: %v", err)
	}

	report, err := SyncProductsToChannels(ctx, store, nil, []int64{prodID, supProdID}, "manual", OutboundSyncOptions{
		HTTPClient:   saSrv.Client(),
		AllowPrivate: true,
		NowFn:        func() time.Time { return fixedTime },
	})
	if err != nil {
		t.Fatalf("SyncProductsToChannels: %v", err)
	}
	if report.Failed != 0 || report.Synced != 4 {
		t.Fatalf("expected 4 synced and 0 failed, got %+v", report)
	}

	// Verify SellAuth received decrypted Bearer token, variant path, and product_map fallback for SKU-SUP.
	saMu.Lock()
	if len(saCalls) != 2 {
		t.Fatalf("expected 2 sellauth calls, got %d", len(saCalls))
	}
	if saCalls[0].method != http.MethodPut || saCalls[0].path != "/shops/shop-88/products/prod-10/variants/var-99" {
		t.Fatalf("unexpected sellauth variant call: %+v", saCalls[0])
	}
	if saCalls[0].auth != "Bearer "+saAPIKey {
		t.Fatalf("expected decrypted sellauth api_key, got %q", saCalls[0].auth)
	}
	if saCalls[0].body["status"] != "online" || saCalls[0].body["stock"] != float64(5) || saCalls[0].body["price"] != 9.71 {
		t.Fatalf("unexpected sellauth SKU-PRO body: %+v", saCalls[0].body)
	}
	// SKU-SUP has UpstreamStock == nil, Active == true -> status=online, stock omitted/nil, price=145/7=20.71
	if saCalls[1].path != "/shops/shop-88/products/prod-sup" || saCalls[1].body["status"] != "online" {
		t.Fatalf("unexpected sellauth SKU-SUP call: %+v", saCalls[1])
	}
	if _, hasStock := saCalls[1].body["stock"]; hasStock && saCalls[1].body["stock"] != nil {
		t.Fatalf("expected nil stock for supplier product with nil UpstreamStock, got %v", saCalls[1].body["stock"])
	}
	saMu.Unlock()

	// Verify Digiseller authenticated with decrypted key and edited product.
	dgMu.Lock()
	if len(dgEditCalls) != 1 || dgEditCalls[0].token != "dg-live-token-xyz" {
		t.Fatalf("unexpected digiseller edit calls: %+v", dgEditCalls)
	}
	if gotID := anyToIDString(dgEditCalls[0].body["id_goods"]); gotID != "9001" {
		t.Fatalf("expected id_goods=9001, got %q", gotID)
	}
	dgMu.Unlock()

	// Verify Private Storefront webhook received HMAC-signed CNY payload.
	whMu.Lock()
	if len(whPayloads) != 1 {
		t.Fatalf("expected 1 webhook payload, got %d", len(whPayloads))
	}
	if whPayloads[0].SKUCode != "SKU-PRO" || whPayloads[0].ExternalItemID != "faka-pro" ||
		whPayloads[0].Currency != "CNY" || whPayloads[0].PriceChannel != 68.0 ||
		whPayloads[0].Stock == nil || *whPayloads[0].Stock != 5 {
		t.Fatalf("unexpected webhook payload: %+v", whPayloads[0])
	}
	whMu.Unlock()

	// Verify channel_configs.last_sync_status & channel_sync_logs
	logs, err := ListChannelSyncLogs(ctx, store, 0, 20)
	if err != nil {
		t.Fatalf("ListChannelSyncLogs: %v", err)
	}
	if len(logs) != 4 {
		t.Fatalf("expected 4 channel_sync_logs rows, got %d", len(logs))
	}
	for _, l := range logs {
		if l.Status != "ok" || l.Reason != "manual" {
			t.Fatalf("unexpected sync log row: %+v", l)
		}
	}

	var statusSA, errSA string
	if err := store.Reader().QueryRowContext(ctx, `SELECT last_sync_status, last_sync_error FROM channel_configs WHERE code='sellauth'`).Scan(&statusSA, &errSA); err != nil {
		t.Fatalf("query channel_configs: %v", err)
	}
	if statusSA != "ok" || errSA != "" {
		t.Fatalf("expected sellauth last_sync_status='ok', got %q (%q)", statusSA, errSA)
	}
}

func TestOutboundSync_ChannelIsolation_AlertGuard_And_SecretRedaction(t *testing.T) {
	ctx := context.Background()
	store, _, prodID := setupChannelTestEnv(t)
	defer store.Close()

	// Setup webhook receiver for AlertGuard watchdog_alert notifications
	var alertMu sync.Mutex
	var alertTitles []string
	var alertEvents []string
	alertSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		alertMu.Lock()
		alertEvents = append(alertEvents, anyToIDString(p["event"]))
		alertTitles = append(alertTitles, anyToIDString(p["title"]))
		alertMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer alertSrv.Close()

	_ = store.SetSetting(ctx, "notify_webhook_url", alertSrv.URL)
	_ = store.SetSetting(ctx, "notify_events", `["watchdog_alert"]`)
	notifySvc := &notify.Service{
		Store:        store,
		HTTPClient:   alertSrv.Client(),
		AllowPrivate: true,
	}

	// Channel A fails with HTTP 500 echoing secret token (to verify redaction!)
	var chanAFail atomic.Bool
	chanAFail.Store(true)
	secretA := "secret-alpha-do-not-leak-999"
	keyA := "apikey-alpha-do-not-leak-888"
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if chanAFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream failed with key=" + keyA + " sec=" + secretA))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srvA.Close()

	// Channel B succeeds independently
	var chanBHits atomic.Int32
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chanBHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srvB.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	cfgA, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": srvA.URL,
		"product_map":          map[string]any{"ext-a": "SKU-PRO"},
	})
	cfgB, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": srvB.URL,
		"product_map":          map[string]any{"ext-b": "SKU-PRO"},
	})
	resA, _ := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json, created_at, updated_at)
		VALUES ('chan_a', 'Channel A', 'inbound', 1, ?, ?, ?, ?, ?)
	`, secretA, keyA, string(cfgA), nowStr, nowStr)
	chanAID, _ := resA.LastInsertId()
	resB, _ := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('chan_b', 'Channel B', 'inbound', 1, 'sec-b', ?, ?, ?)
	`, string(cfgB), nowStr, nowStr)
	chanBID, _ := resB.LastInsertId()

	opts := OutboundSyncOptions{
		HTTPClient:   srvA.Client(),
		AllowPrivate: true,
	}

	// First sync: Channel A fails -> Channel B still succeeds; AlertGuard fires watchdog_alert once.
	rep1, err := SyncProductsToChannels(ctx, store, notifySvc, []int64{prodID}, "watchdog", opts)
	if err != nil {
		t.Fatalf("SyncProductsToChannels #1: %v", err)
	}
	if rep1.Failed != 1 || rep1.Synced != 1 {
		t.Fatalf("expected 1 failed and 1 synced, got %+v", rep1)
	}
	if chanBHits.Load() != 1 {
		t.Fatalf("expected Channel B to succeed despite Channel A failing, got hits=%d", chanBHits.Load())
	}

	// Verify DB telemetry and secret redaction for Channel A
	var statusA, errA, statusB string
	_ = store.Reader().QueryRowContext(ctx, `SELECT last_sync_status, last_sync_error FROM channel_configs WHERE id=?`, chanAID).Scan(&statusA, &errA)
	_ = store.Reader().QueryRowContext(ctx, `SELECT last_sync_status FROM channel_configs WHERE id=?`, chanBID).Scan(&statusB)
	if statusA != "error" || statusB != "ok" {
		t.Fatalf("expected chanA=error chanB=ok, got %q / %q", statusA, statusB)
	}
	if strings.Contains(errA, keyA) || strings.Contains(errA, secretA) {
		t.Fatalf("secret leaked in channel_configs.last_sync_error: %q", errA)
	}

	logsA, err := ListChannelSyncLogs(ctx, store, chanAID, 10)
	if err != nil || len(logsA) != 1 || logsA[0].Status != "error" {
		t.Fatalf("expected 1 error log for Channel A, got %+v (err=%v)", logsA, err)
	}
	if strings.Contains(logsA[0].Detail, keyA) || strings.Contains(logsA[0].Detail, secretA) {
		t.Fatalf("secret leaked in channel_sync_logs.detail: %q", logsA[0].Detail)
	}

	alertMu.Lock()
	if len(alertEvents) != 1 || alertEvents[0] != "watchdog_alert" {
		t.Fatalf("expected 1 watchdog_alert notification, got events=%v titles=%v", alertEvents, alertTitles)
	}
	alertMu.Unlock()

	// Second failure within cooldown -> AlertGuard suppresses duplicate alert!
	_, _ = SyncProductsToChannels(ctx, store, notifySvc, []int64{prodID}, "watchdog", opts)
	alertMu.Lock()
	if len(alertEvents) != 1 {
		t.Fatalf("expected AlertGuard cooldown suppression (still 1 alert), got %d", len(alertEvents))
	}
	alertMu.Unlock()

	// Channel A recovers -> sync succeeds & AlertGuard resets.
	chanAFail.Store(false)
	_, err = SyncProductsToChannels(ctx, store, notifySvc, []int64{prodID}, "manual", OutboundSyncOptions{
		ChannelIDs:   []int64{chanAID},
		HTTPClient:   srvA.Client(),
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("Channel A recovery sync failed: %v", err)
	}
	// Channel B should NOT have been called when ChannelIDs=[chanAID]
	if chanBHits.Load() != 2 {
		t.Fatalf("expected Channel B hits to remain 2 during ChannelIDs-filtered sync, got %d", chanBHits.Load())
	}

	// Next failure after recovery -> AlertGuard was reset so watchdog_alert fires again!
	chanAFail.Store(true)
	_, _ = SyncProductsToChannels(ctx, store, notifySvc, []int64{prodID}, "watchdog", OutboundSyncOptions{
		ChannelIDs:   []int64{chanAID},
		HTTPClient:   srvA.Client(),
		AllowPrivate: true,
	})
	alertMu.Lock()
	if len(alertEvents) != 2 {
		t.Fatalf("expected AlertGuard reset after recovery to fire 2nd alert, got %d", len(alertEvents))
	}
	alertMu.Unlock()
}

func TestOutboundSync_NonBlockingAsync_And_StockChangeHook(t *testing.T) {
	ctx := context.Background()
	store, _, prodID := setupChannelTestEnv(t)
	defer store.Close()

	// 1. Stalled server to verify TriggerAsyncProductSync returns immediately without blocking.
	stalledRelease := make(chan struct{})
	var asyncReceived atomic.Int32
	var lastStock atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stalledRelease:
		case <-r.Context().Done():
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var p OutboundSyncPayload
		_ = json.Unmarshal(raw, &p)
		if p.Stock != nil {
			lastStock.Store(int32(*p.Stock))
		}
		asyncReceived.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer func() {
		select {
		case <-stalledRelease:
		default:
			close(stalledRelease)
		}
		FlushOutboundSync()
		srv.Close()
	}()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	cfgJSON, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": srv.URL,
		"product_map":          map[string]any{"ext-async": "SKU-PRO"},
	})
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('async_faka', 'Async Faka', 'inbound', 1, 'async-sec', ?, ?, ?)
	`, string(cfgJSON), nowStr, nowStr); err != nil {
		t.Fatalf("insert channel_config: %v", err)
	}

	start := time.Now()
	TriggerAsyncProductSync(store, nil, []int64{prodID}, "inventory", OutboundSyncOptions{
		HTTPClient:   srv.Client(),
		AllowPrivate: true,
	})
	elapsed := time.Since(start)
	if elapsed > 100*time.Millisecond {
		t.Fatalf("TriggerAsyncProductSync blocked caller for %v", elapsed)
	}

	close(stalledRelease)
	FlushOutboundSync()
	if asyncReceived.Load() != 1 || lastStock.Load() != 5 {
		t.Fatalf("expected 1 async delivery with stock=5, got count=%d stock=%d", asyncReceived.Load(), lastStock.Load())
	}

	// 2. Wire fulfillment.SetGlobalStockChangeHook -> TriggerAsyncProductSync and consume 2 cards.
	fulfillment.SetGlobalStockChangeHook(func(_ context.Context, st *db.Store, notifier *notify.Service, pid int64) {
		TriggerAsyncProductSync(st, notifier, []int64{pid}, "inventory", OutboundSyncOptions{
			HTTPClient:   srv.Client(),
			AllowPrivate: true,
		})
	})
	defer fulfillment.SetGlobalStockChangeHook(nil)

	if _, err := store.DB.ExecContext(ctx, `
		UPDATE inventory_items
		SET status = 'consumed', consumed_at = ?
		WHERE id IN (SELECT id FROM inventory_items WHERE product_id = ? AND status = 'available' ORDER BY id ASC LIMIT 2)
	`, nowStr, prodID); err != nil {
		t.Fatalf("consume 2 cards: %v", err)
	}

	fulfillment.NotifyStockChange(ctx, store, nil, prodID)
	fulfillment.FlushStockAlerts()
	FlushOutboundSync()

	if asyncReceived.Load() != 2 || lastStock.Load() != 3 {
		t.Fatalf("expected NotifyStockChange hook to push updated stock=3, got count=%d stock=%d", asyncReceived.Load(), lastStock.Load())
	}
}

func TestOutboundSync_SSRFBlocked(t *testing.T) {
	ctx := context.Background()
	store, _, prodID := setupChannelTestEnv(t)
	defer store.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	cfgJSON, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": "http://169.254.169.254/latest/meta-data/",
		"product_map":          map[string]any{"ext-ssrf": "SKU-PRO"},
	})
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('ssrf_faka', 'SSRF Faka', 'inbound', 1, 'sec', ?, ?, ?)
	`, string(cfgJSON), nowStr, nowStr); err != nil {
		t.Fatalf("insert channel_config: %v", err)
	}

	rep, err := SyncProductsToChannels(ctx, store, nil, []int64{prodID}, "manual", OutboundSyncOptions{
		AllowPrivate: false,
	})
	if err != nil {
		t.Fatalf("SyncProductsToChannels: %v", err)
	}
	if rep.Failed != 1 || len(rep.Channels) != 1 || !strings.Contains(rep.Channels[0].LastError, "校验失败") {
		t.Fatalf("expected SSRF validation failure, got %+v", rep)
	}
	if strconv.Itoa(rep.Synced) != "0" {
		t.Fatalf("expected 0 synced, got %d", rep.Synced)
	}
}
