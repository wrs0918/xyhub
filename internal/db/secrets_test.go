package db

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/wrs0918/xyhub/internal/secretbox"
)

const testSecretKey = "xyhub-test-secret-key-0123456789"

func TestSettingsEncryptionRoundTripAndDisabledMode(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "secrets_settings.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	defer store.Close()

	// 1. Legacy plaintext row inserted before encryption is enabled.
	if err := store.SetSetting(ctx, "api_token", "legacy-plain-token"); err != nil {
		t.Fatalf("SetSetting legacy error: %v", err)
	}
	var rawVal string
	if err := store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'api_token'`).Scan(&rawVal); err != nil {
		t.Fatalf("query raw api_token: %v", err)
	}
	if rawVal != "legacy-plain-token" {
		t.Fatalf("expected plaintext before enabling encryption, got %q", rawVal)
	}

	// 2. Enable encryption -> migrates legacy row + encrypts new sensitive writes.
	if _, err := store.ConfigureSecrets(ctx, testSecretKey, true); err != nil {
		t.Fatalf("ConfigureSecrets(true) error: %v", err)
	}

	sensitiveCases := map[string]string{
		"api_token":            "tok_live_987654",
		"ai_api_key":           "sk-openai-secret",
		"ai_proxy_url":         "http://user:pass@proxy.local:8080",
		"amap_key":             "amap-secret-key",
		"cookiecloud_password": "cc-e2e-password",
		"notify_channels_json": `[{"id":"wecom","secret":"sec_123"}]`,
		"notify_wecom_secret":  "wecom-bot-secret",
		"notify_webhook_url":   "https://hooks.example.com/send?token=abc",
	}
	for k, v := range sensitiveCases {
		if err := store.SetSetting(ctx, k, v); err != nil {
			t.Fatalf("SetSetting(%q) error: %v", k, err)
		}
		var raw string
		if err := store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, k).Scan(&raw); err != nil {
			t.Fatalf("query raw %q: %v", k, err)
		}
		if !secretbox.IsEncrypted(raw) {
			t.Fatalf("setting %q was not encrypted on disk: %q", k, raw)
		}
		store.InvalidateSettingsCache()
		got, found, err := store.GetSetting(ctx, k, "")
		if err != nil || !found || got != v {
			t.Fatalf("GetSetting(%q) = (%q, %v, %v), want (%q, true, nil)", k, got, found, err, v)
		}
	}

	// Non-sensitive setting remains plaintext on disk.
	if err := store.SetSetting(ctx, "ai_model", "gpt-4o-mini"); err != nil {
		t.Fatalf("SetSetting(ai_model) error: %v", err)
	}
	if err := store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'ai_model'`).Scan(&rawVal); err != nil {
		t.Fatalf("query raw ai_model: %v", err)
	}
	if rawVal != "gpt-4o-mini" {
		t.Fatalf("non-sensitive setting should stay plaintext, got %q", rawVal)
	}

	// 3. Turn ENCRYPT_SECRETS_AT_REST off with valid SECRET_KEY:
	//    - New writes stay plaintext
	//    - Existing enc:v1: rows still decrypt on read
	if _, err := store.ConfigureSecrets(ctx, testSecretKey, false); err != nil {
		t.Fatalf("ConfigureSecrets(false) error: %v", err)
	}
	if err := store.SetSetting(ctx, "amap_key", "amap-plain-now"); err != nil {
		t.Fatalf("SetSetting(amap_key) error: %v", err)
	}
	if err := store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'amap_key'`).Scan(&rawVal); err != nil {
		t.Fatalf("query raw amap_key: %v", err)
	}
	if rawVal != "amap-plain-now" {
		t.Fatalf("expected plaintext write when switch disabled, got %q", rawVal)
	}
	store.InvalidateSettingsCache()
	gotTok, found, err := store.GetSetting(ctx, "api_token", "")
	if err != nil || !found || gotTok != "tok_live_987654" {
		t.Fatalf("expected encrypted api_token to decrypt when switch off, got (%q, %v, %v)", gotTok, found, err)
	}
}

func TestMissingOrShortKeyRefusesEncryptionAndKeepsPlaintext(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "secrets_short_key.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	defer store.Close()

	// ENCRYPT_SECRETS_AT_REST=true with short/empty SECRET_KEY must not abort startup
	// and must refuse to enable encryption (plaintext writes preserved).
	for _, badKey := range []string{"", "too-short-15chr"} {
		if _, err := store.ConfigureSecrets(ctx, badKey, true); err != nil {
			t.Fatalf("ConfigureSecrets(%q, true) should not abort startup, got err: %v", badKey, err)
		}
		if store.SecretBox() != nil && store.SecretBox().EncryptEnabled() {
			t.Fatalf("encryption should be disabled for invalid key %q", badKey)
		}
		if err := store.SetSetting(ctx, "ai_api_key", "sk-still-plain"); err != nil {
			t.Fatalf("SetSetting error: %v", err)
		}
		var raw string
		if err := store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'ai_api_key'`).Scan(&raw); err != nil {
			t.Fatalf("query raw ai_api_key: %v", err)
		}
		if raw != "sk-still-plain" {
			t.Fatalf("expected plaintext write when key invalid, got %q", raw)
		}
	}
}

