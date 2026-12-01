"use client";

import * as React from "react";

import Link from "next/link";

import {
  AlertTriangleIcon,
  CameraIcon,
  CheckCircle2Icon,
  CheckIcon,
  CopyIcon,
  ExternalLinkIcon,
  FileArchiveIcon,
  FileDownIcon,
  FileTextIcon,
  RefreshCwIcon,
  ShieldAlertIcon,
  SparklesIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Markdown } from "@/components/markdown";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import {
  canConfirmSrcGeneration,
  hasActiveSrcGeneration,
  pickInitialSrcFindingId,
  shouldAutoPromptSrcGenerate,
  srcReportStatusMeta,
} from "@/lib/src-report-helpers";
import type { SrcEligibleFindingItem, SrcMCPStatus } from "@/lib/types";
import { cn, copyText } from "@/lib/utils";

function reportToneClass(tone: ReturnType<typeof srcReportStatusMeta>["tone"]): string {
  switch (tone) {
    case "success":
      return "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300";
    case "running":
      return "border-sky-500/40 bg-sky-500/10 text-sky-700 dark:text-sky-300";
    case "danger":
      return "border-destructive/40 bg-destructive/10 text-destructive";
    case "muted":
      return "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300";
    default:
      return "border-border bg-muted/60 text-muted-foreground";
  }
}

