package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// 任务级超时协调器(见 docs/README.md「任务级超时与收尾」)。
// 绝对墙钟:每个带 timeout 的任务一个定时 goroutine,到点驱动有序收尾时序:
//   ① settling → ② worker 停领新意图 / ③ planner 丢弃普通 notify
//   ④ 等在跑 worker drain(受 grace) → ⑤ 终局一轮 planner 判定 → ⑥ 定终态(带守卫)

// goalGapWakeAfter is the live value; tests shrink it.
var goalGapWakeAfter = defaultGoalGapWakeAfter

const (
	settleDrainGrace     = 90 * time.Second // 等在跑 worker 优雅收尾的上限;超过则硬 cancel
	deadlinePollInterval = 2 * time.Second  // deadline 未盖章/LLM 未就绪时的轮询间隔
	deadlineMaxSleep     = 30 * time.Second // 单次最长睡眠(便于周期复查终态)
	// intentLeaseRenewInterval 意图租约续租节流：每个活动最多每 TTL/3 续一次租（心跳=进度
	// 证据，见 runIntent）；leaseSweepInterval 是租约看门狗的扫描节奏。
	intentLeaseRenewInterval = db.IntentLeaseTTL / 3
	leaseSweepInterval       = 30 * time.Second
	// blockedSweepInterval 是 blocked-only 看门狗的采样节奏。签名不变不唤醒，
	// 变化才唤醒 planner，避免 strict 环/暂停把任务拖成 5 分钟静默。
	blockedSweepInterval = 30 * time.Second
	// waitingSweepInterval 是休眠意图（waiting）对账的采样节奏：唤醒已满足条件的、
	// 收回前置已失效的。与 blocked 看门狗同频，签名去重。
	waitingSweepInterval = 30 * time.Second
	// raceSweepInterval repairs the race crash window (a winner's evidence was
	// committed but sibling cancellation did not run). Same cadence as the other
	// task-owned sweeps.
	raceSweepInterval = 30 * time.Second
	// goalGapSweepInterval is the starving-goal watcher cadence. Unlike the other
	// sweeps it is a *goal*-level liveness check: a goal whose branches are all
	// alive but produce nothing generates no trigger of its own, so nothing would
	// ever wake the planner to fix it.
	goalGapSweepInterval = 30 * time.Second
	// defaultGoalGapWakeAfter is how long a goal must starve before the planner is
	// woken, and the per-goal re-wake period afterwards (throttle, not a
	// heartbeat). var for tests, which cannot wait ten minutes.
	defaultGoalGapWakeAfter = 10 * time.Minute
	// driftSweepInterval is the fallback cadence of the goal-drift corrector.
	// Unlike goal_gap it watches goals that *are* producing work, just the wrong
	// kind (info/surface/medium instead of access/credential/foothold).
	driftSweepInterval = 30 * time.Second
)

// Drift correction thresholds. vars so tests can shrink them.
var (
	driftWakeAfter   = 20 * time.Minute
	driftRewakeAfter = 30 * time.Minute
	// driftMinCheckInterval bounds event-driven assessments: worker settles can
	// be frequent, and the assessment runs several read queries.
	driftMinCheckInterval = 10 * time.Second
)

// driftCorrectionState is the per-task clock. The signature intentionally uses
// only reason kinds and goal ids — never counts that change with every info fact,
// which would reset "since" forever and never fire.
type driftCorrectionState struct {
	sig       string
	since     time.Time
	last      time.Time
	lastCheck time.Time
	wakes     int
}

type driftCorrectionTracker struct {
	mu sync.Mutex
	st driftCorrectionState
}

// maybeWakeDriftCorrection evaluates one task and, when the same drift signature
// has persisted past driftWakeAfter (and the re-wake cooldown elapsed), queues a
// single drift_correction trigger for the next planner round. It never mutates
// the graph; the Planner remains free to park/retire or change route itself.
func (e *Engine) maybeWakeDriftCorrection(t *Task) {
	if e == nil || t == nil || t.Store == nil {
		return
	}
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) || e.isSettling(t.ID) {
		return
	}
	if e.m != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		return
	}
	v, _ := e.driftSeen.LoadOrStore(t.ID, &driftCorrectionTracker{})
	tr, _ := v.(*driftCorrectionTracker)
	if tr == nil {
		return
	}
	now := time.Now()
	tr.mu.Lock()
	if !tr.st.lastCheck.IsZero() && now.Sub(tr.st.lastCheck) < driftMinCheckInterval {
		tr.mu.Unlock()
		return
	}
	tr.st.lastCheck = now
	tr.mu.Unlock()

	assess, err := t.Store.DriftCorrectionFor(8)
	if err != nil {
		log.Printf("[drift] task %s assess: %v", t.ID, err)
		return
	}
	// The task may have paused/ended while the assessment query ran.
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) || e.isSettling(t.ID) {
		return
	}
	if e.m != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		return
	}

	sig := driftCorrectionSignature(assess)
	tr.mu.Lock()
	if !assess.Active {
		tr.st.sig = ""
		tr.st.since = time.Time{}
		tr.st.wakes = 0
		tr.mu.Unlock()
		return
	}
	if sig != tr.st.sig {
		tr.st.sig = sig
		tr.st.since = now
		tr.mu.Unlock()
		return
	}
	if tr.st.since.IsZero() {
		tr.st.since = now
		tr.mu.Unlock()
		return
	}
	if now.Sub(tr.st.since) < driftWakeAfter {
		tr.mu.Unlock()
		return
	}
	if !tr.st.last.IsZero() && now.Sub(tr.st.last) < driftRewakeAfter {
		tr.mu.Unlock()
		return
	}
	tr.st.last = now
	tr.st.wakes++
	wakes := tr.st.wakes
	tr.mu.Unlock()

	detail := formatDriftCorrectionDetail(assess, wakes)
	log.Printf("[drift] task %s wake planner (第 %d 次): %s", t.ID, wakes, detail)
	if e.maybeScheduleDriftAutoReset(t, wakes) {
		log.Printf("[drift] task %s scheduled lossless planner auto-context-reset on wake #%d", t.ID, wakes)
	}
	if e.m != nil {
		e.emitActivity(t, db.Activity{Worker: "system", Kind: "drift_correction", Summary: detail})
	}
	t.NotifyDriftCorrection(detail)
}

