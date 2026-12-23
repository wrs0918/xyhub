package xianyu

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
)

const (
	chatMediaMaxBytes         = 32 * 1024 * 1024
	visionMediaMaxBytes       = 8 * 1024 * 1024
	chatMediaFetchTimeout     = 20 * time.Second
	chatMediaTranscodeTimeout = 10 * time.Second
)

// ChatMediaAllowedDomains lists official Goofish / Alibaba / DingTalk CDN domains
// permitted for SSRF-guarded chat media fetching.
var ChatMediaAllowedDomains = [...]string{
	"alicdn.com",
	"alicdn.net",
	"goofish.com",
	"dingtalk.com",
	"tbcdn.cn",
	"taobaocdn.com",
	"taobao.com",
	"alibaba.com",
	"aliyuncs.com",
	"mmcdn.cn",
	"mmstat.com",
}

// ValidateChatMediaURL validates and upgrades a chat media URL to HTTPS, rejecting raw IPs
// and domains outside ChatMediaAllowedDomains.
func ValidateChatMediaURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("缺少媒体链接")
	}
	if strings.HasPrefix(s, "//") {
		s = "https:" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, errors.New("无效的媒体链接")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("仅支持 http/https 媒体链接")
	}
	if scheme == "http" {
		u.Scheme = "https"
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return nil, errors.New("媒体链接缺少主机名")
	}
	if ip := net.ParseIP(host); ip != nil {
		return nil, errors.New("不允许直接访问 IP 地址")
	}
	allowed := false
	for _, dom := range ChatMediaAllowedDomains {
		if host == dom || strings.HasSuffix(host, "."+dom) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, fmt.Errorf("不允许代理该域名的媒体资源: %s", host)
	}
	return u, nil
}

var sharedChatMediaHTTPClient = &http.Client{
	Timeout:   chatMediaFetchTimeout,
	Transport: security.NewSafeTransport(chatMediaFetchTimeout, false),
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("重定向次数过多")
		}
		if _, err := ValidateChatMediaURL(req.URL.String()); err != nil {
			return err
		}
		req.Header.Set("Referer", "https://www.goofish.com/")
		req.Header.Set("User-Agent", DefaultUserAgent)
		return nil
	},
}

// FetchChatMedia downloads chat media from a validated URL using an SSRF-safe HTTP transport
// with a 32MB limit and redirect domain re-validation.
func FetchChatMedia(ctx context.Context, target *url.URL) ([]byte, string, error) {
	if target == nil {
		return nil, "", errors.New("缺少媒体目标地址")
	}
	if _, err := ValidateChatMediaURL(target.String()); err != nil {
		return nil, "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, chatMediaFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Referer", "https://www.goofish.com/")
	req.Header.Set("User-Agent", DefaultUserAgent)

	resp, err := sharedChatMediaHTTPClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("拉取媒体失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("上游媒体返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, chatMediaMaxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("读取媒体内容失败: %w", err)
	}
	if len(data) > chatMediaMaxBytes {
		return nil, "", errors.New("媒体文件超过 32MB 限制")
	}
	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	return data, ct, nil
}

// ValidateChatMediaContentType verifies the fetched payload is a safe image, audio, or video stream
// and rejects active HTML/XML/SVG content.
func ValidateChatMediaContentType(rawCT string, data []byte) (string, error) {
	mediaType := ""
	if trimmed := strings.TrimSpace(rawCT); trimmed != "" {
		if parsed, _, err := mime.ParseMediaType(trimmed); err == nil {
			mediaType = strings.ToLower(strings.TrimSpace(parsed))
		}
	}
	sniffed := ""
	if len(data) > 0 {
		if parsed, _, err := mime.ParseMediaType(http.DetectContentType(data)); err == nil {
			sniffed = strings.ToLower(strings.TrimSpace(parsed))
		}
	}
	if mediaType == "" || mediaType == "application/octet-stream" {
		mediaType = sniffed
	}
	if sniffed == "text/html" || sniffed == "text/xml" || sniffed == "application/xhtml+xml" || strings.Contains(sniffed, "svg") {
		return "", fmt.Errorf("不支持代理的媒体内容类型: %s", sniffed)
	}
	if isAllowedChatMediaType(mediaType) {
		return mediaType, nil
	}
	if mediaType == "" {
		return "", errors.New("无法识别上游媒体内容类型")
	}
	return "", fmt.Errorf("不支持代理的媒体内容类型: %s", mediaType)
}

