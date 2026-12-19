package main

import (
	"context"
	"strings"
	"testing"

	"github.com/wrs0918/xyhub/internal/config"
	"github.com/wrs0918/xyhub/internal/db"
)

func TestWeComBot_GrowthAndAutolistSwitches(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	handler := buildWeComBotHandler(&config.Settings{}, store, nil, nil, nil, nil)
	reply := func(string) {}

	// Enable both growth and autolist first.
	_ = store.SetSetting(ctx, "growth_autopilot_enabled", "true")
	_ = store.SetSetting(ctx, "autolist_enabled", "true")

	// "暂停增长" MUST pause BOTH growth_autopilot_enabled AND autolist_enabled!
	resp := handler(ctx, 1, "u1", "u1", "暂停增长", reply)
	if !strings.Contains(resp, "autolist_enabled=false") {
		t.Fatalf("unexpected stop-growth reply: %s", resp)
	}
	gOn, _ := store.IsGrowthAutopilotEnabled(ctx, true)
	aOn, _ := store.IsAutolistEnabled(ctx, true)
	if gOn || aOn {
		t.Fatalf("expected both growth and autolist paused, got growth=%v autolist=%v", gOn, aOn)
	}

	// "开启增长" MUST NOT auto-enable autolist!
	_ = handler(ctx, 1, "u1", "u1", "开启增长", reply)
	gOn, _ = store.IsGrowthAutopilotEnabled(ctx, false)
	aOn, _ = store.IsAutolistEnabled(ctx, true)
	if !gOn || aOn {
		t.Fatalf("expected growth=true autolist=false after 开启增长, got growth=%v autolist=%v", gOn, aOn)
	}

	// "开启扩品" enables only autolist; "暂停扩品" disables only autolist.
	_ = handler(ctx, 1, "u1", "u1", "开启扩品", reply)
	aOn, _ = store.IsAutolistEnabled(ctx, false)
	if !aOn {
		t.Fatalf("expected autolist=true after 开启扩品")
	}
	status := handler(ctx, 1, "u1", "u1", "状态", reply)
	if !strings.Contains(status, "自动扩品开关：**开启**") {
		t.Fatalf("expected status to include autolist state, got: %s", status)
	}
	_ = handler(ctx, 1, "u1", "u1", "暂停扩品", reply)
	gOn, _ = store.IsGrowthAutopilotEnabled(ctx, false)
	aOn, _ = store.IsAutolistEnabled(ctx, true)
	if !gOn || aOn {
		t.Fatalf("expected growth=true autolist=false after 暂停扩品, got growth=%v autolist=%v", gOn, aOn)
	}
}
