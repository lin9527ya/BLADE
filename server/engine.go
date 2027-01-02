package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lin9527ya/Norma/harness"
	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intercept"
	"github.com/lin9527ya/blade/llmpool"
	"github.com/lin9527ya/blade/llmrec"
	"github.com/lin9527ya/blade/toolwrap"
	"github.com/lin9527ya/blade/verifier"
)

// isFKViolation reports whether err is a Postgres foreign-key violation (SQLSTATE
// 23503) — e.g. an activity insert whose exploration_id has no parent row.
func isFKViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

// dropReason classifies why an activity write was dropped, so the log can be
// grouped/analysed by cause rather than by raw error text.
func dropReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23503":
			return "fk_violation(23503,父exploration不存在)"
		case "23505":
			return "unique_violation(23505)"
		default:
			return "pg_error(" + pgErr.Code + ")"
		}
	}
	return "write_error"
}

// bumpDrop increments and returns the running count of dropped (unpersistable)
// activity records for a task. Concurrent planner + worker emits race here, so the
// counter is an atomic behind sync.Map. The count in the log shows loss scale at a
// glance instead of forcing a grep-and-count.
func (e *Engine) bumpDrop(taskID string) int64 {
	v, _ := e.dropCnt.LoadOrStore(taskID, new(int64))
	return atomic.AddInt64(v.(*int64), 1)
}

// DroppedActivity 返回该任务累计被丢弃（写不进库）的活动行数。
//
// 为什么必须暴露：被丢弃的行是不可恢复的——工具结果、发现、审批都可能丢在这里，
// 而此前它只出现在一行日志里，重启后连日志都没了。运维要能回答"这台机器到底丢了
// 多少审计记录"，而不是去 grep。
func (e *Engine) DroppedActivity(taskID string) int64 {
	if e == nil {
		return 0
	}
	if v, ok := e.dropCnt.Load(taskID); ok {
		return atomic.LoadInt64(v.(*int64))
	}
	return 0
}

// DroppedActivityTotal 是所有任务累计丢弃行数（进程级）。
func (e *Engine) DroppedActivityTotal() int64 {
	if e == nil {
		return 0
	}
	var total int64
	e.dropCnt.Range(func(_, v any) bool {
		total += atomic.LoadInt64(v.(*int64))
		return true
	})
	return total
}

// preview collapses newlines and trims s to a short rune-safe snippet for one-line
// log output (avoids dumping a multi-KB summary/detail into the log).
func preview(s string, n int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// model_error（provider/API 故障：LLM 层瞬时重试耗尽，或流已开始后中途断流）
// 收场的 work 不是「试过没做完」也不是真失败，而是外部抖动。默认把它当永久
// blocked 会白丢一条意图，所以这里对该终态额外重跑几次，每次之间退避一下，给
// provider 恢复的时间；重试期间若被暂停/终止/取消则立即让位给对应分支处理。
const (
	modelErrorRetries      = 2               // model_error 收场后额外重试的次数
	modelErrorRetryBackoff = 3 * time.Second // 每次重试前的退避
	workControlWaitTimeout = 30 * time.Second

	// P13 执行观察者：托管长任务落终态后把意图退回 open 的轮询节奏与守望上限
	// （上限只是兜底，正常路径由 StopTask/任务收尾取消执行而立即收束）。
	execWatchPoll = 5 * time.Second
	execWatchMax  = 24 * time.Hour
)

var (
	errWorkControlConflict = errors.New("work control conflict")
	errTaskControlConflict = errors.New("task control conflict")
)

// retryableWorkerModelError excludes errors already handled by the task router
// or deterministic failures (over-window exhaustion, invalid auth/bad params)
// that cannot heal by blindly re-running the entire intent after a few seconds.
func retryableWorkerModelError(reason harness.TerminalReason, err error) bool {
	if reason != harness.ReasonModelError || isTaskLLMRuntimeError(err) {
		return false
	}
	if err == nil {
		return true
	}
	msg := strings.ToLower(err.Error())
	if errors.Is(err, llmpool.ErrExhausted) {
		if strings.Contains(msg, "超过所有配置的上下文窗口上限") {
			return false
		}
		// If every failed member ended cleanly with deterministic hard rejections
		// (401/402/403/404) and no transient marker is present, don't stall on Intent replay.
		hasTransient := strings.Contains(msg, "status 429") ||
			strings.Contains(msg, "status 408") ||
			strings.Contains(msg, "status 5") ||
			strings.Contains(msg, "overloaded") ||
			strings.Contains(msg, "timeout") ||
			strings.Contains(msg, "connection") ||
			strings.Contains(msg, "eof")
		if !hasTransient && (strings.Contains(msg, "status 401") || strings.Contains(msg, "status 402") || strings.Contains(msg, "status 403") || strings.Contains(msg, "status 404")) {
			return false
		}
		return true
	}
	for _, marker := range []string{"status 400", "status 401", "status 403", "status 404"} {
		if strings.Contains(msg, marker) {
			return false
		}
	}
	return true
}

// Engine drives the event-driven exploration loop with real LLM agents
// (docs §4.3/§4.4): on asset/exploration-graph change (debounced) it wakes the
// planner, which reads the route, queries assets, judges goals and emits intents;
// N concurrent work agents claim intents and execute them. There is no
// simulation mode — an LLM provider is required. The planner/worker can be
// (re)installed at runtime (LLM configured from the UI); the loops always run
// but idle until an LLM is set.
type Engine struct {
	m          *Manager
	debounce   time.Duration
	dispatchMu sync.RWMutex // serializes claim with entering drain

	// onStop 是 StopTask 在拆掉任务运行时之后调用的钩子（Server 用它等任务名下的
	// 后台压缩收尾）。Engine 本身看不到 Planner，钩子把依赖方向留在 Server 侧。
	onStop              func(taskID string)
	onTaskSettled       func(taskID string)
	onTaskStart         func(t *Task)
	onMainIntentSettled func(t *Task, intentID int64, mainSeg int, state string)
	observerProjector   func(ctx context.Context, t *Task, intentID int64, pairs []db.ToolPair)
	ksOnce              sync.Once
	ksRunner            *KnowledgeSourceRunner

	// baseMu 保护 baseCtx：任务没有运行时条目时的兜底 ctx（见 runtimeCtx）。
	baseMu  sync.RWMutex
	baseCtx context.Context

	bc *Broadcaster // live activity pub/sub (SSE)

	started    sync.Map // taskID -> bool, so Run is idempotent per task
	egressWarn sync.Map // taskID -> bool, 「未配置代理、流量将直连」提醒只发一次
	lastAct    sync.Map // taskID -> int64 unix, last planner/worker activity (heartbeat)
	llmCalls   sync.Map // taskID -> *int64, actual planner/worker/main-agent LLM calls
	paused     sync.Map // taskID -> bool, user-paused (planner + workers idle but loops alive)
	deleting   sync.Map // taskID -> bool, delete barrier (no new task-owned writes)
	dropCnt    sync.Map // taskID -> *int64, running count of dropped (unpersistable) activity records
	// completionWarn 记录「收官被遗留物门拦下」已留痕的任务，避免 goalless 分支每次
	// 心跳都重复写同一条活动。
	completionWarn sync.Map
	// WAF 自动切换出口的窗口计数（task|host -> 最近命中时间）。切一次清一次，
	// 避免连续 403 把节点切来切去。
	// egressRecovery 记录每个任务的"出口阻断"自愈节奏（见 egress_recovery.go）。
	egressRecovery sync.Map // taskID -> *egressRecovery
	// egressBreaker 是任务级「目标连续不可达」熔断状态（见 egress_breaker.go）。
	egressBreakerMu sync.Mutex
	egressBreaker   *egressBreaker
	egressPause     func(*Task) error
	// goalGapSeen 目标断粮检查器状态：taskID -> (goalID -> 首次观测/上次唤醒时间)。
	// 必须按任务隔离：Engine 是共享的，若只用一张 map，任务 A 的扫描会把任务 B
	// 的条目当成"已不 starving"清掉。
	goalGapSeen sync.Map // taskID -> *goalGapTracker
	// driftSeen 目标偏航检查器状态：taskID -> *driftCorrectionTracker。按任务隔离，
	// 持续满足偏航签名超过阈值才低频唤醒 Planner，不打断 Worker、不改写图谱。
	driftSeen sync.Map // taskID -> *driftCorrectionTracker
	// focusReviewSeen 聚焦复核提醒状态：taskID -> *focusReviewState。deepen 焦点
	// 到期时改为唤醒规划者复核（保持 deepen 扣分），而不是静默降级回 explore。
	focusReviewSeen sync.Map
	egressMu        sync.Mutex
	egressHits      map[string][]time.Time
	// egressRotating 按任务出口组串行：同组只允许一个切换，不同组可以并行。
	egressRotating map[string]bool
	// rotateEgressHook 仅测试注入：默认走 e.m.RotateEgress（真实 Clash 控制器）。
	rotateEgressHook func(context.Context, string) (ClashRotation, error)

	// deleteMu makes installing the delete barrier atomic with registering a new
	// task operation. Once BeginDelete returns, every admitted writer is reflected
	// in inflight and every later writer is rejected.
	deleteMu sync.RWMutex

	// Every long-lived task goroutine (planner, dispatcher, and deadline coordinator)
	// runs under one task-scoped context. Successful deletion cancels that context,
	// waits for all goroutines, then releases every task-level Engine reference.
	runtimeMu sync.Mutex
	runtimes  map[string]*taskRuntime

	// per-task execution context: each planner.Plan / worker.Execute runs under it,
	// so pausing can CANCEL an in-flight run (not just skip the next one). Recreated
	// on resume since cancelling is one-shot. Every cancellation carries a named
	// cause so the activity trace can identify the initiating control path.
	execMu     sync.Mutex
	execCancel map[string]context.CancelCauseFunc
	execCtx    map[string]context.Context

	// Per-work control lets the planner kill a worker and lets the UI pause/cancel
	// one intent without pausing the whole task. The done channel closes only after
	// runWorkerStep has stopped writing and committed its final state.
	sessionLocks   sync.Map // logical session -> cancellable semaphore
	taskSessionsMu sync.Mutex
	taskSessions   map[string]map[string]struct{}
	workMu         sync.Mutex
	work           map[int64]*workExecution

	// steerBox queues mid-run instructions for a running work (keyed by intent id) —
	// planner's steer_work and the operator's message from the sessions page.
	// The worker's PreToolUse hook drains it before its next tool call and hands the
	// message to the model (blocking that call) so it re-plans — no kill needed.
	// 每条带来源，见 steerMsg：worker 看到的归属文案必须如实。
	steerMu               sync.Mutex
	steerBox              map[int64][]steerMsg
	advisorySteerAt       map[int64]time.Time // per-intent shared cooldown across automatic advisory steer loops
	advisorySteerCooldown time.Duration       // 0 => defaultAdvisorySteerCooldown (45s), <0 => disabled (tests)

	// lastTopic remembers the most recently dispatched/finished route and assets
	// per task for soft topic-affine routing (KV-cache & run-dir warmth).
	lastTopicMu sync.Mutex
	lastTopic   map[string]db.TopicAffinityHint

	plannerRound sync.Map // taskID -> int, planner round counter (for UI round separators)

	planExecMu     sync.Mutex
	plannerRunning map[string]bool
	plannerCancel  map[string]context.CancelCauseFunc
	plannerDone    map[string]chan struct{}
	plannerRunSeq  map[string]uint64
	plannerSteer   map[string][]string

	// 任务级超时(见 docs/README.md「任务级超时与收尾」):
	decomposing      sync.Map // taskID -> bool: bootstrap goal decomposition still running
	goalDrainIntents sync.Map // taskID -> immutable ids already running at goal completion
	settling         sync.Map // taskID -> bool, 任务已进入收尾时序(停止派/领新意图)
	deadline         sync.Map // taskID -> int64 unix, 绝对截止时刻(首次运行时盖章;0/缺省=不限)
	stamped          sync.Map // taskID -> bool, first_run_at 是否已盖章(本进程内只盖一次)
	inflight         sync.Map // taskID -> *int64, 在跑的 planner.Plan + worker.Execute 计数(用于 drain)
	coordStarted     sync.Map // taskID -> bool, deadline 协调器是否已启动(Run/reload 去重)
	budgetStage      sync.Map // taskID -> string, token 预算提示已投递到的最高档(每档一次)
	budgetAck        sync.Map // taskID -> int64, 用户已确认"超支后继续"的预算值（同档不再重复暂停）
	endgameNotified  sync.Map // taskID -> bool, 收官期入口已提醒过(每任务一次)
	blockedSignature sync.Map // taskID -> string, blocked-only 看门狗签名(避免每 30s 重复唤醒)
	execWatch        sync.Map // intentID -> *execWatchHandle, P13 execution watcher (control + dedupe)
	// budgetPause 由 server 注入：预算耗尽时走完整的"任务暂停"路径（落库、取消主 Agent、
	// 重新对账并发），而不是在引擎里只置一个内存标记。nil = 未接线（测试/旧构造）。
	budgetPause func(*Task) error

	// resolve returns a task's dedicated planner/worker (wired by the server as the
	// authoritative task-router). nil,nil means this task is deliberately unavailable
	// (for example an exhausted failover chain) — there is no global-pair fallback.
	resolve              func(t *Task) (*agent.Planner, *agent.Worker)
	resolveAuthoritative bool
	// readiness reports whether a global LLM provider is configured — the signal behind
	// Ready()/the llm_configured indicator. Wired once at startup; nil → not ready.
	readiness func() bool

	// Route A physical-layer tool middleware (released per task on stop/delete).
	toolMW *toolwrap.Middleware

	// Route A independent 3-stage Verifier (dedicated per-task context immune to AbortGoalMet).
	verifier         *verifier.Engine
	verifySem        chan struct{}
	verifyTaskMu     sync.Mutex
	verifyTaskLocks  map[string]chan struct{}
	verifyInFlight   sync.Map // findingID -> bool
	verifyExecMu     sync.Mutex
	verifyExecCtx    map[string]context.Context
	verifyExecCancel map[string]context.CancelFunc
}

// SetToolMiddleware wires the process-wide tool middleware so Engine cleans up
// per-task host locks, root-domain rate limiters, and nonces on task teardown.
func (e *Engine) SetToolMiddleware(mw *toolwrap.Middleware) {
	if e != nil {
		e.toolMW = mw
	}
}

// SetVerifier installs the Route A independent 3-stage Verifier engine.
func (e *Engine) SetVerifier(v *verifier.Engine) {
	if e == nil {
		return
	}
	e.verifier = v
	if e.verifySem == nil {
		e.verifySem = make(chan struct{}, 2)
	}
}

func (e *Engine) verifyContextFor(taskID string) context.Context {
	e.verifyExecMu.Lock()
	defer e.verifyExecMu.Unlock()
	if e.verifyExecCtx == nil {
		e.verifyExecCtx = map[string]context.Context{}
		e.verifyExecCancel = map[string]context.CancelFunc{}
	}
	if ctx := e.verifyExecCtx[taskID]; ctx != nil && ctx.Err() == nil {
		return ctx
	}
	parent := e.baseCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	e.verifyExecCtx[taskID] = ctx
	e.verifyExecCancel[taskID] = cancel
	return ctx
}

func (e *Engine) cancelVerifyFor(taskID string) {
	if e == nil || taskID == "" {
		return
	}
	e.verifyExecMu.Lock()
	cancel := e.verifyExecCancel[taskID]
	delete(e.verifyExecCancel, taskID)
	delete(e.verifyExecCtx, taskID)
	e.verifyExecMu.Unlock()
	if cancel != nil {
		cancel()
	}
	e.verifyTaskMu.Lock()
	delete(e.verifyTaskLocks, taskID)
	e.verifyTaskMu.Unlock()
}

func (e *Engine) taskVerifyLockFor(taskID string) chan struct{} {
	e.verifyTaskMu.Lock()
	defer e.verifyTaskMu.Unlock()
	if e.verifyTaskLocks == nil {
		e.verifyTaskLocks = map[string]chan struct{}{}
	}
	ch := e.verifyTaskLocks[taskID]
	if ch == nil {
		ch = make(chan struct{}, 1)
		e.verifyTaskLocks[taskID] = ch
	}
	return ch
}

// ScheduleFindingVerify enqueues one finding into the asynchronous Route A
// independent 3-stage Verifier with per-task serialization (preventing
// concurrent replay storms against the same target), global cross-task
// concurrency bounding (2), and 3-attempt retry on transient errors.
func (e *Engine) ScheduleFindingVerify(taskID string, findingID int64) {
	if e == nil || e.verifier == nil || taskID == "" || findingID <= 0 {
		return
	}
	if _, loaded := e.verifyInFlight.LoadOrStore(findingID, true); loaded {
		return
	}
	vctx := e.verifyContextFor(taskID)
	taskLock := e.taskVerifyLockFor(taskID)
	sem := e.verifySem
	if sem == nil {
		sem = make(chan struct{}, 2)
	}
	v := e.verifier
	go func() {
		defer e.verifyInFlight.Delete(findingID)
		// Serialize verification within the same task so multiple findings do not
		// hammer the same target simultaneously and trigger IP/account bans.
		select {
		case taskLock <- struct{}{}:
			defer func() { <-taskLock }()
		case <-vctx.Done():
			return
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-vctx.Done():
			return
		}
		backoffs := []time.Duration{0, 3 * time.Second, 8 * time.Second}
		for attempt, wait := range backoffs {
			if wait > 0 {
				t := time.NewTimer(wait)
				select {
				case <-t.C:
				case <-vctx.Done():
					t.Stop()
					return
				}
			}
			_, err := v.VerifyFinding(vctx, findingID)
			if err == nil {
				return
			}
			if !errors.Is(err, verifier.ErrRetryableVerify) || vctx.Err() != nil {
				log.Printf("[verifier] task=%s finding=%d terminal error: %v", taskID, findingID, err)
				return
			}
			log.Printf("[verifier] task=%s finding=%d retryable error (attempt %d/3): %v", taskID, findingID, attempt+1, err)
		}
	}()
}

type taskRuntime struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// workers 是本任务当前生效的并发 worker 上限（每个意图仍由独立 worker 执行）。
	workers int
}

