package db

import "strings"

// AssetFrontierRow is a compact 0-Token per-asset strategic summary for the
// Planner: it puts each active asset's acquired capabilities (footholds,
// credentials, findings), unconsumed high-signal facts, dead-ends, and active
// worker allocation side by side so cross-time/cross-asset attack chains stay
// obvious even with thousands of facts on the blackboard.
type AssetFrontierRow struct {
	AssetID           int64  `json:"asset_id"`
	Label             string `json:"label"`
	ConfirmedFindings int    `json:"findings,omitempty"`
	ActiveFootholds   int    `json:"footholds,omitempty"`
	ActiveCredentials int    `json:"credentials,omitempty"`
	SalientUnconsumed int    `json:"unconsumed_high_facts,omitempty"`
	OpenLeads         int    `json:"open_leads,omitempty"`
	DeadEnds          int    `json:"dead_ends,omitempty"`
	ActiveIntents     int    `json:"active_intents,omitempty"`
	DoneIntents       int    `json:"done_intents,omitempty"`
}

// AssetFrontierMatrix aggregates the top anchored assets in this exploration
// via a single indexed SQL pass, ranking high-signal under-worked assets
// (acquired loot or unconsumed high-value facts with 0 active intents) first.
func (s *ExplorationStore) AssetFrontierMatrix(limit int) ([]AssetFrontierRow, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := s.db.Query(`WITH agg AS (
  SELECT a.asset_id,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='finding' AND n.state='confirmed'
         )::int AS confirmed_findings,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='foothold' AND n.state='active'
         )::int AS active_footholds,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='credential' AND n.state='active'
         )::int AS active_credentials,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='fact'
             AND n.state NOT IN ('origin','dismissed','deleted')
             AND COALESCE(n.payload->>'polarity','') <> 'negative'
             AND (
               COALESCE((n.payload->>'pinned')::boolean, false)
               OR (jsonb_typeof(n.payload->'leads')='array' AND jsonb_array_length(n.payload->'leads') > 0)
               OR (jsonb_typeof(n.payload->'enables')='array' AND EXISTS (
                    SELECT 1 FROM jsonb_array_elements_text(n.payload->'enables') ev(v)
                    WHERE lower(ev.v) IN ('credential','foothold','access','privilege','rce','admin','surface')
                  ))
             )
             AND NOT EXISTS (
               SELECT 1 FROM exploration_edges e
               JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
               WHERE e.exploration_id=$1 AND e.src_id=n.id AND e.rel='derived_from'
                 AND i.kind='intent' AND i.state <> 'deleted'
             )
         )::int AS salient_unconsumed,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='fact' AND n.state='confirmed'
             AND (COALESCE(n.payload->>'polarity','')='negative' OR COALESCE(n.payload->>'fact_type','')='dead_end')
         )::int AS dead_ends,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='intent' AND n.state IN ('open','running','paused')
         )::int AS active_intents,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='intent' AND n.state NOT IN ('open','running','paused','waiting','deleted')
         )::int AS done_intents
  FROM exploration_anchors a
  JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=$1
  GROUP BY a.asset_id
)
SELECT agg.asset_id,
       COALESCE(NULLIF(ast.url,''), NULLIF(ast.domain,''), NULLIF(ast.ip,''), 'asset#' || agg.asset_id::text) AS label,
       agg.confirmed_findings,
       agg.active_footholds,
       agg.active_credentials,
       agg.salient_unconsumed,
       agg.dead_ends,
       agg.active_intents,
       agg.done_intents
FROM agg
LEFT JOIN assets ast ON ast.id = agg.asset_id
WHERE (agg.confirmed_findings + agg.active_footholds + agg.active_credentials + agg.salient_unconsumed + agg.active_intents + agg.done_intents + agg.dead_ends) > 0
ORDER BY
  CASE WHEN agg.active_intents = 0 AND (agg.active_footholds + agg.active_credentials + agg.salient_unconsumed) > 0 THEN 1 ELSE 0 END DESC,
  (agg.active_footholds * 4 + agg.active_credentials * 4 + agg.salient_unconsumed * 3 + agg.confirmed_findings * 2 + agg.active_intents) DESC,
  agg.asset_id ASC
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AssetFrontierRow, 0, limit)
	for rows.Next() {
		var r AssetFrontierRow
		if err := rows.Scan(&r.AssetID, &r.Label, &r.ConfirmedFindings, &r.ActiveFootholds,
			&r.ActiveCredentials, &r.SalientUnconsumed, &r.DeadEnds, &r.ActiveIntents, &r.DoneIntents); err != nil {
			return nil, err
		}
		r.Label = strings.TrimSpace(r.Label)
		out = append(out, r)
	}
	return out, rows.Err()
}
