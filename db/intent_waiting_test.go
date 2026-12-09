package db

import (
	"testing"
)

// newWaitingFixture creates an isolated exploration for waiting/race tests.
func newWaitingFixture(t *testing.T) (*DB, *ExplorationStore, int64) {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	expID, err := d.CreateExploration("test", "waiting fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
	return d, d.Exploration(expID), expID
}

// A fact with confidence=observed must carry evidence, and inferred is legal.
func TestFactConfidenceGate(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	if _, err := es.AddFactGraph(map[string]any{"summary": "无证据的 observed", "confidence": "observed"}, "worker", nil, 0, nil); err == nil {
		t.Fatal("observed without evidence should be rejected")
	}
	if _, err := es.AddFactGraph(map[string]any{"summary": "非法枚举", "confidence": "maybe"}, "worker", nil, 0, nil); err == nil {
		t.Fatal("invalid confidence should be rejected")
	}
	if _, err := es.AddFactGraph(map[string]any{"summary": "有证据", "confidence": "observed", "evidence": "curl → 200 OK"}, "worker", nil, 0, nil); err != nil {
		t.Fatalf("observed with evidence should pass: %v", err)
	}
	if _, err := es.AddFactGraph(map[string]any{"summary": "推断", "confidence": "inferred"}, "worker", nil, 0, nil); err != nil {
		t.Fatalf("inferred should pass: %v", err)
	}
	if _, err := es.AddFactGraph(map[string]any{"summary": "历史未标定"}, "worker", nil, 0, nil); err != nil {
		t.Fatalf("empty confidence (legacy) should pass: %v", err)
	}
}

// An intent whose requires are unmet starts in waiting and cannot be claimed;
// writing the satisfying fact flips it to open.
func TestWaitingIntentParksThenWakes(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	cred, err := es.AddNode(KindCredential, map[string]any{"summary": "待验证凭据", "username": "root"}, 5, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := es.AddIntent(map[string]any{
		"summary":  "用凭据登后台",
		"requires": []IntentRequirement{{Type: "credential", NodeID: cred}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	n, err := es.GetNode(intent)
	if err != nil || n == nil {
		t.Fatalf("intent=%v err=%v", n, err)
	}
	// 凭据节点 state=active 但验证条件（credential 默认不要求 verified）已满足：
	// 这条应当直接 open。换一条要求 verification=true 的来测 waiting。
	if n.State != "open" {
		t.Fatalf("credential requirement without verification should be satisfied, got %q", n.State)
	}

	// 要求某条特定事实存在（尚不存在）：必须 waiting。
	pending, err := es.AddIntent(map[string]any{
		"summary":  "等前置事实",
		"requires": []IntentRequirement{{Type: "fact", Key: "session_ready"}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	pn, err := es.GetNode(pending)
	if err != nil || pn == nil || pn.State != StateIntentWaiting {
		t.Fatalf("intent with unmet key requirement should be waiting, got %+v err=%v", pn, err)
	}
	// 不可领：frontier 不返回它
	frontier, err := es.Frontier(50)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range frontier {
		if f.ID == pending {
			t.Fatal("waiting intent must not appear in the frontier")
		}
	}
	// ClaimNode 也要拒绝（权威门控）
	if claimed, err := es.ClaimNode(t.Context(), pending, "work#1", "open", IntentLeaseTTL, nil, false); err != nil || claimed != nil {
		t.Fatalf("claim of waiting intent: claimed=%v err=%v", claimed, err)
	}
	// 写入满足条件的 observed 事实 → 自动唤醒
	if _, _, err := es.AddFactGraphWake(map[string]any{
		"summary": "会话就绪", "confidence": "observed", "evidence": "sid=abc",
		"evidence_meta": map[string]any{"claim_key": "session_ready"},
	}, "worker", nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	wn, err := es.GetNode(pending)
	if err != nil || wn == nil || wn.State != "open" {
		t.Fatalf("waiting intent should be open after satisfying fact, got %+v err=%v", wn, err)
	}
}

// ParkUnreadyOpenIntents pulls an open intent back to waiting when its
// prerequisite gets superseded.
func TestParkUnreadyOpenIntents(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	cred, err := es.AddNode(KindCredential, map[string]any{"summary": "凭据", "username": "u"}, 5, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := es.AddIntent(map[string]any{
		"summary":  "等凭据验证",
		"requires": []IntentRequirement{{Type: "credential", NodeID: cred}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	// 凭据掉了（lost）：前置不再满足
	if err := es.SetNodeState(cred, "lost"); err != nil {
		t.Fatal(err)
	}
	parked, err := es.ParkUnreadyOpenIntents(100)
	if err != nil || parked != 1 {
		t.Fatalf("parked=%d err=%v", parked, err)
	}
	n, _ := es.GetNode(intent)
	if n == nil || n.State != StateIntentWaiting {
		t.Fatalf("intent should be waiting after prerequisite lost, got %+v", n)
	}
}

func TestDispatchSnapshotCountsWaiting(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	if _, err := es.AddIntent(map[string]any{
		"summary":  "休眠",
		"requires": []IntentRequirement{{Type: "fact", Key: "never_appearing"}},
	}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddIntent(map[string]any{"summary": "正常"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	snap, err := es.IntentDispatchSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Waiting != 1 || snap.Open != 1 || snap.Claimable != 1 {
		t.Fatalf("snapshot=%+v", snap)
	}
}

// An inferred clue must not satisfy a dormant branch: only observed/proved
// evidence can wake it. Otherwise a planner guess starts execution with an
// unverified premise.
func TestInferredFactDoesNotWakeWaitingIntent(t *testing.T) {
	_, es, _ := newWaitingFixture(t)
	pending, err := es.AddIntent(map[string]any{
		"summary":  "等已证实的会话",
		"requires": []IntentRequirement{{Type: "fact", Key: "proven_session"}},
	}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := es.AddFactGraphWake(map[string]any{
		"summary": "猜测会话存在", "confidence": "inferred",
		"evidence_meta": map[string]any{"claim_key": "proven_session"},
	}, "worker", nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	n, _ := es.GetNode(pending)
	if n == nil || n.State != StateIntentWaiting {
		t.Fatalf("inferred fact woke a waiting intent: %+v", n)
	}
	if _, _, err := es.AddFactGraphWake(map[string]any{
		"summary": "会话已证实", "confidence": "observed", "evidence": "sid=proven",
		"evidence_meta": map[string]any{"claim_key": "proven_session"},
	}, "worker", nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	n, _ = es.GetNode(pending)
	if n == nil || n.State != "open" {
		t.Fatalf("observed fact should wake: %+v", n)
	}
}
