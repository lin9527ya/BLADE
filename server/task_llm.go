package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/llmpool"
	"github.com/lin9527ya/blade/llmrec"
)

type taskAgentBundle struct {
	runtime        *taskLLMRuntime // goal decomposition runtime
	plannerRuntime *taskLLMRuntime
	workerRuntime  *taskLLMRuntime
	mainRuntime    *taskLLMRuntime
	pl             *agent.Planner
	wk             *agent.Worker
	main           *agent.MainAgent
}

type llmAuditProfile struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Format string `json:"format"`
	Model  string `json:"model"`
}

type llmTransitionAudit struct {
	Mode     string           `json:"mode"` // automatic | manual | exhausted
	Reason   string           `json:"reason"`
	Previous *llmAuditProfile `json:"previous,omitempty"`
	Next     *llmAuditProfile `json:"next,omitempty"`
}

type llmActivityMetadata struct {
	LLMTransition llmTransitionAudit `json:"llm_transition"`
}

type taskLLMRuntime struct {
	s        *Server
	taskID   string
	agentKey string
	// forcedProfileFn, when set and > 0, pins this runtime to that LLM profile.
	// Used by the compactor: a summary model must not mutate the task's failover
	// chain, so a forced selection keeps profileID=0 in the failover hooks.
	forcedProfileFn func() int64
}

type taskLLMError struct {
	taskID         string
	chainExhausted bool
	cause          error
}

func (e *taskLLMError) Error() string {
	if e.chainExhausted {
		return fmt.Sprintf("task %s LLM profile chain exhausted: %v", e.taskID, e.cause)
	}
	return e.cause.Error()
}

func (e *taskLLMError) Unwrap() error { return e.cause }

func isTaskLLMRuntimeError(err error) bool {
	var target *taskLLMError
	return errors.As(err, &target)
}

func isTaskLLMChainExhausted(err error) bool {
	var target *taskLLMError
	return errors.As(err, &target) && target.chainExhausted
}

// isQuotaExhaustedError is intentionally strict. A generic 429, auth error,
// network failure, or 5xx does not rotate providers; the response must explicitly
// identify quota, credits, billing balance, or payment exhaustion.
func isQuotaExhaustedError(err error) bool {
	return err != nil && agent.IsQuotaExhaustedMessage(err.Error())
}

type taskLLMSelection struct {
	task      *Task
	profileID int64
	revision  int64
	provider  llm.Provider
	// retry 是这次选中的配置解析出来的重试参数(profile 覆盖 → 全局策略 → 内置默认)。
	// 同 provider 安全窗口重试按它走,所以换了 profile 就换一套重试节奏。
	retry agent.RetryConfig
}

type taskChainCandidate struct {
	profileID int64
	provider  llm.Provider
	cfg       agent.Config
}

type taskLLMStreamHooks struct {
	current         func() (taskLLMSelection, error)
	exhaust         func(taskLLMSelection, error) (db.TaskLLMTransition, error)
	transition      func(taskLLMSelection, db.TaskLLMTransition, error)
	authAlert       func(taskLLMSelection, int64, string, error)
	health          *llmpool.Registry
	chainCandidates func(taskLLMSelection) ([]taskChainCandidate, error)
}

func (s *Server) healthRegistry() *llmpool.Registry {
	if s == nil {
		return nil
	}
	return s.providers.health
}

func (r *taskLLMRuntime) poolSessionHint() string {
	if r == nil || r.s == nil || r.s.m == nil {
		return ""
	}
	if t, _ := r.s.m.Task(r.taskID); t != nil && t.ExpID > 0 {
		switch r.agentKey {
		case "planner":
			return agent.PlannerPromptCacheKey(t.ExpID)
		case "mainagent":
			return agent.MainPromptCacheKey(t.ExpID)
		}
	}
	return ""
}

func (r *taskLLMRuntime) resolvePoolConfig(prov llm.Provider, fallback agent.Config) agent.Config {
	pool, ok := prov.(*llmpool.Pool)
	if !ok || pool == nil {
		return fallback
	}
	cur := pool.CurrentMember(r.poolSessionHint())
	if cur == nil {
		return fallback
	}
	if cfg, ok := r.s.loadProfileConfig(cur.ID); ok {
		return cfg
	}
	if !cur.ProfileConfigured {
		return fallback
	}
	out := fallback
	if cur.WindowTokens > 0 {
		out.ContextWindowK = cur.WindowTokens / 1000
	}
	out.Stream = !cur.NonStreaming
	out.MaxTokens = cur.MaxTokens
	out.CacheTTL = cur.CacheTTL
	out.PromptCacheRetention = cur.PromptCacheRetention
	out.PreserveThinkingBlocks = cur.PreserveThinking
	return out
}

// current resolves the provider this role runs on, by precedence:
// Agent 绑定 → 任务 LLM 配置链 → 全局/环境配置。
// 绑定优先于任务链：某个角色被显式指定了模型，就一直跑在那个模型上；绑定不存在或
// 构建失败时才降级到任务链，任务链为空时再降级到全局配置。
// 返回的 profile id 只有走任务链时才非零 —— streamTaskLLM 以此判断额度错误是否
// 应该推进任务的故障转移状态（绑定/全局路径不改任务链状态，沿用既有语义）。
func (r *taskLLMRuntime) current() (taskLLMSelection, error) {
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return taskLLMSelection{}, err
	}
	pt, err := r.s.m.pg.GetTask(taskNum)
	if err != nil {
		return taskLLMSelection{}, err
	}
	if pt == nil {
		return taskLLMSelection{}, fmt.Errorf("task %s not found", r.taskID)
	}
	r.s.syncTaskLLMState(pt)
	t, _ := r.s.m.Task(r.taskID)
	sel := taskLLMSelection{task: t, revision: pt.LLMChainRevision}
	if r.forcedProfileFn != nil {
		if id := r.forcedProfileFn(); id > 0 {
			if prov, cfg, ok := r.s.providerForAgent(id, r.agentKey); ok {
				sel.provider, sel.retry = llmpool.WithStreamRetry(prov, toPoolStreamPolicy(cfg.Retry)), cfg.Retry
				return sel, nil
			}
			log.Printf("[compactor] task %s: forced LLM profile #%d is unavailable; falling back to the task chain", r.taskID, id)
		}
	}
	if prov, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		sel.provider, sel.retry = llmpool.WithStreamRetry(prov, toPoolStreamPolicy(cfg.Retry)), cfg.Retry
		return sel, nil
	}
	if len(pt.LLMProfileIDs) > 0 {
		if pt.ActiveLLMProfileID == nil {
			return sel, &taskLLMError{taskID: r.taskID, chainExhausted: true, cause: errors.New("all selected profiles are quota exhausted")}
		}
		sel.profileID = *pt.ActiveLLMProfileID
		prov, cfg, ok := r.s.providerForAgent(sel.profileID, r.agentKey)
		if !ok {
			return sel, fmt.Errorf("LLM profile #%d is missing or invalid", sel.profileID)
		}
		sel.provider, sel.retry = llmpool.WithStreamRetry(prov, toPoolStreamPolicy(cfg.Retry)), cfg.Retry
		return sel, nil
	}
	prov, cfg, ok := r.s.globalProviderForAgent(r.agentKey)
	if !ok {
		return sel, fmt.Errorf("task %s has no available fallback LLM provider", r.taskID)
	}
	sel.provider, sel.retry = llmpool.WithStreamRetry(prov, toPoolStreamPolicy(cfg.Retry)), cfg.Retry
	return sel, nil
}

