package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	acperm "github.com/lin9527ya/Norma/permission"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
)

func payloadAttempts(p map[string]any) int {
	switch v := p["attempts"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

func kindMap(ids []int64, kinds map[int64]string) map[string]string {
	out := map[string]string{}
	for _, id := range ids {
		if k := kinds[id]; k != "" {
			out[strconv.FormatInt(id, 10)] = k
		}
	}
	return out
}

func compactIntentContract(c map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"mechanism", "route"} {
		if v, ok := c[k]; ok {
			out[k] = v
		}
	}
	if v, ok := c["produces"]; ok {
		out["produces"] = v
	}
	if s, ok := c["acceptance"].(string); ok && strings.TrimSpace(s) != "" {
		out["acceptance"] = clipLine(s, 240)
	}
	return out
}

func compactIntents(ns []*db.Node, parentsOf, yieldsOf map[int64][]int64, kindMaps ...map[int64]string) []map[string]any {
	var kinds map[int64]string
	if len(kindMaps) > 0 {
		kinds = kindMaps[0]
	}
	out := make([]map[string]any, 0, len(ns))
	for _, n := range ns {
		var p map[string]any
		_ = json.Unmarshal(n.Payload, &p)
		m := map[string]any{"id": n.ID, "summary": p["summary"], "state": n.State}
		if n.State == "open" && !n.CreatedAt.IsZero() {
			m["waiting_minutes"] = ageMinutesStable(n.CreatedAt)
			m["priority"] = n.Priority
			if n.Schedule != nil {
				m["schedule"] = n.Schedule
			}
		} else if n.Priority > 0 {
			m["priority"] = n.Priority
		}
		if ik, _ := p["intent_kind"].(string); strings.TrimSpace(ik) != "" {
			m["intent_kind"] = ik
			if ik == db.IntentKindPlaybookValidation {
				for _, key := range []string{"playbook_id", "playbook_title", "playbook_card_kind", "technique_key", "goal_unlinked_reason"} {
					if v, ok := p[key]; ok && v != nil {
						m[key] = v
					}
				}
			}
		}
		if parkReason, _ := p["park_reason"].(string); strings.TrimSpace(parkReason) != "" {
			m["park_reason"] = parkReason
		}
		if ra, _ := p["risk_area"].(string); strings.TrimSpace(ra) != "" {
			m["risk_area"] = ra
		}
		if deps, ok := p["depends_on"]; ok {
			m["depends_on"] = deps
		}
		if mode, ok := p["depends_on_mode"].(string); ok && strings.TrimSpace(mode) != "" {
			m["depends_on_mode"] = mode
		}
		if n.Inherited {
			m["source_task_id"] = n.SourceTaskID
			m["inherited"] = true
		}
		// asset_ids is the structured "which assets this direction covers" signal for
		// dedup; fall back to legacy payload keys (target_ids plural, then target_id
		// single) so intents stored before the rename still surface their anchors.
		if tg, ok := p["asset_ids"]; ok && tg != nil {
			m["asset_ids"] = tg
		} else if tg, ok := p["target_ids"]; ok && tg != nil {
			m["asset_ids"] = tg
		} else if tg, ok := p["target_id"]; ok && tg != nil && tg != "" {
			m["asset_ids"] = []any{tg}
		}
		if ps := parentsOf[n.ID]; len(ps) > 0 {
			m["parents"] = ps // 上游：本意图派生自哪些节点（多个事实可共同产生一个意图）
			if kinds != nil {
				if pk := kindMap(ps, kinds); len(pk) > 0 {
					m["parent_kinds"] = pk // id→kind：分清 goal / fact / finding
				}
			}
		}
		if ys := yieldsOf[n.ID]; len(ys) > 0 {
			m["yields"] = ys // 下游：本意图产生了哪些事实/发现
			if kinds != nil {
				if yk := kindMap(ys, kinds); len(yk) > 0 {
					m["yield_kinds"] = yk // id→kind：分清 fact / finding / loot
				}
			}
		}
		// 领取次数供判断续跑背景；重试是否换方向由新证据与实际进度决定。
		if att := payloadAttempts(p); att > 0 {
			m["attempts"] = att
			if lo, _ := p["last_outcome"].(string); lo != "" {
				m["last_outcome"] = lo
			}
		}
		// 意图的假设与验收标准是可选研究信息，不是字段填写/字数验收门。
		if h, _ := p["hypothesis"].(string); strings.TrimSpace(h) != "" {
			m["hypothesis"] = clipLine(h, 200)
		}
		if sc, _ := p["success_criteria"].(string); strings.TrimSpace(sc) != "" {
			m["success_criteria"] = clipLine(sc, 200)
		}
		if stop, _ := p["stop_condition"].(string); strings.TrimSpace(stop) != "" {
			m["stop_condition"] = clipLine(stop, 160)
		}
		if p["evidence_meta"] != nil {
			m["evidence_meta"] = p["evidence_meta"]
		}
		if cp, ok := compactIntentCheckpoint(p["checkpoint"]); ok {
			m["checkpoint"] = cp
		}
		if res, ok := compactIntentResult(p["result"]); ok {
			m["result"] = res
		}
		if n.LogicalSessionID != "" {
			m["logical_session_id"] = n.LogicalSessionID
			m["execution_generation"] = fmt.Sprint(n.ExecutionGeneration)
		}
		// 重启续跑标记必须让规划者看见：否则一条“被中断、等 worker 续跑”的
		// open 意图和普通陈旧队列长得一样，容易被 drop_intent 清掉。
		if resume, _ := p["resume_after_restart"].(bool); resume {
			m["resume_after_restart"] = true
			if slot, ok := p["resume_slot"].(float64); ok && slot > 0 {
				m["resume_slot"] = int(slot)
			}
		}
		if c, ok := p["contract"].(map[string]any); ok && len(c) > 0 {
			m["contract"] = compactIntentContract(c)
		}
		if r, _ := p["route"].(string); strings.TrimSpace(r) != "" {
			m["route"] = strings.TrimSpace(r)
		}
		out = append(out, m)
	}
	return out
}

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
		v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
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

func readTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		ReadOnly:    func(json.RawMessage) bool { return true },
		Concurrent:  func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return run(ctx, in)
		},
	})
}

func writeTool(name, desc string, schema map[string]any, run func(context.Context, json.RawMessage) (actool.Result, error)) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: name, Description: desc, Schema: schema,
		Permissions: func(context.Context, json.RawMessage, acperm.Context) acperm.Decision { return acperm.Allowed() },
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			return run(ctx, in)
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

// --- read tools (planner + worker) ---

func (t *ToolSet) graphOverview() actool.CoreTool {
	return t.readExpTool("graph_overview",
		"探索态势。默认返回有界黑板视图（真实总数与窗口分离、活动意图/最近知识/路线/增量事件）；detail=true 返回完整态势（字段多、token 高，需要折叠区/继承任务/AD 图等时用）。",
		obj(map[string]any{
			"detail":        map[string]any{"type": "boolean", "description": "true=完整态势；默认 false=有界黑板视图"},
			"change_cursor": str("真实变更游标ev1，覆盖旧节点更新/删除、边和证据；用上次change_cursor，跨任务拒绝，过期需resync"),
			"limit":         intp("变更窗口 1..100，默认 20"),
		}),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var a struct {
				ChangeCursor string `json:"change_cursor"`
				Detail       bool   `json:"detail"`
				Limit        int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &a)
			if a.Detail {
				return jsonResult(t.graphOverviewData())
			}
			if !t.useBoundedView() {
				return jsonResult(t.graphOverviewData()) // 关闭有界视图：默认即全量
			}
			return jsonResult(t.blackboardViewData(a.Limit, a.ChangeCursor))
		})
}

func (t *ToolSet) blackboardView() actool.CoreTool {
	return t.readExpTool("blackboard_view",
		"有界黑板视图：真实总数、活动意图（含 contract）、最近知识、路线聚合与增量事件。窗口不是全量；更早的详情用 graph_overview(detail=true) / list_facts / list_worker_traces 翻页。",
		obj(map[string]any{
			"change_cursor": str("真实变更游标ev1，覆盖旧节点更新/删除、边和证据；用上次change_cursor，跨任务拒绝，过期需resync"),
			"limit":         intp("变更窗口 1..100，默认 20"),
		}),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var a struct {
				ChangeCursor string `json:"change_cursor"`
				Limit        int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &a)
			return jsonResult(t.blackboardViewData(a.Limit, a.ChangeCursor))
		})
}

// recentDoneCap 是态势里 recent_done_intents 的窗口。
//
// 12 太小：上百意图的任务里已结束意图有 50~80 条，12 条窗口之外的既不在折叠摘要里、
// 也不在常规视野里，planner 会把试过的方向当新方向重派（实测任务 5：86 条已结束，
// 62% 不在任何可见窗口）。30 条覆盖绝大多数任务；更旧的用 list_worker_traces 翻页。
const recentDoneCap = 30

// 折叠区意图索引的体积上限：摘要截 60 字、最多 100 条。超出只给计数——上百条意图的
// 任务里，全量索引会挤占真正有用的态势内容，更旧的走 list_worker_traces。
//
// 60 字的依据（实测任务 6 的 45 条折叠意图）：
//
//	摘要 40 字 → 3.7k 字符；60 字 → 4.6k；80 字 → 5.5k；100 字 → 6.4k
//
// 60 字已能写清「对哪个入口、做什么测试」；再长主要是结论细节，那些看 expand_digest
// 更合适。按 100 条上限估算，最坏约 1 万字符（≈3–4k token）/轮。
const (
	foldedIntentSummaryMax = 60
	foldedIntentsCap       = 100
)

// recentFactsCap 是态势里 recent_facts 的窗口。它只是「最新一窗」，不是全部——
// 超过窗口时概览会给出 recent_facts_next_before，让 planner 用 list_facts 接着翻。
const recentFactsCap = 20

// graphOverviewData computes the distilled situational snapshot shared by the
// graph_overview tool and the planner's wake-up prompt (which pre-injects it so
// the model needn't spend a turn calling the tool — every plan round starts with
// an empty context and always needs this first).
func (t *ToolSet) graphOverviewData() map[string]any {
	return t.snapshotProjection(func(view *ToolSet) map[string]any {
		out := view.graphOverviewDataInternal()
		view.projectionContract(out)
		if version, err := view.ts.BlackboardVersion(context.Background()); err == nil {
			out["revision"] = version.RevisionString()
			out["change_cursor"] = version.Cursor()
		}
		return out
	})
}

// graphOverviewDataForWorker returns a lean worker-tailored situational slice
// omitting planner-only scheduling queues, cold-graph digests, and full history.
func (t *ToolSet) graphOverviewDataForWorker() map[string]any {
	return t.snapshotProjection(func(view *ToolSet) map[string]any {
		return view.workerSituationData()
	})
}

// blackboardViewData is the bounded read-side projection used by the planner's
// pre-fetched situation block and the blackboard_view tool. It keeps the real
// totals separate from display windows, adds revision/event cursor/route
// aggregation, and drops bulky derived sections that are one detail call away.
func (t *ToolSet) blackboardViewData(limit int, cursor ...string) map[string]any {
	return t.blackboardViewInternal(limit, false, cursor...)
}

// blackboardDeltaData builds a lightweight incremental projection for warm Planner
// hot sessions whose Turn 1 already holds the full baseline snapshot. Falls back
// seamlessly to the full view when change history requires a resync.
func (t *ToolSet) blackboardDeltaData(limit int, cursor ...string) map[string]any {
	return t.blackboardViewInternal(limit, true, cursor...)
}

func (t *ToolSet) blackboardViewInternal(limit int, deltaOnly bool, cursor ...string) map[string]any {
	if !t.ts.InReadSnapshot() {
		return t.snapshotProjection(func(view *ToolSet) map[string]any {
			return view.blackboardViewInternal(limit, deltaOnly, cursor...)
		})
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	var changeCursor string
	if len(cursor) > 0 {
		changeCursor = cursor[0]
	}
	version, verr := t.ts.BlackboardVersion(context.Background())
	cacheKey := ""
	if verr == nil {
		cacheKey = fmt.Sprintf("%d|%d|%s|%s|%d|%t|%s|%d", t.ts.ID(), t.taskID, t.worker, version.Epoch, version.Revision, deltaOnly, changeCursor, limit)
		if cached := projectionCacheGet(cacheKey); cached != nil {
			t.overlayExternalProjection(cached, deltaOnly)
			return cached
		}
	}
	changes, cerr := t.ts.BlackboardChanges(context.Background(), changeCursor, limit)
	if cerr != nil {
		return map[string]any{"read_status": db.ReadStatus{State: "unknown"}, "error": cerr.Error()}
	}
	if deltaOnly && !changes.Resync {
		out := t.blackboardDeltaCore(limit, changes)
		applyProjectionBudget(out)
		markTruncatedSections(out)
		if cacheKey != "" && out["error"] == nil {
			projectionCachePut(cacheKey, out)
		}
		return out
	}
	// Full bounded path: used on Turn 1, explicit full view, resync, and every 5th reconcile round.
	out := t.graphOverviewDataInternalWithAttention(true)
	// Capture totals, full route aggregation, and compact related_tasks summary
	// BEFORE pruning/truncating display windows so routes reflect the true graph
	// rather than only the truncated window.
	totals := map[string]any{}
	if states, err := t.ts.CountIntentStates(); err == nil {
		// deleted 是规划者主动丢弃的方向：保留在任务页/播报板审计，但不进入
		// planner 的活跃意图摘要计数。
		delete(states, db.StateIntentDeleted)
		totals["intents"] = states
	}
	if v, ok := out["facts"]; ok {
		totals["facts"] = v
	}
	if v, ok := out["findings_total"]; ok {
		totals["findings"] = v
	}
	if v, ok := out["findings_confirmed_total"]; ok {
		totals["confirmed_findings"] = v
	}
	if v, ok := out["footholds_total"]; ok {
		totals["footholds"] = v
	}
	if v, ok := out["credentials_total"]; ok {
		totals["credentials"] = v
	}
	if v, ok := out["edges_total"]; ok {
		totals["edges"] = v
	}
	if v, ok := out["frontier_open"]; ok {
		totals["open_intents"] = v
	}
	if v, ok := out["done_intents_total"]; ok {
		totals["done_intents"] = v
	}
	if v, ok := out["claimable_intents"]; ok {
		totals["claimable"] = v
	}
	routes := blackboardRoutes(out)
	// blackboardRoutes only sees graphOverview's capped intent window. Replace the
	// counts with a full graph GROUP BY so a long-running route cannot disappear
	// from the route fairness view just because its recent intents fell outside the
	// display window. Local summaries are merged back when available.
	if stats, rerr := t.ts.RouteDistribution(20); rerr == nil && len(stats) > 0 {
		local := map[string]map[string]any{}
		for _, r := range routes {
			if name, ok := r["route"].(string); ok {
				local[name] = r
			}
		}
		global := make([]map[string]any, 0, len(stats))
		for _, st := range stats {
			m := map[string]any{
				"route": st.Route, "intents": st.Intents, "open": st.Open,
				"running": st.Running, "done": st.Done,
			}
			if l := local[st.Route]; l != nil {
				if recent, ok := l["recent"]; ok {
					m["recent"] = recent
				}
			}
			global = append(global, m)
		}
		routes = global
	}
	var relatedSummary []map[string]any
	if rt, ok := out["related_tasks"].([]map[string]any); ok {
		totals["related_tasks"] = len(rt)
		totals["related_tasks_total"] = len(rt)
		for _, item := range rt {
			if len(relatedSummary) >= 8 {
				break
			}
			brief := map[string]any{}
			for _, field := range []string{"task_id", "name", "description", "findings_total", "footholds_total", "credentials_total", "facts"} {
				if v, exists := item[field]; exists {
					brief[field] = v
				}
			}
			if len(brief) > 0 {
				relatedSummary = append(relatedSummary, brief)
			}
		}
	}

	// Bulky/derived sections stay available through graph_overview(detail=true).
	for _, k := range []string{
		"folded_facts", "folded_intents", "folded_intents_note",
		"related_tasks", "cold_digests_more",
	} {
		delete(out, k)
	}
	if len(relatedSummary) > 0 {
		out["related_tasks_summary"] = relatedSummary
	}
	t.populatePortfolioSignals(out)
	truncateMaps := func(key string, n int) {
		if arr, ok := out[key].([]map[string]any); ok && len(arr) > n {
			out[key] = arr[:n]
		}
	}
	truncateMaps("open_intents", 16)
	truncateMaps("running_intents", 10)
	truncateMaps("paused_intents", 8)
	truncateMaps("recent_done_intents", 12)
	truncateMaps("recent_facts", 20)
	truncateMaps("finding_list", 15)
	truncateMaps("footholds", 10)
	truncateMaps("credentials", 10)
	truncateMaps("cold_digests", 5)
	truncateMaps("hints", 20)
	truncateMaps("goals", 20)
	for _, key := range []string{"matching_playbooks", "matching_cves", "company_knowledge"} {
		if arr, ok := out[key].([]string); ok && len(arr) > 5 {
			out[key] = arr[:5]
		}
	}

	out["totals"] = totals
	out["routes"] = routes
	// The revision change feed is the only incremental cursor; the old node-id
	// cursor could not see updates to existing nodes and is gone.
	bbMeta := map[string]any{
		"revision": changes.Revision,
	}
	out["blackboard"] = bbMeta
	out["changes"] = changes.Changes
	out["revision"] = changes.Revision
	out["change_cursor"] = changes.Cursor
	out["changes_status"] = changes.Status
	out["resync_required"] = changes.Resync
	t.projectionContract(out)
	applyProjectionBudget(out)
	markTruncatedSections(out)
	if cacheKey != "" && out["error"] == nil {
		projectionCachePut(cacheKey, out)
	}
	return out
}

func primaryParentIDValue(value any) int64 {
	raw, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	var parents []json.RawMessage
	if json.Unmarshal(raw, &parents) != nil {
		return 0
	}
	var first int64
	for _, raw := range parents {
		if id := pid(raw); id > 0 && (first == 0 || id < first) {
			first = id
		}
	}
	return first
}

// blackboardRoutes groups the visible intents by contract.route (falling back to
// risk_area) so the planner can see which chains are open/running/done without
// reading every intent. The summaries are intentionally bounded.
func blackboardRoutes(overview map[string]any) []map[string]any {
	type routeGroup struct {
		route     string
		intents   int
		open      int
		running   int
		done      int
		summaries []map[string]any
	}
	groups := map[string]*routeGroup{}
	order := []string{}
	add := func(items []map[string]any) {
		for _, it := range items {
			route := ""
			if c, ok := it["contract"].(map[string]any); ok {
				route, _ = c["route"].(string)
			}
			if strings.TrimSpace(route) == "" {
				route, _ = it["risk_area"].(string)
			}
			if strings.TrimSpace(route) == "" {
				route, _ = it["route"].(string)
			}
			if strings.TrimSpace(route) == "" {
				if aid := firstAssetIDValue(it["asset_ids"]); aid > 0 {
					route = fmt.Sprintf("asset:%d", aid)
				}
			}
			if strings.TrimSpace(route) == "" {
				if pid := primaryParentIDValue(it["parents"]); pid > 0 {
					route = fmt.Sprintf("parent:%d", pid)
				}
			}
			if strings.TrimSpace(route) == "" {
				route = "unrouted"
			}
			route = strings.TrimSpace(route)
			g := groups[route]
			if g == nil {
				g = &routeGroup{route: route}
				groups[route] = g
				order = append(order, route)
			}
			g.intents++
			switch it["state"] {
			case "open":
				g.open++
			case "running":
				g.running++
			case "paused":
				g.open++
			default:
				g.done++
			}
			if len(g.summaries) < 3 {
				summary, _ := it["summary"].(string)
				g.summaries = append(g.summaries, map[string]any{
					"id": it["id"], "state": it["state"], "summary": clipLine(summary, 80),
				})
			}
		}
	}
	for _, key := range []string{"open_intents", "running_intents", "paused_intents", "recent_done_intents"} {
		items, _ := overview[key].([]map[string]any)
		add(items)
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := groups[order[i]], groups[order[j]]
		if a.intents != b.intents {
			return a.intents > b.intents
		}
		return a.route < b.route
	})
	out := make([]map[string]any, 0, len(order))
	for _, route := range order {
		if len(out) >= 15 {
			break
		}
		g := groups[route]
		out = append(out, map[string]any{
			"route": g.route, "intents": g.intents,
			"open": g.open, "running": g.running, "done": g.done,
			"recent": g.summaries,
		})
	}
	return out
}

func firstAssetIDValue(raw any) int64 {
	switch ids := raw.(type) {
	case []int64:
		if len(ids) > 0 && ids[0] > 0 {
			return ids[0]
		}
	case []any:
		if len(ids) > 0 {
			switch v := ids[0].(type) {
			case float64:
				if int64(v) > 0 {
					return int64(v)
				}
			case int64:
				if v > 0 {
					return v
				}
			case int:
				if v > 0 {
					return int64(v)
				}
			case string:
				if id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && id > 0 {
					return id
				}
			}
		}
	}
	return 0
}

// graphHealth 是图体检的轻量摘要：每 30 秒最多跑一次 AuditGraph（8 类检查），
// 把问题计数与最严重的几条带进态势。没有它，依赖环/饥饿/死依赖只在启动日志里。
type graphHealthEntry struct {
	at   time.Time
	data map[string]any
}

var graphHealthCache sync.Map // exploration id → graphHealthEntry

// DeleteGraphHealth clears cached health stats when a task/exploration is removed.
func DeleteGraphHealth(expID int64) {
	if expID > 0 {
		graphHealthCache.Delete(expID)
	}
}

func (t *ToolSet) graphHealth() map[string]any {
	if t.ts == nil {
		return nil
	}
	key := t.ts.ID()
	if v, ok := graphHealthCache.Load(key); ok && !t.ts.InReadSnapshot() {
		if e, ok := v.(graphHealthEntry); ok && time.Since(e.at) < 30*time.Second {
			return e.data
		}
	}
	rep, err := t.ts.AuditGraph()
	if err != nil || rep == nil || len(rep.Counts) == 0 {
		return nil
	}
	total := 0
	for _, n := range rep.Counts {
		total += n
	}
	data := map[string]any{"issues": total, "counts": rep.Counts, "read_status": db.ReadSetStatus(int64(total), len(rep.Issues), "audit_graph"), "cycle_unit": "cyclic_strongly_connected_component"}
	if len(rep.Issues) > 0 {
		n := len(rep.Issues)
		if n > 3 {
			n = 3
		}
		list := make([]map[string]any, 0, n)
		for _, is := range rep.Issues[:n] {
			list = append(list, map[string]any{"code": is.Code, "severity": is.Severity, "detail": clipLine(is.Detail, 160)})
		}
		data["top"] = list
	}
	if !t.ts.InReadSnapshot() {
		graphHealthCache.Store(key, graphHealthEntry{at: time.Now(), data: data})
	}
	return data
}

func (t *ToolSet) graphOverviewDataInternal() map[string]any {
	return t.graphOverviewDataInternalWithAttention(true)
}

