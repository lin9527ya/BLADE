// 任务生命周期：增删改查、覆盖、范围、复跑。
// 从 server.go 拆出：纯搬运，零行为变化。
package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{}
	out["engine_mode"] = "idle"              // spec enum; overridden below when a task is active
	out["llm_configured"] = s.engine.Ready() // is an LLM provider installed at all
	if tr := s.m.Traffic(); tr != nil {
		c, _ := tr.Count()
		out["traffic"] = c
		out["traffic_enabled"] = true
	}
	if counts, err := s.m.Assets().CountsByType(); err == nil {
		total := 0
		for _, n := range counts {
			total += n
		}
		out["assets"] = total
		out["asset_counts"] = counts
	}

	// resolve the task: explicit ?task=<id> binds to that task (so a detail view
	// never silently follows a globally-changed active task); empty = active.
	taskParam := r.URL.Query().Get("task")
	t := s.m.ResolveTask(taskParam)
	if t == nil {
		if taskParam != "" && taskParam != "active" {
			writeErr(w, 404, "task not found")
			return
		}
		writeJSONETag(w, r, 200, out) // no task selected: only global fields
		return
	}
	out["llm_configured"] = s.engine.ReadyFor(t)

	st, _ := t.Store.Stats()
	out["exploration"] = st
	// 意图分状态计数与「可领」数：列表接口有行数上限，页面上的待领/执行中/被拦
	// 必须用这里的精确值，否则任务一长就把窗口长度当总数。
	intentStates := map[string]int{}
	if states, err := t.Store.CountIntentStates(); err == nil {
		intentStates = states
		out["intent_states"] = states
	}
	if n, err := t.Store.CountClaimableIntents(); err == nil {
		out["claimable_intents"] = n
	}
	// 依赖阻塞（strict 前置仍活跃）与 state=blocked 不是一回事：前者是排队等前置，
	// 后者是执行失败/被拦。UI 分开展示，避免把“等前置”误读成“坏了”。
	if snap, err := t.Store.IntentDispatchSnapshot(); err == nil {
		out["blocked_open_intents"] = snap.Blocked
		out["strict_blocked_intents"] = snap.Blocked
		// 自动打法验证独立队列：与普通探索分开暴露占用槽位/待验证数量。
		out["explore_claimable_intents"] = snap.ExploreClaimable
		out["validation_open_intents"] = snap.ValidationOpen
		out["validation_claimable_intents"] = snap.ValidationClaimable
		out["validation_running_intents"] = snap.ValidationRunning
		out["validation_concurrency_cap"] = db.PlaybookValidationConcurrencyCap(s.engine.taskConcurrencyLimit(t))
		if states, serr := t.Store.PlaybookValidationIntentStates(); serr == nil && len(states) > 0 {
			out["playbook_validation_intent_states"] = states
		}
		if snap.Blocked > 0 {
			if blocked, berr := t.Store.ListBlockedOpenIntents(20); berr == nil {
				out["blocked_intents"] = blocked
			}
		}
	}

	// 遗留物（P43）：我们留在目标上、还没清理的东西。任务页据此给一条内联提示——
	// 这是任务收尾前最该被看见的一个数（没清掉的 webshell 就是留在客户系统上的后门）。
	//
	// active 与 unknown **分开给**：unknown 是"没去确认还在不在"，把它并进未清理会
	// 把"我们不知道"说成"我们确认它还留着"（同检测三态的纪律）。
	if states, err := t.Store.CountKindStates(db.KindArtifact); err == nil {
		total := 0
		for _, n := range states {
			total += n
		}
		out["artifacts_total"] = total
		out["artifacts_uncleaned"] = states[db.StateArtifactActive]
		out["artifacts_unknown"] = states[db.StateArtifactUnknown]
	}

	// per-task running state + heartbeat (distinct from "LLM configured").
	inFlight := intentStates["running"]
	goalsMet, goalsTotal := 0, 0
	if states, err := t.Store.CountKindStates(db.KindGoal); err == nil {
		goalsMet = states["met"]
		for _, n := range states {
			goalsTotal += n
		}
	}
	last := s.engine.LastActivity(t.ID)
	paused := s.engine.IsPaused(t.ID)
	activeCalls := s.engine.ActiveLLMCalls(t.ID)
	running := s.engine.ReadyFor(t) && s.engine.Started(t.ID) && !paused
	// A live event-driven engine with no work is healthy idle. Only a persisted
	// running intent without any corresponding LLM call can be considered stalled.
	stalled := running && activeCalls == 0 && inFlight > 0 && last > 0 && time.Now().Unix()-last > 120

	// engine_mode follows the spec enum (exploring|paused|stalled|idle).
	engineMode := "idle"
	switch {
	case paused:
		engineMode = "paused"
	case stalled:
		engineMode = "stalled"
	case running && activeCalls > 0:
		engineMode = "exploring"
	}
	out["engine_mode"] = engineMode

	out["active_task"] = map[string]any{
		"id": t.ID, "description": t.Description, "goal": t.Goal,
		"running":       running,
		"paused":        paused,
		"engine_mode":   engineMode,
		"in_flight":     inFlight,
		"llm_in_flight": activeCalls,
		"last_activity": last,
		"stalled":       stalled,
		"goals_total":   goalsTotal,
		"goals_met":     goalsMet,
	}
	writeJSONETag(w, r, 200, out)
}

// taskListQuery 是任务列表的服务端过滤/排序/分页参数。
//
// 与前端原来的客户端过滤排序保持一致（字段、状态优先级、置顶规则），
// 区别只是在这里一次算完，只回当页任务与其指标。
type taskListQuery struct {
	Page     int // 1-based；0 = 不分页（CSV 导出等内部调用）
	Size     int
	Text     string // 小写包含匹配 name/category/description/goal/id
	Status   string // "" / "all" = 全部
	Category string // "" / "all" / "uncategorized" / 数字 id
	Sort     string // id|created|duration|status
	Dir      string // asc|desc
}

