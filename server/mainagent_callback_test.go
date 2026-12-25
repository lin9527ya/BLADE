package server

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestFormatMainCallbackPromptAndBanner(t *testing.T) {
	digests := []*db.IntentCallbackDigest{
		{
			IntentID:        101,
			Summary:         "验证 /admin 越权",
			State:           "done",
			SemanticOutcome: "done",
			ResultStatus:    "completed",
			ResultSummary:   "发现未授权访问",
			OpenQuestions:   []string{"是否可写配置"},
			Yields: []db.IntentCallbackYield{
				{ID: 201, Kind: db.KindFinding, State: "confirmed", Summary: "后台未授权", Detail: "high authz"},
			},
			FinalWorkerText: "curl 返回 200 管理员列表",
		},
	}
	prompt := formatMainCallbackPrompt(digests)
	for _, want := range []string{
		"【Worker 探索结果自动回传】",
		"意图 #101（终态：done）",
		"验证 /admin 越权",
		"发现未授权访问",
		"finding #201",
		"curl 返回 200 管理员列表",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("callback prompt missing %q:\n%s", want, prompt)
		}
	}
	if got := formatQueuedMainSteerContinuation([]string{prompt}); got != prompt {
		t.Fatalf("queued continuation must preserve worker callback prefix verbatim")
	}
	if banner := formatMainCallbackBanner(digests, false); !strings.Contains(banner, "#101(done)") || !strings.Contains(banner, "自动读取并汇总") {
		t.Fatalf("unexpected active banner: %q", banner)
	}
	if banner := formatMainCallbackBanner(digests, true); !strings.Contains(banner, "已达自动接力上限") {
		t.Fatalf("unexpected static-only banner: %q", banner)
	}
}

func TestMainCallbackBatchingBusySteerAndRelayCap(t *testing.T) {
	// Test pure state-machine behavior without needing PG:
	// 1) Coalescing multiple intent completions within debounce window
	// 2) Deduplicating repeated events for the same intentID
	// 3) Clean cancellation on clearTaskMainCallbacks / clearSegMainCallbacksLocked
	s := &Server{
		ctx: context.Background(),
		chatRuns: chatState{
			busy:              map[string]bool{},
			cancel:            map[string]context.CancelCauseFunc{},
			done:              map[string]chan struct{}{},
			deletingSeg:       map[mainSegKey]bool{},
			meta:              map[string]chatRunMeta{},
			steer:             map[string][]string{},
			callbackDebounce:  40 * time.Millisecond,
			maxAutoRelayDepth: 3,
		},
	}

	task := &Task{ID: "77"}
	key := mainSegKey{taskID: "77", seg: 1}

	// Enqueue 3 events (two for the same intent 11 + one for intent 12) before debounce fires.
	s.onMainIntentSettled(task, 11, 1, "running")
	s.onMainIntentSettled(task, 11, 1, "done")
	s.onMainIntentSettled(task, 12, 1, "negative")

	s.chatRuns.mu.Lock()
	pending := append([]mainCallbackEvent(nil), s.chatRuns.callbackPending[key]...)
	s.chatRuns.mu.Unlock()
	if len(pending) != 2 || pending[0].IntentID != 11 || pending[0].State != "done" || pending[1].IntentID != 12 {
		t.Fatalf("expected 2 coalesced/deduped events, got %+v", pending)
	}

	// Clearing the task must stop pending timers and drop queued events cleanly.
	s.clearTaskMainCallbacks("77")
	s.chatRuns.mu.Lock()
	leftPending := len(s.chatRuns.callbackPending)
	leftTimers := len(s.chatRuns.callbackTimers)
	s.chatRuns.mu.Unlock()
	if leftPending != 0 || leftTimers != 0 {
		t.Fatalf("expected zero pending/timers after clearTaskMainCallbacks, got %d/%d", leftPending, leftTimers)
	}

	// Next pending seg selector skips deleting segments and picks lowest seg deterministically.
	s.chatRuns.mu.Lock()
	s.ensureChatMapsLocked()
	s.chatRuns.deletingSeg[mainSegKey{taskID: "88", seg: 0}] = true
	s.chatRuns.callbackPending[mainSegKey{taskID: "88", seg: 0}] = []mainCallbackEvent{{IntentID: 1, State: "done"}}
	s.chatRuns.callbackPending[mainSegKey{taskID: "88", seg: 2}] = []mainCallbackEvent{{IntentID: 2, State: "done"}}
	s.chatRuns.callbackPending[mainSegKey{taskID: "88", seg: 1}] = []mainCallbackEvent{{IntentID: 3, State: "done"}}
	seg, ok := s.nextPendingMainCallbackSegLocked("88")
	s.chatRuns.mu.Unlock()
	if !ok || seg != 1 {
		t.Fatalf("expected nextPendingMainCallbackSegLocked=1 (skipping deleting seg 0), got seg=%d ok=%v", seg, ok)
	}

	// Engine callback invokes asynchronously only when intent carries main_seg.
	var mu sync.Mutex
	var got []int64
	doneCh := make(chan struct{}, 1)
	eng := NewEngine(nil)
	eng.SetOnMainIntentSettled(func(_ *Task, intentID int64, mainSeg int, state string) {
		mu.Lock()
		got = append(got, intentID)
		mu.Unlock()
		if mainSeg == 2 && state == "done" {
			doneCh <- struct{}{}
		}
	})
	eng.notifyMainIntentSettled(task, &db.Node{ID: 50, Origin: "planner", Payload: []byte(`{"summary":"p"}`)}, "done")
	eng.notifyMainIntentSettled(task, &db.Node{ID: 51, Origin: "mainagent", Payload: []byte(`{"summary":"m","dispatched_by":"mainagent","main_seg":2}`)}, "done")
	select {
	case <-doneCh:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for async onMainIntentSettled callback")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != 51 {
		t.Fatalf("expected only mainagent intent #51 to trigger callback, got %v", got)
	}
}
