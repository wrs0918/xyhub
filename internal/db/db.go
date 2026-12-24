package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wrs0918/xyhub/internal/secretbox"
	_ "modernc.org/sqlite"
)

type cachedSetting struct {
	val   string
	found bool
	expAt time.Time
}

const settingsCacheTTL = 5 * time.Second

// Store wraps SQLite write (DB) and concurrent read (ReadDB) pools with common helpers.
// DB is kept serialized (1 writer conn) to eliminate SQLITE_BUSY write contention,
// while ReadDB serves concurrent readers in WAL mode without blocking writers.
type Store struct {
	DB     *sql.DB
	ReadDB *sql.DB

	settingsMu    sync.RWMutex
	settingsCache map[string]cachedSetting
	secretBox     atomic.Pointer[secretbox.Box]
}

// Reader returns the concurrent read pool (falling back to DB for :memory: or manually constructed Stores).
func (s *Store) Reader() *sql.DB {
	if s == nil {
		return nil
	}
	if s.ReadDB != nil {
		return s.ReadDB
	}
	return s.DB
}

// Open opens a SQLite database via modernc.org/sqlite with WAL mode,
// tuned pragmas (busy_timeout=15000, synchronous=NORMAL, 64MB cache, MEMORY temp_store,
// 256MB mmap), separate serialized writer + concurrent reader pools, and idempotent migrations.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return nil, fmt.Errorf("db path is empty")
	}

	isMemory := trimmed == ":memory:"
	if !isMemory {
		dir := filepath.Dir(trimmed)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
	}

	writeDSN := buildSQLiteDSN(trimmed, false)
	sqlDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// Single writer connection prevents SQLITE_BUSY storms between concurrent writers in Go.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	if err := PingAndMigrate(ctx, sqlDB); err != nil {
		return nil, errors.Join(err, sqlDB.Close())
	}

	readDB := sqlDB
	if !isMemory {
		readDSN := buildSQLiteDSN(trimmed, true)
		rdb, err := sql.Open("sqlite", readDSN)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("open sqlite read pool: %w", err), sqlDB.Close())
		}
		maxReaders := runtime.NumCPU() * 2
		if maxReaders < 8 {
			maxReaders = 8
		}
		if maxReaders > 32 {
			maxReaders = 32
		}
		rdb.SetMaxOpenConns(maxReaders)
		rdb.SetMaxIdleConns(maxReaders)
		rdb.SetConnMaxLifetime(0)
		readDB = rdb
		readDB.SetConnMaxIdleTime(2 * time.Minute)
		if err := readDB.PingContext(ctx); err != nil {
			return nil, errors.Join(fmt.Errorf("ping sqlite read pool: %w", err), readDB.Close(), sqlDB.Close())
		}
	}

	return &Store{
		DB:            sqlDB,
		ReadDB:        readDB,
		settingsCache: make(map[string]cachedSetting, 16),
	}, nil
}

// PingAndMigrate configures writer pragmas, runs all idempotent schema migrations
// (including EnsureRefactorMigrations), and deduplicates float64-corrupted 19-digit orders.
func PingAndMigrate(ctx context.Context, sqlDB *sql.DB) error {
	if err := sqlDB.PingContext(ctx); err != nil {
		return fmt.Errorf("ping sqlite: %w", err)
	}

	writerPragmas := []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=15000",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA cache_size=-65536",
		"PRAGMA temp_store=MEMORY",
		"PRAGMA mmap_size=268435456",
		"PRAGMA wal_autocheckpoint=1000",
	}
	for _, pragma := range writerPragmas {
		if _, err := sqlDB.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("exec %s: %w", pragma, err)
		}
	}

	if err := Migrate(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate sqlite: %w", err)
	}
	if err := EnsureAICSMigrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate ai cs: %w", err)
	}
	if err := EnsureStockOpsMigrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate stock ops: %w", err)
	}
	if err := EnsureKeepAliveMigrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate keepalive: %w", err)
	}
	if err := EnsurePhase2Migrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate phase2: %w", err)
	}
	if err := EnsureAutopilotMigrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate autopilot: %w", err)
	}
	if err := EnsurePerfMigrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate perf indexes: %w", err)
	}
	if err := EnsureRefactorMigrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate refactor schema: %w", err)
	}
	if err := EnsureP2Migrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate p2 schema: %w", err)
	}
	if err := EnsureP3Migrations(ctx, sqlDB); err != nil {
		return fmt.Errorf("migrate p3 schema: %w", err)
	}
	if merged, err := DedupFloat64CorruptedOrders(ctx, sqlDB); err != nil {
		return fmt.Errorf("dedup float64 corrupted orders: %w", err)
	} else if merged > 0 {
		slog.Info("deduplicated float64-corrupted orders on startup", "merged", merged)
	}
	return nil
}