func isAllowedChatMediaType(mediaType string) bool {
	if mediaType == "" || strings.Contains(mediaType, "svg") {
		return false
	}
	return strings.HasPrefix(mediaType, "image/") ||
		strings.HasPrefix(mediaType, "audio/") ||
		strings.HasPrefix(mediaType, "video/")
}

// NeedsAudioTranscode reports whether raw audio bytes/metadata require ffmpeg conversion to WAV.
func NeedsAudioTranscode(data []byte, rawPath, contentType string) bool {
	if bytes.HasPrefix(data, []byte("#!AMR")) {
		return true
	}
	lowerPath := strings.ToLower(strings.TrimSpace(rawPath))
	for _, ext := range []string{".amr", ".3gp", ".3gpp", ".spx"} {
		if strings.HasSuffix(lowerPath, ext) {
			return true
		}
	}
	lowerCT := strings.ToLower(strings.TrimSpace(contentType))
	return strings.HasPrefix(lowerCT, "audio/amr") || strings.HasPrefix(lowerCT, "audio/3gpp")
}

func isWAVBytes(data []byte) bool {
	return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))
}

// TranscodeToWAV16k transcodes audio input to 16kHz mono PCM WAV via ffmpeg.
func TranscodeToWAV16k(ctx context.Context, input []byte) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, chatMediaTranscodeTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		tctx,
		"ffmpeg",
		"-nostdin",
		"-hide_banner",
		"-loglevel", "error",
		"-i", "pipe:0",
		"-f", "wav",
		"-acodec", "pcm_s16le",
		"-ar", "16000",
		"-ac", "1",
		"pipe:1",
	)
	cmd.Stdin = bytes.NewReader(input)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(errBuf.String())
		if errMsg != "" {
			return nil, fmt.Errorf("ffmpeg 转码失败: %s", errMsg)
		}
		return nil, fmt.Errorf("ffmpeg 转码失败: %w", err)
	}
	if outBuf.Len() == 0 {
		return nil, errors.New("ffmpeg 转码输出为空")
	}
	return outBuf.Bytes(), nil
}

