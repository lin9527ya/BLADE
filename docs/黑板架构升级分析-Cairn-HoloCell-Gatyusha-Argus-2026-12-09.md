# 黑板架构升级分析：Cairn/HoloCell × Gatyusha × Argus 与 BLADE 的最优合成 — 2026-12-09

> **实施状态（2026-12-09 更新）**：P0-1（赛马）、P0-2（等待唤醒）、P0-3a（事实分级）、P0-3b（修订提示）、P0-3c（复核证据新鲜度）与 P1（触发纪律/提示词）均已落地并通过 db/agent/server 全量回归与 race 检测；发布为 v0.9.43，变更详情见 CHANGELOG。落地时相对本文档的两处修正：①赛马取消改为提交后解析 + 按组 advisory 锁（不开新边 `race_beat`，胜负标记走 payload）；②修订传播改为读侧投影为主，不在写事务里 UPDATE 他人意图行（避免与写权威行锁形成 ABBA）。Phase 2（独立 provider 复核）仍待立项。

> 性质：只读分析文档。本文档基于当前仓库 v0.9.42（基线 `b91faae`）源码核对，未修改任何业务代码、配置或数据库。
> 结论以代码与行号为准；行号随代码演进可能漂移，实施前需重新定位。
> 第二版：已并入 Phase 1 落地细节专项核对（2026-12-09），修正了赛马事务边界、waiting 状态建模与若干行号。

## 一、分析范围与来源

用户指定读取三处外部材料，结合当前 BLADE 给出最优架构：

| 来源 | 位置 | 核心思想 |
|---|---|---|
| 黑板架构文章 | `/home/kali/Downloads/192.236.184.223/202612031009/黑板架构.pdf`（6 页，公众号「盖冷杂谈」《深度对比 Cairn 与 HoloCell》） | Cairn = 共享黑板 + 显式 Fact-Intent 图 + 中心 Reason 调度；四个权衡 = ①中心决策往返开销 ②缺原生赛马/先证者抢占 ③长航时全图阅读负担 ④中间态真值防幻觉。HoloCell = 去中心化细胞群落：map/race/all 三元完备（**race**：同障碍多假设并行，先过真值审计者瞬间取消同组兄弟并 0-Token 回归）、**休眠孢子**（suspend 等前置 K，任意远亲细胞产出 K 时跨树唤醒）、控制树与因果图分离、LCA 最小累计代价调度、三层记忆（L1 直系 Push O(Depth)、L2 跨分支 ≤15 行摘要、L3 全量库按需 Pull）、三级实证（物理快路径 + 不可伪造执行回执 + 顶层独立盲测反证） |
| Gatyusha | `/home/kali/Gatyusha`（TypeScript 自托管平台，`pihost/`） | ①事实结构化断言 + 冲突→独立校准意图 + 修订沿 derived_from/proves 递归传播（`adaptive.ts:101-119`）②`task_capabilities` 能力登记/失效，依赖旧 revision 的意图领取被阻断、运行中被 abort（`host.ts:31-35`、`engine.ts:209-214`）③发现复核强制独立：复核意图≠原意图、须 3 条本意图新取得 observed 事实且 created_at 晚于作业（`adaptive.ts:128-152`）④经验四段流转与来源失效级联 stale（`experience.ts:217-279`）⑤评分/复盘不作为唤醒依据（`settings.ts:55`）⑥交接包 8KB checkpoint + 32KB packet，用户约束永不裁剪（`handoff.ts`） |
| Argus 一代 | `/home/kali/Code/Argus`（Claude Code 子代理 + SQLite 黑板 MCP） | ①行式黑板协议（P/D/E/F/H 行）省 token、H 行恒全量、游标/revision 增量 ②每轮新开 planner、主笔交替、只认主笔 ③写者身份与状态强绑定，调度者永不代写 ④`FACT_FORBIDDEN` 纯事实词表服务端硬拒（`argus_board.py:140`）⑤inspiration 必填 + 防环，轨迹为可审计 DAG ⑥会商「四维全同才合并」（对象+载体/方法+身份/前置状态+机理）⑦绝不抢跑、轮次收口、滚动补位、轮次战报 |

## 二、BLADE 当前架构核对（v0.9.42）

**已经具备（不需要重建）**：

