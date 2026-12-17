package agent

import (
	"context"
	"fmt"
	"time"
)

// TaskClock carries a task's absolute deadline into a worker/planner run so the run
// can clamp its own wall-clock budget to the task's remaining time and pick the
// right wrap-up words (per-run vs task-timeout). Attached to the run ctx by the
// engine. Zero value = no task-level timeout (behaves exactly as before).
type TaskClock struct {
	DeadlineUnix int64 // absolute deadline (unix seconds); 0 = no task timeout
	// EndgameUnix 是"收官期"的起点（unix 秒；0 = 没有收官期）。阈值由引擎按任务总时长
	// 算好再传进来：它属于调度策略，不该散落在提示词渲染代码里，也不该让每次渲染再读库。
	EndgameUnix int64
	Final       bool // coordinator-driven FINAL planner round (task ending now)
}

// Remaining 返回距任务截止还有多久；无截止时 ok=false（不把"没有期限"伪装成 0）。
func (tc TaskClock) Remaining(now time.Time) (time.Duration, bool) {
	if tc.DeadlineUnix <= 0 {
		return 0, false
	}
	return time.Unix(tc.DeadlineUnix, 0).Sub(now), true
}

// Endgame 报告是否已进入收官期（没有收官期时恒 false）。
func (tc TaskClock) Endgame(now time.Time) bool {
	return tc.EndgameUnix > 0 && !now.Before(time.Unix(tc.EndgameUnix, 0))
}

type taskClockKey struct{}

// WithTaskClock attaches a TaskClock to ctx for the run.
func WithTaskClock(ctx context.Context, tc TaskClock) context.Context {
	return context.WithValue(ctx, taskClockKey{}, tc)
}

// taskClockFrom reads the TaskClock (zero value if none attached).
func taskClockFrom(ctx context.Context) TaskClock {
	if v, ok := ctx.Value(taskClockKey{}).(TaskClock); ok {
		return v
	}
	return TaskClock{}
}

// clampMaxDuration folds a task deadline into a run's own wall-clock budget.
//   - ownBudget = the agent's own run_seconds (0 = unlimited).
//   - Returns eff = the MaxDuration to use (floored at 1s so we never pass ≤0, which
//     harness reads as "unlimited"), and clamped = whether the TASK deadline is the
//     binding constraint (remaining ≤ ownBudget, or ownBudget unlimited). When there
//     is no deadline, returns (ownBudget, false) unchanged.
func clampMaxDuration(deadlineUnix int64, ownBudget time.Duration) (eff time.Duration, clamped bool) {
	if deadlineUnix <= 0 {
		return ownBudget, false
	}
	remaining := time.Until(time.Unix(deadlineUnix, 0))
	if remaining < time.Second {
		remaining = time.Second // max(1, …): never pass ≤0 (harness treats 0 as unlimited)
	}
	// clamped when the task deadline binds this run's time: remaining ≤ own budget,
	// or the agent has no own time budget (then remaining always binds).
	clamped = ownBudget <= 0 || remaining <= ownBudget
	eff = remaining
	if ownBudget > 0 && ownBudget < remaining {
		eff = ownBudget
	}
	return eff, clamped
}

// deadlineSweepWindow 是临期扫尾指令的触发窗口：任务剩余 ≤5 分钟且非终局轮时，
// 让 planner 把最后一点时间花在“URL/参数已知却还没测”的低悬果实上，而不是新开长链。
const deadlineSweepWindow = 5 * time.Minute

// deadlineSweepBlock 返回临期扫尾的代码持有提示；不在窗口内（或已是 Final 轮）
// 返回空串，保持旧 planner 输入不变。
func deadlineSweepBlock(tc TaskClock, now time.Time) string {
	if tc.Final {
		return ""
	}
	rem, ok := tc.Remaining(now)
	if !ok || rem <= 0 || rem > deadlineSweepWindow {
		return ""
	}
	return fmt.Sprintf("【临期扫尾（任务剩余约 %d 秒）】：时间即将耗尽——本轮只做三件事：① 对照任务目标列举的漏洞类别与已有 findings，找出【还没覆盖的类别或已知页面】；② 用 add_intent 派 1–3 条快验意图（summary 写明「只验证 X，看到 Y 即成」，锚定已知 URL/参数，短平快，不派长链）；③ 不开任何新方向、不接续旧链。优先拾起「URL/参数已知却还没测」的低悬果实——它们正是临期最容易漏掉的部分。", int(rem.Seconds()))
}
