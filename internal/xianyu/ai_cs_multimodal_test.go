package xianyu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestMultimodalHelpers_SSRFAndPayloadExtraction(t *testing.T) {
	// Valid allowlisted domains & protocol-relative HTTPS upgrade.
	for _, raw := range []string{
		"https://img.alicdn.com/bao/uploaded/i1/test.jpg",
		"http://gw.alicdn.com/voice/123.amr",
		"//im.goofish.com/media/clip.mp4",
	} {
		u, err := ValidateChatMediaURL(raw)
		if err != nil {
			t.Fatalf("expected valid URL %q, got err: %v", raw, err)
		}
		if u.Scheme != "https" {
			t.Fatalf("expected HTTPS upgrade for %q, got %q", raw, u.Scheme)
		}
	}

	// Reject raw IPs, private hosts, untrusted domains, and non-HTTP schemes.
	for _, bad := range []string{
		"",
		"http://127.0.0.1/test.jpg",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]/test.jpg",
		"https://evil.example.com/payload.png",
		"https://alicdn.com.evil.com/payload.png",
		"file:///etc/passwd",
		"ftp://img.alicdn.com/a.jpg",
	} {
		if _, err := ValidateChatMediaURL(bad); err == nil {
			t.Fatalf("expected SSRF/validation rejection for %q", bad)
		}
	}

	// Content-Type & sniffing defense-in-depth.
	if _, err := ValidateChatMediaContentType("image/png", []byte("<html><script>alert(1)</script></html>")); err == nil {
		t.Fatalf("expected HTML payload to be rejected even with image/png header")
	}
	if _, err := ValidateChatMediaContentType("image/svg+xml", []byte("<svg></svg>")); err == nil {
		t.Fatalf("expected SVG payload to be rejected")
	}
	pngSig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if ct, err := ValidateChatMediaContentType("application/octet-stream", pngSig); err != nil || ct != "image/png" {
		t.Fatalf("expected image/png from sniffed octet-stream, got ct=%q err=%v", ct, err)
	}

	// Audio transcode detection.
	if !NeedsAudioTranscode([]byte("#!AMR\n1234"), "/v.bin", "application/octet-stream") {
		t.Fatalf("expected AMR magic header to trigger transcode")
	}
	if !NeedsAudioTranscode([]byte("abc"), "/voice/msg.amr", "audio/mpeg") {
		t.Fatalf("expected .amr path to trigger transcode")
	}
	if NeedsAudioTranscode([]byte("RIFF\x00\x00\x00\x00WAVEfmt "), "/voice/msg.wav", "audio/wav") {
		t.Fatalf("expected WAV not to require AMR transcode")
	}

	// Payload extraction helpers.
	if got := ExtractAudioURLFromPayload(map[string]any{"audio_url": " https://gw.alicdn.com/a.amr "}); got != "https://gw.alicdn.com/a.amr" {
		t.Fatalf("ExtractAudioURLFromPayload audio_url = %q", got)
	}
	if got := ExtractAudioURLFromPayload(map[string]any{"urls": []any{"https://gw.alicdn.com/b.amr"}}); got != "https://gw.alicdn.com/b.amr" {
		t.Fatalf("ExtractAudioURLFromPayload urls = %q", got)
	}
	imgs := ExtractImageURLsFromPayload(map[string]any{
		"urls": []any{"https://img.alicdn.com/1.jpg", "https://img.alicdn.com/1.jpg", "https://img.alicdn.com/2.jpg"},
	})
	if len(imgs) != 2 || imgs[0] != "https://img.alicdn.com/1.jpg" || imgs[1] != "https://img.alicdn.com/2.jpg" {
		t.Fatalf("ExtractImageURLsFromPayload = %v", imgs)
	}
	vURL, snapURL := ExtractVideoInfoFromPayload(map[string]any{
		"urls":     []string{"https://cloud.video.taobao.com/v1.mp4"},
		"snapshot": "https://img.alicdn.com/snap.jpg",
	})
	if vURL != "https://cloud.video.taobao.com/v1.mp4" || snapURL != "https://img.alicdn.com/snap.jpg" {
		t.Fatalf("ExtractVideoInfoFromPayload = (%q, %q)", vURL, snapURL)
	}
}

