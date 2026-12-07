"use client";

import * as React from "react";

import { RefreshCwIcon, SearchIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import type { ClashNodeCatalog, ClashNodeInfo } from "@/lib/types";
import { cn } from "@/lib/utils";

// 直接指定 Clash 叶子节点：读取当前 Selector 的全部安全节点，按地区分组展示，
// 点击即可切换并验证出口 IP。与“立即切换出口”的自动轮换不同，这里选哪个就是哪个。
export function ClashNodePicker({
  configured,
  defaultGroup,
  onChanged,
}: {
  configured: boolean;
  defaultGroup: string;
  onChanged?: () => void;
}) {
  const [catalog, setCatalog] = React.useState<ClashNodeCatalog | null>(null);
  const [group, setGroup] = React.useState(defaultGroup);
  const [query, setQuery] = React.useState("");
  const [loading, setLoading] = React.useState(false);
  const [selecting, setSelecting] = React.useState<string | null>(null);

  const load = React.useCallback(
    (targetGroup?: string) => {
      if (!configured) return;
      setLoading(true);
      api
        .clashNodes(targetGroup || undefined)
        .then((next) => {
          setCatalog(next);
          setGroup(next.group);
        })
        .catch((e: Error) => toast.error(`读取 Clash 节点失败：${e.message}`))
        .finally(() => setLoading(false));
    },
    [configured],
  );

  React.useEffect(() => {
    if (!configured) {
      setCatalog(null);
      return;
    }
    setGroup(defaultGroup);
    load(defaultGroup);
  }, [configured, defaultGroup, load]);

  const selectNode = (node: ClashNodeInfo) => {
    if (!catalog || selecting !== null) return;
    setSelecting(node.name);
    api
      .selectClashNode({ group: catalog.group, node: node.name, reason: "设置页指定节点" })
      .then((r) => {
        const same = r.rotation.same_ip ? "（出口 IP 未变化）" : "";
        toast.success(`已切换到 ${r.rotation.to}${same} · 出口 IP ${r.rotation.egress_ip}`);
        setCatalog((cur) =>
          cur
            ? {
                ...cur,
                now: r.rotation.to,
                nodes: cur.nodes.map((n) => ({ ...n, current: n.name === r.rotation.to })),
              }
            : cur,
        );
        onChanged?.();
        load(catalog.group);
      })
      .catch((e: Error) => toast.error(`切换节点失败：${e.message}`))
      .finally(() => setSelecting(null));
  };

  const filtered = React.useMemo(() => {
    const q = query.trim().toLowerCase();
    const nodes = catalog?.nodes ?? [];
    if (!q) return nodes;
    return nodes.filter((n) => `${n.name} ${n.region ?? ""}`.toLowerCase().includes(q));
  }, [catalog, query]);

  const byRegion = React.useMemo(() => {
    const buckets = new Map<string, ClashNodeInfo[]>();
    for (const node of filtered) {
      const region = node.region || "其他";
      const rows = buckets.get(region);
      if (rows) rows.push(node);
      else buckets.set(region, [node]);
    }
    return [...buckets.entries()].sort(([a], [b]) => a.localeCompare(b, "zh-CN"));
  }, [filtered]);

  if (!configured) {
    return (
      <div className="rounded-md border border-dashed bg-muted/20 p-3 text-muted-foreground text-xs">
        配置并保存 Clash 外部控制器后，这里会列出当前 Selector 的全部节点。
      </div>
    );
  }

  return (
    <div className="space-y-2 rounded-md border bg-muted/10 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <span className="font-medium text-sm">直接指定节点</span>
          <p className="text-muted-foreground text-xs">
            从 Clash 读取当前组全部安全叶子节点；点击节点直接切换，不走随机轮换。
          </p>
        </div>
        <Button type="button" size="xs" variant="outline" onClick={() => load(group)} disabled={loading}>
          <RefreshCwIcon className={cn("mr-1 size-3.5", loading && "animate-spin")} />
          {loading ? "读取中…" : "刷新节点"}
        </Button>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <Select
          value={catalog?.group || group}
          onValueChange={(next) => {
            setGroup(next);
            setQuery("");
            load(next);
          }}
          disabled={loading || !catalog?.groups?.length}
        >
          <SelectTrigger className="h-8 w-[220px] text-xs">
            <SelectValue placeholder="选择 Selector 组" />
          </SelectTrigger>
          <SelectContent>
            {(catalog?.groups ?? []).map((name) => (
              <SelectItem key={name} value={name}>
                {name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <div className="relative min-w-[180px] flex-1">
          <SearchIcon className="pointer-events-none absolute top-1/2 left-2 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索节点 / 国家 / 地区…"
            className="h-8 pl-7 text-xs"
            disabled={loading}
          />
        </div>
        <span className="font-mono text-[11px] text-muted-foreground tabular-nums">
          {catalog ? `${filtered.length}/${catalog.nodes.length} 节点` : "未加载"}
          {catalog?.now ? ` · 当前 ${catalog.now}` : ""}
        </span>
      </div>

      <div className="max-h-80 overflow-y-auto rounded-md border bg-background">
        {loading && !catalog ? (
          <p className="p-4 text-center text-muted-foreground text-xs">正在从 Clash 读取节点…</p>
        ) : byRegion.length === 0 ? (
          <p className="p-4 text-center text-muted-foreground text-xs">
            {catalog ? "没有匹配的安全叶子节点。" : "暂无节点。"}
          </p>
        ) : (
          byRegion.map(([region, nodes]) => (
            <div key={region} className="border-b last:border-b-0">
              <div className="sticky top-0 z-10 border-b bg-muted/60 px-2.5 py-1 font-medium text-[11px] text-muted-foreground">
                {region} · {nodes.length}
              </div>
              {nodes.map((node) => {
                const current = node.current || catalog?.now === node.name;
                const busy = selecting === node.name;
                return (
                  <button
                    key={node.name}
                    type="button"
                    onClick={() => void selectNode(node)}
                    disabled={current || selecting !== null}
                    className={cn(
                      "flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-xs transition-colors",
                      current ? "bg-emerald-500/10" : "hover:bg-accent",
                      selecting !== null && !busy && "opacity-60",
                    )}
                  >
                    <span className="min-w-0 flex-1 truncate font-mono" title={node.name}>
                      {node.name}
                    </span>
                    {typeof node.delay_ms === "number" && node.delay_ms > 0 && (
                      <span className="shrink-0 font-mono text-[10px] text-muted-foreground tabular-nums">
                        {node.delay_ms}ms
                      </span>
                    )}
                    {node.type && (
                      <span className="hidden shrink-0 text-[10px] text-muted-foreground sm:inline">{node.type}</span>
                    )}
                    {current && <Badge variant="secondary">当前</Badge>}
                    {busy && <Badge variant="outline">切换中…</Badge>}
                  </button>
                );
              })}
            </div>
          ))
        )}
      </div>
    </div>
  );
}
