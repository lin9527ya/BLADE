package db

import (
	"testing"
	"time"
)

func TestGoalGapBonusEntersTierAndOutranksFairBreadth(t *testing.T) {
	now := nowForTest()
	goalIntent := &Node{ID: 1, Priority: 5, State: "open"}
	plainIntent := &Node{ID: 2, Priority: 5, State: "open"}
	demand := IntentDispatchSignals{GoalOpen: map[int64]bool{1: true, 2: true}, GoalDemand: map[int64]bool{1: true}, GoalStale: map[int64]bool{}}
	scGoal, tierGoal := scoreIntentWithSignals(goalIntent, now, "r1", 1, 1, false, ExplorationFocus{}, demand)
	scPlain, tierPlain := scoreIntentWithSignals(plainIntent, now, "r1", 1, 1, false, ExplorationFocus{}, demand)
	if scGoal.Components.GoalGap != 100 || tierGoal <= tierPlain || scGoal.Score <= scPlain.Score {
		t.Fatalf("goal gap not effective: goal(tier=%d score=%.1f) plain(tier=%d score=%.1f)", tierGoal, scGoal.Score, tierPlain, scPlain.Score)
	}
	if scGoal.SelectionReason != "goal_gap" {
		t.Fatalf("reason=%q", scGoal.SelectionReason)
	}
}

func TestBreadthReservationPicksDivergentRoute(t *testing.T) {
	head := &Node{ID: 1, Priority: 8, State: "open"}
	unlinked := &Node{ID: 2, Priority: 6, State: "open"}
	linked := &Node{ID: 3, Priority: 5, State: "open"}
	head.Schedule = &IntentScheduleExplanation{}
	unlinked.Schedule = &IntentScheduleExplanation{}
	linked.Schedule = &IntentScheduleExplanation{}
	routes := map[int64]string{1: "dominant", 2: "side", 3: "side2"}
	signals := IntentDispatchSignals{
		RunningByRoute:    map[string]int{"dominant": 3},
		RouteMomentum:     map[string]float64{},
		GoalGapCount:      1,
		ActionableGoalGap: true,
		GoalDemand:        map[int64]bool{3: true},
	}
	ranked := []*Node{head, unlinked, linked}
	out := applyBreadthSlotReservation(ranked, routes, signals, 4)
	if out[0].ID != 2 {
		t.Fatalf("breadth reservation should promote the highest-ranked divergent route, got %d", out[0].ID)
	}
}

func nowForTest() time.Time { return time.Now() }

// TestGoalRelevanceIsScoreOnlyAndActionableDriftLosesTier: ordinary goal links
// keep the 0.9.42 soft score bonus; only an actionable gap may cost silent drift
// a tier. Goal relevance is score-only and must not outrank a higher-priority
// side branch by itself.
func TestGoalRelevanceIsScoreOnlyAndActionableDriftLosesTier(t *testing.T) {
	now := nowForTest()
	linked := &Node{ID: 1, Priority: 5, State: "open"}
	unlinked := &Node{ID: 2, Priority: 6, State: "open"}
	sig := IntentDispatchSignals{
		GoalOpen:           map[int64]bool{1: true},
		GoalDemand:         map[int64]bool{},
		GoalStale:          map[int64]bool{},
		DriftedUnlinked:    map[int64]bool{2: true},
		GoalLinkUnverified: map[int64]bool{},
		AncestryBonus:      map[int64]float64{},
		RouteMomentum:      map[string]float64{},
		RunningByRoute:     map[string]int{},
	}
	scLinked, tierLinked := scoreIntentWithSignals(linked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	scUnlinked, tierUnlinked := scoreIntentWithSignals(unlinked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if scLinked.Components.GoalTier != 0 || scUnlinked.Components.GoalTier != 0 {
		t.Fatalf("ordinary goal relevance must be score-only: linked=%d unlinked=%d", scLinked.Components.GoalTier, scUnlinked.Components.GoalTier)
	}
	if tierLinked > tierUnlinked {
		t.Fatalf("soft goal bonus must not beat a higher self-assigned priority: linked=%d unlinked=%d", tierLinked, tierUnlinked)
	}
	if scLinked.Components.Goal != 40 || scUnlinked.Components.Goal != 0 {
		t.Fatalf("goal score components: linked=%v unlinked=%v", scLinked.Components.Goal, scUnlinked.Components.Goal)
	}
	sig.ActionableGoalGap = true
	sig.AncestryBonus[2] = 140
	scDrift, _ := scoreIntentWithSignals(unlinked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if scDrift.Components.GoalTier != -1 || scDrift.Components.YieldMomentum != 70 {
		t.Fatalf("actionable gap drift components: %+v", scDrift.Components)
	}
	sig.DriftedUnlinked = map[int64]bool{}
	scDeclared, _ := scoreIntentWithSignals(unlinked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if scDeclared.Components.YieldMomentum != 140 || scDeclared.Components.GoalTier != 0 {
		t.Fatalf("declared branch must keep momentum: %+v", scDeclared.Components)
	}
}

// TestFairPromotionYieldsToActionableGoalGap: while an actionable goal gap
// exists, a 30-minute-old side branch must not get the fairness tier promotion
// that would let it outbid fillable goal work.
func TestFairPromotionYieldsToActionableGoalGap(t *testing.T) {
	now := nowForTest()
	old := &Node{ID: 1, Priority: 5, State: "open", CreatedAt: now.Add(-45 * time.Minute)}
	sig := IntentDispatchSignals{
		GoalOpen: map[int64]bool{}, GoalDemand: map[int64]bool{}, GoalStale: map[int64]bool{},
		DriftedUnlinked: map[int64]bool{}, AncestryBonus: map[int64]float64{},
		RouteMomentum: map[string]float64{}, RunningByRoute: map[string]int{},
	}
	_, tierOpen := scoreIntentWithSignals(old, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	sig.GoalGapCount = 1
	sig.ActionableGoalGap = true
	_, tierGap := scoreIntentWithSignals(old, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if tierGap >= tierOpen {
		t.Fatalf("actionable goal gap must suppress fair promotion: open=%d gap=%d", tierOpen, tierGap)
	}
}

// A zero-branch/waiting-only goal has no dispatchable candidate. Its gap must
// stay planner-visible but must not switch off fairness for the whole task.
func TestNonActionableGoalGapKeepsFairPromotion(t *testing.T) {
	now := nowForTest()
	old := &Node{ID: 1, Priority: 5, State: "open", CreatedAt: now.Add(-45 * time.Minute)}
	sig := IntentDispatchSignals{
		GoalOpen: map[int64]bool{}, GoalDemand: map[int64]bool{}, GoalStale: map[int64]bool{},
		DriftedUnlinked: map[int64]bool{}, AncestryBonus: map[int64]float64{},
		RouteMomentum: map[string]float64{}, RunningByRoute: map[string]int{},
	}
	_, tierOpen := scoreIntentWithSignals(old, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	sig.GoalGapCount = 1 // visible starving goal, but no candidate can fill it
	_, tierGap := scoreIntentWithSignals(old, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if tierGap != tierOpen {
		t.Fatalf("non-actionable gap changed fair tier: open=%d gap=%d", tierOpen, tierGap)
	}
}
