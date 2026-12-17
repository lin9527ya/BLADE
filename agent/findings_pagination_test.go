package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestListFindingsPaginationAndClosedFilter(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions("findings pagination", "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)
	intent, err := ts.AddIntent(map[string]any{"summary": "验证一组漏洞"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	tools := NewToolSet(ts, "work#1")
	tools.SetTaskID(task.ID)

	// Create 5 distinct findings through the real write path.
	for i := 1; i <= 5; i++ {
		body := fmt.Sprintf(`{"vulnclass":"testclass","severity":"medium","summary":"第%d个独立漏洞的唯一描述，用于分页测试","confidence":"medium","intent_id":%d}`, i, intent)
		out := callTool(t, tools.WorkerTools(), "report_finding", body)
		if !contains(out, "finding recorded") {
			t.Fatalf("report %d failed: %s", i, out)
		}
	}

	page1 := callReadJSON(t, tools.listFindings(), `{"limit":2}`).(map[string]any)
	if page1["limit"] != float64(2) || page1["has_more"] != true || page1["total"] != float64(5) {
		t.Fatalf("page1 meta: %#v", page1)
	}
	f1 := page1["findings"].([]any)
	if len(f1) != 2 || page1["next_before"] == nil {
		t.Fatalf("page1 findings/next_before: %#v", page1)
	}
	next := int64(page1["next_before"].(float64))
	page2 := callReadJSON(t, tools.listFindings(), fmt.Sprintf(`{"limit":2,"before":%d}`, next)).(map[string]any)
	f2 := page2["findings"].([]any)
	if len(f2) != 2 || page2["has_more"] != true {
		t.Fatalf("page2: %#v", page2)
	}
	// No overlap across pages and IDs strictly descending.
	prev := int64(f1[1].(map[string]any)["id"].(float64))
	for _, raw := range f2 {
		id := int64(raw.(map[string]any)["id"].(float64))
		if id >= prev {
			t.Fatalf("pagination overlap/order: prev=%d current=%d", prev, id)
		}
		prev = id
	}
	page3 := callReadJSON(t, tools.listFindings(), fmt.Sprintf(`{"limit":2,"before":%d}`, int64(page2["next_before"].(float64)))).(map[string]any)
	if len(page3["findings"].([]any)) != 1 || page3["has_more"] != false {
		t.Fatalf("page3: %#v", page3)
	}

	// Close one finding directly; it must disappear from list_findings and total.
	closedNode := int64(f1[0].(map[string]any)["id"].(float64))
	if _, err := d.Exec(`UPDATE findings SET status='ruled_out' WHERE node_id=$1`, closedNode); err != nil {
		t.Fatal(err)
	}
	after := callReadJSON(t, tools.listFindings(), `{"limit":10}`).(map[string]any)
	if after["total"] != float64(4) {
		t.Fatalf("closed finding still counted: %#v", after)
	}
	for _, raw := range after["findings"].([]any) {
		if int64(raw.(map[string]any)["id"].(float64)) == closedNode {
			t.Fatalf("closed finding still returned: %#v", raw)
		}
	}

	// Default limit is 20 and a long summary is rune-capped.
	longSummary := "这是一个非常长的漏洞摘要，用于验证摘要截断标记是否会出现在分页列表里。" + strings.Repeat("长", 200)
	body := fmt.Sprintf(`{"vulnclass":"testclass","severity":"medium","summary":%q,"confidence":"medium","intent_id":%d}`, longSummary, intent)
	if out := callTool(t, tools.WorkerTools(), "report_finding", body); !contains(out, "finding recorded") {
		t.Fatalf("long summary report failed: %s", out)
	}
	resp := callReadJSON(t, tools.listFindings(), `{}`).(map[string]any)
	found := false
	for _, raw := range resp["findings"].([]any) {
		m := raw.(map[string]any)
		if m["summary_truncated"] == true {
			found = true
			if len([]rune(m["summary"].(string))) > findingSummaryMax+1 {
				t.Fatalf("summary not capped: %d runes", len([]rune(m["summary"].(string))))
			}
		}
	}
	if !found {
		t.Fatal("long summary should carry summary_truncated=true")
	}
}

func TestNodeDetailClipsOversizedPayload(t *testing.T) {
	tools, ts, intent := newToolWorker(t)
	big := make([]byte, 9000)
	for i := range big {
		big[i] = 'a'
	}
	// Add a fact node with a huge payload string directly.
	id, err := ts.AddNode(db.KindFact, map[string]any{
		"summary": "big evidence",
		"detail":  string(big),
		"nested":  map[string]any{"body": string(big)},
	}, 1, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = intent
	out := callReadJSON(t, tools.nodeDetail(), fmt.Sprintf(`{"id":%d}`, id)).(map[string]any)
	raw, _ := json.Marshal(out)
	if !contains(string(raw), "已截断") || !contains(string(raw), "9000 字节") {
		t.Fatalf("node_detail payload not clipped: %s", string(raw)[:min(len(raw), 500)])
	}
	if len(raw) > payloadClipMaxBytes*2+2048 {
		t.Fatalf("clipped node_detail still huge: %d bytes", len(raw))
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
