package server

// 探索图与公司面：探索图/节点/边、公司、情报源与检索、存储体检、
// 审计、命令台账、LLM 记录、全局设置。
//
// 路由注册按域拆到本文件，由 registerRoutes 串起来（见 server.go）。
// 拆分的回归网是 server/routes_snapshot_test.go：路由集合必须逐条不变。
func (s *Server) registerExplorationRoutes(mux routeRegistrar) {
	// company system
	mux.HandleFunc("GET /api/companies", s.listCompanies)
	mux.HandleFunc("POST /api/companies", s.createCompany)
	mux.HandleFunc("GET /api/companies/{id}", s.getCompany)
	mux.HandleFunc("GET /api/companies/{id}/overview", s.companyOverview)
	mux.HandleFunc("DELETE /api/companies/{id}", s.deleteCompany)
	mux.HandleFunc("POST /api/companies/{id}/scope", s.addCompanyScope)
	mux.HandleFunc("POST /api/companies/reattribute", s.reattribute)

	mux.HandleFunc("GET /api/exploration/frontier", s.frontier)
	mux.HandleFunc("GET /api/exploration/invariants", s.explorationInvariants)
	mux.HandleFunc("GET /api/exploration/ledger", s.explorationLedger)
	// 交付物台账：版本、签收、版本 diff 与导出。
	mux.HandleFunc("GET /api/deliverables", s.listDeliverables)
	mux.HandleFunc("GET /api/deliverables/export.zip", s.exportScopeDeliverables)
	mux.HandleFunc("POST /api/deliverables", s.createDeliverable)
	mux.HandleFunc("POST /api/deliverables/aggregate", s.aggregateDeliverable)
	mux.HandleFunc("GET /api/deliverables/{id}", s.getDeliverable)
	mux.HandleFunc("DELETE /api/deliverables/{id}", s.deleteDeliverable)
	mux.HandleFunc("POST /api/deliverables/{id}/versions", s.addDeliverableVersion)
	mux.HandleFunc("POST /api/deliverables/{id}/accept", s.acceptDeliverable)
	mux.HandleFunc("GET /api/deliverables/{id}/diff", s.deliverableDiff)
	mux.HandleFunc("GET /api/deliverables/{id}/versions/{version_id}/export", s.exportDeliverableVersion)

	// 命令面板跨实体检索（任务/发现/资产/CVE/打法）；每类独立封顶。
	mux.HandleFunc("GET /api/search", s.globalSearch)
	mux.HandleFunc("GET /api/exploration/findings", s.findings)
	mux.HandleFunc("GET /api/exploration/findings/groups", s.findingGroups)
	mux.HandleFunc("GET /api/exploration/findings/asset-tree", s.findingAssetTree)
	mux.HandleFunc("GET /api/exploration/findings/stats", s.findingStats)
	// 漏洞案例（P2-7）：归并重复上报、统一报告、case-aware 统计。
	mux.HandleFunc("GET /api/exploration/finding-cases", s.listFindingCases)
	mux.HandleFunc("GET /api/exploration/finding-case-rows", s.listFindingCaseRows)
	mux.HandleFunc("GET /api/exploration/finding-cases/stats", s.findingCaseStats)
	mux.HandleFunc("POST /api/exploration/finding-cases", s.createFindingCase)
	mux.HandleFunc("GET /api/exploration/finding-cases/{id}", s.getFindingCase)
	mux.HandleFunc("PATCH /api/exploration/finding-cases/{id}", s.updateFindingCaseReport)
	mux.HandleFunc("POST /api/exploration/finding-cases/{id}/members", s.addFindingCaseMembers)
	mux.HandleFunc("DELETE /api/exploration/finding-cases/{id}/members/{finding_id}", s.removeFindingCaseMember)
	mux.HandleFunc("GET /api/exploration/findings/{id}/case-candidates", s.findingCaseCandidates)
	mux.HandleFunc("GET /api/exploration/finding-case-suggestions", s.listFindingCaseSuggestions)
	mux.HandleFunc("POST /api/exploration/finding-case-suggestions", s.generateFindingCaseSuggestions)
	mux.HandleFunc("POST /api/exploration/finding-case-suggestions/{id}/accept", s.acceptFindingCaseSuggestion)
	mux.HandleFunc("POST /api/exploration/finding-case-suggestions/{id}/dismiss", s.dismissFindingCaseSuggestion)
	mux.HandleFunc("POST /api/exploration/finding-case-blocks", s.blockFindingCasePair)
	mux.HandleFunc("GET /api/exploration/findings/export", s.findingsExport)
	s.registerFindingTraffic(mux)
	s.registerSrcExport(mux)           // 交付面：单条发现的 SRC 版式导出（md / docx）
	s.registerSrcTaskReportRoutes(mux) // 任务-报告 -> SRC 报告生成、Burp/Yakit MCP 校验、截图与导出
	mux.HandleFunc("GET /api/exploration/findings/{id}", s.getFinding)
	mux.HandleFunc("GET /api/exploration/findings/{id}/lineage", s.findingLineage)
	mux.HandleFunc("POST /api/exploration/findings/{id}/deepen", s.deepenFinding)
	mux.HandleFunc("GET /api/exploration/findings/{id}/retests", s.listFindingRetests)
	mux.HandleFunc("GET /api/exploration/findings/retests/active", s.listActiveFindingRetests)
	mux.HandleFunc("POST /api/exploration/findings/{id}/retests", s.startFindingRetest)
	mux.HandleFunc("POST /api/exploration/findings/retests/batch", s.startFindingRetestsBatch)
	mux.HandleFunc("GET /api/exploration/detection-matrix", s.detectionMatrix)
	mux.HandleFunc("GET /api/exploration/attack-coverage", s.attackCoverage)
	mux.HandleFunc("PATCH /api/exploration/findings/{id}", s.patchFinding)
	mux.HandleFunc("DELETE /api/exploration/findings/{id}", s.deleteFinding)
	// 发现协作：评论列表 / 新增 / 删除。
	mux.HandleFunc("GET /api/exploration/findings/{id}/comments", s.findingComments)
	mux.HandleFunc("POST /api/exploration/findings/{id}/comments", s.addFindingComment)
	mux.HandleFunc("DELETE /api/exploration/findings/{id}/comments/{comment_id}", s.deleteFindingComment)
	mux.HandleFunc("GET /api/exploration/intents", s.intents)
	mux.HandleFunc("GET /api/exploration/graph", s.explorationGraph)
	mux.HandleFunc("GET /api/exploration/nodes", s.explorationNodes)
	mux.HandleFunc("GET /api/exploration/nodes/{nid}", s.explorationNodeDetail)
	// 全局播报板：跨任务汇总探索节点，任务详情页负责行内图/资产展开。
	mux.HandleFunc("GET /api/broadcast", s.globalBroadcast)
	mux.HandleFunc("GET /api/broadcast/stream", s.streamGlobalBroadcast)
	mux.HandleFunc("GET /api/exploration/activity", s.activity)
	mux.HandleFunc("GET /api/exploration/activity/history", s.activityHistory)
	// 穷尽复核记录（看门狗）：planner 想收工时的复核结论，任务详情据此展示。
	mux.HandleFunc("GET /api/exploration/main-sessions", s.mainSessions)
	mux.HandleFunc("POST /api/exploration/main-session/new", s.newMainSession)
	mux.HandleFunc("DELETE /api/exploration/main-sessions/{seq}", s.deleteMainSession)
	mux.HandleFunc("GET /api/exploration/activity/stream", s.streamActivity)
	mux.HandleFunc("GET /api/exploration/activity/{seq}", s.activityDetail)
	mux.HandleFunc("GET /api/exploration/tokens", s.tokenStats)
	mux.HandleFunc("GET /api/tokens/daily", s.tokenDailyStats)
	mux.HandleFunc("GET /api/tokens/conversations", s.conversationTokens)
	mux.HandleFunc("GET /api/tokens/usage", s.pgUsageStats) // 全局 llm_usage 聚合（仪表盘新版视图）
	mux.HandleFunc("GET /api/costs", s.costSummary)
	mux.HandleFunc("GET /api/cost-budgets", s.listCostBudgets)
	mux.HandleFunc("PUT /api/cost-budgets", s.saveCostBudget)
	mux.HandleFunc("DELETE /api/cost-budgets/{scope}/{id}", s.deleteCostBudget)
	mux.HandleFunc("GET /api/llm/prices", s.listLLMPrices)
	mux.HandleFunc("PUT /api/llm/prices", s.saveLLMPrices)
	mux.HandleFunc("GET /api/llm/holidays", s.listLLMHolidays)
	mux.HandleFunc("POST /api/llm/holidays", s.upsertLLMHoliday)
	mux.HandleFunc("POST /api/llm/holidays/reset", s.resetLLMHolidays)
	mux.HandleFunc("DELETE /api/llm/holidays/{day}", s.deleteLLMHoliday)

	mux.HandleFunc("GET /api/audit", s.getAudit)
	mux.HandleFunc("GET /api/traffic", s.getTraffic)
	mux.HandleFunc("GET /api/traffic/export", s.trafficExport)
	mux.HandleFunc("GET /api/traffic/hosts", s.getTrafficHosts)
	mux.HandleFunc("DELETE /api/traffic", s.deleteTraffic)
	mux.HandleFunc("DELETE /api/traffic/hosts", s.deleteTrafficHosts)
	mux.HandleFunc("DELETE /api/traffic/all", s.deleteAllTraffic)
	mux.HandleFunc("GET /api/traffic/exchange", s.getTrafficExchange)
	mux.HandleFunc("GET /api/traffic/blob", s.getTrafficBlob)
	mux.HandleFunc("GET /api/traffic/ca", s.getTrafficCA)
	mux.HandleFunc("GET /api/traffic/mobile-setup", s.getTrafficMobileSetup)
	mux.HandleFunc("POST /api/traffic/mobile-proxy", s.controlTrafficMobileProxy)
	mux.HandleFunc("GET /api/traffic/pinning-alerts", s.getTrafficPinningAlerts)
	mux.HandleFunc("DELETE /api/traffic/pinning-alerts", s.clearTrafficPinningAlerts)
	mux.HandleFunc("GET /api/commands", s.pgListCommands)
	mux.HandleFunc("GET /api/commands/stats", s.pgToolStats) // 按工具聚合调用次数
	mux.HandleFunc("GET /api/llm/records", s.pgListLLMRecords)
	mux.HandleFunc("DELETE /api/llm/records", s.pgDeleteLLMRecords)
	mux.HandleFunc("GET /api/llm/records/tasks", s.pgLLMTasks)
	mux.HandleFunc("GET /api/llm/records/by-model", s.pgTokenByModel) // 按模型聚合本任务 token 用量
	mux.HandleFunc("GET /api/llm/records/{id}", s.pgGetLLMRecord)
	// API 令牌：给 Prometheus/自动化使用的长期凭据；明文只返回一次。
	mux.HandleFunc("GET /api/api-tokens", s.listAPITokens)
	mux.HandleFunc("POST /api/api-tokens", s.createAPIToken)
	mux.HandleFunc("DELETE /api/api-tokens/{id}", s.revokeAPIToken)
	mux.HandleFunc("GET /api/audit/events", s.listAuditEvents)
	mux.HandleFunc("GET /api/audit/events/export", s.exportAuditEvents)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("POST /api/settings/oast/test", s.testOAST)
	mux.HandleFunc("POST /api/settings/oast/provision", s.provisionOASTSession)
	mux.HandleFunc("POST /api/settings/proxy/egress-ip", s.proxyEgressIPs)
	mux.HandleFunc("GET /api/settings/proxy/clash/nodes", s.proxyClashNodes)
	mux.HandleFunc("POST /api/settings/proxy/clash/select", s.proxyClashSelect)
	mux.HandleFunc("POST /api/settings/proxy/egress/rotate", s.proxyRotateEgress)
	mux.HandleFunc("POST /api/settings/proxy/pin", s.proxyPin)
	mux.HandleFunc("POST /api/settings/proxy/probe", s.proxyProbe)
	mux.HandleFunc("POST /api/settings/intel/test", s.testIntelSource)    // P21 情报源:测试连接(回显账号/剩余额度,不回显 key)
	mux.HandleFunc("POST /api/intel/search", s.searchIntelAssets)         // P28 资产页 FOFA 检索（与工具同一执行路径）
	mux.HandleFunc("GET /api/storage/report", s.getStorageReport)         // P28 存储体检（试算，只读）
	mux.HandleFunc("POST /api/storage/clean", s.cleanStorage)             // P28 存储清理（只删过期且未受保护的单元）
	mux.HandleFunc("GET /api/storage/tasks", s.getStorageTasks)           // 按任务聚合磁盘+数据库占用体检
	mux.HandleFunc("POST /api/storage/tasks/clean", s.cleanStorageTasks)  // 按任务精确清理（保留任务、漏洞、资产与图谱）
	mux.HandleFunc("POST /api/storage/vacuum", s.vacuumStorage)           // 回收已删除行的数据库空闲页
	mux.HandleFunc("GET /api/settings/intel/queries", s.listIntelQueries) // P21 情报源:查询台账与今日用量
}
