package xianyu

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

// CookieCloudSyncResult summarizes a CookieCloud push or pull sync into SQLite.
type CookieCloudSyncResult struct {
	Success       bool     `json:"success"`
	AccountDBID   int64    `json:"account_db_id"`
	AccountID     string   `json:"account_id"`
	Nickname      string   `json:"nickname"`
	CookiesMerged int      `json:"cookies_merged"`
	HasX5Sec      bool     `json:"has_x5sec"`
	DomainsFound  []string `json:"domains_found"`
	Source        string   `json:"source"`
	Message       string   `json:"message"`
}

// deriveCookieCloudPassphrase implements easychen/CookieCloud's exact key derivation:
// passphrase = hex(md5(uuid + "-" + password))[:16]
func deriveCookieCloudPassphrase(uuidStr, password string) (string, error) {
	u := strings.TrimSpace(uuidStr)
	p := strings.TrimSpace(password)
	if u == "" || p == "" {
		return "", errors.New("CookieCloud uuid 和 password 不能为空")
	}
	sum := md5.Sum([]byte(u + "-" + p))
	return hex.EncodeToString(sum[:])[:16], nil
}

// evpBytesToKeyMD5 implements OpenSSL EVP_BytesToKey with MD5 (1 iteration),
// matching CryptoJS.AES.encrypt/decrypt with string passphrases.
func evpBytesToKeyMD5(passphrase, salt []byte, keyLen, ivLen int) (key, iv []byte) {
	total := keyLen + ivLen
	derived := make([]byte, 0, total+md5.Size)
	var prev []byte
	for len(derived) < total {
		h := md5.New()
		if len(prev) > 0 {
			h.Write(prev)
		}
		h.Write(passphrase)
		h.Write(salt)
		prev = h.Sum(nil)
		derived = append(derived, prev...)
	}
	return derived[:keyLen], derived[keyLen : keyLen+ivLen]
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	if padLen == 0 {
		padLen = blockSize
	}
	out := make([]byte, len(data)+padLen)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(padLen)
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("invalid PKCS#7 padded length")
	}
	padLen := int(data[len(data)-1])
	if padLen <= 0 || padLen > blockSize || padLen > len(data) {
		return nil, errors.New("invalid PKCS#7 padding value")
	}
	for i := len(data) - padLen; i < len(data); i++ {
		if int(data[i]) != padLen {
			return nil, errors.New("corrupt PKCS#7 padding bytes")
		}
	}
	return data[:len(data)-padLen], nil
}