// activeCfg resolves the task's currently-active LLM config, mirroring current()'s
// source precedence (agent binding → active chain profile → global), and tracks
// live failover members when running through *llmpool.Pool or temporary chain bypass.
func (r *taskLLMRuntime) activeCfg() (agent.Config, bool) {
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return agent.Config{}, false
	}
	pt, err := r.s.m.pg.GetTask(taskNum)
	if err != nil || pt == nil {
		return agent.Config{}, false
	}
	if r.forcedProfileFn != nil {
		if id := r.forcedProfileFn(); id > 0 {
			if _, cfg, ok := r.s.providerForAgent(id, r.agentKey); ok {
				return cfg, true
			}
		}
	}
	if prov, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		return r.resolvePoolConfig(prov, cfg), true
	}
	if len(pt.LLMProfileIDs) > 0 && pt.ActiveLLMProfileID != nil {
		health := r.s.healthRegistry()
		curID := *pt.ActiveLLMProfileID
		if health == nil || !health.IsOpen(curID) {
			if _, cfg, ok := r.s.providerForAgent(curID, r.agentKey); ok {
				return cfg, true
			}
		}
		if entries, e := r.s.m.pg.TaskLLMProfiles(taskNum); e == nil {
			for _, entry := range entries {
				if strings.EqualFold(entry.Status, "exhausted") || strings.EqualFold(entry.Status, "quota_exhausted") {
					continue
				}
				if health != nil && health.IsOpen(entry.ProfileID) {
					continue
				}
				if _, cfg, ok := r.s.providerForAgent(entry.ProfileID, r.agentKey); ok {
					return cfg, true
				}
			}
		}
		if _, cfg, ok := r.s.providerForAgent(curID, r.agentKey); ok {
			return cfg, true
		}
	}
	if prov, cfg, ok := r.s.globalProviderForAgent(r.agentKey); ok {
		return r.resolvePoolConfig(prov, cfg), true
	}
	return agent.Config{}, false
}

// nonStreaming reports whether the task's currently-active LLM source is set to
// non-streaming. Unresolvable → streaming (false), the safe default.
func (r *taskLLMRuntime) nonStreaming() bool {
	cfg, ok := r.activeCfg()
	return ok && !cfg.Stream
}

// maxTokens returns the currently-active source's per-reply output cap.
// Unresolvable → 0, i.e. send no cap, matching the pre-setting behaviour.
func (r *taskLLMRuntime) maxTokens() int {
	cfg, _ := r.activeCfg() // 未解析出配置时是零值 0
	return cfg.MaxTokens
}

func (r *taskLLMRuntime) cacheTTL() string {
	cfg, ok := r.activeCfg()
	if !ok {
		return ""
	}
	return cfg.CacheTTL
}

func (r *taskLLMRuntime) promptCacheRetention() string {
	cfg, ok := r.activeCfg()
	if !ok {
		return ""
	}
	return cfg.PromptCacheRetention
}

func (r *taskLLMRuntime) preserveThinking() bool {
	cfg, ok := r.activeCfg()
	return ok && cfg.PreservesThinking()
}

// PreservesThinking exposes thinking-preservation detection on taskLLMRuntime
// so agentcore/compactor auto-detection works through the task router.
func (r *taskLLMRuntime) PreservesThinking() bool {
	return r != nil && r.preserveThinking()
}

// compactionLLM resolves the optional independent summary provider. It returns
// false (use the agent's own provider) when no compactor profile is configured.
func (r *taskLLMRuntime) compactionLLM() (agent.CompactionLLM, bool) {
	if r == nil || r.forcedProfileFn == nil {
		return agent.CompactionLLM{}, false
	}
	id := r.forcedProfileFn()
	if id <= 0 {
		return agent.CompactionLLM{}, false
	}
	prov, cfg, ok := r.s.providerForAgent(id, r.agentKey)
	if !ok {
		return agent.CompactionLLM{}, false
	}
	return agent.CompactionLLM{
		Provider:             prov,
		MaxTokens:            cfg.MaxTokens,
		NonStreaming:         !cfg.Stream,
		PreserveThinking:     cfg.PreservesThinking(),
		CacheTTL:             cfg.CacheTTL,
		PromptCacheRetention: cfg.PromptCacheRetention,
	}, true
}

func parseTaskID(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid task id %q", id)
	}
	return n, nil
}

// streamHooks builds the failover/exhaustion callbacks shared by Stream and
// Complete: how to read the current profile selection, how to mark it quota
// exhausted, how to emit a failover transition, and how to walk explicit chain candidates.
func (r *taskLLMRuntime) streamHooks() taskLLMStreamHooks {
	return taskLLMStreamHooks{
		current: r.current,
		exhaust: func(selection taskLLMSelection, cause error) (db.TaskLLMTransition, error) {
			taskNum, _ := parseTaskID(r.taskID)
			transition, err := r.s.m.pg.MarkTaskLLMProfileQuotaExhaustedAtRevision(taskNum, selection.profileID, selection.revision, cause.Error())
			if err != nil {
				return transition, err
			}
			if pt, getErr := r.s.m.pg.GetTask(taskNum); getErr == nil && pt != nil {
				r.s.syncTaskLLMState(pt)
			}
			return transition, nil
		},
		transition: func(selection taskLLMSelection, transition db.TaskLLMTransition, cause error) {
			r.s.emitTaskLLMTransition(selection.task, transition, cause)
		},
		authAlert: func(selection taskLLMSelection, profileID int64, model string, cause error) {
			r.s.emitTaskLLMAuthAlert(selection.task, profileID, model, cause)
		},
		health: r.s.healthRegistry(),
		chainCandidates: func(selection taskLLMSelection) ([]taskChainCandidate, error) {
			taskNum, err := parseTaskID(r.taskID)
			if err != nil {
				return nil, err
			}
			entries, err := r.s.m.pg.TaskLLMProfiles(taskNum)
			if err != nil {
				return nil, err
			}
			var ready []taskChainCandidate
			cursorIdx := -1
			for _, e := range entries {
				if strings.EqualFold(e.Status, "exhausted") || strings.EqualFold(e.Status, "quota_exhausted") {
					continue
				}
				prov, cfg, ok := r.s.providerForAgent(e.ProfileID, r.agentKey)
				if !ok {
					continue
				}
				if e.ProfileID == selection.profileID {
					cursorIdx = len(ready)
				}
				ready = append(ready, taskChainCandidate{profileID: e.ProfileID, provider: prov, cfg: cfg})
			}
			if cursorIdx > 0 {
				ordered := make([]taskChainCandidate, 0, len(ready))
				ordered = append(ordered, ready[cursorIdx:]...)
				ordered = append(ordered, ready[:cursorIdx]...)
				return ordered, nil
			}
			return ready, nil
		},
	}
}

func (r *taskLLMRuntime) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	ctx = llmrec.WithTaskID(ctx, r.taskID)
	return streamTaskLLM(ctx, r.taskID, req, r.streamHooks())
}

// Complete is the non-streaming counterpart of Stream. A non-streaming call is
// atomic — it never delivers partial output — so every failure is safe to retry
// on the same provider or fail over to the next profile without risking
// duplicated model output or tool execution (the "committed" bookkeeping the
// streaming path needs is unnecessary here).
func (r *taskLLMRuntime) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	ctx = llmrec.WithTaskID(ctx, r.taskID)
	return completeTaskLLM(ctx, r.taskID, req, r.streamHooks())
}

// taskLLMVerifier wraps the planner's default deep evidence review with the
// task/exploration attribution and the engine's in-flight LLM accounting. The
// actual provider call remains plannerRuntime -> completeTaskLLM, so the task
// provider chain, rate limiter and llmrec usage row are preserved.
func (s *Server) taskLLMVerifier(t *Task, pl *agent.Planner) func(context.Context, string) (string, error) {
	return func(ctx context.Context, digest string) (string, error) {
		ctx = llmrec.WithTaskID(ctx, t.ID)
		ctx = llmrec.WithWorker(ctx, "verify_evidence")
		ctx = llmrec.WithExplorationID(ctx, t.ExpID)
		if s != nil && s.engine != nil {
			s.engine.BeginLLMCall(t.ID)
			defer s.engine.EndLLMCall(t.ID)
		}
		return pl.VerifyWithLLM(ctx, digest)
	}
}

