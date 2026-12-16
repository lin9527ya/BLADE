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
