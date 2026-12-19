package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"text/template/parse"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/skill"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/mcphttp"
	"github.com/lin9527ya/blade/safefs"
)

// validSkillName checks the agentskills.io name constraints, widened so a skill can
// also be named in Chinese (or any other script): ASCII must stay lowercase
// alphanumeric + hyphens, while non-ASCII letters/digits are accepted as-is.
// 1-64 runes, must start with a letter, no leading/trailing/consecutive hyphens.
// The name doubles as a directory name under skillDir, so nothing that could carry a
// path (separators, dots, spaces, control characters) is allowed through.
func validSkillName(name string) bool {
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	rs := []rune(name)
	if len(rs) > 64 {
		return false
	}
	isLetter := func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r > unicode.MaxASCII && unicode.IsLetter(r))
	}
	if !isLetter(rs[0]) || rs[len(rs)-1] == '-' {
		return false
	}
	for _, r := range rs {
		switch {
		case isLetter(r), r >= '0' && r <= '9', r == '-':
		case r > unicode.MaxASCII && unicode.IsDigit(r):
		default:
			return false
		}
	}
	return !strings.Contains(name, "--")
}

// reAgentKey mirrors the agents.key DB check: lowercase letter start, then
// lowercase letters / digits / underscores.
var reAgentKey = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// pgReady returns the PG handle, or writes 503 and returns nil if unavailable.
func (s *Server) pg(w http.ResponseWriter) *db.DB {
	if s.m.pg == nil {
		writeErr(w, 503, "管理后台数据源(PostgreSQL)未连接")
		return nil
	}
	return s.m.pg
}

func pathInt(r *http.Request, name string) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n, err == nil
}

func decode(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }

// ---------- tasks (delete) ----------

const taskDeleteDrainTimeout = 10 * time.Second

func canonicalTaskID(raw string) (string, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}

// beginTaskDelete serializes the delete barrier with pause, resume, admission,
// and FIFO reconciliation. Every lifecycle path rechecks deleting after taking
// concMu, so none can commit a contradictory state once this returns.
func (s *Server) beginTaskDelete(taskID string) bool {
	s.concMu.Lock()
	defer s.concMu.Unlock()
	if s.engine.IsDeleting(taskID) {
		return false
	}
	return s.engine.BeginDelete(taskID)
}

// abortTaskDelete restores the execution barrier from the committed task row,
// not from the in-memory state observed before deletion began. Keeping the task
// paused on an unreadable row is conservative: a later explicit resume can
// safely recover it without allowing work to escape an uncertain delete.
func (s *Server) abortTaskDelete(taskID string) {
	s.concMu.Lock()
	defer s.concMu.Unlock()
	keepPaused := true
	if id, err := strconv.ParseInt(taskID, 10, 64); err == nil && s.m != nil && s.m.pg != nil {
		if persisted, getErr := s.m.pg.GetTask(id); getErr == nil && persisted != nil {
			keepPaused = persisted.Paused || persisted.Queued
		} else if task, ok := s.m.Task(taskID); ok {
			state := task.lifecycleSnapshot()
			keepPaused = state.Paused || state.Queued
			if getErr != nil {
				log.Printf("[task-delete] task %s 读取持久状态失败，使用内存状态恢复屏障: %v", taskID, getErr)
			}
		} else if getErr == nil {
			// The request targeted a task that does not exist. Do not retain a
			// synthetic pause entry after releasing its temporary delete barrier.
			keepPaused = false
		}
	}
	s.engine.AbortDelete(taskID, keepPaused)
}

func (s *Server) pgDeleteTask(w http.ResponseWriter, r *http.Request) {
	id, ok := canonicalTaskID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "任务 id 无效")
		return
	}
	var opts DeleteTaskOptions
	if err := decode(r, &opts); err != nil && err != io.EOF {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if !s.beginTaskDelete(id) {
		writeErr(w, http.StatusConflict, "任务正在删除")
		return
	}
	deleted := false
	defer func() {
		if !deleted {
			s.abortTaskDelete(id)
		}
	}()

	// Main-agent runs use a separate context from planner/workers. Cancel it, then
	// wait until both execution domains have returned before removing transcripts.
	s.cancelTaskChat(id, agent.AbortTaskDeleted)
	drainCtx, cancelDrain := context.WithTimeout(r.Context(), taskDeleteDrainTimeout)
	defer cancelDrain()
	if err := s.waitTaskQuiescent(drainCtx, id); err != nil {
		writeErr(w, http.StatusConflict, "任务仍有运行中的 Agent，删除已取消")
		return
	}

	if err := s.drainTaskSideQuestions(drainCtx, id); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	// Background compaction deliberately outlives a planner round. Close the
	// task's agent bundle (waiting for compaction/hot-session teardown) BEFORE
	// staged file removal and the cascade delete. The bundle stays cached until
	// StopTask below, so onStop remains a second, idempotent safety net.
	s.closeTaskAgentBundleFor(id)
	result, err := s.m.DeleteTask(id, opts)
	if err != nil {
		var committed *taskDeleteCommittedError
		if errors.As(err, &committed) {
			// PostgreSQL is already gone. Complete runtime teardown and return the
			// auditable counts together with the post-commit cleanup warning.
			s.engine.StopTask(id)
			s.agents.mu.Lock()
			delete(s.agents.bundles, id)
			s.agents.mu.Unlock()
			deleted = true
			writeCommittedTaskDelete(w, result, err)
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	// Manager has removed the task from the registry, so no new API operation can
	// resolve it. Now stop and join every task-owned Engine goroutine and clear its
	// lifecycle maps before releasing the delete barrier.
	s.engine.StopTask(id)
	s.agents.mu.Lock()
	delete(s.agents.bundles, id)
	s.agents.mu.Unlock()
	deleted = true
	writeJSON(w, 200, result)
}

func writeCommittedTaskDelete(w http.ResponseWriter, result DeleteTaskResult, err error) {
	result.CleanupWarning = err.Error()
	writeJSON(w, http.StatusOK, result)
}

// Shutdown 停掉 New 起的后台工作，并等到它们收尾（有界）。
//
// 与 WaitAllQuiescent 的分工：那个等的是**在跑的 run**（planner/worker/主 Agent），
// 这个等的是**周期循环与 worker**（证据 GC / 保留清理 / 调度器 / 推送 / 归档 worker /
// 旁路提问落库 / 日志持久化）。两者都必须在 mgr.Close() 关连接池**之前**完成——
// 否则关停时这些循环还在查库，日志里全是 `sql: database is closed`，在途的归档、
// 检查点与日志行被静默丢掉。
//
// 顺序：① 取消 Server 自己的 ctx（循环据此退出）→ ② 等循环与归档 worker
// → ③ 停日志持久化并排空（最后一段日志不丢）→ ④ 返回到期时仍未退出的数量。
func (s *Server) Shutdown(ctx context.Context) int64 {
	if s == nil {
		return 0
	}
	s.stopAllEgressResumes()
	if s.cancel != nil {
		s.cancel()
	}
	left := s.loops.wait(ctx)
	// 归档 worker 是 WaitGroup 而不是 ctx 循环的登记项：它跑在 archive.wg 上，
	// 测试也用它等收尾，这里一并等。
	archiveDone := make(chan struct{})
	go func() {
		s.archive.wg.Wait()
		close(archiveDone)
	}()
	select {
	case <-archiveDone:
	case <-ctx.Done():
		left++
	}
	// 日志持久化最后停：上面每一步的收尾日志都还有机会落库。
	logSink.CloseDB()
	return left
}

// WaitAllQuiescent 等所有在跑的 run（planner.Plan / worker.Execute / 主 Agent 对话）收尾，
// 最多等到 ctx 到期；返回到期时仍在跑的数量（0 = 都收尾了）。
//
// 关停时用它把"进程退出"排到"run 把终态写进库"之后：worker 的收尾写入发生在收到取消
// **之后**，而 main 的 defers 里 mgr.Close() 会关掉连接池——不等的后果就是那条写入变成
// "sql: database is closed"，意图停在 running（只能等下次启动重置为 open）。
func (s *Server) WaitAllQuiescent(ctx context.Context) int64 {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if n := s.busyRuns(); n == 0 {
			return 0
		}
		select {
		case <-ctx.Done():
			return s.busyRuns()
		case <-ticker.C:
		}
	}
}

// busyRuns 是在跑的 run 总数：engine 侧（worker/planner）+ 主 Agent 对话侧。
func (s *Server) busyRuns() int64 {
	s.chatRuns.mu.Lock()
	var chat int64
	for _, busy := range s.chatRuns.busy {
		if busy {
			chat++
		}
	}
	s.chatRuns.mu.Unlock()
	return s.engine.inflightTotal() + chat
}

func (s *Server) waitTaskQuiescent(ctx context.Context, taskID string) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.chatRuns.mu.Lock()
		chatBusy := s.chatRuns.busy[taskID]
		s.chatRuns.mu.Unlock()
		if s.engine.inflightCount(taskID) == 0 && !chatBusy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// ---------- agents ----------

func (s *Server) pgListAgents(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	ags, err := pg.ListAgents()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	dtos := agentDTOs(ags)
	// overlay per-agent binding counts (mcp/skill by id, tools by key) — best-effort.
	if mcp, skill, tools, err := pg.AgentBindingCounts(); err == nil {
		for i := range dtos {
			dtos[i].McpCount = mcp[ags[i].ID]
			dtos[i].SkillCount = skill[ags[i].ID]
			dtos[i].ToolCount = tools[ags[i].Key]
		}
	}
	writeJSON(w, 200, map[string]any{"agents": dtos})
}

// pgCreateAgent creates a CUSTOM conversational agent (builtin=false, role
// 'assistant') and seeds it a starter prompt so its editor isn't blank.
func (s *Server) pgCreateAgent(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct{ Key, Name, Description string }
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	req.Key, req.Name = strings.TrimSpace(req.Key), strings.TrimSpace(req.Name)
	if !reAgentKey.MatchString(req.Key) {
		writeErr(w, 400, "key 需小写字母开头，仅含小写字母/数字/下划线")
		return
	}
	if req.Name == "" {
		writeErr(w, 400, "名称不能为空")
		return
	}
	if exist, _ := pg.GetAgentByKey(req.Key); exist != nil {
		writeErr(w, 409, "该 key 已存在")
		return
	}
	a, err := pg.CreateAgent(req.Key, req.Name, req.Description)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// starter prompt so the editor shows something editable from the start.
	if err := pg.SeedPromptIfEmpty(a.ID, agent.DefaultAssistantPrompt); err != nil {
		log.Printf("[agents] seed starter prompt for %s 失败: %v", a.Key, err)
	}
	writeJSON(w, 200, agentDTO(a))
}

// pgUpdateAgent updates a custom agent's name/description (built-in agents rejected).
func (s *Server) pgUpdateAgent(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	if a.Builtin {
		writeErr(w, 400, "内置 agent 不可修改名称/描述")
		return
	}
	var req struct{ Name, Description string }
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, 400, "名称不能为空")
		return
	}
	if err := pg.UpdateAgentMeta(a.Key, req.Name, req.Description); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgDeleteAgent removes a custom agent (built-in rejected). Prompts/vars/visibility
// cascade via FK; tool-binding cleanup is best-effort.
func (s *Server) pgDeleteAgent(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	if a.Builtin {
		writeErr(w, 400, "内置 agent 不可删除")
		return
	}
	if err := pg.DeleteAgent(a.Key); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := pg.RemoveAgentFromToolBindings(a.Key); err != nil {
		log.Printf("[agents] 清理 %s 工具绑定失败: %v", a.Key, err)
	}
	if err := pg.DeleteTriggersForAgent(a.Key); err != nil {
		log.Printf("[agents] 清理 %s 触发器失败: %v", a.Key, err)
	}
	writeJSON(w, 200, map[string]any{"deleted": a.Key})
}

