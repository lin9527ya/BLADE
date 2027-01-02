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

func TestScoreIntentRouteADeterministicPriorityAndDeps(t *testing.T) {
	now := time.Now()
	pLow, _ := json.Marshal(map[string]any{"summary": "old recon", "asset_ids": []int64{10}})
	pHigh, _ := json.Marshal(map[string]any{"summary": "deep admin exploit", "asset_ids": []int64{42}})
	pRestart, _ := json.Marshal(map[string]any{"summary": "resumed", "resume_after_restart": true})

	oldLow := &Node{ID: 1, Priority: 1, State: "open", CreatedAt: now.Add(-60 * time.Minute), Payload: pLow}
	highP8 := &Node{ID: 2, Priority: 8, State: "open", CreatedAt: now, Payload: pHigh}
	resumed := &Node{ID: 3, Priority: 2, State: "open", CreatedAt: now, Payload: pRestart}

	scLow := scoreIntentRouteA(oldLow, now, "recon", 3, 5, false)
	scHigh := scoreIntentRouteA(highP8, now, "admin-rce", 5, 5, false)
	scDep := scoreIntentRouteA(highP8, now, "admin-rce", 5, 5, true)
	scRes := scoreIntentRouteA(resumed, now, "recon", 1, 5, false)

	if scLow.Components.Aging != 0 || scHigh.Components.Focus != 0 || scHigh.Components.Congestion != 0 {
		t.Fatalf("Route A must not apply heuristic aging/focus/congestion: low=%+v high=%+v", scLow.Components, scHigh.Components)
	}
	if scHigh.Score <= scLow.Score {
		t.Fatalf("P8 must outscore P1: %.1f vs %.1f", scHigh.Score, scLow.Score)
	}
	if scDep.Components.Dependency != -100 || scDep.Score >= scHigh.Score {
		t.Fatalf("active advisory dependency must apply -100: dep=%+v", scDep)
	}
	if scRes.Components.Restart != 100000 || scRes.Score <= scHigh.Score {
		t.Fatalf("resume_after_restart must outscore normal priority: res=%+v", scRes)
	}
	sum := scHigh.Components.Priority + scHigh.Components.Dependency + scHigh.Components.Restart
	if math.Abs(sum-scHigh.Score) > 0.0001 {
		t.Fatalf("score mismatch sum=%.4f total=%.4f", sum, scHigh.Score)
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