type execWatchHandle struct {
	generation int64
	taskID     string
	cancel     context.CancelFunc
	done       chan struct{}
	mu         sync.Mutex
	action     string
}

func (h *execWatchHandle) setAction(action string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.action != "" && h.action != action {
		return false
	}
	h.action = action
	return true
}
func (h *execWatchHandle) getAction() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.action
}

type workExecution struct {
	taskID     int64
	generation int64
	cancel     context.CancelCauseFunc
	done       chan error
	action     string // user action: pause | cancel
}

// nextPlannerRound returns the next planner round number for a task (1-based).
func (e *Engine) nextPlannerRound(taskID string) int {
	v, _ := e.plannerRound.LoadOrStore(taskID, 0)
	n := v.(int) + 1
	e.plannerRound.Store(taskID, n)
	return n
}

// Pause stops a task: marks it paused AND cancels any in-flight planner/worker run
// for it (a long worker.Execute would otherwise keep going until it finishes).
func (e *Engine) Pause(taskID string, cause error) {
	e.paused.Store(taskID, true)
	e.cancelExec(taskID, cause)
}

// BeginDelete installs an execution barrier before task data/files are removed.
// The temporary pause is not a user pause. The server serializes this transition
// with lifecycle admission and tells AbortDelete whether the persisted task is
// paused/queued if cleanup fails.
func (e *Engine) BeginDelete(taskID string) bool {
	e.deleteMu.Lock()
	if _, loaded := e.deleting.LoadOrStore(taskID, true); loaded {
		e.deleteMu.Unlock()
		return false
	}
	e.paused.Store(taskID, true)
	e.deleteMu.Unlock()
	e.cancelExec(taskID, agent.AbortTaskDeleted)
	e.cancelPlannerRun(taskID, agent.AbortTaskDeleted, true)
	return true
}

func (e *Engine) AbortDelete(taskID string, keepPaused bool) {
	e.deleteMu.Lock()
	if !e.IsDeleting(taskID) {
		e.deleteMu.Unlock()
		return
	}
	e.deleting.Delete(taskID)
	if !keepPaused {
		e.paused.Delete(taskID)
	}
	e.deleteMu.Unlock()
	if !keepPaused && e.m != nil {
		if t, ok := e.m.Task(taskID); ok {
			e.notifyPlannerIfNeeded(t)
		}
	}
}

func (e *Engine) IsDeleting(taskID string) bool {
	_, ok := e.deleting.Load(taskID)
	return ok
}

// registerTaskRoutines reserves count goroutines in the task runtime. Callers
// hold deleteMu for reading so StopTask cannot race WaitGroup.Add with Wait.
func (e *Engine) registerTaskRoutines(parent context.Context, taskID string, count int) *taskRuntime {
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	rt := e.runtimes[taskID]
	if rt == nil {
		ctx, cancel := context.WithCancel(parent)
		rt = &taskRuntime{ctx: ctx, cancel: cancel}
		e.runtimes[taskID] = rt
	}
	rt.wg.Add(count)
	return rt
}

func runTaskRoutine(rt *taskRuntime, fn func(context.Context)) {
	goSafe("engine/task-routine", &rt.wg, func() { fn(rt.ctx) })
}

// setTaskWorkers 记录本任务当前生效的并发 worker 上限。
func (e *Engine) setTaskWorkers(taskID string, n int) {
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	if rt := e.runtimes[taskID]; rt != nil {
		rt.workers = n
	}
}

// TaskWorkers 返回本任务当前生效的并发 worker 上限（0 = 未知：任务没启动或已拆除）。
func (e *Engine) TaskWorkers(taskID string) int {
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	if rt := e.runtimes[taskID]; rt != nil {
		return rt.workers
	}
	return 0
}

func (e *Engine) taskConcurrencyLimit(t *Task) int {
	if e == nil || e.m == nil || t == nil {
		return 1
	}
	if override := e.m.TaskWorkerCount(t.ID); override > 0 {
		return override
	}
	if n := e.m.Workers(); n > 0 {
		return n
	}
	return 1
}

// tryBeginWorkerRoutine atomically installs a delete-barrier + WaitGroup admission
// for one newly spawned independent per-intent worker goroutine.
func (e *Engine) tryBeginWorkerRoutine(t *Task) (*taskRuntime, bool) {
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if !e.beginTaskOperationLocked(t.ID) {
		return nil, false
	}
	e.runtimeMu.Lock()
	rt := e.runtimes[t.ID]
	if rt == nil || rt.ctx.Err() != nil {
		e.runtimeMu.Unlock()
		e.decInflight(t.ID)
		return nil, false
	}
	rt.wg.Add(1)
	e.runtimeMu.Unlock()
	return rt, true
}

