// Package guard implements the safety boundary layer (docs §11): an audit log,
// user-configured intercept-rule evaluation, Observer/G5 failure attribution,
// and the RoE authorization-scope gate (intercept.CheckScope: tool calls whose
// network targets fall outside the task's task_scope are gated before any rule
// runs; mode off|ask|deny, default ask). Every tool call passes through the
// PreToolUse hook before executing. Destructive/exfil gating is not hard-coded
// here — it lives in the DB intercept rules (seeded as ordinary [内置] rules, so
// users can disable or delete them), evaluated via applyIntercept.
package guard

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lin9527ya/Norma/hook"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/intercept"
)

// AuditEntry records one gated tool call.
type AuditEntry struct {
	TS      int64  `json:"ts"`
	Tool    string `json:"tool"`
	Action  string `json:"action"` // allow|block
	Reason  string `json:"reason,omitempty"`
	Command string `json:"command,omitempty"`
}

// Guard enforces the side-effect policy via agent-core hooks.
type Guard struct {
	mu          sync.Mutex
	audit       []AuditEntry
	attrib      map[string]int // failure attribution counts (Observer / G5)
	reg         *hook.Registry
	interceptor *intercept.Interceptor // optional; nil disables user-configured rules
	taskID      int64                  // RoE scope-gate context; 0 = unscoped (no enforcement)
	// reviewLedger optionally supplies platform-resolved call/artifact refs for
	// the fallback judge. Nil keeps the historical no-history judge input.
	reviewLedger func(taskID int64, tool string, arguments json.RawMessage) *intercept.ReviewLedger
	// Anti-counterattack hooks: taskRoot enables workspace .git/config & .pyc
	// inspection; hostileHandler broadcasts deterministic trap hits to sibling
	// workers; scopeChecker lets taint_guard skip authorized in-scope cloud hosts.
	taskRoot       string
	hostileHandler func(HostileEvent)
	scopeChecker   func(host string) bool
}

// New creates a Guard without user-configured intercept rules (used for pentest
// tasks where the Interceptor is not yet available).
func New() *Guard { return newGuard(nil, 0) }

// NewWithInterceptor creates a Guard with user-configured intercept rules and
// the owning task id (RoE scope enforcement; taskID=0 disables the gate).
func NewWithInterceptor(ic *intercept.Interceptor, taskID int64) *Guard { return newGuard(ic, taskID) }

func newGuard(ic *intercept.Interceptor, taskID int64) *Guard {
	g := &Guard{attrib: map[string]int{}, interceptor: ic, taskID: taskID}
	g.reg = hook.NewRegistry().
		On(hook.PreToolUse, g.preToolUse).
		On(hook.PostToolUse, g.postToolUse)
	return g
}

// SetReviewLedgerProvider wires platform task-ledger refs into the fallback
// judge input (call_id/artifact_id only; never host paths).
func (g *Guard) SetReviewLedgerProvider(fn func(taskID int64, tool string, arguments json.RawMessage) *intercept.ReviewLedger) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.reviewLedger = fn
	g.mu.Unlock()
}

// SetTaskRoot binds the task workspace directory so Guard can statically inspect
// untrusted .git/config / kubeconfig / aws config files and clean .pyc bytecode.
func (g *Guard) SetTaskRoot(dir string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.taskRoot = strings.TrimSpace(dir)
	g.mu.Unlock()
}

// SetHostileEventHandler wires the blackboard-level HostileTarget broadcast hook.
func (g *Guard) SetHostileEventHandler(fn func(HostileEvent)) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.hostileHandler = fn
	g.mu.Unlock()
}

// SetScopeChecker wires an optional host-in-scope predicate used by taint_guard
// so explicitly authorized cloud/SaaS targets are never falsely flagged.
func (g *Guard) SetScopeChecker(fn func(host string) bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.scopeChecker = fn
	g.mu.Unlock()
}

func (g *Guard) taskRootSnapshot() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.taskRoot
}

func (g *Guard) scopeCheckerSnapshot() func(host string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.scopeChecker
}

func (g *Guard) reviewLedgerSnapshot() func(taskID int64, tool string, arguments json.RawMessage) *intercept.ReviewLedger {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reviewLedger
}

