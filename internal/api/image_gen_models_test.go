package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListAIModelsImageGenPurpose(t *testing.T) {
	_, router, cfg := setupTestServer(t)
	authHdr := map[string]string{"Authorization": "Bearer " + cfg.APIToken}

	var gotTextAuth string
	textSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTextAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini","owned_by":"openai"},{"id":"dall-e-3","owned_by":"openai"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer textSrv.Close()

	var gotOtherAuth string
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOtherAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"black-forest-labs/FLUX.1-schnell","owned_by":"bfl"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer otherSrv.Close()

	// Configure text AI only
	rec := doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"ai_base_url":  textSrv.URL + "/v1",
		"ai_api_key":   "sk-text-reuse-secret-key",
		"ai_proxy_url": "",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings = %d: %s", rec.Code, rec.Body.String())
	}

	// 1. purpose=image_gen with no image_gen settings reuses text AI base URL and key
	rec = doJSON(t, router, http.MethodPost, "/api/ai/models", map[string]any{
		"purpose": "image_gen",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/models (image_gen reuse) = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-text-reuse-secret-key")) {
		t.Fatalf("response leaked text AI key")
	}
	if gotTextAuth != "Bearer sk-text-reuse-secret-key" {
		t.Fatalf("expected text server to receive text key, got %q", gotTextAuth)
	}
	var resp struct {
		OK     bool `json:"ok"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.OK || len(resp.Models) != 2 {
		t.Fatalf("unexpected response: %s", rec.Body.String())
	}

	// 2. Saved image_gen_base_url on a different host with no image key must NOT send text key
	rec = doJSON(t, router, http.MethodPatch, "/api/settings", map[string]any{
		"image_gen_base_url": otherSrv.URL + "/v1",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH image_gen_base_url = %d: %s", rec.Code, rec.Body.String())
	}
	gotOtherAuth = "unset"
	rec = doJSON(t, router, http.MethodPost, "/api/ai/models", map[string]any{
		"purpose": "image_gen",
	}, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/models (other host) = %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-text-reuse-secret-key")) {
		t.Fatalf("response leaked text AI key on different host")
	}
	if gotOtherAuth != "unset" {
		t.Fatalf("expected different host without image key not to be called (no text key leak), got Authorization=%q", gotOtherAuth)
	}
	var otherResp struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &otherResp); err != nil {
		t.Fatalf("unmarshal other host response: %v", err)
	}
	if otherResp.OK {
		t.Fatalf("expected ok=false when different host has no image key, got: %s", rec.Body.String())
	}
}
