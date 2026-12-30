package server

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// readyz is intentionally unauthenticated (like /api/health): load balancers and
// systemd probes cannot log in. It reveals only readiness, not configuration.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	checks := map[string]any{"ok": true}
	status := http.StatusOK
	if s.m == nil || s.m.PG() == nil {
		checks["ok"] = false
		checks["database"] = "unavailable"
		status = http.StatusServiceUnavailable
	} else if err := s.m.PG().Ping(); err != nil {
		checks["ok"] = false
		checks["database"] = err.Error()
		status = http.StatusServiceUnavailable
	} else {
		checks["database"] = "ok"
	}
	writeJSON(w, status, checks)
}

func promLabel(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

// metricsPrometheus exposes the same operational facts as /api/metrics in a
// scrape-friendly text format. It is auth-protected (use an API token for
// Prometheus) because task names/counts are operationally sensitive.
func (s *Server) metricsPrometheus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP blade_build_info Build and runtime identity.\n")
	fmt.Fprintf(&b, "# TYPE blade_build_info gauge\n")
	fmt.Fprintf(&b, "blade_build_info{version=%q,go=%q} 1\n", promLabel(BuildVersion), promLabel(runtime.Version()))
	fmt.Fprintf(&b, "# HELP blade_uptime_seconds Process uptime.\n# TYPE blade_uptime_seconds gauge\n")
	fmt.Fprintf(&b, "blade_uptime_seconds %.0f\n", time.Since(processStarted).Seconds())

	pg := s.m.PG()
	if pg == nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}

	taskCounts := map[string]int{}
	for _, task := range s.m.List() {
		taskCounts[s.resolvedTaskStatus(task)]++
	}
	fmt.Fprintf(&b, "# HELP blade_tasks Task count by effective status.\n# TYPE blade_tasks gauge\n")
	for status, count := range taskCounts {
		fmt.Fprintf(&b, "blade_tasks{status=%q} %d\n", promLabel(status), count)
	}

	if pending, err := pg.CountPendingIntercepts(); err == nil {
		fmt.Fprintf(&b, "# HELP blade_approvals_pending Unresolved approval requests.\n# TYPE blade_approvals_pending gauge\n")
		fmt.Fprintf(&b, "blade_approvals_pending %d\n", pending)
	}
	if stats, err := pg.NotificationStatsSnapshot(r.Context()); err == nil {
		fmt.Fprintf(&b, "# HELP blade_notification_deliveries Notification deliveries by state.\n# TYPE blade_notification_deliveries gauge\n")
		fmt.Fprintf(&b, "blade_notification_deliveries{state=\"pending\"} %d\n", stats.Pending)
		fmt.Fprintf(&b, "blade_notification_deliveries{state=\"failed\"} %d\n", stats.Failed)
		fmt.Fprintf(&b, "# HELP blade_notification_backlog_age_ms Age of the oldest pending delivery.\n# TYPE blade_notification_backlog_age_ms gauge\n")
		fmt.Fprintf(&b, "blade_notification_backlog_age_ms %d\n", stats.BacklogAgeMS)
	}
	if tr := s.m.Traffic(); tr != nil {
		if n, err := tr.Count(); err == nil {
			fmt.Fprintf(&b, "# HELP blade_traffic_exchanges Recorded HTTP exchanges.\n# TYPE blade_traffic_exchanges gauge\n")
			fmt.Fprintf(&b, "blade_traffic_exchanges %d\n", n)
		}
	}

	snap := httpStats.snapshot()
	fmt.Fprintf(&b, "# HELP blade_http_requests_total Process-level HTTP request count by path bucket.\n# TYPE blade_http_requests_total counter\n")
	if rows, ok := snap["by_path"].([]map[string]any); ok {
		for _, row := range rows {
			path, _ := row["path"].(string)
			count, _ := row["count"].(int64)
			fmt.Fprintf(&b, "blade_http_requests_total{path=%q} %d\n", promLabel(path), count)
		}
	}
	fmt.Fprintf(&b, "# HELP blade_http_slow_requests_total Requests slower than the configured threshold.\n# TYPE blade_http_slow_requests_total counter\n")
	if slow, ok := snap["slow_total"].(int64); ok {
		fmt.Fprintf(&b, "blade_http_slow_requests_total %d\n", slow)
	}
	fmt.Fprintf(&b, "# HELP blade_observer_steers_total Automatic worker steers emitted by the deterministic observer and TMS cascade.\n# TYPE blade_observer_steers_total counter\n")
	fmt.Fprintf(&b, "blade_observer_steers_total{reason=\"stagnation\"} %d\n", observerSteerStagnationTotal.Load())
	fmt.Fprintf(&b, "blade_observer_steers_total{reason=\"breakthrough\"} %d\n", observerSteerBreakthroughTotal.Load())
	fmt.Fprintf(&b, "blade_observer_steers_total{reason=\"tms_premise_invalidated\"} %d\n", tmsCascadeSteersTotal.Load())
	fmt.Fprintf(&b, "# HELP blade_observer_dead_ends_total Explicit precondition-scoped Dead-End facts recorded by the stagnation observer.\n# TYPE blade_observer_dead_ends_total counter\n")
	fmt.Fprintf(&b, "blade_observer_dead_ends_total %d\n", observerDeadEndsTotal.Load())
	fmt.Fprintf(&b, "# HELP blade_observer_stagnation_hard_safety_total Extreme mechanical dead-loop worker cancellations triggered by the hard safety valve.\n# TYPE blade_observer_stagnation_hard_safety_total counter\n")
	fmt.Fprintf(&b, "blade_observer_stagnation_hard_safety_total %d\n", observerStagnationHardSafetyTotal.Load())
	fmt.Fprintf(&b, "# HELP blade_observer_midrun_checks_total Low-noise Planner check-in advisories emitted for long-running zero-yield workers.\n# TYPE blade_observer_midrun_checks_total counter\n")
	fmt.Fprintf(&b, "blade_observer_midrun_checks_total %d\n", observerMidRunChecksTotal.Load())
	fmt.Fprintf(&b, "# HELP blade_peer_technique_broadcasts_total Real-time non-blocking peer technique/session/intel broadcasts delivered to running sibling workers.\n# TYPE blade_peer_technique_broadcasts_total counter\n")
	fmt.Fprintf(&b, "blade_peer_technique_broadcasts_total %d\n", peerTechniqueBroadcastTotal.Load())
	driftResets, lowYieldResets := agent.PlannerAutoContextResetsSnapshot()
	fmt.Fprintf(&b, "# HELP blade_planner_auto_context_resets_total Automatic cognitive un-anchoring context resets triggered for Planner without interrupting workers.\n# TYPE blade_planner_auto_context_resets_total counter\n")
	fmt.Fprintf(&b, "blade_planner_auto_context_resets_total{reason=\"persistent_drift\"} %d\n", driftResets)
	fmt.Fprintf(&b, "blade_planner_auto_context_resets_total{reason=\"low_yield_reconcile\"} %d\n", lowYieldResets)
	fmt.Fprintf(&b, "# HELP blade_system_hints_emitted_total Typed deduplicated system hints emitted onto the blackboard.\n# TYPE blade_system_hints_emitted_total counter\n")
	fmt.Fprintf(&b, "blade_system_hints_emitted_total %d\n", systemHintsEmittedTotal.Load())
	fmt.Fprintf(&b, "# HELP blade_knowledge_source_leads_total Structured pointer leads indexed by 0-Token deterministic knowledge sources.\n# TYPE blade_knowledge_source_leads_total counter\n")
	fmt.Fprintf(&b, "blade_knowledge_source_leads_total %d\n", knowledgeSourceLeadsTotal.Load())
	fmt.Fprintf(&b, "# HELP blade_projection_budget_trims_total Blackboard projection views trimmed to stay within the global character budget.\n# TYPE blade_projection_budget_trims_total counter\n")
	fmt.Fprintf(&b, "blade_projection_budget_trims_total %d\n", agent.ProjectionBudgetTrimsTotal())
	bbFlush := db.BlackboardFlushMetrics()
	fmt.Fprintf(&b, "# HELP blade_blackboard_flush_commits_total Instrumented blackboard write commits triggering deferred outbox flush.\n# TYPE blade_blackboard_flush_commits_total counter\n")
	fmt.Fprintf(&b, "blade_blackboard_flush_commits_total %d\n", bbFlush.CommitsTotal)
	fmt.Fprintf(&b, "# HELP blade_blackboard_flush_slow_total Blackboard write commits exceeding 50ms (deferred flush / lock wait).\n# TYPE blade_blackboard_flush_slow_total counter\n")
	fmt.Fprintf(&b, "blade_blackboard_flush_slow_total %d\n", bbFlush.SlowCommitsTotal)
	fmt.Fprintf(&b, "# HELP blade_blackboard_flush_max_ms Maximum observed blackboard write commit/flush duration in milliseconds.\n# TYPE blade_blackboard_flush_max_ms gauge\n")
	fmt.Fprintf(&b, "blade_blackboard_flush_max_ms %d\n", bbFlush.MaxCommitMS)
	fmt.Fprintf(&b, "# HELP blade_blackboard_flush_avg_ms Average observed blackboard write commit/flush duration in milliseconds.\n# TYPE blade_blackboard_flush_avg_ms gauge\n")
	fmt.Fprintf(&b, "blade_blackboard_flush_avg_ms %d\n", bbFlush.AvgCommitMS)
	fmt.Fprintf(&b, "# HELP blade_hostile_target_alerts_total Deterministic anti-counterattack trap and canary alerts.\n# TYPE blade_hostile_target_alerts_total counter\n")
	fmt.Fprintf(&b, "blade_hostile_target_alerts_total{kind=\"canary\"} %d\n", hostileAlertCanaryTotal.Load())
	fmt.Fprintf(&b, "blade_hostile_target_alerts_total{kind=\"trap\"} %d\n", hostileAlertTrapTotal.Load())
	fmt.Fprintf(&b, "blade_hostile_target_alerts_total{kind=\"taint\"} %d\n", hostileAlertTaintTotal.Load())
	fmt.Fprintf(&b, "blade_hostile_target_alerts_total{kind=\"other\"} %d\n", hostileAlertOtherTotal.Load())
	pgSnap := agent.DefaultPrefixGuard().Snapshot()
	fmt.Fprintf(&b, "# HELP blade_llm_cache_breaks_total Local prompt-prefix continuity breaks detected by PrefixGuard.\n# TYPE blade_llm_cache_breaks_total counter\n")
	for _, cause := range []string{"tools_changed", "system_static_changed", "history_rewritten"} {
		fmt.Fprintf(&b, "blade_llm_cache_breaks_total{cause=%q} %d\n", cause, pgSnap.BreaksByCause[cause])
	}
	fmt.Fprintf(&b, "# HELP blade_llm_cache_replica_drift_total Upstream KV cache replica drift events detected by PrefixGuard.\n# TYPE blade_llm_cache_replica_drift_total counter\n")
	fmt.Fprintf(&b, "blade_llm_cache_replica_drift_total %d\n", pgSnap.ReplicaDriftsTotal)
	ppSnap := agent.DefaultPrefixPacer().Snapshot()
	fmt.Fprintf(&b, "# HELP blade_prefix_pacer_waits_total Requests paused by PrefixPacer for cold warming, concurrency bound, or stagger.\n# TYPE blade_prefix_pacer_waits_total counter\n")
	fmt.Fprintf(&b, "blade_prefix_pacer_waits_total %d\n", ppSnap.WaitsTotal)
	fmt.Fprintf(&b, "# HELP blade_prefix_pacer_drift_throttles_total AIMD backoff reductions triggered by replica drift.\n# TYPE blade_prefix_pacer_drift_throttles_total counter\n")
	fmt.Fprintf(&b, "blade_prefix_pacer_drift_throttles_total %d\n", ppSnap.DriftThrottlesTotal)
	fmt.Fprintf(&b, "# HELP blade_prefix_pacer_throttled_buckets Currently drift-throttled prefix buckets.\n# TYPE blade_prefix_pacer_throttled_buckets gauge\n")
	fmt.Fprintf(&b, "blade_prefix_pacer_throttled_buckets %d\n", ppSnap.ThrottledBuckets)
	fmt.Fprintf(&b, "# HELP blade_sse_subscribers Active SSE subscribers by stream.\n# TYPE blade_sse_subscribers gauge\n")
	fmt.Fprintf(&b, "blade_sse_subscribers{stream=\"task\"} %d\n", s.taskLive.SubscriberCount())
	fmt.Fprintf(&b, "blade_sse_subscribers{stream=\"approvals\"} %d\n", s.approvalLive.SubscriberCount())
	var caRows, caBytes int64
	if err := pg.QueryRowContext(r.Context(), `SELECT COUNT(*), COALESCE(SUM(bytes),0)::bigint FROM content_artifacts`).Scan(&caRows, &caBytes); err == nil {
		fmt.Fprintf(&b, "# HELP blade_content_artifacts_rows Indexed content-addressed tool output artifacts.\n# TYPE blade_content_artifacts_rows gauge\n")
		fmt.Fprintf(&b, "blade_content_artifacts_rows %d\n", caRows)
		fmt.Fprintf(&b, "# HELP blade_content_artifacts_bytes Total bytes indexed in content_artifacts.\n# TYPE blade_content_artifacts_bytes gauge\n")
		fmt.Fprintf(&b, "blade_content_artifacts_bytes %d\n", caBytes)
	}
	_, _ = w.Write([]byte(b.String()))
}