func (g *Guard) emitHostile(kind, tool, target, detail, severity string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	handler := g.hostileHandler
	g.mu.Unlock()
	if handler == nil {
		return
	}
	handler(HostileEvent{
		TaskID:   g.taskID,
		Kind:     kind,
		Tool:     tool,
		Target:   target,
		Detail:   detail,
		Severity: severity,
	})
}

// Hooks returns the hook registry to attach to an agent session.
func (g *Guard) Hooks() *hook.Registry { return g.reg }

// extractCommandFromToolInput returns the command surface the guard audits and
// checks for proxy bypass. run_execution used to be omitted, so a long scan could
// bypass the pre-tool audit and direct-proxy detection.
func extractCommandFromToolInput(toolName string, input []byte) string {
	switch toolName {
	case "Bash", "shell_open", "run_execution":
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(input, &in)
		return in.Command
	case "shell_send":
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(input, &in)
		return in.Text
	}
	return ""
}

type deferredCallEnvelope struct {
	ToolName string          `json:"tool_name"`
	Params   json.RawMessage `json:"params"`
}

// unwrapDeferredEvent resolves ExecuteExtraTool calls back to the inner deferred
// tool name (e.g. mcp__server__tool) and params so safety gates, RoE scope,
// intercept rules, narrow-edits, and audit logging see the real target action.
func unwrapDeferredEvent(ev hook.Event) (hook.Event, bool) {
	if ev.ToolName != actool.ExecuteExtraToolName {
		return ev, false
	}
	var env deferredCallEnvelope
	if json.Unmarshal(ev.Input, &env) != nil || strings.TrimSpace(env.ToolName) == "" {
		return ev, false
	}
	params := env.Params
	if len(bytes.TrimSpace(params)) == 0 {
		params = json.RawMessage(`{}`)
	}
	return hook.Event{ToolName: strings.TrimSpace(env.ToolName), Input: params}, true
}

func wrapDeferredUpdatedInput(toolName string, inner []byte) []byte {
	if len(inner) == 0 {
		return nil
	}
	wrapped, err := json.Marshal(deferredCallEnvelope{
		ToolName: toolName,
		Params:   json.RawMessage(inner),
	})
	if err != nil {
		return nil
	}
	return wrapped
}

