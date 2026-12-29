package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPillar3CVEIntentStatsPGParityWithGo(t *testing.T) {
	_, s := intentLeaseFixture(t)
	if _, err := s.AddIntent(map[string]any{
		"summary": "Verify CVE-2024-34102 XXE on target",
		"route":   "cve-2024-34102",
	}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntent(map[string]any{
		"summary": "Run lookup_cves against detected component",
		"route":   "component-audit",
	}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntent(map[string]any{
		"summary": "Test IDOR on /api/v1/orders/{id}",
		"route":   "authz-idor",
	}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if !IsKnownCVEText("cve-2024-34102", "", "Verify CVE-2024-34102 XXE on target") {
		t.Fatalf("Go IsKnownCVEText failed on CVE-2024-34102")
	}
	if !IsKnownCVEText("component-audit", "", "Run lookup_cves against detected component") {
		t.Fatalf("Go IsKnownCVEText failed on lookup_cves")
	}
	stats, err := s.CVEIntentStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.CVETotal != 2 || stats.CVEClaimable != 2 || stats.NonCVEClaimable != 1 {
		t.Fatalf("PG CVEIntentStats mismatch (\\y word boundary parity): got %+v, want CVETotal=2 CVEClaimable=2 NonCVEClaimable=1", stats)
	}
}

func TestPillar3BreadthSlotReservationSkipsCooledRoute(t *testing.T) {
	n1 := &Node{ID: 1, Priority: 6, Schedule: &IntentScheduleExplanation{Route: "main"}}
	n2 := &Node{ID: 2, Priority: 6, Schedule: &IntentScheduleExplanation{Route: "cooled"}}
	n3 := &Node{ID: 3, Priority: 5, Schedule: &IntentScheduleExplanation{Route: "fresh"}}
	routes := map[int64]string{1: "main", 2: "cooled", 3: "fresh"}
	signals := IntentDispatchSignals{
		RunningByRoute: map[string]int{"main": 3},
		RouteMomentum:  map[string]float64{"cooled": routeMomentumCooled},
	}
	ranked := applyBreadthSlotReservation([]*Node{n1, n2, n3}, routes, signals, 4)
	if ranked[0].ID != 3 {
		t.Fatalf("expected fresh route (id=3) promoted ahead of cooled route (momentum=%d), got id=%d", routeMomentumCooled, ranked[0].ID)
	}
}

func TestPillar4MalformedJSONBBooleansNeverCrashQueries(t *testing.T) {
	_, s := intentLeaseFixture(t)
	// Insert a fact with malformed string values for share_with_peers and pinned.
	if _, err := s.db.Exec(`INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin)
VALUES($1,'fact','{"schema_version":1,"summary":"malformed bools","share_with_peers":"yes","pinned":"not-a-bool"}'::jsonb,5,'confirmed','worker')`, s.expID); err != nil {
		t.Fatal(err)
	}
	intentID, err := s.AddIntent(map[string]any{"summary": "probe"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ScopedWorkerContext(intentID, nil, ""); err != nil {
		t.Fatalf("ScopedWorkerContext crashed on malformed share_with_peers JSONB: %v", err)
	}
	if _, err := s.ListSalientUnconsumedFacts(10); err != nil {
		t.Fatalf("ListSalientUnconsumedFacts crashed on malformed pinned JSONB: %v", err)
	}
	if _, err := s.AssetFrontierMatrix(10); err != nil {
		t.Fatalf("AssetFrontierMatrix crashed on malformed pinned JSONB: %v", err)
	}
}

func TestPillar4RecursiveTMSTaintPropagationAndContradictsSymmetry(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goalID, err := s.AddGoal(map[string]any{"text": "验证系统信息泄漏"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// Fact A -> Intent 1 -> Fact B --proves--> Goal
	//                \-> Intent 2 (open)
	factA, err := s.AddFactGraph(map[string]any{
		"summary":    "Fact A premise",
		"confidence": ConfidenceObserved,
		"evidence":   "HTTP 200 ok",
		"polarity":   "positive",
	}, "worker", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	intent1, err := s.AddIntentGraph(map[string]any{"summary": "Intent 1", "goal_id": goalID}, 5, nil, "planner", []IntentEdge{
		{From: goalID, Rel: RelSpawns},
		{From: factA, Rel: RelDerivedFrom},
	})
	if err != nil {
		t.Fatal(err)
	}
	factB, err := s.AddFactGraph(map[string]any{
		"summary":    "Fact B derived conclusion",
		"confidence": ConfidenceObserved,
		"evidence":   "leaked config",
		"polarity":   "positive",
		"evidence_meta": map[string]any{
			"source_refs": []map[string]any{{"kind": "activity", "id": "1"}},
		},
	}, "worker", nil, intent1, nil)
	if err != nil {
		t.Fatal(err)
	}
	openChild, err := s.AddIntentGraph(map[string]any{"summary": "Open child from Fact B", "goal_id": goalID}, 5, nil, "planner", []IntentEdge{
		{From: factB, Rel: RelDerivedFrom},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark goal met proved by Fact B.
	if _, err := s.db.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id,attrs) VALUES($1,$2,'proves',$3,'{"reason":"proved"}'::jsonb)`, s.expID, factB, goalID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE exploration_nodes SET state='met' WHERE id=$1`, goalID); err != nil {
		t.Fatal(err)
	}

	// Superseding Fact A must recursively taint Fact B, park openChild, and reopen Goal.
	cas, err := s.AddFactGraphCascade(map[string]any{
		"summary":    "Fact A was a false positive",
		"confidence": ConfidenceObserved,
		"evidence":   "retest 404",
		"polarity":   "negative",
	}, "worker", nil, 0, []IntentEdge{{Rel: RelSupersedes, To: factA}})
	if err != nil {
		t.Fatal(err)
	}
	// Verify Fact B has taint_source containing factA.
	nB, err := s.GetNode(factB)
	if err != nil || nB == nil {
		t.Fatalf("get Fact B failed: %v", err)
	}
	var pB struct {
		TaintSource []int64 `json:"taint_source"`
	}
	_ = json.Unmarshal(nB.Payload, &pB)
	if len(pB.TaintSource) == 0 || pB.TaintSource[0] != factA {
		t.Fatalf("expected Fact B tainted by Fact A (%d), got payload=%s", factA, string(nB.Payload))
	}
	// Verify openChild was parked.
	nChild, _ := s.GetNode(openChild)
	if nChild == nil || nChild.State != "waiting" {
		t.Fatalf("expected downstream openChild parked to waiting, got %+v", nChild)
	}
	// Verify Goal was reopened.
	nGoal, _ := s.GetNode(goalID)
	if nGoal == nil || nGoal.State != "open" || len(cas.ReopenedGoals) == 0 {
		t.Fatalf("expected Goal reopened after downstream proof Fact B was tainted, state=%v reopened=%v", nGoal.State, cas.ReopenedGoals)
	}

	// Also verify RelContradicts cascades BOTH from and to endpoints symmetrically.
	f1, err := s.AddFactGraph(map[string]any{"summary": "F1", "confidence": ConfidenceObserved, "evidence": "e1"}, "worker", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := s.AddFactGraph(map[string]any{"summary": "F2", "confidence": ConfidenceObserved, "evidence": "e2"}, "worker", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	iFrom, err := s.AddIntentGraph(map[string]any{"summary": "from F1"}, 5, nil, "planner", []IntentEdge{{From: f1, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	iTo, err := s.AddIntentGraph(map[string]any{"summary": "from F2"}, 5, nil, "planner", []IntentEdge{{From: f2, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkEvidenceRelationCascade(f1, RelContradicts, f2); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{iFrom, iTo} {
		n, _ := s.GetNode(id)
		if n == nil || n.State != "waiting" {
			t.Fatalf("expected intent %d parked symmetrically on contradicts, got %+v", id, n)
		}
	}
	// Verify DSN option helper injects lock_timeout and idle_in_transaction_session_timeout cleanly.
	dsn := withSessionOption(withSessionOption(withStatementTimeout("postgres://u:p@h/db", "60s"), "idle_in_transaction_session_timeout", "60000"), "lock_timeout", "15000")
	for _, want := range []string{"statement_timeout", "idle_in_transaction_session_timeout", "lock_timeout"} {
		if !strings.Contains(dsn, want) {
			t.Fatalf("DSN missing %s: %s", want, dsn)
		}
	}
}

func TestResidualAutonomyTaskSharedIntelCategoryReserve(t *testing.T) {
	_, s := intentLeaseFixture(t)
	// Insert 8 active credentials + 2 confirmed high findings + 2 share_with_peers facts.
	for i := 0; i < 8; i++ {
		if _, err := s.AddNode(KindCredential, map[string]any{
			"summary":  "cred-" + string(rune('a'+i)),
			"kind":     "password",
			"username": "user",
		}, 0, StateLootActive, "worker", nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := s.AddNode(KindFinding, map[string]any{
			"summary":   "high-finding-" + string(rune('a'+i)),
			"severity":  "high",
			"vulnclass": "sqli",
		}, 0, "confirmed", "worker", nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := s.AddFactGraph(map[string]any{
			"summary":          "peer-intel-" + string(rune('a'+i)),
			"confidence":       ConfidenceObserved,
			"evidence":         "ok",
			"share_with_peers": true,
		}, "worker", nil, 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	intentID, err := s.AddIntent(map[string]any{"summary": "sibling worker"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.ScopedWorkerContext(intentID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]int{}
	for _, it := range sc.TaskSharedIntel {
		byKind[it.Kind]++
	}
	if byKind[KindCredential] < 2 || byKind[KindFinding] < 2 || byKind[KindFact] < 2 {
		t.Fatalf("expected reserved category slots for credentials, findings, and peer facts, got counts=%+v", byKind)
	}
}

func TestResidualAutonomyVerifiedCredentialExemptFromBudget(t *testing.T) {
	d, s := intentLeaseFixture(t)
	credID, err := s.AddNode(KindCredential, map[string]any{
		"summary":  "admin password",
		"kind":     "password",
		"username": "admin",
		"targets": []map[string]any{
			{"host": "app.example.test", "port": 443, "service": "http", "verified": true, "evidence": "200 ok"},
		},
	}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Reusing verified credential on its verified host: exempt from brute-force budget.
	sameHost, err := d.CredentialUsage(credID, "app.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if !sameHost.TargetVerified || sameHost.CountsAgainstBudget() {
		t.Fatalf("verified credential reuse on same host must be exempt from budget: %+v", sameHost)
	}
	// Reusing that same credential on a DIFFERENT unverified host: still counts against budget.
	otherHost, err := d.CredentialUsage(credID, "other.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if otherHost.TargetVerified || !otherHost.CountsAgainstBudget() {
		t.Fatalf("credential reuse on unverified other host must still count against budget: %+v", otherHost)
	}
}