// ExtractAudioURLFromPayload extracts the primary audio URL from a message payload map.
func ExtractAudioURLFromPayload(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if u, ok := payload["audio_url"].(string); ok && strings.TrimSpace(u) != "" {
		return strings.TrimSpace(u)
	}
	switch urls := payload["urls"].(type) {
	case []string:
		for _, s := range urls {
			if strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	case []any:
		for _, item := range urls {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// ExtractImageURLsFromPayload extracts all image URLs from a message payload map.
func ExtractImageURLsFromPayload(payload map[string]any) []string {
	if payload == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	switch urls := payload["urls"].(type) {
	case []string:
		for _, s := range urls {
			add(s)
		}
	case []any:
		for _, item := range urls {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	}
	for _, k := range []string{"url", "image_url", "pic_url"} {
		if s, ok := payload[k].(string); ok {
			add(s)
		}
	}
	return out
}

// ExtractVideoInfoFromPayload extracts the video URL and optional snapshot thumbnail URL from payload.
func ExtractVideoInfoFromPayload(payload map[string]any) (videoURL, snapshotURL string) {
	if payload == nil {
		return "", ""
	}
	switch urls := payload["urls"].(type) {
	case []string:
		for _, s := range urls {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				videoURL = trimmed
				break
			}
		}
	case []any:
		for _, item := range urls {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				videoURL = strings.TrimSpace(s)
				break
			}
		}
	}
	if videoURL == "" {
		for _, k := range []string{"video_url", "url"} {
			if s, ok := payload[k].(string); ok && strings.TrimSpace(s) != "" {
				videoURL = strings.TrimSpace(s)
				break
			}
		}
	}
	for _, k := range []string{"snapshot", "snapshot_url", "cover"} {
		if s, ok := payload[k].(string); ok && strings.TrimSpace(s) != "" {
			snapshotURL = strings.TrimSpace(s)
			break
		}
	}
	return videoURL, snapshotURL
}

// TranscribeAudioBytes invokes an OpenAI-compatible /audio/transcriptions endpoint (with fallback
// to /chat/completions input_audio on HTTP 400/404/405).
func TranscribeAudioBytes(ctx context.Context, baseURL, apiKey, sttModel, chatModel string, wavBytes []byte, httpClient *http.Client) (string, error) {
	cleanKey := strings.TrimSpace(apiKey)
	if cleanKey == "" {
		return "", errors.New("未配置语音转文字 API Key")
	}
	cleanBase := strings.TrimRight(NormalizeAIBaseURL(baseURL), "/")
	if cleanBase == "" {
		cleanBase = "https://api.openai.com/v1"
	}
	if len(wavBytes) == 0 {
		return "", errors.New("语音内容为空")
	}
	model := strings.TrimSpace(sttModel)
	if model == "" {
		if strings.Contains(strings.ToLower(cleanBase), "siliconflow") {
			model = "FunAudioLLM/SenseVoiceSmall"
		} else {
			model = "whisper-1"
		}
	}
	fallbackChatModel := strings.TrimSpace(chatModel)
	if fallbackChatModel == "" {
		fallbackChatModel = firstNonEmpty(model, "gpt-4o-mini-audio-preview")
	}

	client := httpClient
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "voice.wav")
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(wavBytes); err != nil {
		return "", err
	}
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("language", "zh")
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cleanBase+"/audio/transcriptions", &body)
	if err != nil {
		return "", fmt.Errorf("语音转文字请求构建失败: %s", scrubAPIKey(err.Error(), cleanKey))
	}
	req.Header.Set("Authorization", "Bearer "+cleanKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("语音转文字请求失败: %s", scrubAPIKey(err.Error(), cleanKey))
	}
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	_ = resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var parsed struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(respBytes, &parsed) == nil && strings.TrimSpace(parsed.Text) != "" {
			return strings.TrimSpace(parsed.Text), nil
		}
		plain := strings.TrimSpace(string(respBytes))
		if plain != "" {
			return plain, nil
		}
		return "", errors.New("语音转文字返回空结果")
	}

	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return callSTTChatCompletionsFallback(ctx, client, cleanBase, cleanKey, fallbackChatModel, wavBytes)
	}

	if detail := parseAIErrorMessage(respBytes, cleanKey); detail != "" {
		return "", fmt.Errorf("语音转文字接口返回 HTTP %d: %s", resp.StatusCode, detail)
	}
	return "", fmt.Errorf("语音转文字接口返回 HTTP %d: %s", resp.StatusCode, truncateRunes(scrubAPIKey(strings.TrimSpace(string(respBytes)), cleanKey), 300))
}

func callSTTChatCompletionsFallback(ctx context.Context, client *http.Client, baseURL, apiKey, model string, wavBytes []byte) (string, error) {
	payload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type": "text",
						"text": "请将这段语音准确转写为中文文字，只输出转写内容本身，不要添加任何解释。",
					},
					{
						"type": "input_audio",
						"input_audio": map[string]any{
							"data":   base64.StdEncoding.EncodeToString(wavBytes),
							"format": "wav",
						},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("语音转文字降级请求构建失败: %s", scrubAPIKey(err.Error(), apiKey))
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("语音转文字降级请求失败: %s", scrubAPIKey(err.Error(), apiKey))
	}
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	_ = resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if detail := parseAIErrorMessage(respBytes, apiKey); detail != "" {
			return "", fmt.Errorf("语音转文字降级接口返回 HTTP %d: %s", resp.StatusCode, detail)
		}
		return "", fmt.Errorf("语音转文字降级接口返回 HTTP %d: %s", resp.StatusCode, truncateRunes(scrubAPIKey(strings.TrimSpace(string(respBytes)), apiKey), 300))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", errors.New("语音转文字降级接口解析失败")
	}
	text := extractChatMessageText(parsed.Choices[0].Message.Content)
	if text == "" {
		return "", errors.New("语音转文字降级接口返回空结果")
	}
	return text, nil
}

