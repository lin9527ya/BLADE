"use client";

import * as React from "react";

import Link from "next/link";

import {
  ArrowUpRightIcon,
  BugIcon,
  ChevronRightIcon,
  DownloadIcon,
  FolderIcon,
  SearchIcon,
  Trash2Icon,
} from "lucide-react";
import { toast } from "sonner";

import { CopyLinkButton } from "@/components/copy-link-button";
import { FindingCaseList } from "@/components/finding-case-list";
import { FindingRetestDialog } from "@/components/finding-retest-dialog";
import { PageHeader } from "@/components/page-sections";
import { StatusBadge } from "@/components/status-badge";
import { TablePagination } from "@/components/table-pagination";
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
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { api } from "@/lib/api";
import { statusMeta } from "@/lib/status";
import type { ActiveFindingRetest, FindingStatus, Severity } from "@/lib/types";
import { cn } from "@/lib/utils";

import { AssetTree } from "./_components/asset-tree";
import { FindingCaseDialog } from "./_components/finding-case-dialog";
import { type FindingView, findingGroupKey } from "./_components/findings-helpers";
import { FINDING_STATUSES, FindingsTable, fmtTime, SEVERITIES, UNASSIGNED_TASK } from "./_components/findings-table";
import { useFindingsState } from "./_components/use-findings-state";

// 批量处置只开放不需要附注的状态；撤回/反证闭合/待补证仍必须单条说明理由。
const BATCH_STATUSES = FINDING_STATUSES.filter((st) => !["retracted", "ruled_out", "open_proof_gap"].includes(st));

