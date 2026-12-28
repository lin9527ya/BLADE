package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	pgdb "github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/enrich"
	"github.com/lin9527ya/blade/guard"
	"github.com/lin9527ya/blade/intercept"
	"github.com/lin9527ya/blade/mobile"
	"github.com/lin9527ya/blade/traffic"
)

const (
	// 普通 fact/asset 不再使用定时轮询强行唤醒 planner；保留计数上限以控制单批大小，
	// 随 worker 结算、突破事件或空闲收敛一次性冲刷。
	lowPriorityFactBatch  = 25
	lowPriorityAssetBatch = 10
	// midPriorityCooldown 是非忙碌场景下的极短并发去抖窗口；忙碌运行时改由
	// 真实事件批（完成计数 / 空闲槽位 / 突破事件）驱动，不用时钟定时唤醒。
	midPriorityCooldown     = 5 * time.Second
	midPriorityMaxBatch     = 5
	midPriorityBusyMaxBatch = 10
	workerCountCacheTTL     = 30 * time.Second
	// maxPendingTriggers 防止异常事件流把内存队列撑爆；超出时优先丢低价值批次，
	// 在下一轮提示里用 triggers_dropped 显式告知，而不是静默丢失。
	maxPendingTriggers = 64
)

// Task is one engagement: a description + goal + its own exploration store,
// sharing the process-wide asset store. ID is the PG task id as a string; ExpID
// is the exploration the task owns.
type Task struct {
	ID           string `json:"id"`
	ExpID        int64  `json:"exploration_id"`
	Name         string `json:"name"`   // 可选任务名称;空=未命名
	Remark       string `json:"remark"` // 任务备注（≤2000 字）
	CategoryID   *int64 `json:"category_id,omitempty"`
	CategoryName string `json:"category_name,omitempty"`
	PinnedAt     int64  `json:"pinned_at,omitempty"`
	Description  string `json:"description"`
	Goal         string `json:"goal"`
	CreatedAt    int64  `json:"created_at"`
	CompletedAt  int64  `json:"completed_at,omitempty"` // 进入终态的 unix 秒;0=未完成
	// 实际运行时长（秒）：已结算部分 + 当前段起点（0 = 当前没在计时）。
	// 暂停与排队期间不计入；见 db.StartTaskRunSegment / FinalizeTaskRunSegment。
	ActiveRunSeconds    int64  `json:"active_run_seconds,omitempty"`
	RunSegmentStartedAt *int64 `json:"-"`
	Paused              bool   `json:"paused"`
	PauseReason         string `json:"pause_reason,omitempty"`
	Queued              bool   `json:"queued"` // 因并发上限被挂起、等待空位自动启动;true=尚未开跑
	// QueuedAt is an internal Unix-nanosecond ordering key. It is deliberately
	// finer than CreatedAt so several tasks enqueued in the same second retain
	// their real FIFO order.
	QueuedAt           int64   `json:"queued_at,omitempty"`
	QueueMode          string  `json:"queue_mode,omitempty"`
	ParentRef          string  `json:"parent_ref,omitempty"`     // 父任务 id(编排 spawn 记录)
	LLMProfileID       *int64  `json:"llm_profile_id,omitempty"` // 指定运行本任务 planner/worker 的 LLM 配置;nil=用全局激活配置
	LLMProfileIDs      []int64 `json:"llm_profile_ids,omitempty"`
	ActiveLLMProfileID *int64  `json:"active_llm_profile_id,omitempty"`
	LLMChainRevision   int64   `json:"-"`
	LLMFailoverState   string  `json:"llm_failover_state,omitempty"`
	LLMFailoverReason  string  `json:"llm_failover_reason,omitempty"`
	SourceTaskIDs      []int64 `json:"source_task_ids,omitempty"`
	CompanyIDs         []int64 `json:"company_ids,omitempty"`
	Status             string  `json:"status"` // persisted lifecycle status (done/failed/timeout 为终态；空/其它则由运行态推导)
	// 任务级超时(见 docs/README.md「任务级超时与收尾」)。DeadlineAt/FirstRunAt 为 unix 秒,0=未设/未运行。
	TimeoutSeconds       int    `json:"timeout_seconds"`
	PlanHeartbeatSeconds int    `json:"plan_heartbeat_seconds"` // planner 心跳触发间隔(秒)
	WorkerCount          int    `json:"worker_count"`           // 每任务并发覆盖；0=跟随全局
	CoverageEnabled      bool   `json:"coverage_enabled"`       // 资产覆盖度功能开关(创建时定,默认开)
	AssetScopePolicy     string `json:"asset_scope_policy"`     // exact | target（目标所属全资产）
	LootExecEnabled      bool   `json:"loot_exec_enabled"`      // 任务级后渗透执行 opt-in；默认关
	// CredentialAttemptBudget 是任务级凭据尝试预算/30分钟：-1=继承全局，0=不限。
	CredentialAttemptBudget int                    `json:"credential_attempt_budget"`
	AppMode                 string                 `json:"app_mode"`
	AppPlatform             string                 `json:"app_platform,omitempty"`
	AppPackageName          string                 `json:"app_package_name,omitempty"`
	AppSamplePaths          []string               `json:"app_sample_paths,omitempty"`
	AppManifestJSON         json.RawMessage        `json:"app_manifest_json,omitempty"`
	MobileDeviceID          string                 `json:"mobile_device_id,omitempty"`
	MobileProxyMode         string                 `json:"mobile_proxy_mode,omitempty"`
	FirstRunAt              int64                  `json:"first_run_at,omitempty"`
	DeadlineAt              int64                  `json:"deadline_at,omitempty"`
	Store                   *pgdb.ExplorationStore `json:"-"`
	Guard                   *guard.Guard           `json:"-"`
	notify                  chan struct{}
	workerNotify            chan struct{}
	observerWake            chan struct{}
	lifecycleMu             sync.RWMutex
	llmMu                   sync.RWMutex

	// pendingTriggers accumulates the concrete changes (worker done / finding) that
	// fired planning rounds since the last one consumed them. The debounce coalesces
	// a burst into one round, so several may pile up before drainTriggers() clears them.
	trigMu          sync.Mutex
	pendingTriggers []agent.TriggerEvent
	// 普通 fact/asset 的事件聚合缓冲：纯事件驱动，不再起定时器按时间唤醒；
	// 在 worker 完成结算、突破事件、队列空槽或显式 drainTriggers 时一次性冲刷。
	midPriorityCooldownUntil time.Time
	midPriorityBatchCount    int
	midPrioritySuppressed    bool
	pendingFactCount         int
	pendingFactSummary       string
	pendingFactRefs          []agent.TriggerFactRef
	pendingCandidateCount    int
	pendingCandidateRefs     []agent.TriggerEvent
	pendingAssetCount        int
	pendingAssetSummary      string
	pendingDropped           int
	runningHint              atomic.Int32
	claimableHint            atomic.Int32
	// driftDirty marks that a worker settle/finding happened since the last
	// active drift assessment; plannerLoop consumes it after a round so the
	// corrector does not have to wait for the 30s coordinator sweep.
	driftDirty    atomic.Bool
	workerCapHint atomic.Int32
	urgentWake    atomic.Bool
	// focusCheckedAt (unix 秒) 限制 focus 生命周期检查的频率：dispatcher 的 800ms
	// ticker 每次都调，但真正读 focus 的 DB 查询每 focusCheckEvery 才做一次。
	focusCheckedAt atomic.Int64
	// deepenIdleSince (unix 秒) 记录 deepen 模式下主链有在跑任务但尚有空闲 worker 槽位且存在
	// deferred_for_focus 支线的起始时间，超过 deepenIdleUnparkGrace 后自动唤醒备选支线。
	deepenIdleSince atomic.Int64

	prefixMu       sync.Mutex    `json:"-"`
	prefixState    uint8         `json:"-"` // 0=idle, 1=first-wave leader warming KV cache, 2=warmed
	prefixWarmedAt time.Time     `json:"-"`
	prefixWarmCh   chan struct{} `json:"-"`
}

const (
	workerPrefixWarmWindow = 4 * time.Second
	workerPrefixWarmTTL    = 4 * time.Minute
)

// acquirePrefixWarmSlot lets the very first dispatched worker in a cold or
// expired window start immediately at t=0 to warm the shared system+tools KV
// prefix, while concurrent siblings wait briefly until the leader receives its
// first response or the bounded warmup window elapses. Re-arms after 4m idle so
// 5m TTL caches get re-warmed cleanly. Zero-value safe.
func (t *Task) acquirePrefixWarmSlot(ctx context.Context) (isLeader bool) {
	if t == nil {
		return false
	}
	t.prefixMu.Lock()
	if t.prefixState == 2 && !t.prefixWarmedAt.IsZero() && time.Since(t.prefixWarmedAt) >= workerPrefixWarmTTL {
		t.prefixState = 0
	}
	switch t.prefixState {
	case 2:
		t.prefixMu.Unlock()
		return false
	case 0:
		t.prefixState = 1
		t.prefixWarmCh = make(chan struct{})
		t.prefixMu.Unlock()
		return true
	default:
		ch := t.prefixWarmCh
		t.prefixMu.Unlock()
		if ch == nil {
			return false
		}
		timer := time.NewTimer(workerPrefixWarmWindow)
		defer timer.Stop()
		select {
		case <-ch:
		case <-timer.C:
		case <-ctx.Done():
		}
		return false
	}
}

