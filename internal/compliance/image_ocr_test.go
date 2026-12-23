package compliance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/db"
)

func makeOCRTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 8), G: uint8(y * 8), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeOCRTestWebP() []byte {
	// Minimal valid RIFF/WEBP header (VP8 chunk).
	return []byte{
		'R', 'I', 'F', 'F', 20, 0, 0, 0,
		'W', 'E', 'B', 'P',
		'V', 'P', '8', ' ', 8, 0, 0, 0,
		0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x01, 0x00,
	}
}

func openComplianceTestStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("db.Open(:memory:): %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestScanImageBytesWithOCR_DisabledAndConfigMissing(t *testing.T) {
	ctx := context.Background()
	pngBytes := makeOCRTestPNG(t)

	// 1. Disabled -> skipped & passed
	res, err := ScanImageBytesWithOCR(ctx, nil, ImageOCRConfig{Enabled: false}, pngBytes)
	if err != nil {
		t.Fatalf("expected nil error when disabled, got: %v", err)
	}
	if !res.Passed || !res.Skipped || res.Verdict != VerdictPass {
		t.Fatalf("unexpected disabled result: %+v", res)
	}

	// 2. Enabled without config -> fail-closed ConfigMissing
	res, err = ScanImageBytesWithOCR(ctx, nil, ImageOCRConfig{Enabled: true}, pngBytes)
	if err == nil {
		t.Fatalf("expected error when enabled without config")
	}
	if res.Passed || !res.ConfigMissing || res.Verdict != VerdictBlock {
		t.Fatalf("unexpected unconfigured result: %+v", res)
	}
}

func TestScanImageBytesWithOCR_RiskBlockingAndCleanPass(t *testing.T) {
	ctx := context.Background()
	store := openComplianceTestStore(t)
	pngBytes := makeOCRTestPNG(t)

	type mockCase struct {
		name      string
		payload   map[string]any
		wantPass  bool
		wantSubstr string
	}

	cases := []mockCase{
		{
			name: "clean_image_passes",
			payload: map[string]any{
				"extracted_text":   "高级会员服务 站内快速交付",
				"has_qr_code":      false,
				"has_contact_info": false,
				"has_external_url": false,
				"has_watermark":    false,
				"risk_notes":       "",
			},
			wantPass: true,
		},
		{
			name: "qr_code_blocked",
			payload: map[string]any{
				"extracted_text":   "",
				"has_qr_code":      true,
				"has_contact_info": false,
				"has_external_url": false,
				"has_watermark":    false,
			},
			wantPass:   false,
			wantSubstr: "二维码",
		},
		{
			name: "contact_info_flag_blocked",
			payload: map[string]any{
				"extracted_text":   "联系客服",
				"has_qr_code":      false,
				"has_contact_info": true,
				"has_external_url": false,
				"has_watermark":    false,
			},
			wantPass:   false,
			wantSubstr: "联系方式",
		},
		{
			name: "external_url_flag_blocked",
			payload: map[string]any{
				"extracted_text":   "",
				"has_qr_code":      false,
				"has_contact_info": false,
				"has_external_url": true,
				"has_watermark":    false,
			},
			wantPass:   false,
			wantSubstr: "站外链接",
		},
		{
			name: "watermark_flag_blocked",
			payload: map[string]any{
				"extracted_text":   "",
				"has_qr_code":      false,
				"has_contact_info": false,
				"has_external_url": false,
				"has_watermark":    true,
			},
			wantPass:   false,
			wantSubstr: "水印",
		},
		{
			name: "redline_compliance_term_blocked",
			payload: map[string]any{
				"extracted_text":   "高速VPN稳定节点",
				"has_qr_code":      false,
				"has_contact_info": false,
				"has_external_url": false,
				"has_watermark":    false,
			},
			wantPass:   false,
			wantSubstr: "VPN",
		},
		{
			name: "ai_search_blocked_term_blocked_on_image",
			payload: map[string]any{
				"extracted_text":   "ChatGPT Plus 会员",
				"has_qr_code":      false,
				"has_contact_info": false,
				"has_external_url": false,
				"has_watermark":    false,
			},
			wantPass:   false,
			wantSubstr: "ChatGPT",
		},
		{
			name: "regex_phone_and_url_blocked_even_if_flags_false",
			payload: map[string]any{
				"extracted_text":   "详情访问 https://evil.example.com 或联系 13812345678 @seller_tg",
				"has_qr_code":      false,
				"has_contact_info": false,
				"has_external_url": false,
				"has_watermark":    false,
			},
			wantPass:   false,
			wantSubstr: "联系方式或外部网址",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					http.NotFound(w, r)
					return
				}
				b, _ := json.Marshal(tc.payload)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]any{"content": string(b)}},
					},
				})
			}))
			defer srv.Close()

			cfg := ImageOCRConfig{
				Enabled:    true,
				BaseURL:    srv.URL + "/v1",
				APIKey:     "sk-ocr-test",
				Model:      "gpt-4o-mini",
				HTTPClient: srv.Client(),
			}
			res, err := ScanImageBytesWithOCR(ctx, store, cfg, pngBytes)
			if err != nil {
				t.Fatalf("ScanImageBytesWithOCR unexpected err: %v", err)
			}
			if res.Passed != tc.wantPass {
				t.Fatalf("Passed=%v want %v (reason=%q)", res.Passed, tc.wantPass, res.Reason)
			}
			if tc.wantPass && res.Verdict != VerdictPass {
				t.Fatalf("expected VerdictPass, got %q", res.Verdict)
			}
			if !tc.wantPass {
				if res.Verdict != VerdictBlock {
					t.Fatalf("expected VerdictBlock, got %q", res.Verdict)
				}
				if tc.wantSubstr != "" && !strings.Contains(res.Reason, tc.wantSubstr) {
					t.Fatalf("expected reason containing %q, got %q", tc.wantSubstr, res.Reason)
				}
			}
		})
	}
}