// graphOverviewDataInternalWithAttention is the same projection without the
// planner-only attention recall queries for worker runs: those queries are cheap
// but pointless when the resulting keys are stripped immediately afterwards.
func (t *ToolSet) graphOverviewDataInternalWithAttention(attention bool) map[string]any {
	out := map[string]any{}
	// goals/hints folded in so the planner needn't call list_goals/list_hints
	// each round. Goals now carry their structural coverage (linked intents and
	// proves edges) so the planner can see which goal is actually being served.
	t.populateGoalsAndHints(out, 100)
	// P23 公司级知识：同公司其它任务沉淀的已确认结论（只读背景）。**刻意不与本任务图混同**：
	// "别的任务测过 X"不等于"本任务测过 X"，所以单独一段 + 一句说明，不参与本任务去重。
	if ks := t.companyKnowledgeRows(); len(ks) > 0 {
		lines := make([]string, 0, len(ks))
		for _, k := range ks {
			lines = append(lines, renderKnowledgeLine(k))
		}
		out["company_knowledge"] = lines
		out["company_knowledge_note"] = "同公司他任务只读先验，不代表本任务已测过"
	}
	// 指纹打法库（全局）：本任务范围内出现的技术栈/favicon 命中过哪些"同类目标打穿"的打法。
	// 与上面公司知识的分工：那个按客户、这个是跨客户的**指纹匹配**；同样只作先验——
	// 历史命中不等于目标有洞，动手前仍要确认指纹一致并实际触发。
	if t.as != nil && t.taskID > 0 {
		if lines := t.playbookLines(); len(lines) > 0 {
			out["matching_playbooks"] = lines
			out["matching_playbooks_note"] = "指纹匹配先验（非证据）；详情查 lookup_playbooks，验证后 record_playbook_feedback"
		}
	}
	// CVE 库：按本任务范围内资产的指纹/产品/版本匹配。只展示精确版本或强指纹的
	// 高置信度旁路线索，不让无版本猜测抢占目标自身功能实测主航道。
	if t.as != nil && t.taskID > 0 {
		if matches, err := t.as.MatchCVEsForTask(t.taskID, 6); err == nil {
			if filtered := highConfidenceCVEMatches(matches, 2); len(filtered) > 0 {
				lines := make([]string, 0, len(filtered))
				for _, m := range filtered {
					lines = append(lines, renderCVEMatchLine(m))
				}
				out["matching_cves"] = lines
				out["matching_cves_note"] = "高置信度精确版本/强指纹 CVE 旁路线索（非证据，不替代目标自身功能/行为实测）；详情查 lookup_cves"
			}
		}
	}
	t.populateAttackSurfaceSummary(out)
	// Edge total comes from COUNT(*), while parent/yield/fact/loot lineage for
	// displayed windows uses scoped SQL edge queries instead of truncating at 5000 edges.
	if total, eerr := t.ts.CountEdges(); eerr == nil {
		out["edges_total"] = total
	}
	// cold-digest §6: members folded into an active digest are shown via cold_digests
	// (below), not the flat recent_* lists. `covered` maps member id → its digest id.
	// §6 render-time revival check: a covered member that has become hot again (a new
	// intent derived from it) must reappear this round — so `hidden` folds a member out
	// only when it is covered AND still cold.
	covered, _ := t.ts.CoveredMembers()
	// Render-time hot set (ancestor of a live intent / fact under a live intent).
	// §6 revival check: a covered member that revived (now hot) must NOT stay folded
	// — hidden() only folds a member out when it is covered AND still cold. Computed
	// in SQL from edge structure alone; nil map degrades safely.
	var hotAtRender map[int64]bool
	if hot, err := t.ts.HotNodeIDs(); err == nil {
		hotAtRender = hot
	}
	hidden := func(id int64) bool { _, c := covered[id]; return c && !hotAtRender[id] }
	const openIntentsCap = 30
	fr, _ := t.ts.FrontierForConcurrency(db.DispatchBatchSize, t.effectiveWorkerConcurrency()) // 与真实派发同一广度顺位；真实总数见 frontier_open
	all, _ := t.ts.ListByKind(db.KindIntent, 300)
	scores := map[int64]*db.IntentScheduleExplanation{}
	order := []int64{}
	for _, n := range fr {
		scores[n.ID] = n.Schedule
		order = append(order, n.ID)
	}
	for _, n := range all {
		n.Schedule = scores[n.ID]
	}
	out["dispatch_order"] = order
	if total, ierr := t.ts.CountByKindExcludingState(db.KindIntent, db.StateIntentDeleted); ierr == nil {
		out["intents_total"] = total
		if total > len(all) {
			out["intents_window_note"] = fmt.Sprintf("意图列表只取最新 %d 条（共 %d 条）；更旧的用 list_worker_traces 翻页。", len(all), total)
		}
	}
	// 展示用「全部 open」而不是 frontier：被前置挡住的意图**也是 planner 要看见的**
	// ——它得知道"我派了、但它在等谁"，否则只会反复重派或以为系统没跑。
	// 排序与生产调度对齐：已进入 rankedFrontier 的队头按 dispatch rank 排最前，其余按 priority/id 兜底。
	rankOf := make(map[int64]int, len(order))
	for i, id := range order {
		rankOf[id] = i + 1
	}
	var openIntents []*db.Node
	for _, n := range all {
		// 自动打法验证是独立辅助队列（priority 6，可能成百张）；不塞进 open_intents
		// 展示窗口，避免 #500 张验证卡把普通探索方向挤出前 30 行。数量在
		// validation_*_intents 字段单独给出，worker 仍会按配额消化。
		if n.State == "open" && !db.IntentIsPlaybookValidation(n) {
			openIntents = append(openIntents, n)
		}
	}
	sort.SliceStable(openIntents, func(i, j int) bool {
		ri, rj := rankOf[openIntents[i].ID], rankOf[openIntents[j].ID]
		if (ri > 0) != (rj > 0) {
			return ri > 0
		}
		if ri > 0 && rj > 0 && ri != rj {
			return ri < rj
		}
		if openIntents[i].Priority != openIntents[j].Priority {
			return openIntents[i].Priority > openIntents[j].Priority
		}
		return openIntents[i].ID < openIntents[j].ID
	})
	if len(openIntents) > openIntentsCap {
		openIntents = openIntents[:openIntentsCap]
	}
	var running, recentDone, pausedIntents []*db.Node
	for _, n := range all {
		switch n.State {
		case "running":
			running = append(running, n)
		case "paused":
			if !hidden(n.ID) {
				pausedIntents = append(pausedIntents, n)
			}
		case "done", "negative", "out-of-scope", "blocked", "exhausted", "stopped", "no_output":
			if hidden(n.ID) {
				continue // in a cold_digest and still cold — shown via cold_digests (§6.2)
			}
			if db.IntentIsPlaybookValidation(n) {
				continue // 自动验证回执不占 planner 的 recent_done 窗口
			}
			recentDone = append(recentDone, n) // 最新在前（all 按 id 降序）；折叠的已剔除，输出时截最新 N
		}
	}
	if len(recentDone) > recentDoneCap {
		recentDone = recentDone[:recentDoneCap]
	}
	parentsOf, yieldsOf, lineageKinds := scopedIntentLineage(t.ts, openIntents, running, pausedIntents, recentDone)
	out["open_intents"] = compactIntents(openIntents, parentsOf, yieldsOf, lineageKinds)
	t.populatePortfolioSignals(out)
	out["running_intents"] = compactIntents(running, parentsOf, yieldsOf, lineageKinds)
	// paused 既不是"待领"也不是"已结束"：此前三个桶都不收它，planner 在态势里完全看不到，
	// 容易把一条被人为暂缓的方向当成从未派过而重派。
	if len(pausedIntents) > 0 {
		out["paused_intents"] = compactIntents(pausedIntents, parentsOf, yieldsOf, lineageKinds)
	}
	// 队列深度与容量：planner 判断"还能不能再派"唯一该看的数。
	// frontier_open 是 open 总数；claimable_intents 是真正能派的数。
	// blocked_open_intents 只在 strict 活跃前置/环/暂停时非零，是显性的"有 open 但领不了"信号。
	if snap, err := t.ts.IntentDispatchSnapshot(); err == nil {
		_, exploreClaimable := snap.ExploreWorkCounts()
		out["claimable_intents"] = exploreClaimable
		out["frontier_open"] = snap.ExploreOpen
		out["validation_open_intents"] = snap.ValidationOpen
		out["validation_claimable_intents"] = snap.ValidationClaimable
		out["validation_running_intents"] = snap.ValidationRunning
		out["waiting_intents"] = snap.Waiting // 休眠等前置：不可领但未结束，明细见 waiting_intent_list
		out["blocked_open_intents"] = snap.Blocked
		out["strict_blocked_intents"] = snap.Blocked
		if snap.Blocked > 0 {
			if blocked, berr := t.ts.ListBlockedOpenIntents(10); berr == nil && len(blocked) > 0 {
				out["blocked_intents"] = blocked
			}
		}
	} else if claimable, cerr := t.ts.CountClaimableIntents(); cerr == nil {
		out["claimable_intents"] = claimable
	}
	// done_intents_total：已结束意图（done/blocked/exhausted）总数，与 recent_done_intents
	// 平行命名——后者只是它的最新窗口截断视图。两键并排即自描述："看到的是 N/总数"，
	// 让 planner 去重时别把"没显示"当成"没派过"，无需在提示词里另行解释。
	if dt, err := t.ts.CountFinishedIntents(); err == nil {
		out["done_intents_total"] = dt
	}
	// frontier_open：普通探索开放意图真实总数（不含自动打法验证队列；open_intents
	// 只是其中优先级最高的前 N 条截断视图）。快照失败时退回计数。
	if _, ok := out["frontier_open"]; !ok {
		if fo, err := t.ts.CountOpenIntents(); err == nil {
			out["frontier_open"] = fo
		} else {
			out["frontier_open"] = len(fr)
		}
	}
	if fo, ok := out["frontier_open"].(int); ok && fo < 0 {
		out["frontier_open"] = len(fr)
	}
	// findings (confirmed vulns) and facts (worker exploration results) are
	// now distinct node kinds. recent_facts surfaces fact summaries (esp.
	// negative results) so the planner sees them in one call; full content
	// via node_detail(id).
	//
	// 计数走 COUNT 而不是 len(列表)：ListByKind 有行数上限，任务超过上限后 len() 报的是
	// 截断窗口的大小而不是总数——findings_total 是目标判定的依据，不能骗人。findings 列表
	// 只取要展示的那一窗（findingListCap），也不必为此多拉行。
	const findingListCap = 15
	// 只数仍然有效的漏洞（撤回/误报/重复/排除已关闭）：findings_total 是目标判定的
	// 依据，把被推翻的结论算进去会让 planner 误以为目标已达成。
	vulnNodes, _ := t.ts.ListActiveFindings(findingListCap) // newest first
	factNodes, _ := t.ts.ListByKind(db.KindFact, 1000)      // newest first；recent_facts 的候选窗
	if total, err := t.ts.CountActiveFindings(); err == nil {
		out["findings_total"] = total // 活跃发现（含 pending/候选）；确认数量看 findings_confirmed_total
	} else {
		out["findings_total"] = len(vulnNodes)
	}
	if total, err := t.ts.CountConfirmedFindings(); err == nil {
		out["findings_confirmed_total"] = total // 已确认存在；量化目标核对用它，不用 findings_total
	}
	factsTotal := len(factNodes)
	if total, err := t.ts.CountByKind(db.KindFact); err == nil {
		factsTotal = total
	}
	out["facts"] = factsTotal // 探索事实/结论数（含否定结论）——真 COUNT，不是窗口长度
	// findings 是任务里最高价值的产物 → 概览带最新一窗（≤10 条，vulnNodes 已按 id 降序即最新在前），
	// 让 planner 每轮判目标时一眼看到最近确认的漏洞；全量/更早的用 list_findings 取。
	// 每条只留 {id, summary, from_intent?}：from_intent 是产生本漏洞的意图。
	// evidence/assets/vulnclass/severity/state 等仍可用 list_findings / node_detail(id) 取。
	// Full-task traces include both leads and proposal entries. A linked child
	// alone never proves that every branch in a fact was adopted.
	tracking, traceErr := t.ts.LeadTraceReport("", "", 20, 0)
	if traceErr != nil {
		out["lead_tracking_status"] = map[string]any{"state": "unknown", "error": traceErr.Error()}
	}
	producerTargetIDs := nodeSliceIDs(vulnNodes, factNodes)
	if tracking != nil {
		seenLeadFacts := make(map[int64]bool, len(producerTargetIDs))
		for _, id := range producerTargetIDs {
			seenLeadFacts[id] = true
		}
		for _, lead := range tracking.PendingPreview {
			if lead.FactID > 0 && !seenLeadFacts[lead.FactID] {
				seenLeadFacts[lead.FactID] = true
				producerTargetIDs = append(producerTargetIDs, lead.FactID)
			}
		}
	}
	factFrom, _ := t.ts.FactProducersForNodes(producerTargetIDs)
	childIntents, _ := t.ts.DerivedChildrenForNodes(nodeSliceIDs(factNodes))
	_ = t.ts.PopulateFindingStatuses(vulnNodes)
	findingList := make([]map[string]any, 0, findingListCap)
	for _, n := range vulnNodes {
		if len(findingList) >= findingListCap {
			break
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		m := map[string]any{"id": n.ID, "summary": fp["summary"]}
		if n.FindingStatus != "" {
			m["finding_status"] = n.FindingStatus
		}
		if from := factFrom[n.ID]; from > 0 {
			m["from_intent"] = from // 本漏洞由哪个意图产生
		}
		findingList = append(findingList, m)
	}
	out["finding_list"] = findingList
	// recent_facts：非折叠事实里最新的一窗（≤N，factNodes 按 id 降序即最新在前）。已折进
	// digest 且仍冷的（hidden）走 cold_digests，不在此重复。每条 {id, summary, from_intent?,
	// confidence?}；evidence 等详情用 node_detail(id)。更早的用 list_facts 翻。
	recentFacts := make([]map[string]any, 0, recentFactsCap)
	for _, n := range factNodes {
		if len(recentFacts) >= recentFactsCap {
			break
		}
		if hidden(n.ID) {
			continue // 已折进 digest 且仍冷 —— 见 cold_digests
		}
		m := compactNode(n)
		if from := factFrom[n.ID]; from > 0 {
			m["from_intent"] = from // 本事实由哪个意图产生
		}
		// confidence 带进概览：让规划者一眼看出哪条结论只是 inferred（尤其否定结论
		// 别当铁案）；evidence 较长，留给 node_detail(id)。
		var fp map[string]any
		if json.Unmarshal(n.Payload, &fp) == nil {
			if c, ok := fp["confidence"].(string); ok && c != "" {
				m["confidence"] = c
			}
			if pol, ok := fp["polarity"].(string); ok && pol != "" {
				m["polarity"] = pol // positive/negative/inconclusive：否定收尾不催办
			}
			if en, ok := fp["enables"].([]any); ok && len(en) > 0 {
				m["enables"] = en // 这条事实给了什么能力
			}
			if d, ok := fp["detail"].(string); ok {
				m["detail_len"] = len([]rune(d))
				if strings.TrimSpace(d) != "" {
					m["detail_excerpt"] = FenceUntrusted("事实观察", clipLine(d, 240))
				}
			}
			if e, ok := fp["evidence"].(string); ok && strings.TrimSpace(e) != "" {
				m["has_evidence"] = true
			}
			if pinned, _ := fp["pinned"].(bool); pinned {
				m["pinned"] = true
			}
		}
		recentFacts = append(recentFacts, m)
	}
	out["recent_facts"] = recentFacts
	// 续翻游标：recent_facts 只是最新一窗（还会跳过已折叠的），planner 此前看不出
	// "这是全部还是窗口"，也不知道该从哪里接着翻——只能自己猜 id。直接给下一页的
	// before，够不着时不给这个键（空键会让模型以为"有更多"却翻不动）。
	if len(recentFacts) > 0 && factsTotal > len(recentFacts) {
		out["recent_facts_next_before"] = recentFacts[len(recentFacts)-1]["id"]
		out["recent_facts_note"] = "窗口翻页用 list_facts(before=recent_facts_next_before)，全文用 node_detail(id)"
	}
	var branchReview []map[string]any
	recentLeads := make([]map[string]any, 0, 20)
	if tracking != nil {
		for _, lead := range tracking.PendingPreview {
			row := map[string]any{"id": lead.ID, "from_fact": lead.FactID, "state": lead.State, "kind": lead.Kind, "asset_ids": lead.AssetIDs,
				"age_min": ageMinutesStable(lead.FactCreatedAt)}
			addLeadTextPreview(row, lead.Text, lead.FactID)
			if source := factFrom[lead.FactID]; source > 0 {
				row["from_intent"] = source
			}
			recentLeads = append(recentLeads, row)
		}
		out["lead_tracking"] = tracking.Stats
		out["leads_total"] = tracking.Stats.Total
		out["leads_open"] = tracking.Stats.Pending
		out["leads_converted"] = tracking.Stats.Adopted
		out["leads_dismissed"] = tracking.Stats.Dismissed
		out["lead_tracking_status"] = map[string]any{"state": "complete"}
	}
	for _, n := range factNodes {
		if n.State == "origin" || n.State == "dismissed" {
			continue
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		factOpenLeads := 0
		if tracking != nil {
			factOpenLeads = tracking.OpenByFact[n.ID]
		}
		// A linked child only consumes its own question, not all observations in a
		// multi-branch fact. Keep a small review window instead of calling it wholly
		// consumed; lead-level converted/dismissed markers remain authoritative.
		if len(childIntents[n.ID]) > 0 && asText(fp["polarity"]) != factPolarityNeg && !hidden(n.ID) && len(branchReview) < 8 {
			if detail := strings.TrimSpace(asText(fp["detail"])); detail != "" {
				branchReview = append(branchReview, map[string]any{"id": n.ID, "summary": asText(fp["summary"]),
					"child_intent_ids": childIntents[n.ID], "open_leads": factOpenLeads,
					"detail_excerpt": FenceUntrusted("已部分接手的事实", clipLine(detail, 240))})
			}
		}
	}
	if len(branchReview) > 0 {
		out["branch_review_facts"] = branchReview
	}
	if len(recentLeads) > 0 {
		out["recent_leads"] = recentLeads
	}
	if unconsumed := t.buildSalientUnconsumedFacts(tracking, 12); len(unconsumed) > 0 {
		out["unconsumed_facts"] = unconsumed
	}
	if attention {
		t.attentionWindows(out, tracking)
		t.populateDriftSignals(out)
	}
	t.populateStrategicFrontier(out, tracking)
	if capCounts, err := t.ts.CapabilitiesTotals(); err == nil && len(capCounts) > 0 {
		out["capabilities"] = capCounts
	}
	// ruled_out：已否定的方向（否定事实 + ruled_out 发现），一行式，供 planner 避免重派。
	ruled := make([]map[string]any, 0, 8)
	for _, n := range factNodes {
		if len(ruled) >= 6 {
			break
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		if pol, _ := fp["polarity"].(string); pol == factPolarityNeg {
			ruled = append(ruled, map[string]any{"id": n.ID, "kind": "fact", "summary": clipLine(asText(fp["summary"]), 100)})
		}
	}
	if fs, err := t.ts.ListByKind(db.KindFinding, 200); err == nil {
		for _, n := range fs {
			if len(ruled) >= 8 {
				break
			}
			if n.State != "ruled_out" {
				continue
			}
			var fp map[string]any
			_ = json.Unmarshal(n.Payload, &fp)
			ruled = append(ruled, map[string]any{"id": n.ID, "kind": "finding", "summary": clipLine(asText(fp["summary"]), 100)})
		}
	}
	if len(ruled) > 0 {
		out["ruled_out"] = ruled
	}
	// folded_facts：折叠进冷摘要的事实索引（id + 截断摘要 + state + digest_id）。
	// 事实没有 folded_intents 那样的索引，大图里折叠后只剩 digest body。
	var foldedFacts []map[string]any
	var foldedFactIDs []int64
	for _, n := range factNodes {
		if hidden(n.ID) {
			foldedFactIDs = append(foldedFactIDs, n.ID)
		}
	}
	digestOf := map[int64]int64{}
	if len(foldedFactIDs) > 0 {
		if m, err := t.ts.FoldedDigestByNode(foldedFactIDs); err == nil {
			digestOf = m
		}
	}
	factByID := make(map[int64]*db.Node, len(factNodes))
	for _, n := range factNodes {
		factByID[n.ID] = n
	}
	for _, id := range foldedFactIDs {
		if len(foldedFacts) >= 50 {
			break
		}
		n := factByID[id]
		if n == nil {
			n, _ = t.ts.GetNode(id)
		}
		if n == nil {
			continue
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		item := map[string]any{"id": id, "summary": clipLine(asText(fp["summary"]), 60), "state": n.State}
		if d := digestOf[id]; d > 0 {
			item["digest_id"] = d
		}
		foldedFacts = append(foldedFacts, item)
	}
	if len(foldedFacts) > 0 {
		out["folded_facts"] = foldedFacts
		if total, err := t.ts.CountCoveredFacts(); err == nil {
			out["folded_facts_total"] = total
		}
	}

	// folded_intents：折叠进冷摘要、且仍然冷的已结束意图索引（id + 截断摘要 + 状态）。
	//
	// 为什么需要：recent_done_intents 会剔除折叠成员，而 cold_digests 只展开前 15 个摘要
	// 的正文、其余只给裸 id。实测任务 6：82 条已结束意图里 31 条只剩一个 digest id——
	// planner 要判断"这个方向是不是试过"，得逐个 expand_digest，27 个摘要就是 27 次往返。
	// 这段索引让它一眼扫到方向名与终态（done / no_output / blocked 的区别决定要不要重派）。
	//
	// 体积控制：摘要截 80 字、硬上限 100 条；超出只给计数，更旧的用 list_worker_traces 翻页。
	folded := make([]map[string]any, 0, 32)
	for _, n := range all {
		switch n.State {
		case "done", "negative", "out-of-scope", "blocked", "exhausted", "stopped", "no_output":
		default:
			continue
		}
		if !hidden(n.ID) {
			continue // 未折叠：已由 recent_done_intents 覆盖
		}
		var p map[string]any
		_ = json.Unmarshal(n.Payload, &p)
		summary, _ := p["summary"].(string)
		folded = append(folded, map[string]any{
			// 字段名用 summary 而不是 s：单字母键在模型眼里太容易被当成序号/缩写，
			// 而这里存的是摘要文本（曾经叫 "s"，和 seq 混在一起读更容易出错）。
			"id": n.ID, "summary": clipLine(summary, foldedIntentSummaryMax), "state": n.State,
		})
	}
	if total := len(folded); total > 0 {
		if total > foldedIntentsCap {
			folded = folded[:foldedIntentsCap]
		}
		out["folded_intents"] = folded
		if realTotal, cerr := t.ts.CountCoveredIntents(); cerr == nil {
			out["folded_intents_total"] = realTotal // SQL 真计数，不是窗口长度
		} else {
			out["folded_intents_total"] = total
		}
		out["folded_intents_note"] = "已折叠意图索引；翻页用 list_worker_traces，摘要展开用 expand_digest"
	}

	// recent_done_intents：非折叠的已结束意图里最新的一窗（≤N，recentDone 已按 id 降序）。
	// 更早的看 done_intents_total 计数 + node_detail(id)。
	// 窗口大小见包级常量 recentDoneCap。
	out["recent_done_intents"] = compactIntents(recentDone, parentsOf, yieldsOf, lineageKinds)
	// ATT&CK 技术覆盖：本任务各技术出现在几条意图里。对 planner 的用处是「哪些面已经打过、
	// 哪些技术还没试过」；对交付物的用处是报告里那张技术表的同一份数据。
	// 软删除的意图不计（用户主动拿掉了），其余都计——被 blocked 的方向也算「试过」。
	if tally := db.TechniqueTally(all); len(tally) > 0 {
		out["technique_tally"] = tally
	}
	// 战果（据点 / 凭据）：利用成功之后的产物。计数走 COUNT，理由同 findings_total——列表有
	// 行数上限，len() 报的是窗口大小而不是总数，而「手上有几个据点」正是 planner 判断能不能
	// 继续往深打的依据，一个被封顶的数字会静默低估战果。
	//
	// compactLoot 用的是**字段白名单**：凭据的 secret 因此结构性地进不了概览——概览会被折进
	// 每一轮 planner 与 worker 的提示词、还可能进日志，那里不该出现任务里最敏感的那一行。
	// 要看凭据原文，用 node_detail(id)。
	//
	// **outstanding**：在手、且还没有任何意图以 uses 指向它的战果——「拿到了、但还没动用的能力」。
	// 这正是 planner 自己看不出的一件事：它看得到战果**是什么**，看不出哪一条**已经被别的意图
	// 接手了**。所以这一层给的是一条信息（历史事实），不是一句劝告。
	//
	// 计数按**全量**算（战果稀疏，一个任务通常就几条），只有展示窗口才截断——否则 outstanding
	// 计数会和当年 findings_total 一样，在条目超过窗口后开始骗人。
	const lootListCap = 10
	allFootholds, _ := t.ts.ListByKind(db.KindFoothold, 1000) // newest first
	allCreds, _ := t.ts.ListByKind(db.KindCredential, 1000)
	allLootIDs := nodeSliceIDs(allFootholds, allCreds)
	usedLoot, _ := t.ts.LootUsedMap(allLootIDs)
	if total, err := t.ts.CountByKind(db.KindFoothold); err == nil {
		out["footholds_total"] = total
	} else {
		out["footholds_total"] = len(allFootholds)
	}
	if total, err := t.ts.CountByKind(db.KindCredential); err == nil {
		out["credentials_total"] = total
	} else {
		out["credentials_total"] = len(allCreds)
	}
	outstanding := 0
	for _, n := range allFootholds {
		if lootOutstanding(n, usedLoot) {
			outstanding++
		}
	}
	for _, n := range allCreds {
		if lootOutstanding(n, usedLoot) {
			outstanding++
		}
	}
	out["outstanding_loot_total"] = outstanding
	// AD 已控对象：路径重建的起点依据。报告与管理页都按 owned 选起点，概览让规划层
	// 也能看到——"我们拿下了域里的哪几台"是决定下一步往哪打的关键输入。
	if ads, err := t.ts.ListByKind(db.KindADObject, 500); err == nil && len(ads) > 0 {
		owned := 0
		names := make([]string, 0, 5)
		adNames := make(map[int64]string, len(ads))
		for _, n := range ads {
			var p map[string]any
			if json.Unmarshal(n.Payload, &p) != nil {
				continue
			}
			name := payloadString(p, "name")
			if name != "" {
				adNames[n.ID] = name
			}
			if o, _ := p["owned"].(bool); !o {
				continue
			}
			owned++
			if len(names) < 5 && name != "" {
				names = append(names, name)
			}
		}
		if owned > 0 {
			out["ad_owned_total"] = owned
			out["ad_owned"] = names
		}
		// 「可达」：哪条战果通到域里的哪台机器（reaches 边）。与 owned 分开——
		// 凭据能登某台机器不等于那台机器已经在手，但规划层要同时看到这两件事：
		// 一条是"我能进去"，一条是"我已经在里面"。
		kindOfLoot := make(map[int64]string, len(allFootholds)+len(allCreds))
		for _, n := range allFootholds {
			kindOfLoot[n.ID] = db.KindFoothold
		}
		for _, n := range allCreds {
			kindOfLoot[n.ID] = db.KindCredential
		}
		var reach []map[string]any
		reaches, _ := t.ts.ReachesForSources(allLootIDs)
		seen := map[int64]bool{}
		for _, lid := range allLootIDs {
			kind := kindOfLoot[lid]
			if kind == "" {
				continue
			}
			for _, dstID := range reaches[lid] {
				name := adNames[dstID]
				if name == "" || seen[dstID] {
					continue
				}
				seen[dstID] = true
				reach = append(reach, map[string]any{
					"object": name, "via": fmt.Sprintf("%s-%d", kind, lid), "ad_object_id": dstID,
				})
				if len(reach) >= 10 {
					break
				}
			}
			if len(reach) >= 10 {
				break
			}
		}
		if len(reach) > 0 {
			out["ad_reachable"] = reach
		}
	}
	// 隧道：跨 worker 共享的能力——A 开的隧道 B 也能用，看不见就没人用得上。
	// 从**在跑的执行**里挑出带登记标记的（隧道本身就是一条 ssh -D 长任务）。
	if t.execService != nil && t.taskID > 0 {
		rows, err := t.execService.ActiveForTask(t.taskIDStr())
		if err != nil {
			out["execution_state_unknown"] = true
		}
		if err == nil && len(rows) > 0 {
			var tunnels []map[string]any
			for _, r := range rows {
				// 新执行带 tool=tunnel_open；旧台账只有描述前缀，保留兼容。
				if r.Tool != "tunnel_open" && !strings.HasPrefix(r.Description, tunnelDescPrefix) {
					continue
				}
				tunnels = append(tunnels, map[string]any{
					"execution_id": r.ID, "description": r.Description, "status": r.Status,
				})
			}
			if len(tunnels) > 0 {
				out["tunnels"] = tunnels
			}
		}
	}
	// 战果不会被折进 digest（coldgraph.foldableKind 只认 intent/fact），所以这里不需要
	// 像 recent_facts 那样给 hidden() 留出口。
	footholdWindow, credWindow := allFootholds, allCreds
	if len(footholdWindow) > lootListCap {
		footholdWindow = footholdWindow[:lootListCap]
	}
	if len(credWindow) > lootListCap {
		credWindow = credWindow[:lootListCap]
	}
	lootFrom, _ := t.ts.FactProducersForNodes(nodeSliceIDs(footholdWindow, credWindow))
	// 白名单带上结构化连法：规划层要能一眼看出"这条据点能怎么用"（ssh 走哪条凭据 /
	// webshell 打哪个 URL），否则它还是只能从 summary 猜。
	out["footholds"] = compactLoot(footholdWindow, lootFrom, usedLoot, "access", "privilege", "protocol", "host", "port", "url")
	out["credentials"] = compactCredentials(credWindow, lootFrom, usedLoot)
	// 检测验证：这一手做完之后，防御侧有没有响。三态分别计数而不是合成一个"检出率"——
	// **把 unknown 混进分母就是把「测不到」读成「没响」**，那会给出一个比不给更危险的结论。
	const detectionListCap = 8
	allDetections, _ := t.ts.ListByKind(db.KindDetection, 1000) // newest first
	if total, err := t.ts.CountByKind(db.KindDetection); err == nil {
		out["detections_total"] = total
	} else {
		out["detections_total"] = len(allDetections)
	}
	if results := detectionResults(allDetections); len(results) > 0 {
		out["detection_results"] = results
	}
	detectionWindow := allDetections
	if len(detectionWindow) > detectionListCap {
		detectionWindow = detectionWindow[:detectionListCap]
	}
	detFrom, _ := t.ts.FactProducersForNodes(nodeSliceIDs(detectionWindow))
	// 复用 compactLoot：检测的状态永远不是 active，所以「outstanding」那套对它天然不生效。
	out["detections"] = compactLoot(detectionWindow, detFrom, nil, "technique")
	// 检出热点：**真的响了**的技术（triggered），连同命中的资产。被检出过的组合不要原样
	// 重复——静默模式下这是硬要求，常规模式下也能省下一次白挨的尝试。
	if triggered := triggeredDetections(allDetections); len(triggered) > 0 {
		ids := make([]int64, 0, len(triggered))
		for _, n := range triggered {
			ids = append(ids, n.ID)
		}
		assetOf, _ := t.ts.NodeAssets(ids)
		hotspots := make([]map[string]any, 0, 5)
		for _, n := range triggered {
			var p map[string]any
			_ = json.Unmarshal(n.Payload, &p)
			item := map[string]any{
				"id": n.ID, "technique": payloadString(p, "technique"),
				"summary": clipLine(payloadString(p, "summary"), 80),
			}
			if as := assetOf[n.ID]; len(as) > 0 {
				item["asset_ids"] = as
			}
			hotspots = append(hotspots, item)
			if len(hotspots) >= 5 {
				break
			}
		}
		out["detection_hotspots"] = hotspots
	}
	// cold-digest §6.1: 折叠冷区的 digest body，按最新成员时间降序取前 N；被截的更旧 digest
	// 只给裸 id（仍可 expand_digest 展开），避免冷区唯一出口被无限拉长。
	const coldDigestsCap = 15
	if cds, more := coldDigestsRecent(t.ts, coldDigestsCap); len(cds) > 0 {
		out["cold_digests"] = cds // [{id, body, member_count}] —— 直接读 body (§6.1)
		if len(more) > 0 {
			out["cold_digests_more"] = more // 被截断的更旧 digest 的 id；用 expand_digest(id) 展开
		}
	}
	// AD 域内路径（P32）：导入过 BloodHound/SharpHound 采集结果时，给一条**摘要**——
	// 有多少域内对象、几条能走到高价值目标的现成路、最省事的那条长什么样。
	// 只给摘要不给全量：路径可能几十条，全塞进每一轮提示词是纯浪费；要看全部用 ad_paths 工具。
	// 域内数据为空时这一段不出现（没导过采集结果的任务，提示词里不该多出无关内容）。
	if t.ts != nil {
		if adNodes, err := loadTopologyNodes(t.ts); err == nil && len(adNodes) > 0 {
			if adEdges, err := t.ts.Edges(20000); err == nil {
				res := db.ADPaths(adNodes, adEdges, 0)
				ad := map[string]any{
					"objects": res.Objects, "highvalue_targets": res.HighValue,
					"paths_total": len(res.Paths),
				}
				const adPathPreview = 3
				if len(res.Paths) > 0 {
					preview := res.Paths
					if len(preview) > adPathPreview {
						preview = preview[:adPathPreview]
					}
					ad["shortest_paths"] = preview
				}
				out["ad_graph"] = ad
			}
		}
	}
	// the original task (root) so the planner always has it, not just the
	// decomposed goals.
	if description, goal, err := t.ts.Root(); err == nil {
		out["task"] = map[string]any{"description": description, "goal": goal}
	}
	// Direct source tasks are a live, read-only blackboard view. Keep their
	// summaries in a separate field so their intents never enter this task's
	// frontier or get mistaken for locally claimable work.
	out["related_tasks"] = t.relatedTaskOverviews()
	// coverage：粗略的资产测试覆盖度参考——范围(task_scope)内的资产里，被 fact 碰过的
	// 占比 + by_type(按类型的 总数/已测)。要看未测的具体资产由 agent 按需调 list_untested_assets 自行判断。仅任务上下文有。
	// 资产覆盖度功能关闭时(coverageDisabled)：只保留 host_count(目标主机数的感知信息)，
	// 丢弃 denominator/tested/pct/by_type/note 等覆盖度度量，避免污染上下文、也不诱导
	// 已隐藏的 add_task_scope/list_untested_assets。
	if t.as != nil && t.ts != nil && t.taskID > 0 {
		if cc, err := t.ts.CampaignContext(); err == nil && cc != nil {
			out["campaign"] = cc
		}
	}
	// asset_scope：本任务当前的资产范围策略与依据（root/company），让 planner 明确
	// “哪些资产属于目标、可以自动测”，避免自己猜或把范围外的第三方根域派单。
	if t.as != nil && t.taskID > 0 {
		sc := map[string]any{"policy": t.as.TaskAssetScopePolicy(t.taskID)}
		if roots, err := t.as.ScopeRootDomains(t.taskID); err == nil && len(roots) > 0 {
			sc["roots"] = roots
		}
		if scopes, err := t.as.ListTaskScope(t.taskID); err == nil {
			var ids []int64
			var names []string
			for _, row := range scopes {
				if row.Kind == "company" && row.CompanyID != nil {
					ids = append(ids, *row.CompanyID)
					if row.CompanyName != "" {
						names = append(names, row.CompanyName)
					}
				}
			}
			if len(ids) > 0 {
				sc["company_ids"] = ids
			}
			if len(names) > 0 {
				sc["companies"] = names
			}
		}
		out["asset_scope"] = sc
	}
	if t.as != nil && t.ts != nil && t.taskID > 0 {
		{
			m := map[string]any{}
			if !t.coverageDisabled {
				if cov, err := t.as.TaskCoverageWithSources(t.taskID); err == nil {
					m["denominator"] = cov.Denominator
					m["tested"] = cov.Tested
					m["by_type"] = cov.ByType
					if cov.Denominator == 0 {
						m["pct"] = nil
						m["status"] = "范围未锚定"
					} else {
						m["pct"] = cov.Pct
					}
				}
			}
			if hosts, err := t.as.HostsByTaskWithSources(t.taskID); err == nil {
				// 只给主机总数，不再把 host 列表平铺进 graph_overview（大范围任务里那是每轮
				// 都重复携带的大量字符串，对规划决策价值有限）；具体主机按需 list_assets 查。
				m["host_count"] = len(hosts)
			}
			if len(m) > 0 {
				out["coverage"] = m
			}
		}
	}
	if health := t.graphHealth(); len(health) > 0 {
		out["graph_health"] = health
	}
	t.appendFocus(out)
	return out
}

func inheritedMap(m map[string]any, sourceTaskID int64) map[string]any {
	m["source_task_id"] = sourceTaskID
	m["inherited"] = true
	return m
}

const (
	relatedOverviewTotalTextRunes      = 48_000
	relatedOverviewMaxTextPerSource    = 8_000
	relatedOverviewMaxGoalsPerSource   = 8
	relatedOverviewMaxHintsPerSource   = 6
	relatedOverviewMaxFactsPerSource   = 12
	relatedOverviewMaxFindingsPerTask  = 6
	relatedOverviewMaxIntentsPerTask   = 8
	relatedOverviewMaxScopePerSource   = 12
	relatedOverviewMaxDigestsPerSource = 6
)

// overviewTextBudget bounds inherited prompt text while preserving a fair slice
// for every direct source. Full evidence remains available through the on-demand
// read tools, so truncation here does not discard persisted blackboard data.
type overviewTextBudget struct {
	remaining int
	truncated bool
}

func relatedOverviewBudgetForSources(sourceCount int) int {
	if sourceCount <= 0 {
		return 0
	}
	if sourceCount > db.MaxTaskSourceCount {
		sourceCount = db.MaxTaskSourceCount
	}
	perSource := relatedOverviewTotalTextRunes / sourceCount
	if perSource > relatedOverviewMaxTextPerSource {
		perSource = relatedOverviewMaxTextPerSource
	}
	return perSource
}

func (b *overviewTextBudget) take(value any, fieldLimit int) string {
	var text string
	switch value := value.(type) {
	case string:
		text = strings.TrimSpace(value)
	case nil:
		return ""
	default:
		text = strings.TrimSpace(fmt.Sprint(value))
	}
	if text == "" {
		return ""
	}
	if b.remaining <= 0 || fieldLimit <= 0 {
		b.truncated = true
		return ""
	}
	runes := []rune(text)
	limit := fieldLimit
	if limit > b.remaining {
		limit = b.remaining
	}
	if len(runes) > limit {
		b.truncated = true
		if limit == 1 {
			text = "…"
		} else {
			text = string(runes[:limit-1]) + "…"
		}
		runes = []rune(text)
	}
	b.remaining -= len(runes)
	return text
}

func recentTerminalIntents(store *db.ExplorationStore, limit int) []*db.Node {
	if limit <= 0 {
		return []*db.Node{}
	}
	const batch = 300
	cursor := int64(0)
	out := make([]*db.Node, 0, limit)
	for len(out) < limit {
		page, more, err := store.ListByKindPage(db.KindIntent, cursor, batch)
		if err != nil || len(page) == 0 {
			break
		}
		for _, intent := range page {
			if db.IntentStateTerminal(intent.State) {
				out = append(out, intent)
			}
			if len(out) >= limit {
				break
			}
		}
		if !more {
			break
		}
		cursor = page[len(page)-1].ID
	}
	return out
}

func (t *ToolSet) relatedTaskOverviews() []map[string]any {
	sources, err := t.ts.DirectSourceStores()
	if err != nil {
		return []map[string]any{}
	}
	if len(sources) > db.MaxTaskSourceCount {
		sources = sources[:db.MaxTaskSourceCount]
	}
	perSourceTextBudget := relatedOverviewBudgetForSources(len(sources))
	out := make([]map[string]any, 0, len(sources))
	for _, source := range sources {
		ts := source.Store
		// §2 cross-task: render the source task's OWN folded view — fold out the
		// members it has already folded, and surface its cold_digests read-only.
		hidden := hiddenMembersFor(ts)
		budget := overviewTextBudget{remaining: perSourceTextBudget}
		item := map[string]any{
			"source_task_id": source.Task.TaskID,
			"inherited":      true,
			"task": map[string]any{
				"description": budget.take(source.Task.Description, 800),
				"goal":        budget.take(source.Task.Goal, 800),
				"status":      source.Task.Status,
			},
		}
		stats, statsErr := ts.Stats()

		goals, _ := ts.ListByKind(db.KindGoal, relatedOverviewMaxGoalsPerSource)
		goalSummary := make([]map[string]any, 0, len(goals))
		for _, goal := range goals {
			var payload map[string]any
			_ = json.Unmarshal(goal.Payload, &payload)
			goalSummary = append(goalSummary, inheritedMap(map[string]any{
				"id": goal.ID, "state": goal.State, "text": budget.take(payload["text"], 400),
			}, source.Task.TaskID))
		}
		item["goals"] = goalSummary

		hints, _ := ts.ListByKindState(db.KindHint, db.StateHintActive, relatedOverviewMaxHintsPerSource)
		hintSummary := make([]map[string]any, 0, len(hints))
		for _, hint := range hints {
			var payload map[string]any
			_ = json.Unmarshal(hint.Payload, &payload)
			m := inheritedMap(map[string]any{
				"id": hint.ID, "state": hint.State, "text": budget.take(payload["text"], 400),
			}, source.Task.TaskID)
			if payload["asset_ids"] != nil {
				m["asset_ids"] = payload["asset_ids"]
			}
			hintSummary = append(hintSummary, m)
		}
		item["hints"] = hintSummary

		facts, _ := ts.ListByKind(db.KindFact, relatedOverviewMaxFactsPerSource)
		factFrom, _ := ts.FactProducersForNodes(nodeSliceIDs(facts))
		findings, _ := ts.ListByKind(db.KindFinding, relatedOverviewMaxFindingsPerTask)
		intentNodes, _ := ts.ListByKind(db.KindIntent, 300)
		terminalIntent := make(map[int64]bool, len(intentNodes))
		for _, intent := range intentNodes {
			terminalIntent[intent.ID] = inheritedIntentSummaryState(intent.State)
		}
		item["facts"] = len(facts)
		item["findings"] = len(findings)
		if statsErr == nil {
			item["facts"] = stats[db.KindFact]
			item["findings"] = stats[db.KindFinding]
			// hints 窗口只取 active：拿 active 总数比窗口长度，避免"有 consumed 历史"
			// 被误判成这个来源被截断。
			activeHints, _ := ts.CountByKindState(db.KindHint, db.StateHintActive)
			if stats[db.KindGoal] > len(goals) || activeHints > len(hints) ||
				stats[db.KindFact] > len(facts) || stats[db.KindFinding] > len(findings) {
				budget.truncated = true
			}
		}
		recentFindings := make([]map[string]any, 0, len(findings))
		for _, finding := range findings {
			entry := inheritedMap(compactFinding(finding), source.Task.TaskID)
			entry["summary"] = budget.take(entry["summary"], 400)
			recentFindings = append(recentFindings, entry)
		}
		item["recent_findings"] = recentFindings
		recentFacts := make([]map[string]any, 0, len(facts))
		for _, fact := range facts {
			if hidden(fact.ID) {
				continue // folded into this source's cold_digests — shown there (§2/§6.2)
			}
			m := inheritedMap(compactNode(fact), source.Task.TaskID)
			m["summary"] = budget.take(m["summary"], 400)
			if from := factFrom[fact.ID]; from > 0 && terminalIntent[from] {
				m["from_intent"] = from
			}
			var payload map[string]any
			if json.Unmarshal(fact.Payload, &payload) == nil {
				if confidence, ok := payload["confidence"].(string); ok && confidence != "" {
					m["confidence"] = confidence
				}
			}
			recentFacts = append(recentFacts, m)
		}
		item["recent_facts"] = recentFacts

		recentDoneRaw := recentTerminalIntents(ts, relatedOverviewMaxIntentsPerTask)
		recentDone := recentDoneRaw[:0] // in-place filter: drop this source's folded intents (§2)
		for _, intent := range recentDoneRaw {
			if hidden(intent.ID) {
				continue
			}
			recentDone = append(recentDone, intent)
		}
		for _, intent := range recentDone {
			intent.Inherited = true
			intent.SourceTaskID = source.Task.TaskID
		}
		parentsOf, yieldsOf, _ := scopedIntentLineage(ts, recentDone)
		intentResults := compactIntents(recentDone, parentsOf, yieldsOf)
		for i, intent := range recentDone {
			intentResults[i]["summary"] = budget.take(intentResults[i]["summary"], 400)
			acts, _, err := ts.ActivityPageForTerminalIntent(intent.ID, 0, 20)
			if err != nil {
				continue
			}
			var resultSummary, textFallback string
			for _, activity := range acts {
				switch activity.Kind {
				case "result":
					resultSummary = activity.Summary
				case "text":
					textFallback = activity.Summary
				}
			}
			if resultSummary == "" {
				resultSummary = textFallback
			}
			if resultSummary != "" {
				intentResults[i]["result_summary"] = budget.take(resultSummary, 800)
			}
		}
		item["recent_intent_results"] = intentResults
		// §2 cross-task: the source task's folded cold region, read-only, newest-member
		// first & capped like the current task's. Members (and overflow digests) are
		// resolvable via expand_digest(id)/node_detail(id), which search source tasks.
		if cds, more := coldDigestsRecent(ts, relatedOverviewMaxDigestsPerSource); len(cds) > 0 {
			for _, cd := range cds {
				cd["inherited"] = true
				cd["source_task_id"] = source.Task.TaskID
			}
			item["cold_digests"] = cds
			if len(more) > 0 {
				item["cold_digests_more"] = more // 被截断的更旧 digest 的 id；expand_digest(id) 展开
			}
		}
		if statsErr == nil {
			item["node_stats"] = stats
		}

		if t.as != nil {
			if scopeRows, err := t.as.ListTaskScope(source.Task.TaskID); err == nil && len(scopeRows) > 0 {
				scopeCount := len(scopeRows)
				if len(scopeRows) > relatedOverviewMaxScopePerSource {
					scopeRows = scopeRows[:relatedOverviewMaxScopePerSource]
					budget.truncated = true
				}
				scope := make([]map[string]any, 0, len(scopeRows))
				for _, row := range scopeRows {
					entry := map[string]any{"kind": row.Kind, "source": budget.take(row.Source, 300)}
					switch {
					case row.Domain != "":
						entry["value"] = budget.take(row.Domain, 400)
					case row.Net != "":
						entry["value"] = budget.take(row.Net, 400)
					case row.Value != "":
						entry["value"] = budget.take(row.Value, 400)
					case row.CompanyID != nil:
						entry["company_id"] = *row.CompanyID
					}
					scope = append(scope, entry)
				}
				item["asset_scope"] = scope
				item["asset_scope_count"] = scopeCount
			}
			if coverage, err := t.as.TaskCoverage(source.Task.TaskID, source.Task.ExplorationID); err == nil {
				item["asset_coverage"] = map[string]any{
					"denominator": coverage.Denominator,
					"tested":      coverage.Tested,
					"pct":         coverage.Pct,
					"by_type":     coverage.ByType,
				}
			}
		}
		if budget.truncated {
			item["summary_truncated"] = true
		}
		out = append(out, item)
	}
	return out
}

func inheritedIntentSummaryState(state string) bool { return db.IntentStateTerminal(state) }

// compactNode distills any exploration node to id + summary + state, dropping the
// big detail/evidence (fetch that on demand via node_detail).
func compactNode(n *db.Node) map[string]any {
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	m := map[string]any{"id": n.ID, "state": n.State, "summary": p["summary"]}
	if n.Inherited {
		inheritedMap(m, n.SourceTaskID)
	}
	return m
}

func triggeredDetections(nodes []*db.Node) []*db.Node {
	out := make([]*db.Node, 0, 4)
	for _, n := range nodes {
		if n.State == db.StateDetectionTriggered {
			out = append(out, n)
		}
	}
	return out
}

func detectionResults(nodes []*db.Node) map[string]int {
	out := map[string]int{}
	for _, n := range nodes {
		switch n.State {
		case db.StateDetectionTriggered, db.StateDetectionNotTriggered, db.StateDetectionUnknown:
			out[n.State]++
		}
	}
	return out
}

// lootOutstanding 报告一条战果是不是「在手、但还没有被真正动用过」。
// 「算不算真动用」的判定在 db.LootConsumingIntentState（agent 与 server 共用一份口径）。
// 已失效(state != active)的不算：不能用就不是机会。
func lootOutstanding(n *db.Node, used map[int64]bool) bool {
	return n.State == db.StateLootActive && !used[n.ID]
}

func compactLoot(nodes []*db.Node, from map[int64]int64, used map[int64]bool, keep ...string) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		var p map[string]any
		if json.Unmarshal(n.Payload, &p) != nil {
			continue
		}
		m := map[string]any{"id": n.ID, "state": n.State, "summary": p["summary"]}
		for _, k := range keep {
			if v, ok := p[k]; ok && v != nil && v != "" {
				m[k] = v
			}
		}
		if fromID := from[n.ID]; fromID > 0 {
			m["from_intent"] = fromID
		}
		if lootOutstanding(n, used) {
			m["outstanding"] = true
		}
		if n.Inherited {
			inheritedMap(m, n.SourceTaskID)
		}
		out = append(out, m)
	}
	return out
}

func compactCredentials(nodes []*db.Node, from map[int64]int64, used map[int64]bool) []map[string]any {
	out := compactLoot(nodes, from, used, "kind", "username", "confidence")
	for i, n := range nodes {
		if i >= len(out) {
			break
		}
		v := db.ParseCredential(n)
		if fp := v.Fingerprint(); fp != "" {
			out[i]["fingerprint"] = fp
		}
		if len(v.Targets) > 0 {
			targets := make([]map[string]any, 0, len(v.Targets))
			for _, t := range v.Targets {
				m := map[string]any{"host": t.Host}
				if t.Port > 0 {
					m["port"] = t.Port
				}
				if t.Service != "" {
					m["service"] = t.Service
				}
				if t.Verified {
					m["verified"] = true
				}
				targets = append(targets, m)
			}
			out[i]["targets"] = targets
			if len(v.VerifiedTargets()) == 0 {
				// 明确说清"没验证过"：缺省不写会让人把它读成"能登"，而它只是个候选目标。
				out[i]["unverified"] = true
			}
		}
	}
	return out
}

// compactFinding is compactNode plus the vuln-specific vulnclass/severity.
// findingSummaryMax caps a finding summary in list_findings output, matching
// list_facts: a page must stay bounded even if one summary grew huge. Full text
// stays available via node_detail(id).
const findingSummaryMax = 160

func compactFinding(n *db.Node) map[string]any {
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	m := map[string]any{"id": n.ID, "state": n.State, "summary": p["summary"]}
	if s, ok := m["summary"].(string); ok && len([]rune(s)) > findingSummaryMax {
		m["summary"] = string([]rune(s)[:findingSummaryMax]) + "…"
		m["summary_truncated"] = true
	}
	if n.Inherited {
		inheritedMap(m, n.SourceTaskID)
	}
	if vc, ok := p["vulnclass"]; ok && vc != nil && vc != "" {
		m["vulnclass"] = vc
	}
	if sv, ok := p["severity"]; ok && sv != nil && sv != "" {
		m["severity"] = sv
	}
	return m
}

// findingsPageSize is the default page size for list_findings. Findings are the
// highest-value product, but a long task can accumulate hundreds; returning all
// of them on every call bloats context. Page like list_facts and let the agent
// fetch older pages with before/next_before.
const findingsPageSize = 20

func (t *ToolSet) listFindings() actool.CoreTool {
	return t.readExpTool("list_findings", "分页列本任务及直接关联任务的【确认漏洞】(紧凑：id+task_id+intent_id+vulnclass+severity+摘要+状态，摘要过长会截断，全文用 node_detail(id))。默认最新 20 条，limit 可调（≤200）；has_more=true 时用 before(上一页的 next_before)翻页。关联任务条目带 source_task_id/inherited=true 且只读。这里只含漏洞；普通探索事实用 list_facts，详情用 node_detail(id)。返回 {findings, total, has_more, limit, next_before}。",
		obj(map[string]any{
			"limit":  intp("单页条数，默认 20，上限 200"),
			"before": intp("翻页游标：只返回 id 小于该值的更旧漏洞；省略或 0 = 最新一页"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Limit  int   `json:"limit"`
				Before int64 `json:"before"`
			}
			_ = json.Unmarshal(in, &a)
			limit := a.Limit
			if limit <= 0 {
				limit = findingsPageSize
			}
			if limit > 200 {
				limit = 200
			}
			f, hasMore, total, err := t.ts.ListFindingsPageWithSources(a.Before, limit)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if err := t.ts.PopulateFindingTrafficIDs(f); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			intentOf, _ := t.ts.FindingIntentsWithSources() // finding id -> 产生它的 intent id
			taskID := t.taskID
			if taskID <= 0 {
				taskID, _ = t.ts.TaskID()
			}
			out := make([]map[string]any, 0, len(f))
			for _, n := range f {
				m := compactFinding(n)
				if n.FindingID > 0 {
					m["finding_id"], m["finding_node_id"], m["traffic_count"] = n.FindingID, n.ID, n.TrafficCount
				}
				if n.Inherited {
					m["task_id"] = n.SourceTaskID
				} else {
					m["task_id"] = taskID
				}
				if iid, ok := intentOf[n.ID]; ok {
					m["intent_id"] = iid
				}
				out = append(out, m)
			}
			res := map[string]any{"findings": out, "total": total, "has_more": hasMore, "limit": limit}
			if hasMore && len(f) > 0 {
				res["next_before"] = f[len(f)-1].ID
			}
			return jsonResult(res)
		})
}

// factsPageSize is the default page size for list_facts. Facts pile up on long
// tasks; returning all of them at once (the old behaviour) could blow up the
// context, so default to the newest page and let the agent page/filter for more.
const factsPageSize = 20

func (t *ToolSet) listFacts() actool.CoreTool {
	return t.readExpTool("list_facts", "分页列本任务及直接关联任务的【探索事实/结论】，最新在前(紧凑：id+摘要+状态，摘要过长会截断，全文用 node_detail(id))。参数均可选：limit(默认 20，上限 100)、before(游标，传上一页返回的 next_before 取更旧的一页；省略/0=最新一页)、q(按摘要关键词过滤)、include_folded(默认 true；已折进冷 digest 的事实仍返回，并带 folded_into_digest 标注——折叠 ≠ 删除)。返回 {facts, total, has_more, next_before}：total 是过滤后的总数，has_more=true 时用 next_before 继续翻页。关联任务条目带 source_task_id/inherited=true 且只读。漏洞看 list_findings。",
		obj(map[string]any{
			"limit":          intp("返回条数，默认 20，上限 100"),
			"before":         intp("分页游标：只返回 id 小于该值的更旧事实；省略或 0 = 最新一页"),
			"q":              str("按事实摘要关键词过滤（不区分大小写）；省略 = 不过滤"),
			"include_folded": map[string]any{"type": "boolean", "description": "是否包含已折叠进冷 digest 的事实，默认 true；false 只过滤当前页（分页计数不变）"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Limit         int    `json:"limit"`
				Before        int64  `json:"before"`
				Q             string `json:"q"`
				IncludeFolded *bool  `json:"include_folded"`
			}
			_ = json.Unmarshal(in, &a)
			limit := a.Limit
			if limit <= 0 {
				limit = factsPageSize
			}
			if limit > 100 {
				limit = 100
			}
			f, hasMore, total, err := t.ts.ListByKindPageWithSources(db.KindFact, a.Before, limit, strings.TrimSpace(a.Q))
			if err != nil {
				return actool.Result{}, err
			}
			ids := make([]int64, 0, len(f))
			for _, n := range f {
				ids = append(ids, n.ID)
			}
			folded, _ := t.ts.FoldedDigestByNode(ids)
			includeFolded := a.IncludeFolded == nil || *a.IncludeFolded
			out := make([]map[string]any, 0, len(f))
			for _, n := range f {
				if digest, ok := folded[n.ID]; ok {
					if !includeFolded {
						continue
					}
					item := compactFact(n)
					item["folded_into_digest"] = digest
					out = append(out, item)
					continue
				}
				out = append(out, compactFact(n))
			}
			res := map[string]any{"facts": out, "total": total, "has_more": hasMore}
			if !includeFolded {
				res["filtered_note"] = "已按 include_folded=false 过滤当前页；total 未调整，完整历史仍以 include_folded=true 为准"
			}
			if hasMore && len(f) > 0 {
				res["next_before"] = f[len(f)-1].ID // 传回它取下一页(更旧的)
			}
			return jsonResult(res)
		})
}

// factSummaryMax caps a fact summary in list_facts output. Facts carry one-line
// conclusions, but nothing enforces brevity; a runaway summary must not bloat a
// whole page. Full text stays available via node_detail(id).
const factSummaryMax = 160

// compactFact is compactNode with the summary rune-capped for list_facts, so a
// page of facts stays bounded regardless of how long any single summary grew.
func compactFact(n *db.Node) map[string]any {
	m := compactNode(n)
	if s, ok := m["summary"].(string); ok && len([]rune(s)) > factSummaryMax {
		m["summary"] = string([]rune(s)[:factSummaryMax]) + "…"
		m["summary_truncated"] = true
	}
	return m
}

func (t *ToolSet) nodeDetail() actool.CoreTool {
	return t.readExpTool("node_detail", "按 id 取本任务或直接关联任务的【探索图节点】内容。继承节点带 source_task_id/inherited=true 且只读。仅限 list_facts/list_findings/graph_overview 返回的探索节点 id；资产请用 list_assets/asset_neighbors。payload 内单串超过 6KB 会按 rune 安全截断并标注（完整原文仍在库中，按需用分页/流量索引取回）。",
		obj(map[string]any{"id": idp("探索图节点 id(非资产 id)")}, "id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.ID)
			if id <= 0 {
				return actool.Errorf("id 必填"), nil
			}
			n, err := t.ts.GetNodeWithSources(id)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if n == nil {
				return actool.Errorf(fmt.Sprintf("未找到探索节点 %d。若你想查的是资产，请用 list_assets / asset_neighbors（资产与探索节点是不同的 id 空间，资产 id 不能传给 node_detail）。", id)), nil
			}
			if err := t.ts.PopulateFindingTrafficIDs([]*db.Node{n}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			store := t.ts
			if n.Inherited {
				sources, serr := t.ts.DirectSourceStores()
				if serr != nil {
					return actool.Errorf(serr.Error()), nil
				}
				for _, source := range sources {
					if source.Task.TaskID == n.SourceTaskID {
						store = source.Store
						break
					}
				}
			}
			if err := store.PopulateEvidenceReadState([]*db.Node{n}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// 大字段裁剪：payload 里单串超限（整页响应原文塞进证据）时截断并标记，
			// 完整原文仍在 DB/流量索引里，按需分页取回。未超限保持原字节。
			if raw, clipped := clipPayloadStrings(n.Payload, payloadClipMaxBytes); clipped {
				n.Payload = raw
			}
			return jsonResult(n) // payload incl. detail / evidence (clipped if oversized), plus explicit finding IDs
		})
}

// --- planner write tools ---

// intentItem 是 add_intent 批量/单条的一条探索方向。
// 核心字段是 summary / asset_ids / parent_ids / priority；结构化契约字段全部可选，
// 非空才落库，不改变旧的最小意图行为。
type intentItem struct {
	Summary   string            `json:"summary"`
	AssetIDs  []json.RawMessage `json:"asset_ids"`
	ParentIDs []json.RawMessage `json:"parent_ids"`
	GoalID    json.RawMessage   `json:"goal_id,omitempty"`
	// GoalUnlinkedReason is the explicit alternative to goal_id when the
	// direction is deliberately not serving a goal. It keeps intentional
	// exploration distinguishable from silent drift.
	GoalUnlinkedReason string   `json:"goal_unlinked_reason,omitempty"`
	GoalUnlinkedNote   string   `json:"goal_unlinked_note,omitempty"`
	LeadIDs            []string `json:"lead_ids,omitempty"`
	ConvertedLeadIDs   []string `json:"converted_lead_ids,omitempty"` // legacy alias
	// Optional structured contract. All fields are soft: empty values keep the
	// old one-line intent behavior. They are persisted so worker acceptance,
	// planner dedupe and route aggregation can use them.
	// Observation is a planning note from a lightweight read-only check. It is
	// handed to the worker as something to verify, never persisted as a fact or
	// finding on its own (research note ≠ observed evidence).
	Observation     string   `json:"observation,omitempty"`
	Hypothesis      string   `json:"hypothesis,omitempty"`
	SuccessCriteria string   `json:"success_criteria,omitempty"`
	StopCondition   string   `json:"stop_condition,omitempty"`
	Mechanism       string   `json:"mechanism,omitempty"`
	Route           string   `json:"route,omitempty"`
	Produces        []string `json:"produces,omitempty"`
	Acceptance      string   `json:"acceptance,omitempty"`
	// Deprecated compatibility fields: 旧提示词/旧对话可能仍传 max_turns /
	// max_duration_seconds。Planner 不再允许给 Worker 设固定预算（会提前掐断
	// 自主探索）；字段保留仅用于识别后剥离并返回警告，不写入 payload。
	MaxTurns           int               `json:"max_turns,omitempty"`
	MaxDurationSeconds int               `json:"max_duration_seconds,omitempty"`
	RiskArea           string            `json:"risk_area,omitempty"`
	Techniques         []string          `json:"techniques,omitempty"`
	DependsOn          []json.RawMessage `json:"depends_on,omitempty"`
	// DependsOnMode controls whether depends_on gates dispatch ("strict") or only
	// orders candidates ("advisory", default). Strict still fail-opens once a
	// prerequisite reaches any terminal state, so a failed upstream step cannot
	// permanently starve the downstream chain.
	DependsOnMode string `json:"depends_on_mode,omitempty"`
	// Requires 是 HoloCell 式休眠条件：列出的 fact/capability/credential 全部满足前，
	// 意图以 state='waiting' 落库，不占槽位、不进 frontier；任一新事实/战果满足后
	// 由宿主自动转回 open。语义与校验复用 db.IntentRequirement（blackboard_intent_ready）。
	Requires []db.IntentRequirement `json:"requires,omitempty"`
	// RaceGroup 把同一障碍的多条互斥假设编成一组：组内首个产出有效证据的意图获胜，
	// 其余活态成员被宿主取消为 race_lost。组名只是规划注解，不做合法性之外的解释。
	RaceGroup string `json:"race_group,omitempty"`
	Priority  int    `json:"priority"`
	// Verification marks an intent that deliberately re-tests an earlier
	// negative/dismissed conclusion. Only those intents may anchor on a
	// negative or dismissed fact; ordinary exploration may not build on a
	// conclusion the graph already closed.
	Verification bool `json:"verification,omitempty"`
	// AllowDuplicate explicitly opts out of host-computed live intent dedup when
	// the planner intentionally wants parallel runs on the same direction.
	AllowDuplicate bool `json:"allow_duplicate,omitempty"`
}

// intentContract 把「一句话方向」补成可去重、可验收的声明。所有字段都是软契约：
// 缺省不改变旧 add_intent 行为；只有 mechanism 非空才计算 direction_key 去重。
type intentContract struct {
	Mechanism  string   `json:"mechanism,omitempty"`  // 稳定打法键：同目标同打法保持一致
	Route      string   `json:"route,omitempty"`      // 路线/链路名，用于态势聚合
	Produces   []string `json:"produces,omitempty"`   // 约定产物 claim
	Acceptance string   `json:"acceptance,omitempty"` // 产物验收条件
}

func (t *ToolSet) addOneIntent(it intentItem) (int64, []string, error) {
	id, warnings, _, _, _, err := t.addOneIntentWithBudget(it, -1, -1, nil)
	return id, warnings, err
}

// sanitizeFreeRiskArea normalizes an optional planner-supplied risk label into a
// compact lowercase token without restricting it to a closed vulnerability enum.
func sanitizeFreeRiskArea(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range v {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '/':
			b.WriteByte('-')
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}

func resolveIntentRouteKey(it intentItem, anchors, parents []int64) string {
	if r := db.NormalizeRouteKey(it.Route); r != "" {
		return r
	}
	if ra := sanitizeFreeRiskArea(it.RiskArea); ra != "" {
		return ra
	}
	if len(anchors) > 0 && anchors[0] > 0 {
		return fmt.Sprintf("asset:%d", anchors[0])
	}
	if len(parents) > 0 {
		minP := parents[0]
		for _, p := range parents[1:] {
			if p > 0 && (minP <= 0 || p < minP) {
				minP = p
			}
		}
		if minP > 0 {
			return fmt.Sprintf("parent:%d", minP)
		}
	}
	return "unrouted"
}

// addOneIntentWithBudget 创建一条意图节点并连上游血缘，返回 id、告警、是否计入总可领、是否计入无目标探索占用及解析出的路由键。
func (t *ToolSet) addOneIntentWithBudget(it intentItem, claimableOverride, exploreClaimableOverride int, routeCountsOverride map[string]int) (int64, []string, bool, bool, string, error) {
	warnings := make([]string, 0)
	if strings.TrimSpace(it.Summary) == "" {
		return 0, warnings, false, false, "", fmt.Errorf("summary 不能为空")
	}
	// Planner 不可给 Worker 设置固定轮次/时长预算：这类硬预算会让 Worker 在
	// 还没完成验证/利用链时被 SDK 截断并结算成 exhausted。旧提示词/旧对话仍
	// 可能传 max_turns/max_duration_seconds，这里统一剥离并给出警告；Worker
	// 按 success_criteria / stop_condition 与实际情况自然收尾。
	if it.MaxTurns > 0 || it.MaxDurationSeconds > 0 {
		blocked := make([]string, 0, 2)
		if it.MaxTurns > 0 {
			blocked = append(blocked, fmt.Sprintf("max_turns=%d", it.MaxTurns))
			it.MaxTurns = 0
		}
		if it.MaxDurationSeconds > 0 {
			blocked = append(blocked, fmt.Sprintf("max_duration_seconds=%d", it.MaxDurationSeconds))
			it.MaxDurationSeconds = 0
		}
		warnings = append(warnings, fmt.Sprintf("已忽略 Planner 设置的固定预算 %s：Worker 不再接受 max_turns/max_duration_seconds，将按完成/停止条件自然收尾", strings.Join(blocked, "/")))
	}
	// 自然完成约束下，Planner 也不应把固定次数/轮次/时长预算写进自由文本字段；
	// 这些文本会成为 Worker 的 stop_condition/success_criteria 并诱导其自行截断。
	// 这里给出明确警告，同时 Worker 侧另有平台覆盖块忽略此类自设上限。
	if t.ts != nil && workerBudgetUnlimited(t.ts) {
		fields := []struct {
			name string
			text string
		}{
			{"summary", it.Summary},
			{"stop_condition", it.StopCondition},
			{"success_criteria", it.SuccessCriteria},
			{"hypothesis", it.Hypothesis},
			{"acceptance", it.Acceptance},
			{"observation", it.Observation},
		}
		for _, f := range fields {
			if hints := plannerTextFixedBudgetHints(f.text); len(hints) > 0 {
				warnings = append(warnings, fmt.Sprintf("检测到 %s 含 Planner 自设的固定次数/轮次/时长上限（%s）：操作约束要求 Worker 自然完成，这些上限不会生效；请改用结果型完成/停止条件，限速/并发/出口等安全边界可保留", f.name, strings.Join(hints, "、")))
			}
		}
	}
	// 目标归属是结构化契约：有 open goals 时必须绑定目标或显式声明
	// goal_unlinked_reason；没有 open goals 时自动标记 no_open_goal。绝不静默
	// 猜测“唯一目标”，否则 drift 统计会被贴标签掩盖。
	goalID, goalPresent, gerr := parseIntentGoalRef(it.GoalID)
	if gerr != nil {
		return 0, warnings, false, false, "", gerr
	}
	reason := strings.ToLower(strings.TrimSpace(it.GoalUnlinkedReason))
	note := strings.TrimSpace(it.GoalUnlinkedNote)
	if goalPresent && reason != "" {
		return 0, warnings, false, false, "", fmt.Errorf("goal_id 与 goal_unlinked_reason 只能二选一：服务目标就不要声明无目标")
	}
	if reason != "" && !validGoalUnlinkedReason(reason) {
		return 0, warnings, false, false, "", fmt.Errorf("goal_unlinked_reason 必须是 exploration|no_open_goal|seed|human_direct|cleanup（收到 %q）", reason)
	}
	if !goalPresent && t.ts != nil {
		openIDs, _ := t.ts.OpenGoalIDs()
		switch {
		case reason == "" && len(openIDs) > 0:
			return 0, warnings, false, false, "", fmt.Errorf("当前有未达成目标 %v：新意图必须填写 goal_id，或显式声明 goal_unlinked_reason=exploration（纯探索/全局侦察）", openIDs)
		case reason == "":
			reason = "no_open_goal"
		}
	} else if !goalPresent && reason == "" {
		reason = "no_open_goal"
	}
	_ = exploreClaimableOverride
	if goalPresent {
		goal, err := t.ts.GetNode(goalID)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("goal_id %d 读取失败: %w", goalID, err)
		}
		if goal == nil || goal.Kind != db.KindGoal {
			return 0, warnings, false, false, "", fmt.Errorf("goal_id %d 必须是本任务的目标节点（关联任务目标只读）", goalID)
		}
		if goal.State != "open" {
			return 0, warnings, false, false, "", fmt.Errorf("目标 %d 当前状态是 %q：新意图只能服务未达成(open)的目标", goalID, goal.State)
		}
		if prereq, perr := t.ts.GoalOpenPrerequisite(goalID); perr != nil {
			return 0, warnings, false, false, "", fmt.Errorf("目标 %d 的前置校验失败: %w", goalID, perr)
		} else if prereq > 0 {
			return 0, warnings, false, false, "", fmt.Errorf("目标 %d 被前置目标 %d 阻塞：先推进前置目标；不要为阻塞目标创建占位/文档/汇总意图。若确有独立的前置准备，改用 goal_unlinked_reason=exploration；若前置关系标错，先 remove", goalID, prereq)
		}
	}
	// 意图可以派生自事实/发现，也可以直接派生自战果（据点/凭据）与已摄入的
	// AD/云对象：目标本身可能就是“拿到某台机器 Shell”或“拿到某条凭据”，强迫
	// planner 先补一条重复 fact 既浪费一轮，也会把战果从血缘上割裂。
	parents := pidList(it.ParentIDs)
	leadIDs := append(append([]string(nil), it.LeadIDs...), it.ConvertedLeadIDs...)
	for _, lead := range leadIDs {
		fact, _, err := db.ParseExplorationLeadID(lead)
		if err != nil {
			return 0, warnings, false, false, "", err
		}
		found := false
		for _, parent := range parents {
			if parent == fact {
				found = true
			}
		}
		if !found {
			parents = append(parents, fact)
		}
	}
	breakthroughParent := false
	hasNonBreakthroughFindingParent := false
	for _, parent := range parents {
		n, err := t.ts.GetNodeWithSources(parent)
		if err != nil || n == nil {
			return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 不存在于本任务或直接关联任务：parent_ids 必须是事实(fact)/发现(finding)/据点(foothold)/凭据(credential)/AD对象/云对象 id；顶层全新方向请留空 parent_ids", parent)
		}
		switch n.Kind {
		case db.KindFinding:
			status, severity, serr := t.ts.FindingTriageByNodeID(n.ID)
			if serr != nil {
				return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 的漏洞状态读取失败: %w", parent, serr)
			}
			if status == db.FindingRuledOut || status == db.FindingRetracted || status == db.FindingFalsePositive || status == db.FindingDuplicate || status == db.FindingIgnored {
				return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是状态 %q 的漏洞：已排除/撤回/重复/忽略的结论不能作为新意图父节点", parent, status)
			}
			if strings.TrimSpace(severity) == "" {
				var fp struct {
					Severity string `json:"severity"`
				}
				_ = json.Unmarshal(n.Payload, &fp)
				severity = fp.Severity
			}
			// Legacy standalone finding nodes have no findings row; their node
			// state is the only signal left, so treat state=confirmed as confirmed.
			// Medium findings are clues, not capability progress: they may be
			// recorded, but they must not unlock the hard-cap/route-backlog bypass
			// for a capability goal (or any goal). Only high/critical findings and
			// active footholds/credentials count as breakthroughs.
			if (status == "" && n.State == "confirmed" || db.FindingConfirmedForDisplay(status)) &&
				db.ConfirmedFindingIsBreakthroughParent(severity, false) {
				breakthroughParent = true
			} else {
				hasNonBreakthroughFindingParent = true
			}
		case db.KindFoothold, db.KindCredential:
			breakthroughParent = true
		case db.KindFact, db.KindADObject, db.KindCloudObject:
			if n.Kind == db.KindFact && !it.Verification {
				var fp map[string]any
				_ = json.Unmarshal(n.Payload, &fp)
				polarity, _ := fp["polarity"].(string)
				if polarity == factPolarityNeg || n.State == "dismissed" {
					parentSum, _ := fp["summary"].(string)
					sameDir := strings.TrimSpace(it.Summary) == "" ||
						strings.EqualFold(strings.TrimSpace(it.Summary), strings.TrimSpace(parentSum))
					if strings.TrimSpace(it.Hypothesis) == "" && sameDir {
						return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是否定/已忽略的事实（polarity=%q state=%q）：不能原样重复沿死胡同开分支；若条件或手法已变化，请填写新方向 summary 或 hypothesis 写清变化依据，或设 verification=true 复核", parent, polarity, n.State)
					}
					warnings = append(warnings, fmt.Sprintf("提示：parent_id %d 曾为否定/已忽略结论（polarity=%q state=%q），已按新衍生方向放行；请确保与前次测试有实质差异", parent, polarity, n.State))
				}
			}
		default:
			return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是 %q 节点，不能作为意图锚点：允许事实/发现/据点/凭据/AD对象/云对象", parent, n.Kind)
		}
	}
	// Optional dependency edges: depends_on is advisory by default and only affects
	// ordering. An intent explicitly marked strict waits while a prerequisite is
	// still open/running/paused; terminal prerequisites (including failed ones) fail
	// open. Invalid dependency ids are dropped with a warning instead of losing the
	// whole exploration direction.
	dependsOn := pidList(it.DependsOn)
	depSeen := map[int64]bool{}
	dependsUnique := make([]int64, 0, len(dependsOn))
	for _, depID := range dependsOn {
		if depID <= 0 || depSeen[depID] {
			continue
		}
		depSeen[depID] = true
		dep, err := t.ts.GetNodeWithSources(depID)
		if err != nil || dep == nil {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 不存在于本任务或直接关联任务，已忽略该依赖", depID))
			continue
		}
		if dep.Kind != db.KindIntent {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 是 %q 节点，只能依赖意图，已忽略该依赖", depID, dep.Kind))
			continue
		}
		if dep.Inherited || dep.SourceTaskID != 0 {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 属于直接来源任务，只能作只读上下文，已忽略该依赖", depID))
			continue
		}
		if dep.State == db.StateIntentDeleted {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 已被删除，已忽略该依赖", depID))
			continue
		}
		dependsUnique = append(dependsUnique, depID)
	}
	priority := it.Priority
	if priority == 0 {
		priority = 5
	}
	anchors := pidList(it.AssetIDs)
	seen := map[int64]bool{}
	unique := anchors[:0]
	for _, id := range anchors {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	anchors = unique
	// Authorization boundaries stay: assets must be visible to this task and must
	// not hit the operator's intercept rules.
	if t.as != nil && t.taskID > 0 && len(anchors) > 0 {
		visible, err := t.as.GetByIDsInScope(t.taskID, anchors)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("资产可见范围校验失败：%w", err)
		}
		if len(visible) != len(anchors) {
			return 0, warnings, false, false, "", fmt.Errorf("资产 %v 不在本任务可测范围内：先用 list_assets 确认。若确属目标：worker 侧先用 request_scope_expansion 记录归属证据；planner 复核后调用 add_task_scope（公司资产先 add_company_scope 再 add_task_scope company）扩面，再派发意图。不要直接测试范围外资产", anchors)
		}
	}
	if t.as != nil && len(anchors) > 0 {
		hits, err := t.as.CheckAssetsIntercept(t.taskID, anchors)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("资产拦截校验失败：%w", err)
		}
		if len(hits) > 0 {
			var b strings.Builder
			fmt.Fprintf(&b, "意图「%s」绑定的资产未通过测试范围校验，请停止对相关资产进行测试：", it.Summary)
			for _, h := range hits {
				fmt.Fprintf(&b, "\n - %s", h.Describe())
			}
			return 0, warnings, false, false, "", fmt.Errorf("%s", b.String())
		}
	}
	// Lean Autonomy Kernel: every intent bound to a validated open goal_id is
	// trusted as a legitimate exploration angle toward that goal (no graph-reach
	// penalty or warning that discourages fresh divergent hypotheses).
	goalLinkVerified := goalID > 0
	if t.ts != nil {
		if similar, serr := t.ts.SimilarLiveIntents(it.Summary, 3); serr == nil && len(similar) > 0 {
			ids := make([]string, 0, len(similar))
			for _, si := range similar {
				ids = append(ids, fmt.Sprintf("#%d", si.ID))
			}
			warnings = append(warnings, fmt.Sprintf(
				"已存在摘要相同的活跃意图 %s：仍已创建。若这次有新的假设/入口/验证条件，请确认已写明差异；确属重复可自行 drop_intent",
				strings.Join(ids, ", ")))
		}
	}
	payload := map[string]any{"summary": it.Summary}
	if goalID > 0 {
		payload["goal_id"] = goalID
		payload["goal_link_verified"] = true
	}
	if reason != "" {
		payload["goal_unlinked_reason"] = reason
		if note != "" {
			payload["goal_unlinked_note"] = note
		}
	}
	if len(leadIDs) > 0 {
		payload["lead_ids"] = leadIDs
	}
	if len(anchors) > 0 {
		payload["asset_ids"] = anchors
	}
	if it.Verification {
		payload["verification"] = true
	}
	if obs := strings.TrimSpace(it.Observation); obs != "" {
		payload["planner_observation"] = obs
	}
	if h := strings.TrimSpace(it.Hypothesis); h != "" {
		payload["hypothesis"] = h
	}
	if sc := strings.TrimSpace(it.SuccessCriteria); sc != "" {
		payload["success_criteria"] = sc
	}
	if stop := strings.TrimSpace(it.StopCondition); stop != "" {
		payload["stop_condition"] = stop
	}
	if ra := sanitizeFreeRiskArea(it.RiskArea); ra != "" {
		payload["risk_area"] = ra
	}
	if tech := db.NormalizeTechniques(it.Techniques); len(tech) > 0 {
		payload["techniques"] = tech
	}
	contract := map[string]any{}
	if m := strings.TrimSpace(it.Mechanism); m != "" {
		contract["mechanism"] = m
	}
	if r := db.NormalizeRouteKey(it.Route); r != "" {
		contract["route"] = r
	}
	if len(it.Produces) > 0 {
		produces := make([]string, 0, len(it.Produces))
		for _, p := range it.Produces {
			if p = strings.TrimSpace(p); p != "" {
				produces = append(produces, p)
			}
		}
		if len(produces) > 0 {
			contract["produces"] = produces
		}
	}
	if a := strings.TrimSpace(it.Acceptance); a != "" {
		contract["acceptance"] = a
	}
	if len(contract) > 0 {
		payload["contract"] = contract
	}
	depMode := strings.ToLower(strings.TrimSpace(it.DependsOnMode))
	if depMode != db.DependencyModeStrict {
		depMode = db.DependencyModeAdvisory
	}
	if len(dependsUnique) > 0 {
		payload["depends_on"] = dependsUnique
		payload["depends_on_mode"] = depMode
	}
	if len(it.Requires) > 0 {
		// 格式在 db.validateStoredRequires 里还会再校验一次（AddIntentGraph 入口）；
		// 这里先给模型一个可读错误，避免整条意图因为一个笔误被丢。
		if err := t.ts.ValidateRequirements(it.Requires); err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("requires 无效：%w", err)
		}
		payload["requires"] = it.Requires
	}
	if rg := strings.TrimSpace(it.RaceGroup); rg != "" {
		if !db.ValidRaceGroup(rg) {
			warnings = append(warnings, fmt.Sprintf("race_group %q 需要匹配 ^[a-zA-Z0-9._-]{1,64}$，已忽略", rg))
		} else {
			// A race group is one obstacle's mutually exclusive hypotheses. Letting
			// two goals share a group lets a winner cancel another goal's only
			// branch, which is the exact drift 0.9.43 introduced.
			if t.ts != nil {
				if conflict, cerr := t.ts.RaceGroupGoalConflict(rg, goalID); cerr != nil {
					return 0, warnings, false, false, "", fmt.Errorf("race_group %q 校验失败: %w", rg, cerr)
				} else if conflict {
					return 0, warnings, false, false, "", fmt.Errorf("race_group %q 已包含其它目标的成员：赛马组只能属于同一个 goal_id（当前 goal_id=%d），请拆组", rg, goalID)
				}
			}
			payload["race_group"] = rg
		}
	}
	edges := make([]db.IntentEdge, 0, len(parents)+len(dependsUnique)+2)
	if goalID > 0 {
		edges = append(edges, db.IntentEdge{From: goalID, Rel: db.RelSpawns})
	}
	for _, parent := range parents {
		edges = append(edges, db.IntentEdge{From: parent, Rel: db.RelDerivedFrom})
		// 以据点/凭据派生意图时，同时记一条 uses：这说明该战果已经被真正消费，
		// 不只存在于 outstanding_loot 列表里。Bash 侧的消费无法逐命令追踪，但
		// planner 显式把战果作为 parent 已经是最可靠的可审计信号。
		if n, err := t.ts.GetNodeWithSources(parent); err == nil && n != nil &&
			(n.Kind == db.KindFoothold || n.Kind == db.KindCredential) {
			edges = append(edges, db.IntentEdge{From: 0, To: parent, Rel: db.RelUses})
		}
	}
	if len(parents) == 0 {
		if origin, err := t.ts.OriginFactID(); err == nil && origin > 0 {
			edges = append(edges, db.IntentEdge{From: origin, Rel: db.RelDerivedFrom})
		}
	}
	for _, depID := range dependsUnique {
		// From=0 is filled with the new intent id by AddIntentGraph.
		edges = append(edges, db.IntentEdge{From: 0, To: depID, Rel: db.RelDependsOn})
	}
	routeKey := resolveIntentRouteKey(it, anchors, parents)
	// 方案 A（队列分级软/硬背压 + 全新路线广度喘息）：
	//   - 高优突破方向（priority >= 8、直接派生自高危 finding/foothold/credential/hint）允许豁免高水位 hardCap，不再设单路线硬拒绝，避免深挖热链被强行掐断；
	//   - 全新独立路线（explicit route/risk_area/asset_ids 且当前尚无存活意图、priority >= 5、非非突破类低/中危 finding）在 hardCap 之上享有小额广度喘息窗口，避免被存量热链彻底堵死；
	//   - 其余常规排队方向超 softCap 提醒收敛，达 hardCap 拒收。
	// priority 是 planner 自评的：若无条件认可它，hardCap 对任何自称"直通目标"
	// 的意图都失效。高优豁免只保留客观依据——派生自高危战果，或意图确实挂在
	// 某个 open goal 上（goalID 已校验 open）。纯自评 priority>=8 不再豁免；
	// 摘要里写"按提示"也不豁免（文本自指）。无 open goal 的任务（goalless /
	// 人工直投）没有目标可挂，维持原语义：队列安全仍由 hardCap 兜底，但不因
	// 缺少 goal 而拒绝高优人工工作。
	noOpenGoals := false
	if t.ts != nil {
		if ids, oerr := t.ts.OpenGoalIDs(); oerr == nil && len(ids) == 0 {
			noOpenGoals = true
		}
	}
	// A goal link only counts as an objective basis when the host could verify it
	// (see goal_link_verified above); otherwise priority>=8 is still self-assigned.
	// Keep the hard-cap exemption objective: a verified goal link, a goalless
	// task, or a high/critical finding parent. Self-assigned priority and a bare
	// goal_unlinked_reason still cannot bypass the cap (label gaming).
	isHighPriorityBreakthrough := breakthroughParent || (priority >= 8 && (goalLinkVerified || noOpenGoals))
	if t.ts != nil {
		_, hardCap := t.frontierBudgetCaps()
		claimable := claimableOverride
		if claimable < 0 {
			if snap, serr := t.ts.IntentDispatchSnapshot(); serr == nil {
				_, claimable = snap.ExploreWorkCounts() // 自动验证不占自主探索的 hard cap
			}
		}
		routeLive := 0
		if claimable >= hardCap {
			if routeCountsOverride != nil {
				routeLive = routeCountsOverride[routeKey]
			} else if counts, cerr := t.ts.LiveRouteIntentCounts(); cerr == nil {
				if c, ok := counts[routeKey]; ok {
					routeLive = c.Open + c.Running
				}
			}
		}
		workers := t.effectiveWorkerConcurrency()
		freshRouteSlack := max(2, workers/2)
		hasExplicitSurface := strings.TrimSpace(it.Route) != "" || strings.TrimSpace(it.RiskArea) != "" || len(anchors) > 0
		freshBreadthBypass := !isHighPriorityBreakthrough && !hasNonBreakthroughFindingParent &&
			priority >= 5 && hasExplicitSurface && routeLive == 0 && claimable < hardCap+freshRouteSlack

		switch {
		case claimable >= hardCap && !isHighPriorityBreakthrough && !freshBreadthBypass:
			return 0, warnings, false, false, routeKey, fmt.Errorf(
				"活跃队列已达硬上限 (%d >= %d)：请先用 reprioritize_intents / drop_intent 清理旧分支后再追加新方向",
				claimable, hardCap)
		case claimable >= hardCap && freshBreadthBypass:
			warnings = append(warnings, fmt.Sprintf(
				"已启用全新独立路线广度保留名额（route=%s 在队列积压 %d >= hard_cap %d 时仍准予入队）",
				routeKey, claimable, hardCap))
		}
	}
	if it.AllowDuplicate {
		payload["allow_duplicate"] = true
	}
	origin := "planner"
	if t.mainSeg != nil {
		origin = db.IntentDispatchedByMainAgent
		payload[db.IntentDispatchedByKey] = db.IntentDispatchedByMainAgent
		payload[db.IntentMainSegKey] = *t.mainSeg
	}
	id, deduplicated, err := t.ts.AddIntentGraphDedup(payload, priority, anchors, origin, edges)
	if err == nil {
		if deduplicated && t.mainSeg != nil {
			_ = t.ts.AttachIntentMainCallback(id, *t.mainSeg)
		}
		t.maybeRenewDeepenFocusLease(id, goalID, priority, anchors)
		if deduplicated {
			warnings = append(warnings, fmt.Sprintf("已存在同方向存活意图 #%d，已自动归并（若需并发新假设请调整 summary/parent_ids 或传 allow_duplicate=true）", id))
		}
	}
	counted := err == nil && !deduplicated
	countedExplore := err == nil && !deduplicated && !goalPresent && reason != "" && reason != "cleanup" && reason != "no_open_goal"
	return id, warnings, counted, countedExplore, routeKey, err
}

// maybeRenewDeepenFocusLease extends an active deepen focus lease when the Planner
// dispatches goal-linked or high-priority work matching the active focus targets.
// Refreshes only after 5 minutes to preserve prompt cache stability inside the bucket.
func (t *ToolSet) maybeRenewDeepenFocusLease(intentID, goalID int64, priority int, anchors []int64) {
	if t == nil || t.ts == nil || intentID <= 0 || (goalID <= 0 && priority < 7) {
		return
	}
	focus, err := t.ts.GetExplorationFocus()
	if err != nil || focus.Mode != db.ExploreModeDeepen || !focus.HasTargets() {
		return
	}
	if age, known := focus.Age(time.Now()); known && age < 5*time.Minute {
		return
	}
	routes, err := t.ts.IntentRoutes([]int64{intentID})
	if err != nil || !focus.Matches(routes[intentID], anchors) {
		return
	}
	_ = t.ts.RenewExplorationFocusLease()
}

func parseIntentGoalRef(raw json.RawMessage) (int64, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false, nil
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		if n <= 0 {
			return 0, false, fmt.Errorf("goal_id 必须是正整数")
		}
		return n, true, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil || n <= 0 {
			return 0, false, fmt.Errorf("goal_id 必须是正整数（收到 %q）", text)
		}
		return n, true, nil
	}
	return 0, false, fmt.Errorf("goal_id 必须是正整数")
}

func validGoalUnlinkedReason(reason string) bool {
	switch reason {
	case "exploration", "no_open_goal", "seed", "human_direct", "cleanup":
		return true
	}
	return false
}

func (t *ToolSet) addIntent() actool.CoreTool {
	schema := obj(map[string]any{
		"intents":              map[string]any{"type": "array", "description": "要新增的探索方向数组。每个元素字段同下方顶层字段（summary/asset_ids/parent_ids/priority）。", "items": map[string]any{"type": "object"}},
		"summary":              str("[单条] 一句话描述这个探索方向：在哪个具体入口（路径/主机/参数/版本）做什么 + 验证什么。重试/复核已有方向时写清这次变了什么（身份/入口/手法/版本/新证据）。"),
		"asset_ids":            map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "本方向针对的目标资产 id（list_assets 返回的资产 id，尽量传；全局侦察可留空）。"},
		"lead_ids":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：接手的线索 L<fact>-<index> / 提案 P<fact>-<index>；自动附来源，不用重复填 parent_ids。原文明确匹配唯一父节点线索时会自动关联，不必为了追踪填表。"},
		"goal_id":              idp("有未达成目标时必填：本方向服务的 open 目标 id，写入 goal --spawns--> intent；与 goal_unlinked_reason 二选一。"),
		"goal_unlinked_reason": str("可选：当没有可服务目标或确属纯外围探索时必填，exploration|no_open_goal|seed|human_direct|cleanup；与 goal_id 二选一。"),
		"goal_unlinked_note":   str("可选：说明该方向为什么暂不服务目标（审计用）。"),
		"parent_ids":           map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：驱动本方向的事实/发现/据点/凭据/AD对象/云对象节点 id；顶层全新方向留空，会自动挂到任务起点。否定/已忽略事实默认不能作父节点。"},
		"verification":         boolp("可选：true 表示这是对旧否定/已忽略结论的复核实验（只有此时允许把 negative/dismissed 事实作为父节点）；应同时用 hypothesis/stop_condition 写清本次要验证的条件变化。"),
		"depends_on":           map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：前置意图 id。默认 advisory：只影响排序、不阻塞领取；只有 depends_on_mode=strict 才在前置仍 open/running/paused 时暂缓派发。"},
		"depends_on_mode":      str("可选：advisory（默认，只排序）或 strict（强串行）。strict 也会在前置进入任何终态后 fail-open，不会永久卡死。"),
		"observation":          str("可选：规划者轻量自检中看到、但还不足以作为证据的观察/猜想；随意图交给 worker 验证，不写入事实图，也不能当已观察事实引用。"),
		"hypothesis":           str("可选：本方向的明确假设（若 X 则 Y），供复盘/去重/验收。"),
		"success_criteria":     str("可选：什么结果算完成/无产出，供 worker 自检与规划复盘。"),
		"stop_condition":       str("可选：什么证据出现就停止该方向，避免空转；重试/复核已有方向时应当填写，避免循环。"),
		"mechanism":            str("可选：稳定打法键（如 shiro-deserialize），用于态势聚合、人工去重参考；不再作为硬去重门。"),
		"route":                str("可选：路线/链路名（如 auth-bypass->shiro-rce），用于态势聚合与并行调度。"),
		"produces":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：约定产物（rce/foothold/credential/...）。"},
		"acceptance":           str("可选：产物验收条件（有命令回显/可重复/可读取等）。"),
		"risk_area":            str("可选：任意简短风险归类标签（自由填写，不限制探索方向与漏洞类型，也可留空）。"),
		"techniques":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：ATT&CK 技术 ID（T1190 等）。"},
		"priority":             intp("优先级 0-10，默认 5（8-10=高危突破/战果利用/直通目标深挖，5-7=常规探索，1-4=低优外围备份）"),
		"requires":             map[string]any{"type": "array", "description": "可选：本方向执行前必须已具备的前提（HoloCell 休眠）。列出的 fact/capability/credential 全部满足前，意图以 waiting 落库、不占槽位、不进 frontier；新事实/战果满足后系统自动唤醒并转回待领。元素：{type: fact|capability|credential, node_id 或 key, polarity?, max_age_seconds?, verification?, target?}。用于：需要先拿到某条凭据/某台机器会话才能继续的方向。", "items": map[string]any{"type": "object"}},
		"race_group":           str("可选：赛马组名（^[a-zA-Z0-9._-]{1,64}$）。同一障碍的多条互斥假设共用一组：并行执行，首个产出 observed+positive 事实或 confirmed 中/高危 finding 的意图获胜，其余活态成员被取消为 race_lost（已有产出保留）。只把\"先验者胜出后其余确实没有继续价值\"的假设编成一组；不同 URL 的同类测试不要硬编成一组。"),
		"allow_duplicate":      boolp("可选：true 时显式跳过宿主存活意图写前去重，允许对同方向强制并发派发新假设（默认 false；同接口不同手法/summary 天然不去重）。"),
	})
	return t.writeExpTool("add_intent", "生成【探索方向】写入 frontier，并连入探索链路。意图是开放的探索方向：summary 一句话写清要在哪个入口做什么、验证什么。优先把一轮筛出的多个方向放进 intents 数组一次提交；返回 ids 与 intents 等长同序，失败项 id=0 并带 errors。若开放目标本身要求生成方案/报告，填其 goal_id 正常推进；若目标为漏洞/拿权/覆盖等技术目的，严禁以 exploration 派发汇总/校对报告类元文书任务。规划者的轻量观察用 observation 交接（worker 会看到「待验证，不是证据」），不要写成事实。重试/复核已有方向时，summary 必须写清这次变化（身份/入口/手法/版本/新证据）并填 hypothesis/stop_condition；只换措辞不算新方向。不要给 Worker 设置固定轮次/时长预算：本工具无此参数，Worker 按完成/停止条件自然收尾；若操作约束要求 Worker 自然完成，也不要在 summary/stop_condition/success_criteria 等文本字段里自设固定请求次数/尝试次数/轮次/时长上限（如“≤12 次 live”），只写结果型完成/停止条件，限速/并发/出口等安全边界可保留。",
		schema,
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Intents []intentItem `json:"intents"`
				intentItem
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Intents) > 0
			items := a.Intents
			if !batch {
				items = []intentItem{a.intentItem}
			}
			claimable := -1
			breadthDeficit := 0
			breadthDominant := ""
			if budget, err := t.frontierBudgetSnapshot(); err == nil {
				claimable = budget.Claimable
				breadthDeficit = budget.BreadthDeficit
				breadthDominant = budget.BreadthDominantRoute
			}
			exploreClaimable := -1
			var routeCounts map[string]int
			if t.ts != nil {
				if counts, err := t.ts.LiveRouteIntentCounts(); err == nil {
					routeCounts = make(map[string]int, len(counts))
					for rk, c := range counts {
						routeCounts[rk] = c.Open + c.Running
					}
				}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			warns := map[string][]string{}
			created := false
			createdRoutes := map[string]bool{}
			for i, it := range items {
				id, warnings, counted, countedExplore, rk, err := t.addOneIntentWithBudget(it, claimable, exploreClaimable, routeCounts)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				if counted && claimable >= 0 {
					claimable++
				}
				if counted && routeCounts != nil && rk != "" {
					routeCounts[rk]++
				}
				if counted && rk != "" {
					createdRoutes[rk] = true
				}
				if countedExplore && exploreClaimable >= 0 {
					exploreClaimable++
				}
				ids[i] = id
				if len(warnings) > 0 {
					warns[strconv.Itoa(i)] = warnings
				}
				created = true
			}
			// Breadth is never globally switched off by a goal gap: a waiting-only
			// or zero-branch goal must not silence the independent-route warning.
			breadthWarning := ""
			if created && breadthDeficit > 0 && breadthDominant != "" {
				distinct := false
				for route := range createdRoutes {
					if route != breadthDominant {
						distinct = true
						break
					}
				}
				if !distinct {
					breadthWarning = "本轮未补不同 route/mechanism 的次优方向；若存在未覆盖入口请补一条，若被授权/依赖/范围封死请说明原因。"
				}
			}
			if !batch {
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				// 单条提交也必须走和批量相同的“新意图可能复活任务”路径；此前提前
				// return 会漏掉 resumeTask，导致已完成/暂停任务里的单条补派不被拉起。
				if created && t.resumeTask != nil {
					t.resumeTask()
				}
				if created && t.notifyWorkers != nil {
					t.notifyWorkers()
				}
				msg := fmt.Sprintf("intent created: %d", ids[0])
				if w := warns["0"]; len(w) > 0 {
					msg += "\nwarnings: " + strings.Join(w, "; ")
				}
				if breadthWarning != "" {
					msg += "\nbreadth_warning: " + breadthWarning
				}
				return actool.Text(msg), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			if len(warns) > 0 {
				out["warnings"] = warns
			}
			if breadthWarning != "" {
				out["breadth_warning"] = breadthWarning
			}
			if created && t.resumeTask != nil {
				t.resumeTask()
			}
			if created && t.notifyWorkers != nil {
				t.notifyWorkers()
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) listGoals() actool.CoreTool {
	return t.readExpTool("list_goals", "列出本任务的目标节点及其状态（open/met），用于判断是否达成。",
		obj(map[string]any{}),
		func(context.Context, json.RawMessage) (actool.Result, error) {
			g, _ := t.ts.ListByKind(db.KindGoal, 100)
			return jsonResult(g)
		})
}

// goalStatus is the structured "what does this goal still lack" query the
// planner never had: list_goals only returns node state, and drift.goal_gaps is
// only a window inside the overview. Without it, judging completion and judging
// where to steer both degrade to prose.
func (t *ToolSet) goalStatus() actool.CoreTool {
	return t.readExpTool("goal_status", "按目标返回结构化的进度与缺口：linked/open/running/waiting/done 意图数、证据数、直接无产出分支数、最近证据年龄、验收判据(acceptance)，以及该目标当前是否 starving（无有产出的活分支）。判断「还差什么/该往哪补」用它，而不是只看 list_goals 的状态。",
		obj(map[string]any{"goal_id": idp("可选：只看这一个目标；省略则返回全部未达成目标")}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("goal_status 需要任务上下文"), nil
			}
			var a struct {
				GoalID int64 `json:"goal_id"`
			}
			_ = json.Unmarshal(in, &a)
			var goals []*db.Node
			if a.GoalID > 0 {
				n, err := t.ts.GetNode(a.GoalID)
				if err != nil || n == nil || n.Kind != db.KindGoal {
					return actool.Errorf("goal_id 必须是本任务的目标节点"), nil
				}
				goals = []*db.Node{n}
			} else {
				all, err := t.ts.ListByKind(db.KindGoal, 100)
				if err != nil {
					return actool.Errorf("读取目标失败: " + err.Error()), nil
				}
				for _, g := range all {
					if g != nil && g.State == "open" {
						goals = append(goals, g)
					}
				}
			}
			ids := make([]int64, 0, len(goals))
			for _, g := range goals {
				ids = append(ids, g.ID)
			}
			progress, _ := t.ts.GoalProgressFor(ids)
			drift, _ := t.ts.GoalDriftFor(ids)
			capProgress, _ := t.ts.GoalCapabilityProgress(ids)
			blockedMap, _ := t.ts.GoalOpenPrerequisites(ids)
			gapSet := map[int64]bool{}
			if gaps, gerr := t.ts.OpenGoalGapIDs(64); gerr == nil {
				for _, id := range gaps {
					gapSet[id] = true
				}
			}
			rows := make([]map[string]any, 0, len(goals))
			for _, g := range goals {
				var p struct {
					Text       string   `json:"text"`
					Acceptance string   `json:"acceptance"`
					TargetPct  *float64 `json:"target_pct"`
				}
				_ = json.Unmarshal(g.Payload, &p)
				row := map[string]any{"id": g.ID, "state": g.State, "text": clipLine(p.Text, 200)}
				if pr, ok := progress[g.ID]; ok {
					row["intents"] = map[string]any{
						"total": pr.IntentTotal, "open": pr.Open, "running": pr.Running,
						"waiting": pr.Waiting, "done": pr.Done, "evidence": pr.Evidence,
					}
					row["done_without_evidence"] = pr.Done > 0 && pr.Evidence == 0
				}
				if d, ok := drift[g.ID]; ok {
					row["direct_no_yield"] = d.DirectNoYield
					row["no_live_branch"] = d.NoLive
					if d.LastEvidenceAgeMinutes >= 0 {
						row["last_evidence_age_min"] = d.LastEvidenceAgeMinutes
					}
				}
				if prereqs := blockedMap[g.ID]; len(prereqs) > 0 {
					row["blocked_by"] = prereqs
					row["ready"] = false
				} else {
					row["ready"] = true
				}
				row["starving"] = gapSet[g.ID]
				if cp, ok := capProgress[g.ID]; ok {
					row["requires_capability"] = cp.RequiresCapability
					if caps := capabilityEvidenceMap(cp); len(caps) > 0 {
						row["capabilities"] = caps
					}
					row["capability_gap"] = cp.Gap
					if cp.InfoFacts+cp.ClueFacts > 0 {
						row["capability_info_facts"] = cp.InfoFacts + cp.ClueFacts
					}
					if cp.ClueFacts > 0 {
						row["capability_clue_facts"] = cp.ClueFacts
					}
				}
				if p.Acceptance != "" {
					row["acceptance"] = clipLine(p.Acceptance, 300)
				}
				if p.TargetPct != nil {
					row["target_pct"] = *p.TargetPct
					// Coverage goals are machine-checked; surface the live value so the
					// planner can see the distance without a separate ledger tool
					// (coverage_matrix is deliberately planner-banned by ARTEX parity).
					if t.as != nil && t.taskID > 0 {
						if cov, cerr := t.as.TaskCoverageWithSources(t.taskID); cerr == nil && cov != nil && cov.Pct != nil {
							row["coverage_pct"] = *cov.Pct
							row["coverage_tested"] = cov.Tested
							row["coverage_denominator"] = cov.Denominator
						}
					}
				}
				rows = append(rows, row)
			}
			return jsonResult(map[string]any{"goals": rows})
		})
}

// setGoalPrerequisite marks a goal as a post-step that depends on another goal
// (cleanup-after-access, report-after-proof, etc.). A blocked goal is excluded
// from the goal-gap alarm and add_intent refuses placeholder work for it.
func (t *ToolSet) setGoalPrerequisite() actool.CoreTool {
	return t.writeExpTool("set_goal_prerequisite", "标记目标的前置关系：goal 依赖 prerequisite_goal。用于「拿到权限后再清理痕迹/写报告/收尾」这类后置目标。前置目标仍未达成时，该目标被阻塞：不计入目标缺口，add_intent 会被拒绝，不要用文档/汇总/占位意图去填缺口。action=add（默认）或 remove。",
		obj(map[string]any{
			"goal_id":              idp("后置目标 id"),
			"prerequisite_goal_id": idp("前置目标 id"),
			"action":               str("add（默认）或 remove"),
		}, "goal_id", "prerequisite_goal_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_goal_prerequisite 需要任务上下文"), nil
			}
			var a struct {
				GoalID       int64  `json:"goal_id"`
				Prerequisite int64  `json:"prerequisite_goal_id"`
				Action       string `json:"action"`
			}
			_ = json.Unmarshal(in, &a)
			switch strings.ToLower(strings.TrimSpace(a.Action)) {
			case "", "add":
				if err := t.ts.SetGoalPrerequisite(a.GoalID, a.Prerequisite); err != nil {
					return actool.Errorf("设置目标前置失败: " + err.Error()), nil
				}
				return actool.Text(fmt.Sprintf("goal prerequisite set: %d depends on %d", a.GoalID, a.Prerequisite)), nil
			case "remove":
				if err := t.ts.DropGoalPrerequisite(a.GoalID, a.Prerequisite); err != nil {
					return actool.Errorf("移除目标前置失败: " + err.Error()), nil
				}
				return actool.Text(fmt.Sprintf("goal prerequisite removed: %d -> %d", a.GoalID, a.Prerequisite)), nil
			default:
				return actool.Errorf("action 必须是 add 或 remove"), nil
			}
		})
}

// goalBoard is the planner's goal-scoped blackboard workspace: the active goal,
// its testable hypotheses (intents), evidence, proof gaps and digest in one
// read. goal_status remains the compact all-goal triage view.
func (t *ToolSet) goalBoard() actool.CoreTool {
	return t.readExpTool("goal_board", "目标工作区：返回 active goal（省略 goal_id 时自动选择 starving/最老 open 目标）、关联意图（假设/停止条件/状态/产出）、证据、proof gap 与 progress/drift/proof 摘要。开局或需要假设明细时用；需要全部目标的紧凑 triage 时用 goal_status。",
		obj(map[string]any{"goal_id": idp("可选：目标节点 id；省略则返回 active goal")}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("goal_board 需要任务上下文"), nil
			}
			var a struct {
				GoalID int64 `json:"goal_id"`
			}
			_ = json.Unmarshal(in, &a)
			goalID := a.GoalID
			reason := "explicit"
			if goalID <= 0 {
				goalID = t.ts.ActiveGoalID()
				reason = "active"
			}
			if goalID <= 0 {
				return jsonResult(map[string]any{"active_goal_id": 0, "active_reason": "no_open_goal", "board": nil})
			}
			b, err := t.ts.GoalBoardFor(context.Background(), goalID, 20)
			if err != nil {
				return actool.Errorf("读取目标工作区失败: " + err.Error()), nil
			}
			if b == nil {
				return actool.Errorf("goal_id 必须是本任务的目标节点"), nil
			}
			if reason == "active" && b.Digest.Starving {
				reason = "starving"
			}
			return jsonResult(map[string]any{"active_goal_id": goalID, "active_reason": reason, "board": b})
		})
}

func (t *ToolSet) proveGoal() actool.CoreTool {
	return t.writeExpTool("prove_goal", "把证据节点连到目标节点并标记 met。证据必须是 confirmed/observed 事实（带结构化来源）、confirmed 漏洞或 active 据点/凭据。能力型目标（RCE/控制权/敏感数据/越权等）只能用 high/critical confirmed 漏洞或 active 战果证明；否定/过期/被矛盾的事实不能证明。若证据来自本任务其他分支（如纯探索或兄弟目标）且已直接满足本目标，显式传 cross_branch=true 即可审计落库，无需建空意图重跑；跨任务证据传 external=true。reason 必填。证据边、理由与目标状态在同一事务里提交：写入失败会明确报错，不会假装成功。",
		obj(map[string]any{
			"goal_id":      idp("目标节点 id"),
			"evidence_id":  idp("证明它的发现/事实/据点/凭据节点 id"),
			"reason":       str("【必填】为什么这个证据满足该目标（随证据边与目标一起落库）"),
			"cross_branch": boolp("可选：证据来自本任务其他分支（如纯探索/兄弟目标）且已直接满足本目标时传 true，免去建空意图重跑；仍执行全部证据真实性与能力门槛校验"),
			"external":     boolp("可选：仅用于直接关联任务的外部证据；本任务证据请留空或使用 cross_branch=true"),
		}, "goal_id", "evidence_id", "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				GoalID      json.RawMessage `json:"goal_id"`
				EvidenceID  json.RawMessage `json:"evidence_id"`
				Reason      string          `json:"reason"`
				CrossBranch bool            `json:"cross_branch"`
				External    bool            `json:"external"`
			}
			_ = json.Unmarshal(in, &a)
			goal, ev := pid(a.GoalID), pid(a.EvidenceID)
			if goal == 0 || ev == 0 {
				return actool.Errorf("goal_id 和 evidence_id 必填"), nil
			}
			goalNode, err := t.ts.GetNode(goal)
			if err != nil || goalNode == nil || goalNode.Kind != db.KindGoal {
				return actool.Errorf("goal_id 必须是本任务的目标节点"), nil
			}
			if a.External {
				// Planner may only mark evidence from a directly related task as
				// external. Local cross-branch evidence must use cross_branch=true.
				if local, _ := t.ts.GetNode(ev); local != nil {
					return actool.Errorf("本任务证据不能声明 external=true：若证据来自本任务其他分支请显式传 cross_branch=true；跨任务证据才使用 external"), nil
				}
			}
			if a.CrossBranch {
				if local, _ := t.ts.GetNode(ev); local == nil {
					return actool.Errorf("cross_branch=true 仅用于本任务节点：跨任务证据请传 external=true"), nil
				}
			} else {
				// A goal with no linked intent has no branch to audit unless
				// Planner explicitly invokes cross_branch=true for a local finding.
				progress, _ := t.ts.GoalProgressFor([]int64{goal})
				if progress[goal].IntentTotal == 0 {
					return actool.Errorf(fmt.Sprintf("目标 %d 还没有关联意图：请先 add_intent(goal_id=%d) 让证据能沿目标分支追溯，或对本任务其他分支已获得的合法证据显式传 cross_branch=true", goal, goal)), nil
				}
			}
			if msg := t.coverageGoalProofError(goalNode); msg != "" {
				return actool.Errorf(msg), nil
			}
			out, err := t.ts.ProveGoalWithOptions(goal, ev, a.Reason, db.GoalProofOptions{External: a.External, CrossBranch: a.CrossBranch})
			if err != nil {
				return actool.Errorf("prove_goal: " + err.Error()), nil
			}
			prefix := fmt.Sprintf("goal %d marked met", goal)
			if out.AlreadyMet {
				prefix = fmt.Sprintf("goal %d 原本已是 met（新证据已登记）", goal)
			}
			// 目标全部了结（达成或放弃）时收官；放弃不是达成，文案必须分开。
			if out.OpenGoals == 0 {
				t.GoalMet = true
				if out.AbandonedGoals > 0 {
					t.Reason = fmt.Sprintf("所有目标均已了结（达成 %d / 放弃 %d，最后由 goal %d 触发）", out.MetGoals, out.AbandonedGoals, goal)
					return actool.Text(fmt.Sprintf("%s；本任务已无未达成目标（达成 %d / 放弃 %d），按「已了结」收官", prefix, out.MetGoals, out.AbandonedGoals)), nil
				}
				t.Reason = fmt.Sprintf("所有 %d 个目标均已 met（最后由 goal %d 触发）", out.MetGoals, goal)
				return actool.Text(fmt.Sprintf("%s；本任务所有 %d 个目标均已达成，自动收官", prefix, out.MetGoals)), nil
			}
			return actool.Text(fmt.Sprintf("%s；仍有 %d 个未达成目标", prefix, out.OpenGoals)), nil
		})
}

