package db

import "testing"

func TestComputeIntentDedupKeyPreservesDistinctHypotheses(t *testing.T) {
	baseAnchors := []int64{20, 10}
	edges := []IntentEdge{{From: 5, Rel: RelDerivedFrom}}

	sqli := map[string]any{
		"summary": "测试 /api/users 接口的 SQL 注入",
		"route":   "api/users",
		"goal_id": 1,
	}
	idor := map[string]any{
		"summary": "测试 /api/users 接口的 IDOR 越权读取",
		"route":   "api/users",
		"goal_id": 1,
	}
	kSQLi := ComputeIntentDedupKey(sqli, baseAnchors, edges)
	kIDOR := ComputeIntentDedupKey(idor, baseAnchors, edges)
	if kSQLi == "" || kIDOR == "" {
		t.Fatalf("expected non-empty dedup keys, got %q / %q", kSQLi, kIDOR)
	}
	if kSQLi == kIDOR {
		t.Fatalf("distinct attack hypotheses on same endpoint MUST NOT collide: %q", kSQLi)
	}

	// Same direction with reversed anchor order & minor punctuation differences MUST coalesce.
	sqliDup := map[string]any{
		"summary": "  测试 /api/users 接口的 SQL 注入！ ",
		"route":   "API/USERS",
		"goal_id": 1,
	}
	kDup := ComputeIntentDedupKey(sqliDup, []int64{10, 20}, edges)
	if kDup != kSQLi {
		t.Fatalf("expected identical direction with cosmetic diff to coalesce: %q != %q", kDup, kSQLi)
	}

	// New parent evidence MUST yield a fresh key.
	kNewParent := ComputeIntentDedupKey(sqli, baseAnchors, []IntentEdge{{From: 99, Rel: RelDerivedFrom}})
	if kNewParent == kSQLi {
		t.Fatalf("new parent fact should produce a distinct dedup key")
	}

	// Verification re-test MUST yield a fresh key.
	sqliVerify := map[string]any{
		"summary":      "测试 /api/users 接口的 SQL 注入",
		"route":        "api/users",
		"goal_id":      1,
		"verification": true,
	}
	if ComputeIntentDedupKey(sqliVerify, baseAnchors, edges) == kSQLi {
		t.Fatalf("verification re-test should not collide with ordinary exploration")
	}

	// Explicit escape hatch allow_duplicate=true MUST bypass dedup completely.
	sqliForced := map[string]any{
		"summary":         "测试 /api/users 接口的 SQL 注入",
		"route":           "api/users",
		"goal_id":         1,
		"allow_duplicate": true,
	}
	if got := ComputeIntentDedupKey(sqliForced, baseAnchors, edges); got != "" {
		t.Fatalf("allow_duplicate=true must return empty dedup key, got %q", got)
	}
}

func TestAddIntentGraphDedupCoalescesLiveOnlyAndAllowsRetestAfterDone(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })

	tk, err := d.CreateTask("dedup-test", "verify dedup", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(tk.ID) })
	es := d.Exploration(tk.ExplorationID)

	id1, dup1, err := es.AddIntentGraphDedup(map[string]any{
		"summary": "测试 /admin/export 接口权限绕过",
		"route":   "admin/export",
	}, 5, nil, "planner", nil)
	if err != nil || dup1 || id1 <= 0 {
		t.Fatalf("first add: id=%d dup=%v err=%v", id1, dup1, err)
	}

	// Same live direction should coalesce and raise priority 5 -> 8.
	id2, dup2, err := es.AddIntentGraphDedup(map[string]any{
		"summary": "测试 /admin/export 接口权限绕过！",
		"route":   "ADMIN/EXPORT",
	}, 8, nil, "planner", nil)
	if err != nil || !dup2 || id2 != id1 {
		t.Fatalf("second live add should coalesce to %d: got id=%d dup=%v err=%v", id1, id2, dup2, err)
	}
	n, err := es.GetNode(id1)
	if err != nil || n == nil || n.Priority != 8 {
		t.Fatalf("expected coalesced intent priority raised to 8, got %+v err=%v", n, err)
	}

	// Distinct hypothesis on same route MUST create a second intent.
	idOther, dupOther, err := es.AddIntentGraphDedup(map[string]any{
		"summary": "测试 /admin/export 参数 CSV 注入",
		"route":   "admin/export",
	}, 6, nil, "planner", nil)
	if err != nil || dupOther || idOther == id1 {
		t.Fatalf("distinct hypothesis should not coalesce: id=%d dup=%v err=%v", idOther, dupOther, err)
	}

	// Once id1 finishes, re-adding the same direction MUST be allowed.
	if _, err := d.Exec(`UPDATE exploration_nodes SET state='done' WHERE id=$1`, id1); err != nil {
		t.Fatal(err)
	}
	id3, dup3, err := es.AddIntentGraphDedup(map[string]any{
		"summary": "测试 /admin/export 接口权限绕过",
		"route":   "admin/export",
	}, 7, nil, "planner", nil)
	if err != nil || dup3 || id3 == id1 {
		t.Fatalf("completed intent must not block re-exploration: id=%d dup=%v err=%v", id3, dup3, err)
	}
}
