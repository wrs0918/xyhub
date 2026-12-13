package api

import (
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestShouldSkipRecentlyPolished(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	recent := db.FormatUTCTime(now.Add(-2 * time.Hour))
	stale := db.FormatUTCTime(now.Add(-24 * time.Hour))

	if !shouldSkipRecentlyPolished(recent, now, false, false) {
		t.Fatal("recent item without force should be skipped")
	}
	if !shouldSkipRecentlyPolished(recent, now, false, true) {
		t.Fatal("recent item with explicit item_ids but force=false should be skipped")
	}
	if !shouldSkipRecentlyPolished(recent, now, true, false) {
		t.Fatal("force=true without explicit item_ids must NOT bypass 20h guard")
	}
	if shouldSkipRecentlyPolished(recent, now, true, true) {
		t.Fatal("force=true with explicit item_ids should bypass 20h guard")
	}
	if shouldSkipRecentlyPolished(stale, now, false, false) {
		t.Fatal("item polished >20h ago should not be skipped")
	}
	if shouldSkipRecentlyPolished("", now, false, false) {
		t.Fatal("never-polished item should not be skipped")
	}
}