func (t *Task) markPrefixWarmed() {
	if t == nil {
		return
	}
	t.prefixMu.Lock()
	ch := t.prefixWarmCh
	t.prefixState = 2
	t.prefixWarmedAt = time.Now()
	t.prefixWarmCh = nil
	t.prefixMu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// taskLifecycleState is an internally consistent view of the mutable task
// lifecycle and inherited-scope context. Callers must use lifecycleSnapshot and
// updateLifecycle instead of reading or writing the corresponding Task fields
// directly after the task has been published by Manager.
type taskLifecycleState struct {
	Name                    string
	Remark                  string
	PinnedAt                int64
	Status                  string
	Paused                  bool
	PauseReason             string
	Queued                  bool
	QueuedAt                int64
	QueueMode               string
	CompletedAt             int64
	FirstRunAt              int64
	DeadlineAt              int64
	SourceTaskIDs           []int64
	CompanyIDs              []int64
	CategoryID              *int64
	CategoryName            string
	AssetScopePolicy        string
	LootExecEnabled         bool
	CredentialAttemptBudget int
	WorkerCount             int
	AppMode                 string
	AppPlatform             string
	AppPackageName          string
	AppSamplePaths          []string
	AppManifestJSON         json.RawMessage
	MobileDeviceID          string
	MobileProxyMode         string
	// ActiveRunSeconds 是已结算的实际运行秒数；RunSegmentStartedAt 是当前段起点
	// （0 = 当前没有在计时）。暂停与排队期间不计入。
	ActiveRunSeconds    int64
	RunSegmentStartedAt int64
}

func (t *Task) lifecycleSnapshot() taskLifecycleState {
	if t == nil {
		return taskLifecycleState{}
	}
	t.lifecycleMu.RLock()
	defer t.lifecycleMu.RUnlock()
	return t.lifecycleSnapshotLocked()
}

func (t *Task) lifecycleSnapshotLocked() taskLifecycleState {
	return taskLifecycleState{
		Name:                    t.Name,
		Remark:                  t.Remark,
		PinnedAt:                t.PinnedAt,
		Status:                  t.Status,
		Paused:                  t.Paused,
		PauseReason:             t.PauseReason,
		Queued:                  t.Queued,
		QueuedAt:                t.QueuedAt,
		QueueMode:               t.QueueMode,
		CompletedAt:             t.CompletedAt,
		ActiveRunSeconds:        t.ActiveRunSeconds,
		RunSegmentStartedAt:     ptrOrZero(t.RunSegmentStartedAt),
		FirstRunAt:              t.FirstRunAt,
		DeadlineAt:              t.DeadlineAt,
		SourceTaskIDs:           append([]int64(nil), t.SourceTaskIDs...),
		CompanyIDs:              append([]int64(nil), t.CompanyIDs...),
		CategoryID:              cloneInt64Ptr(t.CategoryID),
		CategoryName:            t.CategoryName,
		AssetScopePolicy:        t.AssetScopePolicy,
		LootExecEnabled:         t.LootExecEnabled,
		CredentialAttemptBudget: t.CredentialAttemptBudget,
		WorkerCount:             t.WorkerCount,
		AppMode:                 t.AppMode,
		AppPlatform:             t.AppPlatform,
		AppPackageName:          t.AppPackageName,
		AppSamplePaths:          append([]string(nil), t.AppSamplePaths...),
		AppManifestJSON:         append([]byte(nil), t.AppManifestJSON...),
		MobileDeviceID:          t.MobileDeviceID,
		MobileProxyMode:         t.MobileProxyMode,
	}
}

// setAssetScopePolicy 在 lifecycle 锁内更新策略字段（DTO 读取同一把锁）。
func (t *Task) setAssetScopePolicy(policy string) {
	if t == nil {
		return
	}
	t.lifecycleMu.Lock()
	t.AssetScopePolicy = policy
	t.lifecycleMu.Unlock()
}

func (t *Task) updateLifecycle(update func(*taskLifecycleState)) {
	if t == nil || update == nil {
		return
	}
	t.lifecycleMu.Lock()
	state := t.lifecycleSnapshotLocked()
	update(&state)
	t.Name = state.Name
	t.Remark = state.Remark
	t.PinnedAt = state.PinnedAt
	t.Status = state.Status
	t.Paused = state.Paused
	t.PauseReason = state.PauseReason
	t.Queued = state.Queued
	t.QueuedAt = state.QueuedAt
	t.QueueMode = state.QueueMode
	t.CompletedAt = state.CompletedAt
	t.FirstRunAt = state.FirstRunAt
	t.DeadlineAt = state.DeadlineAt
	t.SourceTaskIDs = append(t.SourceTaskIDs[:0], state.SourceTaskIDs...)
	t.CompanyIDs = append(t.CompanyIDs[:0], state.CompanyIDs...)
	t.CategoryID = cloneInt64Ptr(state.CategoryID)
	t.CategoryName = state.CategoryName
	t.LootExecEnabled = state.LootExecEnabled
	t.CredentialAttemptBudget = state.CredentialAttemptBudget
	t.WorkerCount = state.WorkerCount
	t.AppMode = state.AppMode
	t.AppPlatform = state.AppPlatform
	t.AppPackageName = state.AppPackageName
	t.AppSamplePaths = append([]string(nil), state.AppSamplePaths...)
	t.AppManifestJSON = append([]byte(nil), state.AppManifestJSON...)
	t.MobileDeviceID = state.MobileDeviceID
	t.MobileProxyMode = state.MobileProxyMode
	t.lifecycleMu.Unlock()
}

type taskLLMState struct {
	ProfileID      *int64
	ProfileIDs     []int64
	ActiveID       *int64
	ChainRevision  int64
	FailoverState  string
	FailoverReason string
}

func cloneInt64Ptr(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func (t *Task) llmStateSnapshot() taskLLMState {
	t.llmMu.RLock()
	defer t.llmMu.RUnlock()
	return taskLLMState{
		ProfileID:      cloneInt64Ptr(t.LLMProfileID),
		ProfileIDs:     append(make([]int64, 0, len(t.LLMProfileIDs)), t.LLMProfileIDs...),
		ActiveID:       cloneInt64Ptr(t.ActiveLLMProfileID),
		ChainRevision:  t.LLMChainRevision,
		FailoverState:  t.LLMFailoverState,
		FailoverReason: t.LLMFailoverReason,
	}
}

func (t *Task) setLLMState(profileID, activeID *int64, profileIDs []int64, revision int64, state, reason string) bool {
	t.llmMu.Lock()
	defer t.llmMu.Unlock()
	if revision < t.LLMChainRevision {
		return false
	}
	t.LLMProfileID = cloneInt64Ptr(profileID)
	t.ActiveLLMProfileID = cloneInt64Ptr(activeID)
	t.LLMProfileIDs = append(t.LLMProfileIDs[:0], profileIDs...)
	t.LLMChainRevision = revision
	t.LLMFailoverState = state
	t.LLMFailoverReason = reason
	return true
}

// DeleteTaskOptions controls cleanup of data stored outside the task's own
// exploration graph. All options default to false for backward compatibility.
type DeleteTaskOptions struct {
	DeleteAssets     bool `json:"delete_assets"`
	DeleteTraffic    bool `json:"delete_traffic"`
	DeleteFiles      bool `json:"delete_files"`
	DeleteFindings   bool `json:"delete_findings"`
	DeleteLLMRecords bool `json:"delete_llm_records"`
	DeleteAuditLogs  bool `json:"delete_audit_logs"`
}

// DeleteTaskResult makes destructive cleanup auditable to API callers.
type DeleteTaskResult struct {
	Deleted           string `json:"deleted"`
	AssetsDeleted     int64  `json:"assets_deleted"`
	AssetsDetached    int64  `json:"assets_detached"`
	TrafficDeleted    int64  `json:"traffic_deleted"`
	FilesDeleted      bool   `json:"files_deleted"`
	FindingsDeleted   int64  `json:"findings_deleted"`
	LLMRecordsDeleted int64  `json:"llm_records_deleted"`
	AuditLogsDeleted  int64  `json:"audit_logs_deleted"`
	CleanupWarning    string `json:"cleanup_warning,omitempty"`
}

// Manager owns the PostgreSQL data source (asset graph + every task's exploration
// graph + config) and the in-memory set of task handles.
type Manager struct {
	dir              string
	pg               *pgdb.DB
	assets           *pgdb.AssetStore
	traffic          *traffic.Traffic                 // process-wide recording proxy (may be nil)
	mobile           *mobile.Manager                  // Android/iOS ADB & Frida device controller
	mobileProxy      *traffic.MobileProxy             // optional authenticated LAN mobile proxy
	transparentProxy *traffic.MobileTransparentBridge // optional loopback SNI/HTTP bridge for iptables REDIRECT
	enrich           *enrich.Engine                   // engine-side asset auto-completion (DNS/HTTP)
	interceptor      *intercept.Interceptor           // user-configured tool-call interception rules
	execs            *ExecutionService                // P13 长任务执行台账（托管进程活过 agent run）
	// onEgressRestored 在出口从阻断恢复时被调用（由 Server 接线到 Engine），
	// 用来给正在等网络的任务留一条「可以继续了」的提示。nil = 不通知。
	onEgressRestored func(active string)

	companyMu sync.Mutex // serializes task/company-scope commits with live handle registration
	// taskStateMu preserves commit order between PostgreSQL lifecycle writes and
	// their in-memory mirrors. lifecycleMu makes snapshots race-free, but without
	// this outer write lock an older request could commit first and publish last.
	taskStateMu sync.Mutex
	mu          sync.RWMutex
	tasks       map[string]*Task
	active      string
	trafficOn   bool // 流量捕获开关（默认关；settings.traffic_capture）
	llmRecMode  string
	llmRecOn    bool // LLM 录制开关（默认关；settings.llm_record）
	// 联网搜索开关与来源（默认关；settings.web_search_*）。brave-free 需要 braveKey；tavily 需要 tavilyKey。
	// webSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关。
	webSearchOn      bool
	webSearchBackend string
	braveKey         string
	tavilyKey        string
	webSearchProxy   string
	searxngURL       string
	// globalProxy is the **configured** egress proxy (first pool entry; legacy
	// single value). Empty = user explicitly chose direct. Runtime egress goes
	// through the proxy pool (egressProxy / proxyPool below).
	globalProxy string
	// egressProxy is the proxy currently used for egress: the pool's active
	// candidate, or blockedProxyURL when every candidate is down. It is never an
	// empty string while candidates are configured — clearing it would mean a
	// direct connection and leak the real source IP.
	egressProxy        string
	proxyPool          *ProxyPool
	proxyFailMu        sync.Mutex
	lastProxyFailProbe time.Time
	// Clash 出口切换按任务隔离：每个候选 Selector 组是一口独立的出口 IP，
	// clashTaskGroups 固定「任务 → 组」，clashStates 按组保存切换节点/出口 IP/冷却。
	// 设置页只读默认组的缓存，不在 GET 时实时请求控制器。
	clashTaskGroups map[string]string
	clashStates     map[string]*clashEgressState

	// bgWG 登记 Manager 自己起的短命后台写入（LLM 健康状态落库等）。Close 在关池
	// 之前等它：这些写入此前是 fire-and-forget，关停时可能在池关闭之后才执行。
	bgWG sync.WaitGroup

	// closed 在 Close 时关闭。挂在 Manager 上的长生命周期循环（任务级 deadline
	// 协调器）据此判断「所有者已经没了」——它们拿到的 ctx 可能是 Server 级的，
	// 不会随单个任务停止而取消。
	closed     chan struct{}
	closedOnce sync.Once

	workerCountMu    sync.Mutex
	workersCache     cachedWorkerInt
	workerCountCache map[string]cachedWorkerInt

	searxngOnce sync.Once
	searxngSvc  *searxngService
}

type cachedWorkerInt struct {
	val       int
	expiresAt time.Time
}

// Settings keys the UI toggles at runtime.
const (
	settingTrafficCapture      = "traffic_capture"
	settingAgentTrafficBinding = "agent_traffic_binding"
	settingLootExec            = "agent_loot_exec"         // loot_exec 总开关（默认关：凭据直接变动作，风险最高）
	settingOASTEnabled         = "oast_enabled"            // OAST 回调总开关（默认关）
	settingOASTToken           = "oast_token"              // requestrepo 会话 token（只写，GET 回 *_set）
	settingOASTDomain          = "oast_domain"             // OAST 服务域名（默认 requestrepo.com）
	settingOASTNucleiServer    = "oast_nuclei_server"      // nuclei 使用的 interactsh 公共服务器（默认 oast.fun）
	settingOpsecNoise          = "opsec_noise_level"       // 噪声档位：quiet 时给 planner/worker 追加潜行纪律
	settingEvidenceVerify      = "finding_evidence_verify" // 证据闸档位：off/warn/block
	settingAutoRetest          = "agent_auto_retest"
	settingTokenBudget         = "task_token_budget"
	settingTokenBudgetPause    = "task_token_budget_pause" // 预算耗尽时是否暂停；默认 false=仅告警
	settingPlannerBoundedView  = "planner_bounded_view"
	// 自动打法指纹验证全局开关（默认开）：关闭后不再自动播种/派发验证意图，
	// 手动 lookup_playbooks 与反馈回报不受影响。
	settingPlaybookAutoValidation = "playbook_auto_validation_enabled"
	// 压缩摘要独立模型（0/空 = 跟随任务链/角色绑定）。只在任务 run 的压缩摘要调用上生效。
	settingCompactorLLMProfile = "compactor_llm_profile_id"
	// 异步快模型观察者 Projector（复用 compactor_llm_profile_id，默认关；0-Token 确定性 Observer 常开）。
	settingObserverProjectorLLM = "observer_projector_llm_enabled"
	// 漏洞复测三要素独立证伪门禁（warn=默认告警放行并标记 partial_warn；block=缺项直接拦截）。
	settingRetestTriadGateMode = "retest_triad_gate_mode"
	// 敌对目标反制陷阱自动冻结开关（默认关：仅实时向兄弟 Worker 广播告警并落黑板；开启后触发即暂停任务）。
	settingHostileTargetAutoFreeze = "hostile_target_auto_freeze"
	settingStagnationAutoConclude  = "stagnation_auto_conclude"
	// Planner 持续偏航 / 长期零产出自动清空旧热上下文开关（默认开；关闭后仅保留手动清空入口）。
	settingPlannerAutoContextReset = "planner_auto_context_reset"
	// 新 high/critical finding 后给 planner 的「评估下一跳」提醒（非强制意图）。
	settingAttackChainContinuation = "attack_chain_continuation"
	// 空报告巡检：对已确认但仍无详细报告的 finding 触发 reporter 补写（默认关）。
	settingEmptyReportPatrol = "empty_report_patrol"
	// 凭据明文保真：节点接口/战果台账直接带 secret（默认开）。关闭后只给指纹，
	// 明文走受控 reveal 入口并留痕。
	settingCredentialPlaintext = "credential_plaintext_fidelity"
	settingWebSearchOn         = "web_search_enabled"
	settingWebSearchBackend    = "web_search_backend"
	settingBraveKey            = "brave_search_api_key"
	settingTavilyKey           = "tavily_search_api_key"
	settingWebSearchProxy      = "web_search_proxy"
	settingSearxngURL          = "web_search_searxng_url"
	// settingGlobalProxy is the legacy single global egress proxy (first pool
	// entry). settingGlobalProxyPool is the real config: newline-separated list.
	// Distinct from web_search_proxy (search backend only) and per-profile LLM proxy.
	settingGlobalProxy         = "global_proxy"
	settingGlobalProxyPool     = "global_proxy_pool"
	settingProxyHealthURL      = "proxy_health_url"
	settingProxyHealthTimeout  = "proxy_health_timeout_seconds"
	settingProxyHealthInterval = "proxy_health_interval_seconds"
	settingProxyFailThreshold  = "proxy_fail_threshold"
	settingProxySwitchCooldown = "proxy_switch_cooldown_seconds"
	settingProxyStrategy       = "proxy_strategy"
	settingProxyEgressIPURL    = "proxy_egress_ip_url"
	settingWorkers             = "workers"
	settingLLMRecord           = "llm_record"
	// settingCompactionPrompt（P14）是领域化压缩模板（7 段）。空 = 用内置模板。
	// 刻意放 settings 而不是 agent_prompts：它不是某个 agent 的提示词，没有对应
	// agent 行；塞进 agent_prompts 需要在 Agent 管理里凭空多出一个假 agent。
	settingCompactionPrompt = "compaction_prompt"
	// settingArtifactLanguage（P41）是**面向目标的产物语言**（zh 默认不约束 / en 一律 ASCII 英文）。
	// 与界面语言无关：界面是操作者看的，产物是目标能看到的——耦合起来会出一个隐蔽的错
	// （切个界面顺手改了出站内容）。agent 侧每 run 现读（agent.ArtifactLanguage），改完即时生效。
	settingArtifactLanguage = "artifact_language"
	// settingCORSAllowedOrigins（P42）是允许跨源访问 API 的来源白名单（逗号分隔）。
	// 空 = 不发 CORS 头（同源前端不需要它）；填 "*" 才是真的全开放——得自己写出来。
	settingCORSAllowedOrigins = "cors_allowed_origins"
	// settingSiteName（P42）是界面显示名（空 = 内置 "BLADE"）。给在意隐身的人一个改名的口子：
	// 名字本身是低成本指纹。**注意它只改运行时显示的标题**——静态 HTML 里的 <title> 是构建期
	// 常量（web/src/config/app-config.ts），要连爬虫看到的也改掉得改那里重新构建（README 有写）。
	settingSiteName = "site_name"
	// settingChatAutoTitle 是新会话的自动标题开关（默认关）。开启后首条消息落地时
	// 异步生成一个短标题；只在标题仍是默认值时写入，用户改过名就不动。
	settingChatAutoTitle = "chat_auto_title"
	// LLM 轮询(故障转移)。默认关闭——开启后走「全局激活配置」的 agent 在当前配置
	// 不可用(余额不足/key 失效/限流/服务异常)时自动切到下一个配置。
	// settingLLMPoolBindFallback 仅在轮询开启时有意义:默认关闭,即 agent/任务显式
	// 绑定了某个配置就只用它、失败即失败;开启后绑定的配置失败也会回落到轮询链。
	settingLLMPoolOn           = "llm_pool_enabled"
	settingLLMPoolBindFallback = "llm_pool_bind_fallback"
	// 任务并发上限:开关 + 上限数。默认关闭;开启后默认上限 5(见 defaultConcurrencyLimit)。
	settingConcurrencyOn    = "task_concurrency_enabled"
	settingConcurrencyLimit = "task_concurrency_limit"
	// 实验功能:noa 模型驱动上下文压缩(norma v0.4.0)。默认关闭——开启后平台接入的四类
	// agent(planner/worker/主 agent/对话)由 noa 接管上下文压缩,取代内置 compaction。
	// 每 run 读一次,切换只影响之后启动的 run。
	settingNoaCompaction = "noa_compaction"
	// P24 长任务执行的资源限额（ulimit 前导；0 = 该轴不限）。默认只开 CPU 一个上限
	// （1800s 兜住跑飞的扫描），内存/进程数默认不限——它们更容易误伤正常工具。
	// settingLogLevel 是日志页/DB 持久化/SSE 的最低级别（debug|info|warn|error）。
	// 默认 info；低于阈值的行仍写 stderr，但不进环形缓冲、DB 与 SSE。
	settingLogLevel       = "log_level"
	settingExecCPUSeconds = "exec_cpu_seconds"
	settingExecMemoryMB   = "exec_memory_mb"
	settingExecMaxProcs   = "exec_max_procs"
	// settingExecMaxActive 是本任务**同时**可有多少条后台执行的上限（0 = 不限）。与上面三条
	// 互补：那三条限的是「每一条执行能吃多少」（ulimit 前导），这条限的是「同时有几条」——
	// 单条被 CPU 限额兜住，但 agent 若起了一百条，机器照样被打满。
	settingExecMaxActive = "exec_max_active"
	// settingExecMaxAge 是**单条**托管执行的最大存活分钟数（默认 120，0 = 不限）。
	// 没有它，一条忘了设 timeout 的僵尸扫描会一直挂到进程被杀，而收尾门只认"还有执行
	// 在跑"——意图就被钉在那里，看门狗要 24 小时才放弃。
	settingExecMaxAge = "exec_max_age_minutes"
	// P24 外部 MCP 的并发上限与熔断（每 server；0 = 不限/用默认）。
	settingMCPMaxConcurrent   = "mcp_max_concurrent_per_server"
	settingMCPBreakerFails    = "mcp_breaker_threshold"
	settingMCPBreakerCooldown = "mcp_breaker_cooldown_sec"
	// P21 情报/测绘（先接 FOFA）。key 只存不回显（设置页只给 fofa_key_set 布尔）；
	// base_url 便于企业版/自建端点，也是验收把请求指到假服务的入口；
	// proxy 是独立出口（空 = 跟随全局代理）；daily_quota 是平台侧每日调用闸门。
	settingIntelKey     = "fofa_key"
	settingIntelEmail   = "fofa_email"
	settingIntelBaseURL = "fofa_base_url"
	settingIntelProxy   = "fofa_proxy"
	// settingIntelAccounts 是多个 FOFA 账号（不同 key / 端点 / 邮箱 / 代理）的 JSON 列表；
	// 存在且非空时优先于单账号 legacy 字段（fofa_key/...）。每个账号形如
	// {id,name,key,email,base_url,proxy,enabled}；key 只存服务端、GET 设置不回显。
	settingIntelAccounts   = "fofa_accounts"
	settingQuakeKey        = "quake_key"
	settingQuakeBaseURL    = "quake_base_url"
	settingQuakeProxy      = "quake_proxy"
	settingHunterKey       = "hunter_key"
	settingHunterBaseURL   = "hunter_base_url"
	settingHunterProxy     = "hunter_proxy"
	settingShodanKey       = "shodan_key"
	settingShodanBaseURL   = "shodan_base_url"
	settingShodanProxy     = "shodan_proxy"
	settingCrtshBaseURL    = "crtsh_base_url"
	settingCrtshProxy      = "crtsh_proxy"
	settingIntelDailyQuota = "intel_daily_quota"
	// defaultIntelDailyQuota 是没设 quota 时的平台侧每日上限（0 = 不限，设了才生效）。
	defaultIntelDailyQuota = 200
	// P28 存储清理：每个分类一个保留天数设置（0/未设 = **不清理**，默认不动任何东西——
	// 这是能在生产上放心装上的前提）；lastClean 记最后一次执行的摘要，页面上可见。
	settingStorageRetentionTasks      = "storage_retention_tasks_days"
	settingStorageRetentionSessions   = "storage_retention_sessions_days"
	settingStorageRetentionDrafts     = "storage_retention_drafts_days"
	settingStorageRetentionTranscript = "storage_retention_transcripts_days"
	settingStorageRetentionNoa        = "storage_retention_noa_days"
	settingStorageRetentionBinary     = "storage_retention_binary_days"
	// 数据库侧的数据保留，同一套契约（0/未设 = 不清理）。前三个是 always-on 写的表，
	// 也是无限增长的主力；llm_records 默认不写（llm_record 开关），所以放在后面。
	// llm_records 是两级回收：先按 bodies 的天数只清四个大 TEXT 载荷（保留元数据行），
	// 更早的再由 records 的天数整行删。
	settingRetentionLLMUsage       = "storage_retention_llm_usage_days"
	settingRetentionActivity       = "storage_retention_activity_days"
	settingRetentionServerLogs     = "storage_retention_server_logs_days"
	settingRetentionLLMRecords     = "storage_retention_llm_records_days"
	settingRetentionLLMRecordBodys = "storage_retention_llm_record_bodies_days"
	// 长任务台账与凭据尝试：两者都随使用线性增长且此前没有回收路径。
	settingRetentionToolExecutions     = "storage_retention_tool_executions_days"
	settingRetentionCredentialAttempts = "storage_retention_credential_attempts_days"
	settingRetentionNotifyEvents       = "storage_retention_notify_events_days"
	settingRetentionConvActivity       = "storage_retention_conversation_activity_days"
	settingRetentionInterceptPending   = "storage_retention_intercept_pending_days"
	settingRetentionAuditEvents        = "storage_retention_audit_events_days"
	settingRetentionBlackboardEvents   = "storage_retention_blackboard_events_days"
	settingRetentionContentArtifacts   = "storage_retention_content_artifacts_days"
	settingRetentionBlackboardOps      = "storage_retention_blackboard_operations_days"
	settingRetentionTaskTimeouts       = "storage_retention_task_timeout_events_days"
	settingRetentionAggregateRequests  = "storage_retention_aggregate_requests_days"
	settingRetentionSideQuestions      = "storage_retention_side_question_sessions_days"
	// 流量归档的保留天数。它不在数据库里而在流量记录器自己的 SQLite + blob 目录里，
	// 删除必须走 traffic 包的 API（见 traffic.DeleteOlderThan）。
	settingRetentionTraffic = "storage_retention_traffic_days"
	settingStorageLastClean = "storage_last_clean"
	// 自更新的 GitHub token（私有发布源需要）。只存不回显：设置页只给 update_token_set 布尔。
	settingUpdateToken = "update_github_token"
	// P24 默认值：CPU 30 分钟上限；内存/进程数不限（0）。
	defaultExecCPUSeconds = 1800
	defaultExecMemoryMB   = 0
	defaultExecMaxProcs   = 0
	// 同时执行数默认 8：3 个 worker 各自在跑的之外还容得下一些跨意图累积的长扫描，
	// 又不至于让一条跑飞的循环把机器塞满。0 = 不限。
	defaultExecMaxActive = 8
	// 外部 MCP：每 server 最多 2 个并发调用；连续 5 次失败开熔断 60s。
	defaultMCPMaxConcurrent   = 2
	defaultMCPBreakerFails    = 5
	defaultMCPBreakerCooldown = 60
	// defaultWebSearchBackend is used when web search is on but no backend was picked.
	defaultWebSearchBackend = "ddgs"
	// deepSeekWebSearchBackend borrows the active LLM profile instead of its own
	// key, so it only works on an anthropic-format profile pointed at DeepSeek.
	deepSeekWebSearchBackend = "deepseek"
	// opencode / commandcode：借用具名 LLM 配置（名字就叫这两个）的端点与 key，
	// 与 deepseek 那条同一机制，区别只是"按名字取"而不是"取激活的"。
	// 模型**固定** searchBackendModel：这两个中转站上服务端 web_search 用 flash 档。
	opencodeWebSearchBackend    = "opencode"
	commandCodeWebSearchBackend = "commandcode"
	searxngWebSearchBackend     = "searxng"
	// 实测（2026-10-15，对 opencode /zen/go/v1 + x-opencode-session）：
	//   deepseek-v4-flash   → stop_reason=end_turn，返回 server_tool_use{name:"web_search"} ✓ 真搜
	//   deepseek-v4.1-flash → 只有 thinking、一个工具调用都没有（该中转上不执行服务端工具）
	// 所以固定用 v4-flash。要换模型先按上面那条实测复验，别只看模型名像不像。
	searchBackendModel = "deepseek-v4-flash"
	// defaultWorkers is the concurrent work-agent count when the setting is unset.
	defaultWorkers = 3
	// defaultConcurrencyLimit is the simultaneous-running-task cap when the feature
	// is enabled but no explicit limit was saved.
	defaultConcurrencyLimit = 5
)

// ConcurrencyLimit returns whether the simultaneous-running-task cap is enabled and
// its limit (default 5 when enabled but unset). limit is always >=1 when enabled.
func (m *Manager) ConcurrencyLimit() (enabled bool, limit int) {
	on, _, _ := m.pg.GetSetting(settingConcurrencyOn)
	if strings.TrimSpace(on) != "true" {
		return false, 0
	}
	limit = defaultConcurrencyLimit
	if v, ok, _ := m.pg.GetSetting(settingConcurrencyLimit); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 1 {
			limit = n
		}
	}
	return true, limit
}

// SetConcurrency persists the running-task concurrency cap. limit<1 is clamped to 1.
func (m *Manager) SetConcurrency(enabled bool, limit int) error {
	if limit < 1 {
		limit = defaultConcurrencyLimit
	}
	if err := m.pg.SetSetting(settingConcurrencyLimit, strconv.Itoa(limit)); err != nil {
		return err
	}
	return m.pg.SetSetting(settingConcurrencyOn, strconv.FormatBool(enabled))
}

// TaskWorkerSlots returns the task's persisted worker-slot count (first Run
// snapshot), falling back to the global workers setting for tasks that have not
// started yet.
func (m *Manager) TaskWorkerSlots(taskID string) int {
	if m.pg != nil {
		if n, err := m.pg.TaskWorkerSlots(taskID); err == nil && n > 0 {
			return n
		}
	}
	return m.Workers()
}

// EnsureTaskWorkerSlots persists the first-run slot count and returns the value
// actually stored. DB errors fall back to the requested count so a transient
// outage does not prevent the task from running.
func (m *Manager) EnsureTaskWorkerSlots(taskID string, fallback int) int {
	if m.pg != nil {
		if n, err := m.pg.EnsureTaskWorkerSlots(taskID, fallback); err == nil && n > 0 {
			return n
		}
	}
	if fallback <= 0 {
		return defaultWorkers
	}
	return fallback
}

// TaskWorkerCount 返回任务的并发覆盖值（0 = 未设置/跟随全局）。
func (m *Manager) TaskWorkerCount(taskID string) int {
	if m == nil || m.pg == nil {
		return 0
	}
	now := time.Now()
	m.workerCountMu.Lock()
	if m.workerCountCache != nil {
		if entry, ok := m.workerCountCache[taskID]; ok && now.Before(entry.expiresAt) {
			m.workerCountMu.Unlock()
			return entry.val
		}
	}
	m.workerCountMu.Unlock()
	n, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	var count int
	if err := m.pg.QueryRow(`SELECT COALESCE(worker_count,0) FROM tasks WHERE id=$1`, n).Scan(&count); err != nil {
		return 0
	}
	if count < 0 || count > pgdb.MaxTaskWorkerCount {
		count = 0
	}
	m.workerCountMu.Lock()
	if m.workerCountCache == nil {
		m.workerCountCache = make(map[string]cachedWorkerInt)
	}
	m.workerCountCache[taskID] = cachedWorkerInt{val: count, expiresAt: now.Add(workerCountCacheTTL)}
	m.workerCountMu.Unlock()
	return count
}

// InvalidateTaskWorkerCount clears cached per-task concurrency limit after task updates/removal.
func (m *Manager) InvalidateTaskWorkerCount(taskID string) {
	if m == nil {
		return
	}
	m.workerCountMu.Lock()
	delete(m.workerCountCache, taskID)
	m.workerCountMu.Unlock()
}

// Workers returns the configured fixed worker-slot count (default 3). Snapshot
// into task_worker_slots at engine.Run; changing it only affects tasks started
// afterwards.
func (m *Manager) Workers() int {
	if m == nil || m.pg == nil {
		return defaultWorkers
	}
	now := time.Now()
	m.workerCountMu.Lock()
	if !m.workersCache.expiresAt.IsZero() && now.Before(m.workersCache.expiresAt) {
		val := m.workersCache.val
		m.workerCountMu.Unlock()
		return val
	}
	m.workerCountMu.Unlock()
	v, ok, err := m.pg.GetSetting(settingWorkers)
	val := defaultWorkers
	if err == nil && ok {
		if n, convErr := strconv.Atoi(strings.TrimSpace(v)); convErr == nil && n > 0 {
			val = n
		}
	}
	m.workerCountMu.Lock()
	m.workersCache = cachedWorkerInt{val: val, expiresAt: now.Add(workerCountCacheTTL)}
	m.workerCountMu.Unlock()
	return val
}

// SetWorkers persists the concurrent work-agent count. Values <=0 are rejected.
func (m *Manager) SetWorkers(n int) error {
	if n <= 0 {
		return fmt.Errorf("workers 必须 >0")
	}
	if err := m.pg.SetSetting(settingWorkers, strconv.Itoa(n)); err != nil {
		return err
	}
	m.setWorkersCache(n)
	return nil
}

// setWorkersCache refreshes the short-lived global workers cache after the
// setting has already been committed to PostgreSQL (e.g. via batched putSettings).
func (m *Manager) setWorkersCache(n int) {
	if m == nil || n <= 0 {
		return
	}
	m.workerCountMu.Lock()
	m.workersCache = cachedWorkerInt{val: n, expiresAt: time.Now().Add(workerCountCacheTTL)}
	m.workerCountMu.Unlock()
}

// Enrich returns the asset auto-completion engine (may be nil if init failed).
func (m *Manager) Enrich() *enrich.Engine { return m.enrich }

// NewManager connects to PostgreSQL and, if proxyAddr is non-empty, starts the
// traffic-recording proxy. PostgreSQL is required (it is the single data source).
func NewManager(dir, proxyAddr string) (*Manager, error) {
	// Resolve the data dir to an ABSOLUTE path up front. Every data path derives
	// from it — notably the MITM CA cert, whose path is injected into worker shells
	// (SSL_CERT_FILE/CURL_CA_BUNDLE) and read by WebFetch. A relative path (the
	// default is "./data" under `go run`) only resolves when the current working
	// directory happens to match, so curl/WebFetch in a different CWD fail to load
	// the CA → TLS to the proxy breaks (curl 000 / EOF). Absolute makes it CWD-proof.
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dsn, source, err := pgdb.DSN()
	if err != nil {
		return nil, err
	}
	log.Printf("[pg] 数据库配置来源: %s", source)
	pg, err := pgdb.OpenRuntime(dsn)
	if err != nil {
		return nil, err
	}
	// 实例独占：引擎/调度器/启动恢复都假设独占，第二个实例会把第一个正在跑的意图
	// 抢回来、在固定端口上抢不到流量代理。与其让它静默互相拆台，不如在这里失败。
	if err := pg.AcquireInstanceLock(context.Background()); err != nil {
		pg.Close()
		if errors.Is(err, pgdb.ErrInstanceLocked) {
			return nil, fmt.Errorf("%w：请先停掉另一个实例；确需同时运行（只读排障/数据比对）"+
				"可设置 BLADE_ALLOW_MULTI_INSTANCE=1，并自行承担两个实例互相拆台的风险", err)
		}
		return nil, err
	}
	if err := pg.RecoverFindingRetests(); err != nil {
		pg.Close()
		return nil, fmt.Errorf("recover finding retests: %w", err)
	}
	if err := pg.RecoverFindingSrcReports(); err != nil {
		pg.Close()
		return nil, fmt.Errorf("recover finding src reports: %w", err)
	}
	if err := pg.EnsureLLMRecordsTable(); err != nil {
		log.Printf("[llmrec] create table: %v", err)
	}
	if err := pg.EnsureLLMUsageTable(); err != nil {
		log.Printf("[llmusage] create table: %v", err)
	}
	mobMgr := mobile.NewManager("")
	mobMgr.SetFridaDir(filepath.Join(dir, "mobile", "frida"))
	m := &Manager{dir: dir, pg: pg, assets: pg.Assets(), mobile: mobMgr, tasks: map[string]*Task{}, interceptor: intercept.New(pg), closed: make(chan struct{})}
	// P13：执行服务在建 Manager 时就位（不启后台协程——巡检由 RestoreTaskRuntimes 拉起，
	// 与"构造器不做后台工作"的既有纪律一致）。
	m.execs = NewExecutionService(pg, dir)
	// 托管执行与 agent Bash 同环境（记录代理 + CA 信任），按次求值以跟随开关变化。
	m.execs.SetEnvResolver(func() []string {
		addr, ca := m.ProxySnapshot()
		return agent.ProxyEnv(addr, ca)
	})
	// 执行落终态就叫醒任务：planner 自己起的执行（run_execution 也在它的工具面里）
	// 此前无人观察，扫完只能等下一次事件/心跳——最长十分钟，期间很可能重复派活。
	m.execs.SetOnDone(func(row *pgdb.ToolExecution) {
		if row == nil {
			return
		}
		// 结构化执行结束后回填凭据尝试结果（只表示命令退出码，不代表已验证）。
		if _, err := pg.SettleExecutionAttempt(row); err != nil {
			log.Printf("[exec] %d 凭据尝试结果回填失败: %v", row.ID, err)
		}
		if t, ok := m.Task(row.TaskID); ok && t != nil {
			if row.ExecutionGeneration > 0 {
				n, err := t.Store.GetNode(row.IntentID)
				if err != nil || n == nil || n.State != "running" || n.ExecutionGeneration != row.ExecutionGeneration || n.LogicalSessionID != row.LogicalSessionID || n.Owner != row.ExecutionOwner {
					return
				}
			}
			t.Notify()
		}
	})
	if proxyAddr != "" {
		tr, err := traffic.Open(filepath.Join(dir, "traffic"), proxyAddr)
		if err != nil {
			log.Printf("[traffic] disabled: %v", err)
		} else {
			err = tr.RecoverHostDeleteStages(func(_ int64, taskID int64) (bool, error) {
				if taskID <= 0 {
					return false, errors.New("归档流量暂存日志缺少任务 ID")
				}
				task, taskErr := pg.GetTask(taskID)
				if taskErr != nil {
					return false, taskErr
				}
				// Archived/permanently deleted tasks are hidden from GetTask. A
				// restored task is visible and needs the staged traffic put back.
				return task == nil, nil
			})
			if err != nil {
				_ = tr.Close()
				_ = pg.Close()
				return nil, fmt.Errorf("recover traffic delete staging: %w", err)
			}
		}
		if tr != nil {
			tr.SetUpstreamErrorHook(m.ObserveProxyFailure)
			m.mu.Lock()
			m.traffic = tr
			m.mu.Unlock()
			m.wireMobileCaptureHook()
			goSafe("manager/traffic-proxy", nil, func() {
				log.Printf("[traffic] recording proxy on %s (set HTTP_PROXY=%s + trust _ca CA)", proxyAddr, tr.ProxyAddr())
				if err := tr.Start(); err != nil {
					log.Printf("[traffic] proxy stopped: %v", err)
				}
			})
		}
	}
	// Asset auto-completion engine (§5): HTTP probes routed through the recording
	// proxy (via m.ProxyAddr, which honors the traffic-capture toggle).
	m.trafficOn = pg.GetBool(settingTrafficCapture, false)
	// LLM 录制开关（默认关）。录制器每次调用时读取此标志。
	m.llmRecOn = pg.GetBool(settingLLMRecord, false)
	if mode, _, _ := pg.GetSetting("llm_record_mode"); mode == "errors" || mode == "off" || mode == "full" {
		m.llmRecMode = mode
		m.llmRecOn = mode != "off"
	}
	// Load persisted web-search config (default: off, ddgs).
	m.webSearchOn = pg.GetBool(settingWebSearchOn, false)
	if v, ok, _ := pg.GetSetting(settingWebSearchBackend); ok && v != "" {
		m.webSearchBackend = v
	} else {
		m.webSearchBackend = defaultWebSearchBackend
	}
	if v, ok, _ := pg.GetSetting(settingBraveKey); ok {
		m.braveKey = v
	}
	if v, ok, _ := pg.GetSetting(settingTavilyKey); ok {
		m.tavilyKey = v
	}
	if v, ok, _ := pg.GetSetting(settingWebSearchProxy); ok {
		m.webSearchProxy = v
	}
	if v, ok, _ := pg.GetSetting(settingSearxngURL); ok {
		m.searxngURL = strings.TrimSpace(v)
	}
	// Global egress proxy (default: direct). When capture is on, feed it to the
	// MITM as its upstream so recorded traffic exits through it; when capture is
	// off, ProxyAddr hands it to agents directly (bash env / WebFetch).
	if v, ok, _ := pg.GetSetting(settingGlobalProxy); ok {
		m.globalProxy = strings.TrimSpace(v)
	}
	// Fail-closed until the pool finishes its first probe: if anything is
	// configured, egress starts blocked rather than direct.
	if m.globalProxy != "" {
		m.egressProxy = blockedProxyURL
	}
	m.enrich = enrich.New(m.assets, m.ProxyAddr, 4)
	agent.OASTProxyFunc = m.EgressProxy
	if m.interceptor != nil {
		m.interceptor.SetOASTHostChecker(agent.OASTAllowedCallbackHost)
	}
	// Reconcile the seeded browser MCP with the persisted capture state, so a
	// restart with capture already on keeps Playwright routed through the proxy.
	m.syncBrowserMCPProxy()
	// Proxy pool: probes candidates and applies the active egress (blocked until
	// the first healthy candidate is found). Must run after traffic is open.
	m.startProxyPool()
	return m, nil
}

// Executions returns the long-task execution service (P13). Nil when a Manager was
// built as a bare literal (tests); every caller must tolerate nil.
func (m *Manager) Executions() *ExecutionService { return m.execs }

// CancelTaskExecutions cancels every in-flight execution of a task (任务停止/删除时调用)
// and returns how many were asked to stop.
func (m *Manager) CancelTaskExecutions(taskID, reason string) int {
	if m == nil || m.execs == nil {
		return 0
	}
	return m.execs.CancelAll(taskID, reason)
}

// TrafficEnabled reports whether traffic capture is on (default off). When off,
// no proxy/traffic tools/prompt are injected into agents (nothing is recorded).
func (m *Manager) TrafficEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.trafficOn
}

