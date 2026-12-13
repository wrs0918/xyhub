package security

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
	"golang.org/x/crypto/pbkdf2"
	"golang.org/x/crypto/scrypt"
)

const (
	SessionCookieName = "xy_session"
	SessionTTL        = 12 * time.Hour

	scryptN      = 1 << 15 // 32768 (matches app/security.py hashlib.scrypt n=2**15)
	scryptR      = 8
	scryptP      = 1
	scryptKeyLen = 32

	pbkdf2Iterations = 210000
	pbkdf2KeyLen     = 32
)

// AuthPrincipal identifies the authenticated caller for a request.
type AuthPrincipal struct {
	Username  string
	AuthMode  string // "session" | "bearer"
	CSRFToken string
	TokenHash string
}

type principalContextKey struct{}

// WithPrincipal attaches an AuthPrincipal to a context.
func WithPrincipal(ctx context.Context, p *AuthPrincipal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext retrieves the AuthPrincipal from a context, if any.
func PrincipalFromContext(ctx context.Context) (*AuthPrincipal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(*AuthPrincipal)
	return p, ok && p != nil
}

// --------------------------------------------------------------------------- Password hashing

// HashPassword hashes a password using scrypt with parameters identical to
// Python app/security.py (`<salt_hex>:<hash_hex>`), ensuring full DB compatibility.
func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", errors.New("密码至少 8 位")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptKeyLen)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(salt) + ":" + hex.EncodeToString(dk), nil
}

// HashPasswordPBKDF2 hashes a password using PBKDF2-SHA256 (`pbkdf2_sha256$<iter>$<salt_hex>$<hash_hex>`).
func HashPasswordPBKDF2(password string) (string, error) {
	if len(password) < 8 {
		return "", errors.New("密码至少 8 位")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2.Key([]byte(password), salt, pbkdf2Iterations, pbkdf2KeyLen, sha256.New)
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s", pbkdf2Iterations, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPassword verifies a plaintext password against either:
//   - Python app/security.py scrypt format: `<salt_hex>:<hash_hex>`
//   - PBKDF2-SHA256 format: `pbkdf2_sha256$<iterations>$<salt_hex>$<hash_hex>`
func VerifyPassword(password, encoded string) bool {
	if password == "" || encoded == "" {
		return false
	}

	if strings.HasPrefix(encoded, "pbkdf2_sha256$") {
		parts := strings.Split(encoded, "$")
		if len(parts) != 4 {
			return false
		}
		iters, err := strconv.Atoi(parts[1])
		if err != nil || iters < 10000 {
			return false
		}
		salt, err := hex.DecodeString(parts[2])
		if err != nil || len(salt) == 0 {
			return false
		}
		expected, err := hex.DecodeString(parts[3])
		if err != nil || len(expected) == 0 {
			return false
		}
		actual := pbkdf2.Key([]byte(password), salt, iters, len(expected), sha256.New)
		return subtle.ConstantTimeCompare(actual, expected) == 1
	}

	saltHex, expectedHex, ok := strings.Cut(encoded, ":")
	if !ok || saltHex == "" || expectedHex == "" {
		return false
	}
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := hex.DecodeString(expectedHex)
	if err != nil || len(expected) == 0 {
		return false
	}
	actual, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomURLSafe(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// --------------------------------------------------------------------------- Admin password & API token management

// EnsureAdminPasswordHash initializes or re-syncs admin_password_hash in settings
// whenever .env ADMIN_PASSWORD changes (mirroring app/security.py).
func EnsureAdminPasswordHash(ctx context.Context, store *db.Store, cfg *config.Settings) (string, error) {
	stored, hasStored, err := store.GetSetting(ctx, "admin_password_hash", "")
	if err != nil {
		return "", err
	}
	envDigestRow, hasEnvDigest, err := store.GetSetting(ctx, "admin_password_env_digest", "")
	if err != nil {
		return "", err
	}
	sourceRow, hasSource, err := store.GetSetting(ctx, "admin_password_source", "")
	if err != nil {
		return "", err
	}

	currentEnvDigest := ""
	if cfg.AdminPassword != "" {
		currentEnvDigest = sha256Hex(cfg.AdminPassword)
	}

	if !hasStored || stored == "" {
		if err := cfg.ValidateRuntime(); err != nil {
			return "", err
		}
		hashed, err := HashPassword(cfg.AdminPassword)
		if err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "admin_password_hash", hashed); err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "admin_password_env_digest", currentEnvDigest); err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "admin_password_source", "env"); err != nil {
			return "", err
		}
		return hashed, nil
	}

	if len(cfg.AdminPassword) >= 8 && hasEnvDigest && envDigestRow != currentEnvDigest {
		hashed, err := HashPassword(cfg.AdminPassword)
		if err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "admin_password_hash", hashed); err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "admin_password_env_digest", currentEnvDigest); err != nil {
			return "", err
		}
		if hasSource {
			_ = store.SetSetting(ctx, "admin_password_source", "env")
		}
		return hashed, nil
	}

	if len(cfg.AdminPassword) >= 8 && !hasEnvDigest {
		if !hasSource || sourceRow != "manual" {
			hashed, err := HashPassword(cfg.AdminPassword)
			if err != nil {
				return "", err
			}
			if err := store.SetSetting(ctx, "admin_password_hash", hashed); err != nil {
				return "", err
			}
			stored = hashed
		}
		if err := store.SetSetting(ctx, "admin_password_env_digest", currentEnvDigest); err != nil {
			return "", err
		}
	}

	return stored, nil
}

