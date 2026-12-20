package autopilot

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/wrs0918/xyhub/internal/security"
)

const (
	defaultMaxExternalLinks = 3
	linkExtractTimeout      = 8 * time.Second
	linkMaxBodyBytes        = 512 * 1024 // 512KB hard limit
	linkMaxRunesPerURL      = 2000
	linkMaxTotalRunes       = 4000
)

var (
	extractURLRe      = regexp.MustCompile(`(?i)https?://[^\s<>"'\)\]]+`)
	googleDocsIDRe    = regexp.MustCompile(`(?i)^/document/d/([a-zA-Z0-9_-]+)`)
	htmlScriptStyleRe = regexp.MustCompile(`(?is)<(?:script|style|noscript|svg|iframe)[^>]*>.*?</(?:script|style|noscript|svg|iframe)>`)
	htmlCommentRe     = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlBlockBreakRe  = regexp.MustCompile(`(?i)</?(?:p|div|br|li|tr|h[1-6]|section|article)[^>]*>`)
	htmlTagRe         = regexp.MustCompile(`<[^>]+>`)
	asciiWordRe       = regexp.MustCompile(`[A-Za-z]{2,}`)
)

// LinkExtractOptions configures SSRF-guarded external link fetching and text extraction.
type LinkExtractOptions struct {
	ProxyURL     string
	HTTPClient   *http.Client
	AllowPrivate bool
	MaxLinks     int
}

// ExtractURLs returns up to maxCount unique http(s) URLs found in raw, in order.
func ExtractURLs(raw string, maxCount int) []string {
	if maxCount <= 0 {
		maxCount = defaultMaxExternalLinks
	}
	matches := extractURLRe.FindAllString(raw, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, maxCount)
	for _, m := range matches {
		cleaned := strings.TrimRight(strings.TrimSpace(m), ".,;:!?。，；：！？'\"")
		if cleaned == "" {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
		if len(out) >= maxCount {
			break
		}
	}
	return out
}

func normalizeDocsExportURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if strings.EqualFold(u.Hostname(), "docs.google.com") {
		if m := googleDocsIDRe.FindStringSubmatch(u.Path); len(m) == 2 {
			return fmt.Sprintf("https://docs.google.com/document/d/%s/export?format=txt", m[1])
		}
	}
	return raw
}

