package llmpool

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
)

// fakeProv is a scripted provider: script[i] is what the i-th call yields —
// some events, then optionally an error.
type fakeProv struct {
	name   string
	calls  int
	events [][]llm.StreamEvent // events emitted before the error, per call
	errs   []error             // error to end each call with (nil = clean finish)
}

// at returns script entry n, repeating the last one once the script runs out, so
// a provider defined as "always succeeds" / "always 402" keeps behaving that way
// across repeated calls.
func at[T any](s []T, n int) (T, bool) {
	var zero T
	if len(s) == 0 {
		return zero, false
	}
	if n >= len(s) {
		n = len(s) - 1
	}
	return s[n], true
}

func (f *fakeProv) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	n := f.calls
	f.calls++
	return func(yield func(llm.StreamEvent, error) bool) {
		if evs, ok := at(f.events, n); ok {
			for _, e := range evs {
				if !yield(e, nil) {
					return
				}
			}
		}
		err, _ := at(f.errs, n)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (f *fakeProv) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range f.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		acc.Add(ev)
	}
	return acc.Message(), acc.StopReason, acc.Usage, nil
}

// ok builds a provider that always succeeds with one text delta.
func okProv(name, text string) *fakeProv {
	return &fakeProv{name: name, events: [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: text}}}}
}

// failProv builds a provider that fails immediately (before any event) with status.
func failProv(name string, status int) *fakeProv {
	return &fakeProv{name: name, errs: []error{fmt.Errorf("anthropic: status %d: nope", status)}}
}

func member(id int64, name string, rank int, p llm.Provider) *Member {
	return &Member{ID: id, Name: name, Model: "m" + name, Rank: rank, Prov: p}
}

// drain consumes a stream, returning the concatenated text and terminal error.
func drain(seq iter.Seq2[llm.StreamEvent, error]) (string, error) {
	var sb strings.Builder
	for ev, err := range seq {
		if err != nil {
			return sb.String(), err
		}
		if ev.Type == llm.SETextDelta {
			sb.WriteString(ev.Text)
		}
	}
	return sb.String(), nil
}

func TestFailoverOnNoCredit(t *testing.T) {
	a, b := failProv("a", 402), okProv("b", "hello")
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil {
		t.Fatalf("expected failover to succeed, got %v", err)
	}
	if got != "hello" {
		t.Fatalf("text = %q, want %q", got, "hello")
	}
	if a.calls != 1 || b.calls != 1 {
		t.Fatalf("calls: a=%d b=%d, want 1/1", a.calls, b.calls)
	}
}

// A 402 is deterministic: one failure must open the breaker, so the NEXT request
// skips that profile entirely instead of paying for another round-trip.
func TestHardFailureTripsBreakerImmediately(t *testing.T) {
	a, b := failProv("a", 402), okProv("b", "x")
	reg := NewRegistry(nil, nil)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)

	_, _ = drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if !reg.IsOpen(1) {
		t.Fatal("402 should have tripped the breaker on the first failure")
	}
	_, _ = drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if a.calls != 1 {
		t.Fatalf("tripped profile was called again: calls=%d, want 1", a.calls)
	}
	if b.calls != 2 {
		t.Fatalf("fallback calls=%d, want 2", b.calls)
	}
}

// 429 is transient: the SDK already retried, but we shouldn't write a profile off
// until it fails repeatedly.
func TestSoftFailureNeedsRepeats(t *testing.T) {
	reg := NewRegistry(nil, nil)
	for i := 1; i < softTripAfter; i++ {
		if reg.Trip(1, "429", false) {
			t.Fatalf("tripped after %d transient failures, want %d", i, softTripAfter)
		}
	}
	if !reg.Trip(1, "429", false) {
		t.Fatalf("should trip on failure #%d", softTripAfter)
	}
	if !reg.IsOpen(1) {
		t.Fatal("breaker should be open")
	}
}

// A success must fully clear the counters, so an intermittent profile never
// accumulates its way to a trip.
func TestPassResetsCounters(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "429", false)
	reg.Trip(1, "429", false)
	reg.Pass(1)
	if got := reg.Get(1).Fails; got != 0 {
		t.Fatalf("fails=%d after Pass, want 0", got)
	}
	if reg.Trip(1, "429", false) {
		t.Fatal("tripped immediately after a success — counters were not reset")
	}
}