// maybeScheduleDriftAutoReset breaks Planner hot-session cognitive anchoring
// when the same capability drift persists across repeated corrective wakes
// (wakes >= 3). It never interrupts running workers or clears TodoWrite; the
// reset takes effect cleanly at the start of the next autonomous planner round.
func (e *Engine) maybeScheduleDriftAutoReset(t *Task, wakes int) bool {
	if e == nil || t == nil || wakes < 3 {
		return false
	}
	if e.m != nil && e.m.pg != nil && !e.m.pg.GetBool(settingPlannerAutoContextReset, false) {
		return false
	}
	planner, _ := e.snapshotFor(t)
	if planner == nil {
		return false
	}
	expID := t.ExpID
	if expID <= 0 && t.Store != nil {
		expID = t.Store.ID()
	}
	if expID <= 0 {
		return false
	}
	why := fmt.Sprintf("连续第 %d 次能力目标偏航纠偏仍未破局，自动清空旧热会话以解除认知锚定（保留黑板事实、待办与在跑意图）", wakes)
	return planner.ScheduleAutoContextReset(expID, agent.AutoResetReasonPersistentDrift, why)
}

func driftCorrectionSignature(a db.DriftCorrectionAssessment) string {
	var b strings.Builder
	for _, r := range a.Reasons {
		b.WriteString("t:")
		b.WriteString(r)
		b.WriteByte(';')
	}
	for _, g := range a.Goals {
		b.WriteString("g")
		b.WriteString(strconv.FormatInt(g.GoalID, 10))
		b.WriteByte(':')
		for i, r := range g.Reasons {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(r)
		}
		b.WriteByte(';')
	}
	return b.String()
}

func formatDriftCorrectionDetail(a db.DriftCorrectionAssessment, wakes int) string {
	var b strings.Builder
	b.WriteString("能力目标阶段性尚未取得高危/凭据/立足点级突破：")
	for _, g := range a.Goals {
		age := "从未有证明证据"
		if g.LastEvidenceAge >= 0 {
			age = fmt.Sprintf("最近证据 %d 分钟前", g.LastEvidenceAge)
		}
		fmt.Fprintf(&b, "goal-%d「%s」info/surface=%d，线索标签事实=%d，medium finding=%d，high finding=%d，foothold=%d，credential=%d，%s，直接零产出分支=%d（%s）；",
			g.GoalID, clipGapText(g.Text, 60), g.InfoFacts, g.ClueFacts, g.MediumFindings, g.HighFindings, g.Footholds, g.Credentials, age, g.DirectNoYield, strings.Join(g.Reasons, ","))
	}
	for _, r := range a.Reasons {
		if r == "off_goal_yield_share" {
			fmt.Fprintf(&b, "任务级：未绑定目标的 live 意图 %d 条，未绑定分支产出了 %d/%d 条证据（%.0f%%）；",
				a.OffGoalLiveIntents, int(a.UnlinkedYieldShare*float64(a.YieldedFacts)+0.5), a.YieldedFacts, a.UnlinkedYieldShare*100)
		}
	}
	fmt.Fprintf(&b, "这是第 %d 次破局发散提醒。", wakes)
	if wakes >= 3 {
		b.WriteString("多轮尝试仍未突破：建议跳出已停滞路径，大胆横向发散至新的攻击面、协议/接口、隐藏业务流程、前置源码/JS/API 契约审计或组合利用链；仅在授权范围内所有实质技术路线确已穷尽时，才评估 abandon_goal。")
	}
	return b.String()
}

// ---------- settling 状态 ----------

func (e *Engine) isSettling(taskID string) bool {
	v, _ := e.settling.Load(taskID)
	b, _ := v.(bool)
	return b
}

// markSettling flips settling on; returns true only for the first caller.
func (e *Engine) markSettling(taskID string) bool {
	e.dispatchMu.Lock()
	defer e.dispatchMu.Unlock()
	_, loaded := e.settling.LoadOrStore(taskID, true)
	return !loaded
}

// ---------- 在跑计数(worker.Execute + planner.Plan),用于 drain ----------

func (e *Engine) inflightCounter(taskID string) *int64 {
	v, _ := e.inflight.LoadOrStore(taskID, new(int64))
	return v.(*int64)
}

// beginTaskOperation atomically registers a task-owned operation unless deletion
// has already installed its barrier. The delete handler can therefore wait for
// inflight==0 without a check-then-start race recreating files after cleanup.
func (e *Engine) beginTaskOperation(taskID string) bool {
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	return e.beginTaskOperationLocked(taskID)
}

