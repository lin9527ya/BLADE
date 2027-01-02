import { isChatImage, pendingImageFiles } from "./chat-images";
// Real backend client. /api/* is proxied to the Go backend (next.config rewrites).
// Returns the domain types in lib/types.ts. Shapes match the backend handlers;
// a few fields the backend serializes differently (e.g. created_at as a unix int)
// are passed through and formatted at the call site.

import type { ChatMention } from "@/lib/chat-mentions";
import type { CacheDiagnostics, CacheStickinessProbeResult, CacheTraceState, RuntimeMetrics } from "@/lib/diagnostics";
import { LEAD_TRACE_PAGE_SIZE, type LeadTraceReport, type SchedulingReport } from "@/lib/exploration-tracking";
import { MOCK } from "@/lib/mock/enabled";
import { HttpError } from "@/lib/request-lifecycle";
import type {
  ActiveFindingRetest,
  Activity,
  ADImportFile,
  ADImportPreview,
  ADImportResult,
  ADPathsResponse,
  Agent,
  AgentDetail,
  AgentEffortOverrides,
  AgentLLMRoute,
  AgentTrigger,
  APIToken,
  AppUploadItem,
  AppUploadResp,
  ArchiveBatchItem,
  Asset,
  AssetDetail,
  AssetImportPreview,
  AssetImportResult,
  AssetInterceptRule,
  AssetInterceptRuleInput,
  AttackCoverage,
  Audit,
  AuditEvent,
  BatchCategoryItem,
  BatchControlItem,
  Campaign,
  CampaignAttackChains,
  CampaignPhase,
  CampaignSummary,
  ChatAttachment,
  ClashEgressStatus,
  ClashNodeCatalog,
  ClashRotation,
  CommandRecord,
  Company,
  CompanyKnowledge,
  CompanyOverview,
  CompanyScopeMutation,
  CompanyScopeRule,
  ConstraintCompileResult,
  Conversation,
  ConvTokenSummary,
  CostBudget,
  CostSummary,
  CoverageAssetRefs,
  CoverageGraphData,
  CredentialAttempt,
  CredentialCheckItem,
  CredentialReveal,
  CredentialWorkbenchItem,
  CVE,
  CVEImportPreview,
  CVEInput,
  DashboardSummary,
  DecompileAuditReport,
  DeleteTaskOptions,
  DeleteTaskResult,
  Deliverable,
  DeliverableAcceptance,
  DeliverableDetail,
  DeliverableVersion,
  DetectionMatrix,
  Edge,
  EgressStatus,
  EvidenceBodyPreview,
  ExplorationLedgerResponse,
  ExplorationNodePage,
  ExplorationNodeQuery,
  Finding,
  FindingAssetTree,
  FindingCase,
  FindingCaseCandidate,
  FindingCaseListPage,
  FindingCaseStats,
  FindingCaseSuggestion,
  FindingComment,
  FindingDeepenResponse,
  FindingGroupsPage,
  FindingPlaybookPromoteResult,
  FindingQuery,
  FindingRetest,
  FindingSrcCheck,
  FindingSrcReport,
  FindingStats,
  FindingStatus,
  FindingsPage,
  FindingTraffic,
  FindingTrafficDetail,
  FootholdWorkbenchItem,
  FridaScriptSpec,
  FridaSession,
  GlobalBroadcastPage,
  GlobalBroadcastQuery,
  GlobalSearchResponse,
  GoalProofPage,
  GraphAuditReport,
  HoneypotReview,
  HostToolStatus,
  IMAllowedUser,
  IMConnection,
  IMMessage,
  IMMeta,
  IMPlatform,
  InboxPage,
  IntelQueryList,
  IntelSearchResult,
  IntelTestResult,
  IntentAsset,
  InterceptApprovalFilter,
  InterceptApprovalRow,
  InterceptDetail,
  InterceptPending,
  InterceptRule,
  InterceptRuleTestResult,
  InterceptSLAStats,
  JudgeConfig,
  JudgeUsage,
  KillSwitchReceipt,
  LLMModelMeta,
  LLMPoolChainTestResult,
  LLMPoolStatus,
  LLMPreset,
  LLMPrice,
  LLMProfile,
  LLMQuotaTemplateMeta,
  LLMQuotaView,
  LLMRecordDetail,
  LLMRecordItem,
  LLMRetryOverride,
  LLMRetryPolicy,
  LLMTask,
  LootItem,
  MCPDiscoveryChange,
  MCPGuardStatus,
  MCPServer,
  MCPTestResult,
  MCPTool,
  MissingSkill,
  MobileActionTrace,
  MobileAssistRequest,
  MobileDevice,
  MobileInstalledPackage,
  MobileIPCFuzzReport,
  MobileIPCProbeResult,
  MobileLogcatAuditReport,
  MobilePackageMetadata,
  MobilePreflightReport,
  MobileProvisionStep,
  MobileReportHistory,
  MobileSandboxEntry,
  MobileScreenGraphSummary,
  MobileSetupInfo,
  MobileSnapshotInfo,
  MobileStorageAuditReport,
  MobileUICrawlResult,
  MobileVerifyCaptureResult,
  ModelTokenStat,
  NotificationChannel,
  NotificationDelivery,
  NotificationFilter,
  NotificationMeta,
  OpsecKnowledgeResponse,
  PinningAlert,
  PlannerContextResetResult,
  PlannerMessageResult,
  Playbook,
  PlaybookDraft,
  PlaybookFingerprint,
  PlaybookMDPreview,
  PlaybookRevision,
  ProxyPoolStatusPayload,
  SaveMCPResult,
  ScheduleFrequency,
  ScheduleRun,
  ScheduleTaskSpec,
  ScopeEnforcement,
  SearxngManagedConfig,
  SearxngStatus,
  Settings,
  Severity,
  SkillCall,
  SkillItem,
  SrcMCPStatus,
  SSProject,
  SSTask,
  Stats,
  StorageCleanResult,
  StorageReport,
  StorageTaskCleanResult,
  StorageTasksReport,
  Task,
  TaskArchive,
  TaskArchivePage,
  TaskArtifact,
  TaskAssetMutation,
  TaskAssetScopeMutation,
  TaskCategory,
  TaskCompareRow,
  TaskConstraint,
  TaskFootprint,
  TaskGoal,
  TaskHint,
  TaskLLMResolutions,
  TaskMobileState,
  TaskNode,
  TaskPlannerState,
  TaskRelationRef,
  TaskSchedule,
  TaskScopeRow,
  TaskSrcBatchPlan,
  TaskSrcReportsResponse,
  TaskTemplate,
  TimelineResponse,
  TokenStatsSnapshot,
  Tool,
  ToolExecution,
  ToolStat,
  TrafficDetail,
  TrafficEvidenceRef,
  TrafficEvidenceRole,
  TrafficHost,
  TrafficResp,
  TunnelItem,
  UpdateCheck,
  UpdateProgress,
  UsageStats,
  VerificationLedgerRow,
  WebSearchTestResult,
  WorkerSlotsResponse,
  WorkspaceFile,
  WorkspaceListing,
} from "@/lib/types";
import { type WorkspaceConflict, WorkspaceUploadConflict } from "@/lib/workspace-edit";

function getToken(): string | null {
  if (typeof window === "undefined") return null;
  return localStorage.getItem("blade_token");
}

// ETag cache is intentionally in-memory and keyed by token + path. It is not
// persisted: a reload, logout or deployment must never reuse another session's
// body. Non-GET writes clear the whole cache (the simplest safe invalidation).
type CachedJSON = { etag: string; body: string };
const etagCache = new Map<string, CachedJSON>();
let etagCacheBytes = 0;
const MAX_ETAG_CACHE_BYTES = 6 * 1024 * 1024;

function cacheETag(key: string, entry: CachedJSON) {
  const previous = etagCache.get(key);
  if (previous) etagCacheBytes -= previous.body.length;
  etagCache.set(key, entry);
  etagCacheBytes += entry.body.length;
  while (etagCacheBytes > MAX_ETAG_CACHE_BYTES && etagCache.size > 0) {
    const oldest = etagCache.keys().next().value as string | undefined;
    if (oldest === undefined) break;
    const removed = etagCache.get(oldest);
    if (removed) etagCacheBytes -= removed.body.length;
    etagCache.delete(oldest);
  }
}

function clearETagCache() {
  etagCache.clear();
  etagCacheBytes = 0;
}

// Writes are usually scoped to one resource family (tasks/*, system/*, ...).
// Dropping only that family keeps the rest of the ETag cache warm instead of
// forcing every open page to revalidate after one mutation.
function invalidateETagForPath(path: string) {
  const clean = path.split("?")[0] || "";
  const seg = clean.split("/").filter(Boolean)[0];
  if (!seg) {
    clearETagCache();
    return;
  }
  const needle = `|/${seg}`;
  for (const key of Array.from(etagCache.keys())) {
    if (key.includes(needle)) {
      const removed = etagCache.get(key);
      if (removed) etagCacheBytes -= removed.body.length;
      etagCache.delete(key);
    }
  }
}

// Coalesce concurrent identical GETs (page + sidebar + prefetch often ask for
// the same endpoint on mount). Only GETs are shared; mutations stay individual.
const inFlightGets = new Map<string, Promise<unknown>>();

const REQUEST_TIMEOUT_MS = 30_000;

export async function http<T>(path: string, init?: RequestInit): Promise<T> {
  if (MOCK) {
    // **动态 import**：mock 层有 6.7k 行（含演示数据），静态 import 会被无条件打进
    // 生产包——实测它让一个含 acme.com 等演示数据的 181KB chunk 随首屏下发。
    // MOCK 是构建期常量，写成 if (MOCK) 里的动态 import，打包器才能把它整块消掉。
    const { mockHandle } = await import("@/lib/mock/handler");
    return mockHandle<T>(init?.method ?? "GET", path, init?.body ?? null);
  }
  const method = (init?.method ?? "GET").toUpperCase();
  if (method !== "GET" || init?.signal) {
    return doHttp<T>(path, init);
  }
  const key = `${getToken() ?? ""}|${method}|${path}|${JSON.stringify(init?.headers ?? {})}`;
  const existing = inFlightGets.get(key);
  if (existing) return existing as Promise<T>;
  const pending = doHttp<T>(path, init).finally(() => {
    inFlightGets.delete(key);
  });
  inFlightGets.set(key, pending);
  return pending;
}

async function doHttp<T>(path: string, init?: RequestInit): Promise<T> {
  const token = getToken();
  const method = (init?.method ?? "GET").toUpperCase();
  const isGet = method === "GET";
  const cacheKey = `${token ?? ""}|${path}`;
  const cached = isGet ? etagCache.get(cacheKey) : undefined;

  const controller = new AbortController();
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, REQUEST_TIMEOUT_MS);
  const external = init?.signal;
  const onExternalAbort = () => controller.abort();
  if (external) {
    if (external.aborted) controller.abort();
    else external.addEventListener("abort", onExternalAbort, { once: true });
  }
  let r: Response;
  try {
    r = await fetch(`/api${path}`, {
      ...init,
      signal: controller.signal,
      cache: init?.cache ?? (isGet ? "no-cache" : undefined),
      headers: {
        ...(init?.body ? { "Content-Type": "application/json" } : {}),
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
        ...(init?.headers as Record<string, string> | undefined),
        ...(cached ? { "If-None-Match": cached.etag } : {}),
      },
    });
  } catch (err) {
    if (timedOut) throw new HttpError("请求超时，请稍后重试", 408);
    throw err;
  } finally {
    clearTimeout(timer);
    if (external) external.removeEventListener("abort", onExternalAbort);
  }
  if (r.status === 401) {
    clearETagCache();
    if (typeof window !== "undefined") {
      localStorage.removeItem("blade_token");
      document.cookie = "blade_token=; path=/; max-age=0";
      // 登录页自己就在 /login：再跳一次会整页重载，把刚算出来的错误提示冲掉。
      if (window.location.pathname !== "/login") window.location.href = "/login";
    }
    throw new HttpError("未授权", 401);
  }
  if (r.status === 304) {
    // A 304 without a locally cached body means the cache was evicted between
    // requests; drop the conditional header and retry once (direct call to avoid
    // re-entering the in-flight map with the same key).
    if (cached) return JSON.parse(cached.body) as T;
    etagCache.delete(cacheKey);
    return doHttp<T>(path, init);
  }
  if (!r.ok) {
    const fallback = `${init?.method ?? "GET"} ${path}: ${r.status}`;
    let message = fallback;
    try {
      const payload = (await r.json()) as { error?: unknown };
      if (typeof payload.error === "string" && payload.error.trim()) {
        message = payload.error.trim();
      }
    } catch {
      // Keep the status-based fallback for empty or non-JSON error responses.
    }
    throw new HttpError(message, r.status);
  }
  if (!isGet) invalidateETagForPath(path);
  if (r.status === 204) return undefined as T;
  if (!isGet) return r.json();
  const etag = r.headers.get("ETag");
  if (!etag) {
    etagCache.delete(cacheKey);
    return r.json();
  }
  const body = await r.text();
  cacheETag(cacheKey, { etag, body });
  return JSON.parse(body) as T;
}

// sseUrl builds a URL for Server-Sent Events streams.
//
// Production (static export / Docker): the Go backend serves the web UI *and* the
// SSE streams on the same port, so we default to a same-origin (relative) URL.
// This is what makes reverse-proxy deploys work: a page loaded from
// https://<domain>/ connects to https://<domain>/api/..., which the proxy forwards
// to the backend — no need to expose :9898 publicly. Hardcoding :9898 here used to
// break exactly that (https://<domain>:9898/... is unreachable when only 443 is open).
//
// Dev (next dev): SSE must NOT go through the Next.js `/api` rewrite — that proxy
// buffers the streamed response, so event frames never reach the browser (the
// EventSource opens but receives 0 messages). So in dev only we connect straight
// to the Go backend on :9898, whose CORS is open.
//
// Override either default with NEXT_PUBLIC_SSE_BASE (set it to "" to force same-origin).

// SSE 的凭据放进查询串：EventSource 不支持自定义头，而跨源请求带不上同站 cookie
// （SameSite=Lax）。同源时也**始终**带 token——服务端 extractToken 只在
// Accept: text/event-stream 的 GET 上接受 ?token=，这正是 EventSource 的请求形态。
//
// 不能只依赖 blade_token cookie：cookie 可能因换 host（localhost ↔ 127.0.0.1 ↔ 反代域名）、
// 清理站点数据或旧版本登录而缺失；此时 fetch 仍能用 Authorization 头正常工作，只有
// EventSource 会静默 401 并无限重连，表现为「页面必须刷新才能看到新内容」。
// 查询串只在 EventSource 请求里出现，不会进浏览器历史；反向代理若记录 $request，
// 建议在 access log 里对 token 参数脱敏。
export function sseUrl(path: string): string {
  const base =
    process.env.NEXT_PUBLIC_SSE_BASE ??
    (process.env.NODE_ENV !== "production" && typeof window !== "undefined"
      ? `${window.location.protocol}//${window.location.hostname}:9898`
      : "");
  const token = getToken();
  const sep = path.includes("?") ? "&" : "?";
  return token ? `${base}${path}${sep}token=${encodeURIComponent(token)}` : `${base}${path}`;
}

async function checkManualImages(scope: string, id: string, attachments?: ChatAttachment[]) {
  if (!attachments?.some(isChatImage)) return;
  const r = await http<{ status: string; model: string }>(`/chat/vision?${new URLSearchParams({ scope, id })}`);
  if (r.status !== "supported") throw new Error(`${r.model} 尚未通过图片测试，请先点击「测试读图」。`);
}

const get = <T>(p: string, init?: RequestInit) => http<T>(p, init);
const post = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "POST", body: body ? JSON.stringify(body) : undefined });
const put = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "PUT", body: body ? JSON.stringify(body) : undefined });
const patch = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "PATCH", body: body ? JSON.stringify(body) : undefined });
const del = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "DELETE", body: body ? JSON.stringify(body) : undefined });

// Go serializes nil slices as JSON null — coerce to [].
const arr = <T>(x: T[] | null | undefined): T[] => x ?? [];
const tq = (task?: string, sep: "?" | "&" = "?") => (task ? `${sep}task=${encodeURIComponent(task)}` : "");

// findingFilterParams 把发现页的筛选条件序列化成 query string。列表 / 分组 /
// 资产树 / 导出共用同一份,新增筛选项只改这里(后端也只解析这一份)。
function findingFilterParams(q: Omit<FindingQuery, "page" | "pageSize">): URLSearchParams {
  const p = new URLSearchParams();
  if (q.severity && q.severity !== "all") p.set("severity", q.severity);
  if (q.status && q.status !== "all") p.set("status", q.status);
  if (q.vulnclass && q.vulnclass !== "all") p.set("vulnclass", q.vulnclass);
  if (q.task && q.task !== "all") p.set("task_id", q.task);
  if (q.query?.trim()) p.set("q", q.query.trim());
  if (q.sort) p.set("sort", q.sort);
  if (q.timeDirection) p.set("time_direction", q.timeDirection);
  if (q.assetScope) p.set("asset_scope", q.assetScope);
  return p;
}

function interceptPageQuery(page: number, size: number, filter: InterceptApprovalFilter) {
  const query = new URLSearchParams({ page: String(page), size: String(size) });
  if (filter.status) query.set("status", filter.status);
  if (filter.decision_source) query.set("decision_source", filter.decision_source);
  return query.toString();
}

