package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestRouteA_AddIntentMinimalPhysicalGatesAndBranchRoot(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	// Even with an open goal, Route A add_intent does not force goal_id or goal_unlinked_reason.
	if _, err := ts.AddGoal(map[string]any{"text": "get root shell"}, "planner"); err != nil {
		t.Fatal(err)
	}

	out1 := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"probe /api/login auth flow","priority":7}`)
	if !strings.HasPrefix(out1, "intent created:") {
		t.Fatalf("expected unlinked intent created without forced goal_id, got: %s", out1)
	}
	id1 := lootNodeID(t, out1)
	n1, err := ts.GetNode(id1)
	if err != nil || n1 == nil || n1.BranchRootID != id1 {
		t.Fatalf("top-level intent must set branch_root_id to itself (%d), got %+v err=%v", id1, n1, err)
	}

	// Duplicate summary is NOT implicitly merged/swallowed.
	outDup := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"probe /api/login auth flow","priority":7}`)
	if !strings.HasPrefix(outDup, "intent created:") {
		t.Fatalf("expected second intent created without silent dedup merge, got: %s", outDup)
	}
	idDup := lootNodeID(t, outDup)
	if idDup == id1 {
		t.Fatalf("expected distinct intent IDs without implicit dedup merge, both got %d", id1)
	}

	// Child intent inherits branch_root_id from its non-origin parent fact.
	factID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "found jwt endpoint"}, 5, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.SetBranchRootID(factID, id1); err != nil {
		t.Fatal(err)
	}
	outChild := callTool(t, tools.PlannerTools(), "add_intent", fmt.Sprintf(`{"summary":"test jwt none alg","parent_ids":[%d],"priority":9}`, factID))
	if !strings.HasPrefix(outChild, "intent created:") {
		t.Fatalf("child intent failed: %s", outChild)
	}
	childID := lootNodeID(t, outChild)
	childNode, err := ts.GetNode(childID)
	if err != nil || childNode == nil || childNode.BranchRootID != id1 {
		t.Fatalf("child intent should inherit branch_root_id=%d, got %+v", id1, childNode)
	}

	// Empty summary and invalid parent_id are still physically rejected.
	if res := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"   "}`); !strings.Contains(res, "summary 不能为空") {
		t.Fatalf("empty summary should fail: %s", res)
	}
	if res := callTool(t, tools.PlannerTools(), "add_intent", `{"summary":"x","parent_ids":[999999999]}`); !strings.Contains(res, "不存在") {
		t.Fatalf("invalid parent_id should fail: %s", res)
	}
}

func TestRouteA_QueryEntitiesMarkFactStaleAndProjection(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	factID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "leaked JWT signing secret key-xyz"}, 5, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	refID, err := ts.AddRefutedFact(0, "SQLi blocked by WAF", "403", "need origin bypass", "verifier", nil)
	if err != nil {
		t.Fatal(err)
	}

	// mark_fact_stale records append-only tail notice without mutating payload.
	staleOut := callTool(t, tools.PlannerTools(), "mark_fact_stale", fmt.Sprintf(`{"fact_id":%d,"reason":"secret rotated"}`, factID))
	if !strings.Contains(staleOut, "标记为 stale") {
		t.Fatalf("mark_fact_stale unexpected: %s", staleOut)
	}

	// query_entities finds both historical and refuted nodes.
	qOut := callTool(t, tools.PlannerTools(), "query_entities", `{"keyword":"JWT","limit":10}`)
	if !strings.Contains(qOut, fmt.Sprintf(`"id":%d`, factID)) || !strings.Contains(qOut, `"is_stale":true`) {
		t.Fatalf("query_entities missing stale JWT fact: %s", qOut)
	}
	qRef := callTool(t, tools.PlannerTools(), "query_entities", `{"tag":"refuted","limit":10}`)
	if !strings.Contains(qRef, fmt.Sprintf(`"id":%d`, refID)) {
		t.Fatalf("query_entities tag=refuted missing #%d: %s", refID, qRef)
	}

	// Route A projection includes refuted_paths & stale_notices and drops noisy heuristic sections.
	ov := tools.graphOverviewData()
	for _, banned := range []string{"frontier_budget", "drift", "exploration_focus", "route_scorecard", "exploration_hint", "system_advisories"} {
		if _, exists := ov[banned]; exists {
			t.Fatalf("Route A overview must omit noisy diagnostic key %q", banned)
		}
	}
	raw, _ := json.Marshal(ov)
	s := string(raw)
	if !strings.Contains(s, `"refuted_paths"`) || !strings.Contains(s, `"stale_notices"`) || !strings.Contains(s, "secret rotated") {
		t.Fatalf("Route A overview missing refuted_paths/stale_notices: %s", s)
	}

	// Worker dynamic tail helper includes both refuted and stale notices.
	tail := renderWorkerRefutedAndStale(ts, nil)
	if !strings.Contains(tail, "SQLi blocked by WAF") || !strings.Contains(tail, "secret rotated") {
		t.Fatalf("renderWorkerRefutedAndStale missing expected notices:\n%s", tail)
	}
}
