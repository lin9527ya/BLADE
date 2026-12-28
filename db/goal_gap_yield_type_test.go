package db

import "testing"

// A capability goal is not fed by an info fact: offline audits used to clear
// starvation merely by writing confirmed info facts, so RCE goals never showed a
// gap while producing nothing capability-grade.
func TestCapabilityGoalStarvationRequiresCapabilityYield(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "离线源码审计", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "源码里找到一个 sink", "confidence": "observed", "evidence": "grep sink", "enables": []string{"info"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.OpenGoalGapIDs(8)
	if err != nil || len(gaps) != 1 || gaps[0] != goal {
		t.Fatalf("info yield must not clear capability starvation: gaps=%v err=%v", gaps, err)
	}
	// A worker-authored access label is only a clue, not capability evidence.
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "浏览器可访问站点", "confidence": "observed", "evidence": "playwright 200", "enables": []string{"access"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	if gaps, err = s.OpenGoalGapIDs(8); err != nil || len(gaps) != 1 {
		t.Fatalf("access-tagged fact must not clear capability starvation: gaps=%v err=%v", gaps, err)
	}
	// A real active foothold clears it.
	fh, err := s.AddNode(KindFoothold, map[string]any{"summary": "web01 shell"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, fh); err != nil {
		t.Fatal(err)
	}
	if gaps, err = s.OpenGoalGapIDs(8); err != nil || len(gaps) != 0 {
		t.Fatalf("active foothold yield should clear capability starvation: gaps=%v err=%v", gaps, err)
	}
}

// A confirmed high/critical finding is capability-grade progress and clears a
// capability goal's starvation.
func TestCapabilityGoalStarvationClearedByConfirmedHighFinding(t *testing.T) {
	d, s := intentLeaseFixture(t)
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	goal, err := s.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "利用链验证", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	if gaps, err := s.OpenGoalGapIDs(8); err != nil || len(gaps) != 1 {
		t.Fatalf("aged zero-yield capability goal should starve: gaps=%v err=%v", gaps, err)
	}
	finding, err := s.AddNode(KindFinding, map[string]any{"summary": "RCE confirmed", "severity": "high"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO findings(task_id,node_id,evidence,status,severity) VALUES($1,$2,'proof','confirmed','high')`, taskID, finding); err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, finding); err != nil {
		t.Fatal(err)
	}
	if gaps, err := s.OpenGoalGapIDs(8); err != nil || len(gaps) != 0 {
		t.Fatalf("confirmed high finding should clear capability starvation: gaps=%v err=%v", gaps, err)
	}
}

// For a starving capability goal, prefer candidates that actually declare
// capability produces when at least one exists; an info-only intent does not
// drain the GoalDemand bonus away from capability-producing work.
func TestGoalDemandBonusOnlyForCapabilityCandidates(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	capIntent, err := s.AddIntentGraph(map[string]any{
		"summary": "利用链验证", "goal_id": goal,
		"contract": map[string]any{"produces": []string{"rce"}},
	}, 5, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	infoIntent, err := s.AddIntentGraph(map[string]any{
		"summary": "离线源码审计", "goal_id": goal,
		"contract": map[string]any{"produces": []string{"info"}},
	}, 5, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	sig, err := s.IntentDispatchSignals([]int64{capIntent, infoIntent}, map[int64]string{capIntent: "r1", infoIntent: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if !sig.GoalDemand[capIntent] {
		t.Fatalf("capability-declared candidate should be demandable: %+v", sig.GoalDemand)
	}
	if sig.GoalDemand[infoIntent] {
		t.Fatalf("info-only candidate must not drain goal gap when capability candidate exists: %+v", sig.GoalDemand)
	}
	if !sig.ActionableGoalGap || sig.GoalGapCount != 1 {
		t.Fatalf("gap=%d actionable=%v", sig.GoalGapCount, sig.ActionableGoalGap)
	}
}

// An unverified goal label loses every goal-derived signal: no GoalOpen +40,
// no tier shift, no stale/demand bonus.
func TestUnverifiedGoalLinkLosesGoalSignals(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntentGraph(map[string]any{"summary": "分支", "goal_id": goal}, 5, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}}); err != nil {
		t.Fatal(err)
	}
	unverified, err := s.AddIntentGraph(map[string]any{
		"summary": "贴标签离线审计", "goal_id": goal, "goal_link_verified": false,
		"contract": map[string]any{"produces": []string{"rce"}},
	}, 5, nil, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := s.IntentDispatchSignals([]int64{unverified}, map[int64]string{unverified: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if sig.GoalOpen[unverified] {
		t.Fatalf("unverified goal link must not get GoalOpen (+40): %+v", sig.GoalOpen)
	}
	if !sig.GoalLinkUnverified[unverified] {
		t.Fatalf("unverified flag missing: %+v", sig.GoalLinkUnverified)
	}
	if sig.GoalDemand[unverified] || sig.GoalStale[unverified] {
		t.Fatalf("unverified link must not get demand/stale: %+v %+v", sig.GoalDemand, sig.GoalStale)
	}
}
