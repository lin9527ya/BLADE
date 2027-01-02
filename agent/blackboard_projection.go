package agent

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

// populateGoals fills goals (and active_goal_id for planner) into out.
func (t *ToolSet) populateGoals(out map[string]any, goalsCap int) {
	if goalsCap <= 0 {
		goalsCap = 100
	}
	goals, _ := t.ts.ListByKind(db.KindGoal, goalsCap)
	goalIDs := make([]int64, 0, len(goals))
	openGoalIDs := make([]int64, 0, len(goals))
	for _, g := range goals {
		goalIDs = append(goalIDs, g.ID)
		if g != nil && g.State == "open" {
			openGoalIDs = append(openGoalIDs, g.ID)
		}
	}
	progress, _ := t.ts.GoalProgressFor(goalIDs)
	var capProgress map[int64]db.GoalCapabilityProgress
	if t.ts != nil && t.worker == "planner" && len(openGoalIDs) > 0 {
		capProgress, _ = t.ts.GoalCapabilityProgress(openGoalIDs)
	}
	gsum := make([]map[string]any, 0, len(goals))
	for _, g := range goals {
		var p map[string]any
		_ = json.Unmarshal(g.Payload, &p)
		textStr, _ := p["text"].(string)
		row := map[string]any{"id": g.ID, "state": g.State, "text": p["text"]}
		// The acceptance check must be visible where goals are read; otherwise the
		// planner judges completion from memory of its own prose.
		if acc, ok := p["acceptance"].(string); ok && strings.TrimSpace(acc) != "" {
			row["acceptance"] = clipLine(acc, 160)
		}
		if pr, ok := progress[g.ID]; ok {
			if pr.IntentTotal > 0 {
				row["intent_total"] = pr.IntentTotal
			}
			if pr.Open > 0 {
				row["open_intents"] = pr.Open
			}
			if pr.Running > 0 {
				row["running_intents"] = pr.Running
			}
			if pr.Waiting > 0 {
				row["waiting_intents"] = pr.Waiting
			}
			if pr.Done > 0 {
				row["done_intents"] = pr.Done
			}
			if pr.Evidence > 0 {
				row["evidence_total"] = pr.Evidence
			}
		}
		if g.State == "open" && capProgress != nil {
			if cp, ok := capProgress[g.ID]; ok && cp.RequiresCapability {
				if db.GoalRequiresHighImpact(textStr) {
					row["goal_tier"] = "high_impact"
				} else {
					row["goal_tier"] = "capability"
				}
				if cp.Gap {
					row["capability_gap"] = true
				}
				if cp.Gap || cp.HighFindings > 0 || cp.MediumFindings > 0 || cp.Footholds > 0 || cp.Credentials > 0 {
					row["capability_evidence"] = map[string]int{
						"high_findings":   cp.HighFindings,
						"medium_findings": cp.MediumFindings,
						"footholds":       cp.Footholds,
						"credentials":     cp.Credentials,
					}
				}
			}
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
}

// populateHumanHints fills only human-authored active strategic hints and the
// exact pending_hints count into out.
func (t *ToolSet) populateHumanHints(out map[string]any) {
	humanHints, _ := t.ts.ListActiveHumanHints(db.MaxActiveHints)
	hsum := make([]map[string]any, 0, len(humanHints))
	for _, h := range humanHints {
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
	out["pending_hints"] = len(hsum)
}

// populateGoalsAndHumanHints fills goals and human strategic hints only (never
// planner-facing system_advisories), preserving worker KV-cache prefix stability.
func (t *ToolSet) populateGoalsAndHumanHints(out map[string]any, goalsCap int) {
	t.populateGoals(out, goalsCap)
	t.populateHumanHints(out)
}

// populateGoalsAndHints fills goals, active human hints, pending_hints, and
// unexpired platform system advisories for Planner full projections.
func (t *ToolSet) populateGoalsAndHints(out map[string]any, goalsCap int) {
	t.populateGoals(out, goalsCap)
	t.populateHumanHints(out)

	// Use the single-source-of-truth DB hint queries so human hints and
	// unexpired system advisories never crowd each other out.
	sysHints, _ := t.ts.ListActiveSystemAdvisories(db.MaxSystemHintsInView, false)
	sysSum := make([]map[string]any, 0, len(sysHints))
	for _, h := range sysHints {
		var p map[string]any
		_ = json.Unmarshal(h.Payload, &p)
		src, _ := p["source"].(string)
		hint := map[string]any{"id": h.ID, "state": h.State, "text": p["text"], "source": src}
		if p["asset_ids"] != nil {
			hint["asset_ids"] = p["asset_ids"]
		}
		if findingTrafficBindingEnabled() && p["traffic_refs"] != nil {
			hint["traffic_refs"] = p["traffic_refs"]
		}
		sysSum = append(sysSum, hint)
	}
	if len(sysSum) > 0 {
		out["system_advisories"] = sysSum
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
		out["company_knowledge_note"] = "同公司他任务只读先验，不代表本任务已测过"
	}
	if t.as != nil && t.taskID > 0 {
		if lines := t.playbookLines(); len(lines) > 0 {
			out["matching_playbooks"] = lines
		}
		if matches, err := t.as.MatchCVEsForTask(t.taskID, 6); err == nil {
			if filtered := highConfidenceCVEMatches(matches, 2); len(filtered) > 0 {
				lines := make([]string, 0, len(filtered))
				for _, m := range filtered {
					lines = append(lines, renderCVEMatchLine(m))
				}
				out["matching_cves"] = lines
			}
		}
	}
}

func (t *ToolSet) populateAttackSurfaceSummary(out map[string]any) {
	if t == nil || t.as == nil || t.taskID <= 0 || out == nil {
		return
	}
	var expID int64
	if t.ts != nil {
		expID = t.ts.ID()
	}
	sum, err := t.as.TaskAttackSurfaceSummary(t.taskID, expID)
	if err != nil || sum == nil {
		return
	}
	if sum.ServicesTotal == 0 && sum.EndpointsTotal == 0 {
		return
	}
	out["attack_surface"] = sum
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
	t.populateGoalsAndHumanHints(out, 10)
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
	var findingIDs, footholdIDs, credentialIDs, hintIDs []int64
	seenFinding, seenFoothold, seenCred, seenHint := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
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
		case db.KindHint:
			hintIDs = appendUniqueCap(hintIDs, seenHint, *c.NodeID, db.MaxSystemHintsInView*2)
		}
	}
	if len(hintIDs) > 0 {
		if nodes, err := t.ts.NodesByIDs(hintIDs); err == nil && len(nodes) > 0 {
			now := time.Now()
			sysSum := make([]map[string]any, 0, len(nodes))
			for _, h := range nodes {
				if h == nil || h.Kind != db.KindHint || h.State != db.StateHintActive {
					continue
				}
				if db.IsHumanHintPayload(h.Payload) {
					continue
				}
				var p map[string]any
				if json.Unmarshal(h.Payload, &p) != nil || p == nil {
					continue
				}
				if expStr, ok := p["expires_at"].(string); ok && strings.TrimSpace(expStr) != "" {
					if exp, err := time.Parse(time.RFC3339, strings.TrimSpace(expStr)); err == nil && !exp.After(now) {
						continue
					}
				}
				src, _ := p["source"].(string)
				row := map[string]any{"id": h.ID, "state": h.State, "text": p["text"], "source": src}
				if p["asset_ids"] != nil {
					row["asset_ids"] = p["asset_ids"]
				}
				if findingTrafficBindingEnabled() && p["traffic_refs"] != nil {
					row["traffic_refs"] = p["traffic_refs"]
				}
				sysSum = append(sysSum, row)
				if len(sysSum) >= db.MaxSystemHintsInView {
					break
				}
			}
			if len(sysSum) > 0 {
				out["delta_system_advisories"] = sysSum
			}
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
			"signals":     signals,
			"reviews":     rrows,
		}
	}
}

// buildSalientUnconsumedFacts queries the entire exploration graph via SQL so
// high-value unconsumed facts (pinned, capability enables, open leads, observed
// positive breakthroughs) never vanish behind a 120-row recency window.
func (t *ToolSet) buildSalientUnconsumedFacts(tracking *db.LeadTraceReport, limit int) []map[string]any {
	if t == nil || t.ts == nil {
		return nil
	}
	salient, err := t.ts.ListSalientUnconsumedFacts(limit)
	if err != nil || len(salient) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(salient))
	for _, f := range salient {
		item := map[string]any{
			"id":         f.ID,
			"summary":    f.Summary,
			"polarity":   f.Polarity,
			"confidence": f.Confidence,
			"age_min":    ageMinutesStable(f.CreatedAt),
		}
		if len(f.Enables) > 0 {
			item["enables"] = f.Enables
		}
		openLeads := f.LeadCount
		if tracking != nil {
			if n, ok := tracking.OpenByFact[f.ID]; ok {
				openLeads = n
			}
		}
		if openLeads > 0 {
			item["open_leads"] = openLeads
		}
		if f.Pinned {
			item["pinned"] = true
		}
		if f.Origin != "" {
			item["origin"] = f.Origin
		}
		if strings.TrimSpace(f.Detail) != "" {
			item["detail_excerpt"] = FenceUntrusted("事实详情", clipLine(f.Detail, 200))
		}
		out = append(out, item)
	}
	return out
}

