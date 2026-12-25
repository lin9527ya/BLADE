"use client";

import * as React from "react";

import Link from "next/link";

import {
  AnchorIcon,
  ArrowDownIcon,
  ArrowUpIcon,
  ArrowUpToLineIcon,
  BanIcon,
  BugIcon,
  ChevronRightIcon,
  CloudIcon,
  CompassIcon,
  FlagIcon,
  FlaskConicalIcon,
  FootprintsIcon,
  GitBranchIcon,
  KeyIcon,
  LayersIcon,
  LightbulbIcon,
  type LucideIcon,
  NetworkIcon,
  PackageOpenIcon,
  PauseIcon,
  PinIcon,
  PinOffIcon,
  PlayIcon,
  SearchIcon,
  SendIcon,
  ShieldCheckIcon,
  TargetIcon,
} from "lucide-react";
import { toast } from "sonner";

import { PayloadBeautified } from "@/components/_parts/node-detail-dialog";
import { StatusBadge } from "@/components/status-badge";
import { TablePagination } from "@/components/table-pagination";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardFooter } from "@/components/ui/card";
import { HoverCard, HoverCardContent, HoverCardTrigger } from "@/components/ui/hover-card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Skeleton } from "@/components/ui/skeleton";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import { workerOriginHref } from "@/lib/broadcast-format";
import { type Tone, toneClasses, toneDot } from "@/lib/status";
import { taskAssetTypeLabel } from "@/lib/task-assets";
import type { Edge, ExploreKind, FindingAsset, NewAssetType, TaskNode } from "@/lib/types";
import { cn } from "@/lib/utils";

const PAGE_SIZES = [20, 50, 100];
const POLL_MS = 8000;

type KindMeta = { label: string; icon: LucideIcon; dot: string; chip: string };

// 播报板自己的展示元数据。刻意不复用探索链路图那份:图是拓扑视角(节点卡片、连线配色),
// 播报是流水视角(时间轴行),两边的信息密度和配色需求不同,各自演进更省事。
const KIND_META: Record<string, KindMeta> = {
  begin: {
    label: "起点",
    icon: FlagIcon,
    dot: "bg-slate-500",
    chip: "bg-slate-500/15 text-slate-600 dark:text-slate-300",
  },
  task: {
    label: "根任务",
    icon: FlagIcon,
    dot: "bg-slate-500",
    chip: "bg-slate-500/15 text-slate-600 dark:text-slate-300",
  },
  goal: {
    label: "目标",
    icon: TargetIcon,
    dot: "bg-emerald-500",
    chip: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400",
  },
  intent: {
    label: "意图",
    icon: CompassIcon,
    dot: "bg-blue-500",
    chip: "bg-blue-500/15 text-blue-600 dark:text-blue-400",
  },
  fact: {
    label: "事实",
    icon: FlaskConicalIcon,
    dot: "bg-amber-500",
    chip: "bg-amber-500/15 text-amber-600 dark:text-amber-400",
  },
  finding: {
    label: "漏洞",
    icon: BugIcon,
    dot: "bg-rose-500",
    chip: "bg-rose-500/15 text-rose-600 dark:text-rose-400",
  },
  hint: {
    label: "提示",
    icon: LightbulbIcon,
    dot: "bg-violet-500",
    chip: "bg-violet-500/15 text-violet-600 dark:text-violet-400",
  },
  digest: {
    label: "压缩",
    icon: LayersIcon,
    dot: "bg-teal-500",
    chip: "bg-teal-500/15 text-teal-600 dark:text-teal-400",
  },
  // 战果：利用成功之后的产物。单独配色是必须的——它们此前会落进 `?? KIND_META.fact`
  // 的兜底里显示成「事实」，人就看不出「这个任务打穿了什么」。
  foothold: {
    label: "据点",
    icon: AnchorIcon,
    dot: "bg-orange-500",
    chip: "bg-orange-500/15 text-orange-600 dark:text-orange-400",
  },
  credential: {
    label: "凭据",
    icon: KeyIcon,
    dot: "bg-cyan-500",
    chip: "bg-cyan-500/15 text-cyan-600 dark:text-cyan-400",
  },
  // 遗留物：我们留在目标上的东西。与战果相反——那些是"拿到了什么"，这个是"留下了什么"，
  // 没清掉的就是留在客户系统上的后门，所以单独配色、单独可筛。
  artifact: {
    label: "遗留物",
    icon: PackageOpenIcon,
    dot: "bg-violet-500",
    chip: "bg-violet-500/15 text-violet-600 dark:text-violet-400",
  },
  // 检测验证：一次进攻动作有没有被检出。它既不是战果也不是漏洞，单列。
  detection: {
    label: "检测",
    icon: ShieldCheckIcon,
    dot: "bg-emerald-500",
    chip: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400",
  },
  // 域内/云上对象：枚举结果的沉淀，与图视图里的类型元信息保持一致。
  ad_object: {
    label: "AD 对象",
    icon: NetworkIcon,
    dot: "bg-purple-500",
    chip: "bg-purple-500/15 text-purple-600 dark:text-purple-400",
  },
  cloud_object: {
    label: "云对象",
    icon: CloudIcon,
    dot: "bg-sky-500",
    chip: "bg-sky-500/15 text-sky-600 dark:text-sky-400",
  },
  // 目标侧痕迹：预期/观察到的可检出信号；与遗留物分开，清理状态在「痕迹」页签管理。
  footprint: {
    label: "痕迹",
    icon: FootprintsIcon,
    dot: "bg-rose-500",
    chip: "bg-rose-500/15 text-rose-600 dark:text-rose-400",
  },
};

