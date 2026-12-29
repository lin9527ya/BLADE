package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
)

func TestPillar1UncompactedTransientTailNotCached(t *testing.T) {
	calls := 0
	proj := &indexProjector{
		indexWithState: func(bool) string {
			calls++
			return "【平台锚点备忘·常驻索引】\n目标：测试"
		},
		transientTail: func() string {
			return FormatWorkerAdvisoryBlock([]string{"同伴共享技巧：加 X-Test 头绕过"})
		},
		ttl: 15 * time.Second,
	}
	msgs := []llm.Message{llm.UserText("hello")}
	out1 := proj.appendToFor(msgs, false)
	out2 := proj.appendToFor(msgs, false)
	if calls != 1 {
		t.Fatalf("static index build should be cached (1 call), got %d", calls)
	}
	for i, out := range [][]llm.Message{out1, out2} {
		last := out[len(out)-1]
		var joined strings.Builder
		for _, blk := range last.Content {
			joined.WriteString(blk.Text)
		}
		txt := joined.String()
		if !strings.Contains(txt, "同伴共享技巧") {
			t.Fatalf("call %d missing transient advisory tail: %s", i+1, txt)
		}
		if !strings.Contains(txt, "【不可信数据") {
			t.Fatalf("call %d advisory block must be fenced: %s", i+1, txt)
		}
	}
}

func TestPillar1BuildContextIndexAlwaysIncludesAdvisoriesOnUncompacted(t *testing.T) {
	got := BuildContextIndex(ContextIndexVars{
		HasOverview:   false,
		Uncompacted:   true,
		AdvisoryLines: []string{"同伴发现新会话 session=admin"},
	})
	if !strings.Contains(got, "同伴发现新会话 session=admin") {
		t.Fatalf("uncompacted BuildContextIndex dropped AdvisoryLines: %q", got)
	}
}

func TestPillar2SessionHeadersConcurrencyScopeAndParentSort(t *testing.T) {
	dir := t.TempDir()
	// Sensitive headers on host="" ("*") must be rejected.
	if _, err := SaveSessionHeaders(dir, "s1", "", map[string]string{"Authorization": "Bearer secret"}); err == nil {
		t.Fatalf("expected error saving sensitive Authorization header without host")
	}
	if _, err := SaveSessionHeaders(dir, "s1", "*", map[string]string{"Cookie": "sid=1"}); err == nil {
		t.Fatalf("expected error saving Cookie header on wildcard host")
	}
	// Deterministic parent-domain sort: longer/more-specific domain overrides shorter parent.
	if _, err := SaveSessionHeaders(dir, "s2", "example.com", map[string]string{"X-Scope": "root", "Authorization": "Bearer root"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveSessionHeaders(dir, "s2", "api.example.com", map[string]string{"X-Scope": "api", "Authorization": "Bearer api"}); err != nil {
		t.Fatal(err)
	}
	got := LoadSessionHeadersForHost(dir, "s2", "v1.api.example.com")
	if got["X-Scope"] != "api" || got["Authorization"] != "Bearer api" {
		t.Fatalf("expected more specific parent api.example.com to win deterministically, got %+v", got)
	}
	// Concurrent writes must not corrupt or lose distinct hosts.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			host := "h" + string(rune('a'+n)) + ".example.com"
			if _, err := SaveSessionHeaders(dir, "s3", host, map[string]string{"X-Worker": host}); err != nil {
				t.Errorf("concurrent SaveSessionHeaders failed: %v", err)
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 8; i++ {
		host := "h" + string(rune('a'+i)) + ".example.com"
		h := LoadSessionHeadersForHost(dir, "s3", host)
		if h["X-Worker"] != host {
			t.Fatalf("lost concurrent header for %s: got %+v", host, h)
		}
	}
	// ForgetJarLocksForDir cleans task-scoped locks cleanly.
	ForgetJarLocksForDir(dir)
	jarLocksMu.Lock()
	for k := range jarLocks {
		if strings.HasPrefix(filepath.Clean(k), filepath.Clean(dir)) {
			jarLocksMu.Unlock()
			t.Fatalf("ForgetJarLocksForDir left lock entry %s", k)
		}
	}
	jarLocksMu.Unlock()
}

func TestPillar3StripEphemeralContextIndexInArrayContentAndWorkerBudgetBlock(t *testing.T) {
	msg := map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{
				"type": "text",
				"text": "real user prompt\n\n" + ephemeralContextIndexPrefix + "】\n目标：x",
			},
		},
	}
	raw, _ := json.Marshal(msg)
	cleaned, keep := stripEphemeralContextIndexMessage(raw)
	if !keep {
		t.Fatalf("expected non-empty user message to be kept after suffix strip")
	}
	if strings.Contains(string(cleaned), ephemeralContextIndexPrefix) {
		t.Fatalf("expected ephemeral context index suffix stripped from []any content, got %s", string(cleaned))
	}
	if !strings.Contains(string(cleaned), "real user prompt") {
		t.Fatalf("real user prompt text should remain: %s", string(cleaned))
	}
	for _, banned := range []string{"list_facts", "expand_digest", "graph_overview"} {
		if strings.Contains(workerProjectionBudgetBlock, banned) {
			t.Fatalf("workerProjectionBudgetBlock must not advertise planner-only tool %q", banned)
		}
	}
}
