package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/agentcore"
	actool "github.com/lin9527ya/Norma/tool"
)

func TestPlannerScheduleAndConsumeAutoResetLifecycle(t *testing.T) {
	prevCooldown := PlannerAutoResetCooldown
	PlannerAutoResetCooldown = 5 * time.Minute
	t.Cleanup(func() { PlannerAutoResetCooldown = prevCooldown })

	p := NewPlanner(nil, "test-model", t.TempDir(), nil, 0, 0)
	// Explicitly opt into automatic context reset to verify lifecycle behavior.
	p.SetAutoContextResetEnabled(func() bool { return true })
	const expID int64 = 77
	p.hot = agentcore.NewSession(agentcore.Options{})
	p.hotTools = &ToolSet{}
	p.hotRounds = 12
	p.lastRoundNote = "stale assumption from early round"
	todo := actool.NewTodoStore()
	payload, _ := json.Marshal(map[string]any{"todos": []map[string]string{
		{"content": "keep active todo across reset", "status": "pending"},
	}})
	if _, err := todo.Tool().Call(context.Background(), payload, nil); err != nil {
		t.Fatal(err)
	}
	p.todos[expID] = todo

	beforeDrift, beforeLowYield := PlannerAutoContextResetsSnapshot()

	// Schedule persistent_drift reset.
	if !p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "第 2 次持续偏航") {
		t.Fatal("expected ScheduleAutoContextReset to succeed")
	}
	// Duplicate schedule for same exploration must dedup.
	if p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "duplicate") {
		t.Fatal("expected duplicate ScheduleAutoContextReset to be deduped")
	}

	now := time.Now()
	newSeg, kind, why, did := p.consumeAutoContextReset(nil, 0, []TriggerEvent{{Kind: "drift_correction"}}, now)
	if !did || newSeg != 1 || kind != AutoResetReasonPersistentDrift || why != "第 2 次持续偏航" {
		t.Fatalf("unexpected consume result: seg=%d kind=%q why=%q did=%v", newSeg, kind, why, did)
	}
	if p.hot != nil || p.hotTools != nil || p.hotRounds != 0 {
		t.Fatalf("expected hot session to be dropped, got hot=%v rounds=%d", p.hot != nil, p.hotRounds)
	}
	if p.lastRoundNote != "" {
		t.Fatalf("expected lastRoundNote to be cleared, got %q", p.lastRoundNote)
	}
	// TodoWrite MUST be preserved across automatic un-anchoring reset.
	if items := p.todos[expID].List(); len(items) != 1 || items[0].Content != "keep active todo across reset" {
		t.Fatalf("expected TodoWrite to be preserved, got %+v", items)
	}
	afterDrift, afterLowYield := PlannerAutoContextResetsSnapshot()
	if afterDrift != beforeDrift+1 || afterLowYield != beforeLowYield {
		t.Fatalf("expected drift counter +1, got before=(%d,%d) after=(%d,%d)",
			beforeDrift, beforeLowYield, afterDrift, afterLowYield)
	}

	// Within cooldown, another schedule must be rejected.
	if p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "too soon") {
		t.Fatal("expected cooldown to suppress immediate re-schedule")
	}

	// After cooldown expires, a low_yield_reconcile reset is cancelled cleanly if
	// a breakthrough trigger arrives before consumption.
	p.autoResetMu.Lock()
	p.lastAutoResetAt = now.Add(-PlannerAutoResetCooldown - time.Second)
	p.autoResetMu.Unlock()
	if !p.ScheduleAutoContextReset(expID, AutoResetReasonLowYieldReconcile, "10 rounds zero yield") {
		t.Fatal("expected low_yield_reconcile schedule after cooldown")
	}
	if _, _, _, did := p.consumeAutoContextReset(nil, 0, []TriggerEvent{{Kind: "foothold"}}, now.Add(time.Second)); did {
		t.Fatal("breakthrough trigger must cancel pending low_yield_reconcile reset")
	}

	// Manual ResetContext must also clear any pending auto-reset and arm cooldown.
	if !p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "pending") {
		t.Fatal("expected schedule before manual reset")
	}
	if _, err := p.ResetContext(nil, 0, false); err != nil {
		t.Fatalf("manual ResetContext failed: %v", err)
	}
	if p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "right after manual reset") {
		t.Fatal("manual ResetContext must arm auto-reset cooldown")
	}

	// Disabling auto-context-reset toggle suppresses both scheduling and consuming,
	// while manual ResetContext continues to work cleanly.
	p.autoResetMu.Lock()
	p.lastAutoResetAt = time.Time{}
	p.autoResetMu.Unlock()
	enabled := false
	p.SetAutoContextResetEnabled(func() bool { return enabled })
	if p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "disabled") {
		t.Fatal("disabled auto-reset toggle must reject ScheduleAutoContextReset")
	}
	// If already scheduled before toggle turned off, consume must cancel it cleanly.
	enabled = true
	if !p.ScheduleAutoContextReset(expID, AutoResetReasonPersistentDrift, "scheduled while on") {
		t.Fatal("expected schedule when toggle enabled")
	}
	enabled = false
	if _, _, _, did := p.consumeAutoContextReset(nil, 0, nil, time.Now()); did {
		t.Fatal("disabled auto-reset toggle must suppress consumeAutoContextReset")
	}
	// Manual reset still works even when automatic reset toggle is disabled.
	if st, err := p.ResetContext(nil, 0, false); err != nil || st.ContextSeg < 3 {
		t.Fatalf("manual ResetContext must still succeed when auto-reset disabled: st=%+v err=%v", st, err)
	}
}

