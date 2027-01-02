package agent

import (
	"fmt"
	"strings"
	"testing"
)

func TestSetGoalPrerequisiteBlocksPlaceholderIntents(t *testing.T) {
	tools, _, _ := newToolWorker(t)
	access, err := tools.addOneGoal(goalItem{Text: "获取服务器权限"})
	if err != nil {
		t.Fatal(err)
	}
	cleanup, err := tools.addOneGoal(goalItem{Text: "获取权限后的清理痕迹"})
	if err != nil {
		t.Fatal(err)
	}
	out := callTool(t, tools.PlannerTools(), "set_goal_prerequisite",
		fmt.Sprintf(`{"goal_id":%d,"prerequisite_goal_id":%d}`, cleanup, access))
	if !strings.Contains(out, "goal prerequisite set") {
		t.Fatalf("set prerequisite: %s", out)
	}
	prereq, err := tools.ts.GoalOpenPrerequisite(cleanup)
	if err != nil || prereq != access {
		t.Fatalf("GoalOpenPrerequisite=%d err=%v want %d", prereq, err, access)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent",
		fmt.Sprintf(`{"summary":"测试 /admin 的权限提升","goal_id":%d}`, access))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("prerequisite goal should accept work: %s", out)
	}
	out = callTool(t, tools.PlannerTools(), "set_goal_prerequisite",
		fmt.Sprintf(`{"goal_id":%d,"prerequisite_goal_id":%d,"action":"remove"}`, cleanup, access))
	if !strings.Contains(out, "goal prerequisite removed") {
		t.Fatalf("remove prerequisite: %s", out)
	}
	prereqAfter, err := tools.ts.GoalOpenPrerequisite(cleanup)
	if err != nil || prereqAfter != 0 {
		t.Fatalf("after removal GoalOpenPrerequisite=%d err=%v want 0", prereqAfter, err)
	}
	out = callTool(t, tools.PlannerTools(), "add_intent",
		fmt.Sprintf(`{"summary":"清理落地文件","goal_id":%d}`, cleanup))
	if !strings.HasPrefix(out, "intent created: ") {
		t.Fatalf("after removal cleanup should accept work: %s", out)
	}
}
