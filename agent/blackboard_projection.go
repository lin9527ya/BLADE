package agent

import (
	"encoding/json"
	"math"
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
	var highImpactGoalIDs []int64
	if goals, err := t.ts.ListByKind(db.KindGoal, 100); err == nil {
		goalIDs := make([]int64, 0, len(goals))
		for _, g := range goals {
			if g != nil && g.State == "open" {
				goalIDs = append(goalIDs, g.ID)
				var gp struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(g.Payload, &gp)
				if db.GoalRequiresHighImpact(gp.Text) {
					highImpactGoalIDs = append(highImpactGoalIDs, g.ID)
				}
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
	if len(highImpactGoalIDs) > 0 {
		caps, cerr := t.ts.GoalCapabilityProgress(highImpactGoalIDs)
		aligns, aerr := t.ts.GoalIntentAlignmentStats(highImpactGoalIDs)
		if cerr == nil && aerr == nil {
			skews := make([]map[string]any, 0, len(highImpactGoalIDs))
			for _, gid := range highImpactGoalIDs {
				cp := caps[gid]
				al := aligns[gid]
				if !cp.Gap || al.PeripheralLive < 2 {
					continue
				}
				if al.PeripheralLive <= al.AlignedLive && al.PeripheralLive*2 < al.LiveTotal {
					continue
				}
				row := map[string]any{
					"goal_id":         gid,
					"live_total":      al.LiveTotal,
					"aligned_live":    al.AlignedLive,
					"peripheral_live": al.PeripheralLive,
				}
				if len(al.PeripheralIntentIDs) > 0 {
					row["peripheral_intent_ids"] = al.PeripheralIntentIDs
				}
				if len(al.PeripheralRoutes) > 0 {
					row["peripheral_routes"] = al.PeripheralRoutes
				}
				skews = append(skews, row)
			}
			if len(skews) > 0 {
				drift["high_impact_goal_queue_skew"] = skews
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
	var cveStats db.CVEIntentDistribution
	if stats, err := t.ts.CVEIntentStats(); err == nil && stats.CVETotal > 0 {
		cveStats = stats
		drift["cve_intents_total"] = stats.CVETotal
		drift["cve_intents_live"] = stats.CVELive
		if stats.Total > 0 {
			drift["cve_intent_share"] = math.Round(float64(stats.CVETotal)/float64(stats.Total)*100) / 100
		}
	}
	// Only record the zero-endpoint Web gap metric when no active deepen focus or
	// unadvanced breakthrough chains/findings are already waiting to be driven home.
	suppressSurfaceGap := false
	if focus, ferr := t.ts.GetExplorationFocus(); ferr == nil && focus.Mode == db.ExploreModeDeepen && focus.HasTargets() {
		suppressSurfaceGap = true
	}
	if !suppressSurfaceGap {
		if chains, ok := out["unadvanced_chains"].([]map[string]any); ok && len(chains) > 0 {
			suppressSurfaceGap = true
		}
	}
	if !suppressSurfaceGap {
		if fhs, _ := t.ts.ListByKindState(db.KindFoothold, "active", 1); len(fhs) > 0 {
			suppressSurfaceGap = true
		} else if creds, _ := t.ts.ListByKindState(db.KindCredential, "active", 1); len(creds) > 0 {
			suppressSurfaceGap = true
		}
	}
	if !suppressSurfaceGap && t.as != nil && t.taskID > 0 {
		if surf, ok := out["attack_surface"].(*db.AttackSurfaceSummary); ok && surf != nil {
			if surf.HTTPServicesTotal > 0 && surf.EndpointsTotal == 0 {
				if doneTotal, derr := t.ts.CountFinishedIntents(); derr == nil && doneTotal >= 2 {
					drift["http_services_without_endpoints"] = len(surf.ServicesWithoutEndpoints)
				}
			}
		} else if sum, serr := t.as.TaskAttackSurfaceSummary(t.taskID, t.ts.ID()); serr == nil && sum != nil && sum.HTTPServicesTotal > 0 && sum.EndpointsTotal == 0 {
			if doneTotal, derr := t.ts.CountFinishedIntents(); derr == nil && doneTotal >= 2 {
				drift["http_services_without_endpoints"] = len(sum.ServicesWithoutEndpoints)
			}
		}
	}
	if len(drift) > 0 {
		// Surface only objective mechanical loop/honeypot, open proof-gap, and
		// goal-neutral CVE concentration observations (advisory only; never prescribes
		// specific vulnerability classes or forces business-endpoint fanning).
		var review []string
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
		if (cveStats.CVETotal >= 2 && cveStats.Total > 0 && float64(cveStats.CVETotal)/float64(cveStats.Total) >= 0.4) ||
			(cveStats.CVELive >= 2 && cveStats.NonCVELive == 0) {
			review = append(review, "当前较多探索集中在已知 CVE/组件指纹核验，请结合当前未达成目标自主判断是否需要同步推进目标自身真实攻击面实测")
		}
		if skews, ok := drift["high_impact_goal_queue_skew"].([]map[string]any); ok && len(skews) > 0 {
			review = append(review, "高权限/控制权目标尚无高危漏洞、据点或有效凭据突破，但活跃队列中较多为非升级外围探测（如泛 IDOR/普通数据访问）；建议复核并将非升级支线降权或 park，把主力并发聚焦到可直接通向权限/凭据/代码执行的路径（若某越权直指管理员凭据/接管跳板请保留）")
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