// taskStatusRank 必须与前端 STATUS_OPTIONS 的顺序一致：筛选项与排序都按这张表。
var taskStatusRank = map[string]int{
	"created": 0, "queued": 1, "running": 2, "paused": 3,
	"done": 4, "failed": 5, "timeout": 6, "policy_blocked": 7,
}

func parseTaskListQuery(r *http.Request) taskListQuery {
	q := r.URL.Query()
	out := taskListQuery{
		Text:     strings.ToLower(strings.TrimSpace(q.Get("q"))),
		Status:   strings.TrimSpace(q.Get("status")),
		Category: strings.TrimSpace(q.Get("category")),
		Sort:     strings.TrimSpace(q.Get("sort")),
		Dir:      strings.ToLower(strings.TrimSpace(q.Get("dir"))),
	}
	// page/size 都不给 = 旧的全量行为（CSV 导出、内部调用）。
	if !q.Has("page") && !q.Has("size") {
		return out
	}
	out.Page = atoiDefault(q.Get("page"), 1)
	out.Size = atoiDefault(q.Get("size"), 20)
	if out.Page < 1 {
		out.Page = 1
	}
	if out.Size < 1 {
		out.Size = 20
	}
	if out.Size > 200 {
		out.Size = 200
	}
	switch out.Sort {
	case "id", "created", "duration", "status":
	default:
		out.Sort = "id"
	}
	if out.Dir != "asc" {
		out.Dir = "desc"
	}
	return out
}

// filterAndSortTasks 按前端同一套规则过滤排序：置顶优先 → 排序字段 → id 兜底。
func (s *Server) filterAndSortTasks(ctx context.Context, list []*Task, q taskListQuery, now int64) []*Task {
	statuses := make(map[string]string, len(list))
	// duration 排序要"最后活动"兜底（未完成且非运行中的任务）。只在需要时查一次，
	// 避免每轮列表都做这张表的额外聚合。
	var lastActivity map[int64]int64
	if q.Sort == "duration" {
		lastActivity = s.cachedLastActivity(ctx)
	}
	filtered := make([]*Task, 0, len(list))
	for _, t := range list {
		status := s.resolvedTaskStatus(t)
		statuses[t.ID] = status
		if q.Status != "" && q.Status != "all" && status != q.Status {
			continue
		}
		switch q.Category {
		case "", "all":
		case "uncategorized":
			if t.CategoryID != nil {
				continue
			}
		default:
			if t.CategoryID == nil || strconv.FormatInt(*t.CategoryID, 10) != q.Category {
				continue
			}
		}
		if q.Text != "" {
			haystack := strings.ToLower(t.Name + "\x00" + t.CategoryName + "\x00" + t.Description + "\x00" + t.Goal + "\x00" + t.ID)
			if !strings.Contains(haystack, q.Text) {
				continue
			}
		}
		filtered = append(filtered, t)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		aPinned, bPinned := a.PinnedAt > 0, b.PinnedAt > 0
		if aPinned != bPinned {
			return aPinned
		}
		if aPinned && a.PinnedAt != b.PinnedAt {
			return a.PinnedAt > b.PinnedAt
		}
		var compared int
		switch q.Sort {
		case "created":
			compared = cmpInt64(a.CreatedAt, b.CreatedAt)
		case "duration":
			compared = cmpInt64(taskDurationSec(a, statuses[a.ID], now, lastActivity[a.ExpID]), taskDurationSec(b, statuses[b.ID], now, lastActivity[b.ExpID]))
		case "status":
			compared = taskStatusRank[statuses[a.ID]] - taskStatusRank[statuses[b.ID]]
		default:
			compared = compareTaskIDs(a.ID, b.ID)
		}
		if compared != 0 {
			if q.Dir == "asc" {
				return compared < 0
			}
			return compared > 0
		}
		return compareTaskIDs(b.ID, a.ID) > 0
	})
	return filtered
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// compareTaskIDs 按数值比较任务 id（"10" > "9"）。任务 id 是数字串，直接按字符串
// 比较会得到 1,10,11,2 这种字典序；非数字脏数据回退到字符串比较，避免 panic。
func compareTaskIDs(a, b string) int {
	ai, aerr := strconv.ParseInt(a, 10, 64)
	bi, berr := strconv.ParseInt(b, 10, 64)
	if aerr == nil && berr == nil {
		return cmpInt64(ai, bi)
	}
	return strings.Compare(a, b)
}

// taskDurationSec 与前端 taskDuration 同口径：运行中算到 now，终态算到完成时间，
// 未完成且非运行中算到最后活动。
func taskDurationSec(t *Task, status string, now, lastActivity int64) int64 {
	start := t.CreatedAt
	if start <= 0 {
		return 0
	}
	end := t.CompletedAt
	switch {
	case status == "running":
		end = now
	case end <= 0:
		end = lastActivity
	}
	if end <= start {
		return 0
	}
	return end - start
}