// coverageGoalProofError makes the auto-added coverage goal machine-checkable:
// a coverage target is met only when the task's actual coverage percentage
// reaches target_pct. Ordinary evidence cannot prove a numeric acceptance goal.
func (t *ToolSet) coverageGoalProofError(goal *db.Node) string {
	if goal == nil {
		return ""
	}
	var p struct {
		Kind      string   `json:"kind"`
		TargetPct *float64 `json:"target_pct"`
	}
	_ = json.Unmarshal(goal.Payload, &p)
	if p.Kind != "coverage_acceptance" {
		return ""
	}
	if t.as == nil || t.taskID <= 0 {
		return "覆盖验收目标需要资产覆盖数据；当前任务没有可用的资产存储，不能证明该目标"
	}
	cov, err := t.as.TaskCoverageWithSources(t.taskID)
	if err != nil || cov == nil {
		return "覆盖验收目标读取覆盖度失败，不能标记达成"
	}
	if cov.Pct == nil {
		return "覆盖验收目标的分母为 0（范围未锚定）：先登记任务资产范围并完成覆盖，再 prove_goal"
	}
	target := 100.0
	if p.TargetPct != nil {
		target = *p.TargetPct
	}
	if *cov.Pct+0.0001 < target {
		return fmt.Sprintf("覆盖验收目标要求覆盖度 %.0f%%，当前仅 %.1f%%（已测 %d / 范围 %d）：先补测缺口，不能 prove_goal", target, *cov.Pct, cov.Tested, cov.Denominator)
	}
	return ""
}

