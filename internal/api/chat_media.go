package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/xianyu"
)

const sttMissingConfigDetail = "可直接点击语音条播放收听；如需语音转文字，请在「系统设置」配置 AI 接口（支持 OpenAI Whisper / 硅基流动 SenseVoice 等兼容接口）"

func validateChatMediaURL(raw string) (*url.URL, error) {
	return xianyu.ValidateChatMediaURL(raw)
}

func validateChatMediaContentType(rawCT string, data []byte) (string, error) {
	return xianyu.ValidateChatMediaContentType(rawCT, data)
}

func setChatMediaSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Disposition", "inline")
}

func fetchChatMedia(ctx context.Context, target *url.URL) ([]byte, string, error) {
	return xianyu.FetchChatMedia(ctx, target)
}

func needsAudioTranscode(data []byte, rawPath, contentType string) bool {
	return xianyu.NeedsAudioTranscode(data, rawPath, contentType)
}

func transcodeToWAV16k(ctx context.Context, input []byte) ([]byte, error) {
	return xianyu.TranscodeToWAV16k(ctx, input)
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
	return xianyu.ExtractAudioURLFromPayload(payload)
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
		writeInternalError(w, r, "api", err)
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
		writeInternalError(w, r, "api", err)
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
	return xianyu.TranscribeAudioBytes(ctx, baseURL, apiKey, sttModel, chatModel, wavBytes, nil)
}
