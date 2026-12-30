// 运行时设置的读取与写入（含网页搜索连通性测试）。
// 从 server.go 拆出：纯搬运，零行为变化。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intercept"
)

// proxyEgressIPs 经每个候选代理查询出口 IP（按需触发，不参与周期探测）。它**只走
// 候选代理**，不会为了对比而直连——直连查询本身就会把本机 IP 暴露给查询服务。
// leaked 只由"出口 IP == 本机网卡地址"判定（用于发现 Clash 规则把流量直连的情况）。
func (s *Server) proxyEgressIPs(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req struct {
		Proxies []string `json:"proxies"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req) // 空 body = 用已保存的候选
	cfg, err := NormalizeProxyPoolConfig(ProxyPoolConfig{Candidates: req.Proxies})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	proxies := cfg.Candidates
	if len(proxies) == 0 {
		proxies = s.m.ProxyPoolConfig().Candidates
	}
	if len(proxies) == 0 {
		writeErr(w, 400, "没有可检测的代理：先填写代理池")
		return
	}
	if len(proxies) > maxEgressIPChecks {
		proxies = proxies[:maxEgressIPChecks]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	results := checkProxyEgressIPs(ctx, proxies, s.m.EgressIPURL(), 5*time.Second)
	writeJSON(w, 200, map[string]any{
		"results":       results,
		"egress_ip_url": s.m.EgressIPURL(),
		"note":          "仅经候选代理查询出口 IP，不会发起直连检测；出口 IP 与本机网卡地址相同时会标记 leaked",
	})
}

// proxyProbe 触发一次代理池全量并发健康探测并返回脱敏后的最新状态。
func (s *Server) proxyProbe(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	status := redactProxyStatus(s.m.ProbeProxyPool(ctx))
	writeJSON(w, 200, map[string]any{"status": status})
}

// proxyPin 手动固定某个候选代理（传空串取消固定），固定前会实时探测确认可用。
func (s *Server) proxyPin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		Proxy string `json:"proxy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求体必须是合法 JSON")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.m.PinProxy(ctx, req.Proxy); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"status": redactProxyStatus(s.m.ProxyStatus())})
}

// getSettings returns the runtime app settings the UI toggles. The Brave API key
// is returned as a boolean presence flag (brave_key_set), never the value itself,
// so the UI can show "configured" without echoing the secret back.
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.settingsPayload())
}

