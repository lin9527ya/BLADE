package db

import (
	"testing"
)

func TestMobileAssistRequestsAndWaitingWakeup(t *testing.T) {
	d, es, expID := newWaitingFixture(t)

	// Create a dummy task referencing the exploration so FK on mobile_assist_requests succeeds.
	var taskID int64
	if err := d.QueryRow(`INSERT INTO tasks(description, goal, status, exploration_id) VALUES('app://demo', 'mobile test', 'running', $1) RETURNING id`, expID).Scan(&taskID); err != nil {
		t.Fatalf("insert test task: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID) })

	// 1) Create a waiting intent depending on mobile_auth:user_a (fact enables key).
	intentID, err := es.AddIntent(map[string]any{
		"summary":  "用 user_a 会话探测订单越权",
		"requires": []IntentRequirement{{Type: "fact", Key: "mobile_auth:user_a"}},
	}, 7, nil, "planner")
	if err != nil {
		t.Fatalf("AddIntent: %v", err)
	}
	node, err := es.GetNode(intentID)
	if err != nil || node == nil || node.State != "waiting" {
		t.Fatalf("expected intent to park in waiting state, got node=%+v err=%v", node, err)
	}

	// 2) Raise a mobile HITL assist ticket.
	created, err := d.CreateMobileAssistRequest(MobileAssistRequest{
		TaskID:       taskID,
		IntentID:     intentID,
		DeviceSerial: "emulator-5554",
		Reason:       "需要人工完成短信验证码登录账号 user_a",
		ScreenHash:   "s_abc1234567",
		Screenshot:   "assist_1.png",
		AccountLabel: "user_a",
	})
	if err != nil || created.ID <= 0 || created.Status != "pending" {
		t.Fatalf("CreateMobileAssistRequest failed: %+v err=%v", created, err)
	}
	if n := d.CountPendingMobileAssists(taskID); n != 1 {
		t.Fatalf("expected 1 pending assist, got %d", n)
	}

	list, err := d.ListMobileAssistRequests(taskID, "pending")
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("ListMobileAssistRequests unexpected: %+v err=%v", list, err)
	}

	// 3) Resolve ticket and publish confirmed Fact with enables=["mobile_auth:user_a"].
	resolved, err := d.ResolveMobileAssistRequest(taskID, created.ID, "resolved", "已完成登录", "auth_user_a")
	if err != nil || resolved.Status != "resolved" || resolved.SnapshotName != "auth_user_a" || resolved.ResolvedAt == nil {
		t.Fatalf("ResolveMobileAssistRequest failed: %+v err=%v", resolved, err)
	}
	if n := d.CountPendingMobileAssists(taskID); n != 0 {
		t.Fatalf("expected 0 pending assists after resolve, got %d", n)
	}

	_, awakened, err := es.AddFactGraphWake(map[string]any{
		"summary":    "操作者已完成 user_a 移动端验证并提取会话",
		"confidence": "observed",
		"evidence":   "HITL assist resolved + extract_session(user_a)",
		"polarity":   "positive",
		"enables":    []string{"mobile_auth:user_a"},
	}, "human", nil, 0, nil)
	if err != nil {
		t.Fatalf("AddFactGraphWake enables: %v", err)
	}
	if len(awakened) != 1 || awakened[0] != intentID {
		t.Fatalf("expected intent %d to awaken via AddFactGraphWake, got %v", intentID, awakened)
	}
	nodeAfter, _ := es.GetNode(intentID)
	if nodeAfter == nil || nodeAfter.State != "open" {
		t.Fatalf("expected intent state=open after awakening, got %+v", nodeAfter)
	}
}
