"use client";

import * as React from "react";

import {
  CheckIcon,
  ClockIcon,
  CpuIcon,
  PencilIcon,
  PlusIcon,
  ShieldAlertIcon,
  ShieldCheckIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { TablePagination, useClientPagination } from "@/components/table-pagination";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";
import type { AssetInterceptKind, AssetInterceptRule, HoneypotReview, Task } from "@/lib/types";

import { CollapsibleOverviewCard } from "./collapsible-overview-card";

// 任务级资产拦截规则卡片（自带编辑表单与保存逻辑）。

const TASK_RULE_KIND_OPTIONS: { value: AssetInterceptKind; label: string; placeholder: string }[] = [
  { value: "exact_domain", label: "域名(全等)", placeholder: "example.gov.cn" },
  { value: "exact_ip", label: "IP(全等)", placeholder: "203.0.113.10" },
  { value: "exact_url", label: "URL(全等)", placeholder: "https://example.com/login" },
  { value: "fuzzy_domain", label: "域名(模糊)", placeholder: ".gov.cn" },
  { value: "fuzzy_ip", label: "IP(模糊)", placeholder: "203.0.113." },
  { value: "fuzzy_url", label: "URL(模糊)", placeholder: "/admin" },
  { value: "cidr", label: "CIDR 网段", placeholder: "192.168.0.0/16" },
];

const TASK_RULE_KIND_LABEL: Record<AssetInterceptKind, string> = Object.fromEntries(
  TASK_RULE_KIND_OPTIONS.map((o) => [o.value, o.label]),
) as Record<AssetInterceptKind, string>;

// TaskInterceptRulesCard 在任务详情总览里管理「任务级资产拦截 / 允许规则」：
// 列表 + 新增 + 行内编辑 + 删除 + 启用开关。规则仅本任务生效，不进全局表。
export function TaskInterceptRulesCard({ taskId }: { taskId: string }) {
  const [rules, setRules] = React.useState<AssetInterceptRule[]>([]);
  const [busy, setBusy] = React.useState(false);
  const [err, setErr] = React.useState("");
  const [newAction, setNewAction] = React.useState<"block" | "allow">("block");
  const [newKind, setNewKind] = React.useState<AssetInterceptKind>("fuzzy_domain");
  const [newPattern, setNewPattern] = React.useState("");
  const [newNote, setNewNote] = React.useState("");
  const [editId, setEditId] = React.useState<number | null>(null);
  const [editAction, setEditAction] = React.useState<"block" | "allow">("block");
  const [editKind, setEditKind] = React.useState<AssetInterceptKind>("fuzzy_domain");
  const [editPattern, setEditPattern] = React.useState("");
  const [editNote, setEditNote] = React.useState("");
  const [open, setOpen] = React.useState(true);

  const load = React.useCallback(async () => {
    try {
      setRules(await api.taskInterceptRules(taskId));
    } catch {
      // 忽略瞬时错误
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function add() {
    if (!newPattern.trim()) return;
    setBusy(true);
    setErr("");
    try {
      await api.createTaskInterceptRule(taskId, {
        action: newAction,
        kind: newKind,
        pattern: newPattern.trim(),
        note: newNote.trim(),
        enabled: true,
      });
      setNewPattern("");
      setNewNote("");
      await load();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  function startEdit(r: AssetInterceptRule) {
    setEditId(r.id);
    setEditAction(r.action ?? "block");
    setEditKind(r.kind);
    setEditPattern(r.pattern);
    setEditNote(r.note);
    setErr("");
  }

  async function saveEdit(r: AssetInterceptRule) {
    if (!editPattern.trim()) return;
    setBusy(true);
    setErr("");
    try {
      await api.updateTaskInterceptRule(taskId, r.id, {
        action: editAction,
        kind: editKind,
        pattern: editPattern.trim(),
        note: editNote.trim(),
        enabled: r.enabled,
      });
      setEditId(null);
      await load();
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function remove(r: AssetInterceptRule) {
    setRules((prev) => prev.filter((x) => x.id !== r.id));
    try {
      await api.deleteTaskInterceptRule(taskId, r.id);
    } catch {
      await load();
    }
  }

  async function toggle(r: AssetInterceptRule) {
    setRules((prev) => prev.map((x) => (x.id === r.id ? { ...x, enabled: !x.enabled } : x)));
    try {
      await api.toggleTaskInterceptRule(taskId, r.id, !r.enabled);
    } catch {
      await load();
    }
  }

  const placeholder = TASK_RULE_KIND_OPTIONS.find((o) => o.value === newKind)?.placeholder ?? "";
  const rulesPager = useClientPagination(rules, 5, taskId);

  return (
    <CollapsibleOverviewCard
      title="任务级资产拦截 / 允许"
      icon={<ShieldCheckIcon className="size-4 text-sky-500" />}
      meta={<span className="font-normal text-muted-foreground text-xs">（共 {rules.length} 条）</span>}
      description={open ? "仅本任务生效，不进全局；先拦截后允许。" : "已收起，点击右侧「查看规则」展开。"}
      open={open}
      onOpenChange={setOpen}
      openLabel="收起规则"
      closedLabel="查看规则"
    >
      {/* 新增表单 */}
      <div className="flex flex-wrap items-center gap-2">
        <NativeSelect size="sm" value={newAction} onChange={(e) => setNewAction(e.target.value as "block" | "allow")}>
          <NativeSelectOption value="block">拦截</NativeSelectOption>
          <NativeSelectOption value="allow">允许</NativeSelectOption>
        </NativeSelect>
        <NativeSelect size="sm" value={newKind} onChange={(e) => setNewKind(e.target.value as AssetInterceptKind)}>
          {TASK_RULE_KIND_OPTIONS.map((o) => (
            <NativeSelectOption key={o.value} value={o.value}>
              {o.label}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <Input
          className="h-7 min-w-56 flex-1 text-sm"
          placeholder={placeholder}
          value={newPattern}
          onChange={(e) => setNewPattern(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") void add();
          }}
          disabled={busy}
        />
        <Input
          className="h-7 w-36 text-sm"
          placeholder="备注(可选)"
          value={newNote}
          onChange={(e) => setNewNote(e.target.value)}
          disabled={busy}
        />
        <Button size="sm" variant="outline" disabled={busy || !newPattern.trim()} onClick={() => void add()}>
          <PlusIcon className="size-3.5" /> 添加
        </Button>
        {err && <span className="text-red-500 text-xs">{err}</span>}
      </div>
      {/* 规则列表 */}
      {rules.length > 0 ? (
        <div className="flex flex-col gap-1.5">
          {rulesPager.pageItems.map((r) =>
            editId === r.id ? (
              <div key={r.id} className="flex flex-wrap items-center gap-2 rounded-md border px-2.5 py-1.5">
                <NativeSelect
                  size="sm"
                  value={editAction}
                  onChange={(e) => setEditAction(e.target.value as "block" | "allow")}
                >
                  <NativeSelectOption value="block">拦截</NativeSelectOption>
                  <NativeSelectOption value="allow">允许</NativeSelectOption>
                </NativeSelect>
                <NativeSelect
                  size="sm"
                  value={editKind}
                  onChange={(e) => setEditKind(e.target.value as AssetInterceptKind)}
                >
                  {TASK_RULE_KIND_OPTIONS.map((o) => (
                    <NativeSelectOption key={o.value} value={o.value}>
                      {o.label}
                    </NativeSelectOption>
                  ))}
                </NativeSelect>
                <Input
                  className="h-7 min-w-56 flex-1 text-sm"
                  value={editPattern}
                  onChange={(e) => setEditPattern(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") void saveEdit(r);
                    if (e.key === "Escape") setEditId(null);
                  }}
                  disabled={busy}
                  autoFocus
                />
                <Input
                  className="h-7 w-36 text-sm"
                  placeholder="备注(可选)"
                  value={editNote}
                  onChange={(e) => setEditNote(e.target.value)}
                  disabled={busy}
                />
                <Button
                  size="sm"
                  variant="ghost"
                  className="h-6 shrink-0 px-1.5"
                  disabled={busy || !editPattern.trim()}
                  onClick={() => void saveEdit(r)}
                >
                  <CheckIcon className="size-3.5 text-emerald-500" />
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  className="h-6 shrink-0 px-1.5"
                  disabled={busy}
                  onClick={() => setEditId(null)}
                >
                  <XIcon className="size-3.5" />
                </Button>
              </div>
            ) : (
              <div key={r.id} className="flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-sm">
                <span
                  className={`shrink-0 rounded px-1.5 py-0.5 text-xs ${
                    r.action === "allow"
                      ? "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                      : "bg-red-500/15 text-red-600 dark:text-red-400"
                  }`}
                >
                  {r.action === "allow" ? "允许" : "拦截"}
                </span>
                <span className="shrink-0 text-muted-foreground text-xs">{TASK_RULE_KIND_LABEL[r.kind]}</span>
                <code className="min-w-0 flex-1 truncate rounded bg-muted px-1.5 py-0.5 text-xs">{r.pattern}</code>
                {r.note && (
                  <span className="max-w-[120px] shrink-0 truncate text-muted-foreground text-xs">{r.note}</span>
                )}
                <Switch checked={r.enabled} onCheckedChange={() => void toggle(r)} />
                <Button
                  size="sm"
                  variant="ghost"
                  className="h-6 shrink-0 px-1.5"
                  disabled={busy}
                  onClick={() => startEdit(r)}
                >
                  <PencilIcon className="size-3.5" />
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  className="h-6 shrink-0 px-1.5"
                  disabled={busy}
                  onClick={() => void remove(r)}
                >
                  <Trash2Icon className="size-3.5 text-red-500" />
                </Button>
              </div>
            ),
          )}
          <TablePagination {...rulesPager.paginationProps} />
        </div>
      ) : (
        <p className="text-muted-foreground text-sm">
          暂无任务级规则。「拦截」命中即禁止测试；「允许」为白名单——配置后本任务只允许命中允许规则的资产（未配置则不启用白名单）。
        </p>
      )}
    </CollapsibleOverviewCard>
  );
}

// TaskRuntimeCard 展示任务的并发上限与超时预算（创建时确定）。
export function TaskRuntimeCard({ task }: { task?: Task | null }) {
  if (!task) return null;
  const workers = task.worker_count && task.worker_count > 0 ? String(task.worker_count) : "跟随全局";
  const timeout =
    task.timeout_seconds && task.timeout_seconds > 0 ? `${Math.round(task.timeout_seconds / 60)} 分钟` : "不限时";
  const heartbeat =
    task.plan_heartbeat_seconds && task.plan_heartbeat_seconds > 0
      ? `${Math.round(task.plan_heartbeat_seconds / 60)} 分钟`
      : "默认";
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <CpuIcon className="size-4 text-sky-500" /> 运行并发与预算
          <span className="font-normal text-muted-foreground text-xs">（创建时确定）</span>
        </CardTitle>
      </CardHeader>
      <CardContent className="grid gap-2 text-sm sm:grid-cols-3">
        <div className="rounded-md border px-2.5 py-1.5">
          <div className="text-muted-foreground text-xs">并发 Worker 上限</div>
          <div className="font-medium">{workers}</div>
        </div>
        <div className="rounded-md border px-2.5 py-1.5">
          <div className="flex items-center gap-1 text-muted-foreground text-xs">
            <ClockIcon className="size-3" /> 任务超时
          </div>
          <div className="font-medium">{timeout}</div>
        </div>
        <div className="rounded-md border px-2.5 py-1.5">
          <div className="text-muted-foreground text-xs">规划心跳</div>
          <div className="font-medium">{heartbeat}</div>
        </div>
        <p className="text-muted-foreground text-xs sm:col-span-3">
          每个意图分配独立 Worker 与会话，互不复用上下文；并发 Worker 上限全局默认可在「系统设置 →
          执行与并发」调整，需要独立并发或超时预算请在新建任务时设置。
        </p>
      </CardContent>
    </Card>
  );
}

// TaskAssetScopeCard 在任务详情总览里展示并切换「资产范围策略」。
// target = 目标所属全资产（同根域、同公司跨根域、本任务发现/锚定资产）自动可测；
// exact = 仅明确登记的主机。切回 exact 只移除策略自动写入的范围行（source=policy）。
export function TaskAssetScopeCard({ taskId, policy }: { taskId: string; policy?: "exact" | "target" }) {
  const current = policy ?? "exact";
  const [value, setValue] = React.useState<"exact" | "target">(current);
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => setValue(current), [current]);

  async function change(next: "exact" | "target") {
    if (next === value) return;
    if (
      next === "exact" &&
      !window.confirm("切回“仅精确目标主机”会移除策略自动扩出的同根/同公司范围行（手工/agent 登记的范围保留）。确定？")
    ) {
      return;
    }
    const prev = value;
    setValue(next);
    setBusy(true);
    try {
      await api.updateTask(taskId, { asset_scope_policy: next });
      toast.success(next === "target" ? "已切换为目标所属全部资产" : "已切换为仅精确目标主机");
    } catch (e) {
      setValue(prev);
      toast.error(`切换失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <ShieldCheckIcon className="size-4 text-emerald-500" /> 测试范围（资产策略）
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <NativeSelect
          size="sm"
          className="max-w-80"
          value={value}
          disabled={busy}
          onChange={(e) => void change(e.target.value as "exact" | "target")}
        >
          <NativeSelectOption value="target">目标所属全部资产（同根/同公司跨根/任务发现）</NativeSelectOption>
          <NativeSelectOption value="exact">仅精确目标主机</NativeSelectOption>
        </NativeSelect>
        <p className="text-muted-foreground text-xs">
          target：通过目标获取且属于目标的资产都可自动测试——同根域子域、同公司跨根域资产、本任务发现/锚定的资产；不会扩到未归因的第三方根域。
          切换立即生效，RoE 停机/时间窗/拦截规则/裁判仍照常生效。
        </p>
      </CardContent>
    </Card>
  );
}

// TaskLootExecCard controls the task-level post-exploitation opt-in. Enabling it
// only adds the tools to this task's agent surface; RoE/approval/evidence gates
// still apply. The global agent_loot_exec remains a separate master/default.
export function TaskLootExecCard({ taskId, enabled }: { taskId: string; enabled?: boolean }) {
  const [value, setValue] = React.useState(Boolean(enabled));
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => setValue(Boolean(enabled)), [enabled]);

  async function change(next: boolean) {
    if (next === value) return;
    if (
      next &&
      !window.confirm(
        "允许本任务执行后渗透动作（loot_exec / foothold_exec / tunnel_open / 文件传输 / 提权枚举）？\n\n" +
          "这些工具会把已登记的凭据/据点变成对目标的真实动作。开启后仍受 RoE、时间窗、停机、拦截规则、审批和证据底线约束。",
      )
    ) {
      return;
    }
    const prev = value;
    setValue(next);
    setBusy(true);
    try {
      await api.updateTask(taskId, { loot_exec_enabled: next });
      toast.success(next ? "已允许本任务后渗透执行" : "已关闭本任务后渗透执行");
    } catch (e) {
      setValue(prev);
      toast.error(`切换失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <ShieldAlertIcon className="size-4 text-amber-500" /> 后渗透执行
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <label htmlFor="task-loot-exec" className="flex items-center gap-2 text-sm">
          <Switch id="task-loot-exec" checked={value} disabled={busy} onCheckedChange={(v) => void change(v)} />
          允许本任务使用后渗透执行工具
        </label>
        <p className="text-muted-foreground text-xs">
          仅对本任务生效；默认关闭。开启后可用 loot_exec、foothold_exec、tunnel_open、loot_upload/download、
          enum_privilege，但仍走 RoE、时间窗、停机、拦截/审批与证据底线。全局 agent_loot_exec 仍可作为总开关。
        </p>
      </CardContent>
    </Card>
  );
}

// TaskCredentialBudgetCard overrides the global credential-attempt budget for this
// task. -1/empty = inherit; 0 = unlimited (still recorded); >0 = attempts per 30 min.
export function TaskCredentialBudgetCard({ taskId, budget }: { taskId: string; budget?: number }) {
  const current = budget ?? -1;
  const [value, setValue] = React.useState(current >= 0 ? String(current) : "");
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => setValue(current >= 0 ? String(current) : ""), [current]);

  async function save() {
    const n = value.trim() === "" ? -1 : Number(value);
    if (!Number.isInteger(n) || n < -1) {
      toast.error("凭据尝试预算必须是不小于 -1 的整数（留空=继承全局，0=不限）");
      return;
    }
    setBusy(true);
    try {
      await api.updateTask(taskId, { credential_attempt_budget: n });
      toast.success(
        n < 0
          ? "已改为继承全局凭据预算"
          : n === 0
            ? "本任务凭据尝试已不限次数（仍记账）"
            : `本任务凭据预算：${n} 次/30 分钟`,
      );
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <ClockIcon className="size-4 text-sky-500" /> 凭据尝试预算
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Input
            id="task-credential-budget"
            inputMode="numeric"
            autoComplete="off"
            className="h-8 w-48"
            placeholder="留空=继承全局；0=不限"
            value={value}
            disabled={busy}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void save();
            }}
          />
          <Button size="sm" onClick={() => void save()} disabled={busy}>
            保存
          </Button>
        </div>
        <p className="text-muted-foreground text-xs">
          仅对本任务生效，按目标 + 账号在 30 分钟窗口内累计；留空继承系统设置（默认 3 次）。0 = 不限但仍记账。
          超预算后的 ask/deny 仍由全局凭据策略决定，不会绕过 RoE、审批或证据底线。
        </p>
      </CardContent>
    </Card>
  );
}

// TaskWorkerCountCard 覆盖本任务并发 worker 上限（0 = 跟随全局 workers）。
// 派发循环每轮现读上限：调高会立即唤醒空闲槽位补齐；调低只停止新派发，
// 已在跑的意图会自然跑完，避免中断正在进行的探索。
export function TaskWorkerCountCard({ taskId, count }: { taskId: string; count?: number }) {
  const current = count ?? 0;
  const [value, setValue] = React.useState(String(current));
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => setValue(String(current)), [current]);

  async function save() {
    const n = value.trim() === "" ? 0 : Number(value);
    if (!Number.isInteger(n) || n < 0 || n > 50) {
      toast.error("并发 worker 数必须是 0–50 的整数（0 = 跟随全局）");
      return;
    }
    setBusy(true);
    try {
      await api.updateTask(taskId, { worker_count: n });
      toast.success(n === 0 ? "已恢复跟随全局并发" : `本任务并发上限：${n}`);
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <CpuIcon className="size-4 text-sky-500" /> 任务并发上限
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Input
            id="task-worker-count"
            inputMode="numeric"
            autoComplete="off"
            className="h-8 w-48"
            placeholder="0 = 跟随全局并发"
            value={value}
            disabled={busy}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void save();
            }}
          />
          <Button size="sm" onClick={() => void save()} disabled={busy}>
            保存
          </Button>
        </div>
        <p className="text-muted-foreground text-xs">
          仅对本任务生效，0 = 跟随全局设置（上限 50）。调高后空闲槽位立即补齐；调低后不再派发新意图，已在运行的 worker
          会自然跑完，不中断当前探索。
        </p>
      </CardContent>
    </Card>
  );
}

// TaskHoneypotCard 展示任务级疑似诱饵/消耗型蜜罐复核台账：被动流量指纹扫描
// （只读已记录流量，不主动探测）与人工复核状态流转，仅提示，不自动停止任务。
export function TaskHoneypotCard({ taskId }: { taskId: string }) {
  const [rows, setRows] = React.useState<HoneypotReview[]>([]);
  const [busy, setBusy] = React.useState(false);
  const [notes, setNotes] = React.useState<Record<number, string>>({});
  const load = React.useCallback(async () => {
    try {
      setRows(await api.honeypotReviews(taskId));
    } catch {
      // 瞬时错误不打断页面
    }
  }, [taskId]);
  React.useEffect(() => {
    void load();
  }, [load]);
  async function scan() {
    setBusy(true);
    try {
      const res = await api.scanHoneypotSignals(taskId);
      setRows(res.reviews ?? []);
      toast.success(`被动指纹扫描完成：${res.signals?.length ?? 0} 个待复核信号（仅建议复核）`);
    } catch (e) {
      toast.error(`扫描失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }
  async function review(row: HoneypotReview, status: HoneypotReview["status"]) {
    setBusy(true);
    try {
      await api.reviewHoneypotSignal(taskId, row.id, { status, note: notes[row.id] ?? row.note ?? "" });
      toast.success("已记录复核结论");
      await load();
    } catch (e) {
      toast.error(`复核失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center justify-between gap-2 text-base">
          <span className="flex items-center gap-2">
            <ShieldAlertIcon className="size-4 text-amber-500" /> 疑似诱饵/消耗型蜜罐复核
          </span>
          <Button size="sm" variant="outline" disabled={busy} onClick={() => void scan()}>
            {busy ? "扫描中…" : "扫描被动流量指纹"}
          </Button>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <p className="text-muted-foreground text-xs">
          被动流量指纹（跨主机同模板、Server 头不一致、静态模板复用、蜜罐关键词、空 200
          等）与行为信号只作为疑似诱饵复核建议， 不会自动停止或降级任务探索。可标记为待复核 / 复核中 / 确认诱饵 / 排除。
        </p>
        {rows.length === 0 ? (
          <p className="text-muted-foreground text-sm">暂无待复核信号。</p>
        ) : (
          <div className="flex flex-col gap-2">
            {rows.map((r) => (
              <div key={r.id} className="rounded-md border p-2 text-xs">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-medium">
                    {r.signal_kind} {r.host ? `· ${r.host}` : ""} · {r.status}
                  </span>
                  <span className="text-muted-foreground">{r.updated_at?.slice(0, 19).replace("T", " ")}</span>
                </div>
                <div className="mt-1 flex flex-wrap items-center gap-1">
                  <Input
                    className="h-7 flex-1 text-xs"
                    placeholder="复核备注（可选）"
                    value={notes[r.id] ?? r.note ?? ""}
                    onChange={(e) => setNotes((prev) => ({ ...prev, [r.id]: e.target.value }))}
                  />
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => void review(r, "reviewing")}>
                    复核中
                  </Button>
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => void review(r, "confirmed_decoy")}>
                    确认诱饵
                  </Button>
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => void review(r, "dismissed")}>
                    排除
                  </Button>
                </div>
              </div>
            ))}
          </div>
        )}
      </CardContent>
    </Card>
  );
}
