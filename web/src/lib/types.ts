// BLADE domain model — types used across the UI.
// Derived from the functional spec (section 7: 关键数据形状).

// 任务备注长度上限（与后端 db.MaxTaskRemarkRunes 一致）。
export const MAX_TASK_REMARK_RUNES = 2000;

export type TaskStatus = "created" | "queued" | "running" | "paused" | "done" | "failed" | "timeout" | "policy_blocked"; // policy_blocked 为历史终态，仅保留兼容旧任务
export type EngineMode = "exploring" | "paused" | "stalled" | "idle";

export interface Task {
  id: string;
  name?: string; // 可选任务名称;空/缺省=未命名,展示时回退到描述
  category_id?: number;
  category_name?: string;
  pinned?: boolean;
  pinned_at?: string | null;
  description: string;
  goal: string;
  status: TaskStatus;
  created_at: string;
  created_unix?: number; // created_at as unix seconds (run-duration calc)
  // 实际运行时长（秒，已结算）：暂停与排队时间不计入。
  active_run_seconds?: number;
  // 当前运行段的起点（unix 秒）；0/缺省 = 当前没在计时。
  run_segment_started_unix?: number;
  // 每任务并发覆盖（0 = 跟随全局 workers）；只在任务首次启动时固化。
  worker_count?: number;
  // 任务级超时 / planner 心跳（秒）；0=不限时/后端默认
  timeout_seconds?: number;
  plan_heartbeat_seconds?: number;
  // 任务备注（≤2000 字）。
  remark?: string;
  completed_at?: string; // RFC3339 finish time (done/failed); "" if unfinished
  completed_unix?: number; // completed_at as unix seconds (0/undef if unfinished)
  last_activity_unix?: number; // unix seconds of the last activity (0/undef if none)
  paused?: boolean;
  pause_reason?: string;
  queued?: boolean;
  active?: boolean;
  in_flight?: number;
  findings?: { critical: number; high: number; medium: number; low: number }; // 已登记漏洞数(按严重度分档)
  last_activity?: string;
  stalled?: boolean;
  goals_total?: number;
  goals_met?: number;
  engine_mode?: EngineMode;
  tokens?: TokenTotal; // whole-task token consumption
  llm_profile_id?: number; // LLM profile used; absent = default profile
  llm_profile_ids?: number[]; // ordered task-level failover chain
  active_llm_profile_id?: number; // profile used by the next LLM call
  llm_failover_state?: "default" | "ready" | "chain_exhausted" | string;
  llm_failover_reason?: string;
  source_task_ids?: string[]; // directly related tasks inherited as read-only context
  archive_blocked_by_task_id?: string; // live direct dependent that must be archived first
  company_ids?: number[]; // associated company scopes; current company assets join the task at creation
  coverage_enabled?: boolean; // 资产覆盖度功能开关(创建时定,默认开)；false=不计算/不展示覆盖度
  asset_scope_policy?: "exact" | "target"; // 资产范围策略：target=目标所属全资产(同根/同公司跨根/本任务发现)；exact=仅明确登记
  loot_exec_enabled?: boolean; // 任务级后渗透执行 opt-in；默认关
  credential_attempt_budget?: number; // 任务级凭据尝试预算/30分钟：-1=继承全局，0=不限
  app_mode?: "standard" | "mobile";
  task_mode?: "coverage" | "reachability";
  app_platform?: string;
  app_package_name?: string;
  mobile_sample_results?: AppUploadItem[];
  mobile_bind_warning?: string;
  app_sample_paths?: string[];
  app_manifest_json?: MobilePackageMetadata;
  mobile_device_id?: string;
  mobile_proxy_mode?: string;
}

export interface TaskRelationRef {
  id: number;
  name?: string;
  description?: string;
  status: string;
  direction: "source" | "dependent" | string;
}

export interface TaskCompareRow {
  task: Task;
  assets_total: number;
  findings_total: number;
}

export interface TaskCategory {
  id: number;
  name: string;
  task_count: number;
  /** 场景预设：建任务未显式指定时按分类带出。 */
  seed_first_intent: boolean;
  default_coverage_enabled: boolean;
  default_task_mode?: "coverage" | "reachability";
  created_at: string;
  updated_at: string;
}

export interface TaskTemplate {
  id: number;
  name: string;
  description: string;
  goal: string;
  category_id?: number | null; // 预设分类；null/缺省=无
  intercept_rules?: AssetInterceptRuleInput[]; // 预设的任务级拦截/允许规则
  created_at: string;
  updated_at: string;
}

export interface DeleteTaskOptions {
  delete_assets: boolean;
  delete_traffic: boolean;
  delete_files: boolean;
  delete_findings: boolean;
  delete_llm_records: boolean;
  delete_audit_logs: boolean;
}

export interface DeleteTaskResult {
  deleted: string;
  assets_deleted: number;
  assets_detached: number;
  traffic_deleted: number;
  files_deleted: boolean;
  findings_deleted: number;
  llm_records_deleted: number;
  audit_logs_deleted?: number;
  cleanup_warning?: string;
}

export type TaskArchiveState =
  | "archive_queued"
  | "archiving"
  | "archive_failed"
  | "ready"
  | "restore_queued"
  | "restoring"
  | "restore_failed"
  | "delete_queued"
  | "deleting"
  | "delete_failed";

export interface TaskArchiveTokenStats {
  calls?: number;
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
}

export interface TaskArchive {
  id: number;
  task_id: number;
  state: TaskArchiveState;
  phase: string;
  progress: number;
  error?: string;
  warnings?: string[];
  format_version: number;
  sha256?: string;
  original_size: number;
  compressed_size: number;
  task_name: string;
  task_description: string;
  task_goal: string;
  original_status: TaskStatus;
  category_id?: number;
  category_name?: string;
  source_task_ids: number[];
  remaining_timeout_seconds: number;
  data_counts: Record<string, number>;
  aggregate_stats: {
    tokens?: TaskArchiveTokenStats;
    skills?: Record<string, number>;
    tools?: Record<string, number>;
    findings?: Record<string, number>;
  };
  archived_at?: string;
  requested_at: string;
  created_at: string;
  updated_at: string;
}

export interface TaskArchivePage {
  items: TaskArchive[];
  total: number;
  page: number;
  size: number;
}

export interface ArchiveBatchItem {
  id: string;
  archive_id?: number;
  ok: boolean;
  queued: boolean;
  error?: string;
}

// ---- Asset graph (global, shared across tasks) ----
export type AssetType =
  | "company"
  | "domain"
  | "ip"
  | "port"
  | "service"
  | "site"
  | "endpoint"
  | "parameter"
  | "tech"
  | "credential"
  | "data";

export type NodeState = "observed" | "confirmed" | "tombstoned";

export interface AssetNode {
  id: string;
  type: AssetType;
  name: string;
  key: string; // nkey
  value?: string;
  company_id?: string; // 归属公司资产 id；空=未归属
  state: NodeState;
  confidence: number; // 0..1
  attrs?: Record<string, unknown>;
  first_seen: string;
  last_seen: string;
}

export type AssetRel =
  | "owns"
  | "resolves"
  | "exposes"
  | "runs"
  | "serves"
  | "has_endpoint"
  | "has_param"
  | "fingerprinted"
  | "authenticates_as"
  | "reachable"
  | "has_subdomain";

export interface Edge {
  src: string;
  dst: string;
  rel: AssetRel | ExploreRel;
}

// GET /api/exploration/invariants —— 图完整性体检报告（只读，见 db/graph_audit.go）。
// issues 每类最多 50 条；counts 是如实总数，truncated 标出被截断的码。
export interface GraphAuditIssue {
  code: string;
  severity: "error" | "warn";
  node_ids?: number[];
  from?: number;
  rel?: string;
  to?: number;
  detail?: string;
}

export interface BlackboardHealthSummary {
  intents_total: number;
  intents_terminal: number;
  intents_with_yield: number;
  intent_yield_rate: number;
  dedup_merged_total?: number;
  dead_ends_total: number;
  ks_leads_total: number;
  ks_leads_adopted: number;
  ks_lead_adoption_rate: number;
  active_human_hints: number;
  active_system_hints: number;
  contradictions_active: number;
  hypotheses_open: number;
  content_artifacts_total: number;
  projection_trims_total?: number;
}

export interface GraphAuditReport {
  exploration_id: number;
  checked_at: string;
  counts: Record<string, number>;
  issues: GraphAuditIssue[];
  truncated?: Record<string, boolean>;
  health?: BlackboardHealthSummary;
}

// Task asset view — server-side enriched, paginated.
export interface TaskAssetRef {
  id: string;
  name?: string;
  key: string;
  attrs?: Record<string, unknown>;
}

export interface TaskAssetItem extends AssetNode {
  techs?: TaskAssetRef[];
  auth?: TaskAssetRef[];
  params?: TaskAssetRef[];
}

export interface TaskAssetView {
  counts: Record<string, number>;
  total: number;
  items: TaskAssetItem[];
}

// ---- New unified asset model (new backend) ----
export type NewAssetType = "root_domain" | "ip" | "subdomain" | "app" | "service" | "endpoint";

export interface Asset {
  id: number;
  type: NewAssetType;
  company_id?: number;
  task_ids: number[];
  domain?: string;
  root_domain?: string;
  ip?: string;
  c_segment?: string;
  port?: number;
  icp?: string;
  bound_domains?: string[];
  open_ports?: { port: number; service?: string }[];
  record_type?: string;
  record_value?: string[] | string;
  bundle_id?: string;
  app_name?: string;
  category?: string;
  app_description?: string;
  app_icp?: string;
  url?: string;
  service_type?: string;
  service_name?: string;
  favicon_mmh3?: string;
  status_code?: number;
  content_length?: number;
  page_title?: string;
  technologies?: string[];
  auth?: Record<string, unknown>[];
  method?: string;
  params?: Record<string, unknown>[];
  extra?: Record<string, unknown>;
  first_seen?: string;
  last_seen: string;
  status?: "active" | "stale" | "archived" | string;
  provider?: string;
  last_sync_batch_id?: number;
  task_source?: string;
  task_source_summary?: string;
  task_source_node_id?: number;
}

export interface AssetNeighbor {
  id: number;
  type: string;
  relation: "parent" | "child" | "sibling" | "same_ip" | "same_csegment" | string;
  label: string;
  ip?: string;
  url?: string;
  port?: number;
}

export interface AssetRef {
  id: number;
  kind: string;
  state: string;
  summary: string;
  source_task_id?: number;
  inherited?: boolean;
}

export interface AssetDetailTask {
  id: string;
  name?: string;
  description?: string;
  status: string;
}

export interface AssetDetailCompany {
  id: number;
  name: string;
  logo?: string;
}

export interface AssetSource {
  source: string;
  first_seen: string;
  last_seen: string;
  last_sync_batch_id?: number;
}

export interface AssetDetail {
  asset: Asset;
  company?: AssetDetailCompany;
  tasks: AssetDetailTask[];
  neighbors: AssetNeighbor[];
  findings: Finding[];
  findings_total: number;
  refs: AssetRef[];
  sources?: AssetSource[];
}

export interface VerificationLedgerRow {
  id: number;
  task_id: string;
  task_name?: string;
  intent_id?: number;
  worker?: string;
  tool: string;
  command: string;
  description?: string;
  status: string;
  exit_code?: number;
  partial_tail?: string;
  error?: string;
  created_at: string;
  started_at?: string;
  ended_at?: string;
}

export interface TaskLiveStats {
  engine_mode: string;
  in_flight: number;
  goals_total: number;
  goals_met: number;
  paused: boolean;
  running: boolean;
  llm_in_flight: number;
  last_activity: number;
  stalled: boolean;
  pending_intercepts: number;
  chat_running: boolean;
  planner_running?: boolean;
}

export interface PlannerMessageResult {
  accepted: boolean;
  mode: "steered" | "woken" | "interactive";
  steered?: boolean;
  running: boolean;
  queued?: number;
  paused?: boolean;
}

export interface PlannerContextResetResult {
  ok: boolean;
  context_seg: number;
  cleared_todos: boolean;
  was_running: boolean;
  woken: boolean;
  running: boolean;
}

export interface TaskLiveEvent {
  task: Task;
  stats: TaskLiveStats;
  at: number;
  error?: string;
}

export interface ApprovalLiveEvent {
  pending: InterceptPending[];
  pending_count: number;
  sla?: InterceptSLAStats;
  at: number;
  error?: string;
}

export interface GlobalSearchHit {
  id: string;
  title: string;
  subtitle?: string;
  url: string;
}

export interface GlobalSearchResponse {
  tasks: GlobalSearchHit[];
  findings: GlobalSearchHit[];
  assets: GlobalSearchHit[];
  cves: GlobalSearchHit[];
  playbooks: GlobalSearchHit[];
}

export interface IntentAsset {
  intent_id: number | string;
  asset_id: number;
  type: NewAssetType;
  label: string;
  source: string;
  source_summary: string;
  source_node_id?: number;
  source_task_id: number;
  inherited: boolean;
}

export interface TaskAssetMutation {
  requested: number;
  attached: number;
  existing: number;
}

export interface TaskAssetScopeMutation {
  requested: number;
  assets_linked: number;
  assets_existing: number;
  scopes_added: number;
  scopes_existing: number;
}

// ---- Asset coverage graph (per task) ----
// 力导向「资产覆盖图」的一个节点。key 唯一：资产="a:<id>"、公司="c:<id>"、
// 无资产行的根域名="r:<domain>"。in_scope=false 的是仅用于连线的灰色上下文节点。
export interface CoverageGraphNode {
  key: string;
  kind: "company" | "root_domain" | "subdomain" | "ip" | "service" | "app" | "endpoint";
  label: string;
  tested: boolean;
  in_scope: boolean;
  asset_id?: number;
  company_id?: number;
  domain?: string;
  root_domain?: string;
  ip?: string;
  url?: string;
  port?: number;
  service_type?: string;
  app_name?: string;
  page_title?: string;
  status_code?: number;
  zone?: "internet" | "boundary" | "internal";
  zone_reason?: string;
}

export interface CoverageGraphEdge {
  src: string;
  dst: string;
}

export interface CoverageGraphData {
  nodes: CoverageGraphNode[];
  edges: CoverageGraphEdge[];
}

// 某资产在本任务探索图里关联到的意图/事实/发现（覆盖图节点抽屉用）。
export interface CoverageAssetRef {
  id: number;
  kind: string;
  state: string;
  summary: string;
  source_task_id?: string;
  inherited?: boolean;
}
export interface CoverageAssetRefs {
  intents: CoverageAssetRef[];
  facts: CoverageAssetRef[];
  findings: CoverageAssetRef[];
}

// ---- Workspace file manager (workDir) ----
export interface WorkspaceEntry {
  name: string;
  path: string; // workspace-relative, forward slashes
  dir: boolean;
  size: number;
  mtime: number; // unix millis
}
export interface WorkspaceListing {
  path: string;
  entries: WorkspaceEntry[];
}
export interface WorkspaceFile {
  version?: string; // required when overwriting an existing file
  path: string;
  size: number;
  binary: boolean;
  too_large?: boolean;
  content?: string;
}

// 任务测试范围的一条（覆盖度分母 + 授权边界）。
export interface TaskScopeRow {
  id: number;
  task_id: number;
  kind: "company" | "root_domain" | "subdomain" | "ip" | "cidr" | "icp" | "keyword";
  company_id?: number;
  company_name?: string; // 后端 JOIN companies 解析，仅 kind=company 有值
  domain?: string;
  net?: string;
  value?: string;
  source: "auto" | "agent" | "manual";
  reason?: string;
}

export type CompanyScopeKind = "domain" | "ip" | "cidr" | "icp" | "keyword";

// 新增企业时提交的结构化资产范围规则。
export interface CompanyScopeRule {
  kind: CompanyScopeKind;
  value: string;
}

// 资产范围写入的结果。errors 是本次提交里不合法的行；warnings 是与本次提交无关、
// 但会让归属结果不符合预期的既有数据问题（如 ip 字段存了主机名的资产）。
export interface CompanyScopeMutation {
  added: number;
  skipped: number;
  invalid: number;
  errors?: string[];
  warnings?: string[];
}

// 公司资产范围规则的一条（归属唯一真值来源）。
export interface ScopeRow {
  id: number;
  company_id: number;
  kind: CompanyScopeKind;
  domain?: string; // kind=domain 时有值
  net?: string; // kind=ip|cidr 时有值
  value?: string; // kind=icp|keyword 时可能由后端直接返回
  raw: string; // 原始用户输入，用于显示和回填
  reason?: string;
}

// 企业：type=company 的资产节点 + 图标 + 资产计数 + 资产范围规则。
export interface Company {
  id: number;
  name: string;
  logo?: string; // 远程图标 URL；空则前端用名称首字母
  asset_count: number;
  scope?: ScopeRow[];
}

// CSV 资产导入。预览与应用共用同一份解析器（server/asset_import.go）——预览里的
// new/existing 与应用后的 created/merged 同出一源，所以两边数字必然对得上。
export interface AssetImportNote {
  line: number;
  value: string;
  reason: string;
}

export interface AssetImportSample {
  line: number;
  value: string;
  type: string; // root_domain | subdomain | ip | service
  existing: boolean;
}

export interface AssetImportPreview {
  total: number;
  by_type: Record<string, number>;
  new: number;
  existing: number;
  duplicates: number;
  unrecognized: AssetImportNote[]; // 进不去的（含行号与原因）
  warnings: AssetImportNote[]; // 进去了但有折扣的（如 host:port 的端口未登记）
  samples: AssetImportSample[];
  samples_truncated?: number;
  parse_error?: string;
  task_id: number;
}

export interface AssetImportResult {
  batch_id?: number;
  created: number;
  merged: number;
  by_type: Record<string, number>;
  unrecognized: AssetImportNote[];
  warnings: AssetImportNote[];
  errors?: { line: number; value: string; error: string }[];
  parse_error?: string;
  task_id: number;
}

