package agent

import (
	"fmt"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

// drift 是结构漂移诊断：未关联目标的意图、无 live 意图的 open 目标、deepen
// 焦点年龄、候选/确认漏洞比。它只进 planner 视角，worker 视角不应看到。
func TestOverviewDriftSignalsExposeGoalAndFindingSkew(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("drift-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)
	tools := NewToolSet(ts, "planner")
	tools.SetTaskID(task.ID)

	if _, err := ts.AddGoal(map[string]any{"text": "尚未推进的目标"}, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddIntent(map[string]any{"summary": "未写 goal_id 的方向"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	confirmed, err := ts.AddNode(db.KindFinding, map[string]any{"summary": "confirmed vuln"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := ts.AddNode(db.KindFinding, map[string]any{"summary": "candidate vuln"}, 0, "open_proof_gap", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		node   int64
		status string
	}{{confirmed, db.FindingConfirmed}, {pending, db.FindingPending}} {
		if _, err := d.Exec(`INSERT INTO findings(task_id,node_id,evidence,status) VALUES($1,$2,'evidence',$3)`,
			task.ID, row.node, row.status); err != nil {
			t.Fatal(err)
		}
	}
	if err := ts.SetExplorationFocus(db.ExplorationFocus{
		Mode:        db.ExploreModeDeepen,
		FocusRoutes: []string{"hot-chain"},
		Reason:      "drift test",
		UpdatedAt:   time.Now().Add(-20 * time.Minute).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	view := tools.graphOverviewData()
	drift, _ := view["drift"].(map[string]any)
	if drift == nil {
		t.Fatalf("overview missing drift: %+v", view)
	}
	if got := drift["intents_without_goal"]; got != 1 {
		t.Fatalf("intents_without_goal=%v want 1", got)
	}
	if got := drift["open_goals_without_live_intent"]; got != 1 {
		t.Fatalf("open_goals_without_live_intent=%v want 1", got)
	}
	if drift["focus_mode"] != db.ExploreModeDeepen || drift["focus_age_min"] != 20 {
		t.Fatalf("focus drift=%+v", drift)
	}
	if drift["findings_candidate_total"] != 1 || drift["findings_confirmed_total"] != 1 || drift["candidate_confirmed_ratio"] != float64(1) {
		t.Fatalf("finding drift=%+v", drift)
	}

	worker := tools.graphOverviewDataForWorker()
	if _, ok := worker["drift"]; ok {
		t.Fatalf("worker overview leaked planner-only drift: %+v", worker["drift"])
	}
}