func completeTaskLLM(ctx context.Context, taskID string, req llm.CompletionRequest, hooks taskLLMStreamHooks) (llm.Message, string, llm.Usage, error) {
	ctx, hint := agent.WithRetryHint(ctx)
	selection, err := hooks.current()
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	if hooks.chainCandidates != nil && selection.profileID > 0 {
		return completeExplicitChain(ctx, taskID, req, selection, hooks)
	}
	for {
		var (
			msg     llm.Message
			sr      string
			usage   llm.Usage
			callErr error
		)
		if llmpool.ProviderHandlesStreamRetry(selection.provider) {
			// Pool / WithStreamRetry handles per-member retries internally; avoid outer multiplier.
			msg, sr, usage, callErr = selection.provider.Complete(ctx, req)
		} else {
			retries, backoffOf := sameProviderRetryPolicy(selection.retry)
			for attempt := 0; ; attempt++ {
				_ = hint.Take()
				hint.BeginAttempt()
				msg, sr, usage, callErr = selection.provider.Complete(ctx, req)
				if callErr != nil && ctx.Err() == nil &&
					attempt < retries && !hint.TransportRetriesExhausted() && isRetryableStreamError(callErr) {
					base := backoffOf(attempt)
					ra := max(hint.Take(), agent.RetryAfterOf(callErr))
					var backoff time.Duration
					if base > 0 || ra > 0 {
						backoff = agent.EffectiveBackoff(base, ra, 60*time.Second)
					}
					log.Printf("[task-llm] task %s 非流式调用失败,%v 后同 provider 重试 (%d/%d): %v",
						taskID, backoff, attempt+1, retries, callErr)
					if sleepCtx(ctx, backoff) {
						break
					}
					continue
				}
				break
			}
		}
		if callErr == nil {
			return msg, sr, usage, nil
		}
		if selection.profileID == 0 || !isQuotaExhaustedError(callErr) {
			return llm.Message{}, "", llm.Usage{}, callErr
		}
		transition, markErr := hooks.exhaust(selection, callErr)
		if markErr != nil {
			return llm.Message{}, "", llm.Usage{}, fmt.Errorf("mark profile quota exhausted after %v: %w", callErr, markErr)
		}
		if transition.Advanced && !transition.Stale && hooks.transition != nil {
			hooks.transition(selection, transition, callErr)
		}
		if !transition.Stale && transition.NextProfileID == nil {
			return llm.Message{}, "", llm.Usage{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: callErr}
		}
		selection, err = hooks.current()
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
	}
}

func streamTaskLLM(ctx context.Context, taskID string, req llm.CompletionRequest, hooks taskLLMStreamHooks) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		ctx, hint := agent.WithRetryHint(ctx)
		selection, err := hooks.current()
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		if hooks.chainCandidates != nil && selection.profileID > 0 {
			streamExplicitChain(ctx, taskID, req, selection, hooks, yield)
			return
		}
		for {
			committed := false
			var pending []llm.StreamEvent
			var streamErr error
			if llmpool.ProviderHandlesStreamRetry(selection.provider) {
				for event, err := range selection.provider.Stream(ctx, req) {
					if err != nil {
						streamErr = err
						break
					}
					if !committed && !streamEventCommitsOutput(event) {
						pending = append(pending, event)
						continue
					}
					if !committed {
						for _, buffered := range pending {
							if !yield(buffered, nil) {
								return
							}
						}
						pending = nil
						committed = true
					}
					if !yield(event, nil) {
						return
					}
				}
			} else {
				retries, backoffOf := sameProviderRetryPolicy(selection.retry)
				for attempt := 0; ; attempt++ {
					_ = hint.Take()
					hint.BeginAttempt()
					committed = false
					pending = nil
					streamErr = nil
					for event, err := range selection.provider.Stream(ctx, req) {
						if err != nil {
							streamErr = err
							break
						}
						if !committed && !streamEventCommitsOutput(event) {
							pending = append(pending, event)
							continue
						}
						if !committed {
							for _, buffered := range pending {
								if !yield(buffered, nil) {
									return
								}
							}
							pending = nil
							committed = true
						}
						if !yield(event, nil) {
							return
						}
					}
					if streamErr != nil && !committed && ctx.Err() == nil &&
						attempt < retries && !hint.TransportRetriesExhausted() && isRetryableStreamError(streamErr) {
						base := backoffOf(attempt)
						ra := max(hint.Take(), agent.RetryAfterOf(streamErr))
						var backoff time.Duration
						if base > 0 || ra > 0 {
							backoff = agent.EffectiveBackoff(base, ra, 60*time.Second)
						}
						log.Printf("[task-llm] task %s 提交前流失败,%v 后同 provider 重试 (%d/%d): %v",
							taskID, backoff, attempt+1, retries, streamErr)
						if sleepCtx(ctx, backoff) {
							break
						}
						continue
					}
					break
				}
			}
			if streamErr == nil {
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				return
			}
			if selection.profileID == 0 || !isQuotaExhaustedError(streamErr) {
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				yield(llm.StreamEvent{}, streamErr)
				return
			}
			transition, markErr := hooks.exhaust(selection, streamErr)
			if markErr != nil {
				cause := fmt.Errorf("mark profile quota exhausted after %v: %w", streamErr, markErr)
				if committed {
					yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, cause: cause})
				} else {
					yield(llm.StreamEvent{}, cause)
				}
				return
			}
			if transition.Advanced && !transition.Stale && hooks.transition != nil {
				hooks.transition(selection, transition, streamErr)
			}
			if committed || (!transition.Stale && transition.NextProfileID == nil) {
				yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: streamErr})
				return
			}
			selection, err = hooks.current()
			if err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
		}
	}
}

func adaptTaskRequest(req llm.CompletionRequest, cfg agent.Config) llm.CompletionRequest {
	out := req
	out.CacheTTL = cfg.CacheTTL
	out.PromptCacheRetention = cfg.PromptCacheRetention
	if out.MaxTokens == 0 && cfg.MaxTokens > 0 {
		out.MaxTokens = cfg.MaxTokens
	}
	return out
}

func sortExplicitCandidates(in []taskChainCandidate, health *llmpool.Registry) []taskChainCandidate {
	if health == nil || len(in) <= 1 {
		return in
	}
	out := slices.Clone(in)
	tierOf := func(id int64) (int, time.Time) {
		st := health.Get(id)
		if !st.Open() {
			if health.IsProbing(id) {
				return 2, st.OpenUntil
			}
			return 0, time.Time{}
		}
		if isHardTaskError(errors.New(st.LastError)) {
			return 3, st.OpenUntil
		}
		return 1, st.OpenUntil
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, ui := tierOf(out[i].profileID)
		tj, uj := tierOf(out[j].profileID)
		if ti != tj {
			return ti < tj
		}
		if !ui.IsZero() && !uj.IsZero() && !ui.Equal(uj) {
			return ui.Before(uj)
		}
		return false
	})
	return out
}

func hasHealthyUntriedCandidate(rest []taskChainCandidate, health *llmpool.Registry) bool {
	for _, c := range rest {
		if health == nil || (!health.IsOpen(c.profileID) && !health.IsProbing(c.profileID)) {
			return true
		}
	}
	return false
}

func hasAlternateTaskFormat(rest []taskChainCandidate, curFormat llm.Format) bool {
	for _, c := range rest {
		if c.cfg.Format != curFormat {
			return true
		}
	}
	return false
}

func isHardTaskError(err error) bool {
	if err == nil {
		return false
	}
	if isQuotaExhaustedError(err) || isPermanentAuthTaskError(err) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, code := range []string{"status 401", "status 402", "status 403", "status 404"} {
		if strings.Contains(s, code) {
			return true
		}
	}
	return false
}

// isPermanentAuthTaskError detects non-transient authentication/permission
// failures (expired/revoked API key or ended subscription) that will keep
// failing until the operator updates the profile or switches the task chain.
func isPermanentAuthTaskError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "status 401") || strings.Contains(s, "api_key_expired") ||
		strings.Contains(s, "authentication_error") || strings.Contains(s, "invalid_api_key") {
		return true
	}
	if strings.Contains(s, "status 403") && (strings.Contains(s, "permission_error") ||
		strings.Contains(s, "subscription") || strings.Contains(s, "revoked") ||
		strings.Contains(s, "account")) {
		return true
	}
	return false
}

var taskLLMAuthAlertDedup struct {
	mu   sync.Mutex
	last map[string]time.Time
}

const taskLLMAuthAlertCooldown = 10 * time.Minute

