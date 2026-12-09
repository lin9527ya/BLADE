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