// EnsureAPIToken returns the active API token (from DB or .env, auto-generating if empty).
func EnsureAPIToken(ctx context.Context, store *db.Store, cfg *config.Settings) (string, error) {
	stored, hasStored, err := store.GetSetting(ctx, "api_token", "")
	if err != nil {
		return "", err
	}
	envDigestRow, hasEnvDigest, err := store.GetSetting(ctx, "api_token_env_digest", "")
	if err != nil {
		return "", err
	}

	envToken := strings.TrimSpace(cfg.APIToken)
	envDigest := ""
	if envToken != "" {
		envDigest = sha256Hex(envToken)
	}

	if !hasStored || strings.TrimSpace(stored) == "" {
		token := envToken
		if token == "" {
			rnd, err := randomURLSafe(32)
			if err != nil {
				return "", err
			}
			token = "xy_" + rnd
		}
		if err := store.SetSetting(ctx, "api_token", token); err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "api_token_env_digest", envDigest); err != nil {
			return "", err
		}
		return token, nil
	}

	if envToken != "" && (!hasEnvDigest || envDigestRow != envDigest) {
		if err := store.SetSetting(ctx, "api_token", envToken); err != nil {
			return "", err
		}
		if err := store.SetSetting(ctx, "api_token_env_digest", envDigest); err != nil {
			return "", err
		}
		return envToken, nil
	}

	return stored, nil
}

// RegenerateAPIToken generates and persists a brand-new `xy_` bearer token.
func RegenerateAPIToken(ctx context.Context, store *db.Store) (string, error) {
	rnd, err := randomURLSafe(32)
	if err != nil {
		return "", err
	}
	token := "xy_" + rnd
	if err := store.SetSetting(ctx, "api_token", token); err != nil {
		return "", err
	}
	return token, nil
}

// VerifyBearerToken checks a candidate bearer token using constant-time comparison.
// If the database already stores an api_token, only that token is accepted (so rotating
// the token via admin UI immediately revokes any previous .env API_TOKEN). The .env
// API_TOKEN is only used to seed DB when no api_token has been persisted yet.
func VerifyBearerToken(ctx context.Context, store *db.Store, cfg *config.Settings, candidate string) (bool, error) {
	token := strings.TrimSpace(candidate)
	if token == "" {
		return false, nil
	}
	stored, hasStored, err := store.GetSetting(ctx, "api_token", "")
	if err != nil {
		return false, err
	}
	stored = strings.TrimSpace(stored)
	if hasStored && stored != "" {
		return subtle.ConstantTimeCompare([]byte(token), []byte(stored)) == 1, nil
	}
	active, err := EnsureAPIToken(ctx, store, cfg)
	if err != nil {
		return false, err
	}
	return active != "" && subtle.ConstantTimeCompare([]byte(token), []byte(active)) == 1, nil
}

// ExtractBearerFromRequest extracts the token from `Authorization: Bearer <token>`.
func ExtractBearerFromRequest(r *http.Request) (string, bool) {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHeader) >= 7 && strings.EqualFold(authHeader[:7], "bearer ") {
		return strings.TrimSpace(authHeader[7:]), true
	}
	return "", false
}

// --------------------------------------------------------------------------- Admin sessions & HTTP middleware

