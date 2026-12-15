package agent

import (
	"encoding/json"
	"github.com/lin9527ya/blade/db"
	"log"
	"os"
	"sort"
)

// Global per-wake budget for the bounded blackboard view. Individual section
// caps still apply, but a long-running task can stack many of them into one
// oversized input; when the serialized view exceeds this budget the lowest
// priority window sections are halved until it fits. Changes and focus are
// never trimmed.
const defaultProjectionBudgetChars = 60000

var projectionTrimOrder = []string{
	"cold_digests", "recent_facts", "finding_list", "footholds", "credentials",
	"recent_done_intents", "paused_intents", "waiting_intent_list", "open_intents", "running_intents",
}

func projectionSectionBytes(out map[string]any) (int, map[string]int) {
	sizes := make(map[string]int, len(out))
	total := 0
	for k, v := range out {
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		sizes[k] = len(b)
		total += len(b)
	}
	return total, sizes
}

// applyProjectionBudget enforces a single char budget over the rendered view.
// It returns a small diagnostic map (never injected into the model input).
func applyProjectionBudget(out map[string]any) map[string]any {
	return applyProjectionBudgetWith(out, defaultProjectionBudgetChars)
}

func applyProjectionBudgetWith(out map[string]any, budget int) map[string]any {
	if out == nil {
		return nil
	}
	if budget <= 0 {
		budget = defaultProjectionBudgetChars
	}
	total, sizes := projectionSectionBytes(out)
	trimmed := map[string]int{}
	for total > budget {
		progress := false
		for _, key := range projectionTrimOrder {
			rows, ok := out[key].([]map[string]any)
			if !ok || len(rows) <= 2 {
				continue
			}
			keep := len(rows) / 2
			if keep < 2 {
				keep = 2
			}
			removed := len(rows) - keep
			out[key] = rows[:keep]
			trimmed[key] += removed
			total -= sizes[key]
			if b, err := json.Marshal(out[key]); err == nil {
				sizes[key] = len(b)
				total += len(b)
			}
			progress = true
			if total <= budget {
				break
			}
		}
		if !progress {
			break
		}
	}
	stats := map[string]any{"bytes": total, "budget": budget}
	if len(trimmed) > 0 {
		stats["trimmed"] = trimmed
		out["budget_trimmed"] = trimmed
	}
	if os.Getenv("BLADE_BLACKBOARD_BUDGET_DEBUG") == "1" {
		keys := make([]string, 0, len(sizes))
		for k := range sizes {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return sizes[keys[i]] > sizes[keys[j]] })
		top := keys
		if len(top) > 8 {
			top = top[:8]
		}
		log.Printf("[blackboard-budget] total=%d budget=%d trimmed=%v top=%v", total, budget, trimmed, top)
	}
	return stats
}

// markTruncatedSections makes window truncation explicit without re-sending
// long prose notes: callers see which sections were capped or budget-trimmed.
func markTruncatedSections(out map[string]any) {
	if out == nil {
		return
	}
	seen := map[string]bool{}
	var truncated []string
	add := func(key string) {
		if key != "" && !seen[key] {
			seen[key] = true
			truncated = append(truncated, key)
		}
	}
	if status, _ := out["read_status"].(map[string]any); status != nil {
		if sections, ok := status["sections"].(map[string]db.ReadStatus); ok {
			for key, st := range sections {
				if st.HasMore || (st.Total != nil && st.SampleCount < int(*st.Total)) {
					add(key)
				}
			}
		}
	}
	if trimmed, ok := out["budget_trimmed"].(map[string]int); ok {
		for key := range trimmed {
			add(key)
		}
	}
	if len(truncated) > 0 {
		sort.Strings(truncated)
		out["truncated_sections"] = truncated
	}
}