// populateStrategicFrontier attaches two compact 0-Token strategic summaries to
// Planner projections (both Full and Delta; unchanged sections are pruned by
// diffFullReconcileView):
//   - unadvanced_chains: active footholds/credentials from ChainLedger that have
//     not yet advanced into downstream findings/loot (unused/open/attempted).
//   - asset_frontier: top-15 per-asset capability & unconsumed-lead matrix so
//     Planner can spot under-worked high-signal assets across thousands of facts.
func (t *ToolSet) populateStrategicFrontier(out map[string]any, tracking *db.LeadTraceReport) {
	if t == nil || t.ts == nil || out == nil {
		return
	}
	if ledger, err := t.ts.ChainLedger(); err == nil && ledger != nil && len(ledger.Rows) > 0 {
		unadvanced := make([]map[string]any, 0, 10)
		for _, row := range ledger.Rows {
			if row.Status == db.ChainStatusAdvanced {
				continue
			}
			item := map[string]any{
				"loot_id": row.LootID,
				"kind":    row.Kind,
				"label":   clipLine(row.Label, 120),
				"stage":   row.Stage,
				"status":  row.Status,
				"uses":    row.Uses,
			}
			if row.LastOutcome != "" {
				item["last_outcome"] = row.LastOutcome
			}
			unadvanced = append(unadvanced, item)
			if len(unadvanced) >= 10 {
				break
			}
		}
		if len(unadvanced) > 0 {
			out["unadvanced_chains"] = unadvanced
		}
	}
	if matrix, err := t.ts.AssetFrontierMatrix(15); err == nil && len(matrix) > 0 {
		if tracking != nil && len(tracking.PendingPreview) > 0 {
			leadsByAsset := map[int64]int{}
			for _, lead := range tracking.PendingPreview {
				for _, aid := range lead.AssetIDs {
					if aid > 0 {
						leadsByAsset[aid]++
					}
				}
			}
			for i := range matrix {
				if n := leadsByAsset[matrix[i].AssetID]; n > 0 {
					matrix[i].OpenLeads = n
				}
			}
		}
		out["asset_frontier"] = matrix
	}
}