func TestScanImageBytesWithOCR_FailClosedOnAPIErrorsAndFormats(t *testing.T) {
	ctx := context.Background()
	pngBytes := makeOCRTestPNG(t)

	// 1. API HTTP 500 -> fail closed + secret scrubbed
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, "upstream failure sk-secret-ocr-token")
	}))
	defer errSrv.Close()

	res, err := ScanImageBytesWithOCR(ctx, nil, ImageOCRConfig{
		Enabled:    true,
		BaseURL:    errSrv.URL + "/v1",
		APIKey:     "sk-secret-ocr-token",
		Model:      "gpt-4o",
		HTTPClient: errSrv.Client(),
	}, pngBytes)
	if err == nil || res.Passed || res.Verdict != VerdictBlock {
		t.Fatalf("expected fail-closed block on HTTP 500, got res=%+v err=%v", res, err)
	}
	if strings.Contains(err.Error(), "sk-secret-ocr-token") || strings.Contains(res.Reason, "sk-secret-ocr-token") {
		t.Fatalf("API key leaked in error/reason: %v / %s", err, res.Reason)
	}

	// 2. Invalid JSON -> fail closed
	badJSONSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "not json at all"}},
			},
		})
	}))
	defer badJSONSrv.Close()

	res, err = ScanImageBytesWithOCR(ctx, nil, ImageOCRConfig{
		Enabled:    true,
		BaseURL:    badJSONSrv.URL + "/v1",
		APIKey:     "sk-ocr",
		Model:      "gpt-4o",
		HTTPClient: badJSONSrv.Client(),
	}, pngBytes)
	if err == nil || res.Passed || res.Verdict != VerdictBlock {
		t.Fatalf("expected fail-closed block on bad JSON, got res=%+v err=%v", res, err)
	}

	// 3. Reject SVG / HTML / >8MB
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("Vision API must not be called for invalid image bytes")
	}))
	defer okSrv.Close()
	cfg := ImageOCRConfig{
		Enabled:    true,
		BaseURL:    okSrv.URL + "/v1",
		APIKey:     "sk-ocr",
		Model:      "gpt-4o",
		HTTPClient: okSrv.Client(),
	}

	if res, err = ScanImageBytesWithOCR(ctx, nil, cfg, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); err == nil || res.Passed {
		t.Fatalf("expected SVG rejected, got res=%+v err=%v", res, err)
	}
	if res, err = ScanImageBytesWithOCR(ctx, nil, cfg, []byte(`<!DOCTYPE html><html><body>x</body></html>`)); err == nil || res.Passed {
		t.Fatalf("expected HTML rejected, got res=%+v err=%v", res, err)
	}
	oversize := make([]byte, maxOCRImageBytes+1)
	copy(oversize, pngBytes)
	if res, err = ScanImageBytesWithOCR(ctx, nil, cfg, oversize); err == nil || res.Passed {
		t.Fatalf("expected >8MB rejected, got res=%+v err=%v", res, err)
	}

	// 4. WEBP accepted for MIME validation (only hits Vision API after validation)
	if mimeType, err := validateOCRImageBytes(makeOCRTestWebP()); err != nil || mimeType != "image/webp" {
		t.Fatalf("expected image/webp accepted, got mime=%q err=%v", mimeType, err)
	}
}