// taskPageBounds checks the last page before multiplying, so even MaxInt input
// cannot overflow the slice bounds. The parser supplies positive page and size.
func taskPageBounds(total, page, size int) (int, int) {
	if total <= 0 || page < 1 || size < 1 {
		return 0, 0
	}
	if page-1 > (total-1)/size {
		return total, total
	}
	start := (page - 1) * size
	return start, start + min(size, total-start)
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	q := parseTaskListQuery(r)
	all := s.m.List()
	if q.Page == 0 {
		// 旧行为：全量（CSV 导出与内部调用依赖它）。
		writeJSONETag(w, r, 200, map[string]any{"tasks": s.taskDTOsFor(r.Context(), all), "active": s.activeTaskID()})
		return
	}
	filtered := s.filterAndSortTasks(r.Context(), all, q, time.Now().Unix())
	total := len(filtered)
	start, end := taskPageBounds(total, q.Page, q.Size)
	pageRows := filtered[start:end]
	dtos := s.taskDTOsFor(r.Context(), pageRows)
	writeJSONETag(w, r, 200, map[string]any{
		"tasks":    dtos,
		"active":   s.activeTaskID(),
		"total":    len(all),
		"filtered": total,
		"page":     q.Page,
		"size":     q.Size,
	})
}

// taskDTOsFor builds DTOs (with per-task metrics) for just these tasks.
// Shared by task detail, the paginated JSON list and the CSV export so they
// cannot report different metrics for the same task.
func (s *Server) taskDTOsFor(ctx context.Context, list []*Task) []TaskDTO {
	expIDs := make([]int64, 0, len(list))
	taskIDs := make([]int64, 0, len(list))
	for _, t := range list {
		expIDs = append(expIDs, t.ExpID)
		if id, err := strconv.ParseInt(t.ID, 10, 64); err == nil {
			taskIDs = append(taskIDs, id)
		}
	}
	metrics, _ := s.m.PG().TaskListMetricsForContext(ctx, expIDs)
	archiveBlockers, _ := s.m.PG().TaskArchiveBlockersForContext(ctx, taskIDs)
	dtos := make([]TaskDTO, 0, len(list))
	for _, t := range list {
		dto := taskDTO(t, s.resolvedTaskStatus(t))
		applyTaskArchiveBlocker(&dto, archiveBlockers)
		metric := metrics[t.ExpID]
		dto.Tokens = tokenTotalDTO(metric.Tokens)
		// prefer the live in-memory heartbeat (fresher) and fall back to the
		// persisted max activity time (survives restarts) for run-duration display.
		dto.LastActivity = metric.LastActivity
		if live := s.engine.LastActivity(t.ID); live > dto.LastActivity {
			dto.LastActivity = live
		}
		dto.GoalsTotal = metric.Goals.Total
		dto.GoalsMet = metric.Goals.Met
		dto.InFlight = metric.RunningIntents
		dto.Findings = FindingSeverityDTO{
			Critical: metric.Findings.Critical,
			High:     metric.Findings.High,
			Medium:   metric.Findings.Medium,
			Low:      metric.Findings.Low,
		}
		dtos = append(dtos, dto)
	}
	return dtos
}

func (s *Server) activeTaskID() string {
	if t := s.m.ActiveTask(); t != nil {
		return t.ID
	}
	return ""
}

// exportTasksCSV 把任务列表导成 CSV（Excel 直接可开：带 UTF-8 BOM）。
func (s *Server) exportTasksCSV(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tasks.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF}) // BOM：否则 Excel 会把中文读成乱码
	cw := csv.NewWriter(w)
	defer cw.Flush()
	_ = cw.Write(csvSafeRow([]string{
		"任务ID", "名称", "状态", "分类", "公司ID", "目标", "描述", "创建时间", "完成时间", "最后活动",
		"目标达成", "目标总数", "运行中Worker", "严重", "高危", "中危", "低危",
		"输入token", "输出token", "缓存读", "缓存写", "缓存命中率",
	}))
	for _, d := range s.taskDTOsFor(r.Context(), s.m.List()) {
		last := ""
		if d.LastActivity > 0 {
			last = time.Unix(d.LastActivity, 0).Format(time.RFC3339)
		}
		cache := "—"
		if d.Tokens.InputTokens > 0 {
			cache = fmt.Sprintf("%.1f%%", float64(d.Tokens.CacheReadTokens)*100/float64(d.Tokens.InputTokens))
		}
		companyIDs := make([]string, 0, len(d.CompanyIDs))
		for _, id := range d.CompanyIDs {
			companyIDs = append(companyIDs, strconv.FormatInt(id, 10))
		}
		_ = cw.Write(csvSafeRow([]string{
			d.ID, d.Name, d.Status, d.CategoryName, strings.Join(companyIDs, ";"), d.Goal, d.Description,
			d.CreatedAt, d.CompletedAt, last,
			strconv.Itoa(d.GoalsMet), strconv.Itoa(d.GoalsTotal), strconv.Itoa(d.InFlight),
			strconv.Itoa(d.Findings.Critical), strconv.Itoa(d.Findings.High),
			strconv.Itoa(d.Findings.Medium), strconv.Itoa(d.Findings.Low),
			strconv.Itoa(d.Tokens.InputTokens), strconv.Itoa(d.Tokens.OutputTokens),
			strconv.Itoa(d.Tokens.CacheReadTokens), strconv.Itoa(d.Tokens.CacheWriteTokens), cache,
		}))
	}
}

// resolvedTaskStatus 把"库里的 status + 引擎内存态"折成 API 展示用的单一状态。
//
// 推导本身在 db.DeriveTaskStatus（纯函数、可穷举测试）；这里只负责把运行时的
// 输入收集起来。此前推导逻辑长在这个函数里、而 db 侧的 SQL 另写了一份近似的，
// 两份迟早漂移——现在只有一处。
func (s *Server) resolvedTaskStatus(t *Task) string {
	if t == nil {
		return db.TaskStatusCreated
	}
	lifecycle := t.lifecycleSnapshot()
	started := s.engine.Started(t.ID)
	// ReadyFor 会去解析 LLM provider（有成本、且对未启动的任务没有意义）。只有
	// 已经启动的任务才需要它——见 TestResolvedTaskStatusSkipsProviderForUnstartedTask。
	ready := false
	if started {
		ready = s.engine.ReadyFor(t)
	}
	return db.DeriveTaskStatus(db.TaskStatusInput{
		Persisted:            lifecycle.Status,
		Queued:               lifecycle.Queued,
		Paused:               lifecycle.Paused || s.engine.IsPaused(t.ID),
		Started:              started,
		Ready:                ready,
		LLMFailoverExhausted: started && t.llmStateSnapshot().FailoverState == "chain_exhausted",
	})
}

