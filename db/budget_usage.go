package db

// IntentBudgetUsage is the cumulative resource ledger for one intent across
// runs/pause/resume epochs. It is advisory/persistent accounting: a resumed
// worker sees what was already spent instead of silently starting from zero.
type IntentBudgetUsage struct {
	IntentID        int64 `json:"intent_id"`
	Executions      int64 `json:"executions"`
	ActivityRows    int64 `json:"activity_rows"`
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
}

func (s *ExplorationStore) IntentBudgetUsage(intentID int64) (IntentBudgetUsage, error) {
	u := IntentBudgetUsage{IntentID: intentID}
	if intentID <= 0 {
		return u, nil
	}
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read_tokens),0)
FROM activity WHERE exploration_id=$1 AND node_id=$2`, s.expID, intentID).Scan(&u.ActivityRows, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens); err != nil {
		return u, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.intent_id=$2`, s.expID, intentID).Scan(&u.Executions); err != nil {
		return u, err
	}
	return u, nil
}
