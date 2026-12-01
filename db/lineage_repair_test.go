package db

import (
	"context"
	"testing"
)

// TestRepairGoalIntentLineage 验证旧图修复只补 origin→intent 派生边：
// 目标→意图边必须保留，目标不补 origin→goal 初始边；重复执行保持幂等。
func TestRepairGoalIntentLineage(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	task, err := d.CreateTaskWithOptions("lineage repair", "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	expID := task.ExplorationID
	es := d.Exploration(expID)
	origin, err := es.OriginFactID()
	if err != nil || origin <= 0 {
		t.Fatalf("origin fact missing: %v", err)
	}
	goal, err := es.AddNode(KindGoal, map[string]any{"text": "goal"}, 0, "open", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := es.AddNode(KindIntent, map[string]any{"summary": "intent"}, 5, "open", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	conn, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := repairGoalIntentLineage(context.Background(), conn); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	if err := repairGoalIntentLineage(context.Background(), conn); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	conn.Close()
	var goalIntent, originGoal, originIntent int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND src_id=$2 AND rel=$3 AND dst_id=$4`, expID, goal, RelSpawns, intent).Scan(&goalIntent); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND src_id=$2 AND rel=$3 AND dst_id=$4`, expID, origin, RelSpawns, goal).Scan(&originGoal); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND src_id=$2 AND rel=$3 AND dst_id=$4`, expID, origin, RelDerivedFrom, intent).Scan(&originIntent); err != nil {
		t.Fatal(err)
	}
	if goalIntent != 1 || originGoal != 0 || originIntent != 1 {
		t.Fatalf("lineage repair = goalIntent %d, originGoal %d, originIntent %d; want 1,0,1", goalIntent, originGoal, originIntent)
	}
}

// TestGoalIntentSpawnSurvivesRestart pins the startup repair contract: the
// current decomposition axis is goal --spawns--> intent and must not be deleted
// or rewritten to origin --spawns--> goal when BLADE restarts.
func TestGoalIntentSpawnSurvivesRestart(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	task, err := d.CreateTaskWithOptions("lineage restart", "goal", TaskCreateOptions{})
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	es := d.Exploration(task.ExplorationID)
	goal, err := es.AddGoal(map[string]any{"text": "keep spawns"}, "planner")
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	intent, err := es.AddIntent(map[string]any{"summary": "linked branch", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	if _, err := es.LinkIntentToGoal(goal, intent); err != nil {
		d.Close()
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	defer reopened.DeleteTask(task.ID)
	var spawns, originGoal int
	if err := reopened.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND src_id=$2 AND rel=$3 AND dst_id=$4`, task.ExplorationID, goal, RelSpawns, intent).Scan(&spawns); err != nil {
		t.Fatal(err)
	}
	if err := reopened.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND rel=$2 AND dst_id=$3`, task.ExplorationID, RelSpawns, goal).Scan(&originGoal); err != nil {
		t.Fatal(err)
	}
	if spawns != 1 || originGoal != 0 {
		t.Fatalf("after restart spawns=%d originGoal=%d, want 1/0", spawns, originGoal)
	}
}
