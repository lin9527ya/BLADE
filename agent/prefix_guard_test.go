package agent

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
)

func makeGuardReq(t *testing.T, sid string, payload map[string]any) (*http.Request, string) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", "https://api.deepseek.com/v1/chat/completions", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	req = req.WithContext(transcript.WithSessionID(context.Background(), sid))
	return req, string(raw)
}

func TestExtractCacheUsageTokensProtocols(t *testing.T) {
	// DeepSeek format: prompt_tokens includes prompt_cache_hit_tokens.
	ds, ok := ExtractCacheUsageTokens(map[string]any{
		"prompt_tokens":            json.Number("10000"),
		"prompt_cache_hit_tokens":  json.Number("8500"),
		"prompt_cache_miss_tokens": json.Number("1500"),
		"completion_tokens":        json.Number("200"),
	})
	if !ok || ds.PromptTokens != 10000 || ds.CacheReadTokens != 8500 || ds.OutputTokens != 200 {
		t.Fatalf("deepseek parse mismatch: ok=%v %+v", ok, ds)
	}

	// OpenAI format: prompt_tokens_details.cached_tokens.
	oai, ok := ExtractCacheUsageTokens(map[string]any{
		"prompt_tokens":                       json.Number("8000"),
		"prompt_tokens_details.cached_tokens": int64(6400),
		"completion_tokens":                   json.Number("120"),
	})
	if !ok || oai.PromptTokens != 8000 || oai.CacheReadTokens != 6400 || oai.OutputTokens != 120 {
		t.Fatalf("openai parse mismatch: ok=%v %+v", ok, oai)
	}

	// Anthropic format: input_tokens excludes cache_read & cache_creation.
	ant, ok := ExtractCacheUsageTokens(map[string]any{
		"input_tokens":                json.Number("500"),
		"cache_read_input_tokens":     json.Number("9000"),
		"cache_creation_input_tokens": json.Number("500"),
		"output_tokens":               json.Number("150"),
	})
	if !ok || ant.PromptTokens != 10000 || ant.CacheReadTokens != 9000 || ant.CacheWriteTokens != 500 || ant.OutputTokens != 150 {
		t.Fatalf("anthropic parse mismatch: ok=%v %+v", ok, ant)
	}

	// OpenCode gateway extension.
	oc, ok := ExtractCacheUsageTokens(map[string]any{
		"opencode.tokens.input":          json.Number("1000"),
		"opencode.tokens.cache_read":     json.Number("7000"),
		"opencode.tokens.cache_write_5m": json.Number("500"),
		"opencode.tokens.output":         json.Number("100"),
	})
	if !ok || oc.PromptTokens != 8500 || oc.CacheReadTokens != 7000 || oc.CacheWriteTokens != 500 || oc.OutputTokens != 100 {
		t.Fatalf("opencode parse mismatch: ok=%v %+v", ok, oc)
	}
}

func TestPrefixGuardDetectsLocalBreaksAndIgnoresCompaction(t *testing.T) {
	guard := NewPrefixGuard(nil)
	tools1 := []map[string]any{{"name": "Bash"}}
	tools2 := []map[string]any{{"name": "Bash"}, {"name": "Read"}}
	msgs1 := []map[string]any{
		{"role": "system", "content": "static system"},
		{"role": "user", "content": "turn 1"},
	}

	// Turn 1: baseline.
	r1, b1 := makeGuardReq(t, "exp1-worker-i1", map[string]any{"model": "deepseek-chat", "tools": tools1, "messages": msgs1})
	c1 := guard.InspectRequest(r1, b1)
	if c1 == nil || c1.BreakCause != "" {
		t.Fatalf("turn 1 should not report break: %+v", c1)
	}

	// Turn 2: append-only continuation -> intact.
	msgs2 := append(append([]map[string]any{}, msgs1...),
		map[string]any{"role": "assistant", "content": "reply 1"},
		map[string]any{"role": "user", "content": "turn 2"},
	)
	r2, b2 := makeGuardReq(t, "exp1-worker-i1", map[string]any{"model": "deepseek-chat", "tools": tools1, "messages": msgs2})
	c2 := guard.InspectRequest(r2, b2)
	if !c2.LocalPrefixIntact || c2.BreakCause != "" {
		t.Fatalf("turn 2 should be intact: %+v", c2)
	}

	// Turn 3: in-place history rewrite (same or larger count, earlier message changed) -> history_rewritten!
	msgs3 := []map[string]any{
		{"role": "system", "content": "static system"},
		{"role": "user", "content": "MUTATED turn 1"},
		{"role": "assistant", "content": "reply 1"},
		{"role": "user", "content": "turn 2"},
	}
	r3, b3 := makeGuardReq(t, "exp1-worker-i1", map[string]any{"model": "deepseek-chat", "tools": tools1, "messages": msgs3})
	c3 := guard.InspectRequest(r3, b3)
	if c3.BreakCause != "history_rewritten" {
		t.Fatalf("expected history_rewritten, got %+v", c3)
	}

	// Turn 4: compaction shrinks message array -> NOT a false break!
	msgs4 := []map[string]any{
		{"role": "system", "content": "static system"},
		{"role": "user", "content": "<summary>compacted</summary>"},
	}
	r4, b4 := makeGuardReq(t, "exp1-worker-i1", map[string]any{"model": "deepseek-chat", "tools": tools1, "messages": msgs4})
	c4 := guard.InspectRequest(r4, b4)
	if c4.BreakCause != "" {
		t.Fatalf("compaction must not fire CACHE_BREAK, got %+v", c4)
	}

	// Turn 5: tools schema change -> tools_changed!
	r5, b5 := makeGuardReq(t, "exp1-worker-i1", map[string]any{"model": "deepseek-chat", "tools": tools2, "messages": msgs4})
	c5 := guard.InspectRequest(r5, b5)
	if c5.BreakCause != "tools_changed" {
		t.Fatalf("expected tools_changed, got %+v", c5)
	}

	// Turn 6: system static change -> system_static_changed!
	msgs6 := []map[string]any{
		{"role": "system", "content": "MODIFIED system"},
		{"role": "user", "content": "<summary>compacted</summary>"},
	}
	r6, b6 := makeGuardReq(t, "exp1-worker-i1", map[string]any{"model": "deepseek-chat", "tools": tools2, "messages": msgs6})
	c6 := guard.InspectRequest(r6, b6)
	if c6.BreakCause != "system_static_changed" {
		t.Fatalf("expected system_static_changed, got %+v", c6)
	}

	snap := guard.Snapshot()
	if snap.LocalBreaksTotal != 3 || snap.CompactionsTotal != 1 {
		t.Fatalf("unexpected guard counts: %+v", snap)
	}
	if snap.BreaksByCause["history_rewritten"] != 1 || snap.BreaksByCause["tools_changed"] != 1 || snap.BreaksByCause["system_static_changed"] != 1 {
		t.Fatalf("unexpected breaks_by_cause: %+v", snap.BreaksByCause)
	}
}

