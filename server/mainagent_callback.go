package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

const (
	defaultMainCallbackDebounce  = 1500 * time.Millisecond
	defaultMaxMainAutoRelayDepth = 3
)

type mainCallbackEvent struct {
	IntentID int64
	State    string
}

func (s *Server) mainCallbackDebounce() time.Duration {
	if s.chatRuns.callbackDebounce > 0 {
		return s.chatRuns.callbackDebounce
	}
	return defaultMainCallbackDebounce
}

func (s *Server) maxMainAutoRelayDepth() int {
	if s.chatRuns.maxAutoRelayDepth > 0 {
		return s.chatRuns.maxAutoRelayDepth
	}
	return defaultMaxMainAutoRelayDepth
}

// onMainIntentSettled queues a settled MainAgent-dispatched intent into a
// per-(taskID, seg) debounce batch so simultaneous sibling Workers coalesce
// into one concise MainAgent summary turn.
func (s *Server) onMainIntentSettled(t *Task, intentID int64, mainSeg int, state string) {
	if s == nil || t == nil || intentID <= 0 || mainSeg < 0 {
		return
	}
	if s.engine != nil && s.engine.IsDeleting(t.ID) {
		return
	}
	key := mainSegKey{taskID: t.ID, seg: mainSeg}

	s.chatRuns.mu.Lock()
	s.ensureChatMapsLocked()
	if s.chatRuns.deletingSeg[key] {
		s.chatRuns.mu.Unlock()
		return
	}
	// Deduplicate by intentID within the pending batch (latest terminal state wins).
	cur := s.chatRuns.callbackPending[key]
	updated := false
	for i := range cur {
		if cur[i].IntentID == intentID {
			cur[i].State = state
			updated = true
			break
		}
	}
	if !updated {
		cur = append(cur, mainCallbackEvent{IntentID: intentID, State: state})
	}
	s.chatRuns.callbackPending[key] = cur

	if old := s.chatRuns.callbackTimers[key]; old != nil {
		old.Stop()
	}
	delay := s.mainCallbackDebounce()
	taskID := t.ID
	s.chatRuns.callbackTimers[key] = time.AfterFunc(delay, func() {
		goSafe("server/main-callback-flush", nil, func() {
			s.flushMainCallbacks(taskID, mainSeg)
		})
	})
	s.chatRuns.mu.Unlock()
}

func (s *Server) clearSegMainCallbacksLocked(key mainSegKey) {
	if t := s.chatRuns.callbackTimers[key]; t != nil {
		t.Stop()
		delete(s.chatRuns.callbackTimers, key)
	}
	delete(s.chatRuns.callbackPending, key)
	delete(s.chatRuns.autoRelayDepth, key)
}

func (s *Server) clearTaskMainCallbacks(taskID string) {
	s.chatRuns.mu.Lock()
	defer s.chatRuns.mu.Unlock()
	for k, timer := range s.chatRuns.callbackTimers {
		if k.taskID == taskID {
			if timer != nil {
				timer.Stop()
			}
			delete(s.chatRuns.callbackTimers, k)
		}
	}
	for k := range s.chatRuns.callbackPending {
		if k.taskID == taskID {
			delete(s.chatRuns.callbackPending, k)
		}
	}
	for k := range s.chatRuns.autoRelayDepth {
		if k.taskID == taskID {
			delete(s.chatRuns.autoRelayDepth, k)
		}
	}
}

func (s *Server) nextPendingMainCallbackSegLocked(taskID string) (int, bool) {
	found := false
	bestSeg := 0
	for k, list := range s.chatRuns.callbackPending {
		if k.taskID != taskID || len(list) == 0 || s.chatRuns.deletingSeg[k] {
			continue
		}
		if !found || k.seg < bestSeg {
			found = true
			bestSeg = k.seg
		}
	}
	return bestSeg, found
}

func (s *Server) triggerImmediateMainCallbackFlush(taskID string, seg int) {
	goSafe("server/main-callback-drain", nil, func() {
		s.flushMainCallbacks(taskID, seg)
	})
}

