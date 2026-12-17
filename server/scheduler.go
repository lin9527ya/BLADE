package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

// Scheduler drives P3 triggers: on each tick it fires due interval triggers and
// scans for new findings / newly-met goals (any task) to fire event triggers.
// Each fire enqueues a NEW conversation on the agent's per-agent trigger queue
// (StartTriggeredRun): fires for the same agent run one at a time in FIFO order,
// distinct agents still run concurrently. State is persisted (per-trigger last_fire
// + finding watermark + fired-goal set) so a restart resumes without double-firing.
// Triggers only attach to CUSTOM agents.
type Scheduler struct {
	s    *Server
	pg   *db.DB
	tick time.Duration
	// lastEmptyReportPatrol throttles the opt-in empty-report scan.
	lastEmptyReportPatrol time.Time
	enqueueTimeout        func(*db.AgentTrigger, db.TaskTimeoutEvent, string) bool
	// startTriggered 供收尾补扫测试注入；nil 时走 Server.StartTriggeredRun。
	startTriggered func(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) bool
}

const (
	schedKeyLastFinding    = "last_finding_id"    // watermark: max finding node id fired for
	schedKeyFiredGoals     = "fired_goals"        // JSON array of goal node ids already fired
	schedKeyLastToolCall   = "last_toolcall_id"   // watermark: max activity id fired for tool call
	schedKeyLastTaskCreate = "last_taskcreate_id" // watermark: max task id fired for task create
	// 攻击链续跳提醒独立水位：不依赖是否配置了自定义触发器。
	schedKeyLastAttackChainFinding = "last_attack_chain_finding_id"
	// 收尾补扫已处理集合：JSON array of "taskID:completedAtUnix"。
	schedKeyPlaybookEndFired = "playbook_end_fired"
)

func newScheduler(s *Server) *Scheduler {
	return &Scheduler{s: s, pg: s.m.pg, tick: 5 * time.Second}
}

// Run loops until ctx is done, ticking the scheduler. Started once from server New.
func (sc *Scheduler) Run(ctx context.Context) {
	if sc.pg == nil {
		return
	}
	sc.init()
	t := time.NewTicker(sc.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sc.tickOnce(ctx)
		}
	}
}

// tickOnce 是一个 tick 的全部动作。抽出来是为了**可测**：Run 里的 5 秒 ticker 让
// "停机时这一 tick 到底做了什么"没法断言，而这里正是 P35 那两条守卫生效的地方。
func (sc *Scheduler) tickOnce(ctx context.Context) {
	// 停机开关 / 作业时间窗（P35）排在补位**之前**：到点或停机时先把在跑的任务停下来，
	// 再谈补位——顺序反了的话，这一 tick 会先把排队任务放起来、下一 tick 才停。
	sc.s.enforceScopeEnforcement()
	// 停止状态下**不起任何新工作**：不补位、不触发 agent、不跑计划任务。
	//
	// 计划任务与触发器都是"开始动手"。停着的时候放它们起来，只会堆出一串跑不动的东西
	// （一个 5 分钟一次的计划任务，停一小时就是十二条排队任务），而水位不推进，
	// 解除后该触发的一次性补上——与 P22「停机期间错过的次数不追补」同一口径。
	if sc.s.safetyAdmissionBlocked() {
		return
	}
	sc.s.reconcileConcurrency()      // 并发上限:有空位就把排队任务补位启动
	sc.tickAttackChainContinuation() // 新 high/critical finding 的非强制下一跳提醒
	sc.step()
	sc.firePlaybookTerminalDistill() // 终态且无 met goal 的任务：收尾补扫部分技巧
	sc.tickEmptyReportPatrol()       // 可选：已确认但无详细报告的 finding 派 reporter 补写
	sc.runDueSchedules(ctx)          // P22 计划任务:到点按规格建任务(CAS 抢跑,不重复)
}