// ---- Exploration graph (per task) ----
export type ExploreKind =
  | "task"
  | "begin"
  | "goal"
  | "intent"
  | "fact"
  | "finding"
  | "hint"
  | "digest"
  // 战果：据点（已攻陷的通路）与凭据（读到的口令/哈希/密钥/令牌）。
  | "foothold"
  | "credential"
  // 检测验证：一次进攻动作有没有被检出。
  | "detection"
  // 遗留物（P43）：我们**留在目标上**的东西——webshell、上传的文件、建的账号、计划任务。
  // 它跟其它战果是反的：那些记"我们拿到了什么"，它记"我们给客户留下了什么"。
  | "artifact"
  // 目标侧痕迹：测试动作可能在目标上留下的可检出信号（日志/EDR/网络/应用/本机记录）。
  | "footprint"
  // AD 对象：BloodHound/SharpHound 采集回来的域内对象（用户/组/机器/域/OU/GPO），
  // 靠 payload.category 分类——一种 kind 装六类对象，理由见 server/ad_import.go 的开头。
  | "ad_object"
  // 云对象：AWS IAM / K8s RBAC 枚举结果（账号/用户/角色/策略/服务账号…），
  // 同样靠 payload.category 分类；与 AD 共用攻击路径算法。
  | "cloud_object";
export type GoalState = "open" | "met" | "abandoned";
export type IntentState =
  | "open"
  | "running"
  | "paused"
  | "waiting" // 休眠等前置：前置满足后由宿主自动转回 open
  | "done"
  | "negative"
  | "out-of-scope"
  | "blocked"
  | "exhausted"
  | "no_output"
  | "stopped"
  | "race_lost" // 同 race_group 中先证者胜出，本条被宿主取消
  | "deleted"
  | "idle"; // 固定槽位空闲：等待下一个意图
export type FindingState = "confirmed" | "dismissed";
export type HintState = "active" | "consumed";
export type ExploreRel =
  | "contradicts"
  | "supersedes"
  | "spawns"
  | "derived_from"
  | "yields"
  | "proves"
  | "covers"
  | "uses"
  // AD 域内拓扑（P32）：成员 / 本机管理员 / 有会话 / 权限（具体权限名在边的 attrs.rights 里）。
  | "member_of"
  | "admin_to"
  | "session_on"
  | "can"
  // 串行链：后一条意图要等前一条完成/否定后才能领。
  | "depends_on"
  // 凭据/据点能到达的主机（report_credential 建立）。
  | "reaches"
  // 目标侧痕迹的来源：意图/事实/漏洞/战果 --leaves--> 痕迹。
  // 与 yields 分开：痕迹不是"产出物"，删掉意图也不该连带删掉它。
  | "leaves";

// ---- AD 攻击路径导入（P32） ----

export interface ADImportFile {
  name: string;
  json: string;
}

export interface ADImportPreview {
  task_id: number;
  objects: Record<string, number>;
  edges: Record<string, number>;
  nodes_new: number;
  nodes_existing: number;
  edges_new: number;
  edges_existing: number;
  highvalue: { name: string; category: string; stub?: boolean; tags?: string[] }[];
  warnings: string[];
  stubs: { name: string; category: string; why: string }[];
  skipped_rights?: Record<string, number>;
  unresolved_edges?: number;
  unknown_objects?: number;
  /** 云上导入才有：未建模的东西（服务主体、Namespace…）如实计数。 */
  skipped?: Record<string, number>;
}

export interface ADImportResult {
  task_id: number;
  nodes_created: number;
  nodes_updated: number;
  edges_created: number;
  edges_merged: number;
  objects: Record<string, number>;
  edges: Record<string, number>;
  warnings: string[];
  edges_unresolved?: number;
  skipped_rights?: Record<string, number>;
  skipped?: Record<string, number>;
  failures?: number;
  errors?: string[];
}

// ---- 停机开关与作业时间窗的执行状态（P35） ----

export interface KillSwitchEvent {
  on: boolean;
  at: string;
  by?: string;
  reason?: string;
  tasks_paused?: number;
}

export interface KillSwitchReceipt {
  on: boolean;
  at?: string;
  by?: string;
  reason?: string;
  tasks_paused?: number;
  history?: KillSwitchEvent[];
}

export interface ScopeWindowState {
  in_window: boolean;
  window: string;
  at: string;
  /** 窗口判定用的时区（空 = 跟随平台所在机器）。 */
  tz?: string;
  /** 同一瞬间在服务器本地时区与窗口时区里的两种写法（跨时区部署时用来对照）。 */
  server_time?: string;
  window_time?: string;
  paused_now: number;
  paused_total: number;
  last_closed_at?: string;
  last_opened_at?: string;
  parse_error?: string;
}

export interface ScopeEnforcement {
  kill_switch: KillSwitchReceipt;
  kill_switch_forced_by_env: boolean;
  window: ScopeWindowState;
  paused_tasks: number;
}

// ---- 事前可检出性知识库（P38，只读一览） ----

export interface OpsecKnowledgeEntry {
  id: string;
  title: string;
  where: string[];
  signals?: string[];
  exposure: string;
  note: string;
}

export interface OpsecKnowledgeResponse {
  entries: OpsecKnowledgeEntry[];
  note: string;
}

// ---- 作业时间线（P37） ----

export type TimelineKind =
  | "execution"
  | "approval"
  | "finding"
  | "loot"
  | "artifact"
  | "footprint"
  | "detection"
  | "note"
  | "step";

export interface TimelineEvent {
  at: string;
  kind: TimelineKind;
  title: string;
  detail?: string;
  state?: string;
  /** state 的人话（服务端一起下发：交付件与界面不该各自再翻译一遍）。 */
  state_label?: string;
  ref_type?: string;
  ref_id?: number;
}

export interface TimelineResponse {
  task_id: string;
  from?: string;
  to?: string;
  kinds: TimelineKind[];
  events: TimelineEvent[];
  /** 被截掉的更早事件数（如实报出："只显示了一部分"要让人看得见）。 */
  truncated?: number;
  counts: Record<string, number>;
  /** 分页与排序（界面用；导出仍取完整时间线）。 */
  page?: number;
  size?: number;
  total?: number;
  order?: "asc" | "desc";
  has_more?: boolean;
}

/** 凭据明文的受控入口返回（P36）：明文只在人主动点开时出，且服务端会为此留痕。 */
export interface CredentialReveal {
  id: number;
  kind: string;
  username: string;
  secret: string;
  fingerprint: string;
  summary: string;
  revealed_by: string;
  note?: string;
}

export interface ADHop {
  from: string;
  from_id?: number;
  rel: string;
  to: string;
  to_id?: number;
  rights?: string[];
  note?: string;
}

export interface ADPath {
  start: string;
  target: string;
  target_tags?: string[];
  steps: ADHop[];
}

export interface ADPathsResponse {
  paths: ADPath[];
  stats: {
    objects?: Record<string, number>;
    edges?: Record<string, number>;
    nodes?: number;
    highvalue?: number;
  };
  starts: { id: number; name: string; owned?: boolean }[];
  start_id?: number;
}

export interface BlackboardReadStatus {
  state: "complete" | "unknown" | "truncated";
  total?: number;
  sample_count: number;
  has_more?: boolean;
  read_more?: string;
}
export interface EvidenceState {
  flags: ("observation_time_unknown" | "expired" | "contested" | "superseded")[];
  observed_at?: string;
  valid_until?: string;
}
export interface EvidenceMetadata {
  claim_key?: string;
  observed_at?: string;
  valid_until?: string;
  method?: string;
  scope?: number[];
  source_refs?: { type: "activity" | "execution" | "finding_binding"; id: number }[];
}
export interface IntentRequirement {
  type: "fact" | "capability" | "credential";
  node_id?: number;
  key?: string;
  polarity?: "positive" | "negative" | "any";
  verification?: boolean;
  target?: string;
  max_age_seconds?: number;
}
export interface TaskNode {
  evidence_state?: EvidenceState;
  requires_missing?: { index: number; type?: string; node_id?: string; key?: string; reason: string }[];
  logical_session_id?: string;
  execution_generation?: string;
  /** 凭据节点才有：明文不进界面的前提下，用指纹指认一条凭据（P36）。 */
  fingerprint?: string;
  id: string;
  type: ExploreKind;
  payload?: string;
  priority: number; // 0..10
  state: string; // GoalState | IntentState | FindingState | HintState
  origin: string;
  ts: string;
  source_task_id?: string;
  inherited?: boolean;
  delete_reason?: string; // 意图假删除(state='deleted')时的删除原因
  // 当前绑定的固定执行槽位（owner=work#N）；0/缺省=未绑定。
  slot_no?: number;
  // kind=finding 节点的 findings.status 投影（pending/confirmed/ruled_out/
  // open_proof_gap…）。节点 state 只有四态，播报板/探索链路按这个字段只展示
  // 已确认漏洞；非 finding 节点为空。
  finding_status?: string;
  finding_id?: string;
  blocked_reason?: string;
  semantic_outcome?: string;
  semantic_note?: string;
  owner?: string;
}

export interface PlannerTodoItem {
  content: string;
  status: string;
}

export interface TaskPlannerState {
  found: boolean;
  todos: PlannerTodoItem[];
  last_round_note: string;
  updated_at?: string;
}

export interface WorkerSlot {
  slot: number;
  name: string;
  session: string;
  state: string;
  intent_id?: string;
  summary?: string;
  started_at?: string;
  last_activity?: string;
}

export interface WorkerSlotsResponse {
  slots: WorkerSlot[];
  count: number;
}

// 播报板一页:按创建顺序分页的节点 + 这一页涉及的边 + 边另一端的节点(refs,按 id 索引),
// 这样每条播报都能说清「从哪来、产出了什么」,而不用把整张图拉下来。
export interface ExplorationNodePage {
  items: TaskNode[];
  total: number;
  page: number;
  size: number;
  edges: Edge[];
  refs: Record<string, TaskNode>;
  // 节点 id → 该节点锚定的资产(播报板展开时顺带展示,含本页节点与其邻居)。
  assets: Record<string, FindingAsset[]>;
}

export interface ExplorationNodeQuery {
  page?: number;
  size?: number;
  kinds?: ExploreKind[];
  states?: string[];
  q?: string;
  order?: "asc" | "desc";
}

// 全局播报板的一条：任务详情播报节点的跨任务聚合，附带任务元信息与可跳转的
// 会话 key（intent:<id>；无法归属到某条意图时为空，回退到任务播报页）。
export interface GlobalBroadcastItem extends TaskNode {
  task_id: string;
  task_name: string;
  task_state: TaskStatus;
  session_key?: string;
}

export interface GlobalBroadcastPage {
  items: GlobalBroadcastItem[];
  total: number;
  page: number;
  size: number;
}

export interface GlobalBroadcastQuery {
  page?: number;
  size?: number;
  kinds?: ExploreKind[];
  states?: string[];
  findingStatuses?: string[];
  taskStates?: string[];
  q?: string;
  order?: "asc" | "desc";
  task?: string;
  since?: number;
  until?: number;
}

// 目标管理卡片用的目标(后端已把 payload 拆成 text/vulnclass)。
export interface TaskGoal {
  id: string;
  text: string;
  vulnclass?: string;
  state: string; // GoalState
  origin?: string;
  ts: string;
  proof_review?: GoalProofSummary;
  proof_history?: GoalProofSummary;
  blocked_by?: string[];
  ready?: boolean;
}

export interface GoalProofSummary {
  total: number;
  needs_review: number;
  history_unknown: number;
  reason_hidden: number;
}

export interface GoalProofPage {
  proofs: {
    evidence_id: string;
    proved_at?: string;
    kind?: string;
    goal_version?: number;
    current: boolean;
    reason?: string;
    reason_hidden?: boolean;
    changes: string[];
    current_flags?: string[];
    history_unknown?: boolean;
  }[];
  next_before?: string;
}

// 战略提示卡片用的一条提示。active=待采纳，consumed=规划者已采纳。
export interface TaskHint {
  id: string;
  text: string;
  state: "active" | "consumed" | string;
  origin?: string;
  /** 提示来源（human | observer_stagnation | midrun_check | ks:* | ...）。 */
  source?: string;
  /** true 表示系统只读建议，不占用人工 50 条限额且不可编辑/提醒。 */
  advisory?: boolean;
  /** 系统建议的过期时间戳（RFC3339）。 */
  expires_at?: string;
  ts: string;
  /** planner 采纳/判断不适用时写下的理由（consume_note），仅 consumed 时有。 */
  note?: string;
  /** 这条提示锚定的资产（覆盖缺口一键补测会带上）。 */
  asset_ids?: number[];
}

/** 任务总览「遗留物」卡片用的一条台账（我们留在目标上的东西）。 */
export interface TaskArtifact {
  id: string;
  state: string;
  state_label: string;
  kind?: string;
  kind_label?: string;
  summary: string;
  detail?: string;
  host?: string;
  locator?: string;
  url?: string;
  cleanup?: string;
  evidence?: string;
  confidence?: string;
  removed_evidence?: string;
  removed_note?: string;
  ts: string;
}

/** 目标侧痕迹：可能在目标上留下的可检出信号（日志/EDR/网络/应用/本机记录）。 */
export interface TaskFootprint {
  id: string;
  state: "open" | "unknown" | "accepted" | "cleaned" | "not_found";
  state_label: string;
  source?: "predicted" | "observed";
  source_label?: string;
  category?: string;
  category_label?: string;
  summary: string;
  detail?: string;
  where?: string[];
  signals?: string[];
  exposure?: "low" | "medium" | "high";
  exposure_label?: string;
  host?: string;
  locator?: string;
  cleanup?: string;
  evidence?: string;
  confidence?: string;
  opsec_note_id?: string;
  occurrences?: number;
  cleanup_intent_id?: number;
  removed_evidence?: string;
  removed_note?: string;
  accepted_reason?: string;
  not_found_evidence?: string;
  not_found_note?: string;
  /** 这条痕迹由谁留下（探索图 leaves 边的来源节点：意图/事实/漏洞/…）。 */
  sources?: FootprintSource[];
  ts: string;
}

/** 痕迹来源节点（图上同一条 leaves 边直接连过去）。 */
export interface FootprintSource {
  id: string;
  kind: ExploreKind;
  state: string;
  summary: string;
}

// 约束管理卡片用的操作约束(allow=允许 / deny=禁止)。
export type ConstraintKind = "allow" | "deny";
export interface TaskConstraint {
  id: string;
  kind: ConstraintKind;
  text: string;
  origin?: string;
  ts?: string;
  /** P18：这条约束当前编译出几条任务级拦截规则（0/缺省 = 尚未生效，仍只是提示词约束）。 */
  compiled_rules?: number;
}

// ---- P21 情报/测绘 ----

/** 一次情报查询的台账行（审计 + 用量）。 */
export interface IntelQueryRow {
  id: number;
  provider: string;
  expr: string;
  total_hits: number;
  returned: number;
  task_id?: string;
  intent_id?: number;
  worker?: string;
  error?: string;
  created_at: string;
}

export interface IntelQueryList {
  queries: IntelQueryRow[] | null;
  used_today: number;
  daily_quota: number;
}

/** 「测试连接」的应答（ok=false 时 error 是人话；ok=true 时 info 是源自己的账号信息）。 */
export interface IntelTestAccountResult {
  account_id: string;
  name?: string;
  base_url?: string;
  email?: string;
  ok: boolean;
  error?: string;
  info?: Record<string, unknown>;
}

export interface IntelTestResult {
  ok: boolean;
  error?: string;
  info?: Record<string, unknown>;
  used_today?: number;
  daily_quota?: number;
  account_id?: string;
  results?: IntelTestAccountResult[];
}

/** GET /api/settings 回显的情报源就绪汇总（FOFA / Quake / Hunter / Shodan / crt.sh）。 */
export interface IntelProviderSummary {
  name: string;
  requires_key: boolean;
  configured: boolean;
  accounts: number;
}

/** GET /api/settings 回显的 FOFA 账号（脱敏：只有 key_set，不含 key 明文）。 */
export interface FofaAccountView {
  id: string;
  name?: string;
  email?: string;
  base_url?: string;
  proxy?: string;
  enabled: boolean;
  key_set?: boolean;
}

/** PUT /api/settings 的 FOFA 账号输入：key 留空=沿用同 id 已存 key。 */
export interface FofaAccountInput {
  id?: string;
  name?: string;
  key?: string;
  email?: string;
  base_url?: string;
  proxy?: string;
  enabled?: boolean;
}

/** 设置页编辑中的 FOFA 账号行。 */
export interface FofaAccountDraft {
  id?: string;
  name: string;
  key: string;
  email: string;
  base_url: string;
  proxy: string;
  enabled: boolean;
  key_set: boolean;
}

// ---- P23 公司级知识 ----

/** 一条公司级知识（跨任务只读背景；来源可回溯，废弃保留痕迹）。 */
export interface CompanyKnowledge {
  id: number;
  company_id: number;
  company_name?: string;
  kind: "fact" | "conclusion" | "asset_hint" | "playbook_hint";
  summary: string;
  detail?: string;
  source_task_id?: string;
  source_node_id?: number;
  confidence?: "high" | "medium" | "low" | "";
  status: "active" | "deprecated";
  created_at: string;
  deprecated_at?: string;
  deprecated_reason?: string;
}

// ---- 指纹打法库（全局）----

/** 指纹：技术栈 / favicon / 服务端口 / 页面标题。匹配是启发式打分，不是精确相等。 */
export interface PlaybookFingerprint {
  technologies?: string[];
  favicon_mmh3?: string;
  service_name?: string;
  port?: number;
  page_title?: string;
}

/** 一张「目标指纹 → 攻击手法」卡片。 */
export interface Playbook {
  id: number;
  fingerprint: PlaybookFingerprint;
  fingerprint_key: string;
  technique_key: string;
  title: string;
  summary: string;
  steps: string;
  evidence: string;
  confidence: "high" | "medium" | "low" | "";
  /** exploit=完整利用链；technique=过程/绕过技巧（不要求打穿目标） */
  card_kind?: "exploit" | "technique" | "";
  /** technique 卡的障碍标签，如 waf / cdn / captcha / rate_limit */
  barriers?: string[];
  source_task_id?: string;
  source_node_id?: number;
  source_company?: string;
  status: "active" | "deprecated";
  deprecated_reason?: string;
  revision: number;
  uses: number;
  successes: number;
  failures: number;
  last_outcome?: string;
  last_note?: string;
  last_used_at?: string;
  last_verified_at?: string;
  created_at: string;
  updated_at: string;
}

