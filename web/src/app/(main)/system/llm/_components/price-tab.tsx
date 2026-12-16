"use client";

import * as React from "react";

import { CalendarDaysIcon, PlusIcon, RotateCcwIcon, SaveIcon, SparklesIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Spinner } from "@/components/ui/spinner";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { HolidayCalendarEntry, LLMPrice } from "@/lib/types";

type DraftWindow = {
  // Stable key so editing a time does not remount the input.
  id: string;
  start: string;
  end: string;
};

type Draft = {
  // Stable React key: model edits must not remount the row/input.
  id: string;
  model: string;
  input: string;
  output: string;
  cacheRead: string;
  cacheWrite: string;
  offpeakWindows: DraftWindow[];
  offpeakTimezone: string;
  offpeakWeekends: boolean;
  offpeakCNHolidays: boolean;
  offpeakCNWorkdaysAsWeekend: boolean;
  offpeakInput: string;
  offpeakOutput: string;
  offpeakCacheRead: string;
  offpeakCacheWrite: string;
};

let draftSeq = 0;
function nextDraftID(): string {
  draftSeq += 1;
  return `price-row-${draftSeq}`;
}

function draftOf(p: LLMPrice): Draft {
  return {
    id: nextDraftID(),
    model: p.model,
    input: String(p.input_per_million),
    output: String(p.output_per_million),
    cacheRead: String(p.cache_read_per_million),
    cacheWrite: String(p.cache_write_per_million),
    offpeakWindows: (p.offpeak_windows ?? []).map((window) => ({
      id: nextDraftID(),
      start: window.start,
      end: window.end,
    })),
    offpeakTimezone: p.offpeak_timezone || "Asia/Shanghai",
    offpeakWeekends: Boolean(p.offpeak_weekends),
    offpeakCNHolidays: Boolean(p.offpeak_cn_holidays),
    offpeakCNWorkdaysAsWeekend: Boolean(p.offpeak_cn_workdays_as_weekend),
    offpeakInput: String(p.offpeak_input_per_million),
    offpeakOutput: String(p.offpeak_output_per_million),
    offpeakCacheRead: String(p.offpeak_cache_read_per_million),
    offpeakCacheWrite: String(p.offpeak_cache_write_per_million),
  };
}

function num(value: string): number {
  const n = Number(value.trim() === "" ? "0" : value);
  return Number.isFinite(n) ? n : Number.NaN;
}

