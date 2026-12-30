package agent

import (
	"context"
	"encoding/json"
	"fmt"
	acperm "github.com/lin9527ya/Norma/permission"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ToolSet exposes the PG-backed dual graph (asset + exploration) to an LLM agent.
// One ToolSet is created per planner/worker run; per-run signals live here.
type ToolSet struct {
	writeAuthority  *db.WriteAuthority
	findingRecorder FindingRecorder
	as              *db.AssetStore   // asset store (optional; nil = asset tools not available)
	cs              *db.CompanyStore // company store (optional)
	ts              *db.ExplorationStore
	worker          string
	mainSeg         *int  // non-nil only during MainAgent.Chat; stamps add_intent for completion callback
	taskID          int64 // PG tasks.id; 0 when unknown (tests / orchestrator cross-task reads)
	// runDir is the current run's task-scoped working directory. Domain tools
	// that stage small helper scripts (http_probe/js_audit/diff/contract/poc)
	// write here; empty = tool unavailable rather than writing to /tmp.
	runDir   string
	taskRoot string // explicit <workDir>/tasks/<taskID>; session/script sharing never guesses above it
	httpPool *httpTransportPool
	// Native HTTP tools (http_request/session_login) use the same egress proxy
	// and CA as Bash/WebFetch so traffic capture and per-task egress still apply.
	egressProxy    string
	egressCA       string
	egressProxyFn  func() (string, string)
	proxyFailureFn func(proxyURL string, err error)
	directTLSFn    DialTLSContextFunc
	clock          TaskClock
	// coverageDisabled mirrors tasks.coverage_enabled=false. Stored inverted so the
	// zero value (all existing ToolSet constructions) means ENABLED — matching the
	// DB default (true). When true: graphOverviewData drops the coverage block, the
	// auto-scope hook (insertAssets) is skipped, and add_task_scope/list_untested_assets
	// are filtered out of the agent's tool list. The scope field stays regardless.
	coverageDisabled bool
	// boundedView 决定 graph_overview/planner 预取默认走有界黑板视图还是完整态势。
	// nil = true（保持 0.9.2 默认）；server 注入设置项，每轮现读。
	boundedView       func() bool
	workerConcurrency int // host worker pool limit; drives frontier soft/hard backpressure caps
	// execService（P13）由 host 注入：长任务执行的托管后端。nil = 未接线，
	// 四个执行工具会返回可读拒绝而不是静默消失。
	execService ExecService
	// ownerNode is the exploration node that writes attach to: assets this run
	// touches get anchored to it as lineage/provenance (NOT visibility — the asset
	// graph is global and shared). Worker = its claimed intent; planner = begin root.
	ownerNode int64
	// ownerIsIntent marks ownerNode as the intent this run currently owns (worker).
	// Only then do write-back tools enforce an explicit intent_id: a reused worker
	// slot keeps other intents' history, and a stale id must not re-attach today's
	// facts/findings to a finished intent. Planner's owner is the origin fact, so it
	// must stay exempt.
	ownerIsIntent bool
	GoalMet       bool
	Reason        string
	writes        WriteCounts
	// evidenceVerifyMode controls the evidence gate. The zero value would be
	// Off, so NewToolSet initializes Warn; Block is opt-in from the host.
	evidenceVerifyMode EvidenceVerifyMode
	// killWork, if set, terminates a running work by intent id (engine callback,
	// wired by the planner). nil = the kill_work tool reports unavailable.
	killWork func(intentID int64) error
	// steerWork, if set, queues a mid-run course-correction for the work running an
	// intent id (engine callback, wired by the planner): the worker injects it before
	// its next tool call and re-plans, without being killed. nil = tool unavailable.
	steerWork func(intentID int64, msg string) error
	// resetPlannerContext, if set, clears the task planner's accumulated context
	// memory (hot session / last_round_note / transcript+noa segment) and wakes a
	// clean planning round when active. Wired only for MainAgent.
	resetPlannerContext func(ctx context.Context, clearTodos bool, reason string) (PlannerContextResetResult, error)
	// rotateEgressFn 是「切换 Clash 出口」的宿主回调；nil = 未配置（工具返回可读拒绝）。
	rotateEgressFn func(reason string) (string, error)
	// egressNodesFn/selectEgressNodeFn are host callbacks for explicit Clash node
	// selection. They are task-scoped: the host only exposes the task-bound group
	// and the default fallback group.
	egressNodesFn      EgressNodesFunc
	selectEgressNodeFn SelectEgressNodeFunc
	// enrich, if set, receives async auto-completion triggers (DNS resolve for a
	// domain, HTTP probe for a site). nil = no engine enrichment.
	enrich EnrichTrigger
	// notify, if set, wakes the task's planner after a graph change that should be
	// re-planned promptly (currently: a new hint). nil = no wake (the hint is still
	// stored and read on the next round triggered by other events). debounced.
	notify func()
	// notifyFinding, if set, wakes the task's planner when this run reports a finding,
	// carrying (intentID, summary) so the round can spell out which intent found what.
	// Wired for workers; nil elsewhere → falls back to notify (bare wake).
	notifyFinding func(intentID int64, summary string)
	// notifyFact, if set, wakes the planner with the semantic result of a fact write
	// (kind, intent/fact ids, summary, asset ids); nil in contexts that don't need it.
	notifyFact func(kind string, intentID, factID int64, summary string, assetIDs []int64)
	// notifyAsset, if set, wakes the planner after insert_assets registers assets.
	notifyAsset func(summary string)
	// llmVerifier, if set, asks a one-shot review for verify_evidence (deep=true).
	// It receives only the evidence digest, not the worker transcript; the host may
	// wrap it with task-provider accounting.
	llmVerifier func(ctx context.Context, prompt string) (string, error)
	// resumeTask, if set, revives the task after a graph change that should make a
	// stopped task run again (currently: set_goals adds a goal). It flips a terminal/
	// paused task back to running and (re)starts the engine loops — a plain notify()
	// can't, because the planner's terminal gate swallows wakes. Wired ONLY for the
	// main agent (human steering); nil for the goals decomposer and workers.
	resumeTask    func()
	notifyWorkers func()
	// notifyGoal, if set, wakes the planner AND records ONE "人新增了 N 个目标：…" trigger
	// for a whole set_goals call (batch-aware — one call, one trigger, not one per goal)
	// so the next round spells out the added goals (instead of the planner having to
	// spot new open goals in the overview). Wired ONLY for the main agent; nil for the
	// goals decomposer (round-0 has no running planner to inform) and workers → those
	// fall back to the bare notify.
	notifyGoal func(texts []string)
	// notifyHint, if set, wakes the planner AND records ONE "人新增了 N 条战略提示：…"
	// trigger for a whole add_hint call (batch-aware — one call, one trigger) so the next
	// round is told the round was fired by a new hint and spells the hint out, instead of
	// the planner having to spot it folded into the graph overview. Wired for the main
	// agent + cross-task orchestration; nil elsewhere → falls back to the bare notify.
	notifyHint func(texts []string)
	// notifyUserAsset, if set, wakes the planner immediately with an "asset" trigger
	// after mainagent/orchestrator widens task/company scope.
	notifyUserAsset func(string)
	// notifyWake, if set, reports intent ids whose payload.requires were just
	// satisfied by a fact/loot write (HoloCell 孢子唤醒). causeNodeID is the
	// evidence node that satisfied the last missing requirement.
	notifyWake func(wokenIntentIDs []int64, causeNodeID int64)
	// notifyPremiseInvalidated, if set, steers running intents whose prerequisite
	// fact was just superseded or contradicted.
	notifyPremiseInvalidated func(impactedIntentIDs []int64, causeNodeID, causeIntentID int64, summary string)
	// notifyRace, if set, reports a resolved race (HoloCell 赛马：先证者胜).
	notifyRace func(outcome db.RaceOutcome)
	// notifyPeerTechnique, if set, broadcasts a proven in-task bypass technique
	// or newly populated shared HTTP session to all other running sibling workers.
	notifyPeerTechnique func(ev PeerTechniqueEvent)
}

// PeerTechniqueEvent carries a verified in-task discovery (bypass technique,
// populated shared HTTP session, credential, foothold, finding, or shared intel
// fact) from one worker so the engine can immediately broadcast it as a
// non-blocking advisory to all other running sibling workers.
type PeerTechniqueEvent struct {
	Kind           string // technique | session | credential | foothold | finding | intel
	SourceIntentID int64
	FactID         int64
	Title          string
	Barriers       []string
	Steps          string
	Detail         string
	Session        string
	Host           string
	Severity       string
	VulnClass      string
	Username       string
	TechniqueKey   string
	CookieNames    []string
	HeaderNames    []string
}

// SetNotifyGoal wires the goal-add trigger callback (see ToolSet.notifyGoal). Set only
// by the main-agent chat, so runtime-added goals are announced to the planner by name.
func (t *ToolSet) SetNotifyGoal(fn func([]string)) { t.notifyGoal = fn }

// SetNotifyHint wires the hint-add trigger callback (see ToolSet.notifyHint). Set by
// the main-agent chat and cross-task orchestration, so a runtime-added hint fires a
// planner round announced by name instead of a bare wake.
func (t *ToolSet) SetNotifyHint(fn func([]string)) { t.notifyHint = fn }

// SetNotifyUserAsset wires the immediate asset-trigger callback after operator/mainagent/
// orchestrator scope expansion.
func (t *ToolSet) SetNotifyUserAsset(fn func(string)) { t.notifyUserAsset = fn }

// SetResumeTask wires the task-revive callback (see ToolSet.resumeTask). Set only by
// the main-agent chat, so runtime-added goals can pull a finished task back to running.
func (t *ToolSet) SetResumeTask(fn func()) { t.resumeTask = fn }

// SetNotify wires the planner-wake callback (see ToolSet.notify). Set by callers
// that hold the task handle (main-agent chat, cross-task orchestration).
func (t *ToolSet) SetNotify(fn func()) { t.notify = fn }

// SetNotifyWorkers wakes the per-intent worker dispatcher immediately when
// add_intent commits new claimable intents.
func (t *ToolSet) SetNotifyWorkers(fn func()) { t.notifyWorkers = fn }

// SetNotifyFinding wires the finding-wake callback (see ToolSet.notifyFinding).
func (t *ToolSet) SetNotifyFinding(fn func(int64, string)) { t.notifyFinding = fn }

// SetNotifyFact wires semantic fact-write triggers (fact/contradiction/negative/
// supersede). Set by the worker host; nil = no semantic wakeup.
func (t *ToolSet) SetNotifyFact(fn func(kind string, intentID, factID int64, summary string, assetIDs []int64)) {
	t.notifyFact = fn
}

// SetNotifyRace wires the race-resolution callback (see ToolSet.notifyRace).
func (t *ToolSet) SetNotifyRace(fn func(outcome db.RaceOutcome)) {
	t.notifyRace = fn
}

// SetNotifyWake wires the waiting-intent wake callback (see ToolSet.notifyWake).
func (t *ToolSet) SetNotifyWake(fn func(wokenIntentIDs []int64, causeNodeID int64)) {
	t.notifyWake = fn
}

// SetNotifyPremiseInvalidated wires the active steering callback for running
// intents whose premise was superseded or contradicted.
func (t *ToolSet) SetNotifyPremiseInvalidated(fn func(impactedIntentIDs []int64, causeNodeID, causeIntentID int64, summary string)) {
	t.notifyPremiseInvalidated = fn
}

// SetNotifyPeerTechnique wires the real-time sibling broadcast callback for
// verified bypass techniques and shared HTTP sessions.
func (t *ToolSet) SetNotifyPeerTechnique(fn func(ev PeerTechniqueEvent)) {
	t.notifyPeerTechnique = fn
}

// SetNotifyAsset wires a wakeup after insert_assets registers new assets.
func (t *ToolSet) SetNotifyAsset(fn func(string)) { t.notifyAsset = fn }

// SetLLMVerifier wires an optional one-shot review for verify_evidence.
// nil = deterministic checks only. The callback receives the caller's context.
func (t *ToolSet) SetLLMVerifier(fn func(context.Context, string) (string, error)) {
	t.llmVerifier = fn
}

// SetRotateEgressHandler wires the host's Clash egress rotation callback.
func (t *ToolSet) SetRotateEgressHandler(fn func(reason string) (string, error)) {
	t.rotateEgressFn = fn
}

// EnrichTrigger is the enrichment engine seen from the tool layer (see package
// enrich). Kept as an interface here to avoid coupling agent → enrich.
type EnrichTrigger interface {
	ResolveDomain(id int64, host string)
	ProbeSite(id int64, url string)
}

// WriteCounts breaks down what a worker persisted this run, by node kind, so the
// engine can log an accurate "wrote back" summary instead of lumping assets and
// findings under "facts" (record_fact → Facts, insert_assets → Assets,
// report_finding → Findings, report_foothold/report_credential → 战果; each
// element of a batch counts once).
type WriteCounts struct {
	Facts       int
	Assets      int
	Findings    int
	Footholds   int
	Credentials int
	Detections  int
	Artifacts   int
	Footprints  int
	// PlaybookFeedback 是本轮成功写入的打法实战反馈数（record_playbook_feedback 成功）。
	// 自动触发的打法验证意图可能只回报 worked/failed/inconclusive 而不产生事实/漏洞；
	// 计进 Total 让它按正常完成结算，而不是被误判为 no_output 反复重派。
	PlaybookFeedback int
	// ValidationAssets 是本轮"验证产出"锚定到的资产 id 集合（事实/发现/战果/
	// 检测/遗留物）。verify 意图绑定了多个资产时，引擎据此记录它实际验证了哪些，
	// 覆盖矩阵不再把没验证过的资产算成已测。
	ValidationAssets map[int64]bool
}

// noteValidationAssets 记录验证产出锚定的资产。
func (w *WriteCounts) noteValidationAssets(ids []int64) {
	if len(ids) == 0 {
		return
	}
	if w.ValidationAssets == nil {
		w.ValidationAssets = make(map[int64]bool, len(ids))
	}
	for _, id := range ids {
		if id > 0 {
			w.ValidationAssets[id] = true
		}
	}
}

// ValidationAssetIDs 返回排序后的验证锚定资产 id（稳定输出，便于落库与测试）。
func (w WriteCounts) ValidationAssetIDs() []int64 {
	if len(w.ValidationAssets) == 0 {
		return nil
	}
	out := make([]int64, 0, len(w.ValidationAssets))
	for id := range w.ValidationAssets {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ValidationTotal is the "verification result" subset: facts, findings, loot,
// detections and artifacts — everything except merely registered assets. A verify
// intent that only ran insert_assets proved nothing (see settleIntentState).
func (w WriteCounts) ValidationTotal() int {
	// 痕迹的登记/清理不是“验证了目标”，不计入验证产出。
	return w.Facts + w.Findings + w.Footholds + w.Credentials + w.Detections + w.Artifacts
}

// Total is every node persisted this run, regardless of kind — the
// "explored but persisted nothing" signal (Total == 0).
func (w WriteCounts) Total() int {
	return w.Facts + w.Assets + w.Findings + w.Footholds + w.Credentials + w.Detections + w.Artifacts + w.Footprints + w.PlaybookFeedback
}

// String renders the per-kind breakdown for logs, e.g. "事实1 资产25 漏洞0 据点1 凭据2".
func (w WriteCounts) String() string {
	s := fmt.Sprintf("事实%d 资产%d 漏洞%d 据点%d 凭据%d 检测%d 遗留物%d 痕迹%d",
		w.Facts, w.Assets, w.Findings, w.Footholds, w.Credentials, w.Detections, w.Artifacts, w.Footprints)
	if w.PlaybookFeedback > 0 {
		s += fmt.Sprintf(" 打法反馈%d", w.PlaybookFeedback)
	}
	return s
}

// Writes reports what this run wrote back, split by node kind (so the engine can
// tell "explored but persisted nothing" apart from a completed intent, and log an
// honest breakdown instead of calling assets/findings "facts").
func (t *ToolSet) Writes() WriteCounts { return t.writes }

func NewToolSet(ts *db.ExplorationStore, worker string) *ToolSet {
	return &ToolSet{ts: ts, worker: worker, evidenceVerifyMode: EvidenceVerifyWarn, httpPool: &httpTransportPool{transports: map[string]*http.Transport{}}}
}

type httpTransportPool struct {
	mu         sync.Mutex
	transports map[string]*http.Transport
	order      []string
}

// SetRunDir binds the current run's working directory for script-staging tools.
func (t *ToolSet) SetRunDir(dir string) { t.runDir = strings.TrimSpace(dir) }

// SetTaskRoot binds the task directory explicitly. Run dirs are intent- or
// agent-specific (tasks/<id>/iN or tasks/<id>), so filepath.Dir(runDir) is not a
// reliable way to find the task root.
func (t *ToolSet) SetTaskRoot(dir string) { t.taskRoot = filepath.Clean(strings.TrimSpace(dir)) }

// CloseHTTP releases idle connections held by this run's transport pool. The
// ToolSet lifetime is one planner/worker/main-agent run; keeping transports
// across runs would leak sockets between unrelated tasks.
func (t *ToolSet) CloseHTTP() {
	if t == nil {
		return
	}
	if t.httpPool == nil {
		return
	}
	t.httpPool.mu.Lock()
	transports := t.httpPool.transports
	t.httpPool.transports = map[string]*http.Transport{}
	t.httpPool.mu.Unlock()
	for _, tr := range transports {
		tr.CloseIdleConnections()
	}
}

func (t *ToolSet) taskRootDir() string {
	if strings.TrimSpace(t.taskRoot) != "" {
		return t.taskRoot
	}
	return taskRootFromRunDir(t.runDir)
}

// taskRootFromRunDir accepts only the two known layouts:
// <workDir>/tasks/<id> and <workDir>/tasks/<id>/<intent>. Anything else returns ""
// so a cookie jar can never be written to a shared parent directory.
func taskRootFromRunDir(runDir string) string {
	clean := filepath.Clean(strings.TrimSpace(runDir))
	if clean == "" || clean == "." || clean == string(filepath.Separator) {
		return ""
	}
	if filepath.Base(filepath.Dir(clean)) == "tasks" {
		return clean
	}
	if filepath.Base(filepath.Dir(filepath.Dir(clean))) == "tasks" {
		return filepath.Dir(clean)
	}
	return ""
}

// SetEvidenceVerifyMode changes the evidence gate for this tool set. Warn is the
// default; Block is deliberately opt-in to avoid rejecting legitimate non-HTTP
// evidence while the matching heuristics are being tuned.
func (t *ToolSet) SetEvidenceVerifyMode(mode EvidenceVerifyMode) { t.evidenceVerifyMode = mode }

// SetTaskID sets the PG task id on this ToolSet so that report_finding can
// dual-write to the standalone findings table (which survives task deletion).
func (t *ToolSet) SetTaskID(id int64) { t.taskID = id }

// SetMainSessionSeg marks this ToolSet as owned by MainAgent on conversation
// segment seg so intents dispatched via add_intent automatically report back
// to that MainAgent segment when the Worker settles.
func (t *ToolSet) SetMainSessionSeg(seg int) {
	if t == nil || seg < 0 {
		return
	}
	v := seg
	t.mainSeg = &v
}

// SetTaskClock 注入本轮的任务截止信息（nil/零值 = 没有期限，行为不变）。
func (t *ToolSet) SetTaskClock(tc TaskClock) { t.clock = tc }

// SetBoundedView 注入"默认态势是否裁剪为有界视图"的 resolver。nil = 有界（默认）。
func (t *ToolSet) SetBoundedView(fn func() bool) { t.boundedView = fn }

func (t *ToolSet) useBoundedView() bool { return t.boundedView == nil || t.boundedView() }

// SetCoverageEnabled records whether this task has the asset-coverage feature on
// (default enabled). Passing false makes graphOverviewData omit the coverage block
// and DropCoverageTools filter the two coverage-only tools out of the agent's tool
// list. It does NOT stop scope accumulation: insertAssets' auto-scope hook runs
// either way, because task_scope is the task's range boundary (the filter basis for
// asset queries), not merely a coverage denominator.
func (t *ToolSet) SetCoverageEnabled(enabled bool) { t.coverageDisabled = !enabled }

// CoverageDisabled reports whether the coverage feature is off for this task.
func (t *ToolSet) CoverageDisabled() bool { return t.coverageDisabled }

// coverageOnlyTools are the LLM tools that only make sense when asset coverage is
// on. When the feature is off they are filtered out of the agent's tool list so
// they neither pollute the prompt nor let the model build a disabled denominator.
// add_task_scope is deliberately NOT here: task_scope is the task's range boundary
// (the filter basis for asset queries), not merely a coverage denominator, so the
// agents that own范围定义 keep it either way — in lockstep with insertAssets'
// auto-scope hook, which also runs regardless of the switch.
var coverageOnlyTools = map[string]bool{"list_untested_assets": true}

// DropCoverageTools returns tools with the coverage-only ones removed when this
// task has the feature disabled; otherwise it returns tools unchanged.
func (t *ToolSet) DropCoverageTools(tools []actool.CoreTool) []actool.CoreTool {
	if !t.coverageDisabled {
		return tools
	}
	out := tools[:0:0]
	for _, tool := range tools {
		if coverageOnlyTools[tool.Name()] {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// Cross-task reuse: exported accessors returning the per-task tool logic bound to
// THIS ToolSet's store. Host-side orchestration tools build a ToolSet for an
// arbitrary task, then Call these — so cross-task reads/hint reuse the exact
// same logic as the in-task tools. (readTool ignores ToolContext, so Call(…,nil)
// is safe; add_hint is a writeTool but also doesn't deref the context here.)
func (t *ToolSet) GraphOverviewTool() actool.CoreTool      { return t.graphOverview() }
func (t *ToolSet) ListFindingsTool() actool.CoreTool       { return t.listFindings() }
func (t *ToolSet) GetWorkerTraceTool() actool.CoreTool     { return t.getWorkerTrace() }
func (t *ToolSet) ListWorkerTracesTool() actool.CoreTool   { return t.listWorkerTraces() }
func (t *ToolSet) SearchWorkerTracesTool() actool.CoreTool { return t.searchAllWorkerTraces() }
func (t *ToolSet) NodeDetailTool() actool.CoreTool         { return t.nodeDetail() }
func (t *ToolSet) AddHintTool() actool.CoreTool            { return t.addHint() }

// SetEnrich wires the async enrichment engine (DNS/HTTP auto-completion).
func (t *ToolSet) SetEnrich(e EnrichTrigger) { t.enrich = e }

// SetOwnerNode sets the exploration node that writes anchor to (worker: its
// intent node; planner/main: the begin root). Assets created/referenced while
// ownerNode is set are anchored to it as lineage (not visibility).
func (t *ToolSet) SetOwnerNode(id int64) { t.ownerNode = id }

// SetOwnerIntent marks the owner as the worker's current intent, enabling the
// stale-intent write-back guard (worker slot transcripts span multiple intents).
func (t *ToolSet) SetWriteAuthority(a db.WriteAuthority) { t.writeAuthority = &a }

func (t *ToolSet) SetOwnerIntent(id int64) {
	t.ownerNode = id
	t.ownerIsIntent = id > 0
}

// writeIntent resolves an explicit intent_id for a write-back tool. In a worker
// run, an empty id falls back to the current intent, and a different id is
// rejected: the slot's history still shows old intents, and silently attaching
// new results to them would corrupt the graph's yields edges.
func (t *ToolSet) writeIntent(raw json.RawMessage) (int64, error) {
	return t.writeIntentID(pid(raw))
}

func (t *ToolSet) writeIntentID(id int64) (int64, error) {
	if !t.ownerIsIntent || t.ownerNode <= 0 {
		return id, nil
	}
	if id <= 0 {
		return t.ownerNode, nil
	}
	if id != t.ownerNode {
		return 0, fmt.Errorf("intent_id=%d 不是当前运行的意图 #%d：槽位历史里的旧意图只作参考，写回只能挂当前意图", id, t.ownerNode)
	}
	return id, nil
}

// SetExecService 注入长任务执行服务（P13）；nil 表示本运行环境不支持后台执行。
func (t *ToolSet) SetExecService(svc ExecService) { t.execService = svc }

// submitToolMeta 优先使用支持结构化元数据的执行服务；旧实现或测试 fake 自动降级为
// Submit（丢掉 meta 与 tool 标签，行为不变）。meta 只用于据点/隧道面板索引，
// 不影响执行本身。
func (t *ToolSet) submitToolMeta(ctx context.Context, tool, command, desc string, timeout time.Duration, meta map[string]any) (ExecStatus, error) {
	if ms, ok := t.execService.(MetaExecService); ok {
		return ms.SubmitToolMeta(ctx, t.taskIDStr(), t.ownerNode, t.worker, tool, command, desc, timeout, meta)
	}
	return t.execService.Submit(ctx, t.taskIDStr(), t.ownerNode, t.worker, command, desc, timeout)
}

// BeginRound 把 ToolSet 上所有「轮级」状态重置为本轮初值。
//
// 为什么需要它：planner 正常路径每轮新建 ToolSet，这些字段天然是新的；但**热会话复用**
// 时 Session 的工具注册表固定在第 1 轮那个 ToolSet 上（SDK 的 NewSession 之后无法替换
// registry），于是第 2 轮起仍调用同一个闭包。不重置的话：
//   - GoalMet 残留 → 上一轮判定达成后，本轮所有 add_intent 被拒；
//   - writes 会跨轮累加，收尾统计失真。
//
// 每轮由 Planner.Plan 在调用模型之前调一次；热会话复用时调的是**会话工具闭包绑定的
// 那个** ToolSet（首轮创建的那个），而不是当轮新建的实例——见 planner.go 的 wireToolSet。
func (t *ToolSet) BeginRound(clock TaskClock, ownerNode int64) {
	t.GoalMet = false
	t.Reason = ""
	t.writes = WriteCounts{}
	t.clock = clock
	t.ownerNode = ownerNode
}

// anchorOwner records a lineage edge from this run's owner node to an asset
// (no-op if unset). Provenance only — the asset graph is global and shared, so
// this no longer affects which assets a task can read.
func (t *ToolSet) anchorOwner(assetID int64) {
	if t.ts != nil && t.ownerNode > 0 && assetID > 0 {
		_ = t.ts.Anchor(t.ownerNode, assetID)
	}
}

// pid parses an id that may arrive as a JSON number or string ("" / 0 → 0).
func pid(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimPrefix(strings.TrimSpace(s), "#")
		v, _ := strconv.ParseInt(s, 10, 64)
		return v
	}
	return 0
}

// pidList parses a list of ids (number|string), dropping zeros/invalids.
func pidList(raw []json.RawMessage) []int64 {
	var out []int64
	for _, r := range raw {
		if v := pid(r); v > 0 {
			out = append(out, v)
		}
	}
	return out
}

func obj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}
func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func boolp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func intp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func idp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

// coerceSchemaIntegerStrings normalizes numeric string arguments (e.g. "18863"
// or "#18863") to JSON integers wherever the tool schema expects type=integer,
// while leaving non-numeric strings untouched so actool.ValidateInput still
// rejects genuinely invalid inputs.
func coerceSchemaIntegerStrings(schema map[string]any, raw json.RawMessage) json.RawMessage {
	if schema == nil || len(raw) == 0 {
		return raw
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	coerced, changed := coerceValueForSchema(schema, v)
	if !changed {
		return raw
	}
	b, err := json.Marshal(coerced)
	if err != nil {
		return raw
	}
	return b
}

func coerceValueForSchema(schema map[string]any, v any) (any, bool) {
	if schema == nil {
		return v, false
	}
	typ, _ := schema["type"].(string)
	switch typ {
	case "integer":
		if s, ok := v.(string); ok {
			trimmed := strings.TrimPrefix(strings.TrimSpace(s), "#")
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
				return n, true
			}
		}
		return v, false
	case "object", "":
		m, ok := v.(map[string]any)
		if !ok {
			return v, false
		}
		props, _ := schema["properties"].(map[string]any)
		if len(props) == 0 {
			return v, false
		}
		changed := false
		for key, val := range m {
			ps, ok := props[key].(map[string]any)
			if !ok {
				continue
			}
			if nv, c := coerceValueForSchema(ps, val); c {
				m[key] = nv
				changed = true
			}
		}
		return m, changed
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return v, false
		}
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return v, false
		}
		changed := false
		for i, el := range arr {
			if nv, c := coerceValueForSchema(items, el); c {
				arr[i] = nv
				changed = true
			}
		}
		return arr, changed
	default:
		return v, false
	}
}

// normalizeSchemaForValidation converts Go-native required lists to JSON-style
// []any so actool.ValidateInput enforces them (it only understands decoded JSON
// arrays; the schema builders store required as []string).
func normalizeSchemaForValidation(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if k == "required" {
				switch req := val.(type) {
				case []string:
					arr := make([]any, len(req))
					for i, r := range req {
						arr[i] = r
					}
					out[k] = arr
					continue
				case []any:
					out[k] = req
					continue
				}
			}
			out[k] = normalizeSchemaForValidation(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, el := range x {
			out[i] = normalizeSchemaForValidation(el)
		}
		return out
	default:
		return v
	}
}

func prepareDomainToolInput(schema map[string]any, in json.RawMessage) (json.RawMessage, error) {
	coerced := coerceSchemaIntegerStrings(schema, in)
	validationSchema, _ := normalizeSchemaForValidation(schema).(map[string]any)
	if err := actool.ValidateInput(validationSchema, coerced); err != nil {
		return nil, err
	}
	return coerced, nil
}

func readTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		RawInput:    true,
		ReadOnly:    func(json.RawMessage) bool { return true },
		Concurrent:  func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			coerced, err := prepareDomainToolInput(schema, in)
			if err != nil {
				return actool.Errorf("Error: invalid tool input: " + err.Error()), nil
			}
			return run(ctx, coerced)
		},
	})
}

func writeTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		RawInput:    true,
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			coerced, err := prepareDomainToolInput(schema, in)
			if err != nil {
				return actool.Errorf("Error: invalid tool input: " + err.Error()), nil
			}
			return run(ctx, coerced)
		},
	})
}

// readExpTool / writeExpTool build a domain tool whose handler dereferences the
// task-bound ExplorationStore. Two ToolSets carry a nil store: the catalog's
// seed-only shell (never called) and the server-level one behind buildDomainReg,
// which the tools table can bind to ANY agent — including ones that never run
// inside a task (auto/pentest/reporter/自定义 agent/旁路提问). Refusing there
// keeps a mis-bound tool a bad tool call; without the guard it was a nil deref,
// and tool handlers run on the harness's own goroutine, so the panic is out of
// reach of every recover() in the server and kills the whole process.
func (t *ToolSet) readExpTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return readTool(name, desc, schema, t.needExploration(name, run))
}

func (t *ToolSet) writeExpTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return writeTool(name, desc, schema, t.needExploration(name, run))
}

// needExploration wraps a handler so it only runs with an exploration store.
// Tools that degrade more usefully than "unavailable" (report_finding points at
// add_task_hint, set_goals/set_constraints at the task itself) keep their own
// bespoke guard instead.
func (t *ToolSet) needExploration(name string, run func(context.Context, json.RawMessage) (actool.Result, error)) func(context.Context, json.RawMessage) (actool.Result, error) {
	return func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		if t.ts == nil {
			return actool.Errorf(name + " 需要任务上下文（探索图）：当前 agent 不在某个任务内运行，取不到任务的探索图，该工具不可用。请在任务内使用它，或改用带 task_id 的跨任务读取工具（get_task_node_detail / list_task_findings / get_task_graph 等）。"), nil
		}
		return run(ctx, in)
	}
}

