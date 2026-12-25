"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import Link from "next/link";
import { usePathname, useRouter, useSearchParams } from "next/navigation";

import {
  ArchiveIcon,
  ArrowLeftIcon,
  BookmarkPlusIcon,
  BrainIcon,
  ChevronDownIcon,
  CircleAlertIcon,
  CopyIcon,
  FileCode2Icon,
  FolderOpenIcon,
  MoreHorizontalIcon,
  PauseIcon,
  PlayIcon,
  TrophyIcon,
} from "lucide-react";
import { toast } from "sonner";

import { SectionErrorBoundary } from "@/components/section-error-boundary";
import { StatusBadge } from "@/components/status-badge";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { usePolling } from "@/hooks/use-polling";
import { useSSE } from "@/hooks/use-sse";
import { api, sseUrl } from "@/lib/api";
import { createLatestRequest, HttpError, runLatestRequest } from "@/lib/request-lifecycle";
import { taskIsTerminal } from "@/lib/status";
import { canonicalTaskID, failedTaskRead, type TaskReadState } from "@/lib/task-read-state";
import type { LLMProfile, Task, TaskLiveEvent } from "@/lib/types";

// Tab bodies are loaded on demand so opening one tab does not ship every other
// tab's charts/dialogs/state machine in the task-detail initial chunk.
const ADPathsTab = dynamic(() => import("./_tabs/ad-paths-tab").then((m) => m.ADPathsTab), { ssr: false });
const AssetsTab = dynamic(() => import("./_tabs/assets-tab").then((m) => m.AssetsTab), { ssr: false });
const BroadcastTab = dynamic(() => import("./_tabs/broadcast-tab").then((m) => m.BroadcastTab), { ssr: false });
const CoverageGraphTab = dynamic(() => import("./_tabs/coverage-graph-tab").then((m) => m.CoverageGraphTab), {
  ssr: false,
});
const FindingsTab = dynamic(() => import("./_tabs/findings-tab").then((m) => m.FindingsTab), { ssr: false });
const FootprintsTab = dynamic(() => import("./_tabs/footprints-tab").then((m) => m.FootprintsTab), { ssr: false });
const InterceptTab = dynamic(() => import("./_tabs/intercept-tab").then((m) => m.InterceptTab), { ssr: false });
const LootWorkspaceTab = dynamic(() => import("./_tabs/loot-workspace-tab").then((m) => m.LootWorkspaceTab), {
  ssr: false,
});
const MobileWorkbenchTab = dynamic(() => import("./_tabs/mobile-workbench-tab").then((m) => m.MobileWorkbenchTab), {
  ssr: false,
});
const OverviewTab = dynamic(() => import("./_tabs/overview-tab").then((m) => m.OverviewTab), { ssr: false });
const ReportTab = dynamic(() => import("./_tabs/report-tab").then((m) => m.ReportTab), { ssr: false });
const RetestsTab = dynamic(() => import("./_tabs/retests-tab").then((m) => m.RetestsTab), { ssr: false });
const SessionsTab = dynamic(() => import("./_tabs/sessions-tab").then((m) => m.SessionsTab), { ssr: false });
const TimelineTab = dynamic(() => import("./_tabs/timeline-tab").then((m) => m.TimelineTab), { ssr: false });

// GraphTab 经 exploration-graph.tsx 静态引入 @xyflow/react（实测 196KB 进首屏），
// 但它只在点开「探索链路」页签时才渲染。懒加载让首屏不再背这个包；
// 同页的 CoverageGraphTab 早已用 await import 动态加载 @antv/g6，这里保持一致。
const GraphTab = dynamic(() => import("./_tabs/graph-tab").then((m) => m.GraphTab), { ssr: false });

const CORE_TABS = [
  { value: "sessions", label: "会话" },
  { value: "overview", label: "总览" },
  { value: "graph", label: "探索链路" },
  { value: "broadcast", label: "播报板" },
  { value: "timeline", label: "时间线" },
  { value: "findings", label: "发现" },
  { value: "loot", label: "战果与文件" },
  { value: "assets", label: "测试资产" },
  { value: "intercept", label: "拦截审批" },
  { value: "footprints", label: "痕迹" },
  { value: "report", label: "报告" },
] as const;

