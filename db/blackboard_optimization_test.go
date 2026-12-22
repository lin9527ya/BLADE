package db

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestTopicAffineRoutingRespectsBreadthReserveAndGoalGap(t *testing.T) {
	makeNode := func(id int64, route string, score float64, reason string, fair bool, goalGap float64, assets []int64) *Node {
		raw, _ := json.Marshal(map[string]any{"summary": "s", "asset_ids": assets})
		return &Node{
			ID:      id,
			Kind:    KindIntent,
			State:   "open",
			Payload: raw,
			Schedule: &IntentScheduleExplanation{
				IntentID:        id,
				Route:           route,
				Score:           score,
				SelectionReason: reason,
				FairWait:        fair,
				Components:      ScheduleComponents{GoalGap: goalGap},
			},
		}
	}

	// 1. Promotes same-route candidate within <= 25 score gap.
	a := makeNode(1, "route-a", 600, "score_then_id", false, 0, []int64{10})
	b := makeNode(2, "route-b", 585, "score_then_id", false, 0, []int64{20})
	got := ApplyTopicAffinity([]*Node{a, b}, TopicAffinityHint{Route: "route-b"}, 25)
	if got[0].ID != 2 || got[0].Schedule.SelectionReason != "topic_affine_routing" {
		t.Fatalf("expected route-b (#2) promoted via topic_affine_routing, got #%d (%s)", got[0].ID, got[0].Schedule.SelectionReason)
	}

	// 2. Does NOT promote when score gap exceeds 25.
	a2 := makeNode(1, "route-a", 600, "score_then_id", false, 0, []int64{10})
	b2 := makeNode(2, "route-b", 550, "score_then_id", false, 0, []int64{20})
	got2 := ApplyTopicAffinity([]*Node{a2, b2}, TopicAffinityHint{Route: "route-b"}, 25)
	if got2[0].ID != 1 {
		t.Fatalf("expected #1 kept when gap > 25, got #%d", got2[0].ID)
	}

	// 3. Strictly respects BreadthReserveSlots head.
	a3 := makeNode(1, "route-a", 600, "breadth_slot_reserve", false, 0, []int64{10})
	b3 := makeNode(2, "route-b", 595, "score_then_id", false, 0, []int64{20})
	got3 := ApplyTopicAffinity([]*Node{a3, b3}, TopicAffinityHint{Route: "route-b"}, 25)
	if got3[0].ID != 1 {
		t.Fatalf("must not override breadth_slot_reserve, got #%d", got3[0].ID)
	}

	// 4. Strictly respects GoalGap head.
	a4 := makeNode(1, "route-a", 600, "goal_gap", false, 100, []int64{10})
	b4 := makeNode(2, "route-b", 595, "score_then_id", false, 0, []int64{20})
	got4 := ApplyTopicAffinity([]*Node{a4, b4}, TopicAffinityHint{Route: "route-b"}, 25)
	if got4[0].ID != 1 {
		t.Fatalf("must not override GoalGap head, got #%d", got4[0].ID)
	}

	// 5. Asset overlap matches even when route differs.
	a5 := makeNode(1, "route-a", 600, "score_then_id", false, 0, []int64{10})
	b5 := makeNode(2, "route-c", 590, "score_then_id", false, 0, []int64{99})
	got5 := ApplyTopicAffinity([]*Node{a5, b5}, TopicAffinityHint{AssetIDs: []int64{99}}, 25)
	if got5[0].ID != 2 {
		t.Fatalf("expected asset-overlapping #2 promoted, got #%d", got5[0].ID)
	}
}

func TestCostAwareScoringDamping(t *testing.T) {
	now := time.Now()
	n := &Node{
		ID:        10,
		Kind:      KindIntent,
		State:     "open",
		Priority:  5,
		Payload:   json.RawMessage(`{"summary":"probe"}`),
		CreatedAt: now,
	}
	baseSig := IntentDispatchSignals{
		AncestryBonus:    map[int64]float64{},
		RouteMomentum:    map[string]float64{},
		RouteCostPenalty: map[string]float64{},
		RunningByRoute:   map[string]int{},
	}
	penalizedSig := IntentDispatchSignals{
		AncestryBonus:    map[int64]float64{},
		RouteMomentum:    map[string]float64{},
		RouteCostPenalty: map[string]float64{"expensive-route": -25},
		RunningByRoute:   map[string]int{},
	}
	sBase, _ := scoreIntentWithSignals(n, now, "expensive-route", 1, 1, false, ExplorationFocus{}, baseSig)
	sPen, _ := scoreIntentWithSignals(n, now, "expensive-route", 1, 1, false, ExplorationFocus{}, penalizedSig)
	if sPen.Components.CostEfficiency != -25 {
		t.Fatalf("expected CostEfficiency=-25, got %v", sPen.Components.CostEfficiency)
	}
	if sPen.Score != sBase.Score-25 {
		t.Fatalf("expected score drop of 25, base=%v pen=%v", sBase.Score, sPen.Score)
	}
}

