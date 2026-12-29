package db

import (
	"strings"
	"testing"
)

// TestBackfillGoalLinkVerifiedStampsLegacyIntents: legacy intents carrying a
// valid goal_id without goal_link_verified are stamped true (aligned with the
// autonomous divergent exploration policy), while invalid goal_ids get false.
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
	// Legacy divergent intent bound to a real goal: stamped true.
	divergent, err := s.AddIntent(map[string]any{"summary": "legacy 发散假设", "goal_id": goal}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// Legacy intent pointing at a nonexistent goal (inserted raw as a pre-validation row): stamped false.
	var orphan int64
	if err := s.db.QueryRow(`INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin)
VALUES($1,'intent','{"schema_version":1,"summary":"无效目标","goal_id":99999999}'::jsonb,5,'open','planner') RETURNING id`, s.expID).Scan(&orphan); err != nil {
		t.Fatal(err)
	}
	n, err := s.BackfillGoalLinkVerified(t.Context())
	if err != nil || n != 2 {
		t.Fatalf("backfill stamped=%d err=%v want 2", n, err)
	}
	for _, tc := range []struct {
		id   int64
		want string
	}{{divergent, "true"}, {orphan, "false"}} {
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

// TestBackfillGoalLinkVerifiedPreservesDivergentTrue ensures restarts never
// downgrade goal_link_verified=true on divergent open-goal hypotheses.
func TestBackfillGoalLinkVerifiedPreservesDivergentTrue(t *testing.T) {
	d, s := intentLeaseFixture(t)
	var taskID int64
	if err := d.QueryRow(`SELECT id FROM tasks WHERE exploration_id=$1`, s.expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	assets := d.Assets()
	rootID, err := assets.UpsertRootDomain(UpsertRootDomainReq{Domain: "stale-link.example.test", TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assets.UpsertSubdomain(UpsertSubdomainReq{Domain: "api.stale-link.example.test", TaskID: taskID}); err != nil {
		t.Fatal(err)
	}
	goal, err := s.AddGoal(map[string]any{"text": "拿下后台"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	branch, err := s.AddIntent(map[string]any{"summary": "目标分支", "asset_ids": []int64{rootID}}, 5, []int64{rootID}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, branch); err != nil {
		t.Fatal(err)
	}
	divergent, err := s.AddIntentGraph(map[string]any{
		"summary": "发散假设挂根资产", "goal_id": goal, "goal_link_verified": true,
	}, 5, []int64{rootID}, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.BackfillGoalLinkVerified(t.Context())
	if err != nil || n != 0 {
		t.Fatalf("backfill must not downgrade existing true flag: n=%d err=%v", n, err)
	}
	var v string
	if err := s.db.QueryRow(`SELECT COALESCE(payload->>'goal_link_verified','') FROM exploration_nodes WHERE id=$1`, divergent).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != "true" {
		t.Fatalf("goal_link_verified=%q want true preserved across restart", v)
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
