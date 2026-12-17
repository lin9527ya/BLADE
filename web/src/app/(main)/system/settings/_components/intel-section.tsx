"use client";

import Link from "next/link";

import { ChevronRightIcon, PlusIcon, RadarIcon, Trash2Icon } from "lucide-react";

import { Advanced, Field, Section, SubBlock } from "@/components/page-sections";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import type { FofaAccountDraft } from "@/lib/types";

import type { useSettingsState } from "./use-settings-state";

// 系统配置 · 情报来源（FOFA 多账号）。

export function IntelligenceSection({ s }: { s: ReturnType<typeof useSettingsState> }) {
  const {
    loaded,
    intelAccounts,
    setIntelAccounts,
    intelQuota,
    setIntelQuota,
    intelUsed,
    intelBusy,
    intelTesting,
    intelTestMsg,
    intelRows,
    saveIntel,
    testIntel,
  } = s;

  const updateAccount = (index: number, patch: Partial<FofaAccountDraft>) => {
    setIntelAccounts((rows) => rows.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  };
  const addAccount = () => {
    setIntelAccounts((rows) =>
      rows.length >= 20
        ? rows
        : [...rows, { name: "", key: "", email: "", base_url: "", proxy: "", enabled: true, key_set: false }],
    );
  };
  const removeAccount = (index: number) => {
    setIntelAccounts((rows) => rows.filter((_, i) => i !== index));
  };

  return (
    <Section
      title="情报来源"
      hint="测绘引擎配置。支持多个 FOFA 账号（不同 API 端点/Key/邮箱/代理）；每次查询现读，改完立即生效（不影响运行中的任务）。"
    >
      <SubBlock
        title="情报源（FOFA）· 多账号轮询"
        icon={<RadarIcon className="size-4 text-muted-foreground" />}
        actions={
          <>
            <Button type="button" size="sm" onClick={() => void saveIntel()} disabled={!loaded || intelBusy}>
              保存
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => void testIntel()}
              disabled={!loaded || intelTesting}
            >
              {intelTesting ? "测试中…" : "测试连接"}
            </Button>
          </>
        }
      >
        <div className="text-muted-foreground text-xs leading-relaxed">
          给 Agent 一个「自己去查互联网资产」的工具（当前接入 <b>FOFA</b>）。查到的东西
          <b>只进回执、不入库、不自动纳入测试范围</b>
          ——要不要登记成资产（insert_assets）、要不要纳入本任务范围（add_task_scope） 由 Agent
          或人显式决定，资产拦截规则照常生效。
          <br />
          可以配置多个账号：<b>搜索时会在已启用的账号之间轮流使用</b>；某个账号失败（Key
          无效、额度不足、端点/网络异常）会自动尝试下一个账号。 每个账号可以有不同的 API
          端点、Key、邮箱与独立出口代理。Key 只存不回显，这里只显示「是否已配置」；编辑时留空 = 保持该账号原有 Key
          不变。
          <br />
          每次真实查询都会记入台账并占用<b>平台侧每日上限</b>（FOFA 自己的额度之外再加一道闸，防模型一天把额度刷光）。
        </div>

        {intelTestMsg && (
          <p className="whitespace-pre-line rounded-md border bg-muted/20 p-2 text-muted-foreground text-xs">
            {intelTestMsg}
          </p>
        )}

        <div className="space-y-3">
          {intelAccounts.length === 0 && (
            <div className="rounded-md border border-dashed p-4 text-muted-foreground text-sm">
              还没有 FOFA 账号。点击「添加账号」填入 API Key（以及可选的端点/邮箱/代理）。
            </div>
          )}
          {intelAccounts.map((acct, index) => (
            <div key={acct.id ?? `new-${index}`} className="space-y-3 rounded-md border p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 font-medium text-sm">
                  账号 {index + 1}
                  {acct.key_set && (
                    <span className="rounded bg-muted px-1.5 py-0.5 font-normal text-[11px] text-muted-foreground">
                      Key 已配置
                    </span>
                  )}
                  {!acct.enabled && (
                    <span className="rounded bg-muted px-1.5 py-0.5 font-normal text-[11px] text-muted-foreground">
                      已停用
                    </span>
                  )}
                </div>
                <div className="flex items-center gap-3">
                  <label className="flex cursor-pointer items-center gap-1.5 text-muted-foreground text-xs">
                    <Checkbox
                      checked={acct.enabled}
                      onCheckedChange={(checked) => updateAccount(index, { enabled: checked === true })}
                      aria-label={`启用账号 ${index + 1}`}
                    />
                    启用
                  </label>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => removeAccount(index)}
                    disabled={intelBusy}
                  >
                    <Trash2Icon className="size-3.5" />
                    移除
                  </Button>
                </div>
              </div>
              <div className="grid gap-3 md:grid-cols-2">
                <Field label="名称（可选备注）" htmlFor={`fofa-account-name-${index}`}>
                  <Input
                    id={`fofa-account-name-${index}`}
                    autoComplete="off"
                    placeholder="例如：企业版主账号"
                    value={acct.name}
                    onChange={(e) => updateAccount(index, { name: e.target.value })}
                    disabled={!loaded || intelBusy}
                  />
                </Field>
                <Field label="API 端点（留空用官方 https://fofa.info）" htmlFor={`fofa-account-base-${index}`}>
                  <Input
                    id={`fofa-account-base-${index}`}
                    autoComplete="off"
                    placeholder="https://fofa.info"
                    value={acct.base_url}
                    onChange={(e) => updateAccount(index, { base_url: e.target.value })}
                    disabled={!loaded || intelBusy}
                  />
                </Field>
                <Field label="账号邮箱（老账号需要，新账号留空）" htmlFor={`fofa-account-email-${index}`}>
                  <Input
                    id={`fofa-account-email-${index}`}
                    autoComplete="off"
                    placeholder="可选"
                    value={acct.email}
                    onChange={(e) => updateAccount(index, { email: e.target.value })}
                    disabled={!loaded || intelBusy}
                  />
                </Field>
                <Field label="独立出口代理（留空跟随全局代理）" htmlFor={`fofa-account-proxy-${index}`}>
                  <Input
                    id={`fofa-account-proxy-${index}`}
                    autoComplete="off"
                    placeholder="http://127.0.0.1:7897"
                    value={acct.proxy}
                    onChange={(e) => updateAccount(index, { proxy: e.target.value })}
                    disabled={!loaded || intelBusy}
                  />
                </Field>
                <div className="md:col-span-2">
                  <Field
                    label={acct.key_set ? "API Key（已配置）" : "API Key（必填）"}
                    htmlFor={`fofa-account-key-${index}`}
                  >
                    <Input
                      id={`fofa-account-key-${index}`}
                      type="password"
                      autoComplete="off"
                      placeholder={acct.key_set ? "已配置 · 留空表示不修改" : "填入该账号的 FOFA API Key"}
                      value={acct.key}
                      onChange={(e) => updateAccount(index, { key: e.target.value })}
                      disabled={!loaded || intelBusy}
                    />
                  </Field>
                </div>
              </div>
            </div>
          ))}
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={addAccount}
            disabled={!loaded || intelBusy || intelAccounts.length >= 20}
          >
            <PlusIcon className="size-3.5" />
            添加账号
          </Button>
        </div>

        <Advanced title="高级：配额">
          <div className="grid gap-4 md:grid-cols-2">
            <Field label={<>平台侧每日上限（0 = 不限；今日已用 {intelUsed} 次）</>} htmlFor="intel-quota">
              <Input
                id="intel-quota"
                inputMode="numeric"
                autoComplete="off"
                value={intelQuota}
                onChange={(e) => setIntelQuota(e.target.value.replace(/[^0-9]/g, ""))}
                disabled={!loaded || intelBusy}
              />
            </Field>
          </div>
        </Advanced>

        {intelRows.length > 0 && (
          <Collapsible>
            <CollapsibleTrigger className="group flex items-center gap-1.5 font-medium text-muted-foreground text-xs hover:text-foreground">
              <ChevronRightIcon className="size-3.5 transition-transform group-data-[state=open]:rotate-90" />
              最近查询台账（{intelRows.length} 条，审计与排障）
            </CollapsibleTrigger>
            <CollapsibleContent className="mt-3 flex flex-col gap-1">
              {intelRows.slice(0, 5).map((q) => (
                <div key={q.id} className="flex flex-wrap items-center gap-2 text-xs">
                  <span className="text-muted-foreground tabular-nums">
                    {new Date(q.created_at).toLocaleString("zh-CN", { hour12: false })}
                  </span>
                  <code className="max-w-80 truncate rounded bg-muted px-1">{q.expr}</code>
                  <span className={q.error ? "text-red-500" : "text-muted-foreground"}>
                    {q.error ? `失败：${q.error}` : `命中 ${q.total_hits} 条 · 取回 ${q.returned} 条`}
                  </span>
                  {q.task_id && (
                    <Link
                      href={`/function/tasks/detail?id=${encodeURIComponent(q.task_id)}`}
                      className="hover:underline"
                    >
                      任务 #{q.task_id}
                    </Link>
                  )}
                </div>
              ))}
            </CollapsibleContent>
          </Collapsible>
        )}
      </SubBlock>
    </Section>
  );
}
