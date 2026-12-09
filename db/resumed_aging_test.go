package db

import "testing"

func TestResumedIntentRestartsAgingClock(t *testing.T) {
	d, s := intentLeaseFixture(t)
	id, err := s.AddIntent(map[string]any{"summary": "resumed branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.GetNode(id)
	if err != nil || n == nil {
		t.Fatalf("node=%v err=%v", n, err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at=now()-interval '1 hour',
  payload=payload || jsonb_build_object('resumed_at', to_jsonb(now())) WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	n, _ = s.GetNode(id)
	if frontierOverdue(n, nowForTest()) {
		t.Fatal("a just-resumed branch must not immediately earn FairWait from its old created_at")
	}
	if since := intentActiveSince(n); since.Before(n.CreatedAt) {
		t.Fatalf("activeSince=%v created=%v", since, n.CreatedAt)
	}
}
