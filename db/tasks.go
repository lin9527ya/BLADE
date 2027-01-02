package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Task is a row in the task registry (1:1 with an exploration).
type Task struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"` // 可选任务名称;空=未命名
	CategoryID    *int64     `json:"category_id,omitempty"`
	CategoryName  string     `json:"category_name,omitempty"`
	Pinned        bool       `json:"pinned"`
	PinnedAt      *time.Time `json:"pinned_at,omitempty"`
	Description   string     `json:"description"`
	Goal          string     `json:"goal"`
	ExplorationID int64      `json:"exploration_id"`
	Status        string     `json:"status"`
	Paused        bool       `json:"paused"`
	PauseReason   string     `json:"pause_reason,omitempty"`
	Queued        bool       `json:"queued"`
	QueuedAt      *time.Time `json:"queued_at,omitempty"`
	QueueMode     string     `json:"queue_mode,omitempty"`
	// EgressGroup 是任务当前独占的出口组租约（空 = 未占用）。暂停/排队/终态会清空；
	// 运行中的任务重启后据此恢复绑定，避免重新按载入顺序洗牌。
	EgressGroup  string `json:"egress_group,omitempty"`
	LLMProfileID *int64 `json:"llm_profile_id,omitempty"`
	// Task-level ordered LLM chain. LLMProfileID remains the compatibility alias
	// for ActiveLLMProfileID while older API clients still send one profile id.
	LLMProfileIDs      []int64    `json:"llm_profile_ids,omitempty"`
	ActiveLLMProfileID *int64     `json:"active_llm_profile_id,omitempty"`
	LLMChainRevision   int64      `json:"-"`
	LLMFailoverState   string     `json:"llm_failover_state,omitempty"`
	LLMFailoverReason  string     `json:"llm_failover_reason,omitempty"`
	SourceTaskIDs      []int64    `json:"source_task_ids,omitempty"`
	CompanyIDs         []int64    `json:"company_ids,omitempty"`
	ParentRef          string     `json:"parent_ref,omitempty"` // 父任务 id(编排 spawn 记录;空=顶层)
	CreatedAt          time.Time  `json:"created_at"`
	CompletedAt        *time.Time `json:"completed_at,omitempty"` // 进入终态(done/failed/timeout)的时刻;非终态为 nil
	// 实际运行时长：已结算秒数 + 当前段起点（nil = 当前没有在计时）。
	ActiveRunSeconds    int64      `json:"active_run_seconds"`
	RunSegmentStartedAt *time.Time `json:"run_segment_started_at,omitempty"`
	// WorkerCount 是每任务并发覆盖（0 = 跟随全局 workers）。只在首次启动固化进
	// task_worker_slots，之后改它不影响已在跑的槽位。Remark 是任务备注（≤2000 字）。
	WorkerCount int    `json:"worker_count"`
	Remark      string `json:"remark"`
	// 任务级超时(见 docs/README.md「任务级超时与收尾」)。
	TimeoutSeconds int        `json:"timeout_seconds"`        // 0=不限时
	FirstRunAt     *time.Time `json:"first_run_at,omitempty"` // 首次真正开始运行的时刻(非 created_at);nil=尚未运行
	DeadlineAt     *time.Time `json:"deadline_at,omitempty"`  // = first_run_at + timeout_seconds;nil=不限或未运行
	// planner 心跳触发间隔(秒)：距上轮 plan 结束/任务开始满该值且期间无触发 → 触发一轮。
	// 下限=默认=300(5min)，低于一律抬到 300(在 CreateTask 归一)。见 docs/README.md「planner 触发」
	PlanHeartbeatSeconds int `json:"plan_heartbeat_seconds"`
	// CoverageEnabled 是「资产覆盖度功能」总开关(默认 true)。false 时：不计算/不展示测试
	// 覆盖度、不自动累积 task_scope(source=auto)、不给 agent 开放 add_task_scope/
	// list_untested_assets、态势里不注入 coverage 块(scope 字段仍保留)。company 关联
	// (task_scope kind=company)与此开关无关，永不受影响。见 db/task_scope.go。
	CoverageEnabled bool `json:"coverage_enabled"`
	// AssetScopePolicy 决定任务可测资产面：exact=明确登记主机；target=目标所属
	// 全资产（同根域 + 同公司跨根域 + 本任务发现/锚定）。默认 exact（旧任务），
	// 新任务由 CreateTask 默认 target。
	AssetScopePolicy        string          `json:"asset_scope_policy"`
	LootExecEnabled         bool            `json:"loot_exec_enabled"`
	CredentialAttemptBudget int             `json:"credential_attempt_budget"` // -1=继承全局；0=不限；>0=本任务预算
	AppMode                 string          `json:"app_mode"`                  // standard | mobile
	AppPlatform             string          `json:"app_platform,omitempty"`
	AppPackageName          string          `json:"app_package_name,omitempty"`
	AppSamplePaths          []string        `json:"app_sample_paths,omitempty"`
	AppManifestJSON         json.RawMessage `json:"app_manifest_json,omitempty"`
	MobileDeviceID          string          `json:"mobile_device_id,omitempty"`
	MobileProxyMode         string          `json:"mobile_proxy_mode,omitempty"`
	// Route A: task_mode ("coverage" | "reachability") and immutable top-level
	// goal_oracles JSON object used by Tier-0 zero-token Verifier.
	TaskMode    string          `json:"task_mode"`
	GoalOracles json.RawMessage `json:"goal_oracles,omitempty"`
}

// Task execution modes (Route A).
const (
	TaskModeCoverage     = "coverage"
	TaskModeReachability = "reachability"
)

// NormalizeTaskMode normalizes empty or unknown task modes to coverage.
func NormalizeTaskMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TaskModeReachability:
		return TaskModeReachability
	default:
		return TaskModeCoverage
	}
}

// TaskDeleteCascadeOptions controls optional task-linked database cleanup inside
// the same transaction as the task/exploration delete. All fields default to false.
type TaskDeleteCascadeOptions struct {
	DeleteAssets     bool
	DeleteFindings   bool
	DeleteLLMRecords bool
	DeleteAuditLogs  bool
}

// TaskDeleteResult reports optional related-data cleanup performed in the same
// transaction as the task/exploration delete.
type TaskDeleteResult struct {
	AssetsDeleted     int64
	AssetsDetached    int64
	FindingsDeleted   int64
	LLMRecordsDeleted int64
	AuditLogsDeleted  int64
}

// TaskDeletePreparation is produced inside the PostgreSQL deletion transaction
// after asset and anchor writers have been excluded. Prepare callbacks may use
// TrafficHosts to stage an external traffic deletion before PostgreSQL commits.
type TaskDeletePreparation struct {
	ExplorationID int64
	TrafficHosts  []string
}

