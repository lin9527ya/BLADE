# 0.9.43 目标保真修复：waiting / race / goal gap

- 日期：2026-12-09
- 基线：`aedb3999`（v0.9.43+）
- 性质：针对“仍然偏离目标”的机制层分析 + 第一批修复；不改黑板存储模型

## 为什么 0.9.43 后仍会偏离

1. **waiting 被当成 done**：`GoalProgressFor` 的 Done 过滤没有排除 `waiting`，planner 用这个数字判断目标推进；`CountOpenGoalsWithoutLiveIntent` 又不把 waiting 当作分支，同一目标同时显示“已完成”和“无人推进”。
2. **focus 在串行换手瞬间被丢弃**：`tryUnparkDeferredForFocusAt` 在 `running==0 && claimable==0` 时立即把 deepen 切回 explore，不经过 90 秒宽限；worker 间隙 1 秒即可解除聚焦。
3. **目标信号没有进入有效层级**：普通 goal 关联只有 +40，且在 tier 之外；15 分钟 FairWait 先于 score，30 分钟 breadthPromotion 可把老 unlinked 支线提层。目标缺口没有调度表达。
4. **广度下限没有目标维度**：`applyBreadthSlotReservation`、`breadth_deficit`、idle/standby 横幅只要求“不同 route”，单目标串行链空槽时会被推去铺旁路。
5. **0.9.43 race/waiting 边界漏洞**：race 组不校验同 goal，取消所有活态成员（含 waiting/paused）；孤儿 race 只看 observed 不看 positive；`ResolveOrphanRaces` 无生产调用点；inferred 事实仍可满足 requires。
6. **证明/验收仍偏松**（第二批）：`external` 自由放行、能力型目标弱证据、覆盖目标无实际覆盖度验收、`goal_met` 旁路。

## 本批修复

### waiting 语义
- `GoalProgress` 增加 `Waiting`；Done 排除 waiting；goals 概览输出 `waiting_intents`。
- 新增 `CountOpenGoalsWaitingOnly` 与 drift `open_goals_waiting_only`；waiting-only 不再等于荒废。
- `FocusWorkCounts` 统计 waiting；`maybeExpireFocus` 不再把 waiting 判为空转。
- `tryUnparkDeferredForFocusAt` 对 `running==0` 也使用 90 秒 `deepenIdleUnparkGrace`；waiting-only 焦点保持 deepen，只解冻空闲槽位。
- waiting 可 `keep` 调优先级、`retire` 封存、`drop_intent` 删除；`resume` 明确拒绝（不绕过 requires）。
- `blackboard_requirement_matches` 拒绝 inferred 事实满足 requires；inferred 不再能唤醒 dormant 分支。

### race 边界
- 孤儿解析 winner 查询补 `polarity='positive'`。
- 取消 loser 按 winner 的 `goal_id` 限定，跨目标成员不会被误杀。
- `add_intent` 拒绝跨 goal 共用 race_group（已有组成员也会校验）。
- `ResolveRaceForFinding` 只允许 confirmed-display 状态，pending 不再可赢。
- `deadlineCoordinator` 每 30 秒调用 `ResolveOrphanRaces`，结果走既有 `race_won` 触发。

### goal 缺口调度
- `IntentDispatchSignals` 增加 `GoalDemand`、`GoalStale`、`GoalGapCount`。
- 目标缺口候选：GoalGap +100 并进入 tier；排序在 FairWait 之前优先缺口；普通 goal +40 仍只做同层 tie-break。
- `applyBreadthSlotReservation` 在存在目标缺口时只允许提升同样关联缺口 goal 的候选；无合格候选则不为广度偷槽位。
- `frontier_budget` 增加 `goal_gap_count`、`goal_gap_ids`、`goal_waiting_only_count`；缺口存在时抑制 breadth 提示。
- 纯探索配额改为统计 live（open/running/paused/waiting），running 中的旁路不再释放配额。
- Planner 增加代码持有的目标缺口优先规则。

### resumed aging 与漂移诊断
- resume/unpark 写 `payload.resumed_at`；aging/FairWait 使用 `max(created_at, resumed_at)`，刚解冻的老支线不再立即获得 FairWait 提层。
- `GoalDriftFor` 输出每个目标是否无 live、waiting 数、最近证据年龄、直接无产出分支数；drift 增加 `goal_gaps` 与 `intents_without_goal_ids`。

## 验证

- 新增/扩展测试：`db/goal_progress_waiting_test.go`、`db/focus_work_test.go`、`db/focus_waiting_manage_test.go`、`db/intent_waiting_test.go`、`db/race_test.go`、`db/scheduling_goal_gap_test.go`、`db/resumed_aging_test.go`、`server/engine_dispatch_test.go`、`agent/goal_link_test.go`、`agent/portfolio_tools_test.go`。
- `go test ./db ./agent ./server` 全量通过；`go vet ./...`、`gofmt -l` 通过；前端 `tsc`、`npm test`、静态构建通过。