func (s *Server) setActive(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !s.m.SetActive(req.ID) {
		writeErr(w, 404, "task not found")
		return
	}
	// resume the engine for the opened task (idempotent — no-op if already running).
	// 排队中的任务:仅设为活跃可查看,不启动引擎(维持并发上限,由 reconcile 补位)。
	if t, ok := s.m.Task(req.ID); ok && !t.lifecycleSnapshot().Queued {
		s.engine.Run(s.ctx, t)
	}
	writeJSON(w, 200, map[string]any{"active": req.ID})
}

// control pauses/resumes a task's autonomous execution (planner + workers).
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Action != "pause" && req.Action != "resume" {
		writeErr(w, 400, "action must be pause|resume")
		return
	}
	result, err := s.applyTaskControl(t, req.Action)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, result)
}

// controlIntent pauses, resumes, or cancels one local worker intent. A running
// worker is always stopped before state mutation/cleanup, preventing tool output
// that arrives after the user action from recreating deleted blackboard records.
func (s *Server) controlIntent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "任务正在删除，无法控制意图")
		return
	}
	defer s.engine.decInflight(t.ID)

	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil || iid <= 0 {
		writeErr(w, 400, "bad intent id")
		return
	}
	var req struct {
		Action string `json:"action"`
		Reason string `json:"reason"` // cancel(删除)时必填:删除原因
		Mode   string `json:"mode"`   // cancel 专用:soft(默认,假删除)| hard(真删除,级联移除独占子孙)
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if req.Action != "pause" && req.Action != "resume" && req.Action != "cancel" {
		writeErr(w, 400, "action must be pause|resume|cancel")
		return
	}

	result, err := s.applyIntentControl(r.Context(), t, iid, req.Action, req.Reason, req.Mode)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, result)
}

// rerunIntent 重跑一条没跑成功的意图(blocked/exhausted/stopped/no_output):把它置回 open,worker
// 会重新认领、从头再跑(已写回图谱的 fact/finding/asset 保留);若任务已终态/暂停则顺带复活。
// 用于「出错的 work 点击继续运行」——网络/LLM 抖动导致 blocked 后可一键重试。
func restoreRerunIntent(t *Task, before *db.Node) error {
	if t == nil || before == nil {
		return fmt.Errorf("missing intent rollback snapshot")
	}
	if before.State == "blocked" && before.BlockedReason != "" {
		return t.Store.SetIntentBlockedReason(before.ID, before.BlockedReason)
	}
	// 重跑把它从 before.State 置成了 open，回滚就只在这个前提成立时生效（CAS）：
	// 并发下如果是 worker 抢先领取/收尾（已经不是 open），保留它的结论而不是覆盖回旧状态。
	restored, err := t.Store.CompareAndSetIntentState(before.ID, "open", before.State)
	if err != nil {
		return err
	}
	if !restored {
		return fmt.Errorf("意图已不在 open（可能已被重新领取或收尾），未回滚到 %s", before.State)
	}
	return nil
}