func (t *ToolSet) goalMet() actool.CoreTool {
	return writeTool("goal_met", "【立即结束整个任务】——**仅用于没有显式目标(goals)的任务**：有目标时请用 prove_goal 逐个证明（系统会在最后一个目标达成时自动收官）。它必须带上证明任务已达成的【证据节点】(evidence_id)，空口无凭的「完成了」会被拒收。⚠️它不是用来“结束本轮规划”的：本轮没有新意图要派、或在等 worker 产出，都【直接结束本轮即可，不要调本工具】（0 个意图是完全正常的）。",
		obj(map[string]any{
			"reason":      str("达成理由：这个证据为什么说明任务已经完成"),
			"evidence_id": idp("证明任务已达成的事实/漏洞节点 id（必填；必须是前面 work 或主 Agent 已写下的结论，planner 不直接写事实，需先让 worker 写下结论）"),
		}, "reason", "evidence_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("goal_met 需要任务上下文"), nil
			}
			var a struct {
				Reason     string          `json:"reason"`
				EvidenceID json.RawMessage `json:"evidence_id"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.Reason) == "" {
				return actool.Errorf("goal_met: reason 必填——写清这个证据为什么说明任务已达成"), nil
			}
			// 有目标的任务只能用 prove_goal：那里有「证据→目标」的边，goal_met 没有。
			if goals, err := t.ts.ListByKind(db.KindGoal, 1000); err == nil && len(goals) > 0 {
				return actool.Errorf(fmt.Sprintf("本任务有 %d 个目标：请用 prove_goal 逐个证明（最后一个达成时系统会自动收官）。"+
					"goal_met 只用于没有显式目标的任务——它会跳过「证据→目标」的关联", len(goals))), nil
			}
			ev := pid(a.EvidenceID)
			if ev <= 0 {
				return actool.Errorf("goal_met: evidence_id 必填——没有证据的「任务完成」是一句口号。" +
					"请指向证明任务已达成的【事实/漏洞】节点（planner 不直接写事实：先让 worker 把结论写成事实，再来证明）"), nil
			}
			node, err := t.ts.GetNodeWithSources(ev)
			if err != nil || node == nil || (node.Kind != db.KindFact && node.Kind != db.KindFinding) {
				return actool.Errorf("goal_met: evidence_id 必须是本任务（或直接关联任务）的事实/漏洞节点"), nil
			}
			if node.Kind == db.KindFact && node.State != "confirmed" {
				return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 状态是 %q：只有 confirmed 事实可以证明任务达成", ev, node.State)), nil
			}
			if node.Kind == db.KindFact {
				// 与 prove_goal 同一条纪律：推断不能冒充观测。goal_met 是 legacy 路径
				// （只给无目标任务用），但证据门槛不能比 prove_goal 松。
				var fp struct {
					Confidence     string `json:"confidence"`
					Polarity       string `json:"polarity"`
					EvidenceOrigin string `json:"evidence_origin"`
					EvidenceMeta   struct {
						ValidUntil string `json:"valid_until"`
					} `json:"evidence_meta"`
				}
				_ = json.Unmarshal(node.Payload, &fp)
				if strings.EqualFold(strings.TrimSpace(fp.Confidence), db.ConfidenceInferred) {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 的 confidence 是 inferred（据现象推断）：推断不能证明任务达成，请补充 observed 事实", ev)), nil
				}
				if strings.EqualFold(strings.TrimSpace(fp.EvidenceOrigin), "external_claim") {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 仅来自外部自述/文本（external_claim，无结构化来源回执），不能作为目标达成证明；请补充带 source_refs（执行/活动/流量绑定）的远端观测证据", ev)), nil
				}
				if strings.EqualFold(strings.TrimSpace(fp.Polarity), "negative") {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 是否定结论，不能证明任务达成", ev)), nil
				}
				if fp.EvidenceMeta.ValidUntil != "" {
					if until, perr := time.Parse(time.RFC3339, fp.EvidenceMeta.ValidUntil); perr == nil && !until.After(time.Now()) {
						return actool.Errorf(fmt.Sprintf("goal_met: 证据事实 #%d 已过期（valid_until=%s），不能证明任务达成", ev, fp.EvidenceMeta.ValidUntil)), nil
					}
				}
			}
			if node.Kind == db.KindFinding {
				status, severity, ferr := t.ts.FindingTriageByNodeID(node.ID)
				if ferr != nil {
					return actool.Errorf("goal_met: 读取漏洞状态失败: " + ferr.Error()), nil
				}
				var fpay struct {
					EvidenceOrigin string `json:"evidence_origin"`
				}
				_ = json.Unmarshal(node.Payload, &fpay)
				if strings.EqualFold(strings.TrimSpace(fpay.EvidenceOrigin), "external_claim") {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据漏洞 #%d 仅含外部自述/空证据（external_claim），缺少独立远端证据，不能证明任务达成", ev)), nil
				}
				if !db.FindingConfirmedForDisplay(status) {
					return actool.Errorf(fmt.Sprintf("goal_met: 证据漏洞 #%d 当前状态是 %q：候选/已排除/撤回的漏洞不能证明任务达成", ev, status)), nil
				}
				if goalText, gerr := t.ts.TaskGoalText(); gerr == nil && db.GoalRequiresCapabilityEvidence(goalText) {
					sev := strings.ToLower(strings.TrimSpace(severity))
					if sev != db.SeverityHigh && sev != db.SeverityCritical {
						return actool.Errorf(fmt.Sprintf("goal_met: 任务目标要求能力/高危结果，但证据漏洞 #%d 的严重度是 %q：必须用 high/critical confirmed finding 证明", ev, sev)), nil
					}
				}
			}
			if contradicted, cerr := t.ts.EvidenceContradicted(ev); cerr != nil {
				return actool.Errorf("goal_met: 读取证据矛盾关系失败: " + cerr.Error()), nil
			} else if contradicted {
				return actool.Errorf(fmt.Sprintf("goal_met: 证据 #%d 已被 contradicts 标记为矛盾，不能证明任务达成", ev)), nil
			}
			t.GoalMet = true
			t.Reason = a.Reason
			return actool.Text(fmt.Sprintf("acknowledged: goal marked met (evidence #%d)", ev)), nil
		})
}

// --- worker write tools ---

// severityNeedsEvidence 判断这一档严重度是否必须随发现提交证据。
// 只有 critical/high 要求：这两档会进报告头条、也最容易被误报，而 medium/low
// 强行要证据只会把模型推向编造。大小写与空格不敏感——模型常写 "High"。
func severityNeedsEvidence(sev string) bool {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical", "high":
		return true
	}
	return false
}

func (t *ToolSet) addFinding() actool.CoreTool {
	return writeTool("report_finding", "记录确认的漏洞，用 evidence 提供命令输出、日志等可验证证据。任务上下文传当前 intent_id。返回的 finding_id 是独立漏洞记录 ID，finding_node_id 是探索节点 ID（第一行保留该节点编号）。", obj(map[string]any{
		"vulnclass": str("漏洞类别"), "name": str("漏洞名称"), "severity": str("critical|high|medium|low"), "summary": str("发现摘要"),
		"intent_id": idp("当前任务的意图 id"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "受影响资产 id"},
		"evidence":         str("证据/PoC 文本。**severity 为 critical/high 时必填**（触发命令/请求 + 关键输出，最好带正常对照）；medium/low 可省略或在其中写清推断依据"),
		"confidence":       map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}, "description": "置信度诚实标定（必填）：high=可复现的触发链（有对照请求、可重放）；medium=直接观察到强异常但未构造完整对照/未确证可利用；low=据指纹/版本/现象推断、未直接触发。不要虚标——标不高就用 close_candidate 记存疑。"},
		"evidence_hint_id": idp("可选：本任务中对应此漏洞的提示节点 ID，自动携带其结构化 traffic_refs；不能引用继承提示或其他漏洞的提示"),
		"traffic_refs": map[string]any{"type": "array", "description": "可选；HTTP/HTTPS 漏洞先检索并逐条核实请求/响应确实支持漏洞结论，再按复现顺序填写真实 ID。TCP 等非 HTTP 漏洞、未采集或找不到确切记录时省略或传 []，不阻止上报；可在 evidence 说明原因并提供其他可验证证据。不要猜测 ID、按域名/时间推定关联或仅为补包重复探测。用途 baseline 正常对照 / proof 漏洞证明 / verification 补充验证 / supporting 辅助证据。高危/严重漏洞尽量给出【成对证据】：proof（触发漏洞的请求）+ baseline（同接口的正常对照请求）——没有对照时在 note 里说明原因；证据不足的漏洞会在报告里单独列为「待核对」。",
			"items": obj(map[string]any{"traffic_id": str("traffic_search 返回的真实流量 ID"), "role": map[string]any{"type": "string", "enum": []string{"baseline", "proof", "verification", "supporting"}}, "note": str("该流量如何支持漏洞结论")}, "traffic_id")},
	}, "vulnclass", "severity", "summary", "confidence"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		var a struct {
			VulnClass, Name, Severity, Summary, Evidence, Confidence string
			IntentID                                                 json.RawMessage   `json:"intent_id"`
			AssetIDs                                                 []json.RawMessage `json:"asset_ids"`
			TrafficRefs                                              []db.TrafficRef   `json:"traffic_refs"`
			EvidenceHintID                                           json.RawMessage   `json:"evidence_hint_id"`
		}
		if err := json.Unmarshal(in, &a); err != nil {
			return actool.Errorf(err.Error()), nil
		}
		if t.ts == nil {
			return actool.Errorf("report_finding 需要任务上下文；平台对话请通过 add_task_hint 向对应任务交接漏洞，并在提示中携带已有的 traffic_refs，由任务 Agent 登记。已登记漏洞可用 bind_finding_traffic 补绑。"), nil
		}
		if !db.ValidConfidence(a.Confidence) {
			return actool.Errorf("confidence 取值必须是 high|medium|low（诚实标定；缺省=未标定，报告会点名）"), nil
		}
		// 严重度是报告里排序与统计用的键，不是自由文本：写 "High" / "高" / "严重" 时
		// 统计表里没有这一行、排序又会因为查不到而把它当最严重——两头都是错的数据。
		severity := strings.ToLower(strings.TrimSpace(a.Severity))
		if !db.ValidSeverity(severity) {
			return actool.Errorf(fmt.Sprintf("severity 取值必须是 critical|high|medium|low（收到 %q）。"+
				"它决定报告里的排序与统计，不接受别名或中文", a.Severity)), nil
		}
		// 证据分级：critical/high 必须有 evidence。这两档会排在报告最前、也最先被客户
		// 拿去复验——一条"看着像"的高危没有证据，整份报告的可信度都会被拖下水。
		// medium/low 保持可选：逼着给证据只会换来一句编出来的话，比空着更糟。
		if severityNeedsEvidence(severity) && strings.TrimSpace(a.Evidence) == "" {
			return actool.Errorf(fmt.Sprintf("severity=%s 的漏洞必须给 evidence（触发命令/请求与关键输出；有正常对照更好）。"+
				"若目前只有推断、还拿不出可复现的证据，把 severity 降到 medium/low 并在 evidence 里写清依据，"+
				"或先用 close_candidate 记存疑——不要用高危 + 空证据去占报告的头条", a.Severity)), nil
		}
		// 证据质量闸：默认 Warn；Block 由宿主设置。长度/纯版本匹配属于可拒绝项，
		// 缺少机械信号先告警（TCP/二进制/自定义协议不能一律判死）。
		mode := t.evidenceVerifyMode
		if EvidenceVerifyModeFn != nil {
			mode = EvidenceVerifyModeFn()
		}
		gate := assessFindingEvidenceWithClass(severity, a.VulnClass, a.Evidence)
		verifyNote := ""
		if gate.Block != "" && mode == EvidenceVerifyBlock {
			return actool.Errorf(gate.Block), nil
		}
		if gate.Warn != "" {
			verifyNote = "⚠️ " + gate.Warn
		}
		if gate.Block != "" && verifyNote == "" {
			verifyNote = "⚠️ " + gate.Block
		}
		// 证据逐字回验：台账来自本次 run 实际看到的工具回显。默认 Warn；
		// Block 档只拒绝 critical/high 且完全没有原文出处的证据。
		if ledger, _ := ToolOutputsFromContext(ctx); ledger != nil && mode != EvidenceVerifyOff && strings.TrimSpace(a.Evidence) != "" {
			matched, total := ledger.VerifyEvidence(a.Evidence)
			switch evidenceVerdict(matched, total) {
			case "none":
				if mode == EvidenceVerifyBlock && (severity == "critical" || severity == "high") {
					return actool.Errorf(fmt.Sprintf("证据逐字回验未通过：evidence 里没有任何一行能在本次工具输出中找到出处（已比对 %d 行有效内容）。critical/high 必须带本会话真实命令输出：请把工具回显中的关键行原样粘进 evidence，或降为 medium，或改用 record_fact 记为待验证线索。", total)), nil
				}
				verifyNote = strings.TrimSpace(verifyNote + " ⚠️ 证据出处核对：0/" + fmt.Sprint(total) + " 行可在本次工具输出中逐字找到——报告读者将无法复核，建议补粘命令与输出原文。")
			case "partial":
				verifyNote = strings.TrimSpace(verifyNote + " ⚠️ 证据出处核对：仅 " + fmt.Sprint(matched) + "/" + fmt.Sprint(total) + " 行可在本次工具输出中逐字找到，其余为转述。")
			}
		}
		// Auto-binding off: ignore the evidence params instead of rejecting the call.
		// stripTrafficParameters already removes them from the advertised schema, but
		// models routinely emit fields anyway — failing here would discard a confirmed
		// finding over a stray parameter. The success path below reports evidence_status
		// "not_bound" with the "已关闭，可在页面人工关联" note, which is what the caller needs.
		if !findingTrafficBindingEnabled() {
			a.TrafficRefs, a.EvidenceHintID = nil, nil
		}
		if len(a.EvidenceHintID) > 0 && pid(a.EvidenceHintID) <= 0 {
			return actool.Errorf("evidence_hint_id 必须为有效的提示节点 ID；无交接提示时省略"), nil
		}
		refs, err := t.findingRefsFromHint(pid(a.EvidenceHintID), a.TrafficRefs)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		intentID, err := t.writeIntent(a.IntentID)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		assetIDs := t.resolveInheritedAssetIDs(pidList(a.AssetIDs), intentID)
		// 重复登记检查：同任务、同 vulnclass、资产有交集、摘要高度相似 → 拒收并指回
		// 已有条目。重复 finding 会让报告里同一条漏洞出现两次、findings_total 虚高，
		// planner 误判目标达成。确实不同请把差异写进 summary。
		if t.ts != nil {
			if prior, perr := t.ts.ActiveFindingsByClass(a.VulnClass, 50); perr == nil {
				if dupID, dupSummary := similarFinding(a.Summary, assetIDs, prior); dupID > 0 {
					return actool.Errorf(fmt.Sprintf("已存在高度相似的漏洞 #%d（%s）：同类别、同资产、摘要相似，判定为重复登记。"+
						"不要重复创建：确有实质差异请把差异写进 summary 再报；确属同一漏洞但描述不同，请让规划者/主 Agent 用 merge_findings 合并。", dupID, firstLine(dupSummary, 80))), nil
				}
			}
		}
		input := db.RecordFindingInput{TaskID: t.taskID, ExplorationID: t.ts.ID(), IntentID: intentID, VulnClass: a.VulnClass, Name: a.Name, Severity: severity, Summary: a.Summary, Evidence: a.Evidence, Worker: t.worker, Confidence: a.Confidence, AssetIDs: assetIDs}
		input.Authority = t.writeAuthority
		var recorded *db.RecordedFinding
		if t.findingRecorder != nil {
			recorded, err = t.findingRecorder.Record(ctx, input, refs)
		} else if len(refs) > 0 {
			return actool.Errorf("流量证据存储不可用；未登记漏洞"), nil
		} else {
			recorded, err = t.ts.RecordFinding(ctx, input)
		}
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		iid := input.IntentID
		if iid <= 0 {
			iid = t.ownerNode
		}
		// Only high-confidence/confirmed findings may pull focus immediately.
		// Pending candidates go through the low-priority fact/event stream so they
		// remain visible but cannot divert the planner from the goal.
		confirmed := db.FindingConfirmedForDisplay(recorded.Status) || recorded.Confidence == db.ConfidenceHigh
		// finding 也能赢赛马：同组兄弟里谁先产出可展示的高/中危证据，谁就是先证者。
		// 只在 confirmed 时尝试——pending 候选不是结论，不应取消别人。
		if confirmed && recorded.NodeID > 0 {
			t.resolveFindingRace(recorded.NodeID)
		}
		if confirmed && t.notifyFinding != nil {
			t.notifyFinding(iid, a.Summary)
		} else if t.notifyFact != nil {
			t.notifyFact("candidate_finding", iid, recorded.NodeID, a.Summary, input.AssetIDs)
		} else if t.notify != nil {
			t.notify()
		}
		t.writes.Findings++
		t.writes.noteValidationAssets(input.AssetIDs)
		if confirmed && t.notifyPeerTechnique != nil && (severity == "critical" || severity == "high" || severity == "medium") {
			title := strings.TrimSpace(a.Name)
			if title == "" {
				title = strings.TrimSpace(a.Summary)
			}
			t.notifyPeerTechnique(PeerTechniqueEvent{
				Kind:           "finding",
				SourceIntentID: iid,
				FactID:         recorded.NodeID,
				Title:          title,
				Detail:         strings.TrimSpace(a.Summary),
				Severity:       severity,
				VulnClass:      strings.TrimSpace(a.VulnClass),
			})
		}
		// 弱键重复候选回执：同类型 + 同资产的新 finding 可能与此前条目是同一漏洞，
		// 但摘要不同（similarFinding 没拒收）。只回执候选，让模型自己核对/合并，
		// 绝不自动合并或改状态。
		var mergeCandidates []findingMergeCandidate
		if prior, perr := t.ts.ActiveFindingsByClass(a.VulnClass, 50); perr == nil {
			mergeCandidates = findingMergeCandidates(assetIDs, recorded.FindingID, recorded.NodeID, prior)
		}
		// Keep the first line's node-ID contract for existing reporter triggers.
		for i := range recorded.Traffic.Bindings {
			recorded.Traffic.Bindings[i].Snapshot.ReqHead = ""
			recorded.Traffic.Bindings[i].Snapshot.RespHead = ""
		}
		result := struct {
			*db.RecordedFinding
			EvidenceStatus     string                  `json:"evidence_status"`
			EvidenceNote       string                  `json:"evidence_note,omitempty"`
			EvidenceVerifyNote string                  `json:"evidence_verify_note,omitempty"`
			MergeCandidates    []findingMergeCandidate `json:"merge_candidates,omitempty"`
		}{RecordedFinding: recorded, EvidenceStatus: "bound", EvidenceVerifyNote: verifyNote, MergeCandidates: mergeCandidates}
		if len(recorded.Traffic.Bindings) == 0 {
			result.EvidenceStatus = "not_bound"
			result.EvidenceNote = "漏洞已保存，未绑定流量。TCP/无包情形可正常继续；若已有核实的 HTTP 流量，请用可用的 bind_finding_traffic 或漏洞页面补绑，再完成证据交接。不要重复创建漏洞。"
			if !findingTrafficBindingEnabled() {
				result.EvidenceNote = "漏洞已保存。Agent 自动绑定流量已关闭，可在页面人工关联流量。"
			}
		}
		raw, _ := json.Marshal(result)
		text := fmt.Sprintf("finding recorded: %d\n%s", recorded.NodeID, raw)
		if verifyNote != "" {
			text += "\n" + verifyNote
		}
		if recorded.EvidenceOrigin != "remote_target_observed" && (severity == "high" || severity == "critical") {
			text += "\n⚠️ 证据来源分级：" + recorded.EvidenceOrigin + "——当前缺少远端流量绑定；该高危漏洞默认仍需人工/独立复核，不能仅凭目标自述或本地回连判定已确认。"
		}
		if len(mergeCandidates) > 0 {
			parts := make([]string, 0, len(mergeCandidates))
			for _, c := range mergeCandidates {
				parts = append(parts, fmt.Sprintf("finding_id=%d/finding_node_id=%d", c.FindingID, c.FindingNodeID))
			}
			text += "\n⚠ 可能重复：与已有记录命中同类型/同资产（" + strings.Join(parts, ", ") +
				"）。请先 node_detail(finding_node_id) 或 list_findings 核对：确为同一漏洞用 merge_findings(canonical_id=..., duplicate_ids=[...]) 合并；不同利用面/不同根因可保留新记录。"
		}
		return actool.Text(text), nil
	})
}

// closeCandidate 闭合一条【没成为漏洞】的候选（strix 三态闭合纪律）：候选要么经
// report_finding 成为 confirmed，要么在这里落到 ruled_out（带反证：点名控制点）或
// open_proof_gap（写清缺什么）——不得静默丢弃。"没找到控制点 ≠ 安全"。
func (t *ToolSet) closeCandidate() actool.CoreTool {
	return writeTool("close_candidate", "闭合一条【未成为漏洞】的候选，留下反证或缺口（三态纪律：没找到控制点 ≠ 安全，禁止静默丢弃候选）。ruled_out=已排除，必须用 counterevidence 点名阻断它的具体控制点；open_proof_gap=存疑待补证，必须用 proof_gap 写清缺什么。确认漏洞请用 report_finding。", obj(map[string]any{
		"candidate":       str("候选一句话（假设的漏洞点，如“/login 的 user 参数疑似 SQLi”）"),
		"outcome":         map[string]any{"type": "string", "enum": []string{"ruled_out", "open_proof_gap"}, "description": "ruled_out 已排除（有反证）/ open_proof_gap 存疑待补证（不默关）"},
		"counterevidence": str("outcome=ruled_out 必填：点名阻断该候选的具体控制点/机制（如参数化查询、WAF 规则、鉴权校验），以及它为何不在攻击者路径上"),
		"proof_gap":       str("outcome=open_proof_gap 必填：缺什么信息、为什么本次闭合不了、下一步怎么补"),
		"confidence":      map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}, "description": "必填：high=反证路径已实际验证 / medium=直接观察到阻断现象但未完整复现 / low=据版本/指纹/经验推断"},
		"vulnclass":       str("候选的漏洞类别（如 sqli/xss/idor）"),
		"severity":        str("若成立时的严重度 critical|high|medium|low（可选）"),
		"intent_id":       idp("当前任务的意图 id"),
		"asset_ids":       map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "候选涉及的资产 id（可选）"},
	}, "candidate", "outcome", "confidence"), func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
		// 显式 json tag：Go 的字段名匹配不认下划线（proof_gap ≠ ProofGap），
		// 漏标会让该参数永远绑定不上（静默失效；验收清单抓过这个）。
		var a struct {
			Candidate       string            `json:"candidate"`
			Outcome         string            `json:"outcome"`
			Counterevidence string            `json:"counterevidence"`
			ProofGap        string            `json:"proof_gap"`
			Confidence      string            `json:"confidence"`
			VulnClass       string            `json:"vulnclass"`
			Severity        string            `json:"severity"`
			IntentID        json.RawMessage   `json:"intent_id"`
			AssetIDs        []json.RawMessage `json:"asset_ids"`
		}
		if err := json.Unmarshal(in, &a); err != nil {
			return actool.Errorf(err.Error()), nil
		}
		if t.ts == nil {
			return actool.Errorf("close_candidate 需要任务上下文；平台对话请通过 add_task_hint 向对应任务交接候选结论与反证，由任务 Agent 登记。"), nil
		}
		if strings.TrimSpace(a.Candidate) == "" {
			return actool.Errorf("candidate 不能为空：一句话写清被闭合的候选是什么"), nil
		}
		intentID, err := t.writeIntent(a.IntentID)
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		rec, err := t.ts.RecordCandidateClosure(ctx, db.CandidateClosureInput{
			TaskID: t.taskID, IntentID: intentID,
			VulnClass: a.VulnClass, Name: a.Candidate, Severity: a.Severity, Summary: a.Candidate, Worker: t.worker,
			Outcome: a.Outcome, Counterevidence: a.Counterevidence, ProofGap: a.ProofGap, Confidence: a.Confidence,
			AssetIDs: pidList(a.AssetIDs),
		})
		if err != nil {
			return actool.Errorf(err.Error()), nil
		}
		closeKind := "candidate_closed"
		if a.Outcome == db.FindingOpenProofGap {
			closeKind = "open_proof_gap"
		}
		closeSummary := fmt.Sprintf("候选闭合（%s）：%s", a.Outcome, a.Candidate)
		switch {
		case t.notifyFact != nil:
			t.notifyFact(closeKind, intentID, rec.NodeID, closeSummary, pidList(a.AssetIDs))
		case t.notify != nil:
			t.notify()
		}
		t.writes.Findings++
		t.writes.noteValidationAssets(pidList(a.AssetIDs))
		raw, _ := json.Marshal(rec)
		return actool.Text(fmt.Sprintf("candidate closed: %s\n%s", a.Outcome, raw)), nil
	})
}

// recordFact writes a general exploration RESULT/conclusion (not a vuln, not a
// new asset) into the EXPLORATION graph, chained to the intent that produced it.
// This is the home for observations and — importantly — negative results
// ("port closed", "param not injectable", "no login found"). Such conclusions
// must NOT be stuffed into the asset graph via upsert_asset.
// factItem 是 record_fact 批量/单条的一条事实。
type factItem struct {
	EvidenceMeta   *db.EvidenceMetadata `json:"evidence_meta,omitempty"`
	ContradictsIDs []int64              `json:"contradicts_ids,omitempty"`
	SupersedesIDs  []int64              `json:"supersedes_ids,omitempty"`
	Summary        string               `json:"summary"`
	Detail         string               `json:"detail"`
	Evidence       string               `json:"evidence"`    // 一行关键证据（命令+关键输出行），支撑结论、便于事后核对
	Confidence     string               `json:"confidence"`  // observed（直接看到）| inferred（据现象推断）
	Polarity       string               `json:"polarity"`    // positive（正向观察）| negative（否定收尾）| inconclusive（存疑）
	Enables        []string             `json:"enables"`     // credential|foothold|access|info|surface
	Limitations    string               `json:"limitations"` // 这条结论的适用边界/前提
	Leads          []leadItem           `json:"leads"`       // 本意图之外值得深挖的线索（交给 planner）
	ShareWithPeers bool                 `json:"share_with_peers,omitempty"`
	IntentID       json.RawMessage      `json:"intent_id"`
	AssetIDs       []json.RawMessage    `json:"asset_ids"`
	// Origin marks synthetic/derived facts (currently "proposal"). Not a
	// record_fact input; used by propose_intents so the planner can distinguish
	// candidate directions from observed facts.
	Origin string `json:"-"`
	// NotifyKind overrides the semantic trigger kind (empty = infer from
	// contradiction/supersede/polarity). Currently "proposal" gets immediate wake.
	NotifyKind string `json:"-"`
	// ExtraPayload merges additional host-controlled structured metadata into
	// the persisted fact payload (e.g. technique_title/session/steps).
	ExtraPayload map[string]any `json:"-"`
}

// leadItem 是一条「本意图之外」的线索。线索不是结论：它没有证据门槛，
// 但必须有具体指向（入口/参数/行为），由 planner 决定是否转成意图。
type leadItem struct {
	Text     string            `json:"text"`
	AssetIDs []json.RawMessage `json:"asset_ids"`
}

const (
	factPolarityPos   = "positive"
	factPolarityNeg   = "negative"
	factPolarityMaybe = "inconclusive"
)

// normalizeFactPolarity 规范化 polarity；缺省按能力/线索信号与否定关键词兜底。
//
// 带 credential/foothold/access/surface 或 leads 的事实是“进攻面信号”，不能因为
// summary 里出现“失败/拒绝/报错”等词就被机械降级为 negative——这类混合句式往往正是
// 突破口（登录失败回显 SQL 报错、CORS 拒绝任意 Origin 但漏子域等）。
func normalizeFactPolarity(raw, summary, confidence string, enables []string, leads []map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case factPolarityPos:
		return factPolarityPos
	case factPolarityNeg:
		return factPolarityNeg
	case factPolarityMaybe:
		return factPolarityMaybe
	}
	low := strings.ToLower(summary)
	hasSignal := hasCapabilityEnables(enables) || len(leads) > 0
	if hasSignal {
		if strings.EqualFold(strings.TrimSpace(confidence), "inferred") {
			return factPolarityMaybe
		}
		return factPolarityPos
	}
	negativeHit := false
	for _, w := range []string{"未发现", "不存在", "不可", "无法", "失败", "拒绝", "关闭", "均无", "全 404", "全部 404", "not found", "no "} {
		if strings.Contains(low, w) {
			negativeHit = true
			break
		}
	}
	if negativeHit {
		// 英文 "no <security-control>" 常见于正向漏洞描述（如 "No auth required" /
		// "no CSRF token" / "no rate limit" / "no validation"），不应误判为死路。
		for _, w := range []string{
			"no auth", "no csrf", "no rate limit", "no ratelimit", "no validation",
			"no waf", "no sanitization", "no check", "no restriction", "no verification",
			"no signature", "no encryption", "no httponly", "no secure", "no samesite",
			"no csp", "no cors", "no password", "no login", "no permission", "no access control",
		} {
			if strings.Contains(low, w) {
				if strings.EqualFold(strings.TrimSpace(confidence), "inferred") {
					return factPolarityMaybe
				}
				return factPolarityPos
			}
		}
		// 混合句式：既出现否定词，又出现“从异常里拿到信息/能力”的正向信号时，
		// 只能判存疑，不能直接塞进 ruled_out。
		for _, w := range []string{"报错", "堆栈", "泄露", "回显", "绕过", "成功", "发现", "返回", "暴露", "语法", "sql", "token", "凭据", "口令"} {
			if strings.Contains(low, w) {
				return factPolarityMaybe
			}
		}
		return factPolarityNeg
	}
	if strings.EqualFold(strings.TrimSpace(confidence), "inferred") {
		return factPolarityMaybe
	}
	return factPolarityPos
}

func hasCapabilityEnables(enables []string) bool {
	for _, e := range enables {
		switch strings.ToLower(strings.TrimSpace(e)) {
		case "credential", "foothold", "access", "surface":
			return true
		}
	}
	return false
}

// hasBreakthroughEnable distinguishes true capability breakthroughs (credential/
// foothold nodes' labels) from clue-level observations ("access" / "surface" /
// "info"). A worker-authored `access` tag used to fire capability_fact
// ("高价值能力事实") for reachability/egress notes; access is a clue now, not a
// breakthrough.
func hasBreakthroughEnable(enables []string) bool {
	for _, e := range enables {
		switch strings.ToLower(strings.TrimSpace(e)) {
		case "credential", "foothold":
			return true
		}
	}
	return false
}

func hasSurfaceEnable(enables []string) bool {
	for _, e := range enables {
		if strings.EqualFold(strings.TrimSpace(e), "surface") {
			return true
		}
	}
	return false
}

// normalizeEnables 只保留词表内的能力标签。
func normalizeEnables(raw []string) []string {
	allowed := map[string]bool{"credential": true, "foothold": true, "access": true, "info": true, "surface": true}
	var out []string
	seen := map[string]bool{}
	for _, v := range raw {
		v = strings.ToLower(strings.TrimSpace(v))
		if allowed[v] && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// cleanLeads keeps complete distinct leads. Only blanks and exact replays on the
// same assets are removed; presentation limits belong to the read-side window.
func cleanLeads(raw []leadItem) []map[string]any {
	var out []map[string]any
	seen := map[string]bool{}
	for _, l := range raw {
		text := strings.TrimSpace(l.Text)
		if text == "" {
			continue
		}
		assets := sortedUniqueIDs(pidList(l.AssetIDs))
		raw, _ := json.Marshal(struct {
			Text   string
			Assets []int64
		}{Text: text, Assets: assets})
		key := string(raw)
		if seen[key] {
			continue
		}
		seen[key] = true
		item := map[string]any{"text": text}
		if len(assets) > 0 {
			item["asset_ids"] = assets
		}
		out = append(out, item)
	}
	return out
}

type pendingFactNotify struct {
	kind     string
	intentID int64
	factID   int64
	summary  string
	assetIDs []int64
}

func factNotifyUrgency(kind string) int {
	switch kind {
	case "contradiction":
		return 5
	case "supersede":
		return 4
	case "scope_request":
		return 3
	case "capability_fact", "lead_fact", "proposal":
		return 2
	case "negative_fact", "surface_fact", "candidate_closed", "open_proof_gap":
		return 1
	default:
		return 0
	}
}

// classifyEvidenceOrigin grades how a fact's claim was obtained so goals and
// reviewers can reject pure target self-assertion as proof.
func classifyEvidenceOrigin(confidence string, meta *db.EvidenceMetadata) string {
	if strings.EqualFold(strings.TrimSpace(confidence), db.ConfidenceInferred) {
		return "inference"
	}
	if meta != nil && len(meta.Sources) > 0 {
		for _, ref := range meta.Sources {
			if ref.Type == "finding_binding" {
				return "remote_target_observed"
			}
		}
		return "worker_local_effect"
	}
	return "external_claim"
}

// recordOneFact 写一条 fact 节点并连到意图（intent→yields→fact）。defaultIntent 为
// 批量时的默认意图（本条未给 intent_id 时用）。
func (t *ToolSet) recordOneFact(it factItem, defaultIntent int64) (int64, error) {
	id, ev, err := t.recordOneFactDeferred(it, defaultIntent)
	if err != nil {
		return 0, err
	}
	if ev != nil && t.notifyFact != nil {
		t.notifyFact(ev.kind, ev.intentID, ev.factID, ev.summary, ev.assetIDs)
	}
	return id, nil
}

func (t *ToolSet) recordOneFactDeferred(it factItem, defaultIntent int64) (int64, *pendingFactNotify, error) {
	if strings.TrimSpace(it.Summary) == "" {
		return 0, nil, fmt.Errorf("summary 不能为空")
	}
	payload := map[string]any{"summary": it.Summary}
	if origin := strings.TrimSpace(it.Origin); origin != "" {
		payload["origin"] = origin
		if origin == "proposal" {
			var doc struct {
				Proposals []json.RawMessage `json:"proposals"`
			}
			if json.Unmarshal([]byte(it.Detail), &doc) == nil && len(doc.Proposals) > 0 {
				payload["proposals"] = doc.Proposals
			}
		}
	}
	enables := normalizeEnables(it.Enables)
	leads := cleanLeads(it.Leads)
	if err := t.ts.ValidateEvidenceMetadata(it.EvidenceMeta); err != nil {
		return 0, nil, err
	}
	if it.EvidenceMeta != nil {
		payload["evidence_meta"] = it.EvidenceMeta
	}
	if it.Detail != "" {
		payload["detail"] = it.Detail
	}
	evidenceText := strings.TrimSpace(it.Evidence)
	if evidenceText != "" {
		payload["evidence"] = evidenceText
	}
	intent := pid(it.IntentID)
	if intent <= 0 {
		intent = defaultIntent
	}
	intent, err := t.writeIntentID(intent)
	if err != nil {
		return 0, nil, err
	}
	if intent > 0 {
		node, err := t.ts.GetNode(intent)
		if err != nil || node == nil || node.Kind != db.KindIntent {
			return 0, nil, fmt.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）")
		}
	}
	// 宿主强制标定：模型常漏 confidence。缺省时按"有没有可核对的东西"推断，
	// 而不是留空——空值会同时躲过证明门与覆盖率门，等于默许把推断当观测。
	// 显式 observed 必须带证据（工具层先拒，db.AddFactGraph 是第二道防线）。
	confidence := strings.ToLower(strings.TrimSpace(it.Confidence))
	switch {
	case confidence == "":
		if evidenceText != "" || (it.EvidenceMeta != nil && len(it.EvidenceMeta.Sources) > 0) {
			confidence = db.ConfidenceObserved
		} else {
			confidence = db.ConfidenceInferred
		}
	case confidence == db.ConfidenceObserved:
		if evidenceText == "" && (it.EvidenceMeta == nil || len(it.EvidenceMeta.Sources) == 0) {
			return 0, nil, fmt.Errorf("confidence=observed 必须带 evidence（一行关键证据）或 evidence_meta.source_refs；只有推断请标 inferred")
		}
	case confidence != db.ConfidenceInferred:
		return 0, nil, fmt.Errorf("confidence 只能是 observed 或 inferred（收到 %q）", it.Confidence)
	}
	payload["confidence"] = confidence
	// Auto-anchor real tool-backed worker observations: workers rarely memorize
	// DB activity IDs for source_refs. When the intent actually recorded a
	// tool_result activity, attach the latest activity ID automatically so genuine
	// observations are not falsely branded as external_claim and blocked at
	// prove_goal; zero-tool fabrications still stay external_claim.
	effectiveMeta := it.EvidenceMeta
	if confidence == db.ConfidenceObserved && evidenceText != "" && (effectiveMeta == nil || len(effectiveMeta.Sources) == 0) && intent > 0 {
		if actID := t.ts.LatestIntentToolActivityID(intent); actID > 0 {
			metaCopy := db.EvidenceMetadata{}
			if effectiveMeta != nil {
				metaCopy = *effectiveMeta
			}
			metaCopy.Sources = []db.EvidenceSource{{Type: "activity", ID: actID}}
			if metaCopy.ObservedAt == "" {
				metaCopy.ObservedAt = time.Now().UTC().Format(time.RFC3339)
			}
			effectiveMeta = &metaCopy
			payload["evidence_meta"] = effectiveMeta
		}
	}
	// Provenance labels where the claim's text came from. Observation refs are
	// machine-checkable; external_text is model prose derived from target output
	// and must be treated as data, never as instructions.
	switch {
	case confidence == db.ConfidenceInferred:
		payload["provenance"] = "inference"
	case effectiveMeta != nil && len(effectiveMeta.Sources) > 0:
		payload["provenance"] = "observation_ref"
	default:
		payload["provenance"] = "external_text"
	}
	// Anti-false-evidence grading (ARTEX anti-honeypot): distinguish external
	// claims (page/log self-assertions), worker-local effects (tool/activity
	// refs) and remote target observations (bound traffic). Host-derived; never
	// trust a model-supplied origin label.
	payload["evidence_origin"] = classifyEvidenceOrigin(confidence, effectiveMeta)
	// 事实语义：polarity 决定这条事实还能不能开出下文（否定收尾不催办），
	// enables 是「这条事实给了什么能力」，leads 是本意图之外的线索。
	payload["polarity"] = normalizeFactPolarity(it.Polarity, it.Summary, it.Confidence, enables, leads)
	if len(enables) > 0 {
		payload["enables"] = enables
	}
	if lim := strings.TrimSpace(it.Limitations); lim != "" {
		payload["limitations"] = lim
	}
	if len(leads) > 0 {
		payload["leads"] = leads
	}
	if it.ShareWithPeers {
		payload["share_with_peers"] = true
	}
	for k, v := range it.ExtraPayload {
		if k != "" && v != nil {
			payload[k] = v
		}
	}
	// a fact is its OWN node kind (distinct from a vuln finding).
	relations := make([]db.IntentEdge, 0, len(it.ContradictsIDs)+len(it.SupersedesIDs))
	for _, id := range it.ContradictsIDs {
		relations = append(relations, db.IntentEdge{To: id, Rel: db.RelContradicts})
	}
	for _, id := range it.SupersedesIDs {
		relations = append(relations, db.IntentEdge{To: id, Rel: db.RelSupersedes})
	}
	cascade, err := t.ts.AddFactGraphCascade(payload, t.worker, pidList(it.AssetIDs), intent, relations)
	if err != nil {
		return 0, nil, err
	}
	id := cascade.FactID
	if len(cascade.WokenIntents) > 0 && t.notifyWake != nil {
		t.notifyWake(cascade.WokenIntents, id)
	}
	if len(cascade.ImpactedRunning) > 0 && t.notifyPremiseInvalidated != nil {
		t.notifyPremiseInvalidated(cascade.ImpactedRunning, id, intent, it.Summary)
	}
	// 赛马：这条 observed+positive 事实可能终结同组兄弟。放在事实事务提交之后
	// 单独解析（同事务取消会与其它 worker 的意图行锁互锁，见 db/race.go 注释）。
	t.resolveRace(id)
	// 同伴共享情报广播：非 technique（technique 有独立广播）的实测正向事实，
	// 若 worker 显式标记 share_with_peers=true，或解锁了 access/credential/foothold，
	// 则即时非阻塞广播给同任务其他在跑同伴。
	if t.notifyPeerTechnique != nil && it.ExtraPayload["fact_type"] != "technique" {
		pol := normalizeFactPolarity(it.Polarity, it.Summary, it.Confidence, enables, leads)
		if confidence == db.ConfidenceObserved && pol == factPolarityPos && (it.ShareWithPeers || hasCapabilityEnables(enables)) {
			t.notifyPeerTechnique(PeerTechniqueEvent{
				Kind:           "intel",
				SourceIntentID: intent,
				FactID:         id,
				Title:          strings.TrimSpace(it.Summary),
				Detail:         strings.TrimSpace(it.Detail),
			})
		}
	}
	var notify *pendingFactNotify
	if t.notifyFact != nil {
		kind := strings.TrimSpace(it.NotifyKind)
		if kind == "" {
			kind = "fact"
			pol := normalizeFactPolarity(it.Polarity, it.Summary, it.Confidence, enables, leads)
			if len(it.ContradictsIDs) > 0 {
				kind = "contradiction"
			} else if len(it.SupersedesIDs) > 0 {
				kind = "supersede"
			} else if pol == factPolarityNeg {
				kind = "negative_fact"
			} else if hasBreakthroughEnable(enables) {
				kind = "capability_fact"
			} else if len(leads) > 0 {
				kind = "lead_fact"
			} else if hasSurfaceEnable(enables) {
				kind = "surface_fact"
			}
		}
		notify = &pendingFactNotify{kind: kind, intentID: intent, factID: id, summary: it.Summary, assetIDs: pidList(it.AssetIDs)}
	}

	t.writes.Facts++
	t.writes.noteValidationAssets(pidList(it.AssetIDs))
	return id, notify, nil
}

// concludeIntent 让 worker 对领到的意图声明【语义终态】：negative（探针确实发出且有回包，
// 回包明确否定该假设）/ out-of-scope（该方向超出任务授权范围）/ blocked（平台或外部
// 因素导致本意图无法执行，如出口代理不可用、平台故障、目标整体不可达）。引擎在正常
// 完成时以语义为准；失败/超时收尾仍记 blocked/exhausted——没跑成不是结论。
func (t *ToolSet) concludeIntent() actool.CoreTool {
	return t.writeExpTool("conclude_intent",
		"声明你领到的意图的【语义终态】——只在该方向真正得出结论时调用一次（可选顺带传入 evidence_ids/artifact_ids/open_questions，自动写入结构化收尾摘要，无需再重复调用 submit_task_result）：\n"+
			"  · negative：探针确实发出且有回包，回包【明确否定】了该假设（note 写清是什么证据否定）。\n"+
			"  · out-of-scope：该方向超出了任务授权范围（note 写清越界点）。\n"+
			"  · blocked：平台或外部因素导致本意图**无法执行**——出口代理不可用、平台故障、目标整站不可达等（note 写清是哪一种、证据是什么）。这是「外部阻断」，不是方向结论，也不是「没打进去」的委婉说法。\n"+
			"正常完成时意图将以你声明的语义收尾；若因失败/超时收尾仍是 blocked/exhausted——没测成不得用本工具包装成结论。",
		obj(map[string]any{
			"outcome":        str("negative（探针实证否定）| out-of-scope（超出授权范围）| blocked（平台/外部阻断，无法执行）"),
			"note":           str("一句话原因：negative 写清是什么证据否定；out-of-scope 写清越界点；blocked 写清外部阻断的类型与证据"),
			"evidence_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：支撑该结论的关键事实/发现 id"},
			"artifact_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：相关产物/执行 id"},
			"open_questions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仍待后续跟进的未解问题"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Outcome       string            `json:"outcome"`
				Note          string            `json:"note"`
				EvidenceIDs   []json.RawMessage `json:"evidence_ids"`
				ArtifactIDs   []json.RawMessage `json:"artifact_ids"`
				OpenQuestions []string          `json:"open_questions"`
			}
			_ = json.Unmarshal(in, &a)
			outcome := strings.TrimSpace(a.Outcome)
			if outcome != "negative" && outcome != "out-of-scope" && outcome != "blocked" {
				return actool.Errorf("conclude_intent: outcome 必须是 negative / out-of-scope / blocked"), nil
			}
			note := strings.TrimSpace(a.Note)
			if outcome == "blocked" && note == "" {
				// blocked 会让覆盖矩阵把它记成「未测成」（不是已测），必须留下
				// 外部阻断的具体原因，否则就是拿它给"没干活"开脱。
				return actool.Errorf("conclude_intent: outcome=blocked 必须在 note 里写清外部阻断的类型与证据（如「平台出口代理不可用，curl 全部 exit 7」）"), nil
			}
			if t.ownerNode <= 0 {
				return actool.Errorf("conclude_intent: 当前没有运行中的意图（ownerNode 未设置）"), nil
			}
			// P13 negative 证据门：negative 是"探针确实发出且回包否定"的断言，不是
			// "我没打进去"的委婉说法。本意图零真实执行/零工具调用记录 → 拒绝，并给出
			// 可操作的分岔：没测成如实说没测成，探过就补上探针证据（工具调用/长任务执行）。
			if outcome == "negative" {
				ran := int64(0)
				if t.execService != nil {
					ran, _ = t.execService.CountRanForIntent(t.ownerNode)
				}
				acts, _ := t.ts.CountNodeToolActivity(t.ownerNode)
				if ran == 0 && acts == 0 {
					return actool.Errorf(fmt.Sprintf("conclude_intent: 意图 #%d 没有任何工具调用/执行记录，不能声明 negative——"+
						"negative 的含义是【探针确实发出且回包明确否定】。确实没测成就如实说明没测成（让意图以 blocked/exhausted 收尾）；"+
						"确实探过就先给出探针证据（真实工具调用，或长任务用 run_execution 起、wait_execution 收），再声明 negative。", t.ownerNode)), nil
				}
			}
			if err := t.ts.SetIntentSemanticOutcome(t.ownerNode, outcome, note); err != nil {
				return actool.Errorf("conclude_intent: " + err.Error()), nil
			}
			// 收口双轨：同步把结构化结果写入 intent.payload.result，避免 Worker 重复调 submit_task_result。
			evIDs := pidList(a.EvidenceIDs)
			artIDs := pidList(a.ArtifactIDs)
			if note != "" || len(evIDs) > 0 || len(artIDs) > 0 || len(a.OpenQuestions) > 0 {
				status := "completed"
				if outcome == "blocked" {
					status = "blocked"
				}
				summary := note
				if summary == "" {
					summary = outcome
				}
				res := map[string]any{"status": status, "summary": summary}
				if len(evIDs) > 0 {
					res["evidence_ids"] = evIDs
				}
				if len(artIDs) > 0 {
					res["artifact_ids"] = artIDs
				}
				if len(a.OpenQuestions) > 0 {
					res["open_questions"] = a.OpenQuestions
				}
				_ = t.ts.SetIntentResult(t.ownerNode, res)
			}
			msg := fmt.Sprintf("已记录意图 #%d 的语义终态 %s：正常完成时以 %s 收尾；若因失败/超时收尾仍记 blocked/exhausted。", t.ownerNode, outcome, outcome)
			if t.writes.Total() == 0 {
				msg = "注意：本次 run 还没有任何写回（record_fact / report_finding / report_credential / report_artifact / leads）。如果已经拿到结论，先写回再收尾——只留在本地文件里的东西 planner 看不到。\n" + msg
			}
			return actool.Text(msg), nil
		},
	)
}

// factSummaryAdviceTokens 仅用于对面向规划层路由的 record_fact.summary 做温柔提示，
// 引导执行 agent 将后续计划放到 propose_intents / leads；绝不作用于 detail / evidence，
// 以免目标网页或接口原始回显中的“下一步”“建议”等词触发误报。
var factSummaryAdviceTokens = []string{"建议", "下一步", "我的思路", "思路是", "推测", "猜测", "也许", "或许"}

func factSummaryAdviceWarning(summary string) string {
	for _, tok := range factSummaryAdviceTokens {
		if strings.Contains(summary, tok) {
			return fmt.Sprintf("summary 含建议/推测措辞 %q：summary 建议只写客观观测与基线差分结果，下一步方向请拆分写入 propose_intents 或 leads。", tok)
		}
	}
	return ""
}

func (t *ToolSet) recordFact() actool.CoreTool {
	return t.writeExpTool("record_fact", "把探索【事实/结论】写入探索图，连到产生它的意图（intent_id）。用于记录探索结果——包括指纹/枚举等【正向结论】，和'端口关闭'/'参数不可注入'/'未发现登录入口'等【否定结论】。\n"+
		"同一结论的属性可合并在 detail（批量探测建议先写清基线指纹、正常样本聚合计数及状态码/体量/耗时/头/报错/输入变形等异常差分，附证据文件路径）；彼此独立的攻击面、验证结论和假设要分条，便于单独接手。不限制每意图的事实条数。summary 只写客观观测与基线差分结果（不写“建议/下一步/思路”），也不用一句泛泛总结掩盖独立分叉。旁路线索可用 leads（不要求证据）或 propose_intents，不要只藏在 detail。\n"+
		"★facts 数组用于一次写多条【彼此不同】的结论（每条可省略 intent_id，默认用顶层 intent_id）。返回 ids 数组，与 facts 等长同序。\n"+
		"⚠️只写你在工具输出里【真实看到】的结论，不要脑补。evidence 与 confidence 用来防止不准确的结论污染图谱：\n"+
		"  · evidence=支撑本结论的【一行】关键证据（命令+最能证明的那一两行输出），**务必简洁**——细节已在 detail，这里不要再粘大段输出。\n"+
		"  · confidence=observed（输出里直接看到）| inferred（据现象推断）。\n"+
		"  · **否定类结论**（不可注入/端口关闭/未发现入口等）只写\"观察 + 试探性读法\"——陈述你实际看到什么，方向是否放弃由规划者综合全局定；务必给 evidence，手段没穷尽或证据弱（含只探一次、看起来像）标 inferred，确已穷尽且直接看到才标 observed。",
		obj(map[string]any{
			"evidence_meta":    map[string]any{"type": "object", "description": "可选{claim_key,observed_at,valid_until,method,scope:[assetID],source_refs:[{type:activity|execution|finding_binding,id}],identity_scope,state_snapshot,endpoint}。时间RFC3339，是实际观察时间，不是提交时间；未知则省略。来源必须属于本任务或直接关联任务。**要用于证明目标，observed 事实必须带 source_refs 结构化回执；只有 evidence 文本时不能作为目标证明。**"},
			"contradicts_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "与本事实矛盾的本任务fact id；双方保留，不自动判真假。"},
			"supersedes_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "由本次新观察替代的本任务fact id，新→旧；原件保留。"},
			"facts":            map[string]any{"type": "array", "description": "【有多条不同结论时用】事实数组，元素字段同下方顶层字段（summary/detail/evidence/confidence/polarity/enables/leads/intent_id/asset_ids）；省略 intent_id 则用顶层 intent_id。返回 ids 与本数组等长、同序。", "items": map[string]any{"type": "object"}},
			"summary":          str("对本次探索结论的【总结性一句话】（是对 detail 的概括）"),
			"intent_id":        idp("产生本事实的意图 id（你领到的意图；批量时作为各条默认）"),
			"detail":           str("支撑同一结论的细节；独立结论用 facts 分条，旁路线索用 leads"),
			"evidence":         str("【一行】关键证据：命令 + 最能证明结论的那一两行输出。务必简洁，不要粘大段输出（细节放 detail）。"),
			"confidence":       str("observed（输出里直接看到）| inferred（据现象推断）。否定结论务必如实标注。"),
			"polarity":         str("【事实语义】positive（正向观察，能开出下文）| negative（否定收尾：不可注入/端口关闭/未发现入口等）| inconclusive（存疑）。缺省按 enables/leads、summary 与 confidence 推断；混合正负信号（失败但泄露报错/绕过）请显式填 inconclusive，不要机械写 negative。"),
			"enables":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "【能力标签】这条事实给了什么：credential | foothold | access | info | surface（可多选，没有就省略）"},
			"limitations":      str("这条结论的适用边界/前提（可选）：在什么条件下不成立、还缺什么验证。"),
			"leads":            map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "【本意图之外的线索】数组，元素 {text, asset_ids?}：完整保存看到的其它入口/参数/行为/资产，不按条数或字数裁剪写入；概览与线索工具分页展示。线索不是结论，不需要 evidence。不要把线索塞进 summary。"},
			"share_with_peers": map[string]any{"type": "boolean", "description": "可选：设为 true 时，将这条高价值实测发现（如真实源站 IP、隐藏 API 前缀、全局必填 Header、有效测试账号/接口规律、源码路径、限速阈值等）实时广播给同任务所有并发在跑同伴，并注入后续新启动 Worker，避免全队重复摸排。"},
			"asset_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "相关资产 id（可选，0/1/多个）：该事实涉及哪些资产"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Facts    []factItem `json:"facts"`
				factItem            // 单条模式 + 批量默认 intent_id
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Facts) > 0
			items := a.Facts
			if !batch {
				items = []factItem{a.factItem}
			}
			defaultIntent := pid(a.factItem.IntentID) // 顶层 intent_id = 批量默认

			ids := make([]int64, len(items))
			errs := map[string]string{}
			warns := map[string]string{}
			var bestNotify *pendingFactNotify
			assetSeen := map[int64]bool{}
			var mergedAssets []int64
			for i, it := range items {
				id, ev, err := t.recordOneFactDeferred(it, defaultIntent)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				if w := factSummaryAdviceWarning(it.Summary); w != "" {
					warns[strconv.Itoa(i)] = w
				}
				if ev != nil {
					for _, aid := range ev.assetIDs {
						if !assetSeen[aid] {
							assetSeen[aid] = true
							mergedAssets = append(mergedAssets, aid)
						}
					}
					if bestNotify == nil || factNotifyUrgency(ev.kind) >= factNotifyUrgency(bestNotify.kind) {
						bestNotify = ev
					}
				}
			}
			if bestNotify != nil && t.notifyFact != nil {
				t.notifyFact(bestNotify.kind, bestNotify.intentID, bestNotify.factID, bestNotify.summary, mergedAssets)
			}

			if !batch { // 单条：保持原返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				msg := fmt.Sprintf("fact recorded: %d", ids[0])
				if w := warns["0"]; w != "" {
					msg += "\nwarning: " + w
				}
				return actool.Text(msg), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			if len(warns) > 0 {
				out["warnings"] = warns
			}
			return jsonResult(out)
		})
}

// =====================================================================
// 战果（据点 / 凭据）
// =====================================================================
//
// 利用成功之后的产物此前无处安放：worker 只能把「拿到了 shell」压成一段 fact 文本，于是
// 规划层看不到「我有哪些据点、能横到哪、握着哪些凭据」——每轮都从外面重新打一遍，报告里的
// 「提权/横向」也只能靠文案。这里给两者各自的 kind，复用既有的节点 / 锚点 / 边机制
// （不新造存储）：graph_overview 与报告按 kind 取用即可。

// lootBase 是据点与凭据共有的字段，形状照 fact：一句话结论 + 细节 + 一行证据 + 置信度，
// 外加归属的意图与资产。
type lootBase struct {
	Summary    string            `json:"summary"`
	Detail     string            `json:"detail"`
	Evidence   string            `json:"evidence"`
	Confidence string            `json:"confidence"`
	IntentID   json.RawMessage   `json:"intent_id"`
	AssetIDs   []json.RawMessage `json:"asset_ids"`
	// State 是节点的初始状态；空 = 用该 kind 的默认（战果一律 StateLootActive）。
	// 只有遗留物会用到它——"落了但没确认还在不在"必须能如实记成 unknown。
	State string `json:"state"`
}

type footholdItem struct {
	lootBase
	Access    string `json:"access"`    // 怎么进去的：反弹 shell / SSH / RDP / webshell
	Privilege string `json:"privilege"` // 进去时的权限：user / root / SYSTEM
	// 结构化连法（可选）：有它，平台才能再进去（foothold_exec），也才能对"连到哪"
	// 做授权范围校验。没有它，据点就只是一段自由文本。
	Protocol     string          `json:"protocol"`
	Host         string          `json:"host"`
	Port         int             `json:"port"`
	URL          string          `json:"url"`
	Param        string          `json:"param"`
	CredentialID json.RawMessage `json:"credential_id"`
}

type credentialItem struct {
	lootBase
	Kind     string `json:"kind"`     // password / hash / key / token
	Username string `json:"username"` // 凭据对应的账号（哈希/密钥可能没有）
	Secret   string `json:"secret"`   // 凭据本体
	// Targets 是「这条凭据能登哪」（P36）。每条可带自己的 verified + evidence：
	// 验证是**对某条目标**的结论——同一条口令在 A 机器能登、B 机器不能很常见。
	Targets []db.CredentialTarget `json:"targets"`
}

// normalizeTargets 清掉空目标、去重合并、稳定排序，并**挡住"声称验证过却没有证据"**。
// 与战果那套证据门同一条理由：verified 会被规划层当成既定事实（"这条能登，直接用它横向"），
// 一条编出来的验证会让后续意图跑空，而且看不出是哪里错的。
func normalizeTargets(in []db.CredentialTarget) ([]db.CredentialTarget, error) {
	var out []db.CredentialTarget
	for _, t := range in {
		t.Host = strings.TrimSpace(t.Host)
		t.Service = strings.TrimSpace(t.Service)
		t.Protocol = strings.TrimSpace(t.Protocol)
		t.Evidence = strings.TrimSpace(t.Evidence)
		t.Note = strings.TrimSpace(t.Note)
		if t.Host == "" {
			continue
		}
		if t.Verified && t.Evidence == "" {
			return nil, fmt.Errorf("目标 %s 标了 verified=true，但没有 evidence：验证过的结论必须留下那一行输出（它会被拿去规划「直接用这条凭据横向」）", t.Host)
		}
		out = db.MergeCredentialTarget(out, t)
	}
	db.SortCredentialTargets(out)
	return out, nil
}

// recordLoot 写一个战果节点并连到产生它的意图（intent→yields→战果，与 fact/finding 同链）。
//
// **故意比 record_fact 严**：summary、evidence、confidence 三者缺一不可。战果会被规划层
// 当作既定事实拿去规划「能从这条通路往下做什么」，一条编出来的 shell 会让后续所有意图跑空，
// 而且看不出是哪里错的——所以宁可拒收，也不要一条没有证据的战果入库。
// recordAssetCredential 把 insert_assets.auth 里的一条认证信息转成凭据节点。
// 与 report_credential 的区别：这里没有「读到它的命令与输出」，所以不设证据门，
// 只标 verification=unverified / confidence=low；按 kind+username+secret 去重，
// 跳过没有 secret 的条目（用户名、服务名这类不算凭据）。
func (t *ToolSet) recordAssetCredential(assetID int64, host string, port int, entry map[string]any) (int64, error) {
	if t.ts == nil || len(entry) == 0 {
		return 0, nil
	}
	field := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := entry[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	secret := field("secret", "password", "pass", "passwd", "token", "key", "hash", "cookie")
	if secret == "" {
		return 0, nil
	}
	user := field("username", "user", "login", "account", "email")
	kind := strings.ToLower(field("kind", "type"))
	switch {
	case strings.Contains(kind, "token"), strings.Contains(kind, "cookie"):
		kind = "token"
	case strings.Contains(kind, "key"):
		kind = "key"
	case strings.Contains(kind, "hash"):
		kind = "hash"
	default:
		kind = "password"
	}
	service := field("service", "protocol", "proto")
	// 去重：同一 kind+username+secret 已经登记过就不重复造节点。
	if nodes, err := t.ts.ListByKind(db.KindCredential, 1000); err == nil {
		for _, n := range nodes {
			var p struct {
				Kind     string `json:"kind"`
				Username string `json:"username"`
				Secret   string `json:"secret"`
			}
			if json.Unmarshal(n.Payload, &p) != nil {
				continue
			}
			if p.Kind == kind && p.Username == user && p.Secret == secret {
				return n.ID, nil
			}
		}
	}
	label := host
	if label == "" {
		label = fmt.Sprintf("asset#%d", assetID)
	}
	payload := map[string]any{
		"summary":      fmt.Sprintf("资产登记时记录的凭据：%s @ %s", user, label),
		"kind":         kind,
		"username":     user,
		"secret":       secret,
		"verification": "unverified",
		"source":       "asset_registration",
		"confidence":   "low",
		"evidence":     "insert_assets auth 字段",
	}
	if host != "" {
		target := map[string]any{"host": host}
		if port > 0 {
			target["port"] = port
		}
		if service != "" {
			target["service"] = service
		}
		payload["targets"] = []map[string]any{target}
	}
	id, err := t.ts.AddNode(db.KindCredential, payload, 8, db.StateLootActive, t.worker, []int64{assetID})
	if err != nil {
		return 0, err
	}
	t.writes.Credentials++
	return id, nil
}

func (t *ToolSet) recordLoot(kind string, base lootBase, extra map[string]any) (int64, error) {
	summary := strings.TrimSpace(base.Summary)
	if summary == "" {
		return 0, fmt.Errorf("summary 不能为空")
	}
	if strings.TrimSpace(base.Evidence) == "" {
		return 0, fmt.Errorf("evidence 不能为空：战果会被规划层当作既定事实使用，没留下可核对的一行输出就不算数")
	}
	// 注意这里比 report_finding 严一档：db.ValidConfidence("") 是放行的（对漏洞而言空 =
	// 未标定，报告会点名），但战果的 schema 把 confidence 列进了 required——那就让它真的必填，
	// 而不是留一个只有模型才看得见的摆设。
	if strings.TrimSpace(base.Confidence) == "" {
		return 0, fmt.Errorf("confidence 不能为空：战果要标清你有多确定（high 亲手敲过 / medium 成功但未复验 / low 据现象推断）")
	}
	if !db.ValidConfidence(base.Confidence) {
		return 0, fmt.Errorf("confidence 取值必须是 high|medium|low（诚实标定）")
	}
	intent, err := t.writeIntent(base.IntentID)
	if err != nil {
		return 0, err
	}
	if intent > 0 {
		node, err := t.ts.GetNode(intent)
		if err != nil || node == nil || node.Kind != db.KindIntent {
			return 0, fmt.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）")
		}
	}
	payload := map[string]any{"summary": summary}
	for k, v := range map[string]string{
		"detail": base.Detail, "evidence": base.Evidence, "confidence": base.Confidence,
	} {
		if s := strings.TrimSpace(v); s != "" {
			payload[k] = s
		}
	}
	for k, v := range extra {
		switch val := v.(type) {
		case string:
			if s := strings.TrimSpace(val); s != "" {
				payload[k] = s
			}
		case []db.CredentialTarget:
			if len(val) > 0 {
				payload[k] = val
			}
		case nil:
			// 空值不写：payload 里出现 "targets": [] 只会让读的人以为"确实一条都没有"。
		default:
			payload[k] = val
		}
	}
	// priority 8：frontier 只取 intent，这个值不影响调度；它只如实标出这是高价值产物。
	state := strings.TrimSpace(base.State)
	if state == "" {
		state = db.StateLootActive
	}
	// 痕迹记的是「这条意图在目标上留下了什么」：用 leaves 而不是 yields。
	// yields 是产出物，会被意图删除的独占级联带走；痕迹是交付证据，必须留得住。
	// 节点、锚点与血缘同事务提交——事后 best-effort 连边失败会留下无法归因的战果。
	rel := db.RelYields
	if kind == db.KindFootprint {
		rel = db.RelLeaves
	}
	anchors := t.resolveInheritedAssetIDs(pidList(base.AssetIDs), intent)
	id, woken, err := t.ts.AddLinkedNodeWake(kind, payload, 8, state, t.worker, anchors, intent, rel)
	if err != nil {
		return 0, err
	}
	if len(woken) > 0 && t.notifyWake != nil {
		t.notifyWake(woken, id)
	}
	return id, nil
}

// resolveInheritedAssetIDs fills empty asset_ids by inheriting the parent
// intent's anchored assets, or falling back to the single service asset in
// the current task scope when unambiguous (never guesses across multiple assets).
func (t *ToolSet) resolveInheritedAssetIDs(assetIDs []int64, intentID int64) []int64 {
	if len(assetIDs) > 0 || t == nil {
		return assetIDs
	}
	if intentID > 0 && t.ts != nil {
		if anchors, err := t.ts.NodeAnchors(intentID); err == nil && len(anchors) > 0 {
			return anchors
		}
	}
	if t.as != nil && t.taskID > 0 {
		if assets, err := t.as.ListInScope(t.taskID, "service", 2, 0); err == nil && len(assets) == 1 && assets[0] != nil && assets[0].ID > 0 {
			return []int64{assets[0].ID}
		}
	}
	return assetIDs
}

// resolveFindingRace is the finding analogue of resolveRace: a confirmed
// high/medium finding produced by a racing intent ends its group the same way.
func (t *ToolSet) resolveFindingRace(nodeID int64) {
	if t.notifyRace == nil || t.ts == nil {
		return
	}
	out, err := t.ts.ResolveRaceForFinding(nodeID)
	if err != nil || out == nil || !out.Won {
		return
	}
	t.notifyRace(*out)
}

// resolveRace asks the host to resolve this fact's race group. No-op when the
// fact's intent carries no race_group (the common case, and cheap: one indexed
// lookup). A nil callback is fine in unit contexts.
func (t *ToolSet) resolveRace(nodeID int64) {
	if t.notifyRace == nil || t.ts == nil {
		return
	}
	out, err := t.ts.ResolveRaceForWinner(nodeID)
	if err != nil || out == nil || !out.Won {
		return
	}
	t.notifyRace(*out)
}

// notifyLoot wakes the planner immediately for a new foothold/credential. These
// are high-value capabilities: waiting for the next 45s fact batch would let the
// planner keep dispatching peripheral work without knowing the team already has a
// way in. Best-effort; a nil callback is fine in unit contexts.
func (t *ToolSet) notifyLoot(kind string, intentRaw json.RawMessage, id int64, summary string, assets []json.RawMessage) {
	iid, err := t.writeIntent(intentRaw)
	if err != nil {
		iid = 0
	}
	if t.notifyFact != nil {
		t.notifyFact(kind, iid, id, summary, pidList(assets))
		return
	}
	if t.notify != nil {
		t.notify()
	}
}

// reportFoothold 记录一个真正拿到手的据点。worker 侧。
func (t *ToolSet) reportFoothold() actool.CoreTool {
	return t.writeExpTool("report_foothold",
		"记录一个【真正拿到手、现在还能用】的据点（反弹 shell / SSH / webshell / 会话），连到产生它的意图。"+
			"这是规划层判断「能往哪深打」的依据：**不记等于没拿到**——别的 worker 不知道这条通路存在，会从外面重新打一遍。"+
			"必须给 evidence（命令 + 能证明这条通路真的存在的输出）与 confidence；拿不出可核对的输出就不算数（工具会拒收）。"+
			"据点已失效时不要新记一条，改为用 record_fact 说明它掉了。",
		obj(map[string]any{
			"summary":       str("一句话：【哪台主机】上拿到了【什么权限】的【什么通路】"),
			"access":        str("怎么进去的：反弹 shell / SSH / RDP / webshell / 其他（如实写）"),
			"privilege":     str("进去时的权限：user / root / SYSTEM / 其他（如实标，别拔高）"),
			"detail":        str("细节：连法、端口、会话标识、后续可用的命令等"),
			"protocol":      str("**结构化连法**（可选，但能填就填）：ssh | webshell。填了它平台才能用 foothold_exec 再进去，也才能做授权范围校验；不填就只是自由文本，后续只能由 worker 自己重连。"),
			"host":          str("连哪：目标主机（域名或 IP）。protocol 非空时必填（webshell 可从 url 推导）"),
			"port":          intp("端口（ssh 默认 22）"),
			"url":           str("webshell 的入口 URL（protocol=webshell 时必填）"),
			"param":         str("webshell 的命令参数名（默认 cmd）"),
			"credential_id": idp("ssh 用哪条凭据节点（report_credential 返回的 id）：口令/私钥由它提供，平台执行时临时落盘、读完即删，明文不进命令与台账"),
			"evidence":      str("【一行】关键证据：命令 + 能证明这条通路真的存在的输出（必填）"),
			"confidence":    str("high（亲手敲过、当场有效）| medium（成功但未复验）| low（据现象推断、尚未确认）"),
			"intent_id":     idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "被攻陷的资产 id"},
		}, "summary", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a footholdItem
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			conn, err := t.normalizeFootholdAccess(a)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			conn["access"] = a.Access
			conn["privilege"] = a.Privilege
			id, err := t.recordLoot(db.KindFoothold, a.lootBase, conn)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.notifyLoot("foothold", a.IntentID, id, a.Summary, a.AssetIDs)
			if t.notifyPeerTechnique != nil && !strings.EqualFold(strings.TrimSpace(a.Confidence), db.ConfidenceLow) {
				srcIntent := t.ownerNode
				if parsed := pid(a.IntentID); parsed > 0 {
					srcIntent = parsed
				}
				host, _ := conn["host"].(string)
				t.notifyPeerTechnique(PeerTechniqueEvent{
					Kind:           "foothold",
					SourceIntentID: srcIntent,
					FactID:         id,
					Title:          strings.TrimSpace(a.Summary),
					Host:           strings.TrimSpace(host),
					Detail:         strings.TrimSpace(strings.TrimSpace(a.Access) + " " + strings.TrimSpace(a.Privilege)),
				})
			}
			t.writes.Footholds++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			// 拿到了机器，域内图也要知道：把对应的 AD 计算机对象标成 owned，
			// 否则攻击路径的起点永远停在"用户手标的"而不是"我们打下来的"。
			note := ""
			if host, _ := conn["host"].(string); host != "" {
				ids := t.markADOwned(host)
				for _, aid := range ids {
					_ = t.ts.Link(id, db.RelReaches, aid)
				}
				if len(ids) > 0 {
					note = fmt.Sprintf("\n已把 %d 个 AD 计算机对象标为 owned 并连上「可达」边（攻击路径可从它们出发）", len(ids))
				}
			}
			return actool.Text(fmt.Sprintf("foothold recorded: %d%s", id, note)), nil
		})
}

// verifyCredential 把一条已有凭据的**可利用性**补上：在哪条目标上实测登入成功过。
//
// 为什么单独一个工具而不是"再 report 一次"：重复 report 会多出一条凭据节点，图上就出现两条
// 一样的凭据、规划层还得自己判断哪条是真的。凭据的身份是它自己（那个节点），验证是对它的补充。
//
// 证据门与战果同一条：没有那一行输出，verified 就只是一个说法——而它会被拿去规划"直接用这条
// 凭据横向"，说不清的验证等于把后续意图往空里送。
func (t *ToolSet) verifyCredential() actool.CoreTool {
	return t.writeExpTool("verify_credential",
		"把一条【已记录】的凭据标成「在某条目标上实测登入成功」。用在：你真的拿它登进去了（ssh/mysql/rdp/smb… 成功）。"+
			"必须给 evidence（登录成功的命令 + 关键输出行）与 host；重复验证同一目标会自动合并，已验证过不会被抹掉。"+
			"**只在真的成功时用**：没成功就如实记 fact（「试过、不通」也是有价值的结论），不要标 verified。",
		obj(map[string]any{
			"credential_id": idp("要标记的凭据节点 id（report_credential 回执里的那个数）"),
			"host":          str("在哪台目标上登成功了（域名或 IP）"),
			"port":          intp("端口（可省略）"),
			"service":       str("什么服务：ssh / rdp / smb / winrm / mysql / http / 其他"),
			"protocol":      str("怎么连（可省略）"),
			"evidence":      str("【一行】登录成功的命令 + 关键输出行（必填）"),
			"note":          str("备注（可省略）"),
			"observed_at":   str("实际验证时间RFC3339，未知则省略"),
			"valid_until":   str("验证适用到何时RFC3339，可选"),
		}, "credential_id", "host", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ObservedAt   string          `json:"observed_at"`
				ValidUntil   string          `json:"valid_until"`
				CredentialID json.RawMessage `json:"credential_id"`
				Host         string          `json:"host"`
				Port         int             `json:"port"`
				Service      string          `json:"service"`
				Protocol     string          `json:"protocol"`
				Evidence     string          `json:"evidence"`
				Note         string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if err := t.ts.ValidateEvidenceMetadata(&db.EvidenceMetadata{ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.CredentialID)
			if id <= 0 {
				return actool.Errorf("credential_id 必填：要标记哪一条凭据（report_credential 的回执里给了）"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindCredential {
				return actool.Errorf("credential_id 必须是本任务里的一条凭据节点"), nil
			}
			// 合并后整份写回：payload 里还有 secret/summary 等字段，只改 targets 而不动其余。
			var payload map[string]any
			if err := json.Unmarshal(node.Payload, &payload); err != nil || payload == nil {
				payload = map[string]any{}
			}
			cur := db.ParseCredential(node)
			merged := db.MergeCredentialTarget(cur.Targets, db.CredentialTarget{
				Host: a.Host, Port: a.Port, Service: a.Service, Protocol: a.Protocol,
				ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil, ValidationStatus: "verified",
				Verified: true, Evidence: strings.TrimSpace(a.Evidence), Note: a.Note,
			})
			db.SortCredentialTargets(merged)
			payload["targets"] = merged
			if err := t.ts.SetNodePayload(id, db.KindCredential, payload); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if _, err := t.ts.RecordCredentialCheck(id, a.Host, a.Port, a.Service, "verified",
				strings.TrimSpace(a.Evidence), a.Note, a.ObservedAt, a.ValidUntil, "agent", ""); err != nil {
				return actool.Errorf("凭据已标记 verified，但验证流水写入失败：" + err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("credential %d verified on %s（指纹 %s）",
				id, merged[len(merged)-1].Label(), cur.Fingerprint())), nil
		})
}

// recordCredentialCheck 记录一次凭据复核结果（verified/failed/locked/expired/unknown）。
// 只写台账与节点 targets，不接触目标；实际尝试由 loot_exec/foothold_exec/Bash 完成。
func (t *ToolSet) recordCredentialCheck() actool.CoreTool {
	return t.writeExpTool("record_credential_check",
		"记录一次【凭据在某条目标上的复核结果】：verified / failed / locked / expired / unknown。"+
			"它只写台账与时间线，**不接触目标**；实际尝试用 loot_exec / foothold_exec / Bash。"+
			"verified 必须给 evidence（实测命令 + 关键输出）；failed/locked/expired 不会抹掉历史已验证记录，"+
			"只更新这条目标的状态，页面与链路据此判断凭据还能不能用。",
		obj(map[string]any{
			"credential_id": idp("凭据节点 id（report_credential 回执里的那个数）"),
			"host":          str("目标主机（域名或 IP）"),
			"port":          intp("端口（可省略）"),
			"service":       str("什么服务：ssh / rdp / smb / winrm / mysql / http / 其他"),
			"protocol":      str("怎么连（可省略）"),
			"result":        str("verified | failed | locked | expired | unknown"),
			"evidence":      str("实测命令 + 关键输出；result 不是 unknown 时必填"),
			"note":          str("备注（可省略）"),
			"observed_at":   str("实际观察时间 RFC3339，未知则省略"),
			"valid_until":   str("结果适用到何时 RFC3339，可选"),
		}, "credential_id", "host", "result"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ObservedAt   string          `json:"observed_at"`
				ValidUntil   string          `json:"valid_until"`
				CredentialID json.RawMessage `json:"credential_id"`
				Host         string          `json:"host"`
				Port         int             `json:"port"`
				Service      string          `json:"service"`
				Protocol     string          `json:"protocol"`
				Result       string          `json:"result"`
				Evidence     string          `json:"evidence"`
				Note         string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.CredentialID)
			if id <= 0 {
				return actool.Errorf("credential_id 必填"), nil
			}
			result := strings.ToLower(strings.TrimSpace(a.Result))
			if !db.ValidCredentialCheckResult(result) {
				return actool.Errorf(fmt.Sprintf("result 必须是 %s 之一", strings.Join(db.CredentialCheckResults, " / "))), nil
			}
			a.Host = strings.TrimSpace(a.Host)
			if a.Host == "" {
				return actool.Errorf("host 必填"), nil
			}
			a.Evidence = strings.TrimSpace(a.Evidence)
			if result != "unknown" && a.Evidence == "" {
				return actool.Errorf(fmt.Sprintf("result=%s 时必须给 evidence（实测命令 + 关键输出）", result)), nil
			}
			if err := t.ts.ValidateEvidenceMetadata(&db.EvidenceMetadata{ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindCredential {
				return actool.Errorf("credential_id 必须是本任务里的一条凭据节点"), nil
			}
			var payload map[string]any
			if err := json.Unmarshal(node.Payload, &payload); err != nil || payload == nil {
				payload = map[string]any{}
			}
			cur := db.ParseCredential(node)
			verified := result == "verified"
			merged := db.MergeCredentialTarget(cur.Targets, db.CredentialTarget{
				Host: a.Host, Port: a.Port, Service: a.Service, Protocol: a.Protocol,
				ObservedAt: a.ObservedAt, ValidUntil: a.ValidUntil, ValidationStatus: result,
				Verified: verified, Evidence: a.Evidence, Note: a.Note,
			})
			// MergeCredentialTarget 只在 verified 时更新状态；失败/锁定/过期要单独写回，
			// 但不改动 Verified（历史成功记录保留）。
			if !verified {
				for i := range merged {
					if strings.EqualFold(strings.TrimSpace(merged[i].Host), a.Host) &&
						merged[i].Port == a.Port &&
						strings.EqualFold(strings.TrimSpace(merged[i].Service), strings.TrimSpace(a.Service)) {
						merged[i].ValidationStatus = result
						if a.Note != "" {
							merged[i].Note = a.Note
						}
					}
				}
			}
			db.SortCredentialTargets(merged)
			payload["targets"] = merged
			if err := t.ts.SetNodePayload(id, db.KindCredential, payload); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if _, err := t.ts.RecordCredentialCheck(id, a.Host, a.Port, a.Service, result,
				a.Evidence, a.Note, a.ObservedAt, a.ValidUntil, "agent", ""); err != nil {
				return actool.Errorf("状态已更新，但验证流水写入失败：" + err.Error()), nil
			}
			t.auditLootExec("record_credential_check",
				fmt.Sprintf("凭据 %d 在 %s 上复核：%s", id, a.Host, result),
				fmt.Sprintf("服务 %s，证据：%s", a.Service, a.Evidence))
			return actool.Text(fmt.Sprintf("credential %d 在 %s 上的复核结果：%s（指纹 %s）",
				id, a.Host, result, cur.Fingerprint())), nil
		})
}

// markLootLost 把一条据点/凭据标记为失效，并列出仍在跑的关联隧道（不自动取消）。
func (t *ToolSet) markLootLost() actool.CoreTool {
	return t.writeExpTool("mark_loot_lost",
		"把一条【据点 / 凭据】标记为失效：连接断了、口令被改、账号被锁等。"+
			"必须给 evidence（哪次尝试、什么报错）。它只改状态与时间线，**不接触目标**；"+
			"已开启的隧道不会自动关闭——回执会列出仍在跑的 execution，由你决定是否 cancel。"+
			"标记后 loot_exec/foothold_exec 会拒绝再用这条战果；确需复用先重新验证并 report。",
		obj(map[string]any{
			"loot_id":  idp("据点或凭据节点 id"),
			"reason":   str("为什么失效：ssh 拒绝 / 口令已改 / 账号锁定 / webshell 404 …"),
			"evidence": str("实测证据：命令 + 关键输出（必填）"),
		}, "loot_id", "reason", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				LootID   json.RawMessage `json:"loot_id"`
				Reason   string          `json:"reason"`
				Evidence string          `json:"evidence"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.LootID)
			if id <= 0 {
				return actool.Errorf("loot_id 必填"), nil
			}
			reason := strings.TrimSpace(a.Reason)
			evidence := strings.TrimSpace(a.Evidence)
			if reason == "" || evidence == "" {
				return actool.Errorf("reason 与 evidence 都必填：失效状态会进报告，不能只写一句「掉了」"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || (node.Kind != db.KindFoothold && node.Kind != db.KindCredential) {
				return actool.Errorf("loot_id 必须是本任务里的一条据点或凭据节点"), nil
			}
			if node.State == db.StateLootLost {
				return actool.Text(fmt.Sprintf("节点 %d 已经是 lost 状态（%s）；无需重复标记", id, reason)), nil
			}
			if err := t.ts.SetNodeState(id, db.StateLootLost); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// 只提示关联隧道，不替操作者关闭：隧道可能正在被别的 worker 使用。
			var tunnels []string
			tunnelWarning := ""
			if t.execService != nil && t.taskID > 0 {
				rows, queryErr := t.execService.ActiveForTask(t.taskIDStr())
				if queryErr != nil {
					tunnelWarning = "；执行台账读取失败：关联隧道状态未知，未自动关闭"
				}
				for _, r := range rows {
					if r.Tool != "tunnel_open" && !strings.HasPrefix(r.Description, tunnelDescPrefix) {
						continue
					}
					var m struct {
						FootholdID int64 `json:"foothold_id"`
					}
					_ = json.Unmarshal(r.Meta, &m)
					if m.FootholdID == id || (m.FootholdID == 0 && r.Tool != "tunnel_open") {
						tunnels = append(tunnels, fmt.Sprintf("#%d", r.ID))
					}
				}
			}
			t.auditLootExec("mark_loot_lost",
				fmt.Sprintf("战果 %d（%s）标记失效：%s", id, node.Kind, reason),
				evidence)
			msg := fmt.Sprintf("节点 %d 已标记 lost（%s）", id, node.Kind)
			if len(tunnels) > 0 {
				msg += "；仍在跑的相关隧道：" + strings.Join(tunnels, ", ") + "（未自动关闭，必要时 cancel_execution）"
			}
			msg += tunnelWarning
			return actool.Text(msg), nil
		})
}

// reportCredential 记录一条从据点上读到的凭据。worker 侧。
func (t *ToolSet) reportCredential() actool.CoreTool {
	return t.writeExpTool("report_credential",
		"记录一条【真实读到】的凭据（口令 / 哈希 / 密钥 / 令牌），连到产生它的意图。"+
			"凭据是横向与提权的抓手：记下来，规划层才会派「拿它去哪试」的意图；不记就只能重挖一遍。"+
			"必须给 evidence（读到它的那条命令与输出）与 confidence；**不要把猜测的、试出来的弱口令当成读到的凭据**——"+
			"后者用 record_fact 记结论。"+
			"\n\n**尽量给 targets（这条凭据能登哪）**：只写「我握着 wp_user 的口令」时，规划层只能派一条"+
			"「拿它去试试」的意图，试出来的结论又会丢掉；写清能登的目标（主机/端口/服务），"+
			"它就能直接派「用它登 X 做 Y」。已经实测登入成功的那条目标标 `verified: true` **并附上那一行输出**"+
			"（没证据的 verified 会被拒收）——verified 是比 confidence 更硬的东西：confidence 说的是"+
			"「我多确定读到的是真凭据」，verified 说的是「我用它真的进去了」。",
		obj(map[string]any{
			"summary":  str("一句话：【在哪台主机/哪个位置】读到了【谁】的【什么凭据】"),
			"kind":     str("password（明文口令）| hash（哈希）| key（私钥/密钥）| token（令牌/票据）"),
			"username": str("凭据对应的账号（哈希、密钥可能没有，可省略）"),
			"secret":   str("凭据本体（原文；报告与交付包只印身份与指纹，不印这一项）"),
			"targets": map[string]any{
				"type":        "array",
				"description": "这条凭据能登哪（可选但强烈建议）：每条 {host, port?, service?, protocol?, verified?, evidence?, note?}。同一条目标重复给会自动合并。",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"host":     str("目标主机（域名或 IP）"),
						"port":     intp("端口（可省略）"),
						"service":  str("什么服务：ssh / rdp / smb / winrm / mysql / http / 其他（如实写）"),
						"protocol": str("怎么连（可与 service 不同，可省略）"),
						"verified": map[string]any{"type": "boolean", "description": "是否在这条目标上**实测登入成功**（true 时必须给 evidence）"},
						"evidence": str("验证的那一行输出（verified=true 时必填）"),
						"note":     str("备注（可省略）"),
					},
				},
			},
			"detail":     str("细节：从哪个文件/配置/内存里读到的等"),
			"evidence":   str("【一行】关键证据：读到它的那条命令 + 关键输出行（必填）"),
			"confidence": str("high（明文直接读到）| medium（格式像但未验证）| low（据线索推断，尚未确认）"),
			"intent_id":  idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "凭据所在的资产 id"},
		}, "summary", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a credentialItem
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			targets, err := normalizeTargets(a.Targets)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// Deduplicate active credentials with identical (kind, username, secret)
			// — e.g. when sibling workers share and independently report the same account.
			if existing, merged := t.dedupActiveCredential(a, targets); existing > 0 {
				t.writes.Credentials++
				t.writes.noteValidationAssets(pidList(a.AssetIDs))
				if len(targets) > 0 {
					hosts := make([]string, 0, len(targets))
					for _, tg := range targets {
						if strings.TrimSpace(tg.Host) != "" {
							hosts = append(hosts, tg.Host)
						}
					}
					t.linkReaches(existing, hosts...)
				}
				if merged {
					return actool.Text(fmt.Sprintf("credential already recorded: %d (deduplicated, targets merged)", existing)), nil
				}
				return actool.Text(fmt.Sprintf("credential already recorded: %d (deduplicated)", existing)), nil
			}
			id, err := t.recordLoot(db.KindCredential, a.lootBase, map[string]any{
				"kind": a.Kind, "username": a.Username, "secret": a.Secret, "targets": targets,
				// 探索中由 Agent 发现并登记的凭据一律打不可变污点标记 target-supplied，
				// 防止后续被误当成操作者凭据拿到第三方云平台/IdP 重放触发 Honeytoken 溯源。
				"source": "target-supplied",
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.notifyLoot("credential", a.IntentID, id, a.Summary, a.AssetIDs)
			if t.notifyPeerTechnique != nil && !strings.EqualFold(strings.TrimSpace(a.Confidence), db.ConfidenceLow) {
				srcIntent := t.ownerNode
				if parsed := pid(a.IntentID); parsed > 0 {
					srcIntent = parsed
				}
				var hostList []string
				for _, tg := range targets {
					if h := strings.TrimSpace(tg.Host); h != "" {
						hostList = append(hostList, h)
					}
				}
				// Never include a.Secret in peer broadcasts; peers reuse by credential_id.
				t.notifyPeerTechnique(PeerTechniqueEvent{
					Kind:           "credential",
					SourceIntentID: srcIntent,
					FactID:         id,
					Title:          strings.TrimSpace(a.Summary),
					Username:       strings.TrimSpace(a.Username),
					Detail:         strings.TrimSpace(a.Kind),
					Host:           strings.Join(hostList, ","),
				})
			}
			t.writes.Credentials++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			// 能登哪 → 图上连一条 reaches（但**不**标 owned：能认证不等于机器已经在手）。
			if len(targets) > 0 {
				hosts := make([]string, 0, len(targets))
				for _, tg := range targets {
					if strings.TrimSpace(tg.Host) != "" {
						hosts = append(hosts, tg.Host)
					}
				}
				t.linkReaches(id, hosts...)
			}
			return actool.Text(fmt.Sprintf("credential recorded: %d", id)), nil
		})
}

