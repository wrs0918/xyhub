package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidateChatMediaURL(t *testing.T) {
	allowed := []string{
		"https://img.alicdn.com/a.jpg",
		"https://bucket.oss-cn-hangzhou.aliyuncs.com/path/img.png",
		"http://img.goofish.com/a.webp",
		"//img.alicdn.com/a.png",
		"https://img.alicdn.com./a.png",
	}
	for _, raw := range allowed {
		u, err := validateChatMediaURL(raw)
		if err != nil {
			t.Errorf("validateChatMediaURL(%q) unexpected err: %v", raw, err)
		}
		if u != nil && u.Scheme != "https" {
			t.Errorf("expected https upgrade for %q, got %q", raw, u.Scheme)
		}
	}

	blocked := []string{
		"",
		"javascript:alert(1)",
		"https://127.0.0.1/a.png",
		"https://evil.com/a.png",
		"https://aliyuncs.com.evil.com/a.png",
	}
	for _, raw := range blocked {
		if _, err := validateChatMediaURL(raw); err == nil {
			t.Errorf("validateChatMediaURL(%q) expected error, got nil", raw)
		}
	}
}

func TestValidateChatMediaContentType(t *testing.T) {
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	htmlBytes := []byte("<!DOCTYPE html><html><script>alert(1)</script></html>")
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`)

	if ct, err := validateChatMediaContentType("image/png; charset=binary", pngBytes); err != nil || ct != "image/png" {
		t.Fatalf("expected image/png allowed, got ct=%q err=%v", ct, err)
	}
	if ct, err := validateChatMediaContentType("application/octet-stream", pngBytes); err != nil || ct != "image/png" {
		t.Fatalf("expected sniffed image/png allowed, got ct=%q err=%v", ct, err)
	}
	if ct, err := validateChatMediaContentType("audio/mpeg", []byte{0xFF, 0xFB, 0x90, 0x00}); err != nil || ct != "audio/mpeg" {
		t.Fatalf("expected audio/mpeg allowed, got ct=%q err=%v", ct, err)
	}
	if ct, err := validateChatMediaContentType("video/mp4", []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p'}); err != nil || ct != "video/mp4" {
		t.Fatalf("expected video/mp4 allowed, got ct=%q err=%v", ct, err)
	}

	// Reject XSS vectors
	rejectCases := []struct {
		name string
		ct   string
		data []byte
	}{
		{"text/html", "text/html; charset=utf-8", htmlBytes},
		{"image/svg+xml", "image/svg+xml", svgBytes},
		{"spoofed image/png with html body", "image/png", htmlBytes},
		{"application/javascript", "application/javascript", []byte("alert(1)")},
		{"text/plain", "text/plain", []byte("hello")},
	}
	for _, tc := range rejectCases {
		if ct, err := validateChatMediaContentType(tc.ct, tc.data); err == nil {
			t.Errorf("%s: expected rejection, got ct=%q", tc.name, ct)
		}
	}
}

func TestSetChatMediaSecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	setChatMediaSecurityHeaders(rec)
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want nosniff", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
		t.Fatalf("CSP=%q, want default-src 'none'; sandbox", got)
	}
	if got := rec.Header().Get("Content-Disposition"); got != "inline" {
		t.Fatalf("Content-Disposition=%q, want inline", got)
	}
	_ = http.StatusOK
}