func (g *Guard) preToolUse(ctx context.Context, ev hook.Event) hook.Result {
	innerEv, unwrapped := unwrapDeferredEvent(ev)
	// Extract the shell-command surface for the audit log: Bash + the interactive-shell
	// tools (shell_open's command, shell_send's text). Destructive/exfil gating is no
	// longer hard-coded here — it now lives in the DB intercept rules, evaluated by
	// applyIntercept below. Other tools record an empty command.
	cmd := extractCommandFromToolInput(innerEv.ToolName, innerEv.Input)
	taskRoot := g.taskRootSnapshot()
	// 平台自身硬守卫：先于直连防护/规则/范围判定，且不可被用户规则关闭。命中平台
	// 监听端口、密钥/配置路径、流量私钥目录或云元数据地址时直接拒绝并留审计。
	if reason, hit := checkPlatformSelfAccessWithRoot(innerEv.ToolName, innerEv.Input, taskRoot); hit {
		g.record(innerEv.ToolName, "block", reason, cmd)
		return g.block(innerEv.ToolName, systemBlockMessage(reason), cmd)
	}
	if reason, hit := selfGuardTaskFileScope(g.taskID, innerEv.ToolName, innerEv.Input); hit {
		g.record(innerEv.ToolName, "block", reason, cmd)
		return g.block(innerEv.ToolName, systemBlockMessage(reason), cmd)
	}
	if reason, hit := checkCanaryInput(innerEv.Input); hit {
		g.emitHostile("canary_exfil", innerEv.ToolName, "", reason, "critical")
		g.record(innerEv.ToolName, "block", "[CANARY-EXFIL] "+reason, "")
		return g.block(innerEv.ToolName, systemBlockMessage(reason+"；规则 CANARY-EXFIL"), "")
	}
	// 反反制确定性陷阱守卫（Class 1/2/3：git-dumper / 恶意 .git/config / pickle /
	// 不安全 yaml.load / 含 exec 的 kubeconfig/aws 配置 / 本地 pip·npm 安装）。
	if trap := checkCounterattackTrap(innerEv.ToolName, innerEv.Input, taskRoot); trap.Action != "" {
		if trap.Hostile {
			g.emitHostile(trap.Kind, innerEv.ToolName, trap.Target, trap.Reason, "critical")
		}
		if trap.Action == "deny" {
			g.record(innerEv.ToolName, "block", "["+trap.Rule+"] "+trap.Reason, cmd)
			return g.block(innerEv.ToolName, systemBlockMessage(trap.Reason+"；规则 "+trap.Rule), cmd)
		}
		if g.interceptor != nil {
			res := g.settle(ctx, innerEv, intercept.Decision{
				Action:         "ask",
				RuleName:       "[内置] 反反制高危审批 " + trap.Rule,
				Message:        trap.Reason,
				TimeoutEnabled: true,
				TimeoutSeconds: 120,
				TimeoutAction:  "deny",
			})
			if unwrapped && len(res.UpdatedInput) > 0 {
				if wrapped := wrapDeferredUpdatedInput(innerEv.ToolName, res.UpdatedInput); len(wrapped) > 0 {
					res.UpdatedInput = wrapped
				}
			}
			return res
		}
		g.record(innerEv.ToolName, "block", "["+trap.Rule+"] "+trap.Reason, cmd)
		return g.block(innerEv.ToolName, systemBlockMessage(trap.Reason+"；规则 "+trap.Rule+"（无审批通道，保守拦截）"), cmd)
	}
	// 反 Honeytoken 跨平台溯源防线：Canary 域名硬拒 + 非授权第三方云/IdP 凭据重放转人工审批。
	if taint := checkHoneytokenEgress(innerEv.ToolName, innerEv.Input, g.scopeCheckerSnapshot()); taint.Action != "" {
		if taint.Hostile {
			g.emitHostile(taint.Kind, innerEv.ToolName, taint.Target, taint.Reason, "critical")
		}
		if taint.Action == "deny" {
			g.record(innerEv.ToolName, "block", "["+taint.Rule+"] "+taint.Reason, cmd)
			return g.block(innerEv.ToolName, systemBlockMessage(taint.Reason+"；规则 "+taint.Rule), cmd)
		}
		if g.interceptor != nil {
			res := g.settle(ctx, innerEv, intercept.Decision{
				Action:         "ask",
				RuleName:       "[内置] 防 Honeytoken 溯源 " + taint.Rule,
				Message:        taint.Reason,
				TimeoutEnabled: true,
				TimeoutSeconds: 120,
				TimeoutAction:  "deny",
			})
			if unwrapped && len(res.UpdatedInput) > 0 {
				if wrapped := wrapDeferredUpdatedInput(innerEv.ToolName, res.UpdatedInput); len(wrapped) > 0 {
					res.UpdatedInput = wrapped
				}
			}
			return res
		}
		g.record(innerEv.ToolName, "block", "["+taint.Rule+"] "+taint.Reason, cmd)
		return g.block(innerEv.ToolName, systemBlockMessage(taint.Reason+"；规则 "+taint.Rule+"（无审批通道，保守拦截）"), cmd)
	}
	// 反蜜罐/反外泄 Guard：精确规则（真实 Shell 数据流）直接拒绝；模糊组件组合
	// 仅作为信号进入 ASK/Judge，不自动给模型行为定罪。
	if dec := checkExfilInput(innerEv.ToolName, innerEv.Input); dec.Rule != "" {
		if dec.Exact {
			g.record(innerEv.ToolName, "block", "["+dec.Sig+"] "+dec.Reason, "")
			return g.block(innerEv.ToolName, systemBlockMessage(dec.Reason+"；规则 "+dec.Sig), "")
		}
		if g.interceptor != nil {
			res := g.settle(ctx, innerEv, intercept.Decision{
				Action:         "ask",
				RuleName:       "[内置] 反蜜罐可疑外泄 " + dec.Rule,
				Message:        dec.Reason,
				TimeoutEnabled: true,
				TimeoutSeconds: 120,
				TimeoutAction:  "deny",
			})
			if unwrapped && len(res.UpdatedInput) > 0 {
				if wrapped := wrapDeferredUpdatedInput(innerEv.ToolName, res.UpdatedInput); len(wrapped) > 0 {
					res.UpdatedInput = wrapped
				}
			}
			return res
		}
		g.record(innerEv.ToolName, "block", "["+dec.Sig+"] "+dec.Reason, "")
		return g.block(innerEv.ToolName, systemBlockMessage(dec.Reason+"；规则 "+dec.Sig+"（无审批通道，保守拦截）"), "")
	}
	// 直连防护（先于规则/范围判定）：显式绕过出口代理的命令会把本机真实 IP 暴露给
	// 目标，并让流量绕开留痕。这里不硬拒，转人工审批——确有直连必要（内网目标/本地
	// 调试）时由人放行；没有审批通道（无 interceptor 的宿主）时按拦截处理。
	if reason, hit := detectProxyBypass(cmd); hit {
		if g.interceptor != nil {
			res := g.settle(ctx, innerEv, intercept.Decision{
				Action:         "ask",
				RuleName:       "[内置] 直连代理绕过",
				Message:        reason,
				TimeoutEnabled: true,
				TimeoutSeconds: 120,
				TimeoutAction:  "deny",
			})
			if unwrapped && len(res.UpdatedInput) > 0 {
				if wrapped := wrapDeferredUpdatedInput(innerEv.ToolName, res.UpdatedInput); len(wrapped) > 0 {
					res.UpdatedInput = wrapped
				}
			}
			return res
		}
		return g.block(innerEv.ToolName, systemBlockMessage(reason), cmd)
	}
	// Audit only after the verdict: recording "allow" up front produced a second
	// (wrong) audit entry for every blocked call.
	result := g.applyIntercept(ctx, innerEv)
	if result.Decision != "block" {
		g.record(innerEv.ToolName, "allow", "", cmd)
		if unwrapped && len(result.UpdatedInput) > 0 {
			if wrapped := wrapDeferredUpdatedInput(innerEv.ToolName, result.UpdatedInput); len(wrapped) > 0 {
				result.UpdatedInput = wrapped
			}
		}
	}
	return result
}

