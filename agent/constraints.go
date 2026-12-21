package agent

import (
	"strings"

	"github.com/lin9527ya/blade/db"
)

// constraintBlock renders this task's operation constraints (task_constraints) as a
// high-priority block appended to the planner/worker system prompt. allow/deny are
// grouped; empty string when there are no constraints (or ts is nil). The framing
// deliberately puts these ABOVE the exploration/expansion heuristics so a declared
// boundary wins the tug-of-war against "chase another entry surface".
func constraintBlock(ts *db.ExplorationStore) string {
	if ts == nil {
		return ""
	}
	rows, err := ts.ListConstraints()
	if err != nil || len(rows) == 0 {
		return ""
	}
	var allow, deny []string
	for _, c := range rows {
		text := strings.TrimSpace(c.Text)
		if text == "" {
			continue
		}
		if c.Kind == "allow" {
			allow = append(allow, "- "+text)
		} else {
			deny = append(deny, "- "+text)
		}
	}
	if len(allow) == 0 && len(deny) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【操作约束（最高优先级，凌驾于下方一切探索/拓面启发式；每生成一条意图、每执行一个动作前都必须先自检是否违反，违反即不得进行）】：")
	if len(allow) > 0 {
		b.WriteString("\n允许的操作：\n")
		b.WriteString(strings.Join(allow, "\n"))
	}
	if len(deny) > 0 {
		b.WriteString("\n禁止的操作：\n")
		b.WriteString(strings.Join(deny, "\n"))
	}
	b.WriteString("\n（发现约束之外的新目标/新端口/新主机，不等于获得授权：除非它落在上述允许范围内，否则记为 out-of-scope 事实并跳过，不得为其派生意图或执行动作。）")
	for _, c := range rows {
		if workerFixedBudgetForbidden(c.Text) {
			b.WriteString("\n【平台已按上述操作约束执行（代码强制）】：worker 不受固定轮次/时长预算约束——Planner 不要再给意图填写 max_turns / max_duration_seconds（写入也会被忽略并移除）；Worker 会忽略意图里已有的固定预算限制，按本意图的完成/停止条件自然收尾（任务级 deadline 仍生效）。")
			break
		}
	}
	return b.String()
}

// workerFixedBudgetForbidden 识别操作约束里“worker 不要固定预算 / 自然完成”
// 这类人工要求。约束是自由文本，这里只做保守的关键词组合匹配，避免把
// “预算上限 20 轮”“token 预算”等正常约束误判成取消预算。
func workerFixedBudgetForbidden(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	mentionsBudget := strings.Contains(t, "预算") || strings.Contains(t, "budget") ||
		strings.Contains(t, "max_turns") || strings.Contains(t, "max_duration") ||
		strings.Contains(t, "轮次上限") || strings.Contains(t, "时长上限")
	mentionsWorker := strings.Contains(t, "worker") || strings.Contains(t, "工作线程") ||
		strings.Contains(t, "执行者") || strings.Contains(t, "意图")
	natural := containsAnySubstr(t,
		"自然完成", "自然结束", "自然收尾", "自然跑完", "自然推进",
		"natural completion", "finish naturally", "run naturally", "let it finish", "until complete")
	negBudget := containsAnySubstr(t,
		"不要有固定的预算", "不要有固定预算", "不要固定预算", "不要给预算", "不要给固定预算",
		"不要设置预算", "不要设预算", "不设预算", "无固定预算", "没有固定预算",
		"没有预算约束", "不要预算约束", "不要有预算约束", "别给预算", "别再给预算",
		"取消预算", "去掉预算", "去除预算", "移除预算", "不限预算", "预算不限",
		"预算不设上限", "预算无上限", "不受预算", "不用预算", "不需要预算",
		"no fixed budget", "no budget cap", "no budget constraint", "without budget",
		"without a fixed budget", "unlimited budget", "budget unlimited",
		"do not limit the budget", "don't limit the budget", "remove budget", "drop the budget")
	if natural && (mentionsWorker || mentionsBudget) {
		return true
	}
	if mentionsBudget && negBudget {
		return true
	}
	// 宽松处理中英文夹杂/空格变体，例如「不要给 worker 固定预算」。
	compact := strings.Join(strings.Fields(t), "")
	fixedLimit := containsAnySubstr(compact, "固定预算", "固定轮次", "固定时长", "固定时间")
	negated := containsAnySubstr(compact, "不要", "不得", "不能", "禁止", "取消", "去掉", "移除",
		"不设", "不限", "无上限", "没有固定", "无固定", "无需", "不用")
	overCap := containsAnySubstr(compact, "不要超过", "不要超出", "不能超过", "不得超出", "不得高于", "禁止超过")
	return fixedLimit && negated && !overCap
}

func containsAnySubstr(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// workerBudgetUnlimited reports whether this task's operation constraints
// explicitly forbid fixed worker budgets / require natural completion. Code
// enforcement (not prompt trust): add_intent strips planner-supplied budgets,
// and the worker ignores both persisted payload budgets and agent-level run
// caps (task-level deadline still applies) when this is true.
func workerBudgetUnlimited(ts *db.ExplorationStore) bool {
	if ts == nil {
		return false
	}
	rows, err := ts.ListConstraints()
	if err != nil {
		return false
	}
	for _, c := range rows {
		if workerFixedBudgetForbidden(c.Text) {
			return true
		}
	}
	return false
}
