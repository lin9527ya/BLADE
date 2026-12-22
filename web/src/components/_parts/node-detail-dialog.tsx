"use client";

import * as React from "react";

import Link from "next/link";

import { toast } from "sonner";

import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";
import { workerOriginHref } from "@/lib/broadcast-format";
import { LOOT_KIND_LABELS } from "@/lib/exploration-layout";
import type { TaskNode } from "@/lib/types";
import { cn } from "@/lib/utils";

import { digestMemberIds, nodeSummary, typeMeta, viewKind } from "./graph-helpers";

// 节点详情弹窗：字段行、payload 的可展开/美化视图与「显示密钥」开关。

export function DetailRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-start gap-3 py-1.5 text-sm">
      <span className="w-20 shrink-0 text-muted-foreground">{label}</span>
      <span className="min-w-0 flex-1 break-words text-foreground">{children}</span>
    </div>
  );
}

// ── 美化数据：把节点 payload 的 JSON 渲染成人类可读的字段视图 ────────────────
// 原始 JSON 里 payload 还是被二次转义的字符串，长证据/摘要混在引号转义里很难读；
// 这里按字段语义直接给出内容：严重度/置信度用徽标、id 数组用 chips、长文本用段落、
// PoC/证据用等宽块、嵌套对象（evidence / closure / member_ids）递归展开。
const payloadFieldLabels: Record<string, string> = {
  evidence_meta: "证据元信息",
  claim_key: "稳定声明键",
  observed_at: "实际观察时间",
  valid_until: "有效截止",
  method: "观察方法",
  scope: "适用资产",
  source_refs: "证据来源引用",
  requires: "显式数据前提",
  node_id: "引用节点",
  key: "声明键",
  max_age_seconds: "时效秒数",
  verification: "需实测验证",
  validation_status: "验证状态",
  target: "验证目标",
  summary: "摘要",
  detail: "详情",
  evidence: "证据",
  poc: "PoC",
  text: "目标文本",
  goal: "目标",
  description: "描述",
  name: "名称",
  vulnclass: "漏洞类别",
  severity: "严重度",
  confidence: "置信度",
  risk_area: "风险类",
  intent_id: "意图",
  asset_ids: "关联资产",
  by: "记录者",
  reason: "原因",
  note: "备注",
  pinned: "已锁定（免折叠）",
  vetoed: "已人工证伪",
  veto_reason: "证伪原因",
  vetoed_by: "证伪来源",
  closure: "闭合信息",
  outcome: "闭合结论",
  counterevidence: "反证",
  proof_gap: "待补证缺口",
  member_ids: "折叠成员",
  member_count: "成员数",
  facts: "事实",
  intents: "意图",
  source_intent: "来源意图",
  kind: "种类",
  value: "值",
  url: "URL",
  host: "主机",
  // 战果与凭据（P27/P36）
  access: "通路",
  privilege: "权限",
  username: "账号",
  secret: "凭据本体",
  targets: "可登目标",
  verified: "已验证",
  service: "服务",
  port: "端口",
  locator: "位置",
  cleanup: "清理方式",
  removed_evidence: "清理证据",
};

// 字段展示顺序：语义在前（摘要/目标/结论/证据…），其余按原 JSON 顺序落尾。
const payloadFieldOrder = [
  "summary",
  "text",
  "goal",
  "name",
  "vulnclass",
  "severity",
  "confidence",
  "risk_area",
  "detail",
  "evidence",
  "evidence_meta",
  "requires",
  "poc",
  // 战果/凭据/遗留物的结构化字段：先身份与位置，再清理与验证信息。
  "kind",
  "host",
  "locator",
  "url",
  "access",
  "privilege",
  "username",
  "secret",
  "targets",
  "value",
  "cleanup",
  "removed_evidence",
  "verified",
  "service",
  "port",
  "closure",
  "outcome",
  "counterevidence",
  "proof_gap",
  "intent_id",
  "source_intent",
  "asset_ids",
  "member_ids",
  "member_count",
  "by",
  "reason",
  "note",
];

