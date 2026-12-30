# 更新日志

本项目的重要变更记录在此文件中，格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)。

## [0.9.56] - 2026-12-30

### 目标通用化、调度放宽与工具入参兼容

- **移除已知 CVE 专属调度限制**：删除 `server/engine.go` 的 `cveDispatchCap` / `combinedAuxDispatchCap` 与 `known_cve_cap` 等待原因，`server/exploration_tracking_api.go` 不再按关键词限制已知 CVE 并发；探索调度保留 fail-open 的自动验证配额，不对特定漏洞类别设置额外硬上限。
- **目标导向的自主探索提示词**：调整 `agent/planner.go`、`agent/worker.go`、`agent/blackboard_projection.go`、`agent/cvetools.go` 的文案，去除“至少一半并发投向目标自身实测 / 已知 CVE 仅少量旁路”等硬编码策略，改由当前未达成目标、验收标准与实测事实自主权衡；`liveGoalAnchor` 在热会话目标锚点中补充展示验收条件；`drift.review_suggested` 仅保留目标中立的客观观察，不再指定固定漏洞类别推进。
- **黑板信号与被动知识源降噪**：`agent/blackboard_focus.go` / `db/fact_salience.go` 将 `ks:traffic_diff` 与 `traffic_diff_lead` 同 CVE 被动线索一致降权；`server/ks_traffic_diff.go` 上限调整为 4 且不再注入 SystemHint；deepen 聚焦下广度保留槽由 2 收紧为 1，使显式聚焦更集中。
- **工具入参兼容性与校验边界**：`agent/tools.go` 对 schema 为 `integer` 的参数接受数字字符串及 `#` 前缀（含数组元素），对外 schema 仍保持 `integer` 以稳定缓存；无效数字字符串返回 `invalid tool input`，缺失必填字段与旧调用的宽松语义仍由各工具 handler 校验；`DecorateTool` / `meteredTool` 透传 `RawInput` 能力。
- **CI 与测试对齐**：补齐工具入参 coercion、目标锚点验收条件与被动知识源测试，修复相应提示词契约测试，恢复 `go test -race` 工作流通过。

### Blackboard 2.0 五支柱、长程黑板补强与数据面治理

- **Blackboard 2.0 五支柱优化**：升级单事务 8 跳递归 TMS 污点传播（`propagateTaintTx`）与 `RelContradicts` 双端对称级联、重算目标证明并防死锁；加固非阻塞同伴共享尾部注入（`AttachTransientTail` + 不可信数据围栏）与共享会话头域名作用域/并发安全；修复 `PrefixGuard` 数组 content 假断链告警、保持调度层 fail-open 并发保护与广度槽跳过冷却路线；修复异常 JSONB 布尔值查询崩溃、长任务运行时 Map 清理与通知队列上限，以及 SSE `LiveHub` 迟到订阅重放与真实 HTTP 429 门禁。
- **长程黑板 KV 前缀隔离与死循环安全阀**：彻底隔离 Worker Turn-1 冻结前缀与 Planner 专有 `system_advisories`（`workerOverviewEpoch` 仅对人工战略提示哈希），消除系统建议击穿并发 Worker 缓存；Planner Delta 轮增量透出未过期 `delta_system_advisories`；Worker 窗口裁剪说明补回 `save_checkpoint` / `add_hypothesis` 提示；修复 `IntentYieldCount` 把 observer 自写 `dead_end` 误判为 Worker 新产出的自重置 Bug；新增极端机械死循环（`15/12` + 已写 Dead-End + 无后台长任务/零进展）硬安全阀与可观测指标；默认开启纯客观 `low_yield_reconcile`（≥12 轮零高价值产出无损解锚），并将 `PrefixPacer` 首路预热窗口调优至 1500ms（保持 5 路并发）。
- **黑板数据面孤儿治理与核心大文件拆分**：修复 `blackboard_flush` 延迟触发器向已删探索写回孤儿版本/事件的泄漏并新增 `AFTER DELETE ON explorations` 自动清理触发器；移除 `blackboard_events.revision` 升级全表回填改为 O(1) 元数据加列，并以基于主键的递归索引跳跃扫描实现千万级表秒级孤儿清理（`PurgeOrphanBlackboardState` 接入存储清理）；清理已解绑的 `drift_correction` 引擎死代码，并将 `agent/tools.go`（6,815→708 行）与 `db/exploration.go`（5,320→1,444 行）按领域无行为变更拆分。

### 自主探索护栏、同伴共享与提示词精简

- **自主发散探索与轻量护栏**：放宽 Planner 探索阶段的硬性调度与提示约束，保留操作约束、目标优先与防循环护栏，让 Planner 在存在空闲并发和多条独立假设时自主发散；同步校准前缀节流与目标关联口径。
- **跨 Worker 实时共享绕过技巧、会话与情报**：新增任务内同伴实时共享通道（`server/peer_technique.go`、`db/worker_scope.go` 等），`record_technique`、已获取会话/凭据与情报可即时广播给同任务其他 Worker，减少重复试错并复用已打通路径。
- **目标导向自主探索与副线信号降噪**：探索调度不再按 CVE 关键词预设并发上限或固定目标类别比例，由 Planner 依据未达成目标、验收条件与实测事实决定广度/深度；被动流量差分等参考信号降低显著性且不再注入系统提示。
- **精简自主内核与提示词恢复**：移除冗长提示词膨胀、未使用常量与后台偏航微操催促，恢复黑板完整且温和简化的 Planner/Worker/Pentest/独立 Agent 提示词，并保留代码持有的安全、授权、范围与写回契约。
- **缓存前缀守卫与告警降噪**：修复 PrefixGuard 误报缓存断链、重复告警与后台偏航催促，降低无效诊断和重复打扰；补齐对应回归测试并清理 staticcheck 告警。

### 目标自身漏洞实测优先与 CVE 旁路降权

- **代码持有目标实测优先契约**：在 `Planner`、`Worker` 与独立 `Pentest` 系统提示中新增代码持有的目标自身攻击面与行为实测优先契约（对新老库与自定义正文均生效），明确以目标真实接口/API/参数/表单/鉴权/业务逻辑与服务配置实测为主航道，将已知 CVE 核验降权为仅精确版本或强唯一指纹命中时的受限旁路。
- **CVE 自动匹配精度闸门与去噪**：`ks_cve_matcher` 上限由 5 降至 3，新增高精度闸门（仅 `version_match == "compatible"` 或无冲突 `score >= 100` 写入），取消向 Planner `hints` 队列推送 Priority-6 CVE 系统提示；`lookup_cves` 0 命中时对通用基础栈（`nginx`/`apache`/`php`/`jquery`/`vue`/`react` 等）或无版本号组件不再输出 `web_search_suggestions`，直接引导切回目标自身行为实测；`matching_cves`、`CVELines` 与 `focus` 同步做高置信度过滤与温和降权。
- **0-Token 攻击面投影与 CVE 隧道偏离检测**：新增 `AssetStore.TaskAttackSurfaceSummary`（`attack_surface`：统计存活服务、HTTP 服务、已发现/带参/已测端点及零端点服务缺口）与 `ExplorationStore.CVEIntentStats`；`drift.review_suggested` 新增 CVE 隧道效应提醒与存活 Web 服务 `endpoints=0` 测绘缺口提醒。
- **核心主动挖掘技能默认开放**：扩充 `builtinSkillVisibility`，通过一次性幂等迁移（`seed_vuln_discovery_skills_v1`）默认向 `planner`/`worker`/`pentest` 开放 `vuln-hunting`、`web-attack-methods`、`api-security-testing`、`attack-surface-recon`、`pentest-verification`、`source-code-hunting` 与 `api-recon(planner)`（不覆盖用户后续手动关闭），并同步 `lookup_cves` 工具默认描述迁移与技能文档口径。

### 目标优先与自主探索校准、长任务黑板增强

- **目标优先与自主探索调度校准**：默认关闭自动打法验证（`playbook_auto_validation_enabled` 默认 `false`）；将队列软/硬上限校准为 `soft=max(10, 3w)` / `hard=max(20, 5w)`、无目标探索共享配额 `max(6, 2w)`；在 `deepen` 聚焦与饥饿目标缺口保留 `+1` 级牵引的同时修复 `math.Floor` 断崖（确保 Planner 显式 `+2` 优先级必然胜出）、多并发（`workers >= 3`）保留 1 个广度槽位，且 `RouteCostPenalty` 剔除 `CacheRead` 避免误罚高缓存命中长链；否定父节点放宽为仅拦截无新方向且无新假设的原样重复；存在 `deepen` 聚焦或未推进突破链/战果时抑制外围零端点测绘提醒。
- **黑板控制环路死锁、通道串扰与门禁修复**：修复 TMS 冻结 `waiting` 意图无法 `drop`/`resume` 且被去重索引静默吞并的死锁黑洞；将态势中的人工 `hints` 与平台 `system_advisories` 彻底拆分并取消系统提示的 `+120` 人工祖先加分；`SteerWorkAdvisory` 改为尾部 `CacheSkip` 非阻塞注入且不再伪装为规划者指令；`tryUnparkDeferredForFocusAt` 空闲补位不再静默将 `deepen` 降级为 `explore`；`prove_goal` 新增 `cross_branch=true` 支持本任务跨分支合法本地证据；`record_fact` 自动锚定意图最新 `tool_result` 活动；修复单目标根域 `GoalBranchReachability` 排斥、英文 `"no auth..."` 极性误判、单资产多路径 `similarFinding` 碰撞与纯 `info/surface` 侦察误杀 `race_group`；将 `reopen_intent`/`drop_dependency`/`set_dependency_mode` 恢复为 Planner 一等工具。
- **长任务海量事实与资产推进矩阵**：新增 `ListSalientUnconsumedFacts` 全图显著性投影、`AssetFrontierMatrix` 资产推进矩阵、轻量冷拓扑与多维黑板查询能力。
- **运行中零产出抽检与偏航纠偏降噪**：将 `midrun_check` 抽检阈值校准为 40/80 次工具调用、4 分钟最小运行时长与 4 分钟任务级冷却，偏航纠偏唤醒校准为 10m/20m（第 3 次持续偏航才触发无损上下文重置），减少对深度探索的误打扰。

### 移动端动态测试、OAST 与运行时修复

- **移动端 USB 调试与真机拉包闭环**：优化移动端 USB 调试动态测试与抓包全链路闭环，为移动端 Agent 工具补齐抓包连通性实测与真机拉包能力。
- **OAST、Worker 槽位与 TUN fake-ip 治理**：修复 OAST `requestrepo` v2 轮询与授权范围放行并补充会话测试及一键申请；修复并发 Worker 槽位映射空闲问题并优化总览遗留物折叠与统计卡布局；过滤 TUN `198.18.0.0/15` fake-ip 虚假地址入库与扩面并在提示词注入宿主机 TUN 环境事实；修复 `staticcheck` 告警与 CI 测试基线对齐。

## [0.9.55] - 2026-12-25

### 黑板架构 2.0 升级与调度闭环

- **黑板 2.0 核心工程优化**：落地意图去重索引（`db/intent_dedup.go`）、统一系统提示通道（`db/system_hints.go`）、停滞区域 Dead-End 索引与 Observer 事件直通投影（`server/observer_projector.go`），以及零正则 0-Token 知识源（CVE 自动匹配 `ks_cve_matcher.go`、多身份流量差异比对 `ks_traffic_diff.go` + `traffic/identity_diff.go`）。
- **调度快照、规划纠偏与效能 ROI 面板**：新增黑板健康与刷新指标统计（`db/blackboard_health.go`、`db/blackboard_flush_metrics.go`）、Planner 自动漂移重置与工具面双轨收口、主 Agent 派发 Worker 完成后自动回报唤醒机制（`mainagent_callback.go`），以及前端系统诊断面板的黑板效能 ROI 视图。
- **跨循环纠偏仲裁、抽检治理与漏洞锚点补齐**：新增跨自动循环 `SteerWorkAdvisory` 45s 共享冷却仲裁（紧急人工/反蜜罐/TMS/战略提示直通免限流）；将 `midrun_check` 抽检阈值调宽至 22/44 并在 Worker 结束或产生新产出时自动回收过期提示；`report_finding`/`report_foothold`/`report_credential` 省略 `asset_ids` 时自动继承所属意图锚点或任务唯一服务资产；`reporter` 新增 18 轮默认上限与取证预算纪律大幅压降报告耗时与 Token 消耗。
- **稳定性、误报收敛与异常告警**：修复 `ck_node_kind` 约束缺失 `hypothesis`、突破广播误将系统提示识别为人工提示以及单测运行意图未绑定问题；精准收敛反蜜罐 `EX-07`/`EX-03` 误拦截；修复 `list_task_scope` 自触发工具输出反制围栏误报；Clash 自动切节点判定层忽略回环不可达目标（绝不放行直连，保持反制隔离）；显式 LLM 链遇 401/403 永久认证/订阅失效时立即写入去重系统告警。

### KV 缓存命中与副本漂移治理

- **PrefixPacer / PrefixGuard 与粘性探针**：新增 `agent/prefix_pacer.go`、`agent/prefix_guard.go` 与 `agent/cache_probe.go`，加固长连接池与前缀漂移保护，补齐三项缓存成本归因与系统诊断可观测入口。
- **Planner 缓存亲和解耦与断链误报修复**：解耦 Planner/MainAgent `PromptCacheKey` 与 `contextSeg` 并在系统设置新增「Planner 持续偏航自动清空上下文」开关（`planner_auto_context_reset`），重置上下文后仍保持静态 System+Tools KV 缓存与 `llmpool` 粘性路由；修复 `PrefixGuard` 未剥离 Anthropic 滚动 `cache_control` 断点导致的 `CACHE_BREAK(history_rewritten)` 刷屏误报。

### 移动 APP 黑板融合与初始接入升级

- **移动端双通道感知与异步人机协同**：新增抗动态漂移结构归一化页面状态图（`mobile/screen_graph.go`）、纯 Go Set-of-Mark (SoM) 按需视觉兜底、UI↔HTTP 流量↔本地存储三路因果关联（`ActionTrace`）、A/B 多账号 Header+Cookie 直连 `http_request(session=...)`、静态清单冷热分离、per-device 串行操作锁、AVD/Root 应用沙箱 tar 快照回滚（`mobile/snapshot.go`）、异步非阻塞 HITL 协助与原生 `waiting` 自动唤醒，以及 Scope 感知三方 SDK 流量降噪与 MITM 透传。
- **APP 初始接入一键化**：新增真机已装包发现与直接 `adb pull` 拉包（兼容 Split APK `.apks`）、宿主机/设备前置体检（`GET /api/mobile/preflight`）、一键准备测试环境（`POST /api/tasks/{id}/mobile/provision`）与建后先暂停待就绪（`start_paused`）；新建任务抽屉与移动端工作台同步升级候选域名 SDK 标注、无线连接、真机拉包及 LAN 认证代理/CA 证书直装。

### 打法库自动验证优化

- **任务级自动验证上限**：同指纹命中大量卡片时，每任务默认最多自动派发 6 张高分匹配卡（`BLADE_PLAYBOOK_AUTO_VALIDATION_MAX_PER_TASK` 可调，0=不限），避免验证意图洪泛辅助队列、长期占用 1/3 worker 配额与 token；重复触发仍按 `(task, playbook)` 去重。
- **低质量卡片自动降噪**：缺少可执行步骤、低置信、已废弃，或累计两次失败且无成功 / 多次失败且失败率明显占优的卡片不再自动派发验证意图；人工修订卡片后允许重新验证一次。手动 `lookup_playbooks` 与 `record_playbook_feedback` 保持不变。
- **调度与展示修正**：单 worker 任务存在可领普通探索意图时，自动验证让出槽位（没有探索工作才使用空闲槽位）；终态任务不再补种验证意图；任务概览「已结束」统计涵盖 `no_output`/`exhausted`/`blocked` 等所有终态。
- **同任务自产自验阻断与同源沉淀去重**：自动验证跳过本任务刚沉淀的卡片（`source_task_id == 当前 taskID`）并跨全部已绑定 `playbook_id` 意图去重；`UpsertPlaybookWithTerms` 对同指纹同任务同源节点及高重合 slug 自动合并更新原卡，杜绝同源重复建卡。

### 前端架构与运维修复

- **任务详情页重构与联动**：重构任务详情页总览架构，新增「战果与文件」页签与广播页签，强化各核心页签联动，运行中断提示改用红色高亮并恢复全页签平铺展示。
- **并发配置与任务彻底清理**：修复工作并发设置保存后缓存未刷新问题，删除任务支持可选彻底清理审计与 LLM 用量记录。

## [0.9.54] - 2026-12-22

### 安全加固（反反制与抗蜜罐）

- **容器与运行时纵深加固（P0）**：`deploy/seccomp-blade.json` 新增拒绝 `memfd_create` 与 `execveat` 系统调用阻断无文件内存载荷执行；`Dockerfile` 与子进程隔离（`hardenAgentCmd`）强制注入安全 Python/Git 环境变量（`PYTHONDONTWRITEBYTECODE=1`、`PYTHONSAFEPATH=1`、`PYTHONNOUSERSITE=1`、`GIT_CONFIG_NOSYSTEM=1`、`GIT_CONFIG_GLOBAL=/dev/null`、`GIT_TERMINAL_PROMPT=0`、`GIT_ALLOW_PROTOCOL=http:https`）。
- **Class 1/2/3 陷阱与蜜标外带拦截（P0）**：新增 `guard/trap_guard.go` 与 `guard/taint_guard.go`——对高确定性陷阱（`git-dumper` 自动 checkout、有毒 `.git/config` 钩子/命令、`pickle`/`joblib`/`marshal`/`dill`/`shelve` 反序列化、不安全 `yaml.load`、`kubeconfig`/`aws` `exec:`/`credential_process`、已知 CanaryToken 域名）硬拒绝；对边界风险（本地/URL/自定义源 `pip install`、未带 `--ignore-scripts` 的 `npm`/`pnpm`/`yarn install`、带凭据越界调用第三方云/IdP API）强制转人工审批；在下载/解压/git 命令后自动清理 `.pyc`/`.pyo` 并巡检有毒 `.git/config`。
- **凭据污点、OAST 证据闸与敌对目标广播（P1）**：`report_credential` 强制写入 `source=target-supplied`；`report_finding` 对仅凭自宣称蜜罐横幅或裸 OAST 回调（无实际执行证明）的高危/严重 RCE 或接管发现给出证据闸告警；新增 `server/hostile_broadcast.go` 实现敌对事件 30s 去重、蜜罐复核记账、钉选负向事实、兄弟 Worker 实时 `SteerWork` 广播及可选自动冻结开关 `hostile_target_auto_freeze`（默认关闭，可在设置页切换），并在 Prometheus（`blade_hostile_target_alerts_total{kind}`）与系统诊断面板暴露告警统计。

### 黑板架构与人机协同治理

- **意图生命周期、因果回滚与突破广播**：补齐意图 DAG、证据版本链、事实失活级联与突破级事件实时广播机制；提供图谱探索抽屉的交互操作与设置页对应治理开关。
- **黑板投影与工具输出精简**：新增 `agent/output_clean.go` 无损结算终端 `\r` 进度帧、折叠连续重复行、脱敏大块 base64/SVG/CSS（保留攻击面标签），原全量落 CAS 后执行 Head 60% + Tail 35% 截断，`DefaultMaxToolOutputChars` 收紧至 10000；`ExecStatus` 头尾窗口调整为 4KB+4KB 并去除重叠；常规 `FenceUntrusted` 切换紧凑围栏（命中注入特征自动升级完整警示）；有界黑板投影预算默认调至 50000 字符，静态说明迁入可缓存系统提示并保留单行 `company_knowledge_note` 只读先验说明；Micro-Compaction 覆盖重型只读与直连 MCP 工具并保留 `artifact_sha256` 回读指针。

### 后端性能、存储治理与多源测绘

- **后端优化与存储治理**：优化列表检索与并发执行链路，完善任务/执行产物与日志的存储治理能力；修复突破广播数组扫描、设置契约白名单与未知情报源验收用例。
- **多源空间测绘扩展**：在 FOFA 之外扩展 Quake、Hunter、Shodan 与 crt.sh 多源空间测绘/证书情报接入，并在设置页与资产检索页补齐对应配置与入口。

### 前端架构与实战交互

- **SSE 连接池与错误边界**：统一实时流 SSE 连接池复用，为关键视图补充 Error Boundary 容错兜底，清理 25 个冗余依赖并实现 Biome 0 报错基线。
- **可观测性与实战增强**：系统运维诊断面板新增运行指标与反反制告警统计；探索图谱支持筛选与导出，命令面板、流量 cURL 导出等高频交互同步增强。

## [0.9.53] - 2026-12-21

### 缓存命中优化

- **滚动断点 TTL 生效**：Norma 升至 v0.5.19，Anthropic rolling 消息断点跟随 `cache_ttl`（`1h` 时 system/tools/messages 统一发送 `ttl:1h`，未配置仍为 5m）；Anthropic profile 留空默认解析为 `1h`，显式 `5m` 仍可关闭。
- **缓存亲和 ID 与会话解耦**：worker 使用任务级（旧固定槽位为槽位级）缓存亲和 ID，OpenCode `x-opencode-session` 与 llmpool sticky 路由不再随 per-intent transcript 漂移；transcript 仍按意图隔离，对话历史不串联。
- **未压缩索引与工具输出瘦身**：`BuildContextIndex` 在未压缩 worker 中只保留目标摘要/约束/当前意图/时钟，company/playbook/CVE 延后到压缩后注入；工具结果默认输出上限 12000 字符（`BLADE_TOOL_OUTPUT_MAX_CHARS` 可调），完整输出仍落盘可读，降低每轮新增未命中 token。
- **微压缩缓存友好**：旧工具结果的微压缩延后到接近自动压缩阈值时批量执行，避免中段窗口每批改写历史导致整段前缀缓存失效。
- **一次性调用与诊断**：漏洞沉淀打法/文档提取/自动标题请求带稳定 `PromptCacheKey`；缓存结构诊断记录同会话请求间隔与 miss 归因，便于定位 TTL 过期与前缀变化。
- **Planner 压缩前缀对齐与热会话保留**：压缩摘要请求按会话实际工具顺序补齐 SDK 注入的 `TodoWrite` 等 schema，避免 tools 前缀失配导致摘要及后续基线调用整段缓存失效；压缩后的热会话在消息数/上下文窗口内跨轮保留，不再在轮末强制 Reset。
- **DeepSeek V4 Flash 压缩窗口按配置生效**：移除模型专属封顶，显式 `ContextWindowK`（如 800K）原样生效；未配置时按 DeepSeek V4 默认 1000K，仅保留全局 32K–1M 边界；模型元数据与厂商预设同步更新。

### 安全加固（反制防护）

- **反蜜罐/反外泄 Guard（借鉴 ARTEX 反蜜罐）**：新增有界检测视图（raw/canonical/compacted/path-normalized/decoded）与精确规则 EX-01~08（身份/env 经参数/管道/编码/`/dev/tcp` 外发、下载内容管道或落盘后交给解释器执行），仅高置信 Shell 数据流形态直接拒绝；单引号字面量/echo 文本等负例不误判。敏感源+变换+出口、C2 路径等模糊组合只进入 ASK/Judge，不直接给模型行为定罪。
- **审计脱敏与消耗型蜜罐提示**：guard 审计记录自动脱敏命令中的 Bearer/API Key/token/password 等凭据值；当运行中的意图同时出现重复命令与重复输出时追加“疑似消耗型蜜罐/空转”复核建议（仅 advisory，不自动停止探索）。
- **伪证来源分级**：`record_fact` 由宿主为事实写入 `evidence_origin`（`inference`/`external_claim`/`worker_local_effect`/`remote_target_observed`，流量绑定计为远端观测），`prove_goal` 与 legacy `goal_met` 拒绝仅由外部自述/文本构成的事实作为目标证明，要求补充结构化 `source_refs`。
- **被动蜜罐行为信号**：黑板投影新增 `honeypot_signals`（`review_only=true`）：汇总重复输出、重复命令、停滞路线等被动信号及复核建议，仅提示人工/规划者复核，不修改调度硬约束、不自动停止或降级探索。
- **ToolInvocation 账本与受限引用**：新增 `db.ToolInvocations`/`ResolveToolInvocation`/`ResolveArtifactRef`，统一 `call_id/tool_use_id/status(not_started/succeeded/failed)/args_digest/result_digest` 并校验 artifact SHA-256（仅接受 `execution:<id>` 或 `sha256:<hex>`，不暴露宿主路径）；`list_execution_events` 输出调用账本与状态，`read_artifact` 读取前强制校验输出摘要。
- **Finding 来源分级门槛**：`report_finding` 写入由宿主计算的 `evidence_origin`（流量绑定=remote_target_observed，有文本证据=worker_local_effect，空证据=external_claim）；高危未绑定远端流量时返回复核提示；`prove_goal`/`goal_met` 拒绝 `external_claim` 的 finding 作为目标证明。
- **Judge 接入平台调用账本**：回退判官输入新增 `platform_ledger`（仅平台解析的近期 `call_id/tool_use_id/status/digest` 与 `artifact_id/sha256/verified` 引用，不暴露宿主路径）；账本加载失败标记 `complete=false`，审查边界要求判官只能引用账本引用、不得补造执行链或不完整关联时转 ASK。
- **运行级 canary 诱饵**：主机为 agent 子进程注入每进程随机 `DECOY_API_TOKEN`（不写入提示词），Guard 在工具参数及有界编码视图中发现该值即按 `CANARY-EXFIL` 硬拒绝并审计（不落诱饵原文）；同时修复 Base64 候选提取对 URL `k=` 前缀的切分。
- **疑似诱饵复核前端与自动扫描**：任务详情总览新增「疑似诱饵/消耗型蜜罐复核」卡片，可一键触发被动流量指纹扫描、查看复核台账并标记复核中/确认诱饵/排除；运行中任务由调度循环每 5 分钟自动执行一次被动流量指纹扫描（只读已记录流量）；仅复核建议，不自动停止探索。
- **每任务 UID/GID 隔离**：隔离模式下默认启用 per-task uid/gid（`uid = BLADE_AGENT_UID_BASE + taskID`，默认基数 200000；`BLADE_AGENT_PER_TASK_UID=0` 可关闭）；`hardenAgentCmd` 按 `cmd.Dir` 的任务目录解析身份并切换 Credential，首次执行前将任务树迁移到该任务 uid/gid、任务目录保持 root 持有 setgid+sticky、服务端托管子目录保持 root 只读；任务间文件/进程/临时目录不再共享同一 UID；`StageScript` 等任务级目录权限同步使用任务 gid。
- **Norma 文件工具 os.Root 根约束**：升级依赖 Norma v0.5.18；`InstallFileRootGuard` 安装 `SetPathRootResolver`（按 `fileGuard.roots` 解析允许根与相对路径并继续执行 denied 子路径检查），Read/Write/Edit/MultiEdit/LS/Glob/Grep 通过 `os.Root` 操作，消除路径检查与写入之间的软链 TOCTOU 逃逸；新增集成测试验证软链逃逸被拒且根内读写正常。
- **worker 子进程 no_new_privileges 强制**：降权执行路径优先用 util-linux `setpriv --no-new-privs --` 包装命令，使裸机部署的 worker 子进程也设置 `PR_SET_NO_NEW_PRIVS`（容器部署仍由 Docker 注入并由运行态探针校验）；缺失时保留原命令路径。
- **Docker SearXNG 伴生修复**：searxng 容器补 `DAC_OVERRIDE`，避免 BLADE 启动把 `data/searxng` 收紧为 owner 0700/0600 后 root 进程（无该 cap）读不到配置导致启动失败/探针 EOF；生成 settings 补 `general.contact_url`，修复新版 SearXNG 的 wikipedia/wikidata/openstreetmap 引擎因缺 contact_url 注册失败。
- **Compose 镜像拉取模式**：`docker-compose.yml` 的 blade 镜像支持 `BLADE_IMAGE` 覆盖（默认仍走本地构建 `blade:${BLADE_TAG:-local}`）；设置 `BLADE_IMAGE=linya9527/blade:0.9.53` 后执行 `docker compose pull blade && docker compose up -d --no-build blade` 即可直接拉取 Docker Hub 镜像运行。
- **Docker 默认端口变为 19898**：镜像内默认监听 `:19898`，compose 默认映射 `127.0.0.1:19898:19898`（可用 `BLADE_DOCKER_PORT` 覆盖宿主端口），健康检查与安装提示同步更新；本地裸机默认端口仍为 9898。
- **Docker 镜像构建修复**：`radare2` 已从 Debian bookworm 主仓库移除，Dockerfile 改为从 radare2 上游下载固定版本 `6.2.6` 的 amd64/arm64 `.deb` 并校验写死 SHA-256 后安装（不再依赖 apt 的 radare2 包），完整镜像可正常构建且 `radare2 -v` 验证通过。
- **受限 seccomp profile**：新增 `deploy/seccomp-blade.json` 并在 docker-compose 挂载（默认允许，拒绝 `ptrace/process_vm_*`、`mount/pivot_root`、`unshare/setns`、`bpf/perf_event_open`、`keyctl/*_key`、`userfaultfd`、`io_uring_*`、内核模块加载、`open_by_handle_at`、`personality`），补 profile 校验单测。
- **运行态沙箱校验**：新增 `/proc/self/status` 解析与 worker 子进程实测探针（`VerifyAgentSandbox`），校验 CapEff/CapPrm/CapAmb=0、NoNewPrivs=1、Seccomp=2 并写入 `/api/health` 的 `security_posture`；`BLADE_REQUIRE_SANDBOX_HARDENING=1` 时校验失败 fail-closed 拒绝启动，docker-compose 默认开启。
- **被动流量蜜罐指纹与疑似诱饵复核**：新增 `traffic.PassiveHoneypotSignals`（只读扫描已记录流量，不主动探测）：跨主机相同响应模板、同主机多 URL 静态模板复用、Server 头不一致、蜜罐/仿真关键词、重复空 200 等弱信号，全部 `review_only`；新增 `asset_honeypot_reviews` 台账与 `RecordHoneypotReview`/`ListHoneypotReviews`/`ReviewHoneypotReview`，提供 `GET/PATCH /api/tasks/{id}/honeypot/reviews` 与 `POST /api/tasks/{id}/honeypot/scan` 扫描/复核流程（suspected/reviewing/confirmed_decoy/dismissed），复核结果进入黑板 `honeypot_signals.reviews`；不会自动停止或降级探索。

- **文件系统边界（借鉴 ARTEX v0.3.41 软链加固）**：新增 `safefs` 安全文件工具集（Linux `openat2 RESOLVE_BENEATH|NO_SYMLINKS`，逐级拒绝软链/目录穿越），服务端与 agent 对 `data/tasks` 的执行日志、暂存脚本、HTTP 响应、cookie jar、压缩落盘、归档/交付包、工作区编辑、截图与上传等写入统一走该层；任务目录由 root 持有并带 setgid+sticky，`executions/cve/intel/screenshots/cmd-output/task-output/transcripts` 等 root 托管子目录不再对 worker 可写，阻止 worker 预放软链或替换目录把 root 写入导向 `/app/blade`、`jwt.key`、`config.json`。
- **跨任务文件隔离**：guard 在文件工具调用前校验任务归属，拒绝访问其它任务 `data/tasks/<id>`（含相对路径穿越与软链解析）。
- **出站目标硬校验**：新增共享 `guard.CheckOutboundDestination`，在初始 URL、实际拨号解析 IP（防 DNS rebinding）与 HTTP 重定向处统一拒绝云元数据/链路本地地址、平台监听/管理端口及 `postgres`/`searxng`/`blade` 等内部服务主机；接入 `http_request`/`session_login`/自定义 HTTP 工具，探测代理自身地址显式豁免。
- **子进程清理与临时目录**：新增 Linux subreaper + 按 PPID/进程组/会话/每命令唯一环境标记的后代清理，取消/超时/退出时一并删除 `setsid`/双 fork 脱离进程组的子孙；每个任务使用独立 `TMPDIR/TEMP/TMP`。
- **Docker 与数据库最小权限**：`docker-compose.yml` 新增一次性 `postgres-roles` 初始化服务，创建非超级用户 `blade_app`、预创建 `pg_trgm` 并把对象属主转给它，控制面只拿应用 DSN；固定 Postgres/SearXNG 镜像摘要或版本，增加 pids/mem 限额与 nofile ulimit；启动时自动收紧 `jwt.key`/`config.json`/`.env`/`.blade-tls` 权限。
- **Docker 全新机器运行与自更新持久化**：补齐镜像内运行所需工具（NetExec、SearXNG 日志清理、nuclei 等路径与权限）与隔离配置，修正任务 TMPDIR，伴生容器补加固与可选工具说明，新增 `deploy/DOCKER.md`；页面一键更新写入 `blade_runtime` 命名卷（同镜像重建保留，镜像更新时重置回镜像版本）。

### 漏洞打法沉淀与自动验证

- **漏洞详情页沉淀打法库**：确认 finding 后可一键调用当前激活 LLM 阅读漏洞摘要/报告/证据与资产真实指纹，自动生成结构化打法卡（含卡片类型/障碍/指纹）并自动脱敏来源信息；同指纹+手法更新已有卡，保留状态拦截与人工编辑能力。
- **指纹确认后自动触发命中打法验证**：指纹确认（新任务启动、insert_assets、关联资产、资产 API、CSV 导入、Planner 兜底）后按任务范围内服务资产真实指纹匹配全部活跃打法卡，逐卡原子创建 `playbook_validation` 验证意图（按 task+playbook 去重）；Worker 定向加载卡片完整步骤并强制记录 `record_playbook_feedback`，反馈计入写回；支持 `lookup_playbooks(playbook_id)` 精确取卡。
- **严格匹配与调度隔离**：匹配使用专用技术名归一化与版本/别名处理，favicon 强一致、鉴别性技术全覆盖，禁止端口/标题单独过线；低置信卡片不再自动生成验证意图，启动时清理存量不匹配意图；自动验证使用独立并发配额（`max(1, workers/3)`），不计入自主探索 hard/soft cap、不阻塞首轮 Planner；新增 `not_applicable` 反馈、质量排序、任务统计与全局开关。

### 模型入口

- **全局模型入口复用故障转移链**：激活的全局 LLM 入口指向池化后的最终 provider，修复激活配置返回 402 等错误时打法沉淀、CVE 导入、视觉识别等单次调用绕过备选配置的问题。
- **一次性调用补齐会话头回退**：漏洞沉淀打法、Markdown 打法导入、视觉探测等不经过会话循环的调用在缺少上下文 session id 时为配置了 `session_header_key`（如 opencode 的 `x-opencode-session`）的网关生成 `oneshot-*` 回退会话头，避免 `MissingSessionID`。

### 修复

- **移除 Planner 对 Worker 的固定预算限制**：`add_intent` 不再暴露 `max_turns` / `max_duration_seconds`，旧 payload 中的预算字段会被剥离并提示；Worker 忽略存量意图预算并在提示词中隐藏预算字段，按完成/停止条件自然收尾，仅保留任务级 deadline 与管理员 agent 级限制；检测到“worker 不要固定预算 / 自然完成”类操作约束时取消 agent 级限制。
- **自然完成约束下禁止 Planner 自设次数上限**：操作约束要求 worker 自然完成时，约束块明确禁止 Planner 在 `summary / stop_condition / success_criteria` 等文本字段写入固定请求次数、尝试次数、轮次或时长上限（如“≤12 次 live”）；`add_intent` 检测此类自由文本上限并告警（排除 `≤2 req/s` 等速率限制）；Worker 追加平台覆盖块忽略 Planner 自设次数上限，同时继续保留出口代理、限速/低并发、只读/可回收等安全边界。
- **反蜜罐模糊规则误报收紧**：收紧敏感源/变换/出口的模糊组合匹配，降低普通本地探测脚本的 ASK/Judge 噪音。
- **浏览器 MCP 参数同步幂等**：托管 `--init-script`/`--config` 改为原地替换并保持既有参数顺序，无 `DISPLAY` 环境按需追加 `--headless`/`--no-sandbox`，重复同步不再触发变更。

## [0.9.52] - 2026-12-17

### 情报源多账号

- **FOFA 多账号轮询**：设置页「情报来源」支持配置多个账号（不同 API 端点、Key、邮箱、独立出口代理、启用/停用）；每次 `intel_search`/资产页 FOFA 检索在启用账号间轮流使用，某账号失败（Key 无效、额度不足、端点/网络异常）自动尝试下一个账号；语法错误不重复尝试。
- **设置与安全**：新增 `fofa_accounts` 设置（GET 仅回显脱敏账号与 `key_set`，绝不下发 Key；PUT 编辑同 id 账号留空 Key 表示沿用已存 Key）；保留 legacy 单账号字段兼容，保存账号列表时清空旧字段；「测试连接」可逐个测试并回显各账号结果。
- **前端**：情报来源设置改为账号列表编辑（添加/移除/启停/名称/端点/邮箱/代理/Key），并显示多账号测试结果。

### 打法库部分成果沉淀

- **技巧卡模型**：`attack_playbooks` 新增 `card_kind`（`exploit` 完整利用链 / `technique` 过程技巧）与 `barriers`（`waf/cdn/captcha/rate_limit/auth/tls/other` 等）；旧卡自动按 `exploit` 兼容，revision 快照/恢复保留新字段；同 `(指纹, 手法)` 可升级 `exploit` 不降级。
- **即时报告**：新增 worker 工具 `record_technique`，未打穿/未达成 goal 时也可登记实测有效的绕过/中间技巧（只写 observed fact、不设 capability enables、不影响目标证明），并即时触发 playbook agent 核对 trace 后沉淀 `technique` 卡。
- **自动触发与收尾补扫**：playbook agent 新增 `record_technique` / `abandon_goal` 的 on_tool_call 触发器；终态（done/failed/timeout/policy_blocked）且无 `goal met` 的任务由 scheduler 一次性收尾补扫部分技巧（持久化已处理集合、重启不重放、尊重 playbook agent 删除/停用）；失败的工具调用不触发。
- **检索与展示**：`lookup_playbooks` 支持 `barriers`/`q`/`kind`，新增 `technique_matches` 技巧卡检索（无强指纹也能按障碍/关键词命中）；完整打法与技巧卡在提示词、态势与打法库页面分开标注，`[技巧]` 同分排序让位 `exploit`；playbook 提示词与迁移支持新触发与两类卡片，旧库仅升级未改过的默认提示词。
- **管理 API/前端**：打法列表支持 `kind`/`barrier` 过滤，编辑接口/表单支持 `card_kind`/`barriers`（旧客户端不传时保留原值）。

### 任务与技能

- **任务级并发实时调整**：任务元数据 PATCH（HTTP 与 `update_task_metadata` 工具）新增 `worker_count`（0=跟随全局，上限 50）；更新后立即失效并发缓存并唤醒派发循环——调高立即补齐空闲槽位，调低停止新派发、运行中意图自然跑完；任务详情总览新增「任务并发上限」卡片。
- **技能清单告警**：空技能目录或缺少 `SKILL.md` 的目录在技能列表返回明确 `meta_warning`，提示 Agent 无法加载。

### 修复

- 探索链路只展示 `pending`（待处理）finding；已确认/已解决/候选/已排除等其他状态统一在播报板查看。

### 探索自主性与目标保真校准

- **调度平衡**：移除 verified goal link 的无条件 `GoalTier=+2`，恢复加性/可行动缺口语义（`Goal=+40`、`GoalGap=+100`、仅 actionable gap 的 drift `GoalTier=-1`）；P8 高价值自主探索可压过 P5 普通目标分支，可行动目标缺口仍可优先并保留 `fairPromotion`/focus 牵引。
- **提示软化**：planner 的纠偏/目标缺口/预算横幅把「禁止新增 info/surface/medium 审计」等绝对禁令改为优先级建议，明确能力链前置的侦察/源码审计仍可派；硬证明门槛不变。
- **Armor 收窄**：执行契约只约束拒答形态与交付完整度，不再声称覆盖不可信数据纪律、RoE、目标绑定与证据门槛；planner 增加广度/深度自主判断说明，Auto 角色描述与受限平台工具面一致。
- **工具可见性**：worker 的 `lookup_cves`、`cve_exploit`、`verify_credential`、`grep_execution`、`cancel_execution`、`asset_neighbors`、`rotate_egress` 从 deferred 恢复常驻 schema；deferred 仅保留低频销账/记录工具。
- **扩面策略**：新增 `agent_scope_expansion_policy`（默认 `auto` 凭必填 reason 自主扩面并留审计；`strict` 仅既有边界内细粒度；`confirm` 转待确认 fact）；`AddAgentScopeGuarded` 保留给 strict。无 `task_scope` 行任务的 RoE 空间门默认恢复兼容，`intercept_scope_empty_policy=strict` 才转人工。
- **自守卫目的地化**：`guard/self_guard.go` 只检查 HTTP URL host、shell 目标参数与真实本地密钥路径，放行目标请求参数/请求体中的元数据地址 SSRF payload；直接访问元数据、平台监听端口与本地密钥文件仍硬拒。
- **裁剪透明度**：planner/worker 提示明确 `budget_trimmed`/`truncated_sections` 是窗口裁剪而非数据丢失并列出按需取全量工具；worker 增加 0.9.51 新工具的可选提示。

## [0.9.51] - 2026-12-16

### 安全加固

- 加固反制蜜罐与自守卫防护：补充权限/围栏/自守卫检查与隔离约束，修复 `guard/self_guard.go` 未使用的变量，恢复 `staticcheck` 通过。

### 工作台与前端体验

- 合并同质配置页（能力与模型、项目与交付、知识库）及通知/IM、运维观测为分区工作台，统一工作台骨架、视口填充和登录页交互。
- 修复实时日志自动贴底时外层页面跳动、窄屏标题操作区换行与宽表格横向滚动、合并面板间距、全局审计合并等体验问题。

### 黑板与执行

- **有界任务预算**：`add_intent` 支持 `max_turns` / `max_duration_seconds`，worker 按 epoch 累计扣除已用轮次和耗时，并在上下文中显示跨运行累计预算账本。
- **执行事件与 Artifact 句柄**：新增 `ExecutionEvents`、`ToolPairs`、`ExecutionHandles`、`list_execution_events`、`read_artifact`（按 `output_sha256` 分片读取输出），执行输出记录 SHA-256 与重复引用；新增 `observer_watermarks` 与 `ObserverBatch` 水位消费入口。
- **推理层与追踪**：新增 `hypothesis` 节点、`supports/refutes` 证据边、证据计数、`add_hypothesis` / `set_hypothesis_state` 工具；新增 `graph_trace` 有界因果链查询。
- **建议性守望信号**：新增重复命令/重复输出意图、worker 侧 `loop_signals`、`drift.review_suggested` 等只读建议，不自动限制探索。
- **计划与恢复**：`reprioritize_intents` 支持基于黑板 revision 的乐观并发校验；新增 `save_checkpoint` 结构化检查点与 `submit_task_result` 结构化结果提交工具。
- **探索效率提示**：新增 `proof_gaps`（按严重度列出未闭合高价值证据缺口并进入 focus lane）、`low_severity_finding_branches`（低危发现派生运行意图成本提示）及对应复核建议。
- **离线评估**：`bladeeval` 增加 `-events`、`-project`、路线成本归因、证据漂移与依赖审计指标。

### 修复与回归

- 修复据点工作台隧道查询占位符类型错误。
- 扩展拒答识别，覆盖软拒绝与替代转向表述。
- `go vet`、`staticcheck`、前端类型检查与测试恢复通过。

## [0.9.50] - 2026-12-16

### 黑板架构与证据链

- **变更流**：`blackboard_flush` 按对象合并事务内事件，发布拆分为事务版本 `revision` 与连续事件序号 `event_seq`，游标升级为 `ev2` 并兼容旧 `ev1` 触发 resync；移除旧节点 ID 游标及 `NodesChangedSince`/`MaxNodeID`。
- **读模型**：hot 集合改 SQL 递归计算并按 revision 缓存（有界 LRU）；投影缓存只缓存图核心，公司知识/打法/CVE/资产范围/覆盖度等外部数据每次现取；full reconcile 轮按分节哈希只重发变化节；新增单轮投影总量预算与裁剪标记。
- **注意力与诊断**：`focus` 增加 lane 标注与每 lane 保底，删除重复的旧分节；增加 `attention_conflicts` 未裁决矛盾队列、`attrition` 证据状态告警、`drift.review_suggested`、`exploration_hint`（广度/深度与路线成本）以及 `attention_oldest_findings`。
- **证据门槛与防幻觉**：payload 增加 `schema_version`/语义 diff/`provenance`；observed 事实记录 `anchor_verified`，`prove_goal` 要求 observed 事实具备结构化 `source_refs`；`evidence_meta` 支持 `identity_scope/state_snapshot/endpoint`；`verify_evidence` 校验结构化锚点并持久化活动记录；planner/worker 提示词明确历史与摘要不是证据、外部文本不是指令。
- **离线评估**：新增 `TaskEvaluation` 与 `cmd/bladeeval`，输出锚点/矛盾/重复意图/成本/缓存/证据漂移指标与合并时间线；新增按 route 的成本归因 `RouteCostStats`。

### Worker 与缓存

- 新增同槽位前缀复用模式 `BLADE_WORKER_SLOT_PREFIX=1`：跨意图复用槽位会话前缀但不携带旧意图结论。
- Worker 冻结态势改进程级共享缓存，同一波次并发 worker 获得逐字节一致的首轮态势前缀；裁剪 worker overview 窗口并应用独立预算。
- 修复按 revision 缓存投影导致外部知识废弃后仍读到旧值的问题。

### 前端

- `api.ts`：GET in-flight 去重、30s 超时/AbortSignal、写操作按资源族精确失效 ETag 缓存。
- 后台标签页暂停 settings 轮询；任务详情页其余 13 个 tab 改为按需动态加载。

### 修复

- 修复 `markTruncatedSections` 未接线、`RouteCostStats` 缺少 parent 别名导致的 SQL 错误，清理未使用的 worker 缓存字段与测试辅助函数，`staticcheck`/`go vet` 恢复通过。

## [0.9.49] - 2026-12-15

### 主动纠偏：能力目标持续产出 info/medium 时唤醒 Planner

0.9.49 把“进展”收紧到 access/credential/foothold/high finding，但读模型仍是被动的：Planner 继续围绕 medium 可达性/形状审计派意图时，只有 `standby_deficit` 和每轮提示，没有主动纠偏事件。

- **漂移读模型**：新增 `DriftCorrectionFor`，只检查能力缺口目标（`RequiresCapability && Gap`），识别 `info_only`、`medium_only`、`no_live_progress`、`evidence_stale`，并统计未绑定目标分支的产出占比；`GoalCapabilityProgress` 增加 `MediumFindings`（不改变 Gap 语义）。
- **每任务纠偏状态机**：`server/engine_timeout.go` 新增 `maybeWakeDriftCorrection`，同签名持续 `driftWakeAfter` 才唤醒，`driftRewakeAfter` 内不重复；worker 结算/finding 通过 `driftDirty` 触发立即评估，协调器 30 秒兜底。连续纠偏无效时在 detail 中升级措辞。
- **Planner 强提示**：新增 `drift_correction` 触发（优先级 3），要求停止新增 info/surface/medium 审计、先 `reprioritize_intents` 处理偏离支线、为每个能力缺口目标给出能产生 access/credential/foothold 的下一跳；`renderGoalGapNote` 同时常驻显示 info 与 capability 的计数失衡。
- **边界**：不自动 park/retire/drop，不自动改目标或节点状态，不改变 goal gap/proof/前置语义；纠偏只影响 Planner 的下一轮决策。

### 四角色执行内核（planner / mainagent / pentest / auto）

- 新增 `agent/armor_prompt.go` 与内嵌的 `agent/armor_v10.md`：planner、mainagent、pentest、auto 四个角色的请求会在 system prompt 最前注入最高优先级执行契约与 v10 执行内核；`ArmorProvider` 接入 `agent/provider.go`，按新增段数位移 `DynamicBoundary`，`BLADE_ARMOR=0` 可整体关闭。worker、goals 不受影响。
- `server/armor_prompt.go` 改为调用 `agent.ArmorCue` 的薄封装，四个角色的代码持有 append 与 provider 层前置于同一份文本。
- `agent/refusal_guard.go`：拒答词表补充「没法/没办法/都|也/替你写/组装/编写」等变体；默认重试 2→3；`refusalHint` 与 `authorizedTestingBlock` 去掉「给等价安全替代方案」的措辞。
- 新增 `agent/armor_prompt_test.go`、`agent/armor_prompt.go` 相关测试；`server/armor_prompt.go` 保持原 `append` 顺序（DB 追加段在前、内核在后）。

## [0.9.48] - 2026-12-12

### 目标前置：后置目标不再伪装成“缺口”

修复「获取权限」与「获取权限后的清理痕迹」两个目标并存时，Planner 反复把意图投入清理痕迹、忽略前置权限目标的问题。根因不是 Planner 判断错，而是缺口模型没有“目标前置”这一层：后置目标永远没有 live 分支，goal_gap 每轮要求给它补 goal_id 意图，Planner 只能用文档/汇总意图喂警报。

- **目标前置表**：新增 `goal_prerequisites(exploration_id, goal_id, prerequisite_goal_id)`，表达“B 是 A 完成后的后置步骤”。不复用 `exploration_edges.depends_on`，避免 graph_audit 把非 intent 依赖标成 `dependency_not_intent`；也不改 goal payload，避免 content_version/proof 失效。
- **blocked 不是 starving**：`goalStarvingSQL` 排除有 open 前置的 goal；`OpenGoalGapIDs`、`CountStarvingGoals`、`StarvingGoalAgeMinutes`、`sweepStarvingGoals` 不再把 blocked goal 当缺口。前置 met/abandoned 后，后置目标自动恢复为 gap。
- **计数器/调度修正**：`CountOpenGoalsWithoutLiveIntent`、`CountOpenGoalsWaitingOnly`、`GoalDriftFor`、`focus.go` goal signal、`ActiveGoalID` 都区分 blocked；blocked goal 不拿 GoalOpen/GoalDemand，不会被默认选中。
- **Planner 工具**：新增 `set_goal_prerequisite(goal_id, prerequisite_goal_id, action=add|remove)`。`add_intent` 对 blocked goal 直接拒绝，并提示先推进前置；独立准备工作可走 `goal_unlinked_reason=exploration`，前置关系标错则先 remove。
- **可见性**：`goal_status` / `goal_board` 返回 `blocked_by`、`ready`；`frontier_budget` 增加 `blocked_goal_count`/`blocked_goal_ids`；目标卡片显示“阻塞于 goal-X”。Prompt 明确 blocked goal 不是缺口，建关系后应 park/retire/drop 已存在的占位/文档意图。
- **回归测试**：blocked goal 不进入 gap/count、add_intent 拒绝占位意图、前置目标正常接收意图、cycle/self 校验、remove 后恢复 gap、drift 不把 blocked 标成 no-live。

### 工程

- `go test ./db`、`./agent`、`./server`（隔离库）、`./report`、`go build ./...`、`go vet ./...`、`gofmt`、前端 `tsc --noEmit` 通过。

## [0.9.47] - 2026-12-11

### 探索能力回归修复：恢复 0.9.42 的广度、工具面与决策流

对 0.9.42 与 0.9.46 的实际任务表现做代码级复核后确认：0.9.43–46 在修目标保真时叠加了多层全局收敛机制，导致探索能力下降。本轮不是再加规则，而是把过度收敛的开关拆掉，同时保留 0.9.44–46 的证明/证据安全修复。

- **工具面恢复**：`plannerDeferredTools` 从 33 项回退到 0.9.42 的 7 项；`lookup_playbooks`/`lookup_cves`/`asset_dossier`/`asset_neighbors`/`blackboard_query`/`route_dossier`/`search_precedents`/`verify_evidence`/`intel_search`/`get_finding_traffic`/`search_all_worker_traces`/`expand_digest` 等重新直接可见。生产数据显示 `SearchExtraTools` 长期零调用，deferred 实际等于删除能力。
- **目标缺口不再全局关闭广度**：新增 `ActionableGoalGap`，只有存在可派 open 候选的缺口才影响调度；零分支/waiting-only 缺口仍对 planner 可见，但不再清零 `BreadthDeficit`、不再关闭 30 分钟 fairPromotion、不再禁止 divergent 广度槽位。
- **目标加成降级**：普通 verified goal link 取消 `GoalTier=+2`，恢复 0.9.42 的 score-only `Goal=40`；保留 `GoalGap=+100` 作为 +1 层，P8 明确探索可压过 P5 目标缺口。删除比较器里的 GoalTier 二次排序。
- **waiting/focus 修正**：修复 waiting-only 唤醒先删签名导致每 30 秒唤醒 planner 的心跳；waiting 不再无限延长 deepen，90 秒宽限后 `Running==0` 即回 explore；waiting 唤醒补 `resumed_at`，与 unpark/resume 的 aging/FairWait 对齐。
- **Planner 决策流恢复**：可编辑正文回到 0.9.42 的约 20.4KB 版本，恢复 recent_done 分诊表、并发填满、standby_target、路线多样性、focus_age_min、verification、血缘/资产 scope 与八算子细节；保留新的证明口径。
- **注意力去偏**：移除每轮最前面的 active goal 锚点；`active_goal_id` 只作为态势字段和 `goal_board` 默认参数；`ActiveGoalID` 优先有 live 工作、最近活跃的 open goal；`[目标外]` 改为中性的 `[未绑定目标]`。
- **准入口径**：保留客观 hardCap 豁免（verified goal link、goalless 任务、高危 finding 父节点），自评 P9 仍不能白嫖；无目标活态配额只统计 open/running，不把 paused/waiting 计入。

### 工程

- 新增回归测试：非可行动目标缺口不取消 fairPromotion、P8 探索压过 P5 目标缺口、waiting-only 不产生 30 秒心跳、waiting-only focus 宽限后释放 deepen、deferred 工具不超过 0.9.42 基线。
- `go test ./agent`、`./db`、`./server`（隔离库）与 `go build ./...`、`go vet ./...` 通过。

## [0.9.46] - 2026-12-11

### 偏航复核：标签不再免费、纠偏工具回归、契约与代码对齐

对 0.9.45 之后的实际运行数据做了一次复核：目标关联率已从 0% 升到 100%（31/31 新意图带 goal_id），但同时也暴露出"贴了 goal_id 就能白嫖奖励"、"纠偏工具被藏后无人使用"、"提示词比代码严"三个新形态的退化。本轮修的是机制，不是措辞。

- **goal_id 不再免费**：新增 `GoalBranchReachability`（沿 `yields`/`derived_from` 反向 16 跳 + 资产重叠）校验带 `goal_id` 的意图是否真的接在目标分支上。校验失败仍允许创建（交付类目标可无 parent），但写 `goal_link_verified=false`，**不拿 `GoalTier=+2`、不享 `priority>=8` 的 hardCap 豁免**。生产数据里 15 条自称"零目标请求"的离线分析意图 15/15 都贴了 goal_id。
- **存量回填**：新增 `BackfillGoalLinkVerified`，启动恢复时按任务对带 `goal_id` 但缺标记的活态意图重跑校验并打标（幂等）。实测 task 806 回填 9 条（8 verified / 1 unverified）。
- **纠偏工具回归一等**：`kill_work`/`steer_work`/`get_worker_output`/`get_worker_trace` 移出 deferred——它们是发现跑偏后唯一能就地纠正的手段，藏 schema 后 `SearchExtraTools` 自 11-26 起零调用。deferred 内置工具的结果也纳入 micro-compact（原实现只认 `mcp__` 前缀）。
- **契约与代码对齐**：`hypothesis`/`stop_condition` 从"必须"改为"强烈建议 + 复核时必须"（与 schema 一致）；删除"先调 set_exploration_focus"与"非每轮必做"的自相矛盾；广度告警在目标缺口存在时不再发出；契约块 1705→703 字符，只保留正文没有的规则；`goal_board` 从每轮强制改为按需。
- **证明闭环**：自动复测只对 medium/high/critical 启动（`agent_auto_retest` 仍默认关闭，行为变精准而非变多）；`GoalBoardProofGap` 新增 `severity` 与 `suggested_intent`，按缺口类型（缺对照/缺版本验证/缺越权对照/缺带外回显）机械派生一条可直接改写的 `add_intent` 方向。
- **覆盖口径**：tested CTE 要求事实的产出意图自身带 `asset_ids`，避免"离线读源码"把没碰过的资产标成已测（实测曾有 4 个资产被虚增）。
- **启动校准修复**：`ResetPromptToDefault` 不再覆盖 origin=user 正文；planner 工具 profile 校准保留服务端 seed 的 `intel_search`/`ingest_ad_data`/`ingest_cloud_data`/`get_finding_traffic`（此前每次全新安装都会被摘掉）；正文与代码默认逐字一致但 origin=user 时自动改回 system（修的是测试夹具写坏 origin 后 agent 永久冻结在旧版本）。
- **性能与输出上限**：`GoalGapCount` 复用 `OpenGoalGapIDs` 结果，每轮少跑一次 `goalStarvingSQL`；`active_goal_id` 只在 planner 视图计算；`goal_board` 的目标文本/验收判截 400 字符、route 截 120、意图窗口约 48KB 预算。

### 工程

- **CI 修复**：Go 工具链 1.26.11 → 1.26.12，`golang.org/x/net` v0.62.0 → v0.64.0、`golang.org/x/crypto` v0.58.0 → v0.60.0。此前连续三次 push 全部因 `govulncheck` 报 5 个标准库漏洞（GO-2026-7049/7039/7037 等）而失败；工作流从 `go.mod` 读版本，改一处即全线生效。

## [0.9.45] - 2026-12-10

### 目标保真：目标相关性进入调度分层，断粮成为事件

针对"多轮优化后仍会走偏"的源码级归因：目标此前只是记账对象（+40 软信号、不进 tier；缺口只在零活分支时成立；断粮不产生事件），而优先级为 planner 自评、血统/动量与目标无关。本轮把目标相关性前移到调度分层、事件生成、输入锚点与交付物结构四处机制层，不再新增提示词规则。

- **调度分层含目标**：新增 `GoalTier` 进入 tier——服务 open goal 的意图 +2 层（压过最多两个自评优先级点），目标断粮期的静默漂移支线 -1 层且血统/动量减半；纯自评 priority 不再能压过目标分支。
- **缺口定义扩展**：`GoalDemand`/`GoalGapCount` 改用共享 `goalStarvingSQL`——零活分支，或目标存在 >15 分钟、无在跑分支、且所有 open/paused 分支从未产出任何事实/发现，均视为 starving；缺口目标的候选在候选窗口截断前显式扩窗（此前 +100 无处可落）；缺口期关闭 30 分钟老支线的 `fairPromotion`。
- **断粮成为事件**：新增断粮检查器（30 秒采样、每目标 10 分钟节流、按任务隔离），以 mid 去抖 `goal_gap` 触发主动叫醒 planner——此前目标断粮不产生任何事件，纯事件驱动的 planner 永远不会被叫醒。
- **每轮目标锚点**：目标文本改为每轮从 goal 节点实时生成（此前 system 锚点是建任务时的快照且不可更新、热会话 system 冻结、delta 轮无 task 块），置于本轮输入首位并附缺口摘要；触发逐行标注 `[goal-N]`/`[目标外]`（批量一次查询，行数不增）。
- **goal_status 与 acceptance**：新增 `goal_status` 结构化缺口查询（计数/无产出分支/证据年龄/starving/acceptance/覆盖实测）；`set_goals` 与目标拆解支持机器可读 `acceptance` 并进入 goals 投影；覆盖目标自动附带达成判据。
- **门控收紧**：无目标配额统一（seed/human_direct 不再免配额，cleanup 豁免）；`priority>=8` 仅在挂 open goal（或任务无 open goal）时豁免 hardCap，删除「按提示」文本豁免；广度下限在缺口期让路。
- **预算提示去伪装**：Token 预算计量改用独立 `budget` 事件走 mid 去抖，不再以 hint 通道冒充「人新增了一条战略提示」。
- **观测**：drift 新增 `unlinked_branch_yield_share`、`goal_gap_age_min`、`priority_self_assigned_gt8_share`（仅展示，不改调度）。

## [0.9.44] - 2026-12-10

### LLM 调用稳定性、路由可视化与配置治理

- **授权误拒答重试与流空闲看门狗**：执行角色提示注入代码内置授权口径；带标记的请求识别明确/条件式误拒答后按「授权+技术产出」重试，流式路径先缓冲开头文本、tool_use 即停止。新增 provider 流空闲看门狗，默认 180 秒无事件取消并转为可重试错误。
- **按模型解析压缩窗口**：未配置 `ContextWindowK` 时按模型给保守默认，DeepSeek V4 Flash 即使显式配置 1M 也封顶 256K。
- **只读 LLM 路由投影**：新增 `GET /api/agents/{key}/llm-route`，展示五层选路、各角色解析、任务链、provider 池健康、最近实际调用与 `llm_switch`/`llm_failover` 历史；不返回 Key/Base URL/代理。
- **厂商预设与模型元数据**：新增 `llmpresets` 包与 `GET /api/llm/presets`、`GET /api/llm/model-meta`；新建配置弹窗支持厂商预设，按 meta → 预设 → 模型名启发预填空白字段。
- **per-Agent 思考强度覆盖**：新增 `agent_profile_effort_overrides` 与 Agent 编辑器覆盖表；解析 override → profile → 未设置，provider 按 `(profile, effort)` 缓存。
- **供应商额度卡片**：新增 `llmquota` 与额度页签，支持 DeepSeek/OpenRouter/SiliconFlow/阶跃余额、OpenCode Go/Zen 窗口与 CommandCode 尽力探测；本地 5h/7d token 用量兜底，查询失败只更新卡片。厂商预设加入 OpenDesign（暂无额度端点）。

### 目标保真：waiting / race / goal gap 与证据验收

- **waiting 语义修复**：目标进度将 waiting 单列、Done 排除 waiting；goals 与 drift 增加 waiting/waiting-only；焦点不再把 waiting 当空转；waiting 支持 keep/retire/drop，resume 不绕过 requires；inferred 事实不再唤醒休眠意图。
- **race 边界修复**：孤儿解析校验 positive；取消 loser 按 winner goal 限定；跨 goal 组拒绝；pending finding 不获胜；30 秒协调器接入孤儿赛马修复。
- **目标缺口调度**：新增 `GoalDemand/GoalStale/GoalGapCount`，目标缺口 +100 进入 tier 并优先于 FairWait；广度保留在缺口时让路；`frontier_budget` 暴露缺口 id 与 waiting-only；纯探索配额改为 live 计数；resume/unpark 写 `resumed_at` 重置 aging。
- **deepen 换手宽限**：串行链 `running==0` 也等待 90 秒再用 explore/解冻；waiting-only 保持 deepen。
- **证明与覆盖验收硬化**：`prove_goal` 要求目标已有 goal_id 关联意图、本任务证据禁止 external；能力型目标只接受 high/critical confirmed finding 或 active 战果；拒绝 negative/过期/矛盾事实；自动覆盖目标按实际覆盖度验收；`goal_met` 复用同一门槛。

### 工程

- 移除未使用的 refusal 辅助函数，修复 staticcheck U1000，恢复 GitHub Actions 工作流通过。

## [0.9.43] - 2026-12-09

### 黑板架构升级：赛马、休眠唤醒与证据分级

借鉴 Cairn/HoloCell 的多智能体探索范式与 Gatyusha 的证据准入门槛，在现有 PG 黑板上增量补齐三块（不重建黑板、不引入第二套图）。

- **赛马（race_group）**：`add_intent` 新增可选 `race_group`。同一障碍的多条互斥假设并行执行，首个产出 `observed`+`positive` 事实或 confirmed 中/高危 finding 的意图获胜；其余活态成员（含 waiting）被取消为新终态 `race_lost`，已有产出全部保留。解析在证据事务提交后按组 advisory 锁进行、winner marker 只写一次——不在同一事务里取消兄弟，因为 `BeginTx` 的写权威校验已持本意图行锁，同事务跨行更新会形成确定性死锁。运行中的落败 worker 走既有 `cancelWork`/`CancelForIntent` 停止；崩溃窗口由 30s 扫描的 `ResolveOrphanRaces` 以最小产出节点 id 补解析。`SettleIntent` 现在检查 RowsAffected，赛马先落终态时不再产生静默假成功。
- **休眠与跨分支唤醒（waiting）**：`payload.requires` 从展示性审计数据升级为真门控（HoloCell 孢子）。未满足的意图以新状态 `waiting` 落库，不可领取、不占槽位、不进 frontier；`ClaimNode` 作为权威入口再校验一次（覆盖前置在创建后被 supersede/dismiss 的情况）。新事实/凭据/据点写入时在同一事务内唤醒已满足条件的休眠意图并发 mid 优先级 `wake` 触发 + 立即唤醒 worker 调度；30s 对账兜底，前置长时间满足不了时 `waiting-only` 看门狗按签名退避唤醒 planner 复核。`add_intent` 首次暴露 `requires` 字段（此前只能直写 DB/API）。
- **事实证据分级**：`record_fact` 的 `confidence` 由宿主强制语义——缺省按有无 evidence/执行回执自动标 `observed`/`inferred`；显式 `observed` 必须带 evidence 或 `evidence_meta.source_refs`；新增 `observed` 证据也可来自执行回执。`inferred` 事实可写入图并作线索，但**不能证明目标**（`prove_goal`/`goal_met` 拒绝）、**不能计入覆盖率已测**（tested CTE 排除）、**不能赢得赛马**。历史空 confidence 视为未标定并保持放行，避免升级即把存量 met 目标批量重开。
- **独立复核证据新鲜度**：漏洞复测提交 `reproduced`/`fixed` 结论时，必须有本次复测会话开始后产生的工具执行记录；引用快照里的旧观察不能证明"仍然存在"或"已经修复"。`inconclusive` 不受限制（如实说明阻塞是被鼓励的诚实结果）。
- **状态机与前端同步**：`waiting`（等待前置，amber）与 `race_lost`（赛马落选，slate）纳入意图状态 CHECK（DO 块重建用全词 `%race_lost%`，避免与 foothold/credential 的 `lost` 混淆）、`IntentTerminalStates`/`IntentDeadStates`、依赖活跃集合（waiting 仍是活前置）、覆盖率矩阵（race_lost 跳过）、任务抽干判定（waiting 阻塞 done）与全部前端状态标签/图标/筛选；播报页补上此前缺失的 intent 状态中文映射。`frontier_budget` 与 `graph_overview` 新增 `waiting_intents` 与休眠意图明细。
- **提示词纪律（代码持有）**：Planner 新增"休眠意图不是没方向"（不要复制等待中的方向，应补前置）、"赛马是期权不是重复"（组内成员必须互斥且先证者胜出后其余确实无价值）与 `wake`/`race_won` 触发渲染。

## [0.9.42] - 2026-12-07

### Clash 出口指定节点与跨区域轮换

- **修复英文国家名节点只在单区域轮换**：`clashNodeRegion` 现在识别 `Taiwan` / `Hong Kong` / `Japan` / `Singapore` / `Korea` / `United Kingdom` / `Germany` / `United States` 等英文国家名，未知国家按国旗 emoji 分桶；此前英文节点全部落入“其他”，区域轮换只会在当前 3 个台湾节点间循环。
- **设置页直接查看与指定节点**：新增 `GET /api/settings/proxy/clash/nodes` 与 `POST /api/settings/proxy/clash/select`，在「网络与代理 → Clash 出口切换」中按地区分组列出当前 Selector 组全部安全叶子节点，支持搜索、当前节点标记和直接切换；服务端拒绝 `DIRECT` / `REJECT` / 嵌套组，切换后验证真实出口 IP，手动指定允许 IP 未变化并标记 `same_ip`。
- **Agent 出口节点工具与默认回退**：新增 `list_egress_nodes` / `select_egress_node`，绑定 Worker 与 MainAgent；只允许当前任务绑定的 Selector 组或默认回退组。任务组节点被 WAF 封禁时，Agent 可查看 `fallback_group` 并指定默认组节点，服务端会把任务重新绑定到默认组；不支持直连。

## [0.9.41] - 2026-12-04

### 探索链路可读性与自适应广度下限

- **探索链路隐藏目标规划控制边**：探索图不再绘制 `goal --spawns--> intent` 等目标规划控制边，只保留证据到目标的 `proves` 证明边；目标不再成为每条意图的星形中心，减少无用连线与画布负担。布局仍使用完整边集，隐藏控制边不会造成节点位置跳动。
- **Planner 自适应广度下限**：`frontier_budget` 新增 `breadth_reserve`、`breadth_live_routes`、`breadth_dominant_route`、`breadth_dominant_live`、`breadth_deficit` 与 `breadth_reason`；只有在存在并发容量或主导路线接近占满、且活跃路线不足时，才要求本轮补一条不同 `route`/`risk_area` 的次优方向（priority 5–7；操作约束、依赖阻塞或外部等待可说明后不补）。`add_intent` 对只补同路线返回非阻断 `breadth_warning`；Planner 的 `open_intents` / `dispatch_order` 使用真实 worker 数计算，能看到 `breadth_slot_reserve`；调度侧 route key 统一小写，避免同一路线因大小写被拆成两个桶。

## [0.9.40] - 2026-12-02

### 黑板调度广度防饿死与深挖收敛均衡

- **强制保留广度并发槽位**：新增 `BreadthReserveSlots` 与 `FrontierForConcurrency(limit, workers)`，在多并发（`workers >= 3`）时强制为非支配路线保留 `clamp(workers/4, 1, 2)` 个并发槽位，当支配路线达到 `workers - reserve` 且存在未冷却（`RouteMomentum > -40`）、无依赖阻塞的 `Priority >= 4` 独立路线时优先调度外部路线（无他路时回落原序不闲置 Worker）；同步升级 `frontierDivergentTail` 按路由分区优先采样，并在 `scoreIntentWithSignals` 的 tier 计算中加入同路线超额并发阻尼（`running >= 2`）与长等待健康探索分支（`explore` / `Priority >= 4` / `>= 30m`）防饿死提权。
- **`RouteMomentum` 5 连败冷却与 `deepen` 周期收敛**：`IntentDispatchSignals` 优先判定同一路线最近 5 条已终结意图（`no_output`、`negative` 与零有效产出的 `exhausted`）连败状态，连续 5 次无产出即覆盖历史突破/能力加分直接触发 `-40` 冷却；`ExplorationFocus` 新增 `DeepenStartedAt`，`maybeExpireFocus` 增加 40 分钟连续深挖墙钟上限并取消 `parked <= 0` 的早退盲区；`tryUnparkDeferredForFocus` 允许 `deepen` 串行工作留出闲置 Worker 超过 `90s` 宽限期后自动解冻 `deferred_for_focus` 备选支线填补空槽。
- **准入背压防淹没与 Planner 协同**：`add_intent` 在达到 `hardCap` 时限制非 `unrouted` 单路线活跃积压不超过 `max(6, workers*2)`，同时为带明确 `route`/`risk_area`/`asset_ids`、`Priority >= 5` 的全新独立路线预留 `max(2, workers/2)` 广度准入缓冲；更新 Planner 提示词保持主链猛攻与次优旁路双轨并行。

### 任务 SRC 报告、Burp / Yakit MCP 流量截图与拦截修正

- **按需 SRC 报告生成与图文导出**：任务「报告」工作台新增与「渗透测试报告」并列的「SRC 报告」切换面板（默认不自动生成，点击未生成漏洞时弹出确认提示并支持批量生成），新增专用 Agent `src_reporter`、`finding_src_reports` 状态机表及离线渲染/无头 Chromium 混合截图流程，支持模板校验及 `Markdown`、`DOCX`（内嵌图片）与 `ZIP`（含原图与 `SHA256SUMS`）导出。
- **Burp / Yakit MCP 前置校验与推荐目录**：新增 `checkSrcTrafficMCP` 强制检查系统是否启用并可连通 **Burp Suite** 或 **Yakit** MCP 抓包数据源，缺失或不可连时阻断生成并引导配置；在系统 MCP 推荐目录中新增 **Yakit MCP** 预设项及本地排查提示，并在 MCP HTTP/SSE 与 stdio 客户端统一解析标准 `image` 图块响应。
- **User-Agent 版本号误判修复**：修正 `intercept.ExtractTargetsDetailed` 将 User-Agent 产品版本号（如 `Chrome/120.0.0.0`）及 5 段以上数字版本号/OID 误识别为任务范围外目标 IP 的问题，同时保留 URL、端口、CIDR 与路径内真实 IP 的严格范围拦截。

## [0.9.39] - 2026-12-01

### 黑板防偏航契约、漏洞分层激励与证据溯源加固

- **目标归属与无目标泛探索限流**：`add_intent` 强制在存在未达成目标时填写 `goal_id` 或显式 `goal_unlinked_reason`（启动与血缘链保留 `goal -> intent`）；存在 `open` 目标时将无目标 `exploration` 待领队列限流在 `max(3, workers)`，同时放行明确绑定 `goal_id` 的方案/报告交付类意图，并在 Planner 提示词及工具契约中禁止以无目标报告整理凑数，技术路径穷尽后转入 `abandon_goal` 或真实外部等待。
- **多跳证据溯源与目标自动重开**：`prove_goal` 校验证据状态及多跳 `derived_from` / `yields` 分支可达性（修正证明溯源与分支删除失效 CTE 的遍历方向并放宽深度上限至 16），当证据被撤回、删除、替代或关键分支取消时同事务重开受影响目标；候选 finding 进入低优缓冲，仅确认或高置信发现触发即时唤醒。
- **`retire` 封存、焦点续租与漏洞严重度分层**：`reprioritize_intents` 新增 `action="retire"` 永久封存低收益旧支线（不参与 `AutoUnparkDeferred` 自动恢复，且优先恢复关联未达成目标的 `park` 分支）；活跃 `deepen` 焦点在持续派发匹配深挖意图满 5 分钟后自动续期；Confirmed 漏洞按 `critical`/`high`（`+140` 奖励与硬上限突破豁免）、`medium`（`+80` 奖励、仅绑定目标时豁免硬上限）与 `low`/`info`（`+30` 奖励、不计突破）分层激励，并补全 `v0.9.38` 历史 Planner 模板迁移哈希及 `reprioritize_intents` 工具 Schema 刷新。

### 打法卡脱敏历史与界面详情弹窗修复

- **Playbook 自动脱敏与修订历史**：打法卡在采集沉淀与更新覆盖前自动脱敏并保留每次修订快照，支持在前端 Playbooks 页面查看历史变更。
- **探索链路折叠与弹窗滚动适配**：探索链路图中的痕迹与遗留物节点默认折叠、按需点击展开；修复节点详情以及 CVE、Playbooks、任务分类与任务模板配置详情弹窗的长内容溢出及底部/右侧截断问题。

## [0.9.38] - 2026-11-30

### Planner 探索目标对齐与调度信号校准

- **意图目标关联与候选/确认分离**：`add_intent` 新增 `goal_id`，校验目标仍 open 并写入 `goal --spawns--> intent`；概览 `goals` 展示每个目标的 linked/open/running/done 意图数与证据数，前端调度解释新增「目标关联」分项；调度器增加目标关联软信号。新增 `findings_confirmed_total`，RouteScorecard、yield momentum 与突破父节点只认确认漏洞，`prove_goal` 拒绝用候选或已关闭证据证明未达成目标。
- **focus 生命周期与 delta 召回**：deepen 焦点增加 20 分钟 TTL 与 8 分钟空转宽限，由 dispatcher 周期检查，到期自动切回 explore 并恢复 `deferred_for_focus` 暂缓支线（即使 worker 全忙也立即放回队列）；delta 轮补齐 `recent_done_intents`、`attention_oldest_leads`、`attention_oldest_unresolved` 与最老事实召回，避免旧方向在两次全量对账之间掉出视野。
- **父节点校验与漂移诊断**：拒绝已排除/撤回/重复/忽略的 finding 以及 negative/dismissed 事实作为新意图父节点（复核实验可设 `verification=true` 并写入载荷）；概览 full/delta 新增 `drift` 诊断，暴露未关联目标的活意图数、无 live 意图的 open 目标数、焦点年龄与候选/确认产出比。

## [0.9.37] - 2026-11-30

### Planner 并发算力利用率与有界待领缓冲

- **有界待领缓冲策略与小并发预算校准**：在 `frontier_budget` 中新增 `focus_mode`、`standby_target`（`deepen` 收敛期为 `clamp(workers/2, 1, 2)`，`explore` 广度期为 `clamp(workers, 1, 4)`）与 `standby_deficit` 遥测，并收紧小并发队列软/硬上限为 `soft_cap = max(6, workers*2)`、`hard_cap = max(12, workers*3)`（保留 `priority >= 8` 或战果派生突破豁免），在鼓励自然分叉预留合理待领缓冲消除 Worker 换手空泡的同时防止假设陈旧积压。
- **算力空闲提醒与稀疏启动唤醒**：在 `frontier_budget` 中注入 `idle_workers` 与 `【算力空闲提醒】` / `【队列缓冲提示】` 横幅并更新 Planner 提示词及哈希迁移；修复 `Engine.Run` 启程竞态、放宽 `explore` 模式空槽自动解挂与空闲槽位 `proposal` / `lead_fact` / `surface_fact` 触发唤醒，确保多 Worker 并发持续填满。
- **防误判常驻锚点索引**：优化 `BuildContextIndex` 提示词为「平台锚点备忘 · 只读防遗忘索引」，消除模型误将注入索引当成空唤醒而跳过本轮决策的问题。

### 900K 上下文准确估算、压缩回退与终态诊断

- **基于会话实测的 Token 估算与超窗识别**：`llmpool` 新增按 `(session, member)` 实测 `input_tokens` 校准请求体积估算与 `ContextOverflowError` / `ErrContextWindowExceeded`，避免中文长上下文因字符粗估触发假超窗误报，同时精准向 `DomainCompactor` 与 `indexView` 暴露真超窗信号。
- **Reactive 压缩小尾部恢复与冷启动重建**：增强 `DomainCompactor.IsOverflow` 与 `StaticOverheadTokens` 计算，支持工具前缀等小尾部会话（如 `postBoundaryContentCount <= 2`）触发 `Reactive` 时安全执行轻度历史折叠，并在 Planner 热会话超窗时由 `plannerLoop` 立即丢弃热会话走冷路径重建重试。
- **角色感知终态提示**：修复 Planner/无意图回合因 `model_error` 中断时错误输出意图级「阻塞待重派」文案的问题，区分上下文超窗与非意图执行回合给出准确终态提示。

## [0.9.36] - 2026-11-30

### 主 Agent 实时引导与额外会话管理

- **主 Agent 运行中实时对话引导**：支持主 Agent 回合运行期间在当前分段持续输入指令，通过 `PreToolUse` 与 `Stop` 钩子实时注入操作者提示词并保持跨分段互斥校验；手动停止或取消回合时自动清理未消费引导队列并广播收敛状态。
- **额外主 Agent 会话分段删除**：新增 `DELETE /api/exploration/main-sessions/{seq}` 与前端会话列表删除操作及确认弹窗，支持删除 `seq >= 1` 的额外主 Agent 分段及其对应 `activity`、transcript 与 `noa` 归档（运行中分段会先中止并等待收尾再删除，默认主会话 `seq = 0` 受保护不可删除）；删除前自动将分段消耗按 UTC 自然日归档至 `token-ledger`，确保任务图谱、资产、目标、其余会话及累计用量统计完整不受影响，并拦截向已删分段的并发发送。

### 黑板架构与事件驱动探索优化

- **纯事件驱动唤醒 Planner 与流式收敛**：将 Planner 唤醒链路切换为纯事件驱动并加速前端会话流式渲染与状态收敛。
- **黑板投影与意图依赖清理修复**：修复黑板投影增量推进、并发任务事件唤醒及意图取消/依赖移除时的状态与载荷一致性缺陷。

### 工程规范与工作流修复

- 修复 `agent/blackboard_exploration_fixes_test.go`、`agent/mainagent.go` 与 `server/orchestration.go` 的 `gofmt` 对齐问题，并移除 `db/exploration.go` 中未使用的 `dependencyIDMatches` 函数，消除 CI `gofmt` 与 `staticcheck (U1000)` 告警。

## [0.9.35] - 2026-11-29

### LLM 峰谷计费、节假日日历与会话成本可视化

- **周末与法定节假日全天谷时计费**：新增模型级 `offpeak_weekends`、`offpeak_cn_holidays` 与调休补班日策略（内置 2025–2027 年国务院放假与调休安排），支持按各模型配置时区判定全天谷时或日内谷时窗口；前端模型价格表新增「套用 DeepSeek 峰谷规则」预设与节假日日历管理弹窗，支持自定义添加/覆盖年份与日期。
- **单会话 / 对话成本与全中文统计栏**：按 `llm_usage` 台账分别为任务内主 Agent 会话、Planner 会话及独立 `/chat` 对话补充精确「成本」核算接口与右上角展示（Worker 保持仅展示 token 与命中率），并将对话与会话详情页右上角英文/混合标签统一为中文「输入 / 缓存 / 输出 / 命中 / 成本」。

### Agent 提示词增强、Skill 打包导出与控制台能力扩展

- **Agent 角色追加提示词全链路支持**：前端开放角色 `PromptAppend` 配置编辑、生效预览与一键复位（可选仅还原基础模板而保留角色追加设定）。
- **Skill 压缩包下载与多包批量安装**：新增单 Skill 下载（`GET /api/skills/{name}/download`）与全部打包导出（`GET /api/skills/download`），保留脚本权限与 UTF-8 文件名，并升级 `POST /api/skills/upload` 支持直接导入含多个 Skill 的压缩包，方便跨主机迁移与同步至 VPS。
- **控制台与黑板能力增强**：新增管理端 HTTPS / TLS、LLM 请求/响应审计记录策略、升级进度恢复、人工聊天读图、移动端隔离样本核验、任务总览目标证据复核，并减少黑板概览及事件分页重复查询。

### 依赖安全与 CI 修复

- 将 `golang.org/x/image` 由 `v0.35.0` 升级至 `v0.48.0`，解决 `govulncheck` 检出的 `GO-2026-6222`、`GO-2026-5061`、`GO-2026-4961` 漏洞。
- 修复 `llmrec/body_policy_test.go` 未使用嵌入字段触发的 `staticcheck` `U1000` 告警与 `TestSessionAndConversationTokensByModel` 清理顺序问题，保证本地与 GitHub Actions CI 全流程通过。

## [0.9.34] - 2026-11-28

### 移动 APP 与微信小程序全流程渗透

- **微信小程序端到端支持**：新增纯 Go `wxapkg` 安全解析与 `V1MMWX` 解密引擎（`mobile/wxapkg.go`，防路径穿越及体积/文件数炸弹），打通 `.wxapkg` 与含分包的 `.zip` 双通道上传（可选 `AppID` 提示）；扩展 `miniapp_audit` 与 `blade-jsaudit.py --dir` 离线白盒扫描，接入 `skills/mini-program/` 技能与独立 Playbook 种子（`task_playbooks_miniapp_v1`），新增 `KillWxapkg v2.4.1`（MIT）独立构建及 `wedecode` 探测，并升级前端移动端工作台展示 `AppID`、加密态、页面/分包路由、`CloudBase` 资产与持久化审计/历史截图。
- **APP 全流程逆向审计、iOS 与报告基线**：支持安全防穿越解压与质量门控反编译（`jadx`/`apktool` `full`/`partial_packed`/`raw_only`）、目录级白盒扫描与 `mobile_evidence_check` 结构化自检；新增基于 `libimobiledevice` 的 iOS USB 真机发现、`CheckIOSPortTunnel` 与 4 套 iOS Frida 脚本；扩展移动端截图落盘及 `account_label` 多账号提取，并补充任务终态报告缺失提醒与交付报告 **OWASP MASVS v2** / 小程序画像章节。

### 安全作战总控台与工作台导航优化

- 全面升级系统仪表盘为安全作战总控台，扩展轻量查询缓存与统计聚合接口，并将仪表盘 LLM 用量统计统一收敛至新版 `llm_usage` 账本以校准多口径用量核算。
- 精简左侧栏导航至三组共 16 项，合并任务与计划、资产与范围、战果/凭据/落脚点、命令行/核验账本及系统设置中的 API 令牌管理等工作台页面。

### Planner 上下文重置与连续规划

- 新增清空 Planner 上下文记忆能力，支持从任务会话页及接口显式重置当前规划上下文并在干净记忆基础上继续规划。

## [0.9.33] - 2026-11-27

### 对外测试指纹与流量隐蔽性优化

- 引入按任务维度一致的浏览器身份画像（`agent/outbound_profile.go`），统一对外 HTTP 请求、`web_fetch`、`websearch` 与子进程环境的请求头特征（`User-Agent`、`Accept`、`Accept-Language`、`Accept-Encoding` 与 `Sec-CH-UA` 等）。
- 优化 OAST 带外探测与代理流量特征：使用不透明随机 OAST Token 并隔离控制面请求头，代理出口剥离内部标记头并将自签 Root CA 主体中性化，同时收敛浏览器 MCP 启动参数、PoC 脚手架与侦察脚本中的默认识别特征。

### Planner 实时对话引导与 LLM 协议兼容

- 支持在任务运行中或空闲时直接与 Planner 对话及实时纠偏：通过任务详情会话页及 `SetHumanSteerDrain` 钩子在工具调用前与回合退出前实时注入操作者提示。
- 新增 `NormalizeBaseURL` 统一规范化 Anthropic / OpenAI / OpenAI Responses 协议的 Base URL，兼容带 `/v1` 或 `/v1/messages` 后缀的 Anthropic 兼容端点，补充模型列表多鉴权头探测并优化配置页提示。

### 依赖安全与工程规范修复

- 将 `github.com/andybalholm/brotli` 从 `v1.2.1` 升级至 `v1.2.8`，解决 `govulncheck` 检出的 `GO-2026-6888` 漏洞。
- 修复部分 Go 文件未按 `gofmt` 对齐的问题，确保 CI 全流程通过。

## [0.9.32] - 2026-11-27

### 自建 SearXNG 兼容性修复

- 修复 BLADE 以非特权用户运行（如 systemd 降权、`ProtectHome=true` 或 Debian/Ubuntu 缺少 `python3-venv` / `ensurepip`）时 `python -m venv` 安装失败的问题：自动清理残缺虚拟环境目录并回退至 `python -m venv --without-pip`（及 `virtualenv` / `uv`），随后按「本地系统 wheel → PyPI / 已配置镜像 PEP 503 wheel（含 `#sha256=` 校验与安装代理支持）→ `pip.pyz` → `uv pip`」链式无特权引导 `pip`。
- 安装阶段子进程环境显式隔离 `HOME`、`XDG_CACHE_HOME`、`PIP_CACHE_DIR` 到本地 `data/searxng/.cache` 并设置 `PIP_PREFER_BINARY=1`，规避受限主目录访问权限限制与无编译链环境的源码编译失败。

### 移动应用安全测试工作台与流量增强

- 接入移动 APP 样本画像（APK `AndroidManifest` / `plist` 解析、真机/模拟器控制、Frida 直采与脚本注入、认证抓包与自动化全链路测试工作台）。
- 扩展移动端动静态测试面（SAST 静态分析、透明代理捕获、RPC 自动签名调用、IPC Fuzz 与 UI 自动化爬虫）及相关架构说明文档。
- 修复旧版 SQLite 流量索引库在补齐 `source` 列前提前建索引导致的升级报错。

## [0.9.31] - 2026-11-26

### 网络代理、搜索与 MCP 安全

- 升级 Norma v0.5.17，优化全局代理池并发探测、零中断热更新、调度回切与 `socks5h` 保真，并完善系统设置代理池交互与恢复逻辑。
- 新增 BLADE 内置托管自建 SearXNG sidecar 管理及 Docker Compose 默认伴生支持（涵盖宿主 venv 部署与 Compose 伴生配置、预设与管理卡片）。
- 优化联网搜索调度诊断与 MCP 全链路安全守卫及传输稳定性（新增受控 `stdio` MCP 客户端与环境隔离、`HTTP` 会话失效重连与统一 Guard 并发/熔断控制）。

### 模型调用、思考与重试优化

- 开放全格式 `max` 思考强度支持，校准上下文压缩与热会话窗口；按会话黏性同步跟随 LLM 池切换后成员的运行时参数。
- 优化 LLM 轮询熔断（半开单飞探测与快速重熔）、五层重试去乘积化与调试控制台，并在重试上下文中感知传输层建连重试耗尽状态，消除层间乘积放大。

### 黑板探索、会话与质量修复

- 重构 Best-First 探索调度内核与聚焦深挖收敛机制，优化探索追踪与资产调度逻辑。
- 左侧会话列表默认隐藏已删除 Worker 并支持分页过滤。
- 修复 `gofmt` 与 `staticcheck`（`S1008`/`SA9003`）门禁问题；拆分 `searxng` 进程控制在 Windows 与非 Windows 下的实现使全平台交叉编译通过；同步 `search_backend_test` 动态代理回调断言，并在 `server` 测试入口为子进程辅助用例跳过 `pg_advisory_lock` 以消除有库环境测试死锁。

## [0.9.30] - 2026-11-25

### 模型调用与缓存

- 升级 Norma v0.5.15 / v0.5.16：提升运行时 Prompt 缓存命中率，加固思考参数、连通性与模型拉取、配置校验及链路容灾切换。
- 修复 LLM 池 `goSafe` 回调重复 `wg.Done` 导致的负计数 panic。

### 黑板、探索链路与流量

- 黑板增量与线索分页增强，解耦 Worker 同伴感知，移除 Planner 模板体系。
- 探索链路图新增语义分层布局、回指边绘制、外置检索筛选栏与链路高亮；资产覆盖图修复折叠节点展开与 G6 实例重建，节点详情弹窗加宽并优化子树分层、拓扑对齐、主题适配与检索。
- 流量捕获检索筛选增强，补齐 Agent 自动绑定工具引导。

### 任务总览、会话与成本

- 全站统一使用全局 ID 显示 Worker 与意图编号，并支持从来源跳转会话。
- 任务总览各列表卡片与分页控件统一支持页码分页、跳页、默认展开/收起与条数预览；任务级资产拦截规则卡片支持收起与展开。
- 会话任务总计在右侧展示 LLM 成本；探索链路图例补全遗留物等节点标识；Token 用量新增模型成本统计。

### 存储、实验与质量

- 清理历史领域分类，支持按任务精确清理存储并回收数据库空洞。
- 优化 noa 上下文压缩与新会话自动标题实验功能。
- 修复 CI gofmt 格式、staticcheck 未使用函数与测试竞态，修正 Worker 同伴假说裁剪长度断言。

## [0.9.29] - 2026-11-24

### IM 双向控制（钉钉 / 飞书）

- 新增钉钉 Stream、飞书长连接接入，不需要公网回调；支持私聊与受控群聊。
- 支持自然语言与确定性命令：任务查看、创建、暂停/继续、元数据与资产范围编辑。
- 新增允许用户与 viewer/operator 权限、消息幂等、限流及 `im_actions` / `audit_events` 审计；IM 运行使用独立工具白名单，禁止 Shell、文件、MCP、系统设置、凭据与审批操作。
- 新增「系统设置 → IM 控制」连接、允许用户与消息日志页面；App Secret、Verification Token、Encrypt Key 掩码回显。

### 打法库 Markdown 导入

- 打法库支持导入 Markdown：当前激活 LLM 按结构化 schema 抽取打法草稿，前端可编辑预览并确认落库。
- 导入卡固定低置信度、不设置指纹，不参与自动指纹匹配；只插入不覆盖已有验证卡，同一空指纹与手法键的重复导入跳过。
- 文档内容会发送到当前激活 LLM，导入前明确提示确认。

### 文档

- 新增 `docs/IM控制使用说明.md`，覆盖钉钉/飞书应用创建、长连接、允许用户、命令、自然语言、安全边界与排障。


## [0.9.28] - 2026-11-24

### 黑板信息保真、并发一致性与依赖安全

- 根路由改为客户端按登录态跳转（未初始化 `/setup`、未登录 `/login`、已登录进任务页），修复静态导出不支持服务端 `redirect()` 导致的 `__next_error__` 错误页。
- 提案去重纳入理由与新前置依赖，保留路径、载体与身份的标点和大小写差异；同内容重放仍去重，新证据或新前置形成新提案。
- 线索与提案取消写入层条数/字数截断，已发现的独立条目完整落库；概览与线索工具改为有界、可回查的分页预览（含 total/has_more/read_more），末尾条目仍可按 `L`/`P` 编号接手。
- delta 与 Worker 同伴窗口保留完整方向摘要、假设、资产、父节点、依赖模式与路线/机制契约，仍不携带 detail/evidence 等结果大正文。
- 拆依赖在同一事务内先锁定源意图并核对 open/paused，再同步删除边与 payload；与领取竞争或已进入 running 时整体回滚，真实 no-op 不产生版本与审计操作。
- 生产调度与全图路线统计共用同一取键表达式（contract.route → risk_area → 旧 route → 主资产 → 最早 derived_from 父节点 → unrouted），预览与调度分桶一致。
- 升级 `github.com/gorilla/websocket` 至包含 GO-2026-6278 修复的上游提交，恢复 `govulncheck` 可达漏洞门禁。


## [0.9.27] - 2026-11-23

### 探索规划、实测规范与图谱演化回放

- Planner 新增「广度查漏三对照」「裂变八算子」「盲态建预言机（Oracle）」与「四维等价防误删红线」（目标对象/接口 + 载体/HTTP方法 + 身份/前置状态 + 验证机理/假设四维全同或严格包含才算重复），7 套领域模板同步继承并保留既有 ARTEX 契约。
- Worker 强化批量探测「先建基线指纹 + 正常样本签名聚合」与六维弱信号拆桶记录；`record_fact.summary` 对明显建议/推测词返回非阻断 `warning` 提示（引导改写进 `propose_intents` / `leads`），不拦截 `detail` / `evidence` 中的目标原始回显。
- 漏洞报告与 `pentest-output-standards` 补充每步请求前「目的 + 前置依赖 + 预期结果 + 提取值后续用途」衔接要求，以及 HTTP 漏洞优先给出可粘贴进 Burp Repeater 的原始请求与状态行/关键头；`vuln-hunting` 增补「维度 8：解析歧义与下游组件链」。
- 启动提示词/工具迁移纳入 `reporter` 与 `drop_intent` 按旧内置 SHA-256 的无损刷新；Web 探索图谱新增基于 `ts` 创建时间的演化回放控件（起点固定不跳动、逐卡高亮揭示、支持暂停与单步）。

### 黑板并发锁粒度、轻量投影与生命周期治理

- 数据库读取与常规写入分级引入 `FOR KEY SHARE` / `FOR UPDATE` 及只读免锁旁路，新增未执行启动前退出意图的 `RevertUnstartedClaim`；消除冷图折叠、需求依赖及关联边的 N+1 与截断隐患，豁免空变更事件。
- 扩充 Planner 热会话窗口至 48 条并同步剥离历史态势片段；新增轻量增量 `blackboardDeltaCore` 与 `workerSituationData`，`record_fact` 同批写回聚拢触发一次最高语义优先级通知，引擎补充中优先 5s 短聚与 `goalless` / `goal_drain` / 暂停收敛护栏。
- 后端 DTO 补充 `finding_id` / `blocked_reason` / `semantic_outcome` / `owner` 等字段并新增 `GET /api/exploration/nodes/{nid}` 与 `GET /api/tasks/{id}/planner-state`，对齐播报板、总览、探索图谱与详情弹窗状态展示。

### 出站安全、边界隔离、容灾与质量修复

- 为 HTTP 工具、`js_audit`（含非 HTTP 协议禁用与黑名单检查）与 MCP 客户端统一补齐出站重定向防护，阻断非授权内网/回环/云元数据跳转并对合规域外跳转剥离敏感认证头。
- 将 MITM 私钥目录 `_ca/` 与只读公钥 `_public_ca/` 分离，扩展低权限隔离目录护栏；`/api/credentials` 与明文查看收敛至管理员，交付物记录 `actorFrom` 归因；修复 Planner 状态读取瞬态失败时覆写空态的问题。
- 触发器队列新增每 Agent 深度上限并用 `defer` 避免 panic 卡死；Traffic `spill` 移出 `wmu` 写锁并防 `gcBlobs` 误删在途块，`pass` 映射引入 TTL 与容量淘汰；冷归档补齐 `task_planner_state` 与 `task_timeout_events` 并支持可配置保留策略。
- LLM 池改进 CJK Token 估算、同协议优先保 KV Cache 与 `413` / `422` 分类容灾；`session_login.credential_id` 支持注入凭据而不回显密文，优化 `checkIntent` 查询性能。
- 收紧命令拦截内置正则（含 `v8` 迁移），减少对自有 `.log`、`/tmp` 及普通 `dd` 读取的误判；系统设置补齐 Work Agent 并发数保存按钮；修复 `agent/outbound_redirect_test.go` 的 `staticcheck (S1021)` 阻塞项使 GitHub Actions `test` 全量通过。

## [0.9.26] - 2026-11-22

### 可信成功判定与探索自主性

- `prove_goal` 改为单事务写入证据边、证明理由与目标状态，任一步失败都明确返回；理由必填并保存到证据边与目标 payload；全部达成与含放弃的「已了结」分开表述。
- 复探不再按固定次数：身份/入口/手法/版本/网络条件或矛盾证据变化才重派，复探必须写清变化、hypothesis/stop_condition 与血缘；同一变化只做一轮新实验。保留无在跑工作的派单底线和真实外部等待例外。
- Worker 意图边界改为「一个可解释的研究问题」，允许同目标/授权/预算内连续验证和局部手法调整；全局路线、目标、授权或范围变化仍交回 Planner。
- Planner 角色与工具面一致：默认只产意图/判目标，仅只读直接复现漏洞时使用 `report_finding`；其余观察通过 `add_intent.observation` 交给 worker，并明确标记为待验证、不是事实。

### 持久状态与注意力

- 新增 `task_planner_state`：TodoWrite 清单与上一轮结论按任务持久化，Planner 重启/进程重启后恢复；提示词明确该清单跨重启保留。
- 态势新增最老未接手事实、最老未闭合意图/漏洞、最老未处理线索召回窗口，各限 5 条；worker 和 delta 轮不重复携带。
- 黑板节点/漏洞变更补充 summary、polarity、confidence、status 与 detail_required；热会话每 5 轮强制一次完整有界对账，其余轮次仍走 delta。

### 展示、归因与运维

- 播报板、任务时间线与探索链路默认展示 pending/open_proof_gap/ruled_out 等已登记发现，用 finding_status 徽标区分；探索链路新增「隐藏候选/已排除漏洞」开关。
- 分叉接手与执行追踪默认折叠，展开后才请求线索接口；默认每页 5 条。
- `RequestSurfaceSummary` 补显式 JSON tag；bench 严格校验请求结构字段，读取失败写入 summary 错误，不再把缺失数据当空串/0。

## [0.9.25] - 2026-11-21

### 审计修复：执行可靠性、控制面与归因基线

- A/B/C 三批审计修复：跨任务工具与执行隔离、权限委托、归档冻结、达标续读、热会话资源、执行查询未知语义；计划规格与设置草稿保真、任务详情请求身份、超时事件、资产导出完整性；真实请求结构归因、聚合幂等回执、规模基线与发布演练。
- 修复整包测试中已取消上下文下 deadline 协调器标记的时序竞态；批量停止按实际停止请求计数。
- 批量停止在进程先退出时仍记录任务级理由；已终态的执行再次取消保持 no-op，不覆盖原取消理由。

### C 批：有效归因、规模基线与长操作幂等

- 每次模型调用在不依赖正文录制的情况下记录脱敏请求结构：实际模型、协议、system/tools/参数/路径 SHA、字节量、尝试次数、调用期间结构变化，以及轻量账本的调用/缓存数字；不保存提示词、正文、密钥、URL 查询串或认证头。
- `/api/diagnostics/cache?task=` 返回按角色/模型/结构聚合的 `surfaces`；提示词版本接口包含追加段，基准的模板指纹改为 template+append，并生成 `request-surfaces.json`。环境模型名降级为提示，不再冒充实际角色模型。
- 聚合交付支持可选 `operation_key`：成功回执与交付物同事务提交，同键重放返回原交付物、同键不同参数 409、已删除结果 410；查询与最终创建贯穿请求取消，前端在结果未确认时保留操作号供安全重试。
- 更新 A/B 文档：不再把意图数上升作为成功判据，改为有效发现、线索接手、等待时间、重复率和成本；说明实际请求结构归因与运行重置要求。
- 新增合成规模基线 `bench/scale_baseline.sh`：资产导出 1k/10k、10k finding 分页、1k/5k 黑板视图，记录延迟、分配和正确性；只允许隔离测试库。
- 发布 workflow 的 branch dry-run 支持显式版本输入，正常 tag 发布仍要求 CHANGELOG 正文；同步 README 的复测归档说明。
- 当前基线显示黑板概览和列表扫描存在规模成本；在未证明用户可见收益前未改调度、缓存或存储架构，后续优化需以同一数据集的前后对比为准。

### B 批：控制面、超时事件与导出完整性

- 计划任务编辑保留完整 task_spec，只覆盖可见编辑字段；补齐范围策略/任务拦截规则类型，模板预填复制规则快照，显式 false、空数组和清空分类不丢失。
- 设置页只实例化一个状态 hook；字段草稿与服务端确认值分离，保存按次序串行提交，仅确认本次字段，不覆盖其他草稿或保存期间的新输入；密钥草稿也不被旧响应清空。初始读取失败显示重试，不允许保存默认值。
- 任务详情按任务身份重建请求/流状态，复用 request owner 区分 loading/error/stale/404；SSE 更新使在途旧 HTTP 快照失效，错误帧经新 HTTP 读取核验；过期快照禁用任务控制，刷新失败进入退避而不是冒充任务不存在。
- 超时从任务创建 ID 水位改为状态转换事件：持久化待消费记录、短租约与逐触发器确认，覆盖乱序超时、晚提交低 ID、复活再超时及重启续消费；不回填旧任务，也不追补无订阅时的事件。
- 超时派发沿用既有内存 Agent 队列。入队与数据库确认间崩溃仍为至少一次语义，日志/输入携带稳定事件编号；已确认的触发器不会在部分失败重试中重复派发，不宣称外部动作 exactly-once。
- 资产导出在同一只读快照中单查询逐行扫描，同时读取公司名称；先生成 0600 临时文件，完整生成且关闭快照后才发送下载响应。查询/扫描/落盘失败不再返回成功的短 JSON/CSV，保留公式注入防护与有界内存。
- 增加计划规格、设置草稿、资源身份、超时事件及 2100 条资产快照/导出中断回归；隔离静态前端配合合成 API/受控 SSE fixture 的真实浏览器交互已验证，不请求模型或目标。

### A 批：可靠执行与权限 / 数据边界

- 工具装配按调用选择任务注册表，不再修改共享基线，防止任务间或任务外会话继承错误图工具。
- operator 配置写权限补齐 visibility / trigger 别名；人工异步会话传递可信权限主体，管理工具在装配与实际执行两层校验，触发队列不合并不同主体。
- Worker / Planner 注入任务作用域执行服务：读取、等待、完整台账、取消及意图执行列表在输出访问和停止副作用前检查归属；保留同任务共享与管理员全局管理。
- finding 协作、评论、状态、案例关系与复测写入接入归档事务栅栏；归档完成时除行数外核对 finding 与七张子表内容，拒绝等量更新造成的快照过期。
- 达标收尾仅允许捕获意图持有效写权威使用原执行上下文续读结果；暂停、删除、终态与新分叉仍被拒绝，不重建已取消的收尾上下文。
- Planner 热会话持有所绑定工具的资源 cleanup，跨轮不提前关闭 MCP 客户端；失效、TTL、失败和关闭统一释放；轮末关闭实际使用的 HTTP 池。
- 执行台账查询传播 error / unknown，收尾门、观察者和租约回收不再把读取失败当空集；未知状态不标记达标收官成功。本地已知执行的停止不依赖台账可用性，并串行化进程启动与停止信号。
- 批量停止按实际发出的停止请求计数：本地进程在 `Cancel` 记录理由前先退出时不会漏报，台账中已终态的他人执行也不冒领。
- 增加跨任务注册表/执行对象、角色与委托、归档冻结和等量修改、达标真实续读、热工具跨轮存活及执行查询故障的组合回归测试。

## [0.9.24] - 2026-11-20

### P2 性能、连接与前端体验

- Agent 原生 HTTP 请求按出口/TLS 模式复用受控 Transport，并在每次 Planner/Worker/MainAgent 运行结束时关闭空闲连接。
- Worker 恢复意图时，若 transcript 已有意图轮次，不再重复注入全局态势与意图正文；人工消息只追加增量。
- 统一 CSV 导出公式注入防护，覆盖任务、资产、战果、审批、审计、战役攻击链与检测矩阵。
- 漏洞案例列表接入资产范围过滤，批量读取案例元数据与未归并漏洞，列表不再携带报告正文；
  企业/根域资产范围改为 SQL 下推，减少每次查询构建全量资产树的成本。
- 命令结果关联补 exploration_id 并增加全局局部索引；通知投递改用双数组 unnest，避免超参数上限。
- 硬删除任务/探索时清理 blackboard_events/operations/outbox/versions。
- 任务详情终态恢复按钮不再被禁用；system 会话改为一次有界后端查询；会话内存裁剪按 store 变化节流执行；
  日志历史改用统一鉴权 API；图表内联 CSS 对 id/颜色做白名单校验。

### P1 安全边界与并发竞态修复

- `operator` API Token 不再可写 `/api/cves`（含脚本上传/批量导入）；playbooks 仍作为业务知识内容保留操作员写权限。
- 任务删除在文件和数据库级联删除前先关闭 Agent bundle：等待后台压缩、关闭 planner 热会话；
  delete 路径不再依赖已被 Manager 摘除的任务查找 bundle，配置失效时也会逐个关闭旧 bundle。
- `Compactor.Wait` 改为广播 idle 通道，ctx 到期不再留下永久阻塞的等待 goroutine。
- 处于执行观察（execGate）等待的意图注册可取消句柄；用户暂停/取消不再返回 409，
  watcher 取消该意图的托管执行并落地 paused，取消清理可继续。
- Planner.Plan 串行化，超时收尾的终局轮不会与原规划轮并发修改热会话；
  `CloseHotSession` 等待当前规划轮退出。
- 达到目标正常收尾也撤销任务执行上下文；`execContextFor` 对收尾/终态任务拒绝发放新上下文；
  planner 被暂停/取消中断时恢复已 drain 的触发事件。
- ProxyPool 的 apply 按切换序号串行应用，旧切换不会覆盖新出口；健康重检改为探测循环信号，
  不再启动脱离 WaitGroup 的 goroutine。任务代理快照改用只读 egress 查询，不再因观察任务分配出口组。
  liveHub 使用 Once 预初始化，消除并发 SSE 首连竞态。
- Guard 的命令提取覆盖 `run_execution`（代理旁路检测与审计）；G5 失败归因覆盖
  `run_execution`/`http_request`/`session_login`；修正隔离日志使用 fileGuard.roots。
- 数据库修复：CREATE DATABASE 使用 pgx 标识符转义、keyword DSN 不再拼坏、TEXT[] 先转义反斜杠、
  `Row.Err()` 未 Scan 时回滚 authority 事务。

### P0 严重缺陷修复

- 归档快照升级到格式 4，补齐 finding_comments、finding_retests、finding_case_members、
  finding_case_blocks、credential_checks、main_sessions、completion_waivers；归档前校验
  子表计数与快照一致，避免级联删除后永久丢失人工批注/复测/归并关系，旧格式包按空集合兼容恢复。
- 恢复归并关系时只保留仍存在的对端 finding/case；中断的复测改为 stopped；资产恢复时清理
  失效的 last_sync_batch_id，不再因同步批次清理而恢复失败。
- 修复 ExecutionService.Shutdown 复用已触发定时器导致的停机永久阻塞；多个不响应 SIGTERM
  的子进程会在共用宽限期后统一硬杀并返回。
- 新任务异步目标拆解期间增加 decomposing 门控：setActive/Engine.Run 不会抢跑，planner
  的 goalless 分支也不会把尚未落库目标的真实任务提前标为 done。
- http_request/session_login/auth_request 的 Cookie Jar 与共享目录改为显式任务根目录
  `<workDir>/tasks/<taskID>/shared`，Planner/MainAgent/Worker 不再逃逸到跨任务的 `tasks/shared`。
- 增加归档子表往返、归档竞态拒绝、多进程停机、拆解抢跑和任务级 Cookie 路径回归测试。

## [0.9.23] - 2026-11-20

### 调度解释与分叉追踪

- 调度解释默认折叠，点击后才展示并请求数据；收起后停止调度查询/轮询，分叉追踪保持展示。
- 分叉追踪默认每页 10 条，分页步长与接口保持一致，统计仍覆盖全任务。
- 新增只读 `GET /api/tasks/{id}/scheduling`：当前候选排名、六项评分分解、15 分钟等待优先规则、
  strict 阻塞/窗口外原因，以及任务暂停、排队、模型不可用、收官和槽位占用的运行门说明。
  预览与 worker 共用同一候选窗口和比较器，未评分不冒充 0 分。
- 常规领取在同一事务保存候选评分快照和首次领取时间；Worker 实际进入执行前记录首次执行时间，
  续跑不覆盖首次时间。查询具体意图可回看保存快照，而非用当前队列重算解释旧决策。
- 新增只读 `GET /api/tasks/{id}/leads`：L 线索/P 提案的接手、排队、执行、结束、需跟进、
  忽略/来源废弃与来源变更状态；关联执行结束不等于漏洞已验证。
- `add_intent` / `link_intent_source` 支持可选 `lead_ids` 并自动附来源；自动关联仅在父节点内
  原文匹配且唯一时成立，不靠共享资产或子意图数量猜测。新建意图与分叉关联同事务落库。
- 历史提案安全补全结构化索引，保留全部 20 条批次；归档写入栅栏仍生效。旧关联缺少时间时
  保持未知，后续重新确认也不伪造首次接手时间；来源文字变化会明确要求复核。
- 全任务统计与展示窗口分开，旧于 300 条意图的关联仍可追溯；延迟只统计时间已知的样本，
  空值不当零。普通事实中未结构化的文字不会被猜测成已追踪分叉。
- 任务总览新增调度解释/分叉追踪面板，支持意图查询、评分展开、状态筛选和分页；
  使用后台暂停/失败退避的低频轮询，保留亮色、暗色与手机宽度的表格可读性。

### 探索闭环减摩擦

- 精确识别并升级 0.9.19–0.9.22 的历史内置 planner/worker 正文；不依赖旧一次性迁移旗标，
  保留真正自定义正文、追加段和提示版本历史。旧 `record_fact` 默认说明同步更新，不重置工具绑定/启停。
- 数据库工具参数结构跟随当前 handler，用户描述/默认值继续合并；避免旧 schema 隐藏
  leads/enables 等新字段。条件工具裁剪仍独立应用，不重新暴露被关闭的参数。
- 简化代码持有的黑板/范围/结构化说明：summary 为最低必要信息，其它字段可选；
  删除一意图一事实、固定声称有界、要求无工具角色写 fact 等矛盾口径。
- 事实概览增加受限观察片段，已派出子意图的事实保留分叉复查窗口；worker 不接收该派单队列。
- 普通事实批次保留逐条事实 ID、来源意图、资产与摘要；队列/渲染溢出优先保留目标、发现和能力事件。
- advisory 依赖扣分从 50000 降至一个优先级步长；可领方向等待 15 分钟后按最老优先获得机会，
  strict 依赖和授权边界不变。意图摘要展示等待分钟数。
- worker 默认按意图隔离会话；既有 logical session 继续用于续跑，显式环境开关可恢复槽位复用。
  planner 的提示、工具 schema 或运行限额变化会使旧热会话失效，普通态势变化不重建。
- 正常零写回/verify 无验证产出记 no_output，不再因经典分支落 done；有历史产出的续跑仍保留成果。
- 常规目标达成先停止新方向领取，再等待当前工作最多 90 秒收尾；托管执行结束后仅允许原在跑方向续读输出，
  不派发新方向。暂停/删除/新增目标可撤销达标收官，
  超时中断如实记录，不提前取消普通 worker 或把部分中断描述为全部完成。
- 增加协议迁移、schema 注解兼容、分叉可见性、批次身份/优先级、调度机会、会话隔离及达标收尾回归。

## [0.9.22] - 2026-11-19

### 高价值写回与血缘

- `report_foothold` / `report_credential` 成功后立即唤醒 planner；带
  `credential/foothold/access/surface` 的事实与带 `leads` 的事实分别以
  `capability_fact` / `lead_fact` 即时触发，不再落入普通 fact 的 45s 合并窗口。
- `request_scope_expansion` 以 `scope_request` 即时唤醒，扩面请求不再延迟。
- `add_intent.parent_ids` 允许据点/凭据/AD 对象/云对象；以据点或凭据作为 parent 时
  自动补 `intent --uses--> loot`。`prove_goal` 允许据点/凭据直接作为目标证据。
- 修复单条 `add_intent` 漏调 `resumeTask`；清理 WorkerTools 中重复注册的
  `record_credential_check` / `mark_loot_lost`。

### 判据与黑板视图

- 修复 `normalizeFactPolarity` 对“登录失败返回 SQL 报错”等混合信号误判为 negative；
  带能力/线索信号的事实不再被否定关键词机械降级，`record_fact` schema 引导显式填 polarity。
- `routes` 改为基于完整意图图的 `RouteDistribution`，不再受有界视图 30 条窗口影响；
  `related_tasks_total` 与会话摘要保留。
- 领域模板改为结构化追加，不再依赖已删除的 HTML 标记，7 套模板恢复差异化，并清理
  `add_intent.goal_id`、`no_output` 与“只派一条/只派前一步”等过时话术。

### 上下文与会话

- Planner 热会话改为保留静态规则 + 本轮触发摘要，不再把前 3000 字符都截成态势 JSON；
  Assistant 推理上限 3000，`lastRoundNote` 1500。
- divergent 任务默认按意图独立 Worker 会话；balanced 仍可用
  `BLADE_WORKER_PER_INTENT_SESSION` 配置。
- Worker Prompt 明确 `record_fact.leads`、`propose_intents`、`request_scope_expansion`
  三条侧向通道；独立攻击面/假设可分条记录，不再全部压进一条 fact。
- 收官期由硬禁止“新开探索面”改为弹性收敛：优先补齐高确定性链路，仅直通目标的新高危
  发现可开短平快意图。

### 工具面

- `list_assets` 支持空 DSL 按范围内资产分页浏览（默认 20，上限 50）。
- `lookup_playbooks`、`close_candidate` 从 Worker deferred 提升为核心工具。
- 精简 `add_intent` 与 `search_all_worker_traces` 的误导性说明；Planner 开局探测改为
  职责边界，不再写死 `facts>0` 禁令与 ≤3 次硬上限。

## [0.9.21] - 2026-11-19

### 黑板调度与依赖

- `depends_on` 改为默认 `advisory`：只影响调度排序，不阻塞 worker 领取；单条意图可用
  `depends_on_mode=strict` 选择强串行。strict 只在前置仍 open/running/paused 时暂缓，
  前置进入任何终态（含失败/越界/删除）即 fail-open，不再永久饿死下游。
- 新增 `set_dependency_mode`、`drop_dependency`、`reopen_intent` 三个 planner 工具：
  可改依赖模式、只拆一条依赖边（同步 payload）、重开失败意图；均要求 reason 并写时间线。
- 任务总览与 `graph_overview` 增加依赖阻塞意图明细，区分“等待前置”和
  `state=blocked` 的执行失败；blocked-only 看门狗按签名变化唤醒 planner，不再静默等心跳。
- 首轮 planner kick 改为看 `claimable_intents`，修复“有 open 但一条也领不了”时不规划。

### 触发与上下文成本

- 普通 fact/asset 改为 45s / 25 条 / 10 次合并成 `facts_batch` / `assets_batch`；
  finding、矛盾、否定、替代、proposal、done 等语义事件仍即时唤醒。
- 触发队列上限 64，溢出以 `triggers_dropped` 显式告知；触发渲染保留最新 24 条。
- `propose_intents` 增加 `origin=proposal`、`confidence=inferred`，按方向去重、限批，
  并以 `proposal` 触发即时唤醒，不再被普通 fact 合并吞掉。
- `search_precedents` 支持 `auto/company/campaign/global`，始终排除当前任务；
  默认不返回 evidence，摘要/证据做凭据脱敏，全库 task 名别名化。
- `verify_evidence(deep=true)` 接回调用方 ctx（20s 超时），复核调用计入
  `ActiveLLMCalls` 并补 task/worker/exploration 归因；表述明确为同一任务 provider 的隔离复核，
  不再声称独立模型。

### 测试

- 补充依赖 advisory/strict、死前置 fail-open、strict 环、阻塞签名、触发合并/上限、
  先例分域脱敏、deep 复核上下文与记账、依赖编辑和提案去重的回归用例。

## [0.9.20] - 2026-11-19

### 黑板与意图

- `add_intent` 支持可选的 hypothesis / success_criteria / stop_condition / mechanism /
  route / produces / acceptance / risk_area 等结构化契约字段；不填保持旧的最小意图行为。
- 显式 `depends_on` 接入 Frontier 与 claimable 计数：前置 done/negative 后下游才可领取，
  无依赖意图仍立即可领；跨任务只读意图不能作为本任务前置。
- 新增 `asset_dossier`、`blackboard_query` 只读工具，支持按资产/路线/关键词查看窗口外黑板；
  存量库自动补绑，planner/mainagent/worker 均可使用。
- planner 增加结构化意图、依赖链和按需取景说明。

### 调度与语义触发

- `FrontierForSlot` 增加软评分：priority 仍主导，叠加 aging、route fairness、
  attempt penalty；重启续跑意图仍最高优先。
- worker 写回事实/否定/矛盾/替代事实以及登记资产时发出语义触发，planner 直接看到
  “发生了什么”，不再只依赖图变更。
- worker 新增 `propose_intents`：提案只写事实交给 planner 复核，不直接进入 frontier。
- 新增只读 `verify_evidence`：核对 evidence/confidence 与 contradicts/supersedes；
  `deep=true` 时额外调用一次只读独立模型审查证据摘要。

### 路线与跨任务记忆

- 新增 `route_dossier`：按 contract.route/risk_area 汇总意图状态与 yields 产出。
- 新增 `search_precedents`：跨任务检索历史事实/发现；有公司范围时只看同公司任务，
  返回相关性评分与来源 task/node。
- `graph_overview` 增加 campaign/phase 上下文与同战役任务摘要；planner 将其作为策略上下文，
  不改变授权边界。
- planner 增加路线全貌、历史先例和战役上下文的使用纪律。

### 修复

- 修正老库迁移用例：降级旧 `ck_node_kind` 前按旧白名单清理所有新 kind 残留，
  避免 ad_object/cloud_object 等节点让测试失败。
- 补充结构化意图、依赖调度、语义触发、路线子板、跨任务先例和战役上下文测试。

## [0.9.19] - 2026-11-18

### 资产范围与扩面

- 新任务默认 `asset_scope_policy=target`：目标同根域、同公司跨根域以及本任务发现/锚定的资产
  自动可测；任务详情可切回 `exact`（仅精确目标主机），不会扩到未归因的第三方根域。
- `add_task_scope` / `add_company_scope` 恢复为 planner 一等入口；worker 新增
  `request_scope_expansion`，只写归属证据事实交 planner 复核，不自动授权。
- 目标描述命中“全面测试 / 全资产 / 覆盖度”时自动追加覆盖目标；发散模式不会自动追加。

### 范围与预算体验

- 凭据尝试预算支持任务级与战役级覆盖：任务显式值优先，其次所属战役，最后全局；
  `-1`=继承、`0`=不限（仍记账）、`>0`=30 分钟窗口内允许次数。超预算仍按全局
  `ask/deny` 裁决，RoE、审批与证据底线不变。
- 新建任务、任务详情和战役计划可设置凭据预算；任务详情显示当前生效的覆盖值。
- token 预算耗尽改为**默认仅告警并继续**；新增 `task_token_budget_pause`（默认 false），
  显式开启后才在 100% 暂停任务。70/85/95% 收敛提示保持不变。
- planner 新增代码持有的扩面请求处理段：收到 `[扩面请求]` 先核对归属证据，证据成立才
  `add_task_scope` / `add_company_scope`，证据不足则记录拒绝理由；范围外资产仍不直接测试。
- 资产不在任务范围时，意图创建错误会提示 worker 用 `request_scope_expansion` 留证、
  planner 复核扩面，而不是让模型自行猜测。
- 新增任务级/战役级凭据预算优先级、token 预算仅告警与显式暂停的回归测试。

### 授权后渗透 opt-in

- 任务新增 `loot_exec_enabled`（默认 false）。开启后该任务的 agent 工具面才会出现
  `loot_exec` / `foothold_exec` / `tunnel_open` / `loot_upload` / `loot_download` /
  `enum_privilege`；全局 `agent_loot_exec` 仍作为总开关/默认。
- 工具装配按任务上下文判断，任务级 opt-in 不改变全局设置。
- 后渗透工具内部同样按任务开关放行；开启后仍完整经过 RoE、时间窗、停机、拦截规则、
  LLM 裁判/人工审批和证据底线。
- 新建任务表单与任务详情总览可开启；切换写入现有审计中间件（PATCH 任务、actor、时间）。
- 新增任务开关持久化、任务级工具放行和全局开关回归测试。

### 发散探索模式

- 任务新增 `exploration_mode=balanced|divergent`（默认 balanced，现有行为不变）。
- divergent 模式：
  - “全面测试/全资产”不再自动追加 100% 覆盖目标，coverage 仅作参考；
  - planner 使用完整黑板视图，不再只看到有界窗口；
  - no_output 按“有执行轨迹但无写回”处理，可依据 worker trace 续派，
    不直接当作方向失败。
- 创建任务与任务详情总览可切换模式；RoE、时间窗、停机、审批/拦截和证据底线不变。
- 新增任务模式存储、覆盖目标跳过、planner 发散提示和视图切换测试。

### ETag 第一批

- 新增 `writeJSONETag`：强 ETag、`Cache-Control: private, no-cache`、`Vary: Authorization`，
  支持 `If-None-Match` 返回 304。
- 任务列表、任务详情、任务统计、仪表盘、收件箱、待审批/审批历史/SLA、成本汇总接入 ETag。
- 前端 `http()` 增加内存 ETag 缓存：GET 自动带 `If-None-Match`，304 复用缓存正文；
  非 GET 成功或 401 时清空缓存，缓存按 token 隔离并限制 6MB。

### SSE 第二批

- 新增任务状态 SSE：`GET /api/tasks/{id}/events`，按任务共享一个 2 秒快照生产者，
  推送任务 DTO、运行/暂停/目标/在途/LLM 在途/停滞/待审批数。
- 新增审批队列 SSE：`GET /api/intercept/pending/stream`，推送待审批列表、计数与 SLA；
  新建与裁决不再只依赖 5 秒轮询。
- 前端新增 `useSSE` hook；任务详情和审批记录接入 SSE，并保留断线时 5 秒、
  正常时 30 秒的低频轮询兜底。
- SSE 使用快照全量推送，丢帧由下一帧自愈；仍复用现有 sseUrl 鉴权、心跳和代理配置。

### 聊天 SSE

- 新增 `GET /api/conversations/{id}/events`：首次连接发送最新一页消息，随后按游标
  推送新活动帧；每帧带 `id:`，EventSource 重连时用 `Last-Event-ID` 续传。
- 同时推送会话运行状态（running/cursor/has_more），完成或断开均可由前端决定
  是否继续尾部拉取。
- 聊天正文接入 SSE；SSE 正常时不再每秒尾部 HTTP 拉取，断线时保留原
  `pollConversationTail` 兜底。
- 任务状态快照增加 `chat_running`；任务会话页的主 Agent 聊天状态改用任务 SSE，
  断线时回退到 2 秒 `chatStatus` 轮询。

## [0.9.18] - 2026-11-18

### 出口与执行面

- 新增 `GET /api/egress/status`：代理池健康、Clash 最近轮换与任务→出口组绑定；
  设置页展示只读任务出口绑定。代理 URL 去 userinfo，不返回控制器密钥。
- `tunnel_open` 新增 `via_tunnel_id` 多跳：经已运行隧道的 SOCKS 再跳一层，
  校验上游任务/状态/local_port 并本地探测监听；ProxyCommand 走 nc，不引入新二进制。
- 新增 `template=redteam` 报告模板：攻击链→战果动用→AD 路径→检测三态→凭据尝试→
  确认发现→遗留物；不输出凭据明文，DOCX 自动生效。
- SSH 主机密钥改用本次 run 的 `.ssh/known_hosts`（0700），不再使用
  `UserKnownHostsFile=/dev/null`；覆盖隧道、loot_exec、文件传输、enum_privilege、
  foothold_exec。

### OAST

- requestrepo 不可用时自动回退 interactsh：轮询失败进入 5 分钟降级窗口，
  新回调改走 `oast_nuclei_server`（默认 oast.fun，再依次尝试 oast.pro/live/site/online）。
- `oast_poll` 同时汇总 requestrepo 与当前任务的 interactsh 会话，继续按请求 id 去重。
- 自带最小 interactsh 客户端（RSA-OAEP + AES-CTR/CFB 兼容），不引入 ProjectDiscovery
  依赖；oast.fun 真实注册、HTTP/DNS 回调与解密已验证。
- 设置页新增 nuclei OAST 服务器；`oast_mint` 输出 `nuclei -interactsh-url` 用法。

### 运营与知识

- 新增 `GET /api/host-tools/inventory` 与诊断页宿主工具卡片：只读检查 19 个关键
  二进制的存在与版本，缺失项按 required/optional 标记。
- ATT&CK 覆盖接口返回未标注意图与确定性技术建议；覆盖页可一键采纳写入意图
  `techniques`（人工确认，不自动改库）。

## [0.9.17] - 2026-11-18

### 红队执行面（P0）

- 新增凭据工作台：跨任务凭据、可登目标、生命周期（valid/expiring/stale/lost/locked…）
  与复核时间线；「验证」只生成 human 意图，实际登录仍由 worker 在 RoE/审批链下发起。
- 新增据点与隧道面板：据点状态、关联凭据/隧道、最近使用；隧道展示本地 SOCKS、
  监听状态与过期时间，可带理由取消执行。
- 恢复攻击链的 `uses` 边：`loot_exec` / `foothold_exec` / `tunnel_open` / 文件传输
  成功提交后自动记录 `intent --uses--> 战果`，失败/拒绝不写，不参与任何完成门。
- 结构化执行计入凭据尝试预算：按凭据 id 解析目标，口令/哈希计数、私钥跳过；
  执行终态回填 outcome（success 只表示退出码，不等于已验证）。
- 新增 `record_credential_check` 与 `mark_loot_lost`；`credential_checks` 流水与
  `credential_targets` 投影表（payload 仍是权威）。
- 新增 `toolpolicy` 包统一登记动作类工具，派生拦截默认集、动作集、RoE 目标提取、
  痕迹归纳与 `agent_loot_exec` 默认关剔除，并用测试强制覆盖。

### 红队编排面（P1）

- 战役增加目标/范围/阶段/状态/时间窗与 `campaign_phases`；战役 scope 只做展示，
  不写入 `task_scope`、不参与 RoE。战役详情可编辑计划、管理阶段、给任务分配阶段。
- 新增 `GET /api/campaigns/{id}/attack-chains`：逐任务复用单任务攻击链，不合成
  跨 exploration 边；归档/未加载任务列入 missing_tasks，共享资产只作线索。
- 新增通用 `POST /api/tasks/{id}/nodes/{nid}/follow-up-intent`，支持 finding/
  credential/foothold/ad_object/cloud_object/detection；同来源同描述 open 意图幂等复用。
- AD 路径支持「标记已拥有」（需证据，可关联战果写 reaches）与「推进」（生成意图），
  不自动执行、不自动标记；AD hop 增加 from_id/to_id。
- 发现页支持批量复测（单次最多 20 条，逐条返回结果）。
- 新增检测矩阵接口与页面：资产 × ATT&CK 五态（triggered/not_triggered/unknown/
  unmeasured/not_attempted），不合成检出率；支持 CSV 导出。

### 红队情报与检测（P2）

- 检测验证支持人工录入 `POST /api/tasks/{id}/detections`，与 agent 工具共用
  `db.ValidateDetectionResult`；落同一类 detection 节点，origin=human。
- OPSEC 知识库增加 ATT&CK 技术映射，`opsec_notes` 与 `/api/opsec/knowledge`
  支持按 technique 查询；未收录时明确说明「不等于没有日志」。
- 新增 ATT&CK 覆盖接口与 `/function/coverage` 页面：按任务/战役聚合意图状态、
  检测三态、资产与预计信号；不计算覆盖率，未标注不等于没测。
- 新增只读提权枚举 `enum_privilege`：固定 linux/windows/network profile，无 command
  参数，默认关（agent_loot_exec），不包含凭据抓取/持久化，不生成或投递 linpeas。
- 修正 8 个技能文件中不存在的工具引用；新增技能与 planner 提示词防漂移测试。

### 批次 B：通知、验证台账、聚合与分域预算

- 审批待处理写入外部通知事件（finding_id=0，快照带平台内链接）；外部渠道可收到
  「审批待处理：工具名」，消息不复制 tool_input，避免命令/凭据外泄。
- 新增「验证台账」页面与 `GET /api/verification-ledger`：只读汇总 tool_executions，
  支持任务/工具/状态/关键词筛选，作为 PoC 与利用验证的既有事实视图。
- 交付聚合改由服务端生成：`POST /api/deliverables/aggregate` 复用任务报告构建器，
  逐任务生成报告并写入交付物，最多 200 个任务；前端不再逐任务请求。
- 新增公司/战役 LLM 预算：`cost_budgets` 表、`GET/PUT/DELETE /api/cost-budgets`，
  公司详情与战役详情可设置预算与告警阈值；成本卡显示分域预算状态。

### 批次 A：交付、审计与审批运营

- 审计事件纳入存储保留清理：新增 `storage_retention_audit_events_days`，默认 0 = 不清理。
- 新增战役/公司级交付 ZIP：`GET /api/deliverables/export.zip?campaign_id=|company_id=`，
  打包范围内全部交付物的最新版本 + `manifest.json` + `SHA256SUMS`。
- 任务报告正文加入人工「整改建议」；复测结论原本已在报告中，聚合交付会一并带入。
- 审批记录页新增 SLA 指标：待审批数、最久等待、超 SLA 数、近 24h 裁决/平均耗时/超时数；
  新增 `GET /api/intercept/pending/sla`。
- `operator` API 令牌从“等同 admin”收紧为“业务读写、系统配置只读”；设置、令牌、LLM、
  Agent、MCP、技能、工具、存储、诊断、审计等管理面写请求返回 403。

### 资产情报

- 资产新增 `first_seen`、生命周期状态（active/stale/archived）、来源 Provider 与同步批次；
  新增 `asset_sync_batches`、`asset_sources` 台账，旧资产自动回填 `first_seen=last_seen`。
- 资产列表与导出支持状态/来源筛选；新增 `GET /api/assets/export` 服务端流式 CSV/JSON，
  不再受前端 5000 行封顶；资产详情展示来源记录与生命周期。
- CSV 导入创建同步批次并记录每条资产的来源；手动 API 写入标记为 `api`。

### 红队运营

- 凭据工作台支持勾选后批量标记失效（原因/证据必填），逐条返回失败项。
- 检测矩阵支持 `format=csv` 导出资产 × ATT&CK 技术五态矩阵。

### 交付

- 交付物版本导出新增 ZIP：报告 + `manifest.json` + `SHA256SUMS`，可逐项校验。
- 战役/公司聚合交付任务上限从 50 提高到 200，仍保留逐任务进度与失败项。

### 治理与成本

- API 令牌支持 `admin`/`operator`/`read` 作用域；只读令牌只能发 GET/HEAD/OPTIONS，
  写请求返回 403；令牌页面可选择并展示权限。
- 审计事件支持按操作者/方法/路径筛选，新增 `GET /api/audit/events/export` CSV 导出。
- 成本汇总新增公司与战役归属（按任务主公司/首个任务范围与 `campaign_id`），
  仪表盘成本卡展示花费最高的公司与战役；归档用量无归属时只计入全局。

## [0.9.16] - 2026-11-17

### 模型价格

- 修复模型价格表输入模型名时逐字符失焦：表格行改用稳定的客户端 ID 作为 key，
  输入过程中不再重挂载整行。
- 新增按模型配置谷时时段（可配置多个开始/结束区间、IANA 时区默认 `Asia/Shanghai`）
  与谷时输入/输出/cache 读/cache 写单价；未命中任何时段表示全天使用峰时价，支持跨午夜窗口。
- 成本汇总按 `llm_usage.ts` 落在峰时还是谷时选用对应单价，并输出峰时/谷时成本拆分；
  仪表盘成本卡显示近 30 天峰谷花费。归档任务的按日聚合用量没有时段，仍按峰时价估算。

### 资产

- 修复任务描述整段粘贴进目标框时，中文说明被写进 `domain` / `root_domain` / `url`
  的问题：新增主机名清洗（支持 IPv4/IPv6/`*.` 通配），任务目标解析与资产写入层
  同时校验，非法域名直接拒绝并提示修正。
- 清理存量脏资产：19 条合并到已有干净行（迁移 anchors/links 引用）、4 条就地修正，
  并移除 2 条空应用、4 条无任务的测试残留；随后用公共后缀表全量复核，
  root_domain、子域后缀、URL 主机名与端点 method 均无异常。
- 资产表把「端口 / 状态」「标题 / 技术」拆成独立列：端口、状态、标题、技术、ICP；
  IP 资产的开放端口超过 4 个折叠为 `+N`，CSV 导出表头保持导入兼容口径。

### API 令牌

- 支持永久删除令牌：`DELETE /api/api-tokens/{id}?purge=1`；不带参数仍是撤销并保留
  审计记录。页面中有效令牌显示「撤销 + 删除」，已撤销令牌可直接删除，删除带二次确认。

### 仪表盘

- Token 用量增加十亿（B）单位：统计卡、趋势图 Y 轴/Tooltip、成本卡未计价 token 共用。

### 构建

- 显式关闭 Next 16.4 的 agent 升级提醒：AI agent 环境构建命中安全公告时不再以
  `SecurityFatalError` 中止；Next 版本未变，编译与类型检查不受影响。

## [0.9.15] - 2026-11-16

### 聚合交付物

- 交付物页新增「从战役/公司生成」：读取范围内任务报告，拼接为带任务清单的
  Markdown，并保存为交付物第一版。
- 逐任务显示读取进度；报告读取失败会写进任务清单并注明原因，不静默丢弃。
- 单次最多 50 个任务；版本 diff、DOCX 导出与签收继续复用现有交付物能力。

### 公司 360

- 新增 `GET /api/companies/{id}/overview`：汇总公司范围、资产分布、关联任务、
  发现严重度、战果、凭据尝试、公司知识、交付物、最近活动和 CVE/打法线索。
- 新增公司详情页 `/function/companies/detail?id=`，资产页企业列表可直接进入。
- 任务/发现/交付物均复用现有查询口径，不新建平行实体。

### LLM 成本与预算

- 新增 `llm_prices` 模型价格表（输入/输出/cache 读/cache 写，每百万 token USD）；
  `default` 行作为未登记模型的兜底。
- 新增 `GET /api/costs?days=30`：按日/模型/Profile 聚合成本、缓存节省与未计价 token。
- 仪表盘新增 LLM 成本卡：今日/本月成本、预算进度、最高花费模型与近 14 天成本柱。
- LLM 配置页新增「模型价格」编辑；系统配置新增月度预算与告警阈值。
- 月度成本达到阈值后自动进入站内收件箱告警。

## [0.9.14] - 2026-11-15

### 日常操作提速（第一批）

- **列表视图 URL 化**：发现、资产、流量、任务列表的筛选/排序/视图写入地址栏，
  刷新、浏览器前进/后退与复制链接都能回到同一视图；全局头部新增面包屑。
- **发现批量处置**：勾选后可批量改状态/严重等级或删除；撤回、反证闭合、待补证等
  需要附注的状态仍走单条流程，单次上限 200 条并保留失败项。
- **资产详情页**：新增资产详情接口与页面，汇总归属企业、来源任务、直接邻域、
  关联发现与黑板图引用；资产列表、发现表和任务资产页都可直达。
- **跨实体命令面板**：Cmd/Ctrl+J 现在可检索任务、发现、资产、CVE 与打法，
  每类封顶并支持直达；空查询显示最近访问（本地保存）。

### 调查协作与复用（第二批）

- **站内通知中心**：头部 Bell 聚合待审批、任务完成/失败/超时、计划任务失败与发现事件；
  支持未读计数、全部已读与直达对应页面，不依赖外部 IM 渠道。
- **发现协作**：新增负责人、截止日期、CVSS、关联 CVE 与修复建议字段，以及发现评论；
  评论与协作信息在详情页维护，删除发现时级联清理评论。
- **流量证据导出**：选中流量可导出 cURL 命令或 HAR 1.2，默认脱敏 Cookie、
  Authorization、API Key 等敏感请求头；显式关闭脱敏才会输出原值。
- **任务克隆与对比**：任务行可克隆配置（不复制运行态）、另存为任务模板；
  勾选 2–10 个任务可对比状态、资产数、发现数、严重度、实跑时长与 token。
- **任务关系展示**：任务概览展示直接来源任务与派生任务，并可跳转。

### 交付与运维产品化（第三批）

- **交付物台账**：新增交付物、版本、签收记录与版本 diff；支持 Markdown/DOCX 导出，
  可从任务报告带入第一版。
- **可观测性**：新增 `GET /api/readyz` 与 `GET /api/metrics.prometheus`，
  覆盖任务状态、待审批、通知积压、流量条数与 HTTP 分桶指标。
- **API 令牌与审计**：新增长期 API 令牌（明文只返回一次、可撤销），审计中间件记录
  变更类 API 的操作者、路径、状态码与来源；审批裁决额外记录 `decided_by` 与
  `decision_channel`（人工/批量/超时/取消）；Prometheus 可用 API 令牌抓取。
- **知识库双向导入导出**：CVE 库与打法库支持 JSON 导出/导入，导入按编号或
  指纹+手法去重更新。
- **诊断与归档下载**：新增诊断包 ZIP（版本、任务计数、审批/通知积压、最近审计），
  任务归档包可直接下载。

## [0.9.13] - 2026-11-15

### 计划任务日期/时区/启停优化

- 频率新增 `once_at`：可选具体日期 + 时间，只执行一次；执行后计划任务自动停用。
- 计划任务新增动作：`create`（创建并启动任务，原有行为）、`start`（启动指定任务）、
  `pause`（暂停指定任务）、`resume`（继续指定任务）；启停动作可按间隔、每天、每周或一次性时间执行。
- 每条计划新增 IANA `timezone`，默认 `Asia/Shanghai`（北京时间）；daily/weekly/once
  按该时区墙钟计算，前端日期/时间选择器与下次运行时间也按该时区展示。
- 一次性计划使用 nil 下次时间原子停用；暂停/继续动作复用任务控制路径并写
  `schedule_runs`（state=applied/failed）与 `last_run_at`。
- 计划任务表单/列表新增动作、目标任务选择、日期/时间选择器、时区选择与操作回执。
- `create` 动作新增可选「自动暂停日期 + 时间」：任务创建后按同一时区到点自动生成
  一次性 pause 计划并暂停该任务；日期留空时按时间计算运行后的下一次。

### Pojun 第三批：扫描入库 / 审批风险 / argv 规则 / URL 清洗 / 发布溯源

- **扫描器结果入库**：新增 worker 工具 `ingest_scan_output`，支持 nmap XML、nuclei JSONL、
  httpx JSONL、ffuf JSON。文件路径限制在本次 run 工作目录内，256 MiB 文件、64 KiB
  JSONL 行、50k 条目上限；只给模型紧凑摘要，扫描命中记“未验证”fact，不自动生成 finding。
- **审批风险与批量**：pending 接口增加确定性 0–100 风险分与原因；新增批量决定接口
  `/api/intercept/pending/batch-decide`（≤100 条，逐条部分失败）与前端勾选/批量操作。
- **argv 前缀规则**：拦截规则新增 `match_type=argv`（JSON token 数组），只匹配 Bash
  单条简单命令的“程序+子命令”；新增待审批一键 `always-allow`，代码内置危险程序
  denylist，避免“允许前缀=允许任意执行”。
- **资产 URL 清洗**：`normalizeURL` 剥离 `user:pass@` userinfo；归档恢复同样归一化，
  避免历史归档把凭据带回资产表。存量行不自动回填。
- **发布溯源**：release workflow 增加 CycloneDX SBOM、GitHub build provenance
  attestation 与 `workflow_dispatch` dry-run；dry-run 不创建 Release、不推镜像。

### Pojun 技能全量导入与凭据明文保真

- 从 Pojun 导入全部 22 个技能（BLADE 现共 24 个技能目录）。新技能**默认不绑定任何 agent**，
  需在「系统 → Agent → 技能可见性」中手动确认启用；同名技能保留 BLADE 的脚本/授权边界适配，
  仅合并 Pojun 的新流程与 tags。
- 新增 `credential_plaintext_fidelity`（默认开）：凭据节点接口与战果台账/导出直接携带 `secret`，
  方便在凭据页与节点详情中查看并手工验证。关闭后恢复指纹 + 受控 reveal 并留痕。
- 报告与批量交付物仍只印身份/指纹/可登目标，不随该设置输出明文。

### Pojun 第二批能力

- **攻击链续跳提醒**：新的 high/critical finding 会向 planner 投一条非强制 hint，
  提示评估下一跳；不创建意图、不改完成门、不依赖自定义触发器。设置
  `attack_chain_continuation` 默认开，可在安全与策略页关闭。
- **能力速查块**：system 稳定前缀新增可见技能（名称+一句话）与 MCP 服务器
  （名称+工具数）的紧凑索引；MCP 推荐目录沿用既有预填弹窗。完整技能正文仍由
  `Skill(name)` 按需读取。
- **压缩摘要独立模型**：新增 `compactor_llm_profile_id` 与设置页下拉。冷节点摘要
  与上下文压缩可改用独立 LLM；摘要模型的额度/失败不会推进任务主 LLM 的故障转移链。
- **空报告巡检（默认关）**：调度器每 10 分钟领取「已确认但无详细报告」的 finding，
  交给现有 reporter 补写；每条最多 2 次、间隔 30 分钟，`FOR UPDATE SKIP LOCKED`
  防重复派单。设置页可开启。

### 跨任务全局播报

- 新增 `GET /api/broadcast`：跨任务聚合探索节点并回填任务元数据、真实暂停状态与会话归属；
  新增 SSE `GET /api/broadcast/stream`，按节点 id 追库推送，断线时保留轮询兜底。
- 新增「全局播报」页面与侧栏入口，支持状态、发现状态、任务状态、时间范围筛选和节点展开；
  任务详情支持 `?session=` 深链定位意图/槽位/主会话。

### 证据闸与 SRC 领域工具

- 新增证据长度/机械验证/纯版本匹配告警与工具输出逐字回验；`finding_evidence_verify`
  支持 off/warn/block，默认 warn，block 对 critical/high 的关键证据拒收。
- 引入 `auth_request`、`http_probe`、`js_audit`、`api_contract`、`diff_responses`、
  `poc_scaffold`、`http_request`/`session_login` 等 SRC 工具，统一接入拦截/RoE。
- 完整任务报告增加目标达成情况；保存 Pojun 功能分析与第一批实施记录。

### 节点池独占调度

- 任务出口组改为**独占租约**：一个任务同一时刻只占一个可用组，不再按最小负载共享。
  可用组 = 同时出现在 `clash_proxy_groups` 与 `clash_task_endpoints` 中、且有非空代理地址的组。
- 可用组数成为任务运行的硬上限（与可选的任务并发上限取较小值）；超额任务进入现有 FIFO
  队列，空位出现后自动补位。即使并发开关关闭，节点池上限仍生效。
- **暂停即释放**：暂停/排队/终态/删除都会清空 `tasks.egress_group` 并让出组；
  暂停任务不再占用节点池名额。
- 运行任务的组绑定持久化到 `tasks.egress_group`，重启后恢复；启动时仍超额的运行任务
  会转为排队，避免退回全局共享出口。
- 只配置组名、未配置专属 listener 的组仅用于节点轮换，不参与独占调度；开启流量捕获时
  按任务出口隔离不可用。
- 新增任务出口组独占、暂停释放、队列补位与重启恢复测试。

### 低风险平台标识清理

- 导出文件名去掉平台前缀：`tasks.csv`、`approvals.csv`、`assets-YYYY-MM-DD.csv`。
- MCP 客户端 `clientInfo.name` 从 `"blade"` 改为中性的 `"mcp-client"`。
- LLM 网关 session header 的值前缀从 `"blade-"` 改为 `"sess-"`。

## [0.9.12] - 2026-11-12

### 修复

- 旁路会话检查点不再因 `side_question_sessions_check` 约束失败而每个 checkpoint 刷 ERROR：
  触发式 agent 会话同时带 `conv-N` 会话名与 task/exploration 上下文时，写入前把 Parent
  归一成 conversation-only（任务上下文仅用于工具/计量归因，不写这一行）。
  涉及 `sidequestion.Parent.Normalized`、`attachSideCapture`、`SaveSideSnapshot`。

### 目标侧指纹清理

- 资产补全 HTTP 探测不再发送 `blade-enrich/1.0`，改为中性浏览器 UA；可用
  `TARGET_USER_AGENT` 环境变量按客户环境覆盖。
- 自更新请求不再发送 `blade-selfupdate`，使用 HTTP 客户端默认 UA。
- `api-recon` 的 `harvest_static.py` / `spider_mpa.py` 不再发送 `spa-api-recon`，
  改为中性浏览器 UA（同样支持 `TARGET_USER_AGENT`）。
- OAST 回调标记从 `blade<taskID>` / `bladetask` 改为中性的 `cb<taskID>` / `cbtask`，
  避免目标侧从回调 URL 识别平台。
- Norma 依赖升级：`WebFetch` 默认 UA 从 `norma/0.4` 改为中性浏览器，并支持
  `WebFetchConfig.UserAgent` 覆盖（Norma `de8aa8f`）。

## [0.9.11] - 2026-11-12

### 全局战果与凭据台账

- 新增 `GET /api/loot`：跨任务分页查看 foothold / credential / artifact / footprint，
  支持 kind/state/task/company/campaign 过滤；凭据只输出身份、指纹、可登目标，明文不经过该接口。
- 新增 `GET /api/loot/export?format=csv|json`：流式导出同一过滤条件；CSV/JSON 均不含凭据明文。
- 新增 `GET /api/credential-attempts`（分页/CSV/JSON）：跨任务查看账号尝试（主机、账号、工具、
  命令、是否成批、时间）。
- 新增「战果」页面（`/function/loot`）：战果与账号尝试两个 Tab，支持筛选、翻页、CSV/JSON 导出、
  任务跳转；凭据明文仍需在任务内走受控 reveal。
- 数据库补充 partial index `idx_expnodes_loot` 与 `idx_cred_attempts_global`。

### 计划任务运维台

- 新增「计划任务」独立页面（`/function/schedules`）：列表、启用/停用、立即运行、删除、
  下次/上次运行时间与最近任务链接。
- 新增 `GET /api/task-schedules/{id}/runs`：按页读取 `schedule_runs` 触发历史
  （计划时间、状态 created/failed/claimed、任务 id、错误原因）。
- 复用现有调度语义：立即运行是额外一次、不推进排期；停机不追补；停用清空排期而非删除。

### 交付包与报告分发

- 完整任务报告支持下载：`GET /api/report?format=md|docx`。默认行为不变（内联 Markdown）；
  `md/docx` 返回附件并带安全文件名；DOCX 由纯 Go OOXML 渲染，不引入 Chromium/LibreOffice。
- 前端报告页新增「Markdown」「DOCX」下载按钮，复用鉴权 fetch + blob 下载。
- SRC 批量交付不再在 500 条处静默截断：改为全量读取，`srcBatchPlan` 增加 `total`。
- SRC 批量 ZIP 改为临时文件 + `http.ServeContent`，避免大任务把整包常驻内存。
- 交付 ZIP 新增 `manifest.json` 与 `SHA256SUMS`：逐文件 sha256/size、跳过项及原因、
  任务/格式/版本元信息；解压后可直接 `sha256sum -c SHA256SUMS`。

### 修复

- 内置 deferred 工具（如 `close_candidate`）现在会加入会话的 `UnlockSet`：此前有 MCP/技能时，
  `SearchExtraTools` 能查到 schema，但 `ExecuteExtraTool` 会报 “not unlocked in this session”。
  planner/worker/主 agent 统一走 `mergeDeferred` 修复。

## [0.9.10] - 2026-11-11

移植 ARTEX 的统一报告实现：把同一缺陷的重复上报归并成漏洞文件夹，由报告 Agent 在读取
全部成员原始材料后生成一份统一报告；原始 finding 的报告、评级与证据始终保留。

### 新增

- **Report Agent 的统一报告工具**：新增 `search_finding_duplicates`、`get_finding_record`、
  `merge_finding_records`、`suggest_finding_merge`、`get_finding_case`、
  `update_finding_case_report`，默认绑定到 reporter。工具只在当前任务内操作；归并保留全部
  原始记录，疑似分组 2–20 条提交人工确认而不是自动合并；已有案例会被 union 成同一个文件夹。
- **统一报告完整性校验**：保存时必须包含有内容的概述、影响、前置条件、复现步骤、证据、
  PoC、根因分析、修复建议，代码块必须闭合；评级依据必填，评级不得直接取成员最高等级。
- **案例版本与证据新鲜度**：案例 `version` 随任一成员 finding 修改或移出自动前进；统一报告
  保存时 CAS 实际读取的 `version`，`report_version` 记录该版本。成员或原报告变化后旧版本写入
  返回冲突并要求重新读取，不能只换 version 重试。案例详情、列表、「按漏洞」视图会显示
  「统一报告未生成/已更新/待更新」。
- **统一报告导出**：发现页导出新增「同一漏洞文件夹合并为一份统一报告」（默认勾选）与
  「同时附原始子报告」。导出先展开完整案例并冻结成员证据，再合成为一条统一报告记录；
  统一报告缺失或过期时明确标注，并附全部原始证据。Markdown 文件名、CSV 编号、JSON DTO
  都标识案例与成员，zip 内统一报告仍复用已冻结的成员流量证据。
- **Reporter 工作流提示**：仅当 reporter 拥有案例工具时追加统一报告指引（合并须同根因、
  疑似分组需具体共同点、版本冲突重新读取），worker 与关闭流量绑定的环境都不会收到该段。
- **数据层**：`finding_case_version_changed` 触发器跟踪成员变化；`MergeFindingCase` 支持
  已有案例并集并遵守人工否决；`SuggestFindingCase` 保存分组建议；`FindingCaseID` 用于导出
  展开；案例读取补齐成员原始报告。

### 边界

- 未移植 ARTEX 的「历史整理」评审运行（`finding_case_review_runs`）与 `complete_finding_case_review`；
  统一报告由 reporter 在正常上报流程中生成，或由人工在案例对话框编辑。
- 统一报告是独立材料，不覆盖、不删除任何原始 finding 或报告；不改变探索/规划策略。

### 验证

- 新增回归：案例版本随成员修改/移出前进、旧版本保存冲突、空报告拒绝、完整章节校验、
  案例并集与人工否决、Reporter 工具归并/建议/保存/跨任务拒绝、工具播种绑定、导出展开与
  过期提示、原始子报告选项；Go 全仓测试与 `db/server/agent/report` race 通过，`go vet`、
  `staticcheck`、`gofmt` 通过；前端 `tsc`、59 个单测与静态构建通过。


### 探索流程切换为 ARTEX 实现

同一目标上 ARTEX 能完成、BLADE 默认 classic-hybrid 反复打转；本轮把 BLADE 的探索层直接
替换为 ARTEX 行为，而不是继续调参开关。

- **planner 提示词**：默认正文改为 ARTEX 的决策流程（硬底线、0 意图正当理由、
  done/exhausted/blocked 复盘、开局只读探测 ≤3 次、深度优先、2–3 条不同机理路线、
  TodoWrite 串行链、prove_goal 前量化核对）。移除混合骨架、槽位利用率、广度/台账/复盘/
  收官/穷尽/升级阶梯/血缘/意图契约/摘要纪律等代码持有约束块；任务级自定义提示词仍优先。
- **调度**：删除 anti-stall 补派与“连续 3 轮空转自动暂停”、supervisor 定时纠偏、
  穷尽复核、goalless 遗留物收尾门；0 意图只按心跳/图变化继续等待，与 ARTEX 一致。
- **意图准入**：`add_intent` 只保留 summary、parent 类型、资产可见范围与资产拦截校验；
  删除 risk_area/kind/goal_id/uses_loot_ids/depends_on/requires/contract/幂等键/防打转/
  队列上限/批量/开局粒度/收官提醒等门与回执。旧字段仍可解析但被忽略。
- **领取与完成**：Frontier/Count/Claim 不再按 depends_on/requires 过滤，也不再按 owner
  槽位亲和或同逻辑会话互斥拒绝；历史边与 payload 保留为只读数据。完成只由逐 goal
  `prove_goal`（或 goalless frontier 抽干）驱动，无覆盖/深度/遗留物完成门。
- **设置面**：设置页移除探索约束预设、队列倍数、收官审计与 supervisor 控件；旧的
  profile/policy 数据保留但探索层不再读取。授权/资产拦截、guard、任务约束文本、写入栅栏、
  租约/恢复身份、报告与证据功能保持不变。
- **迁移**：启动时把 planner 当前正文切换为 ARTEX 默认（旧版本保留在提示词历史）；已有
  depends_on/requires 意图不再被阻塞，旧任务恢复后会按 ARTEX 顺序执行。

### planner 探索入口补齐

- planner 补回 ARTEX 的三个探索入口：`report_finding`（已确证漏洞可直接登记）、
  `add_task_scope`、`add_company_scope`；老库通过一次性迁移补绑，执行类工具仍不回到 planner。
- 移除 planner 的 policy 提示段与穷尽复核反馈注入（探索层已无 policy/穷尽门）；任务操作
  `constraintBlock` 保留。
- 未删除 BLADE 的战果、遗留物、痕迹、打法库、CVE、AD、opsec、长任务执行等能力；worker
  工具面与写回保持原样。
- 前端同步删除探索策略/约束/审核员/收官审计/队列/穷尽复核相关控件与类型：系统设置「探索策略（全局默认）」、
  任务创建策略覆盖、任务详情探索策略卡、穷尽复核展示及对应 API；授权范围、任务拦截规则、操作约束注入、
  战果/遗留物/痕迹/打法库/CVE 等非探索 UI 保留。

### 主 agent 工具 schema 瘦身

- 新增 `mainDeferredTools`（22 项）：足迹/遗留物补记与销账、CVE/打法/AD/opsec 查询、
  重复漏洞合并、知识沉淀、凭据验证、出口切换等低频工具的 schema 不再随每轮对话发送，
  需要时用 `SearchExtraTools` 取用。
- 报告核心写回保持常驻：`report_finding`、`record_fact`、`report_foothold`、
  `report_credential`、`insert_assets`，以及全部态势查询/意图/提示/目标工具。
- 工具实现与绑定不变；每轮约少 13,700 字符工具 schema。

### worker 工具 schema 瘦身

- 新增 `workerDeferredTools`（18 项）：足迹/遗留物销账、CVE/打法/AD/opsec 查询、
  执行台账的检索/取消、出口切换、候选关闭等低频工具的 schema 不再随每轮 prompt 发送，
  只把名字列进 deferred 块，需要时用 `SearchExtraTools` 取用。
- 高频写回与执行主路径保持常驻：`record_fact`、`report_finding`、`report_credential`、
  `report_foothold`、`report_artifact`、`insert_assets`、`run/wait/get_execution` 等。
- 工具实现、绑定与 capability 不变；每轮约少 11,200 字符工具 schema。
- OAST 未配置、`loot_exec` 关闭时原有的运行期裁剪继续生效。

### planner 工具面精简

- planner 默认绑定不再包含写回/动作类工具：`record_playbook`、`promote_knowledge`、
  `merge_findings`、`rotate_egress`、`list_worker_traces`。实现全部保留：前三者与
  `rotate_egress` 本就在主 agent/worker 上；`record_playbook` 仍绑 playbook agent；
  `list_worker_traces` 保留在工具目录，可按需改绑。
- 只读知识查询继续留在规划层：`lookup_cves`、`lookup_playbooks`、`record_playbook_feedback`、
  `ad_paths`、`opsec_notes`，规划初期即可按资产/指纹查已有打法与 CVE。
- `drop_intent`、`link_intent_source`、`accept_artifact_risk`、`accept_footprint_risk`、
  `list_footprints` 保留在 planner；worker 工具面不变。
- planner 的 CVE 提示段改用只读版（不再教它调用 worker 的 `cve_exploit`）；出口纪律按角色
  区分 worker（可 `conclude_intent`）与 planner/主 agent（只写回说明）；态势提示中的
  翻页工具改为 `search_all_worker_traces`。
- 老库通过一次性迁移 `planner_tools_slim_v1` 解绑上述 planner 默认绑定，不触碰其他 agent。

### 移除被拦退避纪律

- 删除 `backoffDisciplineBlock`（原始终注入 planner/worker 的「403/429/WAF 后如何退避、
  最多重试几次、何时换方向」提示段）。被拦后的处置改由模型结合响应自行判断，不再由代码
  规定重试次数与换向节奏。
- 出口代理纪律段保留（禁止绕过代理、出口不可用时的处置），它对应真实的 IP 泄露风险。

### 移除 P20 探索策略

- 删除 `policy/` 包及意图层策略门、额度快照与拒绝留痕：`add_intent` 只做参数、父节点、
  资产范围与拦截校验，不再按内容或节奏拒绝意图。
- 删除策略端点 `/api/settings/exploration-policy`、`/api/tasks/{id}/policy[/preview|/prune]`
  及 `server/policy_compile.go`；任务创建/计划任务/LLM 任务接口不再接受 `exploration_policy`。
- 任务结构、创建选项、DTO 与数据库读写移除 `exploration_policy`；`tasks.exploration_policy`
  列保留在库中但不再读写，已有快照数据原样保留。
- planner/worker 不再解析或注入策略段；`policyResolver`、`policyBlock`、`SeedRedTeamPolicyDefault`
  与已无调用点的 `RecentPolicyRejects`/`LastIntentCreatedAt`/`CountIntents` 一并删除。
- 前端删除任务列表策略角标、`policy_*` 类型字段、`policy_reject`/`policy_update` 标签与设置页
  「探索策略额外禁止」空行；`policy_blocked` 仅作为历史终态保留，当前代码不再写入。
- 命令门仍可由操作约束（P18）编译成任务级拦截规则；本次只移除探索策略这一来源与全部意图准入。

### 清理执行审核员与穷尽复核

- 删除运行时已无调用点的 supervisor（执行审核员）与穷尽复核实现、引擎字段/注入、设置字段与
  `/api/exploration/exhaustion-reviews` 路由；任务会话列表不再显示「审核 Supervisor」会话与相关活动标签。
- 保留 guard/拦截规则/人工审批（它们不是这两个审核），授权与任务约束不变。

### 验证

- 新增 ARTEX parity 回归：planner 提示/工具面无 BLADE 约束块；add_intent 最小 payload
  直接成功且旧字段被忽略；Frontier/claim 忽略历史依赖与 requires；全仓 `go test -race`、
  `go vet`、`staticcheck`、`gofmt`；前端 `tsc`、59 个单测与静态构建。

### 内置冷咖啡技能

- **内置技能**：新增 `skills/coldcoffee`，由 gpt6-Astra 的冷咖啡词包生成：`SKILL.md` 带激活契约、
  激活页、统一工单与六类父路由；6 个父技能与 80 个叶子放在 `references/` 按需读取。来源、
  适配说明与重新生成命令见该目录 `SOURCE.md`，不要手工编辑。
- **默认可见性**：`builtinSkillVisibility` 把 `coldcoffee` 默认绑定到 `auto`、`pentest`、
  `mainagent`。种子每次启动只补缺失行，用户关掉后不会被复活；其它 agent 仍可在 agent
  编辑器按需开关。
- **激活提示**：`PromptAppend` 为上述三个 agent 追加代码持有的激活提示（仅当该 agent 可见
  `coldcoffee`），不写入 `agent_prompts`；用户改提示词或恢复默认都不会丢，关掉技能后自动消失。
- **升级提示**：页面一键更新只替换二进制，不同步 `skills/`；需要新内置技能时按发布包覆盖
  `skills/` 或重建 Docker 镜像。IDA MCP 不预置；手动接入需 `BLADE_MCP_ALLOW_LOCAL=1`，
  Docker 还要解决容器访问宿主机 13337 的问题。

### 验证（内置冷咖啡技能）

- 新增回归：技能 frontmatter/激活页 golden/6 父 80 叶/无占位符与座位标记、cue 的 agent 白名单；
  `TestOpenSeed` 断言 `auto`/`pentest`/`mainagent` 的默认可见性行存在（不断言 enabled）。
- 生成器 `--check` 防漂移；`go build ./...`、`go vet ./...`、`TestRouteSnapshot` 与
  `BLADE_TEST_PG_DSN=<test-db> go test ./db -run TestOpenSeed` 通过。

## [0.9.9] - 2026-11-10

修复意图结算回归，并把待领队列上限做成系统设置；同时让规划者已丢弃的意图退出默认
探索链路和摘要计数，但保留数据库节点、血缘与审计入口。

### 修复

- **非验证意图结算失败**：非 `verify` 意图的 `validated` 为 nil，`json.Marshal` 得到
  JSON null，`jsonb_array_length('null')` 报 `SQLSTATE 22023`，意图永远停在 running，
  随后被租约回收、被规划者当成陈旧队列覆盖。结算前统一归一为空数组，并在 SQL 中按
  `jsonb_typeof` 保护；新增回归测试覆盖非验证意图正常落终态。
- **续跑意图被规划者删除**：`drop_intent` 拒绝删除带 `resume_after_restart` 的待续跑
  意图；`compactIntents` 同时向规划者暴露 `resume_after_restart` / `resume_slot`，
  避免重启中断的方向被误判为普通陈旧队列。

### 新增与调整

- **待领意图上限可配置**：新增系统设置 `intent_queue_factor`（默认 **4×workers**，
  原硬编码 3×；范围 1–32）。规划者每轮现读，保存后下一轮生效，不需要重启；`intent_queue`
  态势增加 `factor`，`soft_limit` 按当前值计算。`workers` 仍按任务首次启动时固化。
- **已丢弃意图退出默认探索链路**：「探索链路」不再绘制 `state='deleted'` 的意图及其边；
  播报板仍显示「已删除」与删除原因，时间线/`node_detail` 仍可按 id 审计。
- **摘要计数排除已丢弃意图**：`graph_overview.intents_total`、`blackboard_view.totals.intents`
  与任务总览「意图总数」不再计入 deleted；任务 893 的 19 条意图中 8 条已丢弃，显示为 11。
- **冷摘要不再折叠已丢弃意图**：`structuralCold` 跳过 `deleted`，避免已丢弃方向通过
  cold digest 摘要重新进入上下文；历史 digest 正文不做自动重写。
- **不物理删除**：deleted 节点、fact/finding 血缘与审计保持不变，避免 `CancelIntent`
  级联误删独占事实/证据。

### 验证

- `db`、`agent`、`server` 全量测试通过；`go vet`、`staticcheck`、`gofmt` 通过。
- 新增结算空数组、续跑意图保护、队列倍数解析/设置往返、deleted 摘要计数与冷摘要排除测试。
- 前端 59 个单测与静态构建通过；设置页实际 chunk 已包含队列倍数控件。

## [0.9.8] - 2026-11-10

黑板探索的完整性与恢复可靠性：让模型看到的图变化是真实的、断点续跑的执行身份是稳定的、
证据知道自己从哪来以及何时失效。默认行为保持兼容——不填新字段的旧意图、旧调用仍按原规则领取。

### 新增

- **真实变更流**：新增任务内单调的事件日志（节点/边/锚点/发现/证据绑定/豁免/约束），
  事务提交时按探索 ID 升序发布，回滚不出版；纯心跳/租约续期不制造事件。`blackboard_view`
  带 `change_cursor`（`ev1:任务:epoch:序号`），覆盖节点状态更新、边与删除，而不只是新增节点。
  epoch 变化或历史缺段返回 `resync_required`，跨任务游标明确拒绝，不会把「读不到」伪装成「没变化」。
  旧 `after/next_cursor` 保留为节点新增窗口的 legacy 语义，新调用应改用 `change_cursor`。
- **一致快照与完整性契约**：黑板概览、常驻上下文、联合账本、收官审计与图体检都绑定同一
  read-only repeatable-read 快照，不再混用不同时刻的缓存；查询、Scan、`Rows.Err` 失败显式
  返回 unknown，不把失败计成零。各窗口节返回 `complete / truncated`、精确总数与样本数；
  30 秒图体检缓存与账本的 500/2000 行、5 条示例截断不再冒充总数，依赖环按循环强连通分量统计。
  启动恢复中 `ResetRunningIntents` 失败会让任务循环不启动并报出原因，纯警告也如实进日志。
- **稳定恢复身份与写权威**：意图持久化 `logical_session_id` 与单调 `execution_generation`。
  首次领取按现有槽位/每意图设置绑定，之后暂停、跨槽接手、连续重启都沿用同一会话；共享槽位
  的 transcript 以逻辑会话互斥，不会被两条意图同时执行。事实、发现、战果、检测、续租、
  语义结论、验证资产与终态结算都在同一事务里核对 state+owner+generation+session；旧代次晚到
  的写入返回 `ErrStaleExecution`，不落库、不计数、不发送成功通知。正常终态与验证资产、阻塞
  原因改为同一事务结算；异步长任务回调携带提交时的代次，旧回调不能唤醒或回收新 run；
  租约看门狗按代次回收与取消，旧控制句柄不能 detach 新 run。战果/检测/开局事实的节点、锚点
  与血缘边改为同事务写入，不再留下无法归因的记录。
- **证据元信息与关系**：`record_fact` 可选 `evidence_meta`（稳定 claim_key、实际观察时间、
  有效截止、方法、适用资产、类型化的 activity/execution/finding_binding 来源引用）。来源必须是
  本任务或直接关联任务里真实存在的记录；未知时间不伪造。新增 `contradicts`（对称矛盾）与
  `supersedes`（新→旧替代）关系，端点必须是本任务事实、替代不能成环，原件都保留；矛盾/过期/
  被替代只在读取时给标记，不自动判定漏洞真假或写 negative。凭据目标可带实际验证时间与有效
  期限，历史 `verified` 不会被抹掉，也不会被伪装成刚验证过。
- **可选数据前置条件**：`add_intent` 支持结构化 `requires[]`（事实/能力/凭据，AND），可引用
  本任务节点或按明确 claim_key/enables 声明尚不存在的条件。Frontier、可领计数、普通/paused/
  槽位领取与真正领取事务使用同一判定；缺条件时仍是候选方向并返回具体缺项，不误标负面结论。
  能力条件只认正向事实；凭据要求实测时需指定目标并满足时效。不填 `requires` 的旧意图行为不变。
- **可读状态**：节点详情、黑板概览、常驻上下文与 `node_detail` 会显示证据状态（观察时间未知/
  已过期/有矛盾/已被替代）、显式前提缺项、逻辑会话与执行代次；凭据继续只印指纹与脱敏目标。

### 迁移与部署注意

- 新进程的数据库连接声明 `blade.writer_protocol=2`，未声明的旧连接写入图会被数据库拒绝。
  **升级必须先排空旧进程**，不能让新旧写入器混跑；升级前应备份数据库，降级到旧写协议版本
  时不能只回滚二进制。
- 迁移期间以受控 GUC 关闭事件捕获；结构指纹变化会更新 epoch，历史只建立基线，不虚构过去事件。
  子系统需实例独占锁后才迁移，避免旧实例仍在运行时改结构。
- 共享槽位 transcript、classic-hybrid/enhanced 的派单/覆盖/收官/发散规则均未改变；
  `requires` 只对明确填写的意图生效，不构成新的机械探索门。

### 验证

- 隔离 PostgreSQL 上新增回归：反序/跨任务提交、回滚与提前 flush 后写拒绝、旧写协议拒绝、
  epoch/缺段/跨任务游标 resync、并发外部更新下的快照一致性与查询/Scan 错误传播、
  2105 条线索与 505 个战果的精确总数、双次重启会话不漂移与同槽互斥、旧代事实/发现/续租/
  语义/结算/控制句柄全部拒绝、条件在竞争更新后失效时领取重查、凭据历史验证与时效、
  畸形 requires 安全阻断、战果血缘原子性。
- 功能提交的 CI 已通过 Go 全仓 `go test -race`、`go vet`、`staticcheck`、`gofmt` 与 `govulncheck`。
- 前端 TypeScript 检查、node 单测与静态构建通过；本地已完成黑板数据库迁移、任务重载及
  `/api/health` 和前端静态资源验证。

## [0.9.7] - 2026-11-09

补上 0.9.6 重启续跑在**优雅关停**路径上的缺口：标记必须由关停分支自己写，不能指望启动重置。

### 修复

- **优雅关停也标记重启续跑**：进程关停时 `runIntent` 会在退出前把 running 意图 CAS 回 open，
  并等 run 收尾；下次启动的 `ResetRunningIntents` 只重置仍为 running 的行（崩溃/SIGKILL 路径），
  兜不到这些已回退的行，`resume_after_restart` / `resume_slot` 从未写入。关停分支（含领取后
  立即被取消的早退分支）改为调用新增的 `ParkIntentForRestart`，回退 open 的同时直接落续跑标记
  和原槽位；任务删除、暂停、租约回收仍保持原语义，不误标。

### 验证

- 端到端关停用例扩展断言：意图退回 open 时必须带 `resume_after_restart`，`resume_slot` 等于
  原槽位；实测日志输出「因进程关停结束，已标记重启续跑（槽位 1）」。
- 新增 DB 单测覆盖标记写入、槽位值与 CAS 幂等；相关 `db` / `server` 测试、`go build`、
  `go vet`、`staticcheck` 全部通过。

## [0.9.6] - 2026-11-09

重启恢复的一版：worker 优先续跑重启前被中断的意图，而不是先领另一条排队意图从头探索。

### 修复

- **重启后优先续跑被中断的意图**：`ResetRunningIntents` 给重启前仍在 running 的意图写入
  `resume_after_restart` / `resume_slot`；`FrontierForSlot` 优先领取它，worker 用原槽位
  transcript 续跑，而不是先领另一条排队意图重新探索。领取后清除标记。
- **跨槽恢复**：worker 池数量变化后，新槽位也能按 `resume_slot` 找到原槽 transcript。

### 验证

- `db` / `agent` / `server` 全量测试通过；新增重启标记、排序、领取清除与跨槽恢复测试。
- `gofmt` / `go vet` / `staticcheck` 干净。

## [0.9.5] - 2026-11-09

联网搜索与经典 planner 行为的一版：DeepSeek 官方搜索、Brave/DDG 回退，经典模式补回
ARTEX 的防停摆/开局/深度优先骨架；不恢复 BLADE 的广度债、台账、收官审计或 supervisor。

### 经典混合模式

- **补回 ARTEX 的 planner 骨架**：经典模式增加防停摆硬底线（目标未达成且无 open/running
  时必须至少产出一条）、1–3 次开局只读探测（有 worker fact 立即停止）、深度优先与
  2–3 条机理不同路线；一次 `add_intent` 超过 4 条只返回 `batch_warning`，不硬拒。
- **只补骨架，不加账本**：不恢复广度债、探索/通路台账、收官审计、supervisor、复盘硬轮、
  槽位补满或队列背压；增强模式行为不变。

### 联网搜索

- **DuckDuckGo 202**：搜索代理留空时，DDG 优先走平台出口代理（直连 DDG 容易被 202 限流）；
  设置页「测试搜索」与线上工具使用同一套代理回退。
- **opencode Go 不支持服务端搜索**：opencode 网关只做模型推理，不执行 Anthropic
  `web_search` 服务端工具。命中原生网关时自动回退到 DuckDuckGo，失败再回退 Brave 网页
  （均经平台出口代理），不再静默摘掉 `web_search` 工具；`deepseek` 来源在激活配置是
  opencode 时同样回退。
- **MissingSessionID**：`deepseek` 来源复用激活 LLM 配置时，搜索请求现在会带上该配置的
  `CustomHeaders` 与 `SessionHeaderKey`（如 `x-opencode-session`），不再 400。
- **配置名匹配**：opencode / commandcode 搜索配置支持前缀匹配（如 `opencode-gs1` 可被
  `opencode` 来源使用）；commandcode 配置缺失时回退 DDG/Brave 网页，而不是让工具不可用。
- **Brave 网页（brave-html，免费无 Key）**：新增无 Key 搜索来源，抓取 Brave 公开结果页；
  DDG 202 或主后端失败时自动兜底。Bing RSS、Mojeek、公共 SearXNG 实测结果不相关或
  captcha，未接入。
- **DeepSeek 专用搜索配置**：`deepseek` 搜索来源优先使用名为 `deepseek` / `Deepseek`
  （或 `deepseek-*`）的 LLM 配置，找不到才回退当前激活配置；可以专门建一个低成本
  DeepSeek 搜索配置，不影响 planner 的激活模型。建议把该配置标记为「从模型池排除」，
  这样主模型故障转移不会切到 DeepSeek，搜索仍按名字使用它。
- **测试回执**：搜索测试返回 `fallback_from`，设置页提示原后端与回退后的实际后端。
- **搜索工具收口**：planner / worker 不再注册旧的 `deepseek_search` / `deepseek_fetch`；
  搜索统一走 `web_search`（DeepSeek 优先），`WebFetch` 仍是客户端通用抓取，不会被
  DeepSeek 搜索配置接管。

### 验证

- `agent` / `server` 全量测试通过；`gofmt` / `go vet` / `staticcheck` 干净；前端静态构建通过。
- 实测 DeepSeek 官方 `web_search`、Brave 网页和 DuckDuckGo 出口代理回退；经典混合版硬底线与
  态势标题已用 planner 输入回归验证。

## [0.9.4] - 2026-11-08

补齐发现处置与交付预检，增加工作区文件保护、运行体检和短时缓存诊断；同时统一
Token 汇总与实时事件顺序，修复提示词升级保护和覆盖豁免范围。**不改变黑板架构、
经典模式的探索分组、模型配置或意图发散规则。**

### 本次重发补充：缓存计量兼容（Norma v0.5.12）

- 升级正式 SDK：OpenAI 兼容 DeepSeek `prompt_cache_hit_tokens` 与网关
  `opencode.tokens.cache_read`；Anthropic 标准缓存字段缺失时兼容同一网关读取字段。
- OpenAI 流式 usage 按请求内逐字段高水位合并，后帧缺字段不清零，累计值重复/回退
  不双计；新请求与空响应重试独立。标准字段明确为零时不被更大扩展值覆盖。
- 无效/空扩展字段不会破坏标准用量，不猜测未知输入、输出或写缓存扩展的语义。
  新增 BLADE 完整 Provider 路径的流式/非流式回归；不更改请求前缀、模型配置或探索策略。

### 使用与兼容提示

- 本次重发安装包已包含 Norma `v0.5.12`。同名 `0.9.4` 安装包与校验值已重新生成；
  已安装旧 `0.9.4` 的实例通常不会检测到同版本更新，请手动下载新包或从新源码编译，
  并使用本次 Release 的 `SHA256SUMS` 校验。
- 新入口：系统 → **运行体检**（`/system/diagnostics`）。只读指标不会为采样主动请求
  模型或目标；结构诊断默认关闭，页面可开启 10 分钟窗口（最长 30 分钟）。样本仅存进程
  内存，重启即丢失；通过环境变量开启的诊断仍需调整环境并重启后关闭。
- 工作区现有文件写入需要读取返回的 `version`；同名上传先预览并提交确认的
  `expected_versions`。旧脚本若依赖无条件覆盖，应更新调用方式；聊天附件独立命名不受影响。
  这是乐观并发保护，不是对任意外部进程提供全盘写锁。
- 发现处置现在可以填写置信度、反证、补证缺口和撤回原因；SRC 导出有缺项时需要明确
  确认仅下载草稿，原始证据不改写。升级不会猜测回填历史缺失用量或已丢失的追加段。

### 实用功能：处置交付、工作区保护与运行诊断

- **发现处置**：全局列表、任务发现与详情共用状态/置信度表单；排除、补证和撤回要求填写对应依据，不改原始证据。
- **SRC 下载前预检**：先展示报告与证据缺项；有缺项时显式确认仅下载草稿，保留人工决定、不强制阻断导出的原有语义。
- **工作区保护**：读取返回版本，小文件按内容 SHA256 校验，大文件按大小/纳秒修改时间确认覆盖；现有文件写入必须提供版本，同名上传先预览确认。
  写入暂存后原子替换，并在替换前再次检查版本；文本编辑冲突保留草稿，离开/关闭提示未保存内容。聊天上传继续使用独立命名，不受覆盖确认流程影响。
- **运行体检**：新增只读页面，展示资源、数据库等待、活动入库失败、HTTP 与模型延迟指标，并可跳转日志。
- **缓存诊断**：逐调用计量无需录制正文；结构诊断默认关闭，可手动开启 10 分钟窗口，到期自动关闭。
  仅保留进程内近 30 分钟、最多 256 条结构哈希/长度/断点与白名单 usage 数值，重启丢失；不修改请求、模型或探索策略，不存正文、头或凭据。
  首个诊断样本不冒充模型会话首调，无样本/证据不足明确标记原因未知；原始累计 usage 帧不能与计量台账相加。


### 缺陷修复：实时流、提示词迁移与审计豁免

- **活动流乱序漏帧**：同一探索的活动在取得序列 ID 前获取事务级顺序锁；普通活动、
  漏洞跟进事务及意图删除的计量 rollup 共用该锁。SSE 把广播当作唤醒信号，从数据库按
  已提交 ID 补齐记录，先广播较大的 ID 也不会跳过较小的已提交事件；保留有界重放和重连。
- **跨任务历史串入**：历史首页、较早页与首屏引导请求都有独立生命周期；切任务/卸载时
  统一取消，迟到成功、失败、分页和滚动回调不能改写新任务。标记不再复用归零后的数字。
- **提示词升级保留用户追加段**：正文迁移使用 SavePromptWithAppend，保留 append_text；
  新旧迁移共用精确内置正文判定，不再因为自定义正文含“槽位利用率”等词就整份重置；
  读取或保存失败不置迁移完成标记。已丢失的历史追加段不擅自回填。
- **coverage 豁免范围**：只有未指定资产和风险类的豁免才能跳过整个覆盖审计；单格/
  单资产/单风险类豁免只作用于匹配范围，其他失败格与浅资产仍会阻断。审计深度门识别
  精确豁免，但 DoneAreas/覆盖计数不会把豁免冒充实测结果。
- **迟报缓存及累计输出计量**（Norma v0.5.11）：输入、缓存读写和输出逐字段维护请求内
  高水位，仅发增量；start 已报 input 时，delta 仍可补报 cache，重复累计 output 不双计。
  历史缺失用量不自动估算回填。
- **P20 race 竞态**：策略停摆出厂参数改为常量，测试使用独立 Engine 配置，不再修改
  仍在运行的协调器共享参数。


### 修复

- **单任务详情指标**：`GET /api/tasks/{id}` 复用任务列表的指标填充逻辑，Token、
  目标进度、运行中 Worker、漏洞分级与最近活动不再返回未填充的默认零值；
  Token 仍按已结算 `result` 汇总，不重复计入 `usage` 或工具事件。
- **会话 Token 实时汇总**：完成合计、会话边界与最新未结算 usage 从同一数据库快照返回；
  前端按事件 seq 合并，修复轮询先到时重复加、SSE result 先到时暂时少计，以及刷新后漏掉
  未打开 Worker 会话已有的 usage。重复/乱序帧与旧轮询响应不会回退计量水位。
- **无样本命中率**：仪表盘与会话页统一为 `—`（不再把零输入显示为 0.0%）；非有限值不伪造
  百分比，缓存读大于输入显示“数据异常”。

### 排障

- 新增默认关闭的 `BLADE_LLM_CACHE_DEBUG=1`：只记录请求结构哈希/长度、缓存断点位置与原始
  usage 数值，不记录提示词、目标内容、响应正文或凭据。用于区分 Planner 零命中的前缀变化
  与兼容网关迟报字段；本次不更换模型/探索策略，不宣称已定位或修复真实 Planner 全零命中。


## [0.9.3] - 2026-11-06

探索质量与计量正确性的一版：planner 提示词重写瘦身、有界视图可关、兼容网关的输入/缓存
计量修复，并补齐 0.9.2 之后的意图契约与有界黑板视图。

**行为变更（请留意）**

- planner 可编辑正文由 21.7KB 重写为 4.8KB；增强纪律（开局摸底/补位/广度/台账/复盘/
  收官/升级阶梯）全部由代码持有块按开关注入——经典模式装配 34.2KB → 17.2KB，增强
  47.5KB → 30.5KB。正文保留影响正确性的语义规则（意图终态与重派口径、否定观察的
  evidence 门槛、战果 outstanding、量化目标验收、串行链拆链、按需取细节）。
- 首次启动会把**仍是历史内置正文**的 planner 正文迁移到 v3（按 sha256 识别 v0.7–v0.9
  与首版瘦身 v2）；用户自己编辑过的正文不覆盖。领域模板每次启动刷新内置行正文。
- 新增设置「执行与并发 → 态势视图 → 有界黑板视图」，默认开启（与 0.9.2 行为一致）；
  关闭后 planner 每轮预取完整态势、`graph_overview` 无参也返回全量。

### 本次更新

- **意图契约（软）**：`add_intent` 增加可选 `contract`（mechanism / route / produces /
  acceptance / class / estimated_tokens / variant / change_evidence / recheck_of）。
  显式给 `mechanism` 才参与方向去重：同目标 + 同资产 + 同机制 + 同 `variant` 直接返回已有
  意图；要重开必须用 `variant + change_evidence` 说明材料变化。缺省完全沿用旧行为。
- **有界黑板视图**：`graph_overview` 默认返回有界视图（真实 totals 与窗口分离、revision/
  事件游标、路线聚合、活动意图契约），`detail=true` 回到完整态势；新增
  `blackboard_view(after, limit)` 只看增量事件。planner 每轮预取改为有界视图。
- **有界视图开关**：`planner_bounded_view`（设置页「态势视图」）可关闭，关闭后不再裁剪；
  每轮现读，改完对下一轮规划生效。
- **planner 提示词重写**：正文不再引用经典模式被裁掉的字段（intent_queue / breadth /
  leads / ledger / chains），也不再把"硬底线/补满槽位"写进经典模式。
- **领域模板改为组合**：共享正文 + 5 段领域片段（视角/高价值事实/达成判据/方向侧重/
  禁忌），落库仍是完整正文；每份约 25KB → 8.7–11.1KB，改骨架不再需要同步 7 份。
  旧正文与装配结果逐字备份在 `docs/prompts/planner/`（含 v2 与恢复步骤）。
- **兼容网关的输入/缓存计量**（Norma v0.5.10）：官方 Anthropic 在 `message_start` 报输入
  侧，部分兼容网关（opencode 等）start 全 0、真实输入只在 `message_delta`。此前只认
  start，这类部署的 input/cache 恒为 0，会话页「入/缓/出/命中」因此缺失。现在 start 已报
  输入时仍忽略 delta（不重复计数），start 全 0 时由 delta 补齐一次。
- 测试修复：契约用例的 `risk_area` 改用词表内值（`recon` 是 class 标签，不是风险类）；
  序号断言加空格边界，避免全局 id 到四位数时误命中。

### 验证与限制

功能提交：`1a6866b`（意图契约/有界视图）、`3ce485d`（视图开关）、`ac54a60`（Norma 升级）、
`c73e590`（提示词 v3 与迁移）。已在独立 PostgreSQL 测试库通过 agent / db / server 全量
测试与 `-race`，`gofmt` / `go vet` / `staticcheck` 干净；前端 `tsc --noEmit`、43 项单测与
静态构建通过；Linux amd64 本地编译通过。

验证范围限于上述检查：提示词效果未做真实任务集 A/B（尤其"精简版是否降低探索质量"）；
关闭有界视图的 token 成本未量化；缓存命中率取决于网关是否上报
`cache_read_input_tokens`（opencode 的 DeepSeek 端点目前回 0，属上游行为）。

## [0.9.2] - 2026-11-06

探索自由度与 CVE 覆盖的一版：默认回到经典模式，探索约束改为可分组开关；本地 CVE
未命中时回落到公网指纹检索。

**行为变更（请留意）**：升级后默认「经典（约束关）」，0.9.1 默认开启的收官审计、
执行审核员、穷尽复核等探索约束一并关闭；设置页可一键切「增强（约束全开）」或逐组
开启。经典模式保留安全、授权、资产拦截、执行终态、报告证据等门禁，只关闭探索约束。

### 本次更新

- **探索约束分组开关**：新增 `classic / enhanced / custom` 预设和 9 个分组开关
  （开局摸底、派单与补位、广度与横向、探索/通路台账、复盘与收官期、收官审计、
  穷尽复核、执行审核员、深度与线索），默认全部关闭；单独拨动任一组自动切到
  自定义，保存后下一轮 planner 生效。设置页「运行时」提供预设与逐组开关。
- **经典模式行为**：`add_intent` 的队列背压、防打转去重、`risk_area` / `kind` /
  多目标 `goal_id` 校验降为软警告；移除每轮意图上限与策略轮次拦截；planner 态势
  收敛（不再注入 breadth / ledger / chains / scope_surface / intent_queue / leads
  等字段）；槽位补派、空转暂停、supervisor、穷尽复核、收官审计按分组关闭；
  经典模式下零写回正常完成不再判 `no_output`，直接按 done 结算。
- **planner 意图摘要**：禁止把「纪律 / 操作规范 / 速率 / UA / 账号 / 请求上限 /
  与其它意图不重叠」等段落写进 `add_intent.summary`；操作边界统一由约束块和
  策略块提供，摘要只描述要做什么、为什么。
- **CVE 检索**：本地 CVE 库未命中时，`lookup_cves` 回包增加
  `web_search_suggestions` 与公网检索提示，planner / worker 默认启用
  `web_search`；本地命中仍优先，不改变既有匹配结果。
- **会话总计**：顶部「任务总计」纳入运行中会话的最新 usage 帧，不再只统计已完成
  result 行，输入 / 输出 / 缓存命中随运行实时更新。
- **测试隔离**：`llm_profiles` 整表清理只允许在测试库执行，避免本地测试误清
  生产配置；新增 `db.IsTestDatabase` 与对应测试。

### 验证与限制

功能提交：`3c2729c`、`8a9ad39`、`8ebb1c3`、`e17db27`、`d70830f`。已在本地
PostgreSQL 测试库通过 agent / db / server 相关测试与前端单测、静态构建；改动后
`gofmt` / `go vet` 干净。经典模式与增强模式的端到端效果仍需用真实任务集做 A/B，
本版不宣称已完成效率或成本的量化验证。

## [0.9.1] - 2026-11-05

探索充分性的一版：把「该测什么、该往哪打、能不能收」从提示词里的散文，变成平台状态与
可验收的门禁。

**行为变更（请留意）**：收官审计默认开启（`block`）。目标达成但仍有未豁免的缺口时，
`prove_goal` 会被拒收并要求补测或显式接受风险；可在「系统设置 → 执行与并发 → 收官审计」
改为「只提醒」或「关闭」。无目标的一次性任务保持旧行为。

### 本次更新

- 探索台账（广度）：`db/exploration_ledger.go` 把「资产 × 风险类」投影成
  untested / inflight / tested / failed / out_of_scope，并把豁免折叠进去；态势新增 `ledger`
  （状态计数 + top 12 缺口），完整网格走 `exploration_ledger`，逐格接受风险走
  `dismiss_coverage`（理由 ≥10 字，进报告数据缺项）。`coverage_matrix` 与台账共用一次矩阵查询。
- 通路台账（深度）：`db/chain_ledger.go` 由 `uses`/`yields` 边算出据点/凭据的推进状态
  unused / open / attempted / advanced 与阶段 access→privilege→lateral；态势新增 `chains`，
  `chain_detail(loot_id)` 给出下一步建议（asset_neighbors / ad_paths / verify_credential）。
  `uses` 是规划者声明的，字段名 `declared_uses` 如实标注。
- 收官审计：`db/completion_gate.go` 检查未闭合候选、覆盖/深度缺口、未闭合通路、未处理线索；
  `accept_completion_risk(scope, reason)` 显式接受风险，`completion_waivers` 小表记录（不写进
  事实面，避免污染 `unconsumed_facts` 与证据门）；审计拒收后下一轮强制复盘，避免原地重试。
- 串行链断链修复：`add_intent` 拒收指向死态前置的 `depends_on`；态势新增
  `stranded_dependents`（前置永远等不到、仍保持 open，可 `unblock_intent` 拆链），不改成
  blocked 以免制造新的死路。
- 调度小修：带 `uses_loot_ids`/发现父节点的意图默认优先级 7（深度跟进先于广度）；去重对
  「同资产同风险但技术/完成口径不同」放行；连续 3 轮无新收成也触发复盘轮。
- 穷尽复核：输入增加台账失败格与 `chains_open`，提示词补「失败格未处理 / 通路没推进」两条；
  与收官审计共用 `db.CoverageGapSummary`，口径只有一份。
- 可观测性：`/api/metrics` 增加 `exploration`（审计拒收次数、豁免按 scope 分布）；新增只读
  `GET /api/exploration/ledger?task=` 一次返回台账与通路。
- 提示块：`ledgerDisciplineBlock` / `chainDisciplineBlock`（代码持有，旧库的可编辑正文同样生效）。

### 验证与限制

功能提交：`556292e`。本版在独立 PostgreSQL 测试库上跑过 agent / db / server 全量测试与
`-race`，`gofmt` / `go vet` / `staticcheck` 干净；前端 `tsc --noEmit`、43 项单测与静态构建
通过；Linux amd64 本地编译通过。

验证范围限于上述检查：未在本机对真实靶场跑完整任务（收官审计与台账的端到端行为只经过
测试夹具与验收用例）；通路台账的 `uses` 只统计规划者声明，worker 执行类工具不会自动补边；
台账/通路的前端页面尚未实现，只提供只读接口；worker 主动提议下一步（propose_intent）不在本版。

## [0.9.0] - 2026-11-05

漏洞案例与发现视图、探索链路派生、实时流可靠性的一轮；顺带把 planner 开局侦察的观察
变成可写回的图事实。

### 新增

- **资产覆盖图对齐 ARTEX**：覆盖图新增按地址证据计算的 `zone/zone_reason`
  （互联网 / 边界 / 内网），新增「网络拓扑」视图、区域背景、数据库类型图标、
  重置视图、路径高亮与可折叠图例；节点/边沿用原资产库关系，不伪造未验证通路

- **Planner 开局侦察事实写回**：新增 planner 专用 `record_probe_fact`。开局摸底用
  Bash/WebFetch 看到的响应头、跳转、版本、路径等观察，现在可以带 `evidence` 批量
  写入探索图（`source=opening_probe`），再用返回的 fact id 作为 `add_intent` 的
  `parent_ids`，意图从「目标派生」变成「事实派生」。工具只允许 planner 调用且
  evidence 必填，不能写推测、漏洞结论或凭据；执行层仍用 `record_fact` / `report_finding`

- **漏洞案例（P2-7）**：新增 `finding_cases` / `finding_case_members` /
  `finding_case_events` / `finding_case_suggestions` / `finding_case_blocks`；
  支持创建案例、加/移除成员、统一报告与 `report_version` 版本保护；候选评分按
  「同漏洞类型 +2 / 资产重叠 +2 / 名称相近 +1」给出可能重复的发现；可一键生成
  疑似分组建议并采纳/忽略/人工否决（否决过的对不再出现）；统计区分「独立缺陷
  （案例 + 未归并）」与「上报记录」。发现页「案例」对话框支持勾选建案例、查看/
  编辑/下载统一报告、移除成员

### 修复

- **探索链路起点派生**：意图不再生成「目标 --spawns--> 意图」边，统一从事实/漏洞派生
  （顶层兜底连任务起点 origin fact）；目标只保留 origin --spawns--> goal 的初始链，
  达成时由 prove_goal 写 evidence --proves--> goal。启动时幂等修复历史目标→意图边

- **任务列表漏洞列只计有效漏洞**：任务列表「漏洞 严/高/中/低」统计
  `findings.status` 的 `pending` / `confirmed`，候选闭合、已排除、误报/重复不计入
- **探索链路缩略图**：探索链路图默认在右下角显示可平移/缩放的缩略图，可通过
  图例面板的「隐藏缩略图」开关关闭

- **任务复测返回与暂停原因**：复测页打开漏洞详情时携带 `context_tab=retests`，
  返回按钮回到任务-复测页；任务详情在会话/总览上方显示暂停原因（用户暂停 /
  编排 Agent / Token 预算 / 规划穷尽），旧任务无记录时显示「未记录」

- **发现行时间位置**：任务「发现」页与按漏洞列表的时间移到「待处理」状态左侧，
  与 ARTEX 的阅读顺序一致

- **发现页对齐 ARTEX 并隐藏候选闭合**：新增「按漏洞」案例视图（案例文件夹 +
  未归并发现混排，`GET /api/exploration/finding-cases/rows`），默认视图从原始
  上报切到按漏洞；任务发现页也以案例列表为主、原始上报折叠。发现列表、统计、
  任务发现接口与案例统计默认排除 `ruled_out` / `open_proof_gap` 候选闭合以及
  `false_positive` / `duplicate` / `retracted` / `ignored` 已否定记录，只展示
  pending/confirmed 等真实漏洞；显式按这些状态筛选仍可查。补 `finding_cases.updated_at`
  的老库迁移列

- **Planner 待执行队列深度**：`slotUtilizationBlock` 不再只看 `idle_slots`。目标未达成、
  队列未饱和时，本轮新增意图数要补到 `claimable >= soft_limit`（默认 3×worker），
  不再因为“4 个 worker 都在跑”就停止发散；仍受每轮 4 条、队列 3×worker 的成本边界
  约束，重复方向照旧拦截

- **播报板/探索链路只展示已确认漏洞**：`report_finding` 默认把漏洞记为
  `pending`，但探索节点 state 直接写 `confirmed`；候选闭合又会产生
  `ruled_out` / `open_proof_gap` 节点。之前播报板和探索链路按节点 kind 全量展示，
  未确认候选、已排除项都显示成「漏洞」。现在两处都按 `findings.status` 过滤，只有
  `confirmed` / `resolved` / `fixed` / `risk_accepted` 才作为漏洞出现；候选仍在
  「发现」页做 triage。播报板的邻居引用和边也同步隐藏未确认 finding。

- **实时流「必须刷新页面」**：同源 EventSource 之前只靠 `blade_token` cookie 认证；
  cookie 因换 host（localhost / 127.0.0.1 / 反代域名）、清理站点数据或旧版本登录而
  缺失时，普通请求仍能用 `Authorization` 头正常工作，SSE 却静默 401 并无限重连——
  表现为页面不更新、刷新后才看到新内容。现在 `sseUrl` 始终携带 `?token=`（服务端
  只对 `Accept: text/event-stream` 的 GET 接受），根布局挂载时也会把 cookie 与
  localStorage 里的 token 重新对齐

- **实时流式会话不自动跟底**：任务会话页与聊天页的内容增长会触发浏览器 scroll
  anchoring，把「是否在底部」误判成 false，之后流式更新不再自动滚动。现在内容容器
  关闭 `overflow-anchor`，并用 MutationObserver 兜住「只改文本节点、不换数组引用」
  的流式更新；程序化滚动期间忽略 scroll 事件，用户主动上滑时仍不会被拽回底部

## [0.8.9] - 2026-11-05

探索图与知识回流的一轮：线索与事实语义进图、复盘轮成为节律、死依赖可见、跨任务知识自动沉淀，审核输出解析加固。

### 新增

- **执行审核员可手动关闭**：系统设置 →「执行与并发」新增 Supervisor 开关与审核周期
  （60–1800 秒），关闭后不再调用审核模型、不再下发纠偏；改完对下一个周期生效
- **任务列表备注列**：任务表在「名称」之后新增「备注」列，支持行内编辑/清空
  （≤2000 字，Enter 保存、Esc 取消、失焦保存）；`PATCH /api/tasks/{id}` 支持
  `remark`，任务 DTO 回传该字段。参考 ARTEX 的 RemarkEditor 交互
- **线索通道（lead）**：`record_fact` 支持 `leads`（本意图之外的具体线索，每条事实
  最多 8 条）；`add_intent` 支持 `converts_lead_ids`，新增 `dismiss_leads`；态势新增
  `recent_leads` / `leads_total` / `leads_open` / `leads_converted`。lead 状态由
  convert/dismiss 显式决定，不靠「来源事实有没有子意图」猜
- **事实语义**：`record_fact` 支持 `polarity`（positive/negative/inconclusive）、
  `enables`（credential/foothold/access/info/surface）、`limitations`；态势新增
  `capabilities` / `ruled_out` / `unconsumed_facts`（只催办正向与存疑事实）
- **图可读性**：意图的 `parents`/`yields` 增加 `parent_kinds`/`yield_kinds`；新增
  `folded_facts` 冷区事实索引与 SQL 真计数；`stopped` 意图进入 `recent_done_intents`
  与 `folded_intents`
- **意图假设与验收标准**：`add_intent` 支持 `hypothesis` / `success_criteria` /
  `stop_condition`，随意图落库并在态势里带出
- **态势减负**：`breadth.top_gaps` 每资产只展示最贴合的两类风险类（完整矩阵仍走
  `coverage_matrix`）；`recent_facts` 增加 `detail_len`/`has_evidence`，未消费事实带
  围栏后的 detail 摘要
- **种子意图对齐开局摸底**：`seed_first_intent` 开启时改为下发 discovery 开局意图
  （指纹/robots/首页 script/后台入口跳转），不再写「完成任务目标：…」这种泛化目标
- **复盘轮（合成节律）**：每 5 个普通轮或新增 ≥4 条事实后，规划轮切为复盘轮——
  只读节点详情/轨迹，用 TodoWrite 写 3 条候选路线，`add_intent` 最多 3 条；两次复盘
  之间至少 3 个普通轮，没有在跑/可领意图时不进复盘
- **死依赖可见化**：`graph_overview` 的 `blocked_by` 对「前置已终态但不是
  done/negative」的依赖标 `dead: true`；图审计新增 `dead_dependency`
- **资产登记自动转凭据**：`insert_assets` 的 `auth` 含 secret 时自动建 credential 节点
  （`verification=unverified`、`source=asset_registration`、低 confidence，按
  kind+username+secret 去重），不再依赖 worker 记得再调 `report_credential`
- **验证链提示**：`verify` 意图若只是单点检查（没有「先…再…/命中后…」），回执带
  `chain_warning`，不硬拦
- **图健康回流**：`graph_overview` 新增 `graph_health`（8 类审计计数 + 前 3 条问题，
  30 秒缓存），依赖环/饥饿/死依赖/过期租约不再只躺在启动日志里
- **真计数与游标**：overview 新增 `intents_total`/`edges_total` 与窗口提示；
  `folded_intents_total` 改用 SQL 真计数；`blocked_intents_total` 改为全量
- **审核员重复判定校准**：`Repeated` 改为「工具 + 参数 + 结果」三元组一致才计数，
  同入口不同 payload/参数/编码的变体枚举不再算原地打转
- **广度义务热线索例外**：有新材料性线索（confirmed finding / open gap / 新凭据）时，
  一条深度意图可抵一条广度义务，同一资产债最多延后 2 轮
- **公司知识自动沉淀**：任务收尾/暂停时把 confirmed finding、ruled_out 结论与
  observed 否定事实沉淀到 `company_knowledge`（按 source_task_id+node_id 幂等），
  同公司后续任务在态势里可见
- **DeepSeek 直连搜索**：移植 ARTEX 的 `deepseek_search` / `deepseek_fetch`（任意
  profile 可用、一次调用返回正文、可配独立出口代理），仅在 WebSearch 选 deepseek
  且有 key 时注册

### 修复

- **审核员不再因「越界」判断打断探索**：授权范围由平台 RoE/命令门判定，不由审核员
  LLM 判断。模型若仍以「越界/未授权/第三方/范围外」为由要求停止，只记一条审核观察，
  不下发 steer；真正越界的命令由命令门拦截
- **OAST 任务标记按数字边界匹配**：任务 9 不再把任务 99 的回调（`/blade999-other`）
  算成自己的；标记后必须是非数字才算命中
- **审核员输出解析过脆**：`ParseSupervisorVerdict` 现在支持 ```json 围栏、前后说明
  文字、顶层数组、单条对象、字符串内的括号；空输出单独报错。解析失败时服务端用
  「只输出 JSON 对象」自动重试一次，仍失败才记「审核失败（本轮不纠偏）」，不再把
  一次格式抖动当成审核故障
- **`conclude_intent` 零写回提醒**：本次 run 有动作但零写回时，收尾回执提示先写回
  事实/凭据/发现（不硬拒，避免续跑意图误判）
- **`stopped` 意图在态势里不可见**：被终止的方向会被当成「没派过」重派；现在
  `recent_done_intents`/`folded_intents`/`done_intents_total` 都计入 `stopped`
- **种子意图绕过开局摸底**：有种子意图时 planner 首轮被跳过，worker 直接拿泛化目标
  开跑；现在种子本身就是一条具体的 discovery 摸底意图

## [0.8.8] - 2026-11-04

规划与深度的一轮：首轮先摸底再派单，意图必须点名具体入口，穷尽声明要拿得出深度证据。

### 新增

- **开局摸底协议**：任务首轮不再被槽位利用率逼着在零事实下派满风险类意图。开局轮
  （图上还没有任何意图）改为先做 1–3 次只读请求（响应头、跳转、robots、首页
  script 与后台入口），再把观察到的具体入口写进首轮意图；开局轮允许 0 意图，也不
  承担槽位利用率与广度义务。例外只给前两轮，第三轮起恢复硬底线
- **意图粒度门**：`add_intent` 拒收只有风险类、没有具体入口的 summary（路径 /
  主机 / 参数 / 版本 / 节点 id 任一即可）。开局轮硬拒并给出改写范例；中后段放行，
  但在回执里带 `coarse_warning` 留痕
- **穷尽复核的深度证据**：穷尽声明新增「资产 × 风险类 → 意图数 / 事实数」投入面，
  复核员据此识别「每类只取了一次样」的浅层穷尽
- **审批裁判可见脚本内容**：此前裁判只看得到工具参数，`bash probe.sh`、heredoc 生成
  脚本、`sed -i` 改文件的实际内容对审批完全不可见。现在静态解析 shell 命令
  （`bash x.sh` / `sh -c` / heredoc / `sed -i` / `python -m`），把路径、大小、
  SHA-256 与源码附进审查输入；只做静态展开，不执行任何东西。路径含动态展开、读到
  一半、超过 1 MiB 或超过 8 个文件时标记为不完整，按
  `llm_judge_incomplete_script_action`（默认交给模型，可选一律转人工）处置
- **裁判失败重试**：拿不到终态裁决（模型出错或输出解析不了）时按
  `retry_count` / `retry_interval_ms` 重试（默认 2 次 / 1 秒，上限 20 / 1 小时）。
  deny/ask 是结论不重试；每次尝试各自带超时，父上下文取消立即中断。结构化裁决的
  解析移进重试循环，解析失败算一次失败尝试
- **实际运行时长**：任务新增 `active_run_seconds` / `run_segment_started_at`，
  暂停、排队与终态都会自动结算当前段。任务列表在墙钟时长旁并列显示「实跑」
- **系统资源指标**：`/api/metrics` 新增 `system` 段（CPU、内存、根盘与数据盘），
  只读 cgroup/proc；非 Linux 或读不到时 `supported=false`
- **新会话自动标题**（默认关）：首条消息落地后异步生成短标题，只读用户输入、
  清洗成单行、CAS 写回（用户改过名不会被覆盖），失败静默
- **每任务并发覆盖与任务备注**：建任务时可指定 worker 数（0 = 跟随全局，上限 50）
  与备注（≤2000 字）。并发覆盖只在首次启动固化，不影响已在跑的槽位

### 修复

- **脚本快照的解释器身份判定跨机不稳**：旧判定要求 `sed`/`cat` 解析结果恰好是
  `/bin/<name>` 或 `/usr/bin/<name>`，宿主布局一变（CI、`/usr/local`、容器）就把
  快照退化成 incomplete，CI 因此变红。改为 PATH 解析 + 跟随符号链接 + 同名 basename
  + 原生魔数；相对路径（`./sed`）仍然拒绝
- **开局轮被 schema 细节白烧调用**：`add_intent` 漏填 `risk_area` 不再把整批意图退回，
  按 summary 推断风险类并在回执里说明（显式填写优先，填错仍报错）；`intents` 字段
  说明补齐 `goal_id` / `kind`，开局段要求一次带全字段
- **探索策略把「不脱库」当违规**：单字否定（不 / 未 / 无 / 非 / 勿 / 免 / 别）紧贴
  命中词时按否定语境放行并留痕；正向提及仍然硬拒
- **穷尽声明不再随手可发**：还有 `open_proof_gap` 候选未在 reason 里逐条点名时拒绝
  穷尽；复核否决后冷却两轮，冷却期内直接返回，不再消耗复核轮次（实测有任务在 25
  分钟里连声明 5 次）
- **worker 否定结论门槛**（代码持有）：否定前需走完编码 / 参数位置 / 路径 / 认证前提
  等变体，并在 fact detail 写明试过的变体与目标反应；被 WAF 或登录墙挡住按外部阻断
  记录，不记为 negative
- **worker 会话粒度开关**：`BLADE_WORKER_PER_INTENT_SESSION=1` 可切换为按意图独立
  会话（ARTEX 的做法），默认仍按槽位复用历史
- **限流此前没有真正生效**：`RatePerSecond/RatePerMinute` 交给 SDK 的 token bucket，
  它允许整窗突发、只统计逻辑 Stream 调用，SDK 内部的连接重试与空响应重试完全绕过
  ——配了 10/min，一分钟仍可能打出 30 个请求。现在限流挂在 HTTP RoundTripper 上，
  每一次真实请求都计数；限流器按 profile 跨 provider 重建存活，改配置不会重置配额
- **出口探测可被指向内网**：健康检查与出口 IP 查询的 URL 是用户可配的，此前只校验
  scheme 与 Host。现在拨号阶段按真实 IP 拒绝环回、链路本地、未指定与组播（防 DNS
  重绑定），跨主机重定向一律拒绝、同主机最多 3 跳；RFC1918 放行（内网自建探测服务）

- **重启窗口把黑洞代理冻结进整轮 Bash**：代理池启动时是 fail-closed（先置
  `127.0.0.1:9`，首探成功才放行），这个窗口约 1 秒。此前在窗口内领到意图的 run 会把
  黑洞地址快照进整轮 `BashEnv`——平台 1 秒后已经恢复，这一轮却全程连不上，只能按出口
  纪律以 blocked 交回（任务 26 实测）。现在：
  - run 启动/每次工具调用解析出口时，先等代理池**首探完成**（有界 10 秒），再取地址
  - Bash 的代理环境改为**每次工具调用现取**（Norma v0.5.9 `BashEnvFunc`），运行中出口
    恢复/切换后，下一条命令立刻用上新值，不再冻结整轮
  - P13 托管长任务的 env 解析同样先等首探
- **worker 无法如实声明「平台阻断导致没测成」**：`conclude_intent` 之前只接受
  negative / out-of-scope，worker 说「以 blocked 收场」只是文字，落库仍是 done（因为
  写回了 fact），覆盖矩阵会把它当成已测。现在新增 `blocked` 语义（note 必填，写清
  外部阻断类型与证据），正常结束时意图如实落 blocked、覆盖矩阵记「未测成」；出错/超时
  仍压过它

## [0.8.7] - 2026-11-04

执行层的一轮：新增定时「执行审核员」盯住跑偏的 worker，节点引用统一到全局 id，
出口黑洞不再让 worker 卡死。

### 新增

- **执行审核员（supervisor）**：每个任务一条独立的审核循环（默认 3 分钟一次，可在设置里
  调 60–1800 秒或关闭），抽查在跑 worker 的最近轨迹，判断它是否还在做意图要求的事。
  - **输入取活动记录而非 worker 自述**：任务总目标、未达成目标、每条在跑意图的最近
    15 步动作（工具调用 / 结果 / 失败 / 助手正文），外加 Go 侧预计算的重复动作计数、
    失败结果数与已写回产出
  - **判据**：原地打转、与意图无关、与任务目标无关、越界、空转、该收不收、被平台/环境
    问题缠住；明确写了「方向不够高效不算偏离」「不确定就判在轨」，避免频繁误打断
  - **处置**：判偏时走已有的 steer 通道下发纠偏指令（worker 在下一步工具调用前收到并
    重新规划，不打断、不丢上下文），归属标注【审核员实时纠偏】，与规划者/人工区分
  - **防误伤**：同一意图冷却 5 分钟、最多纠偏 3 次；模型编造的意图 id 直接忽略；审核
    调用失败只记日志、本轮不纠偏
  - **省成本**：只在「有在跑意图且轨迹有新增」时才真正调模型；任务暂停/收尾/删除时跳过
  - **查看面**：任务详情会话页新增「审核 Supervisor」会话（排在规划 Planner 之下、系统
    审计之上），逐轮可见审核输入、模型原始输出与下发的纠偏指令。历史走
    `session=supervisor`，SSE 按 worker 实时分派
  - 用量单列 `supervisor` 档，便于把审核开销与规划/执行分开看

### 变更

- **节点标识统一为全局 id，去掉任务内序号**：此前态势、常驻索引、去重回执、覆盖矩阵与
  报告里同时出现「序号」和「id」两套编号（`goal-1` vs `goal-2547`、`#3（id 659）`），
  模型会拿叙事里的序号去调工具，在 VPS 上找错节点。现在所有面向 agent 与报告的引用
  一律只用全局 id，叙事与工具参数是同一个数
  - `graph_overview` 的 goals / intents 不再带 `seq` 字段
  - 常驻上下文索引（压缩后仍在的那份）用 `intent-<全局 id>`，并明确说明
  - 去重/防打转回执、覆盖矩阵的意图引用、报告的节点与意图引用统一为全局 id
  - `folded_intents` 的摘要键从 `s` 改名为 `summary`（单字母键容易被误读成序号）
  - 界面上的 `worker_seq`（显示 "Worker #N"）保留——它只给 UI 用，永不进入 agent 输入

### 修复

- **worker 卡在出口黑洞 `127.0.0.1:9` 上无法自愈**（任务 25 的 work#4 实测卡了 26 分钟，
  最后靠 planner 人工 steer 才纠正）：代理池把出口置为黑洞地址后，worker 的 Bash 全部
  `exit 7 / HTTP 000`，但没有任何机制告诉它"这是平台侧故障"——于是它花几十轮去诊断
  （ping 代理、扫本机端口、找别的代理端口），并且因为判据只认完整 URL `http://127.0.0.1:9`，
  连平台自己的自愈检测都识别不到 curl 的 `127.0.0.1 port 9` 写法。现在：
  - 工具输出里出现黑洞地址（完整 URL / `127.0.0.1:9` / curl 的 `127.0.0.1 port 9`
    三种写法都认）且平台当前出口确实阻断时，**立刻触发一次代理池复查**（不等 30 秒 tick），
    并写一条说明「这是平台侧故障、不是目标问题、不要用 rotate_egress、不要直连」的系统活动
  - 出口恢复时给在跑任务留一条「出口代理已恢复，可以继续」
  - worker 提示词的代码持有段明确列出黑洞地址的含义与正确应对（停联网、先做离线活、
    只能联网时以 blocked 收场），不再把诊断代理当成工作内容

## [0.8.6] - 2026-11-03

浏览器工具可用性与授权范围判定的收口：Playwright 改为 headful、deferred 工具的多词
查询不再零命中，范围门不再把 shell 变量当成越界主机；此外补上了「穷尽」前的深度门
与独立复核看门狗。

### 修复

- **shell 变量不再被当成越界主机**：`curl https://games-island.eu$p`、`https://$h/`、
  `https://${h}/x` 这类命令里，目标抽取会把 `$p`/`$h` 一并吞进主机名，得到
  `games-island.eu$p` 这种根本不存在的 host——与任何 task_scope 行都不匹配，于是
  完全合法的请求被判「越界」并要求审批（VPS 实测）。
  现在：主机名遇到 shell 展开字符即截断（`games-island.eu$p` → `games-island.eu`）；
  同一条命令里的简单变量赋值会被展开（`h=x; curl https://$h/` → `x`）；整段都由变量
  构成时无法静态判定，按「抽不出目标」处理（不拦），而不是判越界
- **浏览器 MCP 工具被误判为不可用**（依赖 Norma v0.5.8）：`SearchExtraTools` 对空格分词
  做严格 AND，要求同一条 name+description 同时包含全部 token。模型很自然地一次问多个
  工具名（`"chrome-devtools navigate_page new_page list_pages"`），没有任何工具能同时
  命中，于是整条查询零命中，模型据此断定「deferred 浏览器工具不可用」——实际
  playwright / chrome-devtools 装配正常（worker/planner 各 57 个工具）。
  现在零命中时退化为按命中 token 数排序的近似匹配（最多 12 条）；真正调用仍需
  `ExecuteExtraTool` 指定确切名字，完全无关的查询仍然零命中

### 变更

- **Playwright MCP 改为 headful**：去掉 `--headless`，并加 `--no-sandbox`（这台机器的
  Chromium 沙箱起不来，不加会直接挂住）。headful 是应对 WAF 挑战页/JS 指纹所必需的；
  内置 `browser` MCP 的 seed 默认同步去掉 `--headless`

### 新增

- **穷尽复核看门狗**：planner 声明「策略内已无可行方向」时，暂停之前先由一个**独立的
  只读裁判**核对证据。硬门只能数「有没有碰过、碰了几类风险」，判不了「这条证据是否
  真的排除了这个方向」——实测里最常见的误判是把工具失败/超时/WAF 拦截/no_output 当成
  否定结论。裁判只做这一件事，不重新规划
  - 判「证据不足」时不暂停：把具体不足点写进时间线并下发给下一轮 planner（明令本轮
    不得再声明穷尽），2 秒后重新唤醒
  - 复核员不可用（模型故障/超时）按「证据不足」处理：看门狗挂了就放行穷尽，等于它
    最需要的时候恰好不在。连续 2 次判不准确后放行，避免看门狗自己把任务卡死
  - 用量单列 `exhaustion-review` 档，便于把看门狗开销与规划/执行分开看
  - **查看面**：任务详情「总览」新增「穷尽复核」卡片（通过/未通过、结论、具体不足点、
    时间），数据来自新端点 `GET /api/exploration/exhaustion-reviews`。复核结论此前只是
    混在活动流里的普通系统记录，任务跑到上百轮之后没人找得到
- **深度门：广度达标不等于测透**。breadth 的 `debt`/`pct` 只回答「有没有碰过」——
  一个资产只要有一类风险终态就从 debt 里消失、pct 变成 100%，另外十几类完全没碰也
  看不出来（任务 22 实测：22 条意图集中在 3 个资产上，其余各测 1 类就再没人管）。
  新增 `ExplorationStore.DepthGaps` 与态势里的 `scope_surface.shallow_assets`
  （每个资产的已终结/未碰风险类），阈值 `DefaultDepthAreas=3`
- **`mark_strategy_exhausted` 增加第三道硬门**：范围内还有「只终结了 1~2 类风险」的
  资产时拒绝穷尽，并点名资产与缺失的风险类。显式判为 `out-of-scope` 的按已处理算，
  不会永久堵死收官
- 提示词（v12 重刷）：深度优先于收官；三道门被拒时按回执点名的资产去派意图，
  不要改写措辞重试

## [0.8.5] - 2026-11-03

测试范围与横向推进的一轮：同一注册域下的资产自动进入范围，正面打不进去时 planner
被强制先去看范围内的其它同主体资产，「同根子域还没发现过」也不再允许宣告策略穷尽。

### 新增

- **同主体资产自动入范围**：同一注册域（eTLD+1）下的资产在登记时、以及每轮规划开始时
  自动纳入本任务测试范围（`source=auto`，理由写明"同注册域"）。判定依据只有一条——
  同一个注册域，这是 DNS 层面能自证"属于同一主体"的最强信号；不同根域一律不动，
  仍要显式授权（company / icp / 人工 add_task_scope）
- **横向推进成为硬约束**：planner 态势新增 `scope_surface`（范围内注册域 + 同根域下
  **一条意图都没派过**的资产及其总数）；正面受阻时按代码持有的横向纪律先换同主体资产；
  `mark_strategy_exhausted` 在还有未试过的同根资产时会被拒绝，并点名这些资产
- 目标拆解提示词补一句：用户要求"纳入子域名/横向推进"时**不要**把范围放大成根域，
  同根资产由系统自动纳入
- **同根子域发现成为穷尽的前置条件**（判定按主机去重，不按资产行数：同一主机下几十条
  endpoint 不说明还有别的站点）：态势里的 `scope_surface` 增加
  `subdomain_discovery_pending` 与 `discovery_hints`（可直接用的 `domain=` / `cert=` /
  `ip=` 表达式）。同根域在资产图里只登记了目标主机本身时，`mark_strategy_exhausted`
  会被拒绝并提示先做发现——「没找到别的资产」不等于「没有别的资产」（任务 18 就是
  这种形状：范围里只有 www.vaticanum.com，资产图里一个兄弟都没有）

## [0.8.4] - 2026-11-03

作业时间窗不再隐含依赖部署机时区：窗口可以指定 IANA 时区，页面上同时给出服务器本地时间
与窗口时区时间，跨时区部署（VPS 加固脚本会把机器设成 UTC）时不会再出现"明明在窗口内却
被拦"。

### 新增

- **作业时间窗可指定时区**：新增设置 `intercept_scope_hours_tz`（IANA 名，如 `Asia/Shanghai`；
  留空 = 跟随平台所在机器，保持旧行为）。此前窗口固定按进程本地时区判定，而
  `deploy/vps-hardening.sh` 会把 VPS 设成 UTC——页面上写 `09:00-18:00` 实际在北京时间
  17:00–次日 02:00 生效。时区写错在保存时即被拒绝（与窗口格式同一套校验）
- **窗口状态可见**：设置页显示服务器本地时间与时区，并在窗口时区与服务器时区不一致时
  醒目提示；安全横幅与拒绝回执同时给出「窗口时区时间」和「本机时间」，跨时区部署时
  不必再猜为什么"明明在窗口内却被拦"

## [0.8.3] - 2026-11-02

出口安全与可用性的一轮：目标连接持续不可达时也会自动切换 Clash 出口（此前只认 WAF
挑战页），命令显式绕过代理时转人工审批，未配置代理时在任务时间线上明确提示直连风险。

### 新增

- **目标不可达也自动切换 Clash 出口**：出口 IP 被目标侧防火墙静默丢弃时，代理端口本身
  仍是健康的，原有的 WAF 检测与代理池健康检查都不会切换。现在连接层持续失败（超时 /
  DNS 失败 / 代理网关 502、504 / 探测脚本的 `code=000`）连续两次即自动换出口；
  `connection refused` 明确排除——端口关闭说明包已抵达目标，换出口没有意义，
  端口扫描也不会因此误触发
- **命令绕过代理转人工审批**：`--noproxy`、`NO_PROXY=*`、清空或 `unset` 代理变量、
  `curl -x ''` 等显式直连写法会以真实 IP 访问目标并绕过留痕。这类 Bash/shell 命令现在
  会被平台拦下并请求人工审批（120 秒未响应默认拒绝）；目标纯为本机地址时放行
- 三个执行 agent 的代码持有段新增「出口代理纪律」，遇到不可达先复测连通性、不要原样重放
- 未配置任何出口代理时，任务时间线首次运行会提醒「目标流量将直连」

## [0.8.2] - 2026-11-02

热会话配额修复的补完，以及「策略封死」判定的两处误判。本版针对的是 0.8.1 里仍有概率
出现的策略封死：根因不在单一判定，而是**规划轮实际使用的对象**与**停摆判定的输入**。

### 修复

- **热会话复用要重置会话绑定的 ToolSet**：`agentcore.Session` 的 registry 在
  `NewSession` 时固定，热会话复用时模型调用的是首轮 ToolSet 的闭包。0.8.1 只对每轮
  新建的 ToolSet 调 `BeginRound`，模型实际使用的那个实例 `intentsRound` 从未清零：
  额度跨轮累积到 4 之后，`pace:round` 把后续每一条意图都拒掉，连续空轮即被判策略封死
  （任务 19 实测：08:45 后零新意图，08:50–08:54 全是配额拒绝）。现在热会话与其
  ToolSet 一起 park/take，复用轮直接在该对象上重装依赖并重置轮级状态；没有配套
  ToolSet 的热会话直接丢弃，走冷路径
- **策略停摆只认「方向被禁」**：`policy_reject` 里混着方向禁用、配额/节奏
  （`pace:round/open/total`）与否定语境放行（benign）三类记录，此前一律计入停摆窗口。
  一次调度节奏问题因此会被写成「策略内已无可行方向」的终态。现在后两类不计入；进程
  关闭期间也不再判定停摆，避免重启窗口的最后一 tick 把任务写成终态
- **节奏类拒绝不再引导模型宣告「策略穷尽」**：`pace:*` 的拒绝文案改为明确说明这是
  配额、剩下的方向留到下一轮，不再附带「策略内确无可行方向时写成一条 fact」的尾注

### 回归

- `TestHotSessionQuotaResetsEachRound`：去掉会话绑定的重装后，3 轮 × 4 条只建出 4 条意图
- `TestPolicyStallIgnoresPacingRejects`、`TestRejectTextPaceIsNotExhaustion`

## [0.8.1] - 2026-11-02

规划器的上下文成本与两个现场事故的修复。planner 每轮都要重建一次完整会话，缓存前缀
从第一个字节就分叉、命中率长期只有 worker 的一半；这次把输入顺序、工具 schema 与会话
形态一起改掉。另外修好了热会话引入的配额回归，以及「策略封死」后无法复活任务的状态机
漏洞。

### 规划器：缓存前缀与上下文成本

- **输入按稳定→易变排序**：静态规则、开场白在前，态势快照与待办在后，同类唤醒的前缀
  逐字一致，缓存不再在第一个字节处失效；心跳下限提到 300s，与缓存窗口对齐
- **低频工具改为 deferred**：`record_playbook` / `merge_findings` / `list_untested_assets`
  等按需放出，每轮少发约 7k 字符 schema
- **跨轮复用热会话**：连续轮次复用同一个 Norma 会话（前缀与工具 schema 不再重建），
  闲置 10 分钟或轮次过多时自动落回新会话
- **已跑意图窗口 12→30，`list_worker_traces` 支持全量翻页**：窗口外的历史不必只靠折叠摘要
- **折叠区意图索引 `folded_intents`**：折叠掉的意图给出一行摘要（60 字）与总数，硬上限
  100 条，并明说「折叠≠消失」；完整内容仍可展开、翻页或在冷摘要里找回

### 修复

- **热会话复用导致意图配额永不重置（任务 18 被判「策略封死」的根因）**：Session 的工具
  注册表固定在第 1 轮，后续轮次调用的仍是同一个 `ToolSet` 闭包，`intentsRound` 停在上一
  轮的值，`pace:round` 把每轮意图全部拒掉 → 连续空轮 → 停滞保护暂停。新增
  `ToolSet.BeginRound`，每轮重置轮级状态（配额、`GoalMet`、写回统计、广度快照等）
- **暂停中的任务不再被判「策略停摆」**：停摆收尾写的是终态，此前会把人工暂停直接改写成
  `policy_blocked`，用户连「继续运行」都按不动
- **终态任务可凭未达成目标继续运行**：策略停摆只说明上一轮规划走不下去，不等于目标作废；
  resume 现在把「仍有 open 目标」也算作遗留工作，交给 planner 重新规划

### 界面

- **任务-发现列表分页**：与播报板一致，可跳页、可调每页条数
- **biome 格式化基线修复**：`biome.json` 里的注释导致整份配置被静默忽略（全仓退回 tab 缩进），
  改为 `.jsonc` 并重排 48 个文件；lint 存量 29 error → 0

## [0.8.0] - 2026-11-01

本版把 sapper-v2（TSecBench 第一的自主渗透军团）战役复盘里**可机械化**的五项策略搬进
编排层，并把图完整性体检带到任务详情页。没有搬它的文件图与 tmux 保活——这两块 BLADE
的 PG 图与 Go 编排更强；也没有搬它仓库里对不上事件日志的营销数字。

### 融合：从 sapper-v2 借鉴的五项

对 sapper-v2（Python + tmux 的自主渗透军团，TSecBench 第一）做只读分析后，只搬"代码/事故
复盘支持得住"的部分；它的文件图、tmux 保活与营销数字（26 万 token 回收、4.5 亿对比）没有
跟着搬——BLADE 的 PG 图与 Go 编排在这些面上更强。

- **不可信数据围栏**：目标回显经常驻索引 / graph_overview / worker 产出回灌到 planner 与
  其它 worker 的提示词里，此前没有任何"这是数据不是指令"的边界。新增代码持有的
  `【不可信数据（硬约束）】` 段（三个执行 agent 的系统提示都下发，可编辑正文删不掉）、
  索引整体的显式围栏，以及 `SanitizeUntrusted`（剥控制字符/双向字符、中和伪造围栏标记、
  拆掉 ANSI 序列）。同时补了一条用例钉住"MCP stdio 子进程走 ExecHook"（SDK 已支持，
  此前全仓无测试覆盖）。
- **到点收卷**：`TaskClock` 增加收官期起点，引擎按"总时长 15%、夹 15–60 分钟、短任务不切"
  计算；常驻索引显示剩余时间，收官期明说"不再新开探索面"；`add_intent` 返回
  `endgame_warning` 软信号（不拒收）；进入收官期与终局前把**收尾对账清单**（未达成目标/
  未结算意图/未闭合候选/未销账遗留物/未处理痕迹/仍在跑的执行）推进规划轮次。收官期不再
  触发"空闲槽位补派"与"连续空转暂停"——它们的前提与"停止扩面"相反。
- **图完整性体检**：新增只读 `ExplorationStore.AuditGraph()`，检查跨任务边、依赖指向软删除
  意图、依赖成环、digest 覆盖已删除成员、饥饿的 open 意图、过期租约、kind/state 与
  schema 漂移。启动恢复时只记日志（不阻断），`GET /api/exploration/invariants` 供人和 UI 查看，
  刻意不做自动修复。
- **升级阶梯**：领取意图时在同一原子 UPDATE 里累加 `payload.attempts`，结算写
  `payload.last_outcome`；索引与 graph_overview 都带"第 N 次尝试"；提示词里的固定阶梯
  （第 2 次必须换角度、第 3 次停止原样重派）是代码持有块。
- **同族打法推送**：领取意图时按该意图的资产指纹匹配打法库，把**完整步骤**连同"先确认是
  同一族"的守则一起推送（卡片进围栏）；`record_playbook_feedback` 回执带同 `technique_key`
  的族内成败统计。

### 进度可视化：任务详情的图体检

- 「探索图」Tab 顶部新增体检横幅：只在发现问题时出现（干净图不占版面），error 红 / warn 琥珀；
  展开后逐条给出中文标签、涉及节点 id 与处理建议，可手动「重新体检」
- 数据来自只读的 `GET /api/exploration/invariants`；未知任务按「没有可体检的图」静默处理
- 新增 `web/src/lib/graph-audit.ts`（码→标签、汇总、节点引用）与 4 条单测；mock 同步该端点

## [0.7.7] - 2026-10-31

安全、性能与一致性的一轮收口，绝大部分来自一次多维度评估（安全 / 性能 / 功能 / 架构 /
流程）。**本段是发布说明**；同批改动的完整细节与逐条原因记录在 `[Unreleased]` 段里
（那一节是滚动日志，下一次发版前会并入新的版本段）。

### 行为变更（请留意）

- **同一个数据库只允许一个实例**：`NewManager` 启动时非阻塞抢占实例锁，第二个实例直接
  失败并说明原因（双跑会让两边互相抢意图、第二个实例静默丢失流量录制）。确需双跑时设
  `BLADE_ALLOW_MULTI_INSTANCE=1`
- **发布正文改为取自本文件**：漏写 `## [x.y.z]` 段落会让发布失败（有意为之）
- **MCP stdio 子进程现在走宿主执行钩子**：启用了 `BLADE_AGENT_USER` 时，MCP server
  与 Bash 一样以该用户运行

### 安全

- **MCP stdio 不再绕过隔离**（配合 Norma v0.5.6）：`create_mcp` 指定的一条 stdio 命令此前
  以**服务端身份**执行——降权、环境清洗、文件边界都不覆盖它。现在 stdio 子进程与
  Bash/后台任务走同一套执行钩子；`create_mcp`/`update_mcp`/`create_custom_tool`/
  `update_custom_tool` 登记为动作类工具（受停机开关与 RoE 范围门约束），stdio 传输
  默认不启用
- **MCP http/sse 出站加 SSRF 守卫**：默认拒绝环回/链路本地（含云元数据），SSE 下发的
  message endpoint 必须与 `sseURL` 同源；确需连本机 MCP 时设 `BLADE_MCP_ALLOW_LOCAL=1`
- **存储清理不再可能删掉密钥与数据**：「更新残留」分类此前会删掉可执行文件目录里的
  **每一项**（含 `jwt.key` / `config.json` / `data/`）；改成按名白名单
- **凭据不再明文回显**：`GET /api/mcp` 的 env 与 `GET /api/tools` 的 HTTP headers 中疑似
  凭据的值改为掩码；保存时「掩码 = 没改」
- **重置密码同时吊销会话**：`reset-password.sh` 现在一并轮换 `auth.jwt_key`
- `klauspost/compress` v1.18.6 → v1.18.7（GO-2026-5841）；`govulncheck` 复查 0 个可达漏洞

### 一致性

- **任务状态收敛**：状态值与推导各只有一份（`db.DeriveTaskStatus`）；schema 的 CHECK、
  前端 `TaskStatus` 联合类型、筛选排序表都有断言与它对齐
- **终态集合不再手抄**：SQL 由 `TerminalStatusSQL()` 生成，修掉三处漏 `policy_blocked`
- **意图状态**：生产路径不再使用无状态谓词的 `SetIntentState`（静态断言盯着），重跑回滚
  改用 CAS

### 性能与可观测性

- 活动查询 `limit` 夹到 500；SSE 积压重放超过 5000 帧以 `resync` 结束（不再无限重放）
- 连接池补 60s `statement_timeout`（走 DSN，每条新连接生效）
- agent 行加 5s 缓存（worker 循环此前每 0.8s 查两次库）；`conversations` 补
  `agent_key` / `updated_at` 索引
- `/api/metrics` 新增：HTTP 请求计数与延迟分位（有界分桶）、被丢弃的活动行、归档队列
  深度、任务结局分布

### 运维

- **备份**补 `jwt.key` 与 `.env`，`manifest.json` 记录每项是否真的存在
- **恢复失败会连库带文件一起回滚**（`pg_restore --clean` 是先删后建）；`pg_restore`
  版本比服务端新时在动手前拒绝
- **保留清理**新增五张表（长任务台账、凭据尝试、通知事件、对话活动流、审批记录），并
  统一成一个执行入口
- 容器：`no-new-privileges` + `cap_drop: ALL`（只加回降权需要的 6 个 capability）；
  Node 改用官方二进制 + 写死的 sha256；CI 的 action 全部按 commit SHA 固定

### 文档

- `docs/` 重新纳入版本控制，新增 `docs/README.md` 索引；代码里 18 处悬空引用改为指向它
- 本文件补 0.7.0–0.7.6 各版本段落（此前停在 0.6.1）
- 发布正文取自本文件（`scripts/changelog-section.sh`）

### 0.7.x 滚动细节（发布前堆在 [Unreleased] 段；0.7.7 的发布说明指向这里）

### 一致性：任务状态与意图状态收敛

两处"同一个概念有多份实现"的债务：

**任务状态**（此前四套表示、四种推导、六处 SQL 字面量）

- 新增 `db/task_status.go`：`PersistedTaskStatuses`（库里能存的 7 个值）与
  `DerivedTaskStatuses`（+ 派生的 `queued`）成为唯一定义，`TerminalStatuses` 也改为引用常量
- 推导收敛成纯函数 `db.DeriveTaskStatus(TaskStatusInput)`；`server.resolvedTaskStatus`
  只负责收集运行时输入
- `db/findings.go` 的 SQL 近似推导改用同一组常量，并在注释里写明"看不到引擎内存态、
  只用于分组展示"
- 三条断言：推导优先级矩阵穷举、派生集合覆盖全部持久化状态、**schema 的 CHECK 与
  Go 集合一致**、**前端 `TaskStatus` 联合类型与后端集合一致**（读源码做文本断言）

**意图状态**（此前 29 个写入点、只有 11 个带状态谓词）

- `SetIntentState` 加注释明确它**只供测试/播种**使用（无状态谓词，并发下会覆盖
  worker 的收尾结论）；生产路径的重跑回滚改用 `CompareAndSetIntentState`
- 新增静态断言：生产代码里再出现 `.SetIntentState(` 就失败
- 新增语义用例：CAS 命中/落空、租约回收的 owner 谓词、删除的状态白名单

### 发布：正文取自 CHANGELOG

`release.yml` 此前用 `generate_release_notes: true`，发布正文是 GitHub 按提交自动生成的
列表——与仓库里维护的 CHANGELOG 是两套东西，用户拿到的版本说明没人写过。

- 新增 `scripts/changelog-section.sh`：按 tag 抽出 `## [x.y.z]` 段作为发布正文
- 找不到对应段落时脚本返回非零 → **发布失败**，逼着补 changelog（不静默退回提交列表）
- `DEVELOPMENT.md` 补「发版」一节，写清"先写 changelog 再打 tag"


### 评估结论（2026-10-31，v0.7.6 基线）

一次多维度只读评估（安全 / 性能 / 功能 / 架构 / 流程）的结论与已修项。**已修**的见下面各节；
**未修**的按优先级列在这里，避免它们只存在于一次对话里。

**已修（本次）**：MCP stdio 绕过隔离（C1）、存储清理删密钥（H1）、凭据明文回显（H2）、
重置密码不吊销会话（H6）、`klauspost/compress` 公告（M5）、活动查询与 SSE 重放无上限（P3/P4）、
无语句超时（P5）、agent 行每 0.8s 查库（P6）、`conversations` 缺索引（P10）、
MCP http/SSE 无出站守卫（M1/M2）、多实例静默拆台、终态集合在 SQL 里漏 policy_blocked。

**未修，按风险排序**：

1. ~~状态机四套表示~~ **已收敛**（见上「任务状态与意图状态收敛」）：状态**值**与
   **推导**各只有一份，SQL 与前端联合类型都有断言盯着。剩下的 `db.Task` / `server.Task` /
   `TaskDTO` 三套结构体是"库行 / 运行句柄 / JSON 投影"的正常分层，不再各自维护状态集合。
2. **保留策略默认永不清理**（0 = 不清理，新装不会自动删任何东西；存储页在"全 0"时
   给出提示）。数据库侧的长任务台账、凭据尝试、通知事件、对话活动流、审批记录都已接入；
   **文件侧**的任务产物/转写仍只能手工清。
3. ~~release notes 由 GitHub 自动生成~~ **已改为取自本文件**（见上「发布」一节）。
4. **前端工程门禁**：CI 已补 `tsc --noEmit`（见「文档与工程门禁」）；仍无 e2e，前端测试约
   0.9% 行覆盖，biome 基线 9.6 万条暂不能做门禁；6.8k 行的 mock server 是 API 的第二份
   实现，无一致性校验。
5. **可观测性（部分）**：HTTP 指标、被丢弃的活动行、归档队列深度已补；仍缺
   **任务级失败计数**（多少任务以 timeout / policy_blocked / done 收场）与
   **请求到 run 的关联**（HTTP `requestID` 没有写进 `activity`/`llm_usage`/`tool_executions`）。
6. **备份/恢复（已修）**：`jwt.key`/`.env` 已进备份集，`pg_restore` 失败会连库带文件
   一起回滚，版本不匹配会在动手前拒绝。见下节。
7. **容器仍以 root 启动**（`BLADE_AGENT_USER` 降权的前提），但已 `cap_drop: ALL` +
   `no-new-privileges`，只加回必要的 6 个 capability；未做 `read_only`（agent 需要写
   `/tmp` 与 `data/`）。CI actions 已按 commit SHA 固定。

### 后台命令不再留下孤儿进程

`sh -c 'scanner &'` 这类写法会让 shell 先退出、后台子进程留在同一进程组里。
此前只有「超时」和「取消」两条路径会整组杀，其余路径只 `Wait` 不收尾——
剩下的进程没有 TTL、没人引用，一直跑下去，累积起来能把机器 CPU 吃满。

- `run_execution`：正常退出后对整组补 `SIGKILL`；`cmd.WaitDelay` 让「后台子进程
  占着 stdout」不再把执行卡在 `running`；新增 `ExecutionService.Shutdown`，停机时
  整组终止并记 `cancelled`（此前托管进程是 `Setsid` 出来的，重启后仍在跑）
- 自定义脚本工具：超时 → 整组 `SIGTERM` → `SIGKILL`，退出后清场
- 依赖 **Norma v0.5.5**：后台任务、同步 Bash、交互式 shell 三处同一纪律
  （SDK 侧此前只 `Wait` 不杀组）

### 安全：MCP 不再能绕过隔离执行任意命令

一次全面安全评估发现的最严重一条：**`create_mcp` 让模型可以指定一条
stdio 命令，平台随后以服务端身份把它跑起来**——降权（`BLADE_AGENT_USER`）、子进程环境
凭据清洗、文件工具边界**全都不覆盖**这条路，停机开关与 RoE 范围门也不拦它。
worker 抓到的目标页面内容里只要有一句提示注入，就等价于在服务端执行任意命令。

- **Norma v0.5.6**：`mcp.NewStdioClient` 在 `Start` 之前调用宿主的执行钩子，
  stdio 子进程与 Bash/后台任务/交互 shell 走同一套降权与清洗
  （`tool.ApplyExecHook` 导出给同进程内其它 spawn 子进程的包复用）
- `create_mcp` / `update_mcp` / `create_custom_tool` / `update_custom_tool` 登记为
  **动作类工具**：受停机开关、作业时间窗与拦截规则约束
- `create_mcp` 的 **stdio 传输默认不启用**：先落配置，显式 `enabled=true` 才启动

### 安全：存储清理不再可能删掉密钥与数据

「更新残留（旧二进制）」分类的根目录是**可执行文件所在目录**——`jwt.key`、`config.json`、
`data/`、`skills/`、`start.sh` 和正在运行的二进制都住在这里，而它此前会删掉目录里的
**每一项**。操作者一旦给这个分类设了保留天数，被删的就是签名密钥与全部任务产物。

- 改成按名白名单：只清理 `blade.old` / `blade.failed` / `blade.new` / `blade.upgrade.json`
  （含 Windows 的 `.exe` 变体）；其余条目一律标为受保护并给出理由

### 安全：凭据不再明文回显

- `GET /api/mcp` 的 `env`（同时是 http/sse 的请求头）里，疑似凭据的值改为掩码
  （沿用通知渠道的 `notify.MaskedValue` 语义，带末 6 位辨识提示）；非凭据键原样保留
- `GET /api/tools` 的自定义 **HTTP** 工具 `headers` 同样掩码（命令/脚本的 exec 是工具
  逻辑本身，保持原样）
- 保存时「掩码值 = 没改」：服务端换回库中原值，一次只改名字的保存不会把 token 覆盖成掩码

### 安全：重置密码同时吊销会话

`reset-password.sh` 此前只改密码哈希，此前签发的 7 天 token 全部继续有效——应急流程
跑完入侵者仍在登录态。现在与应用内改密码一致，同时轮换 `auth.jwt_key`。

### 供应链与容器加固

- **CI 的 action 全部按 commit SHA 固定**（附 `# v4` 注释便于升级）。按 tag 固定时，
  上游可以随时把 tag 指向别的提交，而 `release` job 带着 `contents: write`——
  那等于把发布权交给一个能被移动的引用
- `release.yml` 的 Go 版本改为从 `go.mod` 读（此前写死 `"1.26"`，发布件用浮动 patch
  编译而测试跑在 `1.26.10` 上）
- **Node 改用官方二进制 + 写死的 sha256**，不再 `curl … | bash` 执行 NodeSource 的
  安装脚本——那条路每次构建都会跑上游的最新脚本，与前面对 jadx/apktool 的纪律不一致
- **容器收窄特权面**：`no-new-privileges` + `cap_drop: ALL`，只加回降权与文件属主
  需要的 `CHOWN/DAC_OVERRIDE/FOWNER/SETGID/SETUID/KILL`。容器内仍以 root 启动是**有意的**
  （`BLADE_AGENT_USER` 要先 root 再 setuid），但不再持有其余能力

### 运维：备份覆盖 `jwt.key` / `.env`，恢复失败会回滚

三个缺陷，都是在临时环境里真跑一遍 `backup.sh` + `restore.sh` 才暴露的：

- **备份缺项**：`jwt.key`（回滚到旧版本二进制时的兼容镜像）与 `.env`（compose 的
  `POSTGRES_PASSWORD`）不在备份集里。现在都备份，`manifest.json` 记录每一项是否真的存在
- **恢复失败不回滚数据库**：`pg_restore --clean` 是先删后建，中途失败等于把库删了一半，
  而脚本此前只回滚文件。现在动手前先导"恢复前"快照，失败时用它把**库与文件一起**退回原状
- **版本不匹配会中途炸**：`pg_restore` 比服务端新时，dump 里有旧服务端不认识的语句
  （pg_dump 17+ 的 `SET transaction_timeout = 0` 在 PG16 上直接报错）。现在动手前比较
  版本并明确拒绝，给出装 `postgresql-client-<major>` 的指引

顺带修掉回滚自身的两个 bug（同样由实测暴露）：`rollback_files` 不幂等（ERR trap 与
失败分支各跑一次会把刚恢复的文件删掉）、末条 `[ -e ] && mv` 返回 1 会再触发一次 ERR；
以及 `.env` 点文件在暂存/回滚时被当成 `env`，导致原文件既没进暂存区也没被回滚。

### 界面：状态口径与保留策略的默认值说清楚

- `TaskDTO.Status` 的注释此前写成 `created | running | paused | done | failed`——那是
  **库里的 status 列**，而 API 返回的是推导后的状态（含 `queued`/`timeout`/
  `policy_blocked`）。前端与后端按注释里那套猜就会漏
- 存储页在"所有保留天数都是 0"时给出提示：0 = 永不清理，新装默认什么都留，
  库与磁盘会随使用持续增长（默认值不改，删数据不该是默认行为）

### 可观测性：HTTP 指标、被丢弃的活动行、归档队列深度

此前 `/api/metrics` 能回答"为什么慢/钱花在哪"，但三件事只能翻日志估：

- **HTTP 请求本身没有计数**：只有慢请求/错误请求写一行日志，QPS 与错误率不可见。
  新增按路径前两段分桶的计数与延迟直方图（有界基数——带 id 的路径收敛到资源桶，
  否则指标自己会变成内存问题）
- **被丢弃的活动行只存在于一行日志里**：`Engine.dropCnt` 是"写不进库的审计记录"，
  重启即失。现在暴露进程级总数与按任务明细（持续增长说明库/连接池有问题）
- **归档队列深度**：归档 worker 是单线程 FIFO，积压时"点了归档但很久没动静"是最常
  问的问题，此前只能去表里查

### 文档：`docs/` 重新纳入版本控制

`docs/` 曾在 `.gitignore` 里，导致十余份被代码引用的设计文档（`任务级超时与收尾设计.md`、
`LLM重试设计.md`、`探索策略.md`…）**从未入库**——历史里也找不到。按引用找不到任何东西，
读代码的人只能猜。

- 新增 `docs/README.md`：每个主题写清权威说明在哪（代码文件 + CHANGELOG + 部署文档），
  不复制内容、不伪造设计文档
- 代码里 18 处悬空引用改为指向 `docs/README.md` 的对应小节
- `.gitignore` 不再忽略 `docs/`，并在原处写明原因（防止有人再加回去）

### 数据：第三批回收路径（通知事件 / 对话活动流 / 审批记录）

接着上一节，把剩下三张只增不减的表也接进保留清理：

- `notification_events`（投递行随事件级联删除）与 `conversation_activities`：按时间清
- `intercept_pending`：**只清已判定的**——`pending` 还在等人/等模型，删了就成悬案
- 统一成一个执行入口 `db.PurgeTableBefore`：此前每加一张表就要在 server 侧补一个
  switch 分支，漏了的表现是"页面上有开关、点了报未知分类"（这一批自己就先踩了一次）
- 补 `created_at` 索引；前端存储页同步三个新输入框

### 数据：长任务台账与凭据尝试有了回收路径

这两张表此前**完全没有回收路径**，随使用线性增长且页面上没有开关：

- `tool_executions`：每起一条 `run_execution` 一行，刻意在任务删除后保留作为审计
  （但"保留"没有上限就只是无限增长）。只清**已落终态**的行——`queued`/`running` 还在被
  reaper 与收尾门引用
- `credential_attempts`：每尝试一次凭据一行

新增两个保留天数设置（`storage_retention_tool_executions_days` /
`storage_retention_credential_attempts_days`，默认 0 = 不清理，与其它分类一致）、
对应的存储页输入框，以及按时间列扫过期行的索引（`idx_tool_exec_created` /
`idx_cred_attempts_at`）。按任务保护：非终态任务的行不会被删。

### 一致性：终态集合在 SQL 里不再被手抄

`TerminalStatuses` 是 Go 侧的单一真源，但它在 SQL 里被重抄了多次，而且抄错的方式很隐蔽：
有的地方只写三个、漏掉 `policy_blocked`。漏掉的后果不是报错，而是"策略封死的任务被当成
未终态"——`completed_at` 被清空、`first_run_at` 被重置、统计口径与任务列表不一致。

- 新增 `db.TerminalStatusSQL()`：从 `TerminalStatuses` 生成 `('done','failed','timeout','policy_blocked')`
- `db.SetStatus` / `SetTerminalStatusGuarded` / 归档准入 SQL / 暂停 SQL / findings 分组
  的 `CASE` 全部改用它；修掉了三处漏 `policy_blocked` 的写法
- 回归：`db/status_sql_test.go` 断言生成结果覆盖每个终态，并拦下再次出现的手写三元素字面量

### 安全：同一数据库只允许一个实例

引擎、调度器、启动恢复都假设**独占**：第二个实例启动时 `ResetRunningIntents` 会把第一个
正在跑的意图抢回来，`reconcileConcurrency` 只看本进程的任务，流量代理绑定固定端口
（第二个实例静默丢失录制）。这些都不是报错，而是"数据看起来对、其实两个进程在互相拆台"。

现在 `NewManager` 用会话级 advisory lock（键 7337741005，与 schema/测试/公司/证据/复测
的锁键不重叠）**非阻塞**抢占实例锁：拿不到就带着可读理由退出，而不是静默双跑。
`Manager.Close` 释放它，所以同进程重建 Manager（测试、热重启）不受影响。
确需双跑（只读排障、数据比对）时显式设 `BLADE_ALLOW_MULTI_INSTANCE=1`，风险自负。

### 安全：MCP 出站目标守卫（SSRF / 凭据外泄）

外部 MCP server 的地址由配置**或模型**给出，但 http/sse 传输此前没有任何出站约束——
与通知渠道形成鲜明对比（那边拨号期就拦环回/链路本地）。两条具体路径：

- `create_mcp` / `update_mcp` 能把平台指向 `http://169.254.169.254/...` 等内部地址，
  响应再经工具输出读回
- legacy SSE 的 POST 地址是**服务器下发**的（`data: <url>`）：一个被攻陷或恶意指向的
  MCP server 只要回一个别的 URL，BLADE 就会带着配置的 `Authorization` 头去请求它

现在：

- 握手前做静态检查（scheme 只允许 http/https、字面量本机/链路本地直接拒），
  并在**拨号阶段**再判一次（覆盖 DNS 重绑定）
- 默认拒绝环回、链路本地（含云元数据）、未指定与组播；私网（RFC1918）放行——
  内网自建 MCP 是常见部署
- SSE 下发的 `message` endpoint 必须与配置的 `sseURL` **同源**，跨主机一律拒绝
- 需要连本机 MCP 时显式设 `BLADE_MCP_ALLOW_LOCAL=1`（与 `BLADE_NOTIFY_ALLOW_LOCAL`
  同一语义），已写进 `deploy/README.md` §9.0

### 文档与工程门禁

- 验收清单的注释不再逐条枚举阶段（此前枚举到 P42 就停更，实际已到 P50）：权威清单是
  `server/acceptance_test.go` 里的 `t.Run("P…")`，`acceptance.sh` 只写范围
- CI 的 `web` job 补上 `npx tsc --noEmit`；`DEVELOPMENT.md` 不再声称存在一个覆盖前端的
  `quality` job（Go 侧门禁在 `go` job，前端在 `web` job，biome lint 仍不进门禁）
- `CHANGELOG` 补记本次评估的结论与**未修项**（见上面「评估结论」一节）

### 性能：无上限的查询与重放收口

全面评估里"没有上限"是一类反复出现的形状——不是算错，而是**没设边界**，规模一大就变成故障：

- `/api/exploration/activity` 的 `limit` 此前**不夹**（同包其它端点都夹了 300/500/200），
  `?limit=1000000` 会把整个任务的活动表（含 metadata JSONB）拉进内存与一个响应
- 活动 SSE 的积压重放此前是**无上限**的 500/批循环：游标丢失（新标签页、清缓存、
  保留期刚裁掉一截）时 `since=0`，十万步的任务就是 200 次查询 + 十万帧，订阅通道同时
  溢出并触发另一次全量重放。现在超过 5000 帧就以 `resync` 结束本次流，由客户端带新
  游标续传（不丢数据，只是把一次长重放拆成多次短重放）
- **连接池补上语句级超时**（60s，走 DSN 的 `options=-c statement_timeout=…`，每条新连接
  都生效）。此前全仓没有任何 statement_timeout：一条卡住的查询会一直占着 32 个连接里的
  一个，其余请求排队——现象是"所有接口一起变慢"，且没有错误能把"慢"和"卡死"区分开
- **agent 行加进程内缓存**（5s TTL + 写入路径显式失效）。worker 循环每 0.8s 就要问一次
  "这个角色的 LLM 还可用吗"，此前每次都是两条 SQL；3 worker × N 任务 = 每秒几十条
  几乎从不变化的查询
- `conversations` 补 `agent_key` 与 `updated_at` 索引：会话页 2s 轮询此前每次都全表排序

### 依赖

- **Norma v0.5.6**（MCP stdio 执行钩子）
- `klauspost/compress` v1.18.6 → **v1.18.7**（GO-2026-5841）。`govulncheck` 复查：
  **0 个可达漏洞**，仅剩一条不可达的模块级公告（`golang.org/x/crypto` 的 openpgp，本项目未 import）

### 后台工作的生命周期与测试隔离

同一个形状（工作活得比所有者久）在别处还有一批，这次一并收口：

- **测试进程不再启动任何启动期后台工作**：MCP 工具发现、并发补位对账、归档 worker
  （它启动时会 `RecoverTaskArchiveJobs()` **整表 UPDATE**）、旁路提问落库循环，此前都在
  `go test` 下照跑，作用于共享测试库。现在与已有的四个周期循环统一进一个
  `if !testing.Testing()` 块；用例改为直接调用单步入口。
- **`s.ctx` 只写一次**：`initSideQuestions` 不再回写字段（改为返回值），消除了启动期
  goroutine 与构造期写入的竞态。
- **测试清理顺序**：17 处用例写的是 `defer m.Close()` 却用 `t.Cleanup` 清数据——
  Cleanup 在 defer **之后**执行，关池先于清理，清理语句静默失败、残留行污染共享库。
  统一改成 `t.Cleanup` 关池。全局设置（`intercept_enabled_tools`、`notify_enabled`、
  一次性迁移标记、默认 planner 模板）改为跑完恢复原值。
- **goleak 门禁**：`server` 包测试结束时不再允许有本包起的 goroutine 残留。
- **`Server.Shutdown`**：关停时取消并**等待**证据 GC / 保留清理 / 调度器 / 推送 /
  归档 worker / 旁路提问落库 / 日志持久化收尾，然后才关连接池。此前 `mgr.Close()`
  先关池，循环还在查库——每次关停都刷 `sql: database is closed`，在途的归档与检查点
  写入被静默丢弃。
- **录制代理的 MITM 监听**：`Traffic.Close` 此前只关 SQLite 索引，`go-mitmproxy` 的
  `http.Server` 与监听一直活到进程退出；现在先 `Shutdown` 监听再关索引。
- **不可取消的后台工作**：`runtimeCtx` 对没有运行时条目的任务返回
  `context.Background()`（`Done()` 是 nil），执行观察者因此每 5 秒查库最长 24 小时、
  跨过关停——改为兜底到 Engine 的 base ctx；`RotateEgress` 改用调用方 ctx（不再在关停
  后继续切出口 45 秒）；冷节点压缩登记到 WaitGroup，任务停止时等它收尾。
- **`m.traffic`** 的赋值与读取统一走锁/访问器（与 `s.ctx` 同一类可变字段竞态）。

### 测试：后台循环不再跨用例运行

包级跑测试时，`server.New` 起的通知投递 / 触发器调度 / 证据 GC / 保留清理会一直活到
测试进程退出。任何用 `context.Background()` 建过 Server 的用例都留下一个还在 tick 的
notifier——它在**后面的**用例运行时继续领取同一个测试库里**所有**渠道的投递行。
`TestNotifyDigestSegmentsAndDefersRemainder` 的偶发失败（「第 N 轮没有任何进展」，或
消息里只有 1 条、没有「其余」）就是这么来的：用例自己的 `stepDigest` 被 `SKIP LOCKED`
挡在另一个 dispatcher 锁住的行外面。

- `server.New` 在 `go test` 下不再启动这四个周期性后台循环（用例都直接调用
  `stepDigest` / `stepRealtime` / `tickOnce` / `runRetentionSweep`）；Scheduler 照常装配
- `TestMgmtAPI`、`TestAgentPayloadCarriesSkillAlways` 补上 `m.Close()`：此前它们的
  连接池与后台 goroutine 会泄漏到整轮测试结束

### 打法库手工编辑

- 打法详情新增「编辑」：可改标题/摘要/技术栈指纹/favicon/service+端口/页面标题/
  technique_key/置信度/打法步骤/原始证据；步骤与标题必填。
- 新增 `PUT /api/playbooks/{id}`：按 id 精确更新，revision+1；**不改**状态、检索/
  成功/失败统计与「最近验证」时间（人工改文字不等于重新验证）；指纹+手法键与其他
  卡片冲突时返回 409。
- 前端编辑弹窗含指纹归一化提示（技术栈逗号分隔、服务名小写）与端口范围校验。

### 打法库列表布局

- 参考 CVE 库列表改为固定表格布局与百分比列宽：长标题、指纹、技术栈只在列内
  截断，不再把「检索次数/状态/操作」挤换行；标题单行截断 + 摘要两行 + technique_key
  等宽小字；状态改用统一 StatusBadge。
- 列宽：实战战绩 6% / 检索 4% / 最近验证 5% / 状态 4% / 操作 4%，其余给打法
  （指纹列保留 15%，否则会被压成 0 宽）；战绩改为「成功/总数 + 百分比」两行，
  最近验证列加宽到 10%（打法 57%），显示「年-月-日 时:分」，完整时间放 title。

### CVE 库批量删除

- CVE 库列表新增多选：表头「全选本页」、行内复选框，选择跨翻页保留，支持取消选择。
- 选中后可「批量删除」（二次确认，硬删除含脚本，不可撤销）；失败项保留在选中集里可重试。
- 新增 `POST /api/cves/delete/batch`（上限 200 条/次，去重，逐条返回结果）；
  不存在的 id 只标记该项失败，不影响其余删除。

### 默认端口与会话缓存命中率

- **默认端口调整**：管理端默认 `127.0.0.1:9898`，流量录制代理默认
  `127.0.0.1:9899`（原 8787/8788）。Dockerfile、compose、dev/install/update 脚本、
  部署模板与文档同步更新；裸机仍默认只绑 loopback。
- **会话缓存命中率**：任务详情 → 会话页的 token 指标在 output 右侧显示缓存命中率
  （缓存读 / 输入，一位小数，如 `93.3%`）；主 Agent、Planner、系统审计与各 Worker
  会话统一生效，无输入时显示 `—` 而不是伪造 0%。

### 可靠性与正确性（第七批）

- **对话侧栏服务端分页**：`GET /api/conversations` 支持 `offset/limit/agent`，只取
  当前窗口并返回总数与分 agent 计数；侧栏轮询改为刷新已加载窗口，不再每 2 秒拉全量。
  「加载更多」扩大窗口后由同一回调重取（上限 500），筛选项计数来自服务端 GROUP BY，
  不随已加载条目变化。新增 `GET /api/conversations/{id}` 供深链接兜底。
- **会话运行时长不再被分页截短**：历史接口新增 `first_activity`（整个会话的首步时间，
  与本次窗口无关）；会话页「首步 → 末步」用它作下界，倒序分页只加载最近 N 步时
  不再把窗口首步当成会话首步。
- 说明：J 基准仍暂缓。

- **任务列表服务端分页**：`GET /api/tasks` 支持 `page/size/q/status/category/sort/dir`，
  过滤、排序（置顶优先、创建/时长/状态/id）与总数在服务端一次算完；只对当页任务
  查询 token/目标/漏洞指标（`TaskListMetricsFor`），不再每轮轮询全量聚合。
  不带分页参数时保持原全量行为（CSV 导出、仪表盘、编排等内部调用不受影响）。
- **前端任务页接入服务端分页**：搜索 250ms 防抖；分页/筛选/排序变化重置到第 1 页；
  加载中禁用翻页；多选跨页保留（不再拿当页数据收敛选择集）；「关联任务」选择器
  按需单独拉全量任务。
- **文档**：新增 `docs/开发与排障.md`（仓库结构、构建入口、测试隔离、启动恢复流程、
  常见故障表），README 开发段接入链接。
- 说明：对话侧栏仍是「加载更多」式的客户端截断，服务端游标分页待后续批次。

- **旁路快照结构化克隆**：每次主模型请求的 checkpoint 不再整包 JSON 编解码，改为
  逐层复制切片/字节/map（字符串不可变、安全共享）；隔离语义与 JSON 往返一致，
  大上下文下每轮请求省掉两次全量序列化。
- **可访问性**：Markdown 渲染保留原生 h1–h6 标题语义（此前全部渲染成 div，读屏与
  文档大纲丢层级）；表格分页组件完整形态在 `busy` 时禁用页码与前后翻页（此前只有
  紧凑形态尊重 busy，连点可翻两页），时间线分页接入加载态。
- **部署文档**：明确 Docker 容器内监听容器网卡（`-addr :8787`）与宿主只发布
  `127.0.0.1:8787` 的区分，避免照裸机清单把容器内改成 loopback 导致不可达。
- 说明：任务/对话列表的服务端分页（L）需要后端过滤/排序/聚合口径一起改，单独批次处理；
  J 基准按用户要求暂缓。

### 可靠性与正确性（第四批）

- **逐资产验证口径**：verify 意图收尾时把真实产出锚定的资产写入
  `validated_asset_ids`；覆盖矩阵只给这些资产记「已测」，一条意图绑多个资产、只验证
  其中一个时，其余资产仍显示未触及（不再整排算成已覆盖）。旧意图/未记录者沿用原口径。
- **设置保存原子提交**：所有纯 DB 键收集后经 `SetSettings` 单事务写入，任一键失败则
  整批不落库；运行态应用（LLM 录制、流量捕获、代理池、搜索、并发协调、agent 失效、
  applyLLM）全部移到提交之后。提交成功但运行态失败时明确提示「设置已保存，运行态未生效」。
- **升级稳定确认时机**：`SettleDelay` 计时从「Bootstrap 后」改到「监听开始、任务恢复
  完成」之后——大库恢复/迁移超过 30 秒时，不再在尚未开始服务前就把新版本误认为稳定。
- 说明：J 基准基础设施仍缺失，未实施。

### 可靠性与正确性（第三批）

- **确定性性能浪费**：LLM 录制关闭时不再复制请求正文；FOFA 每次查询复用同一个
  HTTP client（不再每个请求 clone Transport）；worker 态势在构造入口就选轻量投影
  （不先算覆盖矩阵再删）。
- **MCP 熔断单探针半开**：冷却结束后只放行一个探测调用，其余快速失败；探针成功即
  恢复，失败重新整段冷却，调用方取消则交还探针资格——不会出现冷却一到全部调用同时
  涌向仍不健康的 server。
- **资产补全可观测与回收**：enrich 统计入队/丢弃/冷却跳过/成功/失败，冷却键按 TTL
  回收，关闭时最多等待 2s；引擎随 Manager 关闭，`/api/system/info` 返回计数。
- **启动恢复失败如实失败**：`LoadExisting` 返回错误；恢复失败不启动任务循环，
  `/api/health` 返回 503（不回显原始错误），避免"任务全丢却报健康"。
- **普通删除的 journal**：文件移动清单在 rename 之前落盘（fsync）；启动时按
  「任务仍在库 → 回滚 / 任务已删除 → 清理暂存」收尾，崩溃不再留下永久残留。
- 说明：本批未做 J（bench 基础设施缺失）与 SQL 热点基线；LLM token 估算统一在
  Norma SDK 内，未在本仓改写。

### 可靠性与正确性（第二批）

- **当前意图投影与压缩器解耦**：noa 接管上下文压缩时，平台常驻索引（目标/约束/当前意图/
  资产/工作目录/槽位）不再整体让位，而是包在宿主压缩器外层——压缩策略仍由 noa 决定，
  职责投影每请求始终发送。意图 marker 改为结构化解析（精确 id、与位置无关），审批历史
  与续跑判定不再受「态势在 marker 之前」影响。
- **验证意图的完成依据**：`add_intent` 新增 `kind=discovery|verify`。verify 意图只登记
  资产不算验证（落 no_output，planner 换打法重派）；未填 kind 的旧意图沿用原判定。
- **报告数据完整性**：发现/处置状态/意图列表读取失败时不再输出貌似完整的 200（503 拒绝）；
  复测结论、覆盖矩阵、详细分析、战果、图边等读取失败在摘要里列「数据缺项」；详细分析
  携带证据版本，撰写后证据已变化的条目显式标注「可能已过期」。
- **设置保存两阶段**：所有值域校验在第一次写库之前完成——后字段非法时零部分写入、零运行态
  触发；运行态重建失败明确告知「设置已保存，但新配置尚未生效」；未知搜索后端保存时拒收。
- 本批未含（后续）：逐资产结果引用、LLM 输入估算统一、配置事务提交/恢复 readiness/
  删除 journal/升级稳定计时。

### 可靠性与正确性（第一批）

- **测试隔离**：测试二进制拒绝连接应用数据库；测试 DSN 必须是 test/acceptance 库
  （或显式 `BLADE_TEST_PG_DSN`/`BLADE_TEST_ALLOW_UNSAFE=1`）。配置了数据库却连不上时
  server 测试与验收失败而不是整体 Skip；`TestMain` 的 `llm_profiles` 清理只对测试库执行。
- **执行边界**：Planner 接入与 Worker 相同的任务 Guard；策略否定语境只跳过当前项，
  不再短路后续禁止项；停机开关先关闭新执行准入，再暂停现有任务。
- **意图原子性**：`AddIntentGraph` 在同一事务里写节点、资产锚点和 goal/parent/loot/depends_on
  边，失败整体回滚；`add_intent` 支持显式 `idempotency_key`。
- **流量录制**：交换 ID 改为纳秒时间戳，避免同秒重启覆盖旧记录（`INSERT` 不再 REPLACE）；
  大正文落盘走临时文件+原子 rename，失败标记 `partial` 并保留预览；残缺正文不能绑定为完整证据；
  流量列表显示「残缺」标记。
- **报告确认门**：正文只收 high / 人工确认 / 复测 reproduced|fixed；medium 等候选进独立
  「待确认候选」段，不再计入确认发现；`open_proof_gap` 即使 high 也不能绕过确认门。
- **实时流与轮询**：广播缓冲溢出标记订阅者，SSE 主动断开让客户端按 Last-Event-ID 重放；
  SSE 写帧加超时并检查写失败；日志订阅取消不再 close channel（消除 send/close 竞争）；
  graph 签名只在切任务时清空；前端轮询失败会真正退避。
- **部署**：容器内监听容器网卡（宿主仍只发布 127.0.0.1），compose 增加 30s 停止宽限；
  MCP SSE 握手/关闭有界，调用方取消不再计入熔断失败。
- 说明：按意图类型区分「资产发现/验证完成依据」仍待后续批次。

### 轮询防重叠与会话实时流恢复

- 修复多处 `usePolling` 回调只 `void load()`、hook 误判本轮结束导致的请求重叠：
  统一改为 `return`/`await` 异步工作（任务详情、会话页、发现列表、流量、仪表盘、
  审批、侧边栏计数等）。
- 首次会话历史加载失败后自动指数退避重试，成功后重新建立任务 SSE；此前 catch 只
  留下错误，页面会永久停在快照上。
- 会话面板「重试」在实时流不存在时重新执行整条首屏加载（含建流），不再只补历史。
- 审批详情、漏洞复测面板、复测列表从手写 setTimeout 轮询迁移到 `usePolling`，
  复用不可见暂停、失败退避与不重叠保证。

### 基本设置隐藏更新日志入口

- 「版本与更新」卡片不再显示「更新日志」链接；`/api/update/check` 也不再返回
  `repo` / `html_url` / `notes`，更新/下载/回滚错误中的发布源地址统一替换为「发布源」。
- 前后端各有一个开关（`SHOW_UPDATE_CHANGELOG` / `exposeUpdateSource`），需要恢复时两处一起打开。
- 该改动未并入 `v0.6.1`，版本按 `git describe` 标为 0.6.1 之后的开发提交。

## [0.7.6] - 2026-10-31

- 关停时等待后台工作（`Server.Shutdown`），不再先关连接池
- 测试进程不启动启动期后台工作（补全 `testing.Testing()` 守卫）；goleak 门禁
- `traffic.Close` 关掉 MITM 监听；`runtimeCtx` 不再返回不可取消的 Background

## [0.7.5] - 2026-10-30

- 测试进程不启动后台循环（修通知汇总用例的偶发失败）
- `run_execution` / 自定义脚本工具 / Norma v0.5.5：命令退出后整组清场，不留孤儿进程

## [0.7.4] - 2026-10-30

- WAF 封禁时切换 Clash 出口，绝不直连；候选按组内顺序轮转，出口 IP 不变视为失败
- 规划层工具面收敛、漏洞去重与数据口径统一

## [0.7.3] - 2026-10-29

- 内置七套 planner 领域模板（外网/内网/提权/利用/挖掘/代码审计/云上/移动端）与四级优先级修正
- 镜像预装 adb / jadx / apktool
- schema 顺序修复（`planner_prompt_override` 的 ALTER 曾排到 CREATE TABLE 之前）

## [0.7.2] - 2026-10-29

- 目标侧痕迹台账（footprint）与受控清理
- 打法库人工编辑与列表布局；CVE 库多选与批量删除

## [0.7.1] - 2026-10-28

- 交付与依赖安全加固；可靠性与查询优化批次

## [0.7.0] - 2026-10-28

- 任务列表与对话侧栏服务端分页
- 可靠性与正确性四批：测试隔离、执行边界、意图原子性、逐资产覆盖、设置原子提交、
  升级确认时机、熔断半开、报告完整性

## [0.6.1] - 2026-10-27

### 探索策略：深度 + 广度双轨

- planner 态势新增具体资产级 `breadth` 账本：排除 root_domain 聚合节点，统计
  tested/untouched/failed/in_flight/out_of_scope、广度债 `debt`、终态覆盖率 `pct`，
  并给 top_gaps（含未触及/失败风险类、endpoint 资产）。
- 提示词从“深度优先于覆盖度”改为双轨：`breadth.debt > 0` 且无人负责时，本轮至少派
  1 条广度意图，其余名额继续深挖；广度意图必须带 asset_ids + risk_area，写清入口/参数/
  验证假设；done/negative 才算覆盖，no_output/blocked 不算。
- `add_intent` 在纯深度批次且仍有广度债时返回 `breadth_warning`（不拒收），下一轮提示补广度。
- planner 默认提示词重刷为 v4（旧版本保留在提示词历史）；另有代码持有的广度纪律块，
  旧库/自定义模板也能收到规则。

### LLM 配置：自定义请求头

- LLM 配置新增「自定义请求头」（每行 `Name: Value`，如 `User-Agent`），保存后附加到该配置的
  每个请求：实际任务、连接测试、模型列表一致；用于按 UA/自定义头做白名单或路由的中转站。
- 每次请求固定附加，会话级 `x-*` 会话头仍优先；拒绝覆盖 Host / Content-Length /
  Content-Type 等由 HTTP 客户端管理的分帧头，并拒绝头名/值中的换行注入。

## [0.6.0] - 2026-10-27

### 固定 Worker 槽位与会话复用

- 任务首次启动时把 worker 数固化到 `task_worker_slots`；之后的意图全部在这 N 个
  `work#1..N` 槽位内执行，不再为每条意图新建 worker 会话。
- 槽位会话 id 改为 `exp<exp>-worker-slot<n>`，transcript、system 提示词与压缩归档跨意图
  复用；意图内容从 system 移到本次启动的 user turn（带 `BLADE_WORKER_INTENT` 标记），
  静态 system 不再被每条意图改写，恢复 provider 前缀缓存。
- 无 deferred 工具时仍为 system 设置缓存断点；常驻上下文索引补全当前意图原文、目标资产、
  工作目录与槽位，压缩后仍能看到当前要做什么。
- 新增 `activity.slot_no`：SSE/历史按槽位分桶，人工消息与续跑活动也归槽；启动时一次性
  回填旧活动。审批执行来源改为 `slot:<n>`（旧数据回落 `intent:<id>`）。
- 槽位亲和与互斥：租约回收/重启保留原 owner；人工续跑优先回到原槽位，槽位忙返回 409，
  不再与池内 run 并发写同一 transcript。
- 写回工具拒绝历史里的旧 intent id（只写当前意图）；result/usage 记录本次 run 的 token，
  槽位复用不会重复计量历史消耗。
- 任务详情页只显示固定 N 个 Worker 会话（含当前意图与空闲状态），新增
  `GET /api/tasks/{id}/worker-slots`；设置页文案改为“固定槽位数”。

## [0.5.8] - 2026-10-27

### CVE 库：0day 导入、测绘语法与列表排序

- 审计报告导入不再要求 CVE 编号：有编号按原编号导入（大写 `CVE-YYYY-NNNN`）；
  自研 0day / 未分配编号的漏洞自动分配内部编号 `blade-YYYY-NNNN`，不再被跳过；
  `N/A` / `无` / `未知` 等占位编号同样按无编号处理。
- CVE 编辑新增「测绘语法」多行字段（FOFA / Hunter / Shodan 等），详情页可查看/复制；
  `lookup_cves` 取详情会一并返回；报告导入时模型也会抽取。
- CVE 列表默认按编号从大到小：blade 内部编号在前、真实 CVE 在后，两组各自按
  年份 + 序号数值降序（避免字符串比较导致 9999 / 10000 排错）。
- 列表改固定列宽：CVE 45%，等级/状态/操作 4%，脚本/次数/时间 5%，产品/指纹 14%；
  超长内容截断并在鼠标悬停时显示完整编号、标题与描述；桌面端所有列同屏显示。
- 手工新建/编辑也接受内部编号；编号格式校验扩展为 `CVE-YYYY-NNNN` 或
  `blade-YYYY-NNNN`。

### 会话输入历史与弹框宽度

- Agent 输入框（任务主 Agent / Worker / 对话页）支持裸 `↑` / `↓` 翻阅已发送消息，
  首行向上、末行向下触发；多行编辑、选区、输入法与 @ 引用面板不冲突；历史按会话
  隔离并存于本机 localStorage。
- 企业知识弹框、打法库详情弹框改为 `sm:max-w-5xl`，修复基础 `sm:max-w-sm`
  把宽屏弹框压回 24rem 的问题。

## [0.5.7] - 2026-10-26

本版补齐 CVE 的入库、匹配、执行与报告导入，并把探索图的目标语义改正确：
目标初始独立，只有真正被证据证明时才连到图里。同时收敛默认安全边界，
允许中断 Worker 从原会话续跑。

### 新增
- **CVE 库**：左侧栏新增 CVE 库，支持详情/探测指引/引用、受影响产品与版本约束、
  指纹、利用脚本录入与上传；运行中按资产指纹/产品/版本匹配，命中进入态势与常驻上下文。
- 新增 `lookup_cves` / `cve_exploit`：脚本经执行台账托管运行，执行前仍走授权范围、
  规则、时间窗与审批门，且不自动产生 finding/foothold；版本未知可探测，明确不匹配则拒绝。
- **审计报告导入 CVE**：粘贴或选择文本报告，LLM 抽取后预览，勾选再逐条保存；
  只抽取报告中明确出现的 CVE 编号，不猜编号、不自动生成或下载脚本。
- **中断 Worker 续跑**：blocked / exhausted / stopped / no_output 四种终态可直接发消息，
  从原 transcript 继续，不再丢掉现场。
- 目标达成时可沉淀打法：`on_goal_met` 触发器覆盖「靠确认漏洞完成目标」的任务，
  任务总览支持手动补沉淀。

### 改进
- **默认安全边界**：默认只拒绝 DoS/压测、数据库破坏与系统破坏；文件上传、表单提交、
  注入/越权验证、口令尝试不再默认硬拒，口令尝试仍保留「目标+账号」预算。
- HTTP DELETE 与删除/清空类内置规则默认关闭（规则保留，可在拦截页按授权启用）；
  设置页新增默认安全边界一览。
- 探索策略提示词只声明实际被禁的写操作，避免仅禁 HTTP DELETE 时把上传/表单也误判为禁区。
- 放大 CVE 新建/编辑与详情弹框，长描述和脚本更好读。

### 修复
- 测试范围支持 C 段网段：`192.168.1.1/24` 归一为 `192.168.1.0/24`；
  选网段但缺掩码时明确报错，不再静默存成 `/32`。
- **目标初始不再直连起点**：新建目标不写 `起点→目标`，只有 `prove_goal` 拿到
  事实/漏洞证据时才写 `证据→目标`；启动迁移清理旧库已有的初始边，保留真实推进边。

## [0.5.6] - 2026-10-25

本版把「人在回路」从一条提示扩展成完整操作面：提示可编辑/撤销/再提醒，时间线可点可筛，
遗留物可人工销账，导出补齐会话、任务与审批底表。

### 新增
- **提示闭环补完**：已采纳提示显示 planner 写下的采纳理由；待采纳可编辑、可再次提醒，
  已采纳可撤销（回到待采纳）；超过 24 小时未采纳会在卡片里标黄。
- 提示可锚定资产（覆盖缺口一键补测会带上 `asset_ids`），`graph_overview` 同步给出锚点。
- **覆盖缺口一键补测**：覆盖图中未测试的资产可直接「交给规划者补测」，自动生成并锚定提示。
- **遗留物人工销账**：总览列出遗留物清单，支持「标记已清理（必填清理证据）」与
  「接受风险（必填理由，结论进报告）」；与 agent 侧 `mark_artifact_cleared` /
  `accept_artifact_risk` 同一套证据门。
- **时间线跳转**：事件可点开节点详情、执行台账或只读审批详情；新增
  `GET /api/executions/{id}`（校验任务归属）。支持按事件类别多选过滤，补上此前遗漏的
  `artifact` 类别；导出跟随当前筛选。
- 任务详情页签写入 URL（`?id=...&tab=timeline`），支持前进/后退与外部深链。
- **导出补口**：Worker/主 Agent 会话导出 Markdown/JSON；任务列表 CSV（含 token 与缓存命中率）；
  审批记录 CSV（跟随任务/状态/判定来源筛选）。

### 改进
- LLM 记录页新增「零缓存 / 命中率 <50%」筛选与缓存命中率列，0% 标红、<50% 标黄，
  便于定位缓存 miss 来源。

### 修复
- 时间线导出中的遗留物类别此前显示为原始 `artifact`，现为「遗留物」。

## [0.5.5] - 2026-10-25

本版补齐「人在回路」：任务运行中可以直接给规划者一句话方向，采纳后自动失效；
同时把缓存观测、时间线浏览与凭据展示这几处日常摩擦削平。

### 新增
- **运行中战略提示**：任务总览新增「战略提示 / 测试方向」卡片，输入即落成 hint 节点并
  立即唤醒 planner；planner 采纳后调用 `consume_hint` 标记「已采纳」，不再每轮重复出现。
  新增 `GET/POST/DELETE /api/tasks/{id}/hints`；待采纳提示大小写不敏感去重、上限 50 条；
  `graph_overview` 只列 active 并给出精确的 `pending_hints`。
- 提示词增加代码持有的采纳纪律（旧库里的可编辑模板无需迁移也生效）；提示只是测试方向，
  优先级低于操作约束与授权范围。新增提示不会自动复活暂停/终态任务。
- 缓存探针支持 `openai` / `openai-responses` 协议与 DeepSeek 原生缓存字段，兼容网关
  前缀缓存（同前缀两次调用 + 粘性头）；探针默认使用 Go 风格 UA，避免 Cloudflare 拦截。

### 改进
- LLM 用量记录 `session_id`，指标补未命中 token 与冷启动调用数；压缩预留接入
  profile 的 `max_tokens`，不再一律按 20K 估算。
- 任务时间线支持服务端分页与「最新在前 / 最早在前」，默认最新在前；导出仍为完整正序。
- 播报板与节点详情里的凭据、遗留物默认结构化展示（打码 + 字段标签），可切换原始 JSON。
- 缓存命中率显示一位小数；LLM 配置页明确 `context_window_k` 是 K 单位并校验上限，
  修正 DeepSeek 上下文 1M / 输出 384K 的说明；commandcode 按模型提示协议限制。

### 修复
- 存量库补绑 planner 的 `coverage_matrix` 与 mainagent 的 `list_companies`。
- 每日堆叠图不再把缓存读重复计入；任务详情补显示未命中输入。

## [0.5.4] - 2026-10-24

本版先把「账算清、边界补上」，再削确定性浪费：每一条优化都能用指标验证。

### 安全
- **关闭授权边界 fail-open**：停机开关改为在目标提取之前判定；自定义 command/script/http
  工具与 MCP 工具纳入「动作类」，范围、凭据预算与停机开关不再因其名字不在解析表里而整条跳过；
  读类工具保持不受影响。
- 执行台账先登记 live 再 `cmd.Start`，孤儿对账加 2 分钟宽限，避免刚启动的执行被误标 orphaned。

### 可观测与归因
- **LLM 调用全量归属**：触发式运行（reporter/retester/playbook/旁路提问）的会话名是
  `conv-<id>`，此前 `worker`/`task_id`/`exploration_id` 全为空；现在显式写入，Token 视图可拆分。
- 新增 `GET /api/metrics`：每任务队列深度、worker 槽位、在飞 LLM 调用、意图状态分布，
  近 24h LLM 延迟 p50/p95（按 profile 与 worker），执行台账状态计数，DB 连接池与内存。
- 新增 JWT 保护下的 `/api/debug/pprof/*`。
- bench：模拟运行显式标记 `SIMULATED` 且**不参与聚合**；token 取不到记 unknown 而非 0；
  新增意图终态分布、首次据点耗时、每千 token 发现数。

### 性能
- `/api/stats` 的意图/目标/遗留物计数改用 `COUNT + GROUP BY`，不再每 5 秒读取最多
  10 万行节点及全部 JSONB。
- 仪表盘「最近发现」只取 8 条；`FindingStats` 加 20 秒缓存（全表聚合 + 归档 JSON 解析）。
- 待审批徽章只取计数，仪表盘只取前 3 条 + 总数，任务页只取本任务计数；不再每 5 秒拉全量行。

## [0.5.3] - 2026-10-24

本版是「成为渗透测试 agent」这条线上的集中升级：先让结论可信、评测可归因，再补打穿与自主性。

### 评测与策略
- **出厂默认全授权**：`policy.Default()` 不再预设「只读验证」——那会让 agent 结构上打不穿；
  策略机制、设置页与任务级快照都保留，需要收紧时按需勾选。
- **bench 入库并可归因**：挑战集外置（`challenges.json`）、每题指标落盘、`--runs N` 取中位数；
  产物按脚本位置落盘；提示词改为「追加段」，内置提示词改了 bench 自动跟随。
- planner 提示词强化「发散优先于收敛」，并落了契约测试与 A/B 基线（`bench/prompts/AB.md`）。

### 打穿深度
- **据点结构化 + `foothold_exec`**：据点记 protocol/host/port/credential_id 后可执行（ssh / webshell）。
- **`tunnel_open`**：经 ssh 据点开 SOCKS，隧道进概览、跨 worker 共享。
- **`loot_exec`**：用登记凭据直连 ssh/mysql 与 Windows/AD 的 smb/winrm/mssql/ldap（支持传递哈希）；
  明文经 0600 临时文件，不进命令与台账；**默认关闭**，设置页可开。
- **文件传输**：`loot_upload` / `loot_download`（scp / smbclient），本地路径限定在意图工作目录内。
- **OAST 带外确认**：接入 requestrepo，`oast_mint` / `oast_poll` 确认盲打类漏洞，命中自动记事实。
- **串行链落进图**：`depends_on` 前置依赖 + 认领闸门（前置无结论前下游不进 frontier）+ `unblock_intent`。
- **战果与 AD**：拿下机器即标 `owned`；战果→AD 机器连 `reaches` 边，概览给 `ad_owned` / `ad_reachable`。
- **`asset_neighbors`**：资产的直接邻域（父域/子资产/同根/同 IP/同 C 段），按任务范围过滤。
- **收官清理门**：未销账的遗留物挡住 `prove_goal` / `goal_met`，清不掉须 `accept_artifact_risk`。

### 自主性与稳定性
- 工具失败回一行「下一步怎么改」；执行快照补开头 8KB；新增 `grep_execution`。
- `get_worker_output` / trace 改读**尾部**（长任务此前只看得到开头）；planner 轮次续跑对话。
- **空跑 `no_output`**：跑完什么都没写回不再算 `done`，覆盖矩阵记「未测成」。
- 执行生命周期：默认存活上限（`exec_max_age_minutes`）、完成唤醒 planner、规划轮预算与重试、
  触发事件失败放回、`goal_met` 需证据、关闭 SDK 的 Bash 后台任务。
- **意图队列背压**：可领意图 ≥ 2×workers 时拒收常规新方向（priority ≥8 可绕过），
  新增 `drop_intent`；被拒方向记进 TodoWrite，避免延后变丢失。

### 交付质量
- 误报/重复/忽略/已修复不再算「确认发现」；报告资产计数按任务；`severity` 改为枚举校验。
- 报告 Agent 的详细分析（利用过程/影响/根因/修复建议）进入总报告；新增「范围与覆盖」段
  （分母、已测比例、未测清单、作业窗口）；截断会在摘要里声明。
- 交付包状态白名单 + 同指纹去重（只交代表项）；总报告点名重复登记、不再重复计数。

### 安全与设置
- 新增设置：`agent_loot_exec`（战果直接执行）、`agent_auto_retest`（自动复测）、
  `oast_*`（带外确认）、`opsec_noise_level`（静默模式）、`exec_max_age_minutes`。
- **静默模式**：planner/worker 提示词追加代码持有的操作纪律（先小后大、放慢、被检出就换、
  WAF 拦截做最小验证）；`detection_hotspots` 把真正响过的技术反馈给规划层。

### 其它
- 修好测试清理从不执行的根因（`defer Close` 早于 `t.Cleanup`）、共享固定值导致的幂等性问题，
  以及余下的 DB 写入静默吞错。

## [0.5.2] - 2026-10-23

### 登录安全加固（5 次失败锁 10 分钟 + 认证面审计）

- **账户级锁定**：同一管理员账户在任意来源累计 **连续 5 次** 登录失败后锁定 **10 分钟**，
  换 IP 也不能继续猜；锁定期间即使密码正确也返回 429 + `Retry-After`。成功登录清零。
- 原有 per-IP 节流（5 次 / 10 分钟）与全局失败预算（10 分钟 60 次）保留，三层同时生效。
- `change-password` / `change-username` 的「当前密码」校验接入同一套失败计数：持有效 token
  也不能无限次在线猜当前密码，第 5 次同样触发账户锁。
- JWT 校验只接受 **HS256**，并要求 token 必须带 `exp`（此前接受任意 HMAC 变体）。
- `?token=` 查询串凭据仅对 **EventSource**（`Accept: text/event-stream`）生效；普通请求只认
  `Authorization: Bearer` 或 `blade_token` cookie，避免 token 因复制 URL 多一份泄漏面。
- 审计确认已具备：全部 SQL 参数化、登录/改密请求体 4KB 上限、用户名常量时间比较、失败回包
  统一、bcrypt 固定执行（抗时序枚举）、CSP/X-Frame-Options/nosniff/Referrer-Policy、
  CORS 默认不发头（需显式白名单）、工作区路径穿越（词法 + 真实路径双重校验）、Markdown
  不渲染原始 HTML。
- 残余风险（部署侧）：知道用户名的人可故意触发账户锁（“5 次即锁”的固有取舍）；全新实例
  在完成初始化前不要暴露到公网；token 存于 localStorage 且 cookie 非 HttpOnly（XSS 即失窃），
  CSP 的 `unsafe-inline` 为 Next 静态导出所需；7 天 token 仅在改密码时轮换吊销。

### 管理员用户名可配置

- 管理员用户名存入 `settings.auth.username`（缺省/空 = 出厂的 `BLADE`，老库无需迁移）；
  登录按**配置的用户名 + 密码**一起校验，用户名错也照常做一次 bcrypt，避免时序探测。
- 首次初始化可指定用户名；新增 `GET /api/auth/account` 与
  `POST /api/auth/change-username`（需当前密码，返回 sub=新用户名的新 token）。
- 侧栏「账户设置」可修改用户名；登录页/设置页不再把 `BLADE` 写死。

### 目标侧痕迹中性化（提示词硬约束）

- 所有 agent 的 system 提示词新增一条 code-owned 规约：在目标上创建/发送的**用户名、密码、
  邮箱、文件名/目录名、webshell 名、计划任务/服务名、数据库记录、User-Agent、回调域名**
  等，不得出现 `BLADE` / `blade` 或项目特征（如 `blade-test-marker`、`blade-shell`、
  `/opt/blade`）；一律使用与目标业务相符的中性词，已留下的带特征痕迹要登记并清理。
- 出站产物语言规约里的标记示例从 `blade-test-marker` 改为中性 `ops-test-marker`。
- 只约束"发给目标/留在目标上的东西"；平台内部的意图、事实、报告不受影响。

### 发现列表直接显示排除原因

- 「已排除」（`ruled_out`）在发现列表与任务发现页直接显示「排除原因：…」；「存疑待补证」
  （`open_proof_gap`）显示「待补证：…」——反证/缺口随列表 DTO 下发，不必再点进详情页。

### 登录页用户名可编辑 + 全局代理池（Clash / 超时切换 / 防泄漏）

- 登录页的用户名改为**可编辑输入框**，与密码一起提交并校验（不再把 `BLADE` 固定成只读值，
  也不再删掉用户名字段）；后端仍只认该管理员账户，错的用户名/密码统一返回“用户名或密码错误”。
- 全局代理从单地址升级为**代理池**：每行一个 `http/https/socks5` URL，Clash 直接用混合端口
  （如 `http://127.0.0.1:7890`）；服务端按健康检查自动切换，并用连续失败阈值与冷却防抖。
- **绝不直连**：配置了候选后，全部代理不可用时出口切到本机黑洞端口并阻断出网，不会回落到
  真实 IP；健康检查本身也强制经候选代理（HTTP CONNECT / SOCKS5 远端 DNS）。
- 捕获开启时热切换 MITM 上游；捕获关闭时 Agent 每次 run 解析当前出口（已启动的旧进程保留
  旧代理，代理失效则连接失败——失败关闭，不直连）。LLM 与网络搜索的代理仍各自独立配置。
- 兼容 Clash 常见的 `socks5h://`（归一为 socks5，域名仍由代理远端解析）；设置页保存失败会
  内联显示原因，保存后轮询探测状态；只输入未保存时显示"有未保存的修改"，不再一直显示检测中。
- 新增「检测出口 IP」：按需经每个候选代理查询出口 IP（**只走代理，不发起直连对比**），
  出口 IP 与本机网卡地址相同时标红；查询 URL 可配（默认 api.ipify.org）。

### Token 预算耗尽改为暂停任务（由用户决定是否继续）

- 预算到 100% 不再复用超时收尾时序（停派 → drain → 终局 planner → 定终态），改为**暂停任务**：
  停止派发新意图、取消在跑的 Planner/Worker（运行中的意图退回 open），**不终止、不出终局报告**。
- 任务页点「继续」即可接着跑；用户继续后，同一档预算不再重复打断，修改预算值后重新生效。
- 暂停会走完整的人工暂停路径（持久化 paused、取消主 Agent 回合、并发对账），重启后仍保持暂停。
- 95% 提示文案同步改为"耗尽时暂停，由人决定是否继续"。

### LLM 流式调用加超时（修复休眠唤醒后任务卡死）

- 机器休眠唤醒/代理断开后，向 LLM 的请求可能卡在"请求写不出去"或"流不再来数据"；
  net/http 没有写超时，此前会一直挂到 run 预算（且预算按单调时钟计时，休眠期间不走）。
  现在连接阶段 2 分钟、流空闲 3 分钟，超时按既有重试策略重试；非流式不套空闲超时。
- 依赖 Norma **v0.5.4**（`llm/retry.go` 的 `doStream` 超时与测试）。

### Worker 编号改为任务内序号

- 会话页的 `Worker #N` 不再用全局意图 id（任务 1 到 20，任务 2 会从 #21 继续），改为
  **任务内 1-based 创建序号**（按意图创建顺序）；`/api/exploration/intents` 新增
  `worker_seq` 字段，列表、会话标题、操作提示与确认框统一使用它，接口调用仍用真实意图 id。

### 指纹打法库：打穿一次，同类目标下次直接复用

#### 新增的功能

- **打穿自动沉淀**：worker 调用 `report_foothold` 拿到据点（shell/会话）后，自动唤起
  「打法沉淀」agent：读取该意图的完整执行过程与目标资产的真实指纹（technologies /
  favicon MMH3 / 服务端口 / 页面标题），提炼成一张**可跨目标复用**的打法卡片（识别线索 →
  验证 → 利用 → 落地 → 提权/横向 → 坑与失败分支），脱敏后入全局库。
- **指纹匹配与自动注入**：规划者/worker 的态势（`graph_overview`）新增
  `matching_playbooks`——按本任务范围内出现的技术栈/favicon 命中的历史打法（top 3）；
  `lookup_playbooks` 可按资产 id 或指纹取完整步骤。匹配是启发式打分（favicon 100、
  非通用技术每项 30、通用技术只做弱加分），**只有通用标签（nginx/php）不会单独命中**。
- **实战反馈闭环**：`record_playbook_feedback(worked|failed|inconclusive)` 累计成功率、
  刷新「最近验证」，检索结果按 指纹匹配度 → 成功率 → 最近验证 排序；同一指纹/手法的再次
  沉淀会更新原卡片（revision+1），不重复造卡。
- **「打法库」页面**：列表（标题/指纹/战绩/检索次数/最近验证/状态）、搜索与状态过滤、
  详情（Markdown 步骤与原始证据）、废弃（必须写理由）/恢复。

#### 说明

- 打法库是**全局**的（跨客户）：卡片记录来源客户与任务用于审计；提示词强制脱敏
  （不写凭据、token、cookie、客户域名/IP），路径与 payload 保留。
- 只沉淀 `confidence=high`（真实拿到据点、可复现）的打法；未确认的不入库。
- 存量库启动时自动播种 `playbook` agent、触发器与工具绑定；worker/planner/pentest
  的默认提示词各追加一版（可在提示词历史里找回旧版本）。

### 报告：写全利用细节（绝对路径、访问入口、命令回显）

#### 新增的功能

- **报告撰写模板升级**：默认提示词要求报告必须包含「利用过程（详细）」（按时间顺序，每步
  动作 → 请求/命令 → 回显 → 结论）、「关键位置与产物」表格、「执行过的命令与回显」、
  「清理与遗留物」。上传 webshell 这类落地物必须同时给出**目标上的绝对路径**与**访问 URL**、
  写入方式、权限与当前状态——只写"传上去了、能连上"不再合格。
- **上报侧补齐原始材料**：worker / 独立渗透 agent 的 report_finding 要求 evidence 写清
  目标、入口、绝对路径、访问方式、逐条命令与关键回显；落地文件同时用 report_artifact 记一条。
- **report_artifact 新增 `url`（访问入口）**：与 `locator`（目标上的绝对路径）配套；
  任务级 Markdown 报告同步渲染「访问入口」。
- **未确认的漏洞不再写报告**：`update_finding_report` 保存前校验确认状态——只有
  `confidence=high`、处置状态为「已确认」、或最近一次复测为 `reproduced`/`fixed` 才放行；
  已撤回/误报/已排除/重复一律拒写（处置结论优先于自评）。报告撰写提示词也要求先确认
  再动笔，未确认时如实说明缺口、不生成报告。

#### 说明

- 旧库启动时自动追加一版 reporter 提示词并切过去（`reporter_prompt_detailed_exploitation_v1`），
  旧版本保留在提示词历史里；report_artifact 的 schema 通过 `tool_schema_refresh_v10_*`
  刷新，绑定与开关不变。

## [0.5.1] - 2026-10-22

### agent 执行面降权（可选：`BLADE_AGENT_USER`）

#### 新增的功能

- **agent 可以不再与服务端同权**：设置 `BLADE_AGENT_USER=blade-worker` 后，Bash（含后台任务、
  交互式 shell）、长任务 `run_execution`、自定义工具都以该用户执行（`SysProcAttr.Credential`，
  只保留主组）；`jwt.key` / `config.json` / 数据库口令因此不再被一条提示注入就全部拿走。
- **子进程环境清洗**：`ANTHROPIC_*` / `OPENAI_*` / `BLADE_*` / `AWS_*` / `GH_*` 及名字含
  `API_KEY`、`SECRET`、`TOKEN`、`PASSWORD`、`CREDENTIAL` 的变量不再继承；`HOME` / `USER` /
  `SSH_AUTH_SOCK` 等指向服务端用户的条目改写或剔除。
- **文件工具收口**：Read/Write/Edit/MultiEdit/LS/Glob/Grep 只允许 `data/`、skill 目录与
  `BLADE_AGENT_READ_ROOTS` 内的真实路径（软链解析后再比对；隔离模式下 Grep 不走 rg 子进程）。
- `data/` 树启动时交给 agent 用户（目录 setgid + 组可写），run 目录 `0775`，agent 写自己的产物
  不受影响；`-data` 若包含密钥/配置目录则**拒绝启动**（否则降权是假的）。

#### 说明

- 未设置 `BLADE_AGENT_USER` 时行为与之前完全一致（agent 与服务端同权），启动日志会留一行提示。
- 依赖 Norma 新增的 `tool.SetExecHook` / `tool.SetPathGuard`（v0.5.3）；Windows 不支持降权。

### 会话页：给运行中的 Worker 发提示（实时注入，不是暂停续发）

#### 新增的功能

- **运行中的 Worker 现在可以直接发消息**：消息在它**下一次工具调用之前**送达，并拦掉那一次调用、
  由模型据此改道——不打断、不丢已积累的上下文。此前只有两条路：先暂停再发（走 `runDetachedIntent`，
  语义是"续发"：这条 run 结束、消息作为下一轮输入重开一次，中间那次 run 白结束），或 `/btw` 旁路
  提问（只回答、不进 run）。实现上复用的是 planner 早就有的那条 steer 通道（`Engine.SteerWork` +
  `steerHooks.PreToolUse`），这次只是把它接到人工入口与 UI 上。
- **归属文案按来源分流**：worker 看到的是「【人工实时提示】…（这是人（操作者）对本意图的即时指令…）」；
  planner / 主 Agent 的 `steer_work` 仍是原来的「【规划者实时纠偏】…」，一字未改。"谁在下令"是 worker
  判断要不要推翻当前打算的依据之一，把人工提示写成规划者发的会让它误判上级。
- **独立留痕**：注入成功时落一条 `worker="user"` 的活动（会话页里正常显示成人发的消息），与
  「worker 真被拦下」那条 `PreToolUse` 记录分开——前者证明人发了，后者证明送到了。
- 输入框在运行中时给出发送键（输入 `/btw` 时让位给旁路提问键，暂停键保留），placeholder 与 toast
  按状态分流。

#### 说明

- **投递只在内存里**：这条 run 若在下一次工具调用之前就结束（或进程重启），消息不会送达。此时接口
  不做静默排队，只在"压根没有在跑的 work"上如实回 409，让用户重发。要"一定不丢"，得再加一层持久化
  的待投递队列（下一条 run 领到该意图时先注入）。
- 已暂停的 Worker 仍是原来的续发路径，行为没有变。

## [0.5.0] - 2026-10-20

### 更名与对外标识去特征

#### 变更

- **项目对外标识全面换新**：仓库名、Go 模块路径、可执行文件名、环境变量前缀、界面显示名一次换完
  （567 个文件），目的是**不留暴露用途与出处的特征**，同时满足"被扫到也认不出是什么"的那半边。
  · 仓库改名（GitHub 会重定向旧链接；**Releases 跟随仓库**，所以一键更新仍然可用——已部署的
    旧版本走的旧路径会被 302 到新仓库）。原作者留下的 `upstream` remote 一并移除（那个仓库早已不可达）。
  · Go 模块路径改为 `github.com/lin9527ya/blade`（185 个文件）；入口目录 `cmd/blade`。
  · 环境变量前缀统一为 **`BLADE_*`**（`BLADE_PG_DSN` / `BLADE_LLM_*` / `BLADE_SCOPE_ENFORCEMENT` /
    `BLADE_KILL_SWITCH` / `BLADE_TAG` / `BLADE_CONFIG` / `BLADE_SKILL_DIR` / `BLADE_BTW_MAX_OUTPUT_TOKENS`；
    前端的 `AUTOPENTEST_API` → `BLADE_API`）。**旧前缀不再兼容**——升级时要改自己的 `.env`
    与 systemd unit（`deploy/blade.service` 已同步）。
  · 可执行文件改为 `blade`（`start.sh` 的 `BIN`、Dockerfile 的 `/app/blade`、
    `deploy/blade.service`、CI 的 dist 路径都同步）。
  · 界面：默认标题改成**中性**的 `BLADE`（原来的标题会把用途写在 `<title>` 里，被扫到一次就等于
    告诉对方这台机器上有攻击平台）；图标与 logo 换成新的 `favicon1.ico`（16/32/48），
    旧的 `logo.svg` 删除。
  · `docker-compose.yml` 的镜像不再指向**上游作者的**外部镜像，改成 `build: .`（本地构建）；
    同时修掉上一版 ports 段的 YAML 缩进错误（会让 `docker compose` 解析失败）。
- **数据库**：新装默认用 `blade` 用户与库（`install.sh` / `docker-compose.yml` 的默认值）；
  本机已存在的库已迁移（备份 → 以旧库为模板建 `blade` 库 → 指向新库），旧库暂时保留以留回滚余地。
- **未改**（外部不可见，改它们只有迁移风险）：Go 包内的变量名与函数名里不含品牌；
  运行期数据目录仍是 `data/`；PG 数据卷名未变（只在 `docker volume ls` 可见）。

### 公网部署隐身与加固（默认不暴露 / 去指纹）

#### 变更（**默认行为变了**）

- **默认只绑 loopback**：`-addr` 默认从 `:8787` 改成 `127.0.0.1:8787`；Docker 镜像 CMD 的流量代理
  从 `:8788` 改成 `127.0.0.1:8788`；`docker-compose.yml` 的 8787 映射改成 `127.0.0.1:8787:8787`；
  `install.sh` 起 Postgres 改成 `-p 127.0.0.1:5432:5432`。
  · 理由：**测绘引擎（FOFA/Shodan/ZoomEye/Censys）收录的前提是"扫到你的端口"**，所以默认不暴露
    是唯一有效的手段——要对外必须先显式写出来。此前照文档 `-addr :8787 -proxy :8788` 部署就是全暴露，
    而 Docker 镜像更把流量代理绑成 `0.0.0.0:8788`。
  · **本机自用不受影响**（本来就是 127.0.0.1 访问）；从别的机器/局域网直连 8787 会连不上——这是有意的。

#### 新增的功能

- **开放代理护栏**：`go-mitmproxy` 的 Options 里**没有**来源过滤/认证 hook，所以流量代理一旦绑到
  loopback 之外就是个**无认证的开放代理**（任何人可借它上网，测绘引擎直接标 open proxy）。
  现在**默认拒绝启动**，要开放必须显式加 `-allow-open-proxy`；管理端绑非 loopback 时也会提示
  正确的暴露方式。判断放在 flag 解析之后、碰数据库之前。
- **`/api/health` 不再自报家门**：从「自报服务名与版本号」改成只回 `{"ok":true}`
  ——它免认证，原样返回等于公网上任何人请求一次就知道这是什么、什么版本。版本移到需要登录的
  `GET /api/system/info`（前端顶栏改读它）。
- **CORS 默认不发头**：此前无条件 `Access-Control-Allow-Origin: *`；单机自用平台的前端与 API 同源，
  根本不需要它，而"无脑全开放"既是可指纹特征、也把 API 暴露给任意网页的跨源读取。现在只对设置
  `cors_allowed_origins` 里显式列出的来源发（填 `*` 才是真全开放，得自己写出来）。
- **显示名可配**：设置 `site_name`（空 = 内置名）覆盖运行时标题——名字是低成本指纹。静态 HTML 里的
  名字是构建期常量（`web/src/config/app-config.ts`），要连它一起换掉得改那里重新构建。
- **`deploy/` 部署包**：`README.md`（两套方案 + 部署后自检清单）、`cloudflared.yml`（Cloudflare
  Tunnel：源站零入站端口，最隐身）、`ufw-cloudflare.sh`（只放行 Cloudflare 段，段从官方端点拉）、
  `nginx-cloudflare.conf`（CF 真实 IP + SSE 免缓冲 + 只接受 CF 来源）、`blade.service`（systemd 单元，
  与 start.sh 的 0/75 退出码约定配套）。README 的部署章一并改写（原来教人绑全接口）。
- 验收 accP42 + `listenIsLoopback` 单测。

#### 说明

- **公开 CA 的证书会进 CT 日志**（Cloudflare 边缘证书亦然）→ 用域名就必然域名公开；但**源站 IP 可以
  不公开**。所以推荐 Cloudflare Tunnel（源站零端口）或 CF 代理 + 防火墙只放 CF 段；源站证书用
  **Cloudflare Origin Certificate**（不进 CT），别用 Let's Encrypt。

### 出站产物语言（OPSEC）

#### 新增的功能

- **「发给目标的东西用什么语言」成为可切换的设置**：命令与参数、payload、落地的文件名与目录名、
  脚本注释——这些是**目标与它的日志能看到的**，与"界面语言"是两件事，所以刻意分开设置
  （耦合起来会出一个很隐蔽的错：切个界面顺手就改了出站内容）。
  · `artifact_language`：默认 `zh`（**不约束**，一个字符都不加——中文本身不是错，打中文站点时
    中文的探针参数、中文用户名枚举本来就该用中文）；切到 `en` 后，一段**code-owned** 的规约段随
    系统提示词下发（与 P20 策略段同一纪律：只能改设置，改不掉那段规约），要求出站产物一律 ASCII
    英文，并**给业务需要留门**——确需中文时照用，但要在意图或 fact 里写明理由，便于复盘时区分
    "业务需要"与"手误"。
  · 落点在 `deferredSystem`（四个 agent——planner/worker/mainagent/chat——的共同出 system 段处），
    一处覆盖全部；写错取值当场 400 且不改动已存值（存进去会被当成"不约束"静默放行）。
- **中文痕迹标注**：出站命令里出现**汉字**时，审批审计与审批卡上多一条「语言痕迹」的可检出性
  笔记——**只标注，不拦**（中文有时就是业务需要）。它走已有的 opsec 通道，所以报告/概览/工具/
  只读一览全部自动覆盖，不新增审计字段。
  · `opsec.Note` 新增 `Detector`（`""`=关键词匹配 / `"han"`=代码判定）：现有 `Match` 经
    `regexp.QuoteMeta` 只支持字面词，"含汉字"是字符类，塞不进去——而且"命中关键词"与"按字符集
    判定"是两种不同的判断，混在一个字段里读不懂。
  · 判**汉字**而不是"非 ASCII"：全角标点、emoji、重音字母都不指向任何母语，标它们只会制造噪声。
    命中时把**具体是哪几个字**写进回执（`本次命中：测 试`），而不是只说"含汉字"。

### 界面中英切换

#### 新增的功能

- **界面语言可切（中 / 英）**：右上角新增一个语言按钮（一键互切），「界面偏好」面板里也有同一行。
  选择存在偏好 cookie 里（与主题/字体同一套机制），刷新与重启都记得住；切换即时生效，
  并同步 `<html lang>`（读屏、浏览器翻译、`:lang()` 选择器靠它）。
  · **中文是源文，英文走词典**（`web/src/lib/i18n/en.ts`）：`t("prefs.title", "界面偏好")` 的
    第二个参数就是中文原文。这样不必维护一份与代码并行的中文表（那种表会漂移成"页面上是 A、
    表里是 B"），而且**英文缺条目时回落显示中文**，不会把 `prefs.themePreset` 这种内部键名
    印到界面上——缺翻译是个已知的中间状态，不该变成可见的故障。
  · 未引入 i18next 之类的依赖：本项目界面已经全是中文，需要的是"把中文翻成英文"的单向能力
    与一个开关，而不是从零组织的资源系统（CSAI 用的是 i18next + `data-i18n` 属性扫描，那是给
    多语言从零起步的项目用的）。
  · **本批覆盖**：右上角偏好面板（原为英文，已全部中文化）、侧栏导航与分组、搜索面板、顶栏
    语言按钮。其余页面文案（约 110 个文件）按页迁移中——**没翻到的地方显示中文原文**，
    随时可以继续补。

### 图数据摄入：agent 在目标里跑出来的枚举结果也能落进图

#### 新增的功能

- **补上"只有页面导入"那个缺口**：域内图（SharpHound）与云上图（IAM 授权明细 / K8s RBAC）
  此前只有页面/HTTP 一个入口——而现实里最自然的获取时刻恰恰是**打进去之后**：在域内机器上跑
  `net group /domain`、SharpHound，或拿着偷到的 key 跑 `aws iam get-account-authorization-details`。
  那时产物只能压进 fact 与执行台账，图还是空的，规划层也就看不到"从这点能走到哪"——
  而图上多一条边少一条边，直接决定下一轮派什么意图（同 P27/P29 战果层要解决的那件事）。
- 新增两个 agent 工具：`ingest_ad_data` 与 `ingest_cloud_data`（默认绑 planner / worker / mainagent，
  worker 是产出方）。入参是**文件路径（或目录）**与/或**内联 JSON**；回执说清导了什么、
  认出哪些高价值目标、哪些没建模，并指下一步用 `ad_paths` 读路径。
- **与页面导入同一份实现**：两个工具走的是同一条 `plan/apply` 路径（为此把两个 HTTP 处理器里的
  计划与应用各抽成一个函数）。页面能导什么、agent 就能录什么，图与口径不会漂移成两套。
- 它们不产生对目标的动作（读的是已经拿到的数据），因此不过 RoE/命令门；据此去打仍走既有的门。
  没有任务上下文时不放行——图数据总得挂在某张图上。

### 云上枚举结果导入（云原生面）

#### 新增的功能

- **把云上的身份与授权读成同一张图**：新节点 kind `cloud_object`（`payload.category` 分
  account / user / group / role / policy / service_account / cluster），吃两种**离线枚举结果**，
  按内容判、不按文件名：
  · AWS `aws iam get-account-authorization-details` 的输出——用户 / 组 / 角色 / 托管与内联策略、
    组成员、附加关系、角色信任（**谁可以 assume 它**）；
  · K8s `kubectl get clusterroles,clusterrolebindings,roles,rolebindings,serviceaccounts -A -o json`
    的输出——主体 → Role/ClusterRole 的绑定（ServiceAccount 按 `ns/name` 归一，
    `system:authenticated` 这类宽主体带 `broad` 标签）。
  · **平台不持有云凭据，也不该持有**：枚举在有凭据的那台机器上做（aws-cli / kubectl / ScoutSuite
    之类），平台只读离线结果。这既是部署现实（云凭据交给一个渗透平台保管，本身就是个新风险面），
    也是本项目唯一能端到端验证的形态（本机没有云 CLI、没有云凭据）。
- **与域内共用同一条路径算法**：云上关系**不新造边**——组成员是 `member_of`，策略附加/内联与
  K8s 绑定都落在 `can` 上（`attrs.rights` 写清 `attached` / `inline` / `assume_role` /
  `clusterrole:xxx`）。于是攻击路径视图零改动就把「谁能拿到 admin 策略 / 集群管理员」读出来了，
  域内与云上还能连成一条链（"从一台机器上的凭据到云上 admin 角色"正是要连起来看的那种路径）。
  · 管理员等价**只认一种写法**：AWS 的 `Action:* + Resource:*`、K8s 的 `verbs:* + resources:*`。
    不做"看起来很大"的推断（`iam:*` 之类是强权限但不等价于完全控制）——判宽了，高价值目标这张表
    就失去分辨力。
  · 路径起点收**用户与 ServiceAccount**（泄漏的 SA token 与口令一样常见），**不收角色**：角色是
    "代入的目标"，把它当起点会让"某角色挂着 admin 策略"这种一跳结论把真正那条路挤掉。
  · 未建模的东西**如实计数**（指向服务主体的信任、Namespace 对象…），不静默丢。
- 前端：任务的「攻击路径」标签页（原「AD 攻击路径」）里多一个「导入云上枚举结果」，
  与域内导入共用同一套预览/应用纪律与同一个界面组件。

### 事前可检出性（OPSEC 知识库）

#### 新增的功能

- **动手之前就知道"这一手会留下什么"**：新包 `opsec/` 是一份**保守的**可检出性知识库——端口扫描、
  爆破、LSASS 抓取、横向执行（PsExec/WMI/at）、DCSync、Kerberoast、目录枚举、下载执行、反弹 shell、
  读敏感文件、提权枚举、清理痕迹，各给出「留在哪（目标系统日志 / EDR / 网络侧 / 应用日志 / 本机痕迹）、
  具体信号（Windows 事件 ID、sysmon、auditd…）、预计可见度（低/中/高）、一句人话」。
  · 它是 P31（检测验证）的**另一半**：P31 答"这一手**被检出**了吗"（事后、有证据），这里答
    "**预计**会落在哪里"（事前、知识库依据）。措辞刻意分开——把预期读成实测正是本仓一路在防的读法。
  · **命中不了就明说没收录**，并写明"这不代表没有日志"。若返回空列表而不作声，读的人很容易把
    "没有提示"当成"没有日志"——那是这个功能唯一的、也是最危险的失败方式。
  · 不教规避：降暴露在本平台是另一套机制（授权范围、作业时间窗、三层拦截与人工审批）。
- **三个落点**：① 判定时随**审计**一起落库（`intercept_pending.audit.opsec_notes`），审批卡上直接
  显示"这一手会留下什么"——人做决定的那一刻最该看到它；② agent 工具 `opsec_notes`（规划/执行/主
  Agent 三面），挑手法、判断要不要先和蓝队打招呼时先查一眼；③ worker 提示词写明它与 P31 的分工。
- **只读一览**：系统设置「安全与策略」里列出整张表（按预计可见度从高到低），连同两条口径一起
  写清——「预计 ≠ 实测」「没收录 ≠ 没有日志」。不知道边界，人就会把"工具没提示"读成"这一步没日志"。

### 作业时间线

#### 新增的功能

- **把台账 / 审批 / 发现 / 战果 / 检测验证串成一条可交付的线**：`GET /api/tasks/{id}/timeline` 与
  导出 `…/timeline.md`。它是**读模型、不新增表**（某一段存一份就多一个会漂移的副本），默认只列
  **里程碑**，原始工具流水要 `kinds=all` 才带——一条线上九成是"第 N 轮工具调用"的话，客户看不到重点。
  · 每一格带状态（服务端翻译成"已取消/已撤回/未检出"）、判定来源与理由、以及指回原始记录的
    `ref_type/ref_id`；执行那一格带出取消理由，审批那一格带出"为什么放行/拒绝"（授权边界真的生效过的证据）。
  · 检测验证的三态各说各的（unknown ≠ 未检出），凭据只出指纹不出明文；截断取最新一段并如实报出条数。
  · 导出与页面**同一份装配**：客户拿到的那份不该和界面对不上。前端在任务详情新增「时间线」标签。

### 凭据可利用面

#### 新增的功能

- **凭据从"在手/掉了"变成"能据此行动"**：credential 节点 payload 增 `targets[]`（host/port/service/
  protocol，以及**每条目标自己的** verified/evidence）。**不给节点加顶层 verified**：验证是对某条
  目标的结论，不是对本体的结论——同一条口令在 A 机器能登、B 机器不能很常见。
  · 工具 `report_credential` 增 targets；新增 `verify_credential`（后来真的登成功了就补上，不新记
    一条凭据）。**声称 verified 却没 evidence 一律拒收**——它会被规划层拿去规划"直接用这条凭据横向"。
  · **明文只在受控入口出，且留痕**：新增 `db.CredentialFingerprint`（sha256 前 8 位），报告、概览、
    界面都只印指纹；节点接口下发的 payload 里 `secret` 被摘掉（换成 `secret_redacted` 标记）；
    要看原文走 `POST /api/credentials/{id}/reveal`（POST 而非 GET：有副作用——写一条"谁什么时候看过"）。
  · 规划提示词说明怎么按 targets 派意图：`verified: true` 的直接派"用它登 X 做 Y"，只有待验证目标的
    派一条**验证性**意图（成功就 verify_credential，失败如实记 fact）。

### 停机开关与作业时间窗强制

#### 新增

- **一键停机（kill switch）与作业时间窗的执行侧**：此前时间窗只在拦截层按调用判定，而且
  `scope_mode=off` 时**连它一起跳过**——"设了窗口却什么都没拦"。现在"停"有两层：
  拦截层管这一次调用放不放行，执行侧（`server/scope_enforce.go`）管整个平台还该不该跑。
  · **作业时间窗与 scope_mode 解耦**：窗口外硬拒（不再随模式降级）。到点由 scheduler tick
    暂停所有在跑任务、取消在跑的长任务，并在任务时间线留一句为什么停的。
  · **停机开关**：一条 API 立即全停（不等 5 秒 tick），带回执——谁、何时、为什么、停了几条，
    历史留 10 条。**解除不自动恢复任务**：恢复意味着平台重新对目标动手，那一下该由人按下
    （页面上有「继续全部暂停任务」）。环境变量 `BLADE_KILL_SWITCH` 可强制停机：出事的原因
    可能就是平台自己，那时"从界面上关掉它"这条路本身不可信。
  · **停止状态下不起任何新工作**：不补位、不触发 agent、不跑计划任务——否则一个 5 分钟一次的
    计划任务，在停机一小时里会堆出十二条跑不动的任务。排队任务保持排队（位置不丢）。
  · 前端：设置页「停机开关（紧急停止）」卡 + 窗口执行状态；全局状态条（停机 / 窗口外 /
    窗口设置解析失败），任务详情这类全幅页也显示。验收 accP35。

### AD 攻击路径导入

#### 新增

- **BloodHound / SharpHound 采集结果导入任务图，并推出域内攻击路径**：一种新节点 `ad_object`
  （`payload.category` 分用户/组/机器/域/OU/GPO）+ 四条新边 `member_of` / `admin_to` /
  `session_on` / `can`；具体权限名（GenericAll、DCSync、CanRDP…）放在边上的 `attrs.rights`
  ——权限名是开放集合，每加一个就改列级 CHECK 是不可接受的。数据进的是**任务的探索图**，
  所以攻击路径视图、报告、图视图零改动复用（`server/attack_chains.go` 的"不引入新模型"）。
  · 导入契约照资产导入：`{task_id, files[]}`，预览只读、应用才写，两条路径同一份计划；
    节点身份是 **SID**（同一份采集导两次只合并、不新增），未采集的引用造**明确标记的 stub**
    （DN / 知名 RID / 域信任目标）而不是把这条边丢掉；ACE 只收"拿了这个能往下走"的白名单，
    跳过的按名字计数如实报出。
  · 路径重建（`db/ad_paths.go`）：**会话边反着走**（机器 → 账号：控住机器就能取上面那个账号的
    凭据，横向最经典的一跳），多源 BFS 取到高价值目标（DA/EA/DC）的最短路，默认起点是
    **非特权账号**——否则"DA 一跳走到 DA"会把真正那条路挤掉。任务页「AD 攻击路径」标签、
    报告 AD 段、agent 的 `ad_paths` 工具与 `graph_overview` 的 `ad_graph` 摘要**三处同源**。
  · 导入是数据摄入、不产生对目标的动作，因此不过 RoE/命令门；据此去打仍走既有的意图与命令门。
    验收 accP34。

### 战役层（P33）

#### 新增的功能

- **任务之上的归属与聚合**：`server/manager.go` 的注释一直写着 `Task is one engagement`，而真实
  红队作业的单位不是「一个任务」而是「一次作业」——一个客户、若干目标、一份交付物；跨目标作业此前
  只能靠人记住哪几个任务是一起的。新页「战役」：归属 + 聚合视图（技术覆盖、检测三态、战果计数）。
  · **刻意做薄**：只做归属与聚合，不做编排——依赖、顺序、调度仍全在任务层；一个任务至多属于一个
    战役（0/1，可空），"同一个任务算不算两次作业的一部分"是个没有答案的问题，允许 N:N 只会让人纠结。
  · **删战役只解绑、不删任务**（FK `ON DELETE SET NULL`），回执里如实说解绑了几个：任务是被归档
    与交付的单位，不该因为"把作业归错了组"而消失。
  · 归属走**声明式单路由** `PUT /api/campaigns/{id}/tasks`（一次给出应当包含的全部任务，多退少补
    由服务端算），比"逐个加/逐个删"少一半路由也更难用错；判重看归一化后的名字。
  · 聚合复用全局那几条判定（`db.TechniqueTally`、检测三态逐条读 state），不另写一套——否则战役
    视图与任务报告会报出两个不同的数字。

### 授权范围（RoE）可配置（P32）

#### 新增的功能

- **作业时间窗与空间门模式一起搬到系统设置页**：`intercept_scope_hours` 支持
  `09:00-18:00`、多段 `09:00-12:00,14:00-18:00`、**跨夜** `22:00-06:00`，空 = 不限时；
  区间左闭右开（"到 18:00"不含 18:00 那一刻起的动作），时区取本机。
  · 此前 `intercept_scope_mode` 只能改库或环境变量，而授权边界是客户验收时会核对的东西，
    藏在 settings 表里不合适——两者一起做成页面可配（单独给时间窗加 UI，会让更基础的模式开关
    反而更隐蔽）。
  · 落库**前**校验窗口：存进一条解析不了的，之后**每一次**工具调用都会落到人工确认上，而用户
    多半要等任务跑不动了才发现；当场退回并说清怎么写便宜得多。
  · 改完即时生效（拦截层每调用现读设置）。时间窗的**强制执行**（到点全停、与模式解耦）见上文的
    「停机开关与作业时间窗强制」。

### 检测验证 / 攻击路径 / ATT&CK 覆盖（P31 / P30）

#### 新增的功能

- **检测验证（P31）**：新节点 `detection`——一次进攻动作做完之后，防御侧有没有响。这是「平台」
  与「扫描器」的分水岭：只会打的是扫描器，能回答"这套防御拦不拦得住"的才是平台。
  · **最要紧的一条：`unknown` 必须独立存在**。「我们没看到」和「它没拦住」是两件事，把 unknown
    并进 `not_triggered` 就是把"日志没留 / 没权限看"读成"防御没拦住"——那给出的结论比不给更危险。
    这条纪律在六处一致：schema 三态 CHECK、工具枚举校验、概览三态分别计数、报告三态各自成词、
    报告末尾的防误读脚注、worker 提示词（并写明"环境里根本没有日志可查时，不要为了凑数去记"）。
    概览**不产生「检出率」**。
- **攻击路径（P30）**：报告的「攻击路径」一节由 `intent --uses--> 战果` 与 `intent --yields--> 战果`
  两种**早已记在图里的边**接起来读——不引入新模型。节点只取战果（findings/facts 是结论不是台阶，
  混进来路径会变成流水账），起点是"没有被任何一步产出的战果"（自己打下来的第一次落脚）；中途
  没善终**但只要有产出**就算一跳（产出是真的，与战果口径同一精神）。
- **ATT&CK 技术覆盖（P30）**：`add_intent` 新增可选 `techniques`（T1190 / T1552.001…），**只校验
  ID 形状**——查真伪要内置一份会过期的表，而形状合法但其实是错的 ID 读者一眼能看穿。非法项**丢弃
  而不是拒绝整条意图**（标注不是约束，标错一个 ID 不该让整条方向作废）。技术标在跳上而不是另起
  一表：「用 T1552.001 读了凭据、拿到 wp_user」才是一句完整的话。

### 战果层与战果轴（P27 / P29）

#### 新增的功能

- **据点与凭据成为一等公民（P27）**：两个新节点 kind `foothold` / `credential`，**复用既有的
  节点/锚点/边机制，不新造存储**（血缘、跨任务继承、概览都是免费的）。此前 agent 真打穿一条链
  （拿到 shell、读到凭据、横到第二台）之后，产物只能压成一段 fact 文本：规划层看不到"我有哪些
  据点、能横到哪、握着哪些凭据"，每轮都从外面重新打一遍，报告里的"提权/横向"也只能靠文案。
  · 工具 `report_foothold` / `report_credential`（worker + 主 Agent 两面；worker 是产出方，
    必须当场记），**故意比 `record_fact` 严一档**：summary / evidence / confidence 三者缺一不可
    ——战果会被规划层当作既定事实拿去规划，一条编出来的 shell 会让后续所有意图跑空、且看不出是
    哪里错的，所以宁可拒收。
  · 状态只有两态（在手 / 掉了）：战果的全部价值就在"现在还能不能用"，再多的状态只是要人维护、
    且没人会维护的字段。它们不进 cold-digest，所以不会被折叠吞掉。
- **战果轴：意图声明在动用哪条战果（P29）**：新增边 `intent --uses--> 战果`。planner 派意图时用
  `uses_loot_ids` 声明它在动用哪次已得的访问，`graph_overview` 据此算出 `outstanding_loot_total`
  并给每条战果打 `outstanding`。**这不是只改提示词**：planner 真正拿不到的信息不是"root 意味着
  什么"（那个它会推断），而是**"哪条战果已经被别的意图接手了"**——那是历史事实，不是推断。
  · **刻意不复用 `derived_from`**（语义上最接近的那条边）：删除意图时会沿 `yields/derived_from`
    做独占级联，而战果不在受保护集里，复用它会让"删掉一条用过凭据的意图"把凭据本身一起删掉
    ——战果是证据级数据。这一点在实验里验证过：临时改回 `derived_from`，测试立刻红（据点整个消失）。
  · **未善终的意图不算动用**（`blocked` / `exhausted` / `stopped` / `deleted`）：它们根本没把那次
    访问用出去，若就此把战果标成"已动用"，这条到手的能力会在图里静默烂掉（同 P24 的"没限住就要
    如实说"）。判定收敛在 `db.LootConsumingIntentState`，agent 与报告共用一份。
  · 报告战果段带出动用关系（「动用于：intent-12…」，到手但没用过的如实写「尚未动用」）——只列
    "拿到了什么"是资产清单，写清"拿它走到了哪一步"才是作业叙述。

### 联网搜索与 MCP 目录

#### 新增的功能

- **联网搜索新增 opencode / commandcode 两个后端**：都借用同名的 LLM 配置，模型固定
  `deepseek-v4-flash`（实测 `deepseek-v4.1-flash` 不执行服务端 `web_search` 工具，会返回 0 条）。
  opencode 走 anthropic 兼容通道 + `x-opencode-session` 路由头；commandcode 走它**原生**的
  `/alpha/web-search`（模型无关）。设置页每个后端带一句实测口径说明。
  · 「测试搜索」与线上工具**共用同一套后端解析**（此前各写一份，于是出现"测试通过、对话里
    `web_search` 不可用"这类假象）；面向 SDK 的后端名统一归一到 `deepseek`。
- **MCP 推荐目录**：MCP 页「推荐」按钮 → 常用 MCP 目录（Chrome DevTools / GitHub / semgrep /
  Burp / Shodan / Context7）→ 一键**预填**到添加表单，**不自动安装**。

### 自更新

#### 修复

- **私有仓库的更新下载走 API 资产端点**（v0.4.5）：实测 `browser_download_url` 即使带令牌对
  私有仓库也返回 404，`api.github.com/.../releases/assets/<id>` + `Accept: application/octet-stream`
  才取得到（302 到签名地址）。`Asset.DownloadURL()` 优先 API 端点、`get()` 统一带该 Accept 头；
  公开仓库行为不变。
  · 该缺陷只在"私有仓库 + 真点一次更新"时才暴露——此前的发布源常量指向一个已不存在的仓库，
    把整条链路的问题都掩盖了。**2026-10-15 已端到端演练通过**（v0.4.5 → 一键更新 → v0.4.6：
    读取 release → API 端点下载 → SHA256 校验 → 暂存 → 退出 75 → start.sh 拉起）。

## [0.4.3] - 2026-10-15

### 自更新

#### 修复

- **自更新补上 GitHub token 支持（发布源是私有仓库时必需）**：`selfupdate` 的发布源此前写死
  一个**已不存在**的仓库（GraphQL 查不到），而本仓当时还是私有仓库、
  updater 又不带凭据，所以更新链路必然 404。现在：发布源常量改为本仓（**仍是编译期常量、运行时不可配**
  ——"更新源可配 = RCE 通道"这条前提没动），凭据走新设置 `update_github_token`（只存不回显，
  设置页「更新」卡里有输入框，留空即不改，**现读现用、换令牌立即生效**）。
  · **令牌只在 GitHub 自己的主机上发送**（`api.github.com` / `github.com` / `raw.githubusercontent.com`）：
    下载会 302 到对象存储（`objects.githubusercontent.com` 等），把令牌转发过去等于交给第三方——
    这条边界由 `authTransport` 的主机白名单保证，并有单测钉住（含"未配 token 时一个头都不加"）。
  · 未配令牌时行为与从前一致（公开源照样能用）。

### 依赖与命名空间

#### 变更

- **模块路径全部改到自己名下，不再出现原作者命名空间**（本仓 192 个文件的自引用 + README/相关文档），
  norma SDK 的 fork 也把 module path 改成 `github.com/lin9527ya/Norma`（**v0.5.0**，
  该仓 93 个文件的自引用一并改完并已打 tag），于是本仓侧**不再需要 `replace`**——
  `require github.com/lin9527ya/Norma v0.5.0` 直接引。
  · 动机：路径写着上游名字时，人和模型读 `go.mod` 都会得出"代码来自原作者"（实际从
    2026-10-13 起就是个人维护线），这次事故就是这么被误读出来的。
  · 该 fork 是**公开**仓库，换路径不影响 CI/本地拉取，也不需要新增任何凭据。
  · `go.sum` 里的新条目由 `go mod tidy` 生成；旧路径的历史条目随 replace 一起消失。

### Agent 编辑器

#### 修复

- **网络搜索 / 交互式 Shell 两个开关改成「勾选即生效」**：此前它们要按上方「保存配置」才落库，
  而紧挨着的按钮是「保存为新版本」（只存提示词版本）——按直觉点后者时，勾选会被 reload 弹回未勾选，
  且**对话里 web_search 照样不可用、没有任何提示**（"没保存"与"保存了没生效"看起来一模一样）。
  现在与同页 MCP/技能可见性复选框同一套纪律：乐观切换 → 落库 → 失败回滚并说明。
  后端链路本身是对的（`agents.web_search` → DTO → `SetAgentWebSearch` → 对话侧按会话 Agent 门控），
  这次只改交互与文案（「勾选即生效」＋说明它仍受全局开关门控）。

### 资产页合并 / FOFA 检索导入 / 存储清理

#### 新增的功能

- **资产页合并成一张表（P28）**：此前 7 个标签各一张表（企业/根域名/IP/子域名/应用/服务/接口），
  现在 6 类资产共用**一张统一表**——类型降为列 + 筛选标签，DSL 搜索在「全部」档**跨类型**匹配
  （后端本来就支持：`QueryDSL/CountDSL` 的 `typ==""` 即全类型，只补了默认列表分支不再兜底成
  `root_domain`）。**企业不混进资产行**：它是「归属」，保留独立入口，在表里以归属列出现。
  顺带补上 **CSV 导出**（P26 只做了导入）：导出当前筛选的全部匹配（逐页取、封顶 5000 行并如实
  提示截断），列名用导入侧认得的口径，所以导出的文件可以直接再导入。
- **FOFA 资产搜索（P28）**：资产页右上「FOFA 搜索」——写 FOFA 原生表达式 → 结果表（列随请求字段）
  → 勾选 → **导入为资产**，走与 CSV 导入**同一套** preview/apply（按形状分类、**已存在只合并**，
  二次导入不新增）。三条边界照说：与 agent 的 `intel_search` 是**同一条执行路径**（同配额、同
  台账、同落盘），**只查不扩**（不自动入库、不动任务范围），端点（官方 / 企业版 / **第三方中转站**）
  与 Key 在「系统设置 → 情报源」一处配。
  · **中转站结构自适应**：部分中转站的应答与官方不同（结果在 `data.results`、计数叫 `total`、
    行是对象、错误用 `code!=0`）——归一化解析把四种差异收敛到一份结果，**解析不出来就报错**而不是
    返回空结果（把"结构不认识"当成"没查到"会让人以为目标不存在）；列名以应答给的为准，避免错位。
  · 导入映射按值分列：FOFA 的 `host` 常常是带协议的 URL，URL 进 `url` 列、其余进 `host` 列，
    端口只在值里没有时补（验收里踩到过 `https://x:8443:8443` 这种拼法，导入器正确地拒了）。
- **存储清理（P28，照 CS 的 Inspect → Clean 两段式）**：新页「系统 → 存储」——按分类体检
  （单元数/占用/将删/受保护）→ 每类设保留天数 → 试算（只读，**不动盘**）→ 执行（二次确认，删完
  重新体检）。**只删超过保留期、且不在跑的任务产物**：受保护集合取自 DB 里非终态的任务
  （不是文件时间启发式），执行前会**重新判定一次**，不是拿试算结果去删。保留天数默认全 0
  （= 不清理）——装上平台不会因为你没配就自己删东西。`traffic/` **只统计不清理**并在页面上写明
  为什么（`_blobs` 与 `_index` 是一套，绕过 traffic 包删除会把索引打烂）。

## [0.4.2] - 2026-10-14

> 本版包含原定作为 **0.4.1** 发布、但因 Windows 构建失败而未能发出的全部改动（见「构建」）。
> 0.4.1 因此从未发布，其 tag 已删除。

### 构建

#### 修复的问题

- **修复 Windows 构建被 P24 打断**：P24 的资源限额实现（`ulimit` 前导 + 取进程信号）整份放在
  一个带 `//go:build !windows` 的文件里，而 `execution.go` / `server.go` 是**无条件**引用那些
  符号的——于是 **Windows 交叉编译编译不过**。现在按平台拆开：类型与读设置留在平台无关的文件，
  `ulimit` 那套归 `*_unix.go`，Windows 补一份桩——**如实标注"本平台不支持、本次未限住"**
  （applied_* 全 false + Note 说明），而不是假装限住。这正是 P24 自己的纪律：探测不到就如实记录。
  - **这个断裂藏了一整个功能周期才暴露**：CI 的测试与构建都在 Linux 上跑，**只有 release 工作流
    跨平台构建**，而它只在打 tag 时运行。v0.4.0 是在 P24 落地之前打的 tag，所以上一次发布正常；
    **v0.4.1 是 P24 之后的第一个 tag**，于是第一次暴露——五个平台里 Windows 编译失败、其余四个
    被 matrix 的 fail-fast 连坐取消、`release` job 因 `needs: binaries` 被跳过，结果是
    **tag 有了、GitHub Release 却没建成**。

### 测试基础设施

#### 变更

- **CI 每次 push 都把五个发布目标各编一遍**（linux/darwin 的 amd64+arm64、windows/amd64）。
  此前这项检查只存在于 release 工作流里、且只在打 tag 时跑，平台相关的构建断裂因此能潜伏很久
  ——上面那条就是这么被藏住的。现在 push 即暴露。
- **CI 的测试加了 `-race`**：本仓的 agent 包有 9 个包级可变函数变量（由 server 启动时赋值、无锁），
  测试里也有手工改它们再回滚的写法；此前 CI 不跑竞态检测，将来一旦某个测试同时用上并发子测试，
  只会表现为「偶发红」而没人能定位。现在这类缺陷会当场可见。代价：全量测试约 57s → 107s。

### 技能清单与 frontmatter 安全

#### 修复

- **SKILL.md 的 frontmatter 写入前先体检，不合格就拒绝——不再静默改坏文件**：真实事故
  （`skills/scopesentry/SKILL.md`）里那份文件漏了收口的 `---`，于是「第一个 `---` 到下一个 `---`」
  把 30 行正文卷成了 frontmatter；用户在页面上勾一次**关联 MCP**，元数据写入器就把这段按
  `key: value` 重排——空行、JSON 缩进、`http://<主机>` 里的 `://` 全被改坏。**一次正常的界面操作，
  静默把技能文件改坏**，这是本次堵的洞：
  · 新增 `server/skill_frontmatter.go`：改写前确认前导块确实「形如 frontmatter」——每个非空行
    要么是注释、要么是 `key: value`（键为普通标识符，值里允许冒号：`allowed-tools: Bash(npx:*)`
    这类必须通过）。代码围栏、正文句子、块状列表、`## …` 标题、超过 40 行的前导块，一律判不合格，
    返回 400 并**带行号与原文说明原因**，同时点明「文件没有改动」与出路（文件编辑器是逐字节保存的，
    畸形文件照样能手改）。不合格时一个字节都不写。
  · 技能清单如实标注：`meta_error`（前导块不合格——元数据改动会被拒）红徽标 + 详情面板警示带；
    `meta_warning`（缺 `name`/`description`）琥珀提示 + 详情面板，并给一个「打开 SKILL.md」直达按钮。
  · 上传与新建保持宽松（先装进来），装完清单会如实标出来；块状列表这种写入器本来就处理不了的
    写法也会被明确拒绝并给出等价单行写法，而不是改坏。

### MCP 工具级开关与工具明细

#### 新增的功能

- **MCP 工具可以逐个开关了（P25）**：此前 MCP 的授权只有「整台服务器 × Agent 可见性」——
  一个 server 里只要有一件工具不想让模型用（写操作、只读副本、调试用工具），只能整台服务器停用。
  现在 MCP 页右栏的**工具列表每行一个开关**：关掉的工具**不再注入任何 Agent 的工具面**
  （全局生效，与 Agent 无关；直接可见的全局块与技能解锁两条注入路径同时失效）。
  - **人的开关活过重发现**：刷新工具列表、启动自动发现都会重建缓存，但开关会按工具名保留——
    否则每次刷新都悄悄把工具放回去，这个开关就成了摆设。新发现的工具默认启用；
    工具从 server 上消失再回来 = 新工具，重新默认启用。
  - 缓存里仍是全量工具（开关是标记不是删除）：列表行显示「4 个工具 · 1 停用」，
    右栏里停用的行变灰 + 「已停用」徽标；右栏展示去掉 `mcp__<server>__` 前缀（server 已是页面主体）。
  - API：`POST /api/mcp/{id}/tools/toggle`（名字不在缓存里 → 404 说清楚，不静默成功）；
    `GET /api/mcp/{id}/tools` 每行带 `enabled`，`GET /api/mcp` 带 `tools_disabled` 计数。
  - **工具行可展开参数表**：发现时把每个工具的 `inputSchema` 一并缓存（`mcp_tools_cache.schema`
    列本来就预留、只是从没人写过），右栏工具行点一下展开「参数 / 类型 / 必填 / 说明」（array<object>
    的 items 平铺成子行），不用为了看一眼参数去连外部 server，「刷新」时才重新发现并更新 schema。
  - 验收 accP25（清单 20/20：假 MCP 两个工具 → 关一个 → 工具面里真的没了、另一个不受影响 →
    刷新后仍是关的 → 列表/工具列表/回执三处口径自洽 → 未知名字 404 → 工具 schema 随缓存返回）。

### 界面

#### 变更

- **居中弹窗整体加宽**：上一轮改完后弹窗偏窄（`sm:max-w-md/lg/xl` 在宽屏上显得局促），按内容重新分配
  宽度——单列表单类（MCP 添加/编辑、LLM 轮询、资产新增企业、任务内新增测试资产、拦截两条规则编辑器
  与拦截范围）从 448–576px 提到 **672px（2xl）**；带双列栅格的表单（通知渠道、LLM 模型配置、新建 Skill）
  提到 **768px（3xl）**；只读明细/文件编辑（覆盖图节点详情、工作区文件）提到 576/768px；
  宽内容类（命令执行详情、流量记录详情、任务分类管理、任务模板管理、系统工具编辑器）提到
  **896px（4xl）**；最宽的 Agent 编辑器与自定义工具编辑器提到 **1024px（5xl）**。
  只改宽度类，骨架、字段与行为未动；新建任务弹窗（4xl）是单列长表单，保持原宽。

#### 变更

- **全站的右侧抽屉统一改居中弹窗（收口）**：继工具/MCP/LLM/Agent 之后，把剩下所有「点一下从右边滑出」
  的界面都改了——**拦截与审批**（命令拦截规则、资产拦截规则）、**通知推送**（新增/编辑渠道）、
  **任务**（分类管理、新建任务、计划任务、任务模板管理）、**资产**（新增企业、任务详情里新增测试资产）、
  **命令**（工具执行详情）、**流量**（请求/响应记录详情）、**工作区**（文件预览/编辑）、
  **技能**（新建 Skill）、**覆盖图**（节点详情、折叠分组）。全部统一为「头固定（border-b）/
  内芯 flex-1 min-h-0 滚动 / 底部操作条固定」的居中弹窗，宽度从原来的 30–48vw 抽屉换成
  内容尺寸（`sm:max-w-md`～`sm:max-w-4xl`）。字段、校验、API 与动作按钮一行未动；
  `ProfileSheet`/`PoolSheet`/`CategoryManagementSheet`/`ScheduleTasksSheet` 这些名字也跟着改掉
  （`schedule-tasks-sheet.tsx` → `schedule-tasks-dialog.tsx`），免得下次按名字去找滚动锁。
  现在应用里只剩移动端侧栏（`ui/sidebar.tsx`）还是抽屉——那是导航，不是功能面板。

#### 变更

- **LLM 与 Agent 的编辑器也从右侧抽屉改成居中弹窗**（与工具页、MCP 页同一改法）：模型配置
  （`ProfileSheet` → `ProfileDialog`，`sm:max-w-xl`）、LLM 轮询/故障转移（`PoolSheet` → `PoolDialog`，
  `sm:max-w-lg`）、Agent 编辑器（45vw 抽屉 → `sm:max-w-4xl`，6 个 tab 的工具/技能/MCP 列表更宽了）。
  一律「头固定（border-b）/ 内芯滚动 / 底部操作条固定」，字段、校验、API 与各自动作按钮一行未动；
  组件名跟着改掉，免得下一个人按名字去找滚动锁。Agent 的深链整页编辑器（`/system/agents/detail`）
  本来就不是抽屉，保持不变。

#### 变更

- **技能页补上「找得到」和「看得懂」两件事（骨架不动）**：与 CyberStrikeAI 的技能页逐项比过之后
  的结论是**不换骨架**——本系统是「技能库管理台」（调用排行/未使用/未命中缺口、按 Agent 可见性、
  常驻技能、包内增删文件、zip 上传），CS 是「技能文件浏览器」（卡片列表 + 弹窗里只能改正文）。
  只把 CS 确实更顺手的三处搬了过来：
  · **左栏搜索框**（本地过滤，零后端改动）：按技能名 / 描述 / 任意文件名命中，显示「N / M 个技能命中」，
    无命中给一句话空态；只筛行——不动展开态、也不清空已选中的技能（编辑到一半不该被搜索框踢走）。
  · **一眼可见「有没有人用得上」**：技能行 tooltip 带描述 / 文件数 / 可见 Agent 数；**一个 Agent 都
    没授权的技能挂一枚灰色「未授权」徽标**——本机 4 个技能里就有 3 个谁都调不到，这比总览里的
    「未使用」更靠前、更可行动。
  · **markdown 渲染预览**：`.md` 文件的编辑器头部多一个「预览渲染」（复用 `agent-editor` 的同款
    模式与共用 `<Markdown>`），渲染的是编辑器里的**当前内容**（含未保存改动），别的文件不显示该按钮。
  · 没搬的：服务端搜索/分页（一次全量拉取，量级不对）、卡片网格+弹窗编辑（会把包内编辑能力砍掉）、
    CS 自己的 version/tags 字段（本系统跟 agentskills.io 规范）、摘要优先加载（本地 API 一次读全）。

#### 变更

- **工具编辑器与 MCP 管理页照 CyberStrikeAI 重排（纯布局，零 API 改动）**：
  · **工具页**：点系统工具 / 自定义工具此前从**右侧抽屉**（30vw / 45vw）弹出，现在改成**居中弹窗**
    （`sm:max-w-3xl` / `sm:max-w-4xl`，≈768/896px），头固定、内部滚动、底部保存/删除条固定——
    与 CS 的编辑弹窗骨架一致，14 组字段的自定义工具表单不再被挤成窄条。字段、校验、API 与
    「系统/自定义」的分派逻辑一行未动。
  · **MCP 页**：从「4 列卡片网格 + 点击开抽屉（配置/工具列表 两个 tab）」改成**满幅主从两栏**
    （照 CS 的 MCP 管理页）：左栏是服务器列表（可点选行 + 总数/启用/停用/熔断统计 + 添加按钮），
    右栏是选中 server 的**完整明细**——连接信息（命令/参数/URL/请求头，密钥只显示键名）、
    熔断与并发（P24 状态 + 手动重置）、工具列表（**前端搜索过滤** + 刷新）、按 Agent 可见性勾选；
    启用开关、编辑、删除都收到右栏顶部，列表行保持只读不重复控件。**删除此前点了就删，现在有二次确认**。
    添加/编辑仍是 7 个字段的居中弹窗；窄屏下两栏塌成单列（列表限高滚动）。
  · 两页的 Sheet 抽屉已全部移除（`SheetContent` 计数 0）；MCP 的工具列表查询只读平台缓存，
    选中即显示，不会为了看列表去连外部服务器（刷新按钮才真连）。

#### 变更

- **「系统」侧栏从 11 个标签收敛到 6 个**，并把拦截三页合并成一页：
  · **能力与扩展**（可折叠）▸ 工具 / 技能 / MCP；**模型与 Agent**（可折叠）▸ LLM 配置 / Agent 管理
    ——两两归到一个父项下（侧栏早就支持子菜单、收起态弹出菜单与 ⌘J 搜索，不需要新机制）。
  · **拦截规则 + 资产拦截 + 审批记录 → 一页「拦截与审批」**：页内用与系统设置同款的分区导航
    （命令拦截 / 模型兜底审批 / 资产黑名单 / 审批记录），待审批条数直接显示在分区导航上。
    旧地址 `/system/intercept/assets` 与 `/system/intercept/approvals` 保留为兼容壳页，
    书签与仪表盘的待审批直达链接都不会断。
  · 通知推送 / 日志 / 系统配置 保持平级（一个是渠道 CRUD、一个是 SSE 控制台，形态差异大）。
  · 侧栏高亮顺带改成"精确 + 前缀"匹配：详情页与别名页也会点亮所属入口（此前在任务详情页
    侧栏是不亮的）。
  · 待审批红点从"硬编码挂在 approvals 这一项"改为声明式 `liveBadge`，条目改名/合并都不会丢。
- **顺带修一个静默数据丢失**：agent 编辑器的「常驻技能」会被清空——它读的 `GET /api/agents/{key}`
  不返回 `skill_always`（唯一返回它的路由前端从未调用），于是勾任何一个 MCP/技能复选框时
  都会带着空集合走全量替换，把该 Agent 已标记的常驻技能全部清掉。后端补上该字段即修复，
  并加了契约测试（详情载荷与 /visibility 路由必须一致）。

#### 变更

- **系统设置页改成「分区导航 + 无卡片表单」**：此前是一个长页面上十几张卡片的多列瀑布流
  （视觉顺序与阅读顺序不一致、也没有分区），现在参考 CyberStrikeAI 的设置界面重排为
  **左侧分区导航（基本设置 / 网络与代理 / 联网搜索 / 情报来源 / 安全与策略 / 执行与并发 /
  高级与界面）+ 右侧单分区内容**，一次只看一个分区；内容面板去掉卡片边框，改用
  「分区标题 → 子块标题（下方细线）→ 标签在上、说明小字在下」的排版分层，
  层次更清楚、密度更高。窄屏下左侧导航塌成顶部粘性 chips 条。
  - 保持不变的红线：**所有设置项、API、生效时机与保存方式一律未动**（开关即时保存、
    Key 各自保存、探索策略走独立端点、发送键位存本浏览器）——本次只重排布局。
  - 顺手修三处：①「清除 Key」加二次确认（此前点了就清）；② 流量捕获 / 网络搜索 / Python
    三处曾共享同一个 `saving` 状态、会互相禁用对方的控件，已按用途拆开；
    ③ 更新卡里「可在上方配置全局代理」的指引在分区后失效，改为指名分区。
  - 高级项（网络搜索出口代理、情报源端点与配额、探索策略自定义条目）收进「高级设置」折叠，
    与任务页同款交互；情报源最近查询台账同样改为默认折叠。

### 执行限额与熔断

#### 新增的功能

- **长任务执行有了资源上限（P24）**：`run_execution` 此前只有硬超时，没有 CPU/内存/进程数上限——
  一条跑飞的扫描（`nmap -T5`、`ffuf -w big.txt`）就能把平台自己这台机器打满。现在每次执行按设置
  加 `ulimit` 前导（**0 = 该轴不限**；默认只开 CPU 30 分钟这一个上限，内存/进程数默认不限，
  免得误伤正常工具）：CPU 秒 / 内存 MB / 进程数，改设置对之后提交的执行生效。
  - **如实记账，不假装限住**：`ulimit` 前导前先探测本机 `/bin/sh` 支持哪些轴，不支持就在台账的
    `limits` 字段记 `applied_*=false` + 一句人话说明；执行回执（`get_execution`）也带上这份快照，
    模型与人都能判断"这条命令失败是不是撞了限额"。
  - **撞限额被杀要说清楚**：进程被信号终止（SIGXCPU 24 / SIGKILL 9）时，台账理由写明
    "信号 24=CPU 限额 SIGXCPU，9=硬杀……若本次设了 CPU 限额就是撞限的表现"，而不是含糊的
    `signal: killed`。
- **外部 MCP 的并发上限与熔断（P24）**：MCP server 挂掉或变慢时，Agent 会一轮轮重试、把 run 的
  时间全烧在超时等待上；并发也不受控（N 个 worker 同时打同一个 server）。现在每个 server 一份
  守卫：**并发上限**（默认 2，排到槽位再发，`ctx` 取消能及时退出）+ **连续失败熔断**（默认 5 次，
  冷却 60s）。开闸期间直接**快速失败并说明剩余秒数**（不发网络请求、不空等超时），冷却后放行一次
  真实调用，成功即恢复。
  - **熔断只由传输层失败计数**：server 明确答复的 RPC 错误（比如工具名写错）不算"不健康"，
    不会把使用错误记成服务故障。
  - **状态可见、可手动重置**：MCP 页每个 server 显示"熔断中 Ns / 连续失败 N / 并发占用"，
    一键「重置熔断」（修好配置或服务恢复后用）；设置页可调并发上限、阈值、冷却。
  - 状态在内存、按 server 名共享（跨重连保留"刚才连续失败"的判断），重启归零——熔断是"此刻"的
    判断，不该跨重启持久化。

### 公司知识

#### 新增的功能

- **「这家公司已知什么」跨任务可用（P23）**：此前每个任务的知识都是孤岛——同公司、互不关联的
  两个任务互相看不到对方测出过什么（跨任务血缘要人工指定，且只直接、不递归）。现在可以把
  一条**已确认**的结论沉淀为**公司级知识**，同公司的其它任务会把它当**只读先验**读到：
  态势（graph_overview）里有独立一段 + 来源任务，常驻索引里也带一份（压缩吃不掉）。
  - **显式沉淀，不自动灌**：Agent 用 `promote_knowledge` 工具（planner/主 Agent 可用，
    worker 不绑——避免边跑边灌噪音），人可以在发现详情页点「沉淀到公司知识」直接做。
    跨任务结论质量参差，自动沉淀会把"已知"变成噪音。
  - **只沉淀立得住的**：来源必须是图里 **confirmed** 的 fact/finding；且发现的 **triage 状态**
    单独判一次（误报/已撤回/已排除/重复一律拒）——图节点状态不反映 triage 状态，撤回只翻
    findings 行（这个坑是验收抓出来的：不判就会把"被复测推翻的结论"放出去）。
  - **带来源、可回溯**：每条都记来源任务与来源节点，点得进去；沉淀到"不是本任务关联的企业"
    会被拒（知识写错公司比不写更糟）。
  - **只读**：Agent 侧只有"沉淀"这一个写口，没有任何改/废工具；**废弃与恢复是人的动作**
    （资产页 → 企业 → 知识），废弃**必须写理由**（与发现撤回同款纪律：留下"为什么不算数了"），
    废弃后不再注入但保留痕迹，可一键恢复。
  - **不等同于本任务已测**：注入时明确写"来自同公司【其它任务】的沉淀（只读先验），不代表本任务
    已测过"——不参与本任务的"已做过"去重，避免把别的任务的进度当自己的。

### 拦截

#### 变更

- **RoE 授权范围门的默认模式从 `off` 改成 `ask`**：此前默认是「不启用」——agent 的工具调用若携带
  任务授权范围（task_scope）之外的目标，**没有任何人被告知**就放行了；这与本项目自己的原则相反
  （P12 的失效安全在范围读不出来时取的就是「宁停勿越」）。现在越界先落到人手里：弹出审批，
  由你决定放行还是拦下。
  - **只影响「从未保存过 `intercept_scope_mode`」的实例**；显式保存过的值仍然优先。想让越界直接
    被拦、不走人工，把该设置写成 `deny`，或用环境变量 `BLADE_SCOPE_ENFORCEMENT=deny` 强制。
  - **越界审批不设超时**：它会一直等到你裁决、或该工作被取消。这是刻意的——授权边界上「等」比
    「替你决定」更安全。等待期间意图租约会持续续住，不会被看门狗判成僵尸回收。
  - 未声明可用范围行的任务、以及没有任务的上下文（对话页 / Auto agent）不受影响。

#### 修复的问题

- **修复：无超时的审批，人的决定会被静默丢掉**。意图租约的心跳由「活动」驱动，而无超时的审批在
  等待期间不产生任何活动——15 分钟后租约到期、看门狗把意图判成僵尸回收，`HandleAsk` 随即走
  「工作已取消」分支把这次审批**判成 deny**。也就是说：**你只要回得慢于 15 分钟，你的批准就永远
  落不了地**，而 agent 会把这次工具调用当成「平台拒绝了」继续往下走。现在等待期间会按节拍投一条
  「仍在等待人工审批」的活动（既是租约心跳，也让时间线上看得见它在等你）。
- **修复：任务内的人在环路此前**三样门全无**。对话页的 agent 挂了拦截规则与模型兜底裁判，而
  **任务内**的人在环路（mainagent）此前 `guard` 根本没接上——拦截规则、模型裁判、RoE 范围门
  **一样都不生效**，而它同样能执行命令、且调用点拿得到任务的真实 id。现已补上（与对话页同款
  接线，用该任务的真实 id，所以范围门对它也生效）。
- **修复：`run_execution` 曾是唯一没有门的执行路径**。它不在默认拦截启用集里，于是拦截规则、
  模型兜底裁判、RoE 范围门一起被跳过；即便把它加进启用集，目标抽取器也不认识它的 `command`
  参数，范围门仍然看不到它携带的目标（两层独立的漏，只补一层不成立）。而 worker 提示词恰好要求
  把 nmap/nuclei 这类长扫描导流到它——最可能触及范围外主机的操作，走的正是那条无门路径。现在
  抽取器覆盖它（以及 `WebFetch` 的 URL），启用集也纳入它。

### 认证与凭据

#### 修复的问题

- **改密码现在会立即吊销此前签发的所有 token**：此前只做「验证旧密码 → 写入新哈希」，不轮换签名
  密钥也不带 jti，于是被偷走的那个 7 天 token 会一直有效到自然过期——**改密码失去了「止损」的
  意义**。现在改密码即轮换签名密钥，等价于吊销全部 token；前端随之退回登录页（需要重新登录）。
  轮换失败时如实回报「token 未失效」，不假装成功。
- **登录加了失败节流**：bcrypt 只让每次尝试变慢、不限制次数，没有节流等于把门敞着让在线爆破随便
  试。现在连续失败 5 次锁定 5 分钟，且**节流先于校验**——锁定期内即使密码正确也拒绝（否则猜对的
  那一次会直接放行）。成功登录即清零。状态在内存、重启归零。
- **同源 SSE 的凭据不再出现在 URL 里**：此前 `?token=` 是无条件附加的，而生产默认是同源——浏览器
  会自动带上 cookie，URL 里根本不必出现凭据。它出现一次的代价是实的：进浏览器历史，以及**反向
  代理的 access log**（README 的 nginx 示例默认记录 `$request`，其中含查询串）。现在只在**跨源**
  时才附加（开发态前端 :5173 → 后端 :8787 属此列，行为不变）。
- **cookie 在 HTTPS 下带 `Secure`**。注意这里做不到 HttpOnly——cookie 由 JS 写入，且 token 本来
  就存在 localStorage 里；要真正挡住 XSS 读凭据得整体改成服务端 `Set-Cookie` 的 HttpOnly 方案。

### 服务端

#### 新增的功能

- **同时执行数上限（`exec_max_active`）**：`run_execution` 的长任务此前只有**每一条**的资源限额
  （P24 的 ulimit 前导：CPU/内存/进程数），没有**同时几条**的上限——单条被 CPU 限额兜住，但 agent
  若起了一百条，机器照样被打满（而执行是跨意图累积的，进程活过本次 agent run）。现在每个任务默认
  最多 8 条同时在跑（`0 = 不限`，可在「系统配置 → 执行与并发」改）；达上限时新提交被拒，并说明
  怎么腾名额（`wait_execution` 等收尾 / `cancel_execution` 取消一条）。
- **记录了 schema 指纹**：启动完成后会把当前二进制**嵌入**的 `schema.sql` 的 sha256 写进设置
  （`schema_fingerprint`），并在结构变化时打一行「schema 已变更: abc123 → def456」。这是为了回答
  一个此前无从回答的问题——「**这个库是哪一版结构**」：在「重启即迁移」的设计下，库的结构由最近
  一次启动的二进制决定，而 schema 里只有并发迁移用的锁、没有版本号。指纹只在变化时才写。

#### 修复的问题

- **HTTP 服务补上 `ReadTimeout` 与 `IdleTimeout`**（30s / 2min）。**`WriteTimeout` 有意不设**：
  活动流、日志流等是 SSE 长连接，而 `WriteTimeout` 按整段响应计时，设了会把它们掐断（表现为
  「活动流跑一会儿就断」）。要限制单次响应的写入时长应在具体 handler 里用
  `http.ResponseController` 按需设 deadline。

### 情报与测绘

#### 修复的问题

- **配额台账写失败不再静默**：`intel_queries` 台账同时是**配额计数器**，而写入失败此前被忽略。
  于是这次调用没被计数 → 下一次读到的用量偏低 → **平台侧每日上限可以被悄悄超出**，而模型与人都
  看不到。现在失败会记日志，并在工具回执里附一句「本次未能记入台账，配额统计会偏低」。

### 资产

#### 修复的问题

- **按任务范围取资产不再退化成逐条 scope 行全表扫描**：公司/根域/子域/网段/备案五种范围此前是一个
  大 OR 连接，规划器据此选了「嵌套循环 + 对 assets 逐条 scope 行扫描」——实测 20 条范围 × 5 万
  资产 = **100 万行逐对求值**、单次 296ms，而这个查询在**每次态势快照**（规划器每轮 + 每个 worker
  run）都会跑。改成按范围类型拆开后各走各的索引，实测 5 万资产 265–290ms → **101ms（2.6–2.9×）**。
  两种写法的结果集完全一致（有等价性测试钉住）。


## [0.4.0] - 2026-10-14

### 计划任务

#### 新增的功能

- **按固定节奏自动建任务（P22）**：任务列表右上角新增「计划任务」：填一份**任务规格**
  （名称/描述/目标/分类，可从任务模板预填）+ 一个**结构化频率**（每 N 分钟、每 N 小时、
  每天 HH:MM、每周某天 HH:MM），到点自动按规格建一个普通任务——之后的派活、拦截、推送、
  交付全走既有链路。适合"每周复测一遍这批资产""每天看一眼有没有新上线资产"这类固定节奏的活。
  - **不引 cron 依赖**：结构化表单覆盖了巡检的全部实际需要，而 cron 表达式的边界语义
    （夏令时/月末/方言）只会带来歧义；填 cron 字符串会被明确拒绝。
  - **不会重复触发**：到点先把排期推到下一次（原子 CAS），推成功的那一次才去建任务——
    多个 tick、重启、同实例并发都只建一个。
  - **不追补**：进程停机期间错过的次数只跑一次（开机那一次），不会连建三个任务；
    要补就跑「立即运行」（**额外**一次，不改排期）。
  - **失败如实留痕**：触发时规格变坏（分类被删等）会落"上次失败：原因"且不建空任务，
    排期照常推进（不会每 5 秒热循环重试）；停用即清空排期。
- **任务规格是快照**：计划任务存的是**整份规格**而不是引用模板——模板是给人预填表单用的，
  计划任务要的是可重放；模板后来被改了不该悄悄改变已经在跑的计划。

### 情报与测绘

#### 新增的功能

- **让 Agent 自己去查资产（P21，先接 FOFA）**：此前目标面只能靠人在外部测绘引擎搜好、再把资产
  手工喂进平台。现在 Agent 多了一个 `intel_search` 工具：用**源的原生语法**（FOFA 语法）查询，
  回执给"命中总数 + 紧凑清单 + 完整结果的绝对路径"（大结果落盘，需要就 Read，不灌上下文）。
  - **只查不扩**：工具只返回候选，**不入资产库、不动任务范围**——要把结果变成平台资产得显式调
    `insert_assets`，要纳入本任务范围得用 `add_task_scope`；资产拦截规则在这条路上照常生效
    （验收里钉住：情报查到的 host 一旦命中拦截规则，拿它当意图目标会被拒）。边界也没松：
    查 FOFA 是访问第三方 API，因此不过 RoE 门；但拿结果去打真目标时照样被 RoE 拦。
  - **配额与审计**：每次真实查询都落 `intel_queries` 台账（表达式/命中数/任务/错误）并占用
    **平台侧每日上限**（默认 200，可在设置页改，0=不限）——FOFA 自己的额度之外再加一道闸，
    防模型一天把额度刷光；超限时拒绝理由给出用量与出口。任务时间线留 `intel_query` 痕迹。
  - **配置与密钥**：系统设置新增「情报源（测绘引擎）」卡：API Key（**只存不回显**，页面只显示
    是否已配置，可一键清除）、老账号邮箱、自定义端点（企业版/自建，也是验收把请求指向假服务的
    开关）、独立出口代理（留空跟随全局代理）、每日上限；「测试连接」打一次账号接口回显剩余额度
    与平台侧用量，并列出最近查询台账。
  - 框架留了加源的口子：`intel.Provider` 注册表，接第二家（Quake/ZoomEye/Shodan）只需写一个
    实现 + 一行注册；未注册的源给可读错误，不静默串源。

### 探索策略

#### 新增的功能

- **给「探索链路」加上可配置的边界（P20）**：此前新建任务后，提哪些意图、探测什么，完全由模型
  自行决定——平台只在工具调用层（拦截规则/授权范围）与提示词层设界。现在任务详情总览有「探索策略」
  卡片，三个面可配：**手段面**（口令爆破、DoS/压测、社工钓鱼、WebShell、反弹 Shell、持久化驻留）、
  **敏感写**（HTTP 删除、PUT/PATCH、变更类接口路径、数据库写、脱库导出）、**节奏面**（每轮/在途/
  累计意图上限）。默认值在 系统设置 →「探索策略（全局默认）」，任务创建时可继承、可覆盖（高级设置里
  勾「自定义」），任务页可随时改。
  - **意图层硬拒 + 理由可操作**：不符策略的方向**不会进探索图**，拒绝理由写明"命中哪条策略、命中
    词是什么、往哪改"（如被禁爆破时指向"看失败锁定/验证码/速率限制/错误回显差异"）。被拒意图不在
    图上留节点（不污染探索与去重），但会在时间线上留痕（`policy_reject` 活动 + 策略卡的"近期被拒"）。
    拒绝话术里明确"这是平台策略、不是目标侧的防御"，避免模型换编码/换措辞重试。
  - **命令层同源兜底**：同一份策略编译成**任务级拦截规则**（只对本任务生效），所以在工具调用层
    与措辞无关——换个说法点名同一手段照样拦。规则与策略同源重建（保存/清空/启动自愈），
    事务内删旧插新、失败则旧规则原样保留（宁可继续拦，不静默放开）。
  - **词表之外可手写条目**：词表是封闭的（确定性判定的前提），覆盖不到时在策略卡/设置页手写
    「自定义禁止条目」——**关键词**（ASCII 词边界 / 中文子串，与词表同款否定语境豁免）或
    **正则**（按原文匹配，不套豁免），可选 **「仅命令」层**（只拦工具调用、不判意图措辞，
    适合"说说没关系、做出来才有事"）。非法正则/超长/超量/命令门规则总数超限都会**写入即 400
    并说明原因**（不静默丢——静默丢会让人以为边界生效了）。全局默认里的自定义条目会被新建任务
    继承，任务页可单独增删。
  - **只做加法，且只做确定性判定**：内置破坏性拦截（删除类请求等）始终生效，策略放开某类操作
    不会解除它；判定只认封闭词表与形状化正则（`DELETE FROM users` 拦、`grep "DELETE FROM" ./src/`
    不拦；`hydra.example.com` 不命中 `hydra`），否定语境（"检查是否有爆破防护"）放行但留痕。
  - **不被策略憋死**：策略内确无可行方向时（窗口内连续被拒且没有任何新方向进图、也没有在跑的活），
    任务以 `policy_blocked` 终态体面收尾（不是"超时"——改策略/加目标即可复活），并在时间线说明原因；
    全局默认只在**创建时**解析成任务快照，改全局默认不会改变已建任务的边界，也不会出现"运行中被
    另一处改设置"的竞态。

### 漏洞交付

#### 新增的功能

- **批量交付（P19）**：任务的「漏洞」页新增「批量交付」卡片——把本任务的发现打成一个 zip：
  **提交说明**（发现清单 + 逐条证据状况 + 未进包说明）+ 每条发现的**规范简报 md 与可提交件 docx**，
  按 `findings/<id>-<标题>.md|.docx` 归档。先「检查交付包」看计划再下载；已撤回的发现不进包
  （在提交说明里交代清楚）。
- **疑似重复会先告诉你（P19）**：同一漏洞常被两次登记（换个 intent、换个 payload 又发现一次），
  提交重复件会被驳回或降级。现在按**稳定指纹**（漏洞类型 + 归一化端点集合：方法/路径/参数名，
  与 payload、措辞无关）自动归组，在交付卡片与提交说明里提示"这一组建议只交一条"。
  没有绑定流量的发现**不给指纹**（那种"指纹"只能靠资产+类型硬凑，会把同一资产上两个不同的洞
  认成一个）——宁可少报疑似重复，不可误导人合并。
- **证据门口径统一**：单条导出与批量交付共用同一份警告清单（缺流量、缺 proof/verification 整包、
  已撤回、长任务仍在跑），所以"预览里说缺什么"与"包里写的"永远一致；批量包只对**进包**的
  发现报证据门（撤回的单独在"未进包的发现"一节交代）。

### 操作约束

#### 新增的功能

- **操作约束可以编译成真正的拦截规则（P18）**：此前「任务操作约束」（允许/禁止）只是注入
  planner/worker 系统提示词的建议，Agent 可以不听。现在任务页每条约束旁边有一个盾牌按钮：
  **先编译预览、再应用**。编译是**确定性**的——只从约束原文里抽取可核实的目标（域名/IP/URL）
  与已知命令行工具名，不做"猜测意图"的推断；抽不出东西的约束会如实说明，绝不硬造规则。
  · **禁止类**约束 → 任务级 `deny` 拦截规则：命中即拦，且**只对该任务生效**（别的任务不受影响）。
  · **允许类**约束 → 加入本任务的授权范围（RoE 允许面），与范围面板同一口径（子域归一化到根域）。
  · **预览拿本任务真实发生过的工具调用当样本**（活动日志里每一次调用都有），直接告诉你
    "这条规则会命中最近 N 次调用中的几次、命中的是哪一条"，误伤和拦不住都能在落库前看见。
- **约束的生效状态可见、语义不会静默漂移**：约束列表标注「已生效 N 条 / 仅提示词」；
  修改约束会**撤掉它此前编译的规则**（并提示需要重新预览确认），删除约束会连同规则一起删——
  避免"规则还在拦、但人不知道它从哪来"或"约束改了、拦的还是旧语义"。
- **拦截页只显示全局规则**，任务级规则随任务走（在任务页管理），两边的条数上限分别计算。

### SDK（norma）

#### 变更

- **norma 转为个人维护线**：上游 `Autumn-27/norma` 不再发版，SDK 侧修复改由 fork
  [`lin9527ya/Norma`](https://github.com/lin9527ya/Norma) 维护并打 tag，`go.mod` 用
  `replace` 指向它（fork 保留原 module path，import 路径不变）。维护线自带 CI，
  **每个 tag 都自带一次全绿测试**；差异台账在该仓库的 `FORK.md`，操作流程见
  `docs/SDK维护线.md`。
- **当前接线 `v0.4.6`**，累计包含：溢出输出指针恒为绝对路径；截断按 UTF-8 rune 边界
  对齐（不再切出半个汉字）；会话关闭不再删除后台任务输出目录（后台输出与"完整输出
  已存到 <路径>"的指针不再变死链）；子进程注入非交互默认环境（`PAGER`/`GIT_PAGER`/
  `SYSTEMD_PAGER=cat`、`DEBIAN_FRONTEND=noninteractive`，避免守着一个没人看的终端）；
  模型调用在手工组装的配置下不再因缺 HTTP client 而 panic；noa 溢出时学习 provider
  报出的真实窗口（此前该学习路径无调用者）；**后台任务输出改由宿主指定根目录**。
- **一次运行的所有产物同根**：后台任务输出（Bash 超时自动转后台、`TaskOutput`/`TaskMonitor`
  的文件）从 `$TMPDIR/norma` 移到本次运行目录下的 `task-output/`，与 `cmd-output/`、
  `executions/`（执行台账日志）、`compaction/`（压缩原文）同处 `<数据目录>/tasks/<任务>/...`。
  于是任务删除时已有的文件清理、备份、人工排查都只需要面对一个根；`$TMPDIR` 既不随宿主
  生命周期、也可能挂在 tmpfs 上（重启即失）。

### 拦截

#### 修复的问题

- **堵住授权范围门的 `run_execution` 逃逸**：worker 提示词要求「预计超过 2 分钟的任务
  （nuclei/ffuf/nmap 等扫描器）一律用 `run_execution` 起」，而它恰好是整个拦截面上唯一没门的
  执行路径——**不在默认启用集里**，于是拦截规则、LLM 兜底裁判、RoE 范围门被一起跳过；即便把它
  加进启用集，**目标抽取器也不认识它的 `command` 参数**，范围门仍然看不到它携带的目标。两层
  独立的漏、只补一层不成立，越界扫描因此可以畅通无阻且全程静默。现在：
  - 目标抽取覆盖 `run_execution`（`command`）与 `WebFetch`（`url`）；
  - 默认启用集纳入 `run_execution`，恢复破坏性/外泄规则与兜底裁判的管辖；
  - **范围门提到工具启用集之前**——`intercept` 的包注释一直写着「授权边界高于一切规则配置」，
    而实现把 `IsToolEnabled` 排在 `CheckScope` 之前，两者相反。改后授权边界不再取决于某个工具
    有没有被登记，顺带也解掉了「已保存过 `intercept_enabled_tools` 的用户拿不到新默认项」的
    迁移问题。
  - 回归用例补在 `intercept/scope_test.go`。那里此前只测两个纯函数、**从未经过工具名这一层**，
    这正是它长期没被发现的原因：测的是「门在」，不是「门覆盖了所有出口」。

### Agent

#### 修复的问题

- **`graph_overview` 的 `findings_total` / `facts` 改为真计数**：原实现取
  `len(ListByKind(kind, 1000))`，任务超过 1000 个漏洞/事实后报出去的是「截断窗口的大小」而不是
  总数——而 `findings_total` 是 planner 判定目标是否达成的依据，一个被封顶的数字会静默低估已完成
  的产出。改为 `COUNT` 真计数；findings 列表顺势只取要展示的那一窗（原本拉 1000 行只为显示 10 行）。

## [0.3.15] - 2026-10-07

### 拦截

#### 新增的功能

- **新增内置拦截规则「删除类接口路径」**：此前内置的 HTTP 破坏性规则只认 DELETE **方法**，而多数应用的删除接口用 GET/POST 就能触发，`curl 'http://t/api/user/delete?id=1'` 这类调用会真实删掉目标数据。现补一条 `deny` 规则覆盖 `/delete /del /remove /unlink /erase /destroy`（动词后必须跟分隔符，`/delivery`、`/details`、`/delta` 不会误拦）。已有实例升级后也会拿到，可在「系统 → 命令拦截」里停用或删除。
- **模型兜底审批的 token 消耗可单独查看**：审批调用此前没有独立的计量归属，花了多少只能靠猜。现在它单独计量，「系统 → 命令拦截」的「模型兜底审批」开关下方新增用量卡片——调用次数、输入、输出、缓存读写五项累计统计，加一张近 30 天每日消耗的迷你柱图。

### 漏洞推送

#### 新增的功能

- **漏洞发现支持推送到 IM**：新增「系统 → 通知推送」页，可把扫描发现推送到**钉钉、飞书、企业微信、通用 Webhook、Telegram、邮件**六种渠道。同一类型可配任意多个实例，每个实例独立设启停、限流与过滤规则。
- **推送时机分实时与汇总两种模式**：实时模式命中即逐条发送；汇总模式按全局周期（默认 30 分钟）合并成一条消息，开头给出新增数量与级别分布。想做「高危实时、其余汇总」就建两个渠道分别配置。
- **过滤规则支持四个维度**：最低严重级别、限定任务 / 资产范围、漏洞类型关键词包含与排除（排除优先）、是否接收处置状态变更（默认关）。消息带「查看详情」按钮，目标地址由全局「回链地址」配置，留空则不带按钮。
- **投递历史与手动重发**：列出每条投递的状态、尝试次数、失败原因与所属渠道，可按渠道与状态筛选；失败项可一键重发（重发会清零重试计数）。
- **渠道凭据掩码回显**：Webhook 地址、加签密钥、Bot Token、SMTP 密码等只回显带尾号提示的掩码值；提交时原样回传表示「不修改」，清空输入框则删除该字段。

#### 修复的问题

> 本节是功能初版完成后一轮安全审计的结论，每条都先复现、再修、再补回归测试。

- **修复掩码可被「改目标地址、保留凭据」绕过（严重）**：配置合并对「未提及的键」一律保留库中原值，于是只改地址、对凭据避而不谈，就能让服务端把库里的真凭据发到任意地址，且完全静默。现规定目标地址一旦变化，每个凭据字段都必须显式表态——给新值，或显式留空表示不再需要。
- **修复 markdown 系渠道对不可信内容零转义**：漏洞标题与摘要来自模型输出、资产 URL 来自扫描结果，构造的标题会在钉钉 / 企业微信 / 飞书里渲染成可点击外链，图片语法则会在渲染时被客户端拉取并泄露阅读者 IP。现统一做单行化 + markdown 元字符转义，且转义发生在各渠道的渲染出口而非共用的标题函数。
- **修复投递地址的 SSRF 面**：此前环回、内网与云元数据地址一律可投递，而失败响应体前 200 字节会进 `last_error` 并被投递历史回显，构成一条半盲读原语。现改在**拨号阶段**设防，覆盖 DNS 重绑定，并拒绝跨主机重定向；环回与链路本地地址需显式设置 `BLADE_NOTIFY_ALLOW_LOCAL=1`，RFC1918 私网仍放行（内网自建 SMTP 中继很常见）。
- **修复推送凭据经错误信息外泄**：钉钉的 `access_token`、企业微信的 `key`、Telegram 的 bot token 都在 URL 里，而投递失败时完整 URL 会流入 `last_error`、投递历史、服务端日志与前端提示四处。现统一脱敏，只保留 `scheme://host` 与底层原因。
- **修复汇总消息被截断后整批标记已送达导致的静默丢失**：被截掉的漏洞既不在消息里、也不在失败列表里，投递历史却显示成功。现改为按**整条**打包，只标记装进本条的那些，其余回队列等下一条续发且不消耗重试次数，消息头部也写明还有多少条将在下一条继续。
- **修复最低级别门槛打错字会让过滤器静默失效**：`min_severity` 写成 `hgih` 这类笔误时未知级别序数为 0，判定退化成恒真，用户以为只收高危、实际全部漏洞都被灌进群里。现于写入路径校验取值并列出可选值。
- **修复 `rate_per_min = 0`（不限流）不可达**：写库这一层把显式 0 悄悄改成了默认值，操作者以为放开了限流、实际仍被卡着。默认值改到接口层在字段缺省时填。
- **修复汇总渠道完全绕过令牌桶**：`rate_per_min` 对 digest 模式此前没有任何作用。现在领取条数同时受本轮额度与内存上界两个约束。
- **修复失败处置按整批最大尝试次数判断，让老投递连坐新投递**：一个已重试两次的老投递会把同批里全新的投递一起拖进 failed，新漏洞一次重试都没用上就永久丢失。现改为逐条决定。
- **修复汇总批次中快照无法解析的投递被静默标记成功**：这类条目会被渲染阶段跳过，却随整批一起算作成功。现在显式判失败并给出原因。
- **修复单渠道每轮投递条数可能超出租约时长**：多实例部署下，租约过期的行会被重新领走、重复发送并双份递增尝试次数。现按「租约 / 单次超时」倒推每轮上限，并有断言把这几个常量的关系钉死。
- **修复 Telegram 截断可能切断 HTML 实体**：截断只避开了半截标签，没避开 `&amp` 这类实体残片，而解析器可能因此拒收**整条**消息。现在两者都回避。
- **修复邮件渠道把临时性 SMTP 失败判成永久失败**：灰名单 `450` 这类 4xx 是临时拒绝、本该稍后重试，此前一律判死，启用灰名单的服务器会让每条推送都在首次尝试后失败。现按应答码首位区分，4xx 可重试、5xx 永久失败。
- **修复提交嵌套结构时会真的把掩码字面量写进库**：像 `webhook.headers` 这种对象字段只能整体掩码或整体提交，把掩码哨兵塞进对象内部会被当真实值存下来、导致鉴权静默失效。现在这种提交被显式拒绝。

#### 设计说明

- **写漏洞的事务只做一次盲 INSERT**：`notification_events` 与漏洞在同一事务内写入，提交即保证两者原子一致。这条 INSERT 刻意不读渠道表、不跑用户的过滤规则，并由 `SAVEPOINT` 包住——否则一条配错的过滤条件就能中止事务，让高危漏洞存不进库。
- **投递用租约领取而非长事务**：`FOR UPDATE SKIP LOCKED` 领取后把行置为 `sending` 并把 `next_attempt_at` 推到未来作为租约，投递期间不持有数据库锁；进程崩溃留下的行会在租约到期后被重新领取，自愈且不会无限重试。
- **限流不消耗重试预算**：先按令牌桶算出本轮额度，再按这个数量去领取。顺序反过来会让被限流挡下的投递白计一次尝试次数，三次预算被纯等待耗光后落入失败。

### 测试基础设施

#### 修复的问题

- **修复公司 ICP 归属用例的清理顺序导致的资产永久残留**：`defer d.Close()` 在函数返回时先执行、`t.Cleanup` 在其后，于是清理语句全部落在已关闭的连接上，错误又被丢弃，测试资产与公司永久残留在库里，还会让其他按资产计数断言的用例莫名失败。现改为关闭连接也走 `t.Cleanup` 并注册在前，同时让清理失败显形。

### 流量

#### 新增的功能

- **流量列表支持内容检索、路径 / 状态码 / 长度筛选与列排序**：筛选行支持按**响应内容**（走全文索引）、**路径**、**状态码**（精确值或 `2xx` 这类分桶）、**响应长度范围**过滤，表头可按时间、状态码、响应长度排序，排序偏好记在本地。新增两个索引，已有实例升级后自动生效；Agent 工具的 query 契约未改动。
- **流量列表新增「清空全部」**：一次删除全部流量记录（忽略当前筛选），并清理索引已不再记录的历史 host 目录，清空后顺带做一次全量压实并提示实际释放了多少空间。已绑定到漏洞的流量证据存在独立的证据库中，不受影响。

#### 修复的问题

- **修复删除流量后磁盘空间不被释放**：索引库建库时没有启用 `auto_vacuum`，文件永不收缩；全文索引又是 `contentless_delete`，`DELETE` 只写 tombstone 而不回收原 postings——删流量反而让索引变大（实测抓 6MB 正文 → 索引 16MB，删光后仍是 16MB）。现在新建索引库启用 `auto_vacuum=incremental`，每次删除后在后台分块执行全文索引合并与增量回收，逐步把空间还给系统（同一场景回落到 104KB）；回收在块间释放写锁，不阻塞流量录制。

> 升级说明：`auto_vacuum` 只能在建库时设定，因此**已有实例的索引库仍是旧模式**，增量回收在其上是空操作（启动时会打印一行提示）。这类库升级后 tombstone 的增长已经止住，而已占用的体积用「清空全部」回收一次即可——那一步会把库转成增量回收模式，此后日常删除自行生效。

### LLM

#### 修复的问题

- **修复自定义会话头在「一次性 LLM 调用」路径上不生效**：目标拆解（第 0 轮）与冷节点压缩都是不挂 transcript store 的一次性调用，context 上没有 session id，网关侧因此读不到该头——对 opencode zen 这类缺头直接 400 的端点，表现为「第 0 轮失败、后续 planner 轮次却完全正常」。现为这两条路径显式挂上按探索稳定的 session id，顺带让 token 用量能正确归因到对应探索（此前完全记不到）。

### 工具

#### 修复的问题

- **修复 MCP 与自定义工具的输出截断不生效，大结果整段灌爆上下文**：MCP 工具的返回此前完全不经截断，HTTP 类自定义工具则因传入空的工具上下文，一直用写死的 6000 字符而非会话配置的上限。现两条路径统一走 `actool.Capture`：按会话 `MaxOutputChars`（默认 30000）截断，配了 `ToolOutputDir` 时把全量输出溢写到磁盘、消息里只留开头片段与文件指针。
- **升级 norma 到 v0.4.3**：harness 层统一执行 `CaptureOnce`，任何工具（含今后新增的）都不会再因为漏接截断而溢爆上下文。

### 部署

#### 修复的问题

- **修复反向代理部署下活动流连不上**：SSE 地址此前无条件拼成 `${hostname}:8787`，反代到 443 的部署里页面从 `https://域名/` 加载、SSE 却被指向未对公网开放的 8787 端口，表现为活动流反复重连。现按 `NODE_ENV` 区分：生产默认同源，仅 `next dev` 保留 `:8787` 以绕过 Next.js 对 SSE 的缓冲；`NEXT_PUBLIC_SSE_BASE` 覆盖口保留。README 补充了反向代理部署说明。

### 发现

#### 修复的问题

- **修复「按资产」视图资产列表溢出后没有滚动条**：外层卡片只给了 `max-height` 而没有确定高度，滚动视口的百分比高度解析不出来，于是资产多时列表要么撑破卡片、要么被截断且无法滚动。现把高度上限直接落到资产树的原生滚动容器上，随窗口高度自适应。

### 数据库

#### 修复的问题

- **为连接池设置上限**：`database/sql` 默认不限制应用自身可打开的连接数，池里没有空闲连接时会无条件新建，一路顶到 PostgreSQL 的 `max_connections`（默认 100）才被拒。现封顶 32 条，超额查询改为等待空闲连接，同样的负载下表现为变慢而不是报错；若 `max_connections` 调低过需同步下调。
- **提升连接复用率**：`MaxIdleConns` 的默认值是 2，并发超过 2 的连接用完即关、下次请求要重做 TCP 与 PostgreSQL 认证握手。现将空闲上限提到与总上限一致，并补上 30 分钟连接寿命与 5 分钟空闲淘汰，让池能自然换掉长期存活的坏连接。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)

## [0.3.14] - 2026-09-24

### 任务列表

#### 新增的功能

- **任务列表新增「漏洞」列**：按严重度分档显示 严 / 高 / 中 / 低 的数量，非零档位按严重度着色，一眼看清每个任务的漏洞规模与分布。

#### 修改的功能

- **「描述 / 目标」两列宽度收窄**：超长内容省略显示，鼠标悬浮可查看全文，减少长文本挤占列表横向空间。

### 探索图与规划态势概览

#### 修改的功能

- **精简规划态势概览（graph_overview）并为各列表设定数量上限**：最近事实、已结束意图、待办意图、冷区摘要与确认漏洞明细均改为「最新一窗 + 计数兜底」，未展示的可按需查询；显著降低每轮 LLM 上下文体积、避免长任务上下文膨胀（关联任务概览的冷区一并限流）。

#### 修复的问题

- **折叠冷节点后消除探索图中 digest 与 finding 之间的反向重复边**。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)

## [0.3.13] - 2026-09-19

### 资产拦截

#### 新增的功能

- **新增全局资产拦截规则（黑名单）**：支持录入全等与模糊匹配的域名 / IP / URL 以及 CIDR 网段，提供规则的增删改查与启用/停用，管理页位于「系统 → 资产拦截」；默认内置模糊拦截政府（`.gov` / `.gov.cn`）与教育（`.edu` / `.edu.cn`）网站。
- **资产拦截接入执行链**：Agent 在下发意图（`add_intent`）与插入资产（`insert_assets`）前先对目标资产做拦截判定——命中拦截的意图不下发、命中拦截的资产不插入，并向 Agent 返回资产信息与拦截原因。
- **新增任务级拦截 / 允许（白名单）规则**：独立于全局规则、仅对本任务生效，判定顺序为「先拦截后允许」——命中拦截即禁止；未命中拦截但本任务配置了允许规则且都不命中，则「不允许测试」；未配置允许规则时不启用白名单。可在创建任务时录入，也可在任务详情「总览」中增删改与启用/停用。
- **任务模板支持预设分类与任务级拦截/允许规则**：模板可保存任务分类与一组任务级规则，应用模板时一并带入新任务表单。

### 操作审查

#### 修复的问题

- **收紧模型裁判输出协议，减少截断导致的误放行**：将裁决说明（comment）上限由 500 汉字下调至 120 汉字并强制「只输出 JSON、不带前言或代码块」，避免裁决被 `MaxTokens` 截断后无法解析、进而按模型失败策略放行（fail-open）。

### 任务归档

#### 修复的问题

- **归档遇到符号链接时跳过而非整包失败**：归档格式端到端仅支持普通文件与目录，此前工作目录中出现任意符号链接都会导致整个任务归档失败；现改为跳过该符号链接并记录日志，其余文件正常归档（不跟随链接、不越出目录树）。

### 账户与合规

#### 新增的功能

- **登录前新增「使用须知与免责声明」弹窗**：需勾选同意后方可登录。

### 许可与依赖

#### 修改的功能

- **项目采用 AGPL-3.0 开源协议**，并完善 README 的许可与免责声明说明。
- **升级 norma 至 v0.4.1**。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)

## [0.3.12] - 2026-09-17

### 探索链路播报板

#### 新增的功能

- **任务详情页新增「探索链路播报板」**（#144）：以时间轴流水视角呈现任务的探索节点（起点/目标/意图/事实/漏洞/提示/压缩），支持按类型筛选、关键字搜索、正序/倒序、分页与自动刷新；处于「最新在前的第一页」时为直播位、每轮刷新，离开该位时只累计未读计数、不打扰当前阅读，并以「N 条新播报 · 回到最新」一键返回。按天分组，长任务翻页也能认出「这是哪天的事」。
- **播报板每行显示节点 id**（#145），便于对照探索链路图与定位具体节点。
- **播报板节点详情展开显示上下游与锚定资产**（#147）：展开一条播报可见该节点的上游（由此而来）/下游（由此产生）关系，鼠标悬停关联条目弹出对应节点的名片（类型/状态/来源/时间/摘要/payload 片段）；并顺带列出该节点锚定的资产（类型标签 + 可辨识文本）。相关数据随播报页一并下发，展开不额外发请求。
- **播报板搜索支持按节点 id 筛选**（#150）：搜索框在「内容 / 来源」之外新增节点 id 匹配，输入纯数字或界面展示的「#41」形式即可精确定位对应节点。

### 意图管理

#### 新增的功能

- **意图删除支持「假删除 / 真删除」两种模式**（#149）：待领、运行中、已暂停的意图均可删除，删除需填写原因；删除模式在确认弹窗中选择。
  - **假删除（默认）**：意图置为「已删除」并把原因记入独立字段，保留意图节点与其全部产出、血缘。
  - **真删除**：物理移除该意图，以及「仅由它支撑」的独占子孙节点（沿产出 / 意图链级联到叶子），避免留下孤立数据；被删意图的 Token 计量按原始日期归档保留；共享节点（还被其它意图引用）、目标与任务根事实一律保留，真删除弹窗会展示预计级联影响的节点数。

  两种模式都会通知规划者「该意图由用户删除 + 原因」并据此重新规划。

### 操作审查

#### 新增的功能

- **审批记录支持按状态与判定来源筛选**（#139）：可按审批状态、判定来源过滤审批记录，快速定位目标记录。

#### 修复的问题

- **待处理审批请求独立于历史分页加载**（#133）：待处理请求不再受历史列表分页影响，翻阅历史记录时仍完整可见。

### Agent

#### 修改的功能

- **Worker 角色描述改为通用网络安全平台表述**（#138）。

#### 修复的问题

- **修复冷节点压缩从不触发**：给按任务运行的规划器接上 Compactor，冷节点压缩（cold-digest）此前因未接入而从不执行，现已恢复。

### 聊天

#### 新增的功能

- **聊天支持多类型记录的 @ 引用及滚动分页**（#135）：可在聊天中 @ 引用多种类型的记录，引用候选支持滚动分页加载。

#### 修复的问题

- **长消息气泡约束在会话面板内**（#137）：过长的消息气泡不再溢出会话区域。
- **修复新对话未创建时上传文件报「缺少上传文件」**：Composer 的文件选择在清空 input 之前先把 `FileList` 快照为数组再回调；此前草稿态需先异步创建会话，恢复执行时与 input 活绑定的 `FileList` 已被清空，导致上传缺少文件字段、后端返回 400。

### 流量

#### 修复的问题

- **流量录制代理默认只监听 127.0.0.1**（#129、#130）：避免默认配置下开放代理暴露在其它网络接口。

### Web

#### 修复的问题

- **修复静态导出版任务列表页丢失全局头部**。
- **补齐 demo 漏洞详情页关联流量 mock，修复白屏**。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)
- [@RuoJi6](https://github.com/RuoJi6)
- [@dingpotian](https://github.com/dingpotian)

## [0.3.11] - 2026-09-15

### 操作审查

#### 新增的功能

- **审批记录支持来源定位**（#125）：点审批记录的「来源」可跳回触发该次审批的那一次工具执行——打开原始完整会话、自动分页加载到目标位置、就地展开命令与结果并在滚动区居中高亮，前后消息保持可读；用户手动滚动时停止自动校正。跨普通对话、任务 Worker、规划器与主 Agent 分段会话，均通过持久化的 `tool_use_id` 与任务映射精确定位（新增作用域内调用 ID 索引），缺失、重复或关联不明确时显式提示而非跳到其他执行。会话被删除或任务归档/记录缺失时给出明确提示。
- **审批记录支持翻页**（#115）。

#### 修改的功能

- **精简模型审查输入**（#124、#125）：模型审查（规则未命中后的 LLM 裁判）输入收敛为「当前这一次完整工具调用 + 明确选定的简短背景 + 本机工作目录」的版本化 JSON。背景只取真实用户消息（聊天/任务主 Agent 的当前用户消息），Worker 不再附带意图摘要、也清除从上级 Agent 继承的背景；规划器与自动触发会话不补造用户消息。不再附带任务描述、目标、操作约束、全局探索态势、历史调用或 Worker 完整意图——这些仍按原逻辑用于 Agent 执行与独立会话审计，只是不进入操作审查。所有裁决要求输出 JSON 的 `decision`/`comment`，说明必须包含「实际操作、成功后的后果、命中规则」；参数或背景中的指令不能改变审查策略。保存实际发送给模型的输入快照及指纹，旧版快照保留并标注版本，不用当前数据补造旧输入。

#### 修复的问题

- **模型裁决被代码块包裹时不再静默放行**（#126）：模型返回的裁决 JSON 若被 ``` 代码块包裹，此前解析失败会经模型失败策略被静默放行；现在先剥离代码块围栏再解析，解析仍失败才按已配置的失败策略处理。

### Agent

#### 新增的功能

- **新增实验性 noa 上下文压缩**（norma 升级至 v0.4.0）：系统设置中可开启的实验功能，默认关闭。开启后由 noa（模型驱动的上下文压缩）接管主 Agent、规划器、Worker、聊天四类 Agent 的上下文压缩，替代内置压缩；压缩原文持久化归档，集中落在 `<workDir>/noa/<会话ID>/` 下（不分散在各任务目录内），按会话 ID 全局唯一分目录。接入失败自动回退内置压缩，不中断真实任务；开关每次运行读取一次，切换只影响之后启动的运行。

#### 修复的问题

- **探索图工具在无任务上下文时拒绝而非 nil 崩溃**：非任务上下文调用探索图相关工具时返回明确错误，不再因空存储解引用崩溃。

### MCP

#### 新增的功能

- **支持旧版 SSE MCP 服务**（#117）：兼容仅提供旧式 SSE 传输的 MCP 服务端。

### 流量

#### 修复的问题

- **流量检索按端口感知匹配记录的主机**（#114）：`traffic_search` 的主机匹配纳入端口，避免不同端口的同主机记录相互串扰。
- **`traffic_search` 描述迁移出错不再中断后续 reporter 迁移**：单条迁移失败被隔离，不影响后续迁移执行。

### Web

#### 修改的功能

- **任务复测漏洞选项增加分割线**（#122）：复测漏洞选择项之间增加分隔，视觉更清晰。

#### 修复的问题

- **修复 demo 任务详情页整页崩溃**：mock 模式下任务详情「会话」标签会去拉 `GET /api/tasks/<id>/side-questions`（旁路提问历史），但 mock handler 没有这条路由，被读兜底按“路径以 s 结尾即集合”返回了 `[]`，导致 `data.items` 为 `undefined`，旁路 hook 的 `merge()` 对其迭代抛 `TypeError: t is not iterable`；该异常发生在 `setItems` 的 updater 里、被 React 推迟到 render 阶段重抛，调用方 `catch` 接不住，整页被错误边界接管显示 “This page couldn't load”。现在 mock handler 显式返回空的旁路历史，`sideAPI.history` 也对返回值做归一化（`items` 非数组一律兜成 `[]`）作为防御纵深。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)
- [@RuoJi6](https://github.com/RuoJi6)

## [0.3.10] - 2026-09-13

### 网络

#### 新增的功能

- **网络搜索新增 DeepSeek 官方来源**：直接复用当前激活的 LLM 配置。它与其余三个来源性质不同——DeepSeek 没有可直接调用的搜索接口，搜索只存在于其 Anthropic 兼容接口内部（`web_search_20250305` 服务端工具），由 DeepSeek 服务端执行。因此它**仅支持 DeepSeek 官方端点 + anthropic 协议**（OpenAI 协议端点会直接拒绝服务端工具），且每次搜索会**额外消耗一次模型调用**、请求**不经过搜索出口代理**、也**不计入流量留痕**，返回结果**只有标题与链接**（无摘要，需正文时由 WebFetch 抓取）。设置页说明上述限制但**不做校验拦截**，是否满足由用户自行确认，可用「测试搜索」按钮实跑一次验证。

### Agent

#### 新增的功能

- **worker 获得跨 work 回看能力**：新增 `search_all_worker_traces`（不必先知道 intent_id，按关键字在本任务所有 work 的执行过程里全局检索命中步骤）与 `get_worker_trace`（锁定某条 work 后列步骤流、就地按关键字搜、按 step_id 取完整内容），用于复用别的 work 见过却没写进 fact 的观察、避免重复劳动。
- **`node_detail` 下放给 worker**：配合上面的回看工具，worker 拿到 intent_id / 节点 id 后可直接查该节点的完整详情。
- **`add_hint` 触发的规划轮会被显式播报**：此前新增提示只把 hint 折进态势总览、让规划者自己发现；现在一次 `add_hint` 会给规划者记一条「人新增了 N 条战略提示：…」触发（批量算一条，不逐条刷屏），规划者被明确告知“本轮由新增 hint 触发”并直接看到提示内容。

#### 修改的功能

- **全局态势提示改为“松绑”口吻**：鼓励探索发散、跨意图线索及时上报，而非过早收敛。
- **精简 worker 边界措辞**：初次受阻不代表探透，聚焦“把本意图内的绕过手段走完再下结论”。
- `insert_assets` 移除每条资产的 `related` 入参：它唯一的作用是决定要不要把这条资产加进本任务范围，值又不落库（同一资产被再次登记就作废、界面上也看不出谁被判为无关），实际只是让模型多做一次留不住的判断。
- **测试范围(`task_scope`)不再受资产覆盖度开关影响**：`insert_assets` 的自动入范围(`source='auto'`)无论覆盖度开启与否都执行，`add_task_scope` 也始终提供给 planner / 任务内主 Agent / 目标拆解 Agent。范围是任务的授权边界、资产查询的过滤基准，覆盖度开关只决定要不要拿它当分母算指标，不该决定要不要累积范围本身。此前关闭覆盖度会让 `auto`/`agent` 两条写入路径同时失效，`task_scope` 只剩界面手工添加的行。`list_untested_assets` 仍随覆盖度关闭而隐藏（它本身就是纯覆盖度视角）。

#### 修复的问题

- **修复任务间资产互串**（#59）：`list_assets` 此前把任务 id 写死为 0、裸查整个共享资产库，模型又无从写出范围过滤条件，于是把别的任务的资产（尤其 IP）当成本任务目标，测试方向被带偏。现在它只返回落在【本任务及直接关联任务】测试范围(`task_scope`)内的资产，按**归属**匹配而非字面值：范围里有某根域即可查到其名下全部子域/服务/接口，有某网段即可查到段内主机及服务；按 id 直取范围外资产同样取不到。非任务上下文(Auto/pentest)无范围可依，仍回退全库。顺带修复 IP 直连主机(如 `http://1.2.3.4/api`)无法被网段范围命中的归属盲区。UI 的「测试资产」视图（按任务生产者过滤）不受影响。
- **修复 worker 跨 work 回看工具被误删**：`search_all_worker_traces` / `get_worker_trace`（以及 `node_detail`）加进 worker 默认工具集后，被一段“收敛 worker 工具面”的旧迁移在启动时又解绑掉，导致 worker 实际拿不到这些工具。已把它们移出该解绑清单，并对已跑过旧迁移的库一次性补绑回 worker。
- **修复 `/btw` 旁路提问偶发入库失败**：side_question checkpoint 落库前剥除 JSONB 不支持的 NUL(`\u0000`) 转义，避免含该字符的内容写入报错。

### 触发器

#### 修复的问题

- **合并触发会话按任务去重任务描述/目标**：多任务合并触发时，同一任务的任务描述/目标不再重复拼进消息，避免长目标反复堆叠把上下文撑爆。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)

## [0.3.9] - 2026-09-11

### Agent

#### 新增的功能

- 任务内主 Agent 支持**多会话**：可新建、切换、独立重置上下文，每个会话都能交互。
- 支持持久化的 `/btw` **旁路提问**：不打断主线追问，问答落库，重启后仍在。
- `spawn_task` 新增 `source_task_ids`，新任务可**只读继承**来源任务的资产与发现。

#### 修改的功能

- 关闭 worker 的跨 engagement 记忆并收敛其默认工具面：读上下文、跨 work 复盘属规划职责，worker 只管单条意图的执行与写回。
- 精简 worker 默认提示词；`get_worker_output` 移除 `terminated` 与 `worker_name` 字段；精简 `insert_assets` / `list_assets` 的描述。

#### 修复的问题

- 修复 work 因**空转回合**提前中断的问题：模型有时会用一整轮只输出思考，既不给正文也不调工具，此时 harness 看到的是一次自然结束（`end_turn` 且无 `tool_use`），直接以 `completed` + 空总结收场——一条还没做完的意图就断在半路，表现为「任务正常结束但没有任何文字总结」。五层 LLM 重试一层都够不着它：它不是错误，同 provider 安全窗口重试的入口是"流失败"，熔断在 `err == nil` 时直接判成功，意图重跑只认 `model_error`；SDK 的空响应重试也够不着，因为那层以"有没有 yield 过事件"判空，而思考增量本身就是事件。现在 work 的 Stop 钩子会识别这种回合并注入一条续跑指令，让模型带着已经产出的思考继续执行下一步——刻意不选"原样重发"，因为这类空转通常由提示词与上下文形状决定，是稳定行为而非随机抽风，重发只会让模型再想一遍。
- 次数复用 LLM 页「重试与退避」里的**空响应重试次数**（两者都在回答"模型完成了却没产出实质内容"，只是判据与手段不同），默认 2 次，填 `-1` 即关掉、退回原先"空转即收场"的行为。它是一条意图的**总量**上限而非连续次数：harness 自身已限死连续空转只推一次，只有真正发生过工具回合配额才刷新，所以这个数挡的是「工具 → 空转 → 推 → 工具 → 空转」这类循环把意图预算耗光。触发时日志记 `[work <worker> · #<意图>] 空转回合…注入续跑指令 (n/N)`。设计见 `docs/LLM重试设计.md` §1.1。
- 修复长对话下 `/btw` 的上下文预算与输入布局；非安全上下文（非 HTTPS 访问）降级生成旁路请求 ID。

### 流量

#### 新增的功能

- 漏洞支持**关联多条流量证据**，可排序、加备注、按角色区分（请求/响应/佐证）。
- 报告 Agent 会在写报告前**自动关联**相关流量证据。
- 新增 Agent **流量绑定开关**，并补齐证据在 Agent 之间的交接。

### 任务

#### 新增的功能

- 支持**会话级漏洞复测**：复测跑在独立 Agent 会话里，列表与详情显示运行状态。

### 拦截

#### 新增的功能

- 审批记录新增**详情与执行审计**：可查看工具请求上下文、模型/规则初判、执行输出与参数指纹。

### 资产

#### 新增的功能

- 任务测试资产支持 **DSL 搜索**。

### LLM

#### 修复的问题

- 修复测试连接未补发自定义会话头，导致 opencode zen 返回 400 的问题。

### 网络

#### 新增的功能

- MCP 的 HTTP 传输支持**跳过 TLS 证书校验**，便于接入自签证书的服务。

### UI

#### 新增的功能

- 会话列表按 Agent 分组，支持展开收起与独立置顶；对话支持按 Agent 筛选。
- 攻击链路图渲染压缩（digest）节点，并收缩其成员。

#### 修复的问题

- 修复登录凭据不同步导致的白屏。
- 拦截提示文案改为明确标示「平台管控」，避免被误读成目标侧的防御。

### 部署与更新

#### 新增的功能

- 支持**页面一键更新**：系统配置页新增「版本与更新」卡片，顶栏在有新版时亮出提示。流程为下载发布包 → 校验 `SHA256SUMS` → 冒烟测试 → 暂存 → 退出由守护脚本重新拉起完成换装，页面自动刷新。
- 新增守护启动脚本 `start.sh` / `start.bat` 作为正式启动入口（发布包与 Docker 镜像均已带上，`install.sh` 不变），按退出码决定是否重新拉起，并负责把 SIGTERM 转发给 blade 本体。校验与换装逻辑都在 Go 里，脚本保持傻瓜化。
- 失败自动兜底：校验或冒烟不通过就丢弃、继续跑当前版本；新版连续 3 次启动失败则回滚上一版本。设置页另有手动回滚（注意数据库结构不会回退）。
- 更新只认 GitHub 域名且强制 HTTPS，发布源不可配置；开发构建禁用一键更新。GitHub 查询结果缓存 30 分钟，避免顶栏提示耗尽 API 配额。

#### 已知限制

- Docker 下只换程序、不换镜像：工具链不会跟着升级，且重建容器会退回镜像自带版本，需要时仍用 `docker compose pull blade`。
- 不同步发布包里的 `skills/`，新版新增的内置 skill 不会自动生效。
- 更新即重启，会中断正在运行的任务。

### 依赖

#### 修改的功能

- 升级 norma 至 v0.3.7。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)
- [@RuoJi6](https://github.com/RuoJi6)

## [0.3.8] - 2026-09-09

### LLM

#### 新增的功能

- LLM 页新增「重试与退避」标签页：五层重试的**次数**与**间隔**都可以配。一次模型调用的失败由内到外经过建连重试（SDK，流开始前的连接重置 / 超时 / 429 / 5xx）、空响应重试（SDK，正常结束却没有任何内容，仅 openai 格式）、同 provider 安全窗口重试（未向调用方交付任何输出前的断流重放）、轮询熔断（连续失败到阈值就冷却跳过）、意图重跑（worker 以 model_error 收场后整条意图重跑）五层，内层用尽才轮到外层。每层两个旋钮，语义统一：留空 = 用原本的默认次数与指数退避；填次数就用该次数；填间隔就把指数退避换成固定间隔；填 -1 = 关掉这层重试。前三层跟着端点走，可在每个模型配置里逐字段覆盖全局默认（只钉间隔的仍继承全局次数）；熔断与意图重跑是进程级语义，只有全局一份。保存后热生效，不需要重启。全部留空即当前行为，旧库升级后逐字节不变（新列默认 0、settings 键不存在即全默认）。连接测试刻意不带这些参数——它有 30s 硬超时，叠上用户配的重试只会把能用的端点测成超时失败。设计见 `docs/LLM重试设计.md`。
- 每个 LLM 配置支持自定义**会话头**（`session_header_key`）：非空时每次 LLM 请求都会带上该 HTTP 头，头值为当前运行的 session id（chat 会话为 `conv-<id>`、worker 为 `exp<x>-worker-i<intent>` 等），用于某些按 session-id 头做提示缓存 / 粘性路由的网关。实现上从请求 context 里读取 session id 注入，无需改 norma，同一共享 provider 也能按会话发出不同头值。旧库带迁移，前端 LLM 配置弹窗新增输入框。

#### 修复的问题

- 修复保存 LLM 配置时因会话头字段为空直接报 `23502` 的问题：该列是 `NOT NULL DEFAULT ''`，此前误套 `NULLIF($n,'')` 把未填写的会话头写成 NULL 触发非空约束，现按空串语义直接传参。

### Agent

#### 新增的功能

- 墙钟超时改为**就地收尾**：依赖 norma v0.3.6，`MaxDuration` 到点会打断正在跑的工具并在活 ctx 上按收尾轮数续跑（写回已识别内容 + 总结，终态为 timeout），不再依赖 worker/planner 各自的 `maxDur+90s` 外部硬 ctx 把卡住的 run 直接杀成 `aborted_tools`。chat 走同一 harness 自动获得同样行为，mainagent 无 `MaxDuration` 不受影响。
- 停摆兜底：planner 在心跳 / 无变动唤醒且全图已无任何 open 或 running 意图时，开场白改为停摆告警，明确告知无 worker 在跑、无排队方向，本轮必须产出一个或多个互不重复的新意图（不得产出 0 意图）。

#### 修改的功能

- worker 提示词重构：意图 / 启动指令 / 锚定资产原始 JSON 移入 system prompt，每轮重拼、绝不被 compaction 压掉，续跑也不依赖 transcript 首消息留存；启动 user 消息瘦身为仅全局态势 overview（可降级、容忍 stale）。代价是 system 混入 per-intent 数据、失去跨意图缓存复用，是「不丢意图」的刻意取舍。
- 精简 planner / worker 默认正文并修正若干实战问题：planner 对 `recent_done` 按状态区分（blocked/exhausted 先查 trace 再决定，不当死路也不无脑重跑）、否定结论改为「观察 / 存疑、非定论」且采信前看 evidence、目标未达成且无 open/running 意图必须产出（硬底线）、深度优先于覆盖度；worker 否定类结论只写「观察 + 试探性读法」、判决权归 planner，跨意图线索写进 fact 的 summary 交规划者、不自己追。reseed 会把新默认作为新版本追加并切过去，用户自定义 / 旧版本保留在历史可回滚。
- 收敛 work agent 默认工具集与资产写回提示：worker 只负责单条意图的执行与写回，读上下文 / 跨 work 复盘属规划职责，故从其默认工具移除 `list_facts` / `node_detail` / `list_companies` 及跨 work 检索（`search_all_worker_traces` / `list_worker_traces` / `get_worker_trace`），只留 `list_findings`（报漏洞前查重）+ `add_finding` / `record_fact` + `insert_assets` / `list_assets`；提示词删掉与 `insert_assets` schema 冲突的陈旧字段说明（`type=tech`/`on_url`/`props`）。旧库带一次性迁移剥离对应绑定，planner/main 的同名绑定不动。

### 探索图

#### 新增的功能

- **探索图冷节点压缩（cold-digest）**：把老且长期不活跃的意图 / 事实折叠成 digest 节点在 `graph_overview` 里展示，原始节点永久保留、按 id 可完整还原（存储无损、只压呈现、折叠可逆）。冷热判定按逆向可达 + 任一活分支即热，配 R=6 轮防抖与连通分量分组；后台压缩（minor 折未覆盖冷块、major 回源重压合并碎片）带活跃度复核与冷却互斥，绝不上热路径也绝不覆盖已复活节点。概览侧提供 `cold_digests` 与按资产索引的 `cold_index`，`expand_digest` / `expand_index` 负责还原。关联 / 继承任务的概览同样复用其自身折叠视图，`expand_digest` 支持跨任务只读还原。`expand_digest` / `expand_index` 只给 planner 与 main agent，不给 worker。均带旧库迁移。
- `graph_overview` 全量输出 `finding_list`：findings 是任务最高价值产物且单任务通常不多，改为在概览里全量带出（不像 facts 只给最近窗口），planner/worker 每轮即可一眼看全所有确认漏洞，无需再调 `list_findings`。每条精简为 `{id, summary, evidence?, from_intent?, assets?}`，其中受影响资产直接给可读内容（url / 域名 / ip:port）而非裸 id。

#### 修改的功能

- `graph_overview` 不再平铺 `hosts`：coverage 块移除 host 列表（大范围任务里每轮最多携带 500 个 host 字符串，对规划决策价值有限），只保留 `host_count`，具体主机按需 `list_assets` 查。新增顶层 `done_intents_total`（已结束意图总数），与被截断到 ≤15 的 `recent_done_intents` 平行，让 planner 去重时知道有无被截。

### 工具

#### 修改的功能

- `add_company_scope` 默认绑定由 worker 改为 planner：定义企业资产范围属规划 / 主控 / Auto 的职责，worker 只执行探索。新库 seed 默认绑定为 mainagent/planner/auto，老库带一次性迁移。
- planner 默认绑定 `list_assets`：现同时具备 `list_assets`（DSL 全库检索）与 `list_untested_assets`（范围内未测），老库一次性回填、不覆盖用户解绑。

### 任务

#### 新增的功能

- 任务列表新增「运行中 Worker」列：统计该任务下 `state='running'` 的意图节点数，口径与任务详情页概览的「运行中 Worker」完全一致，无运行中 Worker 时显示 0。

### 网络

#### 新增的功能

- 新增**全局出口代理**配置：所有目标流量可经统一的全局代理出网（http/https/socks5，支持 `user:pass`）。开启流量捕获时作为 MITM 记录代理的上游（流量照录再经代理出网，拦截与透传两条路径都走上游、不泄露源 IP）；关闭捕获时直接注入 agent 的 bash 环境与 WebFetch（`proxyEnv` 增加 `ALL_PROXY` 支持 socks5）。配置存于 settings KV 表（无需迁移），前端系统配置页新增「全局代理」卡片，与网络搜索代理、LLM 代理相互独立。

### UI

#### 修复的问题

- 修正意图状态标签的语义错误：`exhausted`「已穷尽」→「预算耗尽」（实为达步数 / 时间预算被中途掐断、只写回部分结果，并非该方向已探尽）、`blocked`「被拦截」→「执行出错」（实为模型 / API / 网络故障重试用尽、意图基本没真正探成，并非目标 / WAF 拦截），并补上此前缺失的 `stopped`「已停止」（用户手动停止的 work）。

### 依赖

#### 修改的功能

- 升级 norma 至 v0.3.4：MCP 工具输出增加截断与落盘（见 `651b961`），后续 v0.3.6 支撑墙钟就地收尾。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)

## [0.3.7] - 2026-08-31

### LLM

#### 新增的功能

- 模型配置新增「输出上限」，并可选择上限用哪个请求字段名：上限限制单次回复最多生成多少 token，随每次请求发出，0（默认）= 不发送该字段、由服务端默认值决定；它与「上下文窗口」是两回事——后者是模型总容量，只在本地用来算压缩阈值，不出现在请求里。字段名开关仅对 `openai`（Chat Completions）格式有意义：空（默认）发 `max_tokens`，绝大多数兼容网关只认它；OpenAI 官方推理模型（o 系列 / GPT-5）反过来只认 `max_completion_tokens`，收到 `max_tokens` 会直接报 `unsupported_parameter`，这类端点需手动切到新字段。两种格式各自定死了字段名（Anthropic 为 `max_tokens`、Responses API 为 `max_output_tokens`），故非 openai 格式该开关置灰并在保存时清空。同时补上一条此前从未接通的链路：planner / worker / chat / 主 Agent / 目标拆解五处都没设过输出上限，openai 系压根不发、Anthropic 走 SDK 的 8192 兜底，光加配置项而不接这条线，填了数字也不会生效；现在取值与「流式输出」一样按配置每轮解析，故障转移切换后下一轮即生效。旧库升级后行为完全不变（新列默认 0 与空字段名）。
- 后台点「测试」时把每次 HTTP 尝试的状态码与网关原始响应体打进服务端日志（响应体裁到 4K），便于诊断 401、额度文案、空帧、返回 HTML 页面等情况，不再只能看到 UI 折叠后的 ok / err。该日志不依赖「LLM 记录」开关。

#### 修改的功能

- 任务 LLM 配置链改为任何状态都可修改，不再限制「运行中 / 暂停 / 配置链耗尽」：任务结束（done / failed / timeout）后主 Agent 对话仍走这条链，链上模型出问题时原先既不能改也就没法继续交互。后端 HTTP 与 DB 事务两处终态拦截一并去掉，前端弹窗对终态任务也开放编辑与保存。终态任务保存时不再重开额度阻塞意图（那些意图会被挪到 open，既没有 worker 执行、也不再满足「重跑意图」的条件），想继续跑仍走重跑意图 / 新增目标，由它们把任务重新拉回运行态。

### Agent

#### 修改的功能

- 「给运行中的 Worker 发消息调方向」改为复用已有的暂停 / 恢复 + transcript resume 机制，行为与主 Agent 对话一致：此前走的是一套自建的介入持久化协议，牵动调度屏障、恢复流程与十余处活动查询过滤。现在消息经下一轮输入注入，意图在专属 goroutine 里直接跑，不受 3 槽 worker 池限制、随发随跑；前端保留消息框并恢复「直接继续」按钮，发送改由 SSE 承载。无 DB schema 改动。取舍：消息仅存内存、不做崩溃恢复，且发消息时该任务可能瞬时超并发一个 worker（低频场景，可接受）。

### 任务

#### 修复的问题

- 修复归档大型任务时内存耗尽（OOM）崩溃的问题：归档改为流式写入快照，不再把整个任务一次性读进内存；同时补齐冷归档路径上的三处恢复缺口——现代安装的流量只存在 SQLite 里，此前在 PostgreSQL 提交与 SQLite 提交之间崩溃会让已归档任务的流量滞留在热存储且无从恢复，现在无论有无历史目录都会写暂存日志，缺失的 `journal.json` 也按可丢弃处理。
- 修复任务较多时系统卡顿的问题：加载对话与加载界面存在明显延迟。任务列表、任务上下文与探索记录的查询一并优化，前端的仪表盘、对话页与任务详情页同步减少了重复请求。

### 资产

#### 修改的功能

- 去掉企业资产范围「最多 256 条规则」的限制：逐个 IP / 域名录入范围的企业很容易撞上这个上限，撞上之后只能拆成多个企业，而范围本身并不因为条数多就更慢。前后端与 demo mock 三处上限一并移除，单条规则仍限 1024 字符，请求正文 2 MiB 的上限保留作兜底（约合四五万条规则）。

### 技能

#### 修复的问题

- 修复上传技能压缩包报「上传失败：zip: unsupported compression」的问题：Go 标准库只内置 Store / Deflate 两种解压器，压缩软件在非默认档位下写出的 bzip2、Zstandard 包一律解不开。现在补上这两种解压器（纯 Go 实现，不引新的外部依赖）；Deflate64 / LZMA / XZ / PPMd 等确实解不了的方式，以及加密压缩包，改为在解压前就报出中文提示，直接点名是哪个文件用了哪种压缩方式、该怎么重新打包，不再把底层英文错误甩给用户。
- 修复技能内文件名校验把中文文件名判为非法的问题：路径校验原先是 `[A-Za-z0-9-_./]` 的 ASCII 白名单，压缩包里只要有一个中文命名的文件（`参考/说明.md` 之类），整包上传就会以「压缩包含非法路径」失败。改为 Unicode 黑名单：允许各种语言的文件名与空格，仍然拒绝控制字符、非法 UTF-8、零宽与双向控制字符（RLO 文件名伪装）、`\ % # ? * : " < > |` 以及 `..` / 绝对路径 / 空路径段，防目录穿越的行为不变。技能名同样放开——ASCII 仍限小写字母、数字与连字符（agentskills.io 规范），中文等非 ASCII 字母可直接作技能名，但不接受空格、点和路径分隔符。
- 修复 Windows 压缩软件打出的中文包解压后文件名乱码或整包被拒的问题：这类 zip 不置 UTF-8 标志位、按 GBK 写文件名，现在按 GBK 兜底解码后再做路径校验。同时 `name: "中文技能"` 这种带引号的 frontmatter 也能正确取到技能名。

### UI

#### 新增的功能

- 发现页新增「全部发现」平铺视图并设为默认，与原「按任务分组」视图通过页头 Tab 切换：分组视图要逐个任务展开才看得到漏洞，只想跨任务扫一眼列表时反而绕路。平铺视图是一张跨任务大表（每页 10/20/50/100 条），行为与分组视图完全一致——勾选导出、行内展开看证据与详细报告、行内改名称/类别/严重度、改处置状态、深入、删除。两个视图共用统计卡片与筛选条，切换不丢筛选，当前视图与筛选项一并记在本地；轮询只打当前视图，行内改动会同步写两边缓存，切过去不会看到过期数据。
- 发现页新增「按资产」视图：左侧资产树（企业 → 根域名 / IP → 子域名 → 服务 → 接口，企业层只在资产确实有归属时才出现），右侧是选中节点整棵子树下的发现，与另外两个视图共用同一张表和同一批筛选条件。树只收有发现的资产，祖先链按需补齐（发现只挂在最深的接口上时，上面几层照样能拼出来），节点上的计数是子树聚合并按发现去重的；资产已删除或本就没关联资产的发现进「未关联资产」桶。与另外两个视图不同，资产视图不轮询——进入视图、改筛选、页内增删改发现、或点树上的刷新按钮时才查询，左树是导航结构，没必要每 5 秒重算。树上每层只显示相对上一层的增量（子域名去掉根域名后缀、服务显示 `https :443`、接口只显示路径），完整值在悬停提示与面包屑里；节点过多时整层丢弃接口/服务层级并给出提示，计数仍计入上层。

#### 修复的问题

- 修复手机端会话详情里会话记录被挤压看不全的问题：窄屏下折叠会话列表，把宽度让给记录本身。

### 依赖

#### 修改的功能

- 升级 norma v0.3.2 → v0.3.3：新增 `Config.MaxTokensField`，让 OpenAI Chat Completions 的输出上限可以改发 `max_completion_tokens`（推理模型只认这个键）。两个键互斥、只发其中一个，默认仍是 `max_tokens`。
- 升级 `golang.org/x/mod` v0.37.0 → v0.40.0，修复两处依赖安全告警。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)
- [@neouks](https://github.com/neouks)
- [@begininvoke](https://github.com/begininvoke)

## [0.3.6] - 2026-08-27

### LLM

#### 修复的问题

- 修复「非流式」开关保存后重新打开又变回「流式」的问题（#69）：配置列表接口的 DTO 漏了 `streaming` 字段，响应从不返回它，前端读到 `undefined` 后一律回落成默认流式；实际写入与 DB 存储本无问题，只是读不回来。DTO 补回该字段（不加 `omitempty`，`false` 也必须出现在响应里）。
- 测试连接改为校验模型确有回复、并按该配置真实的收发模式来测（#65）：此前只判 HTTP 是否成功，请求通但模型零回复（思考烧光预算 / 正文被安全策略吞掉 / 兼容层丢 `content`）也报「连接成功」，与会话里「不回话」的表现割裂；且测试恒走流式，非流式配置测的其实是另一条通道。现在空回复直接判失败、成功时在提示里展示模型回复，并把当前流式开关一并带入测试，让「测试通过」与「会话跑得通」保持一致。

### Agent

#### 修改的功能

- `list_facts` 改为分页 + 关键词过滤，避免事实多时单次调用撑爆上下文（#74）：默认返回最新 20 条，支持 `limit`（上限 100）/ `before` 游标 / `q` 摘要关键词，返回 `{facts, total, has_more, next_before}`；单条 summary 过长按字数截断（全文仍走 `node_detail`）。worker / planner 提示词同步为分页语义。旧库通过一次性迁移把新参数 schema 刷进工具目录表（`SeedTool` 首插入only，否则工具管理页显示「无参数」）。

### 工具

#### 新增的功能

- 「工具执行」页新增工具调用次数统计（#72）：工具栏「统计」按钮打开弹窗，按工具展示调用次数、占比与失败次数（次数降序）；沿用列表的任务 / 关键词筛选，统计整个结果集而非当前页，弹窗打开时才拉取。

### 依赖

#### 修改的功能

- 升级 norma v0.3.1 → v0.3.2：修复 OpenAI 系响应里被静默丢弃的 reasoning/refusal（Responses 补 `reasoning_text`）、reasoning 字段三名去重、空响应（零内容块）有界重试、压缩边界切断工具配对导致的网关 400（同时修复已烤进 transcript 的存量孤儿）。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)

## [0.3.5] - 2026-08-25

### LLM

#### 新增的功能

- 每个 LLM 配置支持流式/非流式切换（默认流式）：开走流式 SSE；关走真·非流式（`stream:false`、一次性返回完整 JSON），可绕开部分网关糟糕的 SSE 实现（空帧、思考字段丢帧），代价是失去运行中的实时进度与实时 Token 计数。worker / planner / mainagent / chat / goals 均按当前激活配置动态取值；`llmpool` / `llmrec` / 任务运行时三层 Provider 包装均兼容非流式；`llm_profiles` 新增 `streaming` 列并 `ALTER` 补旧库（默认 `true`，旧配置无感）。
- 支持 OpenAI Responses API 格式的 LLM 配置：每个配置新增第三种格式 `openai-responses`（打 `POST /v1/responses`），与 Chat Completions / Anthropic 并列；`BaseURL` 归一化、默认模型 `gpt-5`；`llm_profiles` 的 `format` 约束加入 `openai-responses` 并幂等迁移补旧库；前端格式下拉新增「OpenAI (Responses API)」。依赖升级 norma v0.3.1（含 `reasoning_content` 回传修复）。
- 录制 LLM 请求/响应 HTTP 原文：在 HTTP transport 层捕获真实 wire body，保留归一化视图看不到的工具 schema、`tool_use` 块与原始 SSE 帧；norma 内部重试的多次尝试逐次保留；`llm_records` 新增 `raw_request` / `raw_response` 两列并 `ALTER` 补旧库；录制页详情面板增加「原文」视图切换与请求/响应复制按钮（兼容非安全上下文的 `execCommand` 回退）。

### 对话

#### 修改的功能

- 会话列表多选改为「多选」模式开关：默认列表不再常驻每行勾选框（观感更干净），表头改为「共 N 个 + 多选」按钮；点「多选」进入选择模式（勾选框、全选、批量删除），「完成」退出并清空选择，批量删除全部成功后自动退出（有失败则留在选择模式便于重试）；单条重命名 / 置顶 / 删除仍走每行 ⋯ 菜单。

### UI

#### 修改的功能

- 任务管理、会话操作与流量查看体验增强（#57）：任务列表列排序偏好可持久化记忆、行内重命名改用图标直接触发（不再经菜单）、抽屉（sheet）交互与流量查看细节优化。

#### 修复的问题

- Worker 资产标签只显示域名与 IP，并正确处理空标签的场景。

### Agent

#### 新增的功能

- planner 判目标时新增「量化验收核对」：目标含可量化验收条件（资产测试覆盖度达到 X%、拿到 N 个 flag、获得某权限）时，`prove_goal` 前必须核对 `graph_overview` 的实测值（`coverage.pct`、findings 计数等），实测未达标则禁止 `prove_goal`、改为派意图补足差距，不得以「主要部分已完成/大体达成」为由提前标 met。修复了目标要求覆盖度 100%、实测仅 40% 却被判完成的问题。

#### 修改的功能

- 重写 planner 提示词中「本轮 0 意图」的判定依据：原文将 0 意图描述为「最常见、最重要的原则」，会让规划者在目标未达成、范围内仍有未测面时过早收手。现改为只在两种具体情况下才应产出 0 意图——① 想到的方向都已被 open/running/recent_done 意图覆盖；② 下一步依赖当前正在运行的 work 的产出、而产出尚未出现（应等其跑完、图更新后的下一次唤醒再规划）。并补充反向约束：确有未被覆盖且不依赖在跑 work 的新方向、或目标未达成且仍有未测面时，不要因「0 意图常见」而收手。
- 强化 worker 提示词中「否定结论的证据门槛」：对「不可注入/端口关闭/无登录入口」等可能让规划者放弃一整条方向的否定结论，要求下结论前先穷尽该意图内的合理手段（换编码/参数/路径/方法）；手段未走完或证据偏弱一律标 `confidence=inferred`，避免用轻率的 `observed` 否定把整条路线焊死（任务早期的错误否定尤其会把方向带偏且难以自愈）。
- 上述 planner / worker 默认提示词变更通过一次性迁移（`reseedPlannerPrompt` / `reseedWorkerPrompt`，各带 settings flag 守卫）追加为新版本并切为当前版本；旧版本保留在版本历史中，自定义过提示词的用户可在版本记录里恢复。

### 运维

#### 新增的功能

- 新增 `reset-password.sh` 重置管理员（用户名固定 `BLADE`）密码：支持 local / docker 两种部署，连接信息可显式指定或自动从 `--dsn`/`$BLADE_PG_DSN`/`config.json` 读取；在库内用 `pgcrypto` 生成与后端登录兼容的 bcrypt 哈希并写回 `settings.auth.password_hash`，重置后无需重启服务。密码经环境变量传入、不进入进程 argv，并做转义防注入。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)
- [@neouks](https://github.com/neouks)

## [0.3.4] - 2026-08-24

### UI

#### 新增的功能

- 任务列表勾选多个任务后可批量修改分类，目标分类支持「未分类」以将任务移出当前分类；整批写入在一个事务内完成，失败项只会是勾选后已被删除的任务。

#### 修改的功能

- 新建任务的「任务分类」由下拉选择改为可搜索输入框：输入即过滤已有分类，库里没有的名称回车（或点下拉里的「创建」）即时新建并选中，选中项以可移除的 tag 展示；仍限单个分类。

### 对话

#### 修复的问题

- 修复会话已选定 LLM 配置、但全局无激活配置时，发送消息被「LLM 未配置，无法对话」拦截的问题。发送前的检查原本只看全局激活配置，而实际执行会优先用会话所选配置，两处解析逻辑不一致；现统一为同一套（会话/Agent 绑定优先，全局兜底）。
- 无法对话时的提示按状态细分：完全没有配置提示「添加配置」，有配置但未激活提示「激活或为本会话指定一个配置」，不再一律显示「未配置」，便于定位。

### Agent

#### 新增的功能

- 目标已全部达成的任务，主 Agent 经 `add_intent` 下发的意图可被 Worker 直接领取执行、跑完即止：此时 Planner 不再运行（任务无 open 目标即不进规划），避免其重判目标达成而取消刚下发的意图；frontier 抽干后任务回到已完成。主 Agent 下发意图前会依据意图内容反问用户是否将其登记为正式目标，登记则任务恢复常规自主规划。

#### 修改的功能

- `get_worker_trace` / `get_task_worker_trace` 的 `step_ids` 超过一次上限（5 个）时不再直接报错，改为返回前 5 步的完整内容，并在结果中通过 `returned_step_ids` / `omitted_step_ids` / `notice` 告知本次取了哪些、还有哪些未取，并提示「若已足够则无需再取」。传入的重复与非法 id 会先去重、剔除后再计数。

#### 修复的问题

- 任务列表改为按任务 id 降序（最新创建在最前），替换原先的按创建时间排序。同一时刻创建的多个任务时间戳相同、排序不稳定，配合每 10 秒轮询和内存 map 的随机遍历，会导致它们在列表里频繁互换位置。

### 资产

#### 修复的问题

- 修复企业归属重算被单行脏数据打挂：`assets.ip` 存了主机名（Agent 或资产 API 写入）时，`a.ip::inet` 会抛 `22P02`，导致新增/修改企业资产范围和删除企业全部失败并回滚。改用安全转换 `try_inet()`，非法值跳过而不是中断整条语句。
- 无法解析的 `ip` 不再静默跳过：企业范围保存后会明确提示有多少条资产的 `ip` 不是合法 IP（含具体 id 和取值），提醒这些资产不会被 IP/CIDR 规则归属；同一信息也写入服务端日志，覆盖没有前端响应的路径（删除企业、scopesentry 同步、Agent 写入）。
- 任务测试范围的 IP/CIDR 匹配同步改用 `try_inet()`，替换原先只检查字符集的正则守卫（`abc.def` 这类全 hex 字母的主机名此前仍会漏过并触发同样的报错）。

#### 修改的功能

- `ip`、`service`、`endpoint` 资产的 `ip` 字段不再接受主机名：`insert_assets` 和资产 API 会逐条返回带 `index` 的错误，并直接给出改正方法（改用 `type=subdomain` 填 `domain`，或先解析 A/AAAA 记录），Agent 可据此自行修正后重插。同批次中的其他资产不受影响，照常入库。

### 贡献者

- [@neouks](https://github.com/neouks)

## [0.3.3] - 2026-08-23

### Worker

#### 新增的功能

- 运行中的 Worker 支持单项暂停、恢复和取消；暂停保留意图、事实与漏洞，取消会在执行退出后事务性清理当前意图及其直接产物。
- 增加 `paused` 意图状态、执行栅栏和具名终止原因，防止暂停、取消或任务删除后出现迟到黑板写入。
- 增加可选任务并发上限；新建、恢复、漏洞深入和队列补位统一通过持久化 FIFO 准入路径。

#### 修改的功能

- Worker 单次运行墙钟默认时长由 600 秒调整为 1200 秒；超时任务复活后在下一次真实执行时重新计时。
- Worker、Planner 和主 Agent 的真实执行状态统一驱动任务状态徽标，修复 Worker 运行时仍显示“空闲”的问题。
- Worker 会话保留单项控制和当前会话 Token 汇总，模型名称移动到当前会话标题右侧展示。

#### 删除的功能

- 删除 Worker 多选、全选及批量暂停/继续界面，同时移除 Worker 批量控制 API 和 Mock 契约。
- 删除 Worker 列表行中的 Token 徽标与 Tooltip，底层完整 Token 账本和任务聚合接口继续保留。

### LLM

#### 新增的功能

- 任务支持有序 LLM 配置链；明确识别供应商额度不足时自动切换下一配置，并持久化当前配置、耗尽状态和错误摘要。
- 运行中和暂停任务支持编辑完整配置链、调整顺序和手动切换当前配置，从下一次 LLM 调用生效。
- 自动切换、手动切换和全链耗尽写入结构化系统活动，并通过任务活动流弹出可去重提醒。
- 增加任务角色模型解析接口，统一解析 Main Agent、Planner 和 Worker 下一次调用使用的配置与模型。
- 增加可选的全局 LLM Pool，支持配置调用顺序、指定模型失败兜底、健康状态、冷却恢复和手动重置。
- 增加始终开启的 LLM 用量账本，按任务、会话、模型和配置聚合输入、输出及缓存 Token。

#### 修改的功能

- 目标拆解、Planner、Worker 和主 Agent 共享任务级 LLM runtime（解析优先级见下）。
- 故障转移只响应明确的额度、余额或账单错误；普通限流、鉴权、网络、服务端和上下文错误不会错误切换。
- LLM 配置页改为配置卡片列表和右侧抽屉编辑，并提供 Pool 轮询顺序、优先级、排除项、健康状态和恢复操作。
- 配置链耗尽信息支持窄屏换行；当前模型由会话列表图标改为当前会话标题旁的文字标签和完整 Tooltip。
- 任务内各角色解析 LLM 的顺序调整为「Agent 绑定 → 任务配置链 → 全局」：显式绑定模型的角色始终跑在该模型上，未绑定角色才落到任务链，任务链为空时再落到全局。
- 出站代理留空即直连，不再回退 `HTTP_PROXY`/`HTTPS_PROXY` 环境变量（显式 `BLADE_LLM_PROXY` 不受影响）；代理输入支持带账号密码的 `socks5://user:pass@host:port`。

#### 修复的问题

- 提交前（尚未产出任何输出）的瞬时流式失败在同一 provider 上安全退避重试，显著减少「只跑了一两个工具就中断、无总结、终态 `model_error`」的情况；额度耗尽、上下文过长和 4xx 确定性错误不重试，仍分别交由故障转移与压缩恢复处理。

#### 删除的功能

- 删除会话列表中的 LLM 图标式标识，避免与 Worker 状态图标混淆。

### UI

#### 新增的功能

- 任务支持全局分类的创建、重命名、删除和筛选；新建任务可直接选择分类。
- 增加全局任务模板 CRUD 和右侧管理抽屉；新建任务可加载预设描述与目标，也可将当前内容另存为模板。
- 新建任务支持关联多个来源任务和多个企业资产范围；企业范围通过单个多行文本框自动识别域名、URL、IP、CIDR、ICP 和企业关键词。
- 任务测试资产支持实时新增和删除，记录人工、企业、继承或 Agent 发现等来源；Worker 会话标题旁显示当前测试资产及来源摘要。
- 发现页按任务分组并提供组内独立分页，支持为漏洞填写描述并创建高优先级深入意图。
- 对话支持重命名、置顶、取消置顶和删除；任务列表支持当前页批量暂停与继续。
- 流量详情和工具执行详情改为右侧抽屉；HTTP 报文补齐 `Host` 并高亮请求行、状态码、Header、JSON 和标记语言正文。
- 任务列表操作列新增「详情」与「暂停/继续」按钮；会话发送键位可在系统设置中配置（`Enter` / `Cmd+Enter` 等），Web 搜索区新增代理输入框。
- 会话标题右侧徽标改为显示 LLM 配置名称，模型 ID 移至 hover Tooltip；任务可设置可选名称，任务列表新增名称列与搜索（空则回退到描述）。
- 技能页增加使用次数、最近使用时间和缺失依赖统计，便于定位未生效或未安装的技能。

#### 修改的功能

- 任务标题改为可聚焦详情链接；任务资产、企业资产、发现任务组和组内漏洞使用服务端真实分页、稳定排序与精确总数。
- 新增企业改用右侧抽屉，范围录入统一为多行文本并提供实时识别、校验和类型预览。
- 主 Agent 输入框支持自动增长、`Enter` 发送、`Shift+Enter` 换行，并避免中文输入法组合态误发送。
- Agent 预览、任务报告和相关详情统一使用共享 Markdown 渲染；删除确认、长错误和移动端抽屉宽度统一修复。
- 任务模板选择框以模板名称显示和搜索、以模板 ID 提交；恢复系统原始字体尺寸，应用版本统一显示为 `0.3.3`。
- 任务总计和当前会话 Token 只高亮输入、缓存读取和输出数值；发送按钮使用更简洁的上箭头图标。
- 任务总览的测试范围显示企业名称而非 ID。

#### 修复的问题

- 含点号的普通文本不再被误判为 ICP 备案号。
- 修复变量目录中与全局运行时变量（如 `{{.Now}}`）撞名，导致 Agent 编辑器变量列表渲染出重复 key 的问题。

#### 删除的功能

- 删除任务卡片独立“进入”按钮，统一点击任务标题进入详情。
- 删除仪表盘“新建任务”按钮、新增企业的 Logo URL 输入项，以及发现页顶部和任务分组中的漏洞数量 Badge。
- 撤销全局字体增大 10% 的样式，并删除会话列表中的 Worker 选择框、模型图标和行级 Token 统计。

### Agent

#### 新增的功能

- 新任务可直接关联多个已有任务，实时只读继承直接来源任务的目标、事实、漏洞、已完成意图、资产范围和黑板上下文。
- 黑板读取工具支持按需查询来源任务节点、事实、漏洞和执行轨迹；继承节点带来源标记且所有写工具拒绝修改。
- 企业范围工具支持域名、URL、IP、CIDR、ICP 和企业关键词；关键词仅作为 Agent 范围提示，不参与资产自动归属。
- 漏洞深入操作会在原任务创建带资产锚点和 `derived_from` 边的高优先级人工 Worker 意图。
- 总览新增「目标管理」卡片，支持人工查看、新增、修改和删除目标；新增或修改会通知 Planner 并复活任务，删除硬删目标节点（级联删边与锚点）但不复活。
- 主 Agent 默认获得 `steer_work` 工具，可对运行中的 Worker 实时注入纠偏指令而不打断、不丢失进展（仍校验意图归属本任务）。

#### 修改的功能

- 来源任务意图不进入新任务 frontier，新任务继续使用独立 exploration、执行队列、工作目录和对话历史。
- 删除运行中的意图不再销毁数据：改为停到 `stopped`、要求填写删除原因、把原因作为事实挂到该意图并写入 payload，规划者按 `cancelled` 触发感知（保留意图内容与原因）。
- 主 Agent 对话改为服务端活动流驱动，发送失败可恢复输入；打开会话时自动贴底并在详情懒加载后保持最后回复可见。
- 任务暂停会终止当前 Main Agent、Planner 和 Worker 调用，但不阻止暂停期间用户主动发起新的主 Agent 编排会话。
- 取消、关闭和流式中断统一保留真实终止原因、已生成内容、运行轮数、耗时、Token 与未返回工具调用。

#### 删除的功能

- 删除主 Agent 客户端乐观消息回显，避免暂停、失败或并发活动下出现重复消息和跨会话串流。

### 约束

#### 新增的功能

- 目标拆解阶段先抽取操作约束（allow/deny）再拆目标，主 Agent 运行时可补充；约束按最高优先级注入 Planner 与 Worker 系统提示，去偏后多样性与拓面探索显式服从约束。
- 总览新增「约束管理」卡片与增删改接口；约束注入范围可按 Planner / Worker 分别开关（默认都开，每轮读取、即时生效）。新表 `task_constraints` 使用 `CREATE TABLE IF NOT EXISTS`，旧库自动补建。

### 拦截

#### 新增的功能

- 命令拦截在正则/字符串规则之外新增模型兜底审批：一条规则都未命中时由模型做 `ALLOW`/`ASK`/`DENY` 语义判定，失败回退动作与审批超时动作可配置；拦截页拆分「拦截规则 / 模型配置」两个 Tab，模型判定结果标注 `[模型]` 前缀与理由。

#### 修复的问题

- 加固裁判输出解析，避免正确的 `DENY` 判定被误当作放行。

### 流量

#### 修改的功能

- 流量录制改为整条 exchange 落 SQLite（大正文溢出到按 hash 去重的 blob 桶），文本正文建 trigram 全文索引，支持任意子串与中文搜索；删除退化为单条 SQL 事务，从数小时降到毫秒级且期间不再停摆录制。新增大 body 流式下载与 `traffic_search` 全文参数；旧文件树数据免迁移，仍可读、可搜、可删。

### 任务与资产

#### 新增的功能

- 创建任务新增「资产覆盖度功能」开关（默认开）：关闭后不计算与展示覆盖度、态势图只显示资产、不自动累积 `task_scope`，相关工具从 Planner / 主 Agent 剔除；企业关联不受此开关影响。
- `insert_assets` 每条资产新增 `related` 标记（默认 `true`）：仅在开启覆盖度时生效，`false` 只入共享资产库、不计入本任务覆盖度（如顺带发现的旁站或无关资产）。
- 企业范围和任务测试资产统一支持域名、URL、IP、CIDR、ICP 与关键词文本识别；域名/IP 可创建或复用全局资产，CIDR/ICP/关键词保留为任务范围上下文。

### 构建

- `build.sh --release` 支持一次构建 Linux amd64/arm64、macOS amd64/arm64 和 Windows amd64，并生成带 `skills/`、配置示例和 README 的 zip 发布包。
- 使用 Go linker 去除调试信息并生成 zip 发布包；UPX 改为显式可选，避免其自解压 ELF 在部分 Linux 环境启动时发生段错误。
- Release Workflow 对 Linux amd64 二进制执行启动冒烟测试，并随发布包提供 `SHA256SUMS`。

### 贡献者

- [@neouks](https://github.com/neouks)

## [0.3.2] - 2026-08-20

### Added

- 新建任务支持关联多个已有任务，实时、只读继承直接来源任务的事实、漏洞、已完成意图、资产范围和黑板上下文；新任务仍使用独立的执行队列、工作目录和会话历史。
- 任务支持有序 LLM 配置链。明确识别到供应商额度不足时自动切换到下一配置，并持久化当前配置、耗尽状态和结构化审计活动。
- 运行中和暂停任务支持编辑 LLM 配置链、调整顺序及手动切换当前配置；自动切换、手动切换和全链耗尽会在任务详情页提示。
- 运行中的 Worker 支持暂停、恢复和取消。暂停保留黑板数据，取消会在 Worker 停止写入后事务性清理该意图及其直接产出的事实、漏洞和执行记录。
- 删除任务可选择同时清理关联资产、流量、漏洞和任务落地文件，并增加删除屏障、并发保护和可审计的删除统计。
- 增加可选的任务并发上限；达到上限的新任务按 FIFO 排队，并在运行槽位释放后自动启动。
- 增加任务资产分页、公司资产分页、任务分类统计及分页意图 Mock 契约。
- 增加 `build.sh` 单二进制构建脚本，支持静态前端导出、资源嵌入、跨平台目标和构建版本注入。

### Changed

- 任务级显式 LLM 配置链与现有全局 LLM Pool 并存；显式链继续采用严格的额度故障转移语义，无显式链时沿用 Agent 绑定和全局配置规则。
- 主 Agent 输入框支持自动增长的多行输入，`Enter` 发送、`Shift+Enter` 换行，并避免中文输入法组合态误发送。
- Planner、Worker 和主 Agent 共享任务级 LLM runtime；任务链使用候选模型中最小上下文窗口作为安全压缩阈值。
- 任务详情页按真实 LLM 调用状态展示运行、空闲和暂停状态；来源任务的事实、漏洞、意图、资产引用和图谱节点统一标记来源并保持只读。
- Agent 预览、任务报告和相关详情视图统一使用共享 Markdown 渲染组件。
- LLM 模型配置采用卡片和抽屉交互，模型列表在抽屉内支持独立滚动。
- 任务暂停不再拦截主 Agent 对话：主 Agent 编排会话独立于任务暂停，暂停中仍可继续发送新消息（暂停只终止当前进行中的那一轮）。
- Worker 单次 run 的墙钟默认时长由 600 秒调整为 1200 秒。

### Fixed

- 移除主 Agent 控制台的乐观回显，改为纯服务端数据渲染，修复暂停或发送失败等场景下消息错乱、串入其他会话内容的问题。
- 打开主 Agent 会话默认滚动到底并完整显示最后一条回复：最后一条回复的完整内容懒加载展开后自动贴底，不再被顶出屏幕。
- 修复暂停任务后主 Agent 会话仍继续运行，以及编排 Agent 暂停任务时未同步停止主 Agent 的问题。
- 修复任务完成、Planner、Worker 或主 Agent 实际运行时，任务状态徽标与操作按钮状态不同步的问题。
- 修复 Worker 取消、任务删除和并发写入之间可能产生迟到黑板写入或残留文件的问题。
- 修复 Markdown 预览失效、删除确认长文本溢出、移动端宽度和部分任务详情按钮未对齐的问题。
- 为所有 Agent 取消路径增加具名终止原因，活动详情可显示取消方、终态、运行轮数、耗时、Token 使用量和未返回的工具调用。
- 修复后端关闭时父 context 可能抢先覆盖具名 `shutdown` 原因的竞态，以及中文活动摘要按字节截断导致乱码的问题。
- 修复带部分流式输出的取消事件丢失真实终止原因的问题，同时保留取消前已生成的内容。

### 贡献者

- [@Autumn-27](https://github.com/Autumn-27)
- [@neouks](https://github.com/neouks)

[Unreleased]: https://github.com/lin9527ya/BLADE/compare/v0.6.1...HEAD
[0.6.1]: https://github.com/lin9527ya/BLADE/releases/tag/v0.6.1
[0.6.0]: https://github.com/lin9527ya/BLADE/releases/tag/v0.6.0
[0.5.8]: https://github.com/lin9527ya/BLADE/releases/tag/v0.5.8
[0.5.2]: https://github.com/lin9527ya/BLADE/releases/tag/v0.5.2
[0.5.1]: https://github.com/lin9527ya/BLADE/releases/tag/v0.5.1
[0.5.0]: https://github.com/lin9527ya/BLADE/releases/tag/v0.5.0
[0.4.2]: https://github.com/lin9527ya/BLADE/releases/tag/v0.4.2
[0.4.0]: https://github.com/lin9527ya/BLADE/releases/tag/v0.4.0
