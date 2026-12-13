package xianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

var aiProxyTransportCache sync.Map // map[string]*http.Transport

// AIConfig holds OpenAI-compatible endpoint settings for listing copywriting and smart CS.
type AIConfig struct {
	BaseURL    string
	APIKey     string
	Model      string
	ProxyURL   string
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

// NormalizeAIBaseURL trims whitespace and trailing slashes, strips any trailing
// /chat/completions segment, and normalizes Google Gemini endpoints
// (generativelanguage.googleapis.com bare, /v1beta, or /v1) to the OpenAI-compatible
// /v1beta/openai base URL.
func NormalizeAIBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(s), "/chat/completions") {
		s = strings.TrimRight(s[:len(s)-len("/chat/completions")], "/")
	} else if strings.HasSuffix(strings.ToLower(s), "/models") {
		s = strings.TrimRight(s[:len(s)-len("/models")], "/")
	}
	parseTarget := s
	if strings.HasPrefix(strings.ToLower(parseTarget), "generativelanguage.googleapis.com") {
		parseTarget = "https://" + parseTarget
	}
	if u, err := url.Parse(parseTarget); err == nil && strings.EqualFold(u.Hostname(), "generativelanguage.googleapis.com") {
		p := strings.ToLower(strings.TrimRight(u.Path, "/"))
		if p == "" || p == "/v1beta" || p == "/v1" {
			return "https://generativelanguage.googleapis.com/v1beta/openai"
		}
		if p == "/v1beta/openai" {
			return "https://generativelanguage.googleapis.com/v1beta/openai"
		}
	}
	return s
}

func buildAIHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	raw := strings.TrimSpace(proxyURL)
	if raw == "" {
		return newPooledHTTPClient(timeout), nil
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return nil, fmt.Errorf("AI 代理地址格式无效，请使用 http://、https://、socks5:// 或 socks5h:// 开头")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("AI 代理协议不支持 %q（仅支持 http/https/socks5/socks5h）", u.Scheme)
	}
	if cached, ok := aiProxyTransportCache.Load(raw); ok {
		if tr, ok2 := cached.(*http.Transport); ok2 && tr != nil {
			return &http.Client{Timeout: timeout, Transport: tr}, nil
		}
	}
	tr := sharedMTOPTransport.Clone()
	tr.Proxy = http.ProxyURL(u)
	actual, _ := aiProxyTransportCache.LoadOrStore(raw, tr)
	return &http.Client{
		Timeout:   timeout,
		Transport: actual.(*http.Transport),
	}, nil
}

func scrubAPIKey(msg, apiKey string) string {
	key := strings.TrimSpace(apiKey)
	if key == "" || msg == "" {
		return msg
	}
	return strings.ReplaceAll(msg, key, "[REDACTED]")
}

func parseAIErrorMessage(raw []byte, apiKey string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var obj struct {
		Error *struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal(trimmed, &obj); err == nil {
		if obj.Error != nil && strings.TrimSpace(obj.Error.Message) != "" {
			return truncateRunes(scrubAPIKey(strings.TrimSpace(obj.Error.Message), apiKey), 300)
		}
		if strings.TrimSpace(obj.Message) != "" {
			return truncateRunes(scrubAPIKey(strings.TrimSpace(obj.Message), apiKey), 300)
		}
		if strings.TrimSpace(obj.Detail) != "" {
			return truncateRunes(scrubAPIKey(strings.TrimSpace(obj.Detail), apiKey), 300)
		}
	}
	var arr []struct {
		Error *struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &arr); err == nil {
		for _, item := range arr {
			if item.Error != nil && strings.TrimSpace(item.Error.Message) != "" {
				return truncateRunes(scrubAPIKey(strings.TrimSpace(item.Error.Message), apiKey), 300)
			}
		}
	}
	return ""
}

func stripMarkdownCodeFences(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	rest := trimmed[3:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[nl+1:]
	} else {
		rest = strings.TrimSpace(rest)
	}
	if idx := strings.LastIndex(rest, "```"); idx >= 0 {
		rest = rest[:idx]
	}
	return strings.TrimSpace(rest)
}

func isOpenAIReasoningModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	// Strip provider prefixes like "openai/o3-mini"
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	return strings.HasPrefix(m, "o1") ||
		strings.HasPrefix(m, "o3") ||
		strings.HasPrefix(m, "o4") ||
		strings.HasPrefix(m, "gpt-5")
}

func isThinkingHeavyModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return isOpenAIReasoningModel(m) ||
		strings.Contains(m, "gemini") ||
		strings.Contains(m, "reasoner") ||
		strings.Contains(m, "deepseek-r1") ||
		strings.Contains(m, "qwq") ||
		strings.Contains(m, "thinking")
}

