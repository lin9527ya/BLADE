package db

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
	Executions     int `json:"executions"`
	Failed         int `json:"failed"`
	MaxSameCommand int `json:"max_same_command"`
	MaxSameOutput  int `json:"max_same_output"`
}

// IntentLoopSignals summarizes one intent's execution history for the worker's
// own loop watchdog. Advisory only: repeated work may still be intentional.
func (s *ExplorationStore) IntentLoopSignals(intentID int64) (IntentLoopSignals, error) {
	var sig IntentLoopSignals
	if intentID <= 0 {
		return sig, nil
	}
	if err := s.db.QueryRow(`SELECT COUNT(*), COUNT(*) FILTER (WHERE e.status='failed')
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.intent_id=$2`, s.expID, intentID).Scan(&sig.Executions, &sig.Failed); err != nil {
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
	return sig, nil
}
