"use client";

import { ExternalLinkIcon, Loader2Icon, RefreshCwIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import type { LLMProfile, LLMQuotaView } from "@/lib/types";

function compactTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}K`;
  return String(Math.round(n));
}

function money(v: number, unit?: string): string {
  const u = (unit || "USD").toUpperCase();
  if (u === "USD") return `$${v.toFixed(2)}`;
  if (u === "CNY") return `¥${v.toFixed(2)}`;
  return `${v.toFixed(2)} ${u}`;
}

function QuotaCard({
  profile,
  quota,
  refreshing,
  onRefresh,
}: {
  profile: LLMProfile;
  quota?: LLMQuotaView;
  refreshing: boolean;
  onRefresh: () => void;
}) {
  const snap = quota?.snapshot;
  const bal = snap?.balance;
  const windows = snap?.windows ?? [];
  const local = quota ? quota.local_5h_tokens + quota.local_7d_tokens : 0;
  const supported = quota?.supported ?? false;
  return (
    <Card>
      <CardHeader className="pb-2">
        <div className="flex items-start gap-2">
          <div className="min-w-0 flex-1">
            <CardTitle className="truncate text-sm">{profile.name}</CardTitle>
            <CardDescription className="truncate font-mono text-xs">{profile.model}</CardDescription>
          </div>
          <Badge variant={supported ? "default" : "outline"}>
            {quota?.template_label || (supported ? quota?.template || "额度" : "未接入")}
          </Badge>
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {bal && typeof bal.remaining === "number" && (
          <div className="flex items-baseline justify-between">
            <span className="text-muted-foreground text-xs">余额</span>
            <span className="font-mono font-semibold">{money(bal.remaining, bal.unit)}</span>
          </div>
        )}
        {windows.map((w) => {
          const remain = Math.max(0, Math.min(100, 100 - w.utilization));
          return (
            <div key={w.key} className="flex items-baseline justify-between gap-3">
              <span className="text-muted-foreground text-xs">{w.label}</span>
              <span className="font-mono">
                剩余 {remain.toFixed(1)}%
                {w.resets_at ? (
                  <span className="ml-2 text-muted-foreground text-xs">
                    重置 {w.resets_at.slice(0, 16).replace("T", " ")}
                  </span>
                ) : null}
              </span>
            </div>
          );
        })}
        <div className="flex items-baseline justify-between gap-3">
          <span className="text-muted-foreground text-xs">本机用量</span>
          <span className="font-mono text-xs">
            5h {compactTokens(quota?.local_5h_tokens ?? 0)} · 7d {compactTokens(quota?.local_7d_tokens ?? 0)}
          </span>
        </div>
        {!supported && <p className="text-muted-foreground text-xs">该配置没有内置额度接口；只展示本地 token 用量。</p>}
        {/commandcode/i.test(profile.base_url ?? "") && (
          <a
            href="https://commandcode.ai/usage"
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1 text-muted-foreground text-xs hover:text-foreground"
          >
            CommandCode Studio Usage <ExternalLinkIcon className="size-3" />
          </a>
        )}
        {quota?.last_error && (
          <p className="truncate text-destructive text-xs" title={quota.last_error}>
            额度查询失败：{quota.last_error}
          </p>
        )}
        {quota?.checked_at && (
          <p className="text-muted-foreground text-[10px]">更新于 {quota.checked_at.slice(0, 19).replace("T", " ")}</p>
        )}
        <div className="mt-1 flex items-center gap-2">
          <Button
            size="sm"
            variant="outline"
            className="flex-1"
            onClick={onRefresh}
            disabled={refreshing || !supported}
          >
            {refreshing ? <Loader2Icon className="size-3.5 animate-spin" /> : <RefreshCwIcon className="size-3.5" />}
            刷新额度
          </Button>
          {local > 0 && <span className="text-muted-foreground text-[10px]">本地有记账</span>}
        </div>
      </CardContent>
    </Card>
  );
}

export function LLMQuotaTab({
  profiles,
  quotas,
  refreshing,
  onRefresh,
}: {
  profiles: LLMProfile[];
  quotas: Map<string, LLMQuotaView>;
  refreshing: string;
  onRefresh: (id: string) => void;
}) {
  return (
    <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
      {profiles.map((p) => (
        <QuotaCard
          key={p.id}
          profile={p}
          quota={quotas.get(String(p.id))}
          refreshing={refreshing === String(p.id)}
          onRefresh={() => onRefresh(String(p.id))}
        />
      ))}
      {profiles.length === 0 && (
        <div className="col-span-full rounded-lg border border-dashed p-10 text-center text-muted-foreground text-sm">
          还没有模型配置。
        </div>
      )}
    </div>
  );
}
