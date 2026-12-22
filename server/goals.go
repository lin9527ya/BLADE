package server

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

type goalSpec struct {
	Text       string
	VulnClass  string
	Acceptance string
}

// launchTask runs the shared post-creation sequence for a task created via ANY
// path (HTTP createTask 或 orchestration spawn_task),避免两处复制粘贴:
//  1. seed 根资产,喂给事件驱动 loop;
//  2. 可选种子意图,worker 免等首轮 planner 直接开跑;
//  3. 后台异步做目标分解(发「第 0 轮目标拆解」round + LLM 分解步骤 + 逐条 goal,页面可见),
//     分解完再 engine.Run —— 引擎在 goal 节点就绪后才启动,避免 planner 抢在 goal 之前跑的竞态。
//
// 异步(goroutine)所以调用方立即返回,两条路径行为一致:秒建任务、后台拆目标。
func (s *Server) launchTask(t *Task, seedText string, seedFirstIntent bool) {
	if !s.engine.beginTaskOperation(t.ID) {
		return
	}
	s.seed(t, seedText)
	s.primeTaskScope(t)
	if seedFirstIntent {
		s.seedFirstIntent(t)
	}
	// 若任务创建时范围内已有带指纹的资产，立即按命中打法自动生成验证意图；
	// 不等首轮 Planner 决定是否要「顺手」派单。
	s.seedPlaybookValidationsForTask(t)
	s.engine.decInflight(t.ID)
	if _, err := s.admitTask(t, "bootstrap"); err != nil {
		log.Printf("[concurrency] task %s 启动失败: %v", t.ID, err)
	}
}

// prepareTaskPaused seeds task assets/scope/playbooks like launchTask, but leaves the task
// cleanly paused before bootstrap admission so mobile operators can finish device provisioning
// or login before the Planner/Workers begin spending tokens.
func (s *Server) prepareTaskPaused(t *Task, seedText string, seedFirstIntent bool) {
	if !s.engine.beginTaskOperation(t.ID) {
		return
	}
	s.seed(t, seedText)
	s.primeTaskScope(t)
	if seedFirstIntent {
		s.seedFirstIntent(t)
	}
	s.seedPlaybookValidationsForTask(t)
	s.engine.decInflight(t.ID)
	if _, err := s.applyTaskControl(t, "pause"); err != nil {
		log.Printf("[task] task %s start_paused 暂停失败: %v", t.ID, err)
	}
}

// primeTaskScope 在首轮规划前补一次同根范围：target 策略由 seed 的 root/company 行覆盖，
// exact 策略按旧行为（受 coverage 开关）扫一次已登记兄弟资产。
func (s *Server) primeTaskScope(t *Task) {
	if t == nil {
		return
	}
	as := s.m.Assets()
	if as == nil {
		return
	}
	taskID := parseIntDefault(t.ID)
	if taskID <= 0 || as.TaskAssetScopePolicy(taskID) == db.AssetScopePolicyTarget {
		return
	}
	if !as.CoverageEnabled(taskID) {
		return
	}
	if _, err := as.SweepSiblingScope(taskID, "任务启动时补入同注册域已登记资产"); err != nil {
		log.Printf("[scope] task %s 启动范围补全失败: %v", t.ID, err)
	}
}

func (s *Server) startTaskEngine(t *Task) {
	ctx := s.engine.execContextFor(s.ctx, t.ID)
	if ctx.Err() != nil || s.engine.IsDeleting(t.ID) {
		return
	}
	s.engine.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
		Summary: "第 0 轮目标拆解"})
	goals := s.createGoals(ctx, t, func(r db.Activity) {
		s.engine.emitActivity(t, r)
	})
	// Goals (or the raw-goal fallback) are now persisted. Release the bootstrap
	// gate before Run so setActive can no longer trigger a goalless completion.
	s.engine.EndDecomposing(t.ID)
	if ctx.Err() != nil || s.engine.IsDeleting(t.ID) {
		return
	}
	for _, g := range goals {
		summary := g.Text
		if g.VulnClass != "" {
			summary = fmt.Sprintf("[%s] %s", g.VulnClass, g.Text)
		}
		s.engine.emitActivity(t, db.Activity{Worker: "planner", Kind: "text", Summary: summary})
	}
	if ctx.Err() != nil || s.engine.IsDeleting(t.ID) {
		return
	}
	s.engine.Run(s.ctx, t)
}

