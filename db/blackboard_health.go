package db

import (
	"context"
)

// BlackboardHealthSummary captures deterministic task-scoped blackboard ROI
// and quality metrics so operators can measure how effectively deduplication,
// dead-ends, 0-Token knowledge sources, and hints support exploration.
type BlackboardHealthSummary struct {
	IntentsTotal          int     `json:"intents_total"`
	IntentsTerminal       int     `json:"intents_terminal"`
	IntentsWithYield      int     `json:"intents_with_yield"`
	IntentYieldRate       float64 `json:"intent_yield_rate"`
	DedupMergedTotal      int     `json:"dedup_merged_total"`
	DeadEndsTotal         int     `json:"dead_ends_total"`
	KSLeadsTotal          int     `json:"ks_leads_total"`
	KSLeadsAdopted        int     `json:"ks_leads_adopted"`
	KSLeadAdoptionRate    float64 `json:"ks_lead_adoption_rate"`
	ActiveHumanHints      int     `json:"active_human_hints"`
	ActiveSystemHints     int     `json:"active_system_hints"`
	ContradictionsActive  int     `json:"contradictions_active"`
	HypothesesOpen        int     `json:"hypotheses_open"`
	ContentArtifactsTotal int     `json:"content_artifacts_total"`
	ProjectionTrimsTotal  uint64  `json:"projection_trims_total,omitempty"`
}

// BlackboardHealthSummary aggregates read-only blackboard ROI and health
// counters for this exploration in a bounded set of indexed queries.
func (s *ExplorationStore) BlackboardHealthSummary(ctx context.Context) (*BlackboardHealthSummary, error) {
	out := &BlackboardHealthSummary{}
	if s == nil || s.db == nil || s.expID <= 0 {
		return out, nil
	}
	err := s.ReadSnapshot(ctx, func(_ *DB, view *ExplorationStore) error {
		// 1. Intent counts, terminal yield rate, and persisted dedup merge total.
		if err := view.db.QueryRowContext(ctx, `
SELECT
  COUNT(*)::int,
  COUNT(*) FILTER (WHERE state IN ('done','negative','out-of-scope','blocked','exhausted','stopped','no_output','race_lost'))::int,
  COUNT(*) FILTER (
    WHERE state IN ('done','negative','out-of-scope','blocked','exhausted','stopped','no_output','race_lost')
      AND EXISTS (
        SELECT 1 FROM exploration_edges e
        JOIN exploration_nodes d ON d.id = e.dst_id AND d.exploration_id = e.exploration_id
        WHERE e.exploration_id = n.exploration_id AND e.src_id = n.id AND e.rel = 'yields'
          AND d.kind IN ('fact','finding','foothold','credential')
          AND d.state NOT IN ('dismissed','deleted')
      )
  )::int,
  COALESCE(SUM(CASE WHEN (n.payload->>'dedup_merge_count') ~ '^[0-9]+$' THEN (n.payload->>'dedup_merge_count')::int ELSE 0 END), 0)::int
FROM exploration_nodes n
WHERE n.exploration_id = $1 AND n.kind = 'intent' AND n.state <> 'deleted'`, view.expID).Scan(
			&out.IntentsTotal, &out.IntentsTerminal, &out.IntentsWithYield, &out.DedupMergedTotal,
		); err != nil {
			return err
		}
		if out.IntentsTerminal > 0 {
			out.IntentYieldRate = float64(out.IntentsWithYield) / float64(out.IntentsTerminal)
		}

		// 2. Dead-ends (served by idx_expnodes_dead_ends partial index).
		if err := view.db.QueryRowContext(ctx, `
SELECT COUNT(*)::int
FROM exploration_nodes
WHERE exploration_id = $1
  AND (
    (kind = 'fact' AND state = 'confirmed' AND (payload->>'polarity' = 'negative' OR payload->>'fact_type' = 'dead_end'))
    OR (kind = 'finding' AND state = 'ruled_out')
  )`, view.expID).Scan(&out.DeadEndsTotal); err != nil {
			return err
		}

		// 3. 0-Token deterministic knowledge source leads & downstream adoption rate.
		if err := view.db.QueryRowContext(ctx, `
SELECT
  COUNT(*)::int,
  COUNT(*) FILTER (
    WHERE EXISTS (
      SELECT 1 FROM exploration_edges e
      WHERE e.exploration_id = n.exploration_id
        AND e.rel IN ('spawns','derived_from','supports','refutes','proves')
        AND (e.src_id = n.id OR e.dst_id = n.id)
    )
  )::int
FROM exploration_nodes n
WHERE n.exploration_id = $1
  AND n.kind = 'fact'
  AND n.state NOT IN ('dismissed','deleted')
  AND (n.origin LIKE 'ks:%' OR COALESCE(n.payload->>'origin','') LIKE 'ks:%')`, view.expID).Scan(
			&out.KSLeadsTotal, &out.KSLeadsAdopted,
		); err != nil {
			return err
		}
		if out.KSLeadsTotal > 0 {
			out.KSLeadAdoptionRate = float64(out.KSLeadsAdopted) / float64(out.KSLeadsTotal)
		}

		// 4. Active human vs system hints, plus open hypotheses.
		if err := view.db.QueryRowContext(ctx, `
SELECT
  COUNT(*) FILTER (WHERE kind = 'hint' AND state = 'active' AND COALESCE(NULLIF(payload->>'source',''),'human') = 'human')::int,
  COUNT(*) FILTER (WHERE kind = 'hint' AND state = 'active' AND COALESCE(NULLIF(payload->>'source',''),'human') <> 'human')::int,
  COUNT(*) FILTER (WHERE kind = 'hypothesis' AND state = 'open')::int
FROM exploration_nodes
WHERE exploration_id = $1 AND kind IN ('hint','hypothesis')`, view.expID).Scan(
			&out.ActiveHumanHints, &out.ActiveSystemHints, &out.HypothesesOpen,
		); err != nil {
			return err
		}

		// 5. Unresolved contradiction edges between live non-superseded nodes.
		if err := view.db.QueryRowContext(ctx, `
SELECT COUNT(*)::int
FROM exploration_edges e
JOIN exploration_nodes a ON a.id = e.src_id AND a.exploration_id = e.exploration_id
JOIN exploration_nodes b ON b.id = e.dst_id AND b.exploration_id = e.exploration_id
WHERE e.exploration_id = $1 AND e.rel = 'contradicts'
  AND a.state NOT IN ('dismissed','deleted','ruled_out')
  AND b.state NOT IN ('dismissed','deleted','ruled_out')
  AND NOT EXISTS (SELECT 1 FROM exploration_edges s WHERE s.exploration_id = $1 AND s.rel = 'supersedes' AND s.dst_id IN (a.id, b.id))`,
			view.expID).Scan(&out.ContradictionsActive); err != nil {
			return err
		}

		// 6. CAS content-addressed artifact count for this exploration.
		_ = view.db.QueryRowContext(ctx, `SELECT COUNT(*)::int FROM content_artifacts WHERE exploration_id = $1`, view.expID).Scan(&out.ContentArtifactsTotal)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