const confidenceLabel: Record<string, string> = {
  high: "高（可复现触发链）",
  medium: "中（强异常，未完整对照）",
  low: "低（据指纹/版本推断）",
};

export function PayloadValue({ k, v }: { k: string; v: unknown }) {
  if (v === null || v === undefined || v === "") {
    return <span className="text-muted-foreground text-xs">—</span>;
  }
  if (k === "kind" && typeof v === "string" && LOOT_KIND_LABELS[v]) {
    return <span className="text-xs">{LOOT_KIND_LABELS[v]}</span>;
  }
  if (k === "verified" && typeof v === "boolean") {
    return <span className="text-xs">{v ? "是（实测登入成功）" : "否"}</span>;
  }
  if (k === "severity" && typeof v === "string") {
    return <StatusBadge domain="severity" value={v} dot className="px-1.5 py-0 text-[10px]" />;
  }
  if (k === "confidence" && typeof v === "string") {
    return <span className="text-xs">{confidenceLabel[v] ?? v}</span>;
  }
  if (k === "risk_area" && typeof v === "string") {
    return <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{v}</code>;
  }
  // 凭据的可登目标（P36）：逐条列 主机:端口（服务），并**分开标已验证/待验证**——
  // 列在一起会让人以为"列出来的都能登"。
  if (k === "targets" && Array.isArray(v)) {
    const rows = v.filter((x): x is Record<string, unknown> => !!x && typeof x === "object");
    if (rows.length === 0) return <span className="text-muted-foreground text-xs">—</span>;
    return (
      <span className="flex flex-col gap-1">
        {rows.map((t, i) => {
          const host = typeof t.host === "string" ? t.host : "";
          const port = typeof t.port === "number" && t.port > 0 ? `:${t.port}` : "";
          const svc = typeof t.service === "string" && t.service ? `（${t.service}）` : "";
          const verified = t.verified === true;
          return (
            <span key={`${host}${port}${i}`} className="flex flex-wrap items-center gap-2 text-xs">
              <code className="break-all rounded bg-muted px-1.5 py-0.5 font-mono text-[10px]">{`${host}${port}${svc}`}</code>
              <span className={verified ? "text-emerald-600 dark:text-emerald-400" : "text-muted-foreground"}>
                {verified ? "历史实测成功" : "待验证"}
                {verified && typeof t.observed_at !== "string" && " · 验证时间未知"}
                {typeof t.valid_until === "string" && ` · 有效截止 ${t.valid_until}`}
              </span>
              {typeof t.evidence === "string" && t.evidence !== "" && (
                <span className="min-w-0 whitespace-pre-wrap break-all text-muted-foreground">{t.evidence}</span>
              )}
            </span>
          );
        })}
      </span>
    );
  }
  if (Array.isArray(v)) {
    if (v.length === 0) return <span className="text-muted-foreground text-xs">—</span>;
    if (v.every((x) => typeof x === "number")) {
      return (
        <span className="flex flex-wrap gap-1">
          {v.map((x) => (
            <code key={String(x)} className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px]">
              #{String(x)}
            </code>
          ))}
        </span>
      );
    }
    return (
      <span className="min-w-0 whitespace-pre-wrap break-words text-xs">
        {v.map((x) => (typeof x === "string" ? x : JSON.stringify(x))).join("、")}
      </span>
    );
  }
  if (typeof v === "object") {
    return (
      <div className="flex min-w-0 max-w-full flex-col gap-1.5 border-l pl-2.5">
        {Object.entries(v as Record<string, unknown>).map(([kk, vv]) => (
          <div key={kk} className="flex items-start gap-2">
            <span className="w-16 shrink-0 pt-0.5 text-[11px] text-muted-foreground">
              {payloadFieldLabels[kk] ?? kk}
            </span>
            <span className="min-w-0 flex-1">
              <PayloadValue k={kk} v={vv} />
            </span>
          </div>
        ))}
      </div>
    );
  }
  const text = String(v);
  if (k === "poc" || k === "evidence" || text.includes("\n") || text.length > 120) {
    return (
      <pre className="max-w-full whitespace-pre-wrap break-all rounded-md border bg-muted/40 p-2 font-mono text-[11px] leading-relaxed">
        {text}
      </pre>
    );
  }
  return <span className="whitespace-pre-wrap break-words text-xs">{text}</span>;
}

