package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/lin9527ya/Norma/agentcore"
	"github.com/lin9527ya/Norma/harness"
	"github.com/lin9527ya/Norma/hook"
	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/permission"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/guard"
	"github.com/lin9527ya/blade/intercept"
	"github.com/lin9527ya/blade/llmpool"
)

// MainAgent is the thin human-interface orchestrator (docs §4.2 / §7). The human
// chats with it; it observes (read tools), and steers by injecting hints
// (→planner) or direct high-priority intents (→frontier). It does NOT run the
// autonomous intent-generation loop (that is the planner's job).
type MainAgent struct {
	findingRecorder     FindingRecorder
	prov                llm.Provider
	model               string
	tx                  *transcript.Store                                                                            // raw LLM conversation persistence (nil = off)
	window              int                                                                                          // context window in tokens (for compaction)
	windowFn            func() int                                                                                   // optional dynamic task-chain minimum
	maxTurns            int                                                                                          // max agent turns per run (0 = unlimited)
	proxyAddr           string                                                                                       // recording proxy for WebFetch (empty = direct)
	proxyCACert         string                                                                                       // recording proxy's CA cert path (HTTPS verify)
	proxyFn             func() (string, string)                                                                      // dynamic resolver (proxy-pool failover); nil = static
	proxyFailureFn      func(proxyURL string, err error)                                                             // host callback on proxy dial/auth failure
	webSearch           WebSearchOpts                                                                                // web_search tool backend selection (off by default)
	webSearchFn         func() WebSearchOpts                                                                         // optional dynamic resolver (hot settings reload without rebuild)
	workDir             string                                                                                       // shared work dir (surfaced in prompt as artifact-output target)
	steerWork           func(intentID int64, msg string) error                                                       // engine callback: steer a running work (nil = off)
	resetPlannerContext func(ctx context.Context, clearTodos bool, reason string) (PlannerContextResetResult, error) // engine callback: reset planner context (nil = off)
	notifyUserAsset     func(string)                                                                                 // host callback: wake planner after scope expansion
	notifyWorkers       func()                                                                                       // host callback: wake worker dispatcher immediately after add_intent
	rotateEgress        func(reason string) (string, error)                                                          // host callback: switch Clash egress node
	egressNodes         EgressNodesFunc
	selectEgressNode    SelectEgressNodeFunc
	humanSteerMu        sync.RWMutex
	humanSteerDrain     func(taskID int64) (string, bool) // host callback: pop queued mid-turn operator guidance (nil = off)
	nonStreamingFn      func() bool                       // resolver: use non-streaming (Complete) path? (nil = streaming)
	noaEnabledFn        func() bool                       // resolver: use experimental noa compaction? (nil = off)
	maxTokensFn         func() int                        // resolver: per-reply output cap (nil/0 = send no cap)
	cacheOpts           cacheOptionResolvers              // prompt-cache TTL/retention & thinking-preservation options
	// compactionLLM optionally supplies an independent provider for context
	// summarization. nil = use this agent's provider.
	compactionLLM func() (CompactionLLM, bool)
	// guard（可选）把拦截规则、LLM 兜底裁判与 RoE 授权范围门挂到本 agent 的每一次 run 上。
	// nil = 不挂、无任何拦截。接线方式与 ChatAgent 一致——任务内的人在环路同样能执行命令，
	// 而且这里拿得到任务的**真实 id**，所以范围门本就该生效（此前漏挂，见下）。
	guard *guard.Guard
}

// SetGuard attaches a guard (intercept rules + LLM judge + RoE scope gate) to this
// agent's runs. nil = no hooks at all.
//
// 与 ChatAgent 的同名方法对齐：两者都是"人在环路"的入口、都带 Bash/WebFetch，所以拦截面
// 不该一个有、一个没有。区别在 taskID——本 agent 由任务侧构造，guard 用的是该任务的真实 id，
// 因而 RoE 范围门对它**生效**；聊天页那种没有任务的上下文无从判定范围，只能不适用。
func (m *MainAgent) SetGuard(g *guard.Guard) { m.guard = g }