// EncryptCookieCloudPayload encrypts plainJSON using the official easychen/CookieCloud
// CryptoJS OpenSSL format ("Salted__" + 8-byte salt + AES-256-CBC PKCS#7, Base64).
func EncryptCookieCloudPayload(uuidStr, password string, plainJSON []byte) (string, error) {
	passphrase, err := deriveCookieCloudPassphrase(uuidStr, password)
	if err != nil {
		return "", err
	}
	salt := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key, iv := evpBytesToKeyMD5([]byte(passphrase), salt, 32, 16)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad(plainJSON, aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

	combined := make([]byte, 0, 16+len(ciphertext))
	combined = append(combined, []byte("Salted__")...)
	combined = append(combined, salt...)
	combined = append(combined, ciphertext...)
	return base64.StdEncoding.EncodeToString(combined), nil
}

// DecryptCookieCloudPayload decrypts a CookieCloud encrypted payload.
// It supports official CryptoJS OpenSSL ("Salted__" + 8-byte salt + EVP_BytesToKey MD5
// AES-256-CBC PKCS#7), AES-128-CBC fixed-key/IV fallback, and optional gzip decompression.
func DecryptCookieCloudPayload(uuidStr, password, encrypted string) ([]byte, error) {
	passphrase, err := deriveCookieCloudPassphrase(uuidStr, password)
	if err != nil {
		return nil, err
	}
	clean := strings.TrimSpace(encrypted)
	if clean == "" {
		return nil, errors.New("encrypted 数据为空")
	}

	raw, err := decodeBase64Flexible(clean)
	if err != nil {
		return nil, fmt.Errorf("Base64 解码失败: %w", err)
	}

	var plain []byte
	if len(raw) >= 16 && bytes.Equal(raw[:8], []byte("Salted__")) {
		salt := raw[8:16]
		ciphertext := raw[16:]
		if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
			return nil, errors.New("CookieCloud 密文长度无效")
		}
		key, iv := evpBytesToKeyMD5([]byte(passphrase), salt, 32, 16)
		decrypted, decErr := decryptAESCBC(key, iv, ciphertext)
		if decErr != nil {
			return nil, fmt.Errorf("CookieCloud 解密失败（请检查 uuid 与 password）: %w", decErr)
		}
		plain = decrypted
	} else {
		// AES-128-CBC fixed-key/IV fallback (passphrase is 16 bytes).
		if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
			return nil, errors.New("CookieCloud 密文格式或长度无效")
		}
		key := []byte(passphrase)
		zeroIV := make([]byte, aes.BlockSize)
		var lastErr error
		for _, iv := range [][]byte{zeroIV, key} {
			cand, decErr := decryptAESCBC(key, iv, raw)
			if decErr != nil {
				lastErr = decErr
				continue
			}
			if isGzipPayload(cand) || json.Valid(bytes.TrimSpace(cand)) {
				plain = cand
				lastErr = nil
				break
			}
			// Keep candidate if no better match is found.
			if plain == nil {
				plain = cand
			}
		}
		if plain == nil {
			return nil, fmt.Errorf("CookieCloud AES-128 解密失败: %w", lastErr)
		}
	}

	if isGzipPayload(plain) {
		gz, gzErr := gzip.NewReader(bytes.NewReader(plain))
		if gzErr != nil {
			return nil, fmt.Errorf("gzip 解压初始化失败: %w", gzErr)
		}
		defer gz.Close()
		unzipped, readErr := io.ReadAll(gz)
		if readErr != nil {
			return nil, fmt.Errorf("gzip 解压失败: %w", readErr)
		}
		plain = unzipped
	}

	return bytes.TrimSpace(plain), nil
}

func decryptAESCBC(key, iv, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(buf, ciphertext)
	return pkcs7Unpad(buf, aes.BlockSize)
}

func decodeBase64Flexible(s string) ([]byte, error) {
	// Strip whitespace/newlines that may appear in wrapped base64.
	compact := strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', ' ', '\t':
			return -1
		default:
			return r
		}
	}, s)
	if b, err := base64.StdEncoding.DecodeString(compact); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(compact, "=")); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(compact); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(compact, "="))
}

func isGzipPayload(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

func goofishDomainPriority(rawDomain string) (prio int, normDomain string) {
	d := strings.ToLower(strings.TrimSpace(rawDomain))
	d = strings.TrimPrefix(d, ".")
	if d == "" {
		return 0, ""
	}
	switch {
	case d == "goofish.com" || strings.HasSuffix(d, ".goofish.com"):
		return 3, d
	case d == "idlefish.com" || strings.HasSuffix(d, ".idlefish.com"):
		return 2, d
	case d == "taobao.com" || strings.HasSuffix(d, ".taobao.com"):
		return 1, d
	default:
		return 0, d
	}
}

// ExtractGoofishCookiesFromCookieCloud parses a decrypted CookieCloud JSON payload and
// extracts cookies belonging to goofish.com, idlefish.com, and taobao.com, giving
// goofish.com precedence over idlefish.com and taobao.com.
func ExtractGoofishCookiesFromCookieCloud(rawPayload []byte) (cookieHeader string, domains []string, count int, err error) {
	trimmed := bytes.TrimSpace(rawPayload)
	if len(trimmed) == 0 {
		return "", nil, 0, errors.New("CookieCloud 载荷为空")
	}

	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return "", nil, 0, fmt.Errorf("CookieCloud JSON 解析失败: %w", err)
	}

	cookieData := root
	if nested, ok := root["cookie_data"].(map[string]any); ok {
		cookieData = nested
	}
	if len(cookieData) == 0 {
		return "", nil, 0, errors.New("CookieCloud 中未包含 cookie_data")
	}

	cookieVals := make(map[string]string)
	cookiePrio := make(map[string]int)
	domainSet := make(map[string]struct{})

	addCookie := func(name, val, dom string) {
		k := strings.TrimSpace(name)
		v := strings.TrimSpace(val)
		if k == "" || v == "" {
			return
		}
		prio, normDom := goofishDomainPriority(dom)
		if prio == 0 {
			return
		}
		domainSet[normDom] = struct{}{}
		if prevPrio, exists := cookiePrio[k]; !exists || prio >= prevPrio {
			cookieVals[k] = v
			cookiePrio[k] = prio
		}
	}

	for domainKey, rawEntries := range cookieData {
		keyPrio, _ := goofishDomainPriority(domainKey)

		switch entries := rawEntries.(type) {
		case []any:
			for _, item := range entries {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				name := strings.TrimSpace(asString(m["name"]))
				val := strings.TrimSpace(asString(m["value"]))
				itemDom := strings.TrimSpace(asString(m["domain"]))
				effectiveDom := itemDom
				if itemPrio, _ := goofishDomainPriority(itemDom); itemPrio == 0 && keyPrio > 0 {
					effectiveDom = domainKey
				}
				addCookie(name, val, effectiveDom)
			}
		case map[string]any:
			if keyPrio > 0 {
				for k, v := range entries {
					addCookie(k, asString(v), domainKey)
				}
			}
		}
	}

	if len(cookieVals) == 0 {
		return "", nil, 0, errors.New("CookieCloud 数据中未找到 goofish.com / idlefish.com / taobao.com Cookie")
	}

	domains = make([]string, 0, len(domainSet))
	for d := range domainSet {
		domains = append(domains, d)
	}
	sort.Strings(domains)

	cookieHeader = MergeCookieString("", cookieVals)
	return cookieHeader, domains, len(cookieVals), nil
}