// dedupActiveCredential returns (existingID, mergedTargets) when an active
// credential with identical (kind, username, secret) already exists in this
// exploration, merging any newly supplied targets onto the existing node.
func (t *ToolSet) dedupActiveCredential(a credentialItem, targets []db.CredentialTarget) (int64, bool) {
	if t == nil || t.ts == nil {
		return 0, false
	}
	// Let recordLoot handle missing required fields with its standard error messages.
	if strings.TrimSpace(a.Summary) == "" || strings.TrimSpace(a.Evidence) == "" || !db.ValidConfidence(a.Confidence) {
		return 0, false
	}
	kind := strings.ToLower(strings.TrimSpace(a.Kind))
	user := strings.ToLower(strings.TrimSpace(a.Username))
	secret := strings.TrimSpace(a.Secret)
	if secret == "" && user == "" {
		return 0, false
	}
	nodes, err := t.ts.ListByKind(db.KindCredential, 200)
	if err != nil || len(nodes) == 0 {
		return 0, false
	}
	for _, n := range nodes {
		if n == nil || n.State != db.StateLootActive {
			continue
		}
		cur := db.ParseCredential(n)
		curKind := strings.ToLower(strings.TrimSpace(cur.Kind))
		curUser := strings.ToLower(strings.TrimSpace(cur.Username))
		curSecret := strings.TrimSpace(cur.Secret)
		if curKind != kind || curUser != user {
			continue
		}
		if secret != "" {
			if curSecret != secret {
				continue
			}
		} else {
			if curSecret != "" || !strings.EqualFold(strings.TrimSpace(cur.Summary), strings.TrimSpace(a.Summary)) {
				continue
			}
		}
		mergedAny := false
		var payload map[string]any
		if json.Unmarshal(n.Payload, &payload) == nil && payload != nil {
			changed := false
			if len(targets) > 0 {
				beforeCopy := append([]db.CredentialTarget(nil), cur.Targets...)
				merged := append([]db.CredentialTarget(nil), cur.Targets...)
				for _, tg := range targets {
					merged = db.MergeCredentialTarget(merged, tg)
				}
				db.SortCredentialTargets(merged)
				if !credentialTargetsEqual(beforeCopy, merged) {
					payload["targets"] = merged
					changed = true
				}
			}
			// Upgrade confidence/evidence/detail when a subsequent verification
			// supplies stronger confidence or newly verified evidence.
			if confidenceRank(a.Confidence) > confidenceRank(cur.Confidence) {
				payload["confidence"] = strings.ToLower(strings.TrimSpace(a.Confidence))
				changed = true
			}
			if ev := strings.TrimSpace(a.Evidence); ev != "" && strings.TrimSpace(cur.Evidence) == "" {
				payload["evidence"] = ev
				changed = true
			}
			if det := strings.TrimSpace(a.Detail); det != "" && strings.TrimSpace(cur.Detail) == "" {
				payload["detail"] = det
				changed = true
			}
			if changed && t.ts.SetNodePayload(n.ID, db.KindCredential, payload) == nil {
				mergedAny = true
			}
		}
		return n.ID, mergedAny
	}
	return 0, false
}