// slotNumber parses legacy work#N worker names; 0 for per-intent worker#<id> names.
func slotNumber(name string) int {
	if !strings.HasPrefix(name, "work#") {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimPrefix(name, "work#"))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func slotName(n int) string { return fmt.Sprintf("work#%d", n) }

// runtimeCtx returns the task's runtime context; when the task has no registered
// runtime (never started, or already torn down) it falls back to the engine's
// base context (the Server ctx).
//
// 长生命周期助手必须用它，而不是 context.Background()：Background 的 Done() 是 nil
// channel，select 里那个分支永远等不到，等于这个 goroutine 无法被取消——StopTask
// 调 rt.cancel() 也打断不了它。
//
// 兜底用 baseCtx（进程/Server 级）而不是 Background：没有运行时条目时任务可能只是
// 还没启动，不该让观察者立刻退出；但关停时必须能一起停下——此前返回 Background
// 让执行观察者变成不可取消的，每 5s 查库、最长 24 小时，跨过关停与关池。
func (e *Engine) runtimeCtx(taskID string) context.Context {
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	e.runtimeMu.Unlock()
	if rt != nil {
		return rt.ctx
	}
	e.baseMu.RLock()
	base := e.baseCtx
	e.baseMu.RUnlock()
	if base != nil {
		return base
	}
	return context.Background()
}

// SetBaseContext 登记 Engine 级兜底 ctx（Server.New 用 Server 的 ctx 调用）。
// 它只影响「任务没有运行时条目」时的兜底，任务自己的运行时段仍优先。
func (e *Engine) SetBaseContext(ctx context.Context) {
	e.baseMu.Lock()
	e.baseCtx = ctx
	e.baseMu.Unlock()
}

// StopTask permanently stops every long-lived goroutine and removes all Engine
// state for a successfully deleted task. The delete barrier remains installed
// until cleanup finishes, so no new task operation can race the teardown.
func (e *Engine) StopTask(taskID string) {
	e.deleteMu.Lock()
	e.deleting.Store(taskID, true)
	e.deleteMu.Unlock()

	// P13：任务停止/删除时把托管的长任务也收掉（执行进程独立于 agent run 存活，
	// 不会随 run 结束自然消失）。暂停不在此列——暂停不误杀长任务。
	if n := e.m.CancelTaskExecutions(taskID, "任务已停止，执行被取消"); n > 0 {
		log.Printf("[exec] task %s 停止：取消 %d 个在跑执行", taskID, n)
	}

	e.cancelExec(taskID, agent.AbortTaskDeleted)
	e.cancelPlannerRun(taskID, agent.AbortTaskDeleted, true)
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	if rt != nil {
		rt.cancel()
	}
	e.runtimeMu.Unlock()
	if rt != nil {
		rt.wg.Wait()
	}
	// 后台冷节点压缩不挂在 run 的 ctx 上（它刻意活过一轮 planner），所以 rt.wg 等不到
	// 它。任务拆掉之后它仍会写探索图，必须在这里有界地等它收尾。
	if e.onStop != nil {
		e.onStop(taskID)
	}

	e.execMu.Lock()
	if cancel := e.execCancel[taskID]; cancel != nil {
		cancel(agent.AbortTaskDeleted)
	}
	delete(e.execCancel, taskID)
	delete(e.execCtx, taskID)
	e.execMu.Unlock()

	e.runtimeMu.Lock()
	if e.runtimes[taskID] == rt {
		delete(e.runtimes, taskID)
	}
	e.runtimeMu.Unlock()

	e.started.Delete(taskID)
	e.lastAct.Delete(taskID)
	e.llmCalls.Delete(taskID)
	e.paused.Delete(taskID)
	e.dropCnt.Delete(taskID)
	e.budgetAck.Delete(taskID)
	e.budgetStage.Delete(taskID)
	e.endgameNotified.Delete(taskID)
	e.completionWarn.Delete(taskID)
	e.egressWarn.Delete(taskID)
	e.egressRecovery.Delete(taskID)
	e.blockedSignature.Delete(taskID)
	e.focusReviewSeen.Delete(taskID)
	e.plannerRound.Delete(taskID)
	e.decomposing.Delete(taskID)
	e.settling.Delete(taskID)
	e.goalDrainIntents.Delete(taskID)
	e.deadline.Delete(taskID)
	e.stamped.Delete(taskID)
	e.inflight.Delete(taskID)
	e.coordStarted.Delete(taskID)
	e.clearTaskSessions(taskID)
	e.clearPlannerState(taskID)
	e.cleanupTaskRuntimeState(taskID)
	if e.m != nil {
		if task := e.m.TaskByID(taskID); task != nil {
			task.StopTimers()
		}
	}
	e.deleteMu.Lock()
	e.deleting.Delete(taskID)
	e.deleteMu.Unlock()
}

// cleanupTaskRuntimeState is the single teardown hook releasing all per-task
// in-memory maps/caches so stopped/deleted tasks never leak memory.
func (e *Engine) cleanupTaskRuntimeState(taskID string) {
	if e == nil || taskID == "" {
		return
	}
	e.goalGapSeen.Delete(taskID)
	e.driftSeen.Delete(taskID)
	e.lastTopicMu.Lock()
	delete(e.lastTopic, taskID)
	e.lastTopicMu.Unlock()
	egressPrefix := taskID + "|"
	e.egressMu.Lock()
	for k := range e.egressHits {
		if strings.HasPrefix(k, egressPrefix) {
			delete(e.egressHits, k)
		}
	}
	e.egressMu.Unlock()
	e.ForgetEgress(taskID)
	if e.ksRunner != nil {
		e.ksRunner.ForgetTask(taskID)
	}
	forgetPeerTechniqueDedupForTask(taskID)
	forgetHostileAlertDedupForTask(taskID)
	if e.m != nil && strings.TrimSpace(e.m.dir) != "" {
		agent.ForgetJarLocksForDir(filepath.Join(e.m.dir, "tasks", taskID))
	}
	llmrec.GlobalBudgetGuard().ForgetTask(taskID)
	e.cancelVerifyFor(taskID)
	if e.toolMW != nil {
		if tid, err := strconv.ParseInt(taskID, 10, 64); err == nil && tid > 0 {
			e.toolMW.ClearTask(tid)
		}
	}
}

func (e *Engine) trackTaskSession(taskID, sessionID string) {
	if e == nil || taskID == "" || sessionID == "" {
		return
	}
	e.taskSessionsMu.Lock()
	if e.taskSessions == nil {
		e.taskSessions = make(map[string]map[string]struct{})
	}
	set := e.taskSessions[taskID]
	if set == nil {
		set = make(map[string]struct{})
		e.taskSessions[taskID] = set
	}
	set[sessionID] = struct{}{}
	e.taskSessionsMu.Unlock()
}

func (e *Engine) clearTaskSessions(taskID string) {
	if e == nil || taskID == "" {
		return
	}
	e.taskSessionsMu.Lock()
	set := e.taskSessions[taskID]
	delete(e.taskSessions, taskID)
	e.taskSessionsMu.Unlock()
	for sid := range set {
		e.sessionLocks.Delete(sid)
	}
}

func (e *Engine) notifyTaskSettled(taskID string) {
	if e == nil || e.onTaskSettled == nil || taskID == "" {
		return
	}
	e.onTaskSettled(taskID)
}

func (e *Engine) cancelWatchersForTask(taskID string) {
	if e == nil || taskID == "" {
		return
	}
	var toCancel []*execWatchHandle
	e.execWatch.Range(func(_, v any) bool {
		if h, ok := v.(*execWatchHandle); ok && h != nil && h.taskID == taskID {
			toCancel = append(toCancel, h)
		}
		return true
	})
	for _, h := range toCancel {
		h.cancel()
	}
}

// cancelExec cancels a task's current per-task exec context (any in-flight
// planner.Plan / worker.Execute), if present. Shared by Pause and the settle
// sequence's hard-drain backstop.
func (e *Engine) cancelExec(taskID string, cause error) {
	e.execMu.Lock()
	if cancel := e.execCancel[taskID]; cancel != nil {
		cancel(cause)
	}
	e.execMu.Unlock()
	if !taskExecutionPaused(cause) {
		e.cancelWatchersForTask(taskID)
	}
}

// Resume un-pauses a task and nudges a fresh planning round. The next exec under
// it gets a fresh (uncancelled) context.
func (e *Engine) Resume(t *Task) {
	// BeginDelete owns the pause barrier once deletion starts. A concurrent
	// resume must never clear it and let a planner/worker re-enter while cleanup
	// is waiting for task operations to drain.
	if t == nil {
		return
	}
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if e.IsDeleting(t.ID) {
		return
	}
	e.paused.Delete(t.ID)
	// 恢复 = 重新开始计时（暂停时已经结算过，这里开新段）。
	e.m.StartTaskRunSegment(t.ID)
	if e.onTaskStart != nil {
		e.onTaskStart(t)
	}
	e.notifyPlannerIfNeeded(t)
	t.NotifyWorkers()
}

// notifyPlannerIfNeeded wakes the planner only when pending events exist or
// workers/claimable queue are empty (avoiding spurious timerless bare wakes).
func (e *Engine) notifyPlannerIfNeeded(t *Task) {
	if t == nil {
		return
	}
	if t.HasPendingPlannerEvents() {
		t.Notify()
		return
	}
	if t.Store != nil {
		if snap, err := t.Store.IntentDispatchSnapshot(); err == nil && !shouldKickPlanner(snap) {
			return
		}
	}
	t.Notify()
}

// execContextFor returns a live per-task context derived from parent, recreating
// it if a prior pause cancelled it.
func (e *Engine) execContextFor(parent context.Context, taskID string) context.Context {
	e.execMu.Lock()
	defer e.execMu.Unlock()
	if e.isSettling(taskID) || (e.m != nil && isTerminalStatus(e.m.TaskStatus(taskID))) {
		c, cancel := context.WithCancelCause(parent)
		cancel(agent.AbortTaskNotRunning)
		return c
	}
	if e.IsPaused(taskID) {
		// never hand out a live context while paused (guards the claim→Execute race)
		c, cancel := context.WithCancelCause(parent)
		cancel(agent.AbortPausedRaceGuard)
		return c
	}
	if c := e.execCtx[taskID]; c != nil && c.Err() == nil {
		return c
	}
	c, cancel := context.WithCancelCause(parent)
	e.execCtx[taskID] = c
	e.execCancel[taskID] = cancel
	return c
}

// IsPaused reports whether a task is user-paused.
func (e *Engine) IsPaused(taskID string) bool {
	v, ok := e.paused.Load(taskID)
	return ok && v.(bool)
}

// Started reports whether the engine loops are running for a task.
func (e *Engine) Started(taskID string) bool {
	_, ok := e.started.Load(taskID)
	return ok
}

// LastActivity returns the unix time of the last planner/worker activity for a
// task (0 if none yet).
func (e *Engine) LastActivity(taskID string) int64 {
	if v, ok := e.lastAct.Load(taskID); ok {
		return v.(int64)
	}
	return 0
}

// BeginLLMCall/EndLLMCall track actual provider calls separately from the
// scheduler's task-operation counter. A task can have live loops while all of
// them are waiting for a trigger; that state must remain idle in the UI.
func (e *Engine) BeginLLMCall(taskID string) {
	v, _ := e.llmCalls.LoadOrStore(taskID, new(int64))
	atomic.AddInt64(v.(*int64), 1)
}

func (e *Engine) EndLLMCall(taskID string) {
	if v, ok := e.llmCalls.Load(taskID); ok {
		p := v.(*int64)
		if atomic.AddInt64(p, -1) <= 0 {
			atomic.StoreInt64(p, 0)
		}
	}
}

func (e *Engine) ActiveLLMCalls(taskID string) int64 {
	if v, ok := e.llmCalls.Load(taskID); ok {
		return atomic.LoadInt64(v.(*int64))
	}
	return 0
}

// 单轮规划的重试策略：两次尝试、间隔 3 秒。再多会拖长这一轮，而下一轮心跳本来就会重来。
const (
	plannerAttempts     = 2
	plannerRetryBackoff = 3 * time.Second
)

func (e *Engine) touch(taskID string) { e.lastAct.Store(taskID, time.Now().Unix()) }

func NewEngine(m *Manager) *Engine {
	return &Engine{m: m, debounce: 800 * time.Millisecond, bc: NewBroadcaster(),
		egressBreaker: newEgressBreaker(),
		execCancel:    map[string]context.CancelCauseFunc{}, execCtx: map[string]context.Context{},
		work: map[int64]*workExecution{}, steerBox: map[int64][]steerMsg{},
		advisorySteerAt: map[int64]time.Time{},
		lastTopic:       map[string]db.TopicAffinityHint{},
		plannerRunning:  map[string]bool{}, plannerCancel: map[string]context.CancelCauseFunc{},
		plannerRunSeq: map[string]uint64{}, plannerSteer: map[string][]string{},
		runtimes: map[string]*taskRuntime{}}
}

// PlannerMessageResult describes how a direct operator message to a task's Planner was dispatched.
type PlannerMessageResult struct {
	Accepted bool   `json:"accepted"`
	Mode     string `json:"mode"` // "steered" | "woken" | "interactive"
	Steered  bool   `json:"steered,omitempty"`
	Running  bool   `json:"running"`
	Queued   int    `json:"queued,omitempty"`
	Paused   bool   `json:"paused,omitempty"`
}

func (e *Engine) ensurePlannerMapsLocked() {
	if e.plannerRunning == nil {
		e.plannerRunning = map[string]bool{}
	}
	if e.plannerCancel == nil {
		e.plannerCancel = map[string]context.CancelCauseFunc{}
	}
	if e.plannerDone == nil {
		e.plannerDone = map[string]chan struct{}{}
	}
	if e.plannerRunSeq == nil {
		e.plannerRunSeq = map[string]uint64{}
	}
	if e.plannerSteer == nil {
		e.plannerSteer = map[string][]string{}
	}
}

// IsPlannerRunning reports whether a planning round (autonomous or interactive) is in flight.
func (e *Engine) IsPlannerRunning(taskID string) bool {
	if e == nil || taskID == "" {
		return false
	}
	e.planExecMu.Lock()
	defer e.planExecMu.Unlock()
	return e.plannerRunning[taskID]
}

// PlannerSteerCount reports how many operator messages are queued for an active planner round.
func (e *Engine) PlannerSteerCount(taskID string) int {
	if e == nil || taskID == "" {
		return 0
	}
	e.planExecMu.Lock()
	defer e.planExecMu.Unlock()
	return len(e.plannerSteer[taskID])
}

func (e *Engine) beginPlannerRun(taskID string, parent context.Context) (context.Context, uint64, context.CancelCauseFunc) {
	runCtx, cancel := context.WithCancelCause(parent)
	e.planExecMu.Lock()
	e.ensurePlannerMapsLocked()
	seq := e.plannerRunSeq[taskID] + 1
	e.plannerRunSeq[taskID] = seq
	e.plannerRunning[taskID] = true
	e.plannerCancel[taskID] = cancel
	e.plannerDone[taskID] = make(chan struct{})
	e.planExecMu.Unlock()
	return runCtx, seq, cancel
}

func (e *Engine) endPlannerRun(taskID string, seq uint64, cancel context.CancelCauseFunc) {
	cancel(nil)
	e.planExecMu.Lock()
	if e.plannerRunSeq[taskID] == seq {
		if ch := e.plannerDone[taskID]; ch != nil {
			close(ch)
			delete(e.plannerDone, taskID)
		}
		delete(e.plannerRunning, taskID)
		delete(e.plannerCancel, taskID)
	}
	e.planExecMu.Unlock()
}

func (e *Engine) cancelPlannerRun(taskID string, cause error, dropState bool) bool {
	if e == nil || taskID == "" {
		return false
	}
	e.planExecMu.Lock()
	cancel := e.plannerCancel[taskID]
	if dropState {
		delete(e.plannerSteer, taskID)
	}
	e.planExecMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel(cause)
	return true
}

func (e *Engine) cancelAndWaitPlannerRun(ctx context.Context, taskID string, cause error, dropState bool) bool {
	if e == nil || taskID == "" {
		return false
	}
	e.planExecMu.Lock()
	cancel := e.plannerCancel[taskID]
	done := e.plannerDone[taskID]
	if dropState {
		delete(e.plannerSteer, taskID)
	}
	e.planExecMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel(cause)
	if done != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	return true
}

func (e *Engine) drainPlannerSteer(taskIDInt int64) (string, bool) {
	if e == nil || taskIDInt <= 0 {
		return "", false
	}
	taskID := strconv.FormatInt(taskIDInt, 10)
	e.planExecMu.Lock()
	defer e.planExecMu.Unlock()
	q := e.plannerSteer[taskID]
	if len(q) == 0 {
		return "", false
	}
	msg := q[0]
	if len(q) == 1 {
		delete(e.plannerSteer, taskID)
	} else {
		e.plannerSteer[taskID] = q[1:]
	}
	return msg, true
}

func (e *Engine) drainAllPlannerSteer(taskID string) []string {
	if e == nil || taskID == "" {
		return nil
	}
	e.planExecMu.Lock()
	defer e.planExecMu.Unlock()
	q := e.plannerSteer[taskID]
	if len(q) == 0 {
		return nil
	}
	delete(e.plannerSteer, taskID)
	return q
}

// StopPlannerTurn cancels the active planner LLM round for taskID without
// pausing the task or cancelling running workers.
func (e *Engine) StopPlannerTurn(taskID string) bool {
	return e.cancelPlannerRun(taskID, agent.AbortPlannerStoppedByUser, true)
}

func (e *Engine) clearPlannerState(taskID string) {
	if e == nil || taskID == "" {
		return
	}
	e.cancelPlannerRun(taskID, agent.AbortTaskDeleted, true)
	e.planExecMu.Lock()
	if ch := e.plannerDone[taskID]; ch != nil {
		close(ch)
		delete(e.plannerDone, taskID)
	}
	delete(e.plannerRunning, taskID)
	delete(e.plannerCancel, taskID)
	delete(e.plannerRunSeq, taskID)
	delete(e.plannerSteer, taskID)
	e.planExecMu.Unlock()
}

func nonHumanChatTriggers(evs []agent.TriggerEvent) []agent.TriggerEvent {
	var out []agent.TriggerEvent
	for _, ev := range evs {
		if ev.Kind == "human_chat" {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func nonPlannerControlTriggers(evs []agent.TriggerEvent) []agent.TriggerEvent {
	var out []agent.TriggerEvent
	for _, ev := range evs {
		if ev.Kind == "human_chat" || ev.Kind == "context_reset" {
			continue
		}
		out = append(out, ev)
	}
	return out
}

// PlannerContextResetResult reports the outcome of ResetPlannerContext.
type PlannerContextResetResult struct {
	OK           bool `json:"ok"`
	ContextSeg   int  `json:"context_seg"`
	ClearedTodos bool `json:"cleared_todos"`
	WasRunning   bool `json:"was_running"`
	Woken        bool `json:"woken"`
	Running      bool `json:"running"`
}

// ResetPlannerContext interrupts any active Planner round (without pausing the task
// or stopping workers), wipes Planner's accumulated context memory, advances the
// persistent context segment, emits a timeline boundary, and immediately wakes a
// clean planning round when the task is active.
func (e *Engine) ResetPlannerContext(ctx context.Context, t *Task, planner *agent.Planner, clearTodos bool, reason string) (PlannerContextResetResult, error) {
	if e == nil || t == nil {
		return PlannerContextResetResult{}, fmt.Errorf("task unavailable")
	}
	if !e.beginTaskOperation(t.ID) {
		return PlannerContextResetResult{}, errTaskControlConflict
	}
	defer e.decInflight(t.ID)

	wasRunning := e.cancelAndWaitPlannerRun(ctx, t.ID, agent.AbortPlannerContextReset, true)
	taskIDInt, _ := strconv.ParseInt(t.ID, 10, 64)
	state, err := planner.ResetContext(t.Store, taskIDInt, clearTodos)
	if err != nil {
		return PlannerContextResetResult{}, err
	}

	summary := fmt.Sprintf("已清空 Planner 上下文记忆 · 切换至干净上下文 #%d", state.ContextSeg)
	if clearTodos {
		summary += "（含待办清单）"
	}
	detail := summary
	if r := strings.TrimSpace(reason); r != "" {
		detail += "\n原因/聚焦提示：" + r
	}
	e.emitActivity(t, db.Activity{
		Worker:  "planner",
		Kind:    "round",
		Summary: summary,
		Detail:  detail,
	})
	e.touch(t.ID)

	lifecycle := t.lifecycleSnapshot()
	paused := lifecycle.Paused || e.IsPaused(t.ID)
	terminal := isTerminalStatus(lifecycle.Status)
	settling := e.isSettling(t.ID)
	openGoal := true
	if hasOpen, gerr := t.Store.HasOpenGoal(); gerr == nil {
		openGoal = hasOpen
	}
	woken := false
	if planner != nil && !paused && !terminal && !settling && openGoal && e.Started(t.ID) && !e.IsDeleting(t.ID) {
		t.NotifyUrgentTrigger(agent.TriggerEvent{
			Kind:   "context_reset",
			Detail: strings.TrimSpace(reason),
		})
		woken = true
	}
	return PlannerContextResetResult{
		OK:           true,
		ContextSeg:   state.ContextSeg,
		ClearedTodos: clearTodos,
		WasRunning:   wasRunning,
		Woken:        woken,
		Running:      woken || e.IsPlannerRunning(t.ID),
	}, nil
}

// SendPlannerMessage records an operator message into the Planner session and
// routes it either as live mid-round steering, urgent debounce-free wake, or a
// paused/terminal interactive Planner turn without waking workers.
func (e *Engine) SendPlannerMessage(t *Task, planner *agent.Planner, rawMsg, agentMsg string) (PlannerMessageResult, error) {
	if e == nil || t == nil || planner == nil {
		return PlannerMessageResult{}, fmt.Errorf("planner unavailable")
	}
	if !e.beginTaskOperation(t.ID) {
		return PlannerMessageResult{}, errTaskControlConflict
	}
	keepInflight := false
	defer func() {
		if !keepInflight {
			e.decInflight(t.ID)
		}
	}()

	planner.SetHumanSteerDrain(e.drainPlannerSteer)

	e.emitActivity(t, db.Activity{
		Worker:  "planner",
		Kind:    "user",
		Summary: rawMsg,
		Detail:  rawMsg,
	})

	e.planExecMu.Lock()
	e.ensurePlannerMapsLocked()
	if e.plannerRunning[t.ID] {
		e.plannerSteer[t.ID] = append(e.plannerSteer[t.ID], agentMsg)
		qLen := len(e.plannerSteer[t.ID])
		e.planExecMu.Unlock()
		return PlannerMessageResult{
			Accepted: true,
			Mode:     "steered",
			Steered:  true,
			Running:  true,
			Queued:   qLen,
		}, nil
	}

	lifecycle := t.lifecycleSnapshot()
	paused := lifecycle.Paused || e.IsPaused(t.ID)
	terminal := isTerminalStatus(lifecycle.Status)
	settling := e.isSettling(t.ID)
	openGoal := true
	if hasOpen, err := t.Store.HasOpenGoal(); err == nil {
		openGoal = hasOpen
	}
	if !paused && !terminal && !settling && openGoal && e.Started(t.ID) {
		e.planExecMu.Unlock()
		t.NotifyUrgentTrigger(agent.TriggerEvent{
			Kind:         "human_chat",
			HumanMessage: agentMsg,
		})
		return PlannerMessageResult{
			Accepted: true,
			Mode:     "woken",
			Running:  true,
		}, nil
	}

	// Paused, goalless, terminal, or not-yet-looped task: launch an isolated interactive
	// Planner turn inside planExecMu so concurrent sends queue onto steerBox cleanly.
	baseCtx := e.runtimeCtx(t.ID)
	runCtx, cancel := context.WithCancelCause(baseCtx)
	e.ensurePlannerMapsLocked()
	seq := e.plannerRunSeq[t.ID] + 1
	e.plannerRunSeq[t.ID] = seq
	e.plannerRunning[t.ID] = true
	e.plannerCancel[t.ID] = cancel
	e.plannerDone[t.ID] = make(chan struct{})
	keepInflight = true
	e.planExecMu.Unlock()

	interactiveTerminal := !openGoal || terminal
	goSafe("engine/planner-interactive", nil, func() {
		curSeq, curCtx, curCancel := seq, runCtx, cancel
		defer e.decInflight(t.ID)
		taskIDInt, _ := strconv.ParseInt(t.ID, 10, 64)
		emit := func(r db.Activity) { e.emitActivity(t, r) }
		triggers := []agent.TriggerEvent{{
			Kind:                "human_chat",
			HumanMessage:        agentMsg,
			InteractivePaused:   paused,
			InteractiveTerminal: interactiveTerminal,
		}}
		for {
			e.emitActivity(t, db.Activity{
				Worker:  "planner",
				Kind:    "round",
				Summary: fmt.Sprintf("第 %d 轮规划（对话）", e.nextPlannerRound(t.ID)),
			})
			e.BeginLLMCall(t.ID)
			_, _, err := planner.Plan(curCtx, taskIDInt, e.m.assets, t.Store, t.Goal, triggers, emit)
			e.EndLLMCall(t.ID)
			stoppedByUser := err != nil && errors.Is(context.Cause(curCtx), agent.AbortPlannerStoppedByUser)
			contextReset := err != nil && errors.Is(context.Cause(curCtx), agent.AbortPlannerContextReset)
			if stoppedByUser {
				e.emitActivity(t, db.Activity{Worker: "planner", Kind: "text", Summary: "（本轮规划已停止，可继续发送下一条提示）"})
			} else if !contextReset && err != nil && curCtx.Err() == nil {
				e.emitActivity(t, db.Activity{Worker: "planner", Kind: "text", IsError: true, Summary: "（Planner 回复出错：" + err.Error() + "）"})
			}
			e.touch(t.ID)

			if stoppedByUser || contextReset || err != nil || baseCtx.Err() != nil || e.IsDeleting(t.ID) {
				break
			}
			leftover := e.drainAllPlannerSteer(t.ID)
			if len(leftover) == 0 {
				break
			}
			curCancel(nil)
			curCtx, curCancel = context.WithCancelCause(baseCtx)
			e.planExecMu.Lock()
			e.plannerRunSeq[t.ID]++
			curSeq = e.plannerRunSeq[t.ID]
			e.plannerCancel[t.ID] = curCancel
			e.planExecMu.Unlock()
			triggers = []agent.TriggerEvent{{
				Kind:                "human_chat",
				HumanMessage:        strings.Join(leftover, "\n"),
				InteractivePaused:   paused,
				InteractiveTerminal: interactiveTerminal,
			}}
		}
		e.endPlannerRun(t.ID, curSeq, curCancel)
	})

	return PlannerMessageResult{
		Accepted: true,
		Mode:     "interactive",
		Running:  true,
		Paused:   paused,
	}, nil
}

// registerWork records the cancel for the work currently running intentID.
func (e *Engine) registerWork(intentID int64, cancel context.CancelCauseFunc, authority ...db.WriteAuthority) *workExecution {
	e.workMu.Lock()
	run := &workExecution{cancel: cancel, done: make(chan error, 1)}
	if len(authority) > 0 {
		run.generation = authority[0].Generation
		run.taskID = authority[0].TaskID
	}
	e.work[intentID] = run
	e.workMu.Unlock()
	return run
}

// cancelWork cancels the work currently running intentID with the given named cause —
// the lease watchdog's way to stop a stalled run. Returns whether a live work was
// registered at that moment; a dead goroutine has none, and the watchdog's DB-side
// reclaim stands either way.
func (e *Engine) cancelWork(intentID int64, cause error, generation ...int64) bool {
	e.workMu.Lock()
	run := e.work[intentID]
	e.workMu.Unlock()
	if run == nil || (len(generation) > 0 && run.generation != generation[0]) {
		return false
	}
	run.cancel(cause)
	return true
}

// detachWork removes the live control handle once Execute has returned. complete
// must be called after the final intent state write so a waiting cancel handler can
// safely delete the worker's blackboard output without racing a late write.
func (e *Engine) detachWork(intentID int64, expected ...*workExecution) (action string, complete func(error)) {
	e.workMu.Lock()
	run := e.work[intentID]
	if len(expected) > 0 && run != expected[0] {
		e.workMu.Unlock()
		return "", func(error) {}
	}
	if run != nil {
		delete(e.work, intentID)
		action = run.action
		run.cancel(agent.AbortWorkFinished) // release resources (no-op if already cancelled)
	}
	e.workMu.Unlock()
	e.steerMu.Lock()
	delete(e.steerBox, intentID)        // drop any undelivered steering for a finished work
	delete(e.advisorySteerAt, intentID) // release advisory steer cooldown tracking
	e.steerMu.Unlock()
	if run == nil {
		return action, func(error) {}
	}
	return action, func(err error) { run.done <- err }
}

// ControlWork requests a user-visible pause or cancellation and waits until the
// worker has fully stopped writing. Cancellation cleanup is performed by the API
// handler after this returns; pause state is committed by runWorkerStep itself.
func (e *Engine) ControlWork(ctx context.Context, intentID int64, action string) error {
	if action != "pause" && action != "cancel" {
		return fmt.Errorf("unsupported work action %q", action)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil {
		e.workMu.Unlock()
		return e.controlWatchedIntent(ctx, intentID, action)
	}
	if run.action != "" {
		e.workMu.Unlock()
		return fmt.Errorf("%w: 意图 %d 正在执行 %s 操作", errWorkControlConflict, intentID, run.action)
	}
	run.action = action
	done := run.done
	cause := error(agent.AbortWorkPausedByUser)
	if action == "cancel" {
		cause = agent.AbortWorkCancelledByUser
	}
	run.cancel(cause)
	e.workMu.Unlock()

	timer := time.NewTimer(workControlWaitTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, ctx.Err())
	case <-timer.C:
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, context.DeadlineExceeded)
	}
}

// controlWatchedIntent handles the execGate window: the worker has finished,
// but its intent is still running while a hosted execution is pending. There is
// no e.work handle, so use the execution watcher's cancellable handle.
func (e *Engine) controlWatchedIntent(ctx context.Context, intentID int64, action string) error {
	value, ok := e.execWatch.Load(intentID)
	if !ok {
		return fmt.Errorf("%w: 意图 %d 当前没有运行中的 work（可能已结束或未被领取）", errWorkControlConflict, intentID)
	}
	handle, ok := value.(*execWatchHandle)
	if !ok || handle == nil || !handle.setAction(action) {
		return fmt.Errorf("%w: 意图 %d 正在执行其它操作", errWorkControlConflict, intentID)
	}
	handle.cancel()
	reason := agent.AbortWorkPausedByUser.Text
	if action == "cancel" {
		reason = agent.AbortWorkCancelledByUser.Text
	}
	if e.m != nil {
		if execs := e.m.Executions(); execs != nil {
			execs.CancelForIntent(ctx, intentID, reason)
		}
	}
	timer := time.NewTimer(workControlWaitTimeout)
	defer timer.Stop()
	select {
	case <-handle.done:
		if e.m != nil {
			if task := e.m.TaskByID(handle.taskID); task != nil {
				_, _ = task.Store.CompareAndSetIntentState(intentID, "running", "paused")
			}
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, ctx.Err())
	case <-timer.C:
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, context.DeadlineExceeded)
	}
}

// releaseWorkControl drops only this caller's reservation after its wait is
// cancelled. The work context stays cancelled; runWorkerStep recognizes the
// named cancellation cause and settles the intent into the recoverable paused
// state even if the HTTP caller has gone away.
func (e *Engine) releaseWorkControl(intentID int64, run *workExecution, action string) {
	e.workMu.Lock()
	if current := e.work[intentID]; current == run && current.action == action {
		current.action = ""
	}
	e.workMu.Unlock()
}

func transitionIntentState(store *db.ExplorationStore, intentID int64, expected, state string) error {
	changed, err := store.CompareAndSetIntentState(intentID, expected, state)
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: 意图 %d 不再是 %s 状态", db.ErrIntentStateConflict, intentID, expected)
	}
	return nil
}

// steerSource 标明这条即时指令是谁下的——它决定 worker 看到的归属文案。两者都是
// "冲突时以此为准"，但来源不同：把人工提示写成规划者发的，等于让 worker 误判上级。
type steerSource int

const (
	steerFromPlanner        steerSource = iota // planner / 主 Agent 的 steer_work 工具（或 TMS/反蜜罐等紧急硬指令）
	steerFromHuman                             // 人在会话页直接对运行中的 Worker 发的提示
	steerFromSystemAdvisory                    // 后台自动观测建议（停滞提醒、非人工突破广播等）：非阻塞尾部注入，不中断工具调用
	steerFromPeerShare                         // 同伴 Worker 实时分享的已验证绕过技巧/共享会话：非阻塞尾部注入，不受停滞冷却拦截
)

func (s steerSource) isNonBlockingAdvisory() bool {
	return s == steerFromSystemAdvisory || s == steerFromPeerShare
}

// steerMsg 是一条待投递的即时指令（FIFO 队列元素）。
type steerMsg struct {
	from steerSource
	text string
}

// render 把指令渲染成模型看到的那段话。规划者那条的文案**保持原样**（既有提示词与
// 测试都依赖它），人工那条另起一套归属；后台系统观测建议明确标注非强制且不中断工具。
func (m steerMsg) render() string {
	const tail = "；本次工具调用未执行，请据此调整下一步。若与你当前打算冲突，以此为准。）"
	switch m.from {
	case steerFromHuman:
		return "【人工实时提示】" + m.text + "\n（这是人（操作者）对本意图的即时指令" + tail
	case steerFromSystemAdvisory:
		return "【系统观测提示（仅供参考，非强制指令）】" + m.text
	case steerFromPeerShare:
		return "【同伴实时技巧共享】" + m.text
	}
	return "【规划者实时纠偏】" + m.text + "\n（这是规划者对本意图的即时指令" + tail
}

const defaultAdvisorySteerCooldown = 45 * time.Second

var advisorySteerThrottledTotal atomic.Int64

// SteerWork queues a mid-run course-correction for the work running intentID (the
// planner's steer_work tool). The worker delivers it before its next tool call and
// re-plans — no kill. Errors if no work is currently running that intent.
func (e *Engine) SteerWork(intentID int64, msg string) error {
	return e.steer(intentID, steerMsg{from: steerFromPlanner, text: msg})
}

// SteerWorkAdvisory queues a non-urgent automatic advisory steer (e.g. observer
// stagnation reminder, non-human breakthrough broadcast, escalation hint) under
// a shared per-intent cooldown across all automatic loops so background observers
// cannot bombard a running worker back-to-back. Urgent steers (SteerWorkHuman,
// Planner explicit SteerWork, hostile canary alerts, TMS invalidation, human
// strategic hints) bypass this cooldown.
// Returns (true, nil) when queued, or (false, nil) when suppressed by cooldown.
func (e *Engine) SteerWorkAdvisory(intentID int64, source, msg string) (bool, error) {
	if strings.TrimSpace(msg) == "" {
		return false, fmt.Errorf("提示消息不能为空")
	}
	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil || run.action != "" {
		e.workMu.Unlock()
		return false, fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	cooldown := e.advisorySteerCooldown
	if cooldown == 0 {
		cooldown = defaultAdvisorySteerCooldown
	}
	now := time.Now()
	e.steerMu.Lock()
	if cooldown > 0 {
		if last, ok := e.advisorySteerAt[intentID]; ok && now.Sub(last) < cooldown {
			remaining := (cooldown - now.Sub(last)).Round(time.Second)
			e.steerMu.Unlock()
			e.workMu.Unlock()
			advisorySteerThrottledTotal.Add(1)
			log.Printf("[steer-arbiter] intent #%d: throttled advisory steer (source=%s, remaining=%s)",
				intentID, source, remaining)
			return false, nil
		}
	}
	if e.advisorySteerAt == nil {
		e.advisorySteerAt = map[int64]time.Time{}
	}
	e.advisorySteerAt[intentID] = now
	e.appendNonBlockingAdvisoryLocked(intentID, steerMsg{from: steerFromSystemAdvisory, text: msg})
	e.steerMu.Unlock()
	e.workMu.Unlock()
	return true, nil
}

// SteerWorkHuman queues a mid-run hint authored by the operator (会话页对运行中的 Worker
// 直接发的那条消息). 与 planner 的纠偏走同一条投递路径与同一个队列，只有归属文案不同。
// 没有在跑的 work 时如实报错，不做静默排队——调用方据此让用户重发。
func (e *Engine) SteerWorkHuman(intentID int64, msg string) error {
	return e.steer(intentID, steerMsg{from: steerFromHuman, text: msg})
}

func (e *Engine) steer(intentID int64, msg steerMsg) error {
	if strings.TrimSpace(msg.text) == "" {
		return fmt.Errorf("提示消息不能为空")
	}
	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil || run.action != "" {
		e.workMu.Unlock()
		return fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	e.steerMu.Lock()
	e.steerBox[intentID] = append(e.steerBox[intentID], msg)
	e.steerMu.Unlock()
	e.workMu.Unlock()
	return nil
}

// drainSteer pops the oldest queued steering message for intentID (FIFO), if any.
func (e *Engine) drainSteer(intentID int64) (steerMsg, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	q := e.steerBox[intentID]
	if len(q) == 0 {
		return steerMsg{}, false
	}
	msg := q[0]
	if len(q) == 1 {
		delete(e.steerBox, intentID)
	} else {
		e.steerBox[intentID] = q[1:]
	}
	return msg, true
}

// drainBlockingSteer pops the oldest urgent/authoritative steering message
// (Planner explicit steer, Human steer, hostile canary, TMS invalidation) for
// PreToolUse interception, leaving non-blocking system advisories untouched so
// automated observers never abort an in-flight tool call.
func (e *Engine) drainBlockingSteer(intentID int64) (steerMsg, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	q := e.steerBox[intentID]
	for i, msg := range q {
		if msg.from.isNonBlockingAdvisory() {
			continue
		}
		if len(q) == 1 {
			delete(e.steerBox, intentID)
		} else {
			e.steerBox[intentID] = append(q[:i], q[i+1:]...)
		}
		return msg, true
	}
	return steerMsg{}, false
}

// drainAdvisorySteers pops all queued non-blocking system advisories for
// intentID and returns their rendered strings for tail-context injection on the
// worker's next LLM request.
func (e *Engine) drainAdvisorySteers(intentID int64) []string {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	q := e.steerBox[intentID]
	if len(q) == 0 {
		return nil
	}
	var out []string
	kept := q[:0]
	for _, msg := range q {
		if msg.from.isNonBlockingAdvisory() {
			out = append(out, msg.render())
		} else {
			kept = append(kept, msg)
		}
	}
	if len(kept) == 0 {
		delete(e.steerBox, intentID)
	} else {
		e.steerBox[intentID] = kept
	}
	return out
}

// steerHooks wraps the guard's hook runner so the planner can steer a running work:
// before each tool call it drains a queued course-correction (if any) and blocks the
// call, handing the message back to the model — which re-plans its next step instead
// of running the tool. No queued message → the guard behaves exactly as before.
// 它同时负责「空转回合」的续跑，见 Stop。
type steerHooks struct {
	inner harness.HookRunner
	drain func() (steerMsg, bool)
	// nudges 是本条意图已注入的空转续跑次数，上限 limit。指针:harness 持有的是
	// steerHooks 的值拷贝，计数必须共享同一份。
	nudges *atomic.Int64
	// limit 是空转续跑的次数上限，由 Engine.emptyTurnNudgeLimit() 从「空响应重试
	// 次数」解析而来。<=0 = 不介入(用户显式关掉了这层)。
	limit int
	// label 形如 "worker-1 · #42"，只用于日志。
	label string
}

// 空转回合(只有思考、既无正文也无工具调用)续跑次数的默认值，与 SDK 空响应重试的
// 内置默认(norma/llm/openai.go 的 emptyResponseRetries)保持一致——两层共用同一个
// 旋钮，不配置时的行为也该对齐。解析见 Engine.emptyTurnNudgeLimit。
//
// 注意这个数是「一条意图的总量」，不是「连续几次」:harness 自身的 stopHookActive
// 已经限死了连续空转只推一次——推完那一轮若还是空转，Stop 钩子不会再被调到，run 直接
// 收场;只有真正发生过一次工具回合，配额才刷新(norma/harness/query.go:534)。所以这个
// 闸挡的是「工具 → 空转 → 推 → 工具 → 空转」这种病态循环，别让它把意图预算耗光。
const defaultEmptyTurnNudges = 2

// emptyTurnNudge 是空转回合注入的续跑指令。
//
// 这种回合在 harness 眼里是一次自然结束(stop_reason=end_turn 且无 tool_use)，五层
// LLM 重试一层都不适用——它不是错误，是模型「想完了但没动手」。SDK 的空响应重试也
// 够不着:它以「有没有 yield 过事件」判空，而思考增量本身就是事件(norma/llm/openai.go
// 的 SEThinkingDelta)，所以 thinking-only 不算空。何况那层是原样重发整个 prompt，
// 对这种由上下文形状决定的空转，重发只会让模型再想一遍。这里换成追加一条指令，让它
// 带着已经产出的思考继续，输入变了才有理由给出不同的行为。
const emptyTurnNudge = "【空转提醒】你上一轮只输出了思考过程，既没有给出正文回复，也没有调用任何工具，" +
	"这一轮等于没有产出。请直接执行你刚才想好的下一步：要么调用工具，要么给出结论文字。不要重复思考。"

// isThinkingOnlyTurn reports whether the latest assistant turn produced neither
// text nor a tool call — i.e. the model spent the whole round thinking.
func isThinkingOnlyTurn(messages []llm.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != llm.RoleAssistant {
			continue
		}
		return strings.TrimSpace(m.Text()) == "" && len(m.ToolUses()) == 0
	}
	return false
}

func (h steerHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if msg, ok := h.drain(); ok {
		return true, msg.render(), nil
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h steerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
}

// Stop 在 guard 原有语义之上补一层「空转回合」续跑:模型只输出了思考、既没给正文
// 也没调工具时，harness 会把它当成自然结束并以空 summary 收场(query.go 的
// ReasonCompleted + asst.Text())，一条本来还没做完的意图就这样断在半路。此时注入
// 一条续跑指令，让模型带着已有思考接着走。
func (h steerHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	var (
		prevent  bool
		blocking []string
		msg      string
	)
	if h.inner != nil {
		prevent, blocking, msg = h.inner.Stop(ctx, messages)
	}
	// inner 已经决定硬停、或已经要注入自己的续跑消息 → 尊重它，不再叠加。
	// limit<=0 = 用户把「空响应重试次数」配成了 -1，即显式关掉这层。
	if prevent || len(blocking) > 0 || h.nudges == nil || h.limit <= 0 || !isThinkingOnlyTurn(messages) {
		return prevent, blocking, msg
	}
	n := h.nudges.Add(1)
	if n > int64(h.limit) {
		log.Printf("[work %s] 空转回合(仅思考、无正文无工具)已达续跑上限 %d，放行收场", h.label, h.limit)
		return prevent, blocking, msg
	}
	log.Printf("[work %s] 空转回合(仅思考、无正文无工具)，注入续跑指令 (%d/%d)", h.label, n, h.limit)
	return false, []string{emptyTurnNudge}, ""
}

// KillWork cancels the in-flight work running intentID (planner's kill_work tool).
// The work's agent-core session honors ctx cancellation and aborts promptly.
func (e *Engine) KillWork(intentID int64) error {
	e.workMu.Lock()
	run := e.work[intentID]
	e.workMu.Unlock()
	if run == nil {
		return fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	run.cancel(agent.AbortKilledByPlanner)
	return nil
}

// Broadcaster exposes the engine's live activity pub/sub (used by the SSE handler).
func (e *Engine) Broadcaster() *Broadcaster { return e.bc }

// emitActivity persists one captured step AND fans it out to live subscribers,
// from a single point so storage and the SSE stream never diverge.
func (e *Engine) emitActivity(t *Task, r db.Activity) db.Activity {
	if r.SlotNo == nil {
		if n := slotNumber(r.Worker); n > 0 {
			r.SlotNo = &n
		}
	}
	id, err := e.appendActivity(t, r)
	if err != nil {
		// NO LONGER SILENT: dropping a record breaks command↔result pairing in the
		// trace — a tool_use whose tool_result was lost shows as "执行中" forever, and
		// a lost 'result'/'round' record leaves the session with no summary ("无总结").
		// Everything needed to分析根因 goes into ONE error-level line: reason class,
		// summary preview, running drop count for this task, and — on the FK case — a
		// live probe of WHY the parent exploration is unreachable.
		n := e.bumpDrop(t.ID)
		diag := ""
		// On the FK-parent failure (23503) probe the live DB so the log records WHY the
		// exploration is unreachable (row gone / wrong expID) instead of just that it is.
		if isFKViolation(err) {
			storeID := t.Store.ID()
			if exists, refs, maxID, dErr := e.m.pg.ExplorationDiag(storeID); dErr != nil {
				diag = fmt.Sprintf(" | FK诊断查询失败(store.expID=%d task.ExpID=%d): %v", storeID, t.ExpID, dErr)
			} else {
				diag = fmt.Sprintf(" | FK诊断: store.expID=%d task.ExpID=%d exploration存在=%v 引用它的task数=%d MAX(exploration.id)=%d",
					storeID, t.ExpID, exists, refs, maxID)
			}
		}
		log.Printf("[activity] task %s 丢弃活动记录(该任务累计第 %d 条) worker=%s kind=%s tool=%s tuid=%s reason=%s summary=%q: %v%s",
			t.ID, n, r.Worker, r.Kind, r.Tool, r.ToolUseID, dropReason(err), preview(r.Summary, 80), err, diag)
		e.touch(t.ID)
		return r
	}
	r.ID = id
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	if r.Kind == "tool_result" {
		t.NotifyObserver()
	}
	e.bc.Publish(t.ID, r)
	e.touch(t.ID)
	// 任务级「目标连续不可达」熔断：所有 worker/planner 活动都经过这里，统一观察
	// tool_use/tool_result；系统/错误活动会被 breaker 自身忽略，不会递归。
	e.observeEgressBreaker(t, r)
	return r
}

// appendActivity persists one activity row, retrying briefly on write failure.
// Concurrent planner + worker inserts into the same exploration's activity log
// occasionally fail; a couple of quick retries recover most. Crucially, every
// failure is now LOGGED (it used to be swallowed by an `if err == nil`), so the
// underlying DB error is finally visible for diagnosis.
func (e *Engine) appendActivity(t *Task, r db.Activity) (int64, error) {
	var id int64
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if id, err = t.Store.AppendActivity(r); err == nil {
			if attempt > 1 {
				log.Printf("[activity] task %s 写入第 %d 次重试成功 (worker=%s kind=%s tool=%s)",
					t.ID, attempt, r.Worker, r.Kind, r.Tool)
			}
			return id, nil
		}
		log.Printf("[activity] task %s 写入失败 (第 %d/3 次, worker=%s kind=%s tool=%s expID=%d): %v",
			t.ID, attempt, r.Worker, r.Kind, r.Tool, t.Store.ID(), err)
		time.Sleep(time.Duration(attempt) * 25 * time.Millisecond)
	}
	return 0, err
}

// SetReadiness wires the global "an LLM provider is configured" predicate (read by
// Ready() / the llm_configured indicator). Called once at startup.
func (e *Engine) SetReadiness(fn func() bool) { e.readiness = fn }

// SetAgentResolver installs a per-task planner/worker resolver (wired by the server).
// Called once at startup before any task loop runs, so no lock is needed on reads.
func (e *Engine) SetAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = false
}

// SetAuthoritativeAgentResolver installs a resolver whose nil result must not
// fall through to the global provider. Task-level failover chains use this so a
// fully exhausted chain cannot silently bypass its configured boundary.
func (e *Engine) SetAuthoritativeAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = true
}

// snapshotFor returns the planner/worker a task should run on, from the task-router
// resolver. nil,nil means the task is deliberately unavailable (e.g. an exhausted
// failover chain); there is no global-pair fallback.
func (e *Engine) snapshotFor(t *Task) (*agent.Planner, *agent.Worker) {
	if e.resolve != nil {
		p, w := e.resolve(t)
		if (p != nil && w != nil) || e.resolveAuthoritative {
			if p != nil {
				p.SetHumanSteerDrain(e.drainPlannerSteer)
			}
			return p, w
		}
	}
	return nil, nil
}

// Ready reports whether a global LLM provider is configured (via the readiness
// predicate wired at startup).
func (e *Engine) Ready() bool {
	return e.readiness != nil && e.readiness()
}

// ReadyFor reports whether a specific task can resolve a planner/worker pair.
// An explicit task profile chain can be runnable even when no global default
// provider is configured, so task status must not rely on Ready alone.
func (e *Engine) ReadyFor(t *Task) bool {
	p, w := e.snapshotFor(t)
	return p != nil && w != nil
}

// Run starts the planner loop + dynamic per-intent worker dispatcher for a task.
// Concurrency is bounded dynamically by worker_count / global workers, while every
// claimed intent gets its own independent worker goroutine and isolated session.
func (e *Engine) BeginDecomposing(taskID string) { e.decomposing.Store(taskID, true) }
func (e *Engine) EndDecomposing(taskID string)   { e.decomposing.Delete(taskID) }
func (e *Engine) IsDecomposing(taskID string) bool {
	v, ok := e.decomposing.Load(taskID)
	b, _ := v.(bool)
	return ok && b
}

func (e *Engine) Run(ctx context.Context, t *Task) {
	// A newly created task is admitted before its asynchronous goal decomposition
	// finishes. setActive/Run may race that bootstrap; starting the planner here
	// would see no goals and no intents, then close the task as goalless. The
	// bootstrap owner clears this marker immediately after goals are persisted.
	if e.IsDecomposing(t.ID) {
		return
	}
	e.wireTaskGuard(t)
	limit := e.taskConcurrencyLimit(t)
	e.deleteMu.RLock()
	if e.IsDeleting(t.ID) {
		e.deleteMu.RUnlock()
		return
	}
	if _, loaded := e.started.LoadOrStore(t.ID, true); loaded {
		e.deleteMu.RUnlock()
		e.notifyPlannerIfNeeded(t) // already running — nudge only if events wait or queue starved
		t.NotifyWorkers()
		return
	}
	rt := e.registerTaskRoutines(ctx, t.ID, 3)
	e.setTaskWorkers(t.ID, limit)
	e.deleteMu.RUnlock()
	// 真正开跑：开始（或续接）运行计时。暂停/排队期间不会开段，所以这里只需幂等调用。
	e.m.StartTaskRunSegment(t.ID)
	e.touch(t.ID)
	if !e.IsPaused(t.ID) && e.onTaskStart != nil {
		e.onTaskStart(t)
	}
	// Recover any findings awaiting independent 3-stage verification across restart/resume.
	if e.verifier != nil && e.m != nil && e.m.pg != nil {
		if tid, err := strconv.ParseInt(t.ID, 10, 64); err == nil && tid > 0 {
			if pendingIDs, err := e.m.pg.ListPendingVerifyFindingIDs(tid); err == nil {
				for _, fid := range pendingIDs {
					e.ScheduleFindingVerify(t.ID, fid)
				}
			}
		}
	}
	// Snapshot dispatch capacity BEFORE launching workerDispatcher so a fast claim
	// cannot race ahead of IntentDispatchSnapshot and hide startup capacity shortfall.
	snap, snapErr := t.Store.IntentDispatchSnapshot()
	if snapErr == nil {
		if shouldKickPlanner(snap) {
			t.Notify() // kick the first planning round (acted on once LLM is ready)
		} else if exploreRunning, exploreClaimable := snap.ExploreWorkCounts(); exploreRunning == 0 && exploreClaimable < limit && !t.HasPendingPlannerEvents() {
			t.NotifyCapacityFill(limit - exploreClaimable)
		}
	} else if has, herr := t.Store.HasActiveIntent(); herr == nil && !has {
		t.Notify() // 快照失败时退回旧判定，避免启动时静默
	}
	runTaskRoutine(rt, func(loopCtx context.Context) { e.plannerLoop(loopCtx, t) })
	runTaskRoutine(rt, func(loopCtx context.Context) { e.workerDispatcher(loopCtx, t) })
	runTaskRoutine(rt, func(loopCtx context.Context) { e.observerLoop(loopCtx, t) })
	e.startDeadlineCoordinator(ctx, t) // 任务级协调器(超时/预算/租约看门狗;去重,常开)
	if snapErr != nil || snap.Claimable > 0 {
		t.NotifyWorkers()
	}
}

// shouldKickPlanner reports whether the first planner round must be kicked: no
// worker is currently running and no open intent is claimable. It is a pure
// function so the regression (blocked-only task silently waiting for heartbeat)
// can be tested without starting goroutines.
func shouldKickPlanner(d db.IntentDispatch) bool {
	// 自动打法验证是辅助队列：即使有可领的 playbook_validation，也不能跳过
	// 首轮/空闲规划；否则 Planner 永远没机会补充自主探索方向，验证卡反倒成了
	// 主流程。用探索口径判断，普通 running/claimable 仍按原语义阻塞 kick。
	running, claimable := d.ExploreWorkCounts()
	return running == 0 && claimable == 0
}

// plannerHeartbeatInterval 解析任务的 planner 心跳间隔。db.CreateTask 已归一
// (低于 600 一律抬到 600);这里再兜一次底,防内存态异常值。
func plannerHeartbeatInterval(t *Task) time.Duration {
	sec := t.PlanHeartbeatSeconds
	if sec < db.MinPlanHeartbeatSeconds { // 下限=默认=300(5min，与提示缓存窗口对齐)
		sec = db.MinPlanHeartbeatSeconds
	}
	return time.Duration(sec) * time.Second
}

// resetPlannerTimer 安全重臂一个可能已触发的 Timer(标准 Stop→drain→Reset 模式)。
func resetPlannerTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(d)
}

