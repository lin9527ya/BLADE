"use client";

import * as React from "react";

import { Loader2Icon, PlusIcon, RefreshCwIcon, StarIcon, Trash2Icon, ZapIcon } from "lucide-react";
import { toast } from "sonner";

import { cooldownText, formatThinkingSummary } from "@/app/(main)/system/llm/_components/llm-helpers";
import { PoolDialog } from "@/app/(main)/system/llm/_components/pool-dialog";
import { LLMPriceTab } from "@/app/(main)/system/llm/_components/price-tab";
import { ProfileDialog } from "@/app/(main)/system/llm/_components/profile-dialog";
import { LLMQuotaTab } from "@/app/(main)/system/llm/_components/quota-tab";
import { RetryPolicyPanel } from "@/app/(main)/system/llm/_components/retry";
import { EmptyState } from "@/components/empty-state";
import { PanelHeader } from "@/components/page-sections";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import type { LLMPoolMember, LLMPoolStatus, LLMProfile, LLMQuotaView } from "@/lib/types";
import { cn } from "@/lib/utils";

// 思考开关(thinking.type)与思考强度(reasoning_effort)是两个【互相独立】的字段，
// 各自单独设置——有些接口没有 thinking 字段、只靠强度参数就能激活思考，故需解耦。
// 存库空字符串 = 该字段【不发送】；Radix Select 不接受空 value，故 UI 用 "none"
// 哨兵表示不发送，存取时与 "" 互转（NONE / fromStore / toStore）。
// 输出上限用哪个请求字段名（仅 openai 格式有意义）。NONE ↔ "" 走同一套哨兵转换。
// 另外两种格式各自定死了字段名，选项对它们无意义，说明文案里直接讲清楚。

// 一个配置在卡片上显示的「是否正常」。没填 Key 的配置根本发不出请求，比熔断更该先说；
// 其余状态来自轮询的熔断记录（轮询关着时不会产生新记录，此时「正常」= 没有已知故障）。
type Health = { label: string; cls: string; hint?: string };
function healthOf(p: LLMProfile, m?: LLMPoolMember): Health {
  if (!p.api_key_hint) {
    return {
      label: "未配置 Key",
      cls: "border-muted-foreground/40 text-muted-foreground",
      hint: "未填 API Key，无法调用",
    };
  }
  const tripsNote = m && m.trips > 0 ? `累计熔断 ${m.trips} 次` : "";
  const hint = [tripsNote, m?.last_error].filter(Boolean).join(" · ") || undefined;
  if (m?.state === "tripped") {
    return {
      label: m.cooldown_secs > 0 ? `已熔断 · ${cooldownText(m.cooldown_secs)}` : "已熔断",
      cls: "border-destructive/50 text-destructive",
      hint,
    };
  }
  if (m?.state === "half_open" || m?.half_open) {
    return {
      label: "半开探活中",
      cls: "border-amber-500/50 text-amber-600 dark:text-amber-400",
      hint,
    };
  }
  if (m?.state === "degraded") {
    return {
      label: `异常 · 失败 ${m.fails} 次`,
      cls: "border-amber-500/50 text-amber-600 dark:text-amber-400",
      hint,
    };
  }
  return { label: "正常", cls: "border-emerald-500/50 text-emerald-600 dark:text-emerald-400" };
}

function compactTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}K`;
  return String(Math.round(n));
}

// ─────────────────────────────────────────────────────────────────────────────
// 轮询配置抽屉
// ─────────────────────────────────────────────────────────────────────────────

export function LLMPanel() {
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [pool, setPool] = React.useState<LLMPoolStatus | null>(null);
  const [poolOpen, setPoolOpen] = React.useState(false);
  const [quotas, setQuotas] = React.useState<Map<string, LLMQuotaView>>(new Map());
  const [quotaRefreshing, setQuotaRefreshing] = React.useState<string>("");
  // 抽屉的开关和内容分开存：关闭时 editing 保持不变，否则关闭动画期间标题会从
  // 「编辑 X」闪成「新建」。editing = null 表示新建。
  const [editOpen, setEditOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<LLMProfile | null>(null);
  const openEditor = React.useCallback((p: LLMProfile | null) => {
    setEditing(p);
    setEditOpen(true);
  }, []);

  const loadPool = React.useCallback(async () => {
    try {
      setPool(await api.llmPool());
    } catch {
      /* ignore */
    }
  }, []);

  const loadQuotas = React.useCallback(async () => {
    try {
      const r = await api.llmQuota();
      const next = new Map(r.quotas.map((q) => [String(q.profile_id), q]));
      setQuotas(next);
      // 首次进入时静默补拉支持模板但还没有快照的配置，避免卡片只显示「未查询」。
      // 已有快照或已记录错误的不自动重试，避免每次打开页面都打供应商接口。
      const pending = r.quotas.filter((q) => q.supported && !q.snapshot && !q.last_error && !q.checked_at);
      if (pending.length > 0) {
        void Promise.all(
          pending.map(async (q) => {
            try {
              const v = await api.refreshLLMQuota(String(q.profile_id));
              setQuotas((prev) => {
                const updated = new Map(prev);
                updated.set(String(v.profile_id), v);
                return updated;
              });
            } catch {
              /* 自动补拉失败保持「未查询」，用户可手动刷新 */
            }
          }),
        );
      }
    } catch {
      /* 额度只是辅助信息：查询失败不阻塞配置页 */
    }
  }, []);

  const load = React.useCallback(async () => {
    try {
      setProfiles(await api.llmProfiles());
    } catch {
      /* ignore */
    }
    await Promise.all([loadPool(), loadQuotas()]);
  }, [loadPool, loadQuotas]);

  async function refreshQuota(id: string) {
    setQuotaRefreshing(id);
    try {
      const q = await api.refreshLLMQuota(id);
      setQuotas((prev) => {
        const next = new Map(prev);
        next.set(String(q.profile_id), q);
        return next;
      });
      if (q.last_error) toast.error(`额度查询失败：${q.last_error}`);
    } catch (e) {
      toast.error(`额度查询失败：${(e as Error).message}`);
    } finally {
      setQuotaRefreshing("");
    }
  }

  React.useEffect(() => {
    void load();
  }, [load]);

  // 开启轮询或存在熔断/降级/半开节点时自动刷新，保证主页卡片冷却倒计时实时跳动。
  const hasUnhealthy = (pool?.chain ?? []).some((m) => m.state !== "ok" || m.half_open);
  usePolling(() => loadPool(), !poolOpen && (pool?.enabled || hasUnhealthy) ? 10_000 : 0, [
    poolOpen,
    pool?.enabled,
    hasUnhealthy,
    loadPool,
  ]);

  const activeChainCount = React.useMemo(
    () => (pool?.enabled ? (pool.chain ?? []).filter((m) => m.active || !m.excluded).length : 1),
    [pool],
  );

  // 卡片上的健康徽章按 profile id 取轮询状态。
  const health = React.useMemo(() => {
    const m = new Map<string, LLMPoolMember>();
    for (const c of pool?.chain ?? []) m.set(c.profile_id, c);
    return m;
  }, [pool]);

  async function activate(id: string, name: string) {
    try {
      await api.activateLLMProfile(id);
      toast.success(`已激活：${name}`);
      await load();
    } catch (e) {
      toast.error(`激活失败：${(e as Error).message}`);
    }
  }

  async function remove(p: LLMProfile) {
    if (p.is_default) {
      toast.error("无法删除当前激活的配置");
      return;
    }
    try {
      await api.deleteLLMProfile(p.id);
      toast.success(`已删除：${p.name}`);
      await load();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    }
  }

  const poolOn = pool?.enabled ?? false;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <PanelHeader
        title="LLM 配置"
        description="全 Agent 共享的格式 / 模型 / 限速配置。点击卡片编辑，星标为当前激活配置。"
        actions={
          <>
            <Button size="sm" variant="outline" onClick={() => setPoolOpen(true)}>
              <ZapIcon /> 轮询配置
              {poolOn && (
                <Badge variant="outline" className="ml-1 border-emerald-500/50 text-emerald-600 dark:text-emerald-400">
                  已开启
                </Badge>
              )}
            </Button>
            <Button size="sm" variant="outline" onClick={() => openEditor(null)}>
              <PlusIcon /> 新建
            </Button>
          </>
        }
      />

      <Tabs defaultValue="profiles" className="flex-1">
        <TabsList>
          <TabsTrigger value="profiles">模型配置</TabsTrigger>
          <TabsTrigger value="retry">重试与退避</TabsTrigger>
          <TabsTrigger value="prices">模型价格</TabsTrigger>
          <TabsTrigger value="quota">额度</TabsTrigger>
        </TabsList>

        <TabsContent value="prices" className="mt-4">
          <LLMPriceTab />
        </TabsContent>

        <TabsContent value="quota" className="mt-4">
          <LLMQuotaTab
            profiles={profiles}
            quotas={quotas}
            refreshing={quotaRefreshing}
            onRefresh={(id) => void refreshQuota(id)}
          />
        </TabsContent>

        <TabsContent value="profiles" className="mt-4">
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
            {profiles.map((p) => {
              const h = healthOf(p, health.get(p.id));
              return (
                // biome-ignore lint/a11y/useSemanticElements: 卡片内含自己的操作按钮，用原生 <button> 会造成按钮嵌套（非法 HTML）
                <Card
                  key={p.id}
                  role="button"
                  tabIndex={0}
                  onClick={() => openEditor(p)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      openEditor(p);
                    }
                  }}
                  className={cn(
                    "cursor-pointer gap-0 py-4 outline-none transition-colors hover:border-foreground/30",
                    p.is_default && "border-amber-400/50 bg-amber-400/5",
                  )}
                >
                  <CardContent className="grid gap-2 px-4">
                    <div className="flex items-start gap-2">
                      <StarIcon
                        className={cn(
                          "mt-0.5 size-4 shrink-0",
                          p.is_default ? "fill-amber-400 text-amber-400" : "text-muted-foreground",
                        )}
                      />
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="truncate font-medium text-sm">{p.name}</span>
                          <Badge variant="outline" className="uppercase">
                            {p.format}
                          </Badge>
                          <Badge variant="outline" className={cn("ml-auto", h.cls)} title={h.hint}>
                            {h.label}
                          </Badge>
                        </div>
                        <code className="mt-1 block truncate font-mono text-muted-foreground text-xs">{p.model}</code>
                      </div>
                    </div>

                    <div className="flex flex-wrap gap-x-3 gap-y-0.5 pl-6 text-muted-foreground text-xs">
                      {p.api_key_hint && <span>{p.api_key_hint}</span>}
                      <span>
                        {p.rate_per_second}/s · {p.rate_per_minute}/min
                      </span>
                      {p.proxy && <span className="truncate">代理 {p.proxy}</span>}
                      {(() => {
                        const summary = formatThinkingSummary(p);
                        return summary ? <span>{summary}</span> : null;
                      })()}
                      {p.streaming === false && <span>非流式</span>}
                      {(p.max_tokens ?? 0) > 0 && <span>上限 {p.max_tokens}</span>}
                      {/* 轮询相关的两个字段只在轮询开着时才有意义，关着时不占版面 */}
                      {poolOn &&
                        !p.is_default &&
                        (p.pool_exclude ? <span>不参与轮询</span> : <span>优先级 {p.priority ?? 0}</span>)}
                      {(() => {
                        const member = health.get(p.id);
                        return (member?.sticky_sessions ?? 0) > 0 ? (
                          <span>Sticky {member?.sticky_sessions}</span>
                        ) : null;
                      })()}
                    </div>

                    {(() => {
                      const q = quotas.get(String(p.id));
                      if (!q && !p.api_key_hint) return null;
                      const snap = q?.snapshot;
                      const bal = snap?.balance;
                      const firstWindow = snap?.windows?.[0];
                      const balanceText =
                        bal && typeof bal.remaining === "number"
                          ? `余额 ${bal.unit === "CNY" ? "¥" : bal.unit === "USD" ? "$" : ""}${bal.remaining.toFixed(2)}${bal.unit && bal.unit !== "CNY" && bal.unit !== "USD" ? ` ${bal.unit}` : ""}`
                          : "";
                      const windowText = firstWindow
                        ? `${firstWindow.label} 剩余 ${Math.max(0, Math.min(100, 100 - firstWindow.utilization)).toFixed(1)}%`
                        : "";
                      const local =
                        q && (q.local_5h_tokens > 0 || q.local_7d_tokens > 0)
                          ? `本机 5h ${compactTokens(q.local_5h_tokens)} · 7d ${compactTokens(q.local_7d_tokens)}`
                          : "";
                      if (!q) return null;
                      if (!balanceText && !windowText && !local && !q.last_error && !q.supported) return null;
                      return (
                        <div className="mt-1 flex flex-wrap items-center gap-2 text-xs">
                          {balanceText && <Badge variant="secondary">{balanceText}</Badge>}
                          {windowText && <Badge variant="outline">{windowText}</Badge>}
                          {local && <span className="text-muted-foreground">{local}</span>}
                          {q.last_error && (
                            <span className="text-destructive truncate" title={q.last_error}>
                              额度查询失败
                            </span>
                          )}
                          {q.supported && !balanceText && !windowText && !q.last_error && (
                            <span className="text-muted-foreground">额度未查询</span>
                          )}
                          {q.supported && (
                            <Button
                              size="sm"
                              variant="ghost"
                              className="h-6 px-1.5"
                              disabled={quotaRefreshing === String(p.id)}
                              onClick={(e) => {
                                e.stopPropagation();
                                void refreshQuota(String(p.id));
                              }}
                              title="刷新供应商余额（只读展示，不影响路由）"
                            >
                              {quotaRefreshing === String(p.id) ? (
                                <Loader2Icon className="size-3.5 animate-spin" />
                              ) : (
                                <RefreshCwIcon className="size-3.5" />
                              )}
                            </Button>
                          )}
                        </div>
                      );
                    })()}

                    <div className="mt-1 flex gap-2">
                      <Button
                        size="sm"
                        variant="outline"
                        className="flex-1"
                        disabled={p.is_default}
                        onClick={(e) => {
                          e.stopPropagation();
                          void activate(p.id, p.name);
                        }}
                      >
                        {p.is_default ? "已激活" : "设为激活"}
                      </Button>
                      <Button
                        size="icon"
                        variant="outline"
                        aria-label="删除配置"
                        onClick={(e) => {
                          e.stopPropagation();
                          void remove(p);
                        }}
                      >
                        <Trash2Icon className="text-destructive" />
                      </Button>
                    </div>
                  </CardContent>
                </Card>
              );
            })}
            {profiles.length === 0 && (
              <EmptyState
                className="col-span-full"
                icon={<ZapIcon />}
                title="还没有模型配置"
                description="新建一个模型配置后，各 Agent 才能调用模型。"
                action={
                  <Button size="sm" onClick={() => openEditor(null)}>
                    <PlusIcon /> 新建配置
                  </Button>
                }
              />
            )}
          </div>
        </TabsContent>

        <TabsContent value="retry" className="mt-4">
          <RetryPolicyPanel activeChainCount={activeChainCount} />
        </TabsContent>
      </Tabs>

      <ProfileDialog profile={editing} open={editOpen} onOpenChange={setEditOpen} onSaved={() => void load()} />
      <PoolDialog open={poolOpen} onOpenChange={setPoolOpen} pool={pool} onReload={loadPool} onMembersChanged={load} />
    </div>
  );
}
