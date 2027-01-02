"use client";

import * as React from "react";

import { toast } from "sonner";

import { useApprovalFocus, useApprovalHistory } from "@/components/approval-execution-focus";
import { usePolling } from "@/hooks/use-polling";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { useSSE } from "@/hooks/use-sse";
import { api, sseUrl } from "@/lib/api";
import { useChatSendMode } from "@/lib/chat-send-mode";
import { rememberInputHistory } from "@/lib/input-history";
import { MOCK } from "@/lib/mock/enabled";
import { createSessionRequests } from "@/lib/request-lifecycle";
import { capSessionStore } from "@/lib/session-cache";
import { buildSessionList, visibleWorkerIntents } from "@/lib/session-list";
import {
  acceptTokenEvent,
  acceptTokenSnapshot,
  emptyTokenAccounting,
  projectTokenAccounting,
} from "@/lib/token-accounting";
import { formatTaskCostSummary, summarizeModelTokens } from "@/lib/token-stats";
import type {
  Activity,
  ChatAttachment,
  IntentAsset,
  InterceptApprovalRow,
  ModelTokenStat,
  Session,
  TaskLiveEvent,
  TaskLLMResolution,
  TaskLLMResolutions,
  TaskNode,
  TokenTotal,
} from "@/lib/types";

import {
  emptyState,
  intentToSession,
  isResumableWorkerStatus,
  keyForSession,
  MAIN_ID,
  MAIN_SESSION,
  MAX_KEEP,
  MAX_WORKER_MESSAGE_CHARS,
  mainSessionId,
  mainSessionKey,
  mainSessionTitle,
  mergeBySeq,
  newWorkerMessageRequestID,
  PAGE,
  PLANNER_SESSION,
  type SessionState,
  type SessionStore,
  STREAM_WINDOW_MS,
  SYSTEM_SCAN_PAGE,
  SYSTEM_SESSION,
  sessionKeyOf,
  sessionWorkerNo,
  VERIFIER_SESSION,
  workerMessageCharCount,
  workerSlotSessionId,
} from "./session-helpers";

// 会话页签的状态与取数：会话列表、分段消息、意图/资产、SSE、令牌与 LLM 解析。

// 把 approval 深链 / 全局播报 ?session= 的 key 还原成可定位的会话对象。
// 归档会话可能不在当前 sessions 列表里，由 locatedSession 补进去。
function sessionFromFocusKey(key: string, lastActivity = ""): Session | undefined {
  if (key.startsWith("main:")) {
    const seg = Number(key.slice(5));
    if (!Number.isFinite(seg) || seg < 0) return undefined;
    return { ...MAIN_SESSION, id: mainSessionId(seg), seg, title: mainSessionTitle(seg), live: false };
  }
  if (key === "plan") return { ...PLANNER_SESSION, live: false };
  if (key === "verify") return { ...VERIFIER_SESSION, live: false };
  if (key.startsWith("slot:")) {
    const slot = Number(key.slice(5));
    if (Number.isFinite(slot) && slot > 0) {
      return {
        id: workerSlotSessionId(slot),
        role: "worker",
        slot,
        title: `Worker #${slot}`,
        status: "done",
        live: false,
        last_activity: lastActivity,
      };
    }
  }
  if (key.startsWith("intent:")) {
    const id = key.slice(7);
    if (!id) return undefined;
    return {
      id,
      role: "worker",
      intent_id: id,
      title: `Worker #${id}`,
      status: "done",
      live: false,
      last_activity: lastActivity,
    };
  }
  return undefined;
}