// Close closes both the read and write SQLite connection pools.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var err1, err2 error
	if s.ReadDB != nil && s.ReadDB != s.DB {
		err1 = s.ReadDB.Close()
	}
	if s.DB != nil {
		err2 = s.DB.Close()
	}
	return errors.Join(err2, err1)
}

func buildSQLiteDSN(path string, readOnly bool) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	params := "_pragma=busy_timeout(15000)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-65536)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(268435456)"
	if readOnly {
		params += "&_pragma=query_only(1)"
	} else {
		params += "&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=wal_autocheckpoint(1000)"
	}
	return path + sep + params
}

// --------------------------------------------------------------------------- UTC timestamp helpers

const utcISOLayout = "2006-01-02T15:04:05.999999+00:00"

// NowUTC returns the current time in UTC.
func NowUTC() time.Time {
	return time.Now().UTC()
}

// FormatUTCTime formats a time in UTC ISO-8601 format with explicit "+00:00"
// offset, matching Python's datetime.isoformat() for UTC-aware datetimes.
func FormatUTCTime(t time.Time) string {
	return t.UTC().Format(utcISOLayout)
}

// FormatUTCTimePtr formats a nullable time pointer into a nullable string pointer.
func FormatUTCTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := FormatUTCTime(*t)
	return &s
}

// ParseUTCTime parses SQLite/SQLAlchemy/RFC3339 timestamp strings into UTC time.Time.
func ParseUTCTime(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999+00:00",
		"2006-01-02 15:04:05.999999-07:00",
		"2006-01-02 15:04:05.999999+00:00",
		"2006-01-02 15:04:05.999999",
		"2006-01-02T15:04:05.999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format: %q", raw)
}

// ParseNullUTCTime parses a sql.NullString into *time.Time (nil if NULL or empty).
func ParseNullUTCTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil, nil
	}
	t, err := ParseUTCTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// --------------------------------------------------------------------------- Settings & Audit helpers

// GetSetting returns the value for key in `settings`, or (defaultVal, false, nil) if absent.
// Results are cached in memory for a short TTL and invalidated immediately by SetSetting.
func (s *Store) GetSetting(ctx context.Context, key, defaultVal string) (string, bool, error) {
	now := time.Now()
	s.settingsMu.RLock()
	if entry, ok := s.settingsCache[key]; ok && now.Before(entry.expAt) {
		s.settingsMu.RUnlock()
		if !entry.found {
			return defaultVal, false, nil
		}
		return entry.val, true, nil
	}
	s.settingsMu.RUnlock()

	var val string
	err := s.Reader().QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		s.settingsMu.Lock()
		if s.settingsCache == nil {
			s.settingsCache = make(map[string]cachedSetting, 16)
		}
		s.settingsCache[key] = cachedSetting{found: false, expAt: now.Add(settingsCacheTTL)}
		s.settingsMu.Unlock()
		return defaultVal, false, nil
	}
	if err != nil {
		return defaultVal, false, err
	}
	if secretbox.IsEncrypted(val) {
		plain, openErr := s.OpenSecret(val)
		if openErr != nil {
			return defaultVal, false, fmt.Errorf("decrypt setting %q: %w", key, openErr)
		}
		val = plain
	}

	s.settingsMu.Lock()
	if s.settingsCache == nil {
		s.settingsCache = make(map[string]cachedSetting, 16)
	}
	s.settingsCache[key] = cachedSetting{val: val, found: true, expAt: now.Add(settingsCacheTTL)}
	s.settingsMu.Unlock()
	return val, true, nil
}

