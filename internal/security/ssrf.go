package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	ErrSSRFBlocked   = errors.New("ssrf_blocked")
	ErrConfigInvalid = errors.New("config_error")
)

var blockedHostnames = map[string]struct{}{
	"metadata.google.internal": {},
	"metadata":                 {},
	"instance-data":            {},
}

var (
	cloudMetadataIPv4 = netip.MustParseAddr("100.100.100.200")
	cloudMetadataIPv6 = netip.MustParseAddr("fd00:ec2::254")
)

// SSRFOptions controls URL/IP validation behavior.
type SSRFOptions struct {
	AllowPrivate bool
	ResolveDNS   bool
	DNSTimeout   time.Duration
}

// AssertURLAllowed validates a URL with DNS resolution enabled by default.
func AssertURLAllowed(ctx context.Context, rawURL string, allowPrivate bool) (string, error) {
	return ValidateURL(ctx, rawURL, SSRFOptions{
		AllowPrivate: allowPrivate,
		ResolveDNS:   true,
		DNSTimeout:   5 * time.Second,
	})
}

// ValidateURL validates that rawURL uses http(s), has no embedded credentials,
// does not target cloud metadata / link-local / multicast / reserved addresses,
// and does not target loopback / RFC1918 / ULA private networks unless AllowPrivate is true.
func ValidateURL(ctx context.Context, rawURL string, opts SSRFOptions) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: URL 格式无效", ErrConfigInvalid)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: 地址必须以 http:// 或 https:// 开头", ErrConfigInvalid)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%w: 地址不允许内嵌账号密码", ErrConfigInvalid)
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(parsed.Hostname())), ".")
	if host == "" {
		return "", fmt.Errorf("%w: 地址缺少主机名", ErrConfigInvalid)
	}
	if _, blocked := blockedHostnames[host]; blocked {
		return "", fmt.Errorf("%w: 禁止访问云元数据地址 %s", ErrSSRFBlocked, host)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		if !opts.AllowPrivate {
			return "", fmt.Errorf("%w: 禁止访问本机地址 %s", ErrSSRFBlocked, host)
		}
		return trimmed, nil
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if err := CheckIP(addr, opts.AllowPrivate, host); err != nil {
			return "", err
		}
		return trimmed, nil
	}

	if !opts.ResolveDNS {
		return trimmed, nil
	}

	timeout := opts.DNSTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	dnsCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	addrs, err := net.DefaultResolver.LookupNetIP(dnsCtx, "ip", host)
	if err != nil {
		// DNS resolution errors will surface naturally as network errors on actual request.
		return trimmed, nil
	}
	for _, addr := range addrs {
		if err := CheckIP(addr, opts.AllowPrivate, host); err != nil {
			return "", err
		}
	}
	return trimmed, nil
}

// CheckIP checks whether an IP address is allowed under SSRF rules.
func CheckIP(addr netip.Addr, allowPrivate bool, host string) error {
	ip := addr.Unmap()
	if !ip.IsValid() {
		return fmt.Errorf("%w: 无效 IP 地址 %s", ErrSSRFBlocked, host)
	}
	if ip == cloudMetadataIPv4 || ip == cloudMetadataIPv6 {
		return fmt.Errorf("%w: 禁止访问云元数据地址 %s", ErrSSRFBlocked, host)
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("%w: 禁止访问受限地址 %s", ErrSSRFBlocked, host)
	}
	if isReservedIP(ip) {
		return fmt.Errorf("%w: 禁止访问保留地址 %s", ErrSSRFBlocked, host)
	}
	if (ip.IsPrivate() || ip.IsLoopback()) && !allowPrivate {
		return fmt.Errorf("%w: 地址 %s 指向内网/本机，默认禁止", ErrSSRFBlocked, host)
	}
	return nil
}

func isReservedIP(ip netip.Addr) bool {
	if ip.Is4() {
		b := ip.As4()
		// 0.0.0.0/8, 100.64.0.0/10 (CGNAT), 240.0.0.0/4 (reserved/broadcast)
		if b[0] == 0 || (b[0] == 100 && b[1] >= 64 && b[1] <= 127) || b[0] >= 240 {
			return true
		}
	}
	return false
}

// NewSafeTransport builds an *http.Transport that validates dialed remote IP
// addresses against SSRF rules without falling back to raw hostname dialing.
func NewSafeTransport(timeout time.Duration, allowPrivate bool) *http.Transport {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   min(timeout, 10*time.Second),
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy: nil, // do not inherit arbitrary env proxy for SSRF-guarded calls
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			normalizedHost := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
			if normalizedHost == "" {
				return nil, fmt.Errorf("%w: 地址缺少主机名", ErrConfigInvalid)
			}
			if _, blocked := blockedHostnames[normalizedHost]; blocked {
				return nil, fmt.Errorf("%w: 禁止访问云元数据地址 %s", ErrSSRFBlocked, normalizedHost)
			}
			if normalizedHost == "localhost" || strings.HasSuffix(normalizedHost, ".localhost") {
				if !allowPrivate {
					return nil, fmt.Errorf("%w: 禁止访问本机地址 %s", ErrSSRFBlocked, normalizedHost)
				}
			}
			if ip, err := netip.ParseAddr(normalizedHost); err == nil {
				if err := CheckIP(ip, allowPrivate, normalizedHost); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", normalizedHost)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%w: DNS 解析未返回可用 IP: %s", ErrSSRFBlocked, normalizedHost)
			}
			for _, ip := range ips {
				if err := CheckIP(ip, allowPrivate, normalizedHost); err != nil {
					return nil, err
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("无法连接到目标主机 %s", normalizedHost)
		},
	}
}

// NewSafeHTTPClient builds an *http.Client that disables HTTP redirects and
// validates dialed remote IP addresses against SSRF rules.
func NewSafeHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: NewSafeTransport(timeout, allowPrivate),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