export const api = {
  metrics: (signal?: AbortSignal) => get<RuntimeMetrics>("/metrics", { signal }),
  cacheDiagnostics: (
    filters: { task?: string; worker?: string; cache?: string; before?: number },
    signal?: AbortSignal,
  ) =>
    get<CacheDiagnostics>(
      `/diagnostics/cache?${new URLSearchParams(
        Object.entries(filters)
          .filter(([, v]) => v !== undefined && v !== "")
          .map(([k, v]) => [k, String(v)]),
      )}`,
      { signal },
    ),
  setCacheDiagnostics: (fields: { enabled?: boolean; seconds?: number; clear?: boolean }) =>
    post<CacheTraceState>("/diagnostics/cache", fields),
  probeCacheStickiness: (profileId?: string) =>
    post<CacheStickinessProbeResult>("/diagnostics/cache/probe", profileId ? { profile_id: profileId } : {}),

  // 后端应用版本号（release 时由 ldflags 注入，默认 "dev"）。
  // health 只回 ok（P42 去指纹：免认证端点不自报家门）；版本走需登录的 /system/info。
  health: (init?: RequestInit) => get<{ ok: boolean }>("/health", init),
  systemInfo: (init?: RequestInit) =>
    get<{
      ok: boolean;
      service: string;
      version: string;
      security_posture?: {
        agent_user_isolation?: { enabled?: boolean; user?: string };
        file_guard?: { installed?: boolean; roots?: number };
        env_scrub_enabled?: boolean;
        model_platform_admin?: boolean;
        scope_mode?: string;
      };
    }>("/system/info", init),

  // ---- auth ----
  authStatus: () => get<{ initialized: boolean }>("/auth/status"),
  login: (username: string, password: string) => post<{ token: string }>("/auth/login", { username, password }),
  authAccount: () => get<{ username: string }>("/auth/account"),
  initPassword: (password: string, username?: string) =>
    post<{ token: string; username?: string }>("/auth/init", username ? { password, username } : { password }),
  changeUsername: (password: string, newUsername: string) =>
    post<{ ok: boolean; username: string; token: string }>("/auth/change-username", {
      password,
      new_username: newUsername,
    }),
  changePassword: (oldPassword: string, newPassword: string) =>
    post<{ ok: boolean; tokens_revoked?: boolean; warning?: string }>("/auth/change-password", {
      old_password: oldPassword,
      new_password: newPassword,
    }),

  // ---- tasks ----
  // 不带参数 = 全量（仪表盘/编排等需要完整列表的调用方）；带 page/size 走服务端
  // 过滤、排序与分页，任务列表页只用当页数据。
  tasks: (
    params?: {
      page?: number;
      size?: number;
      q?: string;
      status?: string;
      category?: string;
      sort?: string;
      dir?: "asc" | "desc";
    },
    signal?: AbortSignal,
  ) => {
    const qs = new URLSearchParams();
    if (params) {
      for (const [key, value] of Object.entries(params)) {
        if (value !== undefined && value !== "") qs.set(key, String(value));
      }
    }
    const suffix = qs.toString();
    return get<{ tasks: Task[]; active: string; total?: number; filtered?: number; page?: number; size?: number }>(
      `/tasks${suffix ? `?${suffix}` : ""}`,
      { signal },
    ).then((r) => ({
      tasks: arr(r.tasks),
      active: r.active ?? "",
      total: r.total,
      filtered: r.filtered,
      page: r.page,
      size: r.size,
    }));
  },
  task: (id: string, signal?: AbortSignal) => get<Task>(`/tasks/${encodeURIComponent(id)}`, { signal }),
  cloneTask: (id: string) => post<Task>(`/tasks/${encodeURIComponent(id)}/clone`, {}),
  saveTaskTemplate: (id: string) => post<TaskTemplate>(`/tasks/${encodeURIComponent(id)}/template`, {}),
  taskRelations: (id: string) =>
    get<{ items: TaskRelationRef[] }>(`/tasks/${encodeURIComponent(id)}/relations`).then((r) => arr(r.items)),
  compareTasks: (ids: string[]) =>
    get<{ items: TaskCompareRow[] }>(`/tasks/compare?ids=${encodeURIComponent(ids.join(","))}`).then((r) =>
      arr(r.items),
    ),
  createTask: (input: {
    name?: string;
    categoryId?: number;
    description: string;
    goal: string;
    llmProfileIds?: number[];
    sourceTaskIds?: string[];
    companyIds?: number[];
    timeoutSeconds?: number;
    seedFirstIntent?: boolean;
    planHeartbeatSeconds?: number;
    coverageEnabled?: boolean;
    taskMode?: "coverage" | "reachability";
    assetScopePolicy?: "exact" | "target";
    lootExecEnabled?: boolean;
    credentialAttemptBudget?: number; // -1=继承全局，0=不限
    interceptRules?: AssetInterceptRuleInput[];
    // 每任务并发覆盖（0/省略 = 跟随全局）；只在首次启动固化。
    workerCount?: number;
    // 任务备注（≤2000 字）。
    remark?: string;
    appMode?: "standard" | "mobile";
    appSamplePaths?: string[];
    appExtraHosts?: string[];
    mobileDeviceId?: string;
    mobileProxyMode?: string;
    mobilePullPackage?: string;
    startPaused?: boolean;
  }) =>
    post<Task>("/tasks", {
      name: input.name ?? "",
      category_id: input.categoryId ?? null,
      description: input.description,
      goal: input.goal,
      llm_profile_ids: input.llmProfileIds ?? [],
      source_task_ids: input.sourceTaskIds ?? [],
      company_ids: input.companyIds ?? [],
      timeout_seconds: input.timeoutSeconds ?? 0,
      seed_first_intent: input.seedFirstIntent ?? false,
      plan_heartbeat_seconds: input.planHeartbeatSeconds ?? 0, // 0 = 后端归一到默认 600(10min)
      coverage_enabled: input.coverageEnabled ?? true, // 默认开;false=关闭资产覆盖度功能
      task_mode: input.taskMode ?? "coverage", // coverage=全面覆盖 | reachability=单点打穿
      asset_scope_policy: input.assetScopePolicy ?? "target", // 默认 target：目标所属全资产自动可测
      loot_exec_enabled: input.lootExecEnabled ?? false,
      credential_attempt_budget: input.credentialAttemptBudget,
      intercept_rules: input.interceptRules ?? [], // 任务级资产拦截规则
      worker_count: input.workerCount ?? 0,
      remark: input.remark ?? "",
      app_mode: input.appMode ?? "standard",
      app_sample_paths: input.appSamplePaths ?? [],
      app_extra_hosts: input.appExtraHosts ?? [],
      mobile_device_id: input.mobileDeviceId ?? "",
      mobile_proxy_mode: input.mobileProxyMode ?? "usb_reverse",
      mobile_pull_package: input.mobilePullPackage ?? "",
      start_paused: input.startPaused ?? false,
    }),
  taskCategories: () => get<{ categories: TaskCategory[] }>("/task-categories").then((r) => arr(r.categories)),
  updateTask: (
    id: string,
    input: {
      name?: string;
      pinned?: boolean;
      remark?: string;
      asset_scope_policy?: "exact" | "target";
      loot_exec_enabled?: boolean;
      credential_attempt_budget?: number;
      worker_count?: number;
    },
  ) => patch<Task>(`/tasks/${id}`, input),
  findingCaseRows: (q: FindingQuery) => {
    const p = findingFilterParams(q);
    p.set("page", String(q.page));
    p.set("limit", String(q.pageSize));
    return get<FindingCaseListPage>(`/exploration/finding-case-rows?${p.toString()}`);
  },
  findingCases: (taskId: string) =>
    get<{ items: FindingCase[] }>(`/exploration/finding-cases?task_id=${encodeURIComponent(taskId)}`).then((r) =>
      arr(r.items),
    ),
  findingCaseStats: (taskId: string) =>
    get<FindingCaseStats>(`/exploration/finding-cases/stats?task_id=${encodeURIComponent(taskId)}`),
  createFindingCase: (input: {
    task_id: number;
    title: string;
    reason: string;
    severity?: string;
    finding_ids: number[];
  }) => post<FindingCase>("/exploration/finding-cases", input),
  getFindingCase: (id: number) => get<FindingCase>(`/exploration/finding-cases/${id}`),
  updateFindingCaseReport: (
    id: number,
    input: { report: string; title?: string; severity?: string; severity_reason?: string; version: number },
  ) => patch<FindingCase>(`/exploration/finding-cases/${id}`, input),
  findingCaseSuggestions: (taskId: string) =>
    get<{ items: FindingCaseSuggestion[] }>(
      `/exploration/finding-case-suggestions?task_id=${encodeURIComponent(taskId)}`,
    ).then((r) => arr(r.items)),
  generateFindingCaseSuggestions: (taskId: string) =>
    post<{ created: number }>(`/exploration/finding-case-suggestions?task_id=${encodeURIComponent(taskId)}`, {}),
  acceptFindingCaseSuggestion: (id: number) =>
    post<FindingCase>(`/exploration/finding-case-suggestions/${id}/accept`, {}),
  dismissFindingCaseSuggestion: (id: number, reason: string) =>
    post<{ ok: boolean }>(`/exploration/finding-case-suggestions/${id}/dismiss`, { reason }),
  blockFindingCasePair: (input: { task_id: number; finding_ids: number[]; reason: string }) =>
    post<{ ok: boolean }>("/exploration/finding-case-blocks", input),
  removeFindingCaseMember: (caseId: number, findingId: number, reason: string) =>
    del<{ ok: boolean }>(
      `/exploration/finding-cases/${caseId}/members/${findingId}?reason=${encodeURIComponent(reason)}`,
    ),
  findingCaseCandidates: (findingId: string | number, taskId: string | number) =>
    get<{ items: FindingCaseCandidate[]; count: number }>(
      `/exploration/findings/${encodeURIComponent(String(findingId))}/case-candidates?task_id=${encodeURIComponent(String(taskId))}`,
    ).then((r) => arr(r.items)),
  renameTask: (id: string, name: string) => patch<Task>(`/tasks/${id}`, { name }),
  pinTask: (id: string, pinned: boolean) => patch<Task>(`/tasks/${id}`, { pinned }),
  createTaskCategory: (name: string) => post<TaskCategory>("/task-categories", { name }),
  updateTaskCategoryPreset: (
    id: number,
    preset: {
      seed_first_intent?: boolean;
      default_coverage_enabled?: boolean;
      default_task_mode?: "coverage" | "reachability";
    },
  ) => patch<TaskCategory>(`/task-categories/${id}/preset`, preset),
  renameTaskCategory: (id: number, name: string) => patch<TaskCategory>(`/task-categories/${id}`, { name }),
  deleteTaskCategory: (id: number) => del<{ deleted: number }>(`/task-categories/${id}`),
  updateTaskCategory: (taskId: string, categoryId?: number) =>
    patch<Task>(`/tasks/${taskId}/category`, { category_id: categoryId ?? null }),
  // categoryId 省略/undefined = 移出分类（后端收到 null）
  updateTasksCategory: (taskIds: string[], categoryId?: number) =>
    post<{ items: BatchCategoryItem[]; category: TaskCategory | null }>("/tasks/category/batch", {
      task_ids: taskIds,
      category_id: categoryId ?? null,
    }),
  taskTemplates: () => get<{ templates: TaskTemplate[] }>("/task-templates").then((r) => arr(r.templates)),
  createTaskTemplate: (
    input: Pick<TaskTemplate, "name" | "description" | "goal" | "category_id" | "intercept_rules">,
  ) => post<TaskTemplate>("/task-templates", input),
  updateTaskTemplate: (
    id: number,
    input: Partial<Pick<TaskTemplate, "name" | "description" | "goal" | "category_id" | "intercept_rules">>,
  ) => patch<TaskTemplate>(`/task-templates/${id}`, input),
  deleteTaskTemplate: (id: number) => del<{ deleted: number }>(`/task-templates/${id}`),
  updateTaskLLMProfiles: (id: string, llmProfileIds: number[], activeLLMProfileId?: number) =>
    put<{
      id: string;
      llm_profile_ids: number[];
      active_llm_profile_id?: number;
      llm_failover_state: string;
      reopened_intents: number;
      switch_event?: Activity;
    }>(`/tasks/${id}/llm`, {
      llm_profile_ids: llmProfileIds,
      active_llm_profile_id: activeLLMProfileId ?? null,
    }),
  deleteTask: (id: string, options: DeleteTaskOptions) => del<DeleteTaskResult>(`/tasks/${id}`, options),
  controlTask: (id: string, action: "pause" | "resume") =>
    post<{ id: string; paused: boolean; queued: boolean; status: string }>(`/tasks/${id}/control`, { action }),
  controlTasksBatch: (taskIds: string[], action: "pause" | "resume") =>
    post<{ items: BatchControlItem[] }>("/tasks/control/batch", { task_ids: taskIds, action }),
  taskArchives: (input?: { page?: number; size?: number; q?: string; state?: string }) => {
    const query = new URLSearchParams();
    query.set("page", String(input?.page ?? 1));
    query.set("size", String(input?.size ?? 20));
    if (input?.q) query.set("q", input.q);
    if (input?.state) query.set("state", input.state);
    return get<TaskArchivePage>(`/task-archives?${query.toString()}`).then((response) => ({
      ...response,
      items: arr(response.items),
    }));
  },
  taskArchive: (id: number) => get<TaskArchive>(`/task-archives/${id}`),
  archiveTask: (id: string) => post<TaskArchive>(`/tasks/${id}/archive`),
  archiveTasks: (taskIds: string[]) =>
    post<{ items: ArchiveBatchItem[] }>("/tasks/archive/batch", { task_ids: taskIds }),
  restoreTaskArchive: (id: number) => post<TaskArchive>(`/task-archives/${id}/restore`),
  restoreTaskArchives: (archiveIds: number[]) =>
    post<{ items: ArchiveBatchItem[] }>("/task-archives/restore/batch", { archive_ids: archiveIds }),
  deleteTaskArchive: (id: number) => del<TaskArchive>(`/task-archives/${id}`),
  deleteTaskArchives: (archiveIds: number[]) =>
    post<{ items: ArchiveBatchItem[] }>("/task-archives/delete/batch", { archive_ids: archiveIds }),
  controlIntent: (
    taskId: string,
    intentId: string,
    action: "pause" | "resume" | "cancel",
    reason?: string,
    // cancel 专用:soft(默认,假删除,意图置 deleted + 记删除原因)| hard(真删除,级联移除独占子孙)。
    mode?: "soft" | "hard",
  ) =>
    post<{
      id: number;
      state: "paused" | "open" | "deleted" | "";
      deleted?: { intents: number; facts: number; findings: number; activities: number };
    }>(`/tasks/${taskId}/intents/${intentId}/control`, { action, reason: reason ?? "", mode: mode ?? "soft" }),
  // 运行中的 Worker → 实时注入（steered=true，下一步动作前生效）；
  // 已暂停的 → 续发（steered 缺省，消息作为下一轮输入）。
  sendWorkerMessage: (taskId: string, intentId: string, message: string, requestId: string) =>
    post<{
      id: number;
      state: "running";
      accepted: true;
      steered?: boolean;
      request_id: string;
    }>(`/tasks/${taskId}/intents/${intentId}/messages`, { message, request_id: requestId }),
  sendPlannerMessage: (taskId: string, message: string, requestId?: string) =>
    post<PlannerMessageResult>(`/tasks/${encodeURIComponent(taskId)}/planner/messages`, {
      message,
      request_id: requestId ?? "",
    }),
  plannerStatus: (taskId: string) =>
    get<{ running: boolean; queued: number }>(`/tasks/${encodeURIComponent(taskId)}/planner/status`),
  stopPlanner: (taskId: string) => post<{ status: string }>(`/tasks/${encodeURIComponent(taskId)}/planner/stop`, {}),
  resetPlannerContext: (taskId: string, clearTodos = false, reason = "") =>
    post<PlannerContextResetResult>(`/tasks/${encodeURIComponent(taskId)}/planner/context/reset`, {
      clear_todos: clearTodos,
      reason,
    }),
  taskLLMResolution: (id: string) => get<TaskLLMResolutions>(`/tasks/${id}/llm/resolution`),
  // 重跑一条没跑成功的意图(blocked/exhausted/stopped/no_output)：置回 open，worker 会重新认领、从头再跑。
  rerunIntent: (taskId: string, intentId: string) =>
    post<{ id: string; reopened: number }>(`/tasks/${taskId}/intents/${intentId}/rerun`),
  // 批量重跑本任务全部 blocked 意图（一次网络/LLM 断连导致多条 blocked 时一键全部重试）。
  rerunBlocked: (taskId: string) => post<{ id: string; reopened: number }>(`/tasks/${taskId}/intents/rerun-blocked`),
  setActive: (id: string) => post<{ active: string }>("/active", { id }),
  // ---- stats ----
  stats: (task?: string, signal?: AbortSignal) => get<Stats>(`/stats${tq(task)}`, { signal }),
  taskScheduling: (id: string, intentId?: string) =>
    get<SchedulingReport>(`/tasks/${id}/scheduling${intentId ? `?intent_id=${encodeURIComponent(intentId)}` : ""}`),
  taskPlannerState: (id: string) => get<TaskPlannerState>(`/tasks/${encodeURIComponent(id)}/planner-state`),
  taskWorkerSlots: (id: string) =>
    get<WorkerSlotsResponse>(`/tasks/${encodeURIComponent(id)}/worker-slots`).then((r) => ({
      slots: arr(r.slots),
      count: r.count ?? 0,
    })),
  taskLeadTraces: (id: string, state = "", offset = 0) => {
    const query = new URLSearchParams({ limit: String(LEAD_TRACE_PAGE_SIZE), offset: String(offset) });
    if (state) query.set("state", state);
    return get<LeadTraceReport>(`/tasks/${id}/leads?${query}`);
  },
  dashboardSummary: (signal?: AbortSignal) =>
    get<DashboardSummary>("/dashboard", { signal }).then((r) => ({
      ...r,
      tasks_by_status: r.tasks_by_status ?? {},
      recent_tasks: arr(r.recent_tasks),
      token_by_profile: arr(r.token_by_profile),
      daily_tokens: arr(r.daily_tokens),
      llm_pool: r.llm_pool
        ? {
            ...r.llm_pool,
            members: arr(r.llm_pool.members),
          }
        : undefined,
    })),
  // 资产测试覆盖度(粗估，供参考)：范围内资产被 fact 碰过的占比 + 按类型的 总数/已测。
  taskCoverage: (id: string) =>
    get<{
      enabled: boolean; // 资产覆盖度功能是否开启；false 时其余字段为零值
      scope_rows: number;
      denominator: number;
      tested: number;
      pct: number | null;
      by_type: { type: string; total: number; tested: number }[];
    }>(`/tasks/${id}/coverage`),
  // 资产覆盖图：范围内全部资产 + 连接用的根域名/公司节点，含 tested/in_scope。
  taskCoverageGraph: (id: string) => get<CoverageGraphData>(`/tasks/${id}/coverage-graph`),
  // 全局 llm_usage 聚合（仪表盘唯一 token 计量台账）：按 profile 总量 + 按 UTC 日分桶 + 精确总计。
  usageStats: (days = 365) =>
    get<UsageStats>(`/tokens/usage?days=${days}`).then((r) => ({
      by_profile: arr(r?.by_profile),
      daily: arr(r?.daily),
      summary: r?.summary,
    })),
  costs: (days = 30) => get<CostSummary>(`/costs?days=${days}`),
  costBudgets: () => get<{ items: CostBudget[] }>("/cost-budgets").then((r) => arr(r.items)),
  saveCostBudget: (body: {
    scope_type: "company" | "campaign";
    scope_id: number;
    budget_usd: number;
    alert_pct: number;
  }) => put<CostBudget>("/cost-budgets", body),
  deleteCostBudget: (scopeType: "company" | "campaign", scopeID: number) =>
    del<{ ok: boolean }>(`/cost-budgets/${scopeType}/${scopeID}`),
  llmPrices: () => get<{ items: LLMPrice[] }>("/llm/prices").then((r) => arr(r.items)),
  saveLLMPrices: (items: LLMPrice[]) => put<{ items: LLMPrice[] }>("/llm/prices", { items }).then((r) => arr(r.items)),
  llmHolidays: (year?: number) =>
    get<{ items: import("./types").HolidayCalendarEntry[]; years: number[] }>(
      year ? `/llm/holidays?year=${year}` : "/llm/holidays",
    ).then((r) => ({ items: arr(r?.items), years: arr(r?.years) })),
  upsertLLMHoliday: (entry: { day: string; kind: "holiday" | "workday"; name: string }) =>
    post<{ ok: boolean }>("/llm/holidays", entry),
  deleteLLMHoliday: (day: string) => del<{ ok: boolean }>(`/llm/holidays/${encodeURIComponent(day)}`),
  resetLLMHolidays: () => post<{ ok: boolean }>("/llm/holidays/reset", {}),
  // ---- 目标管理（总览）----
  // 本任务全部目标（text/vulnclass/state）。
  taskGoals: (id: string) =>
    get<{ goals: TaskGoal[] | null }>(`/tasks/${id}/goals`).then((response) => ({ goals: arr(response.goals) })),
  goalProofs: (id: string, goalId: string, before: string, signal: AbortSignal, history = false) => {
    const qs = new URLSearchParams();
    if (history) qs.set("history", "1");
    if (before) qs.set("before", before);
    const suffix = qs.toString();
    return get<GoalProofPage>(`/tasks/${id}/goals/${goalId}/proofs${suffix ? `?${suffix}` : ""}`, { signal });
  },
  // 人工新增目标：写入图谱并通知 planner、复活任务。
  addGoal: (id: string, text: string, vulnclass?: string) =>
    post<TaskGoal>(`/tasks/${id}/goals`, { text, vulnclass: vulnclass ?? "" }),
  // 人工修改目标文本（及 vulnclass）：通知 planner「由 old 变为 new」、复活任务。
  updateGoal: (id: string, goalId: string, text: string, vulnclass?: string) =>
    patch<TaskGoal>(`/tasks/${id}/goals/${goalId}`, { text, vulnclass: vulnclass ?? "" }),
  // 人工删除目标（硬删除）：通知 planner，删除不复活任务。
  deleteGoal: (id: string, goalId: string) => del<{ ok: boolean }>(`/tasks/${id}/goals/${goalId}`),
  // 人工放弃目标（open→abandoned，理由必填）：目标保留在图上，只是不再阻断收官；不复活任务。
  abandonGoal: (id: string, goalId: string, reason: string) =>
    post<TaskGoal>(`/tasks/${id}/goals/${goalId}/abandon`, { reason }),

  // ---- 战略提示（总览）----
  // 本任务的提示：active 全量 + 最近一窗 consumed。
  taskHints: (id: string) =>
    get<{ hints: TaskHint[] | null }>(`/tasks/${id}/hints`).then((response) => ({ hints: arr(response.hints) })),
  // 人工新增提示：写入图谱并立即唤醒 planner（不复活任务）；可锚定资产。
  addTaskHint: (id: string, text: string, assetIds?: number[]) =>
    post<TaskHint>(`/tasks/${id}/hints`, { text, asset_ids: assetIds ?? [] }),
  // 修改待采纳提示文本，或 {state:"active"} 撤销采纳。
  updateTaskHint: (id: string, hintId: string, body: { text?: string; state?: "active" }) =>
    patch<TaskHint>(`/tasks/${id}/hints/${hintId}`, body),
  // 再次提醒 planner（不改内容/状态）。
  remindTaskHint: (id: string, hintId: string) => post<{ ok: boolean }>(`/tasks/${id}/hints/${hintId}/remind`, {}),
  // 人工删除提示（active/consumed 都可删）。
  deleteTaskHint: (id: string, hintId: string) => del<{ ok: boolean }>(`/tasks/${id}/hints/${hintId}`),

  // ---- 遗留物台账（总览）----
  taskArtifacts: (id: string) =>
    get<{ artifacts: TaskArtifact[] | null; risk_accepted?: boolean }>(`/tasks/${id}/artifacts`).then((r) => ({
      artifacts: arr(r.artifacts),
      riskAccepted: !!r.risk_accepted,
    })),
  // 人工销账：必须给清理证据（与 agent 的 mark_artifact_cleared 同一条门）。
  clearTaskArtifact: (id: string, artifactId: string, evidence: string, note?: string) =>
    post<TaskArtifact>(`/tasks/${id}/artifacts/${artifactId}/cleared`, { evidence, note: note ?? "" }),
  // 接受「带着遗留物交付」的风险：理由必填，落成一条进报告语境的 fact。
  acceptTaskArtifactRisk: (id: string, reason: string) =>
    post<{ ok: boolean; fact_id: string; risk_accepted: boolean }>(`/tasks/${id}/artifacts/accept-risk`, { reason }),

  // ---- 目标侧痕迹台账 ----
  taskFootprints: (id: string) =>
    get<{ footprints: TaskFootprint[] | null; counts?: Record<string, number>; total?: number }>(
      `/tasks/${id}/footprints`,
    ).then((r) => ({ footprints: arr(r.footprints), counts: r.counts ?? {}, total: r.total ?? 0 })),
  scanTaskFootprints: (id: string) =>
    post<{
      commands_scanned: number;
      created: number;
      updated: number;
      reopened: number;
      uncovered: number;
      skipped_blocked: number;
      commands_without_result: number;
      uncovered_samples?: string[];
    }>(`/tasks/${id}/footprints/scan`, {}),
  clearTaskFootprint: (id: string, fid: string, evidence: string, note?: string) =>
    post<TaskFootprint>(`/tasks/${id}/footprints/${fid}/cleared`, { evidence, note: note ?? "" }),
  acceptTaskFootprintRisk: (id: string, fid: string, reason: string) =>
    post<TaskFootprint>(`/tasks/${id}/footprints/${fid}/accept-risk`, { reason }),
  markTaskFootprintNotFound: (id: string, fid: string, evidence: string, note?: string) =>
    post<TaskFootprint>(`/tasks/${id}/footprints/${fid}/not-found`, { evidence, note: note ?? "" }),
  cleanupTaskFootprints: (id: string, ids: string[]) =>
    post<{ ok: boolean; intents: number[]; footprints: number; skipped?: number; paused: boolean }>(
      `/tasks/${id}/footprints/cleanup`,
      { ids: ids.map(Number) },
    ),

  // ---- 操作约束管理（总览）----
  // 本任务全部操作约束（allow/deny）。
  taskConstraints: (id: string) =>
    get<{ constraints: TaskConstraint[] | null }>(`/tasks/${id}/constraints`).then((response) => ({
      constraints: arr(response.constraints),
    })),
  // 新增约束（不通知 planner，下一轮规划自然读到）。
  addConstraint: (id: string, text: string, kind: TaskConstraint["kind"]) =>
    post<TaskConstraint>(`/tasks/${id}/constraints`, { text, kind }),
  // 修改约束（文本 + allow/deny）。
  // 改约束会撤掉它编译出的规则（语义变了就不该继续按旧规则拦），返回撤销条数。
  updateConstraint: (id: string, constraintId: string, text: string, kind: TaskConstraint["kind"]) =>
    patch<{ constraint: TaskConstraint; dropped_rules: number }>(`/tasks/${id}/constraints/${constraintId}`, {
      text,
      kind,
    }),
  // P18：编译（只读预览）与应用（落库为任务级规则 / 授权范围）。
  compileConstraint: (id: string, constraintId: string) =>
    post<ConstraintCompileResult>(`/tasks/${id}/constraints/${constraintId}/compile`, {}),
  applyConstraint: (id: string, constraintId: string) =>
    post<ConstraintCompileResult>(`/tasks/${id}/constraints/${constraintId}/apply`, {}),
  // 删除约束。
  deleteConstraint: (id: string, constraintId: string) =>
    del<{ ok: boolean }>(`/tasks/${id}/constraints/${constraintId}`),

  // ---- P23 公司级知识 ----
  companyKnowledge: (companyId: number) =>
    get<{ knowledge: CompanyKnowledge[] | null; active: number; total: number }>(
      `/companies/${companyId}/knowledge`,
    ).then((r) => ({ knowledge: arr(r.knowledge), active: r.active ?? 0, total: r.total ?? 0 })),
  // 废弃必须给理由（后来人最需要的就是这句）；恢复清空理由。
  // 指纹打法库（全局）
  playbooks: (params?: {
    q?: string;
    status?: string;
    kind?: string;
    barrier?: string;
    limit?: number;
    offset?: number;
  }) => {
    const qs = new URLSearchParams();
    if (params?.q) qs.set("q", params.q);
    if (params?.status) qs.set("status", params.status);
    if (params?.kind) qs.set("kind", params.kind);
    if (params?.barrier) qs.set("barrier", params.barrier);
    if (params?.limit) qs.set("limit", String(params.limit));
    if (params?.offset) qs.set("offset", String(params.offset));
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return get<{ playbooks: Playbook[] | null; total: number }>(`/playbooks${suffix}`).then((r) => ({
      playbooks: arr(r.playbooks),
      total: r.total ?? 0,
    }));
  },
  playbook: (id: number) => get<Playbook>(`/playbooks/${id}`),
  playbookRevisions: (id: number) =>
    get<{ revisions: PlaybookRevision[] | null }>(`/playbooks/${id}/revisions`).then((r) => ({
      revisions: arr(r.revisions),
    })),
  restorePlaybookRevision: (id: number, revisionId: number) =>
    post<Playbook>(`/playbooks/${id}/revisions/${revisionId}/restore`, {}),
  exportPlaybooks: async () => {
    const token = getToken();
    const r = await fetch("/api/playbooks/export", { headers: token ? { Authorization: `Bearer ${token}` } : {} });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `playbooks-${new Date().toISOString().slice(0, 10)}.json`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  importPlaybooks: (items: Playbook[]) =>
    post<{ created: number; updated: number; failed: number; errors?: string[] }>("/playbooks/import", { items }),
  // Markdown 打法导入：先让当前激活 LLM 总结成草稿，人工确认后再落库。
  playbooksImportMDPreview: (payload: { filename: string; content: string; llm_profile_id?: number }) =>
    post<PlaybookMDPreview>("/playbooks/import-md/preview", payload),
  playbooksImportMDCommit: (drafts: PlaybookDraft[]) =>
    post<{ created: number; skipped: number; failed: number; errors?: string[] }>("/playbooks/import-md/commit", {
      drafts,
    }),
  // 手动让「打法沉淀」agent 复盘本任务（历史任务不会因触发水位补发）。
  distillTaskPlaybook: (id: string) => post<{ ok: boolean; status: string }>(`/tasks/${id}/distill-playbook`, {}),
  setPlaybookStatus: (id: number, status: "active" | "deprecated", reason = "") =>
    patch<Playbook>(`/playbooks/${id}`, { status, reason }),
  // 人工编辑内容/指纹/手法键；统计与最近验证时间不受影响。
  updatePlaybook: (
    id: number,
    input: {
      fingerprint: PlaybookFingerprint;
      technique_key: string;
      title: string;
      summary: string;
      steps: string;
      evidence: string;
      confidence: string;
      card_kind?: string;
      barriers?: string[];
    },
  ) => put<Playbook>(`/playbooks/${id}`, input),

  // ---- CVE 库（全局）----
  cves: (params?: {
    q?: string;
    status?: string;
    severity?: string;
    language?: string;
    has_exploit?: boolean;
    limit?: number;
    offset?: number;
  }) => {
    const qs = new URLSearchParams();
    if (params?.q) qs.set("q", params.q);
    if (params?.status) qs.set("status", params.status);
    if (params?.severity) qs.set("severity", params.severity);
    if (params?.language) qs.set("language", params.language);
    if (params?.has_exploit !== undefined) qs.set("has_exploit", String(params.has_exploit));
    if (params?.limit) qs.set("limit", String(params.limit));
    if (params?.offset) qs.set("offset", String(params.offset));
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return get<{ cves: CVE[] | null; total: number }>(`/cves${suffix}`).then((r) => ({
      cves: arr(r.cves),
      total: r.total ?? 0,
    }));
  },
  cve: (id: number) => get<CVE>(`/cves/${id}`),
  exportCVEs: async () => {
    const token = getToken();
    const r = await fetch("/api/cves/export", { headers: token ? { Authorization: `Bearer ${token}` } : {} });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `cves-${new Date().toISOString().slice(0, 10)}.json`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  importCVEs: (items: CVE[]) =>
    post<{ created: number; updated: number; failed: number; errors?: string[] }>("/cves/import", { items }),
  createCVE: (input: CVEInput) => post<CVE>("/cves", input),
  updateCVE: (id: number, input: CVEInput) => put<CVE>(`/cves/${id}`, input),
  setCVEStatus: (id: number, status: "active" | "deprecated", reason = "") =>
    patch<CVE>(`/cves/${id}`, { status, reason }),
  deleteCVE: (id: number) => del<{ ok: boolean }>(`/cves/${id}`),
  deleteCVEs: (ids: number[]) =>
    post<{ items: { id: number; ok: boolean; error?: string }[] }>("/cves/delete/batch", { ids }),
  uploadCVEScript: async (id: number, file: File, language?: string): Promise<CVE> => {
    const fd = new FormData();
    fd.append("file", file);
    if (language) fd.append("language", language);
    const token = getToken();
    const r = await fetch(`/api/cves/${id}/script`, {
      method: "POST",
      body: fd,
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error || `上传失败(${r.status})`);
    return body as CVE;
  },
  clearCVEScript: (id: number) => del<CVE>(`/cves/${id}/script`),
  // 审计报告导入：只抽取预览，保存仍走 createCVE，保证与手工录入同一套校验/去重。
  previewCVEImport: (text: string, filename = "") => post<CVEImportPreview>("/cves/import/preview", { text, filename }),

  deprecateCompanyKnowledge: (companyId: number, id: number, reason: string) =>
    patch<CompanyKnowledge>(`/companies/${companyId}/knowledge/${id}`, { status: "deprecated", reason }),
  restoreCompanyKnowledge: (companyId: number, id: number) =>
    patch<CompanyKnowledge>(`/companies/${companyId}/knowledge/${id}`, { status: "active" }),
  // 从发现详情页沉淀（与 Agent 的 promote_knowledge 工具同一条判定与写入路径）。
  promoteFindingKnowledge: (
    findingId: number | string,
    input: { company_id: number; kind?: string; summary?: string; detail?: string; confidence?: string },
  ) => post<CompanyKnowledge>(`/findings/${findingId}/promote-knowledge`, input),
  promoteFindingPlaybook: (findingId: number | string) =>
    post<FindingPlaybookPromoteResult>(`/findings/${findingId}/promote-playbook`, {}),

  // ---- P22 计划任务 ----
  taskSchedules: () => get<{ schedules: TaskSchedule[] | null }>(`/task-schedules`).then((r) => arr(r.schedules)),
  createTaskSchedule: (input: {
    name: string;
    enabled: boolean;
    task_spec?: ScheduleTaskSpec;
    frequency: ScheduleFrequency;
    action?: "create" | "start" | "pause" | "resume";
    target_task_id?: string;
    timezone?: string;
    auto_pause_date?: string;
    auto_pause_at?: string;
  }) => post<TaskSchedule>(`/task-schedules`, input),
  updateTaskSchedule: (
    id: number,
    input: {
      name?: string;
      enabled?: boolean;
      task_spec?: ScheduleTaskSpec;
      frequency?: ScheduleFrequency;
      action?: "create" | "start" | "pause" | "resume";
      target_task_id?: string;
      timezone?: string;
      auto_pause_date?: string;
      auto_pause_at?: string;
    },
  ) => patch<TaskSchedule>(`/task-schedules/${id}`, input),
  deleteTaskSchedule: (id: number) => del<{ deleted: boolean }>(`/task-schedules/${id}`),
  // 立即按规格建一个任务（额外一次运行，不改排期）。
  runTaskScheduleNow: (id: number) => post<{ task_id: string; note: string }>(`/task-schedules/${id}/run`, {}),
  // 计划任务触发历史（schedule_runs，按 scheduled_at 倒序分页）。
  taskScheduleRuns: (id: number, page = 1, size = 20) =>
    get<{ runs?: ScheduleRun[] | null; total?: number; page?: number; size?: number }>(
      `/task-schedules/${id}/runs?page=${page}&size=${size}`,
    ).then((r) => ({ ...r, runs: arr(r?.runs), total: typeof r?.total === "number" ? r.total : 0 })),

  // ---- 全局战果与凭据台账（只读） ----
  loot: (params: {
    kind?: string;
    state?: string;
    task?: string;
    company?: number;
    campaign?: number;
    page?: number;
    size?: number;
  }) => {
    const q = new URLSearchParams();
    if (params.kind) q.set("kind", params.kind);
    if (params.state) q.set("state", params.state);
    if (params.task) q.set("task", params.task);
    if (params.company) q.set("company", String(params.company));
    if (params.campaign) q.set("campaign", String(params.campaign));
    q.set("page", String(params.page ?? 1));
    q.set("size", String(params.size ?? 50));
    return get<{ items: LootItem[] | null; total: number; page: number; size: number }>(`/loot?${q.toString()}`).then(
      (r) => ({ ...r, items: arr(r.items) }),
    );
  },
  lootExport: async (
    params: { kind?: string; state?: string; task?: string; company?: number; campaign?: number },
    format: "csv" | "json",
  ) => {
    const q = new URLSearchParams();
    if (params.kind) q.set("kind", params.kind);
    if (params.state) q.set("state", params.state);
    if (params.task) q.set("task", params.task);
    if (params.company) q.set("company", String(params.company));
    if (params.campaign) q.set("campaign", String(params.campaign));
    q.set("format", format);
    await downloadAuthedBlob(`/api/loot/export?${q.toString()}`, `战果台账.${format}`);
  },
  credentialAttempts: (params: { task?: string; host?: string; account?: string; page?: number; size?: number }) => {
    const q = new URLSearchParams();
    if (params.task) q.set("task", params.task);
    if (params.host) q.set("host", params.host);
    if (params.account) q.set("account", params.account);
    q.set("page", String(params.page ?? 1));
    q.set("size", String(params.size ?? 50));
    return get<{ items: CredentialAttempt[] | null; total: number; page: number; size: number }>(
      `/credential-attempts?${q.toString()}`,
    ).then((r) => ({ ...r, items: arr(r.items) }));
  },
  // ---- P0 执行面：凭据工作台 / 据点 / 隧道 ----
  credentialsWorkbench: (params: {
    task?: string;
    company?: number;
    campaign?: number;
    state?: string;
    host?: string;
    service?: string;
    lifecycle?: string;
    verified?: boolean;
    q?: string;
    page?: number;
    size?: number;
  }) => {
    const qs = new URLSearchParams();
    if (params.task) qs.set("task", params.task);
    if (params.company) qs.set("company", String(params.company));
    if (params.campaign) qs.set("campaign", String(params.campaign));
    if (params.state) qs.set("state", params.state);
    if (params.host) qs.set("host", params.host);
    if (params.service) qs.set("service", params.service);
    if (params.lifecycle) qs.set("lifecycle", params.lifecycle);
    if (params.verified !== undefined) qs.set("verified", String(params.verified));
    if (params.q) qs.set("q", params.q);
    qs.set("page", String(params.page ?? 1));
    qs.set("size", String(params.size ?? 50));
    return get<{ items: CredentialWorkbenchItem[] | null; total: number; page: number; size: number }>(
      `/credentials?${qs.toString()}`,
    ).then((r) => ({ ...r, items: arr(r.items) }));
  },
  credentialChecks: (id: number, limit = 50) =>
    get<{ items: CredentialCheckItem[] | null }>(`/credentials/${id}/checks?limit=${limit}`).then((r) => ({
      ...r,
      items: arr(r.items),
    })),
  recordCredentialCheck: (
    id: number,
    body: {
      host: string;
      port?: number;
      service?: string;
      protocol?: string;
      result: "verified" | "failed" | "locked" | "expired" | "unknown";
      evidence?: string;
      note?: string;
      observed_at?: string;
      valid_until?: string;
    },
  ) => post<{ ok: boolean; check_id: number; lifecycle: string }>(`/credentials/${id}/checks`, body),
  verifyCredentialIntent: (id: number, description?: string) =>
    post<{ ok: boolean; intent_id: number; queued: boolean; description: string }>(`/credentials/${id}/verify-intent`, {
      description: description ?? "",
    }),
  markCredentialLost: (id: number, body: { reason: string; evidence: string }) =>
    post<{ ok: boolean }>(`/credentials/${id}/lost`, body),
  batchMarkCredentialsLost: (ids: number[], body: { reason: string; evidence: string }) =>
    post<{ updated: number; errors: { id: number; error: string }[] }>("/credentials/batch-lost", {
      ids,
      ...body,
    }),
  footholdsWorkbench: (params: {
    task?: string;
    company?: number;
    campaign?: number;
    state?: string;
    host?: string;
    q?: string;
    page?: number;
    size?: number;
  }) => {
    const qs = new URLSearchParams();
    if (params.task) qs.set("task", params.task);
    if (params.company) qs.set("company", String(params.company));
    if (params.campaign) qs.set("campaign", String(params.campaign));
    if (params.state) qs.set("state", params.state);
    if (params.host) qs.set("host", params.host);
    if (params.q) qs.set("q", params.q);
    qs.set("page", String(params.page ?? 1));
    qs.set("size", String(params.size ?? 50));
    return get<{ items: FootholdWorkbenchItem[] | null; total: number; page: number; size: number }>(
      `/footholds?${qs.toString()}`,
    ).then((r) => ({ ...r, items: arr(r.items) }));
  },
  footholdCheckIntent: (id: number, description?: string) =>
    post<{ ok: boolean; intent_id: number; queued: boolean; description: string }>(`/footholds/${id}/check-intent`, {
      description: description ?? "",
    }),
  markFootholdLost: (id: number, body: { reason: string; evidence: string }) =>
    post<{ ok: boolean }>(`/footholds/${id}/lost`, body),
  tunnels: (limit = 100) =>
    get<{ items: TunnelItem[] | null }>(`/tunnels?limit=${limit}`).then((r) => ({ ...r, items: arr(r.items) })),
  cancelExecution: (eid: number, reason: string) => post<{ ok: boolean }>(`/executions/${eid}/cancel`, { reason }),

  credentialAttemptsExport: async (
    params: { task?: string; host?: string; account?: string },
    format: "csv" | "json",
  ) => {
    const q = new URLSearchParams();
    if (params.task) q.set("task", params.task);
    if (params.host) q.set("host", params.host);
    if (params.account) q.set("account", params.account);
    q.set("format", format);
    await downloadAuthedBlob(`/api/credential-attempts?${q.toString()}`, `凭据尝试.${format}`);
  },

  // ---- P21 情报源 ----
  // 测试连接：用当前设置打一次源的信息接口，回显账号与剩余额度（不回显 key）。
  testIntelSource: (provider?: string, accountId?: string) =>
    post<IntelTestResult>(`/settings/intel/test`, { provider: provider ?? "", account_id: accountId ?? "" }),
  // 查询台账 + 今日用量（设置页展示与排障）。
  intelQueries: () => get<IntelQueryList>(`/settings/intel/queries`),
  // ---- 任务级资产拦截/允许规则（总览）----
  // 疑似诱饵/消耗型蜜罐被动流量指纹与复核台账（review_only，不自动停任务）。
  honeypotReviews: (id: string, status = "") =>
    get<{ items: HoneypotReview[] }>(
      `/tasks/${id}/honeypot/reviews${status ? `?status=${encodeURIComponent(status)}` : ""}`,
    ).then((r) => arr(r.items)),
  scanHoneypotSignals: (id: string) =>
    post<{ signals: Record<string, unknown>[]; reviews: HoneypotReview[]; review_only: boolean }>(
      `/tasks/${id}/honeypot/scan`,
      {},
    ),
  reviewHoneypotSignal: (id: string, rid: number, input: { status: HoneypotReview["status"]; note?: string }) =>
    patch<HoneypotReview>(`/tasks/${id}/honeypot/reviews/${rid}`, input),
  taskInterceptRules: (id: string) =>
    get<{ rules: AssetInterceptRule[] | null }>(`/tasks/${id}/intercept-rules`).then((r) => arr(r.rules)),
  createTaskInterceptRule: (id: string, rule: AssetInterceptRuleInput) =>
    post<AssetInterceptRule>(`/tasks/${id}/intercept-rules`, rule),
  updateTaskInterceptRule: (id: string, ruleId: number, rule: AssetInterceptRuleInput) =>
    put<AssetInterceptRule>(`/tasks/${id}/intercept-rules/${ruleId}`, rule),
  deleteTaskInterceptRule: (id: string, ruleId: number) =>
    del<{ deleted: boolean }>(`/tasks/${id}/intercept-rules/${ruleId}`),
  toggleTaskInterceptRule: (id: string, ruleId: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/tasks/${id}/intercept-rules/${ruleId}/toggle`, { enabled }),

  // 本任务测试范围列表（含继承自来源任务的范围）。
  taskScope: (id: string) => get<{ scope: TaskScopeRow[] }>(`/tasks/${id}/scope`),
  // 手动新增一条测试范围（kind=company/root_domain/subdomain/ip/cidr）。
  addTaskScope: (id: string, kind: string, value: string, reason?: string) =>
    post<TaskScopeRow>(`/tasks/${id}/scope`, { kind, value, reason }),
  // 删除本任务的一条测试范围。
  deleteTaskScope: (id: string, scopeId: number) => del<{ ok: boolean }>(`/tasks/${id}/scope/${scopeId}`),
  // 某资产在本任务里关联的意图 / 事实 / 发现（覆盖图节点抽屉用）。
  taskAssetRefs: (id: string, assetId: number) => get<CoverageAssetRefs>(`/tasks/${id}/asset-refs?asset_id=${assetId}`),

  // ---- workspace file manager (workDir) ----
  workspaceList: (path = "", signal?: AbortSignal) =>
    get<WorkspaceListing>(`/workspace/list?path=${encodeURIComponent(path)}`, { signal }),
  workspaceRead: (path: string, signal?: AbortSignal) =>
    get<WorkspaceFile>(`/workspace/read?path=${encodeURIComponent(path)}`, { signal }),
  workspaceWrite: (path: string, content: string, version?: string) =>
    post<{ ok: boolean; path: string; version: string }>(`/workspace/write`, { path, content, version }),
  workspaceMkdir: (path: string) => post<{ ok: boolean; path: string }>(`/workspace/mkdir`, { path }),
  workspaceDelete: (path: string) => del<{ ok: boolean }>(`/workspace/delete?path=${encodeURIComponent(path)}`),
  workspaceUploadCheck: (path: string, names: string[]) =>
    post<{ conflicts: WorkspaceConflict[] }>("/workspace/upload-check", { path, names }),
  workspaceUpload: async (dir: string, files: File[], expectedVersions: Record<string, string> = {}) => {
    if (MOCK) return { uploaded: files.length };
    const fd = new FormData();
    for (const f of files) fd.append("file", f);
    fd.append("expected_versions", JSON.stringify(expectedVersions));
    const token = getToken();
    const r = await fetch(`/api/workspace/upload?path=${encodeURIComponent(dir)}`, {
      method: "POST",
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      body: fd,
    });
    if (!r.ok) {
      const payload = (await r.json().catch(() => ({}))) as {
        error?: string;
        conflicts?: WorkspaceConflict[];
        uploaded?: number;
      };
      if (r.status === 409)
        throw new WorkspaceUploadConflict(
          `${payload.error ?? "文件覆盖需要重新确认"}${payload.uploaded ? `（已上传 ${payload.uploaded} 个文件）` : ""}`,
          payload.conflicts ?? [],
        );
      throw new HttpError(
        `${payload.error ?? `上传失败: ${r.status}`}${payload.uploaded ? `（已上传 ${payload.uploaded} 个文件）` : ""}`,
        r.status,
      );
    }
    return r.json() as Promise<{ uploaded: number }>;
  },
  findingSrcCheck: (id: string, signal?: AbortSignal) =>
    get<FindingSrcCheck>(`/findings/${encodeURIComponent(id)}/src-report/check`, { signal }),
  // downloadSrcReport 下载单条发现的 SRC 交付件（md 简报 / docx 可提交件）。
  // 服务端按 src-dig 报告规范渲染 8 块骨架；文件名取 Content-Disposition（= 漏洞标题）。
  downloadSrcReport: async (findingId: string, format: "md" | "docx") => {
    const token = getToken();
    const path =
      format === "docx" ? `/api/findings/${findingId}/src-report.docx` : `/api/findings/${findingId}/src-report`;
    const r = await fetch(path, { headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) } });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    let name = `finding-${findingId}.${format}`;
    const cd = r.headers.get("Content-Disposition") ?? "";
    const m = /filename\*=UTF-8''([^;]+)/i.exec(cd);
    if (m) {
      try {
        name = decodeURIComponent(m[1]);
      } catch {
        /* 保留回退文件名 */
      }
    }
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },

  // P19 批量交付：先取交付计划（清单/证据门/疑似重复），再下载整包。
  taskSrcBatch: (id: string) => get<TaskSrcBatchPlan>(`/tasks/${id}/src-batch`),
  downloadTaskSrcZip: async (id: string) => {
    const token = getToken();
    const r = await fetch(`/api/tasks/${id}/src-report.zip`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    let name = `task-${id}-交付包.zip`;
    const cd = r.headers.get("Content-Disposition") ?? "";
    const m = /filename\*=UTF-8''([^;]+)/i.exec(cd);
    if (m) {
      try {
        name = decodeURIComponent(m[1]);
      } catch {
        /* 保留回退文件名 */
      }
    }
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },

  workspaceDownload: async (path: string) => {
    let blob: Blob;
    if (MOCK) {
      blob = new Blob([`（demo）${path} 的下载内容示例。`], { type: "text/plain" });
    } else {
      const token = getToken();
      const r = await fetch(`/api/workspace/download?path=${encodeURIComponent(path)}`, {
        headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      });
      if (!r.ok) throw new Error(`下载失败: ${r.status}`);
      blob = await r.blob();
    }
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = path.split("/").pop() || "download";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },

  // ---- assets ----
  // Server-side paginated: pass limit/offset, get back the page + full match total.
  assets: (type = "", limit = 50, offset = 0, filters: { status?: string; provider?: string } = {}) => {
    const p = new URLSearchParams({ type, limit: String(limit), offset: String(offset) });
    if (filters.status) p.set("status", filters.status);
    if (filters.provider?.trim()) p.set("provider", filters.provider.trim());
    return get<{ count: number; total: number; assets: Asset[] }>(`/assets?${p}`).then((r) => ({
      assets: r?.assets ?? [],
      total: r?.total ?? r?.count ?? 0,
    }));
  },
  searchAssets: (
    dsl: string,
    type = "",
    limit = 50,
    offset = 0,
    filters: { status?: string; provider?: string } = {},
  ) => {
    const p = new URLSearchParams({ dsl, type, limit: String(limit), offset: String(offset) });
    if (filters.status) p.set("status", filters.status);
    if (filters.provider?.trim()) p.set("provider", filters.provider.trim());
    return get<{ count: number; total: number; assets: Asset[] }>(`/assets?${p}`).then((r) => ({
      assets: r?.assets ?? [],
      total: r?.total ?? r?.count ?? 0,
    }));
  },
  assetCounts: (taskId = "") =>
    get<Record<string, number>>(`/assets/counts${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ""}`),
  assetDetail: (id: string | number, taskId = "") =>
    get<AssetDetail>(
      `/assets/${encodeURIComponent(String(id))}${taskId ? `?task_id=${encodeURIComponent(taskId)}` : ""}`,
    ),
  updateAssetLifecycle: (id: number, fields: { status?: string; provider?: string }) =>
    patch<{ ok: boolean }>(`/assets/${id}`, fields),
  reattributeCompanies: () => post<{ ok: boolean }>("/companies/reattribute", {}),
  downloadAssetsCSV: async (opts: { type?: string; dsl?: string; status?: string; provider?: string } = {}) => {
    const p = new URLSearchParams({ format: "csv" });
    if (opts.type) p.set("type", opts.type);
    if (opts.dsl?.trim()) p.set("dsl", opts.dsl.trim());
    if (opts.status) p.set("status", opts.status);
    if (opts.provider?.trim()) p.set("provider", opts.provider.trim());
    const token = getToken();
    const r = await fetch(`/api/assets/export?${p}`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const disp = r.headers.get("Content-Disposition") ?? "";
    const m = disp.match(/filename="?([^"]+)"?/);
    const filename = m?.[1] ?? "assets.csv";
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  globalSearch: (q: string, limit = 5) =>
    get<GlobalSearchResponse>(`/search?q=${encodeURIComponent(q)}&limit=${limit}`),
  deleteAssets: (ids: number[]) =>
    http<{ deleted: number }>("/assets", { method: "DELETE", body: JSON.stringify({ ids }) }),
  // CSV 目标清单导入。同一份 CSV 喂两条路径：preview 只读、import 才写——所以
  // 「预览说会新增 N 条」与「导入真的新增几条」出自服务端同一段代码。
  previewAssetImport: (csv: string, taskId = 0) =>
    post<AssetImportPreview>("/assets/import/preview", { csv, task_id: taskId }),
  importAssets: (csv: string, taskId = 0) => post<AssetImportResult>("/assets/import", { csv, task_id: taskId }),
  // AD 攻击路径（P32）：把 BloodHound/SharpHound 采集结果导进任务的图。与资产导入同规矩——
  // 预览只读、应用才写，两边出自服务端同一段代码。task_id 必填：图挂在任务的探索图上。
  previewADImport: (taskId: string, files: ADImportFile[]) =>
    post<ADImportPreview>("/ad/import/preview", { task_id: Number(taskId), files }),
  importAD: (taskId: string, files: ADImportFile[]) =>
    post<ADImportResult>("/ad/import", { task_id: Number(taskId), files }),
  // 云上枚举结果导入（P39）：与 AD 导入同一套契约、同一张图（所以路径视图能一起读）。
  // 平台**不持有云凭据**：枚举在凭据所在的地方做（aws-cli / kubectl），这里只读离线结果。
  previewCloudImport: (taskId: string, files: ADImportFile[]) =>
    post<ADImportPreview>("/cloud/import/preview", { task_id: Number(taskId), files }),
  importCloud: (taskId: string, files: ADImportFile[]) =>
    post<ADImportResult>("/cloud/import", { task_id: Number(taskId), files }),
  // 停机开关与作业时间窗的执行侧（P35）。停机**立即生效**（不等 scheduler tick）；
  // 解除与「继续全部」都不自动恢复任务，所以是两个独立动作。
  // 可检出性知识库一览（P38，只读）：让团队看得见这份清单覆盖到哪、边界在哪。
  opsecKnowledge: () => get<OpsecKnowledgeResponse>("/opsec/knowledge"),
  // 作业时间线（P37）：页面读的与导出的走服务端同一份装配（客户拿到的那份不该与界面对不上）。
  taskTimeline: (taskId: string, kinds = "", opts: { page?: number; size?: number; order?: "asc" | "desc" } = {}) => {
    const q = new URLSearchParams();
    if (kinds) q.set("kinds", kinds);
    if (opts.page) q.set("page", String(opts.page));
    if (opts.size) q.set("size", String(opts.size));
    if (opts.order) q.set("order", opts.order);
    const qs = q.toString();
    return get<TimelineResponse>(`/tasks/${encodeURIComponent(taskId)}/timeline${qs ? `?${qs}` : ""}`);
  },
  downloadTaskTimeline: async (taskId: string, kinds = "") => {
    const token = getToken();
    const r = await fetch(
      `/api/tasks/${encodeURIComponent(taskId)}/timeline.md${kinds ? `?kinds=${encodeURIComponent(kinds)}` : ""}`,
      { headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) } },
    );
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = `timeline-task-${taskId}.md`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },
  // 任务列表 CSV（服务端与列表同一份 DTO，打开就是完整列表而不是当前页）。
  downloadTasksCSV: async () => {
    const token = getToken();
    const r = await fetch("/api/tasks/export.csv", {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = "tasks.csv";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },
  // 审批记录 CSV：跟随当前任务/状态/判定来源筛选。
  downloadInterceptHistoryCSV: async (opts: { task?: string; filter?: InterceptApprovalFilter } = {}) => {
    const sp = new URLSearchParams();
    if (opts.task) sp.set("task", opts.task);
    if (opts.filter?.status) sp.set("status", opts.filter.status);
    if (opts.filter?.decision_source) sp.set("decision_source", opts.filter.decision_source);
    const qs = sp.toString();
    const token = getToken();
    const r = await fetch(`/api/intercept/history.csv${qs ? `?${qs}` : ""}`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = "approvals.csv";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },
  revealCredential: (nodeId: string, taskId: string) =>
    post<CredentialReveal>(`/credentials/${encodeURIComponent(nodeId)}/reveal?task=${encodeURIComponent(taskId)}`, {}),
  scopeEnforcement: () => get<ScopeEnforcement>("/scope/enforcement"),
  setKillSwitch: (on: boolean, reason = "") =>
    post<{ kill_switch: KillSwitchReceipt; tasks_paused: number; note: string; errors?: string[] }>(
      "/scope/kill-switch",
      { on, reason },
    ),
  resumeAllTasks: () => post<{ resumed: number; errors?: string[] }>("/scope/resume-all", {}),
  adPaths: (taskId: string, start = 0) =>
    get<ADPathsResponse>(`/tasks/${encodeURIComponent(taskId)}/ad-paths${start > 0 ? `?start=${start}` : ""}`),
  // task-scoped view of the same endpoint — server-side paginated like `assets`
  taskAssets: (taskId: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?task_id=${encodeURIComponent(taskId)}&type=${encodeURIComponent(type)}&limit=${limit}&offset=${offset}`,
    ).then((r) => ({ assets: r?.assets ?? [], total: r?.total ?? r?.count ?? 0 })),
  // DSL search scoped to a task — the backend forces the task_id filter, so it
  // always stays within that task's assets (same DSL grammar as `searchAssets`).
  searchTaskAssets: (taskId: string, dsl: string, type = "", limit = 50, offset = 0) =>
    get<{ count: number; total: number; assets: Asset[] }>(
      `/assets?task_id=${encodeURIComponent(taskId)}&dsl=${encodeURIComponent(dsl)}&type=${encodeURIComponent(type)}&limit=${limit}&offset=${offset}`,
    ).then((r) => ({ assets: r?.assets ?? [], total: r?.total ?? r?.count ?? 0 })),
  attachTaskAssets: (taskId: string, assetIds: number[], sourceSummary: string) =>
    post<TaskAssetMutation>(`/tasks/${taskId}/assets`, {
      asset_ids: assetIds,
      source_summary: sourceSummary,
    }),
  registerTaskAssetScopes: (taskId: string, scope: CompanyScopeRule[]) =>
    post<TaskAssetScopeMutation>(`/tasks/${taskId}/assets`, { scope }),
  detachTaskAsset: (taskId: string, assetId: number) => del<{ detached: number }>(`/tasks/${taskId}/assets/${assetId}`),
  taskIntentAssets: (taskId: string) =>
    get<{ assets: IntentAsset[] }>(`/tasks/${taskId}/intent-assets`).then((r) => arr(r.assets)),

  // ---- campaigns（战役：任务之上的一层；归属 + 聚合）----
  campaigns: () => get<{ campaigns: Campaign[] }>("/campaigns").then((r) => r?.campaigns ?? []),
  campaign: (id: number) => get<CampaignSummary>(`/campaigns/${id}`),
  createCampaign: (name: string, note = "") => post<Campaign>("/campaigns", { name, note }),
  updateCampaign: (
    id: number,
    body: {
      name?: string;
      note?: string;
      company_id?: number;
      goal?: string;
      scope?: Record<string, unknown>;
      phase?: string;
      status?: string;
      starts_at?: string;
      ends_at?: string;
      credential_attempt_budget?: number;
    },
  ) => patch<Campaign>(`/campaigns/${id}`, body),
  deleteCampaign: (id: number) => del<{ deleted: boolean; tasks_unbound: number }>(`/campaigns/${id}`),
  // 声明式：给出这次作业应当包含的全部任务，多退少补。
  setCampaignTasks: (id: number, taskIds: number[]) =>
    http<{ added: number[]; removed: number[] }>(`/campaigns/${id}/tasks`, {
      method: "PUT",
      body: JSON.stringify({ task_ids: taskIds }),
    }),

  // P1 编排面：阶段只是标签，不参与调度与 RoE。
  campaignPhases: (id: number) =>
    get<{ phases: CampaignPhase[] | null }>(`/campaigns/${id}/phases`).then((r) => arr(r.phases)),
  createCampaignPhase: (id: number, body: { name: string; position?: number; status?: string; note?: string }) =>
    post<CampaignPhase>(`/campaigns/${id}/phases`, body),
  updateCampaignPhase: (
    id: number,
    pid: number,
    body: { name: string; position?: number; status?: string; note?: string; starts_at?: string; ends_at?: string },
  ) => patch<CampaignPhase>(`/campaigns/${id}/phases/${pid}`, body),
  deleteCampaignPhase: (id: number, pid: number) => del<{ deleted: boolean }>(`/campaigns/${id}/phases/${pid}`),
  setCampaignTaskPhase: (id: number, tid: number, phaseId: number) =>
    patch<{ ok: boolean }>(`/campaigns/${id}/tasks/${tid}/phase`, { phase_id: phaseId }),
  campaignAttackChains: (id: number) => get<CampaignAttackChains>(`/campaigns/${id}/attack-chains`),
  downloadCampaignAttackChainsCSV: async (id: number) => {
    const token = getToken();
    const r = await fetch(`/api/campaigns/${id}/attack-chains?format=csv`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "campaign-attack-chains.csv";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  taskFollowUpIntent: (taskId: string, nodeId: number, description = "") =>
    post<{ ok: boolean; intent_id: number; queued: boolean; description: string }>(
      `/tasks/${taskId}/nodes/${nodeId}/follow-up-intent`,
      { description },
    ),
  pinTaskNode: (taskId: string, nodeId: number, pinned: boolean) =>
    post<{ ok: boolean; node_id: number; pinned: boolean }>(`/tasks/${taskId}/nodes/${nodeId}/pin`, { pinned }),
  vetoTaskNode: (taskId: string, nodeId: number, reason: string) =>
    post<{
      ok: boolean;
      node_id: number;
      kind: string;
      reason: string;
      reopened_goals?: number[];
      parked_intents?: number[];
      steered_intents?: number[];
    }>(`/tasks/${taskId}/nodes/${nodeId}/veto`, { reason }),
  setADObjectOwned: (
    taskId: string,
    oid: number,
    body: { owned: boolean; evidence?: string; source_loot_id?: number },
  ) => post<{ ok: boolean; owned: boolean; linked: boolean }>(`/tasks/${taskId}/ad-objects/${oid}/owned`, body),
  pursueADObject: (taskId: string, oid: number, description = "") =>
    post<{ ok: boolean; intent_id: number; queued: boolean; description: string }>(
      `/tasks/${taskId}/ad-objects/${oid}/pursue`,
      { description },
    ),
  batchFindingRetests: (findingIds: number[], notes = "") =>
    post<{
      items: {
        finding_id: number;
        retest_id?: number;
        conversation_id?: number;
        created?: boolean;
        state?: string;
        error?: string;
      }[];
    }>("/exploration/findings/retests/batch", { finding_ids: findingIds, notes }),
  egressStatus: () => get<EgressStatus>("/egress/status"),
  hostToolsInventory: () =>
    get<{ tools: HostToolStatus[] | null; note?: string }>("/host-tools/inventory").then((r) => ({
      ...r,
      tools: arr(r.tools),
    })),

  attackCoverage: (params: { task?: string; campaign?: number }) => {
    const qs = new URLSearchParams();
    if (params.task) qs.set("task", params.task);
    if (params.campaign) qs.set("campaign", String(params.campaign));
    return get<AttackCoverage>(`/exploration/attack-coverage?${qs.toString()}`);
  },
  setIntentTechniques: (taskId: string, nodeId: number, techniques: string[]) =>
    post<{ ok: boolean; techniques: string[] }>(`/tasks/${taskId}/nodes/${nodeId}/techniques`, { techniques }),

  recordDetection: (
    taskId: string,
    body: {
      summary: string;
      technique: string;
      result: "triggered" | "not_triggered" | "unknown";
      evidence: string;
      confidence: "high" | "medium" | "low";
      detail?: string;
      detector?: string;
      log_source?: string;
      time_window?: string;
      asset_ids?: number[];
      intent_id?: number;
    },
  ) => post<{ ok: boolean; detection_id: number }>(`/tasks/${taskId}/detections`, body),

  detectionMatrix: (params: { task?: string; campaign?: number }) => {
    const qs = new URLSearchParams();
    if (params.task) qs.set("task", params.task);
    if (params.campaign) qs.set("campaign", String(params.campaign));
    return get<DetectionMatrix>(`/exploration/detection-matrix?${qs.toString()}`);
  },
  downloadDetectionMatrixCSV: async (params: { task?: string; campaign?: number }) => {
    const qs = new URLSearchParams({ format: "csv" });
    if (params.task) qs.set("task", params.task);
    if (params.campaign) qs.set("campaign", String(params.campaign));
    const token = getToken();
    const r = await fetch(`/api/exploration/detection-matrix?${qs}`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "detection-matrix.csv";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },

  // ---- companies (企业 + 资产范围；归属唯一来源) ----
  companies: () => get<Company[]>("/companies").then(arr),
  companyOverview: (id: number) => get<CompanyOverview>(`/companies/${id}/overview`),
  createCompany: (name: string, scope: CompanyScopeRule[]) =>
    post<{ id: number; created: boolean; scope_added?: number; scope_invalid?: number; scope_errors?: string[] }>(
      "/companies",
      {
        name,
        scope,
      },
    ),
  addCompanyScope: (id: number, scope: CompanyScopeRule[], reason = "") =>
    post<CompanyScopeMutation>(`/companies/${id}/scope`, {
      scope,
      reason,
    }),
  updateCompanyScope: (id: number, scope: CompanyScopeRule[], reason = "") =>
    post<CompanyScopeMutation>(`/companies/${id}/scope`, {
      scope,
      reason,
      reset: true,
    }),
  deleteCompany: (id: number, deleteAssets = false) =>
    http<{ deleted: number; assets_deleted: number }>(`/companies/${id}`, {
      method: "DELETE",
      body: JSON.stringify({ delete_assets: deleteAssets }),
    }),

  // ---- exploration (per task) ----
  frontier: (task?: string) => get<TaskNode[]>(`/exploration/frontier${tq(task)}`).then(arr),
  // 图完整性体检：只读、按任务。未知任务是 404（调用方按"没有可体检的图"静默处理）。
  explorationInvariants: (task?: string) => get<GraphAuditReport>(`/exploration/invariants${tq(task)}`),
  findings: (task?: string) => get<Finding[]>(`/exploration/findings${tq(task)}`).then(arr),
  findingsPage: (q: FindingQuery) => {
    const p = findingFilterParams(q);
    p.set("page", String(q.page));
    p.set("limit", String(q.pageSize));
    return get<FindingsPage>(`/exploration/findings?${p.toString()}`);
  },
  findingGroups: (q: FindingQuery) => {
    const p = findingFilterParams(q);
    p.set("page", String(q.page));
    p.set("limit", String(q.pageSize));
    return get<FindingGroupsPage>(`/exploration/findings/groups?${p.toString()}`);
  },
  // findingAssetTree 取「按资产」视图的左侧树:只含有发现的资产及其祖先,
  // 节点带子树聚合计数。不分页——树是导航结构,一次取完。
  findingAssetTree: (q: Omit<FindingQuery, "page" | "pageSize">) =>
    get<FindingAssetTree>(`/exploration/findings/asset-tree?${findingFilterParams(q).toString()}`),
  findingStats: () => get<FindingStats>("/exploration/findings/stats"),
  // exportFindings 触发发现页导出并下载文件。scope=selected 时传 ids(finding_id 列表);
  // scope=filtered 时传当前筛选(沿用 FindingQuery 的筛选字段);scope=all 忽略筛选。
  exportFindings: async (opts: {
    format: "md-single" | "md-zip" | "csv" | "json";
    scope: "filtered" | "all" | "selected";
    filters?: Omit<FindingQuery, "page" | "pageSize">;
    ids?: string[];
    /** consolidated=同一漏洞文件夹合并成一份统一报告；省略=逐条（旧行为）。 */
    mode?: "consolidated" | "";
    /** 统一报告模式下是否同时附全部原始子报告。 */
    includeOriginals?: boolean;
  }) => {
    const p = new URLSearchParams({ format: opts.format, scope: opts.scope });
    if (opts.mode) p.set("mode", opts.mode);
    if (opts.includeOriginals) p.set("include_originals", "true");
    if (opts.scope === "selected") {
      p.set("ids", (opts.ids ?? []).join(","));
    } else if (opts.scope === "filtered" && opts.filters) {
      for (const [k, v] of findingFilterParams(opts.filters)) p.set(k, v);
    }
    const token = getToken();
    const r = await fetch(`/api/exploration/findings/export?${p.toString()}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`export: ${r.status}`);
    const blob = await r.blob();
    // 文件名优先取后端 Content-Disposition,取不到则用默认名。
    const disp = r.headers.get("Content-Disposition") ?? "";
    const m = disp.match(/filename="?([^"]+)"?/);
    const filename = m?.[1] ?? `findings-export`;
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  getFinding: (id: string, contextTaskId?: string) =>
    get<Finding>(
      `/exploration/findings/${id}${contextTaskId ? `?context_task=${encodeURIComponent(contextTaskId)}` : ""}`,
    ),
  findingTraffic: (id: string, contextTask?: string) =>
    get<FindingTraffic>(
      `/exploration/findings/${id}/traffic${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
    ),
  bindFindingTraffic: (id: string, traffic_refs: TrafficEvidenceRef[], contextTask?: string) =>
    post<FindingTraffic>(
      `/exploration/findings/${id}/traffic${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { traffic_refs },
    ),
  editFindingTraffic: (
    id: string,
    bindingId: string,
    version: number,
    fields: { role: TrafficEvidenceRole; note: string },
    contextTask?: string,
  ) =>
    patch<FindingTraffic>(
      `/exploration/findings/${id}/traffic/${bindingId}${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { version, ...fields },
    ),
  removeFindingTraffic: (id: string, bindingId: string, version: number, contextTask?: string) =>
    del<FindingTraffic>(
      `/exploration/findings/${id}/traffic/${bindingId}${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { version },
    ),
  orderFindingTraffic: (id: string, binding_ids: string[], version: number, contextTask?: string) =>
    http<FindingTraffic>(
      `/exploration/findings/${id}/traffic/order${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { method: "PUT", body: JSON.stringify({ binding_ids, version }) },
    ),
  findingTrafficDetail: (id: string, bindingId: string, contextTask?: string) =>
    get<FindingTrafficDetail>(
      `/exploration/findings/${id}/traffic/${bindingId}${contextTask ? `?context_task=${encodeURIComponent(contextTask)}` : ""}`,
    ),
  findingTrafficBody: (
    id: string,
    bindingId: string,
    side: "request" | "response",
    offset: number,
    contextTask?: string,
  ) =>
    get<EvidenceBodyPreview>(
      `/exploration/findings/${id}/traffic/${bindingId}/body?side=${side}&offset=${offset}${contextTask ? `&context_task=${encodeURIComponent(contextTask)}` : ""}`,
    ),
  downloadFindingTrafficBody: async (
    id: string,
    bindingId: string,
    side: "request" | "response",
    contextTask?: string,
  ) => {
    const token = getToken();
    const response = await fetch(
      `/api/exploration/findings/${id}/traffic/${bindingId}/body?side=${side}&download=1${contextTask ? `&context_task=${encodeURIComponent(contextTask)}` : ""}`,
      { headers: token ? { Authorization: `Bearer ${token}` } : {} },
    );
    if (!response.ok) {
      const error = await response.json().catch(() => ({ error: "下载失败" }));
      throw new Error(error.error ?? "下载失败");
    }
    const blob = await response.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `evidence-${bindingId}-${side}.bin`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  },
  // 漏洞链路:该漏洞节点回溯到任务初始节点的子图(节点 + 关系)。
  findingLineage: (id: string) => get<{ nodes: TaskNode[]; edges: Edge[] }>(`/exploration/findings/${id}/lineage`),
  setFindingStatus: (id: string, status: FindingStatus) => patch<Finding>(`/exploration/findings/${id}`, { status }),
  setFindingSeverity: (id: string, severity: Severity) => patch<Finding>(`/exploration/findings/${id}`, { severity }),
  // 一次保存漏洞的名称/类别/严重等级(发现列表行内编辑用),只传出现的字段。
  updateFinding: (
    id: string,
    fields: {
      name?: string;
      vulnclass?: string;
      severity?: Severity;
      status?: FindingStatus;
      confidence?: string;
      counterevidence?: string;
      proof_gap?: string;
      retract_reason?: string;
      assignee?: string;
      due_at?: string;
      cvss_score?: number;
      cve_ids?: string[];
      remediation?: string;
    },
  ) => patch<Finding>(`/exploration/findings/${id}`, fields),
  addFindingComment: (id: string, body: string) =>
    post<FindingComment>(`/exploration/findings/${encodeURIComponent(id)}/comments`, { body }),
  deleteFindingComment: (id: string, commentId: number) =>
    del<{ deleted: boolean }>(`/exploration/findings/${encodeURIComponent(id)}/comments/${commentId}`),
  // 删除漏洞:移除 findings 记录 + 来源探索节点(从发现列表/任务发现 Tab/探索图一并消失)。
  deleteFinding: (id: string) => del<{ deleted: boolean; id: number }>(`/exploration/findings/${id}`),
  findingRetests: (id: string) =>
    get<{ retests: FindingRetest[] }>(`/exploration/findings/${encodeURIComponent(id)}/retests`).then((r) =>
      arr(r.retests),
    ),
  activeFindingRetests: () =>
    get<{ retests: ActiveFindingRetest[] }>("/exploration/findings/retests/active").then((r) => arr(r.retests)),
  startFindingRetest: (id: string, notes: string) =>
    post<{ retest: FindingRetest; created: boolean }>(`/exploration/findings/${encodeURIComponent(id)}/retests`, {
      notes,
    }),
  deepenFinding: (id: string, description: string) =>
    post<FindingDeepenResponse>(`/exploration/findings/${id}/deepen`, { description }),
  intents: (task?: string) => get<TaskNode[]>(`/exploration/intents${tq(task)}`).then(arr),
  tokenStats: (task?: string) =>
    get<TokenStatsSnapshot>(`/exploration/tokens${tq(task)}`).then((r) => ({
      workers: arr(r.workers),
      sessions: arr(r.sessions),
      total: r.total,
      snapshot_cursor: r.snapshot_cursor,
    })),
  conversationTokens: () =>
    get<ConvTokenSummary[]>("/tokens/conversations")
      .then(arr)
      .catch(() => [] as ConvTokenSummary[]),
  explorationGraph: (task?: string) =>
    get<{ nodes: TaskNode[]; edges: Edge[]; total?: number; truncated?: boolean }>(`/exploration/graph${tq(task)}`),
  explorationNode: (id: string, task?: string) =>
    get<TaskNode>(`/exploration/nodes/${encodeURIComponent(id)}${tq(task)}`),
  explorationLedger: (task: string) =>
    get<ExplorationLedgerResponse>(`/exploration/ledger?task=${encodeURIComponent(task)}`),
  // 播报板:服务端按创建顺序分页的探索节点(默认最新在前)。
  explorationNodes: (task: string, query: ExplorationNodeQuery = {}) => {
    const q = new URLSearchParams();
    if (task) q.set("task", task);
    q.set("page", String(query.page ?? 1));
    q.set("size", String(query.size ?? 20));
    if (query.kinds?.length) q.set("kind", query.kinds.join(","));
    if (query.states?.length) q.set("state", query.states.join(","));
    if (query.q?.trim()) q.set("q", query.q.trim());
    if (query.order === "asc") q.set("order", "asc");
    return get<ExplorationNodePage>(`/exploration/nodes?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      total: r.total ?? 0,
      page: r.page ?? 1,
      size: r.size ?? query.size ?? 20,
      edges: arr(r.edges),
      refs: r.refs ?? {},
      assets: r.assets ?? {},
    }));
  },
  // 全局播报板：跨任务汇总，不展开边/邻居/资产；点行进任务详情会话。
  globalBroadcast: (query: GlobalBroadcastQuery = {}) => {
    const q = new URLSearchParams();
    q.set("page", String(query.page ?? 1));
    q.set("size", String(query.size ?? 30));
    if (query.kinds?.length) q.set("kind", query.kinds.join(","));
    if (query.states?.length) q.set("state", query.states.join(","));
    if (query.findingStatuses?.length) q.set("finding_status", query.findingStatuses.join(","));
    if (query.taskStates?.length) q.set("task_state", query.taskStates.join(","));
    if (query.q?.trim()) q.set("q", query.q.trim());
    if (query.order === "asc") q.set("order", "asc");
    if (query.task) q.set("task", query.task);
    if (query.since) q.set("since", String(query.since));
    if (query.until) q.set("until", String(query.until));
    return get<GlobalBroadcastPage>(`/broadcast?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      total: r.total ?? 0,
      page: r.page ?? 1,
      size: r.size ?? query.size ?? 30,
    }));
  },
  logsHistory: (before = 0, limit = 200) =>
    get<{
      items: { seq?: number; db_id?: number; ts: string; level: string; tag: string; text: string }[];
      has_more: boolean;
    }>(
      `/logs/history?${new URLSearchParams({ ...(before > 0 ? { before: String(before) } : {}), limit: String(limit) })}`,
    ),
  activity: (task?: string, opts?: { intent?: string; session?: string; since?: number; limit?: number }) => {
    const q = new URLSearchParams();
    if (task) q.set("task", task);
    if (opts?.intent) q.set("intent", opts.intent);
    if (opts?.session) q.set("session", opts.session);
    if (opts?.since) q.set("since", String(opts.since));
    if (opts?.limit) q.set("limit", String(opts.limit));
    return get<{ items: Activity[]; cursor: number }>(`/exploration/activity?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      cursor: r.cursor ?? 0,
    }));
  },
  activityDetail: (id: number, task?: string) => get<{ detail: string }>(`/exploration/activity/${id}${tq(task)}`),
  // Reverse-paginated session history. session = "main" | "plan" | "intent:<id>".
  // before=0 → latest page; before=<id> → the older page ending before that id.
  // snapshotCursor is the TASK-level max id at query time — open the task SSE at
  // since=snapshotCursor so history (id≤cursor) and the live tail (id>cursor) meet
  // gap-free. hasMore = still-older steps exist (drives scroll-up loading).
  activityHistory: (task: string, session: string, before = 0, limit = 200, signal?: AbortSignal) => {
    const q = new URLSearchParams({ session, limit: String(limit) });
    if (task) q.set("task", task);
    if (before > 0) q.set("before", String(before));
    return get<{
      items: Activity[];
      snapshot_cursor: number;
      earliest_cursor: number;
      has_more: boolean;
      // 整个会话的首步时间（与本次分页窗口无关）；缺省表示服务端没有可见行。
      first_activity?: string;
    }>(`/exploration/activity/history?${q.toString()}`, { signal }).then((r) => ({
      items: arr(r.items),
      snapshotCursor: r.snapshot_cursor ?? 0,
      earliestCursor: r.earliest_cursor ?? 0,
      hasMore: !!r.has_more,
      firstActivity: r.first_activity ?? "",
    }));
  },
  // Fixed N worker slots: sessions are reused across intents (no per-intent session).
  // Paged worker (intent) session list — reaches past the legacy fixed 300 cap.
  // before=0 → newest page; before=<id> → older page. has_more = older intents exist.
  intentsPage: (task: string, before = 0, limit = 300, options?: { excludeDeleted?: boolean }) => {
    const q = new URLSearchParams({ limit: String(limit) });
    if (task) q.set("task", task);
    q.set("before", String(before > 0 ? before : 0));
    q.set("page", "1"); // marker so the backend returns the paged {items,has_more} shape
    if (options?.excludeDeleted !== false) q.set("exclude_deleted", "1");
    return get<{ items: TaskNode[]; has_more: boolean }>(`/exploration/intents?${q.toString()}`).then((r) => ({
      items: arr(r.items),
      hasMore: !!r.has_more,
    }));
  },

  // Main-agent conversation segments of a task. Each segment is a resettable session
  // (clean transcript/context) over the same task; `current` is the writable one.
  mainSessions: (task: string) =>
    get<{ sessions: { seq: number; created_at: string }[]; current: number }>(
      `/exploration/main-sessions${tq(task)}`,
    ).then((r) => ({ sessions: arr(r.sessions), current: r.current ?? 0 })),
  // Start a fresh main-agent session segment (does not touch the task's graph/assets/goal).
  newMainSession: (task: string) =>
    post<{ seq: number; created_at: string; current: number }>(`/exploration/main-session/new${tq(task)}`),
  // Delete an extra main-agent session segment (seq >= 1; base segment 0 cannot be deleted).
  deleteMainSession: (task: string, seq: number) =>
    del<{ deleted: number; current: number }>(`/exploration/main-sessions/${seq}${tq(task)}`),

  // ---- traffic / audit / report / chat ----
  audit: (task?: string) => get<Audit>(`/audit${tq(task)}`),
  traffic: (
    page = 0,
    size = 100,
    host = "",
    method = "",
    q = "",
    opts: {
      body?: string;
      path?: string;
      status?: string;
      source?: string;
      excludeNoise?: boolean;
      respMin?: string;
      respMax?: string;
      sort?: string;
      order?: string;
    } = {},
  ) =>
    get<TrafficResp>(
      `/traffic?page=${page}&size=${size}` +
        (host ? `&host=${encodeURIComponent(host)}` : "") +
        (method && method !== "all" ? `&method=${encodeURIComponent(method)}` : "") +
        (q ? `&q=${encodeURIComponent(q)}` : "") +
        (opts.body ? `&body=${encodeURIComponent(opts.body)}` : "") +
        (opts.path ? `&path=${encodeURIComponent(opts.path)}` : "") +
        (opts.status && opts.status !== "all" ? `&status=${encodeURIComponent(opts.status)}` : "") +
        (opts.source && opts.source !== "all" ? `&source=${encodeURIComponent(opts.source)}` : "") +
        (opts.excludeNoise ? `&exclude_noise=1` : "") +
        (opts.respMin ? `&resp_min=${encodeURIComponent(opts.respMin)}` : "") +
        (opts.respMax ? `&resp_max=${encodeURIComponent(opts.respMax)}` : "") +
        (opts.sort ? `&sort=${encodeURIComponent(opts.sort)}` : "") +
        (opts.order ? `&order=${encodeURIComponent(opts.order)}` : ""),
    ),
  trafficExport: async (ids: string[], format: "curl" | "har", mask = true) => {
    const q = new URLSearchParams({ ids: ids.join(","), format, mask: mask ? "1" : "0" });
    const token = getToken();
    const r = await fetch(`/api/traffic/export?${q.toString()}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const disp = r.headers.get("Content-Disposition") ?? "";
    const m = disp.match(/filename="?([^"]+)"?/);
    const filename = m?.[1] ?? `traffic-export.${format === "har" ? "har" : "curl.txt"}`;
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  trafficExchange: (id: string) => get<TrafficDetail>(`/traffic/exchange?id=${encodeURIComponent(id)}`),
  downloadTrafficBlob: async (hash: string) => {
    const token = getToken();
    const r = await fetch(`/api/traffic/blob?hash=${encodeURIComponent(hash)}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) {
      const err = await r.json().catch(() => ({ error: `下载失败 (${r.status})` }));
      throw new Error(err.error ?? `下载失败 (${r.status})`);
    }
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${hash}.bin`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  trafficHosts: () => get<{ hosts: TrafficHost[] }>(`/traffic/hosts`),
  trafficDeleteHost: (host: string) => del<{ deleted: number }>(`/traffic?host=${encodeURIComponent(host)}`),
  trafficDeleteHosts: (hosts: string[]) => del<{ deleted: number }>(`/traffic/hosts`, { hosts }),
  // Purges every exchange and compacts the index; `reclaimed` is the bytes of
  // index handed back to the filesystem. Evidence bound to findings is kept.
  trafficDeleteAll: () => del<{ deleted: number; reclaimed: number }>(`/traffic/all`),

  // ---- app settings (runtime toggles) ----
  settings: (options?: { signal?: AbortSignal }) => get<Settings>(`/settings`, options),
  setSettings: (patch: Partial<Settings>) => put<Settings>(`/settings`, patch),
  // 切换 Clash 出口节点（服务端只选非 DIRECT 节点、验证出口 IP 变化，绝不直连）。
  rotateEgress: (reason?: string) =>
    post<{ ok: boolean; rotation: ClashRotation; status: ClashEgressStatus }>(`/settings/proxy/egress/rotate`, {
      reason: reason ?? "",
    }),
  // Clash Selector 节点目录（当前组全部安全叶子节点，供设置页直接指定）。
  clashNodes: (group?: string) => {
    const qs = new URLSearchParams();
    if (group) qs.set("group", group);
    return get<ClashNodeCatalog>(`/settings/proxy/clash/nodes${qs.toString() ? `?${qs}` : ""}`);
  },
  // 直接切到指定叶子节点；服务端验证组内成员、拒绝 DIRECT/REJECT，并返回实际出口 IP。
  selectClashNode: (input: { group: string; node: string; reason?: string }) =>
    post<{ ok: boolean; rotation: ClashRotation; status: ClashEgressStatus }>(`/settings/proxy/clash/select`, input),

  // 经指定代理查询出口 IP（只走代理，不直连）；leaked=出口 IP 与本机网卡地址相同。
  proxyEgressIPs: (proxies: string[]) =>
    post<{ results: { proxy: string; ip?: string; leaked?: boolean; error?: string }[] }>(`/settings/proxy/egress-ip`, {
      proxies,
    }),
  proxyProbe: () => post<{ status: ProxyPoolStatusPayload }>(`/settings/proxy/probe`, {}),
  proxyPin: (proxy: string) => post<{ status: ProxyPoolStatusPayload }>(`/settings/proxy/pin`, { proxy }),
  // Run a real "test" search with the given (or saved) config to verify it works.
  testWebSearch: (patch: {
    web_search_backend?: string;
    web_search_proxy?: string;
    web_search_searxng_url?: string;
    brave_search_api_key?: string;
    tavily_search_api_key?: string;
  }) => post<WebSearchTestResult>(`/settings/web-search/test`, patch),
  testOAST: (patch?: { oast_token?: string; oast_domain?: string }) =>
    post<{
      ok: boolean;
      subdomain?: string;
      domain: string;
      callback_base?: string;
      expires_at?: string;
      request_count?: number;
      elapsed_ms?: number;
      error?: string;
    }>(`/settings/oast/test`, patch ?? {}),
  provisionOASTSession: (patch?: { oast_domain?: string; enable?: boolean }) =>
    post<{
      ok: boolean;
      subdomain?: string;
      domain: string;
      callback_base?: string;
      url?: string;
      email?: string;
      expires_at?: string;
      error?: string;
      settings?: Settings;
    }>(`/settings/oast/provision`, patch ?? {}),
  searxngStatus: () => get<SearxngStatus>(`/settings/searxng`),
  saveSearxngConfig: (cfg: SearxngManagedConfig) => put<SearxngStatus>(`/settings/searxng`, cfg),
  installSearxng: (reinstall = false) => post<SearxngStatus>(`/settings/searxng/install`, { reinstall }),
  startSearxng: (opts?: { auto_install?: boolean; reinstall?: boolean }) =>
    post<SearxngStatus>(`/settings/searxng/start`, opts ?? { auto_install: true }),
  stopSearxng: () => post<SearxngStatus>(`/settings/searxng/stop`, {}),
  activateSearxng: () => post<SearxngStatus>(`/settings/searxng/activate`, {}),

  // ---- 漏洞 IM 推送 ----
  // 渠道是多实例资源（同一类型可配多个机器人、各有过滤规则），因此独立成组，
  // 不塞进扁平的 settings 键值里。
  // ---- API 令牌与审计 ----
  apiTokens: () => get<{ items: APIToken[] }>("/api-tokens").then((r) => arr(r.items)),
  createAPIToken: (name: string, scopes = "admin") =>
    post<{ token: APIToken; plaintext: string }>("/api-tokens", { name, scopes }),
  revokeAPIToken: (id: number) => del<{ ok: boolean }>(`/api-tokens/${id}`),
  purgeAPIToken: (id: number) => del<{ ok: boolean; purged?: boolean }>(`/api-tokens/${id}?purge=1`),
  downloadPrometheusMetrics: async () => {
    const token = getToken();
    const r = await fetch("/api/metrics.prometheus", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`导出 Prometheus 指标失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `blade-metrics-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.prom`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  downloadDiagnosticsBundle: async () => {
    const token = getToken();
    const r = await fetch("/api/diagnostics/bundle", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `blade-diagnostics-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.zip`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  downloadTaskArchive: async (id: number) => {
    const token = getToken();
    const r = await fetch(`/api/task-archives/${id}/download`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`下载失败: ${r.status}`);
    const blob = await r.blob();
    const disp = r.headers.get("Content-Disposition") ?? "";
    const m = disp.match(/filename="?([^"]+)"?/);
    const filename = m?.[1] ?? `task-archive-${id}.tar.zst`;
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  auditEvents: (limit = 100, filters: { actor?: string; method?: string; q?: string } = {}) => {
    const p = new URLSearchParams({ limit: String(limit) });
    if (filters.actor?.trim()) p.set("actor", filters.actor.trim());
    if (filters.method) p.set("method", filters.method);
    if (filters.q?.trim()) p.set("q", filters.q.trim());
    return get<{ items: AuditEvent[] }>(`/audit/events?${p}`).then((r) => arr(r.items));
  },
  downloadAuditEventsCSV: async (filters: { actor?: string; method?: string; q?: string } = {}) => {
    const p = new URLSearchParams();
    if (filters.actor?.trim()) p.set("actor", filters.actor.trim());
    if (filters.method) p.set("method", filters.method);
    if (filters.q?.trim()) p.set("q", filters.q.trim());
    const token = getToken();
    const r = await fetch(`/api/audit/events/export?${p}`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = "audit-events.csv";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },

  // ---- 交付物台账 ----
  deliverables: () => get<{ items: Deliverable[] }>("/deliverables").then((r) => arr(r.items)),
  deliverable: (id: number) => get<DeliverableDetail>(`/deliverables/${id}`),
  createDeliverable: (input: {
    name: string;
    kind?: string;
    task_id?: number;
    company_id?: number;
    campaign_id?: number;
    report_md?: string;
    note?: string;
  }) => post<DeliverableDetail>("/deliverables", input),
  aggregateDeliverable: (
    body: {
      scope_kind: "campaign" | "company";
      scope_id: number;
      name: string;
      kind: string;
      note?: string;
      operation_key?: string;
    },
    signal?: AbortSignal,
  ) =>
    http<DeliverableDetail & { replayed?: boolean; operation_key?: string }>("/deliverables/aggregate", {
      method: "POST",
      body: JSON.stringify(body),
      signal,
    }),
  addDeliverableVersion: (id: number, report_md: string, note = "") =>
    post<DeliverableVersion>(`/deliverables/${id}/versions`, { report_md, note }),
  acceptDeliverable: (id: number, version_id: number, note = "") =>
    post<DeliverableAcceptance>(`/deliverables/${id}/accept`, { version_id, note }),
  deliverableDiff: (id: number, from: number, to: number) =>
    get<{ diff: string }>(`/deliverables/${id}/diff?from=${from}&to=${to}`).then((r) => r.diff),
  exportDeliverableVersion: async (id: number, versionId: number, format: "md" | "docx" | "zip") => {
    const token = getToken();
    const r = await fetch(`/api/deliverables/${id}/versions/${versionId}/export?format=${format}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const disp = r.headers.get("Content-Disposition") ?? "";
    const m = disp.match(/filename="?([^"]+)"?/);
    const filename = m?.[1] ?? `deliverable-${id}-v${versionId}.${format}`;
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
  downloadScopeDeliverablesZIP: async (scope: { campaign_id?: number; company_id?: number }) => {
    const p = new URLSearchParams();
    if (scope.campaign_id) p.set("campaign_id", String(scope.campaign_id));
    if (scope.company_id) p.set("company_id", String(scope.company_id));
    const token = getToken();
    const r = await fetch(`/api/deliverables/export.zip?${p}`, {
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    });
    if (!r.ok) throw new Error(`导出失败: ${r.status}`);
    const blob = await r.blob();
    const disp = r.headers.get("Content-Disposition") ?? "";
    const m = disp.match(/filename="?([^"]+)"?/);
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = m?.[1] ?? "deliverables.zip";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },

  deleteDeliverable: (id: number) => del<{ deleted: boolean }>(`/deliverables/${id}`),
  // 站内收件箱：无需外部渠道，Bell 轮询这个只读聚合。
  inbox: (limit = 100) => get<InboxPage>(`/inbox?limit=${limit}`),
  markInboxRead: () => post<{ ok: boolean; read_at: string }>("/inbox/read", {}),
  notifyMeta: () => get<NotificationMeta>(`/notify/meta`),
  notifyChannels: () => get<{ channels: NotificationChannel[] }>(`/notify/channels`).then((r) => arr(r.channels)),
  notifyCreateChannel: (payload: {
    name: string;
    kind: string;
    enabled?: boolean;
    mode?: string;
    config: Record<string, unknown>;
    filter?: NotificationFilter;
    rate_per_min?: number;
  }) => post<{ id: number }>(`/notify/channels`, payload),
  // PATCH 语义：只提交要改的字段。config 里的掩码值原样回传即表示「保持原值」。
  notifyUpdateChannel: (
    id: number,
    payload: {
      name?: string;
      kind?: string;
      enabled?: boolean;
      mode?: string;
      config?: Record<string, unknown>;
      filter?: NotificationFilter;
      rate_per_min?: number;
    },
  ) => patch<{ id: number }>(`/notify/channels/${id}`, payload),
  notifyDeleteChannel: (id: number) => del<{ ok: boolean }>(`/notify/channels/${id}`),
  // 同步发一条测试消息；失败时后端会把渠道的原始错误回传，供排查配置。
  notifyTestChannel: (id: number) => post<{ ok: boolean; latency_ms: number }>(`/notify/channels/${id}/test`),
  notifyDeliveries: (q: { channelId?: number; state?: string; page?: number; pageSize?: number } = {}) => {
    const p = new URLSearchParams();
    if (q.channelId) p.set("channel_id", String(q.channelId));
    if (q.state) p.set("state", q.state);
    p.set("page", String(q.page ?? 1));
    p.set("page_size", String(q.pageSize ?? 50));
    return get<{ deliveries: NotificationDelivery[]; total: number; page: number; page_size: number }>(
      `/notify/deliveries?${p.toString()}`,
    ).then((r) => ({ ...r, deliveries: arr(r.deliveries) }));
  },
  notifyRetryDelivery: (id: number) => post<{ ok: boolean }>(`/notify/deliveries/${id}/retry`),
  report: async (task?: string) => {
    if (MOCK) {
      const { mockReport } = await import("@/lib/mock/report");
      return mockReport(task);
    }
    const token = getToken();
    const r = await fetch(`/api/report${tq(task)}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`report: ${r.status}`);
    return r.text();
  },
  // 完整报告下载：服务端按 format=md|docx 返回附件；文件名取 Content-Disposition。
  downloadReport: async (task: string, format: "md" | "docx") => {
    const token = getToken();
    const q = tq(task);
    const r = await fetch(`/api/report${q}${q ? "&" : "?"}format=${format}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(`报告下载失败: ${r.status}`);
    const blob = await r.blob();
    let name = `report.${format}`;
    const cd = r.headers.get("Content-Disposition") ?? "";
    const m = /filename\*=UTF-8''([^;]+)/i.exec(cd);
    if (m) {
      try {
        name = decodeURIComponent(m[1]);
      } catch {
        /* 保留回退文件名 */
      }
    }
    const objUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = objUrl;
    a.download = name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(objUrl);
  },
  taskSrcReports: (taskId: string, signal?: AbortSignal) =>
    get<TaskSrcReportsResponse>(`/tasks/${encodeURIComponent(taskId)}/src-reports`, { signal }),
  checkTaskSrcReportMCP: (taskId: string, mcpServer = "", signal?: AbortSignal) => {
    const q = mcpServer.trim() ? `?mcp_server=${encodeURIComponent(mcpServer.trim())}` : "";
    return get<SrcMCPStatus>(`/tasks/${encodeURIComponent(taskId)}/src-reports/mcp-check${q}`, { signal });
  },
  generateTaskFindingSrcReport: (
    taskId: string,
    findingId: number,
    payload: { mcp_server?: string; notes?: string } = {},
  ) =>
    post<{ report: FindingSrcReport; created: boolean }>(
      `/tasks/${encodeURIComponent(taskId)}/findings/${findingId}/src-report/generate`,
      payload,
    ),
  downloadTaskFindingSrcReport: async (
    taskId: string,
    findingId: number,
    title: string,
    format: "md" | "docx" | "zip",
  ) => {
    const ext = format === "zip" ? "-SRC报告.zip" : `.${format}`;
    const safeTitle = title.trim().replace(/[/\\:*?"<>|]/g, "_") || `finding-${findingId}`;
    await downloadAuthedBlob(
      `/api/tasks/${encodeURIComponent(taskId)}/findings/${findingId}/src-report/export?format=${format}`,
      `${safeTitle}${ext}`,
    );
  },
  taskSrcScreenshotUrl: (taskId: string, name: string) =>
    `/api/tasks/${encodeURIComponent(taskId)}/src-report/screenshots/${encodeURIComponent(name)}`,
  chatMentions: (kind: string, query: string, signal?: AbortSignal, cursor = "") =>
    http<{ items: ChatMention[]; next_cursor?: string }>(
      `/chat/mentions?${new URLSearchParams({ kind, q: query, cursor })}`,
      { signal },
    ),
  chat: async (message: string, task?: string, attachments?: ChatAttachment[], seg?: number) => {
    await checkManualImages("task", task ?? "", attachments);
    return post<{ reply?: string; mode: string; steered?: boolean; running?: boolean; queued?: number; seg?: number }>(
      `/chat${tq(task)}`,
      { message, attachments, seg },
    );
  },
  chatStatus: (taskId: string) =>
    get<{ running: boolean; queued?: number; seg?: number; steerable?: boolean }>(`/tasks/${taskId}/chat/status`),
  // 方式1 文件上传:落到会话/任务工作目录 uploads/，返回可供 agent Read 的相对路径。
  chatUpload: async (scope: "task" | "session" | "staging", id: string, files: File[]) => {
    if (MOCK)
      return {
        attachments: files.map((f) => ({
          name: f.name,
          path: `uploads/${f.name}`,
          size: f.size,
          abs: `/mock/${f.name}`,
        })),
      };
    const fd = new FormData();
    for (const f of files) fd.append("file", f);
    const token = getToken();
    const r = await fetch(`/api/chat/upload?scope=${scope}&id=${encodeURIComponent(id)}`, {
      method: "POST",
      headers: { ...(token ? { Authorization: `Bearer ${token}` } : {}) },
      body: fd,
    });
    if (!r.ok) throw new Error(`上传失败: ${r.status} ${await r.text()}`);
    const result: { attachments: ChatAttachment[] } = await r.json();
    if (scope !== "staging")
      result.attachments.forEach((a, i) => {
        if (files[i]) pendingImageFiles.set(a, files[i]);
      });
    return result;
  },
  stopChat: (taskId: string) => post<{ status: string }>(`/tasks/${taskId}/chat/stop`, {}),

  // ---- LLM ----
  testLLM: (
    provider: string,
    model: string,
    base_url: string,
    api_key: string,
    proxy = "",
    thinking_type = "",
    reasoning_effort = "",
    profile_id?: number,
    streaming = true, // 用该配置真实的收发模式来测，别让"流式能通、非流式不通"漏到会话里
    session_header_key = "", // 非空=测试请求也带该自定义会话头（值为一次性 session id）
    custom_headers: Record<string, string> = {}, // 固定请求头（User-Agent 等），与保存后实际运行一致
    extra: {
      max_tokens?: number;
      max_tokens_field?: string;
      thinking_budget_tokens?: number;
      cache_breakpoints?: string;
      cache_ttl?: string;
      prompt_cache_retention?: string;
      preserve_thinking_blocks?: boolean;
    } = {},
  ) =>
    // reply = 模型实际回复(已截断);一个字都不回的配置后端直接判失败
    post<{ ok: boolean; error?: string; latency_ms?: number; model?: string; reply?: string }>("/llm/test", {
      provider,
      model,
      base_url,
      proxy,
      api_key,
      thinking_type,
      reasoning_effort,
      profile_id,
      streaming,
      session_header_key,
      custom_headers,
      ...extra,
    }),
  llmProfiles: () => get<{ profiles: LLMProfile[] }>("/llm/profiles").then((r) => arr(r.profiles)),
  // 只读厂商预设与模型元数据（仅用于新建配置时预填空字段）。
  llmPresets: () => get<{ presets: LLMPreset[] }>("/llm/presets").then((r) => arr(r.presets)),
  llmModelMeta: (model: string, format: string) =>
    get<LLMModelMeta>(`/llm/model-meta?model=${encodeURIComponent(model)}&format=${encodeURIComponent(format)}`),
  // 供应商余额快照（只读展示，不参与路由）。
  llmQuota: () => get<{ quotas: LLMQuotaView[]; templates: LLMQuotaTemplateMeta[] }>("/llm/quota"),
  refreshLLMQuota: (id: string) => post<LLMQuotaView>(`/llm/quota/${encodeURIComponent(id)}/refresh`, {}),
  // 只读路由投影：哪一层选中了哪个配置、任务链、池健康、最近实际调用与转跳。
  agentEffortOverrides: (agentKey: string) =>
    get<AgentEffortOverrides>(`/agents/${encodeURIComponent(agentKey)}/llm-effort-overrides`),
  saveAgentEffortOverride: (agentKey: string, profileId: string, reasoningEffort: string) =>
    put<{ ok: boolean }>(
      `/agents/${encodeURIComponent(agentKey)}/llm-effort-overrides/${encodeURIComponent(profileId)}`,
      { reasoning_effort: reasoningEffort },
    ),
  deleteAgentEffortOverride: (agentKey: string, profileId: string) =>
    del<{ ok: boolean; deleted: boolean }>(
      `/agents/${encodeURIComponent(agentKey)}/llm-effort-overrides/${encodeURIComponent(profileId)}`,
    ),
  llmRoute: (agentKey: string, taskId?: string) =>
    get<AgentLLMRoute>(
      `/agents/${encodeURIComponent(agentKey)}/llm-route${taskId?.trim() ? `?task_id=${encodeURIComponent(taskId.trim())}` : ""}`,
    ),
  saveLLMProfile: (p: {
    id?: number; // omit/0 = create; set = update that profile
    name: string;
    format: string;
    model: string;
    base_url?: string;
    proxy?: string;
    api_key?: string; // blank on update keeps the existing key
    rate_per_second?: number;
    rate_per_minute?: number;
    context_window_k?: number;
    thinking_type?: string; // ""(不发送)|"disabled"|"enabled"|"adaptive"
    thinking_budget_tokens?: number; // Anthropic enabled 可选预算；0=不发送
    reasoning_effort?: string; // ""(不发送)|"none"|"minimal"|"low"|"medium"|"high"|"xhigh"|"max"
    priority?: number; // 轮询顺位，越大越先用
    pool_exclude?: boolean; // true=不作为故障转移目标
    streaming?: boolean; // true(默认)=流式 | false=非流式
    max_tokens?: number; // 单次回复输出上限；0=不发送，由服务端默认值决定
    max_tokens_field?: string; // ""=max_tokens(默认) | "max_completion_tokens"（仅 openai 格式）
    session_header_key?: string; // 非空=每次请求带该 HTTP 头，头值=当前会话 session id；""=不发送
    custom_headers?: Record<string, string>; // 固定附加的请求头（User-Agent 等）；{} = 不附加
    input_tokens_includes_cache?: boolean;
    preserve_thinking_blocks?: boolean;
    cache_breakpoints?: string; // ""/"rolling"=滚动多断点(默认) | "system"=仅系统前缀（仅 anthropic 格式）
    cache_ttl?: string; // ""/"5m" | "1h"（仅 anthropic 静态前缀）
    prompt_cache_retention?: string; // "" | "in_memory" | "24h"（openai / openai-responses）
    retry?: LLMRetryOverride; // 本配置的重试覆盖；各项留 0 = 跟随全局重试策略
  }) => post<{ id: number }>("/llm/profiles", p),
  deleteLLMProfile: (id: string) => del<{ deleted: number }>(`/llm/profiles/${id}`),
  activateLLMProfile: (id: string) => post<{ ok: boolean }>("/llm/profiles/active", { id: Number(id) }),
  // 轮询链的实际顺序 + 各配置的熔断状态。
  llmPool: () => get<LLMPoolStatus>("/llm/pool"),
  // 清除熔断，让下一次调用立刻重试该配置；不传 id = 全部清除。
  resetLLMPool: (id?: string) => post<LLMPoolStatus>("/llm/pool/reset", { id: id ? Number(id) : 0 }),
  // 批量调整非激活配置的轮询顺位与排除开关。
  updateLLMPoolMembers: (members: { profile_id: string; priority: number; pool_exclude: boolean }[]) =>
    post<LLMPoolStatus>("/llm/pool/members", { members }),
  // 整条轮询链连通性与备用就绪探活。
  testLLMPoolChain: () => post<{ tested_at: string; results: LLMPoolChainTestResult[] }>("/llm/pool/test-chain"),
  // 全局重试策略（五层各自的次数+间隔）。全 0 = 全部走内置默认。
  llmRetryPolicy: () => get<LLMRetryPolicy>("/llm/retry-policy"),
  saveLLMRetryPolicy: (p: LLMRetryPolicy) => post<LLMRetryPolicy>("/llm/retry-policy", p),
  fetchLLMModels: (
    provider: string,
    base_url: string,
    api_key: string,
    proxy = "",
    profile_id?: number,
    custom_headers: Record<string, string> = {},
  ) =>
    post<{ ok: boolean; error?: string; models?: string[] }>("/llm/models", {
      provider,
      base_url,
      api_key,
      proxy,
      profile_id,
      custom_headers,
    }),

  // ---- agents ----
  agents: () => get<{ agents: Agent[] }>("/agents").then((r) => arr(r.agents)),
  getAgent: (key: string) => get<AgentDetail>(`/agents/${key}`),
  createAgent: (key: string, name: string, description = "") => post<Agent>("/agents", { key, name, description }),
  updateAgent: (key: string, name: string, description = "") =>
    patch<{ ok: boolean }>(`/agents/${key}`, { name, description }),
  deleteAgent: (key: string) => del<{ deleted: string }>(`/agents/${key}`),

  // ---- conversations (chat page) ----
  // 全量列表：仅用于需要完整清单的旧调用方；侧栏用 conversationPage 分页取。
  conversations: () => get<{ conversations: Conversation[] }>("/conversations").then((r) => arr(r.conversations)),
  // 服务端分页：offset/limit，可选按 agent 过滤；返回总数与分 agent 计数（侧栏筛选标签）。
  conversationPage: (params: { offset?: number; limit?: number; agent?: string }) => {
    const qs = new URLSearchParams();
    if (params.offset !== undefined) qs.set("offset", String(params.offset));
    if (params.limit !== undefined) qs.set("limit", String(params.limit));
    if (params.agent) qs.set("agent", params.agent);
    return get<{
      conversations: Conversation[];
      total?: number;
      agent_counts?: Record<string, number>;
    }>(`/conversations?${qs.toString()}`).then((r) => ({
      items: arr(r.conversations),
      total: r.total ?? arr(r.conversations).length,
      agentCounts: r.agent_counts ?? {},
    }));
  },
  conversation: (id: number, signal?: AbortSignal) => get<Conversation>(`/conversations/${id}`, { signal }),
  createConversation: (agent_key: string, title = "", llm_profile_id?: number | null) =>
    post<Conversation>("/conversations", { agent_key, title, llm_profile_id: llm_profile_id ?? null }),
  updateConversation: (id: number, input: { title?: string; pinned?: boolean }) =>
    patch<Conversation>(`/conversations/${id}`, input),
  renameConversation: (id: number, title: string) => patch<Conversation>(`/conversations/${id}`, { title }),
  pinConversation: (id: number, pinned: boolean) => patch<Conversation>(`/conversations/${id}`, { pinned }),
  updateConversationProfile: (id: number, llm_profile_id: number | null) =>
    patch<{ ok: boolean }>(`/conversations/${id}/profile`, { llm_profile_id }),
  deleteConversation: (id: number) => del<{ deleted: number }>(`/conversations/${id}`),
  deleteConversations: (ids: number[]) =>
    post<{ items: { id: number; ok: boolean; error?: string }[] }>("/conversations/delete/batch", { ids }),
  // Incremental tail: steps after `since` (id ASC) — live poll + post-send fetch.
  conversationMessages: (id: number, since = 0, signal?: AbortSignal) =>
    get<{ items: Activity[]; cursor: number; running: boolean; hasMore: boolean }>(
      `/conversations/${id}/messages?since=${since}`,
      { signal },
    ).then((r) => ({
      items: arr(r.items),
      cursor: r.cursor ?? 0,
      running: !!r.running,
      hasMore: !!r.hasMore,
    })),
  // Reverse pagination: the latest `limit` steps (before=0) or the page of older
  // steps ending before id `before`. hasMore = still-older steps exist.
  conversationHistory: (id: number, before = 0, limit = 200) => {
    const q = new URLSearchParams({ limit: String(limit) });
    if (before > 0) q.set("before", String(before));
    return get<{ items: Activity[]; cursor: number; running: boolean; hasMore: boolean }>(
      `/conversations/${id}/messages?${q.toString()}`,
    ).then((r) => ({ items: arr(r.items), cursor: r.cursor ?? 0, running: !!r.running, hasMore: !!r.hasMore }));
  },
  conversationMsgDetail: (id: number, seq: number) =>
    get<{ detail: string }>(`/conversations/${id}/messages/${seq}`).then((r) => r.detail ?? ""),
  sendConversationMessage: async (id: number, message: string, attachments?: ChatAttachment[]) => {
    await checkManualImages("session", String(id), attachments);
    return post<{ status: string }>(`/conversations/${id}/messages`, { message, attachments });
  },
  conversationTokensByModel: (id: number, signal?: AbortSignal) =>
    get<{ models: ModelTokenStat[] }>(`/conversations/${id}/tokens`, { signal }),
  stopConversation: (id: number) => post<{ status: string }>(`/conversations/${id}/stop`, {}),
  saveAgentPrompt: (key: string, template: string, note = "", append = "") =>
    put<{ version: number }>(`/agents/${key}/prompt`, { template, append, note }),
  resetAgentPrompt: (key: string, keepAppend = false) =>
    post<{ version: number }>(`/agents/${key}/prompt/reset`, { keep_append: keepAppend }),
  // 收尾提示词(超时/步数耗尽的 settlement 提示);prompt 空串=清除覆盖、用内置默认;
  // max_turns 省略则不动、传 0=用内置默认轮数
  saveAgentWrapup: (key: string, prompt: string, maxTurns?: number) =>
    put<{ ok: boolean }>(`/agents/${key}/wrapup`, { prompt, max_turns: maxTurns }),
  resetAgentWrapup: (key: string) =>
    post<{ ok: boolean; wrapup_default: string; wrapup_max_turns_default: number }>(`/agents/${key}/wrapup/reset`, {}),
  // 任务级超时收尾词(仅 worker/planner);prompt 空=清除、用内置默认
  saveAgentTaskTimeoutWrapup: (key: string, prompt: string, maxTurns?: number) =>
    put<{ ok: boolean }>(`/agents/${key}/wrapup/task-timeout`, { prompt, max_turns: maxTurns }),
  resetAgentTaskTimeoutWrapup: (key: string) =>
    post<{ ok: boolean; task_timeout_wrapup_default: string; task_timeout_wrapup_max_turns_default: number }>(
      `/agents/${key}/wrapup/task-timeout/reset`,
      {},
    ),
  // P3 triggers (仅自定义 agent)
  agentTriggers: (key: string) =>
    get<{ triggers: AgentTrigger[] }>(`/agents/${key}/triggers`).then((r) => arr(r.triggers)),
  createTrigger: (key: string, t: Omit<AgentTrigger, "id" | "agent_key" | "last_fire">) =>
    post<AgentTrigger>(`/agents/${key}/triggers`, t),
  updateTrigger: (id: number, t: Omit<AgentTrigger, "id" | "agent_key" | "last_fire">) =>
    patch<{ ok: boolean }>(`/triggers/${id}`, t),
  deleteTrigger: (id: number) => del<{ deleted: number }>(`/triggers/${id}`),
  saveAgentConfig: (
    key: string,
    patch: {
      llm_profile_id?: number | null; // number=绑定；null=解绑(跟随任务/全局)；缺省=不动
      max_turns?: number;
      run_seconds?: number;
      web_search?: boolean;
      interactive_shell?: boolean;
      trigger_run_mode?: "serial" | "parallel";
      trigger_merge_mode?: "by_task" | "all" | "none";
      trigger_max_parallel?: number;
    },
  ) => put<{ ok: boolean }>(`/agents/${key}/config`, patch),
  previewAgentPrompt: (key: string, template: string, sample?: Record<string, string>, append = "") =>
    post<{ rendered: string; error?: string }>(`/agents/${key}/prompt/preview`, { template, append, sample }),
  // skillAlways：可见 skill 中的「常驻」子集（正文整段注入 system 稳定段，≤5 条，后端强制）。
  setAgentVisibility: (key: string, mcp: number[], skill: string[], skillAlways: string[] = []) =>
    put<{ ok: boolean }>(`/agents/${key}/visibility`, { mcp, skill, skill_always: skillAlways }),

  // ---- tools (内置工具目录) ----
  tools: () => get<{ tools: Tool[] }>("/tools").then((r) => arr(r.tools)),
  saveTool: (key: string, patch: Pick<Tool, "description" | "schema" | "agents" | "enabled">) =>
    put<{ ok: boolean }>(`/tools/${key}`, patch),
  resetTool: (key: string) => post<{ ok: boolean }>(`/tools/${key}/reset`, {}),
  // custom tools (自定义工具)
  createCustomTool: (
    t: Pick<Tool, "key" | "description" | "schema" | "agents" | "enabled" | "kind" | "exec" | "deferred">,
  ) => post<{ key: string }>("/tools/custom", t),
  updateCustomTool: (
    key: string,
    t: Pick<Tool, "description" | "schema" | "agents" | "enabled" | "kind" | "exec" | "deferred">,
  ) => put<{ ok: boolean }>(`/tools/custom/${key}`, t),
  deleteCustomTool: (key: string) => del<{ deleted: string }>(`/tools/custom/${key}`),
  testCustomTool: (body: { kind: string; exec: Record<string, unknown>; params: Record<string, unknown> }) =>
    post<{ output: string; is_error: boolean }>("/tools/custom/test", body),
  detectPython: () => post<{ python_interpreter: string }>("/settings/python/detect", {}),

  // ---- mcp ----
  mcpServers: () => get<{ servers: MCPServer[] }>("/mcp").then((r) => arr(r.servers)),
  // P24：MCP 列表 + 每个 server 的并发/熔断快照 + 技能门控信息。
  mcpServersWithGuards: () =>
    get<{ servers: MCPServer[]; guards?: Record<string, MCPGuardStatus>; skill_gates?: Record<string, string[]> }>(
      "/mcp",
    ).then((r) => ({
      servers: arr(r.servers),
      guards: r.guards ?? {},
      skillGates: r.skill_gates ?? {},
    })),
  // P24：手动重置某个 MCP server 的熔断（修好配置/服务恢复后用）。
  resetMcpGuard: (id: number) => post<{ reset: boolean; server: string; note: string }>(`/mcp/${id}/guard/reset`, {}),
  saveMcpServer: (m: Partial<MCPServer>) => post<SaveMCPResult>("/mcp", m),
  testMcpServer: (m: Partial<MCPServer>) => post<MCPTestResult>("/mcp/test", m),
  deleteMcpServer: (id: number) => del<{ deleted: number }>(`/mcp/${id}`),
  mcpCatalog: (id: number) => get<{ tools: MCPTool[]; last_change?: MCPDiscoveryChange | null }>(`/mcp/${id}/tools`),
  mcpTools: (id: number) => get<{ tools: MCPTool[] }>(`/mcp/${id}/tools`).then((r) => arr(r.tools)),
  refreshMcpServer: (id: number) => post<{ tools: MCPTool[] }>(`/mcp/${id}/refresh`, {}).then((r) => arr(r.tools)),
  // P25：工具级开关（全局）——关掉的工具不再注入任何 Agent 的工具面。
  toggleMcpTool: (id: number, name: string, enabled: boolean) =>
    post<{ ok: boolean; name: string; enabled: boolean }>(`/mcp/${id}/tools/toggle`, { name, enabled }),

  // P28：资产页的 FOFA 检索——与 agent 的 intel_search 工具**同一条执行路径**
  // （同配额、同台账、同落盘），只是回执是结构化 JSON。
  intelSearch: (expr: string, opts?: { provider?: string; limit?: number; fields?: string[] }) =>
    post<IntelSearchResult>("/intel/search", {
      expr,
      provider: opts?.provider ?? "",
      limit: opts?.limit ?? 20,
      fields: opts?.fields ?? [],
    }),

  // P28：存储体检（试算，只读）与清理（只删过期且未受保护的单元），以及按任务精确清理与数据库空洞回收。
  storageReport: () => get<{ report: StorageReport; last_clean?: Record<string, unknown> }>("/storage/report"),
  storageClean: (categories: string[]) => post<StorageCleanResult>("/storage/clean", { categories }),
  storageTasks: () => get<{ report: StorageTasksReport }>("/storage/tasks"),
  storageCleanTasks: (task_ids: string[], scopes: string[]) =>
    post<StorageTaskCleanResult>("/storage/tasks/clean", { task_ids, scopes }),
  storageVacuum: (full = false, tables?: string[]) =>
    post<{ vacuumed: string[]; full: boolean; report?: StorageReport }>("/storage/vacuum", {
      full,
      ...(tables && tables.length > 0 ? { tables } : {}),
    }),

  // ---- 资产同步 (ScopeSentry 数据源) ----
  ssStatus: () =>
    get<{
      exists: boolean;
      configured: boolean;
      enabled: boolean;
      reachable: boolean;
      url?: string;
      tools: string[];
      error?: string;
      hint?: string;
    }>("/sync/scopesentry/status"),
  ssDatasource: (body: { url?: string; api_key?: string }) =>
    post<{ id: number; enabled: boolean }>("/sync/scopesentry/datasource", body),
  ssProjects: (page = 1, size = 50, search = "") =>
    get<{ projects: SSProject[]; tag: Record<string, number> }>(
      `/sync/scopesentry/projects?page=${page}&size=${size}${search ? `&search=${encodeURIComponent(search)}` : ""}`,
    ).then((r) => ({ projects: arr(r.projects), tag: r.tag ?? {} })),
  ssTasks: (page = 1, size = 50, search = "") =>
    get<{ tasks: SSTask[] }>(
      `/sync/scopesentry/tasks?page=${page}&size=${size}${search ? `&search=${encodeURIComponent(search)}` : ""}`,
    ).then((r) => arr(r.tasks)),
  ssSync: (body: {
    dimension: "project" | "task";
    targets: string[];
    asset_types: string[];
    create_company?: boolean;
    page_size?: number;
  }) =>
    post<{
      synced: Record<string, number>;
      companies: string[] | null;
      warnings: string[] | null;
      errors: string[] | null;
    }>("/sync/scopesentry/sync", body),

  // ---- skills (文件系统) ----
  skills: () => get<{ skills: SkillItem[] }>("/skills").then((r) => arr(r.skills)),
  createSkill: (s: {
    name: string;
    description: string;
    license?: string;
    compatibility?: string;
    mcps?: string[];
    instructions?: string;
  }) => post<{ name: string }>("/skills", s),
  // uploadSkill installs one or more skills from a .zip (multipart). Surfaces the backend
  // error text (e.g. 已存在 / 缺少 SKILL.md) so the UI can show a precise message.
  uploadSkill: async (file: File, overwrite = false): Promise<{ name: string; files: number; names?: string[] }> => {
    if (MOCK) return { name: file.name.replace(/\.zip$/i, ""), files: 1 };
    const fd = new FormData();
    fd.append("file", file);
    const token = getToken();
    const r = await fetch(`/api/skills/upload${overwrite ? "?overwrite=true" : ""}`, {
      method: "POST",
      body: fd,
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    const body = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(body?.error || `上传失败(${r.status})`);
    return body;
  },
  downloadSkill: async (name: string) => {
    if (MOCK) return;
    await downloadAuthedBlob(`/api/skills/${encodeURIComponent(name)}/download`, `${name}.zip`);
  },
  downloadAllSkills: async (names?: string[]) => {
    if (MOCK) return;
    const q = names?.length ? `?names=${encodeURIComponent(names.join(","))}` : "";
    const fallback = names?.length === 1 ? `${names[0]}.zip` : "blade-skills.zip";
    await downloadAuthedBlob(`/api/skills/download${q}`, fallback);
  },
  deleteSkill: (name: string) => del<{ deleted: string }>(`/skills/${name}`),
  updateSkillMeta: (
    name: string,
    meta: { mcps?: string[]; description?: string; license?: string; compatibility?: string },
  ) => put<{ ok: boolean }>(`/skills/${name}/meta`, meta),
  createSkillDir: (skill: string, path: string) => post<{ dir: string }>(`/skills/${skill}/dirs`, { path }),
  readSkillFile: (name: string, file: string) =>
    get<{ content: string; file: string }>(`/skills/${name}/files/${file}`).then((r) => r.content),
  writeSkillFile: (name: string, file: string, content: string) =>
    put<{ ok: boolean }>(`/skills/${name}/files/${file}`, { content }),
  deleteSkillPath: (skill: string, path: string) => del<{ deleted: string }>(`/skills/${skill}/files/${path}`),
  skillUsage: (name: string, limit = 50) =>
    get<{ calls: SkillCall[] }>(`/skills/${name}/usage?limit=${limit}`).then((r) => arr(r.calls)),
  missingSkills: (limit = 20) =>
    get<{ missing: MissingSkill[] }>(`/skills/missing?limit=${limit}`).then((r) => arr(r.missing)),

  // ---- visibility (MCP resource side) ---- (agent ids are strings per spec)
  resourceVisibility: (kind: string, id: number) =>
    get<{ agents: string[] }>(`/visibility/${kind}/${id}`).then((r) => arr(r.agents)),
  toggleVisibility: (agentId: string, kind: string, resourceId: number, visible: boolean) =>
    post<{ ok: boolean }>("/visibility/toggle", { agent_id: agentId, kind, resource_id: resourceId, visible }),

  // ---- visibility (Skill，按名称) ----
  skillVisibility: (name: string) => get<{ agents: string[] }>(`/visibility/skill/${name}`).then((r) => arr(r.agents)),
  toggleSkillVisibility: (agentId: string, skillName: string, visible: boolean) =>
    post<{ ok: boolean }>("/visibility/skill/toggle", { agent_id: agentId, skill_name: skillName, visible }),

  // ---- intercept rules ----
  interceptRules: () => get<{ rules: InterceptRule[] }>("/intercept/rules").then((r) => arr(r.rules)),
  createInterceptRule: (rule: Omit<InterceptRule, "id" | "created_at" | "updated_at">) =>
    post<InterceptRule>("/intercept/rules", rule),
  updateInterceptRule: (id: number, rule: Omit<InterceptRule, "id" | "created_at" | "updated_at">) =>
    put<InterceptRule>(`/intercept/rules/${id}`, rule),
  deleteInterceptRule: (id: number) => del<{ deleted: number }>(`/intercept/rules/${id}`),
  toggleInterceptRule: (id: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/intercept/rules/${id}/toggle`, { enabled }),
  // testInterceptRule 是规则 dry-run（P12）：不落库、不产生审批记录，返回命中面与
  // 展开后的候选文本，供「测试这条规则」面板校准 pattern。
  testInterceptRule: (payload: {
    name: string;
    match_target: string;
    match_type: string;
    pattern: string;
    action: string;
    message: string;
    sample_tool_name: string;
    sample_input: string;
  }) => post<InterceptRuleTestResult>("/intercept/rules/test", payload),

  // ---- asset intercept rules（资产拦截：全局黑名单） ----
  assetInterceptRules: () => get<{ rules: AssetInterceptRule[] }>("/asset-intercept/rules").then((r) => arr(r.rules)),
  createAssetInterceptRule: (rule: Pick<AssetInterceptRule, "enabled" | "kind" | "pattern" | "note">) =>
    post<AssetInterceptRule>("/asset-intercept/rules", rule),
  updateAssetInterceptRule: (id: number, rule: Pick<AssetInterceptRule, "enabled" | "kind" | "pattern" | "note">) =>
    put<AssetInterceptRule>(`/asset-intercept/rules/${id}`, rule),
  deleteAssetInterceptRule: (id: number) => del<{ deleted: number }>(`/asset-intercept/rules/${id}`),
  toggleAssetInterceptRule: (id: number, enabled: boolean) =>
    post<{ ok: boolean; enabled: boolean }>(`/asset-intercept/rules/${id}/toggle`, { enabled }),

  // ---- intercept pending (ask) ----
  interceptPending: () => get<{ pending: InterceptPending[] }>("/intercept/pending").then((r) => arr(r.pending)),
  interceptSLA: (seconds = 3600) => get<InterceptSLAStats>(`/intercept/pending/sla?seconds=${seconds}`),
  verificationLedger: (params: {
    task_id?: string;
    tool?: string;
    status?: string;
    q?: string;
    limit?: number;
    offset?: number;
  }) => {
    const p = new URLSearchParams();
    if (params.task_id?.trim()) p.set("task_id", params.task_id.trim());
    if (params.tool?.trim()) p.set("tool", params.tool.trim());
    if (params.status?.trim()) p.set("status", params.status.trim());
    if (params.q?.trim()) p.set("q", params.q.trim());
    p.set("limit", String(params.limit ?? 50));
    p.set("offset", String(params.offset ?? 0));
    return get<{ items?: VerificationLedgerRow[] | null; total?: number }>(`/verification-ledger?${p}`).then((r) => ({
      items: arr(r?.items),
      total: typeof r?.total === "number" ? r.total : 0,
    }));
  },
  /** 只要计数：徽章轮询不该把每一行的完整 tool_input 都拉回来。 */
  interceptPendingCount: () =>
    get<{ pending_count: number }>("/intercept/pending?count=1").then((r) => r.pending_count ?? 0),
  /** 仪表盘只要前几条 + 总数；不传参数时仍是全量列表。 */
  interceptPendingRecent: (limit = 3) =>
    get<{ pending: InterceptPending[]; pending_count?: number }>(`/intercept/pending?limit=${limit}`).then((r) => ({
      pending: arr(r.pending),
      total: r.pending_count ?? arr(r.pending).length,
    })),
  /** 任务页签徽章：只要本任务的待审批数。 */
  interceptTaskCount: (taskId: string) =>
    get<{ pending_count: number }>(`/intercept/task/${encodeURIComponent(taskId)}?count=1`).then(
      (r) => r.pending_count ?? 0,
    ),
  interceptGetOne: (id: number) => get<InterceptPending>(`/intercept/pending/${id}`),
  // editedInput（P15）：改参放行。只允许"比原参数更保守"的修改，服务端用
  // intercept.Narrow 复核，不合规返回 400 并把越界原因写在 message 里。
  interceptDecide: (id: number, decision: "allowed" | "denied", editedInput?: unknown) =>
    post<{ ok: boolean }>(`/intercept/pending/${id}/decide`, {
      decision,
      ...(editedInput === undefined ? {} : { edited_input: editedInput }),
    }),
  interceptBatchDecide: (ids: number[], decision: "allowed" | "denied") =>
    post<{ decided: number; failed: number; results: { id: number; ok: boolean; error?: string }[] }>(
      "/intercept/pending/batch-decide",
      { ids, decision },
    ),
  interceptAlwaysAllow: (id: number) =>
    post<{ rule: import("@/lib/types").InterceptRule; created: boolean; prefix: string }>(
      `/intercept/pending/${id}/always-allow`,
      {},
    ),
  interceptExecution: (id: number, conversationId?: number) =>
    get<import("@/lib/types").InterceptExecution>(
      `/intercept/history/${id}/execution${conversationId ? `?conversation=${conversationId}` : ""}`,
    ),
  interceptDetail: (id: number) => get<InterceptDetail>(`/intercept/history/${id}`),
  interceptHistory: () => get<{ items: InterceptApprovalRow[] }>("/intercept/history").then((r) => arr(r.items)),
  interceptHistoryPage: (page = 1, size = 20, filter: InterceptApprovalFilter = {}) =>
    get<{ items: InterceptApprovalRow[]; total?: number }>(
      `/intercept/history?${interceptPageQuery(page, size, filter)}`,
    ).then((r) => ({
      items: arr(r.items),
      total: r.total ?? r.items?.length ?? 0,
    })),
  interceptTask: (taskId: string) =>
    get<{ items: InterceptApprovalRow[] }>(`/intercept/task/${taskId}`).then((r) => arr(r.items)),
  interceptTaskPage: (taskId: string, page = 1, size = 20, filter: InterceptApprovalFilter = {}) =>
    get<{ items: InterceptApprovalRow[]; total?: number }>(
      `/intercept/task/${encodeURIComponent(taskId)}?${interceptPageQuery(page, size, filter)}`,
    ).then((r) => ({
      items: arr(r.items),
      total: r.total ?? r.items?.length ?? 0,
    })),

  // ---- intercept tool-config (全局工具拦截范围) ----
  interceptGetToolConfig: async (): Promise<{ enabled_tools: string[] }> => {
    if (MOCK) return { enabled_tools: ["bash"] };
    const token = getToken();
    const r = await fetch("/api/intercept/tool-config", {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
    if (!r.ok) throw new Error(await r.text());
    return r.json();
  },
  interceptSetToolConfig: async (enabledTools: string[]): Promise<void> => {
    if (MOCK) return;
    const token = getToken();
    const r = await fetch("/api/intercept/tool-config", {
      method: "PUT",
      headers: {
        "Content-Type": "application/json",
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify({ enabled_tools: enabledTools }),
    });
    if (!r.ok) throw new Error(await r.text());
  },

  // ---- intercept LLM judge (模型兜底审批,全局配置) ----
  interceptGetJudgeConfig: () => get<JudgeConfig>("/intercept/judge"),
  interceptSetJudgeConfig: (cfg: JudgeConfig) => put<{ ok: boolean }>("/intercept/judge", cfg),
  interceptJudgeUsage: (days = 30) => get<JudgeUsage>(`/intercept/judge/usage?days=${days}`),

  // ---- commands (tool execution history, any tool) ----
  commands: (params?: { task?: string; q?: string; page?: number; size?: number }) => {
    const sp = new URLSearchParams();
    if (params?.task) sp.set("task", params.task);
    if (params?.q) sp.set("q", params.q);
    sp.set("page", String(params?.page ?? 0));
    sp.set("size", String(params?.size ?? 50));
    return get<{ commands: CommandRecord[]; total: number }>(`/commands?${sp}`);
  },
  // 各工具调用次数；沿用列表的 task/q 筛选，统计的是整个结果集而非当前页。
  commandStats: (params?: { task?: string; q?: string }) => {
    const sp = new URLSearchParams();
    if (params?.task) sp.set("task", params.task);
    if (params?.q) sp.set("q", params.q);
    return get<{ stats: ToolStat[] }>(`/commands/stats?${sp}`);
  },
  // 长任务执行台账详情（时间线 execution 事件点开）。
  execution: (id: number, task?: string) =>
    get<{ execution: ToolExecution }>(`/executions/${id}${task ? `?task=${encodeURIComponent(task)}` : ""}`),

  // ---- LLM records ----
  llmRecords: (params?: {
    model?: string;
    session?: string;
    task?: string;
    cache?: "zero" | "low";
    page?: number;
    size?: number;
  }) => {
    const sp = new URLSearchParams();
    if (params?.model) sp.set("model", params.model);
    if (params?.session) sp.set("session", params.session);
    if (params?.task) sp.set("task", params.task);
    if (params?.cache) sp.set("cache", params.cache);
    if (params?.page !== undefined) sp.set("page", String(params.page));
    sp.set("size", String(params?.size ?? 50));
    return get<{ records: LLMRecordItem[]; total: number }>(`/llm/records?${sp}`);
  },
  llmRecordDetail: (id: number) => get<LLMRecordDetail>(`/llm/records/${id}`),
  llmTasks: () => get<{ tasks: LLMTask[] }>(`/llm/records/tasks`),
  llmRecordsDeleteTask: (task: string) => del<{ deleted: number }>(`/llm/records?task=${encodeURIComponent(task)}`),
  // 按模型聚合本任务的 token 用量（来自常开的 llm_usage 计量账本，逐次调用精确，
  // per-agent 绑定 / 轮询 / 中断消耗都覆盖）。
  tokensByModel: (task: string, session?: string) => {
    const q = new URLSearchParams({ task });
    if (session) q.set("session", session);
    return get<{ models: ModelTokenStat[] }>(`/llm/records/by-model?${q.toString()}`);
  },

  // ---- 一键更新 ----
  // 检查以后端为准：下载是后端做的，浏览器能连 GitHub 而服务器连不上的情况很常见
  // （服务器在内网、代理只配在浏览器上），那时点更新必然失败。
  // 后端对 GitHub 的查询结果有 30 分钟缓存（未认证的 GitHub API 是 60 次/小时/IP，
  // 顶栏每次整页加载都会查一次，不缓存会很快耗光配额）。force=true 强制回源，
  // 留给用户显式点「检查更新」时用。
  updateStatus: () => get<{ current: string; running: boolean; progress: UpdateProgress }>("/update/status"),
  checkUpdate: (force = false) => get<UpdateCheck>(`/update/check${force ? "?force=1" : ""}`),
  // 202 即返回，实际下载在后台跑，进度走 /api/update/stream。
  applyUpdate: () => post<{ ok: boolean; target: string }>(`/update/apply`),
  rollbackUpdate: () => post<{ ok: boolean }>(`/update/rollback`),

  // ---- IM 双向控制（钉钉 Stream / 飞书长连接）----
  imMeta: () => get<IMMeta>(`/im/meta`),
  imConnections: () => get<{ connections: IMConnection[] }>(`/im/connections`).then((r) => arr(r.connections)),
  imCreateConnection: (payload: {
    name?: string;
    platform: IMPlatform;
    app_id: string;
    app_secret: string;
    enabled: boolean;
    extra: { allow_group?: boolean };
  }) => post<IMConnection>(`/im/connections`, payload),
  imUpdateConnection: (
    id: number,
    payload: {
      name?: string;
      platform: IMPlatform;
      app_id: string;
      app_secret: string;
      enabled: boolean;
      extra: { allow_group?: boolean };
    },
  ) => put<IMConnection>(`/im/connections/${id}`, payload),
  imDeleteConnection: (id: number) => del<{ ok: boolean }>(`/im/connections/${id}`),
  imTestConnection: (id: number) =>
    post<{ ok: boolean; error?: string; message?: string }>(`/im/connections/${id}/test`),
  imUsers: () => get<{ users: IMAllowedUser[] }>(`/im/users`).then((r) => arr(r.users)),
  imCreateUser: (payload: {
    platform: IMPlatform;
    user_id: string;
    display_name?: string;
    role: "viewer" | "operator";
    enabled: boolean;
    note?: string;
  }) => post<IMAllowedUser>(`/im/users`, payload),
  imUpdateUser: (
    id: number,
    payload: { display_name?: string; role: "viewer" | "operator"; enabled: boolean; note?: string },
  ) => put<IMAllowedUser>(`/im/users/${id}`, payload),
  imDeleteUser: (id: number) => del<{ ok: boolean }>(`/im/users/${id}`),
  imMessages: (limit = 100) =>
    get<{ messages: IMMessage[] }>(`/im/messages?limit=${limit}`).then((r) => arr(r.messages)),

  // ---- 移动 APP 测试 & CA 接入 ----
  uploadAppPackage: (
    scope: "staging" | "task",
    id: string,
    file: File,
    onProgress?: (pct: number) => void,
    appId = "",
  ): Promise<AppUploadResp> => {
    const cleanAppID = appId.trim();
    if (MOCK) {
      onProgress?.(100);
      const isMini = file.name.toLowerCase().endsWith(".wxapkg") || file.name.toLowerCase().endsWith(".zip");
      return Promise.resolve({
        samples: [
          {
            sample_path: `drafts/${id}/samples/${file.name}`,
            name: file.name,
            size_bytes: file.size,
            manifest: isMini
              ? {
                  sample_name: file.name,
                  sha256: "mock-wxapkg",
                  size_bytes: file.size,
                  platform: "miniapp",
                  file_type: file.name.toLowerCase().endsWith(".zip") ? "zip" : "wxapkg",
                  package_name: cleanAppID || "wx1234567890abcdef",
                  app_name: cleanAppID || "Mock MiniProgram",
                  debuggable: false,
                  allow_backup: false,
                  frameworks: ["WeChat MiniProgram", "CloudBase"],
                  candidate_domains: ["api.wx.mock.test"],
                  miniapp: {
                    appid: cleanAppID || "wx1234567890abcdef",
                    container_type: "plain",
                    file_count: 18,
                    routes: ["pages/index/index", "pages/order/order"],
                    cloud_envs: ["prod-env-01"],
                    cloud_functions: ["getUserOrder"],
                    cloud_collections: ["orders"],
                  },
                  inspected_at_unix: Math.floor(Date.now() / 1000),
                }
              : {
                  sample_name: file.name,
                  sha256: "mock",
                  size_bytes: file.size,
                  platform: file.name.endsWith(".ipa") ? "ios" : "android",
                  file_type: file.name.endsWith(".ipa") ? "ipa" : "apk",
                  package_name: "com.acme.shop",
                  app_name: "Acme Shop",
                  version_name: "3.2.0",
                  debuggable: true,
                  frameworks: ["Flutter"],
                  candidate_domains: ["api.acme-shop.cn"],
                  url_schemes: ["acmeshop"],
                  inspected_at_unix: Math.floor(Date.now() / 1000),
                },
          },
        ],
        primary: { sample_path: `drafts/${id}/samples/${file.name}`, name: file.name, size_bytes: file.size },
      });
    }
    return new Promise((resolve, reject) => {
      const fd = new FormData();
      if (cleanAppID) fd.append("appid", cleanAppID);
      fd.append("file", file);
      const xhr = new XMLHttpRequest();
      const qAppID = cleanAppID ? `&appid=${encodeURIComponent(cleanAppID)}` : "";
      xhr.open("POST", `/api/apps/upload?scope=${scope}&id=${encodeURIComponent(id)}${qAppID}`);
      const token = getToken();
      if (token) xhr.setRequestHeader("Authorization", `Bearer ${token}`);
      xhr.upload.onprogress = (ev) => {
        if (ev.lengthComputable && onProgress) {
          onProgress(Math.round((ev.loaded / ev.total) * 100));
        }
      };
      xhr.onload = () => {
        if (xhr.status >= 200 && xhr.status < 300) {
          try {
            resolve(JSON.parse(xhr.responseText) as AppUploadResp);
          } catch (e) {
            reject(e);
          }
        } else {
          try {
            const parsed = JSON.parse(xhr.responseText) as { error?: string };
            reject(new Error(parsed.error || `上传失败 (${xhr.status})`));
          } catch {
            reject(new Error(`上传失败 (${xhr.status}) ${xhr.responseText}`));
          }
        }
      };
      xhr.onerror = () => reject(new Error("网络错误：安装包上传中断"));
      xhr.send(fd);
    });
  },
  mobileDevices: () => get<{ devices: MobileDevice[]; adb_warning?: string; ios_warning?: string }>(`/mobile/devices`),
  mobilePreflight: (serial = "", platform = "") => {
    const q = new URLSearchParams();
    if (serial) q.set("serial", serial);
    if (platform) q.set("platform", platform);
    const qs = q.toString();
    return get<MobilePreflightReport>(`/mobile/preflight${qs ? `?${qs}` : ""}`);
  },
  mobileDevicePackages: (serial: string, includeSystem = false) =>
    get<{ serial: string; packages: MobileInstalledPackage[] }>(
      `/mobile/devices/${encodeURIComponent(serial)}/packages${includeSystem ? "?all=1" : ""}`,
    ),
  connectMobileDevice: (input: { endpoint?: string; pair_endpoint?: string; pair_code?: string }) =>
    post<{ ok: boolean; message: string }>(`/mobile/devices/connect`, input),
  deleteMobileDevice: (serial: string) => del<{ ok: boolean }>(`/mobile/devices/${encodeURIComponent(serial)}`),
  fridaScripts: () => get<{ scripts: FridaScriptSpec[] }>(`/mobile/frida/scripts`).then((r) => arr(r.scripts)),
  taskMobileState: (taskId: string, omitReport = false) =>
    get<TaskMobileState>(`/tasks/${encodeURIComponent(taskId)}/mobile/state${omitReport ? "?omit_report=1" : ""}`),
  mobileReports: (taskId: string, sample: string, run: string, signal: AbortSignal) =>
    get<MobileReportHistory>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/reports?${new URLSearchParams({ sample_path: sample, run_id: run })}`,
      { signal, cache: "no-store" },
    ),
  retryMobileRegistration: (taskId: string, path: string) =>
    post<AppUploadItem>(`/tasks/${encodeURIComponent(taskId)}/mobile/samples/register`, { sample_path: path }),
  bindTaskMobileDevice: (taskId: string, serial: string, proxyMode = "usb_reverse") =>
    post<{ ok: boolean; mobile_device_id: string; proxy_mode: string }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/bind`,
      { serial, proxy_mode: proxyMode },
    ),
  unbindTaskMobileDevice: (taskId: string) =>
    post<{ ok: boolean; unbound: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/unbind`, {}),
  installTaskMobileApp: (taskId: string) =>
    post<{ ok: boolean; message: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/install`, {}),
  pushTaskMobileCA: (taskId: string) =>
    post<{ ok: boolean; message: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/ca-push`, {}),
  toggleTaskMobileProxy: (
    taskId: string,
    action: "enable_usb" | "enable_transparent" | "enable_lan" | "disable" | "set_scope_filter",
    mode?: string,
  ) => post<{ ok: boolean; message: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/proxy`, { action, mode }),
  runTaskMobileStaticAudit: (taskId: string, samplePath = "", appid?: string) =>
    post<{ ok: boolean; manifest: MobilePackageMetadata }>(`/tasks/${encodeURIComponent(taskId)}/mobile/static-audit`, {
      sample_path: samplePath,
      appid,
    }),
  runTaskMobileDecompileAudit: (
    taskId: string,
    opts?: { sample_path?: string; appid?: string; mode?: "auto" | "fast" | "deep"; skip_apktool?: boolean },
  ) =>
    post<{ ok: boolean; audit: DecompileAuditReport; warning?: string }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/decompile-audit`,
      opts ?? {},
    ),
  taskMobileScreenshotUrl: (taskId: string, name: string) =>
    `/api/tasks/${encodeURIComponent(taskId)}/mobile/screenshots/${encodeURIComponent(name)}`,
  runTaskMobileIPCFuzz: (taskId: string, maxProbes = 25) =>
    post<MobileIPCFuzzReport>(`/tasks/${encodeURIComponent(taskId)}/mobile/ipc-fuzz`, { max_probes: maxProbes }),
  runTaskMobileStorageAudit: (taskId: string, pkg = "") =>
    post<MobileStorageAuditReport>(`/tasks/${encodeURIComponent(taskId)}/mobile/storage-audit`, { package: pkg }),
  taskMobileLogcat: (taskId: string, lines = 500, pkg = "") =>
    get<MobileLogcatAuditReport>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/logcat?lines=${lines}${pkg ? `&pkg=${encodeURIComponent(pkg)}` : ""}`,
    ),
  runTaskMobileUICrawl: (taskId: string, maxSteps = 12) =>
    post<MobileUICrawlResult>(`/tasks/${encodeURIComponent(taskId)}/mobile/ui-crawl`, { max_steps: maxSteps }),
  invokeTaskMobileFridaRPC: (taskId: string, input: { session_id?: string; method: string; args?: unknown[] }) =>
    post<{ ok: boolean; raw: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/frida/rpc`, input),
  startTaskFridaServer: (taskId: string) =>
    post<{ ok: boolean; message: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/frida/server`, {}),
  startTaskFridaSession: (
    taskId: string,
    input: { package?: string; mode?: string; modules: string[]; custom_js?: string },
  ) => post<{ ok: boolean; session: FridaSession }>(`/tasks/${encodeURIComponent(taskId)}/mobile/frida/start`, input),
  stopTaskFridaSession: (taskId: string, sessionId?: string) =>
    post<{ ok: boolean; stopped: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/frida/stop`, {
      session_id: sessionId ?? "",
    }),
  taskMobileScreen: (taskId: string) =>
    get<{
      png_base64: string;
      ui_tree?: { elements: import("@/lib/types").MobileUIElement[]; foreground_pkg?: string };
    }>(`/tasks/${encodeURIComponent(taskId)}/mobile/screen`),
  runTaskMobileUI: (
    taskId: string,
    input: {
      action: string;
      x?: number;
      y?: number;
      x2?: number;
      y2?: number;
      text?: string;
      key_code?: number;
      package?: string;
      activity?: string;
      uri?: string;
    },
  ) => post<{ ok: boolean; message: string }>(`/tasks/${encodeURIComponent(taskId)}/mobile/ui`, input),
  runTaskMobileIPCProbe: (
    taskId: string,
    input: {
      kind: string;
      package?: string;
      component?: string;
      uri?: string;
      action?: string;
      extras?: Record<string, string>;
    },
  ) => post<MobileIPCProbeResult>(`/tasks/${encodeURIComponent(taskId)}/mobile/ipc-probe`, input),
  taskMobileSandbox: (taskId: string, path = "", pkg = "") =>
    get<{ package: string; path: string; entries?: MobileSandboxEntry[]; preview?: string }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/sandbox?path=${encodeURIComponent(path)}${
        pkg ? `&pkg=${encodeURIComponent(pkg)}` : ""
      }`,
    ),
  extractTaskMobileSession: (taskId: string, host = "", accountLabel = "") =>
    post<{
      ok: boolean;
      account_label?: string;
      session_name?: string;
      session_path?: string;
      count: number;
      extracted: { host: string; header: string; value: string; exchange_id: string }[];
    }>(`/tasks/${encodeURIComponent(taskId)}/mobile/extract-session`, { host, account_label: accountLabel }),
  taskMobileScreenGraph: (taskId: string) =>
    get<{ summary: MobileScreenGraphSummary; graph: Record<string, unknown> }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/screen-graph`,
    ),
  taskMobileActionTraces: (taskId: string, limit = 20) =>
    get<{ traces: MobileActionTrace[] }>(`/tasks/${encodeURIComponent(taskId)}/mobile/action-traces?limit=${limit}`),
  taskMobileSnapshots: (taskId: string) =>
    get<{ mode: string; snapshots: MobileSnapshotInfo[] }>(`/tasks/${encodeURIComponent(taskId)}/mobile/snapshots`),
  saveTaskMobileSnapshot: (taskId: string, name: string, pkg = "") =>
    post<{ ok: boolean; snapshot: MobileSnapshotInfo }>(`/tasks/${encodeURIComponent(taskId)}/mobile/snapshots`, {
      name,
      package: pkg,
    }),
  resetTaskMobileSnapshot: (taskId: string, name: string, relaunch = true, pkg = "") =>
    post<{ ok: boolean; restored: string; mode: string }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/snapshots/reset`,
      { name, relaunch, package: pkg },
    ),
  taskMobileAssists: (taskId: string, status = "") =>
    get<{ assists: MobileAssistRequest[] }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/assists${status ? `?status=${encodeURIComponent(status)}` : ""}`,
    ),
  resolveTaskMobileAssist: (
    taskId: string,
    assistId: number,
    input: {
      status?: "resolved" | "dismissed";
      note?: string;
      account_label?: string;
      save_snapshot?: boolean;
      extract_session?: boolean;
    },
  ) =>
    post<{
      ok: boolean;
      assist: MobileAssistRequest;
      snapshot_name?: string;
      session_name?: string;
      extracted_count?: number;
      woken_intents?: number[];
      warnings?: string[];
    }>(`/tasks/${encodeURIComponent(taskId)}/mobile/assists/${assistId}/resolve`, input),
  pullTaskMobileApp: (taskId: string, pkg: string, serial = "") =>
    post<{ ok: boolean; sample: AppUploadItem }>(`/tasks/${encodeURIComponent(taskId)}/mobile/pull-app`, {
      package: pkg,
      serial,
    }),
  provisionTaskMobileEnv: (
    taskId: string,
    input?: {
      install_app?: boolean;
      push_ca?: boolean;
      proxy_mode?: "auto" | "usb_reverse" | "transparent" | "lan" | "skip";
      scope_filter_mode?: string;
      start_frida?: boolean;
      resume_task?: boolean;
    },
  ) =>
    post<{ ok: boolean; steps: MobileProvisionStep[] }>(
      `/tasks/${encodeURIComponent(taskId)}/mobile/provision`,
      input ?? {},
    ),
  verifyTaskMobileCapture: (taskId: string) =>
    post<MobileVerifyCaptureResult>(`/tasks/${encodeURIComponent(taskId)}/mobile/verify-capture`, {}),
  approveTaskMobileScope: (taskId: string, domains: string[]) =>
    post<{ ok: boolean; added: number }>(`/tasks/${encodeURIComponent(taskId)}/mobile/scope-approve`, { domains }),
  trafficMobileSetup: () => get<MobileSetupInfo>(`/traffic/mobile-setup`),
  controlTrafficMobileProxy: (action: "start" | "stop", listenAddr = "0.0.0.0:19899", allowCidrs?: string[]) =>
    post<MobileSetupInfo>(`/traffic/mobile-proxy`, { action, listen_addr: listenAddr, allow_cidrs: allowCidrs }),
  trafficPinningAlerts: () => get<{ alerts: PinningAlert[] }>(`/traffic/pinning-alerts`),
  clearTrafficPinningAlerts: () => del<{ ok: boolean }>(`/traffic/pinning-alerts`),
  downloadTrafficCA: (fmt: "pem" | "crt" | "android" | "mobileconfig") => {
    const fallback =
      fmt === "mobileconfig"
        ? "blade-mitm-ca.mobileconfig"
        : fmt === "crt"
          ? "blade-mitm-ca.crt"
          : fmt === "android"
            ? "blade-android.0"
            : "blade-mitm-ca.pem";
    return downloadAuthedBlob(`/api/traffic/ca?fmt=${fmt}`, fallback);
  },
};

// 带鉴权的文件下载：fetch → blob → 临时 object URL；文件名优先用服务端
// Content-Disposition（filename*=UTF-8''...），否则用调用方给的回退名。
async function downloadAuthedBlob(path: string, fallbackName: string) {
  const token = getToken();
  const r = await fetch(path, { headers: token ? { Authorization: `Bearer ${token}` } : {} });
  if (!r.ok) throw new Error(`导出失败: ${r.status}`);
  const blob = await r.blob();
  let name = fallbackName;
  const cd = r.headers.get("Content-Disposition") ?? "";
  const m = /filename\*=UTF-8''([^;]+)/i.exec(cd);
  if (m) {
    try {
      name = decodeURIComponent(m[1]);
    } catch {
      /* 保留回退文件名 */
    }
  }
  const objUrl = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = objUrl;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(objUrl);
}