func (s *Server) agentByKey(w http.ResponseWriter, r *http.Request) (*db.DB, *db.Agent, bool) {
	pg := s.pg(w)
	if pg == nil {
		return nil, nil, false
	}
	a, err := pg.GetAgentByKey(r.PathValue("key"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil, nil, false
	}
	if a == nil {
		writeErr(w, 404, "agent not found")
		return nil, nil, false
	}
	return pg, a, true
}

// pgSaveAgentConfig updates an agent's runtime config (currently max_turns) and
// re-applies the live LLM so the change takes effect immediately.
func (s *Server) pgSaveAgentConfig(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	// All fields optional (pointers) so a partial patch (e.g. the triggers tab sending
	// only trigger_* fields) leaves the untouched settings alone instead of resetting
	// max_turns/run_seconds to 0.
	var req struct {
		MaxTurns         *int  `json:"max_turns"`
		RunSeconds       *int  `json:"run_seconds"`
		WebSearch        *bool `json:"web_search"`
		InteractiveShell *bool `json:"interactive_shell"`
		// llm_profile_id 三态:字段缺省=不动;显式 null=解绑(跟随任务/全局);数字=绑定该 profile。
		LLMProfileID json.RawMessage `json:"llm_profile_id"`
		// P3 触发后处理策略(三者一起可选,提供任一即整体写入;未提供则不动)。
		TriggerRunMode     *string `json:"trigger_run_mode"`
		TriggerMergeMode   *string `json:"trigger_merge_mode"`
		TriggerMaxParallel *int    `json:"trigger_max_parallel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	profileChanged := false
	if req.LLMProfileID != nil { // key present (数字 或 null)
		var id *int64
		if err := json.Unmarshal(req.LLMProfileID, &id); err != nil {
			writeErr(w, 400, "llm_profile_id 格式错误")
			return
		}
		if id != nil { // 绑定:校验目标 profile 有效
			if _, ok := s.loadProfileConfig(*id); !ok {
				writeErr(w, 400, "指定的 LLM 配置不存在或无效")
				return
			}
		}
		if err := pg.SetAgentLLMProfile(a.Key, id); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		profileChanged = true
	}
	if req.MaxTurns != nil {
		mt := *req.MaxTurns
		if mt < 0 {
			mt = 0
		}
		if err := pg.SetAgentMaxTurns(a.Key, mt); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.RunSeconds != nil {
		rs := *req.RunSeconds
		if rs < 0 {
			rs = 0
		}
		if err := pg.SetAgentRunSeconds(a.Key, rs); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.WebSearch != nil {
		if err := pg.SetAgentWebSearch(a.Key, *req.WebSearch); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.InteractiveShell != nil {
		if err := pg.SetAgentInteractiveShell(a.Key, *req.InteractiveShell); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	// P3 触发策略:三者作为一组写入(SetAgentTriggerBehavior 一次写三列),缺的字段用
	// 当前存量值回填,避免只传一个把另两个覆盖成默认。
	if req.TriggerRunMode != nil || req.TriggerMergeMode != nil || req.TriggerMaxParallel != nil {
		runMode, mergeMode, maxPar := a.TriggerRunMode, a.TriggerMergeMode, a.TriggerMaxParallel
		if req.TriggerRunMode != nil {
			runMode = *req.TriggerRunMode
		}
		if req.TriggerMergeMode != nil {
			mergeMode = *req.TriggerMergeMode
		}
		if req.TriggerMaxParallel != nil {
			maxPar = *req.TriggerMaxParallel
		}
		if err := pg.SetAgentTriggerBehavior(a.Key, runMode, mergeMode, maxPar); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	// an agent's LLM binding change also invalidates pinned-task / per-profile caches
	// so their next round re-resolves each agent's bound model.
	if profileChanged {
		s.invalidateProfileAgents()
	}
	// Task bundles capture operational Agent settings (turn/time budgets, tools,
	// web search). Rebuild them even when no global profile is configured.
	s.invalidateTaskAgents()
	// rebuild the live agents so the new max_turns/run_seconds/binding apply without a restart.
	s.llm.mu.Lock()
	cfg, on := s.llm.cfg, s.llm.on
	s.llm.mu.Unlock()
	if on {
		_ = s.applyLLM(cfg)
	}
	resp := map[string]any{"ok": true}
	if req.MaxTurns != nil {
		resp["max_turns"] = *req.MaxTurns
	}
	if req.RunSeconds != nil {
		resp["run_seconds"] = *req.RunSeconds
	}
	writeJSON(w, 200, resp)
}

func (s *Server) pgGetAgent(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	cur, _ := pg.CurrentPrompt(a.ID)
	curAppend, _ := pg.CurrentPromptAppend(a.ID)
	curOrigin, _ := pg.CurrentPromptOrigin(a.ID)
	vars, _ := pg.PromptVars(a.ID)
	vars = withGlobalVars(vars)
	vers, _ := pg.ListPromptVersions(a.ID)
	if vers == nil {
		vers = []db.PromptVersion{}
	}
	mcp, _ := pg.AgentVisible(a.ID, "mcp")
	sk, _ := pg.AgentSkillNames(a.ID)
	if sk == nil {
		sk = []string{}
	}
	// skill_always（常驻技能）必须一起返回：agent 编辑器据此渲染"常驻"勾选并在保存时整份回传；
	// 漏了它 → 前端恒为 []，保存任何一次可见性都会把该 agent 的常驻标记**静默清空**
	// （唯一返回它的 /agents/{key}/visibility 那条路由，前端从未调用过）。
	always, _ := pg.AgentAlwaysSkillNames(a.ID)
	if always == nil {
		always = []string{}
	}
	// 可选 LLM 配置列表(id/name/model/是否默认),供前端渲染 "默认模型" 下拉;当前绑定见 agent.llm_profile_id。
	profs, _ := pg.ListProfiles()
	llmProfiles := make([]map[string]any, 0, len(profs))
	for _, p := range profs {
		llmProfiles = append(llmProfiles, map[string]any{
			"id": p.ID, "name": p.Name, "model": p.Model, "is_default": p.IsDefault,
		})
	}
	writeJSON(w, 200, map[string]any{
		"agent": agentDTO(a), "prompt": cur, "prompt_append": curAppend, "prompt_managed": curOrigin == "system", "variables": vars, "versions": vers,
		"visibility":   map[string]any{"mcp": mcp, "skill": sk, "skill_always": always},
		"llm_profiles": llmProfiles, // 可绑定的 LLM 配置候选

		"wrapup_prompt":            a.WrapupPrompt,                  // 已保存的收尾提示词(空=用内置默认)
		"wrapup_default":           agent.WrapupDefault(a.Key),      // 内置默认(供占位/恢复默认)
		"wrapup_max_turns":         a.WrapupMaxTurns,                // 已保存的收尾轮数(0=用内置默认)
		"wrapup_max_turns_default": agent.WrapupTurnsDefault(a.Key), // 内置默认轮数(供 "0=默认N" 提示)
		// 任务级超时收尾词(仅 worker/planner 有内置默认;task_timeout_supported 供前端决定是否显示该分区)
		"task_timeout_wrapup_supported":         agent.TaskTimeoutWrapupDefault(a.Key) != "",
		"task_timeout_wrapup_prompt":            a.TaskTimeoutWrapupPrompt,
		"task_timeout_wrapup_default":           agent.TaskTimeoutWrapupDefault(a.Key),
		"task_timeout_wrapup_max_turns":         a.TaskTimeoutWrapupMaxTurns,
		"task_timeout_wrapup_max_turns_default": agent.WrapupTurnsDefault(a.Key),
	})
}

func (s *Server) pgSavePrompt(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Template string `json:"template"`
		// Append：渲染在正文之后、代码尾段之前的追加段。**template 为空 + append 非空**
		// 表示「用内置正文，只加这一段」——benchmark 用的就是这个形态，它因此不必
		// 复制整份内置提示词。
		Append string `json:"append"`
		Note   string `json:"note"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	vars, _ := pg.PromptVars(a.ID)
	allowedVars := withGlobalVars(vars)
	if bad := validateTemplate(body.Template, allowedVars); bad != "" {
		writeErr(w, 400, bad)
		return
	}
	if bad := validateTemplate(body.Append, allowedVars); bad != "" {
		writeErr(w, 400, bad)
		return
	}
	origin := "user"
	// An empty body is the append-only form (use the built-in body). A body that
	// is exactly the current code default also stays managed so future releases
	// can keep it current. Any other body is a user customization.
	if def, ok := agent.BuiltinPromptSeeds()[a.Key]; ok && (strings.TrimSpace(body.Template) == "" || strings.TrimSpace(body.Template) == strings.TrimSpace(def)) {
		origin = "system"
	} else if strings.TrimSpace(body.Template) == "" {
		origin = "system"
	}
	ver, err := pg.SavePromptWithAppendOrigin(a.ID, body.Template, body.Append, body.Note, "ui", origin)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"version": ver})
}

// pgResetPrompt restores an agent's prompt body to the in-code built-in default
// (段 [A]). Only built-in agents have a code default; custom agents have none.
// When keep_append=true, any existing append_text is preserved on the new version.
func (s *Server) pgResetPrompt(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	tmpl, has := agent.BuiltinPromptSeeds()[a.Key]
	if !has {
		writeErr(w, 400, "该 agent 无内置默认提示词，无法恢复")
		return
	}
	var body struct {
		KeepAppend bool `json:"keep_append"`
	}
	_ = decode(r, &body)
	if body.KeepAppend {
		curAppend, err := pg.CurrentPromptAppend(a.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		note := "恢复内置默认正文"
		if strings.TrimSpace(curAppend) != "" {
			note = "恢复内置默认正文（保留追加段）"
		}
		ver, err := pg.SavePromptWithAppendOrigin(a.ID, tmpl, curAppend, note, "ui", "system")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"version": ver})
		return
	}
	ver, err := pg.ResetPromptToDefault(a.ID, tmpl)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"version": ver})
}

// pgSaveWrapup stores an agent's wrap-up (settlement) prompt — the text injected on
// timeout / step-exhaustion. Empty body clears the override → built-in default.
func (s *Server) pgSaveWrapup(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	// MaxTurns is optional (pointer): omit to leave the stored turn budget untouched.
	var body struct {
		Prompt   string `json:"prompt"`
		MaxTurns *int   `json:"max_turns"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SetAgentWrapupPrompt(a.Key, body.Prompt); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if body.MaxTurns != nil {
		n := *body.MaxTurns
		if n < 0 {
			n = 0
		}
		if err := pg.SetAgentWrapupMaxTurns(a.Key, n); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgResetWrapup clears an agent's wrap-up prompt override so the code built-in
// default is used again.
func (s *Server) pgResetWrapup(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	if err := pg.SetAgentWrapupPrompt(a.Key, ""); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := pg.SetAgentWrapupMaxTurns(a.Key, 0); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":                       true,
		"wrapup_default":           agent.WrapupDefault(a.Key),
		"wrapup_max_turns_default": agent.WrapupTurnsDefault(a.Key),
	})
}

// pgSaveTaskTimeoutWrapup stores an agent's TASK-TIMEOUT wrap-up prompt + turn budget
// (worker/planner only). Empty prompt / 0 turns clear the override → built-in default.
func (s *Server) pgSaveTaskTimeoutWrapup(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Prompt   string `json:"prompt"`
		MaxTurns *int   `json:"max_turns"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	turns := a.TaskTimeoutWrapupMaxTurns // 未传则保留原值
	if body.MaxTurns != nil {
		turns = *body.MaxTurns
		if turns < 0 {
			turns = 0
		}
	}
	if err := pg.SetAgentTaskTimeoutWrapup(a.Key, body.Prompt, turns); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgResetTaskTimeoutWrapup clears the task-timeout wrap-up override → built-in default.
func (s *Server) pgResetTaskTimeoutWrapup(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	if err := pg.SetAgentTaskTimeoutWrapup(a.Key, "", 0); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":                                    true,
		"task_timeout_wrapup_default":           agent.TaskTimeoutWrapupDefault(a.Key),
		"task_timeout_wrapup_max_turns_default": agent.WrapupTurnsDefault(a.Key),
	})
}

