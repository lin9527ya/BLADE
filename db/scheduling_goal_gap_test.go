package db

import (
	"testing"
	"time"
)

func nowForTest() time.Time { return time.Now() }

func TestRouteASchedulingRespectsExplicitPriorityOverHeuristics(t *testing.T) {
	now := nowForTest()
	p9 := &Node{ID: 3, Priority: 9, State: "open"}
	p7 := &Node{ID: 4, Priority: 7, State: "open"}
	sc9 := scoreIntentRouteA(p9, now, "r1", 1, 1, false)
	sc7 := scoreIntentRouteA(p7, now, "r2", 1, 1, false)
	if sc9.Score <= sc7.Score {
		t.Fatalf("P9 must strictly outrank P7 under Route A: p9=%.1f p7=%.1f", sc9.Score, sc7.Score)
	}
	if BreadthReserveSlots(4) != 0 {
		t.Fatalf("Route A must not reserve breadth slots behind Planner's back")
	}
}