func TestBackoffLadderGrows(t *testing.T) {
	reg := NewRegistry(nil, nil)
	var prev time.Duration
	for i := range 4 {
		reg.Reset(1)
		st := State{Trips: i}
		reg.Restore(1, st)
		reg.Trip(1, "402", true)
		d := time.Until(reg.Get(1).OpenUntil)
		// Non-decreasing, with a second of slack: the ladder plateaus at its last
		// rung, and each Trip stamps its own time.Now().
		if i > 0 && d < prev-time.Second {
			t.Fatalf("trip #%d cools for %v, shorter than the previous %v", i+1, d, prev)
		}
		prev = d
	}
	if prev < 25*time.Minute {
		t.Fatalf("ladder tops out at %v, want ~30m", prev)
	}
}

// The safety rule: once output has reached the caller, a mid-stream failure must
// NOT be retried on another model — that would duplicate the assistant turn.
func TestNoFailoverAfterEmit(t *testing.T) {
	a := &fakeProv{
		name:   "a",
		events: [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: "partial"}}},
		errs:   []error{fmt.Errorf("anthropic: status 500: mid-stream drop")},
	}
	b := okProv("b", "full")
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err == nil {
		t.Fatal("mid-stream error should surface, not be swallowed by a failover")
	}
	if got != "partial" {
		t.Fatalf("text = %q, want the partial output %q", got, "partial")
	}
	if b.calls != 0 {
		t.Fatalf("fell over to the backup after emitting output (calls=%d) — would duplicate the turn", b.calls)
	}
}

// Cancelling a task must not burn a backup key, and must not be diagnosed as an
// LLM fault.
func TestNoFailoverOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := &fakeProv{name: "a", errs: []error{context.Canceled}}
	b := okProv("b", "x")
	reg := NewRegistry(nil, nil)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)

	_, err := drain(p.Stream(ctx, llm.CompletionRequest{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if b.calls != 0 {
		t.Fatalf("failed over on cancellation (backup calls=%d)", b.calls)
	}
	if reg.Get(1).Fails != 0 {
		t.Fatal("cancellation counted as a profile failure")
	}
}

func TestShouldFailoverByStatus(t *testing.T) {
	cases := []struct {
		status int
		want   bool
	}{
		{400, false}, // bad/over-long request fails identically everywhere
		{401, true}, {402, true}, {403, true}, {404, true},
		{408, true}, {429, true}, {500, true}, {503, true},
		{200, false},
	}
	for _, c := range cases {
		err := fmt.Errorf("openai: status %d: body", c.status)
		if got := shouldFailover(context.Background(), err); got != c.want {
			t.Errorf("status %d: shouldFailover=%v, want %v", c.status, got, c.want)
		}
	}
	// A transport error carries no status and must fail over.
	if !shouldFailover(context.Background(), errors.New("dial tcp: connection reset by peer")) {
		t.Error("network error should fail over")
	}
}

func TestHardVsSoftClassification(t *testing.T) {
	for _, s := range []int{401, 402, 403, 404} {
		if !isHardFailure(fmt.Errorf("status %d: x", s)) {
			t.Errorf("status %d should be a hard failure", s)
		}
	}
	for _, s := range []int{408, 429, 500, 502, 503} {
		if isHardFailure(fmt.Errorf("status %d: x", s)) {
			t.Errorf("status %d should be transient, not hard", s)
		}
	}
}

// A member whose context window can't hold the request is a guaranteed 400 —
// skip it rather than spend a round-trip proving it.
func TestSkipsMembersTooSmallForRequest(t *testing.T) {
	small, big := okProv("small", "s"), okProv("big", "b")
	ms := member(1, "small", 10, small)
	ms.WindowTokens = 1000
	mb := member(2, "big", 5, big)
	mb.WindowTokens = 1_000_000
	p := New([]*Member{ms, mb}, NewRegistry(nil, nil))

	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText(strings.Repeat("x", 100_000))}}
	got, err := drain(p.Stream(context.Background(), req))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "b" {
		t.Fatalf("text=%q, want the large-window member to serve it", got)
	}
	if small.calls != 0 {
		t.Fatalf("sent a request to a member that can't hold it (calls=%d)", small.calls)
	}
}