func extractChatMessageText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var str string
	if err := json.Unmarshal(trimmed, &str); err == nil {
		return strings.TrimSpace(str)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil && len(parts) > 0 {
		var sb strings.Builder
		for _, p := range parts {
			if t := strings.TrimSpace(p.Text); t != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(t)
			}
		}
		return strings.TrimSpace(sb.String())
	}
	return ""
}

// CallChatCompletion invokes an OpenAI-compatible /chat/completions endpoint and returns the assistant message content.
func CallChatCompletion(ctx context.Context, cfg AIConfig, messages []LLMChatMessage, temperature float64, maxTokens int, jsonMode bool) (string, error) {
	baseURL := NormalizeAIBaseURL(cfg.BaseURL)
	apiKey := strings.TrimSpace(cfg.APIKey)
	model := strings.TrimSpace(cfg.Model)
	if baseURL == "" || apiKey == "" || model == "" {
		return "", fmt.Errorf("请先在系统设置或 .env 中配置 AI_BASE_URL / AI_API_KEY / AI_MODEL")
	}

	effectiveMaxTokens := maxTokens
	if isThinkingHeavyModel(model) && effectiveMaxTokens > 0 && effectiveMaxTokens < 1024 {
		effectiveMaxTokens = 1024
	}

	payload := map[string]any{
		"model":    model,
		"messages": messages,
	}
	// OpenAI o1/o3/o4/gpt-5 reasoning models reject non-default temperature and require max_completion_tokens.
	if isOpenAIReasoningModel(model) {
		if effectiveMaxTokens > 0 {
			payload["max_completion_tokens"] = effectiveMaxTokens
		}
	} else {
		payload["temperature"] = temperature
		if effectiveMaxTokens > 0 {
			payload["max_tokens"] = effectiveMaxTokens
		}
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
		var cliErr error
		client, cliErr = buildAIHTTPClient(cfg.ProxyURL, 60*time.Second)
		if cliErr != nil {
			return "", cliErr
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("模型接口请求失败：%s", scrubAPIKey(err.Error(), apiKey))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		errMsg := scrubAPIKey(err.Error(), apiKey)
		hint := ""
		if strings.Contains(strings.ToLower(baseURL), "googleapis.com") && strings.TrimSpace(cfg.ProxyURL) == "" {
			hint = "；直连 Google API 失败，建议在设置中配置「AI 专属代理」（支持 http:// 或 socks5://）"
		}
		return "", fmt.Errorf("模型接口请求失败：%s%s", errMsg, hint)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return "", fmt.Errorf("读取模型响应失败：%s", scrubAPIKey(err.Error(), apiKey))
	}
	if resp.StatusCode != http.StatusOK {
		if detail := parseAIErrorMessage(raw, apiKey); detail != "" {
			return "", fmt.Errorf("模型调用失败（HTTP %d）：%s", resp.StatusCode, detail)
		}
		return "", fmt.Errorf("模型调用失败（HTTP %d）", resp.StatusCode)
	}

	var envelope struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope.Choices) == 0 {
		return "", fmt.Errorf("模型未返回有效响应")
	}
	return extractChatMessageText(envelope.Choices[0].Message.Content), nil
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
		cli, err := buildAIHTTPClient(cfg.ProxyURL, 90*time.Second)
		if err != nil {
			return nil, err
		}
		cfg.HTTPClient = cli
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
	}, 0.5, 1200, true)
	if err != nil {
		return nil, err
	}
	content = stripMarkdownCodeFences(content)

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

// AIModelInfo describes a model returned by an LLM provider's models listing API.
type AIModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	OwnedBy     string `json:"owned_by,omitempty"`
	Description string `json:"description,omitempty"`
}

func normalizeModelID(raw string) string {
	id := strings.TrimSpace(raw)
	if strings.HasPrefix(id, "models/") {
		id = strings.TrimPrefix(id, "models/")
	}
	return strings.TrimSpace(id)
}

func isGoogleGeminiHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Hostname(), "generativelanguage.googleapis.com")
}

