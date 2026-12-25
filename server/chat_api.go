// 主 agent 会话：列表、新建、发消息、停止、状态。
// 从 server.go 拆出：纯搬运，零行为变化。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intercept"
	"github.com/lin9527ya/blade/llmrec"
)

// mainSessions lists the task's main-agent conversation segments (newest-first) and
// the current one. The frontend renders these as switchable sessions under 主 Agent.
func (s *Server) mainSessions(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	list, err := t.Store.ListMainSessions()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	current := 0
	if len(list) > 0 {
		current = list[0].Seq // newest-first
	}
	writeJSON(w, 200, map[string]any{"sessions": list, "current": current})
}

// newMainSession starts a fresh main-agent conversation segment. Only the segment
// counter advances — the task's exploration graph, assets and goal are untouched, so
// the main agent continues over the same task with a clean transcript/context.
func (s *Server) newMainSession(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, 409, "任务正在删除，无法新建会话")
		return
	}
	m, err := t.Store.NewMainSession()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"seq": m.Seq, "created_at": rfc3339(m.CreatedAt), "current": m.Seq})
}

// deleteMainSession deletes an extra main-agent session segment (seq >= 1).
// Base segment 0 is protected; if the deleted segment is currently running,
// its turn is cancelled first and awaited before cleaning DB rows and disk artifacts.
func (s *Server) deleteMainSession(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	seq, err := strconv.Atoi(strings.TrimSpace(r.PathValue("seq")))
	if err != nil {
		writeErr(w, 400, "invalid main session seq")
		return
	}
	if seq <= 0 {
		writeErr(w, 400, "默认主 Agent 会话不可删除")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, 409, "任务正在删除，无法删除会话")
		return
	}

	key := mainSegKey{taskID: t.ID, seg: seq}
	s.chatRuns.mu.Lock()
	if s.engine.IsDeleting(t.ID) {
		s.chatRuns.mu.Unlock()
		writeErr(w, 409, "任务正在删除，无法删除会话")
		return
	}
	s.ensureChatMapsLocked()
	if s.chatRuns.deletingSeg[key] {
		s.chatRuns.mu.Unlock()
		writeErr(w, 409, "该主 Agent 会话正在删除，请稍候")
		return
	}
	s.chatRuns.deletingSeg[key] = true
	s.clearSegMainCallbacksLocked(key)
	var activeCancel context.CancelCauseFunc
	var activeDone chan struct{}
	if s.chatRuns.busy[t.ID] && s.chatRuns.meta[t.ID].seg == seq {
		activeCancel = s.chatRuns.cancel[t.ID]
		activeDone = s.chatRuns.done[t.ID]
		delete(s.chatRuns.steer, t.ID)
	}
	s.chatRuns.mu.Unlock()
	defer func() {
		s.chatRuns.mu.Lock()
		delete(s.chatRuns.deletingSeg, key)
		s.chatRuns.mu.Unlock()
	}()

	if activeCancel != nil {
		activeCancel(agent.AbortChatStoppedByUser)
	}
	if activeDone != nil {
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-activeDone:
			timer.Stop()
		case <-timer.C:
			writeErr(w, 409, "主 Agent 会话正在停止中，请稍后重试")
			return
		}
	} else {
		s.chatRuns.mu.Lock()
		stillBusy := s.chatRuns.busy[t.ID] && s.chatRuns.meta[t.ID].seg == seq
		s.chatRuns.mu.Unlock()
		if stillBusy {
			writeErr(w, 409, "主 Agent 会话正在运行，请先停止当前执行")
			return
		}
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, 409, "任务正在删除，无法删除会话")
		return
	}

	deleted, currentSeg, err := t.Store.DeleteMainSession(seq)
	if err != nil {
		if errors.Is(err, db.ErrInvalidMainSessionDelete) {
			writeErr(w, 400, "默认主 Agent 会话不可删除")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	if !deleted {
		writeErr(w, 404, fmt.Sprintf("主 Agent 会话 #%d 不存在或已被删除", seq))
		return
	}

	s.removeSessionArtifacts(agent.MainSessionID(t.ExpID, seq))
	writeJSON(w, 200, map[string]any{"deleted": seq, "current": currentSeg})
}

func (s *Server) removeSessionArtifacts(sessionID string) {
	if s.m == nil || s.m.dir == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	txRoot := filepath.Join(s.m.dir, "transcripts")
	txFile := transcript.NewStore(txRoot).MainPath(sessionID)
	if pathWithin(txRoot, txFile) {
		if err := os.Remove(txFile); err != nil && !os.IsNotExist(err) {
			log.Printf("[main-session %s] remove transcript %s failed: %v", sessionID, txFile, err)
		}
	}
	txSide := filepath.Join(txRoot, sessionID)
	if pathWithin(txRoot, txSide) {
		if err := os.RemoveAll(txSide); err != nil {
			log.Printf("[main-session %s] remove sidechain %s failed: %v", sessionID, txSide, err)
		}
	}
	noaRoot := filepath.Join(s.m.dir, "noa")
	noaDir := filepath.Join(noaRoot, sessionID)
	if pathWithin(noaRoot, noaDir) {
		if err := os.RemoveAll(noaDir); err != nil {
			log.Printf("[main-session %s] remove noa archive %s failed: %v", sessionID, noaDir, err)
		}
	}
}

func (s *Server) ensureChatMapsLocked() {
	if s.chatRuns.busy == nil {
		s.chatRuns.busy = map[string]bool{}
	}
	if s.chatRuns.cancel == nil {
		s.chatRuns.cancel = map[string]context.CancelCauseFunc{}
	}
	if s.chatRuns.done == nil {
		s.chatRuns.done = map[string]chan struct{}{}
	}
	if s.chatRuns.deletingSeg == nil {
		s.chatRuns.deletingSeg = map[mainSegKey]bool{}
	}
	if s.chatRuns.meta == nil {
		s.chatRuns.meta = map[string]chatRunMeta{}
	}
	if s.chatRuns.steer == nil {
		s.chatRuns.steer = map[string][]string{}
	}
	if s.chatRuns.callbackPending == nil {
		s.chatRuns.callbackPending = map[mainSegKey][]mainCallbackEvent{}
	}
	if s.chatRuns.callbackTimers == nil {
		s.chatRuns.callbackTimers = map[mainSegKey]*time.Timer{}
	}
	if s.chatRuns.autoRelayDepth == nil {
		s.chatRuns.autoRelayDepth = map[mainSegKey]int{}
	}
}

func (s *Server) clearTaskChatLocked(taskID string) {
	delete(s.chatRuns.busy, taskID)
	delete(s.chatRuns.cancel, taskID)
	delete(s.chatRuns.meta, taskID)
	delete(s.chatRuns.steer, taskID)
	if ch := s.chatRuns.done[taskID]; ch != nil {
		close(ch)
		delete(s.chatRuns.done, taskID)
	}
}

func (s *Server) popMainSteer(taskID int64) (string, bool) {
	key := strconv.FormatInt(taskID, 10)
	s.chatRuns.mu.Lock()
	defer s.chatRuns.mu.Unlock()
	q := s.chatRuns.steer[key]
	if len(q) == 0 {
		return "", false
	}
	msg := q[0]
	if len(q) == 1 {
		delete(s.chatRuns.steer, key)
	} else {
		s.chatRuns.steer[key] = q[1:]
	}
	return msg, true
}

func formatQueuedMainSteerContinuation(msgs []string) string {
	joined := strings.TrimSpace(strings.Join(msgs, "\n"))
	if strings.HasPrefix(joined, "【Worker 探索结果自动回传】") {
		return joined
	}
	return "【操作者实时对话提示】" + joined +
		"\n（这是操作者在主 Agent 对话框刚发送的实时指令/提问，紧随上一轮结束前到达；请立即结合该提示继续响应操作者。）"
}

func (s *Server) claimLeftoverMainSteerOrFinish(taskID string, ctx context.Context, cancel context.CancelCauseFunc, abort bool) ([]string, bool) {
	s.chatRuns.mu.Lock()
	if !abort && ctx.Err() == nil && !s.engine.IsDeleting(taskID) {
		if q := s.chatRuns.steer[taskID]; len(q) > 0 {
			delete(s.chatRuns.steer, taskID)
			s.chatRuns.mu.Unlock()
			return q, false
		}
	}
	s.clearTaskChatLocked(taskID)
	drainSeg, hasPending := s.nextPendingMainCallbackSegLocked(taskID)
	s.chatRuns.mu.Unlock()
	cancel(agent.AbortChatTurnFinished)
	if hasPending && !abort && !s.engine.IsDeleting(taskID) {
		s.triggerImmediateMainCallbackFlush(taskID, drainSeg)
	}
	return nil, true
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, 409, "任务正在删除，无法发送新消息")
		return
	}
	// 注意:任务暂停(paused)不拦截主 Agent 对话。主 Agent 编排会话独立于 planner/
	// worker 的暂停,暂停中仍可继续对话(暂停只终止其正在进行的那一轮,见 control())。
	var req struct {
		Message     string           `json:"message"`
		Attachments []chatAttachment `json:"attachments,omitempty"` // 方式1 上传的文件(路径相对任务工作目录)
		Seg         *int             `json:"seg,omitempty"`         // 目标主会话分段;缺省=最新段
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	agentMessage, ok := s.prepareChatMentionMessage(w, req.Message)
	if !ok {
		return
	}
	taskDir := filepath.Join(s.m.dir, "tasks", t.ID)
	vision, ok := s.prepareVisionTurn(w, t, nil, taskDir, req.Attachments)
	if !ok {
		return
	}
	// The turn belongs to whichever main-agent segment the user is chatting in (any
	// segment is interactive, like the top-level chat conversations). Stamp every
	// mainagent row with it so this turn's transcript + activity land in that segment.
	// Missing seg (older clients) falls back to the newest segment.
	mainSeg := 0
	if req.Seg != nil && *req.Seg >= 0 {
		mainSeg = *req.Seg
		if mainSeg > 0 {
			exists, err := t.Store.MainSessionExists(mainSeg)
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			if !exists {
				writeErr(w, 404, fmt.Sprintf("主 Agent 会话 #%d 不存在或已被删除", mainSeg))
				return
			}
		}
	} else {
		mainSeg, _ = t.Store.CurrentMainSeg()
	}
	composedMsg := composeAgentMessage(agentMessage, req.Attachments, taskDir)

	// Admission is serialized with deletion's chat cancellation. Mark every chat
	// turn busy before its first activity/file write, including rule-mode turns.
	// When a steerable MainAgent LLM turn is already running on the target segment,
	// queue the message for immediate PreToolUse/Stop injection instead of rejecting.
	s.chatRuns.mu.Lock()
	if s.engine.IsDeleting(t.ID) {
		s.chatRuns.mu.Unlock()
		writeErr(w, 409, "任务正在删除，无法发送新消息")
		return
	}
	s.ensureChatMapsLocked()
	if s.chatRuns.deletingSeg[mainSegKey{taskID: t.ID, seg: mainSeg}] {
		s.chatRuns.mu.Unlock()
		writeErr(w, 409, fmt.Sprintf("主 Agent 会话 #%d 正在删除，无法发送新消息", mainSeg))
		return
	}
	if s.chatRuns.busy[t.ID] {
		curMeta := s.chatRuns.meta[t.ID]
		if vision != nil {
			s.chatRuns.mu.Unlock()
			writeErr(w, 409, "主 Agent 正在运行中，暂不支持在引导消息中附带图片，请等待完成或先停止当前执行")
			return
		}
		if !curMeta.steerable {
			s.chatRuns.mu.Unlock()
			writeErr(w, 409, "主 Agent 正在处理上一条消息，请稍候")
			return
		}
		if req.Seg != nil && *req.Seg >= 0 && *req.Seg != curMeta.seg {
			s.chatRuns.mu.Unlock()
			writeErr(w, 409, fmt.Sprintf("主 Agent 会话 #%d 正在运行中，请切回该会话发送引导消息或等待完成", curMeta.seg))
			return
		}
		if strings.TrimSpace(composedMsg) == "" {
			s.chatRuns.mu.Unlock()
			writeErr(w, 400, "消息不能为空")
			return
		}
		s.chatRuns.steer[t.ID] = append(s.chatRuns.steer[t.ID], composedMsg)
		s.chatRuns.autoRelayDepth[mainSegKey{taskID: t.ID, seg: curMeta.seg}] = 0
		qLen := len(s.chatRuns.steer[t.ID])
		steerSeg := curMeta.seg
		s.chatRuns.mu.Unlock()

		humanTurn := userActivityWithAttachments("mainagent", req.Message, req.Attachments)
		humanTurn.MainSeg = &steerSeg
		s.engine.emitActivity(t, humanTurn)
		writeJSON(w, 202, map[string]any{
			"status":  "accepted",
			"mode":    "steered",
			"steered": true,
			"running": true,
			"queued":  qLen,
			"seg":     steerSeg,
		})
		return
	}
	ctx, cancel := context.WithCancelCause(withPrincipal(s.ctx, principalFrom(r.Context())))
	ctx = intercept.WithReviewContext(ctx, "", intercept.ReviewBackground{Source: intercept.BackgroundUserMessage, Text: req.Message})
	s.chatRuns.busy[t.ID] = true
	s.chatRuns.cancel[t.ID] = cancel
	s.chatRuns.done[t.ID] = make(chan struct{})
	s.chatRuns.meta[t.ID] = chatRunMeta{seg: mainSeg, steerable: false}
	s.chatRuns.autoRelayDepth[mainSegKey{taskID: t.ID, seg: mainSeg}] = 0
	s.chatRuns.mu.Unlock()

	if mainSeg > 0 {
		exists, err := t.Store.MainSessionExists(mainSeg)
		if err != nil {
			s.finishTaskChat(t.ID, cancel)
			writeErr(w, 500, err.Error())
			return
		}
		if !exists {
			s.finishTaskChat(t.ID, cancel)
			writeErr(w, 404, fmt.Sprintf("主 Agent 会话 #%d 不存在或已被删除", mainSeg))
			return
		}
	}

	segPtr := &mainSeg

	// Persist + broadcast the human turn so the 主 Agent 编排会话 survives page
	// reloads and updates live: the conversation lives in the activity stream as
	// worker="mainagent" (the per-task activity table, replayed via SSE). With
	// attachments, the activity's Detail carries {text, attachments} so the transcript
	// renders attachment cards.
	humanTurn := userActivityWithAttachments("mainagent", req.Message, req.Attachments)
	humanTurn.MainSeg = segPtr
	s.engine.emitActivity(t, humanTurn)
	if vision != nil {
		goSafe("task/manual-image", nil, func() {
			defer s.finishTaskChat(t.ID, cancel)
			ctx = llmrec.WithExplorationID(llmrec.WithTaskID(ctx, t.ID), t.ExpID)
			rec := vision.answer(ctx, agent.MainSessionID(t.ExpID, mainSeg), "mainagent", req.Message)
			rec.MainSeg = segPtr
			s.engine.emitActivity(t, rec)
		})
		writeJSON(w, 202, map[string]any{"mode": "vision", "seg": mainSeg})
		return
	}
	var ma *agent.MainAgent
	if s.taskRuntimeAvailable(t, "mainagent") {
		ma = s.agentsForTask(t).main
	}
	if ma != nil {
		s.chatRuns.mu.Lock()
		if s.chatRuns.busy[t.ID] && ctx.Err() == nil {
			s.ensureChatMapsLocked()
			s.chatRuns.meta[t.ID] = chatRunMeta{seg: mainSeg, steerable: true}
		}
		s.chatRuns.mu.Unlock()
		// Run the agent on a per-turn cancellable ctx (NOT r.Context()): the turn can
		// take minutes (multi-tool loop), and binding it to the request lifecycle meant
		// a page reload / proxy timeout cancelled it mid-run ("context canceled"). The
		// steps + final answer stream back live via SSE (worker="mainagent"), so the
		// handler returns immediately and the browser never needs to hold the request.
		goSafe("server/task-chat", nil, func() {
			s.runMainAgentTurnLoop(ctx, cancel, t, ma, mainSeg, composedMsg)
		})
		writeJSON(w, 202, map[string]any{"status": "accepted", "mode": "llm", "running": true, "seg": mainSeg})
		return
	}
	reply := s.fallbackChat(t, req.Message)
	s.engine.emitActivity(t, db.Activity{Worker: "mainagent", Kind: "text", Summary: reply, MainSeg: segPtr})
	s.finishTaskChat(t.ID, cancel)
	writeJSON(w, 200, map[string]any{"reply": reply, "mode": "rule", "seg": mainSeg})
}

