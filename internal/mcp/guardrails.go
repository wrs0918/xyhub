package mcp

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/config"
)

const (
	DefaultMCPGlobalRateLimit     = 60
	DefaultMCPHighImpactRateLimit = 15
	DefaultMCPRateWindow          = time.Minute
	MCPRateLimitErrorCode         = -32029
	MCPRateLimitErrorMessage      = "操作过于频繁，已触发 MCP 限流保护，请稍后重试"
)

func extractPeerIP(remoteAddr string) (netip.Addr, string) {
	raw := strings.TrimSpace(remoteAddr)
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		host = raw
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		unmapped := addr.Unmap()
		return unmapped, unmapped.String()
	}
	return netip.Addr{}, host
}

func isTrustedProxyIP(addr netip.Addr, prefixes []netip.Prefix) bool {
	if !addr.IsValid() || len(prefixes) == 0 {
		return false
	}
	unmapped := addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(unmapped) {
			return true
		}
	}
	return false
}

// ResolveClientIP extracts the effective client IP from r, only consulting
// X-Forwarded-For / X-Real-IP when r.RemoteAddr belongs to cfg.TrustedProxyPrefixes().
// Matches internal/api/server.go clientIP extraction semantics 1:1.
func ResolveClientIP(r *http.Request, cfg *config.Settings) (netip.Addr, string) {
	if r == nil {
		return netip.Addr{}, ""
	}
	peerAddr, peerStr := extractPeerIP(r.RemoteAddr)
	var prefixes []netip.Prefix
	if cfg != nil {
		prefixes = cfg.TrustedProxyPrefixes()
	}
	if !isTrustedProxyIP(peerAddr, prefixes) {
		return peerAddr, peerStr
	}

	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		// Walk right-to-left skipping trusted proxies to prevent client-spoofed left entries.
		var firstValidAddr netip.Addr
		var firstValidStr string
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if cand == "" {
				continue
			}
			addr, err := netip.ParseAddr(strings.Trim(cand, "[]"))
			if err != nil {
				continue
			}
			unmapped := addr.Unmap()
			firstValidAddr = unmapped
			firstValidStr = unmapped.String()
			if !isTrustedProxyIP(unmapped, prefixes) {
				return unmapped, unmapped.String()
			}
		}
		if firstValidAddr.IsValid() {
			return firstValidAddr, firstValidStr
		}
	}

	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, err := netip.ParseAddr(strings.Trim(xri, "[]")); err == nil {
			unmapped := addr.Unmap()
			return unmapped, unmapped.String()
		}
	}
	return peerAddr, peerStr
}