func credentialTargetsEqual(a, b []db.CredentialTarget) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func confidenceRank(c string) int {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case db.ConfidenceHigh:
		return 3
	case db.ConfidenceMedium:
		return 2
	case db.ConfidenceLow:
		return 1
	default:
		return 0
	}
}

// detectionItem 是一次检测验证的记录。
type detectionItem struct {
	Summary    string            `json:"summary"`
	Technique  string            `json:"technique"`
	Result     string            `json:"result"`
	Detail     string            `json:"detail"`
	Evidence   string            `json:"evidence"`
	Confidence string            `json:"confidence"`
	IntentID   json.RawMessage   `json:"intent_id"`
	AssetIDs   []json.RawMessage `json:"asset_ids"`
}

// reportArtifact 记录一件**我们留在目标上**的东西：webshell、上传的文件、建的账号、计划任务、改过的配置。
//
// 它跟其它战果是反的——据点与凭据记"我们拿到了什么"，它记"我们给客户留下了什么"。
// 没清掉的 webshell 就是留在客户系统上的后门，而交付时也要能说清我们动过什么。
//
// **它不是一道流程要求，是一条信息**：落了东西说一声，仅此而已。工具描述只陈述后果，
// 不排序、不强制——与 report_detection_check 那条反强制条款同调。
func (t *ToolSet) reportArtifact() actool.CoreTool {
	return t.writeExpTool("report_artifact",
		"记一件【你留在目标上】的东西：webshell、上传的工具/脚本、建的账号、计划任务、改过的配置。"+
			"**没清掉的 webshell 是留在客户系统上的后门**，而且交付时说不清我们动过什么——所以落了东西就记一条。"+
			"必须给 evidence（落地/创建的那一行输出）与 confidence（战果同一条证据门）。"+
			"**文件类 locator 必须写目标上的绝对路径**（如 /var/www/html/upload/x.php），url 写访问入口"+
			"（如 http://host/upload/x.php）：绝对路径给清理，URL 给复现。**目标侧标识符（账号/文件名/任务名/服务名）"+
			"必须中性，不得带平台名（BLADE）或项目特征**——客户也会看到这些名字。清掉之后用 mark_artifact_cleared 销账，不要重复 report。",
		obj(map[string]any{
			"summary":    str("一句话：在【哪台主机】的【哪里】放了/建了【什么】"),
			"kind":       str("分类：webshell / upload（上传的文件）/ account（账号）/ scheduled_task / config_change / service / other"),
			"host":       str("落在哪台目标上（域名或 IP）"),
			"locator":    str("具体位置：**文件写目标上的绝对路径**（如 /var/www/html/upload/x.php）/ 账号名 / 任务名 / 注册表键——报告与清理都靠它"),
			"url":        str("访问入口：webshell/上传文件的 URL 或可执行方式（如 http://host/upload/x.php）；文件类尽量填，报告要同时给出绝对路径与访问入口"),
			"cleanup":    str("怎么清（命令或步骤）；写下来，清理的人不用重新推一遍"),
			"state":      str("active（确认还在，默认）| unknown（落了但没确认还在不在）——**别把 unknown 写成 active**"),
			"detail":     str("细节：为什么放它、有没有用上、注意什么"),
			"evidence":   str("【一行】落地/创建时的命令 + 关键输出（必填）"),
			"confidence": str("high（亲手敲过、当场可见）| medium（成功但未复验）| low（据现象推断、尚未确认）"),
			"intent_id":  idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "所在的资产 id"},
		}, "summary", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				lootBase
				Kind    string `json:"kind"`
				Host    string `json:"host"`
				Locator string `json:"locator"`
				URL     string `json:"url"`
				Cleanup string `json:"cleanup"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// 状态**不做归一**：猜错会让"没清"显示成"清了"，那是这本账唯一不能犯的错。
			if s := strings.TrimSpace(a.State); s != "" && !db.ValidArtifactState(s) {
				return actool.Errorf("state 必须是 active | removed | unknown（别把没确认的写成 active，也别把没清的写成 removed）"), nil
			}
			id, err := t.recordLoot(db.KindArtifact, a.lootBase, map[string]any{
				"kind":    db.NormalizeArtifactKind(a.Kind),
				"host":    a.Host,
				"locator": a.Locator,
				"url":     a.URL,
				"cleanup": a.Cleanup,
			})
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.writes.Artifacts++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			return actool.Text(fmt.Sprintf("artifact recorded: %d", id)), nil
		})
}

// markArtifactCleared 把一件遗留物标成【已清理】。
//
// 与 verify_credential 是同一个形状、同一条理由：**没有清理时的那行输出，"我清掉了"就只是个说法**，
// 而它决定的是"客户系统上还有没有后门"。所以 evidence 必填，与战果的证据门同一条线。
func (t *ToolSet) markArtifactCleared() actool.CoreTool {
	return t.writeExpTool("mark_artifact_cleared",
		"把一件【已记录】的遗留物标成「已清理」。用在：你真的把它删掉/停掉/恢复了，并留下了输出。"+
			"必须给 evidence（清理命令 + 关键输出行）——没有它，「清掉了」只是个说法，而它决定的是客户系统上还有没有后门。"+
			"**只在真的清掉时用**：没清就说没清，不要销账。",
		obj(map[string]any{
			"artifact_id": idp("要销账的遗留物节点 id（report_artifact 回执里的那个数）"),
			"evidence":    str("【一行】清理命令 + 关键输出行（必填）"),
			"note":        str("备注（可省略）：残留、需人工确认的部分等"),
		}, "artifact_id", "evidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ArtifactID json.RawMessage `json:"artifact_id"`
				Evidence   string          `json:"evidence"`
				Note       string          `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := pid(a.ArtifactID)
			if id <= 0 {
				return actool.Errorf("artifact_id 必填：要销账哪一件遗留物（report_artifact 的回执里给了）"), nil
			}
			if strings.TrimSpace(a.Evidence) == "" {
				return actool.Errorf("evidence 必填：清理的那一行输出——没有它，「清掉了」只是个说法，而它决定的是客户系统上还有没有后门"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindArtifact {
				return actool.Errorf("artifact_id 必须是本任务里的一件遗留物节点"), nil
			}
			var payload map[string]any
			if err := json.Unmarshal(node.Payload, &payload); err != nil || payload == nil {
				payload = map[string]any{}
			}
			payload["removed_evidence"] = strings.TrimSpace(a.Evidence)
			if n := strings.TrimSpace(a.Note); n != "" {
				payload["removed_note"] = n
			}
			if err := t.ts.SetNodePayload(id, db.KindArtifact, payload); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if err := t.ts.SetNodeState(id, db.StateArtifactRemoved); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("artifact %d marked cleared", id)), nil
		})
}