// scopeHoursSetting 读原始作业时间窗设置串（空 = 不限时）。原样回显用户写的那串，不做归一化
// ——页面要显示的就是他填的东西，改了才改得回去。
// corsAllowedOriginsSetting 读 CORS 白名单原文（空 = 不发 CORS 头）。
func corsAllowedOriginsSetting(pg *db.DB) string {
	v, ok, err := pg.GetSetting(settingCORSAllowedOrigins)
	if err != nil || !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

// compactionPromptSetting 读领域压缩模板的 DB 覆盖（空 = 用内置 7 段模板）。只读回显。
func compactionPromptSetting(pg *db.DB) string {
	v, ok, err := pg.GetSetting(settingCompactionPrompt)
	if err != nil || !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

// siteNameSetting 读界面显示名（空 = 内置 BLADE）。
func siteNameSetting(pg *db.DB) string {
	v, ok, err := pg.GetSetting(settingSiteName)
	if err != nil || !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

// artifactLanguageSetting 读面向目标的产物语言（缺省 zh = 不约束）。
func artifactLanguageSetting(pg *db.DB) string {
	v, ok, err := pg.GetSetting(settingArtifactLanguage)
	if err != nil || !ok || strings.TrimSpace(v) == "" {
		return agent.ArtifactLangZh
	}
	return strings.TrimSpace(v)
}

func scopeHoursSetting(pg *db.DB) string {
	v, _, _ := pg.GetSetting(intercept.SettingScopeHours)
	return strings.TrimSpace(v)
}

// scopeHoursTZSetting 读作业时间窗的时区设置（空 = 跟随本机时区）。
func scopeHoursTZSetting(pg *db.DB) string {
	v, _, _ := pg.GetSetting(intercept.SettingScopeHoursTZ)
	return strings.TrimSpace(v)
}

func evidenceVerifySetting(pg *db.DB) agent.EvidenceVerifyMode {
	v, ok, _ := pg.GetSetting(settingEvidenceVerify)
	if !ok {
		return agent.EvidenceVerifyWarn
	}
	return agent.EvidenceVerifyModeFromString(v)
}

func (s *Server) settingsPayload() map[string]any {
	on, backend, braveKey, tavilyKey, proxy := s.m.WebSearch()
	pyStored, _, _ := s.m.pg.GetSetting(settingPythonInterp)
	intelKey, _, _ := s.m.pg.GetSetting(settingIntelKey)
	intelAccountsView := s.fofaAccountsView()
	intelKeySet := false
	for _, a := range intelAccountsView {
		if a.KeySet {
			intelKeySet = true
			break
		}
	}
	oastToken, _, _ := s.m.pg.GetSetting(settingOASTToken)
	oastDomain, _, _ := s.m.pg.GetSetting(settingOASTDomain)
	updateToken, _, _ := s.m.pg.GetSetting(settingUpdateToken)
	intelEmail, _, _ := s.m.pg.GetSetting(settingIntelEmail)
	intelBaseURL, _, _ := s.m.pg.GetSetting(settingIntelBaseURL)
	intelProxy, _, _ := s.m.pg.GetSetting(settingIntelProxy)
	quakeKey, _, _ := s.m.pg.GetSetting(settingQuakeKey)
	quakeBaseURL, _, _ := s.m.pg.GetSetting(settingQuakeBaseURL)
	quakeProxy, _, _ := s.m.pg.GetSetting(settingQuakeProxy)
	hunterKey, _, _ := s.m.pg.GetSetting(settingHunterKey)
	hunterBaseURL, _, _ := s.m.pg.GetSetting(settingHunterBaseURL)
	hunterProxy, _, _ := s.m.pg.GetSetting(settingHunterProxy)
	shodanKey, _, _ := s.m.pg.GetSetting(settingShodanKey)
	shodanBaseURL, _, _ := s.m.pg.GetSetting(settingShodanBaseURL)
	shodanProxy, _, _ := s.m.pg.GetSetting(settingShodanProxy)
	crtshBaseURL, _, _ := s.m.pg.GetSetting(settingCrtshBaseURL)
	crtshProxy, _, _ := s.m.pg.GetSetting(settingCrtshProxy)
	if len(intelAccountsView) > 0 {
		// 兼容旧回显：有账号列表时 fofa_email/base_url/proxy 取第一个账号的值（不含 key）。
		intelEmail, intelBaseURL, intelProxy = intelAccountsView[0].Email, intelAccountsView[0].BaseURL, intelAccountsView[0].Proxy
	}
	intelUsed, _ := s.intelUsageToday(context.Background())
	concOn, concLimit := s.m.ConcurrencyLimit()
	if concLimit == 0 {
		concLimit = defaultConcurrencyLimit // 关闭时也回显一个合理默认值给 UI
	}
	proxyCfg := s.m.ProxyPoolConfig()
	proxyStatus := redactProxyStatus(s.m.ProxyStatus())
	clashCfg := s.m.ClashEgressConfig()
	oastNuclei := "oast.fun"
	if v, ok, err := s.m.pg.GetSetting(settingOASTNucleiServer); err == nil && ok && strings.TrimSpace(v) != "" {
		oastNuclei = strings.TrimSpace(v)
	}
	oastSubdomain, oastExpUnix, _ := agent.OASTParseToken(oastToken)
	oastExpiresAt := ""
	if oastExpUnix > 0 {
		oastExpiresAt = time.Unix(oastExpUnix, 0).UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"traffic_capture":                  s.m.TrafficEnabled(),
		"agent_traffic_binding":            s.m.pg.GetBool(settingAgentTrafficBinding, false),
		"agent_loot_exec":                  s.m.pg.GetBool(settingLootExec, false),
		"oast_enabled":                     s.m.pg.GetBool(settingOASTEnabled, false),
		"oast_token_set":                   strings.TrimSpace(oastToken) != "", // 只回"是否已配"，绝不回显 token
		"oast_subdomain":                   oastSubdomain,                      // 从 JWT 解码出的非敏感回调子域（不含 token）
		"oast_token_expires_at":            oastExpiresAt,                      // 从 JWT 解码出的过期时间（RFC3339）
		"oast_domain":                      oastDomain,
		"oast_nuclei_server":               oastNuclei,
		"opsec_noise_level":                noiseLevel(s.m.pg),
		"finding_evidence_verify":          evidenceVerifySetting(s.m.pg).String(),
		"agent_auto_retest":                s.m.pg.GetBool(settingAutoRetest, false),
		"playbook_auto_validation_enabled": s.m.pg.GetBool(settingPlaybookAutoValidation, false),
		"task_token_budget":                s.taskTokenBudget(),
		"task_token_budget_pause":          s.m.pg.GetBool(settingTokenBudgetPause, false),
		"llm_monthly_budget_usd":           func() float64 { b, _ := llmBudgetSettings(s.m.pg); return b }(),
		"llm_budget_alert_pct":             func() int { _, a := llmBudgetSettings(s.m.pg); return a }(),
		"planner_bounded_view":             s.plannerBoundedView(),
		// 压缩摘要独立模型（0 = 跟随任务链/角色绑定）。
		"compactor_llm_profile_id": s.compactorLLMProfileID(),
		// 异步快模型观察者 Projector（复用 compactor_llm_profile_id，默认关；0-Token 确定性 Observer 常开）。
		"observer_projector_llm_enabled": s.observerProjectorLLMEnabled(),
		// 漏洞复测三要素独立证伪门禁（warn=默认告警，block=缺项拦截）。
		"retest_triad_gate_mode": func() string {
			if s.retestTriadBlockEnabled() {
				return "block"
			}
			return "warn"
		}(),
		// 敌对目标/反制陷阱自动冻结（默认 false：仅实时广播兄弟 Worker 与落黑板；开启后自动暂停任务）。
		"hostile_target_auto_freeze": s.m.pg.GetBool(settingHostileTargetAutoFreeze, false),
		// 客观停滞自动止损（默认 false：仅写带前提的 Dead-End 与分叉建议，不强杀 Worker；开启后在多次纠偏零进展且无在跑长任务时自动止损）。
		"stagnation_auto_conclude": s.m.pg.GetBool(settingStagnationAutoConclude, false),
		// Planner 长期零高价值产出自动无损清空旧热上下文（默认 true：仅在连续 ≥12 轮零高价值产出且有停滞路线/目标缺口时于全量对账边界无损解锚，保留黑板事实、待办与在跑意图）。
		"planner_auto_context_reset": s.plannerAutoContextResetEnabled(),
		// 新 high/critical finding 后提示 planner 评估下一跳（非强制意图）。
		"attack_chain_continuation": s.m.pg.GetBool(settingAttackChainContinuation, true),
		// 对已确认但无详细报告的 finding 触发 reporter 补写（默认关）。
		"empty_report_patrol": s.m.pg.GetBool(settingEmptyReportPatrol, false),
		// 凭据明文保真（默认开）：节点接口与战果台账直接带 secret。
		"credential_plaintext_fidelity": s.m.pg.GetBool(settingCredentialPlaintext, true),
		"llm_record":                    s.m.LLMRecordEnabled(), "llm_record_mode": s.m.LLMRecordMode(),
		"web_search_enabled":     on,
		"web_search_backend":     backend,
		"brave_key_set":          strings.TrimSpace(braveKey) != "",
		"tavily_key_set":         strings.TrimSpace(tavilyKey) != "",
		"web_search_proxy":       proxy, // 独立出口代理(http/https/socks5)，空=直连
		"web_search_searxng_url": s.m.SearxngURL(),
		"web_search_proxy_mode":  s.m.webSearchProxyMode(),
		"web_search_stats":       agent.GetWebSearchStats(),
		"global_proxy":           s.m.GlobalProxy(), // 兼容旧字段：代理池第一项（空=未配置）
		// 代理池：每行一个候选；健康检查与切换运行时生效。proxy_blocked=true 表示
		// 全部候选都不可用、出口已阻断（**不会直连**）。
		"global_proxy_pool":             strings.Join(proxyCfg.Candidates, "\n"),
		"proxy_health_url":              proxyCfg.HealthURL,
		"proxy_health_timeout_seconds":  int(proxyCfg.Timeout.Seconds()),
		"proxy_health_interval_seconds": int(proxyCfg.Interval.Seconds()),
		"proxy_fail_threshold":          proxyCfg.FailThreshold,
		"proxy_switch_cooldown_seconds": int(proxyCfg.Cooldown.Seconds()),
		"proxy_strategy":                string(proxyCfg.Strategy),
		"proxy_active":                  proxyStatus.Active,
		"proxy_blocked":                 proxyStatus.Blocked,
		"proxy_pinned":                  proxyStatus.Pinned,
		"proxy_probing":                 proxyStatus.Probing,
		"proxy_status":                  proxyStatus.Candidates,
		"proxy_egress_ip_url":           s.m.EgressIPURL(),
		// Clash 出口切换：secret 只回 *_set 布尔，绝不回显。
		"clash_api_url":                 clashCfg.APIURL,
		"clash_api_secret_set":          clashCfg.Secret != "",
		"clash_proxy_group":             clashCfg.Group,
		"clash_proxy_groups":            strings.Join(clashCfg.Groups, "\n"),
		"clash_task_endpoints":          formatClashEndpoints(clashCfg.Endpoints),
		"clash_auto_rotate":             clashCfg.Auto,
		"clash_rotate_cooldown_seconds": int(clashCfg.Cooldown.Seconds()),
		"clash_status":                  s.m.ClashEgressStatus(),
		"python_interpreter":            strings.TrimSpace(pyStored), // 用户/自动设的值(空=用运行时检测)
		"log_level":                     LogLevelName(),
		"workers":                       s.m.Workers(), // 并发工作 agent 数(默认3)；对之后启动的任务生效
		"task_concurrency_enabled":      concOn,        // 任务并发上限开关(默认关)
		"task_concurrency_limit":        concLimit,     // 同时运行任务上限(开启后默认5)
		// LLM 轮询(故障转移)。默认关；开启后走全局激活配置的 agent 在当前配置不可用时
		// 自动切到下一个配置。bind_fallback 仅在轮询开启时有意义(默认关)。
		"llm_pool_enabled":       s.m.LLMPoolEnabled(),
		"llm_pool_bind_fallback": s.m.LLMPoolBindFallback(),
		// 操作约束注入范围(默认都开):把本任务的 allow/deny 约束拼进对应 agent 的系统提示。
		"constraints_inject_planner": s.constraintInjectPlanner(),
		"constraints_inject_worker":  s.constraintInjectWorker(),
		// 实验功能:noa 模型驱动上下文压缩(默认关)。开启后平台接入的四类 agent 由 noa
		// 接管上下文压缩,取代内置 compaction;每 run 读一次,对之后启动的 run 生效。
		"noa_compaction": s.m.NoaCompactionEnabled(),
		// 授权范围（RoE）：空间门模式 + 作业时间窗（空 = 不限时）。
		// 模式回的是**生效值**（env 覆盖优先于 setting），并单独给一个 env 标志——页面据此提示
		// 「环境变量把它压住了」，否则用户改了没反应会莫名其妙。
		"intercept_scope_mode":     s.m.interceptor.ScopeMode(),
		"intercept_scope_mode_env": strings.TrimSpace(os.Getenv("BLADE_SCOPE_ENFORCEMENT")) != "",
		"intercept_scope_hours":    scopeHoursSetting(s.m.pg),
		"intercept_scope_hours_tz": scopeHoursTZSetting(s.m.pg),
		// 服务器本地时间与窗口时区（页面据此提示偏差，不必让用户自己去对时）。
		"server_local_time": time.Now().Format("2006-01-02 15:04:05 MST"),
		"server_local_zone": time.Local.String(),
		// P41 面向目标的产物语言：回**生效值**（缺省即 zh），页面据此显示当前档位。
		"artifact_language": artifactLanguageSetting(s.m.pg),
		// P43 凭据尝试预算：回**生效值**（缺省 3 / ask），页面据此显示当前档位。
		"credential_attempt_budget":        s.m.interceptor.CredentialBudget(),
		"credential_attempt_budget_action": s.m.interceptor.CredentialBudgetAction(),
		"site_name":                        siteNameSetting(s.m.pg),
		"chat_auto_title":                  s.m.pg.GetBool(settingChatAutoTitle, false),
		"cors_allowed_origins":             corsAllowedOriginsSetting(s.m.pg),
		// P14 领域压缩模板：只读回显 DB 覆盖（空 = 内置模板）。设置页不暴露编辑框，
		// 写入走 API/DB；在 settings_contract_test.go 的 settingsReadOnly 里登记了理由。
		"compaction_prompt": compactionPromptSetting(s.m.pg),
		// 漏洞 IM 推送的全局项。渠道本身是独立资源，走 /api/notify/* 管理；
		// 这里只放「作用于全部渠道」的三项。
		// P21 情报源：key 与 web search 同款——只回"是否已配"，绝不回显明文。
		"fofa_key_set":      intelKeySet || strings.TrimSpace(intelKey) != "",
		"update_token_set":  strings.TrimSpace(updateToken) != "", // 自更新 token：只回布尔
		"fofa_accounts":     intelAccountsView,
		"fofa_email":        intelEmail,
		"fofa_base_url":     intelBaseURL,
		"fofa_proxy":        intelProxy,
		"quake_key_set":     strings.TrimSpace(quakeKey) != "",
		"quake_base_url":    quakeBaseURL,
		"quake_proxy":       quakeProxy,
		"hunter_key_set":    strings.TrimSpace(hunterKey) != "",
		"hunter_base_url":   hunterBaseURL,
		"hunter_proxy":      hunterProxy,
		"shodan_key_set":    strings.TrimSpace(shodanKey) != "",
		"shodan_base_url":   shodanBaseURL,
		"shodan_proxy":      shodanProxy,
		"crtsh_base_url":    crtshBaseURL,
		"crtsh_proxy":       crtshProxy,
		"intel_providers":   s.intelProvidersView(),
		"intel_daily_quota": s.intelDailyQuota(),
		"intel_used_today":  intelUsed,
		// P28 存储清理：每个分类的保留天数（0 = 不清理；默认全 0，装上什么都不动）。
		"storage_retention_tasks_days":       s.storageRetentionDays(settingStorageRetentionTasks),
		"storage_retention_sessions_days":    s.storageRetentionDays(settingStorageRetentionSessions),
		"storage_retention_drafts_days":      s.storageRetentionDays(settingStorageRetentionDrafts),
		"storage_retention_transcripts_days": s.storageRetentionDays(settingStorageRetentionTranscript),
		"storage_retention_noa_days":         s.storageRetentionDays(settingStorageRetentionNoa),
		"storage_retention_binary_days":      s.storageRetentionDays(settingStorageRetentionBinary),
		// 数据库侧同一套保留契约。前三个是 always-on 写的表（无限增长主力）。
		"storage_retention_llm_usage_days":              s.storageRetentionDays(settingRetentionLLMUsage),
		"storage_retention_activity_days":               s.storageRetentionDays(settingRetentionActivity),
		"storage_retention_server_logs_days":            s.storageRetentionDays(settingRetentionServerLogs),
		"storage_retention_llm_record_bodies_days":      s.storageRetentionDays(settingRetentionLLMRecordBodys),
		"storage_retention_llm_records_days":            s.storageRetentionDays(settingRetentionLLMRecords),
		"storage_retention_tool_executions_days":        s.storageRetentionDays(settingRetentionToolExecutions),
		"storage_retention_credential_attempts_days":    s.storageRetentionDays(settingRetentionCredentialAttempts),
		"storage_retention_notify_events_days":          s.storageRetentionDays(settingRetentionNotifyEvents),
		"storage_retention_conversation_activity_days":  s.storageRetentionDays(settingRetentionConvActivity),
		"storage_retention_intercept_pending_days":      s.storageRetentionDays(settingRetentionInterceptPending),
		"storage_retention_audit_events_days":           s.storageRetentionDays(settingRetentionAuditEvents),
		"storage_retention_blackboard_events_days":      s.storageRetentionDays(settingRetentionBlackboardEvents),
		"storage_retention_blackboard_operations_days":  s.storageRetentionDays(settingRetentionBlackboardOps),
		"storage_retention_task_timeout_events_days":    s.storageRetentionDays(settingRetentionTaskTimeouts),
		"storage_retention_aggregate_requests_days":     s.storageRetentionDays(settingRetentionAggregateRequests),
		"storage_retention_side_question_sessions_days": s.storageRetentionDays(settingRetentionSideQuestions),
		"storage_retention_content_artifacts_days":      s.storageRetentionDays(settingRetentionContentArtifacts),
		"storage_retention_traffic_days":                s.storageRetentionDays(settingRetentionTraffic),
		// P24 长任务执行的资源限额（0 = 该轴不限）与外部 MCP 的并发/熔断。
		"exec_cpu_seconds":              execLimitsFromSettings(s.m.pg).CPUSeconds,
		"exec_memory_mb":                execLimitsFromSettings(s.m.pg).MemoryMB,
		"exec_max_procs":                execLimitsFromSettings(s.m.pg).MaxProcs,
		"exec_max_active":               execMaxActiveSetting(s.m.pg),
		"exec_max_age_minutes":          execMaxAgeMinutes(s.m.pg),
		"mcp_max_concurrent_per_server": s.mcpGuardSetting(settingMCPMaxConcurrent, defaultMCPMaxConcurrent),
		"mcp_breaker_threshold":         s.mcpGuardSetting(settingMCPBreakerFails, defaultMCPBreakerFails),
		"mcp_breaker_cooldown_sec":      s.mcpGuardSetting(settingMCPBreakerCooldown, defaultMCPBreakerCooldown),
		"notify_enabled":                s.m.pg.GetBool(settingNotifyEnabled, true),
		"notify_public_base_url":        notifyPublicBaseURL(s.m.pg),
		"notify_digest_interval_min":    notifyDigestIntervalMin(s.m.pg),
	}
}

// notifyPublicBaseURL 读推送回链用的外部地址。
func notifyPublicBaseURL(pg *db.DB) string {
	v, _, _ := pg.GetSetting(settingNotifyPublicBaseURL)
	return v
}

// notifyDigestIntervalMin 读汇总周期（分钟），非法或未配置时回落到默认值。
// 回显默认值而不是空串，UI 才能把当前生效值填进输入框。
func notifyDigestIntervalMin(pg *db.DB) int {
	v, ok, _ := pg.GetSetting(settingNotifyDigestMinutes)
	if !ok {
		return notifyDefaultDigestMinutes
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return notifyDefaultDigestMinutes
	}
	return n
}

// pgDetectPython re-runs interpreter detection, stores + returns it.
func (s *Server) pgDetectPython(w http.ResponseWriter, r *http.Request) {
	p := detectPython()
	if p == "" {
		writeErr(w, 404, "未检测到 python(python3/python 均不在 PATH)")
		return
	}
	if err := s.m.pg.SetSetting(settingPythonInterp, p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"python_interpreter": p})
}

// putSettings applies a settings change. Toggling traffic_capture rebuilds the
// agents (applyLLM) so the new proxy/traffic-tools/prompt state takes hold — when
// off, agents get no proxy config, no traffic tools, and no proxy prompt content.

// settingsRequest 是设置保存请求体。提取为具名类型，让「先全量校验、再写库/应用」
// 两阶段处理能共用同一份字段定义（见 settings_validate.go）。
type settingsRequest struct {
	TrafficCapture          *bool    `json:"traffic_capture"`
	AgentTrafficBinding     *bool    `json:"agent_traffic_binding"`
	LootExec                *bool    `json:"agent_loot_exec"`
	OastEnabled             *bool    `json:"oast_enabled"`
	OastToken               *string  `json:"oast_token"` // 只写：空串 = 清除
	OastDomain              *string  `json:"oast_domain"`
	OastNucleiServer        *string  `json:"oast_nuclei_server"`
	OpsecNoise              *string  `json:"opsec_noise_level"`
	EvidenceVerify          *string  `json:"finding_evidence_verify"`
	AgentAutoRetest         *bool    `json:"agent_auto_retest"`
	PlaybookAutoValidation  *bool    `json:"playbook_auto_validation_enabled"`
	TaskTokenBudget         *int64   `json:"task_token_budget"`
	TaskTokenBudgetPause    *bool    `json:"task_token_budget_pause"`
	LLMMonthlyBudgetUSD     *float64 `json:"llm_monthly_budget_usd"`   // 0 = 不设预算
	LLMBudgetAlertPct       *int     `json:"llm_budget_alert_pct"`     // 超预算告警阈值（1–100）
	PlannerBoundedView      *bool    `json:"planner_bounded_view"`     // 默认态势是否裁剪为有界视图
	CompactorLLMProfileID   *int64   `json:"compactor_llm_profile_id"` // 0 = 跟随任务链
	AttackChainContinuation *bool    `json:"attack_chain_continuation"`
	EmptyReportPatrol       *bool    `json:"empty_report_patrol"`
	CredentialPlaintext     *bool    `json:"credential_plaintext_fidelity"`
	LLMRecordMode           *string  `json:"llm_record_mode"`
	LLMRecord               *bool    `json:"llm_record"` // LLM 录制开关（默认关）；即时生效，无需重建 agent
	// Web search. WebSearchEnabled/Backend toggle the tool + backend; BraveKey/TavilyKey
	// are optional — omit (null) to leave a stored key untouched, send "" to clear.
	WebSearchEnabled    *bool   `json:"web_search_enabled"`
	WebSearchBackend    *string `json:"web_search_backend"`
	BraveKey            *string `json:"brave_search_api_key"`
	TavilyKey           *string `json:"tavily_search_api_key"`
	WebSearchProxy      *string `json:"web_search_proxy"`       // 独立出口代理(http/https/socks5)；null=不改，""=清空
	SearxngURL          *string `json:"web_search_searxng_url"` // 自建 SearXNG URL；null=不改，""=清空
	GlobalProxy         *string `json:"global_proxy"`           // 兼容旧字段：单代理；null=不改，""=清空(直连)
	GlobalProxyPool     *string `json:"global_proxy_pool"`      // 代理池（每行一个）；null=不改，""=清空
	ProxyHealthURL      *string `json:"proxy_health_url"`
	ProxyHealthTimeout  *int    `json:"proxy_health_timeout_seconds"`
	ProxyHealthInterval *int    `json:"proxy_health_interval_seconds"`
	ProxyFailThreshold  *int    `json:"proxy_fail_threshold"`
	ProxySwitchCooldown *int    `json:"proxy_switch_cooldown_seconds"`
	ProxyStrategy       *string `json:"proxy_strategy"`
	ProxyEgressIPURL    *string `json:"proxy_egress_ip_url"`
	// Clash 出口切换：URL/组/自动/冷却；secret 只写不回显（null=不改，""=清空）。
	ClashAPIURL         *string `json:"clash_api_url"`
	ClashAPISecret      *string `json:"clash_api_secret"`
	ClashProxyGroup     *string `json:"clash_proxy_group"`
	ClashProxyGroups    *string `json:"clash_proxy_groups"`
	ClashTaskEndpoints  *string `json:"clash_task_endpoints"`
	ClashAutoRotate     *bool   `json:"clash_auto_rotate"`
	ClashRotateCooldown *int    `json:"clash_rotate_cooldown_seconds"`
	PythonInterp        *string `json:"python_interpreter"` // 自定义脚本工具的 python 解释器路径
	LogLevel            *string `json:"log_level"`          // debug|info|warn|error；热切换
	Workers             *int    `json:"workers"`            // 并发工作 agent 数(>0)；对之后启动的任务生效
	// 任务并发上限:同时「运行中」的任务数上限。关闭=不限;开启后新建任务超限则排队,有空位自动启动。
	ConcurrencyEnabled *bool `json:"task_concurrency_enabled"`
	ConcurrencyLimit   *int  `json:"task_concurrency_limit"`
	// LLM 轮询(故障转移)开关 + 「绑定配置失败也兜底回轮询链」开关。两者都需要
	// 重建 provider 链才生效，走下面的 changed → applyLLM 路径。
	LLMPoolEnabled      *bool `json:"llm_pool_enabled"`
	LLMPoolBindFallback *bool `json:"llm_pool_bind_fallback"`
	// 操作约束注入范围开关(默认都开);即时生效(planner/worker 每轮读),无需重建 agent。
	ConstraintsInjectPlanner *bool `json:"constraints_inject_planner"`
	ConstraintsInjectWorker  *bool `json:"constraints_inject_worker"`
	// 授权范围（RoE）两个设置：空间门模式 + 作业时间窗。空串 hours = 不限时。
	// 拦截层每调用现读，即时生效。
	ScopeMode  *string `json:"intercept_scope_mode"`
	ScopeHours *string `json:"intercept_scope_hours"`
	// ScopeHoursTZ 是作业时间窗的时区（IANA 名；空 = 跟随本机）。写错直接 400——
	// 判定口径不明确时宁可拒绝保存，也不要让窗口悄悄按另一个时区生效。
	ScopeHoursTZ *string `json:"intercept_scope_hours_tz"`
	// P41 面向目标的产物语言（zh 默认不约束 / en 一律 ASCII 英文）。"" = 回到默认。
	// agent 侧每 run 现读，改完即时生效。与界面语言无关。
	ArtifactLanguage *string `json:"artifact_language"`
	// P43 凭据尝试预算：窗口内对同一 (目标, 账号) 允许的尝试次数（0 = 不限），
	// 以及超预算后的裁决（allow|ask|deny）。拦截层每调用现读，即时生效。
	CredentialBudget       *int    `json:"credential_attempt_budget"`
	CredentialBudgetAction *string `json:"credential_attempt_budget_action"`
	// P42 界面显示名（空 = 内置 BLADE）。只影响运行时标题；静态 HTML 的 title 是构建期常量。
	SiteName *string `json:"site_name"`
	// ChatAutoTitle 新会话自动标题（默认关）。异步生成，失败静默。
	ChatAutoTitle *bool `json:"chat_auto_title"`
	// P42 允许跨源访问 API 的来源白名单（逗号分隔；空 = 不发 CORS 头）。
	CORSAllowedOrigins *string `json:"cors_allowed_origins"`
	// 实验功能:noa 上下文压缩开关(默认关);每 run 读,对之后启动的 run 生效,无需重建 agent。
	NoaCompaction *bool `json:"noa_compaction"`
	// 漏洞 IM 推送的全局项。三者都由投递引擎每轮读一次，改完即时生效，
	// 不需要重建 agent 或重启。
	NotifyEnabled    *bool   `json:"notify_enabled"`
	NotifyBaseURL    *string `json:"notify_public_base_url"`
	NotifyDigestMins *int    `json:"notify_digest_interval_min"`
	// P21 情报源。key：null=不改、""=清空；base_url/proxy 同理；quota：0=不限。
	FOFAKey     *string `json:"fofa_key"`
	UpdateToken *string `json:"update_github_token"` // 自更新 token（只存不回显）
	FOFAEmail   *string `json:"fofa_email"`
	FOFABaseURL *string `json:"fofa_base_url"`
	FOFAProxy   *string `json:"fofa_proxy"`
	// FOFAAccounts 是多账号配置（优先于 legacy 单账号字段）；key 留空=沿用同 id 已存 key。
	FOFAAccounts    *[]fofaAccountInput `json:"fofa_accounts"`
	QuakeKey        *string             `json:"quake_key"`
	QuakeBaseURL    *string             `json:"quake_base_url"`
	QuakeProxy      *string             `json:"quake_proxy"`
	HunterKey       *string             `json:"hunter_key"`
	HunterBaseURL   *string             `json:"hunter_base_url"`
	HunterProxy     *string             `json:"hunter_proxy"`
	ShodanKey       *string             `json:"shodan_key"`
	ShodanBaseURL   *string             `json:"shodan_base_url"`
	ShodanProxy     *string             `json:"shodan_proxy"`
	CrtshBaseURL    *string             `json:"crtsh_base_url"`
	CrtshProxy      *string             `json:"crtsh_proxy"`
	IntelDailyQuota *int                `json:"intel_daily_quota"`
	// P24：执行资源限额（0 = 该轴不限）与外部 MCP 守卫（并发上限/熔断阈值/冷却秒）。
	ExecCPUSeconds *int `json:"exec_cpu_seconds"`
	// P28 存储清理保留天数（0 = 不清理）。
	StorageRetentionTasks      *int `json:"storage_retention_tasks_days"`
	StorageRetentionSessions   *int `json:"storage_retention_sessions_days"`
	StorageRetentionDrafts     *int `json:"storage_retention_drafts_days"`
	StorageRetentionTranscript *int `json:"storage_retention_transcripts_days"`
	StorageRetentionNoa        *int `json:"storage_retention_noa_days"`
	StorageRetentionBinary     *int `json:"storage_retention_binary_days"`
	// 数据库侧保留天数（同一套 0 = 不清理）。改完由后台清理器按日生效。
	RetentionLLMUsage        *int    `json:"storage_retention_llm_usage_days"`
	RetentionActivity        *int    `json:"storage_retention_activity_days"`
	RetentionServerLogs      *int    `json:"storage_retention_server_logs_days"`
	RetentionLLMRecordBodys  *int    `json:"storage_retention_llm_record_bodies_days"`
	RetentionLLMRecords      *int    `json:"storage_retention_llm_records_days"`
	RetentionTraffic         *int    `json:"storage_retention_traffic_days"`
	RetentionToolExecs       *int    `json:"storage_retention_tool_executions_days"`
	RetentionCredAttempts    *int    `json:"storage_retention_credential_attempts_days"`
	RetentionNotifyEvents    *int    `json:"storage_retention_notify_events_days"`
	RetentionConvActivity    *int    `json:"storage_retention_conversation_activity_days"`
	RetentionInterceptPend   *int    `json:"storage_retention_intercept_pending_days"`
	RetentionAuditEvents     *int    `json:"storage_retention_audit_events_days"`
	RetentionBBEventDays     *int    `json:"storage_retention_blackboard_events_days"`
	RetentionBBOpsDays       *int    `json:"storage_retention_blackboard_operations_days"`
	RetentionTaskTimeoutDay  *int    `json:"storage_retention_task_timeout_events_days"`
	RetentionAggReqDays      *int    `json:"storage_retention_aggregate_requests_days"`
	RetentionSideQuestions   *int    `json:"storage_retention_side_question_sessions_days"`
	RetentionContentArtifact *int    `json:"storage_retention_content_artifacts_days"`
	ExecMemoryMB             *int    `json:"exec_memory_mb"`
	ExecMaxProcs             *int    `json:"exec_max_procs"`
	ExecMaxActive            *int    `json:"exec_max_active"`
	ExecMaxAge               *int    `json:"exec_max_age_minutes"`
	MCPMaxConcurrent         *int    `json:"mcp_max_concurrent_per_server"`
	MCPBreakerFails          *int    `json:"mcp_breaker_threshold"`
	MCPBreakerCooldown       *int    `json:"mcp_breaker_cooldown_sec"`
	ObserverProjectorLLM     *bool   `json:"observer_projector_llm_enabled"`
	RetestTriadGateMode      *string `json:"retest_triad_gate_mode"`
	HostileTargetAutoFreeze  *bool   `json:"hostile_target_auto_freeze"`
	StagnationAutoConclude   *bool   `json:"stagnation_auto_conclude"`
	PlannerAutoContextReset  *bool   `json:"planner_auto_context_reset"`
}

func (s *Server) plannerAutoContextResetEnabled() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return true
	}
	return s.m.pg.GetBool(settingPlannerAutoContextReset, true)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req settingsRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 全量校验必须在任何写库/运行态动作之前：后字段非法不能留下"改了一半"的状态。
	if err := s.validateSettingsRequest(req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 纯 DB 键先收集，最后一次性事务提交；运行态应用（带内存字段的 setter 与
	// applyLLM）在提交之后执行——提交失败则一条都不写，应用失败则明确告知
	// 「设置已保存，运行态未生效」。
	pending := map[string]string{}
	applyErr := func(err error) {
		writeErr(w, 500, "设置已保存，但运行态应用失败（部分新配置尚未生效）："+err.Error())
	}
	var runtimeApplies []func() error
	corsDirty := false
	// 授权范围（RoE）：空间门（目标在不在 task_scope 内，模式 off|ask|deny）与时间门
	// （作业时间窗）。两个都由拦截层**每调用现读 setting**，所以改完即时生效，不需要重建 agent
	// ——因此刻意不进下面的 changed 分支。
	if req.ScopeMode != nil {
		v := strings.TrimSpace(*req.ScopeMode)
		if v != "off" && v != "ask" && v != "deny" {
			writeErr(w, 400, "授权范围模式必须是 off / ask / deny")
			return
		}
		pending[intercept.SettingScopeMode] = v
	}
	if req.ScopeHours != nil {
		// 落库前挡住格式错误：存进去一条解析不了的窗口，之后**每一次**工具调用都会落到人工确认上
		// （CheckScope 对无法解析的窗口如实 ask），而用户多半要等任务跑不动了才发现。
		v := strings.TrimSpace(*req.ScopeHours)
		if err := intercept.ValidateScopeHours(v); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		pending[intercept.SettingScopeHours] = v
	}
	if req.ScopeHoursTZ != nil {
		v := strings.TrimSpace(*req.ScopeHoursTZ)
		if err := intercept.ValidateScopeHoursTZ(v); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		pending[intercept.SettingScopeHoursTZ] = v
	}
	if req.ArtifactLanguage != nil {
		// 取值当场校验：写进一个不认识的档，agent 侧会当成"不约束"静默放行——那正是
		// 本仓一路在防的静默降级。空串 = 回到默认（zh）。
		v := strings.TrimSpace(*req.ArtifactLanguage)
		if v == "" {
			v = agent.ArtifactLangZh
		}
		if v != agent.ArtifactLangZh && v != agent.ArtifactLangEn {
			writeErr(w, 400, "产物语言必须是 zh / en（zh = 不约束，en = 面向目标的产物一律英文）")
			return
		}
		pending[settingArtifactLanguage] = v
	}
	if req.CredentialBudget != nil {
		// 负数没有意义：0 已经是"不限"了，-1 只会让判定侧多一种要解释的状态。
		v := *req.CredentialBudget
		if v < 0 || v > 1000 {
			writeErr(w, 400, "凭据尝试预算必须是 0–1000（0 = 不限）")
			return
		}
		pending[intercept.SettingCredentialBudget] = strconv.Itoa(v)
	}
	if req.CredentialBudgetAction != nil {
		// 同产物语言：写进一个不认识的档，判定侧会退回默认（ask）——那是静默降级，当场拒掉。
		v := strings.TrimSpace(*req.CredentialBudgetAction)
		switch v {
		case "allow", "ask", "deny":
		default:
			writeErr(w, 400, "超预算处置必须是 allow / ask / deny")
			return
		}
		pending[intercept.SettingCredentialBudgetAction] = v
	}
	if req.CORSAllowedOrigins != nil {
		v := strings.TrimSpace(*req.CORSAllowedOrigins)
		if utf8.RuneCountInString(v) > 500 {
			writeErr(w, 400, "CORS 来源列表过长（最多 500 字）")
			return
		}
		pending[settingCORSAllowedOrigins] = v
		corsDirty = true // 提交后失效缓存，改完即时生效
	}
	if req.ChatAutoTitle != nil {
		pending[settingChatAutoTitle] = strconv.FormatBool(*req.ChatAutoTitle)
	}
	if req.SiteName != nil {
		v := strings.TrimSpace(*req.SiteName)
		if utf8.RuneCountInString(v) > 60 {
			writeErr(w, 400, "显示名过长（最多 60 字）")
			return
		}
		pending[settingSiteName] = v
	}
	if req.ConstraintsInjectPlanner != nil {
		pending[settingConstraintsInjectPlanner] = strconv.FormatBool(*req.ConstraintsInjectPlanner)
	}
	if req.ConstraintsInjectWorker != nil {
		pending[settingConstraintsInjectWorker] = strconv.FormatBool(*req.ConstraintsInjectWorker)
	}
	if req.NoaCompaction != nil {
		// 每 run 读的解析器,切换对之后启动的 run 生效,无需 applyLLM 重建。
		pending[settingNoaCompaction] = strconv.FormatBool(*req.NoaCompaction)
	}
	// 推送全局项:投递引擎每轮重新读取,所以即时生效、无需重启。
	if req.NotifyEnabled != nil {
		pending[settingNotifyEnabled] = strconv.FormatBool(*req.NotifyEnabled)
	}
	if req.NotifyBaseURL != nil {
		// 统一裁掉尾部斜杠:回链拼接用的是 fmt.Sprintf("%s/function/..."),
		// 留着尾部斜杠会产出 "//function/..." 这种双斜杠路径。
		base := trimTrailingSlash(strings.TrimSpace(*req.NotifyBaseURL))
		if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			writeErr(w, 400, "回链地址需以 http:// 或 https:// 开头")
			return
		}
		pending[settingNotifyPublicBaseURL] = base
	}
	if req.NotifyDigestMins != nil {
		// 下限 1 分钟:更短的周期等于实时推送,那样应该直接把渠道改成 realtime 模式。
		if *req.NotifyDigestMins < 1 || *req.NotifyDigestMins > 24*60 {
			writeErr(w, 400, "汇总周期需在 1 到 1440 分钟之间")
			return
		}
		pending[settingNotifyDigestMinutes] = strconv.Itoa(*req.NotifyDigestMins)
	}
	// P21 情报源：都是"每调用现读"的键，保存即生效，无需重建 agent。
	// 多账号（fofa_accounts）优先：保存账号列表时清空 legacy 单账号字段，避免两套配置并存。
	if req.FOFAAccounts != nil {
		accounts, err := s.resolveFofaAccountsInput(*req.FOFAAccounts)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		raw, err := json.Marshal(accounts)
		if err != nil {
			writeErr(w, 400, "FOFA 账号序列化失败："+err.Error())
			return
		}
		pending[settingIntelAccounts] = string(raw)
		pending[settingIntelKey] = ""
		pending[settingIntelEmail] = ""
		pending[settingIntelBaseURL] = ""
		pending[settingIntelProxy] = ""
		runtimeApplies = append(runtimeApplies, func() error {
			s.resetIntelRotation("fofa")
			return nil
		})
	}
	// legacy 单账号字段：null=不改、""=清空；若同时提交 fofa_accounts 则以账号列表为准。
	if req.FOFAAccounts == nil {
		for _, f := range []struct {
			key string
			val *string
		}{
			{settingIntelKey, req.FOFAKey},
			{settingIntelEmail, req.FOFAEmail},
			{settingIntelBaseURL, req.FOFABaseURL},
			{settingIntelProxy, req.FOFAProxy},
		} {
			if f.val == nil {
				continue
			}
			pending[f.key] = strings.TrimSpace(*f.val)
		}
	}
	for _, f := range []struct {
		key     string
		val     *string
		isURL   bool
		isProxy bool
	}{
		{settingQuakeKey, req.QuakeKey, false, false},
		{settingQuakeBaseURL, req.QuakeBaseURL, true, false},
		{settingQuakeProxy, req.QuakeProxy, false, true},
		{settingHunterKey, req.HunterKey, false, false},
		{settingHunterBaseURL, req.HunterBaseURL, true, false},
		{settingHunterProxy, req.HunterProxy, false, true},
		{settingShodanKey, req.ShodanKey, false, false},
		{settingShodanBaseURL, req.ShodanBaseURL, true, false},
		{settingShodanProxy, req.ShodanProxy, false, true},
		{settingCrtshBaseURL, req.CrtshBaseURL, true, false},
		{settingCrtshProxy, req.CrtshProxy, false, true},
	} {
		if f.val == nil {
			continue
		}
		v := strings.TrimSpace(*f.val)
		if f.isURL {
			if err := validateFofaBaseURL(v); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
		}
		if f.isProxy {
			if err := validateFofaProxy(v); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
		}
		pending[f.key] = v
	}
	if req.UpdateToken != nil {
		pending[settingUpdateToken] = strings.TrimSpace(*req.UpdateToken)
	}
	if req.IntelDailyQuota != nil {
		if *req.IntelDailyQuota < 0 || *req.IntelDailyQuota > 100000 {
			writeErr(w, 400, "情报每日上限需在 0（不限）到 100000 之间")
			return
		}
		pending[settingIntelDailyQuota] = strconv.Itoa(*req.IntelDailyQuota)
	}
	// P24 资源限额与 MCP 守卫：都是"每调用现读"的键，保存即对之后提交的执行/调用生效。
	for _, f := range []struct {
		key  string
		val  *int
		max  int
		name string
	}{
		{settingExecCPUSeconds, req.ExecCPUSeconds, 86400, "CPU 限额（秒）"},
		{settingExecMemoryMB, req.ExecMemoryMB, 1048576, "内存限额（MB）"},
		{settingExecMaxProcs, req.ExecMaxProcs, 65536, "进程数限额"},
		{settingExecMaxActive, req.ExecMaxActive, 4096, "同时执行数上限"},
		{settingExecMaxAge, req.ExecMaxAge, 525600, "单条执行最大存活（分钟）"},
		{settingMCPMaxConcurrent, req.MCPMaxConcurrent, 128, "MCP 并发上限"},
		{settingMCPBreakerFails, req.MCPBreakerFails, 1000, "MCP 熔断阈值"},
		{settingMCPBreakerCooldown, req.MCPBreakerCooldown, 86400, "MCP 熔断冷却（秒）"},
		// P28 存储清理：保留天数（0 = 不清理；上限 10 年，防手滑写成天文数字）
		{settingStorageRetentionTasks, req.StorageRetentionTasks, 3650, "任务产物保留天数"},
		{settingStorageRetentionSessions, req.StorageRetentionSessions, 3650, "会话目录保留天数"},
		{settingStorageRetentionDrafts, req.StorageRetentionDrafts, 3650, "草稿保留天数"},
		{settingStorageRetentionTranscript, req.StorageRetentionTranscript, 3650, "转写保留天数"},
		{settingStorageRetentionNoa, req.StorageRetentionNoa, 3650, "noa 压缩归档保留天数"},
		{settingStorageRetentionBinary, req.StorageRetentionBinary, 3650, "更新残留保留天数"},
		// 数据库侧保留天数（同一套 0 = 不清理、上限 10 年）
		{settingRetentionLLMUsage, req.RetentionLLMUsage, 3650, "LLM 用量台账保留天数"},
		{settingRetentionActivity, req.RetentionActivity, 3650, "执行活动流保留天数"},
		{settingRetentionServerLogs, req.RetentionServerLogs, 3650, "后端日志保留天数"},
		{settingRetentionLLMRecordBodys, req.RetentionLLMRecordBodys, 3650, "LLM 录制载荷保留天数"},
		{settingRetentionLLMRecords, req.RetentionLLMRecords, 3650, "LLM 录制整行保留天数"},
		{settingRetentionTraffic, req.RetentionTraffic, 3650, "流量归档保留天数"},
		{settingRetentionToolExecutions, req.RetentionToolExecs, 3650, "长任务台账保留天数"},
		{settingRetentionCredentialAttempts, req.RetentionCredAttempts, 3650, "凭据尝试记录保留天数"},
		{settingRetentionNotifyEvents, req.RetentionNotifyEvents, 3650, "通知事件保留天数"},
		{settingRetentionConvActivity, req.RetentionConvActivity, 3650, "对话活动流保留天数"},
		{settingRetentionInterceptPending, req.RetentionInterceptPend, 3650, "审批记录保留天数"},
		{settingRetentionAuditEvents, req.RetentionAuditEvents, 3650, "审计事件保留天数"},
		{settingRetentionBlackboardEvents, req.RetentionBBEventDays, 3650, "黑板变更事件保留天数"},
		{settingRetentionBlackboardOps, req.RetentionBBOpsDays, 3650, "黑板操作日志保留天数"},
		{settingRetentionTaskTimeouts, req.RetentionTaskTimeoutDay, 3650, "超时状态事件保留天数"},
		{settingRetentionAggregateRequests, req.RetentionAggReqDays, 3650, "汇总幂等回执保留天数"},
		{settingRetentionSideQuestions, req.RetentionSideQuestions, 3650, "旁路问答快照保留天数"},
		{settingRetentionContentArtifacts, req.RetentionContentArtifact, 3650, "内容寻址大输出索引保留天数"},
	} {
		if f.val == nil {
			continue
		}
		if *f.val < 0 || *f.val > f.max {
			writeErr(w, 400, fmt.Sprintf("%s 需在 0（不限）到 %d 之间", f.name, f.max))
			return
		}
		pending[f.key] = strconv.Itoa(*f.val)
	}
	if req.Workers != nil {
		n := *req.Workers
		pending[settingWorkers] = strconv.Itoa(n)
		runtimeApplies = append(runtimeApplies, func() error {
			s.m.setWorkersCache(n)
			return nil
		})
	}
	if req.ConcurrencyEnabled != nil || req.ConcurrencyLimit != nil {
		// 部分 PUT:未给的字段用当前值兜底,避免只改一个把另一个重置。
		curOn, curLimit := s.m.ConcurrencyLimit()
		if curLimit == 0 {
			curLimit = defaultConcurrencyLimit
		}
		on, limit := curOn, curLimit
		if req.ConcurrencyEnabled != nil {
			on = *req.ConcurrencyEnabled
		}
		if req.ConcurrencyLimit != nil {
			limit = *req.ConcurrencyLimit
		}
		pending[settingConcurrencyLimit] = strconv.Itoa(limit)
		pending[settingConcurrencyOn] = strconv.FormatBool(on)
		// 提交后立即协调一次:关闭时放行全部排队,调高上限时补位启动,不必等下一个 tick。
		runtimeApplies = append(runtimeApplies, func() error {
			goSafe("server/reconcile-concurrency", nil, func() { s.reconcileConcurrency() })
			return nil
		})
	}
	if req.PythonInterp != nil {
		p := strings.TrimSpace(*req.PythonInterp)
		if err := validatePythonInterp(p); err != nil {
			writeErr(w, 400, "python_interpreter 不合法："+err.Error())
			return
		}
		pending[settingPythonInterp] = p
	}
	if req.LogLevel != nil {
		level := strings.ToLower(strings.TrimSpace(*req.LogLevel))
		if _, ok := parseLogLevel(level); !ok {
			writeErr(w, 400, "log_level 必须是 debug/info/warn/error 之一")
			return
		}
		pending[settingLogLevel] = level
		runtimeApplies = append(runtimeApplies, func() error {
			SetLogLevel(level)
			return nil
		})
	}
	if req.LLMRecordMode != nil || req.LLMRecord != nil {
		mode := s.m.LLMRecordMode()
		if req.LLMRecordMode != nil {
			mode = *req.LLMRecordMode
		} else if *req.LLMRecord && mode == "off" {
			mode = "full"
		} else if !*req.LLMRecord {
			mode = "off"
		}
		if mode != "off" && mode != "errors" && mode != "full" {
			writeErr(w, 400, "未知正文录制模式")
			return
		}
		pending["llm_record_mode"] = mode
		pending[settingLLMRecord] = strconv.FormatBool(mode != "off")
		runtimeApplies = append(runtimeApplies, func() error {
			s.m.mu.Lock()
			defer s.m.mu.Unlock()
			s.m.llmRecMode = mode
			s.m.llmRecOn = mode != "off"
			return nil
		})
	}
	changed := false
	if req.LLMPoolEnabled != nil {
		pending[settingLLMPoolOn] = strconv.FormatBool(*req.LLMPoolEnabled)
		changed = true // the provider chain itself changes shape → rebuild
	}
	if req.LLMPoolBindFallback != nil {
		pending[settingLLMPoolBindFallback] = strconv.FormatBool(*req.LLMPoolBindFallback)
		changed = true
	}
	if req.LLMPoolEnabled != nil || req.LLMPoolBindFallback != nil {
		// Pinned tasks' planner/worker and per-profile chat agents hold providers
		// built under the OLD switch state — drop them so they pick up the new one.
		// 提交后再清：提交失败时不该先让运行中的 agent 失去旧配置。
		runtimeApplies = append(runtimeApplies, func() error {
			s.invalidateProfileAgents()
			return nil
		})
	}
	if req.AgentAutoRetest != nil {
		pending[settingAutoRetest] = strconv.FormatBool(*req.AgentAutoRetest)
	}
	if req.PlaybookAutoValidation != nil {
		pending[settingPlaybookAutoValidation] = strconv.FormatBool(*req.PlaybookAutoValidation)
	}
	if req.TaskTokenBudget != nil {
		v := *req.TaskTokenBudget
		if v < 0 {
			v = 0
		}
		pending[settingTokenBudget] = strconv.FormatInt(v, 10)
	}
	if req.TaskTokenBudgetPause != nil {
		pending[settingTokenBudgetPause] = strconv.FormatBool(*req.TaskTokenBudgetPause)
	}
	if req.LLMMonthlyBudgetUSD != nil {
		v := *req.LLMMonthlyBudgetUSD
		if v < 0 || v > 1e9 {
			writeErr(w, 400, "LLM 月度预算必须是 0–1e9 的非负数（0 = 不设预算）")
			return
		}
		pending[settingLLMMonthlyBudget] = strconv.FormatFloat(v, 'f', -1, 64)
	}
	if req.LLMBudgetAlertPct != nil {
		v := *req.LLMBudgetAlertPct
		if v < 1 || v > 100 {
			writeErr(w, 400, "预算告警阈值必须在 1–100 之间")
			return
		}
		pending[settingLLMBudgetAlert] = strconv.Itoa(v)
	}
	if req.PlannerBoundedView != nil {
		pending[settingPlannerBoundedView] = strconv.FormatBool(*req.PlannerBoundedView)
	}
	if req.CompactorLLMProfileID != nil {
		v := *req.CompactorLLMProfileID
		if v < 0 {
			v = 0
		}
		pending[settingCompactorLLMProfile] = strconv.FormatInt(v, 10)
		changed = true // cold-node compactor provider is captured in the task bundle
	}
	if req.ObserverProjectorLLM != nil {
		pending[settingObserverProjectorLLM] = strconv.FormatBool(*req.ObserverProjectorLLM)
	}
	if req.RetestTriadGateMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.RetestTriadGateMode))
		if mode != "warn" && mode != "block" {
			writeErr(w, 400, "retest_triad_gate_mode 只能是 warn 或 block")
			return
		}
		pending[settingRetestTriadGateMode] = mode
	}
	if req.HostileTargetAutoFreeze != nil {
		pending[settingHostileTargetAutoFreeze] = strconv.FormatBool(*req.HostileTargetAutoFreeze)
	}
	if req.StagnationAutoConclude != nil {
		pending[settingStagnationAutoConclude] = strconv.FormatBool(*req.StagnationAutoConclude)
	}
	if req.PlannerAutoContextReset != nil {
		pending[settingPlannerAutoContextReset] = strconv.FormatBool(*req.PlannerAutoContextReset)
	}
	if req.AttackChainContinuation != nil {
		pending[settingAttackChainContinuation] = strconv.FormatBool(*req.AttackChainContinuation)
	}
	if req.EmptyReportPatrol != nil {
		pending[settingEmptyReportPatrol] = strconv.FormatBool(*req.EmptyReportPatrol)
	}
	if req.CredentialPlaintext != nil {
		pending[settingCredentialPlaintext] = strconv.FormatBool(*req.CredentialPlaintext)
	}
	if req.AgentTrafficBinding != nil {
		pending[settingAgentTrafficBinding] = strconv.FormatBool(*req.AgentTrafficBinding)
	}
	if req.LootExec != nil {
		pending[settingLootExec] = strconv.FormatBool(*req.LootExec)
	}
	oastChanged := false
	if req.OastEnabled != nil {
		pending[settingOASTEnabled] = strconv.FormatBool(*req.OastEnabled)
		oastChanged = true
	}
	if req.OastToken != nil {
		// 空串 = 清除 token（与其它只写密钥同一口径）。
		pending[settingOASTToken] = strings.TrimSpace(*req.OastToken)
		oastChanged = true
	}
	if req.OpsecNoise != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.OpsecNoise))
		if mode != "normal" && mode != "quiet" {
			writeErr(w, 400, "opsec_noise_level 只能是 normal 或 quiet")
			return
		}
		pending[settingOpsecNoise] = mode
	}
	if req.OastDomain != nil {
		dom := strings.TrimSpace(*req.OastDomain)
		dom = strings.TrimPrefix(strings.TrimPrefix(dom, "https://"), "http://")
		if i := strings.IndexByte(dom, '/'); i >= 0 {
			dom = dom[:i]
		}
		pending[settingOASTDomain] = strings.TrimSuffix(strings.TrimSpace(dom), ".")
		oastChanged = true
	}
	if req.OastNucleiServer != nil {
		pending[settingOASTNucleiServer] = strings.TrimSpace(*req.OastNucleiServer)
	}
	if oastChanged {
		runtimeApplies = append(runtimeApplies, func() error {
			agent.ResetOASTBackoff()
			return nil
		})
		changed = true
	}
	if req.EvidenceVerify != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.EvidenceVerify))
		if mode != "off" && mode != "warn" && mode != "block" {
			writeErr(w, 400, "finding_evidence_verify 只能是 off / warn / block")
			return
		}
		pending[settingEvidenceVerify] = mode
	}
	if req.TrafficCapture != nil {
		on := *req.TrafficCapture
		pending[settingTrafficCapture] = strconv.FormatBool(on)
		runtimeApplies = append(runtimeApplies, func() error { return s.m.SetTrafficEnabled(on) })
		changed = true
	}
	if req.GlobalProxy != nil || req.GlobalProxyPool != nil || req.ProxyHealthURL != nil ||
		req.ProxyHealthTimeout != nil || req.ProxyHealthInterval != nil ||
		req.ProxyFailThreshold != nil || req.ProxySwitchCooldown != nil || req.ProxyStrategy != nil {
		// Fill unspecified fields from current state so a partial PUT (e.g. only
		// changing the health timeout) does not wipe the candidate list.
		cfg := s.m.ProxyPoolConfig()
		switch {
		case req.GlobalProxyPool != nil:
			cfg.Candidates = splitProxyCandidates(*req.GlobalProxyPool)
		case req.GlobalProxy != nil:
			cfg.Candidates = splitProxyCandidates(*req.GlobalProxy)
		}
		if req.ProxyHealthURL != nil {
			cfg.HealthURL = strings.TrimSpace(*req.ProxyHealthURL)
		}
		if req.ProxyHealthTimeout != nil {
			cfg.Timeout = time.Duration(*req.ProxyHealthTimeout) * time.Second
		}
		if req.ProxyHealthInterval != nil {
			cfg.Interval = time.Duration(*req.ProxyHealthInterval) * time.Second
		}
		if req.ProxyFailThreshold != nil {
			cfg.FailThreshold = *req.ProxyFailThreshold
		}
		if req.ProxySwitchCooldown != nil {
			cfg.Cooldown = time.Duration(*req.ProxySwitchCooldown) * time.Second
		}
		if req.ProxyStrategy != nil {
			cfg.Strategy = ProxyStrategy(strings.TrimSpace(*req.ProxyStrategy))
		}
		// Validation failure (bad scheme/host/health URL/strategy) is a client error, not a 500.
		norm, err := NormalizeProxyPoolConfig(cfg)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		primary := ""
		if len(norm.Candidates) > 0 {
			primary = norm.Candidates[0]
		}
		pending[settingGlobalProxyPool] = strings.Join(norm.Candidates, "\n")
		pending[settingGlobalProxy] = primary
		pending[settingProxyHealthURL] = norm.HealthURL
		pending[settingProxyHealthTimeout] = strconv.Itoa(int(norm.Timeout.Seconds()))
		pending[settingProxyHealthInterval] = strconv.Itoa(int(norm.Interval.Seconds()))
		pending[settingProxyFailThreshold] = strconv.Itoa(norm.FailThreshold)
		pending[settingProxySwitchCooldown] = strconv.Itoa(int(norm.Cooldown.Seconds()))
		pending[settingProxyStrategy] = string(norm.Strategy)
		// 仅更新代理池参数不重置或重建 LLM agent（agent/search 运行时通过 ProxySnapshot 与
		// ProxyFunc 动态取值，且 ApplyProxyPoolConfig 支持健康 active 零中断原地热更新）。
		runtimeApplies = append(runtimeApplies, func() error { return s.m.ApplyProxyPoolConfig(norm) })
	}
	if req.ProxyEgressIPURL != nil {
		u, err := normalizeEgressIPURL(*req.ProxyEgressIPURL)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		pending[settingProxyEgressIPURL] = u
	}
	if req.ClashAPIURL != nil || req.ClashAPISecret != nil || req.ClashProxyGroup != nil ||
		req.ClashProxyGroups != nil || req.ClashTaskEndpoints != nil || req.ClashAutoRotate != nil || req.ClashRotateCooldown != nil {
		cfg := s.m.ClashEgressConfig()
		if req.ClashAPIURL != nil {
			u := strings.TrimRight(strings.TrimSpace(*req.ClashAPIURL), "/")
			if u != "" {
				pu, err := url.Parse(u)
				if err != nil || pu.Host == "" || (pu.Scheme != "http" && pu.Scheme != "https") {
					writeErr(w, 400, "Clash 控制器地址必须是 http(s) 绝对地址，例如 http://192.168.10.137:9090")
					return
				}
			}
			cfg.APIURL = u
			pending[settingClashAPIURL] = u
		}
		if req.ClashAPISecret != nil {
			cfg.Secret = strings.TrimSpace(*req.ClashAPISecret) // "" = 清空
			pending[settingClashAPISecret] = cfg.Secret
		}
		if req.ClashProxyGroup != nil {
			cfg.Group = strings.TrimSpace(*req.ClashProxyGroup)
			pending[settingClashProxyGroup] = cfg.Group
		}
		if req.ClashProxyGroups != nil {
			groups := splitProxyCandidates(*req.ClashProxyGroups)
			cfg.Groups = groups
			pending[settingClashProxyGroups] = strings.Join(groups, "\n")
		}
		if req.ClashTaskEndpoints != nil {
			cfg.Endpoints = parseClashEndpoints(*req.ClashTaskEndpoints)
			pending[settingClashTaskEndpoints] = formatClashEndpoints(cfg.Endpoints)
		}
		if req.ClashAutoRotate != nil {
			cfg.Auto = *req.ClashAutoRotate
			pending[settingClashAutoRotate] = strconv.FormatBool(cfg.Auto)
		}
		if req.ClashRotateCooldown != nil {
			secs := *req.ClashRotateCooldown
			if secs < 0 {
				secs = 0
			}
			if secs > 600 {
				secs = 600
			}
			cfg.Cooldown = time.Duration(secs) * time.Second
			pending[settingClashRotateCooldown] = strconv.Itoa(secs)
		}
		if req.ClashProxyGroups != nil || req.ClashTaskEndpoints != nil {
			// 组池或 listener 变化会改变可用容量：变大时立即补位，变小时新任务
			// 排队；已在跑的任务不抢占（由它们下一次暂停/结束自然让出）。
			runtimeApplies = append(runtimeApplies, func() error {
				goSafe("server/reconcile-concurrency", nil, func() { s.reconcileConcurrency() })
				return nil
			})
		}
	}
	if req.WebSearchEnabled != nil || req.WebSearchBackend != nil || req.BraveKey != nil || req.TavilyKey != nil || req.WebSearchProxy != nil || req.SearxngURL != nil {
		// Fill unspecified fields from current state so a partial PUT doesn't reset them.
		on, backend, _, _, _ := s.m.WebSearch()
		if req.WebSearchEnabled != nil {
			on = *req.WebSearchEnabled
		}
		if req.WebSearchBackend != nil {
			backend = *req.WebSearchBackend
		}
		if strings.TrimSpace(backend) == "" {
			backend = defaultWebSearchBackend
		}
		pending[settingWebSearchOn] = strconv.FormatBool(on)
		pending[settingWebSearchBackend] = backend
		if req.BraveKey != nil {
			pending[settingBraveKey] = *req.BraveKey
		}
		if req.TavilyKey != nil {
			pending[settingTavilyKey] = *req.TavilyKey
		}
		if req.WebSearchProxy != nil {
			pending[settingWebSearchProxy] = strings.TrimSpace(*req.WebSearchProxy)
		}
		var normalizedSearxng *string
		if req.SearxngURL != nil {
			u, err := normalizeSearxngURL(*req.SearxngURL)
			if err != nil {
				writeErr(w, 400, err.Error())
				return
			}
			pending[settingSearxngURL] = u
			normalizedSearxng = &u
		}
		runtimeApplies = append(runtimeApplies, func() error {
			if err := s.m.SetWebSearch(on, backend, req.BraveKey, req.TavilyKey, req.WebSearchProxy); err != nil {
				return err
			}
			if normalizedSearxng != nil {
				return s.m.SetSearxngURL(*normalizedSearxng)
			}
			return nil
		})
		changed = true
	}
	// 先原子提交全部纯 DB 键；提交失败则本次改动一条都不写。
	if err := s.m.pg.SetSettings(pending); err != nil {
		writeErr(w, 500, "设置保存失败（本次改动未写入）："+err.Error())
		return
	}
	if corsDirty {
		s.cors.mu.Lock()
		s.cors.at = time.Time{} // 立刻失效缓存，改完即时生效（与其它设置同一口径）
		s.cors.mu.Unlock()
	}
	for _, apply := range runtimeApplies {
		if err := apply(); err != nil {
			applyErr(err)
			return
		}
	}
	if changed {
		// 无论是否启用全局默认 LLM，都清掉逐 Profile 缓存的 ChatAgent；
		// 动态 SetWebSearchFunc 会在下一轮立即读取新设置。
		s.invalidateProfileChatAgents()
		// rebuild agents so the new proxy/tools/prompt/web-search take hold (only if LLM configured).
		s.llm.mu.Lock()
		cfg, on := s.llm.cfg, s.llm.on
		s.llm.mu.Unlock()
		if on {
			if err := s.applyLLM(cfg); err != nil {
				// 设置已经落库，只是运行态没重建成功：不能再用一个 500 让用户以为"全都没变"。
				writeErr(w, 500, "设置已保存，但运行态重建失败（新配置尚未生效）："+err.Error())
				return
			}
		} else {
			s.invalidateTaskAgents()
		}
	}
	writeJSON(w, 200, s.settingsPayload())
}