func (s *Server) pgListPromptVersions(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	vers, err := pg.ListPromptVersions(a.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"versions": vers})
}

func (s *Server) pgPromptVars(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	vars, err := pg.PromptVars(a.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"variables": withGlobalVars(vars)})
}

func (s *Server) pgPreviewPrompt(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Template *string           `json:"template"`
		Append   *string           `json:"append"`
		Sample   map[string]string `json:"sample"`
	}
	_ = decode(r, &body)
	vars, _ := pg.PromptVars(a.ID)
	tmpl := ""
	if body.Template == nil {
		tmpl, _ = pg.CurrentPrompt(a.ID)
	} else {
		tmpl = *body.Template
	}
	if strings.TrimSpace(tmpl) == "" {
		if def, ok := agent.BuiltinPromptSeeds()[a.Key]; ok {
			tmpl = def
		} else if !a.Builtin {
			tmpl = agent.DefaultAssistantPrompt
		}
	}
	appendText := ""
	if body.Append == nil {
		appendText, _ = pg.CurrentPromptAppend(a.ID)
	} else {
		appendText = *body.Append
	}
	combined := tmpl
	if strings.TrimSpace(appendText) != "" {
		if strings.TrimSpace(combined) != "" {
			combined += "\n\n" + appendText
		} else {
			combined = appendText
		}
	}
	rendered, err := renderPrompt(combined, withGlobalVars(vars), body.Sample)
	if err != nil {
		writeJSON(w, 200, map[string]any{"rendered": "", "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"rendered": rendered})
}

func (s *Server) pgGetAgentVisibility(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	mcp, _ := pg.AgentVisible(a.ID, "mcp")
	sk, _ := pg.AgentSkillNames(a.ID)
	if sk == nil {
		sk = []string{}
	}
	always, _ := pg.AgentAlwaysSkillNames(a.ID)
	if always == nil {
		always = []string{}
	}
	writeJSON(w, 200, map[string]any{"mcp": mcp, "skill": sk, "skill_always": always})
}

func (s *Server) pgSetAgentVisibility(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	var body struct {
		MCP         []int64  `json:"mcp"`
		Skill       []string `json:"skill"`
		SkillAlways []string `json:"skill_always"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SetAgentVisibilityKind(a.ID, "mcp", body.MCP); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 常驻标记只对同时可见的 skill 生效；上限在 db 层统一强制，这里先行给出 400。
	alwaysSet := map[string]bool{}
	for _, name := range body.SkillAlways {
		alwaysSet[name] = true
	}
	if len(alwaysSet) > db.MaxAlwaysSkills {
		writeErr(w, 400, fmt.Sprintf("常驻技能最多 %d 条（当前 %d 条）", db.MaxAlwaysSkills, len(alwaysSet)))
		return
	}
	bindings := make([]db.SkillBinding, 0, len(body.Skill))
	for _, name := range body.Skill {
		bindings = append(bindings, db.SkillBinding{Name: name, Always: alwaysSet[name]})
	}
	if err := pg.SetAgentSkillBindings(a.ID, bindings); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- tools (内置工具目录) ----------

func (s *Server) pgListTools(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	ts, err := pg.ListTools()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if ts == nil {
		ts = []*db.Tool{}
	}
	// 自定义 HTTP 工具的 headers 可能含 Bearer/API key：回显前掩码（命令/脚本的
	// exec 是工具逻辑本身，原样返回，UI 需要它才能编辑）。
	for _, tool := range ts {
		tool.Exec = maskToolExecForUI(tool.Kind, tool.Exec)
	}
	// Usage is best-effort decoration. Runtime tool resolution keeps using the plain
	// catalog query, so agent assembly never pays for this aggregate.
	counts, countErr := pg.ToolUsageCounts()
	if countErr != nil {
		log.Printf("[tools] 读取调用统计失败: %v", countErr)
	} else {
		for _, tool := range ts {
			tool.Calls = counts[tool.Key]
		}
	}
	writeJSON(w, 200, map[string]any{"tools": ts})
}

// pgUpdateTool saves the page-editable fields of a built-in tool: description,
// parameter schema (structure is expected unchanged — only per-param description/
// default move), agent binding, and enabled. key is taken from the path and never
// changes (it is welded to the Go handler).
func (s *Server) pgUpdateTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := r.PathValue("key")
	cur, err := pg.GetTool(key)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if cur == nil {
		writeErr(w, 404, "工具不存在: "+key)
		return
	}
	var body struct {
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"schema"`
		Agents      []string        `json:"agents"`
		Enabled     bool            `json:"enabled"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	agents, _ := json.Marshal(body.Agents)
	if err := pg.UpdateTool(key, body.Description, body.Schema, agents, body.Enabled); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// A user edit of the planner's binding opts the whole profile out of code
	// reconciliation. The explicit reset endpoint below opts back in.
	before := false
	for _, a := range cur.Agents {
		if a == "planner" {
			before = true
			break
		}
	}
	after := false
	for _, a := range body.Agents {
		if a == "planner" {
			after = true
			break
		}
	}
	if before != after {
		if pa, err := pg.GetAgentByKey("planner"); err == nil && pa != nil {
			_ = pg.SetAgentToolProfileOrigin(pa.ID, "user")
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgResetToolProfile restores the planner's code-owned tool profile after a
// manual edit. Only planner currently has a system-owned profile.
func (s *Server) pgResetToolProfile(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	if a.Key != "planner" {
		writeErr(w, 400, "只有 planner 有代码托管的工具 profile")
		return
	}
	if err := pg.SetAgentToolProfileOrigin(a.ID, "system"); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, "planner_tool_profile_digest")
	s.reconcilePlannerToolProfile()
	writeJSON(w, 200, map[string]any{"ok": true, "tool_count": len(agent.PlannerDefaultToolKeys())})
}

// pgResetTool overwrites a tool row with its code-defined defaults (description,
// schema, agent binding) and re-enables it — the explicit "恢复默认" action, since
// startup seeding is first-insert-only and never overwrites edits.
func (s *Server) pgResetTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := r.PathValue("key")
	for _, sd := range agent.BuiltinToolSeeds() {
		if sd.Key != key {
			continue
		}
		schema, _ := json.Marshal(sd.Schema)
		agents, _ := json.Marshal(sd.Agents)
		if err := pg.UpsertToolForce(sd.Key, sd.Desc, schema, agents); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	// orchestration tools default-bind to "auto"; platform-management tools are
	// admin-only and reset to an empty binding (never re-exposed to models).
	autoAgents, _ := json.Marshal([]string{"auto"})
	for _, t := range append(s.orchestrationTools(), s.platformTools()...) {
		if t.Name() != key {
			continue
		}
		schema, _ := json.Marshal(t.InputSchema())
		bindings := json.RawMessage(autoAgents)
		if isPlatformManagementTool(t.Name()) {
			bindings = json.RawMessage(`[]`)
		}
		if err := pg.UpsertToolForce(t.Name(), t.Description(), schema, bindings); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	writeErr(w, 404, "非内置工具或不存在: "+key)
}

// ---------- mcp ----------

func validateMCPName(name string) error {
	rs := []rune(name)
	if len(rs) == 0 || !utf8.ValidString(name) {
		return errors.New("请填写合法的 MCP 服务器名称")
	}
	if len(rs) > 48 {
		return errors.New("MCP 名称长度不能超过 48 个字符")
	}
	if strings.Contains(name, "__") {
		return errors.New("MCP 名称不能包含双下划线 __")
	}
	for _, r := range rs {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '/' || r == '\\' || r == ',' {
			return fmt.Errorf("MCP 名称不能包含空白、斜杠、逗号或控制字符：%q", name)
		}
	}
	return nil
}

func validateMCPServer(m *db.MCPServer) error {
	m.Name = strings.TrimSpace(m.Name)
	if err := validateMCPName(m.Name); err != nil {
		return err
	}
	m.Transport = strings.ToLower(strings.TrimSpace(m.Transport))
	switch m.Transport {
	case "stdio":
		m.Command = strings.TrimSpace(m.Command)
		if m.Command == "" {
			return errors.New("stdio 传输必须填写启动命令")
		}
		m.URL = ""
		m.Insecure = false
	case "http", "sse":
		m.URL = strings.TrimSpace(m.URL)
		if m.URL == "" {
			return fmt.Errorf("%s 传输必须填写远程 URL", m.Transport)
		}
		u, err := url.Parse(m.URL)
		if err != nil || u.Host == "" {
			return fmt.Errorf("MCP URL 不可解析：%q", m.URL)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf("MCP URL 仅支持 http/https，收到 %q", u.Scheme)
		}
		m.Command = ""
		m.Args = json.RawMessage("[]")
	default:
		return fmt.Errorf("未知传输方式 %q（仅支持 stdio / http / sse）", m.Transport)
	}
	return nil
}

func mcpDiagnosticHint(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, mcphttp.AllowLocalEnv):
		return fmt.Sprintf("默认禁止连接本机回环或链路本地地址；若确需连接本机 MCP（如 Burp/本地 ScopeSentry），请在启动环境设置 %s=1 后重启服务端。", mcphttp.AllowLocalEnv)
	case strings.Contains(low, "x509") || strings.Contains(low, "tls:"):
		return "TLS 证书校验失败；若远端使用自签证书，请勾选「跳过 TLS 证书校验（自签证书）」。"
	case strings.Contains(low, "http 401") || strings.Contains(low, "http 403"):
		return "远端返回鉴权失败（401/403），请检查请求头中的 Authorization 或 X-API-Key。"
	case strings.Contains(low, "executable file not found") || strings.Contains(low, "no such file"):
		return "服务端未找到目标可执行文件，请检查命令名（如 npx / uvx）是否已在 PATH 中或改填绝对路径。"
	case strings.Contains(msg, "熔断冷却"):
		return "该 MCP 服务器已触发熔断保护；修复底层连通问题后可点「重置熔断」立即恢复试探。"
	case strings.Contains(low, "mcp sse"):
		return "Legacy SSE 握手或事件流失败，请确认 URL 与传输协议（http / sse）是否匹配。"
	}
	return ""
}

func strSlicesEqual(a, b []string) bool {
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

func strMapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func mcpEndpointChanged(prev, next *db.MCPServer) bool {
	if prev == nil || next == nil {
		return true
	}
	if prev.Transport != next.Transport ||
		prev.Command != next.Command ||
		prev.URL != next.URL ||
		prev.Insecure != next.Insecure {
		return true
	}
	if !strSlicesEqual(jsonStrSlice(prev.Args), jsonStrSlice(next.Args)) {
		return true
	}
	return !strMapsEqual(jsonStrMap(prev.Env), jsonStrMap(next.Env))
}

func collectSkillMCPGates(skillDir string) map[string][]string {
	out := map[string][]string{}
	if strings.TrimSpace(skillDir) == "" {
		return out
	}
	reg, err := skill.LoadDir(skillDir)
	if err != nil || reg == nil {
		return out
	}
	for _, sk := range reg.List() {
		for _, srv := range sk.MCPs {
			srv = strings.TrimSpace(srv)
			if srv == "" {
				continue
			}
			out[srv] = append(out[srv], sk.Name)
		}
	}
	for srv := range out {
		sort.Strings(out[srv])
	}
	return out
}

func (s *Server) pgListMCP(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	ms, err := pg.ListMCP()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if ms == nil {
		ms = []*db.MCPServer{}
	}
	// env 里是 Authorization / X-API-Key 这类真凭据，回显前必须掩码（与通知渠道
	// 的 notify.MaskConfig 同一纪律）。前端把掩码值原样提交回来时，SaveMCP 侧
	// 认得出"没改"，保持库中原值。
	for i, m := range ms {
		ms[i] = maskMCPForUI(m)
	}
	// P24：附上每个 server 的并发/熔断快照（UI 显示"熔断中（剩余 Ns）"+ 手动重置）。
	guards := map[string]mcphttp.GuardStatus{}
	for _, st := range mcphttp.GuardStatuses() {
		guards[st.Server] = st
	}
	writeJSON(w, 200, map[string]any{
		"servers":     ms,
		"guards":      guards,
		"skill_gates": collectSkillMCPGates(s.skillDir),
	})
}

// pgResetMCPGuard 手动重置某个 MCP server 的熔断（人修好配置/服务恢复后用）。
func (s *Server) pgResetMCPGuard(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id := parseIntDefault(r.PathValue("id"))
	rows, err := pg.ListMCP()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	name := ""
	for _, row := range rows {
		if row.ID == id {
			name = row.Name
			break
		}
	}
	if name == "" {
		writeErr(w, 404, "MCP 不存在")
		return
	}
	mcphttp.ResetGuard(name)
	writeJSON(w, 200, map[string]any{"reset": true, "server": name,
		"note": "熔断已重置：下一次调用会真实打服务端；若仍不健康会重新计数。"})
}

func (s *Server) saveMCPAndRefresh(ctx context.Context, m *db.MCPServer) (id int64, toolCount int, discoveryErr string, statusCode int, err error) {
	pg := s.m.pg
	if pg == nil {
		return 0, 0, "", 500, errors.New("数据库未初始化")
	}
	isNew := m.ID == 0
	var prev *db.MCPServer
	if !isNew {
		var perr error
		prev, perr = pg.MCPByID(m.ID)
		if perr != nil {
			return 0, 0, "", 500, perr
		}
		if prev == nil {
			return 0, 0, "", 404, errors.New("MCP 不存在")
		}
		m.Env = mergeMaskedEnv(prev.Env, m.Env)
	}
	if err := validateMCPServer(m); err != nil {
		return 0, 0, "", 400, err
	}
	id, err = pg.SaveMCP(m)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return 0, 0, "", 400, fmt.Errorf("MCP 名称 %q 已存在", m.Name)
		}
		return 0, 0, "", 500, err
	}
	m.ID = id

	renamed := prev != nil && prev.Name != m.Name
	endpointChanged := prev == nil || mcpEndpointChanged(prev, m)
	if prev != nil {
		if endpointChanged {
			_ = pg.ClearMCPTools(id)
		} else if renamed {
			_ = pg.RenameMCPToolsPrefix(id, prev.Name, m.Name)
		}
		if renamed || endpointChanged {
			mcphttp.DeleteGuard(prev.Name)
		}
	}
	InvalidateMCPSchemaCache(id)
	bumpMCPConfigEpoch()

	needDiscover := false
	if m.Enabled {
		if isNew || endpointChanged {
			needDiscover = true
		} else {
			summary, _, _ := pg.MCPToolSummary(id)
			needDiscover = len(summary) == 0
		}
	}
	if needDiscover {
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, derr := s.discoverAndCacheMCPCount(dctx, m)
		cancel()
		if derr != nil {
			discoveryErr = derr.Error()
			if hint := mcpDiagnosticHint(derr); hint != "" {
				discoveryErr += "（" + hint + "）"
			}
			log.Printf("[mcp] %s 工具发现失败: %v", m.Name, derr)
		} else {
			toolCount = n
		}
	}
	return id, toolCount, discoveryErr, 200, nil
}

func (s *Server) pgSaveMCP(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	var m db.MCPServer
	if err := decode(r, &m); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	id, toolCount, discoveryErr, code, err := s.saveMCPAndRefresh(r.Context(), &m)
	if err != nil {
		writeErr(w, code, err.Error())
		return
	}
	out := map[string]any{"id": id, "tool_count": toolCount}
	if discoveryErr != "" {
		out["discovery_error"] = discoveryErr
	}
	writeJSON(w, 200, out)
}

func (s *Server) pgTestMCP(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var m db.MCPServer
	if err := decode(r, &m); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if m.ID > 0 {
		prev, perr := pg.MCPByID(m.ID)
		if perr != nil {
			writeErr(w, 500, perr.Error())
			return
		}
		if prev != nil {
			m.Env = mergeMaskedEnv(prev.Env, m.Env)
		}
	}
	if err := validateMCPServer(&m); err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":         false,
			"error":      err.Error(),
			"elapsed_ms": 0,
		})
		return
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	cl, err := connectMCP(ctx, &m)
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":         false,
			"error":      err.Error(),
			"hint":       mcpDiagnosticHint(err),
			"elapsed_ms": time.Since(started).Milliseconds(),
		})
		return
	}
	defer cl.Close()
	ts, err := cl.Tools(ctx)
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":         false,
			"error":      err.Error(),
			"hint":       mcpDiagnosticHint(err),
			"elapsed_ms": time.Since(started).Milliseconds(),
		})
		return
	}
	samples := make([]string, 0, min(len(ts), 10))
	for i := 0; i < len(ts) && i < 10; i++ {
		samples = append(samples, ts[i].Name())
	}
	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"tool_count":   len(ts),
		"sample_tools": samples,
		"elapsed_ms":   time.Since(started).Milliseconds(),
	})
}

func (s *Server) pgDeleteMCP(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	prev, _ := pg.MCPByID(id)
	if err := pg.DeleteMCP(id); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	InvalidateMCPSchemaCache(id)
	bumpMCPConfigEpoch()
	if prev != nil {
		mcphttp.DeleteGuard(prev.Name)
	}
	writeJSON(w, 200, map[string]any{"deleted": id})
}

// pgRefreshMCP re-discovers one MCP's tools on demand and re-caches them, so a
// config change or an earlier discovery failure can be fixed without a restart.
func (s *Server) pgRefreshMCP(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	all, err := pg.ListMCP()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var target *db.MCPServer
	for _, m := range all {
		if m.ID == id {
			target = m
			break
		}
	}
	if target == nil {
		writeErr(w, 404, "MCP 不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if err := s.discoverAndCacheMCP(ctx, target); err != nil {
		msg := "工具发现失败：" + err.Error()
		if h := mcpDiagnosticHint(err); h != "" {
			msg += "（" + h + "）"
		}
		writeErr(w, 502, msg)
		return
	}
	bumpMCPConfigEpoch()
	tools, _ := pg.MCPToolsDetailed(id)
	writeJSON(w, 200, map[string]any{"tools": tools})
}

// pgToggleMCPTool 翻转一个 MCP 工具的**全局**开关（P25）：关掉的工具不再进入任何 Agent
// 的工具面（下一次构建工具面时生效，见 assembly.go 的注入点）。开关只认缓存里的行——
// 名字不在缓存里就 404 说清楚（不是静默成功，也不是静默失败）。
func (s *Server) pgToggleMCPTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id := parseIntDefault(r.PathValue("id"))
	var body struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		writeErr(w, 400, "缺少工具名")
		return
	}
	if err := pg.SetMCPToolEnabled(id, body.Name, body.Enabled); err != nil {
		if errors.Is(err, db.ErrMCPToolNotFound) {
			writeErr(w, 404, err.Error())
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	bumpMCPConfigEpoch()
	writeJSON(w, 200, map[string]any{"ok": true, "name": body.Name, "enabled": body.Enabled})
}

// pgMCPTools returns one MCP's cached tools (name + description) for the detail UI.
func (s *Server) pgMCPTools(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	var tools []db.MCPTool
	var change json.RawMessage
	err := pg.ReadSnapshot(r.Context(), func(view *db.DB) error {
		var e error
		tools, e = view.MCPToolsDetailed(id)
		if e != nil {
			return e
		}
		change, e = view.MCPDiscoveryChange(id)
		return e
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if tools == nil {
		tools = []db.MCPTool{}
	}
	writeJSON(w, 200, map[string]any{"tools": tools, "last_change": change})
}

// ---------- skills (文件系统) ----------

type skillFileNode struct {
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	License       string   `json:"license,omitempty"`
	Compatibility string   `json:"compatibility,omitempty"`
	MCPs          []string `json:"mcps,omitempty"`
	Files         []string `json:"files"`
	// frontmatter 体检（skill_frontmatter.go）：MetaError=前导块不合法（元数据改动会被拒，
	// 因为按 key: value 重排会改坏正文）；MetaWarning=缺 name/description 这类清单问题。
	MetaError   string `json:"meta_error,omitempty"`
	MetaWarning string `json:"meta_warning,omitempty"`
	// Usage ledger (db/skill_usage.go). Calls is 0 and LastUsed nil for a skill that
	// was never invoked — the ledger only has rows for skills agents actually loaded.
	Calls    int        `json:"calls"`
	Tasks    int        `json:"tasks"`
	Agents   []string   `json:"usage_agents"`
	LastUsed *time.Time `json:"last_used,omitempty"`
}

func (s *Server) fsListSkills(w http.ResponseWriter, r *http.Request) {
	_ = safefs.MkdirAll(s.skillDir, 0o755)
	allReg, _ := skill.LoadDir(s.skillDir)
	metaByDir := map[string]skill.Skill{}
	if allReg != nil {
		for _, sk := range allReg.List() {
			if sk.Dir != "" {
				metaByDir[filepath.Base(sk.Dir)] = sk
			}
		}
	}
	entries, err := os.ReadDir(s.skillDir)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// Usage is best-effort decoration: a ledger read failure leaves the counts at
	// zero rather than failing the skill list itself.
	statBySkill := map[string]db.SkillStat{}
	if s.m.pg != nil {
		stats, err := s.m.pg.SkillStats()
		if err != nil {
			log.Printf("[skills] 读取调用统计失败: %v", err)
		}
		for _, st := range stats {
			statBySkill[st.Skill] = st
		}
	}
	nodes := []skillFileNode{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dirName := e.Name()
		node := skillFileNode{Name: dirName, Agents: []string{}}
		if st, ok := statBySkill[dirName]; ok {
			node.Calls, node.Tasks, node.Agents, node.LastUsed = st.Calls, st.Tasks, st.Agents, st.LastUsed
		}
		if meta, ok := metaByDir[dirName]; ok {
			node.Description = meta.Description
			node.License = meta.License
			node.Compatibility = meta.Compatibility
			node.MCPs = meta.MCPs
		}
		node.Files, _ = walkSkillFiles(filepath.Join(s.skillDir, dirName))
		if node.Files == nil {
			node.Files = []string{}
		}
		if raw, rerr := safefs.ReadFile(filepath.Join(s.skillDir, dirName, "SKILL.md")); rerr == nil {
			node.MetaError, node.MetaWarning = skillManifestIssues(raw)
		} else if len(node.Files) == 0 {
			node.MetaWarning = "空技能目录：缺少 SKILL.md，Agent 无法加载该技能"
		} else {
			node.MetaWarning = "缺少 SKILL.md，Agent 无法加载该技能"
		}
		nodes = append(nodes, node)
	}
	writeJSON(w, 200, map[string]any{"skills": nodes})
}

// fsSkillUsage returns one skill's recent invocations, newest first (detail panel).
func (s *Server) fsSkillUsage(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "非法 skill 名")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	calls, err := pg.RecentSkillCalls(name, limit)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"calls": calls})
}

// fsMissingSkills lists skill names agents asked for that do not exist — the gap
// list, i.e. which procedures are worth writing next.
func (s *Server) fsMissingSkills(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	missing, err := pg.MissingSkillStats(limit)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"missing": missing})
}

// cleanStrs trims each string and drops empties.
func cleanStrs(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (s *Server) fsCreateSkill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string   `json:"name"`
		Description   string   `json:"description"`   // required per agentskills.io spec
		License       string   `json:"license"`       // optional
		Compatibility string   `json:"compatibility"` // optional
		MCPs          []string `json:"mcps"`          // optional; MCP servers this skill unlocks
		Instructions  string   `json:"instructions"`  // optional; scaffolded if empty
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !validSkillName(body.Name) {
		writeErr(w, 400, "skill name must be 1-64 lowercase alphanumeric/hyphen characters, not starting/ending/doubling hyphens")
		return
	}
	if strings.TrimSpace(body.Description) == "" {
		writeErr(w, 400, "description is required")
		return
	}
	skillPath := filepath.Join(s.skillDir, body.Name)
	if _, err := os.Stat(skillPath); err == nil {
		writeErr(w, 409, "skill already exists")
		return
	}
	if err := safefs.MkdirAll(skillPath, 0o755); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// Build a spec-compliant SKILL.md (agentskills.io format):
	//   YAML frontmatter: name (required), description (required),
	//                     license, compatibility (optional)
	//   Markdown body:    step-by-step instructions
	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "name: %s\n", body.Name)
	fmt.Fprintf(&sb, "description: %s\n", body.Description)
	if body.License != "" {
		fmt.Fprintf(&sb, "license: %s\n", body.License)
	}
	if body.Compatibility != "" {
		fmt.Fprintf(&sb, "compatibility: %s\n", body.Compatibility)
	}
	// mcps: MCP servers this skill unlocks on load (skill-gated deferred tools).
	if mcps := cleanStrs(body.MCPs); len(mcps) > 0 {
		fmt.Fprintf(&sb, "mcps: %s\n", strings.Join(mcps, ", "))
	}
	sb.WriteString("---\n")
	if strings.TrimSpace(body.Instructions) != "" {
		sb.WriteString(body.Instructions)
	} else {
		// scaffold a minimal Markdown body so the file is immediately useful
		fmt.Fprintf(&sb, "## %s\n\n", body.Name)
		sb.WriteString("<!-- Describe step-by-step instructions in Markdown. -->\n\n")
		sb.WriteString("1. \n2. \n3. \n")
	}
	if err := safefs.WriteFile(filepath.Join(skillPath, "SKILL.md"), []byte(sb.String()), 0o644); err != nil {
		_ = os.RemoveAll(skillPath)
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"name": body.Name})
}

// fsUpdateSkillMeta rewrites the SKILL.md frontmatter fields that are safe to
// change without touching the instruction body: mcps, license, compatibility,
// description. Only fields present in the request body are updated; omitted
// fields are left as-is (the whole frontmatter is reconstructed from the
// parsed values, so the write is a clean replace, not a line-patch).
func (s *Server) fsUpdateSkillMeta(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	var body struct {
		MCPs          *[]string `json:"mcps"`
		Description   *string   `json:"description"`
		License       *string   `json:"license"`
		Compatibility *string   `json:"compatibility"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	skillMD := filepath.Join(s.skillDir, name, "SKILL.md")
	raw, err := safefs.ReadFile(skillMD)
	if err != nil {
		writeErr(w, 404, "skill not found")
		return
	}
	updated, err := rewriteSkillFrontmatter(raw, body.MCPs, body.Description, body.License, body.Compatibility)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := safefs.WriteFile(skillMD, updated, 0o644); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// rewriteSkillFrontmatter parses the SKILL.md YAML frontmatter and replaces the
// fields given as non-nil pointers. The instruction body (after the closing ---) is
// preserved verbatim. Returns an error if the file has no recognisable frontmatter.
func rewriteSkillFrontmatter(content []byte, mcps *[]string, description, license, compatibility *string) ([]byte, error) {
	// 改写前先确认"这段确实形如 frontmatter"：确认不了就拒绝，绝不按 key: value 重排
	// （历史上漏了收口 --- 的文件就是这样被一次界面操作改坏的，见 skill_frontmatter.go）。
	if err := validateSkillFrontmatter(content); err != nil {
		return nil, err
	}
	lines := strings.Split(string(content), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return nil, fmt.Errorf("SKILL.md has no YAML frontmatter")
	}
	fmEnd := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			fmEnd = i
			break
		}
	}
	if fmEnd < 0 {
		return nil, fmt.Errorf("SKILL.md frontmatter is not closed")
	}
	// Collect existing key → value from frontmatter (preserve unknown keys)
	type kv struct{ k, v string }
	var pairs []kv
	for _, l := range lines[1:fmEnd] {
		if idx := strings.IndexByte(l, ':'); idx >= 0 {
			pairs = append(pairs, kv{strings.TrimSpace(l[:idx]), strings.TrimSpace(l[idx+1:])})
		} else if strings.TrimSpace(l) != "" {
			pairs = append(pairs, kv{"", l}) // preserve non-key lines verbatim
		}
	}
	// Apply updates (nil pointer = no change)
	applyStr := func(key string, val *string) {
		if val == nil {
			return
		}
		for i, p := range pairs {
			if p.k == key {
				pairs[i].v = strings.TrimSpace(*val)
				return
			}
		}
		pairs = append(pairs, kv{key, strings.TrimSpace(*val)})
	}
	applyStr("description", description)
	applyStr("license", license)
	applyStr("compatibility", compatibility)
	if mcps != nil {
		cleaned := cleanStrs(*mcps)
		// Remove existing mcps line
		filtered := pairs[:0]
		for _, p := range pairs {
			if p.k != "mcps" {
				filtered = append(filtered, p)
			}
		}
		pairs = filtered
		if len(cleaned) > 0 {
			pairs = append(pairs, kv{"mcps", strings.Join(cleaned, ", ")})
		}
	}
	// Reconstruct
	var sb strings.Builder
	sb.WriteString("---\n")
	for _, p := range pairs {
		if p.k == "" {
			sb.WriteString(p.v)
		} else {
			fmt.Fprintf(&sb, "%s: %s", p.k, p.v)
		}
		sb.WriteByte('\n')
	}
	sb.WriteString("---\n")
	// Body (lines after closing ---)
	if fmEnd+1 < len(lines) {
		sb.WriteString(strings.Join(lines[fmEnd+1:], "\n"))
	}
	return []byte(sb.String()), nil
}

// zip-upload safety caps (defeat zip bombs / runaway archives).
const (
	maxSkillZipBytes   = 20 << 20  // 20MB compressed request body
	maxSkillTotalBytes = 100 << 20 // 100MB total uncompressed
	maxSkillFileBytes  = 20 << 20  // 20MB per extracted file
	maxSkillEntries    = 4000      // max files in the archive
)

// skillNameFromFrontmatter extracts the `name:` value from a SKILL.md's YAML
// frontmatter (the block between the first two `---` lines). "" if absent.
func skillNameFromFrontmatter(md []byte) string {
	lines := strings.Split(string(md), "\n")
	inFM := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "---" {
			if !inFM {
				inFM = true
				continue
			}
			break // end of frontmatter
		}
		if inFM && strings.HasPrefix(t, "name:") {
			v := strings.TrimSpace(strings.TrimPrefix(t, "name:"))
			return strings.Trim(v, `"'`) // name: "中文技能" 也认
		}
	}
	return ""
}

// fsUploadSkill installs a skill from an uploaded .zip. The archive must contain a
// SKILL.md (at the root or under a single top-level dir); the skill name is taken
// from that file's `name:` frontmatter (falling back to the top dir / zip name).
// Zip-slip is defeated by validating every entry path with skillRelPath, and a set
// of size/count caps guard against zip bombs. POST ?overwrite=true replaces an
// existing skill of the same name.
func (s *Server) fsUploadSkill(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSkillZipBytes)
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "缺少上传文件(表单字段 file)或超出大小限制")
		return
	}
	defer file.Close()
	buf, err := io.ReadAll(file)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	zr, err := newSkillZipReader(buf)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// entries carry UTF-8-decoded names (GBK 包也能读) and exclude archiver junk.
	entriesAll := skillZipEntries(zr)
	if err := checkSkillZipMethods(entriesAll); err != nil {
		writeErr(w, 400, err.Error())
		return
	}

	roots := discoverSkillZipRoots(entriesAll)
	if len(roots) == 0 {
		writeErr(w, 400, "压缩包内未找到 SKILL.md")
		return
	}

	type preparedSkill struct {
		name   string
		tmpDir string
		files  int
	}
	_ = safefs.MkdirAll(s.skillDir, 0o755)
	var prepared []preparedSkill
	defer func() {
		for _, p := range prepared {
			if p.tmpDir != "" {
				_ = os.RemoveAll(p.tmpDir)
			}
		}
	}()

	seenNames := map[string]bool{}
	var conflicts []string
	var total int64
	totalEntries := 0
	overwrite := r.URL.Query().Get("overwrite") == "true"

	for _, root := range roots {
		prefix := ""
		if root != "." {
			prefix = root + "/"
		}
		var skillEntry *skillZipEntry
		for i := range entriesAll {
			if entriesAll[i].name == prefix+"SKILL.md" {
				skillEntry = &entriesAll[i]
				break
			}
		}
		if skillEntry == nil {
			writeErr(w, 400, "读取 SKILL.md 失败：未找到入口文件")
			return
		}
		md, err := readZipEntry(skillEntry.f)
		if err != nil {
			writeErr(w, 400, "读取 SKILL.md 失败："+err.Error())
			return
		}
		name := skillNameFromFrontmatter(md)
		if name == "" && prefix != "" {
			name = path.Base(strings.TrimSuffix(prefix, "/"))
		}
		if name == "" && len(roots) == 1 {
			base := path.Base(filepath.ToSlash(hdr.Filename))
			name = strings.TrimSuffix(base, path.Ext(base))
		}
		if !validSkillName(name) {
			writeErr(w, 400, "skill 名称无效（取自 SKILL.md 的 name 字段）："+name+
				"（≤64 字符，字母开头，只能用小写字母/数字/连字符或中文等非 ASCII 字母，不能有空格、点、路径分隔符）")
			return
		}
		if seenNames[name] {
			writeErr(w, 400, "压缩包内存在同名 Skill："+name)
			return
		}
		seenNames[name] = true

		if _, err := os.Stat(filepath.Join(s.skillDir, name)); err == nil && !overwrite {
			conflicts = append(conflicts, name)
		}

		tmp, err := os.MkdirTemp(s.skillDir, ".upload-*")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		p := preparedSkill{name: name, tmpDir: tmp}
		prepared = append(prepared, p)

		for _, e := range entriesAll {
			f := e.f
			// only files under this skill root; skip anything outside it.
			if prefix != "" && !strings.HasPrefix(e.name, prefix) {
				continue
			}
			rel := strings.TrimPrefix(e.name, prefix)
			if rel == "" {
				continue
			}
			clean, msg := skillRelPath(rel)
			if msg != "" {
				writeErr(w, 400, "压缩包含非法路径 "+e.name+"："+msg)
				return
			}
			if totalEntries++; totalEntries > maxSkillEntries {
				writeErr(w, 400, "压缩包文件过多")
				return
			}
			if f.UncompressedSize64 > maxSkillFileBytes {
				writeErr(w, 400, "文件过大："+rel)
				return
			}
			dst := filepath.Join(tmp, clean)
			if err := safefs.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			rc, err := f.Open()
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			perm := os.FileMode(0o644)
			if f.Mode().Perm()&0o111 != 0 {
				perm = 0o755
			}
			out, err := safefs.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				rc.Close()
				writeErr(w, 500, err.Error())
				return
			}
			n, err := io.Copy(out, io.LimitReader(rc, maxSkillFileBytes+1))
			out.Close()
			rc.Close()
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			total += n
			if total > maxSkillTotalBytes {
				writeErr(w, 400, "压缩包解压后过大")
				return
			}
			prepared[len(prepared)-1].files++
		}
		if _, err := os.Stat(filepath.Join(tmp, "SKILL.md")); err != nil {
			writeErr(w, 400, "解压后缺少 SKILL.md")
			return
		}
	}

	if len(conflicts) > 0 {
		writeErr(w, 409, "skill 已存在："+strings.Join(conflicts, ", ")+"（如需覆盖请确认后重试）")
		return
	}

	type installedSkill struct {
		Name  string `json:"name"`
		Files int    `json:"files"`
	}
	installed := make([]installedSkill, 0, len(prepared))
	names := make([]string, 0, len(prepared))
	for i := range prepared {
		p := &prepared[i]
		skillPath := filepath.Join(s.skillDir, p.name)
		if overwrite {
			_ = os.RemoveAll(skillPath)
		}
		if err := os.Rename(p.tmpDir, skillPath); err != nil {
			writeErr(w, 500, "安装失败："+err.Error())
			return
		}
		p.tmpDir = ""
		installed = append(installed, installedSkill{Name: p.name, Files: p.files})
		names = append(names, p.name)
	}

	resp := map[string]any{
		"name":      installed[0].Name,
		"files":     totalEntries,
		"installed": installed,
	}
	if len(names) > 1 {
		resp["names"] = names
	}
	writeJSON(w, 201, resp)
}