// plannerCacheSafeTimer leaves a ~45s buffer before the 300s Anthropic prompt
// cache window expires (turning a nominal 300s interval into 255s so debounce
// + turn latency don't push the request past t=300s and lose the hot prefix).
func plannerCacheSafeTimer(interval time.Duration) time.Duration {
	if interval == db.MinPlanHeartbeatSeconds*time.Second {
		return 255 * time.Second
	}
	return interval
}

func (e *Engine) plannerLoop(ctx context.Context, t *Task) {
	recoveryInterval := plannerCacheSafeTimer(plannerHeartbeatInterval(t))
	// 纯事件驱动：仅当上轮规划因异常失败且自动重试耗尽后，才臂一次恢复定时器兜底；
	// 任务正常运转期间定时器处于停用状态，杜绝无 Worker 写回时按固定周期递增轮次并空跑 LLM。
	recoveryTimer := time.NewTimer(recoveryInterval)
	stopTimer := func(timer *time.Timer) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}
	stopTimer(recoveryTimer)
	defer recoveryTimer.Stop()

	// plannerFailRetries：连续规划失败时的自动重试预算。只在失败后 2s 重试一次，
	// 避免 provider 抖动时整轮规划白等恢复窗口；连续失败就进入恢复窗口，不刷屏。
	plannerFailRetries := 0
	lastRoundFailed := false

	// runRound 跑一轮规划(含突发并发去抖 + 事件门控)。src 仅用于日志区分触发来源。
	runRound := func(src string) {
		// 短突发去抖：把并发同一时刻落库的「worker 完成 / finding / kill」合并成一轮，
		// 但不再按固定时钟拉起未写回的规划轮次。
		plannerDebounceMax := 2 * time.Second
		debounce := e.debounce
		if debounce <= 0 {
			debounce = 800 * time.Millisecond
		}
		if plannerDebounceMax < debounce {
			plannerDebounceMax = debounce
		}
		urgent := t.urgentWake.Swap(false) || t.HasUrgentTrigger()
		if !urgent {
			timer := time.NewTimer(debounce)
			deadline := time.Now().Add(plannerDebounceMax)
		drain:
			for {
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-t.notify:
					if t.urgentWake.Swap(false) || t.HasUrgentTrigger() {
						timer.Stop()
						break drain
					}
					remain := time.Until(deadline)
					if remain <= 0 {
						break drain
					}
					wait := debounce
					if wait > remain {
						wait = remain
					}
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(wait)
				case <-timer.C:
					break drain
				}
			}
		}
		planner, _ := e.snapshotFor(t)
		if planner == nil {
			return // idle until LLM configured
		}
		if e.IsPaused(t.ID) {
			return // user-paused: don't plan
		}
		if e.IsDeleting(t.ID) {
			return
		}
		// terminal task (goals all met → done, or failed): the run is over. A
		// resume/nudge — e.g. auto-resume of the active task on restart — must NOT
		// re-plan (it would burn an LLM round and re-confirm a settled result).
		if isTerminalStatus(t.lifecycleSnapshot().Status) {
			return
		}
		// 任务级超时收尾中:丢弃普通唤醒——worker 收尾写回、Resume 的 Notify 都不再
		// 触发常规规划轮;终局那一轮由协调器(settleTask)直接驱动,不走这里。
		if e.isSettling(t.ID) {
			return
		}
		// goalless（人工直投）分支：任务已无 open 目标时 planner 不跑——跑了会重判
		// met→cancelExec 杀掉用户经主 agent 直投的意图。是否结束改由 frontier 决定：
		// 还有 open/running/paused 意图 → 保持 running、静默等待；意图已全部跑干 → 落 done。
		// 对从未写入目标且也未产生任何意图的空白任务，保持等待而不是误关。
		// 整段纯 Go、不触发任何 LLM 调用，也不打规划轮 marker。
		if open, err := t.Store.HasOpenGoal(); err == nil && !open {
			e.settleGoallessIfDrained(t)
			return // goalless 分支永不进入 planner.Plan
		}
		// 纯事件门控：若非上轮异常恢复、当前没有任何待消化事件，且 Worker/排队队列并不饥饿
		// (shouldKickPlanner == false)，说明没有新写回或外部操作，不空增轮次。
		if !lastRoundFailed && !t.HasPendingPlannerEvents() {
			if snap, serr := t.Store.IntentDispatchSnapshot(); serr == nil && !shouldKickPlanner(snap) {
				return
			}
		}
		if !e.beginTaskOperation(t.ID) {
			return
		}
		defer e.decInflight(t.ID)
		e.stampFirstRun(t) // 首次真正规划 → 盖 first_run_at + 算 deadline(仅带 timeout 的任务)
		e.warnIfDirectEgress(t)
		e.sweepSiblingScope(t)
		e.touch(t.ID)
		emit := func(r db.Activity) { e.emitActivity(t, r) }
		ectx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false) // cancellable by Pause; 带任务 deadline
		if ectx.Err() != nil || e.IsDeleting(t.ID) {
			return
		}
		log.Printf("[planner] task %s 规划中…(%s 触发)", t.ID, src)
		// round marker: each Plan() is one planner round; emit a boundary so the
		// UI can separate rounds in the transcript (kind='round').
		e.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
			Summary: fmt.Sprintf("第 %d 轮规划", e.nextPlannerRound(t.ID))})
		// what fired this round (worker done / finding; may be several — debounce
		// coalesces a burst; empty for time/heartbeat wakes).
		triggers := t.drainTriggers()
		taskIDInt, _ := strconv.ParseInt(t.ID, 10, 64)
		var met bool
		var reason string
		var err error
		// 规划失败重试：一次瞬时的模型/网络错误此前会让任务空转十分钟（等心跳），
		// 而这一轮的触发事件已经被 drain 掉了——"哪个 work 完成了"的信息随之丢失。
		roundCtx, roundSeq, roundCancel := e.beginPlannerRun(t.ID, ectx)
		planCtx, planRetryHint := agent.WithRetryHint(roundCtx)
		for attempt := 1; attempt <= plannerAttempts; attempt++ {
			_ = planRetryHint.Take()
			e.BeginLLMCall(t.ID)
			met, reason, err = planner.Plan(planCtx, taskIDInt, e.m.assets, t.Store, t.Goal, triggers, emit)
			e.EndLLMCall(t.ID)
			if err == nil || roundCtx.Err() != nil || attempt == plannerAttempts {
				break
			}
			if agent.IsContextOverflowError(err) {
				log.Printf("[planner] task %s 规划触发上下文超窗（已丢弃热会话，立即以冷路径重建第 %d/%d 次）: %v", t.ID, attempt+1, plannerAttempts, err)
				continue
			}
			wait := agent.EffectiveBackoff(plannerRetryBackoff, max(planRetryHint.Take(), agent.RetryAfterOf(err)), 60*time.Second)
			log.Printf("[planner] task %s 规划出错（第 %d/%d 次，%v 后重试）: %v", t.ID, attempt, plannerAttempts, wait, err)
			if sleepCtx(roundCtx, wait) {
				break
			}
		}
		cause := context.Cause(roundCtx)
		stoppedByUser := err != nil && errors.Is(cause, agent.AbortPlannerStoppedByUser)
		contextReset := err != nil && errors.Is(cause, agent.AbortPlannerContextReset)
		if err != nil {
			// A pause/delete/settle cancels ectx too. Restoring regardless of
			// ectx keeps the completed-work/finding context for the next round.
			// 手动点停或清空上下文只中止当轮，不回填旧轮的 human_chat / context_reset。
			if stoppedByUser || contextReset {
				t.restoreTriggers(nonPlannerControlTriggers(triggers))
			} else {
				t.restoreTriggers(triggers)
			}
		}
		if err == nil {
			plannerFailRetries = 0
			lastRoundFailed = false
		}
		switch {
		case stoppedByUser:
			plannerFailRetries = 0
			lastRoundFailed = false
			log.Printf("[planner] task %s 本轮规划已由操作员手动停止", t.ID)
			e.emitActivity(t, db.Activity{Worker: "planner", Kind: "text", Summary: "（本轮规划已停止，可继续发送下一条提示）"})
		case contextReset:
			plannerFailRetries = 0
			lastRoundFailed = false
			log.Printf("[planner] task %s 本轮规划已因清空上下文记忆中断，等待干净上下文继续", t.ID)
		case err != nil && ectx.Err() == nil:
			lastRoundFailed = true
			if plannerFailRetries < 1 {
				plannerFailRetries++
				log.Printf("[planner] task %s 规划出错（触发事件已放回队列，2s 后自动重试一次）: %v", t.ID, err)
				time.AfterFunc(2*time.Second, func() { t.Notify() })
			} else {
				log.Printf("[planner] task %s 规划连续出错（触发事件已放回队列，等待恢复重试或新事件）: %v", t.ID, err)
			}
		case err != nil:
			lastRoundFailed = false
		case met:
			// 人工发起的痕迹清理意图可能让已完成任务重新 running；此时所有 goal 仍是 met，
			// 若直接收官并 cancelExec，会把正在清理的 worker 立刻杀掉。等清理意图收束后
			// 再走这里（worker done 会再次唤醒 planner）。
			if active, cerr := t.Store.HasActiveCleanupIntent(); cerr == nil && active {
				log.Printf("[planner] task %s 目标已达成，但仍有痕迹清理意图在跑，暂缓收官", t.ID)
				e.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
					Summary: "目标已达成，但仍有痕迹清理意图在执行，任务暂不收官"})
				break
			}
			// met 是 planner 基于本轮开局快照做的判断；收官前复核一次目标状态：
			// 并发新增/修改目标后不能沿用旧结论把任务关掉。
			if open, gerr := t.Store.HasOpenGoal(); gerr == nil && open {
				log.Printf("[planner] task %s 目标状态在收官前发生变化（出现未达成目标），本轮不收官", t.ID)
				e.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
					Summary: "目标状态已变化（出现新的未达成目标），本轮暂不收官"})
				break
			}
			e.startGoalDrain(ctx, t, reason)
		default:
			log.Printf("[planner] task %s 规划完成", t.ID)
			t.NotifyWorkers()
		}
		e.endPlannerRun(t.ID, roundSeq, roundCancel)
		if leftover := e.drainAllPlannerSteer(t.ID); len(leftover) > 0 && !stoppedByUser && !contextReset && ectx.Err() == nil && !e.IsPaused(t.ID) && !e.IsDeleting(t.ID) {
			t.NotifyUrgentTrigger(agent.TriggerEvent{
				Kind:         "human_chat",
				HumanMessage: strings.Join(leftover, "\n"),
			})
		} else if !stoppedByUser && !contextReset && ectx.Err() == nil && !e.IsPaused(t.ID) && !e.IsDeleting(t.ID) && !e.isSettling(t.ID) {
			if open, err := t.Store.HasOpenGoal(); err == nil && !open {
				e.settleGoallessIfDrained(t)
			}
		}
		e.touch(t.ID)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.notify:
			runRound("edge") // worker 写回/结算 / 突破 / 人工操作 / 队列饥饿
		case <-recoveryTimer.C:
			if lastRoundFailed {
				runRound("recovery")
			}
		}
		if lastRoundFailed {
			resetPlannerTimer(recoveryTimer, recoveryInterval)
		} else {
			stopTimer(recoveryTimer)
		}
	}
}