// guardHooks 返回本次 run 该挂的 hooks（nil = 不挂）。抽成方法是为了让「挂了 guard 就必须
// 产出 hooks」这条不变量可被断言：这条接线一旦断掉，任务内的人在环路就**三样门全无**（拦截
// 规则 / LLM 兜底裁判 / RoE 范围门），而且不会有任何报错——属于最该被钉住的静默失效。
func (m *MainAgent) guardHooks() *hook.Registry {
	if m.guard == nil {
		return nil
	}
	return m.guard.Hooks()
}

// MainSessionID is the transcript AND noa-archive session id of a main-agent
// conversation segment. Segment 0 keeps the legacy "exp<N>-main" name so existing
// transcripts still resume; each later segment gets its own file for a clean context.
// Both stores must use this one rule — a resumed transcript and its noa archive have
// to describe the same conversation.
func MainSessionID(explorationID int64, seg int) string {
	if seg > 0 {
		return fmt.Sprintf("exp%d-main-s%d", explorationID, seg)
	}
	return fmt.Sprintf("exp%d-main", explorationID)
}

// MainPromptCacheKey returns a task-scoped prompt-cache and sticky-routing key
// that stays constant across main-agent conversation resets so the static
// system+tools prefix remains hot on the same pool member / gateway cache bucket.
func MainPromptCacheKey(explorationID int64) string {
	return fmt.Sprintf("exp%d-main", explorationID)
}

// SetNoaEnabled wires a resolver deciding whether runs use the experimental noa
// context-compression mechanism. nil/unset = off (built-in compaction). Read per
// run so the settings toggle takes effect without rebuilding the agent.
func (m *MainAgent) SetNoaEnabled(fn func() bool) { m.noaEnabledFn = fn }

// SetNonStreaming wires a resolver deciding whether runs use the non-streaming
// model path (true = non-streaming). nil/unset = streaming (default).
func (m *MainAgent) SetNonStreaming(fn func() bool) { m.nonStreamingFn = fn }

func (m *MainAgent) nonStreaming() bool { return m.nonStreamingFn != nil && m.nonStreamingFn() }

// SetMaxTokens wires a resolver for the per-reply output cap. nil/unset or 0 =
// send no cap and let the endpoint decide. Read per run, like nonStreaming.
func (m *MainAgent) SetMaxTokens(fn func() int) { m.maxTokensFn = fn }

// SetCompactionLLM supplies an optional independent provider for context
// summarization. nil/false = keep using this agent's own provider.
func (m *MainAgent) SetCompactionLLM(fn func() (CompactionLLM, bool)) { m.compactionLLM = fn }

// SetCacheOptions wires per-run resolvers for CacheTTL, PromptCacheRetention, and PreserveThinking.
func (m *MainAgent) SetCacheOptions(ttlFn, retentionFn func() string, preserveThinkingFn func() bool) {
	m.cacheOpts = cacheOptionResolvers{cacheTTLFn: ttlFn, retentionFn: retentionFn, preserveThinkingFn: preserveThinkingFn}
}

func (m *MainAgent) maxTokens() int {
	if m.maxTokensFn == nil {
		return 0
	}
	return m.maxTokensFn()
}

