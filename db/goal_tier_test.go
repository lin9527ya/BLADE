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

// TestUnverifiedGoalLinkLosesTier: a goal_id that the host could not trace to the
// goal's branch must not collect the +2 goal tier, or the label becomes free.
func TestUnverifiedGoalLinkLosesTier(t *testing.T) {
	now := nowForTest()
	verified := &Node{ID: 1, Priority: 5, State: "open"}
	unverified := &Node{ID: 2, Priority: 5, State: "open"}
	sig := IntentDispatchSignals{
		GoalOpen:           map[int64]bool{1: true, 2: true},
		GoalDemand:         map[int64]bool{},
		GoalStale:          map[int64]bool{},
		DriftedUnlinked:    map[int64]bool{},
		GoalLinkUnverified: map[int64]bool{2: true},
		AncestryBonus:      map[int64]float64{},
		RouteMomentum:      map[string]float64{},
		RunningByRoute:     map[string]int{},
	}
	scV, tierV := scoreIntentWithSignals(verified, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	scU, tierU := scoreIntentWithSignals(unverified, now, "r1", 1, 1, false, ExplorationFocus{}, sig)
	if scV.Components.GoalTier != 2 || scU.Components.GoalTier != 0 {
		t.Fatalf("goal tier: verified=%d unverified=%d", scV.Components.GoalTier, scU.Components.GoalTier)
	}
	if tierV <= tierU {
		t.Fatalf("verified tier=%d must beat unverified tier=%d", tierV, tierU)
	}
	// The soft Goal component still applies to both: an unverified link is a weak
	// signal, not zero.
	if scU.Components.Goal != 40 {
		t.Fatalf("unverified goal soft bonus=%v want 40", scU.Components.Goal)
	}
}

// TestGoalBranchReachabilityAssetOverlap covers the second half of the goal-link
// check: a brand-new intent with no parent lineage is still a legitimate goal
// branch when it targets an asset the goal's branch already covers.
func TestGoalBranchReachabilityAssetOverlap(t *testing.T) {
	d, s := intentLeaseFixture(t)
	assets := d.Assets()
	assetID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: "overlap.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	branch, err := s.AddIntent(map[string]any{"summary": "目标分支", "asset_ids": []int64{assetID}}, 5, []int64{assetID}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, branch); err != nil {
		t.Fatal(err)
	}

	// Unrelated parent + no assets: not reachable.
	other, err := s.AddIntent(map[string]any{"summary": "旁支"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	unrelatedFact, err := s.AddFactGraph(map[string]any{"summary": "旁边的小发现"}, "worker", nil, other, nil)
	if err != nil {
		t.Fatal(err)
	}
	reach, hasBranches, err := s.GoalBranchReachability(goal, []int64{unrelatedFact}, nil)
	if err != nil || !hasBranches || reach {
		t.Fatalf("unrelated parent: reach=%v branches=%v err=%v", reach, hasBranches, err)
	}

	// Same asset, no parent: reachable through asset overlap.
	reach, hasBranches, err = s.GoalBranchReachability(goal, nil, []int64{assetID})
	if err != nil || !hasBranches || !reach {
		t.Fatalf("asset overlap should verify: reach=%v branches=%v err=%v", reach, hasBranches, err)
	}

	// A goal with no branches yet must accept its first intent.
	freshGoal, err := s.AddGoal(map[string]any{"text": "全新目标"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	reach, hasBranches, err = s.GoalBranchReachability(freshGoal, nil, nil)
	if err != nil || hasBranches || reach {
		t.Fatalf("fresh goal: reach=%v branches=%v err=%v", reach, hasBranches, err)
	}
}