// Everything tripped: probing the head beats stalling the engine outright.
func TestAllTrippedStillProbesHead(t *testing.T) {
	a, b := okProv("a", "a"), okProv("b", "b")
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "402", true)
	reg.Trip(2, "402", true)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "a" || a.calls != 1 {
		t.Fatalf("text=%q a.calls=%d — want the head probed as a last resort", got, a.calls)
	}
}

func TestExhaustedChainReportsClearly(t *testing.T) {
	a, b := failProv("a", 402), failProv("b", 402)
	p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	_, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("err = %v, want it to wrap ErrExhausted", err)
	}
}

// Equal-rank members take turns leading, so duplicate keys share the load.
func TestEqualRankRotates(t *testing.T) {
	a, b := okProv("a", "a"), okProv("b", "b")
	head := member(1, "head", RankActive, failProv("head", 402))
	p := New([]*Member{head, member(2, "a", 5, a), member(3, "b", 5, b)}, NewRegistry(nil, nil))

	first := map[string]int{}
	for range 4 {
		txt, _ := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
		first[txt]++
	}
	if first["a"] == 0 || first["b"] == 0 {
		t.Fatalf("same-rank members did not rotate: %v", first)
	}
}

// The head keeps its own rank and never joins a rotation group.
func TestHeadAlwaysFirst(t *testing.T) {
	head := okProv("head", "H")
	p := New([]*Member{
		member(1, "head", RankActive, head),
		member(2, "a", 5, okProv("a", "a")),
		member(3, "b", 5, okProv("b", "b")),
	}, NewRegistry(nil, nil))
	for range 5 {
		if txt, _ := drain(p.Stream(context.Background(), llm.CompletionRequest{})); txt != "H" {
			t.Fatalf("head was not tried first, got %q", txt)
		}
	}
}

// A single-member chain must behave exactly like the bare provider.
func TestSingleMemberPassthrough(t *testing.T) {
	a := okProv("a", "solo")
	p := New([]*Member{member(1, "a", RankActive, a)}, NewRegistry(nil, nil))
	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "solo" {
		t.Fatalf("got %q / %v, want solo / nil", got, err)
	}
}

func TestNewEmptyChainIsNil(t *testing.T) {
	if New(nil, nil) != nil {
		t.Fatal("empty chain should yield a nil pool so callers use the bare provider")
	}
}

// An expired cooling-off window must not keep a profile out of the chain.
func TestExpiredWindowIsClosed(t *testing.T) {
	reg := NewRegistry(nil, nil)
	reg.Restore(1, State{Trips: 1, OpenUntil: time.Now().Add(-time.Second)})
	if reg.IsOpen(1) {
		t.Fatal("expired window should read as closed")
	}
}

func TestSessionStickyAffinityAndFailover(t *testing.T) {
	a, b := okProv("a", "a"), okProv("b", "b")
	p := New([]*Member{member(1, "a", 5, a), member(2, "b", 5, b)}, NewRegistry(nil, nil))

	ctx1 := transcript.WithSessionID(context.Background(), "worker-session-alpha")
	firstChoice, err := drain(p.Stream(ctx1, llm.CompletionRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for range 6 {
		got, err := drain(p.Stream(ctx1, llm.CompletionRequest{}))
		if err != nil || got != firstChoice {
			t.Fatalf("same session drifted across members: got=%q want=%q err=%v", got, firstChoice, err)
		}
	}

	// If the pinned member trips, failover selects the healthy sibling and updates sticky pin.
	flakyA := failProv("a", 429)
	p2 := New([]*Member{member(1, "a", 5, flakyA), member(2, "b", 5, b)}, NewRegistry(nil, nil))
	ctx2 := transcript.WithSessionID(context.Background(), "worker-session-beta")
	for range 3 {
		got, err := drain(p2.Stream(ctx2, llm.CompletionRequest{}))
		if err != nil || got != "b" {
			t.Fatalf("expected failover to sticky healthy b, got=%q err=%v", got, err)
		}
	}
}

func TestCJKTokenEstimationSkipsUndersizedWindow(t *testing.T) {
	cjk := strings.Repeat("中文", 5000) // 10,000 runes (30,000 bytes -> ~16,000 est tokens, old bytes/3.5 was 8,571)
	small, big := okProv("small", "s"), okProv("big", "b")
	ms := member(1, "small", 10, small)
	ms.WindowTokens = 12_000
	mb := member(2, "big", 5, big)
	mb.WindowTokens = 64_000
	p := New([]*Member{ms, mb}, NewRegistry(nil, nil))

	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText(cjk)}}
	got, err := drain(p.Stream(context.Background(), req))
	if err != nil || got != "b" {
		t.Fatalf("got=%q err=%v, want big window member b", got, err)
	}
	if small.calls != 0 {
		t.Fatalf("undersized window member was called %d times on CJK prompt", small.calls)
	}
}

