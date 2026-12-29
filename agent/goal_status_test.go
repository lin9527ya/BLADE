package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// TestGoalStatusSurfacesAcceptanceAndStarving: goal_status is the structured
// "what is still missing" query; it must report the acceptance text, the
// starving flag and no-yield branch counts instead of only node state.
func TestGoalStatusSurfacesAcceptanceAndStarving(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	// Exercise the tool payload path directly (set_goals is main-agent bound).
	goalControl := tools.goalStatus()
	_ = goalControl
	goalID, err := tools.addOneGoal(goalItem{Text: "拿下后台", Acceptance: "给出可复现的管理员登录 PoC（请求+响应）"})
	if err != nil || goalID <= 0 {
		t.Fatalf("addOneGoal: %v %v", err, goalID)
	}
	goal, err := ts.GetNode(goalID)
	if err != nil || goal == nil {
		t.Fatalf("goal read: %v", err)
	}
	// An aged, open, zero-yield branch makes the goal starving.
	if _, err := ts.AddIntent(map[string]any{"summary": "跑偏分支"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	intents, _ := ts.ListByKindState(db.KindIntent, "open", 5)
	if len(intents) == 0 {
		t.Fatal("no open intent")
	}
	if err := ts.Link(goal.ID, db.RelSpawns, intents[0].ID); err != nil {
		t.Fatal(err)
	}
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal.ID); err != nil {
		t.Fatal(err)
	}

	statusOut := callTool(t, tools.PlannerTools(), "goal_status", fmt.Sprintf(`{"goal_id":%d}`, goal.ID))
	var res struct {
		Goals []map[string]any `json:"goals"`
	}
	if err := json.Unmarshal([]byte(statusOut), &res); err != nil || len(res.Goals) != 1 {
		t.Fatalf("goal_status: %v\n%s", err, statusOut)
	}
	row := res.Goals[0]
	if row["acceptance"] == nil || !strings.Contains(row["acceptance"].(string), "可复现") {
		t.Fatalf("acceptance missing: %+v", row)
	}
	if row["starving"] != true {
		t.Fatalf("aged zero-yield goal must report starving: %+v", row)
	}
	if row["direct_no_yield"] == nil || row["direct_no_yield"].(float64) < 1 {
		t.Fatalf("direct_no_yield missing: %+v", row)
	}
}

// TestAddIntentUnlinkedReasonSharedQuota verifies that declared unlinked intents
// (exploration/seed/human_direct) share the bounded quota max(6, workers*2) while
// open goals exist, and cleanup stays exempt from the quota and unlinked tracking.
func TestAddIntentUnlinkedReasonSharedQuota(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	tools.SetWorkerConcurrency(2) // shared cap = max(6, 2*2) = 6
	goal, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// Link the fixture seed so it does not count as unlinked.
	if err := ts.Link(goal, db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}
	for i, r := range []string{"exploration", "seed", "human_direct", "seed", "exploration", "human_direct"} {
		out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"无目标方向 %d","goal_unlinked_reason":%q}`, i, r))
		if !strings.HasPrefix(out, "intent created:") {
			t.Fatalf("%s intent rejected prematurely within cap=6: %s", r, out)
		}
	}
	overOut := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"第7条无目标方向","goal_unlinked_reason":"seed"}`)
	if !strings.HasPrefix(overOut, "intent created:") || !strings.Contains(overOut, "已放行入队") {
		t.Fatalf("7th unlinked intent should be accepted with soft advisory warning, got: %s", overOut)
	}
	// cleanup stays exempt from unlinked tracking and shared quota.
	out := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"清理遗留 webshell","goal_unlinked_reason":"cleanup"}`)
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("cleanup must stay exempt: %s", out)
	}
	cnt, err := ts.CountLiveUnlinkedDeclared()
	if err != nil {
		t.Fatal(err)
	}
	if cnt != 7 {
		t.Fatalf("CountLiveUnlinkedDeclared=%d, want 7 (cleanup excluded)", cnt)
	}
}