// ApplyCookieCloudPayload decrypts (or reads raw) CookieCloud data, merges Goofish/Taobao
// cookies into the matching accounts row by unb/munb (or inserts a new account row),
// clears RGV587/expired risk state and circuit breaker via guard, and triggers ForceReconnect.
func ApplyCookieCloudPayload(
	ctx context.Context,
	store *db.Store,
	connMgr *ConnectionManager,
	guard *RiskGuard,
	uuidStr, password, encrypted string,
	rawCookieData map[string]any,
	source string,
) (*CookieCloudSyncResult, error) {
	if store == nil || store.DB == nil {
		return nil, errors.New("database store is nil")
	}
	src := strings.TrimSpace(source)
	if src == "" {
		src = "cookiecloud"
	}

	var rawPayload []byte
	var err error
	if strings.TrimSpace(encrypted) != "" {
		rawPayload, err = DecryptCookieCloudPayload(uuidStr, password, encrypted)
		if err != nil {
			return nil, err
		}
	} else if len(rawCookieData) > 0 {
		rawPayload, err = json.Marshal(rawCookieData)
		if err != nil {
			return nil, fmt.Errorf("序列化 cookie_data 失败: %w", err)
		}
	} else {
		return nil, errors.New("缺少 encrypted 密文或 cookie_data 明文数据")
	}

	cookieHeader, domains, count, err := ExtractGoofishCookiesFromCookieCloud(rawPayload)
	if err != nil {
		return nil, err
	}

	parsedCookies, _ := ParseCookie(cookieHeader)
	accountID := ExtractAccountID(cookieHeader)
	if accountID == "" {
		return nil, errors.New("提取到的 Cookie 缺少 unb/munb 用户标识，请确认浏览器已登录闲鱼")
	}
	hasX5Sec := strings.TrimSpace(parsedCookies["x5sec"]) != ""

	var accDBID int64
	var nickname string
	err = store.DB.QueryRowContext(ctx, `SELECT id, COALESCE(nickname, '') FROM accounts WHERE account_id = ? LIMIT 1`, accountID).Scan(&accDBID, &nickname)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			nowStr := db.FormatUTCTime(db.NowUTC())
			nickname = accountID
			sealedCookie, sealErr := store.SealCookie(cookieHeader)
			if sealErr != nil {
				return nil, fmt.Errorf("加密闲鱼账号 Cookie 失败: %w", sealErr)
			}
			res, insErr := store.DB.ExecContext(ctx, `
				INSERT INTO accounts (
					account_id, nickname, cookie, seller_type, enabled, ws_connected,
					status, cookie_status, last_error, last_seen_at, created_at, updated_at
				) VALUES (?, ?, ?, 'unknown', 1, 0, 'offline', 'valid', '', ?, ?, ?)
			`, accountID, nickname, sealedCookie, nowStr, nowStr, nowStr)
			if insErr != nil {
				return nil, fmt.Errorf("创建闲鱼账号失败: %w", insErr)
			}
			accDBID, _ = res.LastInsertId()
			if guard != nil {
				guard.InspectPlatformResultForRisk(ctx, store, accDBID, map[string]any{"success": true})
			}
		} else {
			return nil, fmt.Errorf("查询账号失败: %w", err)
		}
	} else {
		// Clear any RGV587 / expired state and per-account circuit breaker BEFORE
		// UpdateAccountCookiesByDBID flips cookie_status to 'valid', so RiskGuard
		// observes the prior risk_control/expired status and clears circuitOpenUntil + last_error.
		if guard != nil {
			guard.InspectPlatformResultForRisk(ctx, store, accDBID, map[string]any{"success": true})
		} else {
			nowStr := db.FormatUTCTime(db.NowUTC())
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE accounts SET cookie_status = 'valid', last_error = '', last_seen_at = ?, updated_at = ? WHERE id = ?
			`, nowStr, nowStr, accDBID); uErr != nil {
				slog.Warn("reset account cookie_status before cookiecloud merge failed", "account_id", accDBID, "err", uErr)
			}
		}
		if _, uErr := store.DB.ExecContext(ctx, `
			UPDATE accounts SET keepalive_status = 'ok', keepalive_error = '' WHERE id = ?
		`, accDBID); uErr != nil {
			slog.Warn("clear account keepalive_error on cookiecloud sync failed", "account_id", accDBID, "err", uErr)
		}
		if err := UpdateAccountCookiesByDBID(ctx, store, accDBID, cookieHeader); err != nil {
			return nil, fmt.Errorf("更新账号 Cookie 失败: %w", err)
		}
	}

	if strings.TrimSpace(nickname) == "" {
		nickname = accountID
	}

	if connMgr != nil {
		connMgr.ForceReconnect(ctx, accDBID)
	}

	_ = store.LogAudit(ctx, "system", "cookiecloud.sync", fmt.Sprintf("source=%s account_id=%s db_id=%d merged=%d x5sec=%v domains=%s",
		src, accountID, accDBID, count, hasX5Sec, strings.Join(domains, ",")))

	return &CookieCloudSyncResult{
		Success:       true,
		AccountDBID:   accDBID,
		AccountID:     accountID,
		Nickname:      nickname,
		CookiesMerged: count,
		HasX5Sec:      hasX5Sec,
		DomainsFound:  domains,
		Source:        src,
		Message:       fmt.Sprintf("已同步 %d 个 Cookie 到账号 %s（x5sec=%v）", count, nickname, hasX5Sec),
	}, nil
}

// PullFromCookieCloudServer fetches encrypted cookies from GET <serverURL>/get/<uuid>
// and applies them via ApplyCookieCloudPayload.
func PullFromCookieCloudServer(
	ctx context.Context,
	store *db.Store,
	connMgr *ConnectionManager,
	guard *RiskGuard,
	serverURL, uuidStr, password string,
	client *http.Client,
) (*CookieCloudSyncResult, error) {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	u := strings.TrimSpace(uuidStr)
	p := strings.TrimSpace(password)
	if base == "" {
		return nil, errors.New("CookieCloud server_url 不能为空")
	}
	if u == "" || p == "" {
		return nil, errors.New("CookieCloud uuid 和 password 不能为空")
	}

	if client == nil {
		client = newPooledHTTPClient(30 * time.Second)
	}

	endpoint := base + "/get/" + url.PathEscape(u)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("构造 CookieCloud 请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 CookieCloud 服务器失败: %w", err)
	}
	defer drainAndCloseBody(resp.Body)

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 CookieCloud 响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CookieCloud 服务器返回 HTTP %d: %s", resp.StatusCode, truncateRunes(strings.TrimSpace(string(bodyBytes)), 200))
	}

	var parsed struct {
		Encrypted  string         `json:"encrypted"`
		CookieData map[string]any `json:"cookie_data"`
	}
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return nil, fmt.Errorf("解析 CookieCloud 响应 JSON 失败: %w", err)
	}

	return ApplyCookieCloudPayload(ctx, store, connMgr, guard, u, p, parsed.Encrypted, parsed.CookieData, "pull")
}