func buildLinkExtractClient(opts LinkExtractOptions) (*http.Client, error) {
	if opts.HTTPClient != nil {
		cp := *opts.HTTPClient
		cp.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		if cp.Timeout <= 0 || cp.Timeout > linkExtractTimeout {
			cp.Timeout = linkExtractTimeout
		}
		return &cp, nil
	}
	tr := &http.Transport{
		TLSHandshakeTimeout: 5 * time.Second,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
	}
	if rawProxy := strings.TrimSpace(opts.ProxyURL); rawProxy != "" {
		pu, err := url.Parse(rawProxy)
		if err != nil || strings.TrimSpace(pu.Host) == "" {
			return nil, fmt.Errorf("invalid proxy url for link extraction")
		}
		switch strings.ToLower(pu.Scheme) {
		case "http", "https", "socks5", "socks5h":
			tr.Proxy = http.ProxyURL(pu)
		default:
			return nil, fmt.Errorf("unsupported proxy scheme %q", pu.Scheme)
		}
	}
	return &http.Client{
		Timeout:   linkExtractTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func htmlToPlainText(rawHTML string) string {
	s := htmlCommentRe.ReplaceAllString(rawHTML, " ")
	s = htmlScriptStyleRe.ReplaceAllString(s, " ")
	s = htmlBlockBreakRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	prevEmpty := true
	for _, line := range lines {
		l := strings.TrimSpace(multiSpaceRe.ReplaceAllString(line, " "))
		if l == "" {
			if prevEmpty {
				continue
			}
			prevEmpty = true
			continue
		}
		prevEmpty = false
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func isBinaryContentType(ct string) bool {
	lower := strings.ToLower(strings.TrimSpace(ct))
	if lower == "" {
		return false
	}
	for _, p := range []string{"video/", "audio/", "image/", "application/octet-stream", "application/pdf", "application/zip", "application/x-"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// ExtractExternalLinksContext fetches up to 3 external http(s) links found in rawText
// under strict SSRF validation, 8s timeout, and 512KB response cap. Extracted HTML/text
// content is sanitized to strip all URLs and contacts before returning. Binary/video/
// unreadable/timed-out links are safely skipped with warnings and never block publishing.
func ExtractExternalLinksContext(ctx context.Context, rawText string, opts LinkExtractOptions) (string, []string) {
	maxLinks := opts.MaxLinks
	if maxLinks <= 0 {
		maxLinks = defaultMaxExternalLinks
	}
	urls := ExtractURLs(rawText, maxLinks)
	if len(urls) == 0 {
		return "", nil
	}

	client, cliErr := buildLinkExtractClient(opts)
	if cliErr != nil {
		slog.Warn("link extract client init failed", "error", cliErr)
		return "", []string{cliErr.Error()}
	}

	var (
		parts    []string
		warnings []string
		totalLen int
	)
	for _, rawURL := range urls {
		if ctx.Err() != nil || totalLen >= linkMaxTotalRunes {
			break
		}
		targetURL := normalizeDocsExportURL(rawURL)
		validatedURL, vErr := security.ValidateURL(ctx, targetURL, security.SSRFOptions{
			AllowPrivate: opts.AllowPrivate,
			ResolveDNS:   opts.HTTPClient == nil,
			DNSTimeout:   4 * time.Second,
		})
		if vErr != nil {
			warnings = append(warnings, fmt.Sprintf("外链安全校验拒绝：%v", vErr))
			slog.Warn("link extract SSRF blocked", "error", vErr)
			continue
		}

		reqCtx, cancel := context.WithTimeout(ctx, linkExtractTimeout)
		req, rErr := http.NewRequestWithContext(reqCtx, http.MethodGet, validatedURL, nil)
		if rErr != nil {
			cancel()
			warnings = append(warnings, "构建外链请求失败")
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; xyhub-link-reader/1.0)")
		req.Header.Set("Accept", "text/plain, text/html;q=0.9, */*;q=0.1")

		resp, doErr := client.Do(req)
		if doErr != nil {
			cancel()
			warnings = append(warnings, "外链读取失败或超时，已安全跳过")
			slog.Warn("link extract request failed", "error", doErr)
			continue
		}
		ct := resp.Header.Get("Content-Type")
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			cancel()
			warnings = append(warnings, fmt.Sprintf("外链返回 HTTP %d，已跳过", resp.StatusCode))
			slog.Warn("link extract non-2xx", "status", resp.StatusCode)
			continue
		}
		if isBinaryContentType(ct) {
			_ = resp.Body.Close()
			cancel()
			warnings = append(warnings, fmt.Sprintf("外链为二进制/音视频内容（%s），已跳过", ct))
			slog.Info("link extract skipped binary content", "content_type", ct)
			continue
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, linkMaxBodyBytes+1))
		_ = resp.Body.Close()
		cancel()
		if readErr != nil || len(body) == 0 {
			warnings = append(warnings, "外链正文读取为空或失败，已跳过")
			continue
		}
		if len(body) > linkMaxBodyBytes {
			body = body[:linkMaxBodyBytes]
		}

		rawContent := string(body)
		lowerCT := strings.ToLower(ct)
		lowerHead := strings.ToLower(strings.TrimSpace(rawContent[:min(len(rawContent), 256)]))
		if strings.Contains(lowerCT, "html") || strings.HasPrefix(lowerHead, "<!doctype html") || strings.HasPrefix(lowerHead, "<html") {
			rawContent = htmlToPlainText(rawContent)
		}
		// Strip every URL, email, or contact pattern out of extracted text as well.
		cleaned := SanitizeListingText(rawContent)
		if len([]rune(cleaned)) < 15 {
			warnings = append(warnings, "外链未提取到有效文字说明，已跳过")
			continue
		}
		cleaned = truncateRunes(cleaned, linkMaxRunesPerURL)
		rem := linkMaxTotalRunes - totalLen
		if rem <= 0 {
			break
		}
		cleaned = truncateRunes(cleaned, rem)
		totalLen += len([]rune(cleaned))
		parts = append(parts, cleaned)
	}
	return strings.Join(parts, "\n---\n"), warnings
}

// HasExcessiveUntranslatedEnglish detects copy that is predominantly English instead of
// natural Chinese (while tolerating legitimate brand names like Udemy, Notion, Figma, AI).
func HasExcessiveUntranslatedEnglish(title, desc string) bool {
	titleHan := countHanRunes(title)
	titleEngWords := len(asciiWordRe.FindAllString(title, -1))
	if titleHan < 2 && titleEngWords >= 2 {
		return true
	}

	descHan := countHanRunes(desc)
	descASCII := countASCIILetters(desc)
	if descHan < 20 && descASCII >= 40 {
		return true
	}
	if descHan > 0 && float64(descASCII)/float64(descHan) > 3.5 && descASCII >= 60 {
		return true
	}
	return false
}

func countHanRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.In(r, unicode.Han) {
			n++
		}
	}
	return n
}

func countASCIILetters(s string) int {
	n := 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			n++
		}
	}
	return n
}
