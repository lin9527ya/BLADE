package agent

import (
	"context"
	"encoding/json"
	"fmt"
	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/db"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func payloadAttempts(p map[string]any) int {
	switch v := p["attempts"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

func kindMap(ids []int64, kinds map[int64]string) map[string]string {
	out := map[string]string{}
	for _, id := range ids {
		if k := kinds[id]; k != "" {
			out[strconv.FormatInt(id, 10)] = k
		}
	}
	return out
}

func compactIntentContract(c map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"mechanism", "route"} {
		if v, ok := c[k]; ok {
			out[k] = v
		}
	}
	if v, ok := c["produces"]; ok {
		out["produces"] = v
	}
	if s, ok := c["acceptance"].(string); ok && strings.TrimSpace(s) != "" {
		out["acceptance"] = clipLine(s, 240)
	}
	return out
}

func compactIntents(ns []*db.Node, parentsOf, yieldsOf map[int64][]int64, kindMaps ...map[int64]string) []map[string]any {
	var kinds map[int64]string
	if len(kindMaps) > 0 {
		kinds = kindMaps[0]
	}
	out := make([]map[string]any, 0, len(ns))
	for _, n := range ns {
		var p map[string]any
		_ = json.Unmarshal(n.Payload, &p)
		m := map[string]any{"id": n.ID, "summary": p["summary"], "state": n.State}
		if n.State == "open" && !n.CreatedAt.IsZero() {
			m["waiting_minutes"] = ageMinutesStable(n.CreatedAt)
			m["priority"] = n.Priority
			if n.Schedule != nil {
				m["schedule"] = n.Schedule
			}
		} else if n.Priority > 0 {
			m["priority"] = n.Priority
		}
		if ik, _ := p["intent_kind"].(string); strings.TrimSpace(ik) != "" {
			m["intent_kind"] = ik
			if ik == db.IntentKindPlaybookValidation {
				for _, key := range []string{"playbook_id", "playbook_title", "playbook_card_kind", "technique_key", "goal_unlinked_reason"} {
					if v, ok := p[key]; ok && v != nil {
						m[key] = v
					}
				}
			}
		}
		if parkReason, _ := p["park_reason"].(string); strings.TrimSpace(parkReason) != "" {
			m["park_reason"] = parkReason
		}
		if ra, _ := p["risk_area"].(string); strings.TrimSpace(ra) != "" {
			m["risk_area"] = ra
		}
		if deps, ok := p["depends_on"]; ok {
			m["depends_on"] = deps
		}
		if mode, ok := p["depends_on_mode"].(string); ok && strings.TrimSpace(mode) != "" {
			m["depends_on_mode"] = mode
		}
		if n.Inherited {
			m["source_task_id"] = n.SourceTaskID
			m["inherited"] = true
		}
		// asset_ids is the structured "which assets this direction covers" signal for
		// dedup; fall back to legacy payload keys (target_ids plural, then target_id
		// single) so intents stored before the rename still surface their anchors.
		if tg, ok := p["asset_ids"]; ok && tg != nil {
			m["asset_ids"] = tg
		} else if tg, ok := p["target_ids"]; ok && tg != nil {
			m["asset_ids"] = tg
		} else if tg, ok := p["target_id"]; ok && tg != nil && tg != "" {
			m["asset_ids"] = []any{tg}
		}
		if ps := parentsOf[n.ID]; len(ps) > 0 {
			m["parents"] = ps // 上游：本意图派生自哪些节点（多个事实可共同产生一个意图）
			if kinds != nil {
				if pk := kindMap(ps, kinds); len(pk) > 0 {
					m["parent_kinds"] = pk // id→kind：分清 goal / fact / finding
				}
			}
		}
		if ys := yieldsOf[n.ID]; len(ys) > 0 {
			m["yields"] = ys // 下游：本意图产生了哪些事实/发现
			if kinds != nil {
				if yk := kindMap(ys, kinds); len(yk) > 0 {
					m["yield_kinds"] = yk // id→kind：分清 fact / finding / loot
				}
			}
		}
		// 领取次数供判断续跑背景；重试是否换方向由新证据与实际进度决定。
		if att := payloadAttempts(p); att > 0 {
			m["attempts"] = att
			if lo, _ := p["last_outcome"].(string); lo != "" {
				m["last_outcome"] = lo
			}
		}
		// 意图的假设与验收标准是可选研究信息，不是字段填写/字数验收门。
		if h, _ := p["hypothesis"].(string); strings.TrimSpace(h) != "" {
			m["hypothesis"] = clipLine(h, 200)
		}
		if sc, _ := p["success_criteria"].(string); strings.TrimSpace(sc) != "" {
			m["success_criteria"] = clipLine(sc, 200)
		}
		if stop, _ := p["stop_condition"].(string); strings.TrimSpace(stop) != "" {
			m["stop_condition"] = clipLine(stop, 160)
		}
		if p["evidence_meta"] != nil {
			m["evidence_meta"] = p["evidence_meta"]
		}
		if cp, ok := compactIntentCheckpoint(p["checkpoint"]); ok {
			m["checkpoint"] = cp
		}
		if res, ok := compactIntentResult(p["result"]); ok {
			m["result"] = res
		}
		if n.LogicalSessionID != "" {
			m["logical_session_id"] = n.LogicalSessionID
			m["execution_generation"] = fmt.Sprint(n.ExecutionGeneration)
		}
		// 重启续跑标记必须让规划者看见：否则一条“被中断、等 worker 续跑”的
		// open 意图和普通陈旧队列长得一样，容易被 drop_intent 清掉。
		if resume, _ := p["resume_after_restart"].(bool); resume {
			m["resume_after_restart"] = true
			if slot, ok := p["resume_slot"].(float64); ok && slot > 0 {
				m["resume_slot"] = int(slot)
			}
		}
		if c, ok := p["contract"].(map[string]any); ok && len(c) > 0 {
			m["contract"] = compactIntentContract(c)
		}
		if r, _ := p["route"].(string); strings.TrimSpace(r) != "" {
			m["route"] = strings.TrimSpace(r)
		}
		out = append(out, m)
	}
	return out
}

// --- read tools (planner + worker) ---

func (t *ToolSet) graphOverview() actool.CoreTool {
	return t.readExpTool("graph_overview",
		"探索态势。默认返回有界黑板视图（真实总数与窗口分离、活动意图/最近知识/路线/增量事件）；detail=true 返回完整态势（字段多、token 高，需要折叠区/继承任务/AD 图等时用）。",
		obj(map[string]any{
			"detail":        map[string]any{"type": "boolean", "description": "true=完整态势；默认 false=有界黑板视图"},
			"change_cursor": str("真实变更游标ev1，覆盖旧节点更新/删除、边和证据；用上次change_cursor，跨任务拒绝，过期需resync"),
			"limit":         intp("变更窗口 1..100，默认 20"),
		}),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var a struct {
				ChangeCursor string `json:"change_cursor"`
				Detail       bool   `json:"detail"`
				Limit        int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &a)
			if a.Detail {
				return jsonResult(t.graphOverviewData())
			}
			if !t.useBoundedView() {
				return jsonResult(t.graphOverviewData()) // 关闭有界视图：默认即全量
			}
			return jsonResult(t.blackboardViewData(a.Limit, a.ChangeCursor))
		})
}

func (t *ToolSet) blackboardView() actool.CoreTool {
	return t.readExpTool("blackboard_view",
		"有界黑板视图：真实总数、活动意图（含 contract）、最近知识、路线聚合与增量事件。窗口不是全量；更早的详情用 graph_overview(detail=true) / list_facts / list_worker_traces 翻页。",
		obj(map[string]any{
			"change_cursor": str("真实变更游标ev1，覆盖旧节点更新/删除、边和证据；用上次change_cursor，跨任务拒绝，过期需resync"),
			"limit":         intp("变更窗口 1..100，默认 20"),
		}),
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var a struct {
				ChangeCursor string `json:"change_cursor"`
				Limit        int    `json:"limit"`
			}
			_ = json.Unmarshal(raw, &a)
			return jsonResult(t.blackboardViewData(a.Limit, a.ChangeCursor))
		})
}

// recentDoneCap 是态势里 recent_done_intents 的窗口。
//
// 12 太小：上百意图的任务里已结束意图有 50~80 条，12 条窗口之外的既不在折叠摘要里、
// 也不在常规视野里，planner 会把试过的方向当新方向重派（实测任务 5：86 条已结束，
// 62% 不在任何可见窗口）。30 条覆盖绝大多数任务；更旧的用 list_worker_traces 翻页。
const recentDoneCap = 30

// 折叠区意图索引的体积上限：摘要截 60 字、最多 100 条。超出只给计数——上百条意图的
// 任务里，全量索引会挤占真正有用的态势内容，更旧的走 list_worker_traces。
//
// 60 字的依据（实测任务 6 的 45 条折叠意图）：
//
//	摘要 40 字 → 3.7k 字符；60 字 → 4.6k；80 字 → 5.5k；100 字 → 6.4k
//
// 60 字已能写清「对哪个入口、做什么测试」；再长主要是结论细节，那些看 expand_digest
// 更合适。按 100 条上限估算，最坏约 1 万字符（≈3–4k token）/轮。
const (
	foldedIntentSummaryMax = 60
	foldedIntentsCap       = 100
)

// recentFactsCap 是态势里 recent_facts 的窗口。它只是「最新一窗」，不是全部——
// 超过窗口时概览会给出 recent_facts_next_before，让 planner 用 list_facts 接着翻。
const recentFactsCap = 20

// graphOverviewData computes the distilled situational snapshot shared by the
// graph_overview tool and the planner's wake-up prompt (which pre-injects it so
// the model needn't spend a turn calling the tool — every plan round starts with
// an empty context and always needs this first).
func (t *ToolSet) graphOverviewData() map[string]any {
	return t.snapshotProjection(func(view *ToolSet) map[string]any {
		out := view.graphOverviewDataInternal()
		view.populateRouteAProjection(out)
		view.projectionContract(out)
		if version, err := view.ts.BlackboardVersion(context.Background()); err == nil {
			out["revision"] = version.RevisionString()
			out["change_cursor"] = version.Cursor()
		}
		return out
	})
}

// graphOverviewDataForWorker returns a lean worker-tailored situational slice
// omitting planner-only scheduling queues, cold-graph digests, and full history.
func (t *ToolSet) graphOverviewDataForWorker() map[string]any {
	return t.snapshotProjection(func(view *ToolSet) map[string]any {
		return view.workerSituationData()
	})
}

