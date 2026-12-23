package channels

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestP2Challenger_StalledChannelDoesNotStarveHealthyChannel(t *testing.T) {
	ctx := context.Background()
	store, _, prodID := setupChannelTestEnv(t)
	defer store.Close()

	// Channel A stalls until request context expires or test finishes.
	stalledRelease := make(chan struct{})
	stalledSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stalledRelease:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(stalledRelease)
		stalledSrv.Close()
	}()

	// Channel B is healthy and responds immediately.
	var chanBHits atomic.Int32
	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chanBHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer healthySrv.Close()

	nowStr := db.FormatUTCTime(time.Now().UTC())
	cfgA, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": stalledSrv.URL + "/stall",
		"product_map":          map[string]any{"ext-stall": "SKU-PRO"},
	})
	cfgB, _ := json.Marshal(map[string]any{
		"outbound_webhook_url": healthySrv.URL + "/ok",
		"product_map":          map[string]any{"ext-ok": "SKU-PRO"},
	})
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('stall_a', 'Stalled A', 'inbound', 1, 'sec-a', ?, ?, ?)
	`, string(cfgA), nowStr, nowStr); err != nil {
		t.Fatalf("insert stall_a: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO channel_configs (code, name, kind, enabled, secret, config_json, created_at, updated_at)
		VALUES ('healthy_b', 'Healthy B', 'inbound', 1, 'sec-b', ?, ?, ?)
	`, string(cfgB), nowStr, nowStr); err != nil {
		t.Fatalf("insert healthy_b: %v", err)
	}

	syncCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()

	rep, err := SyncProductsToChannels(syncCtx, store, nil, []int64{prodID}, "watchdog", OutboundSyncOptions{
		HTTPClient:   healthySrv.Client(),
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatalf("SyncProductsToChannels: %v", err)
	}
	if chanBHits.Load() != 1 || rep.Synced != 1 {
		t.Fatalf("stalled Channel A starved healthy Channel B: chanBHits=%d report=%+v", chanBHits.Load(), rep)
	}
}