// admissionCapacity combines the optional task-concurrency cap with the
// exclusive egress-group pool. Both are independent hard capacities: three
// groups permit at most three pooled tasks even when the concurrency feature is
// off, and five concurrency slots with three groups permit at most three.
type admissionCapacity struct {
	enabled     bool
	limit       int
	poolLimited bool
	concEnabled bool
	concLimit   int
	poolCap     int
}

func (s *Server) admissionCapacity() admissionCapacity {
	concEnabled, concLimit := s.m.ConcurrencyLimit()
	poolCap := s.m.TaskEgressCapacity()
	c := admissionCapacity{concEnabled: concEnabled, concLimit: concLimit, poolCap: poolCap}
	switch {
	case concEnabled && poolCap > 0:
		c.enabled = true
		c.limit = min(concLimit, poolCap)
		c.poolLimited = poolCap <= concLimit
	case concEnabled:
		c.enabled = true
		c.limit = concLimit
	case poolCap > 0:
		c.enabled = true
		c.limit = poolCap
		c.poolLimited = true
	}
	return c
}

// admissionFull reports whether an additional task would exceed either cap.
// Pool occupancy is counted by held group leases, not by every running task:
// a task that fell back to the shared default group no longer occupies a pool
// slot (though it still occupies a concurrency slot when that cap is on).
func (s *Server) admissionFull(excludeID string, c admissionCapacity) bool {
	if !c.enabled {
		return false
	}
	if c.concEnabled && s.runningTaskCount(excludeID) >= c.concLimit {
		return true
	}
	return c.poolCap > 0 && s.m.TaskEgressInUse() >= c.poolCap
}

// admissionSlots is the number of queued tasks that may be promoted right now.
func (s *Server) admissionSlots(excludeID string, c admissionCapacity) int {
	slots := 0
	first := true
	if c.concEnabled {
		slots = c.concLimit - s.runningTaskCount(excludeID)
		first = false
	}
	if c.poolCap > 0 {
		if n := c.poolCap - s.m.TaskEgressInUse(); first || n < slots {
			slots = n
		}
	}
	if slots < 0 {
		return 0
	}
	return slots
}

func (s *Server) occupiesConcurrencySlot(t *Task) bool {
	if t == nil {
		return false
	}
	lifecycle := t.lifecycleSnapshot()
	if lifecycle.Queued || lifecycle.Paused || isTerminalStatus(lifecycle.Status) {
		return false
	}
	// Deletion temporarily pauses the Engine but has not committed yet. Preserve
	// the task's slot until PostgreSQL deletion succeeds; otherwise FIFO promotion
	// during the drain window could over-admit if deletion later aborts and the
	// persisted running task is restored.
	if s.engine.IsDeleting(t.ID) {
		return true
	}
	return !s.engine.IsPaused(t.ID) && (s.engine.ReadyFor(t) || s.engine.ActiveLLMCalls(t.ID) > 0)
}

func (s *Server) runningTaskCount(excludeID string) int {
	count := 0
	for _, task := range s.m.List() {
		if task.ID != excludeID && s.occupiesConcurrencySlot(task) {
			count++
		}
	}
	return count
}

// admitTask is the single admission path for new, resumed, rerun and follow-up
// work. It atomically either starts the task or appends it to the persistent FIFO
// queue. mode is bootstrap for a freshly-created task and resume otherwise.
func (s *Server) admitTask(t *Task, mode string) (queued bool, err error) {
	return s.admitTaskWhen(t, mode, false)
}