func (s *Server) emitTaskLLMAuthAlert(t *Task, profileID int64, model string, cause error) {
	if s == nil || s.engine == nil || t == nil || cause == nil {
		return
	}
	key := fmt.Sprintf("%s:%d", t.ID, profileID)
	now := time.Now()
	taskLLMAuthAlertDedup.mu.Lock()
	if taskLLMAuthAlertDedup.last == nil {
		taskLLMAuthAlertDedup.last = map[string]time.Time{}
	}
	if prev, ok := taskLLMAuthAlertDedup.last[key]; ok && now.Sub(prev) < taskLLMAuthAlertCooldown {
		taskLLMAuthAlertDedup.mu.Unlock()
		return
	}
	taskLLMAuthAlertDedup.last[key] = now
	taskLLMAuthAlertDedup.mu.Unlock()

	label := fmt.Sprintf("#%d", profileID)
	if model != "" {
		label = fmt.Sprintf("#%d（%s）", profileID, model)
	}
	s.engine.emitActivity(t, db.Activity{
		Worker:  "system",
		Kind:    "system",
		IsError: true,
		Summary: fmt.Sprintf("任务绑定 LLM 配置 %s 认证/权限失效，且链内无其他可用配置", label),
		Detail: fmt.Sprintf("原因：%s\n\n请前往「系统设置 → 模型配置」更新该配置 API Key，或为任务 #%s 切换其他健康模型配置。",
			trimTaskErr(cause), t.ID),
	})
}

func isCrossFormatTaskCompatError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	if !strings.Contains(s, "status 400") {
		return false
	}
	return strings.Contains(s, "unsupported_parameter") ||
		strings.Contains(s, "unknown parameter") ||
		strings.Contains(s, "unrecognized request argument") ||
		strings.Contains(s, "unsupported value")
}

func isTaskChainFailoverError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return false
	}
	if isQuotaExhaustedError(err) {
		return true
	}
	s := strings.ToLower(err.Error())
	return !strings.Contains(s, "status 400")
}

func completeExplicitChain(ctx context.Context, taskID string, req llm.CompletionRequest, selection taskLLMSelection, hooks taskLLMStreamHooks) (llm.Message, string, llm.Usage, error) {
	tried := map[int64]bool{}
	minWindow := 0
	var lastErr error
	var lastProfileID int64
	var lastModel string
	for {
		cands, err := hooks.chainCandidates(selection)
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		var eligible []taskChainCandidate
		for _, c := range cands {
			if tried[c.profileID] {
				continue
			}
			if w := c.cfg.CompactionWindow(); minWindow > 0 && w > 0 && w <= minWindow {
				continue
			}
			eligible = append(eligible, c)
		}
		if len(eligible) == 0 {
			nextSel, selErr := hooks.current()
			if selErr == nil && nextSel.revision != selection.revision && nextSel.profileID > 0 {
				selection = nextSel
				tried = map[int64]bool{}
				continue
			}
			if lastErr != nil {
				return llm.Message{}, "", llm.Usage{}, lastErr
			}
			return llm.Message{}, "", llm.Usage{}, selErr
		}
		ordered := sortExplicitCandidates(eligible, hooks.health)
		progressed := false
		for i, cand := range ordered {
			probeAcquired := false
			if hooks.health != nil {
				ho, acq := hooks.health.TryBeginProbe(cand.profileID)
				if ho && !acq && hasHealthyUntriedCandidate(ordered[i+1:], hooks.health) {
					continue
				}
				probeAcquired = acq
			}
			releaseProbe := func() {
				if probeAcquired && hooks.health != nil {
					hooks.health.ReleaseProbe(cand.profileID)
					probeAcquired = false
				}
			}
			prov := llmpool.WithStreamRetry(cand.provider, toPoolStreamPolicy(cand.cfg.Retry))
			msg, sr, usage, callErr := prov.Complete(ctx, adaptTaskRequest(req, cand.cfg))
			if callErr == nil {
				if hooks.health != nil {
					hooks.health.Pass(cand.profileID)
				}
				return msg, sr, usage, nil
			}
			tried[cand.profileID] = true
			lastErr = callErr
			lastProfileID = cand.profileID
			lastModel = cand.cfg.Model
			candSel := taskLLMSelection{task: selection.task, profileID: cand.profileID, revision: selection.revision, provider: cand.provider, retry: cand.cfg.Retry}
			if isQuotaExhaustedError(callErr) {
				if hooks.health != nil {
					hooks.health.Trip(cand.profileID, trimTaskErr(callErr), true)
				}
				transition, markErr := hooks.exhaust(candSel, callErr)
				if markErr != nil {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("mark profile quota exhausted after %v: %w", callErr, markErr)
				}
				if transition.Advanced && !transition.Stale && hooks.transition != nil {
					hooks.transition(candSel, transition, callErr)
				}
				if !transition.Stale && transition.ChainExhausted {
					return llm.Message{}, "", llm.Usage{}, &taskLLMError{taskID: taskID, chainExhausted: true, cause: callErr}
				}
				progressed = true
				break
			}
			if !isTaskChainFailoverError(ctx, callErr) {
				if isCrossFormatTaskCompatError(callErr) && hasAlternateTaskFormat(ordered[i+1:], cand.cfg.Format) {
					releaseProbe()
					continue
				}
				if ctx.Err() != nil {
					releaseProbe()
				} else if hooks.health != nil {
					hooks.health.Pass(cand.profileID)
				}
				return llm.Message{}, "", llm.Usage{}, callErr
			}
			if strings.Contains(strings.ToLower(callErr.Error()), "status 413") {
				releaseProbe()
				if w := cand.cfg.CompactionWindow(); w > minWindow {
					minWindow = w
				}
				continue
			}
			if hooks.health != nil {
				hooks.health.Trip(cand.profileID, trimTaskErr(callErr), isHardTaskError(callErr))
			}
			if i+1 < len(ordered) {
				log.Printf("[task-llm] task %s 显式链成员 #%d(%s) 故障，单次调用顺延下一健康配置（不改游标）: %v",
					taskID, cand.profileID, cand.cfg.Model, callErr)
			} else {
				log.Printf("[task-llm] task %s 显式链成员 #%d(%s) 故障，链内无更多候选配置: %v",
					taskID, cand.profileID, cand.cfg.Model, callErr)
			}
		}
		if !progressed {
			if lastErr == nil {
				lastErr = llmpool.ErrExhausted
			}
			if hooks.authAlert != nil && isPermanentAuthTaskError(lastErr) {
				hooks.authAlert(selection, lastProfileID, lastModel, lastErr)
			}
			return llm.Message{}, "", llm.Usage{}, lastErr
		}
	}
}