export default function FindingsPage() {
  const [caseOpen, setCaseOpen] = React.useState(false);
  const [caseTotal, setCaseTotal] = React.useState(0);
  const {
    view,
    setView,
    severity,
    setSeverity,
    status,
    setStatus,
    vulnclass,
    setVulnclass,
    task,
    setTask,
    sort,
    setSort,
    search,
    setSearch,
    query,
    flat,
    assetTree,
    assetScope,
    setAssetScope,
    groups,
    groupTotal,
    expandedGroups,
    groupFindings,
    stats,
    page,
    setPage,
    pageSize,
    setPageSize,
    deepenFinding,
    setDeepenFinding,
    retestFinding,
    setRetestFinding,
    setActiveRetests,
    retestRefreshVersion,
    deepenDescription,
    setDeepenDescription,
    deepening,
    selectedIds,
    exportOpen,
    setExportOpen,
    exportScope,
    setExportScope,
    exportFormat,
    setExportFormat,
    exportConsolidated,
    setExportConsolidated,
    exportIncludeOriginals,
    setExportIncludeOriginals,
    exporting,
    openExport,
    loadAssetTree,
    loadGroup,
    toggleGroup,
    statCards,
    filteredTotal,
    assetPath,
    flatListCard,
    doExport,
    submitDeepen,
    rowProps,
    triageDialog,
    batchUpdate,
    batchDelete,
    batchBusy,
  } = useFindingsState();
  const [batchDeleteOpen, setBatchDeleteOpen] = React.useState(false);
  const [batchRetestOpen, setBatchRetestOpen] = React.useState(false);
  const [batchRetestNotes, setBatchRetestNotes] = React.useState("");
  const [batchRetestBusy, setBatchRetestBusy] = React.useState(false);
  const [batchRetestResults, setBatchRetestResults] = React.useState<
    {
      finding_id: number;
      retest_id?: number;
      conversation_id?: number;
      created?: boolean;
      state?: string;
      error?: string;
    }[]
  >([]);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      {triageDialog}
      <PageHeader
        title="发现"
        description="跨任务漏洞汇总"
        actions={
          <Tabs value={view} onValueChange={(v) => setView(v as FindingView)}>
            <TabsList>
              <TabsTrigger value="cases">按漏洞</TabsTrigger>
              <TabsTrigger value="flat">原始上报</TabsTrigger>
              <TabsTrigger value="grouped">按任务分组</TabsTrigger>
              <TabsTrigger value="asset">按资产</TabsTrigger>
            </TabsList>
          </Tabs>
        }
      />
      <div className="flex flex-1 flex-col gap-4 md:gap-6">
        <div className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-6">
          {statCards.map((stat) => {
            const StatIcon = stat.icon;
            return (
              <Card key={stat.label} className="gap-1 py-4">
                <CardHeader className="px-4">
                  <CardDescription>{stat.label}</CardDescription>
                  <CardTitle className={cn("flex items-center gap-2 text-2xl tabular-nums", stat.tone)}>
                    <StatIcon className="size-5" aria-hidden="true" />
                    {stat.value}
                  </CardTitle>
                </CardHeader>
              </Card>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <InputGroup className="w-full sm:w-72">
            <InputGroupInput
              type="search"
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              placeholder="检索漏洞内容"
              aria-label="检索漏洞内容"
            />
            <InputGroupAddon>
              <SearchIcon aria-hidden="true" />
            </InputGroupAddon>
          </InputGroup>

          <ToggleGroup
            type="single"
            value={severity}
            onValueChange={(value) => value && setSeverity(value as "all" | Severity)}
            variant="outline"
            size="sm"
            spacing={0}
          >
            {(
              [
                ["all", "全部"],
                ["critical", "严重"],
                ["high", "高危"],
                ["medium", "中危"],
                ["low", "低危"],
              ] as const
            ).map(([val, label]) => (
              <ToggleGroupItem key={val} value={val} aria-label={`按${label}等级筛选`}>
                {label}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>

          <Select value={status} onValueChange={(v) => setStatus(v as "all" | FindingStatus)}>
            <SelectTrigger size="sm" className="w-32">
              <SelectValue placeholder="状态" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部有效漏洞</SelectItem>
              {FINDING_STATUSES.map((st) => (
                <SelectItem key={st} value={st}>
                  {statusMeta("finding", st).label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select value={vulnclass} onValueChange={setVulnclass}>
            <SelectTrigger size="sm" className="w-40">
              <SelectValue placeholder="漏洞类型" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部类型</SelectItem>
              {stats.vulnclasses.map((vc) => (
                <SelectItem key={vc} value={vc}>
                  {vc}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select value={task} onValueChange={setTask}>
            <SelectTrigger size="sm" className="w-48">
              <SelectValue placeholder="任务" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部任务</SelectItem>
              <SelectItem value={UNASSIGNED_TASK}>未关联 / 任务已删除</SelectItem>
              {(stats.tasks ?? []).map((t) => {
                const id = String(t.id);
                const label = t.name || t.description || `任务 #${id}（已删除）`;
                return (
                  <SelectItem key={id} value={id}>
                    <span className="flex w-full items-center gap-2">
                      <span className="max-w-[14rem] truncate" title={label}>
                        {label}
                      </span>
                      <span className="inline-flex items-center gap-1 text-muted-foreground tabular-nums">
                        <BugIcon className="size-3.5" aria-hidden="true" />
                        {t.count}
                      </span>
                    </span>
                  </SelectItem>
                );
              })}
            </SelectContent>
          </Select>

          <Select value={sort} onValueChange={(v) => setSort(v as "severity" | "time")}>
            <SelectTrigger size="sm" className="w-36">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="severity">按严重度</SelectItem>
              <SelectItem value="time">按时间</SelectItem>
            </SelectContent>
          </Select>

          <div className="ml-auto flex items-center gap-3">
            {selectedIds.size > 0 && (
              <div className="flex items-center gap-1.5 rounded-md border bg-muted/40 px-2 py-1">
                <span className="text-muted-foreground text-xs tabular-nums">已选 {selectedIds.size} 条</span>
                <Select
                  value=""
                  onValueChange={(value) => void batchUpdate({ status: value as FindingStatus })}
                  disabled={batchBusy}
                >
                  <SelectTrigger size="sm" className="h-7 w-28">
                    <SelectValue placeholder="批量改状态" />
                  </SelectTrigger>
                  <SelectContent>
                    {BATCH_STATUSES.map((st) => (
                      <SelectItem key={st} value={st}>
                        {statusMeta("finding", st).label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <Select
                  value=""
                  onValueChange={(value) => void batchUpdate({ severity: value as Severity })}
                  disabled={batchBusy}
                >
                  <SelectTrigger size="sm" className="h-7 w-24">
                    <SelectValue placeholder="批量改等级" />
                  </SelectTrigger>
                  <SelectContent>
                    {SEVERITIES.map((level) => (
                      <SelectItem key={level} value={level}>
                        {statusMeta("severity", level).label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <Button
                  size="sm"
                  variant="outline"
                  className="h-7"
                  onClick={() => {
                    setBatchRetestResults([]);
                    setBatchRetestOpen(true);
                  }}
                  disabled={batchBusy}
                >
                  批量复测
                </Button>
                <Button
                  size="icon-sm"
                  variant="ghost"
                  className="text-destructive hover:text-destructive"
                  onClick={() => setBatchDeleteOpen(true)}
                  disabled={batchBusy}
                  aria-label="批量删除已选发现"
                >
                  <Trash2Icon />
                </Button>
              </div>
            )}
            <CopyLinkButton />
            <Button size="sm" variant="outline" onClick={() => setCaseOpen(true)}>
              <FolderIcon /> 案例
            </Button>
            <Button size="sm" variant="outline" onClick={openExport}>
              <DownloadIcon /> 导出
            </Button>
          </div>
        </div>

        {view === "cases" && (
          <FindingCaseList query={{ severity, status, vulnclass, task, query, sort }} onTotal={setCaseTotal} />
        )}

        {view === "flat" && flatListCard}

        {view === "asset" && (
          <div className="grid min-h-0 items-start gap-4 lg:grid-cols-[20rem_minmax(0,1fr)] xl:grid-cols-[24rem_minmax(0,1fr)]">
            <Card className="gap-0 py-3 lg:sticky lg:top-4">
              <CardContent className="flex flex-col px-3">
                {assetTree.loading && !assetTree.loaded ? (
                  <div className="flex min-h-36 items-center justify-center">
                    <Spinner />
                  </div>
                ) : (
                  <AssetTree
                    nodes={assetTree.nodes}
                    selected={assetScope}
                    onSelect={setAssetScope}
                    loading={assetTree.loading}
                    truncated={assetTree.truncated}
                    droppedKinds={assetTree.droppedKinds}
                    findingTotal={assetTree.findingTotal}
                    onRefresh={() => void loadAssetTree()}
                  />
                )}
              </CardContent>
            </Card>
            <div className="flex min-w-0 flex-col gap-2">
              <div className="flex min-w-0 flex-wrap items-center gap-1 text-muted-foreground text-sm">
                <button
                  type="button"
                  className={cn("hover:text-foreground", assetScope === null && "font-medium text-foreground")}
                  onClick={() => setAssetScope(null)}
                >
                  全部资产
                </button>
                {assetPath.map((node) => (
                  <React.Fragment key={node.key}>
                    <ChevronRightIcon className="size-3.5 shrink-0" aria-hidden="true" />
                    <button
                      type="button"
                      className={cn(
                        "max-w-[16rem] truncate hover:text-foreground",
                        node.key === assetScope && "font-medium text-foreground",
                      )}
                      title={node.label}
                      onClick={() => setAssetScope(node.key)}
                    >
                      {node.display}
                    </button>
                  </React.Fragment>
                ))}
                <span className="ml-auto shrink-0 text-xs tabular-nums">共 {flat.total} 条</span>
              </div>
              {flatListCard}
            </div>
          </div>
        )}

        {view === "grouped" && (
          <div className="flex flex-col gap-3">
            {groups.map((group) => {
              const key = findingGroupKey(group);
              const groupOpen = expandedGroups.has(key);
              const state = groupFindings[key] ?? {
                items: [],
                total: group.count,
                page: 1,
                pageSize: 10,
                loaded: false,
                loading: false,
              };
              return (
                <Card key={key} className="gap-0 py-0">
                  <CardHeader className="px-4 py-3">
                    <div className="flex min-w-0 flex-wrap items-center gap-3">
                      <button
                        type="button"
                        className="flex min-w-0 flex-1 items-center gap-3 text-left"
                        aria-expanded={groupOpen}
                        onClick={() => toggleGroup(key)}
                      >
                        <ChevronRightIcon
                          className={cn(
                            "size-4 shrink-0 text-muted-foreground transition-transform",
                            groupOpen && "rotate-90",
                          )}
                        />
                        <div className="flex min-w-0 flex-col gap-1">
                          <CardTitle className="truncate text-sm">
                            {group.task_id === null
                              ? "未关联 / 任务已删除"
                              : group.task_name
                                ? `${group.task_name}（任务 #${group.task_id}）`
                                : `任务 #${group.task_id}`}
                          </CardTitle>
                          <CardDescription className="truncate" title={group.task_description}>
                            {group.task_description || "来源任务不可用"}
                          </CardDescription>
                        </div>
                      </button>
                      <div className="flex flex-wrap items-center gap-2">
                        {group.task_status && <StatusBadge domain="task" value={group.task_status} dot />}
                        {SEVERITIES.map((level) => {
                          const count = group[level];
                          if (count === 0) return null;
                          return (
                            <span key={level} className="inline-flex items-center gap-1">
                              <StatusBadge domain="severity" value={level} dot />
                              <span className="text-muted-foreground text-xs tabular-nums">{count}</span>
                            </span>
                          );
                        })}
                        <span className="text-muted-foreground text-xs tabular-nums">
                          {fmtTime(group.last_found_at)}
                        </span>
                        {group.task_id !== null && (
                          <Button size="icon-sm" variant="ghost" asChild>
                            <Link
                              href={`/function/tasks/detail?id=${group.task_id}`}
                              aria-label={`查看任务 #${group.task_id}`}
                            >
                              <ArrowUpRightIcon />
                            </Link>
                          </Button>
                        )}
                      </div>
                    </div>
                  </CardHeader>
                  {groupOpen && (
                    <CardContent className="px-0">
                      {state.loading && !state.loaded ? (
                        <div className="flex min-h-36 items-center justify-center">
                          <Spinner />
                        </div>
                      ) : (
                        <>
                          <FindingsTable items={state.items} selectAllLabel="选择本组当前页全部" {...rowProps} />
                          <TablePagination
                            page={state.page}
                            pageSize={state.pageSize}
                            total={state.total}
                            onPageChange={(nextPage) => void loadGroup(key, nextPage, state.pageSize)}
                            onPageSizeChange={(nextSize) => void loadGroup(key, 1, nextSize)}
                          />
                        </>
                      )}
                    </CardContent>
                  )}
                </Card>
              );
            })}
            {groups.length === 0 && (
              <Card>
                <CardContent className="py-12 text-center text-muted-foreground text-sm">没有匹配的发现。</CardContent>
              </Card>
            )}
            <TablePagination
              page={page}
              pageSize={pageSize}
              total={groupTotal}
              onPageChange={setPage}
              onPageSizeChange={(nextPageSize) => {
                setPageSize(nextPageSize);
                setPage(1);
              }}
              pageSizeOptions={[5, 10, 20]}
            />
          </div>
        )}
      </div>

      {retestFinding?.finding_id ? (
        <FindingRetestDialog
          key={retestFinding.finding_id}
          findingId={retestFinding.finding_id}
          findingName={retestFinding.name || retestFinding.vulnclass || retestFinding.summary}
          onStarted={(retest) => {
            const findingId = retestFinding.finding_id;
            if (!findingId || retest.conversation_id == null || !["pending", "running"].includes(retest.status)) return;
            retestRefreshVersion.current++;
            const active: ActiveFindingRetest = {
              id: retest.id,
              finding_id: findingId,
              conversation_id: retest.conversation_id,
              status: retest.status === "pending" ? "pending" : "running",
            };
            setActiveRetests((current) => ({
              ...current,
              [findingId]: active,
            }));
          }}
          onClose={() => setRetestFinding(null)}
        />
      ) : null}

      <Dialog
        open={deepenFinding !== null}
        onOpenChange={(open) => {
          if (open || deepening) return;
          setDeepenFinding(null);
          setDeepenDescription("");
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>深入利用漏洞</DialogTitle>
            <DialogDescription className="break-words">
              将在原任务 #{deepenFinding?.task_id} 中创建优先级 10 的 Worker 意图，基于当前漏洞开展二次验证：
              {deepenFinding?.name || deepenFinding?.vulnclass || deepenFinding?.summary}
            </DialogDescription>
          </DialogHeader>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="finding-deepen-description">利用描述</FieldLabel>
              <Textarea
                id="finding-deepen-description"
                value={deepenDescription}
                onChange={(event) => setDeepenDescription(event.target.value)}
                maxLength={4000}
                placeholder="描述需要验证的利用路径、边界条件、目标或期望证据"
                disabled={deepening}
              />
              <FieldDescription className="flex justify-between gap-3">
                <span>新意图会继承该漏洞的资产锚点。</span>
                <span className="shrink-0 tabular-nums">{deepenDescription.length} / 4000</span>
              </FieldDescription>
            </Field>
          </FieldGroup>
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setDeepenFinding(null);
                setDeepenDescription("");
              }}
              disabled={deepening}
            >
              取消
            </Button>
            <Button onClick={submitDeepen} disabled={deepening || !deepenDescription.trim()}>
              {deepening && <Spinner data-icon="inline-start" />}
              创建深入意图
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <FindingCaseDialog
        open={caseOpen}
        onOpenChange={setCaseOpen}
        taskID={task !== "all" && task !== UNASSIGNED_TASK ? task : ""}
        selectedFindingIDs={[...selectedIds].map(Number).filter((n) => Number.isFinite(n) && n > 0)}
      />

      <Dialog open={batchRetestOpen} onOpenChange={setBatchRetestOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>批量复测</DialogTitle>
            <DialogDescription>
              为已选 {selectedIds.size} 条发现逐条启动复测会话（单次最多 20 条）。复测只读证据，不自动改漏洞结论。
            </DialogDescription>
          </DialogHeader>
          <FieldGroup>
            <div>
              <FieldLabel htmlFor="batch-retest-notes">补充说明（可选）</FieldLabel>
              <InputGroup>
                <InputGroupInput
                  id="batch-retest-notes"
                  value={batchRetestNotes}
                  onChange={(e) => setBatchRetestNotes(e.target.value)}
                  placeholder="本轮需要重点确认什么"
                />
              </InputGroup>
            </div>
          </FieldGroup>
          {batchRetestResults.length > 0 && (
            <div className="max-h-48 space-y-1 overflow-auto rounded border p-2 text-xs">
              {batchRetestResults.map((r) => (
                <div key={r.finding_id} className="flex items-center justify-between gap-2">
                  <span>#{r.finding_id}</span>
                  {r.error ? (
                    <span className="text-destructive">{r.error}</span>
                  ) : (
                    <span className="text-muted-foreground">
                      复测 #{r.retest_id} · {r.state}
                      {r.conversation_id ? ` · 会话 #${r.conversation_id}` : ""}
                    </span>
                  )}
                </div>
              ))}
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setBatchRetestOpen(false)} disabled={batchRetestBusy}>
              关闭
            </Button>
            <Button
              onClick={() => {
                const ids = [...selectedIds]
                  .map(Number)
                  .filter((n) => Number.isFinite(n) && n > 0)
                  .slice(0, 20);
                if (ids.length === 0) {
                  toast.error("请先勾选发现");
                  return;
                }
                setBatchRetestBusy(true);
                api
                  .batchFindingRetests(ids, batchRetestNotes.trim())
                  .then((r) => {
                    setBatchRetestResults(r.items);
                    const failed = r.items.filter((it) => it.error).length;
                    toast.success(
                      failed > 0
                        ? `已提交 ${r.items.length - failed} 条，${failed} 条失败`
                        : `已提交 ${r.items.length} 条复测`,
                    );
                  })
                  .catch((e: Error) => toast.error(`批量复测失败：${e.message}`))
                  .finally(() => setBatchRetestBusy(false));
              }}
              disabled={batchRetestBusy || selectedIds.size === 0}
            >
              {batchRetestBusy ? "提交中…" : "开始复测"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog open={batchDeleteOpen} onOpenChange={setBatchDeleteOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>批量删除发现</AlertDialogTitle>
            <AlertDialogDescription>
              将永久删除已选的 <span className="font-semibold tabular-nums">{selectedIds.size}</span>{" "}
              条发现及其来源节点，此操作不可撤销。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={batchBusy}>取消</AlertDialogCancel>
            <AlertDialogAction
              onClick={(e) => {
                e.preventDefault();
                void batchDelete().finally(() => setBatchDeleteOpen(false));
              }}
              disabled={batchBusy}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {batchBusy ? "删除中…" : "确认删除"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <Dialog open={exportOpen} onOpenChange={setExportOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>导出发现</DialogTitle>
            <DialogDescription>选择导出范围与格式,生成后浏览器会自动下载。</DialogDescription>
          </DialogHeader>

          <div className="flex flex-col gap-5 py-1">
            <div className="flex flex-col gap-2">
              <span className="text-muted-foreground text-xs">导出范围</span>
              <RadioGroup value={exportScope} onValueChange={(v) => setExportScope(v as typeof exportScope)}>
                <label htmlFor="export-scope-filtered" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-scope-filtered" value="filtered" /> 导出当前筛选结果（共{" "}
                  {view === "cases" ? caseTotal : filteredTotal} 条）
                </label>
                <label htmlFor="export-scope-all" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-scope-all" value="all" /> 导出全部
                </label>
                <label
                  htmlFor="export-scope-selected"
                  className={cn("flex items-center gap-2 text-sm", selectedIds.size === 0 && "text-muted-foreground")}
                >
                  <RadioGroupItem id="export-scope-selected" value="selected" disabled={selectedIds.size === 0} />
                  导出勾选的 {selectedIds.size} 条
                </label>
              </RadioGroup>
            </div>

            <div className="flex flex-col gap-2">
              <span className="text-muted-foreground text-xs">漏洞文件夹</span>
              <label htmlFor="export-consolidated" className="flex items-center gap-2 text-sm">
                <input
                  id="export-consolidated"
                  type="checkbox"
                  className="size-4"
                  checked={exportConsolidated}
                  onChange={(e) => setExportConsolidated(e.target.checked)}
                />
                同一漏洞文件夹合并为一份统一报告
              </label>
              {exportConsolidated ? (
                <label htmlFor="export-originals" className="ml-6 flex items-center gap-2 text-sm">
                  <input
                    id="export-originals"
                    type="checkbox"
                    className="size-4"
                    checked={exportIncludeOriginals}
                    onChange={(e) => setExportIncludeOriginals(e.target.checked)}
                  />
                  同时附原始子报告
                </label>
              ) : null}
            </div>

            <div className="flex flex-col gap-2">
              <span className="text-muted-foreground text-xs">导出格式</span>
              <RadioGroup value={exportFormat} onValueChange={(v) => setExportFormat(v as typeof exportFormat)}>
                <label htmlFor="export-format-md-single" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-md-single" value="md-single" /> Markdown 汇总报告（单个 .md 文件）
                </label>
                <label htmlFor="export-format-md-zip" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-md-zip" value="md-zip" /> Markdown 分文件（一漏洞一 .md,打包 .zip）
                </label>
                <label htmlFor="export-format-csv" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-csv" value="csv" /> CSV 表格（.csv）
                </label>
                <label htmlFor="export-format-json" className="flex items-center gap-2 text-sm">
                  <RadioGroupItem id="export-format-json" value="json" /> JSON（.json）
                </label>
              </RadioGroup>
            </div>
          </div>

          <DialogFooter>
            <Button variant="outline" onClick={() => setExportOpen(false)} disabled={exporting}>
              取消
            </Button>
            <Button onClick={doExport} disabled={exporting || (exportScope === "selected" && selectedIds.size === 0)}>
              <DownloadIcon /> {exporting ? "导出中…" : "导出"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