// blackboardViewData is the bounded read-side projection used by the planner's
// pre-fetched situation block and the blackboard_view tool. It keeps the real
// totals separate from display windows, adds revision/event cursor/route
// aggregation, and drops bulky derived sections that are one detail call away.
func (t *ToolSet) blackboardViewData(limit int, cursor ...string) map[string]any {
	return t.blackboardViewInternal(limit, false, cursor...)
}

// blackboardDeltaData builds a lightweight incremental projection for warm Planner
// hot sessions whose Turn 1 already holds the full baseline snapshot. Falls back
// seamlessly to the full view when change history requires a resync.
func (t *ToolSet) blackboardDeltaData(limit int, cursor ...string) map[string]any {
	return t.blackboardViewInternal(limit, true, cursor...)
}

func (t *ToolSet) blackboardViewInternal(limit int, deltaOnly bool, cursor ...string) map[string]any {
	if !t.ts.InReadSnapshot() {
		return t.snapshotProjection(func(view *ToolSet) map[string]any {
			return view.blackboardViewInternal(limit, deltaOnly, cursor...)
		})
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	var changeCursor string
	if len(cursor) > 0 {
		changeCursor = cursor[0]
	}
	version, verr := t.ts.BlackboardVersion(context.Background())
	cacheKey := ""
	if verr == nil {
		cacheKey = fmt.Sprintf("%d|%d|%s|%s|%d|%t|%s|%d", t.ts.ID(), t.taskID, t.worker, version.Epoch, version.Revision, deltaOnly, changeCursor, limit)
		if cached := projectionCacheGet(cacheKey); cached != nil {
			t.overlayExternalProjection(cached, deltaOnly)
			return cached
		}
	}
	changes, cerr := t.ts.BlackboardChanges(context.Background(), changeCursor, limit)
	if cerr != nil {
		return map[string]any{"read_status": db.ReadStatus{State: "unknown"}, "error": cerr.Error()}
	}
	if deltaOnly && !changes.Resync {
		out := t.blackboardDeltaCore(limit, changes)
		applyProjectionBudget(out)
		markTruncatedSections(out)
		if cacheKey != "" && out["error"] == nil {
			projectionCachePut(cacheKey, out)
		}
		return out
	}
	// Full bounded path: used on Turn 1, explicit full view, resync, and every 5th reconcile round.
	out := t.graphOverviewDataInternalWithAttention(true)
	// Capture totals, full route aggregation, and compact related_tasks summary
	// BEFORE pruning/truncating display windows so routes reflect the true graph
	// rather than only the truncated window.
	totals := map[string]any{}
	if states, err := t.ts.CountIntentStates(); err == nil {
		// deleted 是规划者主动丢弃的方向：保留在任务页/播报板审计，但不进入
		// planner 的活跃意图摘要计数。
		delete(states, db.StateIntentDeleted)
		totals["intents"] = states
	}
	if v, ok := out["facts"]; ok {
		totals["facts"] = v
	}
	if v, ok := out["findings_total"]; ok {
		totals["findings"] = v
	}
	if v, ok := out["findings_confirmed_total"]; ok {
		totals["confirmed_findings"] = v
	}
	if v, ok := out["footholds_total"]; ok {
		totals["footholds"] = v
	}
	if v, ok := out["credentials_total"]; ok {
		totals["credentials"] = v
	}
	if v, ok := out["edges_total"]; ok {
		totals["edges"] = v
	}
	if v, ok := out["frontier_open"]; ok {
		totals["open_intents"] = v
	}
	if v, ok := out["done_intents_total"]; ok {
		totals["done_intents"] = v
	}
	if v, ok := out["claimable_intents"]; ok {
		totals["claimable"] = v
	}
	routes := blackboardRoutes(out)
	// blackboardRoutes only sees graphOverview's capped intent window. Replace the
	// counts with a full graph GROUP BY so a long-running route cannot disappear
	// from the route fairness view just because its recent intents fell outside the
	// display window. Local summaries are merged back when available.
	if stats, rerr := t.ts.RouteDistribution(20); rerr == nil && len(stats) > 0 {
		local := map[string]map[string]any{}
		for _, r := range routes {
			if name, ok := r["route"].(string); ok {
				local[name] = r
			}
		}
		global := make([]map[string]any, 0, len(stats))
		for _, st := range stats {
			m := map[string]any{
				"route": st.Route, "intents": st.Intents, "open": st.Open,
				"running": st.Running, "done": st.Done,
			}
			if l := local[st.Route]; l != nil {
				if recent, ok := l["recent"]; ok {
					m["recent"] = recent
				}
			}
			global = append(global, m)
		}
		routes = global
	}
	var relatedSummary []map[string]any
	if rt, ok := out["related_tasks"].([]map[string]any); ok {
		totals["related_tasks"] = len(rt)
		totals["related_tasks_total"] = len(rt)
		for _, item := range rt {
			if len(relatedSummary) >= 8 {
				break
			}
			brief := map[string]any{}
			for _, field := range []string{"task_id", "name", "description", "findings_total", "footholds_total", "credentials_total", "facts"} {
				if v, exists := item[field]; exists {
					brief[field] = v
				}
			}
			if len(brief) > 0 {
				relatedSummary = append(relatedSummary, brief)
			}
		}
	}

	// Bulky/derived sections stay available through graph_overview(detail=true).
	for _, k := range []string{
		"folded_facts", "folded_intents", "folded_intents_note",
		"related_tasks", "cold_digests_more",
	} {
		delete(out, k)
	}
	if len(relatedSummary) > 0 {
		out["related_tasks_summary"] = relatedSummary
	}
	t.populatePortfolioSignals(out)
	truncateMaps := func(key string, n int) {
		if arr, ok := out[key].([]map[string]any); ok && len(arr) > n {
			out[key] = arr[:n]
		}
	}
	truncateMaps("open_intents", 16)
	truncateMaps("running_intents", 10)
	truncateMaps("paused_intents", 8)
	truncateMaps("recent_done_intents", 12)
	truncateMaps("recent_facts", 20)
	truncateMaps("finding_list", 15)
	truncateMaps("footholds", 10)
	truncateMaps("credentials", 10)
	truncateMaps("cold_digests", 5)
	truncateMaps("hints", 20)
	truncateMaps("goals", 20)
	for _, key := range []string{"matching_playbooks", "matching_cves", "company_knowledge"} {
		if arr, ok := out[key].([]string); ok && len(arr) > 5 {
			out[key] = arr[:5]
		}
	}

	out["totals"] = totals
	out["routes"] = routes
	// The revision change feed is the only incremental cursor; the old node-id
	// cursor could not see updates to existing nodes and is gone.
	bbMeta := map[string]any{
		"revision": changes.Revision,
	}
	out["blackboard"] = bbMeta
	out["changes"] = changes.Changes
	out["revision"] = changes.Revision
	out["change_cursor"] = changes.Cursor
	out["changes_status"] = changes.Status
	out["resync_required"] = changes.Resync
	t.populateRouteAProjection(out)
	t.projectionContract(out)
	applyProjectionBudget(out)
	markTruncatedSections(out)
	if cacheKey != "" && out["error"] == nil {
		projectionCachePut(cacheKey, out)
	}
	return out
}

func primaryParentIDValue(value any) int64 {
	raw, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	var parents []json.RawMessage
	if json.Unmarshal(raw, &parents) != nil {
		return 0
	}
	var first int64
	for _, raw := range parents {
		if id := pid(raw); id > 0 && (first == 0 || id < first) {
			first = id
		}
	}
	return first
}

// blackboardRoutes groups the visible intents by contract.route (falling back to
// risk_area) so the planner can see which chains are open/running/done without
// reading every intent. The summaries are intentionally bounded.
func blackboardRoutes(overview map[string]any) []map[string]any {
	type routeGroup struct {
		route     string
		intents   int
		open      int
		running   int
		done      int
		summaries []map[string]any
	}
	groups := map[string]*routeGroup{}
	order := []string{}
	add := func(items []map[string]any) {
		for _, it := range items {
			route := ""
			if c, ok := it["contract"].(map[string]any); ok {
				route, _ = c["route"].(string)
			}
			if strings.TrimSpace(route) == "" {
				route, _ = it["risk_area"].(string)
			}
			if strings.TrimSpace(route) == "" {
				route, _ = it["route"].(string)
			}
			if strings.TrimSpace(route) == "" {
				if aid := firstAssetIDValue(it["asset_ids"]); aid > 0 {
					route = fmt.Sprintf("asset:%d", aid)
				}
			}
			if strings.TrimSpace(route) == "" {
				if pid := primaryParentIDValue(it["parents"]); pid > 0 {
					route = fmt.Sprintf("parent:%d", pid)
				}
			}
			if strings.TrimSpace(route) == "" {
				route = "unrouted"
			}
			route = strings.TrimSpace(route)
			g := groups[route]
			if g == nil {
				g = &routeGroup{route: route}
				groups[route] = g
				order = append(order, route)
			}
			g.intents++
			switch it["state"] {
			case "open":
				g.open++
			case "running":
				g.running++
			case "paused":
				g.open++
			default:
				g.done++
			}
			if len(g.summaries) < 3 {
				summary, _ := it["summary"].(string)
				g.summaries = append(g.summaries, map[string]any{
					"id": it["id"], "state": it["state"], "summary": clipLine(summary, 80),
				})
			}
		}
	}
	for _, key := range []string{"open_intents", "running_intents", "paused_intents", "recent_done_intents"} {
		items, _ := overview[key].([]map[string]any)
		add(items)
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := groups[order[i]], groups[order[j]]
		if a.intents != b.intents {
			return a.intents > b.intents
		}
		return a.route < b.route
	})
	out := make([]map[string]any, 0, len(order))
	for _, route := range order {
		if len(out) >= 15 {
			break
		}
		g := groups[route]
		out = append(out, map[string]any{
			"route": g.route, "intents": g.intents,
			"open": g.open, "running": g.running, "done": g.done,
			"recent": g.summaries,
		})
	}
	return out
}

func firstAssetIDValue(raw any) int64 {
	switch ids := raw.(type) {
	case []int64:
		if len(ids) > 0 && ids[0] > 0 {
			return ids[0]
		}
	case []any:
		if len(ids) > 0 {
			switch v := ids[0].(type) {
			case float64:
				if int64(v) > 0 {
					return int64(v)
				}
			case int64:
				if v > 0 {
					return v
				}
			case int:
				if v > 0 {
					return int64(v)
				}
			case string:
				if id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && id > 0 {
					return id
				}
			}
		}
	}
	return 0
}