// testWebSearch runs a real "test" search with the given (or currently saved)
// backend/proxy/key/searxng_url to verify the config can actually reach a search backend —
// mirroring testLLM. Always 200 with {ok, error?, count?, backend?, elapsed_ms, proxy_mode, sample?}.
func (s *Server) testWebSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend    string `json:"web_search_backend"`
		Proxy      string `json:"web_search_proxy"`
		BraveKey   string `json:"brave_search_api_key"`
		TavilyKey  string `json:"tavily_search_api_key"`
		SearxngURL string `json:"web_search_searxng_url"`
	}
	// Empty body is fine — fall back entirely to the saved config below.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	started := time.Now()
	_, backend, storedBraveKey, storedTavilyKey, _ := s.m.WebSearch()
	if strings.TrimSpace(req.Backend) != "" {
		backend = strings.TrimSpace(req.Backend)
	}
	proxy := strings.TrimSpace(req.Proxy)
	braveKey := storedBraveKey
	if strings.TrimSpace(req.BraveKey) != "" {
		braveKey = req.BraveKey
	}
	tavilyKey := storedTavilyKey
	if strings.TrimSpace(req.TavilyKey) != "" {
		tavilyKey = req.TavilyKey
	}
	searxngURL := s.m.SearxngURL()
	if strings.TrimSpace(req.SearxngURL) != "" {
		u, err := normalizeSearxngURL(req.SearxngURL)
		if err != nil {
			writeJSON(w, 200, map[string]any{
				"ok":         false,
				"error":      err.Error(),
				"backend":    backend,
				"proxy_mode": s.m.proxyModeForSearchProxy(proxy),
				"elapsed_ms": time.Since(started).Milliseconds(),
			})
			return
		}
		searxngURL = u
	}

	proxyMode := s.m.proxyModeForSearchProxy(proxy)
	// 与线上工具同一套解析（后端归一 + 凭据 + 路由头 + 协议诊断）。
	res := s.m.searchBackendForSDK(backend)
	if backend == searxngWebSearchBackend && searxngURL != "" {
		res.Backend = searxngWebSearchBackend
		res.SearxngURL = searxngURL
		res.FallbackFrom = ""
		res.FallbackReason = ""
		res.DiagnosticError = ""
	}
	// 按 2.A：DeepSeek / SearXNG 等若配置本身即不兼容或缺少前置（如协议为 openai-responses），
	// 在「测试搜索」阶段明确报错失败，不用 DDG 兜底掩盖真实配置错误。
	if strings.TrimSpace(res.DiagnosticError) != "" {
		writeJSON(w, 200, map[string]any{
			"ok":         false,
			"error":      res.DiagnosticError,
			"backend":    backend,
			"proxy_mode": proxyMode,
			"elapsed_ms": time.Since(started).Milliseconds(),
		})
		return
	}

	dynamicEgress := func() string {
		s.m.WaitProxyReady(proxyFirstProbeWait)
		return s.m.usableEgressProxy()
	}
	probeOpts := agent.WebSearchOpts{
		Enabled:            true,
		Backend:            res.Backend,
		BraveKey:           braveKey,
		TavilyKey:          tavilyKey,
		Proxy:              proxy,
		SearxngURL:         searxngURL,
		DeepSeekBaseURL:    res.BaseURL,
		DeepSeekAPIKey:     res.APIKey,
		DeepSeekModel:      res.Model,
		DeepSeekFormat:     res.Format,
		Headers:            res.Headers,
		CommandCodeBaseURL: res.CCBaseURL,
		CommandCodeAPIKey:  res.CCAPIKey,
		BypassCache:        true,
	}
	if proxy == "" {
		if probeOpts.Backend == defaultWebSearchBackend || probeOpts.Backend == "brave-html" {
			probeOpts.ProxyFunc = dynamicEgress
		}
		probeOpts.FallbackProxyFunc = dynamicEgress
	}
	wall := 30 * time.Second
	probeQuery := "test"
	if strings.TrimSpace(res.Backend) == deepSeekWebSearchBackend {
		wall = 120 * time.Second
		probeQuery = "DeepSeek company official website"
	}
	ctx, cancel := context.WithTimeout(r.Context(), wall)
	defer cancel()
	outcome, err := agent.WebSearchProbeDetailed(ctx, probeOpts, probeQuery, 3)
	actualBackend := res.Backend
	if outcome.Backend != "" {
		actualBackend = outcome.Backend
	}
	fallbackFrom := res.FallbackFrom
	if outcome.FallbackFrom != "" {
		fallbackFrom = outcome.FallbackFrom
	}
	fallbackReason := res.FallbackReason
	if outcome.FallbackReason != "" {
		fallbackReason = outcome.FallbackReason
	}
	fail := func(msg string) {
		out := map[string]any{
			"ok":         false,
			"error":      msg,
			"backend":    actualBackend,
			"proxy_mode": proxyMode,
			"elapsed_ms": time.Since(started).Milliseconds(),
		}
		if fallbackFrom != "" {
			out["fallback_from"] = fallbackFrom
		}
		if fallbackReason != "" {
			out["fallback_reason"] = fallbackReason
		}
		writeJSON(w, 200, out)
	}
	if err != nil {
		fail(err.Error())
		return
	}
	if len(outcome.Results) == 0 {
		fail("搜索返回 0 条结果（可能被限流或代理不通）")
		return
	}
	out := map[string]any{
		"ok":         true,
		"count":      len(outcome.Results),
		"backend":    actualBackend,
		"proxy_mode": proxyMode,
		"elapsed_ms": time.Since(started).Milliseconds(),
		"sample": map[string]string{
			"title": outcome.Results[0].Title,
			"url":   outcome.Results[0].URL,
		},
	}
	if fallbackFrom != "" {
		out["fallback_from"] = fallbackFrom
	}
	if fallbackReason != "" {
		out["fallback_reason"] = fallbackReason
	}
	writeJSON(w, 200, out)
}