func (s *Server) rerunIntent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad intent id")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "任务正在删除，无法重跑意图")
		return
	}
	defer s.engine.decInflight(t.ID)
	before, err := t.Store.GetNode(iid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	reopened, err := t.Store.ReopenIntent(iid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !reopened {
		writeErr(w, 409, "该意图不是可重跑状态(仅 blocked/exhausted/stopped/no_output 可重跑)")
		return
	}
	queued, err := s.admitTask(t, "resume")
	if err != nil {
		if rollbackErr := restoreRerunIntent(t, before); rollbackErr != nil {
			err = fmt.Errorf("%w; restore intent %d after admission failure: %v", err, iid, rollbackErr)
		}
		writeErr(w, 500, err.Error())
		return
	}
	log.Printf("[task] #%s 意图 #%d 已重开(重跑)", t.ID, iid)
	writeJSON(w, 200, map[string]any{"id": t.ID, "reopened": iid, "queued": queued})
}

// rerunBlocked 批量重跑本任务全部 blocked 意图(适合一次网络/LLM 断连导致多条 blocked 后
// 一键全部重试),置回 open 并复活任务;返回重开的条数。
func (s *Server) rerunBlocked(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "任务正在删除，无法重跑意图")
		return
	}
	defer s.engine.decInflight(t.ID)
	intents, err := t.Store.ListByKind(db.KindIntent, 1000000)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	before := make([]*db.Node, 0)
	for _, intent := range intents {
		if intent.State == "blocked" {
			copy := *intent
			before = append(before, &copy)
		}
	}
	n, err := t.Store.ReopenBlockedIntents()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	queued := false
	if n > 0 {
		queued, err = s.admitTask(t, "resume")
		if err != nil {
			rollbackErrors := make([]string, 0)
			for _, intent := range before {
				if rollbackErr := restoreRerunIntent(t, intent); rollbackErr != nil {
					rollbackErrors = append(rollbackErrors, fmt.Sprintf("intent %d: %v", intent.ID, rollbackErr))
				}
			}
			if len(rollbackErrors) > 0 {
				err = fmt.Errorf("%w; restore blocked intents after admission failure: %s", err, strings.Join(rollbackErrors, "; "))
			}
			writeErr(w, 500, err.Error())
			return
		}
		log.Printf("[task] #%s 批量重开 %d 条 blocked 意图", t.ID, n)
	}
	writeJSON(w, 200, map[string]any{"id": t.ID, "reopened": n, "queued": queued})
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req createTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Description) == "" {
		req.Description = "未命名任务"
	}
	if len(req.LLMProfileIDs) == 0 && req.LLMProfileID != nil {
		req.LLMProfileIDs = []int64{*req.LLMProfileID}
	}
	if err := s.validateTaskProfileIDs(req.LLMProfileIDs); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.TimeoutSeconds < 0 {
		req.TimeoutSeconds = 0
	}
	if len(req.SourceTaskIDs) > db.MaxTaskSourceCount {
		writeErr(w, 400, fmt.Sprintf("关联任务最多选择 %d 个", db.MaxTaskSourceCount))
		return
	}
	sourceIDs := make([]int64, 0, len(req.SourceTaskIDs))
	seenSources := map[int64]bool{}
	for _, raw := range req.SourceTaskIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 || seenSources[id] {
			writeErr(w, 400, "关联任务 id 无效或重复")
			return
		}
		if _, ok := s.m.Task(strconv.FormatInt(id, 10)); !ok {
			writeErr(w, 400, fmt.Sprintf("关联任务 #%d 不存在", id))
			return
		}
		seenSources[id] = true
		sourceIDs = append(sourceIDs, id)
	}
	companyIDs, err := db.NormalizeTaskCompanyIDs(req.CompanyIDs)
	if err != nil {
		writeErr(w, 400, fmt.Sprintf("关联企业无效：最多选择 %d 个有效企业", db.MaxTaskCompanyCount))
		return
	}
	req.CompanyIDs = companyIDs
	if err := db.ValidateAssetScopePolicy(req.AssetScopePolicy); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.CredentialAttemptBudget != nil && *req.CredentialAttemptBudget < -1 {
		writeErr(w, 400, "credential_attempt_budget 必须 >= -1（-1=继承全局，0=不限）")
		return
	}
	interceptRules, err := buildTaskInterceptRules(req.InterceptRules)
	if err != nil {
		writeErr(w, 400, "任务级拦截规则无效："+err.Error())
		return
	}
	// 场景预设：分类未显式指定的项按分类默认值带出；显式值优先。
	seedFirstIntent := req.SeedFirstIntent
	coverageEnabled := req.CoverageEnabled
	taskMode := strings.TrimSpace(req.TaskMode)
	if req.CategoryID != nil {
		if category, cerr := s.m.pg.GetTaskCategory(*req.CategoryID); cerr == nil && category != nil {
			if seedFirstIntent == nil {
				seedFirstIntent = &category.SeedFirstIntent
			}
			if coverageEnabled == nil {
				coverageEnabled = &category.DefaultCoverageEnabled
			}
			if taskMode == "" && strings.TrimSpace(category.DefaultTaskMode) != "" {
				taskMode = category.DefaultTaskMode
			}
		}
	}
	taskMode = db.NormalizeTaskMode(taskMode)
	appMode := strings.ToLower(strings.TrimSpace(req.AppMode))
	if appMode != "mobile" && (len(req.AppSamplePaths) > 0 || strings.TrimSpace(req.MobileDeviceID) != "") {
		appMode = "mobile"
	}
	if appMode != "mobile" {
		appMode = "standard"
	}
	t, err := s.m.CreateTaskWithOptions(req.Description, req.Goal, db.TaskCreateOptions{
		Name: strings.TrimSpace(req.Name), CategoryID: req.CategoryID,
		SourceTaskIDs: sourceIDs, CompanyIDs: req.CompanyIDs, LLMProfileIDs: req.LLMProfileIDs,
		TimeoutSeconds: req.TimeoutSeconds, PlanHeartbeatSeconds: req.PlanHeartbeatSeconds,
		CoverageEnabled:         coverageEnabled,
		TaskMode:                taskMode,
		InterceptRules:          interceptRules,
		WorkerCount:             req.WorkerCount,
		Remark:                  req.Remark,
		AssetScopePolicy:        req.AssetScopePolicy,
		LootExecEnabled:         req.LootExecEnabled,
		CredentialAttemptBudget: req.CredentialAttemptBudget,
		AppMode:                 appMode,
		MobileProxyMode:         req.MobileProxyMode,
	})
	if err != nil {
		if errors.Is(err, db.ErrTaskCategoryInvalid) || errors.Is(err, db.ErrTaskCategoryNotFound) {
			writeErr(w, 400, "任务分类不存在或无效")
			return
		}
		if errors.Is(err, db.ErrTaskCompanyIDsInvalid) || errors.Is(err, db.ErrTaskCompanyNotFound) {
			writeErr(w, 400, "关联企业不存在或无效")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	log.Printf("[task] 新建任务 #%s «%s» 目标: %s", t.ID, req.Description, req.Goal)
	var sampleResults []appUploadResult
	var bindWarning string
	if appMode == "mobile" {
		sampleResults = s.prepareTaskMobileSamples(t, req.AppSamplePaths, req.AppExtraHosts)
		tid, _ := strconv.ParseInt(t.ID, 10, 64)
		if tid > 0 && len(req.AppExtraHosts) > 0 {
			_, _, _ = s.syncTaskMobileScopeFilter(tid, "")
		}
		if serial := strings.TrimPrefix(strings.TrimSpace(req.MobileDeviceID), "adb:"); serial != "" && tid > 0 {
			if err := s.m.Mobile().BindTask(tid, serial); err != nil {
				bindWarning = fmt.Sprintf("绑定设备 %s 失败：%v", serial, err)
				log.Printf("[mobile] 建任务绑定设备 %s 失败: %v", serial, err)
			} else if berr := s.m.pg.BindTaskMobileDevice(tid, serial, req.MobileProxyMode); berr != nil {
				s.m.Mobile().UnbindTask(tid)
				bindWarning = fmt.Sprintf("保存设备绑定 %s 失败：%v", serial, berr)
				log.Printf("[mobile] 建任务绑定设备 %s 失败: %v", serial, berr)
			} else {
				t.updateLifecycle(func(st *taskLifecycleState) {
					st.MobileDeviceID = serial
					if req.MobileProxyMode != "" {
						st.MobileProxyMode = req.MobileProxyMode
					}
				})
				if pullPkg := strings.TrimSpace(req.MobilePullPackage); pullPkg != "" {
					if pulled, perr := s.pullInstalledPackageToTask(r.Context(), t, serial, pullPkg); perr != nil {
						if bindWarning != "" {
							bindWarning += "；"
						}
						bindWarning += fmt.Sprintf("从设备拉取 %s 失败：%v", pullPkg, perr)
					} else {
						sampleResults = append(sampleResults, pulled)
					}
				}
			}
		}
	}
	// 共享的建后流程(seed + 种子意图 + 后台目标分解 + engine.Run),与 spawn_task 复用同一段。
	// 若显式勾选 start_paused，则先完成资产与作用域初始化后保持暂停态，待设备环境就绪后再一键启动。
	if req.StartPaused {
		s.prepareTaskPaused(t, req.Description+" "+req.Goal, seedFirstIntent != nil && *seedFirstIntent)
	} else {
		s.launchTask(t, req.Description+" "+req.Goal, seedFirstIntent != nil && *seedFirstIntent)
	}
	dto := taskDTO(t, s.resolvedTaskStatus(t))
	dto.MobileSampleResults = sampleResults
	dto.MobileBindWarning = bindWarning
	writeJSON(w, 201, dto)
}

func (s *Server) validateTaskProfileIDs(ids []int64) error {
	seen := map[int64]bool{}
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return fmt.Errorf("LLM 配置 id 无效或重复")
		}
		seen[id] = true
		if _, ok := s.loadProfileConfig(id); !ok {
			return fmt.Errorf("LLM 配置 #%d 不存在或未设置 API Key", id)
		}
	}
	return nil
}

