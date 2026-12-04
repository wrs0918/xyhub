package xianyu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

func TestProp_VoicePayloadLosslessExtraction_IMPaasAndMTOP(t *testing.T) {
	rng := rand.New(rand.NewSource(20261205))
	containers := []string{"audio", "voice", "audioContent", "sound", "audioInfo", "media", ""}
	urlKeys := []string{"url", "audioUrl", "voiceUrl", "downloadUrl", "mediaUrl", "amrUrl", "ossUrl", "nested_media", "nested_slice"}
	schemes := []string{"https://", "http://", "//"}
	hosts := []string{"img.alicdn.com", "down.dingtalk.com", "static.dingtalk.com", "gw.alicdn.com", "voice.aliyuncs.com"}
	exts := []string{".amr", ".wav", ".3gp", ".m4a", ".mp3"}
	durKeys := []string{"duration", "audioDuration", "voiceDuration", "durationMs", "length"}
	asrKeys := []string{"", "recognition", "asrText", "transcript", "text"}

	myUID := "99001122"
	peerUID := "88001122"

	for i := 0; i < 250; i++ {
		scheme := schemes[rng.Intn(len(schemes))]
		host := hosts[rng.Intn(len(hosts))]
		ext := exts[rng.Intn(len(exts))]
		rawURL := fmt.Sprintf("%s%s/im/voice_%d_%d%s?auth=tok%d", scheme, host, i, rng.Intn(99999), ext, rng.Intn(999))
		wantURL := rawURL
		if strings.HasPrefix(wantURL, "//") {
			wantURL = "https:" + wantURL
		}

		durSec := 1 + rng.Intn(120)
		rawDur := durSec
		if rng.Intn(2) == 0 {
			rawDur = durSec * 1000 // milliseconds
		}
		durKey := durKeys[rng.Intn(len(durKeys))]

		asrKey := asrKeys[rng.Intn(len(asrKeys))]
		wantTranscript := ""
		if asrKey != "" {
			wantTranscript = fmt.Sprintf("买家语音内容 %d", i)
		}

		containerKey := containers[rng.Intn(len(containers))]
		urlKey := urlKeys[rng.Intn(len(urlKeys))]
		audioObj := map[string]any{
			durKey: rawDur,
		}
		if asrKey != "" {
			audioObj[asrKey] = wantTranscript
		}
		switch urlKey {
		case "nested_media":
			audioObj["media"] = map[string]any{"url": rawURL}
		case "nested_slice":
			audioObj["audios"] = []any{map[string]any{"url": rawURL}}
		default:
			audioObj[urlKey] = rawURL
		}

		innerContent := map[string]any{}
		if containerKey == "" {
			// Top-level audio fields directly on content
			for k, v := range audioObj {
				innerContent[k] = v
			}
			// Ensure top-level has explicit audio URL key or contentType=3
			if urlKey == "nested_media" || urlKey == "nested_slice" {
				innerContent["contentType"] = CTAudio
			} else {
				innerContent["contentType"] = CTAudio
			}
		} else {
			innerContent[containerKey] = audioObj
			switch rng.Intn(3) {
			case 0:
				innerContent["contentType"] = CTAudio
			case 1:
				innerContent["type"] = CTAudio
			default:
				// Leave contentType as 101/0; non-"media" audio containers must still be detected.
				if containerKey == "media" {
					innerContent["contentType"] = CTAudio
				} else {
					innerContent["contentType"] = 101
				}
			}
		}

		isMe := rng.Intn(2) == 0
		senderID := peerUID
		wantDir := "in"
		if isMe {
			senderID = myUID
			wantDir = "out"
		}

		// 1. Test IMPaas LWP (direct or 101 base64-wrapped)
		var lwpContent map[string]any
		if rng.Intn(2) == 0 && innerContent["contentType"] == CTAudio {
			lwpContent = innerContent
		} else {
			b, _ := json.Marshal(innerContent)
			lwpContent = map[string]any{
				"contentType": 101,
				"custom": map[string]any{
					"type": 3,
					"data": base64.StdEncoding.EncodeToString(b),
				},
			}
		}
		rawUM := map[string]any{
			"message": map[string]any{
				"messageId": fmt.Sprintf("im-voice-%d", i),
				"cid":       "conv-prop-1@goofish",
				"sender":    map[string]any{"uid": senderID + "@goofish"},
				"createAt":  int64(1760000000000 + i*1000),
				"content":   lwpContent,
				"extension": map[string]any{"reminderContent": "[语音]"},
			},
		}
		nm := NormalizeIMPaasMessage(rawUM, myUID)
		if nm == nil {
			t.Fatalf("iter %d: NormalizeIMPaasMessage returned nil", i)
		}
		if nm.Type != "audio" || nm.Direction != wantDir || nm.Content != "[语音]" {
			t.Fatalf("iter %d: IMPaas got type=%q dir=%q content=%q, want audio/%s/[语音]", i, nm.Type, nm.Direction, nm.Content, wantDir)
		}
		if gotURL := asString(nm.Payload["audio_url"]); gotURL != wantURL {
			t.Fatalf("iter %d: IMPaas audio_url=%q, want %q (container=%q urlKey=%q)", i, gotURL, wantURL, containerKey, urlKey)
		}
		if gotDur := asInt(nm.Payload["duration"]); gotDur != durSec {
			t.Fatalf("iter %d: IMPaas duration=%d, want %d", i, gotDur, durSec)
		}
		if wantTranscript != "" && asString(nm.Payload["transcript"]) != wantTranscript {
			t.Fatalf("iter %d: IMPaas transcript=%q, want %q", i, asString(nm.Payload["transcript"]), wantTranscript)
		}

		// 2. Test MTOP pc.message.sync NormalizeMessage
		mtopContent := map[string]any{}
		for k, v := range innerContent {
			mtopContent[k] = v
		}
		mtopContent["contentType"] = CTAudio
		rawMTOP := map[string]any{
			"messageUuid": fmt.Sprintf("mtop-voice-%d", i),
			"timeStamp":   int64(1760000000000 + i*1000),
			"content":     mtopContent,
			"senderInfo":  map[string]any{"userId": senderID},
			"sessionInfo": map[string]any{"sessionId": "conv-prop-1"},
		}
		mtopMsg := NormalizeMessage(rawMTOP, map[string]bool{myUID: true}, "seller", peerUID)
		if mtopMsg == nil {
			t.Fatalf("iter %d: NormalizeMessage returned nil", i)
		}
		if mtopMsg.Type != "audio" || mtopMsg.Direction != wantDir || asString(mtopMsg.Payload["audio_url"]) != wantURL {
			t.Fatalf("iter %d: MTOP mismatch: type=%q dir=%q url=%q want audio/%s/%q", i, mtopMsg.Type, mtopMsg.Direction, asString(mtopMsg.Payload["audio_url"]), wantDir, wantURL)
		}
	}
}

