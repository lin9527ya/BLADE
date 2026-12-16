package agent

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
)

// submitTaskResult stores a structured worker result on the intent. It is a
// handoff for the planner/resume flow, not a state transition or evidence claim.
func (t *ToolSet) submitTaskResult() actool.CoreTool {
	return t.writeExpTool("submit_task_result",
		"提交当前意图的结构化结果（完成/部分完成/受阻）：摘要、状态、关键证据 id、产物/执行 id、未解问题。结果只写入意图 payload 供规划者和恢复流程读取，不会自动生成事实、漏洞或改变意图终态；最终结论仍用 record_fact/report_finding。",
		obj(map[string]any{
			"status":         str("完成度：completed | partial | blocked"),
			"summary":        str("结果摘要（必填）"),
			"evidence_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：关键事实/发现 id"},
			"artifact_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：相关 artifact/execution id"},
			"open_questions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仍未解决/待复核的问题"},
		}, "summary"),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			if t.ownerNode <= 0 {
				return actool.Errorf("submit_task_result: 当前没有运行中的意图"), nil
			}
			var a struct {
				Status        string            `json:"status"`
				Summary       string            `json:"summary"`
				EvidenceIDs   []json.RawMessage `json:"evidence_ids"`
				ArtifactIDs   []json.RawMessage `json:"artifact_ids"`
				OpenQuestions []string          `json:"open_questions"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return actool.Errorf("submit_task_result 参数解析失败: " + err.Error()), nil
			}
			status := strings.ToLower(strings.TrimSpace(a.Status))
			if status == "" {
				status = "completed"
			}
			if status != "completed" && status != "partial" && status != "blocked" {
				return actool.Errorf("submit_task_result: status 必须是 completed/partial/blocked"), nil
			}
			if strings.TrimSpace(a.Summary) == "" {
				return actool.Errorf("submit_task_result: summary 必填"), nil
			}
			res := map[string]any{"status": status, "summary": strings.TrimSpace(a.Summary)}
			if ids := pidList(a.EvidenceIDs); len(ids) > 0 {
				res["evidence_ids"] = ids
			}
			if ids := pidList(a.ArtifactIDs); len(ids) > 0 {
				res["artifact_ids"] = ids
			}
			if len(a.OpenQuestions) > 0 {
				res["open_questions"] = a.OpenQuestions
			}
			if err := t.ts.SetIntentResult(t.ownerNode, res); err != nil {
				return actool.Errorf("submit_task_result: " + err.Error()), nil
			}
			return jsonResult(map[string]any{"intent_id": t.ownerNode, "status": status, "saved": true})
		})
}