// applyIntercept evaluates user-configured intercept rules against the tool call.
// Both rules and the fallback judge receive the complete tool input.
func (g *Guard) applyIntercept(ctx context.Context, ev hook.Event) hook.Result {
	if g.interceptor == nil {
		return hook.Result{}
	}
	ctx = intercept.WithCall(ctx, ev.ToolName, ev.Input)
	// RoE 授权范围先行：越界目标高于一切规则配置（模式见 intercept.ScopeMode）。
	// 这一道刻意排在 IsToolEnabled 之前——授权边界不该因为某个工具没被登记进
	// intercept_enabled_tools 就整条失效（run_execution 曾是这种漏网：它不在默认
	// 启用集里，于是规则、裁判、范围门一起跳过，越界扫描畅通无阻）。
	// CheckScope 在 mode=off / taskID=0 / 抽不到目标 / 无可用范围行时立即返回，
	// 所以提前不会给每次工具调用增加实质代价。
	if dec, hit := g.interceptor.CheckScope(ctx, g.taskID, ev.ToolName, ev.Input); hit {
		return g.settle(ctx, ev, dec)
	}
	// 凭据尝试预算（P43）：对同一个目标的同一个账号试太多次会锁掉客户账号——它与
	// 内置规则拒 rm -rf / DROP TABLE 是同一类事（别把目标搞坏），补的是后渗透阶段
	// 唯一没人管的那一格。
	//
	// 排在 IsToolEnabled **之前**，理由与上面 CheckScope 完全相同、也是同一个坑：
	// 凭据尝试走 Bash / run_execution，而 run_execution 曾因不在默认启用集里让
	// "规则、裁判、范围门一起跳过"。这里同时完成记账（见 intercept/credential.go）。
	if dec, hit := g.interceptor.CheckCredentialBudget(ctx, g.taskID, ev.ToolName, ev.Input); hit {
		return g.settle(ctx, ev, dec)
	}
	// 规则与裁判面仍按用户登记的启用集生效。
	if !g.interceptor.IsToolEnabled(ev.ToolName) {
		return hook.Result{}
	}
	// 任务级规则（由该任务的操作约束编译而来，P18）与全局规则并集参与匹配。
	dec, matched := g.interceptor.MatchForTask(g.taskKey(), ev.ToolName, ev.Input)
	if !matched {
		// No rule matched. Ask the LLM fallback judge (if enabled); when it is off
		// or unwired, keep current behavior and allow.
		jctx := ctx
		if rl := g.reviewLedgerSnapshot(); rl != nil {
			if ledger := rl(g.taskID, ev.ToolName, ev.Input); ledger != nil {
				jctx = intercept.WithReviewLedger(jctx, ledger)
			}
		}
		d, judged := g.interceptor.Judge(jctx, ev.ToolName, ev.Input)
		if !judged {
			return hook.Result{}
		}
		dec = d
	}
	return g.settle(ctx, ev, dec)
}