func (t *ToolSet) blackboardDeltaCore(limit int, changes db.BlackboardChanges) map[string]any {
	out := map[string]any{}
	// Delta rounds are 4 out of 5 wakes by default and deliberately stay small
	// (see blackboard_optimization_test: full-only keys must not leak in). The
	// task goal is not lost: Plan() pins the live goal anchor at the head of the
	// per-round input every round, including delta rounds. Newly emitted system
	// advisories (stagnation / knowledge_source) are surfaced incrementally via
	// populateDeltaChangedEntities -> delta_system_advisories instead of full
	// hints/system_advisories lists.
	t.populateGoals(out, 100)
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

	totals := map[string]any{}
	if states, err := t.ts.CountIntentStates(); err == nil {
		delete(states, db.StateIntentDeleted)
		totals["intents"] = states
	}
	if snap, err := t.ts.IntentDispatchSnapshot(); err == nil {
		_, exploreClaimable := snap.ExploreWorkCounts()
		out["claimable_intents"] = exploreClaimable
		if snap.ValidationOpen > 0 || snap.ValidationRunning > 0 {
			out["validation_open_intents"] = snap.ValidationOpen
			out["validation_claimable_intents"] = snap.ValidationClaimable
			out["validation_running_intents"] = snap.ValidationRunning
		}
		if snap.Blocked > 0 {
			out["blocked_open_intents"] = snap.Blocked
			if blocked, berr := t.ts.ListBlockedOpenIntents(10); berr == nil && len(blocked) > 0 {
				out["blocked_intents"] = blocked
			}
		}
		out["frontier_open"] = snap.ExploreOpen
		// waiting_intents 是休眠等前置的方向：仅非零时输出，减少零值噪音。
		if snap.Waiting > 0 {
			out["waiting_intents"] = snap.Waiting
		}
	}
	if dt, err := t.ts.CountFinishedIntents(); err == nil {
		out["done_intents_total"] = dt
	}
	if total, err := t.ts.CountByKindExcludingState(db.KindIntent, db.StateIntentDeleted); err == nil {
		out["intents_total"] = total
	}
	if total, err := t.ts.CountActiveFindings(); err == nil {
		out["findings_total"] = total
	}
	if total, err := t.ts.CountConfirmedFindings(); err == nil {
		out["findings_confirmed_total"] = total
	}
	if total, err := t.ts.CountByKind(db.KindFact); err == nil {
		out["facts"] = total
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
		out["lead_tracking_status"] = map[string]any{"state": "complete"}
	}

	var branchReview []map[string]any
	ruled := make([]map[string]any, 0, 8)
	for _, n := range factNodes {
		var fp map[string]any
		_ = json.Unmarshal(n.Payload, &fp)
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
	if len(branchReview) > 0 {
		out["branch_review_facts"] = branchReview
	}
	if unconsumed := t.buildSalientUnconsumedFacts(tracking, 12); len(unconsumed) > 0 {
		out["unconsumed_facts"] = unconsumed
	}
	// Attention recall is not a one-off full-view extra: delta rounds keep the
	// oldest facts/leads/unresolved slots so old items cannot fall out of every
	// newest-first window between full reconciles. Status/note stay full-only.
	t.attentionWindowsCompact(out, tracking)
	t.populateStrategicFrontier(out, tracking)
	t.populateDeltaChangedEntities(out, changes)
	if capCounts, err := t.ts.CapabilitiesTotals(); err == nil && len(capCounts) > 0 {
		out["capabilities"] = capCounts
	}
	if len(ruled) > 0 {
		out["ruled_out"] = ruled
	}

	out["totals"] = totals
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
	delete(out, "coverage")
	t.populateRouteAProjection(out)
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
