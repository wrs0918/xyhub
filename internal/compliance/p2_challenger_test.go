package compliance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestP2Challenger_ImageOCRSymlinkEscapeBlocked(t *testing.T) {
	ctx := context.Background()
	outsideDir := t.TempDir()
	outsidePNG := filepath.Join(outsideDir, "outside_secret.png")
	if err := os.WriteFile(outsidePNG, makeOCRTestPNG(t), 0o644); err != nil {
		t.Fatalf("write outside png: %v", err)
	}

	staticRoot := t.TempDir()
	uploadsDir := filepath.Join(staticRoot, "uploads")
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		t.Fatalf("mkdir uploads: %v", err)
	}
	symPath := filepath.Join(uploadsDir, "sym.png")
	if err := os.Symlink(outsidePNG, symPath); err != nil {
		t.Skipf("symlink unsupported in environment: %v", err)
	}

	var visionCalled atomic.Bool
	visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visionCalled.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"extracted_text":"","has_qr_code":false,"has_contact_info":false,"has_external_url":false,"has_watermark":false}`}},
			},
		})
	}))
	defer visionSrv.Close()

	cfg := ImageOCRConfig{
		Enabled:    true,
		BaseURL:    visionSrv.URL + "/v1",
		APIKey:     "sk-ocr",
		Model:      "gpt-4o",
		HTTPClient: visionSrv.Client(),
	}

	res, err := ScanImageFileOrURLWithOCR(ctx, nil, cfg, staticRoot, "/uploads/sym.png")
	if err == nil || res.Passed || res.Verdict != VerdictBlock || visionCalled.Load() {
		t.Fatalf("symlink escape inside uploads must be rejected before reading/scanning external file; got res=%+v err=%v visionCalled=%v",
			res, err, visionCalled.Load())
	}
}

func TestP2Challenger_ImageOCRDisguisedPayloadsAndForeignKeyIsolation(t *testing.T) {
	ctx := context.Background()
	store := openComplianceTestStore(t)

	// 1. Disguised SVG with >512 bytes XML comment preamble must still be rejected without calling Vision API
	var visionCalled atomic.Bool
	visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visionCalled.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{bad json"}}]}`))
	}))
	defer visionSrv.Close()

	cfg := ImageOCRConfig{
		Enabled:    true,
		BaseURL:    visionSrv.URL + "/v1",
		APIKey:     "sk-ocr",
		Model:      "gpt-4o",
		HTTPClient: visionSrv.Client(),
	}

	preambleSVG := append([]byte("<?xml version=\"1.0\"?><!-- "+strings.Repeat("A", 600)+" -->"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)...)
	if res, err := ScanImageBytesWithOCR(ctx, store, cfg, preambleSVG); err == nil || res.Passed || visionCalled.Load() {
		t.Fatalf("expected long-preamble SVG rejected before Vision API, got res=%+v err=%v visionCalled=%v", res, err, visionCalled.Load())
	}

	// 2. Malformed PNG header + garbage body -> rejected before Vision API
	fakePNG := append([]byte("\x89PNG\r\n\x1a\n"), []byte("not real png chunks")...)
	if res, err := ScanImageBytesWithOCR(ctx, store, cfg, fakePNG); err == nil || res.Passed || visionCalled.Load() {
		t.Fatalf("expected malformed PNG rejected before Vision API, got res=%+v err=%v", res, err)
	}

	// 3. Path-modified foreign image_ocr_base_url (same host, different path) MUST NOT inherit ai_api_key
	fallback := ImageOCRFallbackAI{
		BaseURL: "https://api.openai.com/v1",
		APIKey:  "sk-main-ai-secret",
		Model:   "gpt-4o-mini",
	}
	_ = store.SetSetting(ctx, "image_ocr_enabled", "true")
	_ = store.SetSetting(ctx, "image_ocr_base_url", "https://api.openai.com/custom-evil")
	loaded := LoadImageOCRConfig(ctx, store, fallback)
	if loaded.APIKey != "" || loaded.IsConfigured() {
		t.Fatalf("ai_api_key must not leak when image_ocr_base_url differs from ai_base_url, got %+v", loaded)
	}
}
