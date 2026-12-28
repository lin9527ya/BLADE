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

// The backfill also re-evaluates stored flags: rows stamped true by the old
// root-asset overlap rule must be revoked once root assets no longer count.
func TestBackfillGoalLinkVerifiedRevokesRootAssetOverlap(t *testing.T) {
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
	// Multi-asset task (has a distinct subdomain leaf): bare root-domain overlap
	// must be revoked on backfill.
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
	// Legacy row stamped true by the old root-asset overlap rule.
	legacy, err := s.AddIntentGraph(map[string]any{
		"summary": "离线审计挂根资产", "goal_id": goal, "goal_link_verified": true,
	}, 5, []int64{rootID}, "planner", []IntentEdge{{From: goal, Rel: RelSpawns}})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.BackfillGoalLinkVerified(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("backfill should revise the stale true flag: n=%d err=%v", n, err)
	}
	var v string
	if err := s.db.QueryRow(`SELECT COALESCE(payload->>'goal_link_verified','') FROM exploration_nodes WHERE id=$1`, legacy).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != "false" {
		t.Fatalf("goal_link_verified=%q want false after root-asset overlap revocation", v)
	}
	if n, err := s.BackfillGoalLinkVerified(t.Context()); err != nil || n != 0 {
		t.Fatalf("second backfill should be a no-op: n=%d err=%v", n, err)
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