// beginTaskOperationLocked registers an operation when the caller already holds deleteMu.RLock().
func (e *Engine) beginTaskOperationLocked(taskID string) bool {
	if e.IsDeleting(taskID) {
		return false
	}
	atomic.AddInt64(e.inflightCounter(taskID), 1)
	return true
}

func (e *Engine) decInflight(taskID string) { atomic.AddInt64(e.inflightCounter(taskID), -1) }

// inflightTotal 是所有任务在跑 run 的总数（planner.Plan + worker.Execute）。关停 drain 用它
// 判断"还有没有人在收尾"。
func (e *Engine) inflightTotal() int64 {
	var total int64
	e.inflight.Range(func(_, v any) bool {
		if n, ok := v.(*int64); ok && n != nil {
			total += atomic.LoadInt64(n)
		}
		return true
	})
	return total
}

func (e *Engine) inflightCount(taskID string) int64 {
	return atomic.LoadInt64(e.inflightCounter(taskID))
}

// ---------- deadline ----------

// taskDeadline returns the task's absolute deadline (unix). Prefers the in-process
// map (stamped this session); falls back to the DB-loaded value (restart), seeding
// the map. 0 = no timeout / not yet stamped.
func (e *Engine) taskDeadline(t *Task) int64 {
	if v, ok := e.deadline.Load(t.ID); ok {
		return v.(int64)
	}
	deadlineAt := t.lifecycleSnapshot().DeadlineAt
	if deadlineAt > 0 {
		e.deadline.Store(t.ID, deadlineAt)
		return deadlineAt
	}
	return 0
}

// resetTerminalRevival clears the per-run settle barriers when a non-timeout
// terminal task (done/policy_blocked/failed) is revived back to running, so
// plannerLoop, workerDispatcher and deadlineCoordinator resume instead of being
// stranded behind the previous terminal settling latch.
func (e *Engine) resetTerminalRevival(taskID string) {
	e.driftSeen.Delete(taskID)
	e.focusReviewSeen.Delete(taskID)
	e.settling.Delete(taskID)
	e.goalDrainIntents.Delete(taskID)
	e.coordStarted.Delete(taskID)
}

// resetTimeoutRevival clears only the per-run timeout state after PostgreSQL has
// atomically committed timeout -> running and reset first_run_at/deadline_at. The
// configured TimeoutSeconds remains on Task, so the next real Planner/Worker run
// stamps a fresh full budget. coordStarted is reset because the coordinator that
// produced the timeout has already completed (or is in its final return path).
func (e *Engine) resetTimeoutRevival(taskID string) {
	e.resetTerminalRevival(taskID)
	e.deadline.Delete(taskID)
	e.stamped.Delete(taskID)
	e.budgetStage.Delete(taskID)
	e.endgameNotified.Delete(taskID) // 复活的任务会重新盖章 deadline，收官期要能再进一次
}

// stampFirstRun records first_run_at + deadline_at on the FIRST real run (LLM ready)
// of a timeout task, once per process. No-op when the task has no timeout.
func (e *Engine) stampFirstRun(t *Task) {
	if t.TimeoutSeconds <= 0 {
		return
	}
	if _, loaded := e.stamped.LoadOrStore(t.ID, true); loaded {
		return
	}
	dl, err := e.m.StampTaskFirstRun(t.ID)
	if err != nil {
		log.Printf("[deadline] task %s 盖章 first_run 失败: %v", t.ID, err)
		e.stamped.Delete(t.ID) // 允许下次重试
		return
	}
	if dl > 0 {
		e.deadline.Store(t.ID, dl)
		log.Printf("[deadline] task %s 首次运行,截止于 %s", t.ID, time.Unix(dl, 0).Format("2006-01-02 15:04:05"))
	}
}

// clockCtx layers the task's TaskClock (absolute deadline) onto a run's context so
// worker/planner can clamp their wall-clock budget and pick per-run vs task-timeout
// wrap-up words. final marks the coordinator-driven terminal planner round.
func (e *Engine) clockCtx(base context.Context, t *Task, final bool) context.Context {
	dl := e.taskDeadline(t)
	if dl <= 0 && !final {
		return base // no timeout → unchanged behavior
	}
	return agent.WithTaskClock(base, agent.TaskClock{DeadlineUnix: dl, EndgameUnix: endgameStartUnix(dl, int64(t.TimeoutSeconds)), Final: final})
}

// 收官期（endgame）是任务的最后一段：优先收敛高确定性链路并做对账；只有直通目标的
// 新高危发现才允许开短平快意图，不再大面积铺广
// （未闭合候选、未销账遗留物、覆盖空白）。sapper 的战役复盘里，"最后 1/4 时间停止开新题 +
// 收尾对账"是四个阶段的最后一击（收官清账比赶工值钱）。
//
// 阈值取"总时长的 15%，夹在 15–60 分钟之间"；总时长不足 30 分钟的任务不切收官期——
// 短任务切出来的"收官期"会占掉大半时间，反而变成"一开工就收尾"。
const (
	endgameRatio     = 0.15
	endgameMinWindow = 15 * time.Minute
	endgameMaxWindow = 60 * time.Minute
	endgameMinTotal  = 30 * time.Minute
)

// endgameStartUnix 算收官期起点（deadline 与总时长都未知时返回 0 = 无收官期）。
// timeoutSec 是任务配置的超时秒数（任务总预算）。
func endgameStartUnix(deadlineUnix, timeoutSec int64) int64 {
	if deadlineUnix <= 0 || timeoutSec <= 0 {
		return 0
	}
	total := time.Duration(timeoutSec) * time.Second
	if total < endgameMinTotal {
		return 0
	}
	w := time.Duration(float64(total) * endgameRatio)
	if w < endgameMinWindow {
		w = endgameMinWindow
	}
	if w > endgameMaxWindow {
		w = endgameMaxWindow
	}
	if w > total/2 {
		w = total / 2
	}
	return deadlineUnix - int64(w.Seconds())
}

