package server

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/traffic"
)

// DTO/serialization layer: each handler emits EXACTLY the frontend's spec shapes
// (blade/web/src/lib/types.ts). These reshape db package structs so the
// internal DB model never leaks over the API. The db structs and the frontend are
// the canonical contracts; this file maps one onto the other.

func i64s(v int64) string { return strconv.FormatInt(v, 10) }

// parseIntDefault 解析路径/查询参数里的整数，坏值按 0 处理。
func parseIntDefault(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func rfc3339(t time.Time) string { return t.Format(time.RFC3339) }

// rawString stringifies a json.RawMessage, returning "" for empty/nil so omitempty
// fields drop out.
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	return string(raw)
}

// ---- Task (frontend "Task") ---- created_at as RFC3339, plus a derived status.
type TaskDTO struct {
	MobileSampleResults []appUploadResult `json:"mobile_sample_results,omitempty"`
	MobileBindWarning   string            `json:"mobile_bind_warning,omitempty"`
	ID                  string            `json:"id"`
	ExplorationID       int64             `json:"exploration_id"`
	Name                string            `json:"name"`             // 可选任务名称;空=未命名
	Remark              string            `json:"remark,omitempty"` // 任务备注（≤2000 字）
	CategoryID          *int64            `json:"category_id,omitempty"`
	CategoryName        string            `json:"category_name,omitempty"`
	Pinned              bool              `json:"pinned"`
	PinnedAt            string            `json:"pinned_at,omitempty"`
	Description         string            `json:"description"`
	Goal                string            `json:"goal"`
	// Status 是**推导后**的状态（不是库里的 status 列）：created | queued | running |
	// paused | done | failed | timeout | policy_blocked。queued 在库里不存在，由
	// resolvedTaskStatus 从 queued 布尔列 + 引擎状态合成——这里写清楚，免得前端与
	// 后端各自猜一套。
	Status        string `json:"status"`
	CreatedAt     string `json:"created_at"`
	CreatedUnix   int64  `json:"created_unix"`   // created_at as unix seconds (for run-duration calc)
	CompletedAt   string `json:"completed_at"`   // RFC3339 finish time (done/failed); "" if unfinished
	CompletedUnix int64  `json:"completed_unix"` // completed_at as unix seconds (0 if unfinished)
	// 实际运行时长（秒，已结算部分）：暂停与排队时间不计入。仍在运行时，前端用它 +
	// (now - run_segment_started_unix) 算实时值。
	ActiveRunSeconds        int64              `json:"active_run_seconds"`
	RunSegmentStartedUnix   int64              `json:"run_segment_started_unix,omitempty"`
	LastActivity            int64              `json:"last_activity_unix"` // unix seconds of the last activity (0 if none)
	Paused                  bool               `json:"paused"`
	PauseReason             string             `json:"pause_reason,omitempty"`
	Queued                  bool               `json:"queued"`
	Tokens                  TokenTotalDTO      `json:"tokens"` // whole-task token consumption
	GoalsTotal              int                `json:"goals_total"`
	GoalsMet                int                `json:"goals_met"`
	InFlight                int                `json:"in_flight"`                // 运行中 Worker 数（state=running 的意图）
	Findings                FindingSeverityDTO `json:"findings"`                 // 该任务已登记的漏洞数（findings 表，按严重度分档）
	LLMProfileID            *int64             `json:"llm_profile_id,omitempty"` // LLM profile used for this task; nil = default
	LLMProfileIDs           []int64            `json:"llm_profile_ids"`
	ActiveLLMProfileID      *int64             `json:"active_llm_profile_id,omitempty"`
	LLMFailoverState        string             `json:"llm_failover_state"`
	LLMFailoverReason       string             `json:"llm_failover_reason,omitempty"`
	SourceTaskIDs           []string           `json:"source_task_ids"`
	ArchiveBlockedBy        string             `json:"archive_blocked_by_task_id,omitempty"`
	CompanyIDs              []int64            `json:"company_ids"`
	CoverageEnabled         bool               `json:"coverage_enabled"`          // 资产覆盖度功能开关(创建时定)
	TaskMode                string             `json:"task_mode"`                 // coverage（全面覆盖）| reachability（单点打穿）
	AssetScopePolicy        string             `json:"asset_scope_policy"`        // exact | target
	LootExecEnabled         bool               `json:"loot_exec_enabled"`         // 任务级后渗透执行 opt-in
	CredentialAttemptBudget int                `json:"credential_attempt_budget"` // -1=继承全局；0=不限
	WorkerCount             int                `json:"worker_count"`              // 每任务并发覆盖；0=跟随全局
	TimeoutSeconds          int                `json:"timeout_seconds"`           // 任务级超时；0=不限时
	PlanHeartbeatSeconds    int                `json:"plan_heartbeat_seconds"`
	AppMode                 string             `json:"app_mode,omitempty"`
	AppPlatform             string             `json:"app_platform,omitempty"`
	AppPackageName          string             `json:"app_package_name,omitempty"`
	AppSamplePaths          []string           `json:"app_sample_paths,omitempty"`
	AppManifestJSON         json.RawMessage    `json:"app_manifest_json,omitempty"`
	MobileDeviceID          string             `json:"mobile_device_id,omitempty"`
	MobileProxyMode         string             `json:"mobile_proxy_mode,omitempty"`
}

