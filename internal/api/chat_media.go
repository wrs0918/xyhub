package api

import (
	"bytes"
	"context"
	"database/sql"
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

	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const (
	chatMediaMaxBytes        = 32 * 1024 * 1024
	chatMediaFetchTimeout    = 20 * time.Second
	chatMediaTranscodeTimeout = 10 * time.Second
	sttMissingConfigDetail   = "可直接点击语音条播放收听；如需语音转文字，请在「系统设置」配置 AI 接口（支持 OpenAI Whisper / 硅基流动 SenseVoice 等兼容接口）"
)

var chatMediaAllowedDomains = []string{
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

func validateChatMediaURL(raw string) (*url.URL, error) {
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
	for _, dom := range chatMediaAllowedDomains {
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
		if _, err := validateChatMediaURL(req.URL.String()); err != nil {
			return err
		}
		req.Header.Set("Referer", "https://www.goofish.com/")
		req.Header.Set("User-Agent", xianyu.DefaultUserAgent)
		return nil
	},
}

func validateChatMediaContentType(rawCT string, data []byte) (string, error) {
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
	// Defense-in-depth: reject active document payloads even if upstream lies about Content-Type.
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

func setChatMediaSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Disposition", "inline")
}

func fetchChatMedia(ctx context.Context, target *url.URL) ([]byte, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, chatMediaFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Referer", "https://www.goofish.com/")
	req.Header.Set("User-Agent", xianyu.DefaultUserAgent)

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

func needsAudioTranscode(data []byte, rawPath, contentType string) bool {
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

func transcodeToWAV16k(ctx context.Context, input []byte) ([]byte, error) {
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

func (s *Server) handleChatMediaProxy(w http.ResponseWriter, r *http.Request) {
	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	target, err := validateChatMediaURL(rawURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	data, contentType, err := fetchChatMedia(r.Context(), target)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}

	if needsAudioTranscode(data, target.Path, contentType) {
		wavBytes, tErr := transcodeToWAV16k(r.Context(), data)
		if tErr != nil {
			writeError(w, http.StatusBadGateway, tErr.Error())
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		setChatMediaSecurityHeaders(w)
		w.Header().Set("Content-Type", "audio/wav")
		http.ServeContent(w, r, "voice.wav", time.Time{}, bytes.NewReader(wavBytes))
		return
	}

	safeCT, ctErr := validateChatMediaContentType(contentType, data)
	if ctErr != nil {
		writeError(w, http.StatusUnsupportedMediaType, ctErr.Error())
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	setChatMediaSecurityHeaders(w)
	w.Header().Set("Content-Type", safeCT)
	http.ServeContent(w, r, "media", time.Time{}, bytes.NewReader(data))
}

func extractAudioURLFromPayload(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if u, ok := payload["audio_url"].(string); ok && strings.TrimSpace(u) != "" {
		return strings.TrimSpace(u)
	}
	if urls, ok := payload["urls"].([]any); ok {
		for _, item := range urls {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (s *Server) handleTranscribeChatMessage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	msgID, err := parsePathInt64(r, "id")
	if err != nil || msgID <= 0 {
		writeError(w, http.StatusBadRequest, "无效的消息 ID")
		return
	}

	var reqBody struct {
		Force bool `json:"force"`
	}
	_ = decodeJSON(r, &reqBody)
	force := reqBody.Force || strings.TrimSpace(r.URL.Query().Get("force")) == "1" || strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("force")), "true")

	var msgType, payloadJSON string
	err = s.Store.DB.QueryRowContext(ctx, `SELECT COALESCE(msg_type, ''), COALESCE(payload_json, '{}') FROM messages WHERE id = ?`, msgID).Scan(&msgType, &payloadJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "消息不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	payload := parsePayloadJSON(payloadJSON)
	if !force {
		if existing, ok := payload["transcript"].(string); ok && strings.TrimSpace(existing) != "" {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"transcript": strings.TrimSpace(existing),
				"cached":     true,
			})
			return
		}
	}

	audioURL := extractAudioURLFromPayload(payload)
	if audioURL == "" {
		writeError(w, http.StatusBadRequest, "该消息没有可用的语音地址")
		return
	}
	target, err := validateChatMediaURL(audioURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	eff, err := s.loadEffectiveSettings(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	apiKey := firstNonEmptyString(os.Getenv("STT_API_KEY"), eff.AIAPIKey)
	if apiKey == "" {
		writeError(w, http.StatusBadRequest, sttMissingConfigDetail)
		return
	}
	baseURL := strings.TrimRight(firstNonEmptyString(os.Getenv("STT_BASE_URL"), eff.AIBaseURL, "https://api.openai.com/v1"), "/")
	sttModel := strings.TrimSpace(os.Getenv("STT_MODEL"))
	chatModel := firstNonEmptyString(sttModel, eff.AIModel, "gpt-4o-mini-audio-preview")
	if sttModel == "" {
		if strings.Contains(strings.ToLower(baseURL), "siliconflow") {
			sttModel = "FunAudioLLM/SenseVoiceSmall"
		} else {
			sttModel = "whisper-1"
		}
	}

	rawAudio, _, err := fetchChatMedia(ctx, target)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	wavBytes, err := transcodeToWAV16k(ctx, rawAudio)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}

	transcript, err := callSTTAPI(ctx, baseURL, apiKey, sttModel, chatModel, wavBytes)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}

	payload["transcript"] = transcript
	updatedBytes, _ := json.Marshal(payload)
	_, _ = s.Store.DB.ExecContext(ctx, `UPDATE messages SET payload_json = ? WHERE id = ?`, string(updatedBytes), msgID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"transcript": transcript,
		"cached":     false,
	})
}

func callSTTAPI(ctx context.Context, baseURL, apiKey, sttModel, chatModel string, wavBytes []byte) (string, error) {
	httpClient := &http.Client{Timeout: 45 * time.Second}

	// Primary: OpenAI-compatible POST {baseURL}/audio/transcriptions
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "voice.wav")
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(wavBytes); err != nil {
		return "", err
	}
	_ = mw.WriteField("model", sttModel)
	_ = mw.WriteField("language", "zh")
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/audio/transcriptions", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("语音转文字请求失败: %w", err)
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

	// Fallback on 400/404/405: POST {baseURL}/chat/completions with input_audio base64 WAV.
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return callSTTChatCompletionsFallback(ctx, httpClient, baseURL, apiKey, chatModel, wavBytes)
	}

	return "", fmt.Errorf("语音转文字接口返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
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
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("语音转文字降级请求失败: %w", err)
	}
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	_ = resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("语音转文字降级接口返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", errors.New("语音转文字降级接口解析失败")
	}
	text := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if text == "" {
		return "", errors.New("语音转文字降级接口返回空结果")
	}
	return text, nil
}