// ---------- 协调器 ----------

// startDeadlineCoordinator launches the per-task deadline timer once (idempotent).
// Called from Run() and from the restart reload path, so non-active timeout tasks
// still get settled after their deadline even without live planner/worker loops.
func (e *Engine) startDeadlineCoordinator(ctx context.Context, t *Task) {
	// 超时、token 预算与意图租约看门狗共用这一条协调器：什么都没配的任务也需要它跑
	// 看门狗（预算按设置逐轮判定，未配置则每轮是廉价读）。
	if t == nil {
		return
	}
	e.deleteMu.RLock()
	if e.IsDeleting(t.ID) {
		e.deleteMu.RUnlock()
		return
	}
	tok := new(byte)
	if _, loaded := e.coordStarted.LoadOrStore(t.ID, tok); loaded {
		e.deleteMu.RUnlock()
		return
	}
	rt := e.registerTaskRoutines(ctx, t.ID, 1)
	e.deleteMu.RUnlock()
	runTaskRoutine(rt, func(loopCtx context.Context) {
		defer e.coordStarted.CompareAndDelete(t.ID, tok)
		e.deadlineCoordinator(loopCtx, t)
	})
}

// deadlineCoordinator waits until the task's absolute deadline, then runs the settle
// sequence. Absolute wall-clock: it keeps counting through pauses.
func (e *Engine) deadlineCoordinator(ctx context.Context, t *Task) {
	var lastLeaseSweep time.Time   // 零值 → 首轮立即扫一次，之后按 leaseSweepInterval 节流
	var lastWaitingSweep time.Time // 同上，waiting 对账
	var lastBlockedSweep time.Time // 零值 → 首轮立即扫一次；签名变化才唤醒 planner
	var lastRaceSweep time.Time    // 同上，赛马崩溃窗口修复
	var lastGoalGapSweep time.Time // 同上，目标断粮检查
	var lastDriftSweep time.Time   // 同上，能力目标偏离检查
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) {
			return // already finished (goals met / failed) — nothing to time out
		}
		// 任务已经从 Manager 摘掉（删除完成）：这条协调器已没有所有者。
		//
		// 为什么必须显式判断而不是只靠 ctx：StartDeadlineCoordinator 在**多个**路径上
		// 被调用（Run / 重启恢复 / 归档恢复 / 预算验收），其中有的传的是 Server 级
		// ctx，不会随任务停止而取消。此前这类协调器会一直轮询到进程退出——测试里
		// 就是「用例结束、任务早已删除，goroutine 还活着每 30 秒查一次库」。
		if e.m.TaskByID(t.ID) == nil {
			return
		}
		// 所有者（Manager）已经关闭：同上，这条协调器不该继续查库。
		select {
		case <-e.m.Closed():
			return
		default:
		}

		// 意图租约看门狗：独立节流(30s)，与 timeout/budget 的检查节奏解耦；收尾期间不扫
		// (drain 正在等 Worker 优雅收尾，别用回收打断它)。
		if time.Since(lastLeaseSweep) >= leaseSweepInterval && !e.isSettling(t.ID) {
			lastLeaseSweep = time.Now()
			e.sweepExpiredLeases(t)
		}
		// blocked-only 看门狗：open 意图全被 strict 活跃前置/环/暂停挡住时，
		// worker 没有活可领，planner 也不会收到 worker done。30s 采样一次，
		// 用签名去重，只在阻塞集合/前置状态变化时唤醒。
		if time.Since(lastBlockedSweep) >= blockedSweepInterval && !e.isSettling(t.ID) && !e.IsPaused(t.ID) {
			lastBlockedSweep = time.Now()
			e.sweepBlockedIntents(t)
		}
		// waiting 对账：把已满足的前置唤醒、把前置失效但仍是 open 的收回休眠。
		// 这是唤醒的兜底——进程在"写入事实"与"通知"之间崩溃、或带外写库时，
		// 只有这一层能发现。同时覆盖相反方向的漂移（前置被 supersede 后 open 意图
		// 仍可被 ClaimNode 拦下，但它会一直被 Frontier 反复排到前面，白白占注意力）。
		if time.Since(lastWaitingSweep) >= waitingSweepInterval && !e.isSettling(t.ID) && !e.IsPaused(t.ID) {
			lastWaitingSweep = time.Now()
			e.sweepWaitingIntents(t)
		}
		// 赛马崩溃窗口修复：证据已提交但取消同组兄弟的事务没跑完时，这里补解析。
		// 解析结果与正常路径一样通过 race_won 触发收敛，不新增第二套通知。
		if time.Since(lastRaceSweep) >= raceSweepInterval && !e.isSettling(t.ID) && !e.IsPaused(t.ID) {
			lastRaceSweep = time.Now()
			if outcomes, rerr := t.Store.ResolveOrphanRaces(20); rerr != nil {
				log.Printf("[race] task %s orphan sweep: %v", t.ID, rerr)
			} else {
				for _, o := range outcomes {
					if o.Won {
						log.Printf("[race] task %s orphan repaired: group=%s winner=%d losers=%v", t.ID, o.Group, o.WinnerIntentID, o.Losers)
						t.NotifyRaceWon(o)
					}
				}
			}
		}
		// 目标断粮检查：有未达成目标连续 goalGapWakeAfter 没有任何有产出的活分支时，
		// 主动叫醒 planner。这是把"目标断粮"从"等下一次随机写回顺带看见"变成事件；
		// 每目标节流，不会退化成周期心跳。
		if time.Since(lastGoalGapSweep) >= goalGapSweepInterval && !e.isSettling(t.ID) && !e.IsPaused(t.ID) {
			lastGoalGapSweep = time.Now()
			e.sweepStarvingGoals(t)
		}
		// 能力目标偏离检查：目标有产出但产出类型不对（info/surface/medium），
		// 或大量产出走未绑定目标分支。按签名+冷却唤醒，不是周期心跳。
		if time.Since(lastDriftSweep) >= driftSweepInterval && !e.isSettling(t.ID) && !e.IsPaused(t.ID) {
			lastDriftSweep = time.Now()
			e.maybeWakeDriftCorrection(t)
		}
		// token 预算护栏：70/85/95% 各投递一次收敛提示；达到 100% **暂停任务**，
		// 不终止、不出终局报告——由人决定是否继续。用户继续后同一档预算不再重复打断；
		// 预算值被改过则重新生效（budgetAck 存的是当时的预算值）。
		if budget := e.tokenBudget(); budget > 0 {
			if acked, ok := e.budgetAck.Load(t.ID); !ok || acked.(int64) != budget {
				if used, err := e.m.pg.TokenUsedByTask(t.ID); err == nil {
					stage := BudgetStage(used, budget)
					e.budgetNotice(t, stage, used, budget)
					if stage == "exhausted" {
						e.budgetAck.Store(t.ID, budget)
						// 已经暂停（用户手动暂停/其它策略）就不重复打扰；恢复时
						// startAdmittedTask → AckExhaustedBudget 会接住这次确认。
						if !t.lifecycleSnapshot().Paused && !e.IsPaused(t.ID) {
							if e.tokenBudgetPauseEnabled() {
								e.pauseForBudget(t, used, budget)
							} else {
								e.budgetWarnOnly(t, used, budget)
							}
						}
					}
				}
			}
		}
		dl := e.taskDeadline(t)
		if dl <= 0 {
			nap := deadlinePollInterval
			if t.TimeoutSeconds <= 0 && e.tokenBudget() <= 0 {
				nap = deadlineMaxSleep
			}
			if sleepCtx(ctx, nap) { // not yet stamped / no timeout & no token budget
				return
			}
			continue
		}
		if remaining := time.Until(time.Unix(dl, 0)); remaining > 0 {
			// 收官期入口：每任务只提醒一次，把对账清单推进下一轮规划。核心作用是让
			// "最后一小时"切到收尾节奏（停止扩面 + 对账），而不是等超时那一刻才想。
			if eg := endgameStartUnix(dl, int64(t.TimeoutSeconds)); eg > 0 && time.Now().Unix() >= eg {
				if _, loaded := e.endgameNotified.LoadOrStore(t.ID, true); !loaded {
					e.emitActivity(t, db.Activity{Worker: "planner", Kind: "system",
						Summary: "进入收官期：优先收敛高确定性链路并收尾；仅直通目标的新高危发现可开短意图"})
					t.NotifyReconcile(e.reconcileChecklist(t))
				}
			}
			nap := remaining
			if nap > deadlineMaxSleep {
				nap = deadlineMaxSleep
			}
			if sleepCtx(ctx, nap) {
				return
			}
			continue
		}
		// Goal drain may already own the barrier, or the task may be paused right as
		// deadline/goal_drain unwinds. Do not turn a paused task into timeout here.
		if e.isSettling(t.ID) || e.IsPaused(t.ID) || t.lifecycleSnapshot().Paused {
			if sleepCtx(ctx, deadlinePollInterval) {
				return
			}
			continue
		}
		e.settleTask(ctx, t, "到达超时上限", "timeout")
		return
	}
}

