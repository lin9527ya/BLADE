package agent

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestConcludeIntentSyncsStructuredResultAndHypothesisLineage(t *testing.T) {
	tools, ts, intent := newToolWorker(t)
	tools.SetOwnerIntent(intent)

	// Worker-created hypothesis records worker origin and yields edge from intent.
	hypOut := callTool(t, tools.WorkerTools(), "add_hypothesis",
		`{"summary":"JWT secret may be weak","hypothesis":"HS256 default key"}`)
	var hypRes struct {
		HypothesisID int64 `json:"hypothesis_id"`
	}
	if err := json.Unmarshal([]byte(hypOut), &hypRes); err != nil || hypRes.HypothesisID <= 0 {
		t.Fatalf("add_hypothesis failed: %s (err=%v)", hypOut, err)
	}
	hypNode, err := ts.GetNode(hypRes.HypothesisID)
	if err != nil || hypNode == nil || hypNode.Origin != "work#1" {
		t.Fatalf("expected worker origin work#1, got %+v (err=%v)", hypNode, err)
	}
	edges, err := ts.Edges(100)
	if err != nil {
		t.Fatal(err)
	}
	foundYield := false
	for _, e := range edges {
		if e.From == intent && e.To == hypRes.HypothesisID && e.Rel == db.RelYields {
			foundYield = true
			break
		}
	}
	if !foundYield {
		t.Fatalf("expected intent #%d --yields--> hypothesis #%d edge", intent, hypRes.HypothesisID)
	}

	// Simulate one tool activity so negative outcome passes the evidence gate.
	nid := intent
	if _, err := ts.AppendActivity(db.Activity{NodeID: &nid, Worker: "work#1", Kind: "tool_result", Tool: "Bash", Summary: "checked"}); err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.WorkerTools(), "conclude_intent",
		`{"outcome":"negative","note":"返回 403 且参数类型强校验","evidence_ids":[`+strconv.FormatInt(hypRes.HypothesisID, 10)+`],"open_questions":["高权限账号下待复测"]}`)
	if !strings.Contains(out, "语义终态 negative") {
		t.Fatalf("unexpected conclude_intent output: %s", out)
	}
	node, err := ts.GetNode(intent)
	if err != nil || node == nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(node.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	res, ok := payload["result"].(map[string]any)
	if !ok {
		t.Fatalf("expected conclude_intent to persist structured payload.result, got %v", payload)
	}
	if res["status"] != "completed" || res["summary"] != "返回 403 且参数类型强校验" {
		t.Fatalf("unexpected persisted result: %+v", res)
	}
}