// SetSetting upserts a key/value pair into the `settings` table and updates the in-memory cache.
// Sensitive keys are encrypted at rest when ENCRYPT_SECRETS_AT_REST is enabled on the Store.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	dbVal := value
	if IsSensitiveSettingKey(key) {
		sealed, sealErr := s.SealSecret(value)
		if sealErr != nil {
			return fmt.Errorf("encrypt setting %q: %w", key, sealErr)
		}
		dbVal = sealed
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, dbVal)
	if err != nil {
		return err
	}
	cacheVal := value
	if secretbox.IsEncrypted(value) {
		if plain, openErr := s.OpenSecret(value); openErr == nil {
			cacheVal = plain
		}
	}
	s.settingsMu.Lock()
	if s.settingsCache == nil {
		s.settingsCache = make(map[string]cachedSetting, 16)
	}
	s.settingsCache[key] = cachedSetting{val: cacheVal, found: true, expAt: time.Now().Add(settingsCacheTTL)}
	s.settingsMu.Unlock()
	return nil
}

// InvalidateSettingsCache clears all cached settings entries (useful if settings were updated via raw SQL).
func (s *Store) InvalidateSettingsCache() {
	if s == nil {
		return
	}
	s.settingsMu.Lock()
	clear(s.settingsCache)
	s.settingsMu.Unlock()
}