// init seeds the watermarks on first run so pre-existing findings/goals don't all
// fire at once — only events created AFTER the scheduler first starts count.
// setWatermark 记录水位，**失败时留下痕迹**。
//
// 水位写不进去，下一 tick 会把同一批事件再触发一次——重复建任务、重复复测。此前这些
// 写入全是 `_ =`，失败完全无声，只能靠"怎么多了一个任务"去倒推。
func (sc *Scheduler) setWatermark(key string, maxID int64) {
	if err := sc.pg.SetSchedState(key, strconv.FormatInt(maxID, 10)); err != nil {
		log.Printf("[scheduler] 记录水位 %s=%d 失败: %v（下一 tick 可能重复触发）", key, maxID, err)
	}
}

func (sc *Scheduler) init() {
	if sc.mustState(schedKeyLastFinding) == "" {
		var maxID int64
		if evs, err := sc.pg.NewFindingsSince(0); err == nil {
			for _, e := range evs {
				if e.NodeID > maxID {
					maxID = e.NodeID
				}
			}
		}
		sc.setWatermark(schedKeyLastFinding, maxID)
	}
	if sc.mustState(schedKeyFiredGoals) == "" {
		set := map[int64]bool{}
		if evs, err := sc.pg.MetGoals(); err == nil {
			for _, e := range evs {
				set[e.NodeID] = true
			}
		}
		sc.saveFiredGoalSet(set)
	}
	if sc.mustState(schedKeyLastAttackChainFinding) == "" {
		var maxID int64
		if evs, err := sc.pg.NewFindingsSince(0); err == nil {
			for _, e := range evs {
				if e.NodeID > maxID {
					maxID = e.NodeID
				}
			}
		}
		sc.setWatermark(schedKeyLastAttackChainFinding, maxID)
	}
	if sc.mustState(schedKeyLastToolCall) == "" {
		var maxID int64
		if evs, err := sc.pg.NewToolCallsSince(0); err == nil {
			for _, e := range evs {
				if e.NodeID > maxID {
					maxID = e.NodeID
				}
			}
		}
		sc.setWatermark(schedKeyLastToolCall, maxID)
	}
	if sc.mustState(schedKeyLastTaskCreate) == "" {
		var maxID int64
		if evs, err := sc.pg.NewTasksSince(0); err == nil {
			for _, e := range evs {
				if e.NodeID > maxID {
					maxID = e.NodeID
				}
			}
		}
		sc.setWatermark(schedKeyLastTaskCreate, maxID)
	}
	if sc.mustState(schedKeyPlaybookEndFired) == "" {
		// 升级不追补历史终态任务（手动沉淀入口仍可用）：只把当前已存在的记为已见。
		set := map[string]bool{}
		if evs, err := sc.pg.TerminalTasksForPlaybookSweep(); err == nil {
			for _, e := range evs {
				set[playbookEndKey(e.TaskID, e.CompletedAt)] = true
			}
		}
		sc.savePlaybookEndFiredSet(set)
	}
}

func (sc *Scheduler) step() {
	triggers, err := sc.pg.ListEnabledTriggers()
	if err != nil {
		return
	}
	if len(triggers) == 0 {
		if !sc.s.safetyAdmissionBlocked() {
			sc.fireTaskTimeouts(nil)
		}
		return
	}
	// 每个「开始新工作」的入口前都**就近复查**一次停机开关 / 作业时间窗。
	// tickOnce 开头查过一次，但一个 tick 本身要跑一会儿（补位、读触发器、逐个 fire），
	// 中途开关被打开时必须立刻停手——否则会出现「开关已经打开、这一 tick 仍又起一批
	// 工作」。P35 的「停机期间不该建任务」偶发失败就是撞在这个窗口上。
	for _, fire := range []func([]*db.AgentTrigger){
		sc.fireIntervals,
		sc.fireFindings,
		sc.fireGoals,
		sc.fireTaskTimeouts,
		sc.fireToolCalls,
		sc.fireTaskCreates,
	} {
		if sc.s.safetyAdmissionBlocked() {
			return
		}
		fire(triggers)
	}
}

