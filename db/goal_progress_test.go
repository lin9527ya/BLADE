package db

import (
	"context"
	"testing"
	"time"
)

func TestGoalProgressForCountsLinkedIntentsAndProofs(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("test", "goal progress")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	es := d.Exploration(expID)
	goal, err := es.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	openIntent, err := es.AddIntent(map[string]any{"summary": "入口 A"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	runningIntent, err := es.AddIntent(map[string]any{"summary": "入口 B"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	doneIntent, err := es.AddIntent(map[string]any{"summary": "入口 C"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	for _, intent := range []int64{openIntent, runningIntent, doneIntent} {
		if err := es.Link(goal, RelSpawns, intent); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := es.ClaimIntent(runningIntent, "work#1", time.Minute); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if err := es.SetNodeState(doneIntent, "done"); err != nil {
		t.Fatal(err)
	}
	fact, err := es.AddNode(KindFact, map[string]any{"summary": "管理员会话"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Link(openIntent, RelYields, fact); err != nil {
		t.Fatal(err)
	}
	if _, err := es.ProveGoal(goal, fact, "会话可直接登录后台"); err != nil {
		t.Fatal(err)
	}
	progress, err := es.GoalProgressFor([]int64{goal})
	if err != nil {
		t.Fatal(err)
	}
	got := progress[goal]
	if got.IntentTotal != 3 || got.Open != 1 || got.Running != 1 || got.Done != 1 || got.Evidence != 1 {
		t.Fatalf("progress=%+v", got)
	}
}

func TestFindingSignalsSeparateConfirmedCandidatesAndClosed(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("test", "finding signals")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	es := d.Exploration(expID)
	ctx := context.Background()

	pending, err := es.RecordFinding(ctx, RecordFindingInput{Worker: "worker", VulnClass: "xss", Severity: "medium", Summary: "pending", Confidence: ConfidenceLow})
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := es.RecordFinding(ctx, RecordFindingInput{Worker: "worker", VulnClass: "sqli", Severity: "high", Summary: "confirmed", Confidence: ConfidenceHigh})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetFindingStatus(confirmed.FindingID, FindingConfirmed); err != nil {
		t.Fatal(err)
	}
	candidate, err := es.RecordCandidateClosure(ctx, CandidateClosureInput{Worker: "worker", VulnClass: "ssrf", Severity: "medium", Summary: "candidate", Outcome: FindingOpenProofGap, Confidence: ConfidenceLow, ProofGap: "need one more check"})
	if err != nil {
		t.Fatal(err)
	}
	closed, err := es.RecordCandidateClosure(ctx, CandidateClosureInput{Worker: "worker", VulnClass: "idor", Severity: "high", Summary: "closed", Outcome: FindingRuledOut, Confidence: ConfidenceHigh, Counterevidence: "authorization checked server-side"})
	if err != nil {
		t.Fatal(err)
	}

	mk := func(summary string, parent int64) int64 {
		id, err := es.AddIntent(map[string]any{"summary": summary, "route": "r1"}, 5, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		if err := es.Link(parent, RelDerivedFrom, id); err != nil {
			t.Fatal(err)
		}
		if err := es.Link(id, RelYields, parent); err != nil {
			t.Fatal(err)
		}
		return id
	}
	pendingIntent := mk("verify pending", pending.NodeID)
	confirmedIntent := mk("use confirmed", confirmed.NodeID)
	candidateIntent := mk("verify candidate", candidate.NodeID)
	closedIntent := mk("reopen closed", closed.NodeID)
	ids := []int64{pendingIntent, confirmedIntent, candidateIntent, closedIntent}
	sig, err := es.IntentDispatchSignals(ids, map[int64]string{pendingIntent: "r1", confirmedIntent: "r1", candidateIntent: "r1", closedIntent: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if sig.AncestryBonus[confirmedIntent] != 140 || sig.AncestryBonus[candidateIntent] != 40 || sig.AncestryBonus[pendingIntent] != 20 || sig.AncestryBonus[closedIntent] != 0 {
		t.Fatalf("ancestry=%+v", sig.AncestryBonus)
	}
	card, err := es.RouteScorecard(10)
	if err != nil {
		t.Fatal(err)
	}
	var findings int
	for _, row := range card {
		if row.Route == "r1" {
			findings = row.Findings
		}
	}
	if findings != 1 {
		t.Fatalf("route findings=%d want only confirmed=1: %+v", findings, card)
	}
}

func TestProveGoalRejectsCandidateAndClosedFindingEvidence(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("test", "proof status")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	es := d.Exploration(expID)
	goal, err := es.AddGoal(map[string]any{"text": "目标"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := es.RecordCandidateClosure(context.Background(), CandidateClosureInput{Worker: "worker", VulnClass: "ssrf", Severity: "medium", Summary: "candidate", Outcome: FindingOpenProofGap, Confidence: ConfidenceLow, ProofGap: "need more"})
	if err != nil {
		t.Fatal(err)
	}
	closed, err := es.RecordCandidateClosure(context.Background(), CandidateClosureInput{Worker: "worker", VulnClass: "idor", Severity: "high", Summary: "closed", Outcome: FindingRuledOut, Confidence: ConfidenceHigh, Counterevidence: "server-side authz"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.ProveGoal(goal, candidate.NodeID, "candidate proof"); err == nil {
		t.Fatal("candidate finding must not prove a goal")
	}
	if _, err := es.ProveGoal(goal, closed.NodeID, "closed proof"); err == nil {
		t.Fatal("ruled_out finding must not prove a goal")
	}
}

func TestConfirmedFindingCountExcludesPendingAndCandidates(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("test", "confirmed count")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	es := d.Exploration(expID)
	ctx := context.Background()
	if _, err := es.RecordFinding(ctx, RecordFindingInput{Worker: "worker", VulnClass: "xss", Severity: "medium", Summary: "pending", Confidence: ConfidenceLow}); err != nil {
		t.Fatal(err)
	}
	confirmed, err := es.RecordFinding(ctx, RecordFindingInput{Worker: "worker", VulnClass: "sqli", Severity: "high", Summary: "confirmed", Confidence: ConfidenceHigh})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetFindingStatus(confirmed.FindingID, FindingConfirmed); err != nil {
		t.Fatal(err)
	}
	if _, err := es.RecordCandidateClosure(ctx, CandidateClosureInput{Worker: "worker", VulnClass: "ssrf", Severity: "medium", Summary: "candidate", Outcome: FindingOpenProofGap, Confidence: ConfidenceLow, ProofGap: "need more"}); err != nil {
		t.Fatal(err)
	}
	active, err := es.CountActiveFindings()
	if err != nil || active != 3 {
		t.Fatalf("active=%d err=%v", active, err)
	}
	confirmedCount, err := es.CountConfirmedFindings()
	if err != nil || confirmedCount != 1 {
		t.Fatalf("confirmed=%d err=%v", confirmedCount, err)
	}
}

func TestSchedulerSoftlyPrefersOpenGoalLinkedIntents(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	expID, err := d.CreateExploration("test", "goal scheduling")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	es := d.Exploration(expID)
	goal, err := es.AddGoal(map[string]any{"text": "目标"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := es.AddIntent(map[string]any{"summary": "目标相关"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	unlinked, err := es.AddIntent(map[string]any{"summary": "全局侦察"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Link(goal, RelSpawns, linked); err != nil {
		t.Fatal(err)
	}
	report, err := es.ScheduleReport(10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Rows) < 2 || report.Rows[0].IntentID != linked || report.Rows[1].IntentID != unlinked {
		t.Fatalf("goal-linked should rank first: %+v", report.Rows)
	}
	if report.Rows[0].Components.Goal != 40 {
		t.Fatalf("goal component=%v", report.Rows[0].Components.Goal)
	}
}
