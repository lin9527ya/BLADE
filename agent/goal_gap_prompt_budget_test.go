package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// When workers are idle AND a goal gap / capability bottleneck is active,
// frontier_budget exposes objective worker/gap state without prescribing 0-intent idling.
func TestCapabilityBottleneckDoesNotSuppressIdleWorkerFanOut(t *testing.T) {
	info := frontierBudgetInfo{
		Workers: 4, IdleWorkers: 2, StandbyDeficit: 2, StandbyTarget: 4,
		GoalGapCount: 1, CapabilityBottleneck: true,
	}
	mapv := info.toMap()
	if mapv["idle_workers"] != 2 || mapv["goal_gap_count"] != 1 || mapv["capability_bottleneck"] != true {
		t.Fatalf("expected objective idle/gap fields in frontier_budget, got %+v", mapv)
	}
	if _, hasRec := mapv["recommendation"]; hasRec {
		t.Fatalf("frontier_budget must not inject prescriptive recommendation, got %+v", mapv["recommendation"])
	}
	banner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": mapv})
	if !strings.Contains(banner, "空闲 Worker=2 / 总=4") || strings.Contains(banner, "本轮 0 新增是允许的") {
		t.Fatalf("banner must expose concise idle worker state without encouraging idling, got %q", banner)
	}

	busy := frontierBudgetInfo{
		Workers: 4, Running: 4, IdleWorkers: 0,
		GoalGapCount: 1, CapabilityBottleneck: true,
	}
	busyBanner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": busy.toMap()})
	if strings.Contains(busyBanner, "本轮 0 新增是允许的") {
		t.Fatalf("busy banner must not encourage idling: %q", busyBanner)
	}
}

// Under Lean Autonomy Kernel, capability goals do not block or penalize
// exploratory/recon/audit intents with capability_produces_missing flags.
func TestAddIntentWarnsWhenCapabilityGoalGetsInfoOnlyIntent(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"离线源码审计","goal_id":%d}`, goal))
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("info-only intent under capability goal should be created cleanly, got: %s", out)
	}
	infoID := lootNodeID(t, out)
	n, err := ts.GetNode(infoID)
	if err != nil || n == nil {
		t.Fatalf("read info intent: %v", err)
	}
	var p map[string]any
	if err := json.Unmarshal(n.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p["goal_link_verified"] != true {
		t.Fatalf("goal-linked intent should stay verified without penalty, got %+v", p)
	}

	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"利用链验证","goal_id":%d,"produces":["rce"]}`, goal))
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("capability-producing intent failed: %s", out)
	}
	capID := lootNodeID(t, out)
	n2, err := ts.GetNode(capID)
	if err != nil || n2 == nil {
		t.Fatalf("read cap intent: %v", err)
	}
	var p2 map[string]any
	if err := json.Unmarshal(n2.Payload, &p2); err != nil {
		t.Fatal(err)
	}
	if p2["capability_produces_missing"] == true {
		t.Fatalf("capability-producing intent must not set capability_produces_missing=true, got %+v", p2)
	}
}
