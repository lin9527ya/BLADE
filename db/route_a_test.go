package db

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func TestClusterAssets_DeterministicAndHostFair(t *testing.T) {
	sc200 := 200
	var assets []*Asset
	// 50 noisy endpoints on host-a, 1 rare admin endpoint on host-z.
	for i := 1; i <= 50; i++ {
		assets = append(assets, &Asset{
			ID:           int64(i),
			Type:         "endpoint",
			URL:          fmt.Sprintf("https://a.example.test/api/v%d/item/%d", i, i*10),
			Method:       "GET",
			StatusCode:   &sc200,
			Technologies: []string{"nginx"},
		})
	}
	assets = append(assets, &Asset{
		ID:           999,
		Type:         "service",
		URL:          "https://admin.example.test/panel",
		StatusCode:   &sc200,
		Technologies: []string{"spring"},
	})

	clusters, total := ClusterAssets(assets, 10)
	if total <= 10 {
		t.Fatalf("expected >10 total clusters, got %d", total)
	}
	if len(clusters) != 10 {
		t.Fatalf("expected 10 capped clusters, got %d", len(clusters))
	}
	foundAdmin := false
	for _, c := range clusters {
		if c.Host == "admin.example.test" {
			foundAdmin = true
		}
	}
	if !foundAdmin {
		t.Fatalf("round-robin host fairness must include rare admin.example.test cluster")
	}
}

func TestRouteA_DBHelpersAndPurePriorityScheduling(t *testing.T) {
	d, _ := intentLeaseFixture(t)
	task, err := d.CreateTaskWithOptions("route a test", "get shell", TaskCreateOptions{
		TaskMode:    TaskModeReachability,
		GoalOracles: json.RawMessage(`{"g1":{"status_codes":[200],"contains_all":["uid=0"]}}`),
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}
	if task.TaskMode != TaskModeReachability {
		t.Fatalf("TaskMode=%q want reachability", task.TaskMode)
	}
	oraclesRaw, err := d.GetTaskGoalOracles(context.Background(), task.ID)
	if err != nil || len(oraclesRaw) == 0 {
		t.Fatalf("GetTaskGoalOracles: raw=%s err=%v", string(oraclesRaw), err)
	}

	es := d.Exploration(task.ExplorationID)

	// Pure priority DESC, id ASC scheduling.
	iLow, err := es.AddIntentGraph(map[string]any{"summary": "low priority"}, 3, nil, "planner", nil)
	if err != nil {
		t.Fatalf("add low: %v", err)
	}
	iHigh1, err := es.AddIntentGraph(map[string]any{"summary": "high 1"}, 8, nil, "planner", nil)
	if err != nil {
		t.Fatalf("add high1: %v", err)
	}
	iHigh2, err := es.AddIntentGraph(map[string]any{"summary": "high 2"}, 8, nil, "planner", nil)
	if err != nil {
		t.Fatalf("add high2: %v", err)
	}
	fr, err := es.FrontierForConcurrency(10, 4)
	if err != nil {
		t.Fatalf("FrontierForConcurrency: %v", err)
	}
	if len(fr) != 3 || fr[0].ID != iHigh1 || fr[1].ID != iHigh2 || fr[2].ID != iLow {
		t.Fatalf("expected deterministic order [%d %d %d], got %+v", iHigh1, iHigh2, iLow, fr)
	}

	// Branch root + token spend attribution.
	if err := es.SetBranchRootID(iHigh1, iHigh1); err != nil {
		t.Fatalf("SetBranchRootID: %v", err)
	}
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatalf("EnsureLLMUsageTable: %v", err)
	}
	if err := d.InsertLLMUsage(&LLMUsage{
		TaskID:        fmt.Sprint(task.ID),
		ExplorationID: task.ExplorationID,
		IntentID:      iHigh1,
		BranchRootID:  iHigh1,
		Worker:        "worker",
		Model:         "test-model",
		InputTokens:   1200,
		OutputTokens:  300,
		Status:        "ok",
	}); err != nil {
		t.Fatalf("InsertLLMUsage: %v", err)
	}
	spend, err := es.BranchTokenSpend(fmt.Sprint(task.ID))
	if err != nil || spend[iHigh1] != 1500 {
		t.Fatalf("BranchTokenSpend=%v err=%v want 1500", spend, err)
	}

	// Negative knowledge (AddRefutedFact + ListRefutedForAssets) & Stale tail notice.
	refID, err := es.AddRefutedFact(iHigh1, "WAF blocks SQLi", "403 Cloudflare", "need origin IP", "verifier", nil)
	if err != nil || refID <= 0 {
		t.Fatalf("AddRefutedFact: id=%d err=%v", refID, err)
	}
	refuted, err := es.ListRefutedForAssets(nil, 10)
	if err != nil || len(refuted) != 1 || !refuted[0].IsRefuted || refuted[0].UnlockHint != "need origin IP" {
		t.Fatalf("ListRefutedForAssets: got=%+v err=%v", refuted, err)
	}

	factID, err := es.AddNode(KindFact, map[string]any{"summary": "old admin cookie", "detail": "Cookie: a=1"}, 5, "confirmed", "worker", nil)
	if err != nil {
		t.Fatalf("AddFact: %v", err)
	}
	if err := es.MarkNodeStale(factID, "cookie expired 401"); err != nil {
		t.Fatalf("MarkNodeStale: %v", err)
	}
	stale, err := es.ListStaleNodes(10)
	if err != nil || len(stale) != 1 || !stale[0].IsStale || stale[0].StaleReason != "cookie expired 401" {
		t.Fatalf("ListStaleNodes: got=%+v err=%v", stale, err)
	}

	// QueryEntityNodes finds historical & refuted nodes.
	matched, err := es.QueryEntityNodes("Cloudflare", "refuted", 10)
	if err != nil || len(matched) != 1 || matched[0].ID != refID {
		t.Fatalf("QueryEntityNodes: got=%+v err=%v", matched, err)
	}

	// Finding verification gate: pending_verify blocks prove_goal, proven unlocks it.
	gID, err := es.AddGoal(map[string]any{"text": "obtain admin access"}, "planner")
	if err != nil {
		t.Fatalf("AddGoal: %v", err)
	}
	rec, err := es.RecordFinding(context.Background(), RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: iHigh1,
		VulnClass: "rce", Name: "RCE", Severity: SeverityHigh,
		Summary: "RCE on /exec", Evidence: "uid=0(root)", Worker: "worker", Confidence: ConfidenceHigh,
	})
	if err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}
	if err := d.SetFindingVerifyPending(rec.FindingID, false); err != nil {
		t.Fatalf("SetFindingVerifyPending: %v", err)
	}
	if _, err := es.ProveGoal(gID, rec.NodeID, "claimed rce"); err == nil {
		t.Fatalf("prove_goal must reject finding while verify_status=pending_verify")
	}
	if err := d.UpdateFindingVerification(rec.FindingID, VerifyStatusProven, VerifiedByTier0, "oracle matched uid=0"); err != nil {
		t.Fatalf("UpdateFindingVerification: %v", err)
	}
	if _, err := es.ProveGoal(gID, rec.NodeID, "verified rce"); err != nil {
		t.Fatalf("prove_goal should accept finding after verify_status=proven: %v", err)
	}
}