// 可筛选的类型。起点(fact/state=origin)不单独列,它跟着「事实」一起过滤。
const FILTER_KINDS: ExploreKind[] = [
  "goal",
  "intent",
  "fact",
  "finding",
  "hint",
  "digest",
  "foothold",
  "credential",
  "artifact",
  "footprint",
  "detection",
  "ad_object",
  "cloud_object",
];

const REL_LABEL: Record<string, string> = {
  spawns: "派生",
  derived_from: "意图链",
  yields: "产出",
  proves: "证明",
  covers: "压缩",
  uses: "动用",
  depends_on: "依赖",
  reaches: "可达",
  leaves: "留下痕迹",
  contradicts: "矛盾",
  supersedes: "替代",
  member_of: "成员",
  admin_to: "本机管理员",
  session_on: "有会话",
  can: "权限",
};

const STATE_FILTER_OPTIONS = [
  { value: "", label: "全部状态" },
  { value: "open", label: "待领/未达成" },
  { value: "running", label: "执行中" },
  { value: "paused", label: "已暂停" },
  { value: "done", label: "已完成" },
  { value: "met", label: "已达成" },
  { value: "abandoned", label: "已放弃" },
  { value: "confirmed", label: "已确认" },
  { value: "dismissed", label: "已排除/否定" },
  { value: "ruled_out", label: "已排除" },
  { value: "open_proof_gap", label: "待补证" },
  { value: "negative", label: "已测（未发现）" },
  { value: "blocked", label: "执行出错" },
  { value: "exhausted", label: "预算耗尽" },
  { value: "no_output", label: "无产出" },
  { value: "waiting", label: "等待前置" },
  { value: "race_lost", label: "赛马落选" },
  { value: "deleted", label: "已删除" },
  { value: "active", label: "在手/生效中" },
  { value: "lost", label: "已丢失" },
  { value: "cleaned", label: "已清理" },
];

// goal / intent 的状态语义由全局 status 表提供(StatusBadge);其余类型的状态只在
// 图和播报里出现,这里补一份。
const STATE_META: Record<string, Record<string, { label: string; tone: Tone }>> = {
  fact: {
    origin: { label: "起点", tone: "slate" },
    confirmed: { label: "已确认", tone: "green" },
    dismissed: { label: "已否定", tone: "slate" },
  },
  hint: {
    active: { label: "待采纳", tone: "violet" },
    consumed: { label: "已采纳", tone: "slate" },
  },
  digest: {
    active: { label: "生效中", tone: "green" },
    superseded: { label: "已替代", tone: "slate" },
  },
  footprint: {
    open: { label: "未处置", tone: "amber" },
    unknown: { label: "未确认", tone: "slate" },
    accepted: { label: "接受风险", tone: "violet" },
    cleaned: { label: "已清理", tone: "green" },
    not_found: { label: "未发现", tone: "slate" },
  },
  finding: {
    confirmed: { label: "已确认", tone: "red" },
    dismissed: { label: "已排除", tone: "slate" },
    ruled_out: { label: "已排除", tone: "slate" },
    open_proof_gap: { label: "待补证", tone: "amber" },
  },
  foothold: {
    active: { label: "在手", tone: "green" },
    lost: { label: "已丢失", tone: "slate" },
  },
  credential: {
    active: { label: "在手", tone: "green" },
    lost: { label: "已丢失", tone: "slate" },
  },
  artifact: {
    active: { label: "未清理", tone: "amber" },
    removed: { label: "已清理", tone: "green" },
    unknown: { label: "未确认", tone: "slate" },
  },
  detection: {
    triggered: { label: "已检出", tone: "amber" },
    not_triggered: { label: "未检出", tone: "green" },
    unknown: { label: "未知", tone: "slate" },
  },
  ad_object: {
    active: { label: "在册", tone: "violet" },
  },
  cloud_object: {
    active: { label: "在册", tone: "blue" },
  },
};

// 任务根是 state=origin 的 fact,播报里读作「起点」。
function viewKind(n: TaskNode): string {
  return n.type === "fact" && n.state === "origin" ? "begin" : n.type;
}

const SUMMARY_FIELDS: Record<string, string[]> = {
  begin: ["summary", "description"],
  task: ["summary", "description"],
  goal: ["text"],
  intent: ["summary"],
  fact: ["summary"],
  finding: ["name", "summary"],
  hint: ["text", "summary"],
  digest: ["body", "summary"],
  foothold: ["summary"],
  credential: ["summary"],
  artifact: ["summary"],
  footprint: ["summary"],
  detection: ["summary"],
  ad_object: ["name", "sam"],
  cloud_object: ["name"],
};

function summaryOf(n: TaskNode): string {
  const raw = n.payload ?? "";
  if (!raw.trim()) return "";
  for (const field of SUMMARY_FIELDS[viewKind(n)] ?? []) {
    try {
      const obj: unknown = JSON.parse(raw);
      if (obj && typeof obj === "object") {
        const v = (obj as Record<string, unknown>)[field];
        if (typeof v === "string" && v.trim()) return v;
      }
    } catch {
      return raw; // 非 JSON payload:原样播报
    }
  }
  return raw;
}

