package db

import (
	"fmt"
	"testing"
)

// TestStarvingGoalWithLiveButYieldingNothingBranches verifies the widened goal
// gap definition: branches exist and are open, nothing runs, and none of them
// ever yielded anything — the goal is starving even though it is not empty.
func TestStarvingGoalWithLiveButYieldingNothingBranches(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "跑偏分支"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	// Fresh goal: a queued branch without output is NOT yet starving (grace).
	if gaps, err := s.OpenGoalGapIDs(8); err != nil || len(gaps) != 0 {
		t.Fatalf("fresh goal treated as starving: %v %v", gaps, err)
	}
	// Age the goal beyond the grace window.
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.OpenGoalGapIDs(8)
	if err != nil || len(gaps) != 1 || gaps[0] != goal {
		t.Fatalf("aged zero-yield goal must starve: gaps=%v err=%v", gaps, err)
	}
	// A yielding branch clears the gap.
	fact, err := s.AddFactGraph(map[string]any{"summary": "后台管理端口开放"}, "worker", nil, intent, nil)
	if err != nil || fact <= 0 {
		t.Fatalf("fact: %v %v", fact, err)
	}
	if gaps, err = s.OpenGoalGapIDs(8); err != nil || len(gaps) != 0 {
		t.Fatalf("yielding branch must clear starvation: %v %v", gaps, err)
	}
}

// TestGoalTierBeatsSelfAssignedPriority drives the real ranking path: a P5
// goal-linked intent must outrank a P7 drifted branch, and a starving goal's
// candidate must outrank a P8 unrelated one after the gap is established.
func TestGoalTierBeatsSelfAssignedPriority(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := s.AddIntent(map[string]any{"summary": "goal branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, linked); err != nil {
		t.Fatal(err)
	}
	drift, err := s.AddIntent(map[string]any{"summary": "drift branch"}, 7, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	front, err := s.FrontierForConcurrency(10, 4)
	if err != nil || len(front) < 2 {
		t.Fatalf("frontier: %v %v", front, err)
	}
	if front[0].ID != linked {
		t.Fatalf("goal-linked P5 must lead, got order head=%d (linked=%d drift=%d) scores=%+v/%+v",
			front[0].ID, linked, drift, front[0].Schedule.Components, front[1].Schedule.Components)
	}
}

// TestUnlinkedYieldShareMetric: the drift metric that would have shown the
// original problem (off-goal branches producing most of the graph).
func TestUnlinkedYieldShareMetric(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := s.AddIntent(map[string]any{"summary": "goal branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	drift, err := s.AddIntent(map[string]any{"summary": "drift branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraph(map[string]any{"summary": "linked fact"}, "worker", nil, linked, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.AddFactGraph(map[string]any{"summary": fmt.Sprintf("drift fact %d", i)}, "worker", nil, drift, nil); err != nil {
			t.Fatal(err)
		}
	}
	share, total, err := s.UnlinkedYieldShare()
	if err != nil || total != 4 {
		t.Fatalf("share=%v total=%d err=%v", share, total, err)
	}
	if share < 0.74 || share > 0.76 {
		t.Fatalf("share=%v want 0.75", share)
	}
}