// withRevealedSecret 把"这次点开看到的明文"注进待展示的节点（P36）。
//
// 服务端下发的 payload 里**本来就没有** secret（见 server/dto.go 的 redactCredentialSecret），
// 只有点过「显示明文」之后才由受控入口取回、并只对当前这条节点生效——所以换节点自动回到脱敏，
// 不需要额外的清理逻辑。明文入口那一次服务端会写留痕（谁、什么时候看了哪条凭据的明文）。
export function withRevealedSecret(n: TaskNode | null, revealed: string | null): TaskNode | null {
  if (n?.type !== "credential" || revealed === null) return n;
  let data: Record<string, unknown> | null = null;
  try {
    const parsed: unknown = JSON.parse(n.payload ?? "");
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      data = parsed as Record<string, unknown>;
    }
  } catch {
    return n; // 非 JSON payload：原样展示（没有可注入的结构）
  }
  if (!data) return n;
  delete data.secret_redacted;
  return { ...n, payload: JSON.stringify({ ...data, secret: revealed }) };
}

// payloadHasPlaintextSecret reports whether the server already included the
// credential secret (credential_plaintext_fidelity on). Used only to avoid
// showing the "reveal with audit" action when the value is already visible.
function payloadHasPlaintextSecret(n: TaskNode | null): boolean {
  if (n?.type !== "credential") return false;
  try {
    const data: unknown = JSON.parse(n.payload ?? "");
    if (!data || typeof data !== "object" || Array.isArray(data)) return false;
    const row = data as Record<string, unknown>;
    return typeof row.secret === "string" && row.secret !== "" && row.secret_redacted !== true;
  } catch {
    return false;
  }
}

export function PayloadBeautified({ node }: { node: TaskNode }) {
  let data: Record<string, unknown> | null = null;
  try {
    const parsed: unknown = JSON.parse(node.payload ?? "");
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      data = parsed as Record<string, unknown>;
    }
  } catch {
    /* 非 JSON payload：原样展示 */
  }
  if (!data) {
    return (
      <p className="whitespace-pre-wrap break-words text-muted-foreground text-xs">
        {node.payload?.trim() || "（无 payload）"}
      </p>
    );
  }
  // secret_redacted 是服务端的脱敏提示（不是数据）：属性区已有「明文」一行带查看入口，
  // 在这里再渲染一个裸布尔值只会让人以为它是业务字段。
  const keys = Object.keys(data).filter((k) => k !== "secret_redacted");
  const ordered = [
    ...payloadFieldOrder.filter((k) => keys.includes(k)),
    ...keys.filter((k) => !payloadFieldOrder.includes(k)),
  ];
  return (
    <div className="flex w-full min-w-0 max-w-full flex-col gap-2.5">
      {ordered.map((k) => (
        <div key={k} className="flex min-w-0 max-w-full flex-col gap-1">
          <span className="font-medium text-[11px] text-muted-foreground">{payloadFieldLabels[k] ?? k}</span>
          <PayloadValue k={k} v={data[k]} />
        </div>
      ))}
      {data.secret_redacted === true && (
        <p className="text-[11px] text-muted-foreground">凭据本体已脱敏；在节点详情里可点「显示明文」查看。</p>
      )}
    </div>
  );
}

