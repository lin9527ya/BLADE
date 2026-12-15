package db

import "testing"

// ActiveGoalID should prefer an unblocked goal that still lacks real capability
// evidence, then the goal with more live work. The webshell post-step (blocked
// or with fewer live branches) must not displace the primary RCE goal.
func TestActiveGoalIDPrefersCapabilityGapWithLiveWork(t *testing.T) {
	_, s := intentLeaseFixture(t)
	rce, err := s.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	shell, err := s.AddGoal(map[string]any{"text": "落地一个隐蔽 webshell 后门"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := s.AddIntentGraph(map[string]any{"summary": "rce branch", "goal_id": rce}, 5, nil, "planner", []IntentEdge{{From: rce, Rel: RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}
	last, err := s.AddIntentGraph(map[string]any{"summary": "webshell branch", "goal_id": shell}, 5, nil, "planner", []IntentEdge{{From: shell, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	// Make the webshell goal the most recently touched row.
	if _, err := s.db.Exec(`UPDATE exploration_nodes SET updated_at = now() + interval '1 minute' WHERE id=$1`, last); err != nil {
		t.Fatal(err)
	}
	if got := s.ActiveGoalID(); got != rce {
		t.Fatalf("ActiveGoalID=%d want primary RCE goal %d", got, rce)
	}
	// Once the webshell goal is blocked by its prerequisite, it must never win.
	if err := s.SetGoalPrerequisite(shell, rce); err != nil {
		t.Fatal(err)
	}
	if got := s.ActiveGoalID(); got != rce {
		t.Fatalf("blocked post-step goal must not be active: got %d want %d", got, rce)
	}
}
