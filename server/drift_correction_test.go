package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// The drift corrector is the active counterpart of goal_gap: a capability goal
// that keeps producing info/medium output must eventually get one corrective
// planner round, not just a passive note.
func TestMaybeWakeDriftCorrectionThrottlesAndClears(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("no test database configured")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("drift-%d", time.Now().UnixNano()), "goal", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)

	goal, err := ts.AddGoal(map[string]any{"text": "获取服务器权限并执行 id/whoami"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := ts.AddIntent(map[string]any{"summary": "可达性/形状审计", "goal_id": goal}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(goal, db.RelSpawns, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.AddFactGraph(map[string]any{
		"summary": "WAF 覆盖不全", "confidence": "observed", "evidence": "GET /admin 403",
		"enables": []string{"info"},
	}, "worker", nil, intent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET created_at = now() - interval '20 minutes' WHERE id=$1`, goal); err != nil {
		t.Fatal(err)
	}

	prevWake, prevRewake, prevCheck := driftWakeAfter, driftRewakeAfter, driftMinCheckInterval
	driftWakeAfter, driftRewakeAfter, driftMinCheckInterval = 0, 0, 0
	t.Cleanup(func() { driftWakeAfter, driftRewakeAfter, driftMinCheckInterval = prevWake, prevRewake, prevCheck })

	e := &Engine{}
	tk := &Task{ID: fmt.Sprint(task.ID), Store: ts, notify: make(chan struct{}, 8)}
	e.maybeWakeDriftCorrection(tk)
	select {
	case <-tk.notify:
		t.Fatal("first observation must only arm the clock")
	default:
	}
	e.maybeWakeDriftCorrection(tk)
	select {
	case <-tk.notify:
	default:
		t.Fatal("persistent capability drift must wake the planner")
	}

	// Same signature inside the re-wake cooldown must not wake again.
	driftRewakeAfter = 10 * time.Minute
	e.maybeWakeDriftCorrection(tk)
	select {
	case <-tk.notify:
		t.Fatal("re-wake must be throttled")
	default:
	}

	// Capability evidence clears the assessment and the tracker state. Only a
	// real active foothold/credential or confirmed high finding counts now.
	fh, err := ts.AddNode(db.KindFoothold, map[string]any{"summary": "拿到低权限 shell"}, 0, db.StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Link(intent, db.RelYields, fh); err != nil {
		t.Fatal(err)
	}
	e.maybeWakeDriftCorrection(tk)
	select {
	case <-tk.notify:
		t.Fatal("access evidence must silence the corrector")
	default:
	}
	v, ok := e.driftSeen.Load(tk.ID)
	if !ok {
		t.Fatal("tracker should be kept (with lastCheck) after drift clears")
	}
	tr := v.(*driftCorrectionTracker)
	tr.mu.Lock()
	sig, since := tr.st.sig, tr.st.since
	tr.mu.Unlock()
	if sig != "" || !since.IsZero() {
		t.Fatalf("cleared drift must reset signature/clock: sig=%q since=%v", sig, since)
	}
}

func TestWorkerSettleMarksDriftDirty(t *testing.T) {
	tk := &Task{notify: make(chan struct{}, 2)}
	tk.NotifyDone(0, "done")
	select {
	case <-tk.notify:
	default:
		t.Fatal("NotifyDone should still wake the planner")
	}
	if !tk.takeDriftDirty() {
		t.Fatal("worker settle must mark the drift event flag")
	}
	if tk.takeDriftDirty() {
		t.Fatal("drift flag must be consumed exactly once")
	}
}

func TestMaybeScheduleDriftAutoResetEscalatesOnSecondWake(t *testing.T) {
	prevCooldown := agent.PlannerAutoResetCooldown
	agent.PlannerAutoResetCooldown = 5 * time.Minute
	t.Cleanup(func() { agent.PlannerAutoResetCooldown = prevCooldown })

	planner := agent.NewPlanner(nil, "test-model", t.TempDir(), nil, 0, 0)
	e := &Engine{}
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return planner, nil
	})
	tk := &Task{ID: "9", ExpID: 55}

	// When explicitly disabled via settings: even wake #3 must NOT wipe hot context.
	planner.SetAutoContextResetEnabled(func() bool { return false })
	if e.maybeScheduleDriftAutoReset(tk, 3) {
		t.Fatal("wake #3 must NOT schedule auto context reset when explicitly disabled")
	}

	// Enabled (default): first two wakes stay in hot session and wake #3 escalates
	// to a lossless cognitive un-anchoring reset.
	planner.SetAutoContextResetEnabled(nil)
	if e.maybeScheduleDriftAutoReset(tk, 1) {
		t.Fatal("wake #1 must NOT schedule auto context reset")
	}
	if e.maybeScheduleDriftAutoReset(tk, 2) {
		t.Fatal("wake #2 must NOT schedule auto context reset")
	}
	if !e.maybeScheduleDriftAutoReset(tk, 3) {
		t.Fatal("wake #3 must schedule auto context reset when enabled")
	}
	// Subsequent wake while already pending is cleanly deduped.
	if e.maybeScheduleDriftAutoReset(tk, 4) {
		t.Fatal("already-pending auto context reset must be deduped")
	}
}

func TestDriftCorrectionDetailEncouragesDivergence(t *testing.T) {
	if driftWakeAfter != 20*time.Minute || driftRewakeAfter != 30*time.Minute {
		t.Fatalf("unexpected drift cadence: wake=%v rewake=%v", driftWakeAfter, driftRewakeAfter)
	}
	detail := formatDriftCorrectionDetail(db.DriftCorrectionAssessment{
		Active: true,
		Goals: []db.DriftCorrectionGoal{{
			GoalID:    7,
			Text:      "获取后台权限",
			InfoFacts: 5,
			Reasons:   []string{"info_only"},
		}},
	}, 3)
	for _, want := range []string{"破局发散提醒", "横向发散", "goal-7"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("drift detail missing %q: %s", want, detail)
		}
	}
}
