"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import { ArrowLeftIcon, ArrowUpRightIcon, FileDownIcon, FileTextIcon, ShieldAlertIcon } from "lucide-react";
import { toast } from "sonner";

import { CopyButton } from "@/components/copy-button";
import { FindingCollaborationPanel } from "@/components/finding-collaboration-panel";
import { FindingRetestPanel } from "@/components/finding-retest-panel";
import { FindingSrcExportDialog } from "@/components/finding-src-export-dialog";
import { FindingTrafficPanel } from "@/components/finding-traffic-panel";
import { useFindingTriage } from "@/components/finding-triage-dialog";
import { Markdown } from "@/components/markdown";
import { PromoteKnowledgeDialog } from "@/components/promote-knowledge-dialog";
import { PromotePlaybookDialog } from "@/components/promote-playbook-dialog";
import { StatusBadge } from "@/components/status-badge";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { triageNoteLabel } from "@/lib/finding-triage";
import { statusMeta } from "@/lib/status";
import type { Finding, FindingCaseCandidate, FindingStatus, Severity } from "@/lib/types";

import { FindingLineageView } from "./lineage";

const SEVERITIES: Severity[] = ["critical", "high", "medium", "low"];
const FINDING_STATUSES: FindingStatus[] = [
  "pending",
  "in_progress",
  "confirmed",
  "resolved",
  "fixed",
  "false_positive",
  "ignored",
  "duplicate",
  "risk_accepted",
  "retracted",
  "ruled_out",
  "open_proof_gap",
];

const CONFIDENCE_LABELS: Record<string, string> = {
  high: "高（可复现触发链）",
  medium: "中（强异常，未构造完整对照）",
  low: "低（据指纹/版本/现象推断）",
};

function fmtTime(ts: string) {
  return new Date(ts).toLocaleString("zh-CN");
}

// FieldRow is one label/value line in the right-hand status panel.
function FieldRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-start justify-between gap-3 py-2.5">
      <span className="shrink-0 pt-0.5 text-muted-foreground text-xs">{label}</span>
      <div className="flex min-w-0 flex-col items-end gap-1 text-right text-sm">{children}</div>
    </div>
  );
}

