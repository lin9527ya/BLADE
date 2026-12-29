package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

// 目标归属是软关联：add_intent 填 goal_id 时写 payload 与 goal --spawns--> intent；
// 概览按目标显示 linked/open/running/done 意图数与 evidence 数。
func TestAddIntentLinksOpenGoalAndOverviewShowsCoverage(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"验证登录入口的认证绕过","goal_id":%d}`, goal))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("add_intent: %s", out)
	}
	intent := lootNodeID(t, out)
	n, err := ts.GetNode(intent)
	if err != nil || n == nil {
		t.Fatalf("intent read: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(n.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if int64(payload["goal_id"].(float64)) != goal {
		t.Fatalf("payload goal_id=%v want %d", payload["goal_id"], goal)
	}
	edges, err := ts.Edges(100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range edges {
		if e.From == goal && e.To == intent && e.Rel == db.RelSpawns {
			found = true
		}
	}
	if !found {
		t.Fatalf("goal --spawns--> intent missing: %+v", edges)
	}
	view := tools.graphOverviewData()
	goals, _ := view["goals"].([]map[string]any)
	if len(goals) != 1 {
		t.Fatalf("goals=%+v", view["goals"])
	}
	if got := goals[0]["intent_total"]; got != 1 {
		t.Fatalf("intent_total=%v", got)
	}
	if got := goals[0]["open_intents"]; got != 1 {
		t.Fatalf("open_intents=%v", got)
	}
}

func TestAddIntentRejectsClosedGoalAndClosedFindingParent(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "已达成目标"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.SetNodeState(goal, "met"); err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"不应创建","goal_id":%d}`, goal))
	if !strings.Contains(out, "只能服务未达成") {
		t.Fatalf("closed goal must be rejected: %s", out)
	}
	closed, err := ts.RecordCandidateClosure(context.Background(), db.CandidateClosureInput{
		Worker: "worker", VulnClass: "idor", Severity: "high", Summary: "closed candidate",
		Outcome: db.FindingRuledOut, Confidence: db.ConfidenceHigh, Counterevidence: "server-side authz",
	})
	if err != nil {
		t.Fatal(err)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"从已排除项继续","parent_ids":[%d]}`, closed.NodeID))
	if !strings.Contains(out, "已排除/撤回/重复/忽略") {
		t.Fatalf("closed finding parent must be rejected: %s", out)
	}
}

func TestAddIntentRejectsNegativeFactParentUnlessVerification(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	neg, err := ts.AddNode(db.KindFact, map[string]any{"summary": "端口关闭", "polarity": "negative"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Negative/dismissed facts are rejected when repeating the same summary
	// verbatim without a hypothesis or verification=true, while a genuinely new
	// bypass direction in summary (or explicit hypothesis) is allowed with a hint.
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"端口关闭","parent_ids":[%d]}`, neg))
	if !strings.Contains(out, "不能原样重复沿死胡同开分支") {
		t.Fatalf("verbatim repeat of negative fact without hypothesis must be rejected: %s", out)
	}
	dismissed, err := ts.AddNode(db.KindFact, map[string]any{"summary": "已忽略方向"}, 0, "dismissed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"已忽略方向","parent_ids":[%d]}`, dismissed))
	if !strings.Contains(out, "不能原样重复沿死胡同开分支") {
		t.Fatalf("verbatim repeat of dismissed fact without hypothesis must be rejected: %s", out)
	}
	// A distinct bypass direction in summary (or explicit hypothesis) succeeds with a non-blocking hint.
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"沿旧否定结论换绕过继续","parent_ids":[%d],"hypothesis":"已拿到内网代理凭证，绕过外网防火墙后重试"}`, neg))
	if !strings.HasPrefix(out, "intent created: ") || !strings.Contains(out, "否定/已忽略") {
		t.Fatalf("negative fact parent with new direction/hypothesis should succeed with hint: %s", out)
	}

	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"在新条件下复核端口结论","parent_ids":[%d],"verification":true,"hypothesis":"新版本可能重新开放端口","stop_condition":"端口仍关闭则停止"}`, neg))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("verification intent should be accepted: %s", out)
	}
	n, err := ts.GetNode(lootNodeID(t, out))
	if err != nil || n == nil {
		t.Fatalf("verification intent read: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(n.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["verification"] != true {
		t.Fatalf("verification flag not persisted: %+v", payload)
	}
}