// IsTerminal reports whether a task status is a terminal (finished) state.
// 单一真源，替换散落各处的 done/failed 硬编码判定。
// TerminalStatuses 是任务的全部终态。policy_blocked 是历史遗留终态（旧版本探索策略
// 停摆收尾），保留给已有任务与外部 API 兼容，当前代码不再写入该状态。
//
// failed 目前**没有自动写入点**，是保留态：平台把"没做成"分别归到 timeout /
// policy_blocked / paused+人工决定，而不是笼统地判失败；保留它是为了外部 API 与
// 历史数据能表达"任务运行失败"，以及给未来真正的不可恢复故障留出口。
var TerminalStatuses = []string{TaskStatusDone, TaskStatusFailed, TaskStatusTimeout, TaskStatusPolicyBlocked}

func IsTerminal(status string) bool {
	for _, t := range TerminalStatuses {
		if status == t {
			return true
		}
	}
	return false
}

// CreateTask creates an exploration + task in one transaction and returns the task.
// timeoutSeconds is the task-level wall-clock budget (0 = 不限时); deadline_at is
// stamped later at first real run (see engine), not here.
// MinPlanHeartbeatSeconds 是 planner 心跳间隔的下限 = 默认 = 5min。
//
// 为什么是 5 分钟而不是 10 分钟：心跳是「没有任何事件时的兜底巡检」，而 provider 的
// 提示缓存约 5 分钟过期。心跳间隔等于 10 分钟时，纯心跳唤醒的规划轮必然从冷缓存开始
// （实测 planner 轮首命中率只有 40%，其中一大半是这类冷启动）。5 分钟正好落在缓存
// 窗口内，既不打爆 planner（默认值本身就是兜底频率），也让兜底轮能吃上前缀缓存。
const MinPlanHeartbeatSeconds = 300

// MaxTaskSourceCount bounds the amount of live inherited context one task can
// pull into every planner/main-agent prompt. Inheritance is intentionally direct
// only; keeping the fan-in bounded also prevents a single create request from
// multiplying graph and asset-context queries without limit.
const MaxTaskSourceCount = 8

// MaxTaskCompanyCount bounds the number of company asset scopes attached to a
// task. Company scopes are prompt context, and their currently attributed
// assets are snapshotted into the task at creation time.
const MaxTaskCompanyCount = 32

const taskCompanyAssetSource = "company"

var (
	ErrTaskCompanyIDsInvalid = errors.New("invalid task company ids")
	ErrTaskCompanyNotFound   = errors.New("task company not found")
)

// NormalizeTaskCompanyIDs validates IDs and removes duplicates while retaining
// the user's first-seen order.
func NormalizeTaskCompanyIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	seen := make(map[int64]struct{}, min(len(ids), MaxTaskCompanyCount))
	normalized := make([]int64, 0, min(len(ids), MaxTaskCompanyCount))
	for _, id := range ids {
		if id <= 0 {
			return nil, fmt.Errorf("%w: company id must be positive", ErrTaskCompanyIDsInvalid)
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		normalized = append(normalized, id)
		if len(normalized) > MaxTaskCompanyCount {
			return nil, fmt.Errorf("%w: got more than %d unique companies", ErrTaskCompanyIDsInvalid, MaxTaskCompanyCount)
		}
	}
	return normalized, nil
}

func normalizeHeartbeat(sec int) int {
	if sec < MinPlanHeartbeatSeconds {
		return MinPlanHeartbeatSeconds
	}
	return sec
}

func (d *DB) CreateTask(description, goal string, llmProfileID *int64, timeoutSeconds, planHeartbeatSeconds int) (*Task, error) {
	var ids []int64
	if llmProfileID != nil {
		ids = []int64{*llmProfileID}
	}
	return d.CreateTaskWithOptions(description, goal, TaskCreateOptions{
		LLMProfileIDs: ids, TimeoutSeconds: timeoutSeconds, PlanHeartbeatSeconds: planHeartbeatSeconds,
	})
}

// TaskCreateOptions contains the task data that must be committed atomically
// with the task/exploration row.
type TaskCreateOptions struct {
	Name                 string // 可选任务名称;空=未命名
	CategoryID           *int64
	SourceTaskIDs        []int64
	CompanyIDs           []int64
	LLMProfileIDs        []int64
	TimeoutSeconds       int
	PlanHeartbeatSeconds int
	// CoverageEnabled 是「资产覆盖度功能」开关;nil=默认开(true)，让不关心该开关的创建
	// 路径(编排 spawn、老 API)沿用原行为。仅 web 创建任务时可显式传 false 关闭。
	CoverageEnabled *bool
	// InterceptRules 是任务级资产拦截规则,创建时随任务在同一事务内写入 task_intercept_rules。
	InterceptRules []TaskInterceptRuleInput
	// WorkerCount 是每任务并发覆盖（0 = 跟随全局 workers，上限 MaxTaskWorkerCount）。
	// 只在任务首次启动时固化进 task_worker_slots。
	WorkerCount int
	// Remark 是任务备注（≤ MaxTaskRemarkRunes 字），给操作者自己记上下文用。
	Remark string
	// AssetScopePolicy 空=target（新任务默认）；exact 保留旧行为。
	AssetScopePolicy string
	// LootExecEnabled 是任务级后渗透执行 opt-in；默认 false，开启后仍走安全门。
	LootExecEnabled bool
	// CredentialAttemptBudget 是任务级凭据尝试预算/30分钟：nil=继承全局，0=不限。
	CredentialAttemptBudget *int
	AppMode                 string
	AppPlatform             string
	AppPackageName          string
	AppSamplePaths          []string
	AppManifestJSON         json.RawMessage
	MobileDeviceID          string
	MobileProxyMode         string
	TaskMode                string
	GoalOracles             json.RawMessage
}

// MaxTaskWorkerCount 是每任务并发覆盖的硬上限。
const MaxTaskWorkerCount = 50

// MaxTaskRemarkRunes 是任务备注的字数上限（与任务模板共用）。
const MaxTaskRemarkRunes = 2000

// 资产范围策略：exact=只测明确登记的主机；target=目标所属全资产
// （同 eTLD+1、同公司跨根域、本任务发现/锚定资产）。
const (
	AssetScopePolicyExact  = "exact"
	AssetScopePolicyTarget = "target"
)

// NormalizeAssetScopePolicy 把空值/非法值收敛到 DB 的安全默认 exact。
func NormalizeAssetScopePolicy(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case AssetScopePolicyTarget:
		return AssetScopePolicyTarget
	case AssetScopePolicyExact, "":
		return AssetScopePolicyExact
	}
	return AssetScopePolicyExact
}

// ValidateAssetScopePolicy 用于 API 显式输入校验（空视为合法，由调用方默认）。
func ValidateAssetScopePolicy(p string) error {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", AssetScopePolicyExact, AssetScopePolicyTarget:
		return nil
	}
	return fmt.Errorf("asset_scope_policy 必须是 exact 或 target")
}

