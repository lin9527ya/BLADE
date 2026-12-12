package db

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func proofGoalWithIntent(t *testing.T, s *ExplorationStore) (goal, intent int64) {
	t.Helper()
	goal, err := s.AddGoal(map[string]any{"text": "验证登录入口"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err = s.AddIntent(map[string]any{"summary": "验证入口"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(goal, RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	return goal, intent
}

func proofLinkedFact(t *testing.T, s *ExplorationStore, intent int64, state string) int64 {
	t.Helper()
	id, err := s.AddNode(KindFact, map[string]any{"summary": "证据"}, 0, state, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func testFindingEvidence(t *testing.T, d *DB, s *ExplorationStore, intent int64, status string) (nodeID, findingID int64) {
	t.Helper()
	var err error
	nodeID, err = s.AddNode(KindFinding, map[string]any{"summary": "漏洞证据"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, nodeID); err != nil {
		t.Fatal(err)
	}
	err = d.QueryRow(`INSERT INTO findings(node_id,evidence,status) VALUES($1,'proof', $2) RETURNING id`, nodeID, status).Scan(&findingID)
	if err != nil {
		t.Fatal(err)
	}
	return nodeID, findingID
}

func mustOpenGoal(t *testing.T, s *ExplorationStore, goal int64) {
	t.Helper()
	node, err := s.GetNode(goal)
	if err != nil || node == nil || node.State != "open" {
		t.Fatalf("goal must be open: node=%+v err=%v", node, err)
	}
	var proves int
	if err := s.db.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND dst_id=$2 AND rel='proves'`, s.expID, goal).Scan(&proves); err != nil {
		t.Fatal(err)
	}
	if proves != 0 {
		t.Fatalf("reopened goal must keep no proves edges, got %d", proves)
	}
}

func TestProveGoalStructuralPredicate(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, intent := proofGoalWithIntent(t, s)

	pendingFact := proofLinkedFact(t, s, intent, "dismissed")
	if _, err := s.ProveGoal(goal, pendingFact, "未确认事实"); err == nil || !strings.Contains(err.Error(), "confirmed") {
		t.Fatalf("pending fact accepted: %v", err)
	}
	lost, err := s.AddNode(KindFoothold, map[string]any{"summary": "据点"}, 0, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(intent, RelYields, lost); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(lost, StateLootLost); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, lost, "已掉线据点"); err == nil || !strings.Contains(err.Error(), "active") {
		t.Fatalf("lost foothold accepted: %v", err)
	}
	candidateFinding, _ := testFindingEvidence(t, d, s, intent, FindingOpenProofGap)
	if _, err := s.ProveGoal(goal, candidateFinding, "候选漏洞"); err == nil || !strings.Contains(err.Error(), "候选") {
		t.Fatalf("candidate finding accepted: %v", err)
	}

	old := proofLinkedFact(t, s, intent, "confirmed")
	newer := proofLinkedFact(t, s, intent, "confirmed")
	if err := s.LinkEvidenceRelation(newer, RelSupersedes, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, old, "被替代证据"); err == nil || !strings.Contains(err.Error(), "supersedes") {
		t.Fatalf("superseded evidence accepted: %v", err)
	}

	unlinked := proofLinkedFact(t, s, intent, "confirmed")
	// Sever the branch link so reachability fails.
	if err := s.Unlink(intent, RelYields, unlinked); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, unlinked, "跨分支证据"); err == nil || !strings.Contains(err.Error(), "无法追溯") {
		t.Fatalf("non-branch evidence accepted: %v", err)
	}
	out, err := s.ProveGoalWithOptions(goal, unlinked, "显式跨分支证据", GoalProofOptions{External: true})
	if err != nil || out == nil || out.AlreadyMet {
		t.Fatalf("external proof: out=%+v err=%v", out, err)
	}
	var external bool
	if err := d.QueryRow(`SELECT COALESCE((attrs->>'external')::boolean,false) FROM exploration_edges
WHERE exploration_id=$1 AND src_id=$2 AND dst_id=$3 AND rel='proves'`, s.expID, unlinked, goal).Scan(&external); err != nil || !external {
		t.Fatalf("external edge attr=%v err=%v", external, err)
	}

	late := proofLinkedFact(t, s, intent, "dismissed")
	if _, err := s.ProveGoal(goal, late, "met 后仍要校验"); err == nil || !strings.Contains(err.Error(), "confirmed") {
		t.Fatalf("met goal re-proof skipped predicate: %v", err)
	}
	node, err := s.GetNode(goal)
	if err != nil || node.State != "met" {
		t.Fatalf("met goal changed by rejected re-proof: %+v %v", node, err)
	}
}

func TestGoalReopensWhenSoleProofWithdrawn(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, intent := proofGoalWithIntent(t, s)
	fact := proofLinkedFact(t, s, intent, "confirmed")
	if _, err := s.ProveGoal(goal, fact, "唯一证据"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(fact, "dismissed"); err != nil {
		t.Fatal(err)
	}
	mustOpenGoal(t, s, goal)
	var reason string
	if err := d.QueryRow(`SELECT COALESCE(payload->>'reopen_reason','') FROM exploration_nodes WHERE id=$1`, goal).Scan(&reason); err != nil || !strings.Contains(reason, "node_state_dismissed") {
		t.Fatalf("reopen reason=%q err=%v", reason, err)
	}
}

func TestGoalStaysMetWhileAnotherProofRemains(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, intent := proofGoalWithIntent(t, s)
	a := proofLinkedFact(t, s, intent, "confirmed")
	b := proofLinkedFact(t, s, intent, "confirmed")
	if _, err := s.ProveGoal(goal, a, "证据 A"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, b, "证据 B"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNodeState(a, "dismissed"); err != nil {
		t.Fatal(err)
	}
	node, err := s.GetNode(goal)
	if err != nil || node.State != "met" {
		t.Fatalf("goal must stay met: %+v %v", node, err)
	}
	var remaining []int64
	rows, err := d.Query(`SELECT src_id FROM exploration_edges WHERE exploration_id=$1 AND dst_id=$2 AND rel='proves' ORDER BY src_id`, s.expID, goal)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		remaining = append(remaining, id)
	}
	rows.Close()
	if len(remaining) != 1 || remaining[0] != b {
		t.Fatalf("remaining proofs=%v want [%d]", remaining, b)
	}
}

func TestGoalReopensOnFindingRetractDeleteMergeAndUnlink(t *testing.T) {
	d, s := intentLeaseFixture(t)
	ctx := context.Background()

	t.Run("status retract", func(t *testing.T) {
		goal, intent := proofGoalWithIntent(t, s)
		node, fid := testFindingEvidence(t, d, s, intent, FindingConfirmed)
		if _, err := s.ProveGoal(goal, node, "确认漏洞"); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := d.SetFindingStatusWithNotify(ctx, fid, FindingRetracted); err != nil {
			t.Fatal(err)
		}
		mustOpenGoal(t, s, goal)
	})
	t.Run("delete finding", func(t *testing.T) {
		goal, intent := proofGoalWithIntent(t, s)
		node, fid := testFindingEvidence(t, d, s, intent, FindingConfirmed)
		if _, err := s.ProveGoal(goal, node, "确认漏洞"); err != nil {
			t.Fatal(err)
		}
		if n, err := d.DeleteFinding(fid); err != nil || n != 1 {
			t.Fatalf("delete: n=%d err=%v", n, err)
		}
		mustOpenGoal(t, s, goal)
	})
	t.Run("merge duplicate", func(t *testing.T) {
		goal, intent := proofGoalWithIntent(t, s)
		_, canonical := testFindingEvidence(t, d, s, intent, FindingConfirmed)
		dupNode, _ := testFindingEvidence(t, d, s, intent, FindingConfirmed)
		if _, err := s.ProveGoal(goal, dupNode, "重复项证明"); err != nil {
			t.Fatal(err)
		}
		if merged, err := s.MergeFindings(canonicalFindingNodeID(t, d, canonical), []int64{dupNode}, "重复"); err != nil || merged != 1 {
			t.Fatalf("merge=%d err=%v", merged, err)
		}
		mustOpenGoal(t, s, goal)
	})
	t.Run("unlink proves", func(t *testing.T) {
		goal, intent := proofGoalWithIntent(t, s)
		fact := proofLinkedFact(t, s, intent, "confirmed")
		if _, err := s.ProveGoal(goal, fact, "证据"); err != nil {
			t.Fatal(err)
		}
		if err := s.Unlink(fact, RelProves, goal); err != nil {
			t.Fatal(err)
		}
		mustOpenGoal(t, s, goal)
	})
	t.Run("supersede", func(t *testing.T) {
		goal, intent := proofGoalWithIntent(t, s)
		old := proofLinkedFact(t, s, intent, "confirmed")
		newer := proofLinkedFact(t, s, intent, "confirmed")
		if _, err := s.ProveGoal(goal, old, "旧证据"); err != nil {
			t.Fatal(err)
		}
		if err := s.LinkEvidenceRelation(newer, RelSupersedes, old); err != nil {
			t.Fatal(err)
		}
		mustOpenGoal(t, s, goal)
	})
}

func canonicalFindingNodeID(t *testing.T, d *DB, findingID int64) int64 {
	t.Helper()
	var nodeID int64
	if err := d.QueryRow(`SELECT node_id FROM findings WHERE id=$1`, findingID).Scan(&nodeID); err != nil {
		t.Fatal(err)
	}
	return nodeID
}

func TestProveAndWithdrawConcurrentNeverLeavesMetOnWithdrawnEvidence(t *testing.T) {
	d, s := intentLeaseFixture(t)
	for i := 0; i < 12; i++ {
		goal, intent := proofGoalWithIntent(t, s)
		fact := proofLinkedFact(t, s, intent, "confirmed")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = s.ProveGoal(goal, fact, "并发证明")
		}()
		go func() {
			defer wg.Done()
			_ = s.SetNodeState(fact, "dismissed")
		}()
		wg.Wait()
		var goalState, factState string
		if err := d.QueryRow(`SELECT state FROM exploration_nodes WHERE id=$1`, goal).Scan(&goalState); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`SELECT state FROM exploration_nodes WHERE id=$1`, fact).Scan(&factState); err != nil {
			t.Fatal(err)
		}
		if goalState == "met" && factState != "confirmed" {
			t.Fatalf("iteration %d: met goal backed by %q evidence", i, factState)
		}
		var stale int
		if err := d.QueryRow(`SELECT count(*) FROM exploration_edges p JOIN exploration_nodes n ON n.id=p.src_id
WHERE p.exploration_id=$1 AND p.dst_id=$2 AND p.rel='proves' AND n.state<>'confirmed'`, s.expID, goal).Scan(&stale); err != nil {
			t.Fatal(err)
		}
		if stale != 0 {
			t.Fatalf("iteration %d: proves edge from withdrawn evidence", i)
		}
	}
}

func TestProveGoalMultiHopDerivedFromAndDeletionReopen(t *testing.T) {
	d, s := intentLeaseFixture(t)
	goal, intent1 := proofGoalWithIntent(t, s)

	// Build a 3-intent derived_from + yields chain:
	// goal --spawns--> intent1 --yields--> fact1 --derived_from--> intent2 --yields--> fact2 --derived_from--> intent3 --yields--> finding3
	fact1 := proofLinkedFact(t, s, intent1, "confirmed")
	intent2, err := s.AddIntentGraph(map[string]any{"summary": "step 2"}, 6, nil, "planner", []IntentEdge{{From: fact1, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	fact2 := proofLinkedFact(t, s, intent2, "confirmed")
	intent3, err := s.AddIntentGraph(map[string]any{"summary": "step 3"}, 7, nil, "planner", []IntentEdge{{From: fact2, Rel: RelDerivedFrom}})
	if err != nil {
		t.Fatal(err)
	}
	finding3, _ := testFindingEvidence(t, d, s, intent3, FindingConfirmed)

	out, err := s.ProveGoal(goal, finding3, "三跳深挖派生确认漏洞")
	if err != nil || out == nil || out.MetGoals != 1 {
		t.Fatalf("multi-hop derived_from proof failed: out=%+v err=%v", out, err)
	}
	node, err := s.GetNode(goal)
	if err != nil || node == nil || node.State != "met" {
		t.Fatalf("expected goal met after multi-hop proof, got %+v (%v)", node, err)
	}

	// Deleting root intent1 cascades down derived_from/yields and must reopen the goal.
	if _, err := s.CancelIntent(intent1); err != nil {
		t.Fatal(err)
	}
	mustOpenGoal(t, s, goal)
}