// 模型价格表：按 model 精确匹配；default 行是未登记模型的兜底。
export function LLMPriceTab() {
  const [rows, setRows] = React.useState<Draft[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [saving, setSaving] = React.useState(false);

  const load = React.useCallback(() => {
    setLoading(true);
    api
      .llmPrices()
      .then((items) => setRows(items.map(draftOf)))
      .catch((e: Error) => toast.error(`读取价格表失败：${e.message}`))
      .finally(() => setLoading(false));
  }, []);

  React.useEffect(() => {
    load();
  }, [load]);

  const [holidayOpen, setHolidayOpen] = React.useState(false);

  function patch<K extends keyof Draft>(index: number, key: K, value: Draft[K]) {
    setRows((current) => current.map((row, i) => (i === index ? { ...row, [key]: value } : row)));
  }

  function applyDeepSeekPreset(index: number) {
    setRows((current) =>
      current.map((row, i) =>
        i === index
          ? {
              ...row,
              offpeakTimezone: "Asia/Shanghai",
              offpeakWindows:
                row.offpeakWindows.length > 0
                  ? row.offpeakWindows
                  : [{ id: nextDraftID(), start: "00:30", end: "08:30" }],
              offpeakWeekends: true,
              offpeakCNHolidays: true,
              offpeakCNWorkdaysAsWeekend: false,
            }
          : row,
      ),
    );
    toast.success("已套用 DeepSeek 峰谷规则，请确认单价后保存价格表");
  }

  function patchWindow(index: number, windowID: string, key: "start" | "end", value: string) {
    setRows((current) =>
      current.map((row, i) =>
        i === index
          ? {
              ...row,
              offpeakWindows: row.offpeakWindows.map((window) =>
                window.id === windowID ? { ...window, [key]: value } : window,
              ),
            }
          : row,
      ),
    );
  }

  function addWindow(index: number) {
    setRows((current) =>
      current.map((row, i) =>
        i === index
          ? { ...row, offpeakWindows: [...row.offpeakWindows, { id: nextDraftID(), start: "", end: "" }] }
          : row,
      ),
    );
  }

  function removeWindow(index: number, windowID: string) {
    setRows((current) =>
      current.map((row, i) =>
        i === index ? { ...row, offpeakWindows: row.offpeakWindows.filter((window) => window.id !== windowID) } : row,
      ),
    );
  }

  function addRow() {
    setRows((current) => [
      ...current,
      {
        id: nextDraftID(),
        model: "",
        input: "0",
        output: "0",
        cacheRead: "0",
        cacheWrite: "0",
        offpeakWindows: [],
        offpeakTimezone: "Asia/Shanghai",
        offpeakWeekends: false,
        offpeakCNHolidays: false,
        offpeakCNWorkdaysAsWeekend: false,
        offpeakInput: "0",
        offpeakOutput: "0",
        offpeakCacheRead: "0",
        offpeakCacheWrite: "0",
      },
    ]);
  }

  function removeRow(index: number) {
    setRows((current) => current.filter((_, i) => i !== index));
  }

  async function save() {
    const seen = new Set<string>();
    const items: LLMPrice[] = [];
    for (const row of rows) {
      const model = row.model.trim();
      if (!model) {
        toast.error("模型名不能为空");
        return;
      }
      if (seen.has(model)) {
        toast.error(`模型 ${model} 重复`);
        return;
      }
      seen.add(model);
      const windows = row.offpeakWindows
        .map((window) => ({ start: window.start.trim(), end: window.end.trim() }))
        .filter((window) => window.start || window.end);
      if (windows.length > 8) {
        toast.error(`模型 ${model} 最多配置 8 个谷时时段`);
        return;
      }
      const seenWindows = new Set<string>();
      for (const window of windows) {
        if (!window.start || !window.end) {
          toast.error(`模型 ${model} 的每个谷时时段都必须同时填写开始和结束`);
          return;
        }
        if (window.start === window.end) {
          toast.error(`模型 ${model} 的谷时开始和结束不能相同`);
          return;
        }
        const key = `${window.start}-${window.end}`;
        if (seenWindows.has(key)) {
          toast.error(`模型 ${model} 的谷时时段 ${key} 重复`);
          return;
        }
        seenWindows.add(key);
      }
      const values = [
        num(row.input),
        num(row.output),
        num(row.cacheRead),
        num(row.cacheWrite),
        num(row.offpeakInput),
        num(row.offpeakOutput),
        num(row.offpeakCacheRead),
        num(row.offpeakCacheWrite),
      ];
      if (values.some((v) => !Number.isFinite(v) || v < 0)) {
        toast.error(`模型 ${model} 的价格必须是非负数`);
        return;
      }
      items.push({
        model,
        input_per_million: values[0],
        output_per_million: values[1],
        cache_read_per_million: values[2],
        cache_write_per_million: values[3],
        offpeak_windows: windows,
        offpeak_timezone: row.offpeakTimezone.trim() || "Asia/Shanghai",
        offpeak_weekends: row.offpeakWeekends,
        offpeak_cn_holidays: row.offpeakCNHolidays,
        offpeak_cn_workdays_as_weekend: row.offpeakCNWorkdaysAsWeekend,
        offpeak_input_per_million: values[4],
        offpeak_output_per_million: values[5],
        offpeak_cache_read_per_million: values[6],
        offpeak_cache_write_per_million: values[7],
      });
    }
    setSaving(true);
    try {
      setRows((await api.saveLLMPrices(items)).map(draftOf));
      toast.success("价格表已保存");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  if (loading) {
    return (
      <div className="flex min-h-40 items-center justify-center">
        <Spinner />
      </div>
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>模型价格</CardTitle>
        <CardDescription>
          每百万 token 的 USD 价格。上方四项是峰时价；谷时支持按日内时段、周末、中国法定节假日全天优惠，
          未命中谷时规则的时间都按峰时价计费。`default` 是未登记模型的兜底，全为 0 的模型按“未计价”展示，不会伪造成本。
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <Table className="min-w-[48rem]">
          <TableHeader>
            <TableRow>
              <TableHead>模型</TableHead>
              <TableHead className="w-32 text-right">峰时输入 / M</TableHead>
              <TableHead className="w-32 text-right">峰时输出 / M</TableHead>
              <TableHead className="w-32 text-right">峰时 Cache 读 / M</TableHead>
              <TableHead className="w-32 text-right">峰时 Cache 写 / M</TableHead>
              <TableHead className="w-12" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.length === 0 ? (
              <TableRow>
                <TableCell colSpan={6} className="py-10 text-center text-muted-foreground">
                  还没有价格行。添加模型价格后，成本卡才会计算费用。
                </TableCell>
              </TableRow>
            ) : (
              rows.map((row, index) => (
                <React.Fragment key={row.id}>
                  <TableRow>
                    <TableCell>
                      <Input
                        value={row.model}
                        onChange={(e) => patch(index, "model", e.target.value)}
                        placeholder="例如 deepseek-chat 或 default"
                        className="font-mono"
                      />
                    </TableCell>
                    {(["input", "output", "cacheRead", "cacheWrite"] as const).map((key) => (
                      <TableCell key={key}>
                        <Input
                          inputMode="decimal"
                          value={row[key]}
                          onChange={(e) => patch(index, key, e.target.value)}
                          className="text-right font-mono"
                        />
                      </TableCell>
                    ))}
                    <TableCell>
                      <Button variant="ghost" size="icon-sm" onClick={() => removeRow(index)} aria-label="删除价格行">
                        <Trash2Icon />
                      </Button>
                    </TableCell>
                  </TableRow>
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={6} className="bg-muted/20 pt-0 pb-3">
                      <div className="grid gap-3 rounded-md border border-dashed p-3 md:grid-cols-[minmax(18rem,1.5fr)_minmax(9rem,1fr)_repeat(4,minmax(6rem,1fr))] md:items-start">
                        <div className="flex flex-col gap-2">
                          <span className="text-muted-foreground text-xs">谷时时段（可添加多个）</span>
                          {row.offpeakWindows.length === 0 ? (
                            <span className="text-muted-foreground text-xs">
                              {row.offpeakWeekends || row.offpeakCNHolidays
                                ? "未设置每日时段：仅周末 / 法定节假日全天按谷时计费"
                                : "未设置：全天按上方峰时价计费"}
                            </span>
                          ) : (
                            row.offpeakWindows.map((window) => (
                              <div key={window.id} className="flex items-end gap-1.5">
                                <div className="flex flex-col gap-1">
                                  <span className="text-[10px] text-muted-foreground">开始</span>
                                  <Input
                                    type="time"
                                    value={window.start}
                                    onChange={(e) => patchWindow(index, window.id, "start", e.target.value)}
                                    aria-label={`${row.model || "模型"} 谷时开始`}
                                    className="h-8 w-28 font-mono"
                                  />
                                </div>
                                <div className="flex flex-col gap-1">
                                  <span className="text-[10px] text-muted-foreground">结束</span>
                                  <Input
                                    type="time"
                                    value={window.end}
                                    onChange={(e) => patchWindow(index, window.id, "end", e.target.value)}
                                    aria-label={`${row.model || "模型"} 谷时结束`}
                                    className="h-8 w-28 font-mono"
                                  />
                                </div>
                                <Button
                                  variant="ghost"
                                  size="icon-sm"
                                  onClick={() => removeWindow(index, window.id)}
                                  aria-label="删除谷时时段"
                                >
                                  <Trash2Icon />
                                </Button>
                              </div>
                            ))
                          )}
                          <Button variant="outline" size="sm" className="w-fit" onClick={() => addWindow(index)}>
                            <PlusIcon /> 添加谷时时段
                          </Button>
                        </div>
                        <div className="flex flex-col gap-1">
                          <span className="text-muted-foreground text-xs">时区（默认北京时间）</span>
                          <Input
                            value={row.offpeakTimezone}
                            onChange={(e) => patch(index, "offpeakTimezone", e.target.value)}
                            placeholder="Asia/Shanghai"
                            className="h-8 font-mono"
                          />
                        </div>
                        {(
                          [
                            ["offpeakInput", "谷时输入 / M"],
                            ["offpeakOutput", "谷时输出 / M"],
                            ["offpeakCacheRead", "谷时 Cache 读 / M"],
                            ["offpeakCacheWrite", "谷时 Cache 写 / M"],
                          ] as const
                        ).map(([key, label]) => (
                          <div key={key} className="flex flex-col gap-1">
                            <span className="text-muted-foreground text-xs">{label}</span>
                            <Input
                              inputMode="decimal"
                              value={row[key]}
                              onChange={(e) => patch(index, key, e.target.value)}
                              className="h-8 text-right font-mono"
                            />
                          </div>
                        ))}
                        <p className="text-muted-foreground text-xs md:col-span-6">
                          可添加多个日内谷时时段并支持跨午夜（如 22:30–08:30）。勾选“周末”或“中国法定节假日”后，
                          对应日期 00:00–24:00
                          全天按谷时计费（默认将国务院调休补班的周六/周日视为工作日，仅日内时段享谷时）。
                        </p>
                        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-dashed pt-3 md:col-span-6">
                          <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
                            <div className="flex items-center gap-2">
                              <Checkbox
                                id={`offpeak-weekends-${row.id}`}
                                checked={row.offpeakWeekends}
                                onCheckedChange={(v) => patch(index, "offpeakWeekends", Boolean(v))}
                              />
                              <label
                                htmlFor={`offpeak-weekends-${row.id}`}
                                className="cursor-pointer text-xs select-none"
                              >
                                周末全天谷时（周六/周日）
                              </label>
                            </div>
                            <div className="flex items-center gap-2">
                              <Checkbox
                                id={`offpeak-cn-holidays-${row.id}`}
                                checked={row.offpeakCNHolidays}
                                onCheckedChange={(v) => patch(index, "offpeakCNHolidays", Boolean(v))}
                              />
                              <label
                                htmlFor={`offpeak-cn-holidays-${row.id}`}
                                className="cursor-pointer text-xs select-none"
                              >
                                中国法定节假日全天谷时（内置 2025–2027）
                              </label>
                            </div>
                            {row.offpeakWeekends && row.offpeakCNHolidays ? (
                              <div className="flex items-center gap-2">
                                <Checkbox
                                  id={`offpeak-cn-workdays-${row.id}`}
                                  checked={!row.offpeakCNWorkdaysAsWeekend}
                                  onCheckedChange={(v) => patch(index, "offpeakCNWorkdaysAsWeekend", !v)}
                                />
                                <label
                                  htmlFor={`offpeak-cn-workdays-${row.id}`}
                                  className="cursor-pointer text-xs select-none"
                                >
                                  调休补班日按工作日计峰谷
                                </label>
                              </div>
                            ) : null}
                          </div>
                          <div className="flex flex-wrap items-center gap-2">
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              onClick={() => applyDeepSeekPreset(index)}
                            >
                              <SparklesIcon /> 套用 DeepSeek 峰谷规则
                            </Button>
                            <Button type="button" variant="ghost" size="sm" onClick={() => setHolidayOpen(true)}>
                              <CalendarDaysIcon /> 管理节假日日历
                            </Button>
                          </div>
                        </div>
                      </div>
                    </TableCell>
                  </TableRow>
                </React.Fragment>
              ))
            )}
          </TableBody>
        </Table>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={addRow}>
            <PlusIcon /> 添加模型
          </Button>
          <Button variant="outline" size="sm" onClick={() => setHolidayOpen(true)}>
            <CalendarDaysIcon /> 管理节假日日历
          </Button>
          <Button size="sm" onClick={() => void save()} disabled={saving}>
            <SaveIcon /> {saving ? "保存中…" : "保存价格表"}
          </Button>
        </div>
        <HolidayCalendarDialog open={holidayOpen} onOpenChange={setHolidayOpen} />
      </CardContent>
    </Card>
  );
}

function HolidayCalendarDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const [items, setItems] = React.useState<HolidayCalendarEntry[]>([]);
  const [years, setYears] = React.useState<number[]>([]);
  const [yearFilter, setYearFilter] = React.useState<string>("all");
  const [loading, setLoading] = React.useState(false);
  const [busy, setBusy] = React.useState(false);
  const [day, setDay] = React.useState("");
  const [kind, setKind] = React.useState<"holiday" | "workday">("holiday");
  const [name, setName] = React.useState("");

  const refresh = React.useCallback(async (targetYear: string) => {
    setLoading(true);
    try {
      const y = targetYear === "all" ? undefined : Number(targetYear);
      const data = await api.llmHolidays(y);
      setItems(data.items ?? []);
      setYears(data.years ?? []);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "加载节假日日历失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    if (open) void refresh(yearFilter);
  }, [open, yearFilter, refresh]);

  async function handleAdd(e: React.FormEvent) {
    e.preventDefault();
    const trimmedDay = day.trim();
    const trimmedName = name.trim();
    if (!/^\d{4}-\d{2}-\d{2}$/.test(trimmedDay)) {
      toast.error("请选择或输入有效的日期（YYYY-MM-DD）");
      return;
    }
    if (!trimmedName) {
      toast.error("请输入节假日或调休名称");
      return;
    }
    setBusy(true);
    try {
      await api.upsertLLMHoliday({ day: trimmedDay, kind, name: trimmedName });
      toast.success(`已保存 ${trimmedDay}`);
      setDay("");
      setName("");
      await refresh(yearFilter);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "保存日期失败");
    } finally {
      setBusy(false);
    }
  }

  async function handleDelete(targetDay: string) {
    setBusy(true);
    try {
      await api.deleteLLMHoliday(targetDay);
      toast.success(`已移除 ${targetDay}`);
      await refresh(yearFilter);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "删除日期失败");
    } finally {
      setBusy(false);
    }
  }

  async function handleReset() {
    setBusy(true);
    try {
      await api.resetLLMHolidays();
      toast.success("已恢复 2025–2027 内置国务院节假日与调休日历");
      await refresh(yearFilter);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "恢复内置日历失败");
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>中国法定节假日与调休日历</DialogTitle>
          <DialogDescription>
            内置 2025–2027 年国务院办公厅放假与调休安排（按价格行所设时区的本地日期判断）。 可补充 2028+
            年份、服务商活动全天谷时日，或覆盖调整内置日期。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="text-muted-foreground text-xs">筛选年份</span>
            <NativeSelect
              size="sm"
              value={yearFilter}
              onChange={(e) => setYearFilter(e.target.value)}
              aria-label="筛选节假日年份"
            >
              <NativeSelectOption value="all">全部年份</NativeSelectOption>
              {years.map((y) => (
                <NativeSelectOption key={y} value={String(y)}>
                  {y} 年
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={busy || loading}
            onClick={() => void handleReset()}
          >
            <RotateCcwIcon /> 恢复内置日历
          </Button>
        </div>

        <form
          onSubmit={(e) => void handleAdd(e)}
          className="grid gap-2 rounded-md border bg-muted/20 p-3 sm:grid-cols-[9.5rem_10.5rem_1fr_auto] sm:items-end"
        >
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">日期</span>
            <Input
              type="date"
              value={day}
              onChange={(e) => setDay(e.target.value)}
              aria-label="新增或覆盖日期"
              className="h-8 font-mono"
            />
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">类型</span>
            <NativeSelect
              size="default"
              value={kind}
              onChange={(e) => setKind(e.target.value === "workday" ? "workday" : "holiday")}
              aria-label="日期类型"
              className="w-full"
            >
              <NativeSelectOption value="holiday">节假日（全天谷时）</NativeSelectOption>
              <NativeSelectOption value="workday">调休补班（按工作日）</NativeSelectOption>
            </NativeSelect>
          </div>
          <div className="flex flex-col gap-1">
            <span className="text-muted-foreground text-xs">名称 / 备注</span>
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="例如 2028 元旦 / 活动全天谷时"
              className="h-8"
            />
          </div>
          <Button type="submit" size="sm" disabled={busy}>
            <PlusIcon /> 添加 / 覆盖
          </Button>
        </form>

        <div className="max-h-72 overflow-y-auto rounded-md border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-28">日期</TableHead>
                <TableHead className="w-40">类型</TableHead>
                <TableHead>名称</TableHead>
                <TableHead className="w-20">来源</TableHead>
                <TableHead className="w-12" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {loading ? (
                <TableRow>
                  <TableCell colSpan={5} className="py-6 text-center text-muted-foreground text-xs">
                    <Spinner className="mr-1.5 inline" /> 加载节假日日历中…
                  </TableCell>
                </TableRow>
              ) : items.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={5} className="py-6 text-center text-muted-foreground text-xs">
                    当前筛选年份下暂无记录，可点击上方“恢复内置日历”或手动添加。
                  </TableCell>
                </TableRow>
              ) : (
                items.map((item) => (
                  <TableRow key={item.day}>
                    <TableCell className="font-mono text-xs">{item.day}</TableCell>
                    <TableCell>
                      {item.kind === "holiday" ? (
                        <Badge variant="default">节假日 · 全天谷时</Badge>
                      ) : (
                        <Badge variant="secondary">调休补班 · 按工作日</Badge>
                      )}
                    </TableCell>
                    <TableCell className="text-xs">{item.name || "—"}</TableCell>
                    <TableCell className="text-muted-foreground text-xs">{item.builtin ? "内置" : "自定义"}</TableCell>
                    <TableCell>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        disabled={busy}
                        onClick={() => void handleDelete(item.day)}
                        aria-label={`删除 ${item.day}`}
                      >
                        <Trash2Icon />
                      </Button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" size="sm" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