func streamExplicitChain(ctx context.Context, taskID string, req llm.CompletionRequest, selection taskLLMSelection, hooks taskLLMStreamHooks, yield func(llm.StreamEvent, error) bool) {
	tried := map[int64]bool{}
	minWindow := 0
	var lastErr error
	var lastProfileID int64
	var lastModel string
	for {
		cands, err := hooks.chainCandidates(selection)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		var eligible []taskChainCandidate
		for _, c := range cands {
			if tried[c.profileID] {
				continue
			}
			if w := c.cfg.CompactionWindow(); minWindow > 0 && w > 0 && w <= minWindow {
				continue
			}
			eligible = append(eligible, c)
		}
		if len(eligible) == 0 {
			nextSel, selErr := hooks.current()
			if selErr == nil && nextSel.revision != selection.revision && nextSel.profileID > 0 {
				selection = nextSel
				tried = map[int64]bool{}
				continue
			}
			if lastErr != nil {
				yield(llm.StreamEvent{}, lastErr)
			} else {
				yield(llm.StreamEvent{}, selErr)
			}
			return
		}
		ordered := sortExplicitCandidates(eligible, hooks.health)
		progressed := false
		for i, cand := range ordered {
			probeAcquired := false
			if hooks.health != nil {
				ho, acq := hooks.health.TryBeginProbe(cand.profileID)
				if ho && !acq && hasHealthyUntriedCandidate(ordered[i+1:], hooks.health) {
					continue
				}
				probeAcquired = acq
			}
			releaseProbe := func() {
				if probeAcquired && hooks.health != nil {
					hooks.health.ReleaseProbe(cand.profileID)
					probeAcquired = false
				}
			}
			prov := llmpool.WithStreamRetry(cand.provider, toPoolStreamPolicy(cand.cfg.Retry))
			cReq := adaptTaskRequest(req, cand.cfg)
			committed := false
			var pending []llm.StreamEvent
			var streamErr error
			if !cand.cfg.Stream {
				msg, sr, usage, err := prov.Complete(ctx, cReq)
				if err != nil {
					streamErr = err
				} else {
					if hooks.health != nil {
						hooks.health.Pass(cand.profileID)
					}
					emitTaskCompleteAsStream(yield, msg, sr, usage)
					return
				}
			} else {
				for event, err := range prov.Stream(ctx, cReq) {
					if err != nil {
						streamErr = err
						break
					}
					if !committed && !streamEventCommitsOutput(event) {
						pending = append(pending, event)
						continue
					}
					if !committed {
						for _, buffered := range pending {
							if !yield(buffered, nil) {
								releaseProbe()
								return
							}
						}
						pending = nil
						committed = true
					}
					if !yield(event, nil) {
						releaseProbe()
						return
					}
				}
			}
			if streamErr == nil {
				if hooks.health != nil {
					hooks.health.Pass(cand.profileID)
				}
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				return
			}
			candSel := taskLLMSelection{task: selection.task, profileID: cand.profileID, revision: selection.revision, provider: cand.provider, retry: cand.cfg.Retry}
			if committed {
				if isQuotaExhaustedError(streamErr) {
					if hooks.health != nil {
						hooks.health.Trip(cand.profileID, trimTaskErr(streamErr), true)
					}
					transition, markErr := hooks.exhaust(candSel, streamErr)
					if markErr != nil {
						yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, cause: fmt.Errorf("mark profile quota exhausted after %v: %w", streamErr, markErr)})
						return
					}
					if transition.Advanced && !transition.Stale && hooks.transition != nil {
						hooks.transition(candSel, transition, streamErr)
					}
					yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, chainExhausted: transition.ChainExhausted, cause: streamErr})
					return
				}
				if ctx.Err() != nil {
					releaseProbe()
				} else if hooks.health != nil {
					hooks.health.Pass(cand.profileID)
				}
				yield(llm.StreamEvent{}, streamErr)
				return
			}
			tried[cand.profileID] = true
			lastErr = streamErr
			lastProfileID = cand.profileID
			lastModel = cand.cfg.Model
			if isQuotaExhaustedError(streamErr) {
				if hooks.health != nil {
					hooks.health.Trip(cand.profileID, trimTaskErr(streamErr), true)
				}
				transition, markErr := hooks.exhaust(candSel, streamErr)
				if markErr != nil {
					yield(llm.StreamEvent{}, fmt.Errorf("mark profile quota exhausted after %v: %w", streamErr, markErr))
					return
				}
				if transition.Advanced && !transition.Stale && hooks.transition != nil {
					hooks.transition(candSel, transition, streamErr)
				}
				if !transition.Stale && transition.ChainExhausted {
					yield(llm.StreamEvent{}, &taskLLMError{taskID: taskID, chainExhausted: true, cause: streamErr})
					return
				}
				progressed = true
				break
			}
			if !isTaskChainFailoverError(ctx, streamErr) {
				if isCrossFormatTaskCompatError(streamErr) && hasAlternateTaskFormat(ordered[i+1:], cand.cfg.Format) {
					releaseProbe()
					continue
				}
				if ctx.Err() != nil {
					releaseProbe()
				} else if hooks.health != nil {
					hooks.health.Pass(cand.profileID)
				}
				for _, buffered := range pending {
					if !yield(buffered, nil) {
						return
					}
				}
				yield(llm.StreamEvent{}, streamErr)
				return
			}
			if strings.Contains(strings.ToLower(streamErr.Error()), "status 413") {
				releaseProbe()
				if w := cand.cfg.CompactionWindow(); w > minWindow {
					minWindow = w
				}
				continue
			}
			if hooks.health != nil {
				hooks.health.Trip(cand.profileID, trimTaskErr(streamErr), isHardTaskError(streamErr))
			}
			if i+1 < len(ordered) {
				log.Printf("[task-llm] task %s 显式链成员 #%d(%s) 故障，单次调用顺延下一健康配置（不改游标）: %v",
					taskID, cand.profileID, cand.cfg.Model, streamErr)
			} else {
				log.Printf("[task-llm] task %s 显式链成员 #%d(%s) 故障，链内无更多候选配置: %v",
					taskID, cand.profileID, cand.cfg.Model, streamErr)
			}
		}
		if !progressed {
			if lastErr == nil {
				lastErr = llmpool.ErrExhausted
			}
			if hooks.authAlert != nil && isPermanentAuthTaskError(lastErr) {
				hooks.authAlert(selection, lastProfileID, lastModel, lastErr)
			}
			yield(llm.StreamEvent{}, lastErr)
			return
		}
	}
}

func emitTaskCompleteAsStream(yield func(llm.StreamEvent, error) bool, msg llm.Message, stopReason string, usage llm.Usage) {
	if !yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) {
		return
	}
	for _, b := range msg.Content {
		switch b.Type {
		case llm.BlockThinking:
			if b.Thinking != "" && !yield(llm.StreamEvent{Type: llm.SEThinkingDelta, Text: b.Thinking}, nil) {
				return
			}
			if b.Signature != "" && !yield(llm.StreamEvent{Type: llm.SEThinkingSignature, Text: b.Signature}, nil) {
				return
			}
		case llm.BlockText:
			if b.Text != "" && !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: b.Text}, nil) {
				return
			}
		case llm.BlockToolUse:
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: b.ID, ToolName: b.Name}, nil) {
				return
			}
			if len(b.Input) > 0 && !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: string(b.Input)}, nil) {
				return
			}
		}
	}
	if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stopReason, Usage: usage}, nil) {
		return
	}
	yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
}

