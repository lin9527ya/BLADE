package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/db"
)

func TestPlannerLoopEventDrivenOnlySkipsBareNotifyAndHeartbeats(t *testing.T) {
	var calls atomic.Int32
	called := make(chan struct{}, 8)
	prov := &plannerChatTestProvider{
		complete: func(_ context.Context, _ int, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			calls.Add(1)
			select {
			case called <- struct{}{}:
			default:
			}
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("评估完毕")}}, "end_turn", llm.Usage{}, nil
		},
	}
	s, task, _, cancel := setupPlannerChatServer(t, prov, 2, true)
	s.engine.debounce = 20 * time.Millisecond
	s.engine.started.Store(task.ID, true)

	// Seed one running intent so queue is healthy (!shouldKickPlanner).
	intentID, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "执行扫描中"}, 5, "open", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := task.Store.ClaimIntent(intentID, "worker#1", db.IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("ClaimIntent(%d) = %v, %v", intentID, ok, err)
	}

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		s.engine.plannerLoop(s.ctx, task)
	}()
	defer func() {
		cancel()
		<-loopDone
	}()

	// Bare Notify() with zero worker writebacks and active running intent must NOT increment rounds or invoke LLM.
	task.Notify()
	s.engine.Resume(task)
	time.Sleep(120 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 LLM calls without writeback events, got %d", got)
	}
	acts, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{Worker: "planner"}, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if a.Kind == "round" {
			t.Fatalf("unexpected round marker incremented without writebacks: %+v", a)
		}
	}

	// Real worker settlement event wakes Planner cleanly once.
	if err := task.Store.SetIntentState(intentID, "done"); err != nil {
		t.Fatal(err)
	}
	task.NotifyDone(intentID, "done")
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("worker settlement event failed to wake planner")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 LLM call after worker writeback event, got %d", got)
	}
}
