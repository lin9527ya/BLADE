package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/lin9527ya/blade/db"
)

// Read-only LLM route projection. It answers "which layer selected this agent's
// profile, what is the task chain, which pool members are healthy, what actually
// ran last, and how did it switch" without building a provider, selecting from
// the pool, or returning any key/base URL/proxy. Static availability means
// "configuration is complete", not "the endpoint works".

type llmRouteProfile struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Format             string `json:"format"`
	Model              string `json:"model"`
	Priority           int    `json:"priority"`
	PoolExclude        bool   `json:"pool_exclude"`
	HasKey             bool   `json:"has_key"`
	Availability       string `json:"availability"`
	AvailabilityReason string `json:"availability_reason,omitempty"`
	Effort             string `json:"effort,omitempty"`
	EffortSource       string `json:"effort_source,omitempty"`
}

type llmRouteLayer struct {
	Layer     string           `json:"layer"` // compactor_pin | agent_binding | task_chain | global_profile | environment
	AppliesTo string           `json:"applies_to,omitempty"`
	Hit       bool             `json:"hit"`
	Profile   *llmRouteProfile `json:"profile,omitempty"`
	Reason    string           `json:"reason,omitempty"`
}

type llmRouteChainEntry struct {
	ProfileID   int64            `json:"profile_id"`
	Position    int              `json:"position"`
	Status      string           `json:"status"`
	IsCursor    bool             `json:"is_cursor"`
	LastError   string           `json:"last_error,omitempty"`
	ExhaustedAt string           `json:"exhausted_at,omitempty"`
	Profile     *llmRouteProfile `json:"profile,omitempty"`
}

type llmRouteRole struct {
	AgentKey     string `json:"agent_key"`
	Name         string `json:"name,omitempty"`
	Role         string `json:"role,omitempty"`
	Enabled      bool   `json:"enabled"`
	Source       string `json:"source"`
	Available    bool   `json:"available"`
	Availability string `json:"availability,omitempty"`
	Reason       string `json:"reason,omitempty"`
	ProfileID    *int64 `json:"profile_id,omitempty"`
	ProfileName  string `json:"profile_name,omitempty"`
	Format       string `json:"format,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	EffortSource string `json:"effort_source,omitempty"`
}

type llmRouteTaskRef struct {
	ID             string `json:"id"`
	Name           string `json:"name,omitempty"`
	Status         string `json:"status,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	FailoverState  string `json:"failover_state,omitempty"`
	FailoverReason string `json:"failover_reason,omitempty"`
}

type llmRoutePolicy struct {
	AdvanceRule       string `json:"advance_rule"`
	DoesNotAdvance    string `json:"does_not_advance"`
	SameProviderRetry string `json:"same_provider_retry"`
	PoolSelection     string `json:"pool_selection"`
}

type agentLLMRoute struct {
	Scope         string                  `json:"scope"` // task | static
	AgentKey      string                  `json:"agent_key"`
	Task          *llmRouteTaskRef        `json:"task,omitempty"`
	Precedence    []llmRouteLayer         `json:"precedence"`
	Roles         []llmRouteRole          `json:"roles"`
	Chain         []llmRouteChainEntry    `json:"chain"`
	ActiveProfile *int64                  `json:"active_profile_id,omitempty"`
	LastUsed      *db.LLMRouteLastUsed    `json:"last_used,omitempty"`
	Transitions   []db.LLMRouteTransition `json:"transitions,omitempty"`
	Pool          map[string]any          `json:"pool"`
	Policy        llmRoutePolicy          `json:"policy"`
	Notes         []string                `json:"notes,omitempty"`
}

func routeProfileOf(p *db.LLMProfile) *llmRouteProfile {
	if p == nil {
		return nil
	}
	avail, reason := "ok", ""
	if strings.TrimSpace(p.Model) == "" {
		avail, reason = "invalid_config", "模型为空"
	} else if strings.TrimSpace(p.Format) != "anthropic" && strings.TrimSpace(p.Format) != "openai" && strings.TrimSpace(p.Format) != "openai-responses" {
		avail, reason = "invalid_config", "协议格式无效"
	} else if p.APIKey == "" && p.APIKeyHint == "" {
		avail, reason = "missing_key", "未配置 API Key"
	}
	return &llmRouteProfile{
		ID: p.ID, Name: p.Name, Format: p.Format, Model: p.Model, Priority: p.Priority,
		PoolExclude: p.PoolExclude, HasKey: p.APIKey != "" || p.APIKeyHint != "",
		Availability: avail, AvailabilityReason: reason,
		Effort: p.ReasoningEffort, EffortSource: routeEffortSource(p),
	}
}

// routeProfileForAgent applies the agent's effort override to the profile
// summary. The profile-level helper stays pure for paths that have no agent
// (global/env) and for tests.
func (s *Server) routeProfileForAgent(p *db.LLMProfile, agentKey string) *llmRouteProfile {
	r := routeProfileOf(p)
	if r == nil {
		return nil
	}
	effort, source := s.resolveEffort(agentKey, p)
	r.Effort, r.EffortSource = effort, string(source)
	return r
}