func (s *Server) flushMainCallbacks(taskID string, seg int) {
	if s == nil || s.m == nil {
		return
	}
	if s.engine != nil && s.engine.IsDeleting(taskID) {
		s.clearTaskMainCallbacks(taskID)
		return
	}
	t, ok := s.m.Task(taskID)
	if !ok || t == nil || t.Store == nil {
		s.clearTaskMainCallbacks(taskID)
		return
	}
	key := mainSegKey{taskID: taskID, seg: seg}

	// Atomically inspect busy/deleting state and claim pending events if ready.
	s.chatRuns.mu.Lock()
	s.ensureChatMapsLocked()
	if s.chatRuns.deletingSeg[key] {
		s.clearSegMainCallbacksLocked(key)
		s.chatRuns.mu.Unlock()
		return
	}
	if timer := s.chatRuns.callbackTimers[key]; timer != nil {
		timer.Stop()
		delete(s.chatRuns.callbackTimers, key)
	}
	events := s.chatRuns.callbackPending[key]
	if len(events) == 0 {
		s.chatRuns.mu.Unlock()
		return
	}
	// If MainAgent is busy on ANOTHER segment or non-steerable, keep events
	// queued — finishTaskChat / claimLeftoverMainSteerOrFinish will drain them.
	if s.chatRuns.busy[taskID] {
		meta := s.chatRuns.meta[taskID]
		if !meta.steerable || meta.seg != seg {
			s.chatRuns.mu.Unlock()
			return
		}
		// Busy on the SAME steerable segment: claim events now and inject into steer queue.
		delete(s.chatRuns.callbackPending, key)
		s.chatRuns.mu.Unlock()

		digests := s.collectMainCallbackDigests(t, events)
		if len(digests) == 0 {
			return
		}
		prompt := formatMainCallbackPrompt(digests)
		s.chatRuns.mu.Lock()
		if s.chatRuns.busy[taskID] && s.chatRuns.meta[taskID].seg == seg && s.chatRuns.meta[taskID].steerable {
			s.chatRuns.steer[taskID] = append(s.chatRuns.steer[taskID], prompt)
			s.chatRuns.mu.Unlock()
			segCopy := seg
			s.engine.emitActivity(t, db.Activity{
				Worker:  "mainagent",
				Kind:    "system",
				Summary: formatMainCallbackBanner(digests, false),
				MainSeg: &segCopy,
			})
			return
		}
		// Race: busy finished while we built digests; re-queue and trigger immediate flush.
		s.chatRuns.callbackPending[key] = append(events, s.chatRuns.callbackPending[key]...)
		s.chatRuns.mu.Unlock()
		s.triggerImmediateMainCallbackFlush(taskID, seg)
		return
	}
	// Claim the pending batch and build digests before acquiring busy so DB reads
	// never block concurrent /api/chat requests.
	delete(s.chatRuns.callbackPending, key)
	s.chatRuns.mu.Unlock()

	if seg > 0 {
		if exists, err := t.Store.MainSessionExists(seg); err != nil || !exists {
			return
		}
	}
	digests := s.collectMainCallbackDigests(t, events)
	if len(digests) == 0 {
		return
	}

	var ma *agent.MainAgent
	if s.taskRuntimeAvailable(t, "mainagent") {
		ma = s.agentsForTask(t).main
	}

	s.chatRuns.mu.Lock()
	if (s.engine != nil && s.engine.IsDeleting(taskID)) || s.chatRuns.deletingSeg[key] {
		s.chatRuns.mu.Unlock()
		return
	}
	if s.chatRuns.busy[taskID] {
		meta := s.chatRuns.meta[taskID]
		if meta.steerable && meta.seg == seg {
			s.chatRuns.steer[taskID] = append(s.chatRuns.steer[taskID], formatMainCallbackPrompt(digests))
			s.chatRuns.mu.Unlock()
			segCopy := seg
			s.engine.emitActivity(t, db.Activity{
				Worker:  "mainagent",
				Kind:    "system",
				Summary: formatMainCallbackBanner(digests, false),
				MainSeg: &segCopy,
			})
			return
		}
		s.chatRuns.callbackPending[key] = append(events, s.chatRuns.callbackPending[key]...)
		s.chatRuns.mu.Unlock()
		return
	}

	depth := s.chatRuns.autoRelayDepth[key]
	maxDepth := s.maxMainAutoRelayDepth()
	if ma == nil || depth >= maxDepth {
		s.chatRuns.mu.Unlock()
		segCopy := seg
		s.engine.emitActivity(t, db.Activity{
			Worker:  "mainagent",
			Kind:    "system",
			Summary: formatMainCallbackBanner(digests, true),
			Detail:  formatMainCallbackPrompt(digests),
			MainSeg: &segCopy,
		})
		return
	}

	parentCtx := s.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancelCause(parentCtx)
	s.chatRuns.busy[taskID] = true
	s.chatRuns.cancel[taskID] = cancel
	s.chatRuns.done[taskID] = make(chan struct{})
	s.chatRuns.meta[taskID] = chatRunMeta{seg: seg, steerable: true}
	s.chatRuns.autoRelayDepth[key] = depth + 1
	s.chatRuns.mu.Unlock()

	segCopy := seg
	s.engine.emitActivity(t, db.Activity{
		Worker:  "mainagent",
		Kind:    "system",
		Summary: formatMainCallbackBanner(digests, false),
		MainSeg: &segCopy,
	})
	prompt := formatMainCallbackPrompt(digests)
	log.Printf("[mainagent] task %s seg=%d 自动唤醒汇总 %d 条 Worker 意图结果（自动接力第 %d/%d 轮）",
		taskID, seg, len(digests), depth+1, maxDepth)
	goSafe("server/task-chat-callback", nil, func() {
		s.runMainAgentTurnLoop(ctx, cancel, t, ma, seg, prompt)
	})
}

