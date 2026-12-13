package suppliers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/types"
)

const (
	// MaxResponseBytes caps upstream HTTP responses at 2MB.
	MaxResponseBytes = 2 * 1024 * 1024
	maxDrainBytes    = 64 * 1024
)

var (
	blockedMetadataHosts = map[string]struct{}{
		"metadata.google.internal": {},
		"metadata":                 {},
		"instance-data":            {},
	}
	sharedPublicTransport  = newPooledSupplierTransport(false)
	sharedPrivateTransport = newPooledSupplierTransport(true)
	sharedPublicClient     = &http.Client{Transport: sharedPublicTransport, CheckRedirect: noRedirectPolicy}
	sharedPrivateClient    = &http.Client{Transport: sharedPrivateTransport, CheckRedirect: noRedirectPolicy}
)

func noRedirectPolicy(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func newPooledSupplierTransport(allowPrivate bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy:                 nil, // never inherit arbitrary env proxy on SSRF-guarded supplier calls
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			normHost := strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
			if _, blocked := blockedMetadataHosts[normHost]; blocked {
				return nil, fmt.Errorf("%w: 禁止访问云元数据地址 %s", security.ErrSSRFBlocked, host)
			}
			if ip, err := netip.ParseAddr(normHost); err == nil {
				if err := security.CheckIP(ip, allowPrivate, host); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", normHost)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("DNS 解析未返回任何 IP: %s", host)
			}
			for _, ip := range ips {
				if err := security.CheckIP(ip, allowPrivate, host); err != nil {
					return nil, err
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("无法连接目标主机 %s", host)
		},
	}
}

func sharedSafeHTTPClient(allowPrivate bool) *http.Client {
	if allowPrivate {
		return sharedPrivateClient
	}
	return sharedPublicClient
}

func drainAndCloseBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	defer body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes)); err != nil {
		return
	}
}

// BuildOption configures how a SupplierAdapter is constructed (primarily for testing).
type BuildOption func(*buildOptions)

type buildOptions struct {
	httpClient   *http.Client
	allowPrivate *bool
}

// WithHTTPClient injects a custom *http.Client (e.g. from httptest.Server).
func WithHTTPClient(c *http.Client) BuildOption {
	return func(o *buildOptions) {
		o.httpClient = c
	}
}

// WithAllowPrivate overrides the allow_private_network SSRF setting.
func WithAllowPrivate(allow bool) BuildOption {
	return func(o *buildOptions) {
		o.allowPrivate = &allow
	}
}

// AdapterPreset describes a registered supplier adapter for UI/API discovery.
type AdapterPreset struct {
	Key            string         `json:"key"`
	Label          string         `json:"label"`
	Description    string         `json:"description"`
	DefaultBaseURL string         `json:"default_base_url"`
	KeyLabel       string         `json:"key_label"`
	DocsURL        string         `json:"docs_url"`
	ConfigExample  map[string]any `json:"config_example"`
}

// AdapterPresets returns metadata for all built-in supplier adapters.
func AdapterPresets() []AdapterPreset {
	return []AdapterPreset{
		{
			Key:            "generic_http",
			Label:          "通用 HTTP 货源 (generic_http)",
			Description:    "任何带 HTTP API 的供货商：用 JSON 配置请求模板、鉴权方式与响应字段路径即可接入，无需写代码。",
			DefaultBaseURL: "",
			KeyLabel:       "API Key / Token",
			DocsURL:        "",
			ConfigExample: map[string]any{
				"currency": "CNY",
				"fx":       1,
				"auth":     map[string]any{"type": "bearer"},
				"balance":  map[string]any{"path": "/balance", "balance_path": "data.balance"},
			},
		},
	}
}

// BuildAdapter constructs a stateless types.SupplierAdapter from a DB Supplier row.
func BuildAdapter(s *db.Supplier, opts ...BuildOption) (types.SupplierAdapter, error) {
	if s == nil {
		return nil, &types.SupplierError{Code: "config_error", Message: "供货商配置为空"}
	}
	cfg := ParseJSONMap(s.ConfigJSON)
	sctx := types.SupplierContext{
		ID:      s.ID,
		Name:    s.Name,
		Adapter: strings.ToLower(strings.TrimSpace(s.Adapter)),
		BaseURL: strings.TrimSpace(s.BaseURL),
		APIKey:  strings.TrimSpace(s.APIKey),
		Config:  cfg,
	}
	return BuildAdapterFromContext(sctx, opts...)
}