func trimTaskErr(err error) string {
	if err == nil {
		return ""
	}
	s := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

func streamEventCommitsOutput(event llm.StreamEvent) bool {
	switch event.Type {
	case llm.SETextDelta, llm.SEThinkingDelta, llm.SEToolInputJSON:
		return event.Text != ""
	case llm.SEToolUseStart, llm.SEMessageDelta, llm.SEMessageStop:
		return true
	default:
		return false
	}
}

// 提交前安全窗口内、对同一 provider 的【默认】重试次数。SDK 的 doStream 只重试建连
// 阶段(拿到 200 之前);流一旦开始,中途断流 / overloaded / 流内 429 等瞬时故障会直接
// 冒泡成 model_error,零重试。只要一个 token 都还没交给调用方(!committed),重放
// 完全相同的请求就不会重复模型输出或工具副作用,因此这里补一层同 provider 退避重试,
// 把这类抖动挡在意图整体重跑之前。可被 LLM 配置的重试覆盖/全局重试策略改写。
const sameProviderStreamRetries = 2

// sameProviderRetryBackoff 是第 attempt 次重试前的【默认】退避(0.5s、1s…,上限 4s),
// 与 SDK 的指数梯度同风格但封顶更小,避免拖住 worker 的收尾/取消响应。
// 以变量形式暴露,便于测试将退避置零。
var sameProviderRetryBackoff = func(attempt int) time.Duration {
	return min(500*time.Millisecond*(1<<attempt), 4*time.Second)
}

// sameProviderRetryPolicy 解析这次调用用哪套同 provider 重试参数:配置里设了次数就
// 用配置的(负数 = 关掉这层重试),设了间隔就把指数退避换成固定间隔,两者都没设时
// 与改可配之前逐字节一致。
func sameProviderRetryPolicy(r agent.RetryConfig) (retries int, backoff func(int) time.Duration) {
	retries, backoff = sameProviderStreamRetries, sameProviderRetryBackoff
	if r.StreamAttempts != 0 {
		retries = max(r.StreamAttempts, 0)
	}
	if r.StreamInterval > 0 {
		d := r.StreamInterval
		backoff = func(int) time.Duration { return d }
	}
	return retries, backoff
}

// isRetryableStreamError 判断「提交前的流失败」是否值得在同一 provider 上重放。
// 瞬时的传输中断 / 供应商过载 / 限流会自行恢复,可安全重试;而以下三类不重试:
//   - 额度耗尽:交给 profile 故障转移处理,别在这里白烧重试
//   - 上下文过长:相同请求重放也没用,交给 harness 的 reactive 压缩兜底
//   - 4xx 确定性拒绝(400/401/403/404/422):到哪个 provider 都一样会失败
func isRetryableStreamError(err error) bool {
	return llmpool.IsRetryableStreamError(err)
}

// CompactionWindow mirrors current()'s precedence so the context window always
// matches the provider (and active/sticky pool member) the role runs on.
func (r *taskLLMRuntime) CompactionWindow() int {
	if r.forcedProfileFn != nil {
		if id := r.forcedProfileFn(); id > 0 {
			if _, cfg, ok := r.s.providerForAgent(id, r.agentKey); ok {
				return cfg.CompactionWindow()
			}
		}
	}
	if prov, cfg, ok := r.s.agentBindingProvider(r.agentKey); ok {
		return r.resolvePoolConfig(prov, cfg).CompactionWindow()
	}
	taskNum, err := parseTaskID(r.taskID)
	if err != nil {
		return (agent.Config{}).CompactionWindow()
	}
	if pt, getErr := r.s.m.pg.GetTask(taskNum); getErr == nil && pt != nil && pt.ActiveLLMProfileID != nil {
		health := r.s.healthRegistry()
		curID := *pt.ActiveLLMProfileID
		if health == nil || !health.IsOpen(curID) {
			if _, cfg, ok := r.s.providerForAgent(curID, r.agentKey); ok {
				return cfg.CompactionWindow()
			}
		}
		if entries, e := r.s.m.pg.TaskLLMProfiles(taskNum); e == nil {
			for _, entry := range entries {
				if strings.EqualFold(entry.Status, "exhausted") || strings.EqualFold(entry.Status, "quota_exhausted") {
					continue
				}
				if health != nil && health.IsOpen(entry.ProfileID) {
					continue
				}
				if _, cfg, ok := r.s.providerForAgent(entry.ProfileID, r.agentKey); ok {
					return cfg.CompactionWindow()
				}
			}
		}
		if _, cfg, ok := r.s.providerForAgent(curID, r.agentKey); ok {
			return cfg.CompactionWindow()
		}
	}
	chain, err := r.s.m.pg.TaskLLMProfiles(taskNum)
	if err != nil {
		return (agent.Config{}).CompactionWindow()
	}
	if len(chain) == 0 {
		if prov, cfg, ok := r.s.globalProviderForAgent(r.agentKey); ok {
			return r.resolvePoolConfig(prov, cfg).CompactionWindow()
		}
		return (agent.Config{}).CompactionWindow()
	}
	minimum := 0
	for _, entry := range chain {
		if strings.EqualFold(entry.Status, "exhausted") {
			continue
		}
		if cfg, ok := r.s.loadProfileConfig(entry.ProfileID); ok {
			window := cfg.CompactionWindow()
			if minimum == 0 || window < minimum {
				minimum = window
			}
		}
	}
	if minimum == 0 {
		return (agent.Config{}).CompactionWindow()
	}
	return minimum
}

// agentBindingProvider resolves the profile a role is explicitly bound to
// (agents.llm_profile_id) — the highest-precedence level for task agents. ok=false
// when the role has no binding or the bound profile no longer builds, so callers
// fall through to the task chain. A bound profile stays exclusive unless
// llm_pool_bind_fallback is on, which is what poolForBinding encodes.
func (s *Server) agentBindingProvider(agentKey string) (llm.Provider, agent.Config, bool) {
	id := s.effectiveProfileForAgent(agentKey, nil)
	if id == nil {
		return nil, agent.Config{}, false
	}
	prov, cfg, ok := s.providerForAgent(*id, agentKey)
	if !ok {
		return nil, agent.Config{}, false
	}
	return s.poolForBinding(*id, prov, cfg), cfg, true
}

// globalProvider returns the process-wide provider (persisted active profile or
// environment config) — the last resort once a role has neither a binding nor a
// task chain.
func (s *Server) globalProvider() (llm.Provider, agent.Config, bool) {
	s.llm.mu.Lock()
	defer s.llm.mu.Unlock()
	if !s.llm.on || s.llm.prov == nil {
		return nil, agent.Config{}, false
	}
	return s.llm.prov, s.llm.cfg, true
}

// globalProviderForAgent applies the agent's effort override to the global
// active profile and keeps the global failover pool. Environment-only configs
// (no profile row) fall back to the shared provider with no override.
func (s *Server) globalProviderForAgent(agentKey string) (llm.Provider, agent.Config, bool) {
	if s != nil && s.m != nil && s.m.pg != nil {
		if active, err := s.m.pg.ActiveProfile(); err == nil && active != nil {
			// Only build a per-agent provider when an override actually changes
			// the request. Otherwise keep the prebuilt global provider (and its
			// failover pool) — rebuilding the pool on every model call would be
			// correct but wasteful.
			if prov, cfg, ok := s.providerForAgent(active.ID, agentKey); ok && cfg.ReasoningEffort != active.ReasoningEffort {
				return prov, cfg, true
			}
		}
	}
	return s.globalProvider()
}

// taskRuntimeAvailable reports whether every listed role can resolve a provider
// under the runtime precedence in current(): the role's own binding first, then
// the task chain, then global. An exhausted chain is a hard stop for unbound
// roles rather than a silent fall through to global — same as current().
func (s *Server) taskRuntimeAvailable(t *Task, agentKeys ...string) bool {
	if t == nil || len(agentKeys) == 0 {
		return false
	}
	state := t.llmStateSnapshot()
	unboundReady := false
	if len(state.ProfileIDs) > 0 {
		if state.ActiveID != nil {
			_, _, unboundReady = s.providerForProfile(*state.ActiveID)
		}
	} else {
		_, _, unboundReady = s.globalProvider()
	}
	for _, key := range agentKeys {
		if _, _, ok := s.agentBindingProvider(key); ok {
			continue
		}
		if !unboundReady {
			return false
		}
	}
	return true
}

// tidOfTask 把任务 id（字符串）转成 int64（给按 id 读策略的解析器用）。
func tidOfTask(t *Task) int64 {
	n, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (s *Server) invalidateTaskAgents() {
	s.agents.mu.Lock()
	old := s.agents.bundles
	s.agents.bundles = map[string]*taskAgentBundle{}
	s.agents.mu.Unlock()
	for taskID, bundle := range old {
		s.closeTaskAgentBundle(taskID, bundle)
	}
	// agent 行缓存也一起失效：任务包的构造读的就是这些行，只清包不清行等于
	// 「下次重建时又拿回旧配置」。
	s.invalidateAgentRows()
}

func (s *Server) closeTaskAgentBundle(taskID string, bundle *taskAgentBundle) {
	if bundle == nil || bundle.pl == nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !bundle.pl.WaitCompaction(wctx) {
		log.Printf("[compact] task %s 停止时后台压缩仍未结束（已放弃等待）", taskID)
	}
	bundle.pl.CloseHotSession()
}

func (s *Server) closeTaskAgentBundleFor(taskID string) {
	s.agents.mu.Lock()
	bundle := s.agents.bundles[taskID]
	s.agents.mu.Unlock()
	s.closeTaskAgentBundle(taskID, bundle)
}

func (s *Server) closeHotSessionFor(taskID string) {
	s.agents.mu.Lock()
	bundle := s.agents.bundles[taskID]
	s.agents.mu.Unlock()
	if bundle != nil && bundle.pl != nil {
		bundle.pl.CloseHotSession()
	}
}

func (s *Server) agentsForTask(t *Task) *taskAgentBundle {
	s.agents.mu.Lock()
	defer s.agents.mu.Unlock()
	if bundle := s.agents.bundles[t.ID]; bundle != nil {
		return bundle
	}
	goalRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "goals"}
	plannerRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "planner"}
	workerRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "worker"}
	mainRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "mainagent"}
	// Compaction is a separate role: it can be pinned to a cheaper/faster profile
	// without changing the model that drives planner/worker/mainagent.
	compactorRuntime := &taskLLMRuntime{s: s, taskID: t.ID, agentKey: "compactor", forcedProfileFn: s.compactorLLMProfileID}
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	window := workerRuntime.CompactionWindow()
	wk := agent.NewWorker(workerRuntime, "task-router", s.m.dir, tx, window, s.agentMaxTurns("worker"))
	wk.SetFindingRecorder(s.evidenceStore())
	wk.SetCompactionWindowResolver(workerRuntime.CompactionWindow)
	wk.SetNonStreaming(workerRuntime.nonStreaming) // 按任务当前激活 profile 的流式开关(每轮读)
	wk.SetMaxTokens(workerRuntime.maxTokens)       // 同上,输出上限也跟随当前激活 profile
	wk.SetCacheOptions(workerRuntime.cacheTTL, workerRuntime.promptCacheRetention, workerRuntime.preserveThinking)
	wk.SetNoaEnabled(s.m.NoaCompactionEnabled) // 实验功能:noa 上下文压缩(平台级开关,每 run 读)
	wk.SetRunTimeout(time.Duration(s.agentRunSeconds("worker")) * time.Second)
	wk.SetNotifyFact(t.NotifyFact)
	wk.SetNotifyWake(t.NotifyWake)
	wk.SetNotifyPremiseInvalidated(func(impacted []int64, causeNodeID, causeIntentID int64, summary string) {
		short := strings.TrimSpace(summary)
		if r := []rune(short); len(r) > 160 {
			short = string(r[:160]) + "…"
		}
		msg := fmt.Sprintf("你依赖的前置事实已被新证据 #%d 替代或推翻（%s）。请先调用 node_detail(id=%d) 核对最新事实，再决定调整攻击路径或调用 conclude_intent 止损，不要基于已失效前提继续试错。",
			causeNodeID, short, causeNodeID)
		for _, intentID := range impacted {
			if intentID <= 0 || intentID == causeIntentID {
				continue
			}
			if s.engine.SteerWork(intentID, msg) == nil {
				tmsCascadeSteersTotal.Add(1)
			}
		}
	})
	wk.SetNotifyRace(s.wireNotifyRace(t))
	wk.SetNotifyPeerTechnique(func(ev agent.PeerTechniqueEvent) {
		s.engine.BroadcastPeerTechnique(t.ID, ev)
	})
	wk.SetNotifyAsset(t.NotifyAsset)
	wk.SetNotifyWorkers(t.NotifyWorkers)
	wk.SetOnFindingRecorded(func(findingID int64) {
		s.engine.ScheduleFindingVerify(t.ID, findingID)
	})
	wk.SetProxyFunc(func() (string, string) { return s.m.ProxySnapshotForTask(t.ID) })
	wk.SetCompactionLLM(compactorRuntime.compactionLLM)
	wk.SetWebSearch(s.webSearchFor("worker"))
	wk.SetWebSearchFunc(func() agent.WebSearchOpts { return s.webSearchFor("worker") })
	wk.SetConstraintInject(s.constraintInjectWorker)  // 操作约束注入 worker(可配置,默认开)
	wk.SetExecService(s.m.Executions().ForTask(t.ID)) // P13 长任务托管执行(活过 run;nil=工具显式报未接线)
	pl := agent.NewPlanner(plannerRuntime, "task-router", s.m.dir, tx, plannerRuntime.CompactionWindow(), s.agentMaxTurns("planner"))
	pl.SetFindingRecorder(s.evidenceStore())
	pl.SetGuard(t.Guard) // 与 worker 同一把任务 Guard：Planner 开局探测不得绕过命令边界
	pl.SetCompactionWindowResolver(plannerRuntime.CompactionWindow)
	pl.SetNonStreaming(plannerRuntime.nonStreaming)
	pl.SetMaxTokens(plannerRuntime.maxTokens)
	pl.SetCacheOptions(plannerRuntime.cacheTTL, plannerRuntime.promptCacheRetention, plannerRuntime.preserveThinking)
	// verify_evidence(deep=true) 的复核走同一任务 provider chain，但必须接回
	// 引擎的在飞调用计数、任务/探索归因；否则暂停/删除/预算视图都看不到它。
	pl.SetLLMVerifier(s.taskLLMVerifier(t, pl))
	pl.SetRoundSeconds(int64(s.agentRunSeconds("planner"))) // 单轮墙钟预算（到点进收尾，不是硬杀）
	pl.SetNoaEnabled(s.m.NoaCompactionEnabled)              // 实验功能:noa 上下文压缩(平台级开关,每 run 读)
	pl.SetKillWork(s.engine.KillWork)
	pl.SetSteerWork(s.engine.SteerWork)
	pl.SetProxyFunc(func() (string, string) { return s.m.ProxySnapshotForTask(t.ID) })
	pl.SetCompactionLLM(compactorRuntime.compactionLLM)
	pl.SetWebSearch(s.webSearchFor("planner"))
	pl.SetWebSearchFunc(func() agent.WebSearchOpts { return s.webSearchFor("planner") })
	pl.SetConstraintInject(s.constraintInjectPlanner)                               // 操作约束注入 planner(可配置,默认开)
	pl.SetBoundedView(s.plannerBoundedView)                                         // 默认态势：有界黑板视图 / 全量
	pl.SetAutoContextResetEnabled(s.plannerAutoContextResetEnabled)                 // 持续偏航/长期零产出自动清空热上下文（可配置，默认关）
	pl.SetWorkerConcurrency(func() int { return s.engine.taskConcurrencyLimit(t) }) // 队列背压与预算跟随任务并发槽
	pl.SetNotifyWorkers(t.NotifyWorkers)                                            // add_intent 落库后立即唤醒独立 worker 调度
	pl.SetOnFindingRecorded(func(findingID int64) {
		s.engine.ScheduleFindingVerify(t.ID, findingID)
	})
	pl.SetExecService(s.m.Executions().ForTask(t.ID)) // P13 长任务托管执行(planner 也能起/查/停)
	// 穷尽复核反馈：上一轮声明穷尽被复核员否掉时，把结论下发到下一轮规划输入。
	// cold-digest §7: 冷节点后台压缩。引擎经权威解析器实际驱动的就是这套 per-task planner
	// (agentsForTask),Compactor 必须接在这里。走任务路由的 planner provider(§4:与 agent
	// 同模型,随任务 LLM 链解析),压缩用 Complete 一次性生成 body。
	compactorProvider := llm.Provider(plannerRuntime)
	if s.compactorLLMProfileID() > 0 {
		compactorProvider = compactorRuntime
	}
	pl.SetCompactor(agent.NewCompactor(compactorProvider, "task-router"))
	main := agent.NewMainAgent(mainRuntime, "task-router", s.m.dir, tx, mainRuntime.CompactionWindow(), s.agentMaxTurns("mainagent"))
	main.SetFindingRecorder(s.evidenceStore())
	// 任务内的人在环路也要过拦截面：它同样带 Bash/WebFetch，而且这里拿得到任务的真实 id，
	// 所以拦截规则、LLM 兜底裁判、RoE 授权范围门都该生效（此前漏挂——guard 是任务自带的，
	// 却没有接到 mainagent 的 run 上，等于这条路径三样门都没有）。
	main.SetGuard(t.Guard)
	main.SetCompactionWindowResolver(mainRuntime.CompactionWindow)
	main.SetNonStreaming(mainRuntime.nonStreaming)
	main.SetMaxTokens(mainRuntime.maxTokens)
	main.SetCacheOptions(mainRuntime.cacheTTL, mainRuntime.promptCacheRetention, mainRuntime.preserveThinking)
	main.SetNoaEnabled(s.m.NoaCompactionEnabled) // 实验功能:noa 上下文压缩(平台级开关,每 run 读)
	main.SetProxyFunc(func() (string, string) { return s.m.ProxySnapshotForTask(t.ID) })
	main.SetCompactionLLM(compactorRuntime.compactionLLM)
	main.SetWebSearch(s.webSearchFor("mainagent"))
	main.SetWebSearchFunc(func() agent.WebSearchOpts { return s.webSearchFor("mainagent") })
	main.SetSteerWork(s.engine.SteerWork) // steer_work：人对运行中 work 实时纠偏
	main.SetHumanSteerDrain(s.popMainSteer)
	main.SetNotifyUserAsset(t.NotifyUserAsset)
	main.SetNotifyWorkers(t.NotifyWorkers)
	main.SetResetPlannerContext(func(ctx context.Context, clearTodos bool, reason string) (agent.PlannerContextResetResult, error) {
		if t == nil {
			return agent.PlannerContextResetResult{}, fmt.Errorf("当前任务不可用")
		}
		var pl *agent.Planner
		if s.taskRuntimeAvailable(t, "planner") {
			pl, _ = s.engine.snapshotFor(t)
		}
		res, err := s.engine.ResetPlannerContext(ctx, t, pl, clearTodos, reason)
		if err != nil {
			return agent.PlannerContextResetResult{}, err
		}
		return agent.PlannerContextResetResult{
			ContextSeg:   res.ContextSeg,
			ClearedTodos: res.ClearedTodos,
			WasRunning:   res.WasRunning,
			Woken:        res.Woken,
		}, nil
	})
	// Clash 出口切换：WAF 封禁出口时，worker/planner/主 Agent 都能调用 rotate_egress。
	// 任务只切自己绑定的 Selector 组，不会移动其它任务的出口 IP；真正的安全校验
	// （只选非 DIRECT 节点、验证出口 IP 变化、失败不直连）在 Manager.RotateEgressForTask。
	rotateEgress := func(reason string) (string, error) {
		res, err := s.m.RotateEgressForTask(s.ctx, t.ID, reason)
		if err != nil {
			return "", err
		}
		return res.Summary(), nil
	}
	listEgressNodes := func(ctx context.Context, group string) (agent.EgressNodeCatalog, error) {
		cat, err := s.m.ClashNodeCatalogForTask(ctx, t.ID, group)
		if err != nil {
			return agent.EgressNodeCatalog{}, err
		}
		out := agent.EgressNodeCatalog{
			Group: cat.Group, Now: cat.Now, Groups: cat.Groups,
			FallbackGroup: cat.FallbackGroup,
			Nodes:         make([]agent.EgressNodeInfo, 0, len(cat.Nodes)),
		}
		for _, n := range cat.Nodes {
			out.Nodes = append(out.Nodes, agent.EgressNodeInfo{
				Name: n.Name, Type: n.Type, Region: n.Region, DelayMS: n.DelayMS, Current: n.Current,
			})
		}
		return out, nil
	}
	selectEgressNode := func(ctx context.Context, group, node, reason string) (string, error) {
		res, err := s.m.SelectEgressNodeForTask(ctx, t.ID, group, node, reason)
		if err != nil {
			return "", err
		}
		return res.Summary(), nil
	}
	wk.SetRotateEgressHandler(rotateEgress)
	pl.SetRotateEgressHandler(rotateEgress)
	main.SetRotateEgressHandler(rotateEgress)
	wk.SetEgressNodesHandler(listEgressNodes)
	main.SetEgressNodesHandler(listEgressNodes)
	wk.SetSelectEgressNodeHandler(selectEgressNode)
	main.SetSelectEgressNodeHandler(selectEgressNode)
	wk.SetProxyFailureHook(s.m.ObserveProxyFailure)
	pl.SetProxyFailureHook(s.m.ObserveProxyFailure)
	main.SetProxyFailureHook(s.m.ObserveProxyFailure)
	bundle := &taskAgentBundle{
		runtime: goalRuntime, plannerRuntime: plannerRuntime, workerRuntime: workerRuntime,
		mainRuntime: mainRuntime, pl: pl, wk: wk, main: main,
	}
	s.agents.bundles[t.ID] = bundle
	return bundle
}

