package agent

import (
	"strings"
	"testing"
)

// 探索自主性回归：目标缺口/纠偏信号只能排序，不能变成“禁止派发 info/侦察/源码审计”的硬禁令。
func TestPlannerPromptsDoNotHardBanInfoOrReconIntentions(t *testing.T) {
	texts := map[string]string{
		"plannerDefaultTmpl": plannerDefaultTmpl,
		"plannerCore":        plannerCoreContractBlock,
		"scopeExpansion":     scopeExpansionBlock,
		"blackboardView":     blackboardViewBlock,
		"projectionBudget":   projectionBudgetBlock,
	}
	for name, body := range texts {
		for _, banned := range []string{
			"禁止新增只产出 info",
			"禁止新增只产出 info/surface/medium",
			"不得用 info/离线源码审计或纯 standby 缓冲填充空闲并发",
			"只构造能产生能力证据的方向",
		} {
			if strings.Contains(body, banned) {
				t.Fatalf("%s 含绝对禁令 %q：探索信号不应封杀前置侦察/源码审计", name, banned)
			}
		}
	}
	if !strings.Contains(plannerCoreContractBlock, "能力链前置") {
		t.Fatal("planner 提示需明确 info/离线源码审计在能力链前置时仍可派")
	}
	if !strings.Contains(scopeExpansionBlock, "agent_scope_expansion_policy") {
		t.Fatal("planner 范围提示需说明可配置的扩面策略")
	}
	if !strings.Contains(projectionBudgetBlock, "budget_trimmed") ||
		!strings.Contains(projectionBudgetBlock, "不是数据丢失") {
		t.Fatal("planner 需要窗口裁剪透明度说明")
	}
}

func TestWorkerPromptMentionsTruncationTransparencyAndNewTools(t *testing.T) {
	sys := workerSystem("", "/tmp/ca.crt", "/tmp/data")
	for _, want := range []string{
		"窗口裁剪不是数据丢失", "truncated_sections", "budget_trimmed",
		"save_checkpoint", "submit_task_result", "add_hypothesis", "read_artifact", "不强制",
	} {
		if !strings.Contains(sys, want) {
			t.Fatalf("worker system prompt missing %q", want)
		}
	}
	// worker 没有 graph_trace，不能指向不存在的工具。
	if strings.Contains(sys, "graph_trace") {
		t.Fatal("worker prompt must not advertise graph_trace which worker does not expose")
	}
}

func TestBudgetTrimmedIsDescribedAsViewCrop(t *testing.T) {
	out := map[string]any{
		"recent_facts": make([]map[string]any, 200),
	}
	for i := range out["recent_facts"].([]map[string]any) {
		out["recent_facts"].([]map[string]any)[i] = map[string]any{"id": i, "summary": strings.Repeat("x", 200)}
	}
	stats := applyProjectionBudgetWith(out, 2000)
	if _, ok := stats["trimmed"]; !ok {
		t.Fatalf("fixture should trim over budget: %v", stats)
	}
	markTruncatedSections(out)
	if _, ok := out["budget_trimmed"]; !ok {
		t.Fatal("budget_trimmed should stay visible for the model")
	}
}