- **图与边**：14 种节点、15 种边（`spawns/derived_from/yields/proves/covers/uses/member_of/admin_to/session_on/can/depends_on/reaches/leaves/contradicts/supersedes`，`db/schema.sql:452`、`db/constants.go:325-367`）。`goal --spawns--> intent` 目标绑定；`evidence --proves--> goal` 结构化证明（`db/goal_proof.go:56-191`），证据撤回/删除/supersede/状态变化自动 reopen（`db/goal_proof_invalidate.go:33-150`）。
- **`payload.requires` 已存在**：fact/capability/credential + key/polarity/max_age/verification，SQL 求值函数齐备（`db/intent_requirements.go:11-120`、`db/blackboard.sql:169-196` 的 `blackboard_requirement_issues`/`blackboard_intent_ready`/`blackboard_requirement_matches`）。**但目前只是展示性的 `requires_missing`（`db/evidence_state.go:140-179`），不挡领取——`intentClaimableSQL`（`db/exploration.go:1946-1961`）只看 `depends_on_mode=strict`；且有测试显式断言这一现状（`agent/artex_parity_test.go:110-166`）**。
- **调度**：软评分（`db/scheduling.go:242-328`）+ 自适应广度保留（`db/scheduling.go:143-219`）。`Frontier`/`FrontierForConcurrency` 只取 `state='open'`；`ClaimNode` 是权威 CAS（`db/intent_claim.go:56-114`）。
- **触发**：critical 立醒 / mid 5s 去抖 / low 合批（`server/manager.go:3442-3650`、`agent/planner.go:1790`）。
- **热会话 + delta 黑板视图 + cold-digest 折叠**（`agent/tools.go:822-1040`），接近 HoloCell 三层记忆 L1/L2/L3 的雏形。
- **计划持久化**：`task_planner_state`（`db/schema.sql:913-920`）、`resume_after_restart`、`logical_session_id` 续跑。

**确实缺失（三处材料共同指向）**：

1. **无赛马**：同假设多条并行意图之间没有"先证者胜、败者自动取消"机制。
2. **requires 不是真门控**：带 requires 的意图仍可被领取；缺失前置只在展示层体现。
3. **证据分级弱**：`record_fact` 的 `confidence` 可选且不校验（`agent/tools.go:3603-3624`）；**`inferred` 事实可以直接 prove_goal**（`db/goal_proof.go:208-213` 只查 `state='confirmed'`）；发现复核只有可选的 retester（默认关），无独立性硬约束。

**其他已评估、决定不做的**：

- 不引入 SQLite/第二套图（PG 黑板 + 结构化证据图已是最完整底座）；
- 不做 HoloCell 控制树/LCA 调度（软调度 + 广度保留 + aging 已覆盖主要收益；`derived_from` 血缘 + `depends_on` 已是因果图等价物）；
- 不做 Argus 的每轮换血 Planner（热会话 + delta + Todo 持久化已缓解，换血成本大于收益）；
- 不做 Gatyusha 的经验库（独立大工程，不并线）；
- 不做行式文本黑板协议（JSON 黑板 + 有界视图 + 冷折叠已接近 token 效率上限）。

## 三、最优合成结论

**BLADE 的地基是三者中最完整的，最优架构不是重建，而是补上三者共同指出、BLADE 恰好缺的三块，外加两条提示层纪律**：

| # | 机制 | 来源 | 一句话 |
|---|---|---|---|
| P0-1 | **赛马 race_group** | HoloCell `race` | 同障碍多假设并行，首个通过证据门者取消同组兄弟，0-Token 收敛 |
| P0-2 | **休眠与跨分支唤醒** | HoloCell `suspend` / Gatyusha `intent_dependencies` | 把已有 `requires` 升级为真门控 + 新事实写入时自动唤醒任意远亲分支 |
| P0-3 | **证据分级与独立复核** | Gatyusha `observed` 准入 + 复核独立性 | `observed` 才能证明目标/获胜；修订按读侧投影提示；发现复核强制独立 |
| P1 | **触发纪律 + 会商四维去重** | Gatyusha 评分解耦 / Argus 防误删 | 新 race/wake 触发只走 mid；同对象不同载体/机理不算重复 |
| P2（另立项） | **复核独立 provider 档** | Gatyusha 三证据角色 / HoloCell 盲测 | `verify_evidence(deep=true)` 可改用独立 provider；worker 侧 8KB 检查点补齐 |

## 四、可执行方案

以下方案均为增量改动，不重建黑板、不引入新语言/新存储。

### Phase 0-1 · 赛马（race_group）

**数据模型**