// SetTrafficEnabled persists and applies the traffic-capture toggle. Callers must
// rebuild the agents (applyLLM) afterwards so the new proxy/tools/prompt take hold.
func (m *Manager) SetTrafficEnabled(on bool) error {
	if err := m.pg.SetBool(settingTrafficCapture, on); err != nil {
		return err
	}
	m.mu.Lock()
	m.trafficOn = on
	m.mu.Unlock()
	// Inject (on) or strip (off) the recording proxy + CA on the browser MCP so
	// Playwright routes through the MITM. Must run after the flag flip above, since
	// ProxyAddr/ProxyCACert honor it. putSettings rebuilds agents next (applyLLM),
	// which re-spawns the MCP with the new args/env.
	m.syncBrowserMCPProxy()
	return nil
}

// LLMRecordEnabled reports whether LLM request/response recording is on
// (默认关；settings.llm_record). The recorder consults this per call, so the
// toggle takes effect immediately without rebuilding agents.
func (m *Manager) LLMRecordEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.llmRecOn
}

func (m *Manager) LLMRecordMode() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.llmRecMode != "" {
		return m.llmRecMode
	}
	if m.llmRecOn {
		return "full"
	}
	return "off"
}

// SetLLMRecordEnabled persists and applies the LLM-record toggle. Effective at
// once — no applyLLM needed, since the recorder reads the flag on every call.
func (m *Manager) SetLLMRecordEnabled(on bool) error {
	mode := m.LLMRecordMode()
	if !on {
		mode = "off"
	} else if mode == "off" {
		mode = "full"
	}
	if err := m.pg.SetSettings(map[string]string{settingLLMRecord: strconv.FormatBool(on), "llm_record_mode": mode}); err != nil {
		return err
	}
	m.mu.Lock()
	m.llmRecMode = mode
	m.llmRecOn = on
	m.mu.Unlock()
	return nil
}

// NoaCompactionEnabled reports whether the experimental noa context-compression
// mechanism is on (默认关；settings.noa_compaction). Read per agent run via the
// injected resolver, so a toggle takes effect on the next run without rebuild.
func (m *Manager) NoaCompactionEnabled() bool {
	return m.pg.GetBool(settingNoaCompaction, false)
}

// SetNoaCompaction persists the noa toggle. Effective on the next agent run —
// the resolver reads it per run, so no rebuild is needed.
func (m *Manager) SetNoaCompaction(on bool) error {
	return m.pg.SetBool(settingNoaCompaction, on)
}

// LLMPoolEnabled reports whether LLM failover ("轮询") is on (默认关；
// settings.llm_pool_enabled). Read when the provider chain is built (applyLLM),
// so a change requires a rebuild — putSettings does that.
func (m *Manager) LLMPoolEnabled() bool {
	if m.pg == nil {
		return false
	}
	return m.pg.GetBool(settingLLMPoolOn, false)
}

// SetLLMPoolEnabled persists the failover toggle. Callers rebuild agents
// (applyLLM) afterwards so it takes effect.
func (m *Manager) SetLLMPoolEnabled(on bool) error { return m.pg.SetBool(settingLLMPoolOn, on) }

// LLMPoolBindFallback reports whether an agent/task that is BOUND to a specific
// profile still falls back to the chain when that profile fails (默认关：绑定即
// 独占，失败即失败). Only meaningful while LLMPoolEnabled.
func (m *Manager) LLMPoolBindFallback() bool {
	if m.pg == nil {
		return false
	}
	return m.pg.GetBool(settingLLMPoolBindFallback, false)
}

// SetLLMPoolBindFallback persists the bound-profile fallback toggle. Callers
// rebuild agents (applyLLM) afterwards.
func (m *Manager) SetLLMPoolBindFallback(on bool) error {
	return m.pg.SetBool(settingLLMPoolBindFallback, on)
}

// WebSearch returns the current web-search config: whether it is enabled, the
// backend ("ddgs" | "brave-html" | "brave-free" | "tavily" | "searxng" |
// "deepseek" | "opencode" | "commandcode"), the Brave/Tavily keys, and the
// dedicated search proxy.
func (m *Manager) WebSearch() (on bool, backend, braveKey, tavilyKey, proxy string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	backend = m.webSearchBackend
	if backend == "" {
		backend = defaultWebSearchBackend
	}
	return m.webSearchOn, backend, m.braveKey, m.tavilyKey, m.webSearchProxy
}

// SearxngURL returns the configured SearXNG base URL (empty if unset).
func (m *Manager) SearxngURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return strings.TrimSpace(m.searxngURL)
}

func normalizeSearxngURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	v = strings.TrimRight(v, "/")
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("SearXNG 实例地址必须是 http(s) 绝对地址，例如 http://127.0.0.1:8888")
	}
	return v, nil
}

// SetSearxngURL persists and applies the optional SearXNG instance base URL.
func (m *Manager) SetSearxngURL(raw string) error {
	v, err := normalizeSearxngURL(raw)
	if err != nil {
		return err
	}
	if m.pg != nil {
		if err := m.pg.SetSetting(settingSearxngURL, v); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.searxngURL = v
	m.mu.Unlock()
	agent.InvalidateWebSearchCache()
	return nil
}

func (m *Manager) webSearchProxyMode() string {
	_, _, _, _, proxy := m.WebSearch()
	return m.proxyModeForSearchProxy(proxy)
}

func (m *Manager) proxyModeForSearchProxy(proxy string) string {
	if strings.TrimSpace(proxy) != "" {
		return "custom"
	}
	ep := strings.TrimSpace(m.usableEgressProxy())
	if ep == "" {
		return "direct"
	}
	if ep == blockedProxyURL {
		return "proxy_blocked"
	}
	return "egress_pool"
}

// WebSearchOpts returns the config as the agent-package struct the server pushes
// into each agent. Disabled when off, or when a required key / URL is missing.
func (m *Manager) WebSearchOpts() agent.WebSearchOpts {
	on, backend, braveKey, tavilyKey, proxy := m.WebSearch()
	searxngURL := m.SearxngURL()
	if on && backend == "brave-free" && strings.TrimSpace(braveKey) == "" {
		on = false
	}
	if on && backend == "tavily" && strings.TrimSpace(tavilyKey) == "" {
		on = false
	}
	if on && backend == searxngWebSearchBackend && strings.TrimSpace(searxngURL) == "" {
		on = false
	}
	o := agent.WebSearchOpts{
		Enabled:    on,
		Backend:    backend,
		BraveKey:   braveKey,
		TavilyKey:  tavilyKey,
		Proxy:      strings.TrimSpace(proxy),
		SearxngURL: searxngURL,
	}
	r := m.searchBackendForSDK(backend)
	o.Backend, o.DeepSeekBaseURL, o.DeepSeekAPIKey, o.DeepSeekModel, o.DeepSeekFormat, o.Headers =
		r.Backend, r.BaseURL, r.APIKey, r.Model, r.Format, r.Headers
	o.CommandCodeBaseURL, o.CommandCodeAPIKey = r.CCBaseURL, r.CCAPIKey
	if r.SearxngURL != "" {
		o.SearxngURL = r.SearxngURL
	}
	o.DiagnosticError = r.DiagnosticError
	// 遵守 1.A 且不以静态值覆盖 o.Proxy（避免架空 ProxyFunc 热切换）：
	// 专用搜索代理留空时，ddgs/brave-html 主端及任意主源失败后的 brave-html/ddgs 兜底
	// 每次检索动态现取平台出口代理（代理池故障切换立刻生效）。
	if o.Proxy == "" {
		dynamicEgress := func() string {
			m.WaitProxyReady(proxyFirstProbeWait)
			return m.usableEgressProxy()
		}
		if o.Backend == defaultWebSearchBackend || o.Backend == "brave-html" {
			o.ProxyFunc = dynamicEgress
		}
		o.FallbackProxyFunc = dynamicEgress
	}
	if r.FallbackFrom != "" {
		if r.FallbackReason != "" {
			log.Printf("[websearch] %s 无法提供服务端搜索（%s），已回退 %s", r.FallbackFrom, r.FallbackReason, o.Backend)
		} else {
			log.Printf("[websearch] %s 端点不提供服务端搜索，已回退 DuckDuckGo", r.FallbackFrom)
		}
	}
	return o
}

type searchBackendResolution struct {
	Backend         string // 面向 SDK 的后端名
	BaseURL         string // 服务端搜索端点（deepseek 机制用）
	APIKey          string
	Model           string
	Format          string
	Headers         map[string]string
	SearxngURL      string
	CCBaseURL       string // commandcode 原生通道
	CCAPIKey        string
	FallbackFrom    string
	FallbackReason  string
	DiagnosticError string
}

func fallbackDDGS(from string) searchBackendResolution {
	return searchBackendResolution{Backend: defaultWebSearchBackend, FallbackFrom: from}
}

// isOpencodeGateway reports whether the endpoint is opencode's hosted model gateway.
// opencode Go exposes model inference only — it does not execute the Anthropic
// web_search server tool and has no native search route, so a search backend that
// points here must fall back to a real search source.
func isOpencodeGateway(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "opencode.ai" || strings.HasSuffix(host, ".opencode.ai")
}

// usableEgressProxy returns the active egress proxy (including blockedProxyURL when
// all candidates are down). Search must never dial direct just because the pool is down.
func (m *Manager) usableEgressProxy() string {
	p := strings.TrimSpace(m.EgressProxy())
	if p == "" {
		return ""
	}
	return p
}

func (m *Manager) searchBackendForSDK(backend string) searchBackendResolution {
	switch backend {
	case deepSeekWebSearchBackend:
		if m.pg == nil {
			res := fallbackDDGS(deepSeekWebSearchBackend)
			res.DiagnosticError = "未配置数据库，无法读取 DeepSeek LLM 配置"
			res.FallbackReason = res.DiagnosticError
			return res
		}
		base, key, model, format, profName, headers := m.deepSeekSearchProfile()
		if isOpencodeGateway(base) {
			res := fallbackDDGS(deepSeekWebSearchBackend)
			res.DiagnosticError = fmt.Sprintf("当前匹配的 LLM 配置 %q 指向 opencode 网关，不支持 DeepSeek 服务端 web_search", profName)
			res.FallbackReason = res.DiagnosticError
			return res
		}
		if strings.TrimSpace(base) == "" || strings.TrimSpace(key) == "" || strings.TrimSpace(model) == "" {
			res := fallbackDDGS(deepSeekWebSearchBackend)
			res.DiagnosticError = "未找到可用的 DeepSeek（或已激活）LLM 配置，缺少端点、API Key 或模型"
			res.FallbackReason = res.DiagnosticError
			return res
		}
		if format != "" && format != "anthropic" {
			res := fallbackDDGS(deepSeekWebSearchBackend)
			res.DiagnosticError = fmt.Sprintf("DeepSeek 服务端 web_search 仅支持 anthropic 协议与 /anthropic 端点；当前匹配配置 %q 使用的是 %s 协议，请新建或切换到 anthropic 协议的 DeepSeek 配置", profName, format)
			res.FallbackReason = res.DiagnosticError
			return res
		}
		return searchBackendResolution{Backend: deepSeekWebSearchBackend, BaseURL: base, APIKey: key, Model: model, Format: format, Headers: headers}
	case opencodeWebSearchBackend:
		if m.pg == nil {
			return fallbackDDGS(opencodeWebSearchBackend)
		}
		base, key, model, headers := m.namedProfileSearchCreds(backend)
		if base == "" || isOpencodeGateway(base) {
			return fallbackDDGS(opencodeWebSearchBackend)
		}
		return searchBackendResolution{Backend: deepSeekWebSearchBackend, BaseURL: base, APIKey: key, Model: model, Headers: headers}
	case commandCodeWebSearchBackend:
		if m.pg == nil {
			return fallbackDDGS(commandCodeWebSearchBackend)
		}
		p, err := m.profileForSearch(backend)
		if err != nil || p == nil || strings.TrimSpace(p.APIKey) == "" || strings.TrimSpace(p.BaseURL) == "" {
			return fallbackDDGS(commandCodeWebSearchBackend)
		}
		return searchBackendResolution{Backend: commandCodeWebSearchBackend,
			CCBaseURL: strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"), CCAPIKey: p.APIKey}
	case searxngWebSearchBackend:
		raw := m.SearxngURL()
		if raw == "" {
			res := fallbackDDGS(searxngWebSearchBackend)
			res.DiagnosticError = "未配置 SearXNG 实例地址（请填写 http(s)://...）"
			res.FallbackReason = res.DiagnosticError
			return res
		}
		return searchBackendResolution{Backend: searxngWebSearchBackend, SearxngURL: raw}
	default:
		return searchBackendResolution{Backend: backend}
	}
}

func (m *Manager) namedProfileSearchCreds(name string) (baseURL, apiKey, model string, headers map[string]string) {
	p, err := m.profileForSearch(name)
	if err != nil || p == nil {
		return "", "", "", nil
	}
	pickedModel := strings.TrimSpace(p.Model)
	if pickedModel == "" {
		pickedModel = searchBackendModel
	}
	return strings.TrimRight(strings.TrimSpace(p.BaseURL), "/"), p.APIKey, pickedModel, profileSearchHeaders(p, name)
}

func (m *Manager) profileForSearch(name string) (*pgdb.LLMProfile, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil
	}
	if p, err := m.pg.ProfileByName(name); err != nil || p != nil {
		return p, err
	}
	profiles, err := m.pg.ListProfiles()
	if err != nil {
		return nil, err
	}
	for _, p := range profiles {
		if strings.EqualFold(strings.TrimSpace(p.Name), name) {
			return m.pg.ProfileByID(p.ID)
		}
	}
	prefixes := []string{strings.ToLower(name) + "-", strings.ToLower(name) + "_"}
	var best *pgdb.LLMProfile
	for _, p := range profiles {
		lower := strings.ToLower(strings.TrimSpace(p.Name))
		match := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(lower, prefix) {
				match = true
				break
			}
		}
		if !match {
			continue
		}
		if best == nil || (p.IsDefault && !best.IsDefault) ||
			(p.IsDefault == best.IsDefault && p.Priority > best.Priority) ||
			(p.IsDefault == best.IsDefault && p.Priority == best.Priority && p.ID < best.ID) {
			best = p
		}
	}
	if best == nil {
		return nil, nil
	}
	return m.pg.ProfileByID(best.ID)
}