// admitPausedTask is the task-control resume path. The paused precondition is
// checked under the same scheduler lock as admission so a concurrent pause,
// dequeue or FIFO promotion cannot leave database and Engine state divergent.
func (s *Server) admitPausedTask(t *Task) (queued bool, err error) {
	return s.admitTaskWhen(t, "resume", true)
}

func (s *Server) admitTaskWhen(t *Task, mode string, requirePaused bool) (queued bool, err error) {
	if t == nil {
		return false, fmt.Errorf("task not found")
	}
	if mode != "bootstrap" {
		mode = "resume"
	}
	s.concMu.Lock()
	defer s.concMu.Unlock()
	// Delete installs its barrier under concMu as well. Re-resolve after acquiring
	// the lock so a request that captured a task pointer before successful deletion
	// cannot revive that stale handle after StopTask clears its Engine maps.
	current, exists := s.m.Task(t.ID)
	if !exists || current != t || s.engine.IsDeleting(t.ID) {
		return false, fmt.Errorf("task is being deleted")
	}
	if !s.engine.beginTaskOperation(t.ID) {
		return false, fmt.Errorf("task is being deleted")
	}
	defer s.engine.decInflight(t.ID)
	lifecycle := t.lifecycleSnapshot()
	if requirePaused {
		if isTerminalStatus(lifecycle.Status) {
			return false, fmt.Errorf("终态任务不能执行继续")
		}
		if !lifecycle.Paused {
			return false, fmt.Errorf("仅已暂停的任务可以继续")
		}
		mode = s.resumeAdmissionMode(t)
	}
	wasTerminal := isTerminalStatus(lifecycle.Status)
	wasPaused := lifecycle.Paused || s.engine.IsPaused(t.ID)
	wasQueued := lifecycle.Queued
	engineWasPaused := s.engine.IsPaused(t.ID)
	capacity := s.admissionCapacity()
	enabled, limit := capacity.enabled, capacity.limit
	ready := s.engine.ReadyFor(t)

	// Work added to a task that is already admitted only needs a wake-up. This
	// matters when the configured limit was lowered below the current running
	// count: an existing task must not suddenly mark itself queued while its
	// planner/workers are still live. Still compare-and-commit the persisted
	// status: a concurrent terminal transition must win instead of being silently
	// reported as a successful follow-up admission.
	if !wasTerminal && !wasPaused && !wasQueued && s.engine.Started(t.ID) && (!enabled || ready) {
		if err := s.m.ApplyTaskAdmission(t.ID, lifecycle.Status, lifecycle.Status, false, "resume", false); err != nil {
			return false, err
		}
		// An already-running task cannot be queued retroactively (that would
		// strand live loops), but it should still get a pool lease if one is
		// free. No slot here means it keeps using the global proxy.
		if enabled {
			_, _ = s.m.ClaimTaskEgress(t.ID)
		}
		s.startAdmittedTask(t, "resume")
		return false, nil
	}

	// Preserve the original first-run mode across repeated admissions. Legacy
	// queued rows have an empty queue_mode, so infer bootstrap from their graph.
	if wasQueued {
		switch lifecycle.QueueMode {
		case "bootstrap":
			mode = "bootstrap"
		case "":
			mode = s.resumeAdmissionMode(t)
		}
	}

	readyBacklog := enabled && s.hasReadyQueuedTask(t.ID)
	atCapacity := capacity.enabled && s.admissionFull(t.ID, capacity)
	shouldQueue := enabled && (!ready || readyBacklog || atCapacity)
	var egressClaim TaskEgressClaim
	egressBlocked := false
	if !shouldQueue {
		claim, claimErr := s.m.ClaimTaskEgress(t.ID)
		if claimErr != nil {
			return false, claimErr
		}
		egressClaim = claim
		if claim.Pooled && claim.Group == "" {
			// Another running task owns every exclusive group. Queue instead of
			// sharing an exit IP or silently switching to the global proxy.
			shouldQueue = true
			egressBlocked = true
		}
	}

	// Install the execution barrier before reviving a terminal/paused task. Without
	// this ordering, its already-running worker loops can claim the newly-opened
	// intent in the gap between status=running and queued=true.
	if shouldQueue || wasTerminal || wasPaused || wasQueued {
		s.engine.Pause(t.ID, agent.Causef("queued_for_admission", "任务等待运行准入",
			"任务正在等待并发队列或准入状态提交，本次执行已停止；只有获得运行槽后才会重新领取意图"))
	}

	status := lifecycle.Status
	if wasTerminal {
		status = "running"
	}
	// 首次准入把 created→running 落库：以前 DB 一直停在 created，只有内存里的
	// 派生状态是 running，外部 API/报表看到的是「从未开始」。排队阶段保持 created，
	// 真正出队开始跑时再落 running（reconcile 会再次走本函数）。
	if status == "created" && !shouldQueue {
		status = "running"
	}
	if err := s.m.ApplyTaskAdmission(t.ID, lifecycle.Status, status, shouldQueue, mode, wasQueued); err != nil {
		if egressClaim.Acquired {
			s.m.ReleaseTaskEgress(t.ID)
		}
		if !engineWasPaused && !wasPaused && !wasQueued {
			s.engine.Resume(t)
		}
		return false, err
	}
	if wasTerminal && status == "running" {
		if lifecycle.Status == "timeout" {
			// ApplyTaskAdmission reset this timed-out run's persisted clock. Clear the
			// matching Engine gates before either parking it in FIFO or starting work;
			// otherwise the old settling flag would make every worker skip forever.
			s.engine.resetTimeoutRevival(t.ID)
		} else {
			// done/policy_blocked/failed 结束时 goalDrain / settleTask 仍将 settling 留在
			// 内存中防晚到领取；复活时一并清掉，避免同一进程内继续任务被旧门禁锁死。
			s.engine.resetTerminalRevival(t.ID)
		}
	}
	if shouldQueue {
		if !wasQueued {
			summary := fmt.Sprintf("已排队：达到并发上限 %d，等待空位后自动开始", limit)
			switch {
			case !ready:
				summary = "已排队：当前没有可运行的 LLM 配置，配置恢复后自动开始"
			case egressBlocked:
				summary = fmt.Sprintf("已排队：节点池 %d 个出口组均已占用，等待空位后自动开始", limit)
			case readyBacklog:
				summary = "已排队：已有更早的任务等待运行，将按 FIFO 顺序自动开始"
			case capacity.poolLimited:
				summary = fmt.Sprintf("已排队：达到节点池上限 %d，等待空位后自动开始", limit)
			}
			s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: summary})
		}
		return true, nil
	}
	s.startAdmittedTask(t, mode)
	return false, nil
}

