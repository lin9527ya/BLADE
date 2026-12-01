package server

import (
	"testing"
	"time"
)

func TestNotifyFactAndAssetQueueSemanticTriggers(t *testing.T) {
	task := &Task{notify: make(chan struct{}, 1)}
	task.NotifyFact("contradiction", 7, 11, "新观察推翻旧结论", []int64{3, 4})
	task.NotifyAsset("insert_assets 新登记 2 个资产")
	evs := task.drainTriggers()
	if len(evs) != 2 {
		t.Fatalf("want 2 triggers, got %+v", evs)
	}
	if evs[0].Kind != "contradiction" || evs[0].IntentID != 7 || evs[0].FactID != 11 || len(evs[0].AssetIDs) != 2 {
		t.Fatalf("fact trigger lost fields: %+v", evs[0])
	}
	if evs[1].Kind != "assets_batch" || evs[1].Count != 1 || evs[1].Summary == "" {
		t.Fatalf("asset trigger should be coalesced into assets_batch: %+v", evs[1])
	}
}

// 普通 fact 不逐条唤醒；drain 时合成一条 facts_batch，完整内容仍在 recent_facts。
func TestLowPriorityFactsBatchUntilDrain(t *testing.T) {
	task := &Task{notify: make(chan struct{}, 1)}
	for i := 0; i < 5; i++ {
		task.NotifyFact("fact", 1, int64(i+1), "普通事实", nil)
	}
	if got := len(task.notify); got != 0 {
		t.Fatalf("普通 fact 不应每条约唤醒 planner，notify=%d", got)
	}
	evs := task.drainTriggers()
	if len(evs) != 1 || evs[0].Kind != "facts_batch" || evs[0].Count != 5 {
		t.Fatalf("drain 应产出一条 5 条的 facts_batch：%+v", evs)
	}
}

// 定时器到点也冲刷待合并的普通 fact/asset。
func TestFlushLowPriorityBatch(t *testing.T) {
	task := &Task{notify: make(chan struct{}, 1)}
	task.NotifyFact("fact", 1, 1, "普通事实", nil)
	task.NotifyAsset("资产变更")
	task.flushLowPriority()
	evs := task.drainTriggers()
	if len(evs) != 2 || evs[0].Kind != "facts_batch" || evs[1].Kind != "assets_batch" {
		t.Fatalf("flush 应产出 fact/asset 两个批次：%+v", evs)
	}
}

// 高价值事件保持即时；队列上限只丢弃最旧事件，并在 drain 时显式告知。
func TestTriggerQueueCapAndDroppedNotice(t *testing.T) {
	task := &Task{notify: make(chan struct{}, 1)}
	for i := 0; i < 100; i++ {
		task.NotifyFinding(int64(i+1), "finding")
	}
	evs := task.drainTriggers()
	if len(evs) != maxPendingTriggers+1 {
		t.Fatalf("want %d events (cap + dropped notice), got %d", maxPendingTriggers+1, len(evs))
	}
	last := evs[len(evs)-1]
	if last.Kind != "triggers_dropped" || last.Count != 100-maxPendingTriggers {
		t.Fatalf("dropped notice mismatch: %+v", last)
	}
}

func TestHighQueueWatermarkThrottlesRoutineDoneWakes(t *testing.T) {
	tk := &Task{ID: "9002", notify: make(chan struct{}, 1)}
	t.Cleanup(tk.StopTimers)
	tk.UpdateQueueWatermark(10, 2) // busyThreshold = max(6, 4) = 6; 10 >= 6 -> throttle routine done

	tk.NotifyDone(1, "done")
	select {
	case <-tk.notify:
		t.Fatal("routine done under high claimable backlog should defer instead of waking planner immediately")
	default:
	}

	// capability_fact stays unthrottled on leading edge so breakthroughs trigger prompt focus.
	tk.NotifyFact("capability_fact", 1, 20, "discovered webshell endpoint", nil)
	select {
	case <-tk.notify:
	default:
		t.Fatal("capability_fact breakthrough should wake immediately even when queue is busy")
	}
}