// CreateSession creates a new 12-hour admin session and purges expired rows.
func CreateSession(ctx context.Context, store *db.Store) (token string, csrf string, err error) {
	token, err = randomURLSafe(32)
	if err != nil {
		return "", "", err
	}
	csrf, err = randomURLSafe(24)
	if err != nil {
		return "", "", err
	}

	now := db.NowUTC()
	expiresAt := now.Add(SessionTTL)
	_, _ = store.DB.ExecContext(ctx, `DELETE FROM admin_sessions WHERE expires_at < ?`, db.FormatUTCTime(now))
	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO admin_sessions (token_hash, csrf_token, expires_at, created_at)
		VALUES (?, ?, ?, ?)
	`, sha256Hex(token), csrf, db.FormatUTCTime(expiresAt), db.FormatUTCTime(now))
	if err != nil {
		return "", "", err
	}
	return token, csrf, nil
}

// DeleteSession removes an admin session by its token hash.
func DeleteSession(ctx context.Context, store *db.Store, tokenHash string) error {
	_, err := store.DB.ExecContext(ctx, `DELETE FROM admin_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteOtherSessions revokes all admin sessions except keepTokenHash.
// When keepTokenHash is empty, all admin sessions are revoked.
func DeleteOtherSessions(ctx context.Context, store *db.Store, keepTokenHash string) error {
	if strings.TrimSpace(keepTokenHash) == "" {
		_, err := store.DB.ExecContext(ctx, `DELETE FROM admin_sessions`)
		return err
	}
	_, err := store.DB.ExecContext(ctx, `DELETE FROM admin_sessions WHERE token_hash != ?`, keepTokenHash)
	return err
}

// SetSessionCookie writes the HttpOnly session cookie onto the HTTP response.
func SetSessionCookie(w http.ResponseWriter, token string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie expires the session cookie.
func ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// AuthenticateRequest verifies either a Bearer API token or an admin session
// cookie (+ X-CSRF-Token on mutating HTTP methods).
func AuthenticateRequest(ctx context.Context, store *db.Store, cfg *config.Settings, r *http.Request) (*AuthPrincipal, int, error) {
	if bearer, hasBearer := ExtractBearerFromRequest(r); hasBearer {
		ok, err := VerifyBearerToken(ctx, store, cfg, bearer)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		if !ok {
			return nil, http.StatusUnauthorized, errors.New("API Token 无效或已失效")
		}
		return &AuthPrincipal{
			Username: cfg.AdminUsername,
			AuthMode: "bearer",
		}, http.StatusOK, nil
	}

	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return nil, http.StatusUnauthorized, errors.New("请先登录或携带 Authorization: Bearer <API_TOKEN>")
	}

	tokenHash := sha256Hex(cookie.Value)
	var csrfToken, expiresRaw string
	err = store.DB.QueryRowContext(ctx, `
		SELECT csrf_token, expires_at FROM admin_sessions WHERE token_hash = ?
	`, tokenHash).Scan(&csrfToken, &expiresRaw)
	if err == sql.ErrNoRows {
		return nil, http.StatusUnauthorized, errors.New("登录已过期，请重新登录")
	}
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}

	expiresAt, err := db.ParseUTCTime(expiresRaw)
	if err != nil || !expiresAt.After(db.NowUTC()) {
		return nil, http.StatusUnauthorized, errors.New("登录已过期，请重新登录")
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		gotCSRF := r.Header.Get("X-CSRF-Token")
		if subtle.ConstantTimeCompare([]byte(gotCSRF), []byte(csrfToken)) != 1 {
			return nil, http.StatusForbidden, errors.New("请求校验失败，请刷新页面")
		}
	}

	return &AuthPrincipal{
		Username:  cfg.AdminUsername,
		AuthMode:  "session",
		CSRFToken: csrfToken,
		TokenHash: tokenHash,
	}, http.StatusOK, nil
}

// RequireAdmin returns net/http middleware that enforces session or bearer auth.
func RequireAdmin(store *db.Store, cfg *config.Settings) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, status, err := AuthenticateRequest(r.Context(), store, cfg, r)
			if err != nil {
				writeJSONError(w, status, err.Error())
				return
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	}
}

// RequireBearer returns net/http middleware that enforces Bearer API token auth (e.g. MCP).
func RequireBearer(store *db.Store, cfg *config.Settings) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bearer, hasBearer := ExtractBearerFromRequest(r)
			if !hasBearer {
				writeJSONError(w, http.StatusUnauthorized, "MCP 接口需要有效的 Authorization: Bearer <API_TOKEN>")
				return
			}
			ok, err := VerifyBearerToken(r.Context(), store, cfg, bearer)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "鉴权校验失败")
				return
			}
			if !ok {
				writeJSONError(w, http.StatusUnauthorized, "MCP 接口需要有效的 Authorization: Bearer <API_TOKEN>")
				return
			}
			principal := &AuthPrincipal{Username: cfg.AdminUsername, AuthMode: "bearer"}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	}
}

func writeJSONError(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"detail": detail})
}