func parseModelsPayload(raw []byte) []AIModelInfo {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	seen := make(map[string]struct{})
	out := make([]AIModelInfo, 0, 32)
	add := func(m AIModelInfo) {
		m.ID = normalizeModelID(m.ID)
		if m.ID == "" {
			return
		}
		if _, dup := seen[m.ID]; dup {
			return
		}
		seen[m.ID] = struct{}{}
		m.DisplayName = strings.TrimSpace(m.DisplayName)
		m.OwnedBy = strings.TrimSpace(m.OwnedBy)
		m.Description = truncateRunes(strings.TrimSpace(m.Description), 240)
		out = append(out, m)
	}

	// 1. Standard OpenAI {"data": [...]} or Google native {"models": [...]}
	var envelope struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"display_name"`
			OwnedBy     string `json:"owned_by"`
			Description string `json:"description"`
		} `json:"data"`
		Models []struct {
			Name                       string   `json:"name"`
			ID                         string   `json:"id"`
			DisplayName                string   `json:"displayName"`
			DisplayNameSnake           string   `json:"display_name"`
			Description                string   `json:"description"`
			OwnedBy                    string   `json:"owned_by"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err == nil {
		if len(envelope.Data) > 0 {
			for _, item := range envelope.Data {
				id := item.ID
				if id == "" {
					id = item.Name
				}
				disp := item.DisplayName
				if disp == "" && item.Name != "" && normalizeModelID(item.Name) != normalizeModelID(id) {
					disp = item.Name
				}
				add(AIModelInfo{
					ID:          id,
					DisplayName: disp,
					OwnedBy:     item.OwnedBy,
					Description: item.Description,
				})
			}
			return out
		}
		if len(envelope.Models) > 0 {
			// For Google native /v1beta/models, prefer generateContent-capable chat models.
			hasMethodMeta := false
			for _, item := range envelope.Models {
				if len(item.SupportedGenerationMethods) > 0 {
					hasMethodMeta = true
					break
				}
			}
			var filtered []AIModelInfo
			var all []AIModelInfo
			for _, item := range envelope.Models {
				id := item.ID
				if id == "" {
					id = item.Name
				}
				disp := item.DisplayName
				if disp == "" {
					disp = item.DisplayNameSnake
				}
				ownedBy := item.OwnedBy
				if ownedBy == "" && strings.HasPrefix(strings.TrimSpace(item.Name), "models/") {
					ownedBy = "google"
				}
				info := AIModelInfo{
					ID:          id,
					DisplayName: disp,
					OwnedBy:     ownedBy,
					Description: item.Description,
				}
				all = append(all, info)
				if !hasMethodMeta {
					filtered = append(filtered, info)
					continue
				}
				supportsGen := false
				for _, m := range item.SupportedGenerationMethods {
					if strings.EqualFold(strings.TrimSpace(m), "generateContent") {
						supportsGen = true
						break
					}
				}
				if supportsGen {
					filtered = append(filtered, info)
				}
			}
			chosen := filtered
			if len(chosen) == 0 {
				chosen = all
			}
			for _, item := range chosen {
				add(item)
			}
			return out
		}
	}

	// 2. Plain JSON array of objects [{"id": "..."}]
	var arrObj []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"display_name"`
		OwnedBy     string `json:"owned_by"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(trimmed, &arrObj); err == nil && len(arrObj) > 0 {
		for _, item := range arrObj {
			id := item.ID
			if id == "" {
				id = item.Name
			}
			add(AIModelInfo{
				ID:          id,
				DisplayName: item.DisplayName,
				OwnedBy:     item.OwnedBy,
				Description: item.Description,
			})
		}
		return out
	}

	// 3. Plain JSON array of strings ["model-a", "model-b"]
	var arrStr []string
	if err := json.Unmarshal(trimmed, &arrStr); err == nil && len(arrStr) > 0 {
		for _, s := range arrStr {
			add(AIModelInfo{ID: s})
		}
		return out
	}

	return nil
}

func fetchModelsRawOnce(ctx context.Context, client *http.Client, endpoint, authHeaderName, authHeaderVal, apiKey string) ([]AIModelInfo, string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", 0, fmt.Errorf("模型列表请求构建失败：%s", scrubAPIKey(err.Error(), apiKey))
	}
	req.Header.Set("Accept", "application/json")
	if authHeaderName != "" && authHeaderVal != "" {
		req.Header.Set(authHeaderName, authHeaderVal)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", 0, fmt.Errorf("拉取模型列表失败：%s", scrubAPIKey(err.Error(), apiKey))
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, "", resp.StatusCode, fmt.Errorf("读取模型列表响应失败：%s", scrubAPIKey(err.Error(), apiKey))
	}
	if resp.StatusCode != http.StatusOK {
		if detail := parseAIErrorMessage(raw, apiKey); detail != "" {
			return nil, "", resp.StatusCode, fmt.Errorf("拉取模型失败（HTTP %d）：%s", resp.StatusCode, detail)
		}
		return nil, "", resp.StatusCode, fmt.Errorf("拉取模型失败（HTTP %d）", resp.StatusCode)
	}
	var pageMeta struct {
		NextPageToken string `json:"nextPageToken"`
	}
	_ = json.Unmarshal(raw, &pageMeta)
	models := parseModelsPayload(raw)
	return models, strings.TrimSpace(pageMeta.NextPageToken), resp.StatusCode, nil
}