- 意图 payload 增加可选 `race_group`（`^[a-zA-Z0-9._-]{1,64}$`）。与 `depends_on`/`risk_area` 同类，是规划注解，不加列、不加表。
- **新增终态 `race_lost`**（不复用 `stopped`：赛马落败是有语义的独立终态，需要独立统计与前端展示）。Schema 三处必须同时改（`schemaBatch` 单事务，`db.go:94-99`）：
  1. 建表内联 CHECK（`db/schema.sql:283`）intent 分支追加 `'waiting','race_lost'`；
  2. DO 块前置判定（`db/schema.sql:356-369`）追加 `NOT LIKE '%race_lost%'`——**必须用全词**，`foothold` 已有 `lost` 状态，`%lost%` 会被误判为已包含；
  3. DO 块内重建的 CHECK（`db/schema.sql:373`）与第 1 步字面一致。
  同步 `db/graph_audit.go:86-90` 的 `intentStates` 镜像。
- **不新增边**（`race_beat` 已从本方案移除）：`ck_edge_rel` 是封闭集合（`db/schema.sql:452-453`），加边要再重建一次约束，而胜负关系用 payload 即可完整表达——胜者写 `payload.race_winner=true` + `race_winner_node`，败者写 `payload.race_lost_to=<winnerIntentID>`。同组基数小（≤4），无需可查询的边。
- 索引：`idx_expnodes_race ON exploration_nodes(exploration_id, (payload->>'race_group')) WHERE kind='intent' AND payload ? 'race_group' AND state IN ('open','running','paused','waiting')`。

**获胜判定（宿主谓词）**

- finding：`RecordFindingTx` 收到非空 `Evidence` 且 `Confidence ∈ {high, medium}`（low = 推断不算）；
- fact：`confidence='observed'` 且 `polarity='positive'`（polarity 恒由 `recordOneFactDeferred` 写入）；
- inferred 永不判胜。

**事务边界（关键：不能同事务取消）**

已用代码验证：`db/read_snapshot.go:186-198` 的 `BeginTx` 在**每个**带写权威的事务开始时无条件调用 `CheckWriteAuthorityTx`，后者执行 `SELECT ... FROM exploration_nodes WHERE id=<本意图> FOR UPDATE`（`db/write_authority.go:67-71`）。因此事务一开就持有本意图行锁。若在同一事务里再去 `UPDATE` 同组兄弟意图行，两个同组 worker 同时产出时 A 持 A 行等 B 行、B 持 B 行等 A 行——READ COMMITTED 下必然 40P01。这是赛马场景的常态而非边角。「先 `ORDER BY id FOR UPDATE` 加锁」不能解决：ABBA 环的一半在事务开始时就已形成。

采用**提交后解析 + 按组 advisory 锁 + 不可回退 marker**：

1. 事实/发现按原有事务提交（证据原子性不变）。
2. 工具层随即调新 `db/race.go:ResolveRaceForWinner(nodeID)`（独立短事务，**不带写权威**，因此不锁兄弟行直到第 2 步显式加锁）：
   - 由 `yields` 边反查产出意图，读 `payload.race_group`，空则 no-op；
   - `pg_advisory_xact_lock(hashtextextended('blade.race:'||exp||':'||group,0))`（与 `ClaimNode:95` 同一手法）；advisory 锁先于任何行锁获得，从根上消除 ABBA；
   - 组内已有 `payload.race_winner_node` → 本次落败：把自己的意图标 `race_lost`（若仍在活态），返回 `Won=false`。marker 一经写入不改写 → 全组恰好一个赢家、恰好一次 race_won；
   - 否则写 marker，并按 **id 升序** `SELECT ... FOR UPDATE` 后 `UPDATE` 其余同组 `state IN ('open','running','paused','waiting')` 的意图为 `race_lost`（`blocked_reason='race_lost: winner intent #N'`，清 owner/lease）。**waiting 也纳入取消集合**（同组冗余分支留着会未来再赛一次，纯浪费）——这是对用户原始描述的有意扩大，需在提交说明中点名。
3. 崩溃窗口（提交后、解析前进程死亡）：30s 槽位加 `ResolveOrphanRaces`——对"有 ≥2 个活态同组意图但没有 marker"的组补解析，以最小产出节点 id 选赢家（BIGSERIAL 即产出顺序）。
4. advisory 锁保证解析串行，同组行更新不与任何持有本组行锁的事务交叉 → 无死锁；与 sibling worker 正常收尾的竞争表现为等待而非环。

