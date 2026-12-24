package xianyu

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

// ErrAccountProxyInvalid indicates an account has a configured proxy_url that cannot be parsed/used.
// Callers MUST fail closed and NEVER fall back to a direct connection.
var ErrAccountProxyInvalid = errors.New("账号独立代理配置无效或不可用（已阻断直连防串 IP）")

type proxyClientCacheEntry struct {
	client *http.Client
}

var (
	accountProxyClientCache sync.Map // map[string]*http.Client
	globalProxyStoreMu      sync.RWMutex
	globalProxyStore        *db.Store
)

// SetGlobalProxyStore registers the store used by MTOPCall and WS dialers to resolve
// per-account outbound proxies without changing every caller signature.
func SetGlobalProxyStore(store *db.Store) {
	globalProxyStoreMu.Lock()
	globalProxyStore = store
	globalProxyStoreMu.Unlock()
}

func getGlobalProxyStore() *db.Store {
	globalProxyStoreMu.RLock()
	defer globalProxyStoreMu.RUnlock()
	return globalProxyStore
}

// MaskProxyURL hides credentials in a proxy URL before sending to UI/logs.
func MaskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "***"
	}
	if u.User != nil {
		u.User = url.UserPassword("***", "***")
	}
	return u.String()
}

// ValidateProxyURL checks that raw is a valid http, https, or socks5 proxy URL with a host.
func ValidateProxyURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: 格式错误", ErrAccountProxyInvalid)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("%w: 仅支持 http/https/socks5 协议", ErrAccountProxyInvalid)
	}
	return u, nil
}

// BuildProxyHTTPClient builds (or returns cached) an *http.Client bound strictly to proxyURL.
// Never falls back to direct connections.
func BuildProxyHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	u, err := ValidateProxyURL(proxyURL)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, nil
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cacheKey := fmt.Sprintf("%s|%d", u.String(), int64(timeout))
	if cached, ok := accountProxyClientCache.Load(cacheKey); ok {
		return cached.(*http.Client), nil
	}

	baseDialer := &net.Dialer{Timeout: 12 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   12 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme == "socks5" || scheme == "socks5h" {
		proxyAddr := u.Host
		if _, _, splitErr := net.SplitHostPort(proxyAddr); splitErr != nil {
			proxyAddr = net.JoinHostPort(proxyAddr, "1080")
		}
		var user, pass string
		if u.User != nil {
			user = u.User.Username()
			pass, _ = u.User.Password()
		}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialSOCKS5(ctx, baseDialer, proxyAddr, addr, user, pass)
		}
	} else {
		tr.Proxy = http.ProxyURL(u)
		tr.DialContext = baseDialer.DialContext
	}

	cli := &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
	accountProxyClientCache.Store(cacheKey, cli)
	return cli, nil
}

// ResolveAccountHTTPClient returns override if non-nil; otherwise resolves accounts.proxy_url.
// Returns (nil, nil) when no proxy is configured. Returns non-nil error if a proxy IS configured
// but invalid/undecryptable — callers MUST fail closed and never dial directly.
func ResolveAccountHTTPClient(ctx context.Context, store *db.Store, accountDBID int64, override *http.Client) (*http.Client, error) {
	if override != nil {
		return override, nil
	}
	if store == nil {
		store = getGlobalProxyStore()
	}
	if store == nil || store.Reader() == nil || accountDBID <= 0 {
		return nil, nil
	}
	var rawProxy string
	if err := store.Reader().QueryRowContext(ctx, `SELECT COALESCE(proxy_url, '') FROM accounts WHERE id = ?`, accountDBID).Scan(&rawProxy); err != nil {
		if isMissingTableErr(err) || strings.Contains(strings.ToLower(err.Error()), "no such column") {
			return nil, nil
		}
		return nil, nil
	}
	rawProxy = strings.TrimSpace(rawProxy)
	if rawProxy == "" {
		return nil, nil
	}
	plainProxy, err := store.OpenSecret(rawProxy)
	if err != nil {
		return nil, fmt.Errorf("%w: 解密代理配置失败", ErrAccountProxyInvalid)
	}
	plainProxy = strings.TrimSpace(plainProxy)
	if plainProxy == "" {
		return nil, nil
	}
	return BuildProxyHTTPClient(plainProxy, 30*time.Second)
}

