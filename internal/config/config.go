package config

import (
	"bufio"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Settings mirrors app/config.py and holds runtime configuration loaded from
// environment variables and an optional .env file.
type Settings struct {
	DataDir           string
	DatabaseURL       string
	UploadsDir        string
	AdminUsername     string
	AdminPassword     string
	APIToken             string
	SecretKey            string
	EncryptSecretsAtRest bool
	AutomationEnabled    bool
	Host              string
	Port              int
	TrustedProxies    string

	// Optional AI copywriting (OpenAI-compatible)
	AIBaseURL  string
	AIAPIKey   string
	AIModel    string
	AIProxyURL string

	// Optional custom Amap POI key
	AmapKey string

	// Optional notification defaults (can be overridden in DB settings)
	NotifyWeComBotID   string
	NotifyWeComSecret  string
	NotifyWeComChatIDs string
	NotifyWebhookURL   string

	// Scheduler / anti-risk defaults
	RateDefaultText        string
	PolishHour             int
	OrderPollIntervalSec   int
	MutationMinIntervalSec float64
}

// DefaultSettings returns Settings populated with default values matching app/config.py.
func DefaultSettings() *Settings {
	return &Settings{
		DataDir:                "data",
		DatabaseURL:            "sqlite+aiosqlite:///data/xianyu.db",
		AdminUsername:          "admin",
		AutomationEnabled:      false,
		Host:                   "0.0.0.0",
		Port:                   8080,
		TrustedProxies:         "127.0.0.1/32,::1/128",
		RateDefaultText:        "感谢购买，祝您使用愉快！",
		PolishHour:             9,
		OrderPollIntervalSec:   45,
		MutationMinIntervalSec: 2.0,
	}
}

// Load loads settings from .env (if present) and environment variables.
// Existing process environment variables take precedence over .env values.
func Load(envFiles ...string) *Settings {
	if len(envFiles) == 0 {
		envFiles = []string{".env"}
	}
	fileEnv := map[string]string{}
	for _, path := range envFiles {
		if path == "" {
			continue
		}
		parsed, err := parseDotEnv(path)
		if err != nil {
			continue
		}
		for k, v := range parsed {
			fileEnv[k] = v
		}
	}

	getStr := func(key, fallback string) string {
		if v, ok := os.LookupEnv(key); ok {
			return v
		}
		if v, ok := fileEnv[key]; ok {
			return v
		}
		return fallback
	}
	getBool := func(key string, fallback bool) bool {
		raw := strings.TrimSpace(strings.ToLower(getStr(key, "")))
		if raw == "" {
			return fallback
		}
		switch raw {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		default:
			return fallback
		}
	}
	getInt := func(key string, fallback int) int {
		raw := strings.TrimSpace(getStr(key, ""))
		if raw == "" {
			return fallback
		}
		if n, err := strconv.Atoi(raw); err == nil {
			return n
		}
		return fallback
	}
	getFloat := func(key string, fallback float64) float64 {
		raw := strings.TrimSpace(getStr(key, ""))
		if raw == "" {
			return fallback
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
		return fallback
	}

	s := DefaultSettings()
	s.DataDir = getStr("DATA_DIR", s.DataDir)
	defaultDBURL := "sqlite+aiosqlite:///" + filepath.ToSlash(filepath.Join(s.DataDir, "xianyu.db"))
	s.DatabaseURL = getStr("DATABASE_URL", defaultDBURL)
	s.AdminUsername = getStr("ADMIN_USERNAME", s.AdminUsername)
	s.AdminPassword = getStr("ADMIN_PASSWORD", s.AdminPassword)
	s.APIToken = getStr("API_TOKEN", s.APIToken)
	s.SecretKey = getStr("SECRET_KEY", s.SecretKey)
	s.EncryptSecretsAtRest = getBool("ENCRYPT_SECRETS_AT_REST", s.EncryptSecretsAtRest)
	s.AutomationEnabled = getBool("AUTOMATION_ENABLED", s.AutomationEnabled)
	s.Host = getStr("HOST", s.Host)
	s.Port = getInt("PORT", s.Port)
	s.TrustedProxies = getStr("TRUSTED_PROXIES", s.TrustedProxies)

	s.AIBaseURL = getStr("AI_BASE_URL", s.AIBaseURL)
	s.AIAPIKey = getStr("AI_API_KEY", s.AIAPIKey)
	s.AIModel = getStr("AI_MODEL", s.AIModel)
	s.AIProxyURL = getStr("AI_PROXY_URL", s.AIProxyURL)
	s.AmapKey = getStr("AMAP_KEY", s.AmapKey)

	s.NotifyWeComBotID = getStr("NOTIFY_WECOM_BOT_ID", s.NotifyWeComBotID)
	s.NotifyWeComSecret = getStr("NOTIFY_WECOM_SECRET", s.NotifyWeComSecret)
	s.NotifyWeComChatIDs = getStr("NOTIFY_WECOM_CHAT_IDS", s.NotifyWeComChatIDs)
	s.NotifyWebhookURL = getStr("NOTIFY_WEBHOOK_URL", s.NotifyWebhookURL)

	s.RateDefaultText = getStr("RATE_DEFAULT_TEXT", s.RateDefaultText)
	s.PolishHour = getInt("POLISH_HOUR", s.PolishHour)
	s.OrderPollIntervalSec = getInt("ORDER_POLL_INTERVAL_SEC", s.OrderPollIntervalSec)
	s.MutationMinIntervalSec = getFloat("MUTATION_MIN_INTERVAL_SEC", s.MutationMinIntervalSec)

	s.UploadsDir = getStr("UPLOADS_DIR", filepath.Join(s.DataDir, "uploads"))
	return s
}

// ValidateRuntime ensures required production settings are configured.
func (s *Settings) ValidateRuntime() error {
	if len(s.AdminPassword) < 8 {
		return errors.New("请在 .env 设置至少 8 位的 ADMIN_PASSWORD（推荐 12 位以上）")
	}
	return nil
}

// TrustedProxyPrefixes parses TRUSTED_PROXIES (comma-separated CIDRs or bare IPs).
// Empty / "none" / "off" disables trusting any proxy headers.
func (s *Settings) TrustedProxyPrefixes() []netip.Prefix {
	if s == nil {
		return nil
	}
	raw := strings.TrimSpace(s.TrustedProxies)
	if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") {
		return nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		if p, err := netip.ParsePrefix(token); err == nil {
			out = append(out, p.Masked())
			continue
		}
		if addr, err := netip.ParseAddr(token); err == nil {
			unmapped := addr.Unmap()
			out = append(out, netip.PrefixFrom(unmapped, unmapped.BitLen()))
		}
	}
	return out
}

// ListenAddr returns host:port for net/http.
func (s *Settings) ListenAddr() string {
	host := strings.TrimSpace(s.Host)
	if host == "" {
		host = "0.0.0.0"
	}
	return fmt.Sprintf("%s:%d", host, s.Port)
}

// SQLitePath normalizes SQLAlchemy-style or file-style DATABASE_URL into a
// local filesystem path (or ":memory:") suitable for modernc.org/sqlite.
func (s *Settings) SQLitePath() string {
	raw := strings.TrimSpace(s.DatabaseURL)
	if raw == "" {
		return filepath.Join(s.DataDir, "xianyu.db")
	}
	if raw == ":memory:" {
		return ":memory:"
	}
	for _, prefix := range []string{
		"sqlite+aiosqlite:///",
		"sqlite+pysqlite:///",
		"sqlite:///",
		"sqlite://",
	} {
		if strings.HasPrefix(raw, prefix) {
			rest := strings.TrimPrefix(raw, prefix)
			if rest == ":memory:" {
				return ":memory:"
			}
			return rest
		}
	}
	if strings.HasPrefix(raw, "file:") {
		return strings.TrimPrefix(raw, "file:")
	}
	return raw
}

// String returns a safe human-readable summary that never exposes secrets.
func (s *Settings) String() string {
	return fmt.Sprintf(
		"Settings{Host:%q, Port:%d, DataDir:%q, UploadsDir:%q, SQLitePath:%q, AdminUsername:%q, AdminPasswordSet:%t, APITokenSet:%t, SecretKeySet:%t, EncryptSecretsAtRest:%t, AutomationEnabled:%t}",
		s.Host,
		s.Port,
		s.DataDir,
		s.UploadsDir,
		s.SQLitePath(),
		s.AdminUsername,
		s.AdminPassword != "",
		s.APIToken != "",
		s.SecretKey != "",
		s.EncryptSecretsAtRest,
		s.AutomationEnabled,
	)
}

func parseDotEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		out[key] = val
	}
	return out, scanner.Err()
}
