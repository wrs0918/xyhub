package xianyu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func startMockLWPServer(t *testing.T, onRPC func(lwp string, frame map[string]any) map[string]any) (*httptest.Server, *httptest.Server, func(frame map[string]any)) {
	t.Helper()

	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::ok"},
			"data": map[string]any{"accessToken": "mock_lwp_token"},
		})
	}))
	t.Cleanup(mtopSrv.Close)

	var connMu sync.Mutex
	var activeConn *websocket.Conn

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		connMu.Lock()
		activeConn = conn
		connMu.Unlock()
		defer func() {
			connMu.Lock()
			if activeConn == conn {
				activeConn = nil
			}
			connMu.Unlock()
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		}()

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			lwp := asString(msg["lwp"])
			mid := mapStr(asMap(msg["headers"]), "mid")
			if lwp == "" || lwp == "/!" {
				continue
			}
			resp := onRPC(lwp, msg)
			if resp == nil {
				resp = map[string]any{"code": 200, "headers": map[string]any{"mid": mid}, "body": map[string]any{}}
			} else {
				if _, ok := resp["headers"]; !ok {
					resp["headers"] = map[string]any{"mid": mid}
				} else if hm := asMap(resp["headers"]); hm != nil && mapStr(hm, "mid") == "" {
					hm["mid"] = mid
				}
			}
			raw, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
		}
	}))
	t.Cleanup(wsSrv.Close)

	pushFn := func(frame map[string]any) {
		connMu.Lock()
		c := activeConn
		connMu.Unlock()
		if c == nil {
			return
		}
		raw, _ := json.Marshal(frame)
		_ = c.Write(context.Background(), websocket.MessageText, raw)
	}

	return mtopSrv, wsSrv, pushFn
}

