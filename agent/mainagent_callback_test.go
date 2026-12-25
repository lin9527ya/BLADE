package agent

import (
	"strconv"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestMainAgentAddIntentStampsCallbackAndDedupAttachesSeg(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTask("main-cb-agent", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)

	// 1. Planner add_intent does NOT stamp main_seg.
	plannerTools := NewToolSet(ts, "planner")
	outP := callTool(t, plannerTools.PlannerTools(), "add_intent", `{"summary":"测试 /api/users 接口越权","route":"api-users"}`)
	if !strings.HasPrefix(outP, "intent created: ") {
		t.Fatalf("planner add_intent failed: %s", outP)
	}
	pID := lootNodeID(t, outP)
	pNode, _ := ts.GetNode(pID)
	if _, ok := db.IntentMainCallbackSeg(pNode); ok {
		t.Fatalf("planner-created intent must not carry main_seg: %s", string(pNode.Payload))
	}

	// 2. MainAgent add_intent on seg=3 stamps origin="mainagent", dispatched_by="mainagent", main_seg=3.
	mainTools := NewToolSet(ts, "human")
	mainTools.SetMainSessionSeg(3)
	outM := callTool(t, mainTools.MainAgentTools(), "add_intent", `{"summary":"测试 /admin/login 绕过","route":"admin-login"}`)
	if !strings.HasPrefix(outM, "intent created: ") {
		t.Fatalf("mainagent add_intent failed: %s", outM)
	}
	mID := lootNodeID(t, outM)
	mNode, _ := ts.GetNode(mID)
	if mNode.Origin != db.IntentDispatchedByMainAgent {
		t.Fatalf("origin=%q, want %q", mNode.Origin, db.IntentDispatchedByMainAgent)
	}
	if seg, ok := db.IntentMainCallbackSeg(mNode); !ok || seg != 3 {
		t.Fatalf("expected seg=3 ok=true, got seg=%d ok=%v payload=%s", seg, ok, string(mNode.Payload))
	}

	// 3. MainAgent add_intent that deduplicates onto the existing Planner intent #pID attaches seg=3!
	outDup := callTool(t, mainTools.MainAgentTools(), "add_intent", `{"summary":"测试 /api/users 接口越权","route":"api-users"}`)
	if !strings.Contains(outDup, "intent created: "+strconv.FormatInt(pID, 10)) {
		t.Fatalf("expected dedup onto #%d, got: %s", pID, outDup)
	}
	pNodeAfter, _ := ts.GetNode(pID)
	if seg, ok := db.IntentMainCallbackSeg(pNodeAfter); !ok || seg != 3 {
		t.Fatalf("deduped intent must inherit main_seg=3 callback, got seg=%d ok=%v payload=%s", seg, ok, string(pNodeAfter.Payload))
	}

	// 4. formatMainAgentHumanSteer preserves Worker auto-callback prefix verbatim.
	cbMsg := "【Worker 探索结果自动回传】测试摘要"
	if got := formatMainAgentHumanSteer(cbMsg); got != cbMsg {
		t.Fatalf("worker callback should not be re-wrapped as operator steer: %q", got)
	}
}