func TestBusyPipelineDefersMidExecutionRoutineWritesWithoutTimers(t *testing.T) {
	tk := &Task{ID: "9003", notify: make(chan struct{}, 1)}
	t.Cleanup(tk.StopTimers)
	tk.UpdateRuntimeLoad(5, 3, 5) // 5/5 workers active + 3 claimable -> busy saturated pipeline

	// Mid-execution routine writebacks & facts/assets should buffer without waking Planner.
	for i := 0; i < 4; i++ {
		tk.NotifyFact("surface_fact", 1, int64(10+i), "发现接口", nil)
		tk.NotifyFact("negative_fact", 1, int64(20+i), "参数不可注入", nil)
		tk.NotifyFact("lead_fact", 1, int64(30+i), "旁路线索", nil)
		tk.NotifyFact("proposal", 1, int64(40+i), "提案", nil)
		tk.NotifyFact("candidate_closed", 1, int64(50+i), "候选排除", nil)
	}
	for i := 0; i < lowPriorityFactBatch; i++ {
		tk.NotifyFact("fact", 1, int64(100+i), "普通事实", nil)
	}
	for i := 0; i < lowPriorityAssetBatch; i++ {
		tk.NotifyAsset("资产更新")
	}
	select {
	case <-tk.notify:
		t.Fatal("routine mid-execution writebacks during busy pipeline must not wake Planner")
	default:
	}

	// First 4 routine worker completions (< doneBatch=5 for 5 workers) remain buffered.
	for i := 1; i <= 4; i++ {
		tk.NotifyDone(int64(i), "done")
		select {
		case <-tk.notify:
			t.Fatalf("done #%d below completion batch threshold should buffer", i)
		default:
		}
	}

	// 5th completion hits completion batch event threshold -> single consolidated wake.
	tk.NotifyDone(5, "done")
	select {
	case <-tk.notify:
	default:
		t.Fatal("reaching completion batch threshold must wake Planner once")
	}
	if !tk.HasPendingPlannerEvents() {
		t.Fatal("expected pending events before drain")
	}
	evs := tk.drainTriggers()
	if len(evs) == 0 {
		t.Fatal("expected consolidated triggers on drain")
	}
	if tk.HasPendingPlannerEvents() {
		t.Fatal("expected no pending events after drain")
	}
}

func TestFreeSlotAndIdleFlushAccumulatedEvents(t *testing.T) {
	tk := &Task{ID: "9004", notify: make(chan struct{}, 1)}
	t.Cleanup(tk.StopTimers)
	tk.UpdateRuntimeLoad(3, 0, 5) // 3 running < 5 workers, 0 claimable -> free worker capacity

	tk.NotifyDone(1, "done")
	select {
	case <-tk.notify:
	default:
		t.Fatal("NotifyDone with free worker slot and empty queue must wake immediately")
	}
	_ = tk.drainTriggers()

	// Buffer routine facts while saturated, then flush when queue drains idle.
	tk.UpdateRuntimeLoad(5, 2, 5)
	tk.NotifyFact("surface_fact", 2, 101, "新入口", nil)
	tk.NotifyFact("fact", 2, 102, "普通事实", nil)
	if len(tk.notify) != 0 {
		t.Fatal("expected writes to stay buffered while saturated")
	}
	tk.UpdateRuntimeLoad(0, 0, 5)
	if !tk.FlushPendingOnIdle() {
		t.Fatal("FlushPendingOnIdle should return true when triggers are buffered")
	}
	select {
	case <-tk.notify:
	default:
		t.Fatal("FlushPendingOnIdle must signal Planner")
	}
	_ = tk.drainTriggers()
	if tk.FlushPendingOnIdle() {
		t.Fatal("FlushPendingOnIdle with no pending events should return false")
	}
}

