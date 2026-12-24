package db

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/wrs0918/xyhub/internal/secretbox"
)

// sensitiveSettingKeys lists every key in the `settings` table that holds a
// credential, API key, password, webhook token, or JSON payload containing secrets.
var sensitiveSettingKeys = map[string]struct{}{
	"api_token":            {},
	"ai_api_key":           {},
	"ai_proxy_url":         {},
	"image_gen_api_key":    {},
	"image_gen_proxy_url":  {},
	"image_ocr_api_key":    {},
	"image_ocr_proxy_url":  {},
	"ext_agent_api_key":    {},
	"amap_key":             {},
	"cookiecloud_password": {},
	"notify_channels_json": {},
	"notify_wecom_secret":  {},
	"notify_webhook_url":   {},
}

// IsSensitiveSettingKey reports whether key in the `settings` table should be
// encrypted at rest when ENCRYPT_SECRETS_AT_REST is enabled.
func IsSensitiveSettingKey(key string) bool {
	_, ok := sensitiveSettingKeys[strings.ToLower(strings.TrimSpace(key))]
	return ok
}

// SecretMigrationStats reports counts of rows transformed by
// EncryptExistingSecrets or DecryptExistingSecrets.
type SecretMigrationStats struct {
	SettingsTransformed  int
	SuppliersTransformed int
	AccountsTransformed  int
	ChannelsTransformed  int
	AlreadyInTargetState int
}

// TotalTransformed returns the total number of rows updated.
func (st SecretMigrationStats) TotalTransformed() int {
	return st.SettingsTransformed + st.SuppliersTransformed + st.AccountsTransformed + st.ChannelsTransformed
}

// SetSecretBox installs (or clears, if nil) the at-rest encryption box and
// invalidates the settings cache so subsequent reads re-evaluate decryption.
func (s *Store) SetSecretBox(box *secretbox.Box) {
	if s == nil {
		return
	}
	s.secretBox.Store(box)
	s.InvalidateSettingsCache()
}

// SecretBox returns the currently configured secretbox.Box (may be nil).
func (s *Store) SecretBox() *secretbox.Box {
	if s == nil {
		return nil
	}
	return s.secretBox.Load()
}

// ConfigureSecrets wires SECRET_KEY + ENCRYPT_SECRETS_AT_REST into the Store:
//   - If ENCRYPT_SECRETS_AT_REST=1 and len(SECRET_KEY) >= 16: enables encryption
//     and runs idempotent startup migration on existing plaintext sensitive rows.
//   - If ENCRYPT_SECRETS_AT_REST=1 and SECRET_KEY is missing or < 16 chars:
//     logs slog.Error and refuses to enable encryption (keeps plaintext writes,
//     does not abort startup).
//   - If ENCRYPT_SECRETS_AT_REST=0 and len(SECRET_KEY) >= 16: logs slog.Warn
//     and enables read-only decryption for any existing enc:v1: rows.
func (s *Store) ConfigureSecrets(ctx context.Context, secretKey string, encryptAtRest bool) (SecretMigrationStats, error) {
	var stats SecretMigrationStats
	if s == nil {
		return stats, nil
	}

	if encryptAtRest {
		if len(secretKey) < secretbox.MinKeyLength {
			slog.Error("ENCRYPT_SECRETS_AT_REST is enabled but SECRET_KEY is missing or shorter than 16 characters; refusing to enable at-rest encryption and keeping plaintext writes",
				"secret_key_len", len(secretKey),
				"min_required_len", secretbox.MinKeyLength,
			)
			s.SetSecretBox(nil)
			return stats, nil
		}
		box, err := secretbox.New(secretKey, true)
		if err != nil {
			return stats, err
		}
		s.SetSecretBox(box)
		stats, err = s.EncryptExistingSecrets(ctx)
		if err != nil {
			return stats, err
		}
		slog.Info("at-rest secret encryption enabled",
			"migrated_settings", stats.SettingsTransformed,
			"migrated_suppliers", stats.SuppliersTransformed,
			"migrated_accounts", stats.AccountsTransformed,
			"migrated_channels", stats.ChannelsTransformed,
			"already_encrypted", stats.AlreadyInTargetState,
		)
		return stats, nil
	}

	if len(secretKey) >= secretbox.MinKeyLength {
		box, err := secretbox.New(secretKey, false)
		if err != nil {
			return stats, err
		}
		s.SetSecretBox(box)
		slog.Warn("SECRET_KEY is configured but ENCRYPT_SECRETS_AT_REST is disabled; new sensitive writes will remain plaintext on disk (existing enc:v1: rows will still be decrypted on read)")
		return stats, nil
	}

	if strings.TrimSpace(secretKey) != "" {
		slog.Warn("SECRET_KEY is set but shorter than 16 characters and ENCRYPT_SECRETS_AT_REST is disabled; at-rest encryption is inactive",
			"secret_key_len", len(secretKey),
		)
	}
	s.SetSecretBox(nil)
	return stats, nil
}

