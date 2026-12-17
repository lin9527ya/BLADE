package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestReportFindingReturnsMergeCandidates(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions("merge candidates", "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)
	intent, err := ts.AddIntent(map[string]any{"summary": "验证漏洞"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	assets := d.Assets()
	assetID, err := assets.UpsertRootDomain(db.UpsertRootDomainReq{Domain: fmt.Sprintf("merge-cand-%d.invalid", task.ID)})
	if err != nil {
		t.Fatal(err)
	}
	tools := NewToolSet(ts, "work#1")
	tools.SetTaskID(task.ID)
	tools.SetAssetStore(assets, d.Companies())

	first := fmt.Sprintf(`{"vulnclass":"sqli","severity":"medium","summary":"登录接口 id 参数存在 SQL 注入风险，可读取数据","confidence":"medium","intent_id":%d,"asset_ids":[%d]}`, intent, assetID)
	out1 := callTool(t, tools.WorkerTools(), "report_finding", first)
	if !strings.Contains(out1, "finding recorded") {
		t.Fatalf("first report failed: %s", out1)
	}
	if strings.Contains(out1, "merge_candidates") {
		t.Fatalf("first report should have no candidates: %s", out1)
	}

	second := fmt.Sprintf(`{"vulnclass":"sqli","severity":"medium","summary":"订单查询接口存在 SQL 注入，可读取数据","confidence":"medium","intent_id":%d,"asset_ids":[%d]}`, intent, assetID)
	out2 := callTool(t, tools.WorkerTools(), "report_finding", second)
	if !strings.Contains(out2, "finding recorded") {
		t.Fatalf("second report failed: %s", out2)
	}
	if !strings.Contains(out2, "merge_candidates") || !strings.Contains(out2, "可能重复") {
		t.Fatalf("second report missing merge candidate receipt: %s", out2)
	}
	// Parse the JSON payload line after "finding recorded: N".
	lines := strings.SplitN(out2, "\n", 3)
	if len(lines) < 2 {
		t.Fatalf("unexpected output: %s", out2)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &res); err != nil {
		t.Fatalf("decode result: %v (%s)", err, lines[1])
	}
	cands, _ := res["merge_candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("want 1 merge candidate, got %#v", res["merge_candidates"])
	}
	c := cands[0].(map[string]any)
	if c["finding_node_id"] == nil || c["finding_id"] == nil {
		t.Fatalf("candidate missing ids: %#v", c)
	}

	// Different asset → no candidate.
	otherAsset, err := assets.UpsertRootDomain(db.UpsertRootDomainReq{Domain: fmt.Sprintf("merge-other-%d.invalid", task.ID)})
	if err != nil {
		t.Fatal(err)
	}
	third := fmt.Sprintf(`{"vulnclass":"sqli","severity":"medium","summary":"另一个主机登录接口存在 SQL 注入风险，可读取数据","confidence":"medium","intent_id":%d,"asset_ids":[%d]}`, intent, otherAsset)
	out3 := callTool(t, tools.WorkerTools(), "report_finding", third)
	if strings.Contains(out3, "merge_candidates") {
		t.Fatalf("different asset should not produce candidates: %s", out3)
	}

	// Same class + same asset but different vulnclass? Covered by query; no-asset report no candidates.
	noAsset := fmt.Sprintf(`{"vulnclass":"sqli","severity":"medium","summary":"无资产标注的 SQL 注入漏洞描述","confidence":"medium","intent_id":%d}`, intent)
	out4 := callTool(t, tools.WorkerTools(), "report_finding", noAsset)
	if strings.Contains(out4, "merge_candidates") {
		t.Fatalf("no-asset report should not guess candidates: %s", out4)
	}
}
