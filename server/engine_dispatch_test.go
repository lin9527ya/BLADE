package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestValidationDispatchCapReservesSoleWorkerForExploration(t *testing.T) {
	if got := validationDispatchCap(1, 1); got != 0 {
		t.Fatalf("single worker with claimable exploration must reserve slot, got cap=%d", got)
	}
	if got := validationDispatchCap(1, 0); got != 1 {
		t.Fatalf("single worker with idle exploration can run validation, got cap=%d", got)
	}
	if got := validationDispatchCap(4, 10); got != 1 {
		t.Fatalf("4 workers validation cap = %d, want 1", got)
	}
}

// blocked-only（open>0, running=0, claimable=0）必须 kick 首轮规划，不能因为
// HasActiveIntent 看到 open 就静默等心跳。
func TestShouldKickPlanner(t *testing.T) {
	cases := []struct {
		name string
		in   db.IntentDispatch
		want bool
	}{
		{"running", db.IntentDispatch{Running: 1}, false},
		{"claimable", db.IntentDispatch{Open: 3, Claimable: 2}, false},
		{"blocked-only", db.IntentDispatch{Open: 3, Claimable: 0, Blocked: 3}, true},
		{"empty", db.IntentDispatch{}, true},
		{"validation-only", db.IntentDispatch{Open: 2, Claimable: 2, ValidationClaimable: 2, ExploreClaimable: 0}, true},
		{"validation-running-only", db.IntentDispatch{Running: 1, ValidationRunning: 1, ExploreRunning: 0}, true},
		{"validation-plus-explore-running", db.IntentDispatch{Running: 2, ValidationRunning: 1, ExploreRunning: 1, Claimable: 1, ValidationClaimable: 1, ExploreClaimable: 0}, false},
	}
	for _, c := range cases {
		if got := shouldKickPlanner(c.in); got != c.want {
			t.Fatalf("%s: shouldKickPlanner(%+v)=%v, want %v", c.name, c.in, got, c.want)
		}
	}
}

