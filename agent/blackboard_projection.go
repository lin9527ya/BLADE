package agent

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

// populateGoalsAndHints fills goals, active hints, and exact pending_hints
// count into out using compact projections shared across Planner and Worker.
func (t *ToolSet) populateGoalsAndHints(out map[string]any, goalsCap int) {
	if goalsCap <= 0 {
		goalsCap = 100
	}
	goals, _ := t.ts.ListByKind(db.KindGoal, goalsCap)
	goalIDs := make([]int64, 0, len(goals))
	for _, g := range goals {
		goalIDs = append(goalIDs, g.ID)
	}
	progress, _ := t.ts.GoalProgressFor(goalIDs)
	gsum := make([]map[string]any, 0, len(goals))
	for _, g := range goals {
		var p map[string]any
		_ = json.Unmarshal(g.Payload, &p)
		row := map[string]any{"id": g.ID, "state": g.State, "text": p["text"]}
		// The acceptance check must be visible where goals are read; otherwise the
		// planner judges completion from memory of its own prose.
		if acc, ok := p["acceptance"].(string); ok && strings.TrimSpace(acc) != "" {
			row["acceptance"] = clipLine(acc, 160)
		}
		if pr, ok := progress[g.ID]; ok {
			row["intent_total"] = pr.IntentTotal
			row["open_intents"] = pr.Open
			row["running_intents"] = pr.Running
			row["waiting_intents"] = pr.Waiting
			row["done_intents"] = pr.Done
			row["evidence_total"] = pr.Evidence
		}
		gsum = append(gsum, row)
	}
	out["goals"] = gsum
	// Cheap read-side default for the planning loop. The planner can still choose
	// any goal; goal_board uses the same selector when goal_id is omitted.
	// Only computed for the planner view: the worker's situation does not need it,
	// and ActiveGoalID runs the same 4-EXISTS starving query the budget snapshot
	// already ran this round.
	if t.ts != nil && t.worker == "planner" {
		if id := t.ts.ActiveGoalID(); id > 0 {
			out["active_goal_id"] = id
		}
	}

	hints, _ := t.ts.ListByKindState(db.KindHint, db.StateHintActive, db.MaxActiveHints)
	hsum := make([]map[string]any, 0, len(hints))
	for _, h := range hints {
		var p map[string]any
		_ = json.Unmarshal(h.Payload, &p)
		hint := map[string]any{"id": h.ID, "state": h.State, "text": p["text"]}
		if p["asset_ids"] != nil {
			hint["asset_ids"] = p["asset_ids"]
		}
		if findingTrafficBindingEnabled() && p["traffic_refs"] != nil {
			hint["traffic_refs"] = p["traffic_refs"]
		}
		hsum = append(hsum, hint)
	}
	out["hints"] = hsum
	if n, err := t.ts.CountByKindState(db.KindHint, db.StateHintActive); err == nil {
		out["pending_hints"] = n
	}
}

func (t *ToolSet) populateTaskAndScope(out map[string]any) {
	if description, goal, err := t.ts.Root(); err == nil {
		out["task"] = map[string]any{"description": description, "goal": goal}
	}
	if t.as != nil && t.ts != nil && t.taskID > 0 {
		if cc, err := t.ts.CampaignContext(); err == nil && cc != nil {
			out["campaign"] = cc
		}
	}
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
}

func (t *ToolSet) populatePriorKnowledge(out map[string]any) {
	if ks := t.companyKnowledgeRows(); len(ks) > 0 {
		lines := make([]string, 0, len(ks))
		for _, k := range ks {
			lines = append(lines, renderKnowledgeLine(k))
		}
		out["company_knowledge"] = lines
		out["company_knowledge_note"] = "以上来自同公司【其它任务】的沉淀（只读）：当先验用，需要时自己复核；" +
			"它们不代表本任务已测过——本任务的进度仍以本任务图为准。"
	}
	if t.as != nil && t.taskID > 0 {
		if lines := t.playbookLines(); len(lines) > 0 {
			out["matching_playbooks"] = lines
			out["matching_playbooks_note"] = "以上是历史沉淀的同类完整打法（exploit）与过程技巧（technique，标 [技巧]）卡片索引（全局指纹库，只读；按指纹匹配强度排序，命中多少就按字符预算尽量展开，溢出时用 lookup_playbooks 取全部）。" +
				"平台会在目标指纹确认后为每张命中卡自动创建验证意图；普通意图先按最强卡片或 lookup_playbooks 取步骤快速验证（查绕过技巧可传 barriers/q）。" +
				"先确认目标指纹/障碍与卡片一致；历史命中不代表目标一定有洞，仍要实际触发；技巧卡不是完整利用链。验证后用 record_playbook_feedback 回报 worked/failed。"
		}
		if matches, err := t.as.MatchCVEsForTask(t.taskID, 3); err == nil && len(matches) > 0 {
			lines := make([]string, 0, len(matches))
			for _, m := range matches {
				lines = append(lines, renderCVEMatchLine(m))
			}
			out["matching_cves"] = lines
			out["matching_cves_note"] = "以上是按本任务范围内资产指纹/产品/版本匹配到的 CVE 库条目（全局只读线索）。" +
				"**CVE/版本匹配不是证据**：具体到某台资产时用 lookup_cves(asset_id=...) 取详情与 probe_guide；" +
				"有脚本且目标明确时才用 cve_exploit 实际触发。cve_exploit 只返回输出/execution_id，不会自动产生 finding/foothold。"
		}
	}
}

