package agent

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/llmpool"
)

// fakeRT records the request it saw and returns a minimal 200 response.
type fakeRT struct{ seen *http.Request }

func (f *fakeRT) RoundTrip(req *http.Request) (*http.Response, error) {
	f.seen = req
	return &http.Response{
		StatusCode: 200,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("")),
	}, nil
}

func newReq(ctx context.Context) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://api.example.com/v1/messages", strings.NewReader("{}"))
	return req
}

func TestSessionHeaderInjectedFromContext(t *testing.T) {
	base := &fakeRT{}
	rt := quotaAwareTransport{base: base, sessionHeaderKey: "x-session-id"}
	ctx := transcript.WithSessionID(context.Background(), "conv-42")
	if _, err := rt.RoundTrip(newReq(ctx)); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if got := base.seen.Header.Get("x-session-id"); got != "conv-42" {
		t.Fatalf("x-session-id = %q, want conv-42", got)
	}
}

func TestSessionHeaderSkippedWhenKeyEmpty(t *testing.T) {
	base := &fakeRT{}
	rt := quotaAwareTransport{base: base} // no key configured
	ctx := transcript.WithSessionID(context.Background(), "conv-42")
	if _, err := rt.RoundTrip(newReq(ctx)); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	// The header name is whatever the user would have set; with no key, nothing
	// session-related is added. Assert the common key stays absent.
	if got := base.seen.Header.Get("x-session-id"); got != "" {
		t.Fatalf("unexpected session header %q with empty key", got)
	}
}

func TestSessionHeaderFallbackWhenNoSessionID(t *testing.T) {
	base := &fakeRT{}
	rt := quotaAwareTransport{base: base, sessionHeaderKey: "x-session-id"}
	// Context carries no session id (one-shot / transcript persistence off):
	// providers such as OpenCode still require the configured session header.
	if _, err := rt.RoundTrip(newReq(context.Background())); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	got := base.seen.Header.Get("x-session-id")
	if !strings.HasPrefix(got, "oneshot-") || len(got) <= len("oneshot-") {
		t.Fatalf("x-session-id = %q, want generated oneshot-* fallback", got)
	}
}

func TestSessionHeaderPrefersCacheAffinity(t *testing.T) {
	base := &fakeRT{}
	rt := quotaAwareTransport{base: base, sessionHeaderKey: "x-opencode-session"}
	ctx := transcript.WithSessionID(context.Background(), "exp7-worker-i99")
	ctx = llmpool.WithCacheAffinity(ctx, "exp7-worker-slot2")
	if _, err := rt.RoundTrip(newReq(ctx)); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if got := base.seen.Header.Get("x-opencode-session"); got != "exp7-worker-slot2" {
		t.Fatalf("cache-affinity session header = %q, want exp7-worker-slot2", got)
	}
}

func TestWorkerCacheAffinityStableAcrossIntents(t *testing.T) {
	// Legacy fixed slots remain slot-scoped.
	if got := workerCacheAffinity(7, 2); got != "exp7-worker-slot2" {
		t.Fatalf("slot affinity = %q", got)
	}
	if got := workerCacheAffinity(7, 3); got != "exp7-worker-slot3" {
		t.Fatalf("different slot affinity = %q", got)
	}
	// Default per-intent workers share one task-scoped affinity bucket.
	if got := workerCacheAffinity(7, 0); got != "exp7-worker" {
		t.Fatalf("per-intent task affinity = %q", got)
	}
	if got := workerCacheAffinity(8, 0); got != "exp8-worker" {
		t.Fatalf("different task affinity = %q", got)
	}
}

func TestPlannerAndMainCacheAffinityStableAcrossContextSegResets(t *testing.T) {
	if got := PlannerPromptCacheKey(12); got != "exp12-planner" {
		t.Fatalf("PlannerPromptCacheKey = %q, want exp12-planner", got)
	}
	if got := MainPromptCacheKey(12); got != "exp12-main" {
		t.Fatalf("MainPromptCacheKey = %q, want exp12-main", got)
	}
	if PlannerSessionID(12, 1) == PlannerPromptCacheKey(12) {
		t.Fatal("PlannerSessionID(seg=1) must stay distinct from constant PlannerPromptCacheKey")
	}
	if MainSessionID(12, 1) == MainPromptCacheKey(12) {
		t.Fatal("MainSessionID(seg=1) must stay distinct from constant MainPromptCacheKey")
	}

	// Gateway session header uses constant CacheAffinity even after contextSeg bumps to 1.
	base := &fakeRT{}
	rt := quotaAwareTransport{base: base, sessionHeaderKey: "x-opencode-session"}
	ctx := transcript.WithSessionID(context.Background(), PlannerSessionID(12, 1))
	ctx = llmpool.WithCacheAffinity(ctx, PlannerPromptCacheKey(12))
	if _, err := rt.RoundTrip(newReq(ctx)); err != nil {
		t.Fatalf("RoundTrip planner seg1: %v", err)
	}
	if got := base.seen.Header.Get("x-opencode-session"); got != "exp12-planner" {
		t.Fatalf("planner seg1 header = %q, want exp12-planner", got)
	}

	ctxMain := transcript.WithSessionID(context.Background(), MainSessionID(12, 2))
	ctxMain = llmpool.WithCacheAffinity(ctxMain, MainPromptCacheKey(12))
	if _, err := rt.RoundTrip(newReq(ctxMain)); err != nil {
		t.Fatalf("RoundTrip main seg2: %v", err)
	}
	if got := base.seen.Header.Get("x-opencode-session"); got != "exp12-main" {
		t.Fatalf("main seg2 header = %q, want exp12-main", got)
	}
}