// fireIntervals fires triggers whose interval has elapsed since last_fire.
func (sc *Scheduler) fireIntervals(triggers []*db.AgentTrigger) {
	now := time.Now()
	for _, tr := range triggers {
		if tr.IntervalSec <= 0 {
			continue
		}
		due := tr.LastFire == nil || now.Sub(*tr.LastFire) >= time.Duration(tr.IntervalSec)*time.Second
		if !due {
			continue
		}
		_ = sc.pg.TouchTriggerFire(tr.ID)
		ctx := "\n\n【本次为定时触发】" + now.Format(" 2006-01-02 15:04:05 MST")
		sc.s.StartTriggeredRun(tr.AgentKey, fmt.Sprintf("定时触发 · %s", now.Format("15:04")), tr.IntervalMessage+ctx, 0, false, "", "")
	}
}

// autoRetestMinSeverity is the lowest finding severity that gets an automatic
// independent retest. Low/info findings are noise: retesting them burns an LLM
// conversation each and rarely changes a goal. Medium+ is where a confirmation
// actually decides whether a goal can be proven.
func autoRetestMinSeverity(sev string) bool {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical", "high", "medium":
		return true
	}
	return false
}

// startAutoRetests launches one retester conversation per new finding when the
// agent_auto_retest setting is on, and only for medium severity and above.
// Failures are logged and skipped — an auto retest must never break the
// scheduler tick.
func (sc *Scheduler) startAutoRetests(events []db.TaskEvent) {
	a, err := sc.pg.GetAgentByKey(db.FindingRetestAgentKey)
	if err != nil || a == nil || !a.Enabled {
		return
	}
	for _, e := range events {
		if !autoRetestMinSeverity(e.Severity) {
			continue
		}
		meta, err := sc.pg.FindingMetaByNodeID(e.TaskID)
		if err != nil {
			continue
		}
		m, ok := meta[e.NodeID]
		if !ok || m.ID <= 0 {
			continue
		}
		retest, conv, created, err := sc.pg.CreateFindingRetest(context.Background(), m.ID, "自动复测：接收新漏洞时独立复核（设置 agent_auto_retest 可关闭）")
		if err != nil || !created {
			log.Printf("[auto-retest] finding=%d: %v (created=%v)", m.ID, err, created)
			continue
		}
		busyKey := sc.s.convBusyKey(conv.ID)
		sc.s.chatRuns.mu.Lock()
		sc.s.chatRuns.busy[busyKey] = true
		sc.s.chatRuns.mu.Unlock()
		sc.s.runConversation(conv, retest.InitialMessage(), busyKey)
		log.Printf("[auto-retest] finding=%d 已启动独立复测会话 conv=%d", m.ID, conv.ID)
	}
}

// fireFindings fires on_finding triggers for findings above the persisted
// watermark (monotonic node id → no double-fire across restarts).
func (sc *Scheduler) fireFindings(triggers []*db.AgentTrigger) {
	var want []*db.AgentTrigger
	for _, tr := range triggers {
		if tr.OnFinding {
			want = append(want, tr)
		}
	}
	last, _ := strconv.ParseInt(sc.mustState(schedKeyLastFinding), 10, 64)
	events, err := sc.pg.NewFindingsSince(last)
	if err != nil || len(events) == 0 {
		return
	}
	// 自动复测（Observer）：开关开启时为每个新 finding 启动独立复测会话
	// （复用 retester 话路：CreateFindingRetest + 会话运行）。默认关——
	// 每个 finding 都会产生一次独立 LLM 复测开销。
	if sc.pg.GetBool(settingAutoRetest, false) {
		sc.startAutoRetests(events)
	}
	// Advance the watermark whether or not any on_finding trigger is active: a
	// finding fires only for triggers live at the moment it appears. Otherwise a
	// trigger enabled later would replay the entire historical backlog at once.
	maxID := last
	for _, e := range events {
		if e.NodeID > maxID {
			maxID = e.NodeID
		}
		if len(want) == 0 {
			continue
		}
		msgCtx := fmt.Sprintf("\n\n【本次由任务发现 finding 触发】\n发现: [%s/%s] %s",
			e.VulnClass, e.Severity, e.Summary)
		for _, tr := range want {
			sc.s.StartTriggeredRun(tr.AgentKey, fmt.Sprintf("finding 触发 · task#%d", e.TaskID), tr.FindingMessage+msgCtx, e.TaskID, true, e.TaskDesc, e.TaskGoal)
		}
	}
	sc.setWatermark(schedKeyLastFinding, maxID)
}