func profileSearchHeaders(p *pgdb.LLMProfile, label string) map[string]string {
	headers := make(map[string]string, len(p.CustomHeaders)+1)
	for k, v := range p.CustomHeaders {
		headers[k] = v
	}
	if k := strings.TrimSpace(p.SessionHeaderKey); k != "" {
		headers[k] = "sess-" + label
	}
	if len(headers) == 0 {
		return nil
	}
	return headers
}

func (m *Manager) deepSeekSearchProfile() (baseURL, apiKey, model, format, profName string, headers map[string]string) {
	p, err := m.profileForSearch("deepseek")
	if err != nil || p == nil {
		p, err = m.pg.ActiveProfile()
	}
	if err != nil || p == nil {
		return "", "", "", "", "", nil
	}
	return p.BaseURL, p.APIKey, p.Model, strings.ToLower(strings.TrimSpace(p.Format)), strings.TrimSpace(p.Name), profileSearchHeaders(p, strings.TrimSpace(p.Name))
}

func (m *Manager) deepSeekSearchCreds() (baseURL, apiKey, model string, headers map[string]string) {
	baseURL, apiKey, model, _, _, headers = m.deepSeekSearchProfile()
	return baseURL, apiKey, model, headers
}

// SetWebSearch persists and applies the web-search settings. braveKey, tavilyKey, and
// proxy are each left untouched when nil (so toggling the switch doesn't wipe a saved
// key/proxy; pass a pointer to "" to clear). Callers should invalidate chatAgents if not rebuilding.
func (m *Manager) SetWebSearch(on bool, backend string, braveKey, tavilyKey, proxy *string) error {
	backend = strings.TrimSpace(backend)
	if backend == "" {
		backend = defaultWebSearchBackend
	}
	if m.pg != nil {
		if err := m.pg.SetBool(settingWebSearchOn, on); err != nil {
			return err
		}
		if err := m.pg.SetSetting(settingWebSearchBackend, backend); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.webSearchOn = on
	m.webSearchBackend = backend
	m.mu.Unlock()
	if braveKey != nil {
		if m.pg != nil {
			if err := m.pg.SetSetting(settingBraveKey, *braveKey); err != nil {
				return err
			}
		}
		m.mu.Lock()
		m.braveKey = *braveKey
		m.mu.Unlock()
	}
	if tavilyKey != nil {
		if m.pg != nil {
			if err := m.pg.SetSetting(settingTavilyKey, *tavilyKey); err != nil {
				return err
			}
		}
		m.mu.Lock()
		m.tavilyKey = *tavilyKey
		m.mu.Unlock()
	}
	if proxy != nil {
		p := strings.TrimSpace(*proxy)
		if m.pg != nil {
			if err := m.pg.SetSetting(settingWebSearchProxy, p); err != nil {
				return err
			}
		}
		m.mu.Lock()
		m.webSearchProxy = p
		m.mu.Unlock()
	}
	agent.InvalidateWebSearchCache()
	return nil
}

// browserMCPName is the legacy seeded Playwright MCP name kept for compatibility.
const browserMCPName = "browser"

// browserMCPKind classifies stdio browser-automation MCP servers so proxy, CA,
// and anti-detection flags stay synchronized across "browser", "playwright", and
// "chrome-devtools" entries rather than hardcoding only "browser".
func browserMCPKind(s *pgdb.MCPServer) string {
	if s == nil || !strings.EqualFold(strings.TrimSpace(s.Transport), "stdio") {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(s.Name))
	args := decodeStrSlice(s.Args)
	joined := strings.ToLower(s.Command + " " + strings.Join(args, " "))
	switch {
	case name == "chrome-devtools" || strings.Contains(joined, "chrome-devtools-mcp"):
		return "chrome-devtools"
	case name == browserMCPName || name == "playwright" || strings.Contains(joined, "@playwright/mcp") || strings.Contains(joined, "playwright"):
		return "playwright"
	default:
		return ""
	}
}

// ensureBrowserStealthProfile writes neutral anti-detection helper files under
// <dataDir>/browser_profile with 0755/0644 permissions so isolated MCP worker
// users can read them. Returns ("", "") if dataDir is empty or write fails.
func ensureBrowserStealthProfile(dataDir string) (initScriptPath, configPath string) {
	if strings.TrimSpace(dataDir) == "" {
		return "", ""
	}
	profDir := filepath.Join(dataDir, "browser_profile")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		return "", ""
	}
	_ = os.Chmod(profDir, 0o755)

	initPath := filepath.Join(profDir, "init-stealth.js")
	const initJS = `(() => {
  try {
    Object.defineProperty(Navigator.prototype, 'webdriver', {
      get: () => undefined,
      configurable: true
    });
  } catch {}
  try {
    if (!window.chrome) {
      Object.defineProperty(window, 'chrome', {
        value: { runtime: {} },
        writable: true,
        configurable: true
      });
    }
  } catch {}
  try {
    if (!navigator.languages || navigator.languages.length === 0) {
      Object.defineProperty(Navigator.prototype, 'languages', {
        get: () => ['zh-CN', 'zh', 'en-US', 'en'],
        configurable: true
      });
    }
  } catch {}
})();
`
	if cur, err := os.ReadFile(initPath); err != nil || string(cur) != initJS {
		if err := os.WriteFile(initPath, []byte(initJS), 0o644); err != nil {
			initPath = ""
		} else {
			_ = os.Chmod(initPath, 0o644)
		}
	}

	cfgPath := filepath.Join(profDir, "mcp-config.json")
	const cfgJSON = "{\n  \"browser\": {\n    \"launchOptions\": {\n      \"args\": [\n        \"--disable-blink-features=AutomationControlled\",\n        \"--disable-dev-shm-usage\"\n      ]\n    }\n  }\n}\n"
	if cur, err := os.ReadFile(cfgPath); err != nil || string(cur) != cfgJSON {
		if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
			cfgPath = ""
		} else {
			_ = os.Chmod(cfgPath, 0o644)
		}
	}
	return initPath, cfgPath
}

var (
	playwrightBrowserOnce sync.Once
	playwrightBrowserUA   string
	reChromeMajorVersion  = regexp.MustCompile(`\b(\d{2,3})\.\d+\.\d+\.\d+\b`)
)

// browserPlaywrightUserAgent synthesizes a Chromium User-Agent that matches the
// host OS token and installed Chrome/Chromium major version so wire Sec-CH-UA /
// Sec-CH-UA-Platform never contradict the --user-agent flag while removing HeadlessChrome.
func browserPlaywrightUserAgent() string {
	playwrightBrowserOnce.Do(func() {
		major := "157"
		for _, bin := range []string{"google-chrome", "chromium", "chromium-browser"} {
			p, err := exec.LookPath(bin)
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			out, cmdErr := exec.CommandContext(ctx, p, "--version").CombinedOutput()
			cancel()
			if cmdErr == nil {
				if m := reChromeMajorVersion.FindStringSubmatch(string(out)); len(m) == 2 {
					major = m[1]
					break
				}
			}
		}
		osToken := "X11; Linux x86_64"
		switch runtime.GOOS {
		case "darwin":
			osToken = "Macintosh; Intel Mac OS X 10_15_7"
		case "windows":
			osToken = "Windows NT 10.0; Win64; x64"
		}
		playwrightBrowserUA = fmt.Sprintf(
			"Mozilla/5.0 (%s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36",
			osToken, major,
		)
	})
	return playwrightBrowserUA
}

func hasMCPFlag(args []string, flag string) bool {
	prefix := flag + "="
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

// replaceManagedFileFlag strips stale entries pointing inside any browser_profile/
// directory for flag and ensures desiredPath is present if no custom override exists.
func applyManagedFileFlag(args []string, flag, desiredPath string) []string {
	if desiredPath == "" {
		return args
	}
	prefix := flag + "="
	marker := string(filepath.Separator) + "browser_profile" + string(filepath.Separator)
	// Detect any user-supplied override first so managed entries can be dropped
	// without changing the relative order of everything else.
	hasCustom := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == flag && i+1 < len(args) {
			if !strings.Contains(args[i+1], marker) {
				hasCustom = true
			}
			i++
			continue
		}
		if strings.HasPrefix(a, prefix) && !strings.Contains(strings.TrimPrefix(a, prefix), marker) {
			hasCustom = true
		}
	}
	out := make([]string, 0, len(args)+2)
	placed := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == flag && i+1 < len(args) {
			val := args[i+1]
			i++
			if strings.Contains(val, marker) {
				// Replace managed entries in place (and collapse duplicates) so a
				// second reconcile is a byte-for-byte no-op regardless of flag order.
				if !hasCustom && !placed {
					out = append(out, flag, desiredPath)
					placed = true
				}
				continue
			}
			out = append(out, a, val)
			continue
		}
		if strings.HasPrefix(a, prefix) {
			val := strings.TrimPrefix(a, prefix)
			if strings.Contains(val, marker) {
				if !hasCustom && !placed {
					out = append(out, flag+"="+desiredPath)
					placed = true
				}
				continue
			}
			out = append(out, a)
			continue
		}
		out = append(out, a)
	}
	if !hasCustom && !placed {
		out = append(out, flag, desiredPath)
	}
	return out
}

func reconcileBrowserMCPArgsEnv(kind, dataDir, proxy, cert string, rawArgs, rawEnv json.RawMessage) (nextArgs, nextEnv json.RawMessage, changed bool) {
	oldArgs := string(rawArgs)
	oldEnv := string(rawEnv)

	args := stripProxyArgs(decodeStrSlice(rawArgs))
	env := decodeStrMap(rawEnv)
	delete(env, "NODE_EXTRA_CA_CERTS")

	if kind == "playwright" {
		if cert != "" && !hasMCPFlag(args, "--ignore-https-errors") {
			args = append(args, "--ignore-https-errors")
		}
		if !hasMCPFlag(args, "--user-agent") {
			args = append(args, "--user-agent", browserPlaywrightUserAgent())
		}
		if !hasMCPFlag(args, "--viewport-size") && !hasMCPFlag(args, "--device") && !hasMCPFlag(args, "--mobile") {
			args = append(args, "--viewport-size", "1440x900")
		}
		initPath, cfgPath := ensureBrowserStealthProfile(dataDir)
		args = applyManagedFileFlag(args, "--init-script", initPath)
		args = applyManagedFileFlag(args, "--config", cfgPath)
		// 无 DISPLAY 的服务器/容器默认无头运行；容器 seccomp 禁止 unshare，
		// Chromium 的 user-namespace sandbox 无法使用，需要 --no-sandbox（容器级隔离仍在）。
		if os.Getenv("DISPLAY") == "" {
			if !hasMCPFlag(args, "--headless") {
				args = append(args, "--headless")
			}
			if !hasMCPFlag(args, "--no-sandbox") {
				args = append(args, "--no-sandbox")
			}
		}
	}

	if proxy != "" {
		args = append(args, "--proxy-server", proxy)
		if cert != "" {
			env["NODE_EXTRA_CA_CERTS"] = cert
		}
	}

	nextArgs = encodeJSON(args)
	nextEnv = encodeJSON(env)
	return nextArgs, nextEnv, string(nextArgs) != oldArgs || string(nextEnv) != oldEnv
}

// syncBrowserMCPProxy reconciles all stdio browser-automation MCP entries
// ("browser", "playwright", "chrome-devtools", or @playwright/mcp / chrome-devtools-mcp)
// with the current proxy, CA, and stealth configuration.
// Must be called WITHOUT m.mu held (ProxyAddr/ProxyCACert take the lock).
func (m *Manager) syncBrowserMCPProxy() {
	servers, err := m.pg.ListMCP()
	if err != nil {
		log.Printf("[mcp] browser 代理同步: 读取 MCP 列表失败: %v", err)
		return
	}
	proxy := m.ProxyAddr()  // MITM when capture on; global egress proxy (or "") when off
	cert := m.ProxyCACert() // "" when capture off

	for _, srv := range servers {
		kind := browserMCPKind(srv)
		if kind == "" {
			continue
		}
		nextArgs, nextEnv, changed := reconcileBrowserMCPArgsEnv(kind, m.dir, proxy, cert, srv.Args, srv.Env)
		if !changed {
			continue
		}
		srv.Args = nextArgs
		srv.Env = nextEnv
		if _, err := m.pg.SaveMCP(srv); err != nil {
			log.Printf("[mcp] %s 代理/隐身同步失败: %v", srv.Name, err)
			continue
		}
		InvalidateMCPSchemaCache(srv.ID)
		bumpMCPConfigEpoch()
		switch {
		case proxy != "" && cert != "":
			log.Printf("[mcp] %s MCP 已同步流量捕获代理 %s (CA %s)", srv.Name, proxy, cert)
		case proxy != "":
			log.Printf("[mcp] %s MCP 已同步全局出口代理 %s（未开启流量捕获）", srv.Name, proxy)
		default:
			log.Printf("[mcp] %s MCP 已更新隐身参数并移除代理配置", srv.Name)
		}
	}
}

