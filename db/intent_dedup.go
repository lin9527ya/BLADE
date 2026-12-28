package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// ComputeIntentDedupKey produces a conservative host-computed fingerprint used
// to coalesce genuinely duplicate *live* (open/running/waiting) intents without
// suppressing distinct attack hypotheses on the same endpoint.
//
// Autonomy guardrail:
//   - Returning "" skips deduplication completely (e.g. when allow_duplicate=true).
//   - Distinct summaries/hypotheses/mechanisms on the same route+asset yield
//     distinct keys, so testing SQLi vs IDOR on /api/users never collides.
//   - Only live intents participate; completed/failed/dropped directions can
//     always be re-tested freely.
func ComputeIntentDedupKey(payload map[string]any, anchors []int64, edges []IntentEdge) string {
	if payload == nil {
		return ""
	}
	if allow, _ := payload["allow_duplicate"].(bool); allow {
		return ""
	}

	route := extractDedupString(payload, "route")
	if route == "" {
		if c, ok := payload["contract"].(map[string]any); ok {
			route = extractDedupString(c, "route")
		}
	}
	if route == "" {
		route = extractDedupString(payload, "risk_area")
	}

	intentKind := extractDedupString(payload, "intent_kind")
	mechanism := extractDedupString(payload, "mechanism")
	if mechanism == "" {
		if c, ok := payload["contract"].(map[string]any); ok {
			mechanism = extractDedupString(c, "mechanism")
		}
	}
	proposalKey := extractDedupString(payload, "proposal_key")
	summaryNorm := normalizeDedupText(extractRawString(payload, "summary"))
	hypothesisNorm := normalizeDedupText(extractRawString(payload, "hypothesis"))
	verification, _ := payload["verification"].(bool)

	// Require at least a summary or proposal key to compute a stable key.
	if proposalKey == "" && summaryNorm == "" {
		return ""
	}

	goalID, _ := intentPayloadGoalID(payload)

	assetSet := map[int64]bool{}
	assetIDs := make([]int64, 0, len(anchors))
	for _, a := range anchors {
		if a > 0 && !assetSet[a] {
			assetSet[a] = true
			assetIDs = append(assetIDs, a)
		}
	}
	sort.Slice(assetIDs, func(i, j int) bool { return assetIDs[i] < assetIDs[j] })

	parentSet := map[int64]bool{}
	parentIDs := make([]int64, 0, len(edges))
	for _, e := range edges {
		if e.Rel == RelDerivedFrom && e.From > 0 && !parentSet[e.From] {
			parentSet[e.From] = true
			parentIDs = append(parentIDs, e.From)
		}
	}
	sort.Slice(parentIDs, func(i, j int) bool { return parentIDs[i] < parentIDs[j] })

	produces := extractDedupStringSlice(payload, "produces")
	if len(produces) == 0 {
		if c, ok := payload["contract"].(map[string]any); ok {
			produces = extractDedupStringSlice(c, "produces")
		}
	}

	reqSig := ""
	if reqs, ok := payload["requires"]; ok && reqs != nil {
		if b, err := json.Marshal(reqs); err == nil {
			reqSig = string(b)
		}
	}

	var b strings.Builder
	b.WriteString("v1|")
	b.WriteString("route=")
	b.WriteString(route)
	b.WriteString("|kind=")
	b.WriteString(intentKind)
	b.WriteString("|goal=")
	b.WriteString(strconv.FormatInt(goalID, 10))
	b.WriteString("|verify=")
	if verification {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteString("|assets=")
	for i, id := range assetIDs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	b.WriteString("|parents=")
	for i, id := range parentIDs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	b.WriteString("|produces=")
	b.WriteString(strings.Join(produces, ","))
	b.WriteString("|mech=")
	b.WriteString(mechanism)
	b.WriteString("|req=")
	b.WriteString(reqSig)
	if proposalKey != "" {
		b.WriteString("|prop=")
		b.WriteString(proposalKey)
	} else {
		b.WriteString("|sum=")
		b.WriteString(summaryNorm)
		if hypothesisNorm != "" {
			b.WriteString("|hyp=")
			b.WriteString(hypothesisNorm)
		}
	}

	sum := sha256.Sum256([]byte(b.String()))
	return "idk:" + hex.EncodeToString(sum[:8])
}

func extractRawString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func extractDedupString(m map[string]any, key string) string {
	return strings.ToLower(strings.TrimSpace(extractRawString(m, key)))
}

func extractDedupStringSlice(m map[string]any, key string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		v := strings.ToLower(strings.TrimSpace(s))
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	switch v := m[key].(type) {
	case []string:
		for _, item := range v {
			add(item)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// normalizeDedupText normalizes whitespace, casing, and non-meaningful
// punctuation while preserving paths, digits, CJK characters, and technical tokens.
func normalizeDedupText(s string) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '/' || r == '-' || r == '_' || r == '.' || r == ':' {
			b.WriteRune(r)
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func extractDedupInt64Slice(v any) []int64 {
	var out []int64
	switch arr := v.(type) {
	case []int64:
		for _, id := range arr {
			if id > 0 {
				out = append(out, id)
			}
		}
	case []any:
		for _, elem := range arr {
			switch n := elem.(type) {
			case float64:
				if int64(n) > 0 {
					out = append(out, int64(n))
				}
			case int64:
				if n > 0 {
					out = append(out, n)
				}
			case int:
				if n > 0 {
					out = append(out, int64(n))
				}
			}
		}
	}
	return out
}

func dedupAdvisoryLockKey(expID int64, dedupKey string) (int32, int32) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(dedupKey))
	return int32(expID), int32(h.Sum32())
}

// AddIntentGraphDedup atomically deduplicates against live (open/running/waiting)
// intents sharing the same host-computed dedup_key. When a live duplicate exists,
// it raises priority if the new request is higher and returns (existingID, true, nil).
func (s *ExplorationStore) AddIntentGraphDedup(payload map[string]any, priority int, anchors []int64, origin string, edges []IntentEdge) (int64, bool, error) {
	if err := s.validateStoredRequires(payload); err != nil {
		return 0, false, err
	}
	if origin == "" {
		origin = "planner"
	}
	cloned := make(map[string]any, len(payload)+1)
	maps.Copy(cloned, payload)

	dedupKey := ComputeIntentDedupKey(cloned, anchors, edges)
	if dedupKey == "" {
		id, err := s.AddIntentGraph(cloned, priority, anchors, origin, edges)
		return id, false, err
	}
	cloned["dedup_key"] = dedupKey

	goalID, err := intentPayloadGoalID(cloned)
	if err != nil {
		return 0, false, err
	}
	ensureIntentGoalDisposition(cloned, origin)
	if err := validateIntentSpawnsEdges(goalID, edges); err != nil {
		return 0, false, err
	}
	raw, err := marshalNodePayload(KindIntent, cloned)
	if err != nil {
		return 0, false, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	k1, k2 := dedupAdvisoryLockKey(s.expID, dedupKey)
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, $2)`, k1, k2); err != nil {
		return 0, false, err
	}

	var existingID int64
	var existingPriority int
	var existingRaw []byte
	err = tx.QueryRow(`SELECT id, priority, payload FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent'
  AND (
    state IN ('open','running')
    OR (state='waiting' AND COALESCE(payload->>'waiting_reason','') NOT IN ('premise_superseded','premise_contested','premise_vetoed'))
  )
  AND payload->>'dedup_key'=$2
ORDER BY id ASC LIMIT 1 FOR UPDATE`, s.expID, dedupKey).Scan(&existingID, &existingPriority, &existingRaw)
	if err == nil && existingID > 0 {
		// Merge additive metadata (observation if missing, union of lead_ids)
		// alongside bumping priority and dedup_merge_count so re-submitted context
		// is never silently discarded.
		var merged map[string]any
		if uerr := json.Unmarshal(existingRaw, &merged); uerr != nil || merged == nil {
			merged = map[string]any{}
		}
		cnt := 0
		switch v := merged["dedup_merge_count"].(type) {
		case float64:
			cnt = int(v)
		case int:
			cnt = v
		}
		merged["dedup_merge_count"] = cnt + 1
		if newObs, ok := cloned["observation"].(string); ok && strings.TrimSpace(newObs) != "" {
			if curObs, _ := merged["observation"].(string); strings.TrimSpace(curObs) == "" {
				merged["observation"] = newObs
			}
		}
		if newLeads := extractDedupInt64Slice(cloned["lead_ids"]); len(newLeads) > 0 {
			seen := map[int64]bool{}
			combined := make([]int64, 0, len(newLeads)+4)
			for _, id := range extractDedupInt64Slice(merged["lead_ids"]) {
				if !seen[id] {
					seen[id] = true
					combined = append(combined, id)
				}
			}
			for _, id := range newLeads {
				if !seen[id] {
					seen[id] = true
					combined = append(combined, id)
				}
			}
			merged["lead_ids"] = combined
		}
		mergedRaw, merr := json.Marshal(merged)
		if merr != nil {
			return 0, false, merr
		}
		if _, uerr := tx.Exec(`UPDATE exploration_nodes
SET priority = GREATEST(priority, $1),
    payload = $2::jsonb,
    content_version = content_version + 1
WHERE id = $3`, priority, string(mergedRaw), existingID); uerr != nil {
			return 0, false, uerr
		}
		if err := commitBlackboardTx(tx, "intent_dedup_merge"); err != nil {
			return 0, false, err
		}
		return existingID, true, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}

	id, err := s.insertIntentGraphTx(tx, cloned, string(raw), priority, goalID, anchors, origin, edges)
	if err != nil {
		return 0, false, err
	}
	if err := commitBlackboardTx(tx, "intent_dedup_insert"); err != nil {
		return 0, false, err
	}
	return id, false, nil
}

func validateIntentSpawnsEdges(goalID int64, edges []IntentEdge) error {
	spawnsSources := map[int64]bool{}
	for _, e := range edges {
		if e.Rel != RelSpawns || e.To != 0 {
			continue
		}
		if e.From <= 0 {
			return fmt.Errorf("spawns 边缺少目标源: %+v", e)
		}
		spawnsSources[e.From] = true
	}
	if goalID > 0 {
		if len(spawnsSources) > 0 && (len(spawnsSources) != 1 || !spawnsSources[goalID]) {
			return fmt.Errorf("spawns 边必须与 payload goal_id=%d 一致", goalID)
		}
	} else if len(spawnsSources) > 0 {
		return fmt.Errorf("spawns 边必须同时提供 payload goal_id")
	}
	return nil
}
