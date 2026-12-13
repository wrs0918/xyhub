package xianyu

import (
	"bytes"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vmihailenco/msgpack/v5"

	"github.com/wrs0918/xyhub/internal/db"
)

// DefaultAppKey is the default Goofish web MTOP appKey.
const DefaultAppKey = "34839810"

// VideoAppKey is the Goofish video gateway MTOP appKey.
const VideoAppKey = "12574478"

// IMAppKey is the Goofish IM login token appKey.
const IMAppKey = "444e9908a51d1cb236a27862abc769c9"

// DefaultUserAgent is the desktop Chrome User-Agent used for Xianyu web requests.
const DefaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// CanonicalItemURL returns the canonical Goofish web item URL.
func CanonicalItemURL(itemID string) string {
	id := strings.TrimSpace(itemID)
	if id == "" {
		return ""
	}
	return "https://www.goofish.com/item?id=" + id
}

// ParseCookie parses a semicolon-delimited Cookie header into a map.
func ParseCookie(cookieStr string) (map[string]string, error) {
	if strings.TrimSpace(cookieStr) == "" {
		return nil, errors.New("cookies不能为空")
	}
	cookies := make(map[string]string)
	for _, part := range strings.Split(cookieStr, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.IndexByte(part, '='); idx >= 0 {
			k := strings.TrimSpace(part[:idx])
			v := strings.TrimSpace(part[idx+1:])
			if k != "" {
				cookies[k] = v
			}
		}
	}
	return cookies, nil
}

// ExtractAccountID extracts the Xianyu user ID (`unb` or `munb`) from a cookie string.
func ExtractAccountID(cookieStr string) string {
	if strings.TrimSpace(cookieStr) == "" {
		return ""
	}
	cookies, err := ParseCookie(cookieStr)
	if err != nil {
		return ""
	}
	if v := strings.TrimSpace(cookies["unb"]); v != "" {
		return v
	}
	return strings.TrimSpace(cookies["munb"])
}

// ExtractCookiesFromResponse extracts Set-Cookie key/value pairs from an HTTP response.
func ExtractCookiesFromResponse(resp *http.Response) map[string]string {
	result := make(map[string]string)
	if resp == nil {
		return result
	}
	for _, raw := range resp.Header.Values("Set-Cookie") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		part := raw
		if idx := strings.IndexByte(raw, ';'); idx >= 0 {
			part = strings.TrimSpace(raw[:idx])
		}
		if idx := strings.IndexByte(part, '='); idx > 0 {
			k := strings.TrimSpace(part[:idx])
			v := strings.TrimSpace(part[idx+1:])
			if k != "" {
				result[k] = v
			}
		}
	}
	if len(result) == 0 {
		for _, c := range resp.Cookies() {
			if c != nil && strings.TrimSpace(c.Name) != "" {
				result[strings.TrimSpace(c.Name)] = strings.TrimSpace(c.Value)
			}
		}
	}
	return result
}

// MergeCookieString merges updated Set-Cookie key/value pairs into a Cookie header string.
// Preserves key order from cookieStr and appends new keys in deterministic sorted order.
func MergeCookieString(cookieStr string, updates map[string]string) string {
	merged := make(map[string]string)
	var order []string
	seen := make(map[string]bool)

	if strings.TrimSpace(cookieStr) != "" {
		for _, part := range strings.Split(cookieStr, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if idx := strings.IndexByte(part, '='); idx > 0 {
				k := strings.TrimSpace(part[:idx])
				v := strings.TrimSpace(part[idx+1:])
				if k != "" {
					if !seen[k] {
						order = append(order, k)
						seen[k] = true
					}
					merged[k] = v
				}
			}
		}
	}

	if len(updates) > 0 {
		var newKeys []string
		for k, v := range updates {
			ck := strings.TrimSpace(k)
			if ck == "" {
				continue
			}
			if !seen[ck] {
				newKeys = append(newKeys, ck)
				seen[ck] = true
			}
			merged[ck] = strings.TrimSpace(v)
		}
		sort.Strings(newKeys)
		order = append(order, newKeys...)
	}

	parts := make([]string, 0, len(order))
	for _, k := range order {
		parts = append(parts, k+"="+merged[k])
	}
	return strings.Join(parts, "; ")
}