// fireGoals fires on_goal_met triggers for met goals not yet in the fired set.
func (sc *Scheduler) fireGoals(triggers []*db.AgentTrigger) {
	var want []*db.AgentTrigger
	for _, tr := range triggers {
		if tr.OnGoalMet {
			want = append(want, tr)
		}
	}
	events, err := sc.pg.MetGoals()
	if err != nil || len(events) == 0 {
		return
	}
	// Mark goals as consumed whether or not a trigger is active, so enabling an
	// on_goal_met trigger later doesn't replay every already-met goal.
	fired := sc.firedGoalSet()
	changed := false
	for _, e := range events {
		if fired[e.NodeID] {
			continue
		}
		fired[e.NodeID] = true
		changed = true
		if len(want) == 0 {
			continue
		}
		msgCtx := fmt.Sprintf("\n\n【本次由任务完成目标触发】\n达成目标: %s", e.Summary)
		for _, tr := range want {
			sc.s.StartTriggeredRun(tr.AgentKey, fmt.Sprintf("目标触发 · task#%d", e.TaskID), tr.GoalMessage+msgCtx, e.TaskID, true, e.TaskDesc, e.TaskGoal)
		}
	}
	if changed {
		sc.saveFiredGoalSet(fired)
	}
}

// Each timeout transition has durable consumption and a short lease. Dispatch
// is at-least-once across a crash between in-memory enqueue and the DB ack;
// successfully acknowledged targets are not repeated on partial retries.
func (sc *Scheduler) fireTaskTimeouts(triggers []*db.AgentTrigger) {
	ctx := sc.s.ctx
	var want []*db.AgentTrigger
	for _, tr := range triggers {
		if tr.OnTaskTimeout {
			want = append(want, tr)
		}
	}
	events, err := sc.pg.ClaimTaskTimeoutEvents(ctx, 50)
	if err != nil {
		log.Printf("[trigger] 读取超时事件失败: %v", err)
		return
	}
	for _, e := range events {
		sc.dispatchTaskTimeoutEvent(ctx, e, want)
	}
}

func (sc *Scheduler) dispatchTaskTimeoutEvent(ctx context.Context, e db.TaskTimeoutEvent, want []*db.AgentTrigger) {

	complete := true
	for _, tr := range want {
		if !e.Live {
			break
		}
		delivered := false
		for _, id := range e.DeliveredTriggerIDs {
			if id == tr.ID {
				delivered = true
				break
			}
		}
		if delivered {
			continue
		}
		if sc.s.safetyAdmissionBlocked() {
			complete = false
			break
		}
		renewed, err := sc.pg.RenewTaskTimeoutEvent(ctx, e)
		if err != nil || !renewed {
			complete = false
			break
		}
		msg := fmt.Sprintf("\n\n【本次由任务超时事件 #%d 触发，发生于 %s；当前任务状态可能已变化，请核验；重试时按事件编号避免重复处理】", e.ID, e.At.Format(time.RFC3339))
		queued := false
		if sc.enqueueTimeout != nil {
			queued = sc.enqueueTimeout(tr, e, msg)
		} else {
			queued = sc.s.StartTriggeredRun(tr.AgentKey, fmt.Sprintf("超时触发 · task#%d", e.TaskID), tr.TaskTimeoutMessage+msg, e.TaskID, true, e.Description, e.Goal)
		}
		if !queued {
			complete = false
			break
		}
		ok, err := sc.pg.AckTaskTimeoutTrigger(ctx, e, tr.ID)
		if err != nil || !ok {
			log.Printf("[trigger] 超时事件 #%d/触发器 #%d 已入队但确认失败，重试可能重复: %v", e.ID, tr.ID, err)
			complete = false
			break
		}
	}
	if err := sc.pg.FinishTaskTimeoutEvent(ctx, e, complete); err != nil {
		log.Printf("[trigger] 超时事件 #%d 消费确认失败: %v", e.ID, err)
	}
}