// stripProxyArgs removes any --proxy-server/--proxy-bypass flags (both "--flag val"
// and "--flag=val" forms) so they can be re-added cleanly from current state,
// without mutating the input slice.
func stripProxyArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--proxy-server" || a == "--proxy-bypass" {
			i++ // skip the following value too
			continue
		}
		if strings.HasPrefix(a, "--proxy-server=") || strings.HasPrefix(a, "--proxy-bypass=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func decodeStrSlice(raw json.RawMessage) []string {
	var out []string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func decodeStrMap(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func encodeJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// HostTools are runtime host-provided tools added to EVERY agent's base list (via
// ToolAugment); the tools table then filters them per-agent binding. Currently the
// traffic tools, gated by the global capture switch: empty when capture is off, so
// no agent gets traffic_search/traffic_get regardless of binding.
func (m *Manager) HostTools() []actool.CoreTool {
	tr := m.Traffic()
	if tr == nil || !m.TrafficEnabled() {
		return nil
	}
	return tr.Tools()
}

func (m *Manager) Assets() *pgdb.AssetStore { return m.assets }
func (m *Manager) PG() *pgdb.DB             { return m.pg }

// Traffic 返回录制代理（未启用/未装配时为 nil）。
//
// 读走访问器而不是直接读字段：字段在 NewManager 里装配、测试夹具在构造后替换，
// 直接读是「可变字段无锁访问」——与 s.ctx 同一类问题。
func (m *Manager) Traffic() *traffic.Traffic {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.traffic
}

// ProxyAddr returns the egress proxy address agents route target traffic through:
//   - capture ON  → the recording MITM proxy (which itself exits via the global
//     proxy when one is set); agents also get its CA (see ProxyCACert).
//   - capture OFF → the global egress proxy directly (empty CA — real target
//     certs), or "" when no global proxy is set (direct, no recording).
//
// So the global proxy takes effect in both modes: at the MITM's upstream when
// capturing, in the agent's own bash env / WebFetch when not.
func (m *Manager) ProxyAddr() string {
	if tr := m.Traffic(); tr != nil && m.TrafficEnabled() {
		return tr.ProxyAddr()
	}
	return m.EgressProxy()
}

// ProxyCACert returns the CA cert path agents must trust to verify HTTPS through
// the egress proxy. Non-empty ONLY when traffic capture is on (the MITM re-signs
// certs): the global proxy used directly (capture off) is a plain forwarder that
// preserves real target certs, so no custom CA is needed there. Its emptiness is
// also the worker's "recording off" signal (see workerSystem).
func (m *Manager) ProxyCACert() string {
	tr := m.Traffic()
	if tr == nil || !m.TrafficEnabled() {
		return ""
	}
	return tr.CACertPath()
}

// GlobalProxy returns the **configured** egress proxy (first pool entry; empty =
// no proxy configured). Runtime egress uses EgressProxy.
func (m *Manager) GlobalProxy() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.globalProxy
}

// EgressProxy returns the proxy every target request must use right now.
//   - candidates configured: the pool's active proxy, or blockedProxyURL when all
//     are down — never empty (empty would mean a direct dial / real-IP leak);
//   - nothing configured: empty (the user explicitly chose direct).
func (m *Manager) EgressProxy() string {
	m.mu.RLock()
	pool, fallback := m.proxyPool, m.egressProxy
	m.mu.RUnlock()
	if pool != nil {
		return pool.Active()
	}
	return fallback
}

// WaitProxyReady blocks until the current pool has completed its first probe
// (bounded by timeout). No pool or no candidates → returns immediately.
func (m *Manager) WaitProxyReady(timeout time.Duration) {
	m.WaitProxyReadyCtx(context.Background(), timeout)
}

// WaitProxyReadyCtx is WaitProxyReady bound to a caller context so canceled
// requests/runs do not block waiting on an initial probe.
func (m *Manager) WaitProxyReadyCtx(ctx context.Context, timeout time.Duration) {
	if m == nil {
		return
	}
	m.mu.RLock()
	pool := m.proxyPool
	m.mu.RUnlock()
	if pool == nil {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	pool.WaitReady(waitCtx)
}

// ProxySnapshot resolves the egress proxy + CA for an agent run or a single tool
// call, waiting (bounded) for the pool's first probe first.
//
// 为什么必须等：代理池启动时是 fail-closed（先置黑洞，首探成功才放行），这个窗口
// 约 1 秒。此前 run 在这一秒内启动就会把 blockedProxyURL 冻结进整轮环境变量，
// 平台 1 秒后已经恢复，这一轮却永远连不上（任务 26 实测）。首探完成后等待立即返回。
func (m *Manager) ProxySnapshot() (string, string) {
	if m == nil {
		return "", ""
	}
	m.WaitProxyReady(proxyFirstProbeWait)
	return m.ProxyAddr(), m.ProxyCACert()
}

// ProxySnapshotForTask is ProxySnapshot with a task's dedicated Clash listener.
// Traffic capture is process-wide: when it is on, the recording MITM must see
// every request, so its upstream remains the global proxy and per-task listener
// isolation is not available in that mode.
func (m *Manager) ProxySnapshotForTask(taskID string) (string, string) {
	if m == nil {
		return "", ""
	}
	if tr := m.Traffic(); tr != nil && m.TrafficEnabled() {
		return m.ProxySnapshot()
	}
	if p := m.PeekTaskEgressProxy(taskID); p != "" {
		return p, ""
	}
	return m.ProxySnapshot()
}

// ProxyAddrForTask mirrors ProxyAddr with the task's dedicated listener.
func (m *Manager) ProxyAddrForTask(taskID string) string {
	if m == nil {
		return ""
	}
	if tr := m.Traffic(); tr != nil && m.TrafficEnabled() {
		return tr.ProxyAddr()
	}
	if p := m.PeekTaskEgressProxy(taskID); p != "" {
		return p
	}
	return m.EgressProxy()
}

// EgressIPURL is the service used by the on-demand "check exit IP" action. It is
// fetched **through** each candidate proxy; no direct request is made by that
// action (a direct request would itself leak the host IP to the echo service).
func (m *Manager) EgressIPURL() string {
	if v, ok, _ := m.pg.GetSetting(settingProxyEgressIPURL); ok {
		if u, err := normalizeEgressIPURL(v); err == nil {
			return u
		}
	}
	return defaultProxyEgressIPURL
}

// ProxyPoolConfig returns the normalized current pool config (settings UI echo).
func (m *Manager) ProxyPoolConfig() ProxyPoolConfig { return m.loadProxyPoolConfig() }

// ProxyStatus returns the runtime pool state for the settings page.
func (m *Manager) ProxyStatus() ProxyPoolStatus {
	m.mu.RLock()
	pool := m.proxyPool
	m.mu.RUnlock()
	if pool == nil {
		return ProxyPoolStatus{}
	}
	return pool.Status()
}

// SetGlobalProxy is the legacy single-proxy setter (compatibility). It is
// equivalent to a one-entry pool; an empty value clears the pool (= direct).
func (m *Manager) SetGlobalProxy(raw string) error {
	cfg := m.loadProxyPoolConfig()
	cfg.Candidates = splitProxyCandidates(raw)
	return m.SetProxyPool(cfg)
}

// SetProxyPool validates, persists and applies a proxy pool. Candidates are
// http/https/socks5/socks5h URLs (Clash's mixed port works as http://127.0.0.1:7890).
// An empty candidate list is an explicit direct mode; while candidates exist the
// egress is fail-closed (blocked, never direct) if all of them are down.
func (m *Manager) SetProxyPool(cfg ProxyPoolConfig) error {
	norm, err := NormalizeProxyPoolConfig(cfg)
	if err != nil {
		return err
	}
	poolRaw := strings.Join(norm.Candidates, "\n")
	primary := ""
	if len(norm.Candidates) > 0 {
		primary = norm.Candidates[0]
	}
	if err := m.pg.SetSettings(map[string]string{
		settingGlobalProxyPool:     poolRaw,
		settingGlobalProxy:         primary,
		settingProxyHealthURL:      norm.HealthURL,
		settingProxyHealthTimeout:  strconv.Itoa(int(norm.Timeout.Seconds())),
		settingProxyHealthInterval: strconv.Itoa(int(norm.Interval.Seconds())),
		settingProxyFailThreshold:  strconv.Itoa(norm.FailThreshold),
		settingProxySwitchCooldown: strconv.Itoa(int(norm.Cooldown.Seconds())),
		settingProxyStrategy:       string(norm.Strategy),
	}); err != nil {
		return err
	}
	return m.ApplyProxyPoolConfig(norm)
}

// ApplyProxyPoolConfig applies an already-persisted proxy pool config live
// without tearing down a healthy active proxy (zero-downtime reload).
func (m *Manager) ApplyProxyPoolConfig(cfg ProxyPoolConfig) error {
	norm, err := NormalizeProxyPoolConfig(cfg)
	if err != nil {
		return err
	}
	primary := ""
	if len(norm.Candidates) > 0 {
		primary = norm.Candidates[0]
	}
	m.mu.Lock()
	m.globalProxy = primary
	pool := m.proxyPool
	m.mu.Unlock()
	log.Printf("[proxy] 应用代理池：%d 个候选（策略 %s，健康检查 %d 条，超时 %s，失败阈值 %d）",
		len(norm.Candidates), norm.Strategy, len(norm.HealthURLs), norm.Timeout, norm.FailThreshold)
	if pool != nil {
		pool.ReloadConfig(norm)
		return nil
	}
	m.startProxyPoolWithConfig(norm)
	return nil
}

// ProbeProxyPool runs an immediate concurrent health probe of all configured candidates.
func (m *Manager) ProbeProxyPool(ctx context.Context) ProxyPoolStatus {
	if m == nil {
		return ProxyPoolStatus{}
	}
	m.mu.RLock()
	pool := m.proxyPool
	m.mu.RUnlock()
	if pool == nil {
		return ProxyPoolStatus{}
	}
	return pool.CheckNow(ctx)
}

// PinProxy manually pins (or unpins when candidate == "") a candidate proxy.
func (m *Manager) PinProxy(ctx context.Context, candidate string) error {
	if m == nil {
		return errors.New("代理池未就绪")
	}
	m.mu.RLock()
	pool := m.proxyPool
	m.mu.RUnlock()
	if pool == nil {
		return errors.New("代理池未启用")
	}
	return pool.Pin(ctx, candidate)
}

// loadProxyPoolConfig reads the persisted pool + health settings. A stored
// candidate that fails validation is skipped; if the user did configure a proxy
// but none is valid, the config stays "configured" so Start() fails closed
// instead of silently going direct.
func (m *Manager) loadProxyPoolConfig() ProxyPoolConfig {
	get := func(key, def string) string {
		if v, ok, _ := m.pg.GetSetting(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	getInt := func(key string, def int) int {
		n, err := strconv.Atoi(get(key, ""))
		if err != nil || n < 0 {
			return def
		}
		return n
	}
	rawPool := get(settingGlobalProxyPool, "")
	primary := strings.TrimSpace(m.GlobalProxy())
	candidates := splitProxyCandidates(rawPool)
	if len(candidates) == 0 && primary != "" {
		candidates = []string{primary}
	}
	configured := strings.TrimSpace(rawPool) != "" || primary != ""
	cfg, err := NormalizeProxyPoolConfig(ProxyPoolConfig{
		Candidates:    candidates,
		HealthURL:     get(settingProxyHealthURL, defaultProxyHealthURL),
		Timeout:       time.Duration(getInt(settingProxyHealthTimeout, int(defaultProxyHealthTimeout.Seconds()))) * time.Second,
		Interval:      time.Duration(getInt(settingProxyHealthInterval, int(defaultProxyHealthInterval.Seconds()))) * time.Second,
		Cooldown:      time.Duration(getInt(settingProxySwitchCooldown, int(defaultProxySwitchCooldown.Seconds()))) * time.Second,
		FailThreshold: getInt(settingProxyFailThreshold, defaultProxyFailThreshold),
		Strategy:      ProxyStrategy(get(settingProxyStrategy, string(defaultProxyStrategy))),
	})
	if err != nil {
		log.Printf("[proxy] 代理池配置无效（%v）：保持原配置，出口按 fail-closed 处理", err)
		return ProxyPoolConfig{configured: configured}
	}
	cfg.configured = configured
	return cfg
}

// startProxyPool initializes the health-check loop during Manager construction.
func (m *Manager) startProxyPool() {
	m.startProxyPoolWithConfig(m.loadProxyPoolConfig())
}

func (m *Manager) startProxyPoolWithConfig(cfg ProxyPoolConfig) {
	m.mu.Lock()
	old := m.proxyPool
	m.proxyPool = nil
	if len(cfg.Candidates) > 0 || cfg.configured {
		m.egressProxy = blockedProxyURL
	} else {
		m.egressProxy = ""
	}
	m.mu.Unlock()
	if old != nil {
		old.Close()
	}
	pool := newProxyPool(cfg, probeHTTPProxy, m.applyEgressProxy)
	m.mu.Lock()
	m.proxyPool = pool
	m.mu.Unlock()
	pool.Start()
}

// applyEgressProxy is the pool's switch callback: update the MITM upstream and
// the browser MCP's proxy. Agent runtimes resolve ProxyAddr per run, so they pick
// up the new value without a rebuild; bash processes already running keep their
// old env and fail closed if that proxy died.
func (m *Manager) applyEgressProxy(active string) {
	m.mu.Lock()
	previous := m.egressProxy
	m.egressProxy = active
	m.mu.Unlock()
	// 出口从阻断恢复：通知所有正在等网络的任务。worker 卡在黑洞上时唯一的出路就是
	// "等平台自己修好"——不告诉他们恢复了，它们会继续按失败处理（任务 25 实测）。
	if previous == blockedProxyURL && active != "" && active != blockedProxyURL {
		m.mu.RLock()
		fn := m.onEgressRestored
		m.mu.RUnlock()
		if fn != nil {
			fn(active)
		}
	}
	if tr := m.Traffic(); tr != nil {
		if err := tr.SetUpstreamProxy(active); err != nil {
			log.Printf("[proxy] 应用出口代理 %q 失败: %v", active, err)
		}
	}
	m.syncBrowserMCPProxy()
}

func (m *Manager) Close() error {
	if m.closed != nil {
		m.closedOnce.Do(func() { close(m.closed) })
	}
	if m.searxngSvc != nil {
		m.searxngSvc.CancelPendingOps()
	}
	// 释放实例锁：先解 advisory lock 再关池，让"同进程重建 Manager"（测试/热重启）
	// 能立刻重新拿到它。
	if m.pg != nil {
		m.pg.ReleaseInstanceLock()
	}
	m.mu.Lock()
	pool := m.proxyPool
	m.proxyPool = nil
	mobileProxy := m.mobileProxy
	m.mobileProxy = nil
	transparentProxy := m.transparentProxy
	m.transparentProxy = nil
	trafficProxy := m.traffic
	enrichEngine := m.enrich
	execs := m.execs
	m.mu.Unlock()
	if mobileProxy != nil {
		_ = mobileProxy.Close()
	}
	if transparentProxy != nil {
		_ = transparentProxy.Close()
	}
	// 托管的长任务进程是 Setsid 出来的，**不会随本进程退出而死**：不在这里整组杀，
	// 每次重启/更新都会留下还在跑的 nmap/nuclei。必须在关连接池之前杀——reaper 要把
	// 终态与取消理由写进 tool_executions，池子一关那些写入就变成 "database is closed"。
	if execs != nil {
		if n := execs.Shutdown(agent.AbortShutdown.Text, 5*time.Second); n > 0 {
			log.Printf("[exec] 停机时终止了 %d 条后台执行", n)
		}
	}
	// 等 Manager 自己起的短命后台写入（LLM 熔断状态落库）。必须在关池之前：
	// 那些写入没有自己的 ctx，关池后再跑只会拿到 `sql: database is closed`。
	bgDone := make(chan struct{})
	go func() {
		m.bgWG.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
	case <-time.After(5 * time.Second):
		log.Printf("[pg] 关停时仍有 LLM 健康状态写入未完成（已放弃等待）")
	}
	if pool != nil {
		pool.Close() // stop health probes before closing the MITM
	}
	if trafficProxy != nil {
		trafficProxy.Close()
	}
	// 资产补全引擎此前不随 Manager 关闭：进程退出后它自然消失，但任何测试/热重启
	// 路径都会留下仍在探测的 goroutine 与未关闭的 HTTP transport。
	if enrichEngine != nil {
		enrichEngine.Close()
	}
	return m.pg.Close()
}

// isTerminalStatus reports whether a task status is terminal (done/failed/timeout).
// Package-local shim over db.IsTerminal so all server files share one definition.
func isTerminalStatus(status string) bool { return pgdb.IsTerminal(status) }

// unixOrZero returns t's unix seconds, or 0 when the time is nil.
// timePtrUnix 把可空时间转成可空 unix 秒指针（nil 保持 nil）。
func timePtrUnix(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	v := t.Unix()
	return &v
}

// ptrOrZero 解引用可空的 unix 秒指针（nil/0 都当作"没有"）。
func ptrOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func unixOrZero(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

func unixNanoOrZero(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixNano()
}

func taskFromPG(pt *pgdb.Task, store *pgdb.ExplorationStore, ic *intercept.Interceptor) *Task {
	t := &Task{
		ID: strconv.FormatInt(pt.ID, 10), ExpID: pt.ExplorationID,
		Name: pt.Name, Remark: pt.Remark,
		CategoryID: cloneInt64Ptr(pt.CategoryID), CategoryName: pt.CategoryName,
		PinnedAt:    unixOrZero(pt.PinnedAt),
		Description: pt.Description, Goal: pt.Goal, CreatedAt: pt.CreatedAt.Unix(), Paused: pt.Paused, PauseReason: pt.PauseReason, Queued: pt.Queued,
		QueuedAt: unixNanoOrZero(pt.QueuedAt), QueueMode: pt.QueueMode,
		CompletedAt: unixOrZero(pt.CompletedAt), Status: pt.Status, ParentRef: pt.ParentRef,
		ActiveRunSeconds: pt.ActiveRunSeconds, RunSegmentStartedAt: timePtrUnix(pt.RunSegmentStartedAt),
		LLMProfileID:  pt.LLMProfileID,
		LLMProfileIDs: append([]int64(nil), pt.LLMProfileIDs...), ActiveLLMProfileID: pt.ActiveLLMProfileID,
		LLMChainRevision: pt.LLMChainRevision,
		LLMFailoverState: pt.LLMFailoverState, LLMFailoverReason: pt.LLMFailoverReason,
		SourceTaskIDs:  append([]int64(nil), pt.SourceTaskIDs...),
		CompanyIDs:     append([]int64(nil), pt.CompanyIDs...),
		TimeoutSeconds: pt.TimeoutSeconds, PlanHeartbeatSeconds: pt.PlanHeartbeatSeconds, WorkerCount: pt.WorkerCount,
		CoverageEnabled:         pt.CoverageEnabled,
		AssetScopePolicy:        pt.AssetScopePolicy,
		LootExecEnabled:         pt.LootExecEnabled,
		CredentialAttemptBudget: pt.CredentialAttemptBudget,
		AppMode:                 pt.AppMode,
		AppPlatform:             pt.AppPlatform,
		AppPackageName:          pt.AppPackageName,
		AppSamplePaths:          append([]string(nil), pt.AppSamplePaths...),
		AppManifestJSON:         append([]byte(nil), pt.AppManifestJSON...),
		MobileDeviceID:          pt.MobileDeviceID,
		MobileProxyMode:         pt.MobileProxyMode,
		FirstRunAt:              unixOrZero(pt.FirstRunAt), DeadlineAt: unixOrZero(pt.DeadlineAt),
		Store: store, Guard: guard.NewWithInterceptor(ic, pt.ID), notify: make(chan struct{}, 1), workerNotify: make(chan struct{}, 1), observerWake: make(chan struct{}, 1),
	}
	if store != nil && t.Guard != nil {
		t.Guard.SetReviewLedgerProvider(func(_ int64, _ string, _ json.RawMessage) *intercept.ReviewLedger {
			return buildTaskReviewLedger(store)
		})
	}
	return t
}

// UpdateTaskMetadata changes list-only task metadata without interrupting any
// planner, main-agent, or worker call.
func (m *Manager) UpdateTaskMetadata(taskID string, patch pgdb.TaskPatch) (*Task, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil || id <= 0 {
		return nil, nil
	}
	updated, err := m.pg.UpdateTask(id, patch)
	if err != nil || updated == nil {
		return nil, err
	}
	m.mu.RLock()
	task := m.tasks[taskID]
	m.mu.RUnlock()
	m.InvalidateTaskWorkerCount(taskID)
	if task == nil {
		return nil, nil
	}
	task.updateLifecycle(func(state *taskLifecycleState) {
		state.Name = updated.Name
		state.Remark = updated.Remark
		state.PinnedAt = unixOrZero(updated.PinnedAt)
		state.LootExecEnabled = updated.LootExecEnabled
		state.CredentialAttemptBudget = updated.CredentialAttemptBudget
		state.WorkerCount = updated.WorkerCount
	})
	task.NotifyWorkers()
	return task, nil
}

// CreateTask creates a task + its exploration and makes it active.
// timeoutSeconds is the task-level wall-clock budget (0 = 不限时).
func (m *Manager) CreateTask(description, goal string, llmProfileID *int64, timeoutSeconds, planHeartbeatSeconds int) (*Task, error) {
	var ids []int64
	if llmProfileID != nil {
		ids = []int64{*llmProfileID}
	}
	return m.CreateTaskWithOptions(description, goal, pgdb.TaskCreateOptions{
		LLMProfileIDs: ids, TimeoutSeconds: timeoutSeconds, PlanHeartbeatSeconds: planHeartbeatSeconds,
	})
}

func (m *Manager) CreateTaskWithOptions(description, goal string, opts pgdb.TaskCreateOptions) (*Task, error) {
	if len(opts.CompanyIDs) > 0 {
		m.companyMu.Lock()
		defer m.companyMu.Unlock()
	}
	pt, err := m.pg.CreateTaskWithOptions(description, goal, opts)
	if err != nil {
		return nil, err
	}
	return m.RegisterCreatedTask(pt), nil
}

// RegisterCreatedTask adds an already-committed task row to the live manager.
// Scheduled creation commits its task and schedule ledger in one transaction,
// then registers the returned row here.
func (m *Manager) RegisterCreatedTask(pt *pgdb.Task) *Task {
	t := taskFromPG(pt, m.pg.Exploration(pt.ExplorationID), m.interceptor)
	m.mu.Lock()
	m.tasks[t.ID] = t
	m.active = t.ID
	m.mu.Unlock()
	return t
}

// RenameTaskCategory persists a category name and refreshes every live task DTO
// that references it. taskStateMu keeps this ordered with task reassignment.
func (m *Manager) RenameTaskCategory(id int64, name string) (*pgdb.TaskCategory, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	category, err := m.pg.RenameTaskCategory(id, name)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, task := range m.tasks {
		task.updateLifecycle(func(state *taskLifecycleState) {
			if state.CategoryID != nil && *state.CategoryID == id {
				state.CategoryName = category.Name
			}
		})
	}
	return category, nil
}

// DeleteTaskCategory moves all affected live tasks to the uncategorized bucket.
func (m *Manager) DeleteTaskCategory(id int64) (bool, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	deleted, err := m.pg.DeleteTaskCategory(id)
	if err != nil || !deleted {
		return deleted, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, task := range m.tasks {
		task.updateLifecycle(func(state *taskLifecycleState) {
			if state.CategoryID != nil && *state.CategoryID == id {
				state.CategoryID = nil
				state.CategoryName = ""
			}
		})
	}
	return true, nil
}

// SetTaskCategory updates one live task without interrupting its runtime.
func (m *Manager) SetTaskCategory(taskID string, categoryID *int64) (*pgdb.TaskCategory, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil || id <= 0 {
		return nil, pgdb.ErrTaskCategoryTaskNotFound
	}
	category, err := m.pg.SetTaskCategory(id, categoryID)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	task := m.tasks[taskID]
	m.mu.RUnlock()
	if task != nil {
		task.updateLifecycle(func(state *taskLifecycleState) {
			state.CategoryID = cloneInt64Ptr(categoryID)
			state.CategoryName = ""
			if category != nil {
				state.CategoryName = category.Name
			}
		})
	}
	return category, nil
}

// SetTasksCategory applies one category change to several tasks at once. The
// database write and the in-memory refresh share taskStateMu, so a concurrent
// single-task update cannot interleave and leave a live DTO stale. The returned
// set holds the ids that were actually moved; callers report the rest as gone.
func (m *Manager) SetTasksCategory(taskIDs []string, categoryID *int64) (map[string]bool, *pgdb.TaskCategory, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	numeric := make([]int64, 0, len(taskIDs))
	for _, taskID := range taskIDs {
		id, err := strconv.ParseInt(taskID, 10, 64)
		if err != nil || id <= 0 {
			return nil, nil, pgdb.ErrTaskCategoryTaskNotFound
		}
		numeric = append(numeric, id)
	}
	updatedIDs, category, err := m.pg.SetTasksCategory(numeric, categoryID)
	if err != nil {
		return nil, nil, err
	}
	categoryName := ""
	if category != nil {
		categoryName = category.Name
	}
	updated := make(map[string]bool, len(updatedIDs))
	m.mu.RLock()
	tasks := make([]*Task, 0, len(updatedIDs))
	for _, id := range updatedIDs {
		taskID := strconv.FormatInt(id, 10)
		updated[taskID] = true
		if task := m.tasks[taskID]; task != nil {
			tasks = append(tasks, task)
		}
	}
	m.mu.RUnlock()
	for _, task := range tasks {
		task.updateLifecycle(func(state *taskLifecycleState) {
			state.CategoryID = cloneInt64Ptr(categoryID)
			state.CategoryName = categoryName
		})
	}
	return updated, category, nil
}

// DeleteCompanyWithAssets keeps the database cascade and live task handles in
// one manager-level critical section. This closes the gap where a task could
// commit its company scope immediately before registration and miss the
// post-delete in-memory sweep.
func (m *Manager) DeleteCompanyWithAssets(id int64, deleteAssets bool) (int64, error) {
	m.companyMu.Lock()
	defer m.companyMu.Unlock()
	assetsDeleted, err := m.pg.Companies().DeleteCompanyWithAssets(id, deleteAssets)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	for _, task := range m.tasks {
		task.updateLifecycle(func(state *taskLifecycleState) {
			companyIDs := make([]int64, 0, len(state.CompanyIDs))
			for _, companyID := range state.CompanyIDs {
				if companyID != id {
					companyIDs = append(companyIDs, companyID)
				}
			}
			state.CompanyIDs = companyIDs
		})
	}
	m.mu.Unlock()
	return assetsDeleted, nil
}

// ReplaceTaskLLMProfiles resets a task's ordered provider chain and mirrors the
// committed state onto the live task handle. Terminal tasks are editable too —
// their 主 Agent 对话 keeps running on the chain after the task finishes.
func (m *Manager) ReplaceTaskLLMProfiles(id string, profileIDs []int64, activeProfileID int64) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, err
	}
	if err := m.pg.ReplaceTaskLLMProfiles(n, profileIDs, activeProfileID); err != nil {
		return 0, err
	}
	pt, err := m.pg.GetTask(n)
	if err != nil || pt == nil {
		return 0, err
	}
	m.mu.Lock()
	if task := m.tasks[id]; task != nil {
		task.setLLMState(pt.LLMProfileID, pt.ActiveLLMProfileID, pt.LLMProfileIDs, pt.LLMChainRevision, pt.LLMFailoverState, pt.LLMFailoverReason)
	}
	m.mu.Unlock()
	// 终态任务不重开额度阻塞意图:任务已经没有 worker 在跑,重开只会把它们从
	// blocked 挪到 open——那里既没人执行,也不再满足「重跑意图」的可重跑条件,
	// 反而变成死状态。终态任务想接着跑,走重跑意图/新增目标,那条路会把任务重新
	// admit 回运行态。
	if pgdb.IsTerminal(pt.Status) {
		return 0, nil
	}
	if task, ok := m.Task(id); ok {
		reopened, reopenErr := task.Store.ReopenIntentsByBlockedReason(pgdb.IntentBlockedLLMQuota)
		if reopenErr != nil {
			return reopened, reopenErr
		}
		if reopened > 0 {
			task.NotifyWorkers()
		}
		return reopened, nil
	}
	return 0, nil
}

// LoadExisting rebuilds in-memory task handles from the PG task registry.
//
// 读取失败必须向上报告：此前只打日志并返回空列表，启动流程照常"成功"，但所有
// 已落库任务都不会被恢复——界面看起来像任务全没了，readiness 却仍是健康。
func (m *Manager) LoadExisting() ([]*Task, error) {
	pts, err := m.pg.ListTasks()
	if err != nil {
		log.Printf("[manager] reload: %v", err)
		return nil, err
	}
	m.mu.Lock()
	var loaded []*Task
	var staleEgress []int64
	for _, pt := range pts {
		id := strconv.FormatInt(pt.ID, 10)
		if _, ok := m.tasks[id]; ok {
			continue
		}
		t := taskFromPG(pt, m.pg.Exploration(pt.ExplorationID), m.interceptor)
		m.tasks[id] = t
		loaded = append(loaded, t)
		if pt.EgressGroup == "" {
			continue
		}
		// Only a running task may hold a lease. A paused/queued/terminal task
		// inherits a stale row from an older process; release it so its slot is
		// available to the admission queue immediately.
		if pt.Paused || pt.Queued || isTerminalStatus(pt.Status) {
			staleEgress = append(staleEgress, pt.ID)
			continue
		}
		if m.clashTaskGroups == nil {
			m.clashTaskGroups = map[string]string{}
		}
		m.clashTaskGroups[id] = pt.EgressGroup
	}
	if m.active == "" {
		var newest *Task
		for _, t := range m.tasks {
			if newest == nil || t.CreatedAt > newest.CreatedAt {
				newest = t
			}
		}
		if newest != nil {
			m.active = newest.ID
		}
	}
	m.mu.Unlock()
	for _, taskID := range staleEgress {
		if err := m.pg.SetTaskEgressGroup(taskID, ""); err != nil {
			log.Printf("[egress] clear stale task %d group: %v", taskID, err)
		}
	}
	if len(loaded) > 0 {
		log.Printf("[manager] reloaded %d task(s) from PG", len(loaded))
	}
	return loaded, nil
}

// SetTaskPaused persists a task's paused state.
func (m *Manager) SetTaskPaused(id string, paused bool) error {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if err := m.pg.SetPaused(n, paused); err != nil {
		return err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Paused = paused
			if !paused {
				state.PauseReason = ""
			}
		})
	}
	if paused {
		delete(m.clashTaskGroups, id)
	}
	m.mu.Unlock()
	return nil
}

// ApplyTaskAdmission atomically commits the lifecycle fields controlled by the
// concurrency scheduler. Keeping status, paused and queue metadata in one UPDATE
// prevents a failed resume from leaving a task half-revived (for example running
// but still user-paused, or dequeued without an Engine start).
//
// preservePosition applies only when the row is already queued. A repeated
// admission keeps its FIFO timestamp; a task that was explicitly paused and is
// now re-queued receives a fresh tail position.
func (m *Manager) ApplyTaskAdmission(id, expectedStatus, status string, queued bool, mode string, preservePosition bool) error {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if queued {
		if mode != "bootstrap" && mode != "resume" {
			return fmt.Errorf("invalid queue mode %q", mode)
		}
	} else {
		mode = ""
	}

	var queuedAt, completedAt, firstRunAt, deadlineAt sql.NullTime
	var committedMode string
	err = m.pg.QueryRow(`UPDATE tasks
	SET status=$2,
	    completed_at=CASE
	        WHEN $2 IN `+pgdb.TerminalStatusSQL()+` THEN COALESCE(completed_at, now())
	        ELSE NULL
	    END,
	    paused=false,
	    pause_reason='',
	    queued=$3,
	    egress_group=CASE WHEN $3 THEN '' ELSE egress_group END,
	    queued_at=CASE
	        WHEN NOT $3 THEN NULL
	        WHEN $5 AND queued THEN COALESCE(queued_at, now())
	        ELSE now()
	    END,
	    queue_mode=CASE
	        WHEN NOT $3 THEN ''
	        WHEN ($5 AND queued AND queue_mode='bootstrap') OR $4='bootstrap' THEN 'bootstrap'
	        ELSE 'resume'
	    END,
	    first_run_at=CASE
	        WHEN $6='timeout' AND $2 NOT IN `+pgdb.TerminalStatusSQL()+` THEN NULL
	        ELSE first_run_at
	    END,
	    deadline_at=CASE
	        WHEN $6='timeout' AND $2 NOT IN `+pgdb.TerminalStatusSQL()+` THEN NULL
	        ELSE deadline_at
	    END
	WHERE id=$1 AND deleted_at IS NULL AND status=$6
	RETURNING queued_at, queue_mode, completed_at, first_run_at, deadline_at`, n, status, queued, mode, preservePosition, expectedStatus).
		Scan(&queuedAt, &committedMode, &completedAt, &firstRunAt, &deadlineAt)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s lifecycle changed before admission (expected status %q)", id, expectedStatus)
	}
	if err != nil {
		return err
	}

	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Status = status
			state.Paused = false
			state.PauseReason = ""
			state.Queued = queued
			state.QueueMode = committedMode
			state.QueuedAt = 0
			if queuedAt.Valid {
				state.QueuedAt = queuedAt.Time.UnixNano()
			}
			state.CompletedAt = 0
			if completedAt.Valid {
				state.CompletedAt = completedAt.Time.Unix()
			}
			state.FirstRunAt = 0
			if firstRunAt.Valid {
				state.FirstRunAt = firstRunAt.Time.Unix()
			}
			state.DeadlineAt = 0
			if deadlineAt.Valid {
				state.DeadlineAt = deadlineAt.Time.Unix()
			}
		})
	}
	if queued {
		delete(m.clashTaskGroups, id)
	}
	m.mu.Unlock()
	return nil
}