func (t *ToolSet) populateCoverageSummary(out map[string]any) {
	if t.as == nil || t.ts == nil || t.taskID <= 0 {
		return
	}
	m := map[string]any{}
	if !t.coverageDisabled {
		if cov, err := t.as.TaskCoverageWithSources(t.taskID); err == nil {
			m["denominator"] = cov.Denominator
			m["tested"] = cov.Tested
			m["by_type"] = cov.ByType
			m["note"] = "coverage 是事实锚点口径的粗略参考（含直接关联任务），不是终态验收；具体资产的覆盖情况以这里的 coverage 为准。list_untested_assets 只是 fact 级 backlog，按需参考。"
			if cov.Denominator == 0 {
				m["pct"] = nil
				m["status"] = "范围未锚定"
			} else {
				m["pct"] = cov.Pct
			}
		}
	}
	if hosts, err := t.as.HostsByTaskWithSources(t.taskID); err == nil {
		m["host_count"] = len(hosts)
	}
	if len(m) > 0 {
		out["coverage"] = m
	}
	// Explicit coverage frontier for universal (∀) coverage goals: surface up to
	// 8 untested in-scope assets directly in the Planner view so it can turn
	// uncovered buckets into target-bound intents instead of guessing.
	if t.worker == "planner" && !t.coverageDisabled {
		if untested, total, err := t.as.ListUntestedAssetsWithSources(t.taskID, "", 8, 0); err == nil && len(untested) > 0 {
			frontier := make([]map[string]any, 0, len(untested))
			for _, a := range untested {
				frontier = append(frontier, map[string]any{
					"asset_id": a.ID,
					"type":     a.Type,
					"target":   a.Label,
					"status":   "untested",
				})
			}
			out["coverage_frontier"] = frontier
			out["coverage_frontier_total"] = total
		}
	}
}

