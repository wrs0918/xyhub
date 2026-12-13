package xianyu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListModels_OpenAIAndGeminiFormats(t *testing.T) {
	ctx := context.Background()

	// 1. OpenAI-compatible /models response with models/ prefix normalization & deduplication
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-list-secret-123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid key sk-list-secret-123"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"object": "list",
			"data": [
				{"id": "gpt-4o-mini", "owned_by": "openai"},
				{"id": "models/gemini-2.5-flash", "owned_by": "google"},
				{"id": "gemini-2.5-flash", "owned_by": "google"},
				{"id": "deepseek-chat", "owned_by": "deepseek"}
			]
		}`))
	}))
	defer openAISrv.Close()

	models, err := ListModels(ctx, AIConfig{
		BaseURL:    openAISrv.URL + "/v1/chat/completions",
		APIKey:     "sk-list-secret-123",
		HTTPClient: openAISrv.Client(),
	})
	if err != nil {
		t.Fatalf("ListModels OpenAI error: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("expected 3 deduplicated models, got %d: %+v", len(models), models)
	}
	// Sorted alphabetically: deepseek-chat, gemini-2.5-flash, gpt-4o-mini
	if models[0].ID != "deepseek-chat" || models[1].ID != "gemini-2.5-flash" || models[2].ID != "gpt-4o-mini" {
		t.Fatalf("unexpected model IDs: %+v", models)
	}

	// 2. Auth error scrubs API key
	_, err = ListModels(ctx, AIConfig{
		BaseURL:    openAISrv.URL + "/v1/models",
		APIKey:     "sk-wrong-key-999",
		HTTPClient: openAISrv.Client(),
	})
	if err == nil {
		t.Fatalf("expected error on 401")
	}
	if strings.Contains(err.Error(), "sk-wrong-key-999") {
		t.Fatalf("API key leaked in error: %s", err.Error())
	}

	// 3. Google native /v1beta/models payload filters out embedding-only models
	nativeRaw := []byte(`{
		"models": [
			{
				"name": "models/gemini-2.5-pro",
				"displayName": "Gemini 2.5 Pro",
				"description": "Most capable model",
				"supportedGenerationMethods": ["generateContent", "countTokens"]
			},
			{
				"name": "models/text-embedding-004",
				"displayName": "Text Embedding 004",
				"supportedGenerationMethods": ["embedContent"]
			}
		]
	}`)
	parsed := parseModelsPayload(nativeRaw)
	if len(parsed) != 1 || parsed[0].ID != "gemini-2.5-pro" || parsed[0].DisplayName != "Gemini 2.5 Pro" || parsed[0].OwnedBy != "google" {
		t.Fatalf("unexpected Gemini native parsed models: %+v", parsed)
	}

	// 4. Plain JSON string array fallback
	arrParsed := parseModelsPayload([]byte(`["qwen-max","qwen-turbo"]`))
	if len(arrParsed) != 2 || arrParsed[0].ID != "qwen-max" {
		t.Fatalf("unexpected string array parsed models: %+v", arrParsed)
	}

	// 5. Validation errors for empty URL / empty key / bad proxy
	if _, err := ListModels(ctx, AIConfig{APIKey: "k"}); err == nil {
		t.Fatalf("expected error for missing BaseURL")
	}
	if _, err := ListModels(ctx, AIConfig{BaseURL: "https://api.openai.com/v1"}); err == nil {
		t.Fatalf("expected error for missing APIKey")
	}
	if _, err := ListModels(ctx, AIConfig{
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "sk-abc",
		ProxyURL: "ftp://bad-proxy:1234",
	}); err == nil {
		t.Fatalf("expected error for invalid proxy scheme")
	}

	// 6. NormalizeAIBaseURL strips /models
	if got := NormalizeAIBaseURL("https://api.openai.com/v1/models/"); got != "https://api.openai.com/v1" {
		t.Fatalf("NormalizeAIBaseURL(/models) = %q, want https://api.openai.com/v1", got)
	}
}

func TestListModels_BareHostV1Fallback(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"o3-mini"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Bare host without /v1 -> /models returns 404 -> falls back to /v1/models
	models, err := ListModels(ctx, AIConfig{
		BaseURL:    srv.URL,
		APIKey:     "sk-bare-host",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("ListModels bare host fallback failed: %v", err)
	}
	if len(models) != 2 || models[0].ID != "gpt-4o" || models[1].ID != "o3-mini" {
		t.Fatalf("unexpected fallback models: %+v", models)
	}
}

func TestCallChatCompletion_ReasoningAndGPT5AndMultiPart(t *testing.T) {
	ctx := context.Background()
	var captured []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		captured = append(captured, body)
		w.Header().Set("Content-Type", "application/json")
		model, _ := body["model"].(string)
		if model == "gpt-5" {
			// Multi-part content array response
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"OK from gpt-5"}]}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
	}))
	defer srv.Close()

	// 1. gpt-5: must use max_completion_tokens (>= 1024), omit max_tokens and temperature, parse multi-part content
	out, err := CallChatCompletion(ctx, AIConfig{
		BaseURL:    srv.URL + "/v1",
		APIKey:     "sk-test",
		Model:      "gpt-5",
		HTTPClient: srv.Client(),
	}, []LLMChatMessage{{Role: "user", Content: "ping"}}, 0, 32, false)
	if err != nil {
		t.Fatalf("gpt-5 CallChatCompletion error: %v", err)
	}
	if out != "OK from gpt-5" {
		t.Fatalf("gpt-5 content = %q, want 'OK from gpt-5'", out)
	}
	if len(captured) != 1 {
		t.Fatalf("expected 1 captured request, got %d", len(captured))
	}
	if _, hasOld := captured[0]["max_tokens"]; hasOld {
		t.Fatalf("gpt-5 request must not send legacy max_tokens: %+v", captured[0])
	}
	if _, hasTemp := captured[0]["temperature"]; hasTemp {
		t.Fatalf("gpt-5 request must not send temperature: %+v", captured[0])
	}
	if mct, ok := captured[0]["max_completion_tokens"].(float64); !ok || mct < 1024 {
		t.Fatalf("gpt-5 max_completion_tokens = %v, want >= 1024", captured[0]["max_completion_tokens"])
	}

	// 2. deepseek-reasoner: keeps max_tokens bumped to >= 1024
	_, err = CallChatCompletion(ctx, AIConfig{
		BaseURL:    srv.URL + "/v1",
		APIKey:     "sk-test",
		Model:      "deepseek-reasoner",
		HTTPClient: srv.Client(),
	}, []LLMChatMessage{{Role: "user", Content: "ping"}}, 0.2, 32, false)
	if err != nil {
		t.Fatalf("deepseek-reasoner CallChatCompletion error: %v", err)
	}
	if mt, ok := captured[1]["max_tokens"].(float64); !ok || mt < 1024 {
		t.Fatalf("deepseek-reasoner max_tokens = %v, want >= 1024", captured[1]["max_tokens"])
	}
}
