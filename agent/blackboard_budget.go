package agent

import (
	"encoding/json"
	"github.com/lin9527ya/blade/db"
	"log"
	"os"
	"sort"
	"sync/atomic"
)

var projectionBudgetTrimsTotal atomic.Uint64

// ProjectionBudgetTrimsTotal returns the process-wide count of blackboard
// projection views that exceeded the global char budget and were trimmed.
func ProjectionBudgetTrimsTotal() uint64 {
	return projectionBudgetTrimsTotal.Load()
}

// Global per-wake budget for the bounded blackboard view. Individual section
// caps still apply, but a long-running task can stack many of them into one
// oversized input; when the serialized view exceeds this budget the lowest
// priority window sections are halved until it fits. Changes and focus are
// never trimmed.
const defaultProjectionBudgetChars = 50000

// Low-priority window sections are halved first when exceeding the global budget.
// Strategic frontier sections (goals, focus, changes, unadvanced_chains,
// asset_frontier) are intentionally excluded so they survive long-task pressure;
// recent_done_intents trims before cold_digests so compressed long-term memory
// is not the first victim.
var projectionTrimOrder = []string{
	"recent_done_intents", "recent_facts", "cold_digests", "finding_list",
	"footholds", "credentials", "paused_intents", "waiting_intent_list",
	"open_intents", "running_intents",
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

func trimRowsPreservingPinned(rows []map[string]any, keep int) ([]map[string]any, int) {
	if len(rows) <= keep {
		return rows, 0
	}
	var pinned, unpinned []map[string]any
	for _, row := range rows {
		if p, _ := row["pinned"].(bool); p {
			pinned = append(pinned, row)
		} else {
			unpinned = append(unpinned, row)
		}
	}
	if len(pinned) == 0 {
		return rows[:keep], len(rows) - keep
	}
	// Always keep every pinned row, and fill any remaining slots from unpinned.
	out := make([]map[string]any, 0, max(keep, len(pinned)))
	out = append(out, pinned...)
	rem := keep - len(pinned)
	if rem > 0 {
		if rem > len(unpinned) {
			rem = len(unpinned)
		}
		out = append(out, unpinned[:rem]...)
	}
	removed := len(rows) - len(out)
	return out, removed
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
			kept, removed := trimRowsPreservingPinned(rows, keep)
			if removed <= 0 {
				continue
			}
			out[key] = kept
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
		projectionBudgetTrimsTotal.Add(1)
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

// projectionBudgetBlock 是上下文窗口裁剪的**代码持有**说明：budget_trimmed /
// truncated_sections 只是显示窗口裁剪，不是数据丢失或已排除；模型必须知道可以按需
// 取全量，避免把"没显示"误判成"不存在"，也避免为了避免裁剪而不敢继续探索。
const projectionBudgetBlock = `

【窗口裁剪不是数据丢失】
- 黑板投影里的 budget_trimmed / truncated_sections / read_status.has_more / text_truncated 只是上下文窗口或预算裁剪，视图里的条目代表总量的一部分，不是删除、不是已排除。
- 需要全量或原文时按需取：list_facts / list_findings / node_detail / blackboard_query / expand_digest / graph_overview(detail=true)；托管执行的大输出用 list_execution_events / grep_execution 或 read_artifact(sha256) 分片读取。
- 先验与参考字段约定：company_knowledge（同公司他任务只读先验，不代表本任务已测过）；matching_playbooks / matching_cves（高置信度指纹旁路线索，非证据，不得替代目标自身接口/业务逻辑/注入/越权/配置实测，详情查 lookup_playbooks / lookup_cves，验证后 record_playbook_feedback）；attack_surface（目标存活服务、已发现/带参/已测端点及零端点服务缺口摘要）；coverage（事实锚点粗略参考非验收）；honeypot_signals（仅复核建议不自动停任务）；lead_tracking（全量线索统计，完成≠已证明漏洞）。`

// workerProjectionBudgetBlock 是 Worker 专用的窗口裁剪说明：只列出 Worker 实际
// 绑定的只读工具（不含仅 Planner 持有的 list_facts / expand_digest / graph_overview）。
const workerProjectionBudgetBlock = `

【窗口裁剪不是数据丢失】
- 黑板投影里的 budget_trimmed / truncated_sections / read_status.has_more / text_truncated 只是上下文窗口或预算裁剪，视图里的条目代表总量的一部分，不是删除、不是已排除。
- 需要全量或原文时按需取：list_findings / node_detail / blackboard_query；托管执行的大输出用 list_execution_events / grep_execution 或 read_artifact(sha256) 分片读取。
- 长意图中途可在关键阶段调用 save_checkpoint 保存进度快照（防压缩或中断丢上下文）；多步待证假设可按需用 add_hypothesis 登记。
- 先验与参考字段约定：company_knowledge（同公司他任务只读先验，不代表本任务已测过）；matching_playbooks / matching_cves（高置信度指纹旁路线索，非证据，不得替代目标自身接口/业务逻辑/注入/越权/配置实测，详情查 lookup_playbooks / lookup_cves，验证后 record_playbook_feedback）。`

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