// FindingSeverityDTO 是任务列表里按严重度分档的漏洞计数（严重/高/中/低）。
type FindingSeverityDTO struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

func applyTaskArchiveBlocker(dto *TaskDTO, blockers map[int64]int64) {
	if dto == nil || len(blockers) == 0 {
		return
	}
	taskID, err := strconv.ParseInt(dto.ID, 10, 64)
	if err != nil {
		return
	}
	if dependentID := blockers[taskID]; dependentID > 0 {
		dto.ArchiveBlockedBy = strconv.FormatInt(dependentID, 10)
	}
}

// TokenTotalDTO is a whole-task (all agents) token aggregate.
type TokenTotalDTO struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

func tokenTotalDTO(u db.TokenUsage) TokenTotalDTO {
	return TokenTotalDTO{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
}

func taskDTO(t *Task, status string) TaskDTO {
	lifecycle := t.lifecycleSnapshot()
	llmState := t.llmStateSnapshot()
	sourceIDs := make([]string, 0, len(lifecycle.SourceTaskIDs))
	for _, id := range lifecycle.SourceTaskIDs {
		sourceIDs = append(sourceIDs, i64s(id))
	}
	profileIDs := append(make([]int64, 0, len(llmState.ProfileIDs)), llmState.ProfileIDs...)
	return TaskDTO{
		ID:                      t.ID,
		ExplorationID:           t.ExpID,
		Name:                    lifecycle.Name,
		Remark:                  lifecycle.Remark,
		CategoryID:              lifecycle.CategoryID,
		CategoryName:            lifecycle.CategoryName,
		Pinned:                  lifecycle.PinnedAt > 0,
		PinnedAt:                completedRFC(lifecycle.PinnedAt),
		Description:             t.Description,
		Goal:                    t.Goal,
		Status:                  status,
		CreatedAt:               rfc3339(time.Unix(t.CreatedAt, 0)),
		CreatedUnix:             t.CreatedAt,
		CompletedAt:             completedRFC(lifecycle.CompletedAt),
		CompletedUnix:           lifecycle.CompletedAt,
		ActiveRunSeconds:        lifecycle.ActiveRunSeconds,
		RunSegmentStartedUnix:   lifecycle.RunSegmentStartedAt,
		Paused:                  lifecycle.Paused,
		PauseReason:             lifecycle.PauseReason,
		Queued:                  lifecycle.Queued,
		LLMProfileID:            llmState.ProfileID,
		LLMProfileIDs:           profileIDs,
		ActiveLLMProfileID:      llmState.ActiveID,
		LLMFailoverState:        llmState.FailoverState,
		LLMFailoverReason:       llmState.FailoverReason,
		SourceTaskIDs:           sourceIDs,
		CompanyIDs:              lifecycle.CompanyIDs,
		CoverageEnabled:         t.CoverageEnabled,
		TaskMode:                db.NormalizeTaskMode(t.TaskMode),
		AssetScopePolicy:        lifecycle.AssetScopePolicy,
		LootExecEnabled:         lifecycle.LootExecEnabled,
		CredentialAttemptBudget: lifecycle.CredentialAttemptBudget,
		WorkerCount:             t.WorkerCount,
		TimeoutSeconds:          t.TimeoutSeconds,
		PlanHeartbeatSeconds:    t.PlanHeartbeatSeconds,
		AppMode:                 lifecycle.AppMode,
		AppPlatform:             lifecycle.AppPlatform,
		AppPackageName:          lifecycle.AppPackageName,
		AppSamplePaths:          append([]string(nil), lifecycle.AppSamplePaths...),
		AppManifestJSON:         append([]byte(nil), lifecycle.AppManifestJSON...),
		MobileDeviceID:          lifecycle.MobileDeviceID,
		MobileProxyMode:         lifecycle.MobileProxyMode,
	}
}

// completedRFC renders a unix completion time as RFC3339, or "" when unset (0).
func completedRFC(unix int64) string {
	if unix == 0 {
		return ""
	}
	return rfc3339(time.Unix(unix, 0))
}

// ---- TrafficExchange (frontend "TrafficExchange") ---- ts as RFC3339.
type TrafficExchangeDTO struct {
	ID          string `json:"id"`
	TS          string `json:"ts"`
	Host        string `json:"host"`
	Method      string `json:"method"`
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	ReqLen      int    `json:"req_len"`
	RespLen     int    `json:"resp_len"`
	// complete | partial | legacy；partial 表示大正文落盘失败，只剩预览。
	ReqState      string `json:"req_state,omitempty"`
	RespState     string `json:"resp_state,omitempty"`
	ReqStoredLen  int    `json:"req_stored_len,omitempty"`
	RespStoredLen int    `json:"resp_stored_len,omitempty"`
	Source        string `json:"source,omitempty"`
	IsNoise       bool   `json:"is_noise,omitempty"`
}

func trafficDTOs(ex []traffic.ExchangeMeta) []TrafficExchangeDTO {
	out := make([]TrafficExchangeDTO, 0, len(ex))
	for _, e := range ex {
		out = append(out, TrafficExchangeDTO{
			ID:            e.ID,
			TS:            rfc3339(time.Unix(e.TS, 0)),
			Host:          e.Host,
			Method:        e.Method,
			URL:           e.URL,
			Status:        e.Status,
			ContentType:   e.ContentType,
			ReqLen:        e.ReqLen,
			RespLen:       e.RespLen,
			ReqState:      e.ReqState,
			RespState:     e.RespState,
			ReqStoredLen:  e.ReqStoredLen,
			RespStoredLen: e.RespStoredLen,
			Source:        e.Source,
			IsNoise:       e.IsNoise,
		})
	}
	return out
}

// ---- TaskNode (frontend "TaskNode") — frontier, intents, exploration graph nodes ----

type TaskNodeDTO struct {
	EvidenceState       *db.EvidenceState `json:"evidence_state,omitempty"`
	RequiresMissing     []map[string]any  `json:"requires_missing,omitempty"`
	LogicalSessionID    string            `json:"logical_session_id,omitempty"`
	ExecutionGeneration string            `json:"execution_generation,omitempty"`
	ID                  string            `json:"id"`
	Type                string            `json:"type"` // db Node.Kind
	Payload             string            `json:"payload,omitempty"`
	Priority            int               `json:"priority"`
	State               string            `json:"state"`
	Origin              string            `json:"origin"`
	TS                  string            `json:"ts"`
	SourceTaskID        string            `json:"source_task_id,omitempty"`
	Inherited           bool              `json:"inherited,omitempty"`
	DeleteReason        string            `json:"delete_reason,omitempty"` // 意图假删除(state='deleted')时的删除原因
	// Fingerprint 只在凭据节点上非空（P36）：明文不进界面与报告，指认一条凭据靠它。
	Fingerprint string `json:"fingerprint,omitempty"`
	// SlotNo 是该意图当前绑定的固定执行槽位（owner=work#N）；0=未绑定。
	SlotNo int `json:"slot_no,omitempty"`
	// FindingStatus 是 kind=finding 节点的 findings.status 投影（pending/confirmed/
	// ruled_out/open_proof_gap…）。播报板与探索链路据此展示状态徽标（待处理/已确认/
	// 候选/已排除），默认不再静默隐藏 pending；非 finding 节点为空。节点 state 只有
	// 四态，不能替代它。
	FindingStatus   string `json:"finding_status,omitempty"`
	FindingID       string `json:"finding_id,omitempty"`
	BlockedReason   string `json:"blocked_reason,omitempty"`
	SemanticOutcome string `json:"semantic_outcome,omitempty"`
	SemanticNote    string `json:"semantic_note,omitempty"`
	Owner           string `json:"owner,omitempty"`
}

func taskNodeDTO(n *db.Node, plaintext ...bool) TaskNodeDTO {
	d := TaskNodeDTO{
		EvidenceState: n.EvidenceState, RequiresMissing: n.RequiresMissing, LogicalSessionID: n.LogicalSessionID,
		ID:              i64s(n.ID),
		Type:            n.Kind,
		Payload:         rawString(n.Payload),
		DeleteReason:    n.DeleteReason,
		Priority:        n.Priority,
		State:           n.State,
		Origin:          n.Origin,
		TS:              rfc3339(n.CreatedAt),
		SlotNo:          slotNumber(n.Owner),
		FindingStatus:   n.FindingStatus,
		BlockedReason:   n.BlockedReason,
		SemanticOutcome: n.SemanticOutcome,
		SemanticNote:    n.SemanticNote,
		Owner:           n.Owner,
	}
	if n.FindingID > 0 {
		d.FindingID = i64s(n.FindingID)
	}
	if n.ExecutionGeneration > 0 {
		d.ExecutionGeneration = i64s(n.ExecutionGeneration)
	}
	if n.SourceTaskID > 0 {
		d.SourceTaskID = i64s(n.SourceTaskID)
	}
	d.Inherited = n.Inherited
	// 凭据（P36）：指纹随 DTO 下发（脱敏展示靠它指认一条凭据），**明文从 payload 里摘掉**。
	//
	// 为什么摘：报告、概览、提示词三处早就不印明文了，而界面上一直能看到——它躺在节点 payload
	// 里被整个下发。摘掉之后"明文只在受控入口出"才是真的（那个入口会写留痕），而不是
	// "界面上有、只是没人细看"。想反推指纹也做不到：指纹是 sha256 前 8 位。
	if n.Kind == db.KindCredential {
		v := db.ParseCredential(n)
		d.Fingerprint = v.Fingerprint()
		if len(plaintext) > 0 && plaintext[0] {
			// 明文保真：操作者要求直接看到凭据本体，便于手工验证。存储层本来就是
			// 原文；这里只是不下发脱敏副本，报告/交付物仍按各自口径只印指纹。
			d.Payload = rawString(n.Payload)
		} else {
			d.Payload = redactCredentialSecret(n.Payload)
		}
	}
	return d
}

// redactCredentialSecret 把凭据 payload 里的 secret 换成 secret_redacted 标记。
// 标记而不是直接删：界面据此显示"已脱敏、可点开查看"，否则那一行会静静消失、
// 让人以为这条凭据根本没本体。
func redactCredentialSecret(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		// 解析不了就整份不下发：宁可少给，不能把可能含明文的原文原样送出去。
		return ""
	}
	if _, ok := m["secret"]; !ok {
		return string(raw)
	}
	delete(m, "secret")
	m["secret_redacted"] = true
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// GoalDTO is a goal node with its payload unpacked into text/vulnclass — the shape
// the 总览「目标管理」UI works with (vs TaskNodeDTO which carries raw payload JSON).
type GoalDTO struct {
	ProofReview  *db.GoalProofSummary `json:"proof_review,omitempty"`
	ProofHistory *db.GoalProofSummary `json:"proof_history,omitempty"`
	BlockedBy    []string             `json:"blocked_by,omitempty"`
	Ready        *bool                `json:"ready,omitempty"`
	ID           string               `json:"id"`
	Text         string               `json:"text"`
	VulnClass    string               `json:"vulnclass,omitempty"`
	State        string               `json:"state"`
	Origin       string               `json:"origin,omitempty"`
	TS           string               `json:"ts"`
}

func goalDTO(n *db.Node) GoalDTO {
	var p struct {
		Text      string `json:"text"`
		VulnClass string `json:"vulnclass"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return GoalDTO{
		ID:        i64s(n.ID),
		Text:      p.Text,
		VulnClass: p.VulnClass,
		State:     n.State,
		Origin:    n.Origin,
		TS:        rfc3339(n.CreatedAt),
	}
}

// ConstraintDTO is one operation constraint (allow/deny) for the 总览「约束管理」UI.
type ConstraintDTO struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"` // allow | deny
	Text   string `json:"text"`
	Origin string `json:"origin,omitempty"`
	TS     string `json:"ts,omitempty"`
	// CompiledRules（P18）：这条约束当前编译出了几条任务级拦截规则（0 = 尚未生效，
	// 仍只是提示词里的约束）。改约束会清零，需要重新预览确认后应用。
	CompiledRules int `json:"compiled_rules,omitempty"`
}

func taskNodeDTOs(in []*db.Node, plaintext ...bool) []TaskNodeDTO {
	out := make([]TaskNodeDTO, 0, len(in))
	for _, n := range in {
		out = append(out, taskNodeDTO(n, plaintext...))
	}
	return out
}

// ---- Edge (frontend "Edge") — exploration edges and asset edges ----

type EdgeDTO struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
	Rel string `json:"rel"`
}

func edgeDTO(e db.Edge) EdgeDTO {
	return EdgeDTO{Src: i64s(e.From), Dst: i64s(e.To), Rel: e.Rel}
}

func edgeDTOs(in []db.Edge) []EdgeDTO {
	out := make([]EdgeDTO, 0, len(in))
	for _, e := range in {
		out = append(out, edgeDTO(e))
	}
	return out
}

// ---- Coverage asset references ----

type CoverageAssetRefDTO struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	State        string `json:"state"`
	Summary      string `json:"summary"`
	SourceTaskID string `json:"source_task_id,omitempty"`
	Inherited    bool   `json:"inherited,omitempty"`
}

