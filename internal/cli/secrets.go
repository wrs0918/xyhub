package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/secretbox"
)

// RunDecryptSecrets executes `xyhub decrypt-secrets [--db PATH] [--env PATH]`,
// decrypting all enc:v1: fields in SQLite back to plaintext and printing statistics.
func RunDecryptSecrets(args []string) error {
	return RunDecryptSecretsTo(args, os.Stdout)
}

// RunDecryptSecretsTo is the testable entry point for `xyhub decrypt-secrets`.
func RunDecryptSecretsTo(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("decrypt-secrets", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	envPath := fs.String("env", ".env", "path to .env file")
	dbPathFlag := fs.String("db", "", "SQLite database path override (defaults to DATABASE_URL / DATA_DIR)")
	secretKeyFlag := fs.String("secret-key", "", "SECRET_KEY override (defaults to env / .env)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("usage: xyhub decrypt-secrets [--env .env] [--db /path/to/xianyu.db] [--secret-key KEY]: %w", err)
	}

	cfg := config.Load(*envPath)
	secretKey := cfg.SecretKey
	if strings.TrimSpace(*secretKeyFlag) != "" {
		secretKey = *secretKeyFlag
	}
	if len(secretKey) < secretbox.MinKeyLength {
		return fmt.Errorf("%w (set SECRET_KEY in environment, %s, or --secret-key)", secretbox.ErrMissingKey, *envPath)
	}

	dbPath := strings.TrimSpace(*dbPathFlag)
	if dbPath == "" {
		dbPath = cfg.SQLitePath()
	}

	ctx := context.Background()
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("open database %q: %w", dbPath, err)
	}
	defer store.Close()

	box, err := secretbox.New(secretKey, false)
	if err != nil {
		return err
	}
	store.SetSecretBox(box)

	stats, err := store.DecryptExistingSecrets(ctx)
	if err != nil {
		return fmt.Errorf("decrypt secrets: %w", err)
	}

	fmt.Fprintf(out, "Decrypted at-rest secrets in %s:\n", dbPath)
	fmt.Fprintf(out, "  settings:  %d\n", stats.SettingsTransformed)
	fmt.Fprintf(out, "  suppliers: %d\n", stats.SuppliersTransformed)
	fmt.Fprintf(out, "  accounts:  %d\n", stats.AccountsTransformed)
	fmt.Fprintf(out, "  channels:  %d\n", stats.ChannelsTransformed)
	fmt.Fprintf(out, "  total:     %d (already plaintext: %d)\n", stats.TotalTransformed(), stats.AlreadyInTargetState)
	return nil
}
