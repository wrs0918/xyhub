package xianyu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestNextReconnectBackoff_JitterAndShortLivedRetention(t *testing.T) {
	initDelay := 1 * time.Second

	// 1. Jitter stays within [0.8*base, 1.2*base]
	base := 10 * time.Second
	minSeen, maxSeen := base*2, time.Duration(0)
	for i := 0; i < 200; i++ {
		d := jitterReconnectDelay(base)
		if d < 8*time.Second || d > 12*time.Second {
			t.Fatalf("jitter out of ±20%% range: %v", d)
		}
		if d < minSeen {
			minSeen = d
		}
		if d > maxSeen {
			maxSeen = d
		}
	}
	if minSeen == maxSeen {
		t.Fatalf("expected non-constant jitter values, always got %v", minSeen)
	}

	// 2. Short-lived (<30s) even with runErr==nil keeps escalating backoff
	sleepFor, next := nextReconnectBackoff(4*time.Second, initDelay, 5*time.Second, false, false)
	if sleepFor < 3200*time.Millisecond || sleepFor > 4800*time.Millisecond {
		t.Fatalf("expected short-lived nil-err sleep around 4s±20%%, got %v", sleepFor)
	}
	if next != 8*time.Second {
		t.Fatalf("expected next delay 8s for short-lived nil-err, got %v", next)
	}

	// 3. Healthy-lived (>=30s) resets backoff to initDelay
	sleepFor, next = nextReconnectBackoff(16*time.Second, initDelay, 45*time.Second, false, false)
	if sleepFor < 800*time.Millisecond || sleepFor > 1200*time.Millisecond {
		t.Fatalf("expected healthy-lived sleep around 1s±20%%, got %v", sleepFor)
	}
	if next != initDelay {
		t.Fatalf("expected next delay reset to %v, got %v", initDelay, next)
	}
}

func TestXianyuLive_ProbeConsecutiveTimeoutsForceDisconnect(t *testing.T) {
	origEvery := lwpProbeEveryTicks
	origTimeout := lwpProbeTimeout
	lwpProbeEveryTicks = 1
	lwpProbeTimeout = 60 * time.Millisecond
	t.Cleanup(func() {
		lwpProbeEveryTicks = origEvery
		lwpProbeTimeout = origTimeout
	})

	// Mock MTOP token endpoint
	mtopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ret":["SUCCESS::ok"],"data":{"accessToken":"tok_probe_test"}}`))
	}))
	defer mtopSrv.Close()

	// Mock WS server: responds to /reg and /r/SyncStatus/ackDiff, ignores /r/SyncStatus/getState (simulating half-open zombie)
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "done")
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			lwp, _ := msg["lwp"].(string)
			headers, _ := msg["headers"].(map[string]any)
			mid, _ := headers["mid"].(string)
			switch lwp {
			case "/reg", "/r/SyncStatus/ackDiff":
				resp, _ := json.Marshal(map[string]any{
					"code":    200,
					"headers": map[string]any{"mid": mid},
					"body":    map[string]any{},
				})
				_ = conn.Write(ctx, websocket.MessageText, resp)
			case "/r/SyncStatus/getState":
				// Intentionally drop response to simulate half-open TCP zombie
			}
		}
	}))
	defer wsSrv.Close()

	client, err := NewXianyuLive("acct1", "unb=10001; _m_h5_tk=abc1234567890_1700000000000")
	if err != nil {
		t.Fatalf("NewXianyuLive: %v", err)
	}
	client.WSURL = "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	client.HeartbeatInterval = 30 * time.Millisecond
	client.MTOPOpts = &MTOPOptions{
		BaseURL:    mtopSrv.URL,
		HTTPClient: mtopSrv.Client(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	runErr := client.Run(ctx)
	if runErr == nil || !strings.Contains(runErr.Error(), "探活连续超时") {
		t.Fatalf("expected Run to abort with probe timeout error, got: %v", runErr)
	}
}