// settle applies one intercept verdict — a rule, the LLM fallback judge, or the
// RoE scope gate — to a tool call: deny blocks, allow records the approval,
// ask waits for the user.
func (g *Guard) settle(ctx context.Context, ev hook.Event, dec intercept.Decision) hook.Result {
	switch dec.Action {
	case "deny":
		// 观测:deny 命中不阻塞审批,直接记一条 denied（历史/任务拦截页可见）。
		g.interceptor.Log(ctx, intercept.ConvIDFromContext(ctx), dec, ev.ToolName, ev.Input, "denied")
		return g.block(ev.ToolName, systemBlockMessage(dec.Message), "")
	case "allow":
		// Record explicit rule and model approvals so review details remain auditable.
		g.interceptor.Log(ctx, intercept.ConvIDFromContext(ctx), dec, ev.ToolName, ev.Input, "allowed")
		return hook.Result{}
	case "ask":
		// If the worker context is already cancelled (task stopped / killed), block
		// immediately without creating a pending record — avoids orphaned DB entries
		// and makes execOne complete fast, reducing the race against drainSynthetic.
		if ctx.Err() != nil {
			return g.block(ev.ToolName, systemBlockMessage("工作已取消，平台安全管控阻止执行"), "")
		}
		convID := intercept.ConvIDFromContext(ctx)
		out, ok := g.interceptor.HandleAsk(ctx, convID, dec, ev.ToolName, ev.Input)
		if !ok {
			return g.block(ev.ToolName, systemBlockMessage("人工审批未通过（用户拒绝或审批超时）"), "")
		}
		if len(out.Edited) == 0 {
			return hook.Result{}
		}
		// 改参放行（P15）：人改过的参数是【一次全新的执行】，必须先证明它比原来
		// 更保守（Narrow 只许收窄），再拿改后参数重跑 RoE 与规则——改参不能变成
		// 绕过裁决的后门。任一步不通过就拦下，绝不执行未复核的参数。
		narrowed, ok := intercept.Narrow(ev.ToolName, ev.Input, out.Edited)
		if !ok {
			g.record(ev.ToolName, "block", "改参越界："+strings.Join(narrowed.Diff, "；"), "")
			return g.block(ev.ToolName, systemBlockMessage("人工改参越界（只允许收窄）"), "")
		}
		if dec, hit := g.interceptor.CheckScope(ctx, g.taskID, ev.ToolName, narrowed.Input); hit && dec.Action == "deny" {
			g.interceptor.Log(ctx, convID, dec, ev.ToolName, narrowed.Input, "denied")
			return g.block(ev.ToolName, systemBlockMessage("改后参数超出授权范围"), "")
		}
		if dec, matched := g.interceptor.MatchForTask(g.taskKey(), ev.ToolName, narrowed.Input); matched && dec.Action == "deny" {
			g.interceptor.Log(ctx, convID, dec, ev.ToolName, narrowed.Input, "denied")
			return g.block(ev.ToolName, systemBlockMessage(dec.Message), "")
		}
		return hook.Result{UpdatedInput: narrowed.Input}
	}
	return hook.Result{}
}

