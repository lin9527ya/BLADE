package llmrec

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

type intentIDContextKey struct{}
type branchRootIDContextKey struct{}
type budgetHookContextKey struct{}

// WithIntentID attaches the exploration intent node id to an LLM call context.
func WithIntentID(ctx context.Context, intentID int64) context.Context {
	if intentID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, intentIDContextKey{}, intentID)
}

// IntentIDFrom reads the explicit intent id from ctx (0 if unset).
func IntentIDFrom(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	v, _ := ctx.Value(intentIDContextKey{}).(int64)
	return v
}

// WithBranchRootID attaches the root branch id to an LLM call context for
// branch-level cost attribution in llm_usage.
func WithBranchRootID(ctx context.Context, branchRootID int64) context.Context {
	if branchRootID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, branchRootIDContextKey{}, branchRootID)
}

// BranchRootIDFrom reads the branch root id from ctx (0 if unset).
func BranchRootIDFrom(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	v, _ := ctx.Value(branchRootIDContextKey{}).(int64)
	return v
}

// BudgetHook carries optional hard token caps (0 = autonomous unlimited mode)
// and zero-latency cancel callbacks triggered at the LLM call boundary.
type BudgetHook struct {
	TaskTokenCap   int64 // 0 = unlimited (default full-autonomous mode)
	IntentTokenCap int64 // 0 = unlimited
	BranchTokenCap int64 // 0 = unlimited
	CancelTask     func(reason string)
	CancelWorker   func(reason string)
}

// WithBudgetHook attaches per-call optional budget enforcement hooks to ctx.
func WithBudgetHook(ctx context.Context, h BudgetHook) context.Context {
	return context.WithValue(ctx, budgetHookContextKey{}, h)
}

func budgetHookFrom(ctx context.Context) (BudgetHook, bool) {
	if ctx == nil {
		return BudgetHook{}, false
	}
	h, ok := ctx.Value(budgetHookContextKey{}).(BudgetHook)
	return h, ok
}

// BudgetGuard tracks live single-source-of-truth token consumption in memory
// (synchronized with llm_usage writes) and enforces optional hard caps with
// zero delay at the model call boundary. When caps are 0 (default autonomous
// mode), it meters accurately without interrupting workers.
type BudgetGuard struct {
	taskCounters   sync.Map // taskID(string) -> *atomic.Int64
	branchCounters sync.Map // "taskID|branchRootID" -> *atomic.Int64
	intentCounters sync.Map // "taskID|intentID" -> *atomic.Int64
}

var defaultBudgetGuard = &BudgetGuard{}

// GlobalBudgetGuard returns the process-wide single-source-of-truth guard.
func GlobalBudgetGuard() *BudgetGuard { return defaultBudgetGuard }

func addCounter(m *sync.Map, key string, delta int64) int64 {
	v, _ := m.LoadOrStore(key, &atomic.Int64{})
	return v.(*atomic.Int64).Add(delta)
}

// SeedTaskTotal initializes the in-memory counter for a task (e.g. after server restart).
func (g *BudgetGuard) SeedTaskTotal(taskID string, tokens int64) {
	if g == nil || taskID == "" || tokens <= 0 {
		return
	}
	v, _ := g.taskCounters.LoadOrStore(taskID, &atomic.Int64{})
	v.(*atomic.Int64).Store(tokens)
}

// ForgetTask clears in-memory counters for a deleted/stopped task.
func (g *BudgetGuard) ForgetTask(taskID string) {
	if g == nil || taskID == "" {
		return
	}
	g.taskCounters.Delete(taskID)
	prefix := taskID + "|"
	g.branchCounters.Range(func(k, _ any) bool {
		if ks, ok := k.(string); ok && strings.HasPrefix(ks, prefix) {
			g.branchCounters.Delete(k)
		}
		return true
	})
	g.intentCounters.Range(func(k, _ any) bool {
		if ks, ok := k.(string); ok && strings.HasPrefix(ks, prefix) {
			g.intentCounters.Delete(k)
		}
		return true
	})
}

// Record updates live counters and enforces any positive hard caps attached to ctx.
func (g *BudgetGuard) Record(ctx context.Context, taskID string, intentID, branchRootID, deltaTokens int64) {
	if g == nil || deltaTokens <= 0 {
		return
	}
	var taskUsed, branchUsed, intentUsed int64
	if taskID != "" {
		taskUsed = addCounter(&g.taskCounters, taskID, deltaTokens)
	}
	if taskID != "" && branchRootID > 0 {
		branchUsed = addCounter(&g.branchCounters, taskID+"|"+strconv.FormatInt(branchRootID, 10), deltaTokens)
	}
	if taskID != "" && intentID > 0 {
		intentUsed = addCounter(&g.intentCounters, taskID+"|"+strconv.FormatInt(intentID, 10), deltaTokens)
	}
	hook, ok := budgetHookFrom(ctx)
	if !ok {
		return
	}
	switch {
	case hook.TaskTokenCap > 0 && taskUsed >= hook.TaskTokenCap && hook.CancelTask != nil:
		hook.CancelTask("任务已触达配置的 Token 硬上限")
	case hook.BranchTokenCap > 0 && branchUsed >= hook.BranchTokenCap && hook.CancelWorker != nil:
		hook.CancelWorker("分支已触达配置的 Token 硬上限")
	case hook.IntentTokenCap > 0 && intentUsed >= hook.IntentTokenCap && hook.CancelWorker != nil:
		hook.CancelWorker("意图已触达配置的 Token 硬上限")
	}
}

func parseIntentFromSession(session string) int64 {
	idx := strings.Index(session, "-worker-i")
	if idx < 0 {
		return 0
	}
	rest := session[idx+len("-worker-i"):]
	// Handle optional trailing generation suffix like "-g2".
	if dash := strings.IndexByte(rest, '-'); dash >= 0 {
		rest = rest[:dash]
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}
