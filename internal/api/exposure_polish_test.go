package api

import (
	"testing"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
)

func TestShouldSkipRecentlyPolished(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, cst).UTC()
	sameDayMorning := db.FormatUTCTime(time.Date(2026, 12, 13, 1, 0, 0, 0, cst).UTC())
	yesterdayAfternoon := db.FormatUTCTime(time.Date(2026, 12, 12, 14, 0, 0, 0, cst).UTC()) // 20h ago would block, calendar day allows!

	if !shouldSkipRecentlyPolished(sameDayMorning, now, false, false) {
		t.Fatal("same CST day item without force should be skipped")
	}
	if !shouldSkipRecentlyPolished(sameDayMorning, now, false, true) {
		t.Fatal("same CST day item with explicit item_ids but force=false should be skipped")
	}
	if !shouldSkipRecentlyPolished(sameDayMorning, now, true, false) {
		t.Fatal("force=true without explicit item_ids must NOT bypass calendar-day guard")
	}
	if shouldSkipRecentlyPolished(sameDayMorning, now, true, true) {
		t.Fatal("force=true with explicit item_ids should bypass calendar-day guard")
	}
	if shouldSkipRecentlyPolished(yesterdayAfternoon, now, false, false) {
		t.Fatal("item polished yesterday 14:00 CST should be eligible today at 10:00 CST")
	}
	if shouldSkipRecentlyPolished("", now, false, false) {
		t.Fatal("never-polished item should not be skipped")
	}
}
