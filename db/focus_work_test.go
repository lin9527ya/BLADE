package db

import "testing"

func TestFocusWorkCountsMatchesRoutesAndAssets(t *testing.T) {
	_, s := intentLeaseFixture(t)
	focus := ExplorationFocus{
		Mode:          ExploreModeDeepen,
		FocusRoutes:   []string{"Admin-RCE"},
		FocusAssetIDs: []int64{42},
	}

	if _, err := s.AddIntent(map[string]any{"summary": "open route work", "risk_area": "admin-rce"}, 6, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	running, err := s.AddIntent(map[string]any{"summary": "running route work", "contract": map[string]any{"route": "ADMIN-RCE"}}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimIntent(running, "worker#focus", IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim running focus intent: %v %v", ok, err)
	}
	if _, err := s.AddIntent(map[string]any{"summary": "asset work", "asset_ids": []int64{99, 42}}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntent(map[string]any{"summary": "other route", "risk_area": "recon"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	done, err := s.AddIntent(map[string]any{"summary": "finished focus work", "risk_area": "admin-rce"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(done, "done"); err != nil {
		t.Fatal(err)
	}

	counts, err := s.FocusWorkCounts(focus)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Open != 2 || counts.Running != 1 {
		t.Fatalf("counts=%+v want open=2 running=1", counts)
	}

	empty, err := s.FocusWorkCounts(ExplorationFocus{Mode: ExploreModeDeepen})
	if err != nil || empty != (FocusWorkCounts{}) {
		t.Fatalf("focus without targets counts=%+v err=%v", empty, err)
	}
	if none, err := s.FocusWorkCounts(ExplorationFocus{Mode: ExploreModeDeepen, FocusRoutes: []string{"nope"}}); err != nil || none != (FocusWorkCounts{}) {
		t.Fatalf("unmatched focus counts=%+v err=%v", none, err)
	}
}
