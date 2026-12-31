package agent

import (
	"context"
	"encoding/json"
	"fmt"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
	"strconv"
	"strings"
	"time"
)

// --- planner write tools ---

// intentItem 是 add_intent 批量/单条的一条探索方向。
// 核心字段是 summary / asset_ids / parent_ids / priority；结构化契约字段全部可选，
// 非空才落库，不改变旧的最小意图行为。
type intentItem struct {
	Summary   string            `json:"summary"`
	AssetIDs  []json.RawMessage `json:"asset_ids"`
	ParentIDs []json.RawMessage `json:"parent_ids"`
	GoalID    json.RawMessage   `json:"goal_id,omitempty"`
	// GoalUnlinkedReason is the explicit alternative to goal_id when the
	// direction is deliberately not serving a goal. It keeps intentional
	// exploration distinguishable from silent drift.
	GoalUnlinkedReason string   `json:"goal_unlinked_reason,omitempty"`
	GoalUnlinkedNote   string   `json:"goal_unlinked_note,omitempty"`
	LeadIDs            []string `json:"lead_ids,omitempty"`
	ConvertedLeadIDs   []string `json:"converted_lead_ids,omitempty"` // legacy alias
	// Optional structured contract. All fields are soft: empty values keep the
	// old one-line intent behavior. They are persisted so worker acceptance,
	// planner dedupe and route aggregation can use them.
	// Observation is a planning note from a lightweight read-only check. It is
	// handed to the worker as something to verify, never persisted as a fact or
	// finding on its own (research note ≠ observed evidence).
	Observation     string   `json:"observation,omitempty"`
	Hypothesis      string   `json:"hypothesis,omitempty"`
	SuccessCriteria string   `json:"success_criteria,omitempty"`
	StopCondition   string   `json:"stop_condition,omitempty"`
	Mechanism       string   `json:"mechanism,omitempty"`
	Route           string   `json:"route,omitempty"`
	Produces        []string `json:"produces,omitempty"`
	Acceptance      string   `json:"acceptance,omitempty"`
	// Deprecated compatibility fields: 旧提示词/旧对话可能仍传 max_turns /
	// max_duration_seconds。Planner 不再允许给 Worker 设固定预算（会提前掐断
	// 自主探索）；字段保留仅用于识别后剥离并返回警告，不写入 payload。
	MaxTurns           int               `json:"max_turns,omitempty"`
	MaxDurationSeconds int               `json:"max_duration_seconds,omitempty"`
	RiskArea           string            `json:"risk_area,omitempty"`
	Techniques         []string          `json:"techniques,omitempty"`
	DependsOn          []json.RawMessage `json:"depends_on,omitempty"`
	// DependsOnMode controls whether depends_on gates dispatch ("strict") or only
	// orders candidates ("advisory", default). Strict still fail-opens once a
	// prerequisite reaches any terminal state, so a failed upstream step cannot
	// permanently starve the downstream chain.
	DependsOnMode string `json:"depends_on_mode,omitempty"`
	// Requires 是 HoloCell 式休眠条件：列出的 fact/capability/credential 全部满足前，
	// 意图以 state='waiting' 落库，不占槽位、不进 frontier；任一新事实/战果满足后
	// 由宿主自动转回 open。语义与校验复用 db.IntentRequirement（blackboard_intent_ready）。
	Requires []db.IntentRequirement `json:"requires,omitempty"`
	// RaceGroup 把同一障碍的多条互斥假设编成一组：组内首个产出有效证据的意图获胜，
	// 其余活态成员被宿主取消为 race_lost。组名只是规划注解，不做合法性之外的解释。
	RaceGroup string `json:"race_group,omitempty"`
	Priority  int    `json:"priority"`
	// Verification marks an intent that deliberately re-tests an earlier
	// negative/dismissed conclusion. Only those intents may anchor on a
	// negative or dismissed fact; ordinary exploration may not build on a
	// conclusion the graph already closed.
	Verification bool `json:"verification,omitempty"`
	// AllowDuplicate explicitly opts out of host-computed live intent dedup when
	// the planner intentionally wants parallel runs on the same direction.
	AllowDuplicate bool `json:"allow_duplicate,omitempty"`
}

// intentContract 把「一句话方向」补成可去重、可验收的声明。所有字段都是软契约：
// 缺省不改变旧 add_intent 行为；只有 mechanism 非空才计算 direction_key 去重。
type intentContract struct {
	Mechanism  string   `json:"mechanism,omitempty"`  // 稳定打法键：同目标同打法保持一致
	Route      string   `json:"route,omitempty"`      // 路线/链路名，用于态势聚合
	Produces   []string `json:"produces,omitempty"`   // 约定产物 claim
	Acceptance string   `json:"acceptance,omitempty"` // 产物验收条件
}

func (t *ToolSet) addOneIntent(it intentItem) (int64, []string, error) {
	id, warnings, _, _, _, err := t.addOneIntentWithBudget(it, -1, -1, nil)
	return id, warnings, err
}