// sweepExpiredLeases is the intent-lease watchdog: a running intent whose heartbeat
// stopped for longer than db.IntentLeaseTTL is a zombie (its worker hung or died). Each
// is cancelled with a named cause — a live-but-stalled run settles itself back to open —
// and reclaimed to 'open' in the DB so the pool re-runs it from its transcript.
func (e *Engine) sweepExpiredLeases(t *Task) {
	leases, err := t.Store.ExpiredIntentLeases()
	if err != nil || len(leases) == 0 {
		return
	}
	for _, l := range leases {
		// P13：这条意图还有托管长任务在跑——心跳停不是因为 worker 僵死，而是收尾门
		// 主动把意图留在 running 等执行落地。租约过期是预期内的（无人续租），回收会
		// 把意图从观察者手里抢走，跳过；执行收束后观察者自会放它回 open。
		if execs := e.m.Executions(); execs != nil {
			active, err := execs.ActiveForIntent(l.IntentID)
			if err != nil || len(active) > 0 {
				continue
			}
		}
		live := e.cancelWork(l.IntentID, agent.AbortWorkLeaseExpired, l.Generation)
		reopened, err := t.Store.ReopenExpiredIntent(l.IntentID, l.Owner, l.Generation)
		if err != nil {
			log.Printf("[lease] task %s 意图 #%d 回收失败: %v", t.ID, l.IntentID, err)
			continue
		}
		if !reopened {
			continue // 扫描与回收之间被续租/收尾——竞态输者静默退出
		}
		seen := "未知"
		if l.LastSeen != nil {
			seen = l.LastSeen.Format("2006-01-02 15:04:05")
		}
		log.Printf("[lease] task %s 意图 #%d(owner=%s) 心跳停止(最后 %s)，回收重派(live work=%v)", t.ID, l.IntentID, l.Owner, seen, live)
		uid := l.IntentID
		e.emitActivity(t, db.Activity{NodeID: &uid, Worker: "system", Kind: "system",
			Summary: "意图租约到期回收",
			Detail:  fmt.Sprintf("owner=%s 心跳停止超过 %s，意图已退回 open 重新领取（worker 从既有 transcript 续跑，已写入的产出保留）", l.Owner, db.IntentLeaseTTL)})
		t.NotifyRequeued(l.IntentID, "意图租约到期回收，退回 open 重新领取") // 图里出现了重新可领的意图 → 结构化唤醒 planner & workers
	}
}