func coverageAssetRefDTO(ref db.AssetRef) CoverageAssetRefDTO {
	out := CoverageAssetRefDTO{
		ID: ref.ID, Kind: ref.Kind, State: ref.State, Summary: ref.Summary, Inherited: ref.Inherited,
	}
	if ref.SourceTaskID > 0 {
		out.SourceTaskID = i64s(ref.SourceTaskID)
	}
	return out
}

// ---- Finding (frontend "Finding") ----

type FindingDTO struct {
	TrafficCount          int                        `json:"traffic_count"`
	EvidenceVersion       int64                      `json:"evidence_version"`
	ReportEvidenceVersion int64                      `json:"report_evidence_version"`
	ReportStale           bool                       `json:"report_stale"`
	TrafficBindings       []db.FindingTrafficBinding `json:"traffic_bindings,omitempty"`

	// 统一报告导出：案例本身不是 findings 行，用 case 编号与成员列表指认。
	ExportCaseID    string  `json:"export_case_id,omitempty"`
	ExportMemberIDs []int64 `json:"export_member_ids,omitempty"`
	CaseReportStale bool    `json:"case_report_stale,omitempty"`

	ID        string `json:"id"`
	FindingID string `json:"finding_id,omitempty"` // standalone findings-table id — the handle for status updates
	VulnClass string `json:"vulnclass"`
	Name      string `json:"name,omitempty"` // 漏洞名称;为空时前端回退展示 vulnclass
	Severity  string `json:"severity"`       // critical | high | medium | low
	Status    string `json:"status"`         // pending | in_progress | confirmed | resolved | fixed | false_positive | ignored | duplicate | risk_accepted
	Summary   string `json:"summary"`
	Evidence  string `json:"evidence"`
	// 已排除/存疑的"为什么"：列表页也要直接看得到，不必点进详情。
	Confidence      string `json:"confidence"`
	RetractReason   string `json:"retract_reason"`
	Counterevidence string `json:"counterevidence"`
	ProofGap        string `json:"proof_gap"`
	VerifyStatus    string `json:"verify_status,omitempty"`
	VerifiedBy      string `json:"verified_by,omitempty"`
	VerifyReason    string `json:"verify_reason,omitempty"`
	IsNonReplayable bool   `json:"is_non_replayable,omitempty"`
	Report          string `json:"report,omitempty"` // 详细报告(Markdown);仅详情接口返回,列表为空
	// 发现协作：详情接口返回；列表不携带，避免列表 payload 膨胀。
	Assignee    string              `json:"assignee,omitempty"`
	DueAt       string              `json:"due_at,omitempty"`
	CVSSScore   float64             `json:"cvss_score,omitempty"`
	CVEIDs      []string            `json:"cve_ids,omitempty"`
	Remediation string              `json:"remediation,omitempty"`
	Comments    []db.FindingComment `json:"comments,omitempty"`

	IntentID        string            `json:"intent_id,omitempty"`
	ParamID         string            `json:"param_id,omitempty"`
	TaskID          string            `json:"task_id,omitempty"`
	TaskDescription string            `json:"task_description,omitempty"`
	SourceTaskID    string            `json:"source_task_id,omitempty"`
	Inherited       bool              `json:"inherited,omitempty"`
	Assets          []FindingAssetDTO `json:"assets,omitempty"`
	TS              string            `json:"ts"`
}