func TestAllWindowsTooSmallDoesNotProbeHead(t *testing.T) {
	a := okProv("a", "should-not-run")
	ma := member(1, "a", 10, a)
	ma.WindowTokens = 100
	p := New([]*Member{ma}, NewRegistry(nil, nil))

	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText(strings.Repeat("x", 5000))}}
	_, err := drain(p.Stream(context.Background(), req))
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("err=%v, want ErrExhausted", err)
	}
	if a.calls != 0 {
		t.Fatalf("over-window request must not probe small head (calls=%d)", a.calls)
	}
}

func TestSameFormatPreferredBeforeCrossFormatFallback(t *testing.T) {
	head := member(1, "head", RankActive, failProv("head", 429))
	head.Format = "anthropic"
	cross := member(2, "openai-hi", 90, okProv("openai-hi", "openai"))
	cross.Format = "openai"
	same := member(3, "anth-lo", 50, okProv("anth-lo", "anth"))
	same.Format = "anthropic"

	p := New([]*Member{head, cross, same}, NewRegistry(nil, nil))
	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "anth" {
		t.Fatalf("got=%q err=%v, want same-format backup 'anth' to win to preserve prompt cache", got, err)
	}
}

func TestPayload413FailsOverToLargerWindowWithoutTrippingBreaker(t *testing.T) {
	m1 := member(1, "small-128k", 10, failProv("small-128k", 413))
	m1.WindowTokens = 128_000
	m2 := member(2, "equal-64k", 8, okProv("equal-64k", "wrong"))
	m2.WindowTokens = 64_000
	m3 := member(3, "big-200k", 5, okProv("big-200k", "ok-200k"))
	m3.WindowTokens = 200_000
	reg := NewRegistry(nil, nil)
	p := New([]*Member{m1, m2, m3}, reg)

	got, err := drain(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil || got != "ok-200k" {
		t.Fatalf("got=%q err=%v, want ok-200k", got, err)
	}
	if reg.Get(1).Fails != 0 {
		t.Fatalf("413 must not accumulate breaker failures on profile 1, got %d", reg.Get(1).Fails)
	}
	if m2.Prov.(*fakeProv).calls != 0 {
		t.Fatalf("413 must skip smaller/equal window backup (calls=%d)", m2.Prov.(*fakeProv).calls)
	}
}

func TestStatus422FailsOverWithoutHardTrip(t *testing.T) {
	err422 := fmt.Errorf("openai: status 422: unprocessable")
	if !shouldFailover(context.Background(), err422) {
		t.Fatal("422 should fail over")
	}
	if isHardFailure(err422) {
		t.Fatal("422 must not trigger immediate permanent hard failure")
	}
}

func TestPoolFailoverAdaptsNonStreamingAndCacheOptions(t *testing.T) {
	head := member(1, "anth-stream", RankActive, failProv("anth", 402))
	head.Format = "anthropic"
	head.ProfileConfigured = true
	head.CacheTTL = "1h"
	head.PreserveThinking = true

	var gotReq llm.CompletionRequest
	backupProv := &fakeProv{
		name: "oai-nonstream",
		events: [][]llm.StreamEvent{{{
			Type: llm.SEThinkingDelta, Text: "thought",
		}, {
			Type: llm.SETextDelta, Text: "answer",
		}}},
	}
	wrappedBackup := backupProviderSpy{inner: backupProv, onCall: func(req llm.CompletionRequest) { gotReq = req }}
	backup := member(2, "oai-nonstream", 10, wrappedBackup)
	backup.Format = "openai"
	backup.ProfileConfigured = true
	backup.NonStreaming = true
	backup.MaxTokens = 4096
	backup.PromptCacheRetention = "24h"

	reg := NewRegistry(nil, nil)
	p := New([]*Member{head, backup}, reg)
	if !p.PreservesThinking() {
		t.Fatal("expected initial PreservesThinking=true from healthy head")
	}

	out, err := drain(p.Stream(context.Background(), llm.CompletionRequest{CacheTTL: "1h"}))
	if err != nil || out != "answer" {
		t.Fatalf("got=%q err=%v, want answer", out, err)
	}
	if gotReq.CacheTTL != "" || gotReq.PromptCacheRetention != "24h" || gotReq.MaxTokens != 4096 {
		t.Fatalf("adapted backup request mismatch: %+v", gotReq)
	}
	if cur := p.CurrentMember(""); cur == nil || cur.ID != backup.ID {
		t.Fatalf("expected CurrentMember to move to backup after trip, got %+v", cur)
	}
	if p.PreservesThinking() {
		t.Fatal("expected PreservesThinking to reflect non-preserving backup after failover")
	}
}

type backupProviderSpy struct {
	inner  llm.Provider
	onCall func(llm.CompletionRequest)
}

func (s backupProviderSpy) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return s.inner.Stream(ctx, req)
}

