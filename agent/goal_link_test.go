package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// 目标归属是软关联：add_intent 填 goal_id 时写 payload 与 goal --spawns--> intent；
// 概览按目标显示 linked/open/running/done 意图数与 evidence 数。
func TestAddIntentLinksOpenGoalAndOverviewShowsCoverage(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"验证登录入口的认证绕过","goal_id":%d}`, goal))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("add_intent: %s", out)
	}
	intent := lootNodeID(t, out)
	n, err := ts.GetNode(intent)
	if err != nil || n == nil {
		t.Fatalf("intent read: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(n.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if int64(payload["goal_id"].(float64)) != goal {
		t.Fatalf("payload goal_id=%v want %d", payload["goal_id"], goal)
	}
	edges, err := ts.Edges(100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range edges {
		if e.From == goal && e.To == intent && e.Rel == db.RelSpawns {
			found = true
		}
	}
	if !found {
		t.Fatalf("goal --spawns--> intent missing: %+v", edges)
	}
	view := tools.graphOverviewData()
	goals, _ := view["goals"].([]map[string]any)
	if len(goals) != 1 {
		t.Fatalf("goals=%+v", view["goals"])
	}
	if got := goals[0]["intent_total"]; got != 1 {
		t.Fatalf("intent_total=%v", got)
	}
	if got := goals[0]["open_intents"]; got != 1 {
		t.Fatalf("open_intents=%v", got)
	}
}

func TestAddIntentRejectsClosedGoalAndClosedFindingParent(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "已达成目标"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.SetNodeState(goal, "met"); err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"不应创建","goal_id":%d}`, goal))
	if !strings.Contains(out, "只能服务未达成") {
		t.Fatalf("closed goal must be rejected: %s", out)
	}
	closed, err := ts.RecordCandidateClosure(context.Background(), db.CandidateClosureInput{
		Worker: "worker", VulnClass: "idor", Severity: "high", Summary: "closed candidate",
		Outcome: db.FindingRuledOut, Confidence: db.ConfidenceHigh, Counterevidence: "server-side authz",
	})
	if err != nil {
		t.Fatal(err)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"从已排除项继续","parent_ids":[%d]}`, closed.NodeID))
	if !strings.Contains(out, "已排除/撤回/重复/忽略") {
		t.Fatalf("closed finding parent must be rejected: %s", out)
	}
}

func TestAddIntentRejectsNegativeFactParentUnlessVerification(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	neg, err := ts.AddNode(db.KindFact, map[string]any{"summary": "端口关闭", "polarity": "negative"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"沿旧否定结论继续","parent_ids":[%d]}`, neg))
	if !strings.Contains(out, "verification=true") {
		t.Fatalf("negative fact parent must require verification: %s", out)
	}
	dismissed, err := ts.AddNode(db.KindFact, map[string]any{"summary": "已忽略方向"}, 0, "dismissed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"从已忽略结论继续","parent_ids":[%d]}`, dismissed))
	if !strings.Contains(out, "否定/已忽略") {
		t.Fatalf("dismissed fact parent must be rejected: %s", out)
	}

	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"在新条件下复核端口结论","parent_ids":[%d],"verification":true,"hypothesis":"新版本可能重新开放端口","stop_condition":"端口仍关闭则停止"}`, neg))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("verification intent should be accepted: %s", out)
	}
	n, err := ts.GetNode(lootNodeID(t, out))
	if err != nil || n == nil {
		t.Fatalf("verification intent read: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(n.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["verification"] != true {
		t.Fatalf("verification flag not persisted: %+v", payload)
	}
}
