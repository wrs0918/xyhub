package xianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// AIConfig holds OpenAI-compatible endpoint settings for listing copywriting and smart CS.
type AIConfig struct {
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
}

// LLMChatMessage represents a single OpenAI-compatible chat turn.
type LLMChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// IsConfigured reports whether BaseURL, APIKey, and Model are all non-empty.
func (c AIConfig) IsConfigured() bool {
	return strings.TrimSpace(c.BaseURL) != "" &&
		strings.TrimSpace(c.APIKey) != "" &&
		strings.TrimSpace(c.Model) != ""
}

// CallChatCompletion invokes an OpenAI-compatible /chat/completions endpoint and returns the assistant message content.
func CallChatCompletion(ctx context.Context, cfg AIConfig, messages []LLMChatMessage, temperature float64, maxTokens int, jsonMode bool) (string, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	apiKey := strings.TrimSpace(cfg.APIKey)
	model := strings.TrimSpace(cfg.Model)
	if baseURL == "" || apiKey == "" || model == "" {
		return "", fmt.Errorf("请先在系统设置或 .env 中配置 AI_BASE_URL / AI_API_KEY / AI_MODEL")
	}

	payload := map[string]any{
		"model":       model,
		"messages":    messages,
		"temperature": temperature,
	}
	if maxTokens > 0 {
		payload["max_tokens"] = maxTokens
	}
	if jsonMode {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}
	reqBody, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("模型接口请求失败：%w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("模型接口请求失败：%w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return "", fmt.Errorf("读取模型响应失败：%w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("模型调用失败（HTTP %d）", resp.StatusCode)
	}

	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope.Choices) == 0 {
		return "", fmt.Errorf("模型未返回有效响应")
	}
	return strings.TrimSpace(envelope.Choices[0].Message.Content), nil
}

// GeneratedListing is the structured JSON listing copy returned by GenerateListing.
type GeneratedListing struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

// GenerateListing calls an OpenAI-compatible /chat/completions endpoint to generate
// compliant Xianyu listing copy (title, description, tags).
func GenerateListing(ctx context.Context, cfg AIConfig, keyword, notes string, priceCNY *float64) (*GeneratedListing, error) {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 90 * time.Second}
	}
	priceHint := ""
	if priceCNY != nil && *priceCNY > 0 {
		priceHint = fmt.Sprintf("；预期售价约 %.2f 元", *priceCNY)
	}
	prompt := fmt.Sprintf(
		"请为闲鱼生成真实、简洁、合规的商品发布文案。不得编造官方授权、销量、虚假库存或夸大承诺。"+
			"严格返回 JSON 对象，字段包含：title（30字以内标题）、description（结构化商品详情与发货说明）、"+
			"tags（3~6个标签字符串数组）。商品关键词：%s%s。补充说明：%s",
		strings.TrimSpace(keyword), priceHint, strings.TrimSpace(notes),
	)

	content, err := CallChatCompletion(ctx, cfg, []LLMChatMessage{
		{Role: "user", Content: prompt},
	}, 0.5, 0, true)
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		return nil, fmt.Errorf("模型未返回有效的 JSON 商品文案")
	}
	if strings.TrimSpace(parsed.Title) == "" || strings.TrimSpace(parsed.Description) == "" {
		return nil, fmt.Errorf("模型未返回有效的 JSON 商品文案")
	}

	var tags []string
	for _, t := range parsed.Tags {
		if s := strings.TrimSpace(t); s != "" {
			tags = append(tags, s)
			if len(tags) >= 8 {
				break
			}
		}
	}
	if tags == nil {
		tags = []string{}
	}
	return &GeneratedListing{
		Title:       truncateRunes(strings.TrimSpace(parsed.Title), 200),
		Description: truncateRunes(strings.TrimSpace(parsed.Description), 10000),
		Tags:        tags,
	}, nil
}
