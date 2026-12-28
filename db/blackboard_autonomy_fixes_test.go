package db

import (
	"encoding/json"
	"testing"
	"time"
)

func TestIntentDedupSkipsTMSFrozenWaitingAndMergesMetadata(t *testing.T) {
	d, s := intentLeaseFixture(t)

	// 1. Create an intent, then park it as TMS-frozen waiting (premise_superseded).
	payload := map[string]any{
		"summary": "验证 /admin/upload 任意文件上传",
		"route":   "upload-rce",
	}
	firstID, dedup1, err := s.AddIntentGraphDedup(payload, 6, nil, "planner", nil)
	if err != nil || dedup1 || firstID <= 0 {
		t.Fatalf("first add: id=%d dedup=%v err=%v", firstID, dedup1, err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes
SET state='waiting', payload = payload || jsonb_build_object('waiting_reason','premise_superseded')
WHERE id=$1`, firstID); err != nil {
		t.Fatal(err)
	}

	// Re-submitting the same direction must NOT silently merge into the un-wakeable TMS zombie.
	secondID, dedup2, err := s.AddIntentGraphDedup(map[string]any{
		"summary": "验证 /admin/upload 任意文件上传",
		"route":   "upload-rce",
	}, 7, nil, "planner", nil)
	if err != nil {
		t.Fatalf("second add: %v", err)
	}
	if dedup2 || secondID == firstID {
		t.Fatalf("TMS-frozen waiting zombie must not swallow new intent: first=%d second=%d dedup=%v", firstID, secondID, dedup2)
	}

	// 2. Live dedup against the new open intent DOES merge and preserves additive metadata.
	thirdID, dedup3, err := s.AddIntentGraphDedup(map[string]any{
		"summary":     "验证 /admin/upload 任意文件上传",
		"route":       "upload-rce",
		"observation": "发现 PUT 方法未校验扩展名",
		"lead_ids":    []int64{101, 202},
	}, 8, nil, "planner", nil)
	if err != nil || !dedup3 || thirdID != secondID {
		t.Fatalf("expected live dedup into #%d: got id=%d dedup=%v err=%v", secondID, thirdID, dedup3, err)
	}
	n, err := s.GetNode(secondID)
	if err != nil || n == nil {
		t.Fatalf("get merged intent: %v", err)
	}
	var merged map[string]any
	if err := json.Unmarshal(n.Payload, &merged); err != nil {
		t.Fatal(err)
	}
	if merged["observation"] != "发现 PUT 方法未校验扩展名" {
		t.Fatalf("merged observation lost: %+v", merged["observation"])
	}
	leads := extractDedupInt64Slice(merged["lead_ids"])
	if len(leads) != 2 || leads[0] != 101 || leads[1] != 202 {
		t.Fatalf("merged lead_ids lost: %+v", merged["lead_ids"])
	}
}

func TestReprioritizeResumeAllowsTMSFrozenWaiting(t *testing.T) {
	d, s := intentLeaseFixture(t)
	tmsID, err := s.AddIntent(map[string]any{"summary": "TMS 暂停的意图"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes
SET state='waiting', payload = payload || jsonb_build_object('waiting_reason','premise_contested','waiting_since',to_jsonb(now()))
WHERE id=$1`, tmsID); err != nil {
		t.Fatal(err)
	}
	reqID, err := s.AddIntent(map[string]any{
		"summary":  "requires 休眠的意图",
		"requires": []map[string]any{{"type": "fact", "key": "missing_key"}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	results, err := s.BatchUpdateIntents("review waiting intents", []ReprioritizeIntentUpdate{
		{IntentID: tmsID, Action: "resume"},
		{IntentID: reqID, Action: "resume"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !results[0].Changed || results[0].NewState != "open" {
		t.Fatalf("TMS-frozen waiting intent must resume cleanly: %+v", results[0])
	}
	if results[1].Changed || results[1].Skipped == "" {
		t.Fatalf("requires-gated waiting intent must stay protected: %+v", results[1])
	}
	n, _ := s.GetNode(tmsID)
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	if _, hasReason := p["waiting_reason"]; hasReason || p["premise_reviewed"] != true {
		t.Fatalf("resumed TMS intent payload mismatch: %+v", p)
	}
}

func TestSystemHintDoesNotReceiveHumanAncestryBonus(t *testing.T) {
	_, s := intentLeaseFixture(t)
	humanHint, err := s.AddNode(KindHint, map[string]any{"text": "人工指令：测 /admin", "source": HintSourceHuman}, 0, StateHintActive, "human", nil)
	if err != nil {
		t.Fatal(err)
	}
	sysHint, _, err := s.AddSystemHint(SystemHintSpec{
		Source: HintSourceKnowledge,
		Text:   "流量差异线索：/api/v2/export 响应不同",
	})
	if err != nil {
		t.Fatal(err)
	}
	humanChild, err := s.AddIntentGraph(map[string]any{"summary": "按人工提示测 /admin"}, 5, nil, "planner", []IntentEdge{{From: humanHint, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	sysChild, err := s.AddIntentGraph(map[string]any{"summary": "核对流量差异"}, 5, nil, "planner", []IntentEdge{{From: sysHint, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}

	sig, err := s.IntentDispatchSignals([]int64{humanChild, sysChild}, map[int64]string{humanChild: "r1", sysChild: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if sig.AncestryBonus[humanChild] != 120 {
		t.Fatalf("human hint ancestry = %.0f, want 120", sig.AncestryBonus[humanChild])
	}
	if sig.AncestryBonus[sysChild] != 15 {
		t.Fatalf("system hint ancestry = %.0f, want 15 (must not inherit +120 human bonus)", sig.AncestryBonus[sysChild])
	}
}

func TestDeepenFocusDoesNotDropNonFocusedTier(t *testing.T) {
	now := time.Now()
	pFocus, _ := json.Marshal(map[string]any{"summary": "focused p5", "asset_ids": []int64{42}})
	pOther, _ := json.Marshal(map[string]any{"summary": "other p7", "asset_ids": []int64{99}})
	focusedP5 := &Node{ID: 1, Priority: 5, State: "open", CreatedAt: now, Payload: pFocus}
	otherP7 := &Node{ID: 2, Priority: 7, State: "open", CreatedAt: now, Payload: pOther}

	focus := ExplorationFocus{Mode: ExploreModeDeepen, FocusRoutes: []string{"admin-rce"}, FocusAssetIDs: []int64{42}}
	scFocus, tierFocus := scoreIntentWithSignals(focusedP5, now, "admin-rce", 1, 1, false, focus, IntentDispatchSignals{})
	scOther, tierOther := scoreIntentWithSignals(otherP7, now, "new-ssrf", 1, 1, false, focus, IntentDispatchSignals{})

	if tierFocus != 6 || tierOther != 7 {
		t.Fatalf("expected P7 non-focused (tier 7) to strictly beat P5 focused (tier 6): focus=(tier=%d score=%.1f) other=(tier=%d score=%.1f)",
			tierFocus, scFocus.Score, tierOther, scOther.Score)
	}
	if scOther.Components.Focus != -40 {
		t.Fatalf("non-focused deepen score penalty should remain -40 within tier, got %.1f", scOther.Components.Focus)
	}
}

func TestGoalBranchReachabilityAllowsSingleTargetRootDomain(t *testing.T) {
	d, s := intentLeaseFixture(t)
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	as := d.Assets()
	rootID, err := as.UpsertRootDomain(UpsertRootDomainReq{
		Domain: "ctf.example.test", TaskID: taskID,
	})
	if err != nil {
		t.Fatal(err)
	}
	goalID, err := s.AddGoal(map[string]any{"text": "获取 flag"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntentGraph(map[string]any{"summary": "初始侦察", "goal_id": goalID}, 5, []int64{rootID}, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}}); err != nil {
		t.Fatal(err)
	}
	// Single-target task (only root_domain exists): a fresh attack angle anchored
	// on rootID must still be verified against the goal.
	reachable, hasBranches, err := s.GoalBranchReachability(goalID, nil, []int64{rootID})
	if err != nil {
		t.Fatal(err)
	}
	if !hasBranches || !reachable {
		t.Fatalf("single-target root_domain must verify goal link: reachable=%v hasBranches=%v", reachable, hasBranches)
	}

	// Once a distinct leaf asset exists in the task, bare root_domain overlap no
	// longer verifies unrelated branches.
	if _, err := as.UpsertSubdomain(UpsertSubdomainReq{
		Domain: "api.ctf.example.test", TaskID: taskID,
	}); err != nil {
		t.Fatal(err)
	}
	reachableMulti, _, err := s.GoalBranchReachability(goalID, nil, []int64{rootID})
	if err != nil {
		t.Fatal(err)
	}
	if reachableMulti {
		t.Fatalf("multi-asset task must still exclude bare root_domain overlap")
	}
}

func TestRaceIgnoresPureInfoSurfaceReconFacts(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A：SQLi", "g-recon")
	b := addIntentWithRace(t, es, "假设B：SSTI", "g-recon")

	// Pure surface/info recon observation must NOT kill sibling racing hypotheses.
	reconFact, _, err := es.AddFactGraphWake(map[string]any{
		"summary":    "探测到 /search 接口返回 200",
		"confidence": "observed",
		"evidence":   "HTTP/1.1 200 OK",
		"polarity":   "positive",
		"enables":    []string{"surface", "info"},
	}, "worker", nil, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := es.ResolveRaceForWinner(reconFact)
	if err != nil {
		t.Fatal(err)
	}
	if out.Won || len(out.Losers) != 0 {
		t.Fatalf("pure surface/info recon must not win race or kill siblings: %+v", out)
	}
	bn, _ := es.GetNode(b)
	if bn == nil || bn.State != "open" {
		t.Fatalf("sibling B must remain open after surface-only recon, got %+v", bn)
	}

	// Real capability-enabling fact DOES win and cancel sibling.
	capFact, _, err := es.AddFactGraphWake(map[string]any{
		"summary":    "确认 SQLi 提取管理员凭据",
		"confidence": "observed",
		"evidence":   "admin:$2a$10$...",
		"polarity":   "positive",
		"enables":    []string{"credential"},
	}, "worker", nil, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	out2, err := es.ResolveRaceForWinner(capFact)
	if err != nil {
		t.Fatal(err)
	}
	if !out2.Won || len(out2.Losers) != 1 || out2.Losers[0] != b {
		t.Fatalf("capability fact must win race: %+v", out2)
	}
}

func TestRequiresMaxAgeFallsBackToCreatedAt(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	// Add a fresh observed fact WITHOUT evidence_meta.observed_at.
	if _, _, err := es.AddFactGraphWake(map[string]any{
		"summary":       "拿到 CSRF token",
		"confidence":    "observed",
		"evidence":      "csrf=abc123",
		"polarity":      "positive",
		"enables":       []string{"csrf_token"},
		"evidence_meta": map[string]any{"claim_key": "csrf_token"},
	}, "worker", nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	// An intent requiring max_age_seconds=600 should be ready immediately via created_at fallback.
	intentID, err := es.AddIntent(map[string]any{
		"summary":  "用新 token 发起请求",
		"requires": []map[string]any{{"type": "fact", "key": "csrf_token", "max_age_seconds": 600}},
	}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	n, err := es.GetNode(intentID)
	if err != nil || n == nil || n.State != "open" {
		t.Fatalf("intent with max_age_seconds should satisfy via created_at fallback, got state=%v err=%v", n, err)
	}
}