// fireTaskCreates fires on_task_create triggers for tasks newly created above the
// persisted watermark (task id → no double-fire across restarts).
func (sc *Scheduler) fireTaskCreates(triggers []*db.AgentTrigger) {
	var want []*db.AgentTrigger
	for _, tr := range triggers {
		if tr.OnTaskCreate {
			want = append(want, tr)
		}
	}
	last, _ := strconv.ParseInt(sc.mustState(schedKeyLastTaskCreate), 10, 64)
	events, err := sc.pg.NewTasksSince(last)
	if err != nil || len(events) == 0 {
		return
	}
	// Advance the watermark even with no active trigger — see fireFindings.
	maxID := last
	for _, e := range events {
		if e.NodeID > maxID {
			maxID = e.NodeID
		}
		if len(want) == 0 {
			continue
		}
		msgCtx := "\n\n【本次由任务创建触发】"
		for _, tr := range want {
			sc.s.StartTriggeredRun(tr.AgentKey, fmt.Sprintf("任务创建触发 · task#%d", e.TaskID), tr.TaskCreateMessage+msgCtx, e.TaskID, true, e.TaskDesc, e.TaskGoal)
		}
	}
	sc.setWatermark(schedKeyLastTaskCreate, maxID)
}

// fireToolCalls fires on_tool_call triggers for tool calls (tool_result rows) above
// the persisted watermark whose tool name is in the trigger's selected set. The fire
// message carries the task id/desc/goal + tool name + (truncated) input & output.
func (sc *Scheduler) fireToolCalls(triggers []*db.AgentTrigger) {
	var want []*db.AgentTrigger
	for _, tr := range triggers {
		if tr.OnToolCall && len(tr.ToolNames) > 0 {
			want = append(want, tr)
		}
	}
	last, _ := strconv.ParseInt(sc.mustState(schedKeyLastToolCall), 10, 64)
	events, err := sc.pg.NewToolCallsSince(last)
	if err != nil || len(events) == 0 {
		return
	}
	// Advance the watermark even with no active trigger — see fireFindings.
	maxID := last
	for _, e := range events {
		if e.NodeID > maxID {
			maxID = e.NodeID
		}
		if len(want) == 0 {
			continue
		}
		// A failed finding write has no committed finding to report. Keep other
		// tool-error triggers available for user-defined automation.
		if e.ToolIsErr && (e.Tool == "report_finding" || e.Tool == "record_technique" || e.Tool == "abandon_goal") {
			continue
		}
		errTag := ""
		if e.ToolIsErr {
			errTag = "[error] "
		}
		msgCtx := fmt.Sprintf("\n\n【本次由工具调用触发】\n工具: %s\n入参: %s\n返回: %s%s",
			e.Tool, trunc(e.ToolInput, 1500), errTag, trunc(e.ToolOutput, 1500))
		for _, tr := range want {
			if !containsFold(tr.ToolNames, e.Tool) {
				continue
			}
			sc.s.StartTriggeredRun(tr.AgentKey, fmt.Sprintf("工具触发 · %s · task#%d", e.Tool, e.TaskID), tr.ToolCallMessage+msgCtx, e.TaskID, true, e.TaskDesc, e.TaskGoal)
		}
	}
	sc.setWatermark(schedKeyLastToolCall, maxID)
}

