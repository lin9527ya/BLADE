package db

import "testing"

// DriftCorrectionFor must catch a capability goal that keeps producing
// info/surface facts or medium findings, and stop as soon as real capability
// evidence appears.
func TestDriftCorrectionForInfoAndMediumOnly(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿到 RCE 并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "可达性矩阵审计", "goal_id": goal}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "WAF 覆盖不全", "confidence": "observed", "evidence": "GET /admin 403",
		"enables": []string{"info"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	// A medium finding is a clue, not capability progress. It must be visible to
	// the corrector, otherwise the exact "shape audit" loop stays invisible.
	finding, err := s.AddNode(KindFinding, map[string]any{"summary": "medium access-control bypass"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, finding); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO findings(task_id,node_id,evidence,status,severity) VALUES($1,$2,'evidence','confirmed','medium')`, taskID, finding); err != nil {
		t.Fatal(err)
	}
	// Age the goal past the grace/stale windows.
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '20 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}

	got, err := s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Active || len(got.Goals) != 1 || got.Goals[0].GoalID != goal {
		t.Fatalf("capability drift should be active: %+v", got)
	}
	reasons := map[string]bool{}
	for _, r := range got.Goals[0].Reasons {
		reasons[r] = true
	}
	if !reasons["info_only"] || !reasons["medium_only"] {
		t.Fatalf("missing info_only/medium_only: %+v", got.Goals[0])
	}
	if got.Goals[0].MediumFindings != 1 || got.Goals[0].InfoFacts != 1 {
		t.Fatalf("drift counts=%+v", got.Goals[0])
	}

	// An `access`-tagged fact is a clue, not progress: the corrector stays active
	// and counts it separately from info/surface facts.
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "浏览器可访问站点", "confidence": "observed", "evidence": "playwright title=Home",
		"enables": []string{"access"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	got, err = s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Active || len(got.Goals) != 1 || got.Goals[0].ClueFacts != 1 {
		t.Fatalf("access-tagged fact must not clear drift: %+v", got)
	}

	// A real active foothold node clears the gap, so the corrector goes quiet.
	fh, err := s.AddNode(KindFoothold, map[string]any{"summary": "拿到低权限 shell"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, fh); err != nil {
		t.Fatal(err)
	}
	got, err = s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || len(got.Goals) != 0 {
		t.Fatalf("active foothold must clear drift: %+v", got)
	}
}

// Non-capability goals (report/coverage) must never be swept into capability
// drift just because they produced info facts.
func TestDriftCorrectionIgnoresNonCapabilityGoals(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "整理渗透测试报告并汇总覆盖"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.AddIntent(map[string]any{"summary": "整理证据", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraph(map[string]any{
		"summary": "报告素材", "confidence": "observed", "evidence": "notes", "enables": []string{"info"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '20 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}
	got, err := s.DriftCorrectionFor(8)
	if err != nil {
		t.Fatal(err)
	}
	if got.Active || len(got.Goals) != 0 {
		t.Fatalf("non-capability goal must not drift: %+v", got)
	}
}
