"use client";

import { CpuIcon, GaugeIcon, ShieldCheckIcon } from "lucide-react";

import { Field, Section, SubBlock, SwitchRow } from "@/components/page-sections";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Switch } from "@/components/ui/switch";

import type { useSettingsState } from "./use-settings-state";

// 系统配置 · 执行与并发。

export function RuntimeSection({ s }: { s: ReturnType<typeof useSettingsState> }) {
  const {
    loaded,
    workers,
    setWorkers,
    savingWorkers,
    tokenBudget,
    setTokenBudget,
    tokenBudgetPause,
    toggleTokenBudgetPause,
    savingBudget,
    llmBudgetUSD,
    setLLMBudgetUSD,
    llmBudgetAlertPct,
    setLLMBudgetAlertPct,
    savingLLMBudget,
    saveLLMBudget,
    compactorProfileID,
    setCompactorProfileID,
    llmProfiles,
    savingCompactorProfile,
    saveCompactorProfile,
    observerProjectorLLM,
    savingObserverProjectorLLM,
    toggleObserverProjectorLLM,
    hostileAutoFreeze,
    savingHostileAutoFreeze,
    toggleHostileAutoFreeze,
    stagnationAutoConclude,
    savingStagnationAutoConclude,
    toggleStagnationAutoConclude,
    plannerAutoContextReset,
    savingPlannerAutoContextReset,
    togglePlannerAutoContextReset,
    boundedView,
    setBoundedView,
    savingBoundedView,
    saveBoundedView,
    execCPU,
    setExecCPU,
    execMem,
    setExecMem,
    execProcs,
    setExecProcs,
    execMaxActive,
    setExecMaxActive,
    execMaxAge,
    setExecMaxAge,
    mcpConcurrent,
    setMcpConcurrent,
    mcpBreakerFails,
    setMcpBreakerFails,
    mcpBreakerCooldown,
    setMcpBreakerCooldown,
    savingLimits,
    saveLimits,
    saveWorkers,
    saveTokenBudget,
    logLevel,
    setLogLevel,
    savingLogLevel,
    saveLogLevel,
  } = s;

  return (
    <Section title="执行与并发" hint="改完对之后启动的任务与之后提交的长任务执行生效（运行中的任务不受影响）。">
      <SubBlock title="日志级别" icon={<CpuIcon className="size-4 text-muted-foreground" />}>
        <Field
          label="最低级别"
          htmlFor="log-level"
          hint="低于该级别的日志仍写终端，但不进日志页、不落库、不推 SSE。debug 用于排障，会产生较多日志。"
        >
          <div className="flex flex-wrap items-center gap-2">
            <Select value={logLevel} onValueChange={(v) => setLogLevel(v as typeof logLevel)}>
              <SelectTrigger id="log-level" className="w-40">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="debug">debug</SelectItem>
                  <SelectItem value="info">info（默认）</SelectItem>
                  <SelectItem value="warn">warn</SelectItem>
                  <SelectItem value="error">error</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
            <Button size="sm" onClick={() => void saveLogLevel()} disabled={savingLogLevel || !loaded}>
              {savingLogLevel ? <Spinner data-icon="inline-start" /> : null}
              保存
            </Button>
          </div>
        </Field>
      </SubBlock>
      <SubBlock title="任务 Token 预算" icon={<GaugeIcon className="size-4 text-muted-foreground" />}>
        <Field
          label="预算（token 数）"
          htmlFor="token-budget"
          hint={
            <>
              按任务累计 LLM 用量（输入+输出）：到 <b>70% / 85% / 95%</b> 各向 planner 投递一次收敛提示。 达到{" "}
              <b>100%</b> 时默认<b>仅告警并继续</b>；只有开启下方“预算耗尽时暂停任务”才会暂停等待人工确认。 留空或填{" "}
              <b>0</b> = 关闭护栏。
              <br />
              这是<b>体量护栏</b>：缓存命中的 token 也按全量计入，不代表实际费用。
              <br />
              {Number(tokenBudget) > 0
                ? `已配置 · ${tokenBudgetPause ? "耗尽时暂停" : "耗尽仅告警"}`
                : "未配置 · 任务不设 token 上限"}
            </>
          }
        >
          <div className="flex items-center gap-2">
            <Input
              id="token-budget"
              inputMode="numeric"
              autoComplete="off"
              className="max-w-xl"
              placeholder="例如 2000000（0 = 关闭）"
              value={tokenBudget}
              disabled={!loaded || savingBudget}
              onChange={(e) => setTokenBudget(e.target.value)}
            />
            <Button type="button" onClick={saveTokenBudget} disabled={!loaded || savingBudget}>
              保存
            </Button>
          </div>
        </Field>
        <SwitchRow
          id="token-budget-pause"
          label="预算耗尽时暂停任务（默认仅告警）"
          hint="开启后，任务用量达到 100% 会暂停并等待人工确认；关闭时只向 planner 投递收敛提示，任务继续。"
          checked={tokenBudgetPause}
          disabled={!loaded || savingBudget}
          onChange={toggleTokenBudgetPause}
        />
      </SubBlock>

      <SubBlock title="LLM 成本预算" icon={<GaugeIcon className="size-4 text-muted-foreground" />}>
        <Field
          label="月度预算（USD）"
          htmlFor="llm-monthly-budget"
          hint={
            <>
              按模型价格表估算本月成本；达到告警阈值后写入站内收件箱。填 <b>0</b> = 不设预算。 价格表在「系统 → LLM →
              模型价格」维护。
            </>
          }
        >
          <div className="flex flex-wrap items-center gap-2">
            <Input
              id="llm-monthly-budget"
              inputMode="decimal"
              className="max-w-40"
              value={llmBudgetUSD}
              disabled={!loaded || savingLLMBudget}
              onChange={(e) => setLLMBudgetUSD(e.target.value)}
            />
            <span className="text-muted-foreground text-xs">USD / 月</span>
            <Input
              aria-label="预算告警阈值"
              inputMode="numeric"
              className="max-w-24"
              value={llmBudgetAlertPct}
              disabled={!loaded || savingLLMBudget}
              onChange={(e) => setLLMBudgetAlertPct(e.target.value)}
            />
            <span className="text-muted-foreground text-xs">% 告警</span>
            <Button type="button" onClick={saveLLMBudget} disabled={!loaded || savingLLMBudget}>
              保存
            </Button>
          </div>
        </Field>
      </SubBlock>

      <SubBlock title="压缩摘要模型（可选）" icon={<CpuIcon className="size-4 text-muted-foreground" />}>
        <Field
          label="摘要/压缩使用哪个 LLM 配置"
          htmlFor="compactor-profile"
          hint="默认跟随任务链（与 planner 相同的模型）。选一个独立配置后，冷节点摘要与上下文压缩改用该模型；工具循环本身仍用任务模型。改完对之后启动的 run 生效。"
        >
          <div className="flex flex-wrap items-center gap-2">
            <Select value={compactorProfileID} onValueChange={setCompactorProfileID}>
              <SelectTrigger id="compactor-profile" className="w-96">
                <SelectValue placeholder="跟随任务链" />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  <SelectItem value="0">跟随任务链 / 角色绑定（默认）</SelectItem>
                  {llmProfiles.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name} · {p.model}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            <Button size="sm" onClick={() => void saveCompactorProfile()} disabled={!loaded || savingCompactorProfile}>
              {savingCompactorProfile ? <Spinner data-icon="inline-start" /> : null}
              保存
            </Button>
          </div>
        </Field>
        <SwitchRow
          id="observer-projector-llm"
          label="异步快模型观察者 Projector（可选）"
          hint="0-Token 确定性 Observer（重复循环纠偏、同资产新突破广播）默认常开。开启本项后，对零产出终态意图额外使用上方「压缩摘要模型」做一次无历史包袱的轻量提炼，补抽遗漏的死胡同或线索（需已配置独立压缩摘要模型）。"
          checked={observerProjectorLLM}
          disabled={!loaded || savingObserverProjectorLLM}
          onChange={toggleObserverProjectorLLM}
        />
        <SwitchRow
          id="hostile-target-auto-freeze"
          label="敌对目标/反制陷阱自动冻结任务"
          hint="当 Guard 捕获 Canary 诱饵外泄、恶意 .git/config、pickle/kubeconfig 反制陷阱或 CanaryToken 域名时，平台默认立即向同目标并发 Worker 广播高优告警并写入黑板固定事实；开启本项后还将自动暂停任务等待人工复核。"
          checked={hostileAutoFreeze}
          disabled={!loaded || savingHostileAutoFreeze}
          onChange={toggleHostileAutoFreeze}
        />
        <SwitchRow
          id="stagnation-auto-conclude"
          label="客观停滞自动止损释放槽位"
          hint="默认关闭：当某意图在多次纠偏后仍连续零新增节点/零新输出且无在跑长任务时，仅写入带生效前提的 Dead-End 避坑记录并提醒 Planner 分叉，不打断 Worker；开启后将由宿主自动止损释放并发槽位。"
          checked={stagnationAutoConclude}
          disabled={!loaded || savingStagnationAutoConclude}
          onChange={toggleStagnationAutoConclude}
        />
        <SwitchRow
          id="planner-auto-context-reset"
          label="Planner 持续偏航 / 长期零产出自动清空旧上下文"
          hint="默认开启：连续偏航纠偏（≥2 次）或热会话长期零产出且存在停滞路线时，自动切换至干净上下文解除认知锚定（保留黑板事实、待办与在跑意图，且保持静态 System+Tools 前缀缓存与模型池节点亲和）。若追求极致热会话历史缓存命中，可关闭本项，仅在需要时手动清空。"
          checked={plannerAutoContextReset}
          disabled={!loaded || savingPlannerAutoContextReset}
          onChange={togglePlannerAutoContextReset}
        />
      </SubBlock>

      <SubBlock title="态势视图" icon={<GaugeIcon className="size-4 text-muted-foreground" />}>
        <Field
          label="有界黑板视图"
          htmlFor="bounded-view"
          hint={
            <>
              开启时 planner 每轮只预取窗口化的态势（totals 真实、列表有上限，省 token），需要更多细节时由模型自己
              <b> graph_overview(detail=true) / list_facts</b> 翻页；关闭后每轮预取完整态势，<b>上下文更大但不再裁剪</b>
              。 只想让大模型自己决定看多少时，可以关掉它。
            </>
          }
        >
          <div className="flex items-center gap-3">
            <Switch
              id="bounded-view"
              checked={boundedView}
              disabled={!loaded || savingBoundedView}
              onCheckedChange={setBoundedView}
            />
            <Button size="sm" onClick={() => void saveBoundedView()} disabled={savingBoundedView || !loaded}>
              {savingBoundedView ? <Spinner data-icon="inline-start" /> : null}
              保存
            </Button>
          </div>
        </Field>
      </SubBlock>

      <SubBlock title="工作并发 · Work Agent 数" icon={<CpuIcon className="size-4 text-muted-foreground" />}>
        <Field
          label="并发工作 agent 数"
          htmlFor="workers"
          hint="单任务同时执行的最大 Worker 并发数（默认 3）。每个意图都会分配自己独立的 Worker 与独立会话、互不复用上下文；超过并发上限的新意图会在队列中处于待领状态，按优先级动态分配执行。数值越大并发探测越多、消耗也越高。"
        >
          <div className="flex items-center gap-2">
            <Input
              id="workers"
              type="number"
              min={1}
              className="w-32 font-mono text-sm"
              placeholder="3"
              value={workers}
              disabled={!loaded || savingWorkers}
              onChange={(e) => setWorkers(e.target.value)}
            />
            <Button type="button" size="sm" onClick={() => void saveWorkers()} disabled={!loaded || savingWorkers}>
              {savingWorkers ? <Spinner data-icon="inline-start" /> : null}
              保存
            </Button>
          </div>
        </Field>
      </SubBlock>

      <SubBlock
        title="长任务执行限额与 MCP 守卫"
        icon={<GaugeIcon className="size-4 text-muted-foreground" />}
        actions={
          <Button type="button" size="sm" onClick={() => void saveLimits()} disabled={!loaded || savingLimits}>
            保存
          </Button>
        }
      >
        <p className="text-muted-foreground text-xs leading-relaxed">
          长任务（run_execution）此前只有硬超时，没有 CPU/内存/进程数上限——一条跑飞的扫描就能把平台自己这台机器打满。
          这里给每次执行加 <code>ulimit</code> 前导（<b>0 = 该轴不限</b>）
          ：请求了什么、本机是否真的生效，都会如实记进执行台账（本机 <code>/bin/sh</code>
          不支持某项时记「未生效」，不假装限住了）。
          <br />
          外部 MCP server 挂掉或变慢时，Agent 会一轮轮重试、把时间全烧在等待上。守卫给每个 server 加<b>并发上限</b>与
          <b>连续失败熔断</b>
          ：开闸期间直接快速失败并说明原因（不发网络请求），冷却后放行一次真实调用，成功即恢复；也可以在 MCP
          页手动重置。
        </p>
        <div className="grid gap-4 md:grid-cols-3">
          <Field label="CPU 上限（秒，0 = 不限）" htmlFor="exec-cpu">
            <Input
              id="exec-cpu"
              inputMode="numeric"
              value={execCPU}
              onChange={(e) => setExecCPU(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="内存上限（MB，0 = 不限）" htmlFor="exec-mem">
            <Input
              id="exec-mem"
              inputMode="numeric"
              value={execMem}
              onChange={(e) => setExecMem(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="进程数上限（0 = 不限）" htmlFor="exec-procs">
            <Input
              id="exec-procs"
              inputMode="numeric"
              value={execProcs}
              onChange={(e) => setExecProcs(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="同时执行数上限（0 = 不限）" htmlFor="exec-max-active">
            <Input
              id="exec-max-active"
              inputMode="numeric"
              value={execMaxActive}
              onChange={(e) => setExecMaxActive(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="单条执行最大存活（分钟，0 = 不限）" htmlFor="exec-max-age">
            <Input
              id="exec-max-age"
              inputMode="numeric"
              value={execMaxAge}
              onChange={(e) => setExecMaxAge(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="MCP 每 server 并发上限（0 = 不限）" htmlFor="mcp-conc">
            <Input
              id="mcp-conc"
              inputMode="numeric"
              value={mcpConcurrent}
              onChange={(e) => setMcpConcurrent(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="连续失败多少次熔断" htmlFor="mcp-fails">
            <Input
              id="mcp-fails"
              inputMode="numeric"
              value={mcpBreakerFails}
              onChange={(e) => setMcpBreakerFails(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
          <Field label="熔断冷却（秒）" htmlFor="mcp-cool">
            <Input
              id="mcp-cool"
              inputMode="numeric"
              value={mcpBreakerCooldown}
              onChange={(e) => setMcpBreakerCooldown(e.target.value.replace(/[^0-9]/g, ""))}
              disabled={!loaded || savingLimits}
            />
          </Field>
        </div>
        <p className="text-muted-foreground text-xs">
          限额只在<b>长任务执行</b>上生效；普通 Bash 调用不受影响（它本身有 run 级超时）。
        </p>
      </SubBlock>
    </Section>
  );
}