func TestProp_LiveWSVoiceAndImageAndTextExtraction(t *testing.T) {
	rng := rand.New(rand.NewSource(20261206))
	schemes := []string{"https://", "//"}
	hosts := []string{"img.alicdn.com", "down.dingtalk.com", "voice.aliyuncs.com"}

	for i := 0; i < 150; i++ {
		kind := i % 3 // 0=voice, 1=image, 2=text
		msgID := fmt.Sprintf("ws-msg-%d", i)
		ts := int64(1761000000000 + i*1000)

		var msg6 map[string]any
		var reminder string
		var wantType, wantURL, wantText string

		switch kind {
		case 0: // Voice: alternate direct LWP contentType=3 and custom 101 base64
			wantType = "audio"
			reminder = "[语音]"
			wantText = "[语音]"
			rawURL := fmt.Sprintf("%s%s/v/%d.amr", schemes[rng.Intn(len(schemes))], hosts[rng.Intn(len(hosts))], i)
			wantURL = normalizeMediaURL(rawURL)
			if rng.Intn(2) == 0 {
				// Direct LWP contentType=3 without payload3
				key := []string{"audio", "voice", "4"}[rng.Intn(3)]
				msg6 = map[string]any{
					"1": CTAudio,
					key: map[string]any{"url": rawURL, "duration": 6000},
				}
			} else {
				inner, _ := json.Marshal(map[string]any{
					"contentType": CTAudio,
					"audio":       map[string]any{"audioUrl": rawURL, "duration": 6},
				})
				msg6 = map[string]any{
					"1": 101,
					"3": map[string]any{"5": base64.StdEncoding.EncodeToString(inner)},
				}
			}
		case 1: // Image
			wantType = "image"
			reminder = "[图片]"
			wantText = "[图片]"
			rawURL := fmt.Sprintf("%simg.alicdn.com/p/%d.jpg", schemes[rng.Intn(len(schemes))], i)
			wantURL = normalizeMediaURL(rawURL)
			inner, _ := json.Marshal(map[string]any{
				"contentType": CTImage,
				"image":       map[string]any{"pics": []any{map[string]any{"url": rawURL, "width": 800, "height": 600}}},
			})
			msg6 = map[string]any{
				"1": 101,
				"3": map[string]any{"5": base64.StdEncoding.EncodeToString(inner)},
			}
		case 2: // Text
			wantType = "text"
			wantText = fmt.Sprintf("你好，请问有货吗 %d", i)
			reminder = wantText
			inner, _ := json.Marshal(map[string]any{
				"contentType": CTText,
				"text":        map[string]any{"text": wantText},
			})
			msg6 = map[string]any{
				"1": 101,
				"3": map[string]any{"5": base64.StdEncoding.EncodeToString(inner)},
			}
		}

		frame := map[string]any{
			"body": map[string]any{
				"syncPushPackage": map[string]any{
					"data": []any{
						map[string]any{
							"1": map[string]any{
								"2":  "conv-ws-prop@goofish",
								"3":  msgID,
								"5":  ts,
								"6":  msg6,
								"10": map[string]any{"senderUserId": "556677", "reminderContent": reminder, "reminderTitle": "测试买家"},
								"11": []any{"99001122@goofish"},
							},
						},
					},
				},
			},
		}

		ev := ExtractChatEvent(frame)
		if ev == nil {
			t.Fatalf("iter %d (kind=%d): ExtractChatEvent returned nil", i, kind)
		}
		if ev.MsgType != wantType {
			t.Fatalf("iter %d (kind=%d): MsgType=%q, want %q", i, kind, ev.MsgType, wantType)
		}
		if ev.Content != wantText {
			t.Fatalf("iter %d (kind=%d): Content=%q, want %q", i, kind, ev.Content, wantText)
		}
		if ev.ExternalID != msgID {
			t.Fatalf("iter %d: ExternalID=%q, want %q", i, ev.ExternalID, msgID)
		}
		if wantType == "audio" && asString(ev.Payload["audio_url"]) != wantURL {
			t.Fatalf("iter %d: audio_url=%q, want %q", i, asString(ev.Payload["audio_url"]), wantURL)
		}
		if wantType == "image" {
			gotURLs, _ := ev.Payload["urls"].([]string)
			if len(gotURLs) == 0 || gotURLs[0] != wantURL {
				t.Fatalf("iter %d: image urls=%v, want [%q]", i, gotURLs, wantURL)
			}
		}
	}
}

