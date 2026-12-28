package server

import (
	"context"
	"strings"
	"testing"
)

func TestAdvisorySteerDoesNotBlockPreToolUseAndDrainsToTail(t *testing.T) {
	e := NewEngine(nil)
	const intentID int64 = 505
	e.workMu.Lock()
	e.work[intentID] = &workExecution{taskID: 1, cancel: func(error) {}, done: make(chan error)}
	e.workMu.Unlock()

	// 1. Queue a non-urgent automated advisory steer.
	sent, err := e.SteerWorkAdvisory(intentID, "observer_stagnation", "连续重复命令，建议尝试新角度")
	if err != nil || !sent {
		t.Fatalf("SteerWorkAdvisory: sent=%v err=%v", sent, err)
	}

	// PreToolUse (wired to drainBlockingSteer) MUST NOT block on advisory messages.
	hooks := steerHooks{
		drain: func() (steerMsg, bool) { return e.drainBlockingSteer(intentID) },
	}
	if blocked, msg, _ := hooks.PreToolUse(context.Background(), "Bash", []byte(`{"command":"id"}`)); blocked || msg != "" {
		t.Fatalf("PreToolUse must NOT abort tool call for SteerWorkAdvisory, got blocked=%v msg=%q", blocked, msg)
	}

	// Tail drainer DOES receive the advisory with non-authoritative framing (NOT Planner directive).
	advisories := e.drainAdvisorySteers(intentID)
	if len(advisories) != 1 {
		t.Fatalf("expected 1 advisory line, got %+v", advisories)
	}
	if !strings.Contains(advisories[0], "系统观测提示") || strings.Contains(advisories[0], "规划者实时纠偏") {
		t.Fatalf("unexpected advisory framing: %q", advisories[0])
	}
	if more := e.drainAdvisorySteers(intentID); len(more) != 0 {
		t.Fatalf("advisories should drain once, got extra: %+v", more)
	}

	// 2. Urgent Planner/Human steers MUST still block PreToolUse immediately.
	if err := e.SteerWork(intentID, "立刻切换至提权验证"); err != nil {
		t.Fatalf("SteerWork: %v", err)
	}
	blocked, msg, _ := hooks.PreToolUse(context.Background(), "Bash", []byte(`{"command":"id"}`))
	if !blocked || !strings.Contains(msg, "规划者实时纠偏") {
		t.Fatalf("explicit Planner SteerWork must block PreToolUse, got blocked=%v msg=%q", blocked, msg)
	}
}
