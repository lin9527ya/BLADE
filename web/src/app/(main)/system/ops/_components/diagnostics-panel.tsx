"use client";

import * as React from "react";

import Link from "next/link";

import { ActivityIcon, AlertTriangleIcon, DownloadIcon, ExternalLinkIcon, RefreshCwIcon } from "lucide-react";
import { toast } from "sonner";

import { PanelHeader } from "@/components/page-sections";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import {
  type CacheDiagnostics,
  type CacheStickinessProbeResult,
  cacheStructureExplanation,
  diagnosticHitRate,
  type RuntimeMetrics,
} from "@/lib/diagnostics";
import { createLatestRequest } from "@/lib/request-lifecycle";
import type { HostToolStatus, LLMProfile } from "@/lib/types";

const fmt = (v: number | undefined) => (v === undefined ? "—" : v.toLocaleString("zh-CN"));
const fmtBytes = (n: number | undefined) => {
  if (n === undefined) return "—";
  if (n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${i === 0 || v >= 10 ? Math.round(v) : v.toFixed(1)} ${units[i]}`;
};
const percentage = (v: number | undefined) => (v === undefined ? "—" : `${v.toFixed(1)}%`);
const ratioPct = (v: number | undefined) => (v === undefined || !Number.isFinite(v) ? "—" : `${(v * 100).toFixed(1)}%`);
const stamp = (v: string) => new Date(v).toLocaleString("zh-CN");
const probeVerdictMeta = (
  verdict: string,
): { label: string; variant: "default" | "secondary" | "destructive" | "outline" } => {
  switch (verdict) {
    case "sticky_ok":
      return { label: "粘性正常 (sticky_ok)", variant: "default" };
    case "upstream_random_lb":
      return { label: "上游随机漂移 (upstream_random_lb)", variant: "destructive" };
    case "no_cache_support":
      return { label: "未命中缓存 (no_cache_support)", variant: "secondary" };
    default:
      return { label: "探针异常", variant: "outline" };
  }
};
function LogLink({ query = "", children = "查看日志" }: { query?: string; children?: React.ReactNode }) {
  return (
    <Link
      className="inline-flex items-center gap-1 text-sm underline underline-offset-4"
      href={`/system/logs?q=${encodeURIComponent(query)}`}
    >
      {children}
      <ExternalLinkIcon className="size-3" />
    </Link>
  );
}

export function DiagnosticsPanel() {
  const [metrics, setMetrics] = React.useState<RuntimeMetrics | null>(null);
  const [cache, setCache] = React.useState<CacheDiagnostics | null>(null);
  const [errors, setErrors] = React.useState("");
  const [loading, setLoading] = React.useState(false);
  const [taskInput, setTaskInput] = React.useState("");
  const [task, setTask] = React.useState("");
  const [worker, setWorker] = React.useState("");
  const [filter, setFilter] = React.useState("");
  const [before, setBefore] = React.useState(0);
  const [version, setVersion] = React.useState(0);
  const [toggling, setToggling] = React.useState(false);
  const [confirmAction, setConfirmAction] = React.useState<"enable_capture" | "clear_samples" | null>(null);
  const [hostTools, setHostTools] = React.useState<HostToolStatus[]>([]);
  const [hostToolsNote, setHostToolsNote] = React.useState("");
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [probeProfileId, setProbeProfileId] = React.useState("default");
  const [probing, setProbing] = React.useState(false);
  const [probeResult, setProbeResult] = React.useState<CacheStickinessProbeResult | null>(null);
  const owner = React.useRef(createLatestRequest());
  React.useEffect(() => {
    api
      .hostToolsInventory()
      .then((r) => {
        setHostTools(r.tools);
        setHostToolsNote(r.note ?? "");
      })
      .catch(() => undefined);
    api
      .llmProfiles()
      .then((list) => setProfiles(list))
      .catch(() => undefined);
  }, []);
  React.useEffect(() => {
    const id = new URLSearchParams(window.location.search).get("task") ?? "";
    if (/^\d+$/.test(id)) {
      setTaskInput(id);
      setTask(id);
    }
  }, []);
  const refresh = React.useCallback(async () => {
    const request = owner.current.start();
    setLoading(true);
    const [m, c] = await Promise.allSettled([
      api.metrics(request.signal),
      api.cacheDiagnostics({ task, worker, cache: filter, before }, request.signal),
    ]);
    if (!request.alive()) return;
    const issues: string[] = [];
    if (m.status === "fulfilled") setMetrics(m.value);
    else issues.push(`运行指标：${(m.reason as Error).message}`);
    if (c.status === "fulfilled") setCache(c.value);
    else issues.push(`缓存诊断：${(c.reason as Error).message}`);
    setErrors(issues.join("；"));
    setLoading(false);
    if (m.status === "rejected" && c.status === "rejected") {
      throw new Error(issues.join("；"));
    }
  }, [task, worker, filter, before]);

  const filterKey = `${task}|${worker}|${filter}|${before}`;
  const prevFilterKeyRef = React.useRef(filterKey);
  React.useEffect(() => {
    if (prevFilterKeyRef.current !== filterKey) {
      prevFilterKeyRef.current = filterKey;
      setCache(null);
    }
  }, [filterKey]);

  React.useEffect(() => () => owner.current.cancel(), []);

  // 统一走 usePolling：最新页每 10 秒刷新（自动不可见暂停 + 失败退避），历史页仅单次拉取。
  usePolling(() => refresh(), before === 0 ? 10_000 : 0, [refresh, before, version]);

  async function runCapture(enabled: boolean) {
    if (toggling) return;
    setToggling(true);
    try {
      await api.setCacheDiagnostics({ enabled, seconds: 600 });
      setVersion((v) => v + 1);
      toast.success(enabled ? "结构诊断已开启 10 分钟" : "结构诊断已关闭并清空样本");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setToggling(false);
    }
  }

  async function runClearSamples() {
    if (toggling) return;
    setToggling(true);
    try {
      await api.setCacheDiagnostics({ clear: true });
      setVersion((v) => v + 1);
      toast.success("已清空结构样本");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setToggling(false);
    }
  }

  async function runStickinessProbe() {
    if (probing) return;
    setProbing(true);
    try {
      const res = await api.probeCacheStickiness(probeProfileId === "default" ? undefined : probeProfileId);
      setProbeResult(res);
      toast.success(`通道粘性检测完成：${probeVerdictMeta(res.verdict).label}`);
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setProbing(false);
    }
  }

  let captureState = "未读取";
  if (cache) captureState = cache.state.enabled ? "已开启" : "关闭";
  const resources = metrics?.system?.supported ? metrics.system : null;
  const counters = [
    ["CPU 占用", percentage(resources?.cpu.percent)],
    ["内存占用", percentage(resources?.memory.total_bytes ? resources.memory.percent : undefined)],
    ["数据目录磁盘占用", percentage(resources?.data_disk.total_bytes ? resources.data_disk.percent : undefined)],
    ["在途模型调用", fmt(metrics?.llm_in_flight)],
    ["数据库等待（累计）", fmt(metrics?.db?.wait)],
    ["SSE 溢出（累计）", fmt(metrics?.sse?.overflow_events)],
  ];

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <PanelHeader
        icon={<ActivityIcon />}
        title="运行体检"
        description="读取运行状态和计量；不会请求模型或目标。最新页每 10 秒刷新，历史页不自动翻回。"
        actions={
          <>
            <Button
              variant="outline"
              onClick={() => void api.downloadPrometheusMetrics().catch((e: Error) => toast.error(e.message))}
            >
              <DownloadIcon /> Prometheus
            </Button>
            <Button
              variant="outline"
              onClick={() => void api.downloadDiagnosticsBundle().catch((e: Error) => toast.error(e.message))}
            >
              <DownloadIcon /> 诊断包
            </Button>
            <Button variant="outline" onClick={() => setVersion((v) => v + 1)} disabled={loading}>
              <RefreshCwIcon />
              {loading ? "刷新中…" : "刷新"}
            </Button>
          </>
        }
      />
      {errors && (
        <div role="alert" className="rounded border p-3 text-sm">
          <AlertTriangleIcon className="mr-2 inline size-4" />
          刷新失败，保留可用的旧快照：{errors} <LogLink />
        </div>
      )}
      <div className="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-6">
        {counters.map(([label, value]) => (
          <Card key={label}>
            <CardContent className="space-y-2 p-4">
              <p className="text-muted-foreground text-xs">{label}</p>
              <p className="font-semibold text-2xl tabular-nums">{value}</p>
            </CardContent>
          </Card>
        ))}
      </div>
      <p className="text-muted-foreground text-xs">
        资源范围：{resources?.scope ?? "不支持或尚未采样"} · 更新：{metrics ? stamp(metrics.now) : "—"} ·
        累计指标在进程重启后重置；有累计值不等于当前正在故障。
      </p>
      <Card>
        <CardHeader>
          <CardTitle className="text-base">宿主工具</CardTitle>
        </CardHeader>
        <CardContent className="space-y-2">
          <div className="flex flex-wrap gap-1.5">
            {hostTools.map((t) => (
              <Badge key={t.name} variant={t.available ? "secondary" : t.required ? "destructive" : "outline"}>
                {t.name}
                {t.version ? ` · ${t.version.slice(0, 40)}` : t.available ? "" : " · 缺失"}
              </Badge>
            ))}
          </div>
          {hostToolsNote && <p className="text-muted-foreground text-xs">{hostToolsNote}</p>}
        </CardContent>
      </Card>

      <div className="grid gap-4 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle className="text-base">连接、写入与传输</CardTitle>
          </CardHeader>
          <CardContent className="space-y-2 text-sm">
            <p>
              数据库连接：使用 {fmt(metrics?.db?.in_use)} / 打开 {fmt(metrics?.db?.open)} / 上限{" "}
              {fmt(metrics?.db?.max_open)}
            </p>
            <p>
              活动入库失败：{fmt(metrics?.dropped_activity?.total)}（累计） <LogLink query="activity" />
            </p>
            <p>
              HTTP 请求：{fmt(metrics?.http?.total)} · 慢请求：{fmt(metrics?.http?.slow_total)}（累计）{" "}
              <LogLink query="http" />
            </p>
            <p>
              运行时 goroutine：{fmt(metrics?.runtime?.goroutines)} · 启动时长：{fmt(metrics?.uptime_seconds)} 秒
            </p>
            <p>
              活跃 SSE 订阅：任务流 <b>{fmt(metrics?.sse?.task_subscribers)}</b> · 审批流{" "}
              <b>{fmt(metrics?.sse?.approval_subscribers)}</b>
            </p>
            <p>
              Observer / TMS 自动纠偏：总计 <b>{fmt(metrics?.observer_steers?.total)}</b>（停滞{" "}
              {fmt(metrics?.observer_steers?.stagnation)} · 突破 {fmt(metrics?.observer_steers?.breakthrough)} · TMS
              前提失效 {fmt(metrics?.observer_steers?.tms_premise_invalidated)} · Dead-End{" "}
              {fmt(metrics?.observer_dead_ends)} · 中途抽检 {fmt(metrics?.observer_midrun_checks)}）
            </p>
            <p>
              同伴共享广播：<b>{fmt(metrics?.peer_technique_broadcasts)}</b> · Planner 自动重置上下文：
              <b>{fmt(metrics?.planner_auto_context_resets?.total)}</b>（偏航{" "}
              {fmt(metrics?.planner_auto_context_resets?.persistent_drift)} · 零产出{" "}
              {fmt(metrics?.planner_auto_context_resets?.low_yield_reconcile)}）
            </p>
            <p>
              黑板刷新提交：<b>{fmt(metrics?.blackboard_flush?.commits_total)}</b> 次（慢提交{" "}
              {fmt(metrics?.blackboard_flush?.slow_commits_total)} · 均耗{" "}
              {fmt(metrics?.blackboard_flush?.avg_commit_ms)} ms · 峰值{" "}
              {fmt(metrics?.blackboard_flush?.max_commit_ms)} ms）
            </p>
            <p>
              反反制 / 敌对目标告警：总计 <b>{fmt(metrics?.hostile_alerts?.total)}</b>（Canary{" "}
              {fmt(metrics?.hostile_alerts?.canary)} · 载荷陷阱 {fmt(metrics?.hostile_alerts?.trap)} · 污点溯源{" "}
              {fmt(metrics?.hostile_alerts?.taint)}）
            </p>
            <p>
              CAS 内容归档（<code>content_artifacts</code>）：<b>{fmt(metrics?.content_artifacts?.rows)}</b> 条 ·{" "}
              <b>{fmtBytes(metrics?.content_artifacts?.bytes)}</b>
            </p>
            <p>
              <Link href="/system/llm" className="underline underline-offset-4">
                模型配置与故障转移
              </Link>{" "}
              ·{" "}
              <Link href="/system/storage" className="underline underline-offset-4">
                存储体检与清理
              </Link>
            </p>
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle className="text-base">HTTP 路径统计（进程累计）</CardTitle>
          </CardHeader>
          <CardContent className="overflow-x-auto">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>路径</TableHead>
                  <TableHead>请求</TableHead>
                  <TableHead>4xx / 5xx</TableHead>
                  <TableHead>P95</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {metrics?.http?.by_path.map((r) => (
                  <TableRow key={r.path}>
                    <TableCell className="font-mono text-xs">{r.path}</TableCell>
                    <TableCell>{fmt(r.count)}</TableCell>
                    <TableCell>
                      {r.errors_4xx} / {r.errors_5xx}
                    </TableCell>
                    <TableCell>{r.count ? `${r.p95_ms} ms` : "—"}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      </div>
      <Card>
        <CardHeader>
          <CardTitle className="text-base">模型配置统计（近 24 小时）</CardTitle>
        </CardHeader>
        <CardContent className="overflow-x-auto">
          <Table className="min-w-[48rem]">
            <TableHeader>
              <TableRow>
                <TableHead>配置</TableHead>
                <TableHead>调用</TableHead>
                <TableHead>输入 / 输出</TableHead>
                <TableHead>缓存命中率</TableHead>
                <TableHead>零缓存调用</TableHead>
                <TableHead>P50 / P95</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {metrics?.llm?.by_profile.map((r) => (
                <TableRow key={r.key}>
                  <TableCell>{r.key || "默认配置"}</TableCell>
                  <TableCell>{fmt(r.calls)}</TableCell>
                  <TableCell>
                    {fmt(r.input_tokens)} / {fmt(r.output_tokens)}
                  </TableCell>
                  <TableCell>{diagnosticHitRate(r.input_tokens, r.cache_read)}</TableCell>
                  <TableCell>{fmt(r.zero_cache_calls)}</TableCell>
                  <TableCell>{r.calls ? `${r.p50_ms} / ${r.p95_ms} ms` : "—"}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <p className="mt-3 text-muted-foreground text-xs">
            首调零缓存会话：
            {metrics?.llm
              ? Object.entries(metrics.llm.cold_start_sessions)
                  .map(([name, count]) => `${name} ${count}`)
                  .join(" · ") || "0"
              : "—"}
            。零缓存调用还包括会话中途零命中的情况，两者不能混同。
          </p>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle className="text-base">KV 缓存成本归因、副本漂移与粘性探针</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-6">
            <div className="rounded border p-3">
              <p className="text-muted-foreground text-xs">缓存命中率（近 24h）</p>
              <p className="mt-1 font-semibold text-xl tabular-nums">{ratioPct(cache?.economics?.cache_hit_rate)}</p>
              <p className="text-muted-foreground text-xs">命中 {fmt(cache?.economics?.cache_hit_tokens)}</p>
            </div>
            <div className="rounded border p-3">
              <p className="text-muted-foreground text-xs">缓存未命中 Token</p>
              <p className="mt-1 font-semibold text-xl tabular-nums">{fmt(cache?.economics?.cache_miss_tokens)}</p>
              <p className="text-muted-foreground text-xs">写入 {fmt(cache?.economics?.cache_write_tokens)}</p>
            </div>
            <div className="rounded border p-3">
              <p className="text-muted-foreground text-xs">输出 Token 占比</p>
              <p className="mt-1 font-semibold text-xl tabular-nums">
                {ratioPct(cache?.economics?.output_token_ratio)}
              </p>
              <p className="text-muted-foreground text-xs">输出 {fmt(cache?.economics?.output_tokens)}</p>
            </div>
            <div className="rounded border p-3">
              <p className="text-muted-foreground text-xs">平均会话轮次（Turns/Session）</p>
              <p className="mt-1 font-semibold text-xl tabular-nums">
                {cache?.economics ? cache.economics.avg_turns_per_session.toFixed(1) : "—"}
              </p>
              <p className="text-muted-foreground text-xs">
                {fmt(cache?.economics?.calls)} 次 / {fmt(cache?.economics?.sessions)} 会话
              </p>
            </div>
            <div className="rounded border p-3">
              <p className="text-muted-foreground text-xs">副本漂移 / 本地断链</p>
              <p className="mt-1 font-semibold text-xl tabular-nums">
                {fmt(cache?.prefix_guard?.replica_drifts_total)} / {fmt(cache?.prefix_guard?.local_breaks_total)}
              </p>
              <p className="text-muted-foreground text-xs">常驻检查 {fmt(cache?.prefix_guard?.inspected_total)} 次</p>
            </div>
            <div className="rounded border p-3">
              <p className="text-muted-foreground text-xs">PrefixPacer 等待 / 降档</p>
              <p className="mt-1 font-semibold text-xl tabular-nums">
                {fmt(cache?.prefix_pacer?.waits_total)} / {fmt(cache?.prefix_pacer?.drift_throttles_total)}
              </p>
              <p className="text-muted-foreground text-xs">
                并发上限 {cache?.prefix_pacer?.default_max_in_flight ?? "—"} · 错峰{" "}
                {cache?.prefix_pacer?.default_stagger_ms ?? "—"}ms · 降档桶{" "}
                {fmt(cache?.prefix_pacer?.throttled_buckets)}
              </p>
            </div>
          </div>

          {cache?.economics && cache.economics.by_profile.length > 0 && (
            <div className="overflow-x-auto">
              <Table className="min-w-[48rem]">
                <TableHeader>
                  <TableRow>
                    <TableHead>配置 / 模型</TableHead>
                    <TableHead>调用 / 会话</TableHead>
                    <TableHead>轮次/会话</TableHead>
                    <TableHead>命中 / 未命中 / 输出</TableHead>
                    <TableHead>缓存命中率</TableHead>
                    <TableHead>输出占比</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {cache.economics.by_profile.map((row) => (
                    <TableRow key={`${row.profile_name}|${row.model}`}>
                      <TableCell>
                        <p>{row.profile_name}</p>
                        <p className="text-muted-foreground text-xs">{row.model}</p>
                      </TableCell>
                      <TableCell>
                        {fmt(row.calls)} / {fmt(row.sessions)}
                      </TableCell>
                      <TableCell className="tabular-nums">{row.avg_turns_per_session.toFixed(1)}</TableCell>
                      <TableCell className="tabular-nums">
                        {fmt(row.cache_hit_tokens)} / {fmt(row.cache_miss_tokens)} / {fmt(row.output_tokens)}
                      </TableCell>
                      <TableCell className="tabular-nums">{ratioPct(row.cache_hit_rate)}</TableCell>
                      <TableCell className="tabular-nums">{ratioPct(row.output_token_ratio)}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}

          {cache?.prefix_guard && cache.prefix_guard.recent_anomalies.length > 0 && (
            <div className="space-y-1.5">
              <p className="font-medium text-xs">最近 PrefixGuard 异常事件（最多保留 20 条，零原文）</p>
              <div className="space-y-1">
                {cache.prefix_guard.recent_anomalies.slice(0, 6).map((ev, idx) => (
                  <div
                    key={`${ev.at}-${ev.session}-${idx}`}
                    className="flex flex-wrap items-center gap-2 rounded border px-2.5 py-1.5 text-xs"
                  >
                    <Badge variant={ev.kind === "upstream_replica_drift" ? "destructive" : "secondary"}>
                      {ev.kind === "upstream_replica_drift" ? "副本漂移" : `本地断链 · ${ev.cause}`}
                    </Badge>
                    <span className="text-muted-foreground">{stamp(ev.at)}</span>
                    <span className="font-mono">{ev.model}</span>
                    <span className="max-w-48 truncate font-mono text-muted-foreground" title={ev.session}>
                      {ev.session}
                    </span>
                    {ev.kind === "upstream_replica_drift" ? (
                      <span>
                        命中 {fmt(ev.prev_hit_tokens)} → {fmt(ev.hit_tokens)}（{ratioPct(ev.hit_rate)}）
                      </span>
                    ) : (
                      <span>
                        共享前缀 {ev.shared_messages ?? 0}/{ev.prev_messages ?? 0}
                      </span>
                    )}
                  </div>
                ))}
              </div>
            </div>
          )}

          <div className="space-y-3 rounded border p-3">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-sm">通道缓存粘性探针</span>
              <Select value={probeProfileId} onValueChange={setProbeProfileId}>
                <SelectTrigger className="w-56">
                  <SelectValue placeholder="选择 LLM 配置" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="default">当前默认配置</SelectItem>
                  {profiles.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name} ({p.model})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <Button size="sm" variant="outline" disabled={probing} onClick={() => void runStickinessProbe()}>
                {probing ? "串行探测中（3 轮）…" : "测试通道缓存粘性"}
              </Button>
            </div>
            <p className="text-muted-foreground text-xs">
              手动点击才会发起 3
              次串行极短同前缀请求（max_tokens=16，关闭思考），用于秒级区分「并发副本漂移」还是「中转网关本身无缓存/跨节点随机轮询」。
            </p>
            {probeResult && (
              <div className="space-y-2 rounded bg-muted/40 p-3 text-xs">
                <div className="flex flex-wrap items-center gap-2">
                  <Badge variant={probeVerdictMeta(probeResult.verdict).variant}>
                    {probeVerdictMeta(probeResult.verdict).label}
                  </Badge>
                  <span className="font-medium">
                    {probeResult.profile_name || "默认配置"} · {probeResult.model}
                  </span>
                  <span className="text-muted-foreground">{stamp(probeResult.probed_at)}</span>
                </div>
                <p>{probeResult.summary}</p>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>轮次</TableHead>
                      <TableHead>输入 Token</TableHead>
                      <TableHead>缓存命中</TableHead>
                      <TableHead>命中率</TableHead>
                      <TableHead>延迟</TableHead>
                      <TableHead>备注</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {probeResult.rounds.map((r) => (
                      <TableRow key={r.round}>
                        <TableCell>第 {r.round} 轮</TableCell>
                        <TableCell className="tabular-nums">{fmt(r.input_tokens)}</TableCell>
                        <TableCell className="tabular-nums">{fmt(r.cache_read_tokens)}</TableCell>
                        <TableCell className="tabular-nums">{ratioPct(r.hit_rate)}</TableCell>
                        <TableCell className="tabular-nums">{r.latency_ms} ms</TableCell>
                        <TableCell className="text-destructive">{r.error || "OK"}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
          </div>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle className="text-base">逐调用计量与结构样本</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="flex flex-wrap items-center gap-2">
            <Input
              className="w-40"
              aria-label="任务 ID"
              placeholder="任务 ID，留空为全部"
              value={taskInput}
              onChange={(e) => setTaskInput(e.target.value)}
            />
            <Button
              variant="outline"
              onClick={() => {
                setTask(taskInput.trim());
                setBefore(0);
                setVersion((v) => v + 1);
              }}
            >
              查询
            </Button>
            <Select
              value={worker || "all"}
              onValueChange={(v) => {
                setWorker(v === "all" ? "" : v);
                setBefore(0);
              }}
            >
              <SelectTrigger className="w-36">
                <SelectValue placeholder="全部角色" />
              </SelectTrigger>
              <SelectContent>
                {[
                  ["all", "全部角色"],
                  ["planner", "Planner"],
                  ["worker", "Worker"],
                  ["goals", "Goals"],
                  ["mainagent", "主 Agent"],
                ].map(([v, label]) => (
                  <SelectItem key={v} value={v}>
                    {label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Select
              value={filter || "all"}
              onValueChange={(v) => {
                setFilter(v === "all" ? "" : v);
                setBefore(0);
              }}
            >
              <SelectTrigger className="w-36">
                <SelectValue placeholder="全部用量" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部用量</SelectItem>
                <SelectItem value="zero">零缓存</SelectItem>
                <SelectItem value="low">命中率低于 50%</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <Badge variant="outline">结构诊断：{captureState}</Badge>
            {cache?.state.environment ? (
              <span>由环境变量启用，需修改环境后重启关闭。</span>
            ) : (
              <>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={!cache || toggling}
                  onClick={() => {
                    if (cache?.state.enabled) {
                      void runCapture(false);
                    } else {
                      setConfirmAction("enable_capture");
                    }
                  }}
                >
                  {cache?.state.enabled ? "关闭并清空" : "开启 10 分钟"}
                </Button>
                {cache?.state.expires_at && <span>到期：{stamp(cache.state.expires_at)}</span>}
              </>
            )}
            <Button size="sm" variant="ghost" disabled={toggling} onClick={() => setConfirmAction("clear_samples")}>
              清空结构样本
            </Button>
          </div>
          <p className="text-muted-foreground text-xs">
            计量始终可见，不要求录制正文。结构样本仅留本进程近 30 分钟、最多 256 条，本次展示最近 100
            条；不保存正文、请求头或凭据，重启即丢失。角色/缓存筛选作用于计量，结构样本按任务筛选。
          </p>
          <div className="overflow-x-auto">
            <Table className="min-w-[52rem]">
              <TableHeader>
                <TableRow>
                  <TableHead>时间 / 调用 ID</TableHead>
                  <TableHead>任务 / 角色</TableHead>
                  <TableHead>实际配置 / 模型</TableHead>
                  <TableHead>输入 / 输出</TableHead>
                  <TableHead>缓存读 / 写</TableHead>
                  <TableHead>命中率</TableHead>
                  <TableHead>状态 / 延迟</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {cache?.calls.map((r) => (
                  <TableRow key={r.id}>
                    <TableCell className="whitespace-nowrap text-xs">
                      {stamp(r.at)}
                      <br />#{r.id}
                    </TableCell>
                    <TableCell>
                      #{r.task_id || "非任务"} · {r.worker}
                      <p className="max-w-56 truncate font-mono text-xs" title={r.session}>
                        {r.session}
                      </p>
                    </TableCell>
                    <TableCell>
                      <p>{r.profile || "默认"}</p>
                      <p className="max-w-56 truncate text-xs">{r.model}</p>
                    </TableCell>
                    <TableCell>
                      {fmt(r.input)} / {fmt(r.output)}
                    </TableCell>
                    <TableCell>
                      {fmt(r.cache_read)} / {fmt(r.cache_write)}
                    </TableCell>
                    <TableCell>
                      {diagnosticHitRate(r.input, r.cache_read)}
                      {r.first_call && <p className="text-muted-foreground text-xs">会话首调</p>}
                    </TableCell>
                    <TableCell>
                      <Badge variant="outline">{r.status}</Badge> {r.latency_ms} ms
                    </TableCell>
                  </TableRow>
                ))}
                {cache && !cache.calls.length && (
                  <TableRow>
                    <TableCell colSpan={7} className="py-6 text-center text-muted-foreground">
                      该条件下没有计量样本，不代表命中率为 0。
                    </TableCell>
                  </TableRow>
                )}
              </TableBody>
            </Table>
          </div>
          <div className="flex gap-2">
            <Button size="sm" variant="outline" disabled={!before} onClick={() => setBefore(0)}>
              返回最新
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={!cache?.next_before || loading}
              onClick={() => {
                if (cache?.next_before) setBefore(cache.next_before);
              }}
            >
              更早调用
            </Button>
          </div>
          <p className="text-muted-foreground text-xs">
            下列请求 ID 与计量调用 ID 不是同一编号。原始 usage
            帧可能是累计快照，不能相加或替代台账。仅提供实际配置名称；没有明确路由事件时，不猜测切换配置的原因。
          </p>
          <div className="space-y-3">
            {cache?.requests.map((r) => (
              <details key={r.id} className="min-w-0 rounded border p-3 text-sm">
                <summary className="cursor-pointer">
                  结构请求 #{r.id} · {stamp(r.at)} · {r.model} · HTTP {r.status || "未取得响应"}
                  {!r.complete ? " · 观察中" : ""}
                </summary>
                <div className="mt-3 min-w-0 space-y-2">
                  <p className="break-all font-mono text-xs">会话：{r.session}</p>
                  <p>{cacheStructureExplanation(r)}</p>
                  <p>
                    消息数：{r.messages} · 前序消息数：{r.previous_messages} · 共享前缀：{r.shared_messages}
                    {r.since_previous_ms ? ` · 距上次 ${(r.since_previous_ms / 1000).toFixed(1)}s` : ""}
                    {r.miss_cause ? ` · 归因 ${r.miss_cause}` : ""}
                  </p>
                  <p className="break-all font-mono text-xs">
                    system：{r.system.bytes} bytes · {r.system.sha256}
                    <br />
                    tools：{r.tools.bytes} bytes · {r.tools.sha256}
                  </p>
                  <p>断点：{r.breakpoints.join("、") || "未发现显式断点"}（并非所有协议都需显式断点）</p>
                  <p>
                    usage 观察帧：{r.observed_frames}，保留首帧与最新帧，最多 16 条。
                    {r.truncated ? "存在超限帧，未采集其内容。" : ""}
                  </p>
                  {r.frames.length ? (
                    <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded bg-muted p-3 text-xs">
                      {JSON.stringify(r.frames, null, 2)}
                    </pre>
                  ) : (
                    <p className="text-muted-foreground">无原始用量帧；缺少样本时，缓存原因未知。</p>
                  )}
                </div>
              </details>
            ))}
            {cache && !cache.requests.length && (
              <p className="rounded border p-4 text-muted-foreground text-sm">
                尚无结构样本，缓存归因未知。可在需要排查时短暂开启；此页面不会主动调用模型来制造样本。
              </p>
            )}
          </div>
        </CardContent>
      </Card>

      <AlertDialog open={confirmAction !== null} onOpenChange={(o) => !o && setConfirmAction(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {confirmAction === "enable_capture" ? "开启本进程 10 分钟结构诊断？" : "确认清空结构样本？"}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {confirmAction === "enable_capture"
                ? "只记录哈希、长度、断点和用量数值，不记录正文/凭据，不发送额外模型请求。重启后样本丢失。"
                : "只清空内存中的结构样本，不删除数据库计量台账。"}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={toggling}>取消</AlertDialogCancel>
            <AlertDialogAction
              disabled={toggling}
              onClick={(e) => {
                e.preventDefault();
                const act = confirmAction;
                setConfirmAction(null);
                if (act === "enable_capture") void runCapture(true);
                else if (act === "clear_samples") void runClearSamples();
              }}
            >
              确认
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
