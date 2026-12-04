package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps a *sql.DB connection to SQLite and provides common helpers.
type Store struct {
	DB *sql.DB
}

// Open opens a SQLite database via modernc.org/sqlite with WAL mode,
// busy_timeout=5000, and foreign_keys=ON, then runs idempotent migrations.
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

	dsn := buildSQLiteDSN(trimmed)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	if isMemory {
		// In-memory SQLite databases are per-connection unless kept to 1 conn.
		sqlDB.SetMaxOpenConns(1)
	} else {
		sqlDB.SetMaxOpenConns(4)
		sqlDB.SetMaxIdleConns(2)
	}

	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err := sqlDB.ExecContext(ctx, pragma); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("exec %s: %w", pragma, err)
		}
	}

	if err := Migrate(ctx, sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}

	return &Store{DB: sqlDB}, nil
}

// Close closes the underlying SQLite connection pool.
func (s *Store) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	return s.DB.Close()
}

func buildSQLiteDSN(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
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
func (s *Store) GetSetting(ctx context.Context, key, defaultVal string) (string, bool, error) {
	var val string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return defaultVal, false, nil
	}
	if err != nil {
		return defaultVal, false, err
	}
	return val, true, nil
}

// SetSetting upserts a key/value pair into the `settings` table.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value)
	return err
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
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	default:
		return false, nil
	}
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
