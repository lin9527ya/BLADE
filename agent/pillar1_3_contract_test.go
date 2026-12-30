package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/db"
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

func TestGoalAlignmentPlannerProjectionAndYieldScore(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	goalID, err := ts.AddGoal(map[string]any{"text": "获取目标服务器权限"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := ts.AddIntentGraph(map[string]any{
			"summary": "测试 /api/order/{id} 横向越权读取他人订单",
			"route":   "order-idor",
			"goal_id": goalID,
		}, 6, nil, "planner", []db.IntentEdge{{From: goalID, Rel: db.RelSpawns}}); err != nil {
			t.Fatal(err)
		}
	}

	// Planner view exposes goal_tier + capability_gap + queue skew advisory.
	plannerTools := *tools
	plannerTools.worker = "planner"
	pOut := map[string]any{}
	plannerTools.populateGoals(pOut, 20)
	plannerTools.populateDriftSignals(pOut)

	goals, _ := pOut["goals"].([]map[string]any)
	if len(goals) != 1 {
		t.Fatalf("expected 1 goal in planner projection, got %+v", goals)
	}
	if goals[0]["goal_tier"] != "high_impact" || goals[0]["capability_gap"] != true {
		t.Fatalf("planner goal row missing high_impact/capability_gap: %+v", goals[0])
	}
	drift, _ := pOut["drift"].(map[string]any)
	skews, _ := drift["high_impact_goal_queue_skew"].([]map[string]any)
	if len(skews) != 1 {
		t.Fatalf("expected high_impact_goal_queue_skew in planner drift, got: %+v", drift)
	}
	reviews, _ := drift["review_suggested"].([]string)
	foundAdvice := false
	for _, r := range reviews {
		if strings.Contains(r, "泛 IDOR") || strings.Contains(r, "非升级外围探测") {
			foundAdvice = true
		}
	}
	if !foundAdvice {
		t.Fatalf("expected queue skew review_suggested advisory, got: %+v", reviews)
	}

	// Worker view must NOT include planner-only goal_tier/capability_gap fields (KV prefix stability).
	workerTools := *tools
	workerTools.worker = "work#1"
	wOut := map[string]any{}
	workerTools.populateGoals(wOut, 20)
	wGoals, _ := wOut["goals"].([]map[string]any)
	if len(wGoals) != 1 {
		t.Fatalf("expected 1 goal in worker projection, got %+v", wGoals)
	}
	if _, hasTier := wGoals[0]["goal_tier"]; hasTier {
		t.Fatalf("worker goal projection must stay lean without goal_tier: %+v", wGoals[0])
	}

	// extractBlackboardAnchoringSignals: ordinary findings_total must not mask
	// zero privilege progress when an open high_impact goal has capability_gap=true.
	sig := extractBlackboardAnchoringSignals(map[string]any{
		"goals":          goals,
		"findings_total": 4,
		"frontier_budget": map[string]any{
			"capability_access":     0,
			"capability_bottleneck": true,
		},
	})
	if sig.YieldScore != 0 {
		t.Fatalf("generic findings_total must not inflate YieldScore under open high_impact gap, got %d", sig.YieldScore)
	}
	sigHigh := extractBlackboardAnchoringSignals(map[string]any{
		"goals":           goals,
		"findings_total":  4,
		"footholds_total": 1,
		"frontier_budget": map[string]any{
			"capability_access":     1,
			"capability_bottleneck": true,
		},
	})
	if sigHigh.YieldScore != 2 {
		t.Fatalf("expected YieldScore=2 (1 high finding + 1 foothold), got %d", sigHigh.YieldScore)
	}
}