export function useSessionsState(taskId: string, pendingInterceptsCount?: number, isTerminal = false) {
  const approvalFocus = useApprovalFocus({ taskId });
  const [selectedSessionId, setActiveId] = React.useState(MAIN_ID);
  const focusSession = React.useMemo<Session | undefined>(() => {
    const source = approvalFocus.state?.source;
    if (!source) return undefined;
    return sessionFromFocusKey(source.session, source.items[0]?.ts ?? "");
  }, [approvalFocus.state?.source]);
  // Keep a located archived/older session selectable after leaving focus mode.
  const [locatedSession, setLocatedSession] = React.useState<{ taskId: string; session: Session }>();
  const [locatedNode, setLocatedNode] = React.useState<{ taskId: string; node: TaskNode }>();
  React.useEffect(() => {
    if (focusSession) setLocatedSession({ taskId, session: focusSession });
  }, [taskId, focusSession]);
  const retainedSession = locatedSession?.taskId === taskId ? locatedSession.session : undefined;
  const activeId = focusSession?.id ?? selectedSessionId;
  // Main-agent conversation segments (newest-first); currentSeg is the writable one.
  const [mainSegs, setMainSegs] = React.useState<{ seq: number; created_at: string }[]>([{ seq: 0, created_at: "" }]);
  const [currentSeg, setCurrentSeg] = React.useState(0);
  const [creatingMain, setCreatingMain] = React.useState(false);
  const [confirmNewMain, setConfirmNewMain] = React.useState(false);
  const [deleteMainSeg, setDeleteMainSeg] = React.useState<number | null>(null);
  const [deletingMainSeg, setDeletingMainSeg] = React.useState<number | null>(null);
  const [confirmResetPlanner, setConfirmResetPlanner] = React.useState(false);
  const [resettingPlanner, setResettingPlanner] = React.useState(false);
  const [clearPlannerTodos, setClearPlannerTodos] = React.useState(false);
  // 手机端（<lg）会话列表默认折叠：屏幕高度本就紧张，列表若固定占掉 10~15rem，
  // 下方的会话记录会被挤到只剩标题与输入框。折叠后记录区拿到几乎全部高度，
  // 点标题栏可展开选会话，选完自动收起。桌面端不受影响（lg 起始终展开）。
  const [listOpen, setListOpen] = React.useState(false);
  // Per-session lazily-loaded caches, keyed by session_key (main | plan | intent:<id>).
  const [store, setStore] = React.useState<SessionStore>({});
  // Per-intent independent worker sessions (paged past the old 300 cap).
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const [intentAssets, setIntentAssets] = React.useState<IntentAsset[]>([]);
  const [olderIntents, setOlderIntents] = React.useState<TaskNode[]>([]);
  const [firstIntentsHasMore, setFirstIntentsHasMore] = React.useState(false);
  const [olderIntentsHasMore, setOlderIntentsHasMore] = React.useState(false);
  const [hasLoadedOlderIntentsPage, setHasLoadedOlderIntentsPage] = React.useState(false);
  const [loadingOlderIntents, setLoadingOlderIntents] = React.useState(false);
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [mainChatRunning, setMainChatRunning] = React.useState<boolean | null>(null);
  const [mainRunningSeg, setMainRunningSeg] = React.useState<number | null>(null);
  const [mainSteerable, setMainSteerable] = React.useState(true);
  const [plannerMessage, setPlannerMessage] = React.useState("");
  const [plannerSending, setPlannerSending] = React.useState(false);
  const [plannerStopping, setPlannerStopping] = React.useState(false);
  const [plannerRunningState, setPlannerRunningState] = React.useState<boolean | null>(null);
  const [controllingIntent, setControllingIntent] = React.useState<string | null>(null);
  const [cancelIntent, setCancelIntent] = React.useState<Session | null>(null);
  const [cancelReason, setCancelReason] = React.useState("");
  // 删除模式:soft=假删除(默认,置 deleted + 记原因,保留数据)| hard=真删除(级联移除独占子孙)。
  const [deleteMode, setDeleteMode] = React.useState<"soft" | "hard">("soft");
  const [workerMessage, setWorkerMessage] = React.useState("");
  const [workerMessageRequestId, setWorkerMessageRequestId] = React.useState("");
  const [workerMessageSending, setWorkerMessageSending] = React.useState(false);
  // 方式1 文件上传:选好的附件(已落到任务工作目录 uploads/),随下条消息一起发。
  const [attachments, setAttachments] = React.useState<ChatAttachment[]>([]);
  const [uploading, setUploading] = React.useState(false);
  const fileInputRef = React.useRef<HTMLInputElement>(null);

  async function pickFiles(files: FileList | null) {
    if (!files || files.length === 0) return;
    setUploading(true);
    try {
      const r = await api.chatUpload("task", taskId, Array.from(files));
      setAttachments((prev) => [...prev, ...r.attachments]);
    } catch (e) {
      toast.error(`上传失败：${(e as Error).message}`);
    } finally {
      setUploading(false);
      if (fileInputRef.current) fileInputRef.current.value = "";
    }
  }

  // Start a fresh main-agent session: only the segment counter advances — the task's
  // graph/assets/goal are untouched, so the agent continues over the same task with a
  // clean context. The old segment stays as read-only history you can switch back to.
  async function createMainSession() {
    if (creatingMain) return;
    setCreatingMain(true);
    try {
      const r = await api.newMainSession(taskId);
      setMainSegs((prev) => [{ seq: r.seq, created_at: r.created_at }, ...prev.filter((m) => m.seq !== r.seq)]);
      setCurrentSeg(r.current ?? r.seq);
      // Seed an empty, loaded state so the new (empty) session renders immediately.
      setStore((prev) => ({ ...prev, [mainSessionKey(r.seq)]: { ...emptyState(), loaded: true } }));
      setActiveId(mainSessionId(r.seq));
      setListOpen(false);
      setInput("");
    } catch (e) {
      toast.error(`新建会话失败：${(e as Error).message}`);
    } finally {
      setCreatingMain(false);
      setConfirmNewMain(false);
    }
  }

  async function deleteMainSession(seq: number) {
    if (seq <= 0 || deletingMainSeg !== null) return;
    setDeletingMainSeg(seq);
    try {
      const r = await api.deleteMainSession(taskId, seq);
      const nextCurrent = r.current ?? 0;
      setMainSegs((prev) => prev.filter((m) => m.seq !== seq));
      setCurrentSeg(nextCurrent);
      loadingKeysRef.current.delete(mainSessionKey(seq));
      setStore((prev) => {
        const next = { ...prev };
        delete next[mainSessionKey(seq)];
        return next;
      });
      if (mainRunningSeg === seq || runningMainSeg === seq) {
        setMainChatRunning(false);
        setMainRunningSeg(null);
      }
      if (locatedSession?.taskId === taskId && locatedSession.session.id === mainSessionId(seq)) {
        setLocatedSession(undefined);
      }
      if (focusSession?.id === mainSessionId(seq)) {
        approvalFocus.close();
      }
      if (activeId === mainSessionId(seq)) {
        setActiveId(mainSessionId(nextCurrent));
        setInput("");
      }
      toast.success(`已删除主 Agent #${seq} 会话`);
    } catch (e) {
      toast.error(`删除会话失败：${(e as Error).message}`);
    } finally {
      setDeletingMainSeg(null);
      setDeleteMainSeg(null);
    }
  }

  const patchIntentState = React.useCallback((intentId: string, state?: string) => {
    const patch = (rows: TaskNode[]) =>
      state
        ? rows.map((row) => (row.id === intentId ? { ...row, state } : row))
        : rows.filter((row) => row.id !== intentId);
    firstIntentsRef.current = patch(firstIntentsRef.current);
    setIntents(patch);
    setOlderIntents(patch);
  }, []);

  const controlWorker = React.useCallback(
    async (session: Session, action: "pause" | "resume" | "cancel", reason?: string, mode?: "soft" | "hard") => {
      if (!session.intent_id || session.inherited || controllingIntent) return;
      if (action === "cancel" && !reason?.trim()) {
        toast.error("请填写删除原因");
        return;
      }
      setControllingIntent(session.intent_id);
      try {
        const res = await api.controlIntent(taskId, session.intent_id, action, reason, mode);
        if (action === "pause") {
          patchIntentState(session.intent_id, "paused");
          toast.success(`Worker #${sessionWorkerNo(session)} 已暂停`);
        } else if (action === "resume") {
          patchIntentState(session.intent_id, "open");
          toast.success(`Worker #${sessionWorkerNo(session)} 已恢复，等待重新领取`);
        } else {
          // 无论真/假删除，立即从左侧 Workers 列表移除；若正在查看该会话则回落到当前主会话。
          if (locatedSession?.taskId === taskId && locatedSession.session.id === session.id) {
            setLocatedSession(undefined);
          }
          if (locatedNode?.taskId === taskId && locatedNode.node.id === session.intent_id) {
            setLocatedNode(undefined);
          }
          if (selectedSessionId === session.id) {
            setActiveId(mainSessionId(currentSeg));
          }
          if (mode === "hard") {
            // 真删除:意图及独占下游已物理移除,从列表剔除该行。
            patchIntentState(session.intent_id);
            const d = res.deleted;
            const extra = d ? `（含 ${d.intents} 意图 / ${d.facts} 事实 / ${d.findings} 漏洞）` : "";
            toast.success(`Worker #${sessionWorkerNo(session)} 及其独占下游已彻底删除${extra}`);
            setCancelReason("");
          } else {
            // 假删除:意图置 deleted、记录删除原因,保留节点与产出。
            patchIntentState(session.intent_id, "deleted");
            toast.success(`Worker #${sessionWorkerNo(session)} 已删除（原因已记录，规划者将据此重新规划）`);
            setCancelReason("");
          }
        }
      } catch (error) {
        toast.error(`Worker 操作失败：${(error as Error).message}`);
      } finally {
        setControllingIntent(null);
        setCancelIntent(null);
      }
    },
    [controllingIntent, currentSeg, locatedNode, locatedSession, patchIntentState, selectedSessionId, taskId],
  );

  // SSE connection state — surfaced so a dropped realtime link is visible, never
  // silently shown as "no messages".
  const [sseLive, setSseLive] = React.useState(false);
  // Whole-task token total (all agents), polled from the backend aggregate.
  const [tokenAccounting, setTokenAccounting] = React.useState(emptyTokenAccounting);
  const [modelTokens, setModelTokens] = React.useState<ModelTokenStat[]>([]);
  const [sessionCostModels, setSessionCostModels] = React.useState<{ scope: string; models: ModelTokenStat[] }>({
    scope: "",
    models: [],
  });
  const [llmResolutions, setLLMResolutions] = React.useState<TaskLLMResolutions | null>(null);
  // Pending intercept requests for this task — used to show warning icons on sessions.
  const [pendingIntercepts, setPendingIntercepts] = React.useState<InterceptApprovalRow[]>([]);

  // Refs backing SSE/loading without re-render churn.
  const snapshotRef = React.useRef(0); // task-level snapshot cursor → SSE since=
  const esRef = React.useRef<EventSource | null>(null);
  const activeKeyRef = React.useRef(mainSessionKey(0)); // current session key (for SSE dispatch/unread)
  const atBottomRef = React.useRef(true); // transcript pinned to bottom?
  const llmToastSeqRef = React.useRef<Set<number>>(new Set());
  const chatStatusRequestRef = React.useRef(0);
  const plannerStatusRequestRef = React.useRef(0);
  const firstIntentsRef = React.useRef<TaskNode[]>([]);
  // 每个历史请求各持有 owner；切任务时统一取消，迟到成功/失败/滚动回调都不能写入新任务。
  // 不复用归零后的数字 token，以免 main:0 / plan 在不同任务之间碰撞。
  const requestsRef = React.useRef(createSessionRequests());
  React.useEffect(() => () => requestsRef.current.reset(), []);
  // Keys with a latest-page load in flight — dedups the double trigger where the
  // first-load effect and the active-session effect both want "main" on mount (the
  // former also opens the SSE, so it must not be pre-empted).
  const loadingKeysRef = React.useRef<Set<string>>(new Set());
  // 手动“重试”入口：SSE 尚未建立时重新跑一次首屏加载（含建流），而不是只补历史。
  // boot 定义在 taskId effect 内，生命周期与该任务绑定。
  const bootRef = React.useRef<(() => void) | null>(null);

  // ── store helpers ──────────────────────────────────────────────────────────────
  const patchStore = React.useCallback((key: string, fn: (s: SessionState) => SessionState) => {
    setStore((prev) => ({ ...prev, [key]: fn(prev[key] ?? emptyState()) }));
  }, []);

  // Load a session's LATEST page (before=0) on first open. Keyed + request-token
  // guarded so a switch away can't corrupt the view.
  const loadSession = React.useCallback(
    (key: string) => {
      if (MOCK) return; // MOCK preloads everything up front
      if (loadingKeysRef.current.has(key)) return; // already in flight (e.g. main on mount)
      loadingKeysRef.current.add(key);
      const request = requestsRef.current.start(key);
      patchStore(key, (s) => ({ ...s, loading: true, error: undefined }));

      if (key === "system") {
        void (async () => {
          // One bounded backend query replaces the old ≤20-page full scan.
          const page = await api.activity(taskId, { session: "system", limit: SYSTEM_SCAN_PAGE });
          if (!request.alive()) return;
          const systemItems = mergeBySeq(
            [],
            page.items.filter(
              (item) => item.worker === "system" || item.kind === "llm_switch" || item.kind === "llm_failover",
            ),
          );
          patchStore(key, (s) => {
            const items = mergeBySeq(systemItems, s.items);
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: false,
              earliestSeq: items.length ? items[0].seq : 0,
              unread: 0,
              lastTs: items.length ? items[items.length - 1].ts : s.lastTs,
              error: undefined,
            };
          });
        })()
          .catch((error) => {
            if (!request.alive()) return;
            patchStore(key, (s) => ({
              ...s,
              loading: false,
              error: (error as Error).message || "加载失败",
            }));
          })
          .finally(() => {
            if (request.alive()) loadingKeysRef.current.delete(key);
          });
        return;
      }

      api
        .activityHistory(taskId, key, 0, PAGE, request.signal)
        .then((r) => {
          if (!request.alive()) return; // superseded
          if (r.snapshotCursor > snapshotRef.current) snapshotRef.current = r.snapshotCursor;
          patchStore(key, (s) => {
            const items = mergeBySeq(r.items, s.items); // keep any live frames arrived meanwhile
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : 0,
              firstTs: r.firstActivity || s.firstTs,
              unread: 0,
              error: undefined,
            };
          });
        })
        .catch((e) => {
          if (!request.alive()) return;
          patchStore(key, (s) => ({ ...s, loading: false, error: (e as Error).message || "加载失败" }));
        })
        .finally(() => {
          if (request.alive()) loadingKeysRef.current.delete(key);
        });
    },
    [taskId, patchStore],
  );

  // 会话面板的“重试”：实时流不存在时说明首屏加载（含建流）曾失败，重跑整条
  // boot 流程；流已存在时只需补这个会话的历史。
  const retrySession = React.useCallback(
    (key: string) => {
      if (!esRef.current) {
        bootRef.current?.();
        return;
      }
      loadSession(key);
    },
    [loadSession],
  );

  // Load one older page (scroll-up) for a session, preserving scroll position.
  const loadEarlier = React.useCallback(
    (key: string, viewport: () => HTMLElement | null) => {
      const st = store[key];
      if (!st || st.loadingMore || !st.hasMore || !st.earliestSeq) return;
      const request = requestsRef.current.start(`earlier:${key}`);
      const vp = viewport();
      const prevH = vp?.scrollHeight ?? 0;
      const prevTop = vp?.scrollTop ?? 0;
      patchStore(key, (s) => ({ ...s, loadingMore: true }));
      api
        .activityHistory(taskId, key, st.earliestSeq, PAGE, request.signal)
        .then((r) => {
          if (!request.alive()) return;
          patchStore(key, (s) => {
            if (!request.alive()) return s;
            const items = mergeBySeq(r.items, s.items);
            return {
              ...s,
              items,
              loadingMore: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : s.earliestSeq,
              firstTs: r.firstActivity || s.firstTs,
            };
          });
          requestAnimationFrame(() => {
            if (!request.alive() || activeKeyRef.current !== key) return;
            const v = viewport();
            if (v) v.scrollTop = prevTop + (v.scrollHeight - prevH);
          });
        })
        .catch(() => {
          if (!request.alive()) return;
          patchStore(key, (s) => ({ ...s, loadingMore: false }));
        });
    },
    [taskId, store, patchStore],
  );

  // ── task token total (whole task, all agents) ───────────────────────────────────
  usePolling(
    async (alive) => {
      const targetSession = activeKeyRef.current;
      const wantSessionCost = targetSession === "plan" || targetSession === "verify" || targetSession.startsWith("main:");
      await Promise.all([
        api
          .tokenStats(taskId)
          .then((r) => {
            if (!alive()) return;
            setTokenAccounting((state) => acceptTokenSnapshot(state, r));
          })
          .catch((e) => {
            if (alive()) throw e;
          }),
        api
          .tokensByModel(taskId)
          .then((r) => {
            if (!alive()) return;
            setModelTokens(r.models);
          })
          .catch(() => {
            // 按模型计费台账不可用时保留现有成本，不阻断 token 快照轮询。
          }),
        ...(wantSessionCost
          ? [
              api
                .tokensByModel(taskId, targetSession)
                .then((r) => {
                  if (!alive() || activeKeyRef.current !== targetSession) return;
                  setSessionCostModels({ scope: `${taskId}|${targetSession}`, models: r.models });
                })
                .catch(() => {
                  // 单会话成本台账不可用时保留现有值。
                }),
            ]
          : []),
      ]);
    },
    isTerminal ? 0 : 5000,
    [taskId],
  );

  const taskLiveSSE = useSSE<TaskLiveEvent>(
    sseUrl(`/api/tasks/${encodeURIComponent(taskId)}/events`),
    "task",
    (event) => {
      if (event.error) return;
      setMainChatRunning(event.stats.chat_running);
      if (!event.stats.chat_running) {
        setMainRunningSeg(null);
        setMainSteerable(true);
      }
      if (typeof event.stats.planner_running === "boolean") {
        setPlannerRunningState(event.stats.planner_running);
      }
    },
  );

  usePolling(
    async (alive) => {
      // 不在这里把 running 置回 null：每 2 秒置一次会让「运行中」徽标灭一下再亮，
      // liveMainSeg / anyLive 也跟着抖。失败时保留上一次的权威值（见下方 catch）。
      const load = async () => {
        const chatRequest = ++chatStatusRequestRef.current;
        const plannerRequest = ++plannerStatusRequestRef.current;
        const [chatRes, plannerRes] = await Promise.allSettled([api.chatStatus(taskId), api.plannerStatus(taskId)]);
        if (alive() && chatRes.status === "fulfilled" && chatStatusRequestRef.current === chatRequest) {
          setMainChatRunning(chatRes.value.running);
          setMainRunningSeg(chatRes.value.running ? (chatRes.value.seg ?? null) : null);
          setMainSteerable(chatRes.value.running ? (chatRes.value.steerable ?? true) : true);
        }
        if (alive() && plannerRes.status === "fulfilled" && plannerStatusRequestRef.current === plannerRequest) {
          setPlannerRunningState(plannerRes.value.running);
        }
        if (alive()) {
          if (chatRes.status === "rejected") throw chatRes.reason;
          if (plannerRes.status === "rejected") throw plannerRes.reason;
        }
      };
      await load();
    },
    isTerminal ? 0 : taskLiveSSE.connected ? 30000 : 2000,
    [taskId],
  );

  usePolling(
    async (alive) => {
      const load = () =>
        api
          .taskLLMResolution(taskId)
          .then((value) => {
            if (alive()) setLLMResolutions(value);
          })
          .catch((e) => {
            if (alive()) throw e;
          });
      await load();
    },
    isTerminal ? 0 : 10_000,
    [taskId],
  );

  const shouldPollIntercepts = pendingInterceptsCount === undefined || pendingInterceptsCount > 0;
  React.useEffect(() => {
    if (!shouldPollIntercepts) {
      setPendingIntercepts([]);
    }
  }, [shouldPollIntercepts]);

  usePolling(
    async (alive) => {
      if (!shouldPollIntercepts) return;
      const load = () =>
        api
          .interceptTask(taskId)
          .then((rows) => {
            if (alive()) setPendingIntercepts(rows.filter((r) => r.status === "pending"));
          })
          .catch((e) => {
            if (alive()) throw e;
          });
      await load();
    },
    shouldPollIntercepts && !isTerminal ? 5000 : 0,
    [taskId, shouldPollIntercepts],
  );

  // Re-render on a timer so "streaming" liveness recomputes as activity goes stale.
  // 这个 tick 挪到 recentLive 定义之后（见下方）——它只在「有东西正在流式」时才需要跑。
  const [, setTick] = React.useState(0);

  // ── first load + single task SSE ────────────────────────────────────────────────
  // On task open: load Main's latest page, take the task-level snapshot cursor from
  // it, THEN open ONE task SSE at since=snapshot_cursor. History covers id≤cursor and
  // the SSE covers id>cursor with no gap. The SSE tails ALL agents; frames are routed
  // by session_key. EventSource auto-reconnects and (via our `id:` lines → Last-Event-
  // ID) resumes from the DB, so a dropped realtime link self-heals; seq-merge dedups.
  React.useEffect(() => {
    setStore({});
    setIntents([]);
    setIntentAssets([]);
    setOlderIntents([]);
    setLocatedNode(undefined);
    setFirstIntentsHasMore(false);
    setOlderIntentsHasMore(false);
    firstIntentsRef.current = []; // 别拿上个任务的首页快照去算 displaced
    setHasLoadedOlderIntentsPage(false);
    setTokenAccounting(emptyTokenAccounting());
    setModelTokens([]);
    setSessionCostModels({ scope: "", models: [] });
    setLLMResolutions(null);
    setSseLive(false);
    setPlannerMessage("");
    setPlannerSending(false);
    setPlannerStopping(false);
    setPlannerRunningState(null);
    setConfirmResetPlanner(false);
    setResettingPlanner(false);
    setClearPlannerTodos(false);
    setConfirmNewMain(false);
    setCreatingMain(false);
    setDeleteMainSeg(null);
    setDeletingMainSeg(null);
    plannerStatusRequestRef.current++;
    setActiveId(MAIN_ID); // a stale worker id from the previous task must not leak in
    // 全局播报/任务链接的 ?session=intent:<id> 深链：首屏定位到产生该节点的会话。
    // 片段/槽位/意图 key 与 approval 深链共用同一套还原逻辑；用户随后点其它会话
    // 不受影响（这里只定位一次，不像 approval focus 那样持续压住选择）。
    let initialFocusID = "";
    if (typeof window !== "undefined") {
      const urlSession = new URLSearchParams(window.location.search).get("session")?.trim();
      const located = urlSession ? sessionFromFocusKey(urlSession) : undefined;
      if (located) {
        initialFocusID = located.id;
        setActiveId(located.id);
        setLocatedSession({ taskId, session: located });
      }
    }
    setMainSegs([{ seq: 0, created_at: "" }]);
    setCurrentSeg(0);
    snapshotRef.current = 0;
    llmToastSeqRef.current = new Set();
    requestsRef.current.reset();
    // Reserve the initial main key so the active-session effect (which fires for main on
    // mount) won't double-load it and pre-empt the SSE opened here.
    loadingKeysRef.current = new Set([mainSessionKey(0)]);
    let alive = true;

    // MOCK demo: no SSE backend — pull one activity snapshot and bucket by session.
    if (MOCK) {
      api
        .activity(taskId)
        .then((r) => {
          if (!alive) return;
          const buckets: SessionStore = {};
          for (const a of r.items) {
            const k = sessionKeyOf(a);
            if (!buckets[k]) buckets[k] = emptyState();
            buckets[k].items.push(a);
          }
          for (const k of Object.keys(buckets)) {
            const st = buckets[k];
            st.items.sort((p, q) => p.seq - q.seq);
            st.loaded = true;
            st.hasMore = false;
            st.earliestSeq = st.items.length ? st.items[0].seq : 0;
            st.lastTs = st.items.length ? st.items[st.items.length - 1].ts : "";
          }
          buckets[mainSessionKey(0)] ??= { ...emptyState(), loaded: true };
          buckets.system ??= { ...emptyState(), loaded: true };
          setStore(buckets);
        })
        .catch(() =>
          setStore({
            [mainSessionKey(0)]: { ...emptyState(), loaded: true },
            system: { ...emptyState(), loaded: true },
          }),
        );
      return () => {
        alive = false;
      };
    }

    const bootRequest = requestsRef.current.start("mainboot");
    let bootKey = mainSessionKey(0);
    let retryTimer: ReturnType<typeof setTimeout> | undefined;
    let bootInFlight = false;
    // Resolve the main-agent segments first, then load the CURRENT segment's history and
    // open the SSE from its snapshot cursor. The SSE tails all segments and routes each
    // frame by session_key (main:<seg>), so switching segments needs no new stream.
    //
    // 首次加载失败必须重试并最终重新建立 SSE：此前 catch 只把错误留在 store 里，
    // 既不重试也不再打开实时流，页面会永远停在快照 + 错误上。重试用指数退避，
    // 成功后才打开 EventSource（失败时没有可用的 snapshot cursor）。
    const boot = (attempt: number) => {
      if (bootInFlight) return;
      bootInFlight = true;
      if (retryTimer) {
        clearTimeout(retryTimer);
        retryTimer = undefined;
      }
      bootKey = mainSessionKey(0);
      loadingKeysRef.current.add(bootKey);
      patchStore(bootKey, (s) => ({ ...s, loading: true, error: undefined }));
      api
        .mainSessions(taskId)
        .then((ms) => {
          if (!alive || !bootRequest.alive()) throw new Error("superseded");
          const segs = ms.sessions.length ? ms.sessions : [{ seq: 0, created_at: "" }];
          setMainSegs(segs);
          setCurrentSeg(ms.current);
          bootKey = mainSessionKey(ms.current);
          if (bootKey !== mainSessionKey(0)) loadingKeysRef.current.delete(mainSessionKey(0));
          loadingKeysRef.current.add(bootKey);
          // 深链定位优先于「默认打开当前主会话」：mainSessions 的异步回包
          // 不能在用户从全局播报点进来后把焦点抢回主 Agent。
          if (!initialFocusID) setActiveId(mainSessionId(ms.current));
          patchStore(bootKey, (s) => ({ ...s, loading: true }));
          return api.activityHistory(taskId, bootKey, 0, PAGE, bootRequest.signal);
        })
        .then((r) => {
          if (!alive || !bootRequest.alive()) return;
          snapshotRef.current = r.snapshotCursor;
          patchStore(bootKey, (s) => {
            const items = mergeBySeq(r.items, s.items);
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : 0,
              firstTs: r.firstActivity || s.firstTs,
              unread: 0,
            };
          });
          bootInFlight = false;
          loadingKeysRef.current.delete(bootKey);
          // Open the single task SSE from the snapshot cursor. Close a stale one first:
          // a retry must not leave two streams writing into the same store.
          esRef.current?.close();
          const es = new EventSource(
            sseUrl(`/api/exploration/activity/stream?task=${encodeURIComponent(taskId)}&since=${snapshotRef.current}`),
          );
          esRef.current = es;
          es.onopen = () => setSseLive(true);
          es.onerror = () => setSseLive(false); // EventSource auto-reconnects; DB compensates the gap
          // The server emits this when a subscriber buffer overflowed and closes
          // the stream right after. Reconnecting replays from Last-Event-ID, but
          // also refresh the visible session so a gap outside the replay window
          // (or a retention trim) is filled immediately.
          es.addEventListener("resync", () => {
            setSseLive(false);
            const key = activeKeyRef.current;
            if (key) loadSession(key);
          });
          // Batch burst activity SSE frames onto one animation frame so heavy
          // concurrent worker output never triggers dozens of React re-renders/s.
          let pendingBatch: Activity[] = [];
          let rafId: number | null = null;
          let fallbackTimer: ReturnType<typeof setTimeout> | null = null;
          const flushBatch = () => {
            rafId = null;
            fallbackTimer = null;
            if (!alive || pendingBatch.length === 0) {
              pendingBatch = [];
              return;
            }
            const batch = pendingBatch;
            pendingBatch = [];
            let needResolutionRefresh = false;
            const usageEvents: (Activity & { session: string; kind: "usage" | "result" })[] = [];
            const bySession = new Map<string, Activity[]>();
            for (const a of batch) {
              if ((a.kind === "llm_switch" || a.kind === "llm_failover") && !llmToastSeqRef.current.has(a.seq)) {
                llmToastSeqRef.current.add(a.seq);
                const transition = a.metadata?.llm_transition;
                if (transition?.mode === "exhausted" || a.is_error) {
                  toast.error(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
                } else if (transition?.mode === "automatic") {
                  toast.success(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
                } else {
                  toast.info(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
                }
                needResolutionRefresh = true;
              }
              const k = sessionKeyOf(a);
              if (a.kind === "usage" || a.kind === "result") {
                usageEvents.push({
                  ...a,
                  session: k === "unknown" ? `worker:${a.worker}` : k,
                  kind: a.kind as "usage" | "result",
                });
              }
              const list = bySession.get(k);
              if (list) list.push(a);
              else bySession.set(k, [a]);
            }
            if (needResolutionRefresh) {
              void api
                .taskLLMResolution(taskId)
                .then((value) => {
                  if (alive) setLLMResolutions(value);
                })
                .catch(() => {
                  // The periodic resolver poll will retry if this event-triggered refresh fails.
                });
            }
            if (usageEvents.length > 0) {
              setTokenAccounting((state) => {
                let next = state;
                for (const ev of usageEvents) {
                  next = acceptTokenEvent(next, ev);
                }
                return next;
              });
            }
            setStore((prev) => {
              const next = { ...prev };
              const activeK = activeKeyRef.current;
              for (const [k, acts] of bySession) {
                const cur = next[k] ?? emptyState();
                const lastTs = acts[acts.length - 1].ts;
                if (!cur.loaded && !cur.loading && k !== activeK) {
                  const accountingActs = acts.filter((a) => a.kind === "usage" || a.kind === "result");
                  const accountingItems =
                    accountingActs.length > 0 ? mergeBySeq(cur.items, accountingActs).slice(-4) : cur.items;
                  next[k] = { ...cur, items: accountingItems, lastTs, unread: cur.unread + acts.length };
                  continue;
                }
                let items = mergeBySeq(cur.items, acts);
                let hasMore = cur.hasMore;
                let earliestSeq = cur.earliestSeq;
                const trimmable = k !== activeK || atBottomRef.current;
                if (trimmable && items.length > MAX_KEEP) {
                  items = items.slice(items.length - MAX_KEEP);
                  hasMore = true;
                  earliestSeq = items[0].seq;
                }
                const unread = k === activeK ? 0 : cur.unread + acts.length;
                next[k] = { ...cur, items, lastTs, unread, hasMore, earliestSeq };
              }
              return next;
            });
          };
          const cancelBatch = () => {
            pendingBatch = [];
            if (rafId !== null && typeof cancelAnimationFrame !== "undefined") {
              cancelAnimationFrame(rafId);
              rafId = null;
            }
            if (fallbackTimer !== null) {
              clearTimeout(fallbackTimer);
              fallbackTimer = null;
            }
          };
          const prevClose = es.close.bind(es);
          es.close = () => {
            cancelBatch();
            prevClose();
          };
          es.onmessage = (e) => {
            if (!alive) return;
            let a: Activity;
            try {
              a = JSON.parse(e.data) as Activity;
            } catch {
              return; // ignore malformed frame
            }
            pendingBatch.push(a);
            if (rafId === null && fallbackTimer === null) {
              if (typeof requestAnimationFrame !== "undefined") {
                rafId = requestAnimationFrame(flushBatch);
              } else {
                fallbackTimer = setTimeout(flushBatch, 16);
              }
            }
          };
        })
        .catch((err) => {
          if (!alive || !bootRequest.alive()) return;
          if ((err as Error).message === "superseded") return;
          bootInFlight = false;
          loadingKeysRef.current.delete(bootKey);
          patchStore(bootKey, (s) => ({
            ...s,
            loading: false,
            error: (err as Error).message || "加载失败",
          }));
          if (!alive) return;
          const delay = Math.min(2000 * 2 ** Math.min(attempt, 3), 15_000);
          retryTimer = setTimeout(() => {
            if (alive) boot(attempt + 1);
          }, delay);
        });
    };
    bootRef.current = () => {
      if (alive) boot(0);
    };
    boot(0);

    return () => {
      alive = false;
      bootRef.current = null;
      if (retryTimer) clearTimeout(retryTimer);
      esRef.current?.close();
      esRef.current = null;
    };
  }, [taskId, patchStore, loadSession]);

  usePolling(
    async (active) => {
      const load = () =>
        api
          .taskIntentAssets(taskId)
          .then((assets) => {
            if (active()) setIntentAssets(assets);
          })
          .catch((e) => {
            // Worker controls and transcripts remain available; let the hook back off.
            if (active()) throw e;
          });
      await load();
    },
    isTerminal ? 0 : 5000,
    [taskId],
  );

  // ── worker (intent) session list — paged, poll first page lightly ───────────────
  usePolling(
    async (active) => {
      // 只拉第一页，不动本地状态。清空会让 worker 列表在请求返回前空一帧（右侧面板
      // 同时回落到主 Agent），还会把 displaced 保留逻辑和用户翻出来的 olderIntents
      // 一起抹掉。切任务时的重置在下面的 taskId effect 里做。
      const load = () =>
        api
          .intentsPage(taskId, 0, 300)
          .then((r) => {
            if (!active()) return;
            const freshIds = new Set(r.items.map((item) => item.id));
            const oldestFreshId = r.items.reduce((minimum, item) => Math.min(minimum, Number(item.id)), Infinity);
            const displaced = r.hasMore
              ? firstIntentsRef.current.filter((item) => !freshIds.has(item.id) && Number(item.id) < oldestFreshId)
              : [];
            if (displaced.length > 0) {
              setOlderIntents((previous) => {
                const byId = new Map(previous.map((item) => [item.id, item]));
                for (const item of displaced) byId.set(item.id, item);
                return [...byId.values()];
              });
            }
            firstIntentsRef.current = r.items;
            setIntents(r.items);
            setFirstIntentsHasMore(r.hasMore);
          })
          .catch((e) => {
            if (active()) throw e;
          });
      await load();
    },
    isTerminal ? 0 : 5000,
    [taskId],
  );

  const loadOlderIntents = React.useCallback(() => {
    if (loadingOlderIntents) return;
    const all = [...intents, ...olderIntents];
    const minId = all.reduce((m, n) => Math.min(m, Number(n.id)), Infinity);
    if (!Number.isFinite(minId)) return;
    setLoadingOlderIntents(true);
    api
      .intentsPage(taskId, minId, 300)
      .then((r) => {
        setOlderIntents((prev) => {
          const seen = new Set([...intents, ...prev].map((n) => n.id));
          return [...prev, ...r.items.filter((n) => !seen.has(n.id))];
        });
        setOlderIntentsHasMore(r.hasMore);
        setHasLoadedOlderIntentsPage(true);
      })
      .catch(() => {
        // A later manual retry can fetch this page again.
      })
      .finally(() => setLoadingOlderIntents(false));
  }, [taskId, intents, olderIntents, loadingOlderIntents]);

  // Combined, de-duplicated worker list (newest first page + older loaded pages).
  const allIntents = React.useMemo(() => {
    const byId = new Map<string, TaskNode>();
    for (const n of olderIntents) byId.set(n.id, n);
    for (const n of intents) byId.set(n.id, n); // fresh poll wins over older snapshot
    return [...byId.values()].sort((a, b) => Number(b.id) - Number(a.id));
  }, [intents, olderIntents]);
  const intentAssetsByID = React.useMemo(() => {
    const grouped = new Map<string, IntentAsset[]>();
    for (const asset of intentAssets) {
      const key = String(asset.intent_id);
      const current = grouped.get(key);
      if (current) current.push(asset);
      else grouped.set(key, [asset]);
    }
    return grouped;
  }, [intentAssets]);

  const rawLocated = focusSession ?? retainedSession;
  React.useEffect(() => {
    if (MOCK || rawLocated?.role !== "worker" || !rawLocated.intent_id) return;
    if (allIntents.some((n) => n.id === rawLocated.intent_id)) return;
    if (locatedNode?.taskId === taskId && locatedNode.node.id === rawLocated.intent_id) return;
    let cancelled = false;
    api
      .explorationNode(rawLocated.intent_id, taskId)
      .then((node) => {
        if (!cancelled && node?.id === rawLocated.intent_id) setLocatedNode({ taskId, node });
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [allIntents, locatedNode, rawLocated, taskId]);

  const activeLocatedNode =
    locatedNode?.taskId === taskId && locatedNode.node.id === rawLocated?.intent_id ? locatedNode.node : undefined;
  const resolvedLocated = React.useMemo(
    () =>
      rawLocated && activeLocatedNode
        ? {
            ...intentToSession(activeLocatedNode),
            id: rawLocated.id,
            live: false,
          }
        : rawLocated,
    [rawLocated, activeLocatedNode],
  );

  const visibleIntents = React.useMemo(() => visibleWorkerIntents(allIntents), [allIntents]);
  // One independent Worker session per intent (paged past 300), excluding deleted intents.
  const workerSessions = React.useMemo(() => visibleIntents.map(intentToSession), [visibleIntents]);
  const intentsHasMore = hasLoadedOlderIntentsPage ? olderIntentsHasMore : firstIntentsHasMore;

  const metaIntents = React.useMemo(() => {
    if (!activeLocatedNode || allIntents.some((n) => n.id === activeLocatedNode.id)) return allIntents;
    return [...allIntents, activeLocatedNode];
  }, [allIntents, activeLocatedNode]);

  // For each worker session (intent), derive the display title from the intent
  // payload summary. Also store the full TaskNode for the hover-JSON tooltip.
  const sessionMeta = React.useMemo(() => {
    const map = new Map<string, { title: string; json: unknown; deleted: boolean; deleteReason: string }>();
    for (const node of metaIntents) {
      let title = `Intent ${node.id}`;
      let parsedPayload: unknown = node.payload;
      // 假删除:意图 state='deleted',删除原因在独立字段 delete_reason 上。
      const deleted = node.state === "deleted";
      const deleteReason = node.delete_reason ?? "";
      if (node.payload) {
        try {
          const p = JSON.parse(node.payload);
          parsedPayload = p;
          if (p?.summary) title = String(p.summary);
        } catch {
          title = node.payload.trim() || title;
        }
      }
      const json = { ...node, payload: parsedPayload };
      map.set(node.id, { title, json, deleted, deleteReason });
    }
    return map;
  }, [metaIntents]);

  // Returns true if any pending intercept belongs to this session.
  // Worker agent_name format: "work#N · #intentID". Main/planner match by role key.
  const hasPendingForSession = React.useCallback(
    (s: Session): boolean => {
      if (s.inherited) return false;
      if (!pendingIntercepts.length) return false;
      if (s.role === "mainagent") return pendingIntercepts.some((r) => r.agent_name === "mainagent");
      if (s.role === "planner") return pendingIntercepts.some((r) => r.agent_name === "planner");
      if (s.role === "verifier") return pendingIntercepts.some((r) => r.agent_name === "verifier");
      // Worker: extract intent ID from "worker#<intentID> · #<intentID>" / "work#N · #<intentID>" / "worker#<intentID>"
      return pendingIntercepts.some((r) => {
        const m = r.agent_name.match(/(?:·\s*#|^worker#)(\d+)$/);
        return m ? m[1] === s.intent_id : false;
      });
    },
    [pendingIntercepts],
  );

  // Liveness from each session's last-seen activity time (kept fresh by the 1.5s tick).
  const recentLive = React.useCallback(
    (key: string) => {
      const ts = store[key]?.lastTs;
      if (!ts) return false;
      const t = Date.parse(ts);
      return t > 0 && Date.now() - t < STREAM_WINDOW_MS;
    },
    [store],
  );
  const currentMainKey = mainSessionKey(currentSeg);
  const planItems = store.plan?.items ?? [];
  const planLast = planItems[planItems.length - 1];
  const planSettled =
    !!planLast &&
    (planLast.kind === "result" ||
      (planLast.kind === "text" &&
        (planLast.is_error || planLast.summary === "（本轮规划已停止，可继续发送下一条提示）")));
  const plannerLive = !planSettled && (plannerRunningState ?? recentLive("plan"));
  const verifierLive = recentLive("verify");

  // 只在「有东西正在流式」时才需要周期性重渲染：没有活的会话时，「活」这个渲染期判断
  // （recentLive 读 Date.now()）不会随时间改变，周期重渲染纯属浪费。此前是无条件每 1.5
  // 秒重渲染整个 hook——40 次/分钟，每次都把全部派生值重建一遍，而任务详情页大部分时间
  // 是没东西在跑的。
  // intervalMs=0 是 usePolling 的「只跑一次不重复」：不排下一次，也就彻底不再重渲染。
  // 有新活动进来（store 变化）会重新渲染，那时 anyLive 转真、那个 1.5 秒的 tick 自己接回来。
  const anyLive =
    sending ||
    plannerSending ||
    mainChatRunning === true ||
    plannerLive ||
    Object.keys(store).some((k) => k !== "plan" && recentLive(k));
  usePolling(() => setTick((t) => t + 1), anyLive ? 1500 : 0);

  // Which main segment is streaming RIGHT NOW. A main turn is serialized per task, so at
  // most one segment is live. Gate on the real running flag (sending / mainChatRunning)
  // rather than "recent activity", and drop it the moment the turn's terminal record
  // (kind='result', or an error) lands — otherwise the badge lingers for STREAM_WINDOW_MS
  // after the agent already finished. null = nothing running.
  const liveMainSeg = React.useMemo<number | null>(() => {
    if (!(sending || mainChatRunning)) return null;
    // the streaming segment is the one with the freshest activity (incl. the just-sent turn)
    let seg = currentSeg;
    let bestTs = -1;
    for (const m of mainSegs) {
      const raw = store[mainSessionKey(m.seq)]?.lastTs;
      const ts = raw ? Date.parse(raw) : -1;
      if (ts > bestTs) {
        bestTs = ts;
        seg = m.seq;
      }
    }
    const items = store[mainSessionKey(seg)]?.items ?? [];
    const last = items[items.length - 1];
    if (last && (last.kind === "result" || (last.kind === "text" && last.is_error))) return null;
    return seg;
  }, [sending, mainChatRunning, mainSegs, store, currentSeg]);

  // Every main-agent segment is an independent, interactive session (like the top-level
  // chat conversations) — you can talk in any of them, newest-first.
  const mainSessions = React.useMemo<Session[]>(
    () =>
      mainSegs.map((m) => ({
        id: mainSessionId(m.seq),
        role: "mainagent",
        title: mainSessionTitle(m.seq),
        status: "running",
        live: m.seq === liveMainSeg,
        last_activity: m.created_at,
        seg: m.seq,
      })),
    [mainSegs, liveMainSeg],
  );

  const { sessions, grouped } = React.useMemo(
    () =>
      buildSessionList({
        mainSessions,
        plannerSession: { ...PLANNER_SESSION, live: plannerLive },
        verifierSession: { ...VERIFIER_SESSION, live: verifierLive },
        workerSessions,
        systemSession: SYSTEM_SESSION,
        locatedSession: resolvedLocated,
      }),
    [mainSessions, plannerLive, verifierLive, workerSessions, resolvedLocated],
  );

  const active = sessions.find((s) => s.id === activeId) ?? MAIN_SESSION;
  const side = useSideQuestions(
    active.role === "mainagent"
      ? `/api/tasks/${taskId}/chat`
      : active.role === "worker" && !active.inherited && active.intent_id
        ? `/api/tasks/${taskId}/intents/${active.intent_id}`
        : null,
  );
  const isMain = active.role === "mainagent";
  const isPlanner = active.role === "planner";
  const isSystem = active.role === "system";
  const activeKey = keyForSession(active);
  const activeState = store[activeKey];
  // A main turn is serialized per task (chat lock), so "busy" is task-wide: while any
  // main segment is mid-turn the active composer is disabled. Clear it the moment the
  // active session's terminal record (kind='result', or an error) lands, so the input
  // re-enables immediately instead of waiting for the next chat-status poll.
  const activeItems = activeState?.items ?? [];
  const activeLast = activeItems[activeItems.length - 1];
  const activeSettled =
    !!activeLast &&
    (activeLast.kind === "result" ||
      (activeLast.kind === "text" &&
        (activeLast.is_error || activeLast.summary === "（本轮对话已停止，可继续发送下一条指令）")));
  const runningMainSeg = mainRunningSeg ?? liveMainSeg;
  const mainSteerBlocked =
    isMain &&
    mainChatRunning === true &&
    (!mainSteerable || (runningMainSeg !== null && (active.seg ?? 0) !== runningMainSeg));
  const mainBusy = isMain && (sending || mainChatRunning === true || (!activeSettled && recentLive(activeKey)));
  const plannerBusy = isPlanner && (plannerSending || plannerLive);
  // 折叠态（手机端）标题栏要替代整张列表：显示当前会话名 + 其它会话的未读合计，
  // 否则收起后既不知道自己在看哪个会话，也看不到别处有新消息。
  const activeDisplayTitle =
    (active.role === "worker" ? sessionMeta.get(active.intent_id ?? "")?.title : "") || active.title;
  const hiddenUnread = React.useMemo(
    () => Object.entries(store).reduce((sum, [key, s]) => (key === activeKey ? sum : sum + s.unread), 0),
    [store, activeKey],
  );

  // Keep the SSE dispatcher's notion of the active session current, and lazily load
  // + clear unread whenever the active session changes.
  // biome-ignore lint/correctness/useExhaustiveDependencies: cache updates must not reactivate the current session.
  React.useEffect(() => {
    activeKeyRef.current = activeKey;
    const st = store[activeKey];
    if (!st || (!st.loaded && !st.loading)) {
      loadSession(activeKey);
    } else if (st.unread) {
      patchStore(activeKey, (s) => ({ ...s, unread: 0 }));
    }
  }, [activeKey]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: mainBusy and plannerBusy refresh session cost as turns finish.
  React.useEffect(() => {
    if (!isMain && !isPlanner) return;
    let alive = true;
    const targetSession = activeKey;
    api
      .tokensByModel(taskId, targetSession)
      .then((r) => {
        if (!alive) return;
        setSessionCostModels({ scope: `${taskId}|${targetSession}`, models: r.models });
      })
      .catch(() => {
        // 单会话成本台账不可用时保留当前展示。
      });
    return () => {
      alive = false;
    };
  }, [taskId, activeKey, isMain, isPlanner, mainBusy, plannerBusy]);

  // MAX_KEEP bounds one session; this bounds the whole open-session set.
  // Check at most every two seconds: summing every session on every SSE frame
  // would make the memory guard itself a source of render work.
  const capCheckedAtRef = React.useRef(0);
  // biome-ignore lint/correctness/useExhaustiveDependencies: store updates drive throttled session eviction checks.
  React.useEffect(() => {
    const now = Date.now();
    if (now - capCheckedAtRef.current < 2000) return;
    capCheckedAtRef.current = now;
    setStore((prev) => capSessionStore(prev, activeKeyRef.current));
  }, [store]);

  const focusKey = approvalFocus.state?.source?.session;
  const loadFocusPage = React.useCallback(
    (before: number) => api.activityHistory(taskId, focusKey ?? "main", before, PAGE),
    [taskId, focusKey],
  );
  const mergeFocusPage = React.useCallback(
    (page: { items: Activity[]; hasMore: boolean }) => {
      if (!focusKey) return;
      patchStore(focusKey, (s) => {
        const items = mergeBySeq(page.items, s.items);
        return { ...s, items, hasMore: page.hasMore, earliestSeq: items[0]?.seq ?? s.earliestSeq };
      });
    },
    [focusKey, patchStore],
  );
  const focusHistory = useApprovalHistory(
    approvalFocus.state?.source,
    !!focusKey && !!store[focusKey]?.loaded,
    focusKey ? (store[focusKey]?.items ?? []) : [],
    loadFocusPage,
    mergeFocusPage,
  );
  React.useEffect(() => {
    if (approvalFocus.state) atBottomRef.current = false;
  }, [approvalFocus.state]);

  // Main agent is the human↔orchestrator CONSOLE: only the conversation (user msgs +
  // the main agent's own replies/steps). Planner session shows planner steps; a
  // worker session shows only its intent's activity, led by the intent objective.
  const activity = React.useMemo(() => {
    const items = activeState?.items ?? [];
    // The main-agent console renders purely from server data: the human turn is
    // persisted+broadcast by the backend BEFORE it returns, so it arrives over the
    // same SSE stream (worker="mainagent") as every agent step — no client-side
    // optimistic echo, hence no fabricated seq that could collide with real DB ids.
    if (isMain) return items;
    if (isPlanner || isSystem) return items;
    // Skip synthetic header only when legacy slot rows already contain a backend "intent" boundary.
    if (items.some((a) => a.kind === "intent")) return items;
    const intentTitle = sessionMeta.get(active.intent_id ?? "")?.title ?? active.title;
    const intentMsg: Activity = {
      seq: -1, // sorts/leads before any real step (real seq ≥ 0)
      worker: items[0]?.worker ?? active.id, // reuse the lane so no worker chips appear
      ts: active.last_activity || "",
      kind: "intent", // LLM-generated objective — rendered as a distinct (non-human) bubble
      summary: intentTitle,
      source_task_id: active.source_task_id,
      inherited: active.inherited,
    };
    return [intentMsg, ...items];
  }, [
    isMain,
    isPlanner,
    isSystem,
    activeState,
    active.id,
    active.title,
    active.last_activity,
    active.source_task_id,
    active.inherited,
    sessionMeta,
    active.intent_id,
  ]);

  // seq of this session's most-recent TodoWrite call — for the Todo popover.
  const latestTodoSeq = React.useMemo(() => {
    for (let i = activity.length - 1; i >= 0; i--) {
      const a = activity[i];
      if (a.kind === "tool_use" && a.tool === "TodoWrite") return a.seq;
    }
    return null;
  }, [activity]);

  // Persisted result totals come from the backend's full activity history. Only
  // the latest unfinished usage frame is added client-side, so partial history
  // pages cannot undercount completed runs or double-count the active one.
  // 快照与 SSE 按 seq 合并，与当前打开了哪些会话无关。
  const liveAccounting = React.useMemo(() => projectTokenAccounting(tokenAccounting), [tokenAccounting]);
  const taskTokens = tokenAccounting.snapshot?.total ?? null;
  const sessionTokens = liveAccounting.sessions;
  const tokenForSession = React.useCallback(
    (key: string): TokenTotal =>
      sessionTokens[key] ?? {
        input_tokens: 0,
        output_tokens: 0,
        cache_read_tokens: 0,
        cache_write_tokens: 0,
      },
    [sessionTokens],
  );
  const activeTokens = tokenForSession(activeKey);
  const liveTaskTokens = liveAccounting.total;
  const taskCost = React.useMemo(
    () => formatTaskCostSummary(summarizeModelTokens(modelTokens), { compact: true }),
    [modelTokens],
  );
  const sessionScope = `${taskId}|${activeKey}`;
  const sessionCost = React.useMemo(
    () =>
      isMain || isPlanner
        ? formatTaskCostSummary(
            summarizeModelTokens(sessionCostModels.scope === sessionScope ? sessionCostModels.models : []),
            { compact: true },
          )
        : undefined,
    [isMain, isPlanner, sessionCostModels, sessionScope],
  );
  const tokenTotal = {
    i: activeTokens.input_tokens,
    o: activeTokens.output_tokens,
    cr: activeTokens.cache_read_tokens,
    any:
      activeTokens.input_tokens +
        activeTokens.output_tokens +
        activeTokens.cache_read_tokens +
        activeTokens.cache_write_tokens >
      0,
  };

  // Run duration = span from this session's first step to its last (for a live
  // session, "now" so it ticks up — the 1.5s setTick above re-renders it).
  // 运行时长 = 首步 → 末步。首步优先用服务端给的**整个会话**首步时间：
  // 历史是倒序分页的，只加载最近 N 步时，用窗口内最早一条会把时长算短。
  // 末步取已加载窗口的最大时间（较新的页总在窗口里，不会失真）。
  const runDuration = React.useMemo(() => {
    let min = activeState?.firstTs ? Date.parse(activeState.firstTs) : Infinity;
    let max = 0;
    for (const a of activity) {
      const t = Date.parse(a.ts);
      if (!Number.isFinite(t)) continue;
      if (t < min) min = t;
      if (t > max) max = t;
    }
    if (!Number.isFinite(min) || max === 0) return null;
    const end = active.live ? Date.now() : max;
    return Math.max(0, end - min);
  }, [activity, active.live, activeState?.firstTs]);

  // ---- transcript auto-scroll (open → bottom; stick to bottom unless scrolled up) ----
  const contentRef = React.useRef<HTMLDivElement | null>(null);
  // 程序化滚动期间忽略 scroll 事件：否则内容增长时的 scroll anchoring 会把
  // atBottom 误判成 false，后续流式更新就再也不自动跟底（用户要刷新才看到新内容）。
  const programmaticScrollRef = React.useRef(false);
  const viewport = React.useCallback(
    () => (contentRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null) ?? null,
    [],
  );
  const scrollToBottom = React.useCallback(() => {
    const vp = viewport();
    if (!vp) return;
    programmaticScrollRef.current = true;
    vp.scrollTop = vp.scrollHeight;
    requestAnimationFrame(() => {
      programmaticScrollRef.current = false;
    });
  }, [viewport]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally rebinds the scroll listener.
  React.useEffect(() => {
    const vp = viewport();
    if (!vp) return;
    const onScroll = () => {
      if (programmaticScrollRef.current) return;
      if (approvalFocus.state && !focusHistory.ready) return;
      atBottomRef.current = vp.scrollTop + vp.clientHeight >= vp.scrollHeight - 120;
      if (vp.scrollTop <= 80) loadEarlier(activeKeyRef.current, viewport); // near top → older page
    };
    vp.addEventListener("scroll", onScroll, { passive: true });
    return () => vp.removeEventListener("scroll", onScroll);
  }, [viewport, activeId, loadEarlier, approvalFocus.state, focusHistory.ready]);
  // open/switch a session → jump to the latest (bottom)
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally scrolls a newly selected session.
  React.useLayoutEffect(() => {
    if (!approvalFocus.state) {
      atBottomRef.current = true;
      scrollToBottom();
    }
  }, [activeId, viewport, approvalFocus.state, scrollToBottom]);
  // new activity → stick to bottom only if the user is already pinned there
  // biome-ignore lint/correctness/useExhaustiveDependencies: activity growth intentionally drives live-edge scrolling.
  React.useLayoutEffect(() => {
    if (approvalFocus.state || !atBottomRef.current) return;
    scrollToBottom();
  }, [activity, viewport, approvalFocus.state, scrollToBottom]);
  // Lazy detail loads (AnswerBlock / ToolBlock / Markdown) grow the content AFTER the
  // activity array settles, WITHOUT changing its reference — so the layout effects
  // above never re-fire and a freshly opened session would leave its last message
  // scrolled partly off-screen (the final answer expands from a one-line summary to
  // full markdown below the fold). A ResizeObserver re-pins to the bottom on any
  // height change while the user is still at the bottom, so opening the main agent
  // lands on the last message fully shown. contentRef's div is always mounted, so the
  // observer catches the transcript mounting + each detail expanding.
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally rebinds the observer to the new session's content.
  React.useEffect(() => {
    const el = contentRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      if (approvalFocus.state || !atBottomRef.current) return;
      scrollToBottom();
    });
    ro.observe(el);
    // 流式正文可能只改文本节点、不改变 activity 数组引用；MutationObserver 兜底。
    const mo =
      typeof MutationObserver === "undefined"
        ? null
        : new MutationObserver(() => {
            if (approvalFocus.state || !atBottomRef.current) return;
            scrollToBottom();
          });
    mo?.observe(el, { childList: true, subtree: true, characterData: true });
    return () => {
      ro.disconnect();
      mo?.disconnect();
    };
  }, [activeId, viewport, approvalFocus.state, scrollToBottom]);

  function stop() {
    if (stopping) return;
    setStopping(true);
    chatStatusRequestRef.current++;
    void api
      .stopChat(taskId)
      .then((res) => {
        if (res.status === "idle") {
          chatStatusRequestRef.current++;
          setMainChatRunning(false);
          setMainRunningSeg(null);
          setMainSteerable(true);
        }
      })
      .catch((e) => {
        toast.error(`停止失败：${(e as Error).message || "请稍后重试"}`);
      })
      .finally(() => setStopping(false));
  }

  function send() {
    const text = input.trim();
    const atts = attachments;
    if (side.handleCommand(text, () => setInput(""))) return;
    if ((!text && atts.length === 0) || sending || mainSteerBlocked) return;
    const targetSeg = active.seg ?? 0;
    if (text) rememberInputHistory(`task:${taskId}:${active.id}`, text);
    // No optimistic echo: the backend persists+broadcasts the human turn before it
    // returns, so it streams back over SSE (worker="mainagent") with its real DB
    // seq — the transcript renders it from server data like every other step. Clear
    // the composer eagerly for responsiveness; restore it if the send fails.
    setInput("");
    setAttachments([]);
    setSending(true);
    chatStatusRequestRef.current++;
    api
      .chat(text, taskId, atts.length > 0 ? atts : undefined, targetSeg)
      .then(({ mode, steered, seg }) => {
        chatStatusRequestRef.current++;
        const runningNow = mode === "llm" || mode === "steered" || Boolean(steered);
        setMainChatRunning(runningNow);
        setMainRunningSeg(runningNow ? (seg ?? targetSeg) : null);
        setMainSteerable(mode !== "vision" && mode !== "rule");
        if (steered) {
          toast.success("实时引导已投递：主 Agent 将在下一步动作前或本轮收束前读取并调整");
        }
      })
      .catch((e) => {
        setInput(text); // restore so the user doesn't lose their text / attachments
        setAttachments(atts);
        toast.error(`发送失败：${(e as Error).message || "请稍后重试"}`);
      })
      .finally(() => setSending(false));
  }

  function stopPlanner() {
    if (plannerStopping) return;
    setPlannerStopping(true);
    plannerStatusRequestRef.current++;
    void api
      .stopPlanner(taskId)
      .then((res) => {
        if (res.status === "idle") {
          plannerStatusRequestRef.current++;
          setPlannerRunningState(false);
        }
      })
      .catch((e) => {
        toast.error(`停止失败：${(e as Error).message || "请稍后重试"}`);
      })
      .finally(() => setPlannerStopping(false));
  }

  async function resetPlannerContext() {
    if (resettingPlanner) return;
    setResettingPlanner(true);
    plannerStatusRequestRef.current++;
    try {
      const res = await api.resetPlannerContext(taskId, clearPlannerTodos);
      plannerStatusRequestRef.current++;
      setPlannerRunningState(res.running);
      setConfirmResetPlanner(false);
      setClearPlannerTodos(false);
      if (res.woken) {
        toast.success(`已清空 Planner 上下文（#${res.context_seg}），正在以干净上下文继续规划`);
      } else {
        toast.success(`已清空 Planner 上下文（#${res.context_seg}），后续将以干净上下文启动`);
      }
    } catch (e) {
      toast.error(`清空失败：${(e as Error).message || "请稍后重试"}`);
    } finally {
      setResettingPlanner(false);
    }
  }

  function sendPlannerChat() {
    const message = plannerMessage.trim();
    if (!message || plannerSending) return;
    if (workerMessageCharCount(message) > MAX_WORKER_MESSAGE_CHARS) {
      toast.error(`消息不能超过 ${MAX_WORKER_MESSAGE_CHARS} 个字符`);
      return;
    }
    rememberInputHistory(`task:${taskId}:planner`, message);
    const reqId = newWorkerMessageRequestID();
    setPlannerMessage("");
    setPlannerSending(true);
    plannerStatusRequestRef.current++;
    api
      .sendPlannerMessage(taskId, message, reqId)
      .then((result) => {
        plannerStatusRequestRef.current++;
        setPlannerRunningState(result.running);
        if (result.steered) {
          toast.success("实时提示已投递：Planner 将在下一步动作前或本轮收束前读取并调整");
        }
      })
      .catch((e) => {
        setPlannerMessage(message);
        toast.error(`发送失败：${(e as Error).message || "请稍后重试"}`);
      })
      .finally(() => setPlannerSending(false));
  }

  function sendWorkerChat() {
    const intentId = active.intent_id;
    const message = workerMessage.trim();
    if (side.handleCommand(message, () => setWorkerMessage(""))) return;
    // 运行中 = 实时注入（下一步动作前生效，拦掉那一次工具调用让模型改道）；
    // 已暂停 / 已中断（blocked/exhausted/stopped/no_output）= 从原会话续发。
    // 其余状态（done/negative/out-of-scope 等）是有结论的收场，不发。
    const steer = active.status === "running";
    const canResume = active.status === "paused" || isResumableWorkerStatus(active.status);
    if (!intentId || active.inherited || (!steer && !canResume) || workerMessageSending || !message) return;
    if (workerMessageCharCount(message) > MAX_WORKER_MESSAGE_CHARS) {
      toast.error(`消息不能超过 ${MAX_WORKER_MESSAGE_CHARS} 个字符`);
      return;
    }
    rememberInputHistory(`task:${taskId}:${active.id}`, message);
    const requestId = workerMessageRequestId || newWorkerMessageRequestID();
    if (!workerMessageRequestId) setWorkerMessageRequestId(requestId);
    setWorkerMessageSending(true);
    api
      .sendWorkerMessage(taskId, intentId, message, requestId)
      .then((result) => {
        // The server records the user turn and streams the run over SSE, so there is
        // no optimistic insert: the message and the continuation arrive live.
        patchIntentState(intentId, result.state);
        setWorkerMessage("");
        setWorkerMessageRequestId("");
        const workerNo = sessionWorkerNo(active) ?? intentId;
        toast.success(
          result.steered
            ? `提示已投递：Worker #${workerNo} 下一次动作前生效（那一次动作会被拦下、据此改道）`
            : active.status === "paused"
              ? `消息已发送给 Worker #${workerNo}，已立即继续执行`
              : `消息已发送给 Worker #${workerNo}，已从原会话继续执行`,
        );
      })
      .catch((error) => {
        toast.error(`发送失败：${(error as Error).message || "请稍后重试"}`);
      })
      .finally(() => setWorkerMessageSending(false));
  }

  const mainLoaded = !!store[currentMainKey]?.loaded;
  // 发送键位由系统设置决定（localStorage），默认 Enter 发送。
  const sendMode = useChatSendMode();
  // What the transcript pane should show for the active session.
  const showLoader = !activeState || (activeState.loading && !activeState.loaded);
  const resolutionForSession = (session: Session): TaskLLMResolution | undefined => {
    if (!llmResolutions || session.inherited || session.role === "system") return undefined;
    if (session.role === "mainagent") return llmResolutions.mainagent;
    if (session.role === "planner") return llmResolutions.planner;
    return llmResolutions.worker;
  };
  const activeResolution = resolutionForSession(active);
  const activeAssets =
    active.role === "worker" && active.intent_id ? intentAssetsByID.get(active.intent_id) : undefined;

  return {
    approvalFocus,
    selectedSessionId,
    setActiveId,
    focusSession,
    locatedSession,
    setLocatedSession,
    retainedSession,
    activeId,
    mainSegs,
    setMainSegs,
    currentSeg,
    setCurrentSeg,
    creatingMain,
    setCreatingMain,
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
    setStore,
    intents,
    setIntents,
    intentAssets,
    setIntentAssets,
    olderIntents,
    setOlderIntents,
    firstIntentsHasMore,
    setFirstIntentsHasMore,
    olderIntentsHasMore,
    setOlderIntentsHasMore,
    hasLoadedOlderIntentsPage,
    setHasLoadedOlderIntentsPage,
    loadingOlderIntents,
    setLoadingOlderIntents,
    input,
    setInput,
    sending,
    setSending,
    stopping,
    setStopping,
    mainChatRunning,
    setMainChatRunning,
    controllingIntent,
    setControllingIntent,
    cancelIntent,
    setCancelIntent,
    cancelReason,
    setCancelReason,
    deleteMode,
    setDeleteMode,
    workerMessage,
    setWorkerMessage,
    workerMessageRequestId,
    setWorkerMessageRequestId,
    workerMessageSending,
    setWorkerMessageSending,
    attachments,
    setAttachments,
    uploading,
    setUploading,
    fileInputRef,
    patchIntentState,
    controlWorker,
    sseLive,
    setSseLive,
    taskTokens,
    liveTaskTokens,
    taskCost,
    sessionTokens,
    llmResolutions,
    setLLMResolutions,
    pendingIntercepts,
    setPendingIntercepts,
    snapshotRef,
    esRef,
    activeKeyRef,
    atBottomRef,
    llmToastSeqRef,
    chatStatusRequestRef,
    firstIntentsRef,
    requestsRef,
    loadingKeysRef,
    patchStore,
    loadSession,
    retrySession,
    loadEarlier,
    loadOlderIntents,
    allIntents,
    intentAssetsByID,
    workerSessions,
    intentsHasMore,
    sessionMeta,
    hasPendingForSession,
    recentLive,
    currentMainKey,
    plannerLive,
    liveMainSeg,
    mainSessions,
    sessions,
    grouped,
    active,
    side,
    isMain,
    isPlanner,
    isSystem,
    activeKey,
    activeState,
    activeItems,
    activeLast,
    activeSettled,
    mainBusy,
    mainRunningSeg: runningMainSeg,
    mainSteerBlocked,
    plannerBusy,
    activeDisplayTitle,
    hiddenUnread,
    focusKey,
    loadFocusPage,
    mergeFocusPage,
    focusHistory,
    activity,
    latestTodoSeq,
    tokenForSession,
    activeTokens,
    sessionCost,
    tokenTotal,
    runDuration,
    contentRef,
    viewport,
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
    resolutionForSession,
    activeResolution,
    activeAssets,
    pickFiles,
    createMainSession,
    deleteMainSession,
  };
}
