package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// Bug 1: when all worker slots are occupied before settlement, a "done" event must
// evaluate post-settlement concurrency so the newly freed slot wakes immediately.
func TestDoneAtFullConcurrencyWakesOnFreedSlotAndPendingTriggers(t *testing.T) {
	tk := &Task{ID: "9101", notify: make(chan struct{}, 1)}
	defer tk.StopTimers()

	// All 5 slots full with 0 claimable: post-settlement load is 4 < 5 -> immediate wake.
	tk.UpdateRuntimeLoad(5, 0, 5)
	tk.NotifyDone(101, "done")
	select {
	case <-tk.notify:
	default:
		t.Fatal("done event freeing last slot at full concurrency must wake immediately")
	}

	// Reset cooldown and verify busy pipeline with backlog >= 5 still throttles.
	tk.trigMu.Lock()
	tk.midPriorityCooldownUntil = time.Now().Add(-time.Second)
	tk.trigMu.Unlock()

	tk.UpdateRuntimeLoad(5, 3, 5) // postRunning=4, 4+3=7 >= 5 -> pipelineBusy=true
	tk.NotifyDone(102, "done")
	select {
	case <-tk.notify:
		t.Fatal("done event with full backlog should remain throttled")
	default:
	}
	if !tk.HasPendingTriggers() {
		t.Fatal("suppressed done trigger must make HasPendingTriggers() return true")
	}

	// HasPendingTriggers must ignore pure mid-execution low-priority fact batches.
	tkFacts := &Task{ID: "9102", notify: make(chan struct{}, 1)}
	defer tkFacts.StopTimers()
	tkFacts.NotifyFact("fact", 1, 1, "routine intermediate fact", nil)
	if !tkFacts.HasPendingPlannerEvents() {
		t.Fatal("expected pending fact to report HasPendingPlannerEvents()=true")
	}
	if tkFacts.HasPendingTriggers() {
		t.Fatal("routine fact batch alone must not trigger HasPendingTriggers()")
	}
}

// Bug 2: detached intent completion flushes pending planner events when no other intent runs.
func TestDetachedIntentFlushesPendingPlannerEventsWhenIdle(t *testing.T) {
	m := openLifecycleTestManager(t)
	sCtx, sCancel := context.WithCancel(context.Background())
	t.Cleanup(sCancel)
	e := NewEngine(m)

	task, err := m.CreateTask(fmt.Sprintf("detached-flush-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	iid, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "paused"}, 5, "paused", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 1)
	worker := agent.NewWorker(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		select {
		case done <- struct{}{}:
		default:
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("finished")}}, "end_turn", llm.Usage{}, nil
	}}, "test", m.dir, nil, 10000, 1)
	worker.SetNonStreaming(func() bool { return true })
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, worker })

	// Simulate suppressed mid-priority state (e.g. stale busy hints / cooldown) so NotifyDone
	// alone will not wake planner; only runDetachedIntent's idle FlushPendingOnIdle will.
	task.UpdateRuntimeLoad(4, 3, 4)
	task.NotifyFact("fact", iid, 99, "routine observation before idle finish", nil)
	for len(task.notify) > 0 {
		<-task.notify
	}

	if err := e.runDetachedIntent(sCtx, task, iid, "paused", "req-flush", "continue", "continue"); err != nil {
		t.Fatalf("runDetachedIntent: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("detached worker did not finish in time")
	}

	select {
	case <-task.notify:
	case <-time.After(5 * time.Second):
		t.Fatal("detached intent idle settlement must wake planner")
	}
	task.trigMu.Lock()
	factCount := task.pendingFactCount
	task.trigMu.Unlock()
	if factCount != 0 {
		t.Fatalf("pendingFactCount = %d after detached idle flush, want 0", factCount)
	}
	evs := task.drainTriggers()
	sawFactsBatch := false
	for _, ev := range evs {
		if ev.Kind == "facts_batch" && ev.Count == 1 {
			sawFactsBatch = true
			break
		}
	}
	if !sawFactsBatch {
		t.Fatalf("flushed triggers should include buffered facts_batch: %+v", evs)
	}
}