func TestEvaluateRetestTriadModes(t *testing.T) {
	st, warns := evaluateRetestTriad("inconclusive", RetestTriad{})
	if st != "not_required" || len(warns) != 0 {
		t.Fatalf("inconclusive should not require triad: st=%s warns=%v", st, warns)
	}
	st, warns = evaluateRetestTriad("reproduced", RetestTriad{BaselineEvidence: "200 ok"})
	if st != "partial_warn" || len(warns) != 2 {
		t.Fatalf("reproduced missing proof+control should warn 2 items: st=%s warns=%v", st, warns)
	}
	st, warns = evaluateRetestTriad("reproduced", RetestTriad{
		BaselineEvidence: "normal 200",
		ProofEvidence:    "sqli 500 error",
		ControlEvidence:  "benign payload 200 (not WAF)",
	})
	if st != "complete" || len(warns) != 0 {
		t.Fatalf("complete triad expected: st=%s warns=%v", st, warns)
	}
}

func TestCompareEvaluations(t *testing.T) {
	before := &TaskEvaluation{
		CacheHitRate:          0.40,
		ZeroYieldDoneIntents:  10,
		StaleOrContestedFacts: 5,
		ProofsOnStaleEvidence: 2,
		InputTokens:           1000,
	}
	after := &TaskEvaluation{
		CacheHitRate:          0.75,
		ZeroYieldDoneIntents:  3,
		StaleOrContestedFacts: 1,
		ProofsOnStaleEvidence: 0,
		InputTokens:           600,
	}
	diff := CompareEvaluations(before, after)
	if diff.ZeroYieldDoneIntentsDelta != -7 || diff.ProofsOnStaleEvidenceDelta != -2 || diff.TotalTokensDelta != -400 {
		t.Fatalf("unexpected diff: %+v", diff)
	}
	if diff.CacheHitRateDelta < 0.34 || diff.CacheHitRateDelta > 0.36 {
		t.Fatalf("unexpected cache hit delta: %v", diff.CacheHitRateDelta)
	}
}