func (s *Server) runMainAgentTurnLoop(ctx context.Context, cancel context.CancelCauseFunc, t *Task, ma *agent.MainAgent, mainSeg int, initialMsg string) {
	completed := false
	defer func() {
		if !completed {
			s.finishTaskChat(t.ID, cancel)
		}
	}()
	segPtr := &mainSeg
	emit := func(rec db.Activity) {
		rec.MainSeg = segPtr
		s.engine.emitActivity(t, rec)
	}
	maTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
	resume := func() { s.reviveTask(t) }
	curMsg := initialMsg
	for {
		s.engine.BeginLLMCall(t.ID)
		_, err := ma.Chat(ctx, maTaskID, mainSeg, s.m.Assets(), t.Store, t.Goal, curMsg, emit, t.Notify, resume, t.NotifyGoal, t.NotifyHint)
		s.engine.EndLLMCall(t.ID)
		stoppedByUser := err != nil && errors.Is(context.Cause(ctx), agent.AbortChatStoppedByUser)
		if stoppedByUser {
			s.engine.emitActivity(t, db.Activity{Worker: "mainagent", Kind: "text", Summary: "（本轮对话已停止，可继续发送下一条指令）", MainSeg: segPtr})
		} else if err != nil && ctx.Err() == nil {
			s.engine.emitActivity(t, db.Activity{Worker: "mainagent", Kind: "text", IsError: true, Summary: "（主 Agent 出错：" + err.Error() + "）", MainSeg: segPtr})
		}
		leftover, finished := s.claimLeftoverMainSteerOrFinish(t.ID, ctx, cancel, err != nil)
		if finished {
			completed = true
			return
		}
		curMsg = formatQueuedMainSteerContinuation(leftover)
	}
}

