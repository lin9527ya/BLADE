package db

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestExplorationFocusNormalizeAndMatches(t *testing.T) {
	f := NormalizeExplorationFocus(ExplorationFocus{
		Mode:          "invalid",
		FocusRoutes:   []string{" admin-rce ", "ADMIN-RCE", "", "auth"},
		FocusAssetIDs: []int64{0, -1, 42, 42, 7},
	})
	if f.Mode != ExploreModeExplore {
		t.Fatalf("invalid mode should fall back to explore, got %q", f.Mode)
	}
	if len(f.FocusRoutes) != 2 || len(f.FocusAssetIDs) != 2 {
		t.Fatalf("unexpected dedup/clean result: %+v", f)
	}
	if !f.Matches("Admin-RCE", nil) || !f.Matches("", []int64{7}) || f.Matches("other", []int64{99}) {
		t.Fatalf("focus match mismatch: %+v", f)
	}
}

func TestScoreIntentWithSignalsTierAndBoundedAging(t *testing.T) {
	now := time.Now()
	pLow, _ := json.Marshal(map[string]any{"summary": "old recon", "asset_ids": []int64{10}})
	pFocus, _ := json.Marshal(map[string]any{"summary": "deep admin exploit", "asset_ids": []int64{42}})

	oldLow := &Node{ID: 1, Priority: 1, State: "open", CreatedAt: now.Add(-60 * time.Minute), Payload: pLow}
	focusHigh := &Node{ID: 2, Priority: 8, State: "open", CreatedAt: now, Payload: pFocus}

	focus := ExplorationFocus{Mode: ExploreModeDeepen, FocusRoutes: []string{"admin-rce"}, FocusAssetIDs: []int64{42}}
	signals := IntentDispatchSignals{
		AncestryBonus:  map[int64]float64{2: 30},
		RouteMomentum:  map[string]float64{"admin-rce": 15},
		RunningByRoute: map[string]int{"admin-rce": 1},
	}

	scLow, tierLow := scoreIntentWithSignals(oldLow, now, "recon", 3, 5, false, focus, signals)
	scFocus, tierFocus := scoreIntentWithSignals(focusHigh, now, "admin-rce", 5, 5, false, focus, signals)

	if scLow.Components.Aging != 40 {
		t.Fatalf("aging should cap at 40, got %.1f", scLow.Components.Aging)
	}
	if tierFocus <= tierLow || scFocus.Score <= scLow.Score {
		t.Fatalf("focused high chain must dominate aged low recon: focus=(tier=%d, score=%.1f) vs low=(tier=%d, score=%.1f)",
			tierFocus, scFocus.Score, tierLow, scLow.Score)
	}
	if scFocus.Components.Route != 0 {
		t.Fatalf("deepen mode must not apply breadth Route penalty to focused route, got %.1f", scFocus.Components.Route)
	}
	if scFocus.Components.Focus != 120 || scFocus.Components.YieldMomentum != 45 || scFocus.Components.Congestion != -25 {
		t.Fatalf("unexpected focus/yield/congestion components: %+v", scFocus.Components)
	}
	// Verify an explicit +2 priority jump from Planner still outranks a focused
	// chain (same quantized tier 7, higher total score), while a +3 jump (P9 vs
	// P6) cleanly wins a full tier above focus.
	freshP8 := &Node{ID: 3, Priority: 8, State: "open", CreatedAt: now, Payload: pLow}
	focusP6 := &Node{ID: 2, Priority: 6, State: "open", CreatedAt: now, Payload: pFocus}
	scFreshP8, tierFreshP8 := scoreIntentWithSignals(freshP8, now, "deserialization", 1, 5, false, focus, signals)
	scFocusP6, tierFocusP6 := scoreIntentWithSignals(focusP6, now, "admin-rce", 5, 5, false, focus, signals)
	if tierFreshP8 < tierFocusP6 || scFreshP8.Score <= scFocusP6.Score {
		t.Fatalf("explicit P8 fresh direction must outrank P6 focused momentum chain: fresh=(tier=%d score=%.1f) vs focus=(tier=%d score=%.1f)",
			tierFreshP8, scFreshP8.Score, tierFocusP6, scFocusP6.Score)
	}
	sum := scFocus.Components.Priority + scFocus.Components.Focus + scFocus.Components.YieldMomentum +
		scFocus.Components.Dependency + scFocus.Components.Restart + scFocus.Components.Congestion +
		scFocus.Components.Route + scFocus.Components.Aging + scFocus.Components.Retries
	if math.Abs(sum-scFocus.Score) > 0.0001 {
		t.Fatalf("score mismatch sum=%.4f total=%.4f", sum, scFocus.Score)
	}
}

func TestFindingSeverityTiersAndBreakthrough(t *testing.T) {
	for _, tc := range []struct {
		sev        string
		wantTier   string
		wantBonus  float64
		breakFree  bool
		breakBound bool
	}{
		{"critical", "high", 80, true, true},
		{"HIGH", "high", 80, true, true},
		{"", "high", 80, true, true},
		{" medium ", "medium", 20, false, false},
		{"low", "low", 0, false, false},
		{"INFO", "low", 0, false, false},
		{"informational", "low", 0, false, false},
	} {
		if got := NormalizeFindingSeverityTier(tc.sev); got != tc.wantTier {
			t.Fatalf("NormalizeFindingSeverityTier(%q) = %q, want %q", tc.sev, got, tc.wantTier)
		}
		if got := confirmedFindingAncestryBonus(tc.sev); got != tc.wantBonus {
			t.Fatalf("confirmedFindingAncestryBonus(%q) = %.0f, want %.0f", tc.sev, got, tc.wantBonus)
		}
		if got := ConfirmedFindingIsBreakthroughParent(tc.sev, false); got != tc.breakFree {
			t.Fatalf("ConfirmedFindingIsBreakthroughParent(%q, false) = %v, want %v", tc.sev, got, tc.breakFree)
		}
		if got := ConfirmedFindingIsBreakthroughParent(tc.sev, true); got != tc.breakBound {
			t.Fatalf("ConfirmedFindingIsBreakthroughParent(%q, true) = %v, want %v", tc.sev, got, tc.breakBound)
		}
	}
}

func TestNormalizeRouteKeyAndFocusMatch(t *testing.T) {
	if got := NormalizeRouteKey("  Admin   RCE  "); got != "admin-rce" {
		t.Fatalf("NormalizeRouteKey=%q want admin-rce", got)
	}
	f := NormalizeExplorationFocus(ExplorationFocus{
		Mode:        ExploreModeDeepen,
		FocusRoutes: []string{" Admin-RCE ", "admin-rce"},
	})
	if len(f.FocusRoutes) != 1 || f.FocusRoutes[0] != "admin-rce" {
		t.Fatalf("focus routes not normalized/deduped: %+v", f.FocusRoutes)
	}
	if !f.Matches("Admin  RCE", nil) {
		t.Fatalf("focus match should normalize whitespace/case")
	}
}
