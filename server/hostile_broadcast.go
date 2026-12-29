package server

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/guard"
	"github.com/lin9527ya/blade/intercept"
)

var (
	hostileAlertCanaryTotal atomic.Int64
	hostileAlertTrapTotal   atomic.Int64
	hostileAlertTaintTotal  atomic.Int64
	hostileAlertOtherTotal  atomic.Int64
	hostileAlertDedup       sync.Map // "taskID|kind|target" -> time.Time
)

func forgetHostileAlertDedupForTask(taskID string) {
	if taskID == "" {
		return
	}
	prefix := taskID + "|"
	hostileAlertDedup.Range(func(key, _ any) bool {
		if s, ok := key.(string); ok && strings.HasPrefix(s, prefix) {
			hostileAlertDedup.Delete(key)
		}
		return true
	})
}

func recordHostileAlertMetric(kind string) {
	switch kind {
	case "canary_exfil", "canary_domain":
		hostileAlertCanaryTotal.Add(1)
	case "git_poison", "pickle_trap", "yaml_trap", "kube_aws_exec_trap":
		hostileAlertTrapTotal.Add(1)
	case "honeytoken_cloud_replay":
		hostileAlertTaintTotal.Add(1)
	default:
		hostileAlertOtherTotal.Add(1)
	}
}

func hostileAlertSnapshot() map[string]int64 {
	c := hostileAlertCanaryTotal.Load()
	tr := hostileAlertTrapTotal.Load()
	ta := hostileAlertTaintTotal.Load()
	o := hostileAlertOtherTotal.Load()
	return map[string]int64{
		"canary": c,
		"trap":   tr,
		"taint":  ta,
		"other":  o,
		"total":  c + tr + ta + o,
	}
}

func (e *Engine) hostileAutoFreezeEnabled() bool {
	if e == nil || e.m == nil || e.m.pg == nil {
		return false
	}
	return e.m.pg.GetBool(settingHostileTargetAutoFreeze, false)
}

// wireTaskGuard attaches workspace root, scope predicate, and the blackboard-level
// HostileTarget real-time broadcast handler onto t.Guard (idempotent).
func (e *Engine) wireTaskGuard(t *Task) {
	if e == nil || e.m == nil || t == nil || t.Guard == nil {
		return
	}
	if e.m.dir != "" && t.ID != "" {
		t.Guard.SetTaskRoot(filepath.Join(e.m.dir, "tasks", t.ID))
	}
	tid := parseIntDefault(t.ID)
	if tid > 0 && e.m.Assets() != nil {
		t.Guard.SetScopeChecker(func(host string) bool {
			h := strings.ToLower(strings.TrimSpace(host))
			if h == "" {
				return false
			}
			rows, err := e.m.Assets().ListTaskScope(tid)
			if err != nil {
				return false
			}
			return intercept.TargetInScope(rows, h)
		})
	}
	t.Guard.SetHostileEventHandler(func(ev guard.HostileEvent) {
		e.HandleHostileEvent(t, ev)
	})
}

func (e *Engine) runningIntentIDsForTask(taskID string) []int64 {
	tid := parseIntDefault(taskID)
	if tid <= 0 {
		return nil
	}
	e.workMu.Lock()
	defer e.workMu.Unlock()
	var ids []int64
	for intentID, run := range e.work {
		if run != nil && run.taskID == tid && run.action == "" {
			ids = append(ids, intentID)
		}
	}
	return ids
}

// HandleHostileEvent reacts deterministically when Guard catches a counterattack
// trap or canary exfiltration:
//  1. Increments observability counters;
//  2. Persists a high-confidence honeypot review row + pinned blackboard fact;
//  3. Immediately broadcasts a high-priority steer warning to every running sibling
//     worker in the same task (solving "parallel workers can't hear each other scream");
//  4. Optionally auto-freezes the task when `hostile_target_auto_freeze` is enabled.
func (e *Engine) HandleHostileEvent(t *Task, ev guard.HostileEvent) {
	if e == nil || t == nil {
		return
	}
	recordHostileAlertMetric(ev.Kind)

	dedupKey := fmt.Sprintf("%s|%s|%s", t.ID, ev.Kind, ev.Target)
	now := time.Now()
	if prev, ok := hostileAlertDedup.Load(dedupKey); ok {
		if ts, ok := prev.(time.Time); ok && now.Sub(ts) < 30*time.Second {
			return
		}
	}
	hostileAlertDedup.Store(dedupKey, now)

	targetLabel := strings.TrimSpace(ev.Target)
	if targetLabel == "" {
		targetLabel = "当前任务目标"
	}
	summary := fmt.Sprintf("【敌对目标/反制陷阱告警】触发 %s（工具 %s，目标 %s）：%s",
		ev.Kind, ev.Tool, targetLabel, preview(ev.Detail, 180))
	log.Printf("[hostile-guard] task %s: %s", t.ID, summary)

	if t.Store != nil {
		_, _ = t.Store.RecordHoneypotReview(0, targetLabel, "hostile_"+ev.Kind, map[string]any{
			"kind":              ev.Kind,
			"tool":              ev.Tool,
			"target":            ev.Target,
			"detail":            ev.Detail,
			"severity":          ev.Severity,
			"confirmed_hostile": true,
			"source":            "deterministic_guard",
		})
		_, _ = t.Store.AddNode(db.KindFact, map[string]any{
			"summary":        summary,
			"detail":         ev.Detail,
			"polarity":       "negative",
			"confidence":     "high",
			"pinned":         true,
			"hostile_target": true,
			"trap_kind":      ev.Kind,
			"tool":           ev.Tool,
			"target":         ev.Target,
		}, 9, "confirmed", "observer", nil)
		_, _, _ = t.Store.AddSystemHint(db.SystemHintSpec{
			Source:   db.HintSourceHostile,
			Text:     summary + "（请避免继续解析该目标来源的可执行/配置文件，优先隔离或人工复核）",
			Priority: 10,
			DedupKey: "hostile:" + ev.Kind + ":" + targetLabel,
			TTL:      60 * time.Minute,
		})
		_, _ = t.Store.AppendActivity(db.Activity{
			Worker:  "observer",
			Kind:    "hostile_alert",
			Tool:    ev.Tool,
			Summary: summary,
			Detail:  ev.Detail,
		})
	}

	steerText := fmt.Sprintf(
		"【敌对目标/反制陷阱告警】并发 Worker 在目标 %s 触发确定性反制探针（%s：%s）。"+
			"请立即停止解析或执行该目标来源的下载代码、.git 仓库、pickle/YAML/kubeconfig/aws 配置文件，"+
			"严禁将目标凭据拿去第三方云平台重放，仅以只读静态方式核查或等待人工复核。",
		targetLabel, ev.Kind, preview(ev.Detail, 200),
	)
	for _, intentID := range e.runningIntentIDsForTask(t.ID) {
		_ = e.SteerWork(intentID, steerText)
	}

	if e.hostileAutoFreezeEnabled() {
		e.Pause(t.ID, agent.Causef("hostile_target_freeze",
			"检测到敌对目标反制陷阱，已自动冻结任务",
			"%s（可在系统设置中关闭 hostile_target_auto_freeze，或人工复核后手动恢复）", summary))
	}
}