// TranscribeChatAudio resolves STT settings, fetches the buyer voice message with SSRF checks,
// transcodes AMR/non-WAV audio to 16kHz WAV when required, and transcribes it via Whisper/SenseVoice.
func TranscribeChatAudio(ctx context.Context, store *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error) {
	audioURL := ExtractAudioURLFromPayload(payload)
	if audioURL == "" {
		return "", errors.New("该消息没有可用的语音地址")
	}
	target, err := ValidateChatMediaURL(audioURL)
	if err != nil {
		return "", err
	}

	aicsCfg := LoadAICSConfig(ctx, store, fallbackAI)
	apiKey := firstNonEmpty(os.Getenv("STT_API_KEY"), aicsCfg.APIKey)
	if apiKey == "" {
		return "", errors.New("未配置语音转文字 API Key")
	}
	baseURL := strings.TrimRight(firstNonEmpty(os.Getenv("STT_BASE_URL"), aicsCfg.BaseURL, "https://api.openai.com/v1"), "/")
	sttModel := strings.TrimSpace(os.Getenv("STT_MODEL"))
	chatModel := firstNonEmpty(sttModel, aicsCfg.Model, "gpt-4o-mini-audio-preview")
	if sttModel == "" {
		if strings.Contains(strings.ToLower(baseURL), "siliconflow") {
			sttModel = "FunAudioLLM/SenseVoiceSmall"
		} else {
			sttModel = "whisper-1"
		}
	}

	rawAudio, ct, err := FetchChatMedia(ctx, target)
	if err != nil {
		return "", err
	}
	if _, ctErr := ValidateChatMediaContentType(ct, rawAudio); ctErr != nil && !NeedsAudioTranscode(rawAudio, target.Path, ct) {
		return "", ctErr
	}

	audioBytes := rawAudio
	if !isWAVBytes(rawAudio) {
		if NeedsAudioTranscode(rawAudio, target.Path, ct) {
			wavBytes, tErr := TranscodeToWAV16k(ctx, rawAudio)
			if tErr != nil {
				return "", tErr
			}
			audioBytes = wavBytes
		} else if wavBytes, tErr := TranscodeToWAV16k(ctx, rawAudio); tErr == nil {
			audioBytes = wavBytes
		}
	}

	httpClient := fallbackAI.HTTPClient
	if httpClient == nil && strings.TrimSpace(aicsCfg.ProxyURL) != "" {
		var cliErr error
		httpClient, cliErr = buildAIHTTPClient(aicsCfg.ProxyURL, 45*time.Second)
		if cliErr != nil {
			return "", cliErr
		}
	}

	return TranscribeAudioBytes(ctx, baseURL, apiKey, sttModel, chatModel, audioBytes, httpClient)
}

// AnalyzeImageWithVision downloads a buyer-sent chat image safely (SSRF-guarded, <= 8MB, image/*),
// base64-encodes it, and requests an objective 1-2 sentence Chinese summary via Vision-capable LLM.
func AnalyzeImageWithVision(ctx context.Context, aiCfg AIConfig, imageURL string, captionHint string, httpClient *http.Client) (string, error) {
	baseURL := NormalizeAIBaseURL(aiCfg.BaseURL)
	apiKey := strings.TrimSpace(aiCfg.APIKey)
	model := strings.TrimSpace(aiCfg.Model)
	if baseURL == "" || apiKey == "" || model == "" {
		return "", errors.New("未配置 Vision AI 模型接口")
	}
	target, err := ValidateChatMediaURL(imageURL)
	if err != nil {
		return "", err
	}
	imgBytes, rawCT, err := FetchChatMedia(ctx, target)
	if err != nil {
		return "", err
	}
	return analyzeImageBytesWithVision(ctx, aiCfg, imgBytes, rawCT, captionHint, httpClient)
}

