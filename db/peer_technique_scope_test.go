package db

import "testing"

// TestScopedWorkerContextIncludesTaskWideTechniques verifies that a bypass
// technique recorded by one worker on an independent branch (no 2-hop causal
// link) is still projected to newly started sibling workers in the same task.
func TestScopedWorkerContextIncludesTaskWideTechniques(t *testing.T) {
	_, s := intentLeaseFixture(t)
	intentA, err := s.AddIntent(map[string]any{"summary": "意图 A：探测首页"}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intentB, err := s.AddIntent(map[string]any{"summary": "意图 B：独立后台枚举"}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	techID, err := s.AddFactGraph(map[string]any{
		"summary":            "[绕过技巧] barriers=waf,captcha Cloudflare 挑战绕过",
		"detail":             "步骤详情",
		"evidence":           "curl -b cf_clearance=abc https://target.example/ -> HTTP 200 OK",
		"confidence":         "observed",
		"polarity":           "positive",
		"fact_type":          "technique",
		"technique_title":    "Cloudflare 挑战绕过",
		"technique_barriers": []string{"waf", "captcha"},
		"technique_steps":    "浏览器通过 Turnstile 后提取 cf_clearance 与 UA 写入共享会话",
		"technique_session":  "cf_bypass",
		"technique_host":     "target.example",
		"technique_key":      "cf-turnstile-share",
	}, "work#1", nil, intentA, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Superseded technique must be excluded.
	oldTechID, err := s.AddFactGraph(map[string]any{
		"summary":   "[绕过技巧] barriers=waf 旧失效绕过",
		"fact_type": "technique",
		"polarity":  "positive",
	}, "work#1", nil, intentA, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddFactGraphCascade(map[string]any{
		"summary":  "旧绕过已失效",
		"polarity": "negative",
	}, "work#1", nil, intentA, []IntentEdge{{To: oldTechID, Rel: RelSupersedes}}); err != nil {
		t.Fatal(err)
	}

	view, err := s.ScopedWorkerContext(intentB, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(view.TaskTechniques) != 1 {
		t.Fatalf("expected 1 active task-wide technique for independent intentB, got %+v", view.TaskTechniques)
	}
	got := view.TaskTechniques[0]
	if got.ID != techID || got.Title != "Cloudflare 挑战绕过" || got.Session != "cf_bypass" || got.Host != "target.example" {
		t.Fatalf("unexpected TaskTechnique: %+v", got)
	}
	if len(got.Barriers) != 2 || got.Barriers[0] != "waf" {
		t.Fatalf("unexpected barriers: %+v", got.Barriers)
	}
}
