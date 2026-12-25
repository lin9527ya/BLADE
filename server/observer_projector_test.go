package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestDeterministicObserverSteersLoopingWorkerAndBroadcastsLoot(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()

	e := NewEngine(m)
	task, err := m.CreateTask("Observer test", "verify observer loop steer & breakthrough broadcast", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
	}()

	assetID, err := m.Assets().UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://obs.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM assets WHERE id=$1`, assetID) })

	loopIntent, err := task.Store.AddIntentGraph(map[string]any{
		"summary":   "looping probe",
		"asset_ids": []int64{assetID},
	}, 7, []int64{assetID}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	siblingIntent, err := task.Store.AddIntentGraph(map[string]any{
		"summary":   "sibling probe on same asset",
		"asset_ids": []int64{assetID},
	}, 7, []int64{assetID}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(loopIntent, "running"); err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(siblingIntent, "running"); err != nil {
		t.Fatal(err)
	}

	// Register both intents as live running works in Engine.
	tid := parseIntDefault(task.ID)
	e.workMu.Lock()
	e.work[loopIntent] = &workExecution{taskID: tid, cancel: func(error) {}, done: make(chan error)}
	e.work[siblingIntent] = &workExecution{taskID: tid, cancel: func(error) {}, done: make(chan error)}
	e.workMu.Unlock()

	// Seed 3 identical-output completed executions + a tool_result activity on loopIntent.
	const sameHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for i := 0; i < 3; i++ {
		if _, err := m.pg.Exec(`INSERT INTO tool_executions(task_id, intent_id, worker, tool, command, status, output_sha256, output_bytes)
VALUES ($1,$2,'work#1','run_execution','curl https://obs.example.test','completed',$3,128)`,
			task.ID, loopIntent, sameHash); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := task.Store.AppendActivity(db.Activity{
		NodeID:  &loopIntent,
		Worker:  "work#1",
		Kind:    "tool_result",
		Tool:    "run_execution",
		Summary: "same output",
	}); err != nil {
		t.Fatal(err)
	}

	// Add a verified credential anchored to the same asset (produced by loopIntent).
	credID, err := task.Store.AddLinkedNode(db.KindCredential, map[string]any{
		"summary":  "admin cookie obtained",
		"username": "admin",
	}, 8, db.StateLootActive, "worker", []int64{assetID}, loopIntent, db.RelYields)
	if err != nil {
		t.Fatal(err)
	}
	// Reset loopIntent's yield check by creating a separate zero-yield looping intent for the stagnation check,
	// OR verify breakthrough broadcast reached siblingIntent!
	st := newObserverTaskState()
	st.steerCooldown = 0
	st.breakthroughInit = true
	st.lastBreakthroughID = credID - 1

	// Create a third zero-yield looping intent so yield count stays 0.
	stagnantIntent, err := task.Store.AddIntentGraph(map[string]any{
		"summary":   "stagnant probe",
		"asset_ids": []int64{assetID},
	}, 6, []int64{assetID}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = task.Store.SetNodeState(stagnantIntent, "running")
	e.workMu.Lock()
	e.work[stagnantIntent] = &workExecution{taskID: tid, cancel: func(error) {}, done: make(chan error)}
	e.workMu.Unlock()
	for i := 0; i < 3; i++ {
		if _, err := m.pg.Exec(`INSERT INTO tool_executions(task_id, intent_id, worker, tool, command, status, output_sha256, output_bytes)
VALUES ($1,$2,'work#2','run_execution','curl https://obs.example.test/decoy','completed',$3,128)`,
			task.ID, stagnantIntent, sameHash); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = task.Store.AppendActivity(db.Activity{
		NodeID:  &stagnantIntent,
		Worker:  "work#2",
		Kind:    "tool_result",
		Tool:    "run_execution",
		Summary: "same decoy output",
	})

	e.runObserverTick(context.Background(), task, st)

	// 1. Stagnant intent must have received an auto-stagnation steer message.
	msg1, ok1 := e.drainSteer(stagnantIntent)
	if !ok1 || !strings.Contains(msg1.text, "自动停滞提醒") {
		t.Fatalf("expected stagnation steer on stagnantIntent #%d, got ok=%v msg=%+v", stagnantIntent, ok1, msg1)
	}

	// 2. Sibling intent on same asset must have received the breakthrough broadcast.
	msg2, ok2 := e.drainSteer(siblingIntent)
	if !ok2 || !strings.Contains(msg2.text, "同资产新突破") {
		t.Fatalf("expected breakthrough broadcast steer on siblingIntent #%d, got ok=%v msg=%+v", siblingIntent, ok2, msg2)
	}
	_ = time.Now()
}

func TestTaskNotifyObserverIsEventDrivenAndZeroSafe(t *testing.T) {
	// Zero-value and nil safety.
	var nilTask *Task
	nilTask.NotifyObserver()
	zeroTask := &Task{}
	zeroTask.NotifyObserver()

	tk := &Task{
		ID:           "obs-wake",
		notify:       make(chan struct{}, 1),
		workerNotify: make(chan struct{}, 1),
		observerWake: make(chan struct{}, 1),
	}
	// Critical fact (credential) and human hint both wake observer immediately without blocking.
	tk.NotifyFact("credential", 1, 10, "found admin token", []int64{7})
	select {
	case <-tk.observerWake:
	default:
		t.Fatal("expected critical NotifyFact(credential) to wake observer immediately")
	}

	tk.NotifyHint([]string{"focus on /admin"})
	select {
	case <-tk.observerWake:
	default:
		t.Fatal("expected NotifyHint to wake observer immediately")
	}

	// Burst notifications must coalesce cleanly into the 1-slot buffer without blocking.
	for i := 0; i < 10; i++ {
		tk.NotifyDone(int64(i+1), "done")
	}
	select {
	case <-tk.observerWake:
	default:
		t.Fatal("expected NotifyDone to wake observer immediately")
	}
}
