package xianyu

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type errBodyReader struct{}

func (errBodyReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (errBodyReader) Close() error             { return nil }

type mockRT func(*http.Request) (*http.Response, error)

func (f mockRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReadImageAndVideoBytes_SSRFAndReadErrorAndLimit(t *testing.T) {
	ctx := context.Background()

	// 1. SSRF private/loopback URL blocked when using default client
	if _, _, _, err := readImageBytes(ctx, "http://127.0.0.1:8080/secret.png", "", nil); err == nil {
		t.Fatalf("expected SSRF error for loopback image URL")
	}
	if _, _, _, err := readVideoBytes(ctx, VideoUploadInput{URL: "http://169.254.169.254/latest/meta-data"}, "", nil); err == nil {
		t.Fatalf("expected SSRF error for metadata video URL")
	}

	// 2. Explicit read error returned (not silently swallowed)
	errClient := &http.Client{
		Transport: mockRT(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       errBodyReader{},
				Header:     make(http.Header),
			}, nil
		}),
	}
	if _, _, _, err := readImageBytes(ctx, "https://example.com/a.jpg", "", &MTOPOptions{HTTPClient: errClient}); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("expected explicit image read error, got %v", err)
	}
	if _, _, _, err := readVideoBytes(ctx, VideoUploadInput{URL: "https://example.com/a.mp4"}, "", &MTOPOptions{HTTPClient: errClient}); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("expected explicit video read error, got %v", err)
	}

	// 3. Redirect disabled (302 not followed)
	var redirectCalls int
	redirClient := &http.Client{
		Transport: mockRT(func(r *http.Request) (*http.Response, error) {
			redirectCalls++
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://127.0.0.1/evil"}},
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}),
	}
	if _, _, _, err := readImageBytes(ctx, "https://example.com/redir.jpg", "", &MTOPOptions{HTTPClient: redirClient}); err == nil {
		t.Fatalf("expected error on 302 redirect for image")
	}
	if redirectCalls != 1 {
		t.Fatalf("expected redirect to NOT be followed (1 call), got %d calls", redirectCalls)
	}
}

func TestIsTrustedSSORedirectURL_AndFetchBlocksUntrustedHop(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"https://passport.goofish.com/login", true},
		{"https://login.taobao.com/member/login.jhtml", true},
		{"https://www.tmall.com/sso", true},
		{"https://auth.alibaba.com/cb", true},
		{"https://auth.alipay.com/cb", true},
		{"http://passport.goofish.com/login", false},         // non-HTTPS rejected
		{"https://evil-goofish.com/steal", false},            // suffix spoofing rejected
		{"https://goofish.com.evil.com/steal", false},        // subdomain spoofing rejected
		{"https://127.0.0.1/steal", false},                   // IP rejected
		{"javascript:alert(1)", false},                       // non-HTTPS scheme rejected
	}
	for _, tc := range cases {
		if got := isTrustedSSORedirectURL(tc.raw); got != tc.want {
			t.Errorf("isTrustedSSORedirectURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	// Verify fetchSSORedirectCookies stops before sending cookies to untrusted redirect target
	var visited []string
	mockClient := &http.Client{
		Transport: mockRT(func(r *http.Request) (*http.Response, error) {
			visited = append(visited, r.URL.String())
			if r.URL.Host == "passport.goofish.com" {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header: http.Header{
						"Location":   []string{"https://evil.example.com/steal"},
						"Set-Cookie": []string{"cookie2=fresh123; Path=/"},
					},
					Body: io.NopCloser(bytes.NewReader(nil)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}),
	}
	got := fetchSSORedirectCookies(context.Background(), mockClient, "https://passport.goofish.com/sso", "cookie2=secret; unb=1")
	if len(visited) != 1 || visited[0] != "https://passport.goofish.com/sso" {
		t.Fatalf("expected only trusted hop to be visited, got %v", visited)
	}
	if got["cookie2"] != "fresh123" {
		t.Fatalf("expected trusted hop cookie to still be collected, got %v", got)
	}

	// Non-HTTPS initial target should not even be requested
	visited = nil
	_ = fetchSSORedirectCookies(context.Background(), mockClient, "http://passport.goofish.com/sso", "cookie2=secret")
	if len(visited) != 0 {
		t.Fatalf("expected HTTP target not to be visited, got %v", visited)
	}
}