// workerDispatcher spawns one dedicated independent worker goroutine per claimed
// intent (worker#<id>), gated dynamically by the task concurrency limit so
// independent intents never reuse slots or block one another across sessions.
func (e *Engine) workerDispatcher(ctx context.Context, t *Task) {
	var active atomic.Int32
	dispatchAvailable := func() {
		for {
			if ctx.Err() != nil || e.IsPaused(t.ID) || e.IsDeleting(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) {
				return
			}
			if e.isSettling(t.ID) && !e.isGoalDraining(t.ID) {
				return
			}
			_, worker := e.snapshotFor(t)
			if worker == nil {
				return
			}
			limit := e.taskConcurrencyLimit(t)
			e.setTaskWorkers(t.ID, limit)
			runningNow := int(active.Load())
			if runningNow >= limit {
				t.UpdateRuntimeLoad(runningNow, int(t.claimableHint.Load()), limit)
				return
			}
			intent := e.claimNextIntent(t)
			if intent == nil {
				if runningNow < limit && e.tryUnparkDeferredForFocus(t, limit) {
					continue
				}
				t.UpdateRuntimeLoad(runningNow, 0, limit)
				// 队列已无可领意图且仍有空闲 worker 槽位时（或全员均已停下时），立即冲刷
				// 待处理事件唤醒 Planner（全部空闲时连同低优批一并带出；仍有运行中 worker 时
				// 只因离散待投递触发才冲刷，避免提前惊醒中间常规写回）。
				if !e.isSettling(t.ID) {
					if (runningNow == 0 && t.HasPendingPlannerEvents()) || (runningNow < limit && t.HasPendingTriggers()) {
						t.FlushPendingOnIdle()
					}
				}
				return
			}
			workerName := fmt.Sprintf("worker#%d", intent.ID)
			rt, ok := e.tryBeginWorkerRoutine(t)
			if !ok {
				if reverted, rerr := t.Store.RevertUnstartedClaim(intent.ID, workerName, intent.ExecutionGeneration); rerr != nil || !reverted {
					_ = transitionIntentState(t.Store, intent.ID, "running", "open")
				}
				return
			}
			newRunning := int(active.Add(1))
			remainingClaimable := max(0, int(t.claimableHint.Load())-1)
			t.UpdateRuntimeLoad(newRunning, remainingClaimable, limit)
			log.Printf("[worker %s] task %s 领取意图 #%d", workerName, t.ID, intent.ID)
			runTaskRoutine(rt, func(loopCtx context.Context) {
				defer func() {
					active.Add(-1)
					e.decInflight(t.ID)
					t.NotifyWorkers()
				}()
				// Per-prefix Leader-First warming and steady-state concurrency
				// pacing are handled at the HTTP transport layer by agent.PrefixPacer
				// keyed on (host|model|prefixHash), avoiding coarse task-level waits.
				e.runIntent(loopCtx, t, workerName, worker, intent, "", "")
			})
		}
	}

	ticker := time.NewTicker(800 * time.Millisecond)
	defer ticker.Stop()
	dispatchAvailable()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.workerNotify:
			dispatchAvailable()
		case <-ticker.C:
			e.maybeExpireFocus(t, e.taskConcurrencyLimit(t))
			e.scanHoneypotPassively(t)
			dispatchAvailable()
		}
	}
}

