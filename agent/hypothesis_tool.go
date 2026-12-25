package agent

import (
	"context"
	"encoding/json"
	"fmt"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
)

func (t *ToolSet) addHypothesis() actool.CoreTool {
	return t.writeExpTool("add_hypothesis",
		"登记一条**跨意图共享**的可验证工作假设（单条意图内的局部假设直接写在 add_intent.hypothesis 即可，避免双轨重复）。可选把已有 fact/finding 作为 supports/refutes 证据连到假设；假设只是待验证主张，不会自动变成事实或证明目标。",
		obj(map[string]any{
			"summary":      str("一句话假设摘要（必填）"),
			"hypothesis":   str("可选：完整假设描述/预期结果"),
			"supports_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：支持该假设的 fact/finding id"},
			"refutes_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：反驳该假设的 fact/finding id"},
			"asset_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：关联资产 id"},
		}, "summary"),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var a struct {
				Summary     string            `json:"summary"`
				Hypothesis  string            `json:"hypothesis"`
				SupportsIDs []json.RawMessage `json:"supports_ids"`
				RefutesIDs  []json.RawMessage `json:"refutes_ids"`
				AssetIDs    []json.RawMessage `json:"asset_ids"`
			}
			_ = json.Unmarshal(raw, &a)
			if a.Summary == "" {
				return actool.Errorf("summary 必填"), nil
			}
			origin := t.worker
			if origin == "" {
				origin = "planner"
			}
			id, err := t.ts.AddHypothesisFrom(a.Summary, a.Hypothesis, origin, pidList(a.AssetIDs), t.ownerNode)
			if err != nil {
				return actool.Errorf("add_hypothesis: " + err.Error()), nil
			}
			linked := 0
			for _, pair := range []struct {
				rel string
				ids []json.RawMessage
			}{{db.RelSupports, a.SupportsIDs}, {db.RelRefutes, a.RefutesIDs}} {
				ids := pidList(pair.ids)
				if len(ids) == 0 {
					continue
				}
				if err := t.ts.LinkHypothesisEvidence(id, pair.rel, ids); err != nil {
					return actool.Errorf(fmt.Sprintf("假设 #%d 已创建，但关联 %s 证据失败：%v", id, pair.rel, err)), nil
				}
				linked += len(ids)
			}
			return jsonResult(map[string]any{
				"hypothesis_id": id, "linked_evidence": linked,
				"note": "假设已登记；它是待验证主张，不是事实。用 supports/refutes 关系持续收集证据。",
			})
		})
}

func (t *ToolSet) setHypothesisState() actool.CoreTool {
	return t.writeExpTool("set_hypothesis_state",
		"更新假设状态为 open/supported/refuted，并可写明判断依据。状态只是推理层标注，不会自动生成事实或证明目标；证据仍以 supports/refutes 边为准。",
		obj(map[string]any{
			"hypothesis_id": idp("假设节点 id"),
			"state":         str("目标状态：open | supported | refuted"),
			"note":          str("可选：为什么改成这个状态"),
		}, "hypothesis_id", "state"),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var a struct {
				HypothesisID json.RawMessage `json:"hypothesis_id"`
				State        string          `json:"state"`
				Note         string          `json:"note"`
			}
			_ = json.Unmarshal(raw, &a)
			id := pid(a.HypothesisID)
			if id <= 0 {
				return actool.Errorf("hypothesis_id 必填"), nil
			}
			if err := t.ts.SetHypothesisState(id, a.State, a.Note); err != nil {
				return actool.Errorf("set_hypothesis_state: " + err.Error()), nil
			}
			return jsonResult(map[string]any{"hypothesis_id": id, "state": a.State, "note": "状态已更新"})
		})
}