function prettyPayload(raw?: string): string {
  if (!raw?.trim()) return "（无 payload）";
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

// PayloadPanel：默认按字段美化（凭据/遗留物直接看到账号、目标、位置、清理方式等），
// 需要核对原样时切到原始 JSON。凭据明文由服务端脱敏，这里只提示去节点详情查看。
function PayloadPanel({ node, maxClass = "max-h-64" }: { node: TaskNode; maxClass?: string }) {
  const [raw, setRaw] = React.useState(false);
  const redacted = React.useMemo(() => {
    try {
      const d: unknown = JSON.parse(node.payload ?? "");
      return !!d && typeof d === "object" && (d as Record<string, unknown>).secret_redacted === true;
    } catch {
      return false;
    }
  }, [node.payload]);
  return (
    <div>
      <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium text-muted-foreground text-xs">payload</span>
        <div className="flex items-center gap-2">
          {redacted && <span className="text-[10px] text-muted-foreground">凭据本体已脱敏</span>}
          <button
            type="button"
            onClick={() => setRaw((v) => !v)}
            className="text-[11px] text-muted-foreground underline underline-offset-2 hover:text-foreground"
          >
            {raw ? "美化" : "原始 JSON"}
          </button>
        </div>
      </div>
      {raw ? (
        <pre
          className={cn(
            maxClass,
            "overflow-auto whitespace-pre-wrap rounded-md border bg-background p-3 font-mono text-[11px]",
          )}
        >
          {prettyPayload(node.payload)}
        </pre>
      ) : (
        <div className={cn(maxClass, "overflow-auto rounded-md border bg-background p-3")}>
          <PayloadBeautified node={node} />
        </div>
      )}
    </div>
  );
}

function relTime(ts: number, now: number): string {
  if (!now || !ts) return "";
  const sec = Math.max(0, (now - ts) / 1000);
  if (sec < 60) return "刚刚";
  if (sec < 3600) return `${Math.floor(sec / 60)} 分钟前`;
  if (sec < 86400) return `${Math.floor(sec / 3600)} 小时前`;
  return `${Math.floor(sec / 86400)} 天前`;
}

const dayFmt = new Intl.DateTimeFormat("zh-CN", { month: "long", day: "numeric", weekday: "short" });
const clockFmt = new Intl.DateTimeFormat("zh-CN", {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});

function NodeStateBadge({ node }: { node: TaskNode }) {
  if (node.type === "goal") return <StatusBadge domain="goal" value={node.state} dot />;
  if (node.type === "intent") return <StatusBadge domain="intent" value={node.state} dot />;
  // finding 的节点 state 是 confirmed/open_proof_gap/ruled_out，但人的处置状态在
  // findings.status（report_finding 默认 pending）。用 finding_status 才不会把
  // 待处理漏洞显示成「已确认」。
  if (node.type === "finding") {
    return <StatusBadge domain="finding" value={node.finding_status || node.state} dot />;
  }
  const meta = STATE_META[node.type]?.[node.state];
  if (!meta) return null;
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 whitespace-nowrap rounded-md border px-2 py-0.5 font-medium text-xs",
        toneClasses[meta.tone],
      )}
    >
      <span className={cn("size-1.5 rounded-full", toneDot[meta.tone])} />
      {meta.label}
    </span>
  );
}

function KindChip({ kind }: { kind: string }) {
  const meta = KIND_META[kind] ?? KIND_META.fact;
  return (
    <span className={cn("whitespace-nowrap rounded px-1.5 py-0.5 font-medium text-xs", meta.chip)}>{meta.label}</span>
  );
}

