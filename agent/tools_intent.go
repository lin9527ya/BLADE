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

// addOneIntentWithBudget creates one intent node under Route A minimal physical gates:
//  1. Non-empty summary
//  2. Valid parent_ids (if supplied)
//  3. Asset scope & intercept gates (GetByIDsInScope + CheckAssetsIntercept)
//
// Optional goal_id, depends_on, requires, and race_group are validated when provided.
// No forced goal_id, no hardCap refusal, no implicit dedup swallowing, no keyword nagging.
func (t *ToolSet) addOneIntentWithBudget(it intentItem, _, _ int, _ map[string]int) (int64, []string, bool, bool, string, error) {
	warnings := make([]string, 0)
	if strings.TrimSpace(it.Summary) == "" {
		return 0, warnings, false, false, "", fmt.Errorf("summary 不能为空")
	}
	// Deprecated fixed-budget fields are stripped silently so Workers complete naturally.
	it.MaxTurns = 0
	it.MaxDurationSeconds = 0

	// Optional goal_id: validate when provided; never block unlinked exploration.
	goalID, goalPresent, gerr := parseIntentGoalRef(it.GoalID)
	if gerr != nil {
		return 0, warnings, false, false, "", gerr
	}
	reason := strings.ToLower(strings.TrimSpace(it.GoalUnlinkedReason))
	note := strings.TrimSpace(it.GoalUnlinkedNote)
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
	}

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
	for _, parent := range parents {
		n, err := t.ts.GetNodeWithSources(parent)
		if err != nil || n == nil {
			return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 不存在于本任务或直接关联任务：parent_ids 必须是事实(fact)/发现(finding)/据点(foothold)/凭据(credential)/AD对象/云对象 id；顶层全新方向请留空 parent_ids", parent)
		}
		switch n.Kind {
		case db.KindFinding, db.KindFoothold, db.KindCredential, db.KindFact, db.KindADObject, db.KindCloudObject:
		default:
			return 0, warnings, false, false, "", fmt.Errorf("parent_id %d 是 %q 节点，不能作为意图锚点：允许事实/发现/据点/凭据/AD对象/云对象", parent, n.Kind)
		}
	}

	dependsOn := pidList(it.DependsOn)
	depSeen := map[int64]bool{}
	dependsUnique := make([]int64, 0, len(dependsOn))
	for _, depID := range dependsOn {
		if depID <= 0 || depSeen[depID] {
			continue
		}
		depSeen[depID] = true
		dep, err := t.ts.GetNodeWithSources(depID)
		if err != nil || dep == nil || dep.Kind != db.KindIntent || dep.Inherited || dep.SourceTaskID != 0 || dep.State == db.StateIntentDeleted {
			warnings = append(warnings, fmt.Sprintf("depends_on id %d 无效，已忽略", depID))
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
	// Physical authorization boundaries stay intact: task scope + intercept rules.
	if t.as != nil && t.taskID > 0 && len(anchors) > 0 {
		visible, err := t.as.GetByIDsInScope(t.taskID, anchors)
		if err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("资产可见范围校验失败：%w", err)
		}
		if len(visible) != len(anchors) {
			return 0, warnings, false, false, "", fmt.Errorf("资产 %v 不在本任务可测范围内：先用 list_assets 确认，或通过 add_task_scope 扩面后再派发", anchors)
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
		if err := t.ts.ValidateRequirements(it.Requires); err != nil {
			return 0, warnings, false, false, "", fmt.Errorf("requires 无效：%w", err)
		}
		payload["requires"] = it.Requires
	}
	if rg := strings.TrimSpace(it.RaceGroup); rg != "" {
		if !db.ValidRaceGroup(rg) {
			warnings = append(warnings, fmt.Sprintf("race_group %q 需要匹配 ^[a-zA-Z0-9._-]{1,64}$，已忽略", rg))
		} else {
			payload["race_group"] = rg
		}
	}

	edges := make([]db.IntentEdge, 0, len(parents)+len(dependsUnique)+2)
	if goalID > 0 {
		edges = append(edges, db.IntentEdge{From: goalID, Rel: db.RelSpawns})
	}
	for _, parent := range parents {
		edges = append(edges, db.IntentEdge{From: parent, Rel: db.RelDerivedFrom})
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
		edges = append(edges, db.IntentEdge{From: 0, To: depID, Rel: db.RelDependsOn})
	}
	routeKey := resolveIntentRouteKey(it, anchors, parents)

	origin := "planner"
	if t.mainSeg != nil {
		origin = db.IntentDispatchedByMainAgent
		payload[db.IntentDispatchedByKey] = db.IntentDispatchedByMainAgent
		payload[db.IntentMainSegKey] = *t.mainSeg
	}
	// Route A: never silently swallow or merge explicit Planner intents.
	id, err := t.ts.AddIntentGraph(payload, priority, anchors, origin, edges)
	if err == nil && id > 0 {
		branchRoot := t.ts.ResolveBranchRootForParents(parents)
		if branchRoot <= 0 {
			branchRoot = id
		}
		_ = t.ts.SetBranchRootID(id, branchRoot)
	}
	return id, warnings, err == nil, err == nil && !goalPresent, routeKey, err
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
		"intents":          map[string]any{"type": "array", "description": "要新增的探索方向数组（每个元素字段同下方顶层字段；顶层 goal_id / priority 会自动继承给未单独指定的子项）。", "items": map[string]any{"type": "object"}},
		"summary":          str("[单条] 一句话描述本探索方向：在哪个具体入口（路径/主机/参数/版本）做什么 + 验证什么。"),
		"asset_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：本方向针对的资产 id（list_assets 返回）。"},
		"goal_id":          idp("可选：本方向服务的 open 目标 id（不强制；全局侦察/前置探索可留空）。"),
		"parent_ids":       map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：派生来源节点 id（fact/finding/foothold/credential/ad_object/cloud_object）；全新顶层分支留空。"},
		"depends_on":       map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：前置意图 id（默认 advisory 仅排序；depends_on_mode=strict 才暂缓派发）。"},
		"depends_on_mode":  str("可选：advisory（默认）或 strict。"),
		"observation":      str("可选：规划者轻量自检观察，交 worker 核实。"),
		"hypothesis":       str("可选：本方向的明确假设（若 X 则 Y）。"),
		"success_criteria": str("可选：完成/无产出的结果判定条件。"),
		"stop_condition":   str("可选：出现什么证据即止损。"),
		"route":            str("可选：路线标签（如 auth-bypass->rce）。"),
		"priority":         intp("优先级 0-10，默认 5（严格按 priority DESC, id ASC 调度）。"),
		"requires":         map[string]any{"type": "array", "description": "可选：休眠前提条件（fact/capability/credential），满足前以 waiting 落库。", "items": map[string]any{"type": "object"}},
		"race_group":       str("可选：互斥假设赛马组名。"),
	})
	return t.writeExpTool("add_intent", "生成【探索方向】写入 frontier 并连入探索图（调度严格按 priority DESC, id ASC，无队列硬拒、无隐式吞并）。支持单条或 intents 批量提交。",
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
			ids := make([]int64, len(items))
			errs := map[string]string{}
			warns := map[string][]string{}
			created := false
			for i, it := range items {
				id, warnings, _, _, _, err := t.addOneIntentWithBudget(it, -1, -1, nil)
				if err != nil {
					errs[strconv.Itoa(i)] = err.Error()
					continue
				}
				ids[i] = id
				if len(warnings) > 0 {
					warns[strconv.Itoa(i)] = warnings
				}
				created = true
			}
			if !batch {
				if e, bad := errs["0"]; bad {
					return actool.Errorf(e), nil
				}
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
				return actool.Text(msg), nil
			}
			out := map[string]any{"ids": ids}
			if len(errs) > 0 {
				out["errors"] = errs
			}
			if len(warns) > 0 {
				out["warnings"] = warns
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