// graphHealth 是图体检的轻量摘要：每 30 秒最多跑一次 AuditGraph（8 类检查），
// 把问题计数与最严重的几条带进态势。没有它，依赖环/饥饿/死依赖只在启动日志里。
type graphHealthEntry struct {
	at   time.Time
	data map[string]any
}

var graphHealthCache sync.Map // exploration id → graphHealthEntry

// DeleteGraphHealth clears cached health stats when a task/exploration is removed.
func DeleteGraphHealth(expID int64) {
	if expID > 0 {
		graphHealthCache.Delete(expID)
	}
}

func (t *ToolSet) graphHealth() map[string]any {
	if t.ts == nil {
		return nil
	}
	key := t.ts.ID()
	if v, ok := graphHealthCache.Load(key); ok && !t.ts.InReadSnapshot() {
		if e, ok := v.(graphHealthEntry); ok && time.Since(e.at) < 30*time.Second {
			return e.data
		}
	}
	rep, err := t.ts.AuditGraph()
	if err != nil || rep == nil || len(rep.Counts) == 0 {
		return nil
	}
	total := 0
	for _, n := range rep.Counts {
		total += n
	}
	data := map[string]any{"issues": total, "counts": rep.Counts, "read_status": db.ReadSetStatus(int64(total), len(rep.Issues), "audit_graph"), "cycle_unit": "cyclic_strongly_connected_component"}
	if len(rep.Issues) > 0 {
		n := len(rep.Issues)
		if n > 3 {
			n = 3
		}
		list := make([]map[string]any, 0, n)
		for _, is := range rep.Issues[:n] {
			list = append(list, map[string]any{"code": is.Code, "severity": is.Severity, "detail": clipLine(is.Detail, 160)})
		}
		data["top"] = list
	}
	if !t.ts.InReadSnapshot() {
		graphHealthCache.Store(key, graphHealthEntry{at: time.Now(), data: data})
	}
	return data
}

func (t *ToolSet) graphOverviewDataInternal() map[string]any {
	return t.graphOverviewDataInternalWithAttention(true)
}