func TestPrefixGuardDetectsReplicaDriftAndThrottlesPacer(t *testing.T) {
	pacer := NewPrefixPacer(PrefixPacerConfig{MaxInFlight: 2, Stagger: 200 * time.Millisecond})
	guard := NewPrefixGuard(pacer)

	tools := []map[string]any{{"name": "Bash"}}
	msgs := []map[string]any{
		{"role": "system", "content": "stable worker prompt"},
		{"role": "user", "content": "turn 1"},
	}
	r1, b1 := makeGuardReq(t, "exp9-worker-i2", map[string]any{"model": "deepseek-chat", "tools": tools, "messages": msgs})
	c1 := guard.InspectRequest(r1, b1)
	guard.RecordUsage(c1, CacheUsageTokens{PromptTokens: 12000, CacheReadTokens: 10000, OutputTokens: 100})

	// Turn 2: local prefix 100% intact, but upstream suddenly drops cache hit from 10000 to 2000!
	msgs = append(msgs, map[string]any{"role": "assistant", "content": "ok"}, map[string]any{"role": "user", "content": "turn 2"})
	r2, b2 := makeGuardReq(t, "exp9-worker-i2", map[string]any{"model": "deepseek-chat", "tools": tools, "messages": msgs})
	c2 := guard.InspectRequest(r2, b2)
	if !c2.LocalPrefixIntact {
		t.Fatal("expected turn 2 prefix intact")
	}
	guard.RecordUsage(c2, CacheUsageTokens{PromptTokens: 12500, CacheReadTokens: 2000, OutputTokens: 100})

	gSnap := guard.Snapshot()
	if gSnap.ReplicaDriftsTotal != 1 {
		t.Fatalf("expected 1 replica drift, got %+v", gSnap)
	}
	pSnap := pacer.Snapshot()
	if pSnap.DriftThrottlesTotal != 1 || pSnap.ThrottledBuckets != 1 {
		t.Fatalf("expected PrefixGuard drift to throttle PrefixPacer, got %+v", pSnap)
	}

	// Non-caching provider (never observed cache hits) must NOT false-trigger drift.
	pacer2 := NewPrefixPacer(PrefixPacerConfig{MaxInFlight: 2, Stagger: 200 * time.Millisecond})
	guard2 := NewPrefixGuard(pacer2)
	rn1, bn1 := makeGuardReq(t, "exp10-worker-i1", map[string]any{"model": "no-cache-model", "tools": tools, "messages": msgs[:2]})
	cn1 := guard2.InspectRequest(rn1, bn1)
	guard2.RecordUsage(cn1, CacheUsageTokens{PromptTokens: 10000, CacheReadTokens: 0})
	rn2, bn2 := makeGuardReq(t, "exp10-worker-i1", map[string]any{"model": "no-cache-model", "tools": tools, "messages": msgs})
	cn2 := guard2.InspectRequest(rn2, bn2)
	guard2.RecordUsage(cn2, CacheUsageTokens{PromptTokens: 11000, CacheReadTokens: 0})
	if guard2.Snapshot().ReplicaDriftsTotal != 0 || pacer2.Snapshot().DriftThrottlesTotal != 0 {
		t.Fatalf("non-caching provider falsely triggered replica drift")
	}
}