/** 发现详情页「沉淀到打法库」确认后，由大模型总结并写入的结果。 */
export interface FindingPlaybookPromoteResult {
  playbook: Playbook;
  inserted: boolean;
  redacted?: boolean;
  warnings?: string[];
}

/** 被覆盖前的打法卡快照；恢复时会先把当前内容也归档，因此恢复本身可撤销。 */
export interface PlaybookRevision {
  id: number;
  playbook_id: number;
  revision: number;
  fingerprint: PlaybookFingerprint;
  fingerprint_key: string;
  technique_key: string;
  title: string;
  summary: string;
  steps: string;
  evidence: string;
  confidence: Playbook["confidence"];
  card_kind?: Playbook["card_kind"];
  barriers?: string[];
  source_task_id?: string;
  source_node_id?: number;
  source_company?: string;
  status: string;
  archived_at: string;
  archived_by?: string;
}

/** 全局 CVE 库条目：人工录入的漏洞详情 + 指纹/产品/版本 + 可选利用脚本。 */
export interface CVE {
  id: number;
  cve_id: string;
  title: string;
  severity: Severity | "";
  cvss_score: number;
  vendor?: string;
  description?: string;
  affected_products: string[];
  version_constraint: string;
  fingerprint: PlaybookFingerprint;
  /** FOFA / Hunter / Shodan 等测绘语法，一行一条。 */
  recon_syntax?: string;
  probe_guide?: string;
  refs?: string[];
  exploit_script?: string;
  exploit_language?: string;
  exploit_filename?: string;
  exploit_usage?: string;
  exploit_sha256?: string;
  exploit_bytes: number;
  has_exploit: boolean;
  status: "active" | "deprecated";
  deprecated_reason?: string;
  revision: number;
  uses: number;
  executions: number;
  last_used_at?: string;
  last_executed_at?: string;
  created_at: string;
  updated_at: string;
}

/** 新建/编辑 CVE 时提交的字段。 */
export interface CVEInput {
  cve_id: string;
  title: string;
  severity: Severity | "";
  cvss_score: number;
  vendor?: string;
  description?: string;
  affected_products: string[];
  version_constraint: string;
  fingerprint: PlaybookFingerprint;
  /** FOFA / Hunter / Shodan 等测绘语法，一行一条。 */
  recon_syntax?: string;
  probe_guide?: string;
  refs?: string[];
  exploit_script?: string;
  exploit_language?: string;
  exploit_filename?: string;
  exploit_usage?: string;
}

export interface CVEListResponse {
  cves: CVE[];
  total: number;
}

/** 报告导入预览：draft 与手工录入同一形状，保存时仍走 CVEInput。 */
export interface CVEImportSkipped {
  cve_id?: string;
  title?: string;
  reason: string;
}

export interface CVEImportPreview {
  drafts: CVEInput[];
  skipped: CVEImportSkipped[];
  warnings: string[];
  count: number;
  note?: string;
}

// ---- P22 计划任务 ----

/** 结构化频率（刻意不是 cron 字符串：覆盖巡检需要，且没有方言/边界歧义）。 */
export interface ScheduleFrequency {
  kind: "every_minutes" | "every_hours" | "daily_at" | "weekly_at" | "once_at";
  every_minutes?: number;
  every_hours?: number;
  at?: string; // "HH:MM"
  date?: string; // "YYYY-MM-DD"（once_at）
  weekday?: number; // 0=周日 … 6=周六
}

export type ScheduleAction = "create" | "start" | "pause" | "resume";

/** 到点要建的任务规格（与建任务表单同形状的子集；计划任务存整份，不引用模板）。 */
export interface ScheduleTaskSpec {
  name?: string;
  description: string;
  goal: string;
  category_id?: number | null;
  template_id?: number;
  llm_profile_ids?: number[];
  company_ids?: number[];
  timeout_seconds?: number;
  plan_heartbeat_seconds?: number;
  coverage_enabled?: boolean;
  seed_first_intent?: boolean;
  asset_scope_policy?: "exact" | "target";
  intercept_rules?: AssetInterceptRuleInput[];
}

export interface TaskSchedule {
  id: number;
  name: string;
  enabled: boolean;
  task_spec: ScheduleTaskSpec;
  frequency: ScheduleFrequency;
  frequency_text: string;
  action: ScheduleAction;
  action_text: string;
  target_task_id?: string;
  /** IANA 时区；默认 Asia/Shanghai（北京时间）。 */
  timezone: string;
  /** create 动作的可选自动暂停日期（YYYY-MM-DD）与墙钟时间（HH:MM）。 */
  auto_pause_date?: string;
  auto_pause_at?: string;
  next_run_at?: string;
  last_run_at?: string;
  last_task_id?: string;
  last_error?: string;
  created_at: string;
}

/** 全局战果台账的一行（foothold / credential / artifact / footprint）。凭据不含明文。 */
export interface LootItem {
  id: number;
  kind: "foothold" | "credential" | "artifact" | "footprint" | string;
  state: string;
  created_at: string;
  task_id: number;
  task_name: string;
  task_description?: string;
  campaign_id?: number;
  summary?: string;
  detail?: string;
  host?: string;
  locator?: string;
  url?: string;
  category?: string;
  exposure?: string;
  where?: string;
  signals?: string;
  cleanup?: string;
  access?: string;
  privilege?: string;
  protocol?: string;
  port?: number;
  credential_id?: number;
  username?: string;
  credential_kind?: string;
  /** 仅在「凭据明文保真」开启时由服务端下发。 */
  secret?: string;
  fingerprint?: string;
  targets?: { host: string; port?: number; service?: string; protocol?: string; verified?: boolean }[];
  verified_count?: number;
}

/** 全局凭据尝试台账（credential_attempts）。 */
export interface CredentialAttempt {
  id: number;
  task_id: number;
  host: string;
  account?: string;
  tool?: string;
  command?: string;
  spray?: boolean;
  at: string;
}

/** 计划任务的一次触发记录（schedule_runs）。claimed 是认领中的瞬时态。 */
export interface ScheduleRun {
  id: number;
  schedule_id: number;
  scheduled_at: string;
  state: "claimed" | "created" | "failed" | string;
  task_id?: string;
  error?: string;
  created_at: string;
  updated_at: string;
}

/** P19 批量交付计划：一个任务全部发现的清单 + 证据门 + 疑似重复分组。 */
export interface TaskSrcBatchEntry {
  id: number;
  title: string;
  severity: string;
  severity_cn: string;
  vuln_class: string;
  target: string;
  status: string;
  steps: number;
  endpoints: number;
  warnings: string[] | null;
  fingerprint?: string;
  duplicate_group?: number;
  included: boolean;
  /** 未进包的原因（状态不符 / 同指纹只交代表项）；进包的条目为空。 */
  skip_reason?: string;
}

export interface TaskSrcBatchPlan {
  task_id: string;
  task_name: string;
  goal: string;
  generated_at: string;
  entries: TaskSrcBatchEntry[] | null;
  duplicate_groups: number[][] | null;
  warnings: string[] | null;
  included: number;
  skipped: number;
}

/** P18 约束编译：一条候选拦截规则 + 它在最近真实调用里的命中预览。 */
export interface ConstraintRuleDraft {
  name: string;
  match_target: string;
  match_type: string;
  pattern: string;
  action: string;
  message: string;
  priority: number;
  surface: string;
}

export interface ConstraintScopeDraft {
  kind: string;
  value: string;
  note: string;
}

export interface ConstraintCompilePreview {
  pattern: string;
  matched: number;
  total: number;
  samples: string[];
}

export interface ConstraintCompileResult {
  constraint_id: number;
  kind: ConstraintKind;
  text: string;
  rules: ConstraintRuleDraft[] | null;
  scope: ConstraintScopeDraft[] | null;
  note: string;
  preview: ConstraintCompilePreview[] | null;
  scopes?: { id: number; kind: string; domain?: string; value?: string; source: string; reason: string }[] | null;
}

// ---- Findings ----
export type Severity = "critical" | "high" | "medium" | "low";

// 漏洞处置状态:待处理 / 处理中 / 已确认 / 已处理 / 已修复 / 误报 / 忽略 / 重复 / 风险接受 / 已撤回。
export type FindingStatus =
  | "pending"
  | "in_progress"
  | "confirmed"
  | "resolved"
  | "fixed"
  | "false_positive"
  | "ignored"
  | "duplicate"
  | "risk_accepted"
  | "retracted"
  // ruled_out = 反证闭合（counterevidence 点名控制点）；open_proof_gap = 存疑待补证（明写缺口）。
  | "ruled_out"
  | "open_proof_gap";

// FindingAsset 是一个漏洞绑定的资产(已在后端预渲染 label)。
export interface FindingAsset {
  id: string;
  type: string;
  label: string;
}

export interface FindingCase {
  id: number;
  task_id?: number;
  origin_task_id: number;
  title: string;
  reason: string;
  severity: Severity | "";
  severity_reason?: string;
  report: string;
  version: number;
  report_version: number;
  active: boolean;
  created_at: string;
  updated_at: string;
  member_count: number;
  members?: Finding[];
}

// FindingCaseListRow 是「按漏洞」视图的一行：案例文件夹或未归并的原始发现。
export interface FindingCaseListRow {
  case?: FindingCase;
  finding?: Finding;
  matched_ids?: number[];
}

export interface FindingCaseListPage {
  items: FindingCaseListRow[];
  total: number;
  page: number;
  page_size: number;
}

export interface FindingCaseSuggestion {
  id: number;
  task_id: number;
  finding_ids: number[];
  title: string;
  reason: string;
  score: number;
  state: string;
  created_at: string;
}

export interface FindingCaseStats {
  cases: number;
  ungrouped: number;
  distinct: number;
  reports: number;
}

export interface FindingCaseCandidate {
  finding: Finding;
  score: number;
  reasons: string[];
}

export interface ExplorationLedgerGap {
  asset_id: number;
  label: string;
  risk_area: string;
  status: string;
}

export interface ExplorationLedgerSummary {
  assets: number;
  cells_total: number;
  counts: Record<string, number>;
  waived: number;
  gaps?: ExplorationLedgerGap[];
  gaps_total: number;
}

export interface ExplorationChainRow {
  loot_id: number;
  kind: string;
  label: string;
  stage: string;
  status: string;
  declared_uses?: number[];
  uses: number;
  last_outcome?: string;
  downstream?: number[];
}

export interface ExplorationChainReport {
  rows: ExplorationChainRow[];
  counts: Record<string, number>;
}

export interface ExplorationLedgerResponse {
  task_id: string;
  ledger: ExplorationLedgerSummary;
  chains?: ExplorationChainReport;
}

export interface Finding {
  export_case_id?: string;
  export_member_ids?: number[];
  case_report_stale?: boolean;
  traffic_count?: number;
  evidence_version?: number;
  report_evidence_version?: number;
  report_stale?: boolean;
  id: string;
  finding_id?: string; // 独立 findings 表的行 id,状态更新的句柄(任务内旧节点可能缺失)
  vulnclass: string;
  name?: string; // 漏洞名称;为空时展示回退到 vulnclass
  severity: Severity;
  status: FindingStatus;
  summary: string;
  evidence: string;
  report?: string; // 详细报告(Markdown);仅详情接口返回,列表为空
  // 发现协作：仅详情接口返回。
  assignee?: string;
  due_at?: string;
  cvss_score?: number;
  cve_ids?: string[];
  remediation?: string;
  comments?: FindingComment[];
  confidence?: string; // 置信度标定 high/medium/low;空=未标定
  retract_reason?: string; // retracted 的撤回原因
  counterevidence?: string; // ruled_out 的反证（点名控制点）
  proof_gap?: string; // open_proof_gap 的缺口说明
  verify_status?: "pending_verify" | "proven" | "refuted" | "needs_human_confirm" | string;
  verified_by?: string;
  verify_reason?: string;
  is_non_replayable?: boolean;
  intent_id?: string;
  param_id?: string;
  task_id?: string;
  task_description?: string;
  source_task_id?: string;
  inherited?: boolean;
  assets?: FindingAsset[];
  ts: string;
}

export interface FindingComment {
  id: number;
  finding_id: number;
  author: string;
  body: string;
  created_at: string;
}

// FindingsPage 是发现列表的服务端分页响应。
export interface FindingsPage {
  items: Finding[];
  total: number;
  page: number;
  page_size: number;
}

export interface FindingGroup {
  task_id: string | number | null;
  task_name?: string; // 可选任务名称;空/缺省=未命名
  task_description: string;
  task_status: string;
  count: number;
  critical: number;
  high: number;
  medium: number;
  low: number;
  last_found_at: string;
}

export interface FindingGroupsPage {
  items: FindingGroup[];
  total: number;
  finding_total: number;
  page: number;
  page_size: number;
}

export interface FindingDeepenResponse {
  task_id: string;
  intent_id: string;
  state: IntentState;
  queued: boolean;
}

// FindingStats 是发现全表聚合(统计卡 + 漏洞类型下拉),服务端计算,不受分页影响。
export interface FindingStats {
  total: number;
  pending: number;
  critical: number;
  high: number;
  medium: number;
  low: number;
  vulnclasses: string[];
  tasks: FindingTaskOption[];
}

// FindingTaskOption 是发现页「按任务」筛选下拉的一项:有漏洞的任务(描述为空表示任务已删除,
// 前端回退展示 id)及其漏洞条数。
export interface FindingTaskOption {
  id: string | number;
  name?: string; // 可选任务名称;空/缺省=未命名
  description: string;
  count: number;
}

// FindingQuery 是发现列表分页/筛选/排序参数。
export interface FindingQuery {
  page: number;
  pageSize: number;
  severity?: "all" | Severity;
  status?: "all" | FindingStatus;
  vulnclass?: string;
  task?: string; // 任务 id;"all"/空 = 不按任务筛选
  query?: string;
  sort?: "severity" | "time";
  timeDirection?: "asc" | "desc";
  // 资产树节点 key;选中一个节点 = 选中它的整棵子树。空 = 不按资产筛选。
  assetScope?: string;
}

// ---- Findings by asset (资产视图) ----
export type FindingAssetKind = "company" | "root_domain" | "subdomain" | "ip" | "service" | "app" | "endpoint" | "none";

// FindingAssetNode 是资产树的一个节点。key 形如 a:<id>(资产)、c:<id>(企业)、
// r:<domain>(库里没有资产行的根域名)、__none__(未关联资产)。
export interface FindingAssetNode {
  key: string;
  parent?: string;
  kind: FindingAssetKind;
  label: string;
  asset_id?: number;
  company_id?: number;
  self: number; // 直接挂在该资产上的发现数
  total: number; // 含子孙、按发现去重
  critical: number;
  high: number;
  medium: number;
  low: number;
  last_found_at: string;
}

export interface FindingAssetTree {
  nodes: FindingAssetNode[];
  finding_total: number;
  truncated: boolean;
  dropped_kinds?: string[];
}

// FINDING_UNASSIGNED_ASSET 与后端 db.FindingUnassignedAsset 对应。
export const FINDING_UNASSIGNED_ASSET = "__none__";

// ---- Activity / sessions ----
export type ActivityKind =
  | "tool_use"
  | "tool_result"
  | "text"
  | "thinking"
  | "result"
  | "user"
  | "intent" // LLM-generated exploration objective leading a worker session (UI-synthesized)
  | "round" // planner round boundary marker (engine-emitted)
  | "usage" // live cumulative token usage (per model turn); not rendered
  | "llm_switch" // automatic/manual task-level LLM switch
  | "llm_failover" // task-level provider switch / chain exhaustion audit event
  | "intercept_request" // user-approval request from the intercept layer
  | "execution_pending" // P13: 收笔时托管长任务仍在跑，意图暂不判完
  | "execution_done" // P13: 托管执行收束，意图退回待领续跑
  | "intel_query" // P21: 情报/测绘查询（表达式 + 命中数 + 完整结果落盘路径）
  | "intercept_wait"; // 无超时审批的等待中标记（同时是意图租约的心跳，防止被看门狗回收）

// ChatAttachment 是一次上传的文件:path 相对该会话/任务工作目录(即 agent 的 CWD)。
export interface ChatAttachment {
  image_mime?: string;
  name: string;
  path: string;
  size: number;
  abs?: string; // 绝对路径(scope=staging 暂存上传时返回;建任务前把它写进描述)
}

export interface Activity {
  seq: number;
  intent_id?: string;
  worker: string; // session owner: planner | mainagent | work#1 ...
  ts: string;
  kind: ActivityKind;
  tool?: string;
  tool_use_id?: string;
  is_error?: boolean;
  summary: string;
  detail?: string;
  metadata?: {
    llm_transition?: LLMTransition;
  };
  source_task_id?: string;
  inherited?: boolean;
  main_seg?: number; // main-agent conversation segment (present only on worker="mainagent" rows)
  slot_no?: number; // fixed worker slot (absent on pre-upgrade rows / main / planner)
  // token usage (present only on kind='result')
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
}

export interface LLMAuditProfile {
  id: number;
  name: string;
  format: string;
  model: string;
}

export interface LLMTransition {
  mode: "automatic" | "manual" | "exhausted";
  reason: string;
  previous?: LLMAuditProfile;
  next?: LLMAuditProfile;
}

export interface TaskLLMResolution {
  profile_id?: number;
  name: string;
  format: string;
  model: string;
  source: "task_chain" | "agent_binding" | "global_profile" | "environment" | "global";
  available: boolean;
  reason?: string;
}

export interface TaskLLMResolutions {
  mainagent: TaskLLMResolution;
  planner: TaskLLMResolution;
  worker: TaskLLMResolution;
}

