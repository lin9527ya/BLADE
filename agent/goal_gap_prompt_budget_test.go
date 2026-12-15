package agent

import (
	"fmt"
	"strings"
	"testing"
)

// When a goal gap or capability bottleneck is active, the round must not push
// the planner to fill idle workers / standby buffer with generic exploration.
func TestGoalGapSuppressesIdleWorkerBudgetAdvice(t *testing.T) {
	info := frontierBudgetInfo{
		Workers: 4, IdleWorkers: 2, StandbyDeficit: 2, StandbyTarget: 4,
		GoalGapCount: 1, CapabilityBottleneck: true,
	}
	mapv := info.toMap()
	rec, _ := mapv["recommendation"].(string)
	if !strings.Contains(rec, "目标缺口/能力瓶颈") || strings.Contains(rec, "空闲 Worker") {
		t.Fatalf("gap/bottleneck recommendation must override idle-fill advice, got %q", rec)
	}
	banner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": mapv})
	if !strings.Contains(banner, "目标缺口优先") || strings.Contains(banner, "算力空闲提醒") || strings.Contains(banner, "队列缓冲提示") {
		t.Fatalf("gap banner must replace idle/standby banner, got %q", banner)
	}
}

// A capability goal must warn (not silently accept) an intent whose produces
// contract declares no capability-class output.
func TestAddIntentWarnsWhenCapabilityGoalGetsInfoOnlyIntent(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"离线源码审计","goal_id":%d}`, goal))
	if !strings.Contains(out, "未声明能力类产出") {
		t.Fatalf("capability goal + info-only intent must warn, got: %s", out)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"利用链验证","goal_id":%d,"produces":["rce"]}`, goal))
	if strings.Contains(out, "未声明能力类产出") {
		t.Fatalf("capability-producing intent must not warn, got: %s", out)
	}
}