func routeEffortSource(p *db.LLMProfile) string {
	if p == nil || strings.TrimSpace(p.ReasoningEffort) == "" {
		return "unset"
	}
	return "profile"
}

// routeResolve mirrors taskLLMRuntime.current's precedence and returns the
// effective layer + profile id. It never builds a provider.
func (s *Server) routeResolve(agentKey string, task *db.Task, a *db.Agent, profiles map[int64]*db.LLMProfile, globalActive *db.LLMProfile) (layer string, profileID *int64, reason string) {
	if agentKey == "compactor" {
		if id := s.compactorLLMProfileID(); id > 0 {
			if profiles[id] != nil {
				return "compactor_pin", &id, "压缩器独立配置"
			}
		}
	}
	if a != nil && a.LLMProfileID != nil {
		id := *a.LLMProfileID
		if profiles[id] != nil {
			return "agent_binding", &id, "Agent 绑定"
		}
	}
	if task != nil && len(task.LLMProfileIDs) > 0 {
		if task.ActiveLLMProfileID == nil {
			return "task_chain", nil, "任务配置链已耗尽（不回落全局）"
		}
		id := *task.ActiveLLMProfileID
		if profiles[id] == nil {
			return "task_chain", nil, "任务链游标 profile 缺失"
		}
		return "task_chain", &id, "任务配置链当前游标"
	}
	if globalActive != nil {
		id := globalActive.ID
		return "global_profile", &id, "全局激活配置"
	}
	if s.llmOn() {
		return "environment", nil, "环境变量/内置配置（未建 profile）"
	}
	return "", nil, "未配置可用 LLM"
}

func (s *Server) llmOn() bool {
	if s == nil {
		return false
	}
	s.llm.mu.Lock()
	defer s.llm.mu.Unlock()
	return s.llm.on
}

