package db

// TaskEvaluation is an offline, read-only quality report for one exploration.
// It is meant for replay/regression comparisons: run it before and after
// prompt/projection/evidence changes on the same recorded task.
type TaskEvaluation struct {
	ExplorationID                  int64   `json:"exploration_id"`
	FactsTotal                     int     `json:"facts_total"`
	FactsObserved                  int     `json:"facts_observed"`
	FactsObservedUnanchored        int     `json:"facts_observed_unanchored"`
	FactsInferred                  int     `json:"facts_inferred"`
	FindingsConfirmed              int     `json:"findings_confirmed"`
	FindingsOther                  int     `json:"findings_other"`
	IntentsTotal                   int     `json:"intents_total"`
	IntentsLive                    int     `json:"intents_live"`
	DuplicateLiveIntentSummaries   int     `json:"duplicate_live_intent_summaries"`
	ContradictionsTotal            int     `json:"contradictions_total"`
	ContradictionsUnresolved       int     `json:"contradictions_unresolved"`
	GoalProofEdges                 int     `json:"goal_proof_edges"`
	ProofsOnUnanchoredObservations int     `json:"proofs_on_unanchored_observations"`
	InputTokens                    int64   `json:"input_tokens"`
	OutputTokens                   int64   `json:"output_tokens"`
	CacheReadTokens                int64   `json:"cache_read_tokens"`
	CacheWriteTokens               int64   `json:"cache_write_tokens"`
	CacheHitRate                   float64 `json:"cache_hit_rate"`
	StaleOrContestedFacts          int     `json:"stale_or_contested_facts"`
	ProofsOnStaleEvidence          int     `json:"proofs_on_stale_evidence"`
	IntentsWithStopCondition       int     `json:"intents_with_stop_condition"`
	IntentsWithHypothesis          int     `json:"intents_with_hypothesis"`
	ZeroYieldDoneIntents           int     `json:"zero_yield_done_intents"`
	CompletionWaivers              int     `json:"completion_waivers"`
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
	extra := []struct {
		sql string
		dst *int
	}{
		{`SELECT COUNT(*) FROM exploration_nodes n WHERE n.exploration_id=$1 AND n.kind='fact' AND (
  EXISTS(SELECT 1 FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.rel='contradicts' AND (e.src_id=n.id OR e.dst_id=n.id))
  OR EXISTS(SELECT 1 FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.rel='supersedes' AND e.dst_id=n.id)
  OR (COALESCE(n.payload->'evidence_meta'->>'valid_until','')<>'' AND blackboard_time(n.payload->'evidence_meta'->>'valid_until')<=now()))`, &e.StaleOrContestedFacts},
		{`SELECT COUNT(*) FROM exploration_edges e
JOIN exploration_nodes g ON g.id=e.dst_id AND g.exploration_id=e.exploration_id
JOIN exploration_nodes f ON f.id=e.src_id AND f.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='proves' AND g.kind='goal' AND f.kind='fact' AND (
  EXISTS(SELECT 1 FROM exploration_edges c WHERE c.exploration_id=f.exploration_id AND c.rel='contradicts' AND (c.src_id=f.id OR c.dst_id=f.id))
  OR EXISTS(SELECT 1 FROM exploration_edges s WHERE s.exploration_id=f.exploration_id AND s.rel='supersedes' AND s.dst_id=f.id)
  OR (COALESCE(f.payload->'evidence_meta'->>'valid_until','')<>'' AND blackboard_time(f.payload->'evidence_meta'->>'valid_until')<=now()))`, &e.ProofsOnStaleEvidence},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND state<>'deleted' AND COALESCE(payload->>'stop_condition','')<>''`, &e.IntentsWithStopCondition},
		{`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='intent' AND state<>'deleted' AND COALESCE(payload->>'hypothesis','')<>''`, &e.IntentsWithHypothesis},
		{`SELECT COUNT(*) FROM exploration_nodes n WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state IN ('done','negative','no_output')
  AND NOT EXISTS(SELECT 1 FROM exploration_edges e JOIN exploration_nodes d ON d.id=e.dst_id AND d.exploration_id=e.exploration_id WHERE e.exploration_id=$1 AND e.src_id=n.id AND e.rel='yields' AND d.kind IN ('fact','finding','foothold','credential'))`, &e.ZeroYieldDoneIntents},
		{`SELECT COUNT(*) FROM completion_waivers WHERE exploration_id=$1`, &e.CompletionWaivers},
	}
	for _, q := range extra {
		if err := s.db.QueryRow(q.sql, s.expID).Scan(q.dst); err != nil {
			return nil, err
		}
	}
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(input_tokens),0)::bigint, COALESCE(SUM(output_tokens),0)::bigint,
COALESCE(SUM(cache_read_tokens),0)::bigint, COALESCE(SUM(cache_write_tokens),0)::bigint
FROM activity WHERE exploration_id=$1`, s.expID).Scan(&e.InputTokens, &e.OutputTokens, &e.CacheReadTokens, &e.CacheWriteTokens); err != nil {
		return nil, err
	}
	if den := e.InputTokens + e.CacheReadTokens + e.CacheWriteTokens; den > 0 {
		e.CacheHitRate = float64(e.CacheReadTokens) / float64(den)
	}
	return e, nil
}

// TaskEvalDiff compares two TaskEvaluation snapshots (e.g. before vs. after a
// scheduling/projection change on a recorded benchmark task).
type TaskEvalDiff struct {
	CacheHitRateDelta             float64 `json:"cache_hit_rate_delta"`
	ZeroYieldDoneIntentsDelta     int     `json:"zero_yield_done_intents_delta"`
	StaleOrContestedFactsDelta    int     `json:"stale_or_contested_facts_delta"`
	ProofsOnStaleEvidenceDelta    int     `json:"proofs_on_stale_evidence_delta"`
	FactsObservedUnanchoredDelta  int     `json:"facts_observed_unanchored_delta"`
	ContradictionsUnresolvedDelta int     `json:"contradictions_unresolved_delta"`
	TotalTokensDelta              int64   `json:"total_tokens_delta"`
}

func CompareEvaluations(before, after *TaskEvaluation) TaskEvalDiff {
	if before == nil || after == nil {
		return TaskEvalDiff{}
	}
	bTok := before.InputTokens + before.OutputTokens + before.CacheReadTokens + before.CacheWriteTokens
	aTok := after.InputTokens + after.OutputTokens + after.CacheReadTokens + after.CacheWriteTokens
	return TaskEvalDiff{
		CacheHitRateDelta:             after.CacheHitRate - before.CacheHitRate,
		ZeroYieldDoneIntentsDelta:     after.ZeroYieldDoneIntents - before.ZeroYieldDoneIntents,
		StaleOrContestedFactsDelta:    after.StaleOrContestedFacts - before.StaleOrContestedFacts,
		ProofsOnStaleEvidenceDelta:    after.ProofsOnStaleEvidence - before.ProofsOnStaleEvidence,
		FactsObservedUnanchoredDelta:  after.FactsObservedUnanchored - before.FactsObservedUnanchored,
		ContradictionsUnresolvedDelta: after.ContradictionsUnresolved - before.ContradictionsUnresolved,
		TotalTokensDelta:              aTok - bTok,
	}
}