func TestTranscribeAudioBytes_WhisperAndFallback(t *testing.T) {
	ctx := context.Background()
	wavData := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")

	// 1. Primary /audio/transcriptions endpoint.
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-stt-primary-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"请问什么时候发货"}`))
	}))
	defer primarySrv.Close()

	txt, err := TranscribeAudioBytes(ctx, primarySrv.URL+"/v1", "sk-stt-primary-123", "whisper-1", "", wavData, primarySrv.Client())
	if err != nil || txt != "请问什么时候发货" {
		t.Fatalf("primary STT failed: txt=%q err=%v", txt, err)
	}

	// 2. 404 on /audio/transcriptions falls back to /chat/completions with input_audio.
	var fallbackSawAudio atomic.Bool
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/audio/transcriptions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			if strings.Contains(string(raw), "input_audio") {
				fallbackSawAudio.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"支持苹果电脑吗"}}]}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer fallbackSrv.Close()

	txt2, err2 := TranscribeAudioBytes(ctx, fallbackSrv.URL+"/v1", "sk-stt-fb-456", "", "gpt-4o-mini-audio-preview", wavData, fallbackSrv.Client())
	if err2 != nil || txt2 != "支持苹果电脑吗" || !fallbackSawAudio.Load() {
		t.Fatalf("fallback STT failed: txt=%q sawAudio=%v err=%v", txt2, fallbackSawAudio.Load(), err2)
	}

	// 3. Error scrubs API key.
	secretKey := "sk-super-secret-stt-key-999"
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid key ` + secretKey + `"}}`))
	}))
	defer errSrv.Close()
	_, err3 := TranscribeAudioBytes(ctx, errSrv.URL+"/v1", secretKey, "whisper-1", "", wavData, errSrv.Client())
	if err3 == nil || strings.Contains(err3.Error(), secretKey) {
		t.Fatalf("expected scrubbed error, got %v", err3)
	}
}