const FOLLOW_UP_KINDS = new Set(["finding", "credential", "foothold", "ad_object", "cloud_object", "detection"]);
const PINNABLE_KINDS = new Set(["fact", "finding", "intent", "hypothesis", "foothold", "credential"]);
const VETOABLE_KINDS = new Set(["fact", "hypothesis"]);

function parsePayloadPinned(n: TaskNode | null): boolean {
  if (!n?.payload) return false;
  try {
    const parsed: unknown = JSON.parse(n.payload);
    return !!(parsed && typeof parsed === "object" && (parsed as Record<string, unknown>).pinned === true);
  } catch {
    return false;
  }
}

// 节点详情。原先是右侧抽屉，改成居中弹窗——全站统一：从右侧滑出的界面只剩移动端侧栏
// 那一个（用户明确要求过），详情面板留着抽屉会显得像另一个应用。
export function NodeDetailDialog({
  node,
  nodesById,
  onSelect,
  onOpenChange,
  taskId,
}: {
  node: TaskNode | null;
  nodesById: Map<string, TaskNode>;
  onSelect: (n: TaskNode) => void;
  onOpenChange: (open: boolean) => void;
  taskId?: string;
}) {
  const [copied, setCopied] = React.useState(false);
  // 明文只对"当前这条、且这次明确点过"的凭据放行：换节点自动回到脱敏（与下面的
  // rawNodeId 同一个套路——用派生状态而不是 effect）。
  const [reveal, setReveal] = React.useState<{ id: string; secret: string } | null>(null);
  const [revealing, setRevealing] = React.useState(false);
  const [followUpDraft, setFollowUpDraft] = React.useState<{ id: string; text: string }>({ id: "", text: "" });
  const [followUpSending, setFollowUpSending] = React.useState(false);
  const [pinOverride, setPinOverride] = React.useState<{ id: string; pinned: boolean } | null>(null);
  const [pinBusy, setPinBusy] = React.useState(false);
  const [vetoDraft, setVetoDraft] = React.useState<{ id: string; text: string }>({ id: "", text: "" });
  const [vetoBusy, setVetoBusy] = React.useState(false);
  const [vetoedId, setVetoedId] = React.useState<string | null>(null);
  const followUpText = node && followUpDraft.id === node.id ? followUpDraft.text : "";
  const vetoText = node && vetoDraft.id === node.id ? vetoDraft.text : "";
  const isPinned = node && pinOverride && pinOverride.id === node.id ? pinOverride.pinned : parsePayloadPinned(node);
  let pinButtonLabel = isPinned ? "取消 Pin 锁定" : "Pin 锁定";
  if (pinBusy) pinButtonLabel = "处理中…";
  const canPin = Boolean(taskId && node && !node.inherited && PINNABLE_KINDS.has(node.type) && Number(node.id) > 0);
  const canVeto = Boolean(
    taskId &&
      node &&
      !node.inherited &&
      VETOABLE_KINDS.has(node.type) &&
      Number(node.id) > 0 &&
      node.state !== "dismissed" &&
      node.state !== "refuted" &&
      vetoedId !== node.id,
  );
  const togglePin = async () => {
    if (!taskId || !node || pinBusy) return;
    const next = !isPinned;
    setPinBusy(true);
    try {
      await api.pinTaskNode(taskId, Number(node.id), next);
      setPinOverride({ id: node.id, pinned: next });
      toast.success(next ? `已锁定节点 #${node.id}（永不被冷区折叠/裁剪）` : `已取消锁定节点 #${node.id}`);
    } catch (e: unknown) {
      toast.error(`切换锁定失败：${String((e as Error)?.message ?? e)}`);
    } finally {
      setPinBusy(false);
    }
  };
  const submitVeto = async () => {
    if (!taskId || !node || vetoBusy) return;
    setVetoBusy(true);
    try {
      const res = await api.vetoTaskNode(taskId, Number(node.id), vetoText.trim());
      setVetoedId(node.id);
      setVetoDraft({ id: node.id, text: "" });
      const parts: string[] = [`已人工证伪（Veto）节点 #${node.id}`];
      if (res.reopened_goals?.length) parts.push(`重开目标 ${res.reopened_goals.length} 个`);
      if (res.parked_intents?.length) parts.push(`挂起下游意图 ${res.parked_intents.length} 条`);
      if (res.steered_intents?.length) parts.push(`实时纠偏在跑 Worker ${res.steered_intents.length} 个`);
      toast.success(parts.join(" · "));
    } catch (e: unknown) {
      toast.error(`人工证伪失败：${String((e as Error)?.message ?? e)}`);
    } finally {
      setVetoBusy(false);
    }
  };
  const canFollowUp = Boolean(
    taskId && node && !node.inherited && FOLLOW_UP_KINDS.has(node.type) && Number(node.id) > 0,
  );
  const sendFollowUp = async () => {
    if (!taskId || !node || !followUpText.trim() || followUpSending) return;
    setFollowUpSending(true);
    try {
      const res = await api.taskFollowUpIntent(taskId, Number(node.id), followUpText.trim());
      setFollowUpDraft({ id: node.id, text: "" });
      toast.success(`已${res.queued ? "排队并" : ""}下发跟进意图 #${res.intent_id}`);
    } catch (e: unknown) {
      toast.error(`生成跟进意图失败：${String((e as Error)?.message ?? e)}`);
    } finally {
      setFollowUpSending(false);
    }
  };
  const revealedSecret = node && reveal && reveal.id === node.id ? reveal.secret : null;
  const plaintextInPayload = payloadHasPlaintextSecret(node);
  const displayNode = React.useMemo(() => withRevealedSecret(node, revealedSecret), [node, revealedSecret]);
  const doReveal = () => {
    if (!node || !taskId) return;
    setRevealing(true);
    api
      .revealCredential(node.id, taskId)
      .then((r) => {
        if (!r.secret) {
          toast.message("这条凭据没有登记本体，没有可显示的明文");
          return;
        }
        setReveal({ id: node.id, secret: r.secret });
        toast.success("已显示明文；本次查看已记入任务时间线");
      })
      .catch((e: unknown) => toast.error(`读取明文失败：${String((e as Error)?.message ?? e)}`))
      .finally(() => setRevealing(false));
  };
  // 数据展示默认「美化」，手动切到「原始」。用「记住哪个节点切到了原始」这个派生
  // 状态实现：换节点自动回到美化，也省掉一个 effect。
  const [rawNodeId, setRawNodeId] = React.useState<string | null>(null);
  const showRaw = !!node && rawNodeId === node.id;
  const meta = node ? (typeMeta[viewKind(node)] ?? typeMeta.intent) : null;
  const Icon = meta?.icon;
  const raw = displayNode ? JSON.stringify(displayNode, null, 2) : "";
  const memberIds = node ? digestMemberIds(node) : [];
  const members = memberIds.map((id) => nodesById.get(id)).filter((m): m is TaskNode => !!m);
  const originHref = taskId && node ? workerOriginHref(taskId, node.origin, node.inherited) : undefined;

  const copy = () => {
    void navigator.clipboard?.writeText(raw).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    });
  };

  return (
    <Dialog open={node !== null} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[88vh] flex-col gap-0 overflow-hidden p-0 sm:max-w-4xl lg:max-w-5xl">
        {node && meta && Icon && (
          <>
            <DialogHeader className="shrink-0 border-b p-4">
              <div className="flex items-center gap-2.5 pr-8">
                <span
                  className={cn("flex size-8 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}
                >
                  <Icon className="size-4 text-white" />
                </span>
                <div className="min-w-0">
                  <DialogTitle className="leading-tight">{meta.label}</DialogTitle>
                  <span className="font-mono text-muted-foreground text-xs">{node.id}</span>
                </div>
                {node.inherited && node.source_task_id && (
                  <Badge variant="outline" className="ml-auto shrink-0">
                    来源任务 #{node.source_task_id} · 只读
                  </Badge>
                )}
              </div>
            </DialogHeader>

            <div className="min-h-0 w-full min-w-0 flex-1 overflow-x-auto overflow-y-auto overscroll-contain">
              <div className="flex w-full min-w-0 max-w-full flex-col gap-4 p-4">
                <section>
                  <h4 className="mb-1 font-medium text-muted-foreground text-xs">属性</h4>
                  <DetailRow label="类型">{meta.label}</DetailRow>
                  <DetailRow label="状态">
                    {node.type === "goal" ||
                    node.type === "intent" ||
                    node.type === "footprint" ||
                    node.type === "finding" ||
                    node.type === "hint" ||
                    node.type === "artifact" ? (
                      <StatusBadge
                        domain={node.type}
                        value={node.type === "finding" ? node.finding_status || node.state : node.state}
                        dot
                        className="px-1.5 py-0 text-[10px]"
                      />
                    ) : (
                      <span className="font-mono text-xs">{node.state}</span>
                    )}
                  </DetailRow>
                  {node.delete_reason && (
                    <DetailRow label="删除原因">
                      <span className="text-destructive text-xs">{node.delete_reason}</span>
                    </DetailRow>
                  )}
                  {node.blocked_reason && (
                    <DetailRow label="阻塞原因">
                      <span className="text-amber-600 text-xs dark:text-amber-400">{node.blocked_reason}</span>
                    </DetailRow>
                  )}
                  {node.semantic_outcome && (
                    <DetailRow label="语义结论">
                      <span className="text-xs">
                        {node.semantic_outcome}
                        {node.semantic_note ? `（${node.semantic_note}）` : ""}
                      </span>
                    </DetailRow>
                  )}
                  {taskId && node.type === "intent" && !node.inherited && (
                    <DetailRow label="会话追踪">
                      <Link
                        href={`/function/tasks/detail?id=${encodeURIComponent(taskId)}&tab=sessions&session=${encodeURIComponent(`intent:${node.id}`)}`}
                        className="text-primary text-xs underline underline-offset-2"
                      >
                        打开独立会话 (#{node.id})
                      </Link>
                    </DetailRow>
                  )}
                  {node.type === "finding" && node.finding_id && (
                    <DetailRow label="漏洞详情">
                      <Link
                        href={`/function/findings/detail?id=${encodeURIComponent(node.finding_id)}`}
                        className="text-primary text-xs underline underline-offset-2"
                      >
                        查看漏洞 #{node.finding_id}
                      </Link>
                    </DetailRow>
                  )}
                  {node.logical_session_id && (
                    <DetailRow label="会话">
                      <span className="font-mono text-xs">
                        {node.logical_session_id} · 代次 {node.execution_generation}
                      </span>
                    </DetailRow>
                  )}
                  {node.evidence_state && node.evidence_state.flags.length > 0 && (
                    <DetailRow label="证据状态">
                      {node.evidence_state.flags
                        .map(
                          (flag) =>
                            ({
                              observation_time_unknown: "观察时间未知",
                              expired: "已过期",
                              contested: "有矛盾",
                              superseded: "已被新证据替代",
                            })[flag],
                        )
                        .join("、")}
                    </DetailRow>
                  )}
                  {node.requires_missing && node.requires_missing.length > 0 && (
                    <DetailRow label="待满足">
                      <span>
                        缺 {node.requires_missing.length} 项显式前提；保持候选方向，不是负面结论。
                        {node.requires_missing.map((r) => r.key || `节点 #${r.node_id || "未知"}`).join("、")}
                      </span>
                    </DetailRow>
                  )}
                  <DetailRow label="优先级">
                    <span className="tabular-nums">{node.priority}</span>
                  </DetailRow>
                  <DetailRow label="来源">
                    {originHref ? (
                      <Link
                        href={originHref}
                        title="跳转到对应 Worker 会话"
                        className="font-mono text-primary text-xs underline underline-offset-2"
                      >
                        {node.origin}
                      </Link>
                    ) : (
                      <span className="font-mono text-xs">{node.origin || "system"}</span>
                    )}
                  </DetailRow>
                  {node.inherited && node.source_task_id && (
                    <DetailRow label="来源任务">
                      <span className="font-mono text-xs">#{node.source_task_id}（继承，只读）</span>
                    </DetailRow>
                  )}
                  <DetailRow label="时间">{new Date(node.ts).toLocaleString("zh-CN")}</DetailRow>
                  {node.type === "credential" && (
                    <>
                      <DetailRow label="指纹">
                        <span className="font-mono text-xs">{node.fingerprint || "（无本体，无指纹）"}</span>
                      </DetailRow>
                      <DetailRow label="明文">
                        {revealedSecret !== null ? (
                          <button
                            type="button"
                            onClick={() => setReveal(null)}
                            className="text-muted-foreground text-xs underline underline-offset-2 hover:text-foreground"
                          >
                            已显示 · 收起
                          </button>
                        ) : plaintextInPayload ? (
                          <span className="text-muted-foreground text-xs">已明文下发（明文保真开启）</span>
                        ) : taskId ? (
                          <button
                            type="button"
                            onClick={doReveal}
                            disabled={revealing}
                            className="text-xs underline underline-offset-2"
                          >
                            {revealing ? "读取中…" : "显示明文（会留痕）"}
                          </button>
                        ) : (
                          <span className="text-muted-foreground text-xs">在任务页的链路图里可查看（会留痕）</span>
                        )}
                      </DetailRow>
                    </>
                  )}
                </section>

                {canFollowUp && (
                  <section className="border-t pt-3">
                    <h4 className="mb-1.5 font-medium text-muted-foreground text-xs">派生人工跟进意图</h4>
                    <div className="flex items-center gap-2">
                      <Input
                        value={followUpText}
                        onChange={(e) => node && setFollowUpDraft({ id: node.id, text: e.target.value })}
                        placeholder="输入希望独立 Worker 深入验证的方向…"
                        className="h-8 text-xs"
                        disabled={followUpSending}
                        onKeyDown={(e) => {
                          if (e.key === "Enter") void sendFollowUp();
                        }}
                      />
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={followUpSending || !followUpText.trim()}
                        onClick={() => void sendFollowUp()}
                      >
                        {followUpSending ? "提交中…" : "下发意图"}
                      </Button>
                    </div>
                  </section>
                )}

                {(canPin || canVeto) && (
                  <section className="border-t pt-3">
                    <div className="mb-2 flex items-center justify-between gap-2">
                      <h4 className="font-medium text-muted-foreground text-xs">人机协同控制（Pin / Veto）</h4>
                      {isPinned && (
                        <Badge variant="secondary" className="px-1.5 py-0 text-[10px]">
                          已锁定 · 免折叠
                        </Badge>
                      )}
                    </div>
                    <div className="flex flex-col gap-2">
                      {canPin && (
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-muted-foreground text-xs">
                            锁定后该节点永不被冷区摘要折叠，并在上下文预算裁剪时优先保留。
                          </span>
                          <Button
                            size="sm"
                            variant={isPinned ? "secondary" : "outline"}
                            disabled={pinBusy}
                            onClick={() => void togglePin()}
                          >
                            {pinButtonLabel}
                          </Button>
                        </div>
                      )}
                      {canVeto && (
                        <div className="flex items-center gap-2">
                          <Input
                            value={vetoText}
                            onChange={(e) => node && setVetoDraft({ id: node.id, text: e.target.value })}
                            placeholder="证伪理由（可选，如：WAF 伪响应/测试环境误报）…"
                            className="h-8 text-xs"
                            disabled={vetoBusy}
                            onKeyDown={(e) => {
                              if (e.key === "Enter") void submitVeto();
                            }}
                          />
                          <Button size="sm" variant="destructive" disabled={vetoBusy} onClick={() => void submitVeto()}>
                            {vetoBusy ? "处理中…" : "Veto 证伪"}
                          </Button>
                        </div>
                      )}
                    </div>
                  </section>
                )}

                {node.type === "digest" && (
                  <>
                    {nodeSummary(node) && (
                      <section className="border-t pt-3">
                        <h4 className="mb-1.5 font-medium text-muted-foreground text-xs">压缩结论</h4>
                        <p className="whitespace-pre-wrap break-words text-foreground text-sm leading-relaxed">
                          {nodeSummary(node)}
                        </p>
                      </section>
                    )}
                    <section className="border-t pt-3">
                      <h4 className="mb-1.5 font-medium text-muted-foreground text-xs">
                        压缩的节点（{memberIds.length}）
                      </h4>
                      <div className="flex flex-col gap-1.5">
                        {members.map((m) => {
                          const mMeta = typeMeta[viewKind(m)] ?? typeMeta.intent;
                          const MIcon = mMeta.icon;
                          return (
                            <button
                              key={m.id}
                              type="button"
                              onClick={() => onSelect(m)}
                              className="flex items-start gap-2 rounded-md border p-2 text-left transition-colors hover:bg-accent"
                            >
                              <span
                                className={cn(
                                  "mt-0.5 flex size-5 shrink-0 items-center justify-center rounded",
                                  mMeta.iconBg,
                                )}
                              >
                                <MIcon className="size-3 text-white" />
                              </span>
                              <span className="min-w-0 flex-1">
                                <span className="line-clamp-2 text-foreground text-xs leading-snug">
                                  {nodeSummary(m) || mMeta.label}
                                </span>
                                <span className="block font-mono text-[10px] text-muted-foreground">
                                  {mMeta.label} · #{m.id}
                                </span>
                              </span>
                            </button>
                          );
                        })}
                        {members.length < memberIds.length && (
                          <span className="text-[10px] text-muted-foreground">
                            另有 {memberIds.length - members.length} 个成员节点未随当前图加载
                          </span>
                        )}
                      </div>
                    </section>
                  </>
                )}

                <section className="border-t pt-3">
                  <div className="mb-2 flex items-center justify-between gap-2">
                    <div className="inline-flex rounded-md bg-muted p-0.5">
                      <button
                        type="button"
                        onClick={() => setRawNodeId(null)}
                        className={cn(
                          "rounded px-2.5 py-1 text-xs transition-colors",
                          !showRaw
                            ? "bg-background text-foreground shadow-sm"
                            : "text-muted-foreground hover:text-foreground",
                        )}
                      >
                        美化数据
                      </button>
                      <button
                        type="button"
                        onClick={() => setRawNodeId(node.id)}
                        className={cn(
                          "rounded px-2.5 py-1 text-xs transition-colors",
                          showRaw
                            ? "bg-background text-foreground shadow-sm"
                            : "text-muted-foreground hover:text-foreground",
                        )}
                      >
                        原始数据
                      </button>
                    </div>
                    {showRaw && (
                      <button
                        type="button"
                        onClick={copy}
                        className="text-muted-foreground text-xs transition-colors hover:text-foreground"
                      >
                        {copied ? "已复制" : "复制"}
                      </button>
                    )}
                  </div>
                  {showRaw ? (
                    <pre className="max-w-full whitespace-pre-wrap break-all rounded-md border bg-muted/50 p-3 font-mono text-foreground text-xs leading-relaxed">
                      {raw}
                    </pre>
                  ) : (
                    <div className="min-w-0 max-w-full pr-1">
                      <PayloadBeautified node={displayNode ?? node} />
                    </div>
                  )}
                </section>
              </div>
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}
