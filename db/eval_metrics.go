package db

// TaskEvaluation is an offline, read-only quality report for one exploration.
// It is meant for replay/regression comparisons: run it before and after
// prompt/projection/evidence changes on the same recorded task.
type TaskEvaluation struct {
	ExplorationID                  int64 `json:"exploration_id"`
	FactsTotal                     int   `json:"facts_total"`
	FactsObserved                  int   `json:"facts_observed"`
	FactsObservedUnanchored        int   `json:"facts_observed_unanchored"`
	FactsInferred                  int   `json:"facts_inferred"`
	FindingsConfirmed              int   `json:"findings_confirmed"`
	FindingsOther                  int   `json:"findings_other"`
	IntentsTotal                   int   `json:"intents_total"`
	IntentsLive                    int   `json:"intents_live"`
	DuplicateLiveIntentSummaries   int   `json:"duplicate_live_intent_summaries"`
	ContradictionsTotal            int   `json:"contradictions_total"`
	ContradictionsUnresolved       int   `json:"contradictions_unresolved"`
	GoalProofEdges                 int   `json:"goal_proof_edges"`
	ProofsOnUnanchoredObservations int   `json:"proofs_on_unanchored_observations"`
}

func (s *ExplorationStore) Evaluate() (*TaskEvaluation, error) {
	e := &TaskEvaluation{ExplorationID: s.expID}
	queries := []struct {
		sql string
		dst *int
	}{
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact'`, &e.FactsTotal},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND COALESCE(payload->>'confidence','')='observed'`, &e.FactsObserved},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND COALESCE(payload->>'confidence','')='observed' AND COALESCE(payload->>'anchor_verified','false')<>'true'`, &e.FactsObservedUnanchored},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND COALESCE(payload->>'confidence','')='inferred'`, &e.FactsInferred},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='finding' AND state='confirmed'`, &e.FindingsConfirmed},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='finding' AND state<>'confirmed'`, &e.FindingsOther},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND state<>'deleted'`, &e.IntentsTotal},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','paused','waiting')`, &e.IntentsLive},
		{`SELECT COUNT(*) FROM (SELECT lower(btrim(COALESCE(payload->>'summary',''))) k FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','paused','waiting') GROUP BY 1 HAVING COUNT(*)>1) t`, &e.DuplicateLiveIntentSummaries},
		{`SELECT COUNT(*) FROM exploration_edges WHERE exploration_id=$1 AND rel='contradicts'`, &e.ContradictionsTotal},
		{`SELECT COUNT(*) FROM exploration_edges e
JOIN exploration_nodes a ON a.id=e.src_id AND a.exploration_id=e.exploration_id
JOIN exploration_nodes b ON b.id=e.dst_id AND b.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='contradicts' AND a.kind='fact' AND b.kind='fact'
  AND a.state NOT IN ('deleted','dismissed') AND b.state NOT IN ('deleted','dismissed')
  AND NOT EXISTS (SELECT 1 FROM exploration_edges sup WHERE sup.exploration_id=$1 AND sup.rel='supersedes' AND sup.dst_id IN (e.src_id,e.dst_id))`, &e.ContradictionsUnresolved},
		{`SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes g ON g.id=e.dst_id AND g.exploration_id=e.exploration_id WHERE e.exploration_id=$1 AND e.rel='proves' AND g.kind='goal'`, &e.GoalProofEdges},
		{`SELECT COUNT(*) FROM exploration_edges e
JOIN exploration_nodes g ON g.id=e.dst_id AND g.exploration_id=e.exploration_id
JOIN exploration_nodes f ON f.id=e.src_id AND f.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='proves' AND g.kind='goal' AND f.kind='fact'
  AND COALESCE(f.payload->>'confidence','')='observed'
  AND COALESCE(f.payload->>'anchor_verified','false')<>'true'`, &e.ProofsOnUnanchoredObservations},
	}
	for _, q := range queries {
		if err := s.db.QueryRow(q.sql, s.expID).Scan(q.dst); err != nil {
			return nil, err
		}
	}
	return e, nil
}
