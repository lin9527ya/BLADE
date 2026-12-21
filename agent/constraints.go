package agent

import (
	"regexp"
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
			b.WriteString("\n【平台已按上述操作约束执行（代码强制）】：worker 不受固定轮次/时长/请求次数预算约束——" +
				"Planner 不得在意图的 summary / stop_condition / success_criteria / hypothesis / acceptance 等任何文本字段中自设固定次数、尝试次数、轮次或时长上限（例如“≤12 次 live”“最多 6 次探针”“20 轮内”）；" +
				"停止条件与验收标准只写结果型条件（命中写 finding、全 404 同形/手法穷尽后 negative 收口等）。" +
				"Worker 会忽略意图文本中 Planner 自设的此类次数/轮次/时长上限，按实质完成条件自然收尾（任务级 deadline 仍生效）。" +
				"出口代理、限速/低并发、匿名/只读/可回收、不碰真实用户/订单等安全边界继续有效，必须原样保留。")
			break
		}
	}
	return b.String()
}

var plannerTextBudgetCapPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(?:≤|<=|最多|至多|不超过|不超出|上限为?|限制为?|限)\s*\d+\s*(?:次|轮|条|回|发|个|分钟|秒|小时)`),
	regexp.MustCompile(`(?i)\d+\s*(?:次|轮)[^\n，。；;]{0,12}(?:以内|之内|封顶|上限)`),
	regexp.MustCompile(`(?i)(?:at most|no more than|up to|max(?:imum)?|limit(?:ed)? to)\s+\d+\s+(?:attempts?|requests?|turns?|rounds?|probes?|tries|seconds?|minutes?|hours?)`),
	regexp.MustCompile(`(?i)\bmax_(?:turns|duration)\b`),
}

// plannerTextFixedBudgetHints returns numeric cap phrases a Planner may have
// written into free-text intent fields. Rate limits such as "≤2 req/s" or
// "≤2 次/秒" are safety boundaries and intentionally excluded.
func plannerTextFixedBudgetHints(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, re := range plannerTextBudgetCapPatterns {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			matched := strings.TrimSpace(text[loc[0]:loc[1]])
			// Skip per-second/minute rate limits: "≤5 次/秒", "≤5 次/分", "≤5 次/s".
			rest := strings.TrimLeft(text[loc[1]:], " ")
			if strings.Contains(matched, "次") && (strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "／")) {
				continue
			}
			if strings.Contains(matched, "秒") || strings.Contains(matched, "分钟") {
				if strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "／") || strings.HasPrefix(strings.ToLower(rest), "per ") {
					continue
				}
			}
			if !seen[matched] {
				seen[matched] = true
				out = append(out, matched)
			}
		}
	}
	return out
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
