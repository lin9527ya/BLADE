package agent

import (
	"strings"
	"testing"
)

// 复探不是按固定次数，而是按证据条件：身份/入口/手法/版本/网络条件或矛盾证据
// 发生变化才重派；条件没变且证据扎实就尊重否定。任务内的边界也应是「一个可解释的
// 研究问题」，允许必要的连续验证，而不是一条命令失败就收尾。
func TestPromptsUseEvidenceConditionedReprobe(t *testing.T) {
	planner := PlannerPromptBody()
	for _, want := range []string{
		"否定只对当时测试条件成立",
		"明确外部条件",
		"变化条件",
		"limitations",
		"不换措辞空转",
	} {
		if !strings.Contains(planner, want) {
			t.Errorf("planner 提示词缺少「%s」：复探又会退回机械次数或低价值重复", want)
		}
	}
	if strings.Contains(planner, "同一否定方向至多复核一次") {
		t.Error("planner 提示词仍保留固定复核次数")
	}
	for _, want := range []string{
		"一个可解释的研究问题",
		"就地打穿",
		"自然收尾",
		"同条件重复尝试已无新信息",
	} {
		if !strings.Contains(workerDefaultTmpl, want) {
			t.Errorf("worker 提示词缺少「%s」：意图边界仍会被读成一条命令", want)
		}
	}
}
