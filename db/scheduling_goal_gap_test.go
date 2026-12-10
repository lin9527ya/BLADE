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

func TestBreadthReservationDoesNotStealGoalGapSlot(t *testing.T) {
	head := &Node{ID: 1, Priority: 8, State: "open"}
	unlinked := &Node{ID: 2, Priority: 6, State: "open"}
	linked := &Node{ID: 3, Priority: 5, State: "open"}
	head.Schedule = &IntentScheduleExplanation{}
	unlinked.Schedule = &IntentScheduleExplanation{}
	linked.Schedule = &IntentScheduleExplanation{}
	routes := map[int64]string{1: "dominant", 2: "side", 3: "side2"}
	signals := IntentDispatchSignals{
		RunningByRoute: map[string]int{"dominant": 3},
		RouteMomentum:  map[string]float64{},
		GoalGapCount:   1,
		GoalDemand:     map[int64]bool{3: true},
	}
	ranked := []*Node{head, unlinked, linked}
	out := applyBreadthSlotReservation(ranked, routes, signals, 4)
	if out[0].ID != 3 {
		t.Fatalf("goal-gap candidate should be promoted, got %d", out[0].ID)
	}
	signals.GoalDemand = map[int64]bool{}
	out = applyBreadthSlotReservation(ranked, routes, signals, 4)
	if out[0].ID != 1 {
		t.Fatalf("unlinked candidate must not steal goal-gap slot, got %d", out[0].ID)
	}
}

func nowForTest() time.Time { return time.Now() }

// TestGoalRelevanceMovesTierNotJustScore locks the core anti-drift mechanism: a
// goal-linked intent must be able to cross a tier boundary against a higher
// self-assigned priority, and a drifted branch must lose a tier while a goal
// starves. priority is planner-self-assigned, so score-only goal bonuses can
// never beat it in practice.
func TestGoalRelevanceMovesTierNotJustScore(t *testing.T) {
	now := nowForTest()
	linked := &Node{ID: 1, Priority: 5, State: "open"}
	unlinked := &Node{ID: 2, Priority: 6, State: "open"}
	sig := IntentDispatchSignals{
		GoalOpen:        map[int64]bool{1: true},
		GoalDemand:      map[int64]bool{},
		GoalStale:       map[int64]bool{},
		DriftedUnlinked: map[int64]bool{2: true},
		AncestryBonus:   map[int64]float64{},
		RouteMomentum:   map[string]float64{},
		RunningByRoute:  map[string]int{},
	}
	scLinked, tierLinked := scoreIntentWithSignals(linked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	scUnlinked, tierUnlinked := scoreIntentWithSignals(unlinked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if tierLinked <= tierUnlinked {
		t.Fatalf("goal-linked P5 tier=%d must beat unlinked P6 tier=%d", tierLinked, tierUnlinked)
	}
	if scLinked.Components.GoalTier != 2 || scUnlinked.Components.GoalTier != 0 {
		t.Fatalf("goal tier components: linked=%d unlinked=%d", scLinked.Components.GoalTier, scUnlinked.Components.GoalTier)
	}

	// Once a goal starves, drift loses its tier and its lineage pull is halved
	// (but not zeroed: real side discoveries keep upside).
	sig.GoalGapCount = 1
	sig.AncestryBonus[2] = 140
	scDrift, tierDrift := scoreIntentWithSignals(unlinked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if scDrift.Components.GoalTier != -1 {
		t.Fatalf("drifted branch goal tier=%d want -1", scDrift.Components.GoalTier)
	}
	if scDrift.Components.YieldMomentum != 70 {
		t.Fatalf("drifted ancestry must be halved, got %v", scDrift.Components.YieldMomentum)
	}
	if tierDrift >= tierLinked {
		t.Fatalf("starving goal: drifted tier=%d must stay below linked tier=%d", tierDrift, tierLinked)
	}
	// Declared exploration is not drift and keeps full momentum.
	sig.DriftedUnlinked = map[int64]bool{}
	scDeclared, _ := scoreIntentWithSignals(unlinked, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if scDeclared.Components.YieldMomentum != 140 || scDeclared.Components.GoalTier != 0 {
		t.Fatalf("declared branch must keep momentum, got %+v", scDeclared.Components)
	}
}

// TestFairPromotionYieldsToStarvingGoal: a 30-minute-old unrelated branch used
// to earn the same +100 as a fully starved goal.
func TestFairPromotionYieldsToStarvingGoal(t *testing.T) {
	now := nowForTest()
	old := &Node{ID: 1, Priority: 5, State: "open", CreatedAt: now.Add(-45 * time.Minute)}
	sig := IntentDispatchSignals{
		GoalOpen: map[int64]bool{}, GoalDemand: map[int64]bool{}, GoalStale: map[int64]bool{},
		DriftedUnlinked: map[int64]bool{}, AncestryBonus: map[int64]float64{},
		RouteMomentum: map[string]float64{}, RunningByRoute: map[string]int{},
	}
	_, tierOpen := scoreIntentWithSignals(old, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	sig.GoalGapCount = 1
	sig.DriftedUnlinked[1] = true
	_, tierGap := scoreIntentWithSignals(old, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if tierGap >= tierOpen {
		t.Fatalf("starving goal must cancel fair promotion: open=%d gap=%d", tierOpen, tierGap)
	}
}