export function SrcReportPanel({ taskId, openPulse }: { taskId: string; openPulse: number }) {
  const [findings, setFindings] = React.useState<SrcEligibleFindingItem[]>([]);
  const [mcpSnapshot, setMcpSnapshot] = React.useState<SrcMCPStatus | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [loadError, setLoadError] = React.useState("");
  const [selectedId, setSelectedId] = React.useState<number | null>(null);

  const [promptOpen, setPromptOpen] = React.useState(false);
  const [promptTarget, setPromptTarget] = React.useState<SrcEligibleFindingItem | null>(null);
  const [mcpCheck, setMcpCheck] = React.useState<SrcMCPStatus | null>(null);
  const [checkingMCP, setCheckingMCP] = React.useState(false);
  const [mcpCheckError, setMcpCheckError] = React.useState("");
  const [chosenMCP, setChosenMCP] = React.useState("");
  const [notes, setNotes] = React.useState("");
  const [submitting, setSubmitting] = React.useState(false);

  const [copied, setCopied] = React.useState(false);
  const [downloading, setDownloading] = React.useState<"md" | "docx" | "zip" | null>(null);

  const selectedIdRef = React.useRef<number | null>(null);
  selectedIdRef.current = selectedId;
  const autoPromptedRef = React.useRef<Set<number>>(new Set());
  const probeControllerRef = React.useRef<AbortController | null>(null);

  const runMCPProbe = React.useCallback(
    async (preferred = "") => {
      probeControllerRef.current?.abort();
      const ctrl = new AbortController();
      probeControllerRef.current = ctrl;
      setCheckingMCP(true);
      setMcpCheckError("");
      try {
        const res = await api.checkTaskSrcReportMCP(taskId, preferred, ctrl.signal);
        if (ctrl.signal.aborted) return;
        setMcpCheck(res);
        setMcpSnapshot(res);
        setChosenMCP((prev) => {
          const validServers = (res.servers ?? []).filter((s) => s.enabled && s.reachable !== false);
          if (prev && validServers.some((s) => s.name === prev)) return prev;
          return res.active_server || validServers[0]?.name || "";
        });
      } catch (e) {
        if (!ctrl.signal.aborted) {
          setMcpCheckError(e instanceof Error ? e.message : "MCP 连通性检测失败");
          setMcpCheck(null);
        }
      } finally {
        if (!ctrl.signal.aborted) setCheckingMCP(false);
      }
    },
    [taskId],
  );

  const openGenerateDialog = React.useCallback(
    (item: SrcEligibleFindingItem) => {
      setPromptTarget(item);
      setNotes(item.latest_report?.notes ?? "");
      setPromptOpen(true);
      void runMCPProbe();
    },
    [runMCPProbe],
  );

  const fetchState = React.useCallback(
    (isActive: () => boolean = () => true, initial = false) => {
      if (initial) {
        setLoading(true);
        setLoadError("");
      }
      return api
        .taskSrcReports(taskId)
        .then((res) => {
          if (!isActive()) return;
          const nextList = res.findings ?? [];
          setFindings(nextList);
          setMcpSnapshot(res.mcp_status);
          setLoadError("");
          const curId = selectedIdRef.current;
          const nextSelectedId =
            curId !== null && nextList.some((f) => f.finding_id === curId) ? curId : pickInitialSrcFindingId(nextList);
          setSelectedId(nextSelectedId);
          const picked = nextList.find((f) => f.finding_id === nextSelectedId);
          if (initial && shouldAutoPromptSrcGenerate(picked, autoPromptedRef.current) && picked) {
            autoPromptedRef.current.add(picked.finding_id);
            openGenerateDialog(picked);
          }
        })
        .catch((e) => {
          if (!isActive()) return;
          if (initial) {
            setLoadError(e instanceof Error ? e.message : "加载 SRC 报告状态失败");
          }
        })
        .finally(() => {
          if (initial && isActive()) setLoading(false);
        });
    },
    [openGenerateDialog, taskId],
  );

  // Trigger read-only status load + initial prompt when entering or re-clicking the SRC 报告 tab.
  // biome-ignore lint/correctness/useExhaustiveDependencies: openPulse is an intentional tab-click trigger.
  React.useEffect(() => {
    let active = true;
    autoPromptedRef.current.clear();
    void fetchState(() => active, true);
    return () => {
      active = false;
      probeControllerRef.current?.abort();
    };
  }, [fetchState, openPulse]);

  const anyActive = hasActiveSrcGeneration(findings);

  usePolling(
    (active) => {
      if (!anyActive) return;
      return fetchState(active, false);
    },
    anyActive ? 2000 : -1,
    [taskId, anyActive],
  );

  const selectedFinding = findings.find((f) => f.finding_id === selectedId) ?? null;
  const latestReport = selectedFinding?.latest_report ?? null;
  const isCompleted = latestReport?.status === "completed" && Boolean(latestReport.report_md);
  const isGenerating = latestReport?.status === "pending" || latestReport?.status === "running";
  const canConfirm = canConfirmSrcGeneration(mcpCheck, checkingMCP, submitting);

  async function confirmGenerate() {
    if (!promptTarget || !canConfirm) return;
    setSubmitting(true);
    try {
      const res = await api.generateTaskFindingSrcReport(taskId, promptTarget.finding_id, {
        mcp_server: chosenMCP || undefined,
        notes: notes.trim() || undefined,
      });
      setPromptOpen(false);
      toast.success(res.created ? "已启动专属工具与 Agent 生成 SRC 报告" : "该漏洞已在生成队列中");
      await fetchState(() => true, false);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "启动生成失败");
      void runMCPProbe(chosenMCP);
    } finally {
      setSubmitting(false);
    }
  }

  async function copyMD() {
    if (!latestReport?.report_md) return;
    const ok = await copyText(latestReport.report_md);
    if (ok) {
      setCopied(true);
      toast.success("已复制 SRC 报告 Markdown");
      setTimeout(() => setCopied(false), 1500);
    } else {
      toast.error("复制失败，请手动选择复制");
    }
  }

  async function exportReport(format: "md" | "docx" | "zip") {
    if (!selectedFinding || !isCompleted) return;
    setDownloading(format);
    try {
      await api.downloadTaskFindingSrcReport(taskId, selectedFinding.finding_id, selectedFinding.title, format);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "导出失败");
    } finally {
      setDownloading(null);
    }
  }

  const readyServers = (mcpCheck?.servers ?? []).filter((s) => s.enabled && s.reachable !== false);

  return (
    <div className="space-y-4">
      <Card>
        <CardHeader className="flex-row flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <CardTitle className="flex items-center gap-2 text-sm">
              <FileTextIcon className="size-4" /> SRC 报告（逐洞标准版式 · 含 MCP 流量截图）
            </CardTitle>
            {mcpSnapshot && (
              <Badge
                variant="outline"
                className={cn(
                  "text-[11px]",
                  mcpSnapshot.ready
                    ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                    : "border-amber-500/40 bg-amber-500/10 text-amber-700 dark:text-amber-300",
                )}
              >
                {mcpSnapshot.ready
                  ? `流量 MCP 就绪：${mcpSnapshot.active_server}`
                  : mcpSnapshot.missing_mcp
                    ? "缺少 Burp / Yakit MCP"
                    : "MCP 待连通检查"}
              </Badge>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {selectedFinding && isCompleted && (
              <>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => void exportReport("md")}
                  disabled={downloading !== null}
                >
                  <FileDownIcon /> {downloading === "md" ? "导出中…" : "Markdown"}
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => void exportReport("docx")}
                  disabled={downloading !== null}
                >
                  <FileDownIcon /> {downloading === "docx" ? "导出中…" : "DOCX"}
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => void exportReport("zip")}
                  disabled={downloading !== null}
                >
                  <FileArchiveIcon /> {downloading === "zip" ? "打包中…" : "ZIP(含截图)"}
                </Button>
                <Button size="sm" variant="outline" onClick={() => void copyMD()}>
                  {copied ? <CheckIcon /> : <CopyIcon />} 复制
                </Button>
              </>
            )}
            {selectedFinding && !isGenerating && (
              <Button size="sm" onClick={() => openGenerateDialog(selectedFinding)}>
                <SparklesIcon /> {isCompleted ? "重新生成" : "生成 SRC 报告"}
              </Button>
            )}
          </div>
        </CardHeader>

        <CardContent>
          {loading ? (
            <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed py-16 text-muted-foreground text-sm">
              <Spinner /> 加载已确认漏洞与 SRC 报告状态…
            </div>
          ) : loadError ? (
            <div className="flex flex-col items-center justify-center gap-3 rounded-md border border-destructive/40 border-dashed py-14 text-sm">
              <AlertTriangleIcon className="size-7 text-destructive/80" />
              <span className="text-muted-foreground">{loadError}</span>
              <Button size="sm" variant="outline" onClick={() => void fetchState(() => true, true)}>
                重试
              </Button>
            </div>
          ) : findings.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-3 rounded-md border border-dashed py-14 text-center text-sm">
              <ShieldAlertIcon className="size-8 text-muted-foreground/60" />
              <div className="space-y-1">
                <p className="font-medium">当前任务暂无已确认的漏洞</p>
                <p className="text-muted-foreground text-xs">
                  仅高置信度或已人工/复测确认的漏洞可生成标准 SRC 报告；生成前需先启用 Burp Suite MCP 或 Yakit MCP。
                </p>
                {mcpSnapshot && !mcpSnapshot.ready && (
                  <p className="pt-1 text-amber-700 text-xs dark:text-amber-300">{mcpSnapshot.message}</p>
                )}
              </div>
              {mcpSnapshot && !mcpSnapshot.ready && (
                <Button asChild size="sm" variant="outline">
                  <Link href="/system/mcp?open=catalog">前往配置 Burp / Yakit MCP</Link>
                </Button>
              )}
            </div>
          ) : (
            <div className="grid gap-4 lg:grid-cols-[290px_minmax(0,1fr)]">
              {/* Left: confirmed findings list */}
              <div className="flex max-h-[65vh] flex-col gap-1.5 overflow-y-auto rounded-md border bg-muted/15 p-2">
                <div className="px-1.5 py-1 font-medium text-muted-foreground text-xs">
                  已确认漏洞（{findings.length}）
                </div>
                {findings.map((f) => {
                  const st = srcReportStatusMeta(f.latest_report);
                  const active = f.finding_id === selectedFinding?.finding_id;
                  return (
                    <button
                      key={f.finding_id}
                      type="button"
                      onClick={() => setSelectedId(f.finding_id)}
                      className={cn(
                        "flex flex-col gap-1.5 rounded-md border p-2.5 text-left transition-colors",
                        active ? "border-primary/60 bg-background shadow-xs" : "border-transparent hover:bg-muted/50",
                      )}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <StatusBadge domain="severity" value={f.severity} dot />
                        <span
                          className={cn(
                            "rounded-full border px-2 py-0.5 font-medium text-[10px]",
                            reportToneClass(st.tone),
                          )}
                        >
                          {st.label}
                        </span>
                      </div>
                      <div className="line-clamp-2 font-medium text-xs leading-snug">{f.title}</div>
                      {f.target && (
                        <div className="truncate font-mono text-[11px] text-muted-foreground">{f.target}</div>
                      )}
                    </button>
                  );
                })}
              </div>

              {/* Right: selected finding SRC report viewer */}
              <div className="min-w-0">
                {!selectedFinding ? null : isGenerating ? (
                  <div className="flex flex-col items-center justify-center gap-3 rounded-md border border-sky-500/40 border-dashed bg-sky-500/5 py-16 text-center text-sm">
                    <Spinner className="size-6 text-sky-600" />
                    <div className="space-y-1">
                      <p className="font-medium">正在生成 SRC 报告…</p>
                      <p className="text-muted-foreground text-xs">
                        专属 Agent 正在通过 {latestReport?.mcp_server || "Burp/Yakit"} MCP
                        检索请求流量、截取数据包图片并整理报告格式。
                      </p>
                    </div>
                    {latestReport?.conversation_id && (
                      <Button asChild size="sm" variant="outline">
                        <Link href={`/chat?c=${latestReport.conversation_id}`}>
                          <ExternalLinkIcon /> 查看执行会话 #{latestReport.conversation_id}
                        </Link>
                      </Button>
                    )}
                  </div>
                ) : isCompleted ? (
                  <div className="space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-muted/25 px-3 py-2 text-xs text-muted-foreground">
                      <div className="flex flex-wrap items-center gap-3">
                        <span className="flex items-center gap-1 text-emerald-600 dark:text-emerald-400">
                          <CheckCircle2Icon className="size-3.5" /> 已生成
                        </span>
                        <span>流量来源 MCP：{latestReport.mcp_server || "—"}</span>
                        <span className="flex items-center gap-1">
                          <CameraIcon className="size-3.5" /> 截图 {latestReport.screenshots?.length ?? 0} 张
                        </span>
                      </div>
                      {latestReport.conversation_id && (
                        <Link
                          href={`/chat?c=${latestReport.conversation_id}`}
                          className="inline-flex items-center gap-1 hover:text-primary"
                        >
                          查看会话 <ExternalLinkIcon className="size-3" />
                        </Link>
                      )}
                    </div>
                    <div className="max-h-[60vh] overflow-auto rounded-md border bg-muted/20 p-4">
                      <Markdown text={latestReport.report_md} />
                    </div>
                  </div>
                ) : latestReport && (latestReport.status === "failed" || latestReport.status === "stopped") ? (
                  <div className="flex flex-col items-center justify-center gap-3 rounded-md border border-destructive/40 border-dashed bg-destructive/5 py-14 text-center text-sm">
                    <AlertTriangleIcon className="size-7 text-destructive" />
                    <div className="max-w-lg space-y-1 px-4">
                      <p className="font-medium">
                        {latestReport.status === "stopped" ? "SRC 报告生成已中断" : "SRC 报告生成失败"}
                      </p>
                      <p className="text-muted-foreground text-xs">
                        {latestReport.error || "请检查 MCP 连通性与 Agent 配置后重试"}
                      </p>
                    </div>
                    <div className="flex gap-2">
                      {latestReport.conversation_id && (
                        <Button asChild size="sm" variant="outline">
                          <Link href={`/chat?c=${latestReport.conversation_id}`}>查看会话日志</Link>
                        </Button>
                      )}
                      <Button size="sm" onClick={() => openGenerateDialog(selectedFinding)}>
                        <SparklesIcon /> 重新生成
                      </Button>
                    </div>
                  </div>
                ) : (
                  <div className="flex flex-col items-center justify-center gap-3 rounded-md border border-dashed py-16 text-center text-sm">
                    <CameraIcon className="size-8 text-muted-foreground/50" />
                    <div className="max-w-md space-y-1 px-4">
                      <p className="font-medium">尚未生成该漏洞的 SRC 报告（默认不自动生成）</p>
                      <p className="text-muted-foreground text-xs">
                        点击下方「生成 SRC 报告」后，将校验 Burp Suite / Yakit MCP 是否就绪并调用专属工具检索 POST/HTTP
                        流量截图，生成标准 SRC 报告。
                      </p>
                    </div>
                    <Button size="sm" onClick={() => openGenerateDialog(selectedFinding)}>
                      <SparklesIcon /> 生成 SRC 报告
                    </Button>
                  </div>
                )}
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      {/* SRC Report generation prompt + strict Burp/Yakit MCP check modal */}
      <Dialog open={promptOpen} onOpenChange={(open) => !submitting && setPromptOpen(open)}>
        <DialogContent className="sm:max-w-xl">
          <DialogHeader>
            <DialogTitle>生成 SRC 报告</DialogTitle>
            <DialogDescription>
              {promptTarget
                ? `目标漏洞：#${promptTarget.finding_id} ${promptTarget.title}`
                : "使用专属工具基于 Burp / Yakit MCP 流量与截图生成 SRC 报告。"}
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 text-sm">
            {checkingMCP ? (
              <div className="flex items-center gap-2 rounded-md border bg-muted/30 p-3 text-muted-foreground text-xs">
                <Spinner /> 正在检测 Burp Suite MCP / Yakit MCP 连通性…
              </div>
            ) : mcpCheckError ? (
              <div className="rounded-md border border-destructive/40 bg-destructive/5 p-3 text-destructive text-xs">
                {mcpCheckError}
              </div>
            ) : mcpCheck ? (
              <div
                className={cn(
                  "space-y-2 rounded-md border p-3 text-xs",
                  mcpCheck.ready ? "border-emerald-500/40 bg-emerald-500/5" : "border-destructive/40 bg-destructive/5",
                )}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-medium">
                    {mcpCheck.ready ? "MCP 流量源已就绪" : "缺少或未连通 Burp / Yakit MCP（无法生成 SRC 报告）"}
                  </span>
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-7 px-2 text-xs"
                    onClick={() => void runMCPProbe(chosenMCP)}
                    disabled={checkingMCP}
                  >
                    <RefreshCwIcon className="size-3" /> 重新检测
                  </Button>
                </div>
                <p className="text-muted-foreground leading-relaxed">{mcpCheck.message}</p>
                {mcpCheck.hint && <p className="text-amber-700 dark:text-amber-300 leading-relaxed">{mcpCheck.hint}</p>}
                {mcpCheck.servers?.length > 0 && (
                  <div className="space-y-1 pt-1">
                    {mcpCheck.servers.map((srv) => (
                      <div key={srv.id} className="flex flex-col rounded border bg-background/80 px-2.5 py-1.5">
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono font-medium">
                            {srv.name}（{srv.provider} · {srv.transport}）
                          </span>
                          <span
                            className={cn(
                              "text-[11px]",
                              !srv.enabled || srv.reachable === false
                                ? "text-destructive"
                                : "text-emerald-600 dark:text-emerald-400",
                            )}
                          >
                            {!srv.enabled ? "已禁用" : srv.reachable ? "已连通" : "未连通"}
                          </span>
                        </div>
                        {srv.error && <span className="mt-0.5 text-[11px] text-destructive">{srv.error}</span>}
                        {srv.hint && <span className="mt-0.5 text-[11px] text-muted-foreground">{srv.hint}</span>}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            ) : null}

            {canConfirm && (
              <>
                {readyServers.length > 0 && (
                  <div className="grid gap-1.5">
                    <Label htmlFor="src-mcp-select" className="text-xs">
                      流量检索 MCP 服务器
                    </Label>
                    <Select value={chosenMCP} onValueChange={setChosenMCP}>
                      <SelectTrigger id="src-mcp-select">
                        <SelectValue placeholder="选择 Burp / Yakit MCP" />
                      </SelectTrigger>
                      <SelectContent>
                        {readyServers.map((s) => (
                          <SelectItem key={s.name} value={s.name}>
                            {s.name}（{s.provider.toUpperCase()} · {s.transport}）
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                )}

                <div className="rounded-md border bg-muted/20 p-3 text-muted-foreground text-xs leading-relaxed">
                  确认后将调用专属 `src_reporter` Agent 与截图工具：
                  <br />
                  1. 读取漏洞证据并从 {chosenMCP || "Burp / Yakit"} MCP 提取真实 HTTP 请求（含 POST 包）与响应；
                  <br />
                  2. 直接生成流量数据包截图并落盘；
                  <br />
                  3. 输出含「漏洞描述 / 漏洞复现 / 修复方案」的标准 SRC 报告。
                </div>

                <div className="grid gap-1.5">
                  <Label htmlFor="src-notes" className="text-xs">
                    补充检索线索或复现备注（可选）
                  </Label>
                  <Textarea
                    id="src-notes"
                    rows={3}
                    value={notes}
                    onChange={(e) => setNotes(e.target.value)}
                    placeholder="例如：优先抓取 POST /proxy/demo/aigc/proxyVoiceprint 请求包及 DNSLog 响应截图"
                    maxLength={4000}
                    disabled={submitting}
                  />
                </div>
              </>
            )}
          </div>

          <DialogFooter className="flex-wrap gap-2">
            {!checkingMCP && mcpCheck && !mcpCheck.ready && (
              <Button asChild variant="outline">
                <Link href="/system/mcp?open=catalog">
                  <ExternalLinkIcon /> 前往添加 / 启用 Burp / Yakit MCP
                </Link>
              </Button>
            )}
            <Button variant="outline" onClick={() => setPromptOpen(false)} disabled={submitting}>
              取消
            </Button>
            {canConfirm && (
              <Button onClick={() => void confirmGenerate()} disabled={submitting}>
                {submitting ? "启动中…" : "确认生成"}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