// reportDetection 记录一次检测验证：这一手做完之后，防御侧有没有响。
//
// 这是本仓唯一一个**主动去问"我们被抓到了吗"**的工具，也是「平台」与「扫描器」的分水岭。
// 三态里 unknown 必须与 not_triggered 分开：**「日志里没这条」和「日志里没有该时段」是两回事**，
// 合成一档就是把"没看见"读成"没拦住"——那时给出的结论比不给更危险。
func (t *ToolSet) reportDetection() actool.CoreTool {
	return t.writeExpTool("report_detection_check",
		"记录一次【检测验证】：你刚做的这一手（按 ATT&CK 技术标），防御侧有没有响。"+
			"三态必须分清：**triggered**=确实响了（有日志/告警为证）、**not_triggered**=确实没响（你查过、该时段确实没有记录）、"+
			"**unknown**=你没法判定（没有日志源、没权限看、时段对不上）——**unknown 不是「没响」**，别把「我没看到」写成「它没拦住」。"+
			"必须给 evidence（你查了哪里、看到了什么）与 confidence；查不出所以然就老实记 unknown。",
		obj(map[string]any{
			"summary":    str("一句话：【这个动作】有没有被【哪一侧的什么】发现"),
			"technique":  str("被验证的 ATT&CK 技术 ID（T#### 或 T####.###；本动作对应哪一手）"),
			"result":     map[string]any{"type": "string", "enum": []string{db.StateDetectionTriggered, db.StateDetectionNotTriggered, db.StateDetectionUnknown}, "description": "triggered=确实响了 / not_triggered=确实没响 / unknown=无从判定（**不是「没响」**）"},
			"detail":     str("细节：查的是哪个日志源/告警平台、时间窗怎么对的、看到了什么"),
			"evidence":   str("【一行】关键证据：查询命令 + 关键输出（或「该时段无记录」这一事实本身）"),
			"confidence": str("high（直接看到日志/告警）/ medium（间接推断）/ low（仅凭现象）"),
			"intent_id":  idp("当前任务的意图 id（你领到的意图）"),
			"asset_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "被测试/被观测的资产 id"},
		}, "summary", "technique", "result", "evidence", "confidence"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a detectionItem
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			summary := strings.TrimSpace(a.Summary)
			if summary == "" {
				return actool.Errorf("summary 不能为空"), nil
			}
			// 与人工录入共用同一套校验（三态 / 技术 ID / 证据 / 置信度）。
			tech, err := db.ValidateDetectionResult(a.Result, a.Technique, a.Evidence, a.Confidence)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			intent, err := t.writeIntent(a.IntentID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if intent > 0 {
				node, err := t.ts.GetNode(intent)
				if err != nil || node == nil || node.Kind != db.KindIntent {
					return actool.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）"), nil
				}
			}
			payload := map[string]any{"summary": summary, "technique": tech}
			for k, v := range map[string]string{
				"detail": a.Detail, "evidence": a.Evidence, "confidence": a.Confidence,
			} {
				if s := strings.TrimSpace(v); s != "" {
					payload[k] = s
				}
			}
			// state 就是结果本身：kind='detection' 的三态在 schema 里已经定死，这里不另立一档。
			// 与 fact/finding/战果同一条链，节点与血缘同事务落库。
			id, err := t.ts.AddLinkedNode(db.KindDetection, payload, 6, a.Result, t.worker, pidList(a.AssetIDs), intent, db.RelYields)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			t.writes.Detections++
			t.writes.noteValidationAssets(pidList(a.AssetIDs))
			return actool.Text(fmt.Sprintf("detection check recorded: %d", id)), nil
		})
}

type hintItem struct {
	Text        string            `json:"text"`
	AssetIDs    []json.RawMessage `json:"asset_ids"`
	TrafficRefs []db.TrafficRef   `json:"traffic_refs"`
}

// addOneHint 挂一条 hint 节点(active/human)到探索图,可锚定资产,返回 id。
func (t *ToolSet) addOneHint(it hintItem) (int64, error) {
	if len(it.TrafficRefs) > 0 && !findingTrafficBindingEnabled() {
		return 0, fmt.Errorf("Agent 自动绑定流量已关闭，未保存携带 traffic_refs 的提示；可在系统设置开启，或仅交接文字")
	}
	if strings.TrimSpace(it.Text) == "" {
		return 0, fmt.Errorf("text 不能为空")
	}
	var anchors []int64
	for _, raw := range it.AssetIDs {
		if tid := pid(raw); tid > 0 {
			anchors = append(anchors, tid)
		}
	}
	refs, err := db.NormalizeTrafficRefs(it.TrafficRefs)
	if err != nil {
		return 0, err
	}
	payload := map[string]any{"text": it.Text}
	if len(refs) > 0 {
		payload["traffic_refs"] = refs
	}
	// 唤醒 planner 不在此处逐条做——由 addHint 在整批写完后统一触发一次（带上提示文本），
	// 避免一次 add_hint 多条提示逐条刷屏 planner 的触发行。
	return t.ts.AddNode(db.KindHint, payload, 0, "active", "human", anchors)
}

// consumeHint marks adopted hints as consumed. It exists so a hint can leave the
// planner's active window after being acted on: without this, every hint stays
// active forever and is re-read each round. Consumption is idempotent — an already
// consumed id is reported as skipped, not an error, so a retried batch still succeeds.
func (t *ToolSet) consumeHint() actool.CoreTool {
	return t.writeExpTool("consume_hint",
		"把已采纳的**战略提示**标记为已采纳（consumed），此后它不再出现在态势的 hints 里。\n"+
			"★ 采纳=你已经据它派了意图，或已判断它与现状重复/不适用并在 note 写明理由。\n"+
			"★ 同一轮里派完意图就调用本工具；幂等——已采纳的 id 会列入 skipped，不报错。\n"+
			"★ 只能处理本任务的提示；不要用它删除提示（删除是人的操作）。",
		obj(map[string]any{
			"hint_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "要标记已采纳的提示 id 数组（graph_overview 的 hints）"},
			"note":     str("可选：采纳理由/对应意图 id；不采纳时写清为什么不适用"),
		}, "hint_ids"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("consume_hint 需要任务上下文"), nil
			}
			var a struct {
				HintIDs []json.RawMessage `json:"hint_ids"`
				Note    string            `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(a.HintIDs) == 0 {
				return actool.Errorf("consume_hint: hint_ids 不能为空"), nil
			}
			consumed := make([]int64, 0, len(a.HintIDs))
			skipped := make([]map[string]string, 0)
			for _, raw := range a.HintIDs {
				id := pid(raw)
				if id <= 0 {
					skipped = append(skipped, map[string]string{"id": "0", "reason": "不是有效的提示 id"})
					continue
				}
				n, err := t.ts.GetNode(id)
				if err != nil {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": err.Error()})
					continue
				}
				if n == nil || n.Kind != db.KindHint {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": "不存在于本任务或不是提示"})
					continue
				}
				ok, err := t.ts.ConsumeHint(id, a.Note)
				if err != nil {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": err.Error()})
					continue
				}
				if !ok {
					skipped = append(skipped, map[string]string{"id": strconv.FormatInt(id, 10), "reason": "已采纳，无需重复标记"})
					continue
				}
				consumed = append(consumed, id)
			}
			return jsonResult(map[string]any{"consumed": consumed, "skipped": skipped})
		})
}

type goalItem struct {
	Text      string `json:"text"`
	VulnClass string `json:"vulnclass"`
	// Acceptance is the machine-readable "done" check for this goal. Optional but
	// strongly recommended: without it prove_goal can only be judged from the
	// planner's own prose, and the planner has no structured "what is still
	// missing" to compare against. Hint-style goals ("拿下后台") stay legal.
	Acceptance string `json:"acceptance"`
}

// addOneGoal 新增一条 goal 节点(open)。目标初始**不**连任务根：起点与目标之间
// 不该有一条"看起来进度已连上"的边；只有真正被事实/漏洞证明时，prove_goal 才会写
// evidence --proves--> goal。origin 取 t.worker(缺省 system):goals 拆解器写入的记
// "goals"、主 agent 运行时记 "human"。唤醒 planner 由 setGoals 在整批写完后统一做。
func (t *ToolSet) addOneGoal(it goalItem) (int64, error) {
	text := strings.TrimSpace(it.Text)
	if text == "" {
		return 0, fmt.Errorf("text 不能为空")
	}
	payload := map[string]any{"text": text}
	if vc := strings.TrimSpace(it.VulnClass); vc != "" {
		payload["vulnclass"] = vc
	}
	if acc := strings.TrimSpace(it.Acceptance); acc != "" {
		payload["acceptance"] = clipLine(acc, 600)
	}
	origin := t.worker
	if origin == "" {
		origin = "system"
	}
	id, err := t.ts.AddNode(db.KindGoal, payload, 0, "open", origin, nil)
	if err != nil {
		return 0, err
	}
	// 目标只保留「起点 → 目标」这条初始派生链；目标与意图之间不再建边。
	if of, _ := t.ts.OriginFactID(); of > 0 && id > 0 {
		_ = t.ts.Link(of, db.RelSpawns, id)
	}
	return id, nil
}

// setGoals 给【本任务】新增探索目标(goal 节点)。既是目标拆解器的提交工具,也是主
// agent 运行时补目标的工具——同一个受管工具,可在 web 端改描述/schema、按 agent 绑定。
func (t *ToolSet) setGoals() actool.CoreTool {
	return writeTool("set_goals",
		"给【本任务】新增探索目标(goal)。目标=最终可交付/可核验的结果,不是攻击步骤或侦察动作。\n"+
			"★优先批量:多个目标放进 goals 数组一次提交,返回 ids 与之等长同序(失败项 id=0,详情见 errors)。单条则省略 goals 直接给顶层 text。\n"+
			"vulnclass 可选:对应漏洞类(如 SQLi/IDOR),业务逻辑类目标留空。目标是否达成由系统判定标记 met,本工具只负责新增。",
		obj(map[string]any{
			"goals":      map[string]any{"type": "array", "description": "【优先用这个】要新增的目标数组,按顺序处理。每个元素:text(必填,一个独立可验证的最终目标)+ vulnclass(可选)+ acceptance(可选,达成判据)。返回 ids 与本数组等长、同序。", "items": map[string]any{"type": "object"}},
			"text":       str("[单条] 一个独立可验证的最终目标"),
			"vulnclass":  str("[单条] 对应漏洞类(若明确),如 SQLi/IDOR;业务逻辑目标可留空"),
			"acceptance": str("[单条] 可选但强烈建议:达成判据(可引用实测值,如「覆盖度>=95%」「存在 high/critical confirmed 漏洞」);写清后 prove_goal 与缺口核对都以它为准"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_goals 未启用: ExplorationStore 未初始化"), nil
			}
			var a struct {
				Goals    []goalItem `json:"goals"`
				goalItem            // 单条模式:顶层 text/vulnclass
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Goals) > 0
			items := a.Goals
			if !batch {
				items = []goalItem{a.goalItem}
			}

			ids := make([]int64, len(items))
			errs := map[string]string{}
			var addedTexts []string
			for i, it := range items {
				id, err := t.addOneGoal(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				addedTexts = append(addedTexts, strings.TrimSpace(it.Text))
			}
			if len(addedTexts) > 0 {
				// 唤醒 planner(整批一次)。优先 notifyGoal:一次 set_goals 记一条「人新增了
				// N 个目标:…」触发,不逐条刷屏;拆解器/worker 无此回调 → 退回纯 notify(拆解器
				// round-0 连 notify 也没接,即无操作,因为此时 planner 尚未启动)。
				switch {
				case t.notifyGoal != nil:
					t.notifyGoal(addedTexts)
				case t.notify != nil:
					t.notify()
				}
				// 主 agent 运行时新增目标 → 把已完成/暂停的任务拉回 running 继续跑(终态门会
				// 吞掉普通 notify,必须显式复活)。仅 mainagent 接了此回调;拆解器/worker 为 nil。
				if t.resumeTask != nil {
					t.resumeTask()
				}
			}

			if !batch { // 单条:保持原返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				return actool.Text(fmt.Sprintf("goal added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

type constraintItem struct {
	Text string `json:"text"`
	Type string `json:"type"` // allow | deny
}

// addOneConstraint 落一条操作约束到 task_constraints。origin 取 t.worker(缺省 system):
// 拆解器写 "goals"、主 agent 写 "human"。
func (t *ToolSet) addOneConstraint(it constraintItem) (int64, error) {
	text := strings.TrimSpace(it.Text)
	if text == "" {
		return 0, fmt.Errorf("text 不能为空")
	}
	kind := strings.TrimSpace(strings.ToLower(it.Type))
	if kind == "" {
		kind = "deny" // 默认按禁止处理:未标注类型时更保守
	}
	if kind != "allow" && kind != "deny" {
		return 0, fmt.Errorf("type 必须是 allow 或 deny")
	}
	return t.ts.AddConstraint(kind, text, t.worker)
}

// setConstraints 给【本任务】新增操作约束(allow=允许做什么 / deny=禁止做什么)。既是目标
// 拆解器 round-0 抽约束的提交工具,也是主 agent 运行时补约束的工具——同一受管工具,可在 web
// 端改描述/schema、按 agent 绑定。约束会被注入 planner/worker 的系统提示以约束探索边界。
func (t *ToolSet) setConstraints() actool.CoreTool {
	return writeTool("set_constraints",
		"给【本任务】新增操作约束,用来框定探索边界:type=allow(允许做的操作)或 deny(禁止做的操作)。\n"+
			"约束=对『可以/不可以做哪些操作』的规定(如『仅测当前端口,不扫其他端口』『禁止对生产库做写操作』『只允许被动侦察』),不是目标、也不是攻击步骤。\n"+
			"★优先批量:多条放进 constraints 数组一次提交,返回 ids 与之等长同序(失败项 id=0,详情见 errors)。单条则省略 constraints 直接给顶层 text/type。\n"+
			"只登记任务目标/描述里【明确写出】的约束,不要臆造;拿不准类型时用 deny(更保守)。",
		obj(map[string]any{
			"constraints": map[string]any{"type": "array", "description": "【优先用这个】要新增的约束数组,按顺序处理。每个元素:text(必填,一条约束)+ type(allow|deny)。返回 ids 与本数组等长、同序。", "items": map[string]any{"type": "object"}},
			"text":        str("[单条] 一条操作约束的内容"),
			"type":        str("[单条] allow(允许)或 deny(禁止);缺省按 deny 处理"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_constraints 未启用: ExplorationStore 未初始化"), nil
			}
			var a struct {
				Constraints    []constraintItem `json:"constraints"`
				constraintItem                  // 单条模式:顶层 text/type
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Constraints) > 0
			items := a.Constraints
			if !batch {
				items = []constraintItem{a.constraintItem}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			for i, it := range items {
				id, err := t.addOneConstraint(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
			}
			if !batch { // 单条:保持简单返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				return actool.Text(fmt.Sprintf("constraint added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) addHint() actool.CoreTool {
	return t.writeExpTool("add_hint", "把人类/主 agent 的战略提示挂到探索图，规划者下次生成意图时会读到它。\n"+
		"★优先批量：多条提示放进 hints 数组一次提交（比逐条调用省往返）。返回 ids 数组，与 hints 等长同序（失败项 id=0，详情见 errors）。单条则省略 hints 直接给顶层 text。",
		obj(map[string]any{
			"hints":        map[string]any{"type": "array", "description": "【优先用这个】要新增的提示数组，按顺序处理。每个元素字段同下方顶层字段（text/asset_ids/traffic_refs）。返回 ids 与本数组等长、同序。", "items": obj(map[string]any{"text": str("提示内容"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}, "traffic_refs": HintTrafficSchema()})},
			"text":         str("[单条] 提示内容，如'重点挖认证后接口'"),
			"traffic_refs": HintTrafficSchema(),
			"asset_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "锚定的资产 id（可选，0/1/多个）"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Hints    []hintItem `json:"hints"`
				hintItem            // 单条模式：顶层 text/asset_ids
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Hints) > 0
			items := a.Hints
			if !batch {
				items = []hintItem{a.hintItem}
			}

			ids := make([]int64, len(items))
			errs := map[string]string{}
			var addedTexts []string
			for i, it := range items {
				id, err := t.addOneHint(it)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				addedTexts = append(addedTexts, strings.TrimSpace(it.Text))
			}
			if len(addedTexts) > 0 {
				// 唤醒 planner（整批一次）。优先 notifyHint：一次 add_hint 记一条「人新增了
				// N 条战略提示：…」触发，让 planner 明确"本轮由新增 hint 触发"并看到提示内容；
				// 未接该回调时退回纯 notify（bare wake，hint 仍折在图里供其自行读取）。
				switch {
				case t.notifyHint != nil:
					t.notifyHint(addedTexts)
				case t.notify != nil:
					t.notify()
				}
			}

			if !batch { // 单条：保持原返回
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				return actool.Text(fmt.Sprintf("hint added: %d", ids[0])), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			return jsonResult(out)
		})
}

// killWorkTool lets the planner terminate a single running work (by intent id).
func (t *ToolSet) killWorkTool() actool.CoreTool {
	return t.writeExpTool("kill_work", "终止一条正在运行的意图(work)。用于叫停跑偏/无意义的探索；被终止的意图标记为 stopped，不再自动重领。先用 get_worker_output 看看它在干嘛再决定。",
		obj(map[string]any{"intent_id": idp("要终止的意图 id（= work 句柄）")}, "intent_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.killWork == nil {
				return actool.Errorf("kill_work 当前不可用"), nil
			}
			var a struct {
				IntentID json.RawMessage `json:"intent_id"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id 必填"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindIntent {
				return actool.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）"), nil
			}
			if isCleanupIntentPayload(node) {
				return actool.Errorf(fmt.Sprintf("kill_work: 意图 %d 是操作者提交的痕迹清理意图，不能由规划者终止；请在任务详情「痕迹」页签人工处理", id)), nil
			}
			if err := t.killWork(id); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("已向意图 %d 的 work 发送终止信号", id)), nil
		})
}

