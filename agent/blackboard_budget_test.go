package agent

import "strings"
import "testing"

func TestApplyProjectionBudgetTrimsLowPriorityWindows(t *testing.T) {
	out := map[string]any{
		"focus":        []map[string]any{{"id": 1}},
		"recent_facts": make([]map[string]any, 40),
		"changes":      []map[string]any{{"seq": "1"}},
	}
	for i := range out["recent_facts"].([]map[string]any) {
		out["recent_facts"].([]map[string]any)[i] = map[string]any{"summary": strings.Repeat("x", 2000)}
	}
	stats := applyProjectionBudget(out)
	if _, ok := stats["trimmed"]; !ok {
		t.Fatalf("expected trimmed recent_facts, stats=%+v", stats)
	}
	if len(out["recent_facts"].([]map[string]any)) >= 40 {
		t.Fatal("recent_facts should be trimmed")
	}
	if _, ok := out["focus"]; !ok {
		t.Fatal("focus must never be trimmed")
	}
	if _, ok := out["changes"]; !ok {
		t.Fatal("changes must never be trimmed")
	}
	if b, _ := stats["bytes"].(int); b > defaultProjectionBudgetChars {
		t.Fatalf("budget still exceeded: %d", b)
	}
}
