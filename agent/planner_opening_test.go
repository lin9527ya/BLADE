package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestAddIntentBatchInheritsTopLevelGoalAndPriority(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal1, err := ts.AddGoal(map[string]any{"text": "获取目标服务器命令执行权限", "vulnclass": "RCE"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	goal2, err := ts.AddGoal(map[string]any{"text": "落地隐蔽后门"}, "planner")
	if err != nil {
		t.Fatal(err)
	}

	raw := fmt.Sprintf(`{
		"goal_id": %d,
		"priority": 8,
		"intents": [
			{"summary": "针对目标核心业务接口与上传/解析点验证 PHP 反序列化与文件上传 RCE"},
			{"summary": "显式改绑到另一个目标的意图", "goal_id": %d, "priority": 6},
			{"summary": "纯外围资产拓面", "goal_unlinked_reason": "exploration"}
		]
	}`, goal1, goal2)

	out := callTool(t, tools.PlannerTools(), "add_intent", raw)
	var resp struct {
		IDs    []int64           `json:"ids"`
		Errors map[string]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal batch response %q: %v", out, err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("unexpected batch errors: %+v", resp.Errors)
	}
	if len(resp.IDs) != 3 || resp.IDs[0] == 0 || resp.IDs[1] == 0 || resp.IDs[2] == 0 {
		t.Fatalf("expected 3 created intent ids, got %+v", resp.IDs)
	}

	// Item 0 inherits top-level goal_id and priority.
	n0, err := ts.GetNode(resp.IDs[0])
	if err != nil || n0 == nil {
		t.Fatalf("get node 0: %v", err)
	}
	var p0 map[string]any
	_ = json.Unmarshal(n0.Payload, &p0)
	if int64(p0["goal_id"].(float64)) != goal1 {
		t.Fatalf("item 0 goal_id=%v, want %d", p0["goal_id"], goal1)
	}
	if n0.Priority != 8 {
		t.Fatalf("item 0 priority=%d, want 8", n0.Priority)
	}

	// Item 1 overrides top-level goal_id and priority.
	n1, err := ts.GetNode(resp.IDs[1])
	if err != nil || n1 == nil {
		t.Fatalf("get node 1: %v", err)
	}
	var p1 map[string]any
	_ = json.Unmarshal(n1.Payload, &p1)
	if int64(p1["goal_id"].(float64)) != goal2 {
		t.Fatalf("item 1 goal_id=%v, want %d", p1["goal_id"], goal2)
	}
	if n1.Priority != 6 {
		t.Fatalf("item 1 priority=%d, want 6", n1.Priority)
	}

	// Item 2 overrides with goal_unlinked_reason and does not inherit goal_id.
	n2, err := ts.GetNode(resp.IDs[2])
	if err != nil || n2 == nil {
		t.Fatalf("get node 2: %v", err)
	}
	var p2 map[string]any
	_ = json.Unmarshal(n2.Payload, &p2)
	if _, hasGoal := p2["goal_id"]; hasGoal {
		t.Fatalf("item 2 should not inherit goal_id when goal_unlinked_reason is set: %+v", p2)
	}
	if p2["goal_unlinked_reason"] != "exploration" {
		t.Fatalf("item 2 goal_unlinked_reason=%v, want exploration", p2["goal_unlinked_reason"])
	}
}

func TestAddIntentAcceptsSingularIntentAliasWithTopLevelDefaults(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "获取目标服务器命令执行权限", "vulnclass": "RCE"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{
		"goal_id": %d,
		"priority": 7,
		"intent": {
			"summary": "审计目标第三方上传模块与自定义接口的权限与文件写入缺陷"
		}
	}`, goal)
	out := callTool(t, tools.PlannerTools(), "add_intent", raw)
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("singular intent alias failed: %s", out)
	}
	id := lootNodeID(t, out)
	n, err := ts.GetNode(id)
	if err != nil || n == nil {
		t.Fatalf("get node: %v", err)
	}
	var payload map[string]any
	_ = json.Unmarshal(n.Payload, &payload)
	if int64(payload["goal_id"].(float64)) != goal {
		t.Fatalf("goal_id=%v want %d", payload["goal_id"], goal)
	}
	if n.Priority != 7 {
		t.Fatalf("priority=%d want 7", n.Priority)
	}
}

func TestPlannerAndWorkerStopLossAndAntiAnchoringGuidance(t *testing.T) {
	plannerBody := PlannerPromptBody()
	for _, want := range []string{
		"避免越俎代庖与历史打法卡锚定",
		"在跑意图巡检与空转止损",
		"独立资产拓展路线",
		"steer_work",
		"kill_work",
	} {
		if !strings.Contains(plannerBody, want) {
			t.Fatalf("planner prompt missing %q", want)
		}
	}
	workerBody := WorkerPromptBody()
	for _, want := range []string{
		"防死磕止损",
		"释放槽位",
		"尽快收尾交棒",
		"不必起手空查",
	} {
		if !strings.Contains(workerBody, want) {
			t.Fatalf("worker prompt missing %q", want)
		}
	}
}

func TestPlannerOpeningPromptIncludesLightweightProbeAndRCEPrimitives(t *testing.T) {
	staticDefault, _ := plannerSystemParts("获取目标 RCE 权限", "/data", "/data")
	for _, want := range []string{
		"极轻量只读探测",
		"硬上限 ≤2 次",
		"禁止在规划阶段自己跑子域枚举",
		"目标因果剪枝与单意图聚焦",
		"双轴正交规划",
		"高危机理假设",
		"输入/对象解析边界",
		"首轮派发意图前先调用 `set_goal_prerequisite`",
		"不要伪并行",
	} {
		if !strings.Contains(staticDefault, want) {
			t.Fatalf("planner default system prompt missing %q", want)
		}
	}

	// Code-owned contract block must preserve opening probe + dual-axis hypothesis ledger + goal-causality filter even with PromptOverride.
	prev := PromptOverride
	PromptOverride = func(key string) (string, bool) {
		if key == "planner" {
			return "自定义正文\n任务目标：{{.Goal}}", true
		}
		return "", false
	}
	defer func() { PromptOverride = prev }()
	staticOverride, _ := plannerSystemParts("获取目标 RCE 权限", "/data", "/data")
	for _, want := range []string{"极轻量只读探测", "显式入口面 × 隐式机理假设", "高危机理假设账本", "明确因果链"} {
		if !strings.Contains(staticOverride, want) {
			t.Fatalf("planner code-owned contract block missing %q under PromptOverride", want)
		}
	}
}

func TestPlannerToolsExcludeWorkerSRCHelpers(t *testing.T) {
	ts := NewToolSet(nil, "")
	plannerSet := map[string]bool{}
	for _, tl := range ts.PlannerTools() {
		plannerSet[tl.Name()] = true
	}
	workerSet := map[string]bool{}
	for _, tl := range ts.WorkerTools() {
		workerSet[tl.Name()] = true
	}
	for _, helper := range []string{"http_probe", "js_audit", "auth_request", "poc_scaffold", "diff_responses", "api_contract"} {
		if plannerSet[helper] {
			t.Fatalf("planner should not expose worker-only helper %q", helper)
		}
		if !workerSet[helper] {
			t.Fatalf("worker must still expose helper %q", helper)
		}
	}
}
