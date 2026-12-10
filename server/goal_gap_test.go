package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

// TestSweepStarvingGoalsWakesOncePerWindow pins the goal-gap event: a starving
// goal is not an event in the graph, so without this sweep nothing would ever
// ask the planner to fix it. It must wake once per window, not every tick.
func TestSweepStarvingGoalsWakesOncePerWindow(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("no test database configured")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("goal-gap-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)

	goal, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := ts.AddIntent(map[string]any{"summary": "零产出分支"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goal, db.RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	// Age past the no-yield grace so the goal counts as starving.
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '16 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}

	prev := goalGapWakeAfter
	goalGapWakeAfter = 0
	t.Cleanup(func() { goalGapWakeAfter = prev })

	e := &Engine{}
	tk := &Task{ID: fmt.Sprint(task.ID), Store: ts, notify: make(chan struct{}, 4)}
	e.sweepStarvingGoals(tk)
	select {
	case <-tk.notify:
		t.Fatal("first observation must only start the clock, not wake")
	default:
	}
	e.sweepStarvingGoals(tk)
	select {
	case <-tk.notify:
	default:
		t.Fatal("starving goal must wake the planner once the window elapsed")
	}

	// With a normal window, an immediate re-sweep must be throttled.
	goalGapWakeAfter = 10 * time.Minute
	e.sweepStarvingGoals(tk)
	select {
	case <-tk.notify:
		t.Fatal("wake must be throttled per goal, not repeated every sweep")
	default:
	}

	// A yielding branch clears the gap and the tracker.
	if _, err := ts.AddFactGraph(map[string]any{"summary": "后台端口开放"}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	e.sweepStarvingGoals(tk)
	n, err := ts.OpenGoalGapIDs(8)
	if err != nil || len(n) != 0 {
		t.Fatalf("gap should clear after yield: %v %v", n, err)
	}
}