// FindingAssetDTO is one asset a finding is anchored to, pre-labelled for display.
type FindingAssetDTO struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Label string `json:"label"`
}

// assetLabel renders an asset's most identifying field for compact display.
func assetLabel(a *db.Asset) string {
	switch {
	case a.URL != "":
		if a.Method != "" {
			return a.Method + " " + a.URL
		}
		return a.URL
	case a.Domain != "":
		if a.Port != nil && *a.Port > 0 {
			return fmt.Sprintf("%s:%d", a.Domain, *a.Port)
		}
		return a.Domain
	case a.IP != "":
		if a.Port != nil && *a.Port > 0 {
			return fmt.Sprintf("%s:%d", a.IP, *a.Port)
		}
		return a.IP
	case a.AppName != "":
		return a.AppName
	case a.BundleID != "":
		return a.BundleID
	case a.ServiceName != "":
		return a.ServiceName
	case a.RootDomain != "":
		return a.RootDomain
	default:
		return "#" + i64s(a.ID)
	}
}

// findingPayload mirrors the JSON written by the worker's report_finding tool
// (agent/tools.go addFinding): {vulnclass, severity, summary, evidence:{by,poc}}.
type findingPayload struct {
	VulnClass string          `json:"vulnclass"`
	Name      string          `json:"name"`
	Severity  string          `json:"severity"`
	Summary   string          `json:"summary"`
	Evidence  json.RawMessage `json:"evidence"`
}