func (s *Server) syncTaskLLMState(pt *db.Task) {
	if pt == nil {
		return
	}
	id := fmt.Sprintf("%d", pt.ID)
	s.m.mu.Lock()
	if task := s.m.tasks[id]; task != nil {
		task.setLLMState(pt.LLMProfileID, pt.ActiveLLMProfileID, pt.LLMProfileIDs, pt.LLMChainRevision, pt.LLMFailoverState, pt.LLMFailoverReason)
	}
	s.m.mu.Unlock()
}

func (s *Server) emitTaskLLMTransition(t *Task, transition db.TaskLLMTransition, cause error) {
	if t == nil {
		return
	}
	previous := s.llmAuditProfile(transition.PreviousProfileID)
	var next *llmAuditProfile
	if transition.NextProfileID != nil {
		next = s.llmAuditProfile(*transition.NextProfileID)
	}
	mode := "automatic"
	kind := "llm_switch"
	summary := fmt.Sprintf("%s 额度不足", llmAuditProfileLabel(previous))
	if transition.NextProfileID != nil {
		summary += fmt.Sprintf("，后续调用切换到 %s", llmAuditProfileLabel(next))
	} else {
		mode = "exhausted"
		kind = "llm_failover"
		summary += "，配置链已耗尽"
	}
	metadata, _ := json.Marshal(llmActivityMetadata{LLMTransition: llmTransitionAudit{
		Mode: mode, Reason: cause.Error(), Previous: previous, Next: next,
	}})
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: kind, IsError: transition.ChainExhausted, Summary: summary, Detail: cause.Error(), Metadata: metadata})
	log.Printf("[llm-failover] task %s: %s", t.ID, summary)
}