// ---- Agent triggers (P3 调度，仅自定义 agent) ----
export interface AgentTrigger {
  id: number;
  agent_key: string;
  enabled: boolean;
  interval_sec: number; // 定时:每 N 秒(0=不定时)
  on_finding: boolean; // 任意任务发现 finding 时触发
  on_goal_met: boolean; // 任意任务达成目标时触发
  on_task_timeout: boolean; // 任意任务超时时触发
  on_tool_call: boolean; // 选中工具被调用(执行完成)时触发
  on_task_create: boolean; // 任意任务被创建时触发
  interval_message: string; // 各触发条件的独立用户消息
  finding_message: string;
  goal_message: string;
  task_timeout_message: string;
  tool_call_message: string;
  task_create_message: string;
  tool_names: string[]; // on_tool_call 选中的工具 key(至少一个)
  last_fire?: string;
}

// ---- Conversations (chat page) ----
export interface ActiveFindingRetest {
  id: number;
  finding_id: string;
  conversation_id: number;
  status: "pending" | "running";
}

export interface FindingRetest {
  id: number;
  finding_id: number;
  conversation_id: number | null;
  status: "pending" | "running" | "completed" | "failed" | "stopped";
  verdict: "" | "reproduced" | "fixed" | "inconclusive";
  notes: string;
  summary: string;
  evidence: string;
  error: string;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface Conversation {
  id: number;
  running?: boolean; // live server state, returned with the conversation list
  agent_key: string;
  title: string;
  llm_profile_id?: number;
  pinned?: boolean;
  pinned_at?: string | null;
  created_at: string;
  updated_at: string;
}

// ---- Backend logs (/logs page) ----
export interface LogLine {
  seq: number;
  db_id?: number; // server_logs.id; present for DB-persisted lines
  ts: string;
  level: "info" | "warn" | "error";
  tag: string;
  text: string;
}

export type SessionRole = "mainagent" | "planner" | "verifier" | "worker" | "system";
export type SessionStatus =
  | "running"
  | "paused"
  | "done"
  | "negative" // 已测(未发现)：探针发出且有回包、回包明确否定该假设
  | "out-of-scope" // 范围外：超出任务授权范围
  | "blocked"
  | "exhausted"
  | "no_output" // 跑完了却什么都没写回：按未覆盖处理，可重派
  | "pending"
  | "waiting" // 休眠等前置：不可领，前置满足后自动转 open
  | "stopped"
  | "race_lost" // 同组先证者胜出，本条被取消（有产出、有结论）
  | "deleted"
  | "idle"; // 固定槽位空闲：等待下一个意图

// Daily token aggregate bucket (GET /api/tokens/daily).
export interface DailyTokenBucket {
  date: string; // "YYYY-MM-DD"
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

// Per-worker token usage (GET /api/exploration/tokens).
export interface TokenUsage {
  worker: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

export interface SessionTokenUsage {
  session: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

// 结果基线与未结算 run 的累计 usage 来自同一数据库快照。
export interface SessionTokenSnapshot extends SessionTokenUsage {
  last_result_seq: number;
  live?: (TokenTotal & { seq: number }) | null;
}

export interface TokenStatsSnapshot {
  workers: TokenUsage[];
  sessions: SessionTokenSnapshot[];
  total: TokenTotal;
  snapshot_cursor: number;
}

export interface BatchControlItem {
  id: string;
  ok: boolean;
  status?: string;
  queued?: boolean;
  error?: string;
}

// 批量改分类的逐任务结果。失败只可能是任务已被删除，分类本身的写入是原子的。
export interface BatchCategoryItem {
  id: string;
  ok: boolean;
  error?: string;
}

// Whole-task (all agents) token aggregate.
export interface TokenTotal {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

// Global per-profile token spend from the llm_usage ledger (GET /api/tokens/usage).
export interface ProfileUsage {
  profile_name: string;
  calls: number;
  tasks: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

// One (profile, UTC day) token bucket for the dashboard's daily chart (new source).
export interface ProfileDayUsage {
  profile_name: string;
  date: string; // YYYY-MM-DD
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
}

// Aggregate summary across all llm_usage rows (distinct task count without
// double-counting multi-profile tasks).
export interface UsageSummary {
  calls: number;
  tasks: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

// Response of GET /api/tokens/usage — the dashboard's single llm_usage ledger source.
export interface UsageStats {
  by_profile: ProfileUsage[];
  daily: ProfileDayUsage[];
  summary?: UsageSummary;
}

// ---- LLM 成本与价格 ----
export interface LLMOffpeakWindow {
  start: string;
  end: string;
}

export interface LLMPrice {
  model: string;
  input_per_million: number;
  output_per_million: number;
  cache_read_per_million: number;
  cache_write_per_million: number;
  offpeak_windows?: LLMOffpeakWindow[];
  offpeak_timezone?: string;
  offpeak_weekends?: boolean;
  offpeak_cn_holidays?: boolean;
  offpeak_cn_workdays_as_weekend?: boolean;
  offpeak_input_per_million: number;
  offpeak_output_per_million: number;
  offpeak_cache_read_per_million: number;
  offpeak_cache_write_per_million: number;
  updated_at?: string;
}

export interface HolidayCalendarEntry {
  day: string;
  kind: "holiday" | "workday";
  name: string;
  builtin: boolean;
}

export interface CostTotals {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd: number;
  cache_savings_usd: number;
  peak_cost_usd: number;
  offpeak_cost_usd: number;
  unpriced_tokens: number;
}

export interface CostDay {
  date: string;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number;
  unpriced_tokens: number;
}

export interface CostModel {
  model: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cost_usd: number;
  peak_cost_usd: number;
  offpeak_cost_usd: number;
  unpriced_tokens: number;
  priced: boolean;
}

export interface CostProfile {
  profile_name: string;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number;
  unpriced_tokens: number;
}

export interface CostScope extends CostTotals {
  id: number;
  name: string;
  budget_usd: number;
  budget_status: "unset" | "ok" | "warning" | "exceeded" | string;
}

export interface CostBudget {
  scope_type: "company" | "campaign" | string;
  scope_id: number;
  budget_usd: number;
  alert_pct: number;
  updated_at: string;
}

export interface CostSummary {
  days: number;
  daily: CostDay[];
  by_model: CostModel[];
  by_profile: CostProfile[];
  by_company: CostScope[];
  by_campaign: CostScope[];
  total: CostTotals;
  month: CostTotals;
  budget_usd: number;
  alert_pct: number;
  budget_status: "unset" | "ok" | "warning" | "exceeded" | string;
}

// Per-model token usage for one task (GET /api/llm/records/by-model), from the
// always-on llm_usage metering ledger. calls = number of LLM calls on this model.
export interface ModelTokenStat {
  model: string;
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_usd?: number;
  priced?: boolean;
}

export interface Session {
  id: string;
  role: SessionRole;
  title: string;
  status: SessionStatus;
  live: boolean;
  last_activity: string;
  intent_id?: string;
  source_task_id?: string;
  inherited?: boolean;
  seg?: number; // main-agent session: which conversation segment (0 = original)
  slot?: number; // fixed worker slot (worker sessions only)
}

// ---- Security ----
export interface AuditEntry {
  ts: string;
  tool: string;
  action: "allow" | "block";
  reason?: string;
  command?: string;
}

export interface Audit {
  entries?: AuditEntry[];
  attributions?: Record<string, number>;
}

// ---- Traffic ----
export interface TrafficExchange {
  id: string;
  ts: string;
  host: string;
  method: string;
  url: string;
  status: number;
  content_type: string;
  req_len?: number;
  resp_len: number;
  /** complete | partial | legacy；partial = 大正文落盘失败，只剩预览。 */
  req_state?: string;
  resp_state?: string;
  req_stored_len?: number;
  resp_stored_len?: number;
  source?: string;
  is_noise?: boolean;
}

export interface TrafficResp {
  enabled: boolean;
  proxy?: string;
  count?: number; // global total (unfiltered)
  total?: number; // rows matching the current filter (for pagination)
  page?: number;
  size?: number;
  exchanges?: TrafficExchange[];
}

// Full raw request/response of one exchange (lazy-loaded on row select).
export interface TrafficDetail {
  req: string;
  resp: string;
  protobuf_preview?: string;
}

// One distinct recorded host with its exchange count (target picker).
export interface TrafficHost {
  host: string;
  count: number;
}

// ---- App settings (runtime toggles) ----
export interface ProxyEgressResult {
  proxy: string;
  ip?: string;
  leaked?: boolean;
  error?: string;
}

export type ProxyPoolStrategy = "ordered" | "sticky" | "fastest";

export type ProxyErrorKind = "proxy_auth" | "proxy_connect" | "probe_timeout" | "probe_target_http" | "other" | "";

export interface ProxyPoolHealth {
  proxy: string;
  ok: boolean;
  latency_ms?: number;
  avg_latency_ms?: number;
  checked_at?: string;
  error?: string;
  error_kind?: ProxyErrorKind;
  fail_count?: number;
  consecutive_ok?: number;
  pinned?: boolean;
}

export interface ProxyPoolStatusPayload {
  active: string;
  blocked: boolean;
  strategy: ProxyPoolStrategy;
  pinned?: string;
  probing: boolean;
  fail_threshold: number;
  cooldown_remaining_seconds?: number;
  candidates?: ProxyPoolHealth[];
}

export interface ClashEgressStatus {
  configured: boolean;
  auto: boolean;
  group?: string;
  groups?: string[];
  node?: string;
  egress_ip?: string;
  rotated_at?: string;
  last_error?: string;
  last_reason?: string;
  cooldown_seconds: number;
}

export interface ClashRotation {
  group: string;
  from: string;
  to: string;
  egress_ip: string;
  same_ip?: boolean;
}

/** Clash Selector 中的一个可单独切换的安全叶子节点。 */
export interface ClashNodeInfo {
  name: string;
  type?: string;
  region?: string;
  delay_ms?: number;
  current?: boolean;
}

/** 指定节点切换页的完整目录：当前组 + 全部安全叶子节点。 */
export interface ClashNodeCatalog {
  group: string;
  now?: string;
  groups?: string[];
  nodes: ClashNodeInfo[];
}

export type WebSearchProxyMode = "custom" | "egress_pool" | "direct" | "proxy_blocked";

export interface WebSearchStats {
  requests: number;
  cache_hits: number;
  primary_ok: number;
  fallback_ok: number;
  failures: number;
  last_backend?: string;
  last_fallback_from?: string;
  last_error?: string;
  last_at?: string;
}

export interface WebSearchTestResult {
  ok: boolean;
  error?: string;
  count?: number;
  backend?: string;
  fallback_from?: string;
  fallback_reason?: string;
  proxy_mode?: WebSearchProxyMode | string;
  elapsed_ms?: number;
  sample?: {
    title: string;
    url: string;
  };
}

export type SearxngProxyMode = "inherit" | "custom" | "direct";
export type SearxngEnginesPreset = "security" | "default" | "cn_friendly";
export type SearxngLifecycleState = "not_installed" | "installing" | "starting" | "running" | "stopped" | "error";

export interface SearxngManagedConfig {
  enabled: boolean;
  port: number;
  proxy_mode: SearxngProxyMode;
  custom_proxy: string;
  engines_preset: SearxngEnginesPreset;
  repo_url: string;
  pypi_index: string;
  install_proxy: string;
  auto_switch: boolean;
}

export interface SearxngStatus {
  mode: "host_venv" | "compose";
  state: SearxngLifecycleState;
  installed: boolean;
  running: boolean;
  healthy: boolean;
  pid?: number;
  url: string;
  python_bin?: string;
  python_version?: string;
  effective_proxy?: string;
  install_step?: string;
  last_error?: string;
  install_log_tail?: string;
  log_tail?: string;
  data_dir?: string;
  active_in_search: boolean;
  config: SearxngManagedConfig;
}

export interface Settings {
  traffic_capture: boolean;
  agent_traffic_binding: boolean; // Agent 自动绑定流量证据，默认关闭；不影响人工绑定
  agent_loot_exec: boolean; // 战果直接执行（loot_exec）：用登记过的凭据连目标，默认关闭
  agent_auto_retest: boolean; // 自动复测：每条新漏洞启动一次独立复测会话，默认关闭（有 LLM 开销）
  /** 新 high/critical finding 后给 planner 的非强制「评估下一跳」提醒，默认开。 */
  attack_chain_continuation?: boolean;
  /** 自动打法指纹验证全局开关（默认开）：关闭后不再自动创建/派发验证意图。 */
  playbook_auto_validation_enabled?: boolean;
  /** 已确认但无详细报告的 finding 由 reporter 补写，默认关（有 LLM 开销）。 */
  empty_report_patrol?: boolean;
  /** 压缩摘要使用的独立 LLM 配置 id；0/未设为跟随任务链/角色绑定。 */
  compactor_llm_profile_id?: number;
  /** 异步快模型观察者 Projector（复用压缩摘要模型，默认关；0-Token 确定性 Observer 常开）。 */
  observer_projector_llm_enabled?: boolean;
  /** 漏洞复测三要素独立证伪门禁（warn=默认告警放行并标记 partial_warn，block=缺项拒收）。 */
  retest_triad_gate_mode?: "warn" | "block";
  /** 敌对目标/反制陷阱自动冻结（默认关：仅实时广播兄弟 Worker 并落黑板；开启后触发即暂停任务）。 */
  hostile_target_auto_freeze?: boolean;
  /** 客观停滞自动止损（默认关：仅写带前提的 Dead-End 与分叉建议，不强杀 Worker；开启后在多次纠偏零进展且无在跑长任务时自动止损）。 */
  stagnation_auto_conclude?: boolean;
  /** Planner 持续偏航 / 长期零产出自动清空旧上下文（默认关；开启后才自动清空）。 */
  planner_auto_context_reset?: boolean;
  /** 凭据明文保真：节点接口/战果台账直接带 secret（默认开）。 */
  credential_plaintext_fidelity?: boolean;
  oast_enabled: boolean; // 带外确认（OAST）总开关，默认关闭
  oast_token_set: boolean; // OAST 服务 token 是否已配置（值不回显）
  oast_subdomain?: string; // 从 JWT 解码出的回调子域（只读，不含 token）
  oast_token_expires_at?: string; // 从 JWT 解码出的会话过期时间（RFC3339，只读）
  oast_token?: string; // 只写：仅在 PUT 时用于保存/清除 token
  oast_domain: string; // OAST 服务域名（默认 requestrepo.com）
  oast_nuclei_server: string; // nuclei 使用的 interactsh 服务器（默认 oast.fun）
  opsec_noise_level: string; // 噪声档位：normal（默认）| quiet（追加潜行纪律）
  /** 证据质量闸：off | warn（默认，只告警）| block（critical/high 关键证据不通过则拒收）。 */
  finding_evidence_verify?: "off" | "warn" | "block";
  llm_record_mode?: "off" | "errors" | "full";
  llm_record: boolean; // LLM 录制开关（默认关）；关闭时不记录任何 LLM 调用
  // Web search. brave_key_set / tavily_key_set reflect whether a key is stored
  // (the values are never returned). On PUT, send the corresponding field to set/clear.
  web_search_enabled: boolean;
  web_search_backend: string; // "ddgs" | "brave-html" | "searxng" | "brave-free" | "tavily" | "deepseek" | "opencode" | "commandcode"
  brave_key_set: boolean;
  tavily_key_set: boolean;
  // write-only: only sent on PUT to store/clear the key.
  brave_search_api_key?: string;
  tavily_search_api_key?: string;
  // 独立出口代理(http/https/socks5)，用于访问搜索端点；与记录流量的 MITM 代理无关。空=直连或跟随平台出口代理池。
  web_search_proxy?: string;
  web_search_searxng_url?: string;
  web_search_proxy_mode?: WebSearchProxyMode;
  web_search_stats?: WebSearchStats;
  // 全局出口代理（兼容旧字段：代理池第一项）。空=未配置。
  global_proxy?: string;
  // 代理池：每行一个 http/https/socks5 URL（Clash 混合端口即可）。配了候选时若全部不可用，
  // 出口会被阻断而不是直连（不泄漏真实 IP）。
  global_proxy_pool?: string;
  proxy_health_url?: string;
  proxy_health_timeout_seconds?: number;
  proxy_health_interval_seconds?: number;
  proxy_fail_threshold?: number;
  proxy_switch_cooldown_seconds?: number;
  proxy_strategy?: ProxyPoolStrategy;
  // 运行时状态（只读）。
  proxy_active?: string;
  proxy_blocked?: boolean;
  proxy_pinned?: string;
  proxy_probing?: boolean;
  proxy_status?: ProxyPoolHealth[];
  proxy_egress_ip_url?: string;
  // Clash 出口切换：secret 只写不回显（clash_api_secret_set 表示是否已配置）。
  clash_api_url?: string;
  clash_api_secret_set?: boolean;
  clash_api_secret?: string;
  clash_proxy_group?: string;
  clash_proxy_groups?: string;
  clash_task_endpoints?: string;
  clash_auto_rotate?: boolean;
  clash_rotate_cooldown_seconds?: number;
  clash_status?: ClashEgressStatus;
  // ---- P21 / E2 情报源（FOFA / Quake / Hunter / Shodan / crt.sh）----
  // key 与 web search 同款：只写不读，读侧只给 *_key_set 布尔。
  fofa_key_set?: boolean;
  fofa_key?: string; // write-only：PUT 时传，"" = 清空（legacy 单账号）
  fofa_accounts?: FofaAccountView[]; // 多账号（优先于 legacy 单账号字段）
  fofa_email?: string; // FOFA 老账号需要；新账号留空
  fofa_base_url?: string; // 空 = 官方端点；企业版/自建可改
  fofa_proxy?: string; // 独立出口；空 = 跟随全局代理
  quake_key_set?: boolean;
  quake_key?: string; // write-only：360 Quake X-QuakeToken
  quake_base_url?: string;
  quake_proxy?: string;
  hunter_key_set?: boolean;
  hunter_key?: string; // write-only：奇安信 Hunter api-key
  hunter_base_url?: string;
  hunter_proxy?: string;
  shodan_key_set?: boolean;
  shodan_key?: string; // write-only：Shodan API key
  shodan_base_url?: string;
  shodan_proxy?: string;
  crtsh_base_url?: string; // 免 Key 被动证书透明度子域查询
  crtsh_proxy?: string;
  intel_providers?: IntelProviderSummary[]; // 只读回显：各源就绪状态
  intel_daily_quota?: number; // 平台侧每日调用上限；0 = 不限
  intel_used_today?: number; // 只读回显：今日已用次数
  // ---- P24 执行资源限额（0 = 该轴不限）与外部 MCP 守卫 ----
  exec_cpu_seconds?: number;
  // P28 存储清理：每个分类的保留天数（0/未设 = 不清理）。
  storage_retention_tasks_days?: number;
  storage_retention_sessions_days?: number;
  storage_retention_drafts_days?: number;
  storage_retention_transcripts_days?: number;
  storage_retention_noa_days?: number;
  storage_retention_binary_days?: number;
  storage_retention_llm_usage_days?: number;
  storage_retention_activity_days?: number;
  storage_retention_server_logs_days?: number;
  storage_retention_llm_records_days?: number;
  storage_retention_llm_record_bodies_days?: number;
  storage_retention_traffic_days?: number;
  storage_retention_tool_executions_days?: number;
  storage_retention_credential_attempts_days?: number;
  storage_retention_notify_events_days?: number;
  storage_retention_conversation_activity_days?: number;
  storage_retention_intercept_pending_days?: number;
  storage_retention_audit_events_days?: number;
  storage_retention_blackboard_events_days?: number;
  storage_retention_blackboard_operations_days?: number;
  storage_retention_task_timeout_events_days?: number;
  storage_retention_aggregate_requests_days?: number;
  storage_retention_side_question_sessions_days?: number;
  storage_retention_content_artifacts_days?: number;
  // 自更新用的 GitHub token（私有发布源）：只回布尔"是否已配"，值不回显。
  update_token_set?: boolean;
  update_github_token?: string;
  exec_memory_mb?: number;
  exec_max_procs?: number;
  exec_max_active?: number;
  /** 单条托管执行的最大存活分钟数（默认 120，0 = 不限）。超龄执行会被回收。 */
  exec_max_age_minutes?: number;
  mcp_max_concurrent_per_server?: number;
  mcp_breaker_threshold?: number;
  mcp_breaker_cooldown_sec?: number;
  python_interpreter?: string; // 自定义脚本工具的 python 解释器路径(空=运行时检测)
  log_level: "debug" | "info" | "warn" | "error"; // 日志页/DB/SSE 的最低级别（热切换）
  workers?: number; // 并发工作 agent 数(默认3)；对之后启动的任务生效
  // 任务级 token 预算(输入+输出合计)：到 70/85/95% 各向 planner 投递一次收敛提示，
  // 100% 时任务进入收尾(停派新意图 → drain → 终局报告)。0 或空 = 关闭。
  task_token_budget?: number;
  /** 预算耗尽时是否暂停任务；false(默认)=仅告警继续。 */
  task_token_budget_pause?: boolean;
  llm_monthly_budget_usd?: number;
  llm_budget_alert_pct?: number;
  planner_bounded_view?: boolean;
  // 任务并发上限:同时「运行中」的任务数上限。关闭=不限;开启后新建任务超限则排队,有空位自动启动。
  task_concurrency_enabled?: boolean; // 默认 false
  task_concurrency_limit?: number; // 开启后默认 5
  // LLM 轮询(故障转移)。默认关；开启后「未指定模型」的 agent 在当前配置不可用
  // （余额不足/key 失效/限流/服务异常）时自动切到下一个配置。
  llm_pool_enabled?: boolean; // 默认 false
  // 绑定了指定配置的 agent/任务失败时是否也回落到轮询链。默认 false = 绑定即独占。
  llm_pool_bind_fallback?: boolean;
  // 操作约束注入范围(默认都开):把任务的 allow/deny 约束拼进对应 agent 的系统提示。
  constraints_inject_planner?: boolean;
  constraints_inject_worker?: boolean;
  // 实验功能:noa 模型驱动上下文压缩(默认关)。开启后平台接入的四类 agent(planner/
  // worker/主 agent/对话)由 noa 接管上下文压缩,取代内置 compaction;每 run 读一次,对
  // 之后启动的 run 生效。
  noa_compaction?: boolean;
  // 授权范围（RoE）：空间门模式 + 作业时间窗（空 = 不限时）。
  // intercept_scope_mode 回的是**生效值**（env 优先于 setting）；intercept_scope_mode_env
  // 说明 env 是否把它压住了——页面据此提示，否则用户改了没反应会莫名其妙。
  intercept_scope_mode?: string;
  intercept_scope_mode_env?: boolean;
  intercept_scope_hours?: string;
  // 作业时间窗的时区（IANA 名；空 = 跟随平台所在机器）。
  intercept_scope_hours_tz?: string;
  // 后端进程当前本地时间与时区名（只读，页面据此提示窗口按哪个时区生效）。
  server_local_time?: string;
  server_local_zone?: string;
  /** 面向目标的产物语言（P41）：zh 默认不约束 / en 一律 ASCII 英文。与界面语言无关。 */
  artifact_language?: "zh" | "en";
  /**
   * 凭据尝试预算（P43）：窗口（30 分钟）内对同一 (目标, 账号) 允许的尝试次数，0 = 不限。
   * 超预算后按 credential_attempt_budget_action 处置。回的是**生效值**（缺省 3）。
   *
   * 它保护的是**客户的账号**：域账号被锁会让业务中断，与内置规则拒 rm -rf / DROP TABLE
   * 同属"别把目标搞坏"。计的是**尝试次数**不是失败次数——shell 层分不出成败，宁可多问一句。
   */
  credential_attempt_budget?: number;
  /** 超预算后的裁决：allow / ask（默认）/ deny。 */
  credential_attempt_budget_action?: "allow" | "ask" | "deny";
  /** 界面显示名（P42）：空 = 内置 "BLADE"。只覆盖运行时标题；静态 HTML 的 title 是构建期常量。 */
  site_name?: string;
  /** 新会话自动标题（默认关）：首条消息落地后异步生成短标题，用户手动改名后不再覆盖。 */
  chat_auto_title?: boolean;
  /** 允许跨源访问 API 的来源白名单（P42，逗号分隔；空 = 不发 CORS 头）。"*" 才是全开放。 */
  cors_allowed_origins?: string;
  /** P14 领域压缩模板的 DB 覆盖（只读回显；设置页不暴露，写入走 API/DB）。空 = 用内置 7 段模板。 */
  compaction_prompt?: string;
  // ---- 漏洞 IM 推送（渠道本身是独立资源，见 /api/notify/*，这里只有三项全局配置）----
  notify_enabled?: boolean; // 推送总开关，默认开；用于维护期一键止血
  notify_public_base_url?: string; // 漏洞详情回链的外部访问地址；空=消息不带回链
  notify_digest_interval_min?: number; // 汇总模式周期（分钟），默认 30
}

// ---- 漏洞 IM 推送 ----

// NotificationFilter 是渠道的过滤条件，字段全部可选，缺省即不过滤。
// 后端对所有字段都不加校验：配置畸形时按「命中」处理（宁可多推不可漏推）。
export interface NotificationFilter {
  min_severity?: string; // "" | low | medium | high | critical
  task_ids?: number[]; // 空=不限；非空则要求与漏洞所属任务有交集
  asset_ids?: number[]; // 空=不限；非空则要求与漏洞锚定资产有交集
  vulnclass_include?: string[]; // 空=全收；非空则要求漏洞类型命中任一关键词（大小写不敏感子串）
  vulnclass_exclude?: string[]; // 命中任一关键词即排除（排除优先于包含）
  on_status_change?: boolean; // 是否也接收漏洞处置状态变更事件
}

// NotificationChannel 是一个渠道实例。config 的字段随 kind 而异，
// 且凭据字段在读取时被替换成 "__masked__" 开头的掩码值——原样回传即表示「不改」。
export interface NotificationChannel {
  id: number;
  name: string;
  kind: string;
  enabled: boolean;
  mode: "realtime" | "digest";
  config: Record<string, unknown>;
  filter: NotificationFilter;
  rate_per_min: number;
  created_at: string;
  updated_at: string;
  // secret_keys 由后端按渠道类型给出，前端据此渲染密码框与「留空即不改」提示，
  // 不硬编码任何渠道知识。
  secret_keys: string[];
}

// NotificationKind 是 /api/notify/meta 返回的渠道类型元数据。
export interface NotificationKind {
  kind: string;
  default_rate_per_min: number;
  secret_keys: string[];
}

export interface NotificationMeta {
  kinds: NotificationKind[];
  enabled: boolean;
  public_base_url: string;
  digest_interval_min: string;
  defaults: { digest_interval_min: number };
  stats: {
    channels: number;
    channels_on: number;
    pending: number;
    failed: number;
    sent_today: number;
    backlog_age_ms: number;
  };
}

// NotificationDelivery 是一条投递记录，用于投递历史与失败重发。
export interface NotificationDelivery {
  id: number;
  finding_id: string;
  event_kind: string; // finding_created | finding_status_changed
  channel_id: number;
  channel_name: string;
  channel_kind: string;
  state: "pending" | "sending" | "sent" | "failed" | "skipped";
  attempts: number;
  last_error: string;
  batch_id?: number;
  created_at: string;
  sent_at?: string;
  next_attempt_at: string;
  title: string;
  severity: string;
}

// ---- API 令牌与审计 ----
export interface APIToken {
  id: number;
  name: string;
  scopes: string;
  created_at: string;
  last_used_at?: string;
  revoked_at?: string;
}

export interface AuditEvent {
  id: number;
  actor: string;
  method: string;
  path: string;
  status: number;
  ip: string;
  user_agent: string;
  created_at: string;
}

// ---- 公司 360 ----
export interface CompanyOverviewTask {
  id: string;
  name?: string;
  description?: string;
  status: TaskStatus | string;
  findings: number;
  footholds: number;
  credentials: number;
  detections: number;
}

export interface CompanyFindingsSummary {
  total: number;
  critical: number;
  high: number;
  medium: number;
  low: number;
}

export interface CompanyCVEMatch extends CVE {
  score: number;
  match_reasons: string[];
  version_match: string;
  asset_version?: string;
  matched_product?: string;
  asset_id?: number;
  asset_label?: string;
}

export interface CompanyPlaybookMatch extends Playbook {
  score: number;
}

export interface CompanyActivity {
  id: number;
  kind: string;
  tool?: string;
  summary: string;
  task_id: number;
  task_name?: string;
  worker?: string;
  created_at: string;
}

export interface CompanyOverview {
  company: Company;
  scope: ScopeRow[];
  asset_counts: Record<string, number>;
  asset_total: number;
  tasks: CompanyOverviewTask[];
  findings: CompanyFindingsSummary;
  recent_findings: Finding[];
  loot_by_kind: Record<string, number>;
  loot_total: number;
  credential_attempts: number;
  knowledge: CompanyKnowledge[];
  deliverables: Deliverable[];
  cves: CompanyCVEMatch[];
  playbooks: CompanyPlaybookMatch[];
  activity: CompanyActivity[];
}

// ---- 交付物台账 ----
export interface Deliverable {
  id: number;
  name: string;
  kind: string;
  task_id?: number;
  company_id?: number;
  campaign_id?: number;
  status: "draft" | "accepted" | string;
  latest_version: number;
  latest_sha256?: string;
  acceptance_count: number;
  created_at: string;
  updated_at: string;
}

export interface DeliverableVersion {
  id: number;
  deliverable_id: number;
  version: number;
  report_md?: string;
  sha256: string;
  note: string;
  created_by: string;
  created_at: string;
}

export interface DeliverableAcceptance {
  id: number;
  deliverable_id: number;
  version_id: number;
  version: number;
  accepted_by: string;
  note: string;
  accepted_at: string;
}

export interface DeliverableDetail {
  deliverable: Deliverable;
  versions: DeliverableVersion[];
  acceptances: DeliverableAcceptance[];
}

// ---- 站内收件箱 ----
export interface InboxItem {
  id: string;
  kind: "approval" | "task" | "schedule" | "finding" | string;
  title: string;
  subtitle?: string;
  url: string;
  severity?: string;
  created_at: string;
}

export interface InboxPage {
  items: InboxItem[];
  unread: number;
  read_at?: string;
}

// ---- LLM config ----
// 供应商额度快照（只读展示；不参与路由）。
export interface LLMQuotaWindow {
  key: string;
  label: string;
  utilization: number;
  resets_at?: string;
}

export interface LLMQuotaBalance {
  remaining?: number;
  used?: number;
  total?: number;
  unit?: string;
}

export interface LLMQuotaSnapshot {
  plan?: string;
  windows?: LLMQuotaWindow[];
  balance?: LLMQuotaBalance;
}

export interface LLMQuotaView {
  profile_id: string;
  name: string;
  template?: string;
  template_label?: string;
  supported: boolean;
  snapshot?: LLMQuotaSnapshot;
  checked_at?: string;
  last_error?: string;
  local_5h_tokens: number;
  local_7d_tokens: number;
}

export interface LLMQuotaTemplateMeta {
  id: string;
  label: string;
  auto_detect: boolean;
  show_balance: boolean;
}

// per-(Agent, LLM 配置) 思考强度覆盖：override → profile → 未设置。
export interface AgentEffortProfile {
  profile_id: string;
  name: string;
  format: string;
  model: string;
  is_default: boolean;
  has_key: boolean;
  profile_effort: string;
  effort: string;
  source: "override" | "profile" | "unset" | string;
  updated_at?: string;
}

export interface AgentEffortOverrides {
  agent_key: string;
  overrides: { profile_id: string; reasoning_effort: string; updated_at?: string }[];
  profiles: AgentEffortProfile[];
}

// 厂商预设（只读知识层）：新建配置时预填协议/地址/会话头/思考参数。
export interface LLMPresetModel {
  id: string;
  context_k?: number;
  reasoning?: boolean;
  max_tokens?: number;
  max_tokens_field?: string;
  thinking_type?: string;
  reasoning_effort?: string;
}

export interface LLMPreset {
  id: string;
  name: string;
  category: "official" | "aggregate" | "local" | "custom" | string;
  format: "anthropic" | "openai" | "openai-responses";
  base_url: string;
  auth_note?: string;
  note?: string;
  models?: LLMPresetModel[];
  session_header_key?: string;
  user_agent?: string;
  max_tokens_field?: string;
  max_tokens?: number;
  thinking_type?: string;
  reasoning_effort?: string;
}

// 按模型名推断的保守元数据；只用于预填空白字段，不覆盖用户手改。
export interface LLMModelMeta {
  model: string;
  source: "meta" | "preset" | "name" | "none" | string;
  context_k?: number;
  reasoning?: boolean;
  max_tokens?: number;
  max_tokens_field?: string;
  thinking_type?: string;
  reasoning_effort?: string;
}

// 只读 LLM 路由投影（不返回 Key/Base URL/代理）。
export interface LLMRouteProfile {
  id: string;
  name: string;
  format: string;
  model: string;
  priority: number;
  pool_exclude: boolean;
  has_key: boolean;
  availability: "ok" | "missing_key" | "invalid_config" | string;
  availability_reason?: string;
  effort?: string;
  effort_source?: string;
}

export interface LLMRouteLayer {
  layer: "compactor_pin" | "agent_binding" | "task_chain" | "global_profile" | "environment" | string;
  applies_to?: string;
  hit: boolean;
  profile?: LLMRouteProfile;
  reason?: string;
}

export interface LLMRouteChainEntry {
  profile_id: string;
  position: number;
  status: string;
  is_cursor: boolean;
  last_error?: string;
  exhausted_at?: string;
  profile?: LLMRouteProfile;
}

export interface LLMRouteRole {
  agent_key: string;
  name?: string;
  role?: string;
  enabled: boolean;
  source: string;
  available: boolean;
  availability?: string;
  reason?: string;
  profile_id?: string;
  profile_name?: string;
  format?: string;
  model?: string;
  effort?: string;
  effort_source?: string;
}

export interface LLMRouteLastUsed {
  worker: string;
  profile_name?: string;
  model?: string;
  status?: string;
  at: string;
}

export interface LLMRouteTransition {
  id: number;
  kind: string;
  worker?: string;
  summary?: string;
  created_at: string;
}

export interface AgentLLMRoute {
  scope: "task" | "static";
  agent_key: string;
  task?: {
    id: string;
    name?: string;
    status?: string;
    created_at?: string;
    failover_state?: string;
    failover_reason?: string;
  };
  precedence: LLMRouteLayer[];
  roles: LLMRouteRole[];
  chain?: LLMRouteChainEntry[];
  active_profile_id?: string;
  last_used?: LLMRouteLastUsed;
  transitions?: LLMRouteTransition[];
  pool: LLMPoolStatus;
  policy: {
    advance_rule: string;
    does_not_advance: string;
    same_provider_retry: string;
    pool_selection: string;
  };
  notes?: string[];
}

export interface LLMProfile {
  id: string;
  name: string;
  format: "openai" | "anthropic" | "openai-responses";
  base_url?: string;
  proxy?: string;
  model: string;
  api_key_hint?: string;
  rate_per_second: number;
  rate_per_minute: number;
  context_window_k?: number;
  // 思考开关(thinking.type): ""=不发送(默认) | "disabled"=关闭 | "enabled"=开启 | "adaptive"=自适应(anthropic)
  thinking_type?: string;
  // Anthropic enabled 模式下可选 thinking.budget_tokens（0=不发送）
  thinking_budget_tokens?: number;
  // 思考强度: ""=不发送(默认) | "none"/"minimal"/"low"/"medium"/"high"/"xhigh"/"max"
  reasoning_effort?: string;
  is_default: boolean;
  // 轮询顺位：越大越先被选中。激活配置恒为链首，与本值无关。
  priority?: number;
  // true = 不作为故障转移目标（仍可被 agent/任务显式绑定使用）。
  pool_exclude?: boolean;
  // true（默认）= 流式(SSE) | false = 真·非流式(stream:false，一次性返回)。
  streaming?: boolean;
  // 单次回复的输出上限(token)。0 = 不发送该字段，由服务端默认值决定。
  // 注意与 context_window_k 区分：后者是模型总容量，只在本地用于压缩阈值。
  max_tokens?: number;
  // 上限用哪个请求字段名，仅 format="openai" 有意义：
  // ""=max_tokens(默认) | "max_completion_tokens"(OpenAI 推理模型只认它)
  max_tokens_field?: string;
  // 自定义会话头名：非空时每次请求带该 HTTP 头，头值=当前会话/意图的 session id。
  // ""=不发送。用于按 session-id 头做提示缓存/粘性路由的网关。
  session_header_key?: string;
  // 固定附加到每个 LLM 请求的自定义头（如 User-Agent）。空对象/缺省=不附加。
  custom_headers?: Record<string, string>;
  // Anthropic 兼容与滚动缓存断点开关（仅 format="anthropic"）：
  input_tokens_includes_cache?: boolean;
  preserve_thinking_blocks?: boolean;
  cache_breakpoints?: string;
  cache_ttl?: string;
  // OpenAI Prompt Cache 保留策略（仅 openai / openai-responses）：
  prompt_cache_retention?: string;
  // Route A 能力档位护栏：flagship | verify | fast
  model_tier?: "flagship" | "verify" | "fast" | string;
  // 本配置对重试的覆盖（建连/空响应/同 provider 安全窗口）。留空/全 0 = 跟随全局策略。
  retry?: LLMRetryOverride;
}

// ---- LLM 重试策略 ----
// 一层重试的两个旋钮。两者都是「0 = 未配置」：
//   attempts    0=用默认次数 | -1=关闭该层重试 | >0=重试次数
//   interval_ms 0=用默认的指数退避 | >0=改用这个固定毫秒间隔
export interface LLMRetryRule {
  attempts: number;
  interval_ms: number;
}

// 单个 LLM 配置能覆盖的三层（都是「跟着端点走」的重试）。
export interface LLMRetryOverride {
  connect: LLMRetryRule; // 建连重试：连接重置/超时/429/5xx，流开始前
  empty: LLMRetryRule; // 空响应重试：完成但没有任何内容（仅 openai 格式）
  stream: LLMRetryRule; // 同 provider 安全窗口重试：未交付输出前的断流重放
}

// 全局策略 = 上面三层的默认值 + 两层只有全局的：
//   breaker 轮询熔断（attempts=连续几次瞬时失败熔断，interval_ms=固定冷却时长）
//   intent  意图重跑（worker 以 model_error 收场后整条意图重跑）
export interface LLMRetryPolicy extends LLMRetryOverride {
  breaker: LLMRetryRule;
  intent: LLMRetryRule;
}

// ---- LLM 轮询（故障转移）----
// 一个配置在轮询链中的位置与健康状态。state:
//   ok        正常
//   degraded  有连续失败但未达熔断阈值
//   half_open 冷却窗口已到期，等待单飞探活
//   tripped   已熔断，冷却期内被跳过（cooldown_secs 为剩余秒数）
export interface LLMPoolMember {
  profile_id: string;
  name: string;
  model: string;
  format: string;
  priority: number;
  active: boolean; // 是否为当前激活配置（恒为链首）
  excluded: boolean; // pool_exclude：不参与轮询
  state: "ok" | "degraded" | "half_open" | "tripped";
  half_open?: boolean;
  sticky_sessions?: number;
  fails: number;
  trips: number;
  cooldown_secs: number;
  last_error?: string;
  last_at?: string;
}

export interface LLMPoolPolicySummary {
  soft_trip: number;
  cooldown_secs: number[];
  fixed_cooldown?: boolean;
}

export interface LLMPoolChainTestResult {
  profile_id: string;
  name: string;
  model: string;
  format: string;
  order: number;
  active: boolean;
  ok: boolean;
  latency_ms?: number;
  reply?: string;
  error?: string;
}

export interface LLMPoolStatus {
  enabled: boolean;
  bind_fallback: boolean;
  policy?: LLMPoolPolicySummary;
  chain: LLMPoolMember[];
}

// ---- Agents ----
export interface Agent {
  id: string;
  key: string; // 内置为 goals/planner/mainagent/worker；自定义为用户自定 key
  name: string;
  description?: string;
  role: string;
  builtin: boolean;
  enabled: boolean;
  llm_profile_id?: number | null; // 绑定的 LLM 配置；null/absent = 跟随任务/会话/全局
  max_turns?: number; // 0 = 无限制
  run_seconds?: number; // worker 单次运行墙钟上限(秒)；0 = 无限制
  web_search?: boolean; // 是否启用网络搜索(受系统全局开关门控)
  interactive_shell?: boolean; // 是否启用交互式 shell(持久 PTY 会话工具族)
  // P3 触发后处理策略(仅自定义 agent 有意义)
  trigger_run_mode?: "serial" | "parallel"; // 串行排队 / 每次触发各自并发一个会话
  trigger_merge_mode?: "by_task" | "all" | "none"; // 仅 serial：同任务合并 / 全部合并 / 不合并
  trigger_max_parallel?: number; // 仅 parallel：每 agent 并发上限；0=不限
  // 绑定数量(仅列表接口返回)：可见 MCP / 可见 Skill / 绑定工具
  mcp_count?: number;
  skill_count?: number;
  tool_count?: number;
}

export interface PromptVar {
  name: string;
  description: string;
  example: string;
  source: "exploration" | "runtime" | "distilled";
}

export interface PromptVersion {
  version: number;
  ts: string;
  note: string;
  template_text: string;
  append_text?: string;
  origin?: "system" | "user";
}

export interface AgentDetail {
  agent: Agent;
  prompt: string;
  prompt_append?: string;
  prompt_managed?: boolean;
  variables: PromptVar[];
  versions: PromptVersion[];
  visibility: { mcp: number[]; skill: string[]; skill_always?: string[] };
  // 可绑定的 LLM 配置候选(供「默认模型」下拉)；当前绑定见 agent.llm_profile_id
  llm_profiles?: { id: number; name: string; model: string; is_default: boolean }[];
  wrapup_prompt?: string; // 已保存的收尾提示词(空=用内置默认)
  wrapup_default?: string; // 内置默认收尾提示词(占位/恢复默认)
  wrapup_max_turns?: number; // 已保存的收尾轮数(0=用内置默认)
  wrapup_max_turns_default?: number; // 内置默认收尾轮数(供 "0=默认N" 提示)
  // 任务级超时收尾词(仅 worker/planner，task_timeout_wrapup_supported=true 时才显示该分区)
  task_timeout_wrapup_supported?: boolean;
  task_timeout_wrapup_prompt?: string;
  task_timeout_wrapup_default?: string;
  task_timeout_wrapup_max_turns?: number;
  task_timeout_wrapup_max_turns_default?: number;
}

// ---- MCP ----
export interface MCPServer {
  id: number;
  name: string;
  transport: "stdio" | "http" | "sse";
  command?: string;
  args: string[];
  env: Record<string, string>;
  url?: string;
  enabled: boolean;
  insecure?: boolean; // http: skip TLS cert verification (self-signed servers)
  tools?: string[]; // mcp_tools_cache (names only, for the count)
  tools_disabled?: number; // P25：其中被工具级开关关掉的数量
}

/** P24：外部 MCP 的并发/熔断快照（mcphttp 按 server 名维护）。 */
export interface MCPGuardStatus {
  server: string;
  max_concurrent: number; // 0 = 不限
  inflight: number;
  consecutive_failures: number;
  open: boolean;
  open_remaining_sec?: number;
  last_error?: string;
}

export interface MCPTool {
  name: string;
  description: string;
  /** P25 工具级开关：false = 该工具不注入任何 Agent 的工具面（全局）。 */
  enabled: boolean;
  /** 发现时缓存的 inputSchema（JSON Schema 子集），右栏工具行展开参数表用。 */
  schema?: MCPToolSchema;
}

export interface MCPToolSchema {
  type?: string;
  properties?: Record<string, MCPToolSchemaProp>;
  required?: string[];
}

export interface SaveMCPResult {
  id: number;
  tool_count?: number;
  discovery_error?: string;
}

export interface MCPTestResult {
  ok: boolean;
  tool_count?: number;
  sample_tools?: string[];
  error?: string;
  hint?: string;
  elapsed_ms?: number;
}

export interface MCPToolSchemaProp {
  type?: string;
  description?: string;
  enum?: unknown[];
  items?: MCPToolSchema;
}

// ---- Skills ----
// Fields align with the agentskills.io open specification.
// description covers both "what the skill does" and "when to use it".
export interface SkillItem {
  name: string; // unique key = directory name
  description?: string; // required per spec; covers what + when to use
  license?: string; // optional: SPDX identifier or free text
  compatibility?: string; // optional: environment requirements
  mcps?: string[]; // MCP server names this skill unlocks on load
  files: string[]; // files in the skill directory
  // 调用统计（skill_usage 账本）。从未被调用过的 skill：calls=0、last_used 缺省。
  calls: number;
  tasks: number; // 加载过它的任务数（chat 会话不计入）
  usage_agents: string[]; // 加载过它的 agent key
  last_used?: string;
  /** 前导块不合法（元数据改动会被拒，见后端 skill_frontmatter.go）。 */
  meta_error?: string;
  /** 清单问题（缺 name/description 之类）。 */
  meta_warning?: string;
}

// ---- P28：FOFA 检索与存储清理 ----

/** 情报源返回的一条资产（与后端 intel.Asset 对齐；extra 装请求的其余字段）。 */
export interface IntelAsset {
  host?: string;
  ip?: string;
  port?: number;
  protocol?: string;
  domain?: string;
  title?: string;
  server?: string;
  icp?: string;
  extra?: Record<string, string>;
}

export interface IntelSearchResult {
  provider: string;
  expr: string;
  fields: string[];
  total: number;
  returned: number;
  assets: IntelAsset[];
  spool?: string;
  used_today: number;
  daily_quota: number;
  note?: string;
}

/** 存储体检里的一条可删单元。 */
export interface StorageUnit {
  name: string;
  path: string;
  bytes: number;
  mod_time: string;
  protected?: string;
}

export interface StorageCategoryReport {
  key: string;
  label: string;
  stats_only?: string;
  retention_days: number;
  units: number;
  bytes: number;
  expired_units: number;
  expired_bytes: number;
  protected_units: number;
  items?: StorageUnit[];
}

export interface StorageReport {
  dir: string;
  disk_total: number;
  disk_free: number;
  scanned_at: string;
  categories: StorageCategoryReport[];
}

export interface StorageCleanResult {
  deleted: { category: string; name: string; bytes: number; mod_time: string }[];
  deleted_bytes: number;
  failures: string[];
  report: StorageReport;
  last_clean: Record<string, unknown>;
}

export interface StorageTaskItem {
  task_id: string;
  name: string;
  status: string;
  exploration_id: number;
  orphan: boolean;
  active_running: boolean;
  files_bytes: number;
  files_units: number;
  transcripts_bytes: number;
  transcripts_count: number;
  noa_bytes?: number;
  noa_count?: number;
  activity_rows: number;
  activity_bytes: number;
  side_question_rows: number;
  side_question_bytes: number;
  llm_record_rows: number;
  llm_record_bytes: number;
  llm_record_body_rows: number;
  llm_record_body_bytes: number;
  llm_usage_rows: number;
  llm_usage_bytes: number;
  tool_execution_rows: number;
  tool_execution_bytes: number;
  blackboard_log_rows: number;
  blackboard_log_bytes: number;
  content_artifact_rows?: number;
  content_artifact_bytes?: number;
  total_bytes: number;
  updated_at: string;
}

export interface StorageTasksReport {
  scanned_at: string;
  total_bytes: number;
  orphan_bytes: number;
  tasks: StorageTaskItem[];
}

export interface StorageTaskCleanResult {
  cleaned: {
    task_id: string;
    freed_bytes: number;
    files_removed?: boolean;
    transcripts_removed?: number;
    db_rows_deleted?: number;
  }[];
  freed_bytes: number;
  failures: string[];
  tasks_report?: StorageTasksReport;
  global_report?: StorageReport;
}

// SkillCall 是一次 Skill() 调用（单个 skill 的最近调用列表）。
export interface SkillCall {
  ts: string;
  agent_key: string;
  task_id: number; // 0 = 非任务场景（对话会话）
  session_id: string;
  args_len: number;
}

// MissingSkill 是被点名但不存在的 skill —— "想用但没有"的缺口。
export interface MissingSkill {
  skill: string;
  calls: number;
  agents: string[];
  last_used?: string;
}

// ---- Tools (内置工具目录) ----
// key + handler live in Go; only these fields are page-editable. system tools lock
// the key and the parameter *structure* (name/type/required) — the per-param
// description/default and the agent binding are what move.
export interface Tool {
  key: string;
  system: boolean;
  description: string;
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  schema: Record<string, any>; // full JSON-Schema (object with properties)
  agents: string[]; // bound agent keys
  enabled: boolean;
  kind?: "builtin" | "shell" | "command" | "script" | "http"; // 自定义工具类型
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  exec?: Record<string, any>; // 自定义工具执行规格(kind!=builtin)
  deferred?: boolean; // schema 延迟(SearchExtraTools/ExecuteExtraTool)
  calls?: number; // persistent runtime invocation count (older APIs may omit it)
}

// ---- Dashboard ----
export interface DashboardTaskTokenProfile {
  profile_id: number | null;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  task_count: number;
}
export interface DashboardTaskTokenDay {
  date: string;
  profile_id: number | null;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}
export interface DashboardOpsSummary {
  footholds_total: number;
  footholds_active: number;
  credentials_total: number;
  artifacts_uncleaned: number;
  artifacts_unknown: number;
  schedules_total: number;
  schedules_enabled: number;
  schedules_error: number;
  next_schedule_name?: string;
  next_schedule_action?: string;
  next_schedule_at_unix?: number;
  mobile_devices_total: number;
  mobile_devices_bound: number;
  mobile_devices_rooted: number;
}

export interface DashboardSystemValue {
  used_bytes: number;
  total_bytes: number;
  percent: number;
}

export interface DashboardSystemSummary {
  scope?: string;
  supported: boolean;
  cpu: DashboardSystemValue;
  memory: DashboardSystemValue;
  disk?: DashboardSystemValue;
  data_disk: DashboardSystemValue;
  cpu_limit_cores?: number;
}

export interface DashboardRuntimeSummary {
  uptime_seconds: number;
  llm_in_flight: number;
  goroutines: number;
  heap_alloc_bytes: number;
}

export interface DashboardLLMPoolMember {
  profile_id: string;
  name: string;
  model: string;
  state: "ok" | "degraded" | "half_open" | "tripped" | string;
  active: boolean;
  excluded: boolean;
  cooldown_secs?: number;
}

export interface DashboardLLMPoolSummary {
  enabled: boolean;
  bind_fallback: boolean;
  ok_count: number;
  degraded_count: number;
  tripped_count: number;
  half_open_count: number;
  members: DashboardLLMPoolMember[];
}

export interface DashboardMobileSummary {
  devices_total: number;
  devices_bound: number;
  devices_rooted: number;
  mobile_tasks_total: number;
  mobile_tasks_running: number;
  proxy_lan_running: boolean;
  proxy_transparent_running: boolean;
  pinning_alerts_count: number;
}

export interface DashboardSummary {
  task_total: number;
  tasks_by_status: Record<string, number>;
  recent_tasks: Task[];
  token_by_profile: DashboardTaskTokenProfile[];
  daily_tokens: DashboardTaskTokenDay[];
  ops?: DashboardOpsSummary;
  system?: DashboardSystemSummary;
  runtime?: DashboardRuntimeSummary;
  llm_pool?: DashboardLLMPoolSummary;
  mobile?: DashboardMobileSummary;
}

// ---- Stats ----
export interface BlockedIntentBlocker {
  id: number;
  state: string;
}

/** 依赖阻塞的 open 意图（strict 前置仍 open/running/paused），与 state=blocked 不同。 */
export interface BlockedIntent {
  intent_id: number;
  summary: string;
  mode?: string;
  depends_on?: number[];
  blockers?: BlockedIntentBlocker[];
}

export interface Stats {
  assets: number;
  engine_mode: EngineMode;
  llm_configured: boolean;
  roe_enabled: boolean;
  findings_confirmed: number;
  active_task?: Partial<Task>;
  /** 带 task 时的探索节点计数（按 kind），来自 COUNT(*)，不是列表窗口长度。 */
  exploration?: Record<string, number>;
  /** 带 task 时的意图分状态精确计数。 */
  intent_states?: Record<string, number>;
  /** 当前可被 worker 领取（前置已满足）的意图数（含自动打法验证）。 */
  claimable_intents?: number;
  /** 其中普通探索意图可领数（不含自动打法验证，用于 frontier 展示）。 */
  explore_claimable_intents?: number;
  /** 自动打法验证独立队列：待验证可领数 / 当前运行数 / 并发上限。 */
  validation_claimable_intents?: number;
  validation_running_intents?: number;
  validation_concurrency_cap?: number;
  /** 自动打法验证意图按状态计数（open/running/paused/done/...）。 */
  playbook_validation_intent_states?: Record<string, number>;
  /** 休眠等前置（waiting）的意图数：不可领取、不占槽位，前置满足后自动唤醒。 */
  waiting_intents?: number;
  /** open 但被 strict 活跃前置挡住的意图数；与 state=blocked 不同。 */
  blocked_open_intents?: number;
  strict_blocked_intents?: number;
  /** 前 N 条依赖阻塞意图的明细（id/summary/blockers）。 */
  blocked_intents?: BlockedIntent[];
  /**
   * 遗留物（P43）：我们留在目标上的东西。`uncleaned` 与 `unknown` **分开给**——
   * unknown 是"没去确认还在不在"，并进未清理会把"我们不知道"说成"我们确认它还留着"。
   */
  artifacts_total?: number;
  artifacts_uncleaned?: number;
  artifacts_unknown?: number;
}

// ---- Intercept Rules ----
export type InterceptAction = "allow" | "deny" | "ask";
export type InterceptMatchTarget = "tool_name" | "tool_input";
export type InterceptMatchType = "string" | "regex" | "argv";

// InterceptRuleTestResult 是规则 dry-run 的返回（P12）：命中面、渲染后的文案与
// 展开出的候选面（规则实际逐条看过的文本）。
export interface InterceptRuleTestResult {
  matched: boolean;
  matched_text?: string;
  matched_surface?: string;
  rendered_message?: string;
  candidates?: { text: string; surface: string }[];
  candidates_checked?: number;
}

export interface InterceptRule {
  id: number;
  name: string;
  enabled: boolean;
  priority: number;
  match_target: InterceptMatchTarget;
  match_type: InterceptMatchType;
  pattern: string;
  action: InterceptAction;
  message: string;
  timeout_enabled: boolean;
  timeout_seconds: number;
  timeout_action: "deny" | "allow";
  created_at: string;
  updated_at: string;
}

// ---- Asset Intercept Rules（资产拦截：全局黑名单） ----
export type AssetInterceptKind =
  | "exact_domain"
  | "exact_ip"
  | "exact_url"
  | "fuzzy_domain"
  | "fuzzy_ip"
  | "fuzzy_url"
  | "cidr";

// action 仅用于任务级规则：block=拦截(禁止测试) allow=允许(白名单)。
export type AssetInterceptAction = "block" | "allow";

// 任务级资产拦截/允许规则的录入项（创建任务、任务详情编辑使用）。
export interface AssetInterceptRuleInput {
  action: AssetInterceptAction;
  kind: AssetInterceptKind;
  pattern: string;
  note: string;
  enabled: boolean;
}

export interface AssetInterceptRule {
  id: number;
  enabled: boolean;
  action?: AssetInterceptAction; // 全局规则不带此字段（恒为拦截）；任务级规则区分 block/allow
  kind: AssetInterceptKind;
  pattern: string;
  note: string;
  builtin: boolean;
  created_at: string;
  updated_at: string;
}

export interface InterceptRisk {
  score: number;
  level: "low" | "medium" | "high";
  reasons: string[];
}

export interface InterceptSLAStats {
  pending: number;
  oldest_pending_seconds: number;
  overdue_pending: number;
  decided_24h: number;
  avg_decision_seconds: number;
  timeouts_24h: number;
  threshold_seconds: number;
}

export interface InterceptPending {
  decision_source?: "rule" | "model" | "unknown" | "";
  /** Display-only deterministic risk; never changes the decision. */
  risk?: InterceptRisk;
  /** For a pending Bash request, the prefix an "always allow" rule would use. */
  always_allow_prefix?: string;
  id: number;
  rule_id?: number;
  conversation_id?: number;
  task_id?: string;
  agent_name: string;
  tool_name: string;
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  tool_input: Record<string, any>;
  status: "pending" | "allowed" | "denied" | "timeout";
  reason: string; // 规则 message 或模型判定理由(模型判定带 [模型] 前缀)
  decided_at?: string;
  created_at: string;
}

// JudgeConfig: 模型兜底审批(仅当没有任何拦截规则命中时由模型判断)的全局配置。
export interface JudgeConfig {
  enabled: boolean;
  profile_id: number; // 0 = 跟随激活/默认配置
  prompt: string; // 判定提示词;GET 未设置时后端回填内置模板全文
  timeout_seconds: number; // 模型调用超时
  fail_action: "allow" | "ask" | "deny"; // 模型出错/超时/不可解析时的回退
  ask_timeout_seconds: number; // 模型判 ask 转人工后的审批等待超时
  ask_timeout_action: "allow" | "deny"; // 审批超时后的默认动作
  structured: boolean; // P15 结构化裁决:模型给各轴把握+建议,最终动作由代码阈值决定
  // 拿不到终态裁决（模型出错/输出解析不了）时的重试次数与间隔；0 = 不重试。
  // deny/ask 是结论，不重试。
  retry_count: number;
  retry_interval_ms: number;
  // 脚本快照不完整时的处置：ask = 直接转人工；model = 交给模型判断（默认）。
  incomplete_script_action: "ask" | "model";
}

// JudgeUsage: 模型兜底审批(judge 通道)的累计 token 用量 + 近 N 天每日序列。
export interface JudgeDayUsage {
  date: string; // YYYY-MM-DD (UTC)
  calls: number;
  input_tokens: number;
  output_tokens: number;
}
export interface JudgeUsage {
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  daily: JudgeDayUsage[];
}

export interface InterceptApprovalFilter {
  status?: InterceptPending["status"];
  decision_source?: "rule" | "model" | "unknown";
}

// InterceptApprovalRow enriches InterceptPending with conversation/task and rule context.
export interface InterceptApprovalRow extends InterceptPending {
  conv_title: string; // "" if no linked conversation
  conv_agent_key: string; // "" if no linked conversation
  rule_name: string; // "" if rule was deleted
}

// ── 资产同步 (ScopeSentry 数据源) ──────────────────────────────────────────────
export interface SSProject {
  id: string; // MongoDB ObjectID — used as filter.project
  name: string;
  logo?: string;
  AssetCount?: number;
  tag?: string;
}

export interface SSTask {
  id: string;
  name: string; // used as filter.task
  status?: number;
  progress?: number;
  creatTime?: string;
  endTime?: string;
}

// ConvTokenSummary — one conversation's token total (+ profile/date) for merging
// chat usage into the dashboard token stats. GET /api/tokens/conversations.
export interface ConvTokenSummary {
  llm_profile_id: number | null;
  created_at: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}

// ---- Command recording (Bash execution history) ----
export interface CommandRecord {
  id: number;
  exploration_id: number;
  worker: string;
  tool: string;
  command: string; // raw tool input (JSON)
  output: string;
  is_error: boolean;
  created_at: string;
}

/** 长任务执行台账（tool_executions）— 时间线 execution 事件的详情。 */
export interface ToolExecution {
  id: number;
  task_id: string;
  intent_id?: number;
  worker: string;
  tool: string;
  command: string;
  description?: string;
  status: string;
  exit_code?: number;
  output_path?: string;
  output_bytes?: number;
  partial_tail?: string;
  cancel_note?: string;
  error?: string;
  started_at?: string;
  ended_at?: string;
  created_at: string;
  limits?: unknown;
}

// 单个工具的调用统计（/commands/stats）；errors 为其中失败的次数。
export interface ToolStat {
  tool: string;
  total: number;
  errors: number;
}

// ---- LLM recording ----
export interface LLMRecordItem {
  id: number;
  ts: string;
  model: string;
  profile_name: string;
  session_id: string;
  task_id: string;
  worker: string;
  latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  status: string;
  error?: string;
}

export interface LLMRecordDetail extends LLMRecordItem {
  request_body: string;
  response_body: string;
  // provider 实际收发的 HTTP 原文：请求为 buildBody() 发出的完整 body（含工具
  // schema），响应为原始 SSE 帧。上面的 request_body/response_body 是归一化视图，
  // 丢弃了工具 schema 与 tool_use 块。旧记录为空。
  raw_request?: string;
  raw_response?: string;
}

// One distinct task with its LLM-record count (task picker on the records page).
export interface LLMTask {
  task_id: string;
  count: number;
}

// The exact JSON sent to the review model, retained for all model verdicts.
export interface InterceptReviewInput {
  version: number;
  background?: {
    // worker_summary is retained only for immutable v2/v3 snapshots.
    source: "user_message" | "worker_summary";
    text: string;
    truncated?: boolean;
  };
  // Version 1 snapshots are immutable and remain readable in historical audits.
  task?: {
    task_id: number;
    description: string;
    goal: string;
    constraints: { id: number; kind: string; text: string; origin: string; created_at: number }[];
    truncated?: boolean;
  };
  working_directory?: string;
  worker_intent?: string;
  turn_input?: string;
  background_truncated?: boolean;
  // Legacy v1/v2 snapshots only; v3 never sends execution history.
  history?: {
    tool_use_id: string;
    tool: string;
    arguments_preview: string;
    result: string;
    status: "succeeded" | "failed";
    truncated?: boolean;
  }[];
  history_truncated?: boolean;
  correlation?: "exact" | "ambiguous" | "unavailable";
  tool_name: string;
  arguments: Record<string, unknown>;
}

// Immutable review snapshot plus separately recorded execution outcome.
export interface InterceptAudit {
  model_input?: InterceptReviewInput;
  model_input_digest?: string;
  run_id?: string;
  tool_use_id?: string;
  correlation: "exact" | "ambiguous" | "unavailable";
  input_digest: string;
  user_message: string;
  user_truncated?: boolean;
  context:
    | { kind: string; tool?: string; tool_use_id?: string; text: string; is_error?: boolean; truncated?: boolean }[]
    | null;
  context_truncated?: boolean;
  captured_at: string;
  model_fallback?: boolean;
  initial_action: "allow" | "ask" | "deny";
  initial_reason: string;
  effective_action?: "allow" | "deny";
  decision_reason?: string;
  /** 谁做出的裁决：admin / token:<name> / system / unknown。 */
  decided_by?: string;
  /** 裁决通道：manual / batch / timeout / cancel / rule / auto。 */
  decision_channel?: string;
  rule_name?: string;
  config_digest?: string;
  profile_id?: number;
  execution_status: "not_started" | "not_executed" | "awaiting_result" | "succeeded" | "failed" | "unknown";
  output?: string;
  output_truncated?: boolean;
  execution_ended_at?: string;
  /** 事前可检出性（P38）：这一手**预计**会留下什么。与 P31 的实测（detection）刻意分开。 */
  opsec_notes?: OpsecNote[];
  /** 知识库没收录这条命令——**不代表没有日志**，只代表我们没有依据。 */
  opsec_uncovered?: boolean;
  opsec_command?: string;
}

export interface OpsecNote {
  id: string;
  title: string;
  /** 非空 = 这条由代码判定（如 language 按汉字字符集），不是关键词命中。 */
  detector?: string;
  where: string[];
  signals?: string[];
  /** 低 / 中 / 高 */
  exposure: string;
  note: string;
}
export interface InterceptDetail extends InterceptApprovalRow {
  audit: InterceptAudit | null;
}

export type TrafficEvidenceRole = "baseline" | "proof" | "verification" | "supporting";
export interface TrafficEvidenceRef {
  traffic_id: string;
  role?: TrafficEvidenceRole;
  note?: string;
}
export interface TrafficEvidenceSnapshot {
  id: string;
  source_traffic_id: string;
  captured_at: number;
  url: string;
  method: string;
  status: number;
  content_type: string;
  req_head?: string;
  resp_head?: string;
  req_hash: string;
  resp_hash: string;
  req_len: number;
  resp_len: number;
}
export interface FindingTrafficBinding {
  id: string;
  finding_id: string;
  snapshot_id: string;
  role: TrafficEvidenceRole;
  note: string;
  position: number;
  created_at: string;
  snapshot: TrafficEvidenceSnapshot;
}
export interface FindingTraffic {
  finding_id: string;
  version: number;
  report_version: number;
  bindings: FindingTrafficBinding[];
}
export interface EvidenceBodyPreview {
  content: string;
  offset: number;
  total: number;
  next_offset: number;
  truncated: boolean;
  binary: boolean;
}
export interface FindingTrafficDetail {
  binding: FindingTrafficBinding;
  request: EvidenceBodyPreview;
  response: EvidenceBodyPreview;
}

/** GET /api/update/check —— 当前版本与 GitHub 最新正式版的比较结果。 */
export interface UpdateCheck {
  /** 当前运行的版本；开发构建为 "dev" 或 git describe 的带后缀形式。 */
  current: string;
  /** 运行形态。docker 下换装只作用于容器可写层，重建容器会退回镜像版本。 */
  mode: "docker" | "binary";
  os: string;
  arch: string;
  /** 发布源标识；为避免暴露项目地址，服务端默认不返回。 */
  repo?: string;
  /** 是否存在可回滚的上一版本（blade.old）。 */
  has_backup: boolean;
  /** 本次启动时自更新自举的结论（换装失败 / 已回滚等），无事发生时为空。 */
  boot_notice?: string;
  rolled_back?: boolean;
  /** 查询 GitHub 失败时给出原因，此时下面的字段都不会有。 */
  error?: string;
  latest?: string;
  /** Release 说明与页面地址；同样默认不返回（更新日志入口隐藏时）。 */
  notes?: string;
  html_url?: string;
  published_at?: string;
  /** 当前平台对应的发布包名，以及该 Release 是否真的带了它。 */
  asset?: string;
  asset_available?: boolean;
  size?: number;
  has_update?: boolean;
  /** 双方版本号是否可比较；开发构建为 false，此时禁用一键更新。 */
  comparable?: boolean;
  /** comparable 为 false 时的说明。 */
  reason?: string;
}

/** /api/update/stream 推送的一条更新进度。 */
export interface UpdateProgress {
  phase: "idle" | "downloading" | "verifying" | "extracting" | "staged" | "failed";
  /** 仅下载阶段有意义（0-100）；其余阶段为 -1。 */
  percent: number;
  message: string;
  version?: string;
  error?: string;
}

// Original execution selected from an approval, never submitted to the reviewer.
export interface InterceptExecution {
  conversation_id: number | null;
  task_id: string | null;
  session: string;
  seq: number;
  items: Activity[];
}

// 战役：任务之上的一层（一个客户、若干目标、一份交付物）。
export interface Campaign {
  id: number;
  name: string;
  company_id?: number;
  note: string;
  goal: string;
  scope?: Record<string, unknown>;
  phase: string;
  status: string;
  starts_at?: string;
  ends_at?: string;
  /** 战役级凭据尝试预算/30分钟：-1=继承全局，0=不限，任务级可再覆盖。 */
  credential_attempt_budget?: number;
  created_at: string;
  updated_at: string;
  task_count?: number;
}

export interface CampaignPhase {
  id: number;
  campaign_id: number;
  name: string;
  position: number;
  status: string;
  note: string;
  starts_at?: string;
  ends_at?: string;
  created_at: string;
  updated_at: string;
}

// 汇总里每个任务的一行。
export interface CampaignTaskBrief {
  id: number;
  name: string;
  status: string;
  findings: number;
  footholds: number;
  credentials: number;
  detections: number;
  artifacts_uncleaned?: number;
  phase_id?: number;
}

// GET /api/campaigns/{id}：归属 + 跨任务聚合。techniques / detection_results 无数据时缺省。
export interface CampaignSummary {
  campaign: Campaign;
  tasks: CampaignTaskBrief[];
  totals: { tasks: number; findings: number; footholds: number; credentials: number; detections: number };
  techniques?: Record<string, number>;
  detection_results?: Record<string, number>;
  phases?: CampaignPhase[];
}

// P1 跨任务攻击链：逐任务复用单任务链，不合成跨 exploration 的边。
export interface CampaignChainStep {
  intent_id: number;
  summary: string;
  produced?: string[];
  techniques?: string[];
}

export interface CampaignAttackChain {
  head: string;
  steps: CampaignChainStep[];
}

export interface CampaignTaskChains {
  task_id: number;
  name: string;
  chains?: CampaignAttackChain[];
  error?: string;
}

export interface CampaignAttackChains {
  campaign_id: number;
  tasks: CampaignTaskChains[];
  missing_tasks: { task_id: number; reason: string }[];
  shared_assets: { asset_id: number; type: string; label: string; task_ids: number[] }[];
}

// 检测矩阵：五态分开计数，不合成检出率。
export type DetectionMatrixStatus = "triggered" | "not_triggered" | "unknown" | "unmeasured" | "not_attempted";

export interface DetectionMatrix {
  techniques: string[];
  rows: { asset_id: number; label: string; cells: Record<string, DetectionMatrixStatus> }[];
  counts: Record<string, number>;
  note: string;
}

export interface FindingSrcCheck {
  ready: boolean;
  warnings: string[];
  steps: number;
  endpoints: number;
}

// ---- P0 执行面：凭据工作台 / 据点 / 隧道 ----
export interface CredentialTargetView {
  host: string;
  port?: number;
  service?: string;
  protocol?: string;
  verified?: boolean;
  validation_status?: string;
  observed_at?: string;
  valid_until?: string;
  evidence?: string;
  note?: string;
}

export interface CredentialWorkbenchItem {
  id: number;
  task_id: number;
  campaign_id?: number;
  task_name: string;
  summary?: string;
  kind?: string;
  username?: string;
  fingerprint?: string;
  state: string;
  lifecycle: string;
  targets?: CredentialTargetView[];
  last_checked_at?: string;
  last_result?: string;
  use_count: number;
  secret?: string;
  created_at: string;
}

export interface CredentialCheckItem {
  id: number;
  node_id: number;
  host: string;
  port?: number;
  service?: string;
  result: string;
  evidence?: string;
  note?: string;
  observed_at?: string;
  valid_until?: string;
  origin: string;
  actor?: string;
  created_at: string;
}

export interface FootholdTunnelView {
  execution_id: number;
  local_port?: number;
  status: string;
  started_at?: string;
}

export interface FootholdWorkbenchItem {
  id: number;
  task_id: number;
  campaign_id?: number;
  task_name: string;
  summary?: string;
  access?: string;
  privilege?: string;
  protocol?: string;
  host?: string;
  port?: number;
  url?: string;
  credential_id?: number;
  credential_fingerprint?: string;
  state: string;
  last_used_at?: string;
  tunnels?: FootholdTunnelView[];
  created_at: string;
}

export interface TunnelItem {
  execution_id: number;
  task_id: number;
  task_name?: string;
  description?: string;
  status: string;
  local_port?: number;
  foothold_id?: number;
  started_at?: string;
  created_at: string;
  expires_at?: string;
  listening: boolean;
}

// ---- P2：ATT&CK 覆盖 / 检测录入 ----
export interface AttackCoverageOpsecNote {
  id: string;
  title: string;
  exposure: string;
}

export interface AttackCoverageRow {
  technique: string;
  intents: number;
  intent_states?: Record<string, number>;
  assets?: number[];
  detections?: Record<string, number>;
  last_at?: string;
  opsec_notes?: AttackCoverageOpsecNote[];
}

export interface AttackCoverage {
  techniques: AttackCoverageRow[];
  unlabeled_intents: number;
  unlabeled?: { intent_id: number; summary: string; suggested: string[] }[];
  note: string;
}

// GET /api/egress/status：出口只读视图（代理池健康 + Clash 最近轮换 + 任务绑定 + 流量捕获概况）。
export interface EgressTrafficStatus {
  capture_enabled: boolean;
  auto_binding_enabled: boolean;
  proxy_listening: boolean;
  proxy_addr?: string;
  ca_ready: boolean;
  recorded_count: number;
  clash_isolation_overridden: boolean;
}

export interface EgressStatus {
  proxy: ProxyPoolStatusPayload;
  clash: {
    configured: boolean;
    auto?: boolean;
    group?: string;
    node?: string;
    egress_ip?: string;
    rotated_at?: string;
    last_error?: string;
    last_reason?: string;
  };
  tasks: { task_id: number; name?: string; group: string }[];
  traffic?: EgressTrafficStatus;
  note?: string;
}

// 宿主工具只读清单（诊断页）。
export interface HostToolStatus {
  name: string;
  path?: string;
  version?: string;
  available: boolean;
  required: boolean;
  purpose: string;
  error?: string;
}

// ---- IM 双向控制 ----
export type IMPlatform = "dingtalk" | "feishu";

export interface IMConnection {
  id: number;
  name: string;
  platform: IMPlatform;
  enabled: boolean;
  app_id: string;
  app_secret: string; // 掩码值；回传掩码表示不修改
  extra: { allow_group?: boolean; verification_token?: string; encrypt_key?: string };
  status: "disabled" | "connecting" | "connected" | "error" | string;
  last_error: string;
  last_connected_at?: string;
  created_at: string;
  updated_at: string;
}

export interface IMAllowedUser {
  id: number;
  platform: IMPlatform;
  user_id: string;
  display_name: string;
  role: "viewer" | "operator";
  enabled: boolean;
  note: string;
  created_at: string;
  updated_at: string;
}

export interface IMMessage {
  id: number;
  connection_id: number;
  connection_name?: string;
  platform_msg_id: string;
  chat_id: string;
  chat_type: string;
  sender_id: string;
  sender_name: string;
  text: string;
  state: string;
  task_id?: number;
  conversation_id?: number;
  reply: string;
  error: string;
  created_at: string;
  processed_at?: string;
}

export interface IMMeta {
  platforms: { key: IMPlatform; label: string; fields: string[]; hint: string }[];
  roles: string[];
  note: string;
}

/** 从 Markdown 文档抽取出的打法草稿；没有指纹，导入后为低置信度参考卡。 */
export interface PlaybookDraft {
  title: string;
  summary: string;
  technique_key: string;
  steps: string;
  evidence: string;
  confidence: "low" | "medium" | "high" | "";
}

export interface PlaybookMDPreview {
  drafts: PlaybookDraft[];
  warnings: string[];
}

// ---- 移动 APP 测试与真机设备管理 ----
export interface MobilePermissionSummary {
  name: string;
  dangerous?: boolean;
}

export interface MobileIntentFilter {
  actions?: string[];
  categories?: string[];
  schemes?: string[];
  hosts?: string[];
  path_prefix?: string;
}

export interface MobileComponentSummary {
  type: "activity" | "service" | "receiver" | "provider" | string;
  name: string;
  exported: boolean;
  implicit_exported?: boolean;
  permission?: string;
  authorities?: string;
  filters?: MobileIntentFilter[];
}

export interface MobileProvisioningSummary {
  team_name?: string;
  app_id?: string;
  get_task_allow?: boolean;
  provisions_all_devices?: boolean;
  associated_domains?: string[];
  keychain_access_groups?: string[];
}

export interface BinarySecurityReport {
  path: string;
  format: "elf" | "macho" | string;
  arch?: string;
  pie: boolean;
  nx: boolean;
  stack_canary: boolean;
  relro?: string;
  arc?: boolean;
  fairplay_encrypted?: boolean;
  rpath?: string;
  jni_onload?: boolean;
  jni_functions?: string[];
}

export interface MobileStaticFinding {
  id: string;
  category: string;
  severity: "high" | "medium" | "low" | "info" | string;
  masvs?: string;
  title: string;
  location?: string;
  evidence?: string;
  recommendation?: string;
}

export interface MobileInspectionStage {
  name: string;
  status: string;
  checked: number;
  total: number;
  note?: string;
}
export interface MobilePackageMetadata {
  checks?: MobileInspectionStage[];
  sample_name: string;
  sample_path?: string;
  sha256: string;
  size_bytes: number;
  platform: "android" | "ios" | string;
  file_type: string;
  package_name: string;
  app_name?: string;
  version_name?: string;
  version_code?: string;
  min_sdk?: number;
  target_sdk?: number;
  debuggable?: boolean;
  allow_backup?: boolean;
  cleartext_traffic?: boolean;
  request_legacy_storage?: boolean;
  task_affinity?: string;
  network_security_config?: string;
  fairplay_encrypted?: boolean;
  ats?: { allows_arbitrary_loads: boolean; exception_domains?: string[] };
  provisioning?: MobileProvisioningSummary;
  signature_schemes?: string[];
  native_binaries?: BinarySecurityReport[];
  static_findings?: MobileStaticFinding[];
  sbom_hints?: string[];
  hermes_bytecode?: boolean;
  frameworks?: string[];
  packers?: string[];
  native_abis?: string[];
  permissions?: MobilePermissionSummary[];
  exported_components?: MobileComponentSummary[];
  url_schemes?: string[];
  candidate_domains?: string[];
  candidate_urls?: string[];
  third_party_sdk_hosts?: string[];
  hardcoded_hints?: string[];
  warnings?: string[];
  inspected_at_unix: number;
  split_apk_names?: string[];
  network_sec_trust_user?: boolean;
  miniapp?: MiniAppSummary;
}

export interface MiniAppSummary {
  appid?: string;
  container_type?: string;
  encryption_detected?: boolean;
  package_count?: number;
  parsed_packages?: number;
  skipped_packages?: number;
  file_count?: number;
  routes?: string[];
  sub_packages?: string[];
  plugins?: string[];
  cloud_envs?: string[];
  cloud_functions?: string[];
  cloud_collections?: string[];
  map_keys?: string[];
  has_compiled_template?: boolean;
}

export interface AppUploadItem {
  upload?: string;
  inspection?: string;
  registration?: string;
  message?: string;
  appid?: string;
  sample_path: string;
  name: string;
  size_bytes: number;
  manifest?: MobilePackageMetadata;
}

export interface AppUploadResp {
  samples: AppUploadItem[];
  primary: AppUploadItem;
}

export interface MobileDevice {
  id: string;
  serial: string;
  platform: "android" | "ios" | string;
  connection_type: "usb" | "wifi" | string;
  endpoint?: string;
  model?: string;
  manufacturer?: string;
  os_version?: string;
  api_level?: number;
  abi?: string;
  state: "online" | "offline" | "unauthorized" | "disconnected" | string;
  rooted: boolean;
  root_method?: string;
  system_ca_status?: "none" | "user" | "system_apex" | "system_legacy" | string;
  frida_server?: "missing" | "stopped" | "running" | string;
  frida_pid?: number;
  proxy_mode?: string;
  proxy_addr?: string;
  foreground_pkg?: string;
  bound_task_id?: number | null;
  locked_by_task_id?: number;
  last_seen_at: string;
}

export interface FridaScriptSpec {
  id: string;
  name: string;
  category: string;
  description: string;
  frameworks?: string[];
  source: string;
}

export interface FridaSession {
  id: string;
  task_id?: number;
  serial: string;
  package: string;
  mode: string;
  modules: string[];
  running: boolean;
  started_at: string;
  ended_at?: string;
  exit_error?: string;
  log_count: number;
  last_logs?: string[];
}

export interface PinningAlert {
  host: string;
  reason: string;
  source: string;
  count: number;
  first_seen_unix: number;
  last_seen_unix: number;
}

export interface MobileSetupInfo {
  enabled: boolean;
  listen_addr?: string;
  username?: string;
  password?: string;
  allow_cidrs?: string[];
  ca_token?: string;
  ca_hash_android?: string;
  usb_reverse_cmd: string;
  usb_proxy_set_cmd: string;
  usb_proxy_clear_cmd: string;
  local_mitm_port: number;
  recommended_urls?: string[];
}

export interface MobileUIElement {
  index: number;
  class: string;
  text?: string;
  content_desc?: string;
  resource_id?: string;
  clickable?: boolean;
  enabled: boolean;
  editable?: boolean;
  password?: boolean;
  bounds: string;
  center_x: number;
  center_y: number;
}

export interface MobileUIDump {
  serial: string;
  foreground_pkg?: string;
  element_count: number;
  elements: MobileUIElement[];
  raw_truncated?: boolean;
}

export interface MobileIPCProbeResult {
  kind: string;
  command: string;
  success: boolean;
  exit_code: number;
  output: string;
  crash_log?: string;
}

export interface MobileSandboxEntry {
  path: string;
  name: string;
  is_dir: boolean;
  size?: number;
  preview?: string;
}

export interface MobileIPCFuzzResult {
  kind: string;
  target: string;
  command: string;
  accessible: boolean;
  denied?: boolean;
  exit_code: number;
  summary: string;
  severity?: string;
}

export interface MobileIPCFuzzReport {
  serial: string;
  package: string;
  probed_count: number;
  accessible_count: number;
  denied_count: number;
  results: MobileIPCFuzzResult[];
}

export interface MobileStorageFinding {
  location: string;
  kind: string;
  severity: string;
  summary: string;
  evidence?: string;
}

export interface MobileStorageAuditReport {
  serial: string;
  package: string;
  sqlite_files?: string[];
  sqlcipher_files?: string[];
  shared_pref_files?: string[];
  findings: MobileStorageFinding[];
}

export interface MobileLogcatFinding {
  kind: string;
  severity: string;
  line: string;
}

export interface MobileLogcatAuditReport {
  serial: string;
  package: string;
  scanned_lines: number;
  findings: MobileLogcatFinding[];
}

export interface MobileUICrawlResult {
  serial: string;
  package: string;
  steps_executed: number;
  unique_screens_visited: number;
  traffic_delta?: number;
  screens: {
    screen_hash: string;
    foreground_pkg: string;
    element_count: number;
    sample_text?: string;
    clicked_label?: string;
  }[];
}

export interface DecompiledEndpoint {
  method?: string;
  url: string;
  file: string;
  line: number;
}

export interface DecompiledSecret {
  kind: string;
  masked: string;
  entropy?: number;
  file: string;
  line: number;
  snippet?: string;
}

export interface DecompiledCodeRisk {
  id: string;
  category: string;
  severity: string;
  masvs?: string;
  title: string;
  file: string;
  line: number;
  snippet: string;
}

export interface DecompiledSignCandidate {
  hint: string;
  file: string;
  line: number;
  snippet: string;
}

export interface MobileReportSummary {
  run_id: string;
  sample_path: string;
  sample_sha256: string;
  quality_status: string;
  generated_at: string;
}
export interface MobileReportHistory {
  history: MobileReportSummary[];
  audit: DecompileAuditReport | null;
  receipt: AppUploadItem | null;
  manual_source_review: boolean;
}
export interface DecompileAuditReport {
  manifest_meta?: MobilePackageMetadata;
  warnings?: string[];
  extract?: {
    extracted_files: number;
    skipped_files: number;
    warnings?: string[];
    packages_seen?: number;
    packages_read?: number;
  };
  run_id?: string;
  checks?: MobileInspectionStage[];
  scan_limited?: boolean;
  skipped_large_files?: number;
  unreadable_files?: number;
  package_name?: string;
  platform?: string;
  sample_path: string;
  sample_sha256?: string;
  quality_status: "full" | "partial_packed" | "raw_only" | string;
  tools_used?: string[];
  decompiled_dir: string;
  audit_dir: string;
  java_file_count: number;
  smali_file_count: number;
  scanned_files: number;
  endpoints?: DecompiledEndpoint[];
  secrets?: DecompiledSecret[];
  risks?: DecompiledCodeRisk[];
  sign_candidates?: DecompiledSignCandidate[];
}

export interface MobileScreenGraphSummary {
  total_screens: number;
  total_edges: number;
  unexplored_targets: number;
  current_hash?: string;
  loop_warning?: string;
  frontier_screens?: string[];
}

export interface MobileActionTraceTrafficRef {
  id: string;
  method: string;
  host: string;
  path: string;
  status: number;
  duration_ms?: number;
}

export interface MobileActionTrace {
  action_id: string;
  intent_id?: number;
  timestamp: string;
  screen_before?: string;
  screen_after?: string;
  action: string;
  action_summary: string;
  traffic_ids?: string[];
  traffic_refs?: MobileActionTraceTrafficRef[];
  new_endpoints?: string[];
  storage_delta_summary?: string;
  loop_warning?: string;
}

export interface MobileSnapshotInfo {
  name: string;
  mode: "avd" | "sandbox_tar" | string;
  serial: string;
  package?: string;
  path?: string;
  size_bytes?: number;
  created_at?: string;
}

export interface MobileAssistRequest {
  id: number;
  task_id: number;
  intent_id?: number;
  device_serial: string;
  reason: string;
  screen_hash?: string;
  screenshot?: string;
  account_label?: string;
  status: "pending" | "resolved" | "dismissed" | string;
  resolution_note?: string;
  snapshot_name?: string;
  created_at: string;
  resolved_at?: string;
}

export interface MobileInstalledPackage {
  package_name: string;
  is_system?: boolean;
}

export interface MobilePreflightCheck {
  key: string;
  label: string;
  status: "ok" | "warn" | "error" | "info" | string;
  detail: string;
  action_hint?: string;
}

export interface MobilePreflightReport {
  ready: boolean;
  ready_for_dynamic: boolean;
  checks: MobilePreflightCheck[];
  warnings?: string[];
}

export interface MobileProvisionStep {
  step: string;
  ok: boolean;
  skipped?: boolean;
  message: string;
}

export interface MobileCaptureStats {
  proxy_running: boolean;
  proxy_addr?: string;
  device_proxy_active: boolean;
  captured_count: number;
  pinning_alert_count: number;
  traffic_tools_enabled: boolean;
}

export interface MobileVerifyCaptureResult {
  ok: boolean;
  serial: string;
  proxy_running: boolean;
  proxy_addr?: string;
  reverse_active: boolean;
  device_http_proxy?: string;
  tunnel_ok: boolean;
  probe_detail?: string;
  captured_count: number;
  recent_hosts?: string[];
  pinning_alert_count: number;
  traffic_tools_enabled?: boolean;
  diagnosis: string;
  suggestions?: string[];
}

export interface TaskMobileState {
  pending_samples?: AppUploadItem[];
  manual_source_review?: boolean;
  task_id: string;
  app_mode: string;
  app_platform?: string;
  app_package_name?: string;
  app_sample_paths?: string[];
  manifest?: MobilePackageMetadata;
  decompile_audit?: DecompileAuditReport | null;
  screenshots?: string[];
  mobile_device_id?: string;
  proxy_mode?: string;
  bound_device?: MobileDevice;
  frida_sessions?: FridaSession[];
  pinning_alerts?: PinningAlert[];
  scope_hosts?: string[];
  scope_filter_mode?: "off" | "tag_noise" | "bypass_mitm" | string;
  snapshot_mode?: "avd" | "sandbox_tar" | string;
  saved_sessions?: string[];
  screen_graph_summary?: MobileScreenGraphSummary;
  assists?: MobileAssistRequest[];
  preflight?: MobilePreflightReport;
  setup_info?: MobileSetupInfo;
  capture_stats?: MobileCaptureStats;
}

export interface MCPDiscoveryChange {
  at: string;
  items: { name: string; added: boolean; removed: boolean; description: boolean; schema: boolean }[];
}

export interface SrcMCPServerStatus {
  id: number;
  name: string;
  provider: "burp" | "yakit" | string;
  transport: string;
  url?: string;
  enabled: boolean;
  reachable?: boolean;
  error?: string;
  hint?: string;
  tools?: string[];
}

export interface SrcMCPStatus {
  ready: boolean;
  checked: boolean;
  missing_mcp: boolean;
  configured_count: number;
  enabled_count: number;
  active_server?: string;
  active_provider?: string;
  message: string;
  hint?: string;
  servers: SrcMCPServerStatus[];
}

export interface SrcScreenshotMeta {
  filename: string;
  caption?: string;
  source_mcp?: string;
  method?: string;
  url?: string;
  created_at?: string;
}

export interface FindingSrcReport {
  id: number;
  task_id: number;
  finding_id: number;
  conversation_id?: number | null;
  status: "pending" | "running" | "completed" | "failed" | "stopped";
  mcp_server: string;
  notes: string;
  report_md: string;
  screenshots: SrcScreenshotMeta[];
  error: string;
  created_at: string;
  started_at?: string | null;
  finished_at?: string | null;
}

export interface SrcEligibleFindingItem {
  finding_id: number;
  node_id?: number | null;
  title: string;
  severity: Severity;
  severity_cn: string;
  vulnclass: string;
  status: FindingStatus;
  confidence?: string;
  target?: string;
  traffic_count: number;
  latest_report?: FindingSrcReport | null;
}

export interface TaskSrcReportsResponse {
  task_id: number;
  mcp_status: SrcMCPStatus;
  findings: SrcEligibleFindingItem[];
}

/** 疑似诱饵/消耗型蜜罐复核记录（仅人工复核建议，不自动停止探索）。 */
export interface HoneypotReview {
  id: number;
  exploration_id?: number;
  asset_id?: number;
  host?: string;
  signal_kind: string;
  evidence?: Record<string, unknown>;
  status: "suspected" | "reviewing" | "confirmed_decoy" | "dismissed";
  note?: string;
  created_by?: string;
  reviewed_by?: string;
  created_at?: string;
  updated_at?: string;
}
