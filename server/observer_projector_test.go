package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/agent"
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

	// Add an out-of-band / operator credential anchored to the same asset (ProducerID=0).
	// Worker-produced credentials (ProducerID>0) are already broadcast in real time
	// by BroadcastPeerTechnique and intentionally skipped by Pass 2 to avoid duplicates.
	credID, err := task.Store.AddLinkedNode(db.KindCredential, map[string]any{
		"summary":  "admin cookie obtained",
		"username": "admin",
	}, 8, db.StateLootActive, "operator", []int64{assetID}, 0, db.RelYields)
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
	for i := 0; i < 5; i++ {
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
	if !ok1 || !strings.Contains(msg1.text, "重复循环提示") {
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

func TestTaskNotifyMidRunCheckQueuesEventAndWakesPlanner(t *testing.T) {
	var nilTask *Task
	nilTask.NotifyMidRunCheck(1, 14, "ignored")

	tk := &Task{
		ID:     "midrun-wake",
		notify: make(chan struct{}, 1),
	}
	tk.NotifyMidRunCheck(0, 14, "invalid intent")
	tk.NotifyMidRunCheck(10, 0, "invalid count")
	select {
	case <-tk.notify:
		t.Fatal("invalid NotifyMidRunCheck arguments must not wake planner")
	default:
	}

	tk.NotifyMidRunCheck(42, 14, "verify OAuth redirect flow")
	select {
	case <-tk.notify:
	default:
		t.Fatal("expected NotifyMidRunCheck to wake planner immediately")
	}
	evs := tk.drainTriggers()
	if len(evs) != 1 {
		t.Fatalf("expected 1 queued trigger, got %+v", evs)
	}
	if evs[0].Kind != "midrun_check" || evs[0].IntentID != 42 || evs[0].Count != 14 || evs[0].Summary != "verify OAuth redirect flow" {
		t.Fatalf("unexpected trigger payload: %+v", evs[0])
	}
}

func TestShouldEmitMidRunCheckThresholdsAndExemptions(t *testing.T) {
	now := time.Now()
	minRun := observerMidRunMinRuntime
	cooldown := observerMidRunTaskCooldown

	if shouldEmitMidRunCheck(200, 0, nil, now, minRun, cooldown, time.Time{}) {
		t.Fatal("nil entry must not trigger")
	}
	// Newly started intent (<4m runtime) must NOT trigger even at >=40 calls.
	fresh := &observerIntentState{firstSeenAt: now.Add(-2 * time.Minute)}
	if shouldEmitMidRunCheck(60, 0, fresh, now, minRun, cooldown, time.Time{}) {
		t.Fatal("intent running <4m must not trigger mid-run check-in")
	}

	st := &observerIntentState{firstSeenAt: now.Add(-10 * time.Minute)}
	// Below 40 calls -> false.
	if shouldEmitMidRunCheck(39, 0, st, now, minRun, cooldown, time.Time{}) {
		t.Fatal("39 calls must not trigger first check-in")
	}
	// Productive worker (yields > 0) -> always exempt.
	if shouldEmitMidRunCheck(80, 1, st, now, minRun, cooldown, time.Time{}) {
		t.Fatal("yields > 0 must always exempt intent from mid-run zero-yield check-in")
	}
	// Task-wide cooldown (<4m since last check-in wake on another worker) -> suppressed.
	if shouldEmitMidRunCheck(40, 0, st, now, minRun, cooldown, now.Add(-2*time.Minute)) {
		t.Fatal("task-wide cooldown must suppress back-to-back check-in wakes")
	}
	// First check-in at 40 after >=4m runtime and outside cooldown.
	if !shouldEmitMidRunCheck(40, 0, st, now, minRun, cooldown, now.Add(-5*time.Minute)) {
		t.Fatal("40 zero-yield calls after >=4m runtime must trigger check-in #1")
	}
	st.midRunCheckCount = 1
	st.lastMidRunCheckCalls = 40
	// 41..79 must not trigger #2.
	if shouldEmitMidRunCheck(79, 0, st, now, minRun, cooldown, time.Time{}) {
		t.Fatal("79 calls must not trigger check-in #2")
	}
	// Second check-in at 80.
	if !shouldEmitMidRunCheck(80, 0, st, now, minRun, cooldown, time.Time{}) {
		t.Fatal("80 zero-yield calls must trigger check-in #2")
	}
	st.midRunCheckCount = 2
	st.lastMidRunCheckCalls = 80
	// Cap at 2: 120+ must never trigger #3.
	if shouldEmitMidRunCheck(140, 0, st, now, minRun, cooldown, time.Time{}) {
		t.Fatal("must cap at 2 advisories per zero-yield intent")
	}
	// Catch-up jump safety: if first check fired at 50, #2 waits until 90.
	jump := &observerIntentState{firstSeenAt: now.Add(-10 * time.Minute), midRunCheckCount: 1, lastMidRunCheckCalls: 50}
	if shouldEmitMidRunCheck(89, 0, jump, now, minRun, cooldown, time.Time{}) {
		t.Fatal("catch-up spacing must require at least 40 new calls before #2")
	}
	if !shouldEmitMidRunCheck(90, 0, jump, now, minRun, cooldown, time.Time{}) {
		t.Fatal("catch-up spacing must allow #2 after 40 new calls")
	}
}

func TestObserverMidRunCheckInAdvisesPlannerWithoutInterruptingWorker(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()

	e := NewEngine(m)
	task, err := m.CreateTask("MidRun check test", "verify 0-token mid-run check-in", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
	}()

	assetID, err := m.Assets().UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://midrun.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM assets WHERE id=$1`, assetID) })

	// 1. Long-running zero-yield worker with 14 distinct tool_result calls (not repeating).
	driftIntent, err := task.Store.AddIntentGraph(map[string]any{
		"summary":   "zero-yield deep probe",
		"asset_ids": []int64{assetID},
	}, 7, []int64{assetID}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	// 2. Productive worker with yields > 0 (must be exempted even at 20 tool calls).
	productiveIntent, err := task.Store.AddIntentGraph(map[string]any{
		"summary":   "productive deep probe",
		"asset_ids": []int64{assetID},
	}, 7, []int64{assetID}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	// 3. Active background scan worker (must be exempted even at 20 tool calls & 0 yields).
	activeScanIntent, err := task.Store.AddIntentGraph(map[string]any{
		"summary":   "active background scan",
		"asset_ids": []int64{assetID},
	}, 7, []int64{assetID}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}

	tid := parseIntDefault(task.ID)
	for _, iid := range []int64{driftIntent, productiveIntent, activeScanIntent} {
		_ = task.Store.SetNodeState(iid, "running")
		e.workMu.Lock()
		e.work[iid] = &workExecution{taskID: tid, cancel: func(error) {}, done: make(chan error)}
		e.workMu.Unlock()
	}

	// Give productiveIntent 1 yielded fact and activeScanIntent 1 running tool_execution.
	if _, err := task.Store.AddFactGraph(map[string]any{
		"summary": "confirmed GraphQL introspection enabled",
	}, "worker", []int64{assetID}, productiveIntent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`INSERT INTO tool_executions(task_id, intent_id, worker, tool, command, status)
VALUES ($1,$2,'work#3','run_execution','ffuf -u https://midrun.example.test/FUZZ','running')`,
		task.ID, activeScanIntent); err != nil {
		t.Fatal(err)
	}

	appendResults := func(iid int64, worker string, start, count int) {
		for i := 0; i < count; i++ {
			if _, err := task.Store.AppendActivity(db.Activity{
				NodeID:  &iid,
				Worker:  worker,
				Kind:    "tool_result",
				Tool:    "Bash",
				Summary: fmt.Sprintf("distinct probe output #%d", start+i),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Seed 40 results on driftIntent, 50 on productiveIntent, 50 on activeScanIntent.
	appendResults(driftIntent, "work#1", 1, 40)
	appendResults(productiveIntent, "work#2", 1, 50)
	appendResults(activeScanIntent, "work#3", 1, 50)

	// Add an active human hint to ensure RetireMidRunHintsForIntent never touches human hints.
	humanHintID, _, err := task.Store.AddSystemHint(db.SystemHintSpec{
		Source:          db.HintSourceHuman,
		Text:            "keep human directive active",
		TargetIntentIDs: []int64{driftIntent},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Drain any prior triggers before ticking observer.
	_ = task.drainTriggers()

	st := newObserverTaskState()
	st.breakthroughInit = true
	st.midRunMinRuntime = 0
	st.midRunTaskCooldown = 0
	// ObserverBatch processes 50 activity rows per tick; drain enough ticks to
	// cover all 170 initial rows across driftIntent, productiveIntent, and activeScanIntent.
	drainObserver := func() {
		for i := 0; i < 6; i++ {
			e.runObserverTick(context.Background(), task, st)
		}
	}
	drainObserver()

	// Guardrail: driftIntent must NOT be steered or interrupted directly.
	if msg, ok := e.drainSteer(driftIntent); ok {
		t.Fatalf("mid-run check must NEVER SteerWork the running worker, got %+v", msg)
	}

	// Exactly 1 midrun_check trigger for driftIntent (none for productive/activeScan).
	evs := task.drainTriggers()
	var midRunEvs []int64
	for _, ev := range evs {
		if ev.Kind == "midrun_check" {
			midRunEvs = append(midRunEvs, ev.IntentID)
		}
	}
	if len(midRunEvs) != 1 || midRunEvs[0] != driftIntent {
		t.Fatalf("expected exactly 1 midrun_check for driftIntent #%d, got %+v (all=%+v)", driftIntent, midRunEvs, evs)
	}

	// Calls 41..79 must NOT fire check #2 yet.
	appendResults(driftIntent, "work#1", 41, 39)
	drainObserver()
	for _, ev := range task.drainTriggers() {
		if ev.Kind == "midrun_check" {
			t.Fatalf("unexpected early second midrun_check at 79 calls: %+v", ev)
		}
	}

	// Call 80 triggers check #2 (still without SteerWork).
	appendResults(driftIntent, "work#1", 80, 1)
	drainObserver()
	if msg, ok := e.drainSteer(driftIntent); ok {
		t.Fatalf("second mid-run check must NEVER SteerWork the running worker, got %+v", msg)
	}
	secondCount := 0
	for _, ev := range task.drainTriggers() {
		if ev.Kind == "midrun_check" && ev.IntentID == driftIntent && ev.Count == 80 {
			secondCount++
		}
	}
	if secondCount != 1 {
		t.Fatalf("expected second midrun_check at 80 calls, got count=%d", secondCount)
	}

	// Call 120+ must NOT fire a 3rd check (hard cap = 2 per zero-yield intent).
	appendResults(driftIntent, "work#1", 81, 45)
	drainObserver()
	for _, ev := range task.drainTriggers() {
		if ev.Kind == "midrun_check" {
			t.Fatalf("midrun_check must cap at 2 advisories per intent, got extra: %+v", ev)
		}
	}

	// Retiring midrun_check hints for driftIntent marks both midrun hints consumed while preserving human hint.
	retired, err := task.Store.RetireMidRunHintsForIntent(driftIntent)
	if err != nil || retired != 2 {
		t.Fatalf("expected 2 retired midrun_check hints for driftIntent, got retired=%d err=%v", retired, err)
	}
	hNode, err := task.Store.GetNode(humanHintID)
	if err != nil || hNode == nil || hNode.State != "active" {
		t.Fatalf("human hint must remain active after retiring midrun hints, got %+v err=%v", hNode, err)
	}
}

func TestCrossLoopAdvisorySteerArbitration(t *testing.T) {
	e := NewEngine(nil)
	const intentA int64 = 101
	const intentB int64 = 102
	e.workMu.Lock()
	e.work[intentA] = &workExecution{taskID: 1, cancel: func(error) {}, done: make(chan error)}
	e.work[intentB] = &workExecution{taskID: 1, cancel: func(error) {}, done: make(chan error)}
	e.workMu.Unlock()

	// 1. First advisory steer on intentA succeeds.
	sent, err := e.SteerWorkAdvisory(intentA, "observer_stagnation", "stagnation reminder #1")
	if err != nil || !sent {
		t.Fatalf("expected first advisory steer to send, got sent=%v err=%v", sent, err)
	}

	// 2. Immediate advisory steer from a different automatic loop on the same intent is throttled.
	beforeThrottled := advisorySteerThrottledTotal.Load()
	sent, err = e.SteerWorkAdvisory(intentA, "observer_breakthrough", "breakthrough broadcast")
	if err != nil || sent {
		t.Fatalf("expected second cross-loop advisory steer within cooldown to be throttled, got sent=%v err=%v", sent, err)
	}
	if advisorySteerThrottledTotal.Load() <= beforeThrottled {
		t.Fatal("expected advisorySteerThrottledTotal counter to increment")
	}

	// 3. Another running intent has an independent cooldown and receives its advisory steer.
	sent, err = e.SteerWorkAdvisory(intentB, "hint:escalation", "escalation advisory for intentB")
	if err != nil || !sent {
		t.Fatalf("expected independent intentB advisory steer to send, got sent=%v err=%v", sent, err)
	}

	// 4. Urgent steers (Planner/hostile/TMS SteerWork & operator SteerWorkHuman) bypass the advisory cooldown.
	if err := e.SteerWork(intentA, "urgent hostile canary alert"); err != nil {
		t.Fatalf("urgent SteerWork must bypass advisory cooldown: %v", err)
	}
	if err := e.SteerWorkHuman(intentA, "operator immediate instruction"); err != nil {
		t.Fatalf("urgent SteerWorkHuman must bypass advisory cooldown: %v", err)
	}

	// Verify exact FIFO delivery order on intentA: advisory #1 -> urgent planner -> urgent human (throttled #2 absent).
	m1, ok1 := e.drainSteer(intentA)
	m2, ok2 := e.drainSteer(intentA)
	m3, ok3 := e.drainSteer(intentA)
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("expected 3 delivered messages on intentA, got ok=(%v,%v,%v)", ok1, ok2, ok3)
	}
	if m1.text != "stagnation reminder #1" || m2.text != "urgent hostile canary alert" || m3.text != "operator immediate instruction" || m3.from != steerFromHuman {
		t.Fatalf("unexpected FIFO steer messages: m1=%+v m2=%+v m3=%+v", m1, m2, m3)
	}
	if extra, ok := e.drainSteer(intentA); ok {
		t.Fatalf("expected no extra throttled message on intentA, got %+v", extra)
	}

	// 5. After cooldown expires, advisory steers resume cleanly.
	e.advisorySteerCooldown = 15 * time.Millisecond
	time.Sleep(25 * time.Millisecond)
	sent, err = e.SteerWorkAdvisory(intentA, "observer_breakthrough", "breakthrough after cooldown")
	if err != nil || !sent {
		t.Fatalf("expected advisory steer to succeed after cooldown, got sent=%v err=%v", sent, err)
	}
}

func TestObserverStagnationHardSafetyValveTriggersOnlyOnExtremeDeadLoop(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()

	e := NewEngine(m)
	e.advisorySteerCooldown = time.Nanosecond
	task, err := m.CreateTask("Observer hard safety valve", "verify extreme dead-loop safety valve", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
	}()

	intentID, err := task.Store.AddIntentGraph(map[string]any{
		"summary": "runaway identical loop probe",
	}, 6, nil, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(intentID, "running"); err != nil {
		t.Fatal(err)
	}

	var cancelCause error
	tid := parseIntDefault(task.ID)
	e.workMu.Lock()
	e.work[intentID] = &workExecution{
		taskID: tid,
		cancel: func(err error) { cancelCause = err },
		done:   make(chan error),
	}
	e.workMu.Unlock()

	const sameHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	insertSameExec := func(n int) {
		for i := 0; i < n; i++ {
			if _, err := m.pg.Exec(`INSERT INTO tool_executions(task_id, intent_id, worker, tool, command, status, output_sha256, output_bytes)
VALUES ($1,$2,'work#1','run_execution','curl https://loop.example.test/same','completed',$3,64)`,
				task.ID, intentID, sameHash); err != nil {
				t.Fatal(err)
			}
		}
	}

	st := newObserverTaskState()
	st.steerCooldown = 0

	// Stage 1: Reach Dead-End threshold (3 steers, 8 identical runs) with stagnation_auto_conclude=false.
	// Must write Dead-End and MUST NOT cancel the worker yet.
	insertSameExec(6)
	e.inspectRunningIntentLoop(task, intentID, st)
	insertSameExec(1) // 7
	e.inspectRunningIntentLoop(task, intentID, st)
	insertSameExec(1) // 8 -> steerCount=3, deadEndWritten=true
	e.inspectRunningIntentLoop(task, intentID, st)
	if cancelCause != nil {
		t.Fatalf("normal Dead-End (8 identical runs) with stagnation_auto_conclude=false must NOT cancel worker, got %v", cancelCause)
	}
	if entry := st.intents[intentID]; entry == nil || !entry.deadEndWritten || entry.steerCount != 3 {
		t.Fatalf("expected Dead-End written at steerCount=3, got %+v", entry)
	}

	// Stage 2: Ignore advisories and keep repeating exact same command/output up to 12 (>=12 output safety valve).
	// Must trigger stagnation_hard_safety_valve even though stagnation_auto_conclude=false.
	beforeHard := observerStagnationHardSafetyTotal.Load()
	insertSameExec(4) // total 12 identical runs/outputs -> steerCount=4, MaxSameOutput=12
	e.inspectRunningIntentLoop(task, intentID, st)
	ac, ok := cancelCause.(*agent.AbortCause)
	if !ok || ac.Code != "stagnation_hard_safety_valve" {
		t.Fatalf("expected stagnation_hard_safety_valve AbortCause at 12 identical outputs, got %#v", cancelCause)
	}
	if observerStagnationHardSafetyTotal.Load() != beforeHard+1 {
		t.Fatalf("expected observerStagnationHardSafetyTotal +1, got before=%d after=%d",
			beforeHard, observerStagnationHardSafetyTotal.Load())
	}
}