type fakeProbeProvider struct {
	usages []llm.Usage
	idx    int
}

func (f *fakeProbeProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	u := f.usages[f.idx]
	f.idx++
	return llm.Message{}, "stop", u, nil
}

func (f *fakeProbeProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func TestCacheStickinessProbeVerdicts(t *testing.T) {
	cases := []struct {
		name        string
		usages      []llm.Usage
		wantVerdict string
	}{
		{
			name: "sticky_ok",
			usages: []llm.Usage{
				{InputTokens: 1300, CacheReadTokens: 0, OutputTokens: 4},
				{InputTokens: 1300, CacheReadTokens: 1200, OutputTokens: 4},
				{InputTokens: 1300, CacheReadTokens: 1200, OutputTokens: 4},
			},
			wantVerdict: CacheProbeVerdictStickyOK,
		},
		{
			name: "no_cache_support",
			usages: []llm.Usage{
				{InputTokens: 1300, CacheReadTokens: 0, OutputTokens: 4},
				{InputTokens: 1300, CacheReadTokens: 0, OutputTokens: 4},
				{InputTokens: 1300, CacheReadTokens: 0, OutputTokens: 4},
			},
			wantVerdict: CacheProbeVerdictNoCacheSupport,
		},
		{
			name: "upstream_random_lb",
			usages: []llm.Usage{
				{InputTokens: 1300, CacheReadTokens: 0, OutputTokens: 4},
				{InputTokens: 1300, CacheReadTokens: 1200, OutputTokens: 4},
				{InputTokens: 1300, CacheReadTokens: 0, OutputTokens: 4},
			},
			wantVerdict: CacheProbeVerdictUpstreamRandLB,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := probeCacheStickinessWithProvider(context.Background(), &fakeProbeProvider{usages: tc.usages}, Config{Model: "deepseek-chat"}, 0, 0)
			if res.Verdict != tc.wantVerdict {
				t.Fatalf("verdict=%q, want %q (summary=%q, rounds=%+v)", res.Verdict, tc.wantVerdict, res.Summary, res.Rounds)
			}
			if len(res.Rounds) != 3 {
				t.Fatalf("expected 3 rounds, got %d", len(res.Rounds))
			}
		})
	}
}

func TestPrefixGuardIgnoresRollingAnthropicCacheControlMarkers(t *testing.T) {
	guard := NewPrefixGuard(nil)
	sys := []map[string]any{{"type": "text", "text": "static system", "cache_control": map[string]any{"type": "ephemeral"}}}
	tools := []map[string]any{{"name": "Bash", "input_schema": map[string]any{"type": "object"}}}

	// Turn 1: cache_control on messages[1] (last user block).
	msgs1 := []map[string]any{
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 1"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "reply 1"}}},
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 2", "cache_control": map[string]any{"type": "ephemeral"}}}},
	}
	r1, b1 := makeGuardReq(t, "exp14-worker-i1", map[string]any{"model": "deepseek-v4.1-flash", "system": sys, "tools": tools, "messages": msgs1})
	c1 := guard.InspectRequest(r1, b1)
	if c1 == nil || c1.BreakCause != "" {
		t.Fatalf("turn 1 should not report break: %+v", c1)
	}

	// Turn 2: Anthropic rolling cache_control moves from messages[2] to messages[4]; content is strictly append-only.
	msgs2 := []map[string]any{
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 1"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "reply 1"}}},
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 2"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "reply 2"}}},
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 3", "cache_control": map[string]any{"type": "ephemeral"}}}},
	}
	r2, b2 := makeGuardReq(t, "exp14-worker-i1", map[string]any{"model": "deepseek-v4.1-flash", "system": sys, "tools": tools, "messages": msgs2})
	c2 := guard.InspectRequest(r2, b2)
	if c2 == nil || !c2.LocalPrefixIntact || c2.BreakCause != "" {
		t.Fatalf("rolling cache_control must NOT trigger false CACHE_BREAK, got %+v", c2)
	}

	// Turn 3: genuine text mutation in messages[2] MUST still fire history_rewritten.
	msgs3 := []map[string]any{
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 1"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "reply 1"}}},
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 2 MUTATED"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "reply 2"}}},
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 3"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "reply 3"}}},
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "turn 4", "cache_control": map[string]any{"type": "ephemeral"}}}},
	}
	r3, b3 := makeGuardReq(t, "exp14-worker-i1", map[string]any{"model": "deepseek-v4.1-flash", "system": sys, "tools": tools, "messages": msgs3})
	c3 := guard.InspectRequest(r3, b3)
	if c3 == nil || c3.BreakCause != "history_rewritten" {
		t.Fatalf("real message content mutation must still trigger history_rewritten, got %+v", c3)
	}
}
