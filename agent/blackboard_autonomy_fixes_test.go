package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestDropIntentAllowsWaitingIntents(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	waitingID, err := ts.AddIntent(map[string]any{
		"summary":  "等待前置条件的分支",
		"requires": []map[string]any{{"type": "fact", "key": "never_coming"}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	n, _ := ts.GetNode(waitingID)
	if n == nil || n.State != "waiting" {
		t.Fatalf("expected waiting state, got %+v", n)
	}
	out := callTool(t, tools.PlannerTools(), "drop_intent", fmt.Sprintf(`{"intent_id":%d,"reason":"前置条件已无必要"}`, waitingID))
	if !strings.HasPrefix(out, "dropped:") {
		t.Fatalf("drop_intent must accept waiting intent, got: %s", out)
	}
}

func TestProjectionSeparatesHumanHintsAndSystemAdvisories(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	humanID, err := ts.AddNode(db.KindHint, map[string]any{"text": "重点测支付接口", "source": db.HintSourceHuman}, 0, db.StateHintActive, "human", nil)
	if err != nil {
		t.Fatal(err)
	}
	sysID, _, err := ts.AddSystemHint(db.SystemHintSpec{
		Source: db.HintSourceKnowledge,
		Text:   "双身份响应差异：/api/orders",
	})
	if err != nil {
		t.Fatal(err)
	}

	view := tools.graphOverviewData()
	hints, _ := view["hints"].([]map[string]any)
	advisories, _ := view["system_advisories"].([]map[string]any)
	if pending, _ := view["pending_hints"].(int); pending != 1 {
		t.Fatalf("pending_hints=%v want 1 (human only)", view["pending_hints"])
	}
	if len(hints) != 1 || hints[0]["id"] != humanID {
		t.Fatalf("hints must contain only human hint #%d, got %+v", humanID, hints)
	}
	if len(advisories) != 1 || advisories[0]["id"] != sysID || advisories[0]["source"] != db.HintSourceKnowledge {
		t.Fatalf("system_advisories must contain system hint #%d, got %+v", sysID, advisories)
	}
}

func TestProveGoalCrossBranchLocalEvidence(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	goalID, err := ts.AddGoal(map[string]any{"text": "获取目标服务器立足点"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// Evidence produced on an unrelated exploration branch (seed is NOT linked to goalID).
	fhID, err := ts.AddNode(db.KindFoothold, map[string]any{
		"summary":    "通过探索分支拿到 webshell",
		"evidence":   "uid=33(www-data)",
		"confidence": "observed",
	}, 0, db.StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(seed, db.RelYields, fhID); err != nil {
		t.Fatal(err)
	}

	// Default call without cross_branch still reminds Planner about branch link.
	defaultOut := callTool(t, tools.PlannerTools(), "prove_goal", fmt.Sprintf(
		`{"goal_id":%d,"evidence_id":%d,"reason":"拿到 shell"}`, goalID, fhID))
	if !strings.Contains(defaultOut, "cross_branch=true") {
		t.Fatalf("expected hint about cross_branch=true, got: %s", defaultOut)
	}

	// external=true must STILL reject local nodes.
	extOut := callTool(t, tools.PlannerTools(), "prove_goal", fmt.Sprintf(
		`{"goal_id":%d,"evidence_id":%d,"reason":"拿到 shell","external":true}`, goalID, fhID))
	if !strings.Contains(extOut, "本任务证据不能声明 external=true") {
		t.Fatalf("external=true must still reject local node, got: %s", extOut)
	}

	// cross_branch=true succeeds directly without needing a dummy intent.
	cbOut := callTool(t, tools.PlannerTools(), "prove_goal", fmt.Sprintf(
		`{"goal_id":%d,"evidence_id":%d,"reason":"探索分支已直接获取目标 shell","cross_branch":true}`, goalID, fhID))
	if !strings.HasPrefix(cbOut, "goal ") || !strings.Contains(cbOut, "marked met") {
		t.Fatalf("cross_branch=true should prove goal cleanly, got: %s", cbOut)
	}
}

func TestRecordFactAutoAnchorsToolBackedObservation(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	workerTools := tools.WorkerTools()

	// Without any tool_result activity on the intent, prose-only observed fact stays external_claim.
	out0 := callTool(t, workerTools, "record_fact", fmt.Sprintf(`{"intent_id":%d,"summary":"无工具回执的观察","confidence":"observed","evidence":"some text"}`, seed))
	if !strings.HasPrefix(out0, "fact recorded:") {
		t.Fatalf("record_fact without activity failed: %s", out0)
	}
	f0ID := lootNodeID(t, out0)
	n0, _ := ts.GetNode(f0ID)
	var p0 map[string]any
	_ = json.Unmarshal(n0.Payload, &p0)
	if p0["evidence_origin"] != "external_claim" {
		t.Fatalf("zero-tool fact must stay external_claim, got %+v", p0["evidence_origin"])
	}

	// Once the intent records a real tool_result activity, record_fact auto-anchors to it.
	actID, err := ts.AppendActivity(db.Activity{
		NodeID:  &seed,
		Worker:  "worker#1",
		Kind:    "tool_result",
		Tool:    "Bash",
		Summary: "curl http://target/flag -> flag{ok}",
	})
	if err != nil {
		t.Fatal(err)
	}
	out1 := callTool(t, workerTools, "record_fact", fmt.Sprintf(`{"intent_id":%d,"summary":"读取到目标 flag","confidence":"observed","evidence":"flag{ok}"}`, seed))
	if !strings.HasPrefix(out1, "fact recorded:") {
		t.Fatalf("record_fact with activity failed: %s", out1)
	}
	f1ID := lootNodeID(t, out1)
	n1, _ := ts.GetNode(f1ID)
	var p1 map[string]any
	_ = json.Unmarshal(n1.Payload, &p1)
	if p1["evidence_origin"] != "worker_local_effect" || p1["provenance"] != "observation_ref" {
		t.Fatalf("tool-backed fact should auto-anchor as worker_local_effect/observation_ref, got origin=%v provenance=%v", p1["evidence_origin"], p1["provenance"])
	}
	meta, _ := p1["evidence_meta"].(map[string]any)
	refs, _ := meta["source_refs"].([]any)
	if len(refs) != 1 || int64(refs[0].(map[string]any)["id"].(float64)) != actID {
		t.Fatalf("expected auto-attached source_ref activity #%d, got %+v", actID, meta)
	}
}

func TestNormalizeFactPolarityAllowsEnglishSecurityControls(t *testing.T) {
	for _, s := range []string{
		"No auth required on /admin/users",
		"Endpoint has no CSRF protection",
		"Login form has no rate limit",
		"Session cookie has no HttpOnly flag",
	} {
		if got := normalizeFactPolarity("", s, "observed", nil, nil); got != factPolarityPos {
			t.Fatalf("normalizeFactPolarity(%q) = %q, want %q", s, got, factPolarityPos)
		}
	}
	if got := normalizeFactPolarity("", "No open ports on 10.0.0.5", "observed", nil, nil); got != factPolarityNeg {
		t.Fatalf("genuinely negative English summary should remain negative, got %q", got)
	}
}

func TestSimilarFindingDistinguishesDistinctPaths(t *testing.T) {
	prior := []db.SimilarFinding{
		{NodeID: 42, AssetIDs: []int64{7}, Summary: "SQL injection in /api/v1/user id parameter"},
	}
	if id, _ := similarFinding("SQL injection in /api/v1/users/profile id parameter", []int64{7}, prior); id != 0 {
		t.Fatalf("distinct endpoint paths on same asset must not dedup-collide, matched #%d", id)
	}
	if id, _ := similarFinding("SQL injection in /api/v1/user id parameter allows dump", []int64{7}, prior); id != 42 {
		t.Fatalf("same endpoint path with high overlap should still dedup against #42, got #%d", id)
	}
}

func TestPlannerUnblockToolsAreFirstClass(t *testing.T) {
	for _, name := range []string{"reopen_intent", "drop_dependency", "set_dependency_mode"} {
		if slices.Contains(plannerDeferredTools, name) {
			t.Fatalf("graph-unblocking tool %q must not be hidden in plannerDeferredTools", name)
		}
	}
}

func TestBuildContextIndexAppendsWorkerAdvisories(t *testing.T) {
	_, ts, _ := newToolWorker(t)
	block := BuildContextIndex(ContextIndexVars{
		Store:         ts,
		AdvisoryLines: []string{"【系统观测提示（仅供参考，非强制指令）】检测到重复命令，建议换手法"},
	})
	if !strings.Contains(block, "系统观测补充") || !strings.Contains(block, "检测到重复命令") {
		t.Fatalf("BuildContextIndex missing AdvisoryLines:\n%s", block)
	}
}