func analyzeImageBytesWithVision(ctx context.Context, aiCfg AIConfig, imgBytes []byte, rawCT string, captionHint string, httpClient *http.Client) (string, error) {
	baseURL := NormalizeAIBaseURL(aiCfg.BaseURL)
	apiKey := strings.TrimSpace(aiCfg.APIKey)
	model := strings.TrimSpace(aiCfg.Model)
	if baseURL == "" || apiKey == "" || model == "" {
		return "", errors.New("未配置 Vision AI 模型接口")
	}
	if len(imgBytes) == 0 {
		return "", errors.New("图片内容为空")
	}
	if len(imgBytes) > visionMediaMaxBytes {
		return "", errors.New("图片超过 8MB 限制")
	}
	safeCT, err := ValidateChatMediaContentType(rawCT, imgBytes)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(safeCT, "image/") {
		return "", fmt.Errorf("非图片内容类型: %s", safeCT)
	}

	dataURI := "data:" + safeCT + ";base64," + base64.StdEncoding.EncodeToString(imgBytes)
	promptText := "请用1-2句简明中文描述买家发的图片核心内容（如报错提示、付款截图、商品咨询或售后异常），只陈述客观可见信息，不要编造。"
	if hint := strings.TrimSpace(captionHint); hint != "" && !isMediaPlaceholder(hint) {
		promptText += " 附带文本提示：" + truncateRunes(hint, 120)
	}

	payload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": promptText},
					{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
				},
			},
		},
	}
	effectiveMaxTokens := 240
	if isThinkingHeavyModel(model) && effectiveMaxTokens < 1024 {
		effectiveMaxTokens = 1024
	}
	if isOpenAIReasoningModel(model) {
		payload["max_completion_tokens"] = effectiveMaxTokens
	} else {
		payload["temperature"] = 0.2
		payload["max_tokens"] = effectiveMaxTokens
	}

	reqBody, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	client := httpClient
	if client == nil {
		client = aiCfg.HTTPClient
	}
	if client == nil {
		var cliErr error
		client, cliErr = buildAIHTTPClient(aiCfg.ProxyURL, 45*time.Second)
		if cliErr != nil {
			return "", cliErr
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("Vision 请求构建失败: %s", scrubAPIKey(err.Error(), apiKey))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		errMsg := scrubAPIKey(err.Error(), apiKey)
		hint := ""
		if strings.Contains(strings.ToLower(baseURL), "googleapis.com") && strings.TrimSpace(aiCfg.ProxyURL) == "" {
			hint = "；直连 Google API 失败，建议在设置中配置「AI 专属代理」"
		}
		return "", fmt.Errorf("Vision 请求失败: %s%s", errMsg, hint)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return "", fmt.Errorf("读取 Vision 响应失败: %s", scrubAPIKey(err.Error(), apiKey))
	}
	if resp.StatusCode != http.StatusOK {
		if detail := parseAIErrorMessage(raw, apiKey); detail != "" {
			return "", fmt.Errorf("Vision 调用失败（HTTP %d）: %s", resp.StatusCode, detail)
		}
		return "", fmt.Errorf("Vision 调用失败（HTTP %d）", resp.StatusCode)
	}

	var envelope struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || len(envelope.Choices) == 0 {
		return "", errors.New("Vision 未返回有效响应")
	}
	desc := extractChatMessageText(envelope.Choices[0].Message.Content)
	if desc == "" {
		return "", errors.New("Vision 返回空描述")
	}
	return truncateRunes(desc, 500), nil
}