const SPECIALTY_TABS = [
  { value: "retests", label: "复测" },
  { value: "mobile", label: "移动端" },
  { value: "coverage", label: "资产覆盖图" },
  { value: "ad", label: "攻击路径（域内/云上）" },
] as const;

const TABS = [...CORE_TABS, ...SPECIALTY_TABS];

function taskProfileIDs(task: Task): string[] {
  if (task.llm_profile_ids && task.llm_profile_ids.length > 0) {
    return task.llm_profile_ids.map(String);
  }
  return task.llm_profile_id ? [String(task.llm_profile_id)] : [];
}

function TaskLLMControl({
  task,
  profiles,
  onUpdated,
  disabled = false,
}: {
  task: Task;
  profiles: LLMProfile[];
  onUpdated: () => void;
  disabled?: boolean;
}) {
  const [open, setOpen] = React.useState(false);
  const [profileIDs, setProfileIDs] = React.useState<string[]>(() => taskProfileIDs(task));
  const [activeProfileID, setActiveProfileID] = React.useState(
    task.active_llm_profile_id ? String(task.active_llm_profile_id) : (taskProfileIDs(task)[0] ?? ""),
  );
  const [saving, setSaving] = React.useState(false);
  const popoverContentRef = React.useRef<HTMLDivElement>(null);

  const chain = taskProfileIDs(task);
  const exhausted = task.llm_failover_state === "chain_exhausted";
  // 任何状态都可以改链,终态也不例外:任务结束后主 Agent 对话仍走这条链,
  // 链上模型出问题时必须能换掉,否则已完成任务就没法继续交互。
  const terminal = taskIsTerminal(task.status);
  // A null active profile on an exhausted, non-empty chain is a persisted end
  // cursor. Keep the status display honest; choosing the first profile is only
  // the editor's reset draft and does not mean it is currently active.
  let activeID = chain[0] ?? "";
  if (exhausted) activeID = "";
  if (task.active_llm_profile_id) activeID = String(task.active_llm_profile_id);
  const activeProfile = profiles.find((profile) => profile.id === activeID);
  const currentLabel = exhausted
    ? "配置链已耗尽"
    : (activeProfile?.name ?? (activeID ? `配置 #${activeID}` : "跟随默认配置"));
  const activeIndex = chain.indexOf(activeID);
  const backupCount = activeIndex >= 0 ? Math.max(0, chain.length - activeIndex - 1) : 0;
  const currentTitle = [currentLabel, activeProfile?.model, backupCount > 0 ? `${backupCount} 个备用` : ""]
    .filter(Boolean)
    .join(" · ");
  let editorDescription = "调整顺序或当前配置后，将从下一次 LLM 调用开始生效。";
  if (terminal) editorDescription = "任务已结束，改动只影响后续的主 Agent 对话。";
  let saveLabel = "保存";
  if (exhausted) saveLabel = "保存并重置";
  if (saving) saveLabel = "保存中";

  const syncDraft = React.useCallback(() => {
    const next = taskProfileIDs(task);
    setProfileIDs(next);
    setActiveProfileID(task.active_llm_profile_id ? String(task.active_llm_profile_id) : (next[0] ?? ""));
  }, [task]);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) syncDraft();
  };

  const handleProfileIDsChange = (next: string[]) => {
    setProfileIDs(next);
    setActiveProfileID((current) => (next.includes(current) ? current : (next[0] ?? "")));
  };

  const save = async () => {
    if (disabled || saving) return;
    setSaving(true);
    try {
      const result = await api.updateTaskLLMProfiles(
        task.id,
        profileIDs.map(Number),
        activeProfileID ? Number(activeProfileID) : undefined,
      );
      if (result.switch_event) {
        toast.info(result.switch_event.summary, { id: `task-${task.id}-llm-${result.switch_event.seq}` });
      } else {
        toast.success(
          result.reopened_intents > 0
            ? `LLM 配置已更新，并恢复 ${result.reopened_intents} 条额度阻塞意图`
            : "LLM 配置已更新",
        );
      }
      setOpen(false);
      onUpdated();
    } catch (error) {
      toast.error(`更新失败：${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <Button
          size="sm"
          variant={exhausted ? "destructive" : "outline"}
          disabled={disabled}
          aria-label="查看或切换任务 LLM 配置"
          title={currentTitle}
        >
          <BrainIcon data-icon="inline-start" />
          <span className="hidden max-w-36 truncate lg:inline">{currentLabel}</span>
          {backupCount > 0 && <span className="hidden text-muted-foreground xl:inline">+{backupCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent ref={popoverContentRef} align="start" className="w-[min(28rem,calc(100vw-2rem))] gap-4 p-4">
        <PopoverHeader>
          <PopoverTitle>任务 LLM 配置链</PopoverTitle>
          <PopoverDescription>{editorDescription}</PopoverDescription>
        </PopoverHeader>

        {exhausted && (
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>配置链额度已耗尽</AlertTitle>
            <AlertDescription>
              {task.llm_failover_reason ?? "所有已选配置均被判定为额度不足。保存配置链可重置故障状态。"}
            </AlertDescription>
          </Alert>
        )}

        <TaskLLMProfileChain
          profiles={profiles}
          value={profileIDs}
          onValueChange={handleProfileIDsChange}
          activeProfileId={activeProfileID}
          onActiveProfileChange={setActiveProfileID}
          inputId="task-llm-profiles"
          disabled={saving || disabled}
          portalContainer={popoverContentRef}
        />

        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => setOpen(false)}>
            关闭
          </Button>
          <Button type="button" size="sm" onClick={save} disabled={saving || disabled}>
            {saving && <Spinner data-icon="inline-start" />}
            {saveLabel}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}

function TaskDetailInner({ id }: { id: string }) {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab") ?? "";
  const [task, setTask] = React.useState<Task | null>(null);
  const [paused, setPaused] = React.useState(false);
  const [readState, setReadState] = React.useState<TaskReadState>("loading");
  const [readError, setReadError] = React.useState("");
  const [controlling, setControlling] = React.useState(false);
  const taskRef = React.useRef<Task | null>(null);
  const [requestOwner] = React.useState(createLatestRequest);
  const refreshRef = React.useRef<() => Promise<void>>(async () => {});
  React.useEffect(() => () => requestOwner.cancel(), [requestOwner]);
  // 页签写进 URL（?tab=timeline），播报板/通知/文档可以直接跳到具体页签。
  const [tab, setTab] = React.useState(TABS.some((t) => t.value === tabParam) ? tabParam : "sessions");
  const [interceptPendingCount, setInterceptPendingCount] = React.useState(0);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [archiving, setArchiving] = React.useState(false);
  const [cloning, setCloning] = React.useState(false);
  const [templating, setTemplating] = React.useState(false);

  const taskSSE = useSSE<TaskLiveEvent>(
    id ? sseUrl(`/api/tasks/${encodeURIComponent(id)}/events`) : null,
    "task",
    (event) => {
      if (event.error) {
        setReadError(`实时状态读取失败：${event.error}`);
        setReadState(taskRef.current ? "stale" : "error");
        // An old not-found SSE frame is not proof of current non-existence.
        // Verify through a fresh HTTP read before entering the 404 state.
        void refreshRef.current();
        return;
      }
      if (!event.task || canonicalTaskID(event.task.id) !== id) return;
      requestOwner.cancel(); // a prior HTTP snapshot may not overwrite this frame
      taskRef.current = event.task;
      setTask(event.task);
      setPaused(event.stats.paused);
      setInterceptPendingCount(event.stats.pending_intercepts);
      setReadState("ready");
      setReadError("");
    },
    Boolean(id) && readState !== "notFound",
  );

  // 外部改 URL（前进/后退、从别处深链）时同步当前页签。只认 URL 真正变化的那一次：
  // changeTab 自己也会写 URL，若拿 tab 当依赖会在 replace 落地前把选择弹回去。
  const lastTabParam = React.useRef(tabParam);
  React.useEffect(() => {
    if (tabParam === lastTabParam.current) return;
    lastTabParam.current = tabParam;
    if (TABS.some((t) => t.value === tabParam)) setTab(tabParam);
  }, [tabParam]);

  const changeTab = (value: string) => {
    setTab(value);
    const next = new URLSearchParams(searchParams.toString());
    next.set("tab", value);
    router.replace(`${pathname}?${next.toString()}`, { scroll: false });
  };

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
  }, []);

  usePolling(
    (alive) =>
      !id
        ? Promise.resolve()
        : api.interceptTaskCount(id).then((n) => {
            if (alive()) setInterceptPendingCount(n);
          }),
    taskSSE.connected ? 30000 : 5000,
    [id, taskSSE.connected],
  );

  const load = React.useCallback(() => {
    if (!id) return Promise.resolve();
    return runLatestRequest(
      requestOwner,
      async (signal) => {
        const [task, stats] = await Promise.all([api.task(id, signal), api.stats(id, signal).catch(() => null)]);
        if (canonicalTaskID(task.id) !== id) throw new HttpError("响应任务身份不一致", 502);
        const base = { ...task };
        const active = stats?.active_task;
        if (active) {
          base.in_flight = active.in_flight;
          base.goals_total = active.goals_total;
          base.goals_met = active.goals_met;
          base.engine_mode = stats?.engine_mode ?? active.engine_mode;
          base.paused = active.paused;
        }
        return base;
      },
      {
        success: (next) => {
          taskRef.current = next;
          setTask(next);
          setPaused(next.paused ?? false);
          setReadState("ready");
          setReadError("");
        },
        error: (error) => {
          const state = failedTaskRead(error, taskRef.current !== null);
          setReadState(state);
          setReadError((error as Error).message || "任务读取失败");
          if (state === "notFound") {
            taskRef.current = null;
            setTask(null);
          }
        },
        settled: () => {},
      },
    );
  }, [id, requestOwner]);
  refreshRef.current = () => load().catch(() => undefined);
  usePolling(load, taskSSE.connected ? 30000 : 5000, [load, taskSSE.connected]);
  const writable = readState === "ready" && task?.id === id;

  async function togglePause() {
    if (!task || !writable || controlling) return;
    setControlling(true);
    // 终态任务（done/failed/timeout/policy_blocked）→「继续运行」：若 frontier 里还有从未执行的
    // 意图，后端会复活任务让 worker 重新领取；没有遗留时后端拒绝并给出提示。
    const terminal = taskIsTerminal(task.status);
    let action: "pause" | "resume" = "pause";
    if (terminal || paused) action = "resume";
    try {
      await api.controlTask(id, action);
      if (!terminal) setPaused(action === "pause");
      if (terminal) toast.success("已继续运行：worker 将重新领取未执行的意图");
      else toast.success(action === "pause" ? "已暂停探索" : "已恢复探索");
      await load().catch(() => undefined);
    } catch (e) {
      toast.error(`操作失败：${(e as Error).message}`);
    } finally {
      setControlling(false);
    }
  }

  async function archiveTask() {
    if (!task || archiving || !writable) return;
    setArchiving(true);
    try {
      await api.archiveTask(task.id);
      toast.success("任务已加入归档队列");
      router.push("/function/tasks");
    } catch (error) {
      toast.error(`归档失败：${(error as Error).message}`);
      setArchiving(false);
    }
  }

  async function cloneTask() {
    if (!task || cloning || !writable) return;
    setCloning(true);
    try {
      const created = await api.cloneTask(task.id);
      toast.success(`已克隆为任务 #${created.id}`);
      router.push(`/function/tasks/detail?id=${encodeURIComponent(created.id)}`);
    } catch (error) {
      toast.error(`克隆失败：${(error as Error).message}`);
    } finally {
      setCloning(false);
    }
  }

  async function saveTemplate() {
    if (!task || templating || !writable) return;
    setTemplating(true);
    try {
      const tpl = await api.saveTaskTemplate(task.id);
      toast.success(`已保存模板「${tpl.name}」`);
    } catch (error) {
      toast.error(`保存模板失败：${(error as Error).message}`);
    } finally {
      setTemplating(false);
    }
  }

  function openWorkspaceSubtab() {
    setTab("loot");
    const next = new URLSearchParams(searchParams.toString());
    next.set("tab", "loot");
    next.set("sub", "workspace");
    router.replace(`${pathname}?${next.toString()}`, { scroll: false });
  }

  if (!task) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        <p role={readState === "error" ? "alert" : "status"} className="text-muted-foreground">
          {!id
            ? "未指定任务，请返回列表选择任务"
            : readState === "notFound"
              ? `任务 ${id} 已被删除、归档或不存在`
              : readState === "error"
                ? `任务读取失败：${readError}`
                : "加载中…"}
        </p>
        {id && readState !== "loading" && (
          <Button variant="outline" onClick={() => void refreshRef.current()}>
            重新读取
          </Button>
        )}
        {readState !== "loading" && (
          <Button asChild variant="outline">
            <Link href="/function/tasks">
              <ArrowLeftIcon /> 返回任务列表
            </Link>
          </Button>
        )}
      </div>
    );
  }

  const terminal = taskIsTerminal(task.status);
  const archiveLifecycleEligible = terminal || paused || task.status === "paused";
  const canArchive = writable && archiveLifecycleEligible && !task.archive_blocked_by_task_id;
  let archiveDisabledReason = task.queued ? "排队中的任务必须先暂停" : "运行中的任务必须先暂停";
  if (archiveLifecycleEligible && task.archive_blocked_by_task_id) {
    archiveDisabledReason = `任务被未归档任务 #${task.archive_blocked_by_task_id} 直接继承，请先归档依赖任务`;
  }
  const engineMode = paused ? "paused" : (task.engine_mode ?? "idle");
  let controlVariant: "default" | "secondary" | "outline" = "outline";
  let controlIcon = <PauseIcon data-icon="inline-start" />;
  let controlLabel = "暂停";
  if (terminal) {
    // 终态不再显示灰掉的「已完成」——那让人找不到恢复入口；统一给「继续运行」，
    // 有没有可跑的遗留意图由后端裁决（没有会明确报错并指出替代路径）。
    controlVariant = "default";
    controlIcon = <PlayIcon data-icon="inline-start" />;
    controlLabel = "继续运行";
  } else if (paused) {
    controlVariant = "default";
    controlIcon = <PlayIcon data-icon="inline-start" />;
    controlLabel = "恢复";
  }
  const archiveTrigger = (
    <Button
      size="icon-sm"
      variant="ghost"
      disabled={!canArchive || archiving}
      aria-label={canArchive ? "归档任务" : archiveDisabledReason}
    >
      {archiving ? <Spinner /> : <ArchiveIcon />}
    </Button>
  );

  const runningWorkersCount = task.in_flight ?? 0;
  const promotedSpecialty = SPECIALTY_TABS.filter((st) => {
    if (st.value === tab) return true;
    if (st.value === "mobile" && task.app_mode === "mobile") return true;
    return false;
  });
  const overflowSpecialty = SPECIALTY_TABS.filter((st) => !promotedSpecialty.some((p) => p.value === st.value));
  const visibleTabs = [...CORE_TABS, ...promotedSpecialty];

  return (
    <Tabs value={tab} onValueChange={changeTab} className="flex flex-1 flex-col gap-0">
      {/* Top fixed area */}
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b bg-background/95 px-4 py-2.5 backdrop-blur lg:px-6">
        <div className="flex items-center gap-2">
          <SidebarTrigger className="-ml-1" />
          <Button asChild variant="ghost" size="icon" className="size-7">
            <Link href="/function/tasks">
              <ArrowLeftIcon />
            </Link>
          </Button>
          <h1 className="min-w-0 flex-1 truncate font-semibold text-sm" title={task.name || task.description}>
            {task.name || task.description}
          </h1>
          <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs sm:inline">
            {task.id}
          </code>
          <Separator orientation="vertical" className="mx-1 hidden h-4 sm:block" />
          <TaskLLMControl
            task={task}
            profiles={profiles}
            disabled={!writable}
            onUpdated={() => void refreshRef.current()}
          />
          <StatusBadge domain={terminal ? "task" : "engine"} value={terminal ? task.status : engineMode} dot />
          {canArchive ? (
            <AlertDialog>
              <AlertDialogTrigger asChild>{archiveTrigger}</AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>归档任务 #{task.id}？</AlertDialogTitle>
                  <AlertDialogDescription>
                    任务图谱、关联记录、独占资产与流量、工作文件和 LLM
                    历史将压缩到冷存储。归档完成后可在任务列表的“已归档”页还原。
                  </AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>取消</AlertDialogCancel>
                  <AlertDialogAction onClick={() => void archiveTask()}>确认归档</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : (
            <Tooltip>
              <TooltipTrigger asChild>
                <span className="inline-flex">{archiveTrigger}</span>
              </TooltipTrigger>
              <TooltipContent>{archiveDisabledReason}</TooltipContent>
            </Tooltip>
          )}
          <Button size="sm" variant={controlVariant} onClick={togglePause} disabled={!writable || controlling}>
            {controlIcon}
            {controlLabel}
          </Button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="icon-sm" variant="ghost" aria-label="更多任务操作" title="更多任务操作">
                <MoreHorizontalIcon />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuItem disabled={!writable || cloning} onSelect={() => void cloneTask()}>
                <CopyIcon />
                {cloning ? "克隆中…" : "克隆任务"}
              </DropdownMenuItem>
              <DropdownMenuItem disabled={!writable || templating} onSelect={() => void saveTemplate()}>
                <BookmarkPlusIcon />
                {templating ? "保存中…" : "另存为模板"}
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem onSelect={() => openWorkspaceSubtab()}>
                <FolderOpenIcon />
                任务工作区文件
              </DropdownMenuItem>
              <DropdownMenuItem
                onSelect={() => router.push(`/function/llm-records?task=${encodeURIComponent(task.id)}`)}
              >
                <FileCode2Icon />
                本任务 LLM 录制
              </DropdownMenuItem>
              <DropdownMenuItem onSelect={() => router.push(`/function/loot?task=${encodeURIComponent(task.id)}`)}>
                <TrophyIcon />
                全局战果工作台
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
        <p className="truncate text-muted-foreground text-xs">{task.goal}</p>
        {readState !== "ready" && (
          <div role="alert" className="flex flex-wrap items-center gap-2 rounded-md border p-2 text-sm">
            <span>当前显示上次快照，刷新失败：{readError}。任务控制暂不可用。</span>
            <Button size="sm" variant="outline" onClick={() => void refreshRef.current()}>
              重新读取
            </Button>
          </div>
        )}
        {paused ? (
          <div className="flex flex-wrap items-center gap-2 rounded-md border border-amber-500/40 bg-amber-500/5 px-2.5 py-1.5 text-amber-700 text-xs dark:text-amber-300">
            <PauseIcon className="size-3.5 shrink-0" />
            <span className="min-w-0 break-words">暂停原因：{task.pause_reason || "未记录（任务在旧版本中暂停）"}</span>
          </div>
        ) : null}
        {/* Tabs */}
        <div className="no-scrollbar flex min-w-0 items-center gap-1.5 overflow-x-auto">
          <TabsList variant="default" className="min-w-max">
            {visibleTabs.map((t) => (
              <TabsTrigger key={t.value} value={t.value}>
                {t.label}
                {t.value === "sessions" && runningWorkersCount > 0 && (
                  <span className="ml-1.5 inline-flex h-4 min-w-[16px] items-center justify-center rounded-full bg-blue-500 px-1 font-semibold text-[10px] text-white leading-none tabular-nums">
                    {runningWorkersCount > 99 ? "99+" : runningWorkersCount}
                  </span>
                )}
                {t.value === "intercept" && interceptPendingCount > 0 && (
                  <span className="ml-1.5 inline-flex h-4 min-w-[16px] items-center justify-center rounded-full bg-amber-500 px-1 font-semibold text-[10px] text-white leading-none tabular-nums">
                    {interceptPendingCount > 99 ? "99+" : interceptPendingCount}
                  </span>
                )}
              </TabsTrigger>
            ))}
          </TabsList>
          {overflowSpecialty.length > 0 && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="sm" variant="ghost" className="h-8 shrink-0 gap-1 px-2.5 text-muted-foreground text-xs">
                  更多
                  <ChevronDownIcon className="size-3.5" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-44">
                {overflowSpecialty.map((st) => (
                  <DropdownMenuItem key={st.value} onSelect={() => changeTab(st.value)}>
                    {st.label}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
      </header>

      {/* Tab content */}
      <div className="flex-1 p-4 lg:p-6">
        <TabsContent value="sessions" className="mt-0">
          <SectionErrorBoundary name="会话流" resetKey={`${id}:sessions`}>
            <SessionsTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="overview" className="mt-0">
          <SectionErrorBoundary name="任务总览" resetKey={`${id}:overview`}>
            <OverviewTab taskId={id} sseConnected={taskSSE.connected} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="graph" className="mt-0">
          <SectionErrorBoundary name="探索链路图" resetKey={`${id}:graph`}>
            <GraphTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="timeline" className="mt-0">
          <SectionErrorBoundary name="时间线" resetKey={`${id}:timeline`}>
            <TimelineTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="broadcast" className="mt-0">
          <SectionErrorBoundary name="黑板广播" resetKey={`${id}:broadcast`}>
            <BroadcastTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="findings" className="mt-0">
          <SectionErrorBoundary name="发现列表" resetKey={`${id}:findings`}>
            <FindingsTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="loot" className="mt-0">
          <SectionErrorBoundary name="战果与文件" resetKey={`${id}:loot`}>
            <LootWorkspaceTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="retests" className="mt-0">
          <SectionErrorBoundary name="漏洞复测" resetKey={`${id}:retests`}>
            <RetestsTab key={id} taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="assets" className="mt-0">
          <SectionErrorBoundary name="资产清单" resetKey={`${id}:assets`}>
            <AssetsTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="mobile" className="mt-0">
          <SectionErrorBoundary name="移动工作台" resetKey={`${id}:mobile`}>
            <MobileWorkbenchTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="coverage" className="mt-0">
          <SectionErrorBoundary name="覆盖率图谱" resetKey={`${id}:coverage`}>
            <CoverageGraphTab taskId={id} coverageEnabled={task?.coverage_enabled !== false} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="ad" className="mt-0">
          <SectionErrorBoundary name="AD 攻击路径" resetKey={`${id}:ad`}>
            <ADPathsTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="intercept" className="mt-0">
          <SectionErrorBoundary name="拦截与审批" resetKey={`${id}:intercept`}>
            <InterceptTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="footprints" className="mt-0">
          <SectionErrorBoundary name="目标侧痕迹" resetKey={`${id}:footprints`}>
            <FootprintsTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
        <TabsContent value="report" className="mt-0">
          <SectionErrorBoundary name="任务报告" resetKey={`${id}:report`}>
            <ReportTab taskId={id} />
          </SectionErrorBoundary>
        </TabsContent>
      </div>
    </Tabs>
  );
}

function TaskDetailResource() {
  const id = canonicalTaskID(useSearchParams().get("id") ?? "");
  // A resource switch remounts every task-bound state/stream/request owner.
  // A → B → A cannot reuse the first A's request identity.
  return <TaskDetailInner key={id} id={id} />;
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function TaskDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <TaskDetailResource />
    </React.Suspense>
  );
}
