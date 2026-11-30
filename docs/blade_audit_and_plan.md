# BLADE 整体功能隐患、Bug 审计与修复优化方案

> [!IMPORTANT]
> 本计划严格处于 `/plan` 阶段：所有结论均基于对当前工作区源码的逐行核对，未对任何源码或运行中进程做修改。请审阅并确认下方「需确认的架构/兼容性决策」及实施优先级后，再分阶段落地修改。

---

## 1. 架构风险总览

```mermaid
flowchart TD
    UI["Web UI / API Gateway<br/>(page.tsx / logs / SSE ?token= / Auth)"] --> Auth["Auth & RBAC Middleware<br/>(operatorWriteAllowed 漏 /api/cves)"]
    UI --> Archive["归档 / 恢复<br/>(snapshotTaskArchive 缺子表, CASCADE 丢数据)"]
    UI --> Control["Task & Intent Control<br/>(ControlWork 在 execGate 期间 409; Delete 晚停先删)"]

    Launch["Task 创建 & 准入<br/>(launchTask -> startTaskEngine 异步 createGoals)"] -->|未就绪即被 setActive 调 Run| Premature["Engine.Run -> Goalless 误判 done"]
    Engine["Engine & Timeout 调度<br/>(settleTask 3s 后并发 Plan; finishGoalDrain 留活 ctx)"] --> Agents["Agent 执行层<br/>(tools_auth Cookie Jar 跨任务逃逸; doHTTP 漏连接)"]
    Engine --> Exec["ExecutionService & ProxyPool<br/>(Shutdown 定时器卡死; switchTo 锁外 apply)"]
    Agents --> Guard["Guard & Isolation<br/>(run_execution 绕过 preToolUse 旁路检测与 G5)"]
    Agents --> DB["PostgreSQL Store<br/>(libpq DSN 拼串破坏; Row.Err 漏事务; N+1 查询)"]
```

---

## 2. 需用户确认的关键决策（Open Questions）

在动手修复前，以下 4 个涉及兼容性与安全边界的问题请确认方案倾向：

1. **修复实施节奏（分阶段 vs 全量一次推进）**
   - 推荐：先集中完成 **Phase 1（P0：数据防丢、停机卡死、早停竞态、跨任务会话隔离）+ Phase 2（P1：权限边界、并发竞态、Guard 盲区、DB 连接安全）**，回归通过后再做 **Phase 3（P2：性能优化与前端体验修复）**。
2. **任务归档历史包兼容策略（P0 #1）**
   - 补全 `snapshotTaskArchive` 遗漏表（如 `finding_comments`、`finding_retests`、`finding_case_members`、`finding_case_blocks`、`credential_checks` 等）会升级归档数据结构（建议标记 `version: 2`）。
   - 对**已归档的旧版本包**恢复时，缺失新增表默认视为空集合跳过还是提示缺项？建议：**向后兼容空集合**，并在恢复前将任务关联资产的失效外键（如 `last_sync_batch_id`）置空而非报错中止。