func (s *Server) llmAuditProfile(id int64) *llmAuditProfile {
	if id <= 0 || s.m == nil || s.m.pg == nil {
		return nil
	}
	p, err := s.m.pg.ProfileByID(id)
	if err != nil || p == nil {
		return &llmAuditProfile{ID: id, Name: fmt.Sprintf("配置 #%d", id)}
	}
	return &llmAuditProfile{ID: p.ID, Name: p.Name, Format: p.Format, Model: p.Model}
}

func llmAuditProfileLabel(profile *llmAuditProfile) string {
	if profile == nil {
		return "默认配置"
	}
	name := profile.Name
	if name == "" {
		name = fmt.Sprintf("配置 #%d", profile.ID)
	}
	detail := []string{}
	if profile.Format != "" {
		detail = append(detail, profile.Format)
	}
	if profile.Model != "" {
		detail = append(detail, profile.Model)
	}
	if len(detail) == 0 {
		return name
	}
	return fmt.Sprintf("%s（%s）", name, strings.Join(detail, " / "))
}

func sameOptionalID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Server) emitManualTaskLLMSwitch(t *Task, previousID, nextID *int64) db.Activity {
	previous := (*llmAuditProfile)(nil)
	next := (*llmAuditProfile)(nil)
	if previousID != nil {
		previous = s.llmAuditProfile(*previousID)
	}
	if nextID != nil {
		next = s.llmAuditProfile(*nextID)
	}
	summary := fmt.Sprintf("用户手动将任务 LLM 从 %s 切换到 %s", llmAuditProfileLabel(previous), llmAuditProfileLabel(next))
	metadata, _ := json.Marshal(llmActivityMetadata{LLMTransition: llmTransitionAudit{
		Mode: "manual", Reason: "用户手动切换任务 LLM", Previous: previous, Next: next,
	}})
	return s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "llm_switch", Summary: summary, Detail: summary, Metadata: metadata})
}

// wireNotifyRace binds a race resolution to this task: record the single race_won
// trigger and cancel the losing worker runs. Cancellation reuses the engine's
// named-cause path (cancelWork) plus the long-task cancel, exactly like the
// planner's kill_work — the DB rows are already race_lost, so runIntent's
// AbortRaceLost short-circuit keeps the settlement from writing a second state.
func (s *Server) wireNotifyRace(t *Task) func(o db.RaceOutcome) {
	return func(o db.RaceOutcome) {
		if !o.Won || len(o.Losers) == 0 {
			return
		}
		t.NotifyRaceWon(o)
		if s.engine == nil {
			return
		}
		for _, id := range o.Losers {
			s.engine.cancelWork(id, agent.AbortRaceLost)
			if ex := s.m.Executions(); ex != nil {
				ex.CancelForIntent(context.Background(), id, fmt.Sprintf("赛马落选：同组意图 #%d 已先产出证据", o.WinnerIntentID))
			}
		}
	}
}