func (s *Server) cancelTaskChat(taskID string, cause error) bool {
	s.chatRuns.mu.Lock()
	cancel := s.chatRuns.cancel[taskID]
	delete(s.chatRuns.steer, taskID)
	if cancel != nil {
		cancel(cause)
	}
	s.chatRuns.mu.Unlock()
	return cancel != nil
}

func (s *Server) finishTaskChat(taskID string, cancel context.CancelCauseFunc) {
	cancel(agent.AbortChatTurnFinished)
	s.chatRuns.mu.Lock()
	s.clearTaskChatLocked(taskID)
	drainSeg, hasPending := s.nextPendingMainCallbackSegLocked(taskID)
	s.chatRuns.mu.Unlock()
	if hasPending && !s.engine.IsDeleting(taskID) {
		s.triggerImmediateMainCallbackFlush(taskID, drainSeg)
	}
}

// taskChatStatus reports the authoritative state of the task's main-agent turn.
// Activity timestamps are not a reliable proxy because a tool or LLM call may run
// for minutes without emitting an intermediate frame.
func (s *Server) taskChatStatus(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	s.chatRuns.mu.Lock()
	running := s.chatRuns.busy[t.ID]
	queued := len(s.chatRuns.steer[t.ID])
	meta := s.chatRuns.meta[t.ID]
	s.chatRuns.mu.Unlock()
	out := map[string]any{"running": running, "queued": queued}
	if running {
		out["seg"] = meta.seg
		out["steerable"] = meta.steerable
	}
	writeJSON(w, http.StatusOK, out)
}