func (s *Server) fsDownloadSkill(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	info, err := os.Lstat(filepath.Join(s.skillDir, name))
	if os.IsNotExist(err) {
		writeErr(w, 404, "skill not found")
		return
	}
	if err != nil || !info.IsDir() {
		writeErr(w, 400, "invalid skill directory")
		return
	}
	writeSkillsArchive(w, s.skillDir, []string{name}, name+".zip")
}

func (s *Server) fsDownloadSkills(w http.ResponseWriter, r *http.Request) {
	rawNames := strings.TrimSpace(r.URL.Query().Get("names"))
	var names []string
	if rawNames != "" {
		seen := map[string]bool{}
		for _, part := range strings.Split(rawNames, ",") {
			name := strings.TrimSpace(part)
			if name == "" {
				continue
			}
			if !validSkillName(name) {
				writeErr(w, 400, "invalid skill name: "+name)
				return
			}
			if seen[name] {
				continue
			}
			info, err := os.Lstat(filepath.Join(s.skillDir, name))
			if os.IsNotExist(err) || (err == nil && !info.IsDir()) {
				writeErr(w, 404, "skill not found: "+name)
				return
			}
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			seen[name] = true
			names = append(names, name)
		}
	} else {
		var err error
		names, err = collectSkillDirNames(s.skillDir)
		if err != nil {
			if os.IsNotExist(err) {
				writeErr(w, 404, "暂无可下载的 Skill")
				return
			}
			writeErr(w, 500, err.Error())
			return
		}
	}
	if len(names) == 0 {
		writeErr(w, 404, "暂无可下载的 Skill")
		return
	}
	archiveName := "blade-skills-" + time.Now().Format("20060102") + ".zip"
	if len(names) == 1 {
		archiveName = names[0] + ".zip"
	}
	writeSkillsArchive(w, s.skillDir, names, archiveName)
}

