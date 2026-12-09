package db

import (
	"sync"
	"testing"
)

// addIntentWithRace creates an intent in a race group with its own asset-free
// payload. It returns the intent id.
func addIntentWithRace(t *testing.T, es *ExplorationStore, summary, group string) int64 {
	t.Helper()
	id, err := es.AddIntent(map[string]any{"summary": summary, "race_group": group}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// writeObservedFact writes an observed+positive fact yielded by intent.
func writeObservedFact(t *testing.T, es *ExplorationStore, intent int64, summary, evidence string) int64 {
	t.Helper()
	id, _, err := es.AddFactGraphWake(map[string]any{
		"summary": summary, "confidence": "observed", "evidence": evidence,
		"polarity": "positive",
	}, "worker", nil, intent, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The first observed+positive fact resolves the group: winner gets a marker,
// every other live member is race_lost, and resolving again is idempotent.
func TestRaceFirstObservedFactWins(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A：弱口令", "g1")
	b := addIntentWithRace(t, es, "假设B：默认密钥", "g1")
	c := addIntentWithRace(t, es, "假设C：配置泄露", "g1")
	outside := addIntentWithRace(t, es, "组外方向", "")

	fact := writeObservedFact(t, es, a, "A 拿到口令", "hydra → valid: admin/admin")
	out, err := es.ResolveRaceForWinner(fact)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Won || out.WinnerIntentID != a {
		t.Fatalf("outcome=%+v", out)
	}
	if len(out.Losers) != 2 {
		t.Fatalf("losers=%v, want b and c", out.Losers)
	}
	for _, id := range []int64{b, c} {
		n, err := es.GetNode(id)
		if err != nil || n == nil || n.State != StateIntentRaceLost {
			t.Fatalf("intent %d state=%v err=%v, want race_lost", id, n, err)
		}
	}
	// winner 保持活态
	wn, _ := es.GetNode(a)
	if wn == nil || wn.State != "open" {
		t.Fatalf("winner state=%v", wn)
	}
	// 组外不受影响
	on, _ := es.GetNode(outside)
	if on == nil || on.State != "open" {
		t.Fatalf("outside intent state=%v", on)
	}
	// 幂等：再解析一次不产生第二个赢家、不取消任何人
	fact2 := writeObservedFact(t, es, a, "A 再来一条", "second evidence")
	out2, err := es.ResolveRaceForWinner(fact2)
	if err != nil {
		t.Fatal(err)
	}
	if out2.Won || len(out2.Losers) != 0 {
		t.Fatalf("second resolve should be a no-op loss, got %+v", out2)
	}
	var winnerCount int
	if err := es.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND COALESCE((payload->>'race_winner')::boolean,false)`, es.ID()).Scan(&winnerCount); err != nil {
		t.Fatal(err)
	}
	if winnerCount != 1 {
		t.Fatalf("winner markers=%d, want exactly 1", winnerCount)
	}
}

// Inferred facts or negative observations never win a group.
func TestRaceInferredFactDoesNotWin(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A", "g2")
	b := addIntentWithRace(t, es, "假设B", "g2")
	id, _, err := es.AddFactGraphWake(map[string]any{
		"summary": "推断", "confidence": "inferred", "polarity": "positive",
	}, "worker", nil, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := es.ResolveRaceForWinner(id)
	if err != nil {
		t.Fatal(err)
	}
	if out.Won {
		t.Fatalf("inferred fact must not win, got %+v", out)
	}
	bn, _ := es.GetNode(b)
	if bn == nil || bn.State != "open" {
		t.Fatalf("sibling should stay open, got %+v", bn)
	}
}

// A waiting sibling is also cancelled when the group resolves (it would
// otherwise wake later and race again for nothing).
func TestRaceCancelsWaitingSibling(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A", "g3")
	w, err := es.AddIntent(map[string]any{
		"summary": "休眠假设", "race_group": "g3",
		"requires": []IntentRequirement{{Type: "fact", Key: "will_never_exist"}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	wn, _ := es.GetNode(w)
	if wn == nil || wn.State != StateIntentWaiting {
		t.Fatalf("setup: sibling should be waiting, got %+v", wn)
	}
	fact := writeObservedFact(t, es, a, "A 赢", "evidence")
	if _, err := es.ResolveRaceForWinner(fact); err != nil {
		t.Fatal(err)
	}
	after, _ := es.GetNode(w)
	if after == nil || after.State != StateIntentRaceLost {
		t.Fatalf("waiting sibling should become race_lost, got %+v", after)
	}
}

// Cleanup intents are never cancelled by a race.
func TestRaceSparesCleanupIntent(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A", "g4")
	cleanup, err := es.AddIntent(map[string]any{"summary": "清理痕迹", "race_group": "g4", "cleanup": "true"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	fact := writeObservedFact(t, es, a, "A 赢", "evidence")
	out, err := es.ResolveRaceForWinner(fact)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Won {
		t.Fatal("expected a win")
	}
	cn, _ := es.GetNode(cleanup)
	if cn == nil || cn.State != "open" {
		t.Fatalf("cleanup intent must survive the race, got %+v", cn)
	}
}

// Two workers writing winners concurrently must leave exactly one winner and no
// group member in a live state other than the winner.
func TestRaceConcurrentWinnersSingleMark(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A", "g5")
	b := addIntentWithRace(t, es, "假设B", "g5")
	fa := writeObservedFact(t, es, a, "A 先证", "evidence-a")
	fb := writeObservedFact(t, es, b, "B 先证", "evidence-b")
	var wg sync.WaitGroup
	wg.Add(2)
	for _, id := range []int64{fa, fb} {
		go func(node int64) {
			defer wg.Done()
			_, _ = es.ResolveRaceForWinner(node)
		}(id)
	}
	wg.Wait()
	var winners int
	if err := es.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND COALESCE((payload->>'race_winner')::boolean,false)`, es.ID()).Scan(&winners); err != nil {
		t.Fatal(err)
	}
	if winners != 1 {
		t.Fatalf("concurrent resolution left %d winners, want exactly 1", winners)
	}
	live, err := es.RaceGroupLiveMembers("g5")
	if err != nil {
		t.Fatal(err)
	}
	// 赢家自己仍是活态，所以 live 里恰好 1 条。
	if len(live) != 1 {
		t.Fatalf("live members=%v, want only the winner", live)
	}
}

// Orphan repair picks a winner deterministically when the process died between
// the fact commit and race resolution.
func TestResolveOrphanRaces(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A", "g6")
	b := addIntentWithRace(t, es, "假设B", "g6")
	// 直接写事实但不调用解析器（模拟崩溃窗口）
	if _, err := es.AddFactGraph(map[string]any{
		"summary": "A 先证", "confidence": "observed", "evidence": "e", "polarity": "positive",
	}, "worker", nil, a, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddFactGraph(map[string]any{
		"summary": "B 后证", "confidence": "observed", "evidence": "e2", "polarity": "positive",
	}, "worker", nil, b, nil); err != nil {
		t.Fatal(err)
	}
	outs, err := es.ResolveOrphanRaces(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(outs) != 1 || !outs[0].Won || outs[0].WinnerIntentID != a {
		t.Fatalf("orphan resolution=%+v, want winner a (smallest node id)", outs)
	}
}

// A race group belongs to one goal: a winner in goal A must not cancel goal B's
// only branch even if the planner mistakenly put both in the same group.
func TestRaceDoesNotCancelOtherGoalBranch(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	g1, err := es.AddGoal(map[string]any{"text": "目标一"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := es.AddGoal(map[string]any{"text": "目标二"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	a, err := es.AddIntent(map[string]any{"summary": "目标一假设", "race_group": "g-cross", "goal_id": g1}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	b, err := es.AddIntent(map[string]any{"summary": "目标二假设", "race_group": "g-cross", "goal_id": g2}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	fact := writeObservedFact(t, es, a, "目标一先证", "evidence")
	if _, err := es.ResolveRaceForWinner(fact); err != nil {
		t.Fatal(err)
	}
	bn, _ := es.GetNode(b)
	if bn == nil || bn.State != "open" {
		t.Fatalf("cross-goal branch must survive: %+v", bn)
	}
}

// Orphan repair must use the same positive predicate as the live path: a
// negative observation cannot win just because it was written first.
func TestResolveOrphanRacesIgnoresNegativeObservation(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	a := addIntentWithRace(t, es, "假设A", "g-orphan-neg")
	b := addIntentWithRace(t, es, "假设B", "g-orphan-neg")
	if _, _, err := es.AddFactGraphWake(map[string]any{
		"summary": "入口不存在", "confidence": "observed", "evidence": "404 on all probes",
		"polarity": "negative",
	}, "worker", nil, a, nil); err != nil {
		t.Fatal(err)
	}
	outcomes, err := es.ResolveOrphanRaces(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outcomes {
		if o.Group == "g-orphan-neg" && o.Won {
			t.Fatalf("negative observation won orphan race: %+v", o)
		}
	}
	for _, id := range []int64{a, b} {
		n, _ := es.GetNode(id)
		if n == nil || n.State != "open" {
			t.Fatalf("orphan negative race changed intent %d: %+v", id, n)
		}
	}
}

// A pending finding is not a conclusion and cannot cancel siblings.
func TestResolveRaceForFindingRejectsPending(t *testing.T) {
	d, es, _ := newWaitingFixture(t)
	intent, err := es.AddIntent(map[string]any{"summary": "候选漏洞假设", "race_group": "g-pending"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := es.AddIntent(map[string]any{"summary": "兄弟假设", "race_group": "g-pending"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	finding, err := es.AddNode(KindFinding, map[string]any{"summary": "候选"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO findings(node_id,evidence,status) VALUES($1,'candidate','pending')`, finding); err != nil {
		t.Fatal(err)
	}
	if err := es.Link(intent, RelYields, finding); err != nil {
		t.Fatal(err)
	}
	out, err := es.ResolveRaceForFinding(finding)
	if err != nil {
		t.Fatal(err)
	}
	if out.Won {
		t.Fatalf("pending finding must not win: %+v", out)
	}
	n, _ := es.GetNode(sibling)
	if n == nil || n.State != "open" {
		t.Fatalf("sibling cancelled by pending finding: %+v", n)
	}
}