**获胜触发与停止 worker**

- `ResolveRaceForWinner` 仅在"写入 marker 且 Losers>0"时返回 `Won=true`；经新回调 `notifyRace` 上报，`server/task_llm.go` 接线：`t.NotifyRaceWon(o)`（`TriggerEvent{Kind:"race_won"}`）+ 对每个 loser `s.engine.cancelWork(id, agent.AbortRaceLost)`（`server/engine.go:1181`）+ 长任务 `ex.CancelForIntent(...)`（`engine.go:1277-1280`）。
- **不要用 `ControlWork`**——它先转 paused 再等（`engine.go:1220-1258`），与 DB 已终态 race_lost 冲突。
- 新增 `AbortRaceLost` cause（`agent/cancelcause.go`），在 runIntent 的 `killed` 分支（`engine.go:2309`）**之前**加短路：DB 已落 race_lost，不再写状态，避免 CAS 失败噪音。
- 赢家意图不收尾，继续本线；败者已写事实保留（真实观测），不计入胜者产出、不再唤醒 Planner。
- **顺手必修**：`db/intent_settlement.go:8-32` `SettleIntent` 未检查 RowsAffected——解析器先落 race_lost 时 Settle 会静默假成功。改为返回 `ErrIntentStateConflict`。

**状态机接线**：`race_lost` 加入 `IntentTerminalStates` 与 `IntentDeadStates`（前置落败 fail-open），`LootConsumingIntentState` 归入"未真正动用战果"；**不**加入 `IntentRecoverableStates`（换方向应新建意图）。

### Phase 0-2 · 休眠与跨分支唤醒（waiting）

**数据模型**

- **新增状态 `waiting`**（不复用 `paused+park_reason`：paused 语义是人工/焦点让路，waiting 是前置未满足且会自动转出，混用会污染 park/unpark 逻辑与告警）。不加入任何终态清单；payload 记 `waiting_since`。
- 索引：`idx_expnodes_waiting ON exploration_nodes(exploration_id) WHERE kind='intent' AND state='waiting'`。
- 常量：`StateIntentWaiting`、`IntentLiveStates = [open,running,paused,waiting]`（`db/constants.go`，仿 `:214-225` 写法）。

**进入 waiting（两个入口，权威在 ClaimNode）**

1. **创建时**：`db/exploration.go:243-258` `AddIntent` 与 `371-412` `AddIntentGraph`，`validateStoredRequires` 后查 `blackboard_intent_ready`，不 ready 则初始 state=`waiting`。回执提示"已进入 waiting，前置满足后自动唤醒"。
2. **领取兜底**（覆盖 supersede 后失效）：`db/intent_claim.go:57-114` `ClaimNode` 在状态校验后，若 `payload ? 'requires'` 且 `blackboard_intent_ready=false`，同事务转 `waiting` 并返回 nil。
- **不要把 `blackboard_intent_ready` 塞进 `intentClaimableSQL`**：它被 metrics 跨任务批量计数复用（`ClaimableIntentCountsForContext`），逐行 plpgsql 会在任务多时放大。Frontier 是提示、ClaimNode 是权威，与现有 doctrine 一致。

**唤醒（复用既有求值器，不重写匹配逻辑）**

- 新 `db/intent_waiting.go`：`WakeWaitingIntentsTx(tx, causeNodeID)`——先在 waiting 意图中筛"至少一项 requires 被该节点满足"的候选（`node_id` 精确匹配 / `key` 匹配 `evidence_meta.claim_key` 或 `payload.enables`，复用 `blackboard_requirement_matches` 全部 type/polarity/max_age/verification 语义），再只用 `blackboard_intent_ready` 确认全部满足后转 `open` + 写 `woken_at/woken_by_node`。单条满足不唤醒。
- `db/fact_graph.go`：`AddFactGraphWake`/`AddLinkedNodeWake` 变体（同事务唤醒；旧签名保留为薄包装）。kind ∈ fact/credential/foothold 且终态 confirmed/active 时触发。
- `agent/tools.go`：`recordOneFactDeferred`/`recordLoot` 切到 Wake 变体；新回调 `notifyWake`，`server/task_llm.go` 接线 `t.NotifyWake`（每个唤醒意图一次 `TriggerEvent{Kind:"wake"}` 走 mid 去抖 + `NotifyWorkers()`）。
- **周期兜底**：30s 槽位加 `sweepWaitingIntents`（`WakeReadyWaitingIntents` 再 `ParkUnreadyOpenIntents`），覆盖崩溃窗口/带外写库。
- **防静默**：扩展 `sweepBlockedIntents`（`server/engine_timeout.go:398-438`，现在 `Open==0&&Running==0&&Claimable==0` 时提前返回）——`IntentDispatch` 加 `Waiting` 字段，waiting>0 且无可派时按签名去重唤醒 planner 一次。不做自动超时转 blocked（会制造假失败）。
- **展示**：`blackboardView`/`frontierBudgetInfo` 加 `waiting_total` 与 missing 明细（**不计入** `claimable`/`frontier_open`）。

