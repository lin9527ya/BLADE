export type MetricResource = { used_bytes: number; total_bytes: number; percent: number };
export type MetricLLM = {
  key: string;
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  zero_cache_calls: number;
  p50_ms: number;
  p95_ms: number;
};
export type RuntimeMetrics = {
  now: string;
  uptime_seconds: number;
  llm_in_flight: number;
  system?: {
    supported: boolean;
    scope: string;
    cpu: MetricResource;
    memory: MetricResource;
    data_disk: MetricResource;
    cpu_limit_cores?: number;
  };
  runtime?: { goroutines: number; heap_alloc_bytes: number };
  db?: { open: number; in_use: number; idle: number; wait: number; max_open: number };
  dropped_activity?: { total: number; by_task: Record<string, number> };
  sse?: {
    overflow_events?: number;
    task_subscribers?: number;
    approval_subscribers?: number;
  };
  observer_steers?: {
    stagnation: number;
    breakthrough: number;
    tms_premise_invalidated: number;
    total: number;
  };
  observer_dead_ends?: number;
  observer_midrun_checks?: number;
  peer_technique_broadcasts?: number;
  planner_auto_context_resets?: {
    persistent_drift: number;
    low_yield_reconcile: number;
    total: number;
  };
  blackboard_flush?: {
    commits_total: number;
    slow_commits_total: number;
    max_commit_ms: number;
    avg_commit_ms: number;
  };
  hostile_alerts?: {
    canary: number;
    trap: number;
    taint: number;
    other: number;
    total: number;
  };
  content_artifacts?: {
    rows: number;
    bytes: number;
  };
  http?: {
    total: number;
    slow_total: number;
    by_path: { path: string; count: number; errors_5xx: number; errors_4xx: number; p95_ms: number }[];
  };
  llm?: { window_hours: number; by_profile: MetricLLM[]; cold_start_sessions: Record<string, number> };
};
export type CacheTraceState = { enabled: boolean; environment: boolean; expires_at?: string; limit: number };
export type CacheStructure = {
  id: number;
  at: string;
  session: string;
  model: string;
  role?: string;
  previous: boolean;
  since_previous_ms?: number;
  system_static_same?: boolean;
  system_same: boolean;
  tools_same: boolean;
  miss_cause?: string;
  shared_messages: number;
  messages: number;
  previous_messages: number;
  system: { bytes: number; sha256: string };
  tools: { bytes: number; sha256: string };
  breakpoints: string[];
  frames: { event: string; values: Record<string, number> }[];
  observed_frames: number;
  status: number;
  complete: boolean;
  truncated: boolean;
};
export type UsageDiagnostic = {
  id: number;
  at: string;
  task_id: string;
  worker: string;
  session: string;
  model: string;
  profile: string;
  input: number;
  output: number;
  cache_read: number;
  cache_write: number;
  status: string;
  latency_ms: number;
  first_call: boolean;
};
export type CacheEconomicsProfile = {
  profile_name: string;
  model: string;
  calls: number;
  sessions: number;
  avg_turns_per_session: number;
  input_tokens: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  cache_write_tokens: number;
  output_tokens: number;
  cache_hit_rate: number;
  output_token_ratio: number;
};

export type CacheEconomicsSummary = {
  window_hours: number;
  calls: number;
  sessions: number;
  avg_turns_per_session: number;
  input_tokens: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  cache_write_tokens: number;
  output_tokens: number;
  cache_hit_rate: number;
  output_token_ratio: number;
  by_profile: CacheEconomicsProfile[];
};

export type PrefixGuardAnomaly = {
  at: string;
  kind: "local_cache_break" | "upstream_replica_drift" | string;
  cause: string;
  session: string;
  role?: string;
  model: string;
  bucket_key?: string;
  shared_messages?: number;
  prev_messages?: number;
  cur_messages?: number;
  prev_prompt_tokens?: number;
  prev_hit_tokens?: number;
  prompt_tokens?: number;
  hit_tokens?: number;
  hit_rate?: number;
};

export type PrefixGuardSnapshot = {
  tracked_sessions: number;
  inspected_total: number;
  local_breaks_total: number;
  breaks_by_cause: Record<string, number>;
  replica_drifts_total: number;
  healthy_hits_total: number;
  compactions_total: number;
  recent_anomalies: PrefixGuardAnomaly[];
};

export type PrefixPacerBucketSnapshot = {
  bucket_key: string;
  warmed: boolean;
  warming: boolean;
  in_flight: number;
  max_in_flight: number;
  base_max_in_flight: number;
  stagger_ms: number;
  base_stagger_ms: number;
  throttled: boolean;
  drift_count: number;
  last_drift_at?: string;
  last_active_at: string;
};

export type PrefixPacerSnapshot = {
  enabled: boolean;
  default_max_in_flight: number;
  default_stagger_ms: number;
  warm_flush_delay_ms: number;
  active_buckets: number;
  throttled_buckets: number;
  waits_total: number;
  drift_throttles_total: number;
  buckets: PrefixPacerBucketSnapshot[];
};

export type CacheProbeRound = {
  round: number;
  input_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  output_tokens: number;
  hit_rate: number;
  latency_ms: number;
  error?: string;
};

export type CacheStickinessProbeResult = {
  profile_id?: string;
  profile_name?: string;
  model: string;
  verdict: "sticky_ok" | "no_cache_support" | "upstream_random_lb" | "probe_error" | string;
  summary: string;
  rounds: CacheProbeRound[];
  probed_at: string;
};

export type CacheDiagnostics = {
  state: CacheTraceState;
  calls: UsageDiagnostic[];
  requests: CacheStructure[];
  economics?: CacheEconomicsSummary;
  prefix_guard?: PrefixGuardSnapshot;
  prefix_pacer?: PrefixPacerSnapshot;
  next_before: number;
  window_hours: number;
};

export function diagnosticHitRate(input: number, read: number): string {
  if (!Number.isFinite(input) || !Number.isFinite(read) || input < 0 || read < 0 || read > input) return "数据异常";
  if (!input) return "—";
  return `${((read / input) * 100).toFixed(2)}%`;
}

export function cacheStructureExplanation(row: CacheStructure): string {
  if (!row.previous) return "首个结构样本，尚无可比较记录；不等于模型会话首次调用";
  if (!row.system_same || !row.tools_same) return "系统或工具结构变化，可能影响缓存复用；不是根因确认";
  if (row.miss_cause === "history_rewritten" || row.shared_messages < Math.min(row.messages, row.previous_messages))
    return "历史消息前缀变化（压缩/改写或新增轮次），可能影响复用；不是根因确认";
  if (row.since_previous_ms && row.since_previous_ms > 300000)
    return `上次同会话请求间隔约 ${(row.since_previous_ms / 1000).toFixed(0)}s，超过 5m 时短 TTL 前缀会整段过期；结合网关 TTL 判断`;
  return "未发现系统、工具或已有消息前缀变化；若命中仍低，优先检查网关 TTL/保留策略与滚动断点（原因不能仅凭结构确定）";
}