// sweepBlockedIntents wakes the planner when open intents exist but none are
// claimable (strict dependency cycle, paused prerequisite, or any other live
// prerequisite combination). The signature includes the blocked intent ids and
// their prerequisite states, so a persistent block wakes once instead of every
// 30 seconds; a changed block wakes again.
type blockedWatchState struct {
	sig      string
	lastWake time.Time
	retries  int
}

var blockedWatchBackoffs = [...]time.Duration{
	2 * time.Minute,
	5 * time.Minute,
	10 * time.Minute,
}

func (e *Engine) sweepBlockedIntents(t *Task) {
	if e == nil || t == nil || e.IsPaused(t.ID) || e.IsDeleting(t.ID) {
		return
	}
	snap, err := t.Store.IntentDispatchSnapshot()
	if err != nil {
		return
	}
	exploreRunning, exploreClaimable := snap.ExploreWorkCounts()
	if snap.Open == 0 || exploreRunning > 0 || exploreClaimable > 0 {
		// waiting-only：没有可领的 open、没有在跑，但还有休眠意图。这不该
		// 静默——可能是 fact 永远不来（key 型 requires 依赖 claim_key，worker
		// 很少写），也可能是前置条件设计错了。用同一套签名+退避让 planner
		// 看见一次（它能看到 waiting_total 与 missing 明细），而不是永远沉默。
		// 注意：不能先 Delete 再调用 wakeOnWaitingOnly，否则退避状态永远 miss，
		// 会退化成每 30 秒一次的心跳。
		if snap.Open == 0 && snap.Running == 0 && snap.Claimable == 0 && snap.Waiting > 0 {
			e.wakeOnWaitingOnly(t)
			return
		}
		e.blockedSignature.Delete(t.ID)
		return
	}
	sig, err := t.Store.BlockedIntentSignature()
	if err != nil || sig == "" {
		return
	}
	now := time.Now()
	if last, ok := e.blockedSignature.Load(t.ID); ok {
		if prev, ok := last.(blockedWatchState); ok && prev.sig == sig {
			if prev.retries >= len(blockedWatchBackoffs) || e.ActiveLLMCalls(t.ID) > 0 {
				return
			}
			if e.m != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
				return
			}
			wait := blockedWatchBackoffs[prev.retries]
			if now.Sub(prev.lastWake) < wait {
				return
			}
			e.blockedSignature.Store(t.ID, blockedWatchState{
				sig:      sig,
				lastWake: now,
				retries:  prev.retries + 1,
			})
			log.Printf("[blocked] task %s 阻塞持续未解（%s 第 %d 次退避补唤），再次唤醒 planner", t.ID, sig, prev.retries+1)
			t.Notify()
			return
		}
	}
	e.blockedSignature.Store(t.ID, blockedWatchState{sig: sig, lastWake: now})
	log.Printf("[blocked] task %s 有 %d 条 open 意图没有活跃前置可派，唤醒 planner 解阻", t.ID, snap.Open)
	t.Notify()
}

