package db

import (
	"context"
	"testing"
)

func TestExplorationDeleteTriggerCleansBlackboardWithoutResurrectingOrphans(t *testing.T) {
	d, s := intentLeaseFixture(t)
	expID := s.ID()

	// Seed several nodes/edges so blackboard_events & blackboard_versions are populated.
	f1, err := s.AddFactGraph(map[string]any{"summary": "orphan check fact 1", "confidence": ConfidenceObserved, "evidence": "ok"}, "worker", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddIntentGraph(map[string]any{"summary": "orphan check intent"}, 5, nil, "planner", []IntentEdge{{From: f1, Rel: RelDerivedFrom}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ObserverBatch("orphan_test_stream", 10); err != nil {
		t.Fatal(err)
	}

	// Directly deleting tasks + explorations (bypassing DeleteTask) MUST clean
	// all un-FK'd blackboard tables AND deferred blackboard_flush MUST NOT
	// resurrect blackboard_versions or append delete events on commit.
	if _, err := d.Exec(`DELETE FROM tasks WHERE exploration_id=$1`, expID); err != nil {
		t.Fatalf("DELETE FROM tasks failed: %v", err)
	}
	if _, err := d.Exec(`DELETE FROM explorations WHERE id=$1`, expID); err != nil {
		t.Fatalf("DELETE FROM explorations failed: %v", err)
	}

	for _, table := range []string{
		"blackboard_events",
		"blackboard_operations",
		"blackboard_outbox",
		"blackboard_versions",
		"observer_watermarks",
	} {
		var cnt int64
		if err := d.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE exploration_id=$1`, expID).Scan(&cnt); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if cnt != 0 {
			t.Fatalf("expected 0 rows in %s for deleted exploration #%d, got %d", table, expID, cnt)
		}
	}
}

func TestPurgeOrphanBlackboardStateReclaimsOrphansAndPreservesLive(t *testing.T) {
	d, live := intentLeaseFixture(t)
	liveExpID := live.ID()

	if _, err := live.AddFactGraph(map[string]any{"summary": "live fact", "confidence": ConfidenceObserved, "evidence": "ok"}, "worker", nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	var liveEventsBefore int64
	if err := d.QueryRow(`SELECT COUNT(*) FROM blackboard_events WHERE exploration_id=$1`, liveExpID).Scan(&liveEventsBefore); err != nil {
		t.Fatal(err)
	}
	if liveEventsBefore == 0 {
		t.Fatal("expected live exploration to have blackboard_events")
	}

	// Seed synthetic historical orphan rows for a non-existent exploration id.
	const ghostExpID int64 = 999999991
	if _, err := d.Exec(`INSERT INTO blackboard_versions(exploration_id, epoch, revision, event_seq) VALUES($1,'e',3,3) ON CONFLICT DO NOTHING`, ghostExpID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO blackboard_events(exploration_id, seq, epoch, revision, entity, object_key, operation) VALUES($1,1,'e',1,'node','1','insert'),($1,2,'e',2,'node','2','insert') ON CONFLICT DO NOTHING`, ghostExpID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO observer_watermarks(exploration_id, stream, last_seq) VALUES($1,'s',2) ON CONFLICT DO NOTHING`, ghostExpID); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	orphansBefore, err := d.CountOrphanBlackboardEvents(ctx)
	if err != nil || orphansBefore < 2 {
		t.Fatalf("expected >=2 orphan blackboard_events before purge, got %d err=%v", orphansBefore, err)
	}

	res, err := d.PurgeOrphanBlackboardState(ctx, 1)
	if err != nil {
		t.Fatalf("PurgeOrphanBlackboardState failed: %v", err)
	}
	if res.Events < 2 || res.Versions < 1 || res.Watermarks < 1 {
		t.Fatalf("unexpected purge counts: %+v", res)
	}

	orphansAfter, err := d.CountOrphanBlackboardEvents(ctx)
	if err != nil || orphansAfter != 0 {
		t.Fatalf("expected 0 orphan blackboard_events after purge, got %d err=%v", orphansAfter, err)
	}
	var liveEventsAfter int64
	if err := d.QueryRow(`SELECT COUNT(*) FROM blackboard_events WHERE exploration_id=$1`, liveExpID).Scan(&liveEventsAfter); err != nil {
		t.Fatal(err)
	}
	if liveEventsAfter != liveEventsBefore {
		t.Fatalf("live exploration events changed: before=%d after=%d", liveEventsBefore, liveEventsAfter)
	}
}