// containsFold reports whether name is in set (case-insensitive).
func containsFold(set []string, name string) bool {
	for _, s := range set {
		if strings.EqualFold(s, name) {
			return true
		}
	}
	return false
}

// trunc caps s to max runes, appending an ellipsis + original length when cut.
func trunc(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + fmt.Sprintf("…(已截断,共 %d 字)", len(r))
}

func (sc *Scheduler) mustState(key string) string {
	v, _ := sc.pg.GetSchedState(key)
	return v
}

func playbookEndKey(taskID int64, completedAt time.Time) string {
	return fmt.Sprintf("%d:%d", taskID, completedAt.Unix())
}

func (sc *Scheduler) playbookEndFiredSet() map[string]bool {
	out := map[string]bool{}
	raw := sc.mustState(schedKeyPlaybookEndFired)
	if raw == "" {
		return out
	}
	var keys []string
	if json.Unmarshal([]byte(raw), &keys) == nil {
		for _, k := range keys {
			out[k] = true
		}
	}
	return out
}

func (sc *Scheduler) savePlaybookEndFiredSet(set map[string]bool) {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b, _ := json.Marshal(keys)
	if err := sc.pg.SetSchedState(schedKeyPlaybookEndFired, string(b)); err != nil {
		log.Printf("[scheduler] save playbook end fired set failed: %v", err)
	}
}

// firePlaybookTerminalDistill 是内部收尾补扫：任务进入终态（done/failed/timeout/
// policy_blocked）且没有任何 goal met（未达成目标/部分完成）时，自动唤起 playbook
// agent 复盘并沉淀可复用技巧（已验证的完整链路仍写 exploit）。每个终态只触发一次，
// 重启不重放；playbook agent 被删除/停用时标记已见但不启动（手动按钮仍可补沉淀）。
func (sc *Scheduler) firePlaybookTerminalDistill() {
	if sc == nil || sc.pg == nil || sc.s == nil || sc.s.safetyAdmissionBlocked() {
		return
	}
	events, err := sc.pg.TerminalTasksForPlaybookSweep()
	if err != nil || len(events) == 0 {
		return
	}
	a, aerr := sc.pg.GetAgentByKey("playbook")
	agentReady := aerr == nil && a != nil && a.Enabled
	set := sc.playbookEndFiredSet()
	changed := false
	for _, e := range events {
		key := playbookEndKey(e.TaskID, e.CompletedAt)
		if set[key] {
			continue
		}
		if !agentReady {
			set[key] = true // 尊重删除/停用：不堆积历史，重新启用后不补跑
			changed = true
			continue
		}
		msg := playbookEndMessage + fmt.Sprintf("\n\n【本次由任务收尾补扫触发】\n任务状态: %s\n任务描述: %s\n任务目标: %s",
			e.Status, e.Description, e.Goal)
		title := fmt.Sprintf("收尾补扫 · task#%d(%s)", e.TaskID, e.Status)
		start := sc.startTriggered
		if start == nil {
			start = sc.s.StartTriggeredRun
		}
		if start("playbook", title, msg, e.TaskID, true, e.Description, e.Goal) {
			set[key] = true
			changed = true
		}
	}
	if changed {
		sc.savePlaybookEndFiredSet(set)
	}
}

func (sc *Scheduler) firedGoalSet() map[int64]bool {
	out := map[int64]bool{}
	raw := sc.mustState(schedKeyFiredGoals)
	if raw == "" {
		return out
	}
	var ids []int64
	if json.Unmarshal([]byte(raw), &ids) == nil {
		for _, id := range ids {
			out[id] = true
		}
	}
	return out
}

func (sc *Scheduler) saveFiredGoalSet(set map[int64]bool) {
	ids := make([]int64, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	b, _ := json.Marshal(ids)
	if err := sc.pg.SetSchedState(schedKeyFiredGoals, string(b)); err != nil {
		log.Printf("[scheduler] save fired goals failed: %v", err)
	}
}