### Phase 0-3 · 证据分级、修订提示与独立复核

**3a. confidence 硬化**

- `db/fact_graph.go:AddFactGraph`（唯一 fact 写入口）加 `validateFactPayload`：confidence ∈ {"", "observed", "inferred"}（新 `db.ValidFactConfidence`，不复用 findings 的 `ValidConfidence`，词表不同）；`observed` 要求 `payload.evidence` 或 `evidence_meta.source_refs` 非空（归属校验已在 `ValidateEvidenceMetadata:101-122`）。注意 `AddFactGraph:43` 把节点 state 硬编码 `'confirmed'`——所有门读 payload，不读 state。
- `agent/tools.go:3976-4064` recordFact schema 改为枚举 + 必填优先；`recordOneFactDeferred` 预检给可操作错误。调用点审计：`agent/tools_insert.go:582-589`（scope_request 用 observed 但 evidence 可空 → 改 inferred）、`server/scan_ingest.go:88-96`。
- **证明门**：`db/goal_proof.go:76-89` 证据查询取 confidence，`:208-261` `validateProofEvidenceTx` 增加形参——KindFact 且 `confidence='inferred'` → 拒绝；空 = 遗留未标定，Phase 1 放行但 `goal_proof_review.current_flags` 加 `confidence_unlabeled` 提示。`db/goal_proof_invalidate.go:90-97、120` 复验同步取值，保证 inferred 证据不会复验为有效。`goalMet`（`agent/tools.go:3318-3354`）同样拦截。
- 覆盖率诚实化：`db/task_scope.go:579-584` tested CTE 排除 inferred 事实；done 意图结算产 `payload.output_grade`（observed/inferred_only/mixed，`server/engine.go:2447-2481` + `db/intent_settlement.go`）；`inferred_only` 覆盖格记 Failed 不进 Tested。
- 兼容：存量无 confidence = 未标定；已有 proves 边不回滚；新增设置键 `evidence_confidence_enforce`（off/warn/enforce，默认 warn，与 `finding_evidence_verify` 同构）。

**3b. 修订传播（读侧为主，写侧不碰别人的行）**

已用代码确认：`blackboard_requirement_issues`（`db/blackboard.sql:189`）在求值 requires 时**已经排除**被 `supersedes`/`contradicts` 的节点。因此被替代的前置会自动从「已满足」翻成「未满足」——sleeping 中的意图会因条件回退而停在 waiting（由 Phase 0-2 的 `ParkUnreadyOpenIntents` 对账兜底收回），**不需要写侧去 UPDATE 别人的意图行**。写侧跨行 UPDATE 会重演赛马那一节验证过的 ABBA 死锁（`BeginTx` 已持有本意图行锁）。

- goal 侧：`supersedes`/`dismiss` 触发 `RecomputeGoalProofTx` 自动 reopen，**升级前已实现**（`db/evidence_state.go:101-107`、`db/goal_proof_invalidate.go`），不需要新代码。
- 意图侧：唯一需要新增的是**提示性**标记，且只写**本意图自己**的行（工具层在 worker 自己的写权威事务内可写）：
  - 当 worker 自己写了 `supersedes`/`contradicts` 时，给自己打 `payload.requires_review`（`fact_superseded|fact_contested`）+ `requires_review_node/at`。
  - 影响其它意图的提示不落库，改由 **Planner 读取时投影**：`blackboard_projection` 在构建态势时对每个 open/waiting 意图算一次 `blackboard_requirement_issues`，把 `requires_review` 作为派生字段展示（零写入、零锁）。
- 清标：`db.ClearIntentReview` + planner 工具 `clear_intent_review`；不改状态机。
- 发 `superseded_impact` mid 触发（由 `LinkEvidenceRelation` 的调用侧在**提交后**发，不在事务内）。

