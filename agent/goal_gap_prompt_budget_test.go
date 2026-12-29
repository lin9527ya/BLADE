package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// When workers are idle AND a goal gap / capability bottleneck is active,
// idle-worker fan-out MUST take priority so Planner diverges across parallel
// hypotheses instead of sitting idle with 0 new intents.
func TestCapabilityBottleneckDoesNotSuppressIdleWorkerFanOut(t *testing.T) {
	info := frontierBudgetInfo{
		Workers: 4, IdleWorkers: 2, StandbyDeficit: 2, StandbyTarget: 4,
		GoalGapCount: 1, CapabilityBottleneck: true,
	}
	mapv := info.toMap()
	rec, _ := mapv["recommendation"].(string)
	if !strings.Contains(rec, "2 个空闲 Worker") || !strings.Contains(rec, "发散") {
		t.Fatalf("idle workers with goal gap/bottleneck must encourage parallel divergent fan-out, got %q", rec)
	}
	if strings.Contains(rec, "本轮 0 新增是允许的") {
		t.Fatalf("recommendation must not encourage 0-new-intent idling, got %q", rec)
	}
	banner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": mapv})
	if !strings.Contains(banner, "并行发散突破") || strings.Contains(banner, "本轮 0 新增是允许的") {
		t.Fatalf("banner must encourage parallel divergent breakthrough when workers are idle, got %q", banner)
	}

	// When all workers are busy (IdleWorkers == 0), goal-gap/bottleneck banner
	// still guides prioritization without encouraging 0-intent idling.
	busy := frontierBudgetInfo{
		Workers: 4, Running: 4, IdleWorkers: 0,
		GoalGapCount: 1, CapabilityBottleneck: true,
	}
	busyBanner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": busy.toMap()})
	if !strings.Contains(busyBanner, "目标缺口优先") || strings.Contains(busyBanner, "本轮 0 新增是允许的") {
		t.Fatalf("busy goal-gap banner mismatch: %q", busyBanner)
	}
}

// A capability goal persists capability_produces_missing on an intent whose
// produces contract declares no capability-class output (for drift diagnostics),
// while keeping intent creation unblocked.
func TestAddIntentWarnsWhenCapabilityGoalGetsInfoOnlyIntent(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"离线源码审计","goal_id":%d}`, goal))
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("info-only intent under capability goal should still be created, got: %s", out)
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
	if p["capability_produces_missing"] != true {
		t.Fatalf("info-only intent under capability goal must persist capability_produces_missing=true, got %+v", p)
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