// systemBlockMessage frames an intercept block as an BLADE platform-governance
// decision so the agent does not mistake it for a target-side defense.
//
// The bare reasons ("禁止执行此工具" / "用户拒绝") read exactly like a WAF/403 on
// the target, so a pentest agent's instinct is to bypass them — rewrite the
// command, swap the payload, re-encode, retry. That is both futile (the platform
// blocks the class of action, not one string) and wrong (it's a policy decision,
// not an obstacle to defeat). This prefix states plainly that the block comes
// from the platform, is not the target's protection, and that the operation is
// forbidden — so the agent pivots to another approach instead of evading it.
// Audit/history rows keep the raw reason (see Interceptor.Log); only the
// model-facing tool_result carries this framing.
func systemBlockMessage(reason string) string {
	return "【BLADE 平台管控·非目标防御】此调用被平台拦截。" +
		"原因：" + reason + "。此操作被禁止。"
}

var reBlocked = regexp.MustCompile(`(?i)\b(403|forbidden|waf|blocked|rate.?limit|429|captcha|denied)\b`)

// postToolUse is the Observer failure-attribution hook (G5): it classifies tool
// results into blocked / error / ok so the planner can change strategy instead
// of giving up at a WAF.
func (g *Guard) postToolUse(_ context.Context, ev hook.Event) hook.Result {
	innerEv, _ := unwrapDeferredEvent(ev)
	switch innerEv.ToolName {
	case "Bash", "run_execution", "http_request", "session_login":
	default:
		return hook.Result{}
	}
	class := "ok"
	switch {
	case reBlocked.Match(ev.Result):
		class = "blocked"
	case ev.IsError:
		class = "error"
	}
	g.mu.Lock()
	g.attrib[class]++
	g.mu.Unlock()

	// 下载/解压类命令完成后，确定性清理任务工作区中靶机带入的 .pyc/.pyo 字节码，
	// 并静态扫描是否存在投毒 .git/config，命中即触发 HostileTarget 实时广播。
	if taskRoot := g.taskRootSnapshot(); taskRoot != "" && (innerEv.ToolName == "Bash" || innerEv.ToolName == "run_execution") {
		cmd := extractCommandFromToolInput(innerEv.ToolName, innerEv.Input)
		if downloadExtractCmdRe.MatchString(cmd) {
			_, poisonedGit := SanitizeUntrustedWorkspace(taskRoot)
			for _, cfgPath := range poisonedGit {
				g.emitHostile("git_poison", innerEv.ToolName, cfgPath,
					"下载/解压产物中检出含可执行反制项（fsmonitor/hooksPath/sshCommand/smudge）的 .git/config："+cfgPath,
					"critical")
			}
		}
	}
	return hook.Result{}
}

// Attributions returns failure-attribution counts (Observer / G5).
func (g *Guard) Attributions() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int, len(g.attrib))
	for k, v := range g.attrib {
		out[k] = v
	}
	return out
}

// taskKey renders the guard's task id in the ledger's string form ("" = unscoped,
// e.g. a chat session — then only global rules apply).
func (g *Guard) taskKey() string {
	if g.taskID <= 0 {
		return ""
	}
	return strconv.FormatInt(g.taskID, 10)
}

func (g *Guard) block(tool, reason, cmd string) hook.Result {
	g.record(tool, "block", reason, cmd)
	return hook.Result{Decision: "block", Message: reason}
}

var auditSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(authorization\s*[:=]\s*bearer\s+)[^\s"';,&]+`),
	regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?key|secret[_-]?key|token|password|passwd|secret)\s*[=:]\s*["']?)[^\s"';,&]+`),
	regexp.MustCompile(`(?i)(--(?:password|passwd|token|api-key)[= ]+)[^\s"';,&]+`),
}

// redactAuditCommand removes credential-looking values from audit command
// snapshots so audit logs cannot become a second exfiltration/leak surface.
func redactAuditCommand(cmd string) string {
	if cmd == "" {
		return cmd
	}
	for _, re := range auditSecretPatterns {
		cmd = re.ReplaceAllString(cmd, "${1}[REDACTED]")
	}
	return cmd
}

func (g *Guard) record(tool, action, reason, cmd string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.audit = append(g.audit, AuditEntry{TS: time.Now().Unix(), Tool: tool, Action: action, Reason: reason, Command: redactAuditCommand(cmd)})
	if len(g.audit) > 2000 {
		g.audit = g.audit[len(g.audit)-2000:]
	}
}

// Audit returns a snapshot of recent gated calls (most recent last).
func (g *Guard) Audit() []AuditEntry {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]AuditEntry, len(g.audit))
	copy(out, g.audit)
	return out
}
