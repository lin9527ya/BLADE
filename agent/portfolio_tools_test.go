package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestReprioritizeAndFocusTools(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	tools.SetWorkerConcurrency(2)

	lowOut := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"泛侦察资产 A","route":"recon-a","priority":4}`)
	highOut := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"深挖 /admin RCE","route":"admin-rce","priority":6}`)
	lowID := lootNodeID(t, lowOut)
	highID := lootNodeID(t, highOut)

	focusOut := callTool(t, tools.PlannerTools(), "set_exploration_focus", `{
		"mode":"deepen",
		"focus_routes":["admin-rce"],
		"focus_note":"命中后台认证绕过，集中打穿",
		"reason":"发现强突破信号"
	}`)
	if !strings.Contains(focusOut, `"mode":"deepen"`) {
		t.Fatalf("set_exploration_focus unexpected output: %s", focusOut)
	}

	repriOut := callTool(t, tools.PlannerTools(), "reprioritize_intents", fmt.Sprintf(`{
		"items":[
			{"intent_id":%d,"priority":10,"action":"keep"},
			{"intent_id":%d,"priority":2,"action":"park"}
		],
		"reason":"集中算力攻克 admin-rce，暂时挂起外围侦察"
	}`, highID, lowID))
	if !strings.Contains(repriOut, `"updated":2`) {
		t.Fatalf("reprioritize_intents unexpected output: %s", repriOut)
	}

	lowNode, err := ts.GetNode(lowID)
	if err != nil || lowNode == nil || lowNode.State != "paused" || lowNode.Priority != 2 {
		t.Fatalf("expected parked paused P2 node, got %+v (%v)", lowNode, err)
	}
	highNode, err := ts.GetNode(highID)
	if err != nil || highNode == nil || highNode.State != "open" || highNode.Priority != 10 {
		t.Fatalf("expected open P10 node, got %+v (%v)", highNode, err)
	}

	// Delta overview must surface priority, schedule, focus, budget, and scorecard.
	ver, _ := ts.BlackboardVersion(t.Context())
	delta := tools.blackboardDeltaData(20, ver.Cursor())
	openRows, _ := delta["open_intents"].([]map[string]any)
	if len(openRows) == 0 || openRows[0]["id"] != highID || openRows[0]["priority"] != 10 {
		t.Fatalf("delta open_intents missing dispatch head / priority: %+v", delta["open_intents"])
	}
	if _, ok := delta["exploration_focus"]; !ok {
		t.Fatalf("delta missing exploration_focus: %+v", delta)
	}
	if budget, ok := delta["frontier_budget"].(map[string]any); !ok || budget["paused_deferred"] != 1 {
		t.Fatalf("delta missing paused_deferred count in frontier_budget: %+v", delta["frontier_budget"])
	}
	if _, ok := delta["route_scorecard"]; !ok {
		t.Fatalf("delta missing route_scorecard: %+v", delta)
	}
}

func goalRow0(t *testing.T, ts *db.ExplorationStore) int64 {
	t.Helper()
	gs, err := ts.ListByKind(db.KindGoal, 1)
	if err != nil || len(gs) == 0 {
		t.Fatalf("goal read: %v", err)
	}
	return gs[0].ID
}