func (s backupProviderSpy) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if s.onCall != nil {
		s.onCall(req)
	}
	return s.inner.Complete(ctx, req)
}

func TestProviderUsageCalibratesOverestimatedCJKWindow(t *testing.T) {
	cjkBase := strings.Repeat("中文渗透分析报告上下文", 55_000) // 550,000 CJK runes -> rawEst ~715,000
	cjkBig := strings.Repeat("中文渗透分析报告上下文", 72_000)  // 720,000 CJK runes -> rawEst ~936,000 (> 900K without calibration)

	turn1Prov := &fakeProv{
		name: "calibrated",
		events: [][]llm.StreamEvent{
			{
				{Type: llm.SETextDelta, Text: "turn1"},
				{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: llm.Usage{InputTokens: 285_000, OutputTokens: 500}},
			},
			{
				{Type: llm.SETextDelta, Text: "turn2"},
				{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: llm.Usage{InputTokens: 885_000, OutputTokens: 500}},
			},
		},
	}
	m := member(1, "p900", RankActive, turn1Prov)
	m.WindowTokens = 900_000
	pool := New([]*Member{m}, NewRegistry(nil, nil))
	ctx := transcript.WithSessionID(context.Background(), "exp1-planner")

	// Turn 1 fits cold threshold (raw ~715K <= 900K) and calibrates real=285K.
	got, err := drain(pool.Stream(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText(cjkBase)}}))
	if err != nil || got != "turn1" {
		t.Fatalf("turn1 got=%q err=%v, want turn1", got, err)
	}

	// Turn 2 grows rawEst to ~936K (> 900K), yet calibrated est (285K + ~221K = ~506K) stays well inside 900K.
	got, err = drain(pool.Stream(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText(cjkBig)}}))
	if err != nil || got != "turn2" {
		t.Fatalf("turn2 got=%q err=%v, want turn2 with provider calibration", got, err)
	}

	// Turn 2 reported real=885K near 900K; a further +25K growth must still be caught pre-flight!
	cjkOver := cjkBig + strings.Repeat("增量", 12_000)
	_, err = drain(pool.Stream(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText(cjkOver)}}))
	if !errors.Is(err, ErrContextWindowExceeded) {
		t.Fatalf("real near-window + delta should reject cleanly, got err=%v", err)
	}
}

func TestContextOverflowErrorMatchesSentinelsAndMaxWindow(t *testing.T) {
	p := member(1, "small", RankActive, okProv("small", "unused"))
	p.WindowTokens = 100
	pool := New([]*Member{p}, NewRegistry(nil, nil))

	_, err := drain(pool.Stream(context.Background(), llm.CompletionRequest{
		Messages: []llm.Message{llm.UserText(strings.Repeat("x", 5000))},
	}))
	if !errors.Is(err, ErrExhausted) || !errors.Is(err, ErrContextWindowExceeded) {
		t.Fatalf("err=%v must wrap both ErrExhausted and ErrContextWindowExceeded", err)
	}
	if !strings.Contains(err.Error(), "超过所有配置的上下文窗口上限") {
		t.Fatalf("unexpected error text: %v", err)
	}
	var ov *ContextOverflowError
	if !errors.As(err, &ov) || ov.MaxWindow != 100 || ov.Estimated <= 100 {
		t.Fatalf("ContextOverflowError fields mismatch: %+v", ov)
	}
}
