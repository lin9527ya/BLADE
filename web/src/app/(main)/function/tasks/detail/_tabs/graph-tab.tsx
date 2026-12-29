"use client";

import * as React from "react";

import { useSearchParams } from "next/navigation";

import { AlertTriangleIcon, RefreshCwIcon } from "lucide-react";

import { ExplorationGraph } from "@/components/exploration-graph";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import { findingPendingForChain } from "@/lib/finding-status";
import { graphAuditHeadline, graphAuditIssueLabel, graphAuditRefs, graphAuditSummary } from "@/lib/graph-audit";
import type { Edge, GraphAuditReport, TaskNode } from "@/lib/types";

export function GraphTab({ taskId }: { taskId: string }) {
  const searchParams = useSearchParams();
  const nodeParam = searchParams.get("node") ?? "";
  const [nodes, setNodes] = React.useState<TaskNode[]>([]);
  const [edges, setEdges] = React.useState<Edge[]>([]);
  const [totalNodes, setTotalNodes] = React.useState(0);
  const [truncated, setTruncated] = React.useState(false);
  const [focusTarget, setFocusTarget] = React.useState<{ id: string; nonce: number }>({
    id: nodeParam,
    nonce: nodeParam ? 1 : 0,
  });
  React.useEffect(() => {
    if (nodeParam) {
      setFocusTarget((prev) => ({ id: nodeParam, nonce: prev.nonce + 1 }));
    }
  }, [nodeParam]);
  const focusNode = React.useCallback((id: string) => {
    const clean = id.replace(/^#/, "").trim();
    if (!clean) return;
    setFocusTarget((prev) => ({ id: clean, nonce: prev.nonce + 1 }));
  }, []);
  // 图体检：只读报告。干净时不渲染任何东西——干净图不该占版面。
  const [audit, setAudit] = React.useState<GraphAuditReport | null>(null);
  const [auditOpen, setAuditOpen] = React.useState(false);
  // 探索链路只画待处理（pending）漏洞；已确认/已解决/候选/已排除等其他状态在播报板查看。
  const [auditBusy, setAuditBusy] = React.useState(false);
  // 上一次图数据的签名:轮询拿到相同数据时跳过 setState,避免整图无谓重建(拖动时
  // 才不会被 20s 轮询打断而顿挫)。只取影响渲染的字段。
  const sigRef = React.useRef("");

  // 只在换任务时清空签名；此前写在轮询回调里，每轮都清空 → 相同数据也重新 setState，
  // 图在 20s 轮询时被无谓重建（拖动中的顿挫就是这么来的）。
  React.useEffect(() => {
    void taskId;
    sigRef.current = "";
    setAudit(null);
    setAuditOpen(false);
    setTotalNodes(0);
    setTruncated(false);
  }, [taskId]);

  const refreshAudit = React.useCallback(() => {
    setAuditBusy(true);
    return api
      .explorationInvariants(taskId)
      .then((report) => setAudit(report))
      .catch(() => {
        /* 404（没有可体检的图）/网络失败：保留上一次结论；体检失败不该影响看图 */
      })
      .finally(() => setAuditBusy(false));
  }, [taskId]);

  React.useEffect(() => {
    void refreshAudit();
  }, [refreshAudit]);

  usePolling(
    (alive) => {
      return Promise.all([
        api
          .explorationGraph(taskId)
          .then((g) => {
            if (!alive()) return;
            // 探索链路只画待处理（pending）漏洞；其余状态在播报板查看。
            // deleted 意图是规划者主动丢弃的方向，也不进入默认探索链路。
            const ns = (g.nodes ?? []).filter(
              (n) => n.state !== "deleted" && (n.type !== "finding" || findingPendingForChain(n.finding_status)),
            );
            const visible = new Set(ns.map((n) => n.id));
            const es = (g.edges ?? []).filter((e) => visible.has(e.src) && visible.has(e.dst));
            setTotalNodes(g.total ?? ns.length);
            setTruncated(Boolean(g.truncated));
            const sig = JSON.stringify([
              ns.map((n) => [
                n.id,
                n.type,
                n.state,
                n.finding_status,
                n.finding_id,
                n.blocked_reason,
                n.semantic_outcome,
                n.evidence_state,
                n.requires_missing,
                n.priority,
                n.payload,
              ]),
              es.map((e) => [e.src, e.dst, e.rel]),
            ]);
            if (sig === sigRef.current) return; // 无变化 → 不重建
            sigRef.current = sig;
            setNodes(ns);
            setEdges(es);
          })
          .catch(() => {
            /* keep last good data */
          }),
        // 体检很轻（几个聚合查询），跟图同频；失败静默，不打断已有的结论。
        api
          .explorationInvariants(taskId)
          .then((report) => {
            if (alive()) setAudit(report);
          })
          .catch(() => {}),
      ]).then(() => undefined);
    },
    20000,
    [taskId],
  );

  const summary = graphAuditSummary(audit);
  const health = audit?.health;
  const showHealth =
    health &&
    (health.intents_total > 0 ||
      health.ks_leads_total > 0 ||
      health.dead_ends_total > 0 ||
      health.hypotheses_open > 0 ||
      health.active_human_hints > 0 ||
      health.active_system_hints > 0);
  const pct = (v: number) => `${(v * 100).toFixed(0)}%`;

  return (
    <div className="flex flex-col gap-3">
      {showHealth && (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-lg border bg-card px-3 py-2 text-xs">
          <span className="font-medium text-foreground">黑板效能</span>
          <span>
            意图有效产出率{" "}
            <b className="tabular-nums">{health.intents_terminal > 0 ? pct(health.intent_yield_rate) : "—"}</b>
            <span className="text-muted-foreground">
              {" "}
              ({health.intents_with_yield}/{health.intents_terminal} 终态 · 共 {health.intents_total})
            </span>
          </span>
          <span>
            0-Token 线索采纳{" "}
            <b className="tabular-nums">{health.ks_leads_total > 0 ? pct(health.ks_lead_adoption_rate) : "—"}</b>
            <span className="text-muted-foreground">
              {" "}
              ({health.ks_leads_adopted}/{health.ks_leads_total})
            </span>
          </span>
          <span>
            Dead-End <b className="tabular-nums">{health.dead_ends_total}</b>
          </span>
          {health.hypotheses_open > 0 && (
            <span>
              待验证假设 <b className="tabular-nums">{health.hypotheses_open}</b>
            </span>
          )}
          {(health.dedup_merged_total ?? 0) > 0 && (
            <span>
              去重归并 <b className="tabular-nums">{health.dedup_merged_total}</b>
            </span>
          )}
          <span>
            活跃提示{" "}
            <b className="tabular-nums">
              人工 {health.active_human_hints} / 系统 {health.active_system_hints}
            </b>
          </span>
          {health.contradictions_active > 0 && (
            <button
              type="button"
              onClick={() => {
                const ce = edges.find((e) => e.rel === "contradicts");
                if (ce) focusNode(ce.src);
              }}
              title="点击定位到矛盾事实节点"
            >
              <Badge variant="destructive" className="h-5 cursor-pointer px-1.5 text-[11px] hover:opacity-90">
                未决矛盾 {health.contradictions_active}
              </Badge>
            </button>
          )}
          {health.content_artifacts_total > 0 && (
            <span className="text-muted-foreground">
              CAS 归档 <b className="text-foreground tabular-nums">{health.content_artifacts_total}</b>
            </span>
          )}
          {(health.projection_trims_total ?? 0) > 0 && (
            <span className="text-muted-foreground">
              预算裁剪 <b className="text-foreground tabular-nums">{health.projection_trims_total}</b>
            </span>
          )}
        </div>
      )}
      {!summary.clean && (
        <Card
          className={
            summary.errors > 0 ? "border-destructive/40 bg-destructive/5" : "border-amber-500/40 bg-amber-500/5"
          }
        >
          <CardHeader className="py-3">
            <CardTitle className="flex flex-wrap items-center gap-2 text-sm">
              <AlertTriangleIcon
                className={summary.errors > 0 ? "size-4 text-destructive" : "size-4 text-amber-600 dark:text-amber-400"}
              />
              图体检发现问题
              <span className="font-normal text-muted-foreground">{graphAuditHeadline(audit)}</span>
              <span className="ml-auto flex items-center gap-1">
                <Button variant="ghost" size="sm" onClick={() => setAuditOpen((v) => !v)}>
                  {auditOpen ? "收起" : "展开"}
                </Button>
                <Button variant="ghost" size="sm" onClick={() => void refreshAudit()} disabled={auditBusy}>
                  <RefreshCwIcon className="size-3.5" />
                  重新体检
                </Button>
              </span>
            </CardTitle>
          </CardHeader>
          {auditOpen && (
            <CardContent className="flex flex-col gap-2 pt-0 text-xs">
              {(audit?.issues ?? []).map((issue, index) => {
                const refs = graphAuditRefs(issue);
                return (
                  <div
                    key={`${issue.code}-${index}`}
                    className="rounded-md border border-border/60 bg-background/40 p-2"
                  >
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge variant={issue.severity === "error" ? "destructive" : "secondary"}>
                        {graphAuditIssueLabel(issue.code)}
                      </Badge>
                      {refs.length > 0 && (
                        <span className="flex flex-wrap items-center gap-1.5 font-mono text-muted-foreground">
                          {refs.map((ref) => {
                            const match = ref.match(/#(\d+)/);
                            return match ? (
                              <button
                                key={ref}
                                type="button"
                                onClick={() => focusNode(match[1])}
                                className="text-primary underline underline-offset-2 hover:opacity-80"
                                title="在探索链路图中居中定位该节点"
                              >
                                {ref}
                              </button>
                            ) : (
                              <span key={ref}>{ref}</span>
                            );
                          })}
                        </span>
                      )}
                    </div>
                    {issue.detail && <p className="mt-1 text-muted-foreground">{issue.detail}</p>}
                  </div>
                );
              })}
              {audit?.truncated && Object.keys(audit.truncated).length > 0 && (
                <p className="text-muted-foreground">同类问题过多，列表只显示前 50 条；总数以上方统计为准。</p>
              )}
            </CardContent>
          )}
        </Card>
      )}
      <Card>
        <CardContent className="p-0">
          {truncated && (
            <div className="border-border/50 border-b bg-amber-500/5 px-3 py-1.5 text-muted-foreground text-xs">
              图规模较大：仅加载最新 {nodes.length} 个探索节点（共 {totalNodes} 个）；历史完整节点可在「播报板」检索。
            </div>
          )}
          <ExplorationGraph
            key={taskId}
            nodes={nodes}
            edges={edges}
            className="h-[72vh]"
            taskId={taskId}
            focusNodeId={focusTarget.id || undefined}
            focusNonce={focusTarget.nonce}
          />
        </CardContent>
      </Card>
    </div>
  );
}
