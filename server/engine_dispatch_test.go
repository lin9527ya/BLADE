package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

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
// focused route has had no open/running work for the stall grace. Both cases must
// restore deferred breadth branches even while other workers are busy.
func TestFocusLifecycleExpiresStalledAndStaleDeepen(t *testing.T) {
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

	// Fresh focus with live focus-route work keeps the lease.
	setFocus(db.ExploreModeDeepen, []string{"hot-chain"}, 2*time.Minute)
	if e.maybeExpireFocus(task, 3) {
		t.Fatal("fresh deepen focus with live route work must not expire")
	}
	if focusMode() != db.ExploreModeDeepen || parkedCount() != 3 {
		t.Fatalf("fresh focus changed: mode=%s parked=%d", focusMode(), parkedCount())
	}

	// Focus route went dry past the grace: switch to explore and unpark breadth.
	setFocus(db.ExploreModeDeepen, []string{"dry-route"}, 10*time.Minute)
	if !e.maybeExpireFocus(task, 3) {
		t.Fatal("stalled deepen focus should expire after the stall grace")
	}
	if focusMode() != db.ExploreModeExplore {
		t.Fatalf("stalled focus did not switch to explore: %s", focusMode())
	}
	if n := parkedCount(); n != 0 {
		t.Fatalf("stalled focus left %d deferred branches parked", n)
	}

	// TTL expiry applies even when the focused route still has work.
	parkFocusBranches(t, store, parked)
	setFocus(db.ExploreModeDeepen, []string{"hot-chain"}, 25*time.Minute)
	if !e.maybeExpireFocus(task, 3) {
		t.Fatal("deepen focus beyond TTL should expire even with live route work")
	}
	if focusMode() != db.ExploreModeExplore {
		t.Fatalf("TTL expiry did not switch to explore: %s", focusMode())
	}
	if n := parkedCount(); n != 0 {
		t.Fatalf("TTL expiry left %d deferred branches parked", n)
	}

	// Explore mode carries no focus lease.
	parkFocusBranches(t, store, parked)
	setFocus(db.ExploreModeExplore, []string{"hot-chain"}, 30*time.Minute)
	if e.maybeExpireFocus(task, 3) {
		t.Fatal("explore mode must not be expired by the focus lease")
	}

	// Zero parked branches still expire deepen focus once TTL or DeepenStartedAt max-age is exceeded.
	if _, err := store.AutoUnparkDeferred(10); err != nil {
		t.Fatal(err)
	}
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
		t.Fatal("deepen focus past max age must expire even with parked=0")
	}
	if focusMode() != db.ExploreModeExplore {
		t.Fatalf("max-age expiry with parked=0 did not switch to explore: %s", focusMode())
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
	if focus.Mode != db.ExploreModeExplore {
		t.Fatalf("after grace focus=%q, want explore", focus.Mode)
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
	if focus.Mode != db.ExploreModeExplore {
		t.Fatalf("waiting-only focus should release to explore after grace, got %q", focus.Mode)
	}
}