// BuildAdapterFromContext constructs a types.SupplierAdapter from a SupplierContext snapshot.
func BuildAdapterFromContext(sctx types.SupplierContext, opts ...BuildOption) (types.SupplierAdapter, error) {
	var bo buildOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&bo)
		}
	}
	httpHelper := newSupplierHTTP(sctx, bo)
	switch strings.ToLower(strings.TrimSpace(sctx.Adapter)) {
	case "generic_http", "":
		return &GenericHTTPAdapter{ctx: sctx, http: httpHelper}, nil
	default:
		return nil, &types.SupplierError{
			Code:    "config_error",
			Message: fmt.Sprintf("不支持的供货商适配器: %s", sctx.Adapter),
		}
	}
}

// --------------------------------------------------------------------------- Guarded HTTP helper

type httpResult struct {
	Status    int
	Data      any
	Text      string
	ElapsedMS int64
}

type supplierHTTP struct {
	ctx          types.SupplierContext
	timeout      time.Duration
	allowPrivate bool
	customClient *http.Client
}

func newSupplierHTTP(sctx types.SupplierContext, bo buildOptions) *supplierHTTP {
	sec := 20.0
	if raw, ok := sctx.Config["timeout_sec"]; ok {
		if f, ok := ToFloat(raw); ok && f > 0 {
			sec = f
		}
	}
	if sec < 2 {
		sec = 2
	}
	if sec > 120 {
		sec = 120
	}
	allowPriv := boolFromAny(sctx.Config["allow_private_network"])
	if bo.allowPrivate != nil {
		allowPriv = *bo.allowPrivate
	}
	return &supplierHTTP{
		ctx:          sctx,
		timeout:      time.Duration(sec * float64(time.Second)),
		allowPrivate: allowPriv,
		customClient: bo.httpClient,
	}
}

func (h *supplierHTTP) request(
	ctx context.Context,
	method string,
	rawURL string,
	headers map[string]string,
	query map[string]any,
	jsonBody any,
	ambiguousOnFailure bool,
) (*httpResult, error) {
	secrets := h.ctx.Secrets()
	validatedURL, err := security.ValidateURL(ctx, rawURL, security.SSRFOptions{
		AllowPrivate: h.allowPrivate,
		ResolveDNS:   h.customClient == nil,
		DNSTimeout:   5 * time.Second,
	})
	if err != nil {
		code := "ssrf_blocked"
		if errors.Is(err, security.ErrConfigInvalid) {
			code = "config_error"
		}
		return nil, &types.SupplierError{
			Code:    code,
			Message: security.Redact(err.Error(), secrets...),
		}
	}

	if len(query) > 0 {
		u, err := url.Parse(validatedURL)
		if err != nil {
			return nil, &types.SupplierError{Code: "config_error", Message: "URL 解析失败"}
		}
		q := u.Query()
		for k, v := range query {
			if v == nil {
				continue
			}
			q.Set(k, fmt.Sprint(v))
		}
		u.RawQuery = q.Encode()
		validatedURL = u.String()
	}

	var bodyReader io.Reader
	if jsonBody != nil {
		raw, err := json.Marshal(jsonBody)
		if err != nil {
			return nil, &types.SupplierError{Code: "config_error", Message: "请求体 JSON 序列化失败"}
		}
		bodyReader = bytes.NewReader(raw)
	}

	reqCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, strings.ToUpper(method), validatedURL, bodyReader)
	if err != nil {
		return nil, &types.SupplierError{
			Code:    "config_error",
			Message: security.Redact(err.Error(), secrets...),
		}
	}
	req.Header.Set("Accept", "application/json")
	if jsonBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := h.customClient
	if client == nil {
		client = sharedSafeHTTPClient(h.allowPrivate)
	} else {
		// Copy client with redirects disabled so tests still enforce no-redirect policy while sharing customClient.Transport.
		cp := *client
		cp.CheckRedirect = noRedirectPolicy
		if cp.Timeout <= 0 {
			cp.Timeout = h.timeout
		}
		client = &cp
	}

	started := time.Now()
	resp, err := client.Do(req)
	elapsedMS := time.Since(started).Milliseconds()
	if err != nil {
		code := "network"
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
			code = "timeout"
		}
		if errors.Is(err, security.ErrSSRFBlocked) {
			code = "ssrf_blocked"
		}
		return nil, &types.SupplierError{
			Code:      code,
			Message:   fmt.Sprintf("货源请求失败: %s", security.Redact(err.Error(), secrets...)),
			Ambiguous: ambiguousOnFailure,
		}
	}
	defer drainAndCloseBody(resp.Body)

	// Read up to MaxResponseBytes + 1 to detect oversize responses cleanly.
	limited, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, &types.SupplierError{
			Code:      "network",
			Message:   fmt.Sprintf("读取货源响应失败: %s", security.Redact(err.Error(), secrets...)),
			Ambiguous: ambiguousOnFailure,
		}
	}
	if len(limited) > MaxResponseBytes {
		return nil, &types.SupplierError{
			Code:       "lookup_failed",
			Message:    "货源响应体过大(>2MB)，已拒绝",
			StatusCode: resp.StatusCode,
		}
	}

	text := string(limited)
	var data any
	if len(bytes.TrimSpace(limited)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(limited))
		dec.UseNumber()
		if err := dec.Decode(&data); err != nil {
			data = nil
		}
	}

	return &httpResult{
		Status:    resp.StatusCode,
		Data:      data,
		Text:      text,
		ElapsedMS: elapsedMS,
	}, nil
}

