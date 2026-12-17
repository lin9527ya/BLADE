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
	for _, want := range []string{
		"偏离纠偏", "reprioritize_intents", "access/credential/foothold",
		"能力链前置", "park/retire", "abandon_goal",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("drift trigger missing %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "goal-7") {
		t.Fatalf("drift trigger must carry the assessment detail:\n%s", text)
	}
}

func TestGoalGapNoteContrastsInfoWithCapability(t *testing.T) {
	note := renderGoalGapNote(map[string]any{
		"frontier_budget": map[string]any{
			"capability_bottleneck": true,
			"capability_info":       9,
			"capability_access":     0,
			"capability_credential": 0,
			"capability_foothold":   0,
		},
	})
	for _, want := range []string{"已有 9 条 info/surface", "合计 0 条", "信息量不是进展"} {
		if !strings.Contains(note, want) {
			t.Fatalf("goal-gap note missing %q:\n%s", want, note)
		}
	}
}