func TestStartupMigrationIdempotentAndDecryptRoundTrip(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "secrets_migration.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	defer store.Close()

	// Seed legacy plaintext data across settings, suppliers, and accounts.
	if err := store.SetSetting(ctx, "api_token", "plain-tok-1"); err != nil {
		t.Fatalf("seed api_token: %v", err)
	}
	if err := store.SetSetting(ctx, "notify_wecom_secret", "plain-wecom-sec"); err != nil {
		t.Fatalf("seed notify_wecom_secret: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled)
		VALUES ('sup1', 'generic_http', 'https://api.example.com', 'sup-key-1', '{"headers":{"X-Secret":"abc"}}', 1),
		       ('sup2', 'generic_http', 'https://api2.example.com', '', '{}', 1)
	`); err != nil {
		t.Fatalf("seed suppliers: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, cookie_status)
		VALUES ('u100', 'seller1', 'cookie2=live_val; _m_h5_tk=tok_1', 'personal', 1, 'valid'),
		       ('ch_1', 'channel1', '', 'channel', 1, 'valid')
	`); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json)
		VALUES ('sellauth', 'SellAuth', 'sellauth', 1, 'ch-sec-1', 'ch-api-1', '{}'),
		       ('empty_ch', 'Empty', 'inbound', 1, '', '', '{}')
	`); err != nil {
		t.Fatalf("seed channel_configs: %v", err)
	}

	// First startup migration encrypts all non-empty sensitive rows.
	stats1, err := store.ConfigureSecrets(ctx, testSecretKey, true)
	if err != nil {
		t.Fatalf("ConfigureSecrets(true) #1 error: %v", err)
	}
	if stats1.SettingsTransformed != 2 || stats1.SuppliersTransformed != 1 || stats1.AccountsTransformed != 1 || stats1.ChannelsTransformed != 1 {
		t.Fatalf("unexpected first migration stats: %+v", stats1)
	}

	// Capture ciphertexts to verify second migration does not touch or re-encrypt them.
	var encTok, encSupKey, encSupCfg, encCookie, encChSec, encChKey string
	_ = store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'api_token'`).Scan(&encTok)
	_ = store.DB.QueryRowContext(ctx, `SELECT api_key, config_json FROM suppliers WHERE name = 'sup1'`).Scan(&encSupKey, &encSupCfg)
	_ = store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE account_id = 'u100'`).Scan(&encCookie)
	_ = store.DB.QueryRowContext(ctx, `SELECT secret, api_key FROM channel_configs WHERE code = 'sellauth'`).Scan(&encChSec, &encChKey)
	for name, ct := range map[string]string{
		"api_token":        encTok,
		"sup.api_key":      encSupKey,
		"sup.config_json":  encSupCfg,
		"account.cookie":   encCookie,
		"channel.secret":   encChSec,
		"channel.api_key":  encChKey,
	} {
		if !secretbox.IsEncrypted(ct) {
			t.Fatalf("%s should be encrypted after migration, got %q", name, ct)
		}
	}

	// Empty supplier config "{}" and empty channel cookie/secrets stay untouched.
	var emptyCfg, emptyCookie, emptyChSec, emptyChKey string
	_ = store.DB.QueryRowContext(ctx, `SELECT config_json FROM suppliers WHERE name = 'sup2'`).Scan(&emptyCfg)
	_ = store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE account_id = 'ch_1'`).Scan(&emptyCookie)
	_ = store.DB.QueryRowContext(ctx, `SELECT secret, api_key FROM channel_configs WHERE code = 'empty_ch'`).Scan(&emptyChSec, &emptyChKey)
	if emptyCfg != "{}" || emptyCookie != "" || emptyChSec != "" || emptyChKey != "" {
		t.Fatalf("empty fields should remain untouched, got cfg=%q cookie=%q chSec=%q chKey=%q", emptyCfg, emptyCookie, emptyChSec, emptyChKey)
	}

	// Second migration must be strictly idempotent (0 rows transformed, ciphertexts unchanged).
	stats2, err := store.EncryptExistingSecrets(ctx)
	if err != nil {
		t.Fatalf("EncryptExistingSecrets #2 error: %v", err)
	}
	if stats2.TotalTransformed() != 0 {
		t.Fatalf("expected 0 rows transformed on second run, got %+v", stats2)
	}
	var encCookieAfter, encChSecAfter string
	_ = store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE account_id = 'u100'`).Scan(&encCookieAfter)
	_ = store.DB.QueryRowContext(ctx, `SELECT secret FROM channel_configs WHERE code = 'sellauth'`).Scan(&encChSecAfter)
	if encCookieAfter != encCookie || encChSecAfter != encChSec {
		t.Fatalf("ciphertext changed on second migration (not idempotent)")
	}

	// DecryptExistingSecrets restores everything back to exact plaintext.
	decStats, err := store.DecryptExistingSecrets(ctx)
	if err != nil {
		t.Fatalf("DecryptExistingSecrets error: %v", err)
	}
	if decStats.SettingsTransformed != 2 || decStats.SuppliersTransformed != 1 || decStats.AccountsTransformed != 1 || decStats.ChannelsTransformed != 1 {
		t.Fatalf("unexpected decrypt stats: %+v", decStats)
	}

	var plainTok, plainSupKey, plainSupCfg, plainCookie, plainChSec, plainChKey string
	_ = store.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'api_token'`).Scan(&plainTok)
	_ = store.DB.QueryRowContext(ctx, `SELECT api_key, config_json FROM suppliers WHERE name = 'sup1'`).Scan(&plainSupKey, &plainSupCfg)
	_ = store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE account_id = 'u100'`).Scan(&plainCookie)
	_ = store.DB.QueryRowContext(ctx, `SELECT secret, api_key FROM channel_configs WHERE code = 'sellauth'`).Scan(&plainChSec, &plainChKey)
	if plainTok != "plain-tok-1" || plainSupKey != "sup-key-1" || plainSupCfg != `{"headers":{"X-Secret":"abc"}}` || plainCookie != "cookie2=live_val; _m_h5_tk=tok_1" || plainChSec != "ch-sec-1" || plainChKey != "ch-api-1" {
		t.Fatalf("decrypted values mismatch: tok=%q key=%q cfg=%q cookie=%q chSec=%q chKey=%q", plainTok, plainSupKey, plainSupCfg, plainCookie, plainChSec, plainChKey)
	}
}