## 第二批：证明与验收硬化

- **目标必须先有分支**：`prove_goal` 工具拒绝没有 `goal_id` 关联意图的目标，避免 DB 层 legacy「无意图自动 external」被 Planner 当成任意证据通道。
- **external 收窄**：本任务证据不能声明 `external=true`；只有直接关联任务的证据可以使用。跨分支可达性校验不再是 Planner 可自由关闭的开关。
- **能力型目标证据谓词**：目标文本命中 RCE/命令执行/控制权/管理员权限/域控/root/提权/立足点/敏感数据/越权等（排除“是否存在/排查”类）时，只接受 high/critical confirmed finding 或 active 据点/凭据；普通事实、medium/low 漏洞拒绝。
- **通用证据谓词**：拒绝 negative 事实、`valid_until` 已过期、被 `contradicts` 标记的事实的证据；保留 supersedes 拒绝。
- **覆盖目标可验收**：自动补的覆盖目标写入 `kind=coverage_acceptance` 与 `target_pct`；`prove_goal` 用实际 `TaskCoverageWithSources` 校验，未达标/分母为 0 拒绝。覆盖功能关闭时不再自动补目标。
- **goal_met 同门槛**：legacy 无目标路径同样拒绝非 confirmed 事实、negative/过期事实、候选/已关闭 finding、被矛盾证据；能力型任务目标只接受 high/critical finding。
- 新增测试：`db/goal_proof_predicates_test.go`、`agent/goalmet_test.go` 的 no-intent/external/capability/coverage 用例、`server/goals_test.go` 覆盖目标百分比。

验证：`go test ./db ./agent ./server` 全量通过；`go vet ./...`、`gofmt -l` 通过。

## 第三批：主动纠偏（0.9.50）

前两批把能力目标的进展定义和目标缺口读模型收紧后，Planner 仍可能在“有产出”时继续走错：能力目标只有 info/surface 事实或 medium 访问控制发现，`standby_deficit` 又诱导补信息审计。被动读模型不会叫醒 Planner，因此增加主动纠偏层。

### 触发

- **事件**：worker 结算意图、报告 finding、人工确认 finding 时，`Task.driftDirty` 置位；下一轮规划结束后立即评估一次，不等待定时器。
- **定时**：每任务 `deadlineCoordinator` 每 30 秒兜底评估一次；事件评估有 10 秒最小间隔，避免每轮查库。
- 两者都走 `Engine.maybeWakeDriftCorrection`，按任务隔离状态，不新增全局心跳。

### 判定

只检查 `RequiresCapability && Gap` 的 open goal：

- `info_only`：目标分支有 confirmed info/surface 事实；
- `medium_only`：有 confirmed medium finding、没有 high/critical；
- `no_live_progress`：目标无 live 分支或有直接零产出分支；
- `evidence_stale`：目标创建 ≥ 10 分钟且最近证明证据 ≥ 15 分钟（无证明时用目标年龄）；
- 任务级 `off_goal_yield_share`：存在上述能力缺口目标，且未绑定目标分支产出占比 ≥ 50%（至少 4 条产出）。

跳过 blocked goal；跳过纯无 live 且无 info/medium 的目标（那是 `goal_gap` 的职责）；非能力目标（报告/覆盖）不参与。

### 状态机

- 首次观测只开始计时；同签名（reason 集合 + goal ids，不含会随每条事实变化的计数）持续 `driftWakeAfter` 后唤醒一次；
- 唤醒后 `driftRewakeAfter` 内不重复；连续多次纠偏仍在漂移时，detail 升级为“考虑 abandon_goal 或更换利用链”；
- 出现 access/credential/foothold 或 high finding 后 assessment 立即 inactive，状态清空；
- 任务暂停/终态/收尾不评估；终态清理 `driftSeen`，避免复活任务沿用旧时钟。

### 提示

`drift_correction` 触发以优先级 3 进入下一轮，渲染为强指令：禁止新增只产出 info/surface/medium 的审计、不得用它们填 standby/广度、先用 `reprioritize_intents` 处理偏离支线、每个能力缺口目标给出能产生 access/credential/foothold 的具体下一跳或说明缺什么证据。`renderGoalGapNote` 同时常驻显示“已有 N 条 info/surface，capability 合计 0 条”，即使本轮不是纠偏唤醒也能看到。

纠偏只改规划方向，不自动 park/retire/drop、不自动证明/放弃目标、不改变 proof、前置或能力判定语义。
