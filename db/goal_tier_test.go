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

// TestHigherPriorityExplorationBeatsOrdinaryGoalLink: goal relevance is a soft
// score bonus, not an unconditional tier override. A P8 exploration branch must
// not be displaced by a P5 ordinary goal link (0.9.42/0.9.47 balance).
func TestHigherPriorityExplorationBeatsOrdinaryGoalLink(t *testing.T) {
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
	drift, err := s.AddIntent(map[string]any{"summary": "drift branch"}, 8, nil, "planner")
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
	if front[0].ID != drift {
		t.Fatalf("P8 exploration must lead over P5 ordinary goal link, got head=%d (linked=%d drift=%d) scores=%+v/%+v",
			front[0].ID, linked, drift, front[0].Schedule.Components, front[1].Schedule.Components)
	}
}

// TestVerifiedP8BranchStaysAboveLowerPriorityGoalBranch: the restored goal
// tier shift must not let a lower-priority verified branch outrank a genuine
// P8 verified branch — both get the same shift, so priority order is preserved.
func TestVerifiedP8BranchStaysAboveLowerPriorityGoalBranch(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(summary string, priority int) int64 {
		id, err := s.AddIntentGraph(map[string]any{
			"summary": summary, "goal_id": goal, "goal_link_verified": true,
		}, priority, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	low := mk("P5 verified goal branch", 5)
	high := mk("P8 verified goal branch", 8)
	front, err := s.FrontierForConcurrency(10, 4)
	if err != nil || len(front) < 2 {
		t.Fatalf("frontier: %v %v", front, err)
	}
	if front[0].ID != high {
		t.Fatalf("P8 verified goal branch must lead over P5 verified branch, got head=%d (high=%d low=%d) scores=%+v/%+v",
			front[0].ID, high, low, front[0].Schedule.Components, front[1].Schedule.Components)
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

// TestUnverifiedGoalLinkDoesNotMoveTier: goal_link_verified is a hard-cap
// eligibility signal now, not a scheduling tier bonus. Both links keep the soft
// +40 and neither gets a tier shift.
func TestUnverifiedGoalLinkDoesNotMoveTier(t *testing.T) {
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
	if scV.Components.GoalTier != 0 || scU.Components.GoalTier != 0 || tierV != tierU {
		t.Fatalf("goal link must not move tier: verified=%d/%d unverified=%d/%d", tierV, scV.Components.GoalTier, tierU, scU.Components.GoalTier)
	}
	if scV.Components.Goal != 40 || scU.Components.Goal != 40 {
		t.Fatalf("soft goal bonus: verified=%v unverified=%v", scV.Components.Goal, scU.Components.Goal)
	}
}

// TestGoalBranchReachabilityAssetOverlap covers the second half of the goal-link
// check: a brand-new intent with no parent lineage is still a legitimate goal
// branch when it targets an asset the goal's branch already covers.
func TestGoalBranchReachabilityAssetOverlap(t *testing.T) {
	d, s := intentLeaseFixture(t)
	assets := d.Assets()
	rootID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: "overlap.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	leafID, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: "leaf.overlap.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	branch, err := s.AddIntent(map[string]any{"summary": "目标分支", "asset_ids": []int64{rootID, leafID}}, 5, []int64{rootID, leafID}, "planner")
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

	// Same leaf asset, no parent: reachable through asset overlap.
	reach, hasBranches, err = s.GoalBranchReachability(goal, nil, []int64{leafID})
	if err != nil || !hasBranches || !reach {
		t.Fatalf("leaf asset overlap should verify: reach=%v branches=%v err=%v", reach, hasBranches, err)
	}

	// Task-root / apex asset overlap must NOT verify: every intent in a
	// single-site task anchors the root asset, so sharing one proves nothing.
	reach, hasBranches, err = s.GoalBranchReachability(goal, nil, []int64{rootID})
	if err != nil || !hasBranches || reach {
		t.Fatalf("root asset overlap must not verify: reach=%v branches=%v err=%v", reach, hasBranches, err)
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
