package jobs

import (
	"context"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
)

func TestAutolistTick_NoOpWhenDisabled(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	sched := NewScheduler(&config.Settings{AutomationEnabled: true}, store, nil, nil, nil, nil, nil)
	_ = store.SetSetting(ctx, "automation_enabled", "true")
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "false")

	sched.autolistTick(ctx)
	if sched.lastDiscoveryDate != "" {
		t.Fatalf("expected no discovery scan when autolist_enabled=false, got date=%q", sched.lastDiscoveryDate)
	}

	_ = store.SetSetting(ctx, "automation_enabled", "false")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")
	sched.autolistTick(ctx)
	if sched.lastDiscoveryDate != "" {
		t.Fatalf("expected no discovery scan when automation_enabled=false, got date=%q", sched.lastDiscoveryDate)
	}
}