func hasAPIVersionSuffix(baseURL string) bool {
	lower := strings.ToLower(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	for _, suf := range []string{"/v1", "/v2", "/v3", "/v4", "/v1beta", "/openai"} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func dedupAndSortModels(list []AIModelInfo) []AIModelInfo {
	seen := make(map[string]struct{}, len(list))
	out := make([]AIModelInfo, 0, len(list))
	for _, m := range list {
		id := normalizeModelID(m.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		m.ID = id
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].ID) < strings.ToLower(out[j].ID)
	})
	return out
}

// ListModels fetches the list of models available for the given API key & Base URL.
// Supports OpenAI-compatible /models endpoints as well as Google AI Studio's native /v1beta/models (with pagination).
func ListModels(ctx context.Context, cfg AIConfig) ([]AIModelInfo, error) {
	baseURL := NormalizeAIBaseURL(cfg.BaseURL)
	apiKey := strings.TrimSpace(cfg.APIKey)
	if baseURL == "" {
		return nil, fmt.Errorf("请先填写 Base URL")
	}
	if apiKey == "" {
		return nil, fmt.Errorf("请先填写或保存 API Key")
	}

	client := cfg.HTTPClient
	if client == nil {
		var cliErr error
		client, cliErr = buildAIHTTPClient(cfg.ProxyURL, 25*time.Second)
		if cliErr != nil {
			return nil, cliErr
		}
	}

	var (
		models     []AIModelInfo
		statusCode int
		lastErr    error
	)

	// Google AI Studio: try native /v1beta/models first (with nextPageToken pagination) for rich
	// displayName & generateContent filtering, falling back to OpenAI-compatible /v1beta/openai/models
	// only on non-auth, non-network HTTP errors.
	if isGoogleGeminiHost(baseURL) {
		var googleAll []AIModelInfo
		pageToken := ""
		for page := 0; page < 5; page++ {
			nativeURL := "https://generativelanguage.googleapis.com/v1beta/models?pageSize=200"
			if pageToken != "" {
				nativeURL += "&pageToken=" + url.QueryEscape(pageToken)
			}
			batch, nextTok, sc, err := fetchModelsRawOnce(ctx, client, nativeURL, "x-goog-api-key", apiKey, apiKey)
			statusCode = sc
			lastErr = err
			if err != nil {
				break
			}
			googleAll = append(googleAll, batch...)
			if nextTok == "" {
				break
			}
			pageToken = nextTok
		}
		if lastErr == nil && len(googleAll) > 0 {
			return dedupAndSortModels(googleAll), nil
		}
		// Avoid waiting twice on network/timeout errors to the exact same host, or retrying auth failures.
		if statusCode == 0 {
			errMsg := lastErr.Error()
			if strings.TrimSpace(cfg.ProxyURL) == "" {
				errMsg += "；直连 Google API 失败，建议在设置中配置「AI 专属代理」（支持 http:// 或 socks5://）"
			}
			return nil, fmt.Errorf("%s", scrubAPIKey(errMsg, apiKey))
		}
		if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
			return nil, lastErr
		}
	}

	openAIURL := strings.TrimRight(baseURL, "/") + "/models"
	models, _, openAIStatus, openAIErr := fetchModelsRawOnce(ctx, client, openAIURL, "Authorization", "Bearer "+apiKey, apiKey)
	if openAIErr != nil && openAIStatus == http.StatusNotFound && !hasAPIVersionSuffix(baseURL) {
		// Forgiving fallback when user entered bare domain like https://api.openai.com without /v1.
		v1URL := strings.TrimRight(baseURL, "/") + "/v1/models"
		if v1Models, _, _, v1Err := fetchModelsRawOnce(ctx, client, v1URL, "Authorization", "Bearer "+apiKey, apiKey); v1Err == nil {
			return dedupAndSortModels(v1Models), nil
		}
	}
	if openAIErr != nil {
		errMsg := openAIErr.Error()
		if isGoogleGeminiHost(baseURL) && strings.TrimSpace(cfg.ProxyURL) == "" && !strings.Contains(errMsg, "HTTP ") {
			errMsg += "；直连 Google API 失败，建议在设置中配置「AI 专属代理」（支持 http:// 或 socks5://）"
		}
		return nil, fmt.Errorf("%s", scrubAPIKey(errMsg, apiKey))
	}
	return dedupAndSortModels(models), nil
}
