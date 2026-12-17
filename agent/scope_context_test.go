package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestScopeViolationBlock(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions("scope-block", "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)
	now := time.Now()
	if got := scopeViolationBlock(ts, task.ID, now); got != "" {
		t.Fatalf("zero violations should emit nothing: %s", got)
	}
	if err := d.RecordScopeViolation(context.Background(), task.ID, "scope_gate", "evil.example", "decision=deny"); err != nil {
		t.Fatal(err)
	}
	got := scopeViolationBlock(ts, task.ID, now)
	if !strings.Contains(got, "【越界台账】") || !strings.Contains(got, "1 次越界尝试") {
		t.Fatalf("violation block missing count: %s", got)
	}
	// Older than 24h is ignored.
	if _, err := d.Exec(`UPDATE scope_violations SET created_at=now()-interval '25 hours' WHERE task_id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}
	if got := scopeViolationBlock(ts, task.ID, now); got != "" {
		t.Fatalf("old violation should not emit block: %s", got)
	}
}

func TestListTaskScopeTool(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions("list-scope-tool", "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	assets := d.Assets()
	if _, err := assets.AddAgentScope(task.ID, "root_domain", fmt.Sprintf("scope-tool-%d.example", task.ID), "test", "manual"); err != nil {
		t.Fatal(err)
	}
	tools := NewToolSet(d.Exploration(task.ExplorationID), "worker")
	tools.SetTaskID(task.ID)
	tools.SetAssetStore(assets, d.Companies())
	out := callReadJSON(t, tools.listTaskScope(), `{}`).(map[string]any)
	if out["policy"] == nil || out["note"] == nil {
		t.Fatalf("missing policy/note: %#v", out)
	}
	scope, _ := out["scope"].([]any)
	if len(scope) != 1 {
		t.Fatalf("want 1 scope row, got %#v", out["scope"])
	}
	row := scope[0].(map[string]any)
	if row["kind"] != "root_domain" || !strings.Contains(fmt.Sprint(row["domain"]), "scope-tool") {
		t.Fatalf("unexpected scope row: %#v", row)
	}
	// The tool must be present on planner/worker/main surfaces.
	found := map[string]bool{}
	for _, tl := range append(append(tools.PlannerTools(), tools.WorkerTools()...), tools.MainAgentTools()...) {
		if tl.Name() == "list_task_scope" {
			found["all"] = true
		}
	}
	if !found["all"] {
		t.Fatal("list_task_scope missing from tool surfaces")
	}
	// Calling without task context returns a readable error, not a panic.
	bare := NewToolSet(nil, "worker")
	raw, _ := json.Marshal(map[string]any{})
	res, err := bare.listTaskScope().Call(context.Background(), raw, nil)
	if err != nil || !strings.Contains(res.Flatten(), "需要任务上下文") {
		t.Fatalf("bare call error=%v result=%q", err, res.Flatten())
	}
}
