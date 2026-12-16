package agent

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
)

// saveCheckpoint lets a worker persist a small structured handoff/checkpoint on
// its own intent (summary/next steps/open questions/evidence ids). It is
// advisory memory, not a fact or state transition.
func (t *ToolSet) saveCheckpoint() actool.CoreTool {
	return t.writeExpTool("save_checkpoint",
		"给当前意图写一个紧凑的结构化检查点（摘要/下一步/未解问题/关键证据 id），供暂停恢复、上下文压缩或续跑时快速接上。检查点只是你的工作记忆，不会变成事实、漏洞或状态；不限制你的探索方向。",
		obj(map[string]any{
			"summary":        str("当前进展一句话总结"),
			"next_steps":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：下一步打算做什么"},
			"open_questions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：还未验证的问题/阻塞"},
			"evidence_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：关键事实/发现/执行 id"},
		}, "summary"),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			if t.ownerNode <= 0 {
				return actool.Errorf("save_checkpoint: 当前没有运行中的意图"), nil
			}
			var a struct {
				Summary       string            `json:"summary"`
				NextSteps     []string          `json:"next_steps"`
				OpenQuestions []string          `json:"open_questions"`
				EvidenceIDs   []json.RawMessage `json:"evidence_ids"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return actool.Errorf("save_checkpoint 参数解析失败: " + err.Error()), nil
			}
			cp := map[string]any{"summary": strings.TrimSpace(a.Summary)}
			if len(a.NextSteps) > 0 {
				cp["next_steps"] = a.NextSteps
			}
			if len(a.OpenQuestions) > 0 {
				cp["open_questions"] = a.OpenQuestions
			}
			if ids := pidList(a.EvidenceIDs); len(ids) > 0 {
				cp["evidence_ids"] = ids
			}
			if err := t.ts.SetIntentCheckpoint(t.ownerNode, cp); err != nil {
				return actool.Errorf("save_checkpoint: " + err.Error()), nil
			}
			return jsonResult(map[string]any{"intent_id": t.ownerNode, "saved": true, "note": "检查点已写入意图 payload，续跑/恢复时可见。"})
		})
}