// SealSecret encrypts val if at-rest encryption is enabled on this Store.
func (s *Store) SealSecret(val string) (string, error) {
	if s == nil {
		return val, nil
	}
	box := s.secretBox.Load()
	if box == nil {
		return val, nil
	}
	return box.Seal(val)
}

// OpenSecret decrypts val if it carries the enc:v1: prefix; legacy plaintext is returned unchanged.
func (s *Store) OpenSecret(val string) (string, error) {
	if !secretbox.IsEncrypted(val) {
		return val, nil
	}
	if s == nil {
		return "", secretbox.ErrMissingKey
	}
	box := s.secretBox.Load()
	if box == nil {
		return "", secretbox.ErrMissingKey
	}
	return box.Open(val)
}

// SealCookie encrypts an accounts.cookie value when at-rest encryption is enabled.
func (s *Store) SealCookie(cookie string) (string, error) {
	return s.SealSecret(cookie)
}

// OpenCookie decrypts an accounts.cookie value (or returns legacy plaintext unchanged).
func (s *Store) OpenCookie(raw string) (string, error) {
	return s.OpenSecret(raw)
}

// SealSupplierConfig encrypts a non-empty suppliers.config_json payload when at-rest
// encryption is enabled. Empty strings and empty JSON objects ("{}") are left as-is.
func (s *Store) SealSupplierConfig(cfgJSON string) (string, error) {
	trimmed := strings.TrimSpace(cfgJSON)
	if trimmed == "" || trimmed == "{}" {
		return cfgJSON, nil
	}
	return s.SealSecret(cfgJSON)
}

// OpenSupplierConfig decrypts a suppliers.config_json payload (or returns legacy plaintext unchanged).
func (s *Store) OpenSupplierConfig(raw string) (string, error) {
	return s.OpenSecret(raw)
}