// TestAccountProxy checks connectivity to https://www.goofish.com through proxyURL.
func TestAccountProxy(ctx context.Context, proxyURL string) (statusCode int, latencyMs int64, err error) {
	cli, err := BuildProxyHTTPClient(proxyURL, 15*time.Second)
	if err != nil {
		return 0, 0, err
	}
	if cli == nil {
		return 0, 0, errors.New("未填写代理地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.goofish.com/", nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("User-Agent", LWPUserAgent)
	start := time.Now()
	resp, err := cli.Do(req)
	latencyMs = time.Since(start).Milliseconds()
	if err != nil {
		return 0, latencyMs, fmt.Errorf("代理连接失败（未回落直连）: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, latencyMs, nil
}

// dialSOCKS5 implements a minimal stdlib RFC 1928/1929 SOCKS5 TCP CONNECT client (zero external deps).
func dialSOCKS5(ctx context.Context, d *net.Dialer, proxyAddr, targetAddr, user, pass string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, fmt.Errorf("invalid target addr %q: %w", targetAddr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid target port %q", portStr)
	}
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("socks5 dial proxy: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	if dl, hasDL := ctx.Deadline(); hasDL {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}

	// 1. Greeting
	if user != "" || pass != "" {
		if _, err := conn.Write([]byte{0x05, 0x02, 0x00, 0x02}); err != nil {
			return nil, fmt.Errorf("socks5 greeting: %w", err)
		}
	} else {
		if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
			return nil, fmt.Errorf("socks5 greeting: %w", err)
		}
	}
	var greetResp [2]byte
	if _, err := io.ReadFull(conn, greetResp[:]); err != nil {
		return nil, fmt.Errorf("socks5 greeting resp: %w", err)
	}
	if greetResp[0] != 0x05 {
		return nil, errors.New("socks5 invalid version")
	}
	switch greetResp[1] {
	case 0x00:
		// No auth
	case 0x02:
		if len(user) > 255 || len(pass) > 255 {
			return nil, errors.New("socks5 credentials too long")
		}
		buf := make([]byte, 0, 3+len(user)+len(pass))
		buf = append(buf, 0x01, byte(len(user)))
		buf = append(buf, user...)
		buf = append(buf, byte(len(pass)))
		buf = append(buf, pass...)
		if _, err := conn.Write(buf); err != nil {
			return nil, fmt.Errorf("socks5 auth write: %w", err)
		}
		var authResp [2]byte
		if _, err := io.ReadFull(conn, authResp[:]); err != nil {
			return nil, fmt.Errorf("socks5 auth resp: %w", err)
		}
		if authResp[1] != 0x00 {
			return nil, errors.New("socks5 authentication rejected")
		}
	default:
		return nil, fmt.Errorf("socks5 unsupported auth method: %d", greetResp[1])
	}

	// 2. CONNECT request (remote DNS via domain ATYP=0x03)
	if len(host) > 255 {
		return nil, errors.New("socks5 domain too long")
	}
	reqBuf := make([]byte, 0, 7+len(host))
	reqBuf = append(reqBuf, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	reqBuf = append(reqBuf, host...)
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], uint16(port))
	reqBuf = append(reqBuf, portBytes[:]...)
	if _, err := conn.Write(reqBuf); err != nil {
		return nil, fmt.Errorf("socks5 connect write: %w", err)
	}

	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return nil, fmt.Errorf("socks5 connect resp: %w", err)
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		return nil, fmt.Errorf("socks5 connect failed code=%d", hdr[1])
	}
	switch hdr[3] {
	case 0x01: // IPv4
		var skip [6]byte
		if _, err := io.ReadFull(conn, skip[:]); err != nil {
			return nil, err
		}
	case 0x04: // IPv6
		var skip [18]byte
		if _, err := io.ReadFull(conn, skip[:]); err != nil {
			return nil, err
		}
	case 0x03: // Domain
		var ln [1]byte
		if _, err := io.ReadFull(conn, ln[:]); err != nil {
			return nil, err
		}
		skip := make([]byte, int(ln[0])+2)
		if _, err := io.ReadFull(conn, skip); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("socks5 unknown atyp=%d", hdr[3])
	}

	_ = conn.SetDeadline(time.Time{})
	ok = true
	return conn, nil
}
