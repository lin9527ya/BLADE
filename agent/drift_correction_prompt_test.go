package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestDriftCorrectionTriggerRendersActionableDirective(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("drift-prompt-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	text := renderTriggers(ts, []TriggerEvent{{
		Kind:   "drift_correction",
		Detail: "goal-7「获取服务器权限」info/surface=11，medium finding=2，access/credential/foothold 事实=0",
	}})
	if !strings.Contains(text, "goal-7") {
		t.Fatalf("drift trigger must carry the assessment detail:\n%s", text)
	}
}

func TestGoalGapNoteContrastsInfoWithCapability(t *testing.T) {
	// Lean Autonomy Kernel: renderGoalGapNote intentionally returns "" to avoid
	// prescriptive scolding; objective goal/evidence state lives in the blackboard.
	note := renderGoalGapNote(map[string]any{
		"frontier_budget": map[string]any{
			"capability_bottleneck": true,
			"capability_info":       9,
			"capability_access":     0,
			"capability_credential": 0,
			"capability_foothold":   0,
		},
	})
	if note != "" {
		t.Fatalf("expected empty goal-gap note under Lean Autonomy Kernel, got:\n%s", note)
	}
}
