package xianyu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

type challengerRoundTripFunc func(*http.Request) (*http.Response, error)

func (f challengerRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func challengerJSONResp(status int, body any) *http.Response {
	b, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func makeChallengerJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8((x * 5) % 256), G: uint8((y * 7) % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestChallenger_AutoZombieRelist_ConcurrentTicksSerialized(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "zombie_conc.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if _, err := store.ConfigureSecrets(ctx, "test-secret-key-at-least-32-chars!!", true); err != nil {
		t.Fatalf("configure secrets: %v", err)
	}
	sealedCookie, err := store.SealCookie("_m_h5_tk=tok_zc; unb=776655")
	if err != nil {
		t.Fatalf("seal cookie: %v", err)
	}
	_ = store.SetSetting(ctx, "automation_enabled", "true")

	tmpDir := t.TempDir()
	imgDir := filepath.Join(tmpDir, "uploads")
	_ = os.MkdirAll(imgDir, 0o755)
	_ = os.WriteFile(filepath.Join(imgDir, "zc.jpg"), makeChallengerJPEG(t, 120, 120), 0o644)

	cst := time.FixedZone("CST", 8*3600)
	nowUTC := time.Date(2026, 12, 23, 14, 0, 0, 0, cst).UTC()
	age8dStr := db.FormatUTCTime(nowUTC.Add(-8 * 24 * time.Hour))

	res, err := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, seller_type, enabled, keepalive_status, created_at, updated_at)
		VALUES ('776655', 'ConcZombieShop', ?, 'personal', 1, 'ok', ?, ?)
	`, sealedCookie, age8dStr, age8dStr)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accID, _ := res.LastInsertId()

	_, err = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (
			account_id, item_id, title, description, price_cny, status, category_id,
			image_urls_json, exposure_count, view_count, want_count, oos_protected, relist_round, created_at, updated_at
		) VALUES (?, 'z-conc-0', '并发僵尸商品', '正规数字权益', 19.9, 'online', '50025461', '["/uploads/zc.jpg"]', 0, 0, 0, 0, 0, ?, ?)
	`, accID, age8dStr, age8dStr)
	if err != nil {
		t.Fatalf("insert zombie item: %v", err)
	}

	var pubCalls atomic.Int32
	gate := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	opts := AutoZombieRelistOptions{
		NowFn:      func() time.Time { return nowUTC },
		StaticRoot: tmpDir,
		MaxPerTick: 1,
		DailyCap:   1,
		PublishFn: func(ctx context.Context, cookie string, input PublishInput, opts *MTOPOptions) *PublishResult {
			time.Sleep(25 * time.Millisecond)
			n := pubCalls.Add(1)
			return &PublishResult{Success: true, ItemID: fmt.Sprintf("z-conc-r%d", n), EffectiveQuantity: 1}
		},
		UnshelveFn: func(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult {
			return &ItemMutationResult{Success: true}
		},
	}

	var reps [2]*AutoZombieRelistReport
	var errs [2]error
	for i := 0; i < 2; i++ {
		go func(idx int) {
			defer wg.Done()
			<-gate
			reps[idx], errs[idx] = RunAutoZombieRelistTick(ctx, store, opts)
		}(i)
	}
	close(gate)
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent tick %d err: %v", i, e)
		}
	}
	if pubCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 PublishFn call across concurrent RunAutoZombieRelistTick calls, got %d (reps=%+v, %+v)", pubCalls.Load(), reps[0], reps[1])
	}
}

