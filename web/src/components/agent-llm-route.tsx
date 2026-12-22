"use client";

import * as React from "react";

import { Loader2Icon, RefreshCwIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import type { AgentLLMRoute, LLMRouteLayer, LLMRouteProfile, LLMRouteRole } from "@/lib/types";
import { cn } from "@/lib/utils";

function ProfileLine({ p }: { p?: LLMRouteProfile }) {
  if (!p) return <span className="text-muted-foreground">—</span>;
  return (
    <span className="font-mono text-xs">
      #{p.id} {p.name} · {p.format}/{p.model}
      {p.effort ? ` · effort=${p.effort}(${p.effort_source})` : ""}
    </span>
  );
}

const LAYER_LABELS: Record<string, string> = {
  compactor_pin: "压缩器独立配置",
  agent_binding: "Agent 绑定",
  task_chain: "任务配置链",
  global_profile: "全局激活配置",
  environment: "环境变量/内置配置",
};

function LayerRow({ layer }: { layer: LLMRouteLayer }) {
  return (
    <div
      className={cn(
        "flex flex-wrap items-center gap-2 rounded-md border px-3 py-2",
        layer.hit && "border-emerald-500/50 bg-emerald-500/5",
      )}
    >
      <Badge variant={layer.hit ? "default" : "outline"}>{layer.hit ? "生效" : "未命中"}</Badge>
      <span className="text-sm font-medium">{LAYER_LABELS[layer.layer] ?? layer.layer}</span>
      <ProfileLine p={layer.profile} />
      {layer.reason && <span className="text-muted-foreground text-xs">{layer.reason}</span>}
    </div>
  );
}

function RoleRow({ role }: { role: LLMRouteRole }) {
  return (
    <div className="grid grid-cols-[8rem_1fr_auto] items-center gap-2 rounded-md border px-3 py-2 text-sm">
      <div>
        <div className="font-medium">{role.name || role.agent_key}</div>
        <div className="text-muted-foreground font-mono text-[10px]">{role.agent_key}</div>
      </div>
      <div className="min-w-0">
        <div className="truncate font-mono text-xs">
          {role.profile_id
            ? `#${role.profile_id} ${role.profile_name ?? ""} · ${role.format ?? ""}/${role.model ?? ""}`
            : role.reason || "—"}
        </div>
        <div className="text-muted-foreground text-xs">
          {role.source}
          {role.effort ? ` · effort=${role.effort}(${role.effort_source})` : ""}
        </div>
      </div>
      <div className="flex items-center gap-2">
        {role.enabled ? null : <Badge variant="outline">已禁用</Badge>}
        <Badge variant={role.available ? "outline" : "destructive"}>
          {role.available ? "可用配置" : role.availability || "不可用"}
        </Badge>
      </div>
    </div>
  );
}

export function AgentLLMRoutePanel({ agentKey }: { agentKey: string }) {
  const [taskId, setTaskId] = React.useState("");
  const [route, setRoute] = React.useState<AgentLLMRoute | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");

  const load = React.useCallback(async () => {
    if (!agentKey) return;
    setLoading(true);
    setError("");
    try {
      setRoute(await api.llmRoute(agentKey, taskId));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [agentKey, taskId]);

  // 首次进入只做静态解析；任务 ID 变化不自动请求，避免输入时每敲一个字符打一次后端。
  React.useEffect(() => {
    if (!agentKey) return;
    setLoading(true);
    setError("");
    api
      .llmRoute(agentKey)
      .then(setRoute)
      .catch((e) => setError((e as Error).message))
      .finally(() => setLoading(false));
  }, [agentKey]);

  return (
    <div className="flex flex-col gap-4 p-4">
      <div className="flex flex-wrap items-end gap-2">
        <div className="grid gap-1">
          <Label htmlFor="llm-route-task" className="text-xs">
            任务 ID（可选；填了才展示任务链与转跳历史）
          </Label>
          <Input
            id="llm-route-task"
            className="h-8 w-48 font-mono text-xs"
            placeholder="例如 42"
            value={taskId}
            onChange={(e) => setTaskId(e.target.value)}
          />
        </div>
        <Button size="sm" variant="outline" onClick={() => void load()} disabled={loading}>
          {loading ? <Loader2Icon className="size-4 animate-spin" /> : <RefreshCwIcon className="size-4" />}
          刷新
        </Button>
        {route && <Badge variant="outline">{route.scope === "task" ? `任务 ${route.task?.id}` : "静态解析"}</Badge>}
      </div>

      {error && <p className="text-destructive text-sm">{error}</p>}
      {!route && !error && <p className="text-muted-foreground text-sm">加载中…</p>}

      {route && (
        <>
          <section className="grid gap-2">
            <h3 className="font-medium text-sm">选路优先级（自上而下）</h3>
            {route.precedence.map((l) => (
              <LayerRow key={l.layer} layer={l} />
            ))}
          </section>

          <section className="grid gap-2">
            <h3 className="font-medium text-sm">各角色当前解析</h3>
            {route.roles.map((r) => (
              <RoleRow key={r.agent_key} role={r} />
            ))}
          </section>

          {route.task && (
            <section className="grid gap-2">
              <h3 className="font-medium text-sm">任务配置链</h3>
              {route.chain && route.chain.length > 0 ? (
                route.chain.map((e) => (
                  <div
                    key={e.profile_id}
                    className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2 text-sm"
                  >
                    <Badge variant={e.is_cursor ? "default" : "outline"}>
                      {e.is_cursor ? "当前游标" : `#${e.position}`}
                    </Badge>
                    <ProfileLine p={e.profile} />
                    <Badge variant="outline">{e.status}</Badge>
                    {e.last_error && <span className="text-destructive text-xs">{e.last_error}</span>}
                    {e.exhausted_at && <span className="text-muted-foreground text-xs">耗尽于 {e.exhausted_at}</span>}
                  </div>
                ))
              ) : (
                <p className="text-muted-foreground text-sm">该任务没有显式配置链，按 Agent 绑定/全局配置解析。</p>
              )}
            </section>
          )}

          <section className="grid gap-2">
            <h3 className="font-medium text-sm">Provider 池</h3>
            <p className="text-muted-foreground text-xs">
              enabled={String(route.pool.enabled)} · bind_fallback={String(route.pool.bind_fallback)} · 成员{" "}
              {route.pool.chain?.length ?? 0}
            </p>
            {route.pool.chain?.map((m) => (
              <div key={m.profile_id} className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2 text-sm">
                <Badge variant={m.active ? "default" : "outline"}>{m.active ? "激活" : `#${m.profile_id}`}</Badge>
                <span className="font-mono text-xs">
                  {m.name} · {m.format}/{m.model}
                </span>
                <Badge variant={m.state === "tripped" ? "destructive" : "outline"}>{m.state}</Badge>
                {m.excluded && <Badge variant="outline">已排除</Badge>}
                {m.cooldown_secs > 0 && <span className="text-muted-foreground text-xs">冷却 {m.cooldown_secs}s</span>}
                {m.last_error && <span className="text-destructive text-xs">{m.last_error}</span>}
              </div>
            ))}
          </section>

          {route.last_used && (
            <section className="grid gap-1">
              <h3 className="font-medium text-sm">最近实际调用（台账）</h3>
              <p className="text-muted-foreground text-xs">
                {route.last_used.worker} · {route.last_used.profile_name || "?"} · {route.last_used.model || "?"} ·{" "}
                {route.last_used.status || "?"} · {route.last_used.at}
              </p>
            </section>
          )}

          {route.transitions && route.transitions.length > 0 && (
            <section className="grid gap-1">
              <h3 className="font-medium text-sm">转跳历史</h3>
              {route.transitions.map((t) => (
                <div key={t.id} className="rounded-md border px-3 py-1.5 text-xs">
                  <span className="font-mono">{t.created_at}</span> · {t.kind} · {t.summary}
                </div>
              ))}
            </section>
          )}

          <section className="grid gap-1 text-muted-foreground text-xs">
            <h3 className="font-medium text-sm text-foreground">规则</h3>
            <p>推进：{route.policy.advance_rule}</p>
            <p>不推进：{route.policy.does_not_advance}</p>
            <p>同 provider 重试：{route.policy.same_provider_retry}</p>
            <p>池选择：{route.policy.pool_selection}</p>
            {route.notes?.map((n) => (
              <p key={n}>· {n}</p>
            ))}
          </section>
        </>
      )}
    </div>
  );
}
