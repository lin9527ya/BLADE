package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/lin9527ya/blade/db"
)

// Focus assembly: instead of asking the planner to read every overlapping
// window and infer what matters, rank candidates from the already-built
// projection by goal linkage, freshness and unresolved follow-ups, then pack
// the best ones into one token-bounded section. Windows and drill-down tools
// stay available; focus only decides what is shown first.
const (
	focusMaxItems = 12
	focusMaxChars = 2400 // ~800 tokens at 3 chars/token
)

type focusCandidate struct {
	key   string
	id    int64
	kind  string
	lane  string
	row   map[string]any
	why   []string
	score int
}

func isPeripheralFocusRow(kind string, row map[string]any) bool {
	if row == nil {
		return false
	}
	switch kind {
	case "finding":
		vc := asText(row["vulnclass"])
		nm := asText(row["name"])
		sm := asText(row["summary"])
		return !db.FindingAdvancesHighImpactGoal(vc, nm, sm)
	case "intent", "fact", "lead":
		probe := map[string]any{
			"summary":    asText(row["summary"]),
			"hypothesis": asText(row["hypothesis"]),
			"route":      asText(row["route"]),
			"risk_area":  asText(row["risk_area"]),
			"mechanism":  asText(row["mechanism"]),
			"acceptance": asText(row["acceptance"]),
		}
		if probe["summary"] == "" {
			probe["summary"] = asText(row["text"])
		}
		if probe["summary"] == "" {
			probe["summary"] = asText(row["detail"])
		}
		if contract, ok := row["contract"].(map[string]any); ok {
			probe["contract"] = contract
		}
		raw, err := json.Marshal(probe)
		if err != nil {
			return false
		}
		return db.IntentIsPeripheralForHighImpactGoal(raw)
	default:
		return false
	}
}

func anyID(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	}
	return 0, false
}

func numericField(row map[string]any, key string) float64 {
	switch x := row[key].(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case float64:
		return x
	}
	return 0
}