// sanitizeFreeRiskArea normalizes an optional planner-supplied risk label into a
// compact lowercase token without restricting it to a closed vulnerability enum.
func sanitizeFreeRiskArea(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range v {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '/':
			b.WriteByte('-')
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}

func resolveIntentRouteKey(it intentItem, anchors, parents []int64) string {
	if r := db.NormalizeRouteKey(it.Route); r != "" {
		return r
	}
	if ra := sanitizeFreeRiskArea(it.RiskArea); ra != "" {
		return ra
	}
	if len(anchors) > 0 && anchors[0] > 0 {
		return fmt.Sprintf("asset:%d", anchors[0])
	}
	if len(parents) > 0 {
		minP := parents[0]
		for _, p := range parents[1:] {
			if p > 0 && (minP <= 0 || p < minP) {
				minP = p
			}
		}
		if minP > 0 {
			return fmt.Sprintf("parent:%d", minP)
		}
	}
	return "unrouted"
}

// addOneIntentWithBudget 创建一条意图节点并连上游血缘，返回 id、告警、是否计入总可领、是否计入无目标探索占用及解析出的路由键。
func (t *ToolSet) addOneIntentWithBudget(it intentItem, claimableOverride, exploreClaimableOverride int, routeCountsOverride map[string]int) (int64, []string, bool, bool, string, error) {
	warnings := make([]string, 0)
	if strings.TrimSpace(it.Summary) == "" {
		return 0, warnings, false, false, "", fmt.Errorf("summary 不能为空")
	}
	// Planner 不可给 Worker 设置固定轮次/时长预算：这类硬预算会让 Worker 在
	// 还没完成验证/利用链时被 SDK 截断并结算成 exhausted。旧提示词/旧对话仍
	// 可能传 max_turns/max_duration_seconds，这里统一剥离并给出警告；Worker
	// 按 success_criteria / stop_condition 与实际情况自然收尾。
	if it.MaxTurns > 0 || it.MaxDurationSeconds > 0 {
		blocked := make([]string, 0, 2)
		if it.MaxTurns > 0 {
			blocked = append(blocked, fmt.Sprintf("max_turns=%d", it.MaxTurns))
			it.MaxTurns = 0
		}
		if it.MaxDurationSeconds > 0 {
			blocked = append(blocked, fmt.Sprintf("max_duration_seconds=%d", it.MaxDurationSeconds))
			it.MaxDurationSeconds = 0
		}
		warnings = append(warnings, fmt.Sprintf("已忽略 Planner 设置的固定预算 %s：Worker 不再接受 max_turns/max_duration_seconds，将按完成/停止条件自然收尾", strings.Join(blocked, "/")))
	}
	// 自然完成约束下，Planner 也不应把固定次数/轮次/时长预算写进自由文本字段；
	// 这些文本会成为 Worker 的 stop_condition/success_criteria 并诱导其自行截断。
	// 这里给出明确警告，同时 Worker 侧另有平台覆盖块忽略此类自设上限。
	if t.ts != nil && workerBudgetUnlimited(t.ts) {
		fields := []struct {
			name string
			text string
		}{
			{"summary", it.Summary},
			{"stop_condition", it.StopCondition},
			{"success_criteria", it.SuccessCriteria},
			{"hypothesis", it.Hypothesis},
			{"acceptance", it.Acceptance},
			{"observation", it.Observation},
		}
		for _, f := range fields {
			if hints := plannerTextFixedBudgetHints(f.text); len(hints) > 0 {
				warnings = append(warnings, fmt.Sprintf("检测到 %s 含 Planner 自设的固定次数/轮次/时长上限（%s）：操作约束要求 Worker 自然完成，这些上限不会生效；请改用结果型完成/停止条件，限速/并发/出口等安全边界可保留", f.name, strings.Join(hints, "、")))
			}
		}
	}
	// 目标归属是结构化契约：有 open goals 时必须绑定目标或显式声明
	// goal_unlinked_reason；没有 open goals 时自动标记 no_open_goal。绝不静默
	// 猜测“唯一目标”，否则 drift 统计会被贴标签掩盖。
	goalID, goalPresent, gerr := parseIntentGoalRef(it.GoalID)
	if gerr != nil {
		return 0, warnings, false, false, "", gerr
	}
	reason := strings.ToLower(strings.TrimSpace(it.GoalUnlinkedReason))
	note := strings.TrimSpace(it.GoalUnlinkedNote)
	if goalPresent && reason != "" {
		return 0, warnings, false, false, "", fmt.Errorf("goal_id 与 goal_unlinked_reason 只能二选一：服务目标就不要声明无目标")
	}
	if reason != "" && !validGoalUnlinkedReason(reason) {
		return 0, warnings, false, false, "", fmt.Errorf("goal_unlinked_reason 必须是 exploration|no_open_goal|seed|human_direct|cleanup（收到 %q）", reason)
	}
	if !goalPresent && t.ts != nil {
		openIDs, _ := t.ts.OpenGoalIDs()
		switch {
		case reason == "" && len(openIDs) > 0:
			return 0, warnings, false, false, "", fmt.Errorf("当前有未达成目标 %v：新意图必须填写 goal_id，或显式声明 goal_unlinked_reason=exploration（纯探索/全局侦察）", openIDs)
		case reason == "":
			reason = "no_open_goal"
		}
	} else if !goalPresent && reason == "" {
		reason = "no_open_goal"
	}
	_ = exploreClaimableOverride
	goalIsHighImpact := false
	if goalPresent {
		goal, err := t.ts.GetNode(goalID)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("goal_id %d 读取失败: %w", goalID, err)
		}
		if goal == nil || goal.Kind != db.KindGoal {
			return 0, warnings, false, false, "", fmt.Errorf("goal_id %d 必须是本任务的目标节点（关联任务目标只读）", goalID)
		}
		if goal.State != "open" {
			return 0, warnings, false, false, "", fmt.Errorf("目标 %d 当前状态是 %q：新意图只能服务未达成(open)的目标", goalID, goal.State)
		}
		if prereq, perr := t.ts.GoalOpenPrerequisite(goalID); perr != nil {
			return 0, warnings, false, false, "", fmt.Errorf("目标 %d 的前置校验失败: %w", goalID, perr)
		} else if prereq > 0 {
			return 0, warnings, false, false, "", fmt.Errorf("目标 %d 被前置目标 %d 阻塞：先推进前置目标；不要为阻塞目标创建占位/文档/汇总意图。若确有独立的前置准备，改用 goal_unlinked_reason=exploration；若前置关系标错，先 remove", goalID, prereq)
		}
		var gm struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(goal.Payload, &gm)
		goalIsHighImpact = db.GoalRequiresHighImpact(gm.Text)
	}
	// 意图可以派生自事实/发现，也可以直接派生自战果（据点/凭据）与已摄入的
	// AD/云对象：目标本身可能就是“拿到某台机器 Shell”或“拿到某条凭据”，强迫
	// planner 先补一条重复 fact 既浪费一轮，也会把战果从血缘上割裂。
	parents := pidList(it.ParentIDs)
	leadIDs := append(append([]string(nil), it.LeadIDs...), it.ConvertedLeadIDs...)
	for _, lead := range leadIDs {
		fact, _, err := db.ParseExplorationLeadID(lead)
		if err != nil {
			return 0, warnings, false, false, "", err
		}
		found := false
		for _, parent := range parents {
			if parent == fact {
				found = true
			}
		}
		if !found {
			parents = append(parents, fact)
		}
	}
	breakthroughParent := false
	hasNonBreakthroughFindingParent := false
	for _, parent := range parents {
		n, err := t.ts.GetNodeWithSources(parent)
		if err != nil || n == nil {
			return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 不存在于本任务或直接关联任务：parent_ids 必须是事实(fact)/发现(finding)/据点(foothold)/凭据(credential)/AD对象/云对象 id；顶层全新方向请留空 parent_ids", parent)
		}
		switch n.Kind {
		case db.KindFinding:
			status, severity, serr := t.ts.FindingTriageByNodeID(n.ID)
			if serr != nil {
				return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 的漏洞状态读取失败: %w", parent, serr)
			}
			if status == db.FindingRuledOut || status == db.FindingRetracted || status == db.FindingFalsePositive || status == db.FindingDuplicate || status == db.FindingIgnored {
				return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是状态 %q 的漏洞：已排除/撤回/重复/忽略的结论不能作为新意图父节点", parent, status)
			}
			var fp struct {
				Severity  string `json:"severity"`
				VulnClass string `json:"vulnclass"`
				Name      string `json:"name"`
				Summary   string `json:"summary"`
			}
			_ = json.Unmarshal(n.Payload, &fp)
			if strings.TrimSpace(severity) == "" {
				severity = fp.Severity
			}
			// Legacy standalone finding nodes have no findings row; their node
			// state is the only signal left, so treat state=confirmed as confirmed.
			// Medium findings are clues, not capability progress: they may be
			// recorded, but they must not unlock the hard-cap/route-backlog bypass
			// for a capability goal (or any goal). Under a high-impact privilege
			// goal, a non-escalating horizontal IDOR finding also does not unlock
			// breakthroughParent bypass.
			advancesGoal := !goalIsHighImpact || db.FindingAdvancesHighImpactGoal(fp.VulnClass, fp.Name, fp.Summary)
			if (status == "" && n.State == "confirmed" || db.FindingConfirmedForDisplay(status)) &&
				db.ConfirmedFindingIsBreakthroughParent(severity, false) && advancesGoal {
				breakthroughParent = true
			} else {
				hasNonBreakthroughFindingParent = true
			}
		case db.KindFoothold, db.KindCredential:
			breakthroughParent = true
		case db.KindFact, db.KindADObject, db.KindCloudObject:
			if n.Kind == db.KindFact && !it.Verification {
				var fp map[string]any
				_ = json.Unmarshal(n.Payload, &fp)
				polarity, _ := fp["polarity"].(string)
				if polarity == factPolarityNeg || n.State == "dismissed" {
					parentSum, _ := fp["summary"].(string)
					sameDir := strings.TrimSpace(it.Summary) == "" ||
						strings.EqualFold(strings.TrimSpace(it.Summary), strings.TrimSpace(parentSum))
					if strings.TrimSpace(it.Hypothesis) == "" && sameDir {
						return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是否定/已忽略的事实（polarity=%q state=%q）：不能原样重复沿死胡同开分支；若条件或手法已变化，请填写新方向 summary 或 hypothesis 写清变化依据，或设 verification=true 复核", parent, polarity, n.State)
					}
					warnings = append(warnings, fmt.Sprintf("提示：parent_id %d 曾为否定/已忽略结论（polarity=%q state=%q），已按新衍生方向放行；请确保与前次测试有实质差异", parent, polarity, n.State))
				}
			}
		default:
			return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是 %q 节点，不能作为意图锚点：允许事实/发现/据点/凭据/AD对象/云对象", parent, n.Kind)
		}
	}
	// Optional dependency edges: depends_on is advisory by default and only affects
	// ordering. An intent explicitly marked strict waits while a prerequisite is
	// still open/running/paused; terminal prerequisites (including failed ones) fail
	// open. Invalid dependency ids are dropped with a warning instead of losing the
	// whole exploration direction.
	dependsOn := pidList(it.DependsOn)
	depSeen := map[int64]bool{}
	dependsUnique := make([]int64, 0, len(dependsOn))
	for _, depID := range dependsOn {
		if depID <= 0 || depSeen[depID] {
			continue
		}
		depSeen[depID] = true
		dep, err := t.ts.GetNodeWithSources(depID)
		if err != nil || dep == nil {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 不存在于本任务或直接关联任务，已忽略该依赖", depID))
			continue
		}
		if dep.Kind != db.KindIntent {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 是 %q 节点，只能依赖意图，已忽略该依赖", depID, dep.Kind))
			continue
		}
		if dep.Inherited || dep.SourceTaskID != 0 {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 属于直接来源任务，只能作只读上下文，已忽略该依赖", depID))
			continue
		}
		if dep.State == db.StateIntentDeleted {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 已被删除，已忽略该依赖", depID))
			continue
		}
		dependsUnique = append(dependsUnique, depID)
	}
	priority := it.Priority
	if priority == 0 {
		priority = 5
	}
	anchors := pidList(it.AssetIDs)
	seen := map[int64]bool{}
	unique := anchors[:0]
	for _, id := range anchors {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	anchors = unique
	// Authorization boundaries stay: assets must be visible to this task and must
	// not hit the operator's intercept rules.
	if t.as != nil && t.taskID > 0 && len(anchors) > 0 {
		visible, err := t.as.GetByIDsInScope(t.taskID, anchors)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("资产可见范围校验失败：%w", err)
		}
		if len(visible) != len(anchors) {
			return 0, warnings, false, false, "", fmt.Errorf("资产 %v 不在本任务可测范围内：先用 list_assets 确认。若确属目标：worker 侧先用 request_scope_expansion 记录归属证据；planner 复核后调用 add_task_scope（公司资产先 add_company_scope 再 add_task_scope company）扩面，再派发意图。不要直接测试范围外资产", anchors)
		}
	}
	if t.as != nil && len(anchors) > 0 {
		hits, err := t.as.CheckAssetsIntercept(t.taskID, anchors)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("资产拦截校验失败：%w", err)
		}
		if len(hits) > 0 {
			var b strings.Builder
			fmt.Fprintf(&b, "意图「%s」绑定的资产未通过测试范围校验，请停止对相关资产进行测试：", it.Summary)
			for _, h := range hits {
				fmt.Fprintf(&b, "\n - %s", h.Describe())
			}
			return 0, warnings, false, false, "", fmt.Errorf("%s", b.String())
		}
	}
	// Lean Autonomy Kernel: every intent bound to a validated open goal_id is
	// trusted as a legitimate exploration angle toward that goal (no graph-reach
	// penalty or warning that discourages fresh divergent hypotheses).
	goalLinkVerified := goalID > 0
	if t.ts != nil {
		if similar, serr := t.ts.SimilarLiveIntents(it.Summary, 3); serr == nil && len(similar) > 0 {
			ids := make([]string, 0, len(similar))
			for _, si := range similar {
				ids = append(ids, fmt.Sprintf("#%d", si.ID))
			}
			warnings = append(warnings, fmt.Sprintf(
				"已存在摘要相同的活跃意图 %s：仍已创建。若这次有新的假设/入口/验证条件，请确认已写明差异；确属重复可自行 drop_intent",
				strings.Join(ids, ", ")))
		}
	}
	payload := map[string]any{"summary": it.Summary}
	if goalID > 0 {
		payload["goal_id"] = goalID
		payload["goal_link_verified"] = true
	}
	if reason != "" {
		payload["goal_unlinked_reason"] = reason
		if note != "" {
			payload["goal_unlinked_note"] = note
		}
	}
	if len(leadIDs) > 0 {
		payload["lead_ids"] = leadIDs
	}
	if len(anchors) > 0 {
		payload["asset_ids"] = anchors
	}
	if it.Verification {
		payload["verification"] = true
	}
	if obs := strings.TrimSpace(it.Observation); obs != "" {
		payload["planner_observation"] = obs
	}
	if h := strings.TrimSpace(it.Hypothesis); h != "" {
		payload["hypothesis"] = h
	}
	if sc := strings.TrimSpace(it.SuccessCriteria); sc != "" {
		payload["success_criteria"] = sc
	}
	if stop := strings.TrimSpace(it.StopCondition); stop != "" {
		payload["stop_condition"] = stop
	}
	if ra := sanitizeFreeRiskArea(it.RiskArea); ra != "" {
		payload["risk_area"] = ra
	}
	if tech := db.NormalizeTechniques(it.Techniques); len(tech) > 0 {
		payload["techniques"] = tech
	}
	contract := map[string]any{}
	if m := strings.TrimSpace(it.Mechanism); m != "" {
		contract["mechanism"] = m
	}
	if r := db.NormalizeRouteKey(it.Route); r != "" {
		contract["route"] = r
	}
	if len(it.Produces) > 0 {
		produces := make([]string, 0, len(it.Produces))
		for _, p := range it.Produces {
			if p = strings.TrimSpace(p); p != "" {
				produces = append(produces, p)
			}
		}
		if len(produces) > 0 {
			contract["produces"] = produces
		}
	}
	if a := strings.TrimSpace(it.Acceptance); a != "" {
		contract["acceptance"] = a
	}
	if len(contract) > 0 {
		payload["contract"] = contract
	}
	depMode := strings.ToLower(strings.TrimSpace(it.DependsOnMode))
	if depMode != db.DependencyModeStrict {
		depMode = db.DependencyModeAdvisory
	}
	if len(dependsUnique) > 0 {
		payload["depends_on"] = dependsUnique
		payload["depends_on_mode"] = depMode
	}
	if len(it.Requires) > 0 {
		// 格式在 db.validateStoredRequires 里还会再校验一次（AddIntentGraph 入口）；
		// 这里先给模型一个可读错误，避免整条意图因为一个笔误被丢。
		if err := t.ts.ValidateRequirements(it.Requires); err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("requires 无效：%w", err)
		}
		payload["requires"] = it.Requires
	}
	if rg := strings.TrimSpace(it.RaceGroup); rg != "" {
		if !db.ValidRaceGroup(rg) {
			warnings = append(warnings, fmt.Sprintf("race_group %q 需要匹配 ^[a-zA-Z0-9._-]{1,64}$，已忽略", rg))
		} else {
			// A race group is one obstacle's mutually exclusive hypotheses. Letting
			// two goals share a group lets a winner cancel another goal's only
			// branch, which is the exact drift 0.9.43 introduced.
			if t.ts != nil {
				if conflict, cerr := t.ts.RaceGroupGoalConflict(rg, goalID); cerr != nil {
					return 0, warnings, false, false, "", fmt.Errorf("race_group %q 校验失败: %w", rg, cerr)
				} else if conflict {
					return 0, warnings, false, false, "", fmt.Errorf("race_group %q 已包含其它目标的成员：赛马组只能属于同一个 goal_id（当前 goal_id=%d），请拆组", rg, goalID)
				}
			}
			payload["race_group"] = rg
		}
	}
	edges := make([]db.IntentEdge, 0, len(parents)+len(dependsUnique)+2)
	if goalID > 0 {
		edges = append(edges, db.IntentEdge{From: goalID, Rel: db.RelSpawns})
	}
	for _, parent := range parents {
		edges = append(edges, db.IntentEdge{From: parent, Rel: db.RelDerivedFrom})
		// 以据点/凭据派生意图时，同时记一条 uses：这说明该战果已经被真正消费，
		// 不只存在于 outstanding_loot 列表里。Bash 侧的消费无法逐命令追踪，但
		// planner 显式把战果作为 parent 已经是最可靠的可审计信号。
		if n, err := t.ts.GetNodeWithSources(parent); err == nil && n != nil &&
			(n.Kind == db.KindFoothold || n.Kind == db.KindCredential) {
			edges = append(edges, db.IntentEdge{From: 0, To: parent, Rel: db.RelUses})
		}
	}
	if len(parents) == 0 {
		if origin, err := t.ts.OriginFactID(); err == nil && origin > 0 {
			edges = append(edges, db.IntentEdge{From: origin, Rel: db.RelDerivedFrom})
		}
	}
	for _, depID := range dependsUnique {
		// From=0 is filled with the new intent id by AddIntentGraph.
		edges = append(edges, db.IntentEdge{From: 0, To: depID, Rel: db.RelDependsOn})
	}
	routeKey := resolveIntentRouteKey(it, anchors, parents)
	// 方案 A（队列分级软/硬背压 + 全新路线广度喘息）：
	//   - 高优突破方向（priority >= 8、直接派生自高危 finding/foothold/credential/hint）允许豁免高水位 hardCap，不再设单路线硬拒绝，避免深挖热链被强行掐断；
	//   - 全新独立路线（explicit route/risk_area/asset_ids 且当前尚无存活意图、priority >= 5、非非突破类低/中危 finding）在 hardCap 之上享有小额广度喘息窗口，避免被存量热链彻底堵死；
	//   - 其余常规排队方向超 softCap 提醒收敛，达 hardCap 拒收。
	// priority 是 planner 自评的：若无条件认可它，hardCap 对任何自称"直通目标"
	// 的意图都失效。高优豁免只保留客观依据——派生自高危战果，或意图确实挂在
	// 某个 open goal 上（goalID 已校验 open）。纯自评 priority>=8 不再豁免；
	// 摘要里写"按提示"也不豁免（文本自指）。无 open goal 的任务（goalless /
	// 人工直投）没有目标可挂，维持原语义：队列安全仍由 hardCap 兜底，但不因
	// 缺少 goal 而拒绝高优人工工作。
	noOpenGoals := false
	if t.ts != nil {
		if ids, oerr := t.ts.OpenGoalIDs(); oerr == nil && len(ids) == 0 {
			noOpenGoals = true
		}
	}
	// A goal link only counts as an objective basis when the host could verify it
	// (see goal_link_verified above); otherwise priority>=8 is still self-assigned.
	// Keep the hard-cap exemption objective: a verified goal link, a goalless
	// task, or a high/critical finding parent. Self-assigned priority and a bare
	// goal_unlinked_reason still cannot bypass the cap (label gaming).
	isHighPriorityBreakthrough := breakthroughParent || (priority >= 8 && (goalLinkVerified || noOpenGoals))
	if t.ts != nil {
		_, hardCap := t.frontierBudgetCaps()
		claimable := claimableOverride
		if claimable < 0 {
			if snap, serr := t.ts.IntentDispatchSnapshot(); serr == nil {
				_, claimable = snap.ExploreWorkCounts() // 自动验证不占自主探索的 hard cap
			}
		}
		routeLive := 0
		if claimable >= hardCap {
			if routeCountsOverride != nil {
				routeLive = routeCountsOverride[routeKey]
			} else if counts, cerr := t.ts.LiveRouteIntentCounts(); cerr == nil {
				if c, ok := counts[routeKey]; ok {
					routeLive = c.Open + c.Running
				}
			}
		}
		workers := t.effectiveWorkerConcurrency()
		freshRouteSlack := max(2, workers/2)
		hasExplicitSurface := strings.TrimSpace(it.Route) != "" || strings.TrimSpace(it.RiskArea) != "" || len(anchors) > 0
		freshBreadthBypass := !isHighPriorityBreakthrough && !hasNonBreakthroughFindingParent &&
			priority >= 5 && hasExplicitSurface && routeLive == 0 && claimable < hardCap+freshRouteSlack

		switch {
		case claimable >= hardCap && !isHighPriorityBreakthrough && !freshBreadthBypass:
			return 0, warnings, false, false, routeKey, fmt.Errorf(
				"活跃队列已达硬上限 (%d >= %d)：请先用 reprioritize_intents / drop_intent 清理旧分支后再追加新方向",
				claimable, hardCap)
		case claimable >= hardCap && freshBreadthBypass:
			warnings = append(warnings, fmt.Sprintf(
				"已启用全新独立路线广度保留名额（route=%s 在队列积压 %d >= hard_cap %d 时仍准予入队）",
				routeKey, claimable, hardCap))
		}
	}
	if it.AllowDuplicate {
		payload["allow_duplicate"] = true
	}
	origin := "planner"
	if t.mainSeg != nil {
		origin = db.IntentDispatchedByMainAgent
		payload[db.IntentDispatchedByKey] = db.IntentDispatchedByMainAgent
		payload[db.IntentMainSegKey] = *t.mainSeg
	}
	id, deduplicated, err := t.ts.AddIntentGraphDedup(payload, priority, anchors, origin, edges)
	if err == nil {
		if deduplicated && t.mainSeg != nil {
			_ = t.ts.AttachIntentMainCallback(id, *t.mainSeg)
		}
		t.maybeRenewDeepenFocusLease(id, goalID, priority, anchors)
		if deduplicated {
			warnings = append(warnings, fmt.Sprintf("已存在同方向存活意图 #%d，已自动归并（若需并发新假设请调整 summary/parent_ids 或传 allow_duplicate=true）", id))
		} else if goalPresent && goalIsHighImpact && t.ts != nil {
			if rawPayload, merr := json.Marshal(payload); merr == nil && db.IntentIsPeripheralForHighImpactGoal(rawPayload) {
				if caps, cerr := t.ts.GoalCapabilityProgress([]int64{goalID}); cerr == nil && caps[goalID].Gap {
					if aligns, aerr := t.ts.GoalIntentAlignmentStats([]int64{goalID}); aerr == nil {
						if al := aligns[goalID]; al.PeripheralLive >= 2 {
							warnings = append(warnings, fmt.Sprintf(
								"目标对齐提醒：goal-%d 属于高权限/控制权目标且尚无权限突破，当前已有 %d/%d 条非升级外围探测（如泛 IDOR/低影响试探）。请优先把主力并发投向认证绕过、代码/命令执行、文件上传绕过、SSRF/SQLi/反序列化或管理员凭据获取等直接通向权限的方向；若本条确为管理员凭据/接管跳板，请在 summary/hypothesis 写明升级路径",
								goalID, al.PeripheralLive, al.LiveTotal))
						}
					}
				}
			}
		}
	}
	counted := err == nil && !deduplicated
	countedExplore := err == nil && !deduplicated && !goalPresent && reason != "" && reason != "cleanup" && reason != "no_open_goal"
	return id, warnings, counted, countedExplore, routeKey, err
}