func (s *Server) updateTaskLLMProfiles(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	// 任何生命周期状态(含终态)都可以改链:任务结束后主 Agent 对话仍走这条链,
	// 模型不可用时不换链就等于把已完成任务的交互一起锁死。
	before := t.llmStateSnapshot()
	var req struct {
		LLMProfileIDs      []int64 `json:"llm_profile_ids"`
		ActiveLLMProfileID *int64  `json:"active_llm_profile_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if err := s.validateTaskProfileIDs(req.LLMProfileIDs); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	active := int64(0)
	if req.ActiveLLMProfileID != nil {
		active = *req.ActiveLLMProfileID
	}
	reopened, err := s.m.ReplaceTaskLLMProfiles(t.ID, req.LLMProfileIDs, active)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// Profile edits affect only subsequent LLM calls. Existing in-flight calls
	// retain their provider. Concurrency reconciliation treats ActiveLLMCalls as a
	// live slot and postpones an unavailable task's pause/queue transition until
	// the call returns; a nudge lets an idle running task resume promptly.
	t.Notify()
	goSafe("server/reconcile-concurrency", nil, func() { s.reconcileConcurrency() })
	llmState := t.llmStateSnapshot()
	result := map[string]any{
		"id": t.ID, "llm_profile_ids": llmState.ProfileIDs,
		"active_llm_profile_id": llmState.ActiveID,
		"llm_failover_state":    llmState.FailoverState, "reopened_intents": reopened,
	}
	if !sameOptionalID(before.ActiveID, llmState.ActiveID) {
		event := s.emitManualTaskLLMSwitch(t, before.ActiveID, llmState.ActiveID)
		result["switch_event"] = activityDTO(event)
	}
	writeJSON(w, 200, result)
}

var (
	reURL    = regexp.MustCompile(`https?://[^\s'"]+`)
	reIPPort = regexp.MustCompile(`\b((?:\d{1,3}\.){3}\d{1,3})(?::(\d{1,5}))?`)
	reDomain = regexp.MustCompile(`\b((?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,})(?::(\d{1,5}))?`)
)

// parseTarget extracts a target (scheme, host, port) from free text, supporting
// full URLs, IP[:port] and domain[:port]. ok=false when nothing parseable.
func parseTarget(text string) (scheme, host string, port int, ok bool) {
	text = strings.TrimSpace(text)
	if m := reURL.FindString(text); m != "" {
		if u, err := url.Parse(m); err == nil {
			// 任务描述常被整段粘贴进目标框，reURL 会把后面的中文说明一起吞进
			// host（"https://www.example.com，本地代理…"）。只取合法主机名前缀，
			// 取不到就落到下面的 IP/domain 分支，绝不让说明文字进资产表。
			if h := db.SanitizeHostname(u.Hostname()); h != "" {
				scheme = strings.ToLower(u.Scheme)
				host = h
				port = portOr(u.Port(), defaultPort(scheme))
				return scheme, host, port, true
			}
		}
	}
	if m := reIPPort.FindStringSubmatch(text); m != nil {
		host = m[1]
		port = portOr(m[2], 80)
		return schemeForPort(port), host, port, true
	}
	if m := reDomain.FindStringSubmatch(text); m != nil {
		host = strings.ToLower(m[1])
		if m[2] == "" {
			return "https", host, 443, true
		}
		port = portOr(m[2], 443)
		return schemeForPort(port), host, port, true
	}
	return "", "", 0, false
}

func portOr(s string, d int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return d
}
func defaultPort(scheme string) int {
	if scheme == "http" {
		return 80
	}
	return 443
}
func schemeForPort(p int) string {
	if p == 443 || p == 8443 {
		return "https"
	}
	return "http"
}

// llmHost returns the host of the configured LLM endpoint (to keep it out of scope).
func (s *Server) llmHost() string {
	s.llm.mu.Lock()
	base := s.llm.cfg.BaseURL
	s.llm.mu.Unlock()
	if base == "" {
		return ""
	}
	if u, err := url.Parse(base); err == nil {
		return strings.ToLower(u.Hostname())
	}
	return ""
}

func (s *Server) seed(t *Task, text string) {
	scheme, host, port, ok := parseTarget(text)
	if !ok {
		log.Printf("[seed] task %s: 未能从 %q 解析出目标 host/IP，不创建站点（请手动配置 scope）", t.ID, text)
		return
	}
	// P0-1 guard: never treat the configured LLM gateway as a target.
	if gw := s.llmHost(); gw != "" && host == gw {
		// 这是 guard 的**决策**（有意拒绝），不是故障——以前因「拒绝」二字被判成 error。
		slogFor("seed").Warn("目标是 LLM 网关，不作为渗透目标", "task", t.ID, "host", host)
		return
	}

	u := scheme + "://" + host
	if !(scheme == "https" && port == 443) && !(scheme == "http" && port == 80) {
		u += ":" + strconv.Itoa(port)
	}
	var rootID int64
	if as := s.m.Assets(); as != nil {
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		// 显式目标也走完整资产闸门（block + task allow）；命中则只告警，不建范围。
		block, allow, rerr := as.TaskInterceptRulesSplit(taskID)
		if rerr == nil {
			domains := []string{host}
			var ips []string
			if net.ParseIP(host) != nil {
				ips = []string{host}
			}
			if dec := db.EvaluateAssetGate(block, allow, domains, ips, []string{u}); !dec.Allowed {
				slogFor("seed").Warn("目标命中资产拦截规则，不建立测试范围", "task", t.ID, "host", host, "reason", dec.Reason)
				return
			}
		}
		if net.ParseIP(host) != nil {
			rootID, _ = as.UpsertIP(db.UpsertIPReq{IP: host, TaskID: taskID})
		} else if scheme == "https" || scheme == "http" {
			rootID, _ = as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: u, TaskID: taskID})
		} else {
			rootID, _ = as.UpsertRootDomain(db.UpsertRootDomainReq{Domain: host, TaskID: taskID})
		}
		if rootID > 0 {
			if err := as.SetTaskAssetSource(taskID, rootID, "task", "由任务描述或目标初始化", nil); err != nil {
				log.Printf("[assets] 标注来源失败 task=%d asset=%d: %v（资产已建立，只是来源缺失）", taskID, rootID, err)
			}
		}
	}
	// 资产范围：所有策略都写精确目标；target 策略再写根域与公司（跨根域）范围。
	if as := s.m.Assets(); as != nil {
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		applySeedScope(as, taskID, host, t.AssetScopePolicy, t.CompanyIDs)
	}
	// anchor the seeded assets to this task's begin root as lineage/provenance
	// (the asset graph is global and shared; anchoring no longer gates reads).
	if rootID > 0 {
		if begin, _ := t.Store.OriginFactID(); begin > 0 {
			_ = t.Store.Anchor(begin, rootID)
		}
	}
	log.Printf("[seed] task %s: 目标站点 %s", t.ID, u)
	// 不在这里 Notify:首轮是否触发统一由 engine.Run 的 HasActiveIntent 决定(种子意图任务
	// 跳过首轮)。seed 早于 Run 执行,若在此 Notify 会 buffered 到通道、被 plannerLoop 启动时
	// 消费掉而绕过 Run 的门控 → 种子任务仍误触发首轮。
}