3. **`operator` 作用域 API Token 权限收口范围（P1 #5）**
   - [server/auth.go](file:///home/kali/Code/BLADE/server/auth.go#L554-L573) 的 `operatorWriteAllowed` 已拦截 `/api/custom-tools`、`/api/tools`、`/api/skills` 等可执行扩展面，但遗漏了支持上传任意脚本的 `/api/cves`。
   - 请确认是否同时把 `/api/cves`（及确认 `/api/playbooks` 是否同样需要）纳入 `adminOnly` 写限制。
4. **SSE URL Query `?token=` 权衡（P2 #15）**
   - [web/src/lib/api.ts](file:///home/kali/Code/BLADE/web/src/lib/api.ts#L310-L319) 注释已说明：开发环境跨端口连接 `:9898` 时 `EventSource` 无法带自定义 Header 且同站 Cookie 跨源不生效，因此带 `?token=`。
   - 若部署在反向代理后且访问日志未脱敏，长期 JWT 会进入 access log。请确认：维持现状仅加反代警告，还是改为「`/api/auth/sse-ticket` 换取 30 秒一次性短票据」用于 `EventSource`？

---

## 3. P0 — 严重缺陷：数据丢失、停机卡死、任务早终、跨任务越界

### P0-1. 任务归档级联删库导致人工批注/复测/归并关系永久丢失，且资产恢复未校验批次外键

- **位置**：
  - [db/task_archives.go](file:///home/kali/Code/BLADE/db/task_archives.go#L597-L624)（`snapshotTaskArchive`）
  - [db/task_archives_restore.go](file:///home/kali/Code/BLADE/db/task_archives_restore.go#L84-L97)（`CompleteTaskArchive`），[db/task_archives_restore.go](file:///home/kali/Code/BLADE/db/task_archives_restore.go#L493-L503)（`restoreArchiveAssets`）
  - [db/schema.sql](file:///home/kali/Code/BLADE/db/schema.sql#L1639-L1651)、[db/schema.sql](file:///home/kali/Code/BLADE/db/schema.sql#L2170-L2268)
- **根因**：
  1. `snapshotTaskArchive` 仅导出了 22 张表，未包含外键 `ON DELETE CASCADE` 挂在 `findings` 上的 `finding_comments`、`finding_retests`、`finding_case_members`、`finding_case_blocks`，以及挂在 `exploration_nodes` 上的 `credential_checks`。
  2. `CompleteTaskArchive` 在归档落盘后直接执行 `DELETE FROM findings WHERE task_id=$1` 与 `DELETE FROM exploration_nodes WHERE exploration_id=$1`，触发 PostgreSQL 级联删除上述未快照表，即使后续恢复任务也永远无法找回。
  3. `restoreArchiveAssets` 仅校准了失效的 `company_id`，未检查并清理指向已删除同步批次的 `last_sync_batch_id`，当同步记录清理后再恢复归档会触发外键错误。
- **修复方案**：
  1. 扩充 `TaskArchiveSnapshot`（带版本字段 `version: 2`）：在 `snapshotTaskArchive` 中导出该任务关联的 `finding_comments`、`finding_retests`、`finding_case_members`、`finding_case_blocks`、`credential_checks`、`main_sessions` 与 `completion_waivers`。
  2. 在 `CompleteTaskArchive` 执行前增加完整性断言（确保快照包含全部待删记录）。
  3. 恢复路径按新旧版本兼容回填上述子表；对跨任务案例 (`finding_case_members` / `finding_case_blocks`) 仅还原仍存在于库中的对端 `finding_id`。
  4. 在 `restoreArchiveAssets` 中查验 `asset_sync_batches`，若 `last_sync_batch_id` 不存在则置为 `NULL`。

### P0-2. `ExecutionService.Shutdown` 定时器复用缺陷导致存在 >=2 个未退出子进程时永久阻塞停机

- **位置**：[server/execution.go](file:///home/kali/Code/BLADE/server/execution.go#L558-L574)
- **根因**：
  `grace := time.NewTimer(execCancelGrace)` 在 `for _, run := range runs` 循环外创建，循环内部 `select { case <-run.done: case <-grace.C: }` 未 `break` 或关闭统一信号。一旦有 2 个及以上子进程超过 `execCancelGrace` 未收尾，第 1 次收到 `grace.C` 后，第 2 次迭代在 `select` 中永久阻塞等待一个已触发且不会再发值的 `grace.C`。
- **修复方案**：
  参考同函数第 549–556 行或改用 deadline 广播通道：
  ```go
  graceDone := make(chan struct{})
  graceTimer := time.AfterFunc(execCancelGrace, func() { close(graceDone) })
  defer graceTimer.Stop()
  for _, run := range runs {
      select {
      case <-run.done:
      case <-graceDone:
          goto waitDone
      }
  }
  waitDone:
  ```

### P0-3. 异步目标拆解期间 `setActive` 抢跑触发 `Engine.Run`，导致新任务被误判 Goalless 提前完结

- **位置**：
  - [server/goals.go](file:///home/kali/Code/BLADE/server/goals.go#L29-L42)、[server/goals.go](file:///home/kali/Code/BLADE/server/goals.go#L66-L90)（`launchTask` / `startTaskEngine`）
  - [server/tasks_api.go](file:///home/kali/Code/BLADE/server/tasks_api.go#L463-L464)（`setActive`）
  - [server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1035-L1037)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1155-L1194)（`plannerLoop`）
- **根因**：
  任务创建后 `launchTask` -> `admitTask` -> `startAdmittedTask` 在异步 goroutine 中执行 `startTaskEngine`（阻塞调用 LLM `createGoals` 生成首轮 goal 节点，之后才调用 `s.engine.Run`）。但任务在数据库中的 `Queued` 为 `false`，前端打开任务详情调用 `/api/tasks/active` (`setActive`) 时，只要 `!Queued` 就立即触发 `s.engine.Run(s.ctx, t)`。此时 goal 尚在拆解未落库、`snap.Open == 0 && snap.Running == 0`，`plannerLoop` 的 goalless 分支命中 `!open` 且无活跃意图，直接 CAS 将刚创建的任务置为 `done`。
- **修复方案**：
  1. 在 `Engine` 上维护每任务的 `decomposing` 状态（或使用 `sync.Map`/atomic 标志）：`startAdmittedTask("bootstrap")` 派发前标记 `decomposing = true`，`startTaskEngine` 完成 `createGoals` 并落库后（含异常兜底）清除标记。
  2. `Engine.Run` 及 `setActive` 检查 `IsDecomposing(t.ID)`；`plannerLoop` 的 goalless 分支若检测到任务仍在 `decomposing`（或 `first_run` 拆解未结束），严禁走入 `SetTaskStatusGuarded(t.ID, "done")` 直接返回等待 `startTaskEngine` 唤醒。

### P0-4. `auth_request` / `session_login` Cookie Jar 路径计算跨任务逃逸

- **位置**：
  - [agent/tools_auth.go](file:///home/kali/Code/BLADE/agent/tools_auth.go#L281-L285)（`sessionJarPath`）
  - [agent/tools_insert.go](file:///home/kali/Code/BLADE/agent/tools_insert.go#L898-L899)、[agent/mainagent.go](file:///home/kali/Code/BLADE/agent/mainagent.go#L201)、[agent/planner.go](file:///home/kali/Code/BLADE/agent/planner.go#L811)、[agent/tools.go](file:///home/kali/Code/BLADE/agent/tools.go#L5238)
- **根因**：
  `sessionJarPath` 无条件做 `root := filepath.Dir(t.runDir); filepath.Join(root, "shared", "sessions")`，假定 `t.runDir` 恒为 `tasks/<id>/i<intent>`。但 `MainAgent` 和 `Planner` 也绑定了 `http_request` / `session_login` / `auth_request`，且传入的 `runDir` 是任务根目录 `tasks/<id>`。导致 `filepath.Dir(t.runDir)` 退到全局 `tasks/` 目录，Cookie jar 写入 `tasks/shared/sessions/<name>.jar`：
  1. 跨任务共享并泄露不同授权目标的登录态 Cookie；
  2. 同任务下的 Worker（读写 `tasks/<id>/shared/sessions`）完全看不到 Planner/MainAgent 登录后的 Cookie；
  3. 删除任务时无法清理逃逸到上层目录的 jar 文件。
- **修复方案**：
  不再通过 `filepath.Dir(t.runDir)` 猜测任务根目录，在构造 HTTP/Auth 工具集（Worker / Planner / MainAgent / Chat）时显式传入 `taskRoot`（或 `sessionDir`）；`sessionJarPath` 统一拼接 `<taskRoot>/shared/sessions/<sanitizedName>.jar`（并对 `session` 参数做路径穿越清洗）。

---

## 4. P1 — 高危安全边界、并发竞态、控制面失效与资源泄露

### P1-5. `operator` API Token 可绕过工具限制向 `/api/cves` 上传可执行利用脚本

- **位置**：[server/auth.go](file:///home/kali/Code/BLADE/server/auth.go#L554-L573)（`operatorWriteAllowed`），[server/cves_api.go](file:///home/kali/Code/BLADE/server/cves_api.go#L23-L36)、[server/cves_api.go](file:///home/kali/Code/BLADE/server/cves_api.go#L300-L370)
- **根因**：
  `operatorWriteAllowed` 刻意禁止 `operator` 令牌写 `/api/custom-tools`、`/api/tools`、`/api/skills`、`/api/mcp` 等会引入/篡改可执行代码的管理面，但遗漏了 `/api/cves`（允许 `POST /api/cves/{id}/script` 上传 `python3`/`bash`/`node`/`pwsh` 脚本及 `/api/cves/import` 批量导入脚本，后续由 agent 通过 `cve_exploit` 在宿主机执行）。
- **修复方案**：
  将 `"/api/cves"` 加入 `operatorWriteAllowed` 的 `adminOnly` 列表（并在确认后视需求加入 `"/api/playbooks"`）。同步补充 `routes` / `auth` 权限单测，校验所有代码/脚本/规则上传接口。

### P1-6. 删除任务时先删内存索引再停引擎，绕过 `WaitCompaction` / `CloseHotSession`；缓存失效同漏清理

- **位置**：
  - [server/server_mgmt.go](file:///home/kali/Code/BLADE/server/server_mgmt.go#L161-L190)、[server/server_mgmt.go](file:///home/kali/Code/BLADE/server/server_mgmt.go#L272-L288)（`pgDeleteTask`）
  - [server/server.go](file:///home/kali/Code/BLADE/server/server.go#L246-L259)（`s.engine.onStop`）
  - [server/task_llm.go](file:///home/kali/Code/BLADE/server/task_llm.go#L616-L623)（`invalidateTaskAgents`）
  - [agent/compaction.go](file:///home/kali/Code/BLADE/agent/compaction.go#L89-L93)、[agent/compaction.go](file:///home/kali/Code/BLADE/agent/compaction.go#L331-L346)
- **根因**：
  1. `pgDeleteTask` 先从 `Manager` 移除任务使 `s.m.TaskByID(taskID)` 变为 `nil`，再调 `StopTask`；于是 `s.engine.onStop` 中的 `if t := s.m.TaskByID(taskID); t != nil` 跳过，既不等待 `pl.WaitCompaction`（其在 `context.WithoutCancel` 上运行并继续写探索图，与后续删文件/删表并发冲突），也不关闭 `pl.CloseHotSession()` 导致临时目录与会话驻留进程。
  2. `invalidateTaskAgents()` 直接重置 `s.agents.bundles` map，旧 bundle 中 `pl` 的热会话未调用 `CloseHotSession()` 即丢失引用。
  3. `Compactor.Wait(ctx)` 若 `ctx` 先到期，其内部匿名等待 `c.wg.Wait()` 的 goroutine 永不释放直到 compaction 结束。
- **修复方案**：
  1. 调整 `DeleteTask` / `pgDeleteTask` 顺序：先标删与 `StopTask`（确保 `onStop` 拿到 planner 或由 `Engine` 直接持有停机回调引用），等 `WaitCompaction` 与 `CloseHotSession()` 完成后再从 `Manager` 摘除任务并删除目录/行。
  2. `invalidateTaskAgents()` 遍历旧 bundles 逐一关闭或标记失效后 `CloseHotSession()`（需避开正在执行的轮次，通过引用计数或由 `Planner` mutex 保护）。

### P1-7. 意图因 `execGate` 挂起等待长任务时，用户暂停/删除返回 `409 Conflict`

- **位置**：
  - [server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L592-L642)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L647-L685)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1510)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1627)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1829-L1924)
  - [server/task_control.go](file:///home/kali/Code/BLADE/server/task_control.go#L254-L294)
- **根因**：
  `runWorkerStep` 在第 1510 行调用 `e.detachWork` 将 `e.work[intentID]` 删除，随后在第 1627 行进入 `e.execGate` 注册 `watchExecutions` 并将意图留在 `running` 状态（最长等待 `execWatchMax`）。在此期间前端看到意图仍是 `running`，点击「暂停」或「删除」进入 `ControlWork`，因 `e.work[intentID] == nil` 直接返回 `409 Conflict: 当前没有运行中的 work`，意图无法被单个控制。
- **修复方案**：
  在 `e.execWatch` 中为处于 `watchExecutions` 等待态的意图注册可取消句柄（含 `cancel` 与 `done` 通道）；`ControlWork` 在 `e.work[intentID]` 为 `nil` 时检查 `execWatch` 等待集：若命中则停止该 watcher、取消该意图名下在跑的托管执行（`Executions.CancelForIntent` 或对应封装）并按 `action` 落地 `paused` 或交还删改清理。

### P1-8. 任务超时收尾 `settleTask` 的 3 秒硬等窗口引发并发 `planner.Plan` 数据竞态

- **位置**：[server/engine_timeout.go](file:///home/kali/Code/BLADE/server/engine_timeout.go#L431-L513)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1225)、[agent/planner.go](file:///home/kali/Code/BLADE/agent/planner.go#L1207)
- **根因**：
  `settleTask` 取消 `execCtx` 后仅固定等待 3 秒便 `break` 直接调用 `runFinalPlannerRound` -> `planner.Plan(fctx, ...)`。若原本在 `plannerLoop` 中运行的 `planner.Plan(ectx, ...)`（如卡在 LLM 网络或长工具写回）尚未退出，两个 goroutine 会并发进入同一个 `*agent.Planner` 的 `Plan()`，对 `p.hot`、`p.lastRoundNote` 及会话写入发生数据竞态。
- **修复方案**：
  1. 在 `agent.Planner` 上增加 `planMu sync.Mutex`（独立于 `CloseHotSession`，并确保取消旧轮次后串行进入）。
  2. `settleTask` 等待 `plannerLoop` 本轮 LLM/规划退出（或加独立通道/信号等待 `inflight` 中规划计数归零）后再发起终局规划。

### P1-9. `finishGoalDrain` 正常完结未撤销 `execCtx`，`execContextFor` 缺终态守卫，且中断触发事件丢失

- **位置**：
  - [server/goal_drain.go](file:///home/kali/Code/BLADE/server/goal_drain.go#L74-L118)
  - [server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L513-L529)（`execContextFor`）
  - [server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1216)、[server/engine.go](file:///home/kali/Code/BLADE/server/engine.go#L1235-L1237)
- **根因**：
  1. `finishGoalDrain` 只有在 `timedOut == true` 时调 `cancelExec`；正常 drain 完结后不撤销 `execCtx`。而 `execContextFor` 仅判断 `e.IsPaused`，不判断 `e.isSettling` 或 `isTerminalStatus`，使晚到协程可能仍领到有效上下文。
  2. `plannerLoop` 在第 1216 行 `drainTriggers()`，随后第 1235 行仅在 `err != nil && ectx.Err() == nil` 时放回。若用户在 `Plan` 执行中途点击暂停/恢复（`ectx.Err() != nil`），本轮已取出的 `triggers`（完成哪些意图/发现）将被永久丢弃。
- **修复方案**：
  1. `execContextFor` 增加 `e.isSettling(taskID) || isTerminalStatus(e.m.TaskStatus(taskID))` 守卫；`finishGoalDrain` 成功完成后显式调用 `e.cancelExec`（用明确完结原因）。
  2. `plannerLoop` 当 `err != nil`（包括被 pause/cancel 取消、`errors.Is(err, context.Canceled)`）且规划未正常提交本轮结论时，调用 `t.restoreTriggers(triggers)` 保留上下文触发事件。

### P1-10. `ProxyPool.switchTo` 锁外应用竞态、`TaskEgressGroup` 只读调用副作用与 `liveHub` 懒初始化竞态

- **位置**：
  - [server/proxypool.go](file:///home/kali/Code/BLADE/server/proxypool.go#L348-L366)、[server/egress_recovery.go](file:///home/kali/Code/BLADE/server/egress_recovery.go#L147-L158)
  - [server/clash.go](file:///home/kali/Code/BLADE/server/clash.go#L359-L435)、[server/manager.go](file:///home/kali/Code/BLADE/server/manager.go#L1393-L1418)
  - [server/live_events.go](file:///home/kali/Code/BLADE/server/live_events.go#L196-L199)、[server/live_events.go](file:///home/kali/Code/BLADE/server/live_events.go#L232-L235)
- **根因**：
  1. `ProxyPool.switchTo` 释放 `p.mu` 后再调 `p.apply(target)`；而 `RecheckProxyPool` 起了一个不归属 `p.wg` 管理的 `goSafe`，可与后台 `probeLoop` 并发调用 `switchTo`，造成 `p.active = B` 但实际生效的代理却被后执行的 `p.apply(A)` 覆盖。
  2. `ProxySnapshotForTask` / `ProxyAddrForTask` 间接调用 `TaskEgressGroup`，该函数对任何查询（哪怕未准入、排队中或工具快照探查）都会分配并持久化一条独占 Clash 出口组名额，导致出口名额泄漏且在 Clash 模式下跳过 `WaitProxyReady`。
  3. `/live` 与 `/pending/stream` SSE handler 内直接惰性赋值 `s.taskLive = newLiveHub(...)` 与 `s.approvalLive = newLiveHub(...)`，并发连接时触发 Go data race。
- **修复方案**：
  1. 为 `ProxyPool.apply` 增加专用互斥锁或改为单协程顺序应用通道；用非阻塞触发信号唤醒 `probeLoop` 替代孤立 `goSafe`（彻底受 `Close()` -> `p.wg.Wait()` 管控）。
  2. 拆分 `PeekTaskEgressGroup`（只读查询已绑定组）与 `AssignTaskEgressGroup`（仅在任务准入阶段分配与持久化）；在 `ProxySnapshotForTask` 中保留首探等待（或在 Clash 专用代理就绪门控）。
  3. 在 `NewServer` 中提前初始化 `s.taskLive` 和 `s.approvalLive`。

### P1-11. `guard` 遗漏 `run_execution` 代理旁路与失败归因审计 + 隔离日志字段错位

- **位置**：[guard/guard.go](file:///home/kali/Code/BLADE/guard/guard.go#L68-L81)、[guard/guard.go](file:///home/kali/Code/BLADE/guard/guard.go#L223)、[server/agent_isolation.go](file:///home/kali/Code/BLADE/server/agent_isolation.go#L210-L211)
- **根因**：
  1. `guard.preToolUse` 提取命令只识别 `"Bash"`、`"shell_open"`、`"shell_send"`，忽略 `"run_execution"`，导致长扫描/后台执行命令跳过 `detectProxyBypass(cmd)` 检测与 `g.audit` 命令审计记录。
  2. `guard.postToolUse` G5 失败归因硬编码 `if ev.ToolName != "Bash" { return }`，丢弃了 `run_execution`、`http_request`、`session_login` 的网络/权限失败遥测。
  3. `agentPathGuard` 打印的根目录字段取自 `agentIso.roots` 而非 `fileGuard.roots`，当 `BLADE_AGENT_USER` 未设置时日志输出空切片。
- **修复方案**：
  抽取共享辅助 `extractCommandFromToolInput(toolName, input)` 同时覆盖 `run_execution`；G5 失败归因纳入 `run_execution`、`http_request`、`session_login`；修正 `agentPathGuard` 日志引用 `fileGuard.roots`。

### P1-12. 数据库安全与可靠性隐患（Identifier 拼接、`withStatementTimeout` 破坏非 URI DSN、数组转义、`Row.Err` 泄漏事务）

- **位置**：
  - [db/db.go](file:///home/kali/Code/BLADE/db/db.go#L268)、[db/db.go](file:///home/kali/Code/BLADE/db/db.go#L955-L979)
  - [db/assets.go](file:///home/kali/Code/BLADE/db/assets.go#L243-L245)
  - [db/read_snapshot.go](file:///home/kali/Code/BLADE/db/read_snapshot.go#L88-L94)、[db/write_authority.go](file:///home/kali/Code/BLADE/db/write_authority.go#L70-L92)
- **根因**：
  1. `db.go:268` 直接拼串 `CREATE DATABASE "` + dbName + `"`，未转义内部双引号。
  2. `withStatementTimeout` 在不含 `postgres://` 的 libpq 键值对 DSN（如 `host=localhost dbname=blade`）后直接追加 `?options=...`，破坏 DSN 语法。
  3. `marshalStringArray` 仅转义 `"` 为 `\"` 却未预先转义 `\` 为 `\\`，导致含反斜杠的字符串在 PostgreSQL `TEXT[]` 解析失败或截断。
  4. 当 `d.authority != nil` 时，`QueryRow` 返回携带已开启 `tx` 的 `*Row`；若调用方只查 `.Err()` 未调用 `.Scan()`，`r.tx` 永远不会被 `Rollback`/`Commit`，造成长事务和行锁泄漏。
- **修复方案**：
  1. 使用 `pgx.Identifier{dbName}.Sanitize()` 建库。
  2. `withStatementTimeout` 区分 URI（含 `://`）与 libpq keyword DSN（空格追加 `options='-c statement_timeout=...'`）。
  3. 修正 `marshalStringArray` 先替换 `\` 再替换 `"`（或优先用 `$1::text[]` 传 Go `[]string` 绑定参数）。
  4. 为 `Row.Err()` 增加安全收口或在 `authority != nil` 的单行查询中避免只 `Err()` 不消费，或在 `Row` 中限制并追踪未结束 `tx` 及时回滚。

---

## 5. P2 — 性能瓶颈、连接与上下文 Hygiene、前端体验修复

### P2-13. Agent HTTP 每次请求新建未关闭的 `Transport` + Worker 恢复消息重复注入上下文 + CSV 公式注入

- **位置**：
  - [agent/tools_http.go](file:///home/kali/Code/BLADE/agent/tools_http.go#L300-L343)、[agent/tools_http.go](file:///home/kali/Code/BLADE/agent/tools_http.go#L418)
  - [agent/worker.go](file:///home/kali/Code/BLADE/agent/worker.go#L829)、[agent/worker.go](file:///home/kali/Code/BLADE/agent/worker.go#L870-L883)
  - [server/tasks_api.go](file:///home/kali/Code/BLADE/server/tasks_api.go#L390-L419)
- **根因 & 修复**：
  1. `doHTTP` 每次请求 `new(http.Transport)` 并开启长连接却不复用也不 `CloseIdleConnections()`，高频探测会累积空闲 goroutine 与 FD。**修复**：按 `(proxyURL, insecureTLS)` 键缓存在工具集级别受控的 `*http.Transport` 池（或限制池大小并在工具结束/逐出时 `CloseIdleConnections`）。
  2. `worker.go:870` 仅在 `hasIntentTurn && message == ""` 时跳过拼接 `overview + intentTurn`。当通过 `ExecuteWithMessage` 发送人工指令恢复意图时，`message != ""` 导致整段探索图概览与意图正文被**重复**注入已有历史会话，浪费 token。**修复**：只要 `hasIntentTurn` 为真即不再重复前置 `overview + intentTurn`，仅追加精简的当前状态增量与用户 `message`。
  3. `/api/tasks` CSV 导出将 `d.Name` / `d.Goal` / `d.Description` 原文写入单元格，未对前导 `=`, `+`, `-`, `@`, `\t`, `\r` 做公式前缀转义。**修复**：复用/抽取统一 `csvSafeCell` 辅助转义所有导出 CSV（同步复查 `/api/intercept/history.csv`、`/api/assets/export`、`/api/loot/export`）。

### P2-14. 数据库查询放大、缺失局部索引与大批量通知无分批上限

- **位置**：
  - [db/finding_cases.go](file:///home/kali/Code/BLADE/db/finding_cases.go#L618-L704)（`ListFindingCaseRows`）
  - [db/finding_assets.go](file:///home/kali/Code/BLADE/db/finding_assets.go#L620-L655)（`applyAssetScope`）
  - [db/commands.go](file:///home/kali/Code/BLADE/db/commands.go#L59-L61)、[db/commands.go](file:///home/kali/Code/BLADE/db/commands.go#L105-L107) vs [db/schema.sql](file:///home/kali/Code/BLADE/db/schema.sql#L559-L560)
  - [db/notification.go](file:///home/kali/Code/BLADE/db/notification.go#L335-L347)
  - [db/blackboard.sql](file:///home/kali/Code/BLADE/db/blackboard.sql#L8-L32)
- **根因 & 修复**：
  1. `ListFindingCaseRows` 未应用 `applyAssetScope(filter)`（按资产节点筛选案例会漏生效），对每行做 N+1 次 `getFindingCaseMeta`/`GetFinding`，且未归并的漏洞整行带出庞大的 `Report` 字段。**修复**：接入 `applyAssetScope`，改用批量 SQL `JOIN` / `ANY($1::bigint[])` 一次取回元数据，列表接口裁剪 `Report` 仅按需在详情查询加载。
  2. `applyAssetScope` 每次查询都调用 `buildFindingAssetTree(f, 0)` 在内存中构建全量资产树。**修复**：对精确资产/域名/公司作用域下推至 SQL 递归 CTE 或局部过滤。
  3. `db/commands.go` `LEFT JOIN activity r ON r.tool_use_id = u.tool_use_id AND r.kind = 'tool_result'` 在全局模式 (`expID == nil`) 下无法命中前导列为 `exploration_id` 的 `idx_act_tool_call`。**修复**：在关联条件中补上 `AND r.exploration_id = u.exploration_id`（有明确归属时）并增加全局局部索引 `CREATE INDEX IF NOT EXISTS idx_act_tool_result_id ON activity(tool_use_id) WHERE kind = 'tool_result'`。
  4. `db/notification.go:335-347` 单条 `INSERT ... VALUES` 拼接所有待投递组合，超过 32,767 条会触及 PostgreSQL 65,535 参数上限失败。**修复**：按批（如每批 1,000 条）分片插入或改用 `unnest($1::bigint[], $2::bigint[])`。
  5. `blackboard_versions` / `blackboard_operations` / `blackboard_events` 缺乏清理机制且未级联删除。**修复**：在删除探索图（或保留期清理任务）中同步清除对应的 `blackboard_events` / `blackboard_operations` / `blackboard_versions`。

### P2-15. 前端详情页按钮禁用错误、轮询风暴、内存裁剪失效与历史日志未鉴权请求

- **位置**：
  - [web/src/app/(main)/function/tasks/detail/page.tsx](file:///home/kali/Code/BLADE/web/src/app/(main)/function/tasks/detail/page.tsx#L321)、[page.tsx](file:///home/kali/Code/BLADE/web/src/app/(main)/function/tasks/detail/page.tsx#L372-L382)、[page.tsx](file:///home/kali/Code/BLADE/web/src/app/(main)/function/tasks/detail/page.tsx#L439)
  - [web/src/app/(main)/function/tasks/detail/_tabs/_components/use-sessions-state.tsx](file:///home/kali/Code/BLADE/web/src/app/(main)/function/tasks/detail/_tabs/_components/use-sessions-state.tsx#L284-L326)、[use-sessions-state.tsx](file:///home/kali/Code/BLADE/web/src/app/(main)/function/tasks/detail/_tabs/_components/use-sessions-state.tsx#L1015-L1020)
  - [web/src/app/(main)/system/logs/page.tsx](file:///home/kali/Code/BLADE/web/src/app/(main)/system/logs/page.tsx#L133)
  - [web/src/components/ui/chart.tsx](file:///home/kali/Code/BLADE/web/src/components/ui/chart.tsx#L84-L115)
- **根因 & 修复**：
  1. 任务详情页头部操作按钮设置 `disabled={terminal}`，使得已结束 (`done`/`timeout`/`failed`) 的任务无法通过头部按钮触发 `togglePause` 的「继续运行」恢复流程（与 373–377 行「已结束任务支持继续」逻辑矛盾）。**修复**：仅当 `!terminal` 或当前已在过渡中时控制禁用，允许 `terminal` 状态点击恢复（除非被策略明确禁止且无法恢复）。
  2. `use-sessions-state.tsx` 中 `"system"` 虚拟会话每次刷新顺序循环最多 20 次分页请求拉取全量 `api.activity`；而内存封顶清理的 `useEffect`（`capSessionStore`）依赖数组为空 `[]`，仅在挂载时跑一次，长跑会话内存只增不减。**修复**：在后端增加 `session=system`（或支持按 worker 集合过滤）接口一次取最近一页；将 `capSessionStore` 触发放进状态更新/依赖会话大小变化并带节流。
  3. `/system/logs/page.tsx:133` 的 `loadOlderHistory` 直接调原生 `fetch(...)`，缺失 Bearer Token 与 401 自动跳登录处理。**修复**：改用 `lib/api.ts` 的统一请求封装。
  4. `ChartStyle` 的 `dangerouslySetInnerHTML` 应对 `id` 与颜色字符串做严格 CSS 安全白名单校验（`/^[a-zA-Z0-9_-]+$/` 与安全颜色正则）。

---

## 6. 实施路线与验证计划（Verification Plan）

### 分期落地顺序
1. **Phase 1（P0 — 止血与隔离）**：`P0-1` 归档表补全与资产外键保护 -> `P0-2` `Shutdown` 定时器修理 -> `P0-3` `decomposing` 门控防止 `setActive` 早停 -> `P0-4` 显式传入 `taskRoot` 修复 Cookie jar 路径逃逸。
2. **Phase 2（P1 — 竞态、越权、Guard 与 DB 基础安全）**：`P1-5` 收紧 `/api/cves` 权限 -> `P1-6/7/8/9/10` 统一任务生命周期停删顺序、`execWatch` 控制句柄、`Planner` 并发互斥、`ProxyPool` 串行 apply、`liveHub` 预初始化 -> `P1-11` `guard` 补全 `run_execution` -> `P1-12` DSN 与 SQL/事务修复。
3. **Phase 3（P2 — 性能与前端打磨）**：`P2-13` HTTP Transport 池化、Worker 恢复去重、CSV 转义 -> `P2-14` `ListFindingCaseRows`/命令查询索引与批量通知 -> `P2-15` 前端恢复按钮/日志鉴权/会话缓存与裁剪修复。

### 自动化测试与回归验证
- **Go 全量单测与竞态检测**：
  - `go test -race ./agent/... ./guard/... ./intercept/... ./db/... ./server/...`
  - 若集成测试涉及共享 PostgreSQL 状态，串联验证：`go test -p 1 ./...`
- **针对性新增回归测试**（随代码修改一同添加）：
  1. `db`: 归档并删除含 `finding_comments`、`finding_retests`、`credential_checks` 的任务再恢复，断言全部子表与资产无损还原；测试 keyword DSN 下 `withStatementTimeout` 可正常连接。
  2. `server`: `Shutdown` 存在 >=2 个忽略 SIGTERM 的测试子进程时可在 `execCancelGrace` 后按期返回；新建任务 `createGoals` 阻塞期间并发调用 `setActive` 不得误判为 `done`；意图进入 `execGate` 后调用 `ControlWork(..., "pause"|"cancel")` 可正常暂停/取消；`operator` 令牌 `POST /api/cves/{id}/script` 返回 `403`；并发触发 `ProxyPool.RecheckProxyPool` 与 `Close()` 无竞态。
  3. `agent` / `guard`: `Planner` 与 `MainAgent` 调 `auth_request` 时 Cookie jar 落在 `<workDir>/tasks/<id>/shared/sessions`；Worker 带用户消息续跑不重复前置图概览；`guard` 对 `run_execution` 的直连代理旁路命令能拦截并记录失败遥测。
- **前端构建与类型检查**：
  - `cd web && npm run lint && npm run build`（或 `npx tsc --noEmit`）确认 TypeScript/Next.js 构建零报错。
