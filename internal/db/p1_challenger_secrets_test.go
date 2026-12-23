package db

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wrs0918/xyhub/internal/secretbox"
)

func TestP1Challenger_ImageGenSecretsRoundTripAndConcurrency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "p1_challenger_secrets.db")
	store, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	for _, k := range []string{"image_gen_api_key", "image_gen_proxy_url"} {
		if !IsSensitiveSettingKey(k) {
			t.Fatalf("expected %q to be sensitive", k)
		}
	}

	// Plaintext pre-encryption -> ConfigureSecrets -> encrypted on disk -> DecryptExistingSecrets -> plaintext
	if err := store.SetSetting(ctx, "image_gen_api_key", "sk-img-plain-1"); err != nil {
		t.Fatalf("SetSetting key: %v", err)
	}
	if err := store.SetSetting(ctx, "image_gen_proxy_url", "http://u:p@127.0.0.1:7890?token=t1"); err != nil {
		t.Fatalf("SetSetting proxy: %v", err)
	}
	// Empty value stays empty (never encrypted as non-empty ciphertext)
	if err := store.SetSetting(ctx, "ai_api_key", ""); err != nil {
		t.Fatalf("SetSetting empty: %v", err)
	}

	stats, err := store.ConfigureSecrets(ctx, testSecretKey, true)
	if err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}
	if stats.SettingsTransformed != 2 {
		t.Fatalf("expected 2 settings transformed, got %+v", stats)
	}

	var rawEmpty string
	_ = store.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'ai_api_key'`).Scan(&rawEmpty)
	if rawEmpty != "" {
		t.Fatalf("empty sensitive setting should remain '', got %q", rawEmpty)
	}

	// Concurrent reads/writes under -race
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				v, found, gErr := store.GetSetting(ctx, "image_gen_api_key", "")
				if gErr != nil || !found || v == "" {
					t.Errorf("GetSetting failed: v=%q found=%v err=%v", v, found, gErr)
				}
			} else {
				_ = store.SetSetting(ctx, "image_gen_proxy_url", "http://u:p@127.0.0.1:7890?token=t2")
			}
		}(i)
	}
	wg.Wait()

	var diskProxy string
	_ = store.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'image_gen_proxy_url'`).Scan(&diskProxy)
	if !secretbox.IsEncrypted(diskProxy) {
		t.Fatalf("expected encrypted image_gen_proxy_url after concurrent write, got %q", diskProxy)
	}

	decStats, err := store.DecryptExistingSecrets(ctx)
	if err != nil {
		t.Fatalf("DecryptExistingSecrets: %v", err)
	}
	if decStats.SettingsTransformed != 2 {
		t.Fatalf("expected 2 settings decrypted, got %+v", decStats)
	}
	var plainProxy string
	_ = store.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'image_gen_proxy_url'`).Scan(&plainProxy)
	if plainProxy != "http://u:p@127.0.0.1:7890?token=t2" {
		t.Fatalf("expected plaintext proxy after DecryptExistingSecrets, got %q", plainProxy)
	}
}