func findingDTO(n *db.Node) FindingDTO {
	var p findingPayload
	_ = json.Unmarshal(n.Payload, &p)
	d := FindingDTO{
		ID:        i64s(n.ID),
		VulnClass: p.VulnClass,
		Name:      p.Name,
		Severity:  p.Severity,
		Status:    db.FindingPending,
		Summary:   p.Summary,
		Evidence:  rawString(p.Evidence),
		TS:        rfc3339(n.CreatedAt),
	}
	if n.SourceTaskID > 0 {
		d.SourceTaskID = i64s(n.SourceTaskID)
	}
	d.Inherited = n.Inherited
	return d
}

// findingDTOsForTask converts a task's finding nodes to DTOs, stamping each with
// the owning task's id/description so the global 发现 page can group across tasks.
// meta maps node id → the standalone findings row (id + status + asset ids), so the
// per-task view shows the same triage state and anchored assets as the global page;
// nodes with no row keep the 'pending' default and no finding_id (not editable).
// assets pre-resolves the anchored asset rows for label rendering.
func findingDTOsForTask(t *Task, in []*db.Node, meta map[int64]db.FindingMeta, assets map[int64]*db.Asset) []FindingDTO {
	return findingDTOsForOwner(t.ID, t.Description, in, meta, assets)
}

