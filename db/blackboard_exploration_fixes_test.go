package db

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func openFixesTestDB(t *testing.T) (*DB, *ExplorationStore) {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions(
		fmt.Sprintf("audit-fixes-%d", time.Now().UnixNano()),
		"verify exploration fixes",
		TaskCreateOptions{AssetScopePolicy: AssetScopePolicyTarget},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	return d, d.Exploration(task.ExplorationID)
}

// Bug 9: scoped lineage queries return derived_from/spawns parents, yields, and reaches.
func TestScopedLineageQueriesReturnParentsYieldsAndReaches(t *testing.T) {
	_, ts := openFixesTestDB(t)

	goal, err := ts.AddNode(KindGoal, map[string]any{"text": "compromise host"}, 0, "open", "user", nil)
	if err != nil {
		t.Fatal(err)
	}
	fact, err := ts.AddNode(KindFact, map[string]any{"summary": "observed login", "polarity": "positive"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := ts.AddIntentGraph(
		map[string]any{"summary": "exploit login", "goal_id": goal},
		7, nil, "planner",
		[]IntentEdge{{From: goal, Rel: RelSpawns}, {From: fact, Rel: RelDerivedFrom}},
	)
	if err != nil {
		t.Fatal(err)
	}
	finding, err := ts.AddNode(KindFinding, map[string]any{"summary": "rce confirmed"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(intent, RelYields, finding); err != nil {
		t.Fatal(err)
	}
	fh, err := ts.AddNode(KindFoothold, map[string]any{"summary": "shell on web01"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	ad, err := ts.AddNode(KindADObject, map[string]any{"name": "DC01.CORP.LOCAL", "owned": false}, 0, StateADActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(fh, RelReaches, ad); err != nil {
		t.Fatal(err)
	}

	parents, err := ts.LineageParentsForNodes([]int64{intent})
	if err != nil {
		t.Fatal(err)
	}
	wantParents := []int64{goal, fact}
	if !reflect.DeepEqual(parents[intent], wantParents) {
		t.Fatalf("LineageParentsForNodes = %v, want %v", parents[intent], wantParents)
	}

	yields, err := ts.YieldsForIntents([]int64{intent})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(yields[intent], []int64{finding}) {
		t.Fatalf("YieldsForIntents = %v, want [%d]", yields[intent], finding)
	}

	reaches, err := ts.ReachesForSources([]int64{fh})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reaches[fh], []int64{ad}) {
		t.Fatalf("ReachesForSources = %v, want [%d]", reaches[fh], ad)
	}
}

// Bug 10: BlockedIntentSignature only includes strict blocked intents, ignoring advisory.
func TestBlockedIntentSignatureIgnoresAdvisoryDependencies(t *testing.T) {
	_, ts := openFixesTestDB(t)

	pre, err := ts.AddIntent(map[string]any{"summary": "prereq"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	adv, err := ts.AddIntentGraph(
		map[string]any{"summary": "advisory downstream", "depends_on": []int64{pre}, "depends_on_mode": DependencyModeAdvisory},
		5, nil, "planner", []IntentEdge{{To: pre, Rel: RelDependsOn}},
	)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := ts.BlockedIntentSignature()
	if err != nil {
		t.Fatal(err)
	}
	if sig != "" {
		t.Fatalf("advisory dependency must yield empty signature, got %q (adv=%d)", sig, adv)
	}

	strict, err := ts.AddIntentGraph(
		map[string]any{"summary": "strict downstream", "depends_on": []int64{pre}, "depends_on_mode": DependencyModeStrict},
		5, nil, "planner", []IntentEdge{{To: pre, Rel: RelDependsOn}},
	)
	if err != nil {
		t.Fatal(err)
	}
	sig, err = ts.BlockedIntentSignature()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sig, fmt.Sprintf("%d=%d:open", strict, pre)) || strings.Contains(sig, fmt.Sprintf("%d=", adv)) {
		t.Fatalf("signature should include only strict=%d, got %q", strict, sig)
	}
}

// Bug 11c: soft deleting or hard cancelling an intent strips its ID from surviving
// dependents' payload.depends_on inside the same transaction.
func TestDeleteAndCancelIntentStripDependsOnPayload(t *testing.T) {
	_, ts := openFixesTestDB(t)

	preSoft, err := ts.AddIntent(map[string]any{"summary": "soft deleted prereq"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	preKeep, err := ts.AddIntent(map[string]any{"summary": "kept prereq"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	preHard, err := ts.AddIntent(map[string]any{"summary": "hard cancelled prereq"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	down, err := ts.AddIntentGraph(
		map[string]any{
			"summary":         "dependent",
			"depends_on":      []int64{preSoft, preHard, preKeep},
			"depends_on_mode": DependencyModeStrict,
		},
		5, nil, "planner",
		[]IntentEdge{
			{To: preSoft, Rel: RelDependsOn},
			{To: preHard, Rel: RelDependsOn},
			{To: preKeep, Rel: RelDependsOn},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, deps, err := ts.SoftDeleteIntent(preSoft, "no longer needed"); err != nil || len(deps) != 1 || deps[0] != down {
		t.Fatalf("SoftDeleteIntent deps=%v err=%v, want [%d]", deps, err, down)
	}
	checkDeps := func(want []int64, label string) {
		n, err := ts.GetNode(down)
		if err != nil || n == nil {
			t.Fatalf("%s GetNode(%d): %+v %v", label, down, n, err)
		}
		var payload struct {
			Mode      string  `json:"depends_on_mode"`
			DependsOn []int64 `json:"depends_on"`
		}
		if err := json.Unmarshal(n.Payload, &payload); err != nil {
			t.Fatalf("%s unmarshal payload: %v", label, err)
		}
		if payload.Mode != DependencyModeStrict {
			t.Fatalf("%s lost depends_on_mode: %q", label, payload.Mode)
		}
		if !reflect.DeepEqual(payload.DependsOn, want) {
			t.Fatalf("%s depends_on = %v, want %v", label, payload.DependsOn, want)
		}
	}
	checkDeps([]int64{preHard, preKeep}, "after soft delete")

	if _, err := ts.CancelIntent(preHard); err != nil {
		t.Fatalf("CancelIntent: %v", err)
	}
	checkDeps([]int64{preKeep}, "after hard cancel")
}