// applySeedScope 写入任务初始授权范围：精确目标 + target 策略的根域/公司。
func applySeedScope(as *db.AssetStore, taskID int64, host, policy string, companyIDs []int64) {
	if taskID <= 0 || host == "" {
		return
	}
	policy = db.NormalizeAssetScopePolicy(policy)
	if ip := net.ParseIP(host); ip != nil {
		if _, err := as.AddAgentScope(taskID, "ip", host, "任务目标", "auto"); err != nil {
			log.Printf("[seed] 写入 IP 范围失败 task=%d host=%s: %v", taskID, host, err)
		}
		// target 策略下 IP 目标同样按公司归因扩面：IP 只写 ip 范围，但公司
		// scope 能让同公司的跨根域资产进入可见范围（否则 IP 目标任务永远只测单 IP）。
		if policy == db.AssetScopePolicyTarget {
			companies := append([]int64(nil), companyIDs...)
			if cid, found, err := as.ResolveCompanyForHost(host); err == nil && found {
				companies = append(companies, cid)
			}
			if len(companies) > 0 {
				if _, err := as.SetTaskAssetScopePolicy(taskID, db.AssetScopePolicyTarget, nil, companies); err != nil {
					log.Printf("[seed] 写入 IP target 公司范围失败 task=%d host=%s: %v", taskID, host, err)
				}
			}
		}
		return
	}
	root, isApex := db.RootDomain(host)
	if isApex {
		if _, err := as.AddAgentScope(taskID, "root_domain", root, "任务目标", "auto"); err != nil {
			log.Printf("[seed] 写入根域范围失败 task=%d root=%s: %v", taskID, root, err)
		}
	} else {
		if _, err := as.AddAgentScope(taskID, "subdomain", host, "任务目标", "auto"); err != nil {
			log.Printf("[seed] 写入子域范围失败 task=%d host=%s: %v", taskID, host, err)
		}
	}
	if policy != db.AssetScopePolicyTarget {
		return
	}
	companies := append([]int64(nil), companyIDs...)
	if cid, found, err := as.ResolveCompanyForHost(host); err == nil && found {
		companies = append(companies, cid)
	}
	if _, err := as.SetTaskAssetScopePolicy(taskID, db.AssetScopePolicyTarget, []string{host}, companies); err != nil {
		log.Printf("[seed] 写入 target 范围失败 task=%d host=%s: %v", taskID, host, err)
	}
}