func TestChallenger_MultimodalAICS_BudgetExhaustedSkipsPaidVisionAndWhisper(t *testing.T) {
	store := openAICSTestStore(t)
	ctx := context.Background()
	accID := seedTestSellerAccount(t, store, "seller_mm_budget", "预算防线店")
	nowUTC := db.NowUTC()

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"亲在的，当前有货哦～"}}]}`))
	}))
	defer mockLLM.Close()

	if err := SaveAICSConfig(ctx, store, AICSConfigPatch{
		AIEnabled:          boolPtr(true),
		AICSEnabled:        boolPtr(true),
		BaseURL:            strPtr(mockLLM.URL),
		APIKey:             strPtr("sk-budget-mm"),
		Model:              strPtr("gpt-4o-mini"),
		RateLimitPerMin:    intPtr(20),
		MaxDailyPerConv:    intPtr(1),
		MaxDailyGlobal:     intPtr(10),
		MaxConsecutiveAuto: intPtr(5),
	}); err != nil {
		t.Fatalf("SaveAICSConfig: %v", err)
	}

	// Turn 1 consumes the single daily per-conversation reply budget.
	out1 := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_budget",
		ConversationID: "conv_budget_mm",
		PeerID:         "buyer_bm",
		Direction:      "in",
		MsgType:        "text",
		Content:        "在吗有货吗",
		NowUTC:         nowUTC,
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "reply-1", nil
		},
	})
	if !out1.Replied {
		t.Fatalf("expected turn 1 to reply, got %+v", out1)
	}

	// Turn 2: buyer sends an image; daily_conv_limit is already exhausted,
	// so paid Vision MUST NOT be called!
	var visionCalls atomic.Int32
	imgOut := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_budget",
		ConversationID: "conv_budget_mm",
		PeerID:         "buyer_bm",
		Direction:      "in",
		MsgType:        "image",
		Content:        "[图片]",
		Payload:        map[string]any{"urls": []string{"https://img.alicdn.com/exhausted.jpg"}},
		NowUTC:         nowUTC.Add(2 * time.Minute),
		AnalyzeImageFn: func(ctx context.Context, aiCfg AIConfig, imageURL, hint string) (string, error) {
			visionCalls.Add(1)
			return "should not invoke paid Vision when daily budget exhausted", nil
		},
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "should-not-send", nil
		},
	})
	if imgOut.Replied {
		t.Fatalf("expected no reply when daily budget exhausted, got %+v", imgOut)
	}
	if visionCalls.Load() != 0 {
		t.Fatalf("paid Vision must NOT be called when daily conversation budget is exhausted, got %d calls", visionCalls.Load())
	}

	// Turn 3: buyer sends voice without ASR; paid Whisper MUST NOT be called when daily budget is exhausted!
	var whisperCalls atomic.Int32
	audOut := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_mm_budget",
		ConversationID: "conv_budget_mm",
		PeerID:         "buyer_bm",
		Direction:      "in",
		MsgType:        "audio",
		Content:        "[语音]",
		Payload:        map[string]any{"audio_url": "https://gw.alicdn.com/exhausted.amr"},
		NowUTC:         nowUTC.Add(3 * time.Minute),
		TranscribeAudioFn: func(ctx context.Context, st *db.Store, fallbackAI AIConfig, payload map[string]any) (string, error) {
			whisperCalls.Add(1)
			return "should not invoke paid Whisper when daily budget exhausted", nil
		},
		SendTextFn: func(ctx context.Context, accountID int64, conversationID, peerID, text string) (string, error) {
			return "should-not-send", nil
		},
	})
	if audOut.Replied {
		t.Fatalf("expected no reply when daily budget exhausted, got %+v", audOut)
	}
	if whisperCalls.Load() != 0 {
		t.Fatalf("paid Whisper must NOT be called when daily conversation budget is exhausted, got %d calls", whisperCalls.Load())
	}
}

func TestChallenger_MultimodalAICS_NilSendTextFnDoesNotConsumeBudget(t *testing.T) {
	store := openAICSTestStore(t)
	ctx := context.Background()
	accID := seedTestSellerAccount(t, store, "seller_nil_send", "空发送器店")
	nowUTC := db.NowUTC()

	if err := SaveAICSConfig(ctx, store, AICSConfigPatch{
		AIEnabled:       boolPtr(true),
		AICSEnabled:     boolPtr(true),
		RateLimitPerMin: intPtr(10),
		MaxDailyPerConv: intPtr(1),
		MaxDailyGlobal:  intPtr(1),
	}); err != nil {
		t.Fatalf("SaveAICSConfig: %v", err)
	}

	// SendTextFn is nil (alert-only mode) -> MUST NOT consume daily reply budget!
	out := ProcessIncomingAutoReply(ctx, store, IncomingAutoReplyRequest{
		AccountDBID:    accID,
		MyUID:          "seller_nil_send",
		ConversationID: "conv_nil_send",
		PeerID:         "buyer_ns",
		Direction:      "in",
		MsgType:        "text",
		Content:        "我要退款",
		NowUTC:         nowUTC,
		NotifyFn:       func(ctx context.Context, event, title, markdown string) {},
		SendTextFn:     nil,
	})
	if out.Replied || out.SkippedReason != "no_sender" {
		t.Fatalf("expected no_sender, got %+v", out)
	}
	rateLimitMu.Lock()
	used := dailyGlobalCount
	rateLimitMu.Unlock()
	if used != 0 {
		t.Fatalf("expected 0 daily budget consumed when SendTextFn==nil, got %d", used)
	}
}

func TestChallenger_SyncAccountItems_IncompleteSyncAndArchivedEdges(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	if _, err := store.ConfigureSecrets(ctx, "test-secret-key-at-least-32-chars!!", true); err != nil {
		t.Fatalf("configure secrets: %v", err)
	}
	sealedCookie, _ := store.SealCookie("_m_h5_tk=tok_sync; unb=334455")
	nowStr := db.FormatUTCTime(db.NowUTC())
	res, _ := store.DB.ExecContext(ctx, `
		INSERT INTO accounts (account_id, nickname, cookie, enabled, created_at, updated_at)
		VALUES ('334455', 'SyncEdgeShop', ?, 1, ?, ?)
	`, sealedCookie, nowStr, nowStr)
	accID, _ := res.LastInsertId()

	_, _ = store.DB.ExecContext(ctx, `
		INSERT INTO platform_items (account_id, item_id, title, price_cny, status, relist_round, created_at, updated_at)
		VALUES (?, 'arch-1', 'Archived 1', 10, 'archived', 2, ?, ?),
		       (?, 'online-missing', 'Online Missing', 20, 'online', 0, ?, ?)
	`, accID, nowStr, nowStr, accID, nowStr, nowStr)

	// Page 1 succeeds with nextPage=true, Page 2 fails -> Complete == false!
	// Neither arch-1 nor online-missing may be marked 'deleted'; arch-1 offline stays 'archived' with relist_round=2!
	page := 0
	client := &http.Client{
		Transport: challengerRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			page++
			if page == 1 {
				return challengerJSONResp(200, map[string]any{
					"ret": []string{"SUCCESS::调用成功"},
					"data": map[string]any{
						"nextPage": true,
						"itemList": []map[string]any{
							{"itemId": "arch-1", "title": "Archived 1", "price": "10.00", "itemStatus": -1},
						},
					},
				}), nil
			}
			return nil, errors.New("page 2 network timeout")
		}),
	}
	syncRes, err := SyncAccountItems(ctx, store, nil, accID, "all", 5, &MTOPOptions{HTTPClient: client})
	if err != nil {
		t.Fatalf("SyncAccountItems: %v", err)
	}
	if !syncRes.OK {
		t.Fatalf("expected partial page sync OK=true, got %+v", syncRes)
	}
	var stArch, stMiss string
	var rArch int
	_ = store.DB.QueryRowContext(ctx, `SELECT status, relist_round FROM platform_items WHERE item_id = 'arch-1'`).Scan(&stArch, &rArch)
	_ = store.DB.QueryRowContext(ctx, `SELECT status FROM platform_items WHERE item_id = 'online-missing'`).Scan(&stMiss)
	if stArch != "archived" || rArch != 2 {
		t.Fatalf("expected arch-1 preserved as archived round=2, got status=%q round=%d", stArch, rArch)
	}
	if stMiss != "online" {
		t.Fatalf("incomplete sync must NOT delete missing online item, got %q", stMiss)
	}
}
