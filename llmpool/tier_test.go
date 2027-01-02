package llmpool

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/lin9527ya/Norma/llm"
)

type tierTestProvider struct {
	err error
	out string
}

func (p *tierTestProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.out)}}, "end_turn", llm.Usage{}, nil
}

func (p *tierTestProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, sr, u, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		emitCompleteAsStream(yield, msg, sr, u)
	}
}

func TestPool_TierGuardrailPreventsPlannerDowngrade(t *testing.T) {
	flagshipProv := &tierTestProvider{err: errors.New("429 rate limit exceeded")}
	fastProv := &tierTestProvider{out: "fast-reply"}

	reg := NewRegistry(nil, nil)
	flagship := &Member{ID: 1, Name: "opus", Model: "claude-opus", Rank: RankActive, Tier: TierFlagship, Prov: flagshipProv}
	fast := &Member{ID: 2, Name: "mini", Model: "gpt-4o-mini", Rank: 10, Tier: TierFast, Prov: fastProv}
	pool := New([]*Member{flagship, fast}, reg)

	// Trip flagship into cooling window.
	reg.Trip(flagship.ID, "429 rate limit exceeded", true)

	// Flagship caller (Planner) MUST NOT downgrade to fast; must receive ErrTierExhausted.
	ctxFlagship := WithMinTier(context.Background(), TierFlagship)
	_, _, _, err := pool.Complete(ctxFlagship, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("plan")}})
	if !errors.Is(err, ErrTierExhausted) {
		t.Fatalf("expected ErrTierExhausted when flagship is tripped, got %v", err)
	}

	// Fast caller still succeeds via fast member.
	ctxFast := WithMinTier(context.Background(), TierFast)
	msg, _, _, err := pool.Complete(ctxFast, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("fast")}})
	if err != nil || msg.Text() != "fast-reply" {
		t.Fatalf("expected fast caller to succeed, got msg=%q err=%v", msg.Text(), err)
	}
}