func TestAddIntentBackpressureAllowsHighPriorityBreakthroughs(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	tools.SetWorkerConcurrency(2) // softCap=10, hardCap=20

	// An open goal must exist: self-assigned priority only matters (and only may
	// be distrusted) while there is a goal to serve. Link the seed intent so the
	// shared unlinked quota is not consumed by the fixture.
	if _, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goalRow0(t, ts), db.RelSpawns, seed); err != nil {
		t.Fatal(err)
	}
	goalID := goalRow0(t, ts)

	// Fill up to hardCap directly via store (already includes 1 open intent from
	// newToolWorker). Backlog rows are goal-linked so the shared unlinked quota
	// does not intercept the request before the hardCap check.
	for i := 0; i < 19; i++ {
		if _, err := ts.AddIntentGraph(map[string]any{"summary": fmt.Sprintf("backlog %d", i), "goal_id": goalRow0(t, ts)}, 5, nil, "planner", []db.IntentEdge{{From: goalRow0(t, ts), Rel: db.RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}

	// Low/medium breadth intent must be rejected cleanly at hardCap.
	out := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"常规低优先广度","priority":5,"goal_id":`+fmt.Sprint(goalID)+`}`)
	if !strings.Contains(out, "硬上限") {
		t.Fatalf("expected hard cap refusal for P5 filler, got: %s", out)
	}

	// Self-assigned priority alone must NOT bypass hardCap while open goals exist:
	// the planner can always write 8-10 on whatever it just invented.
	selfOut := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"自评高优但无目标","priority":9,"goal_unlinked_reason":"exploration"}`)
	if !strings.Contains(selfOut, "硬上限") {
		t.Fatalf("self-assigned P9 without a goal must not bypass hardCap, got: %s", selfOut)
	}

	// Priority >= 8 bypasses hardCap only when the goal link is verified on the
	// host (parent/asset traceable to the goal's branch). Attach a fact yielded by
	// the goal's seed branch — parent_ids only accept evidence nodes.
	seedFact, err := ts.AddFactGraph(map[string]any{"summary": "后台指纹已确认"}, "worker", nil, seed, nil)
	if err != nil {
		t.Fatal(err)
	}
	highOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"高优漏洞利用链","priority":9,"goal_id":%d,"parent_ids":[%d]}`, goalID, seedFact))
	if !strings.HasPrefix(highOut, "intent created:") {
		t.Fatalf("expected goal-linked P9 breakthrough to bypass hardCap, got: %s", highOut)
	}

	// Finding-derived child intent must bypass hardCap even at default priority.
	findingID, err := ts.AddNode(db.KindFinding, map[string]any{"summary": "confirmed sqli", "vulnclass": "sqli", "severity": "high"}, 0, "confirmed", "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	childOut := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"利用 sqli 拿凭据","parent_ids":[%d],"goal_id":%d}`, findingID, goalID))
	if !strings.HasPrefix(childOut, "intent created:") {
		t.Fatalf("expected finding-derived child to bypass hardCap, got: %s", childOut)
	}
}

