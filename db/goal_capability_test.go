package db

import "testing"

// Info facts and worker-authored capability labels are clues; only active
// foothold/credential nodes or confirmed high/critical findings clear a
// capability goal's functional gap.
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
	if cp[goal].InfoFacts != 1 || cp[goal].ClueFacts != 0 {
		t.Fatalf("info fact should be counted as info clue only: %+v", cp[goal])
	}
	// A worker-authored `access` label on a reachability observation is a clue,
	// not capability progress: it used to clear the gap for an RCE goal.
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "浏览器可过 Cloudflare 挑战访问站点", "confidence": "observed", "evidence": "playwright title=Home",
		"enables": []string{"access"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	cp, err = s.GoalCapabilityProgress([]int64{goal})
	if err != nil || !cp[goal].Gap || cp[goal].ClueFacts != 1 {
		t.Fatalf("access-tagged fact must stay a clue, not clear gap: %+v err=%v", cp[goal], err)
	}
	// A real active foothold node clears the gap.
	fh, err := s.AddNode(KindFoothold, map[string]any{"summary": "web01 shell"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, fh); err != nil {
		t.Fatal(err)
	}
	cp, err = s.GoalCapabilityProgress([]int64{goal})
	if err != nil || cp[goal].Gap || cp[goal].Footholds != 1 {
		t.Fatalf("active foothold should clear capability gap: %+v err=%v", cp[goal], err)
	}
	board, err := s.GoalBoardFor(t.Context(), goal, 20)
	if err != nil || board == nil || !board.RequiresCapability || board.CapabilityGap || board.Capabilities["foothold"] != 1 {
		t.Fatalf("board capability progress=%+v err=%v", board, err)
	}
}

func TestCapabilityGoalDetectionExcludesCleanupPostSteps(t *testing.T) {
	for _, text := range []string{"拿到 RCE 并执行 id/whoami", "获取服务器权限", "劫持 cookie 接管管理员账号"} {
		if !GoalRequiresCapabilityEvidence(text) {
			t.Fatalf("%q should require capability evidence", text)
		}
	}
	for _, text := range []string{"获取权限后的清理痕迹", "确认是否存在上传点", "检查登录接口 cookie 属性与 session 配置"} {
		if GoalRequiresCapabilityEvidence(text) {
			t.Fatalf("%q should not require capability evidence", text)
		}
	}
}

func TestMediumConfirmedFindingProvesGeneralImpactGoalButNotRCEGoal(t *testing.T) {
	d, s := intentLeaseFixture(t)
	idorGoal, err := s.AddGoal(map[string]any{"text": "越权访问其他用户敏感数据"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	rceGoal, err := s.AddGoal(map[string]any{"text": "拿到 RCE 并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	medFinding, err := s.AddNode(KindFinding, map[string]any{
		"summary":   "订单接口中危越权",
		"vulnclass": "idor",
		"severity":  "medium",
	}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO findings(task_id,exploration_id,node_id,vulnclass,name,severity,summary,evidence,status,confidence)
VALUES($1,$2,$3,'idor','订单越权','medium','订单越权','HTTP 200 user2 order','confirmed','high')`, taskID, s.expID, medFinding); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(idorGoal, medFinding, "已实证中危越权读取他人数据"); err != nil {
		t.Fatalf("medium confirmed finding should prove non-RCE impact goal, got err=%v", err)
	}
	if _, err := s.ProveGoal(rceGoal, medFinding, "尝试用中危越权证明 RCE"); err == nil {
		t.Fatalf("medium finding must still be rejected for explicit RCE goal")
	}
}
