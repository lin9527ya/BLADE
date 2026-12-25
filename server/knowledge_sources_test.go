package server

import (
	"context"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

type stubKnowledgeSource struct {
	name     string
	kind     KnowledgeEventKind
	cooldown time.Duration
	runs     int
	written  int
}

func (s *stubKnowledgeSource) Name() string                         { return s.name }
func (s *stubKnowledgeSource) Handles(kind KnowledgeEventKind) bool { return kind == s.kind }
func (s *stubKnowledgeSource) Cooldown() time.Duration              { return s.cooldown }
func (s *stubKnowledgeSource) Run(_ context.Context, _ KnowledgeSourceEnv) (KnowledgeSourceResult, error) {
	s.runs++
	return KnowledgeSourceResult{LeadsWritten: s.written}, nil
}

func TestKnowledgeSourceRunnerEnforcesEventRoutingAndCooldown(t *testing.T) {
	src := &stubKnowledgeSource{
		name:     "stub_cve",
		kind:     KSEventAssetsChanged,
		cooldown: time.Minute,
		written:  2,
	}
	runner := &KnowledgeSourceRunner{
		sources:  []KnowledgeSource{src},
		lastRuns: map[string]time.Time{},
	}
	env := KnowledgeSourceEnv{
		Task:   &Task{ID: "42"},
		TaskID: 42,
		Store:  &db.ExplorationStore{},
	}

	// Unhandled event kind must not invoke source.
	if got := runner.Dispatch(context.Background(), KSEventTrafficWindow, env); got != 0 || src.runs != 0 {
		t.Fatalf("unhandled event should not run source: got=%d runs=%d", got, src.runs)
	}

	// First matching dispatch runs once.
	if got := runner.Dispatch(context.Background(), KSEventAssetsChanged, env); got != 2 || src.runs != 1 {
		t.Fatalf("first matching dispatch: got=%d runs=%d", got, src.runs)
	}

	// Immediate second dispatch inside cooldown must be skipped.
	if got := runner.Dispatch(context.Background(), KSEventAssetsChanged, env); got != 0 || src.runs != 1 {
		t.Fatalf("cooldown should gate immediate re-run: got=%d runs=%d", got, src.runs)
	}
}
