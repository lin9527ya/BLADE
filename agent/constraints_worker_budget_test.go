package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestWorkerFixedBudgetForbiddenDetection(t *testing.T) {
	yes := []string{
		"worker不要有固定的预算约束，要让其自然完成",
		"不要给 worker 固定预算",
		"worker 自然完成即可，不设预算",
		"worker no fixed budget, let it finish naturally",
		"unlimited budget for worker",
	}
	for _, text := range yes {
		if !workerFixedBudgetForbidden(text) {
			t.Fatalf("应识别为取消固定预算：%q", text)
		}
	}
	no := []string{
		"禁止爆破 SSH",
		"worker 单次最多 20 轮",
		"任务 token 预算 1000000",
		"不要超过预算上限",
		"禁止对生产数据库做任何写操作",
	}
	for _, text := range no {
		if workerFixedBudgetForbidden(text) {
			t.Fatalf("不应误判为取消固定预算：%q", text)
		}
	}
}

// TestAddIntentIgnoresPlannerFixedBudgetByDefault：固定预算会让 Worker 未完成
// 探索就被 SDK 截断结算 exhausted，因此默认就从 Planner 工具面移除；旧提示词/
// 旧对话仍传入时也必须剥离并警告，不落库 budget。
func TestAddIntentIgnoresPlannerFixedBudgetByDefault(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	out := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"不允许固定预算","max_turns":30,"max_duration_seconds":900}`)
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("add_intent failed: %s", out)
	}
	if !strings.Contains(out, "已忽略 Planner 设置的固定预算") || !strings.Contains(out, "max_turns=30") {
		t.Fatalf("应明确告知预算字段被忽略：%s", out)
	}
	node, err := ts.GetNode(lootNodeID(t, out))
	if err != nil || node == nil {
		t.Fatalf("load stripped intent: %v %+v", err, node)
	}
	var payload map[string]any
	if err := json.Unmarshal(node.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["budget"]; ok {
		t.Fatalf("默认也不得落库 budget：%s", node.Payload)
	}

	// add_intent schema 默认不暴露固定预算字段，避免 Planner 继续填写。
	var addSchema string
	for _, tl := range tools.PlannerTools() {
		if tl.Name() == "add_intent" {
			raw, _ := json.Marshal(tl.InputSchema())
			addSchema = string(raw)
			break
		}
	}
	if addSchema == "" {
		t.Fatal("add_intent tool missing")
	}
	if strings.Contains(addSchema, `"max_turns"`) || strings.Contains(addSchema, `"max_duration_seconds"`) {
		t.Fatalf("add_intent schema 不应再暴露固定预算字段：%s", addSchema)
	}

	// 显式“自然完成”操作约束仍写入平台说明（代码层还会同时覆盖 agent 级固定限制）。
	if _, err := ts.AddConstraint("allow", "worker不要有固定的预算约束，要让其自然完成", "human"); err != nil {
		t.Fatal(err)
	}
	block := constraintBlock(ts)
	if !strings.Contains(block, "平台已按上述操作约束执行") || !strings.Contains(block, "自然收尾") {
		t.Fatalf("constraint block 缺少代码强制说明：%s", block)
	}
	if !workerBudgetUnlimited(ts) {
		t.Fatal("自然完成约束应被识别为 workerBudgetUnlimited")
	}
}

func TestRenderWorkerIntentAlwaysHidesBudget(t *testing.T) {
	intent := &db.Node{
		ID:      77,
		Payload: json.RawMessage(`{"summary":"继续深挖 SOAP 入口","budget":{"max_turns":30,"max_duration_seconds":900}}`),
	}
	turn := renderWorkerIntentTurnWithMode(intent, "", "/data/tasks/1/i77", 1, false)
	if strings.Contains(turn, "max_turns") || strings.Contains(turn, "max_duration_seconds") || strings.Contains(turn, `"budget"`) {
		t.Fatalf("Worker 提示应隐藏废弃的固定预算：%s", turn)
	}
	if !strings.Contains(turn, "继续深挖 SOAP 入口") {
		t.Fatalf("剥离预算时不应丢意图正文：%s", turn)
	}
	// strip 只删 budget，不破坏其它 payload 字段。
	stripped := stripIntentBudgetPayload(intent.Payload)
	var p map[string]any
	if err := json.Unmarshal(stripped, &p); err != nil {
		t.Fatal(err)
	}
	if _, ok := p["budget"]; ok || p["summary"] != "继续深挖 SOAP 入口" {
		t.Fatalf("strip result wrong: %s", stripped)
	}
}

// TestResolveWorkerRunBudgetIgnoresIntentBudget：预算计算不再读取 payload.budget；
// 默认只应用管理员配置的 agent 级上限与任务 deadline；“自然完成”约束可去掉
// agent 级固定上限，但任务 deadline 仍作为全局安全阀生效。
func TestResolveWorkerRunBudgetIgnoresIntentBudget(t *testing.T) {
	// 无任务 deadline、无 agent 上限：0 = 不限，不会因某条意图的旧 budget 收紧。
	maxTurns, maxDur, clamped := resolveWorkerRunBudget(TaskClock{}, 0, 0, false)
	if maxTurns != 0 || maxDur != 0 || clamped {
		t.Fatalf("no caps: turns=%d dur=%v clamped=%v", maxTurns, maxDur, clamped)
	}
	// 管理员配置了 agent 级上限：仍按配置生效。
	maxTurns, maxDur, clamped = resolveWorkerRunBudget(TaskClock{}, 40, 30*time.Minute, false)
	if maxTurns != 40 || maxDur != 30*time.Minute || clamped {
		t.Fatalf("agent caps: turns=%d dur=%v clamped=%v", maxTurns, maxDur, clamped)
	}
	// 任务 deadline 先于 agent 上限到期：夹逼到 task deadline 并标记 clamped。
	deadline := time.Now().Add(20 * time.Minute).Unix()
	maxTurns, maxDur, clamped = resolveWorkerRunBudget(TaskClock{DeadlineUnix: deadline}, 40, time.Hour, false)
	if maxTurns != 40 || maxDur <= 0 || maxDur > 20*time.Minute || !clamped {
		t.Fatalf("task deadline clamp: turns=%d dur=%v clamped=%v", maxTurns, maxDur, clamped)
	}
	// 显式自然完成约束：忽略 agent 级固定上限，但任务 deadline 仍生效。
	maxTurns, maxDur, clamped = resolveWorkerRunBudget(TaskClock{}, 40, time.Hour, true)
	if maxTurns != 0 || maxDur != 0 || clamped {
		t.Fatalf("natural without deadline: turns=%d dur=%v clamped=%v", maxTurns, maxDur, clamped)
	}
	maxTurns, maxDur, clamped = resolveWorkerRunBudget(TaskClock{DeadlineUnix: deadline}, 40, time.Hour, true)
	if maxTurns != 0 || maxDur <= 0 || maxDur > 20*time.Minute || !clamped {
		t.Fatalf("natural with deadline must keep task deadline only: turns=%d dur=%v clamped=%v", maxTurns, maxDur, clamped)
	}
}

func TestPlannerTextFixedBudgetHints(t *testing.T) {
	yes := []string{
		"再对匿名候选 ≤12 次 live（出口 127.0.0.1:17890、≤2 req/s）",
		"最多 6 次探针",
		"取源最多 2 通道后，再做 3 次 live 以内验证",
		"at most 10 attempts",
	}
	for _, text := range yes {
		if len(plannerTextFixedBudgetHints(text)) == 0 {
			t.Fatalf("应识别固定次数上限：%q", text)
		}
	}
	no := []string{
		"出口 127.0.0.1:17890、≤2 req/s，只写可回收 guest cart",
		"限速 ≤5 次/秒",
		"取源（≤2 通道）",
		"命中写 finding，全 404 同形则 negative 收口",
	}
	for _, text := range no {
		if hints := plannerTextFixedBudgetHints(text); len(hints) > 0 {
			t.Fatalf("不应把安全边界/结果条件判成固定预算：%q -> %v", text, hints)
		}
	}
}

func TestNaturalCompletionConstraintAndWorkerOverride(t *testing.T) {
	if !strings.Contains(workerNaturalCompletionBlock, "不构成停止条件") ||
		!strings.Contains(workerNaturalCompletionBlock, "安全边界仍然有效") {
		t.Fatalf("worker 自然完成覆盖块缺少关键语义：%s", workerNaturalCompletionBlock)
	}
	tools, ts, _ := newToolWorker(t)
	if _, err := ts.AddConstraint("allow", "worker不要有固定的预算约束，要让其自然完成", "human"); err != nil {
		t.Fatal(err)
	}
	block := constraintBlock(ts)
	for _, want := range []string{"固定次数", "≤12 次 live", "结果型条件", "安全边界继续有效"} {
		if !strings.Contains(block, want) {
			t.Fatalf("constraint block 缺少 %q：%s", want, block)
		}
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"匿名候选 ≤12 次 live（出口 127.0.0.1:17890、≤2 req/s）","stop_condition":"③ 有候选才 ≤12 次 live，全 404 同形 negative 收口"}`)
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("add_intent failed: %s", out)
	}
	if !strings.Contains(out, "检测到 summary 含 Planner 自设的固定次数/轮次/时长上限") ||
		!strings.Contains(out, "检测到 stop_condition 含 Planner 自设的固定次数/轮次/时长上限") {
		t.Fatalf("应警告 Planner 的自由文本次数上限：%s", out)
	}
}
