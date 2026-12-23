package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/secretbox"
)

func TestRunDecryptSecretsCLI(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "xianyu.db")
	envPath := filepath.Join(tmpDir, ".env")
	secretKey := "cli-decrypt-test-secret-key-123456"

	// Ensure process env doesn't override our .env file (register restore via t.Setenv, then unset).
	t.Setenv("SECRET_KEY", "")
	t.Setenv("DATABASE_URL", "")
	os.Unsetenv("SECRET_KEY")
	os.Unsetenv("DATABASE_URL")

	if err := os.WriteFile(envPath, []byte("SECRET_KEY="+secretKey+"\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	// Populate DB with encrypted secrets.
	ctx := context.Background()
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	if _, err := store.ConfigureSecrets(ctx, secretKey, true); err != nil {
		store.Close()
		t.Fatalf("ConfigureSecrets: %v", err)
	}
	if err := store.SetSetting(ctx, "api_token", "cli-api-token"); err != nil {
		store.Close()
		t.Fatalf("SetSetting: %v", err)
	}
	sealedSupKey, _ := store.SealSecret("cli-sup-key")
	sealedSupCfg, _ := store.SealSupplierConfig(`{"token":"cli-sup-cfg"}`)
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO suppliers (name, adapter, base_url, api_key, config_json, enabled)
		VALUES ('cli-sup', 'generic_http', 'https://api.example.com', ?, ?, 1)
	`, sealedSupKey, sealedSupCfg); err != nil {
		store.Close()
		t.Fatalf("insert supplier: %v", err)
	}
	sealedCookie, _ := store.SealCookie("cookie2=cli_cookie_val; unb=999")
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, cookie_status)
		VALUES ('999', 'cli_acc', ?, 'personal', 1, 'valid')
	`, sealedCookie); err != nil {
		store.Close()
		t.Fatalf("insert account: %v", err)
	}
	sealedChSec, _ := store.SealSecret("cli-ch-secret")
	sealedChKey, _ := store.SealSecret("cli-ch-api-key")
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, api_key, config_json)
		VALUES ('cli-ch', 'CLI Channel', 'sellauth', 1, ?, ?, '{}')
	`, sealedChSec, sealedChKey); err != nil {
		store.Close()
		t.Fatalf("insert channel_config: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	// Run CLI decrypt-secrets.
	var out bytes.Buffer
	if err := RunDecryptSecretsTo([]string{"--env", envPath, "--db", dbPath}, &out); err != nil {
		t.Fatalf("RunDecryptSecretsTo() error: %v", err)
	}
	summary := out.String()
	for _, want := range []string{"settings:  1", "suppliers: 1", "accounts:  1", "channels:  1", "total:     4"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("CLI output missing %q:\n%s", want, summary)
		}
	}

	// Re-open without secretbox and verify all rows are plaintext.
	verifyStore, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("re-open db: %v", err)
	}
	defer verifyStore.Close()

	var tok, supKey, supCfg, cookie, chSec, chKey string
	_ = verifyStore.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'api_token'`).Scan(&tok)
	_ = verifyStore.DB.QueryRowContext(ctx, `SELECT api_key, config_json FROM suppliers WHERE name = 'cli-sup'`).Scan(&supKey, &supCfg)
	_ = verifyStore.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE account_id = '999'`).Scan(&cookie)
	_ = verifyStore.DB.QueryRowContext(ctx, `SELECT secret, api_key FROM channel_configs WHERE code = 'cli-ch'`).Scan(&chSec, &chKey)

	if tok != "cli-api-token" || supKey != "cli-sup-key" || supCfg != `{"token":"cli-sup-cfg"}` || cookie != "cookie2=cli_cookie_val; unb=999" || chSec != "cli-ch-secret" || chKey != "cli-ch-api-key" {
		t.Fatalf("post-CLI values mismatch: tok=%q key=%q cfg=%q cookie=%q chSec=%q chKey=%q", tok, supKey, supCfg, cookie, chSec, chKey)
	}
	for _, v := range []string{tok, supKey, supCfg, cookie, chSec, chKey} {
		if secretbox.IsEncrypted(v) {
			t.Fatalf("value still encrypted after decrypt-secrets: %q", v)
		}
	}

	// Missing SECRET_KEY returns error.
	emptyEnv := filepath.Join(tmpDir, ".env.empty")
	_ = os.WriteFile(emptyEnv, []byte(""), 0o600)
	if err := RunDecryptSecretsTo([]string{"--env", emptyEnv, "--db", dbPath}, &out); err == nil {
		t.Fatalf("expected error when SECRET_KEY is missing")
	}
}