func (s *Server) hasReadyQueuedTask(excludeID string) bool {
	for _, task := range s.m.List() {
		lifecycle := task.lifecycleSnapshot()
		if task.ID != excludeID && lifecycle.Queued && !lifecycle.Paused && !isTerminalStatus(lifecycle.Status) && s.engine.ReadyFor(task) {
			return true
		}
	}
	return false
}

func (s *Server) startAdmittedTask(t *Task, mode string) {
	// 预算耗尽暂停后，用户点「继续」= 已确认超支：同一档预算不再重复打断。
	// 放在 Run/Resume 之前，避免协调器在恢复的第一轮又把它暂停。
	s.engine.AckExhaustedBudget(t)
	if mode == "bootstrap" {
		if !s.engine.beginTaskOperation(t.ID) {
			return
		}
		// A first-run task may have kept the Engine pause barrier while waiting
		// in the concurrency queue. Clear it only after operation admission, or
		// startTaskEngine's first execContextFor call would return a cancelled
		// context and silently strand the dequeued task.
		if s.engine.IsPaused(t.ID) {
			s.engine.Resume(t)
		}
		s.engine.BeginDecomposing(t.ID)
		goSafe("goals/start-engine", nil, func() {
			defer s.engine.decInflight(t.ID)
			defer s.engine.EndDecomposing(t.ID)
			s.startTaskEngine(t)
		})
		return
	}
	s.engine.Run(s.ctx, t)
	s.engine.Resume(t)
	// Run returns early for an already-started task. Explicitly ensure a timeout
	// coordinator exists after resume; resetTimeoutRevival cleared the completed
	// coordinator's marker and the next real call will stamp a fresh deadline.
	s.engine.startDeadlineCoordinator(s.ctx, t)
}

