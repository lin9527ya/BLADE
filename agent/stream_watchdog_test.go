package agent

import (
	"context"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
)

type blockingStreamProvider struct {
	interval time.Duration
	events   int
}

func (p *blockingStreamProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for i := 0; i < p.events; i++ {
			select {
			case <-ctx.Done():
				yield(llm.StreamEvent{}, ctx.Err())
				return
			case <-time.After(p.interval):
			}
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "x"}, nil) {
				return
			}
		}
		// Simulate a gateway that keeps the connection open but stops sending.
		<-ctx.Done()
		yield(llm.StreamEvent{}, ctx.Err())
	}
}

func (p *blockingStreamProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "ok", llm.Usage{}, nil
}

func TestStreamIdleWatchdogCancelsStalledStream(t *testing.T) {
	t.Setenv("BLADE_STREAM_IDLE_TIMEOUT", "")
	p := WithStreamIdleWatchdog(&blockingStreamProvider{events: 1}, 40*time.Millisecond)
	start := time.Now()
	var sawErr error
	for _, err := range p.Stream(context.Background(), llm.CompletionRequest{}) {
		if err != nil {
			sawErr = err
		}
	}
	if sawErr == nil || !strings.Contains(sawErr.Error(), "流空闲") {
		t.Fatalf("expected idle timeout error, got %v", sawErr)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("watchdog took too long: %s", elapsed)
	}
}

func TestStreamIdleWatchdogAllowsSteadyEvents(t *testing.T) {
	t.Setenv("BLADE_STREAM_IDLE_TIMEOUT", "")
	p := WithStreamIdleWatchdog(&blockingStreamProvider{interval: 10 * time.Millisecond, events: 5}, 60*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var got int
	for _, err := range p.Stream(ctx, llm.CompletionRequest{}) {
		if err != nil {
			break
		}
		got++
	}
	if got != 5 {
		t.Fatalf("got %d events, want 5", got)
	}
}

func TestStreamIdleWatchdogCanBeDisabled(t *testing.T) {
	t.Setenv("BLADE_STREAM_IDLE_TIMEOUT", "0")
	inner := &blockingStreamProvider{events: 1}
	p := WithStreamIdleWatchdog(inner, time.Millisecond)
	if p != inner {
		t.Fatal("timeout 0 should return the provider unchanged")
	}
}
