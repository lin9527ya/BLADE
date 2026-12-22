"use client";

import Link from "next/link";

import { ChevronRightIcon, GlobeIcon, PlusIcon, RadarIcon, Trash2Icon } from "lucide-react";

import { Advanced, Field, Section, SubBlock } from "@/components/page-sections";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import type { FofaAccountDraft } from "@/lib/types";

import type { useSettingsState } from "./use-settings-state";

// 系统配置 · 情报来源（FOFA 多账号 + Quake / Hunter / Shodan / crt.sh）。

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
    quakeKeyInput,
    setQuakeKeyInput,
    quakeKeySet,
    quakeBaseURL,
    setQuakeBaseURL,
    quakeProxy,
    setQuakeProxy,
    hunterKeyInput,
    setHunterKeyInput,
    hunterKeySet,
    hunterBaseURL,
    setHunterBaseURL,
    hunterProxy,
    setHunterProxy,
    shodanKeyInput,
    setShodanKeyInput,
    shodanKeySet,
    shodanBaseURL,
    setShodanBaseURL,
    shodanProxy,
    setShodanProxy,
    crtshBaseURL,
    setCrtshBaseURL,
    crtshProxy,
    setCrtshProxy,
    intelProviders,
    extraIntelBusy,
    extraIntelTesting,
    extraIntelTestMsgs,
    saveExtraIntel,
    clearExtraIntelKey,
    testExtraIntel,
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
      hint="多源空间测绘与被动情报配置（FOFA / 360 Quake / 奇安信 Hunter / Shodan / crt.sh）。每次查询现读，改完立即生效（不影响运行中的任务）。"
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
              {intelRows.slice(0, 8).map((q) => (
                <div key={q.id} className="flex flex-wrap items-center gap-2 text-xs">
                  <span className="text-muted-foreground tabular-nums">
                    {new Date(q.created_at).toLocaleString("zh-CN", { hour12: false })}
                  </span>
                  <Badge variant="outline" className="px-1.5 py-0 font-mono text-[10px] uppercase">
                    {q.provider || "fofa"}
                  </Badge>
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

      <SubBlock
        title="多源空间测绘与被动情报（Quake / Hunter / Shodan / crt.sh）"
        icon={<GlobeIcon className="size-4 text-muted-foreground" />}
        actions={
          <Button type="button" size="sm" onClick={() => void saveExtraIntel()} disabled={!loaded || extraIntelBusy}>
            保存多源配置
          </Button>
        }
      >
        <div className="space-y-2 text-muted-foreground text-xs leading-relaxed">
          <p>
            Agent 与资产页的「情报搜索」均可通过 <code>provider</code> 参数按需选用以下引擎（所有源共用上方
            「平台侧每日上限」与查询台账）。API Key 仅存不回显，留空保存不会覆盖已有 Key；<b>crt.sh</b>{" "}
            为免费被动证书透明度子域检索，无需 Key 即可直接使用。
          </p>
          {intelProviders.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span>当前就绪状态：</span>
              {intelProviders.map((p) => (
                <Badge key={p.name} variant={p.configured ? "secondary" : "outline"} className="text-[11px]">
                  {p.name.toUpperCase()} ·{" "}
                  {!p.requires_key
                    ? "免 Key 就绪"
                    : p.configured
                      ? `已配置${p.accounts > 1 ? ` (${p.accounts})` : ""}`
                      : "未配置"}
                </Badge>
              ))}
            </div>
          )}
        </div>

        <div className="grid gap-3 lg:grid-cols-2">
          {/* 360 Quake */}
          <div className="space-y-3 rounded-md border p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 font-medium text-sm">
                360 Quake
                <Badge variant={quakeKeySet ? "secondary" : "outline"} className="text-[11px]">
                  {quakeKeySet ? "Key 已配置" : "未配置"}
                </Badge>
              </div>
              <div className="flex items-center gap-1.5">
                {quakeKeySet && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => void clearExtraIntelKey("quake")}
                    disabled={!loaded || extraIntelBusy}
                  >
                    清除 Key
                  </Button>
                )}
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void testExtraIntel("quake")}
                  disabled={!loaded || extraIntelTesting === "quake"}
                >
                  {extraIntelTesting === "quake" ? "测试中…" : "测试连接"}
                </Button>
              </div>
            </div>
            {extraIntelTestMsgs.quake && (
              <p className="rounded border bg-muted/20 p-2 text-muted-foreground text-xs">{extraIntelTestMsgs.quake}</p>
            )}
            <Field label={quakeKeySet ? "X-QuakeToken（已配置）" : "X-QuakeToken"} htmlFor="quake-key">
              <Input
                id="quake-key"
                type="password"
                autoComplete="off"
                placeholder={quakeKeySet ? "已配置 · 留空保持不变" : "填入 360 Quake API Key"}
                value={quakeKeyInput}
                onChange={(e) => setQuakeKeyInput(e.target.value)}
                disabled={!loaded || extraIntelBusy}
              />
            </Field>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="API 端点（留空用官方）" htmlFor="quake-base">
                <Input
                  id="quake-base"
                  autoComplete="off"
                  placeholder="https://quake.360.net"
                  value={quakeBaseURL}
                  onChange={(e) => setQuakeBaseURL(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
              <Field label="独立出口代理（留空跟随全局）" htmlFor="quake-proxy">
                <Input
                  id="quake-proxy"
                  autoComplete="off"
                  placeholder="http://127.0.0.1:7897"
                  value={quakeProxy}
                  onChange={(e) => setQuakeProxy(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
            </div>
          </div>

          {/* 奇安信 Hunter */}
          <div className="space-y-3 rounded-md border p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 font-medium text-sm">
                奇安信 Hunter（鹰图）
                <Badge variant={hunterKeySet ? "secondary" : "outline"} className="text-[11px]">
                  {hunterKeySet ? "Key 已配置" : "未配置"}
                </Badge>
              </div>
              <div className="flex items-center gap-1.5">
                {hunterKeySet && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => void clearExtraIntelKey("hunter")}
                    disabled={!loaded || extraIntelBusy}
                  >
                    清除 Key
                  </Button>
                )}
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void testExtraIntel("hunter")}
                  disabled={!loaded || extraIntelTesting === "hunter"}
                >
                  {extraIntelTesting === "hunter" ? "测试中…" : "测试连接"}
                </Button>
              </div>
            </div>
            {extraIntelTestMsgs.hunter && (
              <p className="rounded border bg-muted/20 p-2 text-muted-foreground text-xs">
                {extraIntelTestMsgs.hunter}
              </p>
            )}
            <Field label={hunterKeySet ? "API Key（已配置）" : "API Key"} htmlFor="hunter-key">
              <Input
                id="hunter-key"
                type="password"
                autoComplete="off"
                placeholder={hunterKeySet ? "已配置 · 留空保持不变" : "填入奇安信 Hunter API Key"}
                value={hunterKeyInput}
                onChange={(e) => setHunterKeyInput(e.target.value)}
                disabled={!loaded || extraIntelBusy}
              />
            </Field>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="API 端点（留空用官方）" htmlFor="hunter-base">
                <Input
                  id="hunter-base"
                  autoComplete="off"
                  placeholder="https://hunter.qianxin.com"
                  value={hunterBaseURL}
                  onChange={(e) => setHunterBaseURL(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
              <Field label="独立出口代理（留空跟随全局）" htmlFor="hunter-proxy">
                <Input
                  id="hunter-proxy"
                  autoComplete="off"
                  placeholder="http://127.0.0.1:7897"
                  value={hunterProxy}
                  onChange={(e) => setHunterProxy(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
            </div>
          </div>

          {/* Shodan */}
          <div className="space-y-3 rounded-md border p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 font-medium text-sm">
                Shodan
                <Badge variant={shodanKeySet ? "secondary" : "outline"} className="text-[11px]">
                  {shodanKeySet ? "Key 已配置" : "未配置"}
                </Badge>
              </div>
              <div className="flex items-center gap-1.5">
                {shodanKeySet && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    onClick={() => void clearExtraIntelKey("shodan")}
                    disabled={!loaded || extraIntelBusy}
                  >
                    清除 Key
                  </Button>
                )}
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void testExtraIntel("shodan")}
                  disabled={!loaded || extraIntelTesting === "shodan"}
                >
                  {extraIntelTesting === "shodan" ? "测试中…" : "测试连接"}
                </Button>
              </div>
            </div>
            {extraIntelTestMsgs.shodan && (
              <p className="rounded border bg-muted/20 p-2 text-muted-foreground text-xs">
                {extraIntelTestMsgs.shodan}
              </p>
            )}
            <Field label={shodanKeySet ? "API Key（已配置）" : "API Key"} htmlFor="shodan-key">
              <Input
                id="shodan-key"
                type="password"
                autoComplete="off"
                placeholder={shodanKeySet ? "已配置 · 留空保持不变" : "填入 Shodan API Key"}
                value={shodanKeyInput}
                onChange={(e) => setShodanKeyInput(e.target.value)}
                disabled={!loaded || extraIntelBusy}
              />
            </Field>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="API 端点（留空用官方）" htmlFor="shodan-base">
                <Input
                  id="shodan-base"
                  autoComplete="off"
                  placeholder="https://api.shodan.io"
                  value={shodanBaseURL}
                  onChange={(e) => setShodanBaseURL(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
              <Field label="独立出口代理（留空跟随全局）" htmlFor="shodan-proxy">
                <Input
                  id="shodan-proxy"
                  autoComplete="off"
                  placeholder="http://127.0.0.1:7897"
                  value={shodanProxy}
                  onChange={(e) => setShodanProxy(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
            </div>
          </div>

          {/* crt.sh */}
          <div className="space-y-3 rounded-md border p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 font-medium text-sm">
                crt.sh（证书透明度）
                <Badge variant="secondary" className="text-[11px]">
                  免 Key · 开箱即用
                </Badge>
              </div>
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => void testExtraIntel("crtsh")}
                disabled={!loaded || extraIntelTesting === "crtsh"}
              >
                {extraIntelTesting === "crtsh" ? "测试中…" : "测试连通性"}
              </Button>
            </div>
            {extraIntelTestMsgs.crtsh && (
              <p className="rounded border bg-muted/20 p-2 text-muted-foreground text-xs">{extraIntelTestMsgs.crtsh}</p>
            )}
            <p className="text-muted-foreground text-xs">
              免费公开证书透明度日志检索，传入根域名（如 <code>example.com</code>）即可被动收集历史子域名，无需 API
              Key。
            </p>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="端点镜像（留空用官方）" htmlFor="crtsh-base">
                <Input
                  id="crtsh-base"
                  autoComplete="off"
                  placeholder="https://crt.sh"
                  value={crtshBaseURL}
                  onChange={(e) => setCrtshBaseURL(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
              <Field label="独立出口代理（留空跟随全局）" htmlFor="crtsh-proxy">
                <Input
                  id="crtsh-proxy"
                  autoComplete="off"
                  placeholder="http://127.0.0.1:7897"
                  value={crtshProxy}
                  onChange={(e) => setCrtshProxy(e.target.value)}
                  disabled={!loaded || extraIntelBusy}
                />
              </Field>
            </div>
          </div>
        </div>
      </SubBlock>
    </Section>
  );
}