func (s *Server) reconcileConcurrency() {
	s.concMu.Lock()
	defer s.concMu.Unlock()
	// 停机开关 / 作业时间窗（P35）：停止状态下不补位。排队任务**保持排队**——它们没在跑，
	// 暂停它们反而会丢掉队列位置；入口层拦住就够了，等解除/窗口重开自然补位。
	if s.safetyAdmissionBlocked() {
		return
	}
	capacity := s.admissionCapacity()
	enabled := capacity.enabled

	// A task whose provider chain becomes unavailable cannot do useful work and
	// must not reserve a limited running slot forever. Park it persistently so a
	// later profile edit/recovery can re-enter through the same FIFO path.
	if enabled {
		for _, task := range s.m.List() {
			lifecycle := task.lifecycleSnapshot()
			if lifecycle.Queued || lifecycle.Paused || s.engine.IsPaused(task.ID) || s.engine.IsDeleting(task.ID) ||
				isTerminalStatus(lifecycle.Status) || s.engine.ReadyFor(task) || s.engine.ActiveLLMCalls(task.ID) > 0 {
				continue
			}
			mode := s.resumeAdmissionMode(task)
			s.engine.Pause(task.ID, agent.Causef("llm_unavailable_queued", "LLM 不可用，任务进入等待队列",
				"任务当前无法解析可运行的 Planner/Worker LLM，已释放并发槽；配置恢复后按队列顺序继续"))
			if err := s.m.EnqueueTask(task.ID, mode); err != nil {
				s.engine.Resume(task)
				log.Printf("[concurrency] task %s 因 LLM 不可用入队失败: %v", task.ID, err)
				continue
			}
			s.engine.emitActivity(task, db.Activity{Worker: "system", Kind: "text",
				Summary: "已排队：当前没有可运行的 LLM 配置，配置恢复后自动开始"})
		}
	}

	type queuedTask struct {
		task      *Task
		lifecycle taskLifecycleState
	}
	queued := []queuedTask{}
	for _, task := range s.m.List() {
		lifecycle := task.lifecycleSnapshot()
		if lifecycle.Queued && !isTerminalStatus(lifecycle.Status) {
			queued = append(queued, queuedTask{task: task, lifecycle: lifecycle})
		}
	}
	sort.SliceStable(queued, func(i, j int) bool {
		left, right := queued[i].lifecycle.QueuedAt, queued[j].lifecycle.QueuedAt
		if left == 0 {
			left = queued[i].task.CreatedAt * int64(1e9)
		}
		if right == 0 {
			right = queued[j].task.CreatedAt * int64(1e9)
		}
		if left != right {
			return left < right
		}
		// Old rows may not have queued_at and task creation timestamps are only
		// kept to second precision in memory. Task ids are monotonic, providing a
		// deterministic oldest-first fallback for those ties.
		leftID, leftErr := strconv.ParseInt(queued[i].task.ID, 10, 64)
		rightID, rightErr := strconv.ParseInt(queued[j].task.ID, 10, 64)
		if leftErr == nil && rightErr == nil {
			return leftID < rightID
		}
		return queued[i].task.ID < queued[j].task.ID
	})
	slots := len(queued)
	if enabled {
		slots = s.admissionSlots("", capacity)
	}
	for _, entry := range queued {
		if slots <= 0 {
			break
		}
		task := entry.task
		lifecycle := task.lifecycleSnapshot()
		// Keep FIFO order, but do not consume a concurrency slot for a task
		// whose explicit chain/global provider is unavailable. It will be retried
		// after the user configures or resets its LLM chain.
		if lifecycle.Paused || (enabled && !s.engine.ReadyFor(task)) {
			continue
		}
		mode := lifecycle.QueueMode
		if mode != "bootstrap" && mode != "resume" {
			mode = s.resumeAdmissionMode(task)
		}
		if mode != "bootstrap" {
			mode = "resume"
		}
		claim, claimErr := s.m.ClaimTaskEgress(task.ID)
		if claimErr != nil {
			log.Printf("[concurrency] task %s claim egress group: %v", task.ID, claimErr)
			continue
		}
		if claim.Pooled && claim.Group == "" {
			continue // no exclusive group; leave it queued without consuming a slot
		}
		if !s.engine.beginTaskOperation(task.ID) {
			if claim.Acquired {
				s.m.ReleaseTaskEgress(task.ID)
			}
			continue
		}
		if err := s.m.ApplyTaskAdmission(task.ID, lifecycle.Status, lifecycle.Status, false, mode, false); err != nil {
			if claim.Acquired {
				s.m.ReleaseTaskEgress(task.ID)
			}
			s.engine.decInflight(task.ID)
			continue
		}
		s.startAdmittedTask(task, mode)
		s.engine.decInflight(task.ID)
		slots--
	}
}

