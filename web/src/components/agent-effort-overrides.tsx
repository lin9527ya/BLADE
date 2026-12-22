"use client";

import * as React from "react";

import { Loader2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import type { AgentEffortOverrides as EffortData } from "@/lib/types";

const NONE = "none";
const LEVELS = ["low", "medium", "high", "xhigh", "max"] as const;

// Per-(Agent, LLM 配置) 思考强度覆盖。只改请求参数，不改模型选择/故障转移/配额；
// 解析优先级 override → profile → 未设置。
export function AgentEffortOverrides({ agentKey }: { agentKey: string }) {
  const [data, setData] = React.useState<EffortData | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [saving, setSaving] = React.useState<string>("");

  const load = React.useCallback(async () => {
    if (!agentKey) return;
    setLoading(true);
    try {
      setData(await api.agentEffortOverrides(agentKey));
    } catch (e) {
      toast.error(`读取思考强度覆盖失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [agentKey]);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function save(profileID: string, next: string) {
    setSaving(profileID);
    try {
      if (next === NONE) await api.deleteAgentEffortOverride(agentKey, profileID);
      else await api.saveAgentEffortOverride(agentKey, profileID, next);
      await load();
    } catch (e) {
      toast.error(`保存思考强度失败：${(e as Error).message}`);
    } finally {
      setSaving("");
    }
  }

  if (!agentKey) return null;
  const overrides = new Map((data?.overrides ?? []).map((o) => [String(o.profile_id), o.reasoning_effort]));

  return (
    <div className="grid gap-2 border-t pt-3">
      <div className="flex items-center gap-2">
        <Label className="text-xs">思考强度覆盖</Label>
        {loading && <Loader2Icon className="size-3.5 animate-spin text-muted-foreground" />}
        <span className="text-muted-foreground text-xs">优先级：本 Agent 覆盖 → LLM 配置自身 → 不发送</span>
      </div>
      {data && data.profiles.length === 0 && <p className="text-muted-foreground text-xs">还没有 LLM 配置。</p>}
      <div className="grid gap-1.5">
        {data?.profiles.map((p) => {
          const current = overrides.get(String(p.profile_id)) ?? NONE;
          return (
            <div
              key={p.profile_id}
              className="grid grid-cols-[minmax(0,1fr)_auto_11rem] items-center gap-2 rounded-md border px-2.5 py-1.5"
            >
              <div className="min-w-0">
                <div className="truncate text-sm">
                  {p.name}
                  {p.is_default && (
                    <Badge variant="outline" className="ml-2">
                      默认
                    </Badge>
                  )}
                  {p.has_key ? null : (
                    <Badge variant="destructive" className="ml-2">
                      缺 Key
                    </Badge>
                  )}
                </div>
                <div className="text-muted-foreground truncate font-mono text-[10px]">
                  #{p.profile_id} · {p.format}/{p.model} · profile={p.profile_effort || "未设置"}
                </div>
              </div>
              <Badge variant={p.source === "override" ? "default" : "outline"}>
                {p.effort ? `${p.effort} (${p.source})` : "未设置"}
              </Badge>
              <div className="flex items-center gap-2">
                <Select
                  value={current}
                  onValueChange={(v) => void save(String(p.profile_id), v)}
                  disabled={saving === String(p.profile_id)}
                >
                  <SelectTrigger className="h-7 w-28 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={NONE}>跟随配置</SelectItem>
                    {LEVELS.map((l) => (
                      <SelectItem key={l} value={l}>
                        {l}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {saving === String(p.profile_id) && <Loader2Icon className="size-3.5 animate-spin" />}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
