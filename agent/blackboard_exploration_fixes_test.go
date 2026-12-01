package agent

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/Norma/transcript"

	"github.com/lin9527ya/blade/db"
)

// Bug 4: intent dependency recovery & reopen tools must wake workers as well as planner.
func TestIntentDepsToolsNotifyWorkers(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("deps-wake-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	pre1, err := ts.AddIntent(map[string]any{"summary": "pre1"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	down1, err := ts.AddIntentGraph(
		map[string]any{"summary": "down1", "depends_on": []int64{pre1}, "depends_on_mode": db.DependencyModeStrict},
		5, nil, "planner", []db.IntentEdge{{To: pre1, Rel: db.RelDependsOn}},
	)
	if err != nil {
		t.Fatal(err)
	}
	pre2, err := ts.AddIntent(map[string]any{"summary": "pre2"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	down2, err := ts.AddIntentGraph(
		map[string]any{"summary": "down2", "depends_on": []int64{pre2}, "depends_on_mode": db.DependencyModeStrict},
		5, nil, "planner", []db.IntentEdge{{To: pre2, Rel: db.RelDependsOn}},
	)
	if err != nil {
		t.Fatal(err)
	}
	blockedID, err := ts.AddIntent(map[string]any{"summary": "blocked"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.SetIntentState(blockedID, "blocked"); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(ts, "planner")
	workerWakes, plannerWakes := 0, 0
	tools.SetNotifyWorkers(func() { workerWakes++ })
	tools.SetNotify(func() { plannerWakes++ })

	if out := callTool(t, tools.PlannerTools(), "drop_intent", fmt.Sprintf(`{"intent_id":%d,"reason":"obsolete"}`, pre1)); !strings.Contains(out, "dropped") {
		t.Fatalf("drop_intent failed: %s", out)
	}
	if workerWakes != 1 {
		t.Fatalf("drop_intent unlocking dependents must wake workers, workerWakes=%d", workerWakes)
	}

	if out := callTool(t, tools.PlannerTools(), "set_dependency_mode", fmt.Sprintf(`{"intent_id":%d,"mode":"advisory","reason":"relax"}`, down1)); !strings.Contains(out, "advisory") {
		t.Fatalf("set_dependency_mode failed: %s", out)
	}
	if workerWakes != 2 || plannerWakes < 1 {
		t.Fatalf("set_dependency_mode wakes worker=%d planner=%d", workerWakes, plannerWakes)
	}

	if out := callTool(t, tools.PlannerTools(), "drop_dependency", fmt.Sprintf(`{"intent_id":%d,"prerequisite_id":%d,"reason":"decouple"}`, down2, pre2)); !strings.Contains(out, "dropped dependency") {
		t.Fatalf("drop_dependency failed: %s", out)
	}
	if workerWakes != 3 {
		t.Fatalf("drop_dependency workerWakes=%d, want 3", workerWakes)
	}

	if out := callTool(t, tools.PlannerTools(), "reopen_intent", fmt.Sprintf(`{"intent_id":%d,"reason":"retry"}`, blockedID)); !strings.Contains(out, "reopened") {
		t.Fatalf("reopen_intent failed: %s", out)
	}
	if workerWakes != 4 {
		t.Fatalf("reopen_intent workerWakes=%d, want 4", workerWakes)
	}
}

// Bug 6: MainAgent and Orchestrator scope expansion wake planner via asset trigger / notify,
// while planner's own scope calls do not self-trigger a redundant round.
func TestScopeToolsWakePlannerForMainAgentAndOrchestrator(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	as := d.Assets()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("scope-wake-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{AssetScopePolicy: db.AssetScopePolicyTarget})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	toolsHuman := NewToolSet(ts, "human")
	toolsHuman.SetTaskID(task.ID)
	toolsHuman.SetAssetStore(as, as.Companies())
	var assetMsgs []string
	toolsHuman.SetNotifyUserAsset(func(msg string) { assetMsgs = append(assetMsgs, msg) })

	compOut := callTool(t, toolsHuman.MainAgentTools(), "add_company_scope", fmt.Sprintf(`{"company":"scope-co-%d","scope":"corp-scope.example.com","reason":"whois"}`, time.Now().UnixNano()))
	if strings.Contains(compOut, "错误") || len(assetMsgs) != 1 {
		t.Fatalf("add_company_scope failed or missed wake: assetMsgs=%v out=%s", assetMsgs, compOut)
	}
	taskOut := callTool(t, toolsHuman.MainAgentTools(), "add_task_scope", `{"kind":"root_domain","value":"sub-scope.example.com","reason":"verified"}`)
	if strings.Contains(taskOut, "错误") || len(assetMsgs) != 2 {
		t.Fatalf("add_task_scope failed or missed wake: assetMsgs=%v out=%s", assetMsgs, taskOut)
	}

	toolsOrch := NewToolSet(ts, "orchestrator")
	toolsOrch.SetTaskID(task.ID)
	toolsOrch.SetAssetStore(as, as.Companies())
	orchNotify := 0
	toolsOrch.SetNotify(func() { orchNotify++ })
	_ = callTool(t, []actool.CoreTool{toolsOrch.addTaskScope()}, "add_task_scope", `{"kind":"root_domain","value":"orch-scope.example.com","reason":"verified"}`)
	if orchNotify != 1 {
		t.Fatalf("orchestrator add_task_scope fallback notify=%d, want 1", orchNotify)
	}

	toolsPlanner := NewToolSet(ts, "planner")
	toolsPlanner.SetTaskID(task.ID)
	toolsPlanner.SetAssetStore(as, as.Companies())
	plannerAssets, plannerNotify := 0, 0
	toolsPlanner.SetNotifyUserAsset(func(string) { plannerAssets++ })
	toolsPlanner.SetNotify(func() { plannerNotify++ })
	_ = callTool(t, []actool.CoreTool{toolsPlanner.addTaskScope()}, "add_task_scope", `{"kind":"root_domain","value":"self-scope.example.com","reason":"self"}`)
	if plannerAssets != 0 || plannerNotify != 0 {
		t.Fatalf("planner own scope tool must not self-trigger: assets=%d notify=%d", plannerAssets, plannerNotify)
	}
}

// Bug 7: delta projection includes blocked_intents, paused_intents, cold-revived facts,
// unconsumed+oldest recall, and marks omitted historical sections with delta_omitted.
func TestDeltaProjectionIncludesBlockedPausedColdRevivalAndReadStatus(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("delta-fix-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{AssetScopePolicy: db.AssetScopePolicyTarget})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	if _, err := ts.AddNode(db.KindGoal, map[string]any{"text": "find vuln"}, 0, "open", "user", nil); err != nil {
		t.Fatal(err)
	}
	pre, err := ts.AddIntent(map[string]any{"summary": "prereq intent"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	blockedDown, err := ts.AddIntentGraph(
		map[string]any{"summary": "blocked strict intent", "depends_on": []int64{pre}, "depends_on_mode": db.DependencyModeStrict},
		5, nil, "planner", []db.IntentEdge{{To: pre, Rel: db.RelDependsOn}},
	)
	if err != nil {
		t.Fatal(err)
	}
	pausedID, err := ts.AddNode(db.KindIntent, map[string]any{"summary": "paused intent"}, 5, "paused", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	blockedID, err := ts.AddNode(db.KindIntent, map[string]any{"summary": "blocked old branch"}, 4, "blocked", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	doneIntent, err := ts.AddNode(db.KindIntent, map[string]any{"summary": "done producer"}, 5, "done", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	fhID, err := ts.AddNode(db.KindFoothold, map[string]any{"summary": "shell", "detail": "root"}, 0, db.StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(doneIntent, db.RelYields, fhID); err != nil {
		t.Fatal(err)
	}
	findingID, err := ts.AddNode(db.KindFinding, map[string]any{"summary": "sqli finding"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(doneIntent, db.RelYields, findingID); err != nil {
		t.Fatal(err)
	}

	// Old unconsumed fact + 125 newer unconsumed facts to push oldFact past ListByKind(..., 120).
	oldFact, err := ts.AddNode(db.KindFact, map[string]any{"summary": "oldest unconsumed", "polarity": "positive"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO exploration_nodes(exploration_id, kind, state, payload, content_version)
SELECT $1, 'fact', 'confirmed', jsonb_build_object('summary', 'filler fact ' || gs, 'polarity', 'positive'), 1
FROM generate_series(1, 125) AS gs`, task.ExplorationID); err != nil {
		t.Fatal(err)
	}

	// Cold digest covers revivedFact, but hotIntent is open and derived from revivedFact,
	// so cold-digest render-time revival must keep revivedFact visible in branch_review_facts.
	revivedFact, err := ts.AddNode(db.KindFact, map[string]any{
		"summary":  "revived cold fact",
		"polarity": "positive",
		"detail":   "has secondary upload endpoint",
	}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	digestID, err := ts.AddNode(db.KindDigest, map[string]any{"body": "old chunk"}, 0, "active", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(digestID, db.RelCovers, revivedFact); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddIntentGraph(
		map[string]any{"summary": "revive hot branch"},
		7, nil, "planner", []db.IntentEdge{{From: revivedFact, Rel: db.RelDerivedFrom}},
	); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(ts, "planner")
	tools.SetTaskID(task.ID)
	bb := tools.blackboardDeltaData(0, 20, "")

	for _, forbid := range []string{"cold_digests", "folded_intents", "related_tasks", "attention_status", "task", "campaign", "asset_scope"} {
		if _, exists := bb[forbid]; exists {
			t.Fatalf("delta view must omit forbidden key %q", forbid)
		}
	}
	blocked, _ := bb["blocked_intents"].([]db.BlockedOpenIntent)
	if len(blocked) != 1 || blocked[0].IntentID != blockedDown {
		t.Fatalf("delta blocked_intents = %+v, want [%d]", blocked, blockedDown)
	}
	pausedRows, _ := bb["paused_intents"].([]map[string]any)
	if len(pausedRows) != 1 || pausedRows[0]["id"] != pausedID {
		t.Fatalf("delta paused_intents = %+v, want [%d]", pausedRows, pausedID)
	}
	branchRows, _ := bb["branch_review_facts"].([]map[string]any)
	sawRevived := false
	for _, r := range branchRows {
		if r["id"] == revivedFact {
			sawRevived = true
			break
		}
	}
	if !sawRevived {
		t.Fatalf("cold-covered fact with live child intent should revive in branch_review_facts: %+v", branchRows)
	}
	if _, ok := bb["unconsumed_facts"]; !ok {
		t.Fatal("delta view missing unconsumed_facts")
	}
	oldestRows, _ := bb["attention_oldest_facts"].([]map[string]any)
	sawOldest := false
	for _, r := range oldestRows {
		if r["id"] == oldFact {
			sawOldest = true
			break
		}
	}
	if !sawOldest {
		t.Fatalf("attention_oldest_facts missing %d even though newer unconsumed_facts exist: %+v", oldFact, oldestRows)
	}

	recentRows, _ := bb["recent_done_intents"].([]map[string]any)
	sawDone := false
	for _, r := range recentRows {
		if r["id"] == doneIntent {
			sawDone = true
			break
		}
	}
	if !sawDone {
		t.Fatalf("delta recent_done_intents missing terminal intent %d: %+v", doneIntent, recentRows)
	}
	unresolvedRows, _ := bb["attention_oldest_unresolved"].([]map[string]any)
	sawBlocked := false
	for _, r := range unresolvedRows {
		if r["id"] == blockedID {
			sawBlocked = true
			break
		}
	}
	if !sawBlocked {
		t.Fatalf("delta attention_oldest_unresolved missing blocked intent %d: %+v", blockedID, unresolvedRows)
	}
	rs, _ := bb["read_status"].(map[string]any)
	sections, _ := rs["sections"].(map[string]db.ReadStatus)
	for _, omitted := range []string{"recent_facts", "finding_list", "footholds", "credentials"} {
		if st := sections[omitted]; st.State != "delta_omitted" || st.ReadMore == "" {
			t.Fatalf("section %s should have delta_omitted status, got %+v", omitted, st)
		}
	}
	if st := sections["open_intents"]; st.State != "complete" || st.SampleCount < 2 {
		t.Fatalf("open_intents read_status = %+v, want complete >=2", st)
	}
	if st := sections["paused_intents"]; st.State != "complete" || st.SampleCount != 1 {
		t.Fatalf("paused_intents read_status = %+v, want complete count=1", st)
	}
}

// Bug 8 & 11a: Round-5 full reconcile preserves previous delta cursors and
// invalidateHotContextSeg evicts stale hot sessions from a different expID.
func TestPlannerRound5ReconcileKeepsCursorAndInvalidateHotSegChecksExpID(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("reconcile-cur-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	firstFact, err := ts.AddNode(db.KindFact, map[string]any{"summary": "initial baseline fact"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}

	prov := &recordingProvider{text: "ok"}
	tx := transcript.NewStore(filepath.Join(t.TempDir(), "transcripts"))
	p := NewPlanner(prov, "m", t.TempDir(), tx, 0, 4)
	p.SetNonStreaming(func() bool { return true })

	for r := 0; r <= plannerFullReconcileEvery; r++ {
		if r == 1 {
			if _, err := ts.AddNode(db.KindFact, map[string]any{"summary": "round 1 delta fact"}, 0, "confirmed", "worker", nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := p.Plan(t.Context(), task.ID, d.Assets(), ts, "g", nil, nil); err != nil {
			t.Fatalf("round %d: %v", r, err)
		}
	}
	lastReq := prov.last()
	userText := lastReq.Messages[len(lastReq.Messages)-1].Text()
	if strings.Contains(userText, "【本轮增量态势") {
		t.Fatalf("round %d should perform bounded full reconcile instead of delta", plannerFullReconcileEvery)
	}
	if strings.Contains(userText, `"cursor":0`) {
		t.Fatalf("round %d reconcile should keep non-zero cursor rather than resetting to 0", plannerFullReconcileEvery)
	}
	if !strings.Contains(userText, fmt.Sprintf(`"cursor":%d`, firstFact)) && strings.Contains(userText, fmt.Sprintf(`"id":%d,"kind":"fact"`, firstFact)) {
		t.Fatalf("round %d reconcile events should not replay cursor-0 firstFact=%d", plannerFullReconcileEvery, firstFact)
	}

	// Bug 11a: invalidating a different expID drops the stale hot session too.
	p.hotMu.Lock()
	p.hotExpID = ts.ID()
	p.hotContextSeg = 0
	p.hotMu.Unlock()
	p.invalidateHotContextSeg(ts.ID()+999, 0)
	p.hotMu.Lock()
	hotAfter := p.hot
	p.hotMu.Unlock()
	if hotAfter != nil {
		t.Fatal("invalidateHotContextSeg must close hot session from a different exploration id")
	}
}

// Bug 9: graphOverviewData uses scoped lineage queries so >5000 older edges
// never truncate lineage/ad_reachable for displayed nodes.
func TestGraphOverviewLineageWithout5000EdgeTruncation(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("edge-cap-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{AssetScopePolicy: db.AssetScopePolicyTarget})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	// Seed 105 low-ID filler facts and >5000 filler edges first so Edges(5000) ordered
	// by src_id would be exhausted long before the newer nodes below.
	if _, err := d.Exec(`INSERT INTO exploration_nodes(exploration_id, kind, state, payload, content_version)
SELECT $1, 'fact', 'confirmed', jsonb_build_object('summary', 'filler ' || gs), 1
FROM generate_series(1, 105) AS gs`, task.ExplorationID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`WITH fs AS (
  SELECT id FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' ORDER BY id
)
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
SELECT $1, a.id, 'derived_from', b.id
FROM fs a CROSS JOIN fs b
WHERE a.id <> b.id
LIMIT 5050`, task.ExplorationID); err != nil {
		t.Fatal(err)
	}

	goalID, err := ts.AddNode(db.KindGoal, map[string]any{"text": "take dc"}, 0, "open", "user", nil)
	if err != nil {
		t.Fatal(err)
	}
	factID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "recent portal", "polarity": "positive"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := ts.AddIntentGraph(
		map[string]any{"summary": "pwn recent portal", "goal_id": goalID},
		9, nil, "planner",
		[]db.IntentEdge{{From: goalID, Rel: db.RelSpawns}, {From: factID, Rel: db.RelDerivedFrom}},
	)
	if err != nil {
		t.Fatal(err)
	}
	findingID, err := ts.AddNode(db.KindFinding, map[string]any{"summary": "portal rce"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(intentID, db.RelYields, findingID); err != nil {
		t.Fatal(err)
	}
	fhID, err := ts.AddNode(db.KindFoothold, map[string]any{"summary": "shell"}, 0, db.StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(intentID, db.RelYields, fhID); err != nil {
		t.Fatal(err)
	}
	adID, err := ts.AddNode(db.KindADObject, map[string]any{"name": "DC-EDGE.TEST", "owned": false}, 0, db.StateADActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(fhID, db.RelReaches, adID); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(ts, "planner")
	tools.SetTaskID(task.ID)
	data := tools.graphOverviewData()

	if total, ok := data["edges_total"].(int64); !ok || total < 5050 {
		if totalInt, ok2 := data["edges_total"].(int); !ok2 || totalInt < 5050 {
			t.Fatalf("edges_total = %v (%T), want >= 5050", data["edges_total"], data["edges_total"])
		}
	}
	if note, exists := data["edges_window_note"]; exists {
		t.Fatalf("scoped lineage queries must not emit edges_window_note: %v", note)
	}
	var openItem map[string]any
	for _, it := range data["open_intents"].([]map[string]any) {
		if it["id"] == intentID {
			openItem = it
			break
		}
	}
	if openItem == nil {
		t.Fatalf("missing high-ID intent %d in open_intents", intentID)
	}
	pk, _ := openItem["parent_kinds"].(map[string]string)
	if pk[strconv.FormatInt(goalID, 10)] != "goal" || pk[strconv.FormatInt(factID, 10)] != "fact" {
		t.Fatalf("missing scoped parent_kinds beyond 5000 edges: %+v", openItem)
	}
	yk, _ := openItem["yield_kinds"].(map[string]string)
	if yk[strconv.FormatInt(findingID, 10)] != "finding" {
		t.Fatalf("missing scoped yield_kinds beyond 5000 edges: %+v", openItem)
	}
	reach, _ := data["ad_reachable"].([]map[string]any)
	if len(reach) != 1 || reach[0]["object"] != "DC-EDGE.TEST" {
		t.Fatalf("ad_reachable missing beyond 5000 edges: %+v", reach)
	}
	// Ensure marshal/unmarshal stays clean for recent_done/etc.
	raw, _ := json.Marshal(data)
	if len(raw) == 0 {
		t.Fatal("empty overview JSON")
	}
}
