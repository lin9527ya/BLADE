package db

import (
	"encoding/json"
	"testing"
	"time"
)

func TestFocusWorkCountsMatchesRoutesAndAssets(t *testing.T) {
	_, s := intentLeaseFixture(t)
	focus := ExplorationFocus{
		Mode:          ExploreModeDeepen,
		FocusRoutes:   []string{"Admin-RCE"},
		FocusAssetIDs: []int64{42},
	}

	if _, err := s.AddIntent(map[string]any{"summary": "open route work", "risk_area": "admin-rce"}, 6, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	running, err := s.AddIntent(map[string]any{"summary": "running route work", "contract": map[string]any{"route": "ADMIN-RCE"}}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimIntent(running, "worker#focus", IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim running focus intent: %v %v", ok, err)
	}
	if _, err := s.AddIntent(map[string]any{"summary": "asset work", "asset_ids": []int64{99, 42}}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntent(map[string]any{"summary": "other route", "risk_area": "recon"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	done, err := s.AddIntent(map[string]any{"summary": "finished focus work", "risk_area": "admin-rce"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(done, "done"); err != nil {
		t.Fatal(err)
	}

	counts, err := s.FocusWorkCounts(focus)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Open != 2 || counts.Running != 1 {
		t.Fatalf("counts=%+v want open=2 running=1", counts)
	}

	empty, err := s.FocusWorkCounts(ExplorationFocus{Mode: ExploreModeDeepen})
	if err != nil || empty != (FocusWorkCounts{}) {
		t.Fatalf("focus without targets counts=%+v err=%v", empty, err)
	}
	if none, err := s.FocusWorkCounts(ExplorationFocus{Mode: ExploreModeDeepen, FocusRoutes: []string{"nope"}}); err != nil || none != (FocusWorkCounts{}) {
		t.Fatalf("unmatched focus counts=%+v err=%v", none, err)
	}
}

func TestBatchUpdateIntentsRetireVsParkAndAutoUnparkGoalPriority(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goalID, err := s.AddGoal(map[string]any{"text": "拿下后台管理员权限"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	goalParked, err := s.AddIntentGraph(map[string]any{"summary": "goal parked", "goal_id": goalID}, 5, nil, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	exploreParked, err := s.AddIntent(map[string]any{"summary": "explore parked", "goal_unlinked_reason": "exploration"}, 8, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	retiredID, err := s.AddIntent(map[string]any{"summary": "stale retired branch"}, 9, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.BatchUpdateIntents("retire obsolete and park peripheral", []ReprioritizeIntentUpdate{
		{IntentID: goalParked, Action: "park"},
		{IntentID: exploreParked, Action: "park"},
		{IntentID: retiredID, Action: "retire"},
	}); err != nil {
		t.Fatal(err)
	}

	rn, err := s.GetNode(retiredID)
	if err != nil || rn == nil || rn.State != "paused" {
		t.Fatalf("retired intent should be paused, got %+v err=%v", rn, err)
	}
	var rp map[string]any
	if err := json.Unmarshal(rn.Payload, &rp); err != nil {
		t.Fatal(err)
	}
	if rp["park_reason"] != ParkReasonRetired {
		t.Fatalf("retired park_reason=%v want %q", rp["park_reason"], ParkReasonRetired)
	}

	// Open-goal-linked parked branch must recover ahead of higher-priority unlinked exploration.
	first, err := s.AutoUnparkDeferred(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0] != goalParked {
		t.Fatalf("AutoUnparkDeferred(1)=%v want [%d]", first, goalParked)
	}

	// Remaining parked exploration recovers, while retired intent stays untouched.
	second, err := s.AutoUnparkDeferred(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0] != exploreParked {
		t.Fatalf("AutoUnparkDeferred(10)=%v want [%d]", second, exploreParked)
	}

	// Explicit resume revives retired intent back to open.
	if _, err := s.BatchUpdateIntents("explicit operator revive", []ReprioritizeIntentUpdate{{IntentID: retiredID, Action: "resume"}}); err != nil {
		t.Fatal(err)
	}
	revived, err := s.GetNode(retiredID)
	if err != nil || revived == nil || revived.State != "open" {
		t.Fatalf("explicit resume should reopen retired intent, got %+v err=%v", revived, err)
	}
}

func TestRenewExplorationFocusLease(t *testing.T) {
	d, s := intentLeaseFixture(t)
	if err := s.SetExplorationFocus(ExplorationFocus{
		Mode:        ExploreModeDeepen,
		FocusRoutes: []string{"rce"},
		FocusNote:   "deepen on rce",
	}); err != nil {
		t.Fatal(err)
	}
	staleAt := time.Now().Add(-8 * time.Minute).UTC().Format(time.RFC3339)
	if _, err := d.Exec(`UPDATE explorations SET exploration_focus = jsonb_set(exploration_focus, '{updated_at}', to_jsonb($2::text), true) WHERE id=$1`, s.expID, staleAt); err != nil {
		t.Fatal(err)
	}
	staleFocus, err := s.GetExplorationFocus()
	if err != nil {
		t.Fatal(err)
	}
	if age, ok := staleFocus.Age(time.Now()); !ok || age < 7*time.Minute {
		t.Fatalf("expected stale age >=7m, got ok=%v age=%v", ok, age)
	}
	if err := s.RenewExplorationFocusLease(); err != nil {
		t.Fatal(err)
	}
	renewed, err := s.GetExplorationFocus()
	if err != nil {
		t.Fatal(err)
	}
	if age, ok := renewed.Age(time.Now()); !ok || age > time.Minute {
		t.Fatalf("expected renewed age <1m, got ok=%v age=%v", ok, age)
	}
	if renewed.DeepenStartedAt == "" || renewed.DeepenStartedAt != staleFocus.DeepenStartedAt {
		t.Fatalf("RenewExplorationFocusLease must preserve DeepenStartedAt: got %q want %q", renewed.DeepenStartedAt, staleFocus.DeepenStartedAt)
	}
}

func TestConfirmedFindingSeverityRewardsAndExplorationCount(t *testing.T) {
	d, s := intentLeaseFixture(t)
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	goalID, err := s.AddGoal(map[string]any{"text": "验证高危突破"}, "planner")
	if err != nil {
		t.Fatal(err)
	}

	makeFindingChild := func(route, sev string) (parentIntent, childIntent int64) {
		pID, err := s.AddIntentGraph(map[string]any{"summary": "parent " + route, "risk_area": route, "goal_id": goalID}, 6, nil, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetNodeState(pID, "done"); err != nil {
			t.Fatal(err)
		}
		fNode, err := s.AddNode(KindFinding, map[string]any{"summary": sev + " vuln", "severity": sev}, 0, "confirmed", "worker", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Link(pID, RelYields, fNode); err != nil {
			t.Fatal(err)
		}
		fID, err := d.AddFinding(taskID, fNode, "test-vuln", sev+" vuln", sev, sev+" summary", "evidence", "worker", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetFindingStatus(fID, FindingConfirmed); err != nil {
			t.Fatal(err)
		}
		cID, err := s.AddIntentGraph(map[string]any{"summary": "follow " + sev, "risk_area": route, "goal_id": goalID}, 6, nil, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}, {From: fNode, Rel: RelDerivedFrom}})
		if err != nil {
			t.Fatal(err)
		}
		return pID, cID
	}

	_, highChild := makeFindingChild("rce", "high")
	_, medChild := makeFindingChild("upload", "medium")
	_, lowChild := makeFindingChild("info-leak", "low")

	signals, err := s.IntentDispatchSignals([]int64{highChild, medChild, lowChild}, map[int64]string{
		highChild: "rce",
		medChild:  "upload",
		lowChild:  "info-leak",
	})
	if err != nil {
		t.Fatal(err)
	}
	if signals.AncestryBonus[highChild] != 30 || signals.AncestryBonus[medChild] != 10 || signals.AncestryBonus[lowChild] != 0 {
		t.Fatalf("unexpected ancestry bonuses: %+v", signals.AncestryBonus)
	}
	if signals.RouteMomentum["rce"] != 15 || signals.RouteMomentum["upload"] != 0 || signals.RouteMomentum["info-leak"] != 0 {
		t.Fatalf("unexpected route momentum: %+v", signals.RouteMomentum)
	}

	scorecard, err := s.RouteScorecard(10)
	if err != nil {
		t.Fatal(err)
	}
	hints := map[string]string{}
	for _, st := range scorecard {
		hints[st.Route] = st.ROIHint
	}
	if hints["rce"] != "high_yield" || hints["upload"] != "" || hints["info-leak"] != "" {
		t.Fatalf("unexpected route scorecard ROI hints: %+v", hints)
	}

	// CountClaimableUnlinkedExploration counts only open unlinked exploration intents.
	if _, err := s.AddIntent(map[string]any{"summary": "open explore 1", "goal_unlinked_reason": "exploration"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	claimedExp, err := s.AddIntent(map[string]any{"summary": "running explore", "goal_unlinked_reason": "exploration"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimIntent(claimedExp, "worker#exp", IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim exploration intent: %v %v", ok, err)
	}
	pausedExp, err := s.AddIntent(map[string]any{"summary": "paused explore", "goal_unlinked_reason": "exploration"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BatchUpdateIntents("park explore", []ReprioritizeIntentUpdate{{IntentID: pausedExp, Action: "park"}}); err != nil {
		t.Fatal(err)
	}
	cnt, err := s.CountClaimableUnlinkedExploration()
	if err != nil {
		t.Fatal(err)
	}
	if cnt != 1 {
		t.Fatalf("CountClaimableUnlinkedExploration() = %d, want 1", cnt)
	}
}

func TestRouteMomentumFiveConsecutiveEmptyOverridesBreakthrough(t *testing.T) {
	d, s := intentLeaseFixture(t)
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	goalID, err := s.AddGoal(map[string]any{"text": "验证连败冷却"}, "planner")
	if err != nil {
		t.Fatal(err)
	}

	// Route earns one early confirmed high finding (+80 route momentum).
	winIntent, err := s.AddIntentGraph(map[string]any{"summary": "initial hit", "risk_area": "hot-chain", "goal_id": goalID}, 7, nil, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(winIntent, "done"); err != nil {
		t.Fatal(err)
	}
	fNode, err := s.AddNode(KindFinding, map[string]any{"summary": "early rce", "severity": "high"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(winIntent, RelYields, fNode); err != nil {
		t.Fatal(err)
	}
	fID, err := d.AddFinding(taskID, fNode, "rce", "early rce", "high", "summary", "evidence", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetFindingStatus(fID, FindingConfirmed); err != nil {
		t.Fatal(err)
	}

	pending, err := s.AddIntentGraph(map[string]any{"summary": "next hot step", "risk_area": "hot-chain", "goal_id": goalID}, 7, nil, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}

	addEmptyRun := func(state string, i int) {
		t.Helper()
		id, err := s.AddIntentGraph(map[string]any{"summary": "empty", "risk_area": "hot-chain", "goal_id": goalID}, 7, nil, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetNodeState(id, state); err != nil {
			t.Fatal(err)
		}
		// Keep ordering strictly after pending and earlier runs via id order (auto-increment).
		_ = i
	}

	// 4 consecutive empty runs must NOT trigger cooling yet (threshold is 5).
	addEmptyRun("no_output", 1)
	addEmptyRun("negative", 2)
	addEmptyRun("exhausted", 3)
	addEmptyRun("no_output", 4)
	sig4, err := s.IntentDispatchSignals([]int64{pending}, map[int64]string{pending: "hot-chain"})
	if err != nil {
		t.Fatal(err)
	}
	if sig4.RouteMomentum["hot-chain"] != 15 {
		t.Fatalf("after 4 empties expected +15 gentle momentum, got %v", sig4.RouteMomentum["hot-chain"])
	}

	// 5th consecutive empty run must NOT apply automatic negative cooling (-40 removed to preserve deep autonomy).
	addEmptyRun("no_output", 5)
	sig5, err := s.IntentDispatchSignals([]int64{pending}, map[int64]string{pending: "hot-chain"})
	if err != nil {
		t.Fatal(err)
	}
	if sig5.RouteMomentum["hot-chain"] != 15 {
		t.Fatalf("after 5 consecutive empties expected gentle +15 (no negative penalty), got %v", sig5.RouteMomentum["hot-chain"])
	}
}

func TestFocusWorkCountsIncludesWaiting(t *testing.T) {
	_, s := intentLeaseFixture(t)
	focus := ExplorationFocus{Mode: ExploreModeDeepen, FocusRoutes: []string{"waiting-route"}}
	id, err := s.AddIntent(map[string]any{"summary": "waiting focus branch", "risk_area": "waiting-route"}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(id, StateIntentWaiting); err != nil {
		t.Fatal(err)
	}
	counts, err := s.FocusWorkCounts(focus)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Open != 0 || counts.Running != 0 || counts.Waiting != 1 {
		t.Fatalf("counts=%+v want waiting=1", counts)
	}
}
