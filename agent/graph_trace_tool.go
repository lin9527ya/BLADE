package agent

import (
	"context"
	"encoding/json"

	actool "github.com/lin9527ya/Norma/tool"
)

// graphTrace is a bounded causal-chain lookup: evidence -> finding/hypothesis
// -> goal, lineage, contradictions and supersedes links. It is read-only and
// does not change any state.
func (t *ToolSet) graphTrace() actool.CoreTool {
	return t.readExpTool("graph_trace",
		"从某个黑板节点出发做有界因果链追踪（默认 2 跳、最多 4 跳、最多 100 节点）：返回节点 id/kind/state/摘要和它们之间的边（derived_from/yields/proves/supports/refutes/contradicts/supersedes 等）。用于核对证据链、假设支持和目标证明来源，只读，不改变图。",
		obj(map[string]any{
			"node_id": idp("起点节点 id（必填）"),
			"depth":   intp("可选：追踪跳数，默认 2，最大 4"),
		}, "node_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("graph_trace 需要任务上下文"), nil
			}
			var a struct {
				NodeID json.RawMessage `json:"node_id"`
				Depth  int             `json:"depth"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.NodeID)
			if id <= 0 {
				return actool.Errorf("node_id 必填"), nil
			}
			tr, err := t.ts.TraceGraph(id, a.Depth)
			if err != nil {
				return actool.Errorf("graph_trace: " + err.Error()), nil
			}
			nodes := make([]map[string]any, 0, len(tr.Nodes))
			for _, n := range tr.Nodes {
				nodes = append(nodes, map[string]any{
					"id": n.ID, "kind": n.Kind, "state": n.State,
					"summary": clipLine(n.Summary, 200), "depth": n.Depth,
				})
			}
			edges := make([]map[string]any, 0, len(tr.Edges))
			for _, e := range tr.Edges {
				edges = append(edges, map[string]any{"from": e.From, "rel": e.Rel, "to": e.To})
			}
			out := map[string]any{"focus_id": tr.FocusID, "nodes": nodes, "edges": edges}
			if tr.Truncated {
				out["truncated"] = true
			}
			return jsonResult(out)
		})
}
