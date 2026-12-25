package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestSimilarFinding(t *testing.T) {
	prior := []db.SimilarFinding{
		{NodeID: 11, Summary: "用户 id 参数存在 SQL 注入，可读取任意数据", AssetIDs: []int64{7}},
		{NodeID: 12, Summary: "登录处存在反射型 XSS", AssetIDs: []int64{8}},
	}
	if id, _ := similarFinding("用户 id 参数存在SQL注入，可读取任意数据！", []int64{7}, prior); id != 11 {
		t.Fatalf("同资产同摘要（标点/空格差异）应判重复，got %d", id)
	}
	if id, _ := similarFinding("用户 id 参数存在 SQL 注入，可读取任意数据", []int64{99}, prior); id != 0 {
		t.Fatal("资产不同不应判重复")
	}
	if id, _ := similarFinding("完全不同的漏洞：命令执行", []int64{7}, prior); id != 0 {
		t.Fatal("摘要不同不应判重复")
	}
	if id, _ := similarFinding("短", []int64{7}, prior); id != 0 {
		t.Fatal("过短摘要没有判别力，不应判重复")
	}
}

// 重复 report_finding 应被拒收并指回已有条目，而不是造出两条同名漏洞。
func TestReportFindingRejectsDuplicate(t *testing.T) {
	tools, _, intent := newToolWorker(t)
	body := fmt.Sprintf(`{"vulnclass":"sqli","severity":"medium","summary":"用户 id 参数存在 SQL 注入，可读取任意数据","confidence":"medium","intent_id":%d}`, intent)
	out := callTool(t, tools.WorkerTools(), "report_finding", body)
	if !strings.Contains(out, "finding recorded") {
		t.Fatalf("首次登记应成功：%s", out)
	}
	out = callTool(t, tools.WorkerTools(), "report_finding", body)
	if !strings.Contains(out, "已存在高度相似的漏洞") || !strings.Contains(out, "merge_findings") {
		t.Fatalf("重复登记应被拒并指向合并工具：%s", out)
	}
}

func TestReportFindingInheritsIntentAssetIDsWhenOmitted(t *testing.T) {
	tools, st, _ := newToolWorker(t)
	d := testDB(t)
	defer d.Close()
	aid, err := d.Assets().UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://inherit-asset.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM assets WHERE id=$1`, aid) })

	anchoredIntent, err := st.AddIntentGraph(map[string]any{
		"summary":   "anchored intent for finding inheritance",
		"asset_ids": []int64{aid},
	}, 7, []int64{aid}, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetNodeState(anchoredIntent, "running"); err != nil {
		t.Fatal(err)
	}
	tools.SetOwnerNode(anchoredIntent)

	// Omit asset_ids in report_finding -> must inherit [aid] from anchoredIntent.
	body := fmt.Sprintf(`{"vulnclass":"idor","severity":"medium","summary":"未传 asset_ids 应继承意图锚点资产","confidence":"high","evidence":"GET /api/messages/1 -> 200","intent_id":%d}`, anchoredIntent)
	out := callTool(t, tools.WorkerTools(), "report_finding", body)
	if !strings.Contains(out, "finding recorded") {
		t.Fatalf("expected finding recorded, got: %s", out)
	}
	findings, err := st.ActiveFindingsByClass("idor", 10)
	if err != nil || len(findings) == 0 {
		t.Fatalf("expected active idor finding, got %+v err=%v", findings, err)
	}
	found := false
	for _, f := range findings {
		for _, id := range f.AssetIDs {
			if id == aid {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected finding to inherit asset_id=%d from intent #%d, got findings=%+v", aid, anchoredIntent, findings)
	}
}