// normalizeWorkerCount 把负数覆盖归零（0 就是"跟随全局"）。
func normalizeWorkerCount(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

// ValidateWorkerCount 校验每任务并发覆盖的上限。
func ValidateWorkerCount(n int) error {
	if n > MaxTaskWorkerCount {
		return fmt.Errorf("worker_count 不能超过 %d（0 = 跟随全局）", MaxTaskWorkerCount)
	}
	return nil
}

// CreateTaskWithOptions creates an exploration, task, direct source relations,
// and the ordered task LLM chain in one transaction.
func (d *DB) CreateTaskWithOptions(description, goal string, opts TaskCreateOptions) (*Task, error) {
	// Keep pure validation before Begin: an oversized request must not consume a
	// pool connection or open a transaction.
	if len(opts.SourceTaskIDs) > MaxTaskSourceCount {
		return nil, fmt.Errorf("too many source tasks: got %d, maximum is %d", len(opts.SourceTaskIDs), MaxTaskSourceCount)
	}
	if _, err := NormalizeTaskCompanyIDs(opts.CompanyIDs); err != nil {
		return nil, err
	}
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t, err := createTaskWithOptionsTx(tx, description, goal, opts)
	if err != nil {
		return nil, err
	}
	return t, tx.Commit()
}

func createTaskWithOptionsTx(tx *sql.Tx, description, goal string, opts TaskCreateOptions) (*Task, error) {
	if len(opts.SourceTaskIDs) > MaxTaskSourceCount {
		return nil, fmt.Errorf("too many source tasks: got %d, maximum is %d", len(opts.SourceTaskIDs), MaxTaskSourceCount)
	}
	companyIDs, err := NormalizeTaskCompanyIDs(opts.CompanyIDs)
	if err != nil {
		return nil, err
	}
	opts.CompanyIDs = companyIDs
	var expID int64
	if err := tx.QueryRow(`INSERT INTO explorations(description, goal) VALUES ($1,$2) RETURNING id`, description, goal).Scan(&expID); err != nil {
		return nil, err
	}
	// origin fact: the exploration graph's root, a KindFact node (state='origin')
	// holding the original task description. Intents/findings descend from it;
	// goals deliberately do NOT: a goal starts unconnected and only receives an
	// evidence --proves--> goal edge when it is actually met. The seeded target
	// asset is anchored to it as lineage (the asset graph is global and shared,
	// not isolated per task). Being a fact (not a special 'begin' kind) lets every
	// intent uniformly connect to a fact node, including the first ones.
	originPayload, _ := json.Marshal(map[string]any{
		"summary":     "任务起点：" + description + "；目标：" + goal,
		"description": description,
		"goal":        goal,
	})
	if _, err := tx.Exec(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1, 'fact', $2, 0, 'origin', 'system')`, expID, string(originPayload)); err != nil {
		return nil, err
	}
	if opts.TimeoutSeconds < 0 {
		opts.TimeoutSeconds = 0
	}
	opts.WorkerCount = normalizeWorkerCount(opts.WorkerCount)
	if err := ValidateWorkerCount(opts.WorkerCount); err != nil {
		return nil, err
	}
	opts.Remark = strings.TrimSpace(opts.Remark)
	if utf8.RuneCountInString(opts.Remark) > MaxTaskRemarkRunes {
		return nil, fmt.Errorf("任务备注最多 %d 个字符", MaxTaskRemarkRunes)
	}
	opts.PlanHeartbeatSeconds = normalizeHeartbeat(opts.PlanHeartbeatSeconds)
	coverageEnabled := opts.CoverageEnabled == nil || *opts.CoverageEnabled
	var categoryName string
	if opts.CategoryID != nil {
		if *opts.CategoryID <= 0 {
			return nil, fmt.Errorf("%w: category id must be positive", ErrTaskCategoryInvalid)
		}
		if err := tx.QueryRow(`SELECT name FROM task_categories WHERE id=$1`, *opts.CategoryID).Scan(&categoryName); err != nil {
			if err == sql.ErrNoRows {
				return nil, ErrTaskCategoryNotFound
			}
			return nil, err
		}
	}
	var active *int64
	if len(opts.LLMProfileIDs) > 0 {
		id := opts.LLMProfileIDs[0]
		active = &id
	}
	policy := strings.ToLower(strings.TrimSpace(opts.AssetScopePolicy))
	if policy == "" {
		policy = AssetScopePolicyTarget
	}
	policy = NormalizeAssetScopePolicy(policy)
	credentialBudget := -1
	if opts.CredentialAttemptBudget != nil {
		credentialBudget = *opts.CredentialAttemptBudget
		if credentialBudget < -1 {
			credentialBudget = -1
		}
	}
	appMode := strings.ToLower(strings.TrimSpace(opts.AppMode))
	if appMode != "mobile" {
		appMode = "standard"
	}
	mobileProxyMode := normalizeMobileProxyMode(opts.MobileProxyMode)
	samplePathsRaw, _ := json.Marshal(opts.AppSamplePaths)
	if len(opts.AppSamplePaths) == 0 {
		samplePathsRaw = []byte("[]")
	}
	manifestRaw := opts.AppManifestJSON
	if len(manifestRaw) == 0 {
		manifestRaw = json.RawMessage(`{}`)
	}
	mobileDev := strings.TrimPrefix(strings.TrimSpace(opts.MobileDeviceID), "adb:")
	taskMode := NormalizeTaskMode(opts.TaskMode)
	oraclesRaw := opts.GoalOracles
	if len(oraclesRaw) == 0 {
		oraclesRaw = json.RawMessage(`{}`)
	}

	t := &Task{
		Name: opts.Name, CategoryID: opts.CategoryID, CategoryName: categoryName,
		Description: description, Goal: goal, ExplorationID: expID,
		LLMProfileID: active, ActiveLLMProfileID: active,
		LLMProfileIDs:  append([]int64(nil), opts.LLMProfileIDs...),
		SourceTaskIDs:  append([]int64(nil), opts.SourceTaskIDs...),
		CompanyIDs:     append([]int64(nil), opts.CompanyIDs...),
		TimeoutSeconds: opts.TimeoutSeconds, PlanHeartbeatSeconds: opts.PlanHeartbeatSeconds,
		CoverageEnabled: coverageEnabled, AssetScopePolicy: policy,
		LootExecEnabled:         opts.LootExecEnabled,
		CredentialAttemptBudget: credentialBudget,
		AppMode:                 appMode,
		AppPlatform:             strings.TrimSpace(opts.AppPlatform),
		AppPackageName:          strings.TrimSpace(opts.AppPackageName),
		AppSamplePaths:          append([]string(nil), opts.AppSamplePaths...),
		AppManifestJSON:         manifestRaw,
		MobileDeviceID:          mobileDev,
		MobileProxyMode:         mobileProxyMode,
		TaskMode:                taskMode,
		GoalOracles:             oraclesRaw,
	}
	if err := tx.QueryRow(`
INSERT INTO tasks(name, category_id, description, goal, exploration_id, llm_profile_id, active_llm_profile_id, timeout_seconds, plan_heartbeat_seconds, coverage_enabled, worker_count, remark, asset_scope_policy, loot_exec_enabled, credential_attempt_budget, app_mode, app_platform, app_package_name, app_sample_paths, app_manifest_json, mobile_device_id, mobile_proxy_mode, task_mode, goal_oracles)
VALUES ($1,$2,$3,$4,$5,$6,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18::jsonb,$19::jsonb,$20,$21,$22,$23::jsonb)
RETURNING id, status, paused, created_at`, opts.Name, opts.CategoryID, description, goal, expID, active, opts.TimeoutSeconds, opts.PlanHeartbeatSeconds, coverageEnabled, opts.WorkerCount, opts.Remark, policy, opts.LootExecEnabled, credentialBudget, appMode, t.AppPlatform, t.AppPackageName, string(samplePathsRaw), string(manifestRaw), mobileDev, mobileProxyMode, taskMode, string(oraclesRaw)).Scan(&t.ID, &t.Status, &t.Paused, &t.CreatedAt); err != nil {
		return nil, err
	}
	t.WorkerCount, t.Remark = opts.WorkerCount, opts.Remark
	if err := insertTaskRelations(tx, t.ID, opts.SourceTaskIDs); err != nil {
		return nil, err
	}
	if err := insertTaskCompanies(tx, t.ID, opts.CompanyIDs); err != nil {
		return nil, err
	}
	if err := insertTaskLLMProfiles(tx, t.ID, opts.LLMProfileIDs); err != nil {
		return nil, err
	}
	if err := insertTaskInterceptRules(tx, t.ID, opts.InterceptRules); err != nil {
		return nil, err
	}
	if len(opts.LLMProfileIDs) == 0 {
		t.LLMFailoverState = "default"
	} else {
		t.LLMFailoverState = "ready"
	}
	return t, nil
}

func insertTaskCompanies(tx *sql.Tx, taskID int64, companyIDs []int64) error {
	if len(companyIDs) == 0 {
		return nil
	}
	// Company scope edits rebuild assets.company_id. Serialize the creation-time
	// snapshot with those edits so the task sees one committed attribution state.
	if err := lockCompanyScopeMutation(tx); err != nil {
		return err
	}
	var inserted int
	err := tx.QueryRow(`
WITH requested(company_id, position) AS (
    SELECT company_id, position
    FROM unnest($2::bigint[]) WITH ORDINALITY AS requested(company_id, position)
), inserted AS (
    INSERT INTO task_scope(task_id, kind, company_id, source, reason)
    SELECT $1, 'company', companies.id, 'manual', '任务创建时关联企业'
    FROM requested
    JOIN companies ON companies.id=requested.company_id
    ORDER BY requested.position
    RETURNING company_id
)
SELECT count(*) FROM inserted`, taskID, companyIDs).Scan(&inserted)
	if err != nil {
		return err
	}
	if inserted != len(companyIDs) {
		return fmt.Errorf("%w: one or more companies do not exist", ErrTaskCompanyNotFound)
	}

	// Updating task_ids fires sync_task_asset_links, which first creates generic
	// source rows. The provenance upsert must therefore run afterwards so the
	// company name and creation-time reason remain visible to operators.
	if _, err := tx.Exec(`
UPDATE assets
SET task_ids=CASE
    WHEN $1=ANY(task_ids) THEN task_ids
    ELSE array_append(task_ids, $1)
END
WHERE company_id=ANY($2::bigint[])`, taskID, companyIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(`
INSERT INTO task_asset_links(task_id, asset_id, source, source_summary)
SELECT $1, asset.id, $3, '任务创建时关联企业：' || company.name
FROM assets asset
JOIN companies company ON company.id=asset.company_id
WHERE asset.company_id=ANY($2::bigint[])
  AND $1=ANY(asset.task_ids)
ON CONFLICT (task_id, asset_id) DO UPDATE
SET source=EXCLUDED.source,
    source_summary=EXCLUDED.source_summary,
    source_node_id=NULL`, taskID, companyIDs, taskCompanyAssetSource); err != nil {
		return err
	}
	return nil
}

func insertTaskRelations(tx *sql.Tx, taskID int64, sourceIDs []int64) error {
	seen := map[int64]bool{}
	for _, sourceID := range sourceIDs {
		if sourceID <= 0 || sourceID == taskID || seen[sourceID] {
			return fmt.Errorf("invalid or duplicate source task id %d", sourceID)
		}
		seen[sourceID] = true
		res, err := tx.Exec(`INSERT INTO task_relations(task_id, source_task_id)
SELECT $1, id FROM tasks WHERE id=$2 AND deleted_at IS NULL`, taskID, sourceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("source task %d not found", sourceID)
		}
	}
	return nil
}

func insertTaskLLMProfiles(tx *sql.Tx, taskID int64, profileIDs []int64) error {
	seen := map[int64]bool{}
	for position, profileID := range profileIDs {
		if profileID <= 0 || seen[profileID] {
			return fmt.Errorf("invalid or duplicate LLM profile id %d", profileID)
		}
		seen[profileID] = true
		if _, err := tx.Exec(`INSERT INTO task_llm_profiles(task_id, profile_id, position) VALUES ($1,$2,$3)`, taskID, profileID, position); err != nil {
			return err
		}
	}
	return nil
}

const taskCols = `id, COALESCE(name,''), category_id,
COALESCE((SELECT category.name FROM task_categories category WHERE category.id=tasks.category_id),''),
description, goal, exploration_id, status, paused, COALESCE(pause_reason,''), queued, queued_at, COALESCE(queue_mode,''), COALESCE(egress_group,''), llm_profile_id, active_llm_profile_id, COALESCE(parent_ref,''), pinned_at, created_at, completed_at, COALESCE(timeout_seconds,0), COALESCE(plan_heartbeat_seconds,300), COALESCE(coverage_enabled,true), first_run_at, deadline_at, active_run_seconds, run_segment_started_at, COALESCE(worker_count,0), COALESCE(remark,''), COALESCE(asset_scope_policy,'exact'), COALESCE(loot_exec_enabled,false), COALESCE(credential_attempt_budget,-1), COALESCE(app_mode,'standard'), COALESCE(app_platform,''), COALESCE(app_package_name,''), COALESCE(app_sample_paths,'[]'::jsonb), COALESCE(app_manifest_json,'{}'::jsonb), COALESCE(mobile_device_id,''), COALESCE(mobile_proxy_mode,'usb_reverse'), COALESCE(task_mode,'coverage'), COALESCE(goal_oracles,'{}'::jsonb)`

func scanTask(sc interface{ Scan(...any) error }) (*Task, error) {
	var t Task
	var sampleRaw, manRaw, oraclesRaw []byte
	if err := sc.Scan(&t.ID, &t.Name, &t.CategoryID, &t.CategoryName, &t.Description, &t.Goal, &t.ExplorationID, &t.Status, &t.Paused, &t.PauseReason, &t.Queued, &t.QueuedAt, &t.QueueMode, &t.EgressGroup, &t.LLMProfileID, &t.ActiveLLMProfileID, &t.ParentRef, &t.PinnedAt, &t.CreatedAt, &t.CompletedAt, &t.TimeoutSeconds, &t.PlanHeartbeatSeconds, &t.CoverageEnabled, &t.FirstRunAt, &t.DeadlineAt, &t.ActiveRunSeconds, &t.RunSegmentStartedAt, &t.WorkerCount, &t.Remark, &t.AssetScopePolicy, &t.LootExecEnabled, &t.CredentialAttemptBudget, &t.AppMode, &t.AppPlatform, &t.AppPackageName, &sampleRaw, &manRaw, &t.MobileDeviceID, &t.MobileProxyMode, &t.TaskMode, &oraclesRaw); err != nil {
		return nil, err
	}
	if len(sampleRaw) > 0 {
		_ = json.Unmarshal(sampleRaw, &t.AppSamplePaths)
	}
	if len(manRaw) > 0 {
		t.AppManifestJSON = json.RawMessage(manRaw)
	}
	t.TaskMode = NormalizeTaskMode(t.TaskMode)
	if len(oraclesRaw) > 0 {
		t.GoalOracles = json.RawMessage(oraclesRaw)
	}
	t.Pinned = t.PinnedAt != nil
	return &t, nil
}

// GetTaskGoalOracles returns the immutable top-level goal_oracles JSON configured
// for taskID (empty byte slice when none is set).
func (d *DB) GetTaskGoalOracles(ctx context.Context, taskID int64) ([]byte, error) {
	if taskID <= 0 {
		return nil, nil
	}
	var raw []byte
	err := d.QueryRowContext(ctx, `SELECT COALESCE(goal_oracles, '{}'::jsonb) FROM tasks WHERE id=$1 AND deleted_at IS NULL`, taskID).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return raw, err
}

// SetTaskGoalOracles stores task-level immutable goal_oracles JSON (operator-side only).
func (d *DB) SetTaskGoalOracles(taskID int64, raw json.RawMessage) error {
	if taskID <= 0 {
		return fmt.Errorf("invalid task id")
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	_, err := d.Exec(`UPDATE tasks SET goal_oracles=$2::jsonb WHERE id=$1 AND deleted_at IS NULL`, taskID, string(raw))
	return err
}

// GetTaskMode returns the normalized Route A task_mode ("coverage" | "reachability").
func (d *DB) GetTaskMode(taskID int64) (string, error) {
	if taskID <= 0 {
		return TaskModeCoverage, nil
	}
	var mode string
	err := d.QueryRow(`SELECT COALESCE(task_mode,'coverage') FROM tasks WHERE id=$1 AND deleted_at IS NULL`, taskID).Scan(&mode)
	if err == sql.ErrNoRows {
		return TaskModeCoverage, nil
	}
	if err != nil {
		return TaskModeCoverage, err
	}
	return NormalizeTaskMode(mode), nil
}

// SetParentRef records a task's parent task id (编排 agent spawn_task 关联).
func (d *DB) SetParentRef(id int64, parentRef string) error {
	_, err := d.Exec(`UPDATE tasks SET parent_ref=NULLIF($2,'') WHERE id=$1`, id, parentRef)
	return err
}

// ListTasks returns alive tasks with pinned tasks first, then newest ids.
func (d *DB) ListTasks() ([]*Task, error) {
	// id 是 BIGSERIAL，同一时刻创建的任务也有稳定且唯一的顺序。
	rows, err := d.Query(`SELECT ` + taskCols + ` FROM tasks WHERE deleted_at IS NULL
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := d.hydrateTasksContext(out); err != nil {
		return nil, err
	}
	return out, nil
}

// TaskPatch updates task list metadata without changing execution state.
type TaskPatch struct {
	Name                    *string
	Pinned                  *bool
	Remark                  *string
	LootExecEnabled         *bool
	CredentialAttemptBudget *int
	WorkerCount             *int
}

// UpdateTask applies a partial task name/pin mutation and returns the updated row.
// Re-pinning an already pinned task preserves its original position.
func (d *DB) UpdateTask(id int64, patch TaskPatch) (*Task, error) {
	if patch.WorkerCount != nil && (*patch.WorkerCount < 0 || *patch.WorkerCount > MaxTaskWorkerCount) {
		return nil, fmt.Errorf("worker_count 必须在 0-%d 之间（0 = 跟随全局）", MaxTaskWorkerCount)
	}
	task, err := scanTask(d.QueryRow(`UPDATE tasks SET
	name = CASE WHEN $2::boolean THEN $3 ELSE name END,
	pinned_at = CASE
		WHEN $4::boolean IS NULL THEN pinned_at
		WHEN $4::boolean THEN COALESCE(pinned_at, now())
		ELSE NULL
	END,
	remark = CASE WHEN $5::boolean THEN $6 ELSE remark END,
	loot_exec_enabled = CASE WHEN $7::boolean THEN $8 ELSE loot_exec_enabled END,
	credential_attempt_budget = CASE WHEN $9::boolean THEN $10 ELSE credential_attempt_budget END,
	worker_count = CASE WHEN $11::boolean THEN $12 ELSE worker_count END
WHERE id=$1 AND deleted_at IS NULL
RETURNING `+taskCols, id, patch.Name != nil, patch.Name, patch.Pinned, patch.Remark != nil, patch.Remark,
		patch.LootExecEnabled != nil, patch.LootExecEnabled,
		patch.CredentialAttemptBudget != nil, patch.CredentialAttemptBudget,
		patch.WorkerCount != nil, patch.WorkerCount))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return task, nil
}

// GetTask returns one alive task (nil if not found/deleted).
func (d *DB) GetTask(id int64) (*Task, error) {
	t, err := scanTask(d.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id=$1 AND deleted_at IS NULL`, id))
	if err != nil {
		if err.Error() == "sql: no rows in result set" {
			return nil, nil
		}
		return nil, err
	}
	if err := d.hydrateTaskContext(t); err != nil {
		return nil, err
	}
	return t, nil
}

// SetPaused persists a task's paused flag. Pausing also releases the exclusive
// egress-group lease so an idle task cannot keep a node-pool slot.
func (d *DB) SetPaused(id int64, paused bool) error {
	_, err := d.Exec(`UPDATE tasks SET paused=$1,
		pause_reason=CASE WHEN $1 THEN pause_reason ELSE '' END,
		egress_group=CASE WHEN $1 THEN '' ELSE egress_group END
		WHERE id=$2`, paused, id)
	return err
}

// SetTaskEgressGroup persists the task's exclusive egress-group lease. Empty
// releases it. The server serializes claims; this is the durable mirror used to
// restore the task -> group bindings after a restart.
func (d *DB) SetTaskEgressGroup(id int64, group string) error {
	_, err := d.Exec(`UPDATE tasks SET egress_group=$2 WHERE id=$1`, id, strings.TrimSpace(group))
	return err
}

// Enqueue places a task at the tail of the persistent admission queue. Repeating
// the operation while it is already queued keeps its original FIFO position.
func (d *DB) Enqueue(id int64, mode string) error {
	if mode != "bootstrap" && mode != "resume" {
		return fmt.Errorf("invalid queue mode %q", mode)
	}
	_, err := d.Exec(`UPDATE tasks
SET queued=true,
    queued_at=CASE WHEN queued THEN COALESCE(queued_at, now()) ELSE now() END,
    queue_mode=CASE
        WHEN queue_mode='bootstrap' OR $2='bootstrap' THEN 'bootstrap'
        ELSE 'resume'
    END
WHERE id=$1`, id, mode)
	return err
}

// Dequeue removes the concurrency hold. clearMode is false when a user pauses a
// queued task, preserving whether its next admission must bootstrap or resume.
func (d *DB) Dequeue(id int64, clearMode bool) error {
	_, err := d.Exec(`UPDATE tasks
SET queued=false,
    queued_at=NULL,
    queue_mode=CASE WHEN $2 THEN '' ELSE queue_mode END
WHERE id=$1`, id, clearMode)
	return err
}

// SetQueued is the compatibility helper used by older callers and tests. New
// scheduling code should use Enqueue/Dequeue so FIFO metadata is explicit.
func (d *DB) SetQueued(id int64, queued bool) error {
	if queued {
		return d.Enqueue(id, "bootstrap")
	}
	return d.Dequeue(id, true)
}

// StartTaskRunSegment 开始一段运行计时。幂等：已有段时保留原起点。
// 暂停/排队/终态/已删除的任务不开新段——它们的"没在跑"是事实，不是要补记的时间。
func (d *DB) StartTaskRunSegment(id int64) error {
	_, err := d.Exec(`UPDATE tasks
SET run_segment_started_at=COALESCE(run_segment_started_at, now())
WHERE id=$1 AND deleted_at IS NULL AND status IN ('created','running') AND NOT paused AND NOT queued`, id)
	return err
}

// FinalizeTaskRunSegment 把当前段折进 active_run_seconds 并清空起点。
// 没有起点时是无害空操作，所以暂停/终态路径可以无脑调用。
func (d *DB) FinalizeTaskRunSegment(id int64) error {
	_, err := d.Exec(`UPDATE tasks
SET active_run_seconds=active_run_seconds + GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (now() - run_segment_started_at)))::bigint),
    run_segment_started_at=NULL