// maybeRenewDeepenFocusLease extends an active deepen focus lease when the Planner
// dispatches goal-linked or high-priority work matching the active focus targets.
// Refreshes only after 5 minutes to preserve prompt cache stability inside the bucket.
func (t *ToolSet) maybeRenewDeepenFocusLease(intentID, goalID int64, priority int, anchors []int64) {
	if t == nil || t.ts == nil || intentID <= 0 || (goalID <= 0 && priority < 7) {
		return
	}
	focus, err := t.ts.GetExplorationFocus()
	if err != nil || focus.Mode != db.ExploreModeDeepen || !focus.HasTargets() {
		return
	}
	if age, known := focus.Age(time.Now()); known && age < 5*time.Minute {
		return
	}
	routes, err := t.ts.IntentRoutes([]int64{intentID})
	if err != nil || !focus.Matches(routes[intentID], anchors) {
		return
	}
	_ = t.ts.RenewExplorationFocusLease()
}

func parseIntentGoalRef(raw json.RawMessage) (int64, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false, nil
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		if n <= 0 {
			return 0, false, fmt.Errorf("goal_id 必须是正整数")
		}
		return n, true, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil || n <= 0 {
			return 0, false, fmt.Errorf("goal_id 必须是正整数（收到 %q）", text)
		}
		return n, true, nil
	}
	return 0, false, fmt.Errorf("goal_id 必须是正整数")
}