// stopChat aborts the in-flight main-agent turn for a task (manual stop button).
// Mirrors pgStopConversation: cancels only the current turn; planner/workers are
// unaffected and continue running. The user can send a new message immediately.
func (s *Server) stopChat(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.cancelTaskChat(t.ID, agent.AbortChatStoppedByUser) {
		writeJSON(w, 200, map[string]any{"status": "idle"})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "stopping"})
}

// fallbackChat is the no-LLM human-steering handler: simple命令 + 态势摘要.
func (s *Server) fallbackChat(t *Task, msg string) string {
	m := strings.TrimSpace(msg)
	lower := strings.ToLower(m)
	switch {
	case strings.HasPrefix(m, "意图") || strings.HasPrefix(lower, "intent"):
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m, "意图"), "intent"))
		if _, err := t.Store.AddIntent(map[string]any{"summary": text}, 9, nil, "human"); err != nil {
			return "注入意图失败（没有写入任何东西）：" + err.Error()
		}
		return "已注入一条高优先级意图：" + text
	case strings.HasPrefix(m, "提示") || strings.HasPrefix(lower, "hint"):
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m, "提示"), "hint"))
		if _, err := t.Store.AddNode(db.KindHint, map[string]any{"text": text}, 0, "active", "human", nil); err != nil {
			return "记录提示失败（没有写入任何东西）：" + err.Error()
		}
		// 规则模式没有 planner 可唤醒：不投 trigger（否则 pendingTriggers 只进不出），
		// 提示仍在图里，等 LLM 就绪后的下一轮规划会从 graph_overview 读到。
		return "已记录提示，规划者下次会读到：" + text
	default:
		assetCounts, _ := s.m.Assets().CountsByType()
		assets := 0
		for _, c := range assetCounts {
			assets += c
		}
		fnd, _ := t.Store.ListByKind(db.KindFinding, 1000)
		fr, _ := t.Store.Frontier(1000)
		return fmt.Sprintf("（规则模式，未配置 LLM）当前态势：资产 %d，待领意图 %d，确认发现 %d。\n可用指令：以\"意图 ...\"注入意图，\"提示 ...\"给规划者提示。", assets, len(fr), len(fnd))
	}
}