// graphOverviewDataInternalWithAttention is the same projection without the
// planner-only attention recall queries for worker runs: those queries are cheap
// but pointless when the resulting keys are stripped immediately afterwards.
func (t *ToolSet) graphOverviewDataInternalWithAttention(attention bool) map[string]any {
	out := map[string]any{}
	// goals/hints folded in so the planner needn't call list_goals/list_hints
	// each round. Goals now carry their structural coverage (linked intents and
	// proves edges) so the planner can see which goal is actually being served.
	t.populateGoalsAndHints(out, 100)
	// P23 公司级知识：同公司其它任务沉淀的已确认结论（只读背景）。**刻意不与本任务图混同**：
	// "别的任务测过 X"不等于"本任务测过 X"，所以单独一段 + 一句说明，不参与本任务去重。
	if ks := t.companyKnowledgeRows(); len(ks) > 0 {
		lines := make([]string, 0, len(ks))
		for _, k := range ks {
			lines = append(lines, renderKnowledgeLine(k))
		}
		out["company_knowledge"] = lines
		out["company_knowledge_note"] = "同公司他任务只读先验，不代表本任务已测过"
	}
	// 指纹打法库（全局）：本任务范围内出现的技术栈/favicon 命中过哪些"同类目标打穿"的打法。
	// 与上面公司知识的分工：那个按客户、这个是跨客户的**指纹匹配**；同样只作先验——
	// 历史命中不等于目标有洞，动手前仍要确认指纹一致并实际触发。
	if t.as != nil && t.taskID > 0 {
		if lines := t.playbookLines(); len(lines) > 0 {
			out["matching_playbooks"] = lines
			out["matching_playbooks_note"] = "指纹匹配先验（非证据）；详情查 lookup_playbooks，验证后 record_playbook_feedback"
		}
	}
	// CVE 库：按本任务范围内资产的指纹/产品/版本匹配。只展示精确版本或强指纹的
	// 高置信度旁路线索，不让无版本猜测抢占目标自身功能实测主航道。
	if t.as != nil && t.taskID > 0 {
		if matches, err := t.as.MatchCVEsForTask(t.taskID, 6); err == nil {
			if filtered := highConfidenceCVEMatches(matches, 2); len(filtered) > 0 {
				lines := make([]string, 0, len(filtered))
				for _, m := range filtered {
					lines = append(lines, renderCVEMatchLine(m))
				}
				out["matching_cves"] = lines
				out["matching_cves_note"] = "高置信度精确版本/强指纹 CVE 旁路线索（非证据，不替代目标自身功能/行为实测）；详情查 lookup_cves"
			}
		}
	}
	t.populateAttackSurfaceSummary(out)
	// Edge total comes from COUNT(*), while parent/yield/fact/loot lineage for
	// displayed windows uses scoped SQL edge queries instead of truncating at 5000 edges.
	if total, eerr := t.ts.CountEdges(); eerr == nil {
		out["edges_total"] = total
	}
	// cold-digest §6: members folded into an active digest are shown via cold_digests
	// (below), not the flat recent_* lists. `covered` maps member id → its digest id.
	// §6 render-time revival check: a covered member that has become hot again (a new
	// intent derived from it) must reappear this round — so `hidden` folds a member out
	// only when it is covered AND still cold.
	covered, _ := t.ts.CoveredMembers()
	// Render-time hot set (ancestor of a live intent / fact under a live intent).
	// §6 revival check: a covered member that revived (now hot) must NOT stay folded
	// — hidden() only folds a member out when it is covered AND still cold. Computed
	// in SQL from edge structure alone; nil map degrades safely.
	var hotAtRender map[int64]bool
	if hot, err := t.ts.HotNodeIDs(); err == nil {
		hotAtRender = hot
	}
	hidden := func(id int64) bool { _, c := covered[id]; return c && !hotAtRender[id] }
	const openIntentsCap = 30
	fr, _ := t.ts.FrontierForConcurrency(db.DispatchBatchSize, t.effectiveWorkerConcurrency()) // 与真实派发同一广度顺位；真实总数见 frontier_open
	all, _ := t.ts.ListByKind(db.KindIntent, 300)
	scores := map[int64]*db.IntentScheduleExplanation{}
	order := []int64{}
	for _, n := range fr {
		scores[n.ID] = n.Schedule
		order = append(order, n.ID)
	}
	for _, n := range all {
		n.Schedule = scores[n.ID]
	}
	out["dispatch_order"] = order
	if total, ierr := t.ts.CountByKindExcludingState(db.KindIntent, db.StateIntentDeleted); ierr == nil {
		out["intents_total"] = total
		if total > len(all) {
			out["intents_window_note"] = fmt.Sprintf("意图列表只取最新 %d 条（共 %d 条）；更旧的用 list_worker_traces 翻页。", len(all), total)
		}
	}
	// 展示用「全部 open」而不是 frontier：被前置挡住的意图**也是 planner 要看见的**
	// ——它得知道"我派了、但它在等谁"，否则只会反复重派或以为系统没跑。
	// 排序与生产调度对齐：已进入 rankedFrontier 的队头按 dispatch rank 排最前，其余按 priority/id 兜底。
	rankOf := make(map[int64]int, len(order))
	for i, id := range order {
		rankOf[id] = i + 1
	}
	var openIntents []*db.Node
	for _, n := range all {
		// 自动打法验证是独立辅助队列（priority 6，可能成百张）；不塞进 open_intents
		// 展示窗口，避免 #500 张验证卡把普通探索方向挤出前 30 行。数量在
		// validation_*_intents 字段单独给出，worker 仍会按配额消化。
		if n.State == "open" && !db.IntentIsPlaybookValidation(n) {
			openIntents = append(openIntents, n)
		}
	}
	sort.SliceStable(openIntents, func(i, j int) bool {
		ri, rj := rankOf[openIntents[i].ID], rankOf[openIntents[j].ID]
		if (ri > 0) != (rj > 0) {
			return ri > 0
		}
		if ri > 0 && rj > 0 && ri != rj {
			return ri < rj
		}
		if openIntents[i].Priority != openIntents[j].Priority {
			return openIntents[i].Priority > openIntents[j].Priority
		}
		return openIntents[i].ID < openIntents[j].ID
	})
	if len(openIntents) > openIntentsCap {
		openIntents = openIntents[:openIntentsCap]
	}
	var running, recentDone, pausedIntents []*db.Node
	for _, n := range all {
		switch n.State {
		case "running":
			running = append(running, n)
		case "paused":
			if !hidden(n.ID) {
				pausedIntents = append(pausedIntents, n)
			}
		case "done", "negative", "out-of-scope", "blocked", "exhausted", "stopped", "no_output":
			if hidden(n.ID) {
				continue // in a cold_digest and still cold — shown via cold_digests (§6.2)
			}
			if db.IntentIsPlaybookValidation(n) {
				continue // 自动验证回执不占 planner 的 recent_done 窗口
			}
			recentDone = append(recentDone, n) // 最新在前（all 按 id 降序）；折叠的已剔除，输出时截最新 N
		}
	}
	if len(recentDone) > recentDoneCap {
		recentDone = recentDone[:recentDoneCap]
	}
	parentsOf, yieldsOf, lineageKinds := scopedIntentLineage(t.ts, openIntents, running, pausedIntents, recentDone)
	out["open_intents"] = compactIntents(openIntents, parentsOf, yieldsOf, lineageKinds)
	t.populatePortfolioSignals(out)
	out["running_intents"] = compactIntents(running, parentsOf, yieldsOf, lineageKinds)
	// paused 既不是"待领"也不是"已结束"：此前三个桶都不收它，planner 在态势里完全看不到，
	// 容易把一条被人为暂缓的方向当成从未派过而重派。
	if len(pausedIntents) > 0 {
		out["paused_intents"] = compactIntents(pausedIntents, parentsOf, yieldsOf, lineageKinds)
	}
	// 队列深度与容量：planner 判断"还能不能再派"唯一该看的数。
	// frontier_open 是 open 总数；claimable_intents 是真正能派的数。
	// blocked_open_intents 只在 strict 活跃前置/环/暂停时非零，是显性的"有 open 但领不了"信号。
	if snap, err := t.ts.IntentDispatchSnapshot(); err == nil {
		_, exploreClaimable := snap.ExploreWorkCounts()
		out["claimable_intents"] = exploreClaimable
		out["frontier_open"] = snap.ExploreOpen
		out["validation_open_intents"] = snap.ValidationOpen
		out["validation_claimable_intents"] = snap.ValidationClaimable
		out["validation_running_intents"] = snap.ValidationRunning
		out["waiting_intents"] = snap.Waiting // 休眠等前置：不可领但未结束，明细见 waiting_intent_list
		out["blocked_open_intents"] = snap.Blocked
		out["strict_blocked_intents"] = snap.Blocked
		if snap.Blocked > 0 {
			if blocked, berr := t.ts.ListBlockedOpenIntents(10); berr == nil && len(blocked) > 0 {
				out["blocked_intents"] = blocked
			}
		}
	} else if claimable, cerr := t.ts.CountClaimableIntents(); cerr == nil {
		out["claimable_intents"] = claimable
	}
	// done_intents_total：已结束意图（done/blocked/exhausted）总数，与 recent_done_intents
	// 平行命名——后者只是它的最新窗口截断视图。两键并排即自描述："看到的是 N/总数"，
	// 让 planner 去重时别把"没显示"当成"没派过"，无需在提示词里另行解释。
	if dt, err := t.ts.CountFinishedIntents(); err == nil {
		out["done_intents_total"] = dt
	}
	// frontier_open：普通探索开放意图真实总数（不含自动打法验证队列；open_intents
	// 只是其中优先级最高的前 N 条截断视图）。快照失败时退回计数。
	if _, ok := out["frontier_open"]; !ok {
		if fo, err := t.ts.CountOpenIntents(); err == nil {
			out["frontier_open"] = fo
		} else {
			out["frontier_open"] = len(fr)
		}
	}
	if fo, ok := out["frontier_open"].(int); ok && fo < 0 {
		out["frontier_open"] = len(fr)
	}
	// findings (confirmed vulns) and facts (worker exploration results) are
	// now distinct node kinds. recent_facts surfaces fact summaries (esp.
	// negative results) so the planner sees them in one call; full content
	// via node_detail(id).
	//
	// 计数走 COUNT 而不是 len(列表)：ListByKind 有行数上限，任务超过上限后 len() 报的是
	// 截断窗口的大小而不是总数——findings_total 是目标判定的依据，不能骗人。findings 列表
	// 只取要展示的那一窗（findingListCap），也不必为此多拉行。
	const findingListCap = 15
	// 只数仍然有效的漏洞（撤回/误报/重复/排除已关闭）：findings_total 是目标判定的
	// 依据，把被推翻的结论算进去会让 planner 误以为目标已达成。
	vulnNodes, _ := t.ts.ListActiveFindings(findingListCap) // newest first
	factNodes, _ := t.ts.ListByKind(db.KindFact, 1000)      // newest first；recent_facts 的候选窗
	if total, err := t.ts.CountActiveFindings(); err == nil {
		out["findings_total"] = total // 活跃发现（含 pending/候选）；确认数量看 findings_confirmed_total
	} else {
		out["findings_total"] = len(vulnNodes)
	}
	if total, err := t.ts.CountConfirmedFindings(); err == nil {
		out["findings_confirmed_total"] = total // 已确认存在；量化目标核对用它，不用 findings_total
	}
	factsTotal := len(factNodes)
	if total, err := t.ts.CountByKind(db.KindFact); err == nil {
		factsTotal = total
	}
	out["facts"] = factsTotal // 探索事实/结论数（含否定结论）——真 COUNT，不是窗口长度
	// findings 是任务里最高价值的产物 → 概览带最新一窗（≤10 条，vulnNodes 已按 id 降序即最新在前），
	// 让 planner 每轮判目标时一眼看到最近确认的漏洞；全量/更早的用 list_findings 取。
	// 每条只留 {id, summary, from_intent?}：from_intent 是产生本漏洞的意图。
	// evidence/assets/vulnclass/severity/state 等仍可用 list_findings / node_detail(id) 取。
	// Full-task traces include both leads and proposal entries. A linked child
	// alone never proves that every branch in a fact was adopted.
	tracking, traceErr := t.ts.LeadTraceReport("", "", 20, 0)
	if traceErr != nil {
		out["lead_tracking_status"] = map[string]any{"state": "unknown", "error": traceErr.Error()}
	}
	producerTargetIDs := nodeSliceIDs(vulnNodes, factNodes)
	if tracking != nil {
		seenLeadFacts := make(map[int64]bool, len(producerTargetIDs))
		for _, id := range producerTargetIDs {
			seenLeadFacts[id] = true
		}
		for _, lead := range tracking.PendingPreview {
			if lead.FactID > 0 && !seenLeadFacts[lead.FactID] {
				seenLeadFacts[lead.FactID] = true
				producerTargetIDs = append(producerTargetIDs, lead.FactID)
			}
		}
	}
	factFrom, _ := t.ts.FactProducersForNodes(producerTargetIDs)
	childIntents, _ := t.ts.DerivedChildrenForNodes(nodeSliceIDs(factNodes))
	_ = t.ts.PopulateFindingStatuses(vulnNodes)
	findingList := make([]map[string]any, 0, findingListCap)
	for _, n := range vulnNodes {
		if len(findingList) >= findingListCap {
			break
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		m := map[string]any{"id": n.ID, "summary": fp["summary"]}
		if n.FindingStatus != "" {
			m["finding_status"] = n.FindingStatus
		}
		if vs, ok := fp["verify_status"].(string); ok && strings.TrimSpace(vs) != "" {
			m["verify_status"] = vs
		}
		if vb, ok := fp["verified_by"].(string); ok && strings.TrimSpace(vb) != "" {
			m["verified_by"] = vb
		}
		if vr, ok := fp["verify_reason"].(string); ok && strings.TrimSpace(vr) != "" {
			m["verify_reason"] = clipLine(vr, 160)
		}
		if from := factFrom[n.ID]; from > 0 {
			m["from_intent"] = from // 本漏洞由哪个意图产生
		}
		findingList = append(findingList, m)
	}
	out["finding_list"] = findingList
	// recent_facts：非折叠事实里最新的一窗（≤N，factNodes 按 id 降序即最新在前）。已折进
	// digest 且仍冷的（hidden）走 cold_digests，不在此重复。每条 {id, summary, from_intent?,
	// confidence?}；evidence 等详情用 node_detail(id)。更早的用 list_facts 翻。
	recentFacts := make([]map[string]any, 0, recentFactsCap)
	for _, n := range factNodes {
		if len(recentFacts) >= recentFactsCap {
			break
		}
		if hidden(n.ID) {
			continue // 已折进 digest 且仍冷 —— 见 cold_digests
		}
		m := compactNode(n)
		if from := factFrom[n.ID]; from > 0 {
			m["from_intent"] = from // 本事实由哪个意图产生
		}
		if n.IsRefuted {
			m["is_refuted"] = true
			if n.FoldedSummary != "" {
				m["folded_summary"] = n.FoldedSummary
			}
			if n.UnlockHint != "" {
				m["unlock_hint"] = n.UnlockHint
			}
			recentFacts = append(recentFacts, m)
			continue
		}
		// confidence 带进概览：让规划者一眼看出哪条结论只是 inferred（尤其否定结论
		// 别当铁案）；evidence 较长，留给 node_detail(id)。
		var fp map[string]any
		if json.Unmarshal(n.Payload, &fp) == nil {
			if c, ok := fp["confidence"].(string); ok && c != "" {
				m["confidence"] = c
			}
			if pol, ok := fp["polarity"].(string); ok && pol != "" {
				m["polarity"] = pol // positive/negative/inconclusive：否定收尾不催办
			}
			if en, ok := fp["enables"].([]any); ok && len(en) > 0 {
				m["enables"] = en // 这条事实给了什么能力
			}
			if d, ok := fp["detail"].(string); ok {
				m["detail_len"] = len([]rune(d))
				if strings.TrimSpace(d) != "" {
					m["detail_excerpt"] = FenceUntrusted("事实观察", clipLine(d, 240))
				}
			}
			if e, ok := fp["evidence"].(string); ok && strings.TrimSpace(e) != "" {
				m["has_evidence"] = true
			}
			if pinned, _ := fp["pinned"].(bool); pinned {
				m["pinned"] = true
			}
		}
		recentFacts = append(recentFacts, m)
	}
	out["recent_facts"] = recentFacts
	// 续翻游标：recent_facts 只是最新一窗（还会跳过已折叠的），planner 此前看不出
	// "这是全部还是窗口"，也不知道该从哪里接着翻——只能自己猜 id。直接给下一页的
	// before，够不着时不给这个键（空键会让模型以为"有更多"却翻不动）。
	if len(recentFacts) > 0 && factsTotal > len(recentFacts) {
		out["recent_facts_next_before"] = recentFacts[len(recentFacts)-1]["id"]
		out["recent_facts_note"] = "窗口翻页用 list_facts(before=recent_facts_next_before)，全文用 node_detail(id)"
	}
	var branchReview []map[string]any
	recentLeads := make([]map[string]any, 0, 20)
	if tracking != nil {
		for _, lead := range tracking.PendingPreview {
			row := map[string]any{"id": lead.ID, "from_fact": lead.FactID, "state": lead.State, "kind": lead.Kind, "asset_ids": lead.AssetIDs,
				"age_min": ageMinutesStable(lead.FactCreatedAt)}
			addLeadTextPreview(row, lead.Text, lead.FactID)
			if source := factFrom[lead.FactID]; source > 0 {
				row["from_intent"] = source
			}
			recentLeads = append(recentLeads, row)
		}
		out["lead_tracking"] = tracking.Stats
		out["leads_total"] = tracking.Stats.Total
		out["leads_open"] = tracking.Stats.Pending
		out["leads_converted"] = tracking.Stats.Adopted
		out["leads_dismissed"] = tracking.Stats.Dismissed
		out["lead_tracking_status"] = map[string]any{"state": "complete"}
	}
	for _, n := range factNodes {
		if n.State == "origin" || n.State == "dismissed" {
			continue
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		factOpenLeads := 0
		if tracking != nil {
			factOpenLeads = tracking.OpenByFact[n.ID]
		}
		// A linked child only consumes its own question, not all observations in a
		// multi-branch fact. Keep a small review window instead of calling it wholly
		// consumed; lead-level converted/dismissed markers remain authoritative.
		if len(childIntents[n.ID]) > 0 && asText(fp["polarity"]) != factPolarityNeg && !hidden(n.ID) && len(branchReview) < 8 {
			if detail := strings.TrimSpace(asText(fp["detail"])); detail != "" {
				branchReview = append(branchReview, map[string]any{"id": n.ID, "summary": asText(fp["summary"]),
					"child_intent_ids": childIntents[n.ID], "open_leads": factOpenLeads,
					"detail_excerpt": FenceUntrusted("已部分接手的事实", clipLine(detail, 240))})
			}
		}
	}
	if len(branchReview) > 0 {
		out["branch_review_facts"] = branchReview
	}
	if len(recentLeads) > 0 {
		out["recent_leads"] = recentLeads
	}
	if unconsumed := t.buildSalientUnconsumedFacts(tracking, 12); len(unconsumed) > 0 {
		out["unconsumed_facts"] = unconsumed
	}
	if attention {
		t.attentionWindows(out, tracking)
	}
	t.populateStrategicFrontier(out, tracking)
	if capCounts, err := t.ts.CapabilitiesTotals(); err == nil && len(capCounts) > 0 {
		out["capabilities"] = capCounts
	}
	// ruled_out：已否定的方向（否定事实 + ruled_out 发现），一行式，供 planner 避免重派。
	ruled := make([]map[string]any, 0, 8)
	for _, n := range factNodes {
		if len(ruled) >= 6 {
			break
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		if pol, _ := fp["polarity"].(string); pol == factPolarityNeg {
			ruled = append(ruled, map[string]any{"id": n.ID, "kind": "fact", "summary": clipLine(asText(fp["summary"]), 100)})
		}
	}
	if fs, err := t.ts.ListByKind(db.KindFinding, 200); err == nil {
		for _, n := range fs {
			if len(ruled) >= 8 {
				break
			}
			if n.State != "ruled_out" {
				continue
			}
			var fp map[string]any
			_ = json.Unmarshal(n.Payload, &fp)
			ruled = append(ruled, map[string]any{"id": n.ID, "kind": "finding", "summary": clipLine(asText(fp["summary"]), 100)})
		}
	}
	if len(ruled) > 0 {
		out["ruled_out"] = ruled
	}
	// folded_facts：折叠进冷摘要的事实索引（id + 截断摘要 + state + digest_id）。
	// 事实没有 folded_intents 那样的索引，大图里折叠后只剩 digest body。
	var foldedFacts []map[string]any
	var foldedFactIDs []int64
	for _, n := range factNodes {
		if hidden(n.ID) {
			foldedFactIDs = append(foldedFactIDs, n.ID)
		}
	}
	digestOf := map[int64]int64{}
	if len(foldedFactIDs) > 0 {
		if m, err := t.ts.FoldedDigestByNode(foldedFactIDs); err == nil {
			digestOf = m
		}
	}
	factByID := make(map[int64]*db.Node, len(factNodes))
	for _, n := range factNodes {
		factByID[n.ID] = n
	}
	for _, id := range foldedFactIDs {
		if len(foldedFacts) >= 50 {
			break
		}
		n := factByID[id]
		if n == nil {
			n, _ = t.ts.GetNode(id)
		}
		if n == nil {
			continue
		}
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		item := map[string]any{"id": id, "summary": clipLine(asText(fp["summary"]), 60), "state": n.State}
		if d := digestOf[id]; d > 0 {
			item["digest_id"] = d
		}
		foldedFacts = append(foldedFacts, item)
	}
	if len(foldedFacts) > 0 {
		out["folded_facts"] = foldedFacts
		if total, err := t.ts.CountCoveredFacts(); err == nil {
			out["folded_facts_total"] = total
		}
	}

	// folded_intents：折叠进冷摘要、且仍然冷的已结束意图索引（id + 截断摘要 + 状态）。
	//
	// 为什么需要：recent_done_intents 会剔除折叠成员，而 cold_digests 只展开前 15 个摘要
	// 的正文、其余只给裸 id。实测任务 6：82 条已结束意图里 31 条只剩一个 digest id——
	// planner 要判断"这个方向是不是试过"，得逐个 expand_digest，27 个摘要就是 27 次往返。
	// 这段索引让它一眼扫到方向名与终态（done / no_output / blocked 的区别决定要不要重派）。
	//
	// 体积控制：摘要截 80 字、硬上限 100 条；超出只给计数，更旧的用 list_worker_traces 翻页。
	folded := make([]map[string]any, 0, 32)
	for _, n := range all {
		switch n.State {
		case "done", "negative", "out-of-scope", "blocked", "exhausted", "stopped", "no_output":
		default:
			continue
		}
		if !hidden(n.ID) {
			continue // 未折叠：已由 recent_done_intents 覆盖
		}
		var p map[string]any
		_ = json.Unmarshal(n.Payload, &p)
		summary, _ := p["summary"].(string)
		folded = append(folded, map[string]any{
			// 字段名用 summary 而不是 s：单字母键在模型眼里太容易被当成序号/缩写，
			// 而这里存的是摘要文本（曾经叫 "s"，和 seq 混在一起读更容易出错）。
			"id": n.ID, "summary": clipLine(summary, foldedIntentSummaryMax), "state": n.State,
		})
	}
	if total := len(folded); total > 0 {
		if total > foldedIntentsCap {
			folded = folded[:foldedIntentsCap]
		}
		out["folded_intents"] = folded
		if realTotal, cerr := t.ts.CountCoveredIntents(); cerr == nil {
			out["folded_intents_total"] = realTotal // SQL 真计数，不是窗口长度
		} else {
			out["folded_intents_total"] = total
		}
		out["folded_intents_note"] = "已折叠意图索引；翻页用 list_worker_traces，摘要展开用 expand_digest"
	}

	// recent_done_intents：非折叠的已结束意图里最新的一窗（≤N，recentDone 已按 id 降序）。
	// 更早的看 done_intents_total 计数 + node_detail(id)。
	// 窗口大小见包级常量 recentDoneCap。
	out["recent_done_intents"] = compactIntents(recentDone, parentsOf, yieldsOf, lineageKinds)
	// ATT&CK 技术覆盖：本任务各技术出现在几条意图里。对 planner 的用处是「哪些面已经打过、
	// 哪些技术还没试过」；对交付物的用处是报告里那张技术表的同一份数据。
	// 软删除的意图不计（用户主动拿掉了），其余都计——被 blocked 的方向也算「试过」。
	if tally := db.TechniqueTally(all); len(tally) > 0 {
		out["technique_tally"] = tally
	}
	// 战果（据点 / 凭据）：利用成功之后的产物。计数走 COUNT，理由同 findings_total——列表有
	// 行数上限，len() 报的是窗口大小而不是总数，而「手上有几个据点」正是 planner 判断能不能
	// 继续往深打的依据，一个被封顶的数字会静默低估战果。
	//
	// compactLoot 用的是**字段白名单**：凭据的 secret 因此结构性地进不了概览——概览会被折进
	// 每一轮 planner 与 worker 的提示词、还可能进日志，那里不该出现任务里最敏感的那一行。
	// 要看凭据原文，用 node_detail(id)。
	//
	// **outstanding**：在手、且还没有任何意图以 uses 指向它的战果——「拿到了、但还没动用的能力」。
	// 这正是 planner 自己看不出的一件事：它看得到战果**是什么**，看不出哪一条**已经被别的意图
	// 接手了**。所以这一层给的是一条信息（历史事实），不是一句劝告。
	//
	// 计数按**全量**算（战果稀疏，一个任务通常就几条），只有展示窗口才截断——否则 outstanding
	// 计数会和当年 findings_total 一样，在条目超过窗口后开始骗人。
	const lootListCap = 10
	allFootholds, _ := t.ts.ListByKind(db.KindFoothold, 1000) // newest first
	allCreds, _ := t.ts.ListByKind(db.KindCredential, 1000)
	allLootIDs := nodeSliceIDs(allFootholds, allCreds)
	usedLoot, _ := t.ts.LootUsedMap(allLootIDs)
	if total, err := t.ts.CountByKind(db.KindFoothold); err == nil {
		out["footholds_total"] = total
	} else {
		out["footholds_total"] = len(allFootholds)
	}
	if total, err := t.ts.CountByKind(db.KindCredential); err == nil {
		out["credentials_total"] = total
	} else {
		out["credentials_total"] = len(allCreds)
	}
	outstanding := 0
	for _, n := range allFootholds {
		if lootOutstanding(n, usedLoot) {
			outstanding++
		}
	}
	for _, n := range allCreds {
		if lootOutstanding(n, usedLoot) {
			outstanding++
		}
	}
	out["outstanding_loot_total"] = outstanding
	// AD 已控对象：路径重建的起点依据。报告与管理页都按 owned 选起点，概览让规划层
	// 也能看到——"我们拿下了域里的哪几台"是决定下一步往哪打的关键输入。
	if ads, err := t.ts.ListByKind(db.KindADObject, 500); err == nil && len(ads) > 0 {
		owned := 0
		names := make([]string, 0, 5)
		adNames := make(map[int64]string, len(ads))
		for _, n := range ads {
			var p map[string]any
			if json.Unmarshal(n.Payload, &p) != nil {
				continue
			}
			name := payloadString(p, "name")
			if name != "" {
				adNames[n.ID] = name
			}
			if o, _ := p["owned"].(bool); !o {
				continue
			}
			owned++
			if len(names) < 5 && name != "" {
				names = append(names, name)
			}
		}
		if owned > 0 {
			out["ad_owned_total"] = owned
			out["ad_owned"] = names
		}
		// 「可达」：哪条战果通到域里的哪台机器（reaches 边）。与 owned 分开——
		// 凭据能登某台机器不等于那台机器已经在手，但规划层要同时看到这两件事：
		// 一条是"我能进去"，一条是"我已经在里面"。
		kindOfLoot := make(map[int64]string, len(allFootholds)+len(allCreds))
		for _, n := range allFootholds {
			kindOfLoot[n.ID] = db.KindFoothold
		}
		for _, n := range allCreds {
			kindOfLoot[n.ID] = db.KindCredential
		}
		var reach []map[string]any
		reaches, _ := t.ts.ReachesForSources(allLootIDs)
		seen := map[int64]bool{}
		for _, lid := range allLootIDs {
			kind := kindOfLoot[lid]
			if kind == "" {
				continue
			}
			for _, dstID := range reaches[lid] {
				name := adNames[dstID]
				if name == "" || seen[dstID] {
					continue
				}
				seen[dstID] = true
				reach = append(reach, map[string]any{
					"object": name, "via": fmt.Sprintf("%s-%d", kind, lid), "ad_object_id": dstID,
				})
				if len(reach) >= 10 {
					break
				}
			}
			if len(reach) >= 10 {
				break
			}
		}
		if len(reach) > 0 {
			out["ad_reachable"] = reach
		}
	}
	// 隧道：跨 worker 共享的能力——A 开的隧道 B 也能用，看不见就没人用得上。
	// 从**在跑的执行**里挑出带登记标记的（隧道本身就是一条 ssh -D 长任务）。
	if t.execService != nil && t.taskID > 0 {
		rows, err := t.execService.ActiveForTask(t.taskIDStr())
		if err != nil {
			out["execution_state_unknown"] = true
		}
		if err == nil && len(rows) > 0 {
			var tunnels []map[string]any
			for _, r := range rows {
				// 新执行带 tool=tunnel_open；旧台账只有描述前缀，保留兼容。
				if r.Tool != "tunnel_open" && !strings.HasPrefix(r.Description, tunnelDescPrefix) {
					continue
				}
				tunnels = append(tunnels, map[string]any{
					"execution_id": r.ID, "description": r.Description, "status": r.Status,
				})
			}
			if len(tunnels) > 0 {
				out["tunnels"] = tunnels
			}
		}
	}
	// 战果不会被折进 digest（coldgraph.foldableKind 只认 intent/fact），所以这里不需要
	// 像 recent_facts 那样给 hidden() 留出口。
	footholdWindow, credWindow := allFootholds, allCreds
	if len(footholdWindow) > lootListCap {
		footholdWindow = footholdWindow[:lootListCap]
	}
	if len(credWindow) > lootListCap {
		credWindow = credWindow[:lootListCap]
	}
	lootFrom, _ := t.ts.FactProducersForNodes(nodeSliceIDs(footholdWindow, credWindow))
	// 白名单带上结构化连法：规划层要能一眼看出"这条据点能怎么用"（ssh 走哪条凭据 /
	// webshell 打哪个 URL），否则它还是只能从 summary 猜。
	out["footholds"] = compactLoot(footholdWindow, lootFrom, usedLoot, "access", "privilege", "protocol", "host", "port", "url")
	out["credentials"] = compactCredentials(credWindow, lootFrom, usedLoot)
	// 检测验证：这一手做完之后，防御侧有没有响。三态分别计数而不是合成一个"检出率"——
	// **把 unknown 混进分母就是把「测不到」读成「没响」**，那会给出一个比不给更危险的结论。
	const detectionListCap = 8
	allDetections, _ := t.ts.ListByKind(db.KindDetection, 1000) // newest first
	if total, err := t.ts.CountByKind(db.KindDetection); err == nil {
		out["detections_total"] = total
	} else {
		out["detections_total"] = len(allDetections)
	}
	if results := detectionResults(allDetections); len(results) > 0 {
		out["detection_results"] = results
	}
	detectionWindow := allDetections
	if len(detectionWindow) > detectionListCap {
		detectionWindow = detectionWindow[:detectionListCap]
	}
	detFrom, _ := t.ts.FactProducersForNodes(nodeSliceIDs(detectionWindow))
	// 复用 compactLoot：检测的状态永远不是 active，所以「outstanding」那套对它天然不生效。
	out["detections"] = compactLoot(detectionWindow, detFrom, nil, "technique")
	// 检出热点：**真的响了**的技术（triggered），连同命中的资产。被检出过的组合不要原样
	// 重复——静默模式下这是硬要求，常规模式下也能省下一次白挨的尝试。
	if triggered := triggeredDetections(allDetections); len(triggered) > 0 {
		ids := make([]int64, 0, len(triggered))
		for _, n := range triggered {
			ids = append(ids, n.ID)
		}
		assetOf, _ := t.ts.NodeAssets(ids)
		hotspots := make([]map[string]any, 0, 5)
		for _, n := range triggered {
			var p map[string]any
			_ = json.Unmarshal(n.Payload, &p)
			item := map[string]any{
				"id": n.ID, "technique": payloadString(p, "technique"),
				"summary": clipLine(payloadString(p, "summary"), 80),
			}
			if as := assetOf[n.ID]; len(as) > 0 {
				item["asset_ids"] = as
			}
			hotspots = append(hotspots, item)
			if len(hotspots) >= 5 {
				break
			}
		}
		out["detection_hotspots"] = hotspots
	}
	// cold-digest §6.1: 折叠冷区的 digest body，按最新成员时间降序取前 N；被截的更旧 digest
	// 只给裸 id（仍可 expand_digest 展开），避免冷区唯一出口被无限拉长。
	const coldDigestsCap = 15
	if cds, more := coldDigestsRecent(t.ts, coldDigestsCap); len(cds) > 0 {
		out["cold_digests"] = cds // [{id, body, member_count}] —— 直接读 body (§6.1)
		if len(more) > 0 {
			out["cold_digests_more"] = more // 被截断的更旧 digest 的 id；用 expand_digest(id) 展开
		}
	}
	// AD 域内路径（P32）：导入过 BloodHound/SharpHound 采集结果时，给一条**摘要**——
	// 有多少域内对象、几条能走到高价值目标的现成路、最省事的那条长什么样。
	// 只给摘要不给全量：路径可能几十条，全塞进每一轮提示词是纯浪费；要看全部用 ad_paths 工具。
	// 域内数据为空时这一段不出现（没导过采集结果的任务，提示词里不该多出无关内容）。
	if t.ts != nil {
		if adNodes, err := loadTopologyNodes(t.ts); err == nil && len(adNodes) > 0 {
			if adEdges, err := t.ts.Edges(20000); err == nil {
				res := db.ADPaths(adNodes, adEdges, 0)
				ad := map[string]any{
					"objects": res.Objects, "highvalue_targets": res.HighValue,
					"paths_total": len(res.Paths),
				}
				const adPathPreview = 3
				if len(res.Paths) > 0 {
					preview := res.Paths
					if len(preview) > adPathPreview {
						preview = preview[:adPathPreview]
					}
					ad["shortest_paths"] = preview
				}
				out["ad_graph"] = ad
			}
		}
	}
	// the original task (root) so the planner always has it, not just the
	// decomposed goals.
	if description, goal, err := t.ts.Root(); err == nil {
		out["task"] = map[string]any{"description": description, "goal": goal}
	}
	// Direct source tasks are a live, read-only blackboard view. Keep their
	// summaries in a separate field so their intents never enter this task's
	// frontier or get mistaken for locally claimable work.
	out["related_tasks"] = t.relatedTaskOverviews()
	// coverage：粗略的资产测试覆盖度参考——范围(task_scope)内的资产里，被 fact 碰过的
	// 占比 + by_type(按类型的 总数/已测)。要看未测的具体资产由 agent 按需调 list_untested_assets 自行判断。仅任务上下文有。
	// 资产覆盖度功能关闭时(coverageDisabled)：只保留 host_count(目标主机数的感知信息)，
	// 丢弃 denominator/tested/pct/by_type/note 等覆盖度度量，避免污染上下文、也不诱导
	// 已隐藏的 add_task_scope/list_untested_assets。
	if t.as != nil && t.ts != nil && t.taskID > 0 {
		if cc, err := t.ts.CampaignContext(); err == nil && cc != nil {
			out["campaign"] = cc
		}
	}
	// asset_scope：本任务当前的资产范围策略与依据（root/company），让 planner 明确
	// “哪些资产属于目标、可以自动测”，避免自己猜或把范围外的第三方根域派单。
	if t.as != nil && t.taskID > 0 {
		sc := map[string]any{"policy": t.as.TaskAssetScopePolicy(t.taskID)}
		if roots, err := t.as.ScopeRootDomains(t.taskID); err == nil && len(roots) > 0 {
			sc["roots"] = roots
		}
		if scopes, err := t.as.ListTaskScope(t.taskID); err == nil {
			var ids []int64
			var names []string
			for _, row := range scopes {
				if row.Kind == "company" && row.CompanyID != nil {
					ids = append(ids, *row.CompanyID)
					if row.CompanyName != "" {
						names = append(names, row.CompanyName)
					}
				}
			}
			if len(ids) > 0 {
				sc["company_ids"] = ids
			}
			if len(names) > 0 {
				sc["companies"] = names
			}
		}
		out["asset_scope"] = sc
	}
	if t.as != nil && t.ts != nil && t.taskID > 0 {
		{
			m := map[string]any{}
			if !t.coverageDisabled {
				if cov, err := t.as.TaskCoverageWithSources(t.taskID); err == nil {
					m["denominator"] = cov.Denominator
					m["tested"] = cov.Tested
					m["by_type"] = cov.ByType
					if cov.Denominator == 0 {
						m["pct"] = nil
						m["status"] = "范围未锚定"
					} else {
						m["pct"] = cov.Pct
					}
				}
			}
			if hosts, err := t.as.HostsByTaskWithSources(t.taskID); err == nil {
				// 只给主机总数，不再把 host 列表平铺进 graph_overview（大范围任务里那是每轮
				// 都重复携带的大量字符串，对规划决策价值有限）；具体主机按需 list_assets 查。
				m["host_count"] = len(hosts)
			}
			if len(m) > 0 {
				out["coverage"] = m
			}
		}
	}
	if health := t.graphHealth(); len(health) > 0 {
		out["graph_health"] = health
	}
	t.appendFocus(out)
	return out
}

func inheritedMap(m map[string]any, sourceTaskID int64) map[string]any {
	m["source_task_id"] = sourceTaskID
	m["inherited"] = true
	return m
}

const (
	relatedOverviewTotalTextRunes      = 48_000
	relatedOverviewMaxTextPerSource    = 8_000
	relatedOverviewMaxGoalsPerSource   = 8
	relatedOverviewMaxHintsPerSource   = 6
	relatedOverviewMaxFactsPerSource   = 12
	relatedOverviewMaxFindingsPerTask  = 6
	relatedOverviewMaxIntentsPerTask   = 8
	relatedOverviewMaxScopePerSource   = 12
	relatedOverviewMaxDigestsPerSource = 6
)

// overviewTextBudget bounds inherited prompt text while preserving a fair slice
// for every direct source. Full evidence remains available through the on-demand
// read tools, so truncation here does not discard persisted blackboard data.
type overviewTextBudget struct {
	remaining int
	truncated bool
}

func relatedOverviewBudgetForSources(sourceCount int) int {
	if sourceCount <= 0 {
		return 0
	}
	if sourceCount > db.MaxTaskSourceCount {
		sourceCount = db.MaxTaskSourceCount
	}
	perSource := relatedOverviewTotalTextRunes / sourceCount
	if perSource > relatedOverviewMaxTextPerSource {
		perSource = relatedOverviewMaxTextPerSource
	}
	return perSource
}

func (b *overviewTextBudget) take(value any, fieldLimit int) string {
	var text string
	switch value := value.(type) {
	case string:
		text = strings.TrimSpace(value)
	case nil:
		return ""
	default:
		text = strings.TrimSpace(fmt.Sprint(value))
	}
	if text == "" {
		return ""
	}
	if b.remaining <= 0 || fieldLimit <= 0 {
		b.truncated = true
		return ""
	}
	runes := []rune(text)
	limit := fieldLimit
	if limit > b.remaining {
		limit = b.remaining
	}
	if len(runes) > limit {
		b.truncated = true
		if limit == 1 {
			text = "…"
		} else {
			text = string(runes[:limit-1]) + "…"
		}
		runes = []rune(text)
	}
	b.remaining -= len(runes)
	return text
}

func recentTerminalIntents(store *db.ExplorationStore, limit int) []*db.Node {
	if limit <= 0 {
		return []*db.Node{}
	}
	const batch = 300
	cursor := int64(0)
	out := make([]*db.Node, 0, limit)
	for len(out) < limit {
		page, more, err := store.ListByKindPage(db.KindIntent, cursor, batch)
		if err != nil || len(page) == 0 {
			break
		}
		for _, intent := range page {
			if db.IntentStateTerminal(intent.State) {
				out = append(out, intent)
			}
			if len(out) >= limit {
				break
			}
		}
		if !more {
			break
		}
		cursor = page[len(page)-1].ID
	}
	return out
}

func (t *ToolSet) relatedTaskOverviews() []map[string]any {
	sources, err := t.ts.DirectSourceStores()
	if err != nil {
		return []map[string]any{}
	}
	if len(sources) > db.MaxTaskSourceCount {
		sources = sources[:db.MaxTaskSourceCount]
	}
	perSourceTextBudget := relatedOverviewBudgetForSources(len(sources))
	out := make([]map[string]any, 0, len(sources))
	for _, source := range sources {
		ts := source.Store
		// §2 cross-task: render the source task's OWN folded view — fold out the
		// members it has already folded, and surface its cold_digests read-only.
		hidden := hiddenMembersFor(ts)
		budget := overviewTextBudget{remaining: perSourceTextBudget}
		item := map[string]any{
			"source_task_id": source.Task.TaskID,
			"inherited":      true,
			"task": map[string]any{
				"description": budget.take(source.Task.Description, 800),
				"goal":        budget.take(source.Task.Goal, 800),
				"status":      source.Task.Status,
			},
		}
		stats, statsErr := ts.Stats()

		goals, _ := ts.ListByKind(db.KindGoal, relatedOverviewMaxGoalsPerSource)
		goalSummary := make([]map[string]any, 0, len(goals))
		for _, goal := range goals {
			var payload map[string]any
			_ = json.Unmarshal(goal.Payload, &payload)
			goalSummary = append(goalSummary, inheritedMap(map[string]any{
				"id": goal.ID, "state": goal.State, "text": budget.take(payload["text"], 400),
			}, source.Task.TaskID))
		}
		item["goals"] = goalSummary

		hints, _ := ts.ListByKindState(db.KindHint, db.StateHintActive, relatedOverviewMaxHintsPerSource)
		hintSummary := make([]map[string]any, 0, len(hints))
		for _, hint := range hints {
			var payload map[string]any
			_ = json.Unmarshal(hint.Payload, &payload)
			m := inheritedMap(map[string]any{
				"id": hint.ID, "state": hint.State, "text": budget.take(payload["text"], 400),
			}, source.Task.TaskID)
			if payload["asset_ids"] != nil {
				m["asset_ids"] = payload["asset_ids"]
			}
			hintSummary = append(hintSummary, m)
		}
		item["hints"] = hintSummary

		facts, _ := ts.ListByKind(db.KindFact, relatedOverviewMaxFactsPerSource)
		factFrom, _ := ts.FactProducersForNodes(nodeSliceIDs(facts))
		findings, _ := ts.ListByKind(db.KindFinding, relatedOverviewMaxFindingsPerTask)
		intentNodes, _ := ts.ListByKind(db.KindIntent, 300)
		terminalIntent := make(map[int64]bool, len(intentNodes))
		for _, intent := range intentNodes {
			terminalIntent[intent.ID] = inheritedIntentSummaryState(intent.State)
		}
		item["facts"] = len(facts)
		item["findings"] = len(findings)
		if statsErr == nil {
			item["facts"] = stats[db.KindFact]
			item["findings"] = stats[db.KindFinding]
			// hints 窗口只取 active：拿 active 总数比窗口长度，避免"有 consumed 历史"
			// 被误判成这个来源被截断。
			activeHints, _ := ts.CountByKindState(db.KindHint, db.StateHintActive)
			if stats[db.KindGoal] > len(goals) || activeHints > len(hints) ||
				stats[db.KindFact] > len(facts) || stats[db.KindFinding] > len(findings) {
				budget.truncated = true
			}
		}
		recentFindings := make([]map[string]any, 0, len(findings))
		for _, finding := range findings {
			entry := inheritedMap(compactFinding(finding), source.Task.TaskID)
			entry["summary"] = budget.take(entry["summary"], 400)
			recentFindings = append(recentFindings, entry)
		}
		item["recent_findings"] = recentFindings
		recentFacts := make([]map[string]any, 0, len(facts))
		for _, fact := range facts {
			if hidden(fact.ID) {
				continue // folded into this source's cold_digests — shown there (§2/§6.2)
			}
			m := inheritedMap(compactNode(fact), source.Task.TaskID)
			m["summary"] = budget.take(m["summary"], 400)
			if from := factFrom[fact.ID]; from > 0 && terminalIntent[from] {
				m["from_intent"] = from
			}
			var payload map[string]any
			if json.Unmarshal(fact.Payload, &payload) == nil {
				if confidence, ok := payload["confidence"].(string); ok && confidence != "" {
					m["confidence"] = confidence
				}
			}
			recentFacts = append(recentFacts, m)
		}
		item["recent_facts"] = recentFacts

		recentDoneRaw := recentTerminalIntents(ts, relatedOverviewMaxIntentsPerTask)
		recentDone := recentDoneRaw[:0] // in-place filter: drop this source's folded intents (§2)
		for _, intent := range recentDoneRaw {
			if hidden(intent.ID) {
				continue
			}
			recentDone = append(recentDone, intent)
		}
		for _, intent := range recentDone {
			intent.Inherited = true
			intent.SourceTaskID = source.Task.TaskID
		}
		parentsOf, yieldsOf, _ := scopedIntentLineage(ts, recentDone)
		intentResults := compactIntents(recentDone, parentsOf, yieldsOf)
		for i, intent := range recentDone {
			intentResults[i]["summary"] = budget.take(intentResults[i]["summary"], 400)
			acts, _, err := ts.ActivityPageForTerminalIntent(intent.ID, 0, 20)
			if err != nil {
				continue
			}
			var resultSummary, textFallback string
			for _, activity := range acts {
				switch activity.Kind {
				case "result":
					resultSummary = activity.Summary
				case "text":
					textFallback = activity.Summary
				}
			}
			if resultSummary == "" {
				resultSummary = textFallback
			}
			if resultSummary != "" {
				intentResults[i]["result_summary"] = budget.take(resultSummary, 800)
			}
		}
		item["recent_intent_results"] = intentResults
		// §2 cross-task: the source task's folded cold region, read-only, newest-member
		// first & capped like the current task's. Members (and overflow digests) are
		// resolvable via expand_digest(id)/node_detail(id), which search source tasks.
		if cds, more := coldDigestsRecent(ts, relatedOverviewMaxDigestsPerSource); len(cds) > 0 {
			for _, cd := range cds {
				cd["inherited"] = true
				cd["source_task_id"] = source.Task.TaskID
			}
			item["cold_digests"] = cds
			if len(more) > 0 {
				item["cold_digests_more"] = more // 被截断的更旧 digest 的 id；expand_digest(id) 展开
			}
		}
		if statsErr == nil {
			item["node_stats"] = stats
		}

		if t.as != nil {
			if scopeRows, err := t.as.ListTaskScope(source.Task.TaskID); err == nil && len(scopeRows) > 0 {
				scopeCount := len(scopeRows)
				if len(scopeRows) > relatedOverviewMaxScopePerSource {
					scopeRows = scopeRows[:relatedOverviewMaxScopePerSource]
					budget.truncated = true
				}
				scope := make([]map[string]any, 0, len(scopeRows))
				for _, row := range scopeRows {
					entry := map[string]any{"kind": row.Kind, "source": budget.take(row.Source, 300)}
					switch {
					case row.Domain != "":
						entry["value"] = budget.take(row.Domain, 400)
					case row.Net != "":
						entry["value"] = budget.take(row.Net, 400)
					case row.Value != "":
						entry["value"] = budget.take(row.Value, 400)
					case row.CompanyID != nil:
						entry["company_id"] = *row.CompanyID
					}
					scope = append(scope, entry)
				}
				item["asset_scope"] = scope
				item["asset_scope_count"] = scopeCount
			}
			if coverage, err := t.as.TaskCoverage(source.Task.TaskID, source.Task.ExplorationID); err == nil {
				item["asset_coverage"] = map[string]any{
					"denominator": coverage.Denominator,
					"tested":      coverage.Tested,
					"pct":         coverage.Pct,
					"by_type":     coverage.ByType,
				}
			}
		}
		if budget.truncated {
			item["summary_truncated"] = true
		}
		out = append(out, item)
	}
	return out
}

func inheritedIntentSummaryState(state string) bool { return db.IntentStateTerminal(state) }

// compactNode distills any exploration node to id + summary + state, dropping the
// big detail/evidence (fetch that on demand via node_detail).
func compactNode(n *db.Node) map[string]any {
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	m := map[string]any{"id": n.ID, "state": n.State, "summary": p["summary"]}
	if n.Inherited {
		inheritedMap(m, n.SourceTaskID)
	}
	return m
}

func triggeredDetections(nodes []*db.Node) []*db.Node {
	out := make([]*db.Node, 0, 4)
	for _, n := range nodes {
		if n.State == db.StateDetectionTriggered {
			out = append(out, n)
		}
	}
	return out
}

func detectionResults(nodes []*db.Node) map[string]int {
	out := map[string]int{}
	for _, n := range nodes {
		switch n.State {
		case db.StateDetectionTriggered, db.StateDetectionNotTriggered, db.StateDetectionUnknown:
			out[n.State]++
		}
	}
	return out
}

// lootOutstanding 报告一条战果是不是「在手、但还没有被真正动用过」。
// 「算不算真动用」的判定在 db.LootConsumingIntentState（agent 与 server 共用一份口径）。
// 已失效(state != active)的不算：不能用就不是机会。
func lootOutstanding(n *db.Node, used map[int64]bool) bool {
	return n.State == db.StateLootActive && !used[n.ID]
}

func compactLoot(nodes []*db.Node, from map[int64]int64, used map[int64]bool, keep ...string) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		var p map[string]any
		if json.Unmarshal(n.Payload, &p) != nil {
			continue
		}
		m := map[string]any{"id": n.ID, "state": n.State, "summary": p["summary"]}
		for _, k := range keep {
			if v, ok := p[k]; ok && v != nil && v != "" {
				m[k] = v
			}
		}
		if fromID := from[n.ID]; fromID > 0 {
			m["from_intent"] = fromID
		}
		if lootOutstanding(n, used) {
			m["outstanding"] = true
		}
		if n.Inherited {
			inheritedMap(m, n.SourceTaskID)
		}
		out = append(out, m)
	}
	return out
}

func compactCredentials(nodes []*db.Node, from map[int64]int64, used map[int64]bool) []map[string]any {
	out := compactLoot(nodes, from, used, "kind", "username", "confidence")
	for i, n := range nodes {
		if i >= len(out) {
			break
		}
		v := db.ParseCredential(n)
		if fp := v.Fingerprint(); fp != "" {
			out[i]["fingerprint"] = fp
		}
		if len(v.Targets) > 0 {
			targets := make([]map[string]any, 0, len(v.Targets))
			for _, t := range v.Targets {
				m := map[string]any{"host": t.Host}
				if t.Port > 0 {
					m["port"] = t.Port
				}
				if t.Service != "" {
					m["service"] = t.Service
				}
				if t.Verified {
					m["verified"] = true
				}
				targets = append(targets, m)
			}
			out[i]["targets"] = targets
			if len(v.VerifiedTargets()) == 0 {
				// 明确说清"没验证过"：缺省不写会让人把它读成"能登"，而它只是个候选目标。
				out[i]["unverified"] = true
			}
		}
	}
	return out
}

// compactFinding is compactNode plus the vuln-specific vulnclass/severity.
// findingSummaryMax caps a finding summary in list_findings output, matching
// list_facts: a page must stay bounded even if one summary grew huge. Full text
// stays available via node_detail(id).
const findingSummaryMax = 160

func compactFinding(n *db.Node) map[string]any {
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	m := map[string]any{"id": n.ID, "state": n.State, "summary": p["summary"]}
	if s, ok := m["summary"].(string); ok && len([]rune(s)) > findingSummaryMax {
		m["summary"] = string([]rune(s)[:findingSummaryMax]) + "…"
		m["summary_truncated"] = true
	}
	if n.Inherited {
		inheritedMap(m, n.SourceTaskID)
	}
	if vc, ok := p["vulnclass"]; ok && vc != nil && vc != "" {
		m["vulnclass"] = vc
	}
	if sv, ok := p["severity"]; ok && sv != nil && sv != "" {
		m["severity"] = sv
	}
	return m
}

// findingsPageSize is the default page size for list_findings. Findings are the
// highest-value product, but a long task can accumulate hundreds; returning all
// of them on every call bloats context. Page like list_facts and let the agent
// fetch older pages with before/next_before.
const findingsPageSize = 20

func (t *ToolSet) listFindings() actool.CoreTool {
	return t.readExpTool("list_findings", "分页列本任务及直接关联任务的【确认漏洞】(紧凑：id+task_id+intent_id+vulnclass+severity+摘要+状态，摘要过长会截断，全文用 node_detail(id))。默认最新 20 条，limit 可调（≤200）；has_more=true 时用 before(上一页的 next_before)翻页。关联任务条目带 source_task_id/inherited=true 且只读。这里只含漏洞；普通探索事实用 list_facts，详情用 node_detail(id)。返回 {findings, total, has_more, limit, next_before}。",
		obj(map[string]any{
			"limit":  intp("单页条数，默认 20，上限 200"),
			"before": intp("翻页游标：只返回 id 小于该值的更旧漏洞；省略或 0 = 最新一页"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Limit  int   `json:"limit"`
				Before int64 `json:"before"`
			}
			_ = json.Unmarshal(in, &a)
			limit := a.Limit
			if limit <= 0 {
				limit = findingsPageSize
			}
			if limit > 200 {
				limit = 200
			}
			f, hasMore, total, err := t.ts.ListFindingsPageWithSources(a.Before, limit)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if err := t.ts.PopulateFindingTrafficIDs(f); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			intentOf, _ := t.ts.FindingIntentsWithSources() // finding id -> 产生它的 intent id
			taskID := t.taskID
			if taskID <= 0 {
				taskID, _ = t.ts.TaskID()
			}
			out := make([]map[string]any, 0, len(f))
			for _, n := range f {
				m := compactFinding(n)
				if n.FindingID > 0 {
					m["finding_id"], m["finding_node_id"], m["traffic_count"] = n.FindingID, n.ID, n.TrafficCount
				}
				if n.Inherited {
					m["task_id"] = n.SourceTaskID
				} else {
					m["task_id"] = taskID
				}
				if iid, ok := intentOf[n.ID]; ok {
					m["intent_id"] = iid
				}
				out = append(out, m)
			}
			res := map[string]any{"findings": out, "total": total, "has_more": hasMore, "limit": limit}
			if hasMore && len(f) > 0 {
				res["next_before"] = f[len(f)-1].ID
			}
			return jsonResult(res)
		})
}

// factsPageSize is the default page size for list_facts. Facts pile up on long
// tasks; returning all of them at once (the old behaviour) could blow up the
// context, so default to the newest page and let the agent page/filter for more.
const factsPageSize = 20

func (t *ToolSet) listFacts() actool.CoreTool {
	return t.readExpTool("list_facts", "分页列本任务及直接关联任务的【探索事实/结论】，最新在前(紧凑：id+摘要+状态，摘要过长会截断，全文用 node_detail(id))。参数均可选：limit(默认 20，上限 100)、before(游标，传上一页返回的 next_before 取更旧的一页；省略/0=最新一页)、q(按摘要关键词过滤)、include_folded(默认 true；已折进冷 digest 的事实仍返回，并带 folded_into_digest 标注——折叠 ≠ 删除)。返回 {facts, total, has_more, next_before}：total 是过滤后的总数，has_more=true 时用 next_before 继续翻页。关联任务条目带 source_task_id/inherited=true 且只读。漏洞看 list_findings。",
		obj(map[string]any{
			"limit":          intp("返回条数，默认 20，上限 100"),
			"before":         intp("分页游标：只返回 id 小于该值的更旧事实；省略或 0 = 最新一页"),
			"q":              str("按事实摘要关键词过滤（不区分大小写）；省略 = 不过滤"),
			"include_folded": map[string]any{"type": "boolean", "description": "是否包含已折叠进冷 digest 的事实，默认 true；false 只过滤当前页（分页计数不变）"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Limit         int    `json:"limit"`
				Before        int64  `json:"before"`
				Q             string `json:"q"`
				IncludeFolded *bool  `json:"include_folded"`
			}
			_ = json.Unmarshal(in, &a)
			limit := a.Limit
			if limit <= 0 {
				limit = factsPageSize
			}
			if limit > 100 {
				limit = 100
			}
			f, hasMore, total, err := t.ts.ListByKindPageWithSources(db.KindFact, a.Before, limit, strings.TrimSpace(a.Q))
			if err != nil {
				return actool.Result{}, err
			}
			ids := make([]int64, 0, len(f))
			for _, n := range f {
				ids = append(ids, n.ID)
			}
			folded, _ := t.ts.FoldedDigestByNode(ids)
			includeFolded := a.IncludeFolded == nil || *a.IncludeFolded
			out := make([]map[string]any, 0, len(f))
			for _, n := range f {
				if digest, ok := folded[n.ID]; ok {
					if !includeFolded {
						continue
					}
					item := compactFact(n)
					item["folded_into_digest"] = digest
					out = append(out, item)
					continue
				}
				out = append(out, compactFact(n))
			}
			res := map[string]any{"facts": out, "total": total, "has_more": hasMore}
			if !includeFolded {
				res["filtered_note"] = "已按 include_folded=false 过滤当前页；total 未调整，完整历史仍以 include_folded=true 为准"
			}
			if hasMore && len(f) > 0 {
				res["next_before"] = f[len(f)-1].ID // 传回它取下一页(更旧的)
			}
			return jsonResult(res)
		})
}

// factSummaryMax caps a fact summary in list_facts output. Facts carry one-line
// conclusions, but nothing enforces brevity; a runaway summary must not bloat a
// whole page. Full text stays available via node_detail(id).
const factSummaryMax = 160

// compactFact is compactNode with the summary rune-capped for list_facts, so a
// page of facts stays bounded regardless of how long any single summary grew.
func compactFact(n *db.Node) map[string]any {
	m := compactNode(n)
	if s, ok := m["summary"].(string); ok && len([]rune(s)) > factSummaryMax {
		m["summary"] = string([]rune(s)[:factSummaryMax]) + "…"
		m["summary_truncated"] = true
	}
	return m
}

func (t *ToolSet) nodeDetail() actool.CoreTool {
	return t.readExpTool("node_detail", "按 id 取本任务或直接关联任务的【探索图节点】内容。继承节点带 source_task_id/inherited=true 且只读。仅限 list_facts/list_findings/graph_overview 返回的探索节点 id；资产请用 list_assets/asset_neighbors。payload 内单串超过 6KB 会按 rune 安全截断并标注（完整原文仍在库中，按需用分页/流量索引取回）。",
		obj(map[string]any{"id": idp("探索图节点 id(非资产 id)")}, "id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(in, &a)
			id := pid(a.ID)
			if id <= 0 {
				return actool.Errorf("id 必填"), nil
			}
			n, err := t.ts.GetNodeWithSources(id)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if n == nil {
				return actool.Errorf(fmt.Sprintf("未找到探索节点 %d。若你想查的是资产，请用 list_assets / asset_neighbors（资产与探索节点是不同的 id 空间，资产 id 不能传给 node_detail）。", id)), nil
			}
			if err := t.ts.PopulateFindingTrafficIDs([]*db.Node{n}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			store := t.ts
			if n.Inherited {
				sources, serr := t.ts.DirectSourceStores()
				if serr != nil {
					return actool.Errorf(serr.Error()), nil
				}
				for _, source := range sources {
					if source.Task.TaskID == n.SourceTaskID {
						store = source.Store
						break
					}
				}
			}
			if err := store.PopulateEvidenceReadState([]*db.Node{n}); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			// 大字段裁剪：payload 里单串超限（整页响应原文塞进证据）时截断并标记，
			// 完整原文仍在 DB/流量索引里，按需分页取回。未超限保持原字节。
			if raw, clipped := clipPayloadStrings(n.Payload, payloadClipMaxBytes); clipped {
				n.Payload = raw
			}
			return jsonResult(n) // payload incl. detail / evidence (clipped if oversized), plus explicit finding IDs
		})
}