func TestPlannerObserveRoundYieldProgressAndAnchoringSignals(t *testing.T) {
	prevCooldown := PlannerAutoResetCooldown
	prevThresh := plannerLowYieldResetThreshold
	PlannerAutoResetCooldown = 0
	plannerLowYieldResetThreshold = 4
	t.Cleanup(func() {
		PlannerAutoResetCooldown = prevCooldown
		plannerLowYieldResetThreshold = prevThresh
	})

	sig := extractBlackboardAnchoringSignals(map[string]any{
		"findings_total":    2,
		"footholds_total":   1,
		"credentials_total": 3,
		"goals": []map[string]any{
			{"id": 1, "state": "met"},
			{"id": 2, "state": "open"},
		},
		"exploration_hint": map[string]any{
			"stalled_routes": []string{"/legacy"},
		},
		"frontier_budget": map[string]any{
			"goal_gap_count": 1,
		},
	})
	if sig.YieldScore != 7 || !sig.HasStalledRoutes || !sig.HasGoalGap {
		t.Fatalf("unexpected anchoring signals: %+v", sig)
	}

	p := NewPlanner(nil, "test-model", t.TempDir(), nil, 0, 0)
	p.SetAutoContextResetEnabled(func() bool { return true })
	const expID int64 = 99

	// Baseline round initializes tracker.
	stalledBB := map[string]any{
		"findings_total":   1,
		"exploration_hint": map[string]any{"stalled_routes": []string{"/admin"}},
	}
	healthyNoYieldBB := map[string]any{
		"findings_total": 1,
	}

	p.observeRoundYieldProgress(expID, stalledBB, false, true)
	if p.lowYieldHotRounds != 0 {
		t.Fatalf("expected 0 low-yield rounds on init, got %d", p.lowYieldHotRounds)
	}

	// 4 zero-yield rounds WITHOUT stalled routes or goal gaps -> MUST NOT schedule.
	for i := 0; i < 4; i++ {
		p.observeRoundYieldProgress(expID, healthyNoYieldBB, true, i == 3)
	}
	p.autoResetMu.Lock()
	pendingKind := p.pendingAutoResetKind
	p.autoResetMu.Unlock()
	if pendingKind != "" {
		t.Fatalf("healthy zero-yield rounds without stall/gap must not schedule reset, got %q", pendingKind)
	}

	// Concrete yield increase resets the streak to 0.
	p.observeRoundYieldProgress(expID, map[string]any{"findings_total": 2}, true, false)
	if p.lowYieldHotRounds != 0 {
		t.Fatalf("yield growth must reset lowYieldHotRounds, got %d", p.lowYieldHotRounds)
	}

	// 3 delta rounds + 1 full-reconcile round with stalled_routes -> schedules low_yield_reconcile.
	stalledAfter := map[string]any{
		"findings_total":   2,
		"exploration_hint": map[string]any{"stalled_routes": []string{"/admin"}},
	}
	for i := 0; i < 3; i++ {
		p.observeRoundYieldProgress(expID, stalledAfter, true, false)
	}
	p.autoResetMu.Lock()
	earlyKind := p.pendingAutoResetKind
	p.autoResetMu.Unlock()
	if earlyKind != "" {
		t.Fatalf("must not schedule before threshold, got %q", earlyKind)
	}
	// 4th round on delta (not full reconcile) still waits for reconcile boundary.
	p.observeRoundYieldProgress(expID, stalledAfter, true, false)
	p.autoResetMu.Lock()
	deltaKind := p.pendingAutoResetKind
	p.autoResetMu.Unlock()
	if deltaKind != "" {
		t.Fatalf("must wait for full-reconcile boundary, got %q", deltaKind)
	}
	// Full-reconcile boundary triggers schedule!
	p.observeRoundYieldProgress(expID, stalledAfter, true, true)
	p.autoResetMu.Lock()
	finalKind := p.pendingAutoResetKind
	p.autoResetMu.Unlock()
	if finalKind != AutoResetReasonLowYieldReconcile {
		t.Fatalf("expected %q at full-reconcile boundary, got %q", AutoResetReasonLowYieldReconcile, finalKind)
	}
}

func TestPlannerAutoContextResetEnabledByDefaultAndCanBeDisabled(t *testing.T) {
	p := NewPlanner(nil, "test-model", t.TempDir(), nil, 0, 0)
	if !p.autoContextResetEnabled() {
		t.Fatal("auto-context-reset must default to enabled for objective long-horizon low_yield_reconcile un-anchoring")
	}
	if plannerLowYieldResetThreshold != 12 {
		t.Fatalf("plannerLowYieldResetThreshold = %d, want 12", plannerLowYieldResetThreshold)
	}
	if !p.ScheduleAutoContextReset(123, AutoResetReasonLowYieldReconcile, "12 zero-yield hot rounds") {
		t.Fatal("ScheduleAutoContextReset must succeed when enabled by default")
	}
	// Explicit opt-out disables automatic resets while keeping manual ResetContext available.
	p.SetAutoContextResetEnabled(func() bool { return false })
	if p.autoContextResetEnabled() {
		t.Fatal("explicit opt-out must disable autoContextResetEnabled")
	}
	if p.ScheduleAutoContextReset(124, AutoResetReasonLowYieldReconcile, "opted out") {
		t.Fatal("ScheduleAutoContextReset must refuse when explicitly disabled")
	}
	if st, err := p.ResetContext(nil, 0, false); err != nil || st.ContextSeg < 1 {
		t.Fatalf("manual ResetContext failed when auto-reset disabled: st=%+v err=%v", st, err)
	}
}
