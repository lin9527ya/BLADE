package db

import "encoding/json"

// RepeatedCommandIntent is an advisory watchdog signal: an intent whose worker
// has launched the same normalized command several times. It never blocks or
// cancels anything; the planner decides whether to steer, wait, or let it run.
type RepeatedCommandIntent struct {
	IntentID int64  `json:"intent_id"`
	Count    int    `json:"count"`
	Command  string `json:"command,omitempty"`
}

func (s *ExplorationStore) RepeatedCommandIntents(minCount, limit int) ([]RepeatedCommandIntent, error) {
	if minCount <= 0 {
		minCount = 3
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	rows, err := s.db.Query(`SELECT e.intent_id, COUNT(*)::int, MIN(e.command)
FROM tool_executions e
JOIN tasks t ON e.task_id = t.id::text
JOIN exploration_nodes n ON n.id=e.intent_id AND n.exploration_id=t.exploration_id
WHERE t.exploration_id=$1 AND e.intent_id IS NOT NULL AND n.kind='intent' AND n.state='running'
GROUP BY e.intent_id, md5(btrim(e.command))
HAVING COUNT(*) >= $2
ORDER BY COUNT(*) DESC, e.intent_id ASC
LIMIT $3`, s.expID, minCount, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RepeatedCommandIntent{}
	for rows.Next() {
		var r RepeatedCommandIntent
		if err := rows.Scan(&r.IntentID, &r.Count, &r.Command); err != nil {
			return nil, err
		}
		r.Command = truncateUTF8(btrimRunes(r.Command), 160)
		out = append(out, r)
	}
	return out, rows.Err()
}

func btrimRunes(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\n' || s[end-1] == '\r') {
		end--
	}
	return s[start:end]
}

// RepeatedOutputIntent is the output-content twin of RepeatedCommandIntent:
// an intent whose executions produced the same output hash several times even
// when the command text differs. Advisory only.
type RepeatedOutputIntent struct {
	IntentID int64  `json:"intent_id"`
	Count    int    `json:"count"`
	SHA256   string `json:"sha256"`
}

func (s *ExplorationStore) RepeatedOutputIntents(minCount, limit int) ([]RepeatedOutputIntent, error) {
	if minCount <= 0 {
		minCount = 2
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	rows, err := s.db.Query(`SELECT e.intent_id, COUNT(*)::int, e.output_sha256
FROM tool_executions e
JOIN tasks t ON e.task_id = t.id::text
JOIN exploration_nodes n ON n.id=e.intent_id AND n.exploration_id=t.exploration_id
WHERE t.exploration_id=$1 AND e.intent_id IS NOT NULL AND n.kind='intent' AND n.state='running'
  AND e.output_sha256 <> '' AND e.status='completed'
GROUP BY e.intent_id, e.output_sha256
HAVING COUNT(*) >= $2
ORDER BY COUNT(*) DESC, e.intent_id ASC
LIMIT $3`, s.expID, minCount, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RepeatedOutputIntent{}
	for rows.Next() {
		var r RepeatedOutputIntent
		if err := rows.Scan(&r.IntentID, &r.Count, &r.SHA256); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type IntentLoopSignals struct {
	Executions       int `json:"executions"`
	Failed           int `json:"failed"`
	MaxSameCommand   int `json:"max_same_command"`
	MaxSameOutput    int `json:"max_same_output"`
	DistinctCommands int `json:"distinct_commands"`
	DistinctOutputs  int `json:"distinct_outputs"`
	ToolResults      int `json:"tool_results"`
}

// IntentLoopSignals summarizes one intent's execution history for the worker's
// own loop watchdog. Advisory only: repeated work may still be intentional.
func (s *ExplorationStore) IntentLoopSignals(intentID int64) (IntentLoopSignals, error) {
	var sig IntentLoopSignals
	if intentID <= 0 {
		return sig, nil
	}
	if err := s.db.QueryRow(`SELECT COUNT(*), COUNT(*) FILTER (WHERE e.status='failed'),
  COUNT(DISTINCT md5(btrim(e.command))),
  COUNT(DISTINCT NULLIF(e.output_sha256, ''))
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.intent_id=$2`, s.expID, intentID).Scan(
		&sig.Executions, &sig.Failed, &sig.DistinctCommands, &sig.DistinctOutputs,
	); err != nil {
		return sig, err
	}
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(c),0) FROM (
  SELECT COUNT(*) c FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
  WHERE t.exploration_id=$1 AND e.intent_id=$2 GROUP BY md5(btrim(e.command))
) x`, s.expID, intentID).Scan(&sig.MaxSameCommand)
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(c),0) FROM (
  SELECT COUNT(*) c FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
  WHERE t.exploration_id=$1 AND e.intent_id=$2 AND e.output_sha256<>'' GROUP BY e.output_sha256
) x`, s.expID, intentID).Scan(&sig.MaxSameOutput)
	_ = s.db.QueryRow(`SELECT COUNT(*)::int FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND kind='tool_result'`, s.expID, intentID).Scan(&sig.ToolResults)
	return sig, nil
}

// IntentHasActiveExecution reports whether the intent currently owns any queued
// or running managed long execution. Stagnation detection MUST exempt intents
// with live background scans so long-running work is never falsely flagged.
func (s *ExplorationStore) IntentHasActiveExecution(intentID int64) (bool, error) {
	if s == nil || s.db == nil || intentID <= 0 {
		return false, nil
	}
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(
  SELECT 1 FROM tool_executions e
  JOIN tasks t ON e.task_id=t.id::text
  WHERE t.exploration_id=$1 AND e.intent_id=$2 AND e.status IN ('queued','running')
)`, s.expID, intentID).Scan(&exists)
	return exists, err
}

// IntentYieldCount returns how many knowledge nodes (facts, findings, footholds,
// credentials, artifacts) an intent has yielded so far. Used by the deterministic
// observer to verify true zero-progress before steering a repeating worker.
// IntentYieldCount counts genuine worker-produced yields linked from intentID,
// excluding synthetic stagnation dead_end facts written by the observer itself
// so recording a Dead-End never tricks the observer into thinking the worker
// made progress and resetting its stagnation counter.
func (s *ExplorationStore) IntentYieldCount(intentID int64) (int, error) {
	if s == nil || s.db == nil || intentID <= 0 {
		return 0, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*)
FROM exploration_edges e
JOIN exploration_nodes n ON n.id=e.dst_id AND n.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='yields'
  AND NOT (COALESCE(n.origin,'')='observer' AND COALESCE(n.payload->>'fact_type','')='dead_end')`, s.expID, intentID).Scan(&n)
	return n, err
}

// BreakthroughNode is a newly recorded credential, foothold, or human hint
// anchored to one or more assets, used by the event-driven observer to actively
// steer sibling running workers operating on those same assets.
type BreakthroughNode struct {
	ID         int64
	Kind       string
	Summary    string
	AssetIDs   []int64
	ProducerID int64
}

// RecentBreakthroughsAfter returns active credentials, footholds, or human hints
// created after afterNodeID in this exploration (ascending by id).
func (s *ExplorationStore) RecentBreakthroughsAfter(afterNodeID int64, limit int) ([]BreakthroughNode, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT n.id, n.kind,
  COALESCE(NULLIF(n.payload->>'summary',''), NULLIF(n.payload->>'text',''), ''),
  COALESCE((SELECT json_agg(a.asset_id ORDER BY a.asset_id) FROM exploration_anchors a WHERE a.node_id=n.id), '[]'::json)::text,
  COALESCE((SELECT e.src_id FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='yields' ORDER BY e.src_id LIMIT 1), 0)
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.id > $2
  AND (
    (n.kind IN ('credential','foothold') AND n.state='active')
    OR (n.kind='hint' AND n.state='active' AND COALESCE(NULLIF(n.payload->>'source',''), 'human')='human')
  )
ORDER BY n.id ASC LIMIT $3`, s.expID, afterNodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BreakthroughNode
	for rows.Next() {
		var b BreakthroughNode
		var assetsJSON string
		if err := rows.Scan(&b.ID, &b.Kind, &b.Summary, &assetsJSON, &b.ProducerID); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(assetsJSON), &b.AssetIDs)
		out = append(out, b)
	}
	return out, rows.Err()
}

// RunningIntentsForAssets returns currently running intents anchored to any of
// assetIDs (via exploration_anchors or payload.asset_ids), excluding excludeIntentID.
func (s *ExplorationStore) RunningIntentsForAssets(assetIDs []int64, excludeIntentID int64) ([]int64, error) {
	if s == nil || s.db == nil || len(assetIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT DISTINCT n.id
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='running'
  AND n.id <> $3
  AND (
    EXISTS (SELECT 1 FROM exploration_anchors a WHERE a.node_id=n.id AND a.asset_id=ANY($2::bigint[]))
    OR (jsonb_typeof(n.payload->'asset_ids')='array' AND EXISTS (
      SELECT 1 FROM jsonb_array_elements_text(n.payload->'asset_ids') AS elem(v)
      WHERE elem.v ~ '^[0-9]+$' AND elem.v::bigint = ANY($2::bigint[])
    ))
  )
ORDER BY n.id`, s.expID, assetIDs, excludeIntentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ZeroYieldTerminalIntentsAfter returns recently completed intents that finished
// with zero yielded facts/findings (candidate inputs for the optional async LLM projector).
func (s *ExplorationStore) ZeroYieldTerminalIntentsAfter(afterIntentID int64, limit int) ([]int64, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.db.Query(`SELECT n.id FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.id > $2
  AND n.state IN ('done','exhausted','blocked')
  AND COALESCE(n.payload->>'last_outcome','') IN ('','no_output','exhausted')
  AND NOT EXISTS (SELECT 1 FROM exploration_edges e WHERE e.exploration_id=$1 AND e.src_id=n.id AND e.rel='yields')
  AND (SELECT COUNT(*) FROM activity a WHERE a.exploration_id=$1 AND a.node_id=n.id AND a.kind='tool_use') >= 4
ORDER BY n.id ASC LIMIT $3`, s.expID, afterIntentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