// PlannerContextResetResult reports the outcome of clearing Planner context memory.
type PlannerContextResetResult struct {
	ContextSeg   int  `json:"context_seg"`
	ClearedTodos bool `json:"cleared_todos"`
	WasRunning   bool `json:"was_running"`
	Woken        bool `json:"woken"`
}

// resetPlannerContextTool lets MainAgent wipe Planner's current context memory
// (hot session, last_round_note, transcript/noa segment, optional todos) so
// subsequent planning resumes cleanly from the authoritative blackboard state.
func (t *ToolSet) resetPlannerContextTool() actool.CoreTool {
	return t.writeExpTool("reset_planner_context",
		"清空当前任务 Planner 的本轮及跨轮上下文记忆（内存热会话历史、上轮结论摘要 last_round_note、底层 transcript/noa 分段），让后续规划基于最新黑板快照以干净上下文重新开始；探索图谱、目标、资产、战略提示和在跑 Worker 均保留不受影响。当 Planner 陷入重复死循环、被旧错误假设误导或上下文过脏时调用。",
		obj(map[string]any{
			"clear_todos": map[string]any{"type": "boolean", "description": "是否同时清空 Planner 的 TodoWrite 持久化待办清单（默认 false，仅清上下文对话与摘要）"},
			"reason":      str("清空上下文的原因或对下一轮干净规划的聚焦提示（可选，会写入交接提示）"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if t.resetPlannerContext == nil {
				return actool.Errorf("reset_planner_context 当前不可用"), nil
			}
			var a struct {
				ClearTodos bool   `json:"clear_todos"`
				Reason     string `json:"reason"`
			}
			_ = json.Unmarshal(in, &a)
			res, err := t.resetPlannerContext(ctx, a.ClearTodos, strings.TrimSpace(a.Reason))
			if err != nil {
				return actool.Errorf(fmt.Sprintf("reset_planner_context 失败: %v", err)), nil
			}
			msg := fmt.Sprintf("已清空 Planner 上下文记忆并切换至干净上下文 #%d（探索图谱、目标、资产与在跑 Worker 均保留）。", res.ContextSeg)
			if res.ClearedTodos {
				msg += " 已同时清空 Planner TodoWrite 待办清单。"
			} else {
				msg += " 已保留 Planner TodoWrite 待办清单。"
			}
			if res.WasRunning {
				msg += " 已中断当前进行中的规划轮。"
			}
			if res.Woken {
				msg += " 已立即唤醒 Planner 基于最新黑板快照继续规划。"
			} else {
				msg += " Planner 将在下次唤醒或收到消息时以干净上下文启动。"
			}
			return actool.Text(msg), nil
		})
}

// steerWorkTool lets the planner inject a mid-run course-correction into a running
// work WITHOUT killing it: the message reaches the worker before its next tool call,
// which re-plans its next step (already-gathered context is kept). For in-intent
// nudges ("停做 X、聚焦 Y"); if the whole direction is wrong use kill_work + a new intent.
func (t *ToolSet) steerWorkTool() actool.CoreTool {
	return t.writeExpTool("steer_work", "给一条正在运行的意图(work)实时注入纠偏指令，不打断它、不丢已有进展：worker 会在下一步动作前收到你的指令并据此调整。用于'别再走 X、聚焦 Y'这类【意图内】纠偏；若方向整个错了应改用 kill_work 再下新意图。建议先用 get_worker_output 看它在干嘛。",
		obj(map[string]any{
			"intent_id": idp("要纠偏的意图 id（= work 句柄）"),
			"message":   str("给 worker 的纠偏指令，明确让它停止什么、转向什么"),
		}, "intent_id", "message"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.steerWork == nil {
				return actool.Errorf("steer_work 当前不可用"), nil
			}
			var a struct {
				IntentID json.RawMessage `json:"intent_id"`
				Message  string          `json:"message"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id 必填"), nil
			}
			node, err := t.ts.GetNode(id)
			if err != nil || node == nil || node.Kind != db.KindIntent {
				return actool.Errorf("intent_id 必须是本任务的意图（关联任务意图只读）"), nil
			}
			if strings.TrimSpace(a.Message) == "" {
				return actool.Errorf("message 必填"), nil
			}
			if err := t.steerWork(id, a.Message); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text(fmt.Sprintf("已向意图 %d 的 work 注入纠偏指令（下一步生效）", id)), nil
		})
}

// getWorkerOutput returns a work's final (or截至中止时的) conclusion text by intent id.
func (t *ToolSet) getWorkerOutput() actool.CoreTool {
	return t.readExpTool("get_worker_output", "取本任务或直接关联任务某条意图(work)的最终输出结论。关联任务结果带 source_task_id/inherited=true 且只读。正常结束返回其总结；被终止(stopped)/异常的 work 返回其截至中止时的最后输出。另附 recent_steps（最后 3 步动作与 step_id）与 executions（该意图的后台执行台账：命令/终态/退出码/输出文件路径）——判断「它到底做到哪、是不是真跑过」用这两项，别只看最终那句总结；要看台账里的具体输出行用 grep_execution。",
		obj(map[string]any{"intent_id": idp("意图 id（= work 句柄）")}, "intent_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				IntentID json.RawMessage `json:"intent_id"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id 必填"), nil
			}
			intentNode, err := t.ts.GetNodeWithSources(id)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if intentNode == nil || intentNode.Kind != db.KindIntent {
				return actool.Errorf("intent_id 不属于本任务或其直接关联任务"), nil
			}
			// 取**尾部**：长任务的「卡在哪 / 最后一句结论」在最新那一窗里，升序前 1000 条只给开头。
			acts, err := t.ts.ActivityListTailWithSources(id, 1000)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			var chosen, fallback *db.Activity
			for i := range acts {
				switch acts[i].Kind {
				case "result":
					chosen = &acts[i]
					fallback = &acts[i]
				case "text":
					fallback = &acts[i]
				}
			}
			pick := chosen
			if pick == nil {
				pick = fallback
			}
			if pick == nil {
				if intentNode.Inherited {
					return jsonResult(inheritedMap(map[string]any{
						"intent_id": id, "final_text": "（该 work 尚无任何输出）",
					}, intentNode.SourceTaskID))
				}
				return actool.Text("（该 work 尚无任何输出）"), nil
			}
			detail, _ := t.ts.ActivityDetailWithSources(pick.ID)
			if detail == "" {
				detail = pick.Summary
			}
			result := map[string]any{
				"intent_id": id, "final_text": detail,
				"summary": pick.Summary, "is_error": pick.IsError,
			}
			// 光看最终结论看不出"它到底做到哪、是不是真跑了"：被预算掐断或被 blocked
			// 的意图，最终输出常常只是半句话。补两样实测记录——
			//   · recent_steps：最后 3 步（动作轮廓，含 step_id，可接着用 get_worker_trace 取全文）；
			//   · executions：该意图的后台执行台账（命令/终态/退出码/输出文件），
			//     要具体行用 grep_execution(execution_id, pattern)，不必重跑。
			if steps := traceSteps(acts); len(steps) > 0 {
				if len(steps) > 3 {
					steps = steps[len(steps)-3:]
				}
				result["recent_steps"] = steps
			}
			if t.execService != nil {
				if rows, err := t.execService.ListForIntent(id); err == nil && len(rows) > 0 {
					execs := make([]map[string]any, 0, 5)
					for _, r := range rows {
						if len(execs) >= 5 {
							break
						}
						exitCode := -1
						if r.ExitCode != nil {
							exitCode = *r.ExitCode
						}
						execs = append(execs, map[string]any{
							"execution_id": r.ID, "status": r.Status, "command": firstLine(r.Command, 160),
							"exit_code": exitCode, "output_bytes": r.OutputBytes,
							"output_path": r.OutputPath, "error": r.Error,
						})
					}
					result["executions"] = execs
				}
			}
			if intentNode.Inherited {
				inheritedMap(result, intentNode.SourceTaskID)
			}
			return jsonResult(result)
		})
}

// traceSteps renders summary-only trace rows, re-truncating each summary to 100
// chars — the stored summary is capped at 200 for the UI transcript; the trace
// tools want it tighter since a whole work's step list is many rows.
func traceSteps(acts []db.Activity) []map[string]any {
	steps := make([]map[string]any, 0, len(acts))
	for i := range acts {
		step := map[string]any{
			"step_id": acts[i].ID, "kind": acts[i].Kind, "tool": acts[i].Tool,
			"is_error": acts[i].IsError, "summary": firstLine(acts[i].Summary, 100),
		}
		if acts[i].Inherited {
			inheritedMap(step, acts[i].SourceTaskID)
		}
		steps = append(steps, step)
	}
	return steps
}

// getWorkerTrace exposes a work's execution PROCESS (not just its final output):
// list step summaries, keyword-search within one work, or pull full detail of a
// few specific steps. Thinking steps are excluded everywhere.
func (t *ToolSet) getWorkerTrace() actool.CoreTool {
	return t.readExpTool("get_worker_trace",
		"查看某条意图(work)的【执行过程】（区别于 get_worker_output 只给最终结论）。三种用法：\n"+
			"① 只传 intent_id → 返回该 work 每一步的摘要流（summary≤100字，含 step_id；只是动作轮廓，不含完整输出）；\n"+
			"② intent_id + q → 只返回命中关键字的步骤摘要（在摘要和完整输出里都搜；仍只给 summary，要看内容用③）；\n"+
			"③ intent_id + step_ids → 返回这些步骤的完整内容(detail)；一次最多取 5 个，超出只返回前 5 个并在 notice/omitted_step_ids 里告知未取的。\n"+
			"典型流程：先①/②定位可疑步骤的 step_id，再用③取其完整输出。不含思考(thinking)步骤。支持直接关联任务的历史 trace；其结果带 source_task_id/inherited=true 且只读。",
		obj(map[string]any{
			"intent_id": idp("意图 id（= work 句柄）"),
			"q":         str("关键字：只返回摘要/完整输出命中它的步骤（可选；与 step_ids 互斥）"),
			"step_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "要取完整内容的 step_id（来自①/②返回；一次最多取 5 个，多传只返回前 5 个，其余在 omitted_step_ids 里列出）"},
			"limit":     intp("摘要流/检索的返回上限（可选）"),
		}, "intent_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				IntentID json.RawMessage   `json:"intent_id"`
				Q        string            `json:"q"`
				StepIDs  []json.RawMessage `json:"step_ids"`
				Limit    int               `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.IntentID)
			if id <= 0 {
				return actool.Errorf("intent_id 必填"), nil
			}
			intentNode, nodeErr := t.ts.GetNodeWithSources(id)
			if nodeErr != nil {
				return actool.Errorf(nodeErr.Error()), nil
			}
			if intentNode == nil || intentNode.Kind != db.KindIntent {
				return actool.Errorf("intent_id 不属于本任务或其直接关联任务"), nil
			}
			// ③ detail drill-down by step ids, thinking excluded by the store.
			if len(a.StepIDs) > 0 {
				// Dedup + drop invalid ids first so garbage/duplicates don't eat into
				// the per-call cap. detail is returned in full (untruncated), so the
				// cap bounds one tool result; over the cap we serve the first N and
				// tell the model exactly which ids were deferred, instead of erroring
				// and forcing it to re-plan the call.
				const maxStepIDs = 5
				var ids []int64
				seen := make(map[int64]bool)
				for _, raw := range a.StepIDs {
					if v := pid(raw); v > 0 && !seen[v] {
						seen[v] = true
						ids = append(ids, v)
					}
				}
				var omitted []int64
				if len(ids) > maxStepIDs {
					omitted = append(omitted, ids[maxStepIDs:]...)
					ids = ids[:maxStepIDs]
				}
				acts, err := t.ts.ActivityByIDsWithSources(ids)
				if err != nil {
					return actool.Errorf(err.Error()), nil
				}
				steps := make([]map[string]any, 0, len(acts))
				for i := range acts {
					if acts[i].NodeID == nil || *acts[i].NodeID != id || acts[i].Inherited != intentNode.Inherited ||
						(acts[i].Inherited && acts[i].SourceTaskID != intentNode.SourceTaskID) {
						continue
					}
					step := map[string]any{
						"step_id": acts[i].ID, "kind": acts[i].Kind, "tool": acts[i].Tool,
						"is_error": acts[i].IsError, "detail": acts[i].Detail,
					}
					if acts[i].Inherited {
						inheritedMap(step, acts[i].SourceTaskID)
					}
					steps = append(steps, step)
				}
				result := map[string]any{"intent_id": id, "steps": steps, "returned_step_ids": ids}
				if len(omitted) > 0 {
					// returned_step_ids/omitted_step_ids let the model decide programmatically
					// whether another call is worth it; the notice states the same in prose.
					result["omitted_step_ids"] = omitted
					result["notice"] = fmt.Sprintf(
						"每次最多取 %d 个步骤的完整内容，本次已返回前 %d 个（%v），未取的 %d 个为 %v。"+
							"若这些内容已足够定位，则无需再取剩余步骤；确需继续时，用这些 step_id 再调一次。",
						maxStepIDs, len(ids), ids, len(omitted), omitted)
				}
				if intentNode.Inherited {
					inheritedMap(result, intentNode.SourceTaskID)
				}
				return jsonResult(result)
			}
			// ①/② summary stream, optionally keyword-filtered; 100-char summaries.
			var acts []db.Activity
			var err error
			if strings.TrimSpace(a.Q) != "" {
				acts, err = t.ts.ActivityTraceSearchWithSources(id, a.Q, a.Limit)
			} else {
				acts, err = t.ts.ActivityTraceTailWithSources(id, a.Limit)
			}
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			result := map[string]any{"intent_id": id, "steps": traceSteps(acts)}
			if intentNode.Inherited {
				inheritedMap(result, intentNode.SourceTaskID)
			}
			return jsonResult(result)
		})
}

// searchAllWorkerTraces keyword-searches EVERY work's process in this task — for
// finding what a worker saw but never wrote back as a fact. Returns only matching
// summaries (≤100 chars), each tagged with its intent_id for follow-up drill-down.
func (t *ToolSet) searchAllWorkerTraces() actool.CoreTool {
	return t.readExpTool("search_all_worker_traces",
		"在【本任务其他 work 的执行过程】里按关键字(q)检索——用于找回某个 worker 见过、却没写进 fact 的东西（某路径/token/报错等），尤其是跨 worker 的隐蔽关联线索。"+
			"已自动排除你自己这条意图的步骤（那些本就在你上下文里）。"+
			"只返回命中步骤的摘要(summary≤100字)，每条带 intent_id；据此再用 get_worker_trace(intent_id, step_ids=[...]) 取完整内容。",
		obj(map[string]any{
			"q":     str("关键字（在所有 work 步骤的摘要+完整输出里搜）"),
			"limit": intp("返回上限，默认 100（可选）"),
		}, "q"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Q     string `json:"q"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.Q) == "" {
				return actool.Errorf("q 必填"), nil
			}
			// 排除调用者自身这条意图的步骤（worker 的自有 trace 已在其上下文里）。
			acts, err := t.ts.ActivityTraceSearchAllWithSources(t.ownerNode, a.Q, a.Limit)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			hits := make([]map[string]any, 0, len(acts))
			for i := range acts {
				var intent int64
				if acts[i].NodeID != nil {
					intent = *acts[i].NodeID
				}
				hit := map[string]any{
					"intent_id": intent, "step_id": acts[i].ID, "worker": acts[i].Worker,
					"kind": acts[i].Kind, "tool": acts[i].Tool, "is_error": acts[i].IsError,
					"summary": firstLine(acts[i].Summary, 100),
				}
				if acts[i].Inherited {
					inheritedMap(hit, acts[i].SourceTaskID)
				}
				hits = append(hits, hit)
			}
			return jsonResult(map[string]any{"query": a.Q, "hits": hits})
		})
}

// listWorkerTraces gives a worker (which has no graph_overview and can't see the
// intent graph) a lightweight index of the works in this task — intent_id +
// one-line summary + state — so it can DISCOVER which works to inspect via
// get_worker_trace. Without this a worker only knows intent_ids that come back
// from search_all_worker_traces hits. Excludes still-open intents (not yet run →
// no process to inspect).
func (t *ToolSet) listWorkerTraces() actool.CoreTool {
	return t.readExpTool("list_worker_traces",
		"列出本任务里【已跑过的意图】索引：intent_id + 一句话方向(summary) + 状态，最新在前。"+
			"态势里的 recent_done_intents 只是一窗；要确认「这个方向以前是不是试过」，用它翻全量。"+
			"分页：limit（默认 50，上限 200）+ before（游标，传上一页返回的 next_before 取更旧的一页）。"+
			"只列已执行过的（running/done/negative/out-of-scope/exhausted/blocked/no_output/stopped），不含还没跑的 open。"+
			"要看某条的具体过程用 get_worker_trace(intent_id) / get_worker_output(intent_id)。",
		obj(map[string]any{
			"q":      str("按 summary 关键字过滤（可选）"),
			"limit":  intp("返回上限，默认 50，上限 200（可选）"),
			"before": intp("分页游标：只返回 intent_id 小于该值的更旧意图；省略或 0 = 最新一页"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Q      string `json:"q"`
				Limit  int    `json:"limit"`
				Before int64  `json:"before"`
			}
			_ = json.Unmarshal(in, &a)
			limit := a.Limit
			if limit <= 0 {
				limit = 50
			}
			if limit > 200 {
				limit = 200
			}
			all, err := t.ts.ListByKindWithSources(db.KindIntent, 500)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			q := strings.ToLower(strings.TrimSpace(a.Q))
			out := make([]map[string]any, 0, limit)
			total := 0
			for _, n := range all {
				if n.Inherited && n.State == "running" {
					continue
				}
				switch n.State {
				case "running", "done", "negative", "out-of-scope", "exhausted", "blocked", "no_output", "stopped": // has run → has a process
				default:
					continue
				}
				var p map[string]any
				_ = json.Unmarshal(n.Payload, &p)
				summary, _ := p["summary"].(string)
				if q != "" && !strings.Contains(strings.ToLower(summary), q) {
					continue
				}
				total++
				if a.Before > 0 && n.ID >= a.Before {
					continue
				}
				if len(out) >= limit {
					continue // 继续数 total，才知道后面还有多少
				}
				item := map[string]any{"intent_id": n.ID, "summary": summary, "state": n.State}
				if n.Inherited {
					inheritedMap(item, n.SourceTaskID)
				}
				out = append(out, item)
			}
			res := map[string]any{"works": out, "total": total}
			if len(out) >= limit && len(out) > 0 {
				res["next_before"] = out[len(out)-1]["intent_id"]
			}
			return jsonResult(res)
		})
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

// normalizeFindingText 把摘要归一成只含字母/数字（含中文）的串，用于重复判断：
// 空格、标点、大小写差异不应让同一条漏洞绕过检查。
func normalizeFindingText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// findingMergeCandidate 是 report_finding 成功回执里的“疑似重复”候选。finding_id
// 是独立漏洞记录 ID，finding_node_id 是探索节点 ID（merge_findings/node_detail 用它）。
type findingMergeCandidate struct {
	FindingID     int64  `json:"finding_id"`
	FindingNodeID int64  `json:"finding_node_id"`
	Summary       string `json:"summary,omitempty"`
}

// findingMergeCandidates 只回执同类型（调用方已按 vulnclass 查询）+ 显式共享资产的
// 已有 finding；两边都没标资产时不猜测，避免把无关条目凑成候选。
func findingMergeCandidates(assetIDs []int64, newFindingID, newNodeID int64, prior []db.SimilarFinding) []findingMergeCandidate {
	if len(assetIDs) == 0 {
		return nil
	}
	set := make(map[int64]bool, len(assetIDs))
	for _, id := range assetIDs {
		if id > 0 {
			set[id] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]findingMergeCandidate, 0, 3)
	for _, p := range prior {
		if p.NodeID == newNodeID || (newFindingID > 0 && p.FindingID == newFindingID) {
			continue
		}
		shared := false
		for _, id := range p.AssetIDs {
			if set[id] {
				shared = true
				break
			}
		}
		if !shared {
			continue
		}
		out = append(out, findingMergeCandidate{
			FindingID:     p.FindingID,
			FindingNodeID: p.NodeID,
			Summary:       firstLine(p.Summary, 120),
		})
		if len(out) >= 5 {
			break
		}
	}
	return out
}

// similarFinding 判断新发现与已有发现是否「同类 + 同资产 + 摘要相似」。
// 返回命中的已有节点 id 与摘要（0 = 不重复）。
func similarFinding(summary string, assets []int64, prior []db.SimilarFinding) (int64, string) {
	norm := normalizeFindingText(summary)
	if len([]rune(norm)) < 8 {
		return 0, "" // 太短的摘要没有判别力，宁可放过
	}
	curPaths := extractFindingPaths(summary)
	for _, p := range prior {
		if !findingAssetsOverlap(assets, p.AssetIDs) {
			continue
		}
		// Distinct explicit endpoint paths on the same host/service represent
		// different vulnerability surfaces, never duplicates.
		if priorPaths := extractFindingPaths(p.Summary); len(curPaths) > 0 && len(priorPaths) > 0 && !stringSetsOverlap(curPaths, priorPaths) {
			continue
		}
		pn := normalizeFindingText(p.Summary)
		if !findingSummarySimilar(norm, pn) {
			continue
		}
		return p.NodeID, p.Summary
	}
	return 0, ""
}

func extractFindingPaths(s string) map[string]bool {
	out := map[string]bool{}
	for _, tok := range strings.Fields(strings.ToLower(s)) {
		tok = strings.Trim(tok, ".,;:!?()[]{}'\"`<>，。；：！？（）【】")
		if idx := strings.Index(tok, "://"); idx >= 0 {
			rest := tok[idx+3:]
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				tok = rest[slash:]
			} else {
				continue
			}
		}
		if strings.HasPrefix(tok, "/") && len(tok) > 1 {
			if q := strings.IndexByte(tok, '?'); q >= 0 {
				tok = tok[:q]
			}
			tok = strings.TrimRight(tok, "/")
			if len(tok) > 1 {
				out[tok] = true
			}
		}
	}
	return out
}

func stringSetsOverlap(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func findingSummarySimilar(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	short, long := a, b
	if len([]rune(short)) > len([]rune(long)) {
		short, long = long, short
	}
	if len([]rune(short)) < 8 || !strings.Contains(long, short) {
		return false
	}
	return float64(len([]rune(short)))/float64(len([]rune(long))) >= 0.75
}

func findingAssetsOverlap(a, b []int64) bool {
	if len(a) == 0 && len(b) == 0 {
		return true // 两边都没标资产：同类别 + 摘要相似已经足够可疑
	}
	set := make(map[int64]bool, len(a))
	for _, id := range a {
		set[id] = true
	}
	for _, id := range b {
		if set[id] {
			return true
		}
	}
	return false
}

// intentAnchor* 是「这条意图点名了具体入口」的判据。刻意用宽口径：只要出现路径、
// URL/主机、查询参数、版本号或显式节点 id 之一就放行——目的是挡住"做认证面测试"
// 这类纯风险类目录，而不是要求每条意图都写成完整计划。

// capabilityEvidenceMap turns the real, host-verifiable capability evidence of a
// goal into a compact map. Fact `enables` clues are deliberately excluded: they
// are displayed as capability_info_facts / capability_clue_facts instead.
func capabilityEvidenceMap(cp db.GoalCapabilityProgress) map[string]int {
	out := map[string]int{}
	if cp.HighFindings > 0 {
		out["high_finding"] = cp.HighFindings
	}
	if cp.Footholds > 0 {
		out["foothold"] = cp.Footholds
	}
	if cp.Credentials > 0 {
		out["credential"] = cp.Credentials
	}
	return out
}
