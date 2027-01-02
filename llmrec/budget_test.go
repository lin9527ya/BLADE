package llmrec

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestBudgetContextAndSessionParsing(t *testing.T) {
	ctx := WithBranchRootID(WithIntentID(context.Background(), 42), 10)
	if got := IntentIDFrom(ctx); got != 42 {
		t.Fatalf("IntentIDFrom=%d want 42", got)
	}
	if got := BranchRootIDFrom(ctx); got != 10 {
		t.Fatalf("BranchRootIDFrom=%d want 10", got)
	}
	if got := parseIntentFromSession("exp5-worker-i123"); got != 123 {
		t.Fatalf("parseIntentFromSession simple=%d want 123", got)
	}
	if got := parseIntentFromSession("exp5-worker-i456-g2"); got != 456 {
		t.Fatalf("parseIntentFromSession with gen=%d want 456", got)
	}
	if got := parseIntentFromSession("exp5-planner"); got != 0 {
		t.Fatalf("parseIntentFromSession planner=%d want 0", got)
	}
}

func TestBudgetGuard_AutonomousAndHardCaps(t *testing.T) {
	g := &BudgetGuard{}
	var taskCancelled, workerCancelled atomic.Int32

	// Autonomous mode (all caps = 0): never cancels.
	ctxAuto := WithBudgetHook(context.Background(), BudgetHook{
		CancelTask:   func(string) { taskCancelled.Add(1) },
		CancelWorker: func(string) { workerCancelled.Add(1) },
	})
	g.Record(ctxAuto, "t1", 100, 10, 500_000)
	if taskCancelled.Load() != 0 || workerCancelled.Load() != 0 {
		t.Fatalf("autonomous mode must not cancel")
	}

	// Branch hard cap triggers CancelWorker immediately at threshold.
	ctxBranch := WithBudgetHook(context.Background(), BudgetHook{
		BranchTokenCap: 1000,
		CancelWorker:   func(string) { workerCancelled.Add(1) },
	})
	g.Record(ctxBranch, "t2", 200, 20, 600)
	if workerCancelled.Load() != 0 {
		t.Fatalf("should not cancel below cap")
	}
	g.Record(ctxBranch, "t2", 201, 20, 400)
	if workerCancelled.Load() != 1 {
		t.Fatalf("expected branch cap cancellation, got %d", workerCancelled.Load())
	}

	// Task hard cap triggers CancelTask.
	ctxTask := WithBudgetHook(context.Background(), BudgetHook{
		TaskTokenCap: 500,
		CancelTask:   func(string) { taskCancelled.Add(1) },
	})
	g.SeedTaskTotal("t3", 300)
	g.Record(ctxTask, "t3", 300, 30, 250)
	if taskCancelled.Load() != 1 {
		t.Fatalf("expected task cap cancellation, got %d", taskCancelled.Load())
	}

	g.ForgetTask("t2")
	g.ForgetTask("t3")
}