// ApplyTaskPause atomically removes a task from the admission queue and records
// the user pause. queue_mode is intentionally retained so resuming a never-run
// bootstrap task still performs goal decomposition, but the next enqueue receives
// a new queued_at timestamp and therefore moves to the FIFO tail.
func (m *Manager) ApplyTaskPause(id string, reason string) error {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	var mode string
	err = m.pg.QueryRow(`UPDATE tasks
		SET paused=true, pause_reason=$2, queued=false, queued_at=NULL, egress_group=''
		WHERE id=$1 AND deleted_at IS NULL AND paused=false
		  AND status NOT IN `+pgdb.TerminalStatusSQL()+`
		RETURNING COALESCE(queue_mode,'')`, n, strings.TrimSpace(reason)).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s is unavailable for pause", id)
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Paused = true
			state.PauseReason = strings.TrimSpace(reason)
			state.Queued = false
			state.QueuedAt = 0
			state.QueueMode = mode
		})
	}
	delete(m.clashTaskGroups, id)
	m.mu.Unlock()
	return nil
}

// EnqueueTask persists the concurrency hold and syncs the in-memory handle.
func (m *Manager) EnqueueTask(id, mode string) error {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if mode != "bootstrap" && mode != "resume" {
		return fmt.Errorf("invalid queue mode %q", mode)
	}
	var queuedAt time.Time
	var committedMode string
	err = m.pg.QueryRow(`UPDATE tasks
		SET queued=true,
		    queued_at=CASE WHEN queued THEN COALESCE(queued_at, now()) ELSE now() END,
		    egress_group='',
		    queue_mode=CASE
		        WHEN queue_mode='bootstrap' OR $2='bootstrap' THEN 'bootstrap'
		        ELSE 'resume'
		    END,
		    -- 排队即离开运行：把当前段结算掉，排队等待的时间不算运行时长。
		    active_run_seconds = CASE WHEN run_segment_started_at IS NOT NULL
		                              THEN active_run_seconds + GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (now() - run_segment_started_at)))::bigint)
		                              ELSE active_run_seconds END,
		    run_segment_started_at = NULL
		WHERE id=$1 AND deleted_at IS NULL
		RETURNING queued_at, queue_mode`, n, mode).Scan(&queuedAt, &committedMode)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s is unavailable for enqueue", id)
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.QueuedAt = queuedAt.UnixNano()
			state.Queued = true
			state.QueueMode = committedMode
		})
	}
	delete(m.clashTaskGroups, id)
	m.mu.Unlock()
	return nil
}

// DequeueTask removes the concurrency hold. clearMode=false is used when a user
// pauses a queued task so a later resume still knows whether bootstrap is needed.
func (m *Manager) DequeueTask(id string, clearMode bool) error {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if err := m.pg.Dequeue(n, clearMode); err != nil {
		return err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Queued = false
			state.QueuedAt = 0
			if clearMode {
				state.QueueMode = ""
			}
		})
	}
	m.mu.Unlock()
	return nil
}

// TaskStatus returns a task's current in-memory status (empty if unknown).
func (m *Manager) TaskStatus(id string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t := m.tasks[id]; t != nil {
		return t.lifecycleSnapshot().Status
	}
	return ""
}

// StampTaskFirstRun stamps first_run_at + deadline_at on the first real run (idempotent
// in DB) and mirrors deadline_at on the live handle. Returns the deadline unix (0 = 不限).
func (m *Manager) StampTaskFirstRun(id string) (int64, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, err
	}
	m.mu.RLock()
	timeout := 0
	if t := m.tasks[id]; t != nil {
		timeout = t.TimeoutSeconds
	}
	m.mu.RUnlock()
	dl, err := m.pg.StampFirstRun(n, timeout)
	if err != nil {
		return 0, err
	}
	var dlUnix int64
	if dl != nil {
		dlUnix = dl.Unix()
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			if state.FirstRunAt == 0 {
				state.FirstRunAt = time.Now().Unix()
			}
			state.DeadlineAt = dlUnix
		})
	}
	m.mu.Unlock()
	return dlUnix, nil
}

// StartTaskRunSegment 开始/续接本任务的运行计时（幂等）。引擎在任务真正开始跑时调用；
// 暂停、排队、终态的任务不会开新段。
func (m *Manager) StartTaskRunSegment(id string) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return
	}
	if err := m.pg.StartTaskRunSegment(n); err != nil {
		log.Printf("[runtime] task %s 开始运行计时失败: %v", id, err)
	}
}

// FinalizeTaskRunSegment 结算当前运行段（幂等）。暂停/终态/重派之前调用。
func (m *Manager) FinalizeTaskRunSegment(id string) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return
	}
	if err := m.pg.FinalizeTaskRunSegment(n); err != nil {
		log.Printf("[runtime] task %s 结算运行时长失败: %v", id, err)
	}
}

// SetTaskStatusGuarded sets a TERMINAL status only if the task isn't already terminal
// (resolves the completed↔timeout race — first terminal writer wins). Reflects the
// won status on the live handle. won=false means another terminal already stuck.
func (m *Manager) SetTaskStatusGuarded(id, status string) (won bool, err error) {
	won, _, err = m.setTaskStatusGuarded(id, status, false, false)
	return won, err
}

// SetTaskStatusGuardedWithPruned atomically completes status and, when
// status=="done", soft-deletes leftover non-cleanup open intents, returning
// the pruned intent IDs.
func (m *Manager) SetTaskStatusGuardedWithPruned(id, status string) (won bool, pruned []int64, err error) {
	return m.setTaskStatusGuarded(id, status, false, status == "done")
}

func (m *Manager) completeGoalsGuarded(id string) (bool, error) {
	won, _, err := m.setTaskStatusGuarded(id, "done", true, true)
	return won, err
}

func (m *Manager) completeGoalsGuardedWithPruned(id string) (won bool, pruned []int64, err error) {
	return m.setTaskStatusGuarded(id, "done", true, true)
}

// SetGoallessDoneGuarded completes a goalless/all-resolved task only if it is
// not paused/queued/deleted, has no open goal, and has no open/running/paused intent.
func (m *Manager) SetGoallessDoneGuarded(id string) (bool, error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return false, err
	}
	won, err := m.pg.SetGoallessDoneGuarded(n)
	if err != nil || !won {
		return won, err
	}
	var task *Task
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		task = t
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Status = "done"
			if state.CompletedAt == 0 {
				state.CompletedAt = time.Now().Unix()
			}
		})
	}
	m.mu.Unlock()
	if task != nil {
		task.StopTimers()
	}
	m.ReleaseTaskEgress(id)
	return true, nil
}

func (m *Manager) setTaskStatusGuarded(id, status string, goalsGuard, pruneOpen bool) (won bool, pruned []int64, err error) {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return false, nil, err
	}
	switch {
	case goalsGuard:
		won, pruned, err = m.pg.SetGoalsCompleteGuardedWithPruned(n)
	case pruneOpen:
		won, pruned, err = m.pg.SetTerminalStatusGuardedWithPruned(n, status)
	default:
		won, err = m.pg.SetTerminalStatusGuarded(n, status)
	}
	if err != nil || !won {
		return won, nil, err
	}
	var task *Task
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		task = t
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Status = status
			if state.CompletedAt == 0 {
				state.CompletedAt = time.Now().Unix()
			}
		})
	}
	m.mu.Unlock()
	if task != nil {
		task.StopTimers()
	}
	m.ReleaseTaskEgress(id)
	return true, pruned, nil
}

// SetTaskStatus persists a task's lifecycle status (e.g. "done") and reflects it
// on the in-memory handle so the derived DTO status shows it without a reload.
func (m *Manager) SetTaskStatus(id, status string) error {
	m.taskStateMu.Lock()
	defer m.taskStateMu.Unlock()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if err := m.pg.SetStatus(n, status); err != nil {
		return err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.updateLifecycle(func(state *taskLifecycleState) {
			state.Status = status
			// Mirror the DB's completed_at stamp on the live handle so the DTO shows
			// the finish time without a reload (terminal -> stamp once; else clear).
			if pgdb.IsTerminal(status) {
				if state.CompletedAt == 0 {
					state.CompletedAt = time.Now().Unix()
				}
			} else {
				state.CompletedAt = 0
			}
		})
	}
	m.mu.Unlock()
	if pgdb.IsTerminal(status) {
		m.ReleaseTaskEgress(id)
	}
	return nil
}

// DeleteTask removes a task and optionally its related global data. Traffic has
// no task-id column, so related exchanges are resolved by exact hosts from the
// task's asset rows. Files are staged before the database operation; traffic is
// staged while PostgreSQL excludes asset/anchor writers. Both are restored on a
// database failure and purged only after its commit.
func (m *Manager) DeleteTask(id string, opts DeleteTaskOptions) (DeleteTaskResult, error) {
	result := DeleteTaskResult{Deleted: id}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return result, err
	}
	registered, err := m.pg.GetTask(n)
	if err != nil {
		return result, err
	}
	if registered == nil {
		m.forgetTask(id, n)
		return result, nil
	}
	if m.mobile != nil {
		if serial := m.mobile.UnbindTask(n); serial != "" {
			_ = m.mobile.ClearProxy(context.Background(), serial)
		}
		for _, sess := range m.mobile.ListFridaSessions(n) {
			if sess.Running {
				_ = m.mobile.StopFridaSession(sess.ID)
			}
		}
	}

	var fileStage *taskFileDeleteStage
	if opts.DeleteFiles {
		fileStage, err = stageTaskFiles(m.dir, id, registered.ExplorationID)
		if err != nil {
			return result, err
		}
		result.FilesDeleted = fileStage.deleted
	}

	var trafficStage *traffic.HostDeleteStage
	var prepare func(pgdb.TaskDeletePreparation) error
	if opts.DeleteTraffic && m.Traffic() != nil {
		prepare = func(p pgdb.TaskDeletePreparation) error {
			if len(p.TrafficHosts) == 0 {
				return nil
			}
			trafficStage, err = m.Traffic().StageDeleteHostsExact(p.TrafficHosts)
			if err != nil {
				return err
			}
			result.TrafficDeleted = trafficStage.Deleted()
			return nil
		}
	}

	dbResult, err := m.pg.DeleteTaskCascadeWithOptions(
		n,
		pgdb.TaskDeleteCascadeOptions{
			DeleteAssets:     opts.DeleteAssets,
			DeleteFindings:   opts.DeleteFindings,
			DeleteLLMRecords: opts.DeleteLLMRecords,
			DeleteAuditLogs:  opts.DeleteAuditLogs,
		},
		prepare,
	)
	if err != nil {
		return result, rollbackTaskDelete(err, trafficStage, fileStage)
	}
	result.AssetsDeleted = dbResult.AssetsDeleted
	result.AssetsDetached = dbResult.AssetsDetached
	result.FindingsDeleted = dbResult.FindingsDeleted
	result.LLMRecordsDeleted = dbResult.LLMRecordsDeleted
	result.AuditLogsDeleted = dbResult.AuditLogsDeleted

	// PostgreSQL is now authoritative: finalize the staged external deletion and
	// forget the live task even if a final purge reports an error. Such errors are
	// typed so the HTTP layer can still tear down the task runtime instead of
	// incorrectly reviving a task whose database row is already gone.
	var finalizeErrs []error
	if trafficStage != nil {
		if err := trafficStage.Commit(); err != nil {
			finalizeErrs = append(finalizeErrs, fmt.Errorf("finalize traffic deletion: %w", err))
		}
	}
	if fileStage != nil {
		if err := fileStage.commit(); err != nil {
			finalizeErrs = append(finalizeErrs, fmt.Errorf("finalize task file deletion: %w", err))
		}
	}
	m.forgetTask(id, n)
	if registered != nil {
		agent.DeleteGraphHealth(registered.ExplorationID)
	}
	if err := errors.Join(finalizeErrs...); err != nil {
		return result, &taskDeleteCommittedError{err: err}
	}
	return result, nil
}