// --------------------------------------------------------------------------- Shared helpers

var placeholderRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z0-9_\-]+)?)\}`)
var fullPlaceholderRe = regexp.MustCompile(`^\{([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z0-9_\-]+)?)\}$`)

// ParseJSONMap parses a JSON object string into a map, returning an empty map on error.
func ParseJSONMap(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return map[string]any{}
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func lookupVar(vars map[string]any, name string) (any, bool) {
	if strings.HasPrefix(name, "param.") {
		key := strings.TrimPrefix(name, "param.")
		if params, ok := vars["param"].(map[string]any); ok {
			if v, exists := params[key]; exists {
				return v, true
			}
		}
		return "", true
	}
	v, ok := vars[name]
	return v, ok
}

// RenderStr replaces {name} placeholders; unknown names are left untouched.
func RenderStr(tmpl string, vars map[string]any) string {
	return placeholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		sub := placeholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		val, found := lookupVar(vars, sub[1])
		if !found {
			return match
		}
		if val == nil {
			return ""
		}
		return fmt.Sprint(val)
	})
}

// RenderJSON renders a JSON template; a string that is exactly "{name}" preserves its native type.
func RenderJSON(obj any, vars map[string]any) any {
	switch v := obj.(type) {
	case string:
		if m := fullPlaceholderRe.FindStringSubmatch(v); len(m) == 2 {
			if val, found := lookupVar(vars, m[1]); found {
				return val
			}
		}
		return RenderStr(v, vars)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			out[k] = RenderJSON(val, vars)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = RenderJSON(item, vars)
		}
		return out
	default:
		return obj
	}
}

// DotGet extracts a.b.0.c from nested maps/slices; returns nil when missing.
func DotGet(data any, path string) any {
	p := strings.TrimSpace(path)
	if p == "" || data == nil {
		return nil
	}
	cur := data
	for _, seg := range strings.Split(p, ".") {
		switch node := cur.(type) {
		case map[string]any:
			val, ok := node[seg]
			if !ok {
				return nil
			}
			cur = val
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		default:
			return nil
		}
	}
	return cur
}

// ContentToText normalizes a delivered value (string / slice / map) to buyer-facing text.
func ContentToText(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if t := ContentToText(item); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		raw, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(raw)
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// ToFloat parses a numeric JSON/string value into float64.
func ToFloat(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case bool:
		return 0, false
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func toIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	if _, isBool := v.(bool); isBool {
		return nil
	}
	if f, ok := ToFloat(v); ok {
		n := int(f)
		return &n
	}
	return nil
}

func boolFromAny(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on":
			return true
		}
	case float64:
		return x != 0
	case int:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	}
	return false
}

// Round2 rounds a float64 to 2 decimal places (with 1e-9 decimal half-up stability
// so e.g. 0.95 * 7.1 = 6.744999999999999 rounds cleanly to 6.75).
func Round2(v float64) float64 {
	return math.Round(v*100+math.Copysign(1e-9, v)) / 100
}

func floatPtr(v float64) *float64 {
	return &v
}

func boolPtr(v bool) *bool {
	return &v
}

func errorDetail(res *httpResult, secrets []string) string {
	if res == nil {
		return ""
	}
	var msg string
	if m, ok := res.Data.(map[string]any); ok {
		for _, k := range []string{"error", "message", "detail", "msg"} {
			if v, exists := m[k]; exists && v != nil {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					msg = s
					break
				}
				if raw, err := json.Marshal(v); err == nil && len(raw) > 0 {
					msg = string(raw)
					break
				}
			}
		}
	}
	if msg == "" {
		msg = res.Text
	}
	redacted := security.Redact(msg, secrets...)
	runes := []rune(redacted)
	if len(runes) > 200 {
		redacted = string(runes[:200])
	}
	return strings.TrimSpace(redacted)
}