function FindingDetailInner() {
  const searchParams = useSearchParams();
  const id = searchParams.get("id") ?? "";
  const contextTaskId = searchParams.get("context_task") ?? "";
  // 从任务「发现」/「复测」页进来的报告，返回要回到对应任务页签，而不是全局列表。
  const contextTab = searchParams.get("context_tab") === "retests" ? "retests" : "findings";
  const backHref = contextTaskId
    ? `/function/tasks/detail?id=${encodeURIComponent(contextTaskId)}&tab=${contextTab}`
    : "/function/findings";
  const backLabel = contextTaskId ? (contextTab === "retests" ? "返回任务复测" : "返回任务发现") : "返回发现列表";
  const [finding, setFinding] = React.useState<Finding | null>(null);
  const [candidates, setCandidates] = React.useState<FindingCaseCandidate[]>([]);
  const [loaded, setLoaded] = React.useState(false);
  const [tab, setTab] = React.useState("overview");
  // SRC 交付件导出中（md/docx），用于禁用按钮。
  const [exporting, setExporting] = React.useState<"md" | "docx" | null>(null);
  const triage = useFindingTriage((_original, updated) =>
    setFinding((cur) => (cur ? { ...cur, ...updated } : updated)),
  );
  function exportSrc(format: "md" | "docx") {
    setExporting(format);
  }

  const load = React.useCallback(() => {
    if (!id) {
      setLoaded(true);
      return;
    }
    api
      .getFinding(id, contextTaskId || undefined)
      .then((f) => {
        setFinding(f);
        const fid = f.finding_id ?? f.id;
        const tid = contextTaskId || f.task_id;
        if (!f.inherited && fid && tid) {
          void api
            .findingCaseCandidates(fid, tid)
            .then(setCandidates)
            .catch(() => setCandidates([]));
        } else {
          setCandidates([]);
        }
      })
      .catch(() => {
        setFinding(null);
        setCandidates([]);
      })
      .finally(() => setLoaded(true));
  }, [contextTaskId, id]);
  React.useEffect(() => {
    load();
  }, [load]);

  const changeSeverity = React.useCallback(
    async (next: Severity) => {
      if (!finding || finding.inherited || next === finding.severity) return;
      const prev = finding.severity;
      setFinding({ ...finding, severity: next });
      try {
        const updated = await api.setFindingSeverity(id, next);
        setFinding(updated);
        toast.success(`严重等级已改为「${statusMeta("severity", next).label}」`);
      } catch (e) {
        setFinding((cur) => (cur ? { ...cur, severity: prev } : cur));
        toast.error(`更新失败：${(e as Error).message}`);
      }
    },
    [finding, id],
  );

  const changeStatus = (next: FindingStatus) => {
    if (finding && !finding.inherited && next !== finding.status) triage.openTriage(finding, next);
  };

  if (!finding) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        <p className="text-muted-foreground">{loaded ? `未找到发现 ${id}` : "加载中…"}</p>
        {loaded && (
          <Button asChild variant="outline">
            <Link href={backHref}>
              <ArrowLeftIcon /> {backLabel}
            </Link>
          </Button>
        )}
      </div>
    );
  }

  const title = finding.name || finding.vulnclass || "未分类";

  return (
    <Tabs value={tab} onValueChange={setTab} className="flex flex-1 flex-col gap-0">
      {triage.dialog}
      {exporting && (
        <FindingSrcExportDialog
          key={`${id}:${exporting}`}
          id={id}
          format={exporting}
          onClose={() => setExporting(null)}
        />
      )}
      {/* Sticky header */}
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b bg-background/95 px-4 py-2.5 backdrop-blur lg:px-6">
        <div className="flex flex-wrap items-center gap-2">
          <SidebarTrigger className="-ml-1" />
          <Button asChild variant="ghost" size="icon" className="size-7" aria-label={backLabel}>
            <Link href={backHref}>
              <ArrowLeftIcon />
            </Link>
          </Button>
          <ShieldAlertIcon className="size-4 text-muted-foreground" />
          <h1 className="max-w-md truncate font-semibold text-sm" title={title}>
            {title}
          </h1>
          <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs">#{finding.id}</code>
          <Separator orientation="vertical" className="mx-1 h-4" />
          <StatusBadge domain="severity" value={finding.severity} dot />
          <StatusBadge domain="finding" value={finding.status} dot />
          {finding.inherited && finding.source_task_id && (
            <Badge variant="outline">来源任务 #{finding.source_task_id} · 只读</Badge>
          )}
          <div className="ml-auto flex items-center gap-1.5">
            <PromotePlaybookDialog finding={finding} />
            <PromoteKnowledgeDialog finding={finding} />
            <Button
              size="sm"
              variant="outline"
              className="h-7 px-2 text-xs"
              disabled={exporting !== null}
              onClick={() => void exportSrc("md")}
              title="按 src-dig 报告规范导出 Markdown 简报（标题/URL/等级/接口清单/整包，描述与危害留规范占位）"
            >
              <FileTextIcon className="size-3.5" />
              SRC 简报
            </Button>
            <Button
              size="sm"
              variant="outline"
              className="h-7 px-2 text-xs"
              disabled={exporting !== null}
              onClick={() => void exportSrc("docx")}
              title="导出 docx 可提交件（同一份骨架的 Word 版式）"
            >
              <FileDownIcon className="size-3.5" />
              docx
            </Button>
          </div>
        </div>
        <TabsList>
          <TabsTrigger value="overview">概览</TabsTrigger>
          <TabsTrigger value="lineage">链路图</TabsTrigger>
        </TabsList>
      </header>

      {/* Tab content */}
      <div className="flex-1 p-4 lg:p-6">
        {/* 概览：左（摘要 + 证据）/ 右（状态区） */}
        <TabsContent value="overview" className="mt-0">
          <div className="grid gap-4 lg:grid-cols-3">
            {/* 左栏 */}
            <div className="flex flex-col gap-4 lg:col-span-2">
              <Card>
                <CardHeader>
                  <CardTitle className="text-sm">摘要</CardTitle>
                </CardHeader>
                <CardContent>
                  <p className="whitespace-pre-wrap text-sm leading-relaxed">{finding.summary || "（无摘要）"}</p>
                </CardContent>
              </Card>
              {(finding.counterevidence ||
                finding.proof_gap ||
                (finding.status === "retracted" && finding.retract_reason)) && (
                <Card>
                  <CardHeader>
                    <CardTitle className="text-sm">{triageNoteLabel(finding.status) ?? "处置依据"}</CardTitle>
                  </CardHeader>
                  <CardContent>
                    <p className="whitespace-pre-wrap text-sm leading-relaxed">
                      {finding.status === "retracted"
                        ? finding.retract_reason
                        : finding.counterevidence || finding.proof_gap}
                    </p>
                  </CardContent>
                </Card>
              )}
              <FindingRetestPanel key={id} findingId={id} readOnly={finding.inherited} onCompleted={load} />
              <Card>
                <CardHeader>
                  <CardTitle className="text-sm">证据 / PoC</CardTitle>
                </CardHeader>
                <CardContent>
                  {finding.evidence ? (
                    <pre className="max-h-[46vh] overflow-auto whitespace-pre-wrap rounded-md bg-muted px-3 py-2 font-mono text-xs">
                      {finding.evidence}
                    </pre>
                  ) : (
                    <p className="text-muted-foreground text-sm">（无证据）</p>
                  )}
                </CardContent>
              </Card>
              <FindingTrafficPanel
                key={id}
                findingId={id}
                contextTask={contextTaskId || undefined}
                readOnly={finding.inherited}
                onChanged={load}
              />
              {/* 证据下方：详细报告(Markdown 渲染) */}
              <Card>
                <CardHeader className="flex-row items-center justify-between">
                  <CardTitle className="text-sm">详细报告</CardTitle>
                  {finding.report && <CopyButton text={finding.report} successMessage="已复制详细报告" />}
                </CardHeader>
                <CardContent>
                  {finding.report_stale ? (
                    <Alert>
                      <AlertDescription>流量证据已变更，详细报告待更新。</AlertDescription>
                    </Alert>
                  ) : null}
                  {finding.report ? (
                    <Markdown text={finding.report} />
                  ) : (
                    <p className="text-muted-foreground text-sm">暂无详细报告。</p>
                  )}
                </CardContent>
              </Card>
            </div>

            {/* 右栏：状态区 + 协作 */}
            <div className="flex flex-col gap-4">
              <Card className="h-fit">
                <CardHeader>
                  <CardTitle className="text-sm">状态</CardTitle>
                </CardHeader>
                <CardContent className="divide-y">
                  {/* 漏洞 ID */}
                  <FieldRow label="漏洞 ID">
                    <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs">
                      #{finding.id}
                    </code>
                  </FieldRow>

                  {/* 严重等级 */}
                  <FieldRow label="严重等级">
                    {finding.inherited ? (
                      <StatusBadge domain="severity" value={finding.severity} dot />
                    ) : (
                      <Select value={finding.severity} onValueChange={(v) => changeSeverity(v as Severity)}>
                        <SelectTrigger
                          size="sm"
                          className="h-7 w-auto border-none px-1 shadow-none focus-visible:ring-0"
                        >
                          <StatusBadge domain="severity" value={finding.severity} dot />
                        </SelectTrigger>
                        <SelectContent position="popper" align="end">
                          <SelectGroup>
                            {SEVERITIES.map((sv) => (
                              <SelectItem key={sv} value={sv}>
                                {statusMeta("severity", sv).label}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </SelectContent>
                      </Select>
                    )}
                  </FieldRow>

                  {/* 处理状态 */}
                  <FieldRow label="处理状态">
                    {finding.inherited ? (
                      <StatusBadge domain="finding" value={finding.status} dot />
                    ) : (
                      <Select value={finding.status} onValueChange={(v) => changeStatus(v as FindingStatus)}>
                        <SelectTrigger
                          size="sm"
                          className="h-7 w-auto border-none px-1 shadow-none focus-visible:ring-0"
                        >
                          <StatusBadge domain="finding" value={finding.status} dot />
                        </SelectTrigger>
                        <SelectContent position="popper" align="end">
                          <SelectGroup>
                            {FINDING_STATUSES.map((st) => (
                              <SelectItem key={st} value={st}>
                                {statusMeta("finding", st).label}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </SelectContent>
                      </Select>
                    )}
                  </FieldRow>

                  {/* 置信度标定 */}
                  <FieldRow label="置信度">
                    <span className="text-muted-foreground text-xs">
                      {CONFIDENCE_LABELS[finding.confidence ?? ""] ?? "未标定"}
                      {!finding.inherited && (
                        <Button variant="link" size="sm" onClick={() => triage.openTriage(finding, finding.status)}>
                          编辑处置信息
                        </Button>
                      )}
                    </span>
                  </FieldRow>

                  {/* 漏洞类型 */}
                  <FieldRow label="漏洞类型">
                    {finding.vulnclass ? (
                      <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{finding.vulnclass}</code>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </FieldRow>

                  {/* 涉及资产 */}
                  <FieldRow label="涉及资产">
                    {finding.assets && finding.assets.length > 0 ? (
                      <div className="flex flex-wrap justify-end gap-1">
                        {finding.assets.map((a) => (
                          <code
                            key={a.id}
                            className="max-w-[16rem] truncate rounded bg-muted px-1.5 py-0.5 font-mono text-xs"
                            title={`${a.type} · ${a.label}`}
                          >
                            {a.label}
                          </code>
                        ))}
                      </div>
                    ) : (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </FieldRow>

                  {/* 所属任务 */}
                  <FieldRow label="所属任务">
                    {finding.task_id ? (
                      <Link
                        href={`/function/tasks/detail?id=${finding.task_id}`}
                        className="inline-flex max-w-[16rem] items-center gap-1 text-primary hover:underline"
                        title={finding.task_description}
                      >
                        <span className="truncate">{finding.task_description || `#${finding.task_id}`}</span>
                        <ArrowUpRightIcon className="size-3 shrink-0" />
                      </Link>
                    ) : (
                      <span className="text-muted-foreground">—（任务已删除）</span>
                    )}
                  </FieldRow>

                  {/* 发现时间 */}
                  <FieldRow label="发现时间">
                    <span className="tabular-nums">{fmtTime(finding.ts)}</span>
                  </FieldRow>
                </CardContent>
              </Card>
              {candidates.length > 0 && (
                <Card className="h-fit">
                  <CardHeader>
                    <CardTitle className="text-sm">疑似同源候选 ({candidates.length})</CardTitle>
                  </CardHeader>
                  <CardContent className="flex flex-col gap-2 text-xs">
                    {candidates.map((c) => {
                      const cf = c.finding;
                      const cid = cf.finding_id ?? cf.id;
                      return (
                        <div key={cid} className="space-y-1 rounded-md border p-2">
                          <div className="flex items-center justify-between gap-2">
                            <Link
                              href={`/function/findings/detail?id=${encodeURIComponent(String(cid))}${contextTaskId ? `&context_task=${encodeURIComponent(contextTaskId)}` : ""}`}
                              className="truncate font-medium text-primary hover:underline"
                            >
                              #{cid} {cf.name || cf.vulnclass || "未命名漏洞"}
                            </Link>
                            <Badge variant="secondary" className="shrink-0 tabular-nums">
                              匹配 {c.score}
                            </Badge>
                          </div>
                          {c.reasons?.length > 0 && (
                            <p className="text-muted-foreground">{c.reasons.join("；")}</p>
                          )}
                        </div>
                      );
                    })}
                  </CardContent>
                </Card>
              )}
              <FindingCollaborationPanel finding={finding} onChanged={load} />
            </div>
          </div>
        </TabsContent>

        {/* 链路图：从任务初始节点回溯到本漏洞节点的攻击链路 */}
        <TabsContent value="lineage" className="mt-0">
          <FindingLineageView findingId={finding.id} />
        </TabsContent>
      </div>
    </Tabs>
  );
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function FindingDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <FindingDetailInner />
    </React.Suspense>
  );
}