// taskDeleteCommittedError means PostgreSQL deletion succeeded but purging one
// of the recoverable staging directories failed. The task must stay deleted.
type taskDeleteCommittedError struct{ err error }

func (e *taskDeleteCommittedError) Error() string {
	return "task deletion committed; external cleanup incomplete: " + e.err.Error()
}

func (e *taskDeleteCommittedError) Unwrap() error { return e.err }

func rollbackTaskDelete(cause error, trafficStage *traffic.HostDeleteStage, fileStage *taskFileDeleteStage) error {
	errs := []error{cause}
	// Reverse the preparation order. Both restorations are attempted even if the
	// first one fails, and errors.Join preserves the original PostgreSQL error.
	if trafficStage != nil {
		if err := trafficStage.Rollback(); err != nil {
			errs = append(errs, fmt.Errorf("restore traffic after task delete failure: %w", err))
		}
	}
	if fileStage != nil {
		if err := fileStage.rollback(); err != nil {
			errs = append(errs, fmt.Errorf("restore task files after task delete failure: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) forgetTask(id string, numericID int64) {
	m.ReleaseTaskEgress(id)
	m.InvalidateTaskWorkerCount(id)
	m.mu.Lock()
	if task := m.tasks[id]; task != nil && task.Store != nil {
		agent.DeleteGraphHealth(task.Store.ID())
	}
	delete(m.tasks, id)
	for _, task := range m.tasks {
		task.updateLifecycle(func(state *taskLifecycleState) {
			kept := make([]int64, 0, len(state.SourceTaskIDs))
			for _, sourceID := range state.SourceTaskIDs {
				if sourceID != numericID {
					kept = append(kept, sourceID)
				}
			}
			state.SourceTaskIDs = kept
		})
	}
	if m.active == id {
		m.active = ""
		for _, t := range m.tasks {
			m.active = t.ID
			break
		}
	}
	m.mu.Unlock()
}

type stagedTaskPath struct {
	Source string `json:"source"`
	Staged string `json:"staged"`
}

type taskFileDeleteStage struct {
	stageDir string
	journal  string // 先记录、后移动：崩溃后靠它判断该回滚还是该清掉
	moves    []stagedTaskPath
	deleted  bool
	done     bool
}

// taskDeleteJournal 是普通删除的移动清单。冷归档早就有持久 journal，普通删除
// 此前只把清单放在内存里：进程在 rename 循环中途退出，重启后既不会回滚也不会
// 续删，文件永远留在 .delete-staging 里。
type taskDeleteJournal struct {
	TaskID        string           `json:"task_id"`
	ExplorationID int64            `json:"exploration_id"`
	Moves         []stagedTaskPath `json:"moves"`
}

// stageTaskFiles atomically renames the task workspace and owned transcripts to
// a same-filesystem staging directory. The trailing dash in the transcript
// prefix is significant: exploration 12 must not match exploration 123.
func stageTaskFiles(dataDir, taskID string, explorationID int64) (*taskFileDeleteStage, error) {
	stage := &taskFileDeleteStage{}
	var targets []string
	taskDir := filepath.Join(dataDir, "tasks", taskID)
	if _, err := os.Lstat(taskDir); err == nil {
		targets = append(targets, taskDir)
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	transcriptDir := filepath.Join(dataDir, "transcripts")
	entries, err := os.ReadDir(transcriptDir)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		entries = nil
	}
	prefix := fmt.Sprintf("exp%d-", explorationID)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || (!entry.IsDir() && !strings.HasSuffix(name, ".jsonl")) {
			continue
		}
		targets = append(targets, filepath.Join(transcriptDir, name))
	}

	noaDir := filepath.Join(dataDir, "noa")
	noaEntries, err := os.ReadDir(noaDir)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		noaEntries = nil
	}
	for _, entry := range noaEntries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		targets = append(targets, filepath.Join(noaDir, entry.Name()))
	}
	if len(targets) == 0 {
		stage.done = true
		return stage, nil
	}

	parent := filepath.Join(dataDir, ".delete-staging")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	stage.stageDir, err = os.MkdirTemp(parent, "task-"+taskID+"-")
	if err != nil {
		return nil, err
	}
	// 先把完整的移动清单落盘（fsync），再逐个 rename：中途崩溃时重启能按清单
	// 判断"文件清单仍在 → 回滚；任务已从库里删掉 → 清掉暂存"。
	for i, source := range targets {
		staged := filepath.Join(stage.stageDir, fmt.Sprintf("%d-%s", i, filepath.Base(source)))
		stage.moves = append(stage.moves, stagedTaskPath{Source: source, Staged: staged})
	}
	stage.journal = filepath.Join(stage.stageDir, "journal.json")
	if err := writeArchiveJournal(stage.journal, taskDeleteJournal{
		TaskID: taskID, ExplorationID: explorationID, Moves: stage.moves,
	}); err != nil {
		_ = os.RemoveAll(stage.stageDir)
		return nil, fmt.Errorf("write task delete journal: %w", err)
	}
	for _, move := range stage.moves {
		if err := os.Rename(move.Source, move.Staged); err != nil {
			cause := fmt.Errorf("stage task file %s: %w", move.Source, err)
			if restoreErr := stage.rollback(); restoreErr != nil {
				return nil, errors.Join(cause, fmt.Errorf("restore partially staged task files: %w", restoreErr))
			}
			return nil, cause
		}
	}
	stage.deleted = true
	return stage, nil
}

// RecoverDeleteStaging 在启动时处理上次进程留下的普通删除暂存：
//   - 任务仍在库里 → 回滚（把已移动的文件放回原处）；
//   - 任务已不在库 → 完成删除（移除暂存目录）。
//
// 没有 journal 的目录不动：它可能属于别的流程，盲目清理等于替人决定。
func (m *Manager) RecoverDeleteStaging() {
	parent := filepath.Join(m.dir, ".delete-staging")
	entries, err := os.ReadDir(parent)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[manager] 删除暂存恢复：读取 %s 失败：%v", parent, err)
		}
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(parent, entry.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "journal.json"))
		if err != nil {
			continue
		}
		var journal taskDeleteJournal
		if err := json.Unmarshal(raw, &journal); err != nil {
			log.Printf("[manager] 删除暂存恢复：%s 的 journal 无法解析，保持原样：%v", dir, err)
			continue
		}
		taskID, err := strconv.ParseInt(journal.TaskID, 10, 64)
		if err != nil {
			continue
		}
		task, err := m.pg.GetTask(taskID)
		if err != nil {
			log.Printf("[manager] 删除暂存恢复：查询任务 %d 失败，保持 %s 原样：%v", taskID, dir, err)
			continue
		}
		if task != nil {
			if err := restoreStagedTaskFiles(journal.Moves); err != nil {
				log.Printf("[manager] 删除暂存恢复：任务 %d 仍在，回滚失败（%s）：%v", taskID, dir, err)
				continue
			}
			log.Printf("[manager] 删除暂存恢复：任务 %d 仍在库中，已回滚 %d 个文件", taskID, len(journal.Moves))
		} else {
			log.Printf("[manager] 删除暂存恢复：任务 %d 已删除，清理暂存 %s", taskID, dir)
		}
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("[manager] 删除暂存恢复：移除 %s 失败：%v", dir, err)
		}
	}
}

// restoreStagedTaskFiles 把暂存文件放回原处；已放回/从未移动过的条目跳过，
// 目标已存在时如实报错而不是覆盖。
func restoreStagedTaskFiles(moves []stagedTaskPath) error {
	var errs []error
	for i := len(moves) - 1; i >= 0; i-- {
		move := moves[i]
		if _, err := os.Lstat(move.Staged); os.IsNotExist(err) {
			continue // 尚未移动
		} else if err != nil {
			errs = append(errs, fmt.Errorf("inspect staged %s: %w", move.Staged, err))
			continue
		}
		if _, err := os.Lstat(move.Source); err == nil {
			errs = append(errs, fmt.Errorf("restore destination already exists: %s", move.Source))
			continue
		} else if !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("inspect restore destination %s: %w", move.Source, err))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(move.Source), 0o755); err != nil {
			errs = append(errs, fmt.Errorf("create restore parent for %s: %w", move.Source, err))
			continue
		}
		if err := os.Rename(move.Staged, move.Source); err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", move.Source, err))
		}
	}
	return errors.Join(errs...)
}

func (s *taskFileDeleteStage) commit() error {
	if s == nil || s.done {
		return nil
	}
	err := os.RemoveAll(s.stageDir)
	s.done = true
	return err
}

func (s *taskFileDeleteStage) rollback() error {
	if s == nil || s.done {
		return nil
	}
	var errs []error
	if err := restoreStagedTaskFiles(s.moves); err != nil {
		errs = append(errs, err)
	} else if s.stageDir != "" {
		if err := os.RemoveAll(s.stageDir); err != nil {
			errs = append(errs, fmt.Errorf("remove task file stage: %w", err))
		}
	}
	s.done = true
	return errors.Join(errs...)
}

// deleteTaskFiles retains the standalone helper contract used by focused tests.
func deleteTaskFiles(dataDir, taskID string, explorationID int64) (bool, error) {
	stage, err := stageTaskFiles(dataDir, taskID, explorationID)
	if err != nil {
		return false, err
	}
	deleted := stage.deleted
	if err := stage.commit(); err != nil {
		return deleted, err
	}
	return deleted, nil
}

func (m *Manager) Task(id string) (*Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	return t, ok
}

// ActiveTask returns the currently active task (or nil).
func (m *Manager) ActiveTask() *Task {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.active == "" {
		return nil
	}
	return m.tasks[m.active]
}

// SetActive switches the active task. Returns false if the id is unknown.
func (m *Manager) SetActive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.tasks[id]; !ok {
		return false
	}
	m.active = id
	return true
}

func (m *Manager) ResolveTask(id string) *Task {
	if id == "" || id == "active" {
		return m.ActiveTask()
	}
	t, _ := m.Task(id)
	return t
}

// Closed 返回一个在 Manager.Close 时关闭的 channel（裸字面量构造时为 nil，
// 调用方按「永不关闭」处理即可）。
func (m *Manager) Closed() <-chan struct{} { return m.closed }

// TaskByID 返回已发布的任务句柄；不存在时 nil。调用方持有句柄即可，
// 生命周期由 Manager 管理（删除后该 id 不再出现）。
func (m *Manager) TaskByID(id string) *Task {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.tasks[id]
}

func (m *Manager) List() []*Task {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, t)
	}
	// 置顶任务优先，组内按置顶时间倒序；普通任务按 id 倒序。m.tasks 是 map，
	// 每次轮询都必须重排，id 则为同刻创建任务提供稳定且唯一的兜底顺序。
	sort.Slice(out, func(i, j int) bool {
		iState := out[i].lifecycleSnapshot()
		jState := out[j].lifecycleSnapshot()
		if (iState.PinnedAt > 0) != (jState.PinnedAt > 0) {
			return iState.PinnedAt > 0
		}
		if iState.PinnedAt != jState.PinnedAt {
			return iState.PinnedAt > jState.PinnedAt
		}
		ai, _ := strconv.ParseInt(out[i].ID, 10, 64)
		aj, _ := strconv.ParseInt(out[j].ID, 10, 64)
		return ai > aj
	})
	return out
}

// Notify signals that the asset/exploration graph changed (debounced consumer
// wakes the planner). Non-blocking.
func (t *Task) Notify() {
	if t == nil {
		return
	}
	select {
	case t.notify <- struct{}{}:
	default:
	}
}

// NotifyWorkers signals the task's per-intent worker dispatcher to inspect
// claimable open intents immediately without waiting for the poll fallback.
func (t *Task) NotifyWorkers() {
	if t == nil || t.workerNotify == nil {
		return
	}
	select {
	case t.workerNotify <- struct{}{}:
	default:
	}
}

// NotifyObserver wakes the deterministic observer loop immediately so same-asset
// breakthroughs (credentials, footholds, hints) and stagnation checks react in
// milliseconds instead of waiting for the fallback polling tick.
func (t *Task) NotifyObserver() {
	if t == nil || t.observerWake == nil {
		return
	}
	select {
	case t.observerWake <- struct{}{}:
	default:
	}
}

// StopTimers resets trigger coalescing batch counters on task stop/completion.
func (t *Task) StopTimers() {
	if t == nil {
		return
	}
	t.trigMu.Lock()
	t.midPriorityBatchCount = 0
	t.midPrioritySuppressed = false
	t.trigMu.Unlock()
}

func isCriticalTriggerKind(kind string) bool {
	switch kind {
	case "goal", "goal_deleted", "goal_abandoned", "goal_edited",
		"hint", "finding", "contradiction", "foothold", "credential", "scope_request",
		"reconcile", "requeued", "cancelled", "race_won":
		return true
	default:
		return false
	}
}

func isRoutineMidPriority(ev agent.TriggerEvent) bool {
	if ev.Kind == "done" {
		return ev.State == "done" || ev.State == "negative" || ev.State == "no_output" || ev.State == "stopped"
	}
	switch ev.Kind {
	case "lead_fact", "surface_fact", "negative_fact", "proposal", "candidate_finding", "candidate_closed", "open_proof_gap", "attack_chain_hint":
		return true
	default:
		return false
	}
}

func isMidExecutionRoutineWrite(ev agent.TriggerEvent) bool {
	switch ev.Kind {
	case "lead_fact", "surface_fact", "negative_fact", "proposal", "candidate_finding", "candidate_closed", "open_proof_gap", "attack_chain_hint":
		return true
	default:
		return false
	}
}

// HasPendingPlannerEvents reports whether accumulated triggers or batched worker
// facts/assets are waiting for the next planner round.
func (t *Task) HasPendingPlannerEvents() bool {
	if t == nil {
		return false
	}
	t.trigMu.Lock()
	defer t.trigMu.Unlock()
	return len(t.pendingTriggers) > 0 || t.pendingFactCount > 0 || t.pendingCandidateCount > 0 || t.pendingAssetCount > 0 || t.pendingDropped > 0
}

// HasPendingTriggers reports whether accumulated discrete triggers (such as
// buffered done/finding events or overflow counter) are waiting for the planner.
// Unlike HasPendingPlannerEvents, it ignores low-priority mid-execution worker
// fact/asset batches that should continue coalescing while workers are active.
func (t *Task) HasPendingTriggers() bool {
	if t == nil {
		return false
	}
	t.trigMu.Lock()
	defer t.trigMu.Unlock()
	return len(t.pendingTriggers) > 0 || t.pendingCandidateCount > 0 || t.pendingDropped > 0
}

// FlushPendingOnIdle flushes accumulated routine triggers/batches when worker slots
// fall idle or the claimable queue drains, waking the planner without timers.
func (t *Task) FlushPendingOnIdle() bool {
	if t == nil {
		return false
	}
	t.trigMu.Lock()
	hasPending := len(t.pendingTriggers) > 0 || t.pendingFactCount > 0 || t.pendingCandidateCount > 0 || t.pendingAssetCount > 0 || t.pendingDropped > 0
	if hasPending {
		t.flushLowPriorityLocked()
		t.midPriorityBatchCount = 0
		t.midPrioritySuppressed = false
	}
	t.trigMu.Unlock()
	if hasPending {
		t.Notify()
	}
	return hasPending
}

// UpdateRuntimeLoad refreshes active running workers, claimable backlog and worker
// capacity hints for event-driven batch coalescing.
func (t *Task) UpdateRuntimeLoad(running, claimable, workers int) {
	if t == nil {
		return
	}
	if running < 0 {
		running = 0
	}
	if claimable < 0 {
		claimable = 0
	}
	if workers <= 0 {
		workers = 4
	}
	t.runningHint.Store(int32(running))
	t.claimableHint.Store(int32(claimable))
	t.workerCapHint.Store(int32(workers))
}

// UpdateQueueWatermark refreshes cached claimable backlog and concurrency hints used
// to adapt planner wakeup coalescing under heavy open queues.
func (t *Task) UpdateQueueWatermark(claimable, workers int) {
	if t == nil {
		return
	}
	t.UpdateRuntimeLoad(int(t.runningHint.Load()), claimable, workers)
}

func isSlotFillMidTrigger(ev agent.TriggerEvent) bool {
	switch ev.Kind {
	case "proposal", "lead_fact", "surface_fact":
		return true
	default:
		return false
	}
}

func (t *Task) effectiveMidPriorityPolicy(ev agent.TriggerEvent) (postRunning int, pipelineBusy bool, freeSlot bool, maxBatch int, suppressLeading bool) {
	workers := int(t.workerCapHint.Load())
	if workers <= 0 {
		workers = 4
	}
	running := int(t.runningHint.Load())
	claimable := int(t.claimableHint.Load())
	// When a worker settles ("done"), runningHint still holds the pre-decrement
	// active count (decInflight runs after NotifyDone), so evaluate post-settlement
	// concurrency to detect the newly freed slot even at full capacity.
	postRunning = running
	if ev.Kind == "done" && postRunning > 0 {
		postRunning--
	}
	freeSlot = running > 0 && postRunning+claimable < workers && (ev.Kind == "done" || isSlotFillMidTrigger(ev))
	busyThreshold := workers * 2
	if busyThreshold < 6 {
		busyThreshold = 6
	}
	isRoutine := isRoutineMidPriority(ev)
	pipelineBusy = claimable >= busyThreshold || (postRunning > 0 && postRunning+claimable >= workers)
	if pipelineBusy && isRoutine {
		doneBatch := workers
		if doneBatch < 3 {
			doneBatch = 3
		}
		if doneBatch > midPriorityBusyMaxBatch {
			doneBatch = midPriorityBusyMaxBatch
		}
		return postRunning, true, freeSlot, doneBatch, true
	}
	return postRunning, pipelineBusy, freeSlot, midPriorityMaxBatch, false
}

func (t *Task) notifyMidPriorityTrigger(ev agent.TriggerEvent) {
	wake := false
	now := time.Now()
	postRunning, pipelineBusy, freeSlot, maxBatch, suppressLeading := t.effectiveMidPriorityPolicy(ev)
	t.trigMu.Lock()
	t.appendTriggerLocked(ev)
	if freeSlot {
		t.midPriorityCooldownUntil = now.Add(midPriorityCooldown)
		t.midPriorityBatchCount = 0
		t.midPrioritySuppressed = false
		wake = true
		t.trigMu.Unlock()
		t.Notify()
		return
	}
	if postRunning > 0 && pipelineBusy && isMidExecutionRoutineWrite(ev) {
		t.midPrioritySuppressed = true
		t.trigMu.Unlock()
		return
	}
	// Grant immediate leading-edge wake when either the burst guard expired
	// (without suppression) OR an unsuppressed breakthrough arrives while only a
	// suppressed routine-completion batch was buffering.
	if (!now.Before(t.midPriorityCooldownUntil) && !suppressLeading) || (!suppressLeading && t.midPrioritySuppressed) {
		t.midPriorityCooldownUntil = now.Add(midPriorityCooldown)
		t.midPriorityBatchCount = 0
		t.midPrioritySuppressed = false
		wake = true
	} else {
		if !now.Before(t.midPriorityCooldownUntil) && suppressLeading {
			t.midPriorityCooldownUntil = now.Add(midPriorityCooldown)
			t.midPriorityBatchCount = 0
			t.midPrioritySuppressed = true
		}
		t.midPriorityBatchCount++
		if t.midPriorityBatchCount >= maxBatch {
			t.midPriorityCooldownUntil = now.Add(midPriorityCooldown)
			t.midPriorityBatchCount = 0
			t.midPrioritySuppressed = false
			wake = true
		}
	}
	t.trigMu.Unlock()
	if wake {
		t.Notify()
	}
}