// IsIntranetIP reports whether addr is a valid loopback, private (RFC1918/ULA),
// or link-local unicast address, explicitly rejecting CGNAT (100.64.0.0/10),
// multicast, unspecified, and public IPs.
func IsIntranetIP(addr netip.Addr) bool {
	ip := addr.Unmap()
	if !ip.IsValid() {
		return false
	}
	if ip.IsMulticast() || ip.IsUnspecified() || ip.IsLinkLocalMulticast() {
		return false
	}
	if ip.Is4() {
		b := ip.As4()
		// Reject 0.0.0.0/8, 100.64.0.0/10 (CGNAT), and 240.0.0.0/4 (reserved/broadcast)
		if b[0] == 0 || (b[0] == 100 && b[1] >= 64 && b[1] <= 127) || b[0] >= 240 {
			return false
		}
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// RequireIntranet restricts MCP access strictly to loopback, private, and link-local unicast IPs.
func RequireIntranet(cfg *config.Settings) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addr, _ := ResolveClientIP(r, cfg)
			if !IsIntranetIP(addr) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"detail": "MCP 接口仅允许内网/本机访问",
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// IsHighImpactToolCall reports whether a tools/call invocation executes a live high-impact mutation.
func IsHighImpactToolCall(toolName string, args map[string]any) bool {
	switch strings.TrimSpace(toolName) {
	case "manage_listing":
		return strings.EqualFold(argStr(args, "action"), "publish") && !argBool(args, "dry_run", true)
	case "manage_item":
		return strings.EqualFold(argStr(args, "action"), "edit") && !argBool(args, "dry_run", true)
	case "fulfill_order", "send_message":
		return !argBool(args, "dry_run", true)
	case "run_autopilot":
		act := strings.ToLower(argStr(args, "action"))
		switch act {
		case "scan", "autolist_tick", "growth_tick", "zombie_relist_tick":
			return !argBool(args, "dry_run", true)
		default:
			return false
		}
	case "run_watchdog":
		return strings.EqualFold(argStr(args, "action"), "run") && !argBool(args, "dry_run", true)
	default:
		return false
	}
}

// MCPRateLimiter enforces per-client-IP sliding-window limits on MCP tools/call requests:
//   - globalLimit calls per window across all tools/call requests (default 60/1m)
//   - highImpactLimit calls per window across live (dry_run=false) high-impact mutations (default 15/1m)
type MCPRateLimiter struct {
	mu              sync.Mutex
	globalLimit     int
	highImpactLimit int
	window          time.Duration
	nowFn           func() time.Time
	globalHits      map[string][]time.Time
	highImpactHits  map[string][]time.Time
	lastGC          time.Time
}

// NewMCPRateLimiter constructs a per-client-IP sliding-window limiter.
func NewMCPRateLimiter(globalLimit, highImpactLimit int, window time.Duration) *MCPRateLimiter {
	if globalLimit <= 0 {
		globalLimit = DefaultMCPGlobalRateLimit
	}
	if highImpactLimit <= 0 {
		highImpactLimit = DefaultMCPHighImpactRateLimit
	}
	if window <= 0 {
		window = DefaultMCPRateWindow
	}
	now := time.Now()
	return &MCPRateLimiter{
		globalLimit:     globalLimit,
		highImpactLimit: highImpactLimit,
		window:          window,
		nowFn:           time.Now,
		globalHits:      make(map[string][]time.Time),
		highImpactHits:  make(map[string][]time.Time),
		lastGC:          now,
	}
}

// SetNowFunc overrides the clock function (primarily for unit tests).
func (l *MCPRateLimiter) SetNowFunc(fn func() time.Time) {
	if l == nil || fn == nil {
		return
	}
	l.mu.Lock()
	l.nowFn = fn
	l.lastGC = fn()
	l.mu.Unlock()
}

func pruneTimestamps(entries map[string][]time.Time, cutoff time.Time) {
	for k, times := range entries {
		kept := times[:0]
		for _, ts := range times {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		if len(kept) == 0 {
			delete(entries, k)
		} else {
			entries[k] = kept
		}
	}
}

func filterCutoff(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

// Allow checks whether clientIP may invoke toolName with args within the configured sliding windows.
func (l *MCPRateLimiter) Allow(clientIP, toolName string, args map[string]any) bool {
	if l == nil {
		return true
	}
	key := strings.TrimSpace(clientIP)
	if key == "" {
		key = "unknown"
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	if l.nowFn != nil {
		now = l.nowFn()
	}
	cutoff := now.Add(-l.window)

	if now.Sub(l.lastGC) > l.window*2 || len(l.globalHits) > 2048 || len(l.highImpactHits) > 2048 {
		pruneTimestamps(l.globalHits, cutoff)
		pruneTimestamps(l.highImpactHits, cutoff)
		l.lastGC = now
	}

	gKept := filterCutoff(l.globalHits[key], cutoff)
	if len(gKept) >= l.globalLimit {
		l.globalHits[key] = gKept
		return false
	}

	highImpact := IsHighImpactToolCall(toolName, args)
	var hKept []time.Time
	if highImpact {
		hKept = filterCutoff(l.highImpactHits[key], cutoff)
		if len(hKept) >= l.highImpactLimit {
			l.globalHits[key] = gKept
			l.highImpactHits[key] = hKept
			return false
		}
	}

	gKept = append(gKept, now)
	l.globalHits[key] = gKept
	if highImpact {
		hKept = append(hKept, now)
		l.highImpactHits[key] = hKept
	}
	return true
}
