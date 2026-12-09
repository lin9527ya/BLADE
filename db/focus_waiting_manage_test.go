package db

import "testing"

func TestWaitingIntentCanBeReprioritizedRetiredAndDropped(t *testing.T) {
	_, s := intentLeaseFixture(t)
	id, err := s.AddIntent(map[string]any{"summary": "waiting branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(id, StateIntentWaiting); err != nil {
		t.Fatal(err)
	}
	priority := 8
	res, err := s.BatchUpdateIntents("keep priority", []ReprioritizeIntentUpdate{{IntentID: id, Priority: &priority}})
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].Changed || res[0].NewState != StateIntentWaiting || res[0].NewPriority != 8 {
		t.Fatalf("keep=%+v", res[0])
	}
	res, err = s.BatchUpdateIntents("resume must not bypass requires", []ReprioritizeIntentUpdate{{IntentID: id, Action: "resume"}})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Skipped == "" || res[0].Changed {
		t.Fatalf("resume waiting should be skipped: %+v", res[0])
	}
	res, err = s.BatchUpdateIntents("retire dormant branch", []ReprioritizeIntentUpdate{{IntentID: id, Action: "retire"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].Changed || res[0].NewState != "paused" {
		t.Fatalf("retire=%+v", res[0])
	}
	n, _ := s.GetNode(id)
	if n == nil || n.State != "paused" {
		t.Fatalf("node=%+v", n)
	}

	id2, err := s.AddIntent(map[string]any{"summary": "another waiting branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(id2, StateIntentWaiting); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SoftDeleteIntent(id2, "drop waiting"); err != nil {
		t.Fatalf("drop waiting: %v", err)
	}
}