func findingDTOsForOwner(taskID, description string, in []*db.Node, meta map[int64]db.FindingMeta, assets map[int64]*db.Asset) []FindingDTO {
	out := make([]FindingDTO, 0, len(in))
	for _, n := range in {
		d := findingDTO(n)
		d.TaskID = taskID
		d.TaskDescription = description
		if m, ok := meta[n.ID]; ok {
			// 候选闭合不是漏洞：任务「发现」页也不展示 ruled_out/open_proof_gap。
			if db.FindingCandidateStatus(m.Status) {
				continue
			}
			d.FindingID = i64s(m.ID)
			d.Status = m.Status
			d.Confidence = m.Confidence
			d.RetractReason = m.RetractReason
			d.TrafficCount = m.TrafficCount
			d.Counterevidence = m.Counterevidence
			d.ProofGap = m.ProofGap
			d.VerifyStatus = m.VerifyStatus
			d.VerifiedBy = m.VerifiedBy
			d.VerifyReason = m.VerifyReason
			d.IsNonReplayable = m.IsNonReplayable
			d.Assets = findingAssetDTOs(m.AssetIDs, assets)
		}
		out = append(out, d)
	}
	return out
}

// findingAssetDTOs maps anchored asset ids to display DTOs, skipping ids whose
// asset row is missing (e.g. deleted).
func findingAssetDTOs(ids []int64, assets map[int64]*db.Asset) []FindingAssetDTO {
	var out []FindingAssetDTO
	for _, aid := range ids {
		if a := assets[aid]; a != nil {
			out = append(out, FindingAssetDTO{ID: i64s(a.ID), Type: a.Type, Label: assetLabel(a)})
		}
	}
	return out
}

// findingFromDB converts a standalone DBFinding row to a FindingDTO. task_id and
// task_description are empty when the originating task has been deleted (NULL).
func findingFromDB(f *db.DBFinding, assets map[int64]*db.Asset) FindingDTO {
	status := f.Status
	if status == "" {
		status = db.FindingPending
	}
	d := FindingDTO{
		ID:           i64s(f.ID),
		FindingID:    i64s(f.ID),
		TrafficCount: f.TrafficCount, EvidenceVersion: f.EvidenceVersion, ReportEvidenceVersion: f.ReportEvidenceVersion,
		ReportStale: f.Report != "" && f.EvidenceVersion != f.ReportEvidenceVersion, TrafficBindings: f.TrafficBindings,
		VulnClass:       f.VulnClass,
		Name:            f.Name,
		Severity:        f.Severity,
		Status:          status,
		Summary:         f.Summary,
		Evidence:        f.Evidence,
		Confidence:      f.Confidence,
		RetractReason:   f.RetractReason,
		Counterevidence: f.Counterevidence,
		ProofGap:        f.ProofGap,
		VerifyStatus:    f.VerifyStatus,
		VerifiedBy:      f.VerifiedBy,
		VerifyReason:    f.VerifyReason,
		IsNonReplayable: f.IsNonReplayable,
		Report:          f.Report,
		TS:              rfc3339(f.CreatedAt),
	}
	if f.ExportCaseID > 0 {
		d.ExportCaseID = i64s(f.ExportCaseID)
		d.ExportMemberIDs = f.ExportMemberIDs
		d.CaseReportStale = f.ReportEvidenceVersion < 0 || f.ReportEvidenceVersion != f.EvidenceVersion
	}
	d.Assets = findingAssetDTOs(f.AssetIDs, assets)
	if f.TaskID != nil {
		d.TaskID = i64s(*f.TaskID)
		d.TaskDescription = f.TaskDescription
	}
	if f.NodeID != nil {
		d.IntentID = "" // node_id is the finding node, not the intent; keep IntentID empty
	}
	return d
}