// IsSessionExpiredError returns true when an MTOP ret array indicates an expired login session.
func IsSessionExpiredError(ret []string) bool {
	markers := []string{"SESSION_EXPIRED", "FAIL_SYS_SESSION_EXPIRED", "NOT_LOGIN", "未登录"}
	for _, item := range ret {
		for _, marker := range markers {
			if strings.Contains(item, marker) {
				return true
			}
		}
	}
	return false
}

// GenerateSign computes the MTOP request signature:
// lowercase md5(token + "&" + t + "&" + appKey + "&" + dataJson).
func GenerateSign(t, token, dataJSON, appKey string) string {
	if appKey == "" {
		appKey = DefaultAppKey
	}
	msg := token + "&" + t + "&" + appKey + "&" + dataJSON
	sum := md5.Sum([]byte(msg))
	return hex.EncodeToString(sum[:])
}

var (
	lwpMIDSeq  atomic.Uint64
	lwpUUIDSeq atomic.Uint64
)

// GenerateMID generates a collision-free Goofish LWP message ID safe under high concurrency.
func GenerateMID() string {
	seq := lwpMIDSeq.Add(1)
	prefix := uint64(100000) + (seq % 900000)
	ts := time.Now().UnixMilli()
	return fmt.Sprintf("%d%d 0", prefix, ts)
}

// GenerateUUID generates a collision-free Goofish LWP UUID safe under same-millisecond bursts.
func GenerateUUID() string {
	seq := lwpUUIDSeq.Add(1) % 10000
	return fmt.Sprintf("-%d%04d1", time.Now().UnixMilli(), seq)
}

// GenerateDeviceID generates a Goofish IM device ID bound to userID.
func GenerateDeviceID(userID string) string {
	const chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	b.Grow(37 + len(userID))
	for i := 0; i < 36; i++ {
		switch i {
		case 8, 13, 18, 23:
			b.WriteByte('-')
		case 14:
			b.WriteByte('4')
		case 19:
			rv := rand.Intn(16)
			b.WriteByte(chars[(rv&0x3)|0x8])
		default:
			rv := rand.Intn(16)
			b.WriteByte(chars[rv])
		}
	}
	b.WriteByte('-')
	b.WriteString(userID)
	return b.String()
}

// DecryptMsgPack decodes a Base64-encoded MessagePack payload into a normalized JSON string.
func DecryptMsgPack(b64Data string) (string, error) {
	cleaned := strings.Map(func(r rune) rune {
		if r < 128 {
			return r
		}
		return -1
	}, b64Data)

	raw, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		padded := cleaned
		if mod := len(padded) % 4; mod != 0 {
			padded += strings.Repeat("=", 4-mod)
		}
		raw, err = base64.StdEncoding.DecodeString(padded)
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(cleaned, "="))
			if err != nil {
				return "", fmt.Errorf("base64 decode failed: %w", err)
			}
		}
	}

	dec := msgpack.NewDecoder(bytes.NewReader(raw))
	dec.SetMapDecoder(func(d *msgpack.Decoder) (any, error) {
		n, err := d.DecodeMapLen()
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		m := make(map[string]any, n)
		for i := 0; i < n; i++ {
			k, err := d.DecodeInterface()
			if err != nil {
				return nil, err
			}
			v, err := d.DecodeInterface()
			if err != nil {
				return nil, err
			}
			m[stringifyMsgPackKey(k)] = normalizeMsgPackValue(v)
		}
		return m, nil
	})

	val, err := dec.DecodeInterface()
	if err != nil {
		return "", fmt.Errorf("msgpack decode failed: %w", err)
	}
	norm := normalizeMsgPackValue(val)
	switch norm.(type) {
	case map[string]any, []any:
		encoded, err := json.Marshal(norm)
		if err != nil {
			return "", fmt.Errorf("json marshal failed: %w", err)
		}
		return string(encoded), nil
	default:
		return fmt.Sprint(norm), nil
	}
}

func stringifyMsgPackKey(k any) string {
	switch v := k.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

func normalizeMsgPackValue(v any) any {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeMsgPackValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[stringifyMsgPackKey(k)] = normalizeMsgPackValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeMsgPackValue(item)
		}
		return out
	default:
		return x
	}
}

