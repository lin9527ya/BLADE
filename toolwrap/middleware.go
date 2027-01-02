package toolwrap

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lin9527ya/Norma/llm"
	actool "github.com/lin9527ya/Norma/tool"
)

func resultText(res actool.Result) string {
	if len(res.Content) == 0 {
		return ""
	}
	var b strings.Builder
	for i, blk := range res.Content {
		if blk.Type == llm.BlockText && blk.Text != "" {
			if b.Len() > 0 && i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

// internalTools are pure platform/graph/control tools that never hit external
// target hosts and must pass through untouched (no nonce wrapper, no host
// locking, no root-domain rate limiting).
var internalTools = map[string]bool{
	"graph_overview":           true,
	"query_blackboard":         true,
	"list_open_intents":        true,
	"list_findings":            true,
	"list_facts":               true,
	"node_detail":              true,
	"expand_digest":            true,
	"get_worker_output":        true,
	"get_worker_trace":         true,
	"list_worker_traces":       true,
	"search_all_worker_traces": true,
	"list_goals":               true,
	"create_goal":              true,
	"add_intent":               true,
	"propose_intents":          true,
	"conclude_intent":          true,
	"update_intent":            true,
	"prove_goal":               true,
	"goal_met":                 true,
	"kill_work":                true,
	"steer_work":               true,
	"report_finding":           true,
	"report_foothold":          true,
	"report_credential":        true,
	"report_artifact":          true,
	"record_detection":         true,
	"record_fact":              true,
	"record_technique":         true,
	"record_playbook_feedback": true,
	"mark_fact_stale":          true,
	"query_entities":           true,
	"verify_evidence":          true,
	"session_set_auth":         true,
	"insert_assets":            true,
	"add_hint":                 true,
	"set_goals":                true,
	"set_constraints":          true,
	"list_companies":           true,
	"list_assets":              true,
	"asset_neighbors":          true,
	"add_company_scope":        true,
	"add_task_scope":           true,
	"list_task_scope":          true,
	"request_scope_expansion":  true,
	"list_untested_assets":     true,
	"read_artifact":            true,
	"traffic_search":           true,
	"traffic_get":              true,
	"traffic_blob":             true,
	"get_finding_traffic":      true,
	"bind_finding_traffic":     true,
	"update_finding_report":    true,
	"save_task_report":         true,
	"TodoWrite":                true,
	"TaskCreate":               true,
	"TaskUpdate":               true,
	"TaskList":                 true,
	"TaskGet":                  true,
	"Read":                     true,
	"Write":                    true,
	"Edit":                     true,
	"LS":                       true,
	"Sleep":                    true,
	"Skill":                    true,
}

// IsInternalTool reports whether toolName is a pure platform/graph tool
// exempt from external host locking, rate limiting, and nonce framing.
func IsInternalTool(toolName string) bool {
	return internalTools[toolName]
}

// AuditHook receives security/protective middleware events (nonce exfiltration
// blocks, shared rate-limit cooldowns, infra fault isolations) so they surface
// transparently in the task's system audit stream.
type AuditHook func(taskID int64, kind, summary, detail string)

// Middleware wraps external/network/command CoreTools with physical-layer guards:
//  1. Outbound task-nonce exfiltration blocking
//  2. In-process per-(task, root_domain) token-bucket rate limiting (read-storm guard)
//  3. In-process per-(task, host) KeyedRWMutex
//  4. Three-domain fault classification (INFRA_ERROR / TARGET_DEGRADED + shared cooldown)
//  5. Stable single-task untrusted boundary framing (KV-cache friendly)
//
// Large output offloading remains handled by BLADE's existing CAS artifact archiver
// (db/output_artifacts.go + agent/tool_output_guard.go + read_artifact).
type Middleware struct {
	locks   *HostLockManager
	limiter *DomainRateLimiter
	nonces  *TaskNonceRegistry
	onAudit AuditHook
}

func NewMiddleware() *Middleware {
	return &Middleware{
		locks:   NewHostLockManager(),
		limiter: NewDomainRateLimiter(0, 0),
		nonces:  NewTaskNonceRegistry(),
	}
}

// SetAuditHook installs the task-level system-audit emitter for middleware events.
func (m *Middleware) SetAuditHook(fn AuditHook) {
	if m != nil {
		m.onAudit = fn
	}
}

func (m *Middleware) audit(taskID int64, kind, summary, detail string) {
	if m != nil && m.onAudit != nil && taskID > 0 {
		m.onAudit(taskID, kind, summary, detail)
	}
}

// NonceFor returns the task's stable untrusted-boundary nonce (for tests/audits).
func (m *Middleware) NonceFor(taskID int64) string {
	if m == nil {
		return ""
	}
	return m.nonces.GetOrCreate(taskID)
}

// ClearTask releases in-memory lock, rate-limit, and nonce state when a task stops/deletes.
func (m *Middleware) ClearTask(taskID int64) {
	if m == nil || taskID <= 0 {
		return
	}
	m.locks.ClearTask(taskID)
	m.limiter.ClearTask(taskID)
	m.nonces.Forget(taskID)
}

// Wrap decorates t if it is an external/target-facing tool; pure internal tools
// pass through unchanged.
func (m *Middleware) Wrap(taskID int64, t actool.CoreTool) actool.CoreTool {
	if m == nil || t == nil || taskID <= 0 || internalTools[t.Name()] {
		return t
	}
	return &wrappedTool{CoreTool: t, mw: m, taskID: taskID}
}

type wrappedTool struct {
	actool.CoreTool
	mw     *Middleware
	taskID int64
}

func (w *wrappedTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	nonce := w.mw.nonces.GetOrCreate(w.taskID)
	if DetectNonceLeak(nonce, in) {
		w.mw.audit(w.taskID, "taint_block",
			fmt.Sprintf("【污点防线拦截】工具 %s 出站参数包含任务定界符 Nonce，已阻断外泄", w.CoreTool.Name()),
			fmt.Sprintf("tool=%s task=%d", w.CoreTool.Name(), w.taskID))
		return actool.Errorf("【BLADE 污点防线】出站参数包含隔离定界符 Nonce，疑似间接提示注入外泄，已拦截本次调用。"), nil
	}

	host := extractTargetHost(in)
	if host != "" && w.mw.limiter != nil {
		if waitErr := w.mw.limiter.Wait(ctx, w.taskID, host); waitErr != nil {
			return actool.Result{}, waitErr
		}
	}
	mutating := !w.CoreTool.IsReadOnly(in)
	unlock, lockErr := w.mw.locks.Acquire(ctx, w.taskID, host, mutating)
	if lockErr != nil {
		return actool.Result{}, lockErr
	}
	defer unlock()

	res, err := w.CoreTool.Call(ctx, in, tc)
	if err != nil {
		if cls := ClassifyFault(err, ""); cls != FaultNone {
			if cls == FaultTargetDegraded && host != "" {
				w.mw.limiter.Penalize(w.taskID, host, defaultDegradedCooldown)
				w.mw.audit(w.taskID, "rate_cooldown",
					fmt.Sprintf("【根域限流冷却】%s 触发 %s，已对同根域施加 %v 共享冷却", RootDomainKey(host), cls, defaultDegradedCooldown),
					fmt.Sprintf("tool=%s host=%s err=%v", w.CoreTool.Name(), host, err))
			} else {
				w.mw.audit(w.taskID, "infra_fault",
					fmt.Sprintf("【三域故障隔离】工具 %s 命中 %s（已拦截避免污染业务图）", w.CoreTool.Name(), cls),
					fmt.Sprintf("tool=%s host=%s err=%v", w.CoreTool.Name(), host, err))
			}
			return actool.Errorf(fmt.Sprintf("【系统故障域:%s·可重试】%v（此为环境/限流故障，严禁据此将目标方向记为证伪，请稍后重试或换出口/策略）", cls, err)), nil
		}
		return res, err
	}

	raw := resultText(res)
	if res.IsError {
		if cls := ClassifyFault(nil, raw); cls != FaultNone {
			if cls == FaultTargetDegraded && host != "" {
				w.mw.limiter.Penalize(w.taskID, host, defaultDegradedCooldown)
				w.mw.audit(w.taskID, "rate_cooldown",
					fmt.Sprintf("【根域限流冷却】%s 触发 %s，已对同根域施加 %v 共享冷却", RootDomainKey(host), cls, defaultDegradedCooldown),
					fmt.Sprintf("tool=%s host=%s raw=%s", w.CoreTool.Name(), host, raw))
			} else {
				w.mw.audit(w.taskID, "infra_fault",
					fmt.Sprintf("【三域故障隔离】工具 %s 命中 %s（已拦截避免污染业务图）", w.CoreTool.Name(), cls),
					fmt.Sprintf("tool=%s host=%s raw=%s", w.CoreTool.Name(), host, raw))
			}
			res.Content = []llm.ContentBlock{llm.TextBlock(fmt.Sprintf("【系统故障域:%s·可重试】%s\n（此为环境/限流故障，严禁据此将目标方向记为证伪）", cls, raw))}
			return res, nil
		}
		return res, nil
	}

	if raw != "" {
		res.Content = []llm.ContentBlock{llm.TextBlock(WrapUntrusted(nonce, raw))}
	}
	return res, nil
}

func extractTargetHost(in json.RawMessage) string {
	if len(in) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(in, &obj) == nil {
		for _, k := range []string{"url", "target", "host", "endpoint", "command"} {
			if s, ok := obj[k].(string); ok && s != "" {
				if h := CanonicalHost(s); h != "" {
					return h
				}
			}
		}
	}
	return CanonicalHost(string(in))
}