// ---- Activity (frontend "Activity") ----

type ActivityDTO struct {
	Seq          int64           `json:"seq"`                 // db Activity.ID
	IntentID     string          `json:"intent_id,omitempty"` // db NodeID
	Worker       string          `json:"worker"`
	TS           string          `json:"ts"` // db CreatedAt
	Kind         string          `json:"kind"`
	Tool         string          `json:"tool,omitempty"`
	ToolUseID    string          `json:"tool_use_id,omitempty"`
	IsError      bool            `json:"is_error"`
	Summary      string          `json:"summary"`
	Detail       string          `json:"detail,omitempty"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	SourceTaskID string          `json:"source_task_id,omitempty"`
	Inherited    bool            `json:"inherited,omitempty"`
	MainSeg      *int            `json:"main_seg,omitempty"` // main-agent conversation segment (nil for non-mainagent rows)
	SlotNo       *int            `json:"slot_no,omitempty"`  // fixed worker slot (nil for pre-upgrade rows / main / planner)
	// token usage (set only on kind='result'); used for per-session token totals.
	InputTokens      *int `json:"input_tokens,omitempty"`
	OutputTokens     *int `json:"output_tokens,omitempty"`
	CacheReadTokens  *int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int `json:"cache_write_tokens,omitempty"`
}

func activityDTO(a db.Activity) ActivityDTO {
	intent := ""
	if a.NodeID != nil {
		intent = i64s(*a.NodeID)
	}
	d := ActivityDTO{
		Seq:              a.ID,
		IntentID:         intent,
		Worker:           a.Worker,
		TS:               rfc3339(a.CreatedAt),
		Kind:             a.Kind,
		Tool:             a.Tool,
		ToolUseID:        a.ToolUseID,
		IsError:          a.IsError,
		Summary:          a.Summary,
		Detail:           a.Detail, // list endpoint leaves this empty (lazy)
		Metadata:         a.Metadata,
		InputTokens:      a.InputTokens,
		OutputTokens:     a.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens,
		MainSeg:          a.MainSeg,
		SlotNo:           a.SlotNo,
	}
	if a.SourceTaskID > 0 {
		d.SourceTaskID = i64s(a.SourceTaskID)
	}
	d.Inherited = a.Inherited
	return d
}

func activityDTOs(in []db.Activity) []ActivityDTO {
	out := make([]ActivityDTO, 0, len(in))
	for _, a := range in {
		out = append(out, activityDTO(a))
	}
	return out
}

// ---- Agent (frontend "Agent") — string id ----

type AgentDTO struct {
	ID               string `json:"id"`
	Key              string `json:"key"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Role             string `json:"role"`
	Builtin          bool   `json:"builtin"`
	Enabled          bool   `json:"enabled"`
	MaxTurns         int    `json:"max_turns"`
	RunSecs          int    `json:"run_seconds"`
	WebSearch        bool   `json:"web_search"`
	InteractiveShell bool   `json:"interactive_shell"`
	LLMProfileID     *int64 `json:"llm_profile_id"` // 绑定的 LLM 配置;null=跟随任务/全局
	// P3 触发后处理策略(仅自定义 agent 有意义)。
	TriggerRunMode     string `json:"trigger_run_mode"`
	TriggerMergeMode   string `json:"trigger_merge_mode"`
	TriggerMaxParallel int    `json:"trigger_max_parallel"`
	// binding counts (populated only by the list endpoint) — shown on agent cards.
	McpCount   int `json:"mcp_count"`
	SkillCount int `json:"skill_count"`
	ToolCount  int `json:"tool_count"`
}

func agentDTO(a *db.Agent) AgentDTO {
	return AgentDTO{
		ID:                 i64s(a.ID),
		Key:                a.Key,
		Name:               a.Name,
		Description:        a.Description,
		Role:               a.Role,
		Builtin:            a.Builtin,
		Enabled:            a.Enabled,
		MaxTurns:           a.MaxTurns,
		RunSecs:            a.RunSecs,
		WebSearch:          a.WebSearch,
		InteractiveShell:   a.InteractiveShell,
		LLMProfileID:       a.LLMProfileID,
		TriggerRunMode:     a.TriggerRunMode,
		TriggerMergeMode:   a.TriggerMergeMode,
		TriggerMaxParallel: a.TriggerMaxParallel,
	}
}

func agentDTOs(in []*db.Agent) []AgentDTO {
	out := make([]AgentDTO, 0, len(in))
	for _, a := range in {
		out = append(out, agentDTO(a))
	}
	return out
}

// ---- LLMProfile (frontend "LLMProfile") — string id ----

