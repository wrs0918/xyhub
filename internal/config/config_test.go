package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFromDotEnvAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := strings.Join([]string{
		"# comment",
		"DATA_DIR=/tmp/xy_data",
		"DATABASE_URL=sqlite+aiosqlite:///data/custom.db",
		"ADMIN_USERNAME=owner",
		"ADMIN_PASSWORD=\"SuperSecretPass123!\"",
		"API_TOKEN=xy_secret_token_value",
		"SECRET_KEY=super_secret_key",
		"AUTOMATION_ENABLED=true",
		"HOST=127.0.0.1",
		"PORT=9090",
		"MUTATION_MIN_INTERVAL_SEC=3.5",
	}, "\n")
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PORT", "9191")
	t.Setenv("ADMIN_USERNAME", "env_admin")

	s := Load(envPath)
	if s.DataDir != "/tmp/xy_data" {
		t.Fatalf("unexpected DataDir: %q", s.DataDir)
	}
	if s.UploadsDir != "/tmp/xy_data/uploads" {
		t.Fatalf("unexpected UploadsDir: %q", s.UploadsDir)
	}
	if s.SQLitePath() != "data/custom.db" {
		t.Fatalf("unexpected SQLitePath: %q", s.SQLitePath())
	}
	if s.AdminUsername != "env_admin" {
		t.Fatalf("expected env override for AdminUsername, got %q", s.AdminUsername)
	}
	if s.Port != 9191 {
		t.Fatalf("expected env override for Port, got %d", s.Port)
	}
	if !s.AutomationEnabled {
		t.Fatalf("expected AutomationEnabled=true")
	}
	if s.MutationMinIntervalSec != 3.5 {
		t.Fatalf("unexpected MutationMinIntervalSec: %v", s.MutationMinIntervalSec)
	}
	if err := s.ValidateRuntime(); err != nil {
		t.Fatalf("expected valid runtime, got %v", err)
	}

	// Ensure String() never prints secrets
	summary := s.String()
	for _, secret := range []string{"SuperSecretPass123!", "xy_secret_token_value", "super_secret_key"} {
		if strings.Contains(summary, secret) {
			t.Fatalf("String() leaked secret %q: %s", secret, summary)
		}
	}
}

func TestValidateRuntimeRejectsShortPassword(t *testing.T) {
	s := DefaultSettings()
	s.AdminPassword = "short"
	if err := s.ValidateRuntime(); err == nil {
		t.Fatalf("expected error for short admin password")
	}
}

func TestDataDirDerivesDefaultDatabasePath(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("DATA_DIR=/data/custom_hub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", "")
	t.Setenv("DATABASE_URL", "")

	// Ensure LookupEnv for DATA_DIR/DATABASE_URL falls back to .env by unsetting them
	os.Unsetenv("DATA_DIR")
	os.Unsetenv("DATABASE_URL")

	s := Load(envPath)
	want := "/data/custom_hub/xianyu.db"
	if got := s.SQLitePath(); got != want {
		t.Fatalf("SQLitePath() = %q, want %q", got, want)
	}
}

func TestEncryptSecretsAtRestFlag(t *testing.T) {
	dir := t.TempDir()
	envDefault := filepath.Join(dir, ".env.default")
	_ = os.WriteFile(envDefault, []byte("SECRET_KEY=0123456789abcdef\n"), 0o600)
	t.Setenv("ENCRYPT_SECRETS_AT_REST", "")
	os.Unsetenv("ENCRYPT_SECRETS_AT_REST")

	s := Load(envDefault)
	if s.EncryptSecretsAtRest {
		t.Fatalf("expected EncryptSecretsAtRest default false")
	}

	t.Setenv("ENCRYPT_SECRETS_AT_REST", "1")
	if !Load(envDefault).EncryptSecretsAtRest {
		t.Fatalf("expected EncryptSecretsAtRest=true for ENCRYPT_SECRETS_AT_REST=1")
	}

	t.Setenv("ENCRYPT_SECRETS_AT_REST", "true")
	if !Load(envDefault).EncryptSecretsAtRest {
		t.Fatalf("expected EncryptSecretsAtRest=true for ENCRYPT_SECRETS_AT_REST=true")
	}
}