func TestAddIntentExplorationQuotaAndGoalLinkedPlanBypass(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	tools.SetWorkerConcurrency(2)

	planGoal, err := ts.AddGoal(map[string]any{"text": "输出内网横向路径与整改方案"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(planGoal, db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}

	// Unlinked exploration intents share a bounded quota max(6, workers*2) = 6
	// while open goals exist, preventing peripheral backlog from drowning goals.
	batchOut := callTool(t, tools.PlannerTools(), "add_intent", `{"intents":[
		{"summary":"泛探端口 A","goal_unlinked_reason":"exploration"},
		{"summary":"泛探端口 B","goal_unlinked_reason":"exploration"},
		{"summary":"泛探端口 C","goal_unlinked_reason":"exploration"},
		{"summary":"泛探端口 D","goal_unlinked_reason":"exploration"},
		{"summary":"泛探端口 E","goal_unlinked_reason":"exploration"}
	]}`)
	var batchRes struct {
		IDs    []int64           `json:"ids"`
		Errors map[string]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(batchOut), &batchRes); err != nil {
		t.Fatalf("unmarshal batchOut: %v\n%s", err, batchOut)
	}
	if len(batchRes.IDs) != 5 || len(batchRes.Errors) != 0 || batchRes.IDs[0] <= 0 || batchRes.IDs[4] <= 0 {
		t.Fatalf("expected all 5 exploration intents to succeed, got: %s", batchOut)
	}

	// 6th unlinked exploration intent hits the exact cap (6) and succeeds.
	sixthOut := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"第6条纯探索泛扫描","goal_unlinked_reason":"exploration"}`)
	if !strings.HasPrefix(sixthOut, "intent created:") {
		t.Fatalf("expected 6th exploration intent to succeed within cap=6, got: %s", sixthOut)
	}

	// Mixed batch: goal-linked plan intent succeeds, and the 7th unlinked
	// exploration intent is allowed through with a soft advisory warning rather
	// than a hard rejection.
	mixedOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"intents":[
		{"summary":"汇总已验证路径并制定分阶段整改方案","goal_id":%d,"stop_condition":"方案涵盖每条已证实漏洞的修复与验证步骤后停止"},
		{"summary":"第7条独立外围探索","goal_unlinked_reason":"exploration"}
	]}`, planGoal))
	var mixedRes struct {
		IDs      []int64             `json:"ids"`
		Errors   map[string]string   `json:"errors"`
		Warnings map[string][]string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(mixedOut), &mixedRes); err != nil {
		t.Fatalf("unmarshal mixedOut: %v\n%s", err, mixedOut)
	}
	if len(mixedRes.IDs) != 2 || mixedRes.IDs[0] <= 0 || mixedRes.IDs[1] <= 0 || len(mixedRes.Errors) != 0 {
		t.Fatalf("expected mixed batch to accept both goal-linked and soft-warned exploration item, got: %s", mixedOut)
	}
	if len(mixedRes.Warnings["1"]) == 0 || !strings.Contains(strings.Join(mixedRes.Warnings["1"], ";"), "已放行入队") {
		t.Fatalf("expected soft advisory warning on 7th exploration item, got: %s", mixedOut)
	}
	if cnt, err := ts.CountClaimableUnlinkedExploration(); err != nil || cnt != 7 {
		t.Fatalf("CountClaimableUnlinkedExploration=%d err=%v want 7", cnt, err)
	}
	view := tools.graphOverviewData()
	goals, _ := view["goals"].([]map[string]any)
	foundLinked := false
	for _, g := range goals {
		if g["id"] == planGoal && g["open_intents"] == 2 { // seed (linked above) + plan intent
			foundLinked = true
		}
	}
	if !foundLinked {
		t.Fatalf("expected planGoal open_intents=2 in overview goals: %+v", goals)
	}
}