// readZipEntry reads a single entry's bytes (capped). Takes the *zip.File rather than
// a name because zr.Open rejects names that aren't valid UTF-8 (GBK-named archives).
func readZipEntry(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxSkillFileBytes))
}

func (s *Server) fsDeleteSkill(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	if err := pg.DeleteSkillVisibility(name); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := os.RemoveAll(filepath.Join(s.skillDir, name)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": name})
}

// skillPathBlocked lists the ASCII characters a skill-relative path may not contain.
// '\' is a Windows separator; '%' keeps double-URL-encoding tricks from surviving
// (Go's net/http URL-decodes PathValue once — %2F→/ %2e→. — so an attacker sending
// %252e%252e arrives here as the literal "%2e%2e" and is rejected on the '%'); '#'
// and '?' would truncate the path when it travels back through a URL; the rest are
// reserved on Windows filesystems.
const skillPathBlocked = `\%#?*:"<>|`

// skillPathRune reports whether r may appear in a client-supplied skill path.
// It is a blacklist over Unicode rather than an ASCII whitelist so that 中文 (and any
// other script) file names work, while everything that makes path validation hard is
// still refused: control/format characters, look-alike whitespace, separators.
func skillPathRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r == utf8.RuneError:
		return false // NUL & control characters, invalid UTF-8
	case strings.ContainsRune(skillPathBlocked, r):
		return false
	case unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), unicode.Is(unicode.Cs, r):
		return false // zero-width joiners, bidi overrides (RLO 文件名伪装), private use
	case r != ' ' && unicode.IsSpace(r):
		return false // NBSP / 全角空格 之类：看着是空格，其实不是
	}
	return true
}

