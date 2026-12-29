package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
)

// SetWorkerConcurrency injects the task's configured worker concurrency so queue
// soft/hard backpressure budgets scale proportionally with available execution slots.
func (t *ToolSet) SetWorkerConcurrency(n int) {
	if t != nil {
		t.workerConcurrency = n
	}
}

func (t *ToolSet) effectiveWorkerConcurrency() int {
	if t != nil && t.workerConcurrency > 0 {
		return t.workerConcurrency
	}
	return 4
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (t *ToolSet) frontierBudgetCaps() (softCap, hardCap int) {
	workers := t.effectiveWorkerConcurrency()
	softCap = max(16, workers*4)
	hardCap = max(32, workers*8)
	return softCap, hardCap
}

type frontierBudgetInfo struct {
	Claimable      int    `json:"claimable"`
	OpenTotal      int    `json:"open_total"`
	Running        int    `json:"running"`
	IdleWorkers    int    `json:"idle_workers"`
	PausedDeferred int    `json:"paused_deferred"`
	Workers        int    `json:"workers"`
	FocusMode      string `json:"focus_mode"`
	StandbyTarget  int    `json:"standby_target"`
	StandbyDeficit int    `json:"standby_deficit"`
	SoftCap        int    `json:"soft_cap"`
	HardCap        int    `json:"hard_cap"`
	Overloaded     bool   `json:"overloaded"`
	AtHardCap      bool   `json:"at_hard_cap"`
	// 自动打法验证单独计数：不占探索 soft/hard cap，但确实占用 worker 槽位。
	ValidationRunning   int `json:"validation_running"`
	ValidationClaimable int `json:"validation_claimable"`
	// 已知 CVE / 历史组件漏洞意图分布：防止精确 CMS 版本命中后挤占目标自身实测主航道。
	CVERunning   int `json:"cve_running"`
	CVEClaimable int `json:"cve_claimable"`
	CVELive      int `json:"cve_live"`
	NonCVELive   int `json:"non_cve_live"`
	// 广度状态：reserve 来自调度器同一常量；deficit=1 表示有并发容量但只有
	// 一条活跃路线，Planner 应补一条本质不同的 route/mechanism 方向。
	BreadthReserve       int    `json:"breadth_reserve"`
	BreadthLiveRoutes    int    `json:"breadth_live_routes"`
	BreadthDominantRoute string `json:"breadth_dominant_route,omitempty"`
	BreadthDominantLive  int    `json:"breadth_dominant_live"`
	BreadthDeficit       int    `json:"breadth_deficit"`
	BreadthReason        string `json:"breadth_reason,omitempty"`
	// 目标缺口：没有 open/running 关联意图的 open goal。缺口是附加优先级，不是全局关闭广度。
	GoalGapCount         int     `json:"goal_gap_count"`
	GoalGapIDs           []int64 `json:"goal_gap_ids,omitempty"`
	GoalWaitingOnly      int     `json:"goal_waiting_only_count"`
	BlockedGoalCount     int     `json:"blocked_goal_count"`
	BlockedGoalIDs       []int64 `json:"blocked_goal_ids,omitempty"`
	CapabilityAccess     int     `json:"capability_access"`
	CapabilityCredential int     `json:"capability_credential"`
	CapabilityFoothold   int     `json:"capability_foothold"`
	CapabilityInfo       int     `json:"capability_info"`
	CapabilityBottleneck bool    `json:"capability_bottleneck"`
}

func computeIdleWorkers(workers, running, claimable int) int {
	if workers <= 0 {
		return 0
	}
	idle := workers - running - claimable
	if idle < 0 {
		return 0
	}
	return idle
}

// computeBreadthDeficit is a pure view of "we have parallel capacity but only one
// live route". It does not force an intent; it only tells the Planner when the
// scheduler's breadth reserve has no candidate to promote.
func computeBreadthDeficit(workers, reserve, liveRoutes, dominantLive, idleWorkers int) int {
	if reserve <= 0 || liveRoutes == 0 {
		return 0
	}
	maxPerRoute := workers - reserve
	if maxPerRoute < 1 {
		maxPerRoute = 1
	}
	if liveRoutes < 2 && (dominantLive >= maxPerRoute || idleWorkers > 0) {
		return 1
	}
	return 0
}

// computeBreadthState derives reserve/live-routes/dominant route and deficit from
// the same live route counts used by dispatch. Mechanims/risk_area are checked by
// the Planner semantically; this projection intentionally keys on route only.
func computeBreadthState(workers int, counts map[string]db.RouteLiveCount, idleWorkers int) (reserve, liveRoutes, dominantLive int, dominantRoute string, deficit int) {
	reserve = db.BreadthReserveSlots(workers)
	if reserve <= 0 || len(counts) == 0 {
		return reserve, 0, 0, "", 0
	}
	for route, c := range counts {
		live := c.Open + c.Running
		if live <= 0 {
			continue
		}
		liveRoutes++
		if live > dominantLive || (live == dominantLive && (dominantRoute == "" || route < dominantRoute)) {
			dominantLive = live
			dominantRoute = route
		}
	}
	deficit = computeBreadthDeficit(workers, reserve, liveRoutes, dominantLive, idleWorkers)
	return
}

// computeStandbyTarget returns the target number of claimable standby intents
// kept ready above active workers to prevent Planner turnaround bubbles.
func computeStandbyTarget(workers int, focusMode string) int {
	if workers <= 0 {
		workers = 4
	}
	if strings.EqualFold(strings.TrimSpace(focusMode), db.ExploreModeDeepen) {
		return clampInt(workers/2, 1, 2)
	}
	return clampInt(workers, 1, 4)
}

// computeStandbyDeficit computes remaining standby buffer shortfall after any
// claimable items first backfill currently unoccupied worker slots.
func computeStandbyDeficit(workers, running, claimable, standbyTarget int) int {
	if standbyTarget <= 0 {
		return 0
	}
	emptySlots := 0
	if workers > running {
		emptySlots = workers - running
	}
	standbyAvailable := claimable - emptySlots
	if standbyAvailable < 0 {
		standbyAvailable = 0
	}
	if standbyAvailable >= standbyTarget {
		return 0
	}
	return standbyTarget - standbyAvailable
}

func (t *ToolSet) frontierBudgetSnapshot() (frontierBudgetInfo, error) {
	softCap, hardCap := t.frontierBudgetCaps()
	focusMode := db.ExploreModeExplore
	if t != nil && t.ts != nil {
		if focus, ferr := t.ts.GetExplorationFocus(); ferr == nil && strings.TrimSpace(focus.Mode) != "" {
			focusMode = focus.Mode
		}
	}
	workers := t.effectiveWorkerConcurrency()
	standbyTarget := computeStandbyTarget(workers, focusMode)
	info := frontierBudgetInfo{
		Workers:       workers,
		FocusMode:     focusMode,
		StandbyTarget: standbyTarget,
		SoftCap:       softCap,
		HardCap:       hardCap,
	}
	if t == nil || t.ts == nil {
		info.IdleWorkers = computeIdleWorkers(info.Workers, 0, 0)
		info.StandbyDeficit = computeStandbyDeficit(info.Workers, 0, 0, info.StandbyTarget)
		return info, nil
	}
	snap, err := t.ts.IntentDispatchSnapshot()
	if err != nil {
		return info, err
	}
	_, exploreClaimable := snap.ExploreWorkCounts()
	info.Claimable = exploreClaimable
	info.OpenTotal = snap.Open
	info.Running = snap.Running
	info.ValidationRunning = snap.ValidationRunning
	info.ValidationClaimable = snap.ValidationClaimable
	if cveStats, cerr := t.ts.CVEIntentStats(); cerr == nil {
		info.CVERunning = cveStats.CVERunning
		info.CVEClaimable = cveStats.CVEClaimable
		info.CVELive = cveStats.CVELive
		info.NonCVELive = cveStats.NonCVELive
	}
	info.IdleWorkers = computeIdleWorkers(info.Workers, snap.Running, exploreClaimable)
	info.StandbyDeficit = computeStandbyDeficit(info.Workers, snap.Running, exploreClaimable, info.StandbyTarget)
	info.Overloaded = exploreClaimable >= softCap
	info.AtHardCap = exploreClaimable >= hardCap
	if parked, perr := t.ts.CountDeferredParkedIntents(); perr == nil {
		info.PausedDeferred = parked
	}
	// Same starving definition as dispatch (see starvingOpenGoalStates):
	// capability goals only count productive capability yields, ordinary goals
	// count any yield. One helper feeds both the count and the ids.
	if ids, gerr := t.ts.OpenGoalGapIDs(8); gerr == nil {
		info.GoalGapIDs = ids
	}
	if n, gerr := t.ts.CountStarvingGoals(); gerr == nil {
		info.GoalGapCount = n
	}
	if n, gerr := t.ts.CountOpenGoalsWaitingOnly(); gerr == nil {
		info.GoalWaitingOnly = n
	}
	if ids, gerr := t.ts.OpenBlockedGoalIDs(8); gerr == nil {
		info.BlockedGoalIDs = ids
	}
	if n, gerr := t.ts.CountBlockedGoals(); gerr == nil {
		info.BlockedGoalCount = n
	}
	if all, gerr := t.ts.ListByKind(db.KindGoal, 100); gerr == nil {
		ids := make([]int64, 0, len(all))
		for _, g := range all {
			if g != nil && g.State == "open" {
				ids = append(ids, g.ID)
			}
		}
		if cp, cerr := t.ts.GoalCapabilityProgress(ids); cerr == nil {
			for _, c := range cp {
				// Only host-verifiable objects count as capability evidence:
				// confirmed high/critical findings replace the old fact-`access`
				// proxy that was cleared by mere reachability observations.
				info.CapabilityAccess += c.HighFindings
				info.CapabilityCredential += c.Credentials
				info.CapabilityFoothold += c.Footholds
				info.CapabilityInfo += c.InfoFacts + c.ClueFacts
				if c.Gap {
					info.CapabilityBottleneck = true
				}
			}
		}
	}
	if counts, cerr := t.ts.LiveRouteIntentCounts(); cerr == nil {
		reserve, liveRoutes, dominantLive, dominantRoute, deficit := computeBreadthState(info.Workers, counts, info.IdleWorkers)
		info.BreadthReserve = reserve
		info.BreadthLiveRoutes = liveRoutes
		info.BreadthDominantRoute = dominantRoute
		info.BreadthDominantLive = dominantLive
		info.BreadthDeficit = deficit
		if deficit > 0 {
			info.BreadthReason = fmt.Sprintf("只有 %d 条活跃路线（主导 %s 有 %d 条 live）；当前 %d 个 Worker 下应保留至少 1 条不同 route/mechanism 的次优方向", liveRoutes, dominantRoute, dominantLive, info.Workers)
		}
		if info.GoalGapCount > 0 {
			// A goal gap is an additional priority, not a global breadth switch.
			// Keep BreadthDeficit visible so one waiting-only/zero-branch goal
			// cannot silently stop independent exploration.
			if info.BreadthReason != "" {
				info.BreadthReason += "；"
			}
			info.BreadthReason += fmt.Sprintf("同时有 %d 个目标缺口：先补缺口目标，但不要停掉独立广度", info.GoalGapCount)
		}
	}
	return info, nil
}

func (b frontierBudgetInfo) toMap() map[string]any {
	m := map[string]any{
		"claimable":               b.Claimable,
		"open_total":              b.OpenTotal,
		"running":                 b.Running,
		"idle_workers":            b.IdleWorkers,
		"paused_deferred":         b.PausedDeferred,
		"workers":                 b.Workers,
		"focus_mode":              b.FocusMode,
		"standby_target":          b.StandbyTarget,
		"standby_deficit":         b.StandbyDeficit,
		"soft_cap":                b.SoftCap,
		"hard_cap":                b.HardCap,
		"overloaded":              b.Overloaded,
		"at_hard_cap":             b.AtHardCap,
		"validation_running":      b.ValidationRunning,
		"validation_claimable":    b.ValidationClaimable,
		"cve_running":             b.CVERunning,
		"cve_claimable":           b.CVEClaimable,
		"cve_live":                b.CVELive,
		"non_cve_live":            b.NonCVELive,
		"breadth_reserve":         b.BreadthReserve,
		"breadth_live_routes":     b.BreadthLiveRoutes,
		"breadth_dominant_route":  b.BreadthDominantRoute,
		"breadth_dominant_live":   b.BreadthDominantLive,
		"breadth_deficit":         b.BreadthDeficit,
		"goal_gap_count":          b.GoalGapCount,
		"goal_waiting_only_count": b.GoalWaitingOnly,
		"blocked_goal_count":      b.BlockedGoalCount,
		"capability_access":       b.CapabilityAccess,
		"capability_credential":   b.CapabilityCredential,
		"capability_foothold":     b.CapabilityFoothold,
		"capability_info":         b.CapabilityInfo,
		"capability_bottleneck":   b.CapabilityBottleneck,
	}
	if len(b.GoalGapIDs) > 0 {
		m["goal_gap_ids"] = b.GoalGapIDs
	}
	if len(b.BlockedGoalIDs) > 0 {
		m["blocked_goal_ids"] = b.BlockedGoalIDs
	}
	if b.BreadthReason != "" {
		m["breadth_reason"] = b.BreadthReason
	}
	cveSkew := b.CVELive > 0 && (b.NonCVELive == 0 || b.CVELive >= max(2, b.Workers/2))
	switch {
	case b.AtHardCap:
		m["recommendation"] = "队列已达硬上限：请先用 reprioritize_intents 调整优先级或清理不再推进的旧分支，再补充新的高价值方向。"
	case b.IdleWorkers > 0 && (b.CapabilityBottleneck || b.GoalGapCount > 0):
		rec := fmt.Sprintf(
			"当前尚有 %d 个空闲 Worker 槽位且目标尚未破局（running=%d, claimable=%d, workers=%d, goal_gap=%d）：请用满并发，围绕目标同时铺开多条机理完全不同的发散攻击假设（覆盖不同入口/协议/认证越权/业务逻辑/注入解析/配置缺陷），切忌只盯着单一浅层方向或 0 新增空转。",
			b.IdleWorkers, b.Running, b.Claimable, b.Workers, b.GoalGapCount,
		)
		if cveSkew {
			rec += fmt.Sprintf("（注意：当前活跃队列偏重已知 CVE cve_live=%d / non_cve_live=%d，即使已识别精确 CMS 版本，也请把空闲并发优先投向不依赖 CMS 核心版本的自定义接口、鉴权越权、业务逻辑、伴生服务与配置实测。）", b.CVELive, b.NonCVELive)
		}
		m["recommendation"] = rec
	case b.IdleWorkers > 0:
		rec := fmt.Sprintf(
			"当前尚有 %d 个空闲 Worker 槽位（running=%d, claimable=%d, workers=%d, paused_deferred=%d, standby_target=%d）：目标未达成时请积极用满并发，围绕目标铺开多条本质不同的独立攻击假设、未测入口或恢复 paused_deferred 支线；若已有线索自然分叉出高信号下一跳，补满空闲后可顺带预留 1–%d 条高优待领缓冲。",
			b.IdleWorkers, b.Running, b.Claimable, b.Workers, b.PausedDeferred, b.StandbyTarget, b.StandbyTarget,
		)
		if cveSkew {
			rec += fmt.Sprintf("（注意：当前活跃队列偏重已知 CVE cve_live=%d / non_cve_live=%d，请把空闲并发优先投向不依赖 CMS 核心版本的自定义功能面、接口鉴权、业务逻辑、其他端口服务与配置缺陷。）", b.CVELive, b.NonCVELive)
		}
		m["recommendation"] = rec
	case b.Overloaded:
		m["recommendation"] = fmt.Sprintf(
			"当前待领队列较充裕（claimable=%d, soft_cap=%d）：可按需用 reprioritize_intents 把最有突破潜力的方向排到队头；若发现新的独立高价值攻击思路仍可高优补充。",
			b.Claimable, b.SoftCap)
	case b.CapabilityBottleneck || b.GoalGapCount > 0:
		m["recommendation"] = fmt.Sprintf(
			"全部 Worker 均在忙，当前目标尚未取得高危/据点/凭据级突破（goal_gap=%d，capability_bottleneck=%v）：请审视在跑方向是否过于集中在单一浅层维度，准备与现有路线本质不同的下一跳突破假设以备换手推进。",
			b.GoalGapCount, b.CapabilityBottleneck)
	case b.StandbyDeficit > 0:
		m["recommendation"] = fmt.Sprintf(
			"全部 %d 个 Worker 均在忙，待领缓冲偏薄（running=%d, claimable=%d, focus_mode=%s, standby_target=%d, standby_deficit=%d）：若已验证事实或未检线索自然分叉出独立高信号下一跳，可顺带预留 1–%d 条高优待领缓冲减少换手空等。",
			b.Workers, b.Running, b.Claimable, b.FocusMode, b.StandbyTarget, b.StandbyDeficit, b.StandbyDeficit,
		)
	}
	return m
}

func (t *ToolSet) populatePortfolioSignals(out map[string]any) {
	if t == nil || t.ts == nil || out == nil {
		return
	}
	if focus, err := t.ts.GetExplorationFocus(); err == nil {
		out["exploration_focus"] = focus
	}
	if budget, err := t.frontierBudgetSnapshot(); err == nil {
		out["frontier_budget"] = budget.toMap()
		out["deferred_parked_total"] = budget.PausedDeferred
	}
	if card, err := t.ts.RouteScorecard(12); err == nil && len(card) > 0 {
		out["route_scorecard"] = card
	}
}

// openIntentWindow merges top-ranked claimable intents first (preserving real
// Best-First dispatch order) followed by any remaining open intents (e.g. strict
// blocked or tail items) up to limit.
func (t *ToolSet) openIntentWindow(limit int) []*db.Node {
	if t == nil || t.ts == nil || limit <= 0 {
		return nil
	}
	fr, _ := t.ts.FrontierForConcurrency(limit, t.effectiveWorkerConcurrency())
	openNodes, _ := t.ts.ListByKindState(db.KindIntent, "open", limit*2)
	seen := make(map[int64]bool, len(fr))
	merged := make([]*db.Node, 0, limit)
	for _, n := range fr {
		if n == nil || seen[n.ID] {
			continue
		}
		seen[n.ID] = true
		merged = append(merged, n)
		if len(merged) >= limit {
			return merged
		}
	}
	for _, n := range openNodes {
		if n == nil || seen[n.ID] {
			continue
		}
		seen[n.ID] = true
		merged = append(merged, n)
		if len(merged) >= limit {
			break
		}
	}
	return merged
}

func (t *ToolSet) reprioritizeIntents() actool.CoreTool {
	return t.writeExpTool("reprioritize_intents",
		"批量动态调整排队中(open)或已暂缓(paused)意图的优先级与执行状态，让 Worker 集中算力打穿当前最优突破链，或暂缓/封存/恢复外围广度支线。\n"+
			"★ action='park'：将暂时让路的备选探索置为 paused(deferred_for_focus)，聚焦链结束或过期后可自动恢复；\n"+
			"★ action='retire'：将已否证或确认不再推进的支线永久封存为 paused(retired)，绝不会随焦点过期自动复活，仅允许显式 resume；\n"+
			"★ action='resume'：将 paused（含 deferred_for_focus 或 retired）意图恢复回 open；action='keep'(默认)：保留原状态并更新 priority(0-10)。\n"+
			"★ waiting（休眠等前置）只能 keep 调优先级或 retire 封存；resume 不会绕过 requires 门控，需先补齐前置或 drop_intent。\n"+
			"★ reason 必填，说明重排依据（如命中漏洞/战果聚焦，或封存低收益/已否证支线）。",
		obj(map[string]any{
			"items": map[string]any{
				"type":        "array",
				"description": "要调整的意图列表，至少 1 条。",
				"items": obj(map[string]any{
					"intent_id": idp("目标意图 id（open 或 paused）"),
					"priority":  intp("可选：新优先级 0-10（8-10=高危突破/深挖，5-7=常规，1-4=低优备用）"),
					"action":    str("可选：keep（仅调优优先级，默认）| park（暂缓让路，可自动恢复）| retire（永久封存，不自动复活）| resume（恢复排队）"),
				}, "intent_id"),
			},
			"reason":            str("为什么调整这批队列权重/状态（必填，进时间线审计）"),
			"expected_revision": intp("可选：提交所基于的黑板 revision；若期间黑板已变化则整批拒绝并提示冲突，避免按过期态势重排。"),
		}, "items", "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("reprioritize_intents 需要任务上下文"), nil
			}
			var a struct {
				Items []struct {
					IntentID json.RawMessage `json:"intent_id"`
					Priority *int            `json:"priority"`
					Action   string          `json:"action"`
				} `json:"items"`
				Reason           string `json:"reason"`
				ExpectedRevision *int64 `json:"expected_revision"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("reprioritize_intents 参数解析失败: " + err.Error()), nil
			}
			reason := strings.TrimSpace(a.Reason)
			if reason == "" {
				return actool.Errorf("reprioritize_intents: reason 必填"), nil
			}
			if len(a.Items) == 0 {
				return actool.Errorf("reprioritize_intents: items 不能为空"), nil
			}
			updates := make([]db.ReprioritizeIntentUpdate, 0, len(a.Items))
			for _, it := range a.Items {
				updates = append(updates, db.ReprioritizeIntentUpdate{
					IntentID: pid(it.IntentID),
					Priority: it.Priority,
					Action:   it.Action,
				})
			}
			var res []db.ReprioritizeIntentResult
			var err error
			if a.ExpectedRevision != nil && *a.ExpectedRevision > 0 {
				res, err = t.ts.BatchUpdateIntentsAtRevision(reason, *a.ExpectedRevision, updates)
			} else {
				res, err = t.ts.BatchUpdateIntents(reason, updates)
			}
			if err != nil {
				return actool.Errorf("reprioritize_intents: " + err.Error()), nil
			}
			changed := 0
			for _, r := range res {
				if r.Changed {
					changed++
				}
			}
			if changed > 0 {
				t.auditLootExec("reprioritize_intents",
					fmt.Sprintf("动态重排 %d 条意图权重/暂缓状态", changed), "理由："+reason)
				if t.notifyWorkers != nil {
					t.notifyWorkers()
				}
			}
			out := map[string]any{
				"updated": changed,
				"results": res,
			}
			if budget, berr := t.frontierBudgetSnapshot(); berr == nil {
				out["frontier_budget"] = budget.toMap()
			}
			return jsonResult(out)
		})
}

func (t *ToolSet) setExplorationFocus() actool.CoreTool {
	return t.writeExpTool("set_exploration_focus",
		"显式切换任务的探索模式与当前焦点路线/资产：\n"+
			"★ mode='explore'：广度探索期，按预算拓展不同机理与未测入口；\n"+
			"★ mode='deepen'：收敛深挖期，要求至少传入 focus_routes 或 focus_asset_ids 之一。调度器会大幅提高焦点路线/资产得分并压低无关泛侦察，集中全部 Worker 算力把已发现的突破口打穿。",
		obj(map[string]any{
			"mode":            str("explore | deepen"),
			"focus_routes":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "聚焦路线名列表（对应 contract.route / risk_area / asset:<id>）"},
			"focus_asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "聚焦资产 id 列表"},
			"focus_note":      str("可选：一句话说明当前为什么集中打穿这条链，或下一步到哪停止"),
			"reason":          str("切换模式或聚焦目标的依据（必填，进时间线审计）"),
		}, "mode", "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("set_exploration_focus 需要任务上下文"), nil
			}
			var a struct {
				Mode          string            `json:"mode"`
				FocusRoutes   []string          `json:"focus_routes"`
				FocusAssetIDs []json.RawMessage `json:"focus_asset_ids"`
				FocusNote     string            `json:"focus_note"`
				Reason        string            `json:"reason"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("set_exploration_focus 参数解析失败: " + err.Error()), nil
			}
			reason := strings.TrimSpace(a.Reason)
			mode := strings.ToLower(strings.TrimSpace(a.Mode))
			if reason == "" {
				return actool.Errorf("set_exploration_focus: reason 必填"), nil
			}
			if mode != db.ExploreModeExplore && mode != db.ExploreModeDeepen {
				return actool.Errorf("set_exploration_focus: mode 必须是 explore 或 deepen"), nil
			}
			focus := db.NormalizeExplorationFocus(db.ExplorationFocus{
				Mode:          mode,
				FocusRoutes:   a.FocusRoutes,
				FocusAssetIDs: pidList(a.FocusAssetIDs),
				FocusNote:     a.FocusNote,
				Reason:        reason,
			})
			if focus.Mode == db.ExploreModeDeepen && !focus.HasTargets() {
				return actool.Errorf("set_exploration_focus: mode='deepen' 时必须指定 focus_routes 或 focus_asset_ids"), nil
			}
			if focus.Mode == db.ExploreModeDeepen {
				// An explicit planner call is a re-confirmation: reset the continuous
				// deepen clock so a focus_review wake can genuinely renew the lease.
				focus.DeepenStartedAt = time.Now().UTC().Format(time.RFC3339)
			}
			if err := t.ts.SetExplorationFocus(focus); err != nil {
				return actool.Errorf("set_exploration_focus: " + err.Error()), nil
			}
			t.auditLootExec("set_exploration_focus",
				fmt.Sprintf("探索策略切换为 %s（routes=%v assets=%v）", focus.Mode, focus.FocusRoutes, focus.FocusAssetIDs),
				"理由："+reason)
			if t.notifyWorkers != nil {
				t.notifyWorkers()
			}
			out := map[string]any{"focus": focus}
			if budget, berr := t.frontierBudgetSnapshot(); berr == nil {
				out["frontier_budget"] = budget.toMap()
			}
			return jsonResult(out)
		})
}