WHERE id=$1 AND run_segment_started_at IS NOT NULL`, id)
	return err
}

// RunSeconds 返回已结算的运行秒数与当前段起点（无段时 nil）。
func (d *DB) RunSeconds(id int64) (int64, *time.Time, error) {
	var active int64
	var started *time.Time
	err := d.QueryRow(`SELECT active_run_seconds, run_segment_started_at FROM tasks WHERE id=$1`, id).Scan(&active, &started)
	if err == sql.ErrNoRows {
		return 0, nil, nil
	}
	return active, started, err
}

// SetStatus updates a task's lifecycle status. Entering a terminal state
// (done/failed/timeout) stamps completed_at once (COALESCE keeps the first stamp
// stable); moving back to a non-terminal state clears it, so a re-run has no stale
// finish time.
func (d *DB) SetStatus(id int64, status string) error {
	_, err := d.Exec(`
UPDATE tasks
   SET status = $1,
       completed_at = CASE WHEN $1 IN `+TerminalStatusSQL()+` THEN COALESCE(completed_at, now()) ELSE NULL END,
       -- 进入终态时把当前运行段折进累计时长；离开终态（重跑）时不动累计值。
       active_run_seconds = CASE WHEN $1 IN `+TerminalStatusSQL()+` AND run_segment_started_at IS NOT NULL
                                 THEN active_run_seconds + GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (now() - run_segment_started_at)))::bigint)
                                 ELSE active_run_seconds END,
       run_segment_started_at = CASE WHEN $1 IN `+TerminalStatusSQL()+` THEN NULL ELSE run_segment_started_at END
 WHERE id = $2`, status, id)
	return err
}

// SetTerminalStatusGuarded sets a terminal status only when the task is NOT already
// terminal, so a completed↔timeout race resolves to the first writer (won=true).
// Returns won=false (no error) when another terminal status already stuck — the
// caller then leaves it alone. Non-terminal transitions / re-run still use SetStatus.
func (d *DB) SetTerminalStatusGuarded(id int64, status string) (won bool, err error) {
	won, _, err = d.setTerminalStatusGuarded(id, status, false, false)
	return won, err
}

// SetTerminalStatusGuardedWithPruned behaves like SetTerminalStatusGuarded, and
// when status=="done" atomically soft-deletes leftover non-cleanup open intents
// in the same transaction so subsequent task revivals do not re-claim stale work.
func (d *DB) SetTerminalStatusGuardedWithPruned(id int64, status string) (won bool, pruned []int64, err error) {
	return d.setTerminalStatusGuarded(id, status, false, status == "done")
}

// SetGoalsCompleteGuarded cannot complete a paused/deleted/queued task or one
// whose goal set acquired a new open goal during worker drain. When the task
// transitions to done, leftover non-cleanup open intents are atomically soft-deleted.
func (d *DB) SetGoalsCompleteGuarded(id int64) (bool, error) {
	won, _, err := d.setTerminalStatusGuarded(id, "done", true, true)
	return won, err
}

// SetGoalsCompleteGuardedWithPruned behaves like SetGoalsCompleteGuarded and also
// returns the intent IDs that were soft-deleted on completion.
func (d *DB) SetGoalsCompleteGuardedWithPruned(id int64) (won bool, pruned []int64, err error) {
	return d.setTerminalStatusGuarded(id, "done", true, true)
}

// SetGoallessDoneGuarded completes a task whose goals have already drained (or
// were never open) ONLY when it is not paused/queued/deleted AND still has no
// open goals and no open/running/paused intents, closing the TOCTOU window with
// concurrent addGoal / add_intent / pause.
func (d *DB) SetGoallessDoneGuarded(id int64) (bool, error) {
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var expID int64
	err = tx.QueryRow(`