var (
	cookieMu        sync.Mutex
	acctCookieLocks = make(map[string]*sync.Mutex)
)

func getAccountCookieLock(key string) *sync.Mutex {
	cookieMu.Lock()
	defer cookieMu.Unlock()
	mu, ok := acctCookieLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		acctCookieLocks[key] = mu
	}
	return mu
}

func filterNonEmptyCookies(updates map[string]string) map[string]string {
	out := make(map[string]string, len(updates))
	for k, v := range updates {
		ck := strings.TrimSpace(k)
		cv := strings.TrimSpace(v)
		if ck == "" || cv == "" {
			continue
		}
		out[ck] = cv
	}
	return out
}

func parseNonEmptyCookieUpdates(cookieStr string) map[string]string {
	parsed, err := ParseCookie(cookieStr)
	if err != nil || len(parsed) == 0 {
		return nil
	}
	return filterNonEmptyCookies(parsed)
}

// UpdateAccountCookiesInDB atomically merges non-empty refreshed cookies onto the latest DB
// cookie string for accountID under a per-account mutex.
func UpdateAccountCookiesInDB(ctx context.Context, store *db.Store, accountID string, cookies string) error {
	cleanID := strings.TrimSpace(accountID)
	if store == nil || store.DB == nil || cleanID == "" || strings.TrimSpace(cookies) == "" {
		return nil
	}
	updates := parseNonEmptyCookieUpdates(cookies)
	if len(updates) == 0 {
		return nil
	}

	// Resolve primary key if present so ByDBID and InDB serialize on the same lock.
	var dbID int64
	if err := store.DB.QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_id = ? LIMIT 1`, cleanID).Scan(&dbID); err == nil && dbID > 0 {
		return UpdateAccountCookiesByDBID(ctx, store, dbID, cookies)
	}

	mu := getAccountCookieLock("acct:" + cleanID)
	mu.Lock()
	defer mu.Unlock()

	var dbCookie string
	if err := store.DB.QueryRowContext(ctx, `SELECT COALESCE(cookie, '') FROM accounts WHERE account_id = ?`, cleanID).Scan(&dbCookie); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var err error
	if dbCookie, err = store.OpenCookie(dbCookie); err != nil {
		return fmt.Errorf("decrypt account cookie: %w", err)
	}
	merged := MergeCookieString(dbCookie, updates)
	sealed, err := store.SealCookie(merged)
	if err != nil {
		return fmt.Errorf("encrypt account cookie: %w", err)
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, err = store.DB.ExecContext(ctx, `
		UPDATE accounts
		SET cookie = ?, cookie_status = 'valid', last_seen_at = ?, updated_at = ?
		WHERE account_id = ?
	`, sealed, nowStr, nowStr, cleanID)
	return err
}

// UpdateAccountCookiesByDBID atomically merges non-empty refreshed cookies onto the latest DB
// cookie string for accountDBID under a per-account mutex.
func UpdateAccountCookiesByDBID(ctx context.Context, store *db.Store, accountDBID int64, cookies string) error {
	if store == nil || store.DB == nil || accountDBID <= 0 || strings.TrimSpace(cookies) == "" {
		return nil
	}
	updates := parseNonEmptyCookieUpdates(cookies)
	if len(updates) == 0 {
		return nil
	}

	mu := getAccountCookieLock("id:" + strconv.FormatInt(accountDBID, 10))
	mu.Lock()
	defer mu.Unlock()

	var dbCookie string
	if err := store.DB.QueryRowContext(ctx, `SELECT COALESCE(cookie, '') FROM accounts WHERE id = ?`, accountDBID).Scan(&dbCookie); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var err error
	if dbCookie, err = store.OpenCookie(dbCookie); err != nil {
		return fmt.Errorf("decrypt account cookie: %w", err)
	}
	merged := MergeCookieString(dbCookie, updates)
	sealed, err := store.SealCookie(merged)
	if err != nil {
		return fmt.Errorf("encrypt account cookie: %w", err)
	}
	nowStr := db.FormatUTCTime(db.NowUTC())
	_, err = store.DB.ExecContext(ctx, `
		UPDATE accounts
		SET cookie = ?, cookie_status = 'valid', last_seen_at = ?, updated_at = ?
		WHERE id = ?
	`, sealed, nowStr, nowStr, accountDBID)
	return err
}
