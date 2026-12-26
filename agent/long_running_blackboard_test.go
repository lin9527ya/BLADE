package agent

import (
	"encoding/json"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestStrategicFrontierProjectionBudgetAndStructuredDigest(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTaskWithOptions("frontier projection", "verify strategic frontier", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	st := d.Exploration(task.ExplorationID)
	as := d.Assets()
	aid, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://frontier-proj.example.test", TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM assets WHERE id=$1`, aid) })

	// Add an unadvanced foothold + salient unconsumed fact on aid.
	fhID, err := st.AddLinkedNode(db.KindFoothold, map[string]any{
		"summary":    "shell access on frontier-proj",
		"access":     "ssh",
		"privilege":  "user",
		"evidence":   "id -> uid=1000",
		"confidence": db.ConfidenceHigh,
	}, 8, db.StateLootActive, "worker#1", []int64{aid}, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddFactGraph(map[string]any{
		"summary":    "sudoers allows nopasswd binary",
		"confidence": db.ConfidenceObserved,
		"evidence":   "sudo -l -> (root) NOPASSWD: /usr/bin/find",
		"polarity":   "positive",
		"enables":    []string{"privilege", "foothold"},
	}, "worker#1", []int64{aid}, 0, nil); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(st, "planner")
	tools.SetAssetStore(as, as.Companies())
	tools.SetTaskID(task.ID)

	// 1. Full overview must surface unadvanced_chains & asset_frontier.
	full := tools.graphOverviewData()
	chains, ok := full["unadvanced_chains"].([]map[string]any)
	if !ok || len(chains) == 0 || chains[0]["loot_id"] != fhID {
		t.Fatalf("expected unadvanced_chains containing foothold #%d in full overview, got %+v", fhID, full["unadvanced_chains"])
	}
	frontier, ok := full["asset_frontier"].([]db.AssetFrontierRow)
	if !ok || len(frontier) == 0 || frontier[0].AssetID != aid {
		t.Fatalf("expected asset_frontier containing asset #%d in full overview, got %+v", aid, full["asset_frontier"])
	}

	// 2. diffFullReconcileView must prune unchanged unadvanced_chains & asset_frontier on identical next round.
	p := &Planner{}
	_, _ = p.diffFullReconcileView(full)
	pruned, unchanged := p.diffFullReconcileView(full)
	if _, exists := pruned["unadvanced_chains"]; exists {
		t.Fatalf("expected unchanged unadvanced_chains pruned on second identical round, unchanged=%v", unchanged)
	}
	if _, exists := pruned["asset_frontier"]; exists {
		t.Fatalf("expected unchanged asset_frontier pruned on second identical round, unchanged=%v", unchanged)
	}

	// 3. Projection budget trimming must protect unadvanced_chains & asset_frontier and trim recent_done_intents before cold_digests.
	bigText := string(make([]byte, 800))
	for i := range bigText {
		_ = i
	}
	big := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	view := map[string]any{
		"unadvanced_chains": chains,
		"asset_frontier":    frontier,
		"recent_done_intents": []map[string]any{
			{"id": 1, "summary": big}, {"id": 2, "summary": big},
			{"id": 3, "summary": big}, {"id": 4, "summary": big},
			{"id": 5, "summary": big}, {"id": 6, "summary": big},
		},
		"cold_digests": []map[string]any{
			{"id": 10, "body": big}, {"id": 11, "body": big},
			{"id": 12, "body": big}, {"id": 13, "body": big},
		},
	}
	applyProjectionBudgetWith(view, 1200)
	if _, ok := view["unadvanced_chains"]; !ok {
		t.Fatal("budget trimmer must never drop unadvanced_chains")
	}
	if _, ok := view["asset_frontier"]; !ok {
		t.Fatal("budget trimmer must never drop asset_frontier")
	}
	if trimmed, _ := view["budget_trimmed"].(map[string]int); trimmed["recent_done_intents"] == 0 {
		t.Fatalf("expected recent_done_intents to be trimmed first, got trimmed=%v", trimmed)
	}

	// 4. Structured digestPayload must capture asset_ids, enables, and counts.
	rawFact1, _ := json.Marshal(map[string]any{"summary": "f1", "polarity": "negative", "asset_ids": []int64{aid}, "enables": []string{"surface"}})
	rawFact2, _ := json.Marshal(map[string]any{"summary": "f2", "polarity": "positive", "asset_ids": []int64{aid}, "enables": []string{"access"}})
	rawIntent, _ := json.Marshal(map[string]any{"summary": "i1", "asset_ids": []int64{aid}})
	nodeByID := map[int64]*db.Node{
		1: {ID: 1, Kind: db.KindFact, Payload: rawFact1},
		2: {ID: 2, Kind: db.KindFact, Payload: rawFact2},
		3: {ID: 3, Kind: db.KindIntent, Payload: rawIntent},
	}
	dp := digestPayload("compressed summary", block{Members: []int64{1, 2, 3}, Anchors: []int64{99}}, nodeByID, 1, "sig1")
	if dp["facts_count"] != 2 || dp["intents_count"] != 1 || dp["dead_end_count"] != 1 {
		t.Fatalf("unexpected structured digest counts: %+v", dp)
	}
	aids, _ := dp["asset_ids"].([]int64)
	ens, _ := dp["enables"].([]string)
	if len(aids) != 1 || aids[0] != aid || len(ens) != 2 {
		t.Fatalf("unexpected structured digest metadata: asset_ids=%v enables=%v", aids, ens)
	}
}