**3c. 发现独立复核（复用 retester，不新建 agent）**

- 新设置键 `finding_verification_mode`（off/suggest/auto，默认 suggest）：
  - `auto`：`server/scheduler.go:198-231 startAutoRetests`（已存在）对新 finding 默认开启，加独立性硬约束——复核会话标记 `origin=verification`，提交时校验复核事实 created_at 晚于复核开始、证据非原发现引用（新 `db.VerifyRetestIndependence`，参考 Gatyusha `adaptive.ts:131-146`）；
  - `not_reproduced` 不自动改 finding 状态，只写事实 + `open_proof_gap`（尊重报告纪律）。
- `findings` 表幂等补列 `verification_ref`，`SetFindingStatusTx` 可带审计引用。

### Phase 1 · 触发纪律与会商四维去重

- **触发分档**：`wake` 走 mid（`TriggerPriority` 2 档，不进 routine 压制名单——需即时抵达）；`race_won` 走 `TriggerPriority` 3 档 + `isCriticalTriggerKind`（立即唤醒）；`superseded_impact` 走 mid。`renderTriggers` 增 case 写清赢家/被唤醒意图与触发节点。**评分、复盘、race 元数据不唤醒 Planner**，只有真实图状态变化才唤醒（Gatyusha `settings.ts:55` 同构）。
- `adaptiveFocusBlock` 或新 `dedupBlock`：吸收 Argus 会商红线——"同对象 + 同载体/方法 + 同身份/前置状态 + 同攻击机理"四维全同才视为重复；同接口不同载体/权限/机理保留；race_group 允许同机理多假设并存。
- 系统提示加"waiting 会自动唤醒，不要重派"与 race_group 使用纪律（"把真正互斥的假设放进同一 race_group"）。

### Phase 2（另立项）· 复核强度升级

- `verify_evidence(deep=true)` 支持 `purpose=verification` 的独立 LLM profile（复用 `task_llm_profiles` 链），否则明确回执"仍是同 provider"。
- worker 侧 8KB 检查点补齐（`payload.next_step/blockers/evidence_ids`），不新建表。

## 五、关键文件清单

- `db/schema.sql`：intent 内联 CHECK + DO 块（三处同步，全词 `%race_lost%`）；两索引（waiting/race）；`findings.verification_ref`。**不改 `ck_edge_rel`**。
- `db/constants.go`：`StateIntentWaiting`/`StateIntentRaceLost`、`IntentLiveStates`+`SQL`、`RelRaceBeat`、`ValidFactConfidence`；修掉 `CountFinishedIntents`（`db/exploration.go:1922-1927`）与 `db/blackboard_events.go:193、211` 的硬编码终态清单（改用常量）。
- `db/race.go`（新）：`ResolveRaceForWinner`、`ResolveOrphanRaces`。
- `db/intent_waiting.go`（新）：`WakeWaitingIntentsTx`、`ParkUnreadyOpenIntents`、`WakeReadyWaitingIntents`、`WaitingIntentSignature`。
- `db/intent_claim.go`：ClaimNode 的 requires 兜底门控。
- `db/exploration.go`：`AddIntent`/`AddIntentGraph` 初始 waiting；`intentClaimableSQL` **不动**。
- `db/blackboard.sql:169-196`：复用 `blackboard_intent_ready`/`blackboard_requirement_matches`（不重写）。
- `db/fact_graph.go`：`AddFactGraph` 校验 + supersede 级联；`AddFactGraphWake`/`AddLinkedNodeWake`。
- `db/goal_proof.go` / `db/goal_proof_invalidate.go`：confidence 门。
- `db/evidence_state.go:51-109`：不新增写侧跨行标记；仅确认既有 supersede→goal 复验；`requires_review` 由 planner 投影层派生。
- `db/intent_settlement.go:8-32`：`SettleIntent` 检查 RowsAffected（必修）。
- `db/task_scope.go:579-584、647-658、690-699`：覆盖率诚实化 + 新状态分桶。
- `db/notification.go:SetFindingStatusTx`：race 判定挂点。
- `agent/tools.go`：`intentItem` 加 `Requires`/`RaceGroup`（当前 add_intent **没有暴露 requires**）；`addOneIntentWithBudget` 校验写入；`recordOneFactDeferred` confidence 预检；`prove_goal`/`goalMet` 描述与拦截；`clear_intent_review`。
- `agent/planner.go:adaptiveFocusBlock`、`TriggerPriority`、`renderTriggers`。
- `agent/portfolio_tools.go` / `agent/blackboard_projection.go`：`waiting_total`/missing 明细。
- `server/manager.go`：`NotifyWake`/`NotifyRaceWon`（`NotifyFact:3740` 旁）。
- `server/engine.go`：race 取消接线（`cancelWork` + `CancelForIntent`）；`AbortRaceLost` 短路（`killed` 分支之前）；`settleGoalless:2786-2800` 加 Waiting。
- `server/engine_timeout.go:270-273、398-438`：waiting sweep + 看门狗扩展。
- `server/scheduler.go:198-231`、`server/finding_retests.go`：复核独立性。
- 前端：`web/src/lib/status.ts:34-53`（`waiting:等待前置/violet`、`race_lost:赛马落选/slate`）、`types.ts:675-687、1918-1931`、`exploration-layout.ts:53`（`race_lost` 进死状态，waiting 不进）、`session-helpers.tsx:139-160、313-335`（default 分支会误渲染，必须显式 case）、`broadcast-format.ts:59-83`、`coverage/page.tsx:27-34`、`node-detail-dialog.tsx:500-505`。
- 测试：新增 `db/race_group_test.go`、`db/waiting_wake_test.go`、`db/fact_confidence_test.go`、`db/requires_review_projection_test.go`、`agent/race_trigger_test.go`、`server/race_cancel_test.go`、`server/waiting_watchdog_test.go`；**有意翻转** `agent/artex_parity_test.go:110-166`（requires 不挡领取 → 挡）。