func (s *Server) collectMainCallbackDigests(t *Task, events []mainCallbackEvent) []*db.IntentCallbackDigest {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out := make([]*db.IntentCallbackDigest, 0, len(events))
	for _, ev := range events {
		d, err := t.Store.BuildIntentCallbackDigest(ctx, ev.IntentID, ev.State)
		if err != nil || d == nil {
			continue
		}
		out = append(out, d)
	}
	return out
}

func formatMainCallbackBanner(digests []*db.IntentCallbackDigest, staticOnly bool) string {
	parts := make([]string, 0, len(digests))
	for _, d := range digests {
		label := fmt.Sprintf("#%d(%s)", d.IntentID, d.State)
		if d.Summary != "" {
			label += " " + preview(d.Summary, 48)
		}
		parts = append(parts, label)
	}
	if staticOnly {
		return fmt.Sprintf("【Worker 探索完成回执】%s（已达自动接力上限或主 Agent 离线，请直接查看详情或发消息继续汇总）", strings.Join(parts, "；"))
	}
	return fmt.Sprintf("【Worker 探索完成自动回报】%s — 主 Agent 正在自动读取并汇总结果…", strings.Join(parts, "；"))
}

func formatMainCallbackPrompt(digests []*db.IntentCallbackDigest) string {
	var b strings.Builder
	b.WriteString("【Worker 探索结果自动回传】你此前派发的 ")
	fmt.Fprintf(&b, "%d 条意图已执行完毕并结算，请根据以下结构化回执向操作者简洁汇报结论与下一步建议（如需核对完整命令输出或节点细节，可调用 get_worker_output / node_detail）：\n", len(digests))
	for _, d := range digests {
		fmt.Fprintf(&b, "\n### 意图 #%d（终态：%s）\n", d.IntentID, d.State)
		if d.Summary != "" {
			fmt.Fprintf(&b, "- 方向：%s\n", d.Summary)
		}
		if d.SemanticOutcome != "" {
			fmt.Fprintf(&b, "- 语义结论：%s", d.SemanticOutcome)
			if d.SemanticNote != "" {
				fmt.Fprintf(&b, "（%s）", d.SemanticNote)
			}
			b.WriteByte('\n')
		}
		if d.ResultSummary != "" {
			fmt.Fprintf(&b, "- 结构化摘要（%s）：%s\n", d.ResultStatus, d.ResultSummary)
		}
		if len(d.OpenQuestions) > 0 {
			fmt.Fprintf(&b, "- 未解问题：%s\n", strings.Join(d.OpenQuestions, "；"))
		}
		if len(d.Yields) > 0 {
			b.WriteString("- 产出节点：\n")
			for _, y := range d.Yields {
				extra := ""
				if y.Detail != "" {
					extra = " [" + y.Detail + "]"
				}
				fmt.Fprintf(&b, "  - [%s #%d %s%s] %s\n", y.Kind, y.ID, y.State, extra, y.Summary)
			}
		}
		if d.FinalWorkerText != "" {
			fmt.Fprintf(&b, "- Worker 最终输出摘录：%s\n", d.FinalWorkerText)
		}
	}
	return strings.TrimSpace(b.String())
}
