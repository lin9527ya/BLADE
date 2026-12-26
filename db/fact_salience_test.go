package db

import (
	"fmt"
	"testing"
	"time"
)

// TestLongRunning2000FactsSalienceAndFrontier simulates a long-running task
// with 2,000+ facts and verifies that:
//  1. Early high-signal unconsumed facts are still recalled at the top by
//     ListSalientUnconsumedFacts and OldestUnconsumedFacts.
//  2. CapabilitiesTotals counts across the entire graph (no 120-row truncation).
//  3. AssetFrontierMatrix ranks under-worked high-signal assets ahead of busy ones.
//  4. LoadColdTopology returns accurate lightweight topology + pinned flags.
//  5. QueryBlackboard filters by enables/polarity/confidence/unconsumed_only/goal_id.
func TestLongRunning2000FactsSalienceAndFrontier(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	task, err := d.CreateTaskWithOptions("long-run 2k facts", "scale test", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	st := d.Exploration(task.ExplorationID)
	as := d.Assets()

	assetNeglected, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://neglected-2k.example.test", TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	assetBusy, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://busy-2k.example.test", TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM assets WHERE id IN ($1,$2)`, assetNeglected, assetBusy)
	})

	// Seed a goal + spawned intent + active busy intent.
	goalID, err := st.AddNode(KindGoal, map[string]any{"text": "获取核心管理权限"}, 10, "open", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	goalIntent, err := st.AddIntentGraph(map[string]any{"summary": "goal branch probe", "goal_id": goalID}, 8, []int64{assetBusy}, "planner", []IntentEdge{{From: goalID, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetNodeState(goalIntent, "running"); err != nil {
		t.Fatal(err)
	}

	// Early plain info facts (positions 1..6) that used to starve OldestUnconsumedFacts(5).
	for i := 0; i < 6; i++ {
		if _, err := st.AddFactGraph(map[string]any{
			"summary":    fmt.Sprintf("early low-value info fact #%d", i),
			"confidence": ConfidenceObserved,
			"evidence":   "HTTP 200",
			"polarity":   "neutral",
			"enables":    []string{"info"},
		}, "worker#1", []int64{assetBusy}, 0, nil); err != nil {
			t.Fatal(err)
		}
	}

	// Early buried high-signal fact #1: credential enable on neglected asset.
	credFactID, err := st.AddFactGraph(map[string]any{
		"summary":    "discovered leaked JWT signing key in backup config",
		"detail":     "config.bak contains HS256 secret",
		"confidence": ConfidenceObserved,
		"evidence":   "GET /config.bak -> 200",
		"polarity":   "positive",
		"enables":    []string{"credential", "access"},
	}, "worker#1", []int64{assetNeglected}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Early buried high-signal fact #2: pinned + open lead on goal branch.
	pinnedFactID, err := st.AddFactGraph(map[string]any{
		"summary":    "admin panel accessible via internal header",
		"confidence": ConfidenceObserved,
		"evidence":   "X-Internal: 1 -> 200",
		"polarity":   "positive",
		"pinned":     true,
		"leads":      []map[string]any{{"text": "test role escalation on /admin/users", "asset_ids": []int64{assetBusy}}},
	}, "worker#2", []int64{assetBusy}, goalIntent, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Active unused foothold on assetNeglected (0 active intents on assetNeglected).
	if _, err := st.AddLinkedNode(KindFoothold, map[string]any{
		"summary":    "authenticated admin session on neglected-2k",
		"access":     "session",
		"privilege":  "admin",
		"evidence":   "whoami -> admin",
		"confidence": ConfidenceHigh,
	}, 8, StateLootActive, "worker#1", []int64{assetNeglected}, 0, ""); err != nil {
		t.Fatal(err)
	}

	// Bulk-insert 2,000 newer low-value probe facts so both recency windows (120 / 1000) overflow.
	if _, err := d.Exec(`INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
SELECT $1, 'fact',
       jsonb_build_object(
         'summary', 'probe fact #' || g::text,
         'confidence', 'observed',
         'polarity', CASE WHEN g % 3 = 0 THEN 'negative' ELSE 'neutral' END,
         'enables', jsonb_build_array('info')
       ),
       5, 'confirmed', 'worker#bulk'
FROM generate_series(1, 2000) AS g`, task.ExplorationID); err != nil {
		t.Fatal(err)
	}

	// 1. ListSalientUnconsumedFacts must recall both buried facts despite 2,000 newer facts.
	start := time.Now()
	salient, err := st.ListSalientUnconsumedFacts(12)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ListSalientUnconsumedFacts took too long: %s", elapsed)
	}
	seen := map[int64]bool{}
	for _, f := range salient {
		seen[f.ID] = true
	}
	if !seen[pinnedFactID] || !seen[credFactID] {
		t.Fatalf("expected pinned=%d and cred=%d in top-12 salient facts across 2000+ rows, got %+v", pinnedFactID, credFactID, salient)
	}
	if salient[0].ID != pinnedFactID {
		t.Fatalf("expected pinned fact #%d ranked #1, got #%d (salience=%d)", pinnedFactID, salient[0].ID, salient[0].Salience)
	}

	// 2. OldestUnconsumedFacts(5) must prioritize early high-signal facts over the 6 earlier plain info facts.
	oldest, err := st.OldestUnconsumedFacts(5)
	if err != nil {
		t.Fatal(err)
	}
	oldestSeen := map[int64]bool{}
	for _, f := range oldest {
		oldestSeen[f.ID] = true
	}
	if !oldestSeen[credFactID] || !oldestSeen[pinnedFactID] {
		t.Fatalf("OldestUnconsumedFacts(5) starved high-signal facts behind plain info rows: %+v", oldest)
	}

	// 3. CapabilitiesTotals must reflect whole-graph counts (2006 info + 1 credential + 1 access).
	caps, err := st.CapabilitiesTotals()
	if err != nil {
		t.Fatal(err)
	}
	if caps["credential"] != 1 || caps["access"] != 1 || caps["info"] < 2000 {
		t.Fatalf("CapabilitiesTotals truncated or inaccurate: %+v", caps)
	}

	// 4. AssetFrontierMatrix must rank assetNeglected (0 active intents + foothold + unconsumed cred fact) #1.
	matrix, err := st.AssetFrontierMatrix(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(matrix) < 2 || matrix[0].AssetID != assetNeglected {
		t.Fatalf("expected neglected high-signal asset #%d ranked #1, got %+v", assetNeglected, matrix)
	}
	if matrix[0].ActiveFootholds != 1 || matrix[0].SalientUnconsumed != 1 || matrix[0].ActiveIntents != 0 {
		t.Fatalf("unexpected neglected asset frontier row: %+v", matrix[0])
	}

	// 5. LoadColdTopology must load all 2000+ nodes and preserve pinned=true.
	topoNodes, topoEdges, err := st.LoadColdTopology()
	if err != nil {
		t.Fatal(err)
	}
	if len(topoNodes) < 2010 || len(topoEdges) < 2 {
		t.Fatalf("unexpected topology sizes: nodes=%d edges=%d", len(topoNodes), len(topoEdges))
	}
	pinnedFound := false
	for _, n := range topoNodes {
		if n.ID == pinnedFactID && n.Pinned {
			pinnedFound = true
		}
	}
	if !pinnedFound {
		t.Fatalf("LoadColdTopology missed pinned=true on fact #%d", pinnedFactID)
	}

	// 6. QueryBlackboard multi-dimensional filters across 2,000+ rows.
	qCred, totalCred, err := st.QueryBlackboard(BlackboardQuery{
		Kind:           KindFact,
		Enables:        "credential",
		Polarity:       "positive",
		Confidence:     ConfidenceObserved,
		UnconsumedOnly: true,
		Limit:          10,
	})
	if err != nil || totalCred != 1 || len(qCred) != 1 || qCred[0].ID != credFactID {
		t.Fatalf("QueryBlackboard(enables=credential) mismatch: total=%d nodes=%+v err=%v", totalCred, qCred, err)
	}

	qGoal, totalGoal, err := st.QueryBlackboard(BlackboardQuery{
		Kind:   KindFact,
		GoalID: goalID,
		Limit:  10,
	})
	if err != nil || totalGoal != 1 || len(qGoal) != 1 || qGoal[0].ID != pinnedFactID {
		t.Fatalf("QueryBlackboard(goal_id=%d) mismatch: total=%d nodes=%+v err=%v", goalID, totalGoal, qGoal, err)
	}
}