type LLMProfileDTO struct {
	ID                   string  `json:"id"`
	Name                 string  `json:"name"`
	Format               string  `json:"format"`
	BaseURL              string  `json:"base_url,omitempty"`
	Proxy                string  `json:"proxy,omitempty"`
	Model                string  `json:"model"`
	APIKeyHint           string  `json:"api_key_hint,omitempty"`
	RatePerSecond        float64 `json:"rate_per_second"`
	RatePerMinute        float64 `json:"rate_per_minute"`
	ContextWindowK       int     `json:"context_window_k"`
	ThinkingType         string  `json:"thinking_type"`
	ThinkingBudgetTokens int     `json:"thinking_budget_tokens"`
	ReasoningEffort      string  `json:"reasoning_effort"`
	IsDefault            bool    `json:"is_default"`
	// 轮询(故障转移)参数：priority 越大越先被选中(激活配置恒为链首)；
	// pool_exclude=true 则不作为故障转移目标，但仍可被 agent/任务显式绑定。
	Priority    int  `json:"priority"`
	PoolExclude bool `json:"pool_exclude"`
	// 收发模式：true=流式(SSE) | false=非流式。没有 omitempty —— false 必须出现在
	// 响应里，否则前端读不到「非流式」，开关会回落成默认的流式。
	Streaming bool `json:"streaming"`
	// 单次回复输出上限(0=不发送，由服务端默认值决定)，以及它用哪个请求字段名
	// (''=max_tokens | 'max_completion_tokens'，仅 openai 格式有意义)。
	MaxTokens      int    `json:"max_tokens"`
	MaxTokensField string `json:"max_tokens_field"`
	// 自定义会话头名：非空时每次请求带该 HTTP 头，头值=当前会话/意图的 session id。
	// ''=不发送。用于按 session-id 头做提示缓存/粘性路由的网关。
	SessionHeaderKey string `json:"session_header_key"`
	// 固定附加到每个请求的自定义头（User-Agent 等）。空对象/缺省=不附加。
	CustomHeaders map[string]string `json:"custom_headers,omitempty"`
	// Anthropic KV 缓存兼容与滚动断点选项：
	InputTokensIncludesCache bool   `json:"input_tokens_includes_cache"`
	PreserveThinkingBlocks   bool   `json:"preserve_thinking_blocks"`
	CacheBreakpoints         string `json:"cache_breakpoints"`
	CacheTTL                 string `json:"cache_ttl"`
	PromptCacheRetention     string `json:"prompt_cache_retention"`
	// 本配置对重试的覆盖(建连/空响应/同 provider 安全窗口)。每项 attempts:
	// 0=继承全局策略 | -1=关闭该层重试 | >0=次数；interval_ms: 0=用默认指数退避 |
	// >0=改用该固定毫秒间隔。全 0 = 完全跟随全局，即历史行为。
	Retry db.RetryOverride `json:"retry"`
}

func llmProfileDTO(p *db.LLMProfile) LLMProfileDTO {
	return LLMProfileDTO{
		ID:                       i64s(p.ID),
		Name:                     p.Name,
		Format:                   p.Format,
		BaseURL:                  p.BaseURL,
		Proxy:                    p.Proxy,
		Model:                    p.Model,
		APIKeyHint:               p.APIKeyHint,
		RatePerSecond:            p.RatePerSecond,
		RatePerMinute:            p.RatePerMinute,
		ContextWindowK:           p.ContextWindowK,
		ThinkingType:             p.ThinkingType,
		ThinkingBudgetTokens:     p.ThinkingBudgetTokens,
		ReasoningEffort:          p.ReasoningEffort,
		IsDefault:                p.IsDefault,
		Priority:                 p.Priority,
		PoolExclude:              p.PoolExclude,
		Streaming:                p.Streaming,
		MaxTokens:                p.MaxTokens,
		MaxTokensField:           p.MaxTokensField,
		SessionHeaderKey:         p.SessionHeaderKey,
		CustomHeaders:            p.CustomHeaders,
		InputTokensIncludesCache: p.InputTokensIncludesCache,
		PreserveThinkingBlocks:   p.PreserveThinkingBlocks,
		CacheBreakpoints:         p.CacheBreakpoints,
		CacheTTL:                 p.CacheTTL,
		PromptCacheRetention:     p.PromptCacheRetention,
		Retry:                    p.Retry,
	}
}

func llmProfileDTOs(in []*db.LLMProfile) []LLMProfileDTO {
	out := make([]LLMProfileDTO, 0, len(in))
	for _, p := range in {
		out = append(out, llmProfileDTO(p))
	}
	return out
}

// idStrings formats a slice of int64 ids as strings (for visibility agent ids).
func idStrings(in []int64) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		out = append(out, i64s(v))
	}
	return out
}