func TestTryUnparkDeferredExploreVsDeepen(t *testing.T) {
	m := openLifecycleTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask(fmt.Sprintf("unpark-slots-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	runID, err := task.Store.AddIntent(map[string]any{"summary": "running leg"}, 8, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := task.Store.ClaimIntent(runID, "worker#run", db.IntentLeaseTTL); err != nil || !ok {
		t.Fatalf("claim running intent: %v %v", ok, err)
	}

	var parkedIDs []int64
	for i := 0; i < 3; i++ {
		id, err := task.Store.AddIntent(map[string]any{"summary": fmt.Sprintf("parked %d", i)}, 4+i, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		parkedIDs = append(parkedIDs, id)
	}
	park := "park"
	updates := make([]db.ReprioritizeIntentUpdate, 0, len(parkedIDs))
	for _, id := range parkedIDs {
		updates = append(updates, db.ReprioritizeIntentUpdate{IntentID: id, Action: park})
	}
	if _, err := task.Store.BatchUpdateIntents("park test", updates); err != nil {
		t.Fatal(err)
	}

	// While deepen focus is active and 1 worker is running, initial idle check defers to Planner
	// during the 90s grace window, then auto-unparks once the grace expires.
	if err := task.Store.SetExplorationFocus(db.ExplorationFocus{
		Mode:        db.ExploreModeDeepen,
		FocusRoutes: []string{"hot-chain"},
		Reason:      "focus breakthrough",
	}); err != nil {
		t.Fatal(err)
	}
	baseNow := time.Now()
	if e.tryUnparkDeferredForFocusAt(task, 3, baseNow) {
		t.Fatal("deepen mode within grace window must defer initial unpark choice to Planner")
	}
	if e.tryUnparkDeferredForFocusAt(task, 3, baseNow.Add(45*time.Second)) {
		t.Fatal("deepen mode within 90s grace window must still defer unpark to Planner")
	}
	if !e.tryUnparkDeferredForFocusAt(task, 3, baseNow.Add(95*time.Second)) {
		t.Fatal("deepen mode past 90s idle grace must auto-unpark deferred breadth into idle slots")
	}
	// Reset claimed/open back to paused so explore-mode branch test starts from the same parked set.
	if err := task.Store.SetExplorationFocus(db.ExplorationFocus{
		Mode:   db.ExploreModeExplore,
		Reason: "resume breadth test",
	}); err != nil {
		t.Fatal(err)
	}
	snapDeepen, err := task.Store.IntentDispatchSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapDeepen.Running != 1 || snapDeepen.Claimable != 2 {
		t.Fatalf("expected Running=1 Claimable=2 after deepen grace unpark, got %+v", snapDeepen)
	}
	// Re-park the 2 highest-priority unparked branches (parkedIDs[1] and parkedIDs[2]).
	parkFocusBranches(t, task.Store, parkedIDs[1:])

	// In explore mode with 1/3 running and 0 claimable, engine unparks immediately.
	if !e.tryUnparkDeferredForFocus(task, 3) {
		t.Fatal("expected explore mode to unpark deferred intents into idle worker slots")
	}
	snap, err := task.Store.IntentDispatchSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Running != 1 || snap.Claimable != 2 {
		t.Fatalf("expected Running=1 Claimable=2 after slot-capped unpark, got %+v", snap)
	}
}

func parkFocusBranches(t *testing.T, store *db.ExplorationStore, ids []int64) {
	t.Helper()
	updates := make([]db.ReprioritizeIntentUpdate, 0, len(ids))
	for _, id := range ids {
		updates = append(updates, db.ReprioritizeIntentUpdate{IntentID: id, Action: "park"})
	}
	if _, err := store.BatchUpdateIntents("focus lifecycle test", updates); err != nil {
		t.Fatal(err)
	}
}

// A deepen focus is a lease, not a permanent lock: it expires at TTL or when the
// focused route has had no open/running work for the stall grace. Expiry must
// NOT silently downgrade to explore: it wakes the planner to explicitly
// re-confirm (resetting the clock) or switch itself, keeping the non-focus
// penalty and parked branches until that decision.
func TestFocusLifecycleReviewsStalledAndStaleDeepen(t *testing.T) {
	m := openLifecycleTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask(fmt.Sprintf("focus-ttl-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	store := task.Store

	if _, err := store.AddIntent(map[string]any{"summary": "focused open leg", "risk_area": "hot-chain"}, 7, nil, "planner"); err != nil {
		t.Fatal(err)
	}
	var parked []int64
	for i := 0; i < 3; i++ {
		id, err := store.AddIntent(map[string]any{"summary": fmt.Sprintf("parked %d", i)}, 4+i, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		parked = append(parked, id)
	}
	parkFocusBranches(t, store, parked)

	setFocus := func(mode string, routes []string, age time.Duration) {
		t.Helper()
		if err := store.SetExplorationFocus(db.ExplorationFocus{
			Mode:        mode,
			FocusRoutes: routes,
			Reason:      "focus lifecycle test",
			UpdatedAt:   time.Now().Add(-age).UTC().Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		task.focusCheckedAt.Store(0)
	}
	focusMode := func() string {
		t.Helper()
		focus, err := store.GetExplorationFocus()
		if err != nil {
			t.Fatal(err)
		}
		return focus.Mode
	}
	parkedCount := func() int {
		t.Helper()
		n, err := store.CountDeferredParkedIntents()
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	focusReviews := func() int {
		t.Helper()
		task.trigMu.Lock()
		defer task.trigMu.Unlock()
		n := 0
		for _, ev := range task.pendingTriggers {
			if ev.Kind == "focus_review" {
				n++
			}
		}
		return n
	}

	// Fresh focus with live focus-route work keeps the lease.
	setFocus(db.ExploreModeDeepen, []string{"hot-chain"}, 2*time.Minute)
	if e.maybeExpireFocus(task, 3) {
		t.Fatal("fresh deepen focus with live route work must not expire")
	}
	if focusMode() != db.ExploreModeDeepen || parkedCount() != 3 {
		t.Fatalf("fresh focus changed: mode=%s parked=%d", focusMode(), parkedCount())
	}

	// Focus route went dry past the grace: keep deepen, wake planner for review.
	setFocus(db.ExploreModeDeepen, []string{"dry-route"}, 10*time.Minute)
	if !e.maybeExpireFocus(task, 3) {
		t.Fatal("stalled deepen focus should trigger a focus review after the stall grace")
	}
	if focusMode() != db.ExploreModeDeepen {
		t.Fatalf("stalled focus must stay deepen until planner decides: %s", focusMode())
	}
	if n := parkedCount(); n != 3 {
		t.Fatalf("stalled focus must keep %d parked branches until review: got %d", 3, n)
	}
	if n := focusReviews(); n != 1 {
		t.Fatalf("stalled focus should emit one focus_review trigger, got %d", n)
	}
	// Same expired focus inside the review interval must not spam.
	task.focusCheckedAt.Store(0)
	if e.maybeExpireFocus(task, 3) {
		t.Fatal("focus review must be throttled while the same expired focus persists")
	}

	// TTL expiry applies even when the focused route still has work, again as a
	// review rather than a silent switch.
	setFocus(db.ExploreModeDeepen, []string{"hot-chain"}, 25*time.Minute)
	if !e.maybeExpireFocus(task, 3) {
		t.Fatal("deepen focus beyond TTL should trigger a focus review even with live route work")
	}
	if focusMode() != db.ExploreModeDeepen {
		t.Fatalf("TTL review must not silently switch to explore: %s", focusMode())
	}
	if n := parkedCount(); n != 3 {
		t.Fatalf("TTL review must keep parked branches until planner decides: %d", n)
	}

	// Explicit re-confirmation (what set_exploration_focus does) resets the clock.
	if err := store.SetExplorationFocus(db.ExplorationFocus{
		Mode:            db.ExploreModeDeepen,
		FocusRoutes:     []string{"hot-chain"},
		Reason:          "re-confirm focus",
		DeepenStartedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	task.focusCheckedAt.Store(0)
	if e.maybeExpireFocus(task, 3) {
		t.Fatal("re-confirmed deepen focus must not expire again immediately")
	}

	// Continuous deepen duration past focusDeepenMaxAge triggers a review even
	// when the lease itself is fresh (periodic renewals must not mask max-age).
	if err := store.SetExplorationFocus(db.ExplorationFocus{
		Mode:            db.ExploreModeDeepen,
		FocusRoutes:     []string{"hot-chain"},
		Reason:          "renewed loop",
		UpdatedAt:       time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339),
		DeepenStartedAt: time.Now().Add(-45 * time.Minute).UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	task.focusCheckedAt.Store(0)
	if !e.maybeExpireFocus(task, 3) {
		t.Fatal("deepen focus past max age must trigger a focus review")
	}
	if focusMode() != db.ExploreModeDeepen {
		t.Fatalf("max-age review must not silently switch to explore: %s", focusMode())
	}

	// Explore mode carries no focus lease.
	setFocus(db.ExploreModeExplore, []string{"hot-chain"}, 30*time.Minute)
	if e.maybeExpireFocus(task, 3) {
		t.Fatal("explore mode must not be expired by the focus lease")
	}
	if focusMode() != db.ExploreModeExplore {
		t.Fatalf("explicit explore switch should stick: %s", focusMode())
	}
}

// A serial deepen chain has a natural running==0 window between legs. The focus
// must survive that window (90s grace), not be switched to explore by the 800ms
// dispatcher ticker.
func TestDeepenFocusSurvivesSerialHandoffGap(t *testing.T) {
	m := openLifecycleTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask(fmt.Sprintf("focus-handoff-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	store := task.Store
	var parked []int64
	for i := 0; i < 3; i++ {
		id, err := store.AddIntent(map[string]any{"summary": fmt.Sprintf("parked %d", i)}, 4+i, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		parked = append(parked, id)
	}
	parkFocusBranches(t, store, parked)
	if err := store.SetExplorationFocus(db.ExplorationFocus{Mode: db.ExploreModeDeepen, FocusRoutes: []string{"hot-chain"}, Reason: "serial chain"}); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	if e.tryUnparkDeferredForFocusAt(task, 3, base) {
		t.Fatal("first empty tick must arm the grace, not unpark")
	}
	if e.tryUnparkDeferredForFocusAt(task, 3, base.Add(30*time.Second)) {
		t.Fatal("30s serial gap must not drop deepen focus")
	}
	focus, _ := store.GetExplorationFocus()
	if focus.Mode != db.ExploreModeDeepen {
		t.Fatalf("focus=%q, want deepen", focus.Mode)
	}
	if !e.tryUnparkDeferredForFocusAt(task, 3, base.Add(91*time.Second)) {
		t.Fatal("after grace, deferred branches should be unparked")
	}
	focus, _ = store.GetExplorationFocus()
	if focus.Mode != db.ExploreModeDeepen {
		t.Fatalf("after grace focus=%q, want deepen (unpark fills idle slots without silently downgrading mode)", focus.Mode)
	}
}

// A waiting-only focus route is dormant, not dry: after the idle grace it must
// release deepen and let breadth resume, otherwise one waiting leg can pin the
// whole task to a dead focus.
func TestWaitingOnlyFocusReleasesDeepenAfterGrace(t *testing.T) {
	m := openLifecycleTestManager(t)
	e := NewEngine(m)
	task, err := m.CreateTask(fmt.Sprintf("focus-wait-%d", time.Now().UnixNano()), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	store := task.Store
	waiting, err := store.AddIntent(map[string]any{"summary": "waiting focus leg", "risk_area": "hot-chain"}, 7, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeState(waiting, "waiting"); err != nil {
		t.Fatal(err)
	}
	var parked []int64
	for i := 0; i < 2; i++ {
		id, err := store.AddIntent(map[string]any{"summary": fmt.Sprintf("parked %d", i)}, 4+i, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		parked = append(parked, id)
	}
	parkFocusBranches(t, store, parked)
	if err := store.SetExplorationFocus(db.ExplorationFocus{Mode: db.ExploreModeDeepen, FocusRoutes: []string{"hot-chain"}, Reason: "waiting focus"}); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	_ = e.tryUnparkDeferredForFocusAt(task, 3, base)
	if !e.tryUnparkDeferredForFocusAt(task, 3, base.Add(91*time.Second)) {
		t.Fatal("waiting-only focus should still unpark idle breadth")
	}
	focus, _ := store.GetExplorationFocus()
	if focus.Mode != db.ExploreModeDeepen {
		t.Fatalf("waiting-only focus should keep deepen until Planner switches it, got %q", focus.Mode)
	}
}