// noiseLevel 读噪声档位（缺省 normal）。
func noiseLevel(pg *db.DB) string {
	v, ok, _ := pg.GetSetting(settingOpsecNoise)
	if ok && strings.EqualFold(strings.TrimSpace(v), "quiet") {
		return "quiet"
	}
	return "normal"
}

// proxyRotateEgress switches the Clash Selector to another safe node (manual
// button / external caller). The same safety rules as the agent tool apply:
// non-DIRECT nodes only, egress IP must actually change, never direct.
// proxyClashNodes returns the selector's full leaf-node catalog for the
// settings page. It reads the controller live (no cache) but never exposes the
// controller secret or changes any selector.
func (s *Server) proxyClashNodes(w http.ResponseWriter, r *http.Request) {
	cat, err := s.m.ClashNodeCatalog(r.Context(), strings.TrimSpace(r.URL.Query().Get("group")))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, cat)
}

// proxyClashSelect switches to an explicit leaf node chosen by the operator.
// Unlike automatic rotation it accepts an unchanged egress IP, but still
// rejects DIRECT/REJECT/group targets and verifies the selected exit IP.
func (s *Server) proxyClashSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group  string `json:"group"`
		Node   string `json:"node"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "设置页指定节点"
	}
	res, err := s.m.SelectEgressNode(r.Context(), req.Group, req.Node, reason)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "rotation": res, "status": s.m.ClashEgressStatus()})
}

func (s *Server) proxyRotateEgress(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "手动切换出口"
	}
	res, err := s.m.RotateEgress(r.Context(), reason)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "rotation": res, "status": s.m.ClashEgressStatus()})
}

// testOAST validates the provided (or currently stored) requestrepo OAST token
// and domain by decoding the JWT and calling GET /api/v2/requests?last=5.
// Never echoes the token back.
func (s *Server) testOAST(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OastToken  string `json:"oast_token"`
		OastDomain string `json:"oast_domain"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	token := strings.TrimSpace(req.OastToken)
	if token == "" {
		token, _, _ = s.m.pg.GetSetting(settingOASTToken)
		token = strings.TrimSpace(token)
	}
	domain := strings.TrimSpace(req.OastDomain)
	if domain == "" {
		domain, _, _ = s.m.pg.GetSetting(settingOASTDomain)
		domain = strings.TrimSpace(domain)
	}
	res := agent.OASTTestConnection(r.Context(), token, domain)
	writeJSON(w, 200, res)
}

