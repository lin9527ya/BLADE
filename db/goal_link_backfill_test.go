package db

import (
	"strings"
	"testing"
)

// TestBackfillGoalLinkVerifiedStampsLegacyIntents: legacy intents predate the
// host check, so without a backfill they all keep the +2 goal tier for free.
// The backfill must stamp the same verdict the creation-time check would give,
// and must be idempotent.
func TestBackfillGoalLinkVerifiedStampsLegacyIntents(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	branch, err := s.AddIntent(map[string]any{"summary": "目标分支"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, branch); err != nil {
		t.Fatal(err)
	}
	branchFact, err := s.AddFactGraph(map[string]any{"summary": "分支事实"}, "worker", nil, branch, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy verified: linked through a branch fact, no flag yet.
	linked, err := s.AddIntent(map[string]any{"summary": "legacy 已验证", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(branchFact, RelYields, linked); err != nil {
		t.Fatal(err)
	}
	// Legacy unverified: carries goal_id but nothing connects it.
	loose, err := s.AddIntent(map[string]any{"summary": "legacy 贴标签", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.BackfillGoalLinkVerified(t.Context())
	if err != nil || n != 2 {
		t.Fatalf("backfill stamped=%d err=%v want 2", n, err)
	}
	for _, tc := range []struct {
		id   int64
		want string
	}{{linked, "true"}, {loose, "false"}} {
		var v string
		if err := s.db.QueryRow(`SELECT COALESCE(payload->>'goal_link_verified','') FROM exploration_nodes WHERE id=$1`, tc.id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v != tc.want {
			t.Fatalf("intent %d goal_link_verified=%q want %q", tc.id, v, tc.want)
		}
	}
	// Idempotent: second run stamps nothing.
	if n, err := s.BackfillGoalLinkVerified(t.Context()); err != nil || n != 0 {
		t.Fatalf("second backfill stamped=%d err=%v want 0", n, err)
	}
}

// TestGoalBoardTrimsOversizedText: the board is a window, not the graph. A goal
// with an enormous text plus many intents must not produce an unbounded result.
func TestGoalBoardTrimsOversizedText(t *testing.T) {
	d, s := intentLeaseFixture(t)
	_ = d
	longText := strings.Repeat("目标说明", 500) // ~2000 runes
	goal, err := s.AddGoal(map[string]any{"text": longText, "acceptance": longText}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if _, err := s.AddIntent(map[string]any{
			"summary": strings.Repeat("很长很长的方向描述", 40), "goal_id": goal,
		}, 5, nil, "planner"); err != nil {
			t.Fatal(err)
		}
	}
	b, err := s.GoalBoardFor(t.Context(), goal, 20)
	if err != nil || b == nil {
		t.Fatalf("board: %v %v", b, err)
	}
	if len([]rune(b.Text)) > goalBoardMaxTextRunes+1 || len([]rune(b.Acceptance)) > goalBoardMaxTextRunes+1 {
		t.Fatalf("goal text/acceptance not clipped: %d/%d", len([]rune(b.Text)), len([]rune(b.Acceptance)))
	}
	if len(b.Intents) > 20 {
		t.Fatalf("intents not trimmed: %d", len(b.Intents))
	}
	for _, it := range b.Intents {
		if len([]rune(it.Summary)) > 201 {
			t.Fatalf("intent summary not clipped: %d", len([]rune(it.Summary)))
		}
	}
}