// maxSkillPathLen caps a relative path so a pathological name can't reach the syscall.
const maxSkillPathLen = 512

// skillRelPath validates a relative file path supplied by the client.
// Returns the cleaned path and an empty error string on success.
// Validation order matters: character check first (before Clean) so encoding tricks
// can't survive normalization.
func skillRelPath(file string) (string, string) {
	// 1. Character check — before normalization. Defeats null bytes, backslash,
	//    '%', control characters and unicode look-alikes; CJK names pass through.
	if file == "" || len(file) > maxSkillPathLen {
		return "", "invalid path: empty or too long"
	}
	if !utf8.ValidString(file) {
		return "", "invalid path: not valid UTF-8"
	}
	for _, r := range file {
		if !skillPathRune(r) {
			return "", "invalid path: illegal character " + strconv.QuoteRune(r)
		}
	}
	// 2. Reject ".." explicitly. With the whitelist above, encoding bypass is already
	//    impossible, but we keep this check so the intent is obvious to reviewers.
	if strings.Contains(file, "..") {
		return "", "invalid path: '..' not allowed"
	}
	// 3. Reject leading slash and empty segments (double slash).
	//    Leading slash would survive filepath.Clean as an absolute path.
	if strings.HasPrefix(file, "/") || strings.Contains(file, "//") {
		return "", "invalid path: must be relative with no empty segments"
	}
	// 4. Normalize and final safety re-check after Clean.
	//    filepath.Clean removes redundant separators and resolves single dots.
	clean := filepath.Clean(file)
	if clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", "invalid path"
	}
	return clean, ""
}

// walkSkillFiles returns all files under root (relative to root), sorted,
// including files in subdirectories (scripts/, references/, assets/, etc.).
// walkSkillFiles returns all entries under root relative to root.
// Directories are included with a trailing "/" so the frontend can distinguish
// them from files and render empty folders in the tree.
func walkSkillFiles(root string) ([]string, error) {
	var entries []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable entries
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil || rel == "." {
			return nil
		}
		if d.IsDir() {
			entries = append(entries, rel+"/")
		} else {
			entries = append(entries, rel)
		}
		return nil
	})
	return entries, err
}

func (s *Server) fsListFiles(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	dirPath := filepath.Join(s.skillDir, name)
	if _, err := os.Stat(dirPath); os.IsNotExist(err) {
		writeErr(w, 404, "skill not found")
		return
	}
	files, err := walkSkillFiles(dirPath)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if files == nil {
		files = []string{}
	}
	writeJSON(w, 200, map[string]any{"files": files})
}

func (s *Server) fsReadFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	file, errMsg := skillRelPath(r.PathValue("file"))
	if errMsg != "" {
		writeErr(w, 400, errMsg)
		return
	}
	data, err := safefs.ReadFile(filepath.Join(s.skillDir, name, file))
	if os.IsNotExist(err) {
		writeErr(w, 404, "file not found")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"content": string(data), "file": file})
}

func (s *Server) fsWriteFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	file, errMsg := skillRelPath(r.PathValue("file"))
	if errMsg != "" {
		writeErr(w, 400, errMsg)
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	skillPath := filepath.Join(s.skillDir, name)
	if _, err := os.Stat(skillPath); os.IsNotExist(err) {
		writeErr(w, 404, "skill not found")
		return
	}
	fullPath := filepath.Join(skillPath, file)
	// create parent subdirectory if needed (e.g. scripts/, references/, assets/)
	if err := safefs.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := safefs.WriteFile(fullPath, []byte(body.Content), 0o644); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) fsCreateDir(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	dir, errMsg := skillRelPath(body.Path)
	if errMsg != "" {
		writeErr(w, 400, errMsg)
		return
	}
	skillPath := filepath.Join(s.skillDir, name)
	if _, err := os.Stat(skillPath); os.IsNotExist(err) {
		writeErr(w, 404, "skill not found")
		return
	}
	if err := safefs.MkdirAll(filepath.Join(skillPath, dir), 0o755); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"dir": dir})
}

func (s *Server) fsDeletePath(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	file, errMsg := skillRelPath(r.PathValue("file"))
	if errMsg != "" {
		writeErr(w, 400, errMsg)
		return
	}
	fullPath := filepath.Join(s.skillDir, name, file)
	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
		writeErr(w, 404, "not found")
		return
	}
	if err := os.RemoveAll(fullPath); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": file})
}

// ---------- skill visibility ----------

func (s *Server) pgSkillVisibility(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	agents, err := pg.SkillAgents(r.PathValue("name"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"agents": idStrings(agents)})
}

func (s *Server) pgToggleSkillVisibility(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		AgentID   int64  `json:"agent_id,string"`
		SkillName string `json:"skill_name"`
		Visible   bool   `json:"visible"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.ToggleSkillVisibility(body.AgentID, body.SkillName, body.Visible); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- visibility (MCP resource side + toggle) ----------

func (s *Server) pgResourceVisibility(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	agents, err := pg.ResourceAgents(r.PathValue("kind"), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"agents": idStrings(agents)})
}

func (s *Server) pgToggleVisibility(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		AgentID    int64  `json:"agent_id,string"`
		Kind       string `json:"kind"`
		ResourceID int64  `json:"resource_id"`
		Visible    bool   `json:"visible"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.ToggleVisibility(body.AgentID, body.Kind, body.ResourceID, body.Visible); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- llm profiles ----------

func (s *Server) pgListProfiles(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	ps, err := pg.ListProfiles()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"profiles": llmProfileDTOs(ps)})
}

func parseLLMProxyURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("代理地址格式错误: %q", s)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	default:
		return nil, fmt.Errorf("不支持的代理协议 %q（仅支持 http/https/socks5）", u.Scheme)
	}
}

func validateAndNormalizeProfile(p *db.LLMProfile) (int, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return 400, fmt.Errorf("配置名称不能为空")
	}
	p.Model = strings.TrimSpace(p.Model)
	if p.Model == "" {
		return 400, fmt.Errorf("模型名称不能为空")
	}
	p.Format = strings.TrimSpace(p.Format)
	switch p.Format {
	case "openai", "anthropic", "openai-responses":
	default:
		return 400, fmt.Errorf("不支持的格式 %q（必须是 anthropic / openai / openai-responses）", p.Format)
	}
	p.BaseURL = strings.TrimSpace(p.BaseURL)
	if p.BaseURL != "" {
		bu, err := url.Parse(p.BaseURL)
		if err != nil || bu.Host == "" || (bu.Scheme != "http" && bu.Scheme != "https") {
			return 400, fmt.Errorf("Base URL 格式错误（需以 http:// 或 https:// 开头）")
		}
	}
	p.Proxy = strings.TrimSpace(p.Proxy)
	if _, err := parseLLMProxyURL(p.Proxy); err != nil {
		return 400, err
	}
	if math.IsNaN(p.RatePerSecond) || math.IsInf(p.RatePerSecond, 0) || p.RatePerSecond < 0 ||
		math.IsNaN(p.RatePerMinute) || math.IsInf(p.RatePerMinute, 0) || p.RatePerMinute < 0 {
		return 400, fmt.Errorf("限速必须是非负有限数字")
	}
	if p.ContextWindowK < 0 || p.ContextWindowK > 1000 {
		return 400, fmt.Errorf("上下文窗口(K)必须在 0 到 1000 之间")
	}
	p.ThinkingType = strings.TrimSpace(p.ThinkingType)
	switch p.ThinkingType {
	case "", "disabled", "enabled", "adaptive":
	default:
		return 400, fmt.Errorf("思考开关 thinking_type 取值无效: %q", p.ThinkingType)
	}
	if p.ThinkingType == "adaptive" && p.Format != "anthropic" {
		return 400, fmt.Errorf("仅 anthropic 格式支持 adaptive 自适应思考")
	}
	if p.ThinkingBudgetTokens < 0 {
		p.ThinkingBudgetTokens = 0
	}
	p.ReasoningEffort = strings.TrimSpace(p.ReasoningEffort)
	switch p.ReasoningEffort {
	case "", "none", "minimal", "low", "medium", "high", "xhigh", "max":
	default:
		return 400, fmt.Errorf("思考强度 reasoning_effort 取值无效: %q", p.ReasoningEffort)
	}
	if p.MaxTokens < 0 {
		p.MaxTokens = 0
	}
	p.MaxTokensField = strings.TrimSpace(p.MaxTokensField)
	if p.Format != "openai" || p.MaxTokensField != llm.MaxTokensFieldCompletion {
		p.MaxTokensField = ""
	}
	p.CacheBreakpoints = strings.TrimSpace(p.CacheBreakpoints)
	p.CacheTTL = strings.TrimSpace(p.CacheTTL)
	p.PromptCacheRetention = strings.TrimSpace(p.PromptCacheRetention)
	if p.Format == "anthropic" {
		switch p.CacheBreakpoints {
		case "system":
		case "", "rolling":
			p.CacheBreakpoints = "rolling"
		default:
			p.CacheBreakpoints = "rolling"
		}
		if p.CacheTTL != "5m" && p.CacheTTL != "1h" {
			p.CacheTTL = "1h"
		}
		p.PromptCacheRetention = ""
		if p.ThinkingType == "enabled" && p.ThinkingBudgetTokens > 0 {
			if p.ThinkingBudgetTokens < 1024 {
				return 400, fmt.Errorf("思考预算 thinking_budget_tokens 启用时至少为 1024（0 = 不发送）")
			}
			if p.MaxTokens > 0 && p.MaxTokens <= p.ThinkingBudgetTokens {
				return 400, fmt.Errorf("输出上限 (max_tokens=%d) 必须大于思考预算 (thinking_budget_tokens=%d)", p.MaxTokens, p.ThinkingBudgetTokens)
			}
		}
	} else {
		p.ThinkingBudgetTokens = 0
		p.CacheBreakpoints = ""
		p.CacheTTL = ""
		p.InputTokensIncludesCache = false
		p.PreserveThinkingBlocks = false
		if p.PromptCacheRetention != "in_memory" && p.PromptCacheRetention != "24h" {
			p.PromptCacheRetention = ""
		}
	}
	return 0, nil
}

