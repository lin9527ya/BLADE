package llmpool

import (
	"context"
	"testing"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
)

func TestSessionKeyPrefersCacheAffinity(t *testing.T) {
	base := transcript.WithSessionID(context.Background(), "exp7-worker-i99")
	ctx := WithCacheAffinity(base, "exp7-worker-slot2")
	req := llm.CompletionRequest{PromptCacheKey: "exp7-worker"}
	if got := sessionKey(ctx, req); got != "exp7-worker-slot2" {
		t.Fatalf("sessionKey with affinity = %q, want exp7-worker-slot2", got)
	}
	if got := sessionKey(base, req); got != "exp7-worker-i99" {
		t.Fatalf("sessionKey without affinity = %q, want transcript session", got)
	}
	if got := sessionKey(context.Background(), req); got != "exp7-worker" {
		t.Fatalf("sessionKey fallback = %q, want PromptCacheKey", got)
	}
}