// runIntent executes and fully settles one already-claimed (state=running) intent.
// Both the pool worker loop (via runWorkerStep) and the human-message handler (via
// runDetachedIntent, a dedicated goroutine outside the worker pool) call it, so the
// execute/retry/state-write logic lives in exactly one place. A non-empty message
// is injected as this turn's input through ExecuteWithMessage; requestID keys the
// transcript marker that dedups re-injection across model_error retries. The caller
// must already hold one task-operation admission for the whole sequence so a delete
// cannot observe quiescence between the LLM return and the final DB writes.
func (e *Engine) runIntent(ctx context.Context, t *Task, name string, worker *agent.Worker, intent *db.Node, requestID, message string) bool {
	authority := intent.WriteAuthority(tidOfTask(t), t.ExpID)
	store := t.Store.WithAuthority(authority)
	if intent.LogicalSessionID != "" {
		e.trackTaskSession(t.ID, intent.LogicalSessionID)
		value, _ := e.sessionLocks.LoadOrStore(intent.LogicalSessionID, make(chan struct{}, 1))
		gate := value.(chan struct{})
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			if _, err := store.ParkIntentForRestart(intent.ID, slotNumber(name)); err != nil {
				log.Printf("[worker %s] 会话等待取消回退失败: %v", name, err)
			}
			return true
		}
	}
	hasChatMessage := message != ""
	e.stampFirstRun(t) // 首次真正执行 → 盖 first_run_at + 算 deadline(仅带 timeout 的任务)
	e.warnIfDirectEgress(t)
	e.touch(t.ID)
	slotNo := slotNumber(name)
	emit := func(r db.Activity) {
		if r.SlotNo == nil && slotNo > 0 {
			n := slotNo
			r.SlotNo = &n
		}
		e.observeEgress(t, r)
		e.observeEgressBlocked(t, r)
		e.emitActivity(t, r)
	}
	ectx := e.clockCtx(e.intentExecContextFor(ctx, t, authority), t, false) // cancellable by Pause; 带任务 deadline
	if ectx.Err() != nil || e.IsDeleting(t.ID) {
		// 关停取消也要带续跑标记：优雅关停会在退出前等 run 收尾，残留行不会停在
		// running，启动时的 ResetRunningIntents 兜不到它们。
		if ectx.Err() != nil && !e.IsDeleting(t.ID) && shutdownAborted(context.Cause(ectx)) {
			if changed, err := store.ParkIntentForRestart(intent.ID, slotNo); err != nil {
				log.Printf("[worker %s] task %s 意图 #%d 关停回退失败: %v", name, t.ID, intent.ID, err)
			} else if changed {
				log.Printf("[worker %s] task %s 意图 #%d 因进程关停结束，已标记重启续跑（槽位 %d）", name, t.ID, intent.ID, slotNo)
			}
		} else if reverted, rerr := store.RevertUnstartedClaim(intent.ID, name, intent.ExecutionGeneration); rerr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 领取后回退失败: %v", name, t.ID, intent.ID, rerr)
		} else if !reverted {
			if err := transitionIntentState(store, intent.ID, "running", "open"); err != nil {
				log.Printf("[worker %s] task %s 意图 #%d 领取后回退失败: %v", name, t.ID, intent.ID, err)
			}
		}
		return true
	}
	// per-work child context so the planner's kill_work can stop just this work.
	workCtx, workCancel := context.WithCancelCause(ectx)
	runHandle := e.registerWork(intent.ID, workCancel, authority)
	// wrap the guard hooks so steer_work can inject a mid-run course-correction
	// for THIS intent (drained before the worker's next tool call).
	iid := intent.ID
	// 意图租约心跳：每个活动(LLM 回合/工具调用)最多每 TTL/3 续一次租——心跳即进度证据，
	// 长时间无活动的 running 意图由任务协调器的看门狗取消并回收重派。续租失败（租约已
	// 易主）只记日志：本 run 的终态写入会因 CAS 失败而自然让位。
	var lastLeaseRenew atomic.Int64
	renewLease := func() {
		now := time.Now().UnixNano()
		last := lastLeaseRenew.Load()
		if now-last < int64(intentLeaseRenewInterval) || !lastLeaseRenew.CompareAndSwap(last, now) {
			return
		}
		if ok, err := store.TouchIntentLease(iid, name, db.IntentLeaseTTL); err == nil && !ok {
			log.Printf("[worker %s] task %s 意图 #%d 租约已易主，续租未生效", name, t.ID, iid)
		}
	}
	emitRenew := func(r db.Activity) { renewLease(); emit(r) }
	taskEmit := func(a db.Activity) {
		nid := iid
		a.NodeID, a.Worker = &nid, name
		if a.SlotNo == nil && slotNo > 0 {
			n := slotNo
			a.SlotNo = &n
		}
		emitRenew(a)
	}
	label := fmt.Sprintf("%s · #%d", name, iid)
	workCtx = intercept.WithTaskContext(workCtx, t.ID, label, taskEmit)
	// nudges 有意建在 model_error 重跑循环之外:空转续跑的上限是「这条意图」的总量，
	// 重跑一轮不该把额度清零重来。
	hooks := steerHooks{
		inner:  t.Guard.Hooks(),
		drain:  func() (steerMsg, bool) { return e.drainBlockingSteer(iid) },
		nudges: &atomic.Int64{},
		limit:  e.emptyTurnNudgeLimit(),
		label:  label,
	}
	workCtx = agent.WithWorkerAdvisoryDrain(workCtx, func() []string { return e.drainAdvisorySteers(iid) })
	// UI 的槽位会话需要一条意图边界气泡；同一 intent 被暂停/续跑时只写一次。
	if slotNo > 0 {
		if started, _ := store.HasIntentStartActivity(iid); !started {
			boundary := db.Activity{
				NodeID: &iid, Worker: name, Kind: "intent",
				Summary: intentSummaryOf(intent), Detail: string(intent.Payload),
			}
			if slotNo > 0 {
				n := slotNo
				boundary.SlotNo = &n
			}
			e.emitActivity(t, boundary)
		}
	}
	if err := store.RecordIntentStart(iid); err != nil {
		log.Printf("[worker %s] task %s 首次执行时间记录失败: %v", name, t.ID, err)
	}
	wTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
	var intentRetryHint *agent.RetryHint
	workCtx, intentRetryHint = agent.WithRetryHint(workCtx)
	e.BeginLLMCall(t.ID)
	var reason harness.TerminalReason
	var wrote agent.WriteCounts
	var err error
	if hasChatMessage {
		reason, wrote, err = worker.ExecuteWithMessage(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emitRenew, e.m.enrich, t.NotifyFinding, requestID, message)
	} else {
		reason, wrote, err = worker.Execute(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emitRenew, e.m.enrich, t.NotifyFinding)
	}
	e.EndLLMCall(t.ID)
	// model_error 收场 → 额外重跑几次（带抖动与 Retry-After 的退避后再试）。仅在意图仍属本 work、
	// 任务未暂停/未终止/未取消【且未进入收尾】时重试；否则让位给对应分支处理。
	maxRetries, retryBackoff := e.modelErrorRetryPolicy()
	for attempt := 1; attempt <= maxRetries &&
		retryableWorkerModelError(reason, err) &&
		workCtx.Err() == nil && ectx.Err() == nil && !e.IsPaused(t.ID) && !e.isSettling(t.ID); attempt++ {
		wait := agent.EffectiveBackoff(retryBackoff, max(intentRetryHint.Take(), agent.RetryAfterOf(err)), 60*time.Second)
		// 重试是**警告**不是错误：以前因「重试」二字被判成 error，而这条恰恰说明
		// 平台正在按预期自愈。
		slogFor("worker").Warn("model_error 收场，稍后重试",
			"worker", name, "task", t.ID, "intent", intent.ID,
			"backoff", wait.String(), "attempt", attempt, "max", maxRetries)
		if sleepCtx(workCtx, wait) {
			break // 退避期间被取消（终止/暂停）→ 交给下方分支处理
		}
		_ = intentRetryHint.Take()
		e.BeginLLMCall(t.ID)
		if hasChatMessage {
			reason, wrote, err = worker.ExecuteWithMessage(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emitRenew, e.m.enrich, t.NotifyFinding, requestID, message)
		} else {
			reason, wrote, err = worker.Execute(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emitRenew, e.m.enrich, t.NotifyFinding)
		}
		e.EndLLMCall(t.ID)
	}
	// Capture kill state before detachWork cancels workCtx. kill = this work's
	// ctx was cancelled (planner kill_work) while the TASK ctx kept running; a
	// pause cancels the task ctx (ectx) instead. Checking workCtx.Err() AFTER
	// unregister would always be true (unregister cancels it) → every completed
	// work would be wrongly marked stopped.
	workCause := context.Cause(workCtx)
	killed := workCtx.Err() != nil && ectx.Err() == nil
	// 赛马落败：DB 已由解析器落成 race_lost（终态），这里只需停止运行、不写状态。
	// 必须放在 killed 分支之前——killed 会尝试 running→stopped 的 CAS，而行已
	// 不是 running，那条 CAS 必然失败并打出误导性的"落库失败"日志。
	if errors.Is(workCause, agent.AbortRaceLost) {
		e.detachWork(intent.ID, runHandle)
		_, _ = store.RetireMidRunHintsForIntent(intent.ID)
		log.Printf("[worker %s] task %s 意图 #%d 赛马落败，运行已停止", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	action, completeWork := e.detachWork(intent.ID, runHandle)
	_, _ = store.RetireMidRunHintsForIntent(intent.ID)
	// A caller may stop waiting and release its in-memory reservation before the
	// agent honors cancellation. The named context cause remains authoritative and
	// still settles the stopped run into a recoverable state.
	if action == "" {
		switch {
		case errors.Is(workCause, agent.AbortWorkPausedByUser):
			action = "pause"
		case errors.Is(workCause, agent.AbortWorkCancelledByUser):
			action = "cancel"
		case errors.Is(workCause, agent.AbortWorkLeaseExpired):
			action = "lease"
		}
	}
	var controlErr error
	defer func() { completeWork(controlErr) }()
	if action == "pause" {
		controlErr = transitionIntentState(store, intent.ID, "running", "paused")
		if controlErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 暂停状态落库失败: %v", name, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 已暂停", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	if action == "cancel" {
		// Park the stopped run in paused before handing cleanup to the API. If the
		// request disconnects after cancellation, the intent remains recoverable and
		// a later cancel can finish cleanup instead of leaving a phantom running row.
		controlErr = transitionIntentState(store, intent.ID, "running", "paused")
		if controlErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 取消栅栏落库失败: %v", name, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 已停止，等待取消清理", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	if action == "lease" {
		// 租约到期被看门狗回收：意图退回 open 重新领取（从 transcript 续跑）。看门狗通常
		// 已先一步把状态 CAS 到 open，此时这里转换失败属预期，只记一行日志。
		if err := transitionIntentState(store, intent.ID, "running", "open"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 租约回收回退(预期:看门狗已改状态): %v", name, t.ID, intent.ID, err)
			return true
		} else {
			log.Printf("[worker %s] task %s 意图 #%d 因租约到期结束，已退回 open 等待重派", name, t.ID, intent.ID)
		}
		e.touch(t.ID)
		t.NotifyRequeued(intent.ID, "租约到期（心跳停止），意图退回 open 等待重派")
		return true
	}
	// if a pause cancelled this run mid-flight, return the intent to the frontier
	// so it is re-claimed on resume — the worker will resume the prior LLM
	// conversation from its transcript instead of restarting from scratch.
	if ectx.Err() != nil && taskExecutionPaused(context.Cause(ectx)) {
		if err := transitionIntentState(store, intent.ID, "running", "open"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 任务暂停回退失败: %v", name, t.ID, intent.ID, err)
		}
		return true
	}
	// 任务超时收尾的硬兜底 cancel(非 pause、非 kill)取消了本 run → 归为 exhausted(已收尾),
	// 不要误标 blocked。此时 worker 通常已在 settlement 阶段把结果写回。
	if ectx.Err() != nil && e.isSettling(t.ID) {
		if err := transitionIntentState(store, intent.ID, "running", "exhausted"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 超时收尾状态落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 因任务超时收尾结束(exhausted)，写回 %s", name, t.ID, intent.ID, wrote)
		e.touch(t.ID)
		return true
	}
	// 任务已判完成(done via 常规路径)→ 上面 cancelExec 取消了本 run。意图结果已无意义,
	// 标 stopped(不是 blocked),别污染已完成任务的意图状态。
	if ectx.Err() != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		if err := transitionIntentState(store, intent.ID, "running", "stopped"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 终态停止落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 因任务已完成而取消(stopped)", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	// 进程关停（SIGTERM/SIGINT、一键更新重启）取消了本 run → 退回 open，**不标 blocked**。
	// 关停不是"这条意图没探成"：agent.AbortShutdown 的说明就是"重启后残留的 running 意图会
	// 重置为 open 并重新执行"。此前没有这条分支，靠"终态写入恰好撞上关池子而失败"才达成
	// ——写入赶在关池子之前成功时，意图会被标成 blocked 这种假失败，而启动重置只认
	// running、不修它（planner 会把它当外部故障重派，但图上留了个假终态）。
	// 排在其它特判之后：超时收尾/任务终态/kill 都比"整个进程要关了"更具体。
	if ectx.Err() != nil && shutdownAborted(context.Cause(ectx)) {
		// 带上 resume_after_restart/resume_slot：优雅关停会等 run 收尾，启动重置
		// 只认 running 行，不在这里标就没人标。
		changed, err := store.ParkIntentForRestart(intent.ID, slotNo)
		if err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 关停回退失败: %v", name, t.ID, intent.ID, err)
		} else if changed {
			log.Printf("[worker %s] task %s 意图 #%d 因进程关停结束，已标记重启续跑（槽位 %d）", name, t.ID, intent.ID, slotNo)
		}
		e.touch(t.ID)
		return true
	}
	// killed by the planner: mark stopped (don't write back results, don't auto-reclaim).
	if killed {
		if err := transitionIntentState(store, intent.ID, "running", "stopped"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d planner 停止落库失败: %v", name, t.ID, intent.ID, err)
			controlErr = err
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 被终止(stopped)", name, t.ID, intent.ID)
		e.touch(t.ID)
		t.NotifyDone(intent.ID, "stopped")
		e.notifyMainIntentSettled(t, intent, "stopped")
		return true
	}
	if err != nil {
		log.Printf("[worker %s] intent %d: %v", name, intent.ID, err)
	}
	// ── P13 意图收尾门 ── 本次 run 正常收笔（err==nil）才走：托管长任务还在跑时
	// 不做终态判定（详见 execGate）。blocked（run 自身出错）不走此门——没测成不是
	// 结论，也不会被当成测干净。
	if err == nil && e.execGate(t, intent.ID, name, authority) {
		e.touch(t.ID)
		return true
	}
	// terminal分流：撞步数上限 ≠ 完成。max_turns→exhausted（规划者据此知道这个方向
	// 试过但没真正做完、需换角度，而非当成已覆盖永久跳过）；出错→blocked；正常→done。
	outcome := ""
	if o, outcomeErr := store.GetIntentSemanticOutcome(intent.ID); outcomeErr == nil {
		outcome = o
	}
	intentKind := intentKindOf(intent)
	// 历史产出：重试/续跑只看见本次 run 的写回。若这条意图在前几轮已经产出过，
	// 本次没有新产出不等于“从没产出”——否则续跑会被误判 no_output，规划者据此
	// 把一条已经探出东西的方向当成没做。只在确实需要判定时查一次库。
	var prior intentPriorOutput
	if wrote.Total() == 0 || (intentKind == "verify" && wrote.ValidationTotal() == 0) {
		if anyOut, validation, herr := store.IntentPriorOutput(intent.ID); herr == nil {
			prior = intentPriorOutput{Any: anyOut, Validation: validation}
		} else {
			log.Printf("[worker %s] task %s 意图 #%d 历史产出查询失败（按本次口径结算）: %v", name, t.ID, intent.ID, herr)
		}
	}
	state := settleIntentState(err, reason, wrote, outcome, intentKind, prior)

	if reason == harness.ReasonMaxTurns || reason == harness.ReasonTimeout {
		log.Printf("[worker %s] intent %d 撞步数上限或运行超时(exhausted)，收尾后写回 %s", name, intent.ID, wrote)
	}
	blockedReason := ""
	if state == "blocked" && isTaskLLMChainExhausted(err) {
		blockedReason = db.IntentBlockedLLMQuota
	}
	var validated []int64
	if intentKind == "verify" && (state == "done" || state == "negative") {
		validated = wrote.ValidationAssetIDs()
	}
	if stateErr := store.SettleIntent(intent.ID, state, validated, blockedReason); stateErr != nil {
		controlErr = stateErr
		log.Printf("[worker %s] task %s 意图 #%d 结算拒绝: %v", name, t.ID, intent.ID, stateErr)
		return true
	}
	logUnvalidatedBoundAssets(t, intent, validated)
	log.Printf("[worker %s] task %s 意图 #%d 结束: %s (写回 %s)", name, t.ID, intent.ID, state, wrote)
	e.touch(t.ID)
	t.NotifyDone(intent.ID, state) // results changed the graph -> wake the planner with the real terminal state
	e.notifyMainIntentSettled(t, intent, state)
	return true
}

// SetOnMainIntentSettled registers the server callback fired asynchronously
// whenever a MainAgent-dispatched intent reaches a terminal state.
func (e *Engine) SetOnMainIntentSettled(fn func(t *Task, intentID int64, mainSeg int, state string)) {
	if e == nil {
		return
	}
	e.onMainIntentSettled = fn
}

func (e *Engine) notifyMainIntentSettled(t *Task, intent *db.Node, state string) {
	if e == nil || t == nil || intent == nil || e.onMainIntentSettled == nil {
		return
	}
	if e.IsDeleting(t.ID) {
		return
	}
	node := intent
	if t.Store != nil {
		if latest, err := t.Store.GetNode(intent.ID); err == nil && latest != nil {
			node = latest
		}
	}
	seg, ok := db.IntentMainCallbackSeg(node)
	if !ok {
		return
	}
	cb := e.onMainIntentSettled
	intentID := intent.ID
	goSafe("engine/main-callback", nil, func() {
		cb(t, intentID, seg, state)
	})
}

// settleIntentState 决定一条意图本次 run 结束后落哪个终态。抽成纯函数是因为三条规则
// 互相压制，埋在 settler 里只能靠读代码猜：
//
//  1. 运行结果：出错 → blocked；撞步数上限 / 超时 → exhausted（"试过但没做完"，
//     planner 据此换角度，而不是当成已覆盖永久跳过）；
//  2. 语义终态：worker 经 conclude_intent 声明 negative / out-of-scope / blocked 时以
//     语义为准。negative/out-of-scope 是方向结论，blocked 是「平台或外部因素导致本
//     意图无法执行」——三者都只在正常完成时生效；出错/超时（blocked/exhausted）压过
//     它，没跑成不能被包装成任何结论；
//  3. **空跑**：正常结束、什么都没写回、也没有语义结论 → no_output。
//     此前这种 run 落 done：planner 当成"已覆盖"不再派、覆盖度当成"已测"，
//     整条方向就这样静默消失——而它可能连一次探针都没发出去。
//
// logUnvalidatedBoundAssets keeps the coverage warning that survived settlement:
// a verify intent bound to several assets may have validated only some of them.
func logUnvalidatedBoundAssets(t *Task, intent *db.Node, validated []int64) {
	bound := intentAssetIDsOf(intent)
	if t == nil || intent == nil || len(bound) <= 1 || len(validated) == 0 {
		return
	}
	covered := make(map[int64]bool, len(validated))
	for _, id := range validated {
		covered[id] = true
	}
	var missing []int64
	for _, id := range bound {
		if !covered[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
	log.Printf("[worker] task %s 意图 #%d 绑定了 %d 个资产，但只验证了 %d 个；未验证资产: %v",
		t.ID, intent.ID, len(bound), len(validated), missing)
}

// intentAssetIDsOf 读意图 payload 的 asset_ids（覆盖矩阵与收尾提示共用）。
func intentAssetIDsOf(n *db.Node) []int64 {
	if n == nil || len(n.Payload) == 0 {
		return nil
	}
	var p struct {
		AssetIDs []int64 `json:"asset_ids"`
	}
	if err := json.Unmarshal(n.Payload, &p); err != nil {
		return nil
	}
	return p.AssetIDs
}

// intentKindOf 读意图的完成口径（payload.intent_kind）。空 = 旧意图，
// 沿用历史判定（任何写回都算产出），不能因为字段缺失改变既有任务的行为。
func intentKindOf(n *db.Node) string {
	if n == nil || len(n.Payload) == 0 {
		return ""
	}
	var p struct {
		Kind string `json:"intent_kind"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return strings.TrimSpace(p.Kind)
}

// intentPriorOutput 是这条意图在本次 run 之前已经留下的产出（见
// ExplorationStore.IntentPriorOutput）。Any 覆盖资产锚定与图产出；Validation
// 只覆盖验证级产出（事实/漏洞/战果/检测/遗留物），供 verify 口径使用。
type intentPriorOutput struct {
	Any        bool
	Validation bool
}

func settleIntentState(err error, reason harness.TerminalReason, wrote agent.WriteCounts, semanticOutcome, intentKind string, prior intentPriorOutput) string {
	state := "done"
	switch {
	case err != nil:
		state = "blocked"
	case reason == harness.ReasonMaxTurns || reason == harness.ReasonTimeout:
		state = "exhausted"
	}
	if state != "done" {
		return state
	}
	if semanticOutcome == "negative" || semanticOutcome == "out-of-scope" || semanticOutcome == "blocked" {
		return semanticOutcome
	}
	// 本次没写回，但这条意图前几轮已经产出过 → 仍是 done（续跑不能抹掉前段成果）。
	if wrote.Total() == 0 && !prior.Any {
		return "no_output"
	}
	// 验证意图的完成依据是「验证结果」，不是「登记了几个资产」：只 insert_assets
	// 的 verify 意图没有证明任何东西，落 no_output 让 planner 换打法重派，而不是
	// 当成已覆盖——覆盖矩阵与报告都按终态算，一处放宽就会把"没测"记成"测过"。
	// 历史验证产出同样算数：续跑重复登记旧资产不代表这条验证没做过。
	if intentKind == "verify" && wrote.ValidationTotal() == 0 && !prior.Validation {
		return "no_output"
	}
	return "done"
}

// execGate is the P13 finalization gate. A run that finishes normally while ITS OWN
// hosted long tasks (nuclei/ffuf/nmap scans, dictionary batches) are still running
// must not settle the intent: the output is not in yet, and settling now would be
// "宣布这方向探完了 while the scan is still going". The intent stays running and
// an execution watcher is registered — when the executions reach a terminal state
// the intent goes back to 'open' (the pool re-claims it, the worker resumes from its
// transcript) and the planner is woken. Returns true when the caller must not settle.
//
// Factored out of runIntent so the acceptance suite can drive the decision against a
// real ledger without a live LLM run.
func (e *Engine) execGate(t *Task, intentID int64, worker string, authority ...db.WriteAuthority) bool {
	if (e.isSettling(t.ID) && !e.isGoalDraining(t.ID)) || isTerminalStatus(e.m.TaskStatus(t.ID)) {
		return false
	}
	execs := e.m.Executions()
	if execs == nil {
		return false
	}
	active, queryErr := execs.ActiveForIntent(intentID)
	if queryErr != nil {
		log.Printf("[exec] task %s 意图 #%d 状态未知，保持 running 等待台账恢复: %v", t.ID, intentID, queryErr)
		e.watchExecutions(t, intentID, authority...)
		return true
	}
	if len(active) == 0 {
		return false
	}
	parts := make([]string, 0, len(active))
	for _, a := range active {
		desc := a.Description
		if desc == "" {
			desc = preview(a.Command, 60)
		}
		parts = append(parts, fmt.Sprintf("#%d %s: %s", a.ID, a.Tool, desc))
	}
	log.Printf("[worker %s] task %s 意图 #%d 收笔但仍有 %d 个执行在跑，意图保持 running: %s",
		worker, t.ID, intentID, len(active), strings.Join(parts, " / "))
	nid := intentID
	e.emitActivity(t, db.Activity{NodeID: &nid, Worker: worker, Kind: "execution_pending",
		Summary: fmt.Sprintf("收笔待执行：%d 个长任务仍在跑，意图暂不判完", len(active)),
		Detail:  "在跑：" + strings.Join(parts, " / ") + "\n执行全部落终态后本意图会自动退回 open 续跑（已写入的产出保留）。"})
	e.watchExecutions(t, intentID, authority...)
	return true
}

// watchExecutions is the execution watcher behind the P13 finalization gate: it
// polls the ledger until the intent has no in-flight execution left, then returns
// the intent to 'open' (the pool re-claims it and the worker resumes from its
// transcript) and wakes the planner with a done-trigger. Registered at most once
// per intent — the intent stays running while the watcher lives, so only one run
// can have parked it. In-memory by design: a restart is covered by orphan
// reconciliation (those rows go terminal) plus the lease watchdog.
func (e *Engine) watchExecutions(t *Task, intentID int64, authorities ...db.WriteAuthority) {
	var a db.WriteAuthority
	if len(authorities) > 0 {
		a = authorities[0]
	} else {
		n, err := t.Store.GetNode(intentID)
		if err != nil || n == nil {
			return
		}
		a = n.WriteAuthority(tidOfTask(t), t.ExpID)
	}
	store := t.Store.WithAuthority(a)
	watchCtx, cancel := context.WithCancel(e.runtimeCtx(t.ID))
	handle := &execWatchHandle{generation: a.Generation, taskID: t.ID, cancel: cancel, done: make(chan struct{})}
	for {
		previous, loaded := e.execWatch.LoadOrStore(intentID, handle)
		if !loaded {
			break
		}
		old, ok := previous.(*execWatchHandle)
		if !ok {
			e.execWatch.Store(intentID, handle)
			break
		}
		if old.generation == a.Generation {
			cancel()
			return
		}
		if e.execWatch.CompareAndSwap(intentID, previous, handle) {
			old.cancel()
			break
		}
	}
	goSafe("engine/execution-watch", nil, func() {
		defer close(handle.done)
		defer cancel()
		defer e.execWatch.CompareAndDelete(intentID, handle)
		execs := e.m.Executions()
		if execs == nil {
			return
		}
		deadline := time.NewTimer(execWatchMax)
		defer deadline.Stop()
		ticker := time.NewTicker(execWatchPoll)
		defer ticker.Stop()
		timedOut := false
		queryFailed := false
	watchLoop:
		for {
			if isTerminalStatus(e.m.TaskStatus(t.ID)) || (e.isSettling(t.ID) && !e.isGoalDraining(t.ID)) {
				return
			}
			active, err := execs.ActiveForIntent(intentID)
			if err == nil && len(active) == 0 {
				break
			}
			if err != nil && !queryFailed {
				log.Printf("[exec] task %s 意图 #%d 查询失败，禁止提前回队: %v", t.ID, intentID, err)
			}
			queryFailed = err != nil
			select {
			case <-watchCtx.Done():
				e.settleControlledExecutionWatch(t, store, intentID, handle)
				return
			case <-ticker.C:
			case <-deadline.C:
				timedOut = true
				break watchLoop
			}
		}
		if watchCtx.Err() != nil {
			e.settleControlledExecutionWatch(t, store, intentID, handle)
			return
		}
		if action := handle.getAction(); action != "" {
			e.settleControlledExecutionWatch(t, store, intentID, handle)
			return
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) || (e.isSettling(t.ID) && !e.isGoalDraining(t.ID)) {
			return
		}
		if timedOut {
			execs.CancelForIntent(watchCtx, intentID, "执行观察等待超时")
			log.Printf("[exec] task %s 意图 #%d 未确认正常收束，保持 running 交由租约对账", t.ID, intentID)
			return
		}
		rows, readErr := execs.ListForIntent(intentID)
		if readErr != nil {
			log.Printf("[exec] task %s 意图 #%d 收束摘要读取失败: %v", t.ID, intentID, readErr)
			return
		}
		// 执行落终态 → 把这条意图交回可领取状态。CAS 失败（意图已被别的路径收走/
		// 任务已停）只记一行日志：终态已有人负责，观察者静默退出。
		reopened, err := store.CompareAndSetIntentState(intentID, "running", "open")
		if err != nil {
			log.Printf("[exec] task %s 意图 #%d 执行收束后回退失败: %v", t.ID, intentID, err)
			return
		}
		if !reopened {
			log.Printf("[exec] task %s 意图 #%d 执行收束，但意图已不在 running（无需回退）", t.ID, intentID)
			return
		}
		nid := intentID
		e.emitActivity(t, db.Activity{NodeID: &nid, Worker: "system", Kind: "execution_done",
			Summary: "长任务执行收束，意图退回待领续跑", Detail: executionDigest(rows)})
		log.Printf("[exec] task %s 意图 #%d 执行收束，已退回 open", t.ID, intentID)
		e.touch(t.ID)
		t.NotifyRequeued(intentID, "托管长任务执行收束")
	})
}

// settleControlledExecutionWatch lets user pause/cancel win over the watcher's
// normal "return to open" path. Pause keeps the intent recoverable; cancel parks
// it as paused so the API's soft-delete cleanup can proceed.
func (e *Engine) settleControlledExecutionWatch(t *Task, store *db.ExplorationStore, intentID int64, handle *execWatchHandle) {
	action := handle.getAction()
	if action == "" {
		return
	}
	state := "paused"
	if action == "cancel" {
		state = "paused"
	}
	if changed, err := store.CompareAndSetIntentState(intentID, "running", state); err != nil {
		log.Printf("[exec] task %s 意图 #%d 用户 %s 后状态落库失败: %v", t.ID, intentID, action, err)
	} else if changed {
		nid := intentID
		e.emitActivity(t, db.Activity{NodeID: &nid, Worker: "system", Kind: "system",
			Summary: "长任务等待期间用户" + map[string]string{"pause": "暂停", "cancel": "取消"}[action] + "了意图",
			Detail:  "已请求停止托管执行，结果以执行台账为准；已写入的产出保留。"})
		e.touch(t.ID)
	}
}

// executionDigest renders the intent's executions as one readable block (the
// activity detail; the planner reads it back through node_detail).
func executionDigest(rows []*db.ToolExecution) string {
	if len(rows) == 0 {
		return "（无执行记录）"
	}
	var b strings.Builder
	for i, r := range rows {
		if i >= 10 {
			b.WriteString(fmt.Sprintf("… 共 %d 条执行记录\n", len(rows)))
			break
		}
		exit := "-"
		if r.ExitCode != nil {
			exit = strconv.Itoa(*r.ExitCode)
		}
		b.WriteString(fmt.Sprintf("#%d [%s] %s exit=%s bytes=%d\n  命令: %s\n  输出文件: %s\n",
			r.ID, r.Status, r.Error, exit, r.OutputBytes, preview(r.Command, 160), r.OutputPath))
		// 头部与尾部都给：扫描类命令（nmap/ffuf/nuclei）的命中行往往在最前面，
		// 只给尾部的话续跑的 worker 会漏掉它们。输出文件本身也给了路径，
		// 需要更多时可以直接 grep。
		if head := strings.TrimSpace(readOutputHead(r.OutputPath, 1024)); head != "" {
			b.WriteString("  开头输出: " + preview(head, 1000) + "\n")
		}
		if tail := strings.TrimSpace(r.PartialTail); tail != "" {
			b.WriteString("  末尾输出: " + preview(tail, 400) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// runDetachedIntent runs one paused/interrupted intent OUTSIDE the worker pool in
// its own goroutine — the human-message path. It transitions the intent
// fromState->running itself (never through 'open'), so the pool, which only claims
// 'open', can never race it; the "at most one run per intent" invariant still holds
// because winning the CAS is the sole entry and work[intentID] was cleared when the
// previous run settled. fromState is paused, or a recoverable terminal state
// (blocked/exhausted/stopped/no_output) when a human revives an interrupted run.
// Because it does not compete for a frontier slot, a user message continues the
// worker immediately even when all pool slots are busy (mirroring how the
// main-agent chat handler starts its run directly). The spawned goroutine owns one
// task-operation admission for the whole run and roots its context at ctx (pass the
// server root, never the HTTP request, so a disconnect cannot strand the run while
// task pause/delete/shutdown still stops it). Returns an error if the run could not
// be started; the intent is left untouched in that case.
func (e *Engine) runDetachedIntent(ctx context.Context, t *Task, intentID int64, fromState, requestID, message, agentMessage string) error {
	node, err := t.Store.GetNode(intentID)
	if err != nil {
		return err
	}
	if node == nil || node.Kind != db.KindIntent {
		return fmt.Errorf("intent not found")
	}
	_, worker := e.snapshotFor(t)
	if worker == nil {
		return fmt.Errorf("worker 尚未就绪")
	}

	workerName := fmt.Sprintf("worker#%d", intentID)
	e.deleteMu.RLock()
	e.dispatchMu.RLock()
	if e.IsDeleting(t.ID) {
		e.dispatchMu.RUnlock()
		e.deleteMu.RUnlock()
		return fmt.Errorf("%w: task is being deleted", errTaskControlConflict)
	}
	if e.IsPaused(t.ID) {
		e.dispatchMu.RUnlock()
		e.deleteMu.RUnlock()
		return fmt.Errorf("%w: 任务已暂停，无法向 Worker 发送消息", errTaskControlConflict)
	}
	if e.isSettling(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) {
		e.dispatchMu.RUnlock()
		e.deleteMu.RUnlock()
		return fmt.Errorf("%w: 任务已进入收尾或终态，无法向 Worker 发送消息", errTaskControlConflict)
	}
	if !e.beginTaskOperationLocked(t.ID) {
		e.dispatchMu.RUnlock()
		e.deleteMu.RUnlock()
		return fmt.Errorf("%w: task is being deleted", errTaskControlConflict)
	}
	releaseAdmission := true
	claimed, err := t.Store.ClaimNode(ctx, intentID, workerName, fromState, db.IntentLeaseTTL, nil, false)
	if err != nil || claimed == nil {
		e.dispatchMu.RUnlock()
		e.deleteMu.RUnlock()
		if releaseAdmission {
			e.decInflight(t.ID)
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: 意图不再是 %s 状态", db.ErrIntentStateConflict, fromState)
	}
	rt := e.registerTaskRoutines(ctx, t.ID, 1)
	e.dispatchMu.RUnlock()
	e.deleteMu.RUnlock()

	node = claimed
	// Record the human turn as a visible activity BEFORE the run starts, so it is
	// ordered ahead of any worker step and never appears without the run happening.
	// Keep the UI copy concise; ExecuteWithMessage writes the server-resolved
	// reference snapshot into the intent transcript as the LLM input.
	uid := intentID
	e.emitActivity(t, db.Activity{NodeID: &uid, Worker: "user", Kind: "user", Summary: message, Detail: message})
	releaseAdmission = false // ownership of the admission passes to the goroutine
	runTaskRoutine(rt, func(loopCtx context.Context) {
		defer func() {
			e.decInflight(t.ID)
			t.NotifyWorkers()
			if t.Store != nil && !e.IsPaused(t.ID) && !e.isSettling(t.ID) && !e.IsDeleting(t.ID) {
				if snap, err := t.Store.IntentDispatchSnapshot(); err == nil {
					if exploreRunning, _ := snap.ExploreWorkCounts(); exploreRunning == 0 && t.HasPendingPlannerEvents() {
						t.FlushPendingOnIdle()
					}
				}
			}
		}()
		e.runIntent(loopCtx, t, workerName, worker, node, requestID, agentMessage)
	})
	return nil
}

// settleGoallessIfDrained transitions a task with no open goals to terminal done
// once all intents (open/running/paused) have drained. Called both on plannerLoop
// entry and right after a planner round completes so abandon_goal + zero intents
// never leaves the task stranded idle.
func (e *Engine) settleGoallessIfDrained(t *Task) {
	if e.IsDecomposing(t.ID) {
		return // goals are still being materialized; bootstrap will Run again
	}
	t.drainTriggers() // 丢弃累积的 done/finding 触发，避免 goalless 长会话里无界增长
	snap, serr := t.Store.IntentDispatchSnapshot()
	if serr != nil {
		active, err := t.Store.HasActiveIntent()
		if err != nil {
			return
		}
		if active {
			snap = db.IntentDispatch{Open: 1}
		}
	}
	if snap.Open == 0 && snap.Running == 0 && snap.Paused == 0 && snap.Waiting == 0 {
		goals, gerr := t.Store.ListByKind(db.KindGoal, 10000)
		if gerr != nil {
			return
		}
		if len(goals) == 0 {
			intents, ierr := t.Store.ListByKind(db.KindIntent, 1)
			if ierr != nil || len(intents) == 0 {
				return
			}
		}
		if won, err := e.m.SetGoallessDoneGuarded(t.ID); err != nil {
			log.Printf("[goalless] task %s 收尾落 done 失败: %v", t.ID, err)
		} else if won {
			e.cancelExec(t.ID, agent.AbortGoalMet)
			e.completionWarn.Delete(t.ID)
			e.blockedSignature.Delete(t.ID)
			e.budgetStage.Delete(t.ID)
			e.notifyTaskSettled(t.ID)
			e.promoteTaskKnowledge(t)
			met, abandoned := 0, 0
			for _, g := range goals {
				switch g.State {
				case "met":
					met++
				case "abandoned":
					abandoned++
				}
			}
			summary := "目标已全部达成，直投意图已执行完毕，任务结束"
			if abandoned > 0 {
				summary = fmt.Sprintf("目标已全部了结（达成 %d / 放弃 %d），直投意图已执行完毕，任务结束", met, abandoned)
			}
			e.emitActivity(t, db.Activity{Worker: "system", Kind: "text", Summary: summary})
		}
	}
}

// shutdownAborted reports whether this run was cancelled by process shutdown
// (SIGTERM/SIGINT 或一键更新重启). 与 taskExecutionPaused 同款：按登记过的 code 判，
// 别去比字符串以外的什么东西。
func shutdownAborted(cause error) bool {
	var abort *agent.AbortCause
	if !errors.As(cause, &abort) {
		return false
	}
	return abort.Code == "shutdown"
}

func taskExecutionPaused(cause error) bool {
	var abort *agent.AbortCause
	if !errors.As(cause, &abort) {
		return false
	}
	switch abort.Code {
	case "paused_by_user", "paused_by_orchestrator", "paused_on_reload", "paused_race_guard",
		"queued_for_admission", "llm_unavailable_queued", "task_deleted",
		// 这三类不是"意图没探成"，而是平台主动踩了刹车：预算耗尽、停机开关、离开
		// 作业时间窗；以及 planner 判定策略内无方向。被它们取消的意图必须退回 open，
		// 否则恢复后会以 blocked 终态留在图上，planner 会当"没测成"重派，白烧预算。
		"budget_exhausted", "kill_switch", "scope_window_closed", "strategy_exhausted":
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) (done bool) {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(d):
		return false
	}
}

const (
	// focusDeepenTTL bounds how long a deepen focus may keep parked breadth
	// branches out of the queue without a fresh planner decision. A planner
	// that still wants the deep-dive re-asserts the focus and renews this lease.
	focusDeepenTTL = 20 * time.Minute
	// focusDeepenMaxAge caps total continuous deepen duration even when periodic
	// intent additions renew updated_at, forcing a periodic explore rebalance.
	focusDeepenMaxAge = 40 * time.Minute
	// focusStallGrace gives a freshly set deepen focus time to enqueue work
	// before a route with zero open/running intents is treated as stalled.
	focusStallGrace = 8 * time.Minute
	// deepenIdleUnparkGrace waits briefly when a serial deepen chain leaves
	// remaining worker slots idle before auto-unparking paused deferred branches.
	deepenIdleUnparkGrace = 90 * time.Second
	// focusCheckEvery throttles the focus lifecycle DB read behind the
	// dispatcher's 800ms ticker.
	focusCheckEvery = 30 * time.Second
)

// focusReviewInterval rate-limits the focus-review trigger while a deepen focus
// stays expired and the planner has not re-confirmed or switched it.
const focusReviewInterval = 20 * time.Minute

// focusReviewState is the per-task dedup clock for focus_review triggers.
type focusReviewState struct {
	mu   sync.Mutex
	key  string
	last time.Time
}

// maybeExpireFocus checks a deepen focus that has outlived its lease: either
// older than focusDeepenTTL / focusDeepenMaxAge, or its focus route has had no
// open/running work for focusStallGrace. Instead of silently downgrading the
// focus to explore (which erased the non-focus penalty and dropped an
// operator-requested chain back into wide exploration), it keeps deepen and
// wakes the planner to explicitly re-confirm (set_exploration_focus around the
// same routes resets the clock) or switch to explore itself.
func (e *Engine) maybeExpireFocus(t *Task, limit int) bool {
	if e == nil || t == nil || t.Store == nil {
		return false
	}
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) || e.isSettling(t.ID) {
		return false
	}
	now := time.Now().Unix()
	last := t.focusCheckedAt.Load()
	if last > 0 && now-last < int64(focusCheckEvery/time.Second) {
		return false
	}
	t.focusCheckedAt.Store(now)

	focus, err := t.Store.GetExplorationFocus()
	if err != nil || focus.Mode != db.ExploreModeDeepen || !focus.HasTargets() {
		return false
	}
	reason := ""
	nowTime := time.Now()
	age, known := focus.Age(nowTime)
	deepenAge, deepenKnown := focus.DeepenAge(nowTime)
	switch {
	case !known:
		reason = "deepen 焦点缺少有效更新时间，按过期处理"
	case deepenKnown && deepenAge >= focusDeepenMaxAge:
		reason = fmt.Sprintf("deepen 连续聚焦已达 %s 上限", deepenAge.Round(time.Minute))
	case age >= focusDeepenTTL:
		reason = fmt.Sprintf("deepen 焦点已持续 %s，超过 TTL", age.Round(time.Minute))
	default:
		work, werr := t.Store.FocusWorkCounts(focus)
		if werr != nil {
			return false
		}
		if work.Open == 0 && work.Running == 0 && age >= focusStallGrace {
			// Waiting branches are dormant; they must not keep a deepen focus alive
			// indefinitely. TTL/max-age still bound the focus, and this stall check
			// lets breadth resume after the grace period.
			reason = fmt.Sprintf("deepen 焦点路线已 %s 没有 open/running 工作", age.Round(time.Minute))
		}
	}
	if reason == "" {
		e.focusReviewSeen.Delete(t.ID)
		return false
	}
	key := strings.Join(focus.FocusRoutes, ",") + "|" + focus.DeepenStartedAt
	v, _ := e.focusReviewSeen.LoadOrStore(t.ID, &focusReviewState{})
	tr, _ := v.(*focusReviewState)
	if tr == nil {
		tr = &focusReviewState{}
		e.focusReviewSeen.Store(t.ID, tr)
	}
	tr.mu.Lock()
	if tr.key != key {
		tr.key = key
		tr.last = time.Time{}
	}
	if !tr.last.IsZero() && nowTime.Sub(tr.last) < focusReviewInterval {
		tr.mu.Unlock()
		return false
	}
	tr.last = nowTime
	tr.mu.Unlock()
	_ = limit // parked branches stay parked until the planner explicitly decides
	t.deepenIdleSince.Store(0)
	detail := fmt.Sprintf("%s：focus_routes=%v。请本轮显式复核：仍要沿焦点深挖就重新调用 set_exploration_focus(mode=\"deepen\", focus_routes=[...]) 确认（会重置持续时长）；已挖完或该扩散则调用 set_exploration_focus(mode=\"explore\") 切回广度。未确认前保持 deepen：非焦点方向继续按同级 -40 扣分。", reason, focus.FocusRoutes)
	log.Printf("[worker] task %s %s，通知规划者复核聚焦", t.ID, reason)
	e.emitActivity(t, db.Activity{
		Worker:  "system",
		Kind:    "text",
		Summary: reason + "；已通知规划者复核聚焦（保持 deepen 直至确认）",
	})
	t.NotifyFocusReview(detail)
	return true
}

// unparkFocusBranches restores deferred_for_focus intents and wakes the planner
// so the recovered breadth is visible immediately.
func (e *Engine) unparkFocusBranches(t *Task, slots int, reason string) bool {
	if slots < 2 {
		slots = 2
	}
	ids, err := t.Store.AutoUnparkDeferred(slots)
	if err != nil || len(ids) == 0 {
		return false
	}
	log.Printf("[worker] task %s %s，自动恢复 %d 条暂缓支线（%v）", t.ID, reason, len(ids), ids)
	e.emitActivity(t, db.Activity{
		Worker:  "system",
		Kind:    "text",
		Summary: fmt.Sprintf("%s，自动唤醒 %d 条暂缓支线并触发重规划", reason, len(ids)),
	})
	t.NotifyRequeued(ids[0], fmt.Sprintf("%s，自动唤醒 %d 条暂缓支线（%v）", reason, len(ids), ids))
	return true
}

func (e *Engine) tryUnparkDeferredForFocus(t *Task, limit int) bool {
	return e.tryUnparkDeferredForFocusAt(t, limit, time.Now())
}

func (e *Engine) tryUnparkDeferredForFocusAt(t *Task, limit int, now time.Time) bool {
	if e == nil || t == nil || t.Store == nil {
		return false
	}
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) || e.isSettling(t.ID) {
		t.deepenIdleSince.Store(0)
		return false
	}
	if limit <= 0 {
		limit = 1
	}
	snap, err := t.Store.IntentDispatchSnapshot()
	exploreRunning, exploreClaimable := snap.ExploreWorkCounts()
	if err != nil || exploreClaimable > 0 || exploreRunning >= limit {
		t.deepenIdleSince.Store(0)
		return false
	}
	parked, err := t.Store.CountDeferredParkedIntents()
	if err != nil || parked <= 0 {
		t.deepenIdleSince.Store(0)
		return false
	}
	focus, ferr := t.Store.GetExplorationFocus()
	if ferr == nil && focus.Mode == db.ExploreModeDeepen {
		// A serial deepen chain naturally has a short running==0 window between a
		// worker settling and Planner's next round. Do not destroy the focus in that
		// window: require the same idle grace before unparking/downgrading. Waiting
		// branches are dormant, not dry — keep deepen and only fill idle slots.
		nowUnix := now.Unix()
		if since := t.deepenIdleSince.Load(); since == 0 {
			t.deepenIdleSince.CompareAndSwap(0, nowUnix)
			return false
		} else if now.Sub(time.Unix(since, 0)) < deepenIdleUnparkGrace {
			return false
		}
		t.deepenIdleSince.Store(0)
		// Never silently downgrade deepen back to explore (matches maybeExpireFocus
		// and explorationHintBlock: only Planner switches focus mode). Simply unpark
		// deferred branches to keep idle worker slots productive.
		return e.unparkFocusBranches(t, limit-snap.Running, fmt.Sprintf("deepen 串行聚焦存在空闲槽位超 %s", deepenIdleUnparkGrace))
	}
	t.deepenIdleSince.Store(0)
	return e.unparkFocusBranches(t, limit-snap.Running, "当前聚焦队列已排干")
}

// validationDispatchCap keeps automatic playbook validation auxiliary: with a
// single worker it may only use the slot when no ordinary exploration intent is
// claimable, so validation can never starve autonomous exploration.
func validationDispatchCap(workers, exploreClaimable int) int {
	if workers <= 1 && exploreClaimable > 0 {
		return 0
	}
	return db.PlaybookValidationConcurrencyCap(workers)
}

func (e *Engine) claimNextIntent(t *Task) *db.Node {
	e.dispatchMu.RLock()
	defer e.dispatchMu.RUnlock()
	if e.IsPaused(t.ID) || e.IsDeleting(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) {
		return nil
	}
	var fr []*db.Node
	limit := e.taskConcurrencyLimit(t)
	validationCap := db.PlaybookValidationConcurrencyCap(limit)
	validationRunning := 0
	validationCapKnown := false
	autoValidationOn := e.m != nil && e.m.pg != nil && e.m.pg.GetBool(settingPlaybookAutoValidation, false)
	if !autoValidationOn {
		// 全局开关关闭：不再派发任何自动验证意图（cap=0 会让候选窗口排除验证并跳过
		// 领取）；手动 lookup/反馈和历史结果仍保留。
		validationCap = 0
		validationCapKnown = true
	}
	if !e.isSettling(t.ID) {
		if snap, serr := t.Store.IntentDispatchSnapshot(); serr == nil {
			validationRunning = snap.ValidationRunning
			validationCapKnown = true
			if autoValidationOn {
				validationCap = validationDispatchCap(limit, snap.ExploreClaimable)
			}
		}
	}
	if e.isSettling(t.ID) {
		ids := e.goalDrainIDs(t.ID)
		if len(ids) == 0 {
			return nil
		}
		// Only requeued work that was already running may continue to collect its
		// long-task output; fresh branches never enter this subset.
		fr, _ = t.Store.FrontierForIDs(ids)
	} else if validationCapKnown && validationRunning >= validationCap {
		// 验证配额已满：候选窗口直接排除 playbook_validation，避免大量验证意图
		// 占满 top-N 把普通探索意图饿死在窗口外。
		fr, _ = t.Store.FrontierForConcurrencyExcludingValidation(db.DispatchBatchSize, limit)
		t.UpdateQueueWatermark(len(fr), limit)
	} else {
		fr, _ = t.Store.FrontierForConcurrency(db.DispatchBatchSize, limit)
		t.UpdateQueueWatermark(len(fr), limit)
	}
	claimOne := func(in *db.Node) *db.Node {
		workerName := fmt.Sprintf("worker#%d", in.ID)
		node, err := t.Store.ClaimNode(context.Background(), in.ID, workerName, "open", db.IntentLeaseTTL, nil, false, in.Schedule)
		if err != nil || node == nil {
			return nil
		}
		var route string
		if in.Schedule != nil {
			route = in.Schedule.Route
		}
		var p struct {
			AssetIDs []int64 `json:"asset_ids"`
		}
		_ = json.Unmarshal(node.Payload, &p)
		if route != "" || len(p.AssetIDs) > 0 {
			e.lastTopicMu.Lock()
			if e.lastTopic == nil {
				e.lastTopic = map[string]db.TopicAffinityHint{}
			}
			e.lastTopic[t.ID] = db.TopicAffinityHint{Route: route, AssetIDs: p.AssetIDs}
			e.lastTopicMu.Unlock()
		}
		return node
	}
	for _, in := range fr {
		// 自动验证只占独立小配额（max(1, workers/3)），命中卡再多也不能占满
		// worker 槽位挤压普通探索；超过配额的验证意图留在队列里下一轮再派。
		if validationCapKnown && db.IntentIsPlaybookValidation(in) && validationRunning >= validationCap {
			continue
		}
		if node := claimOne(in); node != nil {
			return node
		}
	}
	return nil
}

// warnIfDirectEgress 在任务首次真正运行时提醒：没有配置任何出口代理时，目标流量会
// 直连。平台的既定语义是「显式不配置 = 用户选择直连」，但测试流量直连会把本机真实
// IP 暴露给目标，至少要在任务时间线上说清楚一次。每任务一次，不阻塞。
func (e *Engine) warnIfDirectEgress(t *Task) {
	if e == nil || e.m == nil || t == nil {
		return
	}
	if _, seen := e.egressWarn.LoadOrStore(t.ID, true); seen {
		return
	}
	if strings.TrimSpace(e.m.ProxyAddrForTask(t.ID)) != "" {
		return
	}
	e.emitActivity(t, db.Activity{Worker: "system", Kind: "system",
		Summary: "未配置出口代理：本任务的目标流量将直连",
		Detail:  "测试流量直连会把本机真实 IP 暴露给目标，也无法留下流量证据。目标在公网时请在「设置 → 网络与代理」配置代理池（或 Clash 出口）；确需直连时本提示可忽略。"})
}

// sweepSiblingScope 在每个规划轮开头把「同注册域、但还没进范围」的资产补进本任务范围。
//
// 为什么要在这里补而不是只靠 worker 碰到时补：资产图是全局共享的——别的任务、或
// enrichment 的 DNS/HTTP 补全，都会往同一个注册域下添加主机。那些资产与目标同主体
// （eTLD+1 相同），本就该在测试范围里，但没有任何 worker 会「碰到」它们，于是范围面
// 一直不完整，planner 也就无从知道还有哪些同主体资产可以试。
//
// 失败只记日志：范围补全是尽力而为，不该让一轮规划因此失败。
func (e *Engine) sweepSiblingScope(t *Task) {
	if e == nil || e.m == nil || t == nil {
		return
	}
	as := e.m.Assets()
	if as == nil {
		return
	}
	taskID := parseIntDefault(t.ID)
	// target 策略由根域/公司 scope 覆盖，root sweep 是 no-op；exact 策略仍受 coverage 开关控制。
	if as.TaskAssetScopePolicy(taskID) != db.AssetScopePolicyTarget && !as.CoverageEnabled(taskID) {
		return
	}
	n, err := as.SweepSiblingScope(taskID,
		"与本任务范围同注册域（eTLD+1）的资产，随规划轮自动纳入")
	if err != nil {
		log.Printf("[scope] task %s 同根资产入范围失败: %v", t.ID, err)
		return
	}
	if n > 0 {
		log.Printf("[scope] task %s 自动纳入 %d 个同根资产到测试范围", t.ID, n)
		e.emitActivity(t, db.Activity{Worker: "system", Kind: "system",
			Summary: fmt.Sprintf("测试范围自动扩充：新增 %d 个同注册域资产", n),
			Detail:  "同注册域（eTLD+1）是「确认属于目标」的判定依据。这些资产此前不在范围内，现在可以在正面受阻时转去尝试（横向推进）。"})
	}
}