UPDATE tasks
   SET status = 'done',
       completed_at = COALESCE(completed_at, now()),
       active_run_seconds = CASE WHEN run_segment_started_at IS NOT NULL
                                 THEN active_run_seconds + GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (now() - run_segment_started_at)))::bigint)
                                 ELSE active_run_seconds END,
       run_segment_started_at = NULL
 WHERE id = $1 AND status NOT IN `+TerminalStatusSQL()+`
   AND NOT paused AND NOT queued AND deleted_at IS NULL
   AND NOT EXISTS (SELECT 1 FROM exploration_nodes g WHERE g.exploration_id=tasks.exploration_id AND g.kind='goal' AND g.state='open')
   AND NOT EXISTS (SELECT 1 FROM exploration_nodes i WHERE i.exploration_id=tasks.exploration_id AND i.kind='intent' AND i.state IN ('open','running','paused','waiting'))
RETURNING COALESCE(exploration_id, 0)`, id).Scan(&expID)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (d *DB) setTerminalStatusGuarded(id int64, status string, goalsGuard, pruneOpen bool) (won bool, pruned []int64, err error) {
	tx, err := d.Begin()
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()

	var expID int64
	err = tx.QueryRow(`
UPDATE tasks
   SET status = $1,
       completed_at = COALESCE(completed_at, now()),
       active_run_seconds = CASE WHEN run_segment_started_at IS NOT NULL
                                 THEN active_run_seconds + GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (now() - run_segment_started_at)))::bigint)
                                 ELSE active_run_seconds END,
       run_segment_started_at = NULL
 WHERE id = $2 AND status NOT IN `+TerminalStatusSQL()+`
 AND (NOT $3::boolean OR (NOT paused AND NOT queued AND deleted_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM exploration_nodes g WHERE g.exploration_id=tasks.exploration_id AND g.kind='goal' AND g.state='open')))