// agentLLMRoute serves GET /api/agents/{key}/llm-route[?task_id=].
func (s *Server) agentLLMRoute(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	profilesList, err := pg.ListProfiles()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	profiles := make(map[int64]*db.LLMProfile, len(profilesList))
	for _, p := range profilesList {
		profiles[p.ID] = p
	}
	globalActive, _ := pg.ActiveProfile()

	var task *db.Task
	if raw := strings.TrimSpace(r.URL.Query().Get("task_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, 400, "task_id 必须是有效的任务 ID")
			return
		}
		t, err := pg.GetTask(id)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if t == nil {
			writeErr(w, 404, "task not found")
			return
		}
		task = t
	}

	layer, _, _ := s.routeResolve(a.Key, task, a, profiles, globalActive)
	out := agentLLMRoute{
		Scope: "static", AgentKey: a.Key,
		Policy: llmRoutePolicy{
			AdvanceRule:       "仅明确额度/余额耗尽（402、insufficient_quota、billing_hard_limit 等）推进任务配置链；推进按用户链顺序，耗尽后停在链尾。",
			DoesNotAdvance:    "普通 429 限流、超时、5xx、401/403、网络错误不推进配置链，先同 provider 重试。",
			SameProviderRetry: "未交付任何输出前的瞬时错误可在同一 provider 重试；已交付 text/tool_use 后不重放，避免重复副作用。",
			PoolSelection:     "provider 池按激活配置优先、priority DESC；熔断/冷却/窗口放不下的成员被跳过。池内转移不改变用户配置链。",
		},
		Pool: s.llmPoolStatus(),
		Notes: []string{
			"只读投影：不构建 provider、不发请求、不返回 Key/Base URL/代理。",
			"可用性只表示配置完整（有 Key/模型/合法协议），不代表端点连通。",
			"last_used 来自 llm_usage 台账，是实际执行历史，不代表当前游标；台账不记录 reasoning_effort。",
		},
	}

	// Precedence layers, mirroring runtime order.
	layers := []llmRouteLayer{}
	pinReason := "未设置压缩器独立配置"
	var pinProfile *llmRouteProfile
	if id := s.compactorLLMProfileID(); id > 0 {
		if p := profiles[id]; p != nil {
			pinProfile = s.routeProfileForAgent(p, "compactor")
			pinReason = "压缩器独立配置"
		}
	}
	layers = append(layers, llmRouteLayer{
		Layer: "compactor_pin", AppliesTo: "compactor", Profile: pinProfile,
		Hit: layer == "compactor_pin", Reason: pinReason,
	})
	bindingReason := "未绑定"
	if a.LLMProfileID != nil {
		if p := profiles[*a.LLMProfileID]; p != nil {
			bindingReason = "绑定 " + p.Name
		}
	}
	layers = append(layers, llmRouteLayer{
		Layer: "agent_binding", Profile: func() *llmRouteProfile {
			if a.LLMProfileID != nil {
				return s.routeProfileForAgent(profiles[*a.LLMProfileID], a.Key)
			}
			return nil
		}(), Hit: layer == "agent_binding", Reason: bindingReason,
	})
	chainReason := "任务未配置显式链"
	if task != nil && len(task.LLMProfileIDs) > 0 {
		if task.ActiveLLMProfileID != nil {
			if p := profiles[*task.ActiveLLMProfileID]; p != nil {
				chainReason = "当前游标 " + p.Name
			}
		} else {
			chainReason = "链已耗尽"
		}
	}
	layers = append(layers, llmRouteLayer{
		Layer: "task_chain", Profile: func() *llmRouteProfile {
			if task != nil && task.ActiveLLMProfileID != nil {
				return s.routeProfileForAgent(profiles[*task.ActiveLLMProfileID], a.Key)
			}
			return nil
		}(), Hit: layer == "task_chain", Reason: chainReason,
	})
	globalReason := "无全局激活配置"
	if globalActive != nil {
		globalReason = "激活 " + globalActive.Name
	}
	layers = append(layers, llmRouteLayer{
		Layer: "global_profile", Profile: s.routeProfileForAgent(globalActive, a.Key), Hit: layer == "global_profile", Reason: globalReason,
	})
	envReason := "未启用环境变量/内置配置"
	if s.llmOn() {
		envReason = "已启用环境变量/内置配置"
	}
	layers = append(layers, llmRouteLayer{Layer: "environment", Hit: layer == "environment", Reason: envReason})
	out.Precedence = layers

	// Task context.
	if task != nil {
		out.Scope = "task"
		out.Task = &llmRouteTaskRef{
			ID: strconv.FormatInt(task.ID, 10), Name: task.Name, Status: task.Status,
			CreatedAt: rfc3339(task.CreatedAt), FailoverState: task.LLMFailoverState,
			FailoverReason: task.LLMFailoverReason,
		}
		out.ActiveProfile = task.ActiveLLMProfileID
		entries, _ := pg.TaskLLMProfiles(task.ID)
		out.Chain = make([]llmRouteChainEntry, 0, len(entries))
		for _, e := range entries {
			entry := llmRouteChainEntry{
				ProfileID: e.ProfileID, Position: e.Position, Status: e.Status,
				IsCursor:  task.ActiveLLMProfileID != nil && *task.ActiveLLMProfileID == e.ProfileID,
				LastError: e.LastError, Profile: s.routeProfileForAgent(profiles[e.ProfileID], a.Key),
			}
			if e.ExhaustedAt != nil {
				entry.ExhaustedAt = rfc3339(*e.ExhaustedAt)
			}
			out.Chain = append(out.Chain, entry)
		}
		if used, err := pg.RecentLLMUsageForTaskLane(strconv.FormatInt(task.ID, 10), a.Key); err == nil && used != nil {
			out.LastUsed = used
		}
		if trans, err := pg.RecentLLMTransitions(strconv.FormatInt(task.ID, 10), 50); err == nil {
			out.Transitions = trans
		}
	}

	// Role table: all known agents, plus a synthetic compactor role.
	agents, _ := pg.ListAgents()
	out.Roles = make([]llmRouteRole, 0, len(agents)+1)
	seenCompactor := false
	for _, ag := range agents {
		if ag == nil {
			continue
		}
		if ag.Key == "compactor" {
			seenCompactor = true
		}
		src, rid, why := s.routeResolve(ag.Key, task, ag, profiles, globalActive)
		role := llmRouteRole{AgentKey: ag.Key, Name: ag.Name, Role: ag.Role, Enabled: ag.Enabled, Source: src, Reason: why}
		if rid != nil {
			if p := profiles[*rid]; p != nil {
				rp := s.routeProfileForAgent(p, ag.Key)
				role.Available = rp.Availability == "ok"
				role.Availability = rp.Availability
				role.ProfileID = rid
				role.ProfileName = p.Name
				role.Format = p.Format
				role.Model = p.Model
				effort, source := s.resolveEffort(ag.Key, p)
				role.Effort = effort
				role.EffortSource = string(source)
			}
		} else if src == "environment" {
			role.Available = true
			role.Availability = "ok"
		} else {
			role.Availability = "missing"
		}
		out.Roles = append(out.Roles, role)
	}
	if !seenCompactor {
		src, rid, why := s.routeResolve("compactor", task, nil, profiles, globalActive)
		role := llmRouteRole{AgentKey: "compactor", Name: "压缩器", Role: "system", Enabled: true, Source: src, Reason: why}
		if rid != nil {
			if p := profiles[*rid]; p != nil {
				rp := s.routeProfileForAgent(p, "compactor")
				role.Available = rp.Availability == "ok"
				role.Availability = rp.Availability
				role.ProfileID = rid
				role.ProfileName = p.Name
				role.Format = p.Format
				role.Model = p.Model
				effort, source := s.resolveEffort("compactor", p)
				role.Effort = effort
				role.EffortSource = string(source)
			}
		}
		out.Roles = append(out.Roles, role)
	}
	writeJSON(w, 200, out)
}