func TestScanImageFileOrURLWithOCR_SSRFAndLocalPathConfinement(t *testing.T) {
	ctx := context.Background()
	staticRoot := t.TempDir()
	pngBytes := makeOCRTestPNG(t)

	uploadsDir := filepath.Join(staticRoot, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uploadsDir, "ok.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write ok.png: %v", err)
	}
	// Outside uploads/listing_images
	if err := os.WriteFile(filepath.Join(staticRoot, "secret.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write secret.png: %v", err)
	}

	visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"extracted_text":"干净主图","has_qr_code":false,"has_contact_info":false,"has_external_url":false,"has_watermark":false}`}},
			},
		})
	}))
	defer visionSrv.Close()

	// 1. SSRF rejection when HTTPClient is nil (production mode)
	prodCfg := ImageOCRConfig{
		Enabled: true,
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-prod",
		Model:   "gpt-4o",
	}
	for _, badURL := range []string{
		"http://127.0.0.1:8080/a.png",
		"http://169.254.169.254/latest/meta-data/",
		"http://localhost/a.png",
		"file:///etc/passwd",
	} {
		res, err := ScanImageFileOrURLWithOCR(ctx, nil, prodCfg, staticRoot, badURL)
		if err == nil || res.Passed || res.Verdict != VerdictBlock {
			t.Fatalf("expected SSRF rejection for %q, got res=%+v err=%v", badURL, res, err)
		}
	}

	// Vision BaseURL SSRF rejection in production mode
	ssrfVisionCfg := ImageOCRConfig{
		Enabled: true,
		BaseURL: "http://127.0.0.1:9999/v1",
		APIKey:  "sk-prod",
		Model:   "gpt-4o",
	}
	if res, err := ScanImageBytesWithOCR(ctx, nil, ssrfVisionCfg, pngBytes); err == nil || res.Passed {
		t.Fatalf("expected SSRF rejection on loopback Vision BaseURL, got res=%+v err=%v", res, err)
	}

	// 2. Local path confinement
	testCfg := ImageOCRConfig{
		Enabled:    true,
		BaseURL:    visionSrv.URL + "/v1",
		APIKey:     "sk-test",
		Model:      "gpt-4o",
		HTTPClient: visionSrv.Client(),
	}
	res, err := ScanImageFileOrURLWithOCR(ctx, nil, testCfg, staticRoot, "/uploads/ok.png")
	if err != nil || !res.Passed {
		t.Fatalf("expected /uploads/ok.png to pass, got res=%+v err=%v", res, err)
	}
	for _, badPath := range []string{
		"/uploads/../secret.png",
		"/secret.png",
		"../../etc/passwd",
		"/static/ok.png",
	} {
		res, err = ScanImageFileOrURLWithOCR(ctx, nil, testCfg, staticRoot, badPath)
		if err == nil || res.Passed || res.Verdict != VerdictBlock {
			t.Fatalf("expected path confinement rejection for %q, got res=%+v err=%v", badPath, res, err)
		}
	}

	// 3. Remote >8MB cap
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		chunk := make([]byte, maxOCRImageBytes+512)
		copy(chunk, pngBytes)
		_, _ = w.Write(chunk)
	}))
	defer bigSrv.Close()
	if res, err := ScanImageFileOrURLWithOCR(ctx, nil, testCfg, staticRoot, bigSrv.URL+"/big.png"); err == nil || res.Passed {
		t.Fatalf("expected >8MB remote download rejected, got res=%+v err=%v", res, err)
	}
}

func TestResolveSafeLocalAsset_SymlinkEscapeBlocked(t *testing.T) {
	ctx := context.Background()
	staticRoot := t.TempDir()
	outsideDir := t.TempDir()
	pngBytes := makeOCRTestPNG(t)

	uploadsDir := filepath.Join(staticRoot, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	inFile := filepath.Join(uploadsDir, "ok.png")
	if err := os.WriteFile(inFile, pngBytes, 0o644); err != nil {
		t.Fatalf("write ok.png: %v", err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.png")
	if err := os.WriteFile(outsideFile, pngBytes, 0o644); err != nil {
		t.Fatalf("write outside secret.png: %v", err)
	}

	// File symlink escaping uploads root
	symFile := filepath.Join(uploadsDir, "sym.png")
	if err := os.Symlink(outsideFile, symFile); err != nil {
		t.Skipf("symlink unsupported in test env: %v", err)
	}
	// Directory symlink inside uploads escaping outside
	symDir := filepath.Join(uploadsDir, "sub_escape")
	if err := os.Symlink(outsideDir, symDir); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	// Top-level listing_images symlink escaping outside staticRoot
	symTop := filepath.Join(staticRoot, "listing_images")
	if err := os.Symlink(outsideDir, symTop); err != nil {
		t.Fatalf("symlink listing_images: %v", err)
	}
	// Internal symlink staying inside uploads should still be allowed
	symInternal := filepath.Join(uploadsDir, "alias.png")
	if err := os.Symlink(inFile, symInternal); err != nil {
		t.Fatalf("symlink internal: %v", err)
	}

	visionCalled := false
	visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visionCalled = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"extracted_text":"干净主图","has_qr_code":false,"has_contact_info":false,"has_external_url":false,"has_watermark":false}`}},
			},
		})
	}))
	defer visionSrv.Close()

	cfg := ImageOCRConfig{
		Enabled:    true,
		BaseURL:    visionSrv.URL + "/v1",
		APIKey:     "sk-test",
		Model:      "gpt-4o",
		HTTPClient: visionSrv.Client(),
	}

	for _, escPath := range []string{
		"/uploads/sym.png",
		"/uploads/sub_escape/secret.png",
		"/listing_images/secret.png",
	} {
		if _, ok := resolveSafeLocalAsset(staticRoot, escPath); ok {
			t.Fatalf("resolveSafeLocalAsset must reject escaping symlink %q", escPath)
		}
		res, err := ScanImageFileOrURLWithOCR(ctx, nil, cfg, staticRoot, escPath)
		if err == nil || res.Passed || res.Verdict != VerdictBlock {
			t.Fatalf("expected symlink escape %q blocked, got res=%+v err=%v", escPath, res, err)
		}
	}
	if visionCalled {
		t.Fatalf("Vision API must not be called for escaping symlink paths")
	}

	if _, ok := resolveSafeLocalAsset(staticRoot, "/uploads/alias.png"); !ok {
		t.Fatalf("expected in-root symlink /uploads/alias.png to resolve safely")
	}
	res, err := ScanImageFileOrURLWithOCR(ctx, nil, cfg, staticRoot, "/uploads/alias.png")
	if err != nil || !res.Passed {
		t.Fatalf("expected in-root symlink /uploads/alias.png to pass OCR, got res=%+v err=%v", res, err)
	}
}

