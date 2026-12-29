package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Unified system hint sources (Blackboard 2.0 P0.2).
const (
	HintSourceHuman       = "human"
	HintSourceTMS         = "tms"
	HintSourceHostile     = "hostile"
	HintSourceStagnation  = "stagnation"
	HintSourceEscalation  = "escalation"
	HintSourceKnowledge   = "knowledge_source"
	HintSourceMidRunCheck = "midrun_check"

	DefaultSystemHintTTL = 30 * time.Minute
	MaxSystemHintsInView = 5

	// Single-source-of-truth SQL predicates separating human operator hints from
	// platform-generated system advisories (expired advisories excluded by default).
	HumanHintPredicateSQL           = `COALESCE(NULLIF(payload->>'source',''),'human') = 'human'`
	SystemHintPredicateSQL          = `COALESCE(NULLIF(payload->>'source',''),'human') <> 'human'`
	UnexpiredSystemHintPredicateSQL = `COALESCE(NULLIF(payload->>'source',''),'human') <> 'human' AND (NOT (payload ? 'expires_at') OR blackboard_time(payload->>'expires_at') > now())`
)

// IsHumanHintPayload reports whether a hint payload represents a human operator
// hint rather than an automated platform advisory.
func IsHumanHintPayload(payload []byte) bool {
	var p struct {
		Source string `json:"source"`
	}
	_ = json.Unmarshal(payload, &p)
	src := strings.ToLower(strings.TrimSpace(p.Source))
	return src == "" || src == HintSourceHuman
}

