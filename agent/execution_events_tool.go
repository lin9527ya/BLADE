package agent

import (
	"context"
	"encoding/json"

	actool "github.com/lin9527ya/Norma/tool"
)

// listExecutionEvents exposes the normalized activity ledger with stable IDs.
// Those IDs are valid evidence_meta.source_refs (type=activity), giving workers
// a concrete handle for anchoring observed facts instead of relying only on prose.
func (t *ToolSet) listExecutionEvents() actool.CoreTool {
	return t.readExpTool("list_execution_events",
		"列出本任务最近的规范化执行事件（工具调用/结果/结果汇总/复核），返回 activity id、tool_use_id、摘要与错误标记。返回的 id 可直接写入 record_fact 的 evidence_meta.source_refs[{type:\"activity\",id}]，用于给 observed 事实加结构化锚点；不改变事实，仅用于回查和取证。",
		obj(map[string]any{
			"intent_id": idp("可选：只看某个意图节点的事件；不填则用当前 worker 意图（没有则看全任务）"),
			"after":     idp("可选：只看 activity id 大于该值的事件"),
			"limit":     intp("最多返回几条，默认 50，上限 200"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("list_execution_events 需要任务上下文"), nil
			}
			var a struct {
				IntentID json.RawMessage `json:"intent_id"`
				After    json.RawMessage `json:"after"`
				Limit    int             `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			intentID := pid(a.IntentID)
			if intentID <= 0 {
				intentID = t.ownerNode
			}
			events, err := t.ts.ExecutionEvents(intentID, pid(a.After), a.Limit)
			if err != nil {
				return actool.Errorf("list_execution_events: " + err.Error()), nil
			}
			rows := make([]map[string]any, 0, len(events))
			for _, e := range events {
				row := map[string]any{
					"activity_id": e.ID, "kind": e.Kind, "is_error": e.IsError,
					"created_at": e.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
				}
				if e.Tool != "" {
					row["tool"] = e.Tool
				}
				if e.ToolUseID != "" {
					row["tool_use_id"] = e.ToolUseID
				}
				if e.Worker != "" {
					row["worker"] = e.Worker
				}
				if e.Summary != "" {
					row["summary"] = clipLine(e.Summary, 200)
				}
				if e.Detail != "" {
					row["detail_excerpt"] = clipLine(e.Detail, 300)
					row["has_detail"] = len(e.Detail) > 300
				}
				if e.NodeID != nil {
					row["node_id"] = *e.NodeID
				}
				if e.InputTokens > 0 || e.OutputTokens > 0 {
					row["tokens"] = map[string]int{"input": e.InputTokens, "output": e.OutputTokens}
				}
				rows = append(rows, row)
			}
			out := map[string]any{
				"events": rows, "count": len(rows), "intent_id": intentID,
				"note": "activity_id / execution_id 可作为 evidence_meta.source_refs（type=activity/execution）；事件只是观测记录，是否构成事实仍由你判断。",
			}
			if intentID > 0 {
				if sig, serr := t.ts.IntentLoopSignals(intentID); serr == nil && sig.Executions > 0 {
					out["loop_signals"] = map[string]any{
						"executions": sig.Executions, "failed": sig.Failed,
						"max_same_command": sig.MaxSameCommand, "max_same_output": sig.MaxSameOutput,
						"note": "只是重复度提示，不阻止继续；若同一命令/输出反复出现，先核对 stop_condition 与前提是否变化。",
					}
				}
			}
			if intentID > 0 {
				if pairs, perr := t.ts.ToolPairs(intentID, 20); perr == nil && len(pairs) > 0 {
					rows := make([]map[string]any, 0, len(pairs))
					for _, p := range pairs {
						row := map[string]any{
							"tool_use_id": p.ToolUseID, "tool": p.Tool,
							"call_id": p.CallID, "call_activity_id": p.CallID,
							"status": p.Status, "is_error": p.IsError,
						}
						if p.ResultID > 0 {
							row["result_activity_id"] = p.ResultID
						}
						if p.CallSummary != "" {
							row["call_summary"] = clipLine(p.CallSummary, 120)
						}
						if p.ResultSummary != "" {
							row["result_summary"] = clipLine(p.ResultSummary, 160)
						}
						rows = append(rows, row)
					}
					out["tool_pairs"] = rows
				}
				if invs, ierr := t.ts.ToolInvocations(intentID, 20); ierr == nil && len(invs) > 0 {
					rows := make([]map[string]any, 0, len(invs))
					for _, inv := range invs {
						row := map[string]any{
							"call_id": inv.CallID, "tool_use_id": inv.ToolUseID, "tool": inv.Tool,
							"status": inv.Status, "created_at": inv.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
						}
						if inv.ResultActivityID > 0 {
							row["result_activity_id"] = inv.ResultActivityID
						}
						if inv.ArgsDigest != "" {
							row["args_digest"] = inv.ArgsDigest
						}
						if inv.ResultDigest != "" {
							row["result_digest"] = inv.ResultDigest
						}
						if inv.NodeID != nil {
							row["node_id"] = *inv.NodeID
						}
						rows = append(rows, row)
					}
					out["tool_invocations"] = rows
					out["invocation_note"] = "call_id/artifact_id 是平台账本引用；仅引用账本中的调用与摘要，不接受任意宿主路径。"
				}
				if handles, herr := t.ts.ExecutionHandles(intentID, 20); herr == nil && len(handles) > 0 {
					execs := make([]map[string]any, 0, len(handles))
					for _, h := range handles {
						row := map[string]any{
							"execution_id": h.ID, "tool": h.Tool, "status": h.Status, "output_bytes": h.OutputBytes,
						}
						if h.OutputSHA256 != "" {
							row["output_sha256"] = h.OutputSHA256
						}
						if h.DuplicateOf != nil {
							row["duplicate_of_execution_id"] = *h.DuplicateOf
						}
						if h.ExitCode != nil {
							row["exit_code"] = *h.ExitCode
						}
						if h.Description != "" {
							row["description"] = clipLine(h.Description, 160)
						}
						execs = append(execs, row)
					}
					out["executions"] = execs
				}
			}
			return jsonResult(out)
		})
}
