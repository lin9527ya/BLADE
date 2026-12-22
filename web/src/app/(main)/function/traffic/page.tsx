"use client";

import * as React from "react";

import {
  ArrowDownWideNarrowIcon,
  ArrowUpNarrowWideIcon,
  DownloadIcon,
  EraserIcon,
  FilterXIcon,
  ListChecksIcon,
  Loader2Icon,
  RadioTowerIcon,
  SearchIcon,
  ShieldAlertIcon,
  SmartphoneIcon,
  TerminalIcon,
  Trash2Icon,
} from "lucide-react";
import { toast } from "sonner";

import { CopyLinkButton } from "@/components/copy-link-button";
import { EmptyState } from "@/components/empty-state";
import { HttpCodeBlock } from "@/components/http-code-block";
import { LinkTrafficDialog } from "@/components/link-traffic-dialog";
import { PageHeader } from "@/components/page-sections";
import { TablePagination } from "@/components/table-pagination";
import { TrafficBlobBar } from "@/components/traffic-evidence-viewer";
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
import { Card } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { SortableHead } from "@/components/ui/sortable-head";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { ViewportFill } from "@/components/viewport-fill";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import { rawHttpToCurl } from "@/lib/http-curl";
import { trafficSourceLabel } from "@/lib/mobile-utils";
import { useStoredSortPreference } from "@/lib/sort-preference";
import type {
  MobileSetupInfo,
  PinningAlert,
  TrafficDetail,
  TrafficExchange,
  TrafficHost,
  TrafficResp,
} from "@/lib/types";
import { readUrlView, useUrlViewPopState, useUrlViewSync } from "@/lib/url-view";
import { cn, copyText } from "@/lib/utils";