func parseBoolSetting(raw string) bool {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// IsAutomationEnabled reads the DB-persisted `automation_enabled` switch,
// falling back to envDefault when not present in the database.
func (s *Store) IsAutomationEnabled(ctx context.Context, envDefault bool) (bool, error) {
	raw, found, err := s.GetSetting(ctx, "automation_enabled", "")
	if err != nil {
		return envDefault, err
	}
	if !found {
		return envDefault, nil
	}
	return parseBoolSetting(raw), nil
}

// IsGrowthAutopilotEnabled reads the DB-persisted `growth_autopilot_enabled` kill-switch,
// falling back to envDefault (typically false) when not present in the database.
func (s *Store) IsGrowthAutopilotEnabled(ctx context.Context, envDefault bool) (bool, error) {
	raw, found, err := s.GetSetting(ctx, "growth_autopilot_enabled", "")
	if err != nil {
		return envDefault, err
	}
	if !found {
		return envDefault, nil
	}
	return parseBoolSetting(raw), nil
}

// AutolistConfig holds Phase A auto-list flywheel and Phase A2 rule-lifecycle settings.
type AutolistConfig struct {
	Enabled               bool
	DailyCap              int
	OnlineCap             int
	MinProfitCNY          float64
	MinMarginPct          float64
	ProbeAfterMin         int
	RulesAutocleanEnabled bool
	RulesAutogenEnabled   bool
	RulesAutogenBatchCap  int
	RulesAutogenTotalCap  int
}

// DefaultAutolistConfig returns safe conservative defaults for the auto-list flywheel
// and rule-lifecycle automation.
func DefaultAutolistConfig() AutolistConfig {
	return AutolistConfig{
		Enabled:               false,
		DailyCap:              2,
		OnlineCap:             25,
		MinProfitCNY:          5.0,
		MinMarginPct:          30.0,
		ProbeAfterMin:         45,
		RulesAutocleanEnabled: true,
		RulesAutogenEnabled:   false,
		RulesAutogenBatchCap:  20,
		RulesAutogenTotalCap:  200,
	}
}

// IsRulesAutocleanEnabled reads `rules_autoclean_enabled` (default true).
func (s *Store) IsRulesAutocleanEnabled(ctx context.Context, envDefault bool) (bool, error) {
	raw, found, err := s.GetSetting(ctx, "rules_autoclean_enabled", "")
	if err != nil {
		return envDefault, err
	}
	if !found {
		return envDefault, nil
	}
	return parseBoolSetting(raw), nil
}

// IsRulesAutogenEnabled reads `rules_autogen_enabled` (default false).
func (s *Store) IsRulesAutogenEnabled(ctx context.Context, envDefault bool) (bool, error) {
	raw, found, err := s.GetSetting(ctx, "rules_autogen_enabled", "")
	if err != nil {
		return envDefault, err
	}
	if !found {
		return envDefault, nil
	}
	return parseBoolSetting(raw), nil
}

// IsAutolistEnabled reads the DB-persisted `autolist_enabled` switch,
// completely independent of `growth_autopilot_enabled`.
func (s *Store) IsAutolistEnabled(ctx context.Context, envDefault bool) (bool, error) {
	raw, found, err := s.GetSetting(ctx, "autolist_enabled", "")
	if err != nil {
		return envDefault, err
	}
	if !found {
		return envDefault, nil
	}
	return parseBoolSetting(raw), nil
}

// GetAutolistConfig reads all Phase A auto-list flywheel thresholds with safe defaults.
func (s *Store) GetAutolistConfig(ctx context.Context) (AutolistConfig, error) {
	cfg := DefaultAutolistConfig()
	enabled, err := s.IsAutolistEnabled(ctx, false)
	if err != nil {
		return cfg, fmt.Errorf("read autolist_enabled: %w", err)
	}
	cfg.Enabled = enabled

	if raw, found, gErr := s.GetSetting(ctx, "autolist_daily_cap", ""); gErr != nil {
		return cfg, fmt.Errorf("read autolist_daily_cap: %w", gErr)
	} else if found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 25 {
			cfg.DailyCap = n
		}
	}

	if raw, found, gErr := s.GetSetting(ctx, "autolist_online_cap", ""); gErr != nil {
		return cfg, fmt.Errorf("read autolist_online_cap: %w", gErr)
	} else if found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 50 {
			cfg.OnlineCap = n
		}
	}

	if raw, found, gErr := s.GetSetting(ctx, "autolist_min_profit_cny", ""); gErr != nil {
		return cfg, fmt.Errorf("read autolist_min_profit_cny: %w", gErr)
	} else if found {
		if f, pErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); pErr == nil && f >= 0 {
			cfg.MinProfitCNY = f
		}
	}

	if raw, found, gErr := s.GetSetting(ctx, "autolist_min_margin_pct", ""); gErr != nil {
		return cfg, fmt.Errorf("read autolist_min_margin_pct: %w", gErr)
	} else if found {
		if f, pErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); pErr == nil && f >= 0 && f <= 95 {
			cfg.MinMarginPct = f
		}
	}

	if raw, found, gErr := s.GetSetting(ctx, "autolist_probe_after_min", ""); gErr != nil {
		return cfg, fmt.Errorf("read autolist_probe_after_min: %w", gErr)
	} else if found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 5 && n <= 1440 {
			cfg.ProbeAfterMin = n
		}
	}

	if autoclean, acErr := s.IsRulesAutocleanEnabled(ctx, true); acErr != nil {
		return cfg, fmt.Errorf("read rules_autoclean_enabled: %w", acErr)
	} else {
		cfg.RulesAutocleanEnabled = autoclean
	}

	if autogen, agErr := s.IsRulesAutogenEnabled(ctx, false); agErr != nil {
		return cfg, fmt.Errorf("read rules_autogen_enabled: %w", agErr)
	} else {
		cfg.RulesAutogenEnabled = autogen
	}

	if raw, found, gErr := s.GetSetting(ctx, "rules_autogen_batch_cap", ""); gErr != nil {
		return cfg, fmt.Errorf("read rules_autogen_batch_cap: %w", gErr)
	} else if found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 100 {
			cfg.RulesAutogenBatchCap = n
		}
	}

	if raw, found, gErr := s.GetSetting(ctx, "rules_autogen_total_cap", ""); gErr != nil {
		return cfg, fmt.Errorf("read rules_autogen_total_cap: %w", gErr)
	} else if found {
		if n, pErr := strconv.Atoi(strings.TrimSpace(raw)); pErr == nil && n >= 1 && n <= 2000 {
			cfg.RulesAutogenTotalCap = n
		}
	}

	return cfg, nil
}

// LogAudit appends an audit entry to `audit_logs`, truncating detail to 4000 runes.
func (s *Store) LogAudit(ctx context.Context, actor, action, detail string) error {
	if strings.TrimSpace(actor) == "" {
		actor = "admin"
	}
	runes := []rune(detail)
	if len(runes) > 4000 {
		detail = string(runes[:4000])
	}
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO audit_logs (actor, action, detail, created_at)
		VALUES (?, ?, ?, ?)
	`, actor, action, detail, FormatUTCTime(NowUTC()))
	return err
}