func TestAddIntentFindingSeverityHardCapAndFocusRenewal(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	tools.SetWorkerConcurrency(2) // softCap=16, hardCap=32

	goalID, err := ts.AddGoal(map[string]any{"text": "验证中危/高危突破"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goalID, db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}
	// seedID from newToolWorker makes 1 claimable; add 31 goal-linked intents to reach hardCap=32.
	for i := 0; i < 31; i++ {
		if _, err := ts.AddIntentGraph(map[string]any{"summary": fmt.Sprintf("backlog %d", i), "goal_id": goalID}, 5, nil, "planner", []db.IntentEdge{{From: goalID, Rel: db.RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}

	makeConfirmedFinding := func(sev string) int64 {
		nID, err := ts.AddNode(db.KindFinding, map[string]any{"summary": sev + " finding", "vulnclass": "test", "severity": sev}, 0, "confirmed", "work#1", nil)
		if err != nil {
			t.Fatal(err)
		}
		fID, err := d.AddFinding(tools.taskID, nID, "test", sev+" finding", sev, sev+" summary", "evidence", "work#1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetFindingStatus(fID, db.FindingConfirmed); err != nil {
			t.Fatal(err)
		}
		return nID
	}

	lowNode := makeConfirmedFinding("low")
	medNode := makeConfirmedFinding("medium")
	highNode := makeConfirmedFinding("high")

	// Confirmed low finding never bypasses hardCap, even when linked to an open goal.
	lowOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"低危旁证后续","goal_id":%d,"parent_ids":[%d],"priority":5}`, goalID, lowNode))
	if !strings.Contains(lowOut, "硬上限") {
		t.Fatalf("expected low finding child to be blocked at hardCap, got: %s", lowOut)
	}

	// Confirmed medium finding without goal_id does not bypass hardCap.
	medUnlinkedOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"无目标中危后续","goal_unlinked_reason":"human_direct","parent_ids":[%d],"priority":5}`, medNode))
	if !strings.Contains(medUnlinkedOut, "硬上限") {
		t.Fatalf("expected unlinked medium finding child to be blocked at hardCap, got: %s", medUnlinkedOut)
	}

	// Confirmed medium finding remains a clue, not capability progress: even with
	// a host-verified goal branch it must not bypass hardCap.
	branchFact, err := ts.AddFactGraph(map[string]any{"summary": "后台入口已确认"}, "worker", nil, seed, nil)
	if err != nil {
		t.Fatal(err)
	}
	medLinkedOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"围绕目标的中危验证","goal_id":%d,"parent_ids":[%d,%d],"priority":5}`, goalID, medNode, branchFact))
	if !strings.Contains(medLinkedOut, "硬上限") {
		t.Fatalf("expected goal-linked medium finding child to stay at hardCap, got: %s", medLinkedOut)
	}

	// Confirmed high finding bypasses hardCap unconditionally.
	highOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"高危突破跟进","goal_unlinked_reason":"human_direct","parent_ids":[%d],"priority":5}`, highNode))
	if !strings.HasPrefix(highOut, "intent created:") {
		t.Fatalf("expected high finding child to bypass hardCap, got: %s", highOut)
	}

	// Dispatching a matching goal-linked intent past 5m refreshes the deepen focus lease.
	focusOut := callTool(t, tools.PlannerTools(), "set_exploration_focus", `{"mode":"deepen","focus_routes":["admin-rce"],"reason":"deepen"}`)
	if !strings.Contains(focusOut, `"mode":"deepen"`) {
		t.Fatalf("set_exploration_focus: %s", focusOut)
	}
	staleAt := time.Now().Add(-6 * time.Minute).UTC().Format(time.RFC3339)
	if _, err := d.Exec(`UPDATE explorations SET exploration_focus = jsonb_set(exploration_focus, '{updated_at}', to_jsonb($2::text), true) WHERE id = (SELECT exploration_id FROM tasks WHERE id=$1)`, tools.taskID, staleAt); err != nil {
		t.Fatal(err)
	}
	renewOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"继续打穿 /admin RCE","route":"admin-rce","goal_id":%d,"priority":9,"parent_ids":[%d]}`, goalID, branchFact))
	if !strings.HasPrefix(renewOut, "intent created:") {
		t.Fatalf("expected matching high-priority intent to be created: %s", renewOut)
	}
	focus, err := ts.GetExplorationFocus()
	if err != nil {
		t.Fatal(err)
	}
	if age, ok := focus.Age(time.Now()); !ok || age > time.Minute {
		t.Fatalf("expected deepen focus lease to auto-renew (<1m), got ok=%v age=%v", ok, age)
	}
}

func TestAddIntentHardCapPerRouteBacklogAndFreshBreadthBypass(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	tools.SetWorkerConcurrency(2) // softCap=16, hardCap=32, routeBacklogCap=6, freshRouteSlack=2
	goalID, err := ts.AddGoal(map[string]any{"text": "覆盖与突破兼顾"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goalID, db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}
	// A fact yielded by the goal branch: lets the host verify goal links for
	// the intents below (unverified goal_id no longer earns the priority bypass).
	branchFact, err := ts.AddFactGraph(map[string]any{"summary": "hot 路线指纹已确认"}, "worker", nil, seed, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Saturate 6 live intents on "hot-route" and 25 live intents on "warm-route" (claimable=32 incl seed == hardCap 32).
	for i := 0; i < 6; i++ {
		if _, err := ts.AddIntentGraph(map[string]any{"summary": fmt.Sprintf("hot %d", i), "risk_area": "rce", "contract": map[string]any{"route": "hot-route"}, "goal_id": goalID}, 8, nil, "planner", []db.IntentEdge{{From: goalID, Rel: db.RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 25; i++ {
		if _, err := ts.AddIntentGraph(map[string]any{"summary": fmt.Sprintf("warm %d", i), "contract": map[string]any{"route": "warm-route"}, "goal_id": goalID}, 5, nil, "planner", []db.IntentEdge{{From: goalID, Rel: db.RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}
	// Breakthrough priority=9 on already-saturated "hot-route" (>= 6 live) must be blocked past hardCap.
	hotOverOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"第7条同路线堆叠","route":"hot-route","goal_id":%d,"priority":9,"parent_ids":[%d]}`, goalID, branchFact))
	if !strings.Contains(hotOverOut, "活跃积压已达上限") {
		t.Fatalf("expected per-route cap rejection for saturated hot-route, got: %s", hotOverOut)
	}
	// A brand-new independent route ("brand-new-auth", 0 live, priority=5) gets the fresh breadth bypass even at hardCap.
	freshOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"全新独立认证绕过入口","route":"brand-new-auth","goal_id":%d,"priority":5}`, goalID))
	if !strings.HasPrefix(freshOut, "intent created:") || !strings.Contains(freshOut, "广度保留名额") {
		t.Fatalf("expected fresh-route breadth bypass with warning, got: %s", freshOut)
	}
}

func TestAddIntentRejectsCrossGoalRaceGroup(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	g1, err := ts.AddGoal(map[string]any{"text": "目标一"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := ts.AddGoal(map[string]any{"text": "目标二"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"目标一假设","goal_id":%d,"race_group":"cross-goal"}`, g1))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("first race member: %s", out)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"目标二假设","goal_id":%d,"race_group":"cross-goal"}`, g2))
	if !strings.Contains(out, "同一个 goal_id") {
		t.Fatalf("cross-goal race group must be rejected: %s", out)
	}
}

// TestGoalLinkUnverifiedGetsNoPriorityBypass: an off-goal intent that merely
// carries a goal_id must not collect the goal tier or the hardCap exemption.
// This is the runtime check for the production pattern where every "零目标请求"
// offline-analysis intent was tagged with a goal id.
func TestGoalLinkUnverifiedGetsNoPriorityBypass(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	tools.SetWorkerConcurrency(2) // softCap=16, hardCap=32
	goal, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goal, db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}
	// Fill to hardCap (32 = 1 seed + 31 backlog rows) with goal-linked backlog.
	for i := 0; i < 31; i++ {
		if _, err := ts.AddIntentGraph(map[string]any{"summary": fmt.Sprintf("backlog %d", i), "goal_id": goal}, 5, nil, "planner", []db.IntentEdge{{From: goal, Rel: db.RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}
	// Off-goal direction tagged with goal_id at P9 without any route/hypothesis/
	// mechanism/asset anchor: the link is unverified, so the hardCap exemption
	// does not apply and the intent is refused.
	blocked := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"离线读本地源码找 sink","goal_id":%d,"priority":9}`, goal))
	if !strings.Contains(blocked, "硬上限") {
		t.Fatalf("unverified goal link must not bypass hardCap, got: %s", blocked)
	}
	// Below hardCap it is created (delivery goals legitimately have no parents),
	// with unverified warning and flag persisted. Free a slot first by stopping one backlog row.
	front, err := ts.Frontier(1)
	if err != nil || len(front) == 0 {
		t.Fatalf("frontier: %v %v", front, err)
	}
	if err := ts.SetNodeState(front[0].ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"离线读本地源码找 sink","goal_id":%d,"priority":5}`, goal))
	if !strings.HasPrefix(out, "intent created:") || !strings.Contains(out, "缺少具体资产/假设/血缘锚点") {
		t.Fatalf("expected unverified warning + creation below hardCap, got: %s", out)
	}
	intentID := lootNodeID(t, out)
	if intentID <= 0 {
		t.Fatalf("intent id: %s", out)
	}
	n, err := ts.GetNode(intentID)
	if err != nil || n == nil {
		t.Fatalf("intent read: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(n.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["goal_link_verified"] != false {
		t.Fatalf("goal_link_verified=%v want false", payload["goal_link_verified"])
	}
}

// TestFreshDivergentGoalIntentIsVerified verifies that a top-level divergent
// hypothesis bound to an open goal (no parent_ids, but carrying a concrete
// route/hypothesis/mechanism or asset anchor) is treated as verified rather than
// penalized as an unlinked branch.
func TestFreshDivergentGoalIntentIsVerified(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	goal, err := ts.AddGoal(map[string]any{"text": "获取目标管理后台控制权"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goal, db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(
		`{"summary":"探索 /api/v2/export 的 SSRF 与内网元数据读取","goal_id":%d,"route":"export-ssrf","hypothesis":"导出接口服务端拉取 URL 可能存在 SSRF","mechanism":"ssrf"}`, goal))
	if !strings.HasPrefix(out, "intent created:") {
		t.Fatalf("fresh divergent goal intent should succeed: %s", out)
	}
	if strings.Contains(out, "goal_link_verified=false") {
		t.Fatalf("fresh divergent goal intent must not be marked unverified: %s", out)
	}
	id := lootNodeID(t, out)
	n, err := ts.GetNode(id)
	if err != nil || n == nil {
		t.Fatalf("read intent: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(n.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["goal_link_verified"] != true {
		t.Fatalf("expected goal_link_verified=true for fresh divergent hypothesis, got %+v", payload)
	}
}