func TestAnalyzeImageWithVision_SSRFAndMultimodalRequest(t *testing.T) {
	ctx := context.Background()
	secretKey := "sk-vision-secret-777"

	// Reject non-allowlisted / local URL before making any HTTP call.
	if _, err := AnalyzeImageWithVision(ctx, AIConfig{
		BaseURL: "https://api.openai.com/v1",
		APIKey:  secretKey,
		Model:   "gpt-4o-mini",
	}, "http://127.0.0.1/secret.png", "", nil); err == nil {
		t.Fatalf("expected SSRF rejection for private IP image URL")
	}

	var sawDataURI atomic.Bool
	visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "data:image/png;base64,") {
			sawDataURI.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"买家发了一张客户端报错截图，提示激活码已过期。"}}]}`))
	}))
	defer visionSrv.Close()

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 1, 0, 0, 0, 1}
	desc, err := analyzeImageBytesWithVision(ctx, AIConfig{
		BaseURL: visionSrv.URL + "/v1",
		APIKey:  secretKey,
		Model:   "gpt-4o-mini",
	}, pngBytes, "image/png", "", visionSrv.Client())
	if err != nil {
		t.Fatalf("analyzeImageBytesWithVision failed: %v", err)
	}
	if !sawDataURI.Load() || !strings.Contains(desc, "激活码已过期") {
		t.Fatalf("unexpected vision result: sawDataURI=%v desc=%q", sawDataURI.Load(), desc)
	}

	// Enforce 8MB limit.
	oversize := make([]byte, visionMediaMaxBytes+1)
	copy(oversize, pngBytes)
	if _, err := analyzeImageBytesWithVision(ctx, AIConfig{
		BaseURL: visionSrv.URL + "/v1",
		APIKey:  secretKey,
		Model:   "gpt-4o-mini",
	}, oversize, "image/png", "", visionSrv.Client()); err == nil {
		t.Fatalf("expected 8MB size limit error")
	}
}

func TestMultimodalPipeline_VoiceWhisperTranscribeAndFallback(t *testing.T) {
	store := openAICSTestStore(t)
	ctx := context.Background()
	accID := seedTestSellerAccount(t, store, "seller_mm_voice", "语音客服店")
	nowUTC := db.NowUTC()
	nowStr := db.FormatUTCTime(nowUTC)

	var llmCalls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"亲支持 Mac M 系列电脑，拍下后按说明即可使用哦～"}}]}`))
	}))
	defer mockLLM.Close()

	if err := SaveAICSConfig(ctx, store, AICSConfigPatch{
		AIEnabled:       boolPtr(true),
		AICSEnabled:     boolPtr(true),
		BaseURL:         strPtr(mockLLM.URL),
		APIKey:          strPtr("sk-mm-voice-key"),
		Model:           strPtr("gpt-4o-mini"),
		RateLimitPerMin: intPtr(10),
	}); err != nil {
		t.Fatalf("SaveAICSConfig: %v", err)
	}

	// Seed incoming audio message lacking inline transcript.
	res, err := store.DB.Exec(`
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, direction, content, msg_type, source, payload_json, created_at)
		VALUES (?, 'voice-ext-1', 'conv_voice_1', 'buyer_v1', 'in', '[语音]', 'audio', 'live', '{"audio_url":"https://gw.alicdn.com/voice1.amr"}', ?)
	`, accID, nowStr)
	if err != nil {
		t.Fatalf("insert audio message: %v", err)
	}
	msgDBID, _ := res.LastInsertId()

	var sent []string
	out := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MessageDBID:    msgDBID,
		MyUID:          "seller_mm_voice",
		ConversationID: "conv_voice_1",
		PeerID:         "buyer_v1",
		BuyerNick:      "语音买家",
		Direction:      "in",
		MsgType:        "audio",
		Content:        "[语音]",
		Payload:        map[string]any{"audio_url": "https://gw.alicdn.com/voice1.amr"},
		NowUTC:         nowUTC,
		TranscribeAudioFn: func(ctx context.Context, st *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error) {
			return "请问Mac电脑能用吗？", nil
		},
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			sent = append(sent, text)
			return "voice-reply-1", nil
		},
	})
	if !out.Replied || out.Source != "ai_cs" || llmCalls.Load() != 1 || len(sent) != 1 {
		t.Fatalf("expected Whisper -> AI CS reply, got out=%+v llm=%d sent=%v", out, llmCalls.Load(), sent)
	}

	// Verify transcript was written back into messages.payload_json.
	var storedPayload string
	if err := store.Reader().QueryRow(`SELECT payload_json FROM messages WHERE id = ?`, msgDBID).Scan(&storedPayload); err != nil {
		t.Fatalf("query updated payload_json: %v", err)
	}
	if !strings.Contains(storedPayload, "请问Mac电脑能用吗") {
		t.Fatalf("expected transcript persisted to payload_json, got %s", storedPayload)
	}

	// Whisper failure triggers buyer_voice_alert + safe holding reply.
	alertCh := make(chan string, 2)
	failOut := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_voice",
		ConversationID: "conv_voice_fail",
		PeerID:         "buyer_v2",
		BuyerNick:      "语音失败买家",
		Direction:      "in",
		MsgType:        "audio",
		Content:        "[语音]",
		Payload:        map[string]any{"audio_url": "https://gw.alicdn.com/voice2.amr"},
		NowUTC:         nowUTC.Add(5 * time.Second),
		TranscribeAudioFn: func(ctx context.Context, st *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error) {
			return "", errors.New("stt error")
		},
		NotifyFn: func(ctx context.Context, event, title, markdown string) {
			alertCh <- event + "|" + title
		},
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "voice-holding-1", nil
		},
	})
	if !failOut.Replied || !strings.Contains(failOut.ReplyText, "语音消息") {
		t.Fatalf("expected safe holding reply on Whisper failure, got %+v", failOut)
	}
	select {
	case ev := <-alertCh:
		if !strings.HasPrefix(ev, "buyer_voice_alert|") {
			t.Fatalf("unexpected alert %q", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for buyer_voice_alert")
	}
}

func TestMultimodalPipeline_ImageVideoAndPauseGuards(t *testing.T) {
	store := openAICSTestStore(t)
	ctx := context.Background()
	accID := seedTestSellerAccount(t, store, "seller_mm_img", "图文客服店")
	nowUTC := db.NowUTC()

	var llmCalls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"亲按照截图里的提示重新输入激活码就可以激活哦～"}}]}`))
	}))
	defer mockLLM.Close()

	// 1. Vision unconfigured (APIKey empty) -> structured seller alert + safe holding reply (no Vision call!).
	if err := SaveAICSConfig(ctx, store, AICSConfigPatch{
		AIEnabled:       boolPtr(true),
		AICSEnabled:     boolPtr(true),
		ClearAPIKey:     true,
		RateLimitPerMin: intPtr(20),
	}); err != nil {
		t.Fatalf("SaveAICSConfig: %v", err)
	}

	var visionCalled atomic.Int32
	var alertMu sync.Mutex
	var alerts []string
	alertDone := make(chan struct{}, 10)
	notifyFn := func(ctx context.Context, event, title, markdown string) {
		alertMu.Lock()
		alerts = append(alerts, event+":"+title)
		alertMu.Unlock()
		alertDone <- struct{}{}
	}

	imgNoVision := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_img",
		ConversationID: "conv_img_novision",
		PeerID:         "buyer_i1",
		BuyerNick:      "图片买家1",
		Direction:      "in",
		MsgType:        "image",
		Content:        "[图片]",
		Payload:        map[string]any{"urls": []string{"https://img.alicdn.com/err1.jpg"}},
		NowUTC:         nowUTC,
		AnalyzeImageFn: func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error) {
			visionCalled.Add(1)
			return "should not run", nil
		},
		NotifyFn: notifyFn,
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "img-hold-1", nil
		},
	})
	if !imgNoVision.Replied || !strings.Contains(imgNoVision.ReplyText, "已收到您发送的图片") {
		t.Fatalf("expected safe holding reply when Vision unconfigured, got %+v", imgNoVision)
	}
	if visionCalled.Load() != 0 {
		t.Fatalf("Vision should NOT be called when AI config is incomplete, got %d", visionCalled.Load())
	}
	select {
	case <-alertDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for buyer_media_alert on image")
	}

	// 2. Configure AI -> Vision detects refund dispute screenshot -> pauses conversation + alerts + safe refund reply!
	if err := SaveAICSConfig(ctx, store, AICSConfigPatch{
		AIEnabled:   boolPtr(true),
		AICSEnabled: boolPtr(true),
		BaseURL:     strPtr(mockLLM.URL),
		APIKey:      strPtr("sk-vision-live-123"),
		Model:       strPtr("gpt-4o-mini"),
	}); err != nil {
		t.Fatalf("SaveAICSConfig live: %v", err)
	}

	imgRefund := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_img",
		ConversationID: "conv_img_refund",
		PeerID:         "buyer_i2",
		BuyerNick:      "退款截图买家",
		Direction:      "in",
		MsgType:        "image",
		Content:        "[图片]",
		Payload:        map[string]any{"urls": []string{"https://img.alicdn.com/refund.jpg"}},
		NowUTC:         nowUTC,
		AnalyzeImageFn: func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error) {
			visionCalled.Add(1)
			return "买家发了一张闲鱼订单申请退款的维权截图", nil
		},
		NotifyFn: notifyFn,
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "img-refund-1", nil
		},
	})
	if !imgRefund.Replied || imgRefund.Intent != IntentRefundDispute {
		t.Fatalf("expected refund_dispute escalation from Vision description, got %+v", imgRefund)
	}
	if paused, _ := IsConversationAIPaused(ctx, store, accID, "conv_img_refund", nowUTC); !paused {
		t.Fatalf("expected conv_img_refund to be paused after Vision detected refund screenshot")
	}
	select {
	case <-alertDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for buyer_dispute_alert")
	}

	// 3. Upfront pause check: paused conversation MUST NOT invoke Whisper or Vision!
	var whisperCalled atomic.Int32
	pausedImg := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_img",
		ConversationID: "conv_img_refund",
		PeerID:         "buyer_i2",
		Direction:      "in",
		MsgType:        "image",
		Content:        "[图片]",
		Payload:        map[string]any{"urls": []string{"https://img.alicdn.com/followup.jpg"}},
		NowUTC:         nowUTC.Add(1 * time.Minute),
		AnalyzeImageFn: func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error) {
			visionCalled.Add(1)
			return "should not be called while paused", nil
		},
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "should-not-send", nil
		},
	})
	if pausedImg.Replied || pausedImg.SkippedReason != "human_takeover_paused" {
		t.Fatalf("expected paused image to skip cleanly, got %+v", pausedImg)
	}
	pausedVoice := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_img",
		ConversationID: "conv_img_refund",
		PeerID:         "buyer_i2",
		Direction:      "in",
		MsgType:        "audio",
		Content:        "[语音]",
		Payload:        map[string]any{"audio_url": "https://gw.alicdn.com/paused.amr"},
		NowUTC:         nowUTC.Add(2 * time.Minute),
		TranscribeAudioFn: func(ctx context.Context, st *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error) {
			whisperCalled.Add(1)
			return "should not run", nil
		},
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "should-not-send", nil
		},
	})
	if pausedVoice.Replied || pausedVoice.SkippedReason != "human_takeover_paused" {
		t.Fatalf("expected paused voice to skip cleanly, got %+v", pausedVoice)
	}
	if whisperCalled.Load() != 0 || visionCalled.Load() != 1 {
		t.Fatalf("paused messages must NOT invoke Whisper/Vision; got whisper=%d vision=%d", whisperCalled.Load(), visionCalled.Load())
	}

	// 4. Video message with snapshot triggers Vision + seller alert + AI CS reply.
	vidOut := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_img",
		ConversationID: "conv_vid_1",
		PeerID:         "buyer_v3",
		BuyerNick:      "视频买家",
		Direction:      "in",
		MsgType:        "video",
		Content:        "[视频]",
		Payload: map[string]any{
			"urls":     []string{"https://cloud.video.taobao.com/clip.mp4"},
			"snapshot": "https://img.alicdn.com/clip_snap.jpg",
		},
		NowUTC: nowUTC,
		AnalyzeImageFn: func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error) {
			visionCalled.Add(1)
			return "画面显示用户在激活码输入框输入时报错", nil
		},
		NotifyFn: notifyFn,
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "vid-reply-1", nil
		},
	})
	if !vidOut.Replied || vidOut.Source != "ai_cs" || llmCalls.Load() != 1 {
		t.Fatalf("expected video snapshot Vision -> AI CS reply, got %+v llm=%d", vidOut, llmCalls.Load())
	}
	select {
	case <-alertDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for buyer_media_alert on video")
	}

	// 5. Legacy invariant: SendTextFn == nil && NotifyFn == nil -> no external API calls, no budget touched!
	ResetAutoReplyRateLimit()
	for _, msg := range []IncomingAutoReplyRequest{
		{Direction: "in", MsgType: "image", Content: "[图片]", Payload: map[string]any{"urls": []string{"https://img.alicdn.com/x.jpg"}}},
		{Direction: "in", MsgType: "video", Content: "[视频]", Payload: map[string]any{"urls": []string{"https://cloud.video.taobao.com/x.mp4"}}},
		{Direction: "in", MsgType: "audio", Content: "[语音]", Payload: map[string]any{"audio_url": "https://gw.alicdn.com/x.amr"}},
	} {
		msg.AccountDBID = accID
		msg.MyUID = "seller_mm_img"
		msg.ConversationID = "conv_nil_fns"
		msg.PeerID = "buyer_nil"
		msg.NowUTC = nowUTC
		msg.AnalyzeImageFn = func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error) {
			t.Fatalf("AnalyzeImageFn must not be called when SendTextFn==nil && NotifyFn==nil")
			return "", nil
		}
		msg.TranscribeAudioFn = func(ctx context.Context, st *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error) {
			t.Fatalf("TranscribeAudioFn must not be called when SendTextFn==nil && NotifyFn==nil")
			return "", nil
		}
		out := ProcessIncomingAutoReply(ctx, store, msg)
		if out.Replied {
			t.Fatalf("expected Replied=false when SendTextFn==nil && NotifyFn==nil, got %+v", out)
		}
	}
	rateLimitMu.Lock()
	if dailyGlobalCount != 0 {
		rateLimitMu.Unlock()
		t.Fatalf("expected 0 budget consumed when SendTextFn==nil && NotifyFn==nil, got %d", dailyGlobalCount)
	}
	rateLimitMu.Unlock()
}
