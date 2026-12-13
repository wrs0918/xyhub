package xianyu

import (
	"math"
	"strings"
	"testing"
)

func TestFilterPeerItems_Drops999AndOutliers(t *testing.T) {
	items := []MarketItem{
		{Title: "低价引流", Price: 0.1},
		{Title: "正常1", Price: 9.9},
		{Title: "正常2", Price: 10.5},
		{Title: "正常3", Price: 11.0},
		{Title: "正常4", Price: 12.0},
		{Title: "正常5", Price: 12.9},
		{Title: "离群高价", Price: 199.0},
		{Title: "缺货防误拍", Price: 999.0},
		{Title: "缺货防误拍2", Price: 1999.0},
	}
	got := FilterPeerItems(items)
	if len(got) != 5 {
		t.Fatalf("expected 5 normal items after filtering, got %d: %+v", len(got), got)
	}
	for _, it := range got {
		if it.Price < 9.0 || it.Price > 13.0 {
			t.Fatalf("unexpected item survived filter: %+v", it)
		}
	}
}

func TestRoundToNearest9(t *testing.T) {
	cases := []struct {
		in   float64
		want float64
	}{
		{9.6, 9.9},
		{9.3, 8.9},
		{1.46, 1.5},
		{2.34, 2.3},
		{3.05, 2.9},
		{3.50, 3.9},
	}
	for _, tc := range cases {
		got := RoundToNearest9(tc.in)
		if math.Abs(got-tc.want) > 1e-6 {
			t.Errorf("RoundToNearest9(%.2f) = %.2f, want %.2f", tc.in, got, tc.want)
		}
	}
}

func TestBuildRulePriceSuggestion_FloorClampAndWarning(t *testing.T) {
	items := []MarketItem{
		{Title: "同行A", Price: 8.5, WantCount: 5},
		{Title: "同行B", Price: 9.0, WantCount: 12},
		{Title: "同行C", Price: 9.5, WantCount: 3},
		{Title: "同行D", Price: 10.0, WantCount: 8},
		{Title: "缺货999", Price: 999.0, WantCount: 1},
	}
	// cost 9.0 + minProfit 3.0 -> floor = 12.0 > peers median 9.25 -> clamped up to 12.9 with warning
	sug := BuildRulePriceSuggestion("test item", items, 9.0, 3.0)
	if sug.Source != "rule" {
		t.Fatalf("expected source=rule, got %q", sug.Source)
	}
	if sug.SuggestedPriceCNY == nil || math.Abs(*sug.SuggestedPriceCNY-12.9) > 1e-6 {
		t.Fatalf("expected suggested=12.9, got %v", sug.SuggestedPriceCNY)
	}
	if sug.FloorCNY == nil || math.Abs(*sug.FloorCNY-12.0) > 1e-6 {
		t.Fatalf("expected floor=12.0, got %v", sug.FloorCNY)
	}
	hasFloorWarn := false
	for _, w := range sug.Warnings {
		if strings.Contains(w, "低于你的保底价") {
			hasFloorWarn = true
		}
	}
	if !hasFloorWarn {
		t.Fatalf("expected floor breach warning, got %v", sug.Warnings)
	}
	if len(sug.Peers) == 0 || sug.Peers[0].Title != "同行B" {
		t.Fatalf("expected peers sorted by want_count desc, got %+v", sug.Peers)
	}
}

func TestBuildRulePriceSuggestion_ZeroAndFewSamples(t *testing.T) {
	zero := BuildRulePriceSuggestion("empty", nil, 5.0, 2.0)
	if zero.Source != "none" || zero.SuggestedPriceCNY != nil || len(zero.Warnings) == 0 {
		t.Fatalf("unexpected zero-sample result: %+v", zero)
	}

	few := BuildRulePriceSuggestion("few", []MarketItem{
		{Title: "A", Price: 15.0},
		{Title: "B", Price: 18.0},
	}, 5.0, 2.0)
	if few.Source != "rule" || few.SuggestedPriceCNY == nil {
		t.Fatalf("unexpected 2-sample result: %+v", few)
	}
	foundFewWarn := false
	for _, w := range few.Warnings {
		if strings.Contains(w, "同类样本只有 2 条") {
			foundFewWarn = true
		}
	}
	if !foundFewWarn {
		t.Fatalf("expected few-sample warning, got %v", few.Warnings)
	}
}

func TestApplyAIPricingJSON(t *testing.T) {
	items := []MarketItem{
		{Title: "Adobe Express 1个月", Price: 9.9, WantCount: 15},
		{Title: "Adobe Express 月卡", Price: 10.9, WantCount: 8},
		{Title: "Adobe Express 1个月独享", Price: 11.9, WantCount: 6},
		{Title: "Adobe Express 年卡", Price: 89.0, WantCount: 20},
	}
	base := BuildRulePriceSuggestion("adobe express 月卡", items, 5.0, 2.0)

	// 1. Valid JSON selecting matched subset [0, 1, 2]
	validRaw := "```json\n{\"matched_indexes\":[0,1,2],\"suggested_price\":10.6,\"low\":9.9,\"high\":11.9,\"reason\":\"月卡同行集中在9.9-11.9元，定10.9兼顾转化与利润\"}\n```"
	out, err := applyAIPricingJSON(base, items, validRaw, 5.0, 2.0)
	if err != nil {
		t.Fatalf("expected valid AI JSON to succeed, got %v", err)
	}
	if out.Source != "ai" || out.SampleUsed != 3 {
		t.Fatalf("expected source=ai sample_used=3, got source=%q used=%d", out.Source, out.SampleUsed)
	}
	if out.SuggestedPriceCNY == nil || math.Abs(*out.SuggestedPriceCNY-10.9) > 1e-6 {
		t.Fatalf("expected suggested=10.9, got %v", out.SuggestedPriceCNY)
	}
	if out.Stats == nil || math.Abs(out.Stats.Max-11.9) > 1e-6 {
		t.Fatalf("expected stats recomputed on matched subset (max 11.9), got %+v", out.Stats)
	}

	// 2. Out-of-range price rejected
	outOfRangeRaw := `{"matched_indexes":[0,1,2],"suggested_price":99.0,"low":9.9,"high":11.9,"reason":"瞎报高价"}`
	if _, err := applyAIPricingJSON(base, items, outOfRangeRaw, 5.0, 2.0); err == nil {
		t.Fatalf("expected out-of-range AI suggested_price to be rejected")
	}

	// 3. Malformed JSON returns error
	if _, err := applyAIPricingJSON(base, items, "not json at all", 5.0, 2.0); err == nil {
		t.Fatalf("expected malformed JSON to return error")
	}
}
