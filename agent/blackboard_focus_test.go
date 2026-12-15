package agent

import "testing"

func TestAppendFocusRanksGoalLinkedAndRespectsBudget(t *testing.T) {
	out := map[string]any{
		"goals": []map[string]any{{"id": int64(7), "text": "拿到管理员权限"}},
		"open_intents": []map[string]any{
			{"id": int64(20), "state": "open", "summary": "unrelated fresh probe", "age_min": 1},
		},
		"unconsumed_facts": []map[string]any{
			{"id": int64(10), "summary": "old goal-linked fact", "parents": []any{int64(7)}, "confidence": "observed", "enables": []any{"credential"}},
		},
	}
	(&ToolSet{}).appendFocus(out)
	items, ok := out["focus"].([]map[string]any)
	if !ok || len(items) == 0 {
		t.Fatalf("missing focus: %+v", out["focus"])
	}
	if items[0]["id"] != int64(10) {
		t.Fatalf("goal-linked fact should rank first, got %+v", items[0])
	}
	if want := "on_goal"; !containsSub(asText(items[0]["why"]), want) {
		t.Fatalf("why=%v missing %q", items[0]["why"], want)
	}
}

func TestAppendFocusDedupesAndCapsItems(t *testing.T) {
	out := map[string]any{"open_intents": []map[string]any{}}
	for i := 0; i < focusMaxItems+5; i++ {
		out["open_intents"] = append(out["open_intents"].([]map[string]any), map[string]any{
			"id": int64(i + 1), "state": "open", "summary": "probe direction with a reasonably long summary",
		})
	}
	(&ToolSet{}).appendFocus(out)
	items := out["focus"].([]map[string]any)
	if len(items) > focusMaxItems {
		t.Fatalf("focus packed %d items, cap %d", len(items), focusMaxItems)
	}
	seen := map[any]bool{}
	for _, it := range items {
		if seen[it["id"]] {
			t.Fatalf("duplicate id in focus: %v", it["id"])
		}
		seen[it["id"]] = true
	}
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// focusLane filters focus items carrying the given lane annotation.
func focusLane(view map[string]any, lane string) []map[string]any {
	items, _ := view["focus"].([]map[string]any)
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		lanes, _ := it["lanes"].(string)
		for _, got := range splitLanes(lanes) {
			if got == lane {
				out = append(out, it)
				break
			}
		}
	}
	return out
}

func splitLanes(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	return out
}