// settleTask runs the ordered settle sequence once (§4 steps ①–⑥).
//
// why 说明"为什么收尾"（超时/预算耗尽/探索策略停摆），进日志与时间线；
// fallback 是非 met 时的终态（默认 timeout；策略停摆用 policy_blocked——
// 把"策略封死"显示成"已超时"是事实错误，而本设计的全部价值就在理由明确）。
func (e *Engine) settleTask(ctx context.Context, t *Task, why string, fallback string) {
	if e.IsPaused(t.ID) || t.lifecycleSnapshot().Paused {
		return
	}
	if !e.markSettling(t.ID) {
		return
	}
	if why == "" {
		why = "到达超时上限"
	}
	if fallback == "" {
		fallback = "timeout"
	}
	log.Printf("[deadline] task %s %s,进入收尾时序", t.ID, why)
	e.promoteTaskKnowledge(t)

	// ④ 等在跑 worker/planner drain(在跑 run 因夹逼的 MaxDuration 自行进收尾);
	// 超过 grace 仍未清空 → 硬 cancel 该任务 exec ctx(settling-aware 分支正确归类)。
	hardStop := time.Now().Add(settleDrainGrace)
	for {
		execs := e.m.Executions()
		pendingExecs := 0
		if execs != nil {
			active, err := execs.ActiveForTask(t.ID)
			if err != nil {
				pendingExecs = -1
			} else {
				pendingExecs = len(active)
			}
		}
		if e.inflightCount(t.ID) == 0 && pendingExecs == 0 {
			break
		}
		if time.Now().After(hardStop) {
			pendingLabel := fmt.Sprintf("%d 个", pendingExecs)
			if pendingExecs < 0 {
				pendingLabel = "未知"
			}
			log.Printf("[deadline] task %s drain 超时(%s),硬取消在跑 run（托管执行：%s）", t.ID, settleDrainGrace, pendingLabel)
			e.cancelExec(t.ID, agent.AbortSettleDrainTimeout)
			// P13：任务收尾不等长任务——托管执行一并取消（收尾后没人再读它的输出）。
			if n := e.m.CancelTaskExecutions(t.ID, "任务收尾，执行被取消"); n > 0 {
				log.Printf("[deadline] task %s 收尾取消 %d 个在跑执行", t.ID, n)
			}
			_ = sleepCtx(ctx, 3*time.Second) // 给 worker 分支一点时间落库/归类
			break
		}
		if sleepCtx(ctx, 500*time.Millisecond) {
			return // 引擎整体关停
		}
	}

	// ⑤ 终局一轮 planner(任务超时词,最后目标判定,不产新意图)。先推进对账清单：
	// 终局轮是模型最后一次能"把已做的事说清楚"的机会。
	t.NotifyReconcile(e.reconcileChecklist(t))
	met := e.runFinalPlannerRound(ctx, t)
	if !e.beginTaskOperation(t.ID) {
		return
	}
	defer e.decInflight(t.ID)

	// ⑥ 定终态(带守卫):met → done(completed);否则 timeout。若常规路径已先落 done,
	// 守卫(SetTaskStatusGuardedWithPruned)会拒绝覆盖,保留 completed 语义;若由本分支
	// 落 done,同事务软删除遗留未执行(open)的非清理意图。
	status := fallback
	if met {
		status = "done"
	}
	won, pruned, err := e.m.SetTaskStatusGuardedWithPruned(t.ID, status)
	switch {
	case err != nil:
		log.Printf("[deadline] task %s 落终态失败: %v", t.ID, err)
	case won:
		e.cancelWatchersForTask(t.ID)
		e.completionWarn.Delete(t.ID)
		e.blockedSignature.Delete(t.ID)
		e.driftSeen.Delete(t.ID)
		e.focusReviewSeen.Delete(t.ID)
		e.budgetStage.Delete(t.ID)
		e.notifyTaskSettled(t.ID)
		e.emitPrunedIntentsOnGoalDone(t, pruned)
		e.warnFindingsMissingReport(t)
		log.Printf("[deadline] task %s 收尾完成,终态=%s", t.ID, status)
	default:
		log.Printf("[deadline] task %s 收尾时已是终态,保留原状态", t.ID)
	}
}

// runFinalPlannerRound drives exactly ONE terminal planner round with the
// task-timeout planner words (final goal judgment; no new intents). Waits for the
// LLM to be ready (bounded by ctx) so a completable task isn't mis-judged timeout.
func (e *Engine) runFinalPlannerRound(ctx context.Context, t *Task) (met bool) {
	if e.IsDeleting(t.ID) {
		return false
	}
	planner, _ := e.snapshotFor(t)
	for planner == nil {
		if sleepCtx(ctx, deadlinePollInterval) {
			return false
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) {
			return false
		}
		if e.IsDeleting(t.ID) {
			return false
		}
		planner, _ = e.snapshotFor(t)
	}
	// 独立 ctx(不挂 execCancel,避免 pause/硬 cancel 打断这最后一轮),带 Final 注入任务超时词。
	fctx := e.clockCtx(ctx, t, true)
	if !e.beginTaskOperation(t.ID) {
		return false
	}
	defer e.decInflight(t.ID)
	emit := func(r db.Activity) { e.emitActivity(t, r) }
	e.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
		Summary: fmt.Sprintf("任务超时收尾·终局判定(第 %d 轮)", e.nextPlannerRound(t.ID))})
	tTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
	e.BeginLLMCall(t.ID)
	met, reason, err := planner.Plan(fctx, tTaskID, e.m.assets, t.Store, t.Goal, t.drainTriggers(), emit)
	e.EndLLMCall(t.ID)
	if err != nil {
		log.Printf("[deadline] task %s 终局规划出错: %v", t.ID, err)
	} else if met {
		log.Printf("[deadline] task %s 终局判定目标达成: %s", t.ID, reason)
	}
	return met
}

// warnFindingsMissingReport logs and emits a non-blocking reminder at task settlement
// when confirmed/active findings still have empty detailed report markdown.
func (e *Engine) warnFindingsMissingReport(t *Task) {
	if e == nil || t == nil || e.m == nil || e.m.pg == nil {
		return
	}
	tid, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil || tid <= 0 {
		return
	}
	missing, err := e.m.pg.FindingsMissingReport(tid, 10)
	if err != nil || len(missing) == 0 {
		return
	}
	msg := fmt.Sprintf("任务收尾提醒：尚有 %d 条活跃发现缺少详细分析正文，交付前建议核对或补写", len(missing))
	log.Printf("[report] task %s %s", t.ID, msg)
	e.emitActivity(t, db.Activity{
		Worker:  "reporter",
		Kind:    "report_gap",
		Summary: msg,
	})
}

// sweepStarvingGoals wakes the planner when an open goal has had no productive
// live branch for goalGapWakeAfter. The planner loop is purely event-driven, so
// without this a goal whose queued branches keep spinning produces no trigger and
// the planner is never asked to re-plan it. Throttled per goal: one wake per
// goalGapWakeAfter window, independent of the 30s sampling cadence.
type goalGapState struct {
	since time.Time
	last  time.Time
}

type goalGapTracker struct {
	mu   sync.Mutex
	seen map[int64]goalGapState
}