func (s *Server) pgSaveProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	// APIKey has json:"-" on db.LLMProfile so it is never leaked to the UI on
	// read; accept it here via a sibling field for create/update. Streaming is a
	// *bool shadowing the embedded json:"streaming": an absent field must default
	// to streaming (true), which a plain bool zero value (false = non-streaming)
	// would get wrong — legacy/partial clients that never send it stay streaming.
	var body struct {
		db.LLMProfile
		APIKey    string `json:"api_key"`
		Streaming *bool  `json:"streaming"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p := body.LLMProfile
	p.APIKey = strings.TrimSpace(body.APIKey)
	p.Streaming = body.Streaming == nil || *body.Streaming
	// An absent custom_headers field (older client) must preserve the saved map;
	// an explicit {} clears it. Validate here so a bad header name is a 400, not a
	// generic 500 from SaveProfile.
	if p.CustomHeaders == nil && p.ID > 0 {
		if old, err := pg.ProfileByID(p.ID); err == nil && old != nil {
			p.CustomHeaders = old.CustomHeaders
		}
	}
	if _, err := db.NormalizeCustomHeaders(p.CustomHeaders); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if status, err := validateAndNormalizeProfile(&p); err != nil {
		writeErr(w, status, err.Error())
		return
	}
	id, err := pg.SaveProfile(&p)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeErr(w, 409, fmt.Sprintf("配置名称 %q 已存在", p.Name))
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	// Editing a profile rebuilds any task pinned to it on its next round. Reapply
	// the active profile too: the global fallback and explicit task chains must
	// repopulate the same provider-cache entry and therefore share one limiter.
	s.invalidateProfileAgents()
	// Hot-apply. Not just when the ACTIVE profile changed: with failover on, any
	// profile's key/model/priority/pool_exclude edit reshapes the chain, so the
	// engine's provider has to be rebuilt either way.
	s.reapplyActiveProfile()
	writeJSON(w, 200, map[string]any{"id": id})
}

// pgGetLLMRetryPolicy 返回全局重试策略(五层各自的次数+间隔)。未配置过 → 全零，
// 前端把零显示成「默认」。
func (s *Server) pgGetLLMRetryPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	writeJSON(w, 200, pg.LLMRetryPolicy())
}

// pgSaveLLMRetryPolicy 保存全局重试策略。三个「跟着端点走」的层(建连/空响应/同
// provider 安全窗口)是 provider 的构建参数或调用参数，改完必须让缓存里的 provider
// 重建；熔断参数则直接推给进程级 Registry。
func (s *Server) pgSaveLLMRetryPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var pol db.LLMRetryPolicy
	if err := decode(r, &pol); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SetLLMRetryPolicy(pol); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.applyRetryPolicy()
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	writeJSON(w, 200, pg.LLMRetryPolicy())
}

func (s *Server) pgDeleteProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	if err := pg.DeleteProfileContext(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, db.ErrActiveLLMProfileDelete):
			writeErr(w, 409, "当前激活的 LLM 配置不能删除，请先激活其他配置")
		case errors.Is(err, db.ErrLLMProfileReferencesChanged):
			writeErr(w, 409, "LLM 配置正在被任务或会话修改，请重试")
		case errors.Is(err, context.DeadlineExceeded):
			writeErr(w, 409, "等待 LLM 配置引用释放超时，请重试")
		case errors.Is(err, db.ErrLLMProfileNotFound):
			writeErr(w, 404, err.Error())
		default:
			writeErr(w, 500, err.Error())
		}
		return
	}
	s.invalidateProfileAgents()  // drop cached agents for the removed profile
	s.providers.health.Reset(id) // its breaker state is meaningless now (row is FK-cascaded away)
	s.restoreTasksAfterProfileDelete(pg)
	// Cache invalidation also removed the active profile's shared provider entry.
	// Reapply after task-state sync so the wake-up observes the post-delete chain.
	s.reapplyActiveProfile()
	writeJSON(w, 200, map[string]any{"deleted": id})
}

func (s *Server) restoreTasksAfterProfileDelete(pg *db.DB) {
	for _, task := range s.m.List() {
		if taskID, err := strconv.ParseInt(task.ID, 10, 64); err == nil {
			if pt, err := pg.GetTask(taskID); err == nil && pt != nil {
				s.syncTaskLLMState(pt)
				// Deleting the active entry may advance the task to a ready successor,
				// or clear the explicit chain and restore its Agent/global fallback.
				// Resume only intents that were blocked by the exhausted chain; a
				// paused task remains paused and terminal tasks remain immutable.
				if !isTerminalStatus(task.lifecycleSnapshot().Status) && s.taskRuntimeAvailable(task, "planner", "worker") {
					if reopened, reopenErr := task.Store.ReopenIntentsByBlockedReason(db.IntentBlockedLLMQuota); reopenErr != nil {
						log.Printf("[llm-profile] task %s reopen quota-blocked intents after profile delete: %v", task.ID, reopenErr)
					} else if reopened > 0 {
						task.NotifyWorkers()
					}
				}
				task.Notify()
			}
		}
	}
}

func (s *Server) pgActivateProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		ID int64 `json:"id"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p, err := pg.ProfileByID(body.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if p == nil {
		writeErr(w, 404, "LLM 配置不存在")
		return
	}
	if strings.TrimSpace(p.APIKey) == "" {
		writeErr(w, 400, "该配置未填写 API Key，无法设为激活")
		return
	}
	if err := pg.SetActiveProfile(body.ID); err != nil {
		if errors.Is(err, db.ErrLLMProfileNotFound) {
			writeErr(w, 404, "LLM 配置不存在")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	s.invalidateProfileAgents() // active change may affect pinned-task fallbacks
	s.reapplyActiveProfile()    // switch the running engine to the newly activated profile
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgLLMPoolStatus reports the failover ("轮询") switches, the resolved chain order
// and every profile's circuit-breaker state — what the LLM page renders as the
// "轮询顺序" strip and the per-card health badges.
func (s *Server) pgLLMPoolStatus(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	writeJSON(w, 200, s.llmPoolStatus())
}

// pgLLMPoolReset clears a tripped profile's circuit breaker so the next call
// tries it again immediately ("立即恢复"). id=0 clears every profile.
func (s *Server) pgLLMPoolReset(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		ID int64 `json:"id"` // 0 / omitted = all
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if body.ID > 0 {
		s.providers.health.Reset(body.ID)
	} else {
		for id := range s.providers.health.Snapshot() {
			s.providers.health.Reset(id)
		}
	}
	writeJSON(w, 200, s.llmPoolStatus())
}

// pgLLMPoolUpdateMembers atomically updates priority and pool_exclude for a
// batch of LLM profiles, then rebuilds the shared failover pool once.
func (s *Server) pgLLMPoolUpdateMembers(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		Members []struct {
			ProfileID   json.RawMessage `json:"profile_id"`
			ID          json.RawMessage `json:"id"`
			Priority    int             `json:"priority"`
			PoolExclude bool            `json:"pool_exclude"`
		} `json:"members"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(body.Members) == 0 {
		writeErr(w, 400, "members cannot be empty")
		return
	}
	updates := make([]db.PoolMemberUpdate, 0, len(body.Members))
	for _, m := range body.Members {
		raw := m.ProfileID
		if len(raw) == 0 {
			raw = m.ID
		}
		var id int64
		if len(raw) > 0 {
			trimmed := strings.Trim(strings.TrimSpace(string(raw)), `"`)
			parsed, err := strconv.ParseInt(trimmed, 10, 64)
			if err != nil || parsed <= 0 {
				writeErr(w, 400, fmt.Sprintf("invalid profile id %s", string(raw)))
				return
			}
			id = parsed
		}
		if id <= 0 {
			writeErr(w, 400, "profile_id must be positive")
			return
		}
		updates = append(updates, db.PoolMemberUpdate{
			ID:          id,
			Priority:    m.Priority,
			PoolExclude: m.PoolExclude,
		})
	}
	if err := pg.UpdatePoolMembers(updates); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	writeJSON(w, 200, s.llmPoolStatus())
}

type poolChainTestResult struct {
	ProfileID string `json:"profile_id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Format    string `json:"format"`
	Order     int    `json:"order"`
	Active    bool   `json:"active"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Reply     string `json:"reply,omitempty"`
	Error     string `json:"error,omitempty"`
}

// pgLLMPoolTestChain probes every enabled member in the active failover chain
// (active first, then non-excluded keyed profiles) to verify end-to-end backup readiness.
func (s *Server) pgLLMPoolTestChain(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profs, err := pg.PoolProfiles()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	results := make([]poolChainTestResult, len(profs))
	if len(profs) > 0 {
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i, p := range profs {
			i, p := i, p
			results[i] = poolChainTestResult{
				ProfileID: i64s(p.ID),
				Name:      p.Name,
				Model:     p.Model,
				Format:    p.Format,
				Order:     i + 1,
				Active:    p.IsDefault,
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-r.Context().Done():
					results[i].Error = r.Context().Err().Error()
					return
				}
				cfg := s.profileToAgentConfig(p)
				lat, reply, testErr := agent.TestConnection(r.Context(), cfg)
				results[i].LatencyMS = lat.Milliseconds()
				if testErr != nil {
					results[i].Error = testErr.Error()
					return
				}
				results[i].OK = true
				results[i].Reply = truncateReply(reply)
			}()
		}
		wg.Wait()
	}
	writeJSON(w, 200, map[string]any{
		"tested_at": time.Now().UTC().Format(time.RFC3339),
		"results":   results,
	})
}

// pgListModels fetches available models from the provider's API endpoint.
// Supports OpenAI-format (GET /models) and Anthropic-format (GET /v1/models); for
// Anthropic-compatible third parties (e.g. DeepSeek) whose model list lives only on
// the OpenAI path, it falls back to the OpenAI endpoint at the stripped root.
func (s *Server) pgListModels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider      string            `json:"provider"` // "openai" | "anthropic"
		BaseURL       string            `json:"base_url"`
		APIKey        string            `json:"api_key"`
		Proxy         string            `json:"proxy"`
		ProfileID     *int64            `json:"profile_id"` // fallback: use stored key from this profile
		CustomHeaders map[string]string `json:"custom_headers"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// Resolve API key: form input > profile stored key.
	apiKey := strings.TrimSpace(req.APIKey)
	headers, err := db.NormalizeCustomHeaders(req.CustomHeaders)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.ProfileID != nil {
		if p, err := s.m.pg.ProfileByID(*req.ProfileID); err == nil && p != nil {
			if apiKey == "" {
				apiKey = p.APIKey
			}
			if req.CustomHeaders == nil {
				headers = p.CustomHeaders
			}
		}
	}
	if apiKey == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "未提供 API Key"})
		return
	}

	baseURL := strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	provider := strings.TrimSpace(req.Provider)

	// Candidate endpoints to try in order. Some Anthropic-compatible providers
	// (e.g. DeepSeek) implement /v1/messages under an /anthropic path but expose
	// the model list only on their OpenAI-format path — so for anthropic we fall
	// back to the OpenAI endpoint at the stripped root.
	type candidate struct {
		url string
		hdr http.Header
	}
	bearerHdr := func() http.Header {
		h := http.Header{}
		h.Set("Authorization", "Bearer "+apiKey)
		return h
	}
	anthropicHdr := func() http.Header {
		h := http.Header{}
		h.Set("x-api-key", apiKey)
		h.Set("anthropic-version", "2023-06-01")
		return h
	}

	var candidates []candidate
	switch provider {
	case "openai", "openai-responses":
		// Responses API shares the OpenAI model list at /v1/models; tolerate a full
		// endpoint URL of either format.
		if baseURL == "" {
			baseURL = "https://api.openai.com/v1"
		}
		b := agent.NormalizeBaseURL(provider, baseURL)
		candidates = append(candidates, candidate{b + "/models", bearerHdr()})
	default: // anthropic
		if baseURL == "" {
			baseURL = "https://api.anthropic.com"
		}
		b := agent.NormalizeBaseURL("anthropic", baseURL)
		candidates = append(candidates,
			candidate{b + "/v1/models", anthropicHdr()},
			candidate{b + "/v1/models", bearerHdr()},
		)
		// Fallback for Anthropic-compatible third parties whose model list lives on
		// the OpenAI path: strip a trailing /anthropic and try the OpenAI endpoint.
		if root := strings.TrimRight(strings.TrimSuffix(b, "/anthropic"), "/"); root != b {
			candidates = append(candidates,
				candidate{root + "/models", bearerHdr()},
				candidate{root + "/v1/models", bearerHdr()},
			)
		}
	}

	// Build HTTP client with optional proxy (fail closed on malformed proxy URL).
	proxyURL, err := parseLLMProxyURL(req.Proxy)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	transport := &http.Transport{}
	if proxyURL != nil {
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}

	// Try each candidate; return the first that yields a non-empty model list.
	var lastErr string
	emptyOK := false
	for _, c := range candidates {
		httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, c.url, nil)
		if err != nil {
			lastErr = "构建请求失败: " + err.Error()
			continue
		}
		for k, v := range headers {
			httpReq.Header.Set(k, v)
		}
		// Apply auth/protocol headers without discarding profile custom_headers.
		for k, vals := range c.hdr {
			httpReq.Header[k] = append([]string(nil), vals...)
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			lastErr = "请求失败: " + err.Error()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Sprintf("API 返回 %d: %s", resp.StatusCode, string(body[:min(len(body), 512)]))
			continue
		}
		// Both OpenAI and Anthropic return {"data": [{"id": "..."},...]}.
		var parsed struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			lastErr = "解析响应失败: " + err.Error()
			continue
		}
		models := make([]string, 0, len(parsed.Data))
		for _, m := range parsed.Data {
			if m.ID != "" {
				models = append(models, m.ID)
			}
		}
		if len(models) > 0 {
			writeJSON(w, 200, map[string]any{"ok": true, "models": models})
			return
		}
		emptyOK = true // 200 but no model ids — keep trying other candidates
	}
	if emptyOK {
		writeJSON(w, 200, map[string]any{"ok": true, "models": []string{}})
		return
	}
	if lastErr == "" {
		lastErr = "未获取到模型列表"
	}
	writeJSON(w, 200, map[string]any{"ok": false, "error": lastErr})
}

// --- prompt template helpers (Go text/template + catalog 白名单) ---

// globalPromptVars are runtime variables available to EVERY agent (built-in and
// custom) regardless of its per-agent catalog. Each agent's render path fills them
// (see agent.nowStr, rendered fresh each turn), so a prompt may always reference
// {{.Now}}. 它只到天：system prompt 在 prompt cache 的前缀里，带时分秒会让每次调用都
// 全量 miss（详见 agent.nowStr 的注释）。
var globalPromptVars = []db.PromptVar{
	{Name: "Now", Description: "服务端当前日期（只到天；放进 system prompt 不会破坏 prompt cache——带时分秒会）", Example: "2026-08-11", Source: "runtime"},
	{Name: "DataDir", Description: "服务端数据根目录（所有任务/会话产物的根；各 agent 实际写盘在其下的子目录，如 <DataDir>/<taskID>）", Example: "/app/data", Source: "runtime"},
}

// withGlobalVars appends the universal runtime vars onto an agent's own catalog,
// so validation / the UI variable list / preview all recognize {{.Now}} etc.
// A stored catalog entry that collides with a global name is dropped: the global
// runtime var is authoritative (it's what the render path actually resolves), and
// this keeps the returned list name-unique so the UI never sees duplicate keys.
func withGlobalVars(vars []db.PromptVar) []db.PromptVar {
	globalNames := make(map[string]bool, len(globalPromptVars))
	for _, g := range globalPromptVars {
		globalNames[g.Name] = true
	}
	out := make([]db.PromptVar, 0, len(vars)+len(globalPromptVars))
	for _, v := range vars {
		if globalNames[v.Name] {
			continue // shadowed by the authoritative global runtime var
		}
		out = append(out, v)
	}
	return append(out, globalPromptVars...)
}

// validateTemplate parses the template and rejects any {{.Var}} not in the catalog.
// Returns "" if valid, otherwise an error message.
func validateTemplate(tmpl string, catalog []db.PromptVar) string {
	t, err := template.New("p").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "模板语法错误: " + err.Error()
	}
	allowed := map[string]bool{}
	for _, v := range catalog {
		allowed[v.Name] = true
	}
	for _, name := range templateFields(t) {
		if !allowed[name] {
			return "变量 {{." + name + "}} 不在该 agent 允许列表"
		}
	}
	return ""
}

// renderPrompt renders with example values (catalog example overridden by sample).
func renderPrompt(tmpl string, catalog []db.PromptVar, sample map[string]string) (string, error) {
	t, err := template.New("p").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", err
	}
	data := map[string]any{}
	for _, v := range catalog {
		data[v.Name] = v.Example
	}
	for k, val := range sample {
		data[k] = val
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// templateFields returns the distinct top-level {{.X}} field names referenced by
// the template (used to validate against the catalog whitelist).
func templateFields(t *template.Template) []string {
	seen := map[string]bool{}
	var out []string
	collect := func(p *parse.PipeNode) {
		if p == nil {
			return
		}
		for _, cmd := range p.Cmds {
			for _, arg := range cmd.Args {
				if f, ok := arg.(*parse.FieldNode); ok && len(f.Ident) > 0 && !seen[f.Ident[0]] {
					seen[f.Ident[0]] = true
					out = append(out, f.Ident[0])
				}
			}
		}
	}
	var walk func(n parse.Node)
	walk = func(n parse.Node) {
		switch x := n.(type) {
		case *parse.ListNode:
			if x == nil {
				return
			}
			for _, c := range x.Nodes {
				walk(c)
			}
		case *parse.ActionNode:
			collect(x.Pipe)
		case *parse.IfNode:
			collect(x.Pipe)
			walk(x.List)
			walk(x.ElseList)
		case *parse.RangeNode:
			collect(x.Pipe)
			walk(x.List)
			walk(x.ElseList)
		case *parse.WithNode:
			collect(x.Pipe)
			walk(x.List)
			walk(x.ElseList)
		}
	}
	if t.Tree != nil {
		walk(t.Tree.Root)
	}
	return out
}
