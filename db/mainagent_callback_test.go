package db

import (
	"context"
	"strings"
	"testing"
)

func TestMainAgentIntentCallbackMetadataAndZeroSecretDigest(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	task, err := d.CreateTask("main-cb-db", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)

	// Planner-origin intent must NOT match MainAgent callback.
	pID, err := ts.AddIntent(map[string]any{"summary": "planner branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	pNode, _ := ts.GetNode(pID)
	if _, ok := IntentMainCallbackSeg(pNode); ok {
		t.Fatalf("planner intent must not trigger MainAgent callback: %+v", pNode)
	}

	// Attaching MainAgent callback (dedup merge path) stamps dispatched_by & main_seg.
	if err := ts.AttachIntentMainCallback(pID, 2); err != nil {
		t.Fatal(err)
	}
	pNode, _ = ts.GetNode(pID)
	if seg, ok := IntentMainCallbackSeg(pNode); !ok || seg != 2 {
		t.Fatalf("expected seg=2 ok=true after AttachIntentMainCallback, got seg=%d ok=%v", seg, ok)
	}

	// Add a yielded credential (with a secret that MUST NEVER appear in the digest) + result + activity.
	const secret = "SuperSecretToken-99999"
	credID, err := ts.AddNode(KindCredential, map[string]any{
		"summary":  "admin cookie discovered",
		"kind":     "cookie",
		"username": "root_admin",
		"secret":   secret,
	}, 8, StateLootActive, "work#1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,$3,$4)`,
		ts.ID(), pID, RelYields, credID); err != nil {
		t.Fatal(err)
	}
	if err := ts.SetIntentResult(pID, map[string]any{
		"status":         "completed",
		"summary":        "验证完成并发现管理员会话",
		"open_questions": []string{"是否能访问 /admin/export"},
	}); err != nil {
		t.Fatal(err)
	}
	nid := pID
	if _, err := ts.AppendActivity(Activity{
		NodeID:  &nid,
		Worker:  "work#1",
		Kind:    "result",
		Summary: "探索完成",
		Detail:  "最终核实：管理员 cookie 有效",
	}); err != nil {
		t.Fatal(err)
	}

	digest, err := ts.BuildIntentCallbackDigest(context.Background(), pID, "done")
	if err != nil {
		t.Fatal(err)
	}
	if digest.IntentID != pID || digest.State != "done" || digest.ResultSummary != "验证完成并发现管理员会话" {
		t.Fatalf("unexpected digest: %+v", digest)
	}
	if len(digest.Yields) != 1 || digest.Yields[0].ID != credID || !strings.Contains(digest.Yields[0].Detail, "root_admin") {
		t.Fatalf("unexpected yields: %+v", digest.Yields)
	}
	if strings.Contains(digest.Yields[0].Detail, secret) || strings.Contains(digest.Yields[0].Summary, secret) {
		t.Fatalf("credential secret leaked into callback digest: %+v", digest.Yields[0])
	}
	if !strings.Contains(digest.FinalWorkerText, "管理员 cookie 有效") {
		t.Fatalf("missing final worker text: %q", digest.FinalWorkerText)
	}
}