func TestAttackChainContinuationDoesNotDoubleWakeFinding(t *testing.T) {
	tk := &Task{ID: "9005", notify: make(chan struct{}, 1)}
	t.Cleanup(tk.StopTimers)

	tk.NotifyFinding(1, "SQLi in /login")
	select {
	case <-tk.notify:
	default:
		t.Fatal("finding must wake immediately")
	}
	// Continuation hint while finding trigger is already queued must attach without a second wake.
	tk.NotifyAttackChainHint("评估下一跳利用")
	select {
	case <-tk.notify:
		t.Fatal("attack_chain_hint must not double-wake while finding is queued")
	default:
	}

	evs := tk.drainTriggers()
	var sawFinding, sawHint bool
	for _, ev := range evs {
		if ev.Kind == "finding" {
			sawFinding = true
		}
		if ev.Kind == "attack_chain_hint" {
			sawHint = true
		}
	}
	if !sawFinding || !sawHint {
		t.Fatalf("expected both finding and attack_chain_hint in drained batch: %+v", evs)
	}
}

func TestIdleSlotProposalWakesDuringCooldownWhileFullPoolBuffers(t *testing.T) {
	tk := &Task{ID: "9006", notify: make(chan struct{}, 1)}
	t.Cleanup(tk.StopTimers)

	// With 2/3 running and 0 claimable (1 free slot), a done trigger starts the cooldown,
	// and a subsequent proposal while idle capacity remains still wakes Planner promptly.
	tk.UpdateRuntimeLoad(2, 0, 3)
	tk.NotifyDone(1, "done")
	select {
	case <-tk.notify:
	default:
		t.Fatal("initial done must wake")
	}
	_ = tk.drainTriggers()

	tk.NotifyFact("proposal", 2, 201, "未测子域独立入口提案", nil)
	select {
	case <-tk.notify:
	default:
		t.Fatal("proposal while worker slot sits idle must wake even within cooldown")
	}
	_ = tk.drainTriggers()

	// Reset cooldown to test full pool saturation (3/3 running + 0 claimable): proposal must buffer.
	tk.trigMu.Lock()
	tk.midPriorityCooldownUntil = time.Now().Add(-time.Second)
	tk.trigMu.Unlock()
	tk.UpdateRuntimeLoad(3, 0, 3)
	tk.NotifyFact("proposal", 3, 202, "饱和队列下的提案", nil)
	select {
	case <-tk.notify:
		t.Fatal("proposal when all 3/3 workers are active must stay buffered")
	default:
	}
}

// Candidate findings are not confirmed outcomes: they must not pull the planner
// out of its current focus immediately. They join the low-priority stream and
// surface on the next idle/settlement flush; confirmed/high findings keep the
// immediate path (covered by TestNotifyFactAndAssetQueueSemanticTriggers and the
// report_finding tool tests).
func TestCandidateFindingBuffersUntilLowPriorityFlush(t *testing.T) {
	tk := &Task{ID: "9010", notify: make(chan struct{}, 1)}
	t.Cleanup(tk.StopTimers)
	tk.UpdateRuntimeLoad(0, 0, 5) // plenty of free capacity: still must not wake
	tk.NotifyFact("candidate_finding", 7, 77, "候选 XSS，尚待复现", []int64{3})
	select {
	case <-tk.notify:
		t.Fatal("candidate finding must not wake the planner immediately")
	default:
	}
	if !tk.HasPendingPlannerEvents() {
		t.Fatal("candidate finding should remain pending for the low-priority stream")
	}
	if !tk.FlushPendingOnIdle() {
		t.Fatal("idle flush should materialize buffered candidates")
	}
	select {
	case <-tk.notify:
	default:
		t.Fatal("idle flush must signal the planner")
	}
	evs := tk.drainTriggers()
	found := false
	for _, ev := range evs {
		if ev.Kind == "candidate_finding" && ev.FactID == 77 && ev.IntentID == 7 && ev.Summary == "候选 XSS，尚待复现" {
			found = true
		}
	}
	if !found {
		t.Fatalf("candidate trigger missing after flush: %+v", evs)
	}
}