// 节点锚定的资产:类型标签 + 可辨识文本。数据随播报页一起下发(node id → 资产),
// 展开时直接展示,不额外请求。
function AssetList({ assets, dense = false }: { assets: FindingAsset[]; dense?: boolean }) {
  if (assets.length === 0) return null;
  return (
    <div>
      <div className="mb-1.5 font-medium text-muted-foreground text-xs">涉及资产 · {assets.length}</div>
      <ul className="flex flex-wrap gap-1.5">
        {assets.map((a) => {
          // 运行时 a.type 可能是标签表未覆盖的类型,退回原始字符串。转一层类型让回退不被判成多余。
          const typeLabel =
            (taskAssetTypeLabel as (t: NewAssetType) => string | undefined)(a.type as NewAssetType) || a.type;
          return (
            <li
              key={a.id}
              className={cn(
                "inline-flex max-w-full items-center gap-1.5 rounded-md border bg-background px-2 py-0.5",
                dense && "text-xs",
              )}
              title={`${typeLabel} · ${a.label}`}
            >
              <span className="shrink-0 rounded bg-muted px-1 text-[10px] text-muted-foreground">{typeLabel}</span>
              <code className="truncate font-mono text-xs">{a.label}</code>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function OriginLabel({
  taskId,
  origin,
  inherited,
  className,
}: {
  taskId: string;
  origin?: string;
  inherited?: boolean;
  className?: string;
}) {
  const text = origin || "system";
  const href = workerOriginHref(taskId, origin, inherited);
  if (!href) {
    return <span className={cn("text-muted-foreground", className)}>{text}</span>;
  }
  return (
    <Link
      href={href}
      title="跳转到对应 Worker 会话"
      className={cn("font-mono text-primary underline-offset-2 hover:underline", className)}
    >
      {text}
    </Link>
  );
}

// 悬停在上下游条目上时弹出的节点名片:类型/状态/来源/时间 + 摘要 + payload 片段 + 涉及资产。
// 数据来自本页已经拿到的 refs,不额外发请求——播报接口已经把邻居节点整份带回来了。
function RelatedNodeCard({ taskId, node, assets }: { taskId: string; node: TaskNode; assets: FindingAsset[] }) {
  const kind = viewKind(node);
  const meta = KIND_META[kind] ?? KIND_META.fact;
  const ts = Date.parse(node.ts);
  const summary = summaryOf(node);
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-1.5">
        <KindChip kind={kind} />
        <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs">#{node.id}</code>
        <NodeStateBadge node={node} />
        {node.priority > 0 && (kind === "goal" || kind === "intent") && (
          <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground text-xs">P{node.priority}</span>
        )}
      </div>
      <div className="flex flex-wrap gap-x-3 gap-y-0.5 text-muted-foreground text-xs">
        <span>类型 {meta.label}</span>
        <span>
          来源 <OriginLabel taskId={taskId} origin={node.origin} inherited={node.inherited} />
        </span>
        <span>{Number.isNaN(ts) ? node.ts : new Date(ts).toLocaleString("zh-CN")}</span>
      </div>
      <p className="line-clamp-4 break-words text-xs">{summary || "（无摘要）"}</p>
      <AssetList assets={assets} dense />
      <PayloadPanel node={node} maxClass="max-h-40" />
    </div>
  );
}

// 一条播报涉及的上下游:上游 = 指向本节点的边,下游 = 本节点指出去的边。
function RelatedList({
  taskId,
  title,
  rows,
  refs,
  assets,
}: {
  taskId: string;
  title: string;
  rows: Array<{ rel: string; id: string }>;
  refs: Record<string, TaskNode>;
  assets: Record<string, FindingAsset[]>;
}) {
  if (rows.length === 0) return null;
  return (
    <div className="min-w-0 flex-1">
      <div className="mb-1.5 font-medium text-muted-foreground text-xs">{title}</div>
      <ul className="flex flex-col gap-1.5">
        {rows.map((row) => {
          const node = refs[row.id];
          return (
            <li key={`${row.rel}-${row.id}`} className="flex min-w-0 items-center gap-2 text-xs">
              <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-muted-foreground">
                {REL_LABEL[row.rel] ?? row.rel}
              </span>
              {node ? (
                <HoverCard openDelay={150} closeDelay={100}>
                  <HoverCardTrigger asChild>
                    <button
                      type="button"
                      className="flex min-w-0 cursor-help items-center gap-2 text-left hover:underline"
                    >
                      <KindChip kind={viewKind(node)} />
                      <span className="truncate">{summaryOf(node) || `节点 #${node.id}`}</span>
                    </button>
                  </HoverCardTrigger>
                  <HoverCardContent align="start" className="w-96">
                    <RelatedNodeCard taskId={taskId} node={node} assets={assets[node.id] ?? []} />
                  </HoverCardContent>
                </HoverCard>
              ) : (
                <span className="text-muted-foreground">节点 #{row.id}</span>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function BroadcastRow({
  taskId,
  node,
  edges,
  refs,
  assets,
  now,
  fresh,
}: {
  taskId: string;
  node: TaskNode;
  edges: Edge[];
  refs: Record<string, TaskNode>;
  assets: Record<string, FindingAsset[]>;
  now: number;
  fresh: boolean;
}) {
  const [open, setOpen] = React.useState(false);
  const kind = viewKind(node);
  const meta = KIND_META[kind] ?? KIND_META.fact;
  const Icon = meta.icon;
  const ts = Date.parse(node.ts);
  const summary = summaryOf(node);
  const upstream = edges.filter((e) => e.dst === node.id).map((e) => ({ rel: e.rel, id: e.src }));
  const downstream = edges.filter((e) => e.src === node.id).map((e) => ({ rel: e.rel, id: e.dst }));

  return (
    <div className={cn("relative grid grid-cols-[4.5rem_1.75rem_1fr] gap-x-2", fresh && "bg-primary/5")}>
      {/* 时间列 */}
      <div className="py-3 text-right text-muted-foreground text-xs tabular-nums">
        <div>{Number.isNaN(ts) ? "--:--:--" : clockFmt.format(ts)}</div>
        <div className="text-[11px] opacity-70">{relTime(ts, now)}</div>
      </div>

      {/* 时间轴:竖线 + 类型圆点 */}
      <div className="relative flex justify-center">
        <span className="absolute inset-y-0 w-px bg-border" />
        <span
          className={cn(
            "relative mt-3.5 flex size-6 items-center justify-center rounded-full text-white ring-4 ring-background",
            meta.dot,
          )}
        >
          <Icon className="size-3.5" />
        </span>
      </div>

      {/* 内容列 */}
      <div className="min-w-0 border-b py-3 pr-1 last:border-b-0">
        <div className="flex min-w-0 items-start gap-2">
          <button
            type="button"
            onClick={() => setOpen((v) => !v)}
            aria-expanded={open}
            className="flex min-w-0 flex-1 items-start gap-2 text-left"
          >
            <ChevronRightIcon
              className={cn("mt-0.5 size-3.5 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")}
            />
            <span className="flex min-w-0 flex-wrap items-center gap-1.5">
              <KindChip kind={kind} />
              <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs">#{node.id}</code>
              <NodeStateBadge node={node} />
              {node.priority > 0 && (kind === "goal" || kind === "intent") && (
                <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground text-xs">P{node.priority}</span>
              )}
              {fresh && (
                <span className="rounded bg-primary px-1.5 py-0.5 font-semibold text-[10px] text-primary-foreground">
                  新
                </span>
              )}
            </span>
          </button>
          <OriginLabel taskId={taskId} origin={node.origin} inherited={node.inherited} className="shrink-0 text-xs" />
        </div>
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          className="mt-1 block w-full pl-[22px] text-left"
        >
          <p className={cn("text-sm", !open && "line-clamp-2")}>{summary || `节点 #${node.id}`}</p>
        </button>

        {open && (
          <div className="mt-2 ml-5 flex flex-col gap-3 rounded-md border bg-muted/30 p-3">
            <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground text-xs">
              <span>
                节点 <code className="font-mono">#{node.id}</code>
              </span>
              <span>类型 {meta.label}</span>
              <span>
                来源 <OriginLabel taskId={taskId} origin={node.origin} inherited={node.inherited} />
              </span>
              <span>{Number.isNaN(ts) ? node.ts : new Date(ts).toLocaleString("zh-CN")}</span>
              {node.type === "intent" && !node.inherited && (
                <Link
                  href={`/function/tasks/detail?id=${encodeURIComponent(taskId)}&tab=sessions&session=${encodeURIComponent(`intent:${node.id}`)}`}
                  className="text-primary underline underline-offset-2"
                >
                  打开会话 (#{node.id})
                </Link>
              )}
              <Link
                href={`/function/tasks/detail?id=${encodeURIComponent(taskId)}&tab=graph&node=${encodeURIComponent(node.id)}`}
                className="inline-flex items-center gap-1 text-primary underline underline-offset-2"
              >
                <GitBranchIcon className="size-3" />
                在探索链路定位
              </Link>
              {node.type === "finding" && node.finding_id && (
                <Link
                  href={`/function/findings/detail?id=${encodeURIComponent(node.finding_id)}`}
                  className="text-primary underline underline-offset-2"
                >
                  查看漏洞 #{node.finding_id}
                </Link>
              )}
            </div>
            {node.blocked_reason && (
              <div className="rounded-md border border-amber-500/30 bg-amber-500/5 px-3 py-2 text-xs">
                <span className="font-medium text-amber-600 dark:text-amber-400">阻塞原因</span>
                <span className="ml-2 break-words text-muted-foreground">{node.blocked_reason}</span>
              </div>
            )}
            {node.state === "deleted" && node.delete_reason && (
              <div className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2 text-xs">
                <span className="font-medium text-destructive">删除原因</span>
                <span className="ml-2 break-words text-muted-foreground">{node.delete_reason}</span>
              </div>
            )}
            <AssetList assets={assets[node.id] ?? []} />
            {(upstream.length > 0 || downstream.length > 0) && (
              <div className="flex flex-col gap-3 sm:flex-row">
                <RelatedList taskId={taskId} title="上游 · 由此而来" rows={upstream} refs={refs} assets={assets} />
                <RelatedList taskId={taskId} title="下游 · 由此产生" rows={downstream} refs={refs} assets={assets} />
              </div>
            )}
            <div>
              <PayloadPanel node={node} maxClass="max-h-64" />
            </div>
            <BroadcastRowGovernance taskId={taskId} node={node} />
          </div>
        )}
      </div>
    </div>
  );
}

function parseNodePinned(node: TaskNode): boolean {
  try {
    const parsed: unknown = JSON.parse(node.payload ?? "");
    return !!(parsed && typeof parsed === "object" && (parsed as Record<string, unknown>).pinned === true);
  } catch {
    return false;
  }
}

function BroadcastRowGovernance({ taskId, node }: { taskId: string; node: TaskNode }) {
  const [pinned, setPinned] = React.useState(() => parseNodePinned(node));
  const [pinBusy, setPinBusy] = React.useState(false);
  const [vetoOpen, setVetoOpen] = React.useState(false);
  const [vetoReason, setVetoReason] = React.useState("");
  const [vetoBusy, setVetoBusy] = React.useState(false);
  const [vetoed, setVetoed] = React.useState(false);
  const [followOpen, setFollowOpen] = React.useState(false);
  const [followText, setFollowText] = React.useState("");
  const [followBusy, setFollowBusy] = React.useState(false);

  if (node.inherited) return null;
  const numericId = Number(node.id);
  if (!Number.isFinite(numericId) || numericId <= 0) return null;
  const canVeto =
    !vetoed &&
    (node.type === "fact" || node.type === "finding" || node.type === "foothold" || node.type === "credential") &&
    node.state !== "origin" &&
    node.state !== "dismissed" &&
    node.state !== "ruled_out";

  const togglePin = async () => {
    setPinBusy(true);
    try {
      const next = !pinned;
      await api.pinTaskNode(taskId, numericId, next);
      setPinned(next);
      toast.success(next ? `节点 #${node.id} 已 Pin 锁定（免折叠）` : `已取消节点 #${node.id} Pin 锁定`);
    } catch (e) {
      toast.error(`操作失败：${(e as Error).message}`);
    } finally {
      setPinBusy(false);
    }
  };

  const submitVeto = async () => {
    setVetoBusy(true);
    try {
      const res = await api.vetoTaskNode(taskId, numericId, vetoReason.trim());
      setVetoed(true);
      setVetoOpen(false);
      setVetoReason("");
      toast.success(
        res.reopened_goals?.length
          ? `已证伪节点 #${node.id}（重开目标 ${res.reopened_goals.length} 个）`
          : `已证伪节点 #${node.id}`,
      );
    } catch (e) {
      toast.error(`证伪失败：${(e as Error).message}`);
    } finally {
      setVetoBusy(false);
    }
  };

  const submitFollowUp = async () => {
    const text = followText.trim();
    if (!text) return;
    setFollowBusy(true);
    try {
      const res = await api.taskFollowUpIntent(taskId, numericId, text);
      setFollowText("");
      setFollowOpen(false);
      toast.success(`已下发追击意图 #${res.intent_id}`);
    } catch (e) {
      toast.error(`下发失败：${(e as Error).message}`);
    } finally {
      setFollowBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-2 border-t pt-2.5">
      <div className="flex flex-wrap items-center gap-1.5">
        <Button
          size="sm"
          variant="outline"
          className="h-7 px-2 text-xs"
          disabled={pinBusy}
          onClick={() => void togglePin()}
        >
          {pinned ? <PinOffIcon className="size-3" /> : <PinIcon className="size-3" />}
          {pinned ? "取消 Pin" : "Pin 锁定"}
        </Button>
        <Button size="sm" variant="outline" className="h-7 px-2 text-xs" onClick={() => setFollowOpen((v) => !v)}>
          <SendIcon className="size-3" />
          下发追击意图
        </Button>
        {canVeto && (
          <Button
            size="sm"
            variant="outline"
            className="h-7 border-destructive/40 px-2 text-destructive text-xs hover:bg-destructive/10"
            onClick={() => setVetoOpen((v) => !v)}
          >
            <BanIcon className="size-3" />
            Veto 证伪
          </Button>
        )}
      </div>
      {followOpen && (
        <div className="flex flex-wrap items-center gap-1.5">
          <Input
            value={followText}
            onChange={(e) => setFollowText(e.target.value)}
            placeholder={`基于节点 #${node.id} 下发追击意图摘要…`}
            className="h-7 min-w-52 flex-1 text-xs"
            disabled={followBusy}
            onKeyDown={(e) => {
              if (e.key === "Enter") void submitFollowUp();
            }}
          />
          <Button
            size="sm"
            className="h-7 px-2.5 text-xs"
            disabled={followBusy || !followText.trim()}
            onClick={() => void submitFollowUp()}
          >
            {followBusy ? "提交中…" : "提交"}
          </Button>
        </div>
      )}
      {vetoOpen && (
        <div className="flex flex-wrap items-center gap-1.5">
          <Input
            value={vetoReason}
            onChange={(e) => setVetoReason(e.target.value)}
            placeholder="证伪原因（可选，将联动 TMS 通知受影响分支）"
            className="h-7 min-w-52 flex-1 text-xs"
            disabled={vetoBusy}
            onKeyDown={(e) => {
              if (e.key === "Enter") void submitVeto();
            }}
          />
          <Button
            size="sm"
            variant="destructive"
            className="h-7 px-2.5 text-xs"
            disabled={vetoBusy}
            onClick={() => void submitVeto()}
          >
            {vetoBusy ? "处理中…" : "确认证伪"}
          </Button>
        </div>
      )}
    </div>
  );
}

const BROADCAST_PRESETS: Array<{
  id: string;
  label: string;
  kinds: ExploreKind[];
  state: string;
}> = [
  { id: "all", label: "全部", kinds: [], state: "" },
  { id: "loot", label: "战果突破", kinds: ["finding", "foothold", "credential"], state: "" },
  { id: "blocked", label: "异常/阻塞", kinds: ["intent", "fact"], state: "blocked" },
  { id: "hints", label: "人工与系统提示", kinds: ["hint"], state: "" },
];

export function BroadcastTab({ taskId }: { taskId: string }) {
  const [kinds, setKinds] = React.useState<ExploreKind[]>([]);
  const [stateFilter, setStateFilter] = React.useState("");
  const [queryInput, setQueryInput] = React.useState("");
  const [query, setQuery] = React.useState("");
  const [order, setOrder] = React.useState<"asc" | "desc">("desc");
  const [page, setPage] = React.useState(1);
  const [size, setSize] = React.useState(20);
  const [live, setLive] = React.useState(true);

  const [items, setItems] = React.useState<TaskNode[]>([]);
  const [edges, setEdges] = React.useState<Edge[]>([]);
  const [refs, setRefs] = React.useState<Record<string, TaskNode>>({});
  const [assets, setAssets] = React.useState<Record<string, FindingAsset[]>>({});
  const [total, setTotal] = React.useState(0);
  const [loaded, setLoaded] = React.useState(false);
  const [freshIDs, setFreshIDs] = React.useState<Set<string>>(new Set());
  const [pending, setPending] = React.useState(0);
  const [now, setNow] = React.useState(0);

  const seenRef = React.useRef<Set<string>>(new Set());
  const baselineRef = React.useRef<number | null>(null);
  const streamRef = React.useRef("");
  // 只有「最新在前的第 1 页」才是真正的直播位；其余位置轮询只更新未读计数，
  // 不动列表，免得翻页/展开时内容在脚下变。
  const atLive = page === 1 && order === "desc";

  // 时钟：每 30 秒重算一次相对时间。不可见时由 usePolling 暂停——后台标签页
  // 没必要为"多久以前"这几个字每秒重渲染。
  usePolling(() => setNow(Date.now()), 30000);

  // 输入防抖:打字停 300ms 才真正查询,并回到第一页。
  React.useEffect(() => {
    const t = setTimeout(() => {
      setQuery(queryInput);
      setPage(1);
    }, 300);
    return () => clearTimeout(t);
  }, [queryInput]);

  // 「本次查询是否已渲染过内容」必须**跨轮询持久**（hook 回调每次渲染重建），所以放 ref；
  // 换查询时由下面这个 effect 清掉——与旧的 effect 重建同义，声明在 usePolling 之前
  // 保证它在轮询跑第一发之前执行。
  const renderedRef = React.useRef(false);
  // biome-ignore lint/correctness/useExhaustiveDependencies: 这组依赖定义「播报流身份」，换流时清掉已渲染标记；effect 体内只写 ref、不读取它们。
  React.useEffect(() => {
    renderedRef.current = false;
  }, [taskId, page, size, kinds, stateFilter, query, order, live, atLive]);

  usePolling(
    (alive) => {
      // 换任务/筛选/排序 = 换了一条播报流:清掉「新」标记和未读基线。翻页不算换流,
      // 否则回到最新时就没有未读计数可算了。
      const stream = `${taskId}|${kinds.join(",")}|${stateFilter}|${query}|${order}`;
      if (streamRef.current !== stream) {
        streamRef.current = stream;
        seenRef.current = new Set();
        baselineRef.current = null;
        setPending(0);
      }
      return api
        .explorationNodes(taskId, {
          page,
          size,
          kinds,
          states: stateFilter ? [stateFilter] : undefined,
          q: query,
          order,
        })
        .then((r) => {
          if (!alive()) return;
          // 直播位每轮都刷新;其它位置只渲染第一次,之后轮询仅更新未读计数。
          if (atLive || !renderedRef.current) {
            renderedRef.current = true;
            setItems(r.items);
            setEdges(r.edges);
            setRefs(r.refs);
            setAssets(r.assets);
          }
          setTotal(r.total);
          if (atLive) {
            const seen = seenRef.current;
            setFreshIDs(seen.size === 0 ? new Set() : new Set(r.items.filter((n) => !seen.has(n.id)).map((n) => n.id)));
            seenRef.current = new Set(r.items.map((n) => n.id));
            baselineRef.current = r.total;
            setPending(0);
          } else {
            const base = baselineRef.current;
            setPending(base === null ? 0 : Math.max(0, r.total - base));
          }
          setLoaded(true);
        })
        .catch(() => {
          // 轮询是尽力而为:保留上一次成功的播报内容,下一轮自动重试。
        });
    },
    live ? POLL_MS : 0, // 非实时模式只拉一次
    [taskId, page, size, kinds, stateFilter, query, order, live, atLive],
  );

  const toggleKind = (kind: ExploreKind) => {
    setKinds((cur) => (cur.includes(kind) ? cur.filter((k) => k !== kind) : [...cur, kind]));
    setPage(1);
  };

  const backToLive = () => {
    setPage(1);
    setOrder("desc");
    setPending(0);
  };

  // 服务端的 refs 只补「不在本页的邻居」,同页节点之间的引用要靠 items 自己兜底,
  // 否则相邻两条播报互相引用时会退化成光秃秃的「节点 #id」。
  const nodeIndex = React.useMemo(() => {
    const idx: Record<string, TaskNode> = { ...refs };
    for (const n of items) idx[n.id] = n;
    return idx;
  }, [refs, items]);

  const pageCount = Math.max(1, Math.ceil(total / size));

  // 换任务或筛选后条数变少时,把越界的页码收回来。
  React.useEffect(() => {
    if (page > pageCount) setPage(pageCount);
  }, [page, pageCount]);

  // 按天分组:播报流按日期断行,长任务翻页时还能认出「这是哪天的事」。
  const groups: Array<{ day: string; rows: TaskNode[] }> = [];
  for (const node of items) {
    const ts = Date.parse(node.ts);
    const day = Number.isNaN(ts) ? "未知日期" : dayFmt.format(ts);
    const last = groups[groups.length - 1];
    if (last && last.day === day) last.rows.push(node);
    else groups.push({ day, rows: [node] });
  }

  return (
    <Card className="overflow-hidden py-0">
      {/* 快捷预设视角 */}
      <div className="flex flex-wrap items-center gap-1.5 border-b bg-muted/20 px-4 py-2">
        <span className="text-muted-foreground text-xs">快捷视角</span>
        {BROADCAST_PRESETS.map((preset) => {
          const active =
            preset.state === stateFilter &&
            preset.kinds.length === kinds.length &&
            preset.kinds.every((k) => kinds.includes(k));
          return (
            <button
              key={preset.id}
              type="button"
              onClick={() => {
                setKinds(preset.kinds);
                setStateFilter(preset.state);
                setPage(1);
              }}
              aria-pressed={active}
              className={cn(
                "rounded-md px-2 py-0.5 font-medium text-xs transition-colors",
                active
                  ? "bg-primary text-primary-foreground"
                  : "bg-background text-muted-foreground hover:bg-accent hover:text-foreground",
              )}
            >
              {preset.label}
            </button>
          );
        })}
      </div>
      {/* 工具条 */}
      <div className="flex flex-wrap items-center gap-2 border-b px-4 py-2.5">
        <div className="relative w-full sm:w-64">
          <SearchIcon className="absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            value={queryInput}
            onChange={(e) => setQueryInput(e.target.value)}
            placeholder="搜索内容 / 来源 / 节点 id"
            className="h-8 pl-8"
            aria-label="搜索播报"
          />
        </div>
        <div className="flex flex-wrap items-center gap-1">
          {FILTER_KINDS.map((kind) => {
            const meta = KIND_META[kind];
            const active = kinds.includes(kind);
            return (
              <button
                key={kind}
                type="button"
                onClick={() => toggleKind(kind)}
                aria-pressed={active}
                className={cn(
                  "rounded-md border px-2 py-0.5 font-medium text-xs transition-colors",
                  active ? meta.chip : "border-transparent text-muted-foreground hover:bg-accent",
                )}
              >
                {meta.label}
              </button>
            );
          })}
          {(kinds.length > 0 || stateFilter) && (
            <Button
              variant="ghost"
              size="sm"
              className="h-7 px-2 text-xs"
              onClick={() => {
                setKinds([]);
                setStateFilter("");
                setPage(1);
              }}
            >
              清除
            </Button>
          )}
        </div>
        <NativeSelect
          aria-label="按节点状态筛选"
          size="sm"
          value={stateFilter}
          onChange={(e) => {
            setStateFilter(e.target.value);
            setPage(1);
          }}
          className="h-8 w-36"
        >
          {STATE_FILTER_OPTIONS.map((o) => (
            <NativeSelectOption key={o.value || "all"} value={o.value}>
              {o.label}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <div className="ml-auto flex items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            className="h-8"
            onClick={() => {
              setOrder((o) => (o === "desc" ? "asc" : "desc"));
              setPage(1);
            }}
            aria-label={order === "desc" ? "当前最新在前，点击改为最早在前" : "当前最早在前，点击改为最新在前"}
          >
            {order === "desc" ? <ArrowDownIcon /> : <ArrowUpIcon />}
            {order === "desc" ? "最新在前" : "最早在前"}
          </Button>
          <Button
            variant={live ? "outline" : "secondary"}
            size="sm"
            className="h-8"
            onClick={() => setLive((v) => !v)}
            aria-label={live ? "暂停自动刷新" : "恢复自动刷新"}
          >
            {live ? <PauseIcon /> : <PlayIcon />}
            {live ? "自动刷新" : "已暂停"}
          </Button>
        </div>
      </div>

      {/* 离开直播位时的未读提示 */}
      {!atLive && pending > 0 && (
        <button
          type="button"
          onClick={backToLive}
          className="flex w-full items-center justify-center gap-1.5 border-b bg-primary/10 py-1.5 font-medium text-primary text-xs hover:bg-primary/15"
        >
          <ArrowUpToLineIcon className="size-3.5" />
          {pending > 99 ? "99+" : pending} 条新播报 · 回到最新
        </button>
      )}

      <CardContent className="px-4 py-0">
        {!loaded ? (
          <div className="flex flex-col gap-3 py-4">
            {[0, 1, 2, 3].map((i) => (
              <Skeleton key={i} className="h-12 w-full" />
            ))}
          </div>
        ) : items.length === 0 ? (
          <p className="py-10 text-center text-muted-foreground text-sm">
            {query || kinds.length > 0 || stateFilter ? "没有符合条件的播报。" : "这个任务还没有产生探索节点。"}
          </p>
        ) : (
          groups.map((group) => (
            <div key={group.day}>
              <div className="py-2 pl-[6.25rem] font-medium text-muted-foreground text-xs">{group.day}</div>
              {group.rows.map((node) => (
                <BroadcastRow
                  key={node.id}
                  taskId={taskId}
                  node={node}
                  edges={edges}
                  refs={nodeIndex}
                  assets={assets}
                  now={now}
                  fresh={freshIDs.has(node.id)}
                />
              ))}
            </div>
          ))
        )}
      </CardContent>

      <CardFooter className="flex flex-wrap items-center gap-2 border-t px-4 py-2.5 text-muted-foreground text-xs">
        <TablePagination
          variant="compact"
          page={page}
          pageSize={size}
          total={total}
          onPageChange={setPage}
          onPageSizeChange={(s) => {
            setSize(s);
            setPage(1);
          }}
          pageSizeOptions={PAGE_SIZES}
        />
      </CardFooter>
    </Card>
  );
}