func validGoalUnlinkedReason(reason string) bool {
	switch reason {
	case "exploration", "no_open_goal", "seed", "human_direct", "cleanup":
		return true
	}
	return false
}

func (t *ToolSet) addIntent() actool.CoreTool {
	schema := obj(map[string]any{
		"intents":              map[string]any{"type": "array", "description": "要新增的探索方向数组。每个元素字段同下方顶层字段（常用仅 summary/goal_id/asset_ids/priority）；顶层填写的 goal_id / goal_unlinked_reason 会自动继承给未单独指定的元素。", "items": map[string]any{"type": "object"}},
		"summary":              str("[单条] 一句话描述这个探索方向：在哪个具体入口（路径/主机/参数/版本）做什么 + 验证什么。重试/复核已有方向时写清这次变了什么（身份/入口/手法/版本/新证据）。"),
		"asset_ids":            map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "本方向针对的目标资产 id（list_assets 返回的资产 id，尽量传；全局侦察可留空）。"},
		"lead_ids":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：接手的线索 L<fact>-<index> / 提案 P<fact>-<index>；自动附来源，不用重复填 parent_ids。原文明确匹配唯一父节点线索时会自动关联，不必为了追踪填表。"},
		"goal_id":              idp("有未达成目标时必填：本方向服务的 open 目标 id，写入 goal --spawns--> intent；与 goal_unlinked_reason 二选一（批量提交可写在顶层自动继承）。"),
		"goal_unlinked_reason": str("可选：当没有可服务目标或确属纯外围探索时必填，exploration|no_open_goal|seed|human_direct|cleanup；与 goal_id 二选一（批量提交可写在顶层自动继承）。"),
		"goal_unlinked_note":   str("可选：说明该方向为什么暂不服务目标（审计用）。"),
		"parent_ids":           map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：驱动本方向的事实/发现/据点/凭据/AD对象/云对象节点 id；顶层全新方向留空，会自动挂到任务起点。否定/已忽略事实默认不能作父节点。"},
		"verification":         boolp("可选：true 表示这是对旧否定/已忽略结论的复核实验（只有此时允许把 negative/dismissed 事实作为父节点）；应同时用 hypothesis/stop_condition 写清本次要验证的条件变化。"),
		"depends_on":           map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：前置意图 id。默认 advisory：只影响排序、不阻塞领取；只有 depends_on_mode=strict 才在前置仍 open/running/paused 时暂缓派发。"},
		"depends_on_mode":      str("可选：advisory（默认，只排序）或 strict（强串行）。strict 也会在前置进入任何终态后 fail-open，不会永久卡死。"),
		"observation":          str("可选：规划者轻量自检中看到、但还不足以作为证据的观察/猜想；随意图交给 worker 验证，不写入事实图，也不能当已观察事实引用。"),
		"hypothesis":           str("可选：本方向的明确假设（若 X 则 Y），供复盘/去重/验收。"),
		"success_criteria":     str("可选：什么结果算完成/无产出，供 worker 自检与规划复盘。"),
		"stop_condition":       str("可选：什么证据出现就停止该方向，避免空转；重试/复核已有方向时应当填写，避免循环。"),
		"mechanism":            str("可选：稳定打法键（如 shiro-deserialize），用于态势聚合、人工去重参考；不再作为硬去重门。"),
		"route":                str("可选：路线/链路名（如 auth-bypass->shiro-rce），用于态势聚合与并行调度。"),
		"produces":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：约定产物（rce/foothold/credential/...）。"},
		"acceptance":           str("可选：产物验收条件（有命令回显/可重复/可读取等）。"),
		"risk_area":            str("可选：任意简短风险归类标签（自由填写，不限制探索方向与漏洞类型，也可留空）。"),
		"techniques":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：ATT&CK 技术 ID（T1190 等）。"},
		"priority":             intp("优先级 0-10，默认 5（8-10=高危突破/战果利用/直通目标深挖，5-7=常规探索，1-4=低优外围备份）"),
		"requires":             map[string]any{"type": "array", "description": "可选：本方向执行前必须已具备的前提（HoloCell 休眠）。列出的 fact/capability/credential 全部满足前，意图以 waiting 落库、不占槽位、不进 frontier；新事实/战果满足后系统自动唤醒并转回待领。元素：{type: fact|capability|credential, node_id 或 key, polarity?, max_age_seconds?, verification?, target?}。用于：需要先拿到某条凭据/某台机器会话才能继续的方向。", "items": map[string]any{"type": "object"}},
		"race_group":           str("可选：赛马组名（^[a-zA-Z0-9._-]{1,64}$）。同一障碍的多条互斥假设共用一组：并行执行，首个产出 observed+positive 事实或 confirmed 中/高危 finding 的意图获胜，其余活态成员被取消为 race_lost（已有产出保留）。只把\"先验者胜出后其余确实没有继续价值\"的假设编成一组；不同 URL 的同类测试不要硬编成一组。"),
		"allow_duplicate":      boolp("可选：true 时显式跳过宿主存活意图写前去重，允许对同方向强制并发派发新假设（默认 false；同接口不同手法/summary 天然不去重）。"),
	})
	return t.writeExpTool("add_intent", "生成【探索方向】写入 frontier，并连入探索链路。意图是开放的探索方向：summary 一句话写清要在哪个入口做什么、验证什么。优先把一轮筛出的多个方向放进 intents 数组一次提交；返回 ids 与 intents 等长同序，失败项 id=0 并带 errors。若开放目标本身要求生成方案/报告，填其 goal_id 正常推进；若目标为漏洞/拿权/覆盖等技术目的，严禁以 exploration 派发汇总/校对报告类元文书任务。规划者的轻量观察用 observation 交接（worker 会看到「待验证，不是证据」），不要写成事实。重试/复核已有方向时，summary 必须写清这次变化（身份/入口/手法/版本/新证据）并填 hypothesis/stop_condition；只换措辞不算新方向。不要给 Worker 设置固定轮次/时长预算：本工具无此参数，Worker 按完成/停止条件自然收尾；若操作约束要求 Worker 自然完成，也不要在 summary/stop_condition/success_criteria 等文本字段里自设固定请求次数/尝试次数/轮次/时长上限（如“≤12 次 live”），只写结果型完成/停止条件，限速/并发/出口等安全边界可保留。",
		schema,
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Intents []intentItem `json:"intents"`
				Intent  *intentItem  `json:"intent"`
				intentItem
			}
			_ = json.Unmarshal(in, &a)
			batch := len(a.Intents) > 0
			items := a.Intents
			if !batch {
				single := a.intentItem
				if a.Intent != nil && strings.TrimSpace(single.Summary) == "" {
					single = *a.Intent
					topGoal := strings.TrimSpace(string(a.GoalID))
					hasTopGoal := topGoal != "" && topGoal != "null"
					itGoal := strings.TrimSpace(string(single.GoalID))
					hasItGoal := itGoal != "" && itGoal != "null"
					if !hasItGoal && strings.TrimSpace(single.GoalUnlinkedReason) == "" {
						if hasTopGoal {
							single.GoalID = a.GoalID
						} else if topUnlinked := strings.TrimSpace(a.GoalUnlinkedReason); topUnlinked != "" {
							single.GoalUnlinkedReason = topUnlinked
							if strings.TrimSpace(single.GoalUnlinkedNote) == "" {
								single.GoalUnlinkedNote = strings.TrimSpace(a.GoalUnlinkedNote)
							}
						}
					}
					if len(single.AssetIDs) == 0 && len(a.AssetIDs) > 0 {
						single.AssetIDs = a.AssetIDs
					}
					if single.Priority == 0 && a.Priority > 0 {
						single.Priority = a.Priority
					}
				}
				items = []intentItem{single}
			} else {
				// 批量提交时允许在顶层统一传 goal_id / goal_unlinked_reason / priority，
				// 自动继承给未单独指定的子项，避免模型因顶层写 goal_id 反复校验报错。
				topGoal := strings.TrimSpace(string(a.GoalID))
				hasTopGoal := topGoal != "" && topGoal != "null"
				topUnlinked := strings.TrimSpace(a.GoalUnlinkedReason)
				topUnlinkedNote := strings.TrimSpace(a.GoalUnlinkedNote)
				for i := range items {
					itGoal := strings.TrimSpace(string(items[i].GoalID))
					hasItGoal := itGoal != "" && itGoal != "null"
					hasItUnlinked := strings.TrimSpace(items[i].GoalUnlinkedReason) != ""
					if !hasItGoal && !hasItUnlinked {
						if hasTopGoal {
							items[i].GoalID = a.GoalID
						} else if topUnlinked != "" {
							items[i].GoalUnlinkedReason = topUnlinked
							if strings.TrimSpace(items[i].GoalUnlinkedNote) == "" && topUnlinkedNote != "" {
								items[i].GoalUnlinkedNote = topUnlinkedNote
							}
						}
					}
					if items[i].Priority == 0 && a.Priority > 0 {
						items[i].Priority = a.Priority
					}
				}
			}
			claimable := -1
			breadthDeficit := 0
			breadthDominant := ""
			if budget, err := t.frontierBudgetSnapshot(); err == nil {
				claimable = budget.Claimable
				breadthDeficit = budget.BreadthDeficit
				breadthDominant = budget.BreadthDominantRoute
			}
			exploreClaimable := -1
			var routeCounts map[string]int
			if t.ts != nil {
				if counts, err := t.ts.LiveRouteIntentCounts(); err == nil {
					routeCounts = make(map[string]int, len(counts))
					for rk, c := range counts {
						routeCounts[rk] = c.Open + c.Running
					}
				}
			}
			ids := make([]int64, len(items))
			errs := map[string]string{}
			warns := map[string][]string{}
			created := false
			createdRoutes := map[string]bool{}
			for i, it := range items {
				id, warnings, counted, countedExplore, rk, err := t.addOneIntentWithBudget(it, claimable, exploreClaimable, routeCounts)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				if counted && claimable >= 0 {
					claimable++
				}
				if counted && routeCounts != nil && rk != "" {
					routeCounts[rk]++
				}
				if counted && rk != "" {
					createdRoutes[rk] = true
				}
				if countedExplore && exploreClaimable >= 0 {
					exploreClaimable++
				}
				ids[i] = id
				if len(warnings) > 0 {
					warns[strconv.Itoa(i)] = warnings
				}
				created = true
			}
			// Breadth is never globally switched off by a goal gap: a waiting-only
			// or zero-branch goal must not silence the independent-route warning.
			breadthWarning := ""
			if created && breadthDeficit > 0 && breadthDominant != "" {
				distinct := false
				for route := range createdRoutes {
					if route != breadthDominant {
						distinct = true
						break
					}
				}
				if !distinct {
					breadthWarning = "本轮未补不同 route/mechanism 的次优方向；若存在未覆盖入口请补一条，若被授权/依赖/范围封死请说明原因。"
				}
			}
			if !batch {
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
				// 单条提交也必须走和批量相同的“新意图可能复活任务”路径；此前提前
				// return 会漏掉 resumeTask，导致已完成/暂停任务里的单条补派不被拉起。
				if created && t.resumeTask != nil {
					t.resumeTask()
				}
				if created && t.notifyWorkers != nil {
					t.notifyWorkers()
				}
				msg := fmt.Sprintf("intent created: %d", ids[0])
				if w := warns["0"]; len(w) > 0 {
					msg += "\nwarnings: " + strings.Join(w, "; ")
				}
				if breadthWarning != "" {
					msg += "\nbreadth_warning: " + breadthWarning
				}
				return actool.Text(msg), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			if len(warns) > 0 {
				out["warnings"] = warns
			}
			if breadthWarning != "" {
				out["breadth_warning"] = breadthWarning
			}
			if created && t.resumeTask != nil {
				t.resumeTask()
			}
			if created && t.notifyWorkers != nil {
				t.notifyWorkers()
			}
			return jsonResult(out)
		})
}