func (t *ToolSet) appendFocus(out map[string]any) {
	if out == nil {
		return
	}
	goalIDs := map[int64]bool{}
	hasOpenHighImpactGap := false
	if goals, ok := out["goals"].([]map[string]any); ok {
		for _, g := range goals {
			if id, ok := anyID(g["id"]); ok {
				goalIDs[id] = true
			}
			if st, _ := g["state"].(string); st == "open" {
				if tier, _ := g["goal_tier"].(string); tier == "high_impact" {
					if gap, _ := g["capability_gap"].(bool); gap {
						hasOpenHighImpactGap = true
					}
				}
			}
		}
	}
	activeGoal, _ := anyID(out["active_goal_id"])

	specs := []struct {
		key  string
		kind string
		lane string
		base int
	}{
		{"running_intents", "intent", "work", 45},
		{"open_intents", "intent", "work", 32},
		{"waiting_intent_list", "intent", "work", 20},
		{"paused_intents", "intent", "work", 14},
		{"unconsumed_facts", "fact", "unconsumed", 26},
		{"branch_review_facts", "fact", "branch_review", 20},
		{"recent_leads", "lead", "lead", 30},
		{"finding_list", "finding", "finding", 36},
		{"attention_conflicts", "conflict", "conflict", 50},
		{"hypotheses", "hypothesis", "hypothesis", 28},
		{"proof_gaps", "finding", "proof_gap", 44},
	}
	seen := map[string]bool{}
	var cands []focusCandidate
	add := func(specKey, kind, lane string, base int, row map[string]any) {
		summary := strings.TrimSpace(asText(row["summary"]))
		if summary == "" {
			summary = strings.TrimSpace(asText(row["detail"]))
		}
		if summary == "" && row["text"] != nil {
			summary = strings.TrimSpace(asText(row["text"]))
		}
		if summary == "" {
			return
		}
		idText := fmt.Sprint(row["id"])
		key := kind + ":" + idText
		if seen[key] {
			return
		}
		seen[key] = true
		c := focusCandidate{key: key, kind: kind, lane: lane, row: row, score: base}
		if id, ok := anyID(row["id"]); ok {
			c.id = id
		}
		c.why = append(c.why, "kind="+kind)
		if st := strings.TrimSpace(asText(row["state"])); st != "" {
			c.why = append(c.why, "state="+st)
		}
		if kind == "intent" {
			if p := numericField(row, "priority"); p > 0 {
				if p > 10 {
					p = 10
				}
				c.score += int(p) * 2
			}
		}
		lanes := []string{lane}
		if (kind == "intent" || kind == "fact") && goalLinked(row, goalIDs, activeGoal) {
			c.score += 35
			c.why = append(c.why, "on_goal")
			lanes = append(lanes, "goal")
		}
		c.lane = strings.Join(lanes, ",")
		if ids, ok := row["asset_ids"].([]any); ok && len(ids) > 0 {
			c.score += 8
		}
		if ids, ok := row["asset_ids"].([]int64); ok && len(ids) > 0 {
			c.score += 8
		}
		if enables, ok := row["enables"].([]any); ok && len(enables) > 0 {
			c.score += 8
			c.why = append(c.why, "enables")
		}
		if leads := numericField(row, "open_leads"); leads > 0 {
			c.score += 12
			c.why = append(c.why, "open_leads")
		}
		switch strings.ToLower(strings.TrimSpace(asText(row["confidence"]))) {
		case "observed", "confirmed", "high":
			c.score += 8
		}
		if kind == "fact" {
			ft := strings.TrimSpace(asText(row["fact_type"]))
			orig := strings.TrimSpace(asText(row["origin"]))
			switch {
			case strings.EqualFold(ft, "cve_lead") || strings.EqualFold(orig, "ks:cve_match"):
				c.score -= 10
				c.why = append(c.why, "cve_side_lane")
			case strings.EqualFold(ft, "traffic_diff_lead") || strings.EqualFold(orig, "ks:traffic_diff"):
				c.score -= 10
				c.why = append(c.why, "passive_side_lane")
			}
		}
		if hasOpenHighImpactGap && isPeripheralFocusRow(kind, row) {
			c.score -= 30
			c.why = append(c.why, "peripheral_for_high_impact")
		}
		age := numericField(row, "age_min")
		if age > 0 {
			switch {
			case age <= 15:
				c.score += 8
			case age <= 60:
				c.score += 4
			}
		}
		cands = append(cands, c)
	}
	rowsOf := func(key string) []map[string]any {
		rows, _ := out[key].([]map[string]any)
		return rows
	}
	for _, sp := range specs {
		for _, row := range rowsOf(sp.key) {
			add(sp.key, sp.kind, sp.lane, sp.base, row)
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].id > cands[j].id
	})

	items := make([]map[string]any, 0, focusMaxItems)
	used := 0
	picked := map[string]bool{}
	pick := func(c focusCandidate, force bool) bool {
		if picked[c.key] || len(items) >= focusMaxItems {
			return false
		}
		summary := strings.TrimSpace(asText(c.row["summary"]))
		if summary == "" {
			summary = strings.TrimSpace(asText(c.row["detail"]))
		}
		if summary == "" {
			summary = strings.TrimSpace(asText(c.row["text"]))
		}
		summary = clipLine(summary, 160)
		why := strings.Join(c.why, ",")
		cost := len(summary) + len(why) + 64
		if !force && len(items) > 0 && used+cost > focusMaxChars {
			return false
		}
		item := map[string]any{
			"id": c.row["id"], "kind": c.kind, "summary": summary, "score": c.score, "why": why, "lanes": c.lane,
		}
		if v, ok := c.row["state"]; ok {
			item["state"] = v
		}
		for _, field := range []string{"route", "asset_ids", "enables", "confidence", "open_leads", "age_min", "parents", "from_fact", "from_intent", "contract", "text", "text_truncated", "read_more", "detail_excerpt", "src_id", "dst_id", "provenance", "anchor_verified"} {
			if v, ok := c.row[field]; ok && v != nil {
				item[field] = v
			}
		}
		items = append(items, item)
		used += cost
		picked[c.key] = true
		return true
	}
	// Reserve the best item of every lane first: a flood of high-scoring
	// unconsumed facts must not hide branch-review or lead work completely.
	seenLane := map[string]bool{}
	for _, c := range cands {
		primary := strings.SplitN(c.lane, ",", 2)[0]
		if seenLane[primary] {
			continue
		}
		seenLane[primary] = true
		pick(c, true)
	}
	for _, c := range cands {
		if len(items) >= focusMaxItems {
			break
		}
		pick(c, false)
	}
	if len(items) > 0 {
		out["focus"] = items
	}
	// The focus layer now owns the "what should I look at next" selection for
	// unconsumed facts, branch reviews and pending leads. Their old flat sections
	// are removed from planner views so the same rows are not sent two or three
	// times; drill down with blackboard_query / list_leads when needed.
	delete(out, "unconsumed_facts")
	delete(out, "branch_review_facts")
	delete(out, "recent_leads")
}

func goalLinked(row map[string]any, goalIDs map[int64]bool, activeGoal int64) bool {
	if activeGoal > 0 {
		if id, ok := anyID(row["goal_id"]); ok && id == activeGoal {
			return true
		}
	}
	for _, field := range []string{"parents", "parent_ids"} {
		switch ids := row[field].(type) {
		case []int64:
			for _, id := range ids {
				if goalIDs[id] || (activeGoal > 0 && id == activeGoal) {
					return true
				}
			}
		case []any:
			for _, raw := range ids {
				if id, ok := anyID(raw); ok && (goalIDs[id] || (activeGoal > 0 && id == activeGoal)) {
					return true
				}
			}
		}
	}
	return false
}