// Bug 3: resuming/cancelling intents and quota-blocked recovery on LLM profile changes
// must notify workers immediately.
func TestControlIntentAndLLMProfileRecoveryNotifyWorkers(t *testing.T) {
	m := openLifecycleTestManager(t)
	sCtx, sCancel := context.WithCancel(context.Background())
	t.Cleanup(sCancel)
	e := NewEngine(m)

	p1, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:   fmt.Sprintf("ctrl-p1-%d", time.Now().UnixNano()),
		Format: "openai",
		Model:  "test-model",
		APIKey: "k1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteProfile(p1) })
	p2, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:   fmt.Sprintf("ctrl-p2-%d", time.Now().UnixNano()),
		Format: "openai",
		Model:  "test-model",
		APIKey: "k2",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteProfile(p2) })

	task, err := m.CreateTaskWithOptions(fmt.Sprintf("ctrl-wake-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{
		LLMProfileIDs: []int64{p1},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	s := &Server{
		ctx:       sCtx,
		m:         m,
		engine:    e,
		llm:       llmState{on: true, prov: &scriptedLLMProvider{}},
		providers: providerState{byProfile: map[int64]*provEntry{}},
	}
	drainWorkers := func() {
		for len(task.workerNotify) > 0 {
			<-task.workerNotify
		}
	}
	assertWorkerWoken := func(label string) {
		t.Helper()
		select {
		case <-task.workerNotify:
		default:
			t.Fatalf("%s did not wake workerNotify", label)
		}
	}

	pausedID, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "paused"}, 5, "paused", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	drainWorkers()
	if _, err := s.applyIntentControl(sCtx, task, pausedID, "resume", "resume now", ""); err != nil {
		t.Fatalf("resume: %v", err)
	}
	assertWorkerWoken("resume intent")

	drainWorkers()
	if _, err := s.applyIntentControl(sCtx, task, pausedID, "cancel", "cancel now", "soft"); err != nil {
		t.Fatalf("soft cancel: %v", err)
	}
	assertWorkerWoken("soft cancel intent")

	quotaBlocked, err := task.Store.AddIntent(map[string]any{"summary": "quota blocked"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetIntentBlockedReason(quotaBlocked, db.IntentBlockedLLMQuota); err != nil {
		t.Fatal(err)
	}
	drainWorkers()
	if reopened, err := m.ReplaceTaskLLMProfiles(task.ID, []int64{p2}, p2); err != nil || reopened != 1 {
		t.Fatalf("ReplaceTaskLLMProfiles reopened=%d err=%v, want 1", reopened, err)
	}
	assertWorkerWoken("ReplaceTaskLLMProfiles quota recovery")

	if err := task.Store.SetIntentBlockedReason(quotaBlocked, db.IntentBlockedLLMQuota); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.DeleteProfile(p2); err != nil {
		t.Fatal(err)
	}
	drainWorkers()
	s.restoreTasksAfterProfileDelete(m.pg)
	assertWorkerWoken("restoreTasksAfterProfileDelete quota recovery")
}

// Bug 5: abandoning the last open goal with no active intents settles the task to done
// cleanly without waiting for an extra trigger.
func TestSettleGoallessIfDrainedAfterLastGoalAbandoned(t *testing.T) {
	m := openLifecycleTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask(fmt.Sprintf("goalless-abandon-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	if _, err := task.Store.AddNode(db.KindGoal, map[string]any{"text": "impossible goal"}, 0, "abandoned", "planner", nil); err != nil {
		t.Fatal(err)
	}
	openIntent, err := task.Store.AddIntent(map[string]any{"summary": "still open"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	// Open intent remains -> must keep task non-terminal rather than prematurely settling.
	e.settleGoallessIfDrained(task)
	if st := m.TaskStatus(task.ID); st == "done" {
		t.Fatalf("status with active intent = %q, must not settle to done", st)
	}

	// Drain final intent and ensure settleGoallessIfDrained closes task to done.
	if err := task.Store.SetIntentState(openIntent, "done"); err != nil {
		t.Fatal(err)
	}
	task.NotifyDone(openIntent, "done")
	e.settleGoallessIfDrained(task)
	if st := m.TaskStatus(task.ID); st != "done" {
		t.Fatalf("status after draining intents = %q, want done", st)
	}
	if task.HasPendingPlannerEvents() {
		t.Fatal("settleGoallessIfDrained must drain buffered triggers")
	}
}