// concludeIntent 让 worker 对领到的意图声明【语义终态】：negative（探针确实发出且有回包，
// 回包明确否定该假设）/ out-of-scope（该方向超出任务授权范围）/ blocked（平台或外部
// 因素导致本意图无法执行，如出口代理不可用、平台故障、目标整体不可达）。引擎在正常
// 完成时以语义为准；失败/超时收尾仍记 blocked/exhausted——没跑成不是结论。
func (t *ToolSet) concludeIntent() actool.CoreTool {
	return t.writeExpTool("conclude_intent",
		"声明你领到的意图的【语义终态】——只在该方向真正得出结论时调用一次（可选顺带传入 evidence_ids/artifact_ids/open_questions，自动写入结构化收尾摘要，无需再重复调用 submit_task_result）：\n"+
			"  · negative：探针确实发出且有回包，回包【明确否定】了该假设（note 写清是什么证据否定）。\n"+
			"  · out-of-scope：该方向超出了任务授权范围（note 写清越界点）。\n"+
			"  · blocked：平台或外部因素导致本意图**无法执行**——出口代理不可用、平台故障、目标整站不可达等（note 写清是哪一种、证据是什么）。这是「外部阻断」，不是方向结论，也不是「没打进去」的委婉说法。\n"+
			"正常完成时意图将以你声明的语义收尾；若因失败/超时收尾仍是 blocked/exhausted——没测成不得用本工具包装成结论。",
		obj(map[string]any{
			"outcome":        str("negative（探针实证否定）| out-of-scope（超出授权范围）| blocked（平台/外部阻断，无法执行）"),
			"note":           str("一句话原因：negative 写清是什么证据否定；out-of-scope 写清越界点；blocked 写清外部阻断的类型与证据"),
			"evidence_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：支撑该结论的关键事实/发现 id"},
			"artifact_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：相关产物/执行 id"},
			"open_questions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仍待后续跟进的未解问题"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Outcome       string            `json:"outcome"`
				Note          string            `json:"note"`
				EvidenceIDs   []json.RawMessage `json:"evidence_ids"`
				ArtifactIDs   []json.RawMessage `json:"artifact_ids"`
				OpenQuestions []string          `json:"open_questions"`
			}
			_ = json.Unmarshal(in, &a)
			outcome := strings.TrimSpace(a.Outcome)
			if outcome != "negative" && outcome != "out-of-scope" && outcome != "blocked" {
				return actool.Errorf("conclude_intent: outcome 必须是 negative / out-of-scope / blocked"), nil
			}
			note := strings.TrimSpace(a.Note)
			if outcome == "blocked" && note == "" {
				// blocked 会让覆盖矩阵把它记成「未测成」（不是已测），必须留下
				// 外部阻断的具体原因，否则就是拿它给"没干活"开脱。
				return actool.Errorf("conclude_intent: outcome=blocked 必须在 note 里写清外部阻断的类型与证据（如「平台出口代理不可用，curl 全部 exit 7」）"), nil
			}
			if t.ownerNode <= 0 {
				return actool.Errorf("conclude_intent: 当前没有运行中的意图（ownerNode 未设置）"), nil
			}
			// P13 negative 证据门：negative 是"探针确实发出且回包否定"的断言，不是
			// "我没打进去"的委婉说法。本意图零真实执行/零工具调用记录 → 拒绝，并给出
			// 可操作的分岔：没测成如实说没测成，探过就补上探针证据（工具调用/长任务执行）。
			if outcome == "negative" {
				ran := int64(0)
				if t.execService != nil {
					ran, _ = t.execService.CountRanForIntent(t.ownerNode)
				}
				acts, _ := t.ts.CountNodeToolActivity(t.ownerNode)
				if ran == 0 && acts == 0 {
					return actool.Errorf(fmt.Sprintf("conclude_intent: 意图 #%d 没有任何工具调用/执行记录，不能声明 negative——"+
						"negative 的含义是【探针确实发出且回包明确否定】。确实没测成就如实说明没测成（让意图以 blocked/exhausted 收尾）；"+
						"确实探过就先给出探针证据（真实工具调用，或长任务用 run_execution 起、wait_execution 收），再声明 negative。", t.ownerNode)), nil
				}
			}
			if err := t.ts.SetIntentSemanticOutcome(t.ownerNode, outcome, note); err != nil {
				return actool.Errorf("conclude_intent: " + err.Error()), nil
			}
			// 收口双轨：同步把结构化结果写入 intent.payload.result，避免 Worker 重复调 submit_task_result。
			evIDs := pidList(a.EvidenceIDs)
			artIDs := pidList(a.ArtifactIDs)
			if note != "" || len(evIDs) > 0 || len(artIDs) > 0 || len(a.OpenQuestions) > 0 {
				status := "completed"
				if outcome == "blocked" {
					status = "blocked"
				}
				summary := note
				if summary == "" {
					summary = outcome
				}
				res := map[string]any{"status": status, "summary": summary}
				if len(evIDs) > 0 {
					res["evidence_ids"] = evIDs
				}
				if len(artIDs) > 0 {
					res["artifact_ids"] = artIDs
				}
				if len(a.OpenQuestions) > 0 {
					res["open_questions"] = a.OpenQuestions
				}
				_ = t.ts.SetIntentResult(t.ownerNode, res)
			}
			msg := fmt.Sprintf("已记录意图 #%d 的语义终态 %s：正常完成时以 %s 收尾；若因失败/超时收尾仍记 blocked/exhausted。", t.ownerNode, outcome, outcome)
			if t.writes.Total() == 0 {
				msg = "注意：本次 run 还没有任何写回（record_fact / report_finding / report_credential / report_artifact / leads）。如果已经拿到结论，先写回再收尾——只留在本地文件里的东西 planner 看不到。\n" + msg
			}
			return actool.Text(msg), nil
		},
	)
}
