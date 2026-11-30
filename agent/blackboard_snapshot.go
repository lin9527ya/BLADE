package agent

import (
	"context"
	"time"

	"github.com/lin9527ya/blade/db"
)

// A projection never mixes pooled reads, old caches and a newer event waterline.
func (t *ToolSet) snapshotProjection(fn func(*ToolSet) map[string]any) map[string]any {
	if t.ts == nil {
		return map[string]any{"read_status": db.ReadStatus{State: "unknown"}, "error": "exploration unavailable"}
	}
	if t.ts.InReadSnapshot() {
		return fn(t)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out map[string]any
	err := t.ts.ReadSnapshot(ctx, func(view *db.DB, store *db.ExplorationStore) error {
		copy := *t
		copy.ts = store
		if t.as != nil {
			copy.as = view.Assets()
		}
		if t.cs != nil {
			copy.cs = view.Companies()
		}
		out = fn(&copy)
		return nil
	})
	if err != nil {
		return map[string]any{"read_status": db.ReadStatus{State: "unknown"}, "error": "blackboard snapshot failed: " + err.Error(), "read_more": "graph_overview"}
	}
	return out
}
func (t *ToolSet) projectionContract(out map[string]any) {
	t.projectionContractWithMode(out, false)
}

func (t *ToolSet) projectionContractDelta(out map[string]any) {
	t.projectionContractWithMode(out, true)
}

func deltaOmittedSection(key string) bool {
	switch key {
	case "recent_facts", "finding_list", "footholds", "credentials", "recent_done_intents":
		return true
	default:
		return false
	}
}

func (t *ToolSet) projectionContractWithMode(out map[string]any, deltaMode bool) {
	evidenceKeys := []string{"recent_facts", "footholds", "credentials", "open_intents"}
	if deltaMode {
		evidenceKeys = append(evidenceKeys, "delta_footholds", "delta_credentials", "unconsumed_facts", "branch_review_facts")
	}
	var ids []int64
	for _, key := range evidenceKeys {
		if rows, ok := out[key].([]map[string]any); ok {
			for _, r := range rows {
				if id, ok := r["id"].(int64); ok {
					ids = append(ids, id)
				}
			}
		}
	}
	if states, err := t.ts.EvidenceStates(ids); err == nil {
		for _, key := range evidenceKeys {
			if rows, ok := out[key].([]map[string]any); ok {
				for _, r := range rows {
					if id, ok := r["id"].(int64); ok {
						r["evidence_state"] = states[id]
					}
				}
			}
		}
	}

	sections := map[string]db.ReadStatus{}
	counts, countErr := t.ts.CountAllProjectionNodes()
	for _, key := range []string{"goals", "hints", "recent_facts", "finding_list", "footholds", "credentials", "open_intents", "running_intents", "paused_intents", "recent_done_intents"} {
		n := 0
		if rows, ok := out[key].([]map[string]any); ok {
			n = len(rows)
		}
		if countErr != nil {
			sections[key] = db.ReadStatus{State: "unknown"}
		} else if deltaMode && deltaOmittedSection(key) {
			total := counts[key]
			sections[key] = db.ReadStatus{
				State:       "delta_omitted",
				Total:       &total,
				SampleCount: 0,
				HasMore:     total > 0,
				ReadMore:    "graph_overview(detail=true)",
			}
		} else {
			sections[key] = db.ReadSetStatus(counts[key], n, "node_detail / graph_overview(detail=true)")
		}
	}
	note := "complete表示本快照读取成功，各节窗口完整性独立标注；不是探索已完成"
	if deltaMode {
		note = "complete表示本增量快照读取成功，省略的历史节以delta_omitted单独标注；不是探索已完成"
	}
	out["read_status"] = map[string]any{"state": "complete", "sections": sections, "note": note}
}