func TestAddFactSupersedesReopensGoalAndParksDerivedIntents(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	goalID, err := es.AddNode(KindGoal, map[string]any{"text": "verify admin RCE"}, 8, "open", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	oldFact, err := es.AddFactGraph(map[string]any{
		"summary":    "admin panel accepts default creds",
		"confidence": ConfidenceObserved,
		"evidence":   "HTTP 200 dashboard",
		"polarity":   "positive",
	}, "worker", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Link(oldFact, RelProves, goalID); err != nil {
		t.Fatal(err)
	}
	if err := es.SetNodeState(goalID, "met"); err != nil {
		t.Fatal(err)
	}
	openDerived, err := es.AddIntentGraph(map[string]any{"summary": "post-auth RCE"}, 7, nil, "planner", []IntentEdge{{From: oldFact, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	runDerived, err := es.AddIntentGraph(map[string]any{"summary": "running post-auth dump"}, 7, nil, "planner", []IntentEdge{{From: oldFact, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetNodeState(runDerived, "running"); err != nil {
		t.Fatal(err)
	}

	cascade, err := es.AddFactGraphCascade(map[string]any{
		"summary":    "HTTP 200 dashboard was actually a honeypot decoy",
		"confidence": ConfidenceObserved,
		"evidence":   "all passwords return identical static HTML",
		"polarity":   "negative",
	}, "worker", nil, 0, []IntentEdge{{To: oldFact, Rel: RelSupersedes}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cascade.ReopenedGoals) != 1 || cascade.ReopenedGoals[0] != goalID {
		t.Fatalf("expected goal #%d reopened, got %v", goalID, cascade.ReopenedGoals)
	}
	if len(cascade.ParkedIntents) != 1 || cascade.ParkedIntents[0] != openDerived {
		t.Fatalf("expected open derived intent #%d parked, got %v", openDerived, cascade.ParkedIntents)
	}
	if len(cascade.ImpactedRunning) != 1 || cascade.ImpactedRunning[0] != runDerived {
		t.Fatalf("expected running derived intent #%d reported as impacted, got %v", runDerived, cascade.ImpactedRunning)
	}
	nOpen, _ := es.GetNode(openDerived)
	if nOpen == nil || nOpen.State != "waiting" {
		t.Fatalf("expected openDerived state=waiting, got %+v", nOpen)
	}
	// AwakenWaitingIntents must NOT immediately re-open a premise_superseded intent.
	woken, err := es.AwakenWaitingIntents()
	if err != nil {
		t.Fatal(err)
	}
	for _, wid := range woken {
		if wid == openDerived {
			t.Fatalf("premise_superseded intent #%d must not auto-awaken", openDerived)
		}
	}
}

func TestScopedWorkerContextReturns2HopAndHistoricalAreaDeadEnds(t *testing.T) {
	d, es, _ := newWaitingFixture(t)
	assets := d.Assets()
	assetID, err := assets.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://scoped.example.test/api"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM assets WHERE id=$1`, assetID) })
	// Create an old negative dead-end anchored to assetID.
	deadFact, err := es.AddFactGraph(map[string]any{
		"summary":     "SQLi on /api/login ruled out",
		"confidence":  ConfidenceObserved,
		"evidence":    "prepared statement binds string literally",
		"polarity":    "negative",
		"limitations": "parameterized query",
	}, "worker", []int64{assetID}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	parentFact, err := es.AddFactGraph(map[string]any{
		"summary":    "GraphQL endpoint discovered at /api/graphql",
		"confidence": ConfidenceObserved,
		"evidence":   "HTTP 200 __schema",
		"polarity":   "positive",
	}, "worker", []int64{assetID}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := es.AddIntentGraph(map[string]any{
		"summary":   "probe GraphQL authorization",
		"asset_ids": []int64{assetID},
		"route":     "graphql",
	}, 7, []int64{assetID}, "planner", []IntentEdge{{From: parentFact, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetIntentCheckpoint(intentID, map[string]any{
		"summary":    "introspection succeeded, testing mutations next",
		"next_steps": []string{"test updateRole mutation"},
	}); err != nil {
		t.Fatal(err)
	}

	view, err := es.ScopedWorkerContext(intentID, []int64{assetID}, "graphql")
	if err != nil {
		t.Fatal(err)
	}
	if view.Checkpoint == nil || view.Checkpoint["summary"] == "" {
		t.Fatalf("expected checkpoint in scoped view, got %+v", view.Checkpoint)
	}
	foundParent := false
	for _, f := range view.LocalFacts {
		if f.ID == parentFact {
			foundParent = true
		}
	}
	if !foundParent {
		t.Fatalf("expected parentFact #%d in 2-hop LocalFacts, got %+v", parentFact, view.LocalFacts)
	}
	foundDead := false
	for _, de := range view.AreaDeadEnds {
		if de.ID == deadFact {
			foundDead = true
		}
	}
	if !foundDead {
		t.Fatalf("expected historical negative deadFact #%d in AreaDeadEnds, got %+v", deadFact, view.AreaDeadEnds)
	}
}

func TestContentAddressedArtifactDedupAndHashVerify(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	tmpDir := t.TempDir()
	raw := []byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\nsecret-response-body-payload-0123456789")
	sha1, path1, _, err := es.StoreOutputArtifact(tmpDir, "http_request", 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	sha2, path2, _, err := es.StoreOutputArtifact(tmpDir, "WebFetch", 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	if sha1 != sha2 || path1 != path2 {
		t.Fatalf("identical content must dedup to same sha/path: %s/%s vs %s/%s", sha1, path1, sha2, path2)
	}
	res, err := es.ResolveArtifactRef("sha256:" + sha1)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verified {
		t.Fatalf("expected Verified=true, got %+v", res)
	}
	text, size, truncated, err := es.ReadOutputBySHA(sha1, 0, 16)
	if err != nil {
		t.Fatal(err)
	}
	if text != string(raw[:16]) || size != int64(len(raw)) || !truncated {
		t.Fatalf("unexpected slice: text=%q size=%d truncated=%v", text, size, truncated)
	}
	// Tampering with the file must fail SHA-256 verification.
	if err := os.WriteFile(path1, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	res2, err := es.ResolveArtifactRef("sha256:" + sha1)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Verified {
		t.Fatalf("tampered artifact must not verify: %+v", res2)
	}
}

func TestFindingRetractionDeprecatesDerivedPlaybookAndKnowledge(t *testing.T) {
	d, es, _ := newWaitingFixture(t)
	ctx := context.Background()
	as := d.Assets()
	var compID int64
	if err := d.QueryRow(`INSERT INTO companies(name,nkey) VALUES('RevokeTestCorp','revoketestcorp') ON CONFLICT (nkey) DO UPDATE SET name=EXCLUDED.name RETURNING id`).Scan(&compID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM companies WHERE id=$1`, compID) })

	rec, err := es.RecordFinding(ctx, RecordFindingInput{
		Worker:    "work#1",
		VulnClass: "sqli",
		Severity:  "high",
		Summary:   "test sqli to retract",
		Evidence:  "sql syntax error",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM findings WHERE id=$1`, rec.FindingID) })

	pb, _, err := as.UpsertPlaybook(Playbook{
		Fingerprint:  PlaybookFingerprint{Technologies: []string{"testcms"}},
		TechniqueKey: "testcms_sqli_revoke_test",
		Title:        "TestCMS SQLi",
		Summary:      "derived from finding",
		Steps:        "1. send payload",
		Evidence:     "syntax error",
		Confidence:   "high",
		SourceNodeID: rec.NodeID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM attack_playbooks WHERE id=$1`, pb.ID) })

	ck, err := as.CreateCompanyKnowledge(CompanyKnowledge{
		CompanyID:    compID,
		Kind:         KnowledgeKindConclusion,
		Summary:      "TestCMS vulnerable to SQLi",
		SourceNodeID: rec.NodeID,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM company_knowledge WHERE id=$1`, ck.ID) })

	valIntent, err := es.AddIntentGraph(map[string]any{
		"summary":     "validate TestCMS SQLi playbook",
		"intent_kind": IntentKindPlaybookValidation,
		"playbook_id": pb.ID,
	}, 6, nil, "system", nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := d.SetFindingStatusWithNotify(ctx, rec.FindingID, FindingFalsePositive); err != nil {
		t.Fatal(err)
	}
	gotPB, err := as.GetPlaybook(pb.ID)
	if err != nil || gotPB == nil || gotPB.Status != PlaybookStatusDeprecated {
		t.Fatalf("expected playbook deprecated, got %+v err=%v", gotPB, err)
	}
	gotCK, err := as.GetCompanyKnowledge(ck.ID)
	if err != nil || gotCK == nil || gotCK.Status != "deprecated" {
		t.Fatalf("expected company knowledge deprecated, got %+v err=%v", gotCK, err)
	}
	gotIntent, err := es.GetNode(valIntent)
	if err != nil || gotIntent == nil || gotIntent.State != StateIntentDeleted {
		t.Fatalf("expected queued playbook_validation intent deleted, got %+v err=%v", gotIntent, err)
	}
}

func TestPinAndVetoNodeCascade(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	factID, err := es.AddFactGraph(map[string]any{
		"summary":    "suspicious exposed actuator",
		"confidence": ConfidenceObserved,
		"evidence":   "HTTP 200 /actuator",
	}, "worker", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := es.SetNodePinned(factID, true); err != nil {
		t.Fatal(err)
	}
	n, _ := es.GetNode(factID)
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	if pinned, _ := p["pinned"].(bool); !pinned {
		t.Fatalf("expected pinned=true in payload, got %s", string(n.Payload))
	}

	childIntent, err := es.AddIntentGraph(map[string]any{"summary": "dump actuator heapdump"}, 7, nil, "planner", []IntentEdge{{From: factID, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	cascade, err := es.VetoNode(factID, "WAF 伪造 200 响应")
	if err != nil {
		t.Fatal(err)
	}
	if len(cascade.ParkedIntents) != 1 || cascade.ParkedIntents[0] != childIntent {
		t.Fatalf("expected childIntent #%d parked on veto, got %v", childIntent, cascade.ParkedIntents)
	}
	nAfter, _ := es.GetNode(factID)
	if nAfter.State != "dismissed" {
		t.Fatalf("expected vetoed fact state=dismissed, got %s", nAfter.State)
	}
}
