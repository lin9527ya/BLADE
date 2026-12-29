package agent

import (
	"strings"
	"testing"
)

// TestPlannerPromptDivergenceContract 钉住 planner 提示词的四条语义，防止将来
// 为了「更克制」把它们改回去——黑板书架构的核心就是「拿到目标前可以持续发散」：
//
//  1. 「不重复」只指不重复已有意图，不是「能少派就少派」；
//  2. 目标未达成时，发散优先于收敛；
//  3. 判定死路必须有证据——「试过一次没成」不算；
//  4. 授权边界（操作约束）优先于多样性，且必须排在发散段**之后**，
//     否则模型可能把「发散」读成「可以越界」。
func TestPlannerPromptDivergenceContract(t *testing.T) {
	p := renderSystem("planner", plannerDefaultTmpl, PlannerVars{
		Goal: "g", Scope: "s", AssetSummary: "", DataDir: "/d", Now: "t",
	})

	for _, want := range []struct{ needle, why string }{
		{"并发填满原则", "存在空闲并发时主动发散补单，不无故空转"},
		{"自主发散与聚焦", "目标未达成时自主权衡广度与深度"},
		{"不换措辞重复同一已验问题", "不重复已有验证，但允许补验证缺口"},
		{"当前所有可执行独立方向已被", "收敛必须有明确前提"},
		{"操作约束", "授权边界是硬约束，不能被发散冲掉"},
	} {
		if !strings.Contains(p, want.needle) {
			t.Fatalf("提示词缺少关键语义 %q（%s）", want.needle, want.why)
		}
	}
}

// TestPlannerPromptHintLifecycleContract 钉住提示的采纳闭环：这部分是代码持有块，
// 必须对**旧库里的可编辑模板**也生效。缺了「采纳后 consume」，提示会永远 active、
// 每轮重复出现；缺了「低于操作约束」，模型可能把提示读成可以越界。
func TestPlannerPromptHintLifecycleContract(t *testing.T) {
	p := plannerSystem("g", "/d", "/w")
	for _, want := range []struct{ needle, why string }{
		{"战略提示生命周期", "生命周期规则必须是代码持有块"},
		{"consume_hint", "采纳后必须当轮标记已采纳"},
		{"低于授权与操作约束", "提示不能覆盖授权边界"},
		{"当轮调用", "未处理的提示不能无限期挂着"},
	} {
		if !strings.Contains(p, want.needle) {
			t.Fatalf("提示词缺少 %q（%s）", want.needle, want.why)
		}
	}
}