func (t *ToolSet) populateActiveTunnels(out map[string]any) {
	if t.execService == nil || t.taskID <= 0 {
		return
	}
	rows, err := t.execService.ActiveForTask(t.taskIDStr())
	if err != nil {
		out["execution_state_unknown"] = true
		return
	}
	if len(rows) == 0 {
		return
	}
	var tunnels []map[string]any
	for _, r := range rows {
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

// workerSituationData builds a lean situational projection tailored for a single
// cold-started per-intent worker. Unlike graphOverviewDataInternalWithAttention,
// it omits planner-only scheduling/backlog/archive sections, related_tasks prose,
// cold graph loads, folded_facts N+1 queries, and unused AD scans on non-AD tasks.
func (t *ToolSet) workerSituationData() map[string]any {
	out := map[string]any{}
	t.populateGoalsAndHints(out, 10)
	t.populatePassiveHoneypotSignals(out)
	t.populatePriorKnowledge(out)
	t.populateTaskAndScope(out)
	t.populateActiveTunnels(out)

	// Findings window + authoritative total so worker avoids duplicate finding reports.
	const workerFindingCap = 8
	vulnNodes, _ := t.ts.ListActiveFindings(workerFindingCap)
	if total, err := t.ts.CountActiveFindings(); err == nil {
		out["findings_total"] = total
	} else {
		out["findings_total"] = len(vulnNodes)
	}
	fids := make([]int64, 0, len(vulnNodes))
	for _, n := range vulnNodes {
		fids = append(fids, n.ID)
	}
	findingProducers, _ := t.ts.FactProducersForNodes(fids)
	findingList := make([]map[string]any, 0, len(vulnNodes))
	for _, n := range vulnNodes {
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		m := map[string]any{"id": n.ID, "summary": fp["summary"]}
		if from := findingProducers[n.ID]; from > 0 {
			m["from_intent"] = from
		}
		findingList = append(findingList, m)
	}
	out["finding_list"] = findingList

	// Recent facts slice solely for capabilities; area-specific dead-ends are
	// injected per-intent at the tail via ScopedWorkerContext so the shared
	// task-level KV cache prefix stays lean and cross-asset noise stays out.
	factNodes, _ := t.ts.ListByKind(db.KindFact, 60)
	if total, err := t.ts.CountByKind(db.KindFact); err == nil {
		out["facts"] = total
	} else {
		out["facts"] = len(factNodes)
	}
	capCounts := map[string]int{}
	for _, n := range factNodes {
		var fp map[string]any
		if json.Unmarshal(n.Payload, &fp) != nil {
			continue
		}
		if en, ok := fp["enables"].([]any); ok {
			for _, v := range en {
				if sv, ok := v.(string); ok {
					capCounts[sv]++
				}
			}
		}
	}
	if len(capCounts) > 0 {
		out["capabilities"] = capCounts
	}

	// Active loot (footholds & credentials) so workers reuse existing access instead of re-exploiting.
	const workerLootCap = 6
	fhWindow, _ := t.ts.ListByKindState(db.KindFoothold, db.StateLootActive, workerLootCap)
	crWindow, _ := t.ts.ListByKindState(db.KindCredential, db.StateLootActive, workerLootCap)
	if total, err := t.ts.CountByKind(db.KindFoothold); err == nil {
		out["footholds_total"] = total
	}
	if total, err := t.ts.CountByKind(db.KindCredential); err == nil {
		out["credentials_total"] = total
	}
	lootIDs := make([]int64, 0, len(fhWindow)+len(crWindow))
	for _, n := range fhWindow {
		lootIDs = append(lootIDs, n.ID)
	}
	for _, n := range crWindow {
		lootIDs = append(lootIDs, n.ID)
	}
	lootProducers, _ := t.ts.FactProducersForNodes(lootIDs)
	usedLoot, _ := t.ts.LootUsedMap(lootIDs)
	out["footholds"] = compactLoot(fhWindow, lootProducers, usedLoot, "access", "privilege", "protocol", "host", "port", "url")
	out["credentials"] = compactCredentials(crWindow, lootProducers, usedLoot)

	// Skip AD/Cloud 20k-edge path traversal completely when no topology nodes exist.
	adCount, _ := t.ts.CountByKind(db.KindADObject)
	cloudCount, _ := t.ts.CountByKind(db.KindCloudObject)
	if adCount+cloudCount > 0 {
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
	applyProjectionBudgetWith(out, 32000)
	return out
}

func intentNodeIDs(nodes []*db.Node) []int64 {
	ids := make([]int64, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

func slimIntentNodes(nodes []*db.Node, parents map[int64][]int64) []map[string]any {
	slim := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		var p map[string]any
		if json.Unmarshal(n.Payload, &p) != nil || p == nil {
			p = map[string]any{}
		}
		p["id"], p["state"], p["priority"] = n.ID, n.State, n.Priority
		if n.State == "open" && !n.CreatedAt.IsZero() {
			p["waiting_minutes"] = ageMinutesStable(n.CreatedAt)
		}
		if n.Schedule != nil {
			p["schedule"] = n.Schedule
		}
		if ids := parents[n.ID]; len(ids) > 0 {
			p["parents"] = ids
		}
		slim = append(slim, slimIntentSummary(p))
	}
	return slim
}

// slimIntentSummary omits large result bodies, not the distinctions between
// experiments. In particular, a long direction or hypothesis must not become
// indistinguishable solely because its first 100 characters match a sibling.
func slimIntentSummary(in map[string]any) map[string]any {
	out := map[string]any{"id": in["id"], "state": in["state"]}
	for _, field := range []string{
		"summary", "priority", "waiting_minutes", "schedule", "attempts", "last_outcome", "park_reason",
		"asset_ids", "parents", "parent_ids", "parent_kinds", "hypothesis",
		"success_criteria", "stop_condition", "risk_area", "route", "mechanism",
		"depends_on", "depends_on_mode",
	} {
		if value, ok := in[field]; ok && value != nil {
			out[field] = value
		}
	}
	if _, ok := out["asset_ids"]; !ok {
		if ids, ok := in["target_ids"]; ok && ids != nil {
			out["asset_ids"] = ids
		} else if id, ok := in["target_id"]; ok && id != nil && id != "" {
			out["asset_ids"] = []any{id}
		}
	}
	if contract, ok := in["contract"].(map[string]any); ok {
		keys := map[string]any{}
		for _, field := range []string{"route", "mechanism", "produces"} {
			if value, ok := contract[field]; ok && value != nil {
				keys[field] = value
			}
		}
		if len(keys) > 0 {
			out["contract"] = keys
		}
	}
	if v, ok := in["goal_link_verified"]; ok && v != nil {
		out["goal_link_verified"] = v
	}
	if v, ok := in["capability_produces_missing"]; ok && v != nil {
		out["capability_produces_missing"] = v
	}
	if p, _ := in["pinned"].(bool); p {
		out["pinned"] = true
	}
	if cp, ok := compactIntentCheckpoint(in["checkpoint"]); ok {
		out["checkpoint"] = cp
	}
	if res, ok := compactIntentResult(in["result"]); ok {
		out["result"] = res
	}
	return out
}

func compactIntentCheckpoint(raw any) (map[string]any, bool) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, false
	}
	out := map[string]any{}
	if s := clipLine(asText(m["summary"]), 200); s != "" {
		out["summary"] = s
	}
	if ns, ok := m["next_steps"].([]any); ok && len(ns) > 0 {
		if len(ns) > 4 {
			ns = ns[:4]
		}
		out["next_steps"] = ns
	}
	if oq, ok := m["open_questions"].([]any); ok && len(oq) > 0 {
		if len(oq) > 4 {
			oq = oq[:4]
		}
		out["open_questions"] = oq
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func compactIntentResult(raw any) (map[string]any, bool) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, false
	}
	out := map[string]any{}
	if st := strings.TrimSpace(asText(m["status"])); st != "" {
		out["status"] = st
	}
	if s := clipLine(asText(m["summary"]), 240); s != "" {
		out["summary"] = s
	}
	if oq, ok := m["open_questions"].([]any); ok && len(oq) > 0 {
		if len(oq) > 4 {
			oq = oq[:4]
		}
		out["open_questions"] = oq
	}
	if ev, ok := m["evidence_ids"].([]any); ok && len(ev) > 0 {
		if len(ev) > 6 {
			ev = ev[:6]
		}
		out["evidence_ids"] = ev
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// blackboardDeltaCore builds a genuinely lightweight incremental projection for
// warm Planner hot sessions without running full-graph coldGraph/AD/related_tasks/
// 5000-edge queries first and throwing them away afterwards.
func appendUniqueCap(ids []int64, seen map[int64]bool, id int64, capLimit int) []int64 {
	if id <= 0 || seen[id] || len(ids) >= capLimit {
		return ids
	}
	seen[id] = true
	return append(ids, id)
}

func (t *ToolSet) populateDeltaChangedEntities(out map[string]any, changes db.BlackboardChanges) {
	if len(changes.Changes) == 0 {
		return
	}
	const deltaEntityCap = 8
	var findingIDs, footholdIDs, credentialIDs []int64
	seenFinding, seenFoothold, seenCred := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	for _, c := range changes.Changes {
		if c.NodeID == nil || c.Operation == "delete" {
			continue
		}
		kind := c.Kind
		if c.Entity == "finding" {
			kind = db.KindFinding
		}
		switch kind {
		case db.KindFinding:
			findingIDs = appendUniqueCap(findingIDs, seenFinding, *c.NodeID, deltaEntityCap)
		case db.KindFoothold:
			footholdIDs = appendUniqueCap(footholdIDs, seenFoothold, *c.NodeID, deltaEntityCap)
		case db.KindCredential:
			credentialIDs = appendUniqueCap(credentialIDs, seenCred, *c.NodeID, deltaEntityCap)
		}
	}
	if len(findingIDs) > 0 {
		if nodes, err := t.ts.NodesByIDs(findingIDs); err == nil && len(nodes) > 0 {
			producers, _ := t.ts.FactProducersForNodes(findingIDs)
			rows := make([]map[string]any, 0, len(nodes))
			for _, n := range nodes {
				row := compactFinding(n)
				if from := producers[n.ID]; from > 0 {
					row["from_intent"] = from
				}
				rows = append(rows, row)
			}
			out["delta_findings"] = rows
		}
	}
	lootIDs := make([]int64, 0, len(footholdIDs)+len(credentialIDs))
	lootIDs = append(lootIDs, footholdIDs...)
	lootIDs = append(lootIDs, credentialIDs...)
	if len(lootIDs) == 0 {
		return
	}
	nodes, err := t.ts.NodesByIDs(lootIDs)
	if err != nil || len(nodes) == 0 {
		return
	}
	byID := make(map[int64]*db.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	producers, _ := t.ts.FactProducersForNodes(lootIDs)
	usedLoot, _ := t.ts.LootUsedMap(lootIDs)
	if len(footholdIDs) > 0 {
		var fhNodes []*db.Node
		for _, id := range footholdIDs {
			if n := byID[id]; n != nil {
				fhNodes = append(fhNodes, n)
			}
		}
		if len(fhNodes) > 0 {
			out["delta_footholds"] = compactLoot(fhNodes, producers, usedLoot, "access", "privilege", "protocol", "host", "port", "url")
		}
	}
	if len(credentialIDs) > 0 {
		var crNodes []*db.Node
		for _, id := range credentialIDs {
			if n := byID[id]; n != nil {
				crNodes = append(crNodes, n)
			}
		}
		if len(crNodes) > 0 {
			out["delta_credentials"] = compactCredentials(crNodes, producers, usedLoot)
		}
	}
}

// populateDriftSignals adds the planner-only structural drift diagnostics:
// intents with no goal link, open goals with no live intent, the active deepen
// focus age, and the candidate/confirmed finding split. They are descriptive,
// not scheduling inputs; seeing them early is what lets the planner correct a
// direction before momentum/focus compounds it.
func (t *ToolSet) populateDriftSignals(out map[string]any) {
	if t == nil || t.ts == nil {
		return
	}
	drift := map[string]any{}
	if n, err := t.ts.CountIntentsWithoutGoal(); err == nil {
		drift["intents_without_goal"] = n
	}
	if n, err := t.ts.CountDeclaredGoalUnlinked(); err == nil {
		drift["intents_goal_unlinked_declared"] = n
	}
	if n, err := t.ts.CountUnverifiedGoalLinkedIntents(); err == nil && n > 0 {
		drift["intents_goal_link_unverified"] = n
	}
	if n, err := t.ts.CountCapabilityProducesMissingIntents(); err == nil && n > 0 {
		drift["intents_capability_produces_missing"] = n
	}
	if n, err := t.ts.CountUnanchoredObservedFacts(); err == nil && n > 0 {
		drift["unanchored_observed_facts"] = n
	}
	if n, err := t.ts.CountOpenGoalsWithoutLiveIntent(); err == nil {
		drift["open_goals_without_live_intent"] = n
	}
	if n, err := t.ts.CountOpenGoalsWaitingOnly(); err == nil {
		drift["open_goals_waiting_only"] = n
	}
	if ids, err := t.ts.LiveIntentIDsWithoutGoal(5); err == nil && len(ids) > 0 {
		drift["intents_without_goal_ids"] = ids
	}
	if goals, err := t.ts.ListByKind(db.KindGoal, 100); err == nil {
		goalIDs := make([]int64, 0, len(goals))
		for _, g := range goals {
			if g != nil && g.State == "open" {
				goalIDs = append(goalIDs, g.ID)
			}
		}
		if stats, derr := t.ts.GoalDriftFor(goalIDs); derr == nil {
			gaps := make([]map[string]any, 0, 8)
			for _, id := range goalIDs {
				d, ok := stats[id]
				if !ok || len(gaps) >= 8 {
					continue
				}
				if !d.Blocked && !d.NoLive && d.Waiting == 0 && d.LastEvidenceAgeMinutes >= 0 && d.DirectNoYield == 0 {
					continue
				}
				row := map[string]any{
					"id": id, "no_live": d.NoLive, "blocked": d.Blocked, "waiting_intents": d.Waiting,
					"direct_no_yield": d.DirectNoYield,
				}
				if d.LastEvidenceAgeMinutes >= 0 {
					row["last_evidence_age_min"] = stabilizeAgeMinutes(d.LastEvidenceAgeMinutes)
				}
				gaps = append(gaps, row)
			}
			if len(gaps) > 0 {
				drift["goal_gaps"] = gaps
			}
		}
	}
	if focus, err := t.ts.GetExplorationFocus(); err == nil && focus.Mode == db.ExploreModeDeepen {
		drift["focus_mode"] = focus.Mode
		if age, ok := focus.Age(time.Now()); ok {
			drift["focus_age_min"] = stabilizeAgeMinutes(int(age.Minutes()))
		}
	}
	active, aerr := t.ts.CountActiveFindings()
	confirmed, cerr := t.ts.CountConfirmedFindings()
	if aerr == nil && cerr == nil {
		candidates := active - confirmed
		if candidates < 0 {
			candidates = 0
		}
		drift["findings_candidate_total"] = candidates
		drift["findings_confirmed_total"] = confirmed
		if confirmed > 0 {
			drift["candidate_confirmed_ratio"] = math.Round(float64(candidates)/float64(confirmed)*100) / 100
		}
	}
	// Outcome distribution by goal ownership: the ratio this whole change exists
	// to move. If off-goal branches keep producing most facts/findings, the
	// incentives are still wrong regardless of what the prompt says.
	if share, n, err := t.ts.UnlinkedYieldShare(); err == nil && n > 0 {
		drift["unlinked_branch_yield_share"] = math.Round(share*100) / 100
		drift["yielded_facts_total"] = n
	}
	if mins, err := t.ts.StarvingGoalAgeMinutes(); err == nil && mins >= 0 {
		drift["goal_gap_age_min"] = mins
	}
	if share, n, err := t.ts.HighPrioritySelfAssignedShare(); err == nil && n > 0 {
		drift["priority_self_assigned_gt8_share"] = math.Round(share*100) / 100
	}
	if loops, err := t.ts.RepeatedCommandIntents(3, 5); err == nil && len(loops) > 0 {
		rows := make([]map[string]any, 0, len(loops))
		for _, l := range loops {
			rows = append(rows, map[string]any{"intent_id": l.IntentID, "count": l.Count, "command": l.Command})
		}
		drift["repeated_command_intents"] = rows
	}
	if loops, err := t.ts.RepeatedOutputIntents(2, 5); err == nil && len(loops) > 0 {
		rows := make([]map[string]any, 0, len(loops))
		for _, l := range loops {
			rows = append(rows, map[string]any{"intent_id": l.IntentID, "count": l.Count, "sha256": l.SHA256})
		}
		drift["repeated_output_intents"] = rows
	}
	if len(drift) > 0 {
		// Advisory only: highlight signals that usually deserve a second look.
		// They never change scheduling or reject intents; the planner decides.
		var review []string
		if share, ok := drift["unlinked_branch_yield_share"].(float64); ok && share >= 0.5 {
			review = append(review, "多数产出来自无目标分支")
		}
		if share, ok := drift["priority_self_assigned_gt8_share"].(float64); ok && share >= 0.25 {
			review = append(review, "大量高优先级由规划者自行指定")
		}
		if gaps, ok := drift["goal_gaps"].([]map[string]any); ok && len(gaps) > 0 {
			review = append(review, "存在目标缺口")
		}
		if mins, ok := drift["focus_age_min"].(int); ok && mins >= 120 {
			review = append(review, "当前 focus 已持续较久")
		}
		if n, ok := drift["intents_goal_link_unverified"].(int); ok && n > 0 {
			review = append(review, "存在与目标无结构关联的活跃意图")
		}
		if n, ok := drift["intents_capability_produces_missing"].(int); ok && n > 0 {
			review = append(review, "存在未声明能力产出的能力目标意图")
		}
		if n, ok := drift["unanchored_observed_facts"].(int); ok && n > 0 {
			review = append(review, "存在只有文字说明、无结构化锚点的 observed 事实")
		}
		if loops, ok := drift["repeated_command_intents"].([]map[string]any); ok && len(loops) > 0 {
			review = append(review, "有运行中的意图重复执行相同命令")
		}
		if loops, ok := drift["repeated_output_intents"].([]map[string]any); ok && len(loops) > 0 {
			review = append(review, "有运行中的意图反复得到相同输出")
			if cmds, ok2 := drift["repeated_command_intents"].([]map[string]any); ok2 && len(cmds) > 0 {
				review = append(review, "存在疑似消耗型蜜罐/空转迹象：意图重复执行相同命令且输出重复（仅建议复核，不自动停止探索）")
			}
		}
		if gaps, err := t.ts.OutstandingProofGaps(3); err == nil {
			for _, g := range gaps {
				if g.Severity == "critical" || g.Severity == "high" {
					review = append(review, "存在未闭合的高价值证据缺口（open_proof_gap）")
					break
				}
			}
		}
		if low, lerr := t.ts.LowSeverityDerivedLiveIntents(3); lerr == nil && len(low) > 0 {
			review = append(review, "有低危发现派生的意图仍在占用运行槽位")
		}
		if len(review) > 0 {
			drift["review_suggested"] = review
		}
		out["drift"] = drift
	}
	// Advisory breadth/depth signals: facts only, no prescription. The planner
	// decides whether to deepen a productive route, switch width, or keep waiting.
	if stats, err := t.ts.RouteScorecard(12); err == nil && len(stats) > 0 {
		hint := map[string]any{}
		var stalled, productive, dormant []string
		for _, r := range stats {
			if r.Route == "" {
				continue
			}
			switch r.ROIHint {
			case "stalled":
				if len(stalled) < 5 {
					stalled = append(stalled, r.Route)
				}
			case "high_yield", "promising":
				if len(productive) < 5 {
					productive = append(productive, r.Route)
				}
			}
			if r.Intents > 0 && r.Open+r.Running == 0 {
				if len(dormant) < 5 {
					dormant = append(dormant, r.Route)
				}
			}
		}
		if len(stalled) > 0 {
			hint["stalled_routes"] = stalled
		}
		if len(productive) > 0 {
			hint["productive_routes"] = productive
		}
		if len(dormant) > 0 {
			hint["routes_without_live_intent"] = dormant
		}
		if gaps, gerr := t.ts.OutstandingProofGaps(5); gerr == nil && len(gaps) > 0 {
			rows := make([]map[string]any, 0, len(gaps))
			for _, g := range gaps {
				rows = append(rows, map[string]any{"id": g.ID, "severity": g.Severity, "summary": clipLine(g.Summary, 120), "age_min": g.AgeMin})
			}
			hint["proof_gaps"] = rows
			out["proof_gaps"] = rows
		}
		if low, lerr := t.ts.LowSeverityDerivedLiveIntents(5); lerr == nil && len(low) > 0 {
			rows := make([]map[string]any, 0, len(low))
			for _, l := range low {
				rows = append(rows, map[string]any{
					"intent_id": l.IntentID, "finding_id": l.FindingID, "severity": l.Severity,
					"summary": clipLine(l.Summary, 100),
				})
			}
			hint["low_severity_finding_branches"] = rows
		}
		if costs, cerr := t.ts.RouteCostStats(5); cerr == nil && len(costs) > 0 {
			rows := make([]map[string]any, 0, len(costs))
			for _, c := range costs {
				rows = append(rows, map[string]any{
					"route": c.Route, "tokens": c.InputTokens + c.OutputTokens + c.CacheRead + c.CacheWrite,
					"cache_hit_rate": math.Round(c.CacheHitRate*100) / 100,
				})
			}
			hint["route_cost"] = rows
		}
		if len(hint) > 0 {
			out["exploration_hint"] = hint
		}
	}
	if hyps, err := t.ts.ListHypotheses(10); err == nil && len(hyps) > 0 {
		rows := make([]map[string]any, 0, len(hyps))
		for _, h := range hyps {
			row := map[string]any{"id": h.ID, "state": h.State, "summary": h.Summary,
				"supports": h.Supports, "refutes": h.Refutes}
			if h.Hypothesis != "" {
				row["hypothesis"] = clipLine(h.Hypothesis, 160)
			}
			rows = append(rows, row)
		}
		out["hypotheses"] = rows
	}
}

// populatePassiveHoneypotSignals emits review-only behavior signals that often
// indicate a consumption honeypot (fake progress / endless pages / repeated
// output). It never schedules, stops, or downgrades exploration by itself.
func (t *ToolSet) populatePassiveHoneypotSignals(out map[string]any) {
	if t == nil || t.ts == nil || out == nil {
		return
	}
	signals := make([]map[string]any, 0, 6)
	if rows, err := t.ts.RepeatedOutputIntents(2, 5); err == nil {
		for _, r := range rows {
			signals = append(signals, map[string]any{
				"kind": "repeated_output", "intent_id": r.IntentID, "count": r.Count,
				"sha256": r.SHA256, "hint": "同一意图重复得到相同输出，可能是换皮/虚假进展；请核对是否有新增有效证据",
			})
		}
	}
	if rows, err := t.ts.RepeatedCommandIntents(3, 5); err == nil {
		for _, r := range rows {
			signals = append(signals, map[string]any{
				"kind": "repeated_command", "intent_id": r.IntentID, "count": r.Count,
				"command": clipLine(r.Command, 120),
				"hint":    "同一意图反复执行相同命令，可能陷入消耗型蜜罐或空转；请评估是否换路线/收尾",
			})
		}
	}
	if stats, err := t.ts.RouteScorecard(12); err == nil {
		for _, r := range stats {
			if r.Route != "" && r.ROIHint == "stalled" {
				signals = append(signals, map[string]any{
					"kind": "stalled_route", "route": r.Route, "intents": r.Intents,
					"hint": "该路线长期无有效产出，可能被诱饵牵着走；仅建议复核",
				})
			}
		}
	}
	reviews, _ := t.ts.ListHoneypotReviews("", 10)
	rrows := make([]map[string]any, 0, len(reviews))
	for _, r := range reviews {
		rrows = append(rrows, map[string]any{
			"id": r.ID, "status": r.Status, "signal_kind": r.SignalKind,
			"host": r.Host, "asset_id": r.AssetID, "note": clipLine(r.Note, 120),
			"updated_at": r.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
		})
	}
	if len(signals) > 0 || len(rrows) > 0 {
		out["honeypot_signals"] = map[string]any{
			"review_only": true,
			"note":        "被动行为/流量信号与复核台账：仅作为复核建议，不自动停止或降级探索；需人工/规划者结合证据判断",
			"signals":     signals,
			"reviews":     rrows,
		}
	}
}

func (t *ToolSet) blackboardDeltaCore(limit int, changes db.BlackboardChanges) map[string]any {
	out := map[string]any{}
	// Delta rounds are 4 out of 5 wakes by default and deliberately stay small
	// (see blackboard_optimization_test: full-only keys must not leak in). The
	// task goal is not lost: Plan() pins the live goal anchor at the head of the
	// per-round input every round, including delta rounds.
	t.populateGoalsAndHints(out, 100)
	t.populatePassiveHoneypotSignals(out)
	t.populateCoverageSummary(out)
	if health := t.graphHealth(); len(health) > 0 {
		out["graph_health"] = health
	}

	openNodes := t.openIntentWindow(16)
	runNodes, _ := t.ts.ListByKindState(db.KindIntent, "running", 10)
	pausedNodes, _ := t.ts.ListByKindState(db.KindIntent, "paused", 8)
	parentIDs := append(intentNodeIDs(openNodes), intentNodeIDs(runNodes)...)
	parentIDs = append(parentIDs, intentNodeIDs(pausedNodes)...)
	parents, _ := t.ts.DerivedParentsForNodes(parentIDs)
	out["open_intents"] = slimIntentNodes(openNodes, parents)
	out["running_intents"] = slimIntentNodes(runNodes, parents)
	if len(pausedNodes) > 0 {
		out["paused_intents"] = slimIntentNodes(pausedNodes, parents)
	}
	// 休眠意图也要给明细：只有计数的话，planner 看不出它在等哪条前置，
	// 也就无法判断是该补前置、改写 requires，还是放弃这条方向。
	if waitingNodes, _ := t.ts.ListByKindState(db.KindIntent, db.StateIntentWaiting, 8); len(waitingNodes) > 0 {
		out["waiting_intent_list"] = slimIntentNodes(waitingNodes, parents)
	}
	// Delta rounds used to omit finished intents entirely; a direction that just
	// ended then looked "never dispatched" and was re-issued. Keep a bounded
	// newest window of terminal intents (same lineage shape as the full view).
	const deltaRecentDoneCap = 12
	if recentDone := recentTerminalIntents(t.ts, deltaRecentDoneCap); len(recentDone) > 0 {
		lineageParents, lineageYields, lineageKinds := scopedIntentLineage(t.ts, openNodes, runNodes, pausedNodes, recentDone)
		out["recent_done_intents"] = compactIntents(recentDone, lineageParents, lineageYields, lineageKinds)
	}
	t.populatePortfolioSignals(out)

	totals := map[string]any{}
	if states, err := t.ts.CountIntentStates(); err == nil {
		delete(states, db.StateIntentDeleted)
		totals["intents"] = states
	}
	if snap, err := t.ts.IntentDispatchSnapshot(); err == nil {
		_, exploreClaimable := snap.ExploreWorkCounts()
		out["claimable_intents"] = exploreClaimable
		out["validation_open_intents"] = snap.ValidationOpen
		out["validation_claimable_intents"] = snap.ValidationClaimable
		out["validation_running_intents"] = snap.ValidationRunning
		out["blocked_open_intents"] = snap.Blocked
		out["strict_blocked_intents"] = snap.Blocked
		if snap.Blocked > 0 {
			if blocked, berr := t.ts.ListBlockedOpenIntents(10); berr == nil && len(blocked) > 0 {
				out["blocked_intents"] = blocked
			}
		}
		out["frontier_open"] = snap.ExploreOpen
		// waiting_intents 是休眠等前置的方向：不可领、不占槽位，但也不是已覆盖。
		// 计数必须出现，否则 planner 看见 frontier 空了会以为"没方向了"而重派
		// 一条一模一样的意图（它会再次进入 waiting，纯浪费一轮）。
		out["waiting_intents"] = snap.Waiting
		totals["waiting_intents"] = snap.Waiting
		totals["open_intents"] = snap.ExploreOpen
		totals["claimable"] = exploreClaimable
	}
	if dt, err := t.ts.CountFinishedIntents(); err == nil {
		out["done_intents_total"] = dt
		totals["done_intents"] = dt
	}
	if total, err := t.ts.CountByKindExcludingState(db.KindIntent, db.StateIntentDeleted); err == nil {
		out["intents_total"] = total
	}
	if total, err := t.ts.CountActiveFindings(); err == nil {
		out["findings_total"] = total
		totals["findings"] = total
	}
	if total, err := t.ts.CountConfirmedFindings(); err == nil {
		out["findings_confirmed_total"] = total
		totals["confirmed_findings"] = total
	}
	if total, err := t.ts.CountByKind(db.KindFact); err == nil {
		out["facts"] = total
		totals["facts"] = total
	}
	if total, err := t.ts.CountByKind(db.KindFoothold); err == nil {
		out["footholds_total"] = total
		totals["footholds"] = total
	}
	if total, err := t.ts.CountByKind(db.KindCredential); err == nil {
		out["credentials_total"] = total
		totals["credentials"] = total
	}
	if total, err := t.ts.CountEdges(); err == nil {
		out["edges_total"] = total
		totals["edges"] = total
	}

	// Route distribution directly from SQL (with lightweight local recent slice).
	if stats, rerr := t.ts.RouteDistribution(20); rerr == nil && len(stats) > 0 {
		routes := make([]map[string]any, 0, len(stats))
		for _, st := range stats {
			routes = append(routes, map[string]any{
				"route": st.Route, "intents": st.Intents, "open": st.Open,
				"running": st.Running, "done": st.Done,
			})
		}
		out["routes"] = routes
	}

	// Unconsumed facts, branch review, capabilities & ruled_out over bounded recent window.
	factNodes, _ := t.ts.ListByKind(db.KindFact, 120)
	factIDs := make([]int64, 0, len(factNodes))
	for _, n := range factNodes {
		factIDs = append(factIDs, n.ID)
	}
	childIntents, _ := t.ts.DerivedChildrenForNodes(factIDs)
	covered, _ := t.ts.CoveredMembers()
	var hotAtRender map[int64]bool
	if len(covered) > 0 {
		if hot, err := t.ts.HotNodeIDs(); err == nil {
			hotAtRender = hot
		}
	}
	coldHidden := func(id int64) bool { _, c := covered[id]; return c && !hotAtRender[id] }
	tracking, traceErr := t.ts.LeadTraceReport("", "", 20, 0)
	if traceErr != nil {
		out["lead_tracking_status"] = map[string]any{"state": "unknown", "error": traceErr.Error()}
	}
	if tracking != nil {
		factProducers, _ := t.ts.FactProducersForNodes(factIDs)
		recentLeads := make([]map[string]any, 0, 20)
		for _, lead := range tracking.PendingPreview {
			row := map[string]any{
				"id": lead.ID, "from_fact": lead.FactID, "state": lead.State,
				"kind": lead.Kind, "asset_ids": lead.AssetIDs, "age_min": ageMinutesStable(lead.FactCreatedAt),
			}
			addLeadTextPreview(row, lead.Text, lead.FactID)
			if source := factProducers[lead.FactID]; source > 0 {
				row["from_intent"] = source
			}
			recentLeads = append(recentLeads, row)
		}
		if len(recentLeads) > 0 {
			out["recent_leads"] = recentLeads
		}
		out["lead_tracking"] = tracking.Stats
		out["leads_total"] = tracking.Stats.Total
		out["leads_open"] = tracking.Stats.Pending
		out["leads_converted"] = tracking.Stats.Adopted
		out["leads_dismissed"] = tracking.Stats.Dismissed
		out["lead_tracking_status"] = map[string]any{"state": "complete", "note": "计数覆盖本任务全部结构化线索与提案；列表是窗口，完成表示意图执行结束，不是已证明漏洞。"}
	}

	var branchReview []map[string]any
	unconsumedHigh := make([]map[string]any, 0, 12)
	unconsumedOther := make([]map[string]any, 0, 12)
	capCounts := map[string]int{}
	ruled := make([]map[string]any, 0, 8)
	for _, n := range factNodes {
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
		var factEnables []string
		if en, ok := fp["enables"].([]any); ok {
			for _, v := range en {
				if sv, ok := v.(string); ok {
					capCounts[sv]++
					factEnables = append(factEnables, sv)
				}
			}
		}
		pol, _ := fp["polarity"].(string)
		if pol == factPolarityNeg && len(ruled) < 6 {
			ruled = append(ruled, map[string]any{"id": n.ID, "kind": "fact", "summary": clipLine(asText(fp["summary"]), 100)})
		}
		if n.State == "origin" || n.State == "dismissed" {
			continue
		}
		isCovered := coldHidden(n.ID)
		factOpenLeads := 0
		if tracking != nil {
			factOpenLeads = tracking.OpenByFact[n.ID]
		}
		if len(childIntents[n.ID]) > 0 && pol != factPolarityNeg && !isCovered && len(branchReview) < 8 {
			if detail := strings.TrimSpace(asText(fp["detail"])); detail != "" {
				branchReview = append(branchReview, map[string]any{
					"id": n.ID, "summary": asText(fp["summary"]),
					"child_intent_ids": childIntents[n.ID], "open_leads": factOpenLeads,
					"detail_excerpt": FenceUntrusted("已部分接手的事实", clipLine(detail, 240)),
				})
			}
		}
		if pol != factPolarityNeg && len(childIntents[n.ID]) == 0 && !isCovered {
			highValue := hasActionableEnable(factEnables) || factOpenLeads > 0 || strings.EqualFold(asText(fp["origin"]), "proposal")
			if (highValue && len(unconsumedHigh) < 12) || (!highValue && len(unconsumedOther) < 12) {
				item := map[string]any{
					"id": n.ID, "summary": asText(fp["summary"]), "polarity": pol,
					"confidence": asText(fp["confidence"]), "age_min": ageMinutesStable(n.CreatedAt),
				}
				if len(factEnables) > 0 {
					item["enables"] = factEnables
				}
				if factOpenLeads > 0 {
					item["open_leads"] = factOpenLeads
				}
				if d, ok := fp["detail"].(string); ok && strings.TrimSpace(d) != "" {
					item["detail_excerpt"] = FenceUntrusted("事实详情", clipLine(d, 200))
				}
				if highValue {
					unconsumedHigh = append(unconsumedHigh, item)
				} else {
					unconsumedOther = append(unconsumedOther, item)
				}
			}
		}
	}
	if fs, err := t.ts.ListByKindState(db.KindFinding, "ruled_out", 4); err == nil {
		for _, n := range fs {
			if len(ruled) >= 8 {
				break
			}
			var fp map[string]any
			_ = json.Unmarshal(n.Payload, &fp)
			ruled = append(ruled, map[string]any{"id": n.ID, "kind": "finding", "summary": clipLine(asText(fp["summary"]), 100)})
		}
	}
	unconsumed := unconsumedHigh
	if len(unconsumed) < 12 {
		rem := 12 - len(unconsumed)
		if rem > len(unconsumedOther) {
			rem = len(unconsumedOther)
		}
		unconsumed = append(unconsumed, unconsumedOther[:rem]...)
	}
	if len(branchReview) > 0 {
		out["branch_review_facts"] = branchReview
	}
	if len(unconsumed) > 0 {
		out["unconsumed_facts"] = unconsumed
	}
	// Attention recall is not a one-off full-view extra: delta rounds keep the
	// oldest facts/leads/unresolved slots so old items cannot fall out of every
	// newest-first window between full reconciles. Status/note stay full-only.
	t.attentionWindowsCompact(out, tracking)
	t.populateDeltaChangedEntities(out, changes)
	if len(capCounts) > 0 {
		out["capabilities"] = capCounts
	}
	if len(ruled) > 0 {
		out["ruled_out"] = ruled
	}

	out["totals"] = totals
	t.populateDriftSignals(out)
	// The revision change feed is the only incremental cursor; the old node-id
	// cursor could not see updates to existing nodes and is gone.
	bbMeta := map[string]any{
		"revision":          changes.Revision,
		"incremental_delta": true,
	}
	out["blackboard"] = bbMeta
	out["changes"] = changes.Changes
	out["revision"] = changes.Revision
	out["change_cursor"] = changes.Cursor
	out["changes_status"] = changes.Status
	out["resync_required"] = false
	// Highlight evidence whose status changed or became stale in this delta so
	// the planner re-checks it instead of trusting an old conversation summary.
	var evidenceIDs []int64
	seenID := map[int64]bool{}
	for _, ch := range changes.Changes {
		if ch.NodeID != nil && !seenID[*ch.NodeID] {
			seenID[*ch.NodeID] = true
			evidenceIDs = append(evidenceIDs, *ch.NodeID)
		}
	}
	if len(evidenceIDs) > 0 {
		if states, err := t.ts.EvidenceStates(evidenceIDs); err == nil {
			alerts := make([]map[string]any, 0, 8)
			for _, id := range evidenceIDs {
				st, ok := states[id]
				if !ok {
					continue
				}
				var flags []string
				for _, f := range st.Flags {
					if f == "expired" || f == "contested" || f == "superseded" {
						flags = append(flags, f)
					}
				}
				if len(flags) == 0 {
					continue
				}
				alerts = append(alerts, map[string]any{"id": id, "flags": flags})
				if len(alerts) >= 20 {
					break
				}
			}
			if len(alerts) > 0 {
				out["evidence_alerts"] = alerts
			}
		}
	}
	t.appendFocus(out)
	// Static background sections already live in the hot session's baseline
	// snapshot; only their changes belong in a delta round.
	delete(out, "hints")
	delete(out, "pending_hints")
	delete(out, "coverage")
	t.projectionContractDelta(out)
	return out
}

func nodeSliceIDs(sets ...[]*db.Node) []int64 {
	seen := map[int64]bool{}
	var ids []int64
	for _, set := range sets {
		for _, n := range set {
			if n != nil && !seen[n.ID] {
				seen[n.ID] = true
				ids = append(ids, n.ID)
			}
		}
	}
	return ids
}

func scopedIntentLineage(ts *db.ExplorationStore, intentSets ...[]*db.Node) (map[int64][]int64, map[int64][]int64, map[int64]string) {
	ids := nodeSliceIDs(intentSets...)
	if len(ids) == 0 {
		return map[int64][]int64{}, map[int64][]int64{}, map[int64]string{}
	}
	parentsOf, _ := ts.LineageParentsForNodes(ids)
	yieldsOf, _ := ts.YieldsForIntents(ids)
	lineageIDs := map[int64]bool{}
	for _, ps := range parentsOf {
		for _, id := range ps {
			lineageIDs[id] = true
		}
	}
	for _, ys := range yieldsOf {
		for _, id := range ys {
			lineageIDs[id] = true
		}
	}
	lineageKinds := map[int64]string{}
	if len(lineageIDs) > 0 {
		nodeIDs := make([]int64, 0, len(lineageIDs))
		for id := range lineageIDs {
			nodeIDs = append(nodeIDs, id)
		}
		if nodes, err := ts.NodesByIDs(nodeIDs); err == nil {
			for _, n := range nodes {
				lineageKinds[n.ID] = n.Kind
			}
		}
	}
	return parentsOf, yieldsOf, lineageKinds
}
