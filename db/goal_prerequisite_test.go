package db

import "testing"

// A post-step goal (cleanup after access) must be blocked, not starving. The
// gap watcher and scheduler should keep pointing at the prerequisite goal.
func TestGoalPrerequisiteBlocksGapAndCounters(t *testing.T) {
	_, s := intentLeaseFixture(t)
	access, err := s.AddGoal(map[string]any{"text": "获取服务器权限"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	cleanup, err := s.AddGoal(map[string]any{"text": "获取权限后的清理痕迹"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetGoalPrerequisite(cleanup, access); err != nil {
		t.Fatal(err)
	}
	gaps, err := s.OpenGoalGapIDs(16)
	if err != nil {
		t.Fatal(err)
	}
	if containsID(gaps, cleanup) || !containsID(gaps, access) {
		t.Fatalf("gaps=%v: cleanup must be blocked, access must be visible", gaps)
	}
	blocked, err := s.OpenBlockedGoalIDs(16)
	if err != nil || len(blocked) != 1 || blocked[0] != cleanup {
		t.Fatalf("blocked=%v err=%v", blocked, err)
	}
	m, err := s.GoalOpenPrerequisites([]int64{cleanup})
	if err != nil || len(m[cleanup]) != 1 || m[cleanup][0] != access {
		t.Fatalf("prereqs=%v err=%v", m, err)
	}
	if n, err := s.CountStarvingGoals(); err != nil || n != 1 {
		t.Fatalf("starving count=%d err=%v", n, err)
	}
	if n, err := s.CountOpenGoalsWithoutLiveIntent(); err != nil || n != 1 {
		t.Fatalf("no-live count=%d err=%v", n, err)
	}
	if d := mustDrift(t, s, cleanup); !d.Blocked || d.NoLive {
		t.Fatalf("cleanup drift=%+v, want blocked and not no-live", d)
	}
	board, err := s.GoalBoardFor(t.Context(), cleanup, 20)
	if err != nil || board == nil || board.Ready || len(board.BlockedBy) != 1 || board.BlockedBy[0] != access {
		t.Fatalf("board=%+v err=%v", board, err)
	}

	// Cycles are rejected; removing the edge makes cleanup a gap again.
	if err := s.SetGoalPrerequisite(access, cleanup); err == nil {
		t.Fatal("cycle must be rejected")
	}
	if err := s.DropGoalPrerequisite(cleanup, access); err != nil {
		t.Fatal(err)
	}
	gaps, err = s.OpenGoalGapIDs(16)
	if err != nil || !containsID(gaps, cleanup) {
		t.Fatalf("after drop gaps=%v err=%v", gaps, err)
	}
}

func mustDrift(t *testing.T, s *ExplorationStore, goal int64) GoalDrift {
	t.Helper()
	m, err := s.GoalDriftFor([]int64{goal})
	if err != nil {
		t.Fatal(err)
	}
	return m[goal]
}