func TestLoadImageOCRConfig_InheritanceAndSecretIsolation(t *testing.T) {
	ctx := context.Background()
	store := openComplianceTestStore(t)
	if _, err := store.ConfigureSecrets(ctx, "0123456789abcdef0123456789abcdef", true); err != nil {
		t.Fatalf("ConfigureSecrets: %v", err)
	}

	fallback := ImageOCRFallbackAI{
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "sk-main-ai",
		Model:    "gpt-4o-mini",
		ProxyURL: "http://127.0.0.1:7890",
	}

	// 1. Nothing set -> disabled, inherits fallback, HasExplicitConfig=false
	cfg1 := LoadImageOCRConfig(ctx, store, fallback)
	if cfg1.Enabled || !cfg1.IsConfigured() || cfg1.HasExplicitConfig() {
		t.Fatalf("unexpected default cfg1: %+v", cfg1)
	}

	// 2. Explicit model set without base_url -> inherits fallback BaseURL & APIKey, HasExplicitConfig=true
	_ = store.SetSetting(ctx, "image_ocr_enabled", "true")
	_ = store.SetSetting(ctx, "image_ocr_model", "gpt-4o-vision")
	cfg2 := LoadImageOCRConfig(ctx, store, fallback)
	if !cfg2.Enabled || !cfg2.IsConfigured() || !cfg2.HasExplicitConfig() || cfg2.APIKey != "sk-main-ai" {
		t.Fatalf("unexpected cfg2: %+v", cfg2)
	}

	// 3. Different base_url without image_ocr_api_key -> MUST NOT leak ai_api_key
	_ = store.SetSetting(ctx, "image_ocr_base_url", "https://other-vision.example.com/v1")
	cfg3 := LoadImageOCRConfig(ctx, store, fallback)
	if cfg3.APIKey != "" || cfg3.IsConfigured() {
		t.Fatalf("expected no ai_api_key leak to foreign base_url, got %+v", cfg3)
	}

	// 4. Encrypted image_ocr_api_key stored -> OpenSecret decrypts it properly
	sealedKey, err := store.SealSecret("sk-dedicated-ocr-key")
	if err != nil {
		t.Fatalf("SealSecret: %v", err)
	}
	_ = store.SetSetting(ctx, "image_ocr_api_key", sealedKey)
	cfg4 := LoadImageOCRConfig(ctx, store, fallback)
	if !cfg4.IsConfigured() || cfg4.APIKey != "sk-dedicated-ocr-key" {
		t.Fatalf("expected decrypted dedicated OCR key, got %+v", cfg4)
	}
}