// provisionOASTSession creates a new requestrepo session via POST /api/v2/sessions,
// persists the token (without echoing it), enables OAST unless explicitly disabled,
// resets any OAST cooldown, and invalidates cached task agents so oast_mint/oast_poll
// become available immediately.
func (s *Server) provisionOASTSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OastDomain string `json:"oast_domain"`
		Enable     *bool  `json:"enable"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	domain := strings.TrimSpace(req.OastDomain)
	if domain == "" {
		domain, _, _ = s.m.pg.GetSetting(settingOASTDomain)
		domain = strings.TrimSpace(domain)
	}
	if domain == "" {
		domain = "requestrepo.com"
	}
	domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
	if i := strings.IndexByte(domain, '/'); i >= 0 {
		domain = domain[:i]
	}
	domain = strings.TrimSuffix(strings.TrimSpace(domain), ".")
	if domain == "" {
		domain = "requestrepo.com"
	}

	sess, err := agent.OASTProvisionSession(r.Context(), domain)
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":     false,
			"domain": domain,
			"error":  "申请 requestrepo 会话失败：" + err.Error(),
		})
		return
	}
	enable := true
	if req.Enable != nil {
		enable = *req.Enable
	}
	pending := map[string]string{
		settingOASTToken:  sess.Token,
		settingOASTDomain: domain,
	}
	if enable {
		pending[settingOASTEnabled] = "true"
	}
	if err := s.m.pg.SetSettings(pending); err != nil {
		writeErr(w, 500, "保存新 OAST 会话失败："+err.Error())
		return
	}
	agent.ResetOASTBackoff()
	s.invalidateTaskAgents()
	callbackBase := sess.Domain
	if callbackBase == "" && sess.Subdomain != "" {
		callbackBase = sess.Subdomain + "." + domain
	}
	writeJSON(w, 200, map[string]any{
		"ok":            true,
		"subdomain":     sess.Subdomain,
		"domain":        domain,
		"callback_base": callbackBase,
		"url":           sess.URL,
		"email":         sess.Email,
		"expires_at":    sess.ExpiresAt,
		"settings":      s.settingsPayload(),
	})
}
