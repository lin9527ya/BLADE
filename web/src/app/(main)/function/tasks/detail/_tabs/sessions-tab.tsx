"use client";

import * as React from "react";

import Link from "next/link";

import {
  ArrowUpIcon,
  ChevronDownIcon,
  CircleXIcon,
  ClockIcon,
  FileJsonIcon,
  FileTextIcon,
  GitBranchIcon,
  Loader2Icon,
  PaperclipIcon,
  PlusIcon,
  RotateCcwIcon,
  RotateCwIcon,
  SearchIcon,
  SquareIcon,
  Trash2Icon,
  WifiOffIcon,
  XIcon,
} from "lucide-react";
import { toast } from "sonner";

import { ApprovalExecutionFocus } from "@/components/approval-execution-focus";
import { HumanImageReview } from "@/components/human-image-review";
import { MentionTextarea } from "@/components/mention-textarea";
import { SideQuestionButton, SideQuestionWorkspace } from "@/components/side-question-workspace";
import { TodoPopover } from "@/components/todo-popover";
import { Transcript } from "@/components/transcript";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { InputGroup, InputGroupAddon, InputGroupButton } from "@/components/ui/input-group";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { shouldSubmitOnKey } from "@/lib/chat-send-mode";
import { MOCK } from "@/lib/mock/enabled";
import { isBtwCommand } from "@/lib/side-questions";
import { cn } from "@/lib/utils";

import {
  fmtBytes,
  fmtDuration,
  isResumableWorkerStatus,
  keyForSession,
  MAX_WORKER_MESSAGE_CHARS,
  resolutionLabel,
  roleMeta,
  sessionWorkerNo,
  TokenMetrics,
  workerMessageCharCount,
} from "./_components/session-helpers";
import { SessionItem, WorkerAssetBadge } from "./_components/session-items";
import { useSessionsState } from "./_components/use-sessions-state";

function mainComposerCopy(
  mainBusy: boolean,
  mainSteerBlocked: boolean,
  mainRunningSeg: number | null,
  activeSeg: number,
  isBtw: boolean,
): { hint: string | null; placeholder: string; submitLabel: string } {
  if (!mainBusy) {
    return {
      hint: null,
      placeholder: "给主 Agent 发消息，@ 引用漏洞、资产等…",
      submitLabel: "发送消息",
    };
  }
  const submitLabel = isBtw ? "发送旁路问题" : "发送实时引导指令给运行中的主 Agent";
  if (mainSteerBlocked) {
    const hint =
      mainRunningSeg !== null && mainRunningSeg !== activeSeg
        ? `主 Agent 会话 #${mainRunningSeg} 正在运行中：请切回该会话引导或等待当前执行完成`
        : "主 Agent 正在处理当前请求，暂不支持本条引导，请等待完成或点击停止";
    return {
      hint,
      placeholder: "当前会话暂不可实时引导，可切回运行中会话或输入 /btw 提问…",
      submitLabel,
    };
  }
  return {
    hint: "主 Agent 正在运行：发送指令将在下一步动作前或本轮收束前介入引导（/btw 仅旁路提问）",
    placeholder: "主 Agent 正在运行，输入指令实时引导方向，@ 引用记录，/btw 提问…",
    submitLabel,
  };
}

// resolutionLabel names the LLM a session runs on. The badge shows this alone and
// keeps the model id in its tooltip. Env-backed configs can arrive without a name,
// so fall back to the model id rather than rendering an empty badge.

function isWorkerIssueStatus(st?: string): boolean {
  return st === "blocked" || st === "exhausted" || st === "stopped" || st === "no_output" || st === "paused";
}

function isWorkerDoneStatus(st?: string): boolean {
  return st === "done" || st === "negative" || st === "race_lost";
}

