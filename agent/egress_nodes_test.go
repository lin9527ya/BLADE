package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestListAndSelectEgressNodesTool(t *testing.T) {
	ts := NewToolSet(nil, "test")
	var listedGroup, selectedGroup, selectedNode, selectedReason string
	ts.SetEgressNodesHandler(func(_ context.Context, group string) (EgressNodeCatalog, error) {
		listedGroup = group
		return EgressNodeCatalog{
			Group: "🧭 默认节点", Now: "🇨🇳 Taiwan 01", FallbackGroup: "🧭 默认节点",
			Groups: []string{"🧭 默认节点", "🌏 亚洲节点"},
			Nodes:  []EgressNodeInfo{{Name: "🇨🇳 Taiwan 01", Region: "台湾", Current: true}, {Name: "🇯🇵 Japan 01", Region: "日本"}},
		}, nil
	})
	ts.SetSelectEgressNodeHandler(func(_ context.Context, group, node, reason string) (string, error) {
		selectedGroup, selectedNode, selectedReason = group, node, reason
		return "切换到 " + node, nil
	})

	listRes, err := ts.listEgressNodes().Call(context.Background(), json.RawMessage(`{"group":"🌏 亚洲节点"}`), nil)
	if err != nil || listedGroup != "🌏 亚洲节点" || !strings.Contains(listRes.Flatten(), `"fallback_group":"🧭 默认节点"`) {
		t.Fatalf("list result=%s err=%v listed=%q", listRes.Flatten(), err, listedGroup)
	}
	selRes, err := ts.selectEgressNode().Call(context.Background(), json.RawMessage(`{"node":"🇯🇵 Japan 01","group":"🌏 亚洲节点","reason":"WAF 403"}`), nil)
	if err != nil || !strings.HasPrefix(selRes.Flatten(), "egress node selected:") {
		t.Fatalf("select result=%s err=%v", selRes.Flatten(), err)
	}
	if selectedGroup != "🌏 亚洲节点" || selectedNode != "🇯🇵 Japan 01" || selectedReason != "WAF 403" {
		t.Fatalf("callback args = %q/%q/%q", selectedGroup, selectedNode, selectedReason)
	}
}

func TestSelectEgressNodeToolRequiresReasonAndWiring(t *testing.T) {
	ts := NewToolSet(nil, "test")
	res, err := ts.selectEgressNode().Call(context.Background(), json.RawMessage(`{"node":"A","reason":""}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "reason 必填") {
		t.Fatalf("missing reason: %s %v", res.Flatten(), err)
	}
	ts.SetSelectEgressNodeHandler(func(context.Context, string, string, string) (string, error) { return "", nil })
	res, err = ts.selectEgressNode().Call(context.Background(), json.RawMessage(`{"node":"A","reason":"WAF"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("wired select: %s %v", res.Flatten(), err)
	}
}