// seedFirstIntent writes ONE open intent (summary = 描述+目标) into the task's
// frontier at creation, so a worker can claim and run it immediately without first
// waiting a planner round. Mirrors a planner top-level intent: it links from the
// origin fact (RelDerivedFrom), never from a goal — goals keep only their initial
// origin --spawns--> goal edge until prove_goal attaches evidence. Best-effort —
// a failure just falls back to the normal planner-driven flow.
func (s *Server) seedFirstIntent(t *Task) {
	// 种子意图不再写「完成任务目标：…」这种泛化目标：那会让 worker 直接开跑、
	// planner 首轮被跳过（engine 见 active intent 就不 kick），开局摸底协议形同虚设。
	// 改成一条 discovery 开局意图，让它产出的指纹/入口/资产正好喂给下一轮 planner。
	st := t.lifecycleSnapshot()
	var summary string
	if st.AppMode == "mobile" {
		summary = fmt.Sprintf("移动端开局摸底：对工作目录 samples/ 下应用 %s (%s) 做静态逆向梳理（Manifest 导出组件、DeepLink、硬编码 API 与签名算法），确认后端域名范围；若已绑定测试机，检查 Root/CA/代理/Frida 状态并开展动态抓包", fallbackStr(st.AppPackageName, strings.TrimSpace(t.Description)), fallbackStr(st.AppPlatform, "android"))
	} else {
		summary = fmt.Sprintf("开局摸底：对 %s 做只读侦察——首页响应头与跳转、robots.txt/sitemap、首页 script 与 API 前缀、登录口/后台入口跳转（/admin /login /manage 等）；把指纹、入口与资产写回，不做目录枚举/注入/爆破", strings.TrimSpace(t.Description))
	}
	id, err := t.Store.AddIntent(map[string]any{"summary": summary, "intent_kind": "discovery"}, 8, nil, "seed")
	if err != nil {
		log.Printf("[seed] task %s: 下发种子意图失败: %v", t.ID, err)
		return
	}
	if origin, _ := t.Store.OriginFactID(); origin > 0 {
		_ = t.Store.Link(origin, db.RelDerivedFrom, id)
	}
	log.Printf("[seed] task %s: 已下发种子意图 #%d（起点派生）", t.ID, id)
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	dtos := s.taskDTOsFor(r.Context(), []*Task{t})
	writeJSONETag(w, r, 200, dtos[0])
}

// taskCoverage returns a task's rough asset test coverage (denominator/tested/backlog).
func (s *Server) taskCoverage(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	// 资产覆盖度功能关闭 → 短路返回 {enabled:false}，前端据此隐藏覆盖度卡片/进度。
	if !t.CoverageEnabled {
		writeJSON(w, 200, &db.Coverage{Enabled: false, ByType: []db.CoverageByType{}})
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	cov, err := as.TaskCoverageWithSources(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cov.Enabled = true
	writeJSON(w, 200, cov)
}

// taskCoverageGraph returns the force-directed asset coverage graph for a task:
// all in-scope assets (每种类型) + 连接用的根域名/公司节点, each carrying tested/in_scope.
func (s *Server) taskCoverageGraph(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	g, err := as.BuildCoverageGraph(taskID, t.ExpID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, g)
}

// taskAssetRefs returns the intents / facts / findings in this task anchored to a
// given asset id — powers the coverage-graph node drawer's「关联意图 / 关联事实」。
func (s *Server) taskAssetRefs(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	assetID, _ := strconv.ParseInt(r.URL.Query().Get("asset_id"), 10, 64)
	if assetID <= 0 {
		writeErr(w, 400, "需要 asset_id")
		return
	}
	refs, err := t.Store.AssetRefsWithSources(assetID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	intents := []CoverageAssetRefDTO{}
	facts := []CoverageAssetRefDTO{}
	findings := []CoverageAssetRefDTO{}
	for _, ref := range refs {
		dto := coverageAssetRefDTO(ref)
		switch ref.Kind {
		case "intent":
			intents = append(intents, dto)
		case "fact":
			facts = append(facts, dto)
		case "finding":
			findings = append(findings, dto)
		}
	}
	writeJSON(w, 200, map[string]any{"intents": intents, "facts": facts, "findings": findings})
}

// taskScopeList returns a task's scope rows (coverage denominator sources).
func (s *Server) taskScopeList(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	rows, err := as.ListTaskScopeWithSources(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"scope": rows})
}

func (s *Server) taskScopeAdd(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	var body struct {
		Kind   string `json:"kind"`
		Value  string `json:"value"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	ts, err := as.AddAgentScope(taskID, body.Kind, body.Value, body.Reason, "manual")
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, ts)
}

func (s *Server) taskScopeDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	scopeID, err := strconv.ParseInt(r.PathValue("sid"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid scope id")
		return
	}
	deleted, err := as.DeleteTaskScope(taskID, scopeID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !deleted {
		writeErr(w, 404, "scope row not found")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) frontier(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, []any{})
		return
	}
	fr, _ := t.Store.Frontier(atoiDefault(r.URL.Query().Get("limit"), 100))
	writeJSON(w, 200, taskNodeDTOs(fr, s.credentialPlaintextEnabled()))
}
