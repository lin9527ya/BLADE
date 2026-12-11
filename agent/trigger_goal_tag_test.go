package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// TestRenderTriggersTagsGoalOwnership: each intent-scoped line must say which
// open goal it serves, so an off-goal lead cannot read like goal work.
func TestRenderTriggersTagsGoalOwnership(t *testing.T) {
	tools, ts, _ := newToolWorker(t)
	_ = tools
	goal, err := ts.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	linked, err := ts.AddIntent(map[string]any{"summary": "goal branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goal, db.RelSpawns, linked); err != nil {
		t.Fatal(err)
	}
	drift, err := ts.AddIntent(map[string]any{"summary": "drift branch"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	out := renderTriggers(ts, []TriggerEvent{
		{Kind: "done", IntentID: linked, State: "negative"},
		{Kind: "done", IntentID: drift, State: "negative"},
	})
	if !strings.Contains(out, "[goal-"+fmt.Sprint(goal)) {
		t.Fatalf("goal-linked trigger missing goal tag: %s", out)
	}
	if !strings.Contains(out, "[未绑定目标] ") {
		t.Fatalf("drift trigger missing 未绑定目标 tag: %s", out)
	}
}