func TestFrontierBudgetAndBannerIdleWorkerSignals(t *testing.T) {
	tools, ts, seedID := newToolWorker(t)
	tools.SetWorkerConcurrency(3) // softCap=6, hardCap=12, explore standby_target=3

	// Claim seeded intent so 1 worker runs, 0 claimable, 2 workers idle.
	if ok, err := ts.ClaimIntent(seedID, "worker#seed", db.IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim seed intent: %v %v", ok, err)
	}
	parkedID, err := ts.AddIntent(map[string]any{"summary": "备份支线"}, 4, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	park := "park"
	if _, err := ts.BatchUpdateIntents("park for focus", []db.ReprioritizeIntentUpdate{{IntentID: parkedID, Action: park}}); err != nil {
		t.Fatal(err)
	}

	budget, err := tools.frontierBudgetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if budget.Workers != 3 || budget.Running != 1 || budget.Claimable != 0 || budget.IdleWorkers != 2 || budget.PausedDeferred != 1 || budget.StandbyTarget != 3 || budget.StandbyDeficit != 3 {
		t.Fatalf("unexpected budget snapshot: %+v", budget)
	}
	budgetMap := budget.toMap()
	rec, _ := budgetMap["recommendation"].(string)
	if !strings.Contains(rec, "2 个空闲 Worker") {
		t.Fatalf("expected idle worker recommendation, got %q", rec)
	}
	banner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": budgetMap})
	for _, want := range []string{"算力空闲提醒", "空闲 Worker=2 / 总=3", "paused_deferred=1", "reprioritize_intents", "standby_target=3"} {
		if !strings.Contains(banner, want) {
			t.Fatalf("banner missing %q:\n%s", want, banner)
		}
	}

	// Overloaded queue (claimable >= softCap=12) suppresses idle/standby nudges and restores backpressure banner.
	for i := 0; i < 12; i++ {
		if _, err := ts.AddIntent(map[string]any{"summary": fmt.Sprintf("queue %d", i)}, 5, nil, "planner"); err != nil {
			t.Fatal(err)
		}
	}
	overBudget, err := tools.frontierBudgetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if overBudget.IdleWorkers != 0 || !overBudget.Overloaded || overBudget.StandbyDeficit != 0 {
		t.Fatalf("expected overloaded with 0 idle/standby deficit, got %+v", overBudget)
	}
	overBanner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": overBudget.toMap()})
	if !strings.Contains(overBanner, "队列背压提示") {
		t.Fatalf("expected overload banner, got %q", overBanner)
	}
}

func TestFrontierBudgetStandbyTargetPure(t *testing.T) {
	// Pure target & deficit calculation matrix.
	for _, tc := range []struct {
		workers int
		mode    string
		want    int
	}{
		{1, db.ExploreModeDeepen, 1},
		{2, db.ExploreModeDeepen, 1},
		{3, db.ExploreModeDeepen, 1},
		{4, db.ExploreModeDeepen, 2},
		{8, db.ExploreModeDeepen, 2},
		{1, db.ExploreModeExplore, 1},
		{3, db.ExploreModeExplore, 3},
		{4, db.ExploreModeExplore, 4},
		{8, db.ExploreModeExplore, 4},
	} {
		if got := computeStandbyTarget(tc.workers, tc.mode); got != tc.want {
			t.Fatalf("computeStandbyTarget(%d, %q) = %d, want %d", tc.workers, tc.mode, got, tc.want)
		}
	}
	if got := computeStandbyDeficit(4, 4, 0, 2); got != 2 {
		t.Fatalf("full running + 0 claimable deficit = %d, want 2", got)
	}
	if got := computeStandbyDeficit(4, 2, 2, 2); got != 2 {
		t.Fatalf("empty slots consume claimable first, deficit = %d, want 2", got)
	}
	if got := computeStandbyDeficit(4, 4, 1, 2); got != 1 {
		t.Fatalf("1 standby item deficit = %d, want 1", got)
	}
	if got := computeStandbyDeficit(4, 4, 2, 2); got != 0 {
		t.Fatalf("satisfied standby deficit = %d, want 0", got)
	}

	// Scaling budget caps & nil-store snapshot defaults.
	nilTools := NewToolSet(nil, "planner")
	for _, tc := range []struct {
		workers  int
		wantSoft int
		wantHard int
	}{
		{2, 10, 20},
		{3, 10, 20},
		{4, 12, 20},
		{8, 24, 40},
	} {
		nilTools.SetWorkerConcurrency(tc.workers)
		soft, hard := nilTools.frontierBudgetCaps()
		if soft != tc.wantSoft || hard != tc.wantHard {
			t.Fatalf("workers=%d caps=(%d,%d), want (%d,%d)", tc.workers, soft, hard, tc.wantSoft, tc.wantHard)
		}
		snap, err := nilTools.frontierBudgetSnapshot()
		if err != nil {
			t.Fatalf("nil-store snapshot error: %v", err)
		}
		if snap.SoftCap != tc.wantSoft || snap.HardCap != tc.wantHard || snap.IdleWorkers != tc.workers {
			t.Fatalf("unexpected nil-store snapshot for workers=%d: %+v", tc.workers, snap)
		}
	}

	// Banner & recommendation transitions across thin-standby, satisfied-standby, idle, and overload.
	thinInfo := frontierBudgetInfo{
		Workers: 4, Running: 4, Claimable: 0, IdleWorkers: 0,
		FocusMode: db.ExploreModeDeepen, StandbyTarget: 2, StandbyDeficit: 2,
		SoftCap: 8, HardCap: 12,
	}
	thinMap := thinInfo.toMap()
	if rec, _ := thinMap["recommendation"].(string); !strings.Contains(rec, "待领缓冲偏薄") || !strings.Contains(rec, "standby_target=2") {
		t.Fatalf("unexpected thin standby recommendation: %q", rec)
	}
	thinBanner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": thinMap})
	for _, want := range []string{"队列缓冲提示", "standby_target=2", "待领缺口=2", "0 新增"} {
		if !strings.Contains(thinBanner, want) {
			t.Fatalf("thin standby banner missing %q:\n%s", want, thinBanner)
		}
	}

	healthyInfo := frontierBudgetInfo{
		Workers: 4, Running: 4, Claimable: 2, IdleWorkers: 0,
		FocusMode: db.ExploreModeDeepen, StandbyTarget: 2, StandbyDeficit: 0,
		SoftCap: 8, HardCap: 12,
	}
	if _, hasRec := healthyInfo.toMap()["recommendation"]; hasRec {
		t.Fatalf("expected no recommendation when standby is satisfied, got %+v", healthyInfo.toMap())
	}
	if got := renderFrontierBudgetBanner(map[string]any{"frontier_budget": healthyInfo.toMap()}); got != "" {
		t.Fatalf("expected empty banner when standby is healthy, got %q", got)
	}

	idleInfo := frontierBudgetInfo{
		Workers: 3, Running: 1, Claimable: 0, IdleWorkers: 2, PausedDeferred: 1,
		FocusMode: db.ExploreModeExplore, StandbyTarget: 3, StandbyDeficit: 3,
		SoftCap: 6, HardCap: 12,
	}
	idleBanner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": idleInfo.toMap()})
	for _, want := range []string{"算力空闲提醒", "空闲 Worker=2 / 总=3", "paused_deferred=1", "standby_target=3"} {
		if !strings.Contains(idleBanner, want) {
			t.Fatalf("idle banner missing %q:\n%s", want, idleBanner)
		}
	}
}

func TestFrontierBudgetStandbyTargetIntegration(t *testing.T) {
	// End-to-end deepen standby nudge banner when 4/4 workers are busy with 0 claimable.
	tools, ts, seedID := newToolWorker(t)
	tools.SetWorkerConcurrency(4)
	if ok, err := ts.ClaimIntent(seedID, "worker#0", db.IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim seed: %v %v", ok, err)
	}
	for i := 1; i <= 3; i++ {
		id, err := ts.AddIntent(map[string]any{"summary": fmt.Sprintf("active %d", i)}, 6, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := ts.ClaimIntent(id, fmt.Sprintf("worker#%d", i), db.IntentLeaseTTL); err != nil || !ok {
			t.Fatalf("claim worker %d: %v %v", i, ok, err)
		}
	}
	focusOut := callTool(t, tools.PlannerTools(), "set_exploration_focus", `{"mode":"deepen","focus_routes":["rce"],"reason":"深挖焦点"}`)
	if !strings.Contains(focusOut, `"mode":"deepen"`) {
		t.Fatalf("unexpected focus output: %s", focusOut)
	}
	thinBudget, err := tools.frontierBudgetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if thinBudget.IdleWorkers != 0 || thinBudget.StandbyTarget != 2 || thinBudget.StandbyDeficit != 2 {
		t.Fatalf("expected 4/4 deepen thin standby snapshot, got %+v", thinBudget)
	}
	thinMap := thinBudget.toMap()
	if rec, _ := thinMap["recommendation"].(string); !strings.Contains(rec, "待领缓冲偏薄") || !strings.Contains(rec, "standby_target=2") {
		t.Fatalf("unexpected thin standby recommendation: %q", rec)
	}
	thinBanner := renderFrontierBudgetBanner(map[string]any{"frontier_budget": thinMap})
	for _, want := range []string{"队列缓冲提示", "standby_target=2", "待领缺口=2", "0 新增"} {
		if !strings.Contains(thinBanner, want) {
			t.Fatalf("thin standby banner missing %q:\n%s", want, thinBanner)
		}
	}

	// Topping up 2 high-value standby intents satisfies the buffer cleanly with no banner noise.
	for i := 0; i < 2; i++ {
		if _, err := ts.AddIntent(map[string]any{"summary": fmt.Sprintf("standby %d", i)}, 8, nil, "planner"); err != nil {
			t.Fatal(err)
		}
	}
	fullBudget, err := tools.frontierBudgetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if fullBudget.StandbyDeficit != 0 || fullBudget.Overloaded {
		t.Fatalf("expected satisfied non-overloaded standby, got %+v", fullBudget)
	}
	if got := renderFrontierBudgetBanner(map[string]any{"frontier_budget": fullBudget.toMap()}); got != "" {
		t.Fatalf("expected empty banner when standby is healthy, got %q", got)
	}
}

func TestReprioritizeIntentsRetireAction(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	id, err := ts.AddIntent(map[string]any{"summary": "过时低收益支线"}, 4, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "reprioritize_intents", fmt.Sprintf(`{
		"items":[{"intent_id":%d,"action":"retire"}],
		"reason":"永久封存已过时支线"
	}`, id))
	if !strings.Contains(out, `"updated":1`) || !strings.Contains(out, `"new_state":"paused"`) {
		t.Fatalf("expected retire update, got: %s", out)
	}
	n, err := ts.GetNode(id)
	if err != nil || n == nil || n.State != "paused" {
		t.Fatalf("retired intent should be paused, got %+v err=%v", n, err)
	}
	if unparked, err := ts.AutoUnparkDeferred(10); err != nil || len(unparked) != 0 {
		t.Fatalf("retired intent must not auto-unpark: unparked=%v err=%v", unparked, err)
	}
}

func TestComputeBreadthDeficitMatrix(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		workers, reserve, liveRoutes, dominant int
		idle, want                             int
	}{
		{"no reserve", 2, 0, 1, 1, 2, 0},
		{"no live route", 4, 1, 0, 0, 4, 0},
		{"single route with idle", 4, 1, 1, 1, 3, 1},
		{"single route dominant full", 4, 1, 1, 3, 0, 1},
		{"single route not full no idle", 4, 1, 1, 1, 0, 0},
		{"two routes", 4, 1, 2, 3, 0, 0},
	} {
		if got := computeBreadthDeficit(tc.workers, tc.reserve, tc.liveRoutes, tc.dominant, tc.idle); got != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}

func TestFrontierBudgetBreadthState(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	tools.SetWorkerConcurrency(4)
	// newToolWorker seeds one live intent; with 4 workers there is idle capacity
	// but only one route, so breadth reserve has no alternative candidate.
	budget, err := tools.frontierBudgetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if budget.BreadthReserve != 1 || budget.BreadthLiveRoutes != 1 || budget.BreadthDeficit != 1 {
		t.Fatalf("unexpected breadth state: %+v", budget)
	}
	if got := budget.toMap()["breadth_deficit"]; got != 1 {
		t.Fatalf("breadth_deficit not exposed: %+v", budget.toMap())
	}
	// A second named route closes the deficit.
	if _, err := ts.AddIntent(map[string]any{
		"summary": "auth route", "contract": map[string]any{"route": "auth"},
	}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	budget, err = tools.frontierBudgetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if budget.BreadthLiveRoutes != 2 || budget.BreadthDeficit != 0 {
		t.Fatalf("second route should close breadth deficit: %+v", budget)
	}
}

func TestPlannerPromptHasAdaptiveBreadthFloor(t *testing.T) {
	body := plannerSystem("goal", "/d", "/w")
	for _, want := range []string{"探索期广度下限", "breadth_deficit", "至少 1 条", "不同 route", "操作约束"} {
		if !strings.Contains(body, want) {
			t.Fatalf("planner prompt missing %q", want)
		}
	}
}

func TestAddIntentBreadthWarningIsNonBlocking(t *testing.T) {
	tools, _, _ := newToolWorker(t)
	tools.SetWorkerConcurrency(4)
	// Same implicit route as the seeded intent: created successfully, warning only.
	out := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"同路线继续深挖"}`)
	if !strings.HasPrefix(out, "intent created:") || !strings.Contains(out, "breadth_warning") {
		t.Fatalf("expected non-blocking breadth warning, got: %s", out)
	}
	// A distinct route is accepted without the warning.
	out = callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"独立 auth 入口","route":"auth","risk_area":"authz","priority":5}`)
	if !strings.HasPrefix(out, "intent created:") || strings.Contains(out, "breadth_warning") {
		t.Fatalf("distinct route should satisfy breadth floor, got: %s", out)
	}
}

func TestOpenIntentWindowExposesBreadthReservation(t *testing.T) {
	tools, ts, seedID := newToolWorker(t)
	tools.SetWorkerConcurrency(4)
	if err := ts.SetNodeState(seedID, "done"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		id, err := ts.AddIntent(map[string]any{
			"summary": fmt.Sprintf("hot running %d", i), "contract": map[string]any{"route": "hot-rce"},
		}, 9, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := ts.ClaimIntent(id, fmt.Sprintf("worker#%d", i), db.IntentLeaseTTL); err != nil || !ok {
			t.Fatalf("claim hot %d: %v %v", i, ok, err)
		}
	}
	hotOpen, err := ts.AddIntent(map[string]any{
		"summary": "hot next", "contract": map[string]any{"route": "hot-rce"},
	}, 9, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	authOpen, err := ts.AddIntent(map[string]any{
		"summary": "auth alternative", "contract": map[string]any{"route": "auth"},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	_ = hotOpen
	window := tools.openIntentWindow(20)
	if len(window) == 0 || window[0].ID != authOpen || window[0].Schedule == nil || window[0].Schedule.SelectionReason != "breadth_slot_reserve" {
		t.Fatalf("expected breadth-reserved auth intent first, got %+v", window)
	}
}

func TestFrontierBudgetExposesGoalGap(t *testing.T) {
	info := frontierBudgetInfo{GoalGapCount: 2, GoalGapIDs: []int64{7, 8}, GoalWaitingOnly: 1, BreadthReason: "先补目标缺口"}
	m := info.toMap()
	if m["goal_gap_count"] != 2 || m["goal_waiting_only_count"] != 1 || m["breadth_reason"] != "先补目标缺口" {
		t.Fatalf("map=%+v", m)
	}
	if ids, _ := m["goal_gap_ids"].([]int64); len(ids) != 2 {
		t.Fatalf("ids=%v", m["goal_gap_ids"])
	}
}

func TestSanitizeFreeRiskAreaPreservesOpenLabels(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"deserialization", "deserialization"},
		{"  Cache Poisoning ", "cache-poisoning"},
		{"prototype_pollution", "prototype_pollution"},
		{"", ""},
	} {
		if got := sanitizeFreeRiskArea(tc.in); got != tc.want {
			t.Fatalf("sanitizeFreeRiskArea(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
