package db

// Advisory counters for planner drift review. These are read-only diagnostics:
// they never reject writes or alter scheduling.

func (s *ExplorationStore) CountUnverifiedGoalLinkedIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','paused','waiting')
  AND payload ? 'goal_id' AND payload->>'goal_link_verified'='false'`, s.expID).Scan(&n)
	return n, err
}

func (s *ExplorationStore) CountCapabilityProducesMissingIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','paused','waiting')
  AND payload->>'capability_produces_missing'='true'`, s.expID).Scan(&n)
	return n, err
}

type SimilarIntent struct {
	ID      int64
	Summary string
}

// SimilarLiveIntents returns live intents with the same normalized summary.
// Callers surface it as an advisory warning and still allow creation.
func (s *ExplorationStore) SimilarLiveIntents(summary string, limit int) ([]SimilarIntent, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(payload->>'summary','')
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','paused','waiting')
  AND lower(btrim(COALESCE(payload->>'summary',''))) = lower(btrim($2))
ORDER BY id DESC LIMIT $3`, s.expID, summary, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SimilarIntent{}
	for rows.Next() {
		var it SimilarIntent
		if err := rows.Scan(&it.ID, &it.Summary); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// CountUnanchoredObservedFacts counts observed facts that only rely on model
// prose (no evidence_meta.source_refs). They are legal clues but cannot prove a
// goal.
func (s *ExplorationStore) CountUnanchoredObservedFacts() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='fact' AND state='confirmed'
  AND COALESCE(payload->>'confidence','')='observed'
  AND COALESCE(payload->>'anchor_verified','false') <> 'true'`, s.expID).Scan(&n)
	return n, err
}
