package db

import "testing"

// Info facts are clues; only access/credential/foothold (or high findings)
// clear a capability goal's functional gap.
func TestGoalCapabilityProgressIgnoresInfo(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿到 RCE 并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "测试上传链 RCE", "goal_id": goal}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	infoFact, err := s.AddFactGraph(map[string]any{
		"summary": "发现上传入口", "confidence": "observed", "evidence": "GET /upload 200",
		"enables": []string{"info"},
	}, "worker", nil, intent, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = infoFact
	cp, err := s.GoalCapabilityProgress([]int64{goal})
	if err != nil {
		t.Fatal(err)
	}
	if !cp[goal].RequiresCapability || !cp[goal].Gap {
		t.Fatalf("info-only capability goal should have gap: %+v", cp[goal])
	}
	if cp[goal].Capabilities["info"] != 0 {
		t.Fatalf("info must not count as capability progress: %+v", cp[goal])
	}
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "拿到低权限会话", "confidence": "observed", "evidence": "id -> uid=33(www-data)",
		"enables": []string{"access"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	cp, err = s.GoalCapabilityProgress([]int64{goal})
	if err != nil || cp[goal].Gap || cp[goal].Capabilities["access"] != 1 {
		t.Fatalf("access should clear capability gap: %+v err=%v", cp[goal], err)
	}
	board, err := s.GoalBoardFor(t.Context(), goal, 20)
	if err != nil || board == nil || !board.RequiresCapability || board.CapabilityGap || board.Capabilities["access"] != 1 {
		t.Fatalf("board capability progress=%+v err=%v", board, err)
	}
}

func TestCapabilityGoalDetectionExcludesCleanupPostSteps(t *testing.T) {
	for _, text := range []string{"拿到 RCE 并执行 id/whoami", "获取服务器权限"} {
		if !GoalRequiresCapabilityEvidence(text) {
			t.Fatalf("%q should require capability evidence", text)
		}
	}
	for _, text := range []string{"获取权限后的清理痕迹", "确认是否存在上传点"} {
		if GoalRequiresCapabilityEvidence(text) {
			t.Fatalf("%q should not require capability evidence", text)
		}
	}
}
