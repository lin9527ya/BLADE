package db

import (
	"testing"
	"time"
)

func TestGoalProgressSeparatesWaitingFromDone(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿到 admin"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	open, err := s.AddIntent(map[string]any{"summary": "open branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := s.AddIntent(map[string]any{"summary": "waiting branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, open); err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, waiting); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(waiting, StateIntentWaiting); err != nil {
		t.Fatal(err)
	}
	progress, err := s.GoalProgressFor([]int64{goal})
	if err != nil {
		t.Fatal(err)
	}
	p := progress[goal]
	if p.Waiting != 1 || p.Open != 1 || p.Done != 0 {
		t.Fatalf("progress=%+v want waiting=1 open=1 done=0", p)
	}
	n, err := s.CountOpenGoalsWithoutLiveIntent()
	if err != nil || n != 0 {
		t.Fatalf("open goal without live=%d err=%v (open branch still live)", n, err)
	}
	n, err = s.CountOpenGoalsWaitingOnly()
	if err != nil || n != 0 {
		t.Fatalf("waiting-only=%d err=%v (has open branch)", n, err)
	}
	// Make the open branch waiting: the goal is now waiting-only, not done.
	if err := s.SetNodeState(open, StateIntentWaiting); err != nil {
		t.Fatal(err)
	}
	progress, _ = s.GoalProgressFor([]int64{goal})
	if progress[goal].Waiting != 2 || progress[goal].Done != 0 {
		t.Fatalf("progress after both waiting=%+v", progress[goal])
	}
	if n, err = s.CountOpenGoalsWithoutLiveIntent(); err != nil || n != 1 {
		t.Fatalf("no-live=%d err=%v want 1", n, err)
	}
	if n, err = s.CountOpenGoalsWaitingOnly(); err != nil || n != 1 {
		t.Fatalf("waiting-only=%d err=%v want 1", n, err)
	}
	stats, err := s.GoalDriftFor([]int64{goal})
	if err != nil {
		t.Fatal(err)
	}
	if d := stats[goal]; !d.NoLive || d.Waiting != 2 || d.LastEvidenceAgeMinutes != -1 {
		t.Fatalf("drift=%+v", d)
	}
	_ = time.Now
}