## 六、兼容点清单

**`waiting` 必须加入的状态列表**（其余保持排除并加注释）：

| 位置 | 原因 |
|---|---|
| `db/tasks.go:771-780` | 任务自动 done 守卫，只有 waiting 意图时会被提前判 done |
| `db/exploration.go:1287-1316` `softDeletePendingNonCleanupIntentsTx` | goal 达成清理遗留 waiting |
| `db/exploration.go:2992-2997` `HasActiveIntent` | Run 启动与 settleGoalless 回退判定 |
| `db/exploration.go:4112-4119` `HasActiveCleanupIntent` | 清理意图 waiting 时提前收官 |
| `server/engine.go:2786-2800` `settleGoallessIfDrained` | waiting-only 无目标任务被判 done |
| `db/exploration.go:1959、2031、2042、2098、2145` | strict 前置 live 集——waiting 前置被当"死"会让下游 fail-open 提前派发 |
| `db/exploration.go:2807-2815` `RouteStat` done 条件 | waiting 会被计成 done |

**保持排除（waiting 不占并发/注意力）**：`db/goal_progress.go:83、98`（drift 活跃集）、`db/focus.go:458、672`（live 路由）、`db/exploration.go:2932-2936`（ActiveSlotIntents）、`db/attention.go:75`（oldest-unresolved）、`Frontier`（只取 open）。

**计数**：`IntentDispatch`/`IntentDispatchSnapshot` 加 `Waiting`（`db/exploration.go:1965-1992`）；`server/tasks_api.go:60-77` 的 `intent_states` 自动带出新状态（前端必须有标签）；`server/metrics_api.go` 不改。

**`race_lost`**：`db/graph_audit.go:86-90`；`db/task_scope.go:647-658、690-699`（跳过，同 stopped/deleted）；前端死状态集。

## 七、验证计划

1. **单元**（隔离库，沿用 `/tmp/blade-clash-tests/run-tests.py` 建库）：
   `env -u ANTHROPIC_API_KEY -u OPENAI_API_KEY GOMAXPROCS=6 nice -n 10 go test -p 1 ./db ./agent ./server -run 'Race|Waiting|Confidence|Revision|Frontier|Requirement|GoalProof'`
2. **Step 0 迁移**：旧库快照启动两次验证 DO 块幂等（指纹不变）；插入 waiting/race_lost 成功、非法状态被 CHECK 拒绝。
3. **race 集成**：并发两赢家只留一个 marker、恰好一个赢家；loser 状态与 payload 正确；waiting loser 也被取消；运行中 loser 的 workCtx 被 cancel、长任务被 CancelForIntent；runIntent 不产生 CAS 噪音；任务不被误判 done；重复赢家不重复触发。
4. **waiting 集成**：node_id/key/polarity/max_age/credential-verified 各一条唤醒路径；部分满足不唤醒；supersede 后不唤醒；waiting-only 任务不会被自动 done；看门狗按签名去重只唤醒一次。
5. **confidence**：warn 档放行、enforce 档 inferred prove_goal 被拒；存量不批量 reopen；inferred-only done 意图不进覆盖 Tested。
6. **全量回归**：`go vet ./...`、`staticcheck ./...`、`gofmt -l`、`go test ./... -p 1`；前端 `npm run build:static` + `npm test`；新 API 则 `-update-routes`。
7. **手工**：真实任务构造赛马组观察败者灰显与焦点收敛；构造 requires 休眠链验证事实写入自动复活。