export function SessionsTab({
  taskId,
  pendingInterceptsCount,
  isTerminal = false,
}: {
  taskId: string;
  pendingInterceptsCount?: number;
  isTerminal?: boolean;
}) {
  const {
    approvalFocus,
    setActiveId,
    activeId,
    creatingMain,
    confirmNewMain,
    setConfirmNewMain,
    deleteMainSeg,
    setDeleteMainSeg,
    deletingMainSeg,
    confirmResetPlanner,
    setConfirmResetPlanner,
    resettingPlanner,
    clearPlannerTodos,
    setClearPlannerTodos,
    listOpen,
    setListOpen,
    store,
    loadingOlderIntents,
    input,
    setInput,
    sending,
    stopping,
    controllingIntent,
    cancelIntent,
    setCancelIntent,
    cancelReason,
    setCancelReason,
    deleteMode,
    setDeleteMode,
    workerMessage,
    setWorkerMessage,
    setWorkerMessageRequestId,
    workerMessageSending,
    attachments,
    setAttachments,
    uploading,
    fileInputRef,
    controlWorker,
    sseLive,
    liveTaskTokens,
    taskCost,
    sessionCost,
    retrySession,
    loadOlderIntents,
    intentsHasMore,
    sessionMeta,
    hasPendingForSession,
    grouped,
    active,
    side,
    isMain,
    isPlanner,
    activeKey,
    activeState,
    mainBusy,
    mainRunningSeg,
    mainSteerBlocked,
    plannerBusy,
    activeDisplayTitle,
    hiddenUnread,
    focusHistory,
    activity,
    latestTodoSeq,
    activeTokens,
    tokenTotal,
    runDuration,
    contentRef,
    stop,
    send,
    plannerMessage,
    setPlannerMessage,
    plannerSending,
    plannerStopping,
    sendPlannerChat,
    stopPlanner,
    resetPlannerContext,
    sendWorkerChat,
    mainLoaded,
    sendMode,
    showLoader,
    activeResolution,
    activeAssets,
    pickFiles,
    createMainSession,
    deleteMainSession,
  } = useSessionsState(taskId, pendingInterceptsCount, isTerminal);

  const mainCopy = mainComposerCopy(mainBusy, mainSteerBlocked, mainRunningSeg, active.seg ?? 0, isBtwCommand(input));

  // P2：左侧 Worker 会话快速搜索与状态筛选（长任务数十条意图时快速定位活跃/异常 Worker）。
  const [workerSearch, setWorkerSearch] = React.useState("");
  const [workerFilter, setWorkerFilter] = React.useState<"all" | "running" | "issue" | "done">("all");
  const workerFilterCounts = React.useMemo(() => {
    let runningN = 0;
    let issueN = 0;
    let doneN = 0;
    for (const w of grouped.worker) {
      if (w.status === "running" || w.live) runningN++;
      else if (isWorkerIssueStatus(w.status)) issueN++;
      else if (isWorkerDoneStatus(w.status)) doneN++;
    }
    return { all: grouped.worker.length, running: runningN, issue: issueN, done: doneN };
  }, [grouped.worker]);
  const filteredWorkers = React.useMemo(() => {
    const q = workerSearch.trim().toLowerCase();
    return grouped.worker.filter((w) => {
      if (workerFilter === "running" && !(w.status === "running" || w.live)) return false;
      if (workerFilter === "issue" && !isWorkerIssueStatus(w.status)) return false;
      if (workerFilter === "done" && !isWorkerDoneStatus(w.status)) return false;
      if (!q) return true;
      const meta = sessionMeta.get(w.intent_id ?? "");
      const title = (meta?.title ?? w.title ?? "").toLowerCase();
      const num = String(sessionWorkerNo(w));
      return title.includes(q) || num.includes(q) || (w.intent_id ?? "").toLowerCase().includes(q);
    });
  }, [grouped.worker, workerFilter, workerSearch, sessionMeta]);

  // 会话导出：把当前已加载的会话（Markdown 可读版 / JSON 原样）落盘。
  // 用当前页的 activity，而不是再向后端要一份——所见即所得，也不会把未加载的更早历史
  // 悄悄漏掉而不自知（页面上本来就有"更早历史"提示）。
  const exportSession = (format: "md" | "json") => {
    const rows = activity ?? [];
    if (rows.length === 0) {
      toast.info("当前会话还没有可导出的活动");
      return;
    }
    const title = activeDisplayTitle || active.title || `session-${active.id}`;
    const safe = title.replace(/[\\/:*?"<>|]+/g, "_").slice(0, 60) || "session";
    let content = "";
    let mime = "";
    if (format === "json") {
      content = JSON.stringify(
        {
          task_id: taskId,
          session: title,
          state: activeState?.hasMore ? "partial" : "full",
          exported_at: new Date().toISOString(),
          items: rows,
        },
        null,
        2,
      );
      mime = "application/json";
    } else {
      const lines: string[] = [
        `# ${title}`,
        "",
        `- 任务：${taskId}`,
        `- 导出时间：${new Date().toLocaleString("zh-CN", { hour12: false })}`,
        activeState?.hasMore ? "- 注意：只导出了当前已加载的一段，更早历史未包含" : "- 范围：当前会话已加载的全部活动",
        "",
      ];
      for (const a of rows) {
        lines.push(`## [${a.ts}] ${a.kind}${a.tool ? ` · ${a.tool}` : ""}`);
        lines.push("");
        if (a.summary) lines.push(a.summary);
        if (a.detail) {
          lines.push("", "```text", a.detail, "```");
        }
        lines.push("");
      }
      content = lines.join("\n");
      mime = "text/markdown; charset=utf-8";
    }
    const url = URL.createObjectURL(new Blob([content], { type: mime }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `${safe}.${format}`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
    toast.success(format === "json" ? "已导出会话 JSON" : "已导出会话 Markdown");
  };

  return (
    <TooltipProvider delayDuration={300}>
      {/* 高度预留：页面头部（标题行 + 目标 + Tabs ≈ 7.5rem）+ 内容内边距。手机端 p-4、
        桌面端 lg:p-6，且桌面还要留出滚动余量，所以两档分别预留 10rem / 13rem —— 手机端
        沿用 13rem 会白白吃掉 3rem 的记录高度。 */}
      <div
        className={cn(
          "grid h-[calc(100svh-10rem)] min-h-0 grid-cols-1 gap-4",
          listOpen ? "grid-rows-[minmax(0,40svh)_minmax(0,1fr)]" : "grid-rows-[auto_minmax(0,1fr)]",
          "lg:h-[calc(100svh-13rem)] lg:grid-cols-[18rem_1fr] lg:grid-rows-[minmax(0,1fr)]",
        )}
      >
        {/* Left: session list */}
        <div className="flex min-h-0 flex-col overflow-hidden rounded-lg border bg-card">
          <div className="border-b px-3 py-2">
            <div className="flex items-center justify-between gap-2">
              <button
                type="button"
                onClick={() => setListOpen((open) => !open)}
                aria-expanded={listOpen}
                aria-controls="session-list-panel"
                className="flex min-w-0 flex-1 items-center gap-1 text-left font-medium text-muted-foreground text-xs lg:pointer-events-none"
              >
                <ChevronDownIcon
                  className={cn("size-3.5 shrink-0 transition-transform lg:hidden", !listOpen && "-rotate-90")}
                />
                <span className="shrink-0">会话列表</span>
                {!listOpen && (
                  <>
                    <span className="min-w-0 truncate text-foreground lg:hidden" title={activeDisplayTitle}>
                      · {activeDisplayTitle}
                    </span>
                    {hiddenUnread > 0 && (
                      <span className="inline-flex min-w-4 shrink-0 items-center justify-center rounded-full bg-blue-500/15 px-1 font-medium text-[10px] text-blue-600 tabular-nums lg:hidden dark:text-blue-400">
                        {hiddenUnread > 99 ? "99+" : hiddenUnread}
                      </span>
                    )}
                  </>
                )}
              </button>
              {!MOCK && (
                <span
                  className={cn(
                    "inline-flex items-center gap-1 text-[10px]",
                    sseLive ? "text-emerald-500" : "text-amber-500",
                  )}
                  title={sseLive ? "实时连接正常" : "实时连接中断，正在自动重连（历史仍可见）"}
                >
                  {sseLive ? (
                    <>
                      <span className="size-1 animate-pulse rounded-full bg-emerald-500" />
                      实时
                    </>
                  ) : (
                    <>
                      <WifiOffIcon className="size-3" />
                      重连中
                    </>
                  )}
                </span>
              )}
            </div>
            {liveTaskTokens && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <div className="mt-2 flex min-w-0 flex-wrap items-center gap-1 text-muted-foreground text-xs">
                    <span>任务总计</span>
                    <span>·</span>
                    <TokenMetrics
                      input={liveTaskTokens.input_tokens}
                      cache={liveTaskTokens.cache_read_tokens}
                      output={liveTaskTokens.output_tokens}
                      cost={taskCost}
                    />
                  </div>
                </TooltipTrigger>
                <TooltipContent>
                  输入 {liveTaskTokens.input_tokens.toLocaleString()} · 输出{" "}
                  {liveTaskTokens.output_tokens.toLocaleString()} · 缓存读取{" "}
                  {liveTaskTokens.cache_read_tokens.toLocaleString()} · 缓存写入{" "}
                  {liveTaskTokens.cache_write_tokens.toLocaleString()} · 成本 {taskCost.text}
                </TooltipContent>
              </Tooltip>
            )}
          </div>
          <ScrollArea
            id="session-list-panel"
            type="auto"
            className={cn(
              "[&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 flex-1",
              !listOpen && "max-lg:hidden",
            )}
          >
            <div className="flex w-full flex-col gap-3 p-2">
              {(["mainagent", "planner", "verifier", "system", "worker"] as const).map((role) => {
                const items = grouped[role];
                if (!items.length) return null;
                const Meta = roleMeta[role];
                return (
                  <div key={role} className="flex flex-col gap-0.5">
                    <div className="flex items-center gap-1.5 px-2 py-1 font-medium text-muted-foreground text-xs">
                      <Meta.icon className="size-3.5" />
                      {Meta.label}
                      {role === "mainagent" && (
                        <button
                          type="button"
                          onClick={() => setConfirmNewMain(true)}
                          disabled={creatingMain}
                          title="新建主 Agent 会话（清空上下文，任务状态保留）"
                          aria-label="新建主 Agent 会话"
                          className="ml-auto flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-muted-foreground hover:bg-accent/60 hover:text-foreground disabled:opacity-50"
                        >
                          {creatingMain ? (
                            <Loader2Icon className="size-3.5 animate-spin" />
                          ) : (
                            <PlusIcon className="size-3.5" />
                          )}
                          新建
                        </button>
                      )}
                      {role === "planner" && (
                        <button
                          type="button"
                          onClick={() => setConfirmResetPlanner(true)}
                          disabled={resettingPlanner}
                          title="清空 Planner 上下文记忆，以干净上下文继续规划（探索图谱与任务状态保留）"
                          aria-label="清空 Planner 上下文"
                          className="ml-auto flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-muted-foreground hover:bg-accent/60 hover:text-foreground disabled:opacity-50"
                        >
                          {resettingPlanner ? (
                            <Loader2Icon className="size-3.5 animate-spin" />
                          ) : (
                            <RotateCcwIcon className="size-3.5" />
                          )}
                          清空
                        </button>
                      )}
                    </div>
                    {role === "worker" && grouped.worker.length > 0 && (
                      <div className="mb-1.5 flex flex-col gap-1.5 px-1">
                        <div className="relative">
                          <SearchIcon className="pointer-events-none absolute top-1/2 left-2 size-3 -translate-y-1/2 text-muted-foreground" />
                          <Input
                            value={workerSearch}
                            onChange={(e) => setWorkerSearch(e.target.value)}
                            placeholder="搜 Worker #id / 摘要"
                            aria-label="搜索 Worker 会话"
                            className="h-7 pr-6 pl-6 text-xs"
                          />
                          {workerSearch && (
                            <button
                              type="button"
                              onClick={() => setWorkerSearch("")}
                              aria-label="清空搜索"
                              className="absolute top-1/2 right-1.5 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                            >
                              <XIcon className="size-3" />
                            </button>
                          )}
                        </div>
                        <div className="flex flex-wrap items-center gap-1">
                          {(
                            [
                              { key: "all", label: "全部", n: workerFilterCounts.all },
                              { key: "running", label: "运行中", n: workerFilterCounts.running },
                              { key: "issue", label: "异常", n: workerFilterCounts.issue },
                              { key: "done", label: "已完成", n: workerFilterCounts.done },
                            ] as const
                          ).map((chip) => (
                            <button
                              key={chip.key}
                              type="button"
                              onClick={() => setWorkerFilter(chip.key)}
                              aria-pressed={workerFilter === chip.key}
                              className={cn(
                                "rounded px-1.5 py-0.5 text-[10px] transition-colors",
                                workerFilter === chip.key
                                  ? "bg-primary text-primary-foreground"
                                  : "bg-muted/60 text-muted-foreground hover:bg-accent hover:text-foreground",
                              )}
                            >
                              {chip.label} {chip.n}
                            </button>
                          ))}
                        </div>
                      </div>
                    )}
                    {(role === "worker" ? filteredWorkers : items).map((s) => {
                      const meta = s.role === "worker" ? sessionMeta.get(s.intent_id ?? "") : undefined;
                      return (
                        <SessionItem
                          key={s.id}
                          s={s}
                          active={s.id === activeId}
                          displayTitle={meta?.title ?? s.title}
                          hasPending={hasPendingForSession(s)}
                          unread={store[keyForSession(s)]?.unread}
                          onClick={() => {
                            approvalFocus.close();
                            setActiveId(s.id);
                            setListOpen(false); // 手机端选完即收起，把高度还给会话记录
                            setWorkerMessage("");
                            setWorkerMessageRequestId("");
                          }}
                          controlling={
                            s.role === "mainagent"
                              ? deletingMainSeg === (s.seg ?? 0)
                              : controllingIntent === s.intent_id
                          }
                          deleted={meta?.deleted}
                          onCancel={() => {
                            if (s.role === "mainagent") {
                              if ((s.seg ?? 0) > 0) setDeleteMainSeg(s.seg ?? 0);
                              return;
                            }
                            setCancelIntent(s);
                          }}
                        />
                      );
                    })}
                    {role === "worker" && filteredWorkers.length === 0 && (
                      <div className="px-2 py-2 text-center text-muted-foreground text-xs">
                        无匹配的 Worker
                        {(workerSearch || workerFilter !== "all") && (
                          <button
                            type="button"
                            onClick={() => {
                              setWorkerSearch("");
                              setWorkerFilter("all");
                            }}
                            className="ml-1.5 text-primary underline underline-offset-2"
                          >
                            重置筛选
                          </button>
                        )}
                      </div>
                    )}
                    {role === "worker" && intentsHasMore && (
                      <button
                        type="button"
                        onClick={loadOlderIntents}
                        disabled={loadingOlderIntents}
                        className="mt-0.5 flex items-center justify-center gap-1 rounded-md px-2 py-1 text-muted-foreground text-xs hover:bg-accent/50"
                      >
                        {loadingOlderIntents ? (
                          <Loader2Icon className="size-3.5 animate-spin" />
                        ) : (
                          <RotateCwIcon className="size-3.5" />
                        )}
                        加载更早的 Worker
                      </button>
                    )}
                  </div>
                );
              })}
              {mainLoaded && !grouped.worker.length && (
                <div className="px-2 py-1 text-muted-foreground text-xs">暂无运行中的 Worker 会话。</div>
              )}
            </div>
          </ScrollArea>
        </div>

        {/* Right: transcript */}
        <SideQuestionWorkspace
          side={side}
          label={
            active.role === "worker" ? `Worker #${sessionWorkerNo(active)} · ${activeDisplayTitle}` : activeDisplayTitle
          }
        >
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-lg border bg-card">
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-2 sm:px-4 sm:py-2.5">
              {(() => {
                const isWorker = active.role === "worker";
                const meta = isWorker ? sessionMeta.get(active.intent_id ?? "") : undefined;
                const title = isWorker
                  ? `Worker #${sessionWorkerNo(active)} · ${meta?.title ?? active.title}`
                  : active.title;
                const titleEl = <span className="min-w-0 truncate font-medium text-sm">{title}</span>;
                return meta?.json ? (
                  <Tooltip>
                    <TooltipTrigger asChild>{titleEl}</TooltipTrigger>
                    <TooltipContent side="bottom" align="start" className="max-h-80 max-w-sm overflow-auto p-0">
                      <pre className="p-2 text-[10px] leading-relaxed">{JSON.stringify(meta.json, null, 2)}</pre>
                    </TooltipContent>
                  </Tooltip>
                ) : (
                  titleEl
                );
              })()}
              <SideQuestionButton side={side} />
              {active.role === "worker" && active.intent_id && (
                <Button
                  asChild
                  size="sm"
                  variant="ghost"
                  className="h-6 shrink-0 px-1.5"
                  title="在探索链路中定位该意图"
                >
                  <Link
                    href={`/function/tasks/detail?id=${encodeURIComponent(taskId)}&tab=graph&node=${encodeURIComponent(active.intent_id)}`}
                    aria-label="在探索链路中定位该意图"
                  >
                    <GitBranchIcon className="size-3.5" />
                  </Link>
                </Button>
              )}
              <Button
                size="sm"
                variant="ghost"
                className="h-6 shrink-0 px-1.5"
                title="导出当前会话为 Markdown"
                onClick={() => exportSession("md")}
              >
                <FileTextIcon className="size-3.5" />
              </Button>
              <Button
                size="sm"
                variant="ghost"
                className="h-6 shrink-0 px-1.5"
                title="导出当前会话为 JSON"
                onClick={() => exportSession("json")}
              >
                <FileJsonIcon className="size-3.5" />
              </Button>
              {activeResolution && (
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Badge
                      variant="outline"
                      className="max-w-28 shrink-0 font-normal"
                      aria-label={
                        activeResolution.available ? `当前配置：${resolutionLabel(activeResolution)}` : "模型不可用"
                      }
                    >
                      <span className="truncate">
                        {activeResolution.available ? resolutionLabel(activeResolution) : "模型不可用"}
                      </span>
                    </Badge>
                  </TooltipTrigger>
                  <TooltipContent side="bottom" className="max-w-xs [overflow-wrap:anywhere]">
                    {activeResolution.available
                      ? [resolutionLabel(activeResolution), activeResolution.model].filter(Boolean).join(" / ")
                      : activeResolution.reason || "没有可用的 LLM 配置"}
                  </TooltipContent>
                </Tooltip>
              )}
              {activeAssets && activeAssets.length > 0 && <WorkerAssetBadge assets={activeAssets} />}
              {active.inherited && active.source_task_id && (
                <Badge variant="outline">来源任务 #{active.source_task_id} · 只读历史</Badge>
              )}
              {active.live && (
                <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 font-medium text-[10px] text-blue-600 dark:text-blue-400">
                  <span className="size-1 animate-pulse rounded-full bg-blue-500" />
                  实时
                </span>
              )}
              {activeState?.hasMore && (
                <span className="text-[10px] text-muted-foreground" title="向上滚动加载更早历史">
                  ↑ 更早历史
                </span>
              )}
              <div className="ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-3 gap-y-1 text-muted-foreground text-xs max-sm:w-full max-sm:flex-wrap">
                {(tokenTotal.any || (!!sessionCost && sessionCost.text !== "—")) && (
                  <Tooltip>
                    {/* 手机端用短标签（入/缓/出）：长标签会把这一行撑成两行，进一步压缩记录区。 */}
                    <TooltipTrigger asChild>
                      <span className="inline-flex min-w-0 items-center">
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          cost={sessionCost}
                          labels="short"
                          className="sm:hidden"
                        />
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          cost={sessionCost}
                          labels="long"
                          className="max-sm:hidden"
                        />
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>
                      输入 {activeTokens.input_tokens.toLocaleString()} · 输出{" "}
                      {activeTokens.output_tokens.toLocaleString()} · 缓存读取{" "}
                      {activeTokens.cache_read_tokens.toLocaleString()} · 缓存写入{" "}
                      {activeTokens.cache_write_tokens.toLocaleString()}
                      {sessionCost ? ` · 成本 ${sessionCost.text}` : ""}
                    </TooltipContent>
                  </Tooltip>
                )}
                {runDuration != null && (
                  <span className="inline-flex items-center gap-1" title="运行时长（首步 → 末步）">
                    <ClockIcon className="size-3" />
                    {fmtDuration(runDuration)}
                  </span>
                )}
                {(isMain || isPlanner) && <span>可交互</span>}
              </div>
            </div>
            {(() => {
              const dm = active.role === "worker" ? sessionMeta.get(active.intent_id ?? "") : undefined;
              if (!dm?.deleted) return null;
              return (
                <div className="flex items-start gap-2 border-destructive/30 border-b bg-destructive/5 px-4 py-2.5 text-xs">
                  <Trash2Icon className="mt-0.5 size-3.5 shrink-0 text-destructive" />
                  <div className="min-w-0">
                    <span className="font-medium text-destructive">此意图已被用户删除</span>
                    <span className="text-muted-foreground">
                      （已停止执行，规划者已收到通知；意图与产出保留，可在下方查看历史）
                    </span>
                    {dm.deleteReason && (
                      <p className="mt-1 break-words text-foreground">
                        <span className="text-muted-foreground">删除原因：</span>
                        {dm.deleteReason}
                      </p>
                    )}
                  </div>
                </div>
              );
            })()}
            <ApprovalExecutionFocus
              focus={{
                ...approvalFocus,
                close: () => {
                  setActiveId(activeId);
                  approvalFocus.close();
                },
              }}
              history={focusHistory}
            />
            {/* Force Radix's internal viewport wrapper (display:table, sizes to content)
            to block so wide/unbreakable steps (long commands, code, URLs) can't blow
            out the width and defeat the truncation below — the transcript wraps to
            the panel instead of overflowing horizontally. */}
            <ScrollArea
              type="auto"
              className="[&_[data-slot=scroll-area-viewport]]:[overflow-anchor:none] [&_[data-slot=scroll-area-viewport]>div]:block! min-h-0 min-w-0 flex-1"
            >
              <div className="min-w-0 max-w-full p-4 [overflow-anchor:none]" ref={contentRef}>
                {activeState?.loadingMore && (
                  <div className="flex items-center justify-center gap-2 pb-2 text-muted-foreground text-xs">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    加载更早历史…
                  </div>
                )}
                {showLoader ? (
                  <div className="flex items-center gap-2 pl-9 text-muted-foreground text-xs">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    加载活动流…
                  </div>
                ) : activeState?.error ? (
                  <div className="flex items-center gap-2 pl-9 text-red-500 text-xs">
                    <CircleXIcon className="size-3.5" />
                    加载失败：{activeState.error}
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 px-2 text-xs"
                      onClick={() => retrySession(activeKey)}
                    >
                      重试
                    </Button>
                  </div>
                ) : activity.length ? (
                  <Transcript
                    activity={activity}
                    live={active.live}
                    taskId={taskId}
                    chat={isMain || isPlanner}
                    focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
                  />
                ) : (
                  <div className="pl-9 text-muted-foreground text-xs">
                    {isMain
                      ? "还没有对话。在下方给主 Agent 发消息，引导探索方向或介入流程。"
                      : isPlanner
                        ? "Planner 还没有规划记录，或在下方直接给 Planner 发消息开启沟通。"
                        : "暂无活动记录。"}
                  </div>
                )}
              </div>
            </ScrollArea>
            {isMain ? (
              <div className="border-t p-3">
                <HumanImageReview
                  key={activeResolution?.profile_id ?? "default"}
                  scope="task"
                  id={taskId}
                  attachments={attachments}
                />
                {attachments.length > 0 && (
                  <div className="mb-2 flex flex-wrap gap-1.5">
                    {attachments.map((a) => (
                      <div
                        key={a.path}
                        className="flex items-center gap-1.5 rounded-md border bg-muted/50 px-2 py-1 text-xs"
                        title={a.path}
                      >
                        <PaperclipIcon className="size-3 shrink-0 text-primary" />
                        <span className="max-w-[160px] truncate">{a.name}</span>
                        <span className="text-muted-foreground">{fmtBytes(a.size)}</span>
                        <button
                          type="button"
                          className="ml-0.5 text-muted-foreground hover:text-foreground"
                          onClick={() => setAttachments((p) => p.filter((x) => x.path !== a.path))}
                          title="移除"
                        >
                          <XIcon className="size-3" />
                        </button>
                      </div>
                    ))}
                  </div>
                )}
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(e) => void pickFiles(e.target.files)}
                />
                {mainCopy.hint && (
                  <div className="mb-2 flex items-center gap-2 text-muted-foreground text-xs">
                    <span className="min-w-0 flex-1 truncate">{mainCopy.hint}</span>
                  </div>
                )}
                <InputGroup className="min-h-9 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label="给主 Agent 发消息"
                    title="↑/↓ 翻阅已发送消息"
                    historyKey={`task:${taskId}:${active.id}`}
                    placeholder={mainCopy.placeholder}
                    value={input}
                    disabled={sending}
                    onValueChange={setInput}
                    onKeyDown={(e) => {
                      if (!shouldSubmitOnKey(e, sendMode)) return;
                      e.preventDefault();
                      send();
                    }}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <InputGroupButton
                      size="icon-xs"
                      variant="ghost"
                      onClick={() => fileInputRef.current?.click()}
                      disabled={mainBusy || uploading}
                      title="上传文件"
                      aria-label="上传文件"
                    >
                      {uploading ? <Loader2Icon className="animate-spin" /> : <PaperclipIcon />}
                    </InputGroupButton>
                    <div className="ml-auto flex items-center gap-1">
                      {mainBusy && (
                        <InputGroupButton
                          size="icon-xs"
                          variant="destructive"
                          onClick={stop}
                          disabled={stopping}
                          title="停止当前执行"
                          aria-label="停止当前执行"
                        >
                          {stopping ? <Loader2Icon className="animate-spin" /> : <SquareIcon />}
                        </InputGroupButton>
                      )}
                      <InputGroupButton
                        size="icon-xs"
                        variant="default"
                        onClick={send}
                        disabled={
                          sending ||
                          (!input.trim() && attachments.length === 0) ||
                          (mainSteerBlocked && !isBtwCommand(input))
                        }
                        title={mainCopy.submitLabel}
                        aria-label={mainCopy.submitLabel}
                      >
                        {sending ? <Spinner /> : <ArrowUpIcon />}
                      </InputGroupButton>
                    </div>
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : active.role === "worker" &&
              !active.inherited &&
              (active.status === "running" || active.status === "paused" || isResumableWorkerStatus(active.status)) ? (
              <div className="border-t p-3">
                <InputGroup className="min-h-9 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label={`给 Worker #${sessionWorkerNo(active)} 发消息`}
                    title="↑/↓ 翻阅已发送消息"
                    historyKey={`task:${taskId}:${active.id}`}
                    placeholder={
                      active.status === "running"
                        ? `给运行中的 Worker #${sessionWorkerNo(active)} 发提示（下一次动作前生效），@ 引用记录，/btw 旁路提问…`
                        : active.status === "paused"
                          ? `给已暂停的 Worker #${sessionWorkerNo(active)} 发消息，@ 引用记录，调整执行方向…`
                          : `给已中断的 Worker #${sessionWorkerNo(active)} 发消息，从原会话继续执行；@ 引用记录…`
                    }
                    value={workerMessage}
                    onValueChange={(value) => {
                      setWorkerMessage(value);
                      setWorkerMessageRequestId("");
                    }}
                    onKeyDown={(event) => {
                      if (!shouldSubmitOnKey(event, sendMode)) return;
                      event.preventDefault();
                      sendWorkerChat();
                    }}
                    disabled={workerMessageSending}
                    aria-invalid={workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <span
                      className={cn(
                        "px-1 text-[10px] text-muted-foreground tabular-nums",
                        workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS && "text-destructive",
                      )}
                    >
                      {workerMessageCharCount(workerMessage)}/{MAX_WORKER_MESSAGE_CHARS}
                    </span>
                    {active.status === "running" && isBtwCommand(workerMessage) && (
                      <InputGroupButton size="icon-xs" onClick={sendWorkerChat} aria-label="发送旁路问题">
                        <ArrowUpIcon />
                      </InputGroupButton>
                    )}
                    {active.status === "running" ? (
                      <>
                        {!isBtwCommand(workerMessage) && (
                          <InputGroupButton
                            size="icon-xs"
                            variant="default"
                            onClick={sendWorkerChat}
                            disabled={
                              workerMessageSending ||
                              !workerMessage.trim() ||
                              workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS
                            }
                            title="给运行中的 Worker 发提示：下一步动作前生效，会拦掉它那一次动作并据此改道"
                            aria-label="给运行中的 Worker 发提示"
                          >
                            {workerMessageSending ? <Spinner /> : <ArrowUpIcon />}
                          </InputGroupButton>
                        )}
                        <InputGroupButton
                          className="ml-auto"
                          size="icon-xs"
                          variant="destructive"
                          onClick={() => void controlWorker(active, "pause")}
                          disabled={controllingIntent === active.intent_id}
                          title="暂停当前 Worker"
                          aria-label="暂停当前 Worker"
                        >
                          {controllingIntent === active.intent_id ? (
                            <Loader2Icon className="animate-spin" />
                          ) : (
                            <SquareIcon />
                          )}
                        </InputGroupButton>
                      </>
                    ) : (
                      <>
                        {active.status === "paused" && (
                          <InputGroupButton
                            className="ml-auto"
                            size="xs"
                            variant="ghost"
                            onClick={() => void controlWorker(active, "resume")}
                            disabled={controllingIntent === active.intent_id || workerMessageSending}
                            title="不发消息，直接继续执行"
                            aria-label="直接继续执行"
                          >
                            {controllingIntent === active.intent_id ? (
                              <Loader2Icon className="animate-spin" />
                            ) : (
                              "直接继续"
                            )}
                          </InputGroupButton>
                        )}
                        <InputGroupButton
                          className={active.status === "paused" ? undefined : "ml-auto"}
                          size="icon-xs"
                          variant="default"
                          onClick={sendWorkerChat}
                          disabled={
                            workerMessageSending ||
                            !workerMessage.trim() ||
                            workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS
                          }
                          title={active.status === "paused" ? "发送消息" : "发送并从原会话继续执行"}
                          aria-label={active.status === "paused" ? "发送消息" : "发送并从原会话继续执行"}
                        >
                          {workerMessageSending ? <Spinner /> : <ArrowUpIcon />}
                        </InputGroupButton>
                      </>
                    )}
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : active.role === "worker" && active.status === "pending" ? (
              <div className="flex items-center gap-1.5 border-t px-4 py-2 text-muted-foreground text-xs">
                <ClockIcon className="size-3.5" />
                独立 Worker 已就绪，正在等待并发额度领取执行
              </div>
            ) : isPlanner ? (
              <div className="border-t p-3">
                <div className="mb-2 flex items-center gap-2 text-muted-foreground text-xs">
                  <TodoPopover
                    seq={latestTodoSeq}
                    fetchDetail={(seq) => api.activityDetail(seq, taskId).then((r) => r.detail ?? "")}
                  />
                  <span className="min-w-0 flex-1 truncate">
                    {plannerBusy
                      ? "Planner 规划轮次进行中：发送消息将在下一步动作前或本轮收束前注入"
                      : "直接与 Planner 对话：微调优先级、补充约束或提问（不直接派发 Worker）"}
                  </span>
                  <button
                    type="button"
                    onClick={() => setConfirmResetPlanner(true)}
                    disabled={resettingPlanner}
                    title="清空 Planner 上下文记忆，以干净上下文继续规划"
                    aria-label="清空 Planner 上下文记忆"
                    className="inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-muted-foreground hover:bg-accent/60 hover:text-foreground disabled:opacity-50"
                  >
                    {resettingPlanner ? (
                      <Loader2Icon className="size-3 animate-spin" />
                    ) : (
                      <RotateCcwIcon className="size-3" />
                    )}
                    清空上下文
                  </button>
                </div>
                <InputGroup className="min-h-9 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label="给 Planner 发消息"
                    title="↑/↓ 翻阅已发送消息"
                    historyKey={`task:${taskId}:planner`}
                    placeholder={
                      plannerBusy
                        ? "Planner 正在规划中，输入实时引导提示，@ 引用记录…"
                        : "向 Planner 提问、补充约束或调整下一步探测方向，@ 引用记录…"
                    }
                    value={plannerMessage}
                    onValueChange={setPlannerMessage}
                    onKeyDown={(event) => {
                      if (!shouldSubmitOnKey(event, sendMode)) return;
                      event.preventDefault();
                      sendPlannerChat();
                    }}
                    disabled={plannerSending}
                    aria-invalid={workerMessageCharCount(plannerMessage) > MAX_WORKER_MESSAGE_CHARS}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <span
                      className={cn(
                        "px-1 text-[10px] text-muted-foreground tabular-nums",
                        workerMessageCharCount(plannerMessage) > MAX_WORKER_MESSAGE_CHARS && "text-destructive",
                      )}
                    >
                      {workerMessageCharCount(plannerMessage)}/{MAX_WORKER_MESSAGE_CHARS}
                    </span>
                    <div className="ml-auto flex items-center gap-1">
                      {plannerBusy && (
                        <InputGroupButton
                          size="icon-xs"
                          variant="destructive"
                          onClick={stopPlanner}
                          disabled={plannerStopping}
                          title="停止本轮规划"
                          aria-label="停止本轮规划"
                        >
                          {plannerStopping ? <Loader2Icon className="animate-spin" /> : <SquareIcon />}
                        </InputGroupButton>
                      )}
                      <InputGroupButton
                        size="icon-xs"
                        variant="default"
                        onClick={sendPlannerChat}
                        disabled={
                          plannerSending ||
                          !plannerMessage.trim() ||
                          workerMessageCharCount(plannerMessage) > MAX_WORKER_MESSAGE_CHARS
                        }
                        title={plannerBusy ? "发送实时提示给运行中的 Planner" : "发送消息给 Planner"}
                        aria-label={plannerBusy ? "发送实时提示给运行中的 Planner" : "发送消息给 Planner"}
                      >
                        {plannerSending ? <Spinner /> : <ArrowUpIcon />}
                      </InputGroupButton>
                    </div>
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : (
              <div className="flex items-center border-t px-4 py-2">
                <TodoPopover
                  seq={latestTodoSeq}
                  fetchDetail={(seq) => api.activityDetail(seq, taskId).then((r) => r.detail ?? "")}
                />
              </div>
            )}
          </div>
        </SideQuestionWorkspace>
        <AlertDialog
          open={cancelIntent !== null}
          onOpenChange={(open) => {
            if (!open) {
              setCancelIntent(null);
              setCancelReason("");
              setDeleteMode("soft");
            }
          }}
        >
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>
                删除 Worker #{cancelIntent ? sessionWorkerNo(cancelIntent) : undefined}？
              </AlertDialogTitle>
              <AlertDialogDescription className="whitespace-normal break-words">
                {deleteMode === "hard" ? (
                  <>
                    <strong>真删除</strong>会物理移除该意图，以及<strong>仅由它支撑</strong>
                    的下游节点（级联到叶子，避免留下孤立数据）；共享节点、目标和任务根事实会保留。
                    <strong>此操作不可恢复。</strong>规划者会收到删除通知并据此重新规划。
                  </>
                ) : (
                  <>
                    <strong>假删除</strong>会把该意图置为「已删除」并记录删除原因，意图节点、执行记录、
                    已登记的事实和漏洞<strong>都会保留</strong>。规划者会收到「该意图由用户删除 + 原因」并据此重新规划。
                  </>
                )}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <div className="grid gap-3 py-1">
              <div className="grid grid-cols-2 gap-2">
                <button
                  type="button"
                  onClick={() => setDeleteMode("soft")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "soft" ? "border-primary bg-primary/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">假删除</div>
                  <div className="text-muted-foreground text-xs">保留数据，可追溯</div>
                </button>
                <button
                  type="button"
                  onClick={() => setDeleteMode("hard")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "hard" ? "border-destructive bg-destructive/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">真删除</div>
                  <div className="text-muted-foreground text-xs">级联移除，不可恢复</div>
                </button>
              </div>
              <div className="grid gap-2">
                <label htmlFor="cancel-reason" className="font-medium text-sm">
                  删除原因（必填）
                </label>
                <Textarea
                  id="cancel-reason"
                  value={cancelReason}
                  onChange={(e) => setCancelReason(e.target.value)}
                  placeholder="说明为什么删除这条意图，例如：方向判断错误 / 目标已失效 / 与其他意图重复…"
                  rows={3}
                  autoFocus
                />
              </div>
            </div>
            <AlertDialogFooter>
              <AlertDialogCancel>返回</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={!cancelIntent || controllingIntent !== null || !cancelReason.trim()}
                onClick={() => cancelIntent && void controlWorker(cancelIntent, "cancel", cancelReason, deleteMode)}
              >
                {controllingIntent ? <Loader2Icon className="animate-spin" /> : <Trash2Icon />}
                {deleteMode === "hard" ? "彻底删除" : "确认删除"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog open={confirmNewMain} onOpenChange={(open) => !open && setConfirmNewMain(false)}>
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>开启新会话？</AlertDialogTitle>
              <AlertDialogDescription className="whitespace-normal break-words">
                当前会话会被归档（可随时切回），主 Agent 将以干净的上下文继续。任务的图谱、资产、目标不受影响。
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={creatingMain}>取消</AlertDialogCancel>
              <AlertDialogAction disabled={creatingMain} onClick={() => void createMainSession()}>
                {creatingMain ? "开启中…" : "开启新会话"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog
          open={deleteMainSeg !== null}
          onOpenChange={(open) => {
            if (!open && deletingMainSeg === null) setDeleteMainSeg(null);
          }}
        >
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>
                删除主 Agent{deleteMainSeg !== null ? ` #${deleteMainSeg}` : ""} 会话？
              </AlertDialogTitle>
              <AlertDialogDescription className="whitespace-normal break-words">
                该会话的对话记录与上下文转写将被彻底清除（若正在运行会先停止），任务图谱、资产、目标、累计用量统计与其他会话均不受影响。
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={deletingMainSeg !== null}>取消</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={deletingMainSeg !== null || deleteMainSeg === null}
                onClick={(e) => {
                  // Keep dialog open until async stop + delete finishes so errors remain visible.
                  e.preventDefault();
                  if (deleteMainSeg !== null) void deleteMainSession(deleteMainSeg);
                }}
              >
                {deletingMainSeg !== null ? <Loader2Icon className="animate-spin" /> : <Trash2Icon />}
                {deletingMainSeg !== null ? "删除中…" : "确认删除"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog
          open={confirmResetPlanner}
          onOpenChange={(open) => {
            if (!open && !resettingPlanner) {
              setConfirmResetPlanner(false);
              setClearPlannerTodos(false);
            }
          }}
        >
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>清空 Planner 上下文记忆？</AlertDialogTitle>
              <AlertDialogDescription className="whitespace-normal break-words">
                将清空本轮热对话历史、上一轮结论摘要并切换至全新底层上下文片段。探索图谱、目标、资产、战略提示和在跑
                Worker 均保留；若任务正在运行，将立即唤醒 Planner 基于最新黑板快照以干净上下文继续规划。
              </AlertDialogDescription>
            </AlertDialogHeader>
            <label
              htmlFor="clear-planner-todos"
              className="flex cursor-pointer items-center gap-2 rounded-md border bg-muted/30 px-3 py-2 text-xs select-none"
            >
              <Checkbox
                id="clear-planner-todos"
                checked={clearPlannerTodos}
                disabled={resettingPlanner}
                onCheckedChange={(checked) => setClearPlannerTodos(checked === true)}
              />
              <span>同时清空 Planner 待办清单（TodoWrite）</span>
            </label>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={resettingPlanner}>取消</AlertDialogCancel>
              <AlertDialogAction disabled={resettingPlanner} onClick={() => void resetPlannerContext()}>
                {resettingPlanner ? "清空中…" : "确认清空"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </TooltipProvider>
  );
}