// CountActiveHumanHints counts active human-authored strategic hints only,
// ensuring system advisories (or expired advisories) never exhaust the operator
// hint quota.
func (s *ExplorationStore) CountActiveHumanHints() (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*)::int FROM exploration_nodes
WHERE exploration_id=$1 AND kind='hint' AND state='active' AND `+HumanHintPredicateSQL, s.expID).Scan(&n)
	return n, err
}

// ListActiveHumanHints returns active human-authored strategic hints (newest first).
func (s *ExplorationStore) ListActiveHumanHints(limit int) ([]*Node, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = MaxActiveHints
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+`
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='hint' AND state='active' AND `+HumanHintPredicateSQL+`
ORDER BY id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// ListActiveSystemAdvisories returns active platform-generated system hints
// sorted by priority DESC, id DESC. Expired advisories are excluded unless
// includeExpired is true.
func (s *ExplorationStore) ListActiveSystemAdvisories(limit int, includeExpired bool) ([]*Node, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = MaxSystemHintsInView
	}
	pred := UnexpiredSystemHintPredicateSQL
	if includeExpired {
		pred = SystemHintPredicateSQL
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+`
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='hint' AND state='active' AND `+pred+`
ORDER BY priority DESC, id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// SystemHintSpec describes a typed, deduplicated, optionally expiring hint on
// the blackboard. Human hints (Source == HintSourceHuman) never expire and are
// never evicted by system hints in blackboard projections.
type SystemHintSpec struct {
	Source          string
	Text            string
	Priority        int
	DedupKey        string
	TTL             time.Duration
	AssetIDs        []int64
	TargetIntentIDs []int64
}

// IsHintPayloadExpired reports whether a hint payload carries an expires_at
// timestamp that is already in the past relative to now.
func IsHintPayloadExpired(payload map[string]any, now time.Time) bool {
	if payload == nil {
		return false
	}
	src, _ := payload["source"].(string)
	if src == "" || src == HintSourceHuman {
		return false
	}
	raw, _ := payload["expires_at"].(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	return !ts.After(now)
}

// FilterPrioritizedHints keeps every active human hint (unexpired, top priority)
// and appends at most maxSystem non-expired system hints sorted by priority DESC,
// id DESC so noisy system advisories can never crowd out operator directives.
func FilterPrioritizedHints(nodes []*Node, maxHuman, maxSystem int, now time.Time) []*Node {
	if maxHuman <= 0 {
		maxHuman = MaxActiveHints
	}
	if maxSystem <= 0 {
		maxSystem = MaxSystemHintsInView
	}
	humans := make([]*Node, 0, len(nodes))
	systems := make([]*Node, 0, len(nodes))
	for _, n := range nodes {
		if n == nil {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(n.Payload, &p)
		if IsHintPayloadExpired(p, now) {
			continue
		}
		src, _ := p["source"].(string)
		if src == "" || src == HintSourceHuman {
			humans = append(humans, n)
		} else {
			systems = append(systems, n)
		}
	}
	if len(humans) > maxHuman {
		humans = humans[:maxHuman]
	}
	// Sort system hints by priority DESC, id DESC.
	for i := 1; i < len(systems); i++ {
		cur := systems[i]
		j := i - 1
		for j >= 0 && (systems[j].Priority < cur.Priority || (systems[j].Priority == cur.Priority && systems[j].ID < cur.ID)) {
			systems[j+1] = systems[j]
			j--
		}
		systems[j+1] = cur
	}
	if len(systems) > maxSystem {
		systems = systems[:maxSystem]
	}
	out := make([]*Node, 0, len(humans)+len(systems))
	out = append(out, humans...)
	out = append(out, systems...)
	return out
}

// AddSystemHint writes a typed, deduplicated system hint into exploration_nodes
// (kind='hint', state='active'). When an active, unexpired hint with the same
// DedupKey already exists, it returns (existingID, false, nil) without spamming.
func (s *ExplorationStore) AddSystemHint(spec SystemHintSpec) (int64, bool, error) {
	if s == nil || s.db == nil {
		return 0, false, fmt.Errorf("exploration store unavailable")
	}
	text := strings.TrimSpace(spec.Text)
	if text == "" {
		return 0, false, fmt.Errorf("hint text required")
	}
	src := strings.ToLower(strings.TrimSpace(spec.Source))
	if src == "" {
		src = HintSourceHuman
	}
	prio := spec.Priority
	if prio <= 0 {
		prio = 5
	}
	if prio > 10 {
		prio = 10
	}
	dedupKey := strings.TrimSpace(spec.DedupKey)

	payload := map[string]any{
		"text":   text,
		"source": src,
	}
	if dedupKey != "" {
		payload["dedup_key"] = dedupKey
	}
	if src != HintSourceHuman {
		ttl := spec.TTL
		if ttl <= 0 {
			ttl = DefaultSystemHintTTL
		}
		payload["expires_at"] = time.Now().UTC().Add(ttl).Format(time.RFC3339)
		if src == HintSourceKnowledge || src == HintSourceStagnation || src == HintSourceEscalation || src == HintSourceMidRunCheck {
			payload["advisory"] = true
		}
	}
	if len(spec.AssetIDs) > 0 {
		payload["asset_ids"] = spec.AssetIDs
	}
	if len(spec.TargetIntentIDs) > 0 {
		payload["target_intent_ids"] = spec.TargetIntentIDs
	}
	raw, err := marshalNodePayload(KindHint, payload)
	if err != nil {
		return 0, false, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	if dedupKey != "" {
		k1, k2 := dedupAdvisoryLockKey(s.expID, "hint:"+dedupKey)
		if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1, $2)`, k1, k2); err != nil {
			return 0, false, err
		}
		var existingID int64
		err := tx.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='hint' AND state='active'
  AND payload->>'dedup_key'=$2
  AND (NOT (payload ? 'expires_at') OR blackboard_time(payload->>'expires_at') > now())
ORDER BY id DESC LIMIT 1`, s.expID, dedupKey).Scan(&existingID)
		if err == nil && existingID > 0 {
			_ = tx.Commit()
			return existingID, false, nil
		}
		if err != nil && err != sql.ErrNoRows {
			return 0, false, err
		}
	}

	origin := "human"
	if src != HintSourceHuman {
		origin = "system:" + src
	}
	var id int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin)
VALUES($1,'hint',$2,$3,'active',$4) RETURNING id`,
		s.expID, string(raw), prio, origin).Scan(&id); err != nil {
		return 0, false, err
	}
	for _, a := range spec.AssetIDs {
		if a > 0 {
			if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id,asset_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, a); err != nil {
				return 0, false, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// RetireMidRunHintsForIntent marks active mid-run check-in hints targeting
// intentID as consumed once that worker either finishes or produces a real
// yield, preventing stale check-in advisories from cluttering the blackboard.
// Human hints and other hint sources are never touched.
func (s *ExplorationStore) RetireMidRunHintsForIntent(intentID int64) (int64, error) {
	if s == nil || s.db == nil || intentID <= 0 {
		return 0, nil
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='consumed', updated_at=now()
WHERE exploration_id=$1
  AND kind='hint'
  AND state='active'
  AND payload->>'source'=$2
  AND payload->'target_intent_ids' @> to_jsonb($3::bigint)`,
		s.expID, HintSourceMidRunCheck, intentID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