## 八、风险与回滚

1. **waiting 漏加进"任务是否抽干"判定 → 提前 done 或永不 done**：已列第六节全部点；建议顺手把散落的终态清单收敛成常量（`constants.go:208` 注释声称"只在一处维护"，但 `CountFinishedIntents` 与 `blackboard_events.go` 已各写一份）。
2. **waiting 永不唤醒**：`key` 型 requires 依赖 `evidence_meta.claim_key`，worker 极少写 → 按 key 的等待可能永远等不到。缓解：唤醒同时认 `payload.enables`；态势展示 missing 明细；30s sweep 幂等兜底；waiting-only 时按退避唤醒 planner 由人/模型决定。不做自动超时转 blocked（制造假失败）。
3. **赛马同事务死锁**：已按"提交后解析 + advisory 锁 + 不可回退 marker"设计；残余窗口（提交后解析前崩溃）由 `ResolveOrphanRaces` 兜底。不要"优化"回同事务取消。
4. **race_won 误杀健康分支**：任何 observed+positive fact 都获胜，一条外围侦察 fact 可能取消整组。缓解：只在 planner 显式建组时启用；可选收紧（fact 的 `enables` 含 credential/foothold/access 才算胜，默认关）；败者事实全保留。
5. **race_lost 落入 switch default**：`task_scope.go:690-699`（会记 InFlight）、`session-helpers.tsx` default（渲染成 running）、`exploration-layout.ts:53`（不修剪）——已列；上线前 `grep -rn "no_output"` 做全量清单核对。
6. **CHECK 重建分裂**：全新库有、升级库没有——必须同 PR 改内联 CHECK 与 DO 块，并加一条对 `pg_get_constraintdef` 的测试断言；DO 前置判定漏词（尤其 `%race_lost%` 全词）是主要坑源。
7. **唤醒 UPDATE 与 worker 收尾竞争**：wake 只改 waiting 行（ClaimNode 守护，不可能既 waiting 又 running），无 CAS 冲突；但 race_lost 与 SettleIntent 竞争会产生静默假成功——`SettleIntent` 必须检查 RowsAffected（必修项）。
8. **性能**：wake 仅在 fact/credential/foothold 写入时执行，`idx_expnodes_waiting` 使代价与等待者数成正比（通常 0-2）；`ResolveRaceForWinner` 仅在 `payload ? 'race_group'` 时进入；**不要把 `blackboard_intent_ready` 塞进 `intentClaimableSQL`**（metrics 批量计数放大）。
9. **旧数据语义漂移**：收紧 prove_goal 后存量 met 不立即变（复验惰性），但证据被触碰即按新规则重开——发布说明必须写明；`output_grade` 仅对新结算写入。
10. **测试语义翻转**：`agent/artex_parity_test.go:110-166` 是 M2 的有意行为变更，PR 中单独标注；`TestAddIntentARTEXMinimalPayload`（`:83-108`）要求最小 payload 不合成字段——新字段"仅传入时落库"可保持绿。

## 九、实施顺序

1. **Step 0** Schema 与状态字（无行为变化，一次迁移到位）
2. **Step 1** 事实写入分级（M1a）
3. **Step 2** 证明门（M1b）
4. **Step 3** 修订提示（读侧投影）+ 覆盖率诚实（M1c）
5. **Step 4** 等待/唤醒（M2，含翻转 artex_parity 测试）
6. **Step 5** 赛马（M3，含 `SettleIntent` RowsAffected 必修）
7. **Step 6** 提示词与文档打磨（P1）

每步独立可发布：Step 0 无行为变化；Step 1-3 只收紧事实语义；Step 4 引入 waiting；Step 5 引入 race。任一步回退不需要数据回滚（纯 payload 状态；旧代码把未知 state 当普通值，旧前端显示原始字符串但不破坏功能）。P0 三步完成后统一回归 + 手工验证，再提交推送编译重启；Phase 2 另立项。