// EncryptExistingSecrets idempotently encrypts all plaintext sensitive rows in
// `settings`, `suppliers` (`api_key`, `config_json`), `accounts` (`cookie`), and
// `channel_configs` (`secret`, `api_key`).
// Already-encrypted (`enc:v1:`) rows and empty values are skipped without re-encryption.
func (s *Store) EncryptExistingSecrets(ctx context.Context) (SecretMigrationStats, error) {
	var stats SecretMigrationStats
	if s == nil || s.DB == nil {
		return stats, nil
	}
	box := s.secretBox.Load()
	if box == nil || !box.EncryptEnabled() {
		return stats, nil
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return stats, fmt.Errorf("begin encrypt secrets tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Sensitive settings
	type kv struct{ k, v string }
	var settingRows []kv
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return stats, fmt.Errorf("query settings for encryption: %w", err)
	}
	for rows.Next() {
		var item kv
		if scanErr := rows.Scan(&item.k, &item.v); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan setting for encryption: %w", scanErr)
		}
		settingRows = append(settingRows, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, item := range settingRows {
		if !IsSensitiveSettingKey(item.k) || item.v == "" {
			continue
		}
		if secretbox.IsEncrypted(item.v) {
			stats.AlreadyInTargetState++
			continue
		}
		sealed, err := box.Seal(item.v)
		if err != nil {
			return stats, fmt.Errorf("seal setting %q: %w", item.k, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, sealed, item.k); err != nil {
			return stats, fmt.Errorf("update encrypted setting %q: %w", item.k, err)
		}
		stats.SettingsTransformed++
	}

	// 2. Suppliers (api_key and config_json)
	type supRow struct {
		id     int64
		apiKey string
		cfg    string
	}
	var supRows []supRow
	rows, err = tx.QueryContext(ctx, `SELECT id, COALESCE(api_key, ''), COALESCE(config_json, '{}') FROM suppliers`)
	if err != nil {
		return stats, fmt.Errorf("query suppliers for encryption: %w", err)
	}
	for rows.Next() {
		var sr supRow
		if scanErr := rows.Scan(&sr.id, &sr.apiKey, &sr.cfg); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan supplier for encryption: %w", scanErr)
		}
		supRows = append(supRows, sr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, sr := range supRows {
		newKey := sr.apiKey
		newCfg := sr.cfg
		changed := false

		if sr.apiKey != "" {
			if secretbox.IsEncrypted(sr.apiKey) {
				stats.AlreadyInTargetState++
			} else {
				sealed, err := box.Seal(sr.apiKey)
				if err != nil {
					return stats, fmt.Errorf("seal supplier #%d api_key: %w", sr.id, err)
				}
				newKey = sealed
				changed = true
			}
		}
		trimmedCfg := strings.TrimSpace(sr.cfg)
		if trimmedCfg != "" && trimmedCfg != "{}" {
			if secretbox.IsEncrypted(sr.cfg) {
				stats.AlreadyInTargetState++
			} else {
				sealed, err := box.Seal(sr.cfg)
				if err != nil {
					return stats, fmt.Errorf("seal supplier #%d config_json: %w", sr.id, err)
				}
				newCfg = sealed
				changed = true
			}
		}
		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE suppliers SET api_key = ?, config_json = ? WHERE id = ?`, newKey, newCfg, sr.id); err != nil {
				return stats, fmt.Errorf("update encrypted supplier #%d: %w", sr.id, err)
			}
			stats.SuppliersTransformed++
		}
	}

	// 3. Accounts (cookie, proxy_url)
	type acctRow struct {
		id       int64
		cookie   string
		proxyURL string
	}
	var acctRows []acctRow
	acctCols, _ := tableColumns(ctx, tx, "accounts")
	_, hasProxyCol := acctCols["proxy_url"]
	acctSel := `SELECT id, COALESCE(cookie, ''), '' FROM accounts`
	if hasProxyCol {
		acctSel = `SELECT id, COALESCE(cookie, ''), COALESCE(proxy_url, '') FROM accounts`
	}
	rows, err = tx.QueryContext(ctx, acctSel)
	if err != nil {
		return stats, fmt.Errorf("query accounts for encryption: %w", err)
	}
	for rows.Next() {
		var ar acctRow
		if scanErr := rows.Scan(&ar.id, &ar.cookie, &ar.proxyURL); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan account for encryption: %w", scanErr)
		}
		acctRows = append(acctRows, ar)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, ar := range acctRows {
		newCookie := ar.cookie
		newProxy := ar.proxyURL
		changed := false
		if ar.cookie != "" {
			if secretbox.IsEncrypted(ar.cookie) {
				stats.AlreadyInTargetState++
			} else {
				sealed, err := box.Seal(ar.cookie)
				if err != nil {
					return stats, fmt.Errorf("seal account #%d cookie: %w", ar.id, err)
				}
				newCookie = sealed
				changed = true
			}
		}
		if hasProxyCol && ar.proxyURL != "" {
			if secretbox.IsEncrypted(ar.proxyURL) {
				stats.AlreadyInTargetState++
			} else {
				sealed, err := box.Seal(ar.proxyURL)
				if err != nil {
					return stats, fmt.Errorf("seal account #%d proxy_url: %w", ar.id, err)
				}
				newProxy = sealed
				changed = true
			}
		}
		if changed {
			if hasProxyCol {
				if _, err := tx.ExecContext(ctx, `UPDATE accounts SET cookie = ?, proxy_url = ? WHERE id = ?`, newCookie, newProxy, ar.id); err != nil {
					return stats, fmt.Errorf("update encrypted account #%d: %w", ar.id, err)
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE accounts SET cookie = ? WHERE id = ?`, newCookie, ar.id); err != nil {
					return stats, fmt.Errorf("update encrypted account #%d: %w", ar.id, err)
				}
			}
			stats.AccountsTransformed++
		}
	}

	// 4. Channel configs (secret and api_key)
	type chRow struct {
		id     int64
		secret string
		apiKey string
	}
	var chRows []chRow
	rows, err = tx.QueryContext(ctx, `SELECT id, COALESCE(secret, ''), COALESCE(api_key, '') FROM channel_configs`)
	if err != nil {
		return stats, fmt.Errorf("query channel_configs for encryption: %w", err)
	}
	for rows.Next() {
		var cr chRow
		if scanErr := rows.Scan(&cr.id, &cr.secret, &cr.apiKey); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan channel_config for encryption: %w", scanErr)
		}
		chRows = append(chRows, cr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, cr := range chRows {
		newSecret := cr.secret
		newKey := cr.apiKey
		changed := false

		if cr.secret != "" {
			if secretbox.IsEncrypted(cr.secret) {
				stats.AlreadyInTargetState++
			} else {
				sealed, err := box.Seal(cr.secret)
				if err != nil {
					return stats, fmt.Errorf("seal channel_config #%d secret: %w", cr.id, err)
				}
				newSecret = sealed
				changed = true
			}
		}
		if cr.apiKey != "" {
			if secretbox.IsEncrypted(cr.apiKey) {
				stats.AlreadyInTargetState++
			} else {
				sealed, err := box.Seal(cr.apiKey)
				if err != nil {
					return stats, fmt.Errorf("seal channel_config #%d api_key: %w", cr.id, err)
				}
				newKey = sealed
				changed = true
			}
		}
		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE channel_configs SET secret = ?, api_key = ? WHERE id = ?`, newSecret, newKey, cr.id); err != nil {
				return stats, fmt.Errorf("update encrypted channel_config #%d: %w", cr.id, err)
			}
			stats.ChannelsTransformed++
		}
	}

	if err := tx.Commit(); err != nil {
		return stats, fmt.Errorf("commit encrypt secrets tx: %w", err)
	}
	s.InvalidateSettingsCache()
	return stats, nil
}

// DecryptExistingSecrets decrypts all enc:v1: rows in `settings`, `suppliers`
// (`api_key`, `config_json`), `accounts` (`cookie`), and `channel_configs` (`secret`, `api_key`)
// back to plaintext. Intended for the `xyhub decrypt-secrets` downgrade CLI command.
func (s *Store) DecryptExistingSecrets(ctx context.Context) (SecretMigrationStats, error) {
	var stats SecretMigrationStats
	if s == nil || s.DB == nil {
		return stats, nil
	}
	box := s.secretBox.Load()
	if box == nil || !box.CanDecrypt() {
		return stats, secretbox.ErrMissingKey
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return stats, fmt.Errorf("begin decrypt secrets tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1. Settings (decrypt any enc:v1: value regardless of key name)
	type kv struct{ k, v string }
	var settingRows []kv
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return stats, fmt.Errorf("query settings for decryption: %w", err)
	}
	for rows.Next() {
		var item kv
		if scanErr := rows.Scan(&item.k, &item.v); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan setting for decryption: %w", scanErr)
		}
		settingRows = append(settingRows, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, item := range settingRows {
		if !secretbox.IsEncrypted(item.v) {
			if IsSensitiveSettingKey(item.k) && item.v != "" {
				stats.AlreadyInTargetState++
			}
			continue
		}
		plain, err := box.Open(item.v)
		if err != nil {
			return stats, fmt.Errorf("decrypt setting %q: %w", item.k, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, plain, item.k); err != nil {
			return stats, fmt.Errorf("update decrypted setting %q: %w", item.k, err)
		}
		stats.SettingsTransformed++
	}

	// 2. Suppliers
	type supRow struct {
		id     int64
		apiKey string
		cfg    string
	}
	var supRows []supRow
	rows, err = tx.QueryContext(ctx, `SELECT id, COALESCE(api_key, ''), COALESCE(config_json, '{}') FROM suppliers`)
	if err != nil {
		return stats, fmt.Errorf("query suppliers for decryption: %w", err)
	}
	for rows.Next() {
		var sr supRow
		if scanErr := rows.Scan(&sr.id, &sr.apiKey, &sr.cfg); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan supplier for decryption: %w", scanErr)
		}
		supRows = append(supRows, sr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, sr := range supRows {
		newKey := sr.apiKey
		newCfg := sr.cfg
		changed := false

		if secretbox.IsEncrypted(sr.apiKey) {
			plain, err := box.Open(sr.apiKey)
			if err != nil {
				return stats, fmt.Errorf("decrypt supplier #%d api_key: %w", sr.id, err)
			}
			newKey = plain
			changed = true
		} else if sr.apiKey != "" {
			stats.AlreadyInTargetState++
		}

		if secretbox.IsEncrypted(sr.cfg) {
			plain, err := box.Open(sr.cfg)
			if err != nil {
				return stats, fmt.Errorf("decrypt supplier #%d config_json: %w", sr.id, err)
			}
			newCfg = plain
			changed = true
		} else if trimmed := strings.TrimSpace(sr.cfg); trimmed != "" && trimmed != "{}" {
			stats.AlreadyInTargetState++
		}

		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE suppliers SET api_key = ?, config_json = ? WHERE id = ?`, newKey, newCfg, sr.id); err != nil {
				return stats, fmt.Errorf("update decrypted supplier #%d: %w", sr.id, err)
			}
			stats.SuppliersTransformed++
		}
	}

	// 3. Accounts (cookie, proxy_url)
	type acctRow struct {
		id       int64
		cookie   string
		proxyURL string
	}
	var acctRows []acctRow
	acctColsDec, _ := tableColumns(ctx, tx, "accounts")
	_, hasProxyColDec := acctColsDec["proxy_url"]
	acctSelDec := `SELECT id, COALESCE(cookie, ''), '' FROM accounts`
	if hasProxyColDec {
		acctSelDec = `SELECT id, COALESCE(cookie, ''), COALESCE(proxy_url, '') FROM accounts`
	}
	rows, err = tx.QueryContext(ctx, acctSelDec)
	if err != nil {
		return stats, fmt.Errorf("query accounts for decryption: %w", err)
	}
	for rows.Next() {
		var ar acctRow
		if scanErr := rows.Scan(&ar.id, &ar.cookie, &ar.proxyURL); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan account for decryption: %w", scanErr)
		}
		acctRows = append(acctRows, ar)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, ar := range acctRows {
		newCookie := ar.cookie
		newProxy := ar.proxyURL
		changed := false
		if secretbox.IsEncrypted(ar.cookie) {
			plain, err := box.Open(ar.cookie)
			if err != nil {
				return stats, fmt.Errorf("decrypt account #%d cookie: %w", ar.id, err)
			}
			newCookie = plain
			changed = true
		} else if ar.cookie != "" {
			stats.AlreadyInTargetState++
		}
		if hasProxyColDec && secretbox.IsEncrypted(ar.proxyURL) {
			plain, err := box.Open(ar.proxyURL)
			if err != nil {
				return stats, fmt.Errorf("decrypt account #%d proxy_url: %w", ar.id, err)
			}
			newProxy = plain
			changed = true
		} else if hasProxyColDec && ar.proxyURL != "" {
			stats.AlreadyInTargetState++
		}
		if changed {
			if hasProxyColDec {
				if _, err := tx.ExecContext(ctx, `UPDATE accounts SET cookie = ?, proxy_url = ? WHERE id = ?`, newCookie, newProxy, ar.id); err != nil {
					return stats, fmt.Errorf("update decrypted account #%d: %w", ar.id, err)
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE accounts SET cookie = ? WHERE id = ?`, newCookie, ar.id); err != nil {
					return stats, fmt.Errorf("update decrypted account #%d: %w", ar.id, err)
				}
			}
			stats.AccountsTransformed++
		}
	}

	// 4. Channel configs
	type chRow struct {
		id     int64
		secret string
		apiKey string
	}
	var chRows []chRow
	rows, err = tx.QueryContext(ctx, `SELECT id, COALESCE(secret, ''), COALESCE(api_key, '') FROM channel_configs`)
	if err != nil {
		return stats, fmt.Errorf("query channel_configs for decryption: %w", err)
	}
	for rows.Next() {
		var cr chRow
		if scanErr := rows.Scan(&cr.id, &cr.secret, &cr.apiKey); scanErr != nil {
			rows.Close()
			return stats, fmt.Errorf("scan channel_config for decryption: %w", scanErr)
		}
		chRows = append(chRows, cr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()

	for _, cr := range chRows {
		newSecret := cr.secret
		newKey := cr.apiKey
		changed := false

		if secretbox.IsEncrypted(cr.secret) {
			plain, err := box.Open(cr.secret)
			if err != nil {
				return stats, fmt.Errorf("decrypt channel_config #%d secret: %w", cr.id, err)
			}
			newSecret = plain
			changed = true
		} else if cr.secret != "" {
			stats.AlreadyInTargetState++
		}

		if secretbox.IsEncrypted(cr.apiKey) {
			plain, err := box.Open(cr.apiKey)
			if err != nil {
				return stats, fmt.Errorf("decrypt channel_config #%d api_key: %w", cr.id, err)
			}
			newKey = plain
			changed = true
		} else if cr.apiKey != "" {
			stats.AlreadyInTargetState++
		}

		if changed {
			if _, err := tx.ExecContext(ctx, `UPDATE channel_configs SET secret = ?, api_key = ? WHERE id = ?`, newSecret, newKey, cr.id); err != nil {
				return stats, fmt.Errorf("update decrypted channel_config #%d: %w", cr.id, err)
			}
			stats.ChannelsTransformed++
		}
	}

	if err := tx.Commit(); err != nil {
		return stats, fmt.Errorf("commit decrypt secrets tx: %w", err)
	}
	s.InvalidateSettingsCache()
	return stats, nil
}