func (e *Engine) sweepStarvingGoals(t *Task) {
	if e == nil || t == nil || e.IsPaused(t.ID) || e.IsDeleting(t.ID) {
		return
	}
	gapIDs, err := t.Store.OpenGoalGapIDs(16)
	var tr *goalGapTracker
	if v, ok := e.goalGapSeen.Load(t.ID); ok {
		tr, _ = v.(*goalGapTracker)
	}
	if tr == nil {
		tr = &goalGapTracker{seen: map[int64]goalGapState{}}
		e.goalGapSeen.Store(t.ID, tr)
	}
	if err != nil || len(gapIDs) == 0 {
		tr.mu.Lock()
		clear(tr.seen)
		tr.mu.Unlock()
		if len(gapIDs) == 0 {
			e.goalGapSeen.Delete(t.ID)
		}
		return
	}
	now := time.Now()
	live := make(map[int64]bool, len(gapIDs))
	names := make([]string, 0, len(gapIDs))
	woken := 0
	tr.mu.Lock()
	for _, gid := range gapIDs {
		live[gid] = true
		st, ok := tr.seen[gid]
		if !ok {
			// First observation: start the clock, do not wake yet.
			tr.seen[gid] = goalGapState{since: now}
			continue
		}
		if now.Sub(st.since) < goalGapWakeAfter {
			continue
		}
		if !st.last.IsZero() && now.Sub(st.last) < goalGapWakeAfter {
			continue
		}
		st.last = now
		tr.seen[gid] = st
		woken++
		if n, nerr := t.Store.GetNode(gid); nerr == nil && n != nil {
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(n.Payload, &p)
			names = append(names, fmt.Sprintf("goal-%d「%s」", gid, clipGapText(p.Text, 120)))
		}
	}
	for gid := range tr.seen {
		if !live[gid] {
			delete(tr.seen, gid)
		}
	}
	tr.mu.Unlock()
	if woken == 0 {
		return
	}
	detail := "以下目标已有 " + goalGapWakeAfter.String() + " 没有任何有产出的活分支：" + strings.Join(names, "；") +
		"（无 live 分支 / 只有 waiting / 分支全部零产出）。"
	log.Printf("[goal-gap] task %s wake planner: %s", t.ID, detail)
	t.NotifyGoalGap(detail)
}

func clipGapText(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// sweepWaitingIntents reconciles the sleeping (waiting) intent set:
//
//  1. woken := intents whose requirements just became satisfied → back to 'open'
//     (usually already done by the write-path hook; this catches crash windows
//     and out-of-band writers);
//  2. parked := open intents whose requirements reverted to unsatisfied → back
//     to 'waiting' (a prerequisite fact was superseded); ClaimNode would refuse
//     them anyway, but leaving them open keeps them at the head of the frontier
//     and burns planner attention for nothing.
//
// A wake also kicks the worker dispatcher so the intent is claimable immediately
// rather than on the next 800ms tick after the planner round.
func (e *Engine) sweepWaitingIntents(t *Task) {
	if e == nil || t == nil {
		return
	}
	parked, err := t.Store.ParkUnreadyOpenIntents(200)
	if err != nil {
		return
	}
	woken, err := t.Store.AwakenWaitingIntents()
	if err != nil {
		return
	}
	if len(woken) > 0 {
		log.Printf("[waiting] task %s: %d 条休眠意图前置已满足，转回待领", t.ID, len(woken))
		t.NotifyWake(woken, 0)
		return
	}
	if parked > 0 {
		// 收回休眠不直接唤醒 planner（那只是清理，不是进展），但要把
		// waiting-only 的情况交给 blocked 看门狗统一处理。
		log.Printf("[waiting] task %s: %d 条 open 意图前置已失效，收回休眠", t.ID, parked)
	}
}

// wakeOnWaitingOnly wakes the planner (with the same signature + backoff
// discipline as the blocked watchdog) when the task has only sleeping intents
// left and nothing claimable. A sleeping intent can be legitimate (the branch
// genuinely waits for a prerequisite that an in-flight worker will produce), so
// this is not an error path — but it must never be silent forever, because a
// key-based requirement has no timeout and a typo in requires would otherwise
// park the direction for the rest of the task.
func (e *Engine) wakeOnWaitingOnly(t *Task) {
	sig, err := t.Store.WaitingIntentSignature()
	if err != nil || sig == "" {
		return
	}
	sig = "waiting:" + sig
	now := time.Now()
	if last, ok := e.blockedSignature.Load(t.ID); ok {
		if prev, ok := last.(blockedWatchState); ok && prev.sig == sig {
			if prev.retries >= len(blockedWatchBackoffs) || e.ActiveLLMCalls(t.ID) > 0 {
				return
			}
			if e.m != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
				return
			}
			wait := blockedWatchBackoffs[prev.retries]
			if now.Sub(prev.lastWake) < wait {
				return
			}
			e.blockedSignature.Store(t.ID, blockedWatchState{sig: sig, lastWake: now, retries: prev.retries + 1})
			log.Printf("[waiting] task %s 仅有休眠意图且等待未变化（第 %d 次退避补唤），唤醒 planner 复核 requirements", t.ID, prev.retries+1)
			t.Notify()
			return
		}
	}
	e.blockedSignature.Store(t.ID, blockedWatchState{sig: sig, lastWake: now})
	log.Printf("[waiting] task %s 仅有休眠意图且无可派任务，唤醒 planner 复核 requirements", t.ID)
	t.Notify()
}