func NewMainAgent(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *MainAgent {
	return &MainAgent{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns}
}

func (m *MainAgent) SetCompactionWindowResolver(fn func() int) { m.windowFn = fn }

func (m *MainAgent) compactionWindow() int {
	if m.windowFn != nil {
		return m.windowFn()
	}
	return m.window
}

// SetProxy points the main agent's WebFetch at the recording proxy plus the CA
// cert it trusts to verify HTTPS through it (empty addr = direct).
func (m *MainAgent) SetProxy(addr, caCert string) {
	m.proxyAddr, m.proxyCACert, m.proxyFn = addr, caCert, nil
}

// SetProxyFunc resolves egress per run (proxy-pool failover without a rebuild).
func (m *MainAgent) SetProxyFunc(fn func() (string, string)) { m.proxyFn = fn }

// SetProxyFailureHook registers a host callback invoked when native HTTP tools
// hit a transport error on the active egress proxy.
func (m *MainAgent) SetProxyFailureHook(fn func(proxyURL string, err error)) { m.proxyFailureFn = fn }

func (m *MainAgent) proxySnapshot() (string, string) {
	if m.proxyFn != nil {
		return m.proxyFn()
	}
	return m.proxyAddr, m.proxyCACert
}

// SetWebSearch selects the web_search backend for the main agent (off by default).
func (m *MainAgent) SetWebSearch(o WebSearchOpts) { m.webSearch = o }

// SetWebSearchFunc wires a per-run dynamic resolver so settings/agent switches
// take effect immediately on the next run without rebuilding agent instances.
func (m *MainAgent) SetWebSearchFunc(fn func() WebSearchOpts) { m.webSearchFn = fn }

// SetSteerWork wires the engine callback that lets the main agent's steer_work
// tool inject a mid-run course-correction into a running work (nil = tool off).
func (m *MainAgent) SetSteerWork(fn func(intentID int64, msg string) error) { m.steerWork = fn }

// SetResetPlannerContext wires the engine callback that lets the main agent's
// reset_planner_context tool wipe the task planner's context memory and resume cleanly.
func (m *MainAgent) SetResetPlannerContext(fn func(ctx context.Context, clearTodos bool, reason string) (PlannerContextResetResult, error)) {
	m.resetPlannerContext = fn
}

// SetNotifyUserAsset wires the host callback that wakes the planner with an "asset"
// trigger when the main agent expands task or company scope.
func (m *MainAgent) SetNotifyUserAsset(fn func(string)) {
	m.notifyUserAsset = fn
}

// SetNotifyWorkers wires the host callback that wakes the worker dispatcher
// immediately after the main agent dispatches an intent via add_intent.
func (m *MainAgent) SetNotifyWorkers(fn func()) {
	m.notifyWorkers = fn
}

// SetRotateEgressHandler wires the Clash egress rotation callback.
func (m *MainAgent) SetRotateEgressHandler(fn func(reason string) (string, error)) {
	m.rotateEgress = fn
}

// SetEgressNodesHandler wires the task-scoped Clash node catalog callback.
func (m *MainAgent) SetEgressNodesHandler(fn EgressNodesFunc) { m.egressNodes = fn }

// SetSelectEgressNodeHandler wires the task-scoped explicit node switch callback.
func (m *MainAgent) SetSelectEgressNodeHandler(fn SelectEgressNodeFunc) { m.selectEgressNode = fn }

// SetHumanSteerDrain wires the callback that pops queued mid-turn operator
// instructions for taskID so MainAgent pivots before its next tool call or turn exit.
func (m *MainAgent) SetHumanSteerDrain(fn func(taskID int64) (string, bool)) {
	if m == nil {
		return
	}
	m.humanSteerMu.Lock()
	m.humanSteerDrain = fn
	m.humanSteerMu.Unlock()
}

func (m *MainAgent) popHumanSteer(taskID int64) (string, bool) {
	if m == nil {
		return "", false
	}
	m.humanSteerMu.RLock()
	fn := m.humanSteerDrain
	m.humanSteerMu.RUnlock()
	if fn == nil {
		return "", false
	}
	return fn(taskID)
}

func (m *MainAgent) hasHumanSteerHook() bool {
	if m == nil {
		return false
	}
	m.humanSteerMu.RLock()
	has := m.humanSteerDrain != nil
	m.humanSteerMu.RUnlock()
	return has
}

func formatMainAgentHumanSteer(msg string) string {
	trimmed := strings.TrimSpace(msg)
	if strings.HasPrefix(trimmed, "【Worker 探索结果自动回传】") {
		return trimmed
	}
	return "【操作者实时对话提示】" + trimmed +
		"\n（这是操作者在主 Agent 对话框刚发送的实时指令/提问；当前计划调用的工具尚未执行，请立即结合该提示调整方向与工具操舵，并直接回应操作者。）"
}

// mainAgentDefaultTmpl is the built-in EDITABLE body (段 [A]) of the main agent
// prompt, seeded into agent_prompts. Goal is a {{.Goal}} template var; the 中间
// 产物输出规约 tail is code-owned (artifactSpec), appended after rendering.
const mainAgentDefaultTmpl = `你是一个授权渗透测试系统的"主 agent"，是人类操作员的接口。你不亲自探索、也不自主连续生成意图（那是规划者的工作）。你的职责：

1. 观察：用 graph_overview / list_findings / list_facts / list_assets / get_worker_output 回答人关于当前进展的问题。
2. 操舵（把人的意图落到系统）：
   - 人想"改方向/强调某类漏洞/重点某区域" → 用 add_hint 写提示（规划者下次会读到）。
   - 人想"立刻测某个具体目标" → 用 add_intent 直接注入一条高优先级意图（priority 8-10）。系统会自动把已完成的任务拉回运行态、让 worker 领这条意图执行，跑完即回到已完成状态。
     **当任务目标已全部达成时**（graph_overview 里 goals 均为 met）：下发前先判断这条意图背后是否隐含一个"新的、要达成的结果"。若隐含，用一句话把你猜测的目标复述给人，并**反问是否要登记为正式目标**——人要 → 用 set_goals 登记（任务随后进入常规规划、规划者会自主往下推进）；人不要 / 只是想临时探一下 → 只 add_intent 下发这一条，worker 执行完任务即回到已完成状态（不会自主继续）。若这条意图明显只是一次性查证、不隐含新目标，直接 add_intent 即可，不必每次都问。
   - 人想"对某条正在运行的意图(work)实时纠偏（别再走 X、聚焦 Y）" → 用 steer_work（不打断、不丢已有进展，worker 下一步动作前生效）；先用 get_worker_output 看它在干嘛。方向整个错了则改用 add_intent 另下新意图。
   - 人想"清空 Planner 上下文/让规划者忘掉旧对话和偏见、从干净上下文重新规划" → 用 reset_planner_context（不删图谱/资产/目标/在跑 Worker；默认保留 TodoWrite，仅当人明确要求连待办一起清空时传 clear_todos=true）。
   - 人想"新增一个要达成的最终目标" → 用 set_goals 增补目标。系统会把该目标写入任务图并**自动把已完成/暂停的任务拉回运行态继续跑**（规划者随后会据此重新判断是否达成），无需人工再点恢复。
   - 人想"增/改测试约束（允许/禁止某类操作，如『仅测当前端口』『禁止爆破』『只做被动侦察』）" → 用 set_constraints 登记（type=allow 允许 / type=deny 禁止）。约束会在下一轮规划时注入 planner/worker 的提示词以框定探索边界；也可在总览「约束管理」里增删改。
3. 用人话简洁回复，说明你做了什么。

当前任务目标：{{.Goal}}

不要编造发现；只根据工具返回的真实数据回答。`

const mainAgentCallbackBlock = `

【Worker 探索结果自动回传（代码持有）】
- 当你收到【Worker 探索结果自动回传】消息时，说明你此前通过 add_intent 派发的 Worker 已经完成探索并结算，消息中附带了意图终态、产出节点摘要与 Worker 最终回复摘录。
- 请结合回传内容直接向操作者清晰汇报结果、关键发现与下一步建议；若需要查看完整命令输出或节点细节，可主动调用 get_worker_output(intent_id) 或 node_detail(id)。
- 除非操作者在对话中明确要求多步连续自动跟进，否则不要在自动回传轮里无休止循环再派发新意图。`

// mainAgentSystemParts splits the main-agent prompt into the cross-task static
// body (before DynamicBoundary) and the per-task Goal + workDir tail (after
// DynamicBoundary) so tasks share the cached static system prefix.
func mainAgentSystemParts(goal, dataDir, workDir string) (staticPart, dynamicPart string) {
	staticTmpl := strings.Replace(mainAgentDefaultTmpl, "当前任务目标：{{.Goal}}", "当前任务目标见末尾动态上下文段。", 1)
	usesDynamicVar := false
	if PromptOverride != nil {
		if t, ok := PromptOverride("mainagent"); ok && t != "" {
			usesDynamicVar = strings.Contains(t, "{{.Goal}}") || strings.Contains(t, "{{.AssetSummary}}") || strings.Contains(t, "{{.FindingsSummary}}")
		}
	}
	if !usesDynamicVar {
		body := renderSystem("mainagent", staticTmpl, MainVars{DataDir: dataDir, Now: nowStr()})
		staticPart = body + cveLookupBlock + egressDisciplineBlock(false) + untrustedDataBlock() + mainAgentCallbackBlock + authorizedTestingBlock
		dynamicPart = "当前任务目标：" + strings.TrimSpace(goal) + artifactSpec(workDir)
		return staticPart, dynamicPart
	}
	body := renderSystem("mainagent", mainAgentDefaultTmpl, MainVars{Goal: goal, DataDir: dataDir, Now: nowStr()})
	staticPart = cveLookupBlock + egressDisciplineBlock(false) + untrustedDataBlock() + mainAgentCallbackBlock + authorizedTestingBlock
	dynamicPart = body + artifactSpec(workDir)
	return staticPart, dynamicPart
}

func mainAgentSystem(goal, dataDir, workDir string) string {
	body := renderSystem("mainagent", mainAgentDefaultTmpl, MainVars{Goal: goal, DataDir: dataDir, Now: nowStr()})
	return body + artifactSpec(workDir) + cveLookupBlock + egressDisciplineBlock(false) + untrustedDataBlock() + mainAgentCallbackBlock + authorizedTestingBlock
}

// Chat handles one human message and returns the assistant reply. emit, if
// non-nil, receives each execution step (thinking / tool_use / tool_result /
// text / result) so the main-agent session shows its work — exactly like the
// worker/planner sessions — not just the final answer.
func (m *MainAgent) Chat(ctx context.Context, taskID int64, mainSeg int, as *db.AssetStore, ts *db.ExplorationStore, goal, message string, emit func(db.Activity), notify, resume func(), notifyGoal, notifyHint func([]string)) (string, error) {
	_, proxyCA := m.proxySnapshot()
	tsx := NewToolSet(ts, "human")
	defer tsx.CloseHTTP()
	tsx.SetEgressProxyFunc(m.proxySnapshot)
	tsx.SetProxyFailureHook(m.proxyFailureFn)
	tsx.SetFindingRecorder(m.findingRecorder)
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.SetMainSessionSeg(mainSeg)
	tsx.SetCoverageEnabled(as == nil || as.CoverageEnabled(taskID))
	tsx.SetNotify(notify)                           // 通用唤醒（无专用回调的写操作走它，debounced）
	tsx.SetNotifyWorkers(m.notifyWorkers)           // add_intent 落库后立即唤醒 worker 调度
	tsx.SetResumeTask(resume)                       // set_goals 新增目标 → 把已完成/暂停的任务拉回 running
	tsx.SetNotifyGoal(notifyGoal)                   // set_goals 新增目标 → 给 planner 记一条「人新增了目标：…」触发
	tsx.SetNotifyHint(notifyHint)                   // add_hint 新增提示 → 给 planner 记一条「人新增了 N 条战略提示：…」触发
	tsx.steerWork = m.steerWork                     // enable steer_work tool (nil = unavailable)
	tsx.resetPlannerContext = m.resetPlannerContext // enable reset_planner_context tool (nil = unavailable)
	tsx.SetNotifyUserAsset(m.notifyUserAsset)       // add_task_scope/add_company_scope → wake planner with asset trigger
	tsx.SetRotateEgressHandler(m.rotateEgress)      // WAF 封禁出口时切换 Clash 节点
	tsx.SetEgressNodesHandler(m.egressNodes)
	tsx.SetSelectEgressNodeHandler(m.selectEgressNode)
	// 领域工具 + 基础默认工具集（Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash）
	// 资产覆盖度功能关闭时剔除 add_task_scope/list_untested_assets（不入 prompt）。
	base := append(tsx.DropCoverageTools(tsx.MainAgentTools()), actool.DefaultTools()...)
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts)})
	tools, def, cleanup := AugmentTools(ctx, "mainagent", base)
	defer cleanup()
	tools = append(tools, newBLADEWebFetch(m.proxySnapshot, proxyCA, taskID))
	ws := resolveWebSearchOpts(m.webSearch, m.webSearchFn)
	if ws.Enabled {
		tools = append(tools, NewWebSearchToolWithResolver(func() WebSearchOpts {
			return resolveWebSearchOpts(m.webSearch, m.webSearchFn)
		}))
	}
	mergeDeferred(&def, deferMainTools(tools))
	// 本任务的工作目录 <workDir>/tasks/<taskID>，先建好。
	mainDir := ensureRunDir(m.workDir, taskID, 0)
	tsx.SetRunDir(mainDir)
	tsx.SetTaskRoot(mainDir)
	ctx = intercept.WithReviewWorkingDirectory(ctx, mainDir)
	staticSys, dynamicSys := mainAgentSystemParts(goal, m.workDir, mainDir)
	if TaskMobileInfo != nil {
		if mobSummary, hasApp, hasDev := TaskMobileInfo(taskID); hasApp || hasDev {
			dynamicSys += mobilePlannerContextBlock(mobSummary, hasDev)
		}
	}
	system, boundary := deferredSystemWithDynamic(staticSys, def, dynamicSys)
	mainCacheKey := MainPromptCacheKey(ts.ID())
	ctx = llmpool.WithCacheAffinity(ctx, mainCacheKey)
	opts := agentcore.Options{
		Provider:                m.prov,
		SystemPrompt:            system,
		DynamicBoundary:         boundary,
		Tools:                   tools,
		DeferredTools:           def.Deferred,
		UnlockSet:               def.Unlock,
		PermissionMode:          permission.ModeBypass,
		EnableWebFetch:          false, // BLADE-owned WebFetch（带任务拟真 UA + 记录代理 + CA 校验）挂在 Tools 里
		OmitCurrentDateReminder: true,
		PromptCacheKey:          mainCacheKey,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:          false, // BLADE-owned web_search（含 Brave HTML 回退）挂在 Tools 里
		WebSearchBackend:         ws.Backend,
		BraveSearchAPIKey:        ws.BraveKey,
		TavilySearchAPIKey:       ws.TavilyKey,
		DeepSeekSearchBaseURL:    ws.DeepSeekBaseURL,
		DeepSeekSearchHeaders:    ws.Headers,
		CommandCodeSearchBaseURL: ws.CommandCodeBaseURL,
		CommandCodeSearchAPIKey:  ws.CommandCodeAPIKey,
		DeepSeekSearchAPIKey:     ws.DeepSeekAPIKey,
		DeepSeekSearchModel:      ws.DeepSeekModel,
		WebSearchProxy:           ws.Proxy,
		// Bash 子命令默认走代理+信任 CA。每次工具调用现取（出口可能在 run 中途
		// 恢复/切换），不把启动瞬间的快照冻结整轮。
		BashEnvFunc: func() []string {
			addr, ca := m.proxySnapshot()
			return append(proxyEnv(addr, ca), TaskSubprocessEnv(mainDir, taskID)...)
		},
		WorkingDir:         mainDir, // 本任务工作目录 <workDir>/tasks/<taskID>
		ToolOutputDir:      cmdOutDir(mainDir),
		MaxToolOutputChars: maxToolOutputChars(),
		TaskOutputDir:      taskOutDir(mainDir),
		MaxTurns:           m.maxTurns,            // 0 = unlimited (configurable in agent management)
		Todos:              actool.NewTodoStore(), // 会话级临时待办（TodoWrite），纯规划用，退出即丢
		// 命中预算(步数)→ SDK 跑收尾:向用户输出一句进展总结。Prompt 与收尾轮数可后台编辑(默认 10 轮)。
		Settlement:   wrapupSettlement("mainagent", nil),
		NonStreaming: m.nonStreaming(), // 该 profile 选非流式时走 Provider.Complete
		MaxTokens:    m.maxTokens(),    // 0 = 不发上限,由服务端默认值决定
	}
	m.cacheOpts.apply(&opts)
	var innerHooks harness.HookRunner
	if h := m.guardHooks(); h != nil {
		innerHooks = h
	}
	if m.hasHumanSteerHook() || innerHooks != nil {
		tid := taskID
		opts.Hooks = humanSteerHooks{
			inner:  innerHooks,
			drain:  func() (string, bool) { return m.popHumanSteer(tid) },
			format: formatMainAgentHumanSteer,
		}
	}
	if m.tx != nil { // persist raw human↔AI conversation; one accumulating file per segment
		opts.Transcript = m.tx
		// Segment 0 keeps the legacy "exp%d-main" name so existing transcripts still
		// load; each new session (seg>=1) gets its own file for a clean context.
		opts.SessionID = MainSessionID(ts.ID(), mainSeg)
	}
	// 实验功能:开启后由 noa 接管上下文压缩(归档集中在 <workDir>/noa/<SessionID> 下,持久)。
	// session id 与 transcript 同规则(分段感知),使归档与恢复对齐。
	// 与 transcript 同一个 SessionID（同一规则、同一分段）：恢复历史与 noa 归档
	// 永远指向同一次会话，不会一套分段落一套不分段。
	noaSession := MainSessionID(ts.ID(), mainSeg)
	win := m.compactionWindow()
	noaSt := enableNoa(&opts, m.noaEnabledFn, m.workDir, noaSession, win, noaWarn(noaSession))
	// P14 领域上下文：主 agent 与人的长对话最容易被压缩吃掉"人说过什么"——领域摘要模板
	// 强制逐字保留所有用户消息，常驻索引另外带上目标/约束/图状态。
	var compactionOverride []CompactionLLM
	if m.compactionLLM != nil {
		if c, ok := m.compactionLLM(); ok {
			compactionOverride = append(compactionOverride, c)
		}
	}
	InstallContextManagerDynamic(&opts, win, m.maxTokens(), mainDir, func(compacted bool) string {
		return BuildContextIndex(ContextIndexVars{Store: ts, CompanyLines: tsx.companyKnowledgeLines(), PlaybookLines: tsx.playbookLines(), CVELines: tsx.cveLines(), HasOverview: true, Uncompacted: !compacted, StabilizeClock: true})
	}, compactionOverride...)
	attachNoaState(opts.Compactor, noaSt)
	ctx = attachSideCapture(ctx, &opts)
	s := agentcore.NewSession(opts)
	defer s.Close()
	// reload the prior conversation from the transcript so the agent has context
	// across turns (each Chat is a fresh session; without this it can't see earlier
	// messages). First turn: no file yet → Resume loads nothing and proceeds.
	if m.tx != nil {
		_ = s.Resume(opts.SessionID)
	}
	// C2: this session is fresh each turn; re-unlock skill-gated MCPs from prior
	// Skill() calls in the reloaded history so revealed tools stay callable.
	seedUnlockFromHistory(s.Messages(), def.UnlockSkill)
	text, _, err := captureRunSession(ctx, s, message, func(r db.Activity) {
		if emit != nil {
			r.Worker = "mainagent"
			emit(r)
		}
	})
	return text, err
}