func TestProp_UpsertAndDedup_MediaPreservationAndZeroDuplicates(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "seller-1", "unb=99001122; _m_h5_tk=abc_1")
	rng := rand.New(rand.NewSource(20261207))
	weakTypes := []string{"tip", "text", "unknown", "card"}
	baseTime := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	for i := 0; i < 60; i++ {
		convID := fmt.Sprintf("conv-dedup-%d", i)
		msgTime := baseTime.Add(time.Duration(i*60) * time.Second)
		audioURL := fmt.Sprintf("https://down.dingtalk.com/voice/msg_%d.amr", i)
		transcript := fmt.Sprintf("语音转写 %d", i)

		placeholder := NormalizedMessage{
			ExternalID: fmt.Sprintf("lwp-%s-buyer-%d", convID, msgTime.UnixMilli()),
			SessionID:  convID,
			SenderID:   "buyer-1",
			Direction:  "in",
			Type:       weakTypes[rng.Intn(len(weakTypes))],
			Content:    "[语音]",
			Payload:    map[string]any{"transcript": transcript},
			CreatedAt:  &msgTime,
		}
		fullTime := msgTime.Add(time.Duration(rng.Intn(4)) * time.Second)
		fullVoice := NormalizedMessage{
			ExternalID: fmt.Sprintf("srv-voice-%d", i),
			SessionID:  convID,
			SenderID:   "buyer-1",
			Direction:  "in",
			Type:       "audio",
			Content:    "[语音]",
			Payload: map[string]any{
				"audio_url": audioURL,
				"urls":      []string{audioURL},
				"duration":  7,
			},
			CreatedAt: &fullTime,
		}

		// Alternate arrival order: live placeholder first vs sync full voice first
		if i%2 == 0 {
			if _, err := UpsertChatMessage(ctx, store, accID, placeholder, "live"); err != nil {
				t.Fatalf("iter %d: upsert placeholder: %v", i, err)
			}
			if _, err := UpsertChatMessage(ctx, store, accID, fullVoice, "sync"); err != nil {
				t.Fatalf("iter %d: upsert fullVoice: %v", i, err)
			}
		} else {
			if _, err := UpsertChatMessage(ctx, store, accID, fullVoice, "sync"); err != nil {
				t.Fatalf("iter %d: upsert fullVoice: %v", i, err)
			}
			if _, err := UpsertChatMessage(ctx, store, accID, placeholder, "live"); err != nil {
				t.Fatalf("iter %d: upsert placeholder: %v", i, err)
			}
		}

		// Second distinct voice message 2 seconds later with a DIFFERENT audio_url must NOT be collapsed.
		secondTime := fullTime.Add(2 * time.Second)
		secondURL := fmt.Sprintf("https://down.dingtalk.com/voice/msg_%d_second.amr", i)
		secondVoice := NormalizedMessage{
			ExternalID: fmt.Sprintf("srv-voice-%d-b", i),
			SessionID:  convID,
			SenderID:   "buyer-1",
			Direction:  "in",
			Type:       "audio",
			Content:    "[语音]",
			Payload: map[string]any{
				"audio_url": secondURL,
				"urls":      []string{secondURL},
				"duration":  4,
			},
			CreatedAt: &secondTime,
		}
		if _, err := UpsertChatMessage(ctx, store, accID, secondVoice, "live"); err != nil {
			t.Fatalf("iter %d: upsert secondVoice: %v", i, err)
		}

		DeduplicateChatMessages(ctx, store, accID)

		rows, err := store.DB.QueryContext(ctx, `
			SELECT msg_type, direction, payload_json
			FROM messages
			WHERE account_id = ? AND conversation_id = ?
			ORDER BY id ASC
		`, accID, convID)
		if err != nil {
			t.Fatalf("iter %d: query: %v", i, err)
		}
		type gotRow struct {
			msgType, dir, payload string
		}
		var got []gotRow
		for rows.Next() {
			var r gotRow
			if err := rows.Scan(&r.msgType, &r.dir, &r.payload); err == nil {
				got = append(got, r)
			}
		}
		_ = rows.Close()

		if len(got) != 2 {
			t.Fatalf("iter %d: expected exactly 2 distinct voice rows (no dup, no false collapse), got %d: %+v", i, len(got), got)
		}
		if got[0].msgType != "audio" || got[0].dir != "in" {
			t.Fatalf("iter %d: first row not upgraded to audio/in: %+v", i, got[0])
		}
		if !strings.Contains(got[0].payload, audioURL) || !strings.Contains(got[0].payload, transcript) {
			t.Fatalf("iter %d: first row lost audio_url or transcript: %s", i, got[0].payload)
		}
		if got[1].msgType != "audio" || !strings.Contains(got[1].payload, secondURL) {
			t.Fatalf("iter %d: second distinct voice row corrupted: %+v", i, got[1])
		}
	}

	// Verify RepairPollutedChatData heals previously misclassified voice rows with audio_url.
	_, err := store.DB.ExecContext(ctx, `
		INSERT INTO messages (account_id, external_id, conversation_id, sender_id, buyer_name, item_id, direction, content, handled, created_at, msg_type, source, payload_json, sender_nick, platform_version)
		VALUES (?, 'polluted-voice-1', 'conv-repair', 'buyer-9', '买家9', '', 'system', '[语音]', 1, '2026-12-05 12:00:00', 'text', 'live', '{"audio_url":"https://img.alicdn.com/v/repaired.amr","duration":5}', '买家9', 0)
	`, accID)
	if err != nil {
		t.Fatalf("insert polluted row: %v", err)
	}
	RepairPollutedChatData(ctx, store, accID, "seller-1", "我的店铺")

	var repairedType, repairedDir string
	if err := store.DB.QueryRowContext(ctx, `SELECT msg_type, direction FROM messages WHERE account_id = ? AND external_id = 'polluted-voice-1'`, accID).Scan(&repairedType, &repairedDir); err != nil {
		t.Fatalf("query repaired row: %v", err)
	}
	if repairedType != "audio" || repairedDir != "in" {
		t.Fatalf("expected repaired audio/in, got %q/%q", repairedType, repairedDir)
	}
}