func TestXianyuLive_LWPRPCs_AckDiff_And_TooLong(t *testing.T) {
	var (
		mu             sync.Mutex
		seenLWPs       []string
		createReqBody  map[string]any
		sendFailNext   atomic.Bool
		ackDiffCount   atomic.Int32
		tooLongCalled  atomic.Int32
	)

	mtopSrv, wsSrv, pushFrame := startMockLWPServer(t, func(lwp string, frame map[string]any) map[string]any {
		mu.Lock()
		seenLWPs = append(seenLWPs, lwp)
		mu.Unlock()

		switch lwp {
		case "/reg":
			return map[string]any{"code": 200}
		case "/r/SyncStatus/getState":
			return map[string]any{
				"code": 200,
				"body": map[string]any{"pts": 1001, "seq": 55},
			}
		case "/r/SyncStatus/ackDiff":
			ackDiffCount.Add(1)
			return map[string]any{"code": 200, "body": map[string]any{"ok": true}}
		case "/r/Conversation/listNewestPagination":
			return map[string]any{
				"code": 200,
				"body": map[string]any{
					"userConvs": []any{
						map[string]any{
							"singleChatUserConversation": map[string]any{
								"singleChatConversation": map[string]any{
									"cid":        "50001@goofish",
									"pairFirst":  "10001@goofish",
									"pairSecond": "20002@goofish",
									"bizType":    "1",
								},
							},
						},
					},
					"hasMore":    true,
					"nextCursor": int64(1700000000000),
				},
			}
		case "/r/MessageManager/listUserMessages":
			return map[string]any{
				"code": 200,
				"body": map[string]any{
					"userMessageModels": []any{
						map[string]any{
							"message": map[string]any{
								"messageId": "m-1",
								"cid":       "50001@goofish",
							},
						},
					},
					"hasMore":    false,
					"nextCursor": int64(0),
				},
			}
		case "/r/SingleChatConversation/create":
			if body := asSlice(frame["body"]); len(body) > 0 {
				mu.Lock()
				createReqBody = asMap(body[0])
				mu.Unlock()
			}
			return map[string]any{
				"code": 200,
				"body": map[string]any{
					"singleChatConversation": map[string]any{
						"cid": "998877@goofish",
					},
				},
			}
		case "/r/MessageSend/sendByReceiverScope":
			if sendFailNext.Load() {
				return map[string]any{"code": 400, "reason": "bad_request"}
			}
			return map[string]any{"code": 200, "body": map[string]any{"messageId": "sent-1"}}
		default:
			return map[string]any{"code": 200}
		}
	})

	live, err := NewXianyuLive("20000", "unb=20000; _m_h5_tk=tok_1")
	if err != nil {
		t.Fatalf("NewXianyuLive: %v", err)
	}
	live.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	live.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	readyCh := make(chan struct{})
	live.OnStatusChange = func(_ context.Context, connected bool, _ string) {
		if connected {
			select {
			case <-readyCh:
			default:
				close(readyCh)
			}
		}
	}
	tooLongCh := make(chan struct{}, 1)
	live.OnSyncTooLong = func(_ context.Context) {
		tooLongCalled.Add(1)
		select {
		case tooLongCh <- struct{}{}:
		default:
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- live.Run(ctx) }()

	select {
	case <-readyCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for XianyuLive to connect")
	}

	// Wait for initial SyncStatus/ackDiff after /reg
	deadline := time.Now().Add(3 * time.Second)
	for ackDiffCount.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if ackDiffCount.Load() < 1 {
		t.Fatalf("expected SyncStatus/ackDiff after /reg, got %d", ackDiffCount.Load())
	}

	// Test ListConversationsPagination
	convs, nextC, hasMore, err := live.ListConversationsPagination(ctx, 0, 0)
	if err != nil || len(convs) != 1 || nextC != 1700000000000 || !hasMore {
		t.Fatalf("ListConversationsPagination unexpected: len=%d next=%d hasMore=%v err=%v", len(convs), nextC, hasMore, err)
	}

	// Test ListUserMessages
	msgs, _, _, err := live.ListUserMessages(ctx, "50001", 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ListUserMessages unexpected: len=%d err=%v", len(msgs), err)
	}

	// Test CreateSingleConversation numerical ascending sort (myID=20000, peerID=9000 -> pairFirst=9000@goofish, pairSecond=20000@goofish)
	cid, err := live.CreateSingleConversation(ctx, "9000@goofish", "item-1", "ord-1")
	if err != nil || cid != "998877" {
		t.Fatalf("CreateSingleConversation = (%q, %v), want 998877", cid, err)
	}
	mu.Lock()
	if mapStr(createReqBody, "pairFirst") != "9000@goofish" || mapStr(createReqBody, "pairSecond") != "20000@goofish" {
		t.Fatalf("CreateSingleConversation pair order wrong: %+v", createReqBody)
	}
	mu.Unlock()

	// Test SendText with empty conversationID auto-creates single conversation
	if err := live.SendText(ctx, "", "9000", "hello buyer"); err != nil {
		t.Fatalf("SendText auto-create failed: %v", err)
	}

	// Test SendText returns error on non-200 LWP response
	sendFailNext.Store(true)
	if err := live.SendText(ctx, "998877", "9000", "will fail"); err == nil {
		t.Fatalf("expected SendText to fail on code=400")
	}
	sendFailNext.Store(false)

	// Test TOO_LONG push (/s/sync with syncExtraType.type == 1) triggers ackDiff + OnSyncTooLong
	pushFrame(map[string]any{
		"lwp":     "/s/sync",
		"headers": map[string]any{"mid": "srv-push-1"},
		"body": map[string]any{
			"syncExtraType": map[string]any{"type": 1},
		},
	})
	select {
	case <-tooLongCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for OnSyncTooLong callback")
	}
	if ackDiffCount.Load() < 2 || tooLongCalled.Load() != 1 {
		t.Fatalf("expected ackDiff>=2 and tooLong=1, got ackDiff=%d tooLong=%d", ackDiffCount.Load(), tooLongCalled.Load())
	}

	live.Stop()
	<-runDone
}

func TestConnectionManager_WithClientEphemeral(t *testing.T) {
	store := openTestStore(t)
	accID := insertTestAccount(t, store, "30001", "unb=30001; _m_h5_tk=abc_1")

	mtopSrv, wsSrv, _ := startMockLWPServer(t, func(lwp string, frame map[string]any) map[string]any {
		if lwp == "/r/SingleChatConversation/create" {
			return map[string]any{
				"code": 200,
				"body": map[string]any{"cid": "777666@goofish"},
			}
		}
		return map[string]any{"code": 200, "body": map[string]any{}}
	})

	mgr := NewConnectionManager(store, nil, nil)
	mgr.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	mgr.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	cid, err := mgr.CreateSingleConversation(context.Background(), accID, "40002", "item-x", "ord-x")
	if err != nil || cid != "777666" {
		t.Fatalf("CreateSingleConversation via ephemeral WithClient = (%q, %v), want 777666", cid, err)
	}
}

func TestXianyuLive_DialHeaders_RateLimitRetry_And_SendTextRejection(t *testing.T) {
	origBackoff := lwpRateLimitBackoff
	lwpRateLimitBackoff = 10 * time.Millisecond
	t.Cleanup(func() { lwpRateLimitBackoff = origBackoff })

	var (
		seenOrigin string
		seenUA     string
		hdrMu      sync.Mutex
		listCalls  atomic.Int32
		sendMode   atomic.Int32 // 1=map reject, 2=slice reject, 3=ok
	)

	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::ok"},
			"data": map[string]any{"accessToken": "mock_lwp_token"},
		})
	}))
	t.Cleanup(mtopSrv.Close)

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdrMu.Lock()
		seenOrigin = r.Header.Get("Origin")
		seenUA = r.Header.Get("User-Agent")
		hdrMu.Unlock()

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			lwp := asString(msg["lwp"])
			mid := mapStr(asMap(msg["headers"]), "mid")
			if lwp == "" || lwp == "/!" {
				continue
			}
			var resp map[string]any
			switch lwp {
			case "/reg":
				resp = map[string]any{"code": 200}
			case "/r/Conversation/listNewestPagination":
				n := listCalls.Add(1)
				if n <= 2 {
					resp = map[string]any{
						"code": 200,
						"body": map[string]any{"code": "400600001", "reason": "rate limit"},
					}
				} else {
					resp = map[string]any{
						"code": 200,
						"body": map[string]any{
							"userConvs":  []any{map[string]any{"singleChatUserConversation": map[string]any{"cid": "ok@goofish"}}},
							"hasMore":    false,
							"nextCursor": int64(0),
						},
					}
				}
			case "/r/MessageSend/sendByReceiverScope":
				switch sendMode.Load() {
				case 1:
					resp = map[string]any{
						"code": 200,
						"body": map[string]any{"code": "CSI_FORBID", "reason": "CSI_FORBID||安全拦截"},
					}
				case 2:
					resp = map[string]any{
						"code": 200,
						"body": []any{map[string]any{"reason": "安全拦截"}},
					}
				default:
					resp = map[string]any{
						"code": 200,
						"body": map[string]any{"messageId": "m-ok"},
					}
				}
			default:
				resp = map[string]any{"code": 200, "body": map[string]any{}}
			}
			resp["headers"] = map[string]any{"mid": mid}
			raw, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
		}
	}))
	t.Cleanup(wsSrv.Close)

	live, err := NewXianyuLive("10001", "unb=10001; _m_h5_tk=tok_1")
	if err != nil {
		t.Fatalf("NewXianyuLive: %v", err)
	}
	live.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	live.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	readyCh := make(chan struct{})
	live.OnStatusChange = func(_ context.Context, connected bool, _ string) {
		if connected {
			select {
			case <-readyCh:
			default:
				close(readyCh)
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- live.Run(ctx) }()

	select {
	case <-readyCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for XianyuLive")
	}

	// 1. Verify Origin & User-Agent dial headers
	hdrMu.Lock()
	gotOrigin, gotUA := seenOrigin, seenUA
	hdrMu.Unlock()
	if gotOrigin != "https://www.goofish.com" || gotUA != LWPUserAgent {
		t.Fatalf("unexpected WS dial headers: Origin=%q UA=%q", gotOrigin, gotUA)
	}

	// 2. Verify ListConversationsPagination retries 400600001 and succeeds on 3rd attempt
	convs, _, _, err := live.ListConversationsPagination(ctx, 0, 30)
	if err != nil || len(convs) != 1 || listCalls.Load() != 3 {
		t.Fatalf("ListConversationsPagination retry = (len=%d, calls=%d, err=%v), want (1, 3, nil)", len(convs), listCalls.Load(), err)
	}

	// 3. Verify SendText rejects body error (map form)
	sendMode.Store(1)
	if err := live.SendText(ctx, "50001", "20002", "blocked"); err == nil || !strings.Contains(err.Error(), "CSI_FORBID") {
		t.Fatalf("expected CSI_FORBID rejection error, got %v", err)
	}

	// 4. Verify SendText rejects body error (slice form)
	sendMode.Store(2)
	if err := live.SendText(ctx, "50001", "20002", "blocked2"); err == nil || !strings.Contains(err.Error(), "安全拦截") {
		t.Fatalf("expected slice rejection error, got %v", err)
	}

	// 5. Verify normal SendText succeeds
	sendMode.Store(3)
	if err := live.SendText(ctx, "50001", "20002", "hello"); err != nil {
		t.Fatalf("expected normal SendText to succeed, got %v", err)
	}

	live.Stop()
	<-runDone
}

func TestXianyuLive_OnMessageCallsCallLWP_NoDeadlockUnder50ms(t *testing.T) {
	var sentCount atomic.Int32
	mtopSrv, wsSrv, pushFrame := startMockLWPServer(t, func(lwp string, frame map[string]any) map[string]any {
		switch lwp {
		case "/reg":
			return map[string]any{"code": 200}
		case "/r/MessageSend/sendByReceiverScope":
			n := sentCount.Add(1)
			return map[string]any{
				"code": 200,
				"body": map[string]any{"messageId": "auto-msg-" + asString(n)},
			}
		default:
			return map[string]any{"code": 200, "body": map[string]any{}}
		}
	})

	live, err := NewXianyuLive("10001", "unb=10001; _m_h5_tk=tok_1")
	if err != nil {
		t.Fatalf("NewXianyuLive: %v", err)
	}
	live.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	live.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}

	readyCh := make(chan struct{})
	live.OnStatusChange = func(_ context.Context, connected bool, _ string) {
		if connected {
			select {
			case <-readyCh:
			default:
				close(readyCh)
			}
		}
	}

	firstReplyLatency := make(chan time.Duration, 1)
	firstReplyErr := make(chan error, 1)
	var doneFrames atomic.Int32
	allFramesCh := make(chan struct{})
	const totalBurst = 24

	live.OnMessage = func(cbCtx context.Context, frame map[string]any) {
		start := time.Now()
		_, callErr := live.SendTextWithID(cbCtx, "88001", "20002", "自动秒回测试")
		elapsed := time.Since(start)
		select {
		case firstReplyLatency <- elapsed:
			firstReplyErr <- callErr
		default:
		}
		if callErr == nil && doneFrames.Add(1) == totalBurst {
			close(allFramesCh)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- live.Run(ctx) }()

	select {
	case <-readyCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for XianyuLive to connect")
	}

	// 1. Single OnMessage -> CallLWP regression check: must complete in <50ms with ZERO self-deadlock.
	pushFrame(map[string]any{
		"lwp":     "/s/sync",
		"headers": map[string]any{"mid": "push-single-1"},
		"body":    map[string]any{"syncPushPackage": map[string]any{"data": []any{map[string]any{"1": "ping"}}}},
	})

	select {
	case err := <-firstReplyErr:
		if err != nil {
			t.Fatalf("SendTextWithID inside OnMessage failed: %v", err)
		}
		lat := <-firstReplyLatency
		if lat >= 50*time.Millisecond {
			t.Fatalf("OnMessage -> CallLWP took %v, expected < 50ms (no conn.Read self-deadlock)", lat)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("DEADLOCK: OnMessage -> CallLWP blocked conn.Read!")
	}

	// 2. Concurrent burst of remaining push frames all calling CallLWP inside OnMessage simultaneously.
	for i := 1; i < totalBurst; i++ {
		pushFrame(map[string]any{
			"lwp":     "/s/sync",
			"headers": map[string]any{"mid": "push-burst-" + asString(i)},
			"body":    map[string]any{"syncPushPackage": map[string]any{"data": []any{map[string]any{"1": i}}}},
		})
	}

	select {
	case <-allFramesCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("burst OnMessage -> CallLWP stalled: completed %d/%d", doneFrames.Load(), totalBurst)
	}
	if sentCount.Load() != totalBurst {
		t.Fatalf("expected %d sent messages, got %d", totalBurst, sentCount.Load())
	}

	live.Stop()
	<-runDone
}

func TestConnectionManager_ReconnectBlipWait_And_AutomationToggleRecovery(t *testing.T) {
	origInitWait := lwpInitialReconnectWait
	origWaitMax := lwpReconnectWaitMax
	origPollStep := lwpReconnectPollStep
	lwpInitialReconnectWait = 120 * time.Millisecond
	lwpReconnectWaitMax = 2 * time.Second
	lwpReconnectPollStep = 40 * time.Millisecond
	t.Cleanup(func() {
		lwpInitialReconnectWait = origInitWait
		lwpReconnectWaitMax = origWaitMax
		lwpReconnectPollStep = origPollStep
	})

	store := openTestStore(t)
	ctx := context.Background()
	// Start with automation_enabled = false (simulating onboarding Step 1 before Step 4).
	_ = store.SetSetting(ctx, "automation_enabled", "false")
	accID := insertTestAccount(t, store, "50001", "unb=50001; _m_h5_tk=tok_1")

	var connMu sync.Mutex
	var activeConn *websocket.Conn
	var sentMsgs atomic.Int32

	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ret":  []string{"SUCCESS::ok"},
			"data": map[string]any{"accessToken": "mock_lwp_token"},
		})
	}))
	t.Cleanup(mtopSrv.Close)

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		connMu.Lock()
		activeConn = conn
		connMu.Unlock()
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()

		for {
			_, data, rErr := conn.Read(r.Context())
			if rErr != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			lwp := asString(msg["lwp"])
			mid := mapStr(asMap(msg["headers"]), "mid")
			if lwp == "" || lwp == "/!" {
				continue
			}
			resp := map[string]any{
				"code":    200,
				"headers": map[string]any{"mid": mid},
				"body":    map[string]any{},
			}
			if lwp == "/r/MessageSend/sendByReceiverScope" {
				sentMsgs.Add(1)
				resp["body"] = map[string]any{"messageId": "msg-after-blip"}
			}
			raw, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
		}
	}))
	t.Cleanup(wsSrv.Close)

	mgr := NewConnectionManager(store, nil, nil)
	mgr.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	mgr.MTOPOpts = &MTOPOptions{BaseURL: mtopSrv.URL, HTTPClient: mtopSrv.Client()}
	t.Cleanup(func() { mgr.StopAll(context.Background()) })

	// Calling StartAccount while automation is false exits runLoop; it MUST clean up m.cancels!
	if err := mgr.StartAccount(ctx, accID); err != nil {
		t.Fatalf("StartAccount: %v", err)
	}
	time.Sleep(80 * time.Millisecond)

	// Now flip automation_enabled = true and call StartAll -> must connect immediately!
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for !mgr.IsConnected(accID) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !mgr.IsConnected(accID) {
		t.Fatalf("expected account WebSocket to connect after enabling automation")
	}

	// Simulate an abrupt server-side WebSocket drop (150ms reconnect blip).
	connMu.Lock()
	c := activeConn
	connMu.Unlock()
	if c != nil {
		_ = c.Close(websocket.StatusGoingAway, "simulated blip")
	}
	// Wait briefly until the drop is detected by client.Run
	dropDeadline := time.Now().Add(500 * time.Millisecond)
	for mgr.IsConnected(accID) && time.Now().Before(dropDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// Call SendText right during the reconnect window — must wait for reconnect and succeed!
	if err := mgr.SendText(ctx, accID, "70001", "80002", "断线重连防丢消息测试"); err != nil {
		t.Fatalf("expected SendText during brief WS reconnect blip to succeed, got: %v", err)
	}
	if sentMsgs.Load() < 1 {
		t.Fatalf("expected message delivered after reconnect, got sentMsgs=%d", sentMsgs.Load())
	}
}