function fmtTime(ts: string) {
  return new Date(ts).toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function fmtBytes(n: number) {
  if (n <= 0) return "0 B";
  // GB matters for the reclaimed-space figure a full purge reports; a capture-heavy
  // instance can hand back several.
  const units = ["B", "KB", "MB", "GB"];
  const i = Math.min(Math.floor(Math.log(n) / Math.log(1024)), units.length - 1);
  const v = n / 1024 ** i;
  return `${i === 0 ? v : v.toFixed(1)} ${units[i]}`;
}

function statusTone(status: number) {
  if (status >= 500) return "text-red-500";
  if (status >= 400) return "text-amber-500";
  if (status >= 300) return "text-blue-500";
  if (status >= 200) return "text-emerald-500";
  return "text-muted-foreground";
}

function MethodBadge({ method }: { method: string }) {
  return <Badge className="shrink-0 font-mono">{method}</Badge>;
}

// Older captures may predate Host persistence because net/http keeps Host
// outside Request.Header. Fill it for display while newly recorded traffic is
// fixed at the recorder layer as well.
function requestWithHost(raw: string, exchange: TrafficExchange): string {
  if (!raw.trim() || /^host\s*:/im.test(raw)) return raw;
  let host = exchange.host;
  try {
    host = new URL(exchange.url).host || host;
  } catch {
    // Relative or legacy URLs fall back to the indexed host.
  }
  const newline = raw.includes("\r\n") ? "\r\n" : "\n";
  const firstLineEnd = raw.indexOf(newline);
  if (firstLineEnd < 0) return `${raw}${newline}Host: ${host}`;
  return `${raw.slice(0, firstLineEnd + newline.length)}Host: ${host}${newline}${raw.slice(firstLineEnd + newline.length)}`;
}

// Fixed method set (server filters exact-match); avoids deriving options from a
// single page, which would only ever list the methods on that page.
const METHODS = ["GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS", "WS", "SSE"];
const PAGE_SIZES = [25, 50, 100, 200];
type HostCountSortDirection = "asc" | "desc";

// Server-sortable columns. The list is sent to the backend verbatim as `sort`,
// which whitelists these same names, so keep them in sync with traffic.Page.
const SORT_FIELDS = ["ts", "status", "resp_len"] as const;
type SortField = (typeof SORT_FIELDS)[number];
const SORT_STORAGE_KEY = "traffic-sort";

// Status-class buckets for the filter dropdown; the value is sent as `status`,
// which the backend reads as either an exact code or an "Nxx" class band.
const STATUS_BUCKETS = ["2xx", "3xx", "4xx", "5xx"];

// 流量页的可分享视图：目标/关键词/方法/高级筛选/页码/排序。
const TRAFFIC_URL_DEFAULTS = {
  host: "",
  q: "",
  method: "all",
  body: "",
  path: "",
  status: "all",
  resp_min: "",
  resp_max: "",
  page: "0",
  size: "50",
  sort: "ts",
  order: "desc",
};

export default function TrafficPage() {
  const [selectedFlows, setSelectedFlows] = React.useState<Set<string>>(() => new Set());
  const [linking, setLinking] = React.useState(false);
  const [exportingTraffic, setExportingTraffic] = React.useState<"" | "curl" | "har">("");
  const [maskExport, setMaskExport] = React.useState(true);
  const [page, setPage] = React.useState(0);
  const [size, setSize] = React.useState(50);
  const [host, setHost] = React.useState(""); // raw host input
  const [hostQ, setHostQ] = React.useState(""); // debounced → server
  const [query, setQuery] = React.useState(""); // raw free-text input
  const [queryQ, setQueryQ] = React.useState(""); // debounced → server
  const [method, setMethod] = React.useState("all");

  // Advanced filters (issue #177): response-body content, path, status class and
  // response-size range. Text inputs are debounced like host/query; the status
  // select applies immediately.
  const [body, setBody] = React.useState("");
  const [bodyQ, setBodyQ] = React.useState("");
  const [path, setPath] = React.useState("");
  const [pathQ, setPathQ] = React.useState("");
  const [statusFilter, setStatusFilter] = React.useState("all");
  const [sourceFilter, setSourceFilter] = React.useState("all");
  const [excludeNoise, setExcludeNoise] = React.useState(false);
  const [mobileModalOpen, setMobileModalOpen] = React.useState(false);
  const [mobileSetup, setMobileSetup] = React.useState<MobileSetupInfo | null>(null);
  const [mobileProxyBusy, setMobileProxyBusy] = React.useState(false);
  const [pinningAlerts, setPinningAlerts] = React.useState<PinningAlert[]>([]);
  const [respMin, setRespMin] = React.useState("");
  const [respMinQ, setRespMinQ] = React.useState("");
  const [respMax, setRespMax] = React.useState("");
  const [respMaxQ, setRespMaxQ] = React.useState("");
  const [sort, setSort] = useStoredSortPreference<SortField>(SORT_STORAGE_KEY, SORT_FIELDS, "ts", "desc");

  const [traffic, setTraffic] = React.useState<TrafficResp | null>(null);
  const [selected, setSelected] = React.useState<TrafficExchange | null>(null);
  const [detail, setDetail] = React.useState<TrafficDetail | null>(null);
  const [detailLoading, setDetailLoading] = React.useState(false);

  const [hosts, setHosts] = React.useState<TrafficHost[]>([]); // target picker
  const [selectedHosts, setSelectedHosts] = React.useState<string[]>([]); // checked in picker
  const [pickerOpen, setPickerOpen] = React.useState(false);
  const [hostCountSortDirection, setHostCountSortDirection] = React.useState<HostCountSortDirection>("desc");

  const [deleteMode, setDeleteMode] = React.useState<"filter" | "selected" | "all" | null>(null); // null = dialog closed
  const [deleting, setDeleting] = React.useState(false);
  const [reloadTick, setReloadTick] = React.useState(0); // manual refetch trigger
  const [urlHydrated, setUrlHydrated] = React.useState(false);
  const pageResetReady = React.useRef(false);

  React.useEffect(() => {
    const url = readUrlView(TRAFFIC_URL_DEFAULTS);
    setHost(url.host ?? "");
    setHostQ(url.host ?? "");
    setQuery(url.q ?? "");
    setQueryQ(url.q ?? "");
    const methodValue = url.method ?? "";
    setMethod(METHODS.includes(methodValue) ? methodValue : "all");
    setBody(url.body ?? "");
    setBodyQ(url.body ?? "");
    setPath(url.path ?? "");
    setPathQ(url.path ?? "");
    const statusValue = url.status ?? "";
    setStatusFilter(STATUS_BUCKETS.includes(statusValue) ? statusValue : "all");
    setRespMin(url.resp_min ?? "");
    setRespMinQ(url.resp_min ?? "");
    setRespMax(url.resp_max ?? "");
    setRespMaxQ(url.resp_max ?? "");
    const parsedPage = Number(url.page);
    if (Number.isFinite(parsedPage) && parsedPage >= 0) setPage(Math.floor(parsedPage));
    const parsedSize = Number(url.size);
    if (Number.isFinite(parsedSize) && parsedSize > 0) setSize(Math.floor(parsedSize));
    if (SORT_FIELDS.includes(url.sort as SortField)) {
      setSort({
        field: url.sort as SortField,
        direction: url.order === "asc" ? "asc" : "desc",
      });
    }
    setUrlHydrated(true);
  }, [setSort]);

  // Debounce both filters so we don't refetch on every keystroke.
  React.useEffect(() => {
    const t = setTimeout(() => setHostQ(host.trim()), 300);
    return () => clearTimeout(t);
  }, [host]);
  React.useEffect(() => {
    const t = setTimeout(() => setQueryQ(query.trim()), 300);
    return () => clearTimeout(t);
  }, [query]);
  React.useEffect(() => {
    const t = setTimeout(() => setBodyQ(body.trim()), 300);
    return () => clearTimeout(t);
  }, [body]);
  React.useEffect(() => {
    const t = setTimeout(() => setPathQ(path.trim()), 300);
    return () => clearTimeout(t);
  }, [path]);
  React.useEffect(() => {
    const t = setTimeout(() => setRespMinQ(respMin.trim()), 300);
    return () => clearTimeout(t);
  }, [respMin]);
  React.useEffect(() => {
    const t = setTimeout(() => setRespMaxQ(respMax.trim()), 300);
    return () => clearTimeout(t);
  }, [respMax]);

  const hasAdvancedFilter =
    Boolean(bodyQ || pathQ || respMinQ || respMaxQ) || statusFilter !== "all" || sourceFilter !== "all" || excludeNoise;
  const resetAdvancedFilters = () => {
    setBody("");
    setBodyQ("");
    setPath("");
    setPathQ("");
    setStatusFilter("all");
    setSourceFilter("all");
    setExcludeNoise(false);
    setRespMin("");
    setRespMinQ("");
    setRespMax("");
    setRespMaxQ("");
  };

  // Any filter/size/sort change resets to the first page.
  // biome-ignore lint/correctness/useExhaustiveDependencies: these values intentionally trigger a page reset.
  React.useEffect(() => {
    if (!urlHydrated) return;
    if (!pageResetReady.current) {
      pageResetReady.current = true;
      return;
    }
    setPage(0);
  }, [
    hostQ,
    queryQ,
    method,
    size,
    bodyQ,
    pathQ,
    statusFilter,
    sourceFilter,
    excludeNoise,
    respMinQ,
    respMaxQ,
    sort,
    urlHydrated,
  ]);

  useUrlViewSync(
    {
      host: hostQ,
      q: queryQ,
      method,
      body: bodyQ,
      path: pathQ,
      status: statusFilter,
      resp_min: respMinQ,
      resp_max: respMaxQ,
      page,
      size,
      sort: sort.field,
      order: sort.direction,
    },
    TRAFFIC_URL_DEFAULTS,
    urlHydrated,
  );

  useUrlViewPopState(() => {
    const url = readUrlView(TRAFFIC_URL_DEFAULTS);
    setHost(url.host ?? "");
    setHostQ(url.host ?? "");
    setQuery(url.q ?? "");
    setQueryQ(url.q ?? "");
    const methodValue = url.method ?? "";
    setMethod(METHODS.includes(methodValue) ? methodValue : "all");
    setBody(url.body ?? "");
    setBodyQ(url.body ?? "");
    setPath(url.path ?? "");
    setPathQ(url.path ?? "");
    const statusValue = url.status ?? "";
    setStatusFilter(STATUS_BUCKETS.includes(statusValue) ? statusValue : "all");
    setRespMin(url.resp_min ?? "");
    setRespMinQ(url.resp_min ?? "");
    setRespMax(url.resp_max ?? "");
    setRespMaxQ(url.resp_max ?? "");
    const parsedPage = Number(url.page);
    setPage(Number.isFinite(parsedPage) && parsedPage >= 0 ? Math.floor(parsedPage) : 0);
    const parsedSize = Number(url.size);
    setSize(Number.isFinite(parsedSize) && parsedSize > 0 ? Math.floor(parsedSize) : 50);
    if (SORT_FIELDS.includes(url.sort as SortField)) {
      setSort({
        field: url.sort as SortField,
        direction: url.order === "asc" ? "asc" : "desc",
      });
    }
  });

  // Load the current page. Auto-refresh only on page 0 (newest) so paging back
  // through history isn't yanked out from under the user.
  usePolling(
    async (alive) => {
      if (!urlHydrated) return;
      await Promise.all([
        api
          .traffic(page, size, hostQ, method, queryQ, {
            body: bodyQ,
            path: pathQ,
            status: statusFilter,
            source: sourceFilter,
            excludeNoise,
            respMin: respMinQ,
            respMax: respMaxQ,
            sort: sort.field,
            order: sort.direction,
          })
          .then((r) => {
            if (alive()) setTraffic(r);
          })
          .catch((e) => {
            // Keep the last successful snapshot, but let usePolling back off.
            if (alive()) throw e;
          }),
        api
          .trafficHosts()
          .then((r) => {
            if (alive()) setHosts(r.hosts ?? []);
          })
          .catch((e) => {
            // Keep the last successful host list, but let usePolling back off.
            if (alive()) throw e;
          }),
        api
          .trafficPinningAlerts()
          .then((r) => {
            if (alive()) setPinningAlerts(r.alerts ?? []);
          })
          .catch(() => {}),
      ]);
    },
    // 只在最新页自动刷新；往回翻历史不该被脚下抽走。
    page === 0 ? 5000 : 0,
    [
      page,
      size,
      hostQ,
      method,
      queryQ,
      bodyQ,
      pathQ,
      statusFilter,
      sourceFilter,
      excludeNoise,
      respMinQ,
      respMaxQ,
      sort,
      reloadTick,
      urlHydrated,
    ],
  );

  // Delete traffic for the current host filter (substring) or the checked
  // hosts (exact batch), then refetch.
  const allSelected = hosts.length > 0 && hosts.every((h) => selectedHosts.includes(h.host));
  const sortedHosts = React.useMemo(
    () =>
      [...hosts].sort((a, b) => {
        const countOrder = hostCountSortDirection === "asc" ? a.count - b.count : b.count - a.count;
        return countOrder || a.host.localeCompare(b.host);
      }),
    [hosts, hostCountSortDirection],
  );

  // "清空" for the unfiltered purge, "删除" for the host-scoped ones — the dialog's
  // title and its confirm button both follow from which is in play.
  const deleteVerb = deleteMode === "all" ? "清空" : "删除";
  const deleteTitle = deleteMode
    ? {
        all: "清空全部流量记录？",
        selected: `删除选中的 ${selectedHosts.length} 个目标的全部流量？`,
        filter: "删除该目标的全部流量？",
      }[deleteMode]
    : "";

  // `reclaimed` only comes back from the full purge; the host-scoped deletions
  // report the row count alone.
  const requestDelete = (mode: "filter" | "selected" | "all"): Promise<{ deleted: number; reclaimed?: number }> => {
    if (mode === "all") return api.trafficDeleteAll();
    if (mode === "selected") return api.trafficDeleteHosts(selectedHosts);
    return api.trafficDeleteHost(hostQ);
  };

  const confirmDelete = () => {
    if (!deleteMode) return;
    setDeleting(true);
    const mode = deleteMode;
    requestDelete(mode)
      .then((r) => {
        setDeleteMode(null);
        setSelected(null);
        setDetail(null);
        if (mode !== "filter") {
          setSelectedHosts([]);
          setPickerOpen(false);
        }
        if (mode === "all") {
          // Reclaimed space is the whole point of compacting an emptied index, so say so.
          const reclaimed = r.reclaimed ?? 0;
          const freed = reclaimed > 0 ? `，释放 ${fmtBytes(reclaimed)} 存储` : "";
          toast.success(`已清空 ${r.deleted} 条流量${freed}`);
        }
        setPage(0);
        setReloadTick((t) => t + 1);
      })
      .catch((e) => {
        // Keep the confirmation open so the user can retry a failed deletion.
        if (mode === "all") toast.error(`清空失败：${(e as Error).message}`);
      })
      .finally(() => setDeleting(false));
  };

  // Lazy-load the raw request/response for the selected exchange.
  React.useEffect(() => {
    if (!selected) {
      setDetail(null);
      return;
    }
    let alive = true;
    setDetailLoading(true);
    setDetail(null);
    api
      .trafficExchange(selected.id)
      .then((d) => {
        if (alive) setDetail(d);
      })
      .catch(() => {
        if (alive) setDetail({ req: "（无法加载报文）", resp: "" });
      })
      .finally(() => {
        if (alive) setDetailLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [selected]);

  // Toggle direction when re-clicking the active column, else sort the new column
  // newest/largest-first.
  const toggleSort = (field: SortField) =>
    setSort((prev) =>
      prev.field === field
        ? { field, direction: prev.direction === "asc" ? "desc" : "asc" }
        : { field, direction: "desc" },
    );

  const exchanges = React.useMemo(() => traffic?.exchanges ?? [], [traffic]);
  const total = traffic?.total ?? exchanges.length;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4">
      <PageHeader
        title="流量"
        description="全局录制代理 · 所有 HTTP 往来"
        actions={
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                setMobileModalOpen(true);
                void api
                  .trafficMobileSetup()
                  .then(setMobileSetup)
                  .catch((e: Error) => toast.error(e.message));
              }}
            >
              <SmartphoneIcon className="size-3.5" />
              移动端接入 / CA 证书
            </Button>
            <span
              className={cn(
                "inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 font-medium text-xs",
                traffic?.enabled
                  ? "border-emerald-500/20 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
                  : "border-transparent bg-muted text-muted-foreground",
              )}
            >
              <RadioTowerIcon className="size-3.5" />
              {traffic?.enabled ? "录制中" : "已停用"}
            </span>
            {traffic?.proxy && <span className="font-mono text-muted-foreground text-xs">{traffic.proxy}</span>}
            <CopyLinkButton />
            <span className="text-muted-foreground text-xs">
              共 <span className="tabular-nums">{traffic?.count ?? 0}</span> 条
            </span>
          </div>
        }
      />

      {pinningAlerts.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">
          <div className="flex items-center gap-2">
            <ShieldAlertIcon className="size-4 shrink-0" />
            <span>
              捕获到 {pinningAlerts.length} 个域名的 TLS Pinning / CA 拒绝（
              <span className="font-mono">
                {pinningAlerts
                  .slice(0, 3)
                  .map((a) => `${a.host}×${a.count}`)
                  .join(", ")}
              </span>
              ），可在任务「移动端」工作台注入 Frida ssl_unpinning 绕过。
            </span>
          </div>
          <Button
            size="xs"
            variant="ghost"
            onClick={() => {
              void api.clearTrafficPinningAlerts().then(() => setPinningAlerts([]));
            }}
          >
            忽略告警
          </Button>
        </div>
      )}

      {/* Toolbar */}
      <div className="flex flex-wrap items-center gap-2">
        <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
          <PopoverTrigger asChild>
            <Button variant="outline" size="sm" className="h-8">
              <ListChecksIcon className="size-3.5" />
              {selectedHosts.length > 0 ? `选择目标（${selectedHosts.length}）` : "选择目标…"}
            </Button>
          </PopoverTrigger>
          <PopoverContent
            className="w-[calc(100vw-2rem)] p-0 data-closed:animate-none data-open:animate-none sm:w-80"
            align="start"
            collisionPadding={16}
          >
            <div className="flex items-center justify-between border-b px-3 py-2">
              <span className="font-medium text-muted-foreground text-xs">按目标批量删除</span>
              <div className="flex items-center gap-1">
                {hosts.length > 0 && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        onClick={() => setHostCountSortDirection((current) => (current === "desc" ? "asc" : "desc"))}
                        aria-label={
                          hostCountSortDirection === "desc"
                            ? "数据包数量当前倒序，点击切换为正序"
                            : "数据包数量当前正序，点击切换为倒序"
                        }
                      >
                        {hostCountSortDirection === "desc" ? <ArrowDownWideNarrowIcon /> : <ArrowUpNarrowWideIcon />}
                      </Button>
                    </TooltipTrigger>
                    <TooltipContent>
                      按数据包数量
                      {hostCountSortDirection === "desc" ? "倒序" : "正序"}
                    </TooltipContent>
                  </Tooltip>
                )}
                {hosts.length > 0 && (
                  <Button
                    variant="ghost"
                    size="sm"
                    className="h-6 px-2 text-xs"
                    onClick={() => setSelectedHosts(allSelected ? [] : hosts.map((h) => h.host))}
                  >
                    {allSelected ? "取消全选" : "全选"}
                  </Button>
                )}
              </div>
            </div>
            <div className="max-h-64 overflow-y-auto">
              {hosts.length === 0 ? (
                <div className="px-3 py-6 text-center text-muted-foreground text-xs">暂无流量记录</div>
              ) : (
                sortedHosts.map((h, index) => (
                  <label
                    key={h.host}
                    htmlFor={`traffic-host-${index}`}
                    className="flex cursor-pointer items-center gap-2 px-3 py-1.5 text-xs hover:bg-accent"
                  >
                    <Checkbox
                      id={`traffic-host-${index}`}
                      checked={selectedHosts.includes(h.host)}
                      onCheckedChange={() =>
                        setSelectedHosts((prev) =>
                          prev.includes(h.host) ? prev.filter((x) => x !== h.host) : [...prev, h.host],
                        )
                      }
                    />
                    <span className="truncate font-mono">{h.host}</span>
                    <span className="ml-auto shrink-0 text-muted-foreground tabular-nums">{h.count}</span>
                  </label>
                ))
              )}
            </div>
            <div className="border-t p-2">
              <Button
                variant="destructive"
                size="sm"
                className="w-full"
                disabled={selectedHosts.length === 0}
                onClick={() => {
                  setDeleteMode("selected");
                  setPickerOpen(false);
                }}
              >
                删除选中（{selectedHosts.length}）
              </Button>
            </div>
          </PopoverContent>
        </Popover>
        <div className="relative w-48">
          <Input placeholder="host…" value={host} onChange={(e) => setHost(e.target.value)} className="h-8" />
        </div>
        <Button
          variant="destructive"
          size="sm"
          className="h-8"
          disabled={!hostQ || deleting}
          title={hostQ ? undefined : "先在左侧选择目标或输入 host"}
          onClick={() => setDeleteMode("filter")}
        >
          <Trash2Icon className="size-3.5" />
          删除该目标
        </Button>
        {/* Outline rather than a second destructive button: this one ignores every
            filter, so it must not look one mis-click away from "删除该目标". */}
        <Button
          variant="outline"
          size="sm"
          className="h-8 text-destructive hover:bg-destructive/10 hover:text-destructive"
          disabled={!traffic?.count || deleting}
          title={traffic?.count ? "删除全部流量并压实存储" : "当前没有流量记录"}
          onClick={() => setDeleteMode("all")}
        >
          <EraserIcon className="size-3.5" />
          清空全部
        </Button>
        <div className="relative max-w-sm flex-1">
          <SearchIcon className="absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            placeholder="搜索全部（URL / 方法 / 类型 / 状态码…）"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            className="h-8 pl-8"
          />
        </div>
        <Select value={method} onValueChange={setMethod}>
          <SelectTrigger size="sm" className="w-32">
            <SelectValue placeholder="方法" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部方法</SelectItem>
            {METHODS.map((m) => (
              <SelectItem key={m} value={m}>
                {m}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={String(size)} onValueChange={(v) => setSize(Number(v))}>
          <SelectTrigger size="sm" className="w-28">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {PAGE_SIZES.map((n) => (
              <SelectItem key={n} value={String(n)}>
                {n} / 页
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

        <TablePagination
          variant="compact"
          page={page + 1}
          pageSize={size}
          total={total}
          onPageChange={(p) => setPage(p - 1)}
        />
      </div>

      {/* Advanced filters (issue #177): narrow 660k+ exchanges down to the one packet. */}
      <div className="flex flex-wrap items-center gap-2 rounded-md border bg-muted/30 px-2 py-1.5">
        <span className="pl-1 font-medium text-muted-foreground text-xs">高级筛选</span>
        <div className="relative w-56">
          <Input
            placeholder="响应内容（正文关键词，≥3字）"
            value={body}
            onChange={(e) => setBody(e.target.value)}
            className="h-8"
          />
        </div>
        <div className="relative w-52">
          <Input
            placeholder="路径（如 /api/user/…）"
            value={path}
            onChange={(e) => setPath(e.target.value)}
            className="h-8"
          />
        </div>
        <Select value={statusFilter} onValueChange={setStatusFilter}>
          <SelectTrigger size="sm" className="w-28">
            <SelectValue placeholder="状态码" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部状态码</SelectItem>
            {STATUS_BUCKETS.map((s) => (
              <SelectItem key={s} value={s}>
                {s}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={sourceFilter} onValueChange={setSourceFilter}>
          <SelectTrigger size="sm" className="w-28">
            <SelectValue placeholder="来源" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部来源</SelectItem>
            <SelectItem value="mobile">仅移动端</SelectItem>
            <SelectItem value="mobile_hook">Frida Hook</SelectItem>
            <SelectItem value="web">仅 Web/工具</SelectItem>
          </SelectContent>
        </Select>
        <label htmlFor="traffic-exclude-noise" className="flex items-center gap-1.5 px-1 text-xs text-muted-foreground">
          <Checkbox
            id="traffic-exclude-noise"
            checked={excludeNoise}
            onCheckedChange={(checked) => setExcludeNoise(checked === true)}
          />
          过滤第三方埋点噪音
        </label>
        <div className="flex items-center gap-1 text-muted-foreground text-xs">
          <span>响应长度</span>
          <Input
            type="number"
            min={0}
            placeholder="最小(B)"
            value={respMin}
            onChange={(e) => setRespMin(e.target.value)}
            className="h-8 w-24"
          />
          <span>–</span>
          <Input
            type="number"
            min={0}
            placeholder="最大(B)"
            value={respMax}
            onChange={(e) => setRespMax(e.target.value)}
            className="h-8 w-24"
          />
        </div>
        {hasAdvancedFilter ? (
          <Button variant="ghost" size="sm" className="h-8" onClick={resetAdvancedFilters}>
            <FilterXIcon className="size-3.5" />
            清除筛选
          </Button>
        ) : null}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <span className="text-muted-foreground text-sm">已选 {selectedFlows.size} 条流量</span>
        <Button variant="outline" size="sm" disabled={selectedFlows.size === 0} onClick={() => setLinking(true)}>
          关联到漏洞
        </Button>
        <label htmlFor="traffic-mask-export" className="flex items-center gap-1.5 text-muted-foreground text-xs">
          <Checkbox
            id="traffic-mask-export"
            checked={maskExport}
            onCheckedChange={(checked) => setMaskExport(checked === true)}
          />
          脱敏导出
        </label>
        <Button
          variant="outline"
          size="sm"
          disabled={selectedFlows.size === 0 || exportingTraffic !== ""}
          onClick={() => {
            setExportingTraffic("curl");
            void api
              .trafficExport([...selectedFlows], "curl", maskExport)
              .then(() => toast.success("已导出 cURL"))
              .catch((e: Error) => toast.error(e.message))
              .finally(() => setExportingTraffic(""));
          }}
        >
          <DownloadIcon className="size-3.5" />
          {exportingTraffic === "curl" ? "导出中…" : "cURL"}
        </Button>
        <Button
          variant="outline"
          size="sm"
          disabled={selectedFlows.size === 0 || exportingTraffic !== ""}
          onClick={() => {
            setExportingTraffic("har");
            void api
              .trafficExport([...selectedFlows], "har", maskExport)
              .then(() => toast.success("已导出 HAR"))
              .catch((e: Error) => toast.error(e.message))
              .finally(() => setExportingTraffic(""));
          }}
        >
          <DownloadIcon className="size-3.5" />
          {exportingTraffic === "har" ? "导出中…" : "HAR"}
        </Button>
        {selectedFlows.size > 0 ? (
          <Button variant="ghost" size="sm" onClick={() => setSelectedFlows(new Set())}>
            清空选择
          </Button>
        ) : null}
      </div>
      {/* History table */}
      <ViewportFill>
        <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
          <div className="min-h-0 flex-1 overflow-auto">
            <Table>
              <TableHeader className="sticky top-0 z-10 bg-card">
                <TableRow>
                  <TableHead className="w-10">
                    <Checkbox
                      aria-label="选择本页流量"
                      checked={exchanges.length > 0 && exchanges.every((e) => selectedFlows.has(e.id))}
                      onCheckedChange={(checked) =>
                        setSelectedFlows((previous) => {
                          const next = new Set(previous);
                          for (const e of exchanges) {
                            if (checked === true) next.add(e.id);
                            else next.delete(e.id);
                          }
                          return next;
                        })
                      }
                    />
                  </TableHead>
                  <SortableHead
                    field="ts"
                    label="时间"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-36"
                  />
                  <TableHead className="w-44">host</TableHead>
                  <TableHead className="w-20">方法</TableHead>
                  <TableHead>URL</TableHead>
                  <SortableHead
                    field="status"
                    label="状态码"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    className="w-20"
                  />
                  <TableHead className="w-36">content-type</TableHead>
                  <SortableHead
                    field="resp_len"
                    label="响应长度"
                    activeField={sort.field}
                    direction={sort.direction}
                    onSort={toggleSort}
                    align="right"
                    className="w-24 text-right"
                  />
                </TableRow>
              </TableHeader>
              <TableBody>
                {exchanges.map((e) => (
                  <TableRow
                    key={e.id}
                    className={cn("cursor-pointer", selected?.id === e.id && "bg-accent hover:bg-accent")}
                    onClick={() => setSelected(e)}
                  >
                    <TableCell>
                      <Checkbox
                        aria-label={`选择流量 ${e.id}`}
                        checked={selectedFlows.has(e.id)}
                        onClick={(event) => event.stopPropagation()}
                        onCheckedChange={(checked) =>
                          setSelectedFlows((previous) => {
                            const next = new Set(previous);
                            if (checked === true) next.add(e.id);
                            else next.delete(e.id);
                            return next;
                          })
                        }
                      />
                    </TableCell>
                    <TableCell className="text-muted-foreground text-xs tabular-nums">{fmtTime(e.ts)}</TableCell>
                    <TableCell className="font-mono text-xs">{e.host}</TableCell>
                    <TableCell>
                      <div className="flex items-center gap-1">
                        <MethodBadge method={e.method} />
                        {trafficSourceLabel(e) && (
                          <Badge variant="outline" className="text-[10px]">
                            {trafficSourceLabel(e)}
                          </Badge>
                        )}
                      </div>
                    </TableCell>
                    <TableCell className="max-w-0">
                      <span className="block truncate font-mono text-xs">{e.url}</span>
                    </TableCell>
                    <TableCell>
                      <span className={cn("font-mono font-semibold text-xs tabular-nums", statusTone(e.status))}>
                        {e.status}
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-xs">{e.content_type}</TableCell>
                    <TableCell className="text-right text-xs tabular-nums">
                      {fmtBytes(e.resp_len)}
                      {(e.req_state === "partial" || e.resp_state === "partial") && (
                        <Badge
                          variant="outline"
                          className="ml-1 border-amber-500/40 text-amber-600 dark:text-amber-400"
                          title="正文落盘失败，仅保留预览；不能作为完整证据绑定"
                        >
                          残缺
                        </Badge>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
                {exchanges.length === 0 && (
                  <TableRow>
                    <TableCell colSpan={8} className="p-0">
                      {traffic === null ? (
                        <div className="flex items-center justify-center gap-2 py-10 text-muted-foreground text-sm">
                          <Loader2Icon className="size-4 animate-spin" /> 加载中…
                        </div>
                      ) : (
                        <EmptyState
                          className="border-0 py-8"
                          icon={<RadioTowerIcon />}
                          title="没有匹配的流量"
                          description="调整过滤条件，或在任务中开启录制后重试。"
                        />
                      )}
                    </TableCell>
                  </TableRow>
                )}
              </TableBody>
            </Table>
          </div>
        </Card>
      </ViewportFill>

      {linking ? (
        <LinkTrafficDialog
          trafficIds={[...selectedFlows]}
          onClose={() => setLinking(false)}
          onBound={() => setSelectedFlows(new Set())}
        />
      ) : null}
      <Dialog open={selected !== null} onOpenChange={(open) => !open && setSelected(null)}>
        <DialogContent className="flex max-h-[88vh] flex-col gap-0 overflow-hidden p-0 sm:max-w-4xl">
          {selected && (
            <>
              <DialogHeader className="border-b px-5 py-4">
                <div className="flex flex-wrap items-center gap-2 pr-8">
                  <MethodBadge method={selected.method} />
                  <Badge variant="secondary" className={cn("font-mono tabular-nums", statusTone(selected.status))}>
                    {selected.status}
                  </Badge>
                  <Button
                    type="button"
                    size="xs"
                    variant="outline"
                    disabled={detailLoading || !detail?.req}
                    onClick={async () => {
                      const cmd = rawHttpToCurl(requestWithHost(detail?.req ?? "", selected), selected.url);
                      if (!cmd) {
                        toast.error("当前报文无法生成 cURL 命令");
                        return;
                      }
                      const ok = await copyText(cmd);
                      if (ok) toast.success("已复制 cURL 命令");
                      else toast.error("复制失败，请检查剪贴板权限");
                    }}
                  >
                    <TerminalIcon className="size-3" />
                    复制 cURL
                  </Button>
                  <span className="ml-auto text-muted-foreground text-xs tabular-nums">{fmtTime(selected.ts)}</span>
                </div>
                <DialogTitle className="break-all font-mono">{selected.host}</DialogTitle>
                <DialogDescription className="break-all font-mono">{selected.url}</DialogDescription>
              </DialogHeader>
              <Tabs defaultValue="request" className="min-h-0 flex-1 gap-0">
                <TabsList
                  className={cn("mx-5 mt-4 grid w-auto", detail?.protobuf_preview ? "grid-cols-3" : "grid-cols-2")}
                >
                  <TabsTrigger value="request">请求 Request</TabsTrigger>
                  <TabsTrigger value="response">响应 Response</TabsTrigger>
                  {detail?.protobuf_preview && <TabsTrigger value="protobuf">Protobuf 解析</TabsTrigger>}
                </TabsList>
                <TabsContent value="request" className="min-h-0 overflow-auto">
                  {detailLoading ? (
                    <div className="flex items-center gap-2 p-5 text-muted-foreground text-xs">
                      <Loader2Icon className="size-3.5 animate-spin" />
                      加载报文…
                    </div>
                  ) : (
                    <>
                      <TrafficBlobBar raw={detail?.req ?? ""} />
                      <HttpCodeBlock raw={requestWithHost(detail?.req ?? "", selected)} />
                    </>
                  )}
                </TabsContent>
                <TabsContent value="response" className="min-h-0 overflow-auto">
                  {detailLoading ? (
                    <div className="flex items-center gap-2 p-5 text-muted-foreground text-xs">
                      <Loader2Icon className="size-3.5 animate-spin" />
                      加载报文…
                    </div>
                  ) : (
                    <>
                      <TrafficBlobBar raw={detail?.resp ?? ""} />
                      <HttpCodeBlock raw={detail?.resp ?? ""} />
                    </>
                  )}
                </TabsContent>
                {detail?.protobuf_preview && (
                  <TabsContent value="protobuf" className="min-h-0 overflow-auto p-5">
                    <pre className="rounded-md border bg-muted/40 p-3 font-mono text-xs whitespace-pre-wrap">
                      {detail.protobuf_preview}
                    </pre>
                  </TabsContent>
                )}
              </Tabs>
            </>
          )}
        </DialogContent>
      </Dialog>

      <Dialog open={mobileModalOpen} onOpenChange={setMobileModalOpen}>
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <SmartphoneIcon className="size-4" />
              移动端接入与 CA 证书部署
            </DialogTitle>
            <DialogDescription>
              默认通过 USB adb reverse 零暴露接入；如需在 Wi-Fi 真机抓包，可启用下方带强制认证的局域网移动代理。
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-4 text-xs">
            <div className="grid gap-2 rounded-md border p-3">
              <div className="font-medium text-sm">1. 下载 MITM Root CA 证书</div>
              <div className="flex flex-wrap gap-2">
                <Button size="sm" variant="outline" onClick={() => void api.downloadTrafficCA("crt")}>
                  下载 Android / 通用 (.crt)
                </Button>
                <Button size="sm" variant="outline" onClick={() => void api.downloadTrafficCA("mobileconfig")}>
                  下载 iOS Profile (.mobileconfig)
                </Button>
                <Button size="sm" variant="outline" onClick={() => void api.downloadTrafficCA("android")}>
                  下载 Root 系统证书 ({mobileSetup?.ca_hash_android || "hash"}.0)
                </Button>
                <Button size="sm" variant="ghost" onClick={() => void api.downloadTrafficCA("pem")}>
                  下载 PEM
                </Button>
              </div>
              <div className="text-muted-foreground">
                iOS 提示：安装描述文件后，需前往「设置 → 通用 → 关于本机 → 证书信任设置」开启完全信任。
              </div>
            </div>

            <div className="grid gap-1.5 rounded-md border p-3 font-mono">
              <div className="font-sans font-medium text-sm">2. USB 零暴露命令行接入（推荐）</div>
              <div className="rounded bg-muted p-2">
                {mobileSetup?.usb_reverse_cmd ?? "adb reverse tcp:9899 tcp:9899"}
              </div>
              <div className="rounded bg-muted p-2">
                {mobileSetup?.usb_proxy_set_cmd ?? "adb shell settings put global http_proxy 127.0.0.1:9899"}
              </div>
              <div className="text-muted-foreground text-[11px]">
                卸载恢复：{mobileSetup?.usb_proxy_clear_cmd ?? "adb shell settings delete global http_proxy"}
              </div>
            </div>

            <div className="grid gap-2 rounded-md border p-3">
              <div className="flex items-center justify-between">
                <div>
                  <div className="font-medium text-sm">3. 认证局域网移动代理（Wi-Fi 真机）</div>
                  <div className="text-muted-foreground">
                    强制 Basic Auth + 来源 CIDR 白名单校验（未通过拒绝 407/403），不会开放公网匿名代理
                  </div>
                </div>
                {mobileSetup?.enabled ? (
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={mobileProxyBusy}
                    onClick={() => {
                      setMobileProxyBusy(true);
                      void api
                        .controlTrafficMobileProxy("stop")
                        .then((s) => {
                          setMobileSetup(s);
                          toast.success("已停止 LAN 移动代理");
                        })
                        .catch((e: Error) => toast.error(e.message))
                        .finally(() => setMobileProxyBusy(false));
                    }}
                  >
                    停止服务
                  </Button>
                ) : (
                  <Button
                    size="sm"
                    disabled={mobileProxyBusy}
                    onClick={() => {
                      setMobileProxyBusy(true);
                      void api
                        .controlTrafficMobileProxy("start", "0.0.0.0:19899")
                        .then((s) => {
                          setMobileSetup(s);
                          toast.success("LAN 移动代理已启动");
                        })
                        .catch((e: Error) => toast.error(e.message))
                        .finally(() => setMobileProxyBusy(false));
                    }}
                  >
                    启动 LAN 代理
                  </Button>
                )}
              </div>
              {mobileSetup?.enabled && (
                <div className="grid gap-1 rounded bg-muted/60 p-2.5 font-mono">
                  <div>代理端点: {mobileSetup.recommended_urls?.join(" , ") || mobileSetup.listen_addr}</div>
                  <div>
                    认证凭据: <strong>{mobileSetup.username}</strong> / <strong>{mobileSetup.password}</strong>
                  </div>
                  <div>允许来源段: {mobileSetup.allow_cidrs?.join(", ")}</div>
                  {mobileSetup.ca_token && mobileSetup.recommended_urls?.[0] && (
                    <div className="break-all text-sky-600 dark:text-sky-400">
                      手机浏览器免密领证书: http://{mobileSetup.recommended_urls[0]}/ca?token={mobileSetup.ca_token}
                    </div>
                  )}
                </div>
              )}
            </div>
          </div>
        </DialogContent>
      </Dialog>

      <AlertDialog
        open={deleteMode !== null}
        onOpenChange={(o) => {
          if (!o) setDeleteMode(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{deleteTitle}</AlertDialogTitle>
            <AlertDialogDescription>
              {deleteMode === "all" && (
                <>
                  将永久删除全部 <span className="font-semibold tabular-nums">{traffic?.count ?? 0}</span>{" "}
                  条流量记录（含请求/响应原文），忽略当前的筛选条件，此操作不可撤销。已绑定到漏洞的流量证据保存在独立的证据库中，不受影响。
                  <br />
                  <span className="text-muted-foreground">
                    清空后会顺带压实存储，把索引占用的磁盘空间还给系统；这期间流量录制会短暂暂停。
                  </span>
                </>
              )}
              {deleteMode === "selected" && (
                <>
                  将永久删除 <span className="font-semibold tabular-nums">{selectedHosts.length}</span> 个目标（
                  <span className="font-mono">
                    {selectedHosts.slice(0, 3).join("、")}
                    {selectedHosts.length > 3 ? "…" : ""}
                  </span>
                  ）的所有流量记录（含请求/响应原文），此操作不可撤销。
                </>
              )}
              {deleteMode === "filter" && (
                <>
                  将永久删除 host 包含 <span className="font-mono font-semibold">{hostQ}</span>{" "}
                  的所有流量记录（含请求/响应原文），此操作不可撤销。
                </>
              )}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleting}>取消</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                e.preventDefault();
                confirmDelete();
              }}
              disabled={deleting}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {deleting ? `${deleteVerb}中…` : `确认${deleteVerb}`}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
