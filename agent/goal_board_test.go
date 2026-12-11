package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// goal_board is the planner's goal-scoped workspace: its default target is the
// active goal, and it must surface hypotheses, evidence and proof gaps without
// inventing a new node kind.
func TestGoalBoardShowsHypothesesEvidenceAndProofGaps(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goalID, err := tools.addOneGoal(goalItem{Text: "拿下后台", Acceptance: "给出可复现的管理员登录 PoC"})
	if err != nil || goalID <= 0 {
		t.Fatalf("addOneGoal: %v %v", err, goalID)
	}
	intentID, err := ts.AddIntent(map[string]any{
		"summary":        "测试 /login 的账号枚举",
		"hypothesis":     "登录失败回显可区分用户名",
		"stop_condition": "三种用户名的响应无稳定差异",
	}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goalID, db.RelSpawns, intentID); err != nil {
		t.Fatal(err)
	}
	factID, err := ts.AddFactGraph(map[string]any{
		"summary":    "登录失败响应存在稳定差异",
		"confidence": "observed",
		"evidence":   "user=admin 与 user=none 的响应时间差 180ms",
	}, "worker", nil, intentID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(factID, db.RelProves, goalID); err != nil {
		t.Fatal(err)
	}
	gapID, err := ts.AddNode(db.KindFinding, map[string]any{
		"summary": "疑似账号枚举",
		"closure": map[string]any{"outcome": "open_proof_gap", "proof_gap": "缺第二个账号的稳定对照"},
	}, 5, "open_proof_gap", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(intentID, db.RelYields, gapID); err != nil {
		t.Fatal(err)
	}

	out := callTool(t, tools.PlannerTools(), "goal_board", fmt.Sprintf(`{"goal_id":%d}`, goalID))
	var res struct {
		ActiveGoalID int64         `json:"active_goal_id"`
		Board        *db.GoalBoard `json:"board"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Board == nil {
		t.Fatalf("goal_board: %v\n%s", err, out)
	}
	if res.ActiveGoalID != goalID || res.Board.GoalID != goalID {
		t.Fatalf("wrong active goal: %+v", res)
	}
	if len(res.Board.Intents) != 1 || res.Board.Intents[0].Hypothesis == "" {
		t.Fatalf("missing hypothesis intent: %+v", res.Board.Intents)
	}
	if len(res.Board.Hypotheses) != 1 || len(res.Board.Hypotheses[0].IntentIDs) != 1 {
		t.Fatalf("missing grouped hypothesis: %+v", res.Board.Hypotheses)
	}
	if len(res.Board.Evidence) != 1 || res.Board.Evidence[0].ID != factID {
		t.Fatalf("missing evidence: %+v", res.Board.Evidence)
	}
	if len(res.Board.ProofGaps) != 1 || res.Board.ProofGaps[0].ID != gapID || !strings.Contains(res.Board.ProofGaps[0].Summary, "对照") {
		t.Fatalf("missing proof gap: %+v", res.Board.ProofGaps)
	}
	// A gap must carry a dispatchable next step, not just a description.
	if sug := res.Board.ProofGaps[0].SuggestedIntent; !strings.Contains(sug, "补证") || !strings.Contains(sug, "基线") {
		t.Fatalf("proof gap missing actionable suggestion: %q", sug)
	}

	// Omit goal_id: the same goal is open, so ActiveGoalID selects it.
	out = callTool(t, tools.PlannerTools(), "goal_board", `{}`)
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Board == nil || res.ActiveGoalID != goalID {
		t.Fatalf("goal_board default active: %v\n%s", err, out)
	}
}