// reviveTask 让一个已停下的任务重新跑起来:把终态(done/failed/timeout)拉回 running、
// 解除暂停,并(重)启动引擎循环 + 唤醒。已在 running 且未暂停的任务:只剩 Run 里的一次
// Notify,近乎无副作用。用于「主 agent set_goals 新增目标」和「重跑 blocked 意图」两处。
//
// 为什么必须显式复活:planner/worker 循环的终态门(engine.go)会吞掉普通 notify——光改
// 图 + Notify 唤不醒已判完成的任务;重启后终态任务的 goroutine 也可能已不在,故还要 Run。
func (s *Server) reviveTask(t *Task) {
	if t == nil {
		return
	}
	if _, err := s.admitTask(t, "resume"); err != nil {
		log.Printf("[revive] task %s 恢复失败: %v", t.ID, err)
	}
}

// createGoals materializes the goal node(s) under the task root (rel objective).
// Decomposition is done ENTIRELY by the LLM (the project requires an LLM). There is
// no rule-based fallback splitter — it only ever produced garbage (shredded URLs,
// meaningless 2-way splits). If the LLM yields nothing (an error), the raw task goal
// is used verbatim as a single goal so the task still has something to judge against.
// Returns the seeded specs so callers can emit activity records for them.
// emit, when non-nil, is forwarded to DecomposeGoals so LLM steps are visible in the UI.
func (s *Server) createGoals(ctx context.Context, t *Task, emit func(db.Activity)) []goalSpec {
	if t == nil {
		return nil
	}
	// Use the SAME LLM the task runs on (its pinned profile, else the active profile),
	// NOT agent.FromEnv() — the LLM is configured via the UI (DB profile), not env vars,
	// so FromEnv returned empty and every task silently fell back to the crude rule
	// splitter (which shredded URLs / made meaningless 2-way splits).
	var specs []goalSpec
	var as *db.AssetStore
	if s.m != nil {
		as = s.m.Assets()
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	s.engine.BeginLLMCall(t.ID)
	goalRuntime := s.agentsForTask(t).runtime
	decomposed := agent.DecomposeGoalsWithOptions(ctx, goalRuntime, s.m.dir, t.Goal, t.Description, as, t.Store, taskID, agent.GoalsLLMOptions{
		NonStreaming:         goalRuntime.nonStreaming(),
		MaxTokens:            goalRuntime.maxTokens(),
		CacheTTL:             goalRuntime.cacheTTL(),
		PromptCacheRetention: goalRuntime.promptCacheRetention(),
		PreserveThinking:     goalRuntime.preserveThinking(),
	}, emit)
	s.engine.EndLLMCall(t.ID)
	for _, g := range decomposed {
		if strings.TrimSpace(g.Text) != "" {
			specs = append(specs, goalSpec{Text: g.Text, VulnClass: g.VulnClass, Acceptance: g.Acceptance})
		}
	}
	if len(specs) == 0 {
		// No decomposed goals (LLM error / no provider): use the raw task goal verbatim
		// as a single goal so the task still has something to judge against. This is the
		// only path that writes here — decomposed goals are already persisted by the tool.
		if g := strings.TrimSpace(t.Goal); g != "" {
			log.Printf("[goals] task %s: LLM 目标拆解无产出，回退为「原始目标作为单目标」", t.ID)
			// 目标初始不连任务根：只有 prove_goal 拿到事实/漏洞证据时才写入 evidence→goal。
			_, _ = t.Store.AddGoal(map[string]any{"text": g}, "system")
			specs = []goalSpec{{Text: g}}
		}
	}
	// “全面测试 / 全资产 / 所属资产全覆盖”类任务必须有一个可量化的覆盖目标；
	// 否则 LLM 只拆出“拿权限/找漏洞”时，找到一条就会收官，资产面永远测不全。
	// 这是确定性的补充，不依赖拆解模型是否听话；显式写了覆盖度百分比时沿用该值。
	if shouldAutoAddCoverageGoal(t, specs) {
		if as := s.m.Assets(); as == nil || !as.CoverageEnabled(parseIntDefault(t.ID)) {
			// Coverage is disabled or unavailable: a goal the planner cannot observe
			// and prove would be pure noise.
			return specs
		}
		text, pct := coverageGoalSpec(t.Goal + " " + t.Description)
		if _, err := t.Store.AddGoal(map[string]any{"text": text, "kind": "coverage_acceptance", "target_pct": pct,
			"acceptance": fmt.Sprintf("覆盖度 ≥ %d%%（由系统按实测覆盖度校验）", pct)}, "system"); err != nil {
			log.Printf("[goals] task %s: 写入覆盖目标失败: %v", t.ID, err)
		} else {
			specs = append(specs, goalSpec{Text: text})
			log.Printf("[goals] task %s: 已追加覆盖目标：%s", t.ID, text)
		}
	}
	return specs
}

func shouldAutoAddCoverageGoal(t *Task, specs []goalSpec) bool {
	return broadCoverageRequested(t.Goal+" "+t.Description) && !hasCoverageGoal(specs)
}

// broadCoverageRequested 识别用户明确要求“测全”而不是只拿一个结果的描述。
// 刻意不匹配裸“全面”（“全面拿权限”不是覆盖要求）。
func broadCoverageRequested(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"全面测试", "全量测试", "全资产", "所有资产", "全部资产", "所属资产",
		"所有子域", "全部子域", "全站测试", "覆盖率", "覆盖度", "全面覆盖",
		"每个资产", "每个子域", "all assets", "every asset", "full coverage",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func hasCoverageGoal(specs []goalSpec) bool {
	for _, g := range specs {
		lower := strings.ToLower(g.Text)
		if strings.Contains(g.Text, "覆盖") || strings.Contains(lower, "coverage") {
			return true
		}
	}
	return false
}

var coveragePercentPattern = regexp.MustCompile(`(\d{1,3})\s*%`)

func coverageGoalSpec(text string) (string, int) {
	pct := 100
	if m := coveragePercentPattern.FindStringSubmatch(text); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n <= 100 {
			pct = n
		}
	}
	return fmt.Sprintf("完成目标所属资产的全面测试：范围内资产覆盖度达到 %d%%（以事实/发现锚点计；不足时继续补测）", pct), pct
}

func coverageGoalText(text string) string {
	s, _ := coverageGoalSpec(text)
	return s
}
