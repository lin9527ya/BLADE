package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
)

// rotate_egress 是「确认出口 IP 被 WAF 封禁」时的受控出口切换：调 Clash 外部控制器，
// 在同一 Selector 组里换一个非 DIRECT 节点，并验证新出口 IP 确实变化。
// 它不用于绕过授权边界，也不会退回直连（服务端在无法验证新出口时拒绝切换）。
func (t *ToolSet) rotateEgressTool() actool.CoreTool {
	return writeTool("rotate_egress",
		"当确认**当前出口 IP 被目标 WAF 封禁**时调用：切换 Clash 出口节点并验证新出口 IP。\n"+
			"只在有 WAF 证据时用（连续 403/429/挑战页/厂商拦截页）；普通鉴权失败、目标故障、参数错误都不算。\n"+
			"切换只会在 Clash 的 Selector 组内选非 DIRECT 节点，服务端验证出口 IP 变化；不配置/失败时不会直连。\n"+
			"切完先做一次最小请求复测；仍被拦就停这条方向换入口，不要重放同一 payload。",
		obj(map[string]any{
			"reason": str("【必填】为什么判定是出口 IP 被封：目标、现象（403/429/挑战页/厂商指纹）、已排除目标自身故障"),
		}, "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(in, &a)
			reason := strings.TrimSpace(a.Reason)
			if reason == "" {
				return actool.Errorf("reason 必填：写明目标、拦截现象、为什么判断是出口 IP 被封"), nil
			}
			if t.rotateEgressFn == nil {
				return actool.Errorf("出口切换未配置：请先在系统设置 → 网络与代理 → Clash 出口切换里填写控制器地址与代理组"), nil
			}
			msg, err := t.rotateEgressFn(reason)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("出口切换失败：%v", err)), nil
			}
			return actool.Text("egress rotated: " + msg), nil
		})
}

// EgressNodeInfo 是一个可指定切换的 Clash 安全叶子节点。
type EgressNodeInfo struct {
	Name    string `json:"name"`
	Type    string `json:"type,omitempty"`
	Region  string `json:"region,omitempty"`
	DelayMS int    `json:"delay_ms,omitempty"`
	Current bool   `json:"current,omitempty"`
}

// EgressNodeCatalog 是 Agent 可见的任务出口目录：当前任务绑定组 + 默认回退组。
type EgressNodeCatalog struct {
	Group         string           `json:"group"`
	Now           string           `json:"now,omitempty"`
	Groups        []string         `json:"groups,omitempty"`
	FallbackGroup string           `json:"fallback_group,omitempty"`
	Nodes         []EgressNodeInfo `json:"nodes"`
}

// EgressNodesFunc lists safe leaf nodes for a task-bound group (or fallback).
type EgressNodesFunc func(ctx context.Context, group string) (EgressNodeCatalog, error)

// SelectEgressNodeFunc switches a task-bound group to an exact leaf node.
type SelectEgressNodeFunc func(ctx context.Context, group, node, reason string) (string, error)

func (t *ToolSet) SetEgressNodesHandler(fn EgressNodesFunc) { t.egressNodesFn = fn }

func (t *ToolSet) SetSelectEgressNodeHandler(fn SelectEgressNodeFunc) { t.selectEgressNodeFn = fn }

// listEgressNodes 让 Agent 像看 Clash 节点列表一样，查看当前任务组和默认回退组的安全叶子节点。
func (t *ToolSet) listEgressNodes() actool.CoreTool {
	return readTool("list_egress_nodes",
		"查看当前任务绑定的 Clash Selector 组有哪些安全叶子节点（含地区、延迟、当前节点），以及默认回退组名。\n"+
			"可选 group 参数用于查看默认回退组；只返回服务端允许该任务访问的组。切换节点用 select_egress_node。",
		obj(map[string]any{
			"group": str("可选：要查看的组名；留空 = 当前任务绑定的组。默认回退组名见返回的 fallback_group。"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if t.egressNodesFn == nil {
				return actool.Errorf("出口节点目录未配置：请先在系统设置 → 网络与代理 → Clash 出口切换里配置 Clash 控制器"), nil
			}
			var a struct {
				Group string `json:"group"`
			}
			_ = json.Unmarshal(in, &a)
			cat, err := t.egressNodesFn(ctx, strings.TrimSpace(a.Group))
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(cat)
		})
}

// selectEgressNode 直接切换到指定叶子节点，而不是随机轮换。
func (t *ToolSet) selectEgressNode() actool.CoreTool {
	return writeTool("select_egress_node",
		"当已确认当前出口 IP 被目标 WAF 封禁、且已用 list_egress_nodes 选中一个具体安全节点时调用：直接切换 Clash Selector 到该节点并验证出口 IP。\n"+
			"只允许切当前任务绑定组或默认回退组里的安全叶子节点；DIRECT/REJECT/嵌套组会被拒绝，绝不直连。\n"+
			"如果当前任务组的所有安全节点都绕不过 WAF，可先用 list_egress_nodes 查看 fallback_group，再指定默认组里的节点；服务端会把任务切到默认回退组。\n"+
			"reason 必填，写明目标、WAF 现象和已排除目标自身故障。切换后先用最小请求复测，仍被拦就换入口，不要重放同一 payload。",
		obj(map[string]any{
			"node":   str("【必填】要切换到的 Clash 叶子节点名（来自 list_egress_nodes 的 nodes[].name）"),
			"group":  str("可选：节点所在组；留空先查当前任务组，找不到再查默认回退组。只允许任务组或默认回退组。"),
			"reason": str("【必填】为什么切换到该节点：目标、403/429/挑战页等 WAF 现象、已排除目标自身故障"),
		}, "node", "reason"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Node   string `json:"node"`
				Group  string `json:"group"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			node, reason := strings.TrimSpace(a.Node), strings.TrimSpace(a.Reason)
			if node == "" {
				return actool.Errorf("node 必填：请填 list_egress_nodes 返回的节点名"), nil
			}
			if reason == "" {
				return actool.Errorf("reason 必填：写明目标、WAF 现象和为什么判断是出口 IP 被封"), nil
			}
			if t.selectEgressNodeFn == nil {
				return actool.Errorf("出口节点切换未配置：请先在系统设置 → 网络与代理 → Clash 出口切换里配置 Clash 控制器"), nil
			}
			msg, err := t.selectEgressNodeFn(ctx, strings.TrimSpace(a.Group), node, reason)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("指定节点切换失败：%v", err)), nil
			}
			return actool.Text("egress node selected: " + msg), nil
		})
}