RETURNING COALESCE(exploration_id, 0)`, status, id, goalsGuard).Scan(&expID)
	if err == sql.ErrNoRows {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if pruneOpen && status == "done" && expID > 0 {
		pruned, err = d.Exploration(expID).softDeletePendingNonCleanupIntentsTx(tx, GoalDoneIntentDeleteReason)
		if err != nil {
			return false, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, nil, err
	}
	return true, pruned, nil
}

// StampFirstRun records a task's first-real-run moment and computes its absolute
// deadline (= now + timeoutSeconds). Idempotent: only stamps when first_run_at is
// still NULL, so restarts / re-entries keep the original clock. timeoutSeconds<=0
// leaves deadline_at NULL (不限时). Returns the resulting deadline (nil = 不限/未变).
func (d *DB) StampFirstRun(id int64, timeoutSeconds int) (*time.Time, error) {
	var deadline *time.Time
	err := d.QueryRow(`
UPDATE tasks
   SET first_run_at = COALESCE(first_run_at, now()),
       deadline_at  = CASE
           WHEN first_run_at IS NOT NULL THEN deadline_at            -- 已盖过章：不动
           WHEN $2 > 0 THEN now() + make_interval(secs => $2)
           ELSE NULL END
 WHERE id = $1
 RETURNING deadline_at`, id, timeoutSeconds).Scan(&deadline)
	return deadline, err
}

// DeleteTask preserves the historical behavior: remove the task and its
// exploration subgraph while retaining global assets.
func (d *DB) DeleteTask(id int64) error {
	_, err := d.DeleteTaskCascade(id, false, false)
	return err
}

// DeleteTaskCascade hard-deletes a task and its exploration subgraph
// (nodes/edges/activity via ON DELETE CASCADE). Optional standalone findings and
// assets owned only by this task are deleted in the same transaction; shared
// assets are retained and only have this task id detached. deleteLLMRecords is
// optional to preserve callers of the original two-option API.
func (d *DB) DeleteTaskCascade(id int64, deleteAssets, deleteFindings bool, deleteLLMRecords ...bool) (TaskDeleteResult, error) {
	deleteRecords := len(deleteLLMRecords) > 0 && deleteLLMRecords[0]
	return d.DeleteTaskCascadePrepared(id, deleteAssets, deleteFindings, deleteRecords, nil)
}

// DeleteTaskCascadePrepared coordinates reversible external deletion with the
// PostgreSQL cascade. When prepare is non-nil, host ownership is resolved and
// prepare is invoked inside this transaction while asset and anchor writers are
// excluded. The locks remain held through commit, closing the window where a
// host could become shared after its traffic had already been staged.
//
// prepare must only stage reversible work. Any returned error or later database
// error rolls PostgreSQL back; the caller remains responsible for rolling back
// external work that its callback staged successfully.
func (d *DB) DeleteTaskCascadePrepared(
	id int64,
	deleteAssets, deleteFindings, deleteLLMRecords bool,
	prepare func(TaskDeletePreparation) error,
) (TaskDeleteResult, error) {
	return d.DeleteTaskCascadeWithOptions(id, TaskDeleteCascadeOptions{
		DeleteAssets:     deleteAssets,
		DeleteFindings:   deleteFindings,
		DeleteLLMRecords: deleteLLMRecords,
	}, prepare)
}

// DeleteTaskCascadeWithOptions executes DeleteTaskCascadePrepared with full
// option struct support, including optional task audit/usage ledger cleanup.
func (d *DB) DeleteTaskCascadeWithOptions(
	id int64,
	opts TaskDeleteCascadeOptions,
	prepare func(TaskDeletePreparation) error,
) (TaskDeleteResult, error) {
	var result TaskDeleteResult
	tx, err := d.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	var expID int64
	if err := tx.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 FOR UPDATE`, id).Scan(&expID); err != nil {
		if err == sql.ErrNoRows {
			return result, nil // already gone
		}
		return result, err
	}

	// SHARE ROW EXCLUSIVE conflicts with every INSERT/UPDATE/DELETE on these
	// tables and with another coordinated deletion. Taking both in one fixed order
	// prevents phantoms (a distinct asset row for the same host) as well as new
	// ownership/anchor references until the deletion transaction commits.
	if opts.DeleteAssets || prepare != nil {
		if _, err := tx.Exec(`LOCK TABLE assets, exploration_anchors IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return result, err
		}
	}
	if prepare != nil {
		hosts, err := hostsForTaskDeletion(txRows{tx}, id, expID)
		if err != nil {
			return result, err
		}
		if err := prepare(TaskDeletePreparation{
			ExplorationID: expID,
			TrafficHosts:  hosts,
		}); err != nil {
			return result, err
		}
	}
	if opts.DeleteAssets {
		// Ownership is the union of explicit task_ids and this exploration's anchors.
		// An asset is deletable only when no other live task references it through
		// either mechanism. This covers legacy anchor-only seeds without destroying
		// evidence anchored by another task.
		res, err := tx.Exec(`
WITH candidate_assets AS (
  SELECT id FROM assets WHERE $1 = ANY(task_ids)
  UNION
  SELECT ea.asset_id
  FROM exploration_anchors ea
  JOIN exploration_nodes n ON n.id=ea.node_id
  WHERE n.exploration_id=$2
),
deletable AS (
  SELECT a.id
  FROM assets a
  JOIN candidate_assets c ON c.id=a.id
  WHERE NOT EXISTS (
    SELECT 1 FROM tasks t
    WHERE t.id<>$1 AND t.deleted_at IS NULL AND t.id=ANY(a.task_ids)
  ) AND NOT EXISTS (
    SELECT 1
    FROM exploration_anchors ea
    JOIN exploration_nodes n ON n.id=ea.node_id
    JOIN tasks t ON t.exploration_id=n.exploration_id
    WHERE ea.asset_id=a.id AND t.id<>$1 AND t.deleted_at IS NULL
  )
)
DELETE FROM assets a USING deletable d WHERE a.id=d.id`, id, expID)
		if err != nil {
			return result, err
		}
		result.AssetsDeleted, _ = res.RowsAffected()

		res, err = tx.Exec(`UPDATE assets SET task_ids = array_remove(task_ids, $1) WHERE $1 = ANY(task_ids)`, id)
		if err != nil {
			return result, err
		}
		result.AssetsDetached, _ = res.RowsAffected()
	}
	if opts.DeleteFindings {
		res, err := tx.Exec(`DELETE FROM findings WHERE task_id = $1`, id)
		if err != nil {
			return result, err
		}
		result.FindingsDeleted, _ = res.RowsAffected()
	}
	if opts.DeleteLLMRecords {
		res, err := tx.Exec(`DELETE FROM llm_records WHERE task_id=$1`, strconv.FormatInt(id, 10))
		if err != nil {
			return result, err
		}
		result.LLMRecordsDeleted, _ = res.RowsAffected()
	}
	if opts.DeleteAuditLogs {
		n, err := deleteTaskAuditLogsTx(tx, id, expID)
		if err != nil {
			return result, err
		}
		result.AuditLogsDeleted = n
	}
	// By default (DeleteAuditLogs=false), llm_usage and tool_executions stay as
	// historical accounting/audit ledgers even after the task is gone.
	if _, err := tx.Exec(`DELETE FROM tasks WHERE id=$1`, id); err != nil {
		return result, err
	}
	if _, err := tx.Exec(`DELETE FROM explorations WHERE id=$1`, expID); err != nil {
		return result, err
	}
	// Delete blackboard rows AFTER the graph cascade: delete triggers may publish
	// one last event/version during exploration removal.
	if err := deleteBlackboardStateTx(tx, expID); err != nil {
		return result, err
	}
	return result, tx.Commit()
}

// deleteTaskAuditLogsTx removes task-scoped non-FK usage, execution, telemetry,
// approval, and owned deliverable/case rows while leaving shared assets,
// company_knowledge, and attack_playbooks untouched.
func deleteTaskAuditLogsTx(tx *sql.Tx, taskID, expID int64) (int64, error) {
	idStr := strconv.FormatInt(taskID, 10)
	var total int64
	runIfExists := func(table, query string, args ...any) error {
		var reg sql.NullString
		if err := tx.QueryRow(`SELECT to_regclass($1)::text`, table).Scan(&reg); err != nil {
			return err
		}
		if !reg.Valid || reg.String == "" {
			return nil
		}
		res, err := tx.Exec(query, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil {
			total += n
		}
		return nil
	}
	for _, stmt := range []struct {
		table string
		query string
		args  []any
	}{
		{"tool_executions", `DELETE FROM tool_executions WHERE task_id=$1`, []any{idStr}},
		{"llm_usage", `DELETE FROM llm_usage WHERE task_id=$1 OR exploration_id=$2`, []any{idStr, expID}},
		{"skill_usage", `DELETE FROM skill_usage WHERE task_id=$1 OR exploration_id=$2`, []any{taskID, expID}},
		{"tool_usage", `DELETE FROM tool_usage WHERE task_id=$1 OR exploration_id=$2`, []any{taskID, expID}},
		{"intel_queries", `DELETE FROM intel_queries WHERE task_id=$1`, []any{idStr}},
		{"credential_attempts", `DELETE FROM credential_attempts WHERE task_id=$1`, []any{taskID}},
		{"intercept_pending", `DELETE FROM intercept_pending WHERE task_id=$1`, []any{idStr}},
		{"schedule_runs", `DELETE FROM schedule_runs WHERE task_id=$1`, []any{idStr}},
		{"im_actions", `DELETE FROM im_actions WHERE task_id=$1`, []any{taskID}},
		{"im_messages", `DELETE FROM im_messages WHERE task_id=$1`, []any{taskID}},
		{"deliverables", `DELETE FROM deliverables WHERE task_id=$1`, []any{taskID}},
		{"finding_cases", `DELETE FROM finding_cases WHERE task_id=$1`, []any{taskID}},
	} {
		if err := runIfExists(stmt.table, stmt.query, stmt.args...); err != nil {
			return total, err
		}
	}
	return total, nil
}

// TaskLootExecEnabled reports the task-level post-exploitation opt-in. Errors and
// missing rows fail closed (false); the global setting remains a separate master.
func (d *DB) TaskLootExecEnabled(taskID int64) bool {
	if taskID <= 0 {
		return false
	}
	var enabled bool
	if err := d.QueryRow(`SELECT COALESCE(loot_exec_enabled,false) FROM tasks
WHERE id=$1 AND deleted_at IS NULL`, taskID).Scan(&enabled); err != nil {
		return false
	}
	return enabled
}

// TaskCredentialBudget resolves a task-level credential attempt budget. ok=false
// means "inherit the global setting" (-1).
func (d *DB) TaskCredentialBudget(taskID int64) (int, bool) {
	if taskID <= 0 {
		return 0, false
	}
	var n int
	if err := d.QueryRow(`SELECT COALESCE(credential_attempt_budget,-1) FROM tasks
WHERE id=$1 AND deleted_at IS NULL`, taskID).Scan(&n); err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// Blackboard journal/version/observer/artifact rows have no FK to explorations;
// hard deletion must remove them explicitly or they accumulate forever.
func deleteBlackboardStateTx(tx *sql.Tx, expID int64) error {
	for _, table := range []string{
		"blackboard_events",
		"blackboard_operations",
		"blackboard_outbox",
		"blackboard_versions",
		"observer_watermarks",
		"content_artifacts",
	} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE exploration_id=$1`, expID); err != nil {
			return err
		}
	}
	return nil
}
