package db

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestBlackboardHealthSummaryMetrics(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	task, err := d.CreateTask("bb-health", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)

	// 1. Two terminal intents: one with a yielded fact, one empty negative.
	i1, err := ts.AddIntent(map[string]any{"summary": "intent with yield"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	i2, err := ts.AddIntent(map[string]any{"summary": "intent without yield"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	_, err = ts.AddIntent(map[string]any{"summary": "still open intent"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// Trigger two live dedup merges so dedup_merged_total is incremented persistently.
	dID1, dup1, err := ts.AddIntentGraphDedup(map[string]any{"summary": "dedup target /login", "route": "auth-login"}, 5, nil, "planner", nil)
	if err != nil || dup1 || dID1 <= 0 {
		t.Fatalf("first dedup insert failed: id=%d dup=%v err=%v", dID1, dup1, err)
	}
	dID2, dup2, err := ts.AddIntentGraphDedup(map[string]any{"summary": "dedup target /login", "route": "auth-login"}, 7, nil, "planner", nil)
	if err != nil || !dup2 || dID2 != dID1 {
		t.Fatalf("expected merge onto #%d, got id=%d dup=%v err=%v", dID1, dID2, dup2, err)
	}
	dID3, dup3, err := ts.AddIntentGraphDedup(map[string]any{"summary": "dedup target /login", "route": "auth-login"}, 6, nil, "planner", nil)
	if err != nil || !dup3 || dID3 != dID1 {
		t.Fatalf("expected second merge onto #%d, got id=%d dup=%v err=%v", dID1, dID3, dup3, err)
	}
	if _, err := ts.AddFactGraph(map[string]any{"summary": "yielded observation", "polarity": "positive"}, "worker#1", nil, i1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET state='done' WHERE id=$1`, i1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET state='negative' WHERE id=$1`, i2); err != nil {
		t.Fatal(err)
	}

	// 2. Dead-end negative fact.
	if _, err := ts.AddFactGraph(map[string]any{
		"summary":   "dead end path",
		"fact_type": "dead_end",
		"polarity":  "negative",
	}, "observer", nil, i2, nil); err != nil {
		t.Fatal(err)
	}

	// 3. Two 0-Token knowledge source leads; one adopted by a spawned intent.
	ks1, err := ts.AddNode(KindFact, map[string]any{"summary": "ks cve lead 1"}, 5, "confirmed", "ks:cve_match", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddNode(KindFact, map[string]any{"summary": "ks traffic lead 2"}, 5, "confirmed", "ks:traffic_diff", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,$3,$4)`,
		ts.ID(), ks1, RelSpawns, i1); err != nil {
		t.Fatal(err)
	}

	// 4. One human hint, one system hint, one open hypothesis.
	if _, err := ts.AddNode(KindHint, map[string]any{"text": "human hint"}, 0, StateHintActive, "human", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.AddSystemHint(SystemHintSpec{
		Source:   HintSourceStagnation,
		Text:     "system hint",
		DedupKey: "test:sys:1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddHypothesisFrom("shared hypothesis", "detail", "work#1", nil, i1); err != nil {
		t.Fatal(err)
	}

	h, err := ts.BlackboardHealthSummary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.IntentsTotal != 4 || h.IntentsTerminal != 2 || h.IntentsWithYield != 2 {
		// Note: i2 also yielded the dead_end fact; dID1 is open. Verify exact counts.
		t.Fatalf("unexpected intent counts: %+v", h)
	}
	if h.DedupMergedTotal != 2 {
		t.Fatalf("dedup_merged_total=%d, want 2", h.DedupMergedTotal)
	}
	if math.Abs(h.IntentYieldRate-1.0) > 0.001 {
		t.Fatalf("intent_yield_rate=%.3f, want 1.0", h.IntentYieldRate)
	}
	if h.DeadEndsTotal != 1 {
		t.Fatalf("dead_ends_total=%d, want 1", h.DeadEndsTotal)
	}
	if h.KSLeadsTotal != 2 || h.KSLeadsAdopted != 1 || math.Abs(h.KSLeadAdoptionRate-0.5) > 0.001 {
		t.Fatalf("unexpected ks lead adoption: %+v", h)
	}
	if h.ActiveHumanHints != 1 || h.ActiveSystemHints != 1 || h.HypothesesOpen != 1 {
		t.Fatalf("unexpected hints/hypotheses: %+v", h)
	}
	if flush := BlackboardFlushMetrics(); flush.CommitsTotal == 0 {
		t.Fatalf("expected blackboard flush commits_total > 0 after writes, got %+v", flush)
	}
}

func TestBlackboardFlushMetricsTracking(t *testing.T) {
	before := BlackboardFlushMetrics()
	ObserveBlackboardFlushDuration("unit_fast", 5*time.Millisecond)
	ObserveBlackboardFlushDuration("unit_slow", 80*time.Millisecond)
	after := BlackboardFlushMetrics()
	if after.CommitsTotal < before.CommitsTotal+2 {
		t.Fatalf("commits_total did not advance: before=%+v after=%+v", before, after)
	}
	if after.SlowCommitsTotal < before.SlowCommitsTotal+1 {
		t.Fatalf("slow_commits_total did not advance on 80ms commit: before=%+v after=%+v", before, after)
	}
	if after.MaxCommitMS < 80 {
		t.Fatalf("max_commit_ms=%d, want >= 80", after.MaxCommitMS)
	}
}