func jsonResult(v any) (actool.Result, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return actool.Text(string(b)), nil
}

// PlannerTools is the read + intent-generation + goal-judgement tool set.
func (t *ToolSet) PlannerTools() []actool.CoreTool {
	tools := []actool.CoreTool{
		t.graphOverview(), t.blackboardView(), t.listFindings(), t.listFacts(), t.listLeads(), t.nodeDetail(), t.graphTrace(),
		// ARTEX planner exploration entries: the planner may register a finding it
		// already verified and widen task/company scope when the model decides to.
		t.addFinding(), t.addHypothesis(), t.setHypothesisState(), t.addTaskScope(), t.listTaskScope(), t.addCompanyScope(),
		// cold-digest §6.1: restore folded cold nodes (digest body → members → detail).
		t.expandDigest(),
		t.getWorkerOutput(), t.getWorkerTrace(), t.searchAllWorkerTraces(), t.readArtifactOutput(),
		// list_worker_traces 只作工具目录保留（defaultUnbound）：规划者用
		// search_all_worker_traces 已能翻全量轨迹，默认不再重复给。
		t.listWorkerTraces(),
		t.listGoals(), t.goalStatus(), t.goalBoard(), t.setGoalPrerequisite(), t.addIntent(), t.dropIntent(), t.reprioritizeIntents(), t.setExplorationFocus(), t.proveGoal(), t.goalMet(),
		// 依赖自救：改模式/拆边/重开失败意图。都是显式能力，不是新的默认闸门。
		t.setDependencyMode(), t.dropDependency(), t.reopenIntent(),
		// consume_hint：采纳战略提示后把它移出 active 窗口（否则每轮重复出现）。
		t.consumeHint(),
		t.acceptArtifactRisk(),
		// 目标侧痕迹：planner 收官前查看并决定接受风险；清理意图由 worker 执行。
		t.listFootprints(), t.acceptFootprintRisk(),
		// 补血缘：add_intent 漏传 parent_ids 时，把已建意图接回真实来源（不动节点、不丢产出）。
		t.linkIntentSource(),
		t.abandonGoal(),
		t.killWorkTool(), t.steerWorkTool(),
		// 执行类工具（run/wait/get/grep/cancel_execution、loot_*、foothold_exec、
		// tunnel_open、oast_*、cve_exploit）不在规划层：planner 不亲自打，执行写进
		// 意图交给 worker。report_finding 是例外且**仍然绑定**：只用于规划者用极少量
		// 只读检查直接、可复现地证实漏洞时（见 planner 正文）；其余观察用 add_intent
		// 的 observation 交接给 worker 验证，不能写成事实或漏洞。
		//
		// list_companies：查看企业列表 + scope + 资产数（拿 company_id / 理解归属范围）。
		t.listCompanies(),
		// list_assets：规划时按 DSL 检索全资产库（配合 list_untested_assets 的"范围内未测"视角，
		// 补上"按域名/指纹/端口/状态码等条件在整库里查"的能力）。
		t.listAssets(), t.assetNeighbors(), t.assetDossier(), t.blackboardQuery(), t.routeDossier(), t.searchPrecedents(), t.verifyEvidence(),
		// add_task_scope / add_company_scope（上面的 PlannerTools 首行）是 ARTEX 的
		// 扩面入口：planner 在有归属证据时可主动把根域/公司/子域/IP 纳入范围。
		// list_untested_assets：按需查本任务范围内未测资产(类型+分页)，自行决定补测。
		t.listUntestedAssets(),
		// ad_paths（P32）：读导入的域内采集结果推出的攻击路径（非特权账号 → 高价值目标）。
		t.adPaths(),
		// opsec_notes（P38）：派意图前查这一手预计会留下什么（事前知识库，与 P31 的实测分开）。
		t.opsecNotes(),
		// 只读知识查询留在规划层：开局就能按资产/指纹查已有打法与 CVE，避免重复探测。
		// record_playbook 归 playbook agent；record_playbook_feedback 保留在规划层，
		// 但真正执行打法后的结果仍由 worker 回报（规划者只回报它实际核对过的结果）。
		t.lookupPlaybooks(), t.recordPlaybookFeedback(), t.lookupCVEs(),
		// SRC 领域工具（只组命令/落脚本，规划层可用；真正执行仍由 worker/Bash 完成）。
		t.httpProbe(), t.jsAudit(), t.authRequest(), t.pocScaffold(),
		t.diffResponses(), t.apiContractTool(),
		// 移动设备只读态检测 / 证据校验（未绑定设备或非移动任务时由 server/assembly.go 剔除）。
		t.mobileDeviceStatus(), t.mobileEvidenceCheck(),
		// record_playbook 只作工具目录保留（defaultUnbound）：默认绑在 playbook agent，
		// 需要时可在工具页改绑；不放给 planner 默认使用。
		t.recordPlaybook(),
	}
	return tools
}