func (t *Task) notifyImmediateTrigger(ev agent.TriggerEvent) {
	t.trigMu.Lock()
	t.appendTriggerLocked(ev)
	t.midPriorityBatchCount = 0
	t.midPrioritySuppressed = false
	t.trigMu.Unlock()
	t.Notify()
}

// NotifyUrgentTrigger records an urgent human_chat trigger and sets urgentWake so
// plannerLoop bypasses its 2-3s coalescing debounce and reacts immediately.
func (t *Task) NotifyUrgentTrigger(ev agent.TriggerEvent) {
	if t == nil {
		return
	}
	t.trigMu.Lock()
	t.appendTriggerLocked(ev)
	t.midPriorityBatchCount = 0
	t.midPrioritySuppressed = false
	t.trigMu.Unlock()
	t.urgentWake.Store(true)
	t.Notify()
}

// HasUrgentTrigger reports whether pendingTriggers holds an interactive human_chat turn.
func (t *Task) HasUrgentTrigger() bool {
	if t == nil {
		return false
	}
	t.trigMu.Lock()
	defer t.trigMu.Unlock()
	for _, ev := range t.pendingTriggers {
		if ev.Kind == "human_chat" {
			return true
		}
	}
	return false
}

// NotifyDone is Notify plus a hint: a worker just settled intentID and that is
// what triggered this wake-up. state is the settled terminal state (done /
// negative / no_output / blocked / exhausted / stopped) — without it the planner
// cannot tell "done" from "nothing was written", which are opposite signals for
// the next round. Mid-priority completion events use leading-edge + 5s coalescing.
func (t *Task) NotifyDone(intentID int64, state string) {
	t.markDriftDirty()
	t.NotifyObserver()
	if intentID <= 0 {
		t.Notify()
		return
	}
	t.notifyMidPriorityTrigger(agent.TriggerEvent{Kind: "done", IntentID: intentID, State: state})
}

// NotifyReconcile queues the endgame reconciliation checklist as a trigger for the
// next planner round. Platform-generated text (counts only), so it is not user data.
func (t *Task) NotifyReconcile(detail string) {
	if strings.TrimSpace(detail) == "" {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "reconcile", Detail: detail})
}

// NotifyCapacityFill wakes the planner at startup when initial claimable work
// leaves worker slots idle so initial breadth can fill configured concurrency.
func (t *Task) NotifyCapacityFill(free int) {
	if t == nil || free <= 0 {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "capacity_fill", Count: free})
}

// NotifyRequeued records that intentID went back to open and will be claimed and
// resumed (execution watcher finished, lease expired, …). It is deliberately NOT
// "done": the intent has not settled, so the planner must not treat it as covered
// or fetch a non-existent output conclusion.
func (t *Task) NotifyRequeued(intentID int64, reason string) {
	if intentID > 0 {
		t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "requeued", IntentID: intentID, Detail: reason})
	} else {
		t.Notify()
	}
	t.NotifyWorkers()
}

// NotifyBudgetNotice reports a platform token-budget milestone. It is
// deliberately separate from "hint": budget text is machine-generated, must not
// be presented to the planner as an operator hint, and must not wake the
// planner immediately (mid debounce is enough).
func (t *Task) NotifyBudgetNotice(detail string) {
	if t == nil || strings.TrimSpace(detail) == "" {
		return
	}
	t.notifyMidPriorityTrigger(agent.TriggerEvent{Kind: "budget", Detail: detail})
}

// NotifyGoalGap wakes the planner because an open goal has had no productive
// live branch for a while (see Engine.sweepStarvingGoals). Deliberately not
// critical: goal state did not change, the goal just stopped moving — one
// debounced round is enough and this must never become a periodic heartbeat.
func (t *Task) NotifyGoalGap(detail string) {
	if t == nil || strings.TrimSpace(detail) == "" {
		return
	}
	t.notifyMidPriorityTrigger(agent.TriggerEvent{Kind: "goal_gap", Detail: detail})
}

// NotifyDriftCorrection wakes the planner because a capability goal keeps
// producing info/medium output instead of access/credential/foothold evidence.
// Like goal_gap this is a platform observation, not an operator message, so it
// is debounced rather than urgent.
func (t *Task) NotifyDriftCorrection(detail string) {
	if t == nil || strings.TrimSpace(detail) == "" {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "drift_correction", Detail: detail})
}

// NotifyFocusReview wakes the planner because a deepen focus outlived its
// lease. The engine keeps deepen (and the non-focus penalty) until the planner
// explicitly re-confirms or switches to explore.
func (t *Task) NotifyFocusReview(detail string) {
	if t == nil || strings.TrimSpace(detail) == "" {
		return
	}
	t.notifyMidPriorityTrigger(agent.TriggerEvent{Kind: "focus_review", Detail: detail})
}

// NotifyMidRunCheck wakes the event-driven planner with a low-noise advisory
// when a long-running worker has executed many tool calls with zero yielded
// facts/findings/loot and no active background scan. It never interrupts or
// steers the worker; planner decides whether to inspect via get_worker_output
// and either leave it running, steer_work, or kill_work.
func (t *Task) NotifyMidRunCheck(intentID int64, toolCalls int, summary string) {
	if t == nil || intentID <= 0 || toolCalls <= 0 {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{
		Kind:     "midrun_check",
		IntentID: intentID,
		Count:    toolCalls,
		Summary:  strings.TrimSpace(summary),
	})
}

// markDriftDirty records a worker settle/finding for the event-driven arm of the
// drift corrector. It is intentionally cheap and never blocks.
func (t *Task) markDriftDirty() {
	if t != nil {
		t.driftDirty.Store(true)
	}
}

// takeDriftDirty consumes the pending event flag exactly once.
func (t *Task) takeDriftDirty() bool {
	return t != nil && t.driftDirty.CompareAndSwap(true, false)
}

// NotifyFinding records that a worker reported a finding on intentID (summary),
// then wakes the planner immediately — so the round spells out which intent found what.
func (t *Task) NotifyFinding(intentID int64, summary string) {
	t.markDriftDirty()
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "finding", IntentID: intentID, Detail: summary})
}

// NotifyFindingConfirmed wakes the planner after an operator/retest moves a
// previously-unconfirmed finding into a confirmed-display state. The finding did
// not come from a worker intent, so there is no IntentID to attribute.
func (t *Task) NotifyFindingConfirmed(nodeID int64, summary string) {
	if t == nil {
		return
	}
	t.markDriftDirty()
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "finding", FactID: nodeID, Detail: summary})
}

// NotifyFact records a fact/contradiction/foothold/credential/capability/lead written by a worker.
// Critical signals wake immediately; routine mid-execution observations accumulate
// without timers and flush on worker settlement, breakthroughs, or idle slots.
func (t *Task) NotifyFact(kind string, intentID, factID int64, summary string, assetIDs []int64) {
	if strings.TrimSpace(kind) == "" {
		kind = "fact"
	}
	if kind == "candidate_finding" {
		// Candidate findings are not confirmed outcomes: buffer them with the
		// low-priority stream so they reach the next planning round without
		// immediately pulling focus/attention away from the goal.
		t.trigMu.Lock()
		t.pendingCandidateCount++
		t.pendingCandidateRefs = append(t.pendingCandidateRefs, agent.TriggerEvent{
			Kind: "candidate_finding", IntentID: intentID, FactID: factID,
			Summary: clipTriggerSummary(summary), AssetIDs: append([]int64(nil), assetIDs...),
		})
		if len(t.pendingCandidateRefs) > 10 {
			t.pendingCandidateRefs = t.pendingCandidateRefs[len(t.pendingCandidateRefs)-10:]
		}
		t.trigMu.Unlock()
		return
	}
	if kind == "fact" {
		wake := false
		t.trigMu.Lock()
		// 普通事实纯粹做事件合批，不再启动 45s 定时器按时钟唤醒；等到 worker 收尾、
		// 突破事件或队列空闲时随 drainTriggers / FlushPendingOnIdle 一次性带出。
		t.pendingFactCount++
		t.pendingFactSummary = summary
		ref := agent.TriggerFactRef{IntentID: intentID, FactID: factID, Summary: clipTriggerSummary(summary), AssetIDs: append([]int64(nil), assetIDs...)}
		t.pendingFactRefs = append(t.pendingFactRefs, ref)
		if t.pendingFactCount >= lowPriorityFactBatch {
			changed := t.flushLowPriorityLocked()
			running := int(t.runningHint.Load())
			claimable := int(t.claimableHint.Load())
			workers := int(t.workerCapHint.Load())
			if workers <= 0 {
				workers = 4
			}
			pipelineBusy := claimable >= max(6, workers*2) || (running > 0 && running+claimable >= workers)
			wake = changed && !(running > 0 && pipelineBusy)
		}
		t.trigMu.Unlock()
		if wake {
			t.Notify()
		}
		return
	}
	ev := agent.TriggerEvent{
		Kind: kind, IntentID: intentID, FactID: factID, Summary: summary, AssetIDs: append([]int64(nil), assetIDs...),
	}
	if isCriticalTriggerKind(kind) {
		t.NotifyObserver()
		t.notifyImmediateTrigger(ev)
		return
	}
	t.notifyMidPriorityTrigger(ev)
}

// NotifyRaceWon records the single race resolution event and kicks both loops:
// the planner should refocus (one sibling hypothesis just proved itself), and the
// worker dispatcher should recycle the cancelled slots immediately.
func (t *Task) NotifyRaceWon(o pgdb.RaceOutcome) {
	if t == nil || o.WinnerIntentID <= 0 {
		return
	}
	detail := fmt.Sprintf("赛马组 %q 已决出：意图 #%d 先产出证据，取消同组 %d 条分支",
		o.Group, o.WinnerIntentID, len(o.Losers))
	t.notifyImmediateTrigger(agent.TriggerEvent{
		Kind: "race_won", IntentID: o.WinnerIntentID, FactID: o.WinnerNodeID,
		Detail: detail, Summary: detail,
	})
	t.NotifyWorkers()
}

// NotifyWake reports intents whose payload.requires were just satisfied by a
// fact/loot write (HoloCell 孢子唤醒). The intents are already back in state
// 'open' (the flip committed with the evidence); this queues one mid-priority
// trigger per wake so the planner sees the reactivated branches, and kicks the
// worker dispatcher so they can be claimed without waiting for the next tick.
func (t *Task) NotifyWake(wokenIntentIDs []int64, causeNodeID int64) {
	if t == nil || len(wokenIntentIDs) == 0 {
		return
	}
	for _, id := range wokenIntentIDs {
		t.notifyMidPriorityTrigger(agent.TriggerEvent{
			Kind: "wake", IntentID: id, FactID: causeNodeID,
			Summary: fmt.Sprintf("休眠意图 #%d 的前置已满足，已转回待领", id),
		})
	}
	t.NotifyWorkers()
}

// NotifyAsset records newly registered/updated assets without arming wall-clock timers.
// Batches flush automatically on worker settlement, breakthroughs, or idle capacity.
func (t *Task) NotifyAsset(summary string) {
	if strings.TrimSpace(summary) == "" {
		summary = "资产图发生变化"
	}
	wake := false
	t.trigMu.Lock()
	t.pendingAssetCount++
	t.pendingAssetSummary = summary
	if t.pendingAssetCount >= lowPriorityAssetBatch {
		changed := t.flushLowPriorityLocked()
		running := int(t.runningHint.Load())
		claimable := int(t.claimableHint.Load())
		workers := int(t.workerCapHint.Load())
		if workers <= 0 {
			workers = 4
		}
		pipelineBusy := claimable >= max(6, workers*2) || (running > 0 && running+claimable >= workers)
		wake = changed && !(running > 0 && pipelineBusy)
	}
	t.trigMu.Unlock()
	if wake {
		t.Notify()
	}
}

// NotifyUserAsset records explicit operator/API task-asset changes and wakes immediately.
func (t *Task) NotifyUserAsset(summary string) {
	if strings.TrimSpace(summary) == "" {
		summary = "操作者更新了任务资产范围"
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "asset", Summary: summary})
}

// NotifyAttackChainHint attaches an automatic continuation note after high/critical findings.
// If a finding trigger is already queued or workers are already running/queued to process it,
// attach without triggering a redundant second planner round.
func (t *Task) NotifyAttackChainHint(detail string) {
	detail = strings.TrimSpace(detail)
	if t == nil || detail == "" {
		return
	}
	t.trigMu.Lock()
	hasFinding := false
	for _, ev := range t.pendingTriggers {
		if ev.Kind == "finding" {
			hasFinding = true
			break
		}
	}
	t.appendTriggerLocked(agent.TriggerEvent{Kind: "attack_chain_hint", Detail: detail})
	wake := !hasFinding && t.runningHint.Load() == 0 && t.claimableHint.Load() == 0
	t.trigMu.Unlock()
	if wake {
		t.Notify()
	}
}

// appendTriggerLocked appends one trigger under trigMu, keeping the newest
// maxPendingTriggers events, prioritizing human goals and actionable knowledge.
// Dropped events are counted and surfaced as a
// triggers_dropped notice on drain.
func (t *Task) appendTriggerLocked(ev agent.TriggerEvent) {
	if len(t.pendingTriggers) >= maxPendingTriggers {
		// Evict the oldest event of the lowest priority. A low-priority incoming
		// batch cannot displace an already queued human goal or capability.
		victim := 0
		for i := 1; i < len(t.pendingTriggers); i++ {
			if agent.TriggerPriority(t.pendingTriggers[i].Kind) < agent.TriggerPriority(t.pendingTriggers[victim].Kind) {
				victim = i
			}
		}
		t.pendingDropped++
		if agent.TriggerPriority(ev.Kind) < agent.TriggerPriority(t.pendingTriggers[victim].Kind) {
			return
		}
		copy(t.pendingTriggers[victim:], t.pendingTriggers[victim+1:])
		t.pendingTriggers = t.pendingTriggers[:len(t.pendingTriggers)-1]
	}
	t.pendingTriggers = append(t.pendingTriggers, ev)
}

// flushLowPriorityLocked materializes pending fact/asset batches into the trigger
// queue. Caller must hold trigMu. Returns true when at least one batch was added.
func (t *Task) flushLowPriorityLocked() bool {
	changed := false
	if t.pendingFactCount > 0 {
		t.appendTriggerLocked(agent.TriggerEvent{
			Kind: "facts_batch", Count: t.pendingFactCount, Summary: t.pendingFactSummary, Facts: t.pendingFactRefs,
		})
		t.pendingFactCount = 0
		t.pendingFactRefs = nil
		t.pendingFactSummary = ""
		changed = true
	}
	if t.pendingAssetCount > 0 {
		t.appendTriggerLocked(agent.TriggerEvent{
			Kind: "assets_batch", Count: t.pendingAssetCount, Summary: t.pendingAssetSummary,
		})
		t.pendingAssetCount = 0
		t.pendingAssetSummary = ""
		changed = true
	}
	if t.pendingCandidateCount > 0 {
		for _, ev := range t.pendingCandidateRefs {
			t.appendTriggerLocked(ev)
		}
		t.pendingCandidateCount = 0
		t.pendingCandidateRefs = nil
		changed = true
	}
	return changed
}

// flushLowPriority is the timer callback: batch first, then wake the planner once.
func (t *Task) flushLowPriority() {
	t.trigMu.Lock()
	changed := t.flushLowPriorityLocked()
	t.trigMu.Unlock()
	if changed {
		t.Notify()
	}
}

// NotifyGoal records that one OR MORE goals were added in a single set_goals call —
// by the human via the main agent — then wakes the planner, so the next round spells
// out "人新增了 N 个目标：…" instead of the planner having to spot new open goals in
// the overview. One call → one trigger event (set_goals 的一次批量算一条，不逐条刷屏).
// The event survives an early-returning terminal round (drain happens after the gate),
// so a set_goals that revives a done task still surfaces it once the task is running.
func (t *Task) NotifyGoal(texts []string) {
	if len(texts) == 0 {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "goal", Goals: texts})
}

// NotifyHint records that one OR MORE hints were added in a single add_hint call —
// by the human via the main agent, or by cross-task orchestration — then wakes the
// planner, so the next round is told "人新增了 N 条战略提示：…" and looks at them
// directly instead of having to spot the new hint folded into the graph overview.
// One call → one trigger event (a batched add_hint counts as one, not one per hint).
func (t *Task) NotifyHint(texts []string) {
	if len(texts) == 0 {
		return
	}
	t.NotifyObserver()
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "hint", Hints: texts})
}

// NotifyGoalDeleted records that the human deleted a goal (via 总览的目标管理), then
// wakes the planner so the next round spells out which goal was removed. The event
// survives an early-returning terminal round (drain happens after the gate).
func (t *Task) NotifyGoalDeleted(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "goal_deleted", Detail: text})
}

// NotifyGoalAbandoned records that the human abandoned a goal (via 总览的目标管理),
// then wakes the planner so the next round knows the goal no longer blocks completion
// and stops sending intents for it. Abandoning does NOT revive a finished task.
func (t *Task) NotifyGoalAbandoned(text, reason string) {
	text, reason = strings.TrimSpace(text), strings.TrimSpace(reason)
	if text == "" {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "goal_abandoned", Detail: reason, Summary: text})
}

// NotifyGoalEdited records that the human edited a goal (via 总览的目标管理), then wakes
// the planner so the next round spells out the old→new change. The event survives an
// early-returning terminal round (drain happens after the gate).
func (t *Task) NotifyGoalEdited(oldText, newText string) {
	oldText, newText = strings.TrimSpace(oldText), strings.TrimSpace(newText)
	if newText == "" {
		return
	}
	t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "goal_edited", OldGoal: oldText, NewGoal: newText})
}

// NotifyCancelled records that the human deleted intentID (reason = 删除原因), then
// wakes the planner so the next round spells out which intent was removed and why.
// summary is the intent's text captured before deletion — needed for hard delete,
// where the node is gone by the time the planner reads the trigger. Applies to both
// soft (state='deleted') and hard (physical cascade) delete.
func (t *Task) NotifyCancelled(intentID int64, summary, reason string) {
	if intentID > 0 {
		t.notifyImmediateTrigger(agent.TriggerEvent{Kind: "cancelled", IntentID: intentID, Summary: summary, Detail: reason})
		return
	}
	t.Notify()
}

// drainTriggers returns and clears the trigger events accumulated since the last round.
// restoreTriggers 把没消费掉的触发事件放回队列（规划失败时用）：它们是"哪个 work
// 完成了、找到了什么"的唯一线索；丢了的话下一轮 planner 只看到图变了，不知道是什么变了。
func (t *Task) restoreTriggers(ev []agent.TriggerEvent) {
	if len(ev) == 0 {
		return
	}
	t.trigMu.Lock()
	newer := t.pendingTriggers
	t.pendingTriggers = nil
	for _, event := range ev {
		t.appendTriggerLocked(event)
	}
	for _, event := range newer {
		t.appendTriggerLocked(event)
	}
	t.trigMu.Unlock()
}

func (t *Task) drainTriggers() []agent.TriggerEvent {
	t.trigMu.Lock()
	defer t.trigMu.Unlock()
	// 任何一轮 planner 都要先把合并窗口里的普通 fact/asset 冲刷出来，
	// 这样高价值事件触发时也不会把已积累的事实批次留到下一轮。
	t.flushLowPriorityLocked()
	t.midPriorityBatchCount = 0
	t.midPrioritySuppressed = false
	if t.pendingDropped > 0 {
		// 直接 append：这条通知本身不应再触发一次丢弃。
		t.pendingTriggers = append(t.pendingTriggers, agent.TriggerEvent{Kind: "triggers_dropped", Count: t.pendingDropped})
		t.pendingDropped = 0
	}
	ev := t.pendingTriggers
	t.pendingTriggers = nil
	return ev
}

func clipTriggerSummary(s string) string {
	r := []rune(s)
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}
